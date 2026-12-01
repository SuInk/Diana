#!/usr/bin/env python3
"""Local HTTP worker for zero-shot AI singing cover: Demucs stem separation + Seed-VC F0 conversion."""

import argparse
import json
import os
import subprocess
import sys
import tempfile
import threading
import traceback
import wave
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

import numpy as np
import torch
import torchaudio


def detect_device() -> str:
    if torch.cuda.is_available():
        return "cuda"
    if hasattr(torch.backends, "mps") and torch.backends.mps.is_available():
        return "mps"
    return "cpu"


def load_audio_ffmpeg(path: str, sample_rate: int, channels: int) -> np.ndarray:
    cmd = [
        "ffmpeg",
        "-hide_banner",
        "-loglevel",
        "error",
        "-i",
        path,
        "-f",
        "f32le",
        "-acodec",
        "pcm_f32le",
        "-ar",
        str(sample_rate),
        "-ac",
        str(channels),
        "pipe:1",
    ]
    raw = subprocess.check_output(cmd)
    arr = np.frombuffer(raw, dtype=np.float32)
    if channels > 1:
        arr = arr.reshape(-1, channels).T
    else:
        arr = arr.reshape(1, -1)
    return arr


def save_wav(path: str, audio: np.ndarray, sample_rate: int) -> None:
    if audio.ndim == 1:
        audio = audio[np.newaxis, :]
    peak = float(np.max(np.abs(audio))) if audio.size else 0.0
    if peak > 0.98:
        audio = np.tanh(audio / peak * 1.15) * 0.96
    pcm = np.clip(audio.T * 32767.0, -32768, 32767).astype(np.int16)
    with wave.open(path, "wb") as wf:
        wf.setnchannels(audio.shape[0])
        wf.setsampwidth(2)
        wf.setframerate(int(sample_rate))
        wf.writeframes(pcm.tobytes())


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--host", default="127.0.0.1")
    parser.add_argument("--port", type=int, required=True)
    parser.add_argument("--repo-dir", required=True)
    parser.add_argument("--cache-dir", required=True)
    parser.add_argument("--mirror-mode", default="auto")
    args = parser.parse_args()

    cache_dir = Path(args.cache_dir).resolve()
    cache_dir.mkdir(parents=True, exist_ok=True)
    os.environ["HF_HOME"] = str(cache_dir / "hf")
    os.environ["TORCH_HOME"] = str(cache_dir / "torch")
    if (args.mirror_mode or "").lower() == "mirror":
        os.environ["HF_ENDPOINT"] = "https://hf-mirror.com"

    repo_dir = Path(args.repo_dir).resolve()
    sys.path.insert(0, str(repo_dir))

    device = detect_device()
    from demucs.apply import apply_model
    from demucs.pretrained import get_model

    demucs_model = get_model("htdemucs")
    demucs_model.to(device)
    demucs_model.eval()
    infer_lock = threading.Lock()

    def separate_stems(source_path: str, work_dir: Path) -> tuple[str, np.ndarray, int]:
        sr = int(demucs_model.samplerate)
        stereo = load_audio_ffmpeg(source_path, sr, 2)
        wav_tensor = torch.from_numpy(stereo).unsqueeze(0).to(device)
        with torch.no_grad():
            sources = apply_model(demucs_model, wav_tensor, device=device, split=True, overlap=0.25)[0].cpu().numpy()
        # htdemucs sources order: drums, bass, other, vocals
        source_names = list(demucs_model.sources)
        vocal_idx = source_names.index("vocals")
        vocals = sources[vocal_idx]
        accompaniment = sum(sources[idx] for idx in range(len(source_names)) if idx != vocal_idx)
        vocal_mono = np.mean(vocals, axis=0, keepdims=True)
        vocal_wav = str(work_dir / "vocals.wav")
        save_wav(vocal_wav, vocal_mono, sr)
        return vocal_wav, accompaniment, sr

    def run_seedvc_cli(source_vocal: str, target_voice: str, out_dir: Path, pitch_shift: int, steps: int) -> str:
        cmd = [
            sys.executable,
            str(repo_dir / "inference.py"),
            "--source",
            source_vocal,
            "--target",
            target_voice,
            "--output",
            str(out_dir),
            "--diffusion-steps",
            str(steps),
            "--f0-condition",
            "True",
            "--auto-f0-adjust",
            "True",
            "--semi-tone-shift",
            str(pitch_shift),
        ]
        if device == "cpu":
            cmd.extend(["--fp16", "False"])
        subprocess.run(cmd, cwd=str(repo_dir), check=True)
        candidates = sorted(out_dir.glob("*.wav"), key=lambda p: p.stat().st_mtime, reverse=True)
        if not candidates:
            raise RuntimeError("Seed-VC 未生成转换后的干声文件")
        return str(candidates[0])

    class Handler(BaseHTTPRequestHandler):
        def log_message(self, fmt: str, *log_args) -> None:  # noqa: ANN002
            return

        def _write_json(self, status: int, payload: dict) -> None:
            body = json.dumps(payload, ensure_ascii=False).encode("utf-8")
            self.send_response(status)
            self.send_header("Content-Type", "application/json; charset=utf-8")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)

        def do_GET(self) -> None:  # noqa: N802
            if self.path.startswith("/health"):
                self._write_json(200, {"ok": True, "engine": "seedvc", "device": device, "pid": os.getpid()})
                return
            self._write_json(404, {"error": "not found"})

        def do_POST(self) -> None:  # noqa: N802
            if not self.path.startswith("/cover"):
                self._write_json(404, {"error": "not found"})
                return
            try:
                length = int(self.headers.get("Content-Length", "0"))
                payload = json.loads(self.rfile.read(length).decode("utf-8") or "{}")
                source_audio = str(payload.get("source_audio") or "").strip()
                target_voice = str(payload.get("target_voice") or "").strip()
                output_audio = str(payload.get("output_audio") or "").strip()
                pitch_shift = int(payload.get("pitch_shift") or 0)
                steps = int(payload.get("diffusion_steps") or 30)
                separate = bool(payload.get("separate_vocals", True))

                if not source_audio or not os.path.isfile(source_audio):
                    self._write_json(400, {"error": "找不到待翻唱的原曲音频"})
                    return
                if not target_voice or not os.path.isfile(target_voice):
                    self._write_json(400, {"error": "缺少角色参考音频，请先在本地语音引擎面板上传参考声音"})
                    return
                if not output_audio:
                    self._write_json(400, {"error": "缺少输出路径"})
                    return

                with infer_lock, tempfile.TemporaryDirectory(prefix="diana-seedvc-") as tmp:
                    work = Path(tmp)
                    out_dir = work / "vc_out"
                    out_dir.mkdir(parents=True, exist_ok=True)
                    if separate:
                        vocal_path, accompaniment, sr = separate_stems(source_audio, work)
                        converted_path = run_seedvc_cli(vocal_path, target_voice, out_dir, pitch_shift, steps)
                        converted = load_audio_ffmpeg(converted_path, sr, 1)[0]
                        converted_stereo = np.stack([converted, converted], axis=0)
                        min_len = min(converted_stereo.shape[1], accompaniment.shape[1])
                        mixed = converted_stereo[:, :min_len] * 1.08 + accompaniment[:, :min_len] * 0.82
                        save_wav(output_audio, mixed, sr)
                    else:
                        converted_path = run_seedvc_cli(source_audio, target_voice, out_dir, pitch_shift, steps)
                        converted = load_audio_ffmpeg(converted_path, 44100, 1)
                        save_wav(output_audio, converted, 44100)

                # Release cached GPU memory after heavy diffusion pass while keeping Demucs warm
                if device == "cuda":
                    torch.cuda.empty_cache()
                elif device == "mps" and hasattr(torch, "mps") and hasattr(torch.mps, "empty_cache"):
                    torch.mps.empty_cache()

                self._write_json(200, {"ok": True, "output_audio": output_audio, "device": device})
            except Exception as exc:  # noqa: BLE001
                traceback.print_exc(file=sys.stderr)
                self._write_json(500, {"error": f"Seed-VC 翻唱失败: {exc}"})

    server = ThreadingHTTPServer((args.host, args.port), Handler)
    _ = torchaudio.__version__
    print(f"READY http://{args.host}:{args.port} device={device}", flush=True)
    server.serve_forever()
    return 0


if __name__ == "__main__":
    raise SystemExit(main())

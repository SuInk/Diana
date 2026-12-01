#!/usr/bin/env python3
"""Local HTTP inference worker for CosyVoice 2 zero-shot / cross-lingual / instruct TTS."""

import argparse
import io
import json
import os
import sys
import threading
import traceback
import wave
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

import numpy as np
import torch


def detect_device() -> str:
    if torch.cuda.is_available():
        return "cuda"
    if hasattr(torch.backends, "mps") and torch.backends.mps.is_available():
        return "mps"
    return "cpu"


def tensor_to_wav_bytes(waveform: torch.Tensor, sample_rate: int) -> bytes:
    audio = waveform.detach().cpu().float().numpy()
    if audio.ndim > 1:
        audio = audio.squeeze(0)
    peak = float(np.max(np.abs(audio))) if audio.size else 0.0
    if peak > 0.99:
        audio = audio / peak * 0.98
    pcm16 = np.clip(audio * 32767.0, -32768, 32767).astype(np.int16)
    buf = io.BytesIO()
    with wave.open(buf, "wb") as wf:
        wf.setnchannels(1)
        wf.setsampwidth(2)
        wf.setframerate(int(sample_rate))
        wf.writeframes(pcm16.tobytes())
    return buf.getvalue()


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--host", default="127.0.0.1")
    parser.add_argument("--port", type=int, required=True)
    parser.add_argument("--repo-dir", required=True)
    parser.add_argument("--model-dir", required=True)
    args = parser.parse_args()

    repo_dir = Path(args.repo_dir).resolve()
    matcha_dir = repo_dir / "third_party" / "Matcha-TTS"
    sys.path.insert(0, str(repo_dir))
    if matcha_dir.exists():
        sys.path.insert(0, str(matcha_dir))

    device = detect_device()
    from cosyvoice.cli.cosyvoice import CosyVoice2
    from cosyvoice.utils.file_utils import load_wav

    use_fp16 = device == "cuda"
    model = CosyVoice2(str(Path(args.model_dir).resolve()), load_jit=False, load_trt=False, fp16=use_fp16)
    infer_lock = threading.Lock()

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
                self._write_json(200, {"ok": True, "engine": "cosyvoice", "device": device, "pid": os.getpid()})
                return
            self._write_json(404, {"error": "not found"})

        def do_POST(self) -> None:  # noqa: N802
            if not self.path.startswith("/tts"):
                self._write_json(404, {"error": "not found"})
                return
            try:
                length = int(self.headers.get("Content-Length", "0"))
                payload = json.loads(self.rfile.read(length).decode("utf-8") or "{}")
                text = str(payload.get("text") or "").strip()
                ref_audio_path = str(payload.get("ref_audio_path") or "").strip()
                prompt_text = str(payload.get("prompt_text") or "").strip()
                instruct = str(payload.get("instruct") or "").strip()
                speed = float(payload.get("speed") or 1.0)
                if speed <= 0:
                    speed = 1.0
                if not text:
                    self._write_json(400, {"error": "合成文本不能为空"})
                    return
                if not ref_audio_path or not os.path.isfile(ref_audio_path):
                    self._write_json(400, {"error": "缺少有效的角色参考音频，请先在本地语音引擎面板上传一段 3~15 秒参考声音"})
                    return

                with infer_lock:
                    prompt_speech_16k = load_wav(ref_audio_path, 16000)
                    chunks = []
                    if instruct and hasattr(model, "inference_instruct2"):
                        gen = model.inference_instruct2(text, instruct, prompt_speech_16k, stream=False, speed=speed)
                    elif prompt_text:
                        gen = model.inference_zero_shot(text, prompt_text, prompt_speech_16k, stream=False, speed=speed)
                    else:
                        gen = model.inference_cross_lingual(text, prompt_speech_16k, stream=False, speed=speed)
                    for item in gen:
                        chunks.append(item["tts_speech"])
                    if not chunks:
                        self._write_json(500, {"error": "CosyVoice 2 未产出有效音频帧"})
                        return
                    merged = torch.cat(chunks, dim=-1)
                    wav_bytes = tensor_to_wav_bytes(merged, getattr(model, "sample_rate", 24000))

                self.send_response(200)
                self.send_header("Content-Type", "audio/wav")
                self.send_header("Content-Length", str(len(wav_bytes)))
                self.end_headers()
                self.wfile.write(wav_bytes)
            except Exception as exc:  # noqa: BLE001
                traceback.print_exc(file=sys.stderr)
                self._write_json(500, {"error": f"CosyVoice 2 合成失败: {exc}"})

    server = ThreadingHTTPServer((args.host, args.port), Handler)
    print(f"READY http://{args.host}:{args.port} device={device}", flush=True)
    server.serve_forever()
    return 0


if __name__ == "__main__":
    raise SystemExit(main())

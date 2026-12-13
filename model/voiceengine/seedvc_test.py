"""Offline checks for the embedded Seed-VC installer and inference command."""

import os
import sys
import tempfile
import unittest
from pathlib import Path
from unittest.mock import MagicMock, patch

# 直接运行 Go 解包的脚本，不需要本机安装 torch 或模型。
sys.path.insert(0, str(Path.cwd()))
for name in ("torch", "numpy", "torchaudio", "soundfile", "demucs", "demucs.pretrained",
             "huggingface_hub", "modules", "modules.length_regulator", "modules.rmvpe"):
    sys.modules[name] = MagicMock()

import model_fetch
import seedvc_worker as worker


class SeedVCTest(unittest.TestCase):
    def test_prepare_and_run(self):
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            repo, cache = root / "repo", root / "cache"
            downloads = {}

            def fetch(model, name, *, endpoint, **kwargs):
                self.assertEqual(endpoint, "https://hf-mirror.com")
                dest = kwargs.get("local_dir") or kwargs["cache_dir"]
                downloads[model, name] = dest
                dest.mkdir(exist_ok=True, parents=True)
                (dest / name).touch()

            sys.modules["huggingface_hub"].hf_hub_download = fetch
            model_fetch.download_via_hf("Plachta/Seed-VC", cache / "seedvc-weights", "https://hf-mirror.com")
            sys.modules["demucs.pretrained"].get_model.assert_called_once_with("htdemucs")
            self.assertEqual(Path(os.environ["HF_HOME"]), cache / "hf")
            self.assertEqual(Path(os.environ["TORCH_HOME"]), cache / "torch")
            self.assertEqual(downloads["lj1995/VoiceConversionWebUI", "rmvpe.pt"], repo / "checkpoints")
            self.assertEqual(downloads["openai/whisper-small", "model.safetensors"], repo / "checkpoints/hf_cache")

            def command(device):
                return worker.inference_command(device, repo, cache, "song", "voice", root, -2, 30)

            sys.modules["soundfile"].info.side_effect = [MagicMock(duration=262.12), MagicMock(duration=7.88)]
            cmd = command("mps")
            self.assertEqual(cmd[2:4], ["--mps-inference", str(repo / "inference.py")])
            self.assertEqual(cmd[cmd.index("--diffusion-steps") + 1], "5")
            self.assertEqual(cmd[cmd.index("--semi-tone-shift") + 1], "-2")
            for flag, name in [("--checkpoint", worker.CHECKPOINT), ("--config", worker.CONFIG)]:
                self.assertEqual(Path(cmd[cmd.index(flag) + 1]), downloads["Plachta/Seed-VC", name] / name)
            for device in ("cpu", "cuda"):
                cmd = command(device)
                self.assertEqual(cmd[1], str(repo / "inference.py"))
                self.assertEqual(cmd[cmd.index("--diffusion-steps") + 1], "30")
                self.assertEqual("--fp16" in cmd, device == "cpu")
            (cache / "seedvc-weights" / worker.CONFIG).unlink()
            self.assertNotIn("--checkpoint", command("cuda"))

    @unittest.skipIf(os.name == "nt", "Windows may disallow symlinks")
    def test_count_cached_files_once(self):
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            (root / "blob").write_bytes(b"model")
            (root / "snapshot").symlink_to(root / "blob")
            self.assertEqual(model_fetch.folder_bytes(root), 5)

    def test_step_limits(self):
        self.assertEqual(worker.mps_steps(30, 2, 7), 30)
        self.assertEqual(worker.mps_steps(30, 600, 15), 4)
        self.assertEqual(worker.mps_steps(3, 262, 7), 3)
        self.assertLess(worker.mps_steps(30, 120, 15), worker.mps_steps(30, 120, 3))

    def test_mps_pitch_before_device_transfer(self):
        rmvpe = sys.modules["modules.rmvpe"].RMVPE
        infer = rmvpe.infer_from_audio

        def run(path, run_name):
            self.assertEqual((path, run_name), ("inference.py", "__main__"))
            self.assertEqual(sys.argv, ["inference.py", "--f0-condition", "True"])
            for audio in ("reference", "vocals"):
                rmvpe.infer_from_audio(audio, thred=0.03)
                infer.assert_called_with(audio, thred=0.03)
                infer.return_value.astype.assert_called_with(worker.np.float32, copy=False)

        with patch.object(sys, "argv", ["worker.py", "--mps-inference", "inference.py", "--f0-condition", "True"]), \
                patch.object(worker.runpy, "run_path", side_effect=run) as invoke:
            worker.run_mps_inference()
            invoke.assert_called_once()


if __name__ == "__main__":
    unittest.main()

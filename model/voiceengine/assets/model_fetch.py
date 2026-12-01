#!/usr/bin/env python3
"""Download HuggingFace / ModelScope repositories with live JSON progress lines."""

import argparse
import json
import os
import sys
import threading
import time
from pathlib import Path


def emit(stage: str, downloaded: int = 0, total: int = 0) -> None:
    payload = {"stage": stage, "downloaded": int(downloaded), "total": int(total)}
    print("DIANA_PROGRESS:" + json.dumps(payload, ensure_ascii=False), flush=True)


def folder_bytes(root: Path) -> int:
    if not root.exists():
        return 0
    total = 0
    for item in root.rglob("*"):
        try:
            if item.is_file():
                total += item.stat().st_size
        except OSError:
            pass
    return total


def download_via_hf(repo_id: str, local_dir: Path, endpoint: str, allow_patterns: list[str] | None) -> None:
    os.environ["HF_HUB_DISABLE_TELEMETRY"] = "1"
    if endpoint:
        os.environ["HF_ENDPOINT"] = endpoint
    elif "HF_ENDPOINT" in os.environ:
        del os.environ["HF_ENDPOINT"]
    from huggingface_hub import snapshot_download

    kwargs = {"repo_id": repo_id, "local_dir": str(local_dir)}
    if allow_patterns:
        kwargs["allow_patterns"] = allow_patterns
    snapshot_download(**kwargs)


def download_via_ms(repo_id: str, local_dir: Path, allow_patterns: list[str] | None) -> None:
    from modelscope import snapshot_download

    kwargs = {"model_id": repo_id, "local_dir": str(local_dir)}
    if allow_patterns:
        kwargs["allow_patterns"] = allow_patterns
    snapshot_download(**kwargs)


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--hf-repo", required=True)
    parser.add_argument("--ms-repo", default="")
    parser.add_argument("--local-dir", required=True)
    parser.add_argument("--mirror-mode", default="auto")
    parser.add_argument("--approx-bytes", type=int, default=0)
    parser.add_argument("--label", default="模型权重")
    parser.add_argument("--allow-pattern", action="append", default=[])
    args = parser.parse_args()

    local_dir = Path(args.local_dir)
    local_dir.mkdir(parents=True, exist_ok=True)
    patterns = args.allow_pattern or None

    stop_event = threading.Event()

    def reporter() -> None:
        while not stop_event.wait(0.8):
            current = folder_bytes(local_dir)
            total = max(args.approx_bytes, current)
            emit(f"正在下载 {args.label}", current, total)

    monitor = threading.Thread(target=reporter, daemon=True)
    monitor.start()

    attempts = []
    mode = (args.mirror_mode or "auto").lower()
    if mode == "huggingface":
        attempts.append(("HuggingFace", lambda: download_via_hf(args.hf_repo, local_dir, "", patterns)))
    elif mode == "mirror":
        if args.ms_repo:
            attempts.append(("ModelScope", lambda: download_via_ms(args.ms_repo, local_dir, patterns)))
        attempts.append(("HF-Mirror", lambda: download_via_hf(args.hf_repo, local_dir, "https://hf-mirror.com", patterns)))
        attempts.append(("HuggingFace", lambda: download_via_hf(args.hf_repo, local_dir, "", patterns)))
    else:
        attempts.append(("HuggingFace", lambda: download_via_hf(args.hf_repo, local_dir, "", patterns)))
        if args.ms_repo:
            attempts.append(("ModelScope", lambda: download_via_ms(args.ms_repo, local_dir, patterns)))
        attempts.append(("HF-Mirror", lambda: download_via_hf(args.hf_repo, local_dir, "https://hf-mirror.com", patterns)))

    errors: list[str] = []
    for source_name, fn in attempts:
        try:
            emit(f"正在从 {source_name} 拉取 {args.label}", folder_bytes(local_dir), args.approx_bytes)
            fn()
            stop_event.set()
            final_size = folder_bytes(local_dir)
            emit(f"{args.label} 下载完成", final_size, max(final_size, args.approx_bytes))
            time.sleep(0.05)
            return 0
        except Exception as exc:  # noqa: BLE001
            errors.append(f"{source_name}: {exc}")

    stop_event.set()
    print("下载失败: " + " | ".join(errors), file=sys.stderr, flush=True)
    return 1


if __name__ == "__main__":
    raise SystemExit(main())

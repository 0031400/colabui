#!/usr/bin/env python3
"""Headless ComfyUI launcher + API generation + Drive output uploader (runs inside Colab)."""
import datetime
import json
import os
import subprocess
import sys
import time
import urllib.request
from pathlib import Path

sys.path.insert(0, "/content")
import drive_sync

COMFY_DIR = Path("/content/ComfyUI")
CKPT_NAME = os.environ.get("CKPT_NAME", "v1-5-pruned-emaonly-fp16.safetensors")
PROMPT_TEXT = os.environ.get("PROMPT_TEXT", "a cozy cyberpunk ramen shop in Tokyo at night, neon reflections")
NEG_TEXT = os.environ.get("NEG_TEXT", "blurry, low quality, watermark, deformed")
WIDTH = int(os.environ.get("WIDTH", "512"))
HEIGHT = int(os.environ.get("HEIGHT", "512"))
SEED = int(os.environ.get("SEED", "42"))
STEPS = int(os.environ.get("STEPS", "20"))
CFG = float(os.environ.get("CFG", "7.0"))
TAG = os.environ.get("RUN_TAG", "gen")


def is_comfy_alive() -> bool:
    try:
        with urllib.request.urlopen("http://127.0.0.1:8188/system_stats", timeout=2) as r:
            return r.status == 200
    except Exception:
        return False


def ensure_comfyui():
    import torch
    has_cuda = torch.cuda.is_available()
    dev_name = torch.cuda.get_device_name(0) if has_cuda else "CPU"

    ckpt_dst = COMFY_DIR / "models" / "checkpoints" / CKPT_NAME
    if not ckpt_dst.exists():
        print(f"Pulling checkpoint {CKPT_NAME} from acc1 Drive to local SSD...", flush=True)
        drive_sync.cmd_pull(f"models/checkpoints/{CKPT_NAME}", str(ckpt_dst))

    if is_comfy_alive():
        print(f"ComfyUI already running warm on {dev_name}!", flush=True)
        return has_cuda

    print(f"Starting ComfyUI headless on {dev_name}...", flush=True)
    cmd = [sys.executable, str(COMFY_DIR / "main.py"), "--listen", "127.0.0.1", "--port", "8188", "--disable-auto-launch"]
    if not has_cuda:
        cmd.append("--cpu")

    log_f = open("/tmp/comfyui.log", "w")
    proc = subprocess.Popen(cmd, cwd=str(COMFY_DIR), stdout=log_f, stderr=subprocess.STDOUT, start_new_session=True)

    for _ in range(90):
        if is_comfy_alive():
            print("ComfyUI READY!", flush=True)
            return has_cuda
        if proc.poll() is not None:
            print(Path("/tmp/comfyui.log").read_text()[-2000:], flush=True)
            raise RuntimeError(f"ComfyUI exited early with code {proc.returncode}")
        time.sleep(1)
    raise TimeoutError("ComfyUI did not become ready in 90s")


def run_prompt(has_cuda: bool):
    steps = STEPS if has_cuda else min(STEPS, 6)
    w = WIDTH if has_cuda else min(WIDTH, 384)
    h = HEIGHT if has_cuda else min(HEIGHT, 384)
    workflow = {
        "3": {
            "class_type": "KSampler",
            "inputs": {
                "seed": SEED,
                "steps": steps,
                "cfg": CFG,
                "sampler_name": "euler",
                "scheduler": "normal",
                "denoise": 1.0,
                "model": ["4", 0],
                "positive": ["6", 0],
                "negative": ["7", 0],
                "latent_image": ["5", 0],
            },
        },
        "4": {"class_type": "CheckpointLoaderSimple", "inputs": {"ckpt_name": CKPT_NAME}},
        "5": {"class_type": "EmptyLatentImage", "inputs": {"width": w, "height": h, "batch_size": 1}},
        "6": {"class_type": "CLIPTextEncode", "inputs": {"text": PROMPT_TEXT, "clip": ["4", 1]}},
        "7": {"class_type": "CLIPTextEncode", "inputs": {"text": NEG_TEXT, "clip": ["4", 1]}},
        "8": {"class_type": "VAEDecode", "inputs": {"samples": ["3", 0], "vae": ["4", 2]}},
        "9": {"class_type": "SaveImage", "inputs": {"filename_prefix": f"{TAG}_s{SEED}", "images": ["8", 0]}},
    }

    print(f"Submitting workflow ({w}x{h}, {steps} steps, cfg={CFG}, seed={SEED})...", flush=True)
    t0 = time.time()
    req = urllib.request.Request(
        "http://127.0.0.1:8188/prompt",
        data=json.dumps({"prompt": workflow}).encode(),
        headers={"Content-Type": "application/json"},
    )
    with urllib.request.urlopen(req, timeout=15) as r:
        prompt_id = json.loads(r.read().decode())["prompt_id"]

    for _ in range(300):
        with urllib.request.urlopen(f"http://127.0.0.1:8188/history/{prompt_id}", timeout=10) as r:
            hist = json.loads(r.read().decode())
        if prompt_id in hist:
            status = hist[prompt_id].get("status", {})
            if status.get("status_str") == "error":
                raise RuntimeError(f"ComfyUI execution error: {status}")
            outputs = hist[prompt_id].get("outputs", {})
            for node_out in outputs.values():
                for img in node_out.get("images", []):
                    local_img = COMFY_DIR / "output" / img.get("subfolder", "") / img["filename"]
                    dt = time.time() - t0
                    print(f"Generated {local_img.name} ({local_img.stat().st_size//1024} KB) in {dt:.1f}s", flush=True)
                    day = datetime.datetime.utcnow().strftime("%Y-%m-%d")
                    ts = datetime.datetime.utcnow().strftime("%H%M%S")
                    drive_rel = f"output/{day}/{ts}_{TAG}_s{SEED}.png"
                    drive_sync.cmd_push(str(local_img), drive_rel)
                    print(f"SUCCESS_OUTPUT:{drive_rel}", flush=True)
                    return drive_rel
        time.sleep(1)
    raise TimeoutError("Generation timed out")


def main():
    has_cuda = ensure_comfyui()
    run_prompt(has_cuda)


if __name__ == "__main__":
    main()

#!/usr/bin/env bash
set -euo pipefail

ACC="$1"
SESSION="$2"
TAG="$3"
SEED="$4"
PROMPT="$5"

cd /home/lxz/service/colabui

echo "=== [$ACC/$SESSION] Ensuring ComfyUI + model + deps ==="
./colab_acc.sh "$ACC" upload -s "$SESSION" accounts/acc1/drive_token.json /content/.drive_token.json
./colab_acc.sh "$ACC" upload -s "$SESSION" colab_scripts/drive_sync.py /content/drive_sync.py
./colab_acc.sh "$ACC" upload -s "$SESSION" colab_scripts/comfy_generate.py /content/comfy_generate.py

./colab_acc.sh "$ACC" exec -s "$SESSION" --timeout 300 <<PYEOF
import os, re, subprocess, sys
sys.path.insert(0, "/content")
import drive_sync

subprocess.run(["nvidia-smi", "--query-gpu=name,memory.total", "--format=csv,noheader"], check=False)

if not os.path.exists("/content/ComfyUI"):
    print("Cloning ComfyUI...", flush=True)
    subprocess.run(["git", "clone", "--depth", "1", "https://github.com/comfyanonymous/ComfyUI.git", "/content/ComfyUI"], check=True)

ckpt = "/content/ComfyUI/models/checkpoints/v1-5-pruned-emaonly-fp16.safetensors"
if not os.path.exists(ckpt):
    print("Pulling checkpoint from acc1 Drive...", flush=True)
    drive_sync.cmd_pull("models/checkpoints/v1-5-pruned-emaonly-fp16.safetensors", ckpt)
else:
    print("Checkpoint already on local SSD:", os.path.getsize(ckpt)//(1024*1024), "MB", flush=True)

# Install all ComfyUI requirements except preinstalled torch/torchvision/torchaudio
reqs = []
with open("/content/ComfyUI/requirements.txt") as f:
    for line in f:
        s = line.strip()
        if not s or s.startswith("#"):
            continue
        if re.match(r"^(torch|torchvision|torchaudio)\b", s, re.I):
            continue
        reqs.append(s)
with open("/tmp/comfy_reqs.txt", "w") as f:
    f.write("\n".join(reqs) + "\n")

print(f"Installing {len(reqs)} ComfyUI requirements (keeping Colab PyTorch)...", flush=True)
subprocess.run([sys.executable, "-m", "pip", "install", "-q", "-r", "/tmp/comfy_reqs.txt"], check=True)

os.environ["RUN_TAG"] = ${TAG@Q}
os.environ["SEED"] = ${SEED@Q}
os.environ["PROMPT_TEXT"] = ${PROMPT@Q}
os.environ["STEPS"] = "15"

import importlib.util
spec = importlib.util.spec_from_file_location("comfy_generate", "/content/comfy_generate.py")
mod = importlib.util.module_from_spec(spec)
spec.loader.exec_module(mod)
mod.main()

if os.path.exists("/content/.drive_token.json"):
    os.remove("/content/.drive_token.json")
PYEOF

echo "=== [$ACC/$SESSION] DONE ==="

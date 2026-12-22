#!/usr/bin/env bash
set -euo pipefail

if [ $# -lt 2 ]; then
  echo "用法: $0 <账号别名> <colab子命令...>"
  echo "示例: $0 acc1 usage"
  exit 1
fi

BASE_DIR="/home/lxz/service/colabui"
ACC_NAME="$1"
shift

ACC_DIR="$BASE_DIR/accounts/$ACC_NAME"
mkdir -p "$ACC_DIR/.config" "$ACC_DIR/.local/share"
chmod 700 "$ACC_DIR"

export HOME="$ACC_DIR"
export XDG_CONFIG_HOME="$ACC_DIR/.config"
export XDG_DATA_HOME="$ACC_DIR/.local/share"
export PYTHON_KEYRING_BACKEND="keyrings.alt.file.PlaintextKeyring"

exec "$BASE_DIR/.venv/bin/colab" --auth=oauth2 --config "$ACC_DIR/sessions.json" "$@"

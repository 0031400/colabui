#!/usr/bin/env python3
"""Configure Master Drive (acc1) OAuth token via CLI and write accounts/acc1/drive_token.json."""
import base64
import hashlib
import json
import os
import secrets
import sys
import urllib.parse
import urllib.request
from datetime import datetime, timedelta, timezone
from pathlib import Path

BASE_DIR = Path("/home/lxz/service/colabui")
CONFIG_FILE = BASE_DIR / "config.json"
TOKEN_FILE = BASE_DIR / "accounts" / "acc1" / "drive_token.json"
STATE_FILE = Path("/tmp/drive_oauth_state.json")
SCOPES = ["https://www.googleapis.com/auth/drive"]
AUTH_URL = "https://accounts.google.com/o/oauth2/auth"
TOKEN_URL = "https://oauth2.googleapis.com/token"


def load_oauth_cfg():
    cfg = json.loads(CONFIG_FILE.read_text(encoding="utf-8"))
    client_id = (cfg.get("google_client_id") or "").strip()
    client_secret = (cfg.get("google_client_secret") or "").strip()
    redirect_uri = (cfg.get("google_redirect_uri") or "").strip()
    if not redirect_uri and cfg.get("public_url"):
        redirect_uri = cfg["public_url"].rstrip("/") + "/auth/google/callback"
    if not client_id or not client_secret or not redirect_uri:
        raise SystemExit(
            "ERROR: config.json 缺少 google_client_id / google_client_secret / google_redirect_uri"
        )
    return client_id, client_secret, redirect_uri


def make_auth_url():
    client_id, _, redirect_uri = load_oauth_cfg()
    state = "cli_" + secrets.token_urlsafe(16)
    verifier = secrets.token_urlsafe(48)
    challenge = base64.urlsafe_b64encode(
        hashlib.sha256(verifier.encode("ascii")).digest()
    ).rstrip(b"=").decode("ascii")

    params = {
        "response_type": "code",
        "client_id": client_id,
        "redirect_uri": redirect_uri,
        "scope": " ".join(SCOPES),
        "state": state,
        "code_challenge": challenge,
        "code_challenge_method": "S256",
        "access_type": "offline",
        "prompt": "consent select_account",
    }
    STATE_FILE.write_text(
        json.dumps({"state": state, "code_verifier": verifier}),
        encoding="utf-8",
    )
    os.chmod(STATE_FILE, 0o600)
    return AUTH_URL + "?" + urllib.parse.urlencode(params)


def exchange_and_save(raw_input: str):
    raw_input = raw_input.strip()
    if raw_input.startswith("http://") or raw_input.startswith("https://"):
        qs = urllib.parse.parse_qs(urllib.parse.urlparse(raw_input).query)
        if "code" not in qs:
            raise SystemExit("ERROR: 回调 URL 中没有找到 ?code= 参数")
        code = qs["code"][0]
    else:
        code = raw_input

    client_id, client_secret, redirect_uri = load_oauth_cfg()
    verifier = ""
    if STATE_FILE.exists():
        saved = json.loads(STATE_FILE.read_text(encoding="utf-8"))
        verifier = saved.get("code_verifier") or ""

    form = {
        "grant_type": "authorization_code",
        "code": code,
        "client_id": client_id,
        "client_secret": client_secret,
        "redirect_uri": redirect_uri,
    }
    if verifier:
        form["code_verifier"] = verifier

    req = urllib.request.Request(
        TOKEN_URL,
        data=urllib.parse.urlencode(form).encode("utf-8"),
        headers={"Content-Type": "application/x-www-form-urlencoded"},
        method="POST",
    )
    try:
        with urllib.request.urlopen(req, timeout=20) as resp:
            tok = json.loads(resp.read().decode("utf-8"))
    except urllib.error.HTTPError as e:
        body = e.read().decode("utf-8", errors="replace")
        raise SystemExit(f"ERROR: 换取 Token 失败 (HTTP {e.code}): {body}")

    refresh_token = tok.get("refresh_token") or ""
    if not refresh_token:
        raise SystemExit("ERROR: 未获取到 refresh_token，请重新打开授权链接并勾选同意。")

    exp = datetime.now(timezone.utc) + timedelta(seconds=int(tok.get("expires_in", 3600)))
    out = {
        "token": tok.get("access_token", ""),
        "refresh_token": refresh_token,
        "token_uri": TOKEN_URL,
        "client_id": client_id,
        "client_secret": client_secret,
        "scopes": SCOPES,
        "expiry": exp.strftime("%Y-%m-%dT%H:%M:%SZ"),
    }
    TOKEN_FILE.parent.mkdir(parents=True, exist_ok=True)
    TOKEN_FILE.write_text(json.dumps(out, indent=2), encoding="utf-8")
    os.chmod(TOKEN_FILE, 0o600)
    if STATE_FILE.exists():
        STATE_FILE.unlink()
    print(f"OK: 已写入主仓 Drive 凭据 -> {TOKEN_FILE} (0600)")


def main():
    if len(sys.argv) == 1:
        url = make_auth_url()
        print("1) 请在浏览器打开以下链接，登录存放 AI_Studio 主仓的 Google 账号并同意授权：\n")
        print(url)
        print("\n2) 跳转后页面会提示 state 无效（正常现象），直接复制浏览器地址栏里的完整 URL 粘贴到这里：")
        raw = input("\n回调 URL (或 code): ").strip()
        if not raw:
            raise SystemExit("已取消")
        exchange_and_save(raw)
    elif sys.argv[1] == "url":
        print(make_auth_url())
    elif sys.argv[1] == "exchange" and len(sys.argv) >= 3:
        exchange_and_save(sys.argv[2])
    else:
        raise SystemExit("Usage: drive_auth.py [url | exchange <callback_url_or_code>]")


if __name__ == "__main__":
    main()

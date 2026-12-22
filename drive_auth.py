#!/usr/bin/env python3
import json
import os
import sys
from pathlib import Path
from urllib.parse import parse_qs, urlparse

from google_auth_oauthlib.flow import InstalledAppFlow

BASE_DIR = Path("/home/lxz/service/colabui")
CLIENT_SECRET = BASE_DIR / "accounts" / "acc1" / "drive_client_secret.json"
TOKEN_FILE = BASE_DIR / "accounts" / "acc1" / "drive_token.json"
STATE_FILE = Path("/tmp/drive_oauth_state.json")
SCOPES = ["https://www.googleapis.com/auth/drive"]
REDIRECT_URI = "http://127.0.0.1:53682/"


def make_flow():
    flow = InstalledAppFlow.from_client_secrets_file(
        str(CLIENT_SECRET),
        scopes=SCOPES,
        redirect_uri=REDIRECT_URI,
    )
    return flow


def cmd_url():
    flow = make_flow()
    auth_url, state = flow.authorization_url(
        access_type="offline",
        prompt="consent",
    )
    STATE_FILE.write_text(
        json.dumps(
            {
                "state": state,
                "code_verifier": getattr(flow, "code_verifier", None),
            }
        )
    )
    os.chmod(STATE_FILE, 0o600)
    print(auth_url)


def cmd_exchange(raw_input: str):
    raw_input = raw_input.strip()
    if raw_input.startswith("http://") or raw_input.startswith("https://"):
        qs = parse_qs(urlparse(raw_input).query)
        if "code" not in qs:
            raise SystemExit("ERROR: callback URL does not contain ?code=...")
        code = qs["code"][0]
    else:
        code = raw_input

    flow = make_flow()
    if STATE_FILE.exists():
        saved = json.loads(STATE_FILE.read_text())
        if saved.get("code_verifier"):
            flow.code_verifier = saved["code_verifier"]

    flow.fetch_token(code=code)
    creds = flow.credentials
    TOKEN_FILE.write_text(creds.to_json())
    os.chmod(TOKEN_FILE, 0o600)
    if STATE_FILE.exists():
        STATE_FILE.unlink()
    print("OK: saved token to", TOKEN_FILE)


if __name__ == "__main__":
    if len(sys.argv) < 2:
        raise SystemExit("Usage: drive_auth.py url | exchange <callback_url_or_code>")
    if sys.argv[1] == "url":
        cmd_url()
    elif sys.argv[1] == "exchange" and len(sys.argv) >= 3:
        cmd_exchange(sys.argv[2])
    else:
        raise SystemExit("Usage: drive_auth.py url | exchange <callback_url_or_code>")

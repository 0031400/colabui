#!/usr/bin/env python3
"""Fetch and cache the Google account email for a Colab account alias."""
import json
import os
import sys
import urllib.request
from pathlib import Path

import google.auth.transport.requests
import google.oauth2.credentials
from keyrings.alt.file import PlaintextKeyring


def main():
    if len(sys.argv) < 2:
        print(json.dumps({"error": "missing account name"}))
        sys.exit(1)

    acc = sys.argv[1]
    base_dir = Path(os.environ.get("COLABUI_DIR", "/home/lxz/service/colabui"))
    acc_dir = base_dir / "accounts" / acc
    if not acc_dir.is_dir():
        print(json.dumps({"email": ""}))
        return

    os.environ["HOME"] = str(acc_dir)
    os.environ["XDG_CONFIG_HOME"] = str(acc_dir / ".config")
    os.environ["XDG_DATA_HOME"] = str(acc_dir / ".local/share")

    kr = PlaintextKeyring()
    raw = kr.get_password("google-colab-cli", "oauth_token")
    if not raw:
        print(json.dumps({"email": ""}))
        return

    data = json.loads(raw)
    creds = google.oauth2.credentials.Credentials.from_authorized_user_info(data)
    if not creds.valid and creds.refresh_token:
        creds.refresh(google.auth.transport.requests.Request())

    email = ""
    try:
        req = urllib.request.Request(
            "https://www.googleapis.com/oauth2/v2/userinfo",
            headers={"Authorization": f"Bearer {creds.token}"},
        )
        with urllib.request.urlopen(req, timeout=10) as resp:
            email = json.loads(resp.read().decode("utf-8")).get("email", "")
    except Exception:
        pass

    if email:
        profile_path = acc_dir / "profile.json"
        profile_path.write_text(json.dumps({"email": email}, indent=2), encoding="utf-8")
        try:
            os.chmod(profile_path, 0o600)
        except OSError:
            pass

    print(json.dumps({"email": email}))


if __name__ == "__main__":
    main()

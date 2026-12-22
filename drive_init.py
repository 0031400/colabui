#!/usr/bin/env python3
"""Initialize MyDrive/AI_Studio/ directory structure on acc1 using official Google Drive API."""
import io
from pathlib import Path

from google.auth.transport.requests import Request
from google.oauth2.credentials import Credentials
from googleapiclient.discovery import build
from googleapiclient.http import MediaFileUpload, MediaIoBaseUpload

BASE_DIR = Path("/home/lxz/service/colabui")
TOKEN_FILE = BASE_DIR / "accounts" / "acc1" / "drive_token.json"
SCOPES = ["https://www.googleapis.com/auth/drive"]
FOLDER_MIME = "application/vnd.google-apps.folder"

SUBDIRS = [
    "models/checkpoints",
    "models/diffusion_models",
    "models/text_encoders",
    "models/clip_vision",
    "models/vae",
    "models/loras",
    "models/controlnet",
    "models/upscale_models",
    "models/embeddings",
    "workflows/templates",
    "workflows/custom",
    "output",
    "env",
    "configs",
]


def get_service():
    creds = Credentials.from_authorized_user_file(str(TOKEN_FILE), SCOPES)
    if creds.expired and creds.refresh_token:
        creds.refresh(Request())
        TOKEN_FILE.write_text(creds.to_json())
    return build("drive", "v3", credentials=creds)


def ensure_folder(service, name: str, parent_id: str) -> str:
    q = (
        f"name = '{name}' and '{parent_id}' in parents "
        f"and mimeType = '{FOLDER_MIME}' and trashed = false"
    )
    res = service.files().list(q=q, fields="files(id, name)", pageSize=5).execute()
    files = res.get("files", [])
    if files:
        return files[0]["id"]
    meta = {"name": name, "mimeType": FOLDER_MIME, "parents": [parent_id]}
    created = service.files().create(body=meta, fields="id").execute()
    return created["id"]


def ensure_path(service, parts: list[str], root_id: str = "root") -> str:
    cur = root_id
    for part in parts:
        cur = ensure_folder(service, part, cur)
    return cur


def upload_if_missing(service, parent_id: str, name: str, content: bytes, mimetype: str, overwrite: bool = False):
    q = f"name = '{name}' and '{parent_id}' in parents and trashed = false"
    res = service.files().list(q=q, fields="files(id, name)", pageSize=5).execute()
    files = res.get("files", [])
    media = MediaIoBaseUpload(io.BytesIO(content), mimetype=mimetype, resumable=False)
    if files:
        if overwrite:
            service.files().update(fileId=files[0]["id"], media_body=media).execute()
            return files[0]["id"], "updated"
        return files[0]["id"], "exists"
    meta = {"name": name, "parents": [parent_id]}
    created = service.files().create(body=meta, media_body=media, fields="id").execute()
    return created["id"], "created"


def main():
    service = get_service()

    about = service.about().get(fields="user(emailAddress,displayName),storageQuota").execute()
    user = about["user"]
    q = about["storageQuota"]
    used_gb = int(q.get("usage", 0)) / (1024**3)
    limit_gb = int(q.get("limit", 0)) / (1024**3) if q.get("limit") else 0
    print(f"Account: {user.get('emailAddress')} | Storage: {used_gb:.2f} GB / {limit_gb:.2f} GB")

    root_ai = ensure_folder(service, "AI_Studio", "root")
    print(f"AI_Studio root folder ready (id={root_ai})")

    folder_ids = {}
    for sub in SUBDIRS:
        fid = ensure_path(service, sub.split("/"), root_ai)
        folder_ids[sub] = fid
        print(f"  [OK] AI_Studio/{sub}")

    yaml_bytes = (BASE_DIR / "extra_model_paths.yaml").read_bytes()
    _, st = upload_if_missing(
        service, folder_ids["env"], "extra_model_paths.yaml", yaml_bytes, "text/yaml", overwrite=True
    )
    print(f"  [FILE] AI_Studio/env/extra_model_paths.yaml ({st})")

    for fname, default_body in [
        ("model_meta.json", b"{}\n"),
        ("download_queue.json", b"[]\n"),
        ("presets.json", b"[]\n"),
    ]:
        _, st = upload_if_missing(
            service, folder_ids["configs"], fname, default_body, "application/json", overwrite=False
        )
        print(f"  [FILE] AI_Studio/configs/{fname} ({st})")


if __name__ == "__main__":
    main()

#!/usr/bin/env python3
"""Drive sync helper running inside Colab containers using acc1's official Drive OAuth token."""
import concurrent.futures
import os
import subprocess
import sys
import time
from pathlib import Path

import requests
from google.auth.transport.requests import Request
from google.oauth2.credentials import Credentials
from googleapiclient.discovery import build
from googleapiclient.http import MediaFileUpload, MediaIoBaseDownload

TOKEN_PATH = os.environ.get("DRIVE_TOKEN_PATH", "/content/.drive_token.json")
SCOPES = ["https://www.googleapis.com/auth/drive"]
FOLDER_MIME = "application/vnd.google-apps.folder"
ROOT_NAME = "AI_Studio"
CHUNK_SIZE = 50 * 1024 * 1024


def get_creds():
    creds = Credentials.from_authorized_user_file(TOKEN_PATH, SCOPES)
    if creds.expired and creds.refresh_token:
        creds.refresh(Request())
        Path(TOKEN_PATH).write_text(creds.to_json())
    return creds


def get_service():
    return build("drive", "v3", credentials=get_creds(), cache_discovery=False)


def find_child(service, parent_id: str, name: str, folder_only: bool = False):
    q = f"name = '{name}' and '{parent_id}' in parents and trashed = false"
    if folder_only:
        q += f" and mimeType = '{FOLDER_MIME}'"
    res = service.files().list(q=q, fields="files(id, name, size, mimeType)", pageSize=5).execute()
    files = res.get("files", [])
    return files[0] if files else None


def ensure_folder(service, parent_id: str, name: str) -> str:
    hit = find_child(service, parent_id, name, folder_only=True)
    if hit:
        return hit["id"]
    meta = {"name": name, "mimeType": FOLDER_MIME, "parents": [parent_id]}
    return service.files().create(body=meta, fields="id").execute()["id"]


def resolve_dir(service, rel_dir: str, create: bool = False) -> str:
    cur = ensure_folder(service, "root", ROOT_NAME) if create else find_child(service, "root", ROOT_NAME, True)["id"]
    for part in [p for p in rel_dir.strip("/").split("/") if p]:
        if create:
            cur = ensure_folder(service, cur, part)
        else:
            hit = find_child(service, cur, part, folder_only=True)
            if not hit:
                raise FileNotFoundError(f"Drive folder not found: {ROOT_NAME}/{rel_dir}")
            cur = hit["id"]
    return cur


def cmd_ls(rel_dir: str):
    svc = get_service()
    folder_id = resolve_dir(svc, rel_dir, create=False)
    res = svc.files().list(
        q=f"'{folder_id}' in parents and trashed = false",
        fields="files(id, name, size, mimeType)",
        pageSize=100,
    ).execute()
    for f in sorted(res.get("files", []), key=lambda x: x["name"]):
        size_mb = int(f.get("size", 0)) / (1024 * 1024) if "size" in f else 0
        kind = "DIR " if f["mimeType"] == FOLDER_MIME else f"{size_mb:7.1f}MB"
        print(f"{kind}  {f['name']}")


def cmd_push(local_path: str, drive_rel_path: str):
    svc = get_service()
    lp = Path(local_path)
    if not lp.exists():
        raise FileNotFoundError(local_path)
    parts = drive_rel_path.strip("/").split("/")
    parent_id = resolve_dir(svc, "/".join(parts[:-1]), create=True)
    fname = parts[-1]
    existing = find_child(svc, parent_id, fname, folder_only=False)

    t0 = time.time()
    media = MediaFileUpload(str(lp), resumable=True, chunksize=CHUNK_SIZE)
    if existing:
        req = svc.files().update(fileId=existing["id"], media_body=media)
    else:
        req = svc.files().create(body={"name": fname, "parents": [parent_id]}, media_body=media, fields="id")

    resp = None
    while resp is None:
        status, resp = req.next_chunk()
        if status:
            print(f"  upload {fname}: {status.progress() * 100:.1f}%", flush=True)
    dt = time.time() - t0
    mb = lp.stat().st_size / (1024 * 1024)
    print(f"PUSH OK: {fname} ({mb:.1f} MB) -> {ROOT_NAME}/{drive_rel_path} in {dt:.1f}s ({mb/max(dt,0.1):.1f} MB/s)", flush=True)


def cmd_pull(drive_rel_path: str, local_path: str):
    creds = get_creds()
    svc = build("drive", "v3", credentials=creds, cache_discovery=False)
    parts = drive_rel_path.strip("/").split("/")
    parent_id = resolve_dir(svc, "/".join(parts[:-1]), create=False)
    fname = parts[-1]
    hit = find_child(svc, parent_id, fname, folder_only=False)
    if not hit:
        raise FileNotFoundError(f"Drive file not found: {ROOT_NAME}/{drive_rel_path}")

    total_size = int(hit.get("size", 0))
    lp = Path(local_path)
    lp.parent.mkdir(parents=True, exist_ok=True)
    t0 = time.time()

    # Multi-threaded Range download for large files (>64MB)
    if total_size > 64 * 1024 * 1024:
        url = f"https://www.googleapis.com/drive/v3/files/{hit['id']}?alt=media"
        headers = {"Authorization": f"Bearer {creds.token}"}
        workers = 6
        part_size = (total_size + workers - 1) // workers
        ranges = [(i * part_size, min((i + 1) * part_size - 1, total_size - 1)) for i in range(workers)]
        with open(lp, "wb") as f:
            f.truncate(total_size)

        def fetch_range(idx_range):
            idx, (start, end) = idx_range
            if start > end:
                return
            r_headers = dict(headers)
            r_headers["Range"] = f"bytes={start}-{end}"
            with requests.get(url, headers=r_headers, stream=True, timeout=120) as r:
                r.raise_for_status()
                with open(lp, "r+b") as fh:
                    fh.seek(start)
                    for chunk in r.iter_content(chunk_size=4 * 1024 * 1024):
                        if chunk:
                            fh.write(chunk)
            print(f"  part {idx+1}/{workers} done ({(end-start+1)/(1024*1024):.0f} MB)", flush=True)

        with concurrent.futures.ThreadPoolExecutor(max_workers=workers) as ex:
            list(ex.map(fetch_range, enumerate(ranges)))
    else:
        req = svc.files().get_media(fileId=hit["id"])
        with open(lp, "wb") as fh:
            downloader = MediaIoBaseDownload(fh, req, chunksize=CHUNK_SIZE)
            done = False
            while not done:
                status, done = downloader.next_chunk()
                if status:
                    print(f"  download {fname}: {status.progress() * 100:.1f}%", flush=True)

    dt = time.time() - t0
    mb = lp.stat().st_size / (1024 * 1024)
    print(f"PULL OK: {ROOT_NAME}/{drive_rel_path} ({mb:.1f} MB) -> {local_path} in {dt:.1f}s ({mb/max(dt,0.1):.1f} MB/s)", flush=True)


def cmd_fetch_to_drive(url: str, drive_rel_path: str, auth_header: str = ""):
    fname = drive_rel_path.strip("/").split("/")[-1]
    tmp_file = f"/tmp/{fname}"
    print(f"Fetching {url} -> {tmp_file} ...", flush=True)
    t0 = time.time()
    cmd = ["curl", "-fL", "--retry", "3", "-o", tmp_file]
    if auth_header:
        cmd += ["-H", auth_header]
    cmd.append(url)
    subprocess.run(cmd, check=True)
    dt = time.time() - t0
    mb = Path(tmp_file).stat().st_size / (1024 * 1024)
    print(f"FETCH OK: {fname} ({mb:.1f} MB) in {dt:.1f}s ({mb/max(dt,0.1):.1f} MB/s)", flush=True)
    cmd_push(tmp_file, drive_rel_path)
    os.remove(tmp_file)


if __name__ == "__main__":
    cmd = sys.argv[1] if len(sys.argv) > 1 else ""
    if cmd == "ls":
        cmd_ls(sys.argv[2] if len(sys.argv) > 2 else "")
    elif cmd == "push":
        cmd_push(sys.argv[2], sys.argv[3])
    elif cmd == "pull":
        cmd_pull(sys.argv[2], sys.argv[3])
    elif cmd == "fetch":
        auth = sys.argv[4] if len(sys.argv) > 4 else ""
        cmd_fetch_to_drive(sys.argv[2], sys.argv[3], auth)
    else:
        raise SystemExit("Usage: drive_sync.py ls|push|pull|fetch ...")

#!/usr/bin/env python3
"""JSON CLI helper for Go backend to manage acc1's Google Drive AI_Studio warehouse."""
import json
import sys
from pathlib import Path

from google.auth.transport.requests import Request
from google.oauth2.credentials import Credentials
from googleapiclient.discovery import build
from googleapiclient.http import MediaIoBaseDownload

BASE_DIR = Path("/home/lxz/service/colabui")
TOKEN_FILE = BASE_DIR / "accounts" / "acc1" / "drive_token.json"
SCOPES = ["https://www.googleapis.com/auth/drive"]
FOLDER_MIME = "application/vnd.google-apps.folder"
MODEL_CATS = [
    "checkpoints",
    "diffusion_models",
    "text_encoders",
    "clip_vision",
    "vae",
    "loras",
    "controlnet",
    "upscale_models",
    "embeddings",
    "whisper",
]


def get_service():
    creds = Credentials.from_authorized_user_file(str(TOKEN_FILE), SCOPES)
    if creds.expired and creds.refresh_token:
        creds.refresh(Request())
        TOKEN_FILE.write_text(creds.to_json())
    return build("drive", "v3", credentials=creds, cache_discovery=False)


def find_folder(svc, parent_id: str, name: str):
    q = f"name = '{name}' and '{parent_id}' in parents and mimeType = '{FOLDER_MIME}' and trashed = false"
    files = svc.files().list(q=q, fields="files(id, name)", pageSize=5).execute().get("files", [])
    return files[0]["id"] if files else None


def ensure_folder(svc, parent_id: str, name: str):
    fid = find_folder(svc, parent_id, name)
    if fid:
        return fid
    return svc.files().create(body={"name": name, "mimeType": FOLDER_MIME, "parents": [parent_id]}, fields="id").execute()["id"]


def cmd_quota():
    svc = get_service()
    about = svc.about().get(fields="user(emailAddress,displayName),storageQuota").execute()
    q = about.get("storageQuota", {})
    print(
        json.dumps(
            {
                "email": about.get("user", {}).get("emailAddress", ""),
                "used_bytes": int(q.get("usage", 0)),
                "limit_bytes": int(q.get("limit", 0)),
            }
        )
    )


def cmd_models():
    svc = get_service()
    ai_id = find_folder(svc, "root", "AI_Studio")
    models_id = find_folder(svc, ai_id, "models") if ai_id else None
    result = {}
    if not models_id:
        print(json.dumps(result))
        return

    cats = svc.files().list(
        q=f"'{models_id}' in parents and mimeType = '{FOLDER_MIME}' and trashed = false",
        fields="files(id, name)",
        pageSize=50,
    ).execute().get("files", [])
    cat_map = {c["name"]: c["id"] for c in cats}

    for cat in MODEL_CATS:
        cid = cat_map.get(cat)
        if not cid:
            result[cat] = []
            continue
        files = svc.files().list(
            q=f"'{cid}' in parents and mimeType != '{FOLDER_MIME}' and trashed = false",
            fields="files(id, name, size, modifiedTime, webViewLink)",
            pageSize=200,
        ).execute().get("files", [])
        result[cat] = [
            {
                "id": f["id"],
                "name": f["name"],
                "category": cat,
                "size_bytes": int(f.get("size", 0)),
                "modified_time": f.get("modifiedTime", ""),
                "web_view_link": f.get("webViewLink", ""),
            }
            for f in sorted(files, key=lambda x: x["name"].lower())
        ]

    # Also surface existing cached Whisper models stored under AI_Studio/whisper/models
    whisper_id = find_folder(svc, ai_id, "whisper") if ai_id else None
    w_models_id = find_folder(svc, whisper_id, "models") if whisper_id else None
    if w_models_id:
        w_files = svc.files().list(
            q=f"'{w_models_id}' in parents and mimeType != '{FOLDER_MIME}' and trashed = false",
            fields="files(id, name, size, modifiedTime, webViewLink)",
            pageSize=200,
        ).execute().get("files", [])
        seen_ids = {x["id"] for x in result.get("whisper", [])}
        extra = []
        for f in sorted(w_files, key=lambda x: x["name"].lower()):
            if f["id"] not in seen_ids:
                extra.append({
                    "id": f["id"],
                    "name": f["name"],
                    "category": "whisper",
                    "size_bytes": int(f.get("size", 0)),
                    "modified_time": f.get("modifiedTime", ""),
                    "web_view_link": f.get("webViewLink", ""),
                })
        # Also include uncompressed Whisper model folders (e.g. AI_Studio/whisper/models/small/)
        w_dirs = svc.files().list(
            q=f"'{w_models_id}' in parents and mimeType = '{FOLDER_MIME}' and trashed = false",
            fields="files(id, name, modifiedTime, webViewLink)",
            pageSize=50,
        ).execute().get("files", [])
        for d in sorted(w_dirs, key=lambda x: x["name"].lower()):
            if d["id"] in seen_ids:
                continue
            children = svc.files().list(
                q=f"'{d['id']}' in parents and mimeType != '{FOLDER_MIME}' and trashed = false",
                fields="files(id, size)",
                pageSize=50,
            ).execute().get("files", [])
            total_sz = sum(int(c.get("size", 0)) for c in children)
            extra.append({
                "id": d["id"],
                "name": d["name"],
                "category": "whisper",
                "size_bytes": total_sz,
                "modified_time": d.get("modifiedTime", ""),
                "web_view_link": d.get("webViewLink", ""),
            })
        result["whisper"] = result.get("whisper", []) + extra

    print(json.dumps(result))


def cmd_rename(file_id: str, new_name: str):
    new_name = new_name.strip()
    if not new_name or "/" in new_name or "\\" in new_name or ".." in new_name:
        raise SystemExit("非法文件名")
    svc = get_service()
    updated = svc.files().update(
        fileId=file_id,
        body={"name": new_name},
        fields="id, name, size, modifiedTime",
    ).execute()
    print(json.dumps({"ok": True, "file": updated}))


def cmd_move(file_id: str, target_cat: str):
    if target_cat not in MODEL_CATS:
        raise SystemExit(f"不支持的模型分类: {target_cat}")
    svc = get_service()
    ai_id = ensure_folder(svc, "root", "AI_Studio")
    models_id = ensure_folder(svc, ai_id, "models")
    target_id = ensure_folder(svc, models_id, target_cat)

    meta = svc.files().get(fileId=file_id, fields="parents, name").execute()
    prev_parents = ",".join(meta.get("parents", []))
    updated = svc.files().update(
        fileId=file_id,
        addParents=target_id,
        removeParents=prev_parents,
        fields="id, name, parents",
    ).execute()
    print(json.dumps({"ok": True, "file": updated, "category": target_cat}))


def cmd_delete(file_id: str):
    svc = get_service()
    svc.files().delete(fileId=file_id).execute()
    print(json.dumps({"ok": True, "id": file_id}))


def cmd_outputs():
    svc = get_service()
    ai_id = find_folder(svc, "root", "AI_Studio")
    out_id = find_folder(svc, ai_id, "output") if ai_id else None
    items = []
    if not out_id:
        print(json.dumps(items))
        return

    day_dirs = svc.files().list(
        q=f"'{out_id}' in parents and mimeType = '{FOLDER_MIME}' and trashed = false",
        fields="files(id, name)",
        orderBy="name desc",
        pageSize=30,
    ).execute().get("files", [])

    def walk_folder(folder_id: str, label: str, depth: int):
        children = svc.files().list(
            q=f"'{folder_id}' in parents and trashed = false",
            fields="files(id, name, size, mimeType, createdTime)",
            orderBy="createdTime desc",
            pageSize=100,
        ).execute().get("files", [])
        for f in children:
            if f.get("mimeType") == FOLDER_MIME:
                if depth < 3:
                    walk_folder(f["id"], f"{label}/{f['name']}", depth + 1)
                continue
            items.append(
                {
                    "id": f["id"],
                    "day": label,
                    "name": f["name"],
                    "size_bytes": int(f.get("size", 0)),
                    "mime_type": f.get("mimeType", "image/png"),
                    "created_time": f.get("createdTime", ""),
                }
            )

    for d in day_dirs:
        walk_folder(d["id"], d["name"], 1)
    items.sort(key=lambda x: x.get("created_time", ""), reverse=True)
    print(json.dumps(items))


def cmd_output_folder(day_str: str, subdir: str = ""):
    creds = Credentials.from_authorized_user_file(str(TOKEN_FILE), SCOPES)
    if not creds.valid and creds.refresh_token:
        creds.refresh(Request())
        TOKEN_FILE.write_text(creds.to_json())
    svc = build("drive", "v3", credentials=creds, cache_discovery=False)
    ai_id = ensure_folder(svc, "root", "AI_Studio")
    out_id = ensure_folder(svc, ai_id, "output")
    cur_id = ensure_folder(svc, out_id, day_str.strip() or "misc")
    rel_parts = [day_str.strip() or "misc"]
    for part in subdir.replace("\\", "/").split("/"):
        p = part.strip()
        if not p or p in (".", ".."):
            continue
        cur_id = ensure_folder(svc, cur_id, p)
        rel_parts.append(p)
    print(json.dumps({
        "access_token": creds.token,
        "folder_id": cur_id,
        "drive_path": "output/" + "/".join(rel_parts),
    }))


def cmd_download(file_id: str, dst_path: str):
    svc = get_service()
    req = svc.files().get_media(fileId=file_id)
    Path(dst_path).parent.mkdir(parents=True, exist_ok=True)
    with open(dst_path, "wb") as fh:
        downloader = MediaIoBaseDownload(fh, req, chunksize=10 * 1024 * 1024)
        done = False
        while not done:
            _, done = downloader.next_chunk()
    print(json.dumps({"ok": True, "path": dst_path}))


def cmd_workflows_list():
    creds = Credentials.from_authorized_user_file(str(TOKEN_FILE), SCOPES)
    if not creds.valid and creds.refresh_token:
        creds.refresh(Request())
        TOKEN_FILE.write_text(creds.to_json())
    svc = build("drive", "v3", credentials=creds, cache_discovery=False)
    ai_id = ensure_folder(svc, "root", "AI_Studio")
    wf_id = ensure_folder(svc, ai_id, "workflows")
    items = []

    def walk(fid: str, prefix: str, depth: int):
        children = svc.files().list(
            q=f"'{fid}' in parents and trashed = false",
            fields="files(id, name, size, mimeType, modifiedTime)",
            pageSize=200,
        ).execute().get("files", [])
        for f in children:
            name = f.get("name", "")
            if not name or name.startswith("."):
                continue
            rel = f"{prefix}/{name}" if prefix else name
            if f.get("mimeType") == FOLDER_MIME:
                if depth < 4:
                    walk(f["id"], rel, depth + 1)
                continue
            if name.lower().endswith(".json"):
                items.append({
                    "id": f["id"],
                    "rel_path": rel,
                    "size_bytes": int(f.get("size", 0)),
                    "modified_time": f.get("modifiedTime", ""),
                })

    walk(wf_id, "", 1)
    print(json.dumps({
        "access_token": creds.token,
        "root_id": wf_id,
        "files": items,
    }))


def cmd_workflow_target(rel_path: str):
    creds = Credentials.from_authorized_user_file(str(TOKEN_FILE), SCOPES)
    if not creds.valid and creds.refresh_token:
        creds.refresh(Request())
        TOKEN_FILE.write_text(creds.to_json())
    svc = build("drive", "v3", credentials=creds, cache_discovery=False)
    ai_id = ensure_folder(svc, "root", "AI_Studio")
    cur_id = ensure_folder(svc, ai_id, "workflows")

    parts = [p.strip() for p in rel_path.replace("\\", "/").split("/") if p.strip() and p.strip() not in (".", "..")]
    if not parts:
        raise SystemExit("非法工作流路径")
    fname = parts[-1]
    for d in parts[:-1]:
        cur_id = ensure_folder(svc, cur_id, d)

    safe_name = fname.replace("'", "\\'")
    q = f"name = '{safe_name}' and '{cur_id}' in parents and mimeType != '{FOLDER_MIME}' and trashed = false"
    existing = svc.files().list(q=q, fields="files(id, name)", pageSize=5).execute().get("files", [])
    file_id = existing[0]["id"] if existing else ""
    print(json.dumps({
        "access_token": creds.token,
        "folder_id": cur_id,
        "file_id": file_id,
        "name": fname,
    }))


def cmd_plugins_list():
    creds = Credentials.from_authorized_user_file(str(TOKEN_FILE), SCOPES)
    if not creds.valid and creds.refresh_token:
        creds.refresh(Request())
        TOKEN_FILE.write_text(creds.to_json())
    svc = build("drive", "v3", credentials=creds, cache_discovery=False)
    ai_id = ensure_folder(svc, "root", "AI_Studio")
    pl_id = ensure_folder(svc, ai_id, "custom_nodes")
    children = svc.files().list(
        q=f"'{pl_id}' in parents and mimeType != '{FOLDER_MIME}' and trashed = false",
        fields="files(id, name, size, modifiedTime)",
        pageSize=200,
    ).execute().get("files", [])
    items = []
    for f in sorted(children, key=lambda x: x.get("name", "").lower()):
        name = f.get("name", "")
        if not name or name.startswith(".") or not name.lower().endswith(".zip"):
            continue
        items.append({
            "id": f["id"],
            "name": name,
            "size_bytes": int(f.get("size", 0)),
            "modified_time": f.get("modifiedTime", ""),
        })
    print(json.dumps({
        "access_token": creds.token,
        "root_id": pl_id,
        "files": items,
    }))


def cmd_plugin_target(filename: str):
    fname = filename.strip()
    if not fname or "/" in fname or "\\" in fname or ".." in fname or not fname.lower().endswith(".zip"):
        raise SystemExit("非法插件文件名")
    creds = Credentials.from_authorized_user_file(str(TOKEN_FILE), SCOPES)
    if not creds.valid and creds.refresh_token:
        creds.refresh(Request())
        TOKEN_FILE.write_text(creds.to_json())
    svc = build("drive", "v3", credentials=creds, cache_discovery=False)
    ai_id = ensure_folder(svc, "root", "AI_Studio")
    pl_id = ensure_folder(svc, ai_id, "custom_nodes")
    safe_name = fname.replace("'", "\\'")
    q = f"name = '{safe_name}' and '{pl_id}' in parents and mimeType != '{FOLDER_MIME}' and trashed = false"
    existing = svc.files().list(q=q, fields="files(id, name)", pageSize=5).execute().get("files", [])
    print(json.dumps({
        "access_token": creds.token,
        "folder_id": pl_id,
        "file_id": existing[0]["id"] if existing else "",
        "name": fname,
    }))


def cmd_model_target(category: str, filename: str):
    if category not in MODEL_CATS:
        raise SystemExit(f"不支持的模型分类: {category}")
    fname = filename.strip()
    if not fname or "/" in fname or "\\" in fname or ".." in fname:
        raise SystemExit("非法文件名")
    creds = Credentials.from_authorized_user_file(str(TOKEN_FILE), SCOPES)
    if not creds.valid and creds.refresh_token:
        creds.refresh(Request())
        TOKEN_FILE.write_text(creds.to_json())
    svc = build("drive", "v3", credentials=creds, cache_discovery=False)
    ai_id = ensure_folder(svc, "root", "AI_Studio")
    models_id = ensure_folder(svc, ai_id, "models")
    cat_id = ensure_folder(svc, models_id, category)
    safe_name = fname.replace("'", "\\'")
    q = f"name = '{safe_name}' and '{cat_id}' in parents and mimeType != '{FOLDER_MIME}' and trashed = false"
    existing = svc.files().list(q=q, fields="files(id, name)", pageSize=5).execute().get("files", [])
    print(json.dumps({
        "access_token": creds.token,
        "folder_id": cat_id,
        "file_id": existing[0]["id"] if existing else "",
        "name": fname,
        "category": category,
    }))


def cmd_token():
    creds = Credentials.from_authorized_user_file(str(TOKEN_FILE), SCOPES)
    if not creds.valid and creds.refresh_token:
        creds.refresh(Request())
        TOKEN_FILE.write_text(creds.to_json())
    svc = build("drive", "v3", credentials=creds, cache_discovery=False)
    zip_id = ""
    zip_size = 0
    wheels_id = ""
    wheels_size = 0
    try:
        root_id = find_folder(svc, "root", "AI_Studio")
        env_id = find_folder(svc, root_id, "env") if root_id else None
        if env_id:
            q = f"'{env_id}' in parents and trashed = false"
            files = svc.files().list(q=q, fields="files(id, name, size)", pageSize=20).execute().get("files", [])
            for f in files:
                if f.get("name") == "comfyui-fixed.zip":
                    zip_id = f["id"]
                    zip_size = int(f.get("size", 0))
                elif f.get("name") == "comfyui-wheels.tar.gz":
                    wheels_id = f["id"]
                    wheels_size = int(f.get("size", 0))
    except Exception:
        pass
    print(json.dumps({
        "access_token": creds.token,
        "env_comfyui_id": zip_id,
        "env_comfyui_size": zip_size,
        "env_wheels_id": wheels_id,
        "env_wheels_size": wheels_size,
    }))


def cmd_whisper_list():
    creds = Credentials.from_authorized_user_file(str(TOKEN_FILE), SCOPES)
    if not creds.valid and creds.refresh_token:
        creds.refresh(Request())
        TOKEN_FILE.write_text(creds.to_json())
    svc = build("drive", "v3", credentials=creds, cache_discovery=False)
    root_id = find_folder(svc, "root", "AI_Studio")
    whisper_id = find_folder(svc, root_id, "whisper") if root_id else None
    result = {"access_token": creds.token, "models": [], "wheels": []}
    if whisper_id:
        for sub in ("models", "wheels"):
            sid = find_folder(svc, whisper_id, sub)
            if not sid:
                continue
            q = f"'{sid}' in parents and trashed = false"
            files = svc.files().list(q=q, fields="files(id, name, size, mimeType)", pageSize=100).execute().get("files", [])
            entries = []
            for f in files:
                if f.get("mimeType") == FOLDER_MIME:
                    children = svc.files().list(
                        q=f"'{f['id']}' in parents and mimeType != '{FOLDER_MIME}' and trashed = false",
                        fields="files(id, name, size)",
                        pageSize=50,
                    ).execute().get("files", [])
                    total_sz = sum(int(c.get("size", 0)) for c in children)
                    entries.append({
                        "id": f["id"],
                        "name": f["name"],
                        "size_bytes": total_sz,
                        "is_dir": True,
                        "files": [{"id": c["id"], "name": c["name"], "size_bytes": int(c.get("size", 0))} for c in children],
                    })
                else:
                    entries.append({"id": f["id"], "name": f["name"], "size_bytes": int(f.get("size", 0))})
            result[sub] = entries
    print(json.dumps(result))


def cmd_whisper_target(subdir: str, filename: str):
    if subdir not in ("models", "wheels"):
        raise SystemExit("Invalid whisper subdir")
    creds = Credentials.from_authorized_user_file(str(TOKEN_FILE), SCOPES)
    if not creds.valid and creds.refresh_token:
        creds.refresh(Request())
        TOKEN_FILE.write_text(creds.to_json())
    svc = build("drive", "v3", credentials=creds, cache_discovery=False)
    root_id = ensure_folder(svc, "root", "AI_Studio")
    whisper_id = ensure_folder(svc, root_id, "whisper")
    sub_id = ensure_folder(svc, whisper_id, subdir)
    parts = [seg.strip() for seg in filename.strip().replace("\\", "/").split("/") if seg.strip() and seg.strip() not in (".", "..")]
    if not parts:
        raise SystemExit("Invalid whisper filename")
    target_folder_id = sub_id
    if len(parts) >= 2:
        target_folder_id = ensure_folder(svc, sub_id, parts[-2])
    safe_name = parts[-1]
    q = f"'{target_folder_id}' in parents and name = '{safe_name.replace(chr(39), chr(92)+chr(39))}' and trashed = false"
    existing = svc.files().list(q=q, fields="files(id, name)", pageSize=5).execute().get("files", [])
    print(json.dumps({
        "access_token": creds.token,
        "folder_id": target_folder_id,
        "file_id": existing[0]["id"] if existing else "",
        "name": safe_name,
        "subdir": subdir,
    }))


if __name__ == "__main__":
    cmd = sys.argv[1] if len(sys.argv) > 1 else ""
    if cmd == "quota":
        cmd_quota()
    elif cmd == "models":
        cmd_models()
    elif cmd == "rename" and len(sys.argv) >= 4:
        cmd_rename(sys.argv[2], sys.argv[3])
    elif cmd == "move" and len(sys.argv) >= 4:
        cmd_move(sys.argv[2], sys.argv[3])
    elif cmd == "delete" and len(sys.argv) >= 3:
        cmd_delete(sys.argv[2])
    elif cmd == "outputs":
        cmd_outputs()
    elif cmd == "download" and len(sys.argv) >= 4:
        cmd_download(sys.argv[2], sys.argv[3])
    elif cmd == "token":
        cmd_token()
    elif cmd == "output_folder" and len(sys.argv) >= 3:
        cmd_output_folder(sys.argv[2], sys.argv[3] if len(sys.argv) >= 4 else "")
    elif cmd == "workflows_list":
        cmd_workflows_list()
    elif cmd == "workflow_target" and len(sys.argv) >= 3:
        cmd_workflow_target(sys.argv[2])
    elif cmd == "plugins_list":
        cmd_plugins_list()
    elif cmd == "plugin_target" and len(sys.argv) >= 3:
        cmd_plugin_target(sys.argv[2])
    elif cmd == "model_target" and len(sys.argv) >= 4:
        cmd_model_target(sys.argv[2], sys.argv[3])
    elif cmd == "whisper_list":
        cmd_whisper_list()
    elif cmd == "whisper_target" and len(sys.argv) >= 4:
        cmd_whisper_target(sys.argv[2], sys.argv[3])
    else:
        raise SystemExit("Usage: drive_api.py quota|models|rename|move|delete|outputs|download|token|output_folder|workflows_list|workflow_target|plugins_list|plugin_target|model_target|whisper_list|whisper_target ...")

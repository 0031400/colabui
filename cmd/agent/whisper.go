package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const (
	whisperWheelsArchive = "whisper_wheels.tar.gz"
	whisperModelsRoot    = "/content/whisper_models"
)

type whisperDriveFile struct {
	ID        string             `json:"id"`
	Name      string             `json:"name"`
	SizeBytes int64              `json:"size_bytes"`
	IsDir     bool               `json:"is_dir,omitempty"`
	Files     []whisperDriveFile `json:"files,omitempty"`
}

type whisperAssetsResp struct {
	AccessToken string             `json:"access_token"`
	Models      []whisperDriveFile `json:"models"`
	Wheels      []whisperDriveFile `json:"wheels"`
}

type whisperTargetResp struct {
	AccessToken string `json:"access_token"`
	FolderID    string `json:"folder_id"`
	FileID      string `json:"file_id"`
	Name        string `json:"name"`
	Subdir      string `json:"subdir"`
}

func fetchWhisperAssets(ctx context.Context) (*whisperAssetsResp, error) {
	u := fmt.Sprintf("%s/api/agent/whisper/assets?%s", publicURL, authQuery())
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := apiClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("whisper assets HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var out whisperAssetsResp
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	return &out, nil
}

func fetchWhisperUploadTarget(ctx context.Context, subdir, filename string) (*whisperTargetResp, error) {
	body, _ := json.Marshal(map[string]string{"subdir": subdir, "filename": filename})
	u := fmt.Sprintf("%s/api/agent/whisper/upload-target?%s", publicURL, authQuery())
	req, err := http.NewRequestWithContext(ctx, "POST", u, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := apiClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("whisper upload-target HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var out whisperTargetResp
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	return &out, nil
}

func uploadWhisperAssetToDrive(ctx context.Context, cmdID, subdir, driveName, localPath string) {
	target, err := fetchWhisperUploadTarget(ctx, subdir, driveName)
	if err != nil {
		postEvent(cmdID, AgentEvent{Type: "log", Log: fmt.Sprintf("跳过缓存上传到 Drive (%s/%s): %v", subdir, driveName, err)})
		return
	}
	_, err = uploadResumableToDrive(ctx, target.AccessToken, target.FolderID, target.FileID, driveName, localPath)
	if err != nil {
		postEvent(cmdID, AgentEvent{Type: "log", Log: fmt.Sprintf("上传缓存到 Drive 失败 (%s/%s): %v", subdir, driveName, err)})
		return
	}
	postEvent(cmdID, AgentEvent{Type: "log", Log: fmt.Sprintf("已缓存到 Drive: AI_Studio/whisper/%s/%s", subdir, driveName)})
}

func safeModelKey(model string) string {
	m := strings.TrimSpace(model)
	if m == "" {
		return "large-v3-turbo"
	}
	m = strings.ReplaceAll(m, "/", "_")
	m = strings.ReplaceAll(m, "\\", "_")
	return m
}

func findDriveFile(list []whisperDriveFile, name string) (whisperDriveFile, bool) {
	for _, f := range list {
		if f.Name == name {
			return f, true
		}
	}
	return whisperDriveFile{}, false
}

const whisperPyScript = `import json, os, subprocess, sys
import numpy as np
from faster_whisper import WhisperModel

cfg = json.loads(sys.argv[1])
audio_path = cfg["audio_path"]
out_dir = cfg["out_dir"]
model_path = cfg["model_path"]
model_name = cfg.get("model") or "large-v3-turbo"
compute_type = cfg.get("compute_type") or "float16"
lang = cfg.get("language") or "zh"
if lang == "auto":
    lang = None
vad_filter = bool(cfg.get("vad_filter", True))
initial_prompt = (cfg.get("initial_prompt") or "").strip() or None

def load_audio_ffmpeg(path, sr=16000):
    cmd = [
        "ffmpeg", "-nostdin", "-threads", "0", "-i", path,
        "-f", "f32le", "-ac", "1", "-acodec", "pcm_f32le", "-ar", str(sr), "-"
    ]
    res = subprocess.run(cmd, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    if res.returncode != 0:
        err = res.stderr.decode("utf-8", errors="replace").strip()
        raise RuntimeError(f"ffmpeg 解码失败: {err[-400:]}")
    return np.frombuffer(res.stdout, dtype=np.float32)

device = "cuda"
try:
    import torch
    if not torch.cuda.is_available():
        device = "cpu"
        if compute_type in ("float16", "int8_float16"):
            compute_type = "int8"
except Exception:
    pass

print(json.dumps({"type": "stage", "pct": 22, "msg": f"正在加载模型 {model_name} ({device}/{compute_type})..."}), flush=True)
model = WhisperModel(model_path, device=device, compute_type=compute_type)

print(json.dumps({"type": "stage", "pct": 24, "msg": "正在使用 ffmpeg 解码音频..."}), flush=True)
audio_arr = load_audio_ffmpeg(audio_path, 16000)

print(json.dumps({"type": "stage", "pct": 26, "msg": "模型就绪，开始语音识别..."}), flush=True)
segments, info = model.transcribe(
    audio_arr,
    language=lang,
    vad_filter=vad_filter,
    initial_prompt=initial_prompt,
)

total_dur = float(getattr(info, "duration", 0.0) or 0.0)
detected = getattr(info, "language", "") or (lang or "")

def fmt_ts(t):
    if t < 0:
        t = 0.0
    h = int(t // 3600)
    m = int((t % 3600) // 60)
    s = t % 60
    return f"{h:02d}:{m:02d}:{s:06.3f}".replace(".", ",")

txt_path = os.path.join(out_dir, "transcript.txt")
srt_path = os.path.join(out_dir, "transcript.srt")
count = 0
last_pct = 26

with open(txt_path, "w", encoding="utf-8") as ft, open(srt_path, "w", encoding="utf-8") as fs:
    for seg in segments:
        text = seg.text.strip()
        if not text:
            continue
        count += 1
        ft.write(text + "\n")
        fs.write(f"{count}\n{fmt_ts(seg.start)} --> {fmt_ts(seg.end)}\n{text}\n\n")
        if total_dur > 0:
            pct = 26 + int(min(1.0, seg.end / total_dur) * 69)
            if pct >= last_pct + 2 or count == 1:
                last_pct = pct
                print(json.dumps({
                    "type": "progress",
                    "pct": pct,
                    "msg": f"识别中 {int(seg.end)}s / {int(total_dur)}s ({count} 段)",
                    "line": f"[{fmt_ts(seg.start)}] {text[:80]}",
                }), flush=True)

meta = {
    "detected_lang": detected,
    "duration": total_dur,
    "segments": count,
}
with open(os.path.join(out_dir, "meta.json"), "w", encoding="utf-8") as fm:
    json.dump(meta, fm, ensure_ascii=False)

print(json.dumps({"type": "done", "pct": 96, "meta": meta}), flush=True)
`

func collectNvidiaLibDirs(ctx context.Context) string {
	py := `import glob, site, os
dirs = []
for sp in site.getsitepackages() + [site.getusersitepackages()]:
    for p in glob.glob(os.path.join(sp, "nvidia", "*", "lib")):
        if os.path.isdir(p) and p not in dirs:
            dirs.append(p)
print(":".join(dirs))`
	out, err := exec.CommandContext(ctx, "python3", "-c", py).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func hasLibCublas12(ctx context.Context) bool {
	py := `import glob, site, os, ctypes
found = False
try:
    ctypes.CDLL("libcublas.so.12")
    found = True
except OSError:
    pass
if not found:
    for sp in site.getsitepackages() + [site.getusersitepackages()]:
        if glob.glob(os.path.join(sp, "nvidia", "cublas", "lib", "libcublas.so.12*")):
            found = True
            break
raise SystemExit(0 if found else 1)`
	return exec.CommandContext(ctx, "python3", "-c", py).Run() == nil
}

func ensureWhisperDepsFromDrive(ctx context.Context, cmdID string, assets *whisperAssetsResp, needYtDlp bool) error {
	needFW := exec.CommandContext(ctx, "python3", "-c", "import faster_whisper").Run() != nil
	_, ytErr := exec.LookPath("yt-dlp")
	needYT := needYtDlp && ytErr != nil
	needCu12 := !hasLibCublas12(ctx)
	if !needFW && !needYT && !needCu12 {
		return nil
	}

	tmpDir := "/content/whisper_wheels_tmp"
	_ = os.RemoveAll(tmpDir)
	_ = os.MkdirAll(tmpDir, 0o755)
	defer os.RemoveAll(tmpDir)

	// 1. If only libcublas.so.12 is missing (e.g. Colab CUDA 13 image), install nvidia-cublas-cu12 quickly
	if !needFW && !needYT && needCu12 {
		postEvent(cmdID, AgentEvent{Type: "progress", Percent: 8, Log: "正在补装 CUDA 12 运行库 (nvidia-cublas-cu12)..."})
		if out, err := exec.CommandContext(ctx, "python3", "-m", "pip", "install", "-q", "nvidia-cublas-cu12").CombinedOutput(); err != nil {
			return fmt.Errorf("安装 nvidia-cublas-cu12 失败: %s", strings.TrimSpace(string(out)))
		}
		postEvent(cmdID, AgentEvent{Type: "log", Log: "已安装 nvidia-cublas-cu12"})
		return nil
	}

	// 2. Try restoring wheels archive from Drive
	if assets != nil {
		if wf, ok := findDriveFile(assets.Wheels, whisperWheelsArchive); ok && wf.ID != "" {
			postEvent(cmdID, AgentEvent{Type: "progress", Percent: 4, Log: "正在从 Drive 拉取 Whisper 依赖库..."})
			archivePath := filepath.Join(tmpDir, whisperWheelsArchive)
			if err := downloadDriveFile(ctx, assets.AccessToken, wf.ID, archivePath, wf.SizeBytes, nil); err == nil {
				extractDir := filepath.Join(tmpDir, "wheels")
				_ = os.MkdirAll(extractDir, 0o755)
				if err := exec.CommandContext(ctx, "tar", "-xzf", archivePath, "-C", extractDir).Run(); err == nil {
					instArgs := []string{"-m", "pip", "install", "-q", "--no-index", "--find-links", extractDir, "faster-whisper", "yt-dlp"}
					if out, err := exec.CommandContext(ctx, "python3", instArgs...).CombinedOutput(); err == nil {
						postEvent(cmdID, AgentEvent{Type: "log", Log: "已从 Drive 离线安装 faster-whisper + yt-dlp"})
						if !hasLibCublas12(ctx) {
							postEvent(cmdID, AgentEvent{Type: "progress", Percent: 8, Log: "正在补装 CUDA 12 运行库 (nvidia-cublas-cu12)..."})
							_, _ = exec.CommandContext(ctx, "python3", "-m", "pip", "install", "-q", "nvidia-cublas-cu12").CombinedOutput()
						}
						return nil
					} else {
						postEvent(cmdID, AgentEvent{Type: "log", Log: "Drive 离线依赖安装未完整成功，回退到 PyPI: " + strings.TrimSpace(string(out))})
					}
				}
			}
		}
	}

	// 3. Fallback to PyPI download + install, then archive wheels to Drive
	postEvent(cmdID, AgentEvent{Type: "progress", Percent: 5, Log: "正在下载并安装 faster-whisper + yt-dlp + nvidia-cublas-cu12（首次完成后将缓存到 Drive）..."})
	dlDir := filepath.Join(tmpDir, "dl_wheels")
	_ = os.MkdirAll(dlDir, 0o755)
	if out, err := exec.CommandContext(ctx, "python3", "-m", "pip", "download", "-q", "-d", dlDir, "faster-whisper", "yt-dlp", "nvidia-cublas-cu12").CombinedOutput(); err == nil {
		if out2, err2 := exec.CommandContext(ctx, "python3", "-m", "pip", "install", "-q", "--no-index", "--find-links", dlDir, "faster-whisper", "yt-dlp", "nvidia-cublas-cu12").CombinedOutput(); err2 != nil {
			postEvent(cmdID, AgentEvent{Type: "log", Log: "离线安装失败，改用在线安装: " + strings.TrimSpace(string(out2))})
			if out3, err3 := exec.CommandContext(ctx, "python3", "-m", "pip", "install", "-q", "faster-whisper", "yt-dlp", "nvidia-cublas-cu12").CombinedOutput(); err3 != nil {
				return fmt.Errorf("安装依赖失败: %s", strings.TrimSpace(string(out3)))
			}
		}
		archivePath := filepath.Join(tmpDir, whisperWheelsArchive)
		if err := exec.CommandContext(ctx, "tar", "-czf", archivePath, "-C", dlDir, ".").Run(); err == nil {
			postEvent(cmdID, AgentEvent{Type: "log", Log: "正在上传 Whisper 依赖库缓存到 Drive..."})
			uploadWhisperAssetToDrive(ctx, cmdID, "wheels", whisperWheelsArchive, archivePath)
		}
		return nil
	} else {
		postEvent(cmdID, AgentEvent{Type: "log", Log: "pip download 失败，改用在线安装: " + strings.TrimSpace(string(out))})
	}

	out, err := exec.CommandContext(ctx, "python3", "-m", "pip", "install", "-q", "faster-whisper", "yt-dlp", "nvidia-cublas-cu12").CombinedOutput()
	if err != nil {
		return fmt.Errorf("安装依赖失败 (%s): %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func ensureWhisperModelFromDrive(ctx context.Context, cmdID string, assets *whisperAssetsResp, modelName string) (string, error) {
	if err := os.MkdirAll(whisperModelsRoot, 0o755); err != nil {
		return "", err
	}
	key := safeModelKey(modelName)
	localDir := filepath.Join(whisperModelsRoot, key)
	marker := filepath.Join(localDir, "model.bin")
	if st, err := os.Stat(marker); err == nil && st.Size() > 1024*1024 {
		postEvent(cmdID, AgentEvent{Type: "log", Log: "命中本地缓存模型: " + localDir})
		return localDir, nil
	}

	archiveName := key + ".tar.gz"
	tmpArchive := filepath.Join(whisperModelsRoot, archiveName+".tmp")
	defer os.Remove(tmpArchive)

	// 1. Prefer uncompressed model folder from Drive (no tar/gzip overhead)
	if assets != nil {
		if md, ok := findDriveFile(assets.Models, key); ok && md.IsDir && len(md.Files) > 0 {
			postEvent(cmdID, AgentEvent{Type: "progress", Percent: 12, Log: fmt.Sprintf("正在从 Drive 直拉未压缩模型 %s...", modelName)})
			_ = os.RemoveAll(localDir)
			if err := os.MkdirAll(localDir, 0o755); err == nil {
				allOK := true
				for _, f := range md.Files {
					if err := downloadDriveFile(ctx, assets.AccessToken, f.ID, filepath.Join(localDir, f.Name), f.SizeBytes, nil); err != nil {
						allOK = false
						break
					}
				}
				if allOK {
					if st, err := os.Stat(marker); err == nil && st.Size() > 1024*1024 {
						postEvent(cmdID, AgentEvent{Type: "log", Log: "已从 Drive 恢复模型: " + modelName})
						return localDir, nil
					}
				}
			}
			postEvent(cmdID, AgentEvent{Type: "log", Log: "从 Drive 恢复未压缩模型失败，尝试压缩包回退"})
		}
		// Fallback: legacy .tar.gz archive
		if mf, ok := findDriveFile(assets.Models, archiveName); ok && mf.ID != "" {
			postEvent(cmdID, AgentEvent{Type: "progress", Percent: 12, Log: fmt.Sprintf("正在从 Drive 拉取模型 %s...", modelName)})
			if err := downloadDriveFile(ctx, assets.AccessToken, mf.ID, tmpArchive, mf.SizeBytes, nil); err == nil {
				_ = os.RemoveAll(localDir)
				if err := exec.CommandContext(ctx, "tar", "-xzf", tmpArchive, "-C", whisperModelsRoot).Run(); err == nil {
					if st, err := os.Stat(marker); err == nil && st.Size() > 1024*1024 {
						postEvent(cmdID, AgentEvent{Type: "log", Log: "已从 Drive 恢复模型: " + modelName})
						return localDir, nil
					}
				}
			}
			postEvent(cmdID, AgentEvent{Type: "log", Log: "从 Drive 恢复模型失败，改用 HuggingFace 下载"})
		}
	}

	// 2. Download from HuggingFace directly into localDir, then cache tar.gz to Drive
	postEvent(cmdID, AgentEvent{Type: "progress", Percent: 14, Log: fmt.Sprintf("首次下载模型 %s（完成后将缓存到 Drive）...", modelName)})
	_ = os.RemoveAll(localDir)
	dlPy := `import sys
from faster_whisper.utils import download_model
download_model(sys.argv[1], output_dir=sys.argv[2])
`
	if out, err := exec.CommandContext(ctx, "python3", "-c", dlPy, modelName, localDir).CombinedOutput(); err != nil {
		return "", fmt.Errorf("下载模型 %s 失败: %s", modelName, strings.TrimSpace(string(out)))
	}

	if err := exec.CommandContext(ctx, "tar", "-czf", tmpArchive, "-C", whisperModelsRoot, key).Run(); err == nil {
		postEvent(cmdID, AgentEvent{Type: "log", Log: fmt.Sprintf("正在上传模型缓存到 Drive: %s...", archiveName)})
		uploadWhisperAssetToDrive(ctx, cmdID, "models", archiveName, tmpArchive)
	}
	return localDir, nil
}

func runWhisperTranscribe(ctx context.Context, cmdID string, p CommandPayload) {
	taskID := strings.TrimSpace(p.TaskID)
	if taskID == "" {
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: "missing task_id"})
		return
	}
	workDir := filepath.Join("/content/whisper_tmp", taskID)
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: err.Error()})
		return
	}
	defer os.RemoveAll(workDir)

	assets, err := fetchWhisperAssets(ctx)
	if err != nil {
		postEvent(cmdID, AgentEvent{Type: "log", Log: "读取 Drive Whisper 缓存列表失败（将回退在线下载）: " + err.Error()})
	}

	if err := ensureWhisperDepsFromDrive(ctx, cmdID, assets, p.SourceType == "url"); err != nil {
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: err.Error()})
		return
	}

	modelName := strings.TrimSpace(p.Model)
	if modelName == "" {
		modelName = "large-v3-turbo"
	}
	modelDir, err := ensureWhisperModelFromDrive(ctx, cmdID, assets, modelName)
	if err != nil {
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: err.Error()})
		return
	}

	var audioPath string
	title := strings.TrimSuffix(filepath.Base(p.Filename), filepath.Ext(p.Filename))

	if p.SourceType == "url" {
		postEvent(cmdID, AgentEvent{Type: "progress", Percent: 18, Log: "正在通过 yt-dlp 下载音频..."})
		postEvent(cmdID, AgentEvent{Type: "log", Log: "yt-dlp 下载: " + p.URL})

		ytBaseArgs := []string{
			"--no-playlist",
			"--user-agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36",
			"--referer", "https://www.bilibili.com/",
		}
		cookieURL := fmt.Sprintf("%s/api/agent/whisper/bili-cookie?%s", publicURL, authQuery())
		if cReq, err := http.NewRequestWithContext(ctx, "GET", cookieURL, nil); err == nil {
			if cResp, err := apiClient.Do(cReq); err == nil {
				if cResp.StatusCode == 200 {
					if cb, err := io.ReadAll(io.LimitReader(cResp.Body, 512*1024)); err == nil && len(bytes.TrimSpace(cb)) > 0 {
						cookiePath := filepath.Join(workDir, "cookies.txt")
						if os.WriteFile(cookiePath, cb, 0o600) == nil {
							ytBaseArgs = append(ytBaseArgs, "--cookies", cookiePath)
							postEvent(cmdID, AgentEvent{Type: "log", Log: "已加载服务器保存的 B 站 Cookie"})
						}
					}
				}
				_ = cResp.Body.Close()
			}
		}

		titleArgs := append(append([]string{}, ytBaseArgs...), "--print", "title", p.URL)
		tCmd := exec.CommandContext(ctx, "yt-dlp", titleArgs...)
		if tb, err := tCmd.Output(); err == nil {
			t := strings.TrimSpace(string(tb))
			if t != "" {
				if idx := strings.IndexByte(t, '\n'); idx >= 0 {
					t = strings.TrimSpace(t[:idx])
				}
				title = t
			}
		}

		outTpl := filepath.Join(workDir, "audio.%(ext)s")
		dlArgs := append(append([]string{}, ytBaseArgs...), "-f", "bestaudio[ext=m4a]/bestaudio/best", "-o", outTpl, p.URL)
		dlCmd := exec.CommandContext(ctx, "yt-dlp", dlArgs...)
		out, err := dlCmd.CombinedOutput()
		if err != nil {
			msg := strings.TrimSpace(string(out))
			if len(msg) > 600 {
				msg = msg[len(msg)-600:]
			}
			if strings.Contains(msg, "412") {
				msg += "\n提示：B 站对云机房 IP 触发了 412 风控，请在「Faster-Whisper → 环境配置」中填入 B 站 Cookie（如 SESSDATA=...; buvid3=...）后重试。"
			}
			postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: "yt-dlp 下载失败: " + msg})
			return
		}
		entries, _ := os.ReadDir(workDir)
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), "audio.") {
				audioPath = filepath.Join(workDir, e.Name())
				break
			}
		}
		if audioPath == "" {
			postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: "yt-dlp 未生成音频文件"})
			return
		}
		postEvent(cmdID, AgentEvent{Type: "log", Log: "音频已就绪: " + filepath.Base(audioPath)})
	} else {
		postEvent(cmdID, AgentEvent{Type: "progress", Percent: 18, Log: "正在从服务器拉取媒体文件..."})
		fname := filepath.Base(p.Filename)
		if fname == "" || fname == "." {
			fname = "media.mp4"
		}
		audioPath = filepath.Join(workDir, fname)
		mediaURL := fmt.Sprintf("%s/api/agent/whisper/media/%s?%s", publicURL, url.PathEscape(taskID), authQuery())
		req, err := http.NewRequestWithContext(ctx, "GET", mediaURL, nil)
		if err != nil {
			postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: err.Error()})
			return
		}
		resp, err := apiClient.Do(req)
		if err != nil {
			postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: "拉取媒体失败: " + err.Error()})
			return
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			raw, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: fmt.Sprintf("拉取媒体 HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))})
			return
		}
		f, err := os.Create(audioPath)
		if err != nil {
			postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: err.Error()})
			return
		}
		n, err := io.Copy(f, resp.Body)
		_ = f.Close()
		if err != nil {
			postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: "写入媒体失败: " + err.Error()})
			return
		}
		postEvent(cmdID, AgentEvent{Type: "log", Log: fmt.Sprintf("已拉取 %s (%.2f MB)", fname, float64(n)/(1024*1024))})
	}

	scriptPath := filepath.Join(workDir, "run_whisper.py")
	if err := os.WriteFile(scriptPath, []byte(whisperPyScript), 0o644); err != nil {
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: err.Error()})
		return
	}
	vad := true
	if p.VADFilter != nil {
		vad = *p.VADFilter
	}
	cfgBytes, _ := json.Marshal(map[string]any{
		"audio_path":     audioPath,
		"out_dir":        workDir,
		"model_path":     modelDir,
		"model":          modelName,
		"compute_type":   p.ComputeType,
		"language":       p.Language,
		"vad_filter":     vad,
		"initial_prompt": p.InitialPrompt,
	})

	pyCmd := exec.CommandContext(ctx, "python3", "-u", scriptPath, string(cfgBytes))
	if nvDirs := collectNvidiaLibDirs(ctx); nvDirs != "" {
		curLD := os.Getenv("LD_LIBRARY_PATH")
		if curLD != "" {
			nvDirs = nvDirs + ":" + curLD
		}
		pyCmd.Env = append(os.Environ(), "LD_LIBRARY_PATH="+nvDirs)
	}
	stdout, err := pyCmd.StdoutPipe()
	if err != nil {
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: err.Error()})
		return
	}
	var errBuf bytes.Buffer
	pyCmd.Stderr = &errBuf

	if err := pyCmd.Start(); err != nil {
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: err.Error()})
		return
	}

	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var ev struct {
			Type string  `json:"type"`
			Pct  float64 `json:"pct"`
			Msg  string  `json:"msg"`
			Line string  `json:"line"`
		}
		if json.Unmarshal([]byte(line), &ev) == nil && ev.Type != "" {
			if ev.Msg != "" {
				postEvent(cmdID, AgentEvent{Type: "progress", Percent: ev.Pct, Log: ev.Msg})
			}
			if ev.Line != "" {
				postEvent(cmdID, AgentEvent{Type: "log", Log: ev.Line})
			}
		} else {
			postEvent(cmdID, AgentEvent{Type: "log", Log: line})
		}
	}

	if err := pyCmd.Wait(); err != nil {
		errMsg := strings.TrimSpace(errBuf.String())
		if len(errMsg) > 800 {
			errMsg = errMsg[len(errMsg)-800:]
		}
		if errMsg == "" {
			errMsg = err.Error()
		}
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: "Faster-Whisper 执行失败: " + errMsg})
		return
	}

	txtBytes, err := os.ReadFile(filepath.Join(workDir, "transcript.txt"))
	if err != nil {
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: "读取 transcript.txt 失败: " + err.Error()})
		return
	}
	srtBytes, _ := os.ReadFile(filepath.Join(workDir, "transcript.srt"))
	var meta struct {
		DetectedLang string  `json:"detected_lang"`
		Duration     float64 `json:"duration"`
		Segments     int     `json:"segments"`
	}
	if mb, err := os.ReadFile(filepath.Join(workDir, "meta.json")); err == nil {
		_ = json.Unmarshal(mb, &meta)
	}

	postEvent(cmdID, AgentEvent{Type: "progress", Percent: 98, Log: "正在回传转写结果到服务器..."})
	bodyBytes, _ := json.Marshal(map[string]any{
		"title":         title,
		"txt":           string(txtBytes),
		"srt":           string(srtBytes),
		"detected_lang": meta.DetectedLang,
		"duration":      meta.Duration,
		"segments":      meta.Segments,
	})
	resURL := fmt.Sprintf("%s/api/agent/whisper/result/%s?%s", publicURL, url.PathEscape(taskID), authQuery())
	resReq, err := http.NewRequestWithContext(ctx, "POST", resURL, bytes.NewReader(bodyBytes))
	if err != nil {
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: err.Error()})
		return
	}
	resReq.Header.Set("Content-Type", "application/json")
	resResp, err := apiClient.Do(resReq)
	if err != nil {
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: "回传结果失败: " + err.Error()})
		return
	}
	defer resResp.Body.Close()
	if resResp.StatusCode != 200 {
		raw, _ := io.ReadAll(io.LimitReader(resResp.Body, 512))
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: fmt.Sprintf("回传结果 HTTP %d: %s", resResp.StatusCode, strings.TrimSpace(string(raw)))})
		return
	}

	postEvent(cmdID, AgentEvent{
		Type: "done",
		OK:   true,
		Percent:  100,
		Data: map[string]any{
			"title":         title,
			"detected_lang": meta.DetectedLang,
			"duration":      meta.Duration,
			"segments":      meta.Segments,
		},
	})
}

func runWhisperSetup(ctx context.Context, cmdID string, p CommandPayload) {
	assets, err := fetchWhisperAssets(ctx)
	if err != nil {
		postEvent(cmdID, AgentEvent{Type: "log", Log: "读取 Drive Whisper 缓存列表失败（将回退在线下载并尝试回传 Drive）: " + err.Error()})
	}

	if p.InstallDeps {
		postEvent(cmdID, AgentEvent{Type: "progress", Percent: 10, Log: "正在准备 faster-whisper + yt-dlp 环境..."})
		if err := ensureWhisperDepsFromDrive(ctx, cmdID, assets, true); err != nil {
			postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: err.Error()})
			return
		}
		// Refresh assets so newly uploaded wheels show up
		if assets == nil {
			assets, _ = fetchWhisperAssets(ctx)
		}
	}

	modelName := strings.TrimSpace(p.Model)
	if modelName != "" {
		postEvent(cmdID, AgentEvent{Type: "progress", Percent: 50, Log: fmt.Sprintf("正在准备模型 %s...", modelName)})
		if _, err := ensureWhisperModelFromDrive(ctx, cmdID, assets, modelName); err != nil {
			postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: err.Error()})
			return
		}
	}

	postEvent(cmdID, AgentEvent{
		Type:    "done",
		OK:      true,
		Percent: 100,
		Data: map[string]any{
			"install_deps": p.InstallDeps,
			"model":        modelName,
		},
	})
}

package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

func unzipFile(src, dest string) error {
	r, err := zip.OpenReader(src)
	if err != nil {
		return err
	}
	defer r.Close()

	for _, f := range r.File {
		fpath := filepath.Join(dest, f.Name)
		if !strings.HasPrefix(filepath.Clean(fpath), filepath.Clean(dest)+string(os.PathSeparator)) {
			continue
		}
		if f.FileInfo().IsDir() {
			_ = os.MkdirAll(fpath, 0755)
			continue
		}
		_ = os.MkdirAll(filepath.Dir(fpath), 0755)
		outFile, err := os.OpenFile(fpath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, f.Mode())
		if err != nil {
			return err
		}
		rc, err := f.Open()
		if err != nil {
			_ = outFile.Close()
			return err
		}
		_, err = io.Copy(outFile, rc)
		_ = outFile.Close()
		_ = rc.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func ensureComfyUIRunning(ctx context.Context, p CommandPayload, logLine func(string)) error {
	if _, err := os.Stat("/content/ComfyUI/main.py"); err != nil {
		if p.ComfyZipID == "" || p.AccessToken == "" {
			return errors.New("缺少 Drive 中的 comfyui-fixed.zip 配置")
		}
		logLine("从 Google Drive 主仓拉取固定版本 comfyui-fixed.zip ...")
		zipPath := "/tmp/comfyui-fixed.zip"
		if err := downloadDriveFile(ctx, p.AccessToken, p.ComfyZipID, zipPath, p.ComfyZipSz, nil); err != nil {
			return fmt.Errorf("下载 comfyui-fixed.zip 失败: %w", err)
		}
		logLine("正在解压 comfyui-fixed.zip -> /content/ComfyUI ...")
		if err := unzipFile(zipPath, "/content"); err != nil {
			return fmt.Errorf("解压失败: %w", err)
		}
		_ = os.Remove(zipPath)
	} else {
		logLine("检测到 /content/ComfyUI 已存在，跳过代码解压")
	}

	if _, err := os.Stat("/content/ComfyUI/.deps_installed"); err != nil {
		reqBytes, err := os.ReadFile("/content/ComfyUI/requirements.txt")
		if err == nil {
			skipRe := regexp.MustCompile(`(?i)^(torch|torchvision|torchaudio)\b`)
			var keep []string
			for _, line := range strings.Split(string(reqBytes), "\n") {
				line = strings.TrimSpace(line)
				if line == "" || strings.HasPrefix(line, "#") || skipRe.MatchString(line) {
					continue
				}
				keep = append(keep, line)
			}
			_ = os.WriteFile("/tmp/comfy_reqs.txt", []byte(strings.Join(keep, "\n")+"\n"), 0644)
			installedOffline := false
			if p.ComfyWheelsID != "" && p.AccessToken != "" {
				logLine(fmt.Sprintf("从 Google Drive 主仓拉取离线依赖包 comfyui-wheels.tar.gz (%.1f MB) ...", float64(p.ComfyWheelsSz)/(1024*1024)))
				wTar := "/tmp/comfyui-wheels.tar.gz"
				lastLogPct := -20.0
				onWheelsProg := func(done, total int64, mbps, pct float64) {
					if pct-lastLogPct >= 20.0 || pct >= 100.0 {
						lastLogPct = pct
						logLine(fmt.Sprintf("  下载进度: %.0f%% (%.1f / %.1f MB · %.1f MB/s)", pct, float64(done)/(1024*1024), float64(total)/(1024*1024), mbps))
					}
				}
				if wErr := downloadDriveFile(ctx, p.AccessToken, p.ComfyWheelsID, wTar, p.ComfyWheelsSz, onWheelsProg); wErr == nil {
					logLine("正在解压 comfyui-wheels.tar.gz ...")
					_ = os.RemoveAll("/tmp/comfy_wheels_pkg")
					_ = os.MkdirAll("/tmp/comfy_wheels_pkg", 0755)
					if tErr := exec.CommandContext(ctx, "tar", "-xzf", wTar, "-C", "/tmp/comfy_wheels_pkg").Run(); tErr == nil {
						logLine(fmt.Sprintf("正在离线安装 %d 个增量依赖（零 PyPI 外网请求）...", len(keep)))
						pipOff := exec.CommandContext(ctx, "python3", "-m", "pip", "install", "-q", "--no-index", "--find-links", "/tmp/comfy_wheels_pkg/wheels", "-r", "/tmp/comfy_reqs.txt")
						pipOff.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
						if out, pErr := pipOff.CombinedOutput(); pErr == nil {
							installedOffline = true
							logLine("离线依赖安装完成！")
						} else {
							logLine("离线安装未完全匹配，自动回退在线补全: " + strings.TrimSpace(string(out)))
						}
					}
					_ = os.Remove(wTar)
					_ = os.RemoveAll("/tmp/comfy_wheels_pkg")
				} else {
					logLine("拉取离线依赖包失败，回退在线安装: " + wErr.Error())
				}
			}
			if !installedOffline {
				logLine(fmt.Sprintf("正在在线安装 %d 个增量依赖（跳过已预装的 PyTorch）...", len(keep)))
				pipCmd := exec.CommandContext(ctx, "python3", "-m", "pip", "install", "-q", "-r", "/tmp/comfy_reqs.txt")
				pipCmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
				out, err := pipCmd.CombinedOutput()
				if err != nil {
					logLine(string(out))
					return fmt.Errorf("安装依赖失败: %w", err)
				}
			}
			_ = os.WriteFile("/content/ComfyUI/.deps_installed", []byte("ok\n"), 0644)
		}
	} else {
		logLine("检测到依赖已安装，跳过 pip 步骤")
	}

	if comfyAlive() {
		logLine("ComfyUI 已在 127.0.0.1:8188 运行中")
		return nil
	}

	if pulled, wErr := pullWorkflowsFromDrive(); wErr == nil && pulled > 0 {
		logLine(fmt.Sprintf("已从主网盘 AI_Studio/workflows/ 同步 %d 个工作流", pulled))
	}

	args := []string{"main.py", "--listen", comfyHost, "--port", comfyPort, "--disable-auto-launch"}
	gpuName, _, _ := probeGPU()
	if gpuName == "" {
		args = append(args, "--cpu")
	}
	logLine("启动 ComfyUI: python3 " + strings.Join(args, " "))
	logFile, _ := os.OpenFile("/tmp/comfyui.log", os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	cmd := exec.Command("python3", args...)
	cmd.Dir = "/content/ComfyUI"
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("启动进程失败: %w", err)
	}

	for i := 0; i < 60; i++ {
		select {
		case <-ctx.Done():
			return context.Canceled
		case <-time.After(2 * time.Second):
		}
		if comfyAlive() {
			logLine(fmt.Sprintf("ComfyUI 已就绪 (127.0.0.1:%s, 耗时 %ds)", comfyPort, (i+1)*2))
			return nil
		}
	}
	tail, _ := os.ReadFile("/tmp/comfyui.log")
	if len(tail) > 2000 {
		tail = tail[len(tail)-2000:]
	}
	logLine(string(tail))
	return errors.New("等待 ComfyUI 端口就绪超时")
}

func runStartComfyUI(ctx context.Context, cmdID string, p CommandPayload) {
	logLine := func(s string) {
		postEvent(cmdID, AgentEvent{Type: "log", Log: s})
	}
	if err := ensureComfyUIRunning(ctx, p, logLine); err != nil {
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Canceled: errors.Is(err, context.Canceled), Error: err.Error()})
		return
	}
	postEvent(cmdID, AgentEvent{Type: "done", OK: true})
}

func runGenerateComfyUI(ctx context.Context, cmdID string, p CommandPayload) {
	logLine := func(s string) {
		postEvent(cmdID, AgentEvent{Type: "log", Log: s})
	}
	if err := ensureComfyUIRunning(ctx, p, logLine); err != nil {
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Canceled: errors.Is(err, context.Canceled), Error: err.Error()})
		return
	}

	ckptPath := filepath.Join("/content/ComfyUI/models/checkpoints", p.Checkpoint)
	if _, err := os.Stat(ckptPath); err != nil {
		if p.CkptFileID == "" || p.AccessToken == "" {
			postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: "缺少底模 Drive 文件 ID"})
			return
		}
		logLine(fmt.Sprintf("从主网盘拉取底模 %s ...", p.Checkpoint))
		lastPct := -20.0
		err := downloadDriveFile(ctx, p.AccessToken, p.CkptFileID, ckptPath, p.CkptSize, func(done, total int64, mbps, pct float64) {
			if pct-lastPct >= 20.0 || pct >= 100.0 {
				lastPct = pct
				logLine(fmt.Sprintf("  底模拉取: %.0f%% (%.1f / %.1f MB · %.1f MB/s)", pct, float64(done)/(1024*1024), float64(total)/(1024*1024), mbps))
			}
		})
		if err != nil {
			postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: "拉取底模失败: " + err.Error()})
			return
		}
	} else {
		logLine("底模已在本地缓存: " + p.Checkpoint)
	}

	prefix := fmt.Sprintf("%s_s%d", account, p.Seed)
	workflow := map[string]any{
		"3": map[string]any{
			"class_type": "KSampler",
			"inputs": map[string]any{
				"cfg":          p.CFG,
				"denoise":      1.0,
				"latent_image": []any{"5", 0},
				"model":        []any{"4", 0},
				"negative":     []any{"7", 0},
				"positive":     []any{"6", 0},
				"sampler_name": "euler",
				"scheduler":    "normal",
				"seed":         p.Seed,
				"steps":        p.Steps,
			},
		},
		"4": map[string]any{
			"class_type": "CheckpointLoaderSimple",
			"inputs":     map[string]any{"ckpt_name": p.Checkpoint},
		},
		"5": map[string]any{
			"class_type": "EmptyLatentImage",
			"inputs":     map[string]any{"batch_size": 1, "height": p.Height, "width": p.Width},
		},
		"6": map[string]any{
			"class_type": "CLIPTextEncode",
			"inputs":     map[string]any{"clip": []any{"4", 1}, "text": p.Prompt},
		},
		"7": map[string]any{
			"class_type": "CLIPTextEncode",
			"inputs":     map[string]any{"clip": []any{"4", 1}, "text": p.NegPrompt},
		},
		"8": map[string]any{
			"class_type": "VAEDecode",
			"inputs":     map[string]any{"samples": []any{"3", 0}, "vae": []any{"4", 2}},
		},
		"9": map[string]any{
			"class_type": "SaveImage",
			"inputs":     map[string]any{"filename_prefix": prefix, "images": []any{"8", 0}},
		},
	}

	logLine(fmt.Sprintf("提交文生图任务 (%dx%d, %d steps, cfg=%.1f, seed=%d)...", p.Width, p.Height, p.Steps, p.CFG, p.Seed))
	t0 := time.Now()
	reqBody, _ := json.Marshal(map[string]any{"prompt": workflow})
	resp, err := apiClient.Post(fmt.Sprintf("http://%s:%s/prompt", comfyHost, comfyPort), "application/json", bytes.NewReader(reqBody))
	if err != nil {
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: "提交 ComfyUI 失败: " + err.Error()})
		return
	}
	var promptRes struct {
		PromptID string `json:"prompt_id"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&promptRes)
	_ = resp.Body.Close()
	if promptRes.PromptID == "" {
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: "ComfyUI 未返回 prompt_id"})
		return
	}

	var outFilename, outSubfolder string
	histURL := fmt.Sprintf("http://%s:%s/history/%s", comfyHost, comfyPort, promptRes.PromptID)
	for i := 0; i < 300; i++ {
		select {
		case <-ctx.Done():
			postEvent(cmdID, AgentEvent{Type: "done", OK: false, Canceled: true, Error: "已取消"})
			return
		case <-time.After(1 * time.Second):
		}
		hResp, err := apiClient.Get(histURL)
		if err != nil {
			continue
		}
		var hist map[string]struct {
			Outputs map[string]struct {
				Images []struct {
					Filename  string `json:"filename"`
					Subfolder string `json:"subfolder"`
				} `json:"images"`
			} `json:"outputs"`
		}
		_ = json.NewDecoder(hResp.Body).Decode(&hist)
		_ = hResp.Body.Close()
		if entry, ok := hist[promptRes.PromptID]; ok {
			for _, nodeOut := range entry.Outputs {
				if len(nodeOut.Images) > 0 {
					outFilename = nodeOut.Images[0].Filename
					outSubfolder = nodeOut.Images[0].Subfolder
					break
				}
			}
			if outFilename != "" {
				break
			}
		}
	}
	if outFilename == "" {
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: "等待 ComfyUI 出图超时"})
		return
	}

	localImg := filepath.Join("/content/ComfyUI/output", outSubfolder, outFilename)
	st, _ := os.Stat(localImg)
	sizeKB := int64(0)
	if st != nil {
		sizeKB = st.Size() / 1024
	}
	logLine(fmt.Sprintf("生成完成: %s (%d KB, 耗时 %.1fs)，正在直传主网盘...", outFilename, sizeKB, time.Since(t0).Seconds()))

	driveName := fmt.Sprintf("%s_%s_%s", time.Now().Format("150405"), account, outFilename)
	drivePath, err := uploadFileToDrive(localImg, driveName, outSubfolder)
	if err != nil {
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: "上传成品到主网盘失败: " + err.Error()})
		return
	}
	// Mark uploaded so background watcher doesn't upload a duplicate
	if st != nil {
		if rel, rerr := filepath.Rel("/content/ComfyUI/output", localImg); rerr == nil {
			outputSyncMu.Lock()
			uploadedOutputs[rel] = outputFileSig{size: st.Size(), modUnix: st.ModTime().UnixNano()}
			outputSyncMu.Unlock()
		}
	}
	syncedOutputs.Add(1)
	logLine("SUCCESS_OUTPUT:" + drivePath)
	postEvent(cmdID, AgentEvent{Type: "done", OK: true, Data: map[string]any{"output": drivePath}})
}

func runDownloadToDrive(ctx context.Context, cmdID string, p CommandPayload) {
	logLine := func(s string) {
		postEvent(cmdID, AgentEvent{Type: "log", Log: s})
	}
	if p.URL == "" || p.Category == "" || p.Filename == "" {
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: "缺少下载参数"})
		return
	}

	tmpPath := filepath.Join("/tmp", "dl_"+p.Filename)
	defer os.Remove(tmpPath)

	logLine(fmt.Sprintf("正在由 Colab 容器直连下载 %s ...", p.Filename))
	t0 := time.Now()
	written, err := downloadURLToFile(ctx, p.URL, p.BearerToken, tmpPath, logLine)
	if err != nil {
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Canceled: errors.Is(err, context.Canceled), Error: err.Error()})
		return
	}
	logLine(fmt.Sprintf("下载完成 (%.1f MB, 耗时 %.1fs)，正在获取主网盘上传凭证...", float64(written)/(1024*1024), time.Since(t0).Seconds()))

	reqBody, _ := json.Marshal(map[string]any{"category": p.Category, "filename": p.Filename})
	u := fmt.Sprintf("%s/api/agent/models/upload-target?%s", publicURL, authQuery())
	req, err := http.NewRequestWithContext(ctx, "POST", u, bytes.NewReader(reqBody))
	if err != nil {
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: err.Error()})
		return
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := apiClient.Do(req)
	if err != nil {
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: "请求上传凭证失败: " + err.Error()})
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: fmt.Sprintf("获取上传凭证失败 HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))})
		return
	}
	var target struct {
		AccessToken string `json:"access_token"`
		FolderID    string `json:"folder_id"`
		FileID      string `json:"file_id"`
		Name        string `json:"name"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&target); err != nil {
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: err.Error()})
		return
	}

	logLine(fmt.Sprintf("正在通过 Google 内网直传主仓 models/%s/%s ...", p.Category, target.Name))
	t1 := time.Now()
	if _, err := uploadResumableToDrive(ctx, target.AccessToken, target.FolderID, target.FileID, target.Name, tmpPath); err != nil {
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Canceled: errors.Is(err, context.Canceled), Error: "直传主网盘失败: " + err.Error()})
		return
	}
	mbps := (float64(written) / (1024 * 1024)) / maxFloat(time.Since(t1).Seconds(), 0.1)
	logLine(fmt.Sprintf("已直传主网盘 AI_Studio/models/%s/%s (%.1f MB, 耗时 %.1fs · %.1f MB/s)", p.Category, target.Name, float64(written)/(1024*1024), time.Since(t1).Seconds(), mbps))
	postEvent(cmdID, AgentEvent{Type: "done", OK: true})
}

func runListModels(cmdID string) {
	result := make(map[string]any)
	for _, cat := range modelCategories {
		dir := filepath.Join("/content/ComfyUI/models", cat)
		entries, err := os.ReadDir(dir)
		items := []map[string]any{}
		if err == nil {
			for _, e := range entries {
				if e.IsDir() || strings.HasPrefix(e.Name(), ".") || strings.HasSuffix(e.Name(), ".part") || e.Name() == "put_checkpoints_here" || strings.HasPrefix(e.Name(), "put_") {
					continue
				}
				info, err := e.Info()
				if err != nil {
					continue
				}
				items = append(items, map[string]any{
					"name":       e.Name(),
					"category":   cat,
					"size_bytes": info.Size(),
				})
			}
		}
		result[cat] = items
	}
	postEvent(cmdID, AgentEvent{Type: "done", OK: true, Data: result})
}

func runDeleteModel(cmdID string, p CommandPayload) {
	if strings.Contains(p.Category, "..") || strings.Contains(p.Category, "/") ||
		strings.Contains(p.Filename, "..") || strings.Contains(p.Filename, "/") || p.Filename == "" {
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: "非法文件名"})
		return
	}
	target := filepath.Join("/content/ComfyUI/models", p.Category, p.Filename)
	if err := os.Remove(target); err != nil && !os.IsNotExist(err) {
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: err.Error()})
		return
	}
	postEvent(cmdID, AgentEvent{Type: "done", OK: true})
}

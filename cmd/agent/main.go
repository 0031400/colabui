package main

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

var (
	publicURL = strings.TrimRight(os.Getenv("AGENT_PUBLIC_URL"), "/")
	account   = os.Getenv("AGENT_ACCOUNT")
	sid       = os.Getenv("AGENT_SID")
	token     = os.Getenv("AGENT_TOKEN")
	comfyHost = envOr("COMFY_HOST", "127.0.0.1")
	comfyPort = envOr("COMFY_PORT", "8188")

	modelCategories = []string{
		"checkpoints",
		"diffusion_models",
		"text_encoders",
		"clip_vision",
		"vae",
		"loras",
		"controlnet",
		"upscale_models",
		"embeddings",
	}

	activeMu   sync.Mutex
	activeCmds = make(map[string]context.CancelFunc)
	httpClient = &http.Client{Timeout: 0}
	apiClient  = &http.Client{Timeout: 20 * time.Second}

	autoSyncOutputs atomic.Bool
	syncedOutputs   atomic.Int64
	outputSyncMu    sync.Mutex
	seenOutputs     = make(map[string]outputFileSig)
	uploadedOutputs = make(map[string]outputFileSig)

	workflowSyncMu    sync.Mutex
	workflowsPulled   atomic.Bool
	seenWorkflows     = make(map[string]outputFileSig)
	uploadedWorkflows = make(map[string]outputFileSig)
)

const workflowLocalRoot = "/content/ComfyUI/user/default/workflows"

type outputFileSig struct {
	size    int64
	modUnix int64
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func authQuery() string {
	return fmt.Sprintf("account=%s&sid=%s&token=%s", url.QueryEscape(account), url.QueryEscape(sid), url.QueryEscape(token))
}

type CommandPayload struct {
	Action        string `json:"action"` // exec | start_comfyui | stop_comfyui | sync_model | list_models | delete_model
	Script        string `json:"script,omitempty"`
	AccessToken   string `json:"access_token,omitempty"`
	FileID        string `json:"file_id,omitempty"`
	Category      string `json:"category,omitempty"`
	Filename      string `json:"filename,omitempty"`
	TotalBytes    int64  `json:"total_bytes,omitempty"`
	ComfyZipID    string `json:"comfy_zip_id,omitempty"`
	ComfyZipSz    int64  `json:"comfy_zip_size,omitempty"`
	ComfyWheelsID string `json:"comfy_wheels_id,omitempty"`
	ComfyWheelsSz int64  `json:"comfy_wheels_size,omitempty"`
	Enabled       *bool  `json:"enabled,omitempty"`
}

type AgentEvent struct {
	Type       string         `json:"type"` // log | progress | data | done
	Log        string         `json:"log,omitempty"`
	BytesDone  int64          `json:"bytes_done,omitempty"`
	TotalBytes int64          `json:"total_bytes,omitempty"`
	SpeedMBps  float64        `json:"speed_mbps,omitempty"`
	Percent    float64        `json:"percent,omitempty"`
	OK         bool           `json:"ok,omitempty"`
	Canceled   bool           `json:"canceled,omitempty"`
	Error      string         `json:"error,omitempty"`
	Data       map[string]any `json:"data,omitempty"`
}

func postEvent(cmdID string, ev AgentEvent) {
	b, _ := json.Marshal(ev)
	u := fmt.Sprintf("%s/api/agent/cmd/%s/event?%s", publicURL, url.PathEscape(cmdID), authQuery())
	req, err := http.NewRequest("POST", u, bytes.NewReader(b))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := apiClient.Do(req)
	if err == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
}

func handleDial(cid string) {
	localConn, err := net.DialTimeout("tcp", net.JoinHostPort(comfyHost, comfyPort), 5*time.Second)
	if err != nil {
		log.Printf("[dial %s] local comfyui error: %v", cid, err)
		return
	}

	u, err := url.Parse(publicURL)
	if err != nil {
		_ = localConn.Close()
		return
	}
	host := u.Hostname()
	port := u.Port()
	if port == "" {
		if u.Scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}

	var remoteConn net.Conn
	if u.Scheme == "https" {
		remoteConn, err = tls.DialWithDialer(&net.Dialer{Timeout: 10 * time.Second}, "tcp", net.JoinHostPort(host, port), &tls.Config{ServerName: host})
	} else {
		remoteConn, err = net.DialTimeout("tcp", net.JoinHostPort(host, port), 10*time.Second)
	}
	if err != nil {
		_ = localConn.Close()
		log.Printf("[dial %s] remote connect error: %v", cid, err)
		return
	}

	reqPath := fmt.Sprintf("/api/tunnel/data?%s&cid=%s", authQuery(), url.QueryEscape(cid))
	hdr := fmt.Sprintf("POST %s HTTP/1.1\r\nHost: %s\r\nConnection: Upgrade\r\nUpgrade: colabui-tunnel\r\nContent-Length: 0\r\n\r\n", reqPath, u.Host)
	if _, err := remoteConn.Write([]byte(hdr)); err != nil {
		_ = localConn.Close()
		_ = remoteConn.Close()
		return
	}

	br := bufio.NewReader(remoteConn)
	statusLine, err := br.ReadString('\n')
	if err != nil || !strings.Contains(statusLine, "101") {
		_ = localConn.Close()
		_ = remoteConn.Close()
		return
	}
	for {
		line, err := br.ReadString('\n')
		if err != nil || line == "\r\n" || line == "\n" {
			break
		}
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(localConn, br)
		_ = localConn.Close()
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(remoteConn, localConn)
		_ = remoteConn.Close()
	}()
	wg.Wait()
}

func comfyAlive() bool {
	c := &http.Client{Timeout: 2 * time.Second}
	resp, err := c.Get(fmt.Sprintf("http://%s:%s/system_stats", comfyHost, comfyPort))
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode == 200
}

func probeGPU() (string, int, int) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "nvidia-smi", "--query-gpu=name,memory.used,memory.total", "--format=csv,noheader,nounits").Output()
	if err != nil {
		return "", 0, 0
	}
	line := strings.TrimSpace(strings.Split(string(out), "\n")[0])
	parts := strings.Split(line, ",")
	if len(parts) < 3 {
		return "", 0, 0
	}
	used, _ := strconv.Atoi(strings.TrimSpace(parts[1]))
	total, _ := strconv.Atoi(strings.TrimSpace(parts[2]))
	return strings.TrimSpace(parts[0]), used, total
}

func probeDisk() (float64, float64) {
	var st syscall.Statfs_t
	if err := syscall.Statfs("/content", &st); err != nil {
		return 0, 0
	}
	total := float64(st.Blocks*uint64(st.Bsize)) / (1024 * 1024 * 1024)
	free := float64(st.Bavail*uint64(st.Bsize)) / (1024 * 1024 * 1024)
	return free, total
}

func heartbeatLoop() {
	for {
		gpuName, vramUsed, vramTotal := probeGPU()
		diskFree, diskTotal := probeDisk()
		_, errStat := os.Stat("/content/ComfyUI/main.py")
		payload := map[string]any{
			"comfy_running":   comfyAlive(),
			"comfy_installed": errStat == nil,
			"gpu_name":        gpuName,
			"vram_used_mb":    vramUsed,
			"vram_total_mb":   vramTotal,
			"disk_free_gb":    diskFree,
			"disk_total_gb":   diskTotal,
			"synced_outputs":  syncedOutputs.Load(),
		}
		b, _ := json.Marshal(payload)
		u := fmt.Sprintf("%s/api/agent/heartbeat?%s", publicURL, authQuery())
		req, err := http.NewRequest("POST", u, bytes.NewReader(b))
		if err == nil {
			req.Header.Set("Content-Type", "application/json")
			if resp, err := apiClient.Do(req); err == nil {
				_, _ = io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
			}
		}
		time.Sleep(5 * time.Second)
	}
}

func downloadDriveFile(ctx context.Context, accessToken, fileID, destPath string, totalBytes int64, onProgress func(done, total int64, mbps, pct float64)) error {
	if err := os.MkdirAll(filepath.Dir(destPath), 0755); err != nil {
		return err
	}
	partPath := destPath + ".part"
	_ = os.Remove(partPath)

	driveURL := fmt.Sprintf("https://www.googleapis.com/drive/v3/files/%s?alt=media", url.PathEscape(fileID))

	// Discover exact file size if unknown
	if totalBytes <= 0 {
		hReq, _ := http.NewRequestWithContext(ctx, "GET", fmt.Sprintf("https://www.googleapis.com/drive/v3/files/%s?fields=size", url.PathEscape(fileID)), nil)
		hReq.Header.Set("Authorization", "Bearer "+accessToken)
		if resp, err := apiClient.Do(hReq); err == nil {
			var meta struct {
				Size string `json:"size"`
			}
			_ = json.NewDecoder(resp.Body).Decode(&meta)
			_ = resp.Body.Close()
			totalBytes, _ = strconv.ParseInt(meta.Size, 10, 64)
		}
	}

	t0 := time.Now()
	var downloaded atomic.Int64

	stopProg := make(chan struct{})
	if onProgress != nil {
		go func() {
			tk := time.NewTicker(500 * time.Millisecond)
			defer tk.Stop()
			for {
				select {
				case <-stopProg:
					return
				case <-ctx.Done():
					return
				case <-tk.C:
					done := downloaded.Load()
					dt := time.Since(t0).Seconds()
					mbps := 0.0
					if dt > 0.05 {
						mbps = (float64(done) / (1024 * 1024)) / dt
					}
					pct := 0.0
					if totalBytes > 0 {
						pct = float64(done) * 100.0 / float64(totalBytes)
						if pct > 100 {
							pct = 100
						}
					}
					onProgress(done, totalBytes, mbps, pct)
				}
			}
		}()
	}

	cleanup := func(err error) error {
		close(stopProg)
		_ = os.Remove(partPath)
		return err
	}

	workers := 6
	if totalBytes < 32*1024*1024 || totalBytes <= 0 {
		workers = 1
	}

	if workers == 1 {
		req, err := http.NewRequestWithContext(ctx, "GET", driveURL, nil)
		if err != nil {
			return cleanup(err)
		}
		req.Header.Set("Authorization", "Bearer "+accessToken)
		resp, err := httpClient.Do(req)
		if err != nil {
			return cleanup(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			return cleanup(fmt.Errorf("Drive HTTP %d", resp.StatusCode))
		}
		f, err := os.Create(partPath)
		if err != nil {
			return cleanup(err)
		}
		buf := make([]byte, 512*1024)
		for {
			n, rerr := resp.Body.Read(buf)
			if n > 0 {
				if _, werr := f.Write(buf[:n]); werr != nil {
					_ = f.Close()
					return cleanup(werr)
				}
				downloaded.Add(int64(n))
			}
			if rerr == io.EOF {
				break
			}
			if rerr != nil {
				_ = f.Close()
				return cleanup(rerr)
			}
		}
		_ = f.Close()
	} else {
		f, err := os.OpenFile(partPath, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0644)
		if err != nil {
			return cleanup(err)
		}
		if err := f.Truncate(totalBytes); err != nil {
			_ = f.Close()
			return cleanup(err)
		}
		_ = f.Close()

		partSize := (totalBytes + int64(workers) - 1) / int64(workers)
		dlCtx, dlCancel := context.WithCancel(ctx)
		defer dlCancel()

		var wg sync.WaitGroup
		var errMu sync.Mutex
		var firstErr error
		setErr := func(e error) {
			errMu.Lock()
			if firstErr == nil {
				firstErr = e
				dlCancel()
			}
			errMu.Unlock()
		}

		for i := 0; i < workers; i++ {
			start := int64(i) * partSize
			end := start + partSize - 1
			if end >= totalBytes {
				end = totalBytes - 1
			}
			if start > end {
				continue
			}
			wg.Add(1)
			go func(s, e int64) {
				defer wg.Done()
				req, err := http.NewRequestWithContext(dlCtx, "GET", driveURL, nil)
				if err != nil {
					setErr(err)
					return
				}
				req.Header.Set("Authorization", "Bearer "+accessToken)
				req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", s, e))
				resp, err := httpClient.Do(req)
				if err != nil {
					setErr(err)
					return
				}
				defer resp.Body.Close()
				if resp.StatusCode != 206 && resp.StatusCode != 200 {
					setErr(fmt.Errorf("Drive Range HTTP %d", resp.StatusCode))
					return
				}
				fh, err := os.OpenFile(partPath, os.O_WRONLY, 0644)
				if err != nil {
					setErr(err)
					return
				}
				defer fh.Close()
				offset := s
				buf := make([]byte, 1024*1024)
				for {
					n, rerr := resp.Body.Read(buf)
					if n > 0 {
						if _, werr := fh.WriteAt(buf[:n], offset); werr != nil {
							setErr(werr)
							return
						}
						offset += int64(n)
						downloaded.Add(int64(n))
					}
					if rerr == io.EOF {
						break
					}
					if rerr != nil {
						setErr(rerr)
						return
					}
				}
			}(start, end)
		}
		wg.Wait()
		if firstErr != nil {
			return cleanup(firstErr)
		}
	}

	close(stopProg)
	if err := os.Rename(partPath, destPath); err != nil {
		_ = os.Remove(partPath)
		return err
	}
	if onProgress != nil {
		dt := time.Since(t0).Seconds()
		mbps := 0.0
		if dt > 0.05 {
			mbps = (float64(downloaded.Load()) / (1024 * 1024)) / dt
		}
		onProgress(downloaded.Load(), totalBytes, mbps, 100.0)
	}
	return nil
}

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

func runStartComfyUI(ctx context.Context, cmdID string, p CommandPayload) {
	logLine := func(s string) {
		postEvent(cmdID, AgentEvent{Type: "log", Log: s})
	}

	if _, err := os.Stat("/content/ComfyUI/main.py"); err != nil {
		if p.ComfyZipID == "" || p.AccessToken == "" {
			postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: "缺少 Drive 中的 comfyui-fixed.zip 配置"})
			return
		}
		logLine("从 Google Drive 主仓拉取固定版本 comfyui-fixed.zip ...")
		zipPath := "/tmp/comfyui-fixed.zip"
		if err := downloadDriveFile(ctx, p.AccessToken, p.ComfyZipID, zipPath, p.ComfyZipSz, nil); err != nil {
			postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: "下载 comfyui-fixed.zip 失败: " + err.Error()})
			return
		}
		logLine("正在解压 comfyui-fixed.zip -> /content/ComfyUI ...")
		if err := unzipFile(zipPath, "/content"); err != nil {
			postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: "解压失败: " + err.Error()})
			return
		}
		_ = os.Remove(zipPath)
	} else {
		logLine("检测到 /content/ComfyUI 已存在，跳过代码解压")
	}

	if _, err := os.Stat("/content/ComfyUI/.deps_installed"); err != nil {
		// Install incremental requirements (skip torch/torchvision/torchaudio)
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
					postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: "安装依赖失败: " + err.Error()})
					return
				}
			}
			_ = os.WriteFile("/content/ComfyUI/.deps_installed", []byte("ok\n"), 0644)
		}
	} else {
		logLine("检测到依赖已安装，跳过 pip 步骤")
	}

	if comfyAlive() {
		logLine("ComfyUI 已在 127.0.0.1:8188 运行中")
		postEvent(cmdID, AgentEvent{Type: "done", OK: true})
		return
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
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: "启动进程失败: " + err.Error()})
		return
	}

	for i := 0; i < 60; i++ {
		select {
		case <-ctx.Done():
			postEvent(cmdID, AgentEvent{Type: "done", OK: false, Canceled: true, Error: "已取消"})
			return
		case <-time.After(2 * time.Second):
		}
		if comfyAlive() {
			logLine(fmt.Sprintf("ComfyUI 已就绪 (127.0.0.1:%s, 耗时 %ds)", comfyPort, (i+1)*2))
			postEvent(cmdID, AgentEvent{Type: "done", OK: true})
			return
		}
	}
	tail, _ := os.ReadFile("/tmp/comfyui.log")
	if len(tail) > 2000 {
		tail = tail[len(tail)-2000:]
	}
	logLine(string(tail))
	postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: "等待 ComfyUI 端口就绪超时"})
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
					"name":          e.Name(),
					"size_bytes":    info.Size(),
					"modified_time": info.ModTime().Format(time.RFC3339),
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
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: "非法路径"})
		return
	}
	target := filepath.Join("/content/ComfyUI/models", p.Category, p.Filename)
	if err := os.Remove(target); err != nil && !os.IsNotExist(err) {
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: err.Error()})
		return
	}
	postEvent(cmdID, AgentEvent{Type: "done", OK: true})
}

func handleCommand(cmdID, b64 string) {
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: "decode payload: " + err.Error()})
		return
	}
	var p CommandPayload
	if err := json.Unmarshal(raw, &p); err != nil {
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: "parse payload: " + err.Error()})
		return
	}

	ctx, cancel := context.WithCancel(context.Background())
	activeMu.Lock()
	activeCmds[cmdID] = cancel
	activeMu.Unlock()
	defer func() {
		cancel()
		activeMu.Lock()
		delete(activeCmds, cmdID)
		activeMu.Unlock()
	}()

	switch p.Action {
	case "start_comfyui":
		runStartComfyUI(ctx, cmdID, p)
	case "stop_comfyui":
		_ = exec.Command("pkill", "-f", "ComfyUI/main.py").Run()
		_ = exec.Command("pkill", "-f", "main.py --listen").Run()
		postEvent(cmdID, AgentEvent{Type: "done", OK: true})
	case "list_models":
		runListModels(cmdID)
	case "delete_model":
		runDeleteModel(cmdID, p)
	case "set_output_sync":
		if p.Enabled != nil {
			autoSyncOutputs.Store(*p.Enabled)
			log.Printf("[output-sync] auto_sync_outputs=%v", *p.Enabled)
		}
		postEvent(cmdID, AgentEvent{Type: "done", OK: true})
	case "sync_outputs_now":
		n, errMsg := scanAndUploadOutputs(true)
		if errMsg != "" {
			postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: errMsg, Data: map[string]any{"uploaded": n}})
		} else {
			postEvent(cmdID, AgentEvent{Type: "done", OK: true, Data: map[string]any{"uploaded": n}})
		}
	case "sync_model":
		if strings.Contains(p.Category, "..") || strings.Contains(p.Category, "/") ||
			strings.Contains(p.Filename, "..") || strings.Contains(p.Filename, "/") || p.Filename == "" {
			postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: "非法模型路径"})
			return
		}
		dest := filepath.Join("/content/ComfyUI/models", p.Category, p.Filename)
		err := downloadDriveFile(ctx, p.AccessToken, p.FileID, dest, p.TotalBytes, func(done, total int64, mbps, pct float64) {
			postEvent(cmdID, AgentEvent{
				Type:       "progress",
				BytesDone:  done,
				TotalBytes: total,
				SpeedMBps:  mbps,
				Percent:    pct,
			})
		})
		if err != nil {
			canceled := errors.Is(err, context.Canceled) || ctx.Err() != nil
			postEvent(cmdID, AgentEvent{Type: "done", OK: false, Canceled: canceled, Error: err.Error()})
			return
		}
		postEvent(cmdID, AgentEvent{Type: "done", OK: true})
	case "exec":
		cmd := exec.CommandContext(ctx, "bash", "-c", p.Script)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: err.Error()})
			return
		}
		cmd.Stderr = cmd.Stdout
		if err := cmd.Start(); err != nil {
			postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: err.Error()})
			return
		}
		go func() {
			<-ctx.Done()
			if cmd.Process != nil {
				_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			}
		}()
		sc := bufio.NewScanner(stdout)
		sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for sc.Scan() {
			postEvent(cmdID, AgentEvent{Type: "log", Log: sc.Text()})
		}
		if err := cmd.Wait(); err != nil {
			canceled := ctx.Err() != nil
			postEvent(cmdID, AgentEvent{Type: "done", OK: false, Canceled: canceled, Error: err.Error()})
			return
		}
		postEvent(cmdID, AgentEvent{Type: "done", OK: true})
	default:
		postEvent(cmdID, AgentEvent{Type: "done", OK: false, Error: "unknown action: " + p.Action})
	}
}

func isOutputMedia(name string) bool {
	lower := strings.ToLower(name)
	if strings.HasPrefix(lower, ".") || strings.HasSuffix(lower, ".part") || strings.HasSuffix(lower, ".tmp") {
		return false
	}
	switch filepath.Ext(lower) {
	case ".png", ".jpg", ".jpeg", ".webp", ".gif", ".mp4", ".webm", ".mov", ".avif", ".wav", ".flac", ".mp3":
		return true
	}
	return false
}

type outputUploadTarget struct {
	AccessToken string `json:"access_token"`
	FolderID    string `json:"folder_id"`
	DrivePath   string `json:"drive_path"`
}

func fetchOutputTarget(subdir string, forceRefresh bool) (*outputUploadTarget, error) {
	body, _ := json.Marshal(map[string]any{"subdir": subdir, "force_refresh": forceRefresh})
	u := fmt.Sprintf("%s/api/agent/output/upload-target?%s", publicURL, authQuery())
	req, err := http.NewRequest("POST", u, bytes.NewReader(body))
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
		return nil, fmt.Errorf("upload-target HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var out outputUploadTarget
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	if out.AccessToken == "" || out.FolderID == "" {
		return nil, errors.New("empty access_token or folder_id")
	}
	return &out, nil
}

func notifyOutputUploaded(drivePath, filename string, sizeBytes int64) {
	body, _ := json.Marshal(map[string]any{
		"drive_path": drivePath,
		"filename":   filename,
		"size_bytes": sizeBytes,
	})
	u := fmt.Sprintf("%s/api/agent/output/uploaded?%s", publicURL, authQuery())
	req, err := http.NewRequest("POST", u, bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	if resp, err := apiClient.Do(req); err == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
}

func uploadFileToDrive(localPath, driveName, subdir string) error {
	st, err := os.Stat(localPath)
	if err != nil {
		return err
	}
	size := st.Size()
	mimeType := mime.TypeByExtension(strings.ToLower(filepath.Ext(localPath)))
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}

	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		target, err := fetchOutputTarget(subdir, attempt > 0)
		if err != nil {
			return err
		}
		metaBytes, _ := json.Marshal(map[string]any{
			"name":    driveName,
			"parents": []string{target.FolderID},
		})
		initReq, err := http.NewRequest("POST", "https://www.googleapis.com/upload/drive/v3/files?uploadType=resumable", bytes.NewReader(metaBytes))
		if err != nil {
			return err
		}
		initReq.Header.Set("Authorization", "Bearer "+target.AccessToken)
		initReq.Header.Set("Content-Type", "application/json; charset=UTF-8")
		initReq.Header.Set("X-Upload-Content-Type", mimeType)
		initReq.Header.Set("X-Upload-Content-Length", strconv.FormatInt(size, 10))
		initResp, err := apiClient.Do(initReq)
		if err != nil {
			return err
		}
		loc := initResp.Header.Get("Location")
		status := initResp.StatusCode
		raw, _ := io.ReadAll(io.LimitReader(initResp.Body, 512))
		_ = initResp.Body.Close()
		if status == 401 && attempt == 0 {
			lastErr = errors.New("401 unauthorized")
			continue
		}
		if status < 200 || status >= 300 || loc == "" {
			return fmt.Errorf("drive resumable init HTTP %d: %s", status, strings.TrimSpace(string(raw)))
		}

		fh, err := os.Open(localPath)
		if err != nil {
			return err
		}
		putReq, err := http.NewRequest("PUT", loc, fh)
		if err != nil {
			_ = fh.Close()
			return err
		}
		putReq.ContentLength = size
		putReq.Header.Set("Content-Type", mimeType)
		putResp, err := httpClient.Do(putReq)
		_ = fh.Close()
		if err != nil {
			return err
		}
		putBody, _ := io.ReadAll(io.LimitReader(putResp.Body, 512))
		_ = putResp.Body.Close()
		if putResp.StatusCode < 200 || putResp.StatusCode >= 300 {
			return fmt.Errorf("drive upload PUT HTTP %d: %s", putResp.StatusCode, strings.TrimSpace(string(putBody)))
		}
		notifyOutputUploaded(target.DrivePath, driveName, size)
		log.Printf("[output-sync] uploaded %s -> %s/%s (%d bytes)", localPath, target.DrivePath, driveName, size)
		return nil
	}
	return lastErr
}

func scanAndUploadOutputs(force bool) (int, string) {
	outputSyncMu.Lock()
	defer outputSyncMu.Unlock()

	root := "/content/ComfyUI/output"
	if _, err := os.Stat(root); err != nil {
		return 0, ""
	}

	uploadedNow := 0
	var firstErr string
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if !isOutputMedia(d.Name()) {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.Size() <= 0 {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return nil
		}
		sig := outputFileSig{size: info.Size(), modUnix: info.ModTime().UnixNano()}
		if prev, ok := uploadedOutputs[rel]; ok && prev == sig {
			return nil
		}
		// Ensure file has finished writing (unchanged since last scan or >= 2s old)
		if !force {
			prevSeen, hasSeen := seenOutputs[rel]
			seenOutputs[rel] = sig
			if (!hasSeen || prevSeen != sig) && time.Since(info.ModTime()) < 2*time.Second {
				return nil
			}
		}

		subdir := filepath.Dir(rel)
		if subdir == "." {
			subdir = ""
		}
		driveName := fmt.Sprintf("%s_%s_%s", account, sid, filepath.Base(rel))
		if err := uploadFileToDrive(p, driveName, subdir); err != nil {
			log.Printf("[output-sync] upload %s failed: %v", rel, err)
			if firstErr == "" {
				firstErr = err.Error()
			}
			return nil
		}
		uploadedOutputs[rel] = sig
		syncedOutputs.Add(1)
		uploadedNow++
		return nil
	})
	return uploadedNow, firstErr
}

func outputWatcherLoop() {
	for {
		time.Sleep(4 * time.Second)
		if !autoSyncOutputs.Load() {
			continue
		}
		scanAndUploadOutputs(false)
	}
}

type workflowListResp struct {
	AccessToken string `json:"access_token"`
	Files       []struct {
		ID        string `json:"id"`
		RelPath   string `json:"rel_path"`
		SizeBytes int64  `json:"size_bytes"`
	} `json:"files"`
}

type workflowTargetResp struct {
	AccessToken string `json:"access_token"`
	FolderID    string `json:"folder_id"`
	FileID      string `json:"file_id"`
	Name        string `json:"name"`
}

func pullWorkflowsFromDrive() (int, error) {
	workflowSyncMu.Lock()
	defer workflowSyncMu.Unlock()

	if _, err := os.Stat("/content/ComfyUI"); err != nil {
		return 0, err
	}
	_ = os.MkdirAll(workflowLocalRoot, 0755)

	u := fmt.Sprintf("%s/api/agent/workflows/list?%s", publicURL, authQuery())
	resp, err := apiClient.Get(u)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return 0, fmt.Errorf("workflows list HTTP %d", resp.StatusCode)
	}
	var wl workflowListResp
	if err := json.NewDecoder(resp.Body).Decode(&wl); err != nil {
		return 0, err
	}
	pulled := 0
	for _, f := range wl.Files {
		cleanRel := filepath.Clean(strings.ReplaceAll(f.RelPath, "\\", "/"))
		if cleanRel == "." || strings.HasPrefix(cleanRel, "..") || filepath.IsAbs(cleanRel) {
			continue
		}
		dst := filepath.Join(workflowLocalRoot, cleanRel)
		if st, err := os.Stat(dst); err == nil && st.Size() == f.SizeBytes && f.SizeBytes > 0 {
			uploadedWorkflows[cleanRel] = outputFileSig{size: st.Size(), modUnix: st.ModTime().UnixNano()}
			continue
		}
		if err := downloadDriveFile(context.Background(), wl.AccessToken, f.ID, dst, f.SizeBytes, nil); err != nil {
			log.Printf("[workflow-sync] pull %s failed: %v", cleanRel, err)
			continue
		}
		if st, err := os.Stat(dst); err == nil {
			uploadedWorkflows[cleanRel] = outputFileSig{size: st.Size(), modUnix: st.ModTime().UnixNano()}
		}
		pulled++
	}
	workflowsPulled.Store(true)
	if pulled > 0 {
		log.Printf("[workflow-sync] pulled %d workflows from Drive", pulled)
	}
	return pulled, nil
}

func pushWorkflowToDrive(localPath, relPath string) error {
	data, err := os.ReadFile(localPath)
	if err != nil {
		return err
	}
	body, _ := json.Marshal(map[string]any{"rel_path": relPath})
	u := fmt.Sprintf("%s/api/agent/workflows/upload-target?%s", publicURL, authQuery())
	req, err := http.NewRequest("POST", u, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := apiClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("workflow upload-target HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var wt workflowTargetResp
	if err := json.NewDecoder(resp.Body).Decode(&wt); err != nil {
		return err
	}

	if wt.FileID != "" {
		// In-place update existing workflow file
		patchURL := fmt.Sprintf("https://www.googleapis.com/upload/drive/v3/files/%s?uploadType=media", url.PathEscape(wt.FileID))
		pReq, err := http.NewRequest("PATCH", patchURL, bytes.NewReader(data))
		if err != nil {
			return err
		}
		pReq.Header.Set("Authorization", "Bearer "+wt.AccessToken)
		pReq.Header.Set("Content-Type", "application/json")
		pResp, err := apiClient.Do(pReq)
		if err != nil {
			return err
		}
		raw, _ := io.ReadAll(io.LimitReader(pResp.Body, 512))
		_ = pResp.Body.Close()
		if pResp.StatusCode < 200 || pResp.StatusCode >= 300 {
			return fmt.Errorf("workflow PATCH HTTP %d: %s", pResp.StatusCode, strings.TrimSpace(string(raw)))
		}
		log.Printf("[workflow-sync] updated %s (%d bytes)", relPath, len(data))
		return nil
	}

	// Create new workflow file via resumable upload
	metaBytes, _ := json.Marshal(map[string]any{
		"name":    wt.Name,
		"parents": []string{wt.FolderID},
	})
	initReq, err := http.NewRequest("POST", "https://www.googleapis.com/upload/drive/v3/files?uploadType=resumable", bytes.NewReader(metaBytes))
	if err != nil {
		return err
	}
	initReq.Header.Set("Authorization", "Bearer "+wt.AccessToken)
	initReq.Header.Set("Content-Type", "application/json; charset=UTF-8")
	initReq.Header.Set("X-Upload-Content-Type", "application/json")
	initReq.Header.Set("X-Upload-Content-Length", strconv.Itoa(len(data)))
	initResp, err := apiClient.Do(initReq)
	if err != nil {
		return err
	}
	loc := initResp.Header.Get("Location")
	status := initResp.StatusCode
	raw, _ := io.ReadAll(io.LimitReader(initResp.Body, 512))
	_ = initResp.Body.Close()
	if status < 200 || status >= 300 || loc == "" {
		return fmt.Errorf("workflow create init HTTP %d: %s", status, strings.TrimSpace(string(raw)))
	}
	putReq, err := http.NewRequest("PUT", loc, bytes.NewReader(data))
	if err != nil {
		return err
	}
	putReq.Header.Set("Content-Type", "application/json")
	putResp, err := apiClient.Do(putReq)
	if err != nil {
		return err
	}
	putRaw, _ := io.ReadAll(io.LimitReader(putResp.Body, 512))
	_ = putResp.Body.Close()
	if putResp.StatusCode < 200 || putResp.StatusCode >= 300 {
		return fmt.Errorf("workflow create PUT HTTP %d: %s", putResp.StatusCode, strings.TrimSpace(string(putRaw)))
	}
	log.Printf("[workflow-sync] created %s (%d bytes)", relPath, len(data))
	return nil
}

func scanAndPushWorkflows() {
	workflowSyncMu.Lock()
	defer workflowSyncMu.Unlock()

	if _, err := os.Stat(workflowLocalRoot); err != nil {
		return
	}
	_ = filepath.WalkDir(workflowLocalRoot, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		name := d.Name()
		if strings.HasPrefix(name, ".") || !strings.HasSuffix(strings.ToLower(name), ".json") {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.Size() <= 0 {
			return nil
		}
		rel, err := filepath.Rel(workflowLocalRoot, p)
		if err != nil {
			return nil
		}
		sig := outputFileSig{size: info.Size(), modUnix: info.ModTime().UnixNano()}
		if prev, ok := uploadedWorkflows[rel]; ok && prev == sig {
			return nil
		}
		prevSeen, hasSeen := seenWorkflows[rel]
		seenWorkflows[rel] = sig
		if (!hasSeen || prevSeen != sig) && time.Since(info.ModTime()) < time.Second {
			return nil
		}
		if err := pushWorkflowToDrive(p, rel); err != nil {
			log.Printf("[workflow-sync] push %s failed: %v", rel, err)
			return nil
		}
		uploadedWorkflows[rel] = sig
		return nil
	})
}

func workflowWatcherLoop() {
	for {
		time.Sleep(4 * time.Second)
		if _, err := os.Stat("/content/ComfyUI"); err != nil {
			continue
		}
		if !workflowsPulled.Load() {
			_, _ = pullWorkflowsFromDrive()
		}
		scanAndPushWorkflows()
	}
}

func main() {
	if publicURL == "" || account == "" || sid == "" || token == "" {
		log.Fatal("missing AGENT_PUBLIC_URL / AGENT_ACCOUNT / AGENT_SID / AGENT_TOKEN")
	}
	autoSyncOutputs.Store(true)
	log.Printf("[colab-agent] starting for %s/%s -> %s", account, sid, publicURL)

	go heartbeatLoop()
	go outputWatcherLoop()
	go workflowWatcherLoop()

	for {
		ctrlURL := fmt.Sprintf("%s/api/tunnel/control?%s", publicURL, authQuery())
		resp, err := httpClient.Get(ctrlURL)
		if err != nil {
			log.Printf("[colab-agent] control connect error: %v", err)
			time.Sleep(2 * time.Second)
			continue
		}
		if resp.StatusCode != 200 {
			log.Printf("[colab-agent] control HTTP %d", resp.StatusCode)
			_ = resp.Body.Close()
			time.Sleep(3 * time.Second)
			continue
		}

		log.Printf("[colab-agent] connected to control stream")
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 0, 64*1024), 2*1024*1024)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" || line == "PING" {
				continue
			}
			if strings.HasPrefix(line, "DIAL ") {
				cid := strings.TrimSpace(strings.TrimPrefix(line, "DIAL "))
				go handleDial(cid)
			} else if strings.HasPrefix(line, "CMD ") {
				parts := strings.SplitN(strings.TrimPrefix(line, "CMD "), " ", 2)
				if len(parts) == 2 {
					go handleCommand(parts[0], parts[1])
				}
			} else if strings.HasPrefix(line, "KILL ") {
				cmdID := strings.TrimSpace(strings.TrimPrefix(line, "KILL "))
				activeMu.Lock()
				if cancel, ok := activeCmds[cmdID]; ok {
					cancel()
				}
				activeMu.Unlock()
			}
		}
		_ = resp.Body.Close()
		log.Printf("[colab-agent] control stream disconnected, retrying in 2s...")
		time.Sleep(2 * time.Second)
	}
}

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type Job struct {
	ID         string `json:"id"`
	Type       string `json:"type"` // "generate" | "download"
	Account    string `json:"account"`
	Hardware   string `json:"hardware"`
	Status     string `json:"status"` // "running" | "succeeded" | "failed"
	Summary    string `json:"summary"`
	OutputPath string `json:"output_path,omitempty"`
	Error      string `json:"error,omitempty"`
	CreatedAt  string `json:"created_at"`
	FinishedAt string `json:"finished_at,omitempty"`
	Logs       string `json:"logs"`
}

type GenerateRequest struct {
	Account    string  `json:"account"`
	Hardware   string  `json:"hardware"`
	Checkpoint string  `json:"checkpoint"`
	Prompt     string  `json:"prompt"`
	NegPrompt  string  `json:"neg_prompt"`
	Width      int     `json:"width"`
	Height     int     `json:"height"`
	Steps      int     `json:"steps"`
	CFG        float64 `json:"cfg"`
	Seed       int64   `json:"seed"`
	AutoStop   bool    `json:"auto_stop"`
}

type DownloadModelRequest struct {
	Account  string `json:"account"`
	Category string `json:"category"`
	Filename string `json:"filename"`
	URL      string `json:"url"`
	Token    string `json:"token"`
}

type JobManager struct {
	baseDir string
	colab   *ColabManager
	mu      sync.RWMutex
	jobs    []*Job
}

func NewJobManager(baseDir string, colab *ColabManager) *JobManager {
	jm := &JobManager{baseDir: baseDir, colab: colab}
	if b, err := os.ReadFile(filepath.Join(baseDir, "jobs.json")); err == nil {
		_ = json.Unmarshal(b, &jm.jobs)
		// Mark any stale running jobs from previous process as failed
		for _, j := range jm.jobs {
			if j.Status == "running" {
				j.Status = "failed"
				j.Error = "服务重启中断"
			}
		}
	}
	return jm
}

func (jm *JobManager) saveLocked() {
	if len(jm.jobs) > 50 {
		jm.jobs = jm.jobs[:50]
	}
	if b, err := json.MarshalIndent(jm.jobs, "", "  "); err == nil {
		_ = os.WriteFile(filepath.Join(jm.baseDir, "jobs.json"), b, 0600)
	}
}

func (jm *JobManager) List() []*Job {
	jm.mu.RLock()
	defer jm.mu.RUnlock()
	out := make([]*Job, len(jm.jobs))
	copy(out, jm.jobs)
	return out
}

func (jm *JobManager) Get(id string) *Job {
	jm.mu.RLock()
	defer jm.mu.RUnlock()
	for _, j := range jm.jobs {
		if j.ID == id {
			cp := *j
			return &cp
		}
	}
	return nil
}

func (jm *JobManager) appendLog(j *Job, line string) {
	jm.mu.Lock()
	j.Logs += line + "\n"
	if strings.HasPrefix(line, "SUCCESS_OUTPUT:") {
		j.OutputPath = strings.TrimSpace(strings.TrimPrefix(line, "SUCCESS_OUTPUT:"))
	}
	jm.mu.Unlock()
}

func (jm *JobManager) finish(j *Job, status, errMsg string) {
	jm.mu.Lock()
	j.Status = status
	j.Error = errMsg
	j.FinishedAt = time.Now().Format(time.RFC3339)
	jm.saveLocked()
	jm.mu.Unlock()
}

func (jm *JobManager) runStreamCmd(ctx context.Context, j *Job, name string, args []string, stdinStr string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = jm.baseDir
	if stdinStr != "" {
		cmd.Stdin = strings.NewReader(stdinStr)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		return err
	}
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		jm.appendLog(j, sc.Text())
	}
	return cmd.Wait()
}

func (jm *JobManager) StartGenerate(req GenerateRequest) (*Job, error) {
	if err := jm.colab.ValidateAccountName(req.Account); err != nil {
		return nil, err
	}
	if req.Checkpoint == "" {
		req.Checkpoint = "v1-5-pruned-emaonly-fp16.safetensors"
	}
	if req.Hardware == "" {
		req.Hardware = "T4"
	}
	if req.Width <= 0 {
		req.Width = 512
	}
	if req.Height <= 0 {
		req.Height = 512
	}
	if req.Steps <= 0 {
		req.Steps = 20
	}
	if req.CFG <= 0 {
		req.CFG = 7.0
	}
	if req.Seed < 0 {
		req.Seed = rand.Int64N(2147483647)
	}

	j := &Job{
		ID:        fmt.Sprintf("gen-%d", time.Now().UnixMilli()),
		Type:      "generate",
		Account:   req.Account,
		Hardware:  req.Hardware,
		Status:    "running",
		Summary:   fmt.Sprintf("[%s/%s] %s", req.Account, req.Hardware, truncate(req.Prompt, 48)),
		CreatedAt: time.Now().Format(time.RFC3339),
	}
	jm.mu.Lock()
	jm.jobs = append([]*Job{j}, jm.jobs...)
	jm.saveLocked()
	jm.mu.Unlock()

	go jm.executeGenerate(j, req)
	return j, nil
}

func (jm *JobManager) executeGenerate(j *Job, req GenerateRequest) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()

	accSh := filepath.Join(jm.baseDir, "colab_acc.sh")
	session := "studio"

	// 1. Check if session 'studio' already exists; otherwise create it
	st := jm.colab.RefreshAccount(ctx, req.Account)
	hasStudio := false
	for _, s := range st.Sessions {
		if s.Name == session {
			hasStudio = true
			break
		}
	}
	if !hasStudio {
		jm.appendLog(j, fmt.Sprintf("=== 正在为 %s 分配 %s 运行时 (%s) ===", req.Account, req.Hardware, session))
		args := []string{req.Account, "new", "-s", session}
		if strings.ToUpper(req.Hardware) != "CPU" {
			args = append(args, "--gpu", strings.ToUpper(req.Hardware))
		}
		if err := jm.runStreamCmd(ctx, j, accSh, args, ""); err != nil {
			jm.finish(j, "failed", "分配 Colab 运行时失败，请检查该账号是否有残留会话或 GPU 配额")
			return
		}
	} else {
		jm.appendLog(j, fmt.Sprintf("=== 复用 %s 已有运行时 (%s) ===", req.Account, session))
	}

	if req.AutoStop {
		defer func() {
			jm.appendLog(j, "=== 自动停止并释放运行时 ===")
			_ = jm.runStreamCmd(context.Background(), j, accSh, []string{req.Account, "stop", "-s", session}, "")
			jm.colab.RefreshAccount(context.Background(), req.Account)
		}()
	}

	// 2. Upload drive token + helper scripts
	for _, pair := range [][2]string{
		{"accounts/acc1/drive_token.json", "/content/.drive_token.json"},
		{"colab_scripts/drive_sync.py", "/content/drive_sync.py"},
		{"colab_scripts/comfy_generate.py", "/content/comfy_generate.py"},
	} {
		if err := jm.runStreamCmd(ctx, j, accSh, []string{req.Account, "upload", "-s", session, pair[0], pair[1]}, ""); err != nil {
			jm.finish(j, "failed", "上传脚本到 Colab 失败: "+err.Error())
			return
		}
	}

	// 3. Execute ComfyUI setup + generation
	pyPayload := fmt.Sprintf(`import os, re, subprocess, sys, importlib.util
sys.path.insert(0, "/content")
if not os.path.exists("/content/ComfyUI"):
    print("Cloning ComfyUI...", flush=True)
    subprocess.run(["git", "clone", "--depth", "1", "https://github.com/comfyanonymous/ComfyUI.git", "/content/ComfyUI"], check=True)
    reqs = [l.strip() for l in open("/content/ComfyUI/requirements.txt") if l.strip() and not l.strip().startswith("#") and not re.match(r"^(torch|torchvision|torchaudio)\b", l.strip(), re.I)]
    open("/tmp/comfy_reqs.txt", "w").write("\n".join(reqs) + "\n")
    print(f"Installing {len(reqs)} ComfyUI deps...", flush=True)
    subprocess.run([sys.executable, "-m", "pip", "install", "-q", "-r", "/tmp/comfy_reqs.txt"], check=True)

os.environ["CKPT_NAME"] = %q
os.environ["PROMPT_TEXT"] = %q
os.environ["NEG_TEXT"] = %q
os.environ["WIDTH"] = "%d"
os.environ["HEIGHT"] = "%d"
os.environ["STEPS"] = "%d"
os.environ["CFG"] = "%.2f"
os.environ["SEED"] = "%d"
os.environ["RUN_TAG"] = %q

spec = importlib.util.spec_from_file_location("comfy_generate", "/content/comfy_generate.py")
mod = importlib.util.module_from_spec(spec)
spec.loader.exec_module(mod)
mod.main()

if os.path.exists("/content/.drive_token.json"):
    os.remove("/content/.drive_token.json")
`, req.Checkpoint, req.Prompt, req.NegPrompt, req.Width, req.Height, req.Steps, req.CFG, req.Seed, req.Account)

	if err := jm.runStreamCmd(ctx, j, accSh, []string{req.Account, "exec", "-s", session, "--timeout", "600"}, pyPayload); err != nil {
		jm.finish(j, "failed", "ComfyUI 生成执行失败，请查看日志")
		return
	}
	jm.colab.RefreshAccount(context.Background(), req.Account)
	jm.finish(j, "succeeded", "")
}

func (jm *JobManager) StartDownloadModel(req DownloadModelRequest) (*Job, error) {
	if err := jm.colab.ValidateAccountName(req.Account); err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.URL) == "" || strings.TrimSpace(req.Filename) == "" || strings.TrimSpace(req.Category) == "" {
		return nil, fmt.Errorf("URL、分类和文件名均不能为空")
	}
	if strings.Contains(req.Filename, "/") || strings.Contains(req.Filename, "..") {
		return nil, fmt.Errorf("文件名非法")
	}

	j := &Job{
		ID:        fmt.Sprintf("dl-%d", time.Now().UnixMilli()),
		Type:      "download",
		Account:   req.Account,
		Hardware:  "CPU",
		Status:    "running",
		Summary:   fmt.Sprintf("离线拉取 %s/%s (%s CPU)", req.Category, req.Filename, req.Account),
		CreatedAt: time.Now().Format(time.RFC3339),
	}
	jm.mu.Lock()
	jm.jobs = append([]*Job{j}, jm.jobs...)
	jm.saveLocked()
	jm.mu.Unlock()

	go jm.executeDownload(j, req)
	return j, nil
}

func (jm *JobManager) executeDownload(j *Job, req DownloadModelRequest) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()

	accSh := filepath.Join(jm.baseDir, "colab_acc.sh")
	session := "dl-worker"

	jm.appendLog(j, fmt.Sprintf("=== 启动 %s 免费 CPU 容器执行离线下载 ===", req.Account))
	if err := jm.runStreamCmd(ctx, j, accSh, []string{req.Account, "new", "-s", session}, ""); err != nil {
		jm.finish(j, "failed", "创建下载 CPU 容器失败（请确保该账号无占满的活跃会话）")
		return
	}
	defer func() {
		jm.appendLog(j, "=== 下载结束，自动释放 CPU 容器 ===")
		_ = jm.runStreamCmd(context.Background(), j, accSh, []string{req.Account, "stop", "-s", session}, "")
		jm.colab.RefreshAccount(context.Background(), req.Account)
	}()

	for _, pair := range [][2]string{
		{"accounts/acc1/drive_token.json", "/content/.drive_token.json"},
		{"colab_scripts/drive_sync.py", "/content/drive_sync.py"},
	} {
		if err := jm.runStreamCmd(ctx, j, accSh, []string{req.Account, "upload", "-s", session, pair[0], pair[1]}, ""); err != nil {
			jm.finish(j, "failed", "上传同步脚本失败")
			return
		}
	}

	authHeader := ""
	if strings.TrimSpace(req.Token) != "" {
		authHeader = "Authorization: Bearer " + strings.TrimSpace(req.Token)
	}
	relPath := fmt.Sprintf("models/%s/%s", req.Category, req.Filename)
	pyPayload := fmt.Sprintf(`import os, sys
sys.path.insert(0, "/content")
import drive_sync
drive_sync.cmd_fetch_to_drive(%q, %q, %q)
if os.path.exists("/content/.drive_token.json"):
    os.remove("/content/.drive_token.json")
`, req.URL, relPath, authHeader)

	if err := jm.runStreamCmd(ctx, j, accSh, []string{req.Account, "exec", "-s", session, "--timeout", "1200"}, pyPayload); err != nil {
		jm.finish(j, "failed", "离线拉取失败，请检查链接或 Token")
		return
	}
	jm.finish(j, "succeeded", "")
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "..."
}

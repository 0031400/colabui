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

type StartProxyRequest struct {
	Account    string `json:"account"`
	SID        string `json:"sid"`
	Hardware   string `json:"hardware"`
	Checkpoint string `json:"checkpoint"`
	PublicURL  string `json:"public_url,omitempty"`
}

type JobManager struct {
	baseDir       string
	colab         *ColabManager
	drive         *DriveManager
	tunnels       *TunnelManager
	auth          *AuthManager
	mu            sync.RWMutex
	jobs          []*Job
	bootstrapMu   sync.Mutex
	bootstrapping map[string]chan struct{}
}

func NewJobManager(baseDir string, colab *ColabManager, drive *DriveManager, tunnels *TunnelManager, auth *AuthManager) *JobManager {
	jm := &JobManager{
		baseDir:       baseDir,
		colab:         colab,
		drive:         drive,
		tunnels:       tunnels,
		auth:          auth,
		bootstrapping: make(map[string]chan struct{}),
	}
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
	jm.drive.InvalidateOutputs()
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
	jm.drive.InvalidateModels()
	jm.finish(j, "succeeded", "")
}

func (jm *JobManager) StartComfyProxy(req StartProxyRequest) (*Job, *TunnelRecord, error) {
	if err := jm.colab.ValidateAccountName(req.Account); err != nil {
		return nil, nil, err
	}
	req.SID = strings.TrimSpace(req.SID)
	if req.SID == "" {
		req.SID = "0"
	}
	if !validSIDRe.MatchString(req.SID) {
		return nil, nil, fmt.Errorf("会话 ID 仅支持 1-16 位字母、数字、下划线或短横线")
	}
	if strings.TrimSpace(req.Hardware) == "" {
		req.Hardware = "T4"
	}

	pubURL := strings.TrimRight(strings.TrimSpace(jm.auth.Config().PublicURL), "/")
	if pubURL == "" {
		pubURL = strings.TrimRight(strings.TrimSpace(req.PublicURL), "/")
	}
	if pubURL == "" {
		return nil, nil, fmt.Errorf("请先在「转发设置」中配置公网转发地址 (public_url)")
	}

	sessionName := "studio"
	if req.SID != "0" {
		sessionName = "studio-" + req.SID
	}

	rec, err := jm.tunnels.EnsureTunnel(req.Account, req.SID, sessionName, req.Hardware)
	if err != nil {
		return nil, nil, err
	}

	j := &Job{
		ID:        fmt.Sprintf("proxy-%d", time.Now().UnixMilli()),
		Type:      "proxy",
		Account:   req.Account,
		Hardware:  req.Hardware,
		Status:    "running",
		Summary:   fmt.Sprintf("启动 ComfyUI 转发 /comfyui/%s/%s/ (%s)", req.Account, req.SID, req.Hardware),
		CreatedAt: time.Now().Format(time.RFC3339),
	}
	jm.mu.Lock()
	jm.jobs = append([]*Job{j}, jm.jobs...)
	jm.saveLocked()
	jm.mu.Unlock()

	go jm.executeStartProxy(j, req, rec, pubURL)

	pubRec := *rec
	pubRec.Token = ""
	return j, &pubRec, nil
}

func (jm *JobManager) executeStartProxy(j *Job, req StartProxyRequest, rec *TunnelRecord, pubURL string) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()

	accSh := filepath.Join(jm.baseDir, "colab_acc.sh")
	session := rec.SessionName

	st := jm.colab.RefreshAccount(ctx, req.Account)
	hasSession := false
	for _, s := range st.Sessions {
		if s.Name == session {
			hasSession = true
			break
		}
	}
	if !hasSession {
		jm.appendLog(j, fmt.Sprintf("=== 正在为 %s 分配 %s 运行时 (%s) ===", req.Account, req.Hardware, session))
		args := []string{req.Account, "new", "-s", session}
		if strings.ToUpper(req.Hardware) != "CPU" {
			args = append(args, "--gpu", strings.ToUpper(req.Hardware))
		}
		if err := jm.runStreamCmd(ctx, j, accSh, args, ""); err != nil {
			jm.finish(j, "failed", "分配 Colab 运行时失败，请检查账号配额或残留会话")
			return
		}
	} else {
		jm.appendLog(j, fmt.Sprintf("=== 复用 %s 已有运行时 (%s) ===", req.Account, session))
	}

	jm.appendLog(j, "=== 上传同步脚本与反向隧道代理到 Colab ===")
	for _, pair := range [][2]string{
		{"accounts/acc1/drive_token.json", "/content/.drive_token.json"},
		{"colab_scripts/drive_sync.py", "/content/drive_sync.py"},
		{"colab_scripts/tunnel_agent.py", "/content/tunnel_agent.py"},
	} {
		if err := jm.runStreamCmd(ctx, j, accSh, []string{req.Account, "upload", "-s", session, pair[0], pair[1]}, ""); err != nil {
			jm.finish(j, "failed", "上传脚本到 Colab 失败: "+err.Error())
			return
		}
	}

	pyPayload := fmt.Sprintf(`import os, re, subprocess, sys, time, urllib.request
sys.path.insert(0, "/content")

if not os.path.exists("/content/ComfyUI"):
    print("Cloning ComfyUI...", flush=True)
    subprocess.run(["git", "clone", "--depth", "1", "https://github.com/comfyanonymous/ComfyUI.git", "/content/ComfyUI"], check=True)
    reqs = [l.strip() for l in open("/content/ComfyUI/requirements.txt") if l.strip() and not l.strip().startswith("#") and not re.match(r"^(torch|torchvision|torchaudio)\b", l.strip(), re.I)]
    open("/tmp/comfy_reqs.txt", "w").write("\n".join(reqs) + "\n")
    print(f"Installing {len(reqs)} ComfyUI deps...", flush=True)
    subprocess.run([sys.executable, "-m", "pip", "install", "-q", "-r", "/tmp/comfy_reqs.txt"], check=True)

ckpt = %q
if ckpt:
    dst = os.path.join("/content/ComfyUI/models/checkpoints", ckpt)
    if not os.path.exists(dst):
        print(f"Pulling checkpoint {ckpt} from acc1 Drive...", flush=True)
        import drive_sync
        drive_sync.cmd_pull_model("models/checkpoints/" + ckpt, dst)
    else:
        print(f"Checkpoint already cached: {ckpt}", flush=True)

def comfy_alive():
    try:
        with urllib.request.urlopen("http://127.0.0.1:8188/system_stats", timeout=2) as r:
            return r.status == 200
    except Exception:
        return False

if not comfy_alive():
    import torch
    cmd = [sys.executable, "main.py", "--listen", "127.0.0.1", "--port", "8188", "--disable-auto-launch"]
    if not torch.cuda.is_available():
        cmd.append("--cpu")
    print("Starting ComfyUI headless server:", " ".join(cmd), flush=True)
    log_f = open("/tmp/comfyui.log", "ab")
    subprocess.Popen(cmd, cwd="/content/ComfyUI", stdout=log_f, stderr=log_f, start_new_session=True)
    ok = False
    for i in range(60):
        time.sleep(2)
        if comfy_alive():
            ok = True
            print(f"ComfyUI ready on 127.0.0.1:8188 ({(i+1)*2}s)", flush=True)
            break
    if not ok:
        print("ComfyUI failed to start! Tail /tmp/comfyui.log:", flush=True)
        print(open("/tmp/comfyui.log", errors="ignore").read()[-2000:], flush=True)
        sys.exit(1)
else:
    print("ComfyUI already running on 127.0.0.1:8188", flush=True)

subprocess.run(["pkill", "-f", "tunnel_agent.py"], check=False)
time.sleep(0.5)

env = os.environ.copy()
env["TUNNEL_PUBLIC_URL"] = %q
env["TUNNEL_ACCOUNT"] = %q
env["TUNNEL_SID"] = %q
env["TUNNEL_TOKEN"] = %q
env["COMFY_HOST"] = "127.0.0.1"
env["COMFY_PORT"] = "8188"

tlog = open("/tmp/tunnel_agent.log", "ab")
proc = subprocess.Popen([sys.executable, "/content/tunnel_agent.py"], env=env, stdout=tlog, stderr=tlog, start_new_session=True)
time.sleep(2)
if proc.poll() is not None:
    print("tunnel_agent exited unexpectedly!", flush=True)
    print(open("/tmp/tunnel_agent.log", errors="ignore").read()[-1500:], flush=True)
    sys.exit(1)

if os.path.exists("/content/.drive_token.json"):
    os.remove("/content/.drive_token.json")

print("Tunnel agent started (pid=%d), connecting to %s" %% (proc.pid, %q), flush=True)
`, req.Checkpoint, pubURL, req.Account, req.SID, rec.Token, pubURL)

	jm.appendLog(j, fmt.Sprintf("=== 启动 ComfyUI 并建立反向隧道 -> %s/comfyui/%s/%s/ ===", pubURL, req.Account, req.SID))
	if err := jm.runStreamCmd(ctx, j, accSh, []string{req.Account, "exec", "-s", session, "--timeout", "600"}, pyPayload); err != nil {
		jm.finish(j, "failed", "启动 ComfyUI 或反向隧道失败，请查看日志")
		return
	}

	// Wait briefly for agent control channel to register
	connected := false
	for i := 0; i < 15; i++ {
		if jm.tunnels.IsConnected(rec.Key) {
			connected = true
			break
		}
		time.Sleep(1 * time.Second)
	}
	jm.colab.RefreshAccount(context.Background(), req.Account)
	if connected {
		jm.appendLog(j, fmt.Sprintf("=== 转发已就绪：%s/comfyui/%s/%s/ ===", pubURL, req.Account, req.SID))
		jm.finish(j, "succeeded", "")
	} else {
		jm.appendLog(j, "=== Agent 已启动，但暂未收到回连（请确认公网转发地址可从外网访问） ===")
		jm.finish(j, "failed", fmt.Sprintf("Agent 尚未连回 %s，请检查防火墙端口与公网地址配置", pubURL))
	}
}

func (jm *JobManager) resolvePublicURL(fallback string) string {
	pub := strings.TrimRight(strings.TrimSpace(jm.auth.Config().PublicURL), "/")
	if pub == "" {
		pub = strings.TrimRight(strings.TrimSpace(fallback), "/")
	}
	return pub
}

// BootstrapAgent downloads and starts the Go colab-agent binary inside a Colab session (only uses colab cli once).
func (jm *JobManager) BootstrapAgent(ctx context.Context, acc, sid, fallbackPublicURL string) (*TunnelRecord, error) {
	if err := jm.colab.ValidateAccountName(acc); err != nil {
		return nil, err
	}
	sid = strings.TrimSpace(sid)
	if !validSIDRe.MatchString(sid) {
		return nil, fmt.Errorf("会话 ID 格式非法")
	}
	pubURL := jm.resolvePublicURL(fallbackPublicURL)
	if pubURL == "" {
		return nil, fmt.Errorf("请先在右上角「转发设置」中配置公网转发地址 (public_url)")
	}

	rec, err := jm.tunnels.EnsureTunnel(acc, sid, sid, "")
	if err != nil {
		return nil, err
	}

	// Serialize concurrent BootstrapAgent calls for the same session so a second call never pkills the first agent mid-command.
	for {
		if jm.tunnels.IsConnected(rec.Key) {
			pub := *rec
			pub.Token = ""
			pub.Connected = true
			return &pub, nil
		}
		jm.bootstrapMu.Lock()
		if waitCh, busy := jm.bootstrapping[rec.Key]; busy {
			jm.bootstrapMu.Unlock()
			select {
			case <-waitCh:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		doneCh := make(chan struct{})
		jm.bootstrapping[rec.Key] = doneCh
		jm.bootstrapMu.Unlock()
		defer func(k string, ch chan struct{}) {
			jm.bootstrapMu.Lock()
			delete(jm.bootstrapping, k)
			jm.bootstrapMu.Unlock()
			close(ch)
		}(rec.Key, doneCh)
		break
	}
	if jm.tunnels.IsConnected(rec.Key) {
		pub := *rec
		pub.Token = ""
		pub.Connected = true
		return &pub, nil
	}

	py := fmt.Sprintf(`import os, subprocess, sys, time, urllib.parse
pub = %q
acc = %q
sid = %q
tok = %q
q = urllib.parse.urlencode({"account": acc, "sid": sid, "token": tok})
bin_url = f"{pub}/api/agent/binary?{q}"

subprocess.run(["pkill", "-f", "/content/colab-agent"], check=False)
subprocess.run(["pkill", "-f", "tunnel_agent.py"], check=False)
time.sleep(0.2)

subprocess.run(["curl", "-fsSL", "-o", "/content/colab-agent", bin_url], check=True)
os.chmod("/content/colab-agent", 0o755)

env = os.environ.copy()
env["AGENT_PUBLIC_URL"] = pub
env["AGENT_ACCOUNT"] = acc
env["AGENT_SID"] = sid
env["AGENT_TOKEN"] = tok
env["COMFY_HOST"] = "127.0.0.1"
env["COMFY_PORT"] = "8188"

log_f = open("/tmp/colab_agent.log", "ab")
proc = subprocess.Popen(["/content/colab-agent"], env=env, stdout=log_f, stderr=log_f, start_new_session=True)
time.sleep(1.2)
if proc.poll() is not None:
    print(open("/tmp/colab_agent.log", errors="ignore").read()[-1000:])
    sys.exit(1)
print("colab-agent started pid=", proc.pid)
`, pubURL, acc, sid, rec.Token)

	execCmd := exec.CommandContext(ctx, filepath.Join(jm.baseDir, "colab_acc.sh"), acc, "exec", "-s", sid, "--timeout", "45")
	execCmd.Dir = jm.baseDir
	execCmd.Stdin = strings.NewReader(py)
	if out, err := execCmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("部署 Go Agent 失败: %s", strings.TrimSpace(string(out)))
	}

	for i := 0; i < 12; i++ {
		if jm.tunnels.IsConnected(rec.Key) {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	pub := *rec
	pub.Token = ""
	pub.Connected = jm.tunnels.IsConnected(rec.Key)
	return &pub, nil
}

func (jm *JobManager) StartSessionComfyUI(acc, sid, checkpoint, fallbackPublicURL string) (*Job, error) {
	if err := jm.colab.ValidateAccountName(acc); err != nil {
		return nil, err
	}
	sid = strings.TrimSpace(sid)
	if !validSIDRe.MatchString(sid) {
		return nil, fmt.Errorf("会话 ID 格式非法")
	}

	j := &Job{
		ID:        fmt.Sprintf("comfy-%d", time.Now().UnixMilli()),
		Type:      "comfy_start",
		Account:   acc,
		Hardware:  "session:" + sid,
		Status:    "running",
		Summary:   fmt.Sprintf("开启 ComfyUI (%s / 会话 %s · Drive Zip)", acc, sid),
		CreatedAt: time.Now().Format(time.RFC3339),
	}
	jm.mu.Lock()
	jm.jobs = append([]*Job{j}, jm.jobs...)
	jm.saveLocked()
	jm.mu.Unlock()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()

		key := acc + "/" + sid
		if !jm.tunnels.IsConnected(key) {
			jm.appendLog(j, "=== Go Agent 尚未在线，正在自动部署 colab-agent ===")
			if _, err := jm.BootstrapAgent(ctx, acc, sid, fallbackPublicURL); err != nil {
				jm.finish(j, "failed", err.Error())
				return
			}
		}

		tokInfo, err := jm.drive.AccessTokenAndComfyZip(ctx)
		if err != nil {
			jm.finish(j, "failed", "获取 Drive Token/Zip 信息失败: "+err.Error())
			return
		}
		if tokInfo.EnvComfyUIID == "" {
			jm.finish(j, "failed", "Drive 主仓未找到 AI_Studio/env/comfyui-fixed.zip")
			return
		}

		doneCh := make(chan AgentEvent, 1)
		jm.tunnels.RegisterCmdHandler(j.ID, func(ev AgentEvent) {
			switch ev.Type {
			case "log":
				jm.appendLog(j, ev.Log)
			case "done":
				select {
				case doneCh <- ev:
				default:
				}
			}
		})
		defer jm.tunnels.UnregisterCmdHandler(j.ID)

		jm.appendLog(j, "=== 通过 Go Agent 下发 ComfyUI 启动指令 ===")
		payload := map[string]any{
			"action":            "start_comfyui",
			"access_token":      tokInfo.AccessToken,
			"comfy_zip_id":      tokInfo.EnvComfyUIID,
			"comfy_zip_size":    tokInfo.EnvComfyUISize,
			"comfy_wheels_id":   tokInfo.EnvWheelsID,
			"comfy_wheels_size": tokInfo.EnvWheelsSize,
		}
		if err := jm.tunnels.SendCommand(key, j.ID, payload); err != nil {
			jm.finish(j, "failed", err.Error())
			return
		}

		select {
		case ev := <-doneCh:
			if ev.OK {
				jm.colab.SetComfyRunning(acc, sid, true)
				jm.finish(j, "succeeded", "")
			} else {
				jm.finish(j, "failed", ev.Error)
			}
		case <-ctx.Done():
			_ = jm.tunnels.SendKill(key, j.ID)
			jm.finish(j, "failed", "启动 ComfyUI 超时")
		}
	}()
	return j, nil
}

func (jm *JobManager) StopSessionComfyUI(ctx context.Context, acc, sid string) error {
	if err := jm.colab.ValidateAccountName(acc); err != nil {
		return err
	}
	sid = strings.TrimSpace(sid)
	if !validSIDRe.MatchString(sid) {
		return fmt.Errorf("会话 ID 格式非法")
	}
	key := acc + "/" + sid
	if jm.tunnels.IsConnected(key) {
		rCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		_, err := jm.tunnels.RunAgentRPC(rCtx, key, map[string]any{"action": "stop_comfyui"})
		jm.colab.SetComfyRunning(acc, sid, false)
		return err
	}
	py := `import subprocess
subprocess.run(["pkill", "-f", "ComfyUI/main.py"], check=False)
subprocess.run(["pkill", "-f", "main.py --listen"], check=False)
print("ComfyUI stopped")
`
	cmd := exec.CommandContext(ctx, filepath.Join(jm.baseDir, "colab_acc.sh"), acc, "exec", "-s", sid, "--timeout", "30")
	cmd.Dir = jm.baseDir
	cmd.Stdin = strings.NewReader(py)
	out, err := cmd.CombinedOutput()
	jm.colab.SetComfyRunning(acc, sid, false)
	if err != nil {
		return fmt.Errorf("关闭 ComfyUI 失败: %s", strings.TrimSpace(string(out)))
	}
	return nil
}

func (jm *JobManager) StartSessionTunnel(ctx context.Context, acc, sid, fallbackPublicURL string) (*TunnelRecord, error) {
	rec, err := jm.BootstrapAgent(ctx, acc, sid, fallbackPublicURL)
	if err != nil {
		return nil, err
	}
	jm.tunnels.SetProxyEnabled(acc, sid, true)
	rec.ProxyEnabled = true
	return rec, nil
}

func (jm *JobManager) StopSessionTunnel(ctx context.Context, acc, sid string) error {
	if err := jm.colab.ValidateAccountName(acc); err != nil {
		return err
	}
	// Keep Go Agent alive for heartbeat & model sync; only disable HTTP/WS forwarding
	jm.tunnels.SetProxyEnabled(acc, strings.TrimSpace(sid), false)
	return nil
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "..."
}

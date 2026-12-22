package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type Job struct {
	ID         string `json:"id"`
	UserID     int64  `json:"user_id,omitempty"`
	Type       string `json:"type"` // "generate" | "download" | "comfy_start"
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
	SID      string `json:"sid"`
	Category string `json:"category"`
	Filename string `json:"filename"`
	URL      string `json:"url"`
	Token    string `json:"token"`
}

type JobManager struct {
	baseDir       string
	colab         *ColabManager
	drive         *DriveManager
	tunnels       *TunnelManager
	auth          *AuthManager
	db            *DBStore
	userAccounts  *UserAccountHandler
	mu            sync.RWMutex
	jobs          []*Job
	cancels       map[string]context.CancelFunc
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
		cancels:       make(map[string]context.CancelFunc),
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

func (jm *JobManager) SetDB(db *DBStore) {
	jm.mu.Lock()
	jm.db = db
	jm.mu.Unlock()
	if db == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	dbJobs, err := db.LoadJobsFromDB(ctx, 200)
	if err != nil || len(dbJobs) == 0 {
		return
	}
	jm.mu.Lock()
	seen := make(map[string]bool, len(jm.jobs))
	for _, j := range jm.jobs {
		seen[j.ID] = true
	}
	for _, j := range dbJobs {
		if !seen[j.ID] {
			jm.jobs = append(jm.jobs, j)
		}
	}
	jm.mu.Unlock()
}

func (jm *JobManager) persistJobAsync(j *Job) {
	if jm.db == nil || j == nil || j.UserID <= 0 {
		return
	}
	cp := *j
	finished := cp.Status == "succeeded" || cp.Status == "failed" || cp.Status == "canceled"
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		_ = jm.db.UpsertTaskSnapshot(ctx, cp.ID, cp.UserID, cp.Type, cp.Status, cp.Summary, &cp, cp.Error, finished)
	}()
}

func (jm *JobManager) saveLocked() {
	var legacy []*Job
	var toPersist []*Job
	for _, j := range jm.jobs {
		if j.UserID == 0 {
			j.UserID = extractAccountOwner(j.Account)
		}
		if j.UserID > 0 {
			cp := *j
			toPersist = append(toPersist, &cp)
		} else {
			legacy = append(legacy, j)
		}
	}
	if len(jm.jobs) > 250 {
		jm.jobs = jm.jobs[:250]
	}
	if len(legacy) > 50 {
		legacy = legacy[:50]
	}
	if b, err := json.MarshalIndent(legacy, "", "  "); err == nil {
		_ = os.WriteFile(filepath.Join(jm.baseDir, "jobs.json"), b, 0600)
	}
	if jm.db != nil && len(toPersist) > 0 {
		// Persist the most recent user job (head of list) or any recently mutated entry
		jm.persistJobAsync(toPersist[0])
	}
}

func (jm *JobManager) List() []*Job {
	jm.mu.RLock()
	defer jm.mu.RUnlock()
	out := make([]*Job, len(jm.jobs))
	copy(out, jm.jobs)
	return out
}

func (jm *JobManager) ListForUser(uid int64) []*Job {
	jm.mu.RLock()
	defer jm.mu.RUnlock()
	out := make([]*Job, 0)
	for _, j := range jm.jobs {
		if j.UserID == uid {
			cp := *j
			out = append(out, &cp)
		}
	}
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
	acc, hw := j.Account, j.Hardware
	jm.mu.Unlock()
	if strings.HasPrefix(hw, "session:") && acc != "" {
		sid := strings.TrimPrefix(hw, "session:")
		sessionLogs.Append(acc+"/"+sid, "comfyui", line)
	}
}

func (jm *JobManager) registerCancel(id string, cancel context.CancelFunc) {
	jm.mu.Lock()
	jm.cancels[id] = cancel
	jm.mu.Unlock()
}

func (jm *JobManager) clearCancel(id string) {
	jm.mu.Lock()
	delete(jm.cancels, id)
	jm.mu.Unlock()
}

func (jm *JobManager) Cancel(id string) (*Job, error) {
	jm.mu.Lock()
	var target *Job
	for _, j := range jm.jobs {
		if j.ID == id {
			target = j
			break
		}
	}
	if target == nil {
		jm.mu.Unlock()
		return nil, fmt.Errorf("任务不存在")
	}
	if target.Status != "running" {
		cp := *target
		jm.mu.Unlock()
		return &cp, nil
	}
	cancel := jm.cancels[id]
	delete(jm.cancels, id)
	target.Status = "canceled"
	target.Error = "已手动取消"
	target.FinishedAt = time.Now().Format(time.RFC3339)
	target.Logs += "[系统] 用户已手动取消该任务\n"
	jm.saveLocked()
	cp := *target
	jm.mu.Unlock()
	jm.persistJobAsync(&cp)

	if cancel != nil {
		cancel()
	}
	return &cp, nil
}

func (jm *JobManager) finish(j *Job, status, errMsg string) {
	jm.mu.Lock()
	delete(jm.cancels, j.ID)
	if j.Status != "canceled" {
		j.Status = status
		j.Error = errMsg
		j.FinishedAt = time.Now().Format(time.RFC3339)
	}
	jm.saveLocked()
	cp := *j
	jm.mu.Unlock()
	if strings.HasPrefix(cp.Hardware, "session:") && cp.Account != "" {
		sid := strings.TrimPrefix(cp.Hardware, "session:")
		if cp.Status == "failed" && cp.Error != "" {
			sessionLogs.Append(cp.Account+"/"+sid, "comfyui", "[ERROR] "+cp.Error)
		} else if cp.Status == "succeeded" || cp.Status == "done" {
			sessionLogs.Append(cp.Account+"/"+sid, "comfyui", "任务完成: "+cp.Summary)
		}
	}
	jm.persistJobAsync(&cp)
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
	jm.registerCancel(j.ID, cancel)
	defer func() {
		cancel()
		jm.clearCancel(j.ID)
	}()

	session := "studio"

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
		if _, out, err := jm.colab.StartSession(ctx, req.Account, session, req.Hardware); err != nil {
			jm.appendLog(j, out)
			jm.finish(j, "failed", "分配 Colab 运行时失败: "+err.Error())
			return
		} else if out != "" {
			jm.appendLog(j, out)
		}
	} else {
		jm.appendLog(j, fmt.Sprintf("=== 复用 %s 已有运行时 (%s) ===", req.Account, session))
	}

	if req.AutoStop {
		defer func() {
			jm.appendLog(j, "=== 自动停止并释放运行时 ===")
			if out, err := jm.colab.StopSession(context.Background(), req.Account, session); err != nil {
				jm.appendLog(j, "停止会话警告: "+err.Error())
			} else if out != "" {
				jm.appendLog(j, out)
			}
			jm.tunnels.RemoveTunnel(req.Account, session)
		}()
	}

	key := req.Account + "/" + session
	if !jm.tunnels.IsConnected(key) {
		jm.appendLog(j, "=== 部署 Go Agent (colab-agent) ===")
		if _, err := jm.BootstrapAgent(ctx, req.Account, session, ""); err != nil {
			jm.finish(j, "failed", err.Error())
			return
		}
	}

	tokInfo, err := jm.drive.AccessTokenAndComfyZip(ctx)
	if err != nil {
		jm.finish(j, "failed", "获取 Drive Token/Zip 信息失败: "+err.Error())
		return
	}
	ckptID, ckptSz, err := jm.drive.FindModelFile(ctx, "checkpoints", req.Checkpoint)
	if err != nil {
		jm.finish(j, "failed", err.Error())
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

	jm.appendLog(j, "=== 通过 Go Agent 下发无头文生图任务 ===")
	if err := jm.tunnels.SendCommand(key, j.ID, map[string]any{
		"action":            "generate_comfyui",
		"access_token":      tokInfo.AccessToken,
		"comfy_zip_id":      tokInfo.EnvComfyUIID,
		"comfy_zip_size":    tokInfo.EnvComfyUISize,
		"comfy_wheels_id":   tokInfo.EnvWheelsID,
		"comfy_wheels_size": tokInfo.EnvWheelsSize,
		"checkpoint":        req.Checkpoint,
		"ckpt_file_id":      ckptID,
		"ckpt_size":         ckptSz,
		"prompt":            req.Prompt,
		"neg_prompt":        req.NegPrompt,
		"width":             req.Width,
		"height":            req.Height,
		"steps":             req.Steps,
		"cfg":               req.CFG,
		"seed":              req.Seed,
	}); err != nil {
		jm.finish(j, "failed", err.Error())
		return
	}

	select {
	case ev := <-doneCh:
		if !ev.OK {
			errMsg := ev.Error
			if errMsg == "" {
				errMsg = "ComfyUI 生成执行失败"
			}
			jm.finish(j, "failed", errMsg)
			return
		}
		jm.colab.RefreshAccount(context.Background(), req.Account)
		jm.drive.InvalidateOutputs()
		jm.finish(j, "succeeded", "")
	case <-ctx.Done():
		_ = jm.tunnels.SendKill(key, j.ID)
		jm.finish(j, "failed", "文生图任务超时")
	}
}

func (jm *JobManager) SetUserAccounts(ua *UserAccountHandler) {
	jm.mu.Lock()
	jm.userAccounts = ua
	jm.mu.Unlock()
}

func (jm *JobManager) StartUserDownloadModel(uid int64, req DownloadModelRequest) (*Job, error) {
	if !UserOwnsAccount(uid, req.Account) {
		return nil, fmt.Errorf("无权使用该账号")
	}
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
		UserID:    uid,
		Type:      "download",
		Account:   req.Account,
		Hardware:  "CPU",
		Status:    "running",
		Summary:   fmt.Sprintf("远程拉取到我的模型库 %s/%s (%s CPU)", req.Category, req.Filename, req.Account),
		CreatedAt: time.Now().Format(time.RFC3339),
	}
	jm.mu.Lock()
	jm.jobs = append([]*Job{j}, jm.jobs...)
	jm.saveLocked()
	jm.mu.Unlock()

	go jm.executeDownload(j, req)
	return j, nil
}

func (jm *JobManager) StartCopyMasterModel(uid int64, masterFileID, category, filename string, sizeBytes int64) (*Job, error) {
	if jm.userAccounts == nil {
		return nil, fmt.Errorf("个人网盘服务未初始化")
	}
	if !validDriveIDRe.MatchString(masterFileID) {
		return nil, fmt.Errorf("非法内置模型 ID")
	}
	if !isValidModelCat(category) || strings.TrimSpace(filename) == "" || strings.ContainsAny(filename, `/\`) || strings.Contains(filename, "..") {
		return nil, fmt.Errorf("模型分类或文件名非法")
	}

	j := &Job{
		ID:        fmt.Sprintf("imp-%d", time.Now().UnixMilli()),
		UserID:    uid,
		Type:      "download",
		Account:   "master-drive",
		Hardware:  "CLOUD",
		Status:    "running",
		Summary:   fmt.Sprintf("从内置 Drive 导入 %s/%s", category, filename),
		CreatedAt: time.Now().Format(time.RFC3339),
	}
	jm.mu.Lock()
	jm.jobs = append([]*Job{j}, jm.jobs...)
	jm.saveLocked()
	jm.mu.Unlock()

	go jm.executeCopyMasterModel(j, uid, masterFileID, category, filename, sizeBytes)
	return j, nil
}

func (jm *JobManager) executeCopyMasterModel(j *Job, uid int64, masterFileID, category, filename string, sizeBytes int64) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Minute)
	jm.registerCancel(j.ID, cancel)
	defer func() {
		cancel()
		jm.clearCancel(j.ID)
	}()

	jm.appendLog(j, fmt.Sprintf("=== 从内置 Drive 导入 models/%s/%s 到个人模型库 ===", category, filename))
	tokInfo, err := jm.drive.AccessTokenAndComfyZip(ctx)
	if err != nil {
		jm.finish(j, "failed", "获取内置 Drive 凭据失败: "+err.Error())
		return
	}
	t0 := time.Now()
	if err := jm.userAccounts.CopyModelFromMasterDrive(ctx, uid, tokInfo.AccessToken, masterFileID, category, filename, sizeBytes, func(s string) {
		jm.appendLog(j, s)
	}); err != nil {
		jm.finish(j, "failed", err.Error())
		return
	}
	jm.appendLog(j, fmt.Sprintf("=== 导入完成（耗时 %.1fs）===", time.Since(t0).Seconds()))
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

	sid := strings.TrimSpace(req.SID)
	summary := fmt.Sprintf("离线拉取 %s/%s (%s CPU · Go Agent)", req.Category, req.Filename, req.Account)
	hw := "CPU"
	if sid != "" {
		summary = fmt.Sprintf("离线拉取 %s/%s (%s/%s · Go Agent)", req.Category, req.Filename, req.Account, sid)
		hw = "session:" + sid
	}
	j := &Job{
		ID:        fmt.Sprintf("dl-%d", time.Now().UnixMilli()),
		Type:      "download",
		Account:   req.Account,
		Hardware:  hw,
		Status:    "running",
		Summary:   summary,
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
	jm.registerCancel(j.ID, cancel)
	defer func() {
		cancel()
		jm.clearCancel(j.ID)
	}()

	session := strings.TrimSpace(req.SID)
	reuseExisting := session != ""
	if !reuseExisting {
		session = "dl-worker"
		jm.appendLog(j, fmt.Sprintf("=== 启动 %s 免费 CPU 容器执行离线下载 ===", req.Account))
		if _, out, err := jm.colab.StartSession(ctx, req.Account, session, "CPU"); err != nil {
			jm.appendLog(j, out)
			jm.finish(j, "failed", "创建下载 CPU 容器失败: "+err.Error())
			return
		} else if out != "" {
			jm.appendLog(j, out)
		}
		defer func() {
			jm.appendLog(j, "=== 下载结束，自动释放 CPU 容器 ===")
			_, _ = jm.colab.StopSession(context.Background(), req.Account, session)
			jm.tunnels.RemoveTunnel(req.Account, session)
		}()

		jm.appendLog(j, "=== 部署 Go Agent (colab-agent) ===")
		if _, err := jm.BootstrapAgent(ctx, req.Account, session, ""); err != nil {
			jm.finish(j, "failed", err.Error())
			return
		}
	} else {
		jm.appendLog(j, fmt.Sprintf("=== 复用在线会话 %s/%s 执行离线下载 ===", req.Account, session))
	}

	key := req.Account + "/" + session
	if reuseExisting && !jm.tunnels.IsConnected(key) {
		jm.finish(j, "failed", "指定会话 Agent 未在线: "+key)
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

	jm.appendLog(j, "=== 通过 Go Agent 执行直链拉取并直传主网盘 ===")
	if err := jm.tunnels.SendCommand(key, j.ID, map[string]any{
		"action":       "download_to_drive",
		"url":          strings.TrimSpace(req.URL),
		"bearer_token": strings.TrimSpace(req.Token),
		"category":     req.Category,
		"filename":     req.Filename,
	}); err != nil {
		jm.finish(j, "failed", err.Error())
		return
	}

	select {
	case ev := <-doneCh:
		if !ev.OK {
			errMsg := ev.Error
			if errMsg == "" {
				errMsg = "离线拉取失败，请检查链接或 Token"
			}
			jm.finish(j, "failed", errMsg)
			return
		}
		if j.UserID == 0 {
			jm.drive.InvalidateModels()
		}
		jm.finish(j, "succeeded", "")
	case <-ctx.Done():
		_ = jm.tunnels.SendKill(key, j.ID)
		jm.finish(j, "failed", "离线拉取超时")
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

	execCtx, execCancel := context.WithTimeout(ctx, 45*time.Second)
	defer execCancel()
	if out, err := jm.colab.ExecCode(execCtx, acc, sid, py); err != nil {
		msg := strings.TrimSpace(out)
		if msg == "" {
			msg = err.Error()
		}
		return nil, fmt.Errorf("部署 Go Agent 失败: %s", msg)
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

	jm.mu.Lock()
	for _, existing := range jm.jobs {
		if existing.Type == "comfy_start" && existing.Account == acc && existing.Hardware == "session:"+sid && existing.Status == "running" {
			cp := *existing
			jm.mu.Unlock()
			sessionLogs.Append(acc+"/"+sid, "comfyui", "ComfyUI 安装/启动任务已在运行中，跳过重复下发")
			return &cp, nil
		}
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
	jm.jobs = append([]*Job{j}, jm.jobs...)
	jm.saveLocked()
	jm.mu.Unlock()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		jm.registerCancel(j.ID, cancel)
		defer func() {
			cancel()
			jm.clearCancel(j.ID)
		}()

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
	execCtx, execCancel := context.WithTimeout(ctx, 30*time.Second)
	defer execCancel()
	out, err := jm.colab.ExecCode(execCtx, acc, sid, py)
	jm.colab.SetComfyRunning(acc, sid, false)
	if err != nil {
		msg := strings.TrimSpace(out)
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("关闭 ComfyUI 失败: %s", msg)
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

func (jm *JobManager) Delete(id string) error {
	jm.mu.Lock()
	idx := -1
	for i, j := range jm.jobs {
		if j.ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		jm.mu.Unlock()
		return fmt.Errorf("任务不存在")
	}
	if jm.jobs[idx].Status == "running" || jm.jobs[idx].Status == "queued" {
		jm.mu.Unlock()
		return fmt.Errorf("进行中的任务无法删除，请先取消")
	}
	jm.jobs = append(jm.jobs[:idx], jm.jobs[idx+1:]...)
	jm.saveLocked()
	db := jm.db
	jm.mu.Unlock()
	if db != nil {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
			defer cancel()
			_ = db.DeleteTaskSnapshot(ctx, id)
		}()
	}
	return nil
}

func (jm *JobManager) ClearFinished(userID int64, jobType string) int {
	jm.mu.Lock()
	kept := make([]*Job, 0, len(jm.jobs))
	removed := 0
	for _, j := range jm.jobs {
		finished := j.Status == "succeeded" || j.Status == "failed" || j.Status == "canceled"
		ownerMatch := j.UserID == userID
		typeMatch := jobType == "" || j.Type == jobType
		if finished && ownerMatch && typeMatch {
			removed++
			continue
		}
		kept = append(kept, j)
	}
	jm.jobs = kept
	jm.saveLocked()
	db := jm.db
	jm.mu.Unlock()
	if db != nil && userID > 0 {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
			defer cancel()
			_ = db.DeleteFinishedTasks(ctx, userID, jobType)
		}()
	}
	return removed
}

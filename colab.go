package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type ColabSession struct {
	Name            string          `json:"name"`
	Endpoint        string          `json:"endpoint"`
	Hardware        string          `json:"hardware"`
	Shape           string          `json:"shape"`
	Variant         string          `json:"variant"`
	Orphan          bool            `json:"orphan"`
	AgentOnline     bool            `json:"agent_online"`
	ComfyRunning    bool            `json:"comfy_running"`
	TunnelEnabled   bool            `json:"tunnel_enabled"`
	TunnelConnected bool            `json:"tunnel_connected"`
	AutoSyncOutputs  bool            `json:"auto_sync_outputs"`
	KeepaliveEnabled bool            `json:"keepalive_enabled"`
	KeepaliveCount   int             `json:"keepalive_count"`
	KeepaliveLastAt  string          `json:"keepalive_last_at,omitempty"`
	KeepaliveError   string          `json:"keepalive_error,omitempty"`
	ProxyPath        string          `json:"proxy_path,omitempty"`
	Telemetry       *AgentTelemetry `json:"telemetry,omitempty"`
}

type AccountStatus struct {
	Name              string         `json:"name"`
	Email             string         `json:"email"`
	HasToken          bool           `json:"has_token"`
	Balance           string         `json:"balance"`
	UsageRate         string         `json:"usage_rate"`
	ActiveAssignments int            `json:"active_assignments"`
	Sessions          []ColabSession `json:"sessions"`
	Error             string         `json:"error,omitempty"`
	UpdatedAt         string         `json:"updated_at"`
}

type pendingOAuth struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	doneCh chan error
	outBuf *bytes.Buffer
	mu     sync.Mutex
}

type ColabManager struct {
	baseDir    string
	mu         sync.RWMutex
	cache      map[string]AccountStatus
	comfyState map[string]bool // "acc/sid" -> running

	oauthMu sync.Mutex
	pending map[string]*pendingOAuth
}

var (
	validAccNameRe = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,32}$`)
	sessionLineRe  = regexp.MustCompile(`^\[([^\]]+)\]\s+(\S+)\s+\|\s+Hardware:\s+([^|]+)\|\s+Shape:\s+([^|]+)\|\s+Variant:\s+(\S+)`)
	oauthURLRe     = regexp.MustCompile(`https://accounts\.google\.com/o/oauth2/[^\s]+`)
	respStatusRe   = regexp.MustCompile(`Response:\s+(\d{3}\s+[^\r\n]+)`)
	outcomeRe      = regexp.MustCompile(`"outcome"\s*:\s*(\d+)`)
	redactTokenRe  = regexp.MustCompile(`(?i)(Bearer\s+[^\s'"]+|"token"\s*:\s*"[^"]*"|'X-Goog-Colab-Token':\s*'[^']*')`)
)

func formatColabStartError(gpu, out string, err error) string {
	hw := strings.TrimSpace(gpu)
	if hw == "" {
		hw = "CPU"
	}
	lower := strings.ToLower(out)
	status := ""
	if ms := respStatusRe.FindAllStringSubmatch(out, -1); len(ms) > 0 {
		status = strings.TrimSpace(ms[len(ms)-1][1])
	}
	outcome := ""
	if ms := outcomeRe.FindAllStringSubmatch(out, -1); len(ms) > 0 {
		outcome = ms[len(ms)-1][1]
	}

	switch {
	case strings.Contains(status, "503") || strings.Contains(lower, "503 service unavailable"):
		detail := "HTTP 503 Service Unavailable"
		if outcome != "" {
			detail += ", outcome=" + outcome
		}
		return fmt.Sprintf("Colab 服务端暂时无法分配 %s（%s）：免费算力池可能暂无可用机器、临时限流或处于回收冷却中，请稍后重试或先改用 CPU / 其他账号。", hw, detail)
	case strings.Contains(status, "502") || strings.Contains(status, "504"):
		return fmt.Sprintf("Colab 服务端网关异常（HTTP %s），请稍后重试。", status)
	case strings.Contains(status, "412") || strings.Contains(lower, "precondition failed") || strings.Contains(lower, "too many active sessions"):
		return fmt.Sprintf("Colab 拒绝分配 %s（HTTP 412）：当前活跃会话过多，或已达临时使用/容量上限，请先删除旧会话或稍后重试。", hw)
	case strings.Contains(status, "429"):
		return fmt.Sprintf("Colab 分配 %s 请求过于频繁（HTTP 429），请稍后重试。", hw)
	case strings.Contains(status, "401") || strings.Contains(status, "403"):
		return fmt.Sprintf("Colab 认证或权限失败（HTTP %s），请重新完成 OAuth 登录。", status)
	case errors.Is(err, context.DeadlineExceeded) || strings.Contains(lower, "timed out") || strings.Contains(lower, "readtimeout"):
		return fmt.Sprintf("申请 %s 超时，请稍后刷新会话列表确认是否已创建成功。", hw)
	}

	// Keep concise non-debug lines, redacting any sensitive tokens
	var lines []string
	for _, line := range strings.Split(out, "\n") {
		t := strings.TrimSpace(line)
		if t == "" || strings.Contains(t, " - DEBUG - ") || strings.Contains(t, "keyring.backend") {
			continue
		}
		t = redactTokenRe.ReplaceAllString(t, "[REDACTED]")
		lines = append(lines, t)
	}
	if len(lines) > 0 {
		msg := strings.Join(lines, "\n")
		if len(msg) > 500 {
			msg = msg[:500] + "..."
		}
		return msg
	}
	if status != "" {
		return fmt.Sprintf("创建 %s 会话失败（HTTP %s）", hw, status)
	}
	if err != nil {
		return fmt.Sprintf("创建 %s 会话失败: %v", hw, err)
	}
	return fmt.Sprintf("创建 %s 会话失败", hw)
}

func NewColabManager(baseDir string) *ColabManager {
	return &ColabManager{
		baseDir:    baseDir,
		cache:      make(map[string]AccountStatus),
		comfyState: make(map[string]bool),
		pending:    make(map[string]*pendingOAuth),
	}
}

func (c *ColabManager) SetComfyRunning(acc, sid string, running bool) {
	c.mu.Lock()
	if running {
		c.comfyState[acc+"/"+sid] = true
	} else {
		delete(c.comfyState, acc+"/"+sid)
	}
	c.mu.Unlock()
}

func (c *ColabManager) IsComfyRunning(acc, sid string) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.comfyState[acc+"/"+sid]
}

func (c *ColabManager) getAccountEmail(ctx context.Context, acc string) string {
	profilePath := filepath.Join(c.baseDir, "accounts", acc, "profile.json")
	if b, err := os.ReadFile(profilePath); err == nil {
		var p struct {
			Email string `json:"email"`
		}
		if json.Unmarshal(b, &p) == nil && p.Email != "" {
			return p.Email
		}
	}
	eCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	cmd := exec.CommandContext(eCtx, filepath.Join(c.baseDir, ".venv", "bin", "python"), filepath.Join(c.baseDir, "account_info.py"), acc)
	cmd.Dir = c.baseDir
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	var res struct {
		Email string `json:"email"`
	}
	if json.Unmarshal(out, &res) == nil {
		return res.Email
	}
	return ""
}

func (c *ColabManager) ValidateAccountName(name string) error {
	if !validAccNameRe.MatchString(name) {
		return errors.New("账号别名仅允许字母、数字、下划线和短横线（1-32位）")
	}
	return nil
}

func (c *ColabManager) ListAccountNames() ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(c.baseDir, "accounts"))
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") && !strings.HasPrefix(e.Name(), "_") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	return names, nil
}

func (c *ColabManager) hasKeyringToken(acc string) bool {
	p := filepath.Join(c.baseDir, "accounts", acc, ".local", "share", "python_keyring", "keyring_pass.cfg")
	st, err := os.Stat(p)
	return err == nil && st.Size() > 20
}

func (c *ColabManager) RunColab(ctx context.Context, acc string, args ...string) (string, error) {
	if err := c.ValidateAccountName(acc); err != nil {
		return "", err
	}
	cmdArgs := append([]string{acc}, args...)
	cmd := exec.CommandContext(ctx, filepath.Join(c.baseDir, "colab_acc.sh"), cmdArgs...)
	cmd.Dir = c.baseDir
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func parseSessions(out string) []ColabSession {
	var list []ColabSession
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		m := sessionLineRe.FindStringSubmatch(line)
		if m != nil {
			list = append(list, ColabSession{
				Name:     strings.TrimSpace(m[1]),
				Endpoint: strings.TrimSpace(m[2]),
				Hardware: strings.TrimSpace(m[3]),
				Shape:    strings.TrimSpace(m[4]),
				Variant:  strings.TrimSpace(m[5]),
				Orphan:   strings.TrimSpace(m[1]) == "?",
			})
		}
	}
	return list
}

func (c *ColabManager) RefreshAccount(ctx context.Context, acc string) AccountStatus {
	st := AccountStatus{
		Name:      acc,
		HasToken:  c.hasKeyringToken(acc),
		UpdatedAt: time.Now().Format(time.RFC3339),
		Sessions:  []ColabSession{},
	}
	if !st.HasToken {
		st.Error = "尚未完成 OAuth 登录"
		c.mu.Lock()
		c.cache[acc] = st
		c.mu.Unlock()
		return st
	}

	st.Email = c.getAccountEmail(ctx, acc)

	uCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	uOut, uErr := c.RunColab(uCtx, acc, "usage")
	if uErr != nil {
		st.Error = strings.TrimSpace(uOut)
	} else {
		for _, line := range strings.Split(uOut, "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "Current balance:") {
				st.Balance = strings.TrimSpace(strings.TrimPrefix(line, "Current balance:"))
			} else if strings.HasPrefix(line, "Usage rate:") {
				st.UsageRate = strings.TrimSpace(strings.TrimPrefix(line, "Usage rate:"))
			} else if strings.HasPrefix(line, "Active assignments:") {
				fmt.Sscanf(strings.TrimSpace(strings.TrimPrefix(line, "Active assignments:")), "%d", &st.ActiveAssignments)
			}
		}
	}

	sCtx, sCancel := context.WithTimeout(ctx, 20*time.Second)
	defer sCancel()
	if sOut, err := c.RunColab(sCtx, acc, "sessions"); err == nil {
		st.Sessions = parseSessions(sOut)
	}

	c.mu.Lock()
	c.cache[acc] = st
	c.mu.Unlock()
	return st
}

func (c *ColabManager) ListAccounts(ctx context.Context, forceRefresh bool) ([]AccountStatus, error) {
	names, err := c.ListAccountNames()
	if err != nil {
		return nil, err
	}
	res := make([]AccountStatus, len(names))
	var wg sync.WaitGroup
	for i, name := range names {
		c.mu.RLock()
		cached, ok := c.cache[name]
		c.mu.RUnlock()
		if ok && !forceRefresh {
			res[i] = cached
			continue
		}
		wg.Add(1)
		go func(idx int, acc string) {
			defer wg.Done()
			res[idx] = c.RefreshAccount(ctx, acc)
		}(i, name)
	}
	wg.Wait()
	return res, nil
}

func (c *ColabManager) NextSessionID(acc string) string {
	c.mu.RLock()
	st, ok := c.cache[acc]
	c.mu.RUnlock()
	used := make(map[string]bool)
	if ok {
		for _, s := range st.Sessions {
			used[s.Name] = true
		}
	}
	for i := 0; i < 100; i++ {
		id := strconv.Itoa(i)
		if !used[id] {
			return id
		}
	}
	return fmt.Sprintf("s%d", time.Now().Unix()%10000)
}

func (c *ColabManager) StartSession(ctx context.Context, acc, sessionName, gpu string) (string, string, error) {
	if err := c.ValidateAccountName(acc); err != nil {
		return "", "", err
	}
	sessionName = strings.TrimSpace(sessionName)
	if sessionName == "" {
		sessionName = c.NextSessionID(acc)
	}
	if !validSIDRe.MatchString(sessionName) {
		return "", "", errors.New("会话 ID 仅允许 1-16 位字母、数字、下划线或短横线")
	}
	args := []string{acc, "--logtostderr", "new", "-s", sessionName}
	gpu = strings.ToUpper(strings.TrimSpace(gpu))
	if gpu == "" {
		gpu = "CPU"
	}
	if gpu != "CPU" {
		args = append(args, "--gpu", gpu)
	}

	sCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()

	cmd := exec.CommandContext(sCtx, filepath.Join(c.baseDir, "colab_acc.sh"), args...)
	cmd.Dir = c.baseDir
	pr, pw := io.Pipe()
	cmd.Stdout = pw
	cmd.Stderr = pw

	if err := cmd.Start(); err != nil {
		_ = pw.Close()
		_ = pr.Close()
		return sessionName, "", err
	}

	var buf bytes.Buffer
	var abortedRetry bool
	doneRead := make(chan struct{})
	go func() {
		defer close(doneRead)
		sc := bufio.NewScanner(pr)
		sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for sc.Scan() {
			line := sc.Text()
			buf.WriteString(line)
			buf.WriteByte('\n')
			if strings.Contains(line, "Assignment request failed; retrying in") {
				abortedRetry = true
				cancel()
				break
			}
		}
		_, _ = io.Copy(io.Discard, pr)
	}()

	waitErr := cmd.Wait()
	_ = pw.Close()
	<-doneRead
	_ = pr.Close()

	out := buf.String()
	if abortedRetry || waitErr != nil {
		msg := formatColabStartError(gpu, out, sCtx.Err())
		if msg == "" && waitErr != nil {
			msg = waitErr.Error()
		}
		if waitErr == nil {
			waitErr = errors.New(msg)
		}
		return sessionName, msg, waitErr
	}
	c.RefreshAccount(ctx, acc)
	return sessionName, out, nil
}

func (c *ColabManager) StopSession(ctx context.Context, acc, target string) (string, error) {
	target = strings.TrimSpace(target)
	if target == "" {
		return "", errors.New("会话标识不能为空")
	}
	out, err := c.RunColab(ctx, acc, "stop", "-s", target)
	c.SetComfyRunning(acc, target, false)
	c.RefreshAccount(ctx, acc)
	return out, err
}

func (c *ColabManager) StopAllSessions(ctx context.Context, acc string) (string, error) {
	var logs []string
	out, _ := c.RunColab(ctx, acc, "stop", "--all")
	logs = append(logs, strings.TrimSpace(out))

	// Also stop any remaining orphan [?] sessions by endpoint
	if sOut, err := c.RunColab(ctx, acc, "sessions"); err == nil {
		for _, s := range parseSessions(sOut) {
			target := s.Name
			if s.Orphan || target == "?" {
				target = s.Endpoint
			}
			o, _ := c.RunColab(ctx, acc, "stop", "-s", target)
			logs = append(logs, strings.TrimSpace(o))
		}
	}
	c.mu.Lock()
	for k := range c.comfyState {
		if strings.HasPrefix(k, acc+"/") {
			delete(c.comfyState, k)
		}
	}
	c.mu.Unlock()
	c.RefreshAccount(ctx, acc)
	return strings.Join(logs, "\n"), nil
}

// StartAccountOAuth starts interactive OAuth login for a new/existing account and returns the Google URL.
func (c *ColabManager) StartAccountOAuth(acc string) (string, error) {
	if err := c.ValidateAccountName(acc); err != nil {
		return "", err
	}
	c.oauthMu.Lock()
	if old, ok := c.pending[acc]; ok {
		_ = old.cmd.Process.Kill()
		delete(c.pending, acc)
	}
	c.oauthMu.Unlock()

	// Clear any stale token first
	_, _ = c.RunColab(context.Background(), acc, "logout")

	cmd := exec.Command(filepath.Join(c.baseDir, "colab_acc.sh"), acc, "usage")
	cmd.Dir = c.baseDir
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return "", err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	cmd.Stderr = cmd.Stdout

	if err := cmd.Start(); err != nil {
		return "", err
	}

	p := &pendingOAuth{
		cmd:    cmd,
		stdin:  stdin,
		doneCh: make(chan error, 1),
		outBuf: &bytes.Buffer{},
	}

	urlCh := make(chan string, 1)
	go func() {
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			line := scanner.Text()
			p.mu.Lock()
			p.outBuf.WriteString(line + "\n")
			p.mu.Unlock()
			if m := oauthURLRe.FindString(line); m != "" {
				select {
				case urlCh <- m:
				default:
				}
			}
		}
		p.doneCh <- cmd.Wait()
	}()

	select {
	case u := <-urlCh:
		c.oauthMu.Lock()
		c.pending[acc] = p
		c.oauthMu.Unlock()
		// Auto-expire after 5 min
		go func() {
			time.Sleep(5 * time.Minute)
			c.oauthMu.Lock()
			if cur, ok := c.pending[acc]; ok && cur == p {
				_ = p.cmd.Process.Kill()
				delete(c.pending, acc)
			}
			c.oauthMu.Unlock()
		}()
		return u, nil
	case err := <-p.doneCh:
		p.mu.Lock()
		out := p.outBuf.String()
		p.mu.Unlock()
		return "", fmt.Errorf("未获取到授权链接 (%v): %s", err, out)
	case <-time.After(20 * time.Second):
		_ = cmd.Process.Kill()
		return "", errors.New("等待 OAuth 链接超时")
	}
}

func (c *ColabManager) CompleteAccountOAuth(ctx context.Context, acc, code string) (AccountStatus, error) {
	c.oauthMu.Lock()
	p, ok := c.pending[acc]
	if ok {
		delete(c.pending, acc)
	}
	c.oauthMu.Unlock()
	if !ok {
		return AccountStatus{}, errors.New("没有进行中的授权流程，请先点击获取授权链接")
	}

	_, err := io.WriteString(p.stdin, strings.TrimSpace(code)+"\n")
	if err != nil {
		return AccountStatus{}, err
	}
	_ = p.stdin.Close()

	select {
	case err := <-p.doneCh:
		p.mu.Lock()
		out := p.outBuf.String()
		p.mu.Unlock()
		if err != nil {
			return AccountStatus{}, fmt.Errorf("授权失败: %s", strings.TrimSpace(out))
		}
		_ = os.Remove(filepath.Join(c.baseDir, "accounts", acc, "profile.json"))
		return c.RefreshAccount(ctx, acc), nil
	case <-time.After(25 * time.Second):
		_ = p.cmd.Process.Kill()
		return AccountStatus{}, errors.New("授权校验超时")
	}
}

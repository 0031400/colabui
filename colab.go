package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type ColabSession struct {
	Name             string          `json:"name"`
	Endpoint         string          `json:"endpoint"`
	Hardware         string          `json:"hardware"`
	Shape            string          `json:"shape"`
	Variant          string          `json:"variant"`
	Orphan           bool            `json:"orphan"`
	AgentOnline      bool            `json:"agent_online"`
	ComfyRunning     bool            `json:"comfy_running"`
	TunnelEnabled    bool            `json:"tunnel_enabled"`
	TunnelConnected  bool            `json:"tunnel_connected"`
	AutoSyncOutputs  bool            `json:"auto_sync_outputs"`
	KeepaliveEnabled bool            `json:"keepalive_enabled"`
	KeepaliveCount   int             `json:"keepalive_count"`
	KeepaliveLastAt  string          `json:"keepalive_last_at,omitempty"`
	KeepaliveError   string          `json:"keepalive_error,omitempty"`
	ProxyPath        string          `json:"proxy_path,omitempty"`
	Telemetry        *AgentTelemetry `json:"telemetry,omitempty"`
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

type ColabManager struct {
	baseDir    string
	httpClient *http.Client
	db         *DBStore
	mu         sync.RWMutex
	cache      map[string]AccountStatus
	comfyState map[string]bool // "acc/sid" -> running

	oauthMu  sync.Mutex
	pending  map[string]*pendingOAuth
	sessMu   sync.Mutex
	tokMuMap sync.Mutex
	tokLocks map[string]*sync.Mutex
}

var (
	validAccNameRe = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,32}$`)
	outcomeRe      = regexp.MustCompile(`"outcome"\s*:\s*(\d+)`)
	redactTokenRe  = regexp.MustCompile(`(?i)(Bearer\s+[^\s'"]+|"token"\s*:\s*"[^"]*"|'X-Goog-Colab-Token':\s*'[^']*')`)
)

func NewColabManager(baseDir string) *ColabManager {
	return &ColabManager{
		baseDir: baseDir,
		httpClient: &http.Client{
			Timeout: 45 * time.Second,
		},
		cache:      make(map[string]AccountStatus),
		comfyState: make(map[string]bool),
		pending:    make(map[string]*pendingOAuth),
		tokLocks:   make(map[string]*sync.Mutex),
	}
}

func (c *ColabManager) accountTokenLock(acc string) *sync.Mutex {
	c.tokMuMap.Lock()
	defer c.tokMuMap.Unlock()
	lk, ok := c.tokLocks[acc]
	if !ok {
		lk = &sync.Mutex{}
		c.tokLocks[acc] = lk
	}
	return lk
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
	if uid, alias, ok := parseUserScopedAccount(acc); ok {
		if _, email, _, err := c.lookupDBAccountID(ctx, uid, alias); err == nil && email != "" {
			return email
		}
		if tok, err := c.loadAccountToken(acc); err == nil && tok.Email != "" {
			return tok.Email
		}
		return ""
	}
	profilePath := filepath.Join(c.baseDir, "accounts", acc, "profile.json")
	if b, err := os.ReadFile(profilePath); err == nil {
		var p struct {
			Email string `json:"email"`
		}
		if json.Unmarshal(b, &p) == nil && p.Email != "" {
			return p.Email
		}
	}
	if tok, err := c.loadAccountToken(acc); err == nil && tok.Email != "" {
		c.saveAccountProfile(acc, tok.Email, tok.Sub)
		return tok.Email
	}
	if accessTok, err := c.getAccessToken(ctx, acc); err == nil {
		email, sub := c.fetchUserInfo(ctx, accessTok)
		if email != "" {
			c.saveAccountProfile(acc, email, sub)
			return email
		}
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

func (c *ColabManager) RefreshAccount(ctx context.Context, acc string) AccountStatus {
	st := AccountStatus{
		Name:      acc,
		HasToken:  c.hasAccountToken(acc),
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

	var (
		wg          sync.WaitGroup
		ccu         *ColabCCUInfo
		ccuErr      error
		assignments []ColabListedAssignment
		assignErr   error
		email       string
	)

	wg.Add(3)
	go func() {
		defer wg.Done()
		email = c.getAccountEmail(ctx, acc)
	}()
	go func() {
		defer wg.Done()
		uCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		ccu, ccuErr = c.GetCCUInfo(uCtx, acc)
	}()
	go func() {
		defer wg.Done()
		sCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		assignments, assignErr = c.ListAssignments(sCtx, acc)
	}()
	wg.Wait()

	st.Email = email
	if ccuErr != nil {
		st.Error = ccuErr.Error()
	} else if ccu != nil {
		st.Balance = fmt.Sprintf("%.2f compute units", ccu.CurrentBalance)
		st.UsageRate = fmt.Sprintf("%.2f/hr", ccu.ConsumptionRateHourly)
		st.ActiveAssignments = ccu.AssignmentsCount
	}

	if assignErr == nil {
		st.Sessions = c.reconcileSessions(acc, assignments)
	} else if st.Error == "" {
		st.Error = assignErr.Error()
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
	if _, _, isUser := parseUserScopedAccount(acc); isUser || sessionName == "" {
		sessionName = c.NextSessionID(acc)
	}
	if !validSIDRe.MatchString(sessionName) {
		return "", "", errors.New("会话 ID 仅允许 1-16 位字母、数字、下划线或短横线")
	}
	gpu = strings.ToUpper(strings.TrimSpace(gpu))
	if gpu == "" {
		gpu = "CPU"
	}

	sCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()

	rec, err := c.AssignRuntime(sCtx, acc, sessionName, gpu)
	if err != nil {
		msg := formatNativeAssignError(gpu, err)
		return sessionName, msg, errors.New(msg)
	}
	c.RefreshAccount(ctx, acc)
	out := fmt.Sprintf("已分配会话 [%s] endpoint=%s hardware=%s", rec.Name, rec.Endpoint, rec.Hardware)
	return sessionName, out, nil
}

func (c *ColabManager) StopSession(ctx context.Context, acc, target string) (string, error) {
	if err := c.ValidateAccountName(acc); err != nil {
		return "", err
	}
	target = strings.TrimSpace(target)
	if target == "" {
		return "", errors.New("会话标识不能为空")
	}

	local := c.loadLocalSessions(acc)
	endpoint := target
	removedKey := ""
	if rec, ok := local[target]; ok && rec.Endpoint != "" {
		endpoint = rec.Endpoint
		removedKey = target
	} else {
		for k, rec := range local {
			if rec != nil && rec.Endpoint == target {
				removedKey = k
				break
			}
		}
	}

	sCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	err := c.UnassignRuntime(sCtx, acc, endpoint)
	if removedKey != "" {
		delete(local, removedKey)
		c.saveLocalSessions(acc, local)
	}
	c.SetComfyRunning(acc, target, false)
	c.RefreshAccount(ctx, acc)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("已停止会话 %s (%s)", target, endpoint), nil
}

func (c *ColabManager) StopAllSessions(ctx context.Context, acc string) (string, error) {
	if err := c.ValidateAccountName(acc); err != nil {
		return "", err
	}
	var logs []string
	live, err := c.ListAssignments(ctx, acc)
	if err != nil {
		return "", err
	}
	for _, a := range live {
		sCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		uErr := c.UnassignRuntime(sCtx, acc, a.Endpoint)
		cancel()
		if uErr != nil {
			logs = append(logs, fmt.Sprintf("%s: %v", a.Endpoint, uErr))
		} else {
			logs = append(logs, fmt.Sprintf("%s: stopped", a.Endpoint))
		}
	}
	c.saveLocalSessions(acc, map[string]*LocalSessionRecord{})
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

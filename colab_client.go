package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

const (
	colabDomain      = "https://colab.research.google.com"
	colabTunEndpoint = "/tun/m"
	colabClientAgent = "colab-cli"
	colabXSSIPrefix  = ")]}'\n"
)

type ColabHTTPError struct {
	Method     string
	URL        string
	StatusCode int
	Status     string
	Body       string
}

func (e *ColabHTTPError) Error() string {
	return fmt.Sprintf("HTTP %d %s: %s", e.StatusCode, e.Status, strings.TrimSpace(e.Body))
}

type ColabCCUInfo struct {
	CurrentBalance        float64  `json:"currentBalance"`
	ConsumptionRateHourly float64  `json:"consumptionRateHourly"`
	AssignmentsCount      int      `json:"assignmentsCount"`
	EligibleGpus          []string `json:"eligibleGpus"`
	IneligibleGpus        []string `json:"ineligibleGpus"`
}

type ColabRuntimeProxyInfo struct {
	Token                 string `json:"token"`
	TokenExpiresInSeconds int    `json:"tokenExpiresInSeconds"`
	URL                   string `json:"url"`
}

type ColabListedAssignment struct {
	Accelerator      string                `json:"accelerator"`
	Endpoint         string                `json:"endpoint"`
	Variant          json.RawMessage       `json:"variant"`
	MachineShape     json.RawMessage       `json:"machineShape"`
	RuntimeProxyInfo ColabRuntimeProxyInfo `json:"runtimeProxyInfo"`
}

type ColabListedAssignments struct {
	Assignments []ColabListedAssignment `json:"assignments"`
}

type LocalSessionRecord struct {
	Name           string    `json:"name"`
	Endpoint       string    `json:"endpoint"`
	URL            string    `json:"url"`
	ProxyToken     string    `json:"proxy_token"`
	TokenExpiresAt time.Time `json:"token_expires_at"`
	KernelID       string    `json:"kernel_id,omitempty"`
	Hardware       string    `json:"hardware,omitempty"`
	Shape          string    `json:"shape,omitempty"`
	Variant        string    `json:"variant,omitempty"`
	UpdatedAt      time.Time `json:"updated_at"`
}

func newUUIDv4() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func uuidToColabNBH(u string) string {
	s := strings.ReplaceAll(u, "-", "_")
	if len(s) < 44 {
		s += strings.Repeat(".", 44-len(s))
	}
	return s
}

func parseFlexVariant(raw json.RawMessage) string {
	var i int
	if json.Unmarshal(raw, &i) == nil {
		switch i {
		case 1:
			return "GPU"
		case 2:
			return "TPU"
		default:
			return "DEFAULT"
		}
	}
	var s string
	if json.Unmarshal(raw, &s) == nil && s != "" {
		return strings.ToUpper(strings.TrimSpace(s))
	}
	return "DEFAULT"
}

func parseFlexShape(raw json.RawMessage) string {
	var i int
	if json.Unmarshal(raw, &i) == nil {
		if i == 1 {
			return "High-RAM"
		}
		return "Standard"
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		u := strings.ToUpper(strings.TrimSpace(s))
		if u == "HIGH_RAM" || u == "SHAPE_HIGHMEM" || u == "HM" {
			return "High-RAM"
		}
	}
	return "Standard"
}

func mapAssignmentHardware(acc string, variant string) string {
	acc = strings.TrimSpace(strings.ToUpper(acc))
	if acc == "" || acc == "NONE" {
		if variant == "TPU" {
			return "TPU"
		}
		return "CPU"
	}
	return acc
}

func (c *ColabManager) sessionsFilePath(acc string) string {
	return filepath.Join(c.baseDir, "accounts", acc, "colab_sessions.json")
}

func (c *ColabManager) loadLocalSessions(acc string) map[string]*LocalSessionRecord {
	c.sessMu.Lock()
	defer c.sessMu.Unlock()

	if uid, alias, ok := parseUserScopedAccount(acc); ok {
		return c.loadDBSessions(uid, alias)
	}

	res := make(map[string]*LocalSessionRecord)
	p := c.sessionsFilePath(acc)
	if b, err := os.ReadFile(p); err == nil {
		_ = json.Unmarshal(b, &res)
		if len(res) > 0 {
			return res
		}
	}

	// Best-effort read of legacy colab-cli sessions.json
	legacyPath := filepath.Join(c.baseDir, "accounts", acc, "sessions.json")
	if b, err := os.ReadFile(legacyPath); err == nil {
		var raw map[string]struct {
			Name     string `json:"name"`
			Endpoint string `json:"endpoint"`
			URL      string `json:"url"`
			Token    string `json:"token"`
			KernelID string `json:"kernel_id"`
		}
		if json.Unmarshal(b, &raw) == nil && len(raw) > 0 {
			for k, v := range raw {
				name := v.Name
				if name == "" {
					name = k
				}
				if v.Endpoint != "" {
					res[name] = &LocalSessionRecord{
						Name:       name,
						Endpoint:   v.Endpoint,
						URL:        v.URL,
						ProxyToken: v.Token,
						KernelID:   v.KernelID,
						UpdatedAt:  time.Now().UTC(),
					}
				}
			}
		}
	}
	return res
}

func (c *ColabManager) saveLocalSessions(acc string, data map[string]*LocalSessionRecord) {
	c.sessMu.Lock()
	defer c.sessMu.Unlock()

	if uid, alias, ok := parseUserScopedAccount(acc); ok {
		c.saveDBSessions(uid, alias, data)
		return
	}

	dir := filepath.Join(c.baseDir, "accounts", acc)
	_ = os.MkdirAll(dir, 0o700)
	b, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return
	}
	tmp := c.sessionsFilePath(acc) + ".tmp"
	if os.WriteFile(tmp, b, 0o600) == nil {
		_ = os.Rename(tmp, c.sessionsFilePath(acc))
	}
}

func (c *ColabManager) colabRequest(ctx context.Context, acc, method, rawURL string, extraHeaders map[string]string, body []byte) ([]byte, error) {
	token, err := c.getAccessToken(ctx, acc)
	if err != nil {
		return nil, err
	}

	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	if strings.EqualFold(u.Hostname(), "colab.research.google.com") {
		q := u.Query()
		if q.Get("authuser") == "" {
			q.Set("authuser", "0")
			u.RawQuery = q.Encode()
		}
	}

	var bodyReader io.Reader
	if strings.EqualFold(method, http.MethodPost) && len(body) == 0 {
		body = []byte("{}")
	}
	if len(body) > 0 {
		bodyReader = bytes.NewReader(body)
	}

	req, err := http.NewRequestWithContext(ctx, method, u.String(), bodyReader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Colab-Client-Agent", colabClientAgent)
	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &ColabHTTPError{
			Method:     method,
			URL:        u.String(),
			StatusCode: resp.StatusCode,
			Status:     resp.Status,
			Body:       string(respBytes),
		}
	}

	out := bytes.TrimPrefix(respBytes, []byte(colabXSSIPrefix))
	return out, nil
}

func (c *ColabManager) GetCCUInfo(ctx context.Context, acc string) (*ColabCCUInfo, error) {
	b, err := c.colabRequest(ctx, acc, http.MethodGet, colabDomain+colabTunEndpoint+"/ccu-info", nil, nil)
	if err != nil {
		return nil, err
	}
	var info ColabCCUInfo
	if err := json.Unmarshal(b, &info); err != nil {
		return nil, fmt.Errorf("解析 ccu-info 失败: %w", err)
	}
	return &info, nil
}

func (c *ColabManager) ListAssignments(ctx context.Context, acc string) ([]ColabListedAssignment, error) {
	b, err := c.colabRequest(ctx, acc, http.MethodGet, colabDomain+colabTunEndpoint+"/assignments", nil, nil)
	if err != nil {
		return nil, err
	}
	var resp ColabListedAssignments
	if err := json.Unmarshal(b, &resp); err != nil {
		return nil, fmt.Errorf("解析 assignments 失败: %w", err)
	}
	return resp.Assignments, nil
}

func (c *ColabManager) reconcileSessions(acc string, live []ColabListedAssignment) []ColabSession {
	local := c.loadLocalSessions(acc)
	byEndpoint := make(map[string]*LocalSessionRecord)
	for _, rec := range local {
		if rec != nil && rec.Endpoint != "" {
			byEndpoint[rec.Endpoint] = rec
		}
	}

	liveEndpoints := make(map[string]bool, len(live))
	sessions := make([]ColabSession, 0, len(live))
	changed := false

	for _, a := range live {
		liveEndpoints[a.Endpoint] = true
		variant := parseFlexVariant(a.Variant)
		hw := mapAssignmentHardware(a.Accelerator, variant)
		shape := parseFlexShape(a.MachineShape)
		expAt := time.Now().UTC().Add(time.Duration(a.RuntimeProxyInfo.TokenExpiresInSeconds) * time.Second)

		name := "?"
		orphan := true
		if rec, ok := byEndpoint[a.Endpoint]; ok {
			name = rec.Name
			orphan = false
			rec.URL = a.RuntimeProxyInfo.URL
			rec.ProxyToken = a.RuntimeProxyInfo.Token
			rec.TokenExpiresAt = expAt
			rec.Hardware = hw
			rec.Shape = shape
			rec.Variant = variant
			rec.UpdatedAt = time.Now().UTC()
			changed = true
		}

		sessions = append(sessions, ColabSession{
			Name:     name,
			Endpoint: a.Endpoint,
			Hardware: hw,
			Shape:    shape,
			Variant:  variant,
			Orphan:   orphan,
		})
	}

	// Prune dead local sessions that no longer exist on Colab
	for k, rec := range local {
		if rec == nil || !liveEndpoints[rec.Endpoint] {
			delete(local, k)
			changed = true
		}
	}
	if changed {
		c.saveLocalSessions(acc, local)
	}
	return sessions
}

func formatNativeAssignError(gpu string, err error) string {
	hw := strings.TrimSpace(gpu)
	if hw == "" {
		hw = "CPU"
	}
	var httpErr *ColabHTTPError
	if errors.As(err, &httpErr) {
		outcome := ""
		if ms := outcomeRe.FindAllStringSubmatch(httpErr.Body, -1); len(ms) > 0 {
			outcome = ms[len(ms)-1][1]
		}
		switch httpErr.StatusCode {
		case http.StatusServiceUnavailable:
			detail := "HTTP 503 Service Unavailable"
			if outcome != "" {
				detail += ", outcome=" + outcome
			}
			return fmt.Sprintf("Colab 服务端暂时无法分配 %s（%s）：免费算力池可能暂无可用机器、临时限流或处于回收冷却中，请稍后重试或先改用 CPU / 其他账号。", hw, detail)
		case http.StatusBadGateway, http.StatusGatewayTimeout:
			return fmt.Sprintf("Colab 服务端网关异常（HTTP %d），请稍后重试。", httpErr.StatusCode)
		case http.StatusPreconditionFailed:
			return fmt.Sprintf("Colab 拒绝分配 %s（HTTP 412）：当前活跃会话过多，或已达临时使用/容量上限，请先删除旧会话或稍后重试。", hw)
		case http.StatusTooManyRequests:
			return fmt.Sprintf("Colab 分配 %s 请求过于频繁（HTTP 429），请稍后重试。", hw)
		case http.StatusUnauthorized, http.StatusForbidden:
			return fmt.Sprintf("Colab 认证或权限失败（HTTP %d），请重新完成 OAuth 登录。", httpErr.StatusCode)
		default:
			body := redactTokenRe.ReplaceAllString(strings.TrimSpace(httpErr.Body), "[REDACTED]")
			if len(body) > 300 {
				body = body[:300] + "..."
			}
			return fmt.Sprintf("创建 %s 会话失败（HTTP %d）: %s", hw, httpErr.StatusCode, body)
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Sprintf("申请 %s 超时，请稍后刷新会话列表确认是否已创建成功。", hw)
	}
	return fmt.Sprintf("创建 %s 会话失败: %v", hw, err)
}

func (c *ColabManager) AssignRuntime(ctx context.Context, acc, sessionName, gpu string) (*LocalSessionRecord, error) {
	gpu = strings.ToUpper(strings.TrimSpace(gpu))
	if gpu == "" {
		gpu = "CPU"
	}

	nbh := uuidToColabNBH(newUUIDv4())
	q := url.Values{}
	q.Set("nbh", nbh)
	if gpu != "CPU" {
		if strings.HasPrefix(gpu, "V5E") || strings.HasPrefix(gpu, "V6E") || gpu == "TPU" {
			q.Set("variant", "TPU")
			if gpu != "TPU" {
				q.Set("accelerator", gpu)
			}
		} else {
			q.Set("variant", "GPU")
			q.Set("accelerator", gpu)
		}
	}
	assignURL := colabDomain + colabTunEndpoint + "/assign?" + q.Encode()

	// Step 1: GET /tun/m/assign to obtain XSRF token (or existing assignment)
	getBody, err := c.colabRequest(ctx, acc, http.MethodGet, assignURL, nil, nil)
	if err != nil {
		return nil, err
	}

	var getResp struct {
		Token            string                 `json:"token"`
		Endpoint         string                 `json:"endpoint"`
		Accelerator      string                 `json:"accelerator"`
		Variant          json.RawMessage        `json:"variant"`
		RuntimeProxyInfo *ColabRuntimeProxyInfo `json:"runtimeProxyInfo"`
	}
	if err := json.Unmarshal(getBody, &getResp); err != nil {
		return nil, fmt.Errorf("解析 assign GET 响应失败: %w", err)
	}

	var (
		endpoint  string
		proxyInfo ColabRuntimeProxyInfo
		hw        = gpu
		variant   = "DEFAULT"
	)

	if getResp.Endpoint != "" && getResp.RuntimeProxyInfo != nil {
		endpoint = getResp.Endpoint
		proxyInfo = *getResp.RuntimeProxyInfo
		variant = parseFlexVariant(getResp.Variant)
		if getResp.Accelerator != "" {
			hw = mapAssignmentHardware(getResp.Accelerator, variant)
		}
	} else {
		if getResp.Token == "" {
			return nil, fmt.Errorf("Colab 未返回分配令牌: %s", string(getBody))
		}
		// Step 2: POST /tun/m/assign with X-Goog-Colab-Token (fail-fast on 503/412)
		postBody, err := c.colabRequest(ctx, acc, http.MethodPost, assignURL, map[string]string{
			"X-Goog-Colab-Token": getResp.Token,
		}, []byte("{}"))
		if err != nil {
			return nil, err
		}
		var postResp struct {
			Endpoint         string                `json:"endpoint"`
			Accelerator      string                `json:"accelerator"`
			Variant          json.RawMessage       `json:"variant"`
			RuntimeProxyInfo ColabRuntimeProxyInfo `json:"runtimeProxyInfo"`
		}
		if err := json.Unmarshal(postBody, &postResp); err != nil || postResp.Endpoint == "" {
			return nil, fmt.Errorf("解析 assign POST 响应失败: %s", string(postBody))
		}
		endpoint = postResp.Endpoint
		proxyInfo = postResp.RuntimeProxyInfo
		variant = parseFlexVariant(postResp.Variant)
		hw = mapAssignmentHardware(postResp.Accelerator, variant)
	}

	rec := &LocalSessionRecord{
		Name:           sessionName,
		Endpoint:       endpoint,
		URL:            proxyInfo.URL,
		ProxyToken:     proxyInfo.Token,
		TokenExpiresAt: time.Now().UTC().Add(time.Duration(proxyInfo.TokenExpiresInSeconds) * time.Second),
		Hardware:       hw,
		Shape:          "Standard",
		Variant:        variant,
		UpdatedAt:      time.Now().UTC(),
	}

	local := c.loadLocalSessions(acc)
	local[sessionName] = rec
	c.saveLocalSessions(acc, local)
	return rec, nil
}

func (c *ColabManager) UnassignRuntime(ctx context.Context, acc, endpoint string) error {
	endpoint = strings.TrimSpace(endpoint)
	if endpoint == "" {
		return errors.New("endpoint 不能为空")
	}
	u := colabDomain + colabTunEndpoint + "/unassign/" + url.PathEscape(endpoint)
	getBody, err := c.colabRequest(ctx, acc, http.MethodGet, u, nil, nil)
	if err != nil {
		return err
	}
	var getResp struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(getBody, &getResp); err != nil || getResp.Token == "" {
		return fmt.Errorf("未获取到 unassign XSRF token: %s", string(getBody))
	}
	_, err = c.colabRequest(ctx, acc, http.MethodPost, u, map[string]string{
		"X-Goog-Colab-Token": getResp.Token,
	}, []byte("{}"))
	return err
}

func (c *ColabManager) resolveSessionRecord(ctx context.Context, acc, sid string, forceRefresh bool) (*LocalSessionRecord, error) {
	local := c.loadLocalSessions(acc)
	rec, ok := local[sid]
	needRefresh := forceRefresh || !ok || rec.URL == "" || rec.ProxyToken == "" || time.Now().UTC().Add(60*time.Second).After(rec.TokenExpiresAt)

	if needRefresh {
		live, err := c.ListAssignments(ctx, acc)
		if err != nil {
			return nil, err
		}
		c.reconcileSessions(acc, live)
		local = c.loadLocalSessions(acc)
		rec, ok = local[sid]
		if !ok {
			// Also allow targeting by raw endpoint directly
			for _, a := range live {
				if a.Endpoint == sid {
					return &LocalSessionRecord{
						Name:           sid,
						Endpoint:       a.Endpoint,
						URL:            a.RuntimeProxyInfo.URL,
						ProxyToken:     a.RuntimeProxyInfo.Token,
						TokenExpiresAt: time.Now().UTC().Add(time.Duration(a.RuntimeProxyInfo.TokenExpiresInSeconds) * time.Second),
					}, nil
				}
			}
			return nil, fmt.Errorf("session '%s' not found", sid)
		}
	}
	return rec, nil
}

func (c *ColabManager) ensureKernel(ctx context.Context, acc string, rec *LocalSessionRecord) (string, error) {
	baseURL := strings.TrimRight(rec.URL, "/")
	doKernelReq := func(method, path string, body []byte) (int, []byte, error) {
		var r io.Reader
		if len(body) > 0 {
			r = bytes.NewReader(body)
		}
		req, err := http.NewRequestWithContext(ctx, method, baseURL+path, r)
		if err != nil {
			return 0, nil, err
		}
		req.Header.Set("X-Colab-Runtime-Proxy-Token", rec.ProxyToken)
		req.Header.Set("X-Colab-Client-Agent", colabClientAgent)
		req.Header.Set("Accept", "application/json")
		if len(body) > 0 {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := c.httpClient.Do(req)
		if err != nil {
			return 0, nil, err
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return resp.StatusCode, b, nil
	}

	// Reuse saved kernel if still alive
	if rec.KernelID != "" {
		st, _, err := doKernelReq(http.MethodGet, "/api/kernels/"+url.PathEscape(rec.KernelID), nil)
		if err == nil && st == http.StatusOK {
			return rec.KernelID, nil
		}
		if err == nil && (st == http.StatusUnauthorized || st == http.StatusForbidden) {
			return "", &ColabHTTPError{StatusCode: st, Status: "Unauthorized", Body: "proxy token rejected"}
		}
	}

	// List existing kernels
	st, b, err := doKernelReq(http.MethodGet, "/api/kernels", nil)
	if err != nil {
		return "", err
	}
	if st == http.StatusUnauthorized || st == http.StatusForbidden {
		return "", &ColabHTTPError{StatusCode: st, Status: "Unauthorized", Body: string(b)}
	}
	if st == http.StatusOK {
		var kernels []struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(b, &kernels) == nil && len(kernels) > 0 && kernels[0].ID != "" {
			rec.KernelID = kernels[0].ID
			local := c.loadLocalSessions(acc)
			if existing, ok := local[rec.Name]; ok {
				existing.KernelID = rec.KernelID
				c.saveLocalSessions(acc, local)
			}
			return rec.KernelID, nil
		}
	}

	// Start a new kernel
	st, b, err = doKernelReq(http.MethodPost, "/api/kernels", []byte("{}"))
	if err != nil {
		return "", err
	}
	if st < 200 || st >= 300 {
		return "", &ColabHTTPError{StatusCode: st, Status: fmt.Sprintf("HTTP %d", st), Body: string(b)}
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(b, &created); err != nil || created.ID == "" {
		return "", fmt.Errorf("启动 Jupyter Kernel 失败: %s", string(b))
	}
	rec.KernelID = created.ID
	local := c.loadLocalSessions(acc)
	if existing, ok := local[rec.Name]; ok {
		existing.KernelID = rec.KernelID
		c.saveLocalSessions(acc, local)
	}
	return rec.KernelID, nil
}

// ExecCode executes Python code directly on a Colab runtime via Jupyter Kernel WebSocket (pure Go, no colab-cli).
func (c *ColabManager) ExecCode(ctx context.Context, acc, sid, code string) (string, error) {
	if err := c.ValidateAccountName(acc); err != nil {
		return "", err
	}
	out, err := c.execCodeOnce(ctx, acc, sid, code, false)
	if err != nil {
		var httpErr *ColabHTTPError
		if errors.As(err, &httpErr) && (httpErr.StatusCode == http.StatusUnauthorized || httpErr.StatusCode == http.StatusForbidden) {
			// Refresh runtime proxy token once and retry
			return c.execCodeOnce(ctx, acc, sid, code, true)
		}
	}
	return out, err
}

func (c *ColabManager) execCodeOnce(ctx context.Context, acc, sid, code string, forceRefresh bool) (string, error) {
	rec, err := c.resolveSessionRecord(ctx, acc, sid, forceRefresh)
	if err != nil {
		return "", err
	}
	kernelID, err := c.ensureKernel(ctx, acc, rec)
	if err != nil {
		return "", err
	}

	u, err := url.Parse(rec.URL)
	if err != nil {
		return "", err
	}
	wsScheme := "wss"
	if u.Scheme == "http" {
		wsScheme = "ws"
	}
	wsSessionID := newUUIDv4()
	wsURL := fmt.Sprintf("%s://%s/api/kernels/%s/channels?session_id=%s&colab-runtime-proxy-token=%s",
		wsScheme, u.Host, url.PathEscape(kernelID), url.QueryEscape(wsSessionID), url.QueryEscape(rec.ProxyToken))

	hdr := http.Header{}
	hdr.Set("X-Colab-Runtime-Proxy-Token", rec.ProxyToken)
	hdr.Set("X-Colab-Client-Agent", colabClientAgent)

	dialer := websocket.Dialer{
		HandshakeTimeout: 20 * time.Second,
	}
	ws, resp, err := dialer.DialContext(ctx, wsURL, hdr)
	if err != nil {
		if resp != nil {
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			return "", &ColabHTTPError{
				Method:     "WS",
				URL:        wsURL,
				StatusCode: resp.StatusCode,
				Status:     resp.Status,
				Body:       string(b),
			}
		}
		return "", fmt.Errorf("连接 Colab Kernel WebSocket 失败: %w", err)
	}
	defer ws.Close()

	// Unblock ReadMessage immediately when ctx is canceled
	doneCh := make(chan struct{})
	defer close(doneCh)
	go func() {
		select {
		case <-ctx.Done():
			_ = ws.Close()
		case <-doneCh:
		}
	}()

	msgID := newUUIDv4()
	execReq := map[string]any{
		"header": map[string]any{
			"msg_id":   msgID,
			"username": "colabui",
			"session":  wsSessionID,
			"msg_type": "execute_request",
			"version":  "5.3",
		},
		"parent_header": map[string]any{},
		"metadata":      map[string]any{},
		"content": map[string]any{
			"code":             code,
			"silent":           false,
			"store_history":    false,
			"user_expressions": map[string]any{},
			"allow_stdin":      false,
			"stop_on_error":    true,
		},
		"buffers": []any{},
		"channel": "shell",
	}
	if err := ws.WriteJSON(execReq); err != nil {
		return "", fmt.Errorf("发送 execute_request 失败: %w", err)
	}

	var (
		outBuf   strings.Builder
		execErr  string
		gotIdle  bool
		gotReply bool
	)

	for {
		_, raw, err := ws.ReadMessage()
		if err != nil {
			if gotIdle {
				break
			}
			if ctx.Err() != nil {
				return outBuf.String(), fmt.Errorf("执行超时: %w", ctx.Err())
			}
			return outBuf.String(), fmt.Errorf("读取 Kernel 响应失败: %w", err)
		}

		var env struct {
			Header struct {
				MsgType string `json:"msg_type"`
			} `json:"header"`
			ParentHeader struct {
				MsgID string `json:"msg_id"`
			} `json:"parent_header"`
			Content json.RawMessage `json:"content"`
		}
		if json.Unmarshal(raw, &env) != nil {
			continue
		}

		// Detect kernel death even without parent_header
		if env.Header.MsgType == "status" {
			var st struct {
				ExecutionState string `json:"execution_state"`
			}
			if json.Unmarshal(env.Content, &st) == nil {
				if st.ExecutionState == "dead" || st.ExecutionState == "restarting" {
					return outBuf.String(), fmt.Errorf("Colab Kernel 异常中止 (%s)", st.ExecutionState)
				}
				if env.ParentHeader.MsgID == msgID && st.ExecutionState == "idle" {
					gotIdle = true
					if gotReply {
						break
					}
				}
			}
		}

		if env.ParentHeader.MsgID != msgID {
			continue
		}

		switch env.Header.MsgType {
		case "stream":
			var s struct {
				Text string `json:"text"`
			}
			if json.Unmarshal(env.Content, &s) == nil {
				outBuf.WriteString(s.Text)
			}
		case "execute_result":
			var r struct {
				Data map[string]any `json:"data"`
			}
			if json.Unmarshal(env.Content, &r) == nil {
				if txt, ok := r.Data["text/plain"].(string); ok && txt != "" {
					outBuf.WriteString(txt)
					if !strings.HasSuffix(txt, "\n") {
						outBuf.WriteByte('\n')
					}
				}
			}
		case "error":
			var e struct {
				Ename  string `json:"ename"`
				Evalue string `json:"evalue"`
			}
			if json.Unmarshal(env.Content, &e) == nil {
				execErr = strings.TrimSpace(e.Ename + ": " + e.Evalue)
				outBuf.WriteString(execErr + "\n")
			}
		case "execute_reply":
			gotReply = true
			var rep struct {
				Status string `json:"status"`
				Ename  string `json:"ename"`
				Evalue string `json:"evalue"`
			}
			if json.Unmarshal(env.Content, &rep) == nil && rep.Status == "error" && execErr == "" {
				execErr = strings.TrimSpace(rep.Ename + ": " + rep.Evalue)
			}
			if gotIdle {
				goto done
			}
		}
	}

done:
	out := strings.TrimSpace(outBuf.String())
	if execErr != "" {
		return out, errors.New(execErr)
	}
	return out, nil
}

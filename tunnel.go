package main

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

var wsUpgrader = websocket.Upgrader{
	ReadBufferSize:  64 * 1024,
	WriteBufferSize: 64 * 1024,
	CheckOrigin:     func(r *http.Request) bool { return true },
}

type AgentTelemetry struct {
	ComfyRunning   bool    `json:"comfy_running"`
	ComfyInstalled bool    `json:"comfy_installed"`
	GPUName        string  `json:"gpu_name"`
	VRAMUsedMB     int     `json:"vram_used_mb"`
	VRAMTotalMB    int     `json:"vram_total_mb"`
	DiskFreeGB     float64 `json:"disk_free_gb"`
	DiskTotalGB    float64 `json:"disk_total_gb"`
	SyncedOutputs  int64   `json:"synced_outputs,omitempty"`
	UpdatedAt      string  `json:"updated_at"`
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

type TunnelRecord struct {
	Key          string          `json:"key"` // e.g. "acc1/0"
	Account      string          `json:"account"`
	SID          string          `json:"sid"`
	SessionName  string          `json:"session_name"`
	Hardware     string          `json:"hardware"`
	Token        string          `json:"token,omitempty"`
	ProxyEnabled bool            `json:"proxy_enabled"`
	AutoSyncOff  bool            `json:"auto_sync_off,omitempty"`
	Connected    bool            `json:"connected"`
	LastSeen     string          `json:"last_seen,omitempty"`
	CreatedAt    string          `json:"created_at"`
	Telemetry    *AgentTelemetry `json:"telemetry,omitempty"`
}

type activeControl struct {
	sendCh chan string
	cancel context.CancelFunc
}

type TunnelManager struct {
	baseDir     string
	mu          sync.RWMutex
	records     map[string]*TunnelRecord    // key -> record (persisted)
	ctrls       map[string]*activeControl   // key -> live agent control stream
	telemetry   map[string]*AgentTelemetry  // key -> latest heartbeat telemetry
	waiters     map[string]chan net.Conn    // cid -> waiting DialContext
	cmdHandlers map[string]func(AgentEvent) // cmdID -> event callback
	cmdOwners   map[string]string           // cmdID -> key (acc/sid)
	transports  map[string]*http.Transport  // key -> shared HTTP/1.1 keep-alive pool
}

var (
	validSIDRe     = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,16}$`)
	comfyRefPathRe = regexp.MustCompile(`/comfyui/([a-zA-Z0-9_-]{1,32})/([a-zA-Z0-9_-]{1,16})/`)
)

func NewTunnelManager(baseDir string) *TunnelManager {
	tm := &TunnelManager{
		baseDir:     baseDir,
		records:     make(map[string]*TunnelRecord),
		ctrls:       make(map[string]*activeControl),
		telemetry:   make(map[string]*AgentTelemetry),
		waiters:     make(map[string]chan net.Conn),
		cmdHandlers: make(map[string]func(AgentEvent)),
		cmdOwners:   make(map[string]string),
		transports:  make(map[string]*http.Transport),
	}
	tm.load()
	return tm
}

func (tm *TunnelManager) storePath() string {
	return filepath.Join(tm.baseDir, "tunnels.json")
}

func (tm *TunnelManager) load() {
	b, err := os.ReadFile(tm.storePath())
	if err != nil {
		return
	}
	var list []*TunnelRecord
	if err := json.Unmarshal(b, &list); err != nil {
		return
	}
	for _, r := range list {
		r.Connected = false
		tm.records[r.Key] = r
	}
	log.Printf("[tunnel] loaded %d persisted agent/tunnel definitions for auto-reconnect", len(tm.records))
}

func (tm *TunnelManager) saveLocked() {
	list := make([]*TunnelRecord, 0, len(tm.records))
	for _, r := range tm.records {
		cp := *r
		cp.Telemetry = nil
		list = append(list, &cp)
	}
	if b, err := json.MarshalIndent(list, "", "  "); err == nil {
		_ = os.WriteFile(tm.storePath(), b, 0600)
	}
}

func (tm *TunnelManager) EnsureTunnel(acc, sid, sessionName, hardware string) (*TunnelRecord, error) {
	if !validAccNameRe.MatchString(acc) || !validSIDRe.MatchString(sid) {
		return nil, errors.New("账号或会话 ID 格式非法")
	}
	key := acc + "/" + sid
	tm.mu.Lock()
	defer tm.mu.Unlock()
	if rec, ok := tm.records[key]; ok {
		if sessionName != "" {
			rec.SessionName = sessionName
		}
		if hardware != "" {
			rec.Hardware = hardware
		}
		tm.saveLocked()
		cp := *rec
		return &cp, nil
	}
	rec := &TunnelRecord{
		Key:          key,
		Account:      acc,
		SID:          sid,
		SessionName:  sessionName,
		Hardware:     hardware,
		Token:        randomHex(24),
		ProxyEnabled: false,
		CreatedAt:    time.Now().Format(time.RFC3339),
	}
	tm.records[key] = rec
	tm.saveLocked()
	cp := *rec
	return &cp, nil
}

func (tm *TunnelManager) SetProxyEnabled(acc, sid string, enabled bool) {
	key := acc + "/" + sid
	tm.mu.Lock()
	if rec, ok := tm.records[key]; ok {
		rec.ProxyEnabled = enabled
		tm.saveLocked()
	}
	tm.mu.Unlock()
}

func (tm *TunnelManager) IsProxyEnabled(key string) bool {
	tm.mu.RLock()
	defer tm.mu.RUnlock()
	rec, ok := tm.records[key]
	return ok && rec.ProxyEnabled
}

func (tm *TunnelManager) RemoveTunnel(acc, sid string) {
	key := acc + "/" + sid
	tm.mu.Lock()
	if c, ok := tm.ctrls[key]; ok {
		c.cancel()
		delete(tm.ctrls, key)
	}
	delete(tm.records, key)
	delete(tm.telemetry, key)
	tm.saveLocked()
	tm.mu.Unlock()
}

func (tm *TunnelManager) RemoveAccountTunnels(acc string) {
	tm.mu.Lock()
	for k, r := range tm.records {
		if r.Account == acc {
			if c, ok := tm.ctrls[k]; ok {
				c.cancel()
				delete(tm.ctrls, k)
			}
			delete(tm.records, k)
			delete(tm.telemetry, k)
		}
	}
	tm.saveLocked()
	tm.mu.Unlock()
}

func (tm *TunnelManager) GetTelemetry(key string) *AgentTelemetry {
	tm.mu.RLock()
	defer tm.mu.RUnlock()
	if t, ok := tm.telemetry[key]; ok && t != nil {
		cp := *t
		return &cp
	}
	return nil
}

func (tm *TunnelManager) ListPublic() []TunnelRecord {
	tm.mu.RLock()
	defer tm.mu.RUnlock()
	out := make([]TunnelRecord, 0, len(tm.records))
	for _, r := range tm.records {
		cp := *r
		cp.Token = ""
		_, cp.Connected = tm.ctrls[r.Key]
		if t, ok := tm.telemetry[r.Key]; ok && t != nil {
			tcp := *t
			cp.Telemetry = &tcp
		}
		out = append(out, cp)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

func (tm *TunnelManager) VerifyAgentRequest(r *http.Request) (string, bool) {
	return tm.verifyAgentToken(r.URL.Query().Get("account"), r.URL.Query().Get("sid"), r.URL.Query().Get("token"))
}

func (tm *TunnelManager) IsAutoSyncOutputs(key string) bool {
	tm.mu.RLock()
	defer tm.mu.RUnlock()
	if rec, ok := tm.records[key]; ok {
		return !rec.AutoSyncOff
	}
	return true
}

func (tm *TunnelManager) SetAutoSyncOutputs(acc, sid string, enabled bool) bool {
	key := acc + "/" + sid
	tm.mu.Lock()
	if rec, ok := tm.records[key]; ok {
		rec.AutoSyncOff = !enabled
		tm.saveLocked()
	}
	tm.mu.Unlock()
	// Push updated setting to live agent immediately if connected
	_ = tm.SendCommand(key, "cfg-"+randomHex(6), map[string]any{
		"action":  "set_output_sync",
		"enabled": enabled,
	})
	return enabled
}

func (tm *TunnelManager) verifyAgentToken(acc, sid, token string) (string, bool) {
	key := acc + "/" + sid
	tm.mu.RLock()
	rec, ok := tm.records[key]
	tm.mu.RUnlock()
	if !ok || rec.Token == "" || token == "" {
		return "", false
	}
	if subtle.ConstantTimeCompare([]byte(rec.Token), []byte(token)) != 1 {
		return "", false
	}
	return key, true
}

// HandleAgentBinary serves the compiled Linux amd64 colab-agent binary to authenticated Colab bootstrap scripts.
func (tm *TunnelManager) HandleAgentBinary(w http.ResponseWriter, r *http.Request) {
	acc := r.URL.Query().Get("account")
	sid := r.URL.Query().Get("sid")
	tok := r.URL.Query().Get("token")
	if _, ok := tm.verifyAgentToken(acc, sid, tok); !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	binPath := filepath.Join(tm.baseDir, "colab-agent")
	if _, err := os.Stat(binPath); err != nil {
		http.Error(w, "agent binary not built", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeFile(w, r, binPath)
}

// HandleHeartbeat receives periodic telemetry from colab-agent.
func (tm *TunnelManager) HandleHeartbeat(w http.ResponseWriter, r *http.Request) {
	acc := r.URL.Query().Get("account")
	sid := r.URL.Query().Get("sid")
	tok := r.URL.Query().Get("token")
	key, ok := tm.verifyAgentToken(acc, sid, tok)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	var t AgentTelemetry
	if err := json.NewDecoder(r.Body).Decode(&t); err != nil {
		http.Error(w, "bad body", http.StatusBadRequest)
		return
	}
	t.UpdatedAt = time.Now().Format(time.RFC3339)
	tm.mu.Lock()
	tm.telemetry[key] = &t
	if rec, exists := tm.records[key]; exists {
		rec.LastSeen = t.UpdatedAt
	}
	tm.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// HandleAgentEvent receives streaming log/progress/done events for a running command.
func (tm *TunnelManager) HandleAgentEvent(w http.ResponseWriter, r *http.Request) {
	acc := r.URL.Query().Get("account")
	sid := r.URL.Query().Get("sid")
	tok := r.URL.Query().Get("token")
	if _, ok := tm.verifyAgentToken(acc, sid, tok); !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	cmdID := r.PathValue("id")
	var ev AgentEvent
	if err := json.NewDecoder(r.Body).Decode(&ev); err != nil {
		http.Error(w, "bad body", http.StatusBadRequest)
		return
	}
	tm.mu.RLock()
	fn := tm.cmdHandlers[cmdID]
	tm.mu.RUnlock()
	if fn != nil {
		fn(ev)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (tm *TunnelManager) SendControlLine(key, line string) error {
	tm.mu.RLock()
	ctrl, ok := tm.ctrls[key]
	tm.mu.RUnlock()
	if !ok {
		return errors.New("agent not connected")
	}
	select {
	case ctrl.sendCh <- line:
		return nil
	case <-time.After(3 * time.Second):
		return errors.New("agent control channel busy")
	}
}

func (tm *TunnelManager) RegisterCmdHandler(cmdID string, fn func(AgentEvent)) {
	tm.mu.Lock()
	tm.cmdHandlers[cmdID] = fn
	tm.mu.Unlock()
}

func (tm *TunnelManager) UnregisterCmdHandler(cmdID string) {
	tm.mu.Lock()
	delete(tm.cmdHandlers, cmdID)
	delete(tm.cmdOwners, cmdID)
	tm.mu.Unlock()
}

func (tm *TunnelManager) SendCommand(key, cmdID string, payload any) error {
	b, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	line := "CMD " + cmdID + " " + base64.StdEncoding.EncodeToString(b)
	tm.mu.Lock()
	ctrl, ok := tm.ctrls[key]
	if ok {
		tm.cmdOwners[cmdID] = key
	}
	tm.mu.Unlock()
	if !ok {
		return fmt.Errorf("会话 %s 的 Go Agent 未连接", key)
	}
	select {
	case ctrl.sendCh <- line:
		return nil
	case <-time.After(5 * time.Second):
		return errors.New("Agent 控制通道拥堵")
	}
}

func (tm *TunnelManager) SendKill(key, cmdID string) error {
	tm.mu.RLock()
	ctrl, ok := tm.ctrls[key]
	tm.mu.RUnlock()
	if !ok {
		return nil
	}
	select {
	case ctrl.sendCh <- "KILL " + cmdID:
	default:
	}
	return nil
}

// RunAgentRPC executes a short command on the agent and waits for the final "done" event.
func (tm *TunnelManager) RunAgentRPC(ctx context.Context, key string, payload any) (AgentEvent, error) {
	cmdID := "rpc-" + randomHex(8)
	doneCh := make(chan AgentEvent, 1)
	tm.RegisterCmdHandler(cmdID, func(ev AgentEvent) {
		if ev.Type == "done" {
			select {
			case doneCh <- ev:
			default:
			}
		}
	})
	defer tm.UnregisterCmdHandler(cmdID)

	if err := tm.SendCommand(key, cmdID, payload); err != nil {
		return AgentEvent{}, err
	}
	select {
	case ev := <-doneCh:
		if !ev.OK {
			if ev.Error != "" {
				return ev, errors.New(ev.Error)
			}
			return ev, errors.New("Agent 执行失败")
		}
		return ev, nil
	case <-ctx.Done():
		_ = tm.SendKill(key, cmdID)
		return AgentEvent{}, ctx.Err()
	}
}

// HandleControl keeps a persistent standard WebSocket control channel for colab-agent.
func (tm *TunnelManager) HandleControl(w http.ResponseWriter, r *http.Request) {
	acc := r.URL.Query().Get("account")
	sid := r.URL.Query().Get("sid")
	tok := r.URL.Query().Get("token")
	key, ok := tm.verifyAgentToken(acc, sid, tok)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	ws, err := wsUpgrader.Upgrade(w, r, nil)
	if err != nil {
		log.Printf("[agent] ws control upgrade failed for %s: %v", key, err)
		return
	}
	defer ws.Close()

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	ctrl := &activeControl{
		sendCh: make(chan string, 128),
		cancel: cancel,
	}

	tm.mu.Lock()
	if old, exists := tm.ctrls[key]; exists {
		old.cancel()
	}
	tm.ctrls[key] = ctrl
	if rec, exists := tm.records[key]; exists {
		rec.Connected = true
		rec.LastSeen = time.Now().Format(time.RFC3339)
	}
	tm.mu.Unlock()

	log.Printf("[agent] ws connected: %s", key)
	defer func() {
		tm.mu.Lock()
		stillDisconnected := false
		if cur, exists := tm.ctrls[key]; exists && cur == ctrl {
			delete(tm.ctrls, key)
			stillDisconnected = true
			if rec, exists := tm.records[key]; exists {
				rec.Connected = false
			}
		}
		tm.mu.Unlock()
		log.Printf("[agent] ws disconnected: %s", key)
		if stillDisconnected {
			go func(k string) {
				time.Sleep(15 * time.Second)
				tm.mu.RLock()
				_, reconnected := tm.ctrls[k]
				var stale []func(AgentEvent)
				if !reconnected {
					for cid, owner := range tm.cmdOwners {
						if owner == k {
							if fn := tm.cmdHandlers[cid]; fn != nil {
								stale = append(stale, fn)
							}
						}
					}
				}
				tm.mu.RUnlock()
				for _, fn := range stale {
					fn(AgentEvent{Type: "done", OK: false, Error: "Go Agent 连接断开超过 15 秒，任务已中止"})
				}
			}(key)
		}
	}()

	// Reader goroutine handles Pong frames and detects peer close immediately.
	_ = ws.SetReadDeadline(time.Now().Add(60 * time.Second))
	ws.SetPongHandler(func(string) error {
		_ = ws.SetReadDeadline(time.Now().Add(60 * time.Second))
		tm.mu.Lock()
		if rec, exists := tm.records[key]; exists {
			rec.LastSeen = time.Now().Format(time.RFC3339)
		}
		tm.mu.Unlock()
		return nil
	})
	go func() {
		defer cancel()
		for {
			if _, _, err := ws.ReadMessage(); err != nil {
				return
			}
			_ = ws.SetReadDeadline(time.Now().Add(60 * time.Second))
		}
	}()

	// Push persisted auto-sync setting right after connect
	autoSync := tm.IsAutoSyncOutputs(key)
	go func(k string, en bool) {
		_ = tm.SendCommand(k, "cfg-"+randomHex(6), map[string]any{
			"action":  "set_output_sync",
			"enabled": en,
		})
	}(key, autoSync)

	ticker := time.NewTicker(20 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case line := <-ctrl.sendCh:
			_ = ws.SetWriteDeadline(time.Now().Add(15 * time.Second))
			if err := ws.WriteMessage(websocket.TextMessage, []byte(line)); err != nil {
				return
			}
		case <-ticker.C:
			_ = ws.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := ws.WriteMessage(websocket.PingMessage, nil); err != nil {
				return
			}
		}
	}
}

// HandleData upgrades a reverse-dial standard WebSocket from colab-agent into a net.Conn bridge.
func (tm *TunnelManager) HandleData(w http.ResponseWriter, r *http.Request) {
	acc := r.URL.Query().Get("account")
	sid := r.URL.Query().Get("sid")
	tok := r.URL.Query().Get("token")
	cid := r.URL.Query().Get("cid")
	if _, ok := tm.verifyAgentToken(acc, sid, tok); !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	tm.mu.Lock()
	ch, exists := tm.waiters[cid]
	if exists {
		delete(tm.waiters, cid)
	}
	tm.mu.Unlock()
	if !exists {
		http.Error(w, "stale cid", http.StatusGone)
		return
	}

	ws, err := wsUpgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	conn := newWSNetConn(ws)

	select {
	case ch <- conn:
	default:
		_ = conn.Close()
	}
}

func (tm *TunnelManager) Dial(ctx context.Context, key string) (net.Conn, error) {
	tm.mu.RLock()
	ctrl, ok := tm.ctrls[key]
	tm.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("会话 %s 的 Agent 未连接", key)
	}

	cid := randomHex(12)
	ch := make(chan net.Conn, 1)
	tm.mu.Lock()
	tm.waiters[cid] = ch
	tm.mu.Unlock()

	defer func() {
		tm.mu.Lock()
		delete(tm.waiters, cid)
		tm.mu.Unlock()
	}()

	select {
	case ctrl.sendCh <- "DIAL " + cid:
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(5 * time.Second):
		return nil, errors.New("隧道控制通道拥堵")
	}

	select {
	case conn := <-ch:
		return conn, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(15 * time.Second):
		return nil, errors.New("等待 Colab ComfyUI 响应超时")
	}
}

func (tm *TunnelManager) IsEnabled(key string) bool {
	return tm.IsProxyEnabled(key)
}

func (tm *TunnelManager) IsConnected(key string) bool {
	tm.mu.RLock()
	defer tm.mu.RUnlock()
	_, ok := tm.ctrls[key]
	return ok
}

func (tm *TunnelManager) getTransport(key string) *http.Transport {
	tm.mu.RLock()
	tr := tm.transports[key]
	tm.mu.RUnlock()
	if tr != nil {
		return tr
	}
	tm.mu.Lock()
	defer tm.mu.Unlock()
	if tr = tm.transports[key]; tr != nil {
		return tr
	}
	tr = &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return tm.Dial(ctx, key)
		},
		MaxIdleConns:        16,
		MaxIdleConnsPerHost: 16,
		MaxConnsPerHost:     16,
		IdleConnTimeout:     90 * time.Second,
	}
	tm.transports[key] = tr
	return tr
}

func (tm *TunnelManager) ProxyTo(w http.ResponseWriter, r *http.Request, acc, sid, stripPrefix string) {
	key := acc + "/" + sid
	if !tm.IsProxyEnabled(key) || !tm.IsConnected(key) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusBadGateway)
		fmt.Fprintf(w, `<!doctype html><html><body style="background:#0b0d12;color:#e6ebf5;font-family:sans-serif;padding:40px">
<h2>ComfyUI 转发 (%s) 未开启或未连接</h2>
<p>请在「账号列表」中确认该会话已开启转发且 ComfyUI 已运行。</p>
<p><a href="/" style="color:#818cf8">返回 ColabUI 控制台</a> · <a href="" style="color:#6ee7b7">刷新重试</a></p>
</body></html>`, key)
		return
	}

	if stripPrefix != "" {
		http.SetCookie(w, &http.Cookie{
			Name:     "colabui_comfy_ctx",
			Value:    key,
			Path:     "/",
			HttpOnly: true,
			SameSite: http.SameSiteLaxMode,
		})
	}

	target, _ := url.Parse("http://127.0.0.1:8188")

	proxy := &httputil.ReverseProxy{
		Director: func(req *http.Request) {
			req.URL.Scheme = target.Scheme
			req.URL.Host = target.Host
			req.Host = target.Host
			if req.Header.Get("Origin") != "" {
				req.Header.Set("Origin", "http://127.0.0.1:8188")
			}
			if ref := req.Header.Get("Referer"); ref != "" {
				if u, err := url.Parse(ref); err == nil {
					u.Scheme = "http"
					u.Host = "127.0.0.1:8188"
					req.Header.Set("Referer", u.String())
				}
			}
			if stripPrefix != "" {
				trimmed := strings.TrimPrefix(req.URL.Path, stripPrefix)
				if trimmed == "" {
					trimmed = "/"
				}
				if !strings.HasPrefix(trimmed, "/") {
					trimmed = "/" + trimmed
				}
				req.URL.Path = trimmed
				if req.URL.RawPath != "" {
					rawTrimmed := strings.TrimPrefix(req.URL.RawPath, stripPrefix)
					if rawTrimmed == "" {
						rawTrimmed = "/"
					}
					if !strings.HasPrefix(rawTrimmed, "/") {
						rawTrimmed = "/" + rawTrimmed
					}
					req.URL.RawPath = rawTrimmed
				}
			}
		},
		Transport: tm.getTransport(key),
		ErrorHandler: func(rw http.ResponseWriter, req *http.Request, err error) {
			http.Error(rw, "ComfyUI 代理错误: "+err.Error(), http.StatusBadGateway)
		},
	}

	proxy.ServeHTTP(w, r)
}

func (tm *TunnelManager) ResolveComfyFallback(r *http.Request) (string, string, bool) {
	if ref := r.Header.Get("Referer"); ref != "" {
		if m := comfyRefPathRe.FindStringSubmatch(ref); m != nil {
			key := m[1] + "/" + m[2]
			if tm.IsProxyEnabled(key) && tm.IsConnected(key) {
				return m[1], m[2], true
			}
		}
	}
	if c, err := r.Cookie("colabui_comfy_ctx"); err == nil && c.Value != "" {
		parts := strings.Split(c.Value, "/")
		if len(parts) == 2 && tm.IsProxyEnabled(c.Value) && tm.IsConnected(c.Value) {
			return parts[0], parts[1], true
		}
	}
	return "", "", false
}

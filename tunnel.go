package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type TunnelRecord struct {
	Key         string `json:"key"` // e.g. "acc1/0"
	Account     string `json:"account"`
	SID         string `json:"sid"`
	SessionName string `json:"session_name"`
	Hardware    string `json:"hardware"`
	Token       string `json:"token,omitempty"`
	Connected   bool   `json:"connected"`
	LastSeen    string `json:"last_seen,omitempty"`
	CreatedAt   string `json:"created_at"`
}

type activeControl struct {
	dialCh chan string
	cancel context.CancelFunc
}

type TunnelManager struct {
	baseDir string
	mu      sync.RWMutex
	records map[string]*TunnelRecord  // key -> record (persisted)
	ctrls   map[string]*activeControl // key -> live control stream
	waiters map[string]chan net.Conn  // cid -> waiting DialContext
}

var (
	validSIDRe     = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,16}$`)
	comfyRefPathRe = regexp.MustCompile(`/comfyui/([a-zA-Z0-9_-]{1,32})/([a-zA-Z0-9_-]{1,16})/`)
)

func NewTunnelManager(baseDir string) *TunnelManager {
	tm := &TunnelManager{
		baseDir: baseDir,
		records: make(map[string]*TunnelRecord),
		ctrls:   make(map[string]*activeControl),
		waiters: make(map[string]chan net.Conn),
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
	log.Printf("[tunnel] loaded %d persisted tunnel definitions for auto-reconnect", len(tm.records))
}

func (tm *TunnelManager) saveLocked() {
	list := make([]*TunnelRecord, 0, len(tm.records))
	for _, r := range tm.records {
		list = append(list, r)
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
		Key:         key,
		Account:     acc,
		SID:         sid,
		SessionName: sessionName,
		Hardware:    hardware,
		Token:       randomHex(24),
		CreatedAt:   time.Now().Format(time.RFC3339),
	}
	tm.records[key] = rec
	tm.saveLocked()
	cp := *rec
	return &cp, nil
}

func (tm *TunnelManager) RemoveTunnel(acc, sid string) {
	key := acc + "/" + sid
	tm.mu.Lock()
	if c, ok := tm.ctrls[key]; ok {
		c.cancel()
		delete(tm.ctrls, key)
	}
	delete(tm.records, key)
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
		}
	}
	tm.saveLocked()
	tm.mu.Unlock()
}

func (tm *TunnelManager) ListPublic() []TunnelRecord {
	tm.mu.RLock()
	defer tm.mu.RUnlock()
	out := make([]TunnelRecord, 0, len(tm.records))
	for _, r := range tm.records {
		cp := *r
		cp.Token = "" // never expose tunnel secret to browser
		_, cp.Connected = tm.ctrls[r.Key]
		out = append(out, cp)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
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

// HandleControl is called by Colab tunnel_agent.py to keep a persistent control stream.
func (tm *TunnelManager) HandleControl(w http.ResponseWriter, r *http.Request) {
	acc := r.URL.Query().Get("account")
	sid := r.URL.Query().Get("sid")
	tok := r.URL.Query().Get("token")
	key, ok := tm.verifyAgentToken(acc, sid, tok)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	ctx, cancel := context.WithCancel(r.Context())
	ctrl := &activeControl{
		dialCh: make(chan string, 64),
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

	log.Printf("[tunnel] agent connected: %s", key)
	defer func() {
		tm.mu.Lock()
		if cur, exists := tm.ctrls[key]; exists && cur == ctrl {
			delete(tm.ctrls, key)
			if rec, exists := tm.records[key]; exists {
				rec.Connected = false
			}
		}
		tm.mu.Unlock()
		log.Printf("[tunnel] agent disconnected: %s", key)
	}()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)
	_, _ = fmt.Fprint(w, "PING\n")
	flusher.Flush()

	ticker := time.NewTicker(20 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case cid := <-ctrl.dialCh:
			if _, err := fmt.Fprintf(w, "DIAL %s\n", cid); err != nil {
				return
			}
			flusher.Flush()
		case <-ticker.C:
			tm.mu.Lock()
			if rec, exists := tm.records[key]; exists {
				rec.LastSeen = time.Now().Format(time.RFC3339)
			}
			tm.mu.Unlock()
			if _, err := fmt.Fprint(w, "PING\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

// HandleData is called by Colab tunnel_agent.py in response to a DIAL command.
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

	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "hijack unsupported", http.StatusInternalServerError)
		return
	}
	conn, buf, err := hj.Hijack()
	if err != nil {
		return
	}
	_, err = conn.Write([]byte("HTTP/1.1 101 Switching Protocols\r\nUpgrade: colabui-tunnel\r\nConnection: Upgrade\r\n\r\n"))
	if err != nil {
		_ = conn.Close()
		return
	}
	// Wrap conn if buffered reader already read ahead
	if buf.Reader.Buffered() > 0 {
		conn = &bufferedConn{Conn: conn, r: io.MultiReader(buf.Reader, conn)}
	}

	select {
	case ch <- conn:
	default:
		_ = conn.Close()
	}
}

type bufferedConn struct {
	net.Conn
	r io.Reader
}

func (b *bufferedConn) Read(p []byte) (int, error) {
	return b.r.Read(p)
}

func (tm *TunnelManager) Dial(ctx context.Context, key string) (net.Conn, error) {
	tm.mu.RLock()
	ctrl, ok := tm.ctrls[key]
	tm.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("隧道 %s 未连接（请先启动该账号的 ComfyUI 转发）", key)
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
	case ctrl.dialCh <- cid:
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

func (tm *TunnelManager) IsConnected(key string) bool {
	tm.mu.RLock()
	defer tm.mu.RUnlock()
	_, ok := tm.ctrls[key]
	return ok
}

func (tm *TunnelManager) ProxyTo(w http.ResponseWriter, r *http.Request, acc, sid, stripPrefix string) {
	key := acc + "/" + sid
	if !tm.IsConnected(key) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusBadGateway)
		fmt.Fprintf(w, `<!doctype html><html><body style="background:#0b0d12;color:#e6ebf5;font-family:sans-serif;padding:40px">
<h2>ComfyUI 隧道 (%s) 当前未连接</h2>
<p>可能正在启动中、尚未开启转发，或 Colab 容器已停止。</p>
<p><a href="/" style="color:#818cf8">返回 ColabUI 控制台</a> · <a href="" style="color:#6ee7b7">刷新重试</a></p>
</body></html>`, key)
		return
	}

	// Remember active comfy context cookie for root-level asset/WS fallback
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
	baseHref := fmt.Sprintf("/comfyui/%s/%s/", acc, sid)

	proxy := &httputil.ReverseProxy{
		Director: func(req *http.Request) {
			req.URL.Scheme = target.Scheme
			req.URL.Host = target.Host
			req.Host = target.Host
			if stripPrefix != "" {
				trimmed := strings.TrimPrefix(req.URL.Path, stripPrefix)
				if trimmed == "" {
					trimmed = "/"
				}
				if !strings.HasPrefix(trimmed, "/") {
					trimmed = "/" + trimmed
				}
				req.URL.Path = trimmed
				req.URL.RawPath = ""
			}
			// Avoid gzip on HTML so we can cleanly inject <base>
			if req.URL.Path == "/" || strings.HasSuffix(req.URL.Path, ".html") {
				req.Header.Del("Accept-Encoding")
			}
		},
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				return tm.Dial(ctx, key)
			},
			DisableCompression: false,
			MaxIdleConns:       32,
			IdleConnTimeout:    60 * time.Second,
		},
		ModifyResponse: func(resp *http.Response) error {
			ct := resp.Header.Get("Content-Type")
			if strings.Contains(ct, "text/html") && resp.StatusCode == http.StatusOK {
				body, err := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				if err != nil {
					return err
				}
				tag := []byte(fmt.Sprintf(`<base href="%s">`, baseHref))
				if idx := bytes.Index(bytes.ToLower(body), []byte("<head>")); idx >= 0 {
					pos := idx + len("<head>")
					out := make([]byte, 0, len(body)+len(tag))
					out = append(out, body[:pos]...)
					out = append(out, tag...)
					out = append(out, body[pos:]...)
					body = out
				}
				resp.Body = io.NopCloser(bytes.NewReader(body))
				resp.ContentLength = int64(len(body))
				resp.Header.Set("Content-Length", strconv.Itoa(len(body)))
				resp.Header.Del("Content-Encoding")
			}
			return nil
		},
		ErrorHandler: func(rw http.ResponseWriter, req *http.Request, err error) {
			http.Error(rw, "ComfyUI 代理错误: "+err.Error(), http.StatusBadGateway)
		},
	}

	proxy.ServeHTTP(w, r)
}

// ResolveComfyFallback checks if a root-level request (/ws, /api/object_info, /assets/...) belongs to an open ComfyUI tab.
func (tm *TunnelManager) ResolveComfyFallback(r *http.Request) (string, string, bool) {
	// 1. Prefer Referer header (supports multiple tabs for acc1/0 and acc2/0 simultaneously!)
	if ref := r.Header.Get("Referer"); ref != "" {
		if m := comfyRefPathRe.FindStringSubmatch(ref); m != nil {
			if tm.IsConnected(m[1] + "/" + m[2]) {
				return m[1], m[2], true
			}
		}
	}
	// 2. Fallback to context cookie (for WebSocket /ws or direct asset requests without Referer)
	if c, err := r.Cookie("colabui_comfy_ctx"); err == nil && c.Value != "" {
		parts := strings.Split(c.Value, "/")
		if len(parts) == 2 && tm.IsConnected(c.Value) {
			return parts[0], parts[1], true
		}
	}
	return "", "", false
}

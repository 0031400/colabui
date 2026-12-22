package main

import (
	"fmt"
	"log"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

type PTYRelay struct {
	mu      sync.Mutex
	waiters map[string]chan *websocket.Conn
}

var ptyRelay = &PTYRelay{
	waiters: make(map[string]chan *websocket.Conn),
}

func (p *PTYRelay) register(id string) chan *websocket.Conn {
	ch := make(chan *websocket.Conn, 1)
	p.mu.Lock()
	p.waiters[id] = ch
	p.mu.Unlock()
	return ch
}

func (p *PTYRelay) remove(id string) {
	p.mu.Lock()
	delete(p.waiters, id)
	p.mu.Unlock()
}

func (p *PTYRelay) deliver(id string, conn *websocket.Conn) bool {
	p.mu.Lock()
	ch, ok := p.waiters[id]
	if ok {
		delete(p.waiters, id)
	}
	p.mu.Unlock()
	if !ok {
		return false
	}
	select {
	case ch <- conn:
		return true
	default:
		return false
	}
}

func handleBrowserPTYWS(tunnels *TunnelManager, w http.ResponseWriter, r *http.Request) {
	acc := r.PathValue("name")
	sid := r.PathValue("sid")
	key := acc + "/" + sid
	if !tunnels.IsConnected(key) {
		http.Error(w, "agent offline", http.StatusBadGateway)
		return
	}

	cols := 120
	rows := 30
	if c, err := strconv.Atoi(r.URL.Query().Get("cols")); err == nil && c >= 20 && c <= 400 {
		cols = c
	}
	if rw, err := strconv.Atoi(r.URL.Query().Get("rows")); err == nil && rw >= 5 && rw <= 200 {
		rows = rw
	}

	browserWS, err := wsUpgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer browserWS.Close()

	ptyID := randomHex(8)
	waitCh := ptyRelay.register(ptyID)
	defer ptyRelay.remove(ptyID)

	if err := tunnels.SendControlLine(key, fmt.Sprintf("PTY %s %d %d", ptyID, cols, rows)); err != nil {
		_ = browserWS.WriteMessage(websocket.TextMessage, []byte("\r\n\x1b[31m[错误] 无法发送 PTY 启动指令: "+err.Error()+"\x1b[0m\r\n"))
		return
	}
	sessionLogs.Append(key, "shell", fmt.Sprintf("interactive PTY started (%dx%d)", cols, rows))

	var agentWS *websocket.Conn
	select {
	case agentWS = <-waitCh:
	case <-time.After(10 * time.Second):
		_ = browserWS.WriteMessage(websocket.TextMessage, []byte("\r\n\x1b[31m[错误] 等待 Agent 建立交互终端超时\x1b[0m\r\n"))
		return
	}
	defer agentWS.Close()

	done := make(chan struct{}, 2)
	// Browser -> Agent
	go func() {
		defer func() { done <- struct{}{} }()
		for {
			mt, msg, err := browserWS.ReadMessage()
			if err != nil {
				return
			}
			if err := agentWS.WriteMessage(mt, msg); err != nil {
				return
			}
		}
	}()
	// Agent -> Browser
	go func() {
		defer func() { done <- struct{}{} }()
		for {
			mt, msg, err := agentWS.ReadMessage()
			if err != nil {
				return
			}
			if err := browserWS.WriteMessage(mt, msg); err != nil {
				return
			}
		}
	}()

	<-done
	log.Printf("[pty] session %s (%s) closed", key, ptyID)
}

func handleAgentPTYWS(tunnels *TunnelManager, w http.ResponseWriter, r *http.Request) {
	if _, ok := tunnels.VerifyAgentRequest(r); !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	ptyID := r.PathValue("id")
	if ptyID == "" {
		http.Error(w, "missing id", http.StatusBadRequest)
		return
	}
	agentWS, err := wsUpgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	if !ptyRelay.deliver(ptyID, agentWS) {
		_ = agentWS.Close()
		return
	}
	// Ownership transferred to handleBrowserPTYWS
}

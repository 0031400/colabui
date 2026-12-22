package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

type LogTailRelay struct {
	mu      sync.Mutex
	waiters map[string]chan *websocket.Conn
}

var logTailRelay = &LogTailRelay{
	waiters: make(map[string]chan *websocket.Conn),
}

func (l *LogTailRelay) register(id string) chan *websocket.Conn {
	ch := make(chan *websocket.Conn, 1)
	l.mu.Lock()
	l.waiters[id] = ch
	l.mu.Unlock()
	return ch
}

func (l *LogTailRelay) remove(id string) {
	l.mu.Lock()
	delete(l.waiters, id)
	l.mu.Unlock()
}

func (l *LogTailRelay) deliver(id string, conn *websocket.Conn) bool {
	l.mu.Lock()
	ch, ok := l.waiters[id]
	if ok {
		delete(l.waiters, id)
	}
	l.mu.Unlock()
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

func handleBrowserLogsWS(tunnels *TunnelManager, w http.ResponseWriter, r *http.Request) {
	acc := r.PathValue("name")
	sid := r.PathValue("sid")
	key := acc + "/" + sid
	source := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("source")))
	if source == "" {
		source = "all"
	}

	ws, err := wsUpgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer ws.Close()

	var writeMu sync.Mutex
	sendJSON := func(v any) error {
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = ws.SetWriteDeadline(time.Now().Add(10 * time.Second))
		return ws.WriteMessage(websocket.TextMessage, b)
	}

	// Send initial server log snapshot
	entries := sessionLogs.List(key, source, 300)
	if err := sendJSON(map[string]any{"type": "init", "entries": entries}); err != nil {
		return
	}

	// Subscribe to real-time server log pushes
	subCh, unsub := sessionLogs.Subscribe(key)
	defer unsub()

	done := make(chan struct{})
	closeDone := sync.Once{}
	signalDone := func() { closeDone.Do(func() { close(done) }) }

	// Detect browser close
	go func() {
		defer signalDone()
		for {
			if _, _, err := ws.ReadMessage(); err != nil {
				return
			}
		}
	}()

	// Push server log entries immediately
	go func() {
		for {
			select {
			case <-done:
				return
			case ev, ok := <-subCh:
				if !ok {
					return
				}
				es := strings.ToLower(ev.Source)
				if source == "server" && (es == "comfyui" || es == "whisper") {
					continue
				}
				if source != "all" && source != "server" && es != source {
					continue
				}
				if err := sendJSON(map[string]any{"type": "entry", "entry": ev}); err != nil {
					signalDone()
					return
				}
			}
		}
	}()

	// Stream remote ComfyUI/Agent log file via Agent WS push
	if (source == "all" || source == "comfyui" || source == "agent") && tunnels.IsConnected(key) {
		tailSrc := "comfyui"
		if source == "agent" {
			tailSrc = "agent"
		}
		streamID := randomHex(8)
		waitCh := logTailRelay.register(streamID)
		defer logTailRelay.remove(streamID)

		if err := tunnels.SendControlLine(key, fmt.Sprintf("LOGTAIL %s %s", streamID, tailSrc)); err == nil {
			go func() {
				var agentWS *websocket.Conn
				select {
				case agentWS = <-waitCh:
				case <-done:
					return
				case <-time.After(8 * time.Second):
					return
				}
				defer agentWS.Close()

				go func() {
					<-done
					_ = agentWS.Close()
				}()

				for {
					mt, msg, err := agentWS.ReadMessage()
					if err != nil {
						return
					}
					if mt != websocket.TextMessage {
						continue
					}
					var payload map[string]any
					if err := json.Unmarshal(msg, &payload); err != nil {
						continue
					}
					if err := sendJSON(payload); err != nil {
						signalDone()
						return
					}
				}
			}()
		}
	}

	<-done
}

func handleAgentLogTailWS(tunnels *TunnelManager, w http.ResponseWriter, r *http.Request) {
	if _, ok := tunnels.VerifyAgentRequest(r); !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	id := r.PathValue("id")
	if id == "" {
		http.Error(w, "missing id", http.StatusBadRequest)
		return
	}
	agentWS, err := wsUpgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	if !logTailRelay.deliver(id, agentWS) {
		_ = agentWS.Close()
		return
	}
}

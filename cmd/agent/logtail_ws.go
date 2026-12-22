package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

func handleLogTail(streamID, source string) {
	wsURL := fmt.Sprintf("%s/api/agent/logtail/%s?%s", toWSURL(publicURL), url.PathEscape(streamID), authQuery())
	dialer := websocket.Dialer{HandshakeTimeout: 15 * time.Second}
	ws, _, err := dialer.Dial(wsURL, nil)
	if err != nil {
		return
	}
	defer ws.Close()

	logPath := "/tmp/comfyui.log"
	if strings.EqualFold(source, "agent") {
		logPath = "/tmp/colab-agent.log"
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			if _, _, err := ws.ReadMessage(); err != nil {
				return
			}
		}
	}()

	send := func(v any) error {
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		_ = ws.SetWriteDeadline(time.Now().Add(10 * time.Second))
		return ws.WriteMessage(websocket.TextMessage, b)
	}

	// Send initial tail snapshot
	var offset int64
	if raw, err := os.ReadFile(logPath); err == nil {
		offset = int64(len(raw))
		cleaned := cleanLogText(string(raw))
		lines := strings.Split(cleaned, "\n")
		if len(lines) > 200 {
			lines = lines[len(lines)-200:]
		}
		if err := send(map[string]any{"type": "remote_init", "source": source, "lines": lines}); err != nil {
			return
		}
	} else {
		if err := send(map[string]any{"type": "remote_init", "source": source, "lines": []string{}}); err != nil {
			return
		}
	}

	// Tail appended lines cleanly every 300ms (local disk only, pushes over WS only when changed)
	ticker := time.NewTicker(300 * time.Millisecond)
	defer ticker.Stop()
	var carry string

	for {
		select {
		case <-done:
			return
		case <-ticker.C:
			st, err := os.Stat(logPath)
			if err != nil {
				continue
			}
			if st.Size() < offset {
				offset = 0
				carry = ""
			}
			if st.Size() == offset {
				continue
			}
			fh, err := os.Open(logPath)
			if err != nil {
				continue
			}
			if _, err := fh.Seek(offset, io.SeekStart); err != nil {
				_ = fh.Close()
				continue
			}
			chunk, err := io.ReadAll(io.LimitReader(fh, 256*1024))
			_ = fh.Close()
			if err != nil || len(chunk) == 0 {
				continue
			}
			offset += int64(len(chunk))
			text := carry + strings.ReplaceAll(string(chunk), "\r\n", "\n")
			parts := strings.Split(text, "\n")
			carry = parts[len(parts)-1]
			completed := parts[:len(parts)-1]
			if len(completed) == 0 {
				continue
			}
			outLines := make([]string, 0, len(completed))
			for _, ln := range completed {
				if idx := strings.LastIndexByte(ln, '\r'); idx >= 0 {
					ln = ln[idx+1:]
				}
				ln = ansiCleanRe.ReplaceAllString(ln, "")
				outLines = append(outLines, ln)
			}
			if err := send(map[string]any{"type": "remote_append", "source": source, "lines": outLines}); err != nil {
				return
			}
		}
	}
}

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/creack/pty"
	"github.com/gorilla/websocket"
)

type ptyControlMsg struct {
	Type string `json:"type"`
	Cols uint16 `json:"cols"`
	Rows uint16 `json:"rows"`
}

func handlePTY(ptyID, colsStr, rowsStr string) {
	cols, _ := strconv.Atoi(colsStr)
	rows, _ := strconv.Atoi(rowsStr)
	if cols < 20 || cols > 400 {
		cols = 120
	}
	if rows < 5 || rows > 200 {
		rows = 30
	}

	wsURL := fmt.Sprintf("%s/api/agent/pty/%s?%s", toWSURL(publicURL), url.PathEscape(ptyID), authQuery())
	dialer := websocket.Dialer{HandshakeTimeout: 15 * time.Second}
	ws, _, err := dialer.Dial(wsURL, nil)
	if err != nil {
		log.Printf("[pty] dial %s failed: %v", ptyID, err)
		return
	}
	defer ws.Close()

	shell := "/bin/bash"
	if _, err := os.Stat(shell); err != nil {
		shell = "/bin/sh"
	}
	cmd := exec.Command(shell, "-l")
	cmd.Dir = "/content"
	cmd.Env = append(os.Environ(), "TERM=xterm-256color", "COLORTERM=truecolor")

	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: uint16(rows), Cols: uint16(cols)})
	if err != nil {
		_ = ws.WriteMessage(websocket.TextMessage, []byte("\r\nPTY start error: "+err.Error()+"\r\n"))
		return
	}
	defer func() {
		_ = ptmx.Close()
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
		}
	}()

	done := make(chan struct{}, 2)

	// PTY -> WS
	go func() {
		defer func() { done <- struct{}{} }()
		buf := make([]byte, 8192)
		for {
			n, rerr := ptmx.Read(buf)
			if n > 0 {
				if werr := ws.WriteMessage(websocket.BinaryMessage, buf[:n]); werr != nil {
					return
				}
			}
			if rerr != nil {
				if rerr != io.EOF {
					log.Printf("[pty] read error: %v", rerr)
				}
				return
			}
		}
	}()

	// WS -> PTY
	go func() {
		defer func() { done <- struct{}{} }()
		for {
			mt, data, rerr := ws.ReadMessage()
			if rerr != nil {
				return
			}
			if mt == websocket.TextMessage {
				s := strings.TrimSpace(string(data))
				if strings.HasPrefix(s, "{") {
					var ctrl ptyControlMsg
					if err := json.Unmarshal(data, &ctrl); err == nil && ctrl.Type == "resize" && ctrl.Cols > 0 && ctrl.Rows > 0 {
						_ = pty.Setsize(ptmx, &pty.Winsize{Rows: ctrl.Rows, Cols: ctrl.Cols})
						continue
					}
				}
			}
			if len(data) > 0 {
				if _, werr := ptmx.Write(data); werr != nil {
					return
				}
			}
		}
	}()

	<-done
	log.Printf("[pty] %s exited", ptyID)
}

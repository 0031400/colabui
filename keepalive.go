package main

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type KeepaliveStatus struct {
	Enabled    bool   `json:"enabled"`
	Count      int    `json:"count"`
	LastPingAt string `json:"last_ping_at,omitempty"`
	LastError  string `json:"last_error,omitempty"`
}

type keepaliveEntry struct {
	Account    string
	SID        string
	Enabled    bool
	Count      int
	LastPingAt string
	LastError  string
	NextDue    time.Time
	InFlight   bool
}

type KeepaliveManager struct {
	baseDir  string
	interval time.Duration
	mu       sync.Mutex
	entries  map[string]*keepaliveEntry
	stopCh   chan struct{}
}

func NewKeepaliveManager(baseDir string, interval time.Duration) *KeepaliveManager {
	if interval <= 0 {
		interval = 4 * time.Minute
	}
	return &KeepaliveManager{
		baseDir:  baseDir,
		interval: interval,
		entries:  make(map[string]*keepaliveEntry),
		stopCh:   make(chan struct{}),
	}
}

func (km *KeepaliveManager) Start() {
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-km.stopCh:
				return
			case now := <-ticker.C:
				var due [][2]string
				km.mu.Lock()
				for _, e := range km.entries {
					if e.Enabled && !e.InFlight && !now.Before(e.NextDue) {
						e.InFlight = true
						due = append(due, [2]string{e.Account, e.SID})
					}
				}
				km.mu.Unlock()
				for _, item := range due {
					go func(acc, sid string) {
						ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
						defer cancel()
						km.runPing(ctx, acc, sid)
					}(item[0], item[1])
				}
			}
		}
	}()
}

func (km *KeepaliveManager) Stop() {
	select {
	case <-km.stopCh:
	default:
		close(km.stopCh)
	}
}

func (km *KeepaliveManager) Ensure(acc, sid string) {
	if acc == "" || sid == "" || sid == "?" {
		return
	}
	key := acc + "/" + sid
	km.mu.Lock()
	defer km.mu.Unlock()
	if _, ok := km.entries[key]; !ok {
		km.entries[key] = &keepaliveEntry{
			Account: acc,
			SID:     sid,
			Enabled: true,
			NextDue: time.Now().Add(km.interval),
		}
		log.Printf("[keepalive] enabled for %s (interval=%s)", key, km.interval)
	}
}

func (km *KeepaliveManager) SetEnabled(acc, sid string, enabled bool) KeepaliveStatus {
	key := acc + "/" + sid
	km.mu.Lock()
	e, ok := km.entries[key]
	if !ok {
		e = &keepaliveEntry{
			Account: acc,
			SID:     sid,
		}
		km.entries[key] = e
	}
	e.Enabled = enabled
	if enabled {
		e.LastError = ""
		e.NextDue = time.Now().Add(km.interval)
	}
	st := KeepaliveStatus{
		Enabled:    e.Enabled,
		Count:      e.Count,
		LastPingAt: e.LastPingAt,
		LastError:  e.LastError,
	}
	km.mu.Unlock()
	log.Printf("[keepalive] %s enabled=%v", key, enabled)
	return st
}

func (km *KeepaliveManager) Remove(acc, sid string) {
	key := acc + "/" + sid
	km.mu.Lock()
	delete(km.entries, key)
	km.mu.Unlock()
}

func (km *KeepaliveManager) RemoveAccount(acc string) {
	prefix := acc + "/"
	km.mu.Lock()
	for k := range km.entries {
		if strings.HasPrefix(k, prefix) {
			delete(km.entries, k)
		}
	}
	km.mu.Unlock()
}

func (km *KeepaliveManager) Status(acc, sid string) KeepaliveStatus {
	key := acc + "/" + sid
	km.mu.Lock()
	defer km.mu.Unlock()
	if e, ok := km.entries[key]; ok {
		return KeepaliveStatus{
			Enabled:    e.Enabled,
			Count:      e.Count,
			LastPingAt: e.LastPingAt,
			LastError:  e.LastError,
		}
	}
	return KeepaliveStatus{Enabled: false}
}

func (km *KeepaliveManager) PingNow(ctx context.Context, acc, sid string) KeepaliveStatus {
	key := acc + "/" + sid
	km.mu.Lock()
	e, ok := km.entries[key]
	if !ok {
		e = &keepaliveEntry{Account: acc, SID: sid, Enabled: true}
		km.entries[key] = e
	}
	e.InFlight = true
	km.mu.Unlock()
	return km.runPing(ctx, acc, sid)
}

func (km *KeepaliveManager) runPing(ctx context.Context, acc, sid string) KeepaliveStatus {
	key := acc + "/" + sid
	scriptPath := filepath.Join(km.baseDir, "colab_acc.sh")
	cmd := exec.CommandContext(ctx, scriptPath, acc, "exec", "-s", sid, "--timeout", "20")
	cmd.Dir = km.baseDir
	cmd.Stdin = strings.NewReader("import time; print('keepalive', int(time.time()))\n")
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	outStr := strings.TrimSpace(out.String())

	km.mu.Lock()
	defer km.mu.Unlock()
	e, ok := km.entries[key]
	if !ok {
		return KeepaliveStatus{}
	}
	e.InFlight = false
	e.NextDue = time.Now().Add(km.interval)
	if err != nil {
		msg := outStr
		if msg == "" {
			msg = err.Error()
		}
		if len(msg) > 200 {
			msg = msg[:200]
		}
		e.LastError = msg
		if strings.Contains(strings.ToLower(msg), "not found") {
			e.Enabled = false
			log.Printf("[keepalive] %s session gone, auto-disabled: %s", key, msg)
			sessionLogs.Append(key, "keepalive", "session gone, auto-disabled: "+msg)
		} else {
			log.Printf("[keepalive] %s ping failed: %s", key, msg)
			sessionLogs.Append(key, "keepalive", "ping failed: "+msg)
		}
	} else {
		e.Count++
		e.LastPingAt = time.Now().Format(time.RFC3339)
		e.LastError = ""
		shortOut := fmt.Sprintf("%.60s", outStr)
		log.Printf("[keepalive] %s ok (#%d): %s", key, e.Count, shortOut)
		sessionLogs.Append(key, "keepalive", fmt.Sprintf("ok (#%d): %s", e.Count, shortOut))
	}
	return KeepaliveStatus{
		Enabled:    e.Enabled,
		Count:      e.Count,
		LastPingAt: e.LastPingAt,
		LastError:  e.LastError,
	}
}

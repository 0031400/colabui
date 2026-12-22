package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type SessionLogEntry struct {
	TS     string `json:"ts"`
	Source string `json:"source"` // server | job | keepalive | sync | shell | output
	Line   string `json:"line"`
}

const maxSessionLogEntries = 2000

type SessionLogStore struct {
	baseDir string
	mu      sync.RWMutex
	entries map[string][]SessionLogEntry
	subs    map[string]map[chan SessionLogEntry]struct{}
}

var sessionLogs = NewSessionLogStore("/home/lxz/service/colabui")

func NewSessionLogStore(baseDir string) *SessionLogStore {
	return &SessionLogStore{
		baseDir: baseDir,
		entries: make(map[string][]SessionLogEntry),
		subs:    make(map[string]map[chan SessionLogEntry]struct{}),
	}
}

func (s *SessionLogStore) Subscribe(key string) (chan SessionLogEntry, func()) {
	ch := make(chan SessionLogEntry, 64)
	s.mu.Lock()
	if s.subs[key] == nil {
		s.subs[key] = make(map[chan SessionLogEntry]struct{})
	}
	s.subs[key][ch] = struct{}{}
	s.mu.Unlock()
	unsub := func() {
		s.mu.Lock()
		if m := s.subs[key]; m != nil {
			delete(m, ch)
			if len(m) == 0 {
				delete(s.subs, key)
			}
		}
		s.mu.Unlock()
		close(ch)
	}
	return ch, unsub
}

func (s *SessionLogStore) filePath(key string) string {
	safe := strings.NewReplacer("/", "_", "\\", "_", "..", "_").Replace(strings.TrimSpace(key))
	return filepath.Join(s.baseDir, "logs", "sessions", safe+".log")
}

func (s *SessionLogStore) Append(key, source, line string) {
	key = strings.TrimSpace(key)
	line = strings.TrimRight(line, "\r\n")
	if key == "" || line == "" {
		return
	}
	if source == "" {
		source = "server"
	}
	ts := time.Now().Format("2006-01-02 15:04:05")
	ev := SessionLogEntry{TS: ts, Source: source, Line: line}

	s.mu.Lock()
	buf := append(s.entries[key], ev)
	if len(buf) > maxSessionLogEntries {
		buf = append([]SessionLogEntry(nil), buf[len(buf)-maxSessionLogEntries:]...)
	}
	s.entries[key] = buf
	for ch := range s.subs[key] {
		select {
		case ch <- ev:
		default:
		}
	}
	s.mu.Unlock()

	p := s.filePath(key)
	if err := os.MkdirAll(filepath.Dir(p), 0755); err == nil {
		if fh, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644); err == nil {
			_, _ = fmt.Fprintf(fh, "%s [%s] %s\n", ts, source, line)
			_ = fh.Close()
		}
	}
}

func (s *SessionLogStore) List(key, source string, limit int) []SessionLogEntry {
	if limit <= 0 || limit > 1000 {
		limit = 300
	}
	source = strings.TrimSpace(strings.ToLower(source))
	s.mu.RLock()
	buf := s.entries[key]
	var out []SessionLogEntry
	if source == "" || source == "all" {
		out = append([]SessionLogEntry(nil), buf...)
	} else if source == "server" {
		for _, e := range buf {
			es := strings.ToLower(e.Source)
			if es != "comfyui" && es != "whisper" {
				out = append(out, e)
			}
		}
	} else {
		for _, e := range buf {
			if strings.ToLower(e.Source) == source {
				out = append(out, e)
			}
		}
	}
	s.mu.RUnlock()
	if len(out) > limit {
		out = out[len(out)-limit:]
	}
	if out == nil {
		out = []SessionLogEntry{}
	}
	return out
}

func (s *SessionLogStore) Clear(key string) {
	s.mu.Lock()
	delete(s.entries, key)
	s.mu.Unlock()
	_ = os.Remove(s.filePath(key))
}

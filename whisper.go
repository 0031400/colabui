package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

var validWhisperIDRe = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

type WhisperTask struct {
	ID            string  `json:"id"`
	UserID        int64   `json:"user_id,omitempty"`
	Title         string  `json:"title"`
	SourceType    string  `json:"source_type"` // upload | url | setup
	SourceValue   string  `json:"source_value"`
	InstallDeps   bool    `json:"install_deps,omitempty"`
	Filename      string  `json:"filename,omitempty"`
	FileSize      int64   `json:"file_size,omitempty"`
	Account       string  `json:"account"`
	SID           string  `json:"sid"`
	Model         string  `json:"model"`
	ComputeType   string  `json:"compute_type"`
	Language      string  `json:"language"`
	VADFilter     bool    `json:"vad_filter"`
	InitialPrompt string  `json:"initial_prompt,omitempty"`
	Status        string  `json:"status"` // queued | running | completed | failed | canceled
	Stage         string  `json:"stage,omitempty"`
	Pct           float64 `json:"pct"`
	Error         string  `json:"error,omitempty"`
	Logs          string  `json:"logs,omitempty"`
	Duration      float64 `json:"duration,omitempty"`
	Segments      int     `json:"segments,omitempty"`
	DetectedLang  string  `json:"detected_lang,omitempty"`
	CreatedAt     string  `json:"created_at"`
	UpdatedAt     string  `json:"updated_at"`

	uploadPath string
}

type WhisperTranscriptMeta struct {
	ID           string  `json:"id"`
	UserID       int64   `json:"user_id,omitempty"`
	Title        string  `json:"title"`
	SourceType   string  `json:"source_type"`
	SourceValue  string  `json:"source_value"`
	Account      string  `json:"account"`
	SID          string  `json:"sid"`
	Model        string  `json:"model"`
	Language     string  `json:"language"`
	DetectedLang string  `json:"detected_lang,omitempty"`
	Duration     float64 `json:"duration,omitempty"`
	Segments     int     `json:"segments,omitempty"`
	TxtBytes     int64   `json:"txt_bytes"`
	SrtBytes     int64   `json:"srt_bytes"`
	CreatedAt    string  `json:"created_at"`
}

type WhisperManager struct {
	baseDir       string
	uploadDir     string
	transcriptDir string
	tasksPath     string
	biliCookiePath string
	tunnels       *TunnelManager
	auth          *AuthManager
	db            *DBStore
	userAccounts  *UserAccountHandler

	mu            sync.RWMutex
	tasks         map[string]*WhisperTask
	cancels       map[string]context.CancelFunc
	setupInFlight map[string]bool
}

func NewWhisperManager(baseDir string, tunnels *TunnelManager, auth *AuthManager) *WhisperManager {
	dataDir := filepath.Join(baseDir, "data")
	uploadDir := filepath.Join(dataDir, "whisper_uploads")
	transcriptDir := filepath.Join(dataDir, "transcripts")
	_ = os.MkdirAll(uploadDir, 0o700)
	_ = os.MkdirAll(transcriptDir, 0o700)

	wm := &WhisperManager{
		baseDir:       baseDir,
		uploadDir:      uploadDir,
		transcriptDir:  transcriptDir,
		tasksPath:      filepath.Join(dataDir, "whisper_tasks.json"),
		biliCookiePath: filepath.Join(dataDir, "bilibili_cookies.txt"),
		tunnels:        tunnels,
		auth:          auth,
		tasks:          make(map[string]*WhisperTask),
		cancels:        make(map[string]context.CancelFunc),
		setupInFlight:  make(map[string]bool),
	}
	wm.loadTasks()
	return wm
}

func (wm *WhisperManager) loadTasks() {
	b, err := os.ReadFile(wm.tasksPath)
	if err != nil {
		return
	}
	var list []*WhisperTask
	if json.Unmarshal(b, &list) != nil {
		return
	}
	now := time.Now().Format(time.RFC3339)
	for _, t := range list {
		if t.ID == "" {
			continue
		}
		if t.Status == "queued" || t.Status == "running" {
			t.Status = "failed"
			t.Error = "服务重启导致任务中断"
			t.UpdatedAt = now
		}
		wm.tasks[t.ID] = t
	}
}

func (wm *WhisperManager) SetMultiUser(db *DBStore, ua *UserAccountHandler) {
	wm.mu.Lock()
	wm.db = db
	wm.userAccounts = ua
	wm.mu.Unlock()
	if db == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	list, err := db.LoadWhisperTasksFromDB(ctx, 300)
	if err != nil || len(list) == 0 {
		return
	}
	wm.mu.Lock()
	for _, t := range list {
		if _, exists := wm.tasks[t.ID]; !exists {
			wm.tasks[t.ID] = t
		}
	}
	wm.mu.Unlock()
}

func (wm *WhisperManager) persistTaskAsync(t *WhisperTask) {
	if wm.db == nil || t == nil || t.UserID <= 0 {
		return
	}
	cp := *t
	finished := cp.Status == "completed" || cp.Status == "failed" || cp.Status == "canceled"
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		_ = wm.db.UpsertTaskSnapshot(ctx, cp.ID, cp.UserID, "whisper", cp.Status, strings.TrimSpace(cp.Title), &cp, cp.Error, finished)
	}()
}

func (wm *WhisperManager) saveTasksLocked() {
	list := make([]*WhisperTask, 0, len(wm.tasks))
	for _, t := range wm.tasks {
		if t.UserID == 0 {
			t.UserID = extractAccountOwner(t.Account)
		}
		if t.UserID == 0 {
			list = append(list, t)
		}
	}
	sort.Slice(list, func(i, j int) bool {
		return list[i].CreatedAt > list[j].CreatedAt
	})
	if len(list) > 100 {
		list = list[:100]
	}
	b, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return
	}
	_ = os.WriteFile(wm.tasksPath, b, 0o600)
}

func sanitizeWhisperFilename(name string) string {
	base := filepath.Base(strings.TrimSpace(name))
	if base == "" || base == "." || base == "/" {
		return "media.mp4"
	}
	var sb strings.Builder
	for _, r := range base {
		if r == '/' || r == '\\' || r == ':' || r == '*' || r == '?' || r == '"' || r == '<' || r == '>' || r == '|' || r < 32 {
			sb.WriteByte('_')
		} else {
			sb.WriteRune(r)
		}
	}
	res := strings.TrimSpace(sb.String())
	if res == "" {
		return "media.mp4"
	}
	return res
}

func (wm *WhisperManager) resolveUploadPath(id, filename string) string {
	return filepath.Join(wm.uploadDir, id+"_"+sanitizeWhisperFilename(filename))
}

func (wm *WhisperManager) ListTasksForUser(uid int64) []*WhisperTask {
	wm.mu.RLock()
	defer wm.mu.RUnlock()
	out := make([]*WhisperTask, 0, len(wm.tasks))
	for _, t := range wm.tasks {
		if t.SourceType == "setup" {
			continue
		}
		if uid > 0 && t.UserID != uid {
			continue
		}
		cp := *t
		out = append(out, &cp)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].CreatedAt > out[j].CreatedAt
	})
	return out
}

func (wm *WhisperManager) ListTasks() []*WhisperTask {
	return wm.ListTasksForUser(0)
}

func (wm *WhisperManager) GetTask(id string) (*WhisperTask, bool) {
	wm.mu.RLock()
	defer wm.mu.RUnlock()
	t, ok := wm.tasks[id]
	if !ok {
		return nil, false
	}
	cp := *t
	return &cp, true
}

func (wm *WhisperManager) CreateTask(task *WhisperTask) error {
	if !validWhisperIDRe.MatchString(task.ID) {
		return errors.New("无效的任务 ID")
	}
	key := task.Account + "/" + task.SID
	if !wm.tunnels.IsConnected(key) {
		return fmt.Errorf("会话 %s 的 Go Agent 未在线", key)
	}
	if task.Model == "" {
		task.Model = "large-v3-turbo"
	}
	if task.ComputeType == "" {
		task.ComputeType = "float16"
	}
	if task.Language == "" {
		task.Language = "zh"
	}
	now := time.Now().Format(time.RFC3339)
	task.Status = "queued"
	task.Stage = "等待下发"
	task.Pct = 0
	task.CreatedAt = now
	task.UpdatedAt = now

	if task.UserID == 0 {
		task.UserID = extractAccountOwner(task.Account)
	}
	wm.mu.Lock()
	wm.tasks[task.ID] = task
	wm.saveTasksLocked()
	cp := *task
	wm.mu.Unlock()
	wm.persistTaskAsync(&cp)

	go wm.runTask(task.ID)
	return nil
}

func (wm *WhisperManager) appendLog(id, line string) {
	line = strings.TrimSpace(line)
	if line == "" {
		return
	}
	wm.mu.Lock()
	t, ok := wm.tasks[id]
	var sessKey string
	if ok {
		t.Logs += line + "\n"
		if len(t.Logs) > 32000 {
			t.Logs = t.Logs[len(t.Logs)-24000:]
		}
		t.UpdatedAt = time.Now().Format(time.RFC3339)
		if t.Account != "" && t.SID != "" {
			sessKey = t.Account + "/" + t.SID
		}
	}
	wm.mu.Unlock()
	if sessKey != "" {
		sessionLogs.Append(sessKey, "whisper", line)
	}
}

func (wm *WhisperManager) cleanupUpload(id string) {
	wm.mu.RLock()
	t, ok := wm.tasks[id]
	var p string
	if ok && t.SourceType == "upload" {
		p = wm.resolveUploadPath(t.ID, t.Filename)
	}
	wm.mu.RUnlock()
	if p != "" {
		_ = os.Remove(p)
	}
}

func (wm *WhisperManager) runTask(id string) {
	wm.mu.Lock()
	t, ok := wm.tasks[id]
	if !ok {
		wm.mu.Unlock()
		return
	}
	key := t.Account + "/" + t.SID
	t.Status = "running"
	t.Stage = "正在派发到 Colab"
	t.UpdatedAt = time.Now().Format(time.RFC3339)
	action := "whisper_transcribe"
	if t.SourceType == "setup" {
		action = "whisper_setup"
	}
	payload := map[string]any{
		"action":         action,
		"task_id":        t.ID,
		"source_type":    t.SourceType,
		"url":            t.SourceValue,
		"filename":       t.Filename,
		"model":          t.Model,
		"compute_type":   t.ComputeType,
		"language":       t.Language,
		"vad_filter":     t.VADFilter,
		"initial_prompt": t.InitialPrompt,
		"install_deps":   t.InstallDeps,
	}
	wm.saveTasksLocked()
	wm.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Hour)
	wm.mu.Lock()
	wm.cancels[id] = cancel
	wm.mu.Unlock()
	defer func() {
		cancel()
		wm.mu.Lock()
		delete(wm.cancels, id)
		wm.mu.Unlock()
		wm.cleanupUpload(id)
	}()

	cmdID := "wh-" + id
	doneCh := make(chan AgentEvent, 1)
	wm.tunnels.RegisterCmdHandler(cmdID, func(ev AgentEvent) {
		switch ev.Type {
		case "log":
			wm.appendLog(id, ev.Log)
		case "progress":
			wm.mu.Lock()
			if cur, exists := wm.tasks[id]; exists && cur.Status == "running" {
				if ev.Percent > 0 {
					cur.Pct = ev.Percent
				}
				if ev.Log != "" {
					cur.Stage = ev.Log
				}
				cur.UpdatedAt = time.Now().Format(time.RFC3339)
			}
			wm.mu.Unlock()
		case "done":
			select {
			case doneCh <- ev:
			default:
			}
		}
	})
	defer wm.tunnels.UnregisterCmdHandler(cmdID)

	if err := wm.tunnels.SendCommand(key, cmdID, payload); err != nil {
		wm.finishTask(id, "failed", err.Error())
		return
	}
	wm.appendLog(id, fmt.Sprintf("已派发到 %s (模型 %s / %s / %s)", key, payload["model"], payload["compute_type"], payload["language"]))

	select {
	case ev := <-doneCh:
		if ev.OK {
			wm.mu.Lock()
			if cur, exists := wm.tasks[id]; exists {
				if cur.Status != "completed" {
					cur.Status = "completed"
					cur.Stage = "完成"
					cur.Pct = 100
				}
				cur.UpdatedAt = time.Now().Format(time.RFC3339)
				wm.saveTasksLocked()
			}
			wm.mu.Unlock()
		} else {
			errMsg := strings.TrimSpace(ev.Error)
			if errMsg == "" {
				errMsg = "Agent 转写失败"
			}
			wm.finishTask(id, "failed", errMsg)
		}
	case <-ctx.Done():
		wm.mu.RLock()
		st := ""
		if cur, exists := wm.tasks[id]; exists {
			st = cur.Status
		}
		wm.mu.RUnlock()
		if st == "canceled" {
			return
		}
		wm.finishTask(id, "failed", "任务超时或已断开")
	}
}

func (wm *WhisperManager) finishTask(id, status, errMsg string) {
	wm.mu.Lock()
	var cp *WhisperTask
	if cur, exists := wm.tasks[id]; exists {
		cur.Status = status
		if status == "failed" {
			cur.Stage = "失败"
			cur.Error = errMsg
		} else if status == "canceled" {
			cur.Stage = "已取消"
		}
		cur.UpdatedAt = time.Now().Format(time.RFC3339)
		wm.saveTasksLocked()
		c := *cur
		cp = &c
	}
	wm.mu.Unlock()
	if cp != nil {
		wm.persistTaskAsync(cp)
	}
}

func (wm *WhisperManager) CancelTask(id string) error {
	wm.mu.Lock()
	t, ok := wm.tasks[id]
	if !ok {
		wm.mu.Unlock()
		return errors.New("任务不存在")
	}
	if t.Status != "queued" && t.Status != "running" {
		wm.mu.Unlock()
		return nil
	}
	t.Status = "canceled"
	t.Stage = "已取消"
	t.UpdatedAt = time.Now().Format(time.RFC3339)
	cancel := wm.cancels[id]
	wm.saveTasksLocked()
	cp := *t
	wm.mu.Unlock()
	wm.persistTaskAsync(&cp)
	if cancel != nil {
		cancel()
	}
	return nil
}

func isWhisperTaskFinished(status string) bool {
	return status == "completed" || status == "failed" || status == "canceled"
}

func (wm *WhisperManager) DeleteTask(id string) error {
	wm.mu.Lock()
	t, ok := wm.tasks[id]
	if !ok {
		wm.mu.Unlock()
		return errors.New("任务不存在")
	}
	if !isWhisperTaskFinished(t.Status) {
		wm.mu.Unlock()
		return errors.New("进行中的任务请先取消")
	}
	delete(wm.tasks, id)
	delete(wm.cancels, id)
	wm.saveTasksLocked()
	db := wm.db
	wm.mu.Unlock()

	if db != nil {
		go func(taskID string) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = db.DeleteTaskSnapshot(ctx, taskID)
		}(id)
	}
	return nil
}

func (wm *WhisperManager) ClearFinishedTasks(uid int64) int {
	wm.mu.Lock()
	removed := 0
	var removedIDs []string
	for id, t := range wm.tasks {
		if uid > 0 && t.UserID != uid {
			continue
		}
		if !isWhisperTaskFinished(t.Status) {
			continue
		}
		delete(wm.tasks, id)
		delete(wm.cancels, id)
		removedIDs = append(removedIDs, id)
		removed++
	}
	if removed > 0 {
		wm.saveTasksLocked()
	}
	db := wm.db
	wm.mu.Unlock()

	if db != nil && len(removedIDs) > 0 {
		go func(ids []string) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			for _, id := range ids {
				_ = db.DeleteTaskSnapshot(ctx, id)
			}
		}(removedIDs)
	}
	return removed
}

func (wm *WhisperManager) runSetupDirect(acc, sid string, installDeps bool, modelName string) bool {
	key := acc + "/" + sid
	dedupKey := fmt.Sprintf("%s|%v|%s", key, installDeps, modelName)

	wm.mu.Lock()
	if wm.setupInFlight[dedupKey] {
		wm.mu.Unlock()
		sessionLogs.Append(key, "whisper", "Whisper 环境安装正在进行中，跳过重复下发")
		return true
	}
	wm.setupInFlight[dedupKey] = true
	wm.mu.Unlock()

	go func() {
		defer func() {
			wm.mu.Lock()
			delete(wm.setupInFlight, dedupKey)
			wm.mu.Unlock()
		}()

		cmdID := fmt.Sprintf("ws-%d-%s", time.Now().Unix(), randomHex(3))
		payload := map[string]any{
			"action":       "whisper_setup",
			"task_id":      cmdID,
			"source_type":  "setup",
			"source_value": "drive",
			"model":        modelName,
			"install_deps": installDeps,
		}
		doneCh := make(chan AgentEvent, 1)
		wm.tunnels.RegisterCmdHandler(cmdID, func(ev AgentEvent) {
			switch ev.Type {
			case "log":
				if strings.TrimSpace(ev.Log) != "" {
					sessionLogs.Append(key, "whisper", ev.Log)
				}
			case "progress":
				if strings.TrimSpace(ev.Log) != "" {
					sessionLogs.Append(key, "whisper", ev.Log)
				}
			case "done":
				select {
				case doneCh <- ev:
				default:
				}
			}
		})
		defer wm.tunnels.UnregisterCmdHandler(cmdID)

		if err := wm.tunnels.SendCommand(key, cmdID, payload); err != nil {
			sessionLogs.Append(key, "whisper", "Whisper 环境安装下发失败: "+err.Error())
			return
		}
		label := "安装 Whisper 环境"
		if modelName != "" && !installDeps {
			label = "准备 Whisper 模型 " + modelName
		} else if modelName != "" {
			label = "安装 Whisper 环境 + 模型 " + modelName
		}
		sessionLogs.Append(key, "whisper", "已下发: "+label)

		select {
		case ev := <-doneCh:
			if ev.OK {
				sessionLogs.Append(key, "whisper", label+" 完成")
			} else {
				errMsg := strings.TrimSpace(ev.Error)
				if errMsg == "" {
					errMsg = "Agent 执行失败"
				}
				sessionLogs.Append(key, "whisper", label+" 失败: "+errMsg)
			}
		case <-time.After(45 * time.Minute):
			sessionLogs.Append(key, "whisper", label+" 超时")
		}
	}()
	return false
}

func (wm *WhisperManager) SaveResult(id string, title, txt, srt, detectedLang string, duration float64, segments int) error {
	if !validWhisperIDRe.MatchString(id) {
		return errors.New("无效的任务 ID")
	}
	dir := filepath.Join(wm.transcriptDir, id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	txtPath := filepath.Join(dir, "transcript.txt")
	srtPath := filepath.Join(dir, "transcript.srt")
	if err := os.WriteFile(txtPath, []byte(txt), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(srtPath, []byte(srt), 0o644); err != nil {
		return err
	}

	wm.mu.Lock()
	t := wm.tasks[id]
	meta := WhisperTranscriptMeta{
		ID:           id,
		Title:        strings.TrimSpace(title),
		DetectedLang: detectedLang,
		Duration:     duration,
		Segments:     segments,
		TxtBytes:     int64(len(txt)),
		SrtBytes:     int64(len(srt)),
		CreatedAt:    time.Now().Format(time.RFC3339),
	}
	var (
		cpTask   *WhisperTask
		ownerUID int64
		ua       *UserAccountHandler
	)
	if t != nil {
		if meta.Title == "" {
			meta.Title = t.Title
		}
		meta.UserID = t.UserID
		meta.SourceType = t.SourceType
		meta.SourceValue = t.SourceValue
		meta.Account = t.Account
		meta.SID = t.SID
		meta.Model = t.Model
		meta.Language = t.Language
		t.Title = meta.Title
		t.Duration = duration
		t.Segments = segments
		t.DetectedLang = detectedLang
		t.Status = "completed"
		t.Stage = "已保存到服务器"
		t.Pct = 100
		t.UpdatedAt = meta.CreatedAt
		wm.saveTasksLocked()
		c := *t
		cpTask = &c
		ownerUID = t.UserID
		ua = wm.userAccounts
	}
	if meta.Title == "" {
		meta.Title = id
	}
	wm.mu.Unlock()

	if cpTask != nil {
		wm.persistTaskAsync(cpTask)
	}
	if ownerUID > 0 && ua != nil {
		go func(uid int64, tTitle, tTxt, tSrt string) {
			ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			defer cancel()
			if err := ua.UploadUserTranscript(ctx, uid, tTitle, tTxt, tSrt); err != nil {
				log.Printf("[whisper] personal Drive transcript sync skipped/failed (uid=%d): %v", uid, err)
			} else {
				log.Printf("[whisper] synced transcript %q to user %d personal Drive", tTitle, uid)
			}
		}(ownerUID, meta.Title, txt, srt)
	}

	b, _ := json.MarshalIndent(meta, "", "  ")
	return os.WriteFile(filepath.Join(dir, "meta.json"), b, 0o644)
}

func (wm *WhisperManager) ListTranscriptsForUser(uid int64) []WhisperTranscriptMeta {
	entries, err := os.ReadDir(wm.transcriptDir)
	if err != nil {
		return []WhisperTranscriptMeta{}
	}
	var out []WhisperTranscriptMeta
	for _, e := range entries {
		if !e.IsDir() || !validWhisperIDRe.MatchString(e.Name()) {
			continue
		}
		b, err := os.ReadFile(filepath.Join(wm.transcriptDir, e.Name(), "meta.json"))
		if err != nil {
			continue
		}
		var m WhisperTranscriptMeta
		if json.Unmarshal(b, &m) == nil {
			if m.UserID == 0 {
				m.UserID = extractAccountOwner(m.Account)
			}
			if uid > 0 && m.UserID != uid {
				continue
			}
			out = append(out, m)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].CreatedAt > out[j].CreatedAt
	})
	if out == nil {
		out = []WhisperTranscriptMeta{}
	}
	return out
}

func (wm *WhisperManager) ListTranscripts() []WhisperTranscriptMeta {
	return wm.ListTranscriptsForUser(0)
}

func (wm *WhisperManager) TranscriptOwner(id string) int64 {
	if !validWhisperIDRe.MatchString(id) {
		return 0
	}
	b, err := os.ReadFile(filepath.Join(wm.transcriptDir, id, "meta.json"))
	if err != nil {
		return 0
	}
	var m WhisperTranscriptMeta
	if json.Unmarshal(b, &m) != nil {
		return 0
	}
	if m.UserID > 0 {
		return m.UserID
	}
	return extractAccountOwner(m.Account)
}

func (wm *WhisperManager) ReadTranscript(id, format string) (string, string, error) {
	if !validWhisperIDRe.MatchString(id) {
		return "", "", errors.New("无效的 ID")
	}
	if format != "srt" {
		format = "txt"
	}
	dir := filepath.Join(wm.transcriptDir, id)
	b, err := os.ReadFile(filepath.Join(dir, "transcript."+format))
	if err != nil {
		return "", "", err
	}
	title := id
	if mb, err := os.ReadFile(filepath.Join(dir, "meta.json")); err == nil {
		var m WhisperTranscriptMeta
		if json.Unmarshal(mb, &m) == nil && m.Title != "" {
			title = m.Title
		}
	}
	return title, string(b), nil
}

func (wm *WhisperManager) DeleteTranscript(id string) error {
	if !validWhisperIDRe.MatchString(id) {
		return errors.New("无效的 ID")
	}
	return os.RemoveAll(filepath.Join(wm.transcriptDir, id))
}

func normalizeBiliCookieToNetscape(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if strings.Contains(raw, "# Netscape HTTP Cookie File") || strings.Contains(raw, "\t") {
		return raw + "\n"
	}
	raw = strings.TrimPrefix(raw, "Cookie:")
	raw = strings.TrimPrefix(raw, "cookie:")
	var sb strings.Builder
	sb.WriteString("# Netscape HTTP Cookie File\n")
	for _, part := range strings.Split(raw, ";") {
		part = strings.TrimSpace(part)
		idx := strings.IndexByte(part, '=')
		if idx <= 0 {
			continue
		}
		k := strings.TrimSpace(part[:idx])
		v := strings.TrimSpace(part[idx+1:])
		if k == "" {
			continue
		}
		sb.WriteString(fmt.Sprintf(".bilibili.com\tTRUE\t/\tFALSE\t2147483647\t%s\t%s\n", k, v))
	}
	return sb.String()
}

func (wm *WhisperManager) RegisterRoutes(mux *http.ServeMux) {
	canAccessAcc := func(r *http.Request, acc string) bool {
		if u, ok := wm.auth.CurrentGoogleUser(r); ok {
			return UserOwnsAccount(u.ID, acc)
		}
		return true
	}
	isAdmin := func(r *http.Request) bool {
		if u, ok := wm.auth.CurrentGoogleUser(r); ok {
			return u.Role == "admin"
		}
		return true
	}

	// Bilibili cookie management (never echoes plaintext back to browser)
	mux.HandleFunc("GET /api/whisper/bili-cookie", wm.auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		st, err := os.Stat(wm.biliCookiePath)
		if err != nil || st.Size() == 0 {
			writeJSON(w, http.StatusOK, map[string]any{"configured": false})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"configured": true,
			"updated_at": st.ModTime().Format(time.RFC3339),
		})
	}))

	mux.HandleFunc("POST /api/whisper/bili-cookie", wm.auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		if !isAdmin(r) {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "仅管理员可修改全局 B 站 Cookie"})
			return
		}
		var req struct {
			Cookie string `json:"cookie"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "参数错误"})
			return
		}
		norm := normalizeBiliCookieToNetscape(req.Cookie)
		if norm == "" {
			_ = os.Remove(wm.biliCookiePath)
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "configured": false})
			return
		}
		if err := os.WriteFile(wm.biliCookiePath, []byte(norm), 0o600); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "保存 Cookie 失败: " + err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "configured": true})
	}))

	mux.HandleFunc("GET /api/agent/whisper/bili-cookie", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := wm.tunnels.VerifyAgentRequest(r); !ok {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		b, err := os.ReadFile(wm.biliCookiePath)
		if err != nil || len(b) == 0 {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write(b)
	})
	// Web API
	mux.HandleFunc("GET /api/whisper/tasks", wm.auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		if u, ok := wm.auth.CurrentGoogleUser(r); ok {
			writeJSON(w, http.StatusOK, map[string]any{"tasks": wm.ListTasksForUser(u.ID)})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"tasks": wm.ListTasks()})
	}))

	mux.HandleFunc("POST /api/whisper/upload", wm.auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		// Stream multipart upload (up to 1 GB local; proxy limits apply separately)
		if err := r.ParseMultipartForm(32 << 20); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "解析上传失败: " + err.Error()})
			return
		}
		file, header, err := r.FormFile("file")
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请选择要上传的音视频文件"})
			return
		}
		defer file.Close()

		acc := strings.TrimSpace(r.FormValue("account"))
		sid := strings.TrimSpace(r.FormValue("sid"))
		if acc == "" || sid == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请选择在线的 Colab 会话"})
			return
		}
		if !canAccessAcc(r, acc) {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "无权操作该账号"})
			return
		}

		id := fmt.Sprintf("w-%d-%s", time.Now().Unix(), randomHex(3))
		safeName := sanitizeWhisperFilename(header.Filename)
		dstPath := wm.resolveUploadPath(id, safeName)
		out, err := os.Create(dstPath)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "保存临时文件失败: " + err.Error()})
			return
		}
		sz, err := io.Copy(out, file)
		_ = out.Close()
		if err != nil {
			_ = os.Remove(dstPath)
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "写入上传文件失败: " + err.Error()})
			return
		}

		title := strings.TrimSuffix(safeName, filepath.Ext(safeName))
		task := &WhisperTask{
			ID:            id,
			Title:         title,
			SourceType:    "upload",
			SourceValue:   safeName,
			Filename:      safeName,
			FileSize:      sz,
			Account:       acc,
			SID:           sid,
			Model:         strings.TrimSpace(r.FormValue("model")),
			ComputeType:   strings.TrimSpace(r.FormValue("compute_type")),
			Language:      strings.TrimSpace(r.FormValue("language")),
			VADFilter:     r.FormValue("vad_filter") != "false" && r.FormValue("vad_filter") != "0",
			InitialPrompt: strings.TrimSpace(r.FormValue("initial_prompt")),
			uploadPath:    dstPath,
		}
		if err := wm.CreateTask(task); err != nil {
			_ = os.Remove(dstPath)
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "task": task})
	}))

	mux.HandleFunc("POST /api/whisper/url", wm.auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			URL           string `json:"url"`
			Account       string `json:"account"`
			SID           string `json:"sid"`
			Model         string `json:"model"`
			ComputeType   string `json:"compute_type"`
			Language      string `json:"language"`
			VADFilter     *bool  `json:"vad_filter"`
			InitialPrompt string `json:"initial_prompt"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "参数错误"})
			return
		}
		rawURL := strings.TrimSpace(req.URL)
		if !strings.HasPrefix(rawURL, "http://") && !strings.HasPrefix(rawURL, "https://") {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请输入有效的 http/https 视频链接（如 B 站链接）"})
			return
		}
		if strings.TrimSpace(req.Account) == "" || strings.TrimSpace(req.SID) == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请选择在线的 Colab 会话"})
			return
		}
		if !canAccessAcc(r, strings.TrimSpace(req.Account)) {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "无权操作该账号"})
			return
		}
		vad := true
		if req.VADFilter != nil {
			vad = *req.VADFilter
		}
		id := fmt.Sprintf("w-%d-%s", time.Now().Unix(), randomHex(3))
		task := &WhisperTask{
			ID:            id,
			Title:         rawURL,
			SourceType:    "url",
			SourceValue:   rawURL,
			Account:       strings.TrimSpace(req.Account),
			SID:           strings.TrimSpace(req.SID),
			Model:         strings.TrimSpace(req.Model),
			ComputeType:   strings.TrimSpace(req.ComputeType),
			Language:      strings.TrimSpace(req.Language),
			VADFilter:     vad,
			InitialPrompt: strings.TrimSpace(req.InitialPrompt),
		}
		if err := wm.CreateTask(task); err != nil {
			if task.Account != "" && task.SID != "" {
				sessionLogs.Append(task.Account+"/"+task.SID, "whisper", "[ERROR] "+err.Error())
			}
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		if task.Account != "" && task.SID != "" {
			sessionLogs.Append(task.Account+"/"+task.SID, "whisper", "已下发任务: "+task.Title)
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "task": task})
	}))

	mux.HandleFunc("POST /api/whisper/tasks/{id}/cancel", wm.auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if u, ok := wm.auth.CurrentGoogleUser(r); ok {
			t, exists := wm.GetTask(id)
			if !exists || t.UserID != u.ID {
				writeJSON(w, http.StatusForbidden, map[string]any{"error": "无权取消该任务"})
				return
			}
		}
		if err := wm.CancelTask(id); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}))

	mux.HandleFunc("DELETE /api/whisper/tasks/{id}", wm.auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if u, ok := wm.auth.CurrentGoogleUser(r); ok {
			t, exists := wm.GetTask(id)
			if !exists || t.UserID != u.ID {
				writeJSON(w, http.StatusForbidden, map[string]any{"error": "无权删除该任务"})
				return
			}
		}
		if err := wm.DeleteTask(id); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}))

	mux.HandleFunc("POST /api/whisper/tasks/clear-finished", wm.auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		var uid int64
		if u, ok := wm.auth.CurrentGoogleUser(r); ok {
			uid = u.ID
		}
		n := wm.ClearFinishedTasks(uid)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted": n})
	}))

	mux.HandleFunc("POST /api/whisper/session/{acc}/{sid}/setup", wm.auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		acc := strings.TrimSpace(r.PathValue("acc"))
		sid := strings.TrimSpace(r.PathValue("sid"))
		if !canAccessAcc(r, acc) {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "无权操作该账号"})
			return
		}
		var req struct {
			InstallDeps bool   `json:"install_deps"`
			Model       string `json:"model"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "参数错误"})
			return
		}
		modelName := strings.TrimSpace(req.Model)
		if !req.InstallDeps && modelName == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请至少选择安装环境或下载模型"})
			return
		}
		dedup := wm.runSetupDirect(acc, sid, req.InstallDeps, modelName)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "dedup": dedup})
	}))

	mux.HandleFunc("GET /api/whisper/transcripts", wm.auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		if u, ok := wm.auth.CurrentGoogleUser(r); ok {
			writeJSON(w, http.StatusOK, map[string]any{"transcripts": wm.ListTranscriptsForUser(u.ID)})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"transcripts": wm.ListTranscripts()})
	}))

	mux.HandleFunc("GET /api/whisper/transcripts/{id}", wm.auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if u, ok := wm.auth.CurrentGoogleUser(r); ok && wm.TranscriptOwner(id) != u.ID {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "无权访问该转写结果"})
			return
		}
		format := r.URL.Query().Get("format")
		if format != "srt" {
			format = "txt"
		}
		title, content, err := wm.ReadTranscript(id, format)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "未找到转写结果"})
			return
		}
		if r.URL.Query().Get("download") == "1" {
			fname := sanitizeWhisperFilename(title) + "." + format
			w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, fname))
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = w.Write([]byte(content))
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"title": title, "format": format, "content": content})
	}))

	mux.HandleFunc("DELETE /api/whisper/transcripts/{id}", wm.auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if u, ok := wm.auth.CurrentGoogleUser(r); ok && wm.TranscriptOwner(id) != u.ID {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "无权删除该转写结果"})
			return
		}
		if err := wm.DeleteTranscript(id); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}))

	// Agent internal routes
	mux.HandleFunc("GET /api/agent/whisper/media/{id}", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := wm.tunnels.VerifyAgentRequest(r); !ok {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		id := r.PathValue("id")
		t, ok := wm.GetTask(id)
		if !ok || t.SourceType != "upload" {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		http.ServeFile(w, r, wm.resolveUploadPath(t.ID, t.Filename))
	})

	mux.HandleFunc("POST /api/agent/whisper/result/{id}", func(w http.ResponseWriter, r *http.Request) {
		key, ok := wm.tunnels.VerifyAgentRequest(r)
		if !ok {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		id := r.PathValue("id")
		var req struct {
			Title        string  `json:"title"`
			Txt          string  `json:"txt"`
			Srt          string  `json:"srt"`
			DetectedLang string  `json:"detected_lang"`
			Duration     float64 `json:"duration"`
			Segments     int     `json:"segments"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<20)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid payload: " + err.Error()})
			return
		}
		if err := wm.SaveResult(id, req.Title, req.Txt, req.Srt, req.DetectedLang, req.Duration, req.Segments); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		log.Printf("[whisper] %s saved transcript %s (%d segments, %.1fs)", key, id, req.Segments, req.Duration)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})
}

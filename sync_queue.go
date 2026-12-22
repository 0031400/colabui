package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

type SyncTask struct {
	ID         string  `json:"id"`
	Direction  string  `json:"direction"` // "pull" (Drive -> Session) | "push" (Session -> Drive)
	Account    string  `json:"account"`
	SID        string  `json:"sid"`
	SessionKey string  `json:"session_key"`
	Category   string  `json:"category"`
	Filename   string  `json:"filename"`
	FileID     string  `json:"file_id"`
	TotalBytes int64   `json:"total_bytes"`
	BytesDone  int64   `json:"bytes_done"`
	SpeedMBps  float64 `json:"speed_mbps"`
	Percent    float64 `json:"percent"`
	Status     string  `json:"status"` // pending | running | succeeded | failed | canceled
	Error      string  `json:"error,omitempty"`
	CreatedAt  string  `json:"created_at"`
	FinishedAt string  `json:"finished_at,omitempty"`
}

type SyncItemRequest struct {
	FileID     string `json:"file_id"`
	Category   string `json:"category"`
	Filename   string `json:"filename"`
	TotalBytes int64  `json:"total_bytes"`
}

type SyncQueueManager struct {
	drive   *DriveManager
	tunnels *TunnelManager

	mu            sync.RWMutex
	tasks         []*SyncTask     // newest first
	activeWorkers map[string]bool // sessionKey -> worker running
}

func NewSyncQueueManager(drive *DriveManager, tunnels *TunnelManager) *SyncQueueManager {
	return &SyncQueueManager{
		drive:         drive,
		tunnels:       tunnels,
		activeWorkers: make(map[string]bool),
	}
}

func (sq *SyncQueueManager) List() []*SyncTask {
	sq.mu.RLock()
	defer sq.mu.RUnlock()
	out := make([]*SyncTask, len(sq.tasks))
	for i, t := range sq.tasks {
		cp := *t
		out[i] = &cp
	}
	return out
}

func (sq *SyncQueueManager) Enqueue(acc, sid string, items []SyncItemRequest) ([]*SyncTask, error) {
	if !validAccNameRe.MatchString(acc) || !validSIDRe.MatchString(sid) {
		return nil, errors.New("账号或会话 ID 格式非法")
	}
	key := acc + "/" + sid
	if !sq.tunnels.IsConnected(key) {
		return nil, fmt.Errorf("会话 %s 的 Go Agent 尚未连接，请稍候或先刷新会话", key)
	}
	if len(items) == 0 {
		return nil, errors.New("请至少选择一个要同步的模型文件")
	}

	var created []*SyncTask
	sq.mu.Lock()
	for _, it := range items {
		if it.FileID == "" || it.Category == "" || it.Filename == "" {
			continue
		}
		if strings.Contains(it.Filename, "/") || strings.Contains(it.Filename, "..") {
			continue
		}
		t := &SyncTask{
			ID:         fmt.Sprintf("sync-%d-%s", time.Now().UnixMilli(), randomHex(3)),
			Direction:  "pull",
			Account:    acc,
			SID:        sid,
			SessionKey: key,
			Category:   it.Category,
			Filename:   it.Filename,
			FileID:     it.FileID,
			TotalBytes: it.TotalBytes,
			Status:     "pending",
			CreatedAt:  time.Now().Format(time.RFC3339),
		}
		sq.tasks = append([]*SyncTask{t}, sq.tasks...)
		cp := *t
		created = append(created, &cp)
	}
	if len(sq.tasks) > 100 {
		sq.tasks = sq.tasks[:100]
	}
	needWorker := !sq.activeWorkers[key]
	if needWorker {
		sq.activeWorkers[key] = true
	}
	sq.mu.Unlock()

	if len(created) == 0 {
		return nil, errors.New("没有有效的同步文件项")
	}

	if needWorker {
		go sq.runSessionWorker(key)
	}
	return created, nil
}

func (sq *SyncQueueManager) EnqueuePush(acc, sid string, items []SyncItemRequest) ([]*SyncTask, error) {
	if !validAccNameRe.MatchString(acc) || !validSIDRe.MatchString(sid) {
		return nil, errors.New("账号或会话 ID 格式非法")
	}
	key := acc + "/" + sid
	if !sq.tunnels.IsConnected(key) {
		return nil, fmt.Errorf("会话 %s 的 Go Agent 尚未连接，请稍候或先刷新会话", key)
	}
	if len(items) == 0 {
		return nil, errors.New("请至少选择一个要推送到主盘的模型文件")
	}

	var created []*SyncTask
	sq.mu.Lock()
	for _, it := range items {
		if it.Category == "" || it.Filename == "" {
			continue
		}
		if strings.Contains(it.Filename, "/") || strings.Contains(it.Filename, "..") ||
			strings.Contains(it.Category, "/") || strings.Contains(it.Category, "..") {
			continue
		}
		t := &SyncTask{
			ID:         fmt.Sprintf("push-%d-%s", time.Now().UnixMilli(), randomHex(3)),
			Direction:  "push",
			Account:    acc,
			SID:        sid,
			SessionKey: key,
			Category:   it.Category,
			Filename:   it.Filename,
			TotalBytes: it.TotalBytes,
			Status:     "pending",
			CreatedAt:  time.Now().Format(time.RFC3339),
		}
		sq.tasks = append([]*SyncTask{t}, sq.tasks...)
		cp := *t
		created = append(created, &cp)
	}
	if len(sq.tasks) > 100 {
		sq.tasks = sq.tasks[:100]
	}
	needWorker := !sq.activeWorkers[key]
	if needWorker {
		sq.activeWorkers[key] = true
	}
	sq.mu.Unlock()

	if len(created) == 0 {
		return nil, errors.New("没有有效的推送模型项")
	}

	if needWorker {
		go sq.runSessionWorker(key)
	}
	return created, nil
}

func (sq *SyncQueueManager) Cancel(taskID string) error {
	sq.mu.Lock()
	var target *SyncTask
	for _, t := range sq.tasks {
		if t.ID == taskID {
			target = t
			break
		}
	}
	if target == nil {
		sq.mu.Unlock()
		return errors.New("同步任务不存在")
	}
	if target.Status == "pending" {
		target.Status = "canceled"
		target.Error = "用户取消"
		target.FinishedAt = time.Now().Format(time.RFC3339)
		sq.mu.Unlock()
		return nil
	}
	if target.Status == "running" {
		key := target.SessionKey
		target.Status = "canceled"
		target.Error = "正在取消..."
		sq.mu.Unlock()
		_ = sq.tunnels.SendKill(key, taskID)
		return nil
	}
	sq.mu.Unlock()
	return nil
}

func (sq *SyncQueueManager) Get(taskID string) *SyncTask {
	sq.mu.RLock()
	defer sq.mu.RUnlock()
	for _, t := range sq.tasks {
		if t.ID == taskID {
			cp := *t
			return &cp
		}
	}
	return nil
}

func (sq *SyncQueueManager) ClearFinished() {
	sq.ClearFinishedMatching(func(string) bool { return true })
}

func (sq *SyncQueueManager) ClearFinishedMatching(match func(acc string) bool) {
	sq.mu.Lock()
	var keep []*SyncTask
	for _, t := range sq.tasks {
		if t.Status == "pending" || t.Status == "running" || !match(t.Account) {
			keep = append(keep, t)
		}
	}
	sq.tasks = keep
	sq.mu.Unlock()
}

func (sq *SyncQueueManager) nextPendingForSession(key string) *SyncTask {
	sq.mu.Lock()
	defer sq.mu.Unlock()
	// Pick oldest pending task for this session (FIFO)
	for i := len(sq.tasks) - 1; i >= 0; i-- {
		t := sq.tasks[i]
		if t.SessionKey == key && t.Status == "pending" {
			t.Status = "running"
			return t
		}
	}
	delete(sq.activeWorkers, key)
	return nil
}

func (sq *SyncQueueManager) runSessionWorker(key string) {
	for {
		task := sq.nextPendingForSession(key)
		if task == nil {
			return
		}
		sq.executeTask(task)
	}
}

func (sq *SyncQueueManager) executeTask(task *SyncTask) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()

	doneCh := make(chan AgentEvent, 1)
	sq.tunnels.RegisterCmdHandler(task.ID, func(ev AgentEvent) {
		switch ev.Type {
		case "progress":
			sq.mu.Lock()
			if task.Status == "running" {
				task.BytesDone = ev.BytesDone
				if ev.TotalBytes > 0 {
					task.TotalBytes = ev.TotalBytes
				}
				task.SpeedMBps = ev.SpeedMBps
				task.Percent = ev.Percent
			}
			sq.mu.Unlock()
		case "done":
			select {
			case doneCh <- ev:
			default:
			}
		}
	})
	defer sq.tunnels.UnregisterCmdHandler(task.ID)

	var payload map[string]any
	if task.Direction == "push" {
		payload = map[string]any{
			"action":   "push_model",
			"category": task.Category,
			"filename": task.Filename,
		}
	} else {
		tokInfo, err := sq.drive.AccessTokenAndComfyZip(ctx)
		if err != nil {
			sq.finishTask(task, "failed", "获取 Drive Token 失败: "+err.Error())
			return
		}
		payload = map[string]any{
			"action":       "sync_model",
			"access_token": tokInfo.AccessToken,
			"file_id":      task.FileID,
			"category":     task.Category,
			"filename":     task.Filename,
			"total_bytes":  task.TotalBytes,
		}
	}

	if err := sq.tunnels.SendCommand(task.SessionKey, task.ID, payload); err != nil {
		sq.finishTask(task, "failed", err.Error())
		return
	}

	select {
	case ev := <-doneCh:
		if ev.OK {
			sq.mu.Lock()
			task.Percent = 100
			if task.TotalBytes > 0 {
				task.BytesDone = task.TotalBytes
			}
			sq.mu.Unlock()
			if task.Direction == "push" {
				sq.drive.InvalidateModels()
			}
			sq.finishTask(task, "succeeded", "")
		} else if ev.Canceled {
			sq.finishTask(task, "canceled", "已取消")
		} else {
			sq.finishTask(task, "failed", ev.Error)
		}
	case <-ctx.Done():
		_ = sq.tunnels.SendKill(task.SessionKey, task.ID)
		sq.finishTask(task, "failed", "同步超时")
	}
}

func (sq *SyncQueueManager) finishTask(task *SyncTask, status, errMsg string) {
	sq.mu.Lock()
	if task.Status == "canceled" && status == "failed" {
		status = "canceled"
		errMsg = "已取消"
	}
	task.Status = status
	task.Error = errMsg
	task.FinishedAt = time.Now().Format(time.RFC3339)
	sq.mu.Unlock()
}

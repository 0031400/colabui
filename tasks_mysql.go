package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"
)

func extractAccountOwner(acc string) int64 {
	if uid, _, ok := parseUserScopedAccount(acc); ok {
		return uid
	}
	return 0
}

func normalizeTaskType(t string) string {
	switch t {
	case "comfy_start", "generate", "download", "whisper":
		return t
	default:
		return "generate"
	}
}

func (s *DBStore) UpsertTaskSnapshot(ctx context.Context, id string, userID int64, taskType, status, summary string, payload any, errMsg string, finished bool) error {
	if s == nil || userID <= 0 || id == "" {
		return nil
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	if len(summary) > 250 {
		summary = summary[:250]
	}
	var fin any
	if finished {
		fin = time.Now().UTC()
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO tasks (id, user_id, task_type, status, summary, payload_json, error_msg, finished_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON DUPLICATE KEY UPDATE
			status=VALUES(status),
			summary=VALUES(summary),
			payload_json=VALUES(payload_json),
			error_msg=VALUES(error_msg),
			finished_at=COALESCE(VALUES(finished_at), finished_at)`,
		id, userID, normalizeTaskType(taskType), status, summary, string(b), errMsg, fin)
	return err
}

func (s *DBStore) LoadJobsFromDB(ctx context.Context, limit int) ([]*Job, error) {
	if s == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 200
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT user_id, payload_json
		FROM tasks
		WHERE task_type IN ('comfy_start','generate','download')
		ORDER BY created_at DESC
		LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []*Job
	for rows.Next() {
		var (
			uid int64
			raw sql.NullString
		)
		if err := rows.Scan(&uid, &raw); err != nil || !raw.Valid || raw.String == "" {
			continue
		}
		var j Job
		if json.Unmarshal([]byte(raw.String), &j) != nil || j.ID == "" {
			continue
		}
		if j.UserID == 0 {
			j.UserID = uid
		}
		if j.Status == "running" {
			j.Status = "failed"
			j.Error = "服务重启中断"
			j.FinishedAt = time.Now().Format(time.RFC3339)
			_ = s.UpsertTaskSnapshot(ctx, j.ID, j.UserID, j.Type, j.Status, j.Summary, &j, j.Error, true)
		}
		out = append(out, &j)
	}
	return out, nil
}

func (s *DBStore) LoadWhisperTasksFromDB(ctx context.Context, limit int) ([]*WhisperTask, error) {
	if s == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 300
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT user_id, payload_json
		FROM tasks
		WHERE task_type='whisper'
		ORDER BY created_at DESC
		LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	now := time.Now().Format(time.RFC3339)
	var out []*WhisperTask
	for rows.Next() {
		var (
			uid int64
			raw sql.NullString
		)
		if err := rows.Scan(&uid, &raw); err != nil || !raw.Valid || raw.String == "" {
			continue
		}
		var t WhisperTask
		if json.Unmarshal([]byte(raw.String), &t) != nil || t.ID == "" {
			continue
		}
		if t.UserID == 0 {
			t.UserID = uid
		}
		if t.Status == "queued" || t.Status == "running" {
			t.Status = "failed"
			t.Error = "服务重启导致任务中断"
			t.UpdatedAt = now
			_ = s.UpsertTaskSnapshot(ctx, t.ID, t.UserID, "whisper", t.Status, strings.TrimSpace(t.Title), &t, t.Error, true)
		}
		out = append(out, &t)
	}
	return out, nil
}

func (s *DBStore) DeleteTaskSnapshot(ctx context.Context, id string) error {
	if s == nil || id == "" {
		return nil
	}
	_, err := s.db.ExecContext(ctx, "DELETE FROM tasks WHERE id = ?", id)
	return err
}

func (s *DBStore) DeleteFinishedTasks(ctx context.Context, userID int64, taskType string) error {
	if s == nil {
		return nil
	}
	if taskType != "" {
		_, err := s.db.ExecContext(ctx, "DELETE FROM tasks WHERE user_id = ? AND task_type = ? AND status IN ('succeeded','failed','canceled')", userID, taskType)
		return err
	}
	_, err := s.db.ExecContext(ctx, "DELETE FROM tasks WHERE user_id = ? AND status IN ('succeeded','failed','canceled')", userID)
	return err
}

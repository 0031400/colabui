package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

type DriveManager struct {
	baseDir  string
	cacheDir string

	mu           sync.RWMutex
	quotaCache   json.RawMessage
	modelsCache  json.RawMessage
	outputsCache json.RawMessage
}

var validDriveIDRe = regexp.MustCompile(`^[a-zA-Z0-9_-]{8,128}$`)

func NewDriveManager(baseDir string) *DriveManager {
	cacheDir := filepath.Join(baseDir, "cache", "files")
	_ = os.MkdirAll(cacheDir, 0755)
	return &DriveManager{baseDir: baseDir, cacheDir: cacheDir}
}

func (d *DriveManager) runDriveAPI(ctx context.Context, args ...string) ([]byte, error) {
	py := filepath.Join(d.baseDir, ".venv", "bin", "python")
	script := filepath.Join(d.baseDir, "drive_api.py")
	cmdArgs := append([]string{script}, args...)
	cmd := exec.CommandContext(ctx, py, cmdArgs...)
	cmd.Dir = d.baseDir
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, errors.New(strings.TrimSpace(string(out)))
	}
	return out, nil
}

func (d *DriveManager) InvalidateModels() {
	d.mu.Lock()
	d.modelsCache = nil
	d.quotaCache = nil
	d.mu.Unlock()
}

func (d *DriveManager) InvalidateOutputs() {
	d.mu.Lock()
	d.outputsCache = nil
	d.quotaCache = nil
	d.mu.Unlock()
}

func (d *DriveManager) Quota(ctx context.Context, force bool) (json.RawMessage, error) {
	if !force {
		d.mu.RLock()
		cached := d.quotaCache
		d.mu.RUnlock()
		if len(cached) > 0 {
			return cached, nil
		}
	}
	c, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	b, err := d.runDriveAPI(c, "quota")
	if err != nil {
		return nil, err
	}
	raw := json.RawMessage(b)
	d.mu.Lock()
	d.quotaCache = raw
	d.mu.Unlock()
	return raw, nil
}

func (d *DriveManager) Models(ctx context.Context, force bool) (json.RawMessage, error) {
	if !force {
		d.mu.RLock()
		cached := d.modelsCache
		d.mu.RUnlock()
		if len(cached) > 0 {
			return cached, nil
		}
	}
	c, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	b, err := d.runDriveAPI(c, "models")
	if err != nil {
		return nil, err
	}
	raw := json.RawMessage(b)
	d.mu.Lock()
	d.modelsCache = raw
	d.mu.Unlock()
	return raw, nil
}

func (d *DriveManager) RenameFile(ctx context.Context, fileID, newName string) (json.RawMessage, error) {
	if !validDriveIDRe.MatchString(fileID) {
		return nil, errors.New("非法文件 ID")
	}
	newName = strings.TrimSpace(newName)
	if newName == "" || strings.ContainsAny(newName, `/\`) || strings.Contains(newName, "..") {
		return nil, errors.New("文件名不能为空且不能包含路径字符")
	}
	c, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	b, err := d.runDriveAPI(c, "rename", fileID, newName)
	if err == nil {
		d.InvalidateModels()
	}
	return json.RawMessage(b), err
}

func (d *DriveManager) MoveModel(ctx context.Context, fileID, category string) (json.RawMessage, error) {
	if !validDriveIDRe.MatchString(fileID) {
		return nil, errors.New("非法文件 ID")
	}
	c, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	b, err := d.runDriveAPI(c, "move", fileID, strings.TrimSpace(category))
	if err == nil {
		d.InvalidateModels()
	}
	return json.RawMessage(b), err
}

func (d *DriveManager) DeleteFile(ctx context.Context, fileID string) (json.RawMessage, error) {
	if !validDriveIDRe.MatchString(fileID) {
		return nil, errors.New("非法文件 ID")
	}
	c, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	b, err := d.runDriveAPI(c, "delete", fileID)
	if err == nil {
		_ = os.Remove(filepath.Join(d.cacheDir, fileID))
		d.InvalidateModels()
	}
	return json.RawMessage(b), err
}

func (d *DriveManager) Outputs(ctx context.Context, force bool) (json.RawMessage, error) {
	if !force {
		d.mu.RLock()
		cached := d.outputsCache
		d.mu.RUnlock()
		if len(cached) > 0 {
			return cached, nil
		}
	}
	c, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	b, err := d.runDriveAPI(c, "outputs")
	if err != nil {
		return nil, err
	}
	raw := json.RawMessage(b)
	d.mu.Lock()
	d.outputsCache = raw
	d.mu.Unlock()
	return raw, nil
}

func (d *DriveManager) CachedFile(ctx context.Context, fileID string) (string, error) {
	if !validDriveIDRe.MatchString(fileID) {
		return "", errors.New("invalid file id")
	}
	dst := filepath.Join(d.cacheDir, fileID)
	if st, err := os.Stat(dst); err == nil && st.Size() > 0 {
		return dst, nil
	}
	c, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	if _, err := d.runDriveAPI(c, "download", fileID, dst); err != nil {
		return "", err
	}
	return dst, nil
}

type DriveTokenInfo struct {
	AccessToken    string `json:"access_token"`
	EnvComfyUIID   string `json:"env_comfyui_id"`
	EnvComfyUISize int64  `json:"env_comfyui_size"`
	EnvWheelsID    string `json:"env_wheels_id"`
	EnvWheelsSize  int64  `json:"env_wheels_size"`
}

func (d *DriveManager) AccessTokenAndComfyZip(ctx context.Context) (*DriveTokenInfo, error) {
	c, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	b, err := d.runDriveAPI(c, "token")
	if err != nil {
		return nil, err
	}
	var info DriveTokenInfo
	if err := json.Unmarshal(b, &info); err != nil {
		return nil, err
	}
	if info.AccessToken == "" {
		return nil, errors.New("获取 Drive access_token 失败")
	}
	return &info, nil
}

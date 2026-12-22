package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

type DriveManager struct {
	baseDir     string
	cacheDir    string
	httpClient  *http.Client
	db          *DBStore
	masterEmail string

	mu            sync.RWMutex
	tokMu         sync.Mutex
	quotaCache    json.RawMessage
	modelsCache   json.RawMessage
	outputsCache  json.RawMessage
	outputFolders map[string]string
	accessToken   string
	tokenExpiry   time.Time
}

var validDriveIDRe = regexp.MustCompile(`^[a-zA-Z0-9_-]{8,128}$`)

func NewDriveManager(baseDir string) *DriveManager {
	cacheDir := filepath.Join(baseDir, "cache", "files")
	_ = os.MkdirAll(cacheDir, 0755)
	return &DriveManager{
		baseDir:       baseDir,
		cacheDir:      cacheDir,
		httpClient:    &http.Client{Timeout: 60 * time.Second},
		outputFolders: make(map[string]string),
	}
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
	b, err := d.fetchQuota(c)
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
	b, err := d.fetchModels(c)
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
	b, err := d.renameDriveFile(c, fileID, newName)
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
	b, err := d.moveDriveModel(c, fileID, strings.TrimSpace(category))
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
	b, err := d.deleteDriveFile(c, fileID)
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
	b, err := d.fetchOutputs(c)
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
	if err := d.downloadDriveFile(c, fileID, dst); err != nil {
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
	info, err := d.fetchTokenInfo(c)
	if err != nil {
		return nil, err
	}
	if info.AccessToken == "" {
		return nil, errors.New("获取 Drive access_token 失败")
	}
	return info, nil
}

type OutputUploadTarget struct {
	AccessToken string `json:"access_token"`
	FolderID    string `json:"folder_id"`
	DrivePath   string `json:"drive_path"`
}

func (d *DriveManager) EnsureOutputTarget(ctx context.Context, subdir string, forceRefresh bool) (*OutputUploadTarget, error) {
	day := time.Now().Format("2006-01-02")
	var cleanParts []string
	for _, p := range strings.Split(strings.ReplaceAll(subdir, "\\", "/"), "/") {
		p = strings.TrimSpace(p)
		if p == "" || p == "." || p == ".." {
			continue
		}
		cleanParts = append(cleanParts, p)
	}
	cleanSub := strings.Join(cleanParts, "/")
	cacheKey := day
	if cleanSub != "" {
		cacheKey = day + "/" + cleanSub
	}

	if !forceRefresh {
		d.mu.RLock()
		fid := d.outputFolders[cacheKey]
		tok := d.accessToken
		exp := d.tokenExpiry
		d.mu.RUnlock()
		if fid != "" && tok != "" && time.Now().Before(exp) {
			return &OutputUploadTarget{
				AccessToken: tok,
				FolderID:    fid,
				DrivePath:   "output/" + cacheKey,
			}, nil
		}
	}

	c, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	out, err := d.ensureOutputFolder(c, day, cleanSub)
	if err != nil {
		return nil, err
	}
	if out.AccessToken == "" || out.FolderID == "" {
		return nil, errors.New("获取 Drive 输出目录失败")
	}
	d.mu.Lock()
	d.outputFolders[cacheKey] = out.FolderID
	d.mu.Unlock()
	return out, nil
}

type WorkflowFileEntry struct {
	ID           string `json:"id"`
	RelPath      string `json:"rel_path"`
	SizeBytes    int64  `json:"size_bytes"`
	ModifiedTime string `json:"modified_time"`
}

type WorkflowListResp struct {
	AccessToken string              `json:"access_token"`
	RootID      string              `json:"root_id"`
	Files       []WorkflowFileEntry `json:"files"`
}

type WorkflowTargetResp struct {
	AccessToken string `json:"access_token"`
	FolderID    string `json:"folder_id"`
	FileID      string `json:"file_id"`
	Name        string `json:"name"`
}

func (d *DriveManager) ListWorkflowsForAgent(ctx context.Context) (*WorkflowListResp, error) {
	c, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	return d.fetchWorkflowsList(c)
}

func (d *DriveManager) WorkflowUploadTarget(ctx context.Context, relPath string) (*WorkflowTargetResp, error) {
	relPath = strings.TrimSpace(strings.ReplaceAll(relPath, "\\", "/"))
	if relPath == "" || strings.Contains(relPath, "..") {
		return nil, errors.New("非法工作流路径")
	}
	c, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	return d.ensureWorkflowTarget(c, relPath)
}

type PluginFileEntry struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	SizeBytes    int64  `json:"size_bytes"`
	ModifiedTime string `json:"modified_time"`
}

type PluginListResp struct {
	AccessToken string            `json:"access_token"`
	RootID      string            `json:"root_id"`
	Files       []PluginFileEntry `json:"files"`
}

func (d *DriveManager) ListPluginsForAgent(ctx context.Context) (*PluginListResp, error) {
	c, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	return d.fetchPluginsList(c)
}

func (d *DriveManager) PluginUploadTarget(ctx context.Context, name string) (*WorkflowTargetResp, error) {
	name = strings.TrimSpace(name)
	if name == "" || strings.ContainsAny(name, `/\`) || strings.Contains(name, "..") || !strings.HasSuffix(strings.ToLower(name), ".zip") {
		return nil, errors.New("非法插件文件名")
	}
	c, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	return d.ensurePluginTarget(c, name)
}

type ModelTargetResp struct {
	AccessToken string `json:"access_token"`
	FolderID    string `json:"folder_id"`
	FileID      string `json:"file_id"`
	Name        string `json:"name"`
	Category    string `json:"category"`
}

func (d *DriveManager) ModelUploadTarget(ctx context.Context, category, filename string) (*ModelTargetResp, error) {
	category = strings.TrimSpace(category)
	filename = strings.TrimSpace(filename)
	if category == "" || filename == "" || strings.ContainsAny(filename, `/\`) || strings.Contains(filename, "..") {
		return nil, errors.New("非法模型路径")
	}
	c, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	return d.ensureModelTarget(c, category, filename)
}

// FindModelFile locates a model's Drive file ID and size by category & filename from Drive cache (refreshing if empty).
func (d *DriveManager) FindModelFile(ctx context.Context, category, filename string) (string, int64, error) {
	raw, err := d.Models(ctx, false)
	if err != nil {
		return "", 0, err
	}
	var grouped map[string][]struct {
		ID        string `json:"id"`
		Name      string `json:"name"`
		SizeBytes int64  `json:"size_bytes"`
	}
	if err := json.Unmarshal(raw, &grouped); err != nil {
		return "", 0, err
	}
	for _, f := range grouped[category] {
		if f.Name == filename {
			return f.ID, f.SizeBytes, nil
		}
	}
	return "", 0, errors.New("主网盘未找到模型: " + category + "/" + filename)
}

type WhisperDriveFile struct {
	ID        string             `json:"id"`
	Name      string             `json:"name"`
	SizeBytes int64              `json:"size_bytes"`
	IsDir     bool               `json:"is_dir,omitempty"`
	Files     []WhisperDriveFile `json:"files,omitempty"`
}

type WhisperAssetsResp struct {
	AccessToken string             `json:"access_token"`
	Models      []WhisperDriveFile `json:"models"`
	Wheels      []WhisperDriveFile `json:"wheels"`
}

func (d *DriveManager) WhisperAssetsForAgent(ctx context.Context) (*WhisperAssetsResp, error) {
	c, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	return d.fetchWhisperAssets(c)
}

type WhisperTargetResp struct {
	AccessToken string `json:"access_token"`
	FolderID    string `json:"folder_id"`
	FileID      string `json:"file_id"`
	Name        string `json:"name"`
	Subdir      string `json:"subdir"`
}

func (d *DriveManager) WhisperUploadTarget(ctx context.Context, subdir, filename string) (*WhisperTargetResp, error) {
	subdir = strings.TrimSpace(subdir)
	filename = strings.TrimSpace(filename)
	if (subdir != "models" && subdir != "wheels") || filename == "" || strings.ContainsAny(filename, `/\`) || strings.Contains(filename, "..") {
		return nil, errors.New("非法 Whisper 网盘路径")
	}
	c, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	return d.ensureWhisperTarget(c, subdir, filename)
}

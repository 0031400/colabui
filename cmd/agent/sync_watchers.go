package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func isOutputMedia(name string) bool {
	lower := strings.ToLower(name)
	if strings.HasPrefix(lower, ".") || strings.HasSuffix(lower, ".part") || strings.HasSuffix(lower, ".tmp") {
		return false
	}
	switch filepath.Ext(lower) {
	case ".png", ".jpg", ".jpeg", ".webp", ".gif", ".mp4", ".webm", ".mov", ".avif", ".wav", ".flac", ".mp3":
		return true
	}
	return false
}

type outputUploadTarget struct {
	AccessToken string `json:"access_token"`
	FolderID    string `json:"folder_id"`
	DrivePath   string `json:"drive_path"`
}

func fetchOutputTarget(subdir string, forceRefresh bool) (*outputUploadTarget, error) {
	body, _ := json.Marshal(map[string]any{"subdir": subdir, "force_refresh": forceRefresh})
	u := fmt.Sprintf("%s/api/agent/output/upload-target?%s", publicURL, authQuery())
	req, err := http.NewRequest("POST", u, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := apiClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("upload-target HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var out outputUploadTarget
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	if out.AccessToken == "" || out.FolderID == "" {
		return nil, errors.New("empty access_token or folder_id")
	}
	return &out, nil
}

func notifyOutputUploaded(drivePath, filename string, sizeBytes int64) {
	body, _ := json.Marshal(map[string]any{
		"drive_path": drivePath,
		"filename":   filename,
		"size_bytes": sizeBytes,
	})
	u := fmt.Sprintf("%s/api/agent/output/uploaded?%s", publicURL, authQuery())
	req, err := http.NewRequest("POST", u, bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	if resp, err := apiClient.Do(req); err == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
}

func uploadFileToDrive(localPath, driveName, subdir string) (string, error) {
	st, err := os.Stat(localPath)
	if err != nil {
		return "", err
	}
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		target, err := fetchOutputTarget(subdir, attempt > 0)
		if err != nil {
			return "", err
		}
		status, err := uploadResumableToDrive(context.Background(), target.AccessToken, target.FolderID, "", driveName, localPath)
		if status == 401 && attempt == 0 {
			lastErr = err
			continue
		}
		if err != nil {
			return "", err
		}
		notifyOutputUploaded(target.DrivePath, driveName, st.Size())
		log.Printf("[output-sync] uploaded %s -> %s/%s (%d bytes)", localPath, target.DrivePath, driveName, st.Size())
		return target.DrivePath + "/" + driveName, nil
	}
	return "", lastErr
}

func scanAndUploadOutputs(force bool) (int, string) {
	outputSyncMu.Lock()
	defer outputSyncMu.Unlock()

	root := "/content/ComfyUI/output"
	if _, err := os.Stat(root); err != nil {
		return 0, ""
	}

	uploadedNow := 0
	var firstErr string
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if !isOutputMedia(d.Name()) {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.Size() <= 0 {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return nil
		}
		sig := outputFileSig{size: info.Size(), modUnix: info.ModTime().UnixNano()}
		if prev, ok := uploadedOutputs[rel]; ok && prev == sig {
			return nil
		}
		if !force {
			prevSeen, hasSeen := seenOutputs[rel]
			seenOutputs[rel] = sig
			if (!hasSeen || prevSeen != sig) && time.Since(info.ModTime()) < 2*time.Second {
				return nil
			}
		}

		subdir := filepath.Dir(rel)
		if subdir == "." {
			subdir = ""
		}
		driveName := fmt.Sprintf("%s_%s_%s", account, sid, filepath.Base(rel))
		if _, err := uploadFileToDrive(p, driveName, subdir); err != nil {
			log.Printf("[output-sync] upload %s failed: %v", rel, err)
			if firstErr == "" {
				firstErr = err.Error()
			}
			return nil
		}
		uploadedOutputs[rel] = sig
		syncedOutputs.Add(1)
		uploadedNow++
		return nil
	})
	return uploadedNow, firstErr
}

func outputWatcherLoop() {
	for {
		time.Sleep(4 * time.Second)
		if !autoSyncOutputs.Load() {
			continue
		}
		scanAndUploadOutputs(false)
	}
}

type workflowListResp struct {
	AccessToken string `json:"access_token"`
	Files       []struct {
		ID        string `json:"id"`
		RelPath   string `json:"rel_path"`
		SizeBytes int64  `json:"size_bytes"`
	} `json:"files"`
}

type workflowTargetResp struct {
	AccessToken string `json:"access_token"`
	FolderID    string `json:"folder_id"`
	FileID      string `json:"file_id"`
	Name        string `json:"name"`
}

func pullWorkflowsFromDrive() (int, error) {
	pulled, _, err := pullWorkflowsSelected(nil, false)
	return pulled, err
}

func pullWorkflowsSelected(selected []string, overwrite bool) (int, int, error) {
	workflowSyncMu.Lock()
	defer workflowSyncMu.Unlock()

	if _, err := os.Stat("/content/ComfyUI"); err != nil {
		return 0, 0, err
	}
	_ = os.MkdirAll(workflowLocalRoot, 0755)

	u := fmt.Sprintf("%s/api/agent/workflows/list?%s", publicURL, authQuery())
	resp, err := apiClient.Get(u)
	if err != nil {
		return 0, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return 0, 0, fmt.Errorf("workflows list HTTP %d", resp.StatusCode)
	}
	var wl workflowListResp
	if err := json.NewDecoder(resp.Body).Decode(&wl); err != nil {
		return 0, 0, err
	}

	filterSet := make(map[string]bool)
	for _, s := range selected {
		c := filepath.Clean(strings.ReplaceAll(strings.TrimSpace(s), "\\", "/"))
		if c != "" && c != "." {
			filterSet[c] = true
		}
	}

	pulled := 0
	skipped := 0
	for _, f := range wl.Files {
		cleanRel := filepath.Clean(strings.ReplaceAll(f.RelPath, "\\", "/"))
		if cleanRel == "." || strings.HasPrefix(cleanRel, "..") || filepath.IsAbs(cleanRel) {
			continue
		}
		if len(filterSet) > 0 && !filterSet[cleanRel] {
			continue
		}
		dst := filepath.Join(workflowLocalRoot, cleanRel)
		if !overwrite {
			if st, err := os.Stat(dst); err == nil && st.Size() == f.SizeBytes && f.SizeBytes > 0 {
				uploadedWorkflows[cleanRel] = outputFileSig{size: st.Size(), modUnix: st.ModTime().UnixNano()}
				skipped++
				continue
			}
		}
		if err := downloadDriveFile(context.Background(), wl.AccessToken, f.ID, dst, f.SizeBytes, nil); err != nil {
			log.Printf("[workflow-sync] pull %s failed: %v", cleanRel, err)
			continue
		}
		if st, err := os.Stat(dst); err == nil {
			uploadedWorkflows[cleanRel] = outputFileSig{size: st.Size(), modUnix: st.ModTime().UnixNano()}
		}
		pulled++
	}
	workflowsPulled.Store(true)
	if pulled > 0 {
		log.Printf("[workflow-sync] pulled %d workflows from Drive (skipped=%d)", pulled, skipped)
	}
	return pulled, skipped, nil
}

func runListWorkflows(cmdID string) {
	files := make([]map[string]any, 0)
	if _, err := os.Stat(workflowLocalRoot); err == nil {
		_ = filepath.WalkDir(workflowLocalRoot, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			name := d.Name()
			if strings.HasPrefix(name, ".") || !strings.HasSuffix(strings.ToLower(name), ".json") {
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return nil
			}
			rel, err := filepath.Rel(workflowLocalRoot, p)
			if err != nil {
				return nil
			}
			files = append(files, map[string]any{
				"rel_path":      filepath.ToSlash(rel),
				"size_bytes":    info.Size(),
				"modified_time": info.ModTime().UTC().Format(time.RFC3339),
			})
			return nil
		})
	}
	postEvent(cmdID, AgentEvent{Type: "done", OK: true, Data: map[string]any{"files": files}})
}

func archiveWorkflowsToDrive(selected []string) (int, error) {
	workflowSyncMu.Lock()
	defer workflowSyncMu.Unlock()

	if _, err := os.Stat(workflowLocalRoot); err != nil {
		return 0, nil
	}
	filterSet := make(map[string]bool)
	for _, s := range selected {
		c := filepath.Clean(strings.ReplaceAll(strings.TrimSpace(s), "\\", "/"))
		if c != "" && c != "." {
			filterSet[c] = true
		}
	}

	archived := 0
	var firstErr error
	_ = filepath.WalkDir(workflowLocalRoot, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		name := d.Name()
		if strings.HasPrefix(name, ".") || !strings.HasSuffix(strings.ToLower(name), ".json") {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.Size() <= 0 {
			return nil
		}
		rel, err := filepath.Rel(workflowLocalRoot, p)
		if err != nil {
			return nil
		}
		cleanRel := filepath.ToSlash(filepath.Clean(rel))
		if len(filterSet) > 0 && !filterSet[cleanRel] {
			return nil
		}
		if err := pushWorkflowToDrive(p, cleanRel); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			return nil
		}
		uploadedWorkflows[cleanRel] = outputFileSig{size: info.Size(), modUnix: info.ModTime().UnixNano()}
		archived++
		return nil
	})
	return archived, firstErr
}

func pushWorkflowToDrive(localPath, relPath string) error {
	body, _ := json.Marshal(map[string]any{"rel_path": relPath})
	u := fmt.Sprintf("%s/api/agent/workflows/upload-target?%s", publicURL, authQuery())
	req, err := http.NewRequest("POST", u, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := apiClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("workflow upload-target HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var wt workflowTargetResp
	if err := json.NewDecoder(resp.Body).Decode(&wt); err != nil {
		return err
	}
	_, err = uploadResumableToDrive(context.Background(), wt.AccessToken, wt.FolderID, wt.FileID, wt.Name, localPath)
	if err == nil {
		log.Printf("[workflow-sync] synced %s (existing=%v)", relPath, wt.FileID != "")
	}
	return err
}

func scanAndPushWorkflows() {
	workflowSyncMu.Lock()
	defer workflowSyncMu.Unlock()

	if _, err := os.Stat(workflowLocalRoot); err != nil {
		return
	}
	_ = filepath.WalkDir(workflowLocalRoot, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		name := d.Name()
		if strings.HasPrefix(name, ".") || !strings.HasSuffix(strings.ToLower(name), ".json") {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.Size() <= 0 {
			return nil
		}
		rel, err := filepath.Rel(workflowLocalRoot, p)
		if err != nil {
			return nil
		}
		sig := outputFileSig{size: info.Size(), modUnix: info.ModTime().UnixNano()}
		if prev, ok := uploadedWorkflows[rel]; ok && prev == sig {
			return nil
		}
		prevSeen, hasSeen := seenWorkflows[rel]
		seenWorkflows[rel] = sig
		if (!hasSeen || prevSeen != sig) && time.Since(info.ModTime()) < time.Second {
			return nil
		}
		if err := pushWorkflowToDrive(p, rel); err != nil {
			log.Printf("[workflow-sync] push %s failed: %v", rel, err)
			return nil
		}
		uploadedWorkflows[rel] = sig
		return nil
	})
}

func workflowWatcherLoop() {
	for {
		time.Sleep(4 * time.Second)
		if _, err := os.Stat("/content/ComfyUI"); err != nil {
			continue
		}
		if !workflowsPulled.Load() {
			_, _ = pullWorkflowsFromDrive()
		}
		scanAndPushWorkflows()
	}
}

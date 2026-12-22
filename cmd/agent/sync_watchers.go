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
	"os/exec"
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

type pluginListResp struct {
	AccessToken string `json:"access_token"`
	Files       []struct {
		ID        string `json:"id"`
		Name      string `json:"name"`
		SizeBytes int64  `json:"size_bytes"`
	} `json:"files"`
}

func runListPlugins(cmdID string) {
	items := make([]map[string]any, 0)
	entries, err := os.ReadDir(pluginLocalRoot)
	if err == nil {
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			name := e.Name()
			if strings.HasPrefix(name, ".") || name == "__pycache__" {
				continue
			}
			dirPath := filepath.Join(pluginLocalRoot, name)
			_, reqErr := os.Stat(filepath.Join(dirPath, "requirements.txt"))
			items = append(items, map[string]any{
				"name":             name,
				"has_requirements": reqErr == nil,
			})
		}
	}
	postEvent(cmdID, AgentEvent{Type: "done", OK: true, Data: map[string]any{"plugins": items}})
}

func pullPluginsFromDrive(ctx context.Context, selected []string, overwrite, installDeps bool) (int, int, error) {
	if _, err := os.Stat("/content/ComfyUI"); err != nil {
		return 0, 0, err
	}
	_ = os.MkdirAll(pluginLocalRoot, 0755)

	u := fmt.Sprintf("%s/api/agent/plugins/list?%s", publicURL, authQuery())
	resp, err := apiClient.Get(u)
	if err != nil {
		return 0, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return 0, 0, fmt.Errorf("plugins list HTTP %d", resp.StatusCode)
	}
	var pl pluginListResp
	if err := json.NewDecoder(resp.Body).Decode(&pl); err != nil {
		return 0, 0, err
	}

	filterSet := make(map[string]bool)
	for _, s := range selected {
		c := strings.TrimSpace(s)
		if c != "" {
			filterSet[c] = true
		}
	}

	pulled := 0
	skipped := 0
	var firstErr error
	for _, f := range pl.Files {
		name := strings.TrimSpace(f.Name)
		if name == "" || strings.ContainsAny(name, `/\`) || strings.Contains(name, "..") || !strings.HasSuffix(strings.ToLower(name), ".zip") {
			continue
		}
		if len(filterSet) > 0 && !filterSet[name] {
			continue
		}
		baseName := strings.TrimSuffix(name, filepath.Ext(name))
		dstDir := filepath.Join(pluginLocalRoot, baseName)
		if !overwrite {
			if st, err := os.Stat(dstDir); err == nil && st.IsDir() {
				skipped++
				continue
			}
		}

		tmpZip := filepath.Join("/tmp", "colabui_plugin_"+name)
		if err := downloadDriveFile(ctx, pl.AccessToken, f.ID, tmpZip, f.SizeBytes, nil); err != nil {
			log.Printf("[plugin-sync] download %s failed: %v", name, err)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}

		// Extract safely: if zip has a single top-level folder, unwrap it into pluginLocalRoot/<folder>; otherwise extract into dstDir.
		pyExtract := `import os, sys, zipfile, shutil
zip_path, root, default_name = sys.argv[1], sys.argv[2], sys.argv[3]
with zipfile.ZipFile(zip_path, 'r') as zf:
    names = [n for n in zf.namelist() if n and not n.startswith('__MACOSX/')]
    tops = {n.split('/')[0] for n in names if '/' in n}
    if len(tops) == 1 and all(n.startswith(next(iter(tops)) + '/') or n == next(iter(tops)) for n in names):
        target_name = next(iter(tops))
        target_dir = os.path.join(root, target_name)
        if os.path.isdir(target_dir):
            shutil.rmtree(target_dir)
        zf.extractall(root)
    else:
        target_dir = os.path.join(root, default_name)
        if os.path.isdir(target_dir):
            shutil.rmtree(target_dir)
        os.makedirs(target_dir, exist_ok=True)
        zf.extractall(target_dir)
print(target_dir)
`
		out, err := exec.CommandContext(ctx, "python3", "-c", pyExtract, tmpZip, pluginLocalRoot, baseName).CombinedOutput()
		_ = os.Remove(tmpZip)
		if err != nil {
			log.Printf("[plugin-sync] extract %s failed: %v (%s)", name, err, string(out))
			if firstErr == nil {
				firstErr = fmt.Errorf("解压 %s 失败: %s", name, strings.TrimSpace(string(out)))
			}
			continue
		}
		extractedDir := strings.TrimSpace(string(out))
		if installDeps && extractedDir != "" {
			reqPath := filepath.Join(extractedDir, "requirements.txt")
			if st, err := os.Stat(reqPath); err == nil && st.Size() > 0 {
				if pOut, pErr := exec.CommandContext(ctx, "pip", "install", "-q", "-r", reqPath).CombinedOutput(); pErr != nil {
					log.Printf("[plugin-sync] pip install for %s failed: %v (%s)", name, pErr, string(pOut))
					if firstErr == nil {
						firstErr = fmt.Errorf("安装 %s 依赖失败: %s", name, strings.TrimSpace(string(pOut)))
					}
				}
			}
		}
		pulled++
		log.Printf("[plugin-sync] pulled and extracted %s -> %s", name, extractedDir)
	}
	return pulled, skipped, firstErr
}

func archivePluginsToDrive(ctx context.Context, selected []string) (int, error) {
	entries, err := os.ReadDir(pluginLocalRoot)
	if err != nil {
		return 0, err
	}
	filterSet := make(map[string]bool)
	for _, s := range selected {
		c := strings.TrimSpace(s)
		if c != "" {
			filterSet[c] = true
		}
	}

	archived := 0
	var firstErr error
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.HasPrefix(name, ".") || name == "__pycache__" {
			continue
		}
		if len(filterSet) > 0 && !filterSet[name] {
			continue
		}
		zipName := name + ".zip"
		tmpZip := filepath.Join("/tmp", "colabui_arch_"+zipName)
		pyZip := `import os, sys, zipfile
root, name, out_zip = sys.argv[1], sys.argv[2], sys.argv[3]
src_dir = os.path.join(root, name)
skip_dirs = {'.git', '__pycache__', 'node_modules', '.venv'}
with zipfile.ZipFile(out_zip, 'w', zipfile.ZIP_DEFLATED) as zf:
    for dp, dns, fns in os.walk(src_dir):
        dns[:] = [d for d in dns if d not in skip_dirs]
        for fn in fns:
            if fn.endswith('.pyc') or fn.endswith('.pyo'):
                continue
            full = os.path.join(dp, fn)
            arc = os.path.relpath(full, root)
            zf.write(full, arc)
`
		if out, err := exec.CommandContext(ctx, "python3", "-c", pyZip, pluginLocalRoot, name, tmpZip).CombinedOutput(); err != nil {
			_ = os.Remove(tmpZip)
			if firstErr == nil {
				firstErr = fmt.Errorf("打包 %s 失败: %s", name, strings.TrimSpace(string(out)))
			}
			continue
		}

		body, _ := json.Marshal(map[string]any{"name": zipName})
		u := fmt.Sprintf("%s/api/agent/plugins/upload-target?%s", publicURL, authQuery())
		req, err := http.NewRequestWithContext(ctx, "POST", u, bytes.NewReader(body))
		if err != nil {
			_ = os.Remove(tmpZip)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := apiClient.Do(req)
		if err != nil {
			_ = os.Remove(tmpZip)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		var wt workflowTargetResp
		decErr := json.NewDecoder(resp.Body).Decode(&wt)
		_ = resp.Body.Close()
		if resp.StatusCode != 200 || decErr != nil {
			_ = os.Remove(tmpZip)
			if firstErr == nil {
				firstErr = fmt.Errorf("plugin upload-target HTTP %d", resp.StatusCode)
			}
			continue
		}
		_, err = uploadResumableToDrive(ctx, wt.AccessToken, wt.FolderID, wt.FileID, wt.Name, tmpZip)
		_ = os.Remove(tmpZip)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		archived++
		log.Printf("[plugin-sync] archived %s -> Drive (%s)", name, zipName)
	}
	return archived, firstErr
}

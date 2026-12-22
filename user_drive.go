package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
)

type UserOutputEntry struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Day          string `json:"day"`
	SizeBytes    int64  `json:"size_bytes"`
	ModifiedTime string `json:"modified_time"`
}

func (h *UserAccountHandler) getUserDriveContext(ctx context.Context, uid int64) (string, *UserStorageSettings, error) {
	if h.db == nil {
		return "", nil, errors.New("MySQL 未启用")
	}
	st, err := h.db.GetUserStorageSettings(ctx, uid)
	if err != nil {
		return "", nil, err
	}
	if st.StorageAccountID == nil || *st.StorageAccountID <= 0 {
		return "", st, errors.New("尚未在「个人设置」中指定个人 Google Drive 存储账号")
	}
	acc, err := h.db.GetGoogleAccountByID(ctx, uid, *st.StorageAccountID)
	if err != nil || !acc.DriveBound {
		return "", st, errors.New("指定的存储账号未授权 Google Drive")
	}
	tok, err := h.refreshDriveAccessToken(ctx, uid, acc)
	if err != nil {
		return "", st, err
	}
	if st.RootFolderID == "" {
		parentID := ""
		for _, seg := range strings.Split(sanitizeDriveSubpath(st.RootFolderPath, "ColabUI"), "/") {
			seg = strings.TrimSpace(seg)
			if seg == "" {
				continue
			}
			fid, err := h.ensureDriveFolder(ctx, tok, parentID, seg)
			if err != nil {
				return "", st, err
			}
			parentID = fid
		}
		st.RootFolderID = parentID
		_ = h.db.SaveUserStorageSettings(ctx, st)
	}
	return tok, st, nil
}

func (h *UserAccountHandler) ensureNestedPath(ctx context.Context, accessToken, baseFolderID, relPath string) (string, error) {
	cur := baseFolderID
	for _, seg := range strings.Split(strings.ReplaceAll(relPath, "\\", "/"), "/") {
		seg = strings.TrimSpace(seg)
		if seg == "" || seg == "." || seg == ".." {
			continue
		}
		fid, err := h.ensureDriveFolder(ctx, accessToken, cur, seg)
		if err != nil {
			return "", err
		}
		cur = fid
	}
	return cur, nil
}

// EnsureUserOutputTarget resolves & ensures <user_root>/<outputs_subpath>/<YYYY-MM-DD>/<subdir> on the user's personal Drive.
func (h *UserAccountHandler) EnsureUserOutputTarget(ctx context.Context, uid int64, subdir string) (*OutputUploadTarget, error) {
	tok, st, err := h.getUserDriveContext(ctx, uid)
	if err != nil {
		return nil, err
	}
	day := time.Now().Format("2006-01-02")
	subPath := sanitizeDriveSubpath(st.OutputsSubpath, "outputs") + "/" + day
	if clean := sanitizeDriveSubpath(subdir, ""); clean != "" {
		subPath += "/" + clean
	}
	fid, err := h.ensureNestedPath(ctx, tok, st.RootFolderID, subPath)
	if err != nil {
		return nil, err
	}
	return &OutputUploadTarget{
		AccessToken: tok,
		FolderID:    fid,
		DrivePath:   st.RootFolderPath + "/" + subPath,
	}, nil
}

type driveAPIFile struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	MimeType     string `json:"mimeType"`
	Size         string `json:"size"`
	ModifiedTime string `json:"modifiedTime"`
}

func (h *UserAccountHandler) listDriveChildren(ctx context.Context, accessToken, folderID string) ([]driveAPIFile, error) {
	q := fmt.Sprintf("'%s' in parents and trashed=false", folderID)
	u := "https://www.googleapis.com/drive/v3/files?pageSize=200&fields=files(id,name,mimeType,size,modifiedTime)&orderBy=modifiedTime%20desc&q=" + url.QueryEscape(q)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	req.Header.Set("Authorization", "Bearer "+accessToken)
	resp, err := h.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("Drive list failed (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	var out struct {
		Files []driveAPIFile `json:"files"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	return out.Files, nil
}

// ListUserOutputs lists personal outputs from <user_root>/<outputs_subpath>/* for GalleryTab.
func (h *UserAccountHandler) ListUserOutputs(ctx context.Context, uid int64) ([]UserOutputEntry, error) {
	tok, st, err := h.getUserDriveContext(ctx, uid)
	if err != nil {
		// Return empty list if user hasn't configured personal Drive yet
		return []UserOutputEntry{}, nil
	}
	outFolderID, err := h.ensureNestedPath(ctx, tok, st.RootFolderID, sanitizeDriveSubpath(st.OutputsSubpath, "outputs"))
	if err != nil {
		return []UserOutputEntry{}, nil
	}
	topItems, err := h.listDriveChildren(ctx, tok, outFolderID)
	if err != nil {
		return nil, err
	}

	results := make([]UserOutputEntry, 0)
	for _, item := range topItems {
		if item.MimeType == "application/vnd.google-apps.folder" {
			subFiles, err := h.listDriveChildren(ctx, tok, item.ID)
			if err != nil {
				continue
			}
			for _, f := range subFiles {
				if f.MimeType == "application/vnd.google-apps.folder" {
					continue
				}
				sz, _ := strconv.ParseInt(f.Size, 10, 64)
				results = append(results, UserOutputEntry{
					ID:           f.ID,
					Name:         f.Name,
					Day:          item.Name,
					SizeBytes:    sz,
					ModifiedTime: f.ModifiedTime,
				})
			}
		} else {
			sz, _ := strconv.ParseInt(item.Size, 10, 64)
			results = append(results, UserOutputEntry{
				ID:           item.ID,
				Name:         item.Name,
				Day:          "root",
				SizeBytes:    sz,
				ModifiedTime: item.ModifiedTime,
			})
		}
		if len(results) >= 120 {
			break
		}
	}
	return results, nil
}

// StreamUserDriveFile proxies a personal Drive file to the authenticated owner.
func (h *UserAccountHandler) StreamUserDriveFile(ctx context.Context, w http.ResponseWriter, uid int64, fileID string) error {
	tok, _, err := h.getUserDriveContext(ctx, uid)
	if err != nil {
		return err
	}
	u := "https://www.googleapis.com/drive/v3/files/" + url.PathEscape(fileID) + "?alt=media"
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := h.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("Drive 文件不可访问 (HTTP %d)", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	w.Header().Set("Cache-Control", "private, max-age=3600")
	_, _ = io.Copy(w, resp.Body)
	return nil
}

// ListUserWorkflows lists custom workflows under <user_root>/<workflows_subpath>.
func (h *UserAccountHandler) ListUserWorkflows(ctx context.Context, uid int64) (*WorkflowListResp, error) {
	tok, st, err := h.getUserDriveContext(ctx, uid)
	if err != nil {
		return &WorkflowListResp{Files: []WorkflowFileEntry{}}, nil
	}
	wfFolderID, err := h.ensureNestedPath(ctx, tok, st.RootFolderID, sanitizeDriveSubpath(st.WorkflowsSubpath, "workflows"))
	if err != nil {
		return &WorkflowListResp{Files: []WorkflowFileEntry{}}, nil
	}

	var files []WorkflowFileEntry
	var walk func(folderID, prefix string, depth int)
	walk = func(folderID, prefix string, depth int) {
		if depth > 4 {
			return
		}
		children, err := h.listDriveChildren(ctx, tok, folderID)
		if err != nil {
			return
		}
		for _, ch := range children {
			rel := ch.Name
			if prefix != "" {
				rel = prefix + "/" + ch.Name
			}
			if ch.MimeType == "application/vnd.google-apps.folder" {
				walk(ch.ID, rel, depth+1)
			} else {
				sz, _ := strconv.ParseInt(ch.Size, 10, 64)
				files = append(files, WorkflowFileEntry{
					ID:           ch.ID,
					RelPath:      rel,
					SizeBytes:    sz,
					ModifiedTime: ch.ModifiedTime,
				})
			}
		}
	}
	walk(wfFolderID, "", 0)
	if files == nil {
		files = []WorkflowFileEntry{}
	}
	return &WorkflowListResp{
		AccessToken: tok,
		RootID:      wfFolderID,
		Files:       files,
	}, nil
}

// UserWorkflowUploadTarget resolves upload target under <user_root>/<workflows_subpath>/<relPath>.
func (h *UserAccountHandler) UserWorkflowUploadTarget(ctx context.Context, uid int64, relPath string) (*WorkflowTargetResp, error) {
	relPath = strings.TrimSpace(strings.ReplaceAll(relPath, "\\", "/"))
	if relPath == "" || strings.Contains(relPath, "..") {
		return nil, errors.New("非法工作流路径")
	}
	tok, st, err := h.getUserDriveContext(ctx, uid)
	if err != nil {
		return nil, err
	}
	wfRootID, err := h.ensureNestedPath(ctx, tok, st.RootFolderID, sanitizeDriveSubpath(st.WorkflowsSubpath, "workflows"))
	if err != nil {
		return nil, err
	}
	dir := path.Dir(relPath)
	name := path.Base(relPath)
	folderID := wfRootID
	if dir != "." && dir != "/" && dir != "" {
		folderID, err = h.ensureNestedPath(ctx, tok, wfRootID, dir)
		if err != nil {
			return nil, err
		}
	}

	// Check if file already exists in folderID so agent updates in place
	existingID := ""
	safeName := strings.ReplaceAll(name, "'", "\\'")
	q := fmt.Sprintf("'%s' in parents and trashed=false and name='%s' and mimeType!='application/vnd.google-apps.folder'", folderID, safeName)
	u := "https://www.googleapis.com/drive/v3/files?fields=files(id)&q=" + url.QueryEscape(q)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	if resp, err := h.httpClient.Do(req); err == nil {
		var listRes struct {
			Files []struct {
				ID string `json:"id"`
			} `json:"files"`
		}
		if resp.StatusCode == http.StatusOK && json.NewDecoder(resp.Body).Decode(&listRes) == nil && len(listRes.Files) > 0 {
			existingID = listRes.Files[0].ID
		}
		_ = resp.Body.Close()
	}

	return &WorkflowTargetResp{
		AccessToken: tok,
		FolderID:    folderID,
		FileID:      existingID,
		Name:        name,
	}, nil
}

func (h *UserAccountHandler) uploadTextToDriveFolder(ctx context.Context, accessToken, folderID, filename, content string) error {
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)

	metaHeader := make(textproto.MIMEHeader)
	metaHeader.Set("Content-Type", "application/json; charset=UTF-8")
	mp, err := mw.CreatePart(metaHeader)
	if err != nil {
		return err
	}
	metaJSON, _ := json.Marshal(map[string]any{
		"name":    filename,
		"parents": []string{folderID},
	})
	_, _ = mp.Write(metaJSON)

	fileHeader := make(textproto.MIMEHeader)
	fileHeader.Set("Content-Type", "text/plain; charset=UTF-8")
	fp, err := mw.CreatePart(fileHeader)
	if err != nil {
		return err
	}
	_, _ = fp.Write([]byte(content))
	_ = mw.Close()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		"https://www.googleapis.com/upload/drive/v3/files?uploadType=multipart&fields=id", &body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Content-Type", "multipart/related; boundary="+mw.Boundary())

	resp, err := h.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return fmt.Errorf("Drive upload failed (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return nil
}

// UploadUserTranscript archives Whisper .txt and .srt transcripts to <user_root>/<transcripts_subpath>/<YYYY-MM-DD>/.
func (h *UserAccountHandler) UploadUserTranscript(ctx context.Context, uid int64, title, txt, srt string) error {
	tok, st, err := h.getUserDriveContext(ctx, uid)
	if err != nil {
		return err
	}
	day := time.Now().Format("2006-01-02")
	subPath := sanitizeDriveSubpath(st.TranscriptsSubpath, "transcripts") + "/" + day
	folderID, err := h.ensureNestedPath(ctx, tok, st.RootFolderID, subPath)
	if err != nil {
		return err
	}
	base := sanitizeWhisperFilename(title)
	if txt != "" {
		if err := h.uploadTextToDriveFolder(ctx, tok, folderID, base+".txt", txt); err != nil {
			return err
		}
	}
	if srt != "" {
		if err := h.uploadTextToDriveFolder(ctx, tok, folderID, base+".srt", srt); err != nil {
			return err
		}
	}
	return nil
}

var userModelCats = []string{
	"checkpoints",
	"diffusion_models",
	"text_encoders",
	"clip_vision",
	"vae",
	"loras",
	"controlnet",
	"upscale_models",
	"embeddings",
	"whisper",
}

func isValidModelCat(cat string) bool {
	for _, c := range userModelCats {
		if c == cat {
			return true
		}
	}
	return false
}

type UserModelEntry struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Category     string `json:"category"`
	SizeBytes    int64  `json:"size_bytes"`
	ModifiedTime string `json:"modified_time"`
	WebViewLink  string `json:"web_view_link"`
}

func (h *UserAccountHandler) ListUserModels(ctx context.Context, uid int64) (map[string][]UserModelEntry, error) {
	result := make(map[string][]UserModelEntry, len(userModelCats))
	for _, cat := range userModelCats {
		result[cat] = []UserModelEntry{}
	}
	tok, st, err := h.getUserDriveContext(ctx, uid)
	if err != nil {
		return result, nil
	}
	modelsRootID, err := h.ensureNestedPath(ctx, tok, st.RootFolderID, sanitizeDriveSubpath(st.ModelsSubpath, "models"))
	if err != nil {
		return result, nil
	}
	topItems, err := h.listDriveChildren(ctx, tok, modelsRootID)
	if err != nil {
		return nil, err
	}
	catIDs := make(map[string]string, len(topItems))
	for _, item := range topItems {
		if item.MimeType == "application/vnd.google-apps.folder" {
			catIDs[item.Name] = item.ID
		}
	}
	for _, cat := range userModelCats {
		cid := catIDs[cat]
		if cid == "" {
			continue
		}
		files, err := h.listDriveChildren(ctx, tok, cid)
		if err != nil {
			continue
		}
		entries := make([]UserModelEntry, 0, len(files))
		for _, f := range files {
			if f.MimeType == "application/vnd.google-apps.folder" {
				if cat != "whisper" {
					continue
				}
				var totalSz int64
				if children, cerr := h.listDriveChildren(ctx, tok, f.ID); cerr == nil {
					for _, c := range children {
						if c.MimeType == "application/vnd.google-apps.folder" {
							continue
						}
						csz, _ := strconv.ParseInt(c.Size, 10, 64)
						totalSz += csz
					}
				}
				entries = append(entries, UserModelEntry{
					ID:           f.ID,
					Name:         f.Name,
					Category:     cat,
					SizeBytes:    totalSz,
					ModifiedTime: f.ModifiedTime,
				})
				continue
			}
			sz, _ := strconv.ParseInt(f.Size, 10, 64)
			entries = append(entries, UserModelEntry{
				ID:           f.ID,
				Name:         f.Name,
				Category:     cat,
				SizeBytes:    sz,
				ModifiedTime: f.ModifiedTime,
			})
		}
		result[cat] = entries
	}
	return result, nil
}

func (h *UserAccountHandler) UserModelUploadTarget(ctx context.Context, uid int64, category, filename string) (*ModelTargetResp, error) {
	category = strings.TrimSpace(category)
	filename = strings.TrimSpace(filename)
	if !isValidModelCat(category) {
		return nil, fmt.Errorf("不支持的模型分类: %s", category)
	}
	if filename == "" || strings.ContainsAny(filename, `/\`) || strings.Contains(filename, "..") {
		return nil, errors.New("非法模型文件名")
	}
	tok, st, err := h.getUserDriveContext(ctx, uid)
	if err != nil {
		return nil, err
	}
	catFolderID, err := h.ensureNestedPath(ctx, tok, st.RootFolderID, sanitizeDriveSubpath(st.ModelsSubpath, "models")+"/"+category)
	if err != nil {
		return nil, err
	}
	existingID := ""
	safeName := strings.ReplaceAll(filename, "'", "\\'")
	q := fmt.Sprintf("'%s' in parents and trashed=false and name='%s' and mimeType!='application/vnd.google-apps.folder'", catFolderID, safeName)
	u := "https://www.googleapis.com/drive/v3/files?fields=files(id)&q=" + url.QueryEscape(q)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	if resp, err := h.httpClient.Do(req); err == nil {
		var listRes struct {
			Files []struct {
				ID string `json:"id"`
			} `json:"files"`
		}
		if resp.StatusCode == http.StatusOK && json.NewDecoder(resp.Body).Decode(&listRes) == nil && len(listRes.Files) > 0 {
			existingID = listRes.Files[0].ID
		}
		_ = resp.Body.Close()
	}
	return &ModelTargetResp{
		AccessToken: tok,
		FolderID:    catFolderID,
		FileID:      existingID,
		Name:        filename,
		Category:    category,
	}, nil
}

func (h *UserAccountHandler) RenameUserModel(ctx context.Context, uid int64, fileID, newName string) error {
	if !validDriveIDRe.MatchString(fileID) {
		return errors.New("非法文件 ID")
	}
	newName = strings.TrimSpace(newName)
	if newName == "" || strings.ContainsAny(newName, `/\`) || strings.Contains(newName, "..") {
		return errors.New("文件名不能为空且不能包含路径字符")
	}
	tok, _, err := h.getUserDriveContext(ctx, uid)
	if err != nil {
		return err
	}
	body, _ := json.Marshal(map[string]any{"name": newName})
	req, _ := http.NewRequestWithContext(ctx, http.MethodPatch, "https://www.googleapis.com/drive/v3/files/"+url.PathEscape(fileID)+"?fields=id,name", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	resp, err := h.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return fmt.Errorf("重命名失败 (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return nil
}

func (h *UserAccountHandler) MoveUserModel(ctx context.Context, uid int64, fileID, targetCat string) error {
	if !validDriveIDRe.MatchString(fileID) {
		return errors.New("非法文件 ID")
	}
	targetCat = strings.TrimSpace(targetCat)
	if !isValidModelCat(targetCat) {
		return fmt.Errorf("不支持的模型分类: %s", targetCat)
	}
	tok, st, err := h.getUserDriveContext(ctx, uid)
	if err != nil {
		return err
	}
	targetID, err := h.ensureNestedPath(ctx, tok, st.RootFolderID, sanitizeDriveSubpath(st.ModelsSubpath, "models")+"/"+targetCat)
	if err != nil {
		return err
	}
	getReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://www.googleapis.com/drive/v3/files/"+url.PathEscape(fileID)+"?fields=parents", nil)
	getReq.Header.Set("Authorization", "Bearer "+tok)
	getResp, err := h.httpClient.Do(getReq)
	if err != nil {
		return err
	}
	var meta struct {
		Parents []string `json:"parents"`
	}
	_ = json.NewDecoder(getResp.Body).Decode(&meta)
	_ = getResp.Body.Close()
	if getResp.StatusCode != http.StatusOK {
		return fmt.Errorf("读取模型父目录失败 (HTTP %d)", getResp.StatusCode)
	}

	u := "https://www.googleapis.com/drive/v3/files/" + url.PathEscape(fileID) +
		"?addParents=" + url.QueryEscape(targetID) +
		"&removeParents=" + url.QueryEscape(strings.Join(meta.Parents, ",")) +
		"&fields=id,name,parents"
	patchReq, _ := http.NewRequestWithContext(ctx, http.MethodPatch, u, bytes.NewReader([]byte("{}")))
	patchReq.Header.Set("Authorization", "Bearer "+tok)
	patchReq.Header.Set("Content-Type", "application/json")
	patchResp, err := h.httpClient.Do(patchReq)
	if err != nil {
		return err
	}
	defer patchResp.Body.Close()
	if patchResp.StatusCode < 200 || patchResp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(patchResp.Body, 2048))
		return fmt.Errorf("移动失败 (HTTP %d): %s", patchResp.StatusCode, strings.TrimSpace(string(b)))
	}
	return nil
}

func (h *UserAccountHandler) DeleteUserModel(ctx context.Context, uid int64, fileID string) error {
	if !validDriveIDRe.MatchString(fileID) {
		return errors.New("非法文件 ID")
	}
	tok, _, err := h.getUserDriveContext(ctx, uid)
	if err != nil {
		return err
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodDelete, "https://www.googleapis.com/drive/v3/files/"+url.PathEscape(fileID), nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := h.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return fmt.Errorf("删除失败 (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return nil
}

type progressCountingReader struct {
	r      io.Reader
	total  int64
	done   int64
	lastAt time.Time
	t0     time.Time
	onLog  func(string)
}

func (p *progressCountingReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	if n > 0 {
		p.done += int64(n)
		if p.onLog != nil && time.Since(p.lastAt) >= 4*time.Second {
			p.lastAt = time.Now()
			dt := time.Since(p.t0).Seconds()
			if dt < 0.1 {
				dt = 0.1
			}
			mbps := (float64(p.done) / (1024 * 1024)) / dt
			if p.total > 0 {
				pct := float64(p.done) * 100.0 / float64(p.total)
				p.onLog(fmt.Sprintf("  传输进度: %.0f%% (%.1f / %.1f MB · %.1f MB/s)", pct, float64(p.done)/(1024*1024), float64(p.total)/(1024*1024), mbps))
			} else {
				p.onLog(fmt.Sprintf("  已传输: %.1f MB (%.1f MB/s)", float64(p.done)/(1024*1024), mbps))
			}
		}
	}
	return n, err
}

func (h *UserAccountHandler) copySingleFileFromMaster(ctx context.Context, masterAccessToken, masterFileID, userAccessToken, dstFolderID, dstExistingID, dstName string, totalBytes int64, onLog func(string)) error {
	streamClient := &http.Client{Timeout: 0}
	srcURL := "https://www.googleapis.com/drive/v3/files/" + url.PathEscape(masterFileID) + "?alt=media"
	srcReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, srcURL, nil)
	srcReq.Header.Set("Authorization", "Bearer "+masterAccessToken)
	srcResp, err := streamClient.Do(srcReq)
	if err != nil {
		return fmt.Errorf("读取内置 Drive 失败: %w", err)
	}
	defer srcResp.Body.Close()
	if srcResp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(srcResp.Body, 1024))
		return fmt.Errorf("读取内置 Drive 失败 (HTTP %d): %s", srcResp.StatusCode, strings.TrimSpace(string(b)))
	}
	if totalBytes <= 0 && srcResp.ContentLength > 0 {
		totalBytes = srcResp.ContentLength
	}

	var initURL, initMethod string
	var metaBytes []byte
	if dstExistingID != "" {
		initMethod = http.MethodPatch
		initURL = "https://www.googleapis.com/upload/drive/v3/files/" + url.PathEscape(dstExistingID) + "?uploadType=resumable"
		metaBytes, _ = json.Marshal(map[string]any{"name": dstName})
	} else {
		initMethod = http.MethodPost
		initURL = "https://www.googleapis.com/upload/drive/v3/files?uploadType=resumable"
		metaBytes, _ = json.Marshal(map[string]any{
			"name":    dstName,
			"parents": []string{dstFolderID},
		})
	}
	initReq, _ := http.NewRequestWithContext(ctx, initMethod, initURL, bytes.NewReader(metaBytes))
	initReq.Header.Set("Authorization", "Bearer "+userAccessToken)
	initReq.Header.Set("Content-Type", "application/json; charset=UTF-8")
	if totalBytes > 0 {
		initReq.Header.Set("X-Upload-Content-Length", strconv.FormatInt(totalBytes, 10))
	}
	initReq.Header.Set("X-Upload-Content-Type", "application/octet-stream")
	initResp, err := h.httpClient.Do(initReq)
	if err != nil {
		return fmt.Errorf("初始化个人 Drive 上传失败: %w", err)
	}
	uploadURL := initResp.Header.Get("Location")
	initBody, _ := io.ReadAll(io.LimitReader(initResp.Body, 1024))
	_ = initResp.Body.Close()
	if initResp.StatusCode < 200 || initResp.StatusCode >= 300 || uploadURL == "" {
		return fmt.Errorf("初始化个人 Drive 上传失败 (HTTP %d): %s", initResp.StatusCode, strings.TrimSpace(string(initBody)))
	}

	cr := &progressCountingReader{
		r:      srcResp.Body,
		total:  totalBytes,
		t0:     time.Now(),
		lastAt: time.Now(),
		onLog:  onLog,
	}
	putReq, _ := http.NewRequestWithContext(ctx, http.MethodPut, uploadURL, cr)
	if totalBytes > 0 {
		putReq.ContentLength = totalBytes
	}
	putReq.Header.Set("Content-Type", "application/octet-stream")
	putResp, err := streamClient.Do(putReq)
	if err != nil {
		return fmt.Errorf("写入个人 Drive 失败: %w", err)
	}
	defer putResp.Body.Close()
	if putResp.StatusCode < 200 || putResp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(putResp.Body, 1024))
		return fmt.Errorf("写入个人 Drive 失败 (HTTP %d): %s", putResp.StatusCode, strings.TrimSpace(string(b)))
	}
	return nil
}

// CopyModelFromMasterDrive streams a model file or uncompressed model folder from built-in Master Drive into the user's personal Drive without touching disk.
func (h *UserAccountHandler) CopyModelFromMasterDrive(ctx context.Context, uid int64, masterAccessToken, masterFileID, category, filename string, totalBytes int64, onLog func(string)) error {
	// Check whether masterFileID is a folder (e.g. uncompressed Whisper model directory)
	metaURL := "https://www.googleapis.com/drive/v3/files/" + url.PathEscape(masterFileID) + "?fields=id,name,mimeType,size"
	metaReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, metaURL, nil)
	metaReq.Header.Set("Authorization", "Bearer "+masterAccessToken)
	metaResp, err := h.httpClient.Do(metaReq)
	if err != nil {
		return fmt.Errorf("读取内置 Drive 元信息失败: %w", err)
	}
	metaBody, _ := io.ReadAll(io.LimitReader(metaResp.Body, 4096))
	_ = metaResp.Body.Close()
	if metaResp.StatusCode != http.StatusOK {
		return fmt.Errorf("读取内置 Drive 元信息失败 (HTTP %d): %s", metaResp.StatusCode, strings.TrimSpace(string(metaBody)))
	}
	var srcMeta struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		MimeType string `json:"mimeType"`
		Size     string `json:"size"`
	}
	if err := json.Unmarshal(metaBody, &srcMeta); err != nil {
		return fmt.Errorf("解析内置 Drive 元信息失败: %w", err)
	}

	if srcMeta.MimeType == "application/vnd.google-apps.folder" {
		// Ensure destination category folder and model subfolder on user's personal Drive
		if !isValidModelCat(category) {
			return fmt.Errorf("不支持的模型分类: %s", category)
		}
		dirName := strings.TrimSpace(filename)
		if dirName == "" {
			dirName = srcMeta.Name
		}
		if dirName == "" || strings.ContainsAny(dirName, `/\`) || strings.Contains(dirName, "..") {
			return errors.New("非法模型目录名")
		}
		userTok, st, err := h.getUserDriveContext(ctx, uid)
		if err != nil {
			return err
		}
		dstDirID, err := h.ensureNestedPath(ctx, userTok, st.RootFolderID, sanitizeDriveSubpath(st.ModelsSubpath, "models")+"/"+category+"/"+dirName)
		if err != nil {
			return err
		}
		// List children of master folder
		q := fmt.Sprintf("'%s' in parents and trashed = false", masterFileID)
		listURL := "https://www.googleapis.com/drive/v3/files?q=" + url.QueryEscape(q) + "&fields=" + url.QueryEscape("files(id,name,mimeType,size)") + "&pageSize=200"
		listReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, listURL, nil)
		listReq.Header.Set("Authorization", "Bearer "+masterAccessToken)
		listResp, err := h.httpClient.Do(listReq)
		if err != nil {
			return fmt.Errorf("列出内置 Drive 目录失败: %w", err)
		}
		listBody, _ := io.ReadAll(io.LimitReader(listResp.Body, 1<<20))
		_ = listResp.Body.Close()
		if listResp.StatusCode != http.StatusOK {
			return fmt.Errorf("列出内置 Drive 目录失败 (HTTP %d): %s", listResp.StatusCode, strings.TrimSpace(string(listBody)))
		}
		var listData struct {
			Files []struct {
				ID       string `json:"id"`
				Name     string `json:"name"`
				MimeType string `json:"mimeType"`
				Size     string `json:"size"`
			} `json:"files"`
		}
		if err := json.Unmarshal(listBody, &listData); err != nil {
			return fmt.Errorf("解析内置 Drive 目录失败: %w", err)
		}
		copied := 0
		for _, f := range listData.Files {
			if f.MimeType == "application/vnd.google-apps.folder" {
				continue
			}
			sz, _ := strconv.ParseInt(f.Size, 10, 64)
			if onLog != nil {
				onLog(fmt.Sprintf("正在复制文件: %s (%d 字节)", f.Name, sz))
			}
			existingID := ""
			safeChild := strings.ReplaceAll(f.Name, "'", "\\'")
			fq := fmt.Sprintf("'%s' in parents and trashed=false and name='%s' and mimeType!='application/vnd.google-apps.folder'", dstDirID, safeChild)
			fu := "https://www.googleapis.com/drive/v3/files?fields=files(id)&q=" + url.QueryEscape(fq)
			freq, _ := http.NewRequestWithContext(ctx, http.MethodGet, fu, nil)
			freq.Header.Set("Authorization", "Bearer "+userTok)
			if fresp, ferr := h.httpClient.Do(freq); ferr == nil {
				var fr struct {
					Files []struct{ ID string `json:"id"` } `json:"files"`
				}
				if fresp.StatusCode == http.StatusOK && json.NewDecoder(fresp.Body).Decode(&fr) == nil && len(fr.Files) > 0 {
					existingID = fr.Files[0].ID
				}
				_ = fresp.Body.Close()
			}
			if err := h.copySingleFileFromMaster(ctx, masterAccessToken, f.ID, userTok, dstDirID, existingID, f.Name, sz, onLog); err != nil {
				return err
			}
			copied++
		}
		if copied == 0 {
			return errors.New("内置 Drive 模型目录为空")
		}
		return nil
	}

	target, err := h.UserModelUploadTarget(ctx, uid, category, filename)
	if err != nil {
		return err
	}
	return h.copySingleFileFromMaster(ctx, masterAccessToken, masterFileID, target.AccessToken, target.FolderID, target.FileID, target.Name, totalBytes, onLog)
}

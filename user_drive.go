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

package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

const driveFolderMIME = "application/vnd.google-apps.folder"

var masterModelCats = []string{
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

func escapeDriveQueryLiteral(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	return strings.ReplaceAll(s, `'`, `\'`)
}

func (d *DriveManager) SetDB(db *DBStore, masterEmail string) {
	d.mu.Lock()
	d.db = db
	d.masterEmail = strings.TrimSpace(masterEmail)
	d.mu.Unlock()
}

func (d *DriveManager) SaveMasterDriveToken(ctx context.Context, email string, tok *ColabToken) error {
	d.mu.RLock()
	db := d.db
	masterEmail := d.masterEmail
	d.mu.RUnlock()
	if db == nil {
		return errors.New("MySQL 未启用")
	}
	if masterEmail == "" {
		return errors.New("未在 config.json 配置 master_google_email")
	}
	if !strings.EqualFold(strings.TrimSpace(email), masterEmail) {
		return fmt.Errorf("授权账号 %s 与 config.json 中的 master_google_email (%s) 不一致", email, masterEmail)
	}
	b, err := json.Marshal(tok)
	if err != nil {
		return err
	}
	enc, err := db.Encrypt(string(b))
	if err != nil {
		return err
	}
	res, err := db.db.ExecContext(ctx,
		`UPDATE google_accounts SET drive_bound=1, drive_token_enc=?, drive_updated_at=NOW() WHERE LOWER(email)=LOWER(?)`,
		enc, masterEmail)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("数据库 google_accounts 中未找到 %s，请先使用该账号登录一次", masterEmail)
	}
	d.mu.Lock()
	d.accessToken = tok.AccessToken
	d.tokenExpiry = tok.Expiry
	d.quotaCache = nil
	d.mu.Unlock()
	return nil
}

func (d *DriveManager) getMasterAccessToken(ctx context.Context) (string, error) {
	d.tokMu.Lock()
	defer d.tokMu.Unlock()

	d.mu.RLock()
	db := d.db
	masterEmail := d.masterEmail
	cachedTok := d.accessToken
	cachedExp := d.tokenExpiry
	d.mu.RUnlock()

	if cachedTok != "" && time.Now().UTC().Add(90*time.Second).Before(cachedExp) {
		return cachedTok, nil
	}
	if db == nil {
		return "", errors.New("MySQL 未启用")
	}
	if masterEmail == "" {
		return "", errors.New("未在 config.json 配置 master_google_email")
	}

	var (
		accID int64
		enc   sql.NullString
		bound bool
	)
	err := db.db.QueryRowContext(ctx,
		`SELECT id, drive_bound, drive_token_enc FROM google_accounts WHERE LOWER(email)=LOWER(?) ORDER BY is_primary DESC, id ASC LIMIT 1`,
		masterEmail).Scan(&accID, &bound, &enc)
	if err != nil {
		return "", fmt.Errorf("数据库未找到管理员谷歌账号 %s: %w", masterEmail, err)
	}
	if !bound || !enc.Valid || enc.String == "" {
		return "", fmt.Errorf("管理员谷歌账号 %s 尚未授权 Google Drive", masterEmail)
	}

	plain, err := db.Decrypt(enc.String)
	if err != nil {
		return "", fmt.Errorf("解密管理员 Drive 凭据失败: %w", err)
	}
	var tok ColabToken
	if err := json.Unmarshal([]byte(plain), &tok); err != nil {
		return "", fmt.Errorf("解析管理员 Drive 凭据失败: %w", err)
	}
	if tok.AccessToken != "" && time.Now().UTC().Add(90*time.Second).Before(tok.Expiry) {
		d.mu.Lock()
		d.accessToken = tok.AccessToken
		d.tokenExpiry = tok.Expiry
		d.mu.Unlock()
		return tok.AccessToken, nil
	}
	if tok.RefreshToken == "" {
		return "", errors.New("管理员 Drive 凭据缺少 refresh_token，请重新授权")
	}

	tokenURI := tok.TokenURI
	if tokenURI == "" {
		tokenURI = colabOAuthTokenURL
	}
	form := url.Values{}
	form.Set("client_id", tok.ClientID)
	form.Set("client_secret", tok.ClientSecret)
	form.Set("refresh_token", tok.RefreshToken)
	form.Set("grant_type", "refresh_token")

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURI, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := d.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("刷新管理员 Drive Token 失败 (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var tr struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &tr); err != nil || tr.AccessToken == "" {
		return "", errors.New("刷新管理员 Drive Token 返回无效内容")
	}
	tok.AccessToken = tr.AccessToken
	if tr.ExpiresIn <= 0 {
		tr.ExpiresIn = 3600
	}
	tok.Expiry = time.Now().UTC().Add(time.Duration(tr.ExpiresIn) * time.Second)
	if nb, mErr := json.Marshal(&tok); mErr == nil {
		if nEnc, eErr := db.Encrypt(string(nb)); eErr == nil {
			_, _ = db.db.ExecContext(ctx,
				`UPDATE google_accounts SET drive_token_enc=?, drive_updated_at=NOW() WHERE id=?`,
				nEnc, accID)
		}
	}
	d.mu.Lock()
	d.accessToken = tok.AccessToken
	d.tokenExpiry = tok.Expiry
	d.mu.Unlock()
	return tok.AccessToken, nil
}

func (d *DriveManager) driveDoJSON(ctx context.Context, accessToken, method, rawURL string, payload any, out any) error {
	var bodyReader io.Reader
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		bodyReader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, bodyReader)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := d.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("Drive API HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	if out != nil && len(b) > 0 {
		return json.Unmarshal(b, out)
	}
	return nil
}

type driveFileItem struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	MimeType     string   `json:"mimeType"`
	Size         string   `json:"size"`
	ModifiedTime string   `json:"modifiedTime"`
	CreatedTime  string   `json:"createdTime"`
	WebViewLink  string   `json:"webViewLink"`
	Parents      []string `json:"parents"`
}

func parseDriveSize(s string) int64 {
	if s == "" {
		return 0
	}
	n, _ := strconv.ParseInt(s, 10, 64)
	return n
}

func (d *DriveManager) driveListFiles(ctx context.Context, accessToken, query, fields, orderBy string, pageSize int) ([]driveFileItem, error) {
	q := url.Values{}
	q.Set("q", query)
	q.Set("fields", "files("+fields+")")
	q.Set("pageSize", strconv.Itoa(pageSize))
	if orderBy != "" {
		q.Set("orderBy", orderBy)
	}
	var res struct {
		Files []driveFileItem `json:"files"`
	}
	if err := d.driveDoJSON(ctx, accessToken, http.MethodGet, "https://www.googleapis.com/drive/v3/files?"+q.Encode(), nil, &res); err != nil {
		return nil, err
	}
	return res.Files, nil
}

func (d *DriveManager) findFolder(ctx context.Context, accessToken, parentID, name string) (string, error) {
	q := fmt.Sprintf("name = '%s' and '%s' in parents and mimeType = '%s' and trashed = false",
		escapeDriveQueryLiteral(name), escapeDriveQueryLiteral(parentID), driveFolderMIME)
	files, err := d.driveListFiles(ctx, accessToken, q, "id,name", "", 5)
	if err != nil {
		return "", err
	}
	if len(files) == 0 {
		return "", nil
	}
	return files[0].ID, nil
}

func (d *DriveManager) ensureFolder(ctx context.Context, accessToken, parentID, name string) (string, error) {
	fid, err := d.findFolder(ctx, accessToken, parentID, name)
	if err != nil {
		return "", err
	}
	if fid != "" {
		return fid, nil
	}
	meta := map[string]any{
		"name":     name,
		"mimeType": driveFolderMIME,
		"parents":  []string{parentID},
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := d.driveDoJSON(ctx, accessToken, http.MethodPost, "https://www.googleapis.com/drive/v3/files?fields=id", meta, &created); err != nil {
		return "", err
	}
	return created.ID, nil
}

func (d *DriveManager) fetchQuota(ctx context.Context) ([]byte, error) {
	tok, err := d.getMasterAccessToken(ctx)
	if err != nil {
		return nil, err
	}
	var about struct {
		User struct {
			EmailAddress string `json:"emailAddress"`
		} `json:"user"`
		StorageQuota struct {
			Usage string `json:"usage"`
			Limit string `json:"limit"`
		} `json:"storageQuota"`
	}
	if err := d.driveDoJSON(ctx, tok, http.MethodGet, "https://www.googleapis.com/drive/v3/about?fields=user(emailAddress,displayName),storageQuota", nil, &about); err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{
		"email":       about.User.EmailAddress,
		"used_bytes":  parseDriveSize(about.StorageQuota.Usage),
		"limit_bytes": parseDriveSize(about.StorageQuota.Limit),
	})
}

func (d *DriveManager) fetchModels(ctx context.Context) ([]byte, error) {
	tok, err := d.getMasterAccessToken(ctx)
	if err != nil {
		return nil, err
	}
	aiID, err := d.findFolder(ctx, tok, "root", "AI_Studio")
	if err != nil {
		return nil, err
	}
	var modelsID string
	if aiID != "" {
		modelsID, err = d.findFolder(ctx, tok, aiID, "models")
		if err != nil {
			return nil, err
		}
	}
	type modelEntry struct {
		ID           string `json:"id"`
		Name         string `json:"name"`
		Category     string `json:"category"`
		SizeBytes    int64  `json:"size_bytes"`
		ModifiedTime string `json:"modified_time"`
		WebViewLink  string `json:"web_view_link"`
	}
	result := make(map[string][]modelEntry)
	if modelsID == "" {
		return json.Marshal(result)
	}

	cats, err := d.driveListFiles(ctx, tok,
		fmt.Sprintf("'%s' in parents and mimeType = '%s' and trashed = false", escapeDriveQueryLiteral(modelsID), driveFolderMIME),
		"id,name", "", 50)
	if err != nil {
		return nil, err
	}
	catMap := make(map[string]string, len(cats))
	for _, c := range cats {
		catMap[c.Name] = c.ID
	}

	for _, cat := range masterModelCats {
		cid := catMap[cat]
		if cid == "" {
			result[cat] = []modelEntry{}
			continue
		}
		files, err := d.driveListFiles(ctx, tok,
			fmt.Sprintf("'%s' in parents and mimeType != '%s' and trashed = false", escapeDriveQueryLiteral(cid), driveFolderMIME),
			"id,name,size,modifiedTime,webViewLink", "", 200)
		if err != nil {
			return nil, err
		}
		sort.Slice(files, func(i, j int) bool {
			return strings.ToLower(files[i].Name) < strings.ToLower(files[j].Name)
		})
		list := make([]modelEntry, 0, len(files))
		for _, f := range files {
			list = append(list, modelEntry{
				ID:           f.ID,
				Name:         f.Name,
				Category:     cat,
				SizeBytes:    parseDriveSize(f.Size),
				ModifiedTime: f.ModifiedTime,
				WebViewLink:  f.WebViewLink,
			})
		}
		result[cat] = list
	}

	// Surface cached Whisper models stored under AI_Studio/whisper/models
	whisperID, _ := d.findFolder(ctx, tok, aiID, "whisper")
	var wModelsID string
	if whisperID != "" {
		wModelsID, _ = d.findFolder(ctx, tok, whisperID, "models")
	}
	if wModelsID != "" {
		seen := make(map[string]bool)
		for _, existing := range result["whisper"] {
			seen[existing.ID] = true
		}
		extra := make([]modelEntry, 0)
		wFiles, err := d.driveListFiles(ctx, tok,
			fmt.Sprintf("'%s' in parents and mimeType != '%s' and trashed = false", escapeDriveQueryLiteral(wModelsID), driveFolderMIME),
			"id,name,size,modifiedTime,webViewLink", "", 200)
		if err == nil {
			sort.Slice(wFiles, func(i, j int) bool {
				return strings.ToLower(wFiles[i].Name) < strings.ToLower(wFiles[j].Name)
			})
			for _, f := range wFiles {
				if seen[f.ID] {
					continue
				}
				seen[f.ID] = true
				extra = append(extra, modelEntry{
					ID:           f.ID,
					Name:         f.Name,
					Category:     "whisper",
					SizeBytes:    parseDriveSize(f.Size),
					ModifiedTime: f.ModifiedTime,
					WebViewLink:  f.WebViewLink,
				})
			}
		}
		wDirs, err := d.driveListFiles(ctx, tok,
			fmt.Sprintf("'%s' in parents and mimeType = '%s' and trashed = false", escapeDriveQueryLiteral(wModelsID), driveFolderMIME),
			"id,name,modifiedTime,webViewLink", "", 50)
		if err == nil {
			sort.Slice(wDirs, func(i, j int) bool {
				return strings.ToLower(wDirs[i].Name) < strings.ToLower(wDirs[j].Name)
			})
			for _, dir := range wDirs {
				if seen[dir.ID] {
					continue
				}
				children, _ := d.driveListFiles(ctx, tok,
					fmt.Sprintf("'%s' in parents and mimeType != '%s' and trashed = false", escapeDriveQueryLiteral(dir.ID), driveFolderMIME),
					"id,size", "", 50)
				var total int64
				for _, ch := range children {
					total += parseDriveSize(ch.Size)
				}
				extra = append(extra, modelEntry{
					ID:           dir.ID,
					Name:         dir.Name,
					Category:     "whisper",
					SizeBytes:    total,
					ModifiedTime: dir.ModifiedTime,
					WebViewLink:  dir.WebViewLink,
				})
			}
		}
		result["whisper"] = append(result["whisper"], extra...)
	}
	return json.Marshal(result)
}

func (d *DriveManager) renameDriveFile(ctx context.Context, fileID, newName string) ([]byte, error) {
	tok, err := d.getMasterAccessToken(ctx)
	if err != nil {
		return nil, err
	}
	var updated driveFileItem
	u := "https://www.googleapis.com/drive/v3/files/" + url.PathEscape(fileID) + "?fields=id,name,size,modifiedTime"
	if err := d.driveDoJSON(ctx, tok, http.MethodPatch, u, map[string]string{"name": newName}, &updated); err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{"ok": true, "file": updated})
}

func (d *DriveManager) moveDriveModel(ctx context.Context, fileID, targetCat string) ([]byte, error) {
	if !isValidModelCat(targetCat) {
		return nil, fmt.Errorf("不支持的模型分类: %s", targetCat)
	}
	tok, err := d.getMasterAccessToken(ctx)
	if err != nil {
		return nil, err
	}
	aiID, err := d.ensureFolder(ctx, tok, "root", "AI_Studio")
	if err != nil {
		return nil, err
	}
	modelsID, err := d.ensureFolder(ctx, tok, aiID, "models")
	if err != nil {
		return nil, err
	}
	targetID, err := d.ensureFolder(ctx, tok, modelsID, targetCat)
	if err != nil {
		return nil, err
	}
	var meta driveFileItem
	if err := d.driveDoJSON(ctx, tok, http.MethodGet, "https://www.googleapis.com/drive/v3/files/"+url.PathEscape(fileID)+"?fields=parents,name", nil, &meta); err != nil {
		return nil, err
	}
	q := url.Values{}
	q.Set("addParents", targetID)
	if len(meta.Parents) > 0 {
		q.Set("removeParents", strings.Join(meta.Parents, ","))
	}
	q.Set("fields", "id,name,parents")
	var updated driveFileItem
	if err := d.driveDoJSON(ctx, tok, http.MethodPatch, "https://www.googleapis.com/drive/v3/files/"+url.PathEscape(fileID)+"?"+q.Encode(), map[string]any{}, &updated); err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{"ok": true, "file": updated, "category": targetCat})
}

func (d *DriveManager) deleteDriveFile(ctx context.Context, fileID string) ([]byte, error) {
	tok, err := d.getMasterAccessToken(ctx)
	if err != nil {
		return nil, err
	}
	if err := d.driveDoJSON(ctx, tok, http.MethodDelete, "https://www.googleapis.com/drive/v3/files/"+url.PathEscape(fileID), nil, nil); err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{"ok": true, "id": fileID})
}

func (d *DriveManager) fetchOutputs(ctx context.Context) ([]byte, error) {
	tok, err := d.getMasterAccessToken(ctx)
	if err != nil {
		return nil, err
	}
	type outItem struct {
		ID          string `json:"id"`
		Day         string `json:"day"`
		Name        string `json:"name"`
		SizeBytes   int64  `json:"size_bytes"`
		MimeType    string `json:"mime_type"`
		CreatedTime string `json:"created_time"`
	}
	items := make([]outItem, 0)
	aiID, err := d.findFolder(ctx, tok, "root", "AI_Studio")
	if err != nil || aiID == "" {
		return json.Marshal(items)
	}
	outID, err := d.findFolder(ctx, tok, aiID, "output")
	if err != nil || outID == "" {
		return json.Marshal(items)
	}
	dayDirs, err := d.driveListFiles(ctx, tok,
		fmt.Sprintf("'%s' in parents and mimeType = '%s' and trashed = false", escapeDriveQueryLiteral(outID), driveFolderMIME),
		"id,name", "name desc", 30)
	if err != nil {
		return nil, err
	}
	var walk func(folderID, label string, depth int)
	walk = func(folderID, label string, depth int) {
		children, err := d.driveListFiles(ctx, tok,
			fmt.Sprintf("'%s' in parents and trashed = false", escapeDriveQueryLiteral(folderID)),
			"id,name,size,mimeType,createdTime", "createdTime desc", 100)
		if err != nil {
			return
		}
		for _, f := range children {
			if f.MimeType == driveFolderMIME {
				if depth < 3 {
					walk(f.ID, label+"/"+f.Name, depth+1)
				}
				continue
			}
			mt := f.MimeType
			if mt == "" {
				mt = "image/png"
			}
			items = append(items, outItem{
				ID:          f.ID,
				Day:         label,
				Name:        f.Name,
				SizeBytes:   parseDriveSize(f.Size),
				MimeType:    mt,
				CreatedTime: f.CreatedTime,
			})
		}
	}
	for _, day := range dayDirs {
		walk(day.ID, day.Name, 1)
	}
	sort.Slice(items, func(i, j int) bool {
		return items[i].CreatedTime > items[j].CreatedTime
	})
	return json.Marshal(items)
}

func (d *DriveManager) downloadDriveFile(ctx context.Context, fileID, dst string) error {
	tok, err := d.getMasterAccessToken(ctx)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://www.googleapis.com/drive/v3/files/"+url.PathEscape(fileID)+"?alt=media", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := d.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("Drive 下载失败 (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	tmp := dst + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(f, resp.Body)
	closeErr := f.Close()
	if copyErr != nil {
		_ = os.Remove(tmp)
		return copyErr
	}
	if closeErr != nil {
		_ = os.Remove(tmp)
		return closeErr
	}
	return os.Rename(tmp, dst)
}

func (d *DriveManager) fetchTokenInfo(ctx context.Context) (*DriveTokenInfo, error) {
	tok, err := d.getMasterAccessToken(ctx)
	if err != nil {
		return nil, err
	}
	info := &DriveTokenInfo{AccessToken: tok}
	if rootID, _ := d.findFolder(ctx, tok, "root", "AI_Studio"); rootID != "" {
		if envID, _ := d.findFolder(ctx, tok, rootID, "env"); envID != "" {
			files, err := d.driveListFiles(ctx, tok,
				fmt.Sprintf("'%s' in parents and trashed = false", escapeDriveQueryLiteral(envID)),
				"id,name,size", "", 20)
			if err == nil {
				for _, f := range files {
					switch f.Name {
					case "comfyui-fixed.zip":
						info.EnvComfyUIID = f.ID
						info.EnvComfyUISize = parseDriveSize(f.Size)
					case "comfyui-wheels.tar.gz":
						info.EnvWheelsID = f.ID
						info.EnvWheelsSize = parseDriveSize(f.Size)
					}
				}
			}
		}
	}
	return info, nil
}

func (d *DriveManager) ensureOutputFolder(ctx context.Context, day, cleanSub string) (*OutputUploadTarget, error) {
	tok, err := d.getMasterAccessToken(ctx)
	if err != nil {
		return nil, err
	}
	aiID, err := d.ensureFolder(ctx, tok, "root", "AI_Studio")
	if err != nil {
		return nil, err
	}
	outID, err := d.ensureFolder(ctx, tok, aiID, "output")
	if err != nil {
		return nil, err
	}
	dName := strings.TrimSpace(day)
	if dName == "" {
		dName = "misc"
	}
	curID, err := d.ensureFolder(ctx, tok, outID, dName)
	if err != nil {
		return nil, err
	}
	relParts := []string{dName}
	for _, part := range strings.Split(strings.ReplaceAll(cleanSub, "\\", "/"), "/") {
		p := strings.TrimSpace(part)
		if p == "" || p == "." || p == ".." {
			continue
		}
		curID, err = d.ensureFolder(ctx, tok, curID, p)
		if err != nil {
			return nil, err
		}
		relParts = append(relParts, p)
	}
	return &OutputUploadTarget{
		AccessToken: tok,
		FolderID:    curID,
		DrivePath:   "output/" + strings.Join(relParts, "/"),
	}, nil
}

func (d *DriveManager) fetchWorkflowsList(ctx context.Context) (*WorkflowListResp, error) {
	tok, err := d.getMasterAccessToken(ctx)
	if err != nil {
		return nil, err
	}
	aiID, err := d.ensureFolder(ctx, tok, "root", "AI_Studio")
	if err != nil {
		return nil, err
	}
	wfID, err := d.ensureFolder(ctx, tok, aiID, "workflows")
	if err != nil {
		return nil, err
	}
	items := make([]WorkflowFileEntry, 0)
	var walk func(fid, prefix string, depth int)
	walk = func(fid, prefix string, depth int) {
		children, err := d.driveListFiles(ctx, tok,
			fmt.Sprintf("'%s' in parents and trashed = false", escapeDriveQueryLiteral(fid)),
			"id,name,size,mimeType,modifiedTime", "", 200)
		if err != nil {
			return
		}
		for _, f := range children {
			if f.Name == "" || strings.HasPrefix(f.Name, ".") {
				continue
			}
			rel := f.Name
			if prefix != "" {
				rel = prefix + "/" + f.Name
			}
			if f.MimeType == driveFolderMIME {
				if depth < 4 {
					walk(f.ID, rel, depth+1)
				}
				continue
			}
			if strings.HasSuffix(strings.ToLower(f.Name), ".json") {
				items = append(items, WorkflowFileEntry{
					ID:           f.ID,
					RelPath:      rel,
					SizeBytes:    parseDriveSize(f.Size),
					ModifiedTime: f.ModifiedTime,
				})
			}
		}
	}
	walk(wfID, "", 1)
	return &WorkflowListResp{
		AccessToken: tok,
		RootID:      wfID,
		Files:       items,
	}, nil
}

func (d *DriveManager) ensureWorkflowTarget(ctx context.Context, relPath string) (*WorkflowTargetResp, error) {
	tok, err := d.getMasterAccessToken(ctx)
	if err != nil {
		return nil, err
	}
	aiID, err := d.ensureFolder(ctx, tok, "root", "AI_Studio")
	if err != nil {
		return nil, err
	}
	curID, err := d.ensureFolder(ctx, tok, aiID, "workflows")
	if err != nil {
		return nil, err
	}
	parts := make([]string, 0)
	for _, p := range strings.Split(strings.ReplaceAll(relPath, "\\", "/"), "/") {
		p = strings.TrimSpace(p)
		if p != "" && p != "." && p != ".." {
			parts = append(parts, p)
		}
	}
	if len(parts) == 0 {
		return nil, errors.New("非法工作流路径")
	}
	fname := parts[len(parts)-1]
	for _, seg := range parts[:len(parts)-1] {
		curID, err = d.ensureFolder(ctx, tok, curID, seg)
		if err != nil {
			return nil, err
		}
	}
	existing, _ := d.driveListFiles(ctx, tok,
		fmt.Sprintf("name = '%s' and '%s' in parents and mimeType != '%s' and trashed = false",
			escapeDriveQueryLiteral(fname), escapeDriveQueryLiteral(curID), driveFolderMIME),
		"id,name", "", 5)
	fileID := ""
	if len(existing) > 0 {
		fileID = existing[0].ID
	}
	return &WorkflowTargetResp{
		AccessToken: tok,
		FolderID:    curID,
		FileID:      fileID,
		Name:        fname,
	}, nil
}

func (d *DriveManager) fetchPluginsList(ctx context.Context) (*PluginListResp, error) {
	tok, err := d.getMasterAccessToken(ctx)
	if err != nil {
		return nil, err
	}
	aiID, err := d.ensureFolder(ctx, tok, "root", "AI_Studio")
	if err != nil {
		return nil, err
	}
	plID, err := d.ensureFolder(ctx, tok, aiID, "custom_nodes")
	if err != nil {
		return nil, err
	}
	children, err := d.driveListFiles(ctx, tok,
		fmt.Sprintf("'%s' in parents and mimeType != '%s' and trashed = false", escapeDriveQueryLiteral(plID), driveFolderMIME),
		"id,name,size,modifiedTime", "", 200)
	if err != nil {
		return nil, err
	}
	sort.Slice(children, func(i, j int) bool {
		return strings.ToLower(children[i].Name) < strings.ToLower(children[j].Name)
	})
	items := make([]PluginFileEntry, 0, len(children))
	for _, f := range children {
		if f.Name == "" || strings.HasPrefix(f.Name, ".") || !strings.HasSuffix(strings.ToLower(f.Name), ".zip") {
			continue
		}
		items = append(items, PluginFileEntry{
			ID:           f.ID,
			Name:         f.Name,
			SizeBytes:    parseDriveSize(f.Size),
			ModifiedTime: f.ModifiedTime,
		})
	}
	return &PluginListResp{
		AccessToken: tok,
		RootID:      plID,
		Files:       items,
	}, nil
}

func (d *DriveManager) ensurePluginTarget(ctx context.Context, fname string) (*WorkflowTargetResp, error) {
	tok, err := d.getMasterAccessToken(ctx)
	if err != nil {
		return nil, err
	}
	aiID, err := d.ensureFolder(ctx, tok, "root", "AI_Studio")
	if err != nil {
		return nil, err
	}
	plID, err := d.ensureFolder(ctx, tok, aiID, "custom_nodes")
	if err != nil {
		return nil, err
	}
	existing, _ := d.driveListFiles(ctx, tok,
		fmt.Sprintf("name = '%s' and '%s' in parents and mimeType != '%s' and trashed = false",
			escapeDriveQueryLiteral(fname), escapeDriveQueryLiteral(plID), driveFolderMIME),
		"id,name", "", 5)
	fileID := ""
	if len(existing) > 0 {
		fileID = existing[0].ID
	}
	return &WorkflowTargetResp{
		AccessToken: tok,
		FolderID:    plID,
		FileID:      fileID,
		Name:        fname,
	}, nil
}

func (d *DriveManager) ensureModelTarget(ctx context.Context, category, fname string) (*ModelTargetResp, error) {
	if !isValidModelCat(category) {
		return nil, fmt.Errorf("不支持的模型分类: %s", category)
	}
	tok, err := d.getMasterAccessToken(ctx)
	if err != nil {
		return nil, err
	}
	aiID, err := d.ensureFolder(ctx, tok, "root", "AI_Studio")
	if err != nil {
		return nil, err
	}
	modelsID, err := d.ensureFolder(ctx, tok, aiID, "models")
	if err != nil {
		return nil, err
	}
	catID, err := d.ensureFolder(ctx, tok, modelsID, category)
	if err != nil {
		return nil, err
	}
	existing, _ := d.driveListFiles(ctx, tok,
		fmt.Sprintf("name = '%s' and '%s' in parents and mimeType != '%s' and trashed = false",
			escapeDriveQueryLiteral(fname), escapeDriveQueryLiteral(catID), driveFolderMIME),
		"id,name", "", 5)
	fileID := ""
	if len(existing) > 0 {
		fileID = existing[0].ID
	}
	return &ModelTargetResp{
		AccessToken: tok,
		FolderID:    catID,
		FileID:      fileID,
		Name:        fname,
		Category:    category,
	}, nil
}

func (d *DriveManager) fetchWhisperAssets(ctx context.Context) (*WhisperAssetsResp, error) {
	tok, err := d.getMasterAccessToken(ctx)
	if err != nil {
		return nil, err
	}
	res := &WhisperAssetsResp{
		AccessToken: tok,
		Models:      []WhisperDriveFile{},
		Wheels:      []WhisperDriveFile{},
	}
	rootID, _ := d.findFolder(ctx, tok, "root", "AI_Studio")
	if rootID == "" {
		return res, nil
	}
	whisperID, _ := d.findFolder(ctx, tok, rootID, "whisper")
	if whisperID == "" {
		return res, nil
	}
	for _, sub := range []string{"models", "wheels"} {
		sid, _ := d.findFolder(ctx, tok, whisperID, sub)
		if sid == "" {
			continue
		}
		files, err := d.driveListFiles(ctx, tok,
			fmt.Sprintf("'%s' in parents and trashed = false", escapeDriveQueryLiteral(sid)),
			"id,name,size,mimeType", "", 100)
		if err != nil {
			continue
		}
		entries := make([]WhisperDriveFile, 0, len(files))
		for _, f := range files {
			if f.MimeType == driveFolderMIME {
				children, _ := d.driveListFiles(ctx, tok,
					fmt.Sprintf("'%s' in parents and mimeType != '%s' and trashed = false", escapeDriveQueryLiteral(f.ID), driveFolderMIME),
					"id,name,size", "", 50)
				var total int64
				subFiles := make([]WhisperDriveFile, 0, len(children))
				for _, ch := range children {
					sz := parseDriveSize(ch.Size)
					total += sz
					subFiles = append(subFiles, WhisperDriveFile{
						ID:        ch.ID,
						Name:      ch.Name,
						SizeBytes: sz,
					})
				}
				entries = append(entries, WhisperDriveFile{
					ID:        f.ID,
					Name:      f.Name,
					SizeBytes: total,
					IsDir:     true,
					Files:     subFiles,
				})
			} else {
				entries = append(entries, WhisperDriveFile{
					ID:        f.ID,
					Name:      f.Name,
					SizeBytes: parseDriveSize(f.Size),
				})
			}
		}
		if sub == "models" {
			res.Models = entries
		} else {
			res.Wheels = entries
		}
	}
	return res, nil
}

func (d *DriveManager) ensureWhisperTarget(ctx context.Context, subdir, filename string) (*WhisperTargetResp, error) {
	tok, err := d.getMasterAccessToken(ctx)
	if err != nil {
		return nil, err
	}
	rootID, err := d.ensureFolder(ctx, tok, "root", "AI_Studio")
	if err != nil {
		return nil, err
	}
	whisperID, err := d.ensureFolder(ctx, tok, rootID, "whisper")
	if err != nil {
		return nil, err
	}
	subID, err := d.ensureFolder(ctx, tok, whisperID, subdir)
	if err != nil {
		return nil, err
	}
	parts := make([]string, 0)
	for _, seg := range strings.Split(strings.ReplaceAll(strings.TrimSpace(filename), "\\", "/"), "/") {
		seg = strings.TrimSpace(seg)
		if seg != "" && seg != "." && seg != ".." {
			parts = append(parts, seg)
		}
	}
	if len(parts) == 0 {
		return nil, errors.New("Invalid whisper filename")
	}
	targetFolderID := subID
	if len(parts) >= 2 {
		targetFolderID, err = d.ensureFolder(ctx, tok, subID, parts[len(parts)-2])
		if err != nil {
			return nil, err
		}
	}
	safeName := parts[len(parts)-1]
	existing, _ := d.driveListFiles(ctx, tok,
		fmt.Sprintf("'%s' in parents and name = '%s' and trashed = false",
			escapeDriveQueryLiteral(targetFolderID), escapeDriveQueryLiteral(safeName)),
		"id,name", "", 5)
	fileID := ""
	if len(existing) > 0 {
		fileID = existing[0].ID
	}
	return &WhisperTargetResp{
		AccessToken: tok,
		FolderID:    targetFolderID,
		FileID:      fileID,
		Name:        safeName,
		Subdir:      subdir,
	}, nil
}

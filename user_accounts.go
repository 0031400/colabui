package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const googleDriveBindScopes = "openid https://www.googleapis.com/auth/userinfo.email https://www.googleapis.com/auth/drive.file"

type pendingUserColabBind struct {
	ownerID   int64
	alias     string
	verifier  string
	createdAt time.Time
}

type UserAccountHandler struct {
	auth       *AuthManager
	db         *DBStore
	googleAuth *GoogleAuthHandler
	httpClient *http.Client

	mu           sync.Mutex
	pendingColab map[string]*pendingUserColabBind // key: fmt.Sprintf("%d:%s", uid, alias)
}

func NewUserAccountHandler(auth *AuthManager, db *DBStore, googleAuth *GoogleAuthHandler) *UserAccountHandler {
	return &UserAccountHandler{
		auth:         auth,
		db:           db,
		googleAuth:   googleAuth,
		httpClient:   &http.Client{Timeout: 25 * time.Second},
		pendingColab: make(map[string]*pendingUserColabBind),
	}
}

func (h *UserAccountHandler) requireGoogleUser(w http.ResponseWriter, r *http.Request) (*UserRecord, bool) {
	w.Header().Set("Cache-Control", "no-store")
	if h.db == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "MySQL 未启用"})
		return nil, false
	}
	u, ok := h.auth.CurrentGoogleUser(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "请先使用 Google 账号登录"})
		return nil, false
	}
	return u, true
}

func (h *UserAccountHandler) HandleList(w http.ResponseWriter, r *http.Request) {
	u, ok := h.requireGoogleUser(w, r)
	if !ok {
		return
	}
	accs, err := h.db.ListGoogleAccountsByOwner(r.Context(), u.ID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if accs == nil {
		accs = []GoogleAccountRecord{}
	}
	storage, err := h.db.GetUserStorageSettings(r.Context(), u.ID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"user":     u,
		"accounts": accs,
		"storage":  storage,
	})
}

func (h *UserAccountHandler) HandleStartColabBind(w http.ResponseWriter, r *http.Request) {
	u, ok := h.requireGoogleUser(w, r)
	if !ok {
		return
	}
	var req struct {
		Alias string `json:"alias"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "参数错误"})
		return
	}
	alias := strings.TrimSpace(req.Alias)
	if alias == "" {
		alias = "auto"
	}
	if !validAccNameRe.MatchString(alias) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "别名仅允许 1-32 位字母、数字、下划线或短横线"})
		return
	}

	verifier := randomURLSafe(48)
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	q := url.Values{}
	q.Set("response_type", "code")
	q.Set("client_id", colabOAuthClientID)
	q.Set("redirect_uri", colabOAuthRedirectURI)
	q.Set("scope", colabOAuthMinScopes)
	q.Set("state", randomURLSafe(16))
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
	q.Set("access_type", "offline")
	q.Set("prompt", "consent select_account")
	q.Set("token_usage", "remote")

	key := fmt.Sprintf("%d:%s", u.ID, alias)
	h.mu.Lock()
	h.pendingColab[key] = &pendingUserColabBind{
		ownerID:   u.ID,
		alias:     alias,
		verifier:  verifier,
		createdAt: time.Now(),
	}
	h.mu.Unlock()

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":    true,
		"alias": alias,
		"url":   colabOAuthAuthURL + "?" + q.Encode(),
	})
}

func (h *UserAccountHandler) HandleCompleteColabBind(w http.ResponseWriter, r *http.Request) {
	u, ok := h.requireGoogleUser(w, r)
	if !ok {
		return
	}
	var req struct {
		Alias string `json:"alias"`
		Code  string `json:"code"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "参数错误"})
		return
	}
	alias := strings.TrimSpace(req.Alias)
	code := strings.TrimSpace(req.Code)
	if alias == "" || code == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "别名和授权码均不能为空"})
		return
	}

	key := fmt.Sprintf("%d:%s", u.ID, alias)
	h.mu.Lock()
	pend, exists := h.pendingColab[key]
	if exists {
		delete(h.pendingColab, key)
	}
	h.mu.Unlock()
	if !exists || time.Since(pend.createdAt) > 15*time.Minute {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "授权会话已过期，请重新获取授权链接"})
		return
	}

	form := url.Values{}
	form.Set("code", code)
	form.Set("client_id", colabOAuthClientID)
	form.Set("client_secret", colabOAuthClientSecret)
	form.Set("redirect_uri", colabOAuthRedirectURI)
	form.Set("code_verifier", pend.verifier)
	form.Set("grant_type", "authorization_code")

	tokReq, _ := http.NewRequestWithContext(r.Context(), http.MethodPost, colabOAuthTokenURL, strings.NewReader(form.Encode()))
	tokReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := h.httpClient.Do(tokReq)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "连接 Google 失败: " + err.Error()})
		return
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": fmt.Sprintf("换取 Token 失败 (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(body)))})
		return
	}

	var tokResp struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int    `json:"expires_in"`
		Scope        string `json:"scope"`
		IDToken      string `json:"id_token"`
	}
	if err := json.Unmarshal(body, &tokResp); err != nil || tokResp.AccessToken == "" || tokResp.RefreshToken == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "未获取到有效 refresh_token，请重试"})
		return
	}

	email, sub := parseIDTokenClaims(tokResp.IDToken)
	if sub == "" || email == "" {
		uReq, _ := http.NewRequestWithContext(r.Context(), http.MethodGet, colabOAuthUserInfoURL, nil)
		uReq.Header.Set("Authorization", "Bearer "+tokResp.AccessToken)
		if uResp, uErr := h.httpClient.Do(uReq); uErr == nil {
			var info struct {
				Sub   string `json:"sub"`
				Email string `json:"email"`
			}
			_ = json.NewDecoder(uResp.Body).Decode(&info)
			_ = uResp.Body.Close()
			if sub == "" {
				sub = info.Sub
			}
			if email == "" {
				email = info.Email
			}
		}
	}
	if sub == "" || email == "" {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "无法解析该 Google 账号身份 (sub/email)"})
		return
	}

	tokJSON, _ := json.Marshal(ColabToken{
		AccessToken:  tokResp.AccessToken,
		RefreshToken: tokResp.RefreshToken,
		TokenURI:     colabOAuthTokenURL,
		ClientID:     colabOAuthClientID,
		ClientSecret: colabOAuthClientSecret,
		Scopes:       strings.Fields(tokResp.Scope),
		Expiry:       time.Now().UTC().Add(time.Duration(tokResp.ExpiresIn) * time.Second),
		Email:        email,
		Sub:          sub,
	})
	enc, err := h.db.Encrypt(string(tokJSON))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "加密 Token 失败"})
		return
	}

	rec, err := h.db.UpsertBoundGoogleAccount(r.Context(), u.ID, sub, email, alias, "colab", enc)
	if err != nil {
		if errors.Is(err, ErrAccountAlreadyBound) {
			h.googleAuth.revokeToken(r.Context(), tokResp.RefreshToken)
			writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "account": rec})
}

func (h *UserAccountHandler) HandleUnbind(w http.ResponseWriter, r *http.Request) {
	u, ok := h.requireGoogleUser(w, r)
	if !ok {
		return
	}
	accID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || accID <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "无效账号 ID"})
		return
	}
	kind := r.PathValue("kind")
	if kind != "colab" && kind != "drive" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "无效解绑类型"})
		return
	}

	acc, err := h.db.GetGoogleAccountByID(r.Context(), u.ID, accID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "未找到该关联账号"})
		return
	}

	enc := acc.ColabTokenEnc
	if kind == "drive" {
		enc = acc.DriveTokenEnc
	}
	if enc != "" {
		if plain, decErr := h.db.Decrypt(enc); decErr == nil {
			var tok struct {
				RefreshToken string `json:"refresh_token"`
				AccessToken  string `json:"access_token"`
			}
			if json.Unmarshal([]byte(plain), &tok) == nil {
				if tok.RefreshToken != "" {
					h.googleAuth.revokeToken(r.Context(), tok.RefreshToken)
				} else if tok.AccessToken != "" {
					h.googleAuth.revokeToken(r.Context(), tok.AccessToken)
				}
			}
		}
	}

	if err := h.db.ClearAccountBinding(r.Context(), u.ID, accID, kind); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (h *UserAccountHandler) HandleDeleteSubAccount(w http.ResponseWriter, r *http.Request) {
	u, ok := h.requireGoogleUser(w, r)
	if !ok {
		return
	}
	accID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || accID <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "无效账号 ID"})
		return
	}
	acc, err := h.db.GetGoogleAccountByID(r.Context(), u.ID, accID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "未找到该关联账号"})
		return
	}
	if acc.IsPrimary {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "主登录账号不能作为小号删除"})
		return
	}

	for _, enc := range []string{acc.ColabTokenEnc, acc.DriveTokenEnc} {
		if enc == "" {
			continue
		}
		if plain, decErr := h.db.Decrypt(enc); decErr == nil {
			var tok struct {
				RefreshToken string `json:"refresh_token"`
				AccessToken  string `json:"access_token"`
			}
			if json.Unmarshal([]byte(plain), &tok) == nil {
				if tok.RefreshToken != "" {
					h.googleAuth.revokeToken(r.Context(), tok.RefreshToken)
				} else if tok.AccessToken != "" {
					h.googleAuth.revokeToken(r.Context(), tok.AccessToken)
				}
			}
		}
	}

	if err := h.db.DeleteSubAccount(r.Context(), u.ID, accID); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"message": "已撤销该小号的 Google 授权并移除绑定，该账号现可恢复独立登录",
	})
}

func sanitizeDriveSubpath(p, def string) string {
	p = strings.TrimSpace(strings.Trim(p, "/"))
	if p == "" || strings.Contains(p, "..") {
		return def
	}
	return p
}

func (h *UserAccountHandler) refreshDriveAccessToken(ctx context.Context, ownerID int64, acc *GoogleAccountRecord) (string, error) {
	if acc.DriveTokenEnc == "" {
		return "", errors.New("该账号尚未授权 Google Drive")
	}
	plain, err := h.db.Decrypt(acc.DriveTokenEnc)
	if err != nil {
		return "", errors.New("解密 Drive 凭据失败")
	}
	var tok ColabToken
	if err := json.Unmarshal([]byte(plain), &tok); err != nil {
		return "", errors.New("解析 Drive 凭据失败")
	}
	if tok.AccessToken != "" && time.Now().UTC().Add(90*time.Second).Before(tok.Expiry) {
		return tok.AccessToken, nil
	}
	if tok.RefreshToken == "" {
		return "", errors.New("Drive 凭据缺少 refresh_token，请重新授权")
	}
	cfg := h.auth.Config()
	form := url.Values{}
	form.Set("client_id", strings.TrimSpace(cfg.GoogleClientID))
	form.Set("client_secret", strings.TrimSpace(cfg.GoogleClientSecret))
	form.Set("refresh_token", tok.RefreshToken)
	form.Set("grant_type", "refresh_token")

	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, colabOAuthTokenURL, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := h.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("刷新 Drive Token 失败 (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var ref struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &ref); err != nil || ref.AccessToken == "" {
		return "", errors.New("刷新 Drive Token 返回无效")
	}
	tok.AccessToken = ref.AccessToken
	tok.Expiry = time.Now().UTC().Add(time.Duration(ref.ExpiresIn) * time.Second)
	if updatedJSON, err := json.Marshal(tok); err == nil {
		if enc, err := h.db.Encrypt(string(updatedJSON)); err == nil {
			_, _ = h.db.UpsertBoundGoogleAccount(ctx, ownerID, acc.GoogleSub, acc.Email, acc.Alias, "drive", enc)
		}
	}
	return tok.AccessToken, nil
}

func (h *UserAccountHandler) ensureDriveFolder(ctx context.Context, accessToken, parentID, name string) (string, error) {
	safeName := strings.ReplaceAll(name, "'", "\\'")
	q := fmt.Sprintf("mimeType='application/vnd.google-apps.folder' and trashed=false and name='%s'", safeName)
	if parentID != "" {
		q += fmt.Sprintf(" and '%s' in parents", parentID)
	}
	listURL := "https://www.googleapis.com/drive/v3/files?fields=files(id,name)&q=" + url.QueryEscape(q)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, listURL, nil)
	req.Header.Set("Authorization", "Bearer "+accessToken)
	resp, err := h.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var listRes struct {
		Files []struct {
			ID string `json:"id"`
		} `json:"files"`
	}
	if resp.StatusCode == http.StatusOK && json.NewDecoder(resp.Body).Decode(&listRes) == nil && len(listRes.Files) > 0 {
		return listRes.Files[0].ID, nil
	}

	meta := map[string]any{
		"name":     name,
		"mimeType": "application/vnd.google-apps.folder",
	}
	if parentID != "" {
		meta["parents"] = []string{parentID}
	}
	metaBytes, _ := json.Marshal(meta)
	cReq, _ := http.NewRequestWithContext(ctx, http.MethodPost, "https://www.googleapis.com/drive/v3/files?fields=id", bytes.NewReader(metaBytes))
	cReq.Header.Set("Authorization", "Bearer "+accessToken)
	cReq.Header.Set("Content-Type", "application/json")
	cResp, err := h.httpClient.Do(cReq)
	if err != nil {
		return "", err
	}
	defer cResp.Body.Close()
	cBody, _ := io.ReadAll(io.LimitReader(cResp.Body, 1<<20))
	if cResp.StatusCode < 200 || cResp.StatusCode >= 300 {
		return "", fmt.Errorf("创建 Drive 目录失败 (HTTP %d): %s", cResp.StatusCode, strings.TrimSpace(string(cBody)))
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(cBody, &created); err != nil || created.ID == "" {
		return "", errors.New("创建 Drive 目录未返回 ID")
	}
	return created.ID, nil
}

func (h *UserAccountHandler) HandleSaveStorage(w http.ResponseWriter, r *http.Request) {
	u, ok := h.requireGoogleUser(w, r)
	if !ok {
		return
	}
	var req struct {
		StorageAccountID   *int64 `json:"storage_account_id"`
		RootFolderPath     string `json:"root_folder_path"`
		ModelsSubpath      string `json:"models_subpath"`
		OutputsSubpath     string `json:"outputs_subpath"`
		WorkflowsSubpath   string `json:"workflows_subpath"`
		TranscriptsSubpath string `json:"transcripts_subpath"`
		AutoSyncOutputs    bool   `json:"auto_sync_outputs"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "参数错误"})
		return
	}

	rootPath := sanitizeDriveSubpath(req.RootFolderPath, "ColabUI")
	modelsSub := sanitizeDriveSubpath(req.ModelsSubpath, "models")
	outSub := sanitizeDriveSubpath(req.OutputsSubpath, "outputs")
	wfSub := sanitizeDriveSubpath(req.WorkflowsSubpath, "workflows")
	trSub := sanitizeDriveSubpath(req.TranscriptsSubpath, "transcripts")

	rootFolderID := ""
	if req.StorageAccountID != nil && *req.StorageAccountID > 0 {
		acc, err := h.db.GetGoogleAccountByID(r.Context(), u.ID, *req.StorageAccountID)
		if err != nil || !acc.DriveBound {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "所选存储账号不存在或尚未授权 Google Drive"})
			return
		}
		accessTok, err := h.refreshDriveAccessToken(r.Context(), u.ID, acc)
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
			return
		}
		// Ensure nested path folders in Drive under drive.file scope
		parentID := ""
		for _, seg := range strings.Split(rootPath, "/") {
			seg = strings.TrimSpace(seg)
			if seg == "" {
				continue
			}
			fid, err := h.ensureDriveFolder(r.Context(), accessTok, parentID, seg)
			if err != nil {
				writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
				return
			}
			parentID = fid
		}
		rootFolderID = parentID
		// Also pre-create models / outputs / workflows / transcripts sub-folders
		_, _ = h.ensureDriveFolder(r.Context(), accessTok, rootFolderID, modelsSub)
		_, _ = h.ensureDriveFolder(r.Context(), accessTok, rootFolderID, outSub)
		_, _ = h.ensureDriveFolder(r.Context(), accessTok, rootFolderID, wfSub)
		_, _ = h.ensureDriveFolder(r.Context(), accessTok, rootFolderID, trSub)
	}

	st := &UserStorageSettings{
		UserID:             u.ID,
		StorageAccountID:   req.StorageAccountID,
		RootFolderID:       rootFolderID,
		RootFolderPath:     rootPath,
		ModelsSubpath:      modelsSub,
		OutputsSubpath:     outSub,
		WorkflowsSubpath:   wfSub,
		TranscriptsSubpath: trSub,
		AutoSyncOutputs:    req.AutoSyncOutputs,
	}
	if err := h.db.SaveUserStorageSettings(r.Context(), st); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "storage": st})
}

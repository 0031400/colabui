package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	userSessionCookieName = "colabui_uid_session"
	googleLoginScopes     = "openid https://www.googleapis.com/auth/userinfo.email https://www.googleapis.com/auth/userinfo.profile"
)

type pendingGoogleLogin struct {
	mode        string // "login" or "bind_drive"
	ownerUserID int64
	alias       string
	verifier    string
	createdAt   time.Time
}

type GoogleAuthHandler struct {
	auth       *AuthManager
	db         *DBStore
	httpClient *http.Client
	mu         sync.Mutex
	states     map[string]*pendingGoogleLogin
}

func NewGoogleAuthHandler(auth *AuthManager, db *DBStore) *GoogleAuthHandler {
	return &GoogleAuthHandler{
		auth:       auth,
		db:         db,
		httpClient: &http.Client{Timeout: 20 * time.Second},
		states:     make(map[string]*pendingGoogleLogin),
	}
}

func (g *GoogleAuthHandler) isConfigured() bool {
	cfg := g.auth.Config()
	return g.db != nil && strings.TrimSpace(cfg.GoogleClientID) != "" && strings.TrimSpace(cfg.GoogleClientSecret) != ""
}

func (g *GoogleAuthHandler) redirectURI() string {
	cfg := g.auth.Config()
	if strings.TrimSpace(cfg.GoogleRedirectURI) != "" {
		return strings.TrimSpace(cfg.GoogleRedirectURI)
	}
	if strings.TrimSpace(cfg.PublicURL) != "" {
		return strings.TrimRight(strings.TrimSpace(cfg.PublicURL), "/") + "/auth/google/callback"
	}
	return "https://colab.withme.top/auth/google/callback"
}

func (g *GoogleAuthHandler) HandleLogin(w http.ResponseWriter, r *http.Request) {
	if !g.isConfigured() {
		writeAuthErrorHTML(w, http.StatusServiceUnavailable, "Google 登录尚未配置", "管理员尚未在 config.json 中填写 google_client_id 与 google_client_secret。")
		return
	}

	state := randomURLSafe(24)
	verifier := randomURLSafe(48)
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	g.mu.Lock()
	now := time.Now()
	for k, v := range g.states {
		if now.Sub(v.createdAt) > 15*time.Minute {
			delete(g.states, k)
		}
	}
	g.states[state] = &pendingGoogleLogin{mode: "login", verifier: verifier, createdAt: now}
	g.mu.Unlock()

	cfg := g.auth.Config()
	q := url.Values{}
	q.Set("response_type", "code")
	q.Set("client_id", strings.TrimSpace(cfg.GoogleClientID))
	q.Set("redirect_uri", g.redirectURI())
	q.Set("scope", googleLoginScopes)
	q.Set("state", state)
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
	q.Set("prompt", "select_account")

	http.SetCookie(w, &http.Cookie{
		Name:     "colabui_oauth_state",
		Value:    state,
		Path:     "/auth/google",
		MaxAge:   900,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
	http.Redirect(w, r, colabOAuthAuthURL+"?"+q.Encode(), http.StatusFound)
}

// HandleBindDrive starts GCP OAuth with drive.file scope to bind a Google account (primary or sub-account) for personal Drive storage.
func (g *GoogleAuthHandler) HandleBindDrive(w http.ResponseWriter, r *http.Request) {
	if !g.isConfigured() {
		writeAuthErrorHTML(w, http.StatusServiceUnavailable, "Google OAuth 尚未配置", "请联系管理员完成配置。")
		return
	}
	u, ok := g.auth.CurrentGoogleUser(r)
	if !ok {
		http.Redirect(w, r, "/auth/google/login", http.StatusFound)
		return
	}
	alias := strings.TrimSpace(r.URL.Query().Get("alias"))
	if alias == "" {
		alias = "auto"
	}

	state := randomURLSafe(24)
	verifier := randomURLSafe(48)
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	g.mu.Lock()
	now := time.Now()
	for k, v := range g.states {
		if now.Sub(v.createdAt) > 15*time.Minute {
			delete(g.states, k)
		}
	}
	g.states[state] = &pendingGoogleLogin{
		mode:        "bind_drive",
		ownerUserID: u.ID,
		alias:       alias,
		verifier:    verifier,
		createdAt:   now,
	}
	g.mu.Unlock()

	cfg := g.auth.Config()
	q := url.Values{}
	q.Set("response_type", "code")
	q.Set("client_id", strings.TrimSpace(cfg.GoogleClientID))
	q.Set("redirect_uri", g.redirectURI())
	q.Set("scope", googleDriveBindScopes)
	q.Set("state", state)
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
	q.Set("access_type", "offline")
	q.Set("prompt", "consent select_account")

	http.SetCookie(w, &http.Cookie{
		Name:     "colabui_oauth_state",
		Value:    state,
		Path:     "/auth/google",
		MaxAge:   900,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
	http.Redirect(w, r, colabOAuthAuthURL+"?"+q.Encode(), http.StatusFound)
}

// HandleBindMasterDrive re-authorizes acc1's Master Drive warehouse (admin only) using the active GCP OAuth client.
func (g *GoogleAuthHandler) HandleBindMasterDrive(w http.ResponseWriter, r *http.Request) {
	if !g.isConfigured() {
		writeAuthErrorHTML(w, http.StatusServiceUnavailable, "Google OAuth 尚未配置", "请联系管理员完成配置。")
		return
	}
	if _, ok := g.auth.CurrentUser(r); !ok {
		http.Redirect(w, r, "/console", http.StatusFound)
		return
	}
	if u, isGoogle := g.auth.CurrentGoogleUser(r); isGoogle && u.Role != "admin" {
		writeAuthErrorHTML(w, http.StatusForbidden, "仅管理员可操作", "只有管理员可以重新授权公共主仓 Google Drive。")
		return
	}

	state := randomURLSafe(24)
	verifier := randomURLSafe(48)
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	g.mu.Lock()
	now := time.Now()
	for k, v := range g.states {
		if now.Sub(v.createdAt) > 15*time.Minute {
			delete(g.states, k)
		}
	}
	g.states[state] = &pendingGoogleLogin{
		mode:      "bind_master_drive",
		verifier:  verifier,
		createdAt: now,
	}
	g.mu.Unlock()

	cfg := g.auth.Config()
	q := url.Values{}
	q.Set("response_type", "code")
	q.Set("client_id", strings.TrimSpace(cfg.GoogleClientID))
	q.Set("redirect_uri", g.redirectURI())
	q.Set("scope", "openid email https://www.googleapis.com/auth/drive")
	q.Set("state", state)
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
	q.Set("access_type", "offline")
	q.Set("prompt", "consent select_account")

	http.SetCookie(w, &http.Cookie{
		Name:     "colabui_oauth_state",
		Value:    state,
		Path:     "/auth/google",
		MaxAge:   900,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
	http.Redirect(w, r, colabOAuthAuthURL+"?"+q.Encode(), http.StatusFound)
}

func (g *GoogleAuthHandler) HandleCallback(w http.ResponseWriter, r *http.Request) {
	if !g.isConfigured() {
		writeAuthErrorHTML(w, http.StatusServiceUnavailable, "Google 登录尚未配置", "请联系管理员完成 OAuth 配置。")
		return
	}
	if errParam := r.URL.Query().Get("error"); errParam != "" {
		writeAuthErrorHTML(w, http.StatusBadRequest, "Google 登录已取消或失败", "Google 返回错误: "+errParam)
		return
	}

	state := r.URL.Query().Get("state")
	code := r.URL.Query().Get("code")
	stateCookie, cErr := r.Cookie("colabui_oauth_state")
	if cErr != nil || state == "" || stateCookie.Value != state || code == "" {
		writeAuthErrorHTML(w, http.StatusBadRequest, "登录状态校验失败", "OAuth state 无效或已过期，请返回首页重试。")
		return
	}

	g.mu.Lock()
	pend, ok := g.states[state]
	delete(g.states, state)
	g.mu.Unlock()
	if !ok || time.Since(pend.createdAt) > 15*time.Minute {
		writeAuthErrorHTML(w, http.StatusBadRequest, "登录会话已超时", "请返回重新点击「使用 Google 登录」。")
		return
	}

	// Clear state cookie
	http.SetCookie(w, &http.Cookie{
		Name:     "colabui_oauth_state",
		Value:    "",
		Path:     "/auth/google",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})

	cfg := g.auth.Config()
	form := url.Values{}
	form.Set("code", code)
	form.Set("client_id", strings.TrimSpace(cfg.GoogleClientID))
	form.Set("client_secret", strings.TrimSpace(cfg.GoogleClientSecret))
	form.Set("redirect_uri", g.redirectURI())
	form.Set("code_verifier", pend.verifier)
	form.Set("grant_type", "authorization_code")

	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, colabOAuthTokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		writeAuthErrorHTML(w, http.StatusInternalServerError, "构建请求失败", err.Error())
		return
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := g.httpClient.Do(req)
	if err != nil {
		writeAuthErrorHTML(w, http.StatusBadGateway, "连接 Google 失败", err.Error())
		return
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		writeAuthErrorHTML(w, http.StatusBadRequest, "Google 授权换取失败", fmt.Sprintf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body))))
		return
	}

	var tokResp struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int    `json:"expires_in"`
		Scope        string `json:"scope"`
		IDToken      string `json:"id_token"`
	}
	if err := json.Unmarshal(body, &tokResp); err != nil || tokResp.AccessToken == "" {
		writeAuthErrorHTML(w, http.StatusBadGateway, "解析 Google 响应失败", "未获取到有效凭据。")
		return
	}

	// Fetch authoritative profile from Google UserInfo endpoint
	uReq, _ := http.NewRequestWithContext(r.Context(), http.MethodGet, colabOAuthUserInfoURL, nil)
	uReq.Header.Set("Authorization", "Bearer "+tokResp.AccessToken)
	uResp, err := g.httpClient.Do(uReq)
	if err != nil {
		writeAuthErrorHTML(w, http.StatusBadGateway, "获取 Google 用户信息失败", err.Error())
		return
	}
	defer uResp.Body.Close()
	var profile struct {
		Sub     string `json:"sub"`
		Email   string `json:"email"`
		Name    string `json:"name"`
		Picture string `json:"picture"`
	}
	if err := json.NewDecoder(uResp.Body).Decode(&profile); err != nil || profile.Sub == "" || profile.Email == "" {
		writeAuthErrorHTML(w, http.StatusBadGateway, "解析 Google 用户信息失败", "未能获取账号唯一标识 (sub) 或邮箱。")
		return
	}

	// Mode 3: Admin re-authorization of Master Drive (acc1/drive_token.json)
	if pend.mode == "bind_master_drive" {
		if _, ok := g.auth.CurrentUser(r); !ok {
			writeAuthErrorHTML(w, http.StatusUnauthorized, "登录态已过期", "请重新登录后再授权主仓 Drive。")
			return
		}
		if u, isGoogle := g.auth.CurrentGoogleUser(r); isGoogle && u.Role != "admin" {
			writeAuthErrorHTML(w, http.StatusForbidden, "仅管理员可操作", "无权修改主仓 Drive 凭据。")
			return
		}
		if tokResp.RefreshToken == "" {
			writeAuthErrorHTML(w, http.StatusBadRequest, "未获取到 Refresh Token", "请确保勾选授权并允许离线访问。")
			return
		}
		exp := time.Now().UTC().Add(time.Duration(tokResp.ExpiresIn) * time.Second)
		pyCreds := map[string]any{
			"token":         tokResp.AccessToken,
			"refresh_token": tokResp.RefreshToken,
			"token_uri":     colabOAuthTokenURL,
			"client_id":     strings.TrimSpace(cfg.GoogleClientID),
			"client_secret": strings.TrimSpace(cfg.GoogleClientSecret),
			"scopes":        []string{"https://www.googleapis.com/auth/drive"},
			"expiry":        exp.Format("2006-01-02T15:04:05Z"),
		}
		b, _ := json.MarshalIndent(pyCreds, "", "  ")
		tokenPath := filepath.Join(filepath.Dir(g.auth.cfgPath), "data", "master_drive_token.json")
		_ = os.MkdirAll(filepath.Dir(tokenPath), 0o700)
		if err := os.WriteFile(tokenPath, b, 0o600); err != nil {
			writeAuthErrorHTML(w, http.StatusInternalServerError, "写入主仓凭据失败", err.Error())
			return
		}
		log.Printf("[auth] admin refreshed Master Drive token (data/master_drive_token.json) for %s", profile.Email)
		http.Redirect(w, r, "/console?tab=models&master_drive=ok", http.StatusFound)
		return
	}

	// Mode 2: Bind Google Drive storage (drive.file) to the currently logged-in primary user
	if pend.mode == "bind_drive" {
		curUser, ok := g.auth.CurrentGoogleUser(r)
		if !ok || curUser.ID != pend.ownerUserID {
			writeAuthErrorHTML(w, http.StatusUnauthorized, "登录态已变化", "请重新登录后再授权 Google Drive。")
			return
		}
		tokJSON, _ := json.Marshal(ColabToken{
			AccessToken:  tokResp.AccessToken,
			RefreshToken: tokResp.RefreshToken,
			TokenURI:     colabOAuthTokenURL,
			ClientID:     strings.TrimSpace(cfg.GoogleClientID),
			ClientSecret: strings.TrimSpace(cfg.GoogleClientSecret),
			Scopes:       strings.Fields(tokResp.Scope),
			Expiry:       time.Now().UTC().Add(time.Duration(tokResp.ExpiresIn) * time.Second),
			Email:        profile.Email,
			Sub:          profile.Sub,
		})
		enc, err := g.db.Encrypt(string(tokJSON))
		if err != nil {
			writeAuthErrorHTML(w, http.StatusInternalServerError, "加密凭据失败", err.Error())
			return
		}
		if _, err := g.db.UpsertBoundGoogleAccount(r.Context(), curUser.ID, profile.Sub, profile.Email, pend.alias, "drive", enc); err != nil {
			if errors.Is(err, ErrAccountAlreadyBound) {
				if tokResp.RefreshToken != "" {
					g.revokeToken(r.Context(), tokResp.RefreshToken)
				} else {
					g.revokeToken(r.Context(), tokResp.AccessToken)
				}
				writeAuthErrorHTML(w, http.StatusConflict, "无法绑定该账号", err.Error())
				return
			}
			writeAuthErrorHTML(w, http.StatusInternalServerError, "保存 Drive 授权失败", err.Error())
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, "/console?tab=settings&bound=drive", http.StatusFound)
		return
	}

	isAdmin := false
	for _, ae := range cfg.AdminEmails {
		if strings.EqualFold(strings.TrimSpace(ae), profile.Email) {
			isAdmin = true
			break
		}
	}

	user, err := g.db.LoginOrRegisterGoogleUser(r.Context(), profile.Sub, profile.Email, profile.Name, profile.Picture, isAdmin)
	if err != nil {
		if errors.Is(err, ErrSubAccountCannotLogin) {
			writeAuthErrorHTML(w, http.StatusForbidden, "无法独立登录", err.Error())
			return
		}
		writeAuthErrorHTML(w, http.StatusInternalServerError, "登录写入数据库失败", err.Error())
		return
	}

	sessTok, exp, err := g.db.CreateSession(r.Context(), user.ID, r.UserAgent(), clientIP(r), sessionTTL)
	if err != nil {
		writeAuthErrorHTML(w, http.StatusInternalServerError, "创建会话失败", err.Error())
		return
	}

	http.SetCookie(w, &http.Cookie{
		Name:     userSessionCookieName,
		Value:    sessTok,
		Path:     "/",
		Expires:  exp,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, "/console", http.StatusFound)
}

func (g *GoogleAuthHandler) revokeToken(ctx context.Context, rawToken string) {
	if strings.TrimSpace(rawToken) == "" {
		return
	}
	form := url.Values{}
	form.Set("token", strings.TrimSpace(rawToken))
	rCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(rCtx, http.MethodPost, colabOAuthRevokeURL, strings.NewReader(form.Encode()))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if resp, err := g.httpClient.Do(req); err == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
}

// HandleDeleteAccount revokes all Google OAuth tokens for the user's primary & sub-accounts and deletes all MySQL data.
func (g *GoogleAuthHandler) HandleDeleteAccount(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if g.db == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "MySQL 未启用"})
		return
	}
	c, err := r.Cookie(userSessionCookieName)
	if err != nil || c.Value == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "请先使用 Google 账号登录"})
		return
	}
	user, err := g.db.GetUserBySessionToken(r.Context(), c.Value)
	if err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "登录会话已失效"})
		return
	}

	accounts, err := g.db.ListGoogleAccountsByOwner(r.Context(), user.ID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "读取关联账号失败"})
		return
	}

	revokedColab := 0
	revokedDrive := 0
	for _, acc := range accounts {
		if acc.ColabTokenEnc != "" {
			if plain, decErr := g.db.Decrypt(acc.ColabTokenEnc); decErr == nil {
				var tok struct {
					RefreshToken string `json:"refresh_token"`
					AccessToken  string `json:"access_token"`
				}
				if json.Unmarshal([]byte(plain), &tok) == nil {
					if tok.RefreshToken != "" {
						g.revokeToken(r.Context(), tok.RefreshToken)
						revokedColab++
					} else if tok.AccessToken != "" {
						g.revokeToken(r.Context(), tok.AccessToken)
						revokedColab++
					}
				}
			}
		}
		if acc.DriveTokenEnc != "" {
			if plain, decErr := g.db.Decrypt(acc.DriveTokenEnc); decErr == nil {
				var tok struct {
					RefreshToken string `json:"refresh_token"`
					AccessToken  string `json:"access_token"`
				}
				if json.Unmarshal([]byte(plain), &tok) == nil {
					if tok.RefreshToken != "" {
						g.revokeToken(r.Context(), tok.RefreshToken)
						revokedDrive++
					} else if tok.AccessToken != "" {
						g.revokeToken(r.Context(), tok.AccessToken)
						revokedDrive++
					}
				}
			}
		}
	}

	if err := g.db.DeleteUserCascade(r.Context(), user.ID); err != nil {
		log.Printf("[auth] delete user %d failed: %v", user.ID, err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "删除账号数据失败"})
		return
	}

	http.SetCookie(w, &http.Cookie{
		Name:     userSessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                  true,
		"message":             "已向 Google 撤销关联授权并彻底删除服务器上的账号与凭据数据",
		"revoked_colab_count": revokedColab,
		"revoked_drive_count": revokedDrive,
		"google_verify_url":   "https://myaccount.google.com/connections",
	})
}

func writeAuthErrorHTML(w http.ResponseWriter, status int, title, detail string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, `<!doctype html>
<html lang="zh-CN">
<head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>%s - ColabUI Studio</title>
<style>
body{margin:0;background:#111214;color:#e8eaed;font-family:-apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,sans-serif;display:flex;align-items:center;justify-content:center;min-height:100vh;padding:24px}
.box{max-width:460px;background:#1a1c20;border:1px solid #2b2f36;border-radius:12px;padding:28px}
h1{margin:0 0 12px;font-size:20px}
p{margin:0 0 20px;color:#aeb4be;line-height:1.6;font-size:14px}
a{display:inline-block;padding:8px 16px;border-radius:8px;background:#3b82f6;color:#fff;text-decoration:none;font-size:14px}
</style></head>
<body><div class="box"><h1>%s</h1><p>%s</p><a href="/">返回首页</a></div></body></html>`,
		html.EscapeString(title), html.EscapeString(title), html.EscapeString(detail))
}

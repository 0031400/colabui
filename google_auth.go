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
	"strings"
	"sync"
	"time"
)

const (
	userSessionCookieName = "colabui_uid_session"
	googleLoginScopes     = "openid https://www.googleapis.com/auth/userinfo.email https://www.googleapis.com/auth/userinfo.profile"
)

type pendingGoogleLogin struct {
	verifier  string
	createdAt time.Time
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
	g.states[state] = &pendingGoogleLogin{verifier: verifier, createdAt: now}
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
		AccessToken string `json:"access_token"`
		IDToken     string `json:"id_token"`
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

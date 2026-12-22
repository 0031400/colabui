package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	colabOAuthClientID     = "764086051850-6qr4p6gpi6hn506pt8ejuq83di341hur.apps.googleusercontent.com"
	colabOAuthClientSecret = "d-FL95Q19q7MQmFpd7hHD0Ty"
	colabOAuthRedirectURI  = "https://sdk.cloud.google.com/applicationdefaultauthcode.html"
	colabOAuthAuthURL      = "https://accounts.google.com/o/oauth2/auth"
	colabOAuthTokenURL     = "https://oauth2.googleapis.com/token"
	colabOAuthRevokeURL    = "https://oauth2.googleapis.com/revoke"
	colabOAuthUserInfoURL  = "https://www.googleapis.com/oauth2/v3/userinfo"
	colabOAuthMinScopes    = "openid https://www.googleapis.com/auth/userinfo.email https://www.googleapis.com/auth/colaboratory"
)

type ColabToken struct {
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token"`
	TokenURI     string    `json:"token_uri,omitempty"`
	ClientID     string    `json:"client_id,omitempty"`
	ClientSecret string    `json:"client_secret,omitempty"`
	Scopes       []string  `json:"scopes,omitempty"`
	Expiry       time.Time `json:"expiry"`
	Email        string    `json:"email,omitempty"`
	Sub          string    `json:"sub,omitempty"`
}

type pendingOAuth struct {
	verifier  string
	state     string
	createdAt time.Time
}

func (c *ColabManager) hasAccountToken(acc string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if uid, alias, ok := c.resolveAccountRef(ctx, acc); ok {
		return c.hasDBAccountToken(uid, alias)
	}
	return false
}

func (c *ColabManager) loadAccountToken(acc string) (*ColabToken, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if uid, alias, ok := c.resolveAccountRef(ctx, acc); ok {
		return c.loadDBAccountToken(uid, alias)
	}
	return nil, errors.New("未在数据库找到管理员谷歌账号凭据，请检查 config.json 的 master_google_email")
}

func (c *ColabManager) saveAccountToken(acc string, tok *ColabToken) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if uid, alias, ok := c.resolveAccountRef(ctx, acc); ok {
		db := c.getDB()
		if db != nil {
			b, err := json.Marshal(tok)
			if err != nil {
				return err
			}
			enc, err := db.Encrypt(string(b))
			if err != nil {
				return err
			}
			_, err = db.db.ExecContext(ctx,
				`UPDATE google_accounts SET colab_bound=1, colab_token_enc=?, colab_updated_at=NOW() WHERE owner_user_id=? AND alias=?`,
				enc, uid, alias)
			return err
		}
	}
	return errors.New("未在数据库找到管理员谷歌账号，请检查 config.json 的 master_google_email")
}

func randomURLSafe(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func parseIDTokenClaims(idToken string) (email, sub string) {
	parts := strings.Split(idToken, ".")
	if len(parts) < 2 {
		return "", ""
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", ""
	}
	var claims struct {
		Email string `json:"email"`
		Sub   string `json:"sub"`
	}
	if json.Unmarshal(payload, &claims) == nil {
		return strings.TrimSpace(claims.Email), strings.TrimSpace(claims.Sub)
	}
	return "", ""
}

// StartAccountOAuth generates a minimal-scope PKCE OAuth2 URL without spawning external CLI processes.
func (c *ColabManager) StartAccountOAuth(acc string) (string, error) {
	if err := c.ValidateAccountName(acc); err != nil {
		return "", err
	}
	verifier := randomURLSafe(48)
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])
	state := randomURLSafe(16)

	q := url.Values{}
	q.Set("response_type", "code")
	q.Set("client_id", colabOAuthClientID)
	q.Set("redirect_uri", colabOAuthRedirectURI)
	q.Set("scope", colabOAuthMinScopes)
	q.Set("state", state)
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
	q.Set("access_type", "offline")
	q.Set("prompt", "consent")
	q.Set("token_usage", "remote")

	c.oauthMu.Lock()
	c.pending[acc] = &pendingOAuth{
		verifier:  verifier,
		state:     state,
		createdAt: time.Now(),
	}
	c.oauthMu.Unlock()

	return colabOAuthAuthURL + "?" + q.Encode(), nil
}

// CompleteAccountOAuth exchanges the pasted authorization code for tokens and persists them locally.
func (c *ColabManager) CompleteAccountOAuth(ctx context.Context, acc, code string) (AccountStatus, error) {
	if err := c.ValidateAccountName(acc); err != nil {
		return AccountStatus{}, err
	}
	code = strings.TrimSpace(code)
	if code == "" {
		return AccountStatus{}, errors.New("授权码不能为空")
	}

	c.oauthMu.Lock()
	p, ok := c.pending[acc]
	if ok {
		delete(c.pending, acc)
	}
	c.oauthMu.Unlock()
	if !ok || time.Since(p.createdAt) > 15*time.Minute {
		return AccountStatus{}, errors.New("没有进行中的授权流程或已超时，请先点击获取授权链接")
	}

	form := url.Values{}
	form.Set("code", code)
	form.Set("client_id", colabOAuthClientID)
	form.Set("client_secret", colabOAuthClientSecret)
	form.Set("redirect_uri", colabOAuthRedirectURI)
	form.Set("code_verifier", p.verifier)
	form.Set("grant_type", "authorization_code")

	reqCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, colabOAuthTokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return AccountStatus{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return AccountStatus{}, fmt.Errorf("换取 Token 网络失败: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))

	if resp.StatusCode != http.StatusOK {
		return AccountStatus{}, fmt.Errorf("授权换取 Token 失败 (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var tokResp struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int    `json:"expires_in"`
		Scope        string `json:"scope"`
		IDToken      string `json:"id_token"`
	}
	if err := json.Unmarshal(body, &tokResp); err != nil || tokResp.AccessToken == "" {
		return AccountStatus{}, errors.New("解析 Google OAuth 响应失败")
	}
	if tokResp.RefreshToken == "" {
		return AccountStatus{}, errors.New("Google 未返回 refresh_token，请重新授权")
	}

	email, sub := parseIDTokenClaims(tokResp.IDToken)
	if email == "" {
		email, sub = c.fetchUserInfo(reqCtx, tokResp.AccessToken)
	}

	tok := &ColabToken{
		AccessToken:  tokResp.AccessToken,
		RefreshToken: tokResp.RefreshToken,
		TokenURI:     colabOAuthTokenURL,
		ClientID:     colabOAuthClientID,
		ClientSecret: colabOAuthClientSecret,
		Scopes:       strings.Fields(tokResp.Scope),
		Expiry:       time.Now().UTC().Add(time.Duration(tokResp.ExpiresIn) * time.Second),
		Email:        email,
		Sub:          sub,
	}
	if err := c.saveAccountToken(acc, tok); err != nil {
		return AccountStatus{}, err
	}

	if email != "" {
		c.saveAccountProfile(acc, email, sub)
	}

	return c.RefreshAccount(ctx, acc), nil
}

// RevokeAccountOAuth revokes the stored refresh token with Google and removes local credentials.
func (c *ColabManager) RevokeAccountOAuth(ctx context.Context, acc string) error {
	if err := c.ValidateAccountName(acc); err != nil {
		return err
	}
	tok, err := c.loadAccountToken(acc)
	if err == nil && tok != nil && tok.RefreshToken != "" {
		form := url.Values{}
		form.Set("token", tok.RefreshToken)
		rCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		if req, rErr := http.NewRequestWithContext(rCtx, http.MethodPost, colabOAuthRevokeURL, strings.NewReader(form.Encode())); rErr == nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			if resp, dErr := c.httpClient.Do(req); dErr == nil {
				_, _ = io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
			}
		}
	}
	if uid, alias, ok := c.resolveAccountRef(ctx, acc); ok {
		if db := c.getDB(); db != nil {
			_, _ = db.db.ExecContext(ctx,
				`UPDATE google_accounts SET colab_bound=0, colab_token_enc=NULL, colab_updated_at=NULL WHERE owner_user_id=? AND alias=?`,
				uid, alias)
		}
	}

	c.mu.Lock()
	delete(c.cache, acc)
	c.mu.Unlock()
	return nil
}

func (c *ColabManager) getAccessToken(ctx context.Context, acc string) (string, error) {
	lk := c.accountTokenLock(acc)
	lk.Lock()
	defer lk.Unlock()

	tok, err := c.loadAccountToken(acc)
	if err != nil {
		return "", err
	}
	if tok.AccessToken != "" && time.Now().UTC().Add(90*time.Second).Before(tok.Expiry) {
		return tok.AccessToken, nil
	}

	if tok.RefreshToken == "" {
		return "", errors.New("缺少 refresh_token，请重新完成 OAuth 登录")
	}

	form := url.Values{}
	form.Set("client_id", tok.ClientID)
	form.Set("client_secret", tok.ClientSecret)
	form.Set("refresh_token", tok.RefreshToken)
	form.Set("grant_type", "refresh_token")

	tokenURL := tok.TokenURI
	if tokenURL == "" {
		tokenURL = colabOAuthTokenURL
	}

	rCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(rCtx, http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("刷新 OAuth Token 失败: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))

	if resp.StatusCode != http.StatusOK {
		lower := strings.ToLower(string(body))
		if strings.Contains(lower, "invalid_grant") {
			return "", errors.New("OAuth 授权已失效或已被撤销 (invalid_grant)，请重新完成 OAuth 登录")
		}
		return "", fmt.Errorf("刷新 OAuth Token 失败 (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var refResp struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
		Scope       string `json:"scope"`
		IDToken     string `json:"id_token"`
	}
	if err := json.Unmarshal(body, &refResp); err != nil || refResp.AccessToken == "" {
		return "", errors.New("刷新 OAuth Token 返回内容无效")
	}

	tok.AccessToken = refResp.AccessToken
	if refResp.ExpiresIn > 0 {
		tok.Expiry = time.Now().UTC().Add(time.Duration(refResp.ExpiresIn) * time.Second)
	} else {
		tok.Expiry = time.Now().UTC().Add(50 * time.Minute)
	}
	if refResp.Scope != "" {
		tok.Scopes = strings.Fields(refResp.Scope)
	}
	if refResp.IDToken != "" {
		if em, sb := parseIDTokenClaims(refResp.IDToken); em != "" {
			tok.Email = em
			if sb != "" {
				tok.Sub = sb
			}
			c.saveAccountProfile(acc, tok.Email, tok.Sub)
		}
	}
	_ = c.saveAccountToken(acc, tok)
	return tok.AccessToken, nil
}

func (c *ColabManager) fetchUserInfo(ctx context.Context, accessToken string) (string, string) {
	rCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(rCtx, http.MethodGet, colabOAuthUserInfoURL, nil)
	if err != nil {
		return "", ""
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", ""
	}
	var info struct {
		Email string `json:"email"`
		Sub   string `json:"sub"`
	}
	if json.NewDecoder(resp.Body).Decode(&info) == nil {
		return strings.TrimSpace(info.Email), strings.TrimSpace(info.Sub)
	}
	return "", ""
}

func (c *ColabManager) saveAccountProfile(acc, email, sub string) {
	if email == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if uid, alias, ok := c.resolveAccountRef(ctx, acc); ok {
		if db := c.getDB(); db != nil {
			_, _ = db.db.ExecContext(ctx,
				`UPDATE google_accounts SET email=? WHERE owner_user_id=? AND alias=?`,
				email, uid, alias)
		}
	}
}

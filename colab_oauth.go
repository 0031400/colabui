package main

import (
	"bufio"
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
	"os"
	"path/filepath"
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

func (c *ColabManager) tokenFilePath(acc string) string {
	if acc == "acc1" || acc == "master" {
		return filepath.Join(c.baseDir, "data", "master_colab_token.json")
	}
	return filepath.Join(c.baseDir, "accounts", acc, "colab_token.json")
}

func (c *ColabManager) legacyKeyringPath(acc string) string {
	return filepath.Join(c.baseDir, "accounts", acc, ".local", "share", "python_keyring", "keyring_pass.cfg")
}

func (c *ColabManager) hasAccountToken(acc string) bool {
	if uid, alias, ok := parseUserScopedAccount(acc); ok {
		return c.hasDBAccountToken(uid, alias)
	}
	if st, err := os.Stat(c.tokenFilePath(acc)); err == nil && st.Size() > 20 {
		return true
	}
	if st, err := os.Stat(c.legacyKeyringPath(acc)); err == nil && st.Size() > 20 {
		return true
	}
	return false
}

func (c *ColabManager) loadAccountToken(acc string) (*ColabToken, error) {
	if uid, alias, ok := parseUserScopedAccount(acc); ok {
		return c.loadDBAccountToken(uid, alias)
	}
	p := c.tokenFilePath(acc)
	if b, err := os.ReadFile(p); err == nil {
		var tok ColabToken
		if json.Unmarshal(b, &tok) == nil && tok.RefreshToken != "" {
			if tok.ClientID == "" {
				tok.ClientID = colabOAuthClientID
			}
			if tok.ClientSecret == "" {
				tok.ClientSecret = colabOAuthClientSecret
			}
			if tok.TokenURI == "" {
				tok.TokenURI = colabOAuthTokenURL
			}
			return &tok, nil
		}
	}

	// Auto-migrate from legacy python_keyring plaintext file if present
	tok, err := c.migrateLegacyKeyringToken(acc)
	if err != nil {
		return nil, err
	}
	_ = c.saveAccountToken(acc, tok)
	return tok, nil
}

func (c *ColabManager) saveAccountToken(acc string, tok *ColabToken) error {
	if uid, alias, ok := parseUserScopedAccount(acc); ok {
		return c.saveDBAccountToken(uid, alias, tok)
	}
	dir := filepath.Join(c.baseDir, "accounts", acc)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(tok, "", "  ")
	if err != nil {
		return err
	}
	tmp := c.tokenFilePath(acc) + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, c.tokenFilePath(acc))
}

func (c *ColabManager) migrateLegacyKeyringToken(acc string) (*ColabToken, error) {
	f, err := os.Open(c.legacyKeyringPath(acc))
	if err != nil {
		return nil, errors.New("尚未完成 OAuth 登录")
	}
	defer f.Close()

	var b64Buf strings.Builder
	inSection := false
	readingVal := false
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 16*1024), 256*1024)
	for sc.Scan() {
		rawLine := sc.Text()
		if readingVal {
			if len(rawLine) > 0 && (rawLine[0] == ' ' || rawLine[0] == '\t') {
				b64Buf.WriteString(strings.TrimSpace(rawLine))
				continue
			}
			break
		}
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			sec := strings.ToLower(strings.TrimSpace(line[1 : len(line)-1]))
			inSection = strings.Contains(sec, "colab")
			continue
		}
		if inSection && strings.HasPrefix(line, "oauth") && strings.Contains(line, "=") {
			parts := strings.SplitN(line, "=", 2)
			b64Buf.WriteString(strings.TrimSpace(parts[1]))
			readingVal = true
		}
	}
	b64Val := b64Buf.String()
	if b64Val == "" {
		return nil, errors.New("尚未完成 OAuth 登录")
	}

	raw, err := base64.StdEncoding.DecodeString(b64Val)
	if err != nil {
		raw, err = base64.RawStdEncoding.DecodeString(b64Val)
		if err != nil {
			return nil, fmt.Errorf("解析旧凭据失败: %w", err)
		}
	}

	var legacy struct {
		Token        string   `json:"token"`
		RefreshToken string   `json:"refresh_token"`
		TokenURI     string   `json:"token_uri"`
		ClientID     string   `json:"client_id"`
		ClientSecret string   `json:"client_secret"`
		Scopes       []string `json:"scopes"`
		Expiry       string   `json:"expiry"`
	}
	if err := json.Unmarshal(raw, &legacy); err != nil || legacy.RefreshToken == "" {
		return nil, errors.New("旧 OAuth 凭据无效，请重新登录")
	}

	var exp time.Time
	if legacy.Expiry != "" {
		if t, err := time.Parse(time.RFC3339Nano, legacy.Expiry); err == nil {
			exp = t
		} else if t, err := time.Parse("2006-01-02T15:04:05Z", legacy.Expiry); err == nil {
			exp = t
		}
	}

	tok := &ColabToken{
		AccessToken:  legacy.Token,
		RefreshToken: legacy.RefreshToken,
		TokenURI:     legacy.TokenURI,
		ClientID:     legacy.ClientID,
		ClientSecret: legacy.ClientSecret,
		Scopes:       legacy.Scopes,
		Expiry:       exp,
	}
	if tok.ClientID == "" {
		tok.ClientID = colabOAuthClientID
	}
	if tok.ClientSecret == "" {
		tok.ClientSecret = colabOAuthClientSecret
	}
	if tok.TokenURI == "" {
		tok.TokenURI = colabOAuthTokenURL
	}
	return tok, nil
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
	} else {
		_ = os.Remove(filepath.Join(c.baseDir, "accounts", acc, "profile.json"))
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
	_ = os.Remove(c.tokenFilePath(acc))
	_ = os.Remove(c.legacyKeyringPath(acc))
	_ = os.Remove(filepath.Join(c.baseDir, "accounts", acc, "profile.json"))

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
	p := filepath.Join(c.baseDir, "accounts", acc, "profile.json")
	data := map[string]string{"email": email}
	if sub != "" {
		data["sub"] = sub
	}
	if b, err := json.MarshalIndent(data, "", "  "); err == nil {
		_ = os.WriteFile(p, b, 0o600)
	}
}

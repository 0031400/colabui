package main

import (
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	sessionCookieName = "colabui_session"
	sessionTTL        = 7 * 24 * time.Hour
	pbkdf2Iterations  = 100000
)

type AppConfig struct {
	Listen             string   `json:"listen"`
	PublicURL          string   `json:"public_url"`
	Username           string   `json:"username"`
	PasswordSalt       string   `json:"password_salt"`
	PasswordHash       string   `json:"password_hash"`
	SessionSecret      string   `json:"session_secret"`
	ActiveAccount      string   `json:"active_account"`
	MySQLDSN           string   `json:"mysql_dsn,omitempty"`
	EncryptionKey      string   `json:"encryption_key,omitempty"`
	GoogleClientID     string   `json:"google_client_id,omitempty"`
	GoogleClientSecret string   `json:"google_client_secret,omitempty"`
	GoogleRedirectURI  string   `json:"google_redirect_uri,omitempty"`
	AdminEmails        []string `json:"admin_emails,omitempty"`
	MasterGoogleEmail  string   `json:"master_google_email,omitempty"`
}

type AuthManager struct {
	mu       sync.RWMutex
	cfgPath  string
	cfg      AppConfig
	db       *DBStore
	rateMu   sync.Mutex
	failures map[string][]time.Time
}

func (a *AuthManager) SetDB(db *DBStore) {
	a.mu.Lock()
	a.db = db
	a.mu.Unlock()
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func hashPassword(password, saltHex string) (string, error) {
	salt, err := hex.DecodeString(saltHex)
	if err != nil {
		return "", err
	}
	dk, err := pbkdf2.Key(sha256.New, password, salt, pbkdf2Iterations, 32)
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(dk), nil
}

func NewAuthManager(baseDir string) (*AuthManager, string, error) {
	cfgPath := filepath.Join(baseDir, "config.json")
	am := &AuthManager{
		cfgPath:  cfgPath,
		failures: make(map[string][]time.Time),
	}

	if data, err := os.ReadFile(cfgPath); err == nil {
		if err := json.Unmarshal(data, &am.cfg); err != nil {
			return nil, "", fmt.Errorf("parse config.json: %w", err)
		}
		if am.cfg.Listen == "" {
			am.cfg.Listen = "0.0.0.0:7865"
		}
		if am.cfg.ActiveAccount == "" {
			am.cfg.ActiveAccount = "acc1"
		}
		return am, "", nil
	}

	// First-time init: generate strong random password
	initPass := randomHex(8) // 16 hex chars
	salt := randomHex(16)
	hash, err := hashPassword(initPass, salt)
	if err != nil {
		return nil, "", err
	}
	am.cfg = AppConfig{
		Listen:        "0.0.0.0:7865",
		Username:      "admin",
		PasswordSalt:  salt,
		PasswordHash:  hash,
		SessionSecret: randomHex(32),
		ActiveAccount: "acc1",
	}
	if err := am.saveLocked(); err != nil {
		return nil, "", err
	}
	return am, initPass, nil
}

func (a *AuthManager) saveLocked() error {
	b, err := json.MarshalIndent(a.cfg, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(a.cfgPath, b, 0600)
}

func (a *AuthManager) Config() AppConfig {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.cfg
}

func (a *AuthManager) SetActiveAccount(acc string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.cfg.ActiveAccount = acc
	return a.saveLocked()
}

func (a *AuthManager) SetPublicURL(raw string) error {
	u := strings.TrimRight(strings.TrimSpace(raw), "/")
	if u != "" && !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
		return errors.New("公网转发地址必须以 http:// 或 https:// 开头")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.cfg.PublicURL = u
	return a.saveLocked()
}

// ForceSetPassword sets the local admin password without requiring the old password (used by CLI).
func (a *AuthManager) ForceSetPassword(newPass string) error {
	newPass = strings.TrimSpace(newPass)
	if len(newPass) < 8 {
		return errors.New("密码长度至少为 8 位")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	hash, err := hashPassword(newPass, a.cfg.PasswordSalt)
	if err != nil {
		return err
	}
	a.cfg.PasswordHash = hash
	return a.saveLocked()
}

func (a *AuthManager) ChangePassword(oldPass, newPass string) error {
	if len(newPass) < 8 {
		return errors.New("新密码长度至少需要 8 位")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	ok, err := a.verifyPasswordLocked(a.cfg.Username, oldPass)
	if err != nil || !ok {
		return errors.New("原密码不正确")
	}
	salt := randomHex(16)
	hash, err := hashPassword(newPass, salt)
	if err != nil {
		return err
	}
	a.cfg.PasswordSalt = salt
	a.cfg.PasswordHash = hash
	a.cfg.SessionSecret = randomHex(32) // invalidate old sessions
	return a.saveLocked()
}

func (a *AuthManager) verifyPasswordLocked(username, password string) (bool, error) {
	if subtle.ConstantTimeCompare([]byte(username), []byte(a.cfg.Username)) != 1 {
		return false, nil
	}
	got, err := hashPassword(password, a.cfg.PasswordSalt)
	if err != nil {
		return false, err
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(a.cfg.PasswordHash)) == 1, nil
}

func clientIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		return strings.TrimSpace(strings.Split(xff, ",")[0])
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func (a *AuthManager) checkRateLimit(ip string) bool {
	a.rateMu.Lock()
	defer a.rateMu.Unlock()
	cutoff := time.Now().Add(-15 * time.Minute)
	var recent []time.Time
	for _, t := range a.failures[ip] {
		if t.After(cutoff) {
			recent = append(recent, t)
		}
	}
	a.failures[ip] = recent
	return len(recent) < 10
}

func (a *AuthManager) recordFailure(ip string) {
	a.rateMu.Lock()
	defer a.rateMu.Unlock()
	a.failures[ip] = append(a.failures[ip], time.Now())
}

func (a *AuthManager) signToken(username string, exp int64) string {
	a.mu.RLock()
	secret := a.cfg.SessionSecret
	a.mu.RUnlock()
	payload := fmt.Sprintf("%s|%d", username, exp)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(payload))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return base64.RawURLEncoding.EncodeToString([]byte(payload)) + "." + sig
}

func (a *AuthManager) verifyToken(token string) (string, bool) {
	parts := strings.Split(token, ".")
	if len(parts) != 2 {
		return "", false
	}
	rawPayload, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return "", false
	}
	fields := strings.Split(string(rawPayload), "|")
	if len(fields) != 2 {
		return "", false
	}
	exp, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil || time.Now().Unix() > exp {
		return "", false
	}
	expected := a.signToken(fields[0], exp)
	if subtle.ConstantTimeCompare([]byte(token), []byte(expected)) != 1 {
		return "", false
	}
	return fields[0], true
}

func (a *AuthManager) CurrentGoogleUser(r *http.Request) (*UserRecord, bool) {
	a.mu.RLock()
	db := a.db
	a.mu.RUnlock()
	if db == nil {
		return nil, false
	}
	c, err := r.Cookie(userSessionCookieName)
	if err != nil || c.Value == "" {
		return nil, false
	}
	u, err := db.GetUserBySessionToken(r.Context(), c.Value)
	if err != nil {
		return nil, false
	}
	return u, true
}

func (a *AuthManager) CurrentLocalAdmin(r *http.Request) (string, bool) {
	c, err := r.Cookie(sessionCookieName)
	if err != nil {
		return "", false
	}
	return a.verifyToken(c.Value)
}

func (a *AuthManager) RequireLocalAdmin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if _, ok := a.CurrentLocalAdmin(r); !ok {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "请先在 /admin 登录本地管理员账号"})
			return
		}
		next(w, r)
	}
}

func (a *AuthManager) CurrentUser(r *http.Request) (string, bool) {
	if u, ok := a.CurrentGoogleUser(r); ok {
		return u.Email, true
	}
	return a.CurrentLocalAdmin(r)
}

func (a *AuthManager) RequireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if _, ok := a.CurrentUser(r); !ok {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "请先登录"})
			return
		}
		next(w, r)
	}
}

func (a *AuthManager) HandleLogin(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	if !a.checkRateLimit(ip) {
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "登录尝试过于频繁，请 15 分钟后再试"})
		return
	}
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请求格式错误"})
		return
	}
	a.mu.RLock()
	ok, err := a.verifyPasswordLocked(strings.TrimSpace(req.Username), req.Password)
	a.mu.RUnlock()
	if err != nil || !ok {
		a.recordFailure(ip)
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "用户名或密码错误"})
		return
	}

	exp := time.Now().Add(sessionTTL).Unix()
	tok := a.signToken(strings.TrimSpace(req.Username), exp)
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    tok,
		Path:     "/",
		Expires:  time.Unix(exp, 0),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"username":       strings.TrimSpace(req.Username),
		"active_account": a.Config().ActiveAccount,
	})
}

func (a *AuthManager) HandleLogout(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	scope := strings.TrimSpace(r.URL.Query().Get("scope"))
	clearConsole := scope == "" || scope == "console"
	clearAdmin := scope == "" || scope == "admin"

	if clearConsole {
		a.mu.RLock()
		db := a.db
		a.mu.RUnlock()
		if db != nil {
			if c, err := r.Cookie(userSessionCookieName); err == nil && c.Value != "" {
				_ = db.DeleteSession(r.Context(), c.Value)
			}
		}
		http.SetCookie(w, &http.Cookie{
			Name:     userSessionCookieName,
			Value:    "",
			Path:     "/",
			MaxAge:   -1,
			HttpOnly: true,
			SameSite: http.SameSiteLaxMode,
		})
	}
	if clearAdmin {
		http.SetCookie(w, &http.Cookie{
			Name:     sessionCookieName,
			Value:    "",
			Path:     "/",
			MaxAge:   -1,
			HttpOnly: true,
			SameSite: http.SameSiteLaxMode,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *AuthManager) HandleMe(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	cfg := a.Config()
	googleEnabled := a.db != nil && strings.TrimSpace(cfg.GoogleClientID) != "" && strings.TrimSpace(cfg.GoogleClientSecret) != ""
	scope := strings.TrimSpace(r.URL.Query().Get("scope"))

	if scope == "admin" {
		user, ok := a.CurrentLocalAdmin(r)
		if !ok {
			writeJSON(w, http.StatusOK, map[string]any{
				"authenticated":        false,
				"google_oauth_enabled": googleEnabled,
			})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"authenticated":        true,
			"auth_provider":        "local",
			"google_oauth_enabled": googleEnabled,
			"username":             user,
			"active_account":       cfg.ActiveAccount,
		})
		return
	}

	if scope == "console" {
		u, ok := a.CurrentGoogleUser(r)
		if !ok {
			writeJSON(w, http.StatusOK, map[string]any{
				"authenticated":        false,
				"google_oauth_enabled": googleEnabled,
			})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"authenticated":        true,
			"auth_provider":        "google",
			"google_oauth_enabled": googleEnabled,
			"user_id":              u.ID,
			"username":             u.Email,
			"email":                u.Email,
			"name":                 u.Name,
			"avatar_url":           u.AvatarURL,
			"active_account":       cfg.ActiveAccount,
		})
		return
	}

	if u, ok := a.CurrentGoogleUser(r); ok {
		writeJSON(w, http.StatusOK, map[string]any{
			"authenticated":        true,
			"auth_provider":        "google",
			"google_oauth_enabled": googleEnabled,
			"user_id":              u.ID,
			"username":             u.Email,
			"email":                u.Email,
			"name":                 u.Name,
			"avatar_url":           u.AvatarURL,
			"active_account":       cfg.ActiveAccount,
		})
		return
	}
	user, ok := a.CurrentLocalAdmin(r)
	if !ok {
		writeJSON(w, http.StatusOK, map[string]any{
			"authenticated":        false,
			"google_oauth_enabled": googleEnabled,
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"authenticated":        true,
		"auth_provider":        "local",
		"google_oauth_enabled": googleEnabled,
		"username":             user,
		"active_account":       cfg.ActiveAccount,
	})
}

func (a *AuthManager) HandleChangePassword(w http.ResponseWriter, r *http.Request) {
	var req struct {
		OldPassword string `json:"old_password"`
		NewPassword string `json:"new_password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请求格式错误"})
		return
	}
	if err := a.ChangePassword(req.OldPassword, req.NewPassword); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	// Issue fresh cookie
	user := a.Config().Username
	exp := time.Now().Add(sessionTTL).Unix()
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    a.signToken(user, exp),
		Path:     "/",
		Expires:  time.Unix(exp, 0),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

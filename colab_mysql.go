package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
)

// parseUserScopedAccount parses "u<uid>_<alias>" into (uid, alias, true).
func parseUserScopedAccount(acc string) (int64, string, bool) {
	if !strings.HasPrefix(acc, "u") {
		return 0, "", false
	}
	idx := strings.IndexByte(acc, '_')
	if idx <= 1 || idx >= len(acc)-1 {
		return 0, "", false
	}
	uid, err := strconv.ParseInt(acc[1:idx], 10, 64)
	if err != nil || uid <= 0 {
		return 0, "", false
	}
	return uid, acc[idx+1:], true
}

func formatUserScopedAccount(uid int64, alias string) string {
	return fmt.Sprintf("u%d_%s", uid, alias)
}

func UserOwnsAccount(uid int64, acc string) bool {
	ownerID, _, ok := parseUserScopedAccount(acc)
	return ok && ownerID == uid
}

func (c *ColabManager) SetDB(db *DBStore) {
	c.mu.Lock()
	c.db = db
	c.mu.Unlock()
}

func (c *ColabManager) SetMasterEmail(email string) {
	c.mu.Lock()
	c.masterEmail = strings.TrimSpace(email)
	c.mu.Unlock()
}

func (c *ColabManager) getMasterEmail() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.masterEmail
}

// resolveAccountRef resolves either a "u<uid>_<alias>" account or the single master admin account ("acc1"/"master") to (uid, alias) in MySQL.
func (c *ColabManager) resolveAccountRef(ctx context.Context, acc string) (int64, string, bool) {
	if uid, alias, ok := parseUserScopedAccount(acc); ok {
		return uid, alias, true
	}
	db := c.getDB()
	email := c.getMasterEmail()
	if db == nil || email == "" {
		return 0, "", false
	}
	var uid int64
	var alias string
	err := db.db.QueryRowContext(ctx,
		`SELECT owner_user_id, alias FROM google_accounts WHERE LOWER(email)=LOWER(?) ORDER BY is_primary DESC, id ASC LIMIT 1`,
		email).Scan(&uid, &alias)
	if err != nil {
		return 0, "", false
	}
	return uid, alias, true
}

func (c *ColabManager) getDB() *DBStore {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.db
}

func (c *ColabManager) lookupDBAccountID(ctx context.Context, uid int64, alias string) (int64, string, bool, error) {
	db := c.getDB()
	if db == nil {
		return 0, "", false, errors.New("MySQL 未启用")
	}
	var (
		id         int64
		email      string
		colabBound bool
	)
	err := db.db.QueryRowContext(ctx,
		`SELECT id, email, colab_bound FROM google_accounts WHERE owner_user_id=? AND alias=?`,
		uid, alias).Scan(&id, &email, &colabBound)
	return id, email, colabBound, err
}

func (c *ColabManager) hasDBAccountToken(uid int64, alias string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _, bound, err := c.lookupDBAccountID(ctx, uid, alias)
	return err == nil && bound
}

func (c *ColabManager) loadDBAccountToken(uid int64, alias string) (*ColabToken, error) {
	db := c.getDB()
	if db == nil {
		return nil, errors.New("MySQL 未启用")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	var (
		enc   sql.NullString
		email string
		sub   string
	)
	err := db.db.QueryRowContext(ctx,
		`SELECT colab_token_enc, email, google_sub FROM google_accounts WHERE owner_user_id=? AND alias=? AND colab_bound=1`,
		uid, alias).Scan(&enc, &email, &sub)
	if err != nil || !enc.Valid || enc.String == "" {
		return nil, errors.New("该账号尚未绑定 Colab 算力")
	}
	plain, err := db.Decrypt(enc.String)
	if err != nil {
		return nil, fmt.Errorf("解密 Colab 凭据失败: %w", err)
	}
	var tok ColabToken
	if err := json.Unmarshal([]byte(plain), &tok); err != nil || tok.RefreshToken == "" {
		return nil, errors.New("Colab 凭据格式无效，请重新绑定")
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
	if tok.Email == "" {
		tok.Email = email
	}
	if tok.Sub == "" {
		tok.Sub = sub
	}
	return &tok, nil
}

func (c *ColabManager) saveDBAccountToken(uid int64, alias string, tok *ColabToken) error {
	db := c.getDB()
	if db == nil {
		return errors.New("MySQL 未启用")
	}
	b, err := json.Marshal(tok)
	if err != nil {
		return err
	}
	enc, err := db.Encrypt(string(b))
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	_, err = db.db.ExecContext(ctx,
		`UPDATE google_accounts SET colab_token_enc=?, colab_updated_at=NOW() WHERE owner_user_id=? AND alias=?`,
		enc, uid, alias)
	return err
}

func (c *ColabManager) loadDBSessions(uid int64, alias string) map[string]*LocalSessionRecord {
	res := make(map[string]*LocalSessionRecord)
	db := c.getDB()
	if db == nil {
		return res
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	accID, _, _, err := c.lookupDBAccountID(ctx, uid, alias)
	if err != nil {
		return res
	}

	rows, err := db.db.QueryContext(ctx, `
		SELECT sid, endpoint, runtime_url, COALESCE(proxy_token_enc, ''), token_expires_at,
		       kernel_id, hardware, shape, variant, updated_at
		FROM colab_sessions WHERE google_account_id=?`, accID)
	if err != nil {
		return res
	}
	defer rows.Close()

	for rows.Next() {
		var (
			rec      LocalSessionRecord
			tokEnc   string
			expAt    sql.NullTime
			updated  time.Time
		)
		if err := rows.Scan(&rec.Name, &rec.Endpoint, &rec.URL, &tokEnc, &expAt,
			&rec.KernelID, &rec.Hardware, &rec.Shape, &rec.Variant, &updated); err != nil {
			continue
		}
		if tokEnc != "" {
			if plain, decErr := db.Decrypt(tokEnc); decErr == nil {
				rec.ProxyToken = plain
			}
		}
		if expAt.Valid {
			rec.TokenExpiresAt = expAt.Time
		}
		rec.UpdatedAt = updated
		rCopy := rec
		res[rec.Name] = &rCopy
	}
	return res
}

func (c *ColabManager) saveDBSessions(uid int64, alias string, data map[string]*LocalSessionRecord) {
	db := c.getDB()
	if db == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	accID, _, _, err := c.lookupDBAccountID(ctx, uid, alias)
	if err != nil {
		return
	}

	tx, err := db.db.BeginTx(ctx, nil)
	if err != nil {
		return
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `DELETE FROM colab_sessions WHERE google_account_id=?`, accID); err != nil {
		return
	}
	for sid, rec := range data {
		if rec == nil || rec.Endpoint == "" {
			continue
		}
		tokEnc, _ := db.Encrypt(rec.ProxyToken)
		var expAt any
		if !rec.TokenExpiresAt.IsZero() {
			expAt = rec.TokenExpiresAt
		}
		_, _ = tx.ExecContext(ctx, `
			INSERT INTO colab_sessions
				(user_id, google_account_id, sid, endpoint, runtime_url, proxy_token_enc, token_expires_at, kernel_id, hardware, shape, variant)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			uid, accID, sid, rec.Endpoint, rec.URL, tokEnc, expAt, rec.KernelID, rec.Hardware, rec.Shape, rec.Variant)
	}
	_ = tx.Commit()
}

// ListUserAccounts lists and refreshes all Colab-bound Google accounts belonging to uid.
func (c *ColabManager) ListUserAccounts(ctx context.Context, uid int64, forceRefresh bool) ([]AccountStatus, error) {
	db := c.getDB()
	if db == nil {
		return []AccountStatus{}, nil
	}
	rows, err := db.ListGoogleAccountsByOwner(ctx, uid)
	if err != nil {
		return nil, err
	}
	var scopedNames []string
	for _, r := range rows {
		if r.ColabBound {
			scopedNames = append(scopedNames, formatUserScopedAccount(uid, r.Alias))
		}
	}
	res := make([]AccountStatus, len(scopedNames))
	var wg sync.WaitGroup
	for i, acc := range scopedNames {
		c.mu.RLock()
		cached, ok := c.cache[acc]
		c.mu.RUnlock()
		if ok && !forceRefresh {
			res[i] = cached
			continue
		}
		wg.Add(1)
		go func(idx int, name string) {
			defer wg.Done()
			res[idx] = c.RefreshAccount(ctx, name)
		}(i, acc)
	}
	wg.Wait()
	return res, nil
}

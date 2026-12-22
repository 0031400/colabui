package main

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	_ "github.com/go-sql-driver/mysql"
)

var (
	ErrSubAccountCannotLogin = errors.New("该 Google 账号已作为子账号绑定，无法独立登录；如需独立使用，请先在主账号中解除绑定")
	ErrAccountAlreadyBound   = errors.New("该 Google 账号已被其他主账号绑定，无法重复绑定")
)

type UserRecord struct {
	ID          int64     `json:"id"`
	GoogleSub   string    `json:"google_sub"`
	Email       string    `json:"email"`
	Name        string    `json:"name"`
	AvatarURL   string    `json:"avatar_url,omitempty"`
	Role        string    `json:"role"`
	CreatedAt   time.Time `json:"created_at"`
	LastLoginAt time.Time `json:"last_login_at"`
}

type GoogleAccountRecord struct {
	ID            int64      `json:"id"`
	OwnerUserID   int64      `json:"owner_user_id"`
	GoogleSub     string     `json:"google_sub"`
	Alias         string     `json:"alias"`
	Email         string     `json:"email"`
	IsPrimary     bool       `json:"is_primary"`
	ColabBound    bool       `json:"colab_bound"`
	ColabTokenEnc string     `json:"-"`
	DriveBound    bool       `json:"drive_bound"`
	DriveTokenEnc string     `json:"-"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
	ColabUpdated  *time.Time `json:"colab_updated_at,omitempty"`
	DriveUpdated  *time.Time `json:"drive_updated_at,omitempty"`
}

type DBStore struct {
	db     *sql.DB
	encKey []byte
}

func OpenDBStore(dsn, encKeyHex string) (*DBStore, error) {
	if strings.TrimSpace(dsn) == "" {
		return nil, errors.New("mysql_dsn 未配置")
	}
	key, err := hex.DecodeString(strings.TrimSpace(encKeyHex))
	if err != nil || len(key) != 32 {
		return nil, errors.New("encryption_key 必须为 64 位十六进制（32 字节 AES-256 密钥）")
	}

	db, err := sql.Open("mysql", dsn)
	if err != nil {
		return nil, fmt.Errorf("open mysql: %w", err)
	}
	db.SetMaxOpenConns(25)
	db.SetMaxIdleConns(10)
	db.SetConnMaxLifetime(30 * time.Minute)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping mysql: %w", err)
	}

	s := &DBStore{db: db, encKey: key}
	if err := s.migrate(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate mysql: %w", err)
	}
	return s, nil
}

func (s *DBStore) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

func (s *DBStore) migrate(ctx context.Context) error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS users (
			id BIGINT AUTO_INCREMENT PRIMARY KEY,
			google_sub VARCHAR(64) NOT NULL,
			email VARCHAR(255) NOT NULL,
			name VARCHAR(128) NOT NULL DEFAULT '',
			avatar_url VARCHAR(512) NOT NULL DEFAULT '',
			role ENUM('user','admin') NOT NULL DEFAULT 'user',
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
			last_login_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			UNIQUE KEY uk_users_google_sub (google_sub),
			KEY idx_users_email (email)
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,

		`CREATE TABLE IF NOT EXISTS user_sessions (
			token_hash CHAR(64) PRIMARY KEY,
			user_id BIGINT NOT NULL,
			expires_at DATETIME NOT NULL,
			user_agent VARCHAR(255) NOT NULL DEFAULT '',
			ip VARCHAR(64) NOT NULL DEFAULT '',
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			KEY idx_sessions_user (user_id),
			KEY idx_sessions_exp (expires_at),
			CONSTRAINT fk_user_sessions_user FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,

		`CREATE TABLE IF NOT EXISTS google_accounts (
			id BIGINT AUTO_INCREMENT PRIMARY KEY,
			owner_user_id BIGINT NOT NULL,
			google_sub VARCHAR(64) NOT NULL,
			alias VARCHAR(32) NOT NULL,
			email VARCHAR(255) NOT NULL,
			is_primary TINYINT(1) NOT NULL DEFAULT 0,
			colab_bound TINYINT(1) NOT NULL DEFAULT 0,
			colab_token_enc MEDIUMTEXT NULL,
			colab_updated_at DATETIME NULL,
			drive_bound TINYINT(1) NOT NULL DEFAULT 0,
			drive_token_enc MEDIUMTEXT NULL,
			drive_updated_at DATETIME NULL,
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
			UNIQUE KEY uk_google_accounts_sub (google_sub),
			UNIQUE KEY uk_google_accounts_owner_alias (owner_user_id, alias),
			KEY idx_google_accounts_owner (owner_user_id),
			CONSTRAINT fk_google_accounts_owner FOREIGN KEY (owner_user_id) REFERENCES users(id) ON DELETE CASCADE
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,

		`CREATE TABLE IF NOT EXISTS user_storage_settings (
			user_id BIGINT PRIMARY KEY,
			storage_account_id BIGINT NULL,
			root_folder_id VARCHAR(128) NOT NULL DEFAULT '',
			root_folder_path VARCHAR(255) NOT NULL DEFAULT 'ColabUI',
			outputs_subpath VARCHAR(128) NOT NULL DEFAULT 'outputs',
			workflows_subpath VARCHAR(128) NOT NULL DEFAULT 'workflows',
			transcripts_subpath VARCHAR(128) NOT NULL DEFAULT 'transcripts',
			auto_sync_outputs TINYINT(1) NOT NULL DEFAULT 1,
			updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
			CONSTRAINT fk_storage_user FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE,
			CONSTRAINT fk_storage_account FOREIGN KEY (storage_account_id) REFERENCES google_accounts(id) ON DELETE SET NULL
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,

		`CREATE TABLE IF NOT EXISTS colab_sessions (
			id BIGINT AUTO_INCREMENT PRIMARY KEY,
			user_id BIGINT NOT NULL,
			google_account_id BIGINT NOT NULL,
			sid VARCHAR(32) NOT NULL,
			endpoint VARCHAR(128) NOT NULL DEFAULT '',
			runtime_url VARCHAR(512) NOT NULL DEFAULT '',
			proxy_token_enc TEXT NULL,
			token_expires_at DATETIME NULL,
			kernel_id VARCHAR(128) NOT NULL DEFAULT '',
			agent_token_hash CHAR(64) NOT NULL DEFAULT '',
			hardware VARCHAR(32) NOT NULL DEFAULT '',
			shape VARCHAR(32) NOT NULL DEFAULT 'Standard',
			variant VARCHAR(32) NOT NULL DEFAULT 'DEFAULT',
			proxy_enabled TINYINT(1) NOT NULL DEFAULT 0,
			keepalive_enabled TINYINT(1) NOT NULL DEFAULT 1,
			updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
			UNIQUE KEY uk_colab_sessions_acc_sid (google_account_id, sid),
			KEY idx_colab_sessions_user (user_id),
			CONSTRAINT fk_colab_sessions_user FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE,
			CONSTRAINT fk_colab_sessions_acc FOREIGN KEY (google_account_id) REFERENCES google_accounts(id) ON DELETE CASCADE
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,

		`CREATE TABLE IF NOT EXISTS tasks (
			id VARCHAR(64) PRIMARY KEY,
			user_id BIGINT NOT NULL,
			google_account_id BIGINT NULL,
			task_type ENUM('comfy_start','generate','download','whisper') NOT NULL,
			status VARCHAR(32) NOT NULL DEFAULT 'queued',
			summary VARCHAR(255) NOT NULL DEFAULT '',
			payload_json JSON NULL,
			result_json JSON NULL,
			error_msg TEXT NULL,
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			finished_at DATETIME NULL,
			KEY idx_tasks_user_created (user_id, created_at),
			CONSTRAINT fk_tasks_user FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE,
			CONSTRAINT fk_tasks_acc FOREIGN KEY (google_account_id) REFERENCES google_accounts(id) ON DELETE SET NULL
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,

		`CREATE TABLE IF NOT EXISTS system_settings (
			k VARCHAR(64) PRIMARY KEY,
			v TEXT NOT NULL,
			updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
	}

	for _, stmt := range stmts {
		if _, err := s.db.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}

func (s *DBStore) Encrypt(plaintext string) (string, error) {
	if plaintext == "" {
		return "", nil
	}
	block, err := aes.NewCipher(s.encKey)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}
	sealed := gcm.Seal(nonce, nonce, []byte(plaintext), nil)
	return base64.StdEncoding.EncodeToString(sealed), nil
}

func (s *DBStore) Decrypt(ciphertext string) (string, error) {
	if ciphertext == "" {
		return "", nil
	}
	raw, err := base64.StdEncoding.DecodeString(ciphertext)
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(s.encKey)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	if len(raw) < gcm.NonceSize() {
		return "", errors.New("ciphertext too short")
	}
	nonce, body := raw[:gcm.NonceSize()], raw[gcm.NonceSize():]
	plain, err := gcm.Open(nil, nonce, body, nil)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

func hashSessionToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// LoginOrRegisterGoogleUser enforces the core rule:
// - If google_sub is already bound as a sub-account (is_primary=0), login is rejected.
// - If google_sub exists as primary, updates profile/last_login and returns the user.
// - If google_sub is brand new, creates user + primary google_accounts row + default storage settings.
func (s *DBStore) LoginOrRegisterGoogleUser(ctx context.Context, sub, email, name, avatar string, isAdminEmail bool) (*UserRecord, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	var (
		ownerID   int64
		isPrimary bool
	)
	err = tx.QueryRowContext(ctx, `SELECT owner_user_id, is_primary FROM google_accounts WHERE google_sub = ? FOR UPDATE`, sub).Scan(&ownerID, &isPrimary)
	if err == nil {
		if !isPrimary {
			return nil, ErrSubAccountCannotLogin
		}
		_, err = tx.ExecContext(ctx, `UPDATE users SET email=?, name=?, avatar_url=?, last_login_at=NOW() WHERE id=?`, email, name, avatar, ownerID)
		if err != nil {
			return nil, err
		}
		_, _ = tx.ExecContext(ctx, `UPDATE google_accounts SET email=? WHERE google_sub=?`, email, sub)
		if err := tx.Commit(); err != nil {
			return nil, err
		}
		return s.GetUserByID(ctx, ownerID)
	} else if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}

	// New user registration
	role := "user"
	if isAdminEmail {
		role = "admin"
	} else {
		var cnt int
		if tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&cnt) == nil && cnt == 0 {
			role = "admin" // First registered user becomes admin
		}
	}

	res, err := tx.ExecContext(ctx, `INSERT INTO users (google_sub, email, name, avatar_url, role) VALUES (?, ?, ?, ?, ?)`,
		sub, email, name, avatar, role)
	if err != nil {
		return nil, err
	}
	uid, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}

	_, err = tx.ExecContext(ctx, `INSERT INTO google_accounts (owner_user_id, google_sub, alias, email, is_primary) VALUES (?, ?, 'main', ?, 1)`,
		uid, sub, email)
	if err != nil {
		return nil, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO user_storage_settings (user_id) VALUES (?)`, uid)
	if err != nil {
		return nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.GetUserByID(ctx, uid)
}

func (s *DBStore) GetUserByID(ctx context.Context, uid int64) (*UserRecord, error) {
	var u UserRecord
	err := s.db.QueryRowContext(ctx,
		`SELECT id, google_sub, email, name, avatar_url, role, created_at, last_login_at FROM users WHERE id = ?`, uid).
		Scan(&u.ID, &u.GoogleSub, &u.Email, &u.Name, &u.AvatarURL, &u.Role, &u.CreatedAt, &u.LastLoginAt)
	if err != nil {
		return nil, err
	}
	return &u, nil
}

func (s *DBStore) CreateSession(ctx context.Context, userID int64, ua, ip string, ttl time.Duration) (string, time.Time, error) {
	rawTok := randomHex(32)
	exp := time.Now().Add(ttl)
	if len(ua) > 250 {
		ua = ua[:250]
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO user_sessions (token_hash, user_id, expires_at, user_agent, ip) VALUES (?, ?, ?, ?, ?)`,
		hashSessionToken(rawTok), userID, exp, ua, ip)
	if err != nil {
		return "", time.Time{}, err
	}
	return rawTok, exp, nil
}

func (s *DBStore) GetUserBySessionToken(ctx context.Context, rawTok string) (*UserRecord, error) {
	if rawTok == "" {
		return nil, sql.ErrNoRows
	}
	var uid int64
	err := s.db.QueryRowContext(ctx,
		`SELECT user_id FROM user_sessions WHERE token_hash = ? AND expires_at > NOW()`,
		hashSessionToken(rawTok)).Scan(&uid)
	if err != nil {
		return nil, err
	}
	return s.GetUserByID(ctx, uid)
}

func (s *DBStore) DeleteSession(ctx context.Context, rawTok string) error {
	if rawTok == "" {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM user_sessions WHERE token_hash = ?`, hashSessionToken(rawTok))
	return err
}

func (s *DBStore) ListGoogleAccountsByOwner(ctx context.Context, ownerID int64) ([]GoogleAccountRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, owner_user_id, google_sub, alias, email, is_primary,
		       colab_bound, COALESCE(colab_token_enc, ''), colab_updated_at,
		       drive_bound, COALESCE(drive_token_enc, ''), drive_updated_at,
		       created_at, updated_at
		FROM google_accounts WHERE owner_user_id = ? ORDER BY is_primary DESC, id ASC`, ownerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []GoogleAccountRecord
	for rows.Next() {
		var r GoogleAccountRecord
		if err := rows.Scan(
			&r.ID, &r.OwnerUserID, &r.GoogleSub, &r.Alias, &r.Email, &r.IsPrimary,
			&r.ColabBound, &r.ColabTokenEnc, &r.ColabUpdated,
			&r.DriveBound, &r.DriveTokenEnc, &r.DriveUpdated,
			&r.CreatedAt, &r.UpdatedAt,
		); err != nil {
			return nil, err
		}
		list = append(list, r)
	}
	return list, rows.Err()
}

func (s *DBStore) DeleteUserCascade(ctx context.Context, uid int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM users WHERE id = ?`, uid)
	return err
}

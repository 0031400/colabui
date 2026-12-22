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
	"strconv"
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
			models_subpath VARCHAR(128) NOT NULL DEFAULT 'models',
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
	// Idempotent migration for existing deployments
	var colCnt int
	if err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM information_schema.COLUMNS
		WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'user_storage_settings' AND COLUMN_NAME = 'models_subpath'`).Scan(&colCnt); err == nil && colCnt == 0 {
		if _, err := s.db.ExecContext(ctx, `ALTER TABLE user_storage_settings ADD COLUMN models_subpath VARCHAR(128) NOT NULL DEFAULT 'models' AFTER root_folder_path`); err != nil {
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

	_, err = tx.ExecContext(ctx, `INSERT INTO google_accounts (owner_user_id, google_sub, alias, email, is_primary) VALUES (?, ?, '0', ?, 1)`,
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

type UserStorageSettings struct {
	UserID             int64  `json:"user_id"`
	StorageAccountID   *int64 `json:"storage_account_id"`
	RootFolderID       string `json:"root_folder_id"`
	RootFolderPath     string `json:"root_folder_path"`
	ModelsSubpath      string `json:"models_subpath"`
	OutputsSubpath     string `json:"outputs_subpath"`
	WorkflowsSubpath   string `json:"workflows_subpath"`
	TranscriptsSubpath string `json:"transcripts_subpath"`
	AutoSyncOutputs    bool   `json:"auto_sync_outputs"`
}

func (s *DBStore) GetGoogleAccountByID(ctx context.Context, ownerID, accID int64) (*GoogleAccountRecord, error) {
	var r GoogleAccountRecord
	err := s.db.QueryRowContext(ctx, `
		SELECT id, owner_user_id, google_sub, alias, email, is_primary,
		       colab_bound, COALESCE(colab_token_enc, ''), colab_updated_at,
		       drive_bound, COALESCE(drive_token_enc, ''), drive_updated_at,
		       created_at, updated_at
		FROM google_accounts WHERE id = ? AND owner_user_id = ?`, accID, ownerID).Scan(
		&r.ID, &r.OwnerUserID, &r.GoogleSub, &r.Alias, &r.Email, &r.IsPrimary,
		&r.ColabBound, &r.ColabTokenEnc, &r.ColabUpdated,
		&r.DriveBound, &r.DriveTokenEnc, &r.DriveUpdated,
		&r.CreatedAt, &r.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// UpsertBoundGoogleAccount enforces global google_sub exclusivity:
// - If google_sub is already owned by another user -> ErrAccountAlreadyBound
// - If google_sub is already owned by ownerID -> updates colab or drive token on that row
// - Otherwise inserts a new sub-account (is_primary=0) under ownerID
func (s *DBStore) UpsertBoundGoogleAccount(ctx context.Context, ownerID int64, sub, email, alias, bindKind, tokenEnc string) (*GoogleAccountRecord, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	var existingID, existingOwner int64
	err = tx.QueryRowContext(ctx, `SELECT id, owner_user_id FROM google_accounts WHERE google_sub = ? FOR UPDATE`, sub).
		Scan(&existingID, &existingOwner)
	if err == nil {
		if existingOwner != ownerID {
			return nil, ErrAccountAlreadyBound
		}
		if bindKind == "colab" {
			_, err = tx.ExecContext(ctx,
				`UPDATE google_accounts SET email=?, colab_bound=1, colab_token_enc=?, colab_updated_at=NOW() WHERE id=?`,
				email, tokenEnc, existingID)
		} else {
			_, err = tx.ExecContext(ctx,
				`UPDATE google_accounts SET email=?, drive_bound=1, drive_token_enc=?, drive_updated_at=NOW() WHERE id=?`,
				email, tokenEnc, existingID)
		}
		if err != nil {
			return nil, err
		}
		if err := tx.Commit(); err != nil {
			return nil, err
		}
		return s.GetGoogleAccountByID(ctx, ownerID, existingID)
	} else if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}

	// Primary account is always '0'; sub-accounts auto-increment from '1', '2', '3'...
	alias = strings.TrimSpace(alias)
	finalAlias := ""
	if alias != "" && alias != "auto" && alias != "0" && alias != "alt" && alias != "alt1" && alias != "drive" {
		var cnt int
		if tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM google_accounts WHERE owner_user_id=? AND alias=?`, ownerID, alias).Scan(&cnt) == nil && cnt == 0 {
			finalAlias = alias
		}
	}
	if finalAlias == "" {
		used := make(map[string]bool)
		if rws, qErr := tx.QueryContext(ctx, `SELECT alias FROM google_accounts WHERE owner_user_id=?`, ownerID); qErr == nil {
			for rws.Next() {
				var a string
				if rws.Scan(&a) == nil {
					used[a] = true
				}
			}
			_ = rws.Close()
		}
		for i := 1; i <= 9999; i++ {
			cand := strconv.Itoa(i)
			if !used[cand] {
				finalAlias = cand
				break
			}
		}
		if finalAlias == "" {
			finalAlias = fmt.Sprintf("%d", time.Now().Unix())
		}
	}

	var res sql.Result
	if bindKind == "colab" {
		res, err = tx.ExecContext(ctx, `
			INSERT INTO google_accounts (owner_user_id, google_sub, alias, email, is_primary, colab_bound, colab_token_enc, colab_updated_at)
			VALUES (?, ?, ?, ?, 0, 1, ?, NOW())`, ownerID, sub, finalAlias, email, tokenEnc)
	} else {
		res, err = tx.ExecContext(ctx, `
			INSERT INTO google_accounts (owner_user_id, google_sub, alias, email, is_primary, drive_bound, drive_token_enc, drive_updated_at)
			VALUES (?, ?, ?, ?, 0, 1, ?, NOW())`, ownerID, sub, finalAlias, email, tokenEnc)
	}
	if err != nil {
		return nil, err
	}
	newID, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.GetGoogleAccountByID(ctx, ownerID, newID)
}

func (s *DBStore) ClearAccountBinding(ctx context.Context, ownerID, accID int64, bindKind string) error {
	if bindKind == "colab" {
		_, err := s.db.ExecContext(ctx,
			`UPDATE google_accounts SET colab_bound=0, colab_token_enc=NULL, colab_updated_at=NULL WHERE id=? AND owner_user_id=?`,
			accID, ownerID)
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx,
		`UPDATE google_accounts SET drive_bound=0, drive_token_enc=NULL, drive_updated_at=NULL WHERE id=? AND owner_user_id=?`,
		accID, ownerID); err != nil {
		return err
	}
	_, _ = tx.ExecContext(ctx,
		`UPDATE user_storage_settings SET storage_account_id=NULL, root_folder_id='' WHERE user_id=? AND storage_account_id=?`,
		ownerID, accID)
	return tx.Commit()
}

func (s *DBStore) DeleteSubAccount(ctx context.Context, ownerID, accID int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM google_accounts WHERE id=? AND owner_user_id=? AND is_primary=0`, accID, ownerID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return errors.New("主登录账号不能作为小号删除（如需彻底注销请使用“注销账号”）")
	}
	return nil
}

func (s *DBStore) GetUserStorageSettings(ctx context.Context, uid int64) (*UserStorageSettings, error) {
	var st UserStorageSettings
	var accID sql.NullInt64
	err := s.db.QueryRowContext(ctx, `
		SELECT user_id, storage_account_id, root_folder_id, root_folder_path,
		       models_subpath, outputs_subpath, workflows_subpath, transcripts_subpath, auto_sync_outputs
		FROM user_storage_settings WHERE user_id=?`, uid).Scan(
		&st.UserID, &accID, &st.RootFolderID, &st.RootFolderPath,
		&st.ModelsSubpath, &st.OutputsSubpath, &st.WorkflowsSubpath, &st.TranscriptsSubpath, &st.AutoSyncOutputs,
	)
	if errors.Is(err, sql.ErrNoRows) {
		_, _ = s.db.ExecContext(ctx, `INSERT IGNORE INTO user_storage_settings (user_id) VALUES (?)`, uid)
		return &UserStorageSettings{
			UserID:             uid,
			RootFolderPath:     "ColabUI",
			ModelsSubpath:      "models",
			OutputsSubpath:     "outputs",
			WorkflowsSubpath:   "workflows",
			TranscriptsSubpath: "transcripts",
			AutoSyncOutputs:    true,
		}, nil
	}
	if err != nil {
		return nil, err
	}
	if accID.Valid {
		v := accID.Int64
		st.StorageAccountID = &v
	}
	return &st, nil
}

func (s *DBStore) SaveUserStorageSettings(ctx context.Context, st *UserStorageSettings) error {
	var accID any
	if st.StorageAccountID != nil && *st.StorageAccountID > 0 {
		accID = *st.StorageAccountID
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO user_storage_settings
			(user_id, storage_account_id, root_folder_id, root_folder_path, models_subpath, outputs_subpath, workflows_subpath, transcripts_subpath, auto_sync_outputs)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON DUPLICATE KEY UPDATE
			storage_account_id=VALUES(storage_account_id),
			root_folder_id=VALUES(root_folder_id),
			root_folder_path=VALUES(root_folder_path),
			models_subpath=VALUES(models_subpath),
			outputs_subpath=VALUES(outputs_subpath),
			workflows_subpath=VALUES(workflows_subpath),
			transcripts_subpath=VALUES(transcripts_subpath),
			auto_sync_outputs=VALUES(auto_sync_outputs)`,
		st.UserID, accID, st.RootFolderID, st.RootFolderPath,
		st.ModelsSubpath, st.OutputsSubpath, st.WorkflowsSubpath, st.TranscriptsSubpath, st.AutoSyncOutputs)
	return err
}

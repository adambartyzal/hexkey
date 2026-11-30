package store

import (
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
	_ "modernc.org/sqlite"
)

const (
	RoleAdmin  = "admin"  // Full access + /admin management
	RoleViewer = "viewer" // Read-only access to all documents and assets
	RoleUser   = "user"   // Read-only access only to assigned documents

	// InviteTTL is how long a single-use password setup invite link stays valid.
	InviteTTL = 7 * 24 * time.Hour
)

var (
	// ErrInvalidCredentials is returned when username or password does not match.
	ErrInvalidCredentials = errors.New("invalid username or password")
	// ErrInvalidInviteToken is returned when a setup invite token is missing, unknown, used, or expired.
	ErrInvalidInviteToken = errors.New("invite link is invalid or has expired")
)

// User represents a Hexkey account stored in SQLite.
type User struct {
	ID             int64
	Username       string
	Role           string
	HasPassword    bool
	SetupToken     string
	SetupExpiresAt int64
	CreatedAt      string
}

// HasValidInvite returns true if the user is pending setup and has a non-expired invite token.
func (u *User) HasValidInvite() bool {
	return u != nil && !u.HasPassword && u.SetupToken != "" && u.SetupExpiresAt > time.Now().Unix()
}

// IsAdmin returns true if the user has full administrative privileges.
func (u *User) IsAdmin() bool { return u != nil && u.Role == RoleAdmin }

// CanViewAll returns true if the user can view all documents (admin or viewer).
func (u *User) CanViewAll() bool {
	return u != nil && (u.Role == RoleAdmin || u.Role == RoleViewer)
}

// ValidRole checks whether role is one of admin, viewer, or user.
func ValidRole(role string) bool {
	return role == RoleAdmin || role == RoleViewer || role == RoleUser
}

// Store manages users, per-user document permissions, and application settings in SQLite.
type Store struct {
	db *sql.DB
}

// Open opens (or creates) the SQLite database at dbPath and runs schema migrations.
func Open(dbPath string) (*Store, error) {
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("open sqlite %q: %w", dbPath, err)
	}
	db.SetMaxOpenConns(1)

	if _, err := db.Exec(`PRAGMA foreign_keys = ON; PRAGMA journal_mode = WAL;`); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("configure sqlite pragmas: %w", err)
	}

	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// Close closes the underlying SQLite database.
func (s *Store) Close() error {
	if s.db != nil {
		return s.db.Close()
	}
	return nil
}

func (s *Store) migrate() error {
	const schema = `
CREATE TABLE IF NOT EXISTS users (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	username TEXT NOT NULL UNIQUE,
	password_hash TEXT NOT NULL DEFAULT '',
	is_admin INTEGER NOT NULL DEFAULT 0,
	role TEXT NOT NULL DEFAULT 'user',
	setup_token TEXT NOT NULL DEFAULT '',
	setup_expires_at INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS user_docs (
	user_id INTEGER NOT NULL,
	doc_path TEXT NOT NULL,
	PRIMARY KEY (user_id, doc_path),
	FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS settings (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
`
	if _, err := s.db.Exec(schema); err != nil {
		return fmt.Errorf("migrate sqlite schema: %w", err)
	}

	// Inspect existing columns so older databases upgrade seamlessly.
	cols := make(map[string]bool)
	rows, err := s.db.Query(`PRAGMA table_info(users)`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var (
			cid        int
			name, ctyp string
			notnull    int
			dflt       sql.NullString
			pk         int
		)
		if err := rows.Scan(&cid, &name, &ctyp, &notnull, &dflt, &pk); err == nil {
			cols[name] = true
		}
	}
	_ = rows.Close()

	if !cols["role"] {
		if _, err := s.db.Exec(`ALTER TABLE users ADD COLUMN role TEXT NOT NULL DEFAULT 'user'`); err != nil {
			return fmt.Errorf("add role column: %w", err)
		}
		if _, err := s.db.Exec(`UPDATE users SET role = 'admin' WHERE is_admin = 1`); err != nil {
			return fmt.Errorf("backfill admin roles: %w", err)
		}
	}
	if !cols["setup_token"] {
		if _, err := s.db.Exec(`ALTER TABLE users ADD COLUMN setup_token TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("add setup_token column: %w", err)
		}
	}
	if !cols["setup_expires_at"] {
		if _, err := s.db.Exec(`ALTER TABLE users ADD COLUMN setup_expires_at INTEGER NOT NULL DEFAULT 0`); err != nil {
			return fmt.Errorf("add setup_expires_at column: %w", err)
		}
	}
	return nil
}

func generateInviteToken() (string, int64, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", 0, fmt.Errorf("generate invite token: %w", err)
	}
	return hex.EncodeToString(b), time.Now().Add(InviteTTL).Unix(), nil
}

// CreateUser creates a new user without a password and generates a single-use invite token.
func (s *Store) CreateUser(username, role string) (*User, error) {
	username = strings.TrimSpace(username)
	if username == "" {
		return nil, errors.New("username cannot be empty")
	}
	if !ValidRole(role) {
		role = RoleUser
	}

	token, expiresAt, err := generateInviteToken()
	if err != nil {
		return nil, err
	}

	now := time.Now().UTC().Format(time.RFC3339)
	adminInt := 0
	if role == RoleAdmin {
		adminInt = 1
	}

	res, err := s.db.Exec(
		`INSERT INTO users (username, password_hash, is_admin, role, setup_token, setup_expires_at, created_at) VALUES (?, '', ?, ?, ?, ?, ?)`,
		username, adminInt, role, token, expiresAt, now,
	)
	if err != nil {
		return nil, fmt.Errorf("create user %q: %w", username, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	return &User{
		ID:             id,
		Username:       username,
		Role:           role,
		HasPassword:    false,
		SetupToken:     token,
		SetupExpiresAt: expiresAt,
		CreatedAt:      now,
	}, nil
}

// UpsertAdmin creates an admin user or updates the password & admin role if the user exists.
func (s *Store) UpsertAdmin(username, password string) error {
	username = strings.TrimSpace(username)
	if username == "" || password == "" {
		return errors.New("username and password are required")
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return fmt.Errorf("hash password: %w", err)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	_, err = s.db.Exec(`
		INSERT INTO users (username, password_hash, is_admin, role, setup_token, setup_expires_at, created_at)
		VALUES (?, ?, 1, 'admin', '', 0, ?)
		ON CONFLICT(username) DO UPDATE SET
			password_hash = excluded.password_hash,
			is_admin = 1,
			role = 'admin',
			setup_token = '',
			setup_expires_at = 0
	`, username, string(hash), now)
	return err
}

// GetUserBySetupToken resolves a valid, non-expired single-use invite token.
func (s *Store) GetUserBySetupToken(token string) (*User, error) {
	token = strings.TrimSpace(token)
	if len(token) < 32 {
		return nil, ErrInvalidInviteToken
	}

	var (
		u    User
		hash string
	)
	err := s.db.QueryRow(
		`SELECT id, username, password_hash, role, setup_token, setup_expires_at, created_at FROM users WHERE setup_token = ?`,
		token,
	).Scan(&u.ID, &u.Username, &hash, &u.Role, &u.SetupToken, &u.SetupExpiresAt, &u.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrInvalidInviteToken
	}
	if err != nil {
		return nil, err
	}
	if subtle.ConstantTimeCompare([]byte(u.SetupToken), []byte(token)) != 1 {
		return nil, ErrInvalidInviteToken
	}
	if hash != "" || u.SetupExpiresAt <= time.Now().Unix() {
		return nil, ErrInvalidInviteToken
	}
	u.HasPassword = false
	return &u, nil
}

// SetInitialPasswordByToken sets a password for the user matching a valid invite token
// and immediately invalidates the token so it cannot be reused.
func (s *Store) SetInitialPasswordByToken(token, password string) (*User, error) {
	u, err := s.GetUserBySetupToken(token)
	if err != nil {
		return nil, err
	}
	if len(password) < 4 {
		return nil, errors.New("password must be at least 4 characters")
	}

	newHash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return nil, err
	}
	res, err := s.db.Exec(
		`UPDATE users SET password_hash = ?, setup_token = '', setup_expires_at = 0 WHERE id = ? AND password_hash = '' AND setup_token = ?`,
		string(newHash), u.ID, u.SetupToken,
	)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrInvalidInviteToken
	}
	u.HasPassword = true
	u.SetupToken = ""
	u.SetupExpiresAt = 0
	return u, nil
}

// ClearPassword removes a user's password and generates a fresh single-use invite token.
func (s *Store) ClearPassword(userID int64) (string, error) {
	token, expiresAt, err := generateInviteToken()
	if err != nil {
		return "", err
	}
	_, err = s.db.Exec(
		`UPDATE users SET password_hash = '', setup_token = ?, setup_expires_at = ? WHERE id = ?`,
		token, expiresAt, userID,
	)
	if err != nil {
		return "", err
	}
	return token, nil
}

// UpdateRole changes a user's role (admin, viewer, or user).
func (s *Store) UpdateRole(userID int64, role string) error {
	if !ValidRole(role) {
		return errors.New("invalid role")
	}
	adminInt := 0
	if role == RoleAdmin {
		adminInt = 1
	}
	_, err := s.db.Exec(`UPDATE users SET role = ?, is_admin = ? WHERE id = ?`, role, adminInt, userID)
	return err
}

// Authenticate verifies username and password, returning the User on success.
// Accounts without a password return ErrInvalidCredentials so pending accounts cannot be enumerated.
func (s *Store) Authenticate(username, password string) (*User, error) {
	var (
		u    User
		hash string
	)
	err := s.db.QueryRow(
		`SELECT id, username, password_hash, role, created_at FROM users WHERE username = ?`,
		strings.TrimSpace(username),
	).Scan(&u.ID, &u.Username, &hash, &u.Role, &u.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrInvalidCredentials
	}
	if err != nil {
		return nil, err
	}
	if hash == "" {
		return nil, ErrInvalidCredentials
	}
	if err := bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)); err != nil {
		return nil, ErrInvalidCredentials
	}
	u.HasPassword = true
	return &u, nil
}

// GetUserByID fetches a user by primary key.
func (s *Store) GetUserByID(id int64) (*User, error) {
	var (
		u    User
		hash string
	)
	err := s.db.QueryRow(
		`SELECT id, username, password_hash, role, setup_token, setup_expires_at, created_at FROM users WHERE id = ?`,
		id,
	).Scan(&u.ID, &u.Username, &hash, &u.Role, &u.SetupToken, &u.SetupExpiresAt, &u.CreatedAt)
	if err != nil {
		return nil, err
	}
	u.HasPassword = hash != ""
	return &u, nil
}

// ListUsers returns all users ordered by role then username.
func (s *Store) ListUsers() ([]User, error) {
	rows, err := s.db.Query(`
		SELECT id, username, password_hash, role, setup_token, setup_expires_at, created_at
		FROM users
		ORDER BY CASE role WHEN 'admin' THEN 0 WHEN 'viewer' THEN 1 ELSE 2 END, username ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var users []User
	for rows.Next() {
		var u User
		var hash string
		if err := rows.Scan(&u.ID, &u.Username, &hash, &u.Role, &u.SetupToken, &u.SetupExpiresAt, &u.CreatedAt); err != nil {
			return nil, err
		}
		u.HasPassword = hash != ""
		users = append(users, u)
	}
	return users, rows.Err()
}

// DeleteUser removes a user and their document permissions.
func (s *Store) DeleteUser(userID int64) error {
	_, err := s.db.Exec(`DELETE FROM users WHERE id = ?`, userID)
	return err
}

// GetAllowedDocs returns the list of relative Markdown paths allowed for userID.
func (s *Store) GetAllowedDocs(userID int64) ([]string, error) {
	rows, err := s.db.Query(`SELECT doc_path FROM user_docs WHERE user_id = ? ORDER BY doc_path ASC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var docs []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		docs = append(docs, p)
	}
	return docs, rows.Err()
}

// SetAllowedDocs replaces all allowed document paths for userID inside a transaction.
func (s *Store) SetAllowedDocs(userID int64, docs []string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.Exec(`DELETE FROM user_docs WHERE user_id = ?`, userID); err != nil {
		return err
	}
	stmt, err := tx.Prepare(`INSERT OR IGNORE INTO user_docs (user_id, doc_path) VALUES (?, ?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()

	for _, d := range docs {
		d = strings.TrimSpace(d)
		if d == "" {
			continue
		}
		if _, err := stmt.Exec(userID, d); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// GetSetting reads a key from the settings table, returning "" if not found.
func (s *Store) GetSetting(key string) (string, error) {
	var val string
	err := s.db.QueryRow(`SELECT value FROM settings WHERE key = ?`, key).Scan(&val)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return val, err
}

// SetSetting upserts a key/value pair into the settings table.
func (s *Store) SetSetting(key, value string) error {
	_, err := s.db.Exec(
		`INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		key, value,
	)
	return err
}

// GetOrCreateSecret returns the HMAC session signing key. Uses HEXKEY_SECRET env var
// if set, otherwise generates and persists a random 32-byte key in SQLite.
func (s *Store) GetOrCreateSecret() ([]byte, error) {
	if env := strings.TrimSpace(os.Getenv("HEXKEY_SECRET")); env != "" {
		return []byte(env), nil
	}
	existing, err := s.GetSetting("session_secret")
	if err != nil {
		return nil, err
	}
	if existing != "" {
		if b, err := hex.DecodeString(existing); err == nil && len(b) >= 16 {
			return b, nil
		}
	}
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return nil, fmt.Errorf("generate session secret: %w", err)
	}
	if err := s.SetSetting("session_secret", hex.EncodeToString(buf)); err != nil {
		return nil, err
	}
	return buf, nil
}

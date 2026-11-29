package store

import (
	"crypto/rand"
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

// ErrInvalidCredentials is returned when username or password does not match.
var ErrInvalidCredentials = errors.New("invalid username or password")

// User represents a Hexkey account stored in SQLite.
type User struct {
	ID        int64
	Username  string
	IsAdmin   bool
	CreatedAt string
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
	// SQLite handles concurrent writers best with a single pooled connection.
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
	password_hash TEXT NOT NULL,
	is_admin INTEGER NOT NULL DEFAULT 0,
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
	return nil
}

// CreateUser creates a new user with a bcrypt-hashed password.
func (s *Store) CreateUser(username, password string, isAdmin bool) (*User, error) {
	username = strings.TrimSpace(username)
	if username == "" {
		return nil, errors.New("username cannot be empty")
	}
	if len(password) < 4 {
		return nil, errors.New("password must be at least 4 characters")
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return nil, fmt.Errorf("hash password: %w", err)
	}

	now := time.Now().UTC().Format(time.RFC3339)
	adminInt := 0
	if isAdmin {
		adminInt = 1
	}

	res, err := s.db.Exec(
		`INSERT INTO users (username, password_hash, is_admin, created_at) VALUES (?, ?, ?, ?)`,
		username, string(hash), adminInt, now,
	)
	if err != nil {
		return nil, fmt.Errorf("create user %q: %w", username, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	return &User{ID: id, Username: username, IsAdmin: isAdmin, CreatedAt: now}, nil
}

// UpsertAdmin creates an admin user or updates the password & admin flag if the user exists.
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
		INSERT INTO users (username, password_hash, is_admin, created_at)
		VALUES (?, ?, 1, ?)
		ON CONFLICT(username) DO UPDATE SET password_hash = excluded.password_hash, is_admin = 1
	`, username, string(hash), now)
	return err
}

// Authenticate verifies username and password, returning the User on success.
func (s *Store) Authenticate(username, password string) (*User, error) {
	var (
		u        User
		hash     string
		adminInt int
	)
	err := s.db.QueryRow(
		`SELECT id, username, password_hash, is_admin, created_at FROM users WHERE username = ?`,
		strings.TrimSpace(username),
	).Scan(&u.ID, &u.Username, &hash, &adminInt, &u.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrInvalidCredentials
	}
	if err != nil {
		return nil, err
	}
	if err := bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)); err != nil {
		return nil, ErrInvalidCredentials
	}
	u.IsAdmin = adminInt != 0
	return &u, nil
}

// GetUserByID fetches a user by primary key.
func (s *Store) GetUserByID(id int64) (*User, error) {
	var (
		u        User
		adminInt int
	)
	err := s.db.QueryRow(
		`SELECT id, username, is_admin, created_at FROM users WHERE id = ?`,
		id,
	).Scan(&u.ID, &u.Username, &adminInt, &u.CreatedAt)
	if err != nil {
		return nil, err
	}
	u.IsAdmin = adminInt != 0
	return &u, nil
}

// ListUsers returns all users ordered by admin status then username.
func (s *Store) ListUsers() ([]User, error) {
	rows, err := s.db.Query(`SELECT id, username, is_admin, created_at FROM users ORDER BY is_admin DESC, username ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var users []User
	for rows.Next() {
		var u User
		var adminInt int
		if err := rows.Scan(&u.ID, &u.Username, &adminInt, &u.CreatedAt); err != nil {
			return nil, err
		}
		u.IsAdmin = adminInt != 0
		users = append(users, u)
	}
	return users, rows.Err()
}

// UpdatePassword updates a user's password hash.
func (s *Store) UpdatePassword(userID int64, newPassword string) error {
	if len(newPassword) < 4 {
		return errors.New("password must be at least 4 characters")
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(newPassword), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`UPDATE users SET password_hash = ? WHERE id = ?`, string(hash), userID)
	return err
}

// DeleteUser removes a user and their document permissions.
func (s *Store) DeleteUser(userID int64) error {
	_, err := s.db.Exec(`DELETE FROM users WHERE id = ?`, userID)
	return err
}

// GetAllowedDocs returns the set of relative Markdown paths allowed for userID.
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

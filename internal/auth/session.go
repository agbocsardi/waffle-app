package auth

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

const sessionCookieName = "waffle_session"

// DefaultSessionLifetime is used when a cookie MaxAge is not configured.
const DefaultSessionLifetime = 30 * 24 * time.Hour // 30 days

type CookieConfig struct {
	Secure bool
	MaxAge int
}

// Session holds the authenticated user's data for the duration of a request.
type Session struct {
	Username string
}

// Store persists sessions in SQLite so they survive server restarts.
type Store struct {
	db *sql.DB
}

func NewStore(db *sql.DB) (*Store, error) {
	if db == nil {
		return nil, fmt.Errorf("db is required")
	}
	store := &Store{db: db}
	if err := store.createTable(); err != nil {
		return nil, fmt.Errorf("create sessions table: %w", err)
	}
	return store, nil
}

func (s *Store) createTable() error {
	_, err := s.db.Exec(`
		CREATE TABLE IF NOT EXISTS sessions (
			token      TEXT PRIMARY KEY,
			username   TEXT NOT NULL,
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			expires_at DATETIME NOT NULL
		);

		CREATE INDEX IF NOT EXISTS idx_sessions_expires
		ON sessions(expires_at);
	`)
	if err != nil {
		return fmt.Errorf("create sessions table: %w", err)
	}
	return nil
}

// Create generates a new session token and stores it with the configured lifetime.
func (s *Store) Create(username string) (string, error) {
	lifetime := DefaultSessionLifetime
	return s.CreateWithExpiry(username, lifetime)
}

// CreateWithExpiry generates a new session token that expires after the given duration.
func (s *Store) CreateWithExpiry(username string, lifetime time.Duration) (string, error) {
	token, err := generateToken()
	if err != nil {
		return "", fmt.Errorf("generate session token: %w", err)
	}

	expiresAt := time.Now().Add(lifetime)
	_, err = s.db.Exec(
		`INSERT INTO sessions (token, username, expires_at) VALUES (?, ?, ?)`,
		token, username, expiresAt,
	)
	if err != nil {
		return "", fmt.Errorf("insert session: %w", err)
	}

	slog.Info("session created", "username", username)
	return token, nil
}

// Get retrieves the session associated with the token, rejecting expired sessions.
func (s *Store) Get(token string) (*Session, bool) {
	var username string
	err := s.db.QueryRow(
		`SELECT username FROM sessions WHERE token = ? AND expires_at > ?`,
		token, time.Now(),
	).Scan(&username)
	if err != nil {
		if err != sql.ErrNoRows {
			slog.Error("failed to look up session", "error", err)
		}
		return nil, false
	}
	return &Session{Username: username}, true
}

// Delete removes a session token from the store.
func (s *Store) Delete(token string) error {
	_, err := s.db.Exec(`DELETE FROM sessions WHERE token = ?`, token)
	if err != nil {
		return fmt.Errorf("delete session: %w", err)
	}
	slog.Info("session deleted")
	return nil
}

// SetCookie writes the session cookie to the response.
func SetCookie(w http.ResponseWriter, token string) {
	SetCookieWithConfig(w, token, CookieConfig{})
}

func SetCookieWithConfig(w http.ResponseWriter, token string, config CookieConfig) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		Secure:   config.Secure,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   config.MaxAge,
	})
}

// ClearCookie removes the session cookie from the client.
func ClearCookie(w http.ResponseWriter) {
	ClearCookieWithConfig(w, CookieConfig{})
}

func ClearCookieWithConfig(w http.ResponseWriter, config CookieConfig) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   config.Secure,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
	})
}

// FromRequest extracts the session token from the request cookie.
func FromRequest(r *http.Request) (string, bool) {
	cookie, err := r.Cookie(sessionCookieName)
	if err != nil {
		return "", false
	}
	token := strings.TrimSpace(cookie.Value)
	if token == "" {
		return "", false
	}
	return token, true
}

func generateToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

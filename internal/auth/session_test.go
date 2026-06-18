package auth_test

import (
	"database/sql"
	"os"
	"testing"
	"time"
	"waffle-app/internal/auth"
	"waffle-app/internal/storage"
)

func setupSessionTest(t *testing.T) (*sql.DB, func()) {
	t.Helper()

	f, err := os.CreateTemp("", "waffle_session_test_*.db")
	if err != nil {
		t.Fatalf("create temp db: %v", err)
	}
	f.Close()

	db, err := storage.New(f.Name())
	if err != nil {
		t.Fatalf("open db: %v", err)
	}

	cleanup := func() {
		db.Close()
		os.Remove(f.Name())
	}

	return db.DB, cleanup
}

func TestCreateAndGetSession(t *testing.T) {
	db, cleanup := setupSessionTest(t)
	defer cleanup()

	store, err := auth.NewStore(db)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	token, err := store.Create("alice")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if token == "" {
		t.Fatal("expected non-empty token")
	}

	// A new store instance backed by the same DB should still find the session.
	store2, err := auth.NewStore(db)
	if err != nil {
		t.Fatalf("NewStore second instance: %v", err)
	}

	session, ok := store2.Get(token)
	if !ok {
		t.Fatal("expected session to exist")
	}
	if session.Username != "alice" {
		t.Errorf("expected username 'alice', got %q", session.Username)
	}
}

func TestGetSession_InvalidToken(t *testing.T) {
	db, cleanup := setupSessionTest(t)
	defer cleanup()

	store, err := auth.NewStore(db)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	_, ok := store.Get("invalid-token")
	if ok {
		t.Fatal("expected no session for invalid token")
	}
}

func TestSessionTokensAreUnique(t *testing.T) {
	db, cleanup := setupSessionTest(t)
	defer cleanup()

	store, err := auth.NewStore(db)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	token1, err := store.Create("alice")
	if err != nil {
		t.Fatalf("Create token1: %v", err)
	}
	token2, err := store.Create("bob")
	if err != nil {
		t.Fatalf("Create token2: %v", err)
	}

	if token1 == token2 {
		t.Error("tokens should be unique")
	}
}

func TestExpiredSessionIsNotReturned(t *testing.T) {
	db, cleanup := setupSessionTest(t)
	defer cleanup()

	_, err := db.Exec(`INSERT INTO sessions (token, username, expires_at) VALUES (?, ?, ?)`,
		"expired-token", "alice", time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatalf("insert expired session: %v", err)
	}

	store, err := auth.NewStore(db)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	if _, ok := store.Get("expired-token"); ok {
		t.Fatal("expected expired session to be rejected")
	}
}

func TestDeleteInvalidatesSession(t *testing.T) {
	db, cleanup := setupSessionTest(t)
	defer cleanup()

	store, err := auth.NewStore(db)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	token, err := store.Create("alice")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	if err := store.Delete(token); err != nil {
		t.Fatalf("Delete: %v", err)
	}

	_, ok := store.Get(token)
	if ok {
		t.Fatal("expected deleted session to be invalid")
	}
}

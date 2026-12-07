package storage_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"waffle-app/internal/storage"
)

func seedATPAccount(t *testing.T, db *storage.DB, did string) {
	t.Helper()
	if err := db.UpsertATPAccount(storage.ATPAccountRow{
		DID:           did,
		Handle:        "alice.test",
		PDSURL:        "https://pds-a.example.com",
		AccessJWTEnc:  []byte("sealed-access"),
		RefreshJWTEnc: []byte("sealed-refresh"),
	}); err != nil {
		t.Fatalf("UpsertATPAccount: %v", err)
	}
}

func TestUpsertGetATPAccount(t *testing.T) {
	db := newTestDB(t)
	seedATPAccount(t, db, "did:plc:alice")

	row, err := db.GetATPAccount("did:plc:alice")
	if err != nil {
		t.Fatalf("GetATPAccount: %v", err)
	}
	if row.DID != "did:plc:alice" || row.Handle != "alice.test" || row.PDSURL != "https://pds-a.example.com" {
		t.Fatalf("row = %+v", row)
	}
	if string(row.AccessJWTEnc) != "sealed-access" || string(row.RefreshJWTEnc) != "sealed-refresh" {
		t.Fatalf("tokens = %q, %q", row.AccessJWTEnc, row.RefreshJWTEnc)
	}
	if row.UpdatedAt.IsZero() {
		t.Fatal("updated_at was not populated")
	}

	if err := db.UpsertATPAccount(storage.ATPAccountRow{
		DID:           "did:plc:alice",
		Handle:        "alice.example",
		PDSURL:        "https://pds-b.example.com",
		AccessJWTEnc:  []byte("new-access"),
		RefreshJWTEnc: []byte("new-refresh"),
	}); err != nil {
		t.Fatalf("UpsertATPAccount (replace): %v", err)
	}

	row, err = db.GetATPAccount("did:plc:alice")
	if err != nil {
		t.Fatalf("GetATPAccount: %v", err)
	}
	if row.Handle != "alice.example" || row.PDSURL != "https://pds-b.example.com" {
		t.Fatalf("row was not replaced: %+v", row)
	}
	if string(row.AccessJWTEnc) != "new-access" {
		t.Fatalf("tokens were not replaced: %q", row.AccessJWTEnc)
	}

	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM atp_accounts WHERE did = ?`, "did:plc:alice").Scan(&count); err != nil {
		t.Fatalf("count accounts: %v", err)
	}
	if count != 1 {
		t.Fatalf("upsert created %d rows, want 1", count)
	}
}

func TestGetATPAccountMissing(t *testing.T) {
	db := newTestDB(t)
	if _, err := db.GetATPAccount("did:plc:nobody"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("err = %v, want sql.ErrNoRows", err)
	}
}

func TestClearATPAccountTokensKeepsAccount(t *testing.T) {
	db := newTestDB(t)
	seedATPAccount(t, db, "did:plc:alice")

	// A conversation owned by the account must survive the token purge, since
	// atp_conversations.owner_did references the account row.
	if _, err := db.Exec(
		`INSERT INTO atp_conversations (id, space_uri, owner_did, title, invite_code)
		 VALUES (?, ?, ?, ?, ?)`,
		"conv-1", "at://did:plc:alice/space/app.waffle.conversation/abc", "did:plc:alice", "Family", "happy-blue-waffle",
	); err != nil {
		t.Fatalf("insert conversation: %v", err)
	}

	if err := db.ClearATPAccountTokens("did:plc:alice"); err != nil {
		t.Fatalf("ClearATPAccountTokens: %v", err)
	}

	row, err := db.GetATPAccount("did:plc:alice")
	if err != nil {
		t.Fatalf("account row was deleted: %v", err)
	}
	if len(row.AccessJWTEnc) != 0 || len(row.RefreshJWTEnc) != 0 {
		t.Fatalf("tokens were not cleared: %+v", row)
	}
	if _, err := db.GetATPConversation("conv-1"); err != nil {
		t.Fatalf("conversation did not survive the token purge: %v", err)
	}

	// Clearing a DID that does not exist is not an error.
	if err := db.ClearATPAccountTokens("did:plc:nobody"); err != nil {
		t.Fatalf("ClearATPAccountTokens(missing): %v", err)
	}
}

func TestATPSessionLifecycle(t *testing.T) {
	db := newTestDB(t)
	seedATPAccount(t, db, "did:plc:alice")

	now := time.Now()
	if err := db.CreateATPSession("hash-1", "did:plc:alice", now.Add(time.Hour)); err != nil {
		t.Fatalf("CreateATPSession: %v", err)
	}

	did, ok, err := db.GetATPSession("hash-1", now)
	if err != nil {
		t.Fatalf("GetATPSession: %v", err)
	}
	if !ok || did != "did:plc:alice" {
		t.Fatalf("GetATPSession = %q, %v", did, ok)
	}

	// Unknown and expired sessions both report ok == false without an error.
	if _, ok, err := db.GetATPSession("hash-unknown", now); err != nil || ok {
		t.Fatalf("unknown session: ok=%v err=%v", ok, err)
	}
	if _, ok, err := db.GetATPSession("hash-1", now.Add(2*time.Hour)); err != nil || ok {
		t.Fatalf("expired session: ok=%v err=%v", ok, err)
	}

	if err := db.DeleteATPSession("hash-1"); err != nil {
		t.Fatalf("DeleteATPSession: %v", err)
	}
	if _, ok, _ := db.GetATPSession("hash-1", now); ok {
		t.Fatal("session survived delete")
	}
	if err := db.DeleteATPSession("hash-1"); err != nil {
		t.Fatalf("DeleteATPSession(missing): %v", err)
	}
}

func TestCreateATPSessionReplacesSameToken(t *testing.T) {
	db := newTestDB(t)
	seedATPAccount(t, db, "did:plc:alice")
	now := time.Now()

	if err := db.CreateATPSession("hash-1", "did:plc:alice", now.Add(time.Hour)); err != nil {
		t.Fatalf("CreateATPSession: %v", err)
	}
	if err := db.CreateATPSession("hash-1", "did:plc:alice", now.Add(2*time.Hour)); err != nil {
		t.Fatalf("CreateATPSession (replace): %v", err)
	}

	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM atp_sessions`).Scan(&count); err != nil {
		t.Fatalf("count sessions: %v", err)
	}
	if count != 1 {
		t.Fatalf("sessions = %d, want 1", count)
	}
	if _, ok, _ := db.GetATPSession("hash-1", now.Add(90*time.Minute)); !ok {
		t.Fatal("session expiry was not replaced")
	}
}

func TestDeleteATPSessionsForDID(t *testing.T) {
	db := newTestDB(t)
	seedATPAccount(t, db, "did:plc:alice")
	seedATPAccount(t, db, "did:plc:bob")
	now := time.Now()
	expiry := now.Add(time.Hour)

	for _, s := range []struct{ hash, did string }{
		{"hash-1", "did:plc:alice"},
		{"hash-2", "did:plc:alice"},
		{"hash-3", "did:plc:bob"},
	} {
		if err := db.CreateATPSession(s.hash, s.did, expiry); err != nil {
			t.Fatalf("CreateATPSession(%s): %v", s.hash, err)
		}
	}

	if err := db.DeleteATPSessionsForDID("did:plc:alice"); err != nil {
		t.Fatalf("DeleteATPSessionsForDID: %v", err)
	}

	for _, hash := range []string{"hash-1", "hash-2"} {
		if _, ok, _ := db.GetATPSession(hash, now); ok {
			t.Fatalf("%s survived the per-DID delete", hash)
		}
	}
	if _, ok, _ := db.GetATPSession("hash-3", now); !ok {
		t.Fatal("another account's session was deleted")
	}
}

func TestATPSessionsAreSeparateFromSQLiteSessions(t *testing.T) {
	db := newTestDB(t)
	seedATPAccount(t, db, "did:plc:alice")
	now := time.Now()

	if err := db.CreateATPSession("atp-hash", "did:plc:alice", now.Add(time.Hour)); err != nil {
		t.Fatalf("CreateATPSession: %v", err)
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sessions`).Scan(&count); err != nil {
		t.Fatalf("count sqlite sessions: %v", err)
	}
	if count != 0 {
		t.Fatalf("sqlite sessions table has %d rows after an AT Protocol sign-in", count)
	}

	if _, err := db.Exec(
		`INSERT INTO sessions (token, username, expires_at) VALUES (?, ?, ?)`,
		"sqlite-token", "alice", now.Add(time.Hour),
	); err != nil {
		t.Fatalf("insert sqlite session: %v", err)
	}
	if _, ok, _ := db.GetATPSession("sqlite-token", now); ok {
		t.Fatal("an AT Protocol session resolved from the sqlite sessions table")
	}
	if _, ok, _ := db.GetATPSession("atp-hash", now); !ok {
		t.Fatal("sqlite session activity disturbed the AT Protocol session")
	}

	// Deleting every AT Protocol session must leave the SQLite backend alone.
	if err := db.DeleteATPSessionsForDID("did:plc:alice"); err != nil {
		t.Fatalf("DeleteATPSessionsForDID: %v", err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM sessions`).Scan(&count); err != nil {
		t.Fatalf("count sqlite sessions: %v", err)
	}
	if count != 1 {
		t.Fatalf("sqlite sessions = %d, want 1", count)
	}
}

func TestATPSessionsCascadeWithAccount(t *testing.T) {
	db := newTestDB(t)
	seedATPAccount(t, db, "did:plc:alice")
	if err := db.CreateATPSession("hash-1", "did:plc:alice", time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("CreateATPSession: %v", err)
	}

	if _, err := db.Exec(`DELETE FROM atp_accounts WHERE did = ?`, "did:plc:alice"); err != nil {
		t.Fatalf("delete account: %v", err)
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM atp_sessions`).Scan(&count); err != nil {
		t.Fatalf("count sessions: %v", err)
	}
	if count != 0 {
		t.Fatalf("sessions = %d, want 0 after the account row was deleted", count)
	}
}

func TestATPAccountDefaultsToPasswordAuthKind(t *testing.T) {
	db := newTestDB(t)
	seedATPAccount(t, db, "did:plc:alice")

	row, err := db.GetATPAccount("did:plc:alice")
	if err != nil {
		t.Fatalf("GetATPAccount: %v", err)
	}
	if row.AuthKind != "password" {
		t.Fatalf("AuthKind = %q, want password", row.AuthKind)
	}
	if row.OAuthIssuer != "" || row.DPoPKeyEnc != nil || !row.AccessExpiresAt.IsZero() {
		t.Fatalf("unexpected OAuth fields %+v", row)
	}
}

func TestATPAccountOAuthFieldsRoundTrip(t *testing.T) {
	db := newTestDB(t)
	expires := time.Date(2026, 5, 1, 12, 30, 0, 0, time.UTC)

	if err := db.UpsertATPAccount(storage.ATPAccountRow{
		DID:             "did:plc:alice",
		Handle:          "alice.test",
		PDSURL:          "https://pds-a.example.com",
		AccessJWTEnc:    []byte("sealed-access"),
		RefreshJWTEnc:   []byte("sealed-refresh"),
		AuthKind:        "oauth",
		OAuthIssuer:     "https://issuer.example.com",
		DPoPKeyEnc:      []byte("sealed-dpop"),
		AccessExpiresAt: expires,
	}); err != nil {
		t.Fatalf("UpsertATPAccount: %v", err)
	}

	row, err := db.GetATPAccount("did:plc:alice")
	if err != nil {
		t.Fatalf("GetATPAccount: %v", err)
	}
	if row.AuthKind != "oauth" {
		t.Fatalf("AuthKind = %q, want oauth", row.AuthKind)
	}
	if row.OAuthIssuer != "https://issuer.example.com" {
		t.Fatalf("OAuthIssuer = %q", row.OAuthIssuer)
	}
	if string(row.DPoPKeyEnc) != "sealed-dpop" {
		t.Fatalf("DPoPKeyEnc = %q", row.DPoPKeyEnc)
	}
	if !row.AccessExpiresAt.Equal(expires) {
		t.Fatalf("AccessExpiresAt = %v, want %v", row.AccessExpiresAt, expires)
	}

	// A plain password sign-in replaces the OAuth session it supersedes.
	if err := db.UpsertATPAccount(storage.ATPAccountRow{
		DID:           "did:plc:alice",
		Handle:        "alice.test",
		PDSURL:        "https://pds-a.example.com",
		AccessJWTEnc:  []byte("pw-access"),
		RefreshJWTEnc: []byte("pw-refresh"),
	}); err != nil {
		t.Fatalf("UpsertATPAccount (password): %v", err)
	}

	row, err = db.GetATPAccount("did:plc:alice")
	if err != nil {
		t.Fatalf("GetATPAccount: %v", err)
	}
	if row.AuthKind != "password" || row.OAuthIssuer != "" {
		t.Fatalf("sign-in kind not replaced: %+v", row)
	}
	if row.DPoPKeyEnc != nil || !row.AccessExpiresAt.IsZero() {
		t.Fatalf("OAuth secrets survived a password upsert: %+v", row)
	}
}

func TestClearATPAccountTokensClearsOAuthSecrets(t *testing.T) {
	db := newTestDB(t)
	if err := db.UpsertATPAccount(storage.ATPAccountRow{
		DID:             "did:plc:alice",
		Handle:          "alice.test",
		PDSURL:          "https://pds-a.example.com",
		AccessJWTEnc:    []byte("sealed-access"),
		RefreshJWTEnc:   []byte("sealed-refresh"),
		AuthKind:        "oauth",
		OAuthIssuer:     "https://issuer.example.com",
		DPoPKeyEnc:      []byte("sealed-dpop"),
		AccessExpiresAt: time.Now().UTC().Add(time.Hour),
	}); err != nil {
		t.Fatalf("UpsertATPAccount: %v", err)
	}

	if err := db.ClearATPAccountTokens("did:plc:alice"); err != nil {
		t.Fatalf("ClearATPAccountTokens: %v", err)
	}

	row, err := db.GetATPAccount("did:plc:alice")
	if err != nil {
		t.Fatalf("GetATPAccount: %v", err)
	}
	if len(row.AccessJWTEnc) != 0 || len(row.RefreshJWTEnc) != 0 {
		t.Fatalf("tokens were not cleared: %+v", row)
	}
	if row.DPoPKeyEnc != nil {
		t.Fatalf("DPoP key survived the purge: %q", row.DPoPKeyEnc)
	}
	if !row.AccessExpiresAt.IsZero() {
		t.Fatalf("access expiry survived the purge: %v", row.AccessExpiresAt)
	}
}

func TestPurgeExpiredATPSessions(t *testing.T) {
	db := newTestDB(t)
	seedATPAccount(t, db, "did:plc:alice")

	now := time.Now().UTC().Truncate(time.Second)
	for tokenHash, expiresAt := range map[string]time.Time{
		"hash-expired":  now.Add(-time.Hour),
		"hash-boundary": now,
		"hash-future":   now.Add(time.Hour),
	} {
		if err := db.CreateATPSession(tokenHash, "did:plc:alice", expiresAt); err != nil {
			t.Fatalf("CreateATPSession(%s): %v", tokenHash, err)
		}
	}

	deleted, err := db.PurgeExpiredATPSessions(context.Background(), now)
	if err != nil {
		t.Fatalf("PurgeExpiredATPSessions: %v", err)
	}
	if deleted != 2 {
		t.Fatalf("deleted = %d, want 2", deleted)
	}

	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM atp_sessions`).Scan(&count); err != nil {
		t.Fatalf("count sessions: %v", err)
	}
	if count != 1 {
		t.Fatalf("sessions = %d, want only the unexpired one", count)
	}
	if _, ok, err := db.GetATPSession("hash-future", now); err != nil || !ok {
		t.Fatalf("future session was purged: ok=%v err=%v", ok, err)
	}

	// A second run has nothing left to delete.
	deleted, err = db.PurgeExpiredATPSessions(context.Background(), now)
	if err != nil {
		t.Fatalf("PurgeExpiredATPSessions (second): %v", err)
	}
	if deleted != 0 {
		t.Fatalf("deleted = %d on an already purged table, want 0", deleted)
	}
}

func TestATPSessionsExpiryIndex(t *testing.T) {
	db := newTestDB(t)

	rows, err := db.Query(`PRAGMA index_list(atp_sessions)`)
	if err != nil {
		t.Fatalf("PRAGMA index_list: %v", err)
	}
	defer rows.Close()

	var names []string
	for rows.Next() {
		var (
			seq     int
			name    string
			unique  int
			origin  string
			partial int
		)
		if err := rows.Scan(&seq, &name, &unique, &origin, &partial); err != nil {
			t.Fatalf("scan index list: %v", err)
		}
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("index list rows: %v", err)
	}

	for _, name := range names {
		if name == "idx_atp_sessions_exp" {
			return
		}
	}
	t.Fatalf("indexes = %v, want idx_atp_sessions_exp", names)
}

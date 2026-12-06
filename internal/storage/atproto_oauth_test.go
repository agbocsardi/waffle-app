package storage_test

import (
	"database/sql"
	"errors"
	"testing"
	"time"

	"waffle-app/internal/storage"
)

func seedOAuthState(hash string, expiresAt time.Time) storage.ATPOAuthState {
	return storage.ATPOAuthState{
		StateHash:   hash,
		ClientID:    "https://waffle.example.com/oauth-client-metadata.json",
		Issuer:      "https://issuer.example.com",
		ExpectedDID: "did:plc:alice",
		PDSURL:      "https://pds-a.example.com",
		RedirectURI: "https://waffle.example.com/atproto/oauth/callback",
		InviteCode:  "happy-blue-waffle",
		DPoPNonce:   "nonce-1",
		VerifierEnc: []byte("sealed-verifier"),
		DPoPKeyEnc:  []byte("sealed-dpop"),
		// Expiry is stored as Unix seconds, so the round trip is second-precise.
		ExpiresAt: expiresAt.UTC().Truncate(time.Second),
	}
}

func TestCreateConsumeATPOAuthState(t *testing.T) {
	db := newTestDB(t)
	now := time.Now().UTC()
	want := seedOAuthState("hash-1", now.Add(10*time.Minute))

	if err := db.CreateATPOAuthState(want, now); err != nil {
		t.Fatalf("CreateATPOAuthState: %v", err)
	}

	got, err := db.ConsumeATPOAuthState("hash-1", now)
	if err != nil {
		t.Fatalf("ConsumeATPOAuthState: %v", err)
	}
	if got.StateHash != want.StateHash || got.ClientID != want.ClientID || got.Issuer != want.Issuer {
		t.Fatalf("state identity = %+v", got)
	}
	if got.ExpectedDID != want.ExpectedDID || got.PDSURL != want.PDSURL || got.RedirectURI != want.RedirectURI {
		t.Fatalf("state targets = %+v", got)
	}
	if got.InviteCode != want.InviteCode || got.DPoPNonce != want.DPoPNonce {
		t.Fatalf("state extras = %+v", got)
	}
	if string(got.VerifierEnc) != "sealed-verifier" || string(got.DPoPKeyEnc) != "sealed-dpop" {
		t.Fatalf("sealed fields = %q, %q", got.VerifierEnc, got.DPoPKeyEnc)
	}
	if !got.ExpiresAt.Equal(want.ExpiresAt) {
		t.Fatalf("ExpiresAt = %v, want %v", got.ExpiresAt, want.ExpiresAt)
	}

	// The state is read once: a replayed callback finds nothing.
	if _, err := db.ConsumeATPOAuthState("hash-1", now); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("second consume = %v, want sql.ErrNoRows", err)
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM atp_oauth_states`).Scan(&count); err != nil {
		t.Fatalf("count states: %v", err)
	}
	if count != 0 {
		t.Fatalf("states = %d after consume, want 0", count)
	}
}

func TestConsumeATPOAuthStateRejectsExpired(t *testing.T) {
	db := newTestDB(t)
	now := time.Now().UTC()

	if err := db.CreateATPOAuthState(seedOAuthState("hash-1", now.Add(time.Minute)), now); err != nil {
		t.Fatalf("CreateATPOAuthState: %v", err)
	}

	// Expired by the time the callback arrives: the row is deleted and never
	// returned as usable, so a late callback cannot sign anyone in.
	if _, err := db.ConsumeATPOAuthState("hash-1", now.Add(2*time.Minute)); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expired consume = %v, want sql.ErrNoRows", err)
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM atp_oauth_states`).Scan(&count); err != nil {
		t.Fatalf("count states: %v", err)
	}
	if count != 0 {
		t.Fatalf("expired state row was not deleted: %d rows", count)
	}

	if _, err := db.ConsumeATPOAuthState("hash-unknown", now); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("unknown consume = %v, want sql.ErrNoRows", err)
	}
}

// seedOAuthStates bulk-inserts pending states so the capacity ceiling can be
// exercised without ten thousand round trips.
func seedOAuthStates(t *testing.T, db *storage.DB, prefix string, n int, expiresAt time.Time) {
	t.Helper()
	_, err := db.Exec(`
		WITH RECURSIVE seq(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM seq WHERE i < ?)
		INSERT INTO atp_oauth_states (
			state_hash, client_id, issuer, redirect_uri,
			pkce_verifier_enc, dpop_key_enc, expires_at
		)
		SELECT ? || i, 'client', 'https://issuer.example.com', 'https://waffle.example.com/cb',
		       X'01', X'02', ?
		FROM seq
	`, n, prefix, expiresAt.UTC().Unix())
	if err != nil {
		t.Fatalf("bulk insert oauth states: %v", err)
	}
}

func TestCreateATPOAuthStateSweepsExpired(t *testing.T) {
	db := newTestDB(t)
	now := time.Now().UTC()

	seedOAuthStates(t, db, "expired-", 5, now.Add(-time.Minute))
	if err := db.CreateATPOAuthState(seedOAuthState("hash-1", now.Add(10*time.Minute)), now); err != nil {
		t.Fatalf("CreateATPOAuthState: %v", err)
	}

	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM atp_oauth_states`).Scan(&count); err != nil {
		t.Fatalf("count states: %v", err)
	}
	if count != 1 {
		t.Fatalf("states = %d after sweep, want 1", count)
	}
}

func TestCreateATPOAuthStateEnforcesCapacity(t *testing.T) {
	db := newTestDB(t)
	now := time.Now().UTC()
	live := now.Add(10 * time.Minute)

	// One below the ceiling still accepts a new login, after purging the expired
	// backlog seeded alongside it.
	seedOAuthStates(t, db, "live-", storage.MaxPendingOAuthStates-1, live)
	seedOAuthStates(t, db, "expired-", 100, now.Add(-time.Minute))
	if err := db.CreateATPOAuthState(seedOAuthState("hash-1", live), now); err != nil {
		t.Fatalf("CreateATPOAuthState below the ceiling: %v", err)
	}

	// At the ceiling the new login is refused, and the refusal leaves the table
	// exactly as it was.
	if err := db.CreateATPOAuthState(seedOAuthState("hash-2", live), now); !errors.Is(err, storage.ErrOAuthStateCapacity) {
		t.Fatalf("CreateATPOAuthState at the ceiling = %v, want ErrOAuthStateCapacity", err)
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM atp_oauth_states`).Scan(&count); err != nil {
		t.Fatalf("count states: %v", err)
	}
	if count != storage.MaxPendingOAuthStates {
		t.Fatalf("states = %d, want %d", count, storage.MaxPendingOAuthStates)
	}
	if _, err := db.ConsumeATPOAuthState("hash-2", now); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("rejected state was stored: %v", err)
	}
}

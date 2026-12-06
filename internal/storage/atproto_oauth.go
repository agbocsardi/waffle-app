package storage

import (
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// ATPOAuthState is one pending AT Protocol OAuth login, keyed by the hash of the
// state parameter so the database never holds the value a browser can replay.
// The PKCE verifier and the DPoP key stay sealed until the callback consumes
// them, and consuming them deletes the row.
type ATPOAuthState struct {
	StateHash   string
	ClientID    string
	Issuer      string
	ExpectedDID string
	PDSURL      string
	RedirectURI string
	InviteCode  string
	DPoPNonce   string
	VerifierEnc []byte
	DPoPKeyEnc  []byte
	ExpiresAt   time.Time
}

// ErrOAuthStateCapacity reports that too many logins are already pending.
var ErrOAuthStateCapacity = errors.New("storage: too many pending oauth logins")

// MaxPendingOAuthStates bounds how many unfinished logins the table may hold, so
// unauthenticated clients cannot grow it without limit.
const MaxPendingOAuthStates = 10000

// CreateATPOAuthState stores one pending login. Expired states are swept and the
// capacity ceiling is enforced in the same transaction as the insert, so a burst
// of callbacks cannot push the table past the bound.
func (db *DB) CreateATPOAuthState(s ATPOAuthState, now time.Time) error {
	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("create atproto oauth state: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.Exec(
		`DELETE FROM atp_oauth_states WHERE expires_at <= ?`, now.UTC().Unix(),
	); err != nil {
		return fmt.Errorf("create atproto oauth state: %w", err)
	}

	var count int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM atp_oauth_states`).Scan(&count); err != nil {
		return fmt.Errorf("create atproto oauth state: %w", err)
	}
	if count >= MaxPendingOAuthStates {
		return ErrOAuthStateCapacity
	}

	if _, err := tx.Exec(`
		INSERT INTO atp_oauth_states (
			state_hash, client_id, issuer, expected_did, pds_url, redirect_uri,
			invite_code, dpop_nonce, pkce_verifier_enc, dpop_key_enc, expires_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		s.StateHash, s.ClientID, s.Issuer, s.ExpectedDID, s.PDSURL, s.RedirectURI,
		s.InviteCode, s.DPoPNonce, s.VerifierEnc, s.DPoPKeyEnc, s.ExpiresAt.UTC().Unix(),
	); err != nil {
		return fmt.Errorf("create atproto oauth state: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("create atproto oauth state: %w", err)
	}
	return nil
}

// ConsumeATPOAuthState deletes and returns the pending login for stateHash. A
// single DELETE ... RETURNING makes the read-once guarantee atomic, so a replayed
// state cannot be resolved twice. It returns sql.ErrNoRows for an unknown state
// and for one that had already expired, and an expired row is gone either way.
func (db *DB) ConsumeATPOAuthState(stateHash string, now time.Time) (*ATPOAuthState, error) {
	row := db.QueryRow(`
		DELETE FROM atp_oauth_states WHERE state_hash = ?
		RETURNING state_hash, client_id, issuer, expected_did, pds_url, redirect_uri,
		          invite_code, dpop_nonce, pkce_verifier_enc, dpop_key_enc, expires_at
	`, stateHash)

	s := &ATPOAuthState{}
	var expiresAt int64
	if err := row.Scan(
		&s.StateHash, &s.ClientID, &s.Issuer, &s.ExpectedDID, &s.PDSURL, &s.RedirectURI,
		&s.InviteCode, &s.DPoPNonce, &s.VerifierEnc, &s.DPoPKeyEnc, &expiresAt,
	); err != nil {
		if err == sql.ErrNoRows {
			return nil, sql.ErrNoRows
		}
		return nil, fmt.Errorf("consume atproto oauth state: %w", err)
	}
	if expiresAt <= now.UTC().Unix() {
		return nil, sql.ErrNoRows
	}
	s.ExpiresAt = time.Unix(expiresAt, 0).UTC()
	return s, nil
}

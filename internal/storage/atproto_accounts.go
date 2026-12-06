package storage

import (
	"database/sql"
	"fmt"
	"time"
)

// ATPAccountRow is one stored AT Protocol account: the account's identity plus
// its sealed session tokens.
type ATPAccountRow struct {
	DID    string
	Handle string
	// PDSURL is the canonical PDS origin the tokens were issued by.
	PDSURL string
	// AccessJWTEnc and RefreshJWTEnc are sealed; an empty value means the
	// stored session is no longer usable and the user must sign in again.
	AccessJWTEnc  []byte
	RefreshJWTEnc []byte
	UpdatedAt     time.Time
}

// UpsertATPAccount stores an account and its sealed tokens, replacing any
// previous row for the DID.
func (db *DB) UpsertATPAccount(row ATPAccountRow) error {
	_, err := db.Exec(`
		INSERT INTO atp_accounts (did, handle, pds_url, access_jwt_enc, refresh_jwt_enc, updated_at)
		VALUES (?, ?, ?, ?, ?, CURRENT_TIMESTAMP)
		ON CONFLICT(did) DO UPDATE SET
			handle          = excluded.handle,
			pds_url         = excluded.pds_url,
			access_jwt_enc  = excluded.access_jwt_enc,
			refresh_jwt_enc = excluded.refresh_jwt_enc,
			updated_at      = CURRENT_TIMESTAMP
	`, row.DID, row.Handle, row.PDSURL, row.AccessJWTEnc, row.RefreshJWTEnc)
	if err != nil {
		return fmt.Errorf("upsert atproto account: %w", err)
	}
	return nil
}

// GetATPAccount loads one account, returning sql.ErrNoRows when it does not
// exist.
func (db *DB) GetATPAccount(did string) (*ATPAccountRow, error) {
	row := &ATPAccountRow{}
	err := db.QueryRow(`
		SELECT did, handle, pds_url, access_jwt_enc, refresh_jwt_enc, updated_at
		FROM atp_accounts WHERE did = ?
	`, did).Scan(&row.DID, &row.Handle, &row.PDSURL, &row.AccessJWTEnc, &row.RefreshJWTEnc, &row.UpdatedAt)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, sql.ErrNoRows
		}
		return nil, fmt.Errorf("get atproto account: %w", err)
	}
	return row, nil
}

// ClearATPAccountTokens drops the stored tokens for an account while keeping
// the row itself: conversations reference atp_accounts(did) as their owner, and
// other members still need to reach them.
func (db *DB) ClearATPAccountTokens(did string) error {
	_, err := db.Exec(`
		UPDATE atp_accounts
		SET access_jwt_enc = X'', refresh_jwt_enc = X'', updated_at = CURRENT_TIMESTAMP
		WHERE did = ?
	`, did)
	if err != nil {
		return fmt.Errorf("clear atproto account tokens: %w", err)
	}
	return nil
}

// CreateATPSession records a browser session for an AT Protocol account. The
// token is the SHA-256 hash of the cookie value, never the cookie itself.
//
// These rows are intentionally separate from the SQLite backend's sessions
// table: the two backends never share a sign-in.
func (db *DB) CreateATPSession(tokenHash, did string, expiresAt time.Time) error {
	_, err := db.Exec(`
		INSERT INTO atp_sessions (token_hash, did, expires_at)
		VALUES (?, ?, ?)
		ON CONFLICT(token_hash) DO UPDATE SET
			did        = excluded.did,
			expires_at = excluded.expires_at
	`, tokenHash, did, expiresAt.UTC())
	if err != nil {
		return fmt.Errorf("create atproto session: %w", err)
	}
	return nil
}

// GetATPSession resolves a session token hash to its DID. A missing or expired
// session reports ok == false with a nil error.
func (db *DB) GetATPSession(tokenHash string, now time.Time) (string, bool, error) {
	var did string
	err := db.QueryRow(
		`SELECT did FROM atp_sessions WHERE token_hash = ? AND expires_at > ?`,
		tokenHash, now.UTC(),
	).Scan(&did)
	if err != nil {
		if err == sql.ErrNoRows {
			return "", false, nil
		}
		return "", false, fmt.Errorf("get atproto session: %w", err)
	}
	return did, true, nil
}

// DeleteATPSession removes one browser session.
func (db *DB) DeleteATPSession(tokenHash string) error {
	_, err := db.Exec(`DELETE FROM atp_sessions WHERE token_hash = ?`, tokenHash)
	if err != nil {
		return fmt.Errorf("delete atproto session: %w", err)
	}
	return nil
}

// DeleteATPSessionsForDID removes every browser session for an account, which
// is what a definitive token rejection requires.
func (db *DB) DeleteATPSessionsForDID(did string) error {
	_, err := db.Exec(`DELETE FROM atp_sessions WHERE did = ?`, did)
	if err != nil {
		return fmt.Errorf("delete atproto sessions for did: %w", err)
	}
	return nil
}

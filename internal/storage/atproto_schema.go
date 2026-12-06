package storage

import (
	"database/sql"
	"fmt"
	"time"
)

// ATPConversation is one Waffle conversation backed by an AT Protocol space.
type ATPConversation struct {
	ID         string
	SpaceURI   string
	OwnerDID   string
	Title      string
	InviteCode string
	CreatedAt  time.Time
}

// ATPMember is one member of an AT Protocol conversation.
type ATPMember struct {
	ConversationID string
	DID            string
	Handle         string
	Role           string
	JoinedAt       time.Time
	LastSeenAt     *time.Time
}

// migrateATProto creates the AT Protocol backend tables. They live alongside the
// SQLite backend tables so either backend can open the same database file.
func migrateATProto(db *sql.DB) error {
	_, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS atp_accounts (
			did             TEXT PRIMARY KEY,
			handle          TEXT NOT NULL,
			pds_url         TEXT NOT NULL,
			access_jwt_enc  BLOB NOT NULL,
			refresh_jwt_enc BLOB NOT NULL,
			updated_at      DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
		);

		CREATE TABLE IF NOT EXISTS atp_sessions (
			token_hash TEXT PRIMARY KEY,
			did        TEXT NOT NULL REFERENCES atp_accounts(did) ON DELETE CASCADE,
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			expires_at DATETIME NOT NULL
		);

		CREATE INDEX IF NOT EXISTS idx_atp_sessions_did
		ON atp_sessions(did);

		CREATE TABLE IF NOT EXISTS atp_conversations (
			id          TEXT PRIMARY KEY,
			space_uri   TEXT UNIQUE NOT NULL,
			owner_did   TEXT NOT NULL REFERENCES atp_accounts(did),
			title       TEXT NOT NULL,
			invite_code TEXT UNIQUE NOT NULL,
			created_at  DATETIME DEFAULT CURRENT_TIMESTAMP
		);

		CREATE TABLE IF NOT EXISTS atp_members (
			conversation_id TEXT NOT NULL REFERENCES atp_conversations(id) ON DELETE CASCADE,
			did             TEXT NOT NULL,
			handle          TEXT NOT NULL,
			role            TEXT NOT NULL DEFAULT 'member',
			joined_at       DATETIME DEFAULT CURRENT_TIMESTAMP,
			last_seen_at    DATETIME,
			PRIMARY KEY (conversation_id, did)
		);

		CREATE INDEX IF NOT EXISTS idx_atp_members_did
		ON atp_members(did);

		CREATE TABLE IF NOT EXISTS atp_videos (
			id              TEXT PRIMARY KEY,
			conversation_id TEXT NOT NULL REFERENCES atp_conversations(id) ON DELETE CASCADE,
			author_did      TEXT NOT NULL,
			rkey            TEXT NOT NULL,
			record_cid      TEXT NOT NULL,
			video_cid       TEXT NOT NULL,
			video_size      INTEGER NOT NULL,
			poster_cid      TEXT,
			poster_size     INTEGER,
			created_at      DATETIME NOT NULL,
			UNIQUE (conversation_id, author_did, rkey)
		);

		CREATE INDEX IF NOT EXISTS idx_atp_videos_conv_created
		ON atp_videos(conversation_id, created_at DESC);

		CREATE TABLE IF NOT EXISTS atp_upload_jobs (
			id              TEXT PRIMARY KEY,
			conversation_id TEXT NOT NULL REFERENCES atp_conversations(id) ON DELETE CASCADE,
			author_did      TEXT NOT NULL,
			status          TEXT NOT NULL,
			size_bytes      INTEGER NOT NULL DEFAULT 0,
			created_at      DATETIME DEFAULT CURRENT_TIMESTAMP,
			updated_at      DATETIME DEFAULT CURRENT_TIMESTAMP
		);

		CREATE INDEX IF NOT EXISTS idx_atp_jobs_conv
		ON atp_upload_jobs(conversation_id);
	`)
	if err != nil {
		return fmt.Errorf("create atproto tables: %w", err)
	}
	return nil
}

// GetATPConversation loads one conversation by ID, returning sql.ErrNoRows when
// it does not exist.
func (db *DB) GetATPConversation(id string) (*ATPConversation, error) {
	conv := &ATPConversation{}
	err := db.QueryRow(
		`SELECT id, space_uri, owner_did, title, invite_code, created_at
		 FROM atp_conversations WHERE id = ?`,
		id,
	).Scan(&conv.ID, &conv.SpaceURI, &conv.OwnerDID, &conv.Title, &conv.InviteCode, &conv.CreatedAt)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, sql.ErrNoRows
		}
		return nil, fmt.Errorf("get atproto conversation: %w", err)
	}
	return conv, nil
}

// ATPMemberRole returns the caller's role and whether they are a member.
func (db *DB) ATPMemberRole(conversationID, did string) (string, bool, error) {
	var role string
	err := db.QueryRow(
		`SELECT role FROM atp_members WHERE conversation_id = ? AND did = ?`,
		conversationID, did,
	).Scan(&role)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("get atproto member role: %w", err)
	}
	return role, true, nil
}

// ListATPMembers returns every member of a conversation, oldest first.
func (db *DB) ListATPMembers(conversationID string) ([]ATPMember, error) {
	rows, err := db.Query(`
		SELECT conversation_id, did, handle, role, joined_at, last_seen_at
		FROM atp_members
		WHERE conversation_id = ?
		ORDER BY joined_at ASC, did ASC
	`, conversationID)
	if err != nil {
		return nil, fmt.Errorf("list atproto members: %w", err)
	}
	defer rows.Close()

	var members []ATPMember
	for rows.Next() {
		m := ATPMember{}
		var lastSeen sql.NullTime
		if err := rows.Scan(&m.ConversationID, &m.DID, &m.Handle, &m.Role, &m.JoinedAt, &lastSeen); err != nil {
			return nil, fmt.Errorf("scan atproto member: %w", err)
		}
		if lastSeen.Valid {
			seen := lastSeen.Time
			m.LastSeenAt = &seen
		}
		members = append(members, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list atproto members: %w", err)
	}
	return members, nil
}

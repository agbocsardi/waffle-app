package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Conversation kinds. A direct conversation is a 1:1 between its owner and
// one peer; a group has a title and any number of members.
const (
	KindGroup  = "group"
	KindDirect = "direct"
)

// ATPConversation is one Waffle conversation backed by an AT Protocol space.
type ATPConversation struct {
	ID       string
	SpaceURI string
	GroupDID string
	OwnerDID string
	Title    string
	Kind     string
	// PeerDID and PeerHandle name the invited side of a direct conversation.
	PeerDID    string
	PeerHandle string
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

// migrateATProto creates the AT Protocol tables and brings older databases up
// to their current shape.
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

		CREATE INDEX IF NOT EXISTS idx_atp_sessions_exp
		ON atp_sessions(expires_at);

		CREATE TABLE IF NOT EXISTS atp_conversations (
			id          TEXT PRIMARY KEY,
			space_uri   TEXT UNIQUE NOT NULL,
			owner_did   TEXT NOT NULL REFERENCES atp_accounts(did),
			title       TEXT NOT NULL,
			created_at  DATETIME DEFAULT CURRENT_TIMESTAMP,
			group_did   TEXT NOT NULL DEFAULT '',
			kind        TEXT NOT NULL DEFAULT 'group',
			peer_did    TEXT NOT NULL DEFAULT '',
			peer_handle TEXT NOT NULL DEFAULT '',
			-- direct_key is the sorted DID pair of a 1:1, so each pair has one.
			direct_key  TEXT UNIQUE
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

		-- A pending invitation. The invitee may not have signed in yet, so the
		-- DID has no account foreign key. Accepting or declining deletes the row.
		CREATE TABLE IF NOT EXISTS atp_invites (
			conversation_id TEXT NOT NULL REFERENCES atp_conversations(id) ON DELETE CASCADE,
			invitee_did     TEXT NOT NULL,
			invitee_handle  TEXT NOT NULL,
			inviter_did     TEXT NOT NULL,
			created_at      DATETIME DEFAULT CURRENT_TIMESTAMP,
			PRIMARY KEY (conversation_id, invitee_did)
		);

		CREATE INDEX IF NOT EXISTS idx_atp_invites_invitee
		ON atp_invites(invitee_did);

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

		CREATE TABLE IF NOT EXISTS atp_oauth_states (
			state_hash        TEXT PRIMARY KEY,
			client_id         TEXT NOT NULL,
			issuer            TEXT NOT NULL,
			expected_did      TEXT NOT NULL DEFAULT '',
			pds_url           TEXT NOT NULL DEFAULT '',
			redirect_uri      TEXT NOT NULL,
			dpop_nonce        TEXT NOT NULL DEFAULT '',
			pkce_verifier_enc BLOB NOT NULL,
			dpop_key_enc      BLOB NOT NULL,
			expires_at        INTEGER NOT NULL
		);

		CREATE INDEX IF NOT EXISTS idx_atp_oauth_states_exp
		ON atp_oauth_states(expires_at);
	`)
	if err != nil {
		return fmt.Errorf("create atproto tables: %w", err)
	}

	// These columns are additive: an older database gains them here, a fresh one
	// through the CREATE TABLE statements above plus these no-op checks.
	for _, col := range []struct{ table, column, decl string }{
		{"atp_accounts", "auth_kind", "TEXT NOT NULL DEFAULT 'password'"},
		{"atp_accounts", "oauth_issuer", "TEXT NOT NULL DEFAULT ''"},
		{"atp_accounts", "dpop_key_enc", "BLOB"},
		{"atp_accounts", "access_expires_at", "INTEGER NOT NULL DEFAULT 0"},
		{"atp_videos", "indexed_at", "INTEGER NOT NULL DEFAULT 0"},
		{"atp_videos", "duration_ms", "INTEGER NOT NULL DEFAULT 0"},
		{"atp_conversations", "group_did", "TEXT NOT NULL DEFAULT ''"},
	} {
		if err := addColumnIfMissing(db, col.table, col.column, col.decl); err != nil {
			return fmt.Errorf("add %s.%s: %w", col.table, col.column, err)
		}
	}

	if err := dropConversationInviteCodes(db); err != nil {
		return err
	}

	// Start the index clock above whatever this database already holds, so the
	// strictly-increasing guarantee survives a restart or a backwards clock step.
	return seedIndexWatermark(db)
}

// dropConversationInviteCodes rebuilds an atp_conversations table created while
// conversations were joined by invite code. The UNIQUE NOT NULL invite_code
// column cannot be dropped in place, so the rows move to a fresh table of the
// current shape. Every existing conversation was a group.
func dropConversationInviteCodes(db *sql.DB) (err error) {
	var hasInvite int
	if err := db.QueryRow(
		`SELECT COUNT(*) FROM pragma_table_info('atp_conversations') WHERE name = 'invite_code'`,
	).Scan(&hasInvite); err != nil {
		return fmt.Errorf("inspect atp_conversations: %w", err)
	}
	if hasInvite == 0 {
		return nil
	}

	// PRAGMA foreign_keys is per connection and a no-op inside a transaction, so
	// the pragma and the swap it protects are pinned to one connection.
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("acquire connection: %w", err)
	}
	defer conn.Close()

	if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys = OFF`); err != nil {
		return fmt.Errorf("disable foreign keys: %w", err)
	}
	defer func() {
		if _, restoreErr := conn.ExecContext(ctx, `PRAGMA foreign_keys = ON`); restoreErr != nil {
			err = errors.Join(err, fmt.Errorf("restore foreign keys: %w", restoreErr))
		}
	}()

	// Foreign keys are off while the referenced table is swapped, or the DROP
	// would cascade into members, videos and jobs. Row IDs are copied verbatim,
	// and the foreign key check below proves the references still hold.
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin invite-code migration: %w", err)
	}
	defer tx.Rollback()
	for _, stmt := range []string{
		`CREATE TABLE atp_conversations_new (
			id          TEXT PRIMARY KEY,
			space_uri   TEXT UNIQUE NOT NULL,
			owner_did   TEXT NOT NULL REFERENCES atp_accounts(did),
			title       TEXT NOT NULL,
			created_at  DATETIME DEFAULT CURRENT_TIMESTAMP,
			group_did   TEXT NOT NULL DEFAULT '',
			kind        TEXT NOT NULL DEFAULT 'group',
			peer_did    TEXT NOT NULL DEFAULT '',
			peer_handle TEXT NOT NULL DEFAULT '',
			direct_key  TEXT UNIQUE
		)`,
		`INSERT INTO atp_conversations_new (id, space_uri, owner_did, title, created_at, group_did)
		 SELECT id, space_uri, owner_did, title, created_at, group_did FROM atp_conversations`,
		`DROP TABLE atp_conversations`,
		`ALTER TABLE atp_conversations_new RENAME TO atp_conversations`,
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("drop atp_conversations.invite_code: %w", err)
		}
	}

	var violations int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_foreign_key_check`).Scan(&violations); err != nil {
		return fmt.Errorf("check foreign keys: %w", err)
	}
	if violations > 0 {
		return fmt.Errorf("invite-code migration left %d foreign key violations", violations)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit invite-code migration: %w", err)
	}
	return nil
}

// seedIndexWatermark advances the shared index clock past the highest indexed_at
// already stored.
func seedIndexWatermark(db *sql.DB) error {
	var maxIndexed sql.NullInt64
	if err := db.QueryRow(`SELECT MAX(indexed_at) FROM atp_videos`).Scan(&maxIndexed); err != nil {
		return fmt.Errorf("read atp_videos.indexed_at: %w", err)
	}

	watermarkMu.Lock()
	defer watermarkMu.Unlock()
	if maxIndexed.Int64 > lastWatermark {
		lastWatermark = maxIndexed.Int64
	}
	return nil
}

// GetATPConversation loads one conversation by ID, returning sql.ErrNoRows when
// it does not exist.
func (db *DB) GetATPConversation(id string) (*ATPConversation, error) {
	conv := &ATPConversation{}
	err := db.QueryRow(
		`SELECT `+conversationColumns+` FROM atp_conversations WHERE id = ?`,
		id,
	).Scan(conv.scanTargets()...)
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

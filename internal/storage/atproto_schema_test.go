package storage_test

import (
	"database/sql"
	"errors"
	"os"
	"testing"
	"time"

	"waffle-app/internal/storage"
)

func TestATProtoSchemaAndConversationHelpers(t *testing.T) {
	db := newTestDB(t)

	if _, err := db.Exec(
		`INSERT INTO atp_accounts (did, handle, pds_url, access_jwt_enc, refresh_jwt_enc)
		 VALUES (?, ?, ?, ?, ?)`,
		"did:plc:alice", "alice.test", "https://pds.test", []byte("a"), []byte("r"),
	); err != nil {
		t.Fatalf("insert account: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO atp_conversations (id, space_uri, owner_did, title, invite_code)
		 VALUES (?, ?, ?, ?, ?)`,
		"conv-1", "at://did:plc:alice/space/app.waffle.conversation/abc", "did:plc:alice", "Family", "happy-blue-waffle",
	); err != nil {
		t.Fatalf("insert conversation: %v", err)
	}

	conv, err := db.GetATPConversation("conv-1")
	if err != nil {
		t.Fatalf("GetATPConversation: %v", err)
	}
	if conv.ID != "conv-1" || conv.OwnerDID != "did:plc:alice" || conv.Title != "Family" || conv.InviteCode != "happy-blue-waffle" {
		t.Fatalf("unexpected conversation %+v", conv)
	}
	if conv.SpaceURI != "at://did:plc:alice/space/app.waffle.conversation/abc" {
		t.Fatalf("unexpected space URI %q", conv.SpaceURI)
	}
	if conv.CreatedAt.IsZero() {
		t.Fatal("created_at not populated")
	}

	if _, err := db.GetATPConversation("missing"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("missing conversation error = %v, want sql.ErrNoRows", err)
	}

	joined := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	if _, err := db.Exec(
		`INSERT INTO atp_members (conversation_id, did, handle, role, joined_at, last_seen_at)
		 VALUES (?, ?, ?, ?, ?, ?), (?, ?, ?, ?, ?, NULL)`,
		"conv-1", "did:plc:alice", "alice.test", "owner", joined, joined.Add(30*time.Minute),
		"conv-1", "did:plc:bob", "bob.test", "member", joined.Add(time.Minute),
	); err != nil {
		t.Fatalf("insert members: %v", err)
	}

	role, ok, err := db.ATPMemberRole("conv-1", "did:plc:alice")
	if err != nil || !ok || role != "owner" {
		t.Fatalf("ATPMemberRole(owner) = %q, %v, %v", role, ok, err)
	}
	role, ok, err = db.ATPMemberRole("conv-1", "did:plc:carol")
	if err != nil || ok || role != "" {
		t.Fatalf("ATPMemberRole(non-member) = %q, %v, %v", role, ok, err)
	}

	members, err := db.ListATPMembers("conv-1")
	if err != nil {
		t.Fatalf("ListATPMembers: %v", err)
	}
	if len(members) != 2 {
		t.Fatalf("members = %d, want 2", len(members))
	}
	if members[0].DID != "did:plc:alice" || members[1].DID != "did:plc:bob" {
		t.Fatalf("unexpected member order %+v", members)
	}
	if members[0].LastSeenAt == nil {
		t.Fatal("alice last_seen_at not populated")
	}
	if members[1].LastSeenAt != nil {
		t.Fatal("bob last_seen_at should be nil")
	}
}

func TestATProtoSchemaCascades(t *testing.T) {
	db := newTestDB(t)

	if _, err := db.Exec(
		`INSERT INTO atp_accounts (did, handle, pds_url, access_jwt_enc, refresh_jwt_enc)
		 VALUES (?, ?, ?, ?, ?)`,
		"did:plc:alice", "alice.test", "https://pds.test", []byte("a"), []byte("r"),
	); err != nil {
		t.Fatalf("insert account: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO atp_conversations (id, space_uri, owner_did, title, invite_code)
		 VALUES (?, ?, ?, ?, ?)`,
		"conv-1", "at://did:plc:alice/space/app.waffle.conversation/abc", "did:plc:alice", "Family", "code",
	); err != nil {
		t.Fatalf("insert conversation: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO atp_members (conversation_id, did, handle) VALUES (?, ?, ?)`,
		"conv-1", "did:plc:bob", "bob.test",
	); err != nil {
		t.Fatalf("insert member: %v", err)
	}
	if _, err := db.Exec(`DELETE FROM atp_conversations WHERE id = ?`, "conv-1"); err != nil {
		t.Fatalf("delete conversation: %v", err)
	}

	members, err := db.ListATPMembers("conv-1")
	if err != nil {
		t.Fatalf("ListATPMembers: %v", err)
	}
	if len(members) != 0 {
		t.Fatalf("members survived cascade: %+v", members)
	}
}

func TestATProtoSchemaOAuthDefaults(t *testing.T) {
	db := newTestDB(t)

	// A row written without the OAuth columns still reports the password login it
	// was created by, an empty issuer, no DPoP key and no access expiry.
	if _, err := db.Exec(
		`INSERT INTO atp_accounts (did, handle, pds_url, access_jwt_enc, refresh_jwt_enc)
		 VALUES (?, ?, ?, ?, ?)`,
		"did:plc:alice", "alice.test", "https://pds.test", []byte("a"), []byte("r"),
	); err != nil {
		t.Fatalf("insert account: %v", err)
	}

	var (
		authKind   string
		issuer     string
		dpopKey    []byte
		expiresAt  int64
		videoColOK int
	)
	if err := db.QueryRow(
		`SELECT auth_kind, oauth_issuer, dpop_key_enc, access_expires_at
		 FROM atp_accounts WHERE did = ?`, "did:plc:alice",
	).Scan(&authKind, &issuer, &dpopKey, &expiresAt); err != nil {
		t.Fatalf("select account defaults: %v", err)
	}
	if authKind != "password" || issuer != "" || dpopKey != nil || expiresAt != 0 {
		t.Fatalf("account defaults = %q, %q, %v, %d", authKind, issuer, dpopKey, expiresAt)
	}

	// atp_videos.indexed_at defaults to 0, which sorts before any real watermark.
	if _, err := db.Exec(
		`INSERT INTO atp_conversations (id, space_uri, owner_did, title, invite_code)
		 VALUES (?, ?, ?, ?, ?)`,
		"conv-1", "at://did:plc:alice/space/app.waffle.conversation/abc", "did:plc:alice", "Family", "code",
	); err != nil {
		t.Fatalf("insert conversation: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO atp_videos (id, conversation_id, author_did, rkey, record_cid, video_cid, video_size, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		"video-1", "conv-1", "did:plc:alice", "3abc", "rec", "cid", 10, time.Now().UTC(),
	); err != nil {
		t.Fatalf("insert video: %v", err)
	}
	var indexedAt int64
	if err := db.QueryRow(`SELECT indexed_at FROM atp_videos WHERE id = ?`, "video-1").Scan(&indexedAt); err != nil {
		t.Fatalf("select indexed_at: %v", err)
	}
	if indexedAt != 0 {
		t.Fatalf("indexed_at = %d, want the 0 default", indexedAt)
	}

	// The pending-login table and its expiry index ship with the schema.
	if err := db.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'atp_oauth_states'`,
	).Scan(&videoColOK); err != nil {
		t.Fatalf("select oauth states table: %v", err)
	}
	if videoColOK != 1 {
		t.Fatal("atp_oauth_states table is missing")
	}
	if err := db.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = 'idx_atp_oauth_states_exp'`,
	).Scan(&videoColOK); err != nil {
		t.Fatalf("select oauth states index: %v", err)
	}
	if videoColOK != 1 {
		t.Fatal("idx_atp_oauth_states_exp index is missing")
	}
}

// TestATProtoSchemaMigratesPasswordOnlyDB covers an existing deployment: the new
// columns must be added to a database that already holds accounts and videos.
func TestATProtoSchemaMigratesPasswordOnlyDB(t *testing.T) {
	f, err := os.CreateTemp("", "waffle_legacy_*.db")
	if err != nil {
		t.Fatalf("create temp file: %v", err)
	}
	path := f.Name()
	f.Close()
	t.Cleanup(func() { os.Remove(path) })

	legacy, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open legacy db: %v", err)
	}
	if _, err := legacy.Exec(`
		CREATE TABLE atp_accounts (
			did             TEXT PRIMARY KEY,
			handle          TEXT NOT NULL,
			pds_url         TEXT NOT NULL,
			access_jwt_enc  BLOB NOT NULL,
			refresh_jwt_enc BLOB NOT NULL,
			updated_at      DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
		);
		INSERT INTO atp_accounts (did, handle, pds_url, access_jwt_enc, refresh_jwt_enc)
		VALUES ('did:plc:alice', 'alice.test', 'https://pds.test', X'01', X'02');
	`); err != nil {
		legacy.Close()
		t.Fatalf("create legacy schema: %v", err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatalf("close legacy db: %v", err)
	}

	db, err := storage.New(path)
	if err != nil {
		t.Fatalf("open migrated db: %v", err)
	}
	t.Cleanup(func() { db.Close() })

	row, err := db.GetATPAccount("did:plc:alice")
	if err != nil {
		t.Fatalf("GetATPAccount: %v", err)
	}
	if row.AuthKind != "password" {
		t.Fatalf("AuthKind = %q, want password", row.AuthKind)
	}
	if row.OAuthIssuer != "" || row.DPoPKeyEnc != nil || !row.AccessExpiresAt.IsZero() {
		t.Fatalf("migrated OAuth fields = %q, %v, %v", row.OAuthIssuer, row.DPoPKeyEnc, row.AccessExpiresAt)
	}
	if string(row.AccessJWTEnc) != "\x01" {
		t.Fatalf("existing tokens were touched: %q", row.AccessJWTEnc)
	}
}

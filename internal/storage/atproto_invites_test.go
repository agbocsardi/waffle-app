package storage_test

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"waffle-app/internal/storage"
)

func TestCreateATPDirectConversationIsKeyedByPair(t *testing.T) {
	db := newTestDB(t)
	seedAccount(t, db, "did:plc:alice", "alice.test")
	seedAccount(t, db, "did:plc:bob", "bob.test")

	if err := db.CreateATPDirectConversation("d1", "at://space/d1", "", "did:plc:alice", "alice.test", "did:plc:bob", "bob.test"); err != nil {
		t.Fatalf("CreateATPDirectConversation: %v", err)
	}
	conv, err := db.GetATPConversation("d1")
	if err != nil {
		t.Fatalf("GetATPConversation: %v", err)
	}
	if conv.Kind != storage.KindDirect || conv.OwnerDID != "did:plc:alice" || conv.PeerDID != "did:plc:bob" {
		t.Fatalf("conversation = %+v", conv)
	}

	// Creating a 1:1 invites the peer in the same step.
	if _, err := db.GetATPInvite("d1", "did:plc:bob"); err != nil {
		t.Fatalf("direct invite missing: %v", err)
	}

	// The pair is unordered: bob->alice finds alice's conversation.
	found, err := db.GetATPDirectConversation("did:plc:bob", "did:plc:alice")
	if err != nil || found.ID != "d1" {
		t.Fatalf("GetATPDirectConversation = %+v, %v", found, err)
	}
	if _, err := db.GetATPDirectConversation("did:plc:alice", "did:plc:carol"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("unknown pair err = %v, want sql.ErrNoRows", err)
	}

	// A second 1:1 for the same pair, from either side, is rejected.
	err = db.CreateATPDirectConversation("d2", "at://space/d2", "", "did:plc:bob", "bob.test", "did:plc:alice", "alice.test")
	if err == nil || !storage.IsUniqueViolation(err) {
		t.Fatalf("duplicate pair err = %v, want unique violation", err)
	}

	// Groups never collide on the direct key.
	if err := db.CreateATPConversation("g1", "at://space/g1", "did:plc:alice", "alice.test", "One"); err != nil {
		t.Fatalf("create g1: %v", err)
	}
	if err := db.CreateATPConversation("g2", "at://space/g2", "did:plc:alice", "alice.test", "Two"); err != nil {
		t.Fatalf("create g2: %v", err)
	}
	g1, _ := db.GetATPConversation("g1")
	if g1.Kind != storage.KindGroup {
		t.Fatalf("group kind = %q", g1.Kind)
	}
}

func TestATPInviteLifecycle(t *testing.T) {
	db := newTestDB(t)
	seedAccount(t, db, "did:plc:alice", "alice.test")
	if err := db.CreateATPConversation("c1", "at://space/1", "did:plc:alice", "alice.test", "Friends"); err != nil {
		t.Fatalf("create: %v", err)
	}

	// The invitee need not have an account yet.
	if err := db.CreateATPInvite("c1", "did:plc:bob", "bob.test", "did:plc:alice"); err != nil {
		t.Fatalf("CreateATPInvite: %v", err)
	}
	// Inviting again is idempotent and refreshes the handle.
	if err := db.CreateATPInvite("c1", "did:plc:bob", "bob.new", "did:plc:alice"); err != nil {
		t.Fatalf("CreateATPInvite again: %v", err)
	}

	pending, err := db.ListATPInvitesForDID("did:plc:bob")
	if err != nil {
		t.Fatalf("ListATPInvitesForDID: %v", err)
	}
	if len(pending) != 1 {
		t.Fatalf("pending = %+v, want 1", pending)
	}
	p := pending[0]
	if p.ConversationID != "c1" || p.Kind != storage.KindGroup || p.Title != "Friends" ||
		p.InviterDID != "did:plc:alice" || p.InviterHandle != "alice.test" || p.CreatedAt.IsZero() {
		t.Fatalf("pending invite = %+v", p)
	}

	byConv, err := db.ListATPInvitesForConversation("c1")
	if err != nil || len(byConv) != 1 || byConv[0].InviteeHandle != "bob.new" {
		t.Fatalf("ListATPInvitesForConversation = %+v, %v", byConv, err)
	}

	if _, err := db.GetATPInvite("c1", "did:plc:bob"); err != nil {
		t.Fatalf("GetATPInvite: %v", err)
	}
	if _, err := db.GetATPInvite("c1", "did:plc:carol"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("missing invite err = %v, want sql.ErrNoRows", err)
	}

	// Accepting turns the invite into a membership in one step.
	if err := db.AcceptATPInvite("c1", "did:plc:bob", "bob.test"); err != nil {
		t.Fatalf("AcceptATPInvite: %v", err)
	}
	if role, ok, err := db.ATPMemberRole("c1", "did:plc:bob"); err != nil || !ok || role != "member" {
		t.Fatalf("membership after accept = %q %v %v", role, ok, err)
	}
	if _, err := db.GetATPInvite("c1", "did:plc:bob"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("invite survived accept: %v", err)
	}

	// Declining just drops the invite.
	if err := db.CreateATPInvite("c1", "did:plc:carol", "carol.test", "did:plc:alice"); err != nil {
		t.Fatalf("invite carol: %v", err)
	}
	removed, err := db.DeleteATPInvite("c1", "did:plc:carol")
	if err != nil || !removed {
		t.Fatalf("DeleteATPInvite = %v, %v", removed, err)
	}
	removed, err = db.DeleteATPInvite("c1", "did:plc:carol")
	if err != nil || removed {
		t.Fatalf("second DeleteATPInvite = %v, %v; want false", removed, err)
	}
}

func TestCreateATPInviteRefusesAMember(t *testing.T) {
	db := newTestDB(t)
	seedAccount(t, db, "did:plc:alice", "alice.test")
	if err := db.CreateATPConversation("c1", "at://space/1", "did:plc:alice", "alice.test", "Friends"); err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := db.AddATPMember("c1", "did:plc:bob", "bob.test", "member"); err != nil {
		t.Fatalf("add bob: %v", err)
	}

	if err := db.CreateATPInvite("c1", "did:plc:bob", "bob.test", "did:plc:alice"); !errors.Is(err, storage.ErrATPInviteeIsMember) {
		t.Fatalf("invite a member = %v, want ErrATPInviteeIsMember", err)
	}
	if _, err := db.GetATPInvite("c1", "did:plc:bob"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("invite stored for a member: %v", err)
	}
}

func TestAcceptATPInviteRequiresAPendingInvite(t *testing.T) {
	db := newTestDB(t)
	seedAccount(t, db, "did:plc:alice", "alice.test")
	if err := db.CreateATPConversation("c1", "at://space/1", "did:plc:alice", "alice.test", "Friends"); err != nil {
		t.Fatalf("create: %v", err)
	}

	if err := db.AcceptATPInvite("c1", "did:plc:bob", "bob.test"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("accept without an invite = %v, want sql.ErrNoRows", err)
	}
	if _, isMember, err := db.ATPMemberRole("c1", "did:plc:bob"); err != nil || isMember {
		t.Fatalf("membership = %v, %v; want none", isMember, err)
	}

	if err := db.CreateATPInvite("c1", "did:plc:bob", "bob.test", "did:plc:alice"); err != nil {
		t.Fatalf("CreateATPInvite: %v", err)
	}
	if err := db.AcceptATPInvite("c1", "did:plc:bob", "bob.test"); err != nil {
		t.Fatalf("AcceptATPInvite: %v", err)
	}
	// A second accept finds no invite and must leave the membership as it is.
	if err := db.AcceptATPInvite("c1", "did:plc:bob", "bob.test"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("second accept = %v, want sql.ErrNoRows", err)
	}
	if role, isMember, err := db.ATPMemberRole("c1", "did:plc:bob"); err != nil || !isMember || role != "member" {
		t.Fatalf("membership = %q %v %v", role, isMember, err)
	}
}

func TestRemoveATPMemberClearsPendingInvite(t *testing.T) {
	db := newTestDB(t)
	seedAccount(t, db, "did:plc:alice", "alice.test")
	if err := db.CreateATPConversation("c1", "at://space/1", "did:plc:alice", "alice.test", "Friends"); err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := db.CreateATPInvite("c1", "did:plc:bob", "bob.test", "did:plc:alice"); err != nil {
		t.Fatalf("CreateATPInvite: %v", err)
	}
	if err := db.AddATPMember("c1", "did:plc:bob", "bob.test", "member"); err != nil {
		t.Fatalf("add bob: %v", err)
	}

	if err := db.RemoveATPMember("c1", "did:plc:bob"); err != nil {
		t.Fatalf("RemoveATPMember: %v", err)
	}
	if _, err := db.GetATPInvite("c1", "did:plc:bob"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("stale invite survived the removal: %v", err)
	}
}

func TestListATPConversationsReportsDirectPeer(t *testing.T) {
	db := newTestDB(t)
	seedAccount(t, db, "did:plc:alice", "alice.test")
	seedAccount(t, db, "did:plc:bob", "bob.test")
	if err := db.CreateATPDirectConversation("d1", "at://space/d1", "", "did:plc:alice", "alice.test", "did:plc:bob", "bob.test"); err != nil {
		t.Fatalf("create direct: %v", err)
	}

	got, err := db.ListATPConversationsForDID("did:plc:alice")
	if err != nil || len(got) != 1 {
		t.Fatalf("list = %+v, %v", got, err)
	}
	if got[0].Kind != storage.KindDirect || got[0].PeerDID != "did:plc:bob" ||
		got[0].PeerHandle != "bob.test" || got[0].PeerJoined || !got[0].PeerInvited {
		t.Fatalf("pending peer = %+v", got[0])
	}

	if err := db.AcceptATPInvite("d1", "did:plc:bob", "bob.test"); err != nil {
		t.Fatalf("accept: %v", err)
	}
	for _, viewer := range []struct{ did, peer, handle string }{
		{"did:plc:alice", "did:plc:bob", "bob.test"},
		{"did:plc:bob", "did:plc:alice", "alice.test"},
	} {
		got, err := db.ListATPConversationsForDID(viewer.did)
		if err != nil || len(got) != 1 {
			t.Fatalf("list for %s = %+v, %v", viewer.did, got, err)
		}
		c := got[0]
		if c.PeerDID != viewer.peer || c.PeerHandle != viewer.handle || !c.PeerJoined || c.PeerInvited {
			t.Fatalf("peer for %s = %+v", viewer.did, c)
		}
	}

	// A peer who left (or declined) is neither joined nor invited, and keeps
	// the handle the 1:1 was started with.
	if err := db.RemoveATPMember("d1", "did:plc:bob"); err != nil {
		t.Fatalf("remove bob: %v", err)
	}
	got, _ = db.ListATPConversationsForDID("did:plc:alice")
	if c := got[0]; c.PeerHandle != "bob.test" || c.PeerJoined || c.PeerInvited {
		t.Fatalf("departed peer = %+v", c)
	}

	// Groups report no peer.
	if err := db.CreateATPConversation("g1", "at://space/g1", "did:plc:alice", "alice.test", "Friends"); err != nil {
		t.Fatalf("create group: %v", err)
	}
	if err := db.AddATPMember("g1", "did:plc:bob", "bob.test", "member"); err != nil {
		t.Fatalf("add bob: %v", err)
	}
	got, _ = db.ListATPConversationsForDID("did:plc:alice")
	for _, c := range got {
		if c.ID == "g1" && (c.Kind != storage.KindGroup || c.PeerDID != "") {
			t.Fatalf("group summary = %+v", c)
		}
	}
}

// TestMigrateDropsInviteCodeColumn covers a database created while
// conversations still carried invite codes: the column is rebuilt away,
// the rows and everything referencing them survive, and running the migration
// again changes nothing.
func TestMigrateDropsInviteCodeColumn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "waffle_invites.db")

	legacy, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open legacy db: %v", err)
	}
	if _, err := legacy.Exec(`
		PRAGMA foreign_keys = ON;
		CREATE TABLE atp_accounts (
			did TEXT PRIMARY KEY, handle TEXT NOT NULL, pds_url TEXT NOT NULL,
			access_jwt_enc BLOB NOT NULL, refresh_jwt_enc BLOB NOT NULL,
			updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
		);
		CREATE TABLE atp_conversations (
			id          TEXT PRIMARY KEY,
			space_uri   TEXT UNIQUE NOT NULL,
			owner_did   TEXT NOT NULL REFERENCES atp_accounts(did),
			title       TEXT NOT NULL,
			invite_code TEXT UNIQUE NOT NULL,
			created_at  DATETIME DEFAULT CURRENT_TIMESTAMP,
			group_did   TEXT NOT NULL DEFAULT ''
		);
		CREATE TABLE atp_members (
			conversation_id TEXT NOT NULL REFERENCES atp_conversations(id) ON DELETE CASCADE,
			did TEXT NOT NULL, handle TEXT NOT NULL, role TEXT NOT NULL DEFAULT 'member',
			joined_at DATETIME DEFAULT CURRENT_TIMESTAMP, last_seen_at DATETIME,
			PRIMARY KEY (conversation_id, did)
		);
		CREATE TABLE atp_videos (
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
		CREATE TABLE atp_upload_jobs (
			id              TEXT PRIMARY KEY,
			conversation_id TEXT NOT NULL REFERENCES atp_conversations(id) ON DELETE CASCADE,
			author_did      TEXT NOT NULL,
			status          TEXT NOT NULL,
			size_bytes      INTEGER NOT NULL DEFAULT 0,
			created_at      DATETIME DEFAULT CURRENT_TIMESTAMP,
			updated_at      DATETIME DEFAULT CURRENT_TIMESTAMP
		);
		INSERT INTO atp_accounts (did, handle, pds_url, access_jwt_enc, refresh_jwt_enc)
		VALUES ('did:plc:alice', 'alice.test', 'https://pds.test', x'00', x'00');
		INSERT INTO atp_conversations (id, space_uri, owner_did, title, invite_code, group_did)
		VALUES ('c-old', 'at://space/old', 'did:plc:alice', 'Old Group', 'code-old', 'did:plc:grp');
		INSERT INTO atp_members (conversation_id, did, handle, role)
		VALUES ('c-old', 'did:plc:alice', 'alice.test', 'owner');
		INSERT INTO atp_videos (id, conversation_id, author_did, rkey, record_cid, video_cid, video_size, created_at)
		VALUES ('v-old', 'c-old', 'did:plc:alice', 'v-old', 'bafyrec', 'bafyvid', 100, '2026-01-02T03:04:05Z');
		INSERT INTO atp_upload_jobs (id, conversation_id, author_did, status, size_bytes)
		VALUES ('j-old', 'c-old', 'did:plc:alice', 'error', 42);
	`); err != nil {
		legacy.Close()
		t.Fatalf("create legacy schema: %v", err)
	}
	legacy.Close()

	db, err := storage.New(path)
	if err != nil {
		t.Fatalf("open migrated db: %v", err)
	}

	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('atp_conversations') WHERE name = 'invite_code'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("invite_code column still present: %d %v", n, err)
	}
	conv, err := db.GetATPConversation("c-old")
	if err != nil {
		t.Fatalf("GetATPConversation: %v", err)
	}
	if conv.Title != "Old Group" || conv.GroupDID != "did:plc:grp" || conv.Kind != storage.KindGroup {
		t.Fatalf("migrated conversation = %+v", conv)
	}
	if role, ok, err := db.ATPMemberRole("c-old", "did:plc:alice"); err != nil || !ok || role != "owner" {
		t.Fatalf("membership lost: %q %v %v", role, ok, err)
	}
	if _, err := db.GetATPVideo("v-old"); err != nil {
		t.Fatalf("video lost: %v", err)
	}
	if jobs, err := db.ListATPUploadJobs("c-old"); err != nil || len(jobs) != 1 || jobs[0].ID != "j-old" {
		t.Fatalf("upload jobs = %+v, %v", jobs, err)
	}
	// New conversations insert without an invite code.
	if err := db.CreateATPConversation("c-new", "at://space/new", "did:plc:alice", "alice.test", "New"); err != nil {
		t.Fatalf("create after migration: %v", err)
	}
	if err := db.CreateATPUploadJob(storage.ATPUploadJob{
		ID: "j-new", ConversationID: "c-old", AuthorDID: "did:plc:alice", Status: "pending", SizeBytes: 1,
	}); err != nil {
		t.Fatalf("create upload job after migration: %v", err)
	}
	db.Close()

	// Re-opening runs the migration again: it must be a no-op that keeps every
	// row, including the ones referencing the rebuilt table.
	reopened, err := storage.New(path)
	if err != nil {
		t.Fatalf("reopen migrated db: %v", err)
	}
	t.Cleanup(func() { reopened.Close() })

	if conv, err := reopened.GetATPConversation("c-old"); err != nil || conv.Title != "Old Group" {
		t.Fatalf("conversation after reopen = %+v, %v", conv, err)
	}
	if jobs, err := reopened.ListATPUploadJobs("c-old"); err != nil || len(jobs) != 2 {
		t.Fatalf("upload jobs after reopen = %+v, %v", jobs, err)
	}
	if _, err := reopened.GetATPVideo("v-old"); err != nil {
		t.Fatalf("video after reopen: %v", err)
	}
	// Cascades still point at the rebuilt table.
	if _, err := reopened.Exec(`DELETE FROM atp_conversations WHERE id = 'c-old'`); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, ok, _ := reopened.ATPMemberRole("c-old", "did:plc:alice"); ok {
		t.Fatal("membership survived conversation delete")
	}
	for _, query := range []string{
		`SELECT COUNT(*) FROM atp_videos WHERE conversation_id = 'c-old'`,
		`SELECT COUNT(*) FROM atp_upload_jobs WHERE conversation_id = 'c-old'`,
	} {
		if err := reopened.QueryRow(query).Scan(&n); err != nil || n != 0 {
			t.Fatalf("%s = %d, %v; want the cascade to clear it", query, n, err)
		}
	}
	var fkErrors int
	if err := reopened.QueryRow(`SELECT COUNT(*) FROM pragma_foreign_key_check`).Scan(&fkErrors); err != nil || fkErrors != 0 {
		t.Fatalf("foreign key check = %d, %v", fkErrors, err)
	}
}

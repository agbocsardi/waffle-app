package storage_test

import (
	"database/sql"
	"errors"
	"os"
	"testing"
	"time"

	"waffle-app/internal/storage"
)

// seedAccount inserts an AT Protocol account so conversation foreign keys hold.
func seedAccount(t *testing.T, db *storage.DB, did, handle string) {
	t.Helper()
	if _, err := db.Exec(
		`INSERT INTO atp_accounts (did, handle, pds_url, access_jwt_enc, refresh_jwt_enc)
		 VALUES (?, ?, 'https://pds.test', x'00', x'00')`,
		did, handle,
	); err != nil {
		t.Fatalf("insert account %s: %v", did, err)
	}
}

// seedVideo inserts an atp_videos row authored by did at the given time.
func seedVideo(t *testing.T, db *storage.DB, convID, id, authorDID string, createdAt time.Time) {
	t.Helper()
	if _, err := db.Exec(
		`INSERT INTO atp_videos
		   (id, conversation_id, author_did, rkey, record_cid, video_cid, video_size, created_at)
		 VALUES (?, ?, ?, ?, 'bafyrec', 'bafyvid', 100, ?)`,
		id, convID, authorDID, id, createdAt,
	); err != nil {
		t.Fatalf("insert video %s: %v", id, err)
	}
}

func TestCreateATPConversationAddsOwner(t *testing.T) {
	db := newTestDB(t)
	seedAccount(t, db, "did:plc:alice", "alice.test")

	if err := db.CreateATPConversation("c1", "at://space/1", "did:plc:alice", "alice.test", "Friends", "code-one"); err != nil {
		t.Fatalf("CreateATPConversation: %v", err)
	}

	conv, err := db.GetATPConversation("c1")
	if err != nil {
		t.Fatalf("GetATPConversation: %v", err)
	}
	if conv.Title != "Friends" || conv.SpaceURI != "at://space/1" || conv.OwnerDID != "did:plc:alice" || conv.InviteCode != "code-one" {
		t.Fatalf("conversation = %+v", conv)
	}
	if conv.CreatedAt.IsZero() {
		t.Fatal("created_at not set")
	}

	role, isMember, err := db.ATPMemberRole("c1", "did:plc:alice")
	if err != nil {
		t.Fatalf("ATPMemberRole: %v", err)
	}
	if !isMember || role != "owner" {
		t.Fatalf("owner membership = %q, %v", role, isMember)
	}

	members, err := db.ListATPMembers("c1")
	if err != nil {
		t.Fatalf("ListATPMembers: %v", err)
	}
	if len(members) != 1 || members[0].Handle != "alice.test" {
		t.Fatalf("members = %+v", members)
	}
}

func TestCreateATPConversationIsAtomic(t *testing.T) {
	db := newTestDB(t)

	// Unknown owner DID trips the atp_accounts foreign key after the
	// conversation insert; the transaction must roll that insert back.
	err := db.CreateATPConversation("c1", "at://space/1", "did:plc:ghost", "ghost.test", "Friends", "code-one")
	if err == nil {
		t.Fatal("expected failure for missing owner account")
	}
	if _, err := db.GetATPConversation("c1"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("conversation left behind: %v", err)
	}
}

func TestGetATPConversationByInvite(t *testing.T) {
	db := newTestDB(t)
	seedAccount(t, db, "did:plc:alice", "alice.test")
	if err := db.CreateATPConversation("c1", "at://space/1", "did:plc:alice", "alice.test", "Friends", "code-one"); err != nil {
		t.Fatalf("CreateATPConversation: %v", err)
	}

	conv, err := db.GetATPConversationByInvite("code-one")
	if err != nil {
		t.Fatalf("GetATPConversationByInvite: %v", err)
	}
	if conv.ID != "c1" {
		t.Fatalf("conversation id = %q, want c1", conv.ID)
	}

	if _, err := db.GetATPConversationByInvite("nope"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("unknown invite err = %v, want sql.ErrNoRows", err)
	}
}

func TestListATPConversationsForDID(t *testing.T) {
	db := newTestDB(t)
	seedAccount(t, db, "did:plc:alice", "alice.test")
	seedAccount(t, db, "did:plc:bob", "bob.test")
	seedAccount(t, db, "did:plc:carol", "carol.test")

	base := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)

	// c1: alice owns, bob and carol are members.
	if err := db.CreateATPConversation("c1", "at://space/1", "did:plc:alice", "alice.test", "Friends", "code-one"); err != nil {
		t.Fatalf("create c1: %v", err)
	}
	if err := db.AddATPMember("c1", "did:plc:bob", "bob.test", "member"); err != nil {
		t.Fatalf("add bob: %v", err)
	}
	if err := db.AddATPMember("c1", "did:plc:carol", "carol.test", "member"); err != nil {
		t.Fatalf("add carol: %v", err)
	}
	// c2: bob owns, alice is not a member.
	if err := db.CreateATPConversation("c2", "at://space/2", "did:plc:bob", "bob.test", "Work", "code-two"); err != nil {
		t.Fatalf("create c2: %v", err)
	}

	seedVideo(t, db, "c1", "v1", "did:plc:bob", base.Add(time.Hour))
	seedVideo(t, db, "c1", "v2", "did:plc:alice", base.Add(2*time.Hour))   // own upload
	seedVideo(t, db, "c1", "v3", "did:plc:carol", base.Add(3*time.Hour))   // carol is a member
	seedVideo(t, db, "c1", "v4", "did:plc:mallory", base.Add(4*time.Hour)) // not a member

	got, err := db.ListATPConversationsForDID("did:plc:alice")
	if err != nil {
		t.Fatalf("ListATPConversationsForDID: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("conversations = %+v, want only c1", got)
	}
	c1 := got[0]
	if c1.ID != "c1" || c1.Role != "owner" || c1.Title != "Friends" || c1.OwnerDID != "did:plc:alice" {
		t.Fatalf("c1 = %+v", c1)
	}
	// Never-seen: bob's and carol's uploads count; alice's own and the
	// non-member author do not.
	if c1.NewCount != 2 {
		t.Fatalf("new_count = %d, want 2", c1.NewCount)
	}
	if c1.LatestVideoAt == nil || !c1.LatestVideoAt.Equal(base.Add(4*time.Hour)) {
		t.Fatalf("latest_video_at = %v, want %v", c1.LatestVideoAt, base.Add(4*time.Hour))
	}

	// Seen before the last two uploads: only fresher member uploads count.
	if err := db.MarkATPSeen("c1", "did:plc:alice", base.Add(90*time.Minute)); err != nil {
		t.Fatalf("MarkATPSeen: %v", err)
	}
	got, err = db.ListATPConversationsForDID("did:plc:alice")
	if err != nil {
		t.Fatalf("ListATPConversationsForDID after seen: %v", err)
	}
	if got[0].NewCount != 1 {
		t.Fatalf("new_count after seen = %d, want 1", got[0].NewCount)
	}

	// Seen after everything: nothing new.
	if err := db.MarkATPSeen("c1", "did:plc:alice", base.Add(5*time.Hour)); err != nil {
		t.Fatalf("MarkATPSeen: %v", err)
	}
	got, err = db.ListATPConversationsForDID("did:plc:alice")
	if err != nil {
		t.Fatalf("ListATPConversationsForDID after seen: %v", err)
	}
	if got[0].NewCount != 0 {
		t.Fatalf("new_count after full seen = %d, want 0", got[0].NewCount)
	}

	// Removed authors are excluded again even for an unseen member.
	if err := db.RemoveATPMember("c1", "did:plc:carol"); err != nil {
		t.Fatalf("RemoveATPMember: %v", err)
	}
	if err := db.MarkATPSeen("c1", "did:plc:alice", base); err != nil {
		t.Fatalf("MarkATPSeen: %v", err)
	}
	got, err = db.ListATPConversationsForDID("did:plc:alice")
	if err != nil {
		t.Fatalf("ListATPConversationsForDID after removal: %v", err)
	}
	if got[0].NewCount != 1 {
		t.Fatalf("new_count after author removal = %d, want 1 (bob only)", got[0].NewCount)
	}

	// A non-member sees nothing, and the result is an empty non-nil slice.
	got, err = db.ListATPConversationsForDID("did:plc:nobody")
	if err != nil {
		t.Fatalf("ListATPConversationsForDID for non-member: %v", err)
	}
	if got == nil || len(got) != 0 {
		t.Fatalf("non-member conversations = %#v, want empty", got)
	}
}

func TestAddATPMemberIsIdempotent(t *testing.T) {
	db := newTestDB(t)
	seedAccount(t, db, "did:plc:alice", "alice.test")
	seedAccount(t, db, "did:plc:bob", "bob.test")
	if err := db.CreateATPConversation("c1", "at://space/1", "did:plc:alice", "alice.test", "Friends", "code-one"); err != nil {
		t.Fatalf("create conversation: %v", err)
	}

	if err := db.AddATPMember("c1", "did:plc:bob", "bob.test", "member"); err != nil {
		t.Fatalf("AddATPMember: %v", err)
	}
	if err := db.AddATPMember("c1", "did:plc:bob", "bob2.test", "member"); err != nil {
		t.Fatalf("AddATPMember again: %v", err)
	}
	// Re-adding the owner must not demote them.
	if err := db.AddATPMember("c1", "did:plc:alice", "alice.test", "member"); err != nil {
		t.Fatalf("AddATPMember owner: %v", err)
	}

	members, err := db.ListATPMembers("c1")
	if err != nil {
		t.Fatalf("ListATPMembers: %v", err)
	}
	if len(members) != 2 {
		t.Fatalf("members = %+v, want 2", members)
	}
	roles := map[string]string{}
	handles := map[string]string{}
	for _, m := range members {
		roles[m.DID] = m.Role
		handles[m.DID] = m.Handle
	}
	if roles["did:plc:alice"] != "owner" || roles["did:plc:bob"] != "member" {
		t.Fatalf("roles = %v", roles)
	}
	if handles["did:plc:bob"] != "bob2.test" {
		t.Fatalf("handle not refreshed: %v", handles)
	}
}

func TestRemoveATPMemberAndSeen(t *testing.T) {
	db := newTestDB(t)
	seedAccount(t, db, "did:plc:alice", "alice.test")
	if err := db.CreateATPConversation("c1", "at://space/1", "did:plc:alice", "alice.test", "Friends", "code-one"); err != nil {
		t.Fatalf("create conversation: %v", err)
	}

	if err := db.RemoveATPMember("c1", "did:plc:ghost"); err != nil {
		t.Fatalf("RemoveATPMember on non-member: %v", err)
	}

	seenAt := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	if err := db.MarkATPSeen("c1", "did:plc:alice", seenAt); err != nil {
		t.Fatalf("MarkATPSeen: %v", err)
	}
	members, err := db.ListATPMembers("c1")
	if err != nil {
		t.Fatalf("ListATPMembers: %v", err)
	}
	if len(members) != 1 || members[0].LastSeenAt == nil || !members[0].LastSeenAt.Equal(seenAt) {
		t.Fatalf("last_seen_at = %+v", members)
	}

	if err := db.RemoveATPMember("c1", "did:plc:alice"); err != nil {
		t.Fatalf("RemoveATPMember: %v", err)
	}
	if _, isMember, err := db.ATPMemberRole("c1", "did:plc:alice"); err != nil || isMember {
		t.Fatalf("member after removal = %v, %v", isMember, err)
	}
}

func TestRotateAndRenameATPConversation(t *testing.T) {
	db := newTestDB(t)
	seedAccount(t, db, "did:plc:alice", "alice.test")
	seedAccount(t, db, "did:plc:bob", "bob.test")
	if err := db.CreateATPConversation("c1", "at://space/1", "did:plc:alice", "alice.test", "Friends", "code-one"); err != nil {
		t.Fatalf("create c1: %v", err)
	}
	if err := db.CreateATPConversation("c2", "at://space/2", "did:plc:bob", "bob.test", "Work", "code-two"); err != nil {
		t.Fatalf("create c2: %v", err)
	}

	if err := db.RotateATPInviteCode("c1", "code-new"); err != nil {
		t.Fatalf("RotateATPInviteCode: %v", err)
	}
	conv, err := db.GetATPConversation("c1")
	if err != nil {
		t.Fatalf("GetATPConversation: %v", err)
	}
	if conv.InviteCode != "code-new" {
		t.Fatalf("invite code = %q, want code-new", conv.InviteCode)
	}
	if err := db.RotateATPInviteCode("c1", "code-two"); err == nil {
		t.Fatal("rotating onto another conversation's code should fail")
	}
	if err := db.RotateATPInviteCode("missing", "code-x"); err == nil {
		t.Fatal("rotating a missing conversation should fail")
	}

	if err := db.RenameATPConversation("c1", "Closed Friends"); err != nil {
		t.Fatalf("RenameATPConversation: %v", err)
	}
	conv, err = db.GetATPConversation("c1")
	if err != nil {
		t.Fatalf("GetATPConversation: %v", err)
	}
	if conv.Title != "Closed Friends" {
		t.Fatalf("title = %q", conv.Title)
	}
	if err := db.RenameATPConversation("missing", "x"); err == nil {
		t.Fatal("renaming a missing conversation should fail")
	}
}

func TestUpdateATPMemberHandle(t *testing.T) {
	db := newTestDB(t)
	seedAccount(t, db, "did:plc:alice", "alice.test")
	seedAccount(t, db, "did:plc:bob", "bob.test")
	if err := db.CreateATPConversation("c1", "at://space/1", "did:plc:alice", "alice.test", "Friends", "code-one"); err != nil {
		t.Fatalf("create c1: %v", err)
	}
	if err := db.AddATPMember("c1", "did:plc:bob", "bob.test", "member"); err != nil {
		t.Fatalf("AddATPMember: %v", err)
	}
	if err := db.UpdateATPMemberHandle("did:plc:bob", "bob.new"); err != nil {
		t.Fatalf("UpdateATPMemberHandle: %v", err)
	}

	members, err := db.ListATPMembers("c1")
	if err != nil {
		t.Fatalf("ListATPMembers: %v", err)
	}
	if len(members) != 2 || members[1].Handle != "bob.new" {
		t.Fatalf("members = %+v", members)
	}
}

func TestATPConversationGroupDIDRoundTrip(t *testing.T) {
	db := newTestDB(t)
	seedAccount(t, db, "did:plc:alice", "alice.test")

	if err := db.CreateATPConversationInGroup(
		"c1", "at://did:plc:alice/space/app.waffle.conversation/1", "did:plc:groupone",
		"did:plc:alice", "alice.test", "Family", "code-one",
	); err != nil {
		t.Fatalf("CreateATPConversationInGroup: %v", err)
	}

	conv, err := db.GetATPConversation("c1")
	if err != nil {
		t.Fatalf("GetATPConversation: %v", err)
	}
	if conv.GroupDID != "did:plc:groupone" {
		t.Fatalf("group_did = %q, want did:plc:groupone", conv.GroupDID)
	}
	if conv.OwnerDID != "did:plc:alice" || conv.Title != "Family" || conv.InviteCode != "code-one" {
		t.Fatalf("conversation = %+v", conv)
	}

	byInvite, err := db.GetATPConversationByInvite("code-one")
	if err != nil {
		t.Fatalf("GetATPConversationByInvite: %v", err)
	}
	if byInvite.ID != "c1" || byInvite.GroupDID != "did:plc:groupone" {
		t.Fatalf("conversation by invite = %+v", byInvite)
	}
}

func TestATPConversationGroupDIDDefaultsEmpty(t *testing.T) {
	db := newTestDB(t)
	seedAccount(t, db, "did:plc:alice", "alice.test")

	if err := db.CreateATPConversation("c1", "at://space/1", "did:plc:alice", "alice.test", "Friends", "code-one"); err != nil {
		t.Fatalf("CreateATPConversation: %v", err)
	}

	conv, err := db.GetATPConversation("c1")
	if err != nil {
		t.Fatalf("GetATPConversation: %v", err)
	}
	if conv.GroupDID != "" {
		t.Fatalf("personal conversation group_did = %q, want empty", conv.GroupDID)
	}

	byInvite, err := db.GetATPConversationByInvite("code-one")
	if err != nil {
		t.Fatalf("GetATPConversationByInvite: %v", err)
	}
	if byInvite.GroupDID != "" {
		t.Fatalf("personal conversation group_did by invite = %q, want empty", byInvite.GroupDID)
	}
}

// TestMigrateAddsGroupDIDToExistingDB covers a database created before Phase 6:
// migrations must add the group_did column while leaving existing rows readable.
func TestMigrateAddsGroupDIDToExistingDB(t *testing.T) {
	f, err := os.CreateTemp("", "waffle_pregroup_*.db")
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
	// Pre-Phase-6 shape: no group_did column. atp_accounts is created by the
	// migration that runs next, so the owner reference is intentionally absent.
	if _, err := legacy.Exec(`
		CREATE TABLE atp_conversations (
			id          TEXT PRIMARY KEY,
			space_uri   TEXT UNIQUE NOT NULL,
			owner_did   TEXT NOT NULL,
			title       TEXT NOT NULL,
			invite_code TEXT UNIQUE NOT NULL,
			created_at  DATETIME DEFAULT CURRENT_TIMESTAMP
		);
		INSERT INTO atp_conversations (id, space_uri, owner_did, title, invite_code)
		VALUES ('c-legacy', 'at://did:plc:alice/space/app.waffle.conversation/old',
		        'did:plc:alice', 'Old Group', 'code-legacy');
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

	conv, err := db.GetATPConversation("c-legacy")
	if err != nil {
		t.Fatalf("GetATPConversation after migration: %v", err)
	}
	if conv.GroupDID != "" {
		t.Fatalf("migrated group_did = %q, want empty", conv.GroupDID)
	}
	if conv.OwnerDID != "did:plc:alice" || conv.Title != "Old Group" || conv.InviteCode != "code-legacy" {
		t.Fatalf("migrated conversation = %+v", conv)
	}
}

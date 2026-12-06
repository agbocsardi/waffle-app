package storage_test

import (
	"database/sql"
	"errors"
	"testing"
	"time"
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

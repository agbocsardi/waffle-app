package storage_test

import (
	"os"
	"testing"
	"waffle-app/internal/storage"
)

func newTestDB(t *testing.T) *storage.DB {
	t.Helper()
	f, err := os.CreateTemp("", "waffle_test_*.db")
	if err != nil {
		t.Fatalf("create temp file: %v", err)
	}
	f.Close()
	t.Cleanup(func() { os.Remove(f.Name()) })

	db, err := storage.New(f.Name())
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func TestCreateAndGetConversation(t *testing.T) {
	db := newTestDB(t)

	err := db.CreateConversation("conv-1", "invite-abc", "Test Group")
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}

	conv, err := db.GetConversationByInviteCode("invite-abc")
	if err != nil {
		t.Fatalf("GetConversationByInviteCode: %v", err)
	}
	if conv == nil {
		t.Fatal("expected conversation, got nil")
	}
	if conv.ID != "conv-1" {
		t.Errorf("expected id 'conv-1', got %q", conv.ID)
	}
	if conv.Name != "Test Group" {
		t.Errorf("expected name 'Test Group', got %q", conv.Name)
	}
}

func TestGetConversationByInviteCode_NotFound(t *testing.T) {
	db := newTestDB(t)

	conv, err := db.GetConversationByInviteCode("nonexistent")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if conv != nil {
		t.Errorf("expected nil, got %+v", conv)
	}
}

func TestDuplicateInviteCode(t *testing.T) {
	db := newTestDB(t)

	if err := db.CreateConversation("conv-1", "same-code", "First"); err != nil {
		t.Fatalf("first CreateConversation: %v", err)
	}
	err := db.CreateConversation("conv-2", "same-code", "Second")
	if err == nil {
		t.Fatal("expected error for duplicate invite code, got nil")
	}
}

func TestAddMemberAndGetConversations(t *testing.T) {
	db := newTestDB(t)

	if err := db.CreateConversation("conv-1", "invite-abc", "Test Group"); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if err := db.AddMember("conv-1", "alice"); err != nil {
		t.Fatalf("AddMember: %v", err)
	}

	conversations, err := db.GetConversationsByUsername("alice")
	if err != nil {
		t.Fatalf("GetConversationsByUsername: %v", err)
	}
	if len(conversations) != 1 {
		t.Fatalf("expected 1 conversation, got %d", len(conversations))
	}
	if conversations[0].ID != "conv-1" {
		t.Errorf("expected conv-1, got %q", conversations[0].ID)
	}
}

func TestAddMemberIdempotent(t *testing.T) {
	db := newTestDB(t)

	if err := db.CreateConversation("conv-1", "invite-abc", "Test Group"); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if err := db.AddMember("conv-1", "alice"); err != nil {
		t.Fatalf("first AddMember: %v", err)
	}
	// Adding again should not error (INSERT OR IGNORE)
	if err := db.AddMember("conv-1", "alice"); err != nil {
		t.Fatalf("second AddMember: %v", err)
	}
}

func TestForeignKeysAreEnforced(t *testing.T) {
	db := newTestDB(t)

	if err := db.AddMember("missing-conv", "alice"); err == nil {
		t.Fatal("expected foreign key error for missing conversation")
	}
}

func TestAddMemberDefaultsToMemberRole(t *testing.T) {
	db := newTestDB(t)
	if err := db.CreateConversation("conv-1", "invite-abc", "Test"); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if err := db.AddMember("conv-1", "alice"); err != nil {
		t.Fatalf("AddMember: %v", err)
	}
	role, err := db.MemberRole("conv-1", "alice")
	if err != nil {
		t.Fatalf("MemberRole: %v", err)
	}
	if role != "member" {
		t.Fatalf("expected default role member, got %q", role)
	}
}

func TestAddMemberWithRoleSetsOwner(t *testing.T) {
	db := newTestDB(t)
	if err := db.CreateConversation("conv-1", "invite-abc", "Test"); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if err := db.AddMemberWithRole("conv-1", "alice", "owner"); err != nil {
		t.Fatalf("AddMemberWithRole: %v", err)
	}
	if err := db.AddMember("conv-1", "bob"); err != nil {
		t.Fatalf("AddMember bob: %v", err)
	}
	if r, _ := db.MemberRole("conv-1", "alice"); r != "owner" {
		t.Fatalf("expected alice owner, got %q", r)
	}
	if r, _ := db.MemberRole("conv-1", "bob"); r != "member" {
		t.Fatalf("expected bob member, got %q", r)
	}
	if r, _ := db.MemberRole("conv-1", "nobody"); r != "" {
		t.Fatalf("expected empty role for non-member, got %q", r)
	}
}

func TestGetConversationsByUsernameReturnsRoleAndOwner(t *testing.T) {
	db := newTestDB(t)
	if err := db.CreateConversation("conv-1", "invite-abc", "Test"); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if err := db.AddMemberWithRole("conv-1", "alice", "owner"); err != nil {
		t.Fatalf("AddMemberWithRole alice: %v", err)
	}
	if err := db.AddMember("conv-1", "bob"); err != nil {
		t.Fatalf("AddMember bob: %v", err)
	}

	// Owner sees their own role and the owner username.
	convs, err := db.GetConversationsByUsername("alice")
	if err != nil {
		t.Fatalf("GetConversationsByUsername alice: %v", err)
	}
	if len(convs) != 1 {
		t.Fatalf("expected 1 conversation, got %d", len(convs))
	}
	if convs[0].Role != "owner" {
		t.Errorf("expected alice role owner, got %q", convs[0].Role)
	}
	if convs[0].Owner != "alice" {
		t.Errorf("expected owner alice, got %q", convs[0].Owner)
	}

	// Member sees member role and the owner username.
	convs, err = db.GetConversationsByUsername("bob")
	if err != nil {
		t.Fatalf("GetConversationsByUsername bob: %v", err)
	}
	if convs[0].Role != "member" {
		t.Errorf("expected bob role member, got %q", convs[0].Role)
	}
	if convs[0].Owner != "alice" {
		t.Errorf("expected owner alice, got %q", convs[0].Owner)
	}
}

func TestUpdateInviteCode(t *testing.T) {
	db := newTestDB(t)
	if err := db.CreateConversation("conv-1", "invite-abc", "Test"); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if err := db.UpdateInviteCode("conv-1", "invite-xyz"); err != nil {
		t.Fatalf("UpdateInviteCode: %v", err)
	}
	conv, err := db.GetConversationByInviteCode("invite-xyz")
	if err != nil {
		t.Fatalf("GetConversationByInviteCode: %v", err)
	}
	if conv == nil || conv.ID != "conv-1" {
		t.Fatalf("expected conv-1 under new code, got %+v", conv)
	}
	old, _ := db.GetConversationByInviteCode("invite-abc")
	if old != nil {
		t.Fatalf("old invite code should no longer resolve")
	}
	if err := db.UpdateInviteCode("missing", "x"); err == nil {
		t.Fatal("expected error updating invite code on missing conversation")
	}
}

func TestRenameConversation(t *testing.T) {
	db := newTestDB(t)
	if err := db.CreateConversation("conv-1", "invite-abc", "Old"); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if err := db.RenameConversation("conv-1", "New Name"); err != nil {
		t.Fatalf("RenameConversation: %v", err)
	}
	conv, _ := db.GetConversationByInviteCode("invite-abc")
	if conv == nil || conv.Name != "New Name" {
		t.Fatalf("expected renamed conversation, got %+v", conv)
	}
	if err := db.RenameConversation("missing", "x"); err == nil {
		t.Fatal("expected error renaming missing conversation")
	}
}

func TestRemoveMember(t *testing.T) {
	db := newTestDB(t)
	if err := db.CreateConversation("conv-1", "invite-abc", "Test"); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if err := db.AddMember("conv-1", "alice"); err != nil {
		t.Fatalf("AddMember alice: %v", err)
	}
	if err := db.RemoveMember("conv-1", "alice"); err != nil {
		t.Fatalf("RemoveMember: %v", err)
	}
	is, _ := db.IsMember("conv-1", "alice")
	if is {
		t.Fatal("expected alice no longer a member after removal")
	}
	// Removing a non-member is a no-op success.
	if err := db.RemoveMember("conv-1", "ghost"); err != nil {
		t.Fatalf("RemoveMember ghost: %v", err)
	}
}

func TestIsMember(t *testing.T) {
	db := newTestDB(t)

	if err := db.CreateConversation("conv-1", "invite-abc", "Test Group"); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}

	is, err := db.IsMember("conv-1", "alice")
	if err != nil {
		t.Fatalf("IsMember: %v", err)
	}
	if is {
		t.Fatal("alice should not be a member yet")
	}

	if err := db.AddMember("conv-1", "alice"); err != nil {
		t.Fatalf("AddMember: %v", err)
	}

	is, err = db.IsMember("conv-1", "alice")
	if err != nil {
		t.Fatalf("IsMember: %v", err)
	}
	if !is {
		t.Fatal("alice should be a member")
	}
}

func TestCreateAndListVideos(t *testing.T) {
	db := newTestDB(t)

	if err := db.CreateConversation("conv-1", "invite-abc", "Test Group"); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if err := db.CreateVideo("vid-1", "conv-1", "alice", "/videos/conv-1/vid-1.mp4", 0); err != nil {
		t.Fatalf("CreateVideo: %v", err)
	}

	videos, err := db.GetVideosByConversation("conv-1")
	if err != nil {
		t.Fatalf("GetVideosByConversation: %v", err)
	}
	if len(videos) != 1 {
		t.Fatalf("expected 1 video, got %d", len(videos))
	}
	if videos[0].ID != "vid-1" {
		t.Errorf("expected vid-1, got %q", videos[0].ID)
	}
	if videos[0].Status != "pending" {
		t.Errorf("expected status 'pending', got %q", videos[0].Status)
	}
}

func TestUpdateVideoStatus(t *testing.T) {
	db := newTestDB(t)

	if err := db.CreateConversation("conv-1", "invite-abc", "Test Group"); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if err := db.CreateVideo("vid-1", "conv-1", "alice", "/videos/conv-1/vid-1.mp4", 0); err != nil {
		t.Fatalf("CreateVideo: %v", err)
	}

	if err := db.UpdateVideoStatus("vid-1", "ready"); err != nil {
		t.Fatalf("UpdateVideoStatus: %v", err)
	}

	videos, err := db.GetVideosByConversation("conv-1")
	if err != nil {
		t.Fatalf("GetVideosByConversation: %v", err)
	}
	if videos[0].Status != "ready" {
		t.Errorf("expected status 'ready', got %q", videos[0].Status)
	}
}

func TestGetVideoByID(t *testing.T) {
	db := newTestDB(t)

	if err := db.CreateConversation("conv-1", "invite-abc", "Test Group"); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if err := db.CreateVideo("vid-1", "conv-1", "alice", "/videos/conv-1/vid-1.mp4", 0); err != nil {
		t.Fatalf("CreateVideo: %v", err)
	}

	video, err := db.GetVideoByID("vid-1")
	if err != nil {
		t.Fatalf("GetVideoByID: %v", err)
	}
	if video == nil {
		t.Fatal("expected video, got nil")
	}
	if video.ConversationID != "conv-1" {
		t.Errorf("expected conversation conv-1, got %q", video.ConversationID)
	}
}

func TestGetVideoByID_NotFound(t *testing.T) {
	db := newTestDB(t)

	video, err := db.GetVideoByID("missing")
	if err != nil {
		t.Fatalf("GetVideoByID: %v", err)
	}
	if video != nil {
		t.Fatalf("expected nil, got %+v", video)
	}
}

func TestGetVideosEmpty(t *testing.T) {
	db := newTestDB(t)

	if err := db.CreateConversation("conv-1", "invite-abc", "Test Group"); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}

	videos, err := db.GetVideosByConversation("conv-1")
	if err != nil {
		t.Fatalf("GetVideosByConversation: %v", err)
	}
	if len(videos) != 0 {
		t.Errorf("expected 0 videos, got %d", len(videos))
	}
}

func TestGetMembers(t *testing.T) {
	db := newTestDB(t)

	if err := db.CreateConversation("conv-1", "invite-abc", "Test Group"); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if err := db.AddMember("conv-1", "alice"); err != nil {
		t.Fatalf("AddMember alice: %v", err)
	}
	if err := db.AddMember("conv-1", "bob"); err != nil {
		t.Fatalf("AddMember bob: %v", err)
	}

	members, err := db.GetMembers("conv-1")
	if err != nil {
		t.Fatalf("GetMembers: %v", err)
	}
	if len(members) != 2 {
		t.Fatalf("expected 2 members, got %d", len(members))
	}
	if members[0] != "alice" || members[1] != "bob" {
		t.Errorf("expected [alice bob], got %v", members)
	}
}

func TestGetMembersEmpty(t *testing.T) {
	db := newTestDB(t)

	if err := db.CreateConversation("conv-1", "invite-abc", "Test Group"); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}

	members, err := db.GetMembers("conv-1")
	if err != nil {
		t.Fatalf("GetMembers: %v", err)
	}
	if len(members) != 0 {
		t.Errorf("expected 0 members, got %d", len(members))
	}
}

func TestDeleteVideo(t *testing.T) {
	db := newTestDB(t)

	if err := db.CreateConversation("conv-1", "invite-abc", "Test Group"); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if err := db.CreateVideo("vid-1", "conv-1", "alice", "/videos/conv-1/vid-1.mp4", 0); err != nil {
		t.Fatalf("CreateVideo: %v", err)
	}

	if err := db.DeleteVideo("vid-1"); err != nil {
		t.Fatalf("DeleteVideo: %v", err)
	}

	video, err := db.GetVideoByID("vid-1")
	if err != nil {
		t.Fatalf("GetVideoByID after delete: %v", err)
	}
	if video != nil {
		t.Errorf("expected video to be deleted, got %+v", video)
	}
}

func TestDeleteVideo_NotFound(t *testing.T) {
	db := newTestDB(t)

	if err := db.DeleteVideo("missing"); err != nil {
		t.Fatalf("DeleteVideo missing: %v", err)
	}
}

func TestMarkVideoReadyUpdatesQuota(t *testing.T) {
	db := newTestDB(t)

	if err := db.CreateConversation("conv-1", "invite-abc", "Test Group"); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if err := db.CreateVideo("vid-1", "conv-1", "alice", "/videos/conv-1/vid-1.mp4", 900); err != nil {
		t.Fatalf("CreateVideo: %v", err)
	}

	if err := db.MarkVideoReady("vid-1", 250); err != nil {
		t.Fatalf("MarkVideoReady: %v", err)
	}

	video, err := db.GetVideoByID("vid-1")
	if err != nil {
		t.Fatalf("GetVideoByID: %v", err)
	}
	if video == nil || video.Status != "ready" {
		t.Fatalf("expected status ready, got %+v", video)
	}

	used, err := db.GetTotalStorageByUploader("alice")
	if err != nil {
		t.Fatalf("GetTotalStorageByUploader: %v", err)
	}
	if used != 250 {
		t.Fatalf("expected quota to use the final size 250, got %d", used)
	}
}

func TestMarkVideoFailedClearsQuota(t *testing.T) {
	db := newTestDB(t)

	if err := db.CreateConversation("conv-1", "invite-abc", "Test Group"); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if err := db.CreateVideo("vid-1", "conv-1", "alice", "/videos/conv-1/vid-1.mp4", 900); err != nil {
		t.Fatalf("CreateVideo: %v", err)
	}

	if err := db.MarkVideoFailed("vid-1"); err != nil {
		t.Fatalf("MarkVideoFailed: %v", err)
	}

	video, err := db.GetVideoByID("vid-1")
	if err != nil {
		t.Fatalf("GetVideoByID: %v", err)
	}
	if video == nil || video.Status != "error" {
		t.Fatalf("expected status error, got %+v", video)
	}

	used, err := db.GetTotalStorageByUploader("alice")
	if err != nil {
		t.Fatalf("GetTotalStorageByUploader: %v", err)
	}
	if used != 0 {
		t.Fatalf("expected quota cleared, got %d", used)
	}
}

func TestListPendingVideosReturnsOnlyPending(t *testing.T) {
	db := newTestDB(t)

	if err := db.CreateConversation("conv-1", "invite-abc", "Test Group"); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	for _, id := range []string{"vid-1", "vid-2", "vid-3"} {
		if err := db.CreateVideo(id, "conv-1", "alice", "/videos/conv-1/"+id+".mp4", 10); err != nil {
			t.Fatalf("CreateVideo %s: %v", id, err)
		}
	}
	if err := db.MarkVideoReady("vid-2", 10); err != nil {
		t.Fatalf("MarkVideoReady: %v", err)
	}
	if err := db.MarkVideoFailed("vid-3"); err != nil {
		t.Fatalf("MarkVideoFailed: %v", err)
	}

	pending, err := db.ListPendingVideos()
	if err != nil {
		t.Fatalf("ListPendingVideos: %v", err)
	}
	if len(pending) != 1 || pending[0].ID != "vid-1" {
		t.Fatalf("expected only vid-1 pending, got %+v", pending)
	}
}

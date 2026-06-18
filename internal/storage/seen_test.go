package storage_test

import (
	"testing"
	"time"
	"waffle-app/internal/storage"
)

func TestMarkAndGetLastSeen(t *testing.T) {
	db := newTestDB(t)
	if err := db.CreateConversation("conv-1", "invite-abc", "Test"); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if err := db.AddMember("conv-1", "alice"); err != nil {
		t.Fatalf("AddMember: %v", err)
	}

	at := time.Date(2026, 6, 18, 12, 0, 0, 0, time.UTC)
	if err := db.MarkConversationSeen("conv-1", "alice", at); err != nil {
		t.Fatalf("MarkConversationSeen: %v", err)
	}

	times, err := db.GetSeenTimes("alice")
	if err != nil {
		t.Fatalf("GetSeenTimes: %v", err)
	}
	got, ok := times["conv-1"]
	if !ok {
		t.Fatal("expected conv-1 to be present after mark")
	}
	if !got.Equal(at) {
		t.Errorf("expected %v, got %v", at, got)
	}
}

func TestGetSeenTimes_NeverSeen(t *testing.T) {
	db := newTestDB(t)
	if err := db.CreateConversation("conv-1", "invite-abc", "Test"); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}

	times, err := db.GetSeenTimes("alice")
	if err != nil {
		t.Fatalf("GetSeenTimes: %v", err)
	}
	if _, ok := times["conv-1"]; ok {
		t.Fatal("expected conv-1 absent for a user who never opened it")
	}
}

func TestMarkConversationSeen_IsUpsert(t *testing.T) {
	db := newTestDB(t)
	if err := db.CreateConversation("conv-1", "invite-abc", "Test"); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if err := db.AddMember("conv-1", "alice"); err != nil {
		t.Fatalf("AddMember: %v", err)
	}

	first := time.Date(2026, 6, 18, 12, 0, 0, 0, time.UTC)
	later := first.Add(1 * time.Hour)

	if err := db.MarkConversationSeen("conv-1", "alice", first); err != nil {
		t.Fatalf("first mark: %v", err)
	}
	if err := db.MarkConversationSeen("conv-1", "alice", later); err != nil {
		t.Fatalf("second mark: %v", err)
	}

	times, err := db.GetSeenTimes("alice")
	if err != nil {
		t.Fatalf("GetSeenTimes: %v", err)
	}
	got, ok := times["conv-1"]
	if !ok {
		t.Fatal("expected conv-1 to be present after mark")
	}
	if !got.Equal(later) {
		t.Errorf("expected upsert to later time %v, got %v", later, got)
	}
}

func setUploadedAt(t *testing.T, db *storage.DB, videoID string, at time.Time) {
	t.Helper()
	if _, err := db.Exec(`UPDATE videos SET uploaded_at = ? WHERE id = ?`, at.UTC(), videoID); err != nil {
		t.Fatalf("set uploaded_at: %v", err)
	}
}

func TestCountNewVideos(t *testing.T) {
	db := newTestDB(t)
	if err := db.CreateConversation("conv-1", "invite-abc", "Test"); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if err := db.AddMember("conv-1", "alice"); err != nil {
		t.Fatalf("AddMember alice: %v", err)
	}
	if err := db.AddMember("conv-1", "bob"); err != nil {
		t.Fatalf("AddMember bob: %v", err)
	}

	seenAt := time.Date(2026, 6, 18, 12, 0, 0, 0, time.UTC)
	if err := db.MarkConversationSeen("conv-1", "alice", seenAt); err != nil {
		t.Fatalf("MarkConversationSeen: %v", err)
	}

	// Bob's upload after alice last saw -> new
	if err := db.CreateVideo("vid-new", "conv-1", "bob", "/v.mp4", 0); err != nil {
		t.Fatalf("CreateVideo: %v", err)
	}
	setUploadedAt(t, db, "vid-new", seenAt.Add(10*time.Minute))

	// Alice's own upload after seen -> NOT new (own upload)
	if err := db.CreateVideo("vid-own", "conv-1", "alice", "/v.mp4", 0); err != nil {
		t.Fatalf("CreateVideo: %v", err)
	}
	setUploadedAt(t, db, "vid-own", seenAt.Add(20*time.Minute))

	// Bob's upload before alice last saw -> NOT new
	if err := db.CreateVideo("vid-old", "conv-1", "bob", "/v.mp4", 0); err != nil {
		t.Fatalf("CreateVideo: %v", err)
	}
	setUploadedAt(t, db, "vid-old", seenAt.Add(-1*time.Hour))

	counts, err := db.CountNewVideos("alice")
	if err != nil {
		t.Fatalf("CountNewVideos: %v", err)
	}
	if counts["conv-1"] != 1 {
		t.Fatalf("expected 1 new video for alice in conv-1, got %d (counts=%v)", counts["conv-1"], counts)
	}
}

func TestCountNewVideos_NullSeenIsNotNew(t *testing.T) {
	db := newTestDB(t)
	if err := db.CreateConversation("conv-1", "invite-abc", "Test"); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if err := db.AddMember("conv-1", "alice"); err != nil {
		t.Fatalf("AddMember alice: %v", err)
	}
	// alice has never opened conv-1 (no conversation_seen row)
	if err := db.CreateVideo("vid-1", "conv-1", "bob", "/v.mp4", 0); err != nil {
		t.Fatalf("CreateVideo: %v", err)
	}

	counts, err := db.CountNewVideos("alice")
	if err != nil {
		t.Fatalf("CountNewVideos: %v", err)
	}
	if counts["conv-1"] != 0 {
		t.Fatalf("expected 0 new when last_seen is null, got %d", counts["conv-1"])
	}
}

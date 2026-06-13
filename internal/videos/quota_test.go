package videos_test

import (
	"testing"
	"waffle-app/internal/videos"
)

func TestQuota_AllowsWithinLimit(t *testing.T) {
	db := setupQueueTest(t)

	if err := db.CreateConversation("conv-1", "invite-abc", "Test"); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if err := db.CreateVideo("vid-1", "conv-1", "alice", "/path/1.mp4", 500); err != nil {
		t.Fatalf("CreateVideo: %v", err)
	}

	q := videos.NewQuota(db, 1000)
	ok, used, err := q.Check("alice", 500)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if !ok {
		t.Fatalf("expected within quota, used %d", used)
	}
	if used != 500 {
		t.Fatalf("expected used 500, got %d", used)
	}
}

func TestQuota_BlocksOverLimit(t *testing.T) {
	db := setupQueueTest(t)

	if err := db.CreateConversation("conv-1", "invite-abc", "Test"); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if err := db.CreateVideo("vid-1", "conv-1", "alice", "/path/1.mp4", 600); err != nil {
		t.Fatalf("CreateVideo: %v", err)
	}

	q := videos.NewQuota(db, 1000)
	ok, used, err := q.Check("alice", 500)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if ok {
		t.Fatalf("expected over quota, used %d", used)
	}
	if used != 600 {
		t.Fatalf("expected used 600, got %d", used)
	}
}

func TestQuota_OnlyCountsUploaderVideos(t *testing.T) {
	db := setupQueueTest(t)

	if err := db.CreateConversation("conv-1", "invite-abc", "Test"); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if err := db.CreateVideo("vid-1", "conv-1", "alice", "/path/1.mp4", 900); err != nil {
		t.Fatalf("CreateVideo: %v", err)
	}
	if err := db.CreateVideo("vid-2", "conv-1", "bob", "/path/2.mp4", 900); err != nil {
		t.Fatalf("CreateVideo: %v", err)
	}

	q := videos.NewQuota(db, 1000)
	ok, _, err := q.Check("bob", 100)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if !ok {
		t.Fatal("expected bob to be within quota")
	}
}

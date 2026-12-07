package videos_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"
	"waffle-app/internal/storage"
	"waffle-app/internal/videos"
)

func newRecoverTestDB(t *testing.T) *storage.DB {
	t.Helper()
	f, err := os.CreateTemp("", "waffle_recover_*.db")
	if err != nil {
		t.Fatalf("create temp db: %v", err)
	}
	f.Close()
	t.Cleanup(func() { os.Remove(f.Name()) })

	db, err := storage.New(f.Name())
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { db.Close() })

	if err := db.CreateConversation("conv-1", "invite-abc", "Test"); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	return db
}

func writeOriginal(t *testing.T, dir, convID, videoID, ext string) string {
	t.Helper()
	convDir := filepath.Join(dir, convID)
	if err := os.MkdirAll(convDir, 0o755); err != nil {
		t.Fatalf("create conversation dir: %v", err)
	}
	path := filepath.Join(convDir, "original_"+videoID+ext)
	if err := os.WriteFile(path, []byte("original"), 0o644); err != nil {
		t.Fatalf("write original: %v", err)
	}
	return path
}

func createVideo(t *testing.T, db *storage.DB, id, filename string, size int64) {
	t.Helper()
	if err := db.CreateVideo(id, "conv-1", "alice", filename, size); err != nil {
		t.Fatalf("CreateVideo %s: %v", id, err)
	}
}

func assertStatus(t *testing.T, db *storage.DB, id, want string) {
	t.Helper()
	video, err := db.GetVideoByID(id)
	if err != nil {
		t.Fatalf("GetVideoByID %s: %v", id, err)
	}
	if video == nil {
		t.Fatalf("video %s disappeared", id)
	}
	if video.Status != want {
		t.Fatalf("video %s status = %q, want %q", id, video.Status, want)
	}
}

func assertMissing(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("expected %s removed, stat err = %v", path, err)
	}
}

func assertExists(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("expected %s to survive: %v", path, err)
	}
}

func TestRecoverResubmitsPendingWithOriginal(t *testing.T) {
	db := newRecoverTestDB(t)
	dir := t.TempDir()

	original := writeOriginal(t, dir, "conv-1", "vid-1", ".mov")
	output := filepath.Join(dir, "conv-1", "vid-1.mp4")
	createVideo(t, db, "vid-1", output, 12)

	jobs := make(chan videos.TranscodeJob, 4)
	queue := videos.NewQueue(1, 4, db)
	queue.RunJob = func(job videos.TranscodeJob) { jobs <- job }
	queue.Start()
	t.Cleanup(queue.Stop)

	if err := videos.Recover(db, queue, dir); err != nil {
		t.Fatalf("Recover: %v", err)
	}

	select {
	case job := <-jobs:
		if job.VideoID != "vid-1" {
			t.Fatalf("job video id = %q", job.VideoID)
		}
		if job.InputPath != original {
			t.Fatalf("job input = %q, want %q", job.InputPath, original)
		}
		if job.OutputPath != output {
			t.Fatalf("job output = %q, want %q", job.OutputPath, output)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("pending video was not resubmitted")
	}

	assertStatus(t, db, "vid-1", "pending")
	assertExists(t, original)
}

func TestRecoverFailsPendingWithoutOriginal(t *testing.T) {
	db := newRecoverTestDB(t)
	dir := t.TempDir()

	createVideo(t, db, "vid-1", filepath.Join(dir, "conv-1", "vid-1.mp4"), 500)

	if err := videos.Recover(db, nil, dir); err != nil {
		t.Fatalf("Recover: %v", err)
	}

	assertStatus(t, db, "vid-1", "error")
	used, err := db.GetTotalStorageByUploader("alice")
	if err != nil {
		t.Fatalf("GetTotalStorageByUploader: %v", err)
	}
	if used != 0 {
		t.Fatalf("expected quota cleared, used %d", used)
	}
}

func TestRecoverRemovesOrphanAndReadyOriginals(t *testing.T) {
	db := newRecoverTestDB(t)
	dir := t.TempDir()

	pendingOriginal := writeOriginal(t, dir, "conv-1", "pending-1", ".mov")
	readyOriginal := writeOriginal(t, dir, "conv-1", "ready-1", ".mp4")
	orphanOriginal := writeOriginal(t, dir, "conv-1", "orphan-1", ".mov")

	createVideo(t, db, "pending-1", filepath.Join(dir, "conv-1", "pending-1.mp4"), 100)
	createVideo(t, db, "ready-1", filepath.Join(dir, "conv-1", "ready-1.mp4"), 200)
	if err := db.MarkVideoReady("ready-1", 200); err != nil {
		t.Fatalf("MarkVideoReady: %v", err)
	}

	queue := videos.NewQueue(1, 4, db)
	queue.RunJob = func(videos.TranscodeJob) {}
	queue.Start()
	t.Cleanup(queue.Stop)

	if err := videos.Recover(db, queue, dir); err != nil {
		t.Fatalf("Recover: %v", err)
	}

	assertExists(t, pendingOriginal)
	assertMissing(t, readyOriginal)
	assertMissing(t, orphanOriginal)
}

func TestRecoverFullQueueLeavesPending(t *testing.T) {
	db := newRecoverTestDB(t)
	dir := t.TempDir()

	original := writeOriginal(t, dir, "conv-1", "vid-1", ".mov")
	createVideo(t, db, "vid-1", filepath.Join(dir, "conv-1", "vid-1.mp4"), 100)

	// An unbuffered, unstarted queue rejects every submit.
	queue := videos.NewQueue(1, 0, db)
	if err := videos.Recover(db, queue, dir); err != nil {
		t.Fatalf("Recover: %v", err)
	}

	assertStatus(t, db, "vid-1", "pending")
	assertExists(t, original)
}

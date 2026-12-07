package videos

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"waffle-app/internal/media"
	"waffle-app/internal/storage"
)

func TestPosterPathFor(t *testing.T) {
	got := posterPathFor("/videos/conv-1/vid-1.mp4")
	if want := "/videos/conv-1/vid-1.jpg"; got != want {
		t.Fatalf("posterPathFor = %q, want %q", got, want)
	}
}

func TestFinalFailureRemovesOriginalAndClearsQuota(t *testing.T) {
	db := newTranscodeTestDB(t)
	dir := t.TempDir()
	inputPath := filepath.Join(dir, "original_vid-1.mov")
	outputPath := filepath.Join(dir, "vid-1.mp4")

	if err := os.WriteFile(inputPath, []byte("source bytes"), 0o644); err != nil {
		t.Fatalf("write input: %v", err)
	}
	if err := db.CreateConversation("conv-1", "invite-abc", "Test"); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if err := db.CreateVideo("vid-1", "conv-1", "alice", outputPath, int64(len("source bytes"))); err != nil {
		t.Fatalf("CreateVideo: %v", err)
	}

	previousProbe := media.ProbeFn
	media.ProbeFn = func(context.Context, string) (media.Probe, error) {
		return media.Probe{}, errors.New("ffprobe exploded")
	}
	t.Cleanup(func() { media.ProbeFn = previousProbe })

	previousDelay := retryDelay
	retryDelay = 0
	t.Cleanup(func() { retryDelay = previousDelay })

	transcode(db, "vid-1", inputPath, outputPath)

	if _, err := os.Stat(inputPath); !os.IsNotExist(err) {
		t.Fatalf("expected original removed, stat err = %v", err)
	}
	if _, err := os.Stat(outputPath); !os.IsNotExist(err) {
		t.Fatalf("expected partial output removed, stat err = %v", err)
	}
	if _, err := os.Stat(posterPathFor(outputPath)); !os.IsNotExist(err) {
		t.Fatalf("expected partial poster removed, stat err = %v", err)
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
		t.Fatalf("expected quota freed, used %d bytes", used)
	}
}

// newTranscodeTestDB opens a throwaway SQLite database.
func newTranscodeTestDB(t *testing.T) *storage.DB {
	t.Helper()
	f, err := os.CreateTemp("", "waffle_transcode_*.db")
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
	return db
}

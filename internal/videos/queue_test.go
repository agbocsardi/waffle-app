package videos_test

import (
	"sync"
	"testing"
	"time"
	"waffle-app/internal/storage"
	"waffle-app/internal/videos"
)

func setupQueueTest(t *testing.T) *storage.DB {
	t.Helper()
	db, _, _, _, _, _ := setupTest(t)
	return db
}

func TestQueue_ProcessesSubmittedJobs(t *testing.T) {
	db := setupQueueTest(t)

	var mu sync.Mutex
	var processed []string

	q := videos.NewQueue(1, 1, db)
	q.RunJob = func(job videos.TranscodeJob) {
		mu.Lock()
		processed = append(processed, job.VideoID)
		mu.Unlock()
	}
	q.Start()
	defer q.Stop()

	if err := q.Submit(videos.TranscodeJob{VideoID: "vid-1"}); err != nil {
		t.Fatalf("Submit: %v", err)
	}

	// Wait for the job to be processed.
	time.Sleep(50 * time.Millisecond)

	mu.Lock()
	if len(processed) != 1 || processed[0] != "vid-1" {
		t.Fatalf("expected vid-1 to be processed, got %v", processed)
	}
	mu.Unlock()
}

func TestQueue_RejectsWhenFull(t *testing.T) {
	db := setupQueueTest(t)

	block := make(chan struct{})
	q := videos.NewQueue(1, 1, db)
	q.RunJob = func(job videos.TranscodeJob) {
		<-block
	}
	q.Start()
	defer q.Stop()

	// First job starts the single worker. Second job fills the buffer.
	if err := q.Submit(videos.TranscodeJob{VideoID: "vid-1"}); err != nil {
		t.Fatalf("first Submit should succeed: %v", err)
	}

	// Wait briefly so vid-1 is picked up by the worker.
	time.Sleep(20 * time.Millisecond)

	if err := q.Submit(videos.TranscodeJob{VideoID: "vid-2"}); err != nil {
		t.Fatalf("second Submit should fill buffer: %v", err)
	}

	err := q.Submit(videos.TranscodeJob{VideoID: "vid-3"})
	if err == nil {
		t.Fatal("expected error when queue is full")
	}

	close(block)
}

func TestQueue_BoundsConcurrency(t *testing.T) {
	db := setupQueueTest(t)

	block := make(chan struct{})
	var running sync.WaitGroup
	running.Add(2)

	q := videos.NewQueue(2, 0, db)
	q.RunJob = func(job videos.TranscodeJob) {
		running.Done()
		<-block
	}
	q.Start()
	defer q.Stop()

	// Give workers time to start listening on the channel.
	time.Sleep(20 * time.Millisecond)

	// Submit two jobs; with two workers both should start.
	if err := q.Submit(videos.TranscodeJob{VideoID: "vid-1"}); err != nil {
		t.Fatalf("Submit vid-1: %v", err)
	}
	if err := q.Submit(videos.TranscodeJob{VideoID: "vid-2"}); err != nil {
		t.Fatalf("Submit vid-2: %v", err)
	}

	done := make(chan struct{})
	go func() {
		running.Wait()
		close(done)
	}()

	select {
	case <-done:
		// Both workers picked up a job.
	case <-time.After(time.Second):
		t.Fatal("expected both jobs to start concurrently")
	}

	// A third job should be rejected while both workers are busy.
	err := q.Submit(videos.TranscodeJob{VideoID: "vid-3"})
	if err == nil {
		t.Fatal("expected error when all workers are busy")
	}

	close(block)
}

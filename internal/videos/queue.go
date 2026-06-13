package videos

import (
	"errors"
	"log/slog"
	"sync"
	"waffle-app/internal/storage"
)

var ErrQueueFull = errors.New("transcode queue is full")

// TranscodeJob describes a single background transcoding task.
type TranscodeJob struct {
	VideoID    string
	InputPath  string
	OutputPath string
}

// Queue limits concurrent FFmpeg transcoding and buffers excess jobs.
type Queue struct {
	db      *storage.DB
	jobs    chan TranscodeJob
	workers int
	wg      sync.WaitGroup
	stop    chan struct{}
	started bool
	mu      sync.Mutex

	// RunJob executes a transcode job. It defaults to the FFmpeg-backed worker
	// and is exposed so tests can inject a fake worker.
	RunJob func(TranscodeJob)
}

// NewQueue creates a transcoding queue with the given worker and buffer sizes.
func NewQueue(workers, buffer int, db *storage.DB) *Queue {
	if workers < 1 {
		workers = 1
	}
	if buffer < 0 {
		buffer = 0
	}
	return &Queue{
		db:      db,
		jobs:    make(chan TranscodeJob, buffer),
		workers: workers,
		stop:    make(chan struct{}),
	}
}

// Start launches the worker goroutines. It is safe to call only once.
func (q *Queue) Start() {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.started {
		return
	}
	q.started = true

	worker := q.RunJob
	if worker == nil {
		worker = q.runFFmpegJob
	}

	for i := 0; i < q.workers; i++ {
		q.wg.Add(1)
		go q.loop(worker)
	}
}

// Stop signals workers to finish after processing pending jobs and waits for them.
func (q *Queue) Stop() {
	q.mu.Lock()
	if !q.started {
		q.mu.Unlock()
		return
	}
	q.started = false
	close(q.stop)
	q.mu.Unlock()
	q.wg.Wait()
}

// Submit adds a job to the queue. It returns ErrQueueFull if no buffer is available.
func (q *Queue) Submit(job TranscodeJob) error {
	select {
	case q.jobs <- job:
		slog.Info("transcode job queued", "video_id", job.VideoID)
		return nil
	default:
		return ErrQueueFull
	}
}

func (q *Queue) loop(worker func(TranscodeJob)) {
	defer q.wg.Done()
	for {
		select {
		case <-q.stop:
			return
		case job, ok := <-q.jobs:
			if !ok {
				return
			}
			worker(job)
		}
	}
}

func (q *Queue) runFFmpegJob(job TranscodeJob) {
	transcode(q.db, job.VideoID, job.InputPath, job.OutputPath)
}

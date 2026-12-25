// Package uploads owns the resumable background-upload queue for encrypted
// Waffle videos. It seals and stages every ciphertext blob on disk so native
// URLSession/WorkManager uploaders can stream files without holding video in
// memory, and persists the ordered upload steps so an interrupted process can
// resume from the exact remaining step.
package uploads

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"tangled.org/agbocsardi.com/sippy/core/atproto/spaces"
	"tangled.org/agbocsardi.com/sippy/core/blob"
	"tangled.org/agbocsardi.com/sippy/core/groupkeys"
	"tangled.org/agbocsardi.com/sippy/core/media"
	"tangled.org/agbocsardi.com/sippy/core/waffle"
)

const (
	// StatePending is a prepared job whose first step has not been requested.
	StatePending = "pending"
	// StateUploading is a job uploading sealed blobs.
	StateUploading = "uploading"
	// StatePublishing is a job whose blobs are done and whose record is next.
	StatePublishing = "publishing"
	// StateDone is a job whose record was created successfully.
	StateDone = "done"
	// StateFailed is a job rejected permanently and not retried automatically.
	StateFailed = "failed"

	// StepKindBlob uploads one sealed ciphertext blob via uploadBlob.
	StepKindBlob = "blob"
	// StepKindRecord creates the video record after every blob is verified.
	StepKindRecord = "record"

	queueFileName  = "queue.json"
	queueVersion   = 1
	queueFilePerm  = 0o600
	queueDirPerm   = 0o700
	blobFilePerm   = 0o600
	maxInitBytes   = 200_000
	maxDurations   = 64 * 1024
	maxSegments    = 1000
	maxSegmentSize = 5_000_000

	jsonContentType = "application/json"

	tidAlphabet = "234567abcdefghijklmnopqrstuvwxyz"
	tidLength   = 13
)

var (
	// ErrRetryable marks a transient failure (5xx, 429, 408) that should be
	// retried without discarding the job or advancing its step.
	ErrRetryable = errors.New("uploads: retryable upload failure")
	// ErrNonceRetry marks a DPoP nonce challenge (401 or 400
	// use_dpop_nonce) that should be retried with a fresh proof and nonce.
	ErrNonceRetry = errors.New("uploads: DPoP nonce retry required")
	// ErrAuthRefreshRequired marks a rejected access token (401/invalid_token)
	// that should be retried once after a bounded forced OAuth refresh.
	ErrAuthRefreshRequired = errors.New("uploads: access token rejected; refresh required")
	// ErrAuthRejected marks a rejected access token after the single bounded
	// refresh already ran; the job is failed and the app must re-authenticate.
	ErrAuthRejected = errors.New("uploads: authentication rejected after refresh")
)

// Step is one request the app must execute before the video is published.
type Step struct {
	Index int `json:"index"`
	// Kind is StepKindBlob or StepKindRecord.
	Kind string `json:"kind"`
	// CID and BodyPath identify a staged blob for StepKindBlob.
	CID      string `json:"cid,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
	BodyPath string `json:"bodyPath,omitempty"`
	// ExpectedRef is the exact blob receipt the PDS must return.
	ExpectedRef spaces.BlobRef `json:"expectedRef,omitempty"`
	// Space, RKey, Collection and Record describe the StepKindRecord write.
	Space      string              `json:"space,omitempty"`
	RKey       string              `json:"rkey,omitempty"`
	Collection string              `json:"collection,omitempty"`
	Record     *waffle.VideoRecord `json:"record,omitempty"`
	Done       bool                `json:"done,omitempty"`
	Failed     bool                `json:"failed,omitempty"`
}

// Job is one prepared encrypted video upload, persisted atomically in
// queue.json together with its sealed blobs under the queue directory.
type Job struct {
	ID                string `json:"id"`
	ConversationID    string `json:"conversationId"`
	AuthorDID         string `json:"authorDid"`
	State             string `json:"state"`
	CreatedAtMs       int64  `json:"createdAtMs"`
	LastError         string `json:"lastError,omitempty"`
	AuthRetries       int    `json:"authRetries,omitempty"`
	AuthRefreshIssued bool   `json:"authRefreshIssued,omitempty"`
	Steps             []Step `json:"steps"`
}

type queueFile struct {
	Version int   `json:"version"`
	Jobs    []Job `json:"jobs"`
}

// Queue is a concurrency-safe, disk-backed upload queue. Its directory holds
// queue.json and one subdirectory per job whose files are named by raw CID.
type Queue struct {
	mu    sync.Mutex
	dir   string
	jobs  map[string]*Job
	order []string
}

// Open creates dir if needed and loads queue.json. A missing, corrupt or
// unsupported queue file opens as an empty queue so the app never crashes on
// disposable local state. Every subsequent operation reloads under an advisory
// directory lock so multiple instances over the same directory stay coherent.
func Open(dir string) (*Queue, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("uploads: queue directory is required")
	}
	if err := os.MkdirAll(dir, queueDirPerm); err != nil {
		return nil, fmt.Errorf("uploads: create queue directory: %w", err)
	}
	q := &Queue{
		dir:  dir,
		jobs: make(map[string]*Job),
	}
	if err := q.withFileLock(func() error { return nil }); err != nil {
		return nil, err
	}
	return q, nil
}

func (q *Queue) withFileLock(fn func() error) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	unlock, err := lockQueueDir(q.dir)
	if err != nil {
		return fmt.Errorf("uploads: lock queue directory: %w", err)
	}
	defer unlock()
	q.reloadLocked()
	return fn()
}

func (q *Queue) reloadLocked() {
	jobs := make(map[string]*Job)
	var order []string
	raw, err := os.ReadFile(filepath.Join(q.dir, queueFileName))
	if err != nil {
		q.jobs = jobs
		q.order = order
		return
	}
	var file queueFile
	if err := json.Unmarshal(raw, &file); err != nil || file.Version != queueVersion {
		q.jobs = jobs
		q.order = order
		return
	}
	for _, stored := range file.Jobs {
		job := stored
		if !validJobID(job.ID) {
			continue
		}
		if _, duplicate := jobs[job.ID]; duplicate {
			continue
		}
		if job.Steps == nil {
			job.Steps = []Step{}
		}
		jobs[job.ID] = &job
		order = append(order, job.ID)
	}
	q.jobs = jobs
	q.order = order
}

// PrepareEncrypted validates the staged fragmented MP4, seals every blob under
// a fresh per-video CEK, wraps the CEK for recipients in a PQ key envelope,
// writes every sealed blob atomically under dir/<jobID>/<cid>, and commits the
// ordered steps to queue.json. Any failure before that commit removes the
// job's staged directory.
func (q *Queue) PrepareEncrypted(convID, authorDID, stagingDir string, aspectW, aspectH int64, meta *media.Metadata, recipients []groupkeys.Recipient) (Job, error) {
	if q == nil {
		return Job{}, errors.New("uploads: nil queue")
	}
	canonicalConv, ok := waffle.CanonicalConversationSpace(convID)
	if !ok {
		return Job{}, fmt.Errorf("uploads: invalid conversation space URI %q", convID)
	}
	convID = canonicalConv
	if !waffle.IsValidDID(authorDID) {
		return Job{}, fmt.Errorf("uploads: invalid author DID %q", authorDID)
	}
	if len(recipients) == 0 {
		return Job{}, errors.New("uploads: at least one recipient key is required")
	}
	if strings.TrimSpace(stagingDir) == "" {
		return Job{}, errors.New("uploads: staging directory is required")
	}

	rawDurations, err := readBoundedRegularFile(filepath.Join(stagingDir, "durations.json"), maxDurations)
	if err != nil {
		return Job{}, fmt.Errorf("uploads: read durations.json: %w", err)
	}
	var durations []int64
	if err := json.Unmarshal(rawDurations, &durations); err != nil {
		return Job{}, fmt.Errorf("uploads: decode durations.json: %w", err)
	}
	if len(durations) < 1 || len(durations) > maxSegments {
		return Job{}, fmt.Errorf("uploads: durations.json segment count %d out of range [1, %d]", len(durations), maxSegments)
	}
	sealer, err := waffle.NewSealer(durations)
	if err != nil {
		return Job{}, err
	}

	var jobID string
	if err := q.withFileLock(func() error {
		var err error
		jobID, err = q.uniqueJobIDLocked()
		return err
	}); err != nil {
		return Job{}, err
	}
	jobDir := filepath.Join(q.dir, jobID)
	committed := false
	defer func() {
		if !committed {
			_ = os.RemoveAll(jobDir)
		}
	}()
	if err := os.MkdirAll(jobDir, queueDirPerm); err != nil {
		return Job{}, fmt.Errorf("uploads: create job directory: %w", err)
	}

	written := make(map[string]struct{}, 4+len(durations))
	stageBytes := func(data []byte) (string, error) {
		cid, err := blob.CIDForRaw(bytes.NewReader(data))
		if err != nil {
			return "", err
		}
		if err := blob.ValidateCID(cid); err != nil {
			return "", err
		}
		if _, ok := written[cid]; !ok {
			if err := writeFileAtomic(jobDir, cid, data, blobFilePerm); err != nil {
				return "", fmt.Errorf("uploads: stage blob %s: %w", cid, err)
			}
			written[cid] = struct{}{}
		}
		return cid, nil
	}

	initData, err := readBoundedRegularFile(filepath.Join(stagingDir, "init.mp4"), maxInitBytes)
	if err != nil {
		return Job{}, fmt.Errorf("uploads: read init.mp4: %w", err)
	}
	sealedInit, err := sealer.Add(-1, initData)
	if err != nil {
		return Job{}, err
	}
	if _, err := stageBytes(sealedInit); err != nil {
		return Job{}, err
	}
	initData, sealedInit = nil, nil

	// Stream one segment at a time so peak RAM stays bounded to a single
	// segment regardless of video length.
	for i := range durations {
		segPlain, err := readBoundedRegularFile(filepath.Join(stagingDir, fmt.Sprintf("seg-%d.m4s", i)), maxSegmentSize)
		if err != nil {
			return Job{}, fmt.Errorf("uploads: read segment %d: %w", i, err)
		}
		sealedSeg, err := sealer.Add(i, segPlain)
		if err != nil {
			return Job{}, err
		}
		if _, err := stageBytes(sealedSeg); err != nil {
			return Job{}, err
		}
	}

	if meta != nil {
		sealedMeta, err := sealer.AddMetadata(*meta)
		if err != nil {
			return Job{}, err
		}
		if _, err := stageBytes(sealedMeta); err != nil {
			return Job{}, err
		}
	}
	rec, cek, err := sealer.Finish()
	if err != nil {
		return Job{}, err
	}
	if w, h := waffle.CleanAspect(aspectW, aspectH); w > 0 && h > 0 {
		rec.AspectRatio = &waffle.AspectRatio{Width: w, Height: h}
	}
	rkey, err := newTID(time.Now().UTC())
	if err != nil {
		return Job{}, err
	}
	envelope, err := groupkeys.WrapCEK(groupkeys.WrapContext{
		SpaceURI:  convID,
		AuthorDID: authorDID,
		RKey:      rkey,
	}, cek, recipients)
	if err != nil {
		return Job{}, err
	}
	if err := rec.AttachKeyEnvelope(groupkeys.SchemeHybridMlKem768X25519V1, envelope); err != nil {
		return Job{}, err
	}
	if err := rec.Validate(); err != nil {
		return Job{}, err
	}
	if _, err := stageBytes(envelope); err != nil {
		return Job{}, err
	}

	refs := make([]spaces.BlobRef, 0, 4+len(rec.Media.Segments))
	refs = append(refs, rec.Media.Init)
	for i := range rec.Media.Segments {
		refs = append(refs, rec.Media.Segments[i].Blob)
	}
	if rec.Media.Metadata != nil {
		refs = append(refs, *rec.Media.Metadata)
	}
	if rec.Media.Key != nil {
		refs = append(refs, rec.Media.Key.Envelope)
	}

	steps := make([]Step, 0, len(refs)+1)
	for _, ref := range refs {
		cid := ref.Ref.Link
		if err := blob.ValidateCID(cid); err != nil {
			return Job{}, fmt.Errorf("uploads: staged blob CID %q: %w", cid, err)
		}
		if _, ok := written[cid]; !ok {
			return Job{}, fmt.Errorf("uploads: staged blob %s missing on disk", cid)
		}
		steps = append(steps, Step{
			Index:       len(steps),
			Kind:        StepKindBlob,
			CID:         cid,
			MimeType:    ref.MimeType,
			BodyPath:    filepath.Join(jobDir, cid),
			ExpectedRef: ref,
		})
	}
	steps = append(steps, Step{
		Index:      len(steps),
		Kind:       StepKindRecord,
		MimeType:   jsonContentType,
		Space:      convID,
		RKey:       rkey,
		Collection: waffle.CollectionVideo,
		Record:     &rec,
	})

	var out Job
	if err := q.withFileLock(func() error {
		if _, exists := q.jobs[jobID]; exists {
			return fmt.Errorf("uploads: job ID collision %q", jobID)
		}
		job := &Job{
			ID:             jobID,
			ConversationID: convID,
			AuthorDID:      authorDID,
			State:          StatePending,
			CreatedAtMs:    time.Now().UnixMilli(),
			Steps:          steps,
		}
		q.jobs[jobID] = job
		q.order = append(q.order, jobID)
		if err := q.persistLocked(); err != nil {
			delete(q.jobs, jobID)
			q.order = q.order[:len(q.order)-1]
			return err
		}
		out = cloneJob(*job)
		return nil
	}); err != nil {
		return Job{}, err
	}
	committed = true
	return out, nil
}

// NextStep returns the first incomplete step and advances the job state to
// uploading (blob steps) or publishing (the final record step). It returns
// (Step{}, false, nil) when the job is already done.
func (q *Queue) NextStep(jobID string) (Step, bool, error) {
	if q == nil {
		return Step{}, false, errors.New("uploads: nil queue")
	}
	var (
		out Step
		has bool
	)
	err := q.withFileLock(func() error {
		job, ok := q.jobs[jobID]
		if !ok {
			return fmt.Errorf("uploads: unknown job %q", jobID)
		}
		switch job.State {
		case StateDone:
			return nil
		case StateFailed:
			return fmt.Errorf("uploads: job %q failed: %s", jobID, job.LastError)
		}
		for i := range job.Steps {
			step := &job.Steps[i]
			if step.Done {
				continue
			}
			if step.Failed {
				return fmt.Errorf("uploads: step %d of job %q failed", i, jobID)
			}
			switch step.Kind {
			case StepKindBlob:
				if step.CID == "" || blob.ValidateCID(step.CID) != nil {
					return fmt.Errorf("uploads: job %q step %d has invalid blob CID", jobID, i)
				}
				step.BodyPath = filepath.Join(q.dir, job.ID, step.CID)
				if job.State == StatePending {
					oldState := job.State
					job.State = StateUploading
					if err := q.persistLocked(); err != nil {
						job.State = oldState
						return err
					}
				}
			case StepKindRecord:
				if step.Record == nil || step.Space == "" || step.RKey == "" {
					return fmt.Errorf("uploads: job %q record step is incomplete", jobID)
				}
				if job.State != StatePublishing {
					oldState := job.State
					job.State = StatePublishing
					if err := q.persistLocked(); err != nil {
						job.State = oldState
						return err
					}
				}
			default:
				return fmt.Errorf("uploads: job %q step %d has unknown kind %q", jobID, i, step.Kind)
			}
			out = cloneStep(*step)
			has = true
			return nil
		}
		return nil
	})
	return out, has, err
}

// Retry resets a permanently failed job back to a runnable state so the next
// NextStep/upload run can resume from the first incomplete step. It verifies
// that any remaining blob file is still present on disk before clearing failure.
func (q *Queue) Retry(jobID string) error {
	if q == nil {
		return errors.New("uploads: nil queue")
	}
	return q.withFileLock(func() error {
		job, ok := q.jobs[jobID]
		if !ok {
			return fmt.Errorf("uploads: unknown job %q", jobID)
		}
		switch job.State {
		case StateDone:
			return fmt.Errorf("uploads: job %q is already done", jobID)
		case StatePending, StateUploading, StatePublishing:
			return nil
		}
		nextIdx := -1
		completedBlobs := 0
		for i := range job.Steps {
			if job.Steps[i].Done {
				if job.Steps[i].Kind == StepKindBlob {
					completedBlobs++
				}
				continue
			}
			if nextIdx < 0 {
				nextIdx = i
			}
			if job.Steps[i].Kind == StepKindBlob {
				if job.Steps[i].CID == "" || blob.ValidateCID(job.Steps[i].CID) != nil {
					return fmt.Errorf("uploads: job %q step %d has invalid blob CID", jobID, i)
				}
				p := filepath.Join(q.dir, job.ID, job.Steps[i].CID)
				info, err := os.Lstat(p)
				if err != nil || !info.Mode().IsRegular() {
					return fmt.Errorf("uploads: job %q staged blob %s is missing", jobID, job.Steps[i].CID)
				}
			}
		}
		oldState, oldLast := job.State, job.LastError
		oldRetries, oldIssued := job.AuthRetries, job.AuthRefreshIssued
		oldSteps := append([]Step(nil), job.Steps...)
		for i := range job.Steps {
			if !job.Steps[i].Done {
				job.Steps[i].Failed = false
			}
		}
		job.LastError = ""
		job.AuthRetries = 0
		job.AuthRefreshIssued = false
		switch {
		case nextIdx < 0:
			job.State = StateDone
		case job.Steps[nextIdx].Kind == StepKindRecord:
			job.State = StatePublishing
		case completedBlobs > 0:
			job.State = StateUploading
		default:
			job.State = StatePending
		}
		if err := q.persistLocked(); err != nil {
			job.State, job.LastError, job.Steps = oldState, oldLast, oldSteps
			job.AuthRetries, job.AuthRefreshIssued = oldRetries, oldIssued
			return err
		}
		return nil
	})
}

// ClaimAuthRefresh atomically claims the single bounded forced refresh for a
// job whose step was rejected for an expired/revoked access token. It returns
// true only the first time; subsequent requests reuse the already issued token.
func (q *Queue) ClaimAuthRefresh(jobID string) (bool, error) {
	if q == nil {
		return false, errors.New("uploads: nil queue")
	}
	claimed := false
	err := q.withFileLock(func() error {
		job, ok := q.jobs[jobID]
		if !ok {
			return fmt.Errorf("uploads: unknown job %q", jobID)
		}
		if job.AuthRetries <= 0 || job.AuthRefreshIssued {
			return nil
		}
		old := job.AuthRefreshIssued
		job.AuthRefreshIssued = true
		if err := q.persistLocked(); err != nil {
			job.AuthRefreshIssued = old
			return err
		}
		claimed = true
		return nil
	})
	return claimed, err
}

// ClearAuthRefresh forgets a claimed refresh that failed transiently so a later
// attempt can retry it, without changing the bounded retry count.
func (q *Queue) ClearAuthRefresh(jobID string) error {
	if q == nil {
		return errors.New("uploads: nil queue")
	}
	return q.withFileLock(func() error {
		job, ok := q.jobs[jobID]
		if !ok {
			return fmt.Errorf("uploads: unknown job %q", jobID)
		}
		if !job.AuthRefreshIssued {
			return nil
		}
		job.AuthRefreshIssued = false
		return q.persistLocked()
	})
}

// CompleteStep consumes one PDS HTTP response for the first incomplete step.
// Prefer CompleteStepAt when the caller knows the step index from NextStep so
// duplicate or out-of-order background completions can never advance a later step.
func (q *Queue) CompleteStep(jobID string, status int, respBody []byte) (done bool, err error) {
	return q.completeStep(jobID, -1, status, respBody, false)
}

// CompleteStepAt consumes one PDS HTTP response for the explicit stepIndex
// returned by NextStep. A duplicate completion for an already-completed step
// is ignored idempotently without advancing later steps; an out-of-order
// completion for a future step is rejected without mutating state.
func (q *Queue) CompleteStepAt(jobID string, stepIndex int, status int, respBody []byte) (done bool, err error) {
	if stepIndex < 0 {
		return false, fmt.Errorf("uploads: invalid step index %d", stepIndex)
	}
	return q.completeStep(jobID, stepIndex, status, respBody, false)
}

// CompleteStepWithNonce behaves like CompleteStepAt (or CompleteStep when
// stepIndex < 0) and records whether the response carried a fresh DPoP-Nonce
// header so genuine 401 DPoP nonce challenges are distinguished from 401
// invalid_token / revoked-token rejections.
func (q *Queue) CompleteStepWithNonce(jobID string, stepIndex int, status int, respBody []byte, hasNewNonce bool) (done bool, err error) {
	return q.completeStep(jobID, stepIndex, status, respBody, hasNewNonce)
}

func (q *Queue) completeStep(jobID string, expectedIndex int, status int, respBody []byte, hasNewNonce bool) (done bool, err error) {
	if q == nil {
		return false, errors.New("uploads: nil queue")
	}
	var removePath string
	var removeAll bool
	err = q.withFileLock(func() error {
		job, ok := q.jobs[jobID]
		if !ok {
			return fmt.Errorf("uploads: unknown job %q", jobID)
		}
		if expectedIndex >= 0 {
			if expectedIndex >= len(job.Steps) {
				return fmt.Errorf("uploads: step index %d out of range for job %q", expectedIndex, jobID)
			}
			if job.Steps[expectedIndex].Done {
				// Stale duplicate completion for an already-finished step: ignore safely.
				done = job.State == StateDone
				return nil
			}
		}
		switch job.State {
		case StateDone:
			done = true
			return nil
		case StateFailed:
			return fmt.Errorf("uploads: job %q failed: %s", jobID, job.LastError)
		}
		idx := -1
		for i := range job.Steps {
			if !job.Steps[i].Done {
				idx = i
				break
			}
		}
		if idx < 0 {
			oldState := job.State
			job.State = StateDone
			if err := q.persistLocked(); err != nil {
				job.State = oldState
				return err
			}
			removePath = filepath.Join(q.dir, job.ID)
			removeAll = true
			done = true
			return nil
		}
		if expectedIndex >= 0 && expectedIndex != idx {
			return fmt.Errorf("uploads: out-of-order step %d for job %q (expected %d)", expectedIndex, jobID, idx)
		}
		step := &job.Steps[idx]
		markFailed := func(msg string) error {
			oldState, oldLast, oldFailed := job.State, job.LastError, step.Failed
			job.State = StateFailed
			job.LastError = msg
			step.Failed = true
			if err := q.persistLocked(); err != nil {
				job.State, job.LastError, step.Failed = oldState, oldLast, oldFailed
				return err
			}
			return nil
		}
		if isNonceRetryStatus(status, respBody, hasNewNonce) {
			return fmt.Errorf("%w: status %d", ErrNonceRetry, status)
		}
		if isAuthRejectedStatus(status, respBody, hasNewNonce) {
			msg := fmt.Sprintf("HTTP %d", status)
			if name := xrpcErrorName(respBody); name != "" {
				msg += " (" + name + ")"
			}
			if job.AuthRefreshIssued {
				// The single bounded refresh was already issued; a rejection
				// now is definitive and fails the job.
				if perr := markFailed(msg); perr != nil {
					return perr
				}
				return fmt.Errorf("%w: %s", ErrAuthRejected, msg)
			}
			if job.AuthRetries == 0 {
				oldLast := job.LastError
				oldRetries, oldIssued := job.AuthRetries, job.AuthRefreshIssued
				job.AuthRetries = 1
				job.AuthRefreshIssued = false
				job.LastError = msg
				if err := q.persistLocked(); err != nil {
					job.LastError = oldLast
					job.AuthRetries, job.AuthRefreshIssued = oldRetries, oldIssued
					return err
				}
			}
			// Duplicate stale 401s before UploadRequest claims the refresh stay
			// retryable and never fail the job prematurely.
			return fmt.Errorf("%w: %s", ErrAuthRefreshRequired, msg)
		}
		if status <= 0 || status >= 500 || status == http.StatusTooManyRequests || status == http.StatusRequestTimeout {
			oldLast := job.LastError
			if status <= 0 {
				job.LastError = "transport error"
			} else {
				job.LastError = fmt.Sprintf("HTTP %d", status)
			}
			if err := q.persistLocked(); err != nil {
				job.LastError = oldLast
				return err
			}
			return fmt.Errorf("%w: status %d", ErrRetryable, status)
		}
		if status < 200 || status > 299 {
			msg := fmt.Sprintf("HTTP %d", status)
			if name := xrpcErrorName(respBody); name != "" {
				msg += " (" + name + ")"
			}
			if perr := markFailed(msg); perr != nil {
				return perr
			}
			return fmt.Errorf("uploads: permanent upload failure: %s", msg)
		}

		switch step.Kind {
		case StepKindBlob:
			var payload struct {
				Blob spaces.BlobRef `json:"blob"`
			}
			if err := json.Unmarshal(respBody, &payload); err != nil {
				if perr := markFailed("invalid blob receipt JSON"); perr != nil {
					return perr
				}
				return fmt.Errorf("uploads: decode blob receipt: %w", err)
			}
			if payload.Blob != step.ExpectedRef {
				if perr := markFailed("blob receipt mismatch"); perr != nil {
					return perr
				}
				return fmt.Errorf("uploads: blob receipt does not match expected reference")
			}
			oldStep, oldLast := *step, job.LastError
			oldRetries, oldIssued := job.AuthRetries, job.AuthRefreshIssued
			step.Done = true
			step.Failed = false
			job.LastError = ""
			job.AuthRetries = 0
			job.AuthRefreshIssued = false
			if err := q.persistLocked(); err != nil {
				*step = oldStep
				job.LastError = oldLast
				job.AuthRetries, job.AuthRefreshIssued = oldRetries, oldIssued
				return err
			}
			if blob.ValidateCID(step.CID) == nil {
				removePath = filepath.Join(q.dir, job.ID, step.CID)
			}
			return nil
		case StepKindRecord:
			var payload struct {
				URI string `json:"uri"`
				CID string `json:"cid"`
			}
			if err := json.Unmarshal(respBody, &payload); err != nil {
				if perr := markFailed("invalid record receipt JSON"); perr != nil {
					return perr
				}
				return fmt.Errorf("uploads: decode record receipt: %w", err)
			}
			if strings.TrimSpace(payload.URI) == "" || strings.TrimSpace(payload.CID) == "" {
				if perr := markFailed("record receipt missing uri or cid"); perr != nil {
					return perr
				}
				return errors.New("uploads: record receipt is missing uri or cid")
			}
			oldStep, oldState, oldLast := *step, job.State, job.LastError
			oldRetries, oldIssued := job.AuthRetries, job.AuthRefreshIssued
			step.Done = true
			step.Failed = false
			job.LastError = ""
			job.AuthRetries = 0
			job.AuthRefreshIssued = false
			job.State = StateDone
			if err := q.persistLocked(); err != nil {
				*step = oldStep
				job.State = oldState
				job.LastError = oldLast
				job.AuthRetries, job.AuthRefreshIssued = oldRetries, oldIssued
				return err
			}
			removePath = filepath.Join(q.dir, job.ID)
			removeAll = true
			done = true
			return nil
		default:
			return fmt.Errorf("uploads: unknown step kind %q", step.Kind)
		}
	})
	if removePath != "" {
		if removeAll {
			_ = os.RemoveAll(removePath)
		} else {
			_ = os.Remove(removePath)
		}
	}
	return done, err
}

// Pending returns every job whose state is not done, in insertion order.
func (q *Queue) Pending() []Job {
	if q == nil {
		return []Job{}
	}
	out := []Job{}
	_ = q.withFileLock(func() error {
		out = make([]Job, 0, len(q.order))
		for _, id := range q.order {
			job, ok := q.jobs[id]
			if !ok || job.State == StateDone {
				continue
			}
			out = append(out, cloneJob(*job))
		}
		return nil
	})
	return out
}

// Get returns a copy of one job by ID.
func (q *Queue) Get(jobID string) (Job, bool) {
	if q == nil {
		return Job{}, false
	}
	var (
		out   Job
		found bool
	)
	_ = q.withFileLock(func() error {
		job, ok := q.jobs[jobID]
		if ok {
			out = cloneJob(*job)
			found = true
		}
		return nil
	})
	return out, found
}

// Cancel removes a job from the queue and deletes its staged blobs. The queue
// index is updated atomically before the directory is removed, so a crash can
// leave only unreferenced files, never a job whose blobs are gone.
func (q *Queue) Cancel(jobID string) error {
	if q == nil {
		return errors.New("uploads: nil queue")
	}
	var removeDir string
	err := q.withFileLock(func() error {
		job, ok := q.jobs[jobID]
		if !ok {
			return fmt.Errorf("uploads: unknown job %q", jobID)
		}
		oldOrder := append([]string(nil), q.order...)
		nextOrder := make([]string, 0, len(q.order)-1)
		for _, id := range q.order {
			if id != jobID {
				nextOrder = append(nextOrder, id)
			}
		}
		delete(q.jobs, jobID)
		q.order = nextOrder
		if err := q.persistLocked(); err != nil {
			q.jobs[jobID] = job
			q.order = oldOrder
			return err
		}
		removeDir = filepath.Join(q.dir, job.ID)
		return nil
	})
	if err != nil {
		return err
	}
	if removeDir != "" {
		_ = os.RemoveAll(removeDir)
	}
	return nil
}

func (q *Queue) uniqueJobIDLocked() (string, error) {
	for attempt := 0; attempt < 8; attempt++ {
		id, err := newTID(time.Now().UTC())
		if err != nil {
			return "", err
		}
		if _, exists := q.jobs[id]; !exists && validJobID(id) {
			return id, nil
		}
	}
	return "", errors.New("uploads: could not allocate a unique job ID")
}

func (q *Queue) persistLocked() error {
	file := queueFile{
		Version: queueVersion,
		Jobs:    make([]Job, 0, len(q.order)),
	}
	for _, id := range q.order {
		job, ok := q.jobs[id]
		if !ok {
			continue
		}
		file.Jobs = append(file.Jobs, *job)
	}
	raw, err := json.Marshal(file)
	if err != nil {
		return fmt.Errorf("uploads: encode queue: %w", err)
	}
	if err := writeFileAtomic(q.dir, queueFileName, raw, queueFilePerm); err != nil {
		return fmt.Errorf("uploads: persist queue: %w", err)
	}
	return nil
}

func writeFileAtomic(dir, name string, data []byte, perm os.FileMode) error {
	if err := os.MkdirAll(dir, queueDirPerm); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	if err := tmp.Chmod(perm); err != nil {
		cleanup()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, filepath.Join(dir, name)); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

func readBoundedRegularFile(path string, maxBytes int64) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("not a regular file: %s", filepath.Base(path))
	}
	if info.Size() > maxBytes {
		return nil, fmt.Errorf("%s exceeds %d byte limit", filepath.Base(path), maxBytes)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("%s exceeds %d byte limit", filepath.Base(path), maxBytes)
	}
	return data, nil
}

func isNonceRetryStatus(status int, body []byte, hasNewNonce bool) bool {
	if status != http.StatusBadRequest && status != http.StatusUnauthorized {
		return false
	}
	name := xrpcErrorName(body)
	if name == "use_dpop_nonce" {
		return true
	}
	// Only an otherwise-empty 401 carrying a fresh DPoP-Nonce header is a
	// legacy nonce challenge. Any named error (invalid_token, etc.) is an auth
	// rejection even when the server also refreshes its nonce header.
	return status == http.StatusUnauthorized && name == "" && hasNewNonce
}

func isAuthRejectedStatus(status int, body []byte, hasNewNonce bool) bool {
	if isNonceRetryStatus(status, body, hasNewNonce) {
		return false
	}
	if status == http.StatusUnauthorized {
		return true
	}
	if status != http.StatusBadRequest {
		return false
	}
	switch xrpcErrorName(body) {
	case "invalid_token", "invalid_dpop_proof", "AuthenticationRequired", "AuthMissing":
		return true
	}
	return false
}

func xrpcErrorName(body []byte) string {
	var payload struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(body, &payload) != nil || payload.Error == "" || len(payload.Error) > 64 {
		return ""
	}
	return payload.Error
}

func validJobID(id string) bool {
	if id == "" || id == "." || id == ".." {
		return false
	}
	if strings.ContainsAny(id, `/\`) || strings.ContainsRune(id, 0) {
		return false
	}
	return true
}

func cloneStep(step Step) Step {
	if step.Record != nil {
		rec := *step.Record
		step.Record = &rec
	}
	return step
}

func cloneJob(job Job) Job {
	steps := make([]Step, len(job.Steps))
	for i, step := range job.Steps {
		steps[i] = cloneStep(step)
	}
	job.Steps = steps
	return job
}

var (
	tidMu       sync.Mutex
	tidClockSet bool
	tidClockID  uint16
	tidLastUs   int64
)

func newTID(at time.Time) (string, error) {
	tidMu.Lock()
	defer tidMu.Unlock()
	if !tidClockSet {
		var buf [2]byte
		if _, err := rand.Read(buf[:]); err != nil {
			return "", fmt.Errorf("uploads: generate TID clock: %w", err)
		}
		tidClockID = binary.BigEndian.Uint16(buf[:]) & 0x3ff
		tidClockSet = true
	}
	us := at.UnixMicro()
	if us <= tidLastUs {
		us = tidLastUs + 1
	}
	tidLastUs = us
	val := (uint64(us) << 10) | uint64(tidClockID)
	val &^= 1 << 63
	var out [tidLength]byte
	for i := tidLength - 1; i >= 0; i-- {
		out[i] = tidAlphabet[val&0x1f]
		val >>= 5
	}
	return string(out[:]), nil
}

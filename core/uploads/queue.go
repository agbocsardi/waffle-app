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

	"github.com/agbocsardi/waffle-app/core/atproto/spaces"
	"github.com/agbocsardi/waffle-app/core/blob"
	"github.com/agbocsardi/waffle-app/core/groupkeys"
	"github.com/agbocsardi/waffle-app/core/media"
	"github.com/agbocsardi/waffle-app/core/waffle"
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
	ID             string `json:"id"`
	ConversationID string `json:"conversationId"`
	AuthorDID      string `json:"authorDid"`
	State          string `json:"state"`
	CreatedAtMs    int64  `json:"createdAtMs"`
	LastError      string `json:"lastError,omitempty"`
	Steps          []Step `json:"steps"`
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
// disposable local state.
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
	raw, err := os.ReadFile(filepath.Join(dir, queueFileName))
	if err != nil {
		return q, nil
	}
	var file queueFile
	if err := json.Unmarshal(raw, &file); err != nil || file.Version != queueVersion {
		return q, nil
	}
	for _, stored := range file.Jobs {
		job := stored
		if !validJobID(job.ID) {
			continue
		}
		if _, duplicate := q.jobs[job.ID]; duplicate {
			continue
		}
		if job.Steps == nil {
			job.Steps = []Step{}
		}
		q.jobs[job.ID] = &job
		q.order = append(q.order, job.ID)
	}
	return q, nil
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
	if _, _, ok := waffle.ParseConversationSpace(convID); !ok {
		return Job{}, fmt.Errorf("uploads: invalid conversation space URI %q", convID)
	}
	if strings.TrimSpace(authorDID) == "" || !strings.HasPrefix(authorDID, "did:") || strings.TrimSpace(authorDID) != authorDID {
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

	q.mu.Lock()
	jobID, err := q.uniqueJobIDLocked()
	q.mu.Unlock()
	if err != nil {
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

	q.mu.Lock()
	defer q.mu.Unlock()
	if _, exists := q.jobs[jobID]; exists {
		return Job{}, fmt.Errorf("uploads: job ID collision %q", jobID)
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
		return Job{}, err
	}
	committed = true
	return cloneJob(*job), nil
}

// NextStep returns the first incomplete step and advances the job state to
// uploading (blob steps) or publishing (the final record step). It returns
// (Step{}, false, nil) when the job is already done.
func (q *Queue) NextStep(jobID string) (Step, bool, error) {
	if q == nil {
		return Step{}, false, errors.New("uploads: nil queue")
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	job, ok := q.jobs[jobID]
	if !ok {
		return Step{}, false, fmt.Errorf("uploads: unknown job %q", jobID)
	}
	switch job.State {
	case StateDone:
		return Step{}, false, nil
	case StateFailed:
		return Step{}, false, fmt.Errorf("uploads: job %q failed: %s", jobID, job.LastError)
	}
	for i := range job.Steps {
		step := &job.Steps[i]
		if step.Done {
			continue
		}
		if step.Failed {
			return Step{}, false, fmt.Errorf("uploads: step %d of job %q failed", i, jobID)
		}
		switch step.Kind {
		case StepKindBlob:
			if step.CID == "" || blob.ValidateCID(step.CID) != nil {
				return Step{}, false, fmt.Errorf("uploads: job %q step %d has invalid blob CID", jobID, i)
			}
			step.BodyPath = filepath.Join(q.dir, job.ID, step.CID)
			if job.State == StatePending {
				oldState := job.State
				job.State = StateUploading
				if err := q.persistLocked(); err != nil {
					job.State = oldState
					return Step{}, false, err
				}
			}
		case StepKindRecord:
			if step.Record == nil || step.Space == "" || step.RKey == "" {
				return Step{}, false, fmt.Errorf("uploads: job %q record step is incomplete", jobID)
			}
			if job.State != StatePublishing {
				oldState := job.State
				job.State = StatePublishing
				if err := q.persistLocked(); err != nil {
					job.State = oldState
					return Step{}, false, err
				}
			}
		default:
			return Step{}, false, fmt.Errorf("uploads: job %q step %d has unknown kind %q", jobID, i, step.Kind)
		}
		return cloneStep(*step), true, nil
	}
	return Step{}, false, nil
}

// CompleteStep consumes one PDS HTTP response for the current step. It never
// advances a step on a DPoP nonce challenge, transient failure, permanent
// rejection or receipt mismatch. Blob files are removed only after the
// completed step is durably persisted, so an interrupted completion is safe to
// retry; a job's whole directory is removed once its record step succeeds.
func (q *Queue) CompleteStep(jobID string, status int, respBody []byte) (done bool, err error) {
	if q == nil {
		return false, errors.New("uploads: nil queue")
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	job, ok := q.jobs[jobID]
	if !ok {
		return false, fmt.Errorf("uploads: unknown job %q", jobID)
	}
	switch job.State {
	case StateDone:
		return true, nil
	case StateFailed:
		return false, fmt.Errorf("uploads: job %q failed: %s", jobID, job.LastError)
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
			return false, err
		}
		_ = os.RemoveAll(filepath.Join(q.dir, job.ID))
		return true, nil
	}
	step := &job.Steps[idx]
	if isNonceRetryStatus(status, respBody) {
		return false, fmt.Errorf("%w: status %d", ErrNonceRetry, status)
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
			return false, err
		}
		return false, fmt.Errorf("%w: status %d", ErrRetryable, status)
	}
	if status < 200 || status > 299 {
		msg := fmt.Sprintf("HTTP %d", status)
		if name := xrpcErrorName(respBody); name != "" {
			msg += " (" + name + ")"
		}
		oldState, oldLast, oldFailed := job.State, job.LastError, step.Failed
		job.State = StateFailed
		job.LastError = msg
		step.Failed = true
		if err := q.persistLocked(); err != nil {
			job.State, job.LastError, step.Failed = oldState, oldLast, oldFailed
			return false, err
		}
		return false, fmt.Errorf("uploads: permanent upload failure: %s", msg)
	}

	switch step.Kind {
	case StepKindBlob:
		var payload struct {
			Blob spaces.BlobRef `json:"blob"`
		}
		if err := json.Unmarshal(respBody, &payload); err != nil {
			return false, fmt.Errorf("uploads: decode blob receipt: %w", err)
		}
		if payload.Blob != step.ExpectedRef {
			return false, fmt.Errorf("uploads: blob receipt does not match expected reference")
		}
		oldStep, oldLast := *step, job.LastError
		step.Done = true
		step.Failed = false
		job.LastError = ""
		if err := q.persistLocked(); err != nil {
			*step = oldStep
			job.LastError = oldLast
			return false, err
		}
		if blob.ValidateCID(step.CID) == nil {
			_ = os.Remove(filepath.Join(q.dir, job.ID, step.CID))
		}
		return false, nil
	case StepKindRecord:
		oldStep, oldState, oldLast := *step, job.State, job.LastError
		step.Done = true
		step.Failed = false
		job.LastError = ""
		job.State = StateDone
		if err := q.persistLocked(); err != nil {
			*step = oldStep
			job.State = oldState
			job.LastError = oldLast
			return false, err
		}
		_ = os.RemoveAll(filepath.Join(q.dir, job.ID))
		return true, nil
	default:
		return false, fmt.Errorf("uploads: unknown step kind %q", step.Kind)
	}
}

// Pending returns every job whose state is not done, in insertion order.
func (q *Queue) Pending() []Job {
	if q == nil {
		return []Job{}
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	out := make([]Job, 0, len(q.order))
	for _, id := range q.order {
		job, ok := q.jobs[id]
		if !ok || job.State == StateDone {
			continue
		}
		out = append(out, cloneJob(*job))
	}
	return out
}

// Get returns a copy of one job by ID.
func (q *Queue) Get(jobID string) (Job, bool) {
	if q == nil {
		return Job{}, false
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	job, ok := q.jobs[jobID]
	if !ok {
		return Job{}, false
	}
	return cloneJob(*job), true
}

// Cancel removes a job from the queue and deletes its staged blobs. The queue
// index is updated atomically before the directory is removed, so a crash can
// leave only unreferenced files, never a job whose blobs are gone.
func (q *Queue) Cancel(jobID string) error {
	if q == nil {
		return errors.New("uploads: nil queue")
	}
	q.mu.Lock()
	job, ok := q.jobs[jobID]
	if !ok {
		q.mu.Unlock()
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
		q.mu.Unlock()
		return err
	}
	q.mu.Unlock()
	_ = os.RemoveAll(filepath.Join(q.dir, job.ID))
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

func isNonceRetryStatus(status int, body []byte) bool {
	if status == http.StatusUnauthorized {
		return true
	}
	if status != http.StatusBadRequest {
		return false
	}
	var payload struct {
		Error string `json:"error"`
	}
	return json.Unmarshal(body, &payload) == nil && payload.Error == "use_dpop_nonce"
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

package mobile

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"sync"

	"tangled.org/agbocsardi.com/sippy/core/atproto/dpop"
	"tangled.org/agbocsardi.com/sippy/core/atproto/groups"
	"tangled.org/agbocsardi.com/sippy/core/atproto/httpsig"
	"tangled.org/agbocsardi.com/sippy/core/atproto/oauth"
	"tangled.org/agbocsardi.com/sippy/core/atproto/spaces"
	"tangled.org/agbocsardi.com/sippy/core/atproto/transport"
	"tangled.org/agbocsardi.com/sippy/core/groupkeys"
	"tangled.org/agbocsardi.com/sippy/core/media"
	"tangled.org/agbocsardi.com/sippy/core/store"
	"tangled.org/agbocsardi.com/sippy/core/uploads"
	"tangled.org/agbocsardi.com/sippy/core/waffle"
)

// uploadHTTPClientBuilder is overridden only by package tests that point the
// manager at an httptest TLS server; production builds always use the
// SSRF-guarded transport.
var uploadHTTPClientBuilder = func(opts transport.Options) (*http.Client, error) {
	return transport.NewClient(opts)
}

// HTTPRequest is one fully authenticated PDS request for the app's native
// background uploader (URLSessionUploadTask(fromFile:) on iOS, WorkManager on
// Android). Blob uploads carry BodyPath so the uploader streams the sealed file
// from disk; record creation carries BodyBytes as JSON.
type HTTPRequest struct {
	Method        string
	URL           string
	ContentType   string
	Authorization string
	DPoP          string
	BodyPath      string
	BodyBytes     []byte
	StepIndex     int
	TotalSteps    int
}

// UploadJob is the flat gomobile form of one persistent background upload.
type UploadJob struct {
	ID             string
	ConversationID string
	State          string
	CompletedSteps int
	TotalSteps     int
	CreatedAtMs    int64
	LastError      string
}

// UploadList is a gomobile-bindable list of upload jobs; it is never nil.
type UploadList struct {
	items []*UploadJob
}

// Len returns the number of jobs.
func (l *UploadList) Len() int {
	if l == nil {
		return 0
	}
	return len(l.items)
}

// Get returns the job at index i, or nil when i is out of range.
func (l *UploadList) Get(i int) *UploadJob {
	if l == nil || i < 0 || i >= len(l.items) {
		return nil
	}
	return l.items[i]
}

// UploadManager drives the resumable encrypted-media background upload queue.
// It delegates OAuth refresh and DPoP proving to a SessionCoordinator, fetches
// conversation recipient keys, prepares sealed blobs on disk, and mints fresh
// just-in-time DPoP proofs for each native upload request.
type UploadManager struct {
	mu          sync.Mutex
	coord       *SessionCoordinator
	ownsCoord   bool
	listener    Listener
	spaceSigner spaces.RequestSigner
	queue       *uploads.Queue
	cacheDir    string
	uploadsDir  string
	groupHost   string
	keyringMu   sync.RWMutex
	keyring     *Keyring
	closeOnce   sync.Once
}

// NewUploadManager validates the session and signer, opens the persistent
// upload queue under cacheDir/uploads, and wires an internal SessionCoordinator.
func NewUploadManager(session *Session, signer DPoPSigner, cacheDir string, listener Listener) (*UploadManager, error) {
	if session != nil {
		if _, err := uploadPDSOrigin(session.PDSURL); err != nil {
			return nil, fmt.Errorf("mobile: session PDS URL: %w", err)
		}
	}
	coord, err := newSessionCoordinatorWithBuilder(session, signer, listener, uploadHTTPClientBuilder)
	if err != nil {
		return nil, err
	}
	m, err := newUploadManagerWithCoordinator(coord, true, cacheDir, listener)
	if err != nil {
		coord.Close()
		return nil, err
	}
	return m, nil
}

// NewUploadManagerWithCoordinator opens the persistent upload queue under
// cacheDir/uploads and shares coord's single refresh authority and DPoP prover.
func NewUploadManagerWithCoordinator(coord *SessionCoordinator, cacheDir string, listener Listener) (*UploadManager, error) {
	if coord == nil {
		return nil, errors.New("mobile: NewUploadManagerWithCoordinator needs a SessionCoordinator")
	}
	return newUploadManagerWithCoordinator(coord, false, cacheDir, listener)
}

func newUploadManagerWithCoordinator(coord *SessionCoordinator, ownsCoord bool, cacheDir string, listener Listener) (*UploadManager, error) {
	sess := coord.Session()
	if sess == nil {
		return nil, errors.New("mobile: coordinator has no session")
	}
	if _, err := uploadPDSOrigin(sess.PDSURL); err != nil {
		return nil, fmt.Errorf("mobile: session PDS URL: %w", err)
	}
	if strings.TrimSpace(cacheDir) == "" {
		return nil, errors.New("mobile: NewUploadManager needs a cache directory")
	}
	uploadsDir := filepath.Join(cacheDir, "uploads")
	queue, err := uploads.Open(uploadsDir)
	if err != nil {
		return nil, err
	}
	key, err := dpop.GenerateKey()
	if err != nil {
		return nil, fmt.Errorf("mobile: generate upload request key: %w", err)
	}
	spaceSigner, err := httpsig.NewSigner(key)
	if err != nil {
		return nil, fmt.Errorf("mobile: build upload request signer: %w", err)
	}
	return &UploadManager{
		coord:       coord,
		ownsCoord:   ownsCoord,
		listener:    listener,
		spaceSigner: spaceSigner,
		queue:       queue,
		cacheDir:    cacheDir,
		uploadsDir:  uploadsDir,
	}, nil
}

// SetGroupHost configures the atgrp group host origin (https://...) so
// PrepareSend discovers authoritative group members for CEK wrapping.
func (m *UploadManager) SetGroupHost(hostURL string) error {
	if m == nil {
		return errors.New("mobile: upload manager is not initialized")
	}
	trimmed := strings.TrimSpace(hostURL)
	if trimmed != "" {
		origin, err := uploadPDSOrigin(trimmed)
		if err != nil {
			return fmt.Errorf("mobile: invalid group host: %w", err)
		}
		trimmed = origin
	}
	m.mu.Lock()
	m.groupHost = trimmed
	m.mu.Unlock()
	return nil
}

func (m *UploadManager) cachedMemberHints(conversationID, viewerDID string) []string {
	if m == nil || m.cacheDir == "" {
		return nil
	}
	s, err := store.Open(m.cacheDir)
	if err != nil {
		return nil
	}
	snap := s.Snapshot()
	if snap.ViewerDID != "" && snap.ViewerDID != viewerDID {
		return nil
	}
	for _, conv := range snap.Conversations {
		if conv.ID == conversationID {
			return append([]string(nil), conv.MemberDIDs...)
		}
	}
	return nil
}

func (m *UploadManager) verifyJobOwner(uploadID string) (uploads.Job, error) {
	sess := m.coord.Session()
	if sess == nil {
		return uploads.Job{}, errors.New("mobile: upload manager has no session")
	}
	job, ok := m.queue.Get(uploadID)
	if !ok {
		return uploads.Job{}, fmt.Errorf("mobile: unknown upload %q", uploadID)
	}
	if job.AuthorDID != sess.DID {
		return uploads.Job{}, fmt.Errorf("mobile: upload %q belongs to %q, not active session %s", uploadID, job.AuthorDID, sess.DID)
	}
	return job, nil
}

// Close releases idle HTTP connections. It is safe to call repeatedly.
func (m *UploadManager) Close() {
	if m == nil {
		return
	}
	m.closeOnce.Do(func() {
		if m.ownsCoord && m.coord != nil {
			m.coord.Close()
		}
	})
}

// UpdateSession adopts an externally rotated session if expectedRefreshToken
// matches the current refresh token (CAS-safe).
func (m *UploadManager) UpdateSession(expectedRefreshToken string, next *Session) (bool, error) {
	if m == nil || m.coord == nil {
		return false, errors.New("mobile: upload manager is not initialized")
	}
	return m.coord.UpdateSession(expectedRefreshToken, next)
}

// AttachKeyring attaches the user's unlocked PQ keyring so each prepared video
// CEK is wrapped for the viewer's own active key alongside conversation
// members. Passing nil detaches it.
func (m *UploadManager) AttachKeyring(kr *Keyring) {
	if m == nil {
		return
	}
	m.keyringMu.Lock()
	m.keyring = kr
	m.keyringMu.Unlock()
}

func (m *UploadManager) currentKeyring() *Keyring {
	m.keyringMu.RLock()
	defer m.keyringMu.RUnlock()
	return m.keyring
}

func (m *UploadManager) notifyData(scope string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	listener := m.listener
	m.mu.Unlock()
	if listener != nil {
		listener.DataChanged(scope)
	}
}

// PrepareSend validates and seals the staged video in stagingDir for
// conversationID, wraps its CEK for active member keys plus the attached
// keyring, and commits a resumable upload job. It returns the upload ID.
func (m *UploadManager) PrepareSend(conversationID, stagingDir string, aspectW, aspectH int64, metadataJSON []byte) (string, error) {
	if m == nil || m.queue == nil || m.coord == nil {
		return "", errors.New("mobile: upload manager is not initialized")
	}
	canonicalConv, ok := waffle.CanonicalConversationSpace(conversationID)
	if !ok {
		return "", fmt.Errorf("mobile: invalid conversation space URI %q", conversationID)
	}
	conversationID = canonicalConv
	var meta *media.Metadata
	if len(bytes.TrimSpace(metadataJSON)) > 0 {
		var decoded media.Metadata
		if err := json.Unmarshal(metadataJSON, &decoded); err != nil {
			return "", fmt.Errorf("mobile: decode metadata JSON: %w", err)
		}
		meta = &decoded
	}
	ctx, cancel := context.WithTimeout(context.Background(), syncTimeout)
	defer cancel()

	m.mu.Lock()
	groupHost := m.groupHost
	m.mu.Unlock()
	var (
		acct       spaces.Account
		recipients []groupkeys.Recipient
	)
	err := m.coord.retrySpaces(ctx, m.listener, func(current spaces.Account) error {
		acct = current
		var grpClient *groups.Client
		if groupHost != "" {
			grpClient = &groups.Client{
				HTTP:   m.coord.httpClient,
				Spaces: m.coord.pds,
				Host:   groupHost,
			}
		}
		engine := waffle.NewSyncEngine(m.coord.pds, grpClient, m.spaceSigner)
		var kerr error
		recipients, kerr = engine.ActiveMemberKeys(ctx, current, conversationID, m.cachedMemberHints(conversationID, current.DID))
		return kerr
	})
	if err != nil {
		return "", err
	}
	byDID := make(map[string]int, len(recipients)+1)
	merged := make([]groupkeys.Recipient, 0, len(recipients)+1)
	addRecipient := func(rec groupkeys.Recipient) {
		if idx, ok := byDID[rec.DID]; ok {
			merged[idx] = rec
			return
		}
		byDID[rec.DID] = len(merged)
		merged = append(merged, rec)
	}
	for _, rec := range recipients {
		addRecipient(rec)
	}
	if keyring := m.currentKeyring(); keyring != nil {
		if rec, ok := keyring.activeRecipient(acct.DID); ok {
			addRecipient(rec)
		}
	}
	if len(merged) == 0 {
		return "", errors.New("mobile: no recipient keys available to wrap the video key")
	}
	job, err := m.queue.PrepareEncrypted(conversationID, acct.DID, stagingDir, aspectW, aspectH, meta, merged)
	if err != nil {
		return "", err
	}
	m.notifyData("uploads")
	return job.ID, nil
}

// uploadPDSOrigin validates a session PDS URL as a bare HTTPS origin.
func uploadPDSOrigin(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("PDS URL is required")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("parse PDS URL: %w", err)
	}
	switch {
	case u.Scheme != "https":
		return "", errors.New("PDS URL must use https")
	case u.Host == "":
		return "", errors.New("PDS URL must include a host")
	case u.User != nil || u.RawQuery != "" || u.Fragment != "":
		return "", errors.New("PDS URL must be a bare origin")
	case u.Path != "" && u.Path != "/":
		return "", errors.New("PDS URL must not include a path")
	}
	return "https://" + u.Host, nil
}

// UploadRequest returns the next authenticated PDS request for uploadID,
// refreshing OAuth tokens when near expiry and minting a fresh DPoP proof just
// in time. Blob requests are file-backed via BodyPath; record requests carry
// JSON in BodyBytes.
func (m *UploadManager) UploadRequest(uploadID string) (*HTTPRequest, error) {
	if m == nil || m.queue == nil || m.coord == nil {
		return nil, errors.New("mobile: upload manager is not initialized")
	}
	ctx, cancel := context.WithTimeout(context.Background(), opTimeout)
	defer cancel()

	job, err := m.verifyJobOwner(uploadID)
	if err != nil {
		return nil, err
	}
	// A previous step rejected the access token: perform the single bounded
	// forced refresh claimed by the queue before minting the next request.
	claimed, err := m.queue.ClaimAuthRefresh(uploadID)
	if err != nil {
		return nil, err
	}
	if claimed {
		if _, _, rerr := m.coord.forceRefresh(ctx, m.listener); rerr != nil {
			_ = m.queue.ClearAuthRefresh(uploadID)
			return nil, rerr
		}
	}
	acct, sess, err := m.coord.ensureAccount(ctx, m.listener)
	if err != nil {
		return nil, err
	}
	rawPDS := sess.PDSURL
	accessToken := sess.AccessToken
	repoDID := acct.DID
	origin, err := uploadPDSOrigin(rawPDS)
	if err != nil {
		return nil, fmt.Errorf("mobile: session PDS URL: %w", err)
	}
	step, ok, err := m.queue.NextStep(uploadID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("mobile: upload %q has no remaining steps", uploadID)
	}
	totalSteps := len(job.Steps)

	var (
		endpoint    string
		contentType string
		bodyPath    string
		bodyBytes   []byte
	)
	switch step.Kind {
	case uploads.StepKindBlob:
		endpoint = origin + "/xrpc/com.atproto.repo.uploadBlob"
		contentType = step.MimeType
		if contentType == "" {
			contentType = "application/octet-stream"
		}
		bodyPath = step.BodyPath
		if bodyPath == "" && step.CID != "" {
			bodyPath = filepath.Join(m.uploadsDir, uploadID, step.CID)
		}
	case uploads.StepKindRecord:
		if step.Record == nil {
			return nil, fmt.Errorf("mobile: upload %q record step is missing its record", uploadID)
		}
		endpoint = origin + "/xrpc/com.atproto.space.createRecord"
		contentType = "application/json"
		payload := struct {
			Repo       string              `json:"repo"`
			Space      string              `json:"space"`
			Collection string              `json:"collection"`
			RKey       string              `json:"rkey,omitempty"`
			Record     *waffle.VideoRecord `json:"record"`
		}{
			Repo:       repoDID,
			Space:      step.Space,
			Collection: step.Collection,
			RKey:       step.RKey,
			Record:     step.Record,
		}
		bodyBytes, err = json.Marshal(payload)
		if err != nil {
			return nil, fmt.Errorf("mobile: encode createRecord payload: %w", err)
		}
	default:
		return nil, fmt.Errorf("mobile: upload %q has unknown step kind %q", uploadID, step.Kind)
	}
	proof, err := m.coord.prover.Proof(http.MethodPost, endpoint, m.coord.prover.Nonce(origin), accessToken)
	if err != nil {
		return nil, fmt.Errorf("mobile: build upload DPoP proof: %w", err)
	}
	return &HTTPRequest{
		Method:        http.MethodPost,
		URL:           endpoint,
		ContentType:   contentType,
		Authorization: "DPoP " + accessToken,
		DPoP:          proof,
		BodyPath:      bodyPath,
		BodyBytes:     bodyBytes,
		StepIndex:     step.Index,
		TotalSteps:    totalSteps,
	}, nil
}

// CompleteUpload reports the PDS response for the first incomplete step of
// uploadID. Prefer CompleteUploadStep with HTTPRequest.StepIndex so duplicate
// or out-of-order background completions can never advance a later step.
func (m *UploadManager) CompleteUpload(uploadID string, status int, body []byte, dpopNonce string) (bool, error) {
	if m == nil || m.queue == nil || m.coord == nil {
		return false, errors.New("mobile: upload manager is not initialized")
	}
	if _, err := m.verifyJobOwner(uploadID); err != nil {
		return false, err
	}
	hasNewNonce := strings.TrimSpace(dpopNonce) != ""
	m.coord.setPDSNonce(dpopNonce)
	done, err := m.queue.CompleteStepWithNonce(uploadID, -1, status, body, hasNewNonce)
	err = uploadCompletionError(err)
	if done || (err != nil && !IsUploadRetryable(err)) {
		m.notifyData("uploads")
	}
	return done, err
}

func uploadCompletionError(err error) error {
	if errors.Is(err, uploads.ErrAuthRejected) {
		return fmt.Errorf("%w: %w", oauth.ErrReauthRequired, err)
	}
	return err
}

// CompleteUploadStep reports the PDS response for the explicit stepIndex from
// HTTPRequest.StepIndex. Stale duplicate completions for already-completed
// steps are ignored idempotently; out-of-order completions are rejected.
func (m *UploadManager) CompleteUploadStep(uploadID string, stepIndex int, status int, body []byte, dpopNonce string) (bool, error) {
	if m == nil || m.queue == nil || m.coord == nil {
		return false, errors.New("mobile: upload manager is not initialized")
	}
	if _, err := m.verifyJobOwner(uploadID); err != nil {
		return false, err
	}
	hasNewNonce := strings.TrimSpace(dpopNonce) != ""
	m.coord.setPDSNonce(dpopNonce)
	done, err := m.queue.CompleteStepWithNonce(uploadID, stepIndex, status, body, hasNewNonce)
	err = uploadCompletionError(err)
	if done || (err != nil && !IsUploadRetryable(err)) {
		m.notifyData("uploads")
	}
	return done, err
}

// RetryUpload resets a permanently failed upload job back to a runnable state
// so the native uploader can resume from the first incomplete step.
func (m *UploadManager) RetryUpload(uploadID string) error {
	if m == nil || m.queue == nil || m.coord == nil {
		return errors.New("mobile: upload manager is not initialized")
	}
	if _, err := m.verifyJobOwner(uploadID); err != nil {
		return err
	}
	if err := m.queue.Retry(uploadID); err != nil {
		return err
	}
	m.notifyData("uploads")
	return nil
}

// PendingUploads returns every unfinished upload job belonging to the active
// session DID. The list is never nil.
func (m *UploadManager) PendingUploads() *UploadList {
	out := &UploadList{items: []*UploadJob{}}
	if m == nil || m.queue == nil || m.coord == nil {
		return out
	}
	sess := m.coord.Session()
	if sess == nil {
		return out
	}
	for _, job := range m.queue.Pending() {
		if job.AuthorDID != sess.DID {
			continue
		}
		completed := 0
		for _, step := range job.Steps {
			if step.Done {
				completed++
			}
		}
		out.items = append(out.items, &UploadJob{
			ID:             job.ID,
			ConversationID: job.ConversationID,
			State:          job.State,
			CompletedSteps: completed,
			TotalSteps:     len(job.Steps),
			CreatedAtMs:    job.CreatedAtMs,
			LastError:      job.LastError,
		})
	}
	return out
}

// CancelUpload removes a queued upload and deletes its staged ciphertext blobs.
func (m *UploadManager) CancelUpload(uploadID string) error {
	if m == nil || m.queue == nil || m.coord == nil {
		return errors.New("mobile: upload manager is not initialized")
	}
	if _, err := m.verifyJobOwner(uploadID); err != nil {
		return err
	}
	if err := m.queue.Cancel(uploadID); err != nil {
		return err
	}
	m.notifyData("uploads")
	return nil
}

// IsUploadRetryable reports whether err is a transient failure or a DPoP nonce
// challenge that should be retried rather than treated as a permanent
// rejection.
func IsUploadRetryable(err error) bool {
	return errors.Is(err, uploads.ErrRetryable) || errors.Is(err, uploads.ErrNonceRetry) ||
		errors.Is(err, uploads.ErrAuthRefreshRequired)
}

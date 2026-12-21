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
	"time"

	"github.com/agbocsardi/waffle-app/core/atproto/dpop"
	"github.com/agbocsardi/waffle-app/core/atproto/httpsig"
	"github.com/agbocsardi/waffle-app/core/atproto/identity"
	"github.com/agbocsardi/waffle-app/core/atproto/oauth"
	"github.com/agbocsardi/waffle-app/core/atproto/spaces"
	"github.com/agbocsardi/waffle-app/core/atproto/transport"
	"github.com/agbocsardi/waffle-app/core/groupkeys"
	"github.com/agbocsardi/waffle-app/core/media"
	"github.com/agbocsardi/waffle-app/core/uploads"
	"github.com/agbocsardi/waffle-app/core/waffle"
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
// It refreshes the session's OAuth token, fetches conversation recipient keys,
// prepares sealed blobs on disk, and mints fresh just-in-time DPoP proofs for
// each native upload request.
type UploadManager struct {
	mu          sync.Mutex
	listener    Listener
	httpClient  *http.Client
	oauth       *oauth.Client
	pds         *spaces.Client
	spaceSigner spaces.RequestSigner
	session     *Session
	account     spaces.Account
	prover      *dpop.Prover
	dpopSigner  dpop.Signer
	queue       *uploads.Queue
	uploadsDir  string
	keyringMu   sync.RWMutex
	keyring     *Keyring
	closeOnce   sync.Once
}

// NewUploadManager validates the session and signer, opens the persistent
// upload queue under cacheDir/uploads, and wires the SSRF-guarded transport,
// DID resolver, OAuth refresher, spaces client, request signer and DPoP prover.
func NewUploadManager(session *Session, signer DPoPSigner, cacheDir string, listener Listener) (*UploadManager, error) {
	if session == nil {
		return nil, errors.New("mobile: NewUploadManager needs a session")
	}
	switch {
	case strings.TrimSpace(session.DID) == "":
		return nil, errors.New("mobile: session is missing its DID")
	case strings.TrimSpace(session.PDSURL) == "":
		return nil, errors.New("mobile: session is missing its PDS URL")
	case strings.TrimSpace(session.Issuer) == "":
		return nil, errors.New("mobile: session is missing its issuer")
	case strings.TrimSpace(session.ClientID) == "":
		return nil, errors.New("mobile: session is missing its client id")
	case strings.TrimSpace(session.AccessToken) == "":
		return nil, errors.New("mobile: session is missing its access token")
	}
	if _, err := uploadPDSOrigin(session.PDSURL); err != nil {
		return nil, fmt.Errorf("mobile: session PDS URL: %w", err)
	}
	if strings.TrimSpace(cacheDir) == "" {
		return nil, errors.New("mobile: NewUploadManager needs a cache directory")
	}
	adapter, err := newSignerAdapter(signer)
	if err != nil {
		return nil, err
	}
	uploadsDir := filepath.Join(cacheDir, "uploads")
	queue, err := uploads.Open(uploadsDir)
	if err != nil {
		return nil, err
	}

	opts, plcURL := devNetworkConfig()
	httpClient, err := uploadHTTPClientBuilder(opts)
	if err != nil {
		return nil, fmt.Errorf("mobile: build upload transport: %w", err)
	}
	resolver, err := identity.NewResolver(httpClient, plcURL)
	if err != nil {
		return nil, fmt.Errorf("mobile: build upload resolver: %w", err)
	}
	oauthClient := &oauth.Client{
		HTTP:       httpClient,
		ResolveDID: resolver.PDSEndpoint,
		Config:     oauthConfigForSession(session),
		LookupTXT:  lookupTXT,
	}
	pds := &spaces.Client{HTTP: httpClient, Resolve: resolver.PDSEndpoint}
	key, err := dpop.GenerateKey()
	if err != nil {
		return nil, fmt.Errorf("mobile: generate upload request key: %w", err)
	}
	spaceSigner, err := httpsig.NewSigner(key)
	if err != nil {
		return nil, fmt.Errorf("mobile: build upload request signer: %w", err)
	}
	prover, err := dpop.NewProverWithSigner(adapter)
	if err != nil {
		return nil, fmt.Errorf("mobile: build upload DPoP prover: %w", err)
	}
	if session.DPoPNonce != "" {
		prover.SetNonce(session.Issuer, session.DPoPNonce)
	}
	copied := cloneSession(session)
	return &UploadManager{
		listener:    listener,
		httpClient:  httpClient,
		oauth:       oauthClient,
		pds:         pds,
		spaceSigner: spaceSigner,
		session:     copied,
		account: spaces.Account{
			DID:       copied.DID,
			PDS:       copied.PDSURL,
			AccessJWT: copied.AccessToken,
			DPoP:      prover,
		},
		prover:     prover,
		dpopSigner: adapter,
		queue:      queue,
		uploadsDir: uploadsDir,
	}, nil
}

// Close releases idle HTTP connections. It is safe to call repeatedly.
func (m *UploadManager) Close() {
	if m == nil {
		return
	}
	m.closeOnce.Do(func() {
		if m.httpClient != nil {
			if closer, ok := m.httpClient.Transport.(interface{ CloseIdleConnections() }); ok {
				closer.CloseIdleConnections()
			}
		}
	})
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

func (m *UploadManager) notifySession(s *Session) {
	if m == nil || s == nil {
		return
	}
	m.mu.Lock()
	listener := m.listener
	m.mu.Unlock()
	if listener != nil {
		listener.SessionChanged(cloneSession(s))
	}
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

func (m *UploadManager) refreshIfNeededLocked(ctx context.Context) (*Session, error) {
	if m.session == nil {
		return nil, errors.New("mobile: no session")
	}
	if m.session.AccessToken != "" && m.session.ExpiresAtUnix > time.Now().Add(refreshSkew).Unix() {
		return nil, nil
	}
	if strings.TrimSpace(m.session.RefreshToken) == "" || strings.TrimSpace(m.session.Issuer) == "" ||
		strings.TrimSpace(m.session.ClientID) == "" {
		return nil, fmt.Errorf("mobile: session cannot be refreshed: %w", oauth.ErrReauthRequired)
	}
	tokens, err := m.oauth.RefreshWithSigner(ctx, m.session.DID, m.session.Issuer, m.session.ClientID,
		m.session.RefreshToken, m.dpopSigner, m.session.DPoPNonce)
	if err != nil {
		return nil, err
	}
	next := sessionOf(tokens, m.session.ClientID)
	if next.Scope == "" {
		next.Scope = m.session.Scope
	}
	m.session = next
	m.account.AccessJWT = next.AccessToken
	if next.DPoPNonce != "" {
		m.prover.SetNonce(next.Issuer, next.DPoPNonce)
	}
	return cloneSession(next), nil
}

// PrepareSend validates and seals the staged video in stagingDir for
// conversationID, wraps its CEK for active member keys plus the attached
// keyring, and commits a resumable upload job. It returns the upload ID.
func (m *UploadManager) PrepareSend(conversationID, stagingDir string, aspectW, aspectH int64, metadataJSON []byte) (string, error) {
	if m == nil || m.queue == nil {
		return "", errors.New("mobile: upload manager is not initialized")
	}
	if _, _, ok := waffle.ParseConversationSpace(conversationID); !ok {
		return "", fmt.Errorf("mobile: invalid conversation space URI %q", conversationID)
	}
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

	var job uploads.Job
	m.mu.Lock()
	changed, err := m.refreshIfNeededLocked(ctx)
	if err == nil {
		engine := waffle.NewSyncEngine(m.pds, nil, m.spaceSigner)
		var recipients []groupkeys.Recipient
		recipients, err = engine.ActiveMemberKeys(ctx, m.account, conversationID, nil)
		if err == nil {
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
				if rec, ok := keyring.activeRecipient(m.account.DID); ok {
					addRecipient(rec)
				}
			}
			if len(merged) == 0 {
				err = errors.New("mobile: no recipient keys available to wrap the video key")
			} else {
				job, err = m.queue.PrepareEncrypted(conversationID, m.account.DID, stagingDir, aspectW, aspectH, meta, merged)
			}
		}
	}
	m.mu.Unlock()
	if changed != nil {
		m.notifySession(changed)
	}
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
	if m == nil || m.queue == nil {
		return nil, errors.New("mobile: upload manager is not initialized")
	}
	ctx, cancel := context.WithTimeout(context.Background(), opTimeout)
	defer cancel()

	m.mu.Lock()
	changed, err := m.refreshIfNeededLocked(ctx)
	if err != nil {
		m.mu.Unlock()
		if changed != nil {
			m.notifySession(changed)
		}
		return nil, err
	}
	origin, err := uploadPDSOrigin(m.session.PDSURL)
	if err != nil {
		m.mu.Unlock()
		if changed != nil {
			m.notifySession(changed)
		}
		return nil, fmt.Errorf("mobile: session PDS URL: %w", err)
	}
	step, ok, err := m.queue.NextStep(uploadID)
	if err != nil || !ok {
		m.mu.Unlock()
		if changed != nil {
			m.notifySession(changed)
		}
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("mobile: upload %q has no remaining steps", uploadID)
	}
	job, _ := m.queue.Get(uploadID)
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
			m.mu.Unlock()
			if changed != nil {
				m.notifySession(changed)
			}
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
			Repo:       m.account.DID,
			Space:      step.Space,
			Collection: step.Collection,
			RKey:       step.RKey,
			Record:     step.Record,
		}
		bodyBytes, err = json.Marshal(payload)
		if err != nil {
			m.mu.Unlock()
			if changed != nil {
				m.notifySession(changed)
			}
			return nil, fmt.Errorf("mobile: encode createRecord payload: %w", err)
		}
	default:
		m.mu.Unlock()
		if changed != nil {
			m.notifySession(changed)
		}
		return nil, fmt.Errorf("mobile: upload %q has unknown step kind %q", uploadID, step.Kind)
	}
	accessToken := m.session.AccessToken
	proof, err := m.prover.Proof(http.MethodPost, endpoint, m.prover.Nonce(origin), accessToken)
	if err != nil {
		m.mu.Unlock()
		if changed != nil {
			m.notifySession(changed)
		}
		return nil, fmt.Errorf("mobile: build upload DPoP proof: %w", err)
	}
	req := &HTTPRequest{
		Method:        http.MethodPost,
		URL:           endpoint,
		ContentType:   contentType,
		Authorization: "DPoP " + accessToken,
		DPoP:          proof,
		BodyPath:      bodyPath,
		BodyBytes:     bodyBytes,
		StepIndex:     step.Index,
		TotalSteps:    totalSteps,
	}
	m.mu.Unlock()
	if changed != nil {
		m.notifySession(changed)
	}
	return req, nil
}

// CompleteUpload reports the PDS response for the current uploadID step. A
// non-empty dpopNonce updates the prover's cached PDS-origin nonce before the
// step is evaluated, so an immediate retry uses the fresh nonce. When the
// record step succeeds, Listener.DataChanged("uploads") fires.
func (m *UploadManager) CompleteUpload(uploadID string, status int, body []byte, dpopNonce string) (bool, error) {
	if m == nil || m.queue == nil {
		return false, errors.New("mobile: upload manager is not initialized")
	}
	if nonce := strings.TrimSpace(dpopNonce); nonce != "" {
		m.mu.Lock()
		rawPDS := ""
		if m.session != nil {
			rawPDS = m.session.PDSURL
		}
		m.mu.Unlock()
		if origin, err := uploadPDSOrigin(rawPDS); err == nil {
			m.prover.SetNonce(origin, nonce)
		}
	}
	done, err := m.queue.CompleteStep(uploadID, status, body)
	if done {
		m.notifyData("uploads")
	}
	return done, err
}

// PendingUploads returns every unfinished upload job. The list is never nil.
func (m *UploadManager) PendingUploads() *UploadList {
	out := &UploadList{items: []*UploadJob{}}
	if m == nil || m.queue == nil {
		return out
	}
	for _, job := range m.queue.Pending() {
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
	if m == nil || m.queue == nil {
		return errors.New("mobile: upload manager is not initialized")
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
	return errors.Is(err, uploads.ErrRetryable) || errors.Is(err, uploads.ErrNonceRetry)
}

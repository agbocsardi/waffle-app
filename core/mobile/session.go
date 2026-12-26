package mobile

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"time"

	"tangled.org/agbocsardi.com/sippy/core/atproto/dpop"
	"tangled.org/agbocsardi.com/sippy/core/atproto/groups"
	"tangled.org/agbocsardi.com/sippy/core/atproto/httpsig"
	"tangled.org/agbocsardi.com/sippy/core/atproto/identity"
	"tangled.org/agbocsardi.com/sippy/core/atproto/oauth"
	"tangled.org/agbocsardi.com/sippy/core/atproto/social"
	"tangled.org/agbocsardi.com/sippy/core/atproto/spaces"
	"tangled.org/agbocsardi.com/sippy/core/atproto/transport"
	"tangled.org/agbocsardi.com/sippy/core/groupkeys"
	"tangled.org/agbocsardi.com/sippy/core/media"
	"tangled.org/agbocsardi.com/sippy/core/mobile/internal/account"
	"tangled.org/agbocsardi.com/sippy/core/mobile/internal/runtimecfg"
	signerpkg "tangled.org/agbocsardi.com/sippy/core/mobile/internal/signer"
	"tangled.org/agbocsardi.com/sippy/core/store"
	"tangled.org/agbocsardi.com/sippy/core/uploads"
	"tangled.org/agbocsardi.com/sippy/core/waffle"
)

// SessionCoordinator is the single in-process OAuth refresh authority and
// shared DPoP prover for one signed-in account. Share one SessionCoordinator
// across WaffleClient, UploadManager, and ProfileClient so single-use refresh
// tokens are never rotated concurrently by independent clients.
//
// Tokens are kept in memory only; the app's Listener persists rotated sessions
// to OS Keychain/Keystore via SessionChanged.
type SessionCoordinator struct {
	mu         sync.Mutex
	session    *Session
	generation int64
	listener   Listener
	httpClient *http.Client
	oauth      *oauth.Client
	pds        *spaces.Client
	prover     *dpop.Prover
	dpopSigner dpop.Signer
	now        func() time.Time
	closeOnce  sync.Once
}

// currentTime returns the coordinator's clock, defaulting to time.Now.
func (sc *SessionCoordinator) currentTime() time.Time {
	if sc != nil && sc.now != nil {
		return sc.now()
	}
	if runtimecfg.Now != nil {
		return runtimecfg.Now()
	}
	return time.Now()
}

// accountFor builds the spaces account for sess using the coordinator's shared
// DPoP prover.
func (sc *SessionCoordinator) accountFor(sess *Session) spaces.Account {
	return spaces.Account{
		DID:       sess.DID,
		PDS:       sess.PDSURL,
		AccessJWT: sess.AccessToken,
		DPoP:      sc.prover,
	}
}

// resolveHandle resolves a handle to its DID through the coordinator's OAuth
// client.
func (sc *SessionCoordinator) resolveHandle(ctx context.Context, handle string) (string, error) {
	if sc == nil || sc.oauth == nil {
		return "", errors.New("mobile: no oauth client")
	}
	did, _, err := sc.oauth.ResolveHandle(ctx, handle)
	return did, err
}

// dpopProof mints a DPoP proof for one upload request against endpoint using
// the prover's cached nonce for origin.
func (sc *SessionCoordinator) dpopProof(method, endpoint, origin, accessToken string) (string, error) {
	if sc == nil || sc.prover == nil {
		return "", errors.New("mobile: no DPoP prover")
	}
	return sc.prover.Proof(method, endpoint, sc.prover.Nonce(origin), accessToken)
}

// socialClient builds a public AppView client sharing the coordinator transport.
func (sc *SessionCoordinator) socialClient() *social.Client {
	return &social.Client{HTTP: sc.httpClient, BaseURL: social.PublicAppView}
}

// groupClient builds an atgrp client for host sharing the coordinator transport
// and space client.
func (sc *SessionCoordinator) groupClient(host string) *groups.Client {
	return &groups.Client{HTTP: sc.httpClient, Spaces: sc.pds, Host: host}
}

// groupClientFor builds an atgrp client for configuredHost only when
// configuredHost is set and ownerDID resolves to that host. It returns
// (nil, nil) when no group host is configured or ownerDID belongs to another
// host, so callers make zero org.atgrp calls against plain PDSes.
func (sc *SessionCoordinator) groupClientFor(ctx context.Context, configuredHost, ownerDID string) (*groups.Client, error) {
	if configuredHost == "" {
		return nil, nil
	}
	if sc.pds == nil || sc.pds.Resolve == nil {
		return nil, waffle.ErrGroupHostRequired
	}
	origin, err := sc.pds.Resolve(ctx, ownerDID)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", waffle.ErrGroupHostRequired, err)
	}
	if !waffle.SameHostOrigin(origin, configuredHost) {
		return nil, nil
	}
	return sc.groupClient(configuredHost), nil
}

// syncEngine builds a sync engine over the coordinator's space client and,
// when groupHost is set, the matching atgrp client.
func (sc *SessionCoordinator) syncEngine(groupHost string, signer spaces.RequestSigner) *waffle.SyncEngine {
	var grpClient *groups.Client
	if groupHost != "" {
		grpClient = sc.groupClient(groupHost)
	}
	engine := waffle.NewSyncEngine(sc.pds, grpClient, signer)
	engine.Now = sc.currentTime
	return engine
}

func validateSessionForCoordinator(session *Session) error {
	if session == nil {
		return errors.New("mobile: session is required")
	}
	switch {
	case !waffle.IsValidDID(strings.TrimSpace(session.DID)):
		return fmt.Errorf("mobile: session has invalid DID %q", session.DID)
	case strings.TrimSpace(session.PDSURL) == "":
		return errors.New("mobile: session is missing its PDS URL")
	case strings.TrimSpace(session.Issuer) == "":
		return errors.New("mobile: session is missing its issuer")
	case strings.TrimSpace(session.ClientID) == "":
		return errors.New("mobile: session is missing its client id")
	case strings.TrimSpace(session.AccessToken) == "":
		return errors.New("mobile: session is missing its access token")
	}
	return nil
}

// NewSessionCoordinator validates session and signer and returns a shared
// refresh authority backed by the SSRF-guarded transport.
func NewSessionCoordinator(session *Session, signer DPoPSigner, listener Listener) (*SessionCoordinator, error) {
	return newSessionCoordinatorWithBuilder(session, signer, listener, runtimecfg.SyncClientBuilder)
}

func newSessionCoordinatorWithBuilder(session *Session, signer DPoPSigner, listener Listener, builder func(transport.Options) (*http.Client, error)) (*SessionCoordinator, error) {
	if err := validateSessionForCoordinator(session); err != nil {
		return nil, err
	}
	adapter, err := newSignerAdapter(signer)
	if err != nil {
		return nil, err
	}
	opts, plcURL := devNetworkConfig()
	httpClient, err := builder(opts)
	if err != nil {
		return nil, fmt.Errorf("mobile: build session transport: %w", err)
	}
	resolver, err := identity.NewResolver(httpClient, plcURL)
	if err != nil {
		return nil, fmt.Errorf("mobile: build session resolver: %w", err)
	}
	var coord *SessionCoordinator
	oauthClient := oauth.NewClient(httpClient, resolver.PDSEndpoint, oauthConfigForSession(session), lookupTXT, func() time.Time {
		return coord.currentTime()
	})
	pds := &spaces.Client{HTTP: httpClient, Resolve: resolver.PDSEndpoint}
	prover, err := dpop.NewProverWithSigner(adapter)
	if err != nil {
		return nil, fmt.Errorf("mobile: build DPoP prover: %w", err)
	}
	if session.DPoPNonce != "" {
		prover.SetNonce(session.Issuer, session.DPoPNonce)
	}
	coord = &SessionCoordinator{
		session:    cloneSession(session),
		generation: 1,
		listener:   listener,
		httpClient: httpClient,
		oauth:      oauthClient,
		pds:        pds,
		prover:     prover,
		dpopSigner: adapter,
	}
	return coord, nil
}

// Session returns a copy of the current session.
func (sc *SessionCoordinator) Session() *Session {
	if sc == nil {
		return nil
	}
	sc.mu.Lock()
	defer sc.mu.Unlock()
	return cloneSession(sc.session)
}

// Generation returns the monotonically increasing session generation counter.
func (sc *SessionCoordinator) Generation() int64 {
	if sc == nil {
		return 0
	}
	sc.mu.Lock()
	defer sc.mu.Unlock()
	return sc.generation
}

// UpdateSession adopts an externally rotated session only if its DID matches
// and expectedRefreshToken (when non-empty) matches the coordinator's current
// refresh token. Returns (false, nil) when a stale update is ignored so a
// newer rotated token is never overwritten.
func (sc *SessionCoordinator) UpdateSession(expectedRefreshToken string, next *Session) (bool, error) {
	if sc == nil {
		return false, errors.New("mobile: nil session coordinator")
	}
	if err := validateSessionForCoordinator(next); err != nil {
		return false, err
	}
	sc.mu.Lock()
	if sc.session == nil {
		sc.mu.Unlock()
		return false, errors.New("mobile: no active session")
	}
	if next.DID != sc.session.DID {
		sc.mu.Unlock()
		return false, fmt.Errorf("mobile: session DID %q does not match coordinator DID %q", next.DID, sc.session.DID)
	}
	if expectedRefreshToken != "" && sc.session.RefreshToken != expectedRefreshToken {
		sc.mu.Unlock()
		return false, nil
	}
	copied := cloneSession(next)
	if copied.Scope == "" {
		copied.Scope = sc.session.Scope
	}
	sc.session = copied
	sc.generation++
	if copied.DPoPNonce != "" && sc.prover != nil {
		sc.prover.SetNonce(copied.Issuer, copied.DPoPNonce)
	}
	listener := sc.listener
	sc.mu.Unlock()
	if listener != nil {
		listener.SessionChanged(cloneSession(copied))
	}
	return true, nil
}

// RefreshIfNeeded refreshes the session if expired or within 60 seconds of
// expiry, serialized behind the coordinator lock. Returns the current session.
func (sc *SessionCoordinator) RefreshIfNeeded() (*Session, error) {
	if sc == nil {
		return nil, errors.New("mobile: nil session coordinator")
	}
	ctx, cancel := context.WithTimeout(context.Background(), opTimeout)
	defer cancel()
	_, sess, err := sc.ensureAccount(ctx, nil)
	if err != nil {
		return nil, err
	}
	return sess, nil
}

// refreshSessionLocked performs one OAuth refresh under sc.mu and installs the
// rotated session. Caller holds sc.mu and notifies listeners outside it.
func (sc *SessionCoordinator) refreshSessionLocked(ctx context.Context) (*Session, error) {
	if sc.session == nil {
		return nil, errors.New("mobile: no session")
	}
	if strings.TrimSpace(sc.session.RefreshToken) == "" || strings.TrimSpace(sc.session.Issuer) == "" ||
		strings.TrimSpace(sc.session.ClientID) == "" {
		return nil, fmt.Errorf("mobile: session cannot be refreshed: %w", oauth.ErrReauthRequired)
	}
	tokens, err := sc.oauth.RefreshWithSigner(ctx, sc.session.DID, sc.session.Issuer, sc.session.ClientID,
		sc.session.RefreshToken, sc.dpopSigner, sc.session.DPoPNonce)
	if err != nil {
		return nil, err
	}
	next := sessionOf(tokens, sc.session.ClientID)
	if next.Scope == "" {
		next.Scope = sc.session.Scope
	}
	sc.session = next
	sc.generation++
	if next.DPoPNonce != "" {
		sc.prover.SetNonce(next.Issuer, next.DPoPNonce)
	}
	return cloneSession(next), nil
}

func (sc *SessionCoordinator) notifyRotated(rotated *Session, extraListener Listener) {
	if rotated == nil {
		return
	}
	sc.mu.Lock()
	coordListener := sc.listener
	sc.mu.Unlock()
	if coordListener != nil {
		coordListener.SessionChanged(cloneSession(rotated))
	}
	if extraListener != nil && !sameListener(extraListener, coordListener) {
		extraListener.SessionChanged(cloneSession(rotated))
	}
}

// ensureAccount refreshes tokens if near expiry under sc.mu, notifies the
// coordinator listener and optional extraListener outside sc.mu when rotation
// occurred, and returns a spaces.Account + cloned Session.
func (sc *SessionCoordinator) ensureAccount(ctx context.Context, extraListener Listener) (spaces.Account, *Session, error) {
	if sc == nil {
		return spaces.Account{}, nil, errors.New("mobile: nil session coordinator")
	}
	sc.mu.Lock()
	if sc.session == nil {
		sc.mu.Unlock()
		return spaces.Account{}, nil, errors.New("mobile: no session")
	}
	var (
		rotated *Session
		err     error
	)
	if sc.session.AccessToken == "" || sc.session.ExpiresAtUnix <= sc.currentTime().Add(refreshSkew).Unix() {
		rotated, err = sc.refreshSessionLocked(ctx)
		if err != nil {
			sc.mu.Unlock()
			return spaces.Account{}, nil, err
		}
	}
	current := cloneSession(sc.session)
	acct := sc.accountFor(current)
	sc.mu.Unlock()
	sc.notifyRotated(rotated, extraListener)
	return acct, current, nil
}

// forceRefresh unconditionally rotates the session once under the coordinator
// lock (serializing with every other refresher). Used for the bounded retry
// after a server 401 invalid_token.
func (sc *SessionCoordinator) forceRefresh(ctx context.Context, extraListener Listener) (spaces.Account, *Session, error) {
	if sc == nil {
		return spaces.Account{}, nil, errors.New("mobile: nil session coordinator")
	}
	sc.mu.Lock()
	if sc.session == nil {
		sc.mu.Unlock()
		return spaces.Account{}, nil, errors.New("mobile: no session")
	}
	rotated, err := sc.refreshSessionLocked(ctx)
	if err != nil {
		sc.mu.Unlock()
		return spaces.Account{}, nil, err
	}
	current := cloneSession(sc.session)
	acct := sc.accountFor(current)
	sc.mu.Unlock()
	sc.notifyRotated(rotated, extraListener)
	return acct, current, nil
}

// retrySpaces runs one account-scoped operation and, if it surfaces a
// spaces.ErrUnauthorized (401 invalid_token/revoked access token), performs
// exactly one forced refresh and retries the operation once. A second 401 is
// mapped to oauth.ErrReauthRequired so callers get a definitive sign-in state
// instead of looping or silently stalling.
func (sc *SessionCoordinator) retrySpaces(ctx context.Context, extraListener Listener, fn func(spaces.Account) error) error {
	acct, _, err := sc.ensureAccount(ctx, extraListener)
	if err != nil {
		return err
	}
	err = fn(acct)
	if err == nil || !errors.Is(err, spaces.ErrUnauthorized) {
		return err
	}
	refreshed, _, rerr := sc.forceRefresh(ctx, extraListener)
	if rerr != nil {
		return rerr
	}
	err = fn(refreshed)
	if errors.Is(err, spaces.ErrUnauthorized) {
		return fmt.Errorf("%w: %w", oauth.ErrReauthRequired, err)
	}
	return err
}

// sameListener compares two Listener interface values without panicking when
// their dynamic concrete types are uncomparable (e.g. structs with func/slice fields).
func sameListener(a, b Listener) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	ta, tb := reflect.TypeOf(a), reflect.TypeOf(b)
	if ta != tb {
		return false
	}
	if ta.Comparable() {
		return a == b
	}
	va, vb := reflect.ValueOf(a), reflect.ValueOf(b)
	if va.Kind() == reflect.Pointer {
		return va.Pointer() == vb.Pointer()
	}
	return false
}

// setPDSNonce caches a DPoP-Nonce for the current PDS origin.
func (sc *SessionCoordinator) setPDSNonce(nonce string) {
	if sc == nil || strings.TrimSpace(nonce) == "" {
		return
	}
	sc.mu.Lock()
	rawPDS := ""
	if sc.session != nil {
		rawPDS = sc.session.PDSURL
	}
	sc.mu.Unlock()
	if origin, err := uploadPDSOrigin(rawPDS); err == nil {
		sc.prover.SetNonce(origin, strings.TrimSpace(nonce))
	}
}

// Close releases idle HTTP connections held by the coordinator. Safe to call repeatedly.
func (sc *SessionCoordinator) Close() {
	if sc == nil {
		return
	}
	sc.closeOnce.Do(func() {
		if sc.httpClient != nil {
			if closer, ok := sc.httpClient.Transport.(interface{ CloseIdleConnections() }); ok {
				closer.CloseIdleConnections()
			}
		}
	})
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
	coord, err := newSessionCoordinatorWithBuilder(session, signer, listener, runtimecfg.UploadClientBuilder)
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
		engine := m.coord.syncEngine(groupHost, m.spaceSigner)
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
	proof, err := m.coord.dpopProof(http.MethodPost, endpoint, origin, accessToken)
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

func derefAccountSession(s *account.Session) account.Session {
	if s == nil {
		return account.Session{}
	}
	return *s
}

// coordinatorAdapter exposes a SessionCoordinator to the profile package
// through its narrow coordinator interface.
type coordinatorAdapter struct{ sc *SessionCoordinator }

func (a coordinatorAdapter) EnsureAccount(ctx context.Context) (spaces.Account, account.Session, error) {
	acct, sess, err := a.sc.ensureAccount(ctx, nil)
	if err != nil {
		return spaces.Account{}, account.Session{}, err
	}
	return acct, derefAccountSession(sessionToAccount(sess)), nil
}

func (a coordinatorAdapter) RetrySpaces(ctx context.Context, fn func(spaces.Account) error) error {
	return a.sc.retrySpaces(ctx, nil, fn)
}

const (
	// plcDirectory is the DID directory the identity resolver reads.
	plcDirectory = "https://plc.directory"

	// loginTimeout bounds one sign-in step: discovery, PAR, and the exchange
	// that follows the callback. A hung PDS must not wedge the app's UI.
	loginTimeout = 60 * time.Second
	// refreshTimeout bounds one refresh, which re-discovers the issuer too.
	refreshTimeout = 30 * time.Second

	// coordinateBytes is the width of a P-256 public coordinate.
	coordinateBytes = 32
	// rawSignatureBytes is the width of an r||s ES256 signature.
	rawSignatureBytes = 2 * coordinateBytes
)

// DPoPSigner is a per-login P-256 key whose private scalar stays in the
// platform keystore: the Secure Enclave on iOS, the Android Keystore on
// Android. The core never sees the scalar, so it asks for the public
// coordinates once and for a signature of each proof.
//
// Coordinates are 32-byte big-endian x and y. Sign receives the 32-byte
// SHA-256 digest of the proof's signing input and returns the signature DER
// encoded (a SEQUENCE of two INTEGERs, as SecKeyCreateSignature with
// ecdsaSignatureDigestX962SHA256 and Android's "SHA256withECDSA" produce). The
// core converts DER to the raw r||s form DPoP requires and normalizes it to
// low-S, so a platform that returns the high-S form is fine.
type DPoPSigner interface {
	PublicKeyX() []byte
	PublicKeyY() []byte
	Sign(digest []byte) ([]byte, error)
}

// LoginStart is a prepared sign-in: the URL to open in the system browser, the
// state the callback must repeat, and the opaque state blob the app persists
// until the callback arrives.
type LoginStart struct {
	AuthorizeURL string
	State        string
	// StoredState is the JSON blob CompleteLogin needs. It holds the PKCE
	// verifier, the issuer and the expected DID, never key material.
	StoredState []byte
}

// Session is a DPoP-bound account session, the record the app stores.
//
// There is no Handle field: the core resolves accounts downward (DID to PDS),
// not upward, so the app reads the handle from the account profile it fetches.
type Session struct {
	DID           string
	PDSURL        string
	Issuer        string
	ClientID      string
	Scope         string
	AccessToken   string
	RefreshToken  string
	ExpiresAtUnix int64
	// DPoPNonce is the issuer's last DPoP nonce. Persist it with the session so
	// a fresh process does not have to absorb a nonce challenge.
	DPoPNonce string
}

// OAuthClient runs native OAuth sign-in against users' PDSes. It is a public
// OAuth client that publishes its metadata from static hosting; there is no
// Waffle backend and nothing holds a secret.
type OAuthClient struct {
	clientID    string
	redirectURI string
	oauth       *oauth.Client
}

// NewOAuthClient returns a native public OAuth client. clientID is the https
// URL of the client metadata document the app's (or Waffle's) static host
// serves, and redirectURI is the callback registered there: a custom scheme
// that reverses the clientID hostname, or an https URL on the same origin.
//
// Every request goes through the core's SSRF-guarded, https-only transport and
// every account is resolved through the identity resolver, exactly as the
// retired server wired them.
func NewOAuthClient(clientID, redirectURI string) (*OAuthClient, error) {
	return NewOAuthClientWithScope(clientID, redirectURI, "")
}

// NewOAuthClientWithScope returns a native public OAuth client with an explicit
// OAuth scope string (for example, oauth.ScopeForPermissionSet once _lexicon
// DNS records are published). An empty scope uses oauth.ScopeDefault.
func NewOAuthClientWithScope(clientID, redirectURI, scope string) (*OAuthClient, error) {
	config := oauth.ClientConfig{NativeClientID: clientID, NativeRedirectURI: redirectURI, Scope: scope}
	if _, err := config.MetadataDocument(); err != nil {
		return nil, err
	}

	// SetDevNetwork may point both of these at a local test network; unset, they
	// are production defaults.
	opts, plcURL := devNetworkConfig()
	httpClient, err := transport.NewClient(opts)
	if err != nil {
		return nil, fmt.Errorf("mobile: build oauth transport: %w", err)
	}
	resolver, err := identity.NewResolver(httpClient, plcURL)
	if err != nil {
		return nil, fmt.Errorf("mobile: build identity resolver: %w", err)
	}

	return &OAuthClient{
		clientID:    clientID,
		redirectURI: redirectURI,
		// Handle resolution goes to the device's nameservers when the app
		// reported them (SetDNSServers), never to a resolver of our own.
		oauth: oauth.NewClient(httpClient, resolver.PDSEndpoint, config, lookupTXT, nil),
	}, nil
}

// StartLogin prepares a sign-in for what the user typed: a handle, a DID, or a
// PDS host. It resolves the account, pushes the authorization request with
// PKCE and a DPoP proof signed by signer, and returns the URL to open in the
// system browser.
//
// The app persists LoginStart.StoredState and State until the callback arrives.
// The signer is not stored: the app passes the same key again to CompleteLogin.
func (c *OAuthClient) StartLogin(input string, signer DPoPSigner) (*LoginStart, error) {
	adapter, err := newSignerAdapter(signer)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(context.Background(), loginTimeout)
	defer cancel()

	start, err := c.oauth.StartWithSigner(ctx, input, adapter)
	if err != nil {
		return nil, err
	}
	stored, err := json.Marshal(storedLoginState{
		State:        start.State,
		ClientID:     start.ClientID,
		Issuer:       start.Issuer,
		ExpectedDID:  start.ExpectedDID,
		PDSURL:       start.PDSURL,
		RedirectURI:  start.RedirectURI,
		PKCEVerifier: start.PKCEVerifier,
		DPoPNonce:    start.DPoPNonce,
	})
	if err != nil {
		return nil, fmt.Errorf("mobile: encode stored login state: %w", err)
	}
	return &LoginStart{AuthorizeURL: start.AuthorizeURL, State: start.State, StoredState: stored}, nil
}

// CompleteLogin finishes a sign-in with the URL the authorization server sent
// to the callback. It compares the callback's state with the stored state in
// constant time, exchanges the code, and returns the session to store.
//
// The exchange also re-resolves the authorized account and requires its PDS to
// still name the issuer that started the login, so a token response alone can
// never move the session to another account.
func (c *OAuthClient) CompleteLogin(callbackURL string, storedState []byte, signer DPoPSigner) (*Session, error) {
	adapter, err := newSignerAdapter(signer)
	if err != nil {
		return nil, err
	}
	stored, err := decodeLoginState(storedState)
	if err != nil {
		return nil, err
	}
	if stored.ClientID != c.clientID {
		return nil, fmt.Errorf("mobile: stored login state was started for client %q, not %q: %w", stored.ClientID, c.clientID, oauth.ErrInvalidInput)
	}
	if stored.RedirectURI != c.redirectURI {
		return nil, fmt.Errorf("mobile: stored login state names redirect %q, not %q: %w", stored.RedirectURI, c.redirectURI, oauth.ErrInvalidInput)
	}
	callback, err := oauth.ParseCallback(callbackURL, c.redirectURI)
	if err != nil {
		return nil, err
	}
	if subtle.ConstantTimeCompare([]byte(callback.State), []byte(stored.State)) != 1 {
		return nil, fmt.Errorf("mobile: callback state does not match the stored state: %w", oauth.ErrMixUp)
	}

	ctx, cancel := context.WithTimeout(context.Background(), loginTimeout)
	defer cancel()

	tokens, err := c.oauth.Exchange(ctx, callback, oauth.StoredState{
		ClientID:     stored.ClientID,
		Issuer:       stored.Issuer,
		ExpectedDID:  stored.ExpectedDID,
		PDSURL:       stored.PDSURL,
		RedirectURI:  stored.RedirectURI,
		PKCEVerifier: stored.PKCEVerifier,
		DPoPNonce:    stored.DPoPNonce,
		DPoPSigner:   adapter,
	})
	if err != nil {
		return nil, err
	}
	return sessionOf(tokens, c.clientID), nil
}

// Refresh rotates the tokens of an existing session. Refresh tokens are
// single-use, so the app must call this behind one lock per session and store
// the result atomically; the old refresh token is dead afterwards.
//
// A refresh the server definitively rejects is ErrReauthRequired, which
// IsReauthRequired reports: sign out and show the sign-in screen. Any other
// error keeps the session; retry with backoff and never drop the tokens on a
// nonce or network complaint.
func (c *OAuthClient) Refresh(session *Session, signer DPoPSigner) (*Session, error) {
	if session == nil {
		return nil, fmt.Errorf("mobile: session is required: %w", oauth.ErrInvalidInput)
	}
	if session.ClientID != c.clientID {
		return nil, fmt.Errorf("mobile: session belongs to client %q, not %q: %w", session.ClientID, c.clientID, oauth.ErrInvalidInput)
	}
	if strings.TrimSpace(session.DID) == "" || strings.TrimSpace(session.Issuer) == "" || strings.TrimSpace(session.RefreshToken) == "" {
		return nil, fmt.Errorf("mobile: session needs a DID, an issuer and a refresh token: %w", oauth.ErrInvalidInput)
	}
	adapter, err := newSignerAdapter(signer)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(context.Background(), refreshTimeout)
	defer cancel()

	tokens, err := c.oauth.RefreshWithSigner(ctx, session.DID, session.Issuer, session.ClientID, session.RefreshToken, adapter, session.DPoPNonce)
	if err != nil {
		return nil, err
	}
	refreshed := sessionOf(tokens, c.clientID)
	// A server that omits scope has not withdrawn the grant, so keep what the
	// session was granted rather than forgetting its permission set.
	if refreshed.Scope == "" {
		refreshed.Scope = session.Scope
	}
	return refreshed, nil
}

// SignOut revokes the session's refresh token at its authorization server's
// revocation_endpoint so sign-out terminates the session on the PDS. Callers
// should always clear local session state afterwards even if revocation fails
// offline.
func (c *OAuthClient) SignOut(session *Session, signer DPoPSigner) error {
	if session == nil {
		return fmt.Errorf("mobile: session is required: %w", oauth.ErrInvalidInput)
	}
	if session.ClientID != c.clientID {
		return fmt.Errorf("mobile: session belongs to client %q, not %q: %w", session.ClientID, c.clientID, oauth.ErrInvalidInput)
	}
	if strings.TrimSpace(session.DID) == "" || strings.TrimSpace(session.Issuer) == "" || strings.TrimSpace(session.RefreshToken) == "" {
		return nil
	}
	adapter, err := newSignerAdapter(signer)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), refreshTimeout)
	defer cancel()
	return c.oauth.RevokeWithSigner(ctx, session.DID, session.Issuer, session.ClientID, session.RefreshToken, adapter, session.DPoPNonce)
}

// IsReauthRequired reports whether err means the stored session is dead and the
// user has to sign in again, as opposed to a transient failure the app should
// retry with backoff.
func IsReauthRequired(err error) bool {
	return errors.Is(err, oauth.ErrReauthRequired) || errors.Is(err, spaces.ErrUnauthorized)
}

// storedLoginState is the per-login state the app persists. It is JSON so the
// blob stays opaque to the apps, and it never holds key material.
type storedLoginState struct {
	State        string `json:"state"`
	ClientID     string `json:"client_id"`
	Issuer       string `json:"issuer"`
	ExpectedDID  string `json:"expected_did,omitempty"`
	PDSURL       string `json:"pds,omitempty"`
	RedirectURI  string `json:"redirect_uri"`
	PKCEVerifier string `json:"pkce_verifier"`
	DPoPNonce    string `json:"dpop_nonce,omitempty"`
}

// decodeLoginState decodes the stored blob and rejects state that could not
// complete an exchange.
func decodeLoginState(raw []byte) (storedLoginState, error) {
	var stored storedLoginState
	if len(raw) == 0 {
		return storedLoginState{}, fmt.Errorf("mobile: stored login state is empty: %w", oauth.ErrInvalidInput)
	}
	if err := json.Unmarshal(raw, &stored); err != nil {
		return storedLoginState{}, fmt.Errorf("mobile: decode stored login state: %v: %w", err, oauth.ErrInvalidInput)
	}
	switch {
	case strings.TrimSpace(stored.State) == "":
		return storedLoginState{}, fmt.Errorf("mobile: stored login state carries no state: %w", oauth.ErrInvalidInput)
	case strings.TrimSpace(stored.Issuer) == "":
		return storedLoginState{}, fmt.Errorf("mobile: stored login state carries no issuer: %w", oauth.ErrInvalidInput)
	case strings.TrimSpace(stored.RedirectURI) == "":
		return storedLoginState{}, fmt.Errorf("mobile: stored login state carries no redirect_uri: %w", oauth.ErrInvalidInput)
	case strings.TrimSpace(stored.PKCEVerifier) == "":
		return storedLoginState{}, fmt.Errorf("mobile: stored login state carries no PKCE verifier: %w", oauth.ErrInvalidInput)
	}
	return stored, nil
}

// sessionOf flattens a token set into the bindable session record.
func sessionOf(tokens oauth.TokenSet, clientID string) *Session {
	var expiresAt int64
	if !tokens.ExpiresAt.IsZero() {
		expiresAt = tokens.ExpiresAt.Unix()
	}
	return &Session{
		DID:           tokens.DID,
		PDSURL:        tokens.PDSURL,
		Issuer:        tokens.Issuer,
		ClientID:      clientID,
		Scope:         tokens.Scope,
		AccessToken:   tokens.AccessToken,
		RefreshToken:  tokens.RefreshToken,
		ExpiresAtUnix: expiresAt,
		DPoPNonce:     tokens.DPoPNonce,
	}
}

// newSignerAdapter validates the app's keystore signer and adapts it to the
// signing interface oauth and dpop use.
func newSignerAdapter(signer DPoPSigner) (*signerpkg.Adapter, error) {
	return signerpkg.New(signer)
}

// rawFromDER converts a DER ECDSA signature to DPoP's raw r||s form.
func rawFromDER(der []byte) ([]byte, error) { return signerpkg.RawFromDER(der) }

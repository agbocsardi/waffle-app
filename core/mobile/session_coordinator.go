package mobile

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"time"

	"tangled.org/agbocsardi.com/sippy/core/atproto/dpop"
	"tangled.org/agbocsardi.com/sippy/core/atproto/groups"
	"tangled.org/agbocsardi.com/sippy/core/atproto/identity"
	"tangled.org/agbocsardi.com/sippy/core/atproto/oauth"
	"tangled.org/agbocsardi.com/sippy/core/atproto/social"
	"tangled.org/agbocsardi.com/sippy/core/atproto/spaces"
	"tangled.org/agbocsardi.com/sippy/core/atproto/transport"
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
	return newSessionCoordinatorWithBuilder(session, signer, listener, syncHTTPClientBuilder)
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

package mobile

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"tangled.org/agbocsardi.com/sippy/core/atproto/dpop"
	"tangled.org/agbocsardi.com/sippy/core/atproto/identity"
	"tangled.org/agbocsardi.com/sippy/core/atproto/oauth"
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
	closeOnce  sync.Once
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
	oauthClient := &oauth.Client{
		HTTP:       httpClient,
		ResolveDID: resolver.PDSEndpoint,
		Config:     oauthConfigForSession(session),
		LookupTXT:  lookupTXT,
	}
	pds := &spaces.Client{HTTP: httpClient, Resolve: resolver.PDSEndpoint}
	prover, err := dpop.NewProverWithSigner(adapter)
	if err != nil {
		return nil, fmt.Errorf("mobile: build DPoP prover: %w", err)
	}
	if session.DPoPNonce != "" {
		prover.SetNonce(session.Issuer, session.DPoPNonce)
	}
	return &SessionCoordinator{
		session:    cloneSession(session),
		generation: 1,
		listener:   listener,
		httpClient: httpClient,
		oauth:      oauthClient,
		pds:        pds,
		prover:     prover,
		dpopSigner: adapter,
	}, nil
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
	var rotated *Session
	if sc.session.AccessToken == "" || sc.session.ExpiresAtUnix <= time.Now().Add(refreshSkew).Unix() {
		if strings.TrimSpace(sc.session.RefreshToken) == "" || strings.TrimSpace(sc.session.Issuer) == "" ||
			strings.TrimSpace(sc.session.ClientID) == "" {
			sc.mu.Unlock()
			return spaces.Account{}, nil, fmt.Errorf("mobile: session cannot be refreshed: %w", oauth.ErrReauthRequired)
		}
		tokens, err := sc.oauth.RefreshWithSigner(ctx, sc.session.DID, sc.session.Issuer, sc.session.ClientID,
			sc.session.RefreshToken, sc.dpopSigner, sc.session.DPoPNonce)
		if err != nil {
			sc.mu.Unlock()
			return spaces.Account{}, nil, err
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
		rotated = cloneSession(next)
	}
	current := cloneSession(sc.session)
	acct := spaces.Account{
		DID:       current.DID,
		PDS:       current.PDSURL,
		AccessJWT: current.AccessToken,
		DPoP:      sc.prover,
	}
	coordListener := sc.listener
	sc.mu.Unlock()

	if rotated != nil {
		if coordListener != nil {
			coordListener.SessionChanged(cloneSession(rotated))
		}
		if extraListener != nil && extraListener != coordListener {
			extraListener.SessionChanged(cloneSession(rotated))
		}
	}
	return acct, current, nil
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

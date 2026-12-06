package session

import (
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"waffle-app/internal/atproto/dpop"
	"waffle-app/internal/atproto/oauth"
	"waffle-app/internal/atproto/spaces"
	"waffle-app/internal/storage"
)

// Columns in atp_accounts that hold sealed tokens. They are part of the
// associated data, so a sealed token cannot be moved between them.
const (
	accessJWTColumn  = "access_jwt_enc"
	refreshJWTColumn = "refresh_jwt_enc"

	// OAuth sessions seal their tokens and DPoP key under their own column
	// names, so a sealed OAuth token can never be opened as a password token.
	oauthAccessColumn  = "access_jwt"
	oauthRefreshColumn = "refresh_jwt"
	dpopKeyColumn      = "dpop_key"

	// Sign-in kinds stored in atp_accounts.auth_kind.
	authKindOAuth    = "oauth"
	authKindPassword = "password"

	// refreshLeadTime is how long before the recorded expiry an OAuth access
	// token counts as stale.
	refreshLeadTime = refreshSkew

	// maxCachedProvers bounds the in-memory DPoP prover cache.
	maxCachedProvers = 1024
)

var (
	// ErrPDSNotAllowed means a sign-in was attempted against a PDS that is not
	// on the configured allowlist. The password is never sent to such a host.
	ErrPDSNotAllowed = errors.New("session: pds is not an allowed sign-in host")
	// ErrPDSMismatch means the PDS that answered a sign-in is not the one the
	// account's DID actually resolves to.
	ErrPDSMismatch = errors.New("session: pds does not match the resolved identity")
)

// OAuthRefresher rotates a DPoP-bound OAuth session. It is implemented by
// *oauth.Client.
type OAuthRefresher interface {
	Refresh(ctx context.Context, did, issuer, clientID, refreshToken string, dpopKey *ecdsa.PrivateKey, dpopNonce string) (oauth.TokenSet, error)
}

// PasswordAccounts stores and refreshes AT Protocol accounts, keeping the
// resulting tokens sealed in the database. Accounts signed in with a password
// and accounts signed in with OAuth share this store, distinguished by the
// row's auth kind.
type PasswordAccounts struct {
	db      *storage.DB
	sealer  *Sealer
	hc      *http.Client
	resolve func(ctx context.Context, did string) (string, error)

	// allowed holds the canonical origins a password may be sent to.
	allowed map[string]struct{}

	// oauth rotates DPoP-bound OAuth sessions; nil means OAuth refresh is off,
	// which is the case when only the developer password login is wired.
	oauth         OAuthRefresher
	oauthClientID string

	// provers caches the DPoP prover of each OAuth account so its nonces and
	// keys are not rebuilt on every request. It is bounded by maxCachedProvers.
	proversMu sync.Mutex
	provers   map[string]cachedProver

	locks keyedMutex
	now   func() time.Time
}

// cachedProver is one account's cached DPoP prover. keyHash identifies the key
// it was built from, so a replaced key never reuses an old prover.
type cachedProver struct {
	prover   *dpop.Prover
	keyHash  [sha256.Size]byte
	lastUsed time.Time
}

// oauthSecrets is one unsealed OAuth session.
type oauthSecrets struct {
	pds        string
	access     string
	refresh    string
	dpopKey    *ecdsa.PrivateKey
	dpopKeyDER []byte
}

// NewPasswordAccounts builds the account source. allowedPDSOrigins is the
// password sign-in allowlist: an origin that is not in it (or an empty list)
// rejects every sign-in before the password leaves the process. Entries are
// canonicalised; unparsable entries are dropped with a warning.
func NewPasswordAccounts(db *storage.DB, sealer *Sealer, hc *http.Client, resolve func(context.Context, string) (string, error), allowedPDSOrigins []string) *PasswordAccounts {
	allowed := make(map[string]struct{}, len(allowedPDSOrigins))
	for _, raw := range allowedPDSOrigins {
		origin, err := canonicalHTTPSOrigin(raw)
		if err != nil {
			slog.Warn("atproto: ignoring invalid allowed PDS origin", "error", err)
			continue
		}
		allowed[origin] = struct{}{}
	}
	return &PasswordAccounts{
		db:      db,
		sealer:  sealer,
		hc:      hc,
		resolve: resolve,
		allowed: allowed,
		now:     time.Now,
	}
}

// SetOAuth attaches the OAuth refresher and the client identifier it must send.
// Without it, OAuth accounts can be read and stored but not refreshed. Call it
// before the server starts serving.
func (a *PasswordAccounts) SetOAuth(refresher OAuthRefresher, clientID string) {
	a.oauth = refresher
	a.oauthClientID = clientID
}

// Login signs in with a handle or DID and a password and stores the resulting
// tokens. The PDS is checked against the allowlist before the password is sent,
// and the DID's own PDS must confirm the origin afterwards.
func (a *PasswordAccounts) Login(ctx context.Context, pdsURL, identifier, password string) (string, string, error) {
	if a == nil || a.db == nil {
		return "", "", errors.New("session: account storage is not configured")
	}
	if a.resolve == nil {
		return "", "", errors.New("session: no DID resolver is configured for sign-in")
	}

	origin, err := canonicalHTTPSOrigin(pdsURL)
	if err != nil {
		return "", "", err
	}
	if _, ok := a.allowed[origin]; !ok {
		return "", "", fmt.Errorf("session: sign-in against %s: %w", origin, ErrPDSNotAllowed)
	}

	tokens, err := CreateSession(ctx, a.hc, origin, identifier, password)
	if err != nil {
		return "", "", err
	}
	if err := a.verifyPDS(ctx, tokens.DID, origin); err != nil {
		return "", "", err
	}

	handle := a.handleFor(tokens)
	unlock := a.locks.lock(tokens.DID)
	defer unlock()
	if err := a.store(tokens, handle); err != nil {
		return "", "", err
	}
	return tokens.DID, handle, nil
}

// Account returns the account's credentials, refreshing them when the access
// token is close to expiry.
func (a *PasswordAccounts) Account(ctx context.Context, did string) (spaces.Account, error) {
	row, err := a.row(did)
	if err != nil {
		return spaces.Account{}, err
	}

	if row.AuthKind == authKindOAuth {
		secrets, err := a.openOAuth(row)
		if err != nil {
			return spaces.Account{}, err
		}
		if !row.AccessExpiresAt.IsZero() && a.now().Add(refreshLeadTime).After(row.AccessExpiresAt) {
			return a.ForceRefresh(ctx, did, secrets.access)
		}
		prover, err := a.proverFor(did, secrets)
		if err != nil {
			return spaces.Account{}, err
		}
		return spaces.Account{DID: did, PDS: secrets.pds, AccessJWT: secrets.access, DPoP: prover}, nil
	}

	pds, access, _, err := a.openTokens(row)
	if err != nil {
		return spaces.Account{}, err
	}

	if expires, ok := jwtExpiry(access); ok && a.now().Add(refreshSkew).After(expires) {
		return a.ForceRefresh(ctx, did, access)
	}
	return spaces.Account{DID: did, PDS: pds, AccessJWT: access}, nil
}

// ForceRefresh rotates the account's tokens after rejectedAccessJWT was
// rejected. Refreshes for one DID are serialised, and a caller whose rejected
// token has already been replaced gets the fresh account without rotating
// again. A definitive rejection clears the stored tokens and every browser
// session for the account, but never the account row itself.
func (a *PasswordAccounts) ForceRefresh(ctx context.Context, did, rejectedAccessJWT string) (spaces.Account, error) {
	unlock := a.locks.lock(did)
	defer unlock()

	row, err := a.row(did)
	if err != nil {
		return spaces.Account{}, err
	}
	if row.AuthKind == authKindOAuth {
		return a.refreshOAuth(ctx, row, rejectedAccessJWT)
	}
	return a.refreshPassword(ctx, row, rejectedAccessJWT)
}

// refreshOAuth rotates a DPoP-bound session. Callers hold the per-DID lock.
func (a *PasswordAccounts) refreshOAuth(ctx context.Context, row *storage.ATPAccountRow, rejectedAccessJWT string) (spaces.Account, error) {
	secrets, err := a.openOAuth(row)
	if err != nil {
		return spaces.Account{}, err
	}
	// Someone else already rotated past the token this caller saw.
	if rejectedAccessJWT != "" && secrets.access != rejectedAccessJWT {
		prover, err := a.proverFor(row.DID, secrets)
		if err != nil {
			return spaces.Account{}, err
		}
		return spaces.Account{DID: row.DID, PDS: secrets.pds, AccessJWT: secrets.access, DPoP: prover}, nil
	}

	if a.oauth == nil {
		return spaces.Account{}, errors.New("session: no oauth refresher is configured")
	}
	if row.OAuthIssuer == "" {
		return spaces.Account{}, fmt.Errorf("session: stored oauth issuer for %s is gone: %w", row.DID, ErrReauthRequired)
	}

	tokens, err := a.oauth.Refresh(ctx, row.DID, row.OAuthIssuer, a.oauthClientID, secrets.refresh, secrets.dpopKey, a.nonceFor(row.DID, row.OAuthIssuer))
	if err != nil {
		if errors.Is(err, oauth.ErrReauthRequired) {
			a.invalidate(row.DID)
			return spaces.Account{}, fmt.Errorf("session: refresh %s: %w", row.DID, ErrReauthRequired)
		}
		return spaces.Account{}, err
	}
	if tokens.DID != row.DID {
		// An authorization server handing back another account's session is
		// never stored.
		return spaces.Account{}, fmt.Errorf("session: refresh returned account %q for %q", tokens.DID, row.DID)
	}

	pds, prover, err := a.storeOAuth(row.DID, row.Handle, tokens)
	if err != nil {
		return spaces.Account{}, err
	}
	return spaces.Account{DID: row.DID, PDS: pds, AccessJWT: tokens.AccessToken, DPoP: prover}, nil
}

// refreshPassword rotates a password session's bearer tokens. Callers hold the
// per-DID lock.
func (a *PasswordAccounts) refreshPassword(ctx context.Context, row *storage.ATPAccountRow, rejectedAccessJWT string) (spaces.Account, error) {
	did := row.DID
	pds, access, refresh, err := a.openTokens(row)
	if err != nil {
		return spaces.Account{}, err
	}
	// Someone else already rotated past the token this caller saw.
	if rejectedAccessJWT != "" && access != rejectedAccessJWT {
		return spaces.Account{DID: did, PDS: pds, AccessJWT: access}, nil
	}

	tokens, err := RefreshSession(ctx, a.hc, pds, refresh)
	if err != nil {
		if errors.Is(err, ErrReauthRequired) {
			a.invalidate(did)
		}
		return spaces.Account{}, err
	}
	if tokens.DID != did {
		// A PDS handing back another account's session is never stored.
		return spaces.Account{}, fmt.Errorf("session: refresh returned account %q for %q", tokens.DID, did)
	}

	handle := row.Handle
	if tokens.Handle != "" {
		handle = tokens.Handle
	}
	if handle == "" {
		handle = did
	}
	if err := a.store(tokens, handle); err != nil {
		return spaces.Account{}, err
	}
	return spaces.Account{DID: did, PDS: tokens.PDS, AccessJWT: tokens.AccessJWT}, nil
}

// StoreOAuthGrant stores a completed OAuth session for did, replacing whatever
// sign-in the account had before. It takes the same per-DID lock as Login and
// ForceRefresh, so a password login and an OAuth login cannot interleave.
func (a *PasswordAccounts) StoreOAuthGrant(did, handle string, tokens oauth.TokenSet) error {
	if a == nil || a.db == nil {
		return errors.New("session: account storage is not configured")
	}
	if did == "" {
		return errors.New("session: oauth grant is missing a DID")
	}
	if tokens.DID != "" && tokens.DID != did {
		return fmt.Errorf("session: oauth grant for %q is not %q", tokens.DID, did)
	}

	unlock := a.locks.lock(did)
	defer unlock()
	_, _, err := a.storeOAuth(did, handle, tokens)
	return err
}

// storeOAuth seals an OAuth grant, writes the account row and refreshes the
// cached prover. Callers hold the per-DID lock.
func (a *PasswordAccounts) storeOAuth(did, handle string, tokens oauth.TokenSet) (string, *dpop.Prover, error) {
	if a.sealer == nil {
		return "", nil, errors.New("session: token sealer is not configured")
	}
	if tokens.DPoPKey == nil {
		return "", nil, errors.New("session: oauth grant has no DPoP key")
	}
	pds, err := canonicalHTTPSOrigin(tokens.PDSURL)
	if err != nil {
		return "", nil, err
	}
	keyDER, err := dpop.MarshalKey(tokens.DPoPKey)
	if err != nil {
		return "", nil, err
	}

	access, err := a.sealer.Seal([]byte(tokens.AccessToken), OAuthAccountAAD(did, pds, tokens.Issuer, oauthAccessColumn))
	if err != nil {
		return "", nil, err
	}
	refresh, err := a.sealer.Seal([]byte(tokens.RefreshToken), OAuthAccountAAD(did, pds, tokens.Issuer, oauthRefreshColumn))
	if err != nil {
		return "", nil, err
	}
	dpopEnc, err := a.sealer.Seal(keyDER, OAuthAccountAAD(did, pds, tokens.Issuer, dpopKeyColumn))
	if err != nil {
		return "", nil, err
	}

	if handle == "" {
		handle = did
	}
	if err := a.db.UpsertATPAccount(storage.ATPAccountRow{
		DID:             did,
		Handle:          handle,
		PDSURL:          pds,
		AccessJWTEnc:    access,
		RefreshJWTEnc:   refresh,
		AuthKind:        authKindOAuth,
		OAuthIssuer:     tokens.Issuer,
		DPoPKeyEnc:      dpopEnc,
		AccessExpiresAt: tokens.ExpiresAt,
	}); err != nil {
		return "", nil, err
	}

	prover, err := dpop.NewProver(tokens.DPoPKey)
	if err != nil {
		return "", nil, fmt.Errorf("session: create dpop prover for %s: %w", did, err)
	}
	prover.SetNonce(tokens.Issuer, tokens.DPoPNonce)

	a.proversMu.Lock()
	if a.provers == nil {
		a.provers = make(map[string]cachedProver)
	}
	a.cacheProver(did, prover, sha256.Sum256(keyDER))
	a.proversMu.Unlock()

	return pds, prover, nil
}

// verifyPDS checks that did actually resolves to origin before anything is
// stored, so a login cannot be pointed at a PDS that does not host the account.
func (a *PasswordAccounts) verifyPDS(ctx context.Context, did, origin string) error {
	if did == "" {
		return errors.New("session: pds returned an empty DID")
	}
	resolvedRaw, err := a.resolve(ctx, did)
	if err != nil {
		return fmt.Errorf("session: resolve %s: %w", did, err)
	}
	resolved, err := canonicalHTTPSOrigin(resolvedRaw)
	if err != nil {
		return fmt.Errorf("session: resolved pds for %s: %w", did, err)
	}
	if resolved != origin {
		return fmt.Errorf("session: %s resolves to %s, not %s: %w", did, resolved, origin, ErrPDSMismatch)
	}
	return nil
}

// store seals tokens and writes the account row.
func (a *PasswordAccounts) store(tokens Tokens, handle string) error {
	if a.sealer == nil {
		return errors.New("session: token sealer is not configured")
	}
	access, err := a.sealer.Seal([]byte(tokens.AccessJWT), AccountAAD(tokens.DID, tokens.PDS, accessJWTColumn))
	if err != nil {
		return err
	}
	refresh, err := a.sealer.Seal([]byte(tokens.RefreshJWT), AccountAAD(tokens.DID, tokens.PDS, refreshJWTColumn))
	if err != nil {
		return err
	}
	return a.db.UpsertATPAccount(storage.ATPAccountRow{
		DID:           tokens.DID,
		Handle:        handle,
		PDSURL:        tokens.PDS,
		AccessJWTEnc:  access,
		RefreshJWTEnc: refresh,
	})
}

// handleFor picks the handle to display, falling back to the DID.
func (a *PasswordAccounts) handleFor(tokens Tokens) string {
	if tokens.Handle != "" {
		return tokens.Handle
	}
	return tokens.DID
}

// row loads one account row, mapping a missing row onto ErrReauthRequired: there
// are no stored credentials to act with.
func (a *PasswordAccounts) row(did string) (*storage.ATPAccountRow, error) {
	if a == nil || a.db == nil {
		return nil, errors.New("session: account storage is not configured")
	}
	row, err := a.db.GetATPAccount(did)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("session: no stored account for %s: %w", did, ErrReauthRequired)
	}
	if err != nil {
		return nil, err
	}
	return row, nil
}

// openTokens unseals a row's password tokens into the PDS origin, access token
// and refresh token. Empty or unreadable tokens mean the session is gone.
func (a *PasswordAccounts) openTokens(row *storage.ATPAccountRow) (string, string, string, error) {
	if a.sealer == nil {
		return "", "", "", errors.New("session: token sealer is not configured")
	}
	pds, err := canonicalHTTPSOrigin(row.PDSURL)
	if err != nil {
		return "", "", "", err
	}
	if len(row.AccessJWTEnc) == 0 || len(row.RefreshJWTEnc) == 0 {
		return "", "", "", fmt.Errorf("session: stored tokens for %s are gone: %w", row.DID, ErrReauthRequired)
	}
	access, err := a.sealer.Open(row.AccessJWTEnc, AccountAAD(row.DID, pds, accessJWTColumn))
	if err != nil {
		return "", "", "", err
	}
	refresh, err := a.sealer.Open(row.RefreshJWTEnc, AccountAAD(row.DID, pds, refreshJWTColumn))
	if err != nil {
		return "", "", "", err
	}
	return pds, string(access), string(refresh), nil
}

// openOAuth unseals an OAuth row into its PDS origin, tokens and DPoP key. A
// missing or unreadable secret means the session is gone.
func (a *PasswordAccounts) openOAuth(row *storage.ATPAccountRow) (oauthSecrets, error) {
	if a.sealer == nil {
		return oauthSecrets{}, errors.New("session: token sealer is not configured")
	}
	pds, err := canonicalHTTPSOrigin(row.PDSURL)
	if err != nil {
		return oauthSecrets{}, err
	}
	if len(row.AccessJWTEnc) == 0 || len(row.RefreshJWTEnc) == 0 || len(row.DPoPKeyEnc) == 0 {
		return oauthSecrets{}, fmt.Errorf("session: stored oauth session for %s is gone: %w", row.DID, ErrReauthRequired)
	}
	access, err := a.sealer.Open(row.AccessJWTEnc, OAuthAccountAAD(row.DID, pds, row.OAuthIssuer, oauthAccessColumn))
	if err != nil {
		return oauthSecrets{}, err
	}
	refresh, err := a.sealer.Open(row.RefreshJWTEnc, OAuthAccountAAD(row.DID, pds, row.OAuthIssuer, oauthRefreshColumn))
	if err != nil {
		return oauthSecrets{}, err
	}
	keyDER, err := a.sealer.Open(row.DPoPKeyEnc, OAuthAccountAAD(row.DID, pds, row.OAuthIssuer, dpopKeyColumn))
	if err != nil {
		return oauthSecrets{}, err
	}
	key, err := dpop.ParseKey(keyDER)
	if err != nil {
		return oauthSecrets{}, err
	}
	return oauthSecrets{
		pds:        pds,
		access:     string(access),
		refresh:    string(refresh),
		dpopKey:    key,
		dpopKeyDER: keyDER,
	}, nil
}

// proverFor returns the account's DPoP prover, reusing the cached one when it
// still belongs to the stored key so its nonces survive between requests.
func (a *PasswordAccounts) proverFor(did string, secrets oauthSecrets) (*dpop.Prover, error) {
	hash := sha256.Sum256(secrets.dpopKeyDER)

	a.proversMu.Lock()
	defer a.proversMu.Unlock()
	if a.provers == nil {
		a.provers = make(map[string]cachedProver)
	}
	if entry, ok := a.provers[did]; ok && entry.keyHash == hash && entry.prover != nil {
		entry.lastUsed = a.now()
		a.provers[did] = entry
		return entry.prover, nil
	}

	prover, err := dpop.NewProver(secrets.dpopKey)
	if err != nil {
		return nil, fmt.Errorf("session: create dpop prover for %s: %w", did, err)
	}
	a.cacheProver(did, prover, hash)
	return prover, nil
}

// cacheProver records prover for did, evicting the least recently used entry
// when the cache is full. Callers hold a.proversMu.
func (a *PasswordAccounts) cacheProver(did string, prover *dpop.Prover, hash [sha256.Size]byte) {
	if _, ok := a.provers[did]; !ok && len(a.provers) >= maxCachedProvers {
		var oldestKey string
		var oldest time.Time
		for key, entry := range a.provers {
			if oldestKey == "" || entry.lastUsed.Before(oldest) {
				oldestKey, oldest = key, entry.lastUsed
			}
		}
		delete(a.provers, oldestKey)
	}
	a.provers[did] = cachedProver{prover: prover, keyHash: hash, lastUsed: a.now()}
}

// nonceFor returns the last DPoP nonce the account's cached prover saw for
// issuer. An uncached prover has seen none, so the refresh gets a fresh chance.
func (a *PasswordAccounts) nonceFor(did, issuer string) string {
	a.proversMu.Lock()
	defer a.proversMu.Unlock()
	if entry, ok := a.provers[did]; ok && entry.prover != nil {
		return entry.prover.Nonce(issuer)
	}
	return ""
}

// invalidate drops the account's tokens and its browser sessions. The account
// row itself is kept so conversations it owns stay reachable.
func (a *PasswordAccounts) invalidate(did string) {
	if err := a.db.ClearATPAccountTokens(did); err != nil {
		slog.Error("atproto: clear stored tokens", "error", err)
	}
	if err := a.db.DeleteATPSessionsForDID(did); err != nil {
		slog.Error("atproto: delete sessions for did", "error", err)
	}

	a.proversMu.Lock()
	delete(a.provers, did)
	a.proversMu.Unlock()
}

// keyedMutex serialises work per key with reference-counted locks, so the map
// does not grow without bound.
type keyedMutex struct {
	mu    sync.Mutex
	locks map[string]*keyedLock
}

type keyedLock struct {
	mu   sync.Mutex
	refs int
}

// lock acquires the mutex for key and returns its unlock func.
func (k *keyedMutex) lock(key string) func() {
	k.mu.Lock()
	if k.locks == nil {
		k.locks = make(map[string]*keyedLock)
	}
	entry, ok := k.locks[key]
	if !ok {
		entry = &keyedLock{}
		k.locks[key] = entry
	}
	entry.refs++
	k.mu.Unlock()

	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		k.mu.Lock()
		entry.refs--
		if entry.refs == 0 {
			delete(k.locks, key)
		}
		k.mu.Unlock()
	}
}

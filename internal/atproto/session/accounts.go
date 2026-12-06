package session

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"waffle-app/internal/atproto/spaces"
	"waffle-app/internal/storage"
)

// Columns in atp_accounts that hold sealed tokens. They are part of the
// associated data, so a sealed token cannot be moved between them.
const (
	accessJWTColumn  = "access_jwt_enc"
	refreshJWTColumn = "refresh_jwt_enc"
)

var (
	// ErrPDSNotAllowed means a sign-in was attempted against a PDS that is not
	// on the configured allowlist. The password is never sent to such a host.
	ErrPDSNotAllowed = errors.New("session: pds is not an allowed sign-in host")
	// ErrPDSMismatch means the PDS that answered a sign-in is not the one the
	// account's DID actually resolves to.
	ErrPDSMismatch = errors.New("session: pds does not match the resolved identity")
)

// PasswordAccounts stores and refreshes AT Protocol accounts signed in with a
// password, keeping the resulting tokens sealed in the database.
type PasswordAccounts struct {
	db      *storage.DB
	sealer  *Sealer
	hc      *http.Client
	resolve func(ctx context.Context, did string) (string, error)

	// allowed holds the canonical origins a password may be sent to.
	allowed map[string]struct{}

	locks keyedMutex
	now   func() time.Time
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

// openTokens unseals a row's tokens into the PDS origin, access token and
// refresh token. Empty or unreadable tokens mean the session is gone.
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

// invalidate drops the account's tokens and its browser sessions. The account
// row itself is kept so conversations it owns stay reachable.
func (a *PasswordAccounts) invalidate(did string) {
	if err := a.db.ClearATPAccountTokens(did); err != nil {
		slog.Error("atproto: clear stored tokens", "error", err)
	}
	if err := a.db.DeleteATPSessionsForDID(did); err != nil {
		slog.Error("atproto: delete sessions for did", "error", err)
	}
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

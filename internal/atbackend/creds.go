package atbackend

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"fmt"
	"sync"
	"time"

	"waffle-app/internal/atproto/httpsig"
	"waffle-app/internal/atproto/spaces"
)

// Creds mints space credentials for a viewer.
//
// It remembers only the per-session request signing key: the signed credential
// itself is fetched fresh on every call, because it is short-lived and a cached
// one would turn a single upstream rejection into a stale cache for everyone.
const (
	maxCachedSigners = 1024
	signerIdleTTL    = 2 * time.Hour
)

type cachedSigner struct {
	signer   *httpsig.Signer
	lastUsed time.Time
}

type Creds struct {
	accounts AccountSource
	spaces   SpacesAPI

	mu      sync.Mutex
	signers map[string]cachedSigner
}

// NewCreds returns a CredentialSource backed by accounts.
func NewCreds(accounts AccountSource, sp SpacesAPI) *Creds {
	return &Creds{
		accounts: accounts,
		spaces:   sp,
		signers:  make(map[string]cachedSigner),
	}
}

// Get returns a credential for space as seen by viewer, refreshing the
// viewer's tokens once if the PDS rejects them.
func (c *Creds) Get(ctx context.Context, v Viewer, space string) (spaces.Credential, error) {
	if c == nil || c.accounts == nil || c.spaces == nil {
		return spaces.Credential{}, errors.New("atbackend: credential source is not configured")
	}
	if space == "" {
		return spaces.Credential{}, errors.New("atbackend: space is required")
	}

	signer, err := c.signer(v.SessionKey)
	if err != nil {
		return spaces.Credential{}, err
	}
	account, err := c.accounts.Account(ctx, v.DID)
	if err != nil {
		return spaces.Credential{}, err
	}

	cred, err := c.spaces.GetSpaceCredential(ctx, account, space, signer)
	if err == nil {
		return cred, nil
	}
	if !errors.Is(err, spaces.ErrUnauthorized) {
		return spaces.Credential{}, err
	}

	fresh, err := c.accounts.ForceRefresh(ctx, v.DID, account.AccessJWT)
	if err != nil {
		return spaces.Credential{}, err
	}
	return c.spaces.GetSpaceCredential(ctx, fresh, space, signer)
}

// DropSession forgets the signing key for a session. A later call for the same
// session key mints a new keypair.
func (c *Creds) DropSession(sessionKey string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	delete(c.signers, sessionKey)
	c.mu.Unlock()
}

// signer returns the session's signing key, creating a fresh P-256 keypair the
// first time the session asks for a credential.
func (c *Creds) signer(sessionKey string) (*httpsig.Signer, error) {
	if sessionKey == "" {
		return nil, errors.New("atbackend: session key is required")
	}

	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if entry, ok := c.signers[sessionKey]; ok {
		entry.lastUsed = now
		c.signers[sessionKey] = entry
		return entry.signer, nil
	}

	if len(c.signers) >= maxCachedSigners {
		cutoff := now.Add(-signerIdleTTL)
		for k, v := range c.signers {
			if v.lastUsed.Before(cutoff) {
				delete(c.signers, k)
			}
		}
		if len(c.signers) >= maxCachedSigners {
			var oldestKey string
			var oldestUsed time.Time
			for k, v := range c.signers {
				if oldestKey == "" || v.lastUsed.Before(oldestUsed) {
					oldestKey, oldestUsed = k, v.lastUsed
				}
			}
			if oldestKey != "" {
				delete(c.signers, oldestKey)
			}
		}
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("atbackend: generate request signing key: %w", err)
	}
	signer, err := httpsig.NewSigner(key)
	if err != nil {
		return nil, fmt.Errorf("atbackend: build request signer: %w", err)
	}
	c.signers[sessionKey] = cachedSigner{signer: signer, lastUsed: now}
	return signer, nil
}

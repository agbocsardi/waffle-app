package oauth

import (
	"context"
	"crypto/ecdsa"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"tangled.org/agbocsardi.com/sippy/core/atproto/dpop"
)

// Refresh rotates the tokens of an existing session whose DPoP key is a
// software key. It is RefreshWithSigner with the key wrapped in a
// dpop.PrivateKeySigner.
func (c *Client) Refresh(ctx context.Context, did, issuer, clientID, refreshToken string, dpopKey *ecdsa.PrivateKey, dpopNonce string) (TokenSet, error) {
	if dpopKey == nil {
		return TokenSet{}, fmt.Errorf("oauth: DPoP key is required: %w", ErrInvalidInput)
	}
	return c.RefreshWithSigner(ctx, did, issuer, clientID, refreshToken, dpop.PrivateKeySigner{Key: dpopKey}, dpopNonce)
}

// RefreshWithSigner rotates the tokens of an existing session and is the form a
// native app uses, because its DPoP key lives in the Secure Enclave or Android
// Keystore and cannot be exported: pass the session's TokenSet.DPoPSigner.
//
// The issuer is rediscovered from scratch, the refreshed subject must still be
// did, and the subject's PDS must still name that issuer. A server that
// definitively rejects the refresh token is reported as ErrReauthRequired so
// the caller can drop the stored session.
func (c *Client) RefreshWithSigner(ctx context.Context, did, issuer, clientID, refreshToken string, signer dpop.Signer, dpopNonce string) (TokenSet, error) {
	if err := c.validate(); err != nil {
		return TokenSet{}, err
	}
	if !validDID(did) {
		return TokenSet{}, fmt.Errorf("oauth: malformed DID %q: %w", did, ErrInvalidInput)
	}
	if strings.TrimSpace(clientID) == "" {
		return TokenSet{}, fmt.Errorf("oauth: client_id is required: %w", ErrInvalidInput)
	}
	if strings.TrimSpace(refreshToken) == "" {
		return TokenSet{}, fmt.Errorf("oauth: refresh token is required: %w", ErrInvalidInput)
	}
	if signer == nil {
		return TokenSet{}, fmt.Errorf("oauth: DPoP signer is required: %w", ErrInvalidInput)
	}

	prover, err := dpop.NewProverWithSigner(signer)
	if err != nil {
		return TokenSet{}, fmt.Errorf("oauth: create DPoP prover: %w", err)
	}

	server, err := c.FetchAuthServer(ctx, issuer)
	if err != nil {
		return TokenSet{}, err
	}
	prover.SetNonce(server.Issuer, dpopNonce)

	// Prove the issuer still fronts the account's PDS before the refresh token
	// is sent anywhere, so a stale or tampered issuer never receives it.
	pds, err := c.verifySubject(ctx, did, server.Issuer)
	if err != nil {
		return TokenSet{}, err
	}

	form := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshToken},
		"client_id":     {clientID},
	}

	status, body, err := c.postDPoP(ctx, server.Issuer, server.TokenEndpoint, form, prover)
	if err != nil {
		return TokenSet{}, err
	}
	if err := refreshStatus(status, body); err != nil {
		return TokenSet{}, err
	}

	tokens, err := decodeTokenResponse(body)
	if err != nil {
		return TokenSet{}, err
	}
	if err := tokens.check(); err != nil {
		return TokenSet{}, err
	}
	if tokens.Sub != did {
		return TokenSet{}, fmt.Errorf("oauth: refreshed account %q is not %q: %w", tokens.Sub, did, ErrMixUp)
	}

	return TokenSet{
		DID:          tokens.Sub,
		PDSURL:       pds,
		Issuer:       server.Issuer,
		Scope:        tokens.Scope,
		AccessToken:  tokens.AccessToken,
		RefreshToken: tokens.RefreshToken,
		ExpiresAt:    expiresAt(c.currentTime(), tokens.ExpiresIn),
		DPoPKey:      softwareKey(signer),
		DPoPSigner:   signer,
		DPoPNonce:    prover.Nonce(server.Issuer),
	}, nil
}

// refreshStatus maps a refresh response status to an error. A definitively
// rejected grant becomes ErrReauthRequired; a DPoP nonce complaint does not,
// because the token itself may still be good. An invalid_client rejection is
// also not a grant loss: clock skew or a stale JWKS cache on the server can
// reject a client assertion while the refresh grant stays valid.
func refreshStatus(status int, body []byte) error {
	if status == http.StatusOK {
		return nil
	}
	name := errorName(body)
	switch {
	case status == http.StatusBadRequest && name == errNameInvalidGrant:
		return fmt.Errorf("oauth: refresh rejected the grant (%s): %w", name, ErrReauthRequired)
	case name == errNameInvalidClient:
		return fmt.Errorf("oauth: refresh was rejected as invalid_client; the client assertion may be stale")
	case status == http.StatusBadRequest:
		return fmt.Errorf("oauth: refresh failed with status %d (%s)", status, name)
	case status == http.StatusUnauthorized && name != errNameDPoPNonce:
		return fmt.Errorf("oauth: refresh was unauthorized (%s): %w", name, ErrReauthRequired)
	default:
		return fmt.Errorf("oauth: refresh failed with status %d (%s)", status, name)
	}
}

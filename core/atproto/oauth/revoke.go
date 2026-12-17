package oauth

import (
	"context"
	"crypto/ecdsa"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/agbocsardi/waffle-app/core/atproto/dpop"
)

// Revoke revokes a session's refresh token at the issuer's RFC 7009
// revocation_endpoint using a software DPoP key.
func (c *Client) Revoke(ctx context.Context, did, issuer, clientID, refreshToken string, dpopKey *ecdsa.PrivateKey, dpopNonce string) error {
	if dpopKey == nil {
		return fmt.Errorf("oauth: DPoP key is required: %w", ErrInvalidInput)
	}
	return c.RevokeWithSigner(ctx, did, issuer, clientID, refreshToken, dpop.PrivateKeySigner{Key: dpopKey}, dpopNonce)
}

// RevokeWithSigner revokes refreshToken at the issuer's revocation_endpoint so
// sign-out invalidates the session on the PDS (ATProto Product Guidelines:
// "Make sign-out real"). If the authorization server does not advertise a
// revocation_endpoint, it returns nil.
func (c *Client) RevokeWithSigner(ctx context.Context, did, issuer, clientID, refreshToken string, signer dpop.Signer, dpopNonce string) error {
	if err := c.validate(); err != nil {
		return err
	}
	if !validDID(did) {
		return fmt.Errorf("oauth: malformed DID %q: %w", did, ErrInvalidInput)
	}
	if strings.TrimSpace(clientID) == "" {
		return fmt.Errorf("oauth: client_id is required: %w", ErrInvalidInput)
	}
	if strings.TrimSpace(refreshToken) == "" {
		return fmt.Errorf("oauth: refresh token is required: %w", ErrInvalidInput)
	}
	if signer == nil {
		return fmt.Errorf("oauth: DPoP signer is required: %w", ErrInvalidInput)
	}

	prover, err := dpop.NewProverWithSigner(signer)
	if err != nil {
		return fmt.Errorf("oauth: create DPoP prover: %w", err)
	}
	server, err := c.FetchAuthServer(ctx, issuer)
	if err != nil {
		return err
	}
	if server.RevocationEndpoint == "" {
		return nil
	}
	prover.SetNonce(server.Issuer, dpopNonce)

	// Verify issuer still fronts the account's PDS before sending the refresh token.
	if _, err := c.verifySubject(ctx, did, server.Issuer); err != nil {
		return err
	}

	form := url.Values{
		"token":           {refreshToken},
		"token_type_hint": {"refresh_token"},
		"client_id":       {clientID},
	}
	status, body, err := c.postDPoP(ctx, server.Issuer, server.RevocationEndpoint, form, prover)
	if err != nil {
		return err
	}
	if status < http.StatusOK || status >= http.StatusMultipleChoices {
		return fmt.Errorf("oauth: revocation failed with status %d (%s)", status, errorName(body))
	}
	return nil
}

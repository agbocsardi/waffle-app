// Package signer adapts a platform keystore key (Secure Enclave or Android
// Keystore) into the dpop.Signer the OAuth and DPoP layers sign through.
package signer

import (
	"crypto/ecdh"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/asn1"
	"encoding/base64"
	"errors"
	"fmt"
	"math/big"

	"tangled.org/agbocsardi.com/sippy/core/atproto/dpop"
	"tangled.org/agbocsardi.com/sippy/core/atproto/oauth"
)

const (
	// coordinateBytes is the width of a P-256 public coordinate.
	coordinateBytes = 32
	// rawSignatureBytes is the width of an r||s ES256 signature.
	rawSignatureBytes = 2 * coordinateBytes
)

// Platform is a keystore-backed P-256 key: the core sees only its public
// coordinates and DER signatures over SHA-256 digests.
type Platform interface {
	PublicKeyX() []byte
	PublicKeyY() []byte
	Sign(digest []byte) ([]byte, error)
}

// Adapter presents a platform key as a dpop.Signer.
type Adapter struct {
	signer Platform
	jwk    dpop.JWK
}

// New validates the signer's public key and snapshots its JWK, so a session
// cannot be split across two public keys.
func New(signer Platform) (*Adapter, error) {
	if signer == nil {
		return nil, fmt.Errorf("mobile: DPoP signer is required: %w", oauth.ErrInvalidInput)
	}
	x := signer.PublicKeyX()
	y := signer.PublicKeyY()
	if len(x) != coordinateBytes || len(y) != coordinateBytes {
		return nil, fmt.Errorf("mobile: DPoP signer coordinates are %d and %d bytes, want %d: %w", len(x), len(y), coordinateBytes, oauth.ErrInvalidInput)
	}
	if err := checkPublicKey(x, y); err != nil {
		return nil, err
	}
	return &Adapter{
		signer: signer,
		jwk: dpop.JWK{
			Kty: "EC",
			Crv: "P-256",
			X:   base64.RawURLEncoding.EncodeToString(x),
			Y:   base64.RawURLEncoding.EncodeToString(y),
		},
	}, nil
}

func checkPublicKey(x, y []byte) error {
	// crypto/ecdh rejects coordinates that are not a point on P-256, which is
	// the check that keeps a broken signer from producing unusable proofs.
	point := make([]byte, 1+2*coordinateBytes)
	point[0] = 4
	copy(point[1:1+coordinateBytes], x)
	copy(point[1+coordinateBytes:], y)
	if _, err := ecdh.P256().NewPublicKey(point); err != nil {
		return fmt.Errorf("mobile: DPoP signer public key is not a P-256 point: %v: %w", err, oauth.ErrInvalidInput)
	}
	return nil
}

// PublicJWK publishes the signer's public coordinates in every proof header.
func (a *Adapter) PublicJWK() dpop.JWK { return a.jwk }

// Sign forwards the digest to the platform key and normalizes its DER signature
// to the raw r||s form dpop.Signer requires.
func (a *Adapter) Sign(digest []byte) ([]byte, error) {
	if len(digest) != sha256.Size {
		return nil, fmt.Errorf("mobile: DPoP digest is %d bytes, want %d: %w", len(digest), sha256.Size, oauth.ErrInvalidInput)
	}
	der, err := a.signer.Sign(digest)
	if err != nil {
		return nil, fmt.Errorf("mobile: sign DPoP digest: %w", err)
	}
	return RawFromDER(der)
}

// RawFromDER converts a DER ECDSA signature into the 64-byte r||s form DPoP
// uses. Out-of-range values are rejected rather than truncated, because a
// signature the server cannot verify is a bug in the platform signer.
func RawFromDER(der []byte) ([]byte, error) {
	var parsed struct{ R, S *big.Int }
	rest, err := asn1.Unmarshal(der, &parsed)
	if err != nil {
		return nil, fmt.Errorf("mobile: DPoP signature is not DER: %w", err)
	}
	if len(rest) != 0 {
		return nil, errors.New("mobile: DPoP signature carries trailing bytes")
	}
	order := elliptic.P256().Params().N
	if parsed.R == nil || parsed.S == nil ||
		parsed.R.Sign() <= 0 || parsed.S.Sign() <= 0 ||
		parsed.R.Cmp(order) >= 0 || parsed.S.Cmp(order) >= 0 {
		return nil, errors.New("mobile: DPoP signature carries out-of-range r or s")
	}
	raw := make([]byte, rawSignatureBytes)
	parsed.R.FillBytes(raw[:coordinateBytes])
	parsed.S.FillBytes(raw[coordinateBytes:])
	return raw, nil
}

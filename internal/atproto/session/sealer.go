package session

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
)

const (
	// SealerKeySize is the required key length: AES-256.
	SealerKeySize = 32

	// Sealed blobs are version || nonce || ciphertext+tag so the format can
	// change later without ambiguity about which key or algorithm was used.
	sealerVersion   = 0x01
	sealerNonceSize = 12

	// sealerAADPrefix namespaces every seal to this database and format version.
	sealerAADPrefix = "v1\x00waffle/atp_accounts\x00"
)

// Sealer encrypts small secrets (AT Protocol JWTs) at rest with AES-256-GCM.
type Sealer struct {
	aead cipher.AEAD
}

// NewSealer returns a Sealer for a 32-byte key. Any other length is an error.
func NewSealer(key []byte) (*Sealer, error) {
	if len(key) != SealerKeySize {
		return nil, fmt.Errorf("session: sealer key must be %d bytes, got %d", SealerKeySize, len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("session: sealer cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("session: sealer gcm: %w", err)
	}
	return &Sealer{aead: aead}, nil
}

// AccountAAD builds the associated data that binds one atp_accounts column to
// its row. Sealing under a DID, PDS origin and column name means a sealed token
// cannot be replayed into another row or column, and a row whose pds_url was
// rewritten fails to open instead of talking to the new host.
func AccountAAD(did, canonicalPDS, column string) string {
	return sealerAADPrefix + did + "\x00" + canonicalPDS + "\x00" + column
}

// OAuthAccountAAD binds an OAuth column in atp_accounts to its DID, canonical
// PDS origin, authorization-server issuer, and column name so tampering with
// oauth_issuer in SQLite fails decryption before any refresh request is sent.
func OAuthAccountAAD(did, canonicalPDS, issuer, column string) string {
	return sealerAADPrefix + "oauth\x00" + did + "\x00" + canonicalPDS + "\x00" + issuer + "\x00" + column
}

// Seal encrypts plaintext under aad with a fresh random nonce. The result is
// version || nonce || ciphertext+tag.
func (s *Sealer) Seal(plaintext []byte, aad string) ([]byte, error) {
	if s == nil || s.aead == nil {
		return nil, errors.New("session: sealer is not configured")
	}
	nonce := make([]byte, sealerNonceSize)
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, fmt.Errorf("session: seal nonce: %w", err)
	}

	blob := make([]byte, 1+sealerNonceSize, 1+sealerNonceSize+len(plaintext)+s.aead.Overhead())
	blob[0] = sealerVersion
	copy(blob[1:], nonce)
	return s.aead.Seal(blob, nonce, plaintext, []byte(aad)), nil
}

// Open decrypts a blob produced by Seal under the same aad. A wrong version,
// a truncated blob, tampered bytes or a different aad all fail.
func (s *Sealer) Open(blob []byte, aad string) ([]byte, error) {
	if s == nil || s.aead == nil {
		return nil, errors.New("session: sealer is not configured")
	}
	if len(blob) < 1+sealerNonceSize+s.aead.Overhead() {
		return nil, errors.New("session: sealed secret is truncated")
	}
	if blob[0] != sealerVersion {
		return nil, fmt.Errorf("session: sealed secret has unsupported version %d", blob[0])
	}
	nonce := blob[1 : 1+sealerNonceSize]
	plaintext, err := s.aead.Open(nil, nonce, blob[1+sealerNonceSize:], []byte(aad))
	if err != nil {
		return nil, errors.New("session: sealed secret failed authentication")
	}
	return plaintext, nil
}

package netcfg_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"math/big"
	"testing"
)

const (
	testNativeClient = "https://ios.waffle.app/oauth/client-metadata.json"
	testRedirectURI  = "app.waffle.ios:/oauth/callback"
)

type platformSigner struct{ key *ecdsa.PrivateKey }

func newPlatformSigner(t *testing.T) *platformSigner {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	return &platformSigner{key: key}
}

func (s *platformSigner) PublicKeyX() []byte { return padded(s.key.PublicKey.X) }
func (s *platformSigner) PublicKeyY() []byte { return padded(s.key.PublicKey.Y) }
func (s *platformSigner) Sign(digest []byte) ([]byte, error) {
	return ecdsa.SignASN1(rand.Reader, s.key, digest)
}
func padded(v *big.Int) []byte { out := make([]byte, 32); v.FillBytes(out); return out }

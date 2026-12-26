package account

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"encoding/json"
	"math/big"
	"net/http"
	"sync"
	"testing"

	"tangled.org/agbocsardi.com/sippy/core/blob"
)

type platformSigner struct {
	key *ecdsa.PrivateKey

	mu    sync.Mutex
	calls int
}

func newPlatformSigner(t *testing.T) *platformSigner {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	return &platformSigner{key: key}
}

func (s *platformSigner) PublicKeyX() []byte { return padded(s.key.PublicKey.X, 32) }
func (s *platformSigner) PublicKeyY() []byte { return padded(s.key.PublicKey.Y, 32) }

func (s *platformSigner) Sign(digest []byte) ([]byte, error) {
	s.mu.Lock()
	s.calls++
	s.mu.Unlock()
	return ecdsa.SignASN1(rand.Reader, s.key, digest)
}

func padded(value *big.Int, size int) []byte {
	out := make([]byte, size)
	value.FillBytes(out)
	return out
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		panic(err)
	}
}

func testHTTPClient() *http.Client {
	return &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
}

func cidOf(t *testing.T, s string) string {
	t.Helper()
	cid, err := blob.CIDForRaw(bytes.NewReader([]byte(s)))
	if err != nil {
		t.Fatalf("blob.CIDForRaw: %v", err)
	}
	return cid
}

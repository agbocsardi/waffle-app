package apitest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"encoding/json"
	"math/big"
	"net/http"
	"os"
	"sync"
	. "tangled.org/agbocsardi.com/sippy/core/mobile"
	"testing"
	"time"

	"tangled.org/agbocsardi.com/sippy/core/mobile/internal/runtimecfg"
)

const (
	testScope        = "atproto transition:generic"
	testNativeClient = "https://ios.waffle.app/oauth/client-metadata.json"
	testRedirectURI  = "app.waffle.ios:/oauth/callback"
)

var mobileTestNow = time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

func mobileTestClock() time.Time { return mobileTestNow }

func TestMain(m *testing.M) {
	runtimecfg.Now = mobileTestClock
	os.Exit(m.Run())
}

type platformSigner struct {
	key *ecdsa.PrivateKey
	mu  sync.Mutex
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
	defer s.mu.Unlock()
	return ecdsa.SignASN1(rand.Reader, s.key, digest)
}
func padded(v *big.Int, size int) []byte { out := make([]byte, size); v.FillBytes(out); return out }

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

func totalWaffles(t *testing.T, c *WaffleClient) int {
	t.Helper()
	total := 0
	list := c.Conversations()
	for i := 0; i < list.Len(); i++ {
		detail, err := c.Conversation(list.Get(i).ID, mobileTestNow.UnixMilli(), "UTC")
		if err != nil {
			t.Fatalf("Conversation: %v", err)
		}
		for r := 0; r < detail.Rounds.Len(); r++ {
			total += detail.Rounds.Get(r).Waffles.Len()
		}
	}
	return total
}

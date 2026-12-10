//go:build snowglobe

package spaces

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/agbocsardi/waffle-app/core/atproto/httpsig"
)

// Default endpoints of the local Snowglobe test network. They are only used by
// the live tests; a WAFFLE_SNOWGLOBE_PDS_* or WAFFLE_PLC_URL overrides them.
const (
	SnowglobePDS_A  = "https://pds-a.waffle.local.snowglobe.at"
	SnowglobePDS_B  = "https://pds-b.waffle.local.snowglobe.at"
	SnowglobePLCURL = "https://plc.waffle.local.snowglobe.at"
)

// RequireSnowglobeEnv reads a required live-test setting. The caller has
// already checked WAFFLE_SNOWGLOBE_PROXY, so a missing value must fail rather
// than skip the test.
func RequireSnowglobeEnv(t *testing.T, key string) string {
	t.Helper()
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		t.Fatalf("required env var %s is unset (WAFFLE_SNOWGLOBE_PROXY is set, so live test must not silently skip)", key)
	}
	return v
}

// SnowglobeSession logs in to one Snowglobe PDS with a dev password and
// returns the account.
func SnowglobeSession(t *testing.T, ctx context.Context, httpClient *http.Client, pds, identifier, password string) Account {
	t.Helper()
	payload, err := json.Marshal(map[string]string{
		"identifier": identifier,
		"password":   password,
	})
	if err != nil {
		t.Fatalf("marshal createSession: %v", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, pds+"/xrpc/com.atproto.server.createSession", bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("build createSession req: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := httpClient.Do(req)
	if err != nil {
		t.Fatalf("createSession %s: %v", identifier, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		t.Fatalf("read createSession response: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("createSession %s: status %d", identifier, resp.StatusCode)
	}
	var out struct {
		DID       string `json:"did"`
		AccessJWT string `json:"accessJwt"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode createSession: %v", err)
	}
	if out.DID == "" || out.AccessJWT == "" {
		t.Fatalf("createSession %s returned empty did/accessJwt", identifier)
	}
	return Account{DID: out.DID, PDS: pds, AccessJWT: out.AccessJWT}
}

// NewSnowglobeSigner returns a fresh P-256 signer for space credential
// exchanges.
func NewSnowglobeSigner(t *testing.T) *httpsig.Signer {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate P-256 key: %v", err)
	}
	signer, err := httpsig.NewSigner(key)
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	return signer
}

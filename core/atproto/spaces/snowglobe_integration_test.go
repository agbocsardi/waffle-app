//go:build snowglobe

package spaces

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/agbocsardi/waffle-app/core/atproto/httpsig"
	"github.com/agbocsardi/waffle-app/core/atproto/identity"
	"github.com/agbocsardi/waffle-app/core/atproto/transport"
	"github.com/agbocsardi/waffle-app/core/blob"
)

const (
	defaultSnowglobePDS_A  = "https://pds-a.waffle.local.snowglobe.at"
	defaultSnowglobePDS_B  = "https://pds-b.waffle.local.snowglobe.at"
	defaultSnowglobePLCURL = "https://plc.waffle.local.snowglobe.at"
)

func requireEnv(t *testing.T, key string) string {
	t.Helper()
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		t.Fatalf("required env var %s is unset (WAFFLE_SNOWGLOBE_PROXY is set, so live test must not silently skip)", key)
	}
	return v
}

func testCreateSession(t *testing.T, ctx context.Context, httpClient *http.Client, pds, identifier, password string) Account {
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

func newP256Signer(t *testing.T) *httpsig.Signer {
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

func TestSnowglobePrivateVideo(t *testing.T) {
	proxyURL := strings.TrimSpace(os.Getenv("WAFFLE_SNOWGLOBE_PROXY"))
	if proxyURL == "" {
		t.Skip("WAFFLE_SNOWGLOBE_PROXY not set; skipping live Snowglobe test")
	}

	caFile := requireEnv(t, "WAFFLE_SNOWGLOBE_CA")
	plcURL := strings.TrimSpace(os.Getenv("WAFFLE_PLC_URL"))
	if plcURL == "" {
		plcURL = defaultSnowglobePLCURL
	}

	aliceID := requireEnv(t, "WAFFLE_SNOWGLOBE_ALICE_IDENTIFIER")
	alicePW := requireEnv(t, "WAFFLE_SNOWGLOBE_ALICE_PASSWORD")
	bobID := requireEnv(t, "WAFFLE_SNOWGLOBE_BOB_IDENTIFIER")
	bobPW := requireEnv(t, "WAFFLE_SNOWGLOBE_BOB_PASSWORD")
	charlieID := requireEnv(t, "WAFFLE_SNOWGLOBE_CHARLIE_IDENTIFIER")
	charliePW := requireEnv(t, "WAFFLE_SNOWGLOBE_CHARLIE_PASSWORD")

	httpClient, err := transport.NewClient(transport.Options{
		ProxyURL: proxyURL,
		CAFile:   caFile,
	})
	if err != nil {
		t.Fatalf("transport.NewClient: %v", err)
	}

	resolver, err := identity.NewResolver(httpClient, plcURL)
	if err != nil {
		t.Fatalf("identity.NewResolver: %v", err)
	}

	client := &Client{
		HTTP:    httpClient,
		Resolve: resolver.PDSEndpoint,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	alice := testCreateSession(t, ctx, httpClient, defaultSnowglobePDS_A, aliceID, alicePW)
	bob := testCreateSession(t, ctx, httpClient, defaultSnowglobePDS_B, bobID, bobPW)
	charlie := testCreateSession(t, ctx, httpClient, defaultSnowglobePDS_B, charlieID, charliePW)

	// 1. Alice creates a private Space and adds Bob.
	spaceURI, err := client.CreateSpace(ctx, alice, "app.waffle.temp.conversation")
	if err != nil {
		t.Fatalf("CreateSpace: %v", err)
	}
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cleanCancel()
		if err := client.DeleteSpace(cleanCtx, alice, spaceURI); err != nil {
			t.Logf("cleanup DeleteSpace(%s): %v", spaceURI, err)
		}
	})

	if err := client.PutMember(ctx, alice, spaceURI, bob.DID, true, true); err != nil {
		t.Fatalf("PutMember(bob): %v", err)
	}

	// 2. Alice uploads a deterministic MP4 byte fixture and verifies CID matches blob.CIDForRaw.
	fixture := append([]byte("\x00\x00\x00\x18ftypmp42\x00\x00\x00\x00mp42isom"), bytes.Repeat([]byte("W"), 4096)...)
	expectedCID, err := blob.CIDForRaw(bytes.NewReader(fixture))
	if err != nil {
		t.Fatalf("CIDForRaw: %v", err)
	}

	blobRef, err := client.UploadBlob(ctx, alice, "video/mp4", bytes.NewReader(fixture), int64(len(fixture)))
	if err != nil {
		t.Fatalf("UploadBlob: %v", err)
	}
	if blobRef.Ref.Link != expectedCID {
		t.Fatalf("PDS returned CID %q, want local CIDForRaw %q", blobRef.Ref.Link, expectedCID)
	}
	if blobRef.Size != int64(len(fixture)) {
		t.Fatalf("PDS returned size %d, want %d", blobRef.Size, len(fixture))
	}

	type plainMedia struct {
		Type  string  `json:"$type"`
		Video BlobRef `json:"video"`
	}
	type videoRecord struct {
		Type      string     `json:"$type"`
		CreatedAt string     `json:"createdAt"`
		Media     plainMedia `json:"media"`
	}
	recRef, err := client.CreateRecord(ctx, alice, spaceURI, "app.waffle.temp.video", "", videoRecord{
		Type:      "app.waffle.temp.video",
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
		Media:     plainMedia{Type: "app.waffle.temp.defs#plainMedia", Video: blobRef},
	})
	if err != nil {
		t.Fatalf("CreateRecord: %v", err)
	}
	parts := strings.Split(recRef.URI, "/")
	rkey := parts[len(parts)-1]

	// 3. Bob (cross-PDS member) exchanges for a Space credential and reads record + blob.
	bobSigner := newP256Signer(t)
	bobCred, err := client.GetSpaceCredential(ctx, bob, spaceURI, bobSigner)
	if err != nil {
		t.Fatalf("Bob GetSpaceCredential: %v", err)
	}

	var gotRec videoRecord
	if _, err := client.GetRecord(ctx, bobCred, alice.DID, "app.waffle.temp.video", rkey, &gotRec); err != nil {
		t.Fatalf("Bob GetRecord: %v", err)
	}
	if gotRec.Media.Video.Ref.Link != expectedCID {
		t.Fatalf("GetRecord blob CID = %q, want %q", gotRec.Media.Video.Ref.Link, expectedCID)
	}

	// 4. Charlie (non-member on pds-b) must be denied at exchange with 400 UserNotAuthorized (ErrForbidden).
	charlieSigner := newP256Signer(t)
	_, err = client.GetSpaceCredential(ctx, charlie, spaceURI, charlieSigner)
	if !errors.Is(err, ErrForbidden) {
		t.Fatalf("Charlie GetSpaceCredential err = %v, want ErrForbidden", err)
	}
	var xrpcErr *XRPCError
	if !errors.As(err, &xrpcErr) || xrpcErr.Status != http.StatusBadRequest || xrpcErr.Name != "UserNotAuthorized" {
		t.Fatalf("Charlie XRPCError = %#v, want status=400 Name=UserNotAuthorized", xrpcErr)
	}

	// 5. A different P-256 keypair must NOT be able to use Bob's credential.
	wrongCred := Credential{
		space:  bobCred.space,
		token:  bobCred.token,
		signer: newP256Signer(t),
	}
	if rc, _, err := client.GetBlob(ctx, wrongCred, alice.DID, expectedCID); err == nil {
		rc.Close()
		t.Fatal("GetBlob with wrong signing key succeeded, want error")
	} else if !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("GetBlob with wrong signing key err = %v, want ErrUnauthorized", err)
	}

	// 6. Bob's GetBlob returns exactly the bytes Alice uploaded.
	rc, _, err := client.GetBlob(ctx, bobCred, alice.DID, expectedCID)
	if err != nil {
		t.Fatalf("Bob GetBlob: %v", err)
	}
	defer rc.Close()
	got, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("read blob: %v", err)
	}
	if !bytes.Equal(got, fixture) {
		t.Fatalf("GetBlob bytes mismatch")
	}
}

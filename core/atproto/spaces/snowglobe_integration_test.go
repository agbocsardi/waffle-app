//go:build snowglobe

package spaces

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/agbocsardi/waffle-app/core/atproto/identity"
	"github.com/agbocsardi/waffle-app/core/atproto/transport"
	"github.com/agbocsardi/waffle-app/core/blob"
)

func TestSnowglobePrivateVideo(t *testing.T) {
	proxyURL := strings.TrimSpace(os.Getenv("WAFFLE_SNOWGLOBE_PROXY"))
	if proxyURL == "" {
		t.Skip("WAFFLE_SNOWGLOBE_PROXY not set; skipping live Snowglobe test")
	}

	caFile := RequireSnowglobeEnv(t, "WAFFLE_SNOWGLOBE_CA")
	plcURL := strings.TrimSpace(os.Getenv("WAFFLE_PLC_URL"))
	if plcURL == "" {
		plcURL = SnowglobePLCURL
	}

	aliceID := RequireSnowglobeEnv(t, "WAFFLE_SNOWGLOBE_ALICE_IDENTIFIER")
	alicePW := RequireSnowglobeEnv(t, "WAFFLE_SNOWGLOBE_ALICE_PASSWORD")
	bobID := RequireSnowglobeEnv(t, "WAFFLE_SNOWGLOBE_BOB_IDENTIFIER")
	bobPW := RequireSnowglobeEnv(t, "WAFFLE_SNOWGLOBE_BOB_PASSWORD")
	charlieID := RequireSnowglobeEnv(t, "WAFFLE_SNOWGLOBE_CHARLIE_IDENTIFIER")
	charliePW := RequireSnowglobeEnv(t, "WAFFLE_SNOWGLOBE_CHARLIE_PASSWORD")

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

	alice := SnowglobeSession(t, ctx, httpClient, SnowglobePDS_A, aliceID, alicePW)
	bob := SnowglobeSession(t, ctx, httpClient, SnowglobePDS_B, bobID, bobPW)
	charlie := SnowglobeSession(t, ctx, httpClient, SnowglobePDS_B, charlieID, charliePW)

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
	bobSigner := NewSnowglobeSigner(t)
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
	charlieSigner := NewSnowglobeSigner(t)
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
		signer: NewSnowglobeSigner(t),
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

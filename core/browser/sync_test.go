package browser

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"tangled.org/agbocsardi.com/sippy/core/atproto/spaces"
	"tangled.org/agbocsardi.com/sippy/core/blob"
	"tangled.org/agbocsardi.com/sippy/core/groupkeys"
	"tangled.org/agbocsardi.com/sippy/core/media"
	"tangled.org/agbocsardi.com/sippy/core/waffle"
)

func TestBrowserPersonalSpaceSettingsDeclarationAndPQBlobs(t *testing.T) {
	var seenPaths []string
	var lastUploaded []byte
	var serverURL string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPaths = append(seenPaths, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/xrpc/com.atproto.space.createSpace":
			_, _ = io.WriteString(w, `{"space":"at://did:plc:alice/space/app.sippy.temp.personal/self"}`)
		case "/xrpc/com.atproto.space.putRecord":
			_, _ = io.WriteString(w, `{"uri":"at://did:plc:alice/space/app.sippy.temp.personal/self/did:plc:alice/col/rkey","cid":"bafyreiok"}`)
		case "/xrpc/com.atproto.repo.putRecord":
			_, _ = io.WriteString(w, `{"uri":"at://did:plc:alice/app.sippy.temp.declaration/self","cid":"bafyreidecl"}`)
		case "/xrpc/com.atproto.repo.getRecord":
			kp, _ := groupkeys.GenerateKeyPair(time.Date(2026, 12, 17, 18, 0, 0, 0, time.UTC))
			decl := waffle.DeclarationRecord{
				Type: waffle.CollectionDeclaration,
				Keys: []waffle.PublicKeyEntry{{
					KeyID:     kp.KeyID,
					Algorithm: kp.Algorithm,
					PublicKey: kp.PublicKey(),
					CreatedAt: "2026-12-17T18:00:00Z",
				}},
			}
			raw, _ := json.Marshal(decl)
			_, _ = io.WriteString(w, `{"uri":"at://did:plc:bob/app.sippy.temp.declaration/self","cid":"bafyreibob","value":`+string(raw)+`}`)
		case "/xrpc/com.atproto.repo.uploadBlob":
			body, _ := io.ReadAll(r.Body)
			lastUploaded = body
			cid, _ := blob.CIDForRaw(bytes.NewReader(body))
			ref := spaces.BlobRef{Type: "blob", MimeType: r.Header.Get("Content-Type"), Size: int64(len(body))}
			ref.Ref.Link = cid
			raw, _ := json.Marshal(map[string]any{"blob": ref})
			_, _ = w.Write(raw)
		default:
			t.Errorf("unexpected XRPC path %s", r.URL.Path)
		}
	}))
	defer server.Close()
	serverURL = server.URL

	c := &Client{
		pds: spaces.Client{
			HTTP: server.Client(),
			Resolve: func(_ context.Context, _ string) (string, error) {
				return serverURL, nil
			},
		},
		acct: spaces.Account{DID: "did:plc:alice", PDS: serverURL, AccessJWT: "tok"},
	}
	ctx := context.Background()

	personal, err := c.CreatePersonalSpace(ctx)
	if err != nil || personal != "at://did:plc:alice/space/app.sippy.temp.personal/self" {
		t.Fatalf("CreatePersonalSpace = %q, %v", personal, err)
	}
	if err := c.PutBookmark(ctx, personal, "3k7x2ab3cd4ef", waffle.BookmarkRecord{
		Type:     waffle.CollectionBookmark,
		Space:    "at://did:plc:alice/space/app.sippy.temp.conversation/3k7x2ab3cd4ef",
		JoinedAt: "2026-12-17T18:00:00Z",
	}); err != nil {
		t.Fatalf("PutBookmark: %v", err)
	}
	if err := c.PutReadState(ctx, personal, "3k7x2ab3cd4ef", waffle.ReadStateRecord{
		Type:       waffle.CollectionReadState,
		LastSeenAt: "2026-12-17T18:05:00Z",
	}); err != nil {
		t.Fatalf("PutReadState: %v", err)
	}
	if err := c.PutSettings(ctx, "at://did:plc:alice/space/app.sippy.temp.conversation/3k7x2ab3cd4ef", waffle.SettingsRecord{
		Type:      waffle.CollectionSettings,
		Title:     "Weekly",
		Days:      []int{3},
		UpdatedAt: "2026-12-17T18:00:00Z",
	}); err != nil {
		t.Fatalf("PutSettings: %v", err)
	}

	kp, err := groupkeys.GenerateKeyPair(time.Date(2026, 12, 17, 18, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.PutDeclaration(ctx, waffle.DeclarationRecord{
		Type: waffle.CollectionDeclaration,
		Keys: []waffle.PublicKeyEntry{{
			KeyID:     kp.KeyID,
			Algorithm: kp.Algorithm,
			PublicKey: kp.PublicKey(),
			CreatedAt: "2026-12-17T18:00:00Z",
		}},
	}); err != nil {
		t.Fatalf("PutDeclaration: %v", err)
	}
	bobDecl, err := c.GetDeclaration(ctx, "did:plc:bob")
	if err != nil || len(bobDecl.Keys) != 1 {
		t.Fatalf("GetDeclaration = %+v, %v", bobDecl, err)
	}

	// Upload verified encrypted metadata & PQ envelope blobs.
	s, _ := waffle.NewSealer([]int64{6000})
	_, _ = s.Add(-1, []byte("init"))
	_, _ = s.Add(0, []byte("seg"))
	sealedMeta, err := s.AddMetadata(media.Metadata{
		Language:   "en",
		Transcript: []media.TranscriptSegment{{StartMs: 0, EndMs: 3000, Text: "hi"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	rec, key, err := s.Finish()
	if err != nil {
		t.Fatal(err)
	}
	envBytes, err := groupkeys.WrapCEK(
		groupkeys.WrapContext{SpaceURI: "at://did:plc:alice/space/app.sippy.temp.conversation/3k7x", AuthorDID: "did:plc:alice", RKey: "3k7x"},
		key,
		[]groupkeys.Recipient{{DID: "did:plc:alice", KeyID: kp.KeyID, Algorithm: kp.Algorithm, PublicKey: kp.PublicKey()}},
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := rec.AttachKeyEnvelope(groupkeys.SchemeHybridMlKem768X25519V1, envBytes); err != nil {
		t.Fatal(err)
	}
	if err := c.UploadMetadata(ctx, rec, sealedMeta); err != nil {
		t.Fatalf("UploadMetadata: %v", err)
	}
	if !bytes.Equal(lastUploaded, sealedMeta) {
		t.Fatal("metadata upload bytes mismatch")
	}
	if err := c.UploadKeyEnvelope(ctx, rec, envBytes); err != nil {
		t.Fatalf("UploadKeyEnvelope: %v", err)
	}
	if !bytes.Equal(lastUploaded, envBytes) {
		t.Fatal("envelope upload bytes mismatch")
	}
	if len(seenPaths) != 8 {
		t.Fatalf("seenPaths (%d) = %v", len(seenPaths), seenPaths)
	}

	// Verify DownloadMetadata authenticates before returning plaintext or offline ciphertext.
	plainOut, err := verifiedMetadataDownload(rec, key, sealedMeta, false)
	if err != nil {
		t.Fatalf("verifiedMetadataDownload plaintext: %v", err)
	}
	gotMeta, err := media.UnmarshalMetadata(plainOut)
	if err != nil || gotMeta.FormatReplySnippet(1500) != `0:01 re:"hi"` {
		t.Fatalf("gotMeta = %+v, err=%v", gotMeta, err)
	}
	sealedOut, err := verifiedMetadataDownload(rec, key, sealedMeta, true)
	if err != nil || !bytes.Equal(sealedOut, sealedMeta) {
		t.Fatalf("verifiedMetadataDownload offline failed: err=%v", err)
	}
	badKey := append([]byte(nil), key...)
	badKey[0] ^= 0xff
	if _, err := verifiedMetadataDownload(rec, badKey, sealedMeta, true); err == nil {
		t.Fatal("verifiedMetadataDownload accepted wrong key in offline mode")
	}
}

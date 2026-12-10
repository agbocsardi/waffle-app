//go:build snowglobe

package spaces_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"io"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/agbocsardi/waffle-app/core/atproto/identity"
	"github.com/agbocsardi/waffle-app/core/atproto/spaces"
	"github.com/agbocsardi/waffle-app/core/atproto/transport"
	"github.com/agbocsardi/waffle-app/core/media"
	"github.com/agbocsardi/waffle-app/core/waffle"
)

// The encrypted-media spike's shape: 20 segments of about 2 MB each, the init
// and a poster, so the live run measures the upload and read path the apps
// will use (spec/media.md).
const (
	snowglobeSegmentCount = 20
	snowglobeSegmentBytes = 2 << 20
	snowglobeSegmentMs    = int64(6000)
	snowglobeInitBytes    = 1 << 10
	snowglobePosterBytes  = 50 << 10
	snowglobeBlobMime     = "application/octet-stream"
)

// TestSnowglobeEncryptedMediaUpload proves the encrypted-segment upload path
// end to end on Snowglobe: Alice seals and uploads every blob and writes the
// record, and Bob (a member on another PDS) reads the record and decrypts each
// blob back to the original plaintext.
func TestSnowglobeEncryptedMediaUpload(t *testing.T) {
	proxyURL := strings.TrimSpace(os.Getenv("WAFFLE_SNOWGLOBE_PROXY"))
	if proxyURL == "" {
		t.Skip("WAFFLE_SNOWGLOBE_PROXY not set; skipping live Snowglobe test")
	}

	caFile := spaces.RequireSnowglobeEnv(t, "WAFFLE_SNOWGLOBE_CA")
	plcURL := strings.TrimSpace(os.Getenv("WAFFLE_PLC_URL"))
	if plcURL == "" {
		plcURL = spaces.SnowglobePLCURL
	}
	aliceID := spaces.RequireSnowglobeEnv(t, "WAFFLE_SNOWGLOBE_ALICE_IDENTIFIER")
	alicePW := spaces.RequireSnowglobeEnv(t, "WAFFLE_SNOWGLOBE_ALICE_PASSWORD")
	bobID := spaces.RequireSnowglobeEnv(t, "WAFFLE_SNOWGLOBE_BOB_IDENTIFIER")
	bobPW := spaces.RequireSnowglobeEnv(t, "WAFFLE_SNOWGLOBE_BOB_PASSWORD")

	httpClient, err := transport.NewClient(transport.Options{ProxyURL: proxyURL, CAFile: caFile})
	if err != nil {
		t.Fatalf("transport.NewClient: %v", err)
	}
	resolver, err := identity.NewResolver(httpClient, plcURL)
	if err != nil {
		t.Fatalf("identity.NewResolver: %v", err)
	}
	client := &spaces.Client{HTTP: httpClient, Resolve: resolver.PDSEndpoint}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()

	alice := spaces.SnowglobeSession(t, ctx, httpClient, spaces.SnowglobePDS_A, aliceID, alicePW)
	bob := spaces.SnowglobeSession(t, ctx, httpClient, spaces.SnowglobePDS_B, bobID, bobPW)

	spaceURI, err := client.CreateSpace(ctx, alice, waffle.SpaceType)
	if err != nil {
		t.Fatalf("CreateSpace: %v", err)
	}
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cleanCancel()
		if err := client.DeleteSpace(cleanCtx, alice, spaceURI); err != nil {
			t.Logf("cleanup DeleteSpace(%s): %v", spaceURI, err)
		}
	})
	if err := client.PutMember(ctx, alice, spaceURI, bob.DID, true, true); err != nil {
		t.Fatalf("PutMember(bob): %v", err)
	}

	key, err := media.NewContentKey()
	if err != nil {
		t.Fatalf("NewContentKey: %v", err)
	}
	initPlain := snowglobeRandom(t, snowglobeInitBytes)
	posterPlain := snowglobeRandom(t, snowglobePosterBytes)
	segmentPlain := make([][]byte, snowglobeSegmentCount)
	for i := range segmentPlain {
		segmentPlain[i] = snowglobeRandom(t, snowglobeSegmentBytes)
	}

	// 1. Seal and upload every blob, timing each one and the run as a whole.
	uploadStart := time.Now()
	var totalBytes int64
	initRef := snowglobeUpload(t, ctx, client, alice, "init", key, media.KindInit, 0, snowglobeSegmentCount, initPlain)
	totalBytes += initRef.Size
	segmentRefs := make([]spaces.BlobRef, snowglobeSegmentCount)
	for i := range segmentRefs {
		segmentRefs[i] = snowglobeUpload(t, ctx, client, alice, "segment "+strconv.Itoa(i), key, media.KindSegment, uint32(i), snowglobeSegmentCount, segmentPlain[i])
		totalBytes += segmentRefs[i].Size
	}
	posterRef := snowglobeUpload(t, ctx, client, alice, "poster", key, media.KindPoster, 0, snowglobeSegmentCount, posterPlain)
	totalBytes += posterRef.Size
	t.Logf("uploaded %d sealed blobs, %d MiB, in %s", snowglobeSegmentCount+2, totalBytes>>20, time.Since(uploadStart))

	// 2. The record itself, built from the core's types and validated before it
	// leaves the process.
	record := waffle.VideoRecord{
		Type:      waffle.CollectionVideo,
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
		Media:     snowglobeEncryptedMedia(initRef, segmentRefs, &posterRef),
	}
	if err := record.Validate(); err != nil {
		t.Fatalf("record does not validate: %v", err)
	}
	recRef, err := client.CreateRecord(ctx, alice, spaceURI, waffle.CollectionVideo, "", record)
	if err != nil {
		t.Fatalf("CreateRecord: %v", err)
	}
	rkey := snowglobeRKey(recRef.URI)
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cleanCancel()
		if err := client.DeleteRecord(cleanCtx, alice, spaceURI, waffle.CollectionVideo, rkey); err != nil {
			t.Logf("cleanup DeleteRecord(%s): %v", rkey, err)
		}
	})

	// 3. Bob exchanges for a space credential, reads the record and gets back a
	// playable video, then fetches and decrypts every blob.
	bobCred, err := client.GetSpaceCredential(ctx, bob, spaceURI, spaces.NewSnowglobeSigner(t))
	if err != nil {
		t.Fatalf("Bob GetSpaceCredential: %v", err)
	}
	var got waffle.VideoRecord
	if _, err := client.GetRecord(ctx, bobCred, alice.DID, waffle.CollectionVideo, rkey, &got); err != nil {
		t.Fatalf("Bob GetRecord: %v", err)
	}
	if err := got.Validate(); err != nil {
		t.Fatalf("Bob decoded record does not validate: %v", err)
	}
	if !got.Media.Playable() {
		t.Fatalf("Bob decoded record is not playable: kind=%q scheme=%q", got.Media.Kind, got.Media.Scheme)
	}
	if got.Media.Scheme != media.Scheme || len(got.Media.Segments) != snowglobeSegmentCount {
		t.Fatalf("Bob decoded scheme=%q segments=%d, want %q and %d", got.Media.Scheme, len(got.Media.Segments), media.Scheme, snowglobeSegmentCount)
	}
	if got.Media.Poster == nil {
		t.Fatal("Bob decoded record lost its poster")
	}

	fetchStart := time.Now()
	snowglobeFetchOpen(t, ctx, client, bobCred, alice.DID, "init", key, media.KindInit, 0, snowglobeSegmentCount, got.Media.Init, initPlain)
	for i := range got.Media.Segments {
		snowglobeFetchOpen(t, ctx, client, bobCred, alice.DID, "segment "+strconv.Itoa(i), key, media.KindSegment, uint32(i), snowglobeSegmentCount, got.Media.Segments[i].Blob, segmentPlain[i])
	}
	snowglobeFetchOpen(t, ctx, client, bobCred, alice.DID, "poster", key, media.KindPoster, 0, snowglobeSegmentCount, *got.Media.Poster, posterPlain)
	t.Logf("fetched and decrypted %d blobs, %d MiB, in %s", snowglobeSegmentCount+2, totalBytes>>20, time.Since(fetchStart))

	// 4. Informational: whether a space getBlob honours a Range header. The
	// production client never sends one, so this uses the test-only probe.
	firstSegment := got.Media.Segments[0].Blob.Ref.Link
	probe, probeErr := client.ProbeBlobRange(ctx, bobCred, alice.DID, firstSegment, 0, 1023)
	if probeErr != nil {
		t.Logf("range probe bytes=0-1023 on %s: failed: %v", firstSegment, probeErr)
	} else {
		t.Logf("range probe bytes=0-1023 on %s: status=%d length=%d content-range=%q accept-ranges=%q",
			firstSegment, probe.Status, probe.Length, probe.ContentRange, probe.AcceptRanges)
	}

	// 5. Optional: how long an unreferenced blob survives the PDS.
	t.Run("orphan window", func(t *testing.T) {
		waitRaw := strings.TrimSpace(os.Getenv("WAFFLE_ORPHAN_WAIT"))
		if waitRaw == "" {
			t.Skip("WAFFLE_ORPHAN_WAIT not set; skipping the unreferenced-blob survival measurement")
		}
		wait, err := time.ParseDuration(waitRaw)
		if err != nil || wait <= 0 {
			t.Fatalf("WAFFLE_ORPHAN_WAIT=%q is not a positive duration: %v", waitRaw, err)
		}

		orphanKey, err := media.NewContentKey()
		if err != nil {
			t.Fatalf("NewContentKey: %v", err)
		}
		orphanSegment := snowglobeRandom(t, snowglobeSegmentBytes)
		segmentRef := snowglobeUpload(t, ctx, client, alice, "orphan segment", orphanKey, media.KindSegment, 0, 1, orphanSegment)
		t.Logf("uploaded unreferenced segment %s, waiting %s before a record references it", segmentRef.Ref.Link, wait)

		select {
		case <-time.After(wait):
		case <-ctx.Done():
			t.Fatalf("context ended while waiting %s: %v", wait, ctx.Err())
		}

		initPlain := snowglobeRandom(t, snowglobeInitBytes)
		initRef := snowglobeUpload(t, ctx, client, alice, "orphan init", orphanKey, media.KindInit, 0, 1, initPlain)
		record := waffle.VideoRecord{
			Type:      waffle.CollectionVideo,
			CreatedAt: time.Now().UTC().Format(time.RFC3339),
			Media:     snowglobeEncryptedMedia(initRef, []spaces.BlobRef{segmentRef}, nil),
		}
		if err := record.Validate(); err != nil {
			t.Fatalf("orphan record does not validate: %v", err)
		}
		recRef, err := client.CreateRecord(ctx, alice, spaceURI, waffle.CollectionVideo, "", record)
		if err != nil {
			t.Fatalf("CreateRecord: %v", err)
		}
		rkey := snowglobeRKey(recRef.URI)
		t.Cleanup(func() {
			cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cleanCancel()
			if err := client.DeleteRecord(cleanCtx, alice, spaceURI, waffle.CollectionVideo, rkey); err != nil {
				t.Logf("cleanup DeleteRecord(%s): %v", rkey, err)
			}
		})

		rc, _, err := client.GetBlob(ctx, bobCred, alice.DID, segmentRef.Ref.Link)
		if err != nil {
			t.Logf("unreferenced segment did NOT survive %s: %v", wait, err)
			return
		}
		sealed, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatalf("read survived segment: %v", err)
		}
		opened, err := media.Open(orphanKey, media.KindSegment, 0, 1, sealed)
		if err != nil {
			t.Fatalf("open survived segment: %v", err)
		}
		if !bytes.Equal(opened, orphanSegment) {
			t.Fatal("survived segment plaintext mismatch")
		}
		t.Logf("unreferenced segment survived %s and still decrypts", wait)
	})
}

// snowglobeEncryptedMedia builds the encryptedMedia union member the record
// carries.
func snowglobeEncryptedMedia(init spaces.BlobRef, segments []spaces.BlobRef, poster *spaces.BlobRef) waffle.Media {
	list := make([]waffle.Segment, len(segments))
	for i, ref := range segments {
		list[i] = waffle.Segment{Blob: ref, DurationMs: snowglobeSegmentMs}
	}
	return waffle.Media{
		Kind:     waffle.MediaKindEncrypted,
		Scheme:   media.Scheme,
		Init:     init,
		Segments: list,
		Poster:   poster,
		KeyRef:   "placeholder",
	}
}

// snowglobeUpload seals plaintext and uploads the sealed bytes, logging how
// long the upload took.
func snowglobeUpload(t *testing.T, ctx context.Context, client *spaces.Client, author spaces.Account, label string, key []byte, kind media.Kind, index, count uint32, plaintext []byte) spaces.BlobRef {
	t.Helper()
	sealed, err := media.Seal(key, kind, index, count, plaintext)
	if err != nil {
		t.Fatalf("seal %s: %v", label, err)
	}
	started := time.Now()
	ref, err := client.UploadBlob(ctx, author, snowglobeBlobMime, bytes.NewReader(sealed), int64(len(sealed)))
	if err != nil {
		t.Fatalf("upload %s: %v", label, err)
	}
	t.Logf("upload %s: %d bytes in %s", label, len(sealed), time.Since(started))
	return ref
}

// snowglobeFetchOpen fetches one blob as Bob, opens it and compares it to the
// original plaintext, logging how long the read took.
func snowglobeFetchOpen(t *testing.T, ctx context.Context, client *spaces.Client, cred spaces.Credential, repoDID, label string, key []byte, kind media.Kind, index, count uint32, ref spaces.BlobRef, want []byte) {
	t.Helper()
	started := time.Now()
	rc, size, err := client.GetBlob(ctx, cred, repoDID, ref.Ref.Link)
	if err != nil {
		t.Fatalf("GetBlob %s: %v", label, err)
	}
	sealed, err := io.ReadAll(rc)
	rc.Close()
	if err != nil {
		t.Fatalf("read blob %s: %v", label, err)
	}
	if size >= 0 && size != int64(len(sealed)) {
		t.Fatalf("GetBlob %s content length %d, read %d", label, size, len(sealed))
	}
	opened, err := media.Open(key, kind, index, count, sealed)
	if err != nil {
		t.Fatalf("Open %s: %v", label, err)
	}
	if !bytes.Equal(opened, want) {
		t.Fatalf("%s plaintext mismatch", label)
	}
	t.Logf("get+open %s: %d sealed bytes in %s", label, len(sealed), time.Since(started))
}

// snowglobeRandom returns n crypto-random bytes as stand-in media.
func snowglobeRandom(t *testing.T, n int) []byte {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatalf("read random bytes: %v", err)
	}
	return b
}

// snowglobeRKey returns the record key of a record URI.
func snowglobeRKey(uri string) string {
	parts := strings.Split(uri, "/")
	return parts[len(parts)-1]
}

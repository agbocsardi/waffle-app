//go:build snowglobe

package mobile

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"tangled.org/agbocsardi.com/sippy/core/atproto/dpop"
	"tangled.org/agbocsardi.com/sippy/core/media"
)

// TestSnowglobeExchangeRecording proves the shared mobile API end to end
// between two accounts on different real PDSes: Alice starts a 1:1
// conversation, both publish member keys, Alice prepares and uploads one
// encrypted recording through the resumable upload API, and Bob syncs,
// receives it, opens it for playback and decrypts the media bytes.
func TestSnowglobeExchangeRecording(t *testing.T) {
	f := NewSnowglobeFixture(t)

	aliceKeyring, err := GenerateKeyring()
	if err != nil {
		t.Fatalf("alice GenerateKeyring: %v", err)
	}
	bobKeyring, err := GenerateKeyring()
	if err != nil {
		t.Fatalf("bob GenerateKeyring: %v", err)
	}
	f.Alice.Client.AttachKeyring(aliceKeyring)
	f.Bob.Client.AttachKeyring(bobKeyring)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	// A creates the shared conversation and B accepts it.
	conversation, err := f.Alice.Client.StartDirect(f.Bob.DID)
	if err != nil {
		t.Fatalf("Alice StartDirect: %v", err)
	}
	accepted, err := f.Bob.Client.Accept(conversation.ID)
	if err != nil {
		t.Fatalf("Bob Accept(%s): %v", conversation.ID, err)
	}
	if accepted.ID != conversation.ID {
		t.Fatalf("Bob accepted conversation %q, want %q", accepted.ID, conversation.ID)
	}
	if err := f.Alice.Client.PublishMemberKey(conversation.ID); err != nil {
		t.Fatalf("Alice PublishMemberKey: %v", err)
	}
	if err := f.Bob.Client.PublishMemberKey(conversation.ID); err != nil {
		t.Fatalf("Bob PublishMemberKey: %v", err)
	}

	// A stages one recording and prepares the resumable encrypted upload.
	manager, err := NewUploadManagerWithCoordinator(f.Alice.Coordinator, f.Alice.CacheDir, nil)
	if err != nil {
		t.Fatalf("Alice NewUploadManagerWithCoordinator: %v", err)
	}
	defer manager.Close()
	manager.AttachKeyring(aliceKeyring)

	initPlain := append([]byte("\x00\x00\x00\x18ftypmp42\x00\x00\x00\x00mp42isom"), bytes.Repeat([]byte("I"), 1024)...)
	segment0Plain := append([]byte("\x00\x00\x00\x18moof\x00\x00\x00\x00mdat"), bytes.Repeat([]byte("0"), 4096)...)
	segment1Plain := append([]byte("\x00\x00\x00\x18moof\x00\x00\x00\x00mdat"), bytes.Repeat([]byte("1"), 2048)...)
	metadataJSON, err := media.MarshalMetadata(media.Metadata{
		Language: "en",
		Transcript: []media.TranscriptSegment{
			{StartMs: 0, EndMs: 6000, Text: "hello from snowglobe"},
		},
	})
	if err != nil {
		t.Fatalf("MarshalMetadata: %v", err)
	}
	staging := t.TempDir()
	for name, data := range map[string][]byte{
		"init.mp4":       initPlain,
		"durations.json": []byte("[6000,4000]"),
		"seg-0.m4s":      segment0Plain,
		"seg-1.m4s":      segment1Plain,
	} {
		if err := os.WriteFile(filepath.Join(staging, name), data, 0o600); err != nil {
			t.Fatalf("write staging %s: %v", name, err)
		}
	}
	uploadID, err := manager.PrepareSend(conversation.ID, staging, 720, 1280, metadataJSON)
	if err != nil {
		t.Fatalf("PrepareSend: %v", err)
	}
	if uploadID == "" {
		t.Fatal("PrepareSend returned an empty upload ID")
	}

	done := false
	for attempt := 0; !done; attempt++ {
		if attempt > 16 {
			t.Fatalf("upload did not complete after %d attempts", attempt)
		}
		req, err := manager.UploadRequest(uploadID)
		if err != nil {
			t.Fatalf("UploadRequest attempt %d: %v", attempt, err)
		}
		status, body, nonce := executeSnowglobeUploadRequest(t, ctx, f.HTTP, req)
		done, err = manager.CompleteUploadStep(uploadID, req.StepIndex, status, body, nonce)
		if err != nil {
			if IsUploadRetryable(err) {
				t.Logf("upload step %d retryable: %v", req.StepIndex, err)
				continue
			}
			t.Fatalf("CompleteUploadStep step %d status %d: %v", req.StepIndex, status, err)
		}
	}
	if pending := manager.PendingUploads().Len(); pending != 0 {
		t.Fatalf("PendingUploads after completion = %d, want 0", pending)
	}

	// B syncs, receives A's video and plays it back.
	if err := f.Bob.Client.Sync(); err != nil {
		t.Fatalf("Bob Sync: %v", err)
	}
	var videoID string
	conversations := f.Bob.Client.Conversations()
	for i := 0; i < conversations.Len(); i++ {
		conv := conversations.Get(i)
		if conv.ID != conversation.ID {
			continue
		}
		if conv.Latest == nil {
			t.Fatalf("Bob conversation %s has no latest video after Sync", conv.ID)
		}
		if conv.Latest.AuthorDID != f.Alice.DID || conv.Latest.MediaKind != "encrypted" {
			t.Fatalf("Bob latest video = %+v, want encrypted video from %s", conv.Latest, f.Alice.DID)
		}
		videoID = conv.Latest.ID
		break
	}
	if videoID == "" {
		t.Fatalf("Bob Sync did not receive conversation %s (has %d conversations)", conversation.ID, conversations.Len())
	}

	source, err := f.Bob.Client.OpenRemoteMedia(videoID)
	if err != nil {
		t.Fatalf("Bob OpenRemoteMedia(%s): %v", videoID, err)
	}
	if source.SegmentCount() != 2 || source.DurationMs() != 10000 {
		t.Fatalf("playback timeline = %d segments / %d ms, want 2 / 10000", source.SegmentCount(), source.DurationMs())
	}
	gotInit, err := source.CodecInit()
	if err != nil {
		t.Fatalf("CodecInit: %v", err)
	}
	if !bytes.Equal(gotInit, initPlain) {
		t.Fatal("decrypted init did not match the uploaded init")
	}
	for i, want := range [][]byte{segment0Plain, segment1Plain} {
		got, err := source.Segment(i)
		if err != nil {
			t.Fatalf("Segment(%d): %v", i, err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("decrypted segment %d did not match the uploaded segment", i)
		}
	}
	if !source.HasMetadata() {
		t.Fatal("playback source has no encrypted metadata")
	}
	snippet, err := source.TranscriptSnippetAt(3000)
	if err != nil {
		t.Fatalf("TranscriptSnippetAt: %v", err)
	}
	if snippet != "hello from snowglobe" {
		t.Fatalf("decrypted transcript snippet = %q, want %q", snippet, "hello from snowglobe")
	}

	seen := NewStringList()
	seen.Add(videoID)
	if err := f.Bob.Client.MarkSeenAndSync(seen); err != nil {
		t.Fatalf("Bob MarkSeenAndSync: %v", err)
	}
	if w := f.Bob.Client.Waffle(videoID); w == nil || !w.Seen {
		t.Fatalf("Bob waffle after MarkSeenAndSync = %+v, want seen", w)
	}
	t.Logf("live verification passed: Alice %s sent %q (%d segments) on %s; Bob %s received and decrypted it on %s",
		f.Alice.DID, videoID, source.SegmentCount(), f.PDSA, f.Bob.DID, f.PDSB)
}

func executeSnowglobeUploadRequest(t *testing.T, ctx context.Context, client *http.Client, req *HTTPRequest) (status int, body []byte, nonce string) {
	t.Helper()
	var (
		reader io.Reader
		size   int64
	)
	if req.BodyPath != "" {
		file, err := os.Open(req.BodyPath)
		if err != nil {
			t.Fatalf("open upload body %s: %v", req.BodyPath, err)
		}
		defer file.Close()
		info, err := file.Stat()
		if err != nil {
			t.Fatalf("stat upload body %s: %v", req.BodyPath, err)
		}
		reader = file
		size = info.Size()
	} else {
		reader = bytes.NewReader(req.BodyBytes)
		size = int64(len(req.BodyBytes))
	}
	httpReq, err := http.NewRequestWithContext(ctx, req.Method, req.URL, reader)
	if err != nil {
		t.Fatalf("build upload request: %v", err)
	}
	httpReq.ContentLength = size
	if req.ContentType != "" {
		httpReq.Header.Set("Content-Type", req.ContentType)
	}
	if req.Authorization != "" {
		httpReq.Header.Set("Authorization", req.Authorization)
	}
	if req.DPoP != "" {
		httpReq.Header.Set("DPoP", req.DPoP)
	}
	httpReq.Header.Set("Accept", "application/json")
	resp, err := client.Do(httpReq)
	if err != nil {
		t.Fatalf("execute upload request %s %s: %v", req.Method, req.URL, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		t.Fatalf("read upload response: %v", err)
	}
	nonce, _, err = dpop.ExtractNonce(resp.Header)
	if err != nil {
		t.Fatalf("read upload DPoP nonce: %v", err)
	}
	return resp.StatusCode, data, nonce
}

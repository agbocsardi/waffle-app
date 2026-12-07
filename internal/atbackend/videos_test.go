package atbackend

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"waffle-app/internal/atproto/spaces"
	"waffle-app/internal/blobcache"
	"waffle-app/internal/storage"
	"waffle-app/internal/videos"
)

const (
	videoTestSpaceURI = "at://did:plc:alice/space/app.waffle.conversation/abc"
	videoTestConvID   = "conv-1"
	videoTestBlobMax  = 4 << 20
)

var (
	videoTestAlice = Viewer{DID: "did:plc:alice", Handle: "alice.test", SessionKey: "session-alice"}
	videoTestBob   = Viewer{DID: "did:plc:bob", Handle: "bob.test", SessionKey: "session-bob"}
)

// videoEnv is one wired AT Protocol backend over a real SQLite database and a
// real blob cache.
type videoEnv struct {
	srv      *Server
	db       *storage.DB
	spaces   *fakeVideoSpaces
	creds    *fakeVideoCreds
	accounts *fakeVideoAccounts
	tmpDir   string
}

func newVideoEnv(t *testing.T) *videoEnv {
	t.Helper()

	root := t.TempDir()
	db, err := storage.New(filepath.Join(root, "waffle.db"))
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	t.Cleanup(func() { db.Close() })

	cache, err := blobcache.New(filepath.Join(root, "blobs"), 8<<20, videoTestBlobMax)
	if err != nil {
		t.Fatalf("open blob cache: %v", err)
	}

	spacesAPI := newFakeVideoSpaces()
	creds := &fakeVideoCreds{}
	accounts := &fakeVideoAccounts{}
	env := &videoEnv{
		db:       db,
		spaces:   spacesAPI,
		creds:    creds,
		accounts: accounts,
		tmpDir:   filepath.Join(root, "uploads"),
	}
	if err := os.MkdirAll(env.tmpDir, 0o700); err != nil {
		t.Fatalf("create upload dir: %v", err)
	}

	env.srv = &Server{
		DB:           db,
		Accounts:     accounts,
		Creds:        creds,
		Spaces:       spacesAPI,
		Blobs:        cache,
		TmpDir:       env.tmpDir,
		BlobMaxBytes: videoTestBlobMax,
	}
	return env
}

// seedConversation creates one conversation with the given members.
func (e *videoEnv) seedConversation(t *testing.T, convID, spaceURI string, members ...string) {
	t.Helper()

	if _, err := e.db.Exec(
		`INSERT OR IGNORE INTO atp_accounts (did, handle, pds_url, access_jwt_enc, refresh_jwt_enc)
		 VALUES (?, ?, ?, ?, ?)`,
		"did:plc:alice", "alice.test", "https://pds.test", []byte("a"), []byte("r"),
	); err != nil {
		t.Fatalf("insert account: %v", err)
	}
	if _, err := e.db.Exec(
		`INSERT INTO atp_conversations (id, space_uri, owner_did, title, invite_code)
		 VALUES (?, ?, ?, ?, ?)`,
		convID, spaceURI, "did:plc:alice", "Family", "invite-"+convID,
	); err != nil {
		t.Fatalf("insert conversation: %v", err)
	}
	for _, did := range members {
		if _, err := e.db.Exec(
			`INSERT INTO atp_members (conversation_id, did, handle) VALUES (?, ?, ?)`,
			convID, did, strings.TrimPrefix(did, "did:plc:")+".test",
		); err != nil {
			t.Fatalf("insert member %s: %v", did, err)
		}
	}
}

// seedVideo indexes one published video whose blob content is content.
func (e *videoEnv) seedVideo(t *testing.T, id, convID, authorDID, rkey string, content []byte) storage.ATPVideo {
	t.Helper()

	cid := cidFor(t, content)
	e.spaces.setBlob(cid, content)

	video := storage.ATPVideo{
		ID:             id,
		ConversationID: convID,
		AuthorDID:      authorDID,
		RKey:           rkey,
		RecordCID:      "bafyrecord-" + id,
		VideoCID:       cid,
		VideoSize:      int64(len(content)),
		CreatedAt:      time.Now().UTC(),
	}
	if err := e.db.UpsertATPVideo(video); err != nil {
		t.Fatalf("upsert video %s: %v", id, err)
	}
	e.spaces.setLive(authorDID, rkey, VideoRecord{
		Type:      CollectionVideo,
		CreatedAt: video.CreatedAt.Format(time.RFC3339),
		Video:     blobRefFor(cid, len(content), "video/mp4"),
	})
	return video
}

func (e *videoEnv) addMember(t *testing.T, convID, did string) {
	t.Helper()
	if _, err := e.db.Exec(
		`INSERT OR IGNORE INTO atp_members (conversation_id, did, handle) VALUES (?, ?, ?)`,
		convID, did, strings.TrimPrefix(did, "did:plc:")+".test",
	); err != nil {
		t.Fatalf("add member %s: %v", did, err)
	}
}

func (e *videoEnv) removeMember(t *testing.T, convID, did string) {
	t.Helper()
	if _, err := e.db.Exec(`DELETE FROM atp_members WHERE conversation_id = ? AND did = ?`, convID, did); err != nil {
		t.Fatalf("remove member %s: %v", did, err)
	}
}

// serve drives one media handler as the given viewer.
func (e *videoEnv) serve(t *testing.T, viewer Viewer, id string, kind blobKind, method string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, "/api/videos/"+id+"/stream", nil)
	req.SetPathValue("id", id)
	e.srv.serveVideoBlob(rec, req, viewer, kind)
	return rec
}

// cidFor returns the canonical raw CIDv1 of content.
func cidFor(t *testing.T, content []byte) string {
	t.Helper()
	cid, err := blobcache.CIDForRaw(bytes.NewReader(content))
	if err != nil {
		t.Fatalf("compute cid: %v", err)
	}
	return cid
}

// blobRefFor builds a record blob reference.
func blobRefFor(cid string, size int, mimeType string) spaces.BlobRef {
	ref := spaces.BlobRef{Type: "blob", MimeType: mimeType, Size: int64(size)}
	ref.Ref.Link = cid
	return ref
}

func TestStreamReauthorizesEveryRequest(t *testing.T) {
	env := newVideoEnv(t)
	env.seedConversation(t, videoTestConvID, videoTestSpaceURI, "did:plc:alice", "did:plc:bob")

	content := []byte("waffle video bytes")
	video := env.seedVideo(t, "video-1", videoTestConvID, "did:plc:alice", "3abc", content)

	// A first authorized request warms the cache.
	rec := env.serve(t, videoTestBob, video.ID, blobVideo, http.MethodGet)
	if rec.Code != http.StatusOK {
		t.Fatalf("first stream = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	if !bytes.Equal(rec.Body.Bytes(), content) {
		t.Fatalf("streamed body = %q, want %q", rec.Body.String(), content)
	}
	if got := env.spaces.fetchCount(); got != 1 {
		t.Fatalf("fetches = %d, want 1", got)
	}

	// A second request is served from the warm cache.
	rec = env.serve(t, videoTestBob, video.ID, blobVideo, http.MethodGet)
	if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), content) {
		t.Fatalf("warm stream = %d", rec.Code)
	}
	if got := env.spaces.fetchCount(); got != 1 {
		t.Fatalf("warm stream fetched again: %d", got)
	}

	// A host-only credential revocation must deny the request even though the
	// bytes are cached.
	env.creds.setErr(spaces.ErrForbidden)
	rec = env.serve(t, videoTestBob, video.ID, blobVideo, http.MethodGet)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("revoked stream = %d, want 403", rec.Code)
	}
	if bytes.Contains(rec.Body.Bytes(), content) {
		t.Fatalf("revoked stream leaked the video bytes: %q", rec.Body.String())
	}
	if got := env.spaces.fetchCount(); got != 1 {
		t.Fatalf("revoked stream touched the upstream: %d fetches", got)
	}
	env.creds.setErr(nil)

	// Removing the viewer locally must deny the warm-cache request too.
	env.removeMember(t, videoTestConvID, "did:plc:bob")
	rec = env.serve(t, videoTestBob, video.ID, blobVideo, http.MethodGet)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("removed viewer stream = %d, want 403", rec.Code)
	}
	if got := env.spaces.fetchCount(); got != 1 {
		t.Fatalf("removed viewer touched the upstream: %d fetches", got)
	}

	// Removing the author hides the video from everyone else.
	env.addMember(t, videoTestConvID, "did:plc:bob")
	env.removeMember(t, videoTestConvID, "did:plc:alice")
	rec = env.serve(t, videoTestBob, video.ID, blobVideo, http.MethodGet)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("removed author stream = %d, want 403", rec.Code)
	}
}

func TestStreamCrossSpaceCIDIsolation(t *testing.T) {
	env := newVideoEnv(t)
	const otherSpace = "at://did:plc:alice/space/app.waffle.conversation/def"
	env.seedConversation(t, videoTestConvID, videoTestSpaceURI, "did:plc:alice")
	env.seedConversation(t, "conv-2", otherSpace, "did:plc:alice")

	content := []byte("space A bytes")
	first := env.seedVideo(t, "video-a", videoTestConvID, "did:plc:alice", "3abc", content)
	if rec := env.serve(t, videoTestAlice, first.ID, blobVideo, http.MethodGet); rec.Code != http.StatusOK {
		t.Fatalf("space A stream = %d", rec.Code)
	}

	// Space B claims the CID Space A already cached, but its upstream serves
	// different bytes. The cache must not hand out Space A's warm bytes.
	spoofed := storage.ATPVideo{
		ID:             "video-b",
		ConversationID: "conv-2",
		AuthorDID:      "did:plc:alice",
		RKey:           "3def",
		RecordCID:      "bafyrecord-b",
		VideoCID:       first.VideoCID,
		VideoSize:      first.VideoSize,
		CreatedAt:      time.Now().UTC(),
	}
	if err := env.db.UpsertATPVideo(spoofed); err != nil {
		t.Fatalf("upsert spoofed video: %v", err)
	}
	env.spaces.setLive("did:plc:alice", "3def", VideoRecord{
		Type:      CollectionVideo,
		CreatedAt: spoofed.CreatedAt.Format(time.RFC3339),
		Video:     blobRefFor(first.VideoCID, len(content), "video/mp4"),
	})
	env.spaces.setBlob(first.VideoCID, []byte("totally other bytes!"))

	rec := env.serve(t, videoTestAlice, "video-b", blobVideo, http.MethodGet)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("spoofed space stream = %d, want 502 (%s)", rec.Code, rec.Body.String())
	}
	if bytes.Contains(rec.Body.Bytes(), content) {
		t.Fatalf("spoofed space served another space's bytes: %q", rec.Body.String())
	}
	if got := env.spaces.fetchCount(); got < 2 {
		t.Fatalf("spoofed space reused the warm cache: %d fetches", got)
	}
}

func TestStreamDeletedRecordDropsIndexRow(t *testing.T) {
	env := newVideoEnv(t)
	env.seedConversation(t, videoTestConvID, videoTestSpaceURI, "did:plc:alice")
	video := env.seedVideo(t, "video-1", videoTestConvID, "did:plc:alice", "3abc", []byte("bytes"))

	env.spaces.setLiveErr("did:plc:alice", "3abc", &spaces.XRPCError{Status: http.StatusNotFound, Name: "RecordNotFound"})

	rec := env.serve(t, videoTestAlice, video.ID, blobVideo, http.MethodGet)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("deleted record stream = %d, want 404", rec.Code)
	}
	if _, err := env.db.GetATPVideo(video.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("stale index row kept: %v", err)
	}
	if got := env.spaces.fetchCount(); got != 0 {
		t.Fatalf("deleted record fetched a blob: %d", got)
	}
}

func TestStreamGenericUpstreamErrorKeepsIndexRow(t *testing.T) {
	env := newVideoEnv(t)
	env.seedConversation(t, videoTestConvID, videoTestSpaceURI, "did:plc:alice")
	video := env.seedVideo(t, "video-1", videoTestConvID, "did:plc:alice", "3abc", []byte("bytes"))

	env.spaces.setLiveErr("did:plc:alice", "3abc", errors.New("pds is down"))

	rec := env.serve(t, videoTestAlice, video.ID, blobVideo, http.MethodGet)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("upstream failure stream = %d, want 502", rec.Code)
	}
	if _, err := env.db.GetATPVideo(video.ID); err != nil {
		t.Fatalf("index row dropped on a transient error: %v", err)
	}
}

func TestStreamRejectsMismatchedLiveBlob(t *testing.T) {
	env := newVideoEnv(t)
	env.seedConversation(t, videoTestConvID, videoTestSpaceURI, "did:plc:alice")
	video := env.seedVideo(t, "video-1", videoTestConvID, "did:plc:alice", "3abc", []byte("indexed bytes"))

	other := []byte("a different blob")
	otherCID := cidFor(t, other)
	env.spaces.setLive("did:plc:alice", "3abc", VideoRecord{
		Type:      CollectionVideo,
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
		Video:     blobRefFor(otherCID, len(other), "video/mp4"),
	})

	rec := env.serve(t, videoTestAlice, video.ID, blobVideo, http.MethodGet)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("mismatched blob stream = %d, want 404", rec.Code)
	}
	if bytes.Contains(rec.Body.Bytes(), other) {
		t.Fatalf("mismatched blob served bytes: %q", rec.Body.String())
	}
	if got := env.spaces.fetchCount(); got != 0 {
		t.Fatalf("mismatched blob fetched upstream: %d", got)
	}
}

func TestStreamRejectsWrongMimeAndOversizedBlobs(t *testing.T) {
	env := newVideoEnv(t)
	env.seedConversation(t, videoTestConvID, videoTestSpaceURI, "did:plc:alice")
	video := env.seedVideo(t, "video-1", videoTestConvID, "did:plc:alice", "3abc", []byte("bytes"))

	cases := map[string]VideoRecord{
		"wrong mime": {
			Type:  CollectionVideo,
			Video: blobRefFor(video.VideoCID, int(video.VideoSize), "text/html"),
		},
		"oversized": {
			Type:  CollectionVideo,
			Video: blobRefFor(video.VideoCID, videoTestBlobMax+1, "video/mp4"),
		},
		"empty": {
			Type:  CollectionVideo,
			Video: blobRefFor("", 0, "video/mp4"),
		},
	}
	for name, live := range cases {
		env.spaces.setLive("did:plc:alice", "3abc", live)
		rec := env.serve(t, videoTestAlice, video.ID, blobVideo, http.MethodGet)
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s stream = %d, want 404", name, rec.Code)
		}
	}
}

func TestStreamSupportsHEADThroughTheCache(t *testing.T) {
	env := newVideoEnv(t)
	env.seedConversation(t, videoTestConvID, videoTestSpaceURI, "did:plc:alice")
	content := []byte("range served bytes")
	video := env.seedVideo(t, "video-1", videoTestConvID, "did:plc:alice", "3abc", content)

	rec := env.serve(t, videoTestAlice, video.ID, blobVideo, http.MethodHead)
	if rec.Code != http.StatusOK {
		t.Fatalf("HEAD stream = %d, want 200", rec.Code)
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("HEAD stream returned a body: %q", rec.Body.String())
	}
}

func TestPosterServesOnlyTheIndexedPoster(t *testing.T) {
	env := newVideoEnv(t)
	env.seedConversation(t, videoTestConvID, videoTestSpaceURI, "did:plc:alice")

	poster := []byte("jpeg poster bytes")
	posterCID := cidFor(t, poster)
	env.spaces.setBlob(posterCID, poster)

	video := storage.ATPVideo{
		ID:             "video-1",
		ConversationID: videoTestConvID,
		AuthorDID:      "did:plc:alice",
		RKey:           "3abc",
		RecordCID:      "bafyrecord",
		VideoCID:       cidFor(t, []byte("video")),
		VideoSize:      5,
		PosterCID:      posterCID,
		PosterSize:     int64(len(poster)),
		CreatedAt:      time.Now().UTC(),
	}
	if err := env.db.UpsertATPVideo(video); err != nil {
		t.Fatalf("upsert video: %v", err)
	}
	ref := blobRefFor(posterCID, len(poster), "image/jpeg")
	env.spaces.setLive("did:plc:alice", "3abc", VideoRecord{
		Type:   CollectionVideo,
		Video:  blobRefFor(video.VideoCID, 5, "video/mp4"),
		Poster: &ref,
	})

	rec := env.serve(t, videoTestAlice, video.ID, blobPoster, http.MethodGet)
	if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), poster) {
		t.Fatalf("poster = %d %q", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "image/jpeg" {
		t.Fatalf("poster content type = %q", ct)
	}
}

func TestListVideosAggregatesMembersAndReportsPartial(t *testing.T) {
	env := newVideoEnv(t)
	env.seedConversation(t, videoTestConvID, videoTestSpaceURI, "did:plc:alice", "did:plc:bob", "did:plc:carol")

	aliceContent := []byte("alice video")
	aliceCID := cidFor(t, aliceContent)
	env.spaces.addRecord("did:plc:alice", spaces.Record{
		Collection: CollectionVideo,
		RKey:       "3alice",
		CID:        "bafyrecord-alice",
		Value:      mustRecordJSON(t, aliceCID, len(aliceContent), time.Now().UTC()),
	})

	// Bob has not posted yet: his repository does not exist.
	env.spaces.setListErr("did:plc:bob", &spaces.XRPCError{Status: http.StatusNotFound, Name: "RepoNotFound"})
	// Carol's records cannot be read for an unrelated reason.
	env.spaces.setListErr("did:plc:carol", errors.New("pds timeout"))

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/videos?conversation_id="+videoTestConvID, nil)
	env.srv.listVideos(rec, req, videoTestAlice)

	if rec.Code != http.StatusOK {
		t.Fatalf("list videos = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("X-Waffle-Partial"); got != "1" {
		t.Fatalf("partial header = %q, want 1", got)
	}

	var items []videoFeedItem
	if err := json.Unmarshal(rec.Body.Bytes(), &items); err != nil {
		t.Fatalf("decode feed: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("feed = %+v, want one item", items)
	}
	if items[0].Uploader != "alice.test" || items[0].UploaderID != "did:plc:alice" {
		t.Fatalf("unexpected item %+v", items[0])
	}
	if items[0].Status != "ready" || items[0].StreamURL == "" || items[0].SizeBytes != int64(len(aliceContent)) {
		t.Fatalf("unexpected item %+v", items[0])
	}
	if items[0].CreatedAt == "" || items[0].UploadedAt == "" {
		t.Fatalf("timestamps missing: %+v", items[0])
	}

	// The published record is now indexed.
	if _, err := env.db.GetATPVideo(items[0].ID); err != nil {
		t.Fatalf("discovered record not indexed: %v", err)
	}

	// Without failures the response is complete.
	env.spaces.setListErr("did:plc:carol", nil)
	rec = httptest.NewRecorder()
	env.srv.listVideos(rec, httptest.NewRequest(http.MethodGet, "/api/videos?conversation_id="+videoTestConvID, nil), videoTestAlice)
	if got := rec.Header().Get("X-Waffle-Partial"); got != "" {
		t.Fatalf("partial header = %q, want none", got)
	}
}

func TestListVideosHidesFormerMembers(t *testing.T) {
	env := newVideoEnv(t)
	env.seedConversation(t, videoTestConvID, videoTestSpaceURI, "did:plc:alice", "did:plc:bob")

	env.seedVideo(t, "video-alice", videoTestConvID, "did:plc:alice", "3a", []byte("alice"))
	env.seedVideo(t, "video-bob", videoTestConvID, "did:plc:bob", "3b", []byte("bob"))

	env.removeMember(t, videoTestConvID, "did:plc:bob")

	rec := httptest.NewRecorder()
	env.srv.listVideos(rec, httptest.NewRequest(http.MethodGet, "/api/videos?conversation_id="+videoTestConvID, nil), videoTestAlice)
	if rec.Code != http.StatusOK {
		t.Fatalf("list videos = %d", rec.Code)
	}

	var items []videoFeedItem
	if err := json.Unmarshal(rec.Body.Bytes(), &items); err != nil {
		t.Fatalf("decode feed: %v", err)
	}
	for _, item := range items {
		if item.UploaderID == "did:plc:bob" {
			t.Fatalf("former member's video is listed: %+v", item)
		}
	}

	// A non-member cannot list the conversation at all.
	rec = httptest.NewRecorder()
	env.srv.listVideos(rec, httptest.NewRequest(http.MethodGet, "/api/videos?conversation_id="+videoTestConvID, nil), videoTestBob)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-member list = %d, want 403", rec.Code)
	}
}

func TestListVideosShowsPendingJobsAndPrefersPublishedRecords(t *testing.T) {
	env := newVideoEnv(t)
	env.seedConversation(t, videoTestConvID, videoTestSpaceURI, "did:plc:alice")

	pending := storage.ATPUploadJob{
		ID:             "3pending",
		ConversationID: videoTestConvID,
		AuthorDID:      "did:plc:alice",
		Status:         "pending",
		SizeBytes:      1234,
	}
	if err := env.db.CreateATPUploadJob(pending); err != nil {
		t.Fatalf("create job: %v", err)
	}

	rec := httptest.NewRecorder()
	env.srv.listVideos(rec, httptest.NewRequest(http.MethodGet, "/api/videos?conversation_id="+videoTestConvID, nil), videoTestAlice)

	var items []videoFeedItem
	if err := json.Unmarshal(rec.Body.Bytes(), &items); err != nil {
		t.Fatalf("decode feed: %v", err)
	}
	if len(items) != 1 || items[0].ID != "3pending" || items[0].Status != "pending" {
		t.Fatalf("pending job missing from feed: %+v", items)
	}
	if items[0].Uploader != "alice.test" || items[0].SizeBytes != 1234 {
		t.Fatalf("unexpected pending item %+v", items[0])
	}
	if items[0].StreamURL != "" || items[0].PosterURL != "" {
		t.Fatalf("pending job exposes media URLs: %+v", items[0])
	}

	// A discovered published record with the same record key wins over the job.
	content := []byte("published")
	env.spaces.addRecord("did:plc:alice", spaces.Record{
		Collection: CollectionVideo,
		RKey:       "3pending",
		CID:        "bafyrecord-published",
		Value:      mustRecordJSON(t, cidFor(t, content), len(content), time.Now().UTC()),
	})

	rec = httptest.NewRecorder()
	env.srv.listVideos(rec, httptest.NewRequest(http.MethodGet, "/api/videos?conversation_id="+videoTestConvID, nil), videoTestAlice)

	items = nil
	if err := json.Unmarshal(rec.Body.Bytes(), &items); err != nil {
		t.Fatalf("decode feed: %v", err)
	}
	if len(items) != 1 || items[0].Status != "ready" || items[0].StreamURL == "" {
		t.Fatalf("stale job outranked the published record: %+v", items)
	}
}

func TestUploadPipelineOrderingAndCleanup(t *testing.T) {
	stubProbeDuration(t, func(string) int64 { return 0 })
	env := newVideoEnv(t)
	env.seedConversation(t, videoTestConvID, videoTestSpaceURI, "did:plc:alice")

	jobID := "3job"
	if err := env.db.CreateATPUploadJob(storage.ATPUploadJob{
		ID:             jobID,
		ConversationID: videoTestConvID,
		AuthorDID:      "did:plc:alice",
		Status:         "pending",
	}); err != nil {
		t.Fatalf("create job: %v", err)
	}

	inputPath, outputPath, posterPath := env.writeJobFiles(t, jobID)
	env.spaces.setUploadHook(func() {
		job, err := env.db.GetATPUploadJob(jobID)
		if err != nil {
			t.Errorf("load job during upload: %v", err)
			return
		}
		if job.Status != "publishing" {
			t.Errorf("job status during upload = %q, want publishing", job.Status)
		}
	})

	restoreTranscode(t, func(in, out, poster string) error {
		if in != inputPath {
			t.Errorf("transcode input = %q, want %q", in, inputPath)
		}
		if job, err := env.db.GetATPUploadJob(jobID); err != nil || job.Status != "processing" {
			t.Errorf("job status during transcode = %+v, %v", job, err)
		}
		if err := os.WriteFile(outputPath, []byte("transcoded video"), 0o600); err != nil {
			return err
		}
		return os.WriteFile(posterPath, []byte("poster frame"), 0o600)
	})

	if err := env.srv.RunUploadJob(jobID, inputPath, outputPath, posterPath); err != nil {
		t.Fatalf("RunUploadJob: %v", err)
	}

	wantOrder := []string{"upload:" + videoMimeType, "upload:image/jpeg", "create-record"}
	gotOrder := env.spaces.callOrder()
	if strings.Join(gotOrder, ",") != strings.Join(wantOrder, ",") {
		t.Fatalf("call order = %v, want %v", gotOrder, wantOrder)
	}
	if rkey := env.spaces.createdRKey(); rkey != jobID {
		t.Fatalf("record rkey = %q, want %q", rkey, jobID)
	}

	// The private job directory is gone whatever the outcome.
	if _, err := os.Stat(filepath.Dir(inputPath)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("job dir still present: %v", err)
	}

	if _, err := env.db.GetATPUploadJob(jobID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("job row survived publishing: %v", err)
	}

	published, err := env.db.GetATPVideo(videoID(videoTestSpaceURI, "did:plc:alice", jobID))
	if err != nil {
		t.Fatalf("published video not indexed: %v", err)
	}
	if published.VideoCID != cidFor(t, []byte("transcoded video")) {
		t.Fatalf("indexed video cid = %q", published.VideoCID)
	}
	if published.PosterCID != cidFor(t, []byte("poster frame")) {
		t.Fatalf("indexed poster cid = %q", published.PosterCID)
	}
	if published.RecordCID == "" {
		t.Fatal("record cid not indexed")
	}
}

func TestUploadPipelineRefreshesTokenAndReopensFiles(t *testing.T) {
	stubProbeDuration(t, func(string) int64 { return 0 })
	env := newVideoEnv(t)
	env.seedConversation(t, videoTestConvID, videoTestSpaceURI, "did:plc:alice")

	jobID := "3job"
	if err := env.db.CreateATPUploadJob(storage.ATPUploadJob{
		ID:             jobID,
		ConversationID: videoTestConvID,
		AuthorDID:      "did:plc:alice",
		Status:         "pending",
	}); err != nil {
		t.Fatalf("create job: %v", err)
	}

	inputPath, outputPath, posterPath := env.writeJobFiles(t, jobID)
	videoBytes := []byte("transcoded video bytes")
	restoreTranscode(t, func(in, out, poster string) error {
		if err := os.WriteFile(outputPath, videoBytes, 0o600); err != nil {
			return err
		}
		return os.WriteFile(posterPath, []byte("poster"), 0o600)
	})

	// The stored access token is rejected once.
	env.accounts.staleToken = "stale"

	if err := env.srv.RunUploadJob(jobID, inputPath, outputPath, posterPath); err != nil {
		t.Fatalf("RunUploadJob: %v", err)
	}
	if got := env.accounts.refreshCount(); got != 1 {
		t.Fatalf("refreshes = %d, want 1", got)
	}

	uploads := env.spaces.uploadedBodies(videoMimeType)
	if len(uploads) != 2 {
		t.Fatalf("video uploads = %d, want 2 (rejected then retried)", len(uploads))
	}
	for i, body := range uploads {
		if !bytes.Equal(body, videoBytes) {
			t.Fatalf("upload %d read %d bytes, want the whole file from byte 0", i, len(body))
		}
	}
}

func TestUploadPipelineFailsWhenTranscodeFails(t *testing.T) {
	stubProbeDuration(t, func(string) int64 { return 0 })
	env := newVideoEnv(t)
	env.seedConversation(t, videoTestConvID, videoTestSpaceURI, "did:plc:alice")

	jobID := "3job"
	if err := env.db.CreateATPUploadJob(storage.ATPUploadJob{
		ID:             jobID,
		ConversationID: videoTestConvID,
		AuthorDID:      "did:plc:alice",
		Status:         "pending",
	}); err != nil {
		t.Fatalf("create job: %v", err)
	}

	inputPath, outputPath, posterPath := env.writeJobFiles(t, jobID)
	restoreTranscode(t, func(in, out, poster string) error {
		return errors.New("ffmpeg exploded")
	})

	if err := env.srv.RunUploadJob(jobID, inputPath, outputPath, posterPath); err == nil {
		t.Fatal("RunUploadJob succeeded despite a failed transcode")
	}

	job, err := env.db.GetATPUploadJob(jobID)
	if err != nil {
		t.Fatalf("job row dropped on failure: %v", err)
	}
	if job.Status != "error" {
		t.Fatalf("job status = %q, want error", job.Status)
	}
	if _, err := os.Stat(filepath.Dir(inputPath)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("job dir survived failure: %v", err)
	}
	if got := env.spaces.callOrder(); len(got) != 0 {
		t.Fatalf("upstream was called after a failed transcode: %v", got)
	}
}

func TestUploadPipelineStopsWhenAuthorLeft(t *testing.T) {
	stubProbeDuration(t, func(string) int64 { return 0 })
	env := newVideoEnv(t)
	env.seedConversation(t, videoTestConvID, videoTestSpaceURI, "did:plc:alice")

	jobID := "3job"
	if err := env.db.CreateATPUploadJob(storage.ATPUploadJob{
		ID:             jobID,
		ConversationID: videoTestConvID,
		AuthorDID:      "did:plc:alice",
		Status:         "pending",
	}); err != nil {
		t.Fatalf("create job: %v", err)
	}

	inputPath, outputPath, posterPath := env.writeJobFiles(t, jobID)
	restoreTranscode(t, func(in, out, poster string) error {
		if err := os.WriteFile(outputPath, []byte("video"), 0o600); err != nil {
			return err
		}
		// The author leaves while the upload is being transcoded.
		env.removeMember(t, videoTestConvID, "did:plc:alice")
		return nil
	})

	err := env.srv.RunUploadJob(jobID, inputPath, outputPath, posterPath)
	if !errors.Is(err, errAuthorRemoved) {
		t.Fatalf("RunUploadJob error = %v, want errAuthorRemoved", err)
	}
	for _, call := range env.spaces.callOrder() {
		if call == "create-record" {
			t.Fatal("record was created for a removed author")
		}
	}
	job, err := env.db.GetATPUploadJob(jobID)
	if err != nil {
		t.Fatalf("load job: %v", err)
	}
	if job.Status != "error" {
		t.Fatalf("job status = %q, want error", job.Status)
	}
}

func TestUploadRejectsNonMembersAndCleansUpWhenQueueIsFull(t *testing.T) {
	env := newVideoEnv(t)
	env.seedConversation(t, videoTestConvID, videoTestSpaceURI, "did:plc:alice")
	env.srv.Queue = videos.NewQueue(1, 0, env.db) // never started: Submit always rejects

	rec := httptest.NewRecorder()
	env.srv.uploadVideo(rec, uploadRequest(t, videoTestConvID, "clip.mp4", []byte("clip")), videoTestAlice)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("full queue upload = %d, want 503 (%s)", rec.Code, rec.Body.String())
	}
	var jobs int
	if err := env.db.QueryRow(`SELECT COUNT(*) FROM atp_upload_jobs`).Scan(&jobs); err != nil {
		t.Fatalf("count jobs: %v", err)
	}
	if jobs != 0 {
		t.Fatalf("jobs left behind: %d", jobs)
	}
	entries, err := os.ReadDir(filepath.Join(env.tmpDir, "atp-jobs"))
	if err == nil && len(entries) != 0 {
		t.Fatalf("job dir left behind: %v", entries)
	}

	// A non-member cannot upload at all.
	rec = httptest.NewRecorder()
	env.srv.uploadVideo(rec, uploadRequest(t, videoTestConvID, "clip.mp4", []byte("clip")), videoTestBob)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-member upload = %d, want 403", rec.Code)
	}
}

func TestUploadAcceptsOnTheQueue(t *testing.T) {
	env := newVideoEnv(t)
	env.seedConversation(t, videoTestConvID, videoTestSpaceURI, "did:plc:alice")

	queue := videos.NewQueue(1, 1, env.db)
	submitted := make(chan videos.TranscodeJob, 1)
	queue.RunJob = func(job videos.TranscodeJob) { submitted <- job }
	queue.Start()
	t.Cleanup(queue.Stop)
	env.srv.Queue = queue

	rec := httptest.NewRecorder()
	env.srv.uploadVideo(rec, uploadRequest(t, videoTestConvID, "clip.mp4", []byte("clip body")), videoTestAlice)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("upload = %d, want 202 (%s)", rec.Code, rec.Body.String())
	}

	var body struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if body.ID == "" || body.Status != "pending" {
		t.Fatalf("unexpected response %+v", body)
	}

	job, err := env.db.GetATPUploadJob(body.ID)
	if err != nil {
		t.Fatalf("job row: %v", err)
	}
	if job.Status != "pending" || job.SizeBytes != int64(len("clip body")) || job.AuthorDID != "did:plc:alice" {
		t.Fatalf("unexpected job %+v", job)
	}

	select {
	case queued := <-submitted:
		if queued.VideoID != body.ID {
			t.Fatalf("queued video id = %q, want %q", queued.VideoID, body.ID)
		}
		if filepath.Base(filepath.Dir(queued.InputPath)) != body.ID {
			t.Fatalf("queued input %q is not in the job dir", queued.InputPath)
		}
		if data, err := os.ReadFile(queued.InputPath); err != nil || !bytes.Equal(data, []byte("clip body")) {
			t.Fatalf("queued input = %q, %v", data, err)
		}
		t.Cleanup(func() { os.RemoveAll(filepath.Dir(queued.InputPath)) })
	case <-time.After(2 * time.Second):
		t.Fatal("job was not queued")
	}
}

func TestRecoverJobsFailsStaleJobsAndCleansOnlyTheJobsDir(t *testing.T) {
	env := newVideoEnv(t)
	env.seedConversation(t, videoTestConvID, videoTestSpaceURI, "did:plc:alice")

	for _, status := range []string{"pending", "processing", "publishing"} {
		if err := env.db.CreateATPUploadJob(storage.ATPUploadJob{
			ID:             "job-" + status,
			ConversationID: videoTestConvID,
			AuthorDID:      "did:plc:alice",
			Status:         status,
		}); err != nil {
			t.Fatalf("create job %s: %v", status, err)
		}
	}

	sibling := filepath.Join(env.tmpDir, "keep.txt")
	if err := os.WriteFile(sibling, []byte("keep me"), 0o600); err != nil {
		t.Fatalf("write sibling: %v", err)
	}
	leftover := filepath.Join(env.tmpDir, "atp-jobs", "job-pending")
	if err := os.MkdirAll(leftover, 0o700); err != nil {
		t.Fatalf("create leftover: %v", err)
	}
	if err := os.WriteFile(filepath.Join(leftover, "input.tmp"), []byte("partial"), 0o600); err != nil {
		t.Fatalf("write leftover: %v", err)
	}

	if err := env.srv.RecoverJobs(); err != nil {
		t.Fatalf("RecoverJobs: %v", err)
	}

	for _, status := range []string{"pending", "processing", "publishing"} {
		job, err := env.db.GetATPUploadJob("job-" + status)
		if err != nil {
			t.Fatalf("load job %s: %v", status, err)
		}
		if job.Status != "error" {
			t.Fatalf("job %s status = %q, want error", status, job.Status)
		}
	}
	if _, err := os.Stat(leftover); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("leftover job dir kept: %v", err)
	}
	if _, err := os.Stat(sibling); err != nil {
		t.Fatalf("RecoverJobs touched a file outside atp-jobs: %v", err)
	}
}

func TestDeleteVideoCases(t *testing.T) {
	env := newVideoEnv(t)
	env.seedConversation(t, videoTestConvID, videoTestSpaceURI, "did:plc:alice", "did:plc:bob")

	// Alice's failed job can be deleted.
	ownErrorJob := storage.ATPUploadJob{
		ID: "job-error", ConversationID: videoTestConvID, AuthorDID: "did:plc:alice", Status: "error",
	}
	otherErrorJob := storage.ATPUploadJob{
		ID: "job-other", ConversationID: videoTestConvID, AuthorDID: "did:plc:bob", Status: "error",
	}
	pendingJob := storage.ATPUploadJob{
		ID: "job-pending", ConversationID: videoTestConvID, AuthorDID: "did:plc:alice", Status: "pending",
	}
	for _, job := range []storage.ATPUploadJob{ownErrorJob, otherErrorJob, pendingJob} {
		if err := env.db.CreateATPUploadJob(job); err != nil {
			t.Fatalf("create job %s: %v", job.ID, err)
		}
	}
	jobDir := filepath.Join(env.tmpDir, "atp-jobs", ownErrorJob.ID)
	if err := os.MkdirAll(jobDir, 0o700); err != nil {
		t.Fatalf("create job dir: %v", err)
	}

	if rec := env.delete(t, videoTestAlice, ownErrorJob.ID); rec.Code != http.StatusNoContent {
		t.Fatalf("delete own error job = %d, want 204", rec.Code)
	}
	if _, err := env.db.GetATPUploadJob(ownErrorJob.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("own error job kept: %v", err)
	}
	if _, err := os.Stat(jobDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("own error job dir kept: %v", err)
	}

	if rec := env.delete(t, videoTestAlice, otherErrorJob.ID); rec.Code != http.StatusForbidden {
		t.Fatalf("delete another's job = %d, want 403", rec.Code)
	}
	if rec := env.delete(t, videoTestAlice, pendingJob.ID); rec.Code != http.StatusConflict {
		t.Fatalf("delete pending job = %d, want 409", rec.Code)
	}

	env.seedVideo(t, "video-alice", videoTestConvID, "did:plc:alice", "3a", []byte("alice"))
	env.seedVideo(t, "video-bob", videoTestConvID, "did:plc:bob", "3b", []byte("bob"))

	if rec := env.delete(t, videoTestBob, "video-alice"); rec.Code != http.StatusForbidden {
		t.Fatalf("delete another's published video = %d, want 403", rec.Code)
	}
	if rec := env.delete(t, videoTestAlice, "missing"); rec.Code != http.StatusNotFound {
		t.Fatalf("delete unknown id = %d, want 404", rec.Code)
	}
}

// delete drives the delete handler as the given viewer.
func (e *videoEnv) delete(t *testing.T, viewer Viewer, id string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodDelete, "/api/videos/"+id, nil)
	req.SetPathValue("id", id)
	e.srv.deleteVideo(rec, req, viewer)
	return rec
}

// writeJobFiles creates the private job directory as the upload handler would.
func (e *videoEnv) writeJobFiles(t *testing.T, jobID string) (inputPath, outputPath, posterPath string) {
	t.Helper()
	dir := filepath.Join(e.tmpDir, "atp-jobs", jobID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("create job dir: %v", err)
	}
	inputPath = filepath.Join(dir, "input.tmp")
	if err := os.WriteFile(inputPath, []byte("raw upload"), 0o600); err != nil {
		t.Fatalf("write input: %v", err)
	}
	return inputPath, filepath.Join(dir, jobID+".mp4"), filepath.Join(dir, jobID+".jpg")
}

// restoreTranscode swaps the package-level transcoder for one test.
func restoreTranscode(t *testing.T, fn TranscodeFunc) {
	t.Helper()
	previous := TranscodeFn
	TranscodeFn = fn
	t.Cleanup(func() { TranscodeFn = previous })
}

// uploadRequest builds a multipart upload as the browser sends it.
func uploadRequest(t *testing.T, convID, filename string, content []byte) *http.Request {
	t.Helper()

	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	part, err := writer.CreateFormFile("file", filename)
	if err != nil {
		t.Fatalf("create form file: %v", err)
	}
	if _, err := part.Write(content); err != nil {
		t.Fatalf("write form file: %v", err)
	}
	if err := writer.WriteField("conversation_id", convID); err != nil {
		t.Fatalf("write field: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close multipart writer: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/upload", &buf)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	return req
}

// mustRecordJSON encodes one video record value.
func mustRecordJSON(t *testing.T, cid string, size int, createdAt time.Time) json.RawMessage {
	t.Helper()
	value := VideoRecord{
		Type:      CollectionVideo,
		CreatedAt: createdAt.Format(time.RFC3339),
		Video:     blobRefFor(cid, size, "video/mp4"),
	}
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal record: %v", err)
	}
	return raw
}

// fakeVideoCreds mints credentials or fails on demand.
type fakeVideoCreds struct {
	mu   sync.Mutex
	err  error
	gets int
}

func (c *fakeVideoCreds) Get(ctx context.Context, v Viewer, space string) (spaces.Credential, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gets++
	if c.err != nil {
		return spaces.Credential{}, c.err
	}
	return spaces.Credential{}, nil
}

func (c *fakeVideoCreds) DropSession(string) {}

func (c *fakeVideoCreds) setErr(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.err = err
}

// fakeVideoAccounts serves one account and refreshes its access token once.
type fakeVideoAccounts struct {
	mu         sync.Mutex
	staleToken string
	refreshes  int
}

func (a *fakeVideoAccounts) Account(ctx context.Context, did string) (spaces.Account, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	token := a.staleToken
	if token == "" || a.refreshes > 0 {
		token = "fresh"
	}
	return spaces.Account{DID: did, PDS: "https://pds.test", AccessJWT: token}, nil
}

func (a *fakeVideoAccounts) ForceRefresh(ctx context.Context, did, rejectedAccessJWT string) (spaces.Account, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.refreshes++
	return spaces.Account{DID: did, PDS: "https://pds.test", AccessJWT: "fresh"}, nil
}

func (a *fakeVideoAccounts) refreshCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.refreshes
}

// fakeVideoSpaces is an in-memory SpacesAPI.
type fakeVideoSpaces struct {
	mu sync.Mutex

	records  map[string][]spaces.Record
	listErrs map[string]error
	live     map[string]VideoRecord
	liveErrs map[string]error
	blobs    map[string][]byte

	// pages replaces records for a DID with a scripted ListRecords walk.
	pages map[string][]listPage
	// pageCalls counts ListRecords calls per DID.
	pageCalls map[string]int
	// deleteErrs fails DeleteRecord for one author and record key.
	deleteErrs map[string]error

	fetches    int
	calls      []string
	created    []string
	payloads   []json.RawMessage
	deleted    []string
	uploads    []uploadedBlob
	hookUpload func()
	hookList   func()
}

// listPage is one scripted ListRecords page. A cursor is the decimal index of
// the page it points at, so next is the page the backend should request next.
type listPage struct {
	records []spaces.Record
	next    string
	err     error
}

// uploadedBlob records one UploadBlob call.
type uploadedBlob struct {
	mime string
	body []byte
}

func newFakeVideoSpaces() *fakeVideoSpaces {
	return &fakeVideoSpaces{
		records:    make(map[string][]spaces.Record),
		listErrs:   make(map[string]error),
		live:       make(map[string]VideoRecord),
		liveErrs:   make(map[string]error),
		blobs:      make(map[string][]byte),
		pages:      make(map[string][]listPage),
		pageCalls:  make(map[string]int),
		deleteErrs: make(map[string]error),
	}
}

// setPages scripts one member's whole ListRecords walk.
func (f *fakeVideoSpaces) setPages(did string, pages ...listPage) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pages[did] = pages
}

// setDeleteErr fails DeleteRecord for one author and record key.
func (f *fakeVideoSpaces) setDeleteErr(did, rkey string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleteErrs[did+"\n"+rkey] = err
}

// setListHook runs fn at the start of every ListRecords call.
func (f *fakeVideoSpaces) setListHook(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hookList = fn
}

// deleteCalls returns one entry per DeleteRecord call.
func (f *fakeVideoSpaces) deleteCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.deleted...)
}

// setUploadHook runs fn at the start of every blob upload.
func (f *fakeVideoSpaces) setUploadHook(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hookUpload = fn
}

func (f *fakeVideoSpaces) setBlob(cid string, content []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.blobs[cid] = content
}

func (f *fakeVideoSpaces) setLive(did, rkey string, record VideoRecord) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.live[did+"\n"+rkey] = record
	delete(f.liveErrs, did+"\n"+rkey)
}

func (f *fakeVideoSpaces) setLiveErr(did, rkey string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.liveErrs[did+"\n"+rkey] = err
}

func (f *fakeVideoSpaces) addRecord(did string, record spaces.Record) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.records[did] = append(f.records[did], record)
}

func (f *fakeVideoSpaces) setListErr(did string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err == nil {
		delete(f.listErrs, did)
		return
	}
	f.listErrs[did] = err
}

func (f *fakeVideoSpaces) fetchCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.fetches
}

func (f *fakeVideoSpaces) callOrder() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *fakeVideoSpaces) createdRKey() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.created) == 0 {
		return ""
	}
	return f.created[len(f.created)-1]
}

// createdRecords returns the marshalled payload of every CreateRecord call.
func (f *fakeVideoSpaces) createdRecords() []json.RawMessage {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]json.RawMessage(nil), f.payloads...)
}

func (f *fakeVideoSpaces) uploadedBodies(mimeType string) [][]byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out [][]byte
	for _, upload := range f.uploads {
		if upload.mime == mimeType {
			out = append(out, upload.body)
		}
	}
	return out
}

func (f *fakeVideoSpaces) CreateSpace(ctx context.Context, owner spaces.Account, spaceType string) (string, error) {
	return "at://space", nil
}

func (f *fakeVideoSpaces) PutMember(ctx context.Context, owner spaces.Account, space, did string, read, write bool) error {
	return nil
}

func (f *fakeVideoSpaces) RemoveMember(ctx context.Context, owner spaces.Account, space, did string) error {
	return nil
}

func (f *fakeVideoSpaces) ListMembers(ctx context.Context, owner spaces.Account, space, cursor string) ([]spaces.Member, string, error) {
	return nil, "", nil
}

func (f *fakeVideoSpaces) DeleteSpace(ctx context.Context, owner spaces.Account, space string) error {
	return nil
}

func (f *fakeVideoSpaces) UploadBlob(ctx context.Context, author spaces.Account, mime string, body io.Reader, size int64) (spaces.BlobRef, error) {
	content, err := io.ReadAll(body)
	if err != nil {
		return spaces.BlobRef{}, err
	}

	f.mu.Lock()
	f.uploads = append(f.uploads, uploadedBlob{mime: mime, body: content})
	f.calls = append(f.calls, "upload:"+mime)
	hook := f.hookUpload
	f.mu.Unlock()

	if hook != nil {
		hook()
	}

	if author.AccessJWT == "stale" {
		return spaces.BlobRef{}, spaces.ErrUnauthorized
	}

	cid, err := blobcache.CIDForRaw(bytes.NewReader(content))
	if err != nil {
		return spaces.BlobRef{}, err
	}
	return blobRefFor(cid, len(content), mime), nil
}

func (f *fakeVideoSpaces) CreateRecord(ctx context.Context, author spaces.Account, space, collection, rkey string, record any) (spaces.RecordRef, error) {
	payload, err := json.Marshal(record)
	if err != nil {
		return spaces.RecordRef{}, err
	}

	f.mu.Lock()
	f.calls = append(f.calls, "create-record")
	f.created = append(f.created, rkey)
	f.payloads = append(f.payloads, payload)
	f.mu.Unlock()

	return spaces.RecordRef{
		URI: "at://" + author.DID + "/" + collection + "/" + rkey,
		CID: "bafyrecord-" + rkey,
	}, nil
}

func (f *fakeVideoSpaces) DeleteRecord(ctx context.Context, author spaces.Account, space, collection, rkey string) error {
	f.mu.Lock()
	f.calls = append(f.calls, "delete-record")
	f.deleted = append(f.deleted, author.DID+"|"+space+"|"+collection+"|"+rkey)
	err, hasErr := f.deleteErrs[author.DID+"\n"+rkey]
	f.mu.Unlock()

	if hasErr {
		return err
	}
	if author.AccessJWT == "stale" {
		return spaces.ErrUnauthorized
	}

	f.mu.Lock()
	delete(f.live, author.DID+"\n"+rkey)
	f.mu.Unlock()
	return nil
}

func (f *fakeVideoSpaces) GetSpaceCredential(ctx context.Context, viewer spaces.Account, space string, signer spaces.RequestSigner) (spaces.Credential, error) {
	return spaces.Credential{}, nil
}

func (f *fakeVideoSpaces) GetRecord(ctx context.Context, cred spaces.Credential, repoDID, collection, rkey string, out any) (spaces.RecordRef, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	key := repoDID + "\n" + rkey
	if err, ok := f.liveErrs[key]; ok {
		return spaces.RecordRef{}, err
	}
	record, ok := f.live[key]
	if !ok {
		return spaces.RecordRef{}, &spaces.XRPCError{Status: http.StatusNotFound, Name: "RecordNotFound"}
	}
	raw, err := json.Marshal(record)
	if err != nil {
		return spaces.RecordRef{}, err
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return spaces.RecordRef{}, err
		}
	}
	return spaces.RecordRef{URI: "at://" + repoDID + "/" + collection + "/" + rkey, CID: "bafyrecord-" + rkey}, nil
}

func (f *fakeVideoSpaces) ListRecords(ctx context.Context, cred spaces.Credential, repoDID, collection, cursor string) ([]spaces.Record, string, error) {
	f.mu.Lock()
	hook := f.hookList
	f.mu.Unlock()
	if hook != nil {
		hook()
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	if err, ok := f.listErrs[repoDID]; ok {
		return nil, "", err
	}
	if pages, ok := f.pages[repoDID]; ok {
		index := 0
		if cursor != "" {
			parsed, err := strconv.Atoi(cursor)
			if err != nil || parsed < 0 || parsed >= len(pages) {
				return nil, "", errors.New("unexpected cursor " + cursor)
			}
			index = parsed
		}
		f.pageCalls[repoDID]++
		page := pages[index]
		if page.err != nil {
			return nil, "", page.err
		}
		return page.records, page.next, nil
	}
	if cursor != "" {
		return nil, "", nil
	}
	return f.records[repoDID], "", nil
}

func (f *fakeVideoSpaces) GetBlob(ctx context.Context, cred spaces.Credential, repoDID, cid string) (io.ReadCloser, int64, error) {
	f.mu.Lock()
	f.fetches++
	content, ok := f.blobs[cid]
	f.mu.Unlock()

	if !ok {
		return nil, 0, spaces.ErrNotFound
	}
	return io.NopCloser(bytes.NewReader(content)), int64(len(content)), nil
}

// hasVideo reports whether the index still holds one video row.
func (e *videoEnv) hasVideo(t *testing.T, id string) bool {
	t.Helper()
	_, err := e.db.GetATPVideo(id)
	if errors.Is(err, sql.ErrNoRows) {
		return false
	}
	if err != nil {
		t.Fatalf("load video %s: %v", id, err)
	}
	return true
}

// seedIndexRow indexes one video row without any served blob, which is all the
// prune tests need.
func (e *videoEnv) seedIndexRow(t *testing.T, id, authorDID, rkey string) storage.ATPVideo {
	t.Helper()
	video := storage.ATPVideo{
		ID:             id,
		ConversationID: videoTestConvID,
		AuthorDID:      authorDID,
		RKey:           rkey,
		RecordCID:      "bafyrecord-" + id,
		VideoCID:       "bafyblob-" + rkey,
		VideoSize:      16,
		CreatedAt:      time.Now().UTC(),
	}
	if err := e.db.UpsertATPVideo(video); err != nil {
		t.Fatalf("upsert index row %s: %v", id, err)
	}
	return video
}

// recordPage builds one valid ListRecords page from record keys.
func recordPage(t *testing.T, next string, rkeys ...string) listPage {
	t.Helper()
	records := make([]spaces.Record, 0, len(rkeys))
	for _, rkey := range rkeys {
		content := []byte("bytes for " + rkey)
		records = append(records, spaces.Record{
			Collection: CollectionVideo,
			RKey:       rkey,
			CID:        "bafyrecord-" + rkey,
			Value:      mustRecordJSON(t, cidFor(t, content), len(content), time.Now().UTC()),
		})
	}
	return listPage{records: records, next: next}
}

// listFeed drives GET /api/videos for one conversation.
func (e *videoEnv) listFeed(t *testing.T, viewer Viewer) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/videos?conversation_id="+videoTestConvID, nil)
	e.srv.listVideos(rec, req, viewer)
	return rec
}

func TestDeletePublishedVideoDeletesUpstreamThenLocally(t *testing.T) {
	env := newVideoEnv(t)
	env.seedConversation(t, videoTestConvID, videoTestSpaceURI, "did:plc:alice", "did:plc:bob")
	video := env.seedVideo(t, "video-alice", videoTestConvID, "did:plc:alice", "3a", []byte("alice"))

	rec := env.delete(t, videoTestAlice, video.ID)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete own published video = %d, want 204 (%s)", rec.Code, rec.Body.String())
	}

	calls := env.spaces.deleteCalls()
	want := "did:plc:alice|" + videoTestSpaceURI + "|" + CollectionVideo + "|3a"
	if len(calls) != 1 || calls[0] != want {
		t.Fatalf("DeleteRecord calls = %v, want [%s]", calls, want)
	}
	if env.hasVideo(t, video.ID) {
		t.Fatalf("index row survived a successful delete")
	}
}

func TestDeletePublishedVideoRejectsNonAuthorBeforeUpstream(t *testing.T) {
	env := newVideoEnv(t)
	env.seedConversation(t, videoTestConvID, videoTestSpaceURI, "did:plc:alice", "did:plc:bob")
	video := env.seedVideo(t, "video-alice", videoTestConvID, "did:plc:alice", "3a", []byte("alice"))

	if rec := env.delete(t, videoTestBob, video.ID); rec.Code != http.StatusForbidden {
		t.Fatalf("delete another's published video = %d, want 403", rec.Code)
	}
	if calls := env.spaces.deleteCalls(); len(calls) != 0 {
		t.Fatalf("non-author reached the upstream: %v", calls)
	}
	if !env.hasVideo(t, video.ID) {
		t.Fatalf("non-author delete dropped the index row")
	}
}

func TestDeletePublishedVideoAllowsAuthorWhoLeft(t *testing.T) {
	env := newVideoEnv(t)
	env.seedConversation(t, videoTestConvID, videoTestSpaceURI, "did:plc:alice", "did:plc:bob")
	video := env.seedVideo(t, "video-alice", videoTestConvID, "did:plc:alice", "3a", []byte("alice"))
	env.removeMember(t, videoTestConvID, "did:plc:alice")

	if rec := env.delete(t, videoTestAlice, video.ID); rec.Code != http.StatusNoContent {
		t.Fatalf("former member delete = %d, want 204 (%s)", rec.Code, rec.Body.String())
	}
	if len(env.spaces.deleteCalls()) != 1 {
		t.Fatalf("former member delete skipped the upstream")
	}
	if env.hasVideo(t, video.ID) {
		t.Fatalf("former member delete kept the index row")
	}
}

func TestDeletePublishedVideoIsIdempotentOnTypedRecordNotFound(t *testing.T) {
	env := newVideoEnv(t)
	env.seedConversation(t, videoTestConvID, videoTestSpaceURI, "did:plc:alice")
	video := env.seedVideo(t, "video-alice", videoTestConvID, "did:plc:alice", "3a", []byte("alice"))

	env.spaces.setDeleteErr("did:plc:alice", "3a", &spaces.XRPCError{Status: http.StatusNotFound, Name: "RecordNotFound"})

	rec := env.delete(t, videoTestAlice, video.ID)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete of an already deleted record = %d, want 204 (%s)", rec.Code, rec.Body.String())
	}
	if env.hasVideo(t, video.ID) {
		t.Fatalf("idempotent delete kept the index row")
	}
}

func TestDeletePublishedVideoKeepsRowOnUpstreamFailure(t *testing.T) {
	cases := []struct {
		name   string
		err    error
		status int
	}{
		{"generic 404", &spaces.XRPCError{Status: http.StatusNotFound}, http.StatusNotFound},
		{"space not found", &spaces.XRPCError{Status: http.StatusNotFound, Name: "SpaceNotFound"}, http.StatusNotFound},
		{"record gone under another name", &spaces.XRPCError{Status: http.StatusNotFound, Name: "BlobNotFound"}, http.StatusNotFound},
		{"repo not found", &spaces.XRPCError{Status: http.StatusNotFound, Name: "RepoNotFound"}, http.StatusNotFound},
		{"server error", &spaces.XRPCError{Status: http.StatusInternalServerError, Name: "InternalServerError"}, http.StatusBadGateway},
		{"transport error", errors.New("pds is down"), http.StatusBadGateway},
		{"still unauthorized after refresh", spaces.ErrUnauthorized, http.StatusBadGateway},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newVideoEnv(t)
			env.seedConversation(t, videoTestConvID, videoTestSpaceURI, "did:plc:alice")
			video := env.seedVideo(t, "video-alice", videoTestConvID, "did:plc:alice", "3a", []byte("alice"))
			env.spaces.setDeleteErr("did:plc:alice", "3a", tc.err)

			rec := env.delete(t, videoTestAlice, video.ID)
			if rec.Code != tc.status {
				t.Fatalf("delete with %v = %d, want %d (%s)", tc.err, rec.Code, tc.status, rec.Body.String())
			}
			if !env.hasVideo(t, video.ID) {
				t.Fatalf("upstream failure %v dropped the index row", tc.err)
			}
		})
	}
}

func TestDeletePublishedVideoRefreshesStaleAccount(t *testing.T) {
	env := newVideoEnv(t)
	env.seedConversation(t, videoTestConvID, videoTestSpaceURI, "did:plc:alice")
	video := env.seedVideo(t, "video-alice", videoTestConvID, "did:plc:alice", "3a", []byte("alice"))

	env.accounts.staleToken = "stale"

	rec := env.delete(t, videoTestAlice, video.ID)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete with a stale token = %d, want 204 (%s)", rec.Code, rec.Body.String())
	}
	if got := env.accounts.refreshCount(); got != 1 {
		t.Fatalf("refreshes = %d, want 1", got)
	}
	if calls := env.spaces.deleteCalls(); len(calls) != 2 {
		t.Fatalf("DeleteRecord calls = %d, want 2 (stale then fresh)", len(calls))
	}
	if env.hasVideo(t, video.ID) {
		t.Fatalf("refreshed delete kept the index row")
	}
}

func TestRefreshPrunesRecordsTheRepositoryNoLongerHolds(t *testing.T) {
	env := newVideoEnv(t)
	env.seedConversation(t, videoTestConvID, videoTestSpaceURI, "did:plc:alice")

	kept := env.seedIndexRow(t, "video-keep", "did:plc:alice", "3keep")
	stale := env.seedIndexRow(t, "video-stale", "did:plc:alice", "3stale")
	env.spaces.setPages("did:plc:alice", recordPage(t, "", "3keep"))

	rec := env.listFeed(t, videoTestAlice)
	if rec.Code != http.StatusOK {
		t.Fatalf("list videos = %d (%s)", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("X-Waffle-Partial"); got != "" {
		t.Fatalf("partial header = %q, want none", got)
	}
	if !env.hasVideo(t, kept.ID) {
		t.Fatalf("listed record was pruned")
	}
	if env.hasVideo(t, stale.ID) {
		t.Fatalf("record absent from the repository survived the prune")
	}
}

func TestRefreshRepoNotFoundPrunesEveryIndexedRow(t *testing.T) {
	env := newVideoEnv(t)
	env.seedConversation(t, videoTestConvID, videoTestSpaceURI, "did:plc:alice")

	first := env.seedIndexRow(t, "video-a", "did:plc:alice", "3a")
	second := env.seedIndexRow(t, "video-b", "did:plc:alice", "3b")
	env.spaces.setPages("did:plc:alice", listPage{err: &spaces.XRPCError{Status: http.StatusNotFound, Name: "RepoNotFound"}})

	rec := env.listFeed(t, videoTestAlice)
	if rec.Code != http.StatusOK {
		t.Fatalf("list videos = %d (%s)", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("X-Waffle-Partial"); got != "" {
		t.Fatalf("a missing repository must not mark the feed partial, got %q", got)
	}
	if env.hasVideo(t, first.ID) || env.hasVideo(t, second.ID) {
		t.Fatalf("a missing repository left index rows behind")
	}
}

func TestRefreshPartialScanKeepsIndexRows(t *testing.T) {
	cases := []struct {
		name  string
		pages func(t *testing.T) []listPage
	}{
		{
			name: "revisited cursor",
			pages: func(t *testing.T) []listPage {
				return []listPage{recordPage(t, "1", "3a"), recordPage(t, "1", "3a")}
			},
		},
		{
			name: "later page error",
			pages: func(t *testing.T) []listPage {
				return []listPage{recordPage(t, "1", "3a"), {err: errors.New("pds timeout")}}
			},
		},
		{
			name: "page cap exhausted",
			pages: func(t *testing.T) []listPage {
				pages := make([]listPage, 0, maxFeedPagesPerMember)
				for i := 0; i < maxFeedPagesPerMember; i++ {
					pages = append(pages, recordPage(t, strconv.Itoa(i+1), "3a"))
				}
				return pages
			},
		},
		{
			name: "record without a key",
			pages: func(t *testing.T) []listPage {
				page := recordPage(t, "", "3a")
				page.records = append(page.records, spaces.Record{Collection: CollectionVideo, CID: "bafyrecord-anon"})
				return []listPage{page}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newVideoEnv(t)
			env.seedConversation(t, videoTestConvID, videoTestSpaceURI, "did:plc:alice")

			listed := env.seedIndexRow(t, "video-a", "did:plc:alice", "3a")
			unseen := env.seedIndexRow(t, "video-b", "did:plc:alice", "3b")
			env.spaces.setPages("did:plc:alice", tc.pages(t)...)

			rec := env.listFeed(t, videoTestAlice)
			if rec.Code != http.StatusOK {
				t.Fatalf("list videos = %d (%s)", rec.Code, rec.Body.String())
			}
			if got := rec.Header().Get("X-Waffle-Partial"); got != "1" {
				t.Fatalf("partial header = %q, want 1", got)
			}
			if !env.hasVideo(t, listed.ID) || !env.hasVideo(t, unseen.ID) {
				t.Fatalf("a partial scan pruned index rows")
			}
		})
	}
}

func TestRefreshKeepsRowWhosePayloadIsUnusable(t *testing.T) {
	env := newVideoEnv(t)
	env.seedConversation(t, videoTestConvID, videoTestSpaceURI, "did:plc:alice")

	video := env.seedIndexRow(t, "video-a", "did:plc:alice", "3a")
	env.spaces.setPages("did:plc:alice", listPage{
		records: []spaces.Record{{
			Collection: CollectionVideo,
			RKey:       "3a",
			CID:        "bafyrecord-a",
			Value:      json.RawMessage(`{"video":"not a blob"}`),
		}},
	})

	rec := env.listFeed(t, videoTestAlice)
	if got := rec.Header().Get("X-Waffle-Partial"); got != "" {
		t.Fatalf("partial header = %q, want none", got)
	}
	if !env.hasVideo(t, video.ID) {
		t.Fatalf("a record with an unindexable payload was pruned")
	}
}

func TestRefreshPruneKeepsConcurrentFinalize(t *testing.T) {
	env := newVideoEnv(t)
	env.seedConversation(t, videoTestConvID, videoTestSpaceURI, "did:plc:alice")

	stale := env.seedIndexRow(t, "video-stale", "did:plc:alice", "3stale")
	kept := env.seedIndexRow(t, "video-keep", "did:plc:alice", "3keep")

	// A publish finalizes while the scan is in flight, after the scan's
	// watermark was captured and without appearing in the listed records.
	job := storage.ATPUploadJob{
		ID: "3fresh", ConversationID: videoTestConvID, AuthorDID: "did:plc:alice", Status: "publishing",
	}
	if err := env.db.CreateATPUploadJob(job); err != nil {
		t.Fatalf("create job: %v", err)
	}
	fresh := storage.ATPVideo{
		ID: "video-fresh", ConversationID: videoTestConvID, AuthorDID: "did:plc:alice",
		RKey: "3fresh", RecordCID: "bafyrecord-3fresh", VideoCID: "bafyblob-3fresh", VideoSize: 16,
		CreatedAt: time.Now().UTC(),
	}

	var once sync.Once
	var finalizeErr error
	env.spaces.setListHook(func() {
		once.Do(func() {
			finalizeErr = env.db.FinalizeATPUpload(fresh, job.ID)
		})
	})
	env.spaces.setPages("did:plc:alice", recordPage(t, "", "3keep"))

	rec := env.listFeed(t, videoTestAlice)
	if rec.Code != http.StatusOK {
		t.Fatalf("list videos = %d (%s)", rec.Code, rec.Body.String())
	}
	if finalizeErr != nil {
		t.Fatalf("finalize upload: %v", finalizeErr)
	}
	if env.hasVideo(t, stale.ID) {
		t.Fatalf("a record absent from the repository survived the prune")
	}
	if !env.hasVideo(t, kept.ID) {
		t.Fatalf("a listed record was pruned")
	}
	if !env.hasVideo(t, fresh.ID) {
		t.Fatalf("a finalize committed during the scan was pruned")
	}
	if _, err := env.db.GetATPUploadJob(job.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("finalize left the upload job behind: %v", err)
	}
}

func TestParseFFprobeDuration(t *testing.T) {
	cases := []struct {
		name string
		out  string
		want int64
	}{
		{"fractional seconds", "42.317\n", 42317},
		{"not available", "N/A", 0},
		{"empty", "", 0},
		{"negative", "-1", 0},
		{"infinity", "inf", 0},
		{"not a number", "nan", 0},
		{"signed infinity", "+Inf", 0},
		{"over the cap", "86401", 0},
		{"sub-millisecond", "0.0004", 0},
		{"zero", "0", 0},
		{"whitespace", "  12.5  \n", 12500},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseFFprobeDuration([]byte(tc.out)); got != tc.want {
				t.Fatalf("parseFFprobeDuration(%q) = %d, want %d", tc.out, got, tc.want)
			}
		})
	}
}

func TestVideoRecordUnmarshalMalformedDuration(t *testing.T) {
	cases := map[string]string{
		"string":         `{"$type":"app.waffle.video","createdAt":"2026-01-01T00:00:00Z","video":{"size":1},"durationMs":"abc"}`,
		"float":          `{"$type":"app.waffle.video","createdAt":"2026-01-01T00:00:00Z","video":{"size":1},"durationMs":12.5}`,
		"negative":       `{"$type":"app.waffle.video","createdAt":"2026-01-01T00:00:00Z","video":{"size":1},"durationMs":-5}`,
		"huge":           `{"$type":"app.waffle.video","createdAt":"2026-01-01T00:00:00Z","video":{"size":1},"durationMs":999999999999}`,
		"object":         `{"$type":"app.waffle.video","createdAt":"2026-01-01T00:00:00Z","video":{"size":1},"durationMs":{}}`,
		"array":          `{"$type":"app.waffle.video","createdAt":"2026-01-01T00:00:00Z","video":{"size":1},"durationMs":[]}`,
		"scientific":     `{"$type":"app.waffle.video","createdAt":"2026-01-01T00:00:00Z","video":{"size":1},"durationMs":1e5}`,
		"int64_overflow": `{"$type":"app.waffle.video","createdAt":"2026-01-01T00:00:00Z","video":{"size":1},"durationMs":99999999999999999999}`,
		"null":           `{"$type":"app.waffle.video","createdAt":"2026-01-01T00:00:00Z","video":{"size":1},"durationMs":null}`,
	}

	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			value := VideoRecord{}
			if err := json.Unmarshal([]byte(raw), &value); err != nil {
				t.Fatalf("unmarshal %s: %v", name, err)
			}
			if value.DurationMs != 0 {
				t.Fatalf("DurationMs = %d, want 0", value.DurationMs)
			}
			if value.Type != CollectionVideo || value.Video.Size != 1 {
				t.Fatalf("record fields lost: %+v", value)
			}
		})
	}

	// A well-formed duration survives decoding.
	value := VideoRecord{}
	if err := json.Unmarshal([]byte(`{"durationMs":42000,"video":{"size":1}}`), &value); err != nil {
		t.Fatalf("unmarshal valid duration: %v", err)
	}
	if value.DurationMs != 42000 {
		t.Fatalf("DurationMs = %d, want 42000", value.DurationMs)
	}
}

// stubProbeDuration swaps the package-level duration probe for one test.
func stubProbeDuration(t *testing.T, fn func(string) int64) {
	t.Helper()
	previous := ProbeDurationFn
	ProbeDurationFn = fn
	t.Cleanup(func() { ProbeDurationFn = previous })
}

func TestRunUploadJobDuration(t *testing.T) {
	cases := []struct {
		name       string
		durationMs int64
		wantJSON   bool
	}{
		{"probed duration", 42000, true},
		{"no duration", 0, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newVideoEnv(t)
			env.seedConversation(t, videoTestConvID, videoTestSpaceURI, "did:plc:alice")

			jobID := "3job"
			if err := env.db.CreateATPUploadJob(storage.ATPUploadJob{
				ID: jobID, ConversationID: videoTestConvID, AuthorDID: "did:plc:alice", Status: "pending",
			}); err != nil {
				t.Fatalf("create job: %v", err)
			}

			inputPath, outputPath, posterPath := env.writeJobFiles(t, jobID)
			restoreTranscode(t, func(in, out, poster string) error {
				if err := os.WriteFile(outputPath, []byte("transcoded video"), 0o600); err != nil {
					return err
				}
				return os.WriteFile(posterPath, []byte("poster frame"), 0o600)
			})

			var probedPath string
			stubProbeDuration(t, func(path string) int64 {
				probedPath = path
				return tc.durationMs
			})

			if err := env.srv.RunUploadJob(jobID, inputPath, outputPath, posterPath); err != nil {
				t.Fatalf("RunUploadJob: %v", err)
			}
			if probedPath != outputPath {
				t.Fatalf("probed path = %q, want %q", probedPath, outputPath)
			}

			payloads := env.spaces.createdRecords()
			if len(payloads) != 1 {
				t.Fatalf("created records = %d, want 1", len(payloads))
			}
			if tc.wantJSON {
				var payload struct {
					DurationMs *int64 `json:"durationMs"`
				}
				if err := json.Unmarshal(payloads[0], &payload); err != nil {
					t.Fatalf("decode record payload: %v", err)
				}
				if payload.DurationMs == nil || *payload.DurationMs != tc.durationMs {
					t.Fatalf("record payload durationMs = %v, want %d (%s)", payload.DurationMs, tc.durationMs, payloads[0])
				}
			} else if strings.Contains(string(payloads[0]), "durationMs") {
				t.Fatalf("record payload kept durationMs: %s", payloads[0])
			}

			published, err := env.db.GetATPVideo(videoID(videoTestSpaceURI, "did:plc:alice", jobID))
			if err != nil {
				t.Fatalf("load published video: %v", err)
			}
			if published.DurationMs != tc.durationMs {
				t.Fatalf("indexed DurationMs = %d, want %d", published.DurationMs, tc.durationMs)
			}
		})
	}
}

func TestIndexVideoRecordDuration(t *testing.T) {
	cases := []struct {
		name  string
		field string
		want  int64
	}{
		{"valid", `,"durationMs":5000`, 5000},
		{"negative", `,"durationMs":-5`, 0},
		{"over the cap", `,"durationMs":86400001`, 0},
		{"malformed", `,"durationMs":"abc"`, 0},
		{"zero", `,"durationMs":0`, 0},
		{"missing", ``, 0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newVideoEnv(t)
			env.seedConversation(t, videoTestConvID, videoTestSpaceURI, "did:plc:alice")

			conv, err := env.db.GetATPConversation(videoTestConvID)
			if err != nil {
				t.Fatalf("load conversation: %v", err)
			}
			member := storage.ATPMember{ConversationID: videoTestConvID, DID: "did:plc:alice", Handle: "alice.test"}

			content := []byte("alice bytes")
			cid := cidFor(t, content)
			raw := `{"$type":"app.waffle.video","createdAt":"2026-01-01T00:00:00Z",` +
				`"video":{"$type":"blob","ref":{"$link":"` + cid + `"},"mimeType":"video/mp4","size":` +
				strconv.Itoa(len(content)) + `}` + tc.field + `}`

			env.srv.indexVideoRecord(conv, member, spaces.Record{
				Collection: CollectionVideo,
				RKey:       "3a",
				CID:        "bafyrecord-3a",
				Value:      json.RawMessage(raw),
			})

			indexed, err := env.db.GetATPVideo(videoID(videoTestSpaceURI, "did:plc:alice", "3a"))
			if err != nil {
				t.Fatalf("load indexed video: %v", err)
			}
			if indexed.DurationMs != tc.want {
				t.Fatalf("indexed DurationMs = %d, want %d", indexed.DurationMs, tc.want)
			}
		})
	}
}

func TestListVideosIncludesDurationMs(t *testing.T) {
	env := newVideoEnv(t)
	env.seedConversation(t, videoTestConvID, videoTestSpaceURI, "did:plc:alice")

	content := []byte("alice bytes")
	cid := cidFor(t, content)
	env.spaces.setPages("did:plc:alice", listPage{records: []spaces.Record{{
		Collection: CollectionVideo,
		RKey:       "3a",
		CID:        "bafyrecord-3a",
		Value: json.RawMessage(`{"$type":"app.waffle.video","createdAt":"2026-01-01T00:00:00Z",` +
			`"video":{"$type":"blob","ref":{"$link":"` + cid + `"},"mimeType":"video/mp4","size":` +
			strconv.Itoa(len(content)) + `},"durationMs":42000}`),
	}}})

	rec := env.listFeed(t, videoTestAlice)
	if rec.Code != http.StatusOK {
		t.Fatalf("list videos = %d (%s)", rec.Code, rec.Body.String())
	}

	var items []struct {
		Status     string `json:"status"`
		DurationMs int64  `json:"duration_ms"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &items); err != nil {
		t.Fatalf("decode feed: %v", err)
	}
	if len(items) != 1 || items[0].Status != "ready" {
		t.Fatalf("feed = %+v, want one ready video", items)
	}
	if items[0].DurationMs != 42000 {
		t.Fatalf("feed duration_ms = %d, want 42000", items[0].DurationMs)
	}
}

// countingBody records how many request body bytes the handler consumed.
type countingBody struct {
	r io.Reader
	n int64
}

func (c *countingBody) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// orderedUploadRequest builds an upload request whose parts appear in the given
// order: a file part for every non-empty filename, a conversation_id field when
// convID is non-empty.
func orderedUploadRequest(t *testing.T, convIDFirst bool, convID string) (*http.Request, *countingBody, []byte) {
	t.Helper()

	payload := bytes.Repeat([]byte("w"), 1<<20)
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	writeFile := func() {
		part, err := writer.CreateFormFile("file", "clip.mp4")
		if err != nil {
			t.Fatalf("create form file: %v", err)
		}
		if _, err := part.Write(payload); err != nil {
			t.Fatalf("write form file: %v", err)
		}
	}
	writeConv := func() {
		if err := writer.WriteField("conversation_id", convID); err != nil {
			t.Fatalf("write field: %v", err)
		}
	}
	if convIDFirst {
		writeConv()
		writeFile()
	} else {
		writeFile()
		writeConv()
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close multipart writer: %v", err)
	}

	body := &countingBody{r: bytes.NewReader(buf.Bytes())}
	req := httptest.NewRequest(http.MethodPost, "/api/upload", body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	return req, body, payload
}

func TestFeedURLsCarryContentCID(t *testing.T) {
	env := newVideoEnv(t)
	env.seedConversation(t, videoTestConvID, videoTestSpaceURI, "did:plc:alice")

	videoCID := cidFor(t, []byte("published video bytes"))
	posterCID := cidFor(t, []byte("poster bytes"))
	if err := env.db.UpsertATPVideo(storage.ATPVideo{
		ID:             "video-1",
		ConversationID: videoTestConvID,
		AuthorDID:      "did:plc:alice",
		RKey:           "3abc",
		RecordCID:      "bafyrecord",
		VideoCID:       videoCID,
		VideoSize:      21,
		PosterCID:      posterCID,
		PosterSize:     12,
		CreatedAt:      time.Now().UTC(),
	}); err != nil {
		t.Fatalf("upsert video: %v", err)
	}

	items, err := env.srv.feedItems(videoTestConvID)
	if err != nil {
		t.Fatalf("feedItems: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("feed has %d items, want 1", len(items))
	}
	if want := "/api/videos/video-1/stream?v=" + videoCID; items[0].StreamURL != want {
		t.Fatalf("stream URL = %q, want %q", items[0].StreamURL, want)
	}
	if want := "/api/videos/video-1/poster?v=" + posterCID; items[0].PosterURL != want {
		t.Fatalf("poster URL = %q, want %q", items[0].PosterURL, want)
	}
}

func TestUploadRejectsNonMemberBeforeReadingFile(t *testing.T) {
	env := newVideoEnv(t)
	env.seedConversation(t, videoTestConvID, videoTestSpaceURI, "did:plc:alice")

	queue := videos.NewQueue(1, 1, env.db)
	queue.RunJob = func(videos.TranscodeJob) {}
	queue.Start()
	t.Cleanup(queue.Stop)
	env.srv.Queue = queue

	req, body, payload := orderedUploadRequest(t, true, videoTestConvID)
	rec := httptest.NewRecorder()
	env.srv.uploadVideo(rec, req, videoTestBob)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-member upload = %d, want 403 (%s)", rec.Code, rec.Body.String())
	}
	if body.n > int64(len(payload)/2) {
		t.Fatalf("handler read %d body bytes; the file part was drained before rejection", body.n)
	}
	if entries, err := os.ReadDir(filepath.Join(env.tmpDir, "atp-jobs")); err == nil && len(entries) != 0 {
		t.Fatalf("job dirs left behind after rejection: %v", entries)
	}
}

func TestUploadFileBeforeConversationIDWorks(t *testing.T) {
	env := newVideoEnv(t)
	env.seedConversation(t, videoTestConvID, videoTestSpaceURI, "did:plc:alice")

	queue := videos.NewQueue(1, 1, env.db)
	submitted := make(chan videos.TranscodeJob, 1)
	queue.RunJob = func(job videos.TranscodeJob) { submitted <- job }
	queue.Start()
	t.Cleanup(queue.Stop)
	env.srv.Queue = queue

	req, _, _ := orderedUploadRequest(t, false, videoTestConvID)
	rec := httptest.NewRecorder()
	env.srv.uploadVideo(rec, req, videoTestAlice)

	if rec.Code != http.StatusAccepted {
		t.Fatalf("file-first upload = %d, want 202 (%s)", rec.Code, rec.Body.String())
	}

	select {
	case queued := <-submitted:
		data, err := os.ReadFile(queued.InputPath)
		if err != nil {
			t.Fatalf("read queued input: %v", err)
		}
		if len(data) != 1<<20 {
			t.Fatalf("queued input = %d bytes, want %d", len(data), 1<<20)
		}
		t.Cleanup(func() { os.RemoveAll(filepath.Dir(queued.InputPath)) })
	case <-time.After(2 * time.Second):
		t.Fatal("job was not queued")
	}

	// A non-member with file-first must leave no job dir behind either.
	env.seedConversation(t, "conv-2", videoTestSpaceURI+"-2", "did:plc:alice")
	req, _, _ = orderedUploadRequest(t, false, "conv-2")
	rec = httptest.NewRecorder()
	env.srv.uploadVideo(rec, req, videoTestBob)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("file-first non-member upload = %d, want 403", rec.Code)
	}
}

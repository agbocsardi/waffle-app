package videos_test

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
	"waffle-app/internal/auth"
	"waffle-app/internal/storage"
	"waffle-app/internal/videos"
)

func setupTest(t *testing.T) (*storage.DB, *auth.Store, *videos.Queue, *videos.RateLimiter, *videos.Quota, string) {
	t.Helper()

	f, err := os.CreateTemp("", "waffle_test_*.db")
	if err != nil {
		t.Fatalf("create temp db: %v", err)
	}
	f.Close()
	t.Cleanup(func() { os.Remove(f.Name()) })

	db, err := storage.New(f.Name())
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { db.Close() })

	dir := t.TempDir()
	sessions, err := auth.NewStore(db.DB)
	if err != nil {
		t.Fatalf("create session store: %v", err)
	}
	queue := videos.NewQueue(2, 10, db)
	queue.Start()
	t.Cleanup(queue.Stop)

	rateLimiter := videos.NewRateLimiter(100, time.Hour)
	quota := videos.NewQuota(db, 1<<30) // 1 GB

	return db, sessions, queue, rateLimiter, quota, dir
}

func authenticatedRequest(t *testing.T, sessions *auth.Store, method, target string, body *bytes.Buffer, contentType string) *http.Request {
	t.Helper()
	var req *http.Request
	var err error
	if body != nil {
		req, err = http.NewRequest(method, target, body)
	} else {
		req, err = http.NewRequest(method, target, nil)
	}
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}

	token, err := sessions.Create("alice")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	req.AddCookie(&http.Cookie{Name: "waffle_session", Value: token})
	return req
}

func TestUpload_UnsupportedFileType(t *testing.T) {
	db, sessions, queue, rateLimiter, quota, dir := setupTest(t)

	if err := db.CreateConversation("conv-1", "invite-abc", "Test"); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if err := db.AddMember("conv-1", "alice"); err != nil {
		t.Fatalf("AddMember: %v", err)
	}

	body := &bytes.Buffer{}
	writer := multipart.NewWriter(body)
	writer.WriteField("conversation_id", "conv-1")
	part, _ := writer.CreateFormFile("file", "test.exe")
	part.Write([]byte("fake content"))
	writer.Close()

	req := authenticatedRequest(t, sessions, "POST", "/api/upload", body, writer.FormDataContentType())
	rr := httptest.NewRecorder()

	h := videos.NewHandler(db, sessions, queue, rateLimiter, quota, dir)
	h.Upload(rr, req)

	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestUpload_RateLimitExceeded(t *testing.T) {
	db, sessions, queue, _, quota, dir := setupTest(t)

	if err := db.CreateConversation("conv-1", "invite-abc", "Test"); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if err := db.AddMember("conv-1", "alice"); err != nil {
		t.Fatalf("AddMember: %v", err)
	}

	strictLimiter := videos.NewRateLimiter(1, time.Hour)
	strictLimiter.Allow("alice") // consume the single allowed upload

	body := &bytes.Buffer{}
	writer := multipart.NewWriter(body)
	writer.WriteField("conversation_id", "conv-1")
	part, _ := writer.CreateFormFile("file", "test.mp4")
	part.Write([]byte("fake content"))
	writer.Close()

	req := authenticatedRequest(t, sessions, "POST", "/api/upload", body, writer.FormDataContentType())
	rr := httptest.NewRecorder()

	h := videos.NewHandler(db, sessions, queue, strictLimiter, quota, dir)
	h.Upload(rr, req)

	if rr.Code != http.StatusTooManyRequests {
		t.Errorf("expected 429, got %d", rr.Code)
	}
}

func TestUpload_QuotaExceeded(t *testing.T) {
	db, sessions, queue, rateLimiter, _, dir := setupTest(t)

	if err := db.CreateConversation("conv-1", "invite-abc", "Test"); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if err := db.AddMember("conv-1", "alice"); err != nil {
		t.Fatalf("AddMember: %v", err)
	}

	strictQuota := videos.NewQuota(db, 1) // 1 byte limit

	body := &bytes.Buffer{}
	writer := multipart.NewWriter(body)
	writer.WriteField("conversation_id", "conv-1")
	part, _ := writer.CreateFormFile("file", "test.mp4")
	part.Write([]byte("fake content"))
	writer.Close()

	req := authenticatedRequest(t, sessions, "POST", "/api/upload", body, writer.FormDataContentType())
	rr := httptest.NewRecorder()

	h := videos.NewHandler(db, sessions, queue, rateLimiter, strictQuota, dir)
	h.Upload(rr, req)

	if rr.Code != http.StatusInsufficientStorage {
		t.Errorf("expected 507, got %d", rr.Code)
	}
}

func TestUpload_NonMemberForbidden(t *testing.T) {
	db, sessions, queue, rateLimiter, quota, dir := setupTest(t)

	if err := db.CreateConversation("conv-1", "invite-abc", "Test"); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	// Alice is NOT added as a member

	body := &bytes.Buffer{}
	writer := multipart.NewWriter(body)
	writer.WriteField("conversation_id", "conv-1")
	part, _ := writer.CreateFormFile("file", "test.mp4")
	part.Write([]byte("fake content"))
	writer.Close()

	req := authenticatedRequest(t, sessions, "POST", "/api/upload", body, writer.FormDataContentType())
	rr := httptest.NewRecorder()

	h := videos.NewHandler(db, sessions, queue, rateLimiter, quota, dir)
	h.Upload(rr, req)

	if rr.Code != http.StatusForbidden {
		t.Errorf("expected 403, got %d", rr.Code)
	}
}

func TestUpload_MissingConversationID(t *testing.T) {
	db, sessions, queue, rateLimiter, quota, dir := setupTest(t)

	body := &bytes.Buffer{}
	writer := multipart.NewWriter(body)
	part, _ := writer.CreateFormFile("file", "test.mp4")
	part.Write([]byte("fake content"))
	writer.Close()

	req := authenticatedRequest(t, sessions, "POST", "/api/upload", body, writer.FormDataContentType())
	rr := httptest.NewRecorder()

	h := videos.NewHandler(db, sessions, queue, rateLimiter, quota, dir)
	h.Upload(rr, req)

	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestUpload_Unauthenticated(t *testing.T) {
	db, sessions, queue, rateLimiter, quota, dir := setupTest(t)

	req, _ := http.NewRequest("POST", "/api/upload", nil)
	rr := httptest.NewRecorder()

	h := videos.NewHandler(db, sessions, queue, rateLimiter, quota, dir)
	h.Upload(rr, req)

	if rr.Code != http.StatusUnauthorized {
		t.Errorf("expected 401, got %d", rr.Code)
	}
}

func TestUpload_AcceptedAndOriginalSaved(t *testing.T) {
	db, sessions, queue, rateLimiter, quota, dir := setupTest(t)

	if err := db.CreateConversation("conv-1", "invite-abc", "Test"); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if err := db.AddMember("conv-1", "alice"); err != nil {
		t.Fatalf("AddMember: %v", err)
	}

	body := &bytes.Buffer{}
	writer := multipart.NewWriter(body)
	writer.WriteField("conversation_id", "conv-1")
	part, _ := writer.CreateFormFile("file", "test.mp4")
	part.Write([]byte("fake video content"))
	writer.Close()

	req := authenticatedRequest(t, sessions, "POST", "/api/upload", body, writer.FormDataContentType())
	rr := httptest.NewRecorder()

	h := videos.NewHandler(db, sessions, queue, rateLimiter, quota, dir)
	h.Upload(rr, req)

	if rr.Code != http.StatusAccepted {
		t.Errorf("expected 202, got %d: %s", rr.Code, rr.Body.String())
	}

	var resp map[string]string
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp["video_id"] == "" {
		t.Error("expected video_id in response")
	}
	if resp["status"] != "pending" {
		t.Errorf("expected status 'pending', got %q", resp["status"])
	}

	// Check original file was saved to disk
	convDir := filepath.Join(dir, "conv-1")
	entries, err := os.ReadDir(convDir)
	if err != nil {
		t.Fatalf("read conv dir: %v", err)
	}
	found := false
	for _, e := range entries {
		if len(e.Name()) > 0 {
			found = true
		}
	}
	if !found {
		t.Error("expected original file to be saved in conversation directory")
	}
}

func TestList_Unauthenticated(t *testing.T) {
	db, sessions, queue, rateLimiter, quota, dir := setupTest(t)

	req, _ := http.NewRequest("GET", "/api/videos?conversation_id=conv-1", nil)
	rr := httptest.NewRecorder()

	h := videos.NewHandler(db, sessions, queue, rateLimiter, quota, dir)
	h.List(rr, req)

	if rr.Code != http.StatusUnauthorized {
		t.Errorf("expected 401, got %d", rr.Code)
	}
}

func TestList_NonMemberForbidden(t *testing.T) {
	db, sessions, queue, rateLimiter, quota, dir := setupTest(t)

	if err := db.CreateConversation("conv-1", "invite-abc", "Test"); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	// alice is NOT a member

	req := authenticatedRequest(t, sessions, "GET", "/api/videos?conversation_id=conv-1", nil, "")
	rr := httptest.NewRecorder()

	h := videos.NewHandler(db, sessions, queue, rateLimiter, quota, dir)
	h.List(rr, req)

	if rr.Code != http.StatusForbidden {
		t.Errorf("expected 403, got %d", rr.Code)
	}
}

func TestList_IncludesStreamURLForReadyVideos(t *testing.T) {
	db, sessions, queue, rateLimiter, quota, dir := setupTest(t)

	if err := db.CreateConversation("conv-1", "invite-abc", "Test"); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if err := db.AddMember("conv-1", "alice"); err != nil {
		t.Fatalf("AddMember: %v", err)
	}
	if err := db.CreateVideo("vid-1", "conv-1", "alice", filepath.Join(dir, "vid-1.mp4"), 0); err != nil {
		t.Fatalf("CreateVideo: %v", err)
	}
	if err := db.UpdateVideoStatus("vid-1", "ready"); err != nil {
		t.Fatalf("UpdateVideoStatus: %v", err)
	}

	req := authenticatedRequest(t, sessions, "GET", "/api/videos?conversation_id=conv-1", nil, "")
	rr := httptest.NewRecorder()

	h := videos.NewHandler(db, sessions, queue, rateLimiter, quota, dir)
	h.List(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rr.Code, rr.Body.String())
	}

	var resp []struct {
		StreamURL string `json:"stream_url"`
	}
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(resp) != 1 || resp[0].StreamURL != "/api/videos/vid-1/stream" {
		t.Fatalf("unexpected stream URL response: %+v", resp)
	}
}

func TestStream_ReadyVideoSupportsRanges(t *testing.T) {
	db, sessions, queue, rateLimiter, quota, dir := setupTest(t)

	if err := db.CreateConversation("conv-1", "invite-abc", "Test"); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if err := db.AddMember("conv-1", "alice"); err != nil {
		t.Fatalf("AddMember: %v", err)
	}
	videoPath := filepath.Join(dir, "vid-1.mp4")
	if err := os.WriteFile(videoPath, []byte("fake video content"), 0644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if err := db.CreateVideo("vid-1", "conv-1", "alice", videoPath, 0); err != nil {
		t.Fatalf("CreateVideo: %v", err)
	}
	if err := db.UpdateVideoStatus("vid-1", "ready"); err != nil {
		t.Fatalf("UpdateVideoStatus: %v", err)
	}

	req := authenticatedRequest(t, sessions, "GET", "/api/videos/vid-1/stream", nil, "")
	req.SetPathValue("id", "vid-1")
	req.Header.Set("Range", "bytes=0-3")
	rr := httptest.NewRecorder()

	h := videos.NewHandler(db, sessions, queue, rateLimiter, quota, dir)
	h.Stream(rr, req)

	if rr.Code != http.StatusPartialContent {
		t.Fatalf("expected 206, got %d: %s", rr.Code, rr.Body.String())
	}
	if rr.Body.String() != "fake" {
		t.Fatalf("expected range body fake, got %q", rr.Body.String())
	}
}

func TestStream_NonMemberForbidden(t *testing.T) {
	db, sessions, queue, rateLimiter, quota, dir := setupTest(t)

	if err := db.CreateConversation("conv-1", "invite-abc", "Test"); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	videoPath := filepath.Join(dir, "vid-1.mp4")
	if err := os.WriteFile(videoPath, []byte("fake video content"), 0644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if err := db.CreateVideo("vid-1", "conv-1", "bob", videoPath, 0); err != nil {
		t.Fatalf("CreateVideo: %v", err)
	}
	if err := db.UpdateVideoStatus("vid-1", "ready"); err != nil {
		t.Fatalf("UpdateVideoStatus: %v", err)
	}

	req := authenticatedRequest(t, sessions, "GET", "/api/videos/vid-1/stream", nil, "")
	req.SetPathValue("id", "vid-1")
	rr := httptest.NewRecorder()

	h := videos.NewHandler(db, sessions, queue, rateLimiter, quota, dir)
	h.Stream(rr, req)

	if rr.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", rr.Code)
	}
}

func TestStream_PendingVideoNotReady(t *testing.T) {
	db, sessions, queue, rateLimiter, quota, dir := setupTest(t)

	if err := db.CreateConversation("conv-1", "invite-abc", "Test"); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if err := db.AddMember("conv-1", "alice"); err != nil {
		t.Fatalf("AddMember: %v", err)
	}
	if err := db.CreateVideo("vid-1", "conv-1", "alice", filepath.Join(dir, "vid-1.mp4"), 0); err != nil {
		t.Fatalf("CreateVideo: %v", err)
	}

	req := authenticatedRequest(t, sessions, "GET", "/api/videos/vid-1/stream", nil, "")
	req.SetPathValue("id", "vid-1")
	rr := httptest.NewRecorder()

	h := videos.NewHandler(db, sessions, queue, rateLimiter, quota, dir)
	h.Stream(rr, req)

	if rr.Code != http.StatusConflict {
		t.Fatalf("expected 409, got %d", rr.Code)
	}
}

func TestDelete_RequiresAuthentication(t *testing.T) {
	db, sessions, queue, rateLimiter, quota, dir := setupTest(t)

	req, _ := http.NewRequest("DELETE", "/api/videos/vid-1", nil)
	req.SetPathValue("id", "vid-1")
	rr := httptest.NewRecorder()

	h := videos.NewHandler(db, sessions, queue, rateLimiter, quota, dir)
	h.Delete(rr, req)

	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rr.Code)
	}
}

func TestDelete_RequiresMembership(t *testing.T) {
	db, sessions, queue, rateLimiter, quota, dir := setupTest(t)

	if err := db.CreateConversation("conv-1", "invite-abc", "Test"); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if err := db.AddMember("conv-1", "bob"); err != nil {
		t.Fatalf("AddMember bob: %v", err)
	}
	if err := db.CreateVideo("vid-1", "conv-1", "bob", filepath.Join(dir, "vid-1.mp4"), 0); err != nil {
		t.Fatalf("CreateVideo: %v", err)
	}

	req := authenticatedRequest(t, sessions, "DELETE", "/api/videos/vid-1", nil, "")
	req.SetPathValue("id", "vid-1")
	rr := httptest.NewRecorder()

	h := videos.NewHandler(db, sessions, queue, rateLimiter, quota, dir)
	h.Delete(rr, req)

	if rr.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", rr.Code)
	}
}

func TestDelete_OnlyUploaderCanDelete(t *testing.T) {
	db, sessions, queue, rateLimiter, quota, dir := setupTest(t)

	if err := db.CreateConversation("conv-1", "invite-abc", "Test"); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if err := db.AddMember("conv-1", "alice"); err != nil {
		t.Fatalf("AddMember alice: %v", err)
	}
	if err := db.AddMember("conv-1", "bob"); err != nil {
		t.Fatalf("AddMember bob: %v", err)
	}
	if err := db.CreateVideo("vid-1", "conv-1", "bob", filepath.Join(dir, "vid-1.mp4"), 0); err != nil {
		t.Fatalf("CreateVideo: %v", err)
	}

	req := authenticatedRequest(t, sessions, "DELETE", "/api/videos/vid-1", nil, "")
	req.SetPathValue("id", "vid-1")
	rr := httptest.NewRecorder()

	h := videos.NewHandler(db, sessions, queue, rateLimiter, quota, dir)
	h.Delete(rr, req)

	if rr.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", rr.Code)
	}
}

func TestDelete_DeletesVideoFileAndRecord(t *testing.T) {
	db, sessions, queue, rateLimiter, quota, dir := setupTest(t)

	if err := db.CreateConversation("conv-1", "invite-abc", "Test"); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if err := db.AddMember("conv-1", "alice"); err != nil {
		t.Fatalf("AddMember alice: %v", err)
	}

	path := filepath.Join(dir, "vid-1.mp4")
	if err := os.WriteFile(path, []byte("fake video"), 0o644); err != nil {
		t.Fatalf("write video file: %v", err)
	}
	if err := db.CreateVideo("vid-1", "conv-1", "alice", path, 0); err != nil {
		t.Fatalf("CreateVideo: %v", err)
	}

	req := authenticatedRequest(t, sessions, "DELETE", "/api/videos/vid-1", nil, "")
	req.SetPathValue("id", "vid-1")
	rr := httptest.NewRecorder()

	h := videos.NewHandler(db, sessions, queue, rateLimiter, quota, dir)
	h.Delete(rr, req)

	if rr.Code != http.StatusNoContent {
		t.Fatalf("expected 204, got %d: %s", rr.Code, rr.Body.String())
	}

	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("expected video file to be deleted")
	}

	video, err := db.GetVideoByID("vid-1")
	if err != nil {
		t.Fatalf("GetVideoByID: %v", err)
	}
	if video != nil {
		t.Fatalf("expected video record to be deleted, got %+v", video)
	}
}

func TestPoster_NonMemberForbidden(t *testing.T) {
	db, sessions, queue, rateLimiter, quota, dir := setupTest(t)

	if err := db.CreateConversation("conv-1", "invite-abc", "Test"); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if err := db.CreateVideo("vid-1", "conv-1", "bob", filepath.Join(dir, "vid-1.mp4"), 0); err != nil {
		t.Fatalf("CreateVideo: %v", err)
	}

	req := authenticatedRequest(t, sessions, "GET", "/api/videos/vid-1/poster", nil, "")
	req.SetPathValue("id", "vid-1")
	rr := httptest.NewRecorder()

	h := videos.NewHandler(db, sessions, queue, rateLimiter, quota, dir)
	h.Poster(rr, req)

	if rr.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", rr.Code)
	}
}

func TestPoster_PendingVideoNotReady(t *testing.T) {
	db, sessions, queue, rateLimiter, quota, dir := setupTest(t)

	if err := db.CreateConversation("conv-1", "invite-abc", "Test"); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if err := db.AddMember("conv-1", "alice"); err != nil {
		t.Fatalf("AddMember alice: %v", err)
	}
	if err := db.CreateVideo("vid-1", "conv-1", "alice", filepath.Join(dir, "vid-1.mp4"), 0); err != nil {
		t.Fatalf("CreateVideo: %v", err)
	}

	req := authenticatedRequest(t, sessions, "GET", "/api/videos/vid-1/poster", nil, "")
	req.SetPathValue("id", "vid-1")
	rr := httptest.NewRecorder()

	h := videos.NewHandler(db, sessions, queue, rateLimiter, quota, dir)
	h.Poster(rr, req)

	if rr.Code != http.StatusConflict {
		t.Fatalf("expected 409, got %d", rr.Code)
	}
}

func TestPoster_ServesImageWhenReady(t *testing.T) {
	db, sessions, queue, rateLimiter, quota, dir := setupTest(t)

	if err := db.CreateConversation("conv-1", "invite-abc", "Test"); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if err := db.AddMember("conv-1", "alice"); err != nil {
		t.Fatalf("AddMember alice: %v", err)
	}
	posterPath := filepath.Join(dir, "vid-1.jpg")
	if err := os.WriteFile(posterPath, []byte("fake jpeg"), 0o644); err != nil {
		t.Fatalf("write poster file: %v", err)
	}
	if err := db.CreateVideo("vid-1", "conv-1", "alice", filepath.Join(dir, "vid-1.mp4"), 0); err != nil {
		t.Fatalf("CreateVideo: %v", err)
	}
	if err := db.UpdateVideoStatus("vid-1", "ready"); err != nil {
		t.Fatalf("UpdateVideoStatus: %v", err)
	}

	req := authenticatedRequest(t, sessions, "GET", "/api/videos/vid-1/poster", nil, "")
	req.SetPathValue("id", "vid-1")
	rr := httptest.NewRecorder()

	h := videos.NewHandler(db, sessions, queue, rateLimiter, quota, dir)
	h.Poster(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rr.Code, rr.Body.String())
	}
	if ct := rr.Header().Get("Content-Type"); ct != "image/jpeg" {
		t.Fatalf("expected image/jpeg content type, got %q", ct)
	}
	if rr.Body.String() != "fake jpeg" {
		t.Fatalf("unexpected poster body: %q", rr.Body.String())
	}
}

func TestPoster_MissingFileIs404(t *testing.T) {
	db, sessions, queue, rateLimiter, quota, dir := setupTest(t)

	if err := db.CreateConversation("conv-1", "invite-abc", "Test"); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if err := db.AddMember("conv-1", "alice"); err != nil {
		t.Fatalf("AddMember alice: %v", err)
	}
	if err := db.CreateVideo("vid-1", "conv-1", "alice", filepath.Join(dir, "vid-1.mp4"), 0); err != nil {
		t.Fatalf("CreateVideo: %v", err)
	}
	if err := db.UpdateVideoStatus("vid-1", "ready"); err != nil {
		t.Fatalf("UpdateVideoStatus: %v", err)
	}

	req := authenticatedRequest(t, sessions, "GET", "/api/videos/vid-1/poster", nil, "")
	req.SetPathValue("id", "vid-1")
	rr := httptest.NewRecorder()

	h := videos.NewHandler(db, sessions, queue, rateLimiter, quota, dir)
	h.Poster(rr, req)

	if rr.Code != http.StatusNotFound {
		t.Fatalf("expected 404 when poster is absent, got %d", rr.Code)
	}
}

func TestList_IncludesPosterURLForReadyVideos(t *testing.T) {
	db, sessions, queue, rateLimiter, quota, dir := setupTest(t)

	if err := db.CreateConversation("conv-1", "invite-abc", "Test"); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if err := db.AddMember("conv-1", "alice"); err != nil {
		t.Fatalf("AddMember alice: %v", err)
	}
	if err := db.CreateVideo("vid-1", "conv-1", "alice", filepath.Join(dir, "vid-1.mp4"), 0); err != nil {
		t.Fatalf("CreateVideo: %v", err)
	}
	if err := db.UpdateVideoStatus("vid-1", "ready"); err != nil {
		t.Fatalf("UpdateVideoStatus: %v", err)
	}

	req := authenticatedRequest(t, sessions, "GET", "/api/videos?conversation_id=conv-1", nil, "")
	rr := httptest.NewRecorder()

	h := videos.NewHandler(db, sessions, queue, rateLimiter, quota, dir)
	h.List(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rr.Code, rr.Body.String())
	}

	var resp []struct {
		PosterURL string `json:"poster_url"`
		StreamURL string `json:"stream_url"`
	}
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(resp) != 1 || resp[0].PosterURL != "/api/videos/vid-1/poster" {
		t.Fatalf("unexpected poster URL response: %+v", resp)
	}
}

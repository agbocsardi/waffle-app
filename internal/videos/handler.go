package videos

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
	"waffle-app/internal/auth"
	"waffle-app/internal/storage"
)

const (
	maxUploadSize = 500 << 20 // 500 MB
)

var allowedExtensions = map[string]bool{
	".mp4": true,
	".mov": true,
	".avi": true,
	".mkv": true,
}

type Handler struct {
	DB          *storage.DB
	Sessions    *auth.Store
	Queue       *Queue
	RateLimiter *RateLimiter
	Quota       *Quota
	VideosDir   string
}

func NewHandler(db *storage.DB, sessions *auth.Store, queue *Queue, rateLimiter *RateLimiter, quota *Quota, videosDir string) *Handler {
	return &Handler{
		DB:          db,
		Sessions:    sessions,
		Queue:       queue,
		RateLimiter: rateLimiter,
		Quota:       quota,
		VideosDir:   videosDir,
	}
}

// POST /api/upload
// Multipart form: file, conversation_id
func (h *Handler) Upload(w http.ResponseWriter, r *http.Request) {
	session, ok := h.requireSession(w, r)
	if !ok {
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxUploadSize)
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		slog.Warn("failed to parse multipart form", "error", err)
		http.Error(w, "request too large or malformed", http.StatusBadRequest)
		return
	}

	conversationID := r.FormValue("conversation_id")
	if conversationID == "" {
		http.Error(w, "'conversation_id' is required", http.StatusBadRequest)
		return
	}

	// Verify user is a member of the conversation
	isMember, err := h.DB.IsMember(conversationID, session.Username)
	if err != nil {
		slog.Error("failed to check membership", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if !isMember {
		slog.Warn("upload attempted by non-member", "username", session.Username, "conversation_id", conversationID)
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}

	if h.RateLimiter != nil && !h.RateLimiter.Allow(session.Username) {
		slog.Warn("upload rate limit exceeded", "username", session.Username)
		http.Error(w, "upload rate limit exceeded", http.StatusTooManyRequests)
		return
	}

	file, header, err := r.FormFile("file")
	if err != nil {
		http.Error(w, "file is required", http.StatusBadRequest)
		return
	}
	defer file.Close()

	ext := strings.ToLower(filepath.Ext(header.Filename))
	if !allowedExtensions[ext] {
		slog.Warn("unsupported file extension", "ext", ext, "username", session.Username)
		http.Error(w, fmt.Sprintf("unsupported file type: %s", ext), http.StatusBadRequest)
		return
	}

	if h.Quota != nil {
		ok, used, err := h.Quota.Check(session.Username, header.Size)
		if err != nil {
			slog.Error("failed to check quota", "error", err, "username", session.Username)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if !ok {
			slog.Warn("upload quota exceeded", "username", session.Username, "used", used, "size", header.Size)
			http.Error(w, "upload quota exceeded", http.StatusInsufficientStorage)
			return
		}
	}

	videoID, err := generateID()
	if err != nil {
		slog.Error("failed to generate video id", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	convDir := filepath.Join(h.VideosDir, conversationID)
	if err := os.MkdirAll(convDir, 0755); err != nil {
		slog.Error("failed to create conversation directory", "error", err, "dir", convDir)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	originalPath := filepath.Join(convDir, "original_"+videoID+ext)
	outputPath := filepath.Join(convDir, videoID+".mp4")

	// Save original file to disk
	slog.Info("saving original upload", "path", originalPath, "username", session.Username)
	if err := saveFile(file, originalPath); err != nil {
		slog.Error("failed to save uploaded file", "error", err, "path", originalPath)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	// Record in DB as pending before transcoding
	fileInfo, err := os.Stat(originalPath)
	if err != nil {
		slog.Error("failed to stat uploaded file", "error", err, "path", originalPath)
		os.Remove(originalPath)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if err := h.DB.CreateVideo(videoID, conversationID, session.Username, outputPath, fileInfo.Size()); err != nil {
		slog.Error("failed to create video record", "error", err)
		os.Remove(originalPath)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	// Transcode asynchronously so the client gets a fast response
	if err := h.Queue.Submit(TranscodeJob{
		VideoID:    videoID,
		InputPath:  originalPath,
		OutputPath: outputPath,
	}); err != nil {
		slog.Error("transcode queue is full", "video_id", videoID, "error", err)
		http.Error(w, "server is busy, please try again later", http.StatusServiceUnavailable)
		return
	}

	slog.Info("upload accepted, transcoding started", "video_id", videoID, "username", session.Username)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	json.NewEncoder(w).Encode(map[string]string{
		"video_id": videoID,
		"status":   "pending",
	})
}

// GET /api/videos?conversation_id=...
func (h *Handler) List(w http.ResponseWriter, r *http.Request) {
	session, ok := h.requireSession(w, r)
	if !ok {
		return
	}

	conversationID := r.URL.Query().Get("conversation_id")
	if conversationID == "" {
		http.Error(w, "'conversation_id' is required", http.StatusBadRequest)
		return
	}

	isMember, err := h.DB.IsMember(conversationID, session.Username)
	if err != nil {
		slog.Error("failed to check membership", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if !isMember {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}

	videos, err := h.DB.GetVideosByConversation(conversationID)
	if err != nil {
		slog.Error("failed to list videos", "error", err, "conversation_id", conversationID)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	slog.Debug("listed videos", "conversation_id", conversationID, "count", len(videos))

	type response struct {
		ID         string `json:"id"`
		Uploader   string `json:"uploader"`
		Status     string `json:"status"`
		StreamURL  string `json:"stream_url,omitempty"`
		PosterURL  string `json:"poster_url,omitempty"`
		UploadedAt string `json:"uploaded_at"`
	}
	result := make([]response, 0, len(videos))
	for _, v := range videos {
		item := response{
			ID:         v.ID,
			Uploader:   v.Uploader,
			Status:     v.Status,
			UploadedAt: v.UploadedAt.Format(time.RFC3339),
		}
		if v.Status == "ready" {
			item.StreamURL = "/api/videos/" + v.ID + "/stream"
			item.PosterURL = "/api/videos/" + v.ID + "/poster"
		}
		result = append(result, item)
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(result)
}

// DELETE /api/videos/{id}
func (h *Handler) Delete(w http.ResponseWriter, r *http.Request) {
	session, ok := h.requireSession(w, r)
	if !ok {
		return
	}

	video, ok := h.loadVideoForMember(w, r, session.Username)
	if !ok {
		return
	}

	if video.Uploader != session.Username {
		http.Error(w, "only the uploader can delete this video", http.StatusForbidden)
		return
	}

	if err := os.Remove(video.Filename); err != nil && !os.IsNotExist(err) {
		slog.Error("failed to delete video file", "error", err, "path", video.Filename)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	// Best-effort: remove any poster frame alongside the video.
	if posterPath := posterPathFor(video.Filename); posterPath != "" {
		if err := os.Remove(posterPath); err != nil && !os.IsNotExist(err) {
			slog.Warn("failed to delete poster file", "error", err, "path", posterPath)
		}
	}

	if err := h.DB.DeleteVideo(video.ID); err != nil {
		slog.Error("failed to delete video record", "error", err, "video_id", video.ID)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	slog.Info("video deleted", "video_id", video.ID, "username", session.Username)
	w.WriteHeader(http.StatusNoContent)
}

// GET /api/videos/{id}/stream
func (h *Handler) Stream(w http.ResponseWriter, r *http.Request) {
	session, ok := h.requireSession(w, r)
	if !ok {
		return
	}

	video, ok := h.loadVideoForMember(w, r, session.Username)
	if !ok {
		return
	}

	if video.Status != "ready" {
		http.Error(w, "video is not ready", http.StatusConflict)
		return
	}

	w.Header().Set("Content-Type", "video/mp4")
	http.ServeFile(w, r, video.Filename)
}

// GET /api/videos/{id}/poster
func (h *Handler) Poster(w http.ResponseWriter, r *http.Request) {
	session, ok := h.requireSession(w, r)
	if !ok {
		return
	}

	video, ok := h.loadVideoForMember(w, r, session.Username)
	if !ok {
		return
	}

	if video.Status != "ready" {
		http.Error(w, "video is not ready", http.StatusConflict)
		return
	}

	posterPath := posterPathFor(video.Filename)
	if _, err := os.Stat(posterPath); err != nil {
		slog.Debug("poster not available", "video_id", video.ID, "error", err)
		http.NotFound(w, r)
		return
	}

	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "private, max-age=86400")
	http.ServeFile(w, r, posterPath)
}

func (h *Handler) requireSession(w http.ResponseWriter, r *http.Request) (*auth.Session, bool) {
	token, ok := auth.FromRequest(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return nil, false
	}
	session, ok := h.Sessions.Get(token)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return nil, false
	}
	return session, true
}

// loadVideoForMember resolves the path video id, ensures it exists, and that
// the user is a member of its conversation.
func (h *Handler) loadVideoForMember(w http.ResponseWriter, r *http.Request, username string) (*storage.Video, bool) {
	videoID := r.PathValue("id")
	if videoID == "" {
		http.Error(w, "'id' is required", http.StatusBadRequest)
		return nil, false
	}
	video, err := h.DB.GetVideoByID(videoID)
	if err != nil {
		slog.Error("failed to get video", "error", err, "video_id", videoID)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return nil, false
	}
	if video == nil {
		http.NotFound(w, r)
		return nil, false
	}
	isMember, err := h.DB.IsMember(video.ConversationID, username)
	if err != nil {
		slog.Error("failed to check membership", "error", err, "video_id", videoID)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return nil, false
	}
	if !isMember {
		http.Error(w, "forbidden", http.StatusForbidden)
		return nil, false
	}
	return video, true
}

func saveFile(src io.Reader, destPath string) error {
	f, err := os.Create(destPath)
	if err != nil {
		return fmt.Errorf("create file: %w", err)
	}
	defer f.Close()
	if _, err := io.Copy(f, src); err != nil {
		return fmt.Errorf("write file: %w", err)
	}
	return nil
}

func generateID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate id: %w", err)
	}
	return hex.EncodeToString(b), nil
}

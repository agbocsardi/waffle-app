package videos

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"waffle-app/internal/auth"
	"waffle-app/internal/storage"
)

const (
	maxUploadSize = 500 << 20 // 500 MB
	// maxUploadParts bounds how many multipart parts one upload may carry.
	maxUploadParts = 16
	// maxFieldBytes bounds one non-file form value.
	maxFieldBytes = 4 << 10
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
	if h.RateLimiter != nil && !h.RateLimiter.Allow(session.Username) {
		slog.Warn("upload rate limit exceeded", "username", session.Username)
		http.Error(w, "upload rate limit exceeded", http.StatusTooManyRequests)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxUploadSize)
	mr, err := r.MultipartReader()
	if err != nil {
		slog.Warn("failed to read multipart form", "error", err)
		http.Error(w, "request too large or malformed", http.StatusBadRequest)
		return
	}

	if err := os.MkdirAll(h.VideosDir, 0o755); err != nil {
		slog.Error("failed to create videos directory", "error", err, "dir", h.VideosDir)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	var (
		conversationID   string
		conversationSeen bool
		fileSeen         bool
		stagingPath      string
		ext              string
		size             int64
	)
	// Every failure path below leaves no staging file behind.
	defer func() {
		if stagingPath != "" {
			os.Remove(stagingPath)
		}
	}()

	for parts := 1; ; parts++ {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			slog.Warn("failed to read multipart part", "error", err)
			writeUploadReadError(w, err)
			return
		}
		if parts > maxUploadParts {
			part.Close()
			http.Error(w, "too many form parts", http.StatusBadRequest)
			return
		}

		switch part.FormName() {
		case "conversation_id":
			if conversationSeen {
				part.Close()
				http.Error(w, "'conversation_id' was sent more than once", http.StatusBadRequest)
				return
			}
			conversationSeen = true
			value, err := readFormField(part)
			part.Close()
			if err != nil {
				slog.Warn("failed to read conversation_id", "error", err)
				writeUploadReadError(w, err)
				return
			}
			if value == "" {
				http.Error(w, "'conversation_id' is required", http.StatusBadRequest)
				return
			}
			conversationID = value
			// Authorize as soon as the conversation is known, so a rejected
			// upload never pays for transferring the file.
			if !h.authorizeUpload(w, session, conversationID) {
				return
			}
		case "file":
			if fileSeen {
				part.Close()
				http.Error(w, "'file' was sent more than once", http.StatusBadRequest)
				return
			}
			fileSeen = true
			ext = strings.ToLower(filepath.Ext(part.FileName()))
			if !allowedExtensions[ext] {
				part.Close()
				slog.Warn("unsupported file extension", "ext", ext, "username", session.Username)
				http.Error(w, fmt.Sprintf("unsupported file type: %s", ext), http.StatusBadRequest)
				return
			}
			stagingPath, size, err = h.stageUpload(part)
			part.Close()
			if err != nil {
				var maxErr *http.MaxBytesError
				if errors.As(err, &maxErr) {
					slog.Warn("upload body too large", "username", session.Username)
					writeUploadReadError(w, err)
					return
				}
				slog.Error("failed to save uploaded file", "error", err)
				http.Error(w, "internal error", http.StatusInternalServerError)
				return
			}
		default:
			part.Close()
		}
	}

	if conversationID == "" {
		http.Error(w, "'conversation_id' is required", http.StatusBadRequest)
		return
	}
	if !fileSeen {
		http.Error(w, "file is required", http.StatusBadRequest)
		return
	}

	if h.Quota != nil {
		ok, used, err := h.Quota.Check(session.Username, size)
		if err != nil {
			slog.Error("failed to check quota", "error", err, "username", session.Username)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if !ok {
			slog.Warn("upload quota exceeded", "username", session.Username, "used", used, "size", size)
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

	// Move the staged upload into place instead of copying it a second time.
	if err := os.Rename(stagingPath, originalPath); err != nil {
		slog.Error("failed to store uploaded file", "error", err, "path", originalPath)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	stagingPath = ""

	// Record in DB as pending before transcoding
	if err := h.DB.CreateVideo(videoID, conversationID, session.Username, outputPath, size); err != nil {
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
		// Roll back: a rejected upload leaves no pending row and no orphan file.
		if delErr := h.DB.DeleteVideo(videoID); delErr != nil {
			slog.Error("failed to roll back video record", "video_id", videoID, "error", delErr)
		}
		if rmErr := os.Remove(originalPath); rmErr != nil && !os.IsNotExist(rmErr) {
			slog.Warn("failed to remove rejected upload", "path", originalPath, "error", rmErr)
		}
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

// stageUpload streams one file part to a temporary .part file under VideosDir
// and returns its path and size. The caller owns the file.
func (h *Handler) stageUpload(part *multipart.Part) (string, int64, error) {
	staging, err := os.CreateTemp(h.VideosDir, "upload-*.part")
	if err != nil {
		return "", 0, fmt.Errorf("create staging file: %w", err)
	}
	path := staging.Name()

	n, err := io.Copy(staging, part)
	if err != nil {
		staging.Close()
		os.Remove(path)
		return "", 0, err
	}
	if err := staging.Close(); err != nil {
		os.Remove(path)
		return "", 0, fmt.Errorf("close staging file: %w", err)
	}
	return path, n, nil
}

// authorizeUpload checks conversation membership, writing the error response
// itself. It runs before the file part is read when conversation_id arrives first.
func (h *Handler) authorizeUpload(w http.ResponseWriter, session *auth.Session, conversationID string) bool {
	isMember, err := h.DB.IsMember(conversationID, session.Username)
	if err != nil {
		slog.Error("failed to check membership", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return false
	}
	if !isMember {
		slog.Warn("upload attempted by non-member", "username", session.Username, "conversation_id", conversationID)
		http.Error(w, "forbidden", http.StatusForbidden)
		return false
	}
	return true
}

// readFormField reads one non-file multipart value, bounded by maxFieldBytes.
func readFormField(part *multipart.Part) (string, error) {
	data, err := io.ReadAll(io.LimitReader(part, maxFieldBytes+1))
	if err != nil {
		return "", err
	}
	if len(data) > maxFieldBytes {
		return "", errors.New("form field too large")
	}
	return string(data), nil
}

// writeUploadReadError maps a body read failure onto its HTTP answer.
func writeUploadReadError(w http.ResponseWriter, err error) {
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) {
		http.Error(w, "request too large or malformed", http.StatusRequestEntityTooLarge)
		return
	}
	http.Error(w, "request too large or malformed", http.StatusBadRequest)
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

	serveVideoFile(w, r, video.Filename, video.ID, "video/mp4", false)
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

	serveVideoFile(w, r, posterPathFor(video.Filename), video.ID, "image/jpeg", true)
}

// serveVideoFile serves one local media file with a strong ETag and
// private, no-cache. Browsers keep the bytes but must revalidate, so the
// membership check above still runs and a 304 transfers nothing.
func serveVideoFile(w http.ResponseWriter, r *http.Request, path, id, contentType string, poster bool) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			if poster {
				slog.Debug("poster not available", "video_id", id)
			}
			http.NotFound(w, r)
			return
		}
		slog.Error("failed to open media file", "error", err, "path", path)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		slog.Error("failed to stat media file", "error", err, "path", path)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	tag := id + "-" + strconv.FormatInt(info.Size(), 36)
	if poster {
		tag += "-p"
	}

	h := w.Header()
	h.Set("Content-Type", contentType)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("ETag", fmt.Sprintf("%q", tag))
	h.Set("Cache-Control", "private, no-cache")

	// ServeContent supplies Range/206, If-Range and If-None-Match/304 handling.
	http.ServeContent(w, r, "", time.Time{}, f)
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

func generateID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate id: %w", err)
	}
	return hex.EncodeToString(b), nil
}

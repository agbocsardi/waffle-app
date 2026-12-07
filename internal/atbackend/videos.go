package atbackend

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"mime"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"waffle-app/internal/atproto/spaces"
	"waffle-app/internal/blobcache"
	"waffle-app/internal/storage"
	"waffle-app/internal/videos"
)

const (
	// maxATPUploadSize bounds one upload request body.
	maxATPUploadSize = 500 << 20
	// maxFeedPagesPerMember bounds how far the feed walks one member's records.
	maxFeedPagesPerMember = 10
	// videoMimeType is the only streamable video type this backend publishes.
	videoMimeType = "video/mp4"
	// transcodeTimeout bounds one FFmpeg transcode.
	transcodeTimeout = 20 * time.Minute
	// posterTimeout bounds one FFmpeg poster extraction.
	posterTimeout = 2 * time.Minute
	// posterSeek is how far into the clip the poster frame is taken.
	posterSeek = "00:00:01"
	// maxDurationMs is the longest clip duration this backend accepts, in
	// milliseconds. Anything longer is treated as unknown.
	maxDurationMs = 24 * 60 * 60 * 1000
	// probeTimeout bounds one FFprobe duration probe.
	probeTimeout = 10 * time.Second
)

// VideoRecord is the app.waffle.video record stored in a space.
type VideoRecord struct {
	Type      string          `json:"$type"`
	CreatedAt string          `json:"createdAt"`
	Video     spaces.BlobRef  `json:"video"`
	Poster    *spaces.BlobRef `json:"poster,omitempty"`
	// DurationMs is the clip's duration in milliseconds. It is optional and
	// purely cosmetic, so a malformed value never fails the whole record.
	DurationMs int64 `json:"durationMs,omitempty"`
}

// UnmarshalJSON decodes a video record while forgiving a malformed optional
// duration. Records come from untrusted repositories: a broken duration in an
// otherwise valid record must not make its video unplayable, so anything that is
// not a plausible integer duration is stored as 0.
func (v *VideoRecord) UnmarshalJSON(data []byte) error {
	type plain VideoRecord
	aux := struct {
		*plain
		DurationMs json.RawMessage `json:"durationMs"`
	}{plain: (*plain)(v)}

	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	v.DurationMs = decodeDurationMs(aux.DurationMs)
	return nil
}

// decodeDurationMs turns a raw untrusted duration into a usable value or 0.
func decodeDurationMs(raw json.RawMessage) int64 {
	if len(raw) == 0 {
		return 0
	}
	var ms int64
	if err := json.Unmarshal(raw, &ms); err != nil {
		return 0
	}
	return clampDurationMs(ms)
}

// clampDurationMs keeps only a plausible duration, dropping everything outside
// (0, maxDurationMs].
func clampDurationMs(ms int64) int64 {
	if ms <= 0 || ms > maxDurationMs {
		return 0
	}
	return ms
}

// ProbeDurationFn measures the published clip's duration in milliseconds. It is
// a variable so tests can replace the FFprobe-backed default.
var ProbeDurationFn func(path string) int64 = ffprobeDurationMs

// ffprobeDurationMs reads a clip's duration in milliseconds. A failure only
// costs the feed its duration label, so it never fails an upload job.
func ffprobeDurationMs(path string) int64 {
	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, "ffprobe", atpProbeArgs(path)...)
	out, err := cmd.Output()
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			slog.Debug("atproto upload: ffprobe is not installed", "error", err)
		} else {
			slog.Warn("atproto upload: duration probe failed", "error", err)
		}
		return 0
	}
	return parseFFprobeDuration(out)
}

// parseFFprobeDuration parses ffprobe's seconds output into milliseconds,
// rejecting anything that is not a plausible duration.
func parseFFprobeDuration(out []byte) int64 {
	sec, err := strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
	if err != nil || math.IsNaN(sec) || math.IsInf(sec, 0) || sec <= 0 {
		return 0
	}
	ms := math.Round(sec * 1000)
	if ms > maxDurationMs {
		return 0
	}
	return int64(ms)
}

// atpProbeArgs builds the single-number duration read invocation.
func atpProbeArgs(path string) []string {
	return []string{
		"-v", "error",
		"-show_entries", "format=duration",
		"-of", "default=noprint_wrappers=1:nokey=1",
		path,
	}
}

// errAuthorRemoved aborts publishing when the author left the conversation while
// their upload was being transcoded.
var errAuthorRemoved = errors.New("atbackend: upload author is no longer a member")

// TranscodeFunc transcodes an uploaded file into outputPath and extracts a
// poster frame into posterPath.
type TranscodeFunc func(inputPath, outputPath, posterPath string) error

// TranscodeFn produces the published video and poster for an upload job. It is a
// variable so tests can replace the FFmpeg-backed default.
var TranscodeFn TranscodeFunc = ffmpegTranscode

// videoFeedItem is one entry of GET /api/videos. The field names match what
// web/app.js renders.
type videoFeedItem struct {
	ID             string `json:"id"`
	ConversationID string `json:"conversation_id"`
	Uploader       string `json:"uploader"`
	UploaderID     string `json:"uploader_id"`
	Status         string `json:"status"`
	CreatedAt      string `json:"created_at"`
	UploadedAt     string `json:"uploaded_at"`
	StreamURL      string `json:"stream_url,omitempty"`
	PosterURL      string `json:"poster_url,omitempty"`
	HasPoster      bool   `json:"has_poster"`
	SizeBytes      int64  `json:"size_bytes"`
	DurationMs     int64  `json:"duration_ms"`
}

// UploadVideo accepts a video upload and queues it for publishing.
func (s *Server) UploadVideo(w http.ResponseWriter, r *http.Request) {
	v, ok := s.requireViewer(w, r)
	if !ok {
		return
	}
	s.uploadVideo(w, r, v)
}

// ListVideos lists the videos in a conversation.
func (s *Server) ListVideos(w http.ResponseWriter, r *http.Request) {
	v, ok := s.requireViewer(w, r)
	if !ok {
		return
	}
	s.listVideos(w, r, v)
}

// DeleteVideo deletes a video the viewer authored.
func (s *Server) DeleteVideo(w http.ResponseWriter, r *http.Request) {
	v, ok := s.requireViewer(w, r)
	if !ok {
		return
	}
	s.deleteVideo(w, r, v)
}

// StreamVideo streams a video through the verified blob cache.
func (s *Server) StreamVideo(w http.ResponseWriter, r *http.Request) {
	v, ok := s.requireViewer(w, r)
	if !ok {
		return
	}
	s.serveVideoBlob(w, r, v, blobVideo)
}

// PosterVideo serves a video's poster through the verified blob cache.
func (s *Server) PosterVideo(w http.ResponseWriter, r *http.Request) {
	v, ok := s.requireViewer(w, r)
	if !ok {
		return
	}
	s.serveVideoBlob(w, r, v, blobPoster)
}

// listVideos refreshes the conversation index from the members' spaces and
// returns the merged feed of published videos and unfinished uploads.
func (s *Server) listVideos(w http.ResponseWriter, r *http.Request, v Viewer) {
	convID := r.URL.Query().Get("conversation_id")
	if convID == "" {
		http.Error(w, "'conversation_id' is required", http.StatusBadRequest)
		return
	}

	if _, ok, err := s.DB.ATPMemberRole(convID, v.DID); err != nil {
		slog.Error("atproto list videos: check membership", "error", err, "conversation_id", convID)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	} else if !ok {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}

	conv, err := s.DB.GetATPConversation(convID)
	if errors.Is(err, sql.ErrNoRows) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if err != nil {
		slog.Error("atproto list videos: load conversation", "error", err, "conversation_id", convID)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	partial := s.refreshIndex(r.Context(), v, conv)

	items, err := s.feedItems(convID)
	if err != nil {
		slog.Error("atproto list videos: build feed", "error", err, "conversation_id", convID)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	if partial {
		w.Header().Set("X-Waffle-Partial", "1")
	}
	writeJSON(w, http.StatusOK, items)
}

// refreshIndex walks every current member's space records into the local index.
// It reports whether any member's records could not be read, so one unreachable
// member never hides the rest of the feed.
func (s *Server) refreshIndex(ctx context.Context, v Viewer, conv *storage.ATPConversation) bool {
	members, err := s.DB.ListATPMembers(conv.ID)
	if err != nil {
		slog.Error("atproto list videos: list members", "error", err, "conversation_id", conv.ID)
		return true
	}

	cred, err := s.Creds.Get(ctx, v, conv.SpaceURI)
	if err != nil {
		slog.Warn("atproto list videos: mint credential", "error", err, "conversation_id", conv.ID)
		return true
	}

	partial := false
	for _, member := range members {
		if !s.refreshMemberVideos(ctx, cred, conv, member) {
			partial = true
		}
	}
	return partial
}

// refreshMemberVideos indexes one member's published video records and prunes
// the rows of that member's records the repository no longer holds. It returns
// false when that member's records could not be read completely.
func (s *Server) refreshMemberVideos(ctx context.Context, cred spaces.Credential, conv *storage.ATPConversation, member storage.ATPMember) bool {
	// The watermark is taken before any record is enumerated, so a row committed
	// by a concurrent upload finalize is never pruned by this scan.
	watermark := s.DB.VideoIndexWatermark()

	seenRKeys := make([]string, 0, 8)
	seenCursors := make(map[string]bool, 4)
	cursor := ""
	for page := 0; page < maxFeedPagesPerMember; page++ {
		records, next, err := s.Spaces.ListRecords(ctx, cred, member.DID, CollectionVideo, cursor)
		if err != nil {
			// A member who never posted has no repository yet. Only a first-page
			// RepoNotFound proves the repository is empty; anything else leaves
			// the index alone.
			var xerr *spaces.XRPCError
			if page == 0 && errors.As(err, &xerr) && xerr.Name == "RepoNotFound" {
				s.pruneMemberVideos(conv, member, nil, watermark)
				return true
			}
			slog.Warn("atproto list videos: list records", "error", err, "did", member.DID)
			return false
		}

		for _, record := range records {
			// Without a record key the scan cannot prove any row stale, so it is
			// no longer a complete view of the repository.
			if record.RKey == "" {
				slog.Warn("atproto list videos: listed record without a record key", "did", member.DID)
				return false
			}
			seenRKeys = append(seenRKeys, record.RKey)
			s.indexVideoRecord(conv, member, record)
		}

		if next == "" {
			s.pruneMemberVideos(conv, member, seenRKeys, watermark)
			return true
		}
		if next == cursor || seenCursors[next] {
			slog.Warn("atproto list videos: pagination revisited a cursor", "did", member.DID)
			return false
		}
		seenCursors[next] = true
		cursor = next
	}
	// The page cap stopped the walk early: what was read is indexed, but it is
	// not the whole repository.
	return false
}

// pruneMemberVideos drops the index rows of one member that a complete scan no
// longer saw. Rows indexed after the scan's watermark, including an upload that
// finalized mid-scan, survive because PruneATPVideos only drops older rows.
func (s *Server) pruneMemberVideos(conv *storage.ATPConversation, member storage.ATPMember, keepRKeys []string, watermark int64) {
	pruned, err := s.DB.PruneATPVideos(conv.ID, member.DID, keepRKeys, watermark)
	if err != nil {
		slog.Error("atproto list videos: prune stale index rows", "error", err, "did", member.DID)
		return
	}
	if pruned > 0 {
		slog.Debug("atproto list videos: pruned stale index rows", "count", pruned, "did", member.DID)
	}
}

// indexVideoRecord validates one listed record and upserts it into the index.
// Malformed and oversized records are skipped without failing the feed.
func (s *Server) indexVideoRecord(conv *storage.ATPConversation, member storage.ATPMember, record spaces.Record) {
	if record.RKey == "" {
		return
	}

	value := VideoRecord{}
	if err := json.Unmarshal(record.Value, &value); err != nil {
		slog.Debug("atproto list videos: skip undecodable record", "error", err, "rkey", record.RKey)
		return
	}
	if ok, _ := mediaTypeAllowed(value.Video.MimeType, []string{videoMimeType}); !s.blobWithinLimit(value.Video) || !ok {
		slog.Debug("atproto list videos: skip record with unusable video blob", "rkey", record.RKey, "size", value.Video.Size, "mime", value.Video.MimeType)
		return
	}

	createdAt := s.now().UTC()
	if parsed, err := time.Parse(time.RFC3339Nano, value.CreatedAt); err == nil {
		createdAt = parsed.UTC()
	}

	video := storage.ATPVideo{
		ID:             videoID(conv.SpaceURI, member.DID, record.RKey),
		ConversationID: conv.ID,
		AuthorDID:      member.DID,
		AuthorHandle:   member.Handle,
		RKey:           record.RKey,
		RecordCID:      record.CID,
		VideoCID:       value.Video.Ref.Link,
		VideoSize:      value.Video.Size,
		DurationMs:     clampDurationMs(value.DurationMs),
		CreatedAt:      createdAt,
	}
	if value.Poster != nil && s.blobWithinLimit(*value.Poster) {
		if ok, _ := mediaTypeAllowed(value.Poster.MimeType, []string{"image/jpeg", "image/webp"}); ok {
			video.PosterCID = value.Poster.Ref.Link
			video.PosterSize = value.Poster.Size
		}
	}

	if err := s.DB.UpsertATPVideo(video); err != nil {
		slog.Error("atproto list videos: upsert video", "error", err, "rkey", record.RKey, "did", member.DID)
	}
}

// feedItems merges published videos with unfinished uploads, newest first.
func (s *Server) feedItems(convID string) ([]videoFeedItem, error) {
	published, err := s.DB.ListATPVideos(convID)
	if err != nil {
		return nil, err
	}
	jobs, err := s.DB.ListATPUploadJobs(convID)
	if err != nil {
		return nil, err
	}

	type timedItem struct {
		at   time.Time
		item videoFeedItem
	}
	items := make([]timedItem, 0, len(published)+len(jobs))

	// A published record is authoritative: a stale upload job for the same
	// record key is never shown.
	seen := make(map[string]bool, len(published))
	for _, video := range published {
		seen[video.AuthorDID+"\n"+video.RKey] = true

		created := formatFeedTime(video.CreatedAt)
		item := videoFeedItem{
			ID:             video.ID,
			ConversationID: video.ConversationID,
			Uploader:       video.AuthorHandle,
			UploaderID:     video.AuthorDID,
			Status:         "ready",
			CreatedAt:      created,
			UploadedAt:     created,
			HasPoster:      video.PosterCID != "",
			SizeBytes:      video.VideoSize,
			DurationMs:     video.DurationMs,
		}
		item.StreamURL = "/api/videos/" + video.ID + "/stream"
		if item.HasPoster {
			item.PosterURL = "/api/videos/" + video.ID + "/poster"
		}
		items = append(items, timedItem{at: video.CreatedAt, item: item})
	}

	handles := map[string]string{}
	if len(jobs) > 0 {
		members, err := s.DB.ListATPMembers(convID)
		if err != nil {
			return nil, err
		}
		for _, member := range members {
			handles[member.DID] = member.Handle
		}
	}
	for _, job := range jobs {
		if seen[job.AuthorDID+"\n"+job.ID] {
			continue
		}
		created := formatFeedTime(job.CreatedAt)
		items = append(items, timedItem{at: job.CreatedAt, item: videoFeedItem{
			ID:             job.ID,
			ConversationID: job.ConversationID,
			Uploader:       handles[job.AuthorDID],
			UploaderID:     job.AuthorDID,
			Status:         job.Status,
			CreatedAt:      created,
			UploadedAt:     created,
			SizeBytes:      job.SizeBytes,
		}})
	}

	sort.SliceStable(items, func(i, j int) bool {
		if !items[i].at.Equal(items[j].at) {
			return items[i].at.After(items[j].at)
		}
		return items[i].item.ID > items[j].item.ID
	})

	out := make([]videoFeedItem, 0, len(items))
	for _, it := range items {
		out = append(out, it.item)
	}
	return out, nil
}

// blobKind selects which of a video record's blobs is being served.
type blobKind int

const (
	blobVideo blobKind = iota
	blobPoster
)

// serveVideoBlob authorizes a media request and only then serves it through the
// verified blob cache. Authorization runs on every request: a warm cache never
// substitutes for a fresh membership and record check.
func (s *Server) serveVideoBlob(w http.ResponseWriter, r *http.Request, v Viewer, kind blobKind) {
	id := r.PathValue("id")
	if id == "" {
		http.Error(w, "'id' is required", http.StatusBadRequest)
		return
	}

	video, err := s.DB.GetATPVideo(id)
	if errors.Is(err, sql.ErrNoRows) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if err != nil {
		slog.Error("atproto media: load video", "error", err, "video_id", id)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	// Both the caller and the author must still be members.
	if _, ok, err := s.DB.ATPMemberRole(video.ConversationID, v.DID); err != nil {
		slog.Error("atproto media: check caller membership", "error", err, "video_id", id)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	} else if !ok {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if _, ok, err := s.DB.ATPMemberRole(video.ConversationID, video.AuthorDID); err != nil {
		slog.Error("atproto media: check author membership", "error", err, "video_id", id)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	} else if !ok {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}

	conv, err := s.DB.GetATPConversation(video.ConversationID)
	if errors.Is(err, sql.ErrNoRows) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if err != nil {
		slog.Error("atproto media: load conversation", "error", err, "video_id", id)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	cred, err := s.Creds.Get(r.Context(), v, conv.SpaceURI)
	if err != nil {
		// Never fall through to the cache: no fresh credential, no bytes.
		slog.Warn("atproto media: mint credential", "error", err, "video_id", id)
		writeUpstreamErr(w, err)
		return
	}

	live := VideoRecord{}
	_, err = s.Spaces.GetRecord(r.Context(), cred, video.AuthorDID, CollectionVideo, video.RKey, &live)
	if errors.Is(err, spaces.ErrUnauthorized) {
		cred, err = s.Creds.Get(r.Context(), v, conv.SpaceURI)
		if err == nil {
			_, err = s.Spaces.GetRecord(r.Context(), cred, video.AuthorDID, CollectionVideo, video.RKey, &live)
		}
	}
	switch {
	case err == nil:
	case isRecordGone(err):
		if delErr := s.DB.DeleteATPVideo(id); delErr != nil {
			slog.Error("atproto media: drop stale index row", "error", delErr, "video_id", id)
		}
		http.Error(w, "not found", http.StatusNotFound)
		return
	default:
		slog.Warn("atproto media: read live record", "error", err, "video_id", id)
		writeUpstreamErr(w, err)
		return
	}

	blob, mimeType, indexedCID, indexedSize, ok := selectBlob(kind, live, video)
	if !ok {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if blob.Ref.Link != indexedCID || blob.Size != indexedSize {
		slog.Warn("atproto media: live blob does not match the index",
			"video_id", id, "cid", blob.Ref.Link, "indexed_cid", indexedCID)
		http.Error(w, "not found", http.StatusNotFound)
		return
	}

	namespace := conv.SpaceURI + "\n" + video.AuthorDID
	cid := blob.Ref.Link
	fetch := func(fetchCtx context.Context) (io.ReadCloser, error) {
		body, _, err := s.Spaces.GetBlob(fetchCtx, cred, video.AuthorDID, cid)
		if err == nil || !errors.Is(err, spaces.ErrUnauthorized) {
			return body, err
		}
		freshCred, credErr := s.Creds.Get(fetchCtx, v, conv.SpaceURI)
		if credErr != nil {
			return nil, credErr
		}
		cred = freshCred
		body, _, err = s.Spaces.GetBlob(fetchCtx, cred, video.AuthorDID, cid)
		return body, err
	}

	err = s.Blobs.ServeScoped(w, r, namespace, cid, blob.Size, mimeType, fetch)
	switch {
	case err == nil:
		return
	case errors.Is(err, ErrReauthRequired):
		writeJSON(w, http.StatusUnauthorized, map[string]string{
			"error":   "reauth_required",
			"message": "sign in again",
		})
	case errors.Is(err, blobcache.ErrIntegrity):
		http.Error(w, "upstream error", http.StatusBadGateway)
	case errors.Is(err, blobcache.ErrTooLarge):
		http.Error(w, "payload too large", http.StatusRequestEntityTooLarge)
	case errors.Is(err, spaces.ErrForbidden):
		http.Error(w, "forbidden", http.StatusForbidden)
	case errors.Is(err, spaces.ErrNotFound):
		http.Error(w, "not found", http.StatusNotFound)
	default:
		slog.Warn("atproto media: serve blob", "error", err, "video_id", id)
		http.Error(w, "upstream error", http.StatusBadGateway)
	}
}

// selectBlob picks and validates the live record's blob for the requested kind,
// returning the blob, its content type and the indexed CID and size to compare.
func selectBlob(kind blobKind, live VideoRecord, indexed *storage.ATPVideo) (spaces.BlobRef, string, string, int64, bool) {
	var (
		blob        spaces.BlobRef
		allowed     []string
		indexedCID  string
		indexedSize int64
	)
	switch kind {
	case blobPoster:
		if live.Poster == nil {
			return spaces.BlobRef{}, "", "", 0, false
		}
		blob = *live.Poster
		allowed = []string{"image/jpeg", "image/webp"}
		indexedCID, indexedSize = indexed.PosterCID, indexed.PosterSize
	default:
		blob = live.Video
		allowed = []string{videoMimeType}
		indexedCID, indexedSize = indexed.VideoCID, indexed.VideoSize
	}

	if blob.Ref.Link == "" || blob.Size <= 0 || indexedCID == "" || indexedSize <= 0 {
		return spaces.BlobRef{}, "", "", 0, false
	}

	ok, mediaType := mediaTypeAllowed(blob.MimeType, allowed)
	if !ok {
		return spaces.BlobRef{}, "", "", 0, false
	}
	return blob, mediaType, indexedCID, indexedSize, true
}

// mediaTypeAllowed reports whether contentType is one of allowed, ignoring any
// parameters, and returns the normalized content type.
func mediaTypeAllowed(contentType string, allowed []string) (bool, string) {
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil || mediaType == "" {
		return false, ""
	}
	for _, candidate := range allowed {
		if mediaType == candidate {
			return true, mediaType
		}
	}
	return false, ""
}

// isRecordGone reports whether err is a definitive "the record or repository no
// longer exists" answer, which makes the index row stale.
func isRecordGone(err error) bool {
	var xerr *spaces.XRPCError
	if !errors.As(err, &xerr) {
		return false
	}
	return xerr.Name == "RecordNotFound" || xerr.Name == "RepoNotFound"
}

// uploadVideo accepts one upload, records it and queues the publish job.
func (s *Server) uploadVideo(w http.ResponseWriter, r *http.Request, v Viewer) {
	if s.RateLimiter != nil && !s.RateLimiter.Allow(v.DID) {
		http.Error(w, "upload rate limit exceeded", http.StatusTooManyRequests)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxATPUploadSize)
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		slog.Warn("atproto upload: parse form", "error", err)
		http.Error(w, "request too large or malformed", http.StatusBadRequest)
		return
	}

	// Parsing a large body spills to temp files the standard parser owns.
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}

	convID := r.FormValue("conversation_id")
	if convID == "" {
		http.Error(w, "'conversation_id' is required", http.StatusBadRequest)
		return
	}
	if _, ok, err := s.DB.ATPMemberRole(convID, v.DID); err != nil {
		slog.Error("atproto upload: check membership", "error", err, "conversation_id", convID)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	} else if !ok {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}

	file, _, err := r.FormFile("file")
	if err != nil {
		http.Error(w, "file is required", http.StatusBadRequest)
		return
	}
	defer file.Close()

	jobID := newTID()
	jobDir := filepath.Join(s.jobsDir(), jobID)
	if err := os.MkdirAll(jobDir, 0o700); err != nil {
		slog.Error("atproto upload: create job dir", "error", err, "job_id", jobID)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	inputPath := filepath.Join(jobDir, "input.tmp")
	size, err := writeUpload(file, inputPath)
	if err != nil {
		slog.Error("atproto upload: save upload", "error", err, "job_id", jobID)
		os.RemoveAll(jobDir)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	job := storage.ATPUploadJob{
		ID:             jobID,
		ConversationID: convID,
		AuthorDID:      v.DID,
		Status:         "pending",
		SizeBytes:      size,
	}
	if err := s.DB.CreateATPUploadJob(job); err != nil {
		slog.Error("atproto upload: create job", "error", err, "job_id", jobID)
		os.RemoveAll(jobDir)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	// The record key is the job ID, so the published record keeps this identity.
	// RunUploadJob derives the poster path from the output path.
	outputPath := filepath.Join(jobDir, jobID+".mp4")
	if s.Queue == nil || s.Queue.Submit(videos.TranscodeJob{
		VideoID:    jobID,
		InputPath:  inputPath,
		OutputPath: outputPath,
	}) != nil {
		slog.Warn("atproto upload: queue unavailable", "job_id", jobID)
		os.RemoveAll(jobDir)
		if err := s.DB.DeleteATPUploadJob(jobID); err != nil {
			slog.Error("atproto upload: drop rejected job", "error", err, "job_id", jobID)
		}
		http.Error(w, "server is busy, please try again later", http.StatusServiceUnavailable)
		return
	}

	writeJSON(w, http.StatusAccepted, map[string]string{"id": jobID, "status": "pending"})
}

// RunUploadJob publishes one finished upload to its space. The private job
// directory is removed whatever the outcome.
func (s *Server) RunUploadJob(jobID, inputPath, outputPath, posterPath string) error {
	defer func() {
		if inputPath != "" {
			if err := os.RemoveAll(filepath.Dir(inputPath)); err != nil {
				slog.Warn("atproto upload: clean job dir", "error", err, "job_id", jobID)
			}
			return
		}
		s.removeJobDir(jobID)
	}()

	if posterPath == "" && outputPath != "" {
		posterPath = posterPathFor(outputPath)
	}

	job, err := s.DB.GetATPUploadJob(jobID)
	if err != nil {
		return fmt.Errorf("atproto upload %s: load job: %w", jobID, err)
	}
	if err := s.DB.UpdateATPUploadJobStatus(jobID, "processing"); err != nil {
		s.failJob(jobID)
		return fmt.Errorf("atproto upload %s: mark processing: %w", jobID, err)
	}

	transcode := TranscodeFn
	if transcode == nil {
		transcode = ffmpegTranscode
	}
	if err := transcode(inputPath, outputPath, posterPath); err != nil {
		s.failJob(jobID)
		return fmt.Errorf("atproto upload %s: transcode: %w", jobID, err)
	}

	// The duration is cosmetic: a failed probe never fails the job.
	probe := ProbeDurationFn
	if probe == nil {
		probe = ffprobeDurationMs
	}
	durationMs := clampDurationMs(probe(outputPath))

	conv, err := s.DB.GetATPConversation(job.ConversationID)
	if err != nil {
		s.failJob(jobID)
		return fmt.Errorf("atproto upload %s: load conversation: %w", jobID, err)
	}

	if err := s.DB.UpdateATPUploadJobStatus(jobID, "publishing"); err != nil {
		s.failJob(jobID)
		return fmt.Errorf("atproto upload %s: mark publishing: %w", jobID, err)
	}

	pubCtx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	published, err := s.publishUpload(pubCtx, job, conv, outputPath, posterPath, durationMs)
	if err != nil {
		s.failJob(jobID)
		return fmt.Errorf("atproto upload %s: publish: %w", jobID, err)
	}

	if err := s.DB.FinalizeATPUpload(published, jobID); err != nil {
		s.failJob(jobID)
		return fmt.Errorf("atproto upload %s: finalize: %w", jobID, err)
	}
	return nil
}

// publishUpload uploads the blobs and creates the video record, retrying once
// with refreshed credentials if the PDS rejects the access token.
func (s *Server) publishUpload(ctx context.Context, job *storage.ATPUploadJob, conv *storage.ATPConversation, outputPath, posterPath string, durationMs int64) (storage.ATPVideo, error) {
	var (
		videoRef  spaces.BlobRef
		posterRef *spaces.BlobRef
		recordRef spaces.RecordRef
	)
	createdAt := s.now().UTC()

	err := s.withAccount(ctx, job.AuthorDID, func(acct spaces.Account) error {
		// Every attempt starts from clean state and reopens both files, so a
		// retry after a rejected token reads them from byte 0 again.
		videoRef = spaces.BlobRef{}
		posterRef = nil
		recordRef = spaces.RecordRef{}

		// Fail fast before uploading blobs if the author was already removed.
		if _, ok, err := s.DB.ATPMemberRole(job.ConversationID, job.AuthorDID); err != nil {
			return err
		} else if !ok {
			return errAuthorRemoved
		}

		ref, err := s.uploadBlobFromFile(ctx, acct, outputPath, videoMimeType)
		if err != nil {
			return err
		}
		videoRef = ref

		if posterSize(posterPath) > 0 {
			pref, err := s.uploadBlobFromFile(ctx, acct, posterPath, posterMimeType(posterPath))
			if err != nil {
				return err
			}
			posterRef = &pref
		}

		unlock := s.lockConversation(job.ConversationID)
		defer unlock()

		if _, ok, err := s.DB.ATPMemberRole(job.ConversationID, job.AuthorDID); err != nil {
			return err
		} else if !ok {
			return errAuthorRemoved
		}

		record := VideoRecord{
			Type:       CollectionVideo,
			CreatedAt:  createdAt.Format(time.RFC3339Nano),
			Video:      videoRef,
			Poster:     posterRef,
			DurationMs: durationMs,
		}
		created, err := s.Spaces.CreateRecord(ctx, acct, conv.SpaceURI, CollectionVideo, job.ID, record)
		if err != nil {
			return err
		}
		recordRef = created
		return nil
	})
	if err != nil {
		return storage.ATPVideo{}, err
	}

	video := storage.ATPVideo{
		ID:             videoID(conv.SpaceURI, job.AuthorDID, job.ID),
		ConversationID: job.ConversationID,
		AuthorDID:      job.AuthorDID,
		RKey:           job.ID,
		RecordCID:      recordRef.CID,
		VideoCID:       videoRef.Ref.Link,
		VideoSize:      videoRef.Size,
		DurationMs:     durationMs,
		CreatedAt:      createdAt,
	}
	if posterRef != nil {
		video.PosterCID = posterRef.Ref.Link
		video.PosterSize = posterRef.Size
	}
	return video, nil
}

// uploadBlobFromFile uploads one local file, reopening it so retries start over.
func (s *Server) uploadBlobFromFile(ctx context.Context, acct spaces.Account, path, mimeType string) (spaces.BlobRef, error) {
	f, err := os.Open(path)
	if err != nil {
		return spaces.BlobRef{}, fmt.Errorf("open %s: %w", filepath.Base(path), err)
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return spaces.BlobRef{}, fmt.Errorf("stat %s: %w", filepath.Base(path), err)
	}
	if info.Size() <= 0 {
		return spaces.BlobRef{}, fmt.Errorf("%s is empty", filepath.Base(path))
	}
	if s.BlobMaxBytes > 0 && info.Size() > s.BlobMaxBytes {
		return spaces.BlobRef{}, fmt.Errorf("%w: %s size %d exceeds limit %d", blobcache.ErrTooLarge, filepath.Base(path), info.Size(), s.BlobMaxBytes)
	}
	return s.Spaces.UploadBlob(ctx, acct, mimeType, f, info.Size())
}

// failJob records a publish failure. It is best-effort: the caller already
// reports the underlying error.
func (s *Server) failJob(jobID string) {
	if err := s.DB.UpdateATPUploadJobStatus(jobID, "error"); err != nil {
		slog.Error("atproto upload: mark error", "error", err, "job_id", jobID)
	}
}

// RecoverJobs fails upload jobs interrupted by a restart and removes their
// leftover private working directories.
func (s *Server) RecoverJobs() error {
	failed, err := s.DB.FailStaleATPUploadJobs()
	if err != nil {
		return err
	}
	if failed > 0 {
		slog.Warn("atproto upload: failed interrupted jobs", "count", failed)
	}

	dir := s.jobsDir()
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read atproto upload dir: %w", err)
	}
	for _, entry := range entries {
		if err := os.RemoveAll(filepath.Join(dir, entry.Name())); err != nil {
			return fmt.Errorf("clean atproto upload dir: %w", err)
		}
	}
	return nil
}

// deleteVideo drops the viewer's own failed upload job or their own published
// video record.
func (s *Server) deleteVideo(w http.ResponseWriter, r *http.Request, v Viewer) {
	id := r.PathValue("id")
	if id == "" {
		http.Error(w, "'id' is required", http.StatusBadRequest)
		return
	}

	job, err := s.DB.GetATPUploadJob(id)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		slog.Error("atproto delete: load job", "error", err, "id", id)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if err == nil {
		if job.AuthorDID != v.DID {
			http.Error(w, "only the uploader can delete this video", http.StatusForbidden)
			return
		}
		if job.Status != "error" {
			http.Error(w, "video is still being published", http.StatusConflict)
			return
		}
		if err := s.DB.DeleteATPUploadJob(id); err != nil {
			slog.Error("atproto delete: drop job", "error", err, "id", id)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		s.removeJobDir(id)
		w.WriteHeader(http.StatusNoContent)
		return
	}

	video, err := s.DB.GetATPVideo(id)
	if errors.Is(err, sql.ErrNoRows) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if err != nil {
		slog.Error("atproto delete: load video", "error", err, "id", id)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	// Authorship is decided locally and before any upstream call: an author may
	// delete their own record even after leaving the conversation.
	if video.AuthorDID != v.DID {
		http.Error(w, "only the uploader can delete this video", http.StatusForbidden)
		return
	}

	conv, err := s.DB.GetATPConversation(video.ConversationID)
	if errors.Is(err, sql.ErrNoRows) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if err != nil {
		slog.Error("atproto delete: load conversation", "error", err, "id", id)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	err = s.withAccount(r.Context(), v.DID, func(acct spaces.Account) error {
		return s.Spaces.DeleteRecord(r.Context(), acct, conv.SpaceURI, CollectionVideo, video.RKey)
	})
	switch {
	case err == nil:
	case isTypedRecordNotFound(err):
		// The record is already gone upstream, which is what the caller wanted.
		slog.Debug("atproto delete: record already deleted upstream", "id", id)
	default:
		// Never drop the index row while the upstream record may still exist.
		slog.Warn("atproto delete: delete record", "error", err, "id", id)
		writeUpstreamErr(w, err)
		return
	}

	if err := s.DB.DeleteATPVideo(video.ID); err != nil {
		slog.Error("atproto delete: drop video", "error", err, "id", id)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// isTypedRecordNotFound reports whether err is specifically a RecordNotFound
// XRPC answer, the only upstream result that makes a delete idempotent. A bare
// 404 or any other not-found name is not proof that this record is gone.
func isTypedRecordNotFound(err error) bool {
	var xerr *spaces.XRPCError
	return errors.As(err, &xerr) && xerr.Name == "RecordNotFound"
}

// removeJobDir deletes one job's private working directory, never anything else.
func (s *Server) removeJobDir(jobID string) {
	if jobID == "" || jobID != filepath.Base(jobID) {
		return
	}
	if err := os.RemoveAll(filepath.Join(s.jobsDir(), jobID)); err != nil {
		slog.Warn("atproto delete: clean job dir", "error", err, "job_id", jobID)
	}
}

// jobsDir is the private directory holding in-progress uploads.
func (s *Server) jobsDir() string {
	base := s.TmpDir
	if base == "" {
		base = os.TempDir()
	}
	return filepath.Join(base, "atp-jobs")
}

// blobWithinLimit reports whether a blob reference is usable and within budget.
func (s *Server) blobWithinLimit(blob spaces.BlobRef) bool {
	return blob.Ref.Link != "" && blob.Size > 0 && blob.Size <= s.BlobMaxBytes
}

// formatFeedTime renders a timestamp as the RFC3339 string the web app parses.
func formatFeedTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339)
}

// writeUpload streams an uploaded body to path and returns the bytes written.
func writeUpload(src io.Reader, path string) (int64, error) {
	f, err := os.Create(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()

	n, err := io.Copy(f, src)
	if err != nil {
		return 0, err
	}
	return n, nil
}

// posterPathFor turns a video path like .../abc.mp4 into .../abc.jpg.
func posterPathFor(videoPath string) string {
	ext := filepath.Ext(videoPath)
	if ext == "" {
		return videoPath + ".jpg"
	}
	return strings.TrimSuffix(videoPath, ext) + ".jpg"
}

// posterSize returns the size of an extracted poster, or 0 when there is none.
func posterSize(path string) int64 {
	if path == "" {
		return 0
	}
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return 0
	}
	return info.Size()
}

// posterMimeType picks the content type of an extracted poster from its suffix.
func posterMimeType(path string) string {
	if strings.EqualFold(filepath.Ext(path), ".webp") {
		return "image/webp"
	}
	return "image/jpeg"
}

// ffmpegTranscode is the default TranscodeFunc: iPhone-friendly H.264/AAC MP4
// with a JPEG poster frame.
func ffmpegTranscode(inputPath, outputPath, posterPath string) error {
	ctx, cancel := context.WithTimeout(context.Background(), transcodeTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, "ffmpeg", atpTranscodeArgs(inputPath, outputPath)...)
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("ffmpeg: %w: %s", err, tailLine(output))
	}

	if posterPath == "" {
		return nil
	}

	posterCtx, posterCancel := context.WithTimeout(context.Background(), posterTimeout)
	defer posterCancel()

	poster := exec.CommandContext(posterCtx, "ffmpeg", atpPosterArgs(outputPath, posterPath)...)
	if output, err := poster.CombinedOutput(); err != nil {
		// A missing poster only costs the feed its thumbnail.
		slog.Warn("atproto upload: poster extraction failed", "error", err, "ffmpeg_output", tailLine(output))
		os.Remove(posterPath)
	}
	return nil
}

// atpTranscodeArgs builds the baseline H.264/AAC invocation with faststart.
func atpTranscodeArgs(inputPath, outputPath string) []string {
	return []string{
		"-i", inputPath,
		"-vf", "scale='min(1280,iw)':-2",
		"-c:v", "libx264",
		"-profile:v", "baseline",
		"-level", "3.1",
		"-pix_fmt", "yuv420p",
		"-c:a", "aac",
		"-movflags", "+faststart",
		"-y",
		outputPath,
	}
}

// atpPosterArgs builds the single-frame JPEG extraction invocation.
func atpPosterArgs(videoPath, posterPath string) []string {
	return []string{
		"-ss", posterSeek,
		"-i", videoPath,
		"-frames:v", "1",
		"-vf", "scale='min(640,iw)':-2",
		"-q:v", "3",
		"-y",
		posterPath,
	}
}

// tailLine returns the last non-empty line of command output, bounded for logs.
func tailLine(out []byte) string {
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	last := strings.TrimSpace(lines[len(lines)-1])
	if len(last) > 500 {
		return last[len(last)-500:]
	}
	return last
}

package storage

import (
	"database/sql"
	"fmt"
	"strings"
	"sync"
	"time"
)

// watermarkMu serializes nextIndexWatermark so indexed_at values are strictly
// increasing within this process.
var (
	watermarkMu   sync.Mutex
	lastWatermark int64
)

// nextIndexWatermark returns a strictly increasing nanosecond timestamp used as
// atp_videos.indexed_at. Upserts and prunes share this clock, so a row committed
// while a scan is in flight always lands at or after the scan's watermark and
// therefore survives that scan's prune.
func nextIndexWatermark() int64 {
	watermarkMu.Lock()
	defer watermarkMu.Unlock()

	now := time.Now().UTC().UnixNano()
	if now <= lastWatermark {
		now = lastWatermark + 1
	}
	lastWatermark = now
	return now
}

// VideoIndexWatermark returns the watermark a feed scan must capture before it
// enumerates records. PruneATPVideos with this value can never delete a row that
// was indexed after the capture, including a concurrent upload finalize.
func (db *DB) VideoIndexWatermark() int64 {
	return nextIndexWatermark()
}

// ATPVideo indexes one published app.waffle.video record so the AT Protocol
// backend can authorize and serve its blobs without trusting the caller.
type ATPVideo struct {
	ID             string
	ConversationID string
	AuthorDID      string
	// AuthorHandle is read from atp_members and is never stored on the row.
	AuthorHandle string
	RKey         string
	RecordCID    string
	VideoCID     string
	VideoSize    int64
	// DurationMs is the published clip's duration in milliseconds, or 0 when
	// it was never measured.
	DurationMs int64
	PosterCID  string
	PosterSize int64
	CreatedAt  time.Time
}

// ATPUploadJob tracks one upload from acceptance to publication. Its ID is also
// the record key the published video record is created under.
type ATPUploadJob struct {
	ID             string
	ConversationID string
	AuthorDID      string
	Status         string
	SizeBytes      int64
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// UpsertATPVideo stores a published video record, replacing any earlier index
// row for the same (conversation, author, record key).
func (db *DB) UpsertATPVideo(v ATPVideo) error {
	_, err := db.Exec(`
		INSERT INTO atp_videos (
			id, conversation_id, author_did, rkey, record_cid,
			video_cid, video_size, duration_ms, poster_cid, poster_size, created_at, indexed_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (conversation_id, author_did, rkey) DO UPDATE SET
			record_cid  = excluded.record_cid,
			video_cid   = excluded.video_cid,
			video_size  = excluded.video_size,
			duration_ms = excluded.duration_ms,
			poster_cid  = excluded.poster_cid,
			poster_size = excluded.poster_size,
			created_at  = excluded.created_at,
			indexed_at  = excluded.indexed_at
	`,
		v.ID, v.ConversationID, v.AuthorDID, v.RKey, v.RecordCID,
		v.VideoCID, v.VideoSize, v.DurationMs, nullableString(v.PosterCID), nullableInt64(v.PosterSize), atpTimestamp(v.CreatedAt),
		nextIndexWatermark(),
	)
	if err != nil {
		return fmt.Errorf("upsert atproto video: %w", err)
	}
	return nil
}

// FinalizeATPUpload publishes one finished upload atomically: the video index
// row is committed and the upload job row is dropped in the same transaction, so
// a feed never shows the job and the published record side by side.
func (db *DB) FinalizeATPUpload(v ATPVideo, jobID string) error {
	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("finalize atproto upload: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.Exec(`
		INSERT INTO atp_videos (
			id, conversation_id, author_did, rkey, record_cid,
			video_cid, video_size, duration_ms, poster_cid, poster_size, created_at, indexed_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (conversation_id, author_did, rkey) DO UPDATE SET
			record_cid  = excluded.record_cid,
			video_cid   = excluded.video_cid,
			video_size  = excluded.video_size,
			duration_ms = excluded.duration_ms,
			poster_cid  = excluded.poster_cid,
			poster_size = excluded.poster_size,
			created_at  = excluded.created_at,
			indexed_at  = excluded.indexed_at
	`,
		v.ID, v.ConversationID, v.AuthorDID, v.RKey, v.RecordCID,
		v.VideoCID, v.VideoSize, v.DurationMs, nullableString(v.PosterCID), nullableInt64(v.PosterSize), atpTimestamp(v.CreatedAt),
		nextIndexWatermark(),
	); err != nil {
		return fmt.Errorf("finalize atproto upload: %w", err)
	}

	if _, err := tx.Exec(`DELETE FROM atp_upload_jobs WHERE id = ?`, jobID); err != nil {
		return fmt.Errorf("finalize atproto upload: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("finalize atproto upload: %w", err)
	}
	return nil
}

// GetATPVideo loads one indexed video by ID, returning sql.ErrNoRows when it does
// not exist. The author's handle is resolved from the member list, so it is empty
// for a video whose author is no longer a member.
func (db *DB) GetATPVideo(id string) (*ATPVideo, error) {
	row := db.QueryRow(`
		SELECT v.id, v.conversation_id, v.author_did, COALESCE(m.handle, ''), v.rkey,
		       v.record_cid, v.video_cid, v.video_size, v.duration_ms, v.poster_cid, v.poster_size, v.created_at
		FROM atp_videos v
		LEFT JOIN atp_members m
			ON m.conversation_id = v.conversation_id AND m.did = v.author_did
		WHERE v.id = ?
	`, id)

	v := &ATPVideo{}
	if err := scanATPVideo(row.Scan, v); err != nil {
		if err == sql.ErrNoRows {
			return nil, sql.ErrNoRows
		}
		return nil, fmt.Errorf("get atproto video: %w", err)
	}
	return v, nil
}

// scanATPVideo scans one indexed video row, tolerating a NULL poster.
func scanATPVideo(scan func(...any) error, v *ATPVideo) error {
	var posterCID sql.NullString
	var posterSize sql.NullInt64
	if err := scan(
		&v.ID, &v.ConversationID, &v.AuthorDID, &v.AuthorHandle, &v.RKey,
		&v.RecordCID, &v.VideoCID, &v.VideoSize, &v.DurationMs, &posterCID, &posterSize, &v.CreatedAt,
	); err != nil {
		return err
	}
	v.PosterCID = posterCID.String
	v.PosterSize = posterSize.Int64
	return nil
}

// DeleteATPVideo drops one indexed video row.
func (db *DB) DeleteATPVideo(id string) error {
	if _, err := db.Exec(`DELETE FROM atp_videos WHERE id = ?`, id); err != nil {
		return fmt.Errorf("delete atproto video: %w", err)
	}
	return nil
}

// PruneATPVideos drops the indexed rows one author's feed scan no longer saw. Only
// rows indexed before beforeWatermark are eligible, so an upload that finalized
// mid-scan (it stamps indexed_at at or after the watermark) is never pruned. Rows
// whose record key is in keepRKeys are kept regardless. It returns how many rows
// were deleted.
func (db *DB) PruneATPVideos(conversationID, authorDID string, keepRKeys []string, beforeWatermark int64) (int64, error) {
	tx, err := db.Begin()
	if err != nil {
		return 0, fmt.Errorf("prune atproto videos: %w", err)
	}
	defer tx.Rollback()

	rows, err := tx.Query(`
		SELECT id, rkey
		FROM atp_videos
		WHERE conversation_id = ? AND author_did = ? AND indexed_at < ?
	`, conversationID, authorDID, beforeWatermark)
	if err != nil {
		return 0, fmt.Errorf("prune atproto videos: %w", err)
	}

	keep := make(map[string]struct{}, len(keepRKeys))
	for _, rkey := range keepRKeys {
		keep[rkey] = struct{}{}
	}
	var staleIDs []string
	for rows.Next() {
		var id, rkey string
		if err := rows.Scan(&id, &rkey); err != nil {
			rows.Close()
			return 0, fmt.Errorf("prune atproto videos: %w", err)
		}
		if _, ok := keep[rkey]; !ok {
			staleIDs = append(staleIDs, id)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, fmt.Errorf("prune atproto videos: %w", err)
	}
	rows.Close()

	const chunkSize = 500
	var deleted int64
	for i := 0; i < len(staleIDs); i += chunkSize {
		end := i + chunkSize
		if end > len(staleIDs) {
			end = len(staleIDs)
		}
		chunk := staleIDs[i:end]
		args := make([]any, len(chunk))
		for j, id := range chunk {
			args[j] = id
		}
		query := `DELETE FROM atp_videos WHERE id IN (?` + strings.Repeat(",?", len(chunk)-1) + `)`
		res, err := tx.Exec(query, args...)
		if err != nil {
			return 0, fmt.Errorf("prune atproto videos: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return 0, fmt.Errorf("prune atproto videos: %w", err)
		}
		deleted += n
	}

	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("prune atproto videos: %w", err)
	}
	return deleted, nil
}

// ListATPVideos returns the videos of a conversation that its current members
// authored, newest first. Former members' videos are left out.
func (db *DB) ListATPVideos(conversationID string) ([]ATPVideo, error) {
	rows, err := db.Query(`
		SELECT v.id, v.conversation_id, v.author_did, m.handle, v.rkey,
		       v.record_cid, v.video_cid, v.video_size, v.duration_ms, v.poster_cid, v.poster_size, v.created_at
		FROM atp_videos v
		JOIN atp_members m
			ON m.conversation_id = v.conversation_id AND m.did = v.author_did
		WHERE v.conversation_id = ?
		ORDER BY v.created_at DESC, v.id DESC
	`, conversationID)
	if err != nil {
		return nil, fmt.Errorf("list atproto videos: %w", err)
	}
	defer rows.Close()

	var videos []ATPVideo
	for rows.Next() {
		v := ATPVideo{}
		if err := scanATPVideo(rows.Scan, &v); err != nil {
			return nil, fmt.Errorf("scan atproto video: %w", err)
		}
		videos = append(videos, v)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list atproto videos: %w", err)
	}
	return videos, nil
}

// CreateATPUploadJob records one accepted upload.
func (db *DB) CreateATPUploadJob(job ATPUploadJob) error {
	_, err := db.Exec(`
		INSERT INTO atp_upload_jobs (id, conversation_id, author_did, status, size_bytes)
		VALUES (?, ?, ?, ?, ?)
	`,
		job.ID, job.ConversationID, job.AuthorDID, job.Status, job.SizeBytes,
	)
	if err != nil {
		return fmt.Errorf("create atproto upload job: %w", err)
	}
	return nil
}

// GetATPUploadJob loads one upload job, returning sql.ErrNoRows when it does not
// exist.
func (db *DB) GetATPUploadJob(id string) (*ATPUploadJob, error) {
	row := db.QueryRow(`
		SELECT id, conversation_id, author_did, status, size_bytes, created_at, updated_at
		FROM atp_upload_jobs WHERE id = ?
	`, id)

	job := &ATPUploadJob{}
	if err := row.Scan(
		&job.ID, &job.ConversationID, &job.AuthorDID, &job.Status, &job.SizeBytes,
		&job.CreatedAt, &job.UpdatedAt,
	); err != nil {
		if err == sql.ErrNoRows {
			return nil, sql.ErrNoRows
		}
		return nil, fmt.Errorf("get atproto upload job: %w", err)
	}
	return job, nil
}

// UpdateATPUploadJobStatus moves an upload job to a new status.
func (db *DB) UpdateATPUploadJobStatus(id, status string) error {
	_, err := db.Exec(
		`UPDATE atp_upload_jobs SET status = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?`,
		status, id,
	)
	if err != nil {
		return fmt.Errorf("update atproto upload job status: %w", err)
	}
	return nil
}

// DeleteATPUploadJob drops one upload job row.
func (db *DB) DeleteATPUploadJob(id string) error {
	if _, err := db.Exec(`DELETE FROM atp_upload_jobs WHERE id = ?`, id); err != nil {
		return fmt.Errorf("delete atproto upload job: %w", err)
	}
	return nil
}

// ListATPUploadJobs returns the unfinished and failed upload jobs of a
// conversation that its current members authored, newest first.
func (db *DB) ListATPUploadJobs(conversationID string) ([]ATPUploadJob, error) {
	rows, err := db.Query(`
		SELECT j.id, j.conversation_id, j.author_did, j.status, j.size_bytes, j.created_at, j.updated_at
		FROM atp_upload_jobs j
		JOIN atp_members m
			ON m.conversation_id = j.conversation_id AND m.did = j.author_did
		WHERE j.conversation_id = ?
			AND j.status IN ('pending', 'processing', 'publishing', 'error')
		ORDER BY j.created_at DESC, j.id DESC
	`, conversationID)
	if err != nil {
		return nil, fmt.Errorf("list atproto upload jobs: %w", err)
	}
	defer rows.Close()

	var jobs []ATPUploadJob
	for rows.Next() {
		job := ATPUploadJob{}
		if err := rows.Scan(
			&job.ID, &job.ConversationID, &job.AuthorDID, &job.Status, &job.SizeBytes,
			&job.CreatedAt, &job.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan atproto upload job: %w", err)
		}
		jobs = append(jobs, job)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list atproto upload jobs: %w", err)
	}
	return jobs, nil
}

// FailStaleATPUploadJobs marks every in-flight upload job as failed, so a
// restart does not leave jobs that will never finish. It returns how many rows
// were marked.
func (db *DB) FailStaleATPUploadJobs() (int64, error) {
	res, err := db.Exec(`
		UPDATE atp_upload_jobs
		SET status = 'error', updated_at = CURRENT_TIMESTAMP
		WHERE status IN ('pending', 'processing', 'publishing')
	`)
	if err != nil {
		return 0, fmt.Errorf("fail stale atproto upload jobs: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("fail stale atproto upload jobs: %w", err)
	}
	return n, nil
}

// nullableString stores an empty string as NULL.
func nullableString(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// nullableInt64 stores a non-positive size as NULL.
func nullableInt64(n int64) any {
	if n <= 0 {
		return nil
	}
	return n
}

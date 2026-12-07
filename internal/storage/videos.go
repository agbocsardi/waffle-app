package storage

import (
	"database/sql"
	"fmt"
	"time"
)

type Video struct {
	ID             string
	ConversationID string
	Uploader       string
	Filename       string
	Status         string // "pending", "ready", "error"
	UploadedAt     time.Time
}

func (db *DB) CreateVideo(id, conversationID, uploader, filename string, sizeBytes int64) error {
	_, err := db.Exec(
		`INSERT INTO videos (id, conversation_id, uploader, filename, status, size_bytes) VALUES (?, ?, ?, ?, 'pending', ?)`,
		id, conversationID, uploader, filename, sizeBytes,
	)
	if err != nil {
		return fmt.Errorf("create video: %w", err)
	}
	return nil
}

func (db *DB) GetTotalStorageByUploader(username string) (int64, error) {
	var total sql.NullInt64
	err := db.QueryRow(
		`SELECT COALESCE(SUM(size_bytes), 0) FROM videos WHERE uploader = ?`,
		username,
	).Scan(&total)
	if err != nil {
		return 0, fmt.Errorf("sum storage by uploader: %w", err)
	}
	return total.Int64, nil
}

func (db *DB) UpdateVideoStatus(id, status string) error {
	_, err := db.Exec(
		`UPDATE videos SET status = ? WHERE id = ?`,
		status, id,
	)
	if err != nil {
		return fmt.Errorf("update video status: %w", err)
	}
	return nil
}

// MarkVideoReady publishes a finished video and records the size it counts
// against its uploader's quota. Returns sql.ErrNoRows if the row was deleted
// while transcoding was in flight.
func (db *DB) MarkVideoReady(id string, sizeBytes int64) error {
	res, err := db.Exec(
		`UPDATE videos SET status = 'ready', size_bytes = ? WHERE id = ?`,
		sizeBytes, id,
	)
	if err != nil {
		return fmt.Errorf("mark video ready: %w", err)
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// MarkVideoFailed fails a video and zeroes its size so a broken upload stops
// counting against its uploader's quota.
func (db *DB) MarkVideoFailed(id string) error {
	_, err := db.Exec(
		`UPDATE videos SET status = 'error', size_bytes = 0 WHERE id = ?`,
		id,
	)
	if err != nil {
		return fmt.Errorf("mark video failed: %w", err)
	}
	return nil
}

// ListPendingVideos returns every video whose transcode has not finished, so
// startup recovery can resume them.
func (db *DB) ListPendingVideos() ([]Video, error) {
	rows, err := db.Query(`
		SELECT id, conversation_id, uploader, filename, status, uploaded_at
		FROM videos
		WHERE status = 'pending'
		ORDER BY uploaded_at
	`)
	if err != nil {
		return nil, fmt.Errorf("list pending videos: %w", err)
	}
	defer rows.Close()

	var videos []Video
	for rows.Next() {
		v := Video{}
		if err := rows.Scan(&v.ID, &v.ConversationID, &v.Uploader, &v.Filename, &v.Status, &v.UploadedAt); err != nil {
			return nil, fmt.Errorf("scan pending video: %w", err)
		}
		videos = append(videos, v)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list pending videos: %w", err)
	}
	return videos, nil
}

func (db *DB) GetVideoByID(id string) (*Video, error) {
	row := db.QueryRow(`
		SELECT id, conversation_id, uploader, filename, status, uploaded_at
		FROM videos
		WHERE id = ?
	`, id)

	v := &Video{}
	if err := row.Scan(&v.ID, &v.ConversationID, &v.Uploader, &v.Filename, &v.Status, &v.UploadedAt); err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, fmt.Errorf("get video by id: %w", err)
	}
	return v, nil
}

func (db *DB) GetVideosByConversation(conversationID string) ([]Video, error) {
	rows, err := db.Query(`
		SELECT id, conversation_id, uploader, filename, status, uploaded_at
		FROM videos
		WHERE conversation_id = ?
		ORDER BY uploaded_at DESC
	`, conversationID)
	if err != nil {
		return nil, fmt.Errorf("get videos by conversation: %w", err)
	}
	defer rows.Close()

	var videos []Video
	for rows.Next() {
		v := Video{}
		if err := rows.Scan(&v.ID, &v.ConversationID, &v.Uploader, &v.Filename, &v.Status, &v.UploadedAt); err != nil {
			return nil, fmt.Errorf("scan video: %w", err)
		}
		videos = append(videos, v)
	}
	return videos, nil
}

func (db *DB) DeleteVideo(id string) error {
	_, err := db.Exec(`DELETE FROM videos WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete video: %w", err)
	}
	return nil
}

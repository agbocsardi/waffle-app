package storage

import (
	"database/sql"
	"fmt"
	"time"
)

// MarkConversationSeen records the last time a user opened a conversation,
// so later uploads can be badged as "new" for that user.
func (db *DB) MarkConversationSeen(conversationID, username string, at time.Time) error {
	_, err := db.Exec(
		`UPDATE members SET last_seen_at = ? WHERE conversation_id = ? AND username = ?`,
		at.UTC(), conversationID, username,
	)
	if err != nil {
		return fmt.Errorf("mark conversation seen: %w", err)
	}
	return nil
}

// GetLastSeen returns the last time a user opened a conversation.
// seen is false if they have never opened it (last_seen_at is NULL or no row).
func (db *DB) GetLastSeen(conversationID, username string) (time.Time, bool, error) {
	var ts sql.NullTime
	err := db.QueryRow(
		`SELECT last_seen_at FROM members WHERE conversation_id = ? AND username = ?`,
		conversationID, username,
	).Scan(&ts)
	if err == sql.ErrNoRows {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, fmt.Errorf("get last seen: %w", err)
	}
	if !ts.Valid {
		return time.Time{}, false, nil
	}
	return ts.Time, true, nil
}

// CountNewVideos returns conversation_id -> count of videos uploaded after the
// user last opened the conversation, excluding their own uploads. Conversations
// with no last_seen_at are treated as not-new (deploy-safe: existing content is
// not flooded as "new").
func (db *DB) CountNewVideos(username string) (map[string]int, error) {
	rows, err := db.Query(`
		SELECT v.conversation_id, COUNT(*) AS new_count
		FROM videos v
		JOIN members m ON m.conversation_id = v.conversation_id AND m.username = ?
		WHERE m.last_seen_at IS NOT NULL
		  AND v.uploader != ?
		  AND v.uploaded_at > m.last_seen_at
		GROUP BY v.conversation_id
	`, username, username)
	if err != nil {
		return nil, fmt.Errorf("count new videos: %w", err)
	}
	defer rows.Close()

	counts := make(map[string]int)
	for rows.Next() {
		var convID string
		var count int
		if err := rows.Scan(&convID, &count); err != nil {
			return nil, fmt.Errorf("scan new video count: %w", err)
		}
		counts[convID] = count
	}
	return counts, nil
}

// GetSeenTimes returns conversation_id -> last open time for every conversation
// the user has opened at least once. Conversations never opened are absent.
func (db *DB) GetSeenTimes(username string) (map[string]time.Time, error) {
	rows, err := db.Query(
		`SELECT conversation_id, last_seen_at FROM members WHERE username = ? AND last_seen_at IS NOT NULL`,
		username,
	)
	if err != nil {
		return nil, fmt.Errorf("get seen times: %w", err)
	}
	defer rows.Close()

	times := make(map[string]time.Time)
	for rows.Next() {
		var convID string
		var at time.Time
		if err := rows.Scan(&convID, &at); err != nil {
			return nil, fmt.Errorf("scan seen time: %w", err)
		}
		times[convID] = at
	}
	return times, nil
}

package videos

import (
	"fmt"
	"waffle-app/internal/storage"
)

// Quota enforces a per-user total storage limit for uploaded videos.
type Quota struct {
	db    *storage.DB
	limit int64
}

// NewQuota creates a quota checker with the given byte limit.
func NewQuota(db *storage.DB, limit int64) *Quota {
	if limit < 0 {
		limit = 0
	}
	return &Quota{db: db, limit: limit}
}

// Check reports whether adding sizeBytes would exceed the user's quota.
// It returns the current usage even when the check fails.
func (q *Quota) Check(username string, sizeBytes int64) (bool, int64, error) {
	used, err := q.db.GetTotalStorageByUploader(username)
	if err != nil {
		return false, 0, fmt.Errorf("get storage usage: %w", err)
	}
	if used+sizeBytes > q.limit {
		return false, used, nil
	}
	return true, used, nil
}

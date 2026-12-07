// Package waffle holds the Waffle data model shared by the iOS and Android
// apps: the space type and record schemas Waffle writes into AT Protocol
// spaces, and the conversation rules (kinds, roles, titles, permissions, feed
// and unread counts) both apps must apply the same way.
package waffle

import (
	"encoding/json"

	"github.com/agbocsardi/waffle-app/core/atproto/spaces"
)

const (
	// CollectionVideo is the space record collection holding video posts.
	CollectionVideo = "app.waffle.video"
	// SpaceType is the space type used for one Waffle conversation.
	SpaceType = "app.waffle.conversation"
	// VideoMimeType is the only streamable video type Waffle publishes.
	VideoMimeType = "video/mp4"
	// maxDurationMs is the longest plausible clip duration; anything longer is
	// treated as unknown.
	maxDurationMs = 24 * 60 * 60 * 1000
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

func decodeDurationMs(raw json.RawMessage) int64 {
	if len(raw) == 0 {
		return 0
	}
	var ms int64
	if err := json.Unmarshal(raw, &ms); err != nil || ms <= 0 || ms > maxDurationMs {
		return 0
	}
	return ms
}

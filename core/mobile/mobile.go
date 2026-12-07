// Package mobile is the gomobile-bindable facade over the Waffle core. Its
// exported signatures must stay within the types gomobile binds (strings,
// numbers, []byte, bool, error, structs of those and pointers to them), so it
// stays a thin wrapper over the real packages rather than holding logic.
package mobile

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/agbocsardi/waffle-app/core/blob"
	"github.com/agbocsardi/waffle-app/core/waffle"
)

// coreVersion is the bundled core version the native apps display.
const coreVersion = "0.1.0"

// VideoInfo is the flat form of a waffle.VideoRecord the apps can consume
// without touching Go types.
type VideoInfo struct {
	CreatedAt  string
	VideoCID   string
	VideoSize  int64
	PosterCID  string
	DurationMs int64
}

// Version reports the bundled core version.
func Version() string {
	return coreVersion
}

// CIDForRaw returns the raw CIDv1 of data.
func CIDForRaw(data []byte) (string, error) {
	return blob.CIDForRaw(bytes.NewReader(data))
}

// ParseVideoRecord decodes an app.waffle.video record from untrusted
// repository data.
func ParseVideoRecord(raw []byte) (*VideoInfo, error) {
	var record waffle.VideoRecord
	if err := json.Unmarshal(raw, &record); err != nil {
		return nil, err
	}
	if record.Type != waffle.CollectionVideo {
		return nil, fmt.Errorf("mobile: record type %q is not %s", record.Type, waffle.CollectionVideo)
	}
	if err := blob.ValidateCID(record.Video.Ref.Link); err != nil {
		return nil, fmt.Errorf("mobile: video blob: %w", err)
	}
	info := &VideoInfo{
		CreatedAt:  record.CreatedAt,
		VideoCID:   record.Video.Ref.Link,
		VideoSize:  record.Video.Size,
		DurationMs: record.DurationMs,
	}
	// The poster is optional, so a broken one is dropped rather than failing
	// the whole record.
	if record.Poster != nil && blob.ValidateCID(record.Poster.Ref.Link) == nil {
		info.PosterCID = record.Poster.Ref.Link
	}
	return info, nil
}

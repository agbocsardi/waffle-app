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
	CreatedAt string
	// MediaKind is "plain", "encrypted" or "unknown". Only plain media has
	// blob references to play.
	MediaKind    string
	VideoCID     string
	VideoSize    int64
	PosterCID    string
	DurationMs   int64
	AspectWidth  int64
	AspectHeight int64
	Alt          string
	// SegmentCount is the number of encrypted segments; zero for other media.
	SegmentCount int64
	// Playable reports whether this build can play the media: plain media with
	// a valid video blob, or encrypted media of the scheme the core implements.
	Playable bool
}

// Version reports the bundled core version.
func Version() string {
	return coreVersion
}

// CIDForRaw returns the raw CIDv1 of data.
func CIDForRaw(data []byte) (string, error) {
	return blob.CIDForRaw(bytes.NewReader(data))
}

// ParseVideoRecord decodes an app.waffle.temp.video record from untrusted
// repository data and flattens it for the apps. Media the core cannot play is
// returned with MediaKind set and Playable false, not as an error.
func ParseVideoRecord(raw []byte) (*VideoInfo, error) {
	var record waffle.VideoRecord
	if err := json.Unmarshal(raw, &record); err != nil {
		return nil, err
	}
	if err := record.Validate(); err != nil {
		return nil, fmt.Errorf("mobile: %w", err)
	}
	info := &VideoInfo{
		CreatedAt:    record.CreatedAt,
		MediaKind:    record.Media.Kind,
		DurationMs:   record.DurationMs,
		Alt:          record.Alt,
		SegmentCount: int64(len(record.Media.Segments)),
		Playable:     record.Media.Playable(),
	}
	if record.AspectRatio != nil {
		info.AspectWidth = record.AspectRatio.Width
		info.AspectHeight = record.AspectRatio.Height
	}
	if record.Media.Kind == waffle.MediaKindPlain {
		info.VideoCID = record.Media.Video.Ref.Link
		info.VideoSize = record.Media.Video.Size
		if record.Media.Poster != nil {
			info.PosterCID = record.Media.Poster.Ref.Link
		}
	}
	return info, nil
}

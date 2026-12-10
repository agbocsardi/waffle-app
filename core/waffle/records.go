// Package waffle holds the Waffle data model shared by the iOS and Android
// apps: the space type and record schemas Waffle writes into AT Protocol
// spaces, and the conversation rules (kinds, roles, titles, permissions, feed
// and unread counts) both apps must apply the same way.
package waffle

import (
	"bytes"
	"encoding/json"
	"fmt"
	"unicode/utf8"

	"github.com/agbocsardi/waffle-app/core/atproto/spaces"
	"github.com/agbocsardi/waffle-app/core/blob"
)

const (
	// CollectionVideo is the space record collection holding video posts.
	CollectionVideo = "app.waffle.temp.video"
	// SpaceType is the space type used for one Waffle conversation.
	SpaceType = "app.waffle.temp.conversation"
	// VideoMimeType is the only streamable video type Waffle publishes.
	VideoMimeType = "video/mp4"

	// TypePlainMedia is the $type of unencrypted media.
	TypePlainMedia = "app.waffle.temp.defs#plainMedia"
	// TypeEncryptedMedia is the $type of end-to-end encrypted media. Its real
	// shape is still undecided, so only the type is recognised.
	TypeEncryptedMedia = "app.waffle.temp.defs#encryptedMedia"

	// MediaKindPlain is unencrypted media the core can read.
	MediaKindPlain = "plain"
	// MediaKindEncrypted is recognised encrypted media the core does not
	// decode yet.
	MediaKindEncrypted = "encrypted"
	// MediaKindUnknown is media of a type this build does not know. The record
	// still decodes; callers can tell it is not playable.
	MediaKindUnknown = "unknown"

	// MaxDurationMs is the longest plausible clip duration; anything longer is
	// treated as unknown.
	MaxDurationMs = 24 * 60 * 60 * 1000
	// maxAltBytes and maxAltGraphemes mirror the lexicon's alt limits.
	maxAltBytes     = 10000
	maxAltGraphemes = 1000
	// maxVideoBytes and maxPosterBytes mirror the lexicon's plainMedia blob
	// maxSize limits.
	maxVideoBytes  = 100000000
	maxPosterBytes = 1000000
)

// Media is the record's open media union, decoded to the shape the core can
// use. Kind says which member it is; only plain media carries blob references.
type Media struct {
	// Kind is one of MediaKindPlain, MediaKindEncrypted or MediaKindUnknown.
	Kind string
	// Video is the video blob of plain media; zero for other kinds.
	Video spaces.BlobRef
	// Poster is the optional still frame of plain media.
	Poster *spaces.BlobRef
}

// AspectRatio is the video's width and height, for laying out the player
// before it loads.
type AspectRatio struct {
	Width  int64 `json:"width"`
	Height int64 `json:"height"`
}

// CleanDurationMs returns a clip duration to store: ms when it is a plausible
// duration, zero when it is not. Duration is cosmetic, so an unusable value is
// dropped rather than rejected, whether it arrived in a record or from a
// recording on this device.
func CleanDurationMs(ms int64) int64 {
	if ms <= 0 || ms > MaxDurationMs {
		return 0
	}
	return ms
}

// CleanAspect returns an aspect ratio to store: width and height when both are
// positive, zero for both when either is not. Like CleanDurationMs, it is a
// cosmetic field, so an unusable value is dropped rather than rejected.
func CleanAspect(width, height int64) (int64, int64) {
	if width <= 0 || height <= 0 {
		return 0, 0
	}
	return width, height
}

// VideoRecord is the app.waffle.temp.video record stored in a space.
type VideoRecord struct {
	Type      string `json:"$type"`
	CreatedAt string `json:"createdAt"`
	Media     Media  `json:"media"`
	// DurationMs is the clip's duration in milliseconds. It is optional and
	// purely cosmetic, so a malformed value never fails the whole record.
	DurationMs int64 `json:"durationMs,omitempty"`
	// AspectRatio is optional and cosmetic; a malformed value is dropped.
	AspectRatio *AspectRatio `json:"aspectRatio,omitempty"`
	// Alt is the accessibility description, optional and cosmetic; a value
	// over the lexicon's limits is dropped.
	Alt string `json:"alt,omitempty"`
}

// UnmarshalJSON decodes a video record while forgiving its optional cosmetic
// fields. Records come from untrusted repositories: a broken duration, aspect
// ratio or alt in an otherwise valid record must not make its video
// unreadable.
func (v *VideoRecord) UnmarshalJSON(data []byte) error {
	aux := struct {
		Type        string          `json:"$type"`
		CreatedAt   string          `json:"createdAt"`
		Media       Media           `json:"media"`
		DurationMs  json.RawMessage `json:"durationMs"`
		AspectRatio json.RawMessage `json:"aspectRatio"`
		Alt         json.RawMessage `json:"alt"`
	}{}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	v.Type = aux.Type
	v.CreatedAt = aux.CreatedAt
	v.Media = aux.Media
	v.DurationMs = decodeDurationMs(aux.DurationMs)
	v.AspectRatio = decodeAspectRatio(aux.AspectRatio)
	v.Alt = decodeAlt(aux.Alt)
	return nil
}

// Validate reports whether the record is one this build may act on: the video
// collection with media present, and plain media that is a valid, playable
// video blob. Unknown or encrypted media is accepted because the union is open;
// callers tell whether it is playable from Media.Kind.
func (v VideoRecord) Validate() error {
	if v.Type != CollectionVideo {
		return fmt.Errorf("waffle: record type %q is not %s", v.Type, CollectionVideo)
	}
	if v.Media.Kind == "" {
		return fmt.Errorf("waffle: record has no media")
	}
	if v.Media.Kind != MediaKindPlain {
		return nil
	}
	if err := blob.ValidateCID(v.Media.Video.Ref.Link); err != nil {
		return fmt.Errorf("waffle: video blob: %w", err)
	}
	if v.Media.Video.MimeType != VideoMimeType {
		return fmt.Errorf("waffle: video blob mime %q is not %s", v.Media.Video.MimeType, VideoMimeType)
	}
	if size := v.Media.Video.Size; size <= 0 || size > maxVideoBytes {
		return fmt.Errorf("waffle: video blob size %d is outside (0, %d]", size, maxVideoBytes)
	}
	return nil
}

// UnmarshalJSON decodes the media union by its $type. The union is open, so an
// unknown or missing $type becomes MediaKindUnknown and the rest of the record
// still decodes; only a media value that is not a JSON object is an error.
func (m *Media) UnmarshalJSON(data []byte) error {
	// A null media is not a union member: leave the zero kind so Validate
	// rejects the record for its missing required field.
	if string(bytes.TrimSpace(data)) == "null" {
		return nil
	}
	var envelope struct {
		Type   string          `json:"$type"`
		Video  json.RawMessage `json:"video"`
		Poster json.RawMessage `json:"poster"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil {
		return err
	}
	switch envelope.Type {
	case TypePlainMedia:
		m.Kind = MediaKindPlain
		m.Video = decodeBlobRef(envelope.Video)
		m.Poster = decodeBlobRefPtr(envelope.Poster)
		// The poster is optional, so a broken one is dropped rather than
		// failing the whole record.
		if m.Poster != nil && !validPoster(*m.Poster) {
			m.Poster = nil
		}
	case TypeEncryptedMedia:
		m.Kind = MediaKindEncrypted
	default:
		m.Kind = MediaKindUnknown
	}
	return nil
}

// MarshalJSON writes the media union back in the record's shape. Unknown media
// is written without a $type, which decodes as unknown again.
func (m Media) MarshalJSON() ([]byte, error) {
	switch m.Kind {
	case MediaKindPlain:
		return json.Marshal(struct {
			Type   string          `json:"$type"`
			Video  spaces.BlobRef  `json:"video"`
			Poster *spaces.BlobRef `json:"poster,omitempty"`
		}{TypePlainMedia, m.Video, m.Poster})
	case MediaKindEncrypted:
		return json.Marshal(struct {
			Type string `json:"$type"`
		}{TypeEncryptedMedia})
	default:
		return []byte("{}"), nil
	}
}

// validPoster applies the lexicon's poster blob constraints: a canonical CID,
// JPEG or WebP, and a size in (0, maxPosterBytes].
func validPoster(ref spaces.BlobRef) bool {
	if blob.ValidateCID(ref.Ref.Link) != nil {
		return false
	}
	if ref.MimeType != "image/jpeg" && ref.MimeType != "image/webp" {
		return false
	}
	return ref.Size > 0 && ref.Size <= maxPosterBytes
}

func decodeBlobRef(raw json.RawMessage) spaces.BlobRef {
	var ref spaces.BlobRef
	if len(raw) == 0 {
		return ref
	}
	// A malformed member leaves the zero blob, which Validate rejects for the
	// required video blob.
	_ = json.Unmarshal(raw, &ref)
	return ref
}

func decodeBlobRefPtr(raw json.RawMessage) *spaces.BlobRef {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	ref := decodeBlobRef(raw)
	return &ref
}

func decodeDurationMs(raw json.RawMessage) int64 {
	if len(raw) == 0 {
		return 0
	}
	var ms int64
	if err := json.Unmarshal(raw, &ms); err != nil {
		return 0
	}
	return CleanDurationMs(ms)
}

// decodeAspectRatio keeps the value only when both sides are positive
// integers; anything else is dropped, since the field is cosmetic.
func decodeAspectRatio(raw json.RawMessage) *AspectRatio {
	if len(raw) == 0 {
		return nil
	}
	var sides struct {
		Width  json.RawMessage `json:"width"`
		Height json.RawMessage `json:"height"`
	}
	if err := json.Unmarshal(raw, &sides); err != nil {
		return nil
	}
	width, ok := decodePositiveInt(sides.Width)
	if !ok {
		return nil
	}
	height, ok := decodePositiveInt(sides.Height)
	if !ok {
		return nil
	}
	width, height = CleanAspect(width, height)
	if width == 0 {
		return nil
	}
	return &AspectRatio{Width: width, Height: height}
}

// decodePositiveInt accepts only a JSON integer above zero.
func decodePositiveInt(raw json.RawMessage) (int64, bool) {
	if len(raw) == 0 {
		return 0, false
	}
	var value int64
	if err := json.Unmarshal(raw, &value); err != nil || value <= 0 {
		return 0, false
	}
	return value, true
}

// decodeAlt keeps the description only within the lexicon's limits; a broken
// one is dropped, since the field is cosmetic. Graphemes are counted as runes:
// the Go standard library has no grapheme segmentation, so a value made of
// combining sequences can be dropped more readily than strictly required. With
// rune counting the grapheme limit always fires first for valid UTF-8 text, so
// maxLength is kept only as the lexicon's other hard bound.
func decodeAlt(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var alt string
	if err := json.Unmarshal(raw, &alt); err != nil {
		return ""
	}
	if len(alt) > maxAltBytes || utf8.RuneCountInString(alt) > maxAltGraphemes {
		return ""
	}
	return alt
}

// Package waffle holds the Waffle data model shared by the iOS and Android
// apps: the space type and record schemas Waffle writes into AT Protocol
// spaces, and the conversation rules (kinds, roles, titles, permissions, feed
// and unread counts) both apps must apply the same way.
package waffle

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"unicode/utf8"

	"github.com/agbocsardi/waffle-app/core/atproto/spaces"
	"github.com/agbocsardi/waffle-app/core/blob"
	"github.com/agbocsardi/waffle-app/core/media"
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
	// TypeEncryptedMedia is the $type of end-to-end encrypted media: an init
	// blob, an ordered list of segments and an optional poster, each sealed
	// under one content key (spec/media.md).
	TypeEncryptedMedia = "app.waffle.temp.defs#encryptedMedia"

	// MediaKindPlain is unencrypted media the core can read.
	MediaKindPlain = "plain"
	// MediaKindEncrypted is encrypted media. The core decodes and validates its
	// blob list; Media.Playable tells whether it knows the scheme.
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

	// octetStreamMime is the mime of every encrypted blob.
	octetStreamMime = "application/octet-stream"
	// maxInitBytes, maxSegmentBytes and maxEncryptedPosterBytes mirror the
	// lexicon's encryptedMedia and encryptedSegment blob maxSize limits.
	maxInitBytes            = 200000
	maxSegmentBytes         = 5000000
	maxEncryptedPosterBytes = 1100000
	// maxSegments mirrors the lexicon's segments array bounds.
	maxSegments = 1000
	// maxSchemeBytes mirrors the lexicon's scheme maxLength.
	maxSchemeBytes = 256
	// minSegmentDurationMs and maxSegmentDurationMs mirror encryptedSegment's
	// durationMs bounds.
	minSegmentDurationMs = 1
	maxSegmentDurationMs = 60000
	// maxKeyRefBytes and maxWrappedKeyBytes mirror the lexicon's placeholder
	// key fields' maxLength.
	maxKeyRefBytes     = 512
	maxWrappedKeyBytes = 512
)

// Media is the record's open media union, decoded to the shape the core can
// use. Kind says which member it is. Plain media carries a single video blob;
// encrypted media carries an init blob and the ordered segment list.
//
// WrappedKey and KeyRef are placeholders for how readers obtain the content
// key; their meaning is defined by spec/group-keys.md.
type Media struct {
	// Kind is one of MediaKindPlain, MediaKindEncrypted or MediaKindUnknown.
	Kind string
	// Video is the video blob of plain media; zero for other kinds.
	Video spaces.BlobRef
	// Poster is the optional still frame: a JPEG or WebP blob for plain media,
	// an octet-stream blob for encrypted media.
	Poster *spaces.BlobRef

	// Scheme is the encryption scheme of encrypted media. Media.Playable is
	// true only for the scheme this build implements.
	Scheme string
	// Init is the encrypted fragmented-MP4 init blob of encrypted media.
	Init spaces.BlobRef
	// Segments are the encrypted segments of encrypted media, in play order.
	Segments []Segment
	// KeyRef names the group key the content key is wrapped under; placeholder.
	KeyRef string
	// WrappedKey is the content key wrapped under KeyRef; placeholder.
	WrappedKey []byte
}

// Segment is one encrypted segment of a video.
type Segment struct {
	Blob       spaces.BlobRef
	DurationMs int64
}

// Playable reports whether this build can play the media: a plain video blob
// that passes its checks, or encrypted media of the scheme this build
// implements with a valid init and segment list. Unknown media and other
// schemes decode but are not playable.
func (m Media) Playable() bool {
	switch m.Kind {
	case MediaKindPlain:
		return validateBlob(m.Video, VideoMimeType, maxVideoBytes) == nil
	case MediaKindEncrypted:
		return m.Scheme == media.Scheme && m.validateEncrypted() == nil
	}
	return false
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
// collection with media present, plain media that is a valid, playable video
// blob, and encrypted media within the lexicon's blob and duration limits.
// Unknown media is accepted because the union is open, and so is encrypted
// media of a scheme this build does not implement; callers tell whether the
// media is playable from Media.Playable.
func (v VideoRecord) Validate() error {
	if v.Type != CollectionVideo {
		return fmt.Errorf("waffle: record type %q is not %s", v.Type, CollectionVideo)
	}
	switch v.Media.Kind {
	case "":
		return fmt.Errorf("waffle: record has no media")
	case MediaKindPlain:
		if err := validateBlob(v.Media.Video, VideoMimeType, maxVideoBytes); err != nil {
			return fmt.Errorf("waffle: video blob: %w", err)
		}
	case MediaKindEncrypted:
		// The fields and their lexicon limits are the same for every scheme, so
		// the shape is checked whatever the scheme; a scheme this build does not
		// know only makes the media unplayable.
		if err := v.Media.validateEncrypted(); err != nil {
			return fmt.Errorf("waffle: encrypted media: %w", err)
		}
	}
	return nil
}

// validateBlob checks a blob against a mime and a maxSize from the lexicon.
func validateBlob(ref spaces.BlobRef, mime string, maxSize int64) error {
	if err := blob.ValidateCID(ref.Ref.Link); err != nil {
		return err
	}
	if ref.MimeType != mime {
		return fmt.Errorf("mime %q is not %s", ref.MimeType, mime)
	}
	if size := ref.Size; size <= 0 || size > maxSize {
		return fmt.Errorf("size %d is outside (0, %d]", size, maxSize)
	}
	return nil
}

// validateEncrypted checks the init and segment list of encrypted media. Every
// value is required data, so a bad one rejects the whole record instead of
// being dropped. The limits come from the lexicon and hold for every scheme.
func (m Media) validateEncrypted() error {
	if m.Scheme == "" || len(m.Scheme) > maxSchemeBytes {
		return fmt.Errorf("scheme of %d bytes is outside [1, %d]", len(m.Scheme), maxSchemeBytes)
	}
	if err := validateBlob(m.Init, octetStreamMime, maxInitBytes); err != nil {
		return fmt.Errorf("init blob: %w", err)
	}
	if n := len(m.Segments); n < 1 || n > maxSegments {
		return fmt.Errorf("%d segments is outside [1, %d]", n, maxSegments)
	}
	for i, segment := range m.Segments {
		if segment.DurationMs < minSegmentDurationMs || segment.DurationMs > maxSegmentDurationMs {
			return fmt.Errorf("segment %d duration %d is outside [%d, %d]",
				i, segment.DurationMs, minSegmentDurationMs, maxSegmentDurationMs)
		}
		if err := validateBlob(segment.Blob, octetStreamMime, maxSegmentBytes); err != nil {
			return fmt.Errorf("segment %d blob: %w", i, err)
		}
	}
	return nil
}

// UnmarshalJSON decodes the media union by its $type. The union is open, so an
// unknown or missing $type becomes MediaKindUnknown and the rest of the record
// still decodes; only a media value that is not a JSON object is an error. A
// malformed member of a known member decodes to its zero value, which Validate
// rejects when it is required data.
func (m *Media) UnmarshalJSON(data []byte) error {
	// A null media is not a union member: leave the zero kind so Validate
	// rejects the record for its missing required field.
	if string(bytes.TrimSpace(data)) == "null" {
		return nil
	}
	var envelope struct {
		Type       string          `json:"$type"`
		Video      json.RawMessage `json:"video"`
		Poster     json.RawMessage `json:"poster"`
		Scheme     json.RawMessage `json:"scheme"`
		Init       json.RawMessage `json:"init"`
		Segments   json.RawMessage `json:"segments"`
		KeyRef     json.RawMessage `json:"keyRef"`
		WrappedKey json.RawMessage `json:"wrappedKey"`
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
		if m.Poster != nil && !validPoster(*m.Poster, MediaKindPlain) {
			m.Poster = nil
		}
	case TypeEncryptedMedia:
		m.Kind = MediaKindEncrypted
		m.Scheme = decodeString(envelope.Scheme)
		m.Init = decodeBlobRef(envelope.Init)
		m.Segments = decodeSegments(envelope.Segments)
		m.Poster = decodeBlobRefPtr(envelope.Poster)
		if m.Poster != nil && !validPoster(*m.Poster, MediaKindEncrypted) {
			m.Poster = nil
		}
		m.KeyRef = decodeString(envelope.KeyRef)
		// Both placeholder key fields are optional and not yet defined, so a
		// broken one is dropped like a cosmetic field: the reader simply has
		// no key.
		if len(m.KeyRef) > maxKeyRefBytes {
			m.KeyRef = ""
		}
		m.WrappedKey = decodeBytes(envelope.WrappedKey)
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
		type segmentJSON struct {
			Blob       spaces.BlobRef `json:"blob"`
			DurationMs int64          `json:"durationMs"`
		}
		segments := make([]segmentJSON, len(m.Segments))
		for i, segment := range m.Segments {
			segments[i] = segmentJSON{segment.Blob, segment.DurationMs}
		}
		var wrappedKey *atprotoBytes
		if m.WrappedKey != nil {
			// Standard base64 without padding: Go atproto tooling reads it
			// unpadded and fails on padding.
			wrappedKey = &atprotoBytes{base64.RawStdEncoding.EncodeToString(m.WrappedKey)}
		}
		return json.Marshal(struct {
			Type       string          `json:"$type"`
			Scheme     string          `json:"scheme"`
			Init       spaces.BlobRef  `json:"init"`
			Segments   []segmentJSON   `json:"segments"`
			Poster     *spaces.BlobRef `json:"poster,omitempty"`
			KeyRef     string          `json:"keyRef,omitempty"`
			WrappedKey *atprotoBytes   `json:"wrappedKey,omitempty"`
		}{TypeEncryptedMedia, m.Scheme, m.Init, segments, m.Poster, m.KeyRef, wrappedKey})
	default:
		return []byte("{}"), nil
	}
}

// atprotoBytes is the JSON form of an atproto `bytes` value.
type atprotoBytes struct {
	Bytes string `json:"$bytes"`
}

// validPoster applies the lexicon's poster blob constraints: a canonical CID,
// the mime of its media kind and a size in (0, that kind's maxSize].
func validPoster(ref spaces.BlobRef, kind string) bool {
	if kind == MediaKindEncrypted {
		return validateBlob(ref, octetStreamMime, maxEncryptedPosterBytes) == nil
	}
	if blob.ValidateCID(ref.Ref.Link) != nil {
		return false
	}
	if ref.MimeType != "image/jpeg" && ref.MimeType != "image/webp" {
		return false
	}
	return ref.Size > 0 && ref.Size <= maxPosterBytes
}

// decodeSegments decodes the encrypted segment list. A malformed list, or one
// longer than the lexicon allows, decodes as no segments; Validate then rejects
// the record because the list, the blobs and durationMs are required data. The
// list is read one entry at a time and abandoned past maxSegments, so an
// oversized untrusted list never becomes a slice of that size.
func decodeSegments(raw json.RawMessage) []Segment {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('[') {
		return nil
	}
	segments := []Segment{}
	for dec.More() {
		if len(segments) == maxSegments {
			return nil
		}
		var item struct {
			Blob       json.RawMessage `json:"blob"`
			DurationMs int64           `json:"durationMs"`
		}
		if err := dec.Decode(&item); err != nil {
			return nil
		}
		segments = append(segments, Segment{Blob: decodeBlobRef(item.Blob), DurationMs: item.DurationMs})
	}
	if _, err := dec.Token(); err != nil {
		return nil
	}
	return segments
}

// decodeString keeps a string member; anything else is dropped.
func decodeString(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return ""
	}
	return value
}

// decodeBytes decodes an atproto `bytes` value, {"$bytes": "<standard base64>"},
// padded or not (the atproto data model uses RFC 4648 §4 base64, and writers
// differ on padding). A value that is not that shape, is not standard base64 or
// exceeds the lexicon's maxLength is dropped, since the wrap is a placeholder
// and the record is still readable without it.
func decodeBytes(raw json.RawMessage) []byte {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var wrapper struct {
		Bytes *string `json:"$bytes"`
	}
	if err := json.Unmarshal(raw, &wrapper); err != nil || wrapper.Bytes == nil {
		return nil
	}
	decoded, err := base64.StdEncoding.DecodeString(*wrapper.Bytes)
	if err != nil {
		decoded, err = base64.RawStdEncoding.DecodeString(*wrapper.Bytes)
	}
	if err != nil || len(decoded) > maxWrappedKeyBytes {
		return nil
	}
	return decoded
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

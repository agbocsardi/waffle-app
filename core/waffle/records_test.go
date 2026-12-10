package waffle

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/agbocsardi/waffle-app/core/blob"
)

func cidOf(t *testing.T, s string) string {
	t.Helper()
	cid, err := blob.CIDForRaw(bytes.NewReader([]byte(s)))
	if err != nil {
		t.Fatalf("blob.CIDForRaw: %v", err)
	}
	return cid
}

func blobJSON(cid, mime string, size int64) string {
	return `{"$type":"blob","ref":{"$link":"` + cid + `"},"mimeType":"` + mime +
		`","size":` + strconv.FormatInt(size, 10) + `}`
}

// plainRecord builds a plausible app.waffle.temp.video record. extras are
// appended as further members of the record object.
func plainRecord(t *testing.T, videoMIME string, poster *string, extras string) []byte {
	t.Helper()
	media := `{"$type":"` + TypePlainMedia + `","video":` + blobJSON(cidOf(t, "video"), videoMIME, 1234)
	if poster != nil {
		media += `,"poster":` + *poster
	}
	media += `}`
	return []byte(`{"$type":"` + CollectionVideo + `","createdAt":"2026-01-01T00:00:00Z",` +
		`"media":` + media + extras + `}`)
}

func decodeRecord(t *testing.T, raw []byte) VideoRecord {
	t.Helper()
	var record VideoRecord
	if err := json.Unmarshal(raw, &record); err != nil {
		t.Fatalf("unmarshal record: %v", err)
	}
	return record
}

func TestVideoRecordPlainRoundTrip(t *testing.T) {
	poster := blobJSON(cidOf(t, "poster"), "image/jpeg", 56)
	raw := plainRecord(t, VideoMimeType, &poster, `,"durationMs":42000,"aspectRatio":{"width":9,"height":16},"alt":"a cat on a keyboard"`)

	record := decodeRecord(t, raw)
	if err := record.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if record.Media.Kind != MediaKindPlain {
		t.Fatalf("Media.Kind = %q, want %q", record.Media.Kind, MediaKindPlain)
	}
	if record.Media.Video.MimeType != VideoMimeType {
		t.Fatalf("Media.Video.MimeType = %q", record.Media.Video.MimeType)
	}
	if record.Media.Poster == nil || record.Media.Poster.MimeType != "image/jpeg" {
		t.Fatalf("Media.Poster = %+v, want a jpeg poster", record.Media.Poster)
	}
	if record.DurationMs != 42000 {
		t.Fatalf("DurationMs = %d, want 42000", record.DurationMs)
	}
	if record.AspectRatio == nil || record.AspectRatio.Width != 9 || record.AspectRatio.Height != 16 {
		t.Fatalf("AspectRatio = %+v, want 9x16", record.AspectRatio)
	}
	if record.Alt != "a cat on a keyboard" {
		t.Fatalf("Alt = %q", record.Alt)
	}

	// A record the core reads must marshal back to the same shape it read.
	again, err := json.Marshal(record)
	if err != nil {
		t.Fatalf("marshal record: %v", err)
	}
	if got := decodeRecord(t, again); !equalRecords(got, record) {
		t.Fatalf("round trip lost data:\n got %+v\nwant %+v", got, record)
	}
}

func equalRecords(a, b VideoRecord) bool {
	aAt, bAt := a.AspectRatio, b.AspectRatio
	if (aAt == nil) != (bAt == nil) || (aAt != nil && *aAt != *bAt) {
		return false
	}
	aP, bP := a.Media.Poster, b.Media.Poster
	if (aP == nil) != (bP == nil) || (aP != nil && *aP != *bP) {
		return false
	}
	return a.Type == b.Type &&
		a.CreatedAt == b.CreatedAt &&
		a.DurationMs == b.DurationMs &&
		a.Alt == b.Alt &&
		a.Media.Kind == b.Media.Kind &&
		a.Media.Video == b.Media.Video
}

func TestVideoRecordPlainPosterOptional(t *testing.T) {
	record := decodeRecord(t, plainRecord(t, VideoMimeType, nil, ""))
	if err := record.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if record.Media.Poster != nil {
		t.Fatalf("Media.Poster = %+v, want nil", record.Media.Poster)
	}
}

func TestVideoRecordDropsInvalidPoster(t *testing.T) {
	poster := `{"$type":"blob","ref":{"$link":"not-a-cid"},"mimeType":"image/jpeg","size":56}`
	record := decodeRecord(t, plainRecord(t, VideoMimeType, &poster, ""))
	if record.Media.Poster != nil {
		t.Fatalf("Media.Poster = %+v, want nil for an invalid poster", record.Media.Poster)
	}
	// An unusable poster never makes the video itself unreadable.
	if err := record.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
}

func TestVideoRecordRejectsInvalidVideoCID(t *testing.T) {
	for name, link := range map[string]string{
		"missing":   "",
		"malformed": "bafkrei-video",
		"traversal": "../etc/passwd",
	} {
		t.Run(name, func(t *testing.T) {
			media := `{"$type":"` + TypePlainMedia + `","video":` + blobJSON(link, VideoMimeType, 1) + `}`
			raw := []byte(`{"$type":"` + CollectionVideo + `","createdAt":"2026-01-01T00:00:00Z","media":` + media + `}`)
			if err := decodeRecord(t, raw).Validate(); err == nil {
				t.Fatal("Validate accepted an invalid video CID")
			}
		})
	}
}

func TestVideoRecordRejectsWrongVideoMime(t *testing.T) {
	for _, mime := range []string{"image/jpeg", "video/webm", ""} {
		raw := plainRecord(t, mime, nil, "")
		if err := decodeRecord(t, raw).Validate(); err == nil {
			t.Fatalf("Validate accepted video mime %q", mime)
		}
	}
}

func TestVideoRecordEncryptedMedia(t *testing.T) {
	media := `{"$type":"` + TypeEncryptedMedia + `","scheme":"app.waffle.temp.defs#schemeSegmentedAesGcmV1",` +
		`"video":` + blobJSON(cidOf(t, "ciphertext"), "application/octet-stream", 2048) + `}`
	raw := []byte(`{"$type":"` + CollectionVideo + `","createdAt":"2026-01-01T00:00:00Z","media":` + media + `}`)

	record := decodeRecord(t, raw)
	if record.Media.Kind != MediaKindEncrypted {
		t.Fatalf("Media.Kind = %q, want %q", record.Media.Kind, MediaKindEncrypted)
	}
	if record.Media.Video.Ref.Link != "" || record.Media.Poster != nil {
		t.Fatalf("encrypted media decoded further: %+v", record.Media)
	}
	// Recognised media is a readable record, even though it is not playable yet.
	if err := record.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
}

func TestVideoRecordUnknownMedia(t *testing.T) {
	for name, media := range map[string]string{
		"other type":   `{"$type":"app.example.video#other","video":{}}`,
		"missing type": `{"video":{}}`,
	} {
		t.Run(name, func(t *testing.T) {
			raw := []byte(`{"$type":"` + CollectionVideo + `","createdAt":"2026-01-01T00:00:00Z","media":` + media + `}`)
			record := decodeRecord(t, raw)
			if record.Media.Kind != MediaKindUnknown {
				t.Fatalf("Media.Kind = %q, want %q", record.Media.Kind, MediaKindUnknown)
			}
			if err := record.Validate(); err != nil {
				t.Fatalf("Validate: %v", err)
			}
		})
	}
}

func TestVideoRecordForgivesMalformedDuration(t *testing.T) {
	for name, value := range map[string]string{
		"string":         `"abc"`,
		"float":          `12.5`,
		"negative":       `-5`,
		"zero":           `0`,
		"huge":           `999999999999`,
		"object":         `{}`,
		"array":          `[]`,
		"scientific":     `1e5`,
		"int64_overflow": `99999999999999999999`,
		"null":           `null`,
	} {
		t.Run(name, func(t *testing.T) {
			record := decodeRecord(t, plainRecord(t, VideoMimeType, nil, `,"durationMs":`+value))
			if record.DurationMs != 0 {
				t.Fatalf("DurationMs = %d, want 0", record.DurationMs)
			}
			if err := record.Validate(); err != nil {
				t.Fatalf("Validate: %v", err)
			}
		})
	}
}

func TestVideoRecordForgivesMalformedAspectRatio(t *testing.T) {
	for name, value := range map[string]string{
		"zero width":    `{"width":0,"height":9}`,
		"negative":      `{"width":-9,"height":16}`,
		"float":         `{"width":9.5,"height":16}`,
		"string":        `{"width":"9","height":"16"}`,
		"missing side":  `{"width":9}`,
		"not an object": `9`,
		"null":          `null`,
	} {
		t.Run(name, func(t *testing.T) {
			record := decodeRecord(t, plainRecord(t, VideoMimeType, nil, `,"aspectRatio":`+value))
			if record.AspectRatio != nil {
				t.Fatalf("AspectRatio = %+v, want nil", record.AspectRatio)
			}
			if err := record.Validate(); err != nil {
				t.Fatalf("Validate: %v", err)
			}
		})
	}
}

func TestVideoRecordForgivesMalformedAlt(t *testing.T) {
	// Approximating graphemes with runes means maxGraphemes fires first for any
	// valid UTF-8 text; maxLength is the lexicon's other hard bound.
	cases := map[string]string{
		"too many graphemes":           `"` + strings.Repeat("a", maxAltGraphemes+1) + `"`,
		"too many graphemes multibyte": `"` + strings.Repeat("é", maxAltGraphemes+1) + `"`,
		"not a string":                 `42`,
		"object":                       `{}`,
		"null":                         `null`,
	}
	for name, value := range cases {
		t.Run(name, func(t *testing.T) {
			record := decodeRecord(t, plainRecord(t, VideoMimeType, nil, `,"alt":`+value))
			if record.Alt != "" {
				t.Fatalf("Alt kept a malformed value: %q", record.Alt)
			}
			if err := record.Validate(); err != nil {
				t.Fatalf("Validate: %v", err)
			}
		})
	}

	// A value at the grapheme limit is kept.
	atGraphemeLimit := `"` + strings.Repeat("é", maxAltGraphemes) + `"`
	if got := decodeRecord(t, plainRecord(t, VideoMimeType, nil, `,"alt":`+atGraphemeLimit)); got.Alt == "" {
		t.Fatal("Alt at maxGraphemes dropped")
	}
}

func TestVideoRecordRejectsMissingMedia(t *testing.T) {
	for name, raw := range map[string]string{
		"absent": `{"$type":"` + CollectionVideo + `","createdAt":"2026-01-01T00:00:00Z"}`,
		"null":   `{"$type":"` + CollectionVideo + `","createdAt":"2026-01-01T00:00:00Z","media":null}`,
	} {
		t.Run(name, func(t *testing.T) {
			if err := decodeRecord(t, []byte(raw)).Validate(); err == nil {
				t.Fatal("Validate accepted a record without media")
			}
		})
	}
}

func TestVideoRecordRejectsOtherTypes(t *testing.T) {
	for name, raw := range map[string]string{
		"other collection": `{"$type":"app.bsky.feed.post","createdAt":"2026-01-01T00:00:00Z","media":{"$type":"app.waffle.temp.defs#plainMedia"}}`,
		"missing type":     `{"createdAt":"2026-01-01T00:00:00Z","media":{"$type":"app.waffle.temp.defs#plainMedia"}}`,
		"old type":         `{"$type":"app.waffle.video","createdAt":"2026-01-01T00:00:00Z","media":{"$type":"app.waffle.temp.defs#plainMedia"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			if err := decodeRecord(t, []byte(raw)).Validate(); err == nil {
				t.Fatal("Validate accepted a non-video record")
			}
		})
	}
}

func plainRecordSized(t *testing.T, videoSize int64, poster string) []byte {
	t.Helper()
	media := `{"$type":"` + TypePlainMedia + `","video":` + blobJSON(cidOf(t, "video"), VideoMimeType, videoSize)
	if poster != "" {
		media += `,"poster":` + poster
	}
	media += `}`
	return []byte(`{"$type":"` + CollectionVideo + `","createdAt":"2026-01-01T00:00:00Z","media":` + media + `}`)
}

func TestVideoRecordRejectsVideoSizeOutsideLexicon(t *testing.T) {
	for _, size := range []int64{-1, 0, maxVideoBytes + 1} {
		record := decodeRecord(t, plainRecordSized(t, size, ""))
		if err := record.Validate(); err == nil {
			t.Errorf("size %d: Validate accepted the video blob", size)
		}
	}
	record := decodeRecord(t, plainRecordSized(t, maxVideoBytes, ""))
	if err := record.Validate(); err != nil {
		t.Errorf("size at the limit: Validate: %v", err)
	}
}

func TestVideoRecordDropsPosterOutsideLexicon(t *testing.T) {
	cid := cidOf(t, "poster")
	for name, poster := range map[string]string{
		"png":      blobJSON(cid, "image/png", 56),
		"zero":     blobJSON(cid, "image/jpeg", 0),
		"negative": blobJSON(cid, "image/webp", -5),
		"too big":  blobJSON(cid, "image/jpeg", maxPosterBytes+1),
	} {
		record := decodeRecord(t, plainRecordSized(t, 1234, poster))
		if record.Media.Poster != nil {
			t.Errorf("%s: poster kept", name)
		}
		if err := record.Validate(); err != nil {
			t.Errorf("%s: a bad poster failed the record: %v", name, err)
		}
	}
	for _, mime := range []string{"image/jpeg", "image/webp"} {
		record := decodeRecord(t, plainRecordSized(t, 1234, blobJSON(cid, mime, maxPosterBytes)))
		if record.Media.Poster == nil {
			t.Errorf("%s at the limit: poster dropped", mime)
		}
	}
}

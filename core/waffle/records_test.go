package waffle

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/agbocsardi/waffle-app/core/blob"
	"github.com/agbocsardi/waffle-app/core/media"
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
	return a.Type == b.Type &&
		a.CreatedAt == b.CreatedAt &&
		a.DurationMs == b.DurationMs &&
		a.Alt == b.Alt &&
		equalMedia(a.Media, b.Media)
}

func equalMedia(a, b Media) bool {
	aP, bP := a.Poster, b.Poster
	if (aP == nil) != (bP == nil) || (aP != nil && *aP != *bP) {
		return false
	}
	return a.Kind == b.Kind &&
		a.Video == b.Video &&
		a.Scheme == b.Scheme &&
		a.Init == b.Init &&
		slices.Equal(a.Segments, b.Segments) &&
		a.KeyRef == b.KeyRef &&
		bytes.Equal(a.WrappedKey, b.WrappedKey)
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

// octetStream is the mime of every encrypted blob.
const octetStream = "application/octet-stream"

// encryptedInit is a plausible encrypted init blob reference.
func encryptedInit(t *testing.T) string {
	t.Helper()
	return blobJSON(cidOf(t, "init"), octetStream, 1024)
}

// encryptedSegment builds one encryptedSegment value.
func encryptedSegment(t *testing.T, seed string, durationMs int64) string {
	t.Helper()
	return `{"blob":` + blobJSON(cidOf(t, seed), octetStream, 2048) +
		`,"durationMs":` + strconv.FormatInt(durationMs, 10) + `}`
}

// encryptedSegmentsJSON builds a segments array of count entries, all 6000 ms.
func encryptedSegmentsJSON(t *testing.T, count int) string {
	t.Helper()
	items := make([]string, count)
	for i := range items {
		items[i] = encryptedSegment(t, "segment-"+strconv.Itoa(i), 6000)
	}
	return "[" + strings.Join(items, ",") + "]"
}

// encryptedMediaJSON builds an app.waffle.temp.defs#encryptedMedia value.
func encryptedMediaJSON(t *testing.T, scheme, initJSON, segmentsJSON, extras string) string {
	t.Helper()
	mediaJSON := `{"$type":"` + TypeEncryptedMedia + `","scheme":"` + scheme + `",` +
		`"init":` + initJSON + `,"segments":` + segmentsJSON + extras + `}`
	return mediaJSON
}

// encryptedRecord wraps a media value in a video record.
func encryptedRecord(t *testing.T, mediaJSON string) []byte {
	t.Helper()
	return []byte(`{"$type":"` + CollectionVideo + `","createdAt":"2026-01-01T00:00:00Z","media":` + mediaJSON + `}`)
}

func TestVideoRecordEncryptedRoundTrip(t *testing.T) {
	wrapped := base64.StdEncoding.EncodeToString([]byte("wrapped content key"))
	mediaJSON := encryptedMediaJSON(t, media.Scheme, encryptedInit(t),
		`[`+encryptedSegment(t, "seg0", 6000)+`,`+encryptedSegment(t, "seg1", 5000)+`,`+encryptedSegment(t, "seg2", 1234)+`]`,
		`,"poster":`+blobJSON(cidOf(t, "encrypted-poster"), octetStream, 4096)+
			`,"keyRef":"group-key-epoch-1","wrappedKey":{"$bytes":"`+wrapped+`"}`)

	record := decodeRecord(t, encryptedRecord(t, mediaJSON))
	if err := record.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if record.Media.Kind != MediaKindEncrypted {
		t.Fatalf("Media.Kind = %q, want %q", record.Media.Kind, MediaKindEncrypted)
	}
	if record.Media.Scheme != media.Scheme {
		t.Fatalf("Media.Scheme = %q", record.Media.Scheme)
	}
	if record.Media.Init.Size != 1024 || record.Media.Init.MimeType != octetStream {
		t.Fatalf("Media.Init = %+v", record.Media.Init)
	}
	wantDurations := []int64{6000, 5000, 1234}
	if len(record.Media.Segments) != len(wantDurations) {
		t.Fatalf("Media.Segments = %+v, want %d entries", record.Media.Segments, len(wantDurations))
	}
	for i, want := range wantDurations {
		if got := record.Media.Segments[i].DurationMs; got != want {
			t.Fatalf("segment %d duration = %d, want %d", i, got, want)
		}
		if err := blob.ValidateCID(record.Media.Segments[i].Blob.Ref.Link); err != nil {
			t.Fatalf("segment %d CID: %v", i, err)
		}
	}
	if record.Media.Poster == nil || record.Media.Poster.Size != 4096 {
		t.Fatalf("Media.Poster = %+v, want the encrypted poster", record.Media.Poster)
	}
	if record.Media.KeyRef != "group-key-epoch-1" {
		t.Fatalf("Media.KeyRef = %q", record.Media.KeyRef)
	}
	if string(record.Media.WrappedKey) != "wrapped content key" {
		t.Fatalf("Media.WrappedKey = %q", record.Media.WrappedKey)
	}
	if !record.Media.Playable() {
		t.Fatal("Playable = false for media of the known scheme")
	}

	// Encrypted media must marshal back to the shape it was read in.
	again, err := json.Marshal(record)
	if err != nil {
		t.Fatalf("marshal record: %v", err)
	}
	if got := decodeRecord(t, again); !equalRecords(got, record) {
		t.Fatalf("round trip lost data:\n got %+v\nwant %+v", got.Media, record.Media)
	}
	// The wrapped key is an atproto bytes value, not a base64 string.
	var reMarshal struct {
		Media struct {
			WrappedKey struct {
				Bytes string `json:"$bytes"`
			} `json:"wrappedKey"`
		} `json:"media"`
	}
	if err := json.Unmarshal(again, &reMarshal); err != nil {
		t.Fatalf("re-decode: %v", err)
	}
	// The input was padded; the core writes atproto bytes unpadded.
	if reMarshal.Media.WrappedKey.Bytes != strings.TrimRight(wrapped, "=") {
		t.Fatalf("wrappedKey = %q, want $bytes %q", reMarshal.Media.WrappedKey.Bytes, wrapped)
	}
}

func TestVideoRecordEncryptedUnknownSchemeDecodesNotPlayable(t *testing.T) {
	mediaJSON := encryptedMediaJSON(t, "app.example.other#schemeV9", encryptedInit(t),
		encryptedSegmentsJSON(t, 2), "")
	record := decodeRecord(t, encryptedRecord(t, mediaJSON))
	if err := record.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if record.Media.Scheme != "app.example.other#schemeV9" {
		t.Fatalf("Media.Scheme = %q", record.Media.Scheme)
	}
	if len(record.Media.Segments) != 2 {
		t.Fatalf("Media.Segments = %+v, want 2 entries", record.Media.Segments)
	}
	if record.Media.Playable() {
		t.Fatal("Playable = true for an unknown scheme")
	}

	// The lexicon's blob and duration limits hold whatever the scheme: another
	// scheme does not make a malformed record acceptable.
	bad := encryptedMediaJSON(t, "app.example.other#schemeV9", encryptedInit(t),
		`[`+encryptedSegment(t, "segment", 0)+`]`, "")
	if err := decodeRecord(t, encryptedRecord(t, bad)).Validate(); err == nil {
		t.Fatal("Validate accepted an out-of-range duration under an unknown scheme")
	}
}

func TestVideoRecordPlayable(t *testing.T) {
	plain := decodeRecord(t, plainRecord(t, VideoMimeType, nil, ""))
	if !plain.Media.Playable() {
		t.Fatal("plain media with a valid video blob is not playable")
	}
	badPlain := decodeRecord(t, plainRecord(t, "video/webm", nil, ""))
	if badPlain.Media.Playable() {
		t.Fatal("plain media with a wrong mime is playable")
	}
	unknown := decodeRecord(t, []byte(`{"$type":"`+CollectionVideo+`","createdAt":"2026-01-01T00:00:00Z","media":{"$type":"app.example.other#media"}}`))
	if unknown.Media.Playable() {
		t.Fatal("unknown media is playable")
	}
}

func TestVideoRecordRejectsInvalidEncryptedMedia(t *testing.T) {
	init := encryptedInit(t)
	seg := encryptedSegment(t, "segment", 6000)
	badInit := func(link, mime string, size int64) string { return blobJSON(link, mime, size) }
	badSegment := func(link, mime string, size, durationMs int64) string {
		return `{"blob":` + blobJSON(link, mime, size) + `,"durationMs":` + strconv.FormatInt(durationMs, 10) + `}`
	}

	cases := map[string]string{
		"missing init":        `{"$type":"` + TypeEncryptedMedia + `","scheme":"` + media.Scheme + `","segments":[` + seg + `]}`,
		"init wrong mime":     encryptedMediaJSON(t, media.Scheme, badInit(cidOf(t, "init"), VideoMimeType, 1024), `[`+seg+`]`, ""),
		"init zero size":      encryptedMediaJSON(t, media.Scheme, badInit(cidOf(t, "init"), octetStream, 0), `[`+seg+`]`, ""),
		"init negative size":  encryptedMediaJSON(t, media.Scheme, badInit(cidOf(t, "init"), octetStream, -5), `[`+seg+`]`, ""),
		"init too big":        encryptedMediaJSON(t, media.Scheme, badInit(cidOf(t, "init"), octetStream, maxInitBytes+1), `[`+seg+`]`, ""),
		"init bad CID":        encryptedMediaJSON(t, media.Scheme, badInit("not-a-cid", octetStream, 1024), `[`+seg+`]`, ""),
		"missing segments":    `{"$type":"` + TypeEncryptedMedia + `","scheme":"` + media.Scheme + `","init":` + init + `}`,
		"empty segments":      encryptedMediaJSON(t, media.Scheme, init, `[]`, ""),
		"too many segments":   encryptedMediaJSON(t, media.Scheme, init, encryptedSegmentsJSON(t, maxSegments+1), ""),
		"missing scheme":      `{"$type":"` + TypeEncryptedMedia + `","init":` + init + `,"segments":[` + seg + `]}`,
		"empty scheme":        encryptedMediaJSON(t, "", init, `[`+seg+`]`, ""),
		"overlong scheme":     encryptedMediaJSON(t, strings.Repeat("s", maxSchemeBytes+1), init, `[`+seg+`]`, ""),
		"segments not array":  encryptedMediaJSON(t, media.Scheme, init, `{}`, ""),
		"segment wrong mime":  encryptedMediaJSON(t, media.Scheme, init, `[`+badSegment(cidOf(t, "segment"), VideoMimeType, 2048, 6000)+`]`, ""),
		"segment zero size":   encryptedMediaJSON(t, media.Scheme, init, `[`+badSegment(cidOf(t, "segment"), octetStream, 0, 6000)+`]`, ""),
		"segment too big":     encryptedMediaJSON(t, media.Scheme, init, `[`+badSegment(cidOf(t, "segment"), octetStream, maxSegmentBytes+1, 6000)+`]`, ""),
		"segment bad CID":     encryptedMediaJSON(t, media.Scheme, init, `[`+badSegment("../etc/passwd", octetStream, 2048, 6000)+`]`, ""),
		"segment duration 0":  encryptedMediaJSON(t, media.Scheme, init, `[`+encryptedSegment(t, "segment", 0)+`]`, ""),
		"segment duration -1": encryptedMediaJSON(t, media.Scheme, init, `[`+encryptedSegment(t, "segment", -1)+`]`, ""),
		"segment duration too long": encryptedMediaJSON(t, media.Scheme, init,
			`[`+encryptedSegment(t, "segment", maxSegmentDurationMs+1)+`]`, ""),
		"segment duration not an integer": encryptedMediaJSON(t, media.Scheme, init,
			`[{"blob":`+blobJSON(cidOf(t, "segment"), octetStream, 2048)+`,"durationMs":"6000"}]`, ""),
		"segment missing duration": encryptedMediaJSON(t, media.Scheme, init,
			`[{"blob":`+blobJSON(cidOf(t, "segment"), octetStream, 2048)+`}]`, ""),
	}
	for name, mediaJSON := range cases {
		t.Run(name, func(t *testing.T) {
			record := decodeRecord(t, encryptedRecord(t, mediaJSON))
			if record.Media.Kind != MediaKindEncrypted {
				t.Fatalf("Media.Kind = %q, want %q", record.Media.Kind, MediaKindEncrypted)
			}
			if err := record.Validate(); err == nil {
				t.Fatal("Validate accepted invalid encrypted media")
			}
			if record.Media.Playable() {
				t.Fatal("Playable = true for invalid encrypted media")
			}
		})
	}
}

func TestVideoRecordAcceptEncryptedMediaAtLimits(t *testing.T) {
	mediaJSON := encryptedMediaJSON(t, media.Scheme,
		blobJSON(cidOf(t, "init"), octetStream, maxInitBytes),
		`[`+`{"blob":`+blobJSON(cidOf(t, "segment"), octetStream, maxSegmentBytes)+`,"durationMs":`+strconv.Itoa(maxSegmentDurationMs)+`}]`,
		`,"poster":`+blobJSON(cidOf(t, "poster"), octetStream, maxEncryptedPosterBytes))
	record := decodeRecord(t, encryptedRecord(t, mediaJSON))
	if err := record.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if record.Media.Poster == nil {
		t.Fatal("poster at maxSize dropped")
	}
	if !record.Media.Playable() {
		t.Fatal("Playable = false at the limits")
	}

	// A single one-millisecond segment is the smallest valid playlist.
	one := encryptedMediaJSON(t, media.Scheme, encryptedInit(t), `[`+encryptedSegment(t, "segment", 1)+`]`, "")
	if err := decodeRecord(t, encryptedRecord(t, one)).Validate(); err != nil {
		t.Fatalf("smallest playlist: Validate: %v", err)
	}

	// maxSegments entries are allowed.
	full := encryptedMediaJSON(t, media.Scheme, encryptedInit(t), encryptedSegmentsJSON(t, maxSegments), "")
	if err := decodeRecord(t, encryptedRecord(t, full)).Validate(); err != nil {
		t.Fatalf("maxSegments: Validate: %v", err)
	}
}

func TestVideoRecordDropsInvalidEncryptedPoster(t *testing.T) {
	cid := cidOf(t, "poster")
	for name, poster := range map[string]string{
		"jpeg":     blobJSON(cid, "image/jpeg", 56),
		"zero":     blobJSON(cid, octetStream, 0),
		"too big":  blobJSON(cid, octetStream, maxEncryptedPosterBytes+1),
		"bad CID":  blobJSON("not-a-cid", octetStream, 56),
		"not blob": `"poster"`,
	} {
		t.Run(name, func(t *testing.T) {
			mediaJSON := encryptedMediaJSON(t, media.Scheme, encryptedInit(t),
				encryptedSegmentsJSON(t, 1), `,"poster":`+poster)
			record := decodeRecord(t, encryptedRecord(t, mediaJSON))
			if record.Media.Poster != nil {
				t.Fatalf("Media.Poster = %+v, want nil", record.Media.Poster)
			}
			if err := record.Validate(); err != nil {
				t.Fatalf("a bad poster failed the record: %v", err)
			}
		})
	}
}

func TestVideoRecordDecodesWrappedKey(t *testing.T) {
	key := bytes.Repeat([]byte{7}, 32)
	encoded := base64.StdEncoding.EncodeToString(key)

	cases := map[string]struct {
		value string
		want  []byte
	}{
		"valid":           {`{"$bytes":"` + encoded + `"}`, key},
		"empty":           {`{"$bytes":""}`, []byte{}},
		"bad base64":      {`{"$bytes":"!!!!"}`, nil},
		"unpadded base64": {`{"$bytes":"` + strings.TrimRight(encoded, "=") + `"}`, key},
		"url-safe base64": {`{"$bytes":"-_-_"}`, nil},
		"missing member":  {`{}`, nil},
		"not an object":   {`"` + encoded + `"`, nil},
		"not a string":    {`{"$bytes":42}`, nil},
		"null":            {`null`, nil},
		"too long":        {`{"$bytes":"` + base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, maxWrappedKeyBytes+1)) + `"}`, nil},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			mediaJSON := encryptedMediaJSON(t, media.Scheme, encryptedInit(t),
				encryptedSegmentsJSON(t, 1), `,"wrappedKey":`+c.value)
			record := decodeRecord(t, encryptedRecord(t, mediaJSON))
			if !bytes.Equal(record.Media.WrappedKey, c.want) {
				t.Fatalf("WrappedKey = %q, want %q", record.Media.WrappedKey, c.want)
			}
			// A missing wrap is not a broken record: it only leaves the reader
			// without the key, and its meaning is still undecided.
			if err := record.Validate(); err != nil {
				t.Fatalf("Validate: %v", err)
			}
		})
	}

	// A wrapped key at maxLength is kept.
	atLimit := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, maxWrappedKeyBytes))
	mediaJSON := encryptedMediaJSON(t, media.Scheme, encryptedInit(t),
		encryptedSegmentsJSON(t, 1), `,"wrappedKey":{"$bytes":"`+atLimit+`"}`)
	if got := decodeRecord(t, encryptedRecord(t, mediaJSON)).Media.WrappedKey; len(got) != maxWrappedKeyBytes {
		t.Fatalf("wrapped key at maxLength = %d bytes, want %d", len(got), maxWrappedKeyBytes)
	}
}

func TestVideoRecordDropsOverlongKeyRef(t *testing.T) {
	atLimit := strings.Repeat("k", maxKeyRefBytes)
	kept := decodeRecord(t, encryptedRecord(t, encryptedMediaJSON(t, media.Scheme, encryptedInit(t),
		encryptedSegmentsJSON(t, 1), `,"keyRef":"`+atLimit+`"`)))
	if kept.Media.KeyRef != atLimit {
		t.Fatal("keyRef at maxLength dropped")
	}
	tooLong := decodeRecord(t, encryptedRecord(t, encryptedMediaJSON(t, media.Scheme, encryptedInit(t),
		encryptedSegmentsJSON(t, 1), `,"keyRef":"`+atLimit+`x"`)))
	if tooLong.Media.KeyRef != "" {
		t.Fatalf("overlong keyRef kept: %d bytes", len(tooLong.Media.KeyRef))
	}
}

func TestVideoRecordEncryptedMediaMarshalShapes(t *testing.T) {
	// Unknown media still marshals as an empty object, and is never encrypted
	// by accident.
	unknown := decodeRecord(t, []byte(`{"$type":"`+CollectionVideo+`","createdAt":"2026-01-01T00:00:00Z","media":{"$type":"app.example.other#media"}}`))
	out, err := json.Marshal(unknown.Media)
	if err != nil {
		t.Fatalf("marshal unknown media: %v", err)
	}
	if string(out) != "{}" {
		t.Fatalf("unknown media marshalled as %s", out)
	}

	// An encrypted media with no segments (never valid, but decoded) writes an
	// explicit empty list rather than failing to marshal.
	empty := Media{Kind: MediaKindEncrypted, Scheme: media.Scheme, Segments: []Segment{}}
	out, err = json.Marshal(empty)
	if err != nil {
		t.Fatalf("marshal empty encrypted media: %v", err)
	}
	if !strings.Contains(string(out), `"segments":[]`) {
		t.Fatalf("encrypted media marshalled as %s", out)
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

func TestVideoRecordWrappedKeyMarshalsUnpadded(t *testing.T) {
	// atproto bytes are standard base64; Go atproto tooling reads it unpadded
	// and fails on padding, so the core writes it unpadded.
	key := []byte{1, 2, 3, 4}
	out, err := json.Marshal(Media{Kind: MediaKindEncrypted, WrappedKey: key})
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if !strings.Contains(string(out), `"$bytes":"AQIDBA"`) {
		t.Fatalf("Marshal = %s, want unpadded AQIDBA", out)
	}
}

func TestDecodeSegmentsStopsPastLimit(t *testing.T) {
	// An oversized list from an untrusted record is refused without building
	// a Segment per entry.
	raw := json.RawMessage("[" + strings.TrimSuffix(strings.Repeat(`{"durationMs":1},`, maxSegments+50), ",") + "]")
	if got := decodeSegments(raw); got != nil {
		t.Fatalf("decodeSegments kept %d segments past the limit", len(got))
	}
}

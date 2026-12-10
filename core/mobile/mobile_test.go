package mobile

import (
	"bytes"
	"strconv"
	"testing"

	"github.com/agbocsardi/waffle-app/core/blob"
)

func TestVersion(t *testing.T) {
	if got := Version(); got != "0.1.0" {
		t.Fatalf("Version() = %q, want 0.1.0", got)
	}
}

func TestCIDForRaw(t *testing.T) {
	data := []byte("waffle")
	want, err := blob.CIDForRaw(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("blob.CIDForRaw: %v", err)
	}
	got, err := CIDForRaw(data)
	if err != nil {
		t.Fatalf("CIDForRaw: %v", err)
	}
	if got != want {
		t.Fatalf("CIDForRaw = %q, want %q", got, want)
	}
}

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

// plainVideoJSON builds an app.waffle.temp.video record with plain media.
// extras are appended as members of the top-level record object.
func plainVideoJSON(videoCID, mime string, poster *string, extras string) []byte {
	media := `{"$type":"app.waffle.temp.defs#plainMedia","video":` + blobJSON(videoCID, mime, 1234)
	if poster != nil {
		media += `,"poster":` + *poster
	}
	media += `}`
	return []byte(`{"$type":"app.waffle.temp.video","createdAt":"2026-01-01T00:00:00Z","media":` + media + extras + `}`)
}

func TestParseVideoRecord(t *testing.T) {
	videoCID, posterCID := cidOf(t, "video"), cidOf(t, "poster")
	poster := blobJSON(posterCID, "image/jpeg", 56)
	raw := plainVideoJSON(videoCID, "video/mp4", &poster,
		`,"durationMs":42000,"aspectRatio":{"width":9,"height":16},"alt":"a cat on a keyboard"`)

	info, err := ParseVideoRecord(raw)
	if err != nil {
		t.Fatalf("ParseVideoRecord: %v", err)
	}
	want := VideoInfo{
		CreatedAt:    "2026-01-01T00:00:00Z",
		MediaKind:    "plain",
		VideoCID:     videoCID,
		VideoSize:    1234,
		PosterCID:    posterCID,
		DurationMs:   42000,
		AspectWidth:  9,
		AspectHeight: 16,
		Alt:          "a cat on a keyboard",
	}
	if *info != want {
		t.Fatalf("ParseVideoRecord = %+v, want %+v", *info, want)
	}
}

func TestParseVideoRecordWithoutPoster(t *testing.T) {
	info, err := ParseVideoRecord(plainVideoJSON(cidOf(t, "video"), "video/mp4", nil, ""))
	if err != nil {
		t.Fatalf("ParseVideoRecord: %v", err)
	}
	if info.PosterCID != "" {
		t.Fatalf("PosterCID = %q, want empty", info.PosterCID)
	}
	if info.AspectWidth != 0 || info.AspectHeight != 0 || info.Alt != "" {
		t.Fatalf("optional fields = %+v, want zero", *info)
	}
}

func TestParseVideoRecordRejectsInvalidVideoCID(t *testing.T) {
	for name, link := range map[string]string{"missing": "", "malformed": "bafkrei-video", "traversal": "../etc/passwd"} {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseVideoRecord(plainVideoJSON(link, "video/mp4", nil, "")); err == nil {
				t.Fatal("ParseVideoRecord accepted an invalid video CID")
			}
		})
	}
}

func TestParseVideoRecordRejectsWrongMime(t *testing.T) {
	for _, mime := range []string{"image/jpeg", "video/webm", ""} {
		t.Run(mime, func(t *testing.T) {
			if _, err := ParseVideoRecord(plainVideoJSON(cidOf(t, "video"), mime, nil, "")); err == nil {
				t.Fatalf("ParseVideoRecord accepted video mime %q", mime)
			}
		})
	}
}

func TestParseVideoRecordDropsInvalidPoster(t *testing.T) {
	poster := `{"ref":{"$link":"not-a-cid"},"size":5}`
	info, err := ParseVideoRecord(plainVideoJSON(cidOf(t, "video"), "video/mp4", &poster, ""))
	if err != nil {
		t.Fatalf("ParseVideoRecord: %v", err)
	}
	if info.PosterCID != "" {
		t.Fatalf("PosterCID = %q, want empty for an invalid poster", info.PosterCID)
	}
}

func TestParseVideoRecordEncryptedMedia(t *testing.T) {
	raw := []byte(`{"$type":"app.waffle.temp.video","createdAt":"2026-01-01T00:00:00Z","media":` +
		`{"$type":"app.waffle.temp.defs#encryptedMedia","scheme":"app.waffle.temp.defs#schemeSegmentedAesGcmV1",` +
		`"video":` + blobJSON(cidOf(t, "ciphertext"), "application/octet-stream", 2048) + `}}`)
	info, err := ParseVideoRecord(raw)
	if err != nil {
		t.Fatalf("ParseVideoRecord: %v", err)
	}
	want := VideoInfo{CreatedAt: "2026-01-01T00:00:00Z", MediaKind: "encrypted"}
	if *info != want {
		t.Fatalf("ParseVideoRecord = %+v, want %+v", *info, want)
	}
}

func TestParseVideoRecordUnknownMedia(t *testing.T) {
	raw := []byte(`{"$type":"app.waffle.temp.video","createdAt":"2026-01-01T00:00:00Z",` +
		`"media":{"$type":"app.example.other#media"},"durationMs":42000}`)
	info, err := ParseVideoRecord(raw)
	if err != nil {
		t.Fatalf("ParseVideoRecord: %v", err)
	}
	want := VideoInfo{CreatedAt: "2026-01-01T00:00:00Z", MediaKind: "unknown", DurationMs: 42000}
	if *info != want {
		t.Fatalf("ParseVideoRecord = %+v, want %+v", *info, want)
	}
}

func TestParseVideoRecordForgivesCosmeticFields(t *testing.T) {
	raw := plainVideoJSON(cidOf(t, "video"), "video/mp4", nil,
		`,"durationMs":"soon","aspectRatio":{"width":0,"height":16},"alt":42`)
	info, err := ParseVideoRecord(raw)
	if err != nil {
		t.Fatalf("ParseVideoRecord: %v", err)
	}
	if info.DurationMs != 0 || info.AspectWidth != 0 || info.AspectHeight != 0 || info.Alt != "" {
		t.Fatalf("malformed optional fields survived: %+v", *info)
	}
}

func TestParseVideoRecordRejectsOtherTypes(t *testing.T) {
	cases := map[string]string{
		"other collection": `{"$type":"app.bsky.feed.post","media":{"$type":"app.waffle.temp.defs#plainMedia"}}`,
		"old collection":   `{"$type":"app.waffle.video","media":{"$type":"app.waffle.temp.defs#plainMedia"}}`,
		"missing type":     `{"media":{"$type":"app.waffle.temp.defs#plainMedia"}}`,
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseVideoRecord([]byte(raw)); err == nil {
				t.Fatal("ParseVideoRecord accepted a non-video record")
			}
		})
	}
}

func TestParseVideoRecordRejectsBadJSON(t *testing.T) {
	for name, raw := range map[string]string{
		"truncated":     `{"$type":`,
		"media not obj": `{"$type":"app.waffle.temp.video","media":"plain"}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseVideoRecord([]byte(raw)); err == nil {
				t.Fatal("ParseVideoRecord accepted malformed JSON")
			}
		})
	}
}

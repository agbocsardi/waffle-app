package mobile

import (
	"bytes"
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

func TestParseVideoRecord(t *testing.T) {
	raw := []byte(`{
		"$type": "app.waffle.video",
		"createdAt": "2026-01-01T00:00:00Z",
		"video": {"$type": "blob", "ref": {"$link": "bafkrei-video"}, "mimeType": "video/mp4", "size": 1234},
		"poster": {"$type": "blob", "ref": {"$link": "bafkrei-poster"}, "mimeType": "image/jpeg", "size": 56},
		"durationMs": 42000
	}`)
	info, err := ParseVideoRecord(raw)
	if err != nil {
		t.Fatalf("ParseVideoRecord: %v", err)
	}
	want := VideoInfo{
		CreatedAt:  "2026-01-01T00:00:00Z",
		VideoCID:   "bafkrei-video",
		VideoSize:  1234,
		PosterCID:  "bafkrei-poster",
		DurationMs: 42000,
	}
	if *info != want {
		t.Fatalf("ParseVideoRecord = %+v, want %+v", *info, want)
	}
}

func TestParseVideoRecordWithoutPoster(t *testing.T) {
	info, err := ParseVideoRecord([]byte(`{"$type":"app.waffle.video","video":{"size":7}}`))
	if err != nil {
		t.Fatalf("ParseVideoRecord: %v", err)
	}
	if info.PosterCID != "" {
		t.Fatalf("PosterCID = %q, want empty", info.PosterCID)
	}
	if info.VideoSize != 7 || info.DurationMs != 0 {
		t.Fatalf("ParseVideoRecord = %+v", *info)
	}
}

func TestParseVideoRecordRejectsOtherTypes(t *testing.T) {
	cases := map[string]string{
		"other collection": `{"$type":"app.bsky.feed.post","video":{"size":1}}`,
		"missing type":     `{"video":{"size":1}}`,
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
	if _, err := ParseVideoRecord([]byte(`{"$type":`)); err == nil {
		t.Fatal("ParseVideoRecord accepted malformed JSON")
	}
}

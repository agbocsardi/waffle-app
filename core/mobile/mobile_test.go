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

func cidOf(t *testing.T, s string) string {
	t.Helper()
	cid, err := blob.CIDForRaw(bytes.NewReader([]byte(s)))
	if err != nil {
		t.Fatalf("blob.CIDForRaw: %v", err)
	}
	return cid
}

func videoJSON(videoCID, poster string) []byte {
	return []byte(`{"$type":"app.waffle.video","createdAt":"2026-01-01T00:00:00Z",` +
		`"video":{"$type":"blob","ref":{"$link":"` + videoCID + `"},"mimeType":"video/mp4","size":1234}` +
		poster + `,"durationMs":42000}`)
}

func TestParseVideoRecord(t *testing.T) {
	videoCID, posterCID := cidOf(t, "video"), cidOf(t, "poster")
	raw := videoJSON(videoCID, `,"poster":{"$type":"blob","ref":{"$link":"`+posterCID+`"},"mimeType":"image/jpeg","size":56}`)
	info, err := ParseVideoRecord(raw)
	if err != nil {
		t.Fatalf("ParseVideoRecord: %v", err)
	}
	want := VideoInfo{
		CreatedAt:  "2026-01-01T00:00:00Z",
		VideoCID:   videoCID,
		VideoSize:  1234,
		PosterCID:  posterCID,
		DurationMs: 42000,
	}
	if *info != want {
		t.Fatalf("ParseVideoRecord = %+v, want %+v", *info, want)
	}
}

func TestParseVideoRecordWithoutPoster(t *testing.T) {
	info, err := ParseVideoRecord(videoJSON(cidOf(t, "video"), ""))
	if err != nil {
		t.Fatalf("ParseVideoRecord: %v", err)
	}
	if info.PosterCID != "" {
		t.Fatalf("PosterCID = %q, want empty", info.PosterCID)
	}
}

func TestParseVideoRecordRejectsInvalidVideoCID(t *testing.T) {
	for name, link := range map[string]string{"missing": "", "malformed": "bafkrei-video", "traversal": "../etc/passwd"} {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseVideoRecord(videoJSON(link, "")); err == nil {
				t.Fatal("ParseVideoRecord accepted an invalid video CID")
			}
		})
	}
}

func TestParseVideoRecordDropsInvalidPoster(t *testing.T) {
	info, err := ParseVideoRecord(videoJSON(cidOf(t, "video"), `,"poster":{"ref":{"$link":"not-a-cid"},"size":5}`))
	if err != nil {
		t.Fatalf("ParseVideoRecord: %v", err)
	}
	if info.PosterCID != "" {
		t.Fatalf("PosterCID = %q, want empty for an invalid poster", info.PosterCID)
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

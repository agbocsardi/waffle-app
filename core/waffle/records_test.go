package waffle

import (
	"encoding/json"
	"testing"
)

func TestVideoRecordUnmarshalMalformedDuration(t *testing.T) {
	cases := map[string]string{
		"string":         `{"$type":"app.waffle.video","createdAt":"2026-01-01T00:00:00Z","video":{"size":1},"durationMs":"abc"}`,
		"float":          `{"$type":"app.waffle.video","createdAt":"2026-01-01T00:00:00Z","video":{"size":1},"durationMs":12.5}`,
		"negative":       `{"$type":"app.waffle.video","createdAt":"2026-01-01T00:00:00Z","video":{"size":1},"durationMs":-5}`,
		"huge":           `{"$type":"app.waffle.video","createdAt":"2026-01-01T00:00:00Z","video":{"size":1},"durationMs":999999999999}`,
		"object":         `{"$type":"app.waffle.video","createdAt":"2026-01-01T00:00:00Z","video":{"size":1},"durationMs":{}}`,
		"array":          `{"$type":"app.waffle.video","createdAt":"2026-01-01T00:00:00Z","video":{"size":1},"durationMs":[]}`,
		"scientific":     `{"$type":"app.waffle.video","createdAt":"2026-01-01T00:00:00Z","video":{"size":1},"durationMs":1e5}`,
		"int64_overflow": `{"$type":"app.waffle.video","createdAt":"2026-01-01T00:00:00Z","video":{"size":1},"durationMs":99999999999999999999}`,
		"null":           `{"$type":"app.waffle.video","createdAt":"2026-01-01T00:00:00Z","video":{"size":1},"durationMs":null}`,
	}

	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			value := VideoRecord{}
			if err := json.Unmarshal([]byte(raw), &value); err != nil {
				t.Fatalf("unmarshal %s: %v", name, err)
			}
			if value.DurationMs != 0 {
				t.Fatalf("DurationMs = %d, want 0", value.DurationMs)
			}
			if value.Type != CollectionVideo || value.Video.Size != 1 {
				t.Fatalf("record fields lost: %+v", value)
			}
		})
	}

	// A well-formed duration survives decoding.
	value := VideoRecord{}
	if err := json.Unmarshal([]byte(`{"durationMs":42000,"video":{"size":1}}`), &value); err != nil {
		t.Fatalf("unmarshal valid duration: %v", err)
	}
	if value.DurationMs != 42000 {
		t.Fatalf("DurationMs = %d, want 42000", value.DurationMs)
	}
}

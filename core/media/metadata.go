package media

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// MetadataVersion is the current encrypted metadata blob format version.
const MetadataVersion = 1

// ErrMetadataVersion means the decrypted metadata blob uses an unsupported
// format version. Callers ignore unreadable metadata without failing playback.
var ErrMetadataVersion = errors.New("media: unsupported metadata version")

// TranscriptSegment is one timestamped utterance from on-device transcription.
type TranscriptSegment struct {
	StartMs int64  `json:"startMs"`
	EndMs   int64  `json:"endMs"`
	Text    string `json:"text"`
}

// Metadata is the plaintext JSON payload sealed inside a KindMetadata blob
// (spec/media.md). Unknown fields from future clients are ignored on read.
type Metadata struct {
	V          int                 `json:"v"`
	Language   string              `json:"language,omitempty"`
	Transcript []TranscriptSegment `json:"transcript,omitempty"`
}

// MarshalMetadata validates m, stamps V = MetadataVersion, and encodes it as
// UTF-8 JSON ready to pass to Seal(..., KindMetadata, 0, count, ...).
func MarshalMetadata(m Metadata) ([]byte, error) {
	m.V = MetadataVersion
	for i, seg := range m.Transcript {
		if seg.StartMs < 0 || seg.EndMs < seg.StartMs {
			return nil, fmt.Errorf("media: transcript segment %d has invalid bounds [%d, %d]", i, seg.StartMs, seg.EndMs)
		}
	}
	return json.Marshal(m)
}

// UnmarshalMetadata decodes a decrypted KindMetadata JSON payload, rejecting
// unknown format versions with ErrMetadataVersion and dropping malformed
// transcript segments from untrusted records.
func UnmarshalMetadata(data []byte) (Metadata, error) {
	var raw Metadata
	if err := json.Unmarshal(data, &raw); err != nil {
		return Metadata{}, fmt.Errorf("media: decode metadata: %w", err)
	}
	if raw.V != MetadataVersion {
		return Metadata{}, fmt.Errorf("%w: %d", ErrMetadataVersion, raw.V)
	}
	if len(raw.Transcript) > 0 {
		clean := make([]TranscriptSegment, 0, len(raw.Transcript))
		for _, seg := range raw.Transcript {
			if seg.StartMs < 0 || seg.EndMs < seg.StartMs {
				continue
			}
			text := strings.TrimSpace(seg.Text)
			if text == "" {
				continue
			}
			clean = append(clean, TranscriptSegment{StartMs: seg.StartMs, EndMs: seg.EndMs, Text: text})
		}
		raw.Transcript = clean
	}
	return raw, nil
}

// SnippetAt returns the transcript text covering positionMs, or the empty
// string when no transcript segment covers that timestamp.
func (m Metadata) SnippetAt(positionMs int64) string {
	if positionMs < 0 {
		return ""
	}
	for _, seg := range m.Transcript {
		if positionMs >= seg.StartMs && positionMs <= seg.EndMs {
			return strings.TrimSpace(seg.Text)
		}
	}
	return ""
}

package media

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

const (
	// MetadataVersion is the current encrypted metadata blob format version.
	MetadataVersion = 1
	// SnippetGraceMs lets a tap right after a sentence finishes still capture
	// that sentence when positionMs lands in a brief pause.
	SnippetGraceMs int64 = 2000
)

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
			text := cleanSnippet(seg.Text)
			if text == "" {
				continue
			}
			clean = append(clean, TranscriptSegment{StartMs: seg.StartMs, EndMs: seg.EndMs, Text: text})
		}
		raw.Transcript = clean
	}
	return raw, nil
}

// SnippetAt returns the transcript utterance covering positionMs. When
// positionMs lands in a brief pause just after an utterance ends (within
// SnippetGraceMs), it returns the most recently finished utterance instead of
// an empty string.
func (m Metadata) SnippetAt(positionMs int64) string {
	if positionMs < 0 {
		return ""
	}
	var fallback string
	var fallbackEnd int64 = -1
	for _, seg := range m.Transcript {
		if seg.StartMs < 0 || seg.EndMs < seg.StartMs {
			continue
		}
		text := cleanSnippet(seg.Text)
		if text == "" {
			continue
		}
		if positionMs >= seg.StartMs && positionMs <= seg.EndMs {
			return text
		}
		if seg.EndMs < positionMs && positionMs-seg.EndMs <= SnippetGraceMs && seg.EndMs > fallbackEnd {
			fallback = text
			fallbackEnd = seg.EndMs
		}
	}
	return fallback
}

// FormatTimestamp renders positionMs as M:SS (or H:MM:SS for clips of at least
// one hour). Negative values clamp to 0:00.
func FormatTimestamp(positionMs int64) string {
	if positionMs < 0 {
		positionMs = 0
	}
	totalSec := positionMs / 1000
	hours := totalSec / 3600
	mins := (totalSec % 3600) / 60
	secs := totalSec % 60
	if hours > 0 {
		return fmt.Sprintf("%d:%02d:%02d", hours, mins, secs)
	}
	return fmt.Sprintf("%d:%02d", mins, secs)
}

// FormatReplySnippet formats a copyable reply quote for external chat apps,
// e.g. `0:29 re:"and then the cat jumped in the soup"` (or `0:29` when no
// transcript covers positionMs).
func (m Metadata) FormatReplySnippet(positionMs int64) string {
	stamp := FormatTimestamp(positionMs)
	snippet := m.SnippetAt(positionMs)
	if snippet == "" {
		return stamp
	}
	return fmt.Sprintf("%s re:%q", stamp, snippet)
}

// FormatNoteReply formats a viewer's timestamped note for copying or sharing
// into an external chat app (the After sheet). When a transcript segment covers
// positionMs, it quotes it on the first line and prefixes the comment with `>`:
//
//	0:29 re:"and then the cat jumped in the soup"
//	> HAHAHHAA that's so funny
//
// Without a transcript snippet it keeps the compact single-line form
// (`0:29 > HAHAHHAA that's so funny`). An optional sender label is prefixed when
// notes from multiple senders are copied together.
func (m Metadata) FormatNoteReply(positionMs int64, sender, note string) string {
	stamp := FormatTimestamp(positionMs)
	prefix := stamp
	if who := cleanSnippet(sender); who != "" {
		prefix = who + " " + stamp
	}
	snippet := m.SnippetAt(positionMs)
	body := strings.TrimSpace(note)
	if snippet != "" {
		header := fmt.Sprintf("%s re:%q", prefix, snippet)
		if body == "" {
			return header
		}
		return header + "\n> " + body
	}
	if body == "" {
		return prefix
	}
	return prefix + " > " + body
}

func cleanSnippet(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

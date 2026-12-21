package waffle

import (
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/agbocsardi/waffle-app/core/atproto/social"
	"github.com/agbocsardi/waffle-app/core/atproto/spaces"
	"github.com/agbocsardi/waffle-app/core/blob"
)

const (
	// ProfileCollection holds the optional public Sippy profile record.
	ProfileCollection = "app.waffle.temp.profile"
	// ProfileRKey is the literal record key of the profile record in the user's public repo.
	ProfileRKey = "self"

	maxProfileDisplayNameRunes = 64
	maxProfileDisplayNameBytes = 640
	maxProfileTimeZoneBytes    = 64
	// MaxProfileAvatarBytes is the lexicon maxSize for profile avatar blobs.
	MaxProfileAvatarBytes = 1000000
)

// ProfileRecord is app.waffle.temp.profile (rkey: "self") in the user's public
// repository.
type ProfileRecord struct {
	Type        string          `json:"$type"`
	DisplayName string          `json:"displayName,omitempty"`
	Avatar      *spaces.BlobRef `json:"avatar,omitempty"`
	TimeZone    string          `json:"timeZone,omitempty"`
	UpdatedAt   string          `json:"updatedAt"`
}

// ValidateProfileRecord checks an untrusted ProfileRecord against the lexicon
// constraints: valid type and timestamp, bounded display name without control
// characters, valid optional avatar blob, and a valid optional IANA time zone.
func ValidateProfileRecord(r ProfileRecord) error {
	if r.Type != ProfileCollection {
		return fmt.Errorf("waffle: profile type %q is not %s", r.Type, ProfileCollection)
	}
	if _, err := time.Parse(time.RFC3339Nano, r.UpdatedAt); err != nil {
		return fmt.Errorf("waffle: profile updatedAt: %w", err)
	}
	if err := validateProfileDisplayName(r.DisplayName); err != nil {
		return fmt.Errorf("waffle: profile displayName: %w", err)
	}
	if r.Avatar != nil {
		if err := validateProfileAvatar(*r.Avatar); err != nil {
			return fmt.Errorf("waffle: profile avatar: %w", err)
		}
	}
	if err := validateProfileTimeZone(r.TimeZone); err != nil {
		return fmt.Errorf("waffle: profile timeZone: %w", err)
	}
	return nil
}

func validateProfileDisplayName(name string) error {
	if !utf8.ValidString(name) {
		return fmt.Errorf("is not valid UTF-8")
	}
	if len(name) > maxProfileDisplayNameBytes {
		return fmt.Errorf("length %d exceeds %d bytes", len(name), maxProfileDisplayNameBytes)
	}
	if utf8.RuneCountInString(name) > maxProfileDisplayNameRunes {
		return fmt.Errorf("length %d exceeds %d runes", utf8.RuneCountInString(name), maxProfileDisplayNameRunes)
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return fmt.Errorf("contains control character %U", r)
		}
	}
	return nil
}

func validateProfileAvatar(ref spaces.BlobRef) error {
	if err := blob.ValidateCID(ref.Ref.Link); err != nil {
		return err
	}
	switch ref.MimeType {
	case "image/png", "image/jpeg", "image/webp":
	default:
		return fmt.Errorf("mime %q is not an accepted image type", ref.MimeType)
	}
	if ref.Size <= 0 || ref.Size > MaxProfileAvatarBytes {
		return fmt.Errorf("size %d is outside (0, %d]", ref.Size, MaxProfileAvatarBytes)
	}
	return nil
}

func validateProfileTimeZone(tz string) error {
	if tz == "" {
		return nil
	}
	if len(tz) > maxProfileTimeZoneBytes {
		return fmt.Errorf("length %d exceeds %d bytes", len(tz), maxProfileTimeZoneBytes)
	}
	if tz == "Local" {
		return fmt.Errorf("Local is not an IANA time zone identifier")
	}
	if _, err := time.LoadLocation(tz); err != nil {
		return fmt.Errorf("invalid IANA time zone %q: %w", tz, err)
	}
	return nil
}

// sanitizeProfileDisplayName strips control characters and invalid UTF-8, then
// truncates cleanly to the lexicon's rune and byte bounds, trimming surrounding
// whitespace.
func sanitizeProfileDisplayName(raw string) string {
	raw = strings.TrimSpace(raw)
	var b strings.Builder
	runes := 0
	for i := 0; i < len(raw); {
		r, size := utf8.DecodeRuneInString(raw[i:])
		i += size
		if r == utf8.RuneError && size == 1 {
			continue
		}
		if unicode.IsControl(r) {
			continue
		}
		if runes >= maxProfileDisplayNameRunes || b.Len()+utf8.RuneLen(r) > maxProfileDisplayNameBytes {
			break
		}
		b.WriteRune(r)
		runes++
	}
	return strings.TrimSpace(b.String())
}

// ProfileFromBluesky maps a public Bluesky profile into a Sippy ProfileRecord
// and returns the Bluesky avatar URL so the caller can optionally download and
// re-upload it to the user's PDS. An invalid time zone falls back to empty.
func ProfileFromBluesky(p social.Profile, timeZone string, now time.Time) (ProfileRecord, string) {
	tz := strings.TrimSpace(timeZone)
	if validateProfileTimeZone(tz) != nil {
		tz = ""
	}
	rec := ProfileRecord{
		Type:        ProfileCollection,
		DisplayName: sanitizeProfileDisplayName(p.DisplayName),
		TimeZone:    tz,
		UpdatedAt:   now.UTC().Format(time.RFC3339),
	}
	return rec, p.Avatar
}

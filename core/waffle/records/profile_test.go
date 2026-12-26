package records

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"tangled.org/agbocsardi.com/sippy/core/atproto/social"
	"tangled.org/agbocsardi.com/sippy/core/atproto/spaces"
)

func TestProfileRecordRoundTripAndValidation(t *testing.T) {
	avatarCID := cidOf(t, "avatar")
	avatar := spaces.BlobRef{Type: "blob", MimeType: "image/jpeg", Size: 1234}
	avatar.Ref.Link = avatarCID

	rec := ProfileRecord{
		Type:        ProfileCollection,
		DisplayName: "Alice",
		Avatar:      &avatar,
		TimeZone:    "Europe/Budapest",
		UpdatedAt:   "2026-12-21T10:00:00Z",
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatalf("marshal profile: %v", err)
	}
	var got ProfileRecord
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal profile: %v", err)
	}
	if err := ValidateProfileRecord(got); err != nil {
		t.Fatalf("ValidateProfileRecord: %v", err)
	}
	if got.Type != ProfileCollection || got.DisplayName != "Alice" ||
		got.TimeZone != "Europe/Budapest" || got.UpdatedAt != rec.UpdatedAt {
		t.Fatalf("got = %+v", got)
	}
	if got.Avatar == nil || got.Avatar.Ref.Link != avatarCID || got.Avatar.MimeType != "image/jpeg" || got.Avatar.Size != 1234 {
		t.Fatalf("got.Avatar = %+v", got.Avatar)
	}

	// Minimal record: only the required type and updatedAt.
	minimal := ProfileRecord{Type: ProfileCollection, UpdatedAt: "2026-12-21T10:00:00Z"}
	if err := ValidateProfileRecord(minimal); err != nil {
		t.Fatalf("minimal ValidateProfileRecord: %v", err)
	}

	validAvatar := func() *spaces.BlobRef {
		b := avatar
		return &b
	}
	cases := map[string]ProfileRecord{
		"wrong type": {
			Type: "app.sippy.temp.declaration", UpdatedAt: "2026-12-21T10:00:00Z",
		},
		"missing updatedAt": {
			Type: ProfileCollection,
		},
		"bad updatedAt": {
			Type: ProfileCollection, UpdatedAt: "yesterday",
		},
		"displayName too many runes": {
			Type: ProfileCollection, DisplayName: strings.Repeat("é", 65), UpdatedAt: "2026-12-21T10:00:00Z",
		},
		"displayName too many bytes": {
			Type: ProfileCollection, DisplayName: strings.Repeat("a", 641), UpdatedAt: "2026-12-21T10:00:00Z",
		},
		"displayName control char": {
			Type: ProfileCollection, DisplayName: "Alice\nBob", UpdatedAt: "2026-12-21T10:00:00Z",
		},
		"timeZone Local": {
			Type: ProfileCollection, TimeZone: "Local", UpdatedAt: "2026-12-21T10:00:00Z",
		},
		"timeZone unknown": {
			Type: ProfileCollection, TimeZone: "Mars/Olympus", UpdatedAt: "2026-12-21T10:00:00Z",
		},
		"timeZone too long": {
			Type: ProfileCollection, TimeZone: strings.Repeat("a", 65), UpdatedAt: "2026-12-21T10:00:00Z",
		},
		"avatar invalid CID": func() ProfileRecord {
			b := *validAvatar()
			b.Ref.Link = "not-a-cid"
			return ProfileRecord{Type: ProfileCollection, Avatar: &b, UpdatedAt: "2026-12-21T10:00:00Z"}
		}(),
		"avatar bad mime": func() ProfileRecord {
			b := *validAvatar()
			b.MimeType = "image/gif"
			return ProfileRecord{Type: ProfileCollection, Avatar: &b, UpdatedAt: "2026-12-21T10:00:00Z"}
		}(),
		"avatar zero size": func() ProfileRecord {
			b := *validAvatar()
			b.Size = 0
			return ProfileRecord{Type: ProfileCollection, Avatar: &b, UpdatedAt: "2026-12-21T10:00:00Z"}
		}(),
		"avatar too large": func() ProfileRecord {
			b := *validAvatar()
			b.Size = 1000001
			return ProfileRecord{Type: ProfileCollection, Avatar: &b, UpdatedAt: "2026-12-21T10:00:00Z"}
		}(),
	}
	for name, bad := range cases {
		t.Run(name, func(t *testing.T) {
			if err := ValidateProfileRecord(bad); err == nil {
				t.Fatalf("ValidateProfileRecord accepted %+v", bad)
			}
		})
	}

	// All accepted avatar MIME types are valid.
	for _, mime := range []string{"image/png", "image/jpeg", "image/webp"} {
		b := *validAvatar()
		b.MimeType = mime
		if err := ValidateProfileRecord(ProfileRecord{
			Type: ProfileCollection, Avatar: &b, UpdatedAt: "2026-12-21T10:00:00Z",
		}); err != nil {
			t.Fatalf("ValidateProfileRecord rejected mime %q: %v", mime, err)
		}
	}
}

func TestProfileFromBluesky(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.FixedZone("CET", 2*60*60))
	bluesky := social.Profile{
		DID:         "did:plc:alice",
		Handle:      "alice.bsky.social",
		DisplayName: "  Alice \n Smith  ",
		Avatar:      "https://cdn.bsky.app/img/avatar/plain/did:plc:alice/bafkrei@jpeg",
	}

	rec, avatarURL := ProfileFromBluesky(bluesky, "Europe/Budapest", now)
	if rec.Type != ProfileCollection {
		t.Fatalf("Type = %q, want %q", rec.Type, ProfileCollection)
	}
	if rec.DisplayName != "Alice  Smith" {
		t.Fatalf("DisplayName = %q, want %q", rec.DisplayName, "Alice  Smith")
	}
	if rec.TimeZone != "Europe/Budapest" {
		t.Fatalf("TimeZone = %q, want Europe/Budapest", rec.TimeZone)
	}
	if rec.UpdatedAt != "2026-12-21T10:00:00Z" {
		t.Fatalf("UpdatedAt = %q, want 2026-12-21T10:00:00Z", rec.UpdatedAt)
	}
	if rec.Avatar != nil {
		t.Fatalf("Avatar = %+v, want nil (caller re-uploads it)", rec.Avatar)
	}
	if avatarURL != bluesky.Avatar {
		t.Fatalf("avatarURL = %q, want %q", avatarURL, bluesky.Avatar)
	}
	if err := ValidateProfileRecord(rec); err != nil {
		t.Fatalf("ValidateProfileRecord: %v", err)
	}

	// Long display names are truncated cleanly by rune and remain valid UTF-8.
	long := strings.Repeat("é", 80) + "tail"
	rec, _ = ProfileFromBluesky(social.Profile{DisplayName: long}, "", now)
	if got := utf8.RuneCountInString(rec.DisplayName); got != 64 {
		t.Fatalf("truncated DisplayName runes = %d, want 64", got)
	}
	if !utf8.ValidString(rec.DisplayName) {
		t.Fatal("truncated DisplayName is not valid UTF-8")
	}
	if err := ValidateProfileRecord(rec); err != nil {
		t.Fatalf("ValidateProfileRecord(truncated): %v", err)
	}

	// Invalid or Local time zones fall back to empty instead of failing import.
	for _, tz := range []string{"Mars/Olympus", "Local", strings.Repeat("a", 65)} {
		rec, _ = ProfileFromBluesky(social.Profile{DisplayName: "Alice"}, tz, now)
		if rec.TimeZone != "" {
			t.Fatalf("TimeZone = %q for invalid %q, want empty", rec.TimeZone, tz)
		}
		if err := ValidateProfileRecord(rec); err != nil {
			t.Fatalf("ValidateProfileRecord with invalid tz %q: %v", tz, err)
		}
	}
}

func TestProfileRecordPassesGoatLexValidate(t *testing.T) {
	goatPath, err := exec.LookPath("goat")
	if err != nil {
		t.Skip("goat not on PATH; skipping schema cross-check")
	}
	catalog := filepath.Join("..", "..", "..", "lexicons")

	avatarCID := cidOf(t, "goat-profile-avatar")
	avatar := spaces.BlobRef{Type: "blob", MimeType: "image/png", Size: 2048}
	avatar.Ref.Link = avatarCID
	rec := ProfileRecord{
		Type:        ProfileCollection,
		DisplayName: "Alice",
		Avatar:      &avatar,
		TimeZone:    "Europe/Budapest",
		UpdatedAt:   "2026-12-21T10:00:00Z",
	}
	if err := ValidateProfileRecord(rec); err != nil {
		t.Fatalf("ValidateProfileRecord: %v", err)
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	p := filepath.Join(t.TempDir(), "profile.json")
	if err := os.WriteFile(p, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(goatPath, "lex", "validate", "-c", catalog, p)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("goat lex validate failed for profile: %v\noutput: %s\njson: %s", err, out, raw)
	}
}

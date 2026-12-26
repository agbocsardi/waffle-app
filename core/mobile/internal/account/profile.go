package account

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"tangled.org/agbocsardi.com/sippy/core/atproto/dpop"
	"tangled.org/agbocsardi.com/sippy/core/atproto/identity"
	"tangled.org/agbocsardi.com/sippy/core/atproto/oauth"
	"tangled.org/agbocsardi.com/sippy/core/atproto/social"
	"tangled.org/agbocsardi.com/sippy/core/atproto/spaces"
	"tangled.org/agbocsardi.com/sippy/core/atproto/transport"
	"tangled.org/agbocsardi.com/sippy/core/blob"
	"tangled.org/agbocsardi.com/sippy/core/mobile/internal/netcfg"
	signerpkg "tangled.org/agbocsardi.com/sippy/core/mobile/internal/signer"
	"tangled.org/agbocsardi.com/sippy/core/waffle"
)

const profileTimeout = 30 * time.Second

// Session is the DPoP-bound account session the profile operations use.
type Session struct {
	DID           string
	PDSURL        string
	Issuer        string
	ClientID      string
	Scope         string
	AccessToken   string
	RefreshToken  string
	ExpiresAtUnix int64
	DPoPNonce     string
}

// DPoPSigner is a platform keystore P-256 key.
type DPoPSigner interface {
	PublicKeyX() []byte
	PublicKeyY() []byte
	Sign(digest []byte) ([]byte, error)
}

// Coordinator is the narrow session-coordination surface profile writes need.
type Coordinator interface {
	EnsureAccount(ctx context.Context) (spaces.Account, Session, error)
	RetrySpaces(ctx context.Context, fn func(spaces.Account) error) error
}

// Profile is the gomobile-bindable view of a Sippy or Bluesky profile.
type Profile struct {
	DID         string
	Handle      string
	DisplayName string
	TimeZone    string
	AvatarCID   string
	AvatarURL   string
	UpdatedAtMs int64
	FromBluesky bool
}

// ProfileClient reads and writes public Sippy profile records and looks up
// Bluesky profiles for optional import.
type ProfileClient struct {
	spaces *spaces.Client
	social *social.Client
}

// NewProfileClient returns a ProfileClient backed by the core's SSRF-guarded
// HTTPS-only transport and identity resolver.
func NewProfileClient() (*ProfileClient, error) {
	opts, plcURL := netcfg.Config()
	httpClient, err := transport.NewClient(opts)
	if err != nil {
		return nil, fmt.Errorf("mobile: build profile transport: %w", err)
	}
	resolver, err := identity.NewResolver(httpClient, plcURL)
	if err != nil {
		return nil, fmt.Errorf("mobile: build profile identity resolver: %w", err)
	}
	return &ProfileClient{
		spaces: &spaces.Client{HTTP: httpClient, Resolve: resolver.PDSEndpoint},
		social: &social.Client{HTTP: httpClient, BaseURL: social.PublicAppView},
	}, nil
}

// NewProfileClientWith wraps an existing spaces/social pair.
func NewProfileClientWith(spacesClient *spaces.Client, socialClient *social.Client) *ProfileClient {
	return &ProfileClient{spaces: spacesClient, social: socialClient}
}

// FetchProfile reads did's public app.sippy.temp.profile record. When no Sippy
// profile exists yet, it falls back to the actor's public Bluesky profile.
func (c *ProfileClient) FetchProfile(did string) (*Profile, error) {
	if c == nil || c.spaces == nil {
		return nil, errors.New("mobile: profile client is not initialized")
	}
	did = strings.TrimSpace(did)
	if !validProfileDID(did) {
		return nil, fmt.Errorf("mobile: fetch profile: invalid DID %q: %w", did, oauth.ErrInvalidInput)
	}

	ctx, cancel := context.WithTimeout(context.Background(), profileTimeout)
	defer cancel()

	var rec waffle.ProfileRecord
	if _, err := c.spaces.GetPublicRecord(ctx, did, waffle.ProfileCollection, waffle.ProfileRKey, &rec); err != nil {
		if !errors.Is(err, spaces.ErrNotFound) {
			return nil, fmt.Errorf("mobile: fetch Sippy profile %s: %w", did, err)
		}
		if c.social == nil {
			return nil, errors.New("mobile: profile client is not initialized")
		}
		bluesky, serr := c.social.GetProfile(ctx, did)
		if serr != nil {
			return nil, fmt.Errorf("mobile: no Sippy profile for %s and Bluesky lookup failed: %w", did, serr)
		}
		return profileFromBluesky(bluesky), nil
	}
	if err := waffle.ValidateProfileRecord(rec); err != nil {
		return nil, fmt.Errorf("mobile: invalid Sippy profile for %s: %w", did, err)
	}
	updatedAt, err := time.Parse(time.RFC3339Nano, rec.UpdatedAt)
	if err != nil {
		return nil, fmt.Errorf("mobile: invalid Sippy profile updatedAt for %s: %w", did, err)
	}
	profile := &Profile{
		DID:         did,
		DisplayName: rec.DisplayName,
		TimeZone:    rec.TimeZone,
		UpdatedAtMs: updatedAt.UnixMilli(),
		FromBluesky: false,
	}
	if rec.Avatar != nil {
		profile.AvatarCID = rec.Avatar.Ref.Link
	}
	return profile, nil
}

// PreviewBlueskyImport returns the public Bluesky profile for actor so the
// apps can offer to import its display name and avatar.
func (c *ProfileClient) PreviewBlueskyImport(actor string) (*Profile, error) {
	if c == nil || c.social == nil {
		return nil, errors.New("mobile: profile client is not initialized")
	}
	ctx, cancel := context.WithTimeout(context.Background(), socialTimeout)
	defer cancel()
	bluesky, err := c.social.GetProfile(ctx, actor)
	if err != nil {
		return nil, fmt.Errorf("mobile: preview Bluesky profile: %w", err)
	}
	return profileFromBluesky(bluesky), nil
}

func avatarBlobRef(avatarBytes []byte, avatarMime string) (*spaces.BlobRef, error) {
	if int64(len(avatarBytes)) > waffle.MaxProfileAvatarBytes {
		return nil, fmt.Errorf("mobile: avatar exceeds %d bytes: %w", waffle.MaxProfileAvatarBytes, oauth.ErrInvalidInput)
	}
	cid, err := blob.CIDForRaw(bytes.NewReader(avatarBytes))
	if err != nil {
		return nil, fmt.Errorf("mobile: compute avatar CID: %w", err)
	}
	ref := spaces.BlobRef{Type: "blob", MimeType: avatarMime, Size: int64(len(avatarBytes))}
	ref.Ref.Link = cid
	return &ref, nil
}

func uploadProfileAvatar(ctx context.Context, client *spaces.Client, acct spaces.Account, rec *waffle.ProfileRecord, avatarBytes []byte) error {
	want := *rec.Avatar
	got, err := client.UploadBlob(ctx, acct, want.MimeType, bytes.NewReader(avatarBytes), want.Size)
	if err != nil {
		return fmt.Errorf("mobile: upload profile avatar: %w", err)
	}
	if got.Ref.Link != want.Ref.Link || got.MimeType != want.MimeType || got.Size != want.Size {
		return fmt.Errorf("mobile: PDS returned a different avatar blob (cid %q, mime %q, size %d)",
			got.Ref.Link, got.MimeType, got.Size)
	}
	rec.Avatar = &got
	return waffle.ValidateProfileRecord(*rec)
}

func profileViewFromRecord(did string, rec waffle.ProfileRecord, updatedAt time.Time) *Profile {
	profile := &Profile{
		DID:         did,
		DisplayName: rec.DisplayName,
		TimeZone:    rec.TimeZone,
		UpdatedAtMs: updatedAt.UnixMilli(),
		FromBluesky: false,
	}
	if rec.Avatar != nil {
		profile.AvatarCID = rec.Avatar.Ref.Link
	}
	return profile
}

// SaveProfile validates and writes the user's public app.sippy.temp.profile
// record, optionally uploading an avatar blob first. Passing an empty
// avatarBytes omits (clears) the avatar on the replaced self record. The
// session's access token is DPoP-bound to signer.
func (c *ProfileClient) SaveProfile(session *Session, signer DPoPSigner, displayName, timeZone string, avatarBytes []byte, avatarMime string) (*Profile, error) {
	if c == nil || c.spaces == nil {
		return nil, errors.New("mobile: profile client is not initialized")
	}
	if session == nil {
		return nil, fmt.Errorf("mobile: session is required: %w", oauth.ErrInvalidInput)
	}
	did := strings.TrimSpace(session.DID)
	pds := strings.TrimSpace(session.PDSURL)
	token := strings.TrimSpace(session.AccessToken)
	if !validProfileDID(did) || pds == "" || token == "" {
		return nil, fmt.Errorf("mobile: session needs a DID, PDS URL and access token: %w", oauth.ErrInvalidInput)
	}

	adapter, err := signerpkg.New(signer)
	if err != nil {
		return nil, err
	}
	prover, err := dpop.NewProverWithSigner(adapter)
	if err != nil {
		return nil, fmt.Errorf("mobile: build profile DPoP prover: %w", err)
	}
	prover.SetNonce(session.Issuer, session.DPoPNonce)

	updatedAt := time.Now().UTC().Truncate(time.Second)
	rec := waffle.ProfileRecord{
		Type:        waffle.ProfileCollection,
		DisplayName: strings.TrimSpace(displayName),
		TimeZone:    strings.TrimSpace(timeZone),
		UpdatedAt:   updatedAt.Format(time.RFC3339),
	}
	if len(avatarBytes) > 0 {
		ref, err := avatarBlobRef(avatarBytes, avatarMime)
		if err != nil {
			return nil, err
		}
		rec.Avatar = ref
	}
	if err := waffle.ValidateProfileRecord(rec); err != nil {
		return nil, err
	}

	acct := spaces.Account{DID: did, PDS: pds, AccessJWT: token, DPoP: prover}
	ctx, cancel := context.WithTimeout(context.Background(), profileTimeout)
	defer cancel()

	if rec.Avatar != nil {
		if err := uploadProfileAvatar(ctx, c.spaces, acct, &rec, avatarBytes); err != nil {
			return nil, err
		}
	}

	if _, err := c.spaces.PutPublicRecord(ctx, acct, waffle.ProfileCollection, waffle.ProfileRKey, rec); err != nil {
		return nil, fmt.Errorf("mobile: save profile record: %w", err)
	}

	return profileViewFromRecord(did, rec, updatedAt), nil
}

// SaveProfileWithCoordinator refreshes the session via coord when needed,
// shares coord's DPoP prover (including automatic nonce retries), and saves
// the user's public app.sippy.temp.profile record.
//
// Avatar semantics:
//   - len(avatarBytes) > 0: upload new avatar and replace.
//   - len(avatarBytes) == 0 && removeAvatar: explicitly clear the avatar.
//   - len(avatarBytes) == 0 && !removeAvatar: preserve any existing published avatar.
func (c *ProfileClient) SaveProfileWithCoordinator(coord Coordinator, displayName, timeZone string, avatarBytes []byte, avatarMime string, removeAvatar bool) (*Profile, error) {
	if c == nil || c.spaces == nil {
		return nil, errors.New("mobile: profile client is not initialized")
	}
	if coord == nil {
		return nil, fmt.Errorf("mobile: session coordinator is required: %w", oauth.ErrInvalidInput)
	}
	ctx, cancel := context.WithTimeout(context.Background(), profileTimeout)
	defer cancel()

	_, sess, err := coord.EnsureAccount(ctx)
	if err != nil {
		return nil, err
	}
	did := sess.DID

	updatedAt := time.Now().UTC().Truncate(time.Second)
	rec := waffle.ProfileRecord{
		Type:        waffle.ProfileCollection,
		DisplayName: strings.TrimSpace(displayName),
		TimeZone:    strings.TrimSpace(timeZone),
		UpdatedAt:   updatedAt.Format(time.RFC3339),
	}
	if len(avatarBytes) > 0 {
		ref, err := avatarBlobRef(avatarBytes, avatarMime)
		if err != nil {
			return nil, err
		}
		rec.Avatar = ref
	} else if !removeAvatar {
		var existing waffle.ProfileRecord
		if _, err := c.spaces.GetPublicRecord(ctx, did, waffle.ProfileCollection, waffle.ProfileRKey, &existing); err == nil {
			if waffle.ValidateProfileRecord(existing) == nil && existing.Avatar != nil {
				copied := *existing.Avatar
				rec.Avatar = &copied
			}
		} else if !errors.Is(err, spaces.ErrNotFound) {
			return nil, fmt.Errorf("mobile: fetch existing profile before save: %w", err)
		}
	}

	if err := waffle.ValidateProfileRecord(rec); err != nil {
		return nil, err
	}

	recToSave := rec
	err = coord.RetrySpaces(ctx, func(acct spaces.Account) error {
		current := recToSave
		if len(avatarBytes) > 0 && current.Avatar != nil {
			if uerr := uploadProfileAvatar(ctx, c.spaces, acct, &current, avatarBytes); uerr != nil {
				return uerr
			}
		}
		if _, perr := c.spaces.PutPublicRecord(ctx, acct, waffle.ProfileCollection, waffle.ProfileRKey, current); perr != nil {
			return fmt.Errorf("mobile: save profile record: %w", perr)
		}
		rec = current
		return nil
	})
	if err != nil {
		return nil, err
	}

	return profileViewFromRecord(did, rec, updatedAt), nil
}

func profileFromBluesky(p social.Profile) *Profile {
	rec, avatarURL := waffle.ProfileFromBluesky(p, "", time.Now().UTC())
	return &Profile{
		DID:         p.DID,
		Handle:      p.Handle,
		DisplayName: rec.DisplayName,
		AvatarURL:   avatarURL,
		FromBluesky: true,
	}
}

func validProfileDID(did string) bool {
	if !strings.HasPrefix(did, "did:") || len(did) <= len("did:") || strings.TrimSpace(did) != did {
		return false
	}
	for i := 0; i < len(did); i++ {
		if did[i] <= 0x20 || did[i] == 0x7f {
			return false
		}
	}
	return true
}

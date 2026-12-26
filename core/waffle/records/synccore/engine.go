package synccore

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"tangled.org/agbocsardi.com/sippy/core/atproto/groups"
	"tangled.org/agbocsardi.com/sippy/core/atproto/social"
	"tangled.org/agbocsardi.com/sippy/core/atproto/spaces"
	"tangled.org/agbocsardi.com/sippy/core/snapshot"
	"tangled.org/agbocsardi.com/sippy/core/waffle/records"
)

// ErrPermissionDenied reports that the caller's role or conversation kind does
// not allow the requested lifecycle operation.
var ErrPermissionDenied = errors.New("waffle: permission denied")

// ErrGroupHostRequired reports that an atgrp group operation cannot be
// authorized or resolved because no group host client is configured.
var ErrGroupHostRequired = errors.New("waffle: group host not configured")

const (
	// RKeySelf is the record key used by single-instance records (settings,
	// memberKey, declaration, personal space key, keyBackup).
	RKeySelf = "self"
	// maxListPages bounds pagination over untrusted repositories.
	maxListPages = 100

	// ATGRPMembersSpaceType and ATGRPMembershipCollection describe atgrp membership.
	ATGRPMembersSpaceType     = "org.atgrp.members"
	ATGRPMembershipCollection = "org.atgrp.membership"

	KindGroup  = records.KindGroup
	KindDirect = records.KindDirect

	CollectionVideo       = records.CollectionVideo
	SpaceType             = records.SpaceType
	SpaceTypePersonal     = records.SpaceTypePersonal
	CollectionSettings    = records.CollectionSettings
	CollectionMemberKey   = records.CollectionMemberKey
	CollectionBookmark    = records.CollectionBookmark
	CollectionReadState   = records.CollectionReadState
	CollectionKeyBackup   = records.CollectionKeyBackup
	CollectionDeclaration = records.CollectionDeclaration

	ProfileCollection = records.ProfileCollection
	ProfileRKey       = records.ProfileRKey
	MediaKindPlain    = records.MediaKindPlain
)

type (
	BookmarkRecord    = records.BookmarkRecord
	ReadStateRecord   = records.ReadStateRecord
	SettingsRecord    = records.SettingsRecord
	MemberSettings    = records.MemberSettings
	MemberKeyRecord   = records.MemberKeyRecord
	DeclarationRecord = records.DeclarationRecord
	KeyBackupRecord   = records.KeyBackupRecord
	PublicKeyEntry    = records.PublicKeyEntry
	ProfileRecord     = records.ProfileRecord
	VideoRecord       = records.VideoRecord
	Media             = records.Media
	AspectRatio       = records.AspectRatio
)

type Kind = string

type role = records.Role

const (
	roleOwner  = records.RoleOwner
	roleMember = records.RoleMember
)

func IsValidDID(did string) bool { return records.IsValidDID(did) }

func ResolveSettings(entries []MemberSettings) (SettingsRecord, bool) {
	return records.ResolveSettings(entries)
}

func CleanAspect(width, height int64) (int64, int64) {
	return records.CleanAspect(width, height)
}

func NewSealer(durations []int64) (*records.Sealer, error) {
	return records.NewSealer(durations)
}

func VerifyBlob(ref spaces.BlobRef, sealed []byte) error {
	return records.VerifyBlob(ref, sealed)
}

func SelectActiveKey(memberKey *MemberKeyRecord, declaration *DeclarationRecord) (PublicKeyEntry, bool) {
	return records.SelectActiveKey(memberKey, declaration)
}

func ValidateProfileRecord(r ProfileRecord) error {
	return records.ValidateProfileRecord(r)
}

func ProfileFromBluesky(p social.Profile, timeZone string, now time.Time) (ProfileRecord, string) {
	return records.ProfileFromBluesky(p, timeZone, now)
}

// Engine is the network sync and conversation management engine over
// spaces.Client (and an optional groups.Client for group-host deployments).
// It holds no session state: callers pass the authenticated account for each
// operation, so one engine can serve a session's whole lifetime.
type Engine struct {
	PDS    *spaces.Client
	Groups *groups.Client
	Signer spaces.RequestSigner
	// Social optionally supplies public Bluesky profiles for people with no
	// Sippy profile record (non-fatal when nil or failing).
	Social *social.Client
	// Now optionally overrides the clock (tests / deterministic callers).
	Now func() time.Time
	// KnownMembers optionally supplies member DIDs discovered earlier for a
	// conversation space URI. It lets a non-owner sync spaces without access
	// to com.atproto.simplespace.listMembers.
	KnownMembers map[string][]string
	// RandomGroupHandle generates a group handle under the given domain.
	RandomGroupHandle func(domain string) (string, error)
}

// Result is one completed sync: the snapshot to cache plus the video IDs
// seen remotely through the viewer's readState sidecars.
type Result struct {
	Snapshot snapshot.Snapshot
	Seen     []string
}

func (e *Engine) now() time.Time {
	if e != nil && e.Now != nil {
		return e.Now().UTC()
	}
	return time.Now().UTC()
}

func (e *Engine) validate() error {
	if e == nil || e.PDS == nil {
		return errors.New("waffle: sync engine needs a spaces client")
	}
	if e.Signer == nil {
		return errors.New("waffle: sync engine needs a space request signer")
	}
	return nil
}

func ignorableSpaceError(err error) bool {
	return errors.Is(err, spaces.ErrNotFound) || errors.Is(err, spaces.ErrForbidden)
}

func permissionDeniedWrap(err error) error {
	if errors.Is(err, spaces.ErrForbidden) {
		return fmt.Errorf("%w: %w", ErrPermissionDenied, err)
	}
	return err
}

func (e *Engine) listAll(ctx context.Context, cred spaces.Credential, repoDID, collection string) ([]spaces.Record, error) {
	var out []spaces.Record
	cursor := ""
	seenCursors := make(map[string]struct{})
	for page := 0; page < maxListPages; page++ {
		records, next, err := e.PDS.ListRecords(ctx, cred, repoDID, collection, cursor)
		if err != nil {
			return nil, err
		}
		out = append(out, records...)
		if next == "" {
			return out, nil
		}
		if _, repeated := seenCursors[next]; repeated || next == cursor {
			return nil, errors.New("waffle: listRecords cursor cycle detected")
		}
		seenCursors[next] = struct{}{}
		cursor = next
	}
	return nil, errors.New("waffle: listRecords exceeded page limit")
}

// personalCredential obtains a credential for the account's personal space.
// When create is true a missing personal space is created; when false a
// missing space is reported as ok=false with no error so sync can treat it as
// an empty account without mutating the PDS.
func (e *Engine) personalCredential(ctx context.Context, acct spaces.Account, create bool) (uri string, cred spaces.Credential, ok bool, err error) {
	canonical := personalSpaceURI(acct.DID)
	cred, err = e.PDS.GetSpaceCredential(ctx, acct, canonical, e.Signer)
	if err == nil {
		return canonical, cred, true, nil
	}
	if !errors.Is(err, spaces.ErrNotFound) {
		return "", spaces.Credential{}, false, err
	}
	if !create {
		return "", spaces.Credential{}, false, nil
	}
	created, cerr := e.PDS.CreatePersonalSpace(ctx, acct, SpaceTypePersonal)
	if cerr != nil {
		return "", spaces.Credential{}, false, fmt.Errorf("waffle: create personal space: %w", cerr)
	}
	if created == "" {
		created = canonical
	}
	cred, err = e.PDS.GetSpaceCredential(ctx, acct, created, e.Signer)
	if err != nil {
		return "", spaces.Credential{}, false, err
	}
	return created, cred, true, nil
}

func (e *Engine) discoverMembers(ctx context.Context, viewer spaces.Account, space, ownerDID string, cred spaces.Credential, hints []string) []string {
	seen := make(map[string]struct{})
	members := make([]string, 0, 2+len(hints))
	add := func(did string) {
		if !IsValidDID(did) {
			return
		}
		if _, ok := seen[did]; ok {
			return
		}
		seen[did] = struct{}{}
		members = append(members, did)
	}
	add(ownerDID)
	add(viewer.DID)
	for _, did := range e.KnownMembers[space] {
		add(did)
	}
	for _, did := range hints {
		add(did)
	}
	if viewer.DID == ownerDID {
		if listed, err := e.listAllMembersStrict(ctx, viewer, space); err == nil {
			for _, member := range listed {
				add(member.DID)
			}
		}
	}
	return members
}

// listAllMembersStrict paginates simplespace.listMembers and propagates every
// error, cursor cycle, or page limit instead of returning partial membership.
func (e *Engine) listAllMembersStrict(ctx context.Context, owner spaces.Account, space string) ([]spaces.Member, error) {
	var out []spaces.Member
	cursor := ""
	seenCursors := make(map[string]struct{})
	for page := 0; page < maxListPages; page++ {
		listed, next, err := e.PDS.ListMembers(ctx, owner, space, cursor)
		if err != nil {
			return nil, fmt.Errorf("waffle: listMembers: %w", err)
		}
		out = append(out, listed...)
		if next == "" {
			return out, nil
		}
		if _, repeated := seenCursors[next]; repeated || next == cursor {
			return nil, errors.New("waffle: listMembers cursor cycle detected")
		}
		seenCursors[next] = struct{}{}
		cursor = next
	}
	return nil, errors.New("waffle: listMembers exceeded page limit")
}

// listAtgrpMembersStrict reads the authoritative membership list from an atgrp
// group's org.atgrp.members space.
func (e *Engine) listAtgrpMembersStrict(ctx context.Context, actor spaces.Account, groupDID string) ([]string, error) {
	membersSpace := "at://" + groupDID + "/space/" + ATGRPMembersSpaceType + "/" + RKeySelf
	cred, err := e.PDS.GetSpaceCredential(ctx, actor, membersSpace, e.Signer)
	if err != nil {
		return nil, fmt.Errorf("waffle: group members credential: %w", err)
	}
	records, err := e.listAll(ctx, cred, groupDID, ATGRPMembershipCollection)
	if err != nil {
		return nil, fmt.Errorf("waffle: list group memberships: %w", err)
	}
	seen := make(map[string]struct{}, len(records))
	out := make([]string, 0, len(records))
	for _, rec := range records {
		if !IsValidDID(rec.RKey) {
			continue
		}
		if _, dup := seen[rec.RKey]; dup {
			continue
		}
		seen[rec.RKey] = struct{}{}
		out = append(out, rec.RKey)
	}
	return out, nil
}

func atgrpRoleFromViewerRoles(roles []string) role {
	isMember := false
	for _, r := range roles {
		switch strings.ToLower(strings.TrimSpace(r)) {
		case "owner", "admin":
			return roleOwner
		case "member":
			isMember = true
		}
	}
	if isMember {
		return roleMember
	}
	return ""
}

// SameHostOrigin reports whether a and b are valid bare HTTPS origins that
// refer to the same host and port (treating explicit :443 as default).

func isGroupNotFound(err error) bool {
	var xerr *spaces.XRPCError
	if !errors.As(err, &xerr) {
		return false
	}
	return xerr.Status == http.StatusNotFound || xerr.Status == http.StatusNotImplemented
}

// lookupAtgrp determines whether ownerDID is an atgrp group on the explicitly
// configured group host. When no group host is configured, or when ownerDID
// resolves to a different host, it returns isGroup=false with zero org.atgrp
// calls so the caller uses plain simplespace rules. On a genuine group lookup
// against the matching configured host, only 404 and 501 are treated as
// non-group; auth failures (400 InvalidToken, 401), 403, and 5xx propagate.
func (e *Engine) lookupAtgrp(ctx context.Context, actor spaces.Account, ownerDID string) (*groups.Client, groups.GroupInfo, bool, error) {
	if e.Groups == nil || strings.TrimSpace(e.Groups.Host) == "" {
		return nil, groups.GroupInfo{}, false, nil
	}
	if e.PDS == nil || e.PDS.Resolve == nil {
		return nil, groups.GroupInfo{}, false, fmt.Errorf("%w: cannot resolve group host for %s", ErrGroupHostRequired, ownerDID)
	}
	origin, err := e.PDS.Resolve(ctx, ownerDID)
	if err != nil {
		return nil, groups.GroupInfo{}, false, fmt.Errorf("%w: resolve group host %s: %w", ErrGroupHostRequired, ownerDID, err)
	}
	if !SameHostOrigin(origin, e.Groups.Host) {
		return nil, groups.GroupInfo{}, false, nil
	}
	info, err := e.Groups.GetGroup(ctx, actor, ownerDID)
	if err == nil {
		return e.Groups, info, true, nil
	}
	if isGroupNotFound(err) {
		return e.Groups, groups.GroupInfo{}, false, nil
	}
	if errors.Is(err, spaces.ErrForbidden) {
		return nil, groups.GroupInfo{}, false, fmt.Errorf("%w: get group %s: %w", ErrPermissionDenied, ownerDID, err)
	}
	return nil, groups.GroupInfo{}, false, fmt.Errorf("%w: get group %s: %w", ErrGroupHostRequired, ownerDID, err)
}

// Sync reads the viewer's personal-space bookmarks and readState, then reads
// every non-archived conversation they bookmark and assembles a snapshot plus
// remotely seen video IDs. Malformed records are dropped without failing sync;
// missing/forbidden spaces are skipped gracefully.

type spaceAuthority struct {
	isAtgrp     bool
	groupDID    string
	groupClient *groups.Client
	role        role
	kind        Kind
	members     []string
	settings    SettingsRecord
	hasSettings bool
}

func (e *Engine) findPersonalBookmark(ctx context.Context, actor spaces.Account, space string) (personal string, rkey string, rec BookmarkRecord, found bool, err error) {
	if canonical, ok := CanonicalConversationSpace(space); ok {
		space = canonical
	}
	personal, cred, ok, err := e.personalCredential(ctx, actor, false)
	if err != nil {
		return "", "", BookmarkRecord{}, false, err
	}
	if !ok {
		return "", "", BookmarkRecord{}, false, nil
	}
	records, err := e.listAll(ctx, cred, actor.DID, CollectionBookmark)
	if err != nil {
		if ignorableSpaceError(err) {
			return personal, "", BookmarkRecord{}, false, nil
		}
		return "", "", BookmarkRecord{}, false, fmt.Errorf("waffle: list bookmarks: %w", err)
	}
	for _, record := range records {
		bm, valid := decodeBookmark(record.Value)
		if !valid {
			continue
		}
		bmSpace := bm.Space
		if canonical, ok := CanonicalConversationSpace(bmSpace); ok {
			bmSpace = canonical
		}
		if bmSpace == space {
			return personal, record.RKey, bm, true, nil
		}
	}
	return personal, "", BookmarkRecord{}, false, nil
}

func (e *Engine) readSettingsForMembers(ctx context.Context, cred spaces.Credential, members []string) (SettingsRecord, bool, error) {
	var entries []MemberSettings
	for _, member := range members {
		records, err := e.listAll(ctx, cred, member, CollectionSettings)
		if err != nil {
			if ignorableSpaceError(err) {
				continue
			}
			return SettingsRecord{}, false, err
		}
		for _, record := range records {
			if rec, valid := decodeSettings(record.Value); valid {
				entries = append(entries, MemberSettings{DID: member, Record: rec})
			}
		}
	}
	rec, found := ResolveSettings(entries)
	return rec, found, nil
}

// resolveSpaceAuthority determines whether space is atgrp-owned or user-owned,
// resolves actor's authoritative role and conversation kind, and collects
// member DIDs and settings. When requireAuthoritativeMembers is true, member
// listing errors fail closed rather than falling back to partial lists.
func (e *Engine) resolveSpaceAuthority(ctx context.Context, actor spaces.Account, space string, memberHints []string, requireAuthoritativeMembers bool) (spaceAuthority, error) {
	ownerDID, spaceKey, ok := parseConversationSpace(space)
	if !ok {
		return spaceAuthority{}, fmt.Errorf("waffle: invalid conversation space URI %q", space)
	}
	space = canonicalConversationSpace(ownerDID, spaceKey)
	if !IsValidDID(actor.DID) {
		return spaceAuthority{}, errors.New("waffle: invalid actor DID")
	}
	if ownerDID != actor.DID && e.Groups != nil && strings.TrimSpace(e.Groups.Host) != "" && e.PDS.Resolve == nil {
		return spaceAuthority{}, fmt.Errorf("%w: cannot resolve group host for %s", ErrGroupHostRequired, ownerDID)
	}

	bookmarkRKey, _, bookmark, hasBookmark, berr := e.findPersonalBookmark(ctx, actor, space)
	_ = bookmarkRKey
	if berr != nil {
		return spaceAuthority{}, berr
	}

	// Case 1: atgrp-owned group space (group DID != actor DID). Unless the
	// actor's personal bookmark explicitly marks a direct 1:1, probe the
	// explicitly configured group host when the owner DID resolves to it.
	if ownerDID != actor.DID && !(hasBookmark && bookmark.Kind == KindDirect) {
		groupClient, info, isGroup, err := e.lookupAtgrp(ctx, actor, ownerDID)
		if err != nil {
			return spaceAuthority{}, err
		}
		if isGroup {
			role := atgrpRoleFromViewerRoles(info.ViewerRoles)
			auth := spaceAuthority{
				isAtgrp:     true,
				groupDID:    ownerDID,
				groupClient: groupClient,
				role:        role,
				kind:        KindGroup,
			}
			members, merr := e.listAtgrpMembersStrict(ctx, actor, ownerDID)
			if merr != nil {
				if requireAuthoritativeMembers {
					if errors.Is(merr, spaces.ErrForbidden) {
						return spaceAuthority{}, fmt.Errorf("%w: %w", ErrPermissionDenied, merr)
					}
					return spaceAuthority{}, merr
				}
				members = filterValidDIDs(append([]string{actor.DID}, memberHints...))
			}
			auth.members = members
			cred, cerr := e.PDS.GetSpaceCredential(ctx, actor, space, e.Signer)
			if cerr != nil {
				if errors.Is(cerr, spaces.ErrForbidden) {
					return spaceAuthority{}, fmt.Errorf("waffle: conversation credential: %w", permissionDeniedWrap(cerr))
				}
				return spaceAuthority{}, fmt.Errorf("waffle: conversation credential: %w", cerr)
			}
			settings, found, serr := e.readSettingsForMembers(ctx, cred, members)
			if serr != nil {
				return spaceAuthority{}, serr
			}
			auth.settings = settings
			auth.hasSettings = found
			return auth, nil
		}
	}

	// Case 2: user-owned simplespace.
	cred, err := e.PDS.GetSpaceCredential(ctx, actor, space, e.Signer)
	if err != nil {
		if errors.Is(err, spaces.ErrForbidden) {
			return spaceAuthority{}, fmt.Errorf("waffle: conversation credential: %w (%w)", ErrPermissionDenied, err)
		}
		return spaceAuthority{}, fmt.Errorf("waffle: conversation credential: %w", err)
	}

	var members []string
	var role role
	if actor.DID == ownerDID {
		role = roleOwner
		listed, lerr := e.listAllMembersStrict(ctx, actor, space)
		if lerr != nil {
			if requireAuthoritativeMembers {
				return spaceAuthority{}, lerr
			}
		} else {
			raw := make([]string, 0, len(listed)+1)
			raw = append(raw, ownerDID)
			for _, m := range listed {
				raw = append(raw, m.DID)
			}
			members = filterValidDIDs(raw)
		}
		if len(members) == 0 {
			members = e.discoverMembers(ctx, actor, space, ownerDID, cred, memberHints)
		}
	} else {
		role = roleMember
		members = e.discoverMembers(ctx, actor, space, ownerDID, cred, memberHints)
	}

	settings, hasSettings, err := e.readSettingsForMembers(ctx, cred, members)
	if err != nil {
		return spaceAuthority{}, err
	}

	// Authoritative kind resolution:
	// 1. Personal bookmark's explicit Kind (owner-only personal space; peers cannot tamper).
	// 2. Owner's own settings record (never a peer's mutable title override): if
	//    owner set a non-blank title, it is a group even if a peer later wrote a
	//    blank settings record.
	// 3. Otherwise, for owner fail closed to KindDirect unless >2 members; for
	//    non-owner infer from resolved settings + members.
	var kind Kind
	if hasBookmark && bookmark.Kind != "" {
		kind = bookmark.Kind
	} else {
		ownerSettings, ownerFound, serr := e.readSettingsForMembers(ctx, cred, []string{ownerDID})
		if serr != nil {
			return spaceAuthority{}, serr
		}
		kindTitle := settings.Title
		if ownerFound {
			kindTitle = ownerSettings.Title
		}
		if ownerFound && strings.TrimSpace(ownerSettings.Title) != "" {
			kind = KindGroup
		} else if actor.DID == ownerDID {
			if !ownerFound && len(members) > 2 {
				kind = KindGroup
			} else {
				kind = KindDirect
			}
		} else {
			kind = conversationKind(ownerDID, members, kindTitle)
		}
	}

	return spaceAuthority{
		isAtgrp:     false,
		role:        role,
		kind:        kind,
		members:     members,
		settings:    settings,
		hasSettings: hasSettings,
	}, nil
}

// StartDirectSpace opens or creates the single 1:1 conversation for
// (actor.DID, peerDID) by scanning actor's authoritative personal-space
// bookmarks first (so deduplication holds even when local cache is empty or
// after peer withdrawal).

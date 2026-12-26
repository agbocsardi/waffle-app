package waffle

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"tangled.org/agbocsardi.com/sippy/core/atproto/groups"
	"tangled.org/agbocsardi.com/sippy/core/atproto/social"
	"tangled.org/agbocsardi.com/sippy/core/atproto/spaces"
	"tangled.org/agbocsardi.com/sippy/core/blob"
	"tangled.org/agbocsardi.com/sippy/core/groupkeys"
	"tangled.org/agbocsardi.com/sippy/core/media"
	"tangled.org/agbocsardi.com/sippy/core/snapshot"
)

const (
	// rkeySelf is the record key used by single-instance records (settings,
	// memberKey, declaration, personal space key, keyBackup).
	rkeySelf = "self"
	// maxListPages bounds pagination over untrusted repositories.
	maxListPages = 100
	// tidAlphabet and tidLength follow the AT Protocol TID syntax.
	tidAlphabet = "234567abcdefghijklmnopqrstuvwxyz"
	tidLength   = 13

	atgrpMembersSpaceType     = "org.atgrp.members"
	atgrpMembershipCollection = "org.atgrp.membership"
)

var (
	tidMu       sync.Mutex
	tidClockSet bool
	tidClockID  uint16
	tidLastUs   int64

	readStateLocks sync.Map // personal-space key -> *sync.Mutex
)

// SyncEngine is the network sync and conversation management engine over
// spaces.Client (and an optional groups.Client for group-host deployments).
// It holds no session state: callers pass the authenticated account for each
// operation, so one engine can serve a session's whole lifetime.
type SyncEngine struct {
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
}

// SyncResult is one completed sync: the snapshot to cache plus the video IDs
// seen remotely through the viewer's readState sidecars.
type SyncResult struct {
	Snapshot snapshot.Snapshot
	Seen     []string
}

// NewSyncEngine builds an engine over the given wire clients and request
// signer. groupsClient may be nil for direct PDS deployments.
func NewSyncEngine(pds *spaces.Client, groupsClient *groups.Client, signer spaces.RequestSigner) *SyncEngine {
	return &SyncEngine{PDS: pds, Groups: groupsClient, Signer: signer, Now: time.Now}
}

func (e *SyncEngine) now() time.Time {
	if e != nil && e.Now != nil {
		return e.Now().UTC()
	}
	return time.Now().UTC()
}

func (e *SyncEngine) validate() error {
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

func personalSpaceURI(did string) string {
	return "at://" + did + "/space/" + SpaceTypePersonal + "/" + rkeySelf
}

func validSpaceKey(key string) bool {
	if len(key) == 0 || len(key) > 512 || key == "." || key == ".." {
		return false
	}
	for i := 0; i < len(key); i++ {
		c := key[i]
		ok := (c >= 'a' && c <= 'z') ||
			(c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') ||
			c == '.' || c == '-' || c == '_' || c == '~' || c == ':'
		if !ok {
			return false
		}
	}
	return true
}

// parseConversationSpace extracts the owner DID and space key from
// at://<owner>/space/<type>/<key>.
func parseConversationSpace(uri string) (owner, key string, ok bool) {
	if strings.HasPrefix(uri, "at://") {
		parts := strings.Split(strings.TrimPrefix(uri, "at://"), "/")
		if len(parts) == 4 && IsValidDID(parts[0]) && parts[1] == "space" && parts[2] == SpaceType && validSpaceKey(parts[3]) {
			return parts[0], parts[3], true
		}
	}
	return "", "", false
}

// PersonalSpaceURI returns the canonical personal-space URI for did.
func PersonalSpaceURI(did string) string { return personalSpaceURI(did) }

func canonicalConversationSpace(ownerDID, spaceKey string) string {
	return "at://" + ownerDID + "/space/" + SpaceType + "/" + spaceKey
}

// CanonicalConversationSpace parses uri and returns its canonical
// "at://<owner>/space/<type>/<key>" form, reporting false when uri is invalid.
func CanonicalConversationSpace(uri string) (string, bool) {
	owner, key, ok := parseConversationSpace(uri)
	if !ok {
		return "", false
	}
	return canonicalConversationSpace(owner, key), true
}

// ParseConversationSpace extracts the owner DID and space key from a
// conversation space URI, and reports whether the URI is one.
func ParseConversationSpace(uri string) (owner, key string, ok bool) {
	return parseConversationSpace(uri)
}

func (e *SyncEngine) listAll(ctx context.Context, cred spaces.Credential, repoDID, collection string) ([]spaces.Record, error) {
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
func (e *SyncEngine) personalCredential(ctx context.Context, acct spaces.Account, create bool) (uri string, cred spaces.Credential, ok bool, err error) {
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

func decodeBookmark(raw json.RawMessage) (BookmarkRecord, bool) {
	var rec BookmarkRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return BookmarkRecord{}, false
	}
	if err := rec.Validate(); err != nil {
		return BookmarkRecord{}, false
	}
	return rec, true
}

func decodeReadState(raw json.RawMessage) (ReadStateRecord, bool) {
	var rec ReadStateRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return ReadStateRecord{}, false
	}
	if err := rec.Validate(); err != nil {
		return ReadStateRecord{}, false
	}
	return rec, true
}

func decodeSettings(raw json.RawMessage) (SettingsRecord, bool) {
	var rec SettingsRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return SettingsRecord{}, false
	}
	if err := rec.Validate(); err != nil {
		return SettingsRecord{}, false
	}
	return rec, true
}

func decodeMemberKey(raw json.RawMessage) (MemberKeyRecord, bool) {
	var rec MemberKeyRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return MemberKeyRecord{}, false
	}
	if err := rec.Validate(); err != nil {
		return MemberKeyRecord{}, false
	}
	return rec, true
}

func decodeVideoRecord(raw json.RawMessage) (VideoRecord, time.Time, bool) {
	var rec VideoRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return VideoRecord{}, time.Time{}, false
	}
	if err := rec.Validate(); err != nil {
		return VideoRecord{}, time.Time{}, false
	}
	createdAt, err := time.Parse(time.RFC3339Nano, rec.CreatedAt)
	if err != nil {
		return VideoRecord{}, time.Time{}, false
	}
	return rec, createdAt.UTC(), true
}

func videoID(spaceURI, authorDID, rkey string) string {
	if canonical, ok := CanonicalConversationSpace(spaceURI); ok {
		spaceURI = canonical
	}
	return spaceURI + "/" + authorDID + "/" + rkey
}

// VideoID returns the stable cache ID for a video record in a space.
func VideoID(spaceURI, authorDID, rkey string) string {
	return videoID(spaceURI, authorDID, rkey)
}

// ParseVideoID splits a cache video ID produced by VideoID back into its space
// URI, author DID and record key, reporting false when any part is malformed.
func ParseVideoID(id string) (space, authorDID, rkey string, ok bool) {
	last := strings.LastIndexByte(id, '/')
	if last <= 0 || last == len(id)-1 {
		return "", "", "", false
	}
	rkey = id[last+1:]
	rest := id[:last]
	prev := strings.LastIndexByte(rest, '/')
	if prev <= 0 || prev == len(rest)-1 {
		return "", "", "", false
	}
	authorDID = rest[prev+1:]
	space = rest[:prev]
	canonical, valid := CanonicalConversationSpace(space)
	if !valid {
		return "", "", "", false
	}
	if !validVideoAuthorDID(authorDID) || !validVideoRKey(rkey) {
		return "", "", "", false
	}
	return canonical, authorDID, rkey, true
}

func validVideoAuthorDID(did string) bool {
	return IsValidDID(did)
}

func validVideoRKey(rkey string) bool {
	if rkey == "" || rkey == "." || rkey == ".." || strings.TrimSpace(rkey) != rkey {
		return false
	}
	for i := 0; i < len(rkey); i++ {
		if rkey[i] <= 0x20 || rkey[i] == 0x7f || rkey[i] == '|' || rkey[i] == '/' {
			return false
		}
	}
	return true
}

func videoBlobRefs(rec VideoRecord) (videoCID, posterCID string) {
	if rec.Media.Kind == MediaKindPlain {
		videoCID = rec.Media.Video.Ref.Link
	}
	if rec.Media.Poster != nil {
		posterCID = rec.Media.Poster.Ref.Link
	}
	return videoCID, posterCID
}

func conversationKind(ownerDID string, members []string, title string) Kind {
	ownerIsMember := false
	for _, did := range members {
		if did == ownerDID {
			ownerIsMember = true
			break
		}
	}
	if ownerIsMember && len(members) == 2 && strings.TrimSpace(title) == "" {
		return KindDirect
	}
	return KindGroup
}

// discoverMembers returns the member DIDs to read for a conversation space.
// An owner can list members directly; anyone else falls back to the owner,
// the viewer, previously known members and any DIDs supplied as hints. All
// candidate DIDs are strictly validated so malformed untrusted hints never
// break Sync.
func (e *SyncEngine) discoverMembers(ctx context.Context, viewer spaces.Account, space, ownerDID string, cred spaces.Credential, hints []string) []string {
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
func (e *SyncEngine) listAllMembersStrict(ctx context.Context, owner spaces.Account, space string) ([]spaces.Member, error) {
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
func (e *SyncEngine) listAtgrpMembersStrict(ctx context.Context, actor spaces.Account, groupDID string) ([]string, error) {
	membersSpace := "at://" + groupDID + "/space/" + atgrpMembersSpaceType + "/" + rkeySelf
	cred, err := e.PDS.GetSpaceCredential(ctx, actor, membersSpace, e.Signer)
	if err != nil {
		return nil, fmt.Errorf("waffle: group members credential: %w", err)
	}
	records, err := e.listAll(ctx, cred, groupDID, atgrpMembershipCollection)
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

func atgrpRoleFromViewerRoles(roles []string) Role {
	isMember := false
	for _, r := range roles {
		switch strings.ToLower(strings.TrimSpace(r)) {
		case "owner", "admin":
			return RoleOwner
		case "member":
			isMember = true
		}
	}
	if isMember {
		return RoleMember
	}
	return ""
}

// SameHostOrigin reports whether a and b are valid bare HTTPS origins that
// refer to the same host and port (treating explicit :443 as default).
func SameHostOrigin(a, b string) bool {
	ha, pa, okA := parseHTTPSOrigin(a)
	hb, pb, okB := parseHTTPSOrigin(b)
	return okA && okB && ha == hb && pa == pb
}

func parseHTTPSOrigin(raw string) (host, port string, ok bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", "", false
	}
	if !strings.EqualFold(u.Scheme, "https") || u.Hostname() == "" {
		return "", "", false
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return "", "", false
	}
	port = u.Port()
	if port == "" {
		port = "443"
	}
	return strings.ToLower(u.Hostname()), port, true
}

// isGroupNotFound reports whether err from a genuine group lookup means the
// owner is not a group (HTTP 404 or HTTP 501 only). Auth failures (e.g. 400
// InvalidToken, 401) and upstream 5xx errors are never treated as non-group.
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
func (e *SyncEngine) lookupAtgrp(ctx context.Context, actor spaces.Account, ownerDID string) (*groups.Client, groups.GroupInfo, bool, error) {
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
func (e *SyncEngine) Sync(ctx context.Context, viewer spaces.Account) (*SyncResult, error) {
	if err := e.validate(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(viewer.DID) == "" {
		return nil, errors.New("waffle: sync needs a viewer DID")
	}
	snap := snapshot.Snapshot{Version: snapshot.SnapshotVersion, ViewerDID: viewer.DID}
	seenIDs := make(map[string]struct{})
	peopleAdded := make(map[string]struct{})
	addPerson := func(did string) {
		if did == "" {
			return
		}
		if _, ok := peopleAdded[did]; ok {
			return
		}
		peopleAdded[did] = struct{}{}
		snap.People = append(snap.People, snapshot.Person{DID: did})
	}
	addPerson(viewer.DID)

	type bookmarkEntry struct {
		rkey string
		rec  BookmarkRecord
	}
	var bookmarks []bookmarkEntry
	readStates := make(map[string]ReadStateRecord)

	_, pcred, ok, err := e.personalCredential(ctx, viewer, false)
	if err != nil {
		return nil, fmt.Errorf("waffle: sync personal space: %w", err)
	}
	if ok {
		records, err := e.listAll(ctx, pcred, viewer.DID, CollectionBookmark)
		if err != nil && !ignorableSpaceError(err) {
			return nil, fmt.Errorf("waffle: sync bookmarks: %w", err)
		}
		for _, record := range records {
			rec, valid := decodeBookmark(record.Value)
			if !valid {
				continue
			}
			bookmarks = append(bookmarks, bookmarkEntry{rkey: record.RKey, rec: rec})
		}
		rsRecords, err := e.listAll(ctx, pcred, viewer.DID, CollectionReadState)
		if err != nil && !ignorableSpaceError(err) {
			return nil, fmt.Errorf("waffle: sync readState: %w", err)
		}
		for _, record := range rsRecords {
			if rec, valid := decodeReadState(record.Value); valid {
				readStates[record.RKey] = rec
			}
		}
	}

	for _, bm := range bookmarks {
		if bm.rec.Archived {
			continue
		}
		space, validSpace := CanonicalConversationSpace(bm.rec.Space)
		if !validSpace {
			continue
		}
		owner, _, _ := parseConversationSpace(space)
		hints := make([]string, 0, len(e.KnownMembers[space])+len(e.KnownMembers[bm.rec.Space])+len(bm.rec.MemberDIDs))
		hints = append(hints, e.KnownMembers[space]...)
		hints = append(hints, e.KnownMembers[bm.rec.Space]...)
		hints = append(hints, bm.rec.MemberDIDs...)
		var members []string
		isAtgrp := false
		if owner != viewer.DID && bm.rec.Kind != KindDirect {
			_, _, isGroup, gerr := e.lookupAtgrp(ctx, viewer, owner)
			if gerr != nil {
				if errors.Is(gerr, ErrPermissionDenied) || errors.Is(gerr, spaces.ErrForbidden) {
					continue
				}
				return nil, gerr
			}
			if isGroup {
				isAtgrp = true
				gm, merr := e.listAtgrpMembersStrict(ctx, viewer, owner)
				if merr != nil {
					if ignorableSpaceError(merr) {
						continue
					}
					return nil, merr
				}
				members = gm
			}
		}
		cred, err := e.PDS.GetSpaceCredential(ctx, viewer, space, e.Signer)
		if err != nil {
			if ignorableSpaceError(err) {
				continue
			}
			return nil, fmt.Errorf("waffle: sync space %s credential: %w", space, err)
		}
		if len(members) == 0 {
			members = e.discoverMembers(ctx, viewer, space, owner, cred, hints)
		}
		var settingsEntries []MemberSettings
		var conversationVideos []snapshot.Video

		for _, member := range members {
			addPerson(member)
			// Settings: any member may write one; all valid ones compete.
			settingsRecords, err := e.listAll(ctx, cred, member, CollectionSettings)
			if err != nil && !ignorableSpaceError(err) {
				return nil, fmt.Errorf("waffle: sync settings %s %s: %w", space, member, err)
			}
			for _, record := range settingsRecords {
				if rec, valid := decodeSettings(record.Value); valid {
					settingsEntries = append(settingsEntries, MemberSettings{DID: member, Record: rec})
				}
			}
			// Videos: decode and validate every record from untrusted repos.
			videoRecords, err := e.listAll(ctx, cred, member, CollectionVideo)
			if err != nil && !ignorableSpaceError(err) {
				return nil, fmt.Errorf("waffle: sync videos %s %s: %w", space, member, err)
			}
			for _, record := range videoRecords {
				rec, createdAt, valid := decodeVideoRecord(record.Value)
				if !valid {
					continue
				}
				videoCID, posterCID := videoBlobRefs(rec)
				video := snapshot.Video{
					ID:             videoID(space, member, record.RKey),
					ConversationID: space,
					AuthorDID:      member,
					CreatedAt:      createdAt,
					DurationMs:     rec.DurationMs,
					MediaKind:      rec.Media.Kind,
					VideoCID:       videoCID,
					PosterCID:      posterCID,
				}
				if rec.AspectRatio != nil {
					video.AspectWidth = rec.AspectRatio.Width
					video.AspectHeight = rec.AspectRatio.Height
				}
				conversationVideos = append(conversationVideos, video)
			}
		}

		settings, hasSettings := ResolveSettings(settingsEntries)
		title := ""
		var days []time.Weekday
		if hasSettings {
			title = settings.Title
			for _, day := range settings.Days {
				days = append(days, time.Weekday(day))
			}
		}
		kind := conversationKind(owner, members, title)
		if isAtgrp {
			kind = KindGroup
		} else if bm.rec.Kind != "" {
			kind = bm.rec.Kind
		}
		if kind == KindDirect {
			title = ""
		}
		since, _ := time.Parse(time.RFC3339Nano, bm.rec.JoinedAt)
		snap.Conversations = append(snap.Conversations, snapshot.Conversation{
			ID:         space,
			Kind:       kind,
			Title:      title,
			OwnerDID:   owner,
			MemberDIDs: members,
			Days:       days,
			Since:      since.UTC(),
		})
		snap.Videos = append(snap.Videos, conversationVideos...)

		if rs, ok := readStates[bm.rkey]; ok {
			if lastSeen, err := time.Parse(time.RFC3339Nano, rs.LastSeenAt); err == nil {
				lastSeen = lastSeen.UTC()
				for _, video := range conversationVideos {
					if !video.CreatedAt.After(lastSeen) {
						seenIDs[video.ID] = struct{}{}
					}
				}
			}
		}
	}

	seen := make([]string, 0, len(seenIDs))
	for id := range seenIDs {
		seen = append(seen, id)
	}
	sort.Strings(seen)
	e.hydrateProfiles(ctx, &snap)
	return &SyncResult{Snapshot: snap, Seen: seen}, nil
}

// hydrateProfiles fills each person's public profile best-effort. A Sippy
// profile record wins; only a missing record falls back to Bluesky. Any error
// or invalid record leaves that person's profile fields blank so sync never
// fails because one friend's profile is broken or offline.
func (e *SyncEngine) hydrateProfiles(ctx context.Context, snap *snapshot.Snapshot) {
	for i := range snap.People {
		if ctx.Err() != nil {
			return
		}
		person := &snap.People[i]
		if person.DID == "" {
			continue
		}
		var rec ProfileRecord
		_, err := e.PDS.GetPublicRecord(ctx, person.DID, ProfileCollection, ProfileRKey, &rec)
		if err == nil {
			if ValidateProfileRecord(rec) != nil {
				continue
			}
			person.DisplayName = rec.DisplayName
			person.TimeZone = rec.TimeZone
			if rec.Avatar != nil {
				person.AvatarCID = rec.Avatar.Ref.Link
			}
			continue
		}
		if !errors.Is(err, spaces.ErrNotFound) || e.Social == nil {
			continue
		}
		profile, serr := e.Social.GetProfile(ctx, person.DID)
		if serr != nil || profile.DID != person.DID {
			continue
		}
		mapped, avatarURL := ProfileFromBluesky(profile, "", e.now())
		person.Handle = profile.Handle
		person.DisplayName = mapped.DisplayName
		person.AvatarURL = avatarURL
	}
}

// FetchVideoRecord reads and validates one app.sippy.temp.video record from
// an untrusted space repository.
func (e *SyncEngine) FetchVideoRecord(ctx context.Context, viewer spaces.Account, space, authorDID, rkey string) (VideoRecord, error) {
	if err := e.validate(); err != nil {
		return VideoRecord{}, err
	}
	canonical, ok := CanonicalConversationSpace(space)
	if !ok {
		return VideoRecord{}, fmt.Errorf("waffle: invalid conversation space URI %q", space)
	}
	space = canonical
	if !validVideoAuthorDID(authorDID) {
		return VideoRecord{}, fmt.Errorf("waffle: invalid author DID %q", authorDID)
	}
	if !validVideoRKey(rkey) {
		return VideoRecord{}, fmt.Errorf("waffle: invalid video record key %q", rkey)
	}
	cred, err := e.PDS.GetSpaceCredential(ctx, viewer, space, e.Signer)
	if err != nil {
		return VideoRecord{}, fmt.Errorf("waffle: conversation credential: %w", permissionDeniedWrap(err))
	}
	var rec VideoRecord
	if _, err := e.PDS.GetRecord(ctx, cred, authorDID, CollectionVideo, rkey, &rec); err != nil {
		return VideoRecord{}, fmt.Errorf("waffle: get video record: %w", err)
	}
	if err := rec.Validate(); err != nil {
		return VideoRecord{}, err
	}
	return rec, nil
}

func validateDownloadBlobRef(ref spaces.BlobRef) error {
	if err := blob.ValidateCID(ref.Ref.Link); err != nil {
		return fmt.Errorf("waffle: blob reference: %w", err)
	}
	if ref.Size <= 0 || ref.Size > maxSegmentBytes {
		return fmt.Errorf("waffle: blob size %d is outside (0, %d]", ref.Size, maxSegmentBytes)
	}
	return nil
}

// DownloadVerifiedBlob downloads one space blob for authorDID and verifies its
// size and CID before returning it.
func (e *SyncEngine) DownloadVerifiedBlob(ctx context.Context, viewer spaces.Account, space, authorDID string, ref spaces.BlobRef) ([]byte, error) {
	if err := e.validate(); err != nil {
		return nil, err
	}
	canonical, ok := CanonicalConversationSpace(space)
	if !ok {
		return nil, fmt.Errorf("waffle: invalid conversation space URI %q", space)
	}
	space = canonical
	if !validVideoAuthorDID(authorDID) {
		return nil, fmt.Errorf("waffle: invalid author DID %q", authorDID)
	}
	if err := validateDownloadBlobRef(ref); err != nil {
		return nil, err
	}
	cred, err := e.PDS.GetSpaceCredential(ctx, viewer, space, e.Signer)
	if err != nil {
		return nil, fmt.Errorf("waffle: conversation credential: %w", permissionDeniedWrap(err))
	}
	return e.DownloadVerifiedBlobWithCred(ctx, cred, authorDID, ref)
}

// DownloadVerifiedBlobWithCred downloads and verifies one blob using an
// existing space credential, so callers can reuse it across init and segments.
func (e *SyncEngine) DownloadVerifiedBlobWithCred(ctx context.Context, cred spaces.Credential, authorDID string, ref spaces.BlobRef) ([]byte, error) {
	if err := e.validate(); err != nil {
		return nil, err
	}
	if !validVideoAuthorDID(authorDID) {
		return nil, fmt.Errorf("waffle: invalid author DID %q", authorDID)
	}
	if err := validateDownloadBlobRef(ref); err != nil {
		return nil, err
	}
	body, _, err := e.PDS.GetBlob(ctx, cred, authorDID, ref.Ref.Link)
	if err != nil {
		return nil, fmt.Errorf("waffle: get blob: %w", err)
	}
	defer body.Close()
	data, err := io.ReadAll(io.LimitReader(body, ref.Size+1))
	if err != nil {
		return nil, fmt.Errorf("waffle: read blob: %w", err)
	}
	if err := VerifyBlob(ref, data); err != nil {
		return nil, fmt.Errorf("%w: %s", err, ref.Ref.Link)
	}
	return data, nil
}

func cloneInts(in []int) []int {
	if len(in) == 0 {
		return nil
	}
	return append([]int(nil), in...)
}

func weekdaysFromInts(days []int) []time.Weekday {
	if len(days) == 0 {
		return nil
	}
	out := make([]time.Weekday, 0, len(days))
	for _, day := range days {
		out = append(out, time.Weekday(day))
	}
	return out
}

func validMemberDID(did string) bool {
	return IsValidDID(did)
}

func containsDID(list []string, target string) bool {
	for _, did := range list {
		if did == target {
			return true
		}
	}
	return false
}

func filterValidDIDs(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, did := range in {
		if !IsValidDID(did) {
			continue
		}
		if _, dup := seen[did]; dup {
			continue
		}
		seen[did] = struct{}{}
		out = append(out, did)
	}
	return out
}

type spaceAuthority struct {
	isAtgrp     bool
	groupDID    string
	groupClient *groups.Client
	role        Role
	kind        Kind
	members     []string
	settings    SettingsRecord
	hasSettings bool
}

func (e *SyncEngine) findPersonalBookmark(ctx context.Context, actor spaces.Account, space string) (personal string, rkey string, rec BookmarkRecord, found bool, err error) {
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

func (e *SyncEngine) readSettingsForMembers(ctx context.Context, cred spaces.Credential, members []string) (SettingsRecord, bool, error) {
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
func (e *SyncEngine) resolveSpaceAuthority(ctx context.Context, actor spaces.Account, space string, memberHints []string, requireAuthoritativeMembers bool) (spaceAuthority, error) {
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
	var role Role
	if actor.DID == ownerDID {
		role = RoleOwner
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
		role = RoleMember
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
func (e *SyncEngine) StartDirectSpace(ctx context.Context, actor spaces.Account, peerDID string, days []int) (snapshot.Conversation, error) {
	if err := e.validate(); err != nil {
		return snapshot.Conversation{}, err
	}
	if !IsValidDID(actor.DID) {
		return snapshot.Conversation{}, errors.New("waffle: StartDirectSpace needs a valid actor DID")
	}
	peerDID = strings.TrimSpace(peerDID)
	if !validMemberDID(peerDID) {
		return snapshot.Conversation{}, fmt.Errorf("waffle: invalid peer DID %q", peerDID)
	}
	if peerDID == actor.DID {
		return snapshot.Conversation{}, errors.New("waffle: cannot start a direct conversation with yourself")
	}

	personal, pcred, hasPersonal, err := e.personalCredential(ctx, actor, false)
	if err != nil {
		return snapshot.Conversation{}, fmt.Errorf("waffle: check personal space: %w", err)
	}
	if hasPersonal {
		records, lerr := e.listAll(ctx, pcred, actor.DID, CollectionBookmark)
		if lerr != nil && !ignorableSpaceError(lerr) {
			return snapshot.Conversation{}, fmt.Errorf("waffle: list bookmarks: %w", lerr)
		}
		for _, record := range records {
			bm, valid := decodeBookmark(record.Value)
			if !valid {
				continue
			}
			space, validSpace := CanonicalConversationSpace(bm.Space)
			if !validSpace {
				continue
			}
			ownerDID, _, _ := parseConversationSpace(space)
			matchesOwnerDirect := ownerDID == actor.DID && bm.Kind == KindDirect && bm.PeerDID == peerDID
			matchesPeerDirect := ownerDID == peerDID && (bm.Kind == KindDirect || (bm.Kind == "" && bm.PeerDID == peerDID))
			if !matchesOwnerDirect && !matchesPeerDirect {
				// Legacy owner-owned direct bookmark without Kind/PeerDID: check
				// live member list and owner settings if owner == actor.
				if ownerDID == actor.DID && bm.Kind == "" {
					if listed, merr := e.listAllMembersStrict(ctx, actor, space); merr == nil {
						hasPeer := false
						for _, m := range listed {
							if m.DID == peerDID {
								hasPeer = true
								break
							}
						}
						if hasPeer && len(listed) <= 2 {
							if cred, cerr := e.PDS.GetSpaceCredential(ctx, actor, space, e.Signer); cerr == nil {
								oset, ofound, _ := e.readSettingsForMembers(ctx, cred, []string{actor.DID})
								if !ofound || strings.TrimSpace(oset.Title) == "" {
									matchesOwnerDirect = true
								}
							}
						}
					}
				}
			}
			if matchesOwnerDirect {
				// Owner re-starting existing 1:1: re-issue space access and unarchive bookmark.
				if err := e.PDS.PutMember(ctx, actor, space, peerDID, true, true); err != nil {
					return snapshot.Conversation{}, fmt.Errorf("waffle: grant peer access: %w", err)
				}
				if bm.Archived || bm.Kind != KindDirect || bm.PeerDID != peerDID || bm.Space != space {
					updated := bm
					updated.Space = space
					updated.Archived = false
					updated.Kind = KindDirect
					updated.PeerDID = peerDID
					if _, err := e.PDS.PutRecord(ctx, actor, personal, CollectionBookmark, record.RKey, updated); err != nil {
						return snapshot.Conversation{}, fmt.Errorf("waffle: update bookmark: %w", err)
					}
				}
				var convDays []time.Weekday
				if cred, cerr := e.PDS.GetSpaceCredential(ctx, actor, space, e.Signer); cerr == nil {
					if settings, found, serr := e.readSettingsForMembers(ctx, cred, []string{actor.DID, peerDID}); serr == nil && found {
						convDays = weekdaysFromInts(settings.Days)
					}
				}
				since, _ := time.Parse(time.RFC3339Nano, bm.JoinedAt)
				return snapshot.Conversation{
					ID:         space,
					Kind:       KindDirect,
					Title:      "",
					OwnerDID:   actor.DID,
					MemberDIDs: []string{actor.DID, peerDID},
					Days:       convDays,
					Since:      since.UTC(),
				}, nil
			}
			if matchesPeerDirect {
				// Peer owns the 1:1. If the viewer previously left (archived tombstone),
				// spec/conversations.md requires refusing until the owner invites them back.
				if bm.Archived {
					return snapshot.Conversation{}, fmt.Errorf("waffle: direct conversation was left; owner must re-invite: %w", ErrPermissionDenied)
				}
				cred, cerr := e.PDS.GetSpaceCredential(ctx, actor, space, e.Signer)
				if cerr != nil {
					if errors.Is(cerr, spaces.ErrForbidden) || errors.Is(cerr, spaces.ErrNotFound) {
						return snapshot.Conversation{}, fmt.Errorf("waffle: direct conversation was withdrawn; owner must re-invite: %w", ErrPermissionDenied)
					}
					return snapshot.Conversation{}, cerr
				}
				var convDays []time.Weekday
				if settings, found, serr := e.readSettingsForMembers(ctx, cred, []string{peerDID, actor.DID}); serr == nil && found {
					convDays = weekdaysFromInts(settings.Days)
				}
				since, _ := time.Parse(time.RFC3339Nano, bm.JoinedAt)
				return snapshot.Conversation{
					ID:         space,
					Kind:       KindDirect,
					Title:      "",
					OwnerDID:   peerDID,
					MemberDIDs: []string{peerDID, actor.DID},
					Days:       convDays,
					Since:      since.UTC(),
				}, nil
			}
		}
	}
	return e.CreateDirectSpace(ctx, actor, peerDID, days)
}

// CreateDirectSpace creates a 1:1 conversation space (empty title), grants
// peerDID read and write access, bookmarks it in the owner's personal space
// with explicit direct kind + peerDid, and cleans up the space on partial failure.
func (e *SyncEngine) CreateDirectSpace(ctx context.Context, owner spaces.Account, peerDID string, days []int) (snapshot.Conversation, error) {
	if err := e.validate(); err != nil {
		return snapshot.Conversation{}, err
	}
	if !IsValidDID(owner.DID) {
		return snapshot.Conversation{}, errors.New("waffle: CreateDirectSpace needs a valid owner DID")
	}
	peerDID = strings.TrimSpace(peerDID)
	if !validMemberDID(peerDID) {
		return snapshot.Conversation{}, fmt.Errorf("waffle: invalid peer DID %q", peerDID)
	}
	if peerDID == owner.DID {
		return snapshot.Conversation{}, errors.New("waffle: cannot start a direct conversation with yourself")
	}
	now := e.now()
	settings := SettingsRecord{
		Type:      CollectionSettings,
		Title:     "",
		Days:      cloneInts(days),
		UpdatedAt: now.Format(time.RFC3339Nano),
	}
	if err := settings.Validate(); err != nil {
		return snapshot.Conversation{}, err
	}
	space, err := e.PDS.CreateSpace(ctx, owner, SpaceType)
	if err != nil {
		return snapshot.Conversation{}, fmt.Errorf("waffle: create direct space: %w", err)
	}
	spaceOwner, spaceKey, ok := parseConversationSpace(space)
	if !ok {
		return snapshot.Conversation{}, fmt.Errorf("waffle: create direct space returned invalid URI %q", space)
	}
	space = canonicalConversationSpace(spaceOwner, spaceKey)
	cleanup := func() {
		_ = e.PDS.DeleteSpace(ctx, owner, space)
	}
	if _, err := e.PDS.PutRecord(ctx, owner, space, CollectionSettings, rkeySelf, settings); err != nil {
		cleanup()
		return snapshot.Conversation{}, fmt.Errorf("waffle: write direct settings: %w", err)
	}
	if err := e.PDS.PutMember(ctx, owner, space, peerDID, true, true); err != nil {
		cleanup()
		return snapshot.Conversation{}, fmt.Errorf("waffle: grant peer access: %w", err)
	}
	personal, _, _, err := e.personalCredential(ctx, owner, true)
	if err != nil {
		cleanup()
		return snapshot.Conversation{}, fmt.Errorf("waffle: ensure personal space: %w", err)
	}
	bookmark := BookmarkRecord{
		Type:     CollectionBookmark,
		Space:    space,
		JoinedAt: now.Format(time.RFC3339Nano),
		Kind:     KindDirect,
		PeerDID:  peerDID,
	}
	if err := bookmark.Validate(); err != nil {
		cleanup()
		return snapshot.Conversation{}, err
	}
	if _, err := e.PDS.PutRecord(ctx, owner, personal, CollectionBookmark, spaceKey, bookmark); err != nil {
		cleanup()
		return snapshot.Conversation{}, fmt.Errorf("waffle: write bookmark: %w", err)
	}
	return snapshot.Conversation{
		ID:         space,
		Kind:       KindDirect,
		Title:      "",
		OwnerDID:   owner.DID,
		MemberDIDs: []string{owner.DID, peerDID},
		Days:       weekdaysFromInts(days),
		Since:      now,
	}, nil
}

// AcceptInvitation verifies that actor actually holds space access, writes or
// unarchives actor's personal-space bookmark (preserving existing preferences
// such as Muted), and returns the conversation.
func (e *SyncEngine) AcceptInvitation(ctx context.Context, actor spaces.Account, space string) (snapshot.Conversation, error) {
	return e.AcceptInvitationWithHints(ctx, actor, space, nil)
}

// AcceptInvitationWithHints behaves like AcceptInvitation and merges optional
// out-of-band member DID hints for non-atgrp group spaces where non-owners
// cannot call simplespace.listMembers.
func (e *SyncEngine) AcceptInvitationWithHints(ctx context.Context, actor spaces.Account, space string, memberHints []string) (snapshot.Conversation, error) {
	if err := e.validate(); err != nil {
		return snapshot.Conversation{}, err
	}
	if !IsValidDID(actor.DID) {
		return snapshot.Conversation{}, errors.New("waffle: AcceptInvitation needs a valid actor DID")
	}
	ownerDID, spaceKey, ok := parseConversationSpace(space)
	if !ok {
		return snapshot.Conversation{}, fmt.Errorf("waffle: invalid conversation space URI %q", space)
	}
	space = canonicalConversationSpace(ownerDID, spaceKey)
	if actor.DID == ownerDID {
		return snapshot.Conversation{}, fmt.Errorf("waffle: owner cannot accept own space: %w", ErrPermissionDenied)
	}
	cleanHints := filterValidDIDs(memberHints)
	auth, err := e.resolveSpaceAuthority(ctx, actor, space, cleanHints, false)
	if err != nil {
		return snapshot.Conversation{}, err
	}
	if auth.role == "" {
		return snapshot.Conversation{}, fmt.Errorf("waffle: not a member of %s: %w", space, ErrPermissionDenied)
	}
	personal, pcred, _, err := e.personalCredential(ctx, actor, true)
	if err != nil {
		return snapshot.Conversation{}, fmt.Errorf("waffle: ensure personal space: %w", err)
	}
	now := e.now()
	rkey := spaceKey
	joinedAt := now
	bookmark := BookmarkRecord{
		Type:     CollectionBookmark,
		Space:    space,
		JoinedAt: joinedAt.Format(time.RFC3339Nano),
		Kind:     auth.kind,
	}
	existing, lerr := e.listAll(ctx, pcred, actor.DID, CollectionBookmark)
	if lerr != nil {
		return snapshot.Conversation{}, fmt.Errorf("waffle: list bookmarks: %w", lerr)
	}
	for _, rec := range existing {
		bm, valid := decodeBookmark(rec.Value)
		if !valid {
			continue
		}
		bmSpace := bm.Space
		if c, ok := CanonicalConversationSpace(bmSpace); ok {
			bmSpace = c
		}
		if bmSpace != space {
			continue
		}
		rkey = rec.RKey
		// Preserve existing preferences (e.g. Muted) and only clear Archived.
		bookmark = bm
		bookmark.Space = space
		bookmark.Archived = false
		if !bm.Archived {
			if parsed, perr := time.Parse(time.RFC3339Nano, bm.JoinedAt); perr == nil {
				joinedAt = parsed.UTC()
			}
		} else {
			bookmark.JoinedAt = joinedAt.Format(time.RFC3339Nano)
		}
		if bookmark.Kind == "" {
			bookmark.Kind = auth.kind
		}
		break
	}
	if bookmark.Kind == KindDirect && bookmark.PeerDID == "" {
		bookmark.PeerDID = ownerDID
	}
	returnedMembers := auth.members
	if bookmark.Kind == KindGroup {
		mergedMembers := filterValidDIDs(append(append([]string(nil), bookmark.MemberDIDs...), auth.members...))
		if len(mergedMembers) > 0 {
			bookmark.MemberDIDs = mergedMembers
			returnedMembers = mergedMembers
		}
	}
	if err := bookmark.Validate(); err != nil {
		return snapshot.Conversation{}, err
	}
	if _, err := e.PDS.PutRecord(ctx, actor, personal, CollectionBookmark, rkey, bookmark); err != nil {
		return snapshot.Conversation{}, fmt.Errorf("waffle: write bookmark: %w", err)
	}
	title := auth.settings.Title
	if bookmark.Kind == KindDirect {
		title = ""
	}
	return snapshot.Conversation{
		ID:         space,
		Kind:       bookmark.Kind,
		Title:      title,
		OwnerDID:   ownerDID,
		MemberDIDs: returnedMembers,
		Days:       weekdaysFromInts(auth.settings.Days),
		Since:      joinedAt,
	}, nil
}

// RenameConversation enforces CanRename(kind, role), validates the new title,
// preserves the resolved schedule, and writes actor's shared settings record.
func (e *SyncEngine) RenameConversation(ctx context.Context, actor spaces.Account, space, title string, memberHints []string) (SettingsRecord, error) {
	if err := e.validate(); err != nil {
		return SettingsRecord{}, err
	}
	newTitle, ok := RenameTitle(title)
	if !ok {
		return SettingsRecord{}, errors.New("waffle: RenameConversation needs a non-blank title of at most 100 characters")
	}
	canonical, ok := CanonicalConversationSpace(space)
	if !ok {
		return SettingsRecord{}, fmt.Errorf("waffle: invalid conversation space URI %q", space)
	}
	space = canonical
	auth, err := e.resolveSpaceAuthority(ctx, actor, space, memberHints, true)
	if err != nil {
		return SettingsRecord{}, err
	}
	if !CanRename(auth.kind, auth.role) {
		return SettingsRecord{}, fmt.Errorf("waffle: rename conversation: %w", ErrPermissionDenied)
	}
	rec := SettingsRecord{
		Type:      CollectionSettings,
		Title:     newTitle,
		Days:      cloneInts(auth.settings.Days),
		UpdatedAt: e.now().Format(time.RFC3339Nano),
	}
	if err := rec.Validate(); err != nil {
		return SettingsRecord{}, err
	}
	if _, err := e.PDS.PutRecord(ctx, actor, space, CollectionSettings, rkeySelf, rec); err != nil {
		return SettingsRecord{}, fmt.Errorf("waffle: write settings: %w", err)
	}
	return rec, nil
}

// CreateConversationSpace creates one app.sippy.temp.conversation group space
// (on the configured atgrp group host when Groups is set, otherwise on the
// owner's PDS), writes its initial shared settings, bookmarks it with explicit
// KindGroup in the owner's personal space, and cleans up on partial failure.
func (e *SyncEngine) CreateConversationSpace(ctx context.Context, owner spaces.Account, title string, days []int) (string, error) {
	if err := e.validate(); err != nil {
		return "", err
	}
	if !IsValidDID(owner.DID) {
		return "", errors.New("waffle: CreateConversationSpace needs a valid owner DID")
	}
	now := e.now()
	cleanTitle := CreateTitle(title)
	settings := SettingsRecord{
		Type:      CollectionSettings,
		Title:     cleanTitle,
		Days:      cloneInts(days),
		UpdatedAt: now.Format(time.RFC3339Nano),
	}
	if err := settings.Validate(); err != nil {
		return "", err
	}

	var (
		space   string
		cleanup func()
	)
	if e.Groups != nil {
		desc, err := e.Groups.DescribeHost(ctx)
		if err != nil {
			return "", fmt.Errorf("waffle: describe group host: %w", err)
		}
		handle, err := RandomGroupHandle(desc.Domains[0])
		if err != nil {
			return "", fmt.Errorf("waffle: generate group handle: %w", err)
		}
		grp, err := e.Groups.CreateGroup(ctx, owner, handle, cleanTitle)
		if err != nil {
			return "", fmt.Errorf("waffle: create atgrp group: %w", err)
		}
		space, err = e.Groups.CreateSpace(ctx, owner, grp.DID, SpaceType)
		if err != nil {
			return "", fmt.Errorf("waffle: create group conversation space: %w", err)
		}
		cleanup = func() { _ = e.Groups.DeleteSpace(ctx, owner, grp.DID, space) }
	} else {
		var err error
		space, err = e.PDS.CreateSpace(ctx, owner, SpaceType)
		if err != nil {
			return "", fmt.Errorf("waffle: create conversation space: %w", err)
		}
		cleanup = func() { _ = e.PDS.DeleteSpace(ctx, owner, space) }
	}

	spaceOwner, spaceKey, ok := parseConversationSpace(space)
	if !ok {
		cleanup()
		return "", fmt.Errorf("waffle: create conversation space returned invalid URI %q", space)
	}
	space = canonicalConversationSpace(spaceOwner, spaceKey)
	if _, err := e.PDS.PutRecord(ctx, owner, space, CollectionSettings, rkeySelf, settings); err != nil {
		cleanup()
		return "", fmt.Errorf("waffle: write initial settings: %w", err)
	}
	personal, _, _, err := e.personalCredential(ctx, owner, true)
	if err != nil {
		cleanup()
		return "", fmt.Errorf("waffle: ensure personal space: %w", err)
	}
	bookmark := BookmarkRecord{
		Type:     CollectionBookmark,
		Space:    space,
		JoinedAt: now.Format(time.RFC3339Nano),
		Kind:     KindGroup,
	}
	if err := bookmark.Validate(); err != nil {
		cleanup()
		return "", err
	}
	if _, err := e.PDS.PutRecord(ctx, owner, personal, CollectionBookmark, spaceKey, bookmark); err != nil {
		cleanup()
		return "", fmt.Errorf("waffle: write bookmark: %w", err)
	}
	return space, nil
}

// FindCreatedGroup reconciles a retry of CreateGroup against the actor's
// durable personal-space bookmarks: it returns the newest unarchived group the
// actor owns, whose space is not in excludeIDs and whose resolved settings
// match the requested title and weekday set. This makes CreateGroup retryable
// after a local cache write failure without creating a duplicate remote group.
func (e *SyncEngine) FindCreatedGroup(ctx context.Context, actor spaces.Account, title string, days []int, excludeIDs map[string]bool) (snapshot.Conversation, bool, error) {
	if err := e.validate(); err != nil {
		return snapshot.Conversation{}, false, err
	}
	if !IsValidDID(actor.DID) {
		return snapshot.Conversation{}, false, errors.New("waffle: FindCreatedGroup needs a valid actor DID")
	}
	desiredTitle := CreateTitle(title)
	_, pcred, hasPersonal, err := e.personalCredential(ctx, actor, false)
	if err != nil {
		return snapshot.Conversation{}, false, err
	}
	if !hasPersonal {
		return snapshot.Conversation{}, false, nil
	}
	records, err := e.listAll(ctx, pcred, actor.DID, CollectionBookmark)
	if err != nil {
		if ignorableSpaceError(err) {
			return snapshot.Conversation{}, false, nil
		}
		return snapshot.Conversation{}, false, fmt.Errorf("waffle: list bookmarks: %w", err)
	}
	var (
		best      snapshot.Conversation
		bestSince time.Time
		found     bool
	)
	for _, record := range records {
		bm, valid := decodeBookmark(record.Value)
		if !valid || bm.Archived {
			continue
		}
		if bm.Kind != "" && bm.Kind != KindGroup {
			continue
		}
		space, ok := CanonicalConversationSpace(bm.Space)
		if !ok || excludeIDs[space] {
			continue
		}
		ownerDID, _, _ := parseConversationSpace(space)
		cred, cerr := e.PDS.GetSpaceCredential(ctx, actor, space, e.Signer)
		if cerr != nil {
			if ignorableSpaceError(cerr) {
				continue
			}
			return snapshot.Conversation{}, false, fmt.Errorf("waffle: recovery credential %s: %w", space, cerr)
		}
		settings, settingsFound, lerr := e.readSettingsForMembers(ctx, cred, []string{actor.DID})
		if lerr != nil {
			if ignorableSpaceError(lerr) {
				continue
			}
			return snapshot.Conversation{}, false, lerr
		}
		if !settingsFound || settings.Type != CollectionSettings || settings.Title != desiredTitle || !sameWeekdaySet(settings.Days, days) {
			continue
		}
		auth, aerr := e.resolveSpaceAuthority(ctx, actor, space, nil, true)
		if aerr != nil {
			return snapshot.Conversation{}, false, aerr
		}
		if auth.role != RoleOwner || auth.kind != KindGroup || !auth.hasSettings {
			continue
		}
		if !sameWeekdaySet(auth.settings.Days, days) || auth.settings.Title != desiredTitle {
			continue
		}
		since, _ := time.Parse(time.RFC3339Nano, bm.JoinedAt)
		conv := snapshot.Conversation{
			ID:         space,
			Kind:       KindGroup,
			Title:      auth.settings.Title,
			OwnerDID:   ownerDID,
			MemberDIDs: auth.members,
			Days:       weekdaysFromInts(auth.settings.Days),
			Since:      since.UTC(),
		}
		if !found || since.After(bestSince) {
			best = conv
			bestSince = since
			found = true
		}
	}
	if !found {
		return snapshot.Conversation{}, false, nil
	}
	return best, true, nil
}

func sameWeekdaySet(a, b []int) bool {
	set := func(days []int) [7]bool {
		var out [7]bool
		for _, d := range days {
			if d >= 0 && d <= 6 {
				out[d] = true
			}
		}
		return out
	}
	return set(a) == set(b)
}

// UpdateConversationSettings writes actor's shared settings record into the
// conversation space (latest-wins resolution happens on read).
func (e *SyncEngine) UpdateConversationSettings(ctx context.Context, actor spaces.Account, space, title string, days []int) error {
	if err := e.validate(); err != nil {
		return err
	}
	canonical, ok := CanonicalConversationSpace(space)
	if !ok {
		return fmt.Errorf("waffle: invalid conversation space URI %q", space)
	}
	space = canonical
	rec := SettingsRecord{
		Type:      CollectionSettings,
		Title:     strings.TrimSpace(title),
		Days:      cloneInts(days),
		UpdatedAt: e.now().Format(time.RFC3339Nano),
	}
	if err := rec.Validate(); err != nil {
		return err
	}
	if _, err := e.PDS.PutRecord(ctx, actor, space, CollectionSettings, rkeySelf, rec); err != nil {
		return fmt.Errorf("waffle: write settings: %w", err)
	}
	return nil
}

// InviteMember enforces CanInvite(kind, role) and grants memberDID read and
// write access to a group conversation space (via atgrp AdmitMember or
// simplespace PutMember).
func (e *SyncEngine) InviteMember(ctx context.Context, owner spaces.Account, space, memberDID string) error {
	if err := e.validate(); err != nil {
		return err
	}
	canonical, ok := CanonicalConversationSpace(space)
	if !ok {
		return fmt.Errorf("waffle: invalid conversation space URI %q", space)
	}
	space = canonical
	memberDID = strings.TrimSpace(memberDID)
	if !validMemberDID(memberDID) {
		return fmt.Errorf("waffle: invalid member DID %q", memberDID)
	}
	if memberDID == owner.DID {
		return errors.New("waffle: cannot invite yourself")
	}
	auth, err := e.resolveSpaceAuthority(ctx, owner, space, nil, true)
	if err != nil {
		return err
	}
	if !CanInvite(auth.kind, auth.role) {
		return fmt.Errorf("waffle: invite member: %w", ErrPermissionDenied)
	}
	if auth.isAtgrp {
		if err := auth.groupClient.AdmitMember(ctx, owner, auth.groupDID, memberDID); err != nil {
			return fmt.Errorf("waffle: admit group member: %w", err)
		}
		return nil
	}
	if err := e.PDS.PutMember(ctx, owner, space, memberDID, true, true); err != nil {
		return fmt.Errorf("waffle: invite member: %w", err)
	}
	return nil
}

// RemoveMember enforces CanRemoveOthers(kind, role), verifies memberDID is a
// current member, and revokes their access to a group conversation space.
func (e *SyncEngine) RemoveMember(ctx context.Context, owner spaces.Account, space, memberDID string) error {
	if err := e.validate(); err != nil {
		return err
	}
	canonical, ok := CanonicalConversationSpace(space)
	if !ok {
		return fmt.Errorf("waffle: invalid conversation space URI %q", space)
	}
	space = canonical
	memberDID = strings.TrimSpace(memberDID)
	if !validMemberDID(memberDID) {
		return fmt.Errorf("waffle: invalid member DID %q", memberDID)
	}
	if memberDID == owner.DID {
		return fmt.Errorf("waffle: remove member: %w", ErrPermissionDenied)
	}
	auth, err := e.resolveSpaceAuthority(ctx, owner, space, nil, true)
	if err != nil {
		return err
	}
	if !CanRemoveOthers(auth.kind, auth.role) {
		return fmt.Errorf("waffle: remove member: %w", ErrPermissionDenied)
	}
	if !containsDID(auth.members, memberDID) {
		return fmt.Errorf("waffle: %s is not a member of %s: %w", memberDID, space, spaces.ErrNotFound)
	}
	if auth.isAtgrp {
		if err := auth.groupClient.EjectMember(ctx, owner, auth.groupDID, memberDID); err != nil {
			return fmt.Errorf("waffle: eject group member: %w", err)
		}
		return nil
	}
	if err := e.PDS.RemoveMember(ctx, owner, space, memberDID); err != nil {
		return fmt.Errorf("waffle: remove member: %w", err)
	}
	return nil
}

// WithdrawInvitation enforces CanWithdrawInvite(role), verifies inviteeDID is
// currently granted access, and revokes their space access on either a group
// or a 1:1 conversation owned by owner.
func (e *SyncEngine) WithdrawInvitation(ctx context.Context, owner spaces.Account, space, inviteeDID string) error {
	if err := e.validate(); err != nil {
		return err
	}
	canonical, ok := CanonicalConversationSpace(space)
	if !ok {
		return fmt.Errorf("waffle: invalid conversation space URI %q", space)
	}
	space = canonical
	inviteeDID = strings.TrimSpace(inviteeDID)
	if !validMemberDID(inviteeDID) {
		return fmt.Errorf("waffle: invalid invitee DID %q", inviteeDID)
	}
	if inviteeDID == owner.DID {
		return fmt.Errorf("waffle: withdraw invitation: %w", ErrPermissionDenied)
	}
	auth, err := e.resolveSpaceAuthority(ctx, owner, space, nil, true)
	if err != nil {
		return err
	}
	if !CanWithdrawInvite(auth.role) {
		return fmt.Errorf("waffle: withdraw invitation: %w", ErrPermissionDenied)
	}
	if !containsDID(auth.members, inviteeDID) {
		return fmt.Errorf("waffle: %s is not a member or invitee of %s: %w", inviteeDID, space, spaces.ErrNotFound)
	}
	if auth.isAtgrp {
		if err := auth.groupClient.EjectMember(ctx, owner, auth.groupDID, inviteeDID); err != nil {
			return fmt.Errorf("waffle: eject group invitee: %w", err)
		}
		return nil
	}
	if err := e.PDS.RemoveMember(ctx, owner, space, inviteeDID); err != nil {
		return fmt.Errorf("waffle: withdraw invitation: %w", err)
	}
	return nil
}

func (e *SyncEngine) findBookmarkRKey(ctx context.Context, actor spaces.Account, space string) (string, string, error) {
	personal, rkey, _, found, err := e.findPersonalBookmark(ctx, actor, space)
	if err != nil {
		return "", "", err
	}
	if !found {
		return "", "", fmt.Errorf("waffle: no bookmark for %s", space)
	}
	return personal, rkey, nil
}

// LeaveConversation enforces CanLeave(role), leaves an atgrp group when
// applicable, and idempotently removes readState FIRST then bookmark SECOND
// so retrying after any partial failure leaves no orphaned readState. A peer
// leaving a 1:1 archives the bookmark as a durable non-visible tombstone so
// the pair's single-conversation identity survives until the owner re-invites.
func (e *SyncEngine) LeaveConversation(ctx context.Context, actor spaces.Account, space, bookmarkRKey string) error {
	if err := e.validate(); err != nil {
		return err
	}
	ownerDID, spaceKey, ok := parseConversationSpace(space)
	if !ok {
		return fmt.Errorf("waffle: invalid conversation space URI %q", space)
	}
	space = canonicalConversationSpace(ownerDID, spaceKey)
	if !IsValidDID(actor.DID) {
		return errors.New("waffle: LeaveConversation needs a valid actor DID")
	}
	if ownerDID != actor.DID && e.Groups != nil && strings.TrimSpace(e.Groups.Host) != "" && e.PDS.Resolve == nil {
		return fmt.Errorf("%w: cannot resolve group host for %s", ErrGroupHostRequired, ownerDID)
	}
	_ = bookmarkRKey // The bookmark key is looked up by space; caller-supplied keys are never trusted.

	personal, bmRKey, bm, foundBM, err := e.findPersonalBookmark(ctx, actor, space)
	if err != nil {
		return err
	}

	isAtgrp := false
	if ownerDID != actor.DID && !(foundBM && bm.Kind == KindDirect) {
		groupClient, info, isGroup, gerr := e.lookupAtgrp(ctx, actor, ownerDID)
		if gerr != nil {
			return gerr
		}
		if isGroup {
			isAtgrp = true
			role := atgrpRoleFromViewerRoles(info.ViewerRoles)
			switch {
			case role == RoleOwner:
				return fmt.Errorf("waffle: leave group: %w", ErrPermissionDenied)
			case role == RoleMember:
				if lerr := groupClient.LeaveGroup(ctx, actor, ownerDID); lerr != nil && !errors.Is(lerr, spaces.ErrNotFound) {
					if errors.Is(lerr, spaces.ErrForbidden) {
						return fmt.Errorf("waffle: leave group: %w (%w)", ErrPermissionDenied, lerr)
					}
					return fmt.Errorf("waffle: leave group: %w", lerr)
				}
			case foundBM:
				// Retry after LeaveGroup already succeeded on a previous attempt:
				// proceed to clean up remaining personal readState/bookmark.
			default:
				return fmt.Errorf("waffle: leave group: %w", ErrPermissionDenied)
			}
		}
	}

	if !isAtgrp {
		if actor.DID == ownerDID {
			return fmt.Errorf("waffle: owner cannot leave conversation: %w", ErrPermissionDenied)
		}
	}

	// Reject non-members who have neither a bookmark nor valid space access.
	if !isAtgrp && !foundBM {
		if _, cerr := e.PDS.GetSpaceCredential(ctx, actor, space, e.Signer); cerr != nil {
			if errors.Is(cerr, spaces.ErrForbidden) || errors.Is(cerr, spaces.ErrNotFound) {
				return fmt.Errorf("waffle: not a member of %s: %w (%w)", space, ErrPermissionDenied, cerr)
			}
			return cerr
		}
	}

	if personal == "" || !foundBM {
		return nil
	}

	isPeerDirect := !isAtgrp && ownerDID != actor.DID &&
		(bm.Kind == KindDirect || (bm.Kind == "" && bm.PeerDID == ownerDID))
	if isPeerDirect {
		// Delete readState first so a failure leaves the tombstone discoverable
		// on retry, then archive the bookmark instead of deleting the durable
		// 1:1 identity.
		if err := e.PDS.DeleteRecord(ctx, actor, personal, CollectionReadState, bmRKey); err != nil && !errors.Is(err, spaces.ErrNotFound) {
			return fmt.Errorf("waffle: delete readState: %w", err)
		}
		updated := bm
		updated.Space = space
		updated.Archived = true
		updated.Kind = KindDirect
		if updated.PeerDID == "" {
			updated.PeerDID = ownerDID
		}
		if err := updated.Validate(); err != nil {
			return err
		}
		if _, err := e.PDS.PutRecord(ctx, actor, personal, CollectionBookmark, bmRKey, updated); err != nil {
			return fmt.Errorf("waffle: archive bookmark: %w", err)
		}
		return nil
	}

	// Delete readState BEFORE bookmark so a partial failure on readState leaves
	// the bookmark discoverable on retry and never strands an orphaned readState.
	if err := e.PDS.DeleteRecord(ctx, actor, personal, CollectionReadState, bmRKey); err != nil && !errors.Is(err, spaces.ErrNotFound) {
		return fmt.Errorf("waffle: delete readState: %w", err)
	}
	if err := e.PDS.DeleteRecord(ctx, actor, personal, CollectionBookmark, bmRKey); err != nil && !errors.Is(err, spaces.ErrNotFound) {
		return fmt.Errorf("waffle: delete bookmark: %w", err)
	}
	return nil
}

// PushReadState writes the viewer's lastSeenAt cursor for a bookmarked
// conversation into their personal space, never regressing an existing newer
// remote lastSeenAt cursor.
func (e *SyncEngine) PushReadState(ctx context.Context, actor spaces.Account, space, readStateRKey string, lastSeenAt time.Time) error {
	if err := e.validate(); err != nil {
		return err
	}
	if canonical, ok := CanonicalConversationSpace(space); ok {
		space = canonical
	}
	var (
		personal string
		pcred    spaces.Credential
	)
	if strings.TrimSpace(readStateRKey) == "" {
		var err error
		personal, readStateRKey, err = e.findBookmarkRKey(ctx, actor, space)
		if err != nil {
			return err
		}
		_, pcred, _, err = e.personalCredential(ctx, actor, false)
		if err != nil {
			return err
		}
	} else {
		var ok bool
		var err error
		personal, pcred, ok, err = e.personalCredential(ctx, actor, true)
		if err != nil {
			return err
		}
		if !ok {
			return errors.New("waffle: personal space unavailable")
		}
	}
	// Serialize the read-modify-write within this process so concurrent
	// pushes cannot both read the old cursor and let an older timestamp win.
	lockKey := actor.DID + "\x00" + personal + "\x00" + readStateRKey
	lockAny, _ := readStateLocks.LoadOrStore(lockKey, &sync.Mutex{})
	unlock := lockAny.(*sync.Mutex)
	unlock.Lock()
	defer unlock.Unlock()

	// Preserve monotonicity across restarts and cache evictions: fail closed
	// on transient read errors and malformed existing records; only proceed on
	// ErrNotFound or a strictly newer timestamp.
	var existing ReadStateRecord
	if _, gerr := e.PDS.GetRecord(ctx, pcred, actor.DID, CollectionReadState, readStateRKey, &existing); gerr == nil {
		if verr := existing.Validate(); verr != nil {
			return fmt.Errorf("waffle: existing readState is invalid: %w", verr)
		}
		remoteAt, perr := time.Parse(time.RFC3339Nano, existing.LastSeenAt)
		if perr != nil {
			return fmt.Errorf("waffle: existing readState has invalid lastSeenAt: %w", perr)
		}
		if !lastSeenAt.UTC().After(remoteAt.UTC()) {
			return nil
		}
	} else if !errors.Is(gerr, spaces.ErrNotFound) {
		return fmt.Errorf("waffle: read existing readState: %w", gerr)
	}
	rec := ReadStateRecord{
		Type:       CollectionReadState,
		LastSeenAt: lastSeenAt.UTC().Format(time.RFC3339Nano),
	}
	if err := rec.Validate(); err != nil {
		return err
	}
	if _, err := e.PDS.PutRecord(ctx, actor, personal, CollectionReadState, readStateRKey, rec); err != nil {
		return fmt.Errorf("waffle: write readState: %w", err)
	}
	return nil
}

// ConversationSettings reads all members' settings records for space and
// resolves the effective one with ResolveSettings.
func (e *SyncEngine) ConversationSettings(ctx context.Context, viewer spaces.Account, space string, memberHints []string) (SettingsRecord, bool, error) {
	if err := e.validate(); err != nil {
		return SettingsRecord{}, false, err
	}
	owner, spaceKey, ok := parseConversationSpace(space)
	if !ok {
		return SettingsRecord{}, false, fmt.Errorf("waffle: invalid conversation space URI %q", space)
	}
	space = canonicalConversationSpace(owner, spaceKey)
	cred, err := e.PDS.GetSpaceCredential(ctx, viewer, space, e.Signer)
	if err != nil {
		return SettingsRecord{}, false, fmt.Errorf("waffle: conversation credential: %w", permissionDeniedWrap(err))
	}
	members := e.discoverMembers(ctx, viewer, space, owner, cred, memberHints)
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

// ActiveMemberKeys reads each member's in-space memberKey record first,
// falling back to their public app.sippy.temp.declaration record when absent
// (spec/group-keys.md §2), and returns the newest active supported public key
// per member for wrapping a video CEK.
func (e *SyncEngine) ActiveMemberKeys(ctx context.Context, viewer spaces.Account, space string, memberHints []string) ([]groupkeys.Recipient, error) {
	if err := e.validate(); err != nil {
		return nil, err
	}
	owner, spaceKey, ok := parseConversationSpace(space)
	if !ok {
		return nil, fmt.Errorf("waffle: invalid conversation space URI %q", space)
	}
	space = canonicalConversationSpace(owner, spaceKey)
	if owner != viewer.DID && e.Groups != nil && strings.TrimSpace(e.Groups.Host) != "" && e.PDS.Resolve == nil {
		return nil, fmt.Errorf("%w: cannot resolve group host for %s", ErrGroupHostRequired, owner)
	}
	_, _, bookmark, hasBookmark, berr := e.findPersonalBookmark(ctx, viewer, space)
	if berr != nil {
		return nil, berr
	}
	var members []string
	resolvedAtgrp := false
	if owner != viewer.DID && !(hasBookmark && bookmark.Kind == KindDirect) {
		_, _, isGroup, gerr := e.lookupAtgrp(ctx, viewer, owner)
		if gerr != nil {
			return nil, gerr
		}
		if isGroup {
			gm, merr := e.listAtgrpMembersStrict(ctx, viewer, owner)
			if merr != nil {
				if errors.Is(merr, spaces.ErrForbidden) {
					return nil, fmt.Errorf("%w: %w", ErrPermissionDenied, merr)
				}
				return nil, merr
			}
			members = gm
			resolvedAtgrp = true
		}
	}
	if !resolvedAtgrp {
		if viewer.DID == owner {
			listed, lerr := e.listAllMembersStrict(ctx, viewer, space)
			if lerr != nil {
				return nil, lerr
			}
			raw := make([]string, 0, len(listed)+1)
			raw = append(raw, owner)
			for _, m := range listed {
				raw = append(raw, m.DID)
			}
			members = filterValidDIDs(raw)
		} else {
			mergedHints := append([]string(nil), memberHints...)
			if hasBookmark {
				mergedHints = append(mergedHints, bookmark.MemberDIDs...)
			}
			members = e.discoverMembers(ctx, viewer, space, owner, spaces.Credential{}, mergedHints)
		}
	}
	cred, err := e.PDS.GetSpaceCredential(ctx, viewer, space, e.Signer)
	if err != nil {
		return nil, fmt.Errorf("waffle: conversation credential: %w", permissionDeniedWrap(err))
	}
	recipients := make([]groupkeys.Recipient, 0, len(members))
	for _, member := range members {
		records, err := e.listAll(ctx, cred, member, CollectionMemberKey)
		if err != nil {
			if !ignorableSpaceError(err) {
				return nil, err
			}
			records = nil
		}
		var best PublicKeyEntry
		var bestTime time.Time
		found := false
		hasValidMemberKey := false
		for _, record := range records {
			memberKey, valid := decodeMemberKey(record.Value)
			if !valid {
				continue
			}
			hasValidMemberKey = true
			entry, ok := SelectActiveKey(&memberKey, nil)
			if !ok {
				continue
			}
			createdAt, err := time.Parse(time.RFC3339Nano, entry.CreatedAt)
			if err != nil {
				continue
			}
			if !found || createdAt.After(bestTime) || (createdAt.Equal(bestTime) && entry.KeyID > best.KeyID) {
				best = entry
				bestTime = createdAt
				found = true
			}
		}
		if !found && !hasValidMemberKey {
			// Fallback to public app.sippy.temp.declaration only when no valid
			// in-space memberKey override exists (spec/group-keys.md §2).
			// Propagate fetch/validation failures: only an explicit missing record
			// or a valid record with no usable key may omit a member.
			var decl DeclarationRecord
			if _, derr := e.PDS.GetPublicRecord(ctx, member, CollectionDeclaration, rkeySelf, &decl); derr != nil {
				if !errors.Is(derr, spaces.ErrNotFound) {
					return nil, fmt.Errorf("waffle: member declaration %s: %w", member, derr)
				}
			} else if verr := decl.Validate(); verr != nil {
				return nil, fmt.Errorf("waffle: member declaration %s: %w", member, verr)
			} else if entry, ok := SelectActiveKey(nil, &decl); ok {
				best = entry
				found = true
			}
		}
		if found {
			recipients = append(recipients, groupkeys.Recipient{
				DID:       member,
				KeyID:     best.KeyID,
				Algorithm: best.Algorithm,
				PublicKey: append([]byte(nil), best.PublicKey...),
			})
		}
	}
	return recipients, nil
}

// PublishDeclaration validates and writes actor's public app.sippy.temp.declaration
// record (rkey: self) to their public repository.
func (e *SyncEngine) PublishDeclaration(ctx context.Context, actor spaces.Account, rec DeclarationRecord) error {
	if err := e.validate(); err != nil {
		return err
	}
	if !IsValidDID(actor.DID) {
		return errors.New("waffle: PublishDeclaration needs a valid actor DID")
	}
	if err := rec.Validate(); err != nil {
		return err
	}
	if _, err := e.PDS.PutPublicRecord(ctx, actor, CollectionDeclaration, rkeySelf, rec); err != nil {
		return fmt.Errorf("waffle: publish declaration: %w", err)
	}
	return nil
}

// PublishMemberKey validates and writes actor's in-space app.sippy.temp.memberKey
// record (rkey: self) inside conversation space.
func (e *SyncEngine) PublishMemberKey(ctx context.Context, actor spaces.Account, space string, rec MemberKeyRecord) error {
	if err := e.validate(); err != nil {
		return err
	}
	if !IsValidDID(actor.DID) {
		return errors.New("waffle: PublishMemberKey needs a valid actor DID")
	}
	canonical, ok := CanonicalConversationSpace(space)
	if !ok {
		return fmt.Errorf("waffle: invalid conversation space URI %q", space)
	}
	space = canonical
	if err := rec.Validate(); err != nil {
		return err
	}
	if _, err := e.PDS.PutRecord(ctx, actor, space, CollectionMemberKey, rkeySelf, rec); err != nil {
		return fmt.Errorf("waffle: publish memberKey: %w", err)
	}
	return nil
}

// PutKeyBackup validates and writes actor's encrypted app.sippy.temp.keyBackup
// record (rkey: self) into their personal space (creating it if needed).
func (e *SyncEngine) PutKeyBackup(ctx context.Context, actor spaces.Account, rec KeyBackupRecord) error {
	if err := e.validate(); err != nil {
		return err
	}
	if !IsValidDID(actor.DID) {
		return errors.New("waffle: PutKeyBackup needs a valid actor DID")
	}
	if err := rec.Validate(); err != nil {
		return err
	}
	personal, _, _, err := e.personalCredential(ctx, actor, true)
	if err != nil {
		return fmt.Errorf("waffle: ensure personal space: %w", err)
	}
	if _, err := e.PDS.PutRecord(ctx, actor, personal, CollectionKeyBackup, rkeySelf, rec); err != nil {
		return fmt.Errorf("waffle: put keyBackup: %w", err)
	}
	return nil
}

// GetKeyBackup reads and validates actor's encrypted app.sippy.temp.keyBackup
// record from their personal space.
func (e *SyncEngine) GetKeyBackup(ctx context.Context, actor spaces.Account) (KeyBackupRecord, error) {
	if err := e.validate(); err != nil {
		return KeyBackupRecord{}, err
	}
	if !IsValidDID(actor.DID) {
		return KeyBackupRecord{}, errors.New("waffle: GetKeyBackup needs a valid actor DID")
	}
	_, pcred, ok, err := e.personalCredential(ctx, actor, false)
	if err != nil {
		return KeyBackupRecord{}, fmt.Errorf("waffle: personal space credential: %w", err)
	}
	if !ok {
		return KeyBackupRecord{}, fmt.Errorf("waffle: keyBackup: %w", spaces.ErrNotFound)
	}
	var rec KeyBackupRecord
	if _, err := e.PDS.GetRecord(ctx, pcred, actor.DID, CollectionKeyBackup, rkeySelf, &rec); err != nil {
		return KeyBackupRecord{}, fmt.Errorf("waffle: get keyBackup: %w", err)
	}
	if err := rec.Validate(); err != nil {
		return KeyBackupRecord{}, err
	}
	return rec, nil
}

func newTID(at time.Time) (string, error) {
	tidMu.Lock()
	defer tidMu.Unlock()
	if !tidClockSet {
		var buf [2]byte
		if _, err := rand.Read(buf[:]); err != nil {
			return "", fmt.Errorf("waffle: generate TID clock id: %w", err)
		}
		tidClockID = binary.BigEndian.Uint16(buf[:]) & 0x3ff
		tidClockSet = true
	}
	us := at.UnixMicro()
	if us <= tidLastUs {
		us = tidLastUs + 1
	}
	tidLastUs = us
	val := (uint64(us) << 10) | uint64(tidClockID)
	val &^= 1 << 63
	var out [tidLength]byte
	for i := tidLength - 1; i >= 0; i-- {
		out[i] = tidAlphabet[val&0x1f]
		val >>= 5
	}
	return string(out[:]), nil
}

// SealAndPublishVideo seals an encrypted video, optionally seals private
// metadata, wraps the CEK for recipientKeys into a PQ envelope, uploads every
// blob with verified receipts, and creates the video record.
func (e *SyncEngine) SealAndPublishVideo(ctx context.Context, actor spaces.Account, space string, initData []byte, segments [][]byte, durationsMs []int64, aspectW, aspectH int64, meta *media.Metadata, recipientKeys []groupkeys.Recipient) (rkey string, record VideoRecord, cek []byte, err error) {
	if err := e.validate(); err != nil {
		return "", VideoRecord{}, nil, err
	}
	canonical, ok := CanonicalConversationSpace(space)
	if !ok {
		return "", VideoRecord{}, nil, fmt.Errorf("waffle: invalid conversation space URI %q", space)
	}
	space = canonical
	if len(segments) != len(durationsMs) {
		return "", VideoRecord{}, nil, errors.New("waffle: segment count does not match durations")
	}
	sealer, err := NewSealer(durationsMs)
	if err != nil {
		return "", VideoRecord{}, nil, err
	}
	sealedInit, err := sealer.Add(-1, initData)
	if err != nil {
		return "", VideoRecord{}, nil, err
	}
	sealedSegments := make([][]byte, len(segments))
	for i := range segments {
		sealed, err := sealer.Add(i, segments[i])
		if err != nil {
			return "", VideoRecord{}, nil, err
		}
		sealedSegments[i] = sealed
	}
	var sealedMeta []byte
	if meta != nil {
		sealedMeta, err = sealer.AddMetadata(*meta)
		if err != nil {
			return "", VideoRecord{}, nil, err
		}
	}
	rec, cek, err := sealer.Finish()
	if err != nil {
		return "", VideoRecord{}, nil, err
	}
	if w, h := CleanAspect(aspectW, aspectH); w > 0 && h > 0 {
		rec.AspectRatio = &AspectRatio{Width: w, Height: h}
	}
	rkey, err = newTID(e.now())
	if err != nil {
		return "", VideoRecord{}, nil, err
	}
	var envelope []byte
	if len(recipientKeys) > 0 {
		envelope, err = groupkeys.WrapCEK(groupkeys.WrapContext{
			SpaceURI:  space,
			AuthorDID: actor.DID,
			RKey:      rkey,
		}, cek, recipientKeys)
		if err != nil {
			return "", VideoRecord{}, nil, err
		}
		if err := rec.AttachKeyEnvelope(groupkeys.SchemeHybridMlKem768X25519V1, envelope); err != nil {
			return "", VideoRecord{}, nil, err
		}
	}
	if err := rec.Validate(); err != nil {
		return "", VideoRecord{}, nil, err
	}
	upload := func(ref spaces.BlobRef, data []byte) error {
		if err := VerifyBlob(ref, data); err != nil {
			return err
		}
		got, err := e.PDS.UploadBlob(ctx, actor, ref.MimeType, bytes.NewReader(data), ref.Size)
		if err != nil {
			return err
		}
		if got != ref {
			return errors.New("waffle: PDS returned a different blob receipt")
		}
		return nil
	}
	if err := upload(rec.Media.Init, sealedInit); err != nil {
		return "", VideoRecord{}, nil, fmt.Errorf("waffle: upload init: %w", err)
	}
	for i, segment := range rec.Media.Segments {
		if err := upload(segment.Blob, sealedSegments[i]); err != nil {
			return "", VideoRecord{}, nil, fmt.Errorf("waffle: upload segment %d: %w", i, err)
		}
	}
	if rec.Media.Metadata != nil {
		if err := upload(*rec.Media.Metadata, sealedMeta); err != nil {
			return "", VideoRecord{}, nil, fmt.Errorf("waffle: upload metadata: %w", err)
		}
	}
	if rec.Media.Key != nil {
		if err := upload(rec.Media.Key.Envelope, envelope); err != nil {
			return "", VideoRecord{}, nil, fmt.Errorf("waffle: upload key envelope: %w", err)
		}
	}
	if _, err := e.PDS.CreateRecord(ctx, actor, space, CollectionVideo, rkey, rec); err != nil {
		return "", VideoRecord{}, nil, fmt.Errorf("waffle: create video record: %w", err)
	}
	return rkey, rec, cek, nil
}

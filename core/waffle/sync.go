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
)

var (
	tidMu       sync.Mutex
	tidClockSet bool
	tidClockID  uint16
	tidLastUs   int64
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

func personalSpaceURI(did string) string {
	return "at:space/" + did + "/" + SpaceTypePersonal + "/" + rkeySelf
}

// parseConversationSpace extracts the owner DID and space key from either
// at:space/<owner>/<type>/<key> or at://<owner>/space/<type>/<key>.
func parseConversationSpace(uri string) (owner, key string, ok bool) {
	if strings.HasPrefix(uri, "at:space/") {
		parts := strings.Split(strings.TrimPrefix(uri, "at:space/"), "/")
		if len(parts) == 3 && strings.HasPrefix(parts[0], "did:") && parts[1] == SpaceType && parts[2] != "" {
			return parts[0], parts[2], true
		}
		return "", "", false
	}
	if strings.HasPrefix(uri, "at://") {
		parts := strings.Split(strings.TrimPrefix(uri, "at://"), "/")
		if len(parts) == 4 && strings.HasPrefix(parts[0], "did:") && parts[1] == "space" && parts[2] == SpaceType && parts[3] != "" {
			return parts[0], parts[3], true
		}
	}
	return "", "", false
}

// PersonalSpaceURI returns the canonical personal-space URI for did.
func PersonalSpaceURI(did string) string { return personalSpaceURI(did) }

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
	if _, _, valid := parseConversationSpace(space); !valid {
		return "", "", "", false
	}
	if !validVideoAuthorDID(authorDID) || !validVideoRKey(rkey) {
		return "", "", "", false
	}
	return space, authorDID, rkey, true
}

func validVideoAuthorDID(did string) bool {
	if !strings.HasPrefix(did, "did:") || strings.TrimSpace(did) != did {
		return false
	}
	rest := did[len("did:"):]
	sep := strings.IndexByte(rest, ':')
	if sep <= 0 || sep == len(rest)-1 {
		return false
	}
	for i := 0; i < len(did); i++ {
		if did[i] <= 0x20 || did[i] == 0x7f || did[i] == '|' || did[i] == '/' {
			return false
		}
	}
	return true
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
// the viewer, previously known members and any DIDs supplied as hints.
func (e *SyncEngine) discoverMembers(ctx context.Context, viewer spaces.Account, space, ownerDID string, cred spaces.Credential, hints []string) []string {
	seen := make(map[string]struct{})
	members := make([]string, 0, 2+len(hints))
	add := func(did string) {
		if did == "" {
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
		cursor := ""
		seenCursors := make(map[string]struct{})
		for page := 0; page < maxListPages; page++ {
			listed, next, err := e.PDS.ListMembers(ctx, viewer, space, cursor)
			if err != nil {
				break
			}
			for _, member := range listed {
				add(member.DID)
			}
			if next == "" {
				break
			}
			if _, repeated := seenCursors[next]; repeated || next == cursor {
				break
			}
			seenCursors[next] = struct{}{}
			cursor = next
		}
	}
	return members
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
		owner, _, validSpace := parseConversationSpace(bm.rec.Space)
		if !validSpace {
			continue
		}
		cred, err := e.PDS.GetSpaceCredential(ctx, viewer, bm.rec.Space, e.Signer)
		if err != nil {
			if ignorableSpaceError(err) {
				continue
			}
			return nil, fmt.Errorf("waffle: sync space %s credential: %w", bm.rec.Space, err)
		}
		members := e.discoverMembers(ctx, viewer, bm.rec.Space, owner, cred, e.KnownMembers[bm.rec.Space])
		var settingsEntries []MemberSettings
		var conversationVideos []snapshot.Video

		for _, member := range members {
			addPerson(member)
			// Settings: any member may write one; all valid ones compete.
			settingsRecords, err := e.listAll(ctx, cred, member, CollectionSettings)
			if err != nil && !ignorableSpaceError(err) {
				return nil, fmt.Errorf("waffle: sync settings %s %s: %w", bm.rec.Space, member, err)
			}
			for _, record := range settingsRecords {
				if rec, valid := decodeSettings(record.Value); valid {
					settingsEntries = append(settingsEntries, MemberSettings{DID: member, Record: rec})
				}
			}
			// Videos: decode and validate every record from untrusted repos.
			videoRecords, err := e.listAll(ctx, cred, member, CollectionVideo)
			if err != nil && !ignorableSpaceError(err) {
				return nil, fmt.Errorf("waffle: sync videos %s %s: %w", bm.rec.Space, member, err)
			}
			for _, record := range videoRecords {
				rec, createdAt, valid := decodeVideoRecord(record.Value)
				if !valid {
					continue
				}
				videoCID, posterCID := videoBlobRefs(rec)
				video := snapshot.Video{
					ID:             videoID(bm.rec.Space, member, record.RKey),
					ConversationID: bm.rec.Space,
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
		since, _ := time.Parse(time.RFC3339Nano, bm.rec.JoinedAt)
		snap.Conversations = append(snap.Conversations, snapshot.Conversation{
			ID:         bm.rec.Space,
			Kind:       conversationKind(owner, members, title),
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
	if _, _, ok := parseConversationSpace(space); !ok {
		return VideoRecord{}, fmt.Errorf("waffle: invalid conversation space URI %q", space)
	}
	if !validVideoAuthorDID(authorDID) {
		return VideoRecord{}, fmt.Errorf("waffle: invalid author DID %q", authorDID)
	}
	if !validVideoRKey(rkey) {
		return VideoRecord{}, fmt.Errorf("waffle: invalid video record key %q", rkey)
	}
	cred, err := e.PDS.GetSpaceCredential(ctx, viewer, space, e.Signer)
	if err != nil {
		return VideoRecord{}, fmt.Errorf("waffle: conversation credential: %w", err)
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
	if _, _, ok := parseConversationSpace(space); !ok {
		return nil, fmt.Errorf("waffle: invalid conversation space URI %q", space)
	}
	if !validVideoAuthorDID(authorDID) {
		return nil, fmt.Errorf("waffle: invalid author DID %q", authorDID)
	}
	if err := validateDownloadBlobRef(ref); err != nil {
		return nil, err
	}
	cred, err := e.PDS.GetSpaceCredential(ctx, viewer, space, e.Signer)
	if err != nil {
		return nil, fmt.Errorf("waffle: conversation credential: %w", err)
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
	return strings.HasPrefix(strings.ToLower(did), "did:") &&
		len(did) > len("did:") &&
		!strings.ContainsAny(did, " \t\r\n/")
}

func (e *SyncEngine) inspectConversation(ctx context.Context, actor spaces.Account, space, ownerDID string, memberHints []string) (Kind, SettingsRecord, bool, []string, error) {
	cred, err := e.PDS.GetSpaceCredential(ctx, actor, space, e.Signer)
	if err != nil {
		return "", SettingsRecord{}, false, nil, fmt.Errorf("waffle: conversation credential: %w", err)
	}
	members := e.discoverMembers(ctx, actor, space, ownerDID, cred, memberHints)
	var entries []MemberSettings
	for _, member := range members {
		records, err := e.listAll(ctx, cred, member, CollectionSettings)
		if err != nil {
			if ignorableSpaceError(err) {
				continue
			}
			return "", SettingsRecord{}, false, nil, err
		}
		for _, record := range records {
			if rec, valid := decodeSettings(record.Value); valid {
				entries = append(entries, MemberSettings{DID: member, Record: rec})
			}
		}
	}
	settings, found := ResolveSettings(entries)
	return conversationKind(ownerDID, members, settings.Title), settings, found, members, nil
}

// CreateDirectSpace creates a 1:1 conversation space (empty title), grants
// peerDID read and write access, bookmarks it in the owner's personal space,
// and returns the resulting snapshot conversation.
func (e *SyncEngine) CreateDirectSpace(ctx context.Context, owner spaces.Account, peerDID string, days []int) (snapshot.Conversation, error) {
	if err := e.validate(); err != nil {
		return snapshot.Conversation{}, err
	}
	if strings.TrimSpace(owner.DID) == "" {
		return snapshot.Conversation{}, errors.New("waffle: CreateDirectSpace needs an owner DID")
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
	_, spaceKey, ok := parseConversationSpace(space)
	if !ok {
		return snapshot.Conversation{}, fmt.Errorf("waffle: create direct space returned invalid URI %q", space)
	}
	if _, err := e.PDS.PutRecord(ctx, owner, space, CollectionSettings, rkeySelf, settings); err != nil {
		return snapshot.Conversation{}, fmt.Errorf("waffle: write direct settings: %w", err)
	}
	if err := e.PDS.PutMember(ctx, owner, space, peerDID, true, true); err != nil {
		return snapshot.Conversation{}, fmt.Errorf("waffle: grant peer access: %w", err)
	}
	personal, _, _, err := e.personalCredential(ctx, owner, true)
	if err != nil {
		return snapshot.Conversation{}, fmt.Errorf("waffle: ensure personal space: %w", err)
	}
	bookmark := BookmarkRecord{
		Type:     CollectionBookmark,
		Space:    space,
		JoinedAt: now.Format(time.RFC3339Nano),
	}
	if err := bookmark.Validate(); err != nil {
		return snapshot.Conversation{}, err
	}
	if _, err := e.PDS.PutRecord(ctx, owner, personal, CollectionBookmark, spaceKey, bookmark); err != nil {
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

// AcceptInvitation verifies that actor actually holds space access on the
// owner's PDS, reads the conversation's settings and members, writes (or
// unarchives) the actor's personal-space bookmark, and returns the conversation.
func (e *SyncEngine) AcceptInvitation(ctx context.Context, actor spaces.Account, space string) (snapshot.Conversation, error) {
	if err := e.validate(); err != nil {
		return snapshot.Conversation{}, err
	}
	if strings.TrimSpace(actor.DID) == "" {
		return snapshot.Conversation{}, errors.New("waffle: AcceptInvitation needs an actor DID")
	}
	ownerDID, spaceKey, ok := parseConversationSpace(space)
	if !ok {
		return snapshot.Conversation{}, fmt.Errorf("waffle: invalid conversation space URI %q", space)
	}
	if actor.DID == ownerDID {
		return snapshot.Conversation{}, fmt.Errorf("waffle: owner cannot accept own space: %w", ErrPermissionDenied)
	}
	kind, settings, _, members, err := e.inspectConversation(ctx, actor, space, ownerDID, nil)
	if err != nil {
		return snapshot.Conversation{}, err
	}
	personal, pcred, _, err := e.personalCredential(ctx, actor, true)
	if err != nil {
		return snapshot.Conversation{}, fmt.Errorf("waffle: ensure personal space: %w", err)
	}
	now := e.now()
	rkey := spaceKey
	joinedAt := now
	if existing, err := e.listAll(ctx, pcred, actor.DID, CollectionBookmark); err == nil {
		for _, rec := range existing {
			bm, valid := decodeBookmark(rec.Value)
			if !valid || bm.Space != space {
				continue
			}
			rkey = rec.RKey
			if !bm.Archived {
				if parsed, perr := time.Parse(time.RFC3339Nano, bm.JoinedAt); perr == nil {
					joinedAt = parsed.UTC()
				}
			}
			break
		}
	}
	bookmark := BookmarkRecord{
		Type:     CollectionBookmark,
		Space:    space,
		JoinedAt: joinedAt.Format(time.RFC3339Nano),
	}
	if err := bookmark.Validate(); err != nil {
		return snapshot.Conversation{}, err
	}
	if _, err := e.PDS.PutRecord(ctx, actor, personal, CollectionBookmark, rkey, bookmark); err != nil {
		return snapshot.Conversation{}, fmt.Errorf("waffle: write bookmark: %w", err)
	}
	return snapshot.Conversation{
		ID:         space,
		Kind:       kind,
		Title:      settings.Title,
		OwnerDID:   ownerDID,
		MemberDIDs: members,
		Days:       weekdaysFromInts(settings.Days),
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
	ownerDID, _, ok := parseConversationSpace(space)
	if !ok {
		return SettingsRecord{}, fmt.Errorf("waffle: invalid conversation space URI %q", space)
	}
	role := ConversationRole(ownerDID, actor.DID)
	if role != RoleOwner {
		return SettingsRecord{}, fmt.Errorf("waffle: rename conversation: %w", ErrPermissionDenied)
	}
	kind, current, _, _, err := e.inspectConversation(ctx, actor, space, ownerDID, memberHints)
	if err != nil {
		return SettingsRecord{}, err
	}
	if !CanRename(kind, role) {
		return SettingsRecord{}, fmt.Errorf("waffle: rename conversation: %w", ErrPermissionDenied)
	}
	rec := SettingsRecord{
		Type:      CollectionSettings,
		Title:     newTitle,
		Days:      cloneInts(current.Days),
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

// CreateConversationSpace creates one app.sippy.temp.conversation space,
// writes its initial shared settings, and bookmarks it in the owner's personal
// space (creating that personal space when it does not exist yet).
func (e *SyncEngine) CreateConversationSpace(ctx context.Context, owner spaces.Account, title string, days []int) (string, error) {
	if err := e.validate(); err != nil {
		return "", err
	}
	if strings.TrimSpace(owner.DID) == "" {
		return "", errors.New("waffle: CreateConversationSpace needs an owner DID")
	}
	now := e.now()
	settings := SettingsRecord{
		Type:      CollectionSettings,
		Title:     CreateTitle(title),
		Days:      cloneInts(days),
		UpdatedAt: now.Format(time.RFC3339Nano),
	}
	if err := settings.Validate(); err != nil {
		return "", err
	}
	space, err := e.PDS.CreateSpace(ctx, owner, SpaceType)
	if err != nil {
		return "", fmt.Errorf("waffle: create conversation space: %w", err)
	}
	_, spaceKey, ok := parseConversationSpace(space)
	if !ok {
		return "", fmt.Errorf("waffle: create conversation space returned invalid URI %q", space)
	}
	if _, err := e.PDS.PutRecord(ctx, owner, space, CollectionSettings, rkeySelf, settings); err != nil {
		return "", fmt.Errorf("waffle: write initial settings: %w", err)
	}
	personal, _, _, err := e.personalCredential(ctx, owner, true)
	if err != nil {
		return "", fmt.Errorf("waffle: ensure personal space: %w", err)
	}
	bookmark := BookmarkRecord{
		Type:     CollectionBookmark,
		Space:    space,
		JoinedAt: now.Format(time.RFC3339Nano),
	}
	if err := bookmark.Validate(); err != nil {
		return "", err
	}
	if _, err := e.PDS.PutRecord(ctx, owner, personal, CollectionBookmark, spaceKey, bookmark); err != nil {
		return "", fmt.Errorf("waffle: write bookmark: %w", err)
	}
	return space, nil
}

// UpdateConversationSettings writes actor's shared settings record into the
// conversation space (latest-wins resolution happens on read).
func (e *SyncEngine) UpdateConversationSettings(ctx context.Context, actor spaces.Account, space, title string, days []int) error {
	if err := e.validate(); err != nil {
		return err
	}
	if _, _, ok := parseConversationSpace(space); !ok {
		return fmt.Errorf("waffle: invalid conversation space URI %q", space)
	}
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
// write access to a group conversation space.
func (e *SyncEngine) InviteMember(ctx context.Context, owner spaces.Account, space, memberDID string) error {
	if err := e.validate(); err != nil {
		return err
	}
	ownerDID, _, ok := parseConversationSpace(space)
	if !ok {
		return fmt.Errorf("waffle: invalid conversation space URI %q", space)
	}
	memberDID = strings.TrimSpace(memberDID)
	if !validMemberDID(memberDID) {
		return fmt.Errorf("waffle: invalid member DID %q", memberDID)
	}
	role := ConversationRole(ownerDID, owner.DID)
	if role != RoleOwner {
		return fmt.Errorf("waffle: invite member: %w", ErrPermissionDenied)
	}
	if memberDID == owner.DID {
		return errors.New("waffle: cannot invite yourself")
	}
	kind, _, _, _, err := e.inspectConversation(ctx, owner, space, ownerDID, nil)
	if err != nil {
		return err
	}
	if !CanInvite(kind, role) {
		return fmt.Errorf("waffle: invite member: %w", ErrPermissionDenied)
	}
	if err := e.PDS.PutMember(ctx, owner, space, memberDID, true, true); err != nil {
		return fmt.Errorf("waffle: invite member: %w", err)
	}
	return nil
}

// RemoveMember enforces CanRemoveOthers(kind, role) and revokes memberDID's
// access to a group conversation space. A 1:1 owner cannot remove the peer.
func (e *SyncEngine) RemoveMember(ctx context.Context, owner spaces.Account, space, memberDID string) error {
	if err := e.validate(); err != nil {
		return err
	}
	ownerDID, _, ok := parseConversationSpace(space)
	if !ok {
		return fmt.Errorf("waffle: invalid conversation space URI %q", space)
	}
	memberDID = strings.TrimSpace(memberDID)
	if !validMemberDID(memberDID) {
		return fmt.Errorf("waffle: invalid member DID %q", memberDID)
	}
	role := ConversationRole(ownerDID, owner.DID)
	if role != RoleOwner || memberDID == owner.DID {
		return fmt.Errorf("waffle: remove member: %w", ErrPermissionDenied)
	}
	kind, _, _, _, err := e.inspectConversation(ctx, owner, space, ownerDID, nil)
	if err != nil {
		return err
	}
	if !CanRemoveOthers(kind, role) {
		return fmt.Errorf("waffle: remove member: %w", ErrPermissionDenied)
	}
	if err := e.PDS.RemoveMember(ctx, owner, space, memberDID); err != nil {
		return fmt.Errorf("waffle: remove member: %w", err)
	}
	return nil
}

// WithdrawInvitation enforces CanWithdrawInvite(role) and revokes inviteeDID's
// space access on either a group or a 1:1 conversation owned by owner.
func (e *SyncEngine) WithdrawInvitation(ctx context.Context, owner spaces.Account, space, inviteeDID string) error {
	if err := e.validate(); err != nil {
		return err
	}
	ownerDID, _, ok := parseConversationSpace(space)
	if !ok {
		return fmt.Errorf("waffle: invalid conversation space URI %q", space)
	}
	inviteeDID = strings.TrimSpace(inviteeDID)
	if !validMemberDID(inviteeDID) {
		return fmt.Errorf("waffle: invalid invitee DID %q", inviteeDID)
	}
	role := ConversationRole(ownerDID, owner.DID)
	if !CanWithdrawInvite(role) || inviteeDID == owner.DID {
		return fmt.Errorf("waffle: withdraw invitation: %w", ErrPermissionDenied)
	}
	if err := e.PDS.RemoveMember(ctx, owner, space, inviteeDID); err != nil {
		return fmt.Errorf("waffle: withdraw invitation: %w", err)
	}
	return nil
}

func (e *SyncEngine) findBookmarkRKey(ctx context.Context, actor spaces.Account, space string) (string, string, error) {
	personal, cred, ok, err := e.personalCredential(ctx, actor, false)
	if err != nil {
		return "", "", err
	}
	if !ok {
		return "", "", fmt.Errorf("waffle: no bookmark for %s", space)
	}
	records, err := e.listAll(ctx, cred, actor.DID, CollectionBookmark)
	if err != nil {
		return "", "", fmt.Errorf("waffle: list bookmarks: %w", err)
	}
	for _, record := range records {
		rec, valid := decodeBookmark(record.Value)
		if !valid {
			continue
		}
		if rec.Space == space {
			return personal, record.RKey, nil
		}
	}
	return "", "", fmt.Errorf("waffle: no bookmark for %s", space)
}

// LeaveConversation enforces CanLeave(role) and removes the viewer's bookmark
// and readState sidecar for a conversation from their personal space. When
// bookmarkRKey is empty it is resolved from the bookmark naming space.
func (e *SyncEngine) LeaveConversation(ctx context.Context, actor spaces.Account, space, bookmarkRKey string) error {
	if err := e.validate(); err != nil {
		return err
	}
	ownerDID, _, ok := parseConversationSpace(space)
	if !ok {
		return fmt.Errorf("waffle: invalid conversation space URI %q", space)
	}
	if !CanLeave(ConversationRole(ownerDID, actor.DID)) {
		return fmt.Errorf("waffle: owner cannot leave conversation: %w", ErrPermissionDenied)
	}
	var personal string
	if strings.TrimSpace(bookmarkRKey) == "" {
		var err error
		personal, bookmarkRKey, err = e.findBookmarkRKey(ctx, actor, space)
		if err != nil {
			return err
		}
	} else {
		var ok bool
		var err error
		personal, _, ok, err = e.personalCredential(ctx, actor, false)
		if err != nil {
			return err
		}
		if !ok {
			return nil
		}
	}
	if err := e.PDS.DeleteRecord(ctx, actor, personal, CollectionBookmark, bookmarkRKey); err != nil && !errors.Is(err, spaces.ErrNotFound) {
		return fmt.Errorf("waffle: delete bookmark: %w", err)
	}
	if err := e.PDS.DeleteRecord(ctx, actor, personal, CollectionReadState, bookmarkRKey); err != nil && !errors.Is(err, spaces.ErrNotFound) {
		return fmt.Errorf("waffle: delete readState: %w", err)
	}
	return nil
}

// PushReadState writes the viewer's lastSeenAt cursor for a bookmarked
// conversation into their personal space.
func (e *SyncEngine) PushReadState(ctx context.Context, actor spaces.Account, space, readStateRKey string, lastSeenAt time.Time) error {
	if err := e.validate(); err != nil {
		return err
	}
	var personal string
	if strings.TrimSpace(readStateRKey) == "" {
		var err error
		personal, readStateRKey, err = e.findBookmarkRKey(ctx, actor, space)
		if err != nil {
			return err
		}
	} else {
		var ok bool
		var err error
		personal, _, ok, err = e.personalCredential(ctx, actor, true)
		if err != nil {
			return err
		}
		if !ok {
			return errors.New("waffle: personal space unavailable")
		}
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
	owner, _, ok := parseConversationSpace(space)
	if !ok {
		return SettingsRecord{}, false, fmt.Errorf("waffle: invalid conversation space URI %q", space)
	}
	cred, err := e.PDS.GetSpaceCredential(ctx, viewer, space, e.Signer)
	if err != nil {
		return SettingsRecord{}, false, fmt.Errorf("waffle: conversation credential: %w", err)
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

// ActiveMemberKeys reads each member's in-space memberKey record and returns
// the newest active supported public key per member for wrapping a video CEK.
func (e *SyncEngine) ActiveMemberKeys(ctx context.Context, viewer spaces.Account, space string, memberHints []string) ([]groupkeys.Recipient, error) {
	if err := e.validate(); err != nil {
		return nil, err
	}
	owner, _, ok := parseConversationSpace(space)
	if !ok {
		return nil, fmt.Errorf("waffle: invalid conversation space URI %q", space)
	}
	cred, err := e.PDS.GetSpaceCredential(ctx, viewer, space, e.Signer)
	if err != nil {
		return nil, fmt.Errorf("waffle: conversation credential: %w", err)
	}
	members := e.discoverMembers(ctx, viewer, space, owner, cred, memberHints)
	recipients := make([]groupkeys.Recipient, 0, len(members))
	for _, member := range members {
		records, err := e.listAll(ctx, cred, member, CollectionMemberKey)
		if err != nil {
			if ignorableSpaceError(err) {
				continue
			}
			return nil, err
		}
		var best PublicKeyEntry
		var bestTime time.Time
		found := false
		for _, record := range records {
			memberKey, valid := decodeMemberKey(record.Value)
			if !valid {
				continue
			}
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
	if _, _, ok := parseConversationSpace(space); !ok {
		return "", VideoRecord{}, nil, fmt.Errorf("waffle: invalid conversation space URI %q", space)
	}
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

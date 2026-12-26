package synccore

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	"tangled.org/agbocsardi.com/sippy/core/atproto/spaces"
	"tangled.org/agbocsardi.com/sippy/core/blob"
	"tangled.org/agbocsardi.com/sippy/core/waffle/records"
)

const (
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

func personalSpaceURI(did string) string {
	return "at://" + did + "/space/" + SpaceTypePersonal + "/" + RKeySelf
}

// parseConversationSpace extracts the owner DID and space key from
// at://<owner>/space/<type>/<key>.
func parseConversationSpace(uri string) (owner, key string, ok bool) {
	return records.ParseConversationSpace(uri)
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

func validateDownloadBlobRef(ref spaces.BlobRef) error {
	if err := blob.ValidateCID(ref.Ref.Link); err != nil {
		return fmt.Errorf("waffle: blob reference: %w", err)
	}
	if ref.Size <= 0 || ref.Size > records.MaxSegmentBytes {
		return fmt.Errorf("waffle: blob size %d is outside (0, %d]", ref.Size, records.MaxSegmentBytes)
	}
	return nil
}

// DownloadVerifiedBlob downloads one space blob for authorDID and verifies its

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

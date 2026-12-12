// Package store is Waffle's local cache: a JSON snapshot of the people,
// conversations and videos the core knows about, plus the viewer's seen state.
//
// The cache is disposable. It is fed by a snapshot (a sample while the apps are
// on demo data, a sync later), and anything unreadable in it is dropped rather
// than reported: a corrupt file, a file from a newer build or a directory that
// does not exist yet all open as an empty cache instead of failing.
package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/agbocsardi/waffle-app/core/waffle"
)

const (
	// SnapshotVersion is the only snapshot format this build reads and writes.
	SnapshotVersion = 1
	// fileName is the cache file inside the directory Open is given.
	fileName = "cache.json"

	// MediaKindLocal is a waffle that only exists on this device: the viewer
	// just recorded it and it has not been published yet. It is not one of the
	// record's media kinds; see "Wave 3a" in spec/core-api.md.
	MediaKindLocal = "local"
)

// Snapshot is everything the core knows at one point in time, as the apps read
// it. It is produced outside the core today (a JSON snapshot for sample data)
// and by a sync later; the core never fetches it.
type Snapshot struct {
	Version       int            `json:"version"`
	ViewerDID     string         `json:"viewerDid"`
	People        []Person       `json:"people"`
	Conversations []Conversation `json:"conversations"`
	Videos        []Video        `json:"videos"`
}

// Person is one account as the views show it.
type Person struct {
	DID         string `json:"did"`
	Handle      string `json:"handle"`
	DisplayName string `json:"displayName"`
	// TimeZone is the person's IANA time zone, kept verbatim even when it does
	// not parse: it comes from their profile and views fall back to UTC.
	TimeZone   string `json:"timeZone"`
	AvatarPath string `json:"avatarPath"`
}

// Conversation is one Waffle conversation as the views see it.
type Conversation struct {
	ID    string      `json:"id"`
	Kind  waffle.Kind `json:"kind"`
	Title string      `json:"title"`
	// OwnerDID runs the conversation.
	OwnerDID string `json:"ownerDid"`
	// MemberDIDs are the current members, the viewer included.
	MemberDIDs []string `json:"memberDids"`
	// Days are the weekdays a waffle is due; empty means waffle.DefaultDays.
	Days []time.Weekday `json:"days"`
	// Since is when the conversation started.
	Since time.Time `json:"since"`
}

// Video is one waffle as the views see it.
type Video struct {
	ID             string    `json:"id"`
	ConversationID string    `json:"conversationId"`
	AuthorDID      string    `json:"authorDid"`
	CreatedAt      time.Time `json:"createdAt"`
	DurationMs     int64     `json:"durationMs"`
	AspectWidth    int64     `json:"aspectWidth"`
	AspectHeight   int64     `json:"aspectHeight"`
	// MediaKind is "plain", "encrypted" or "unknown", as in the record's media
	// union, or MediaKindLocal for a recording that has not been published.
	// Only plain media with a VideoCID can be played yet.
	MediaKind string `json:"mediaKind"`
	VideoCID  string `json:"videoCid"`
	PosterCID string `json:"posterCid"`
	// LocalPath is the app's copy of the media on this device, if it has one.
	LocalPath string `json:"localPath"`
}

// cacheFile is the on-disk form: the snapshot plus the videos the viewer has
// seen. Seen state is local only (spec/core-api.md) and outlives a snapshot
// replacement, which is why it is stored beside the snapshot rather than in it.
type cacheFile struct {
	Snapshot *Snapshot `json:"snapshot"`
	Seen     []string  `json:"seen"`
}

// Store is the cache in one directory. Its methods are safe for concurrent use;
// a write is one atomic file replacement, so the file on disk is always a
// complete cache.
type Store struct {
	// dir is the directory given to Open.
	dir string

	mu       sync.Mutex
	snap     Snapshot
	revision uint64
	seen     map[string]struct{}
}

// Open opens the cache in dir, creating the directory when it is missing. A
// missing, corrupt or newer cache file opens as an empty cache; it is replaced
// by the next write.
func Open(dir string) (*Store, error) {
	if dir == "" {
		return nil, errors.New("store: empty cache directory")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	s := &Store{dir: dir, revision: 1, snap: Snapshot{Version: SnapshotVersion}, seen: make(map[string]struct{})}
	s.load()
	return s, nil
}

// load reads the cache file, leaving an empty cache when anything about it is
// unusable. The error is deliberately swallowed: a cache is never fatal.
func (s *Store) load() {
	data, err := os.ReadFile(filepath.Join(s.dir, fileName))
	if err != nil {
		return
	}
	var file cacheFile
	if err := json.Unmarshal(data, &file); err != nil {
		return
	}
	if file.Snapshot == nil || file.Snapshot.Version != SnapshotVersion {
		return
	}
	s.snap = normalize(*file.Snapshot)
	for _, id := range file.Seen {
		if id != "" {
			s.seen[id] = struct{}{}
		}
	}
}

// Replace stores a new snapshot, keeping the seen state across it. It rejects a
// snapshot from a newer format and drops entries the views could not use: a
// conversation or video with no ID, a duplicate ID (the first entry wins), and
// a video whose conversation is not in the snapshot.
func (s *Store) Replace(snap Snapshot) error {
	if snap.Version != 0 && snap.Version != SnapshotVersion {
		return fmt.Errorf("store: snapshot version %d is not %d", snap.Version, SnapshotVersion)
	}
	snap = normalize(snap)

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.writeLocked(snap, s.seen); err != nil {
		return err
	}
	s.snap = snap
	s.revision++
	return nil
}

// Snapshot returns a copy of the cached snapshot.
func (s *Store) Snapshot() Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.snap.clone()
}

// SnapshotSince returns a copy and its in-memory revision, or an empty
// value and the same revision if unchanged. Start at zero. Seen flags
// live outside the snapshot and do not invalidate its indexes.
func (s *Store) SnapshotSince(revision uint64) (Snapshot, uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if revision == s.revision {
		return Snapshot{}, revision
	}
	return s.snap.clone(), s.revision
}

// AddVideo adds one video to the cached snapshot and persists it. It keeps the
// seen state and rejects a video the views could not use, leaving the cache as
// it was: one with no ID, of a conversation the cache does not know, or whose
// ID is already cached.
func (s *Store) AddVideo(video Video) error {
	if video.ID == "" {
		return errors.New("store: video has no ID")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	known := false
	for _, conversation := range s.snap.Conversations {
		if conversation.ID == video.ConversationID {
			known = true
			break
		}
	}
	if !known {
		return fmt.Errorf("store: video %q is of unknown conversation %q", video.ID, video.ConversationID)
	}
	for _, existing := range s.snap.Videos {
		if existing.ID == video.ID {
			return fmt.Errorf("store: video %q is already cached", video.ID)
		}
	}

	next := s.snap.clone()
	next.Videos = append(next.Videos, video)
	if err := s.writeLocked(next, s.seen); err != nil {
		return err
	}
	s.snap = next
	s.revision++
	return nil
}

// MarkSeen records videos as watched. IDs of videos no longer in the snapshot
// are kept: a refresh may bring a video back.
func (s *Store) MarkSeen(ids []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	next := make(map[string]struct{}, len(s.seen)+len(ids))
	for id := range s.seen {
		next[id] = struct{}{}
	}
	changed := false
	for _, id := range ids {
		if id == "" {
			continue
		}
		if _, ok := next[id]; ok {
			continue
		}
		next[id] = struct{}{}
		changed = true
	}
	if !changed {
		return nil
	}
	if err := s.writeLocked(s.snap, next); err != nil {
		return err
	}
	s.seen = next
	return nil
}

// Seen reports whether the viewer has watched a video.
func (s *Store) Seen(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.seen[id]
	return ok
}

// writeLocked persists snap and seen, replacing the file in one rename so a
// crash leaves either the old cache or the new one. The caller holds s.mu.
func (s *Store) writeLocked(snap Snapshot, seen map[string]struct{}) error {
	ids := make([]string, 0, len(seen))
	for id := range seen {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	data, err := json.Marshal(cacheFile{Snapshot: &snap, Seen: ids})
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	if err := writeAtomic(s.dir, data); err != nil {
		return fmt.Errorf("store: %w", err)
	}
	return nil
}

// writeAtomic writes data to dir/fileName through a temporary file in the same
// directory, syncing it before the rename so the cache file is never seen
// half-written. A failed write leaves no temporary file behind.
func writeAtomic(dir string, data []byte) error {
	target := filepath.Join(dir, fileName)
	tmp, err := os.CreateTemp(dir, ".cache-*.json")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name) // a no-op once renamed; cleans up on failure

	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, target); err != nil {
		return err
	}
	// Best effort: the rename is already visible, syncing the directory only
	// makes it survive a power loss.
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		d.Close()
	}
	return nil
}

// normalize returns the snapshot with the entries the views can use, at the
// current version. It drops conversations and videos with no ID, duplicate IDs
// (the first entry wins) and videos of unknown conversations, and the same for
// people by DID.
func normalize(snap Snapshot) Snapshot {
	snap.Version = SnapshotVersion

	people := make([]Person, 0, len(snap.People))
	peopleByDID := make(map[string]struct{}, len(snap.People))
	for _, person := range snap.People {
		if person.DID == "" {
			continue
		}
		if _, ok := peopleByDID[person.DID]; ok {
			continue
		}
		peopleByDID[person.DID] = struct{}{}
		people = append(people, person)
	}
	snap.People = people

	conversations := make([]Conversation, 0, len(snap.Conversations))
	conversationIDs := make(map[string]struct{}, len(snap.Conversations))
	for _, conversation := range snap.Conversations {
		if conversation.ID == "" {
			continue
		}
		if _, ok := conversationIDs[conversation.ID]; ok {
			continue
		}
		conversationIDs[conversation.ID] = struct{}{}
		conversations = append(conversations, conversation)
	}
	snap.Conversations = conversations

	videos := make([]Video, 0, len(snap.Videos))
	videoIDs := make(map[string]struct{}, len(snap.Videos))
	for _, video := range snap.Videos {
		if video.ID == "" {
			continue
		}
		if _, ok := videoIDs[video.ID]; ok {
			continue
		}
		if _, ok := conversationIDs[video.ConversationID]; !ok {
			continue
		}
		videoIDs[video.ID] = struct{}{}
		videos = append(videos, video)
	}
	snap.Videos = videos
	return snap
}

// clone returns a copy that shares no slices with the receiver, so a caller
// cannot mutate the cache through it.
func (s Snapshot) clone() Snapshot {
	out := s
	out.People = append([]Person(nil), s.People...)
	if s.Conversations != nil {
		out.Conversations = make([]Conversation, len(s.Conversations))
		for i, conversation := range s.Conversations {
			conversation.MemberDIDs = append([]string(nil), conversation.MemberDIDs...)
			conversation.Days = append([]time.Weekday(nil), conversation.Days...)
			out.Conversations[i] = conversation
		}
	}
	out.Videos = append([]Video(nil), s.Videos...)
	return out
}

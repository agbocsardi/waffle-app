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

	"tangled.org/agbocsardi.com/sippy/core/snapshot"
)

const (
	// SnapshotVersion is the only snapshot format this build reads and writes.
	SnapshotVersion = snapshot.SnapshotVersion
	// fileName is the cache file inside the directory Open is given.
	fileName = "cache.json"

	// MediaKindLocal is a waffle that only exists on this device: the viewer
	// just recorded it and it has not been published yet. It is not one of the
	// record's media kinds; see "Wave 3a" in spec/core-api.md.
	MediaKindLocal = snapshot.MediaKindLocal
)

// Snapshot is everything the core knows at one point in time, as the apps read
// it. It is produced outside the core today (a JSON snapshot for sample data)
// and by a sync later; the core never fetches it.
type Snapshot = snapshot.Snapshot

// Person is one account as the views show it.
type Person = snapshot.Person

// Conversation is one Waffle conversation as the views see it.
type Conversation = snapshot.Conversation

// Video is one waffle as the views see it.
type Video = snapshot.Video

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

// ResetForViewer clears all cached conversations, people, videos and seen
// state and binds the cache to viewerDID. Used when a cache directory is opened
// for a different signed-in account so previous account data never leaks.
func (s *Store) ResetForViewer(viewerDID string) error {
	clean := Snapshot{Version: SnapshotVersion, ViewerDID: viewerDID}
	emptySeen := make(map[string]struct{})

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.writeLocked(clean, emptySeen); err != nil {
		return err
	}
	s.snap = clean
	s.seen = emptySeen
	s.revision++
	return nil
}

// Snapshot returns a copy of the cached snapshot.
func (s *Store) Snapshot() Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.snap.Clone()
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
	return s.snap.Clone(), s.revision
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

	next := s.snap.Clone()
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

// SeenIDs returns the IDs of watched videos in sorted order.
func (s *Store) SeenIDs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	ids := make([]string, 0, len(s.seen))
	for id := range s.seen {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// ReplaceWithSeen atomically replaces the cached snapshot and merges seenIDs
// into the watched set in a single lock and file write.
func (s *Store) ReplaceWithSeen(snap Snapshot, seenIDs []string) error {
	if snap.Version > SnapshotVersion {
		return fmt.Errorf("store: unsupported snapshot version %d", snap.Version)
	}
	clean := normalize(snap)

	s.mu.Lock()
	defer s.mu.Unlock()

	nextSeen := make(map[string]struct{}, len(s.seen)+len(seenIDs))
	for id := range s.seen {
		nextSeen[id] = struct{}{}
	}
	for _, id := range seenIDs {
		if id != "" {
			nextSeen[id] = struct{}{}
		}
	}
	if err := s.writeLocked(clean, nextSeen); err != nil {
		return err
	}
	s.snap = clean
	s.seen = nextSeen
	s.revision++
	return nil
}

// AddVideoEnsuringConversation atomically ensures conv exists in the snapshot
// (inserting it only when absent), appends video, optionally marks video.ID
// seen, and persists in one write under s.mu.
func (s *Store) AddVideoEnsuringConversation(conv Conversation, video Video, markSeen bool) error {
	if video.ID == "" {
		return errors.New("store: video has no ID")
	}
	if video.ConversationID == "" {
		return errors.New("store: video has no conversation ID")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	for _, existing := range s.snap.Videos {
		if existing.ID == video.ID {
			return fmt.Errorf("store: video %q is already cached", video.ID)
		}
	}

	next := s.snap.Clone()
	known := false
	for _, existing := range next.Conversations {
		if existing.ID == video.ConversationID {
			known = true
			break
		}
	}
	if !known {
		if conv.ID != video.ConversationID {
			return fmt.Errorf("store: video %q is of unknown conversation %q", video.ID, video.ConversationID)
		}
		next.Conversations = append(next.Conversations, conv)
	}
	next.Videos = append(next.Videos, video)

	nextSeen := s.seen
	if markSeen {
		nextSeen = make(map[string]struct{}, len(s.seen)+1)
		for id := range s.seen {
			nextSeen[id] = struct{}{}
		}
		nextSeen[video.ID] = struct{}{}
	}
	if err := s.writeLocked(next, nextSeen); err != nil {
		return err
	}
	s.snap = next
	s.seen = nextSeen
	s.revision++
	return nil
}

// MergeSeen adds ids to the watched set, keeping existing seen state and
// ignoring empty IDs and duplicates. It is additive across syncs.
func (s *Store) MergeSeen(ids []string) error {
	return s.MarkSeen(ids)
}

// UpsertConversation inserts or replaces conv in the cached snapshot, merges
// any supplied people without clobbering existing hydrated fields, sets
// ViewerDID when the cache does not have one yet, and persists atomically.
func (s *Store) UpsertConversation(viewerDID string, conv Conversation, people ...Person) error {
	if conv.ID == "" {
		return errors.New("store: conversation has no ID")
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	next := s.snap.Clone()
	if next.ViewerDID == "" && viewerDID != "" {
		next.ViewerDID = viewerDID
	}
	for _, p := range people {
		if p.DID == "" {
			continue
		}
		merged := false
		for i := range next.People {
			if next.People[i].DID != p.DID {
				continue
			}
			if next.People[i].Handle == "" {
				next.People[i].Handle = p.Handle
			}
			if next.People[i].DisplayName == "" {
				next.People[i].DisplayName = p.DisplayName
			}
			if next.People[i].TimeZone == "" {
				next.People[i].TimeZone = p.TimeZone
			}
			if next.People[i].AvatarPath == "" {
				next.People[i].AvatarPath = p.AvatarPath
			}
			if next.People[i].AvatarCID == "" {
				next.People[i].AvatarCID = p.AvatarCID
			}
			if next.People[i].AvatarURL == "" {
				next.People[i].AvatarURL = p.AvatarURL
			}
			merged = true
			break
		}
		if !merged {
			next.People = append(next.People, p)
		}
	}

	replaced := false
	for i := range next.Conversations {
		if next.Conversations[i].ID == conv.ID {
			next.Conversations[i] = conv
			replaced = true
			break
		}
	}
	if !replaced {
		next.Conversations = append(next.Conversations, conv)
	}
	if err := s.writeLocked(next, s.seen); err != nil {
		return err
	}
	s.snap = next
	s.revision++
	return nil
}

// UpdateConversation applies mutate to the cached conversation with id and
// persists atomically when mutate returns true. If id is not cached it is a
// no-op.
func (s *Store) UpdateConversation(id string, mutate func(*Conversation) bool) error {
	if id == "" || mutate == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	idx := -1
	for i := range s.snap.Conversations {
		if s.snap.Conversations[i].ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return nil
	}
	next := s.snap.Clone()
	if !mutate(&next.Conversations[idx]) {
		return nil
	}
	if err := s.writeLocked(next, s.seen); err != nil {
		return err
	}
	s.snap = next
	s.revision++
	return nil
}

// RemoveConversation deletes conversation id and its cached videos while
// preserving watched video IDs. If id is not cached it is a no-op.
func (s *Store) RemoveConversation(id string) error {
	if id == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	found := false
	for _, conv := range s.snap.Conversations {
		if conv.ID == id {
			found = true
			break
		}
	}
	if !found {
		return nil
	}
	next := s.snap.Clone()
	convs := make([]Conversation, 0, len(next.Conversations)-1)
	for _, conv := range next.Conversations {
		if conv.ID != id {
			convs = append(convs, conv)
		}
	}
	next.Conversations = convs

	videos := make([]Video, 0, len(next.Videos))
	for _, video := range next.Videos {
		if video.ConversationID != id {
			videos = append(videos, video)
		}
	}
	next.Videos = videos

	if err := s.writeLocked(next, s.seen); err != nil {
		return err
	}
	s.snap = next
	s.revision++
	return nil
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

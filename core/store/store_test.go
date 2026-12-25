package store

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"tangled.org/agbocsardi.com/sippy/core/waffle"
)

func at(y int, m time.Month, d, h int) time.Time {
	return time.Date(y, m, d, h, 0, 0, 0, time.UTC)
}

func sampleSnapshot() Snapshot {
	return Snapshot{
		Version:   SnapshotVersion,
		ViewerDID: "did:plc:me",
		People: []Person{
			{DID: "did:plc:me", Handle: "me.test", DisplayName: "Me", TimeZone: "Europe/London", AvatarPath: "/tmp/me.jpg"},
			{DID: "did:plc:anna", Handle: "anna.test", DisplayName: "Anna", TimeZone: "Asia/Hong_Kong"},
		},
		Conversations: []Conversation{{
			ID:         "c1",
			Kind:       waffle.KindDirect,
			Title:      "",
			OwnerDID:   "did:plc:me",
			MemberDIDs: []string{"did:plc:me", "did:plc:anna"},
			Days:       []time.Weekday{time.Wednesday},
			Since:      at(2025, time.January, 1, 0),
		}},
		Videos: []Video{{
			ID:             "v1",
			ConversationID: "c1",
			AuthorDID:      "did:plc:anna",
			CreatedAt:      at(2026, time.January, 7, 9),
			DurationMs:     8000,
			AspectWidth:    9,
			AspectHeight:   16,
			MediaKind:      waffle.MediaKindPlain,
			VideoCID:       "bafkrei-video",
			PosterCID:      "bafkrei-poster",
			LocalPath:      "/tmp/anna.mp4",
		}},
	}
}

// sameSnapshot compares two snapshots through their JSON, so a time.Time that
// round-tripped through the file still counts as equal.
func sameSnapshot(a, b Snapshot) bool {
	ax, aerr := json.Marshal(a)
	bx, berr := json.Marshal(b)
	return aerr == nil && berr == nil && bytes.Equal(ax, bx)
}

func mustOpen(t *testing.T, dir string) *Store {
	t.Helper()
	s, err := Open(dir)
	if err != nil {
		t.Fatalf("Open(%q): %v", dir, err)
	}
	return s
}

func TestOpenMissingCacheIsEmpty(t *testing.T) {
	s := mustOpen(t, t.TempDir())
	snap := s.Snapshot()
	if snap.Version != SnapshotVersion {
		t.Fatalf("Version = %d, want %d", snap.Version, SnapshotVersion)
	}
	if len(snap.People) != 0 || len(snap.Conversations) != 0 || len(snap.Videos) != 0 {
		t.Fatalf("fresh store has data: %+v", snap)
	}
	if s.Seen("v1") {
		t.Fatal("fresh store reports a seen video")
	}
}

func TestOpenCreatesMissingDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nested", "cache")
	s := mustOpen(t, dir)
	if err := s.Replace(sampleSnapshot()); err != nil {
		t.Fatalf("Replace: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, fileName)); err != nil {
		t.Fatalf("cache file: %v", err)
	}
}

func TestReplaceRoundTripsThroughDisk(t *testing.T) {
	dir := t.TempDir()
	s := mustOpen(t, dir)
	want := sampleSnapshot()
	if err := s.Replace(want); err != nil {
		t.Fatalf("Replace: %v", err)
	}
	if got := s.Snapshot(); !sameSnapshot(got, want) {
		t.Fatalf("Snapshot = %+v, want %+v", got, want)
	}

	reopened := mustOpen(t, dir)
	if got := reopened.Snapshot(); !sameSnapshot(got, want) {
		t.Fatalf("reopened Snapshot = %+v, want %+v", got, want)
	}
}

func TestReplaceKeepsSeenState(t *testing.T) {
	dir := t.TempDir()
	s := mustOpen(t, dir)
	if err := s.Replace(sampleSnapshot()); err != nil {
		t.Fatalf("Replace: %v", err)
	}
	if err := s.MarkSeen([]string{"v1"}); err != nil {
		t.Fatalf("MarkSeen: %v", err)
	}

	next := sampleSnapshot()
	next.Videos = append(next.Videos, Video{ID: "v2", ConversationID: "c1", AuthorDID: "did:plc:anna"})
	if err := s.Replace(next); err != nil {
		t.Fatalf("Replace: %v", err)
	}
	if !s.Seen("v1") {
		t.Fatal("Replace dropped the seen state")
	}
	if s.Seen("v2") {
		t.Fatal("Replace invented seen state for a new video")
	}

	reopened := mustOpen(t, dir)
	if !reopened.Seen("v1") {
		t.Fatal("seen state did not survive reopening")
	}
}

func TestReplaceDropsInvalidEntries(t *testing.T) {
	s := mustOpen(t, t.TempDir())
	snap := Snapshot{
		Version: SnapshotVersion,
		People: []Person{
			{DID: "did:plc:a", Handle: "a.test"},
			{DID: "did:plc:a", Handle: "duplicate"},
			{DID: "", Handle: "no did"},
		},
		Conversations: []Conversation{
			{ID: "c1", Kind: waffle.KindGroup},
			{ID: "c1", Kind: waffle.KindDirect},
			{ID: "", Kind: waffle.KindGroup},
			{ID: "c2", Kind: waffle.KindDirect},
		},
		Videos: []Video{
			{ID: "v1", ConversationID: "c1", AuthorDID: "did:plc:a"},
			{ID: "v1", ConversationID: "c1", AuthorDID: "did:plc:a", DurationMs: 99},
			{ID: "v2", ConversationID: "missing", AuthorDID: "did:plc:a"},
			{ID: "", ConversationID: "c1", AuthorDID: "did:plc:a"},
			{ID: "v3", ConversationID: "c2", AuthorDID: "did:plc:a"},
		},
	}
	if err := s.Replace(snap); err != nil {
		t.Fatalf("Replace: %v", err)
	}

	got := s.Snapshot()
	if len(got.People) != 1 || got.People[0].Handle != "a.test" {
		t.Fatalf("people = %+v, want the first valid entry only", got.People)
	}
	if len(got.Conversations) != 2 || got.Conversations[0].ID != "c1" || got.Conversations[1].ID != "c2" {
		t.Fatalf("conversations = %+v, want c1 and c2", got.Conversations)
	}
	if got.Conversations[0].Kind != waffle.KindGroup {
		t.Fatalf("conversation c1 kind = %q, want the first entry's", got.Conversations[0].Kind)
	}
	if len(got.Videos) != 2 || got.Videos[0].ID != "v1" || got.Videos[1].ID != "v3" {
		t.Fatalf("videos = %+v, want v1 and v3", got.Videos)
	}
	if got.Videos[0].DurationMs != 0 {
		t.Fatalf("duplicate video kept its second copy: %+v", got.Videos[0])
	}
}

func TestOpenCorruptFileIsEmptyAndRewritten(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, fileName), []byte("not json"), 0o600); err != nil {
		t.Fatalf("write corrupt cache: %v", err)
	}
	s := mustOpen(t, dir)
	if got := s.Snapshot(); len(got.Conversations) != 0 || len(got.Videos) != 0 {
		t.Fatalf("corrupt cache loaded data: %+v", got)
	}

	// A cache is never fatal: the next write replaces the bad file.
	if err := s.Replace(sampleSnapshot()); err != nil {
		t.Fatalf("Replace after corrupt cache: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(dir, fileName))
	if err != nil {
		t.Fatalf("read cache: %v", err)
	}
	if !json.Valid(data) {
		t.Fatalf("rewritten cache is not JSON: %q", data)
	}
	if got := mustOpen(t, dir).Snapshot(); len(got.Conversations) != 1 {
		t.Fatalf("rewritten cache did not load: %+v", got)
	}
}

func TestOpenUnknownVersionIsEmpty(t *testing.T) {
	dir := t.TempDir()
	future, err := json.Marshal(map[string]any{
		"snapshot": map[string]any{
			"version": SnapshotVersion + 1,
			"people":  []map[string]any{{"did": "did:plc:a"}},
		},
	})
	if err != nil {
		t.Fatalf("marshal future cache: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, fileName), future, 0o600); err != nil {
		t.Fatalf("write future cache: %v", err)
	}
	s := mustOpen(t, dir)
	if got := s.Snapshot(); len(got.People) != 0 {
		t.Fatalf("unknown version loaded data: %+v", got)
	}
}

func TestReplaceRejectsNewerVersion(t *testing.T) {
	s := mustOpen(t, t.TempDir())
	snap := sampleSnapshot()
	snap.Version = SnapshotVersion + 1
	if err := s.Replace(snap); err == nil {
		t.Fatal("Replace accepted a newer snapshot version")
	}
	if got := s.Snapshot(); len(got.Conversations) != 0 {
		t.Fatalf("rejected snapshot was still stored: %+v", got)
	}
}

func TestWritesLeaveNoTempFiles(t *testing.T) {
	dir := t.TempDir()
	s := mustOpen(t, dir)
	if err := s.Replace(sampleSnapshot()); err != nil {
		t.Fatalf("Replace: %v", err)
	}
	if err := s.MarkSeen([]string{"v1"}); err != nil {
		t.Fatalf("MarkSeen: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != fileName {
		names := make([]string, 0, len(entries))
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		t.Fatalf("cache directory holds %v, want only %q", names, fileName)
	}
}

func TestConcurrentMarkSeen(t *testing.T) {
	dir := t.TempDir()
	s := mustOpen(t, dir)
	if err := s.Replace(sampleSnapshot()); err != nil {
		t.Fatalf("Replace: %v", err)
	}

	const writers = 16
	var wg sync.WaitGroup
	wg.Add(writers)
	for i := 0; i < writers; i++ {
		go func(id string) {
			defer wg.Done()
			if err := s.MarkSeen([]string{id}); err != nil {
				t.Errorf("MarkSeen(%q): %v", id, err)
			}
			if !s.Seen(id) {
				t.Errorf("Seen(%q) = false after MarkSeen", id)
			}
			_ = s.Snapshot()
		}("v" + string(rune('a'+i)))
	}
	wg.Wait()

	for i := 0; i < writers; i++ {
		id := "v" + string(rune('a'+i))
		if !s.Seen(id) {
			t.Fatalf("Seen(%q) = false after concurrent MarkSeen", id)
		}
	}

	reopened := mustOpen(t, dir)
	for i := 0; i < writers; i++ {
		id := "v" + string(rune('a'+i))
		if !reopened.Seen(id) {
			t.Fatalf("seen state for %q did not reach disk", id)
		}
	}
}

func TestSnapshotIsACopy(t *testing.T) {
	s := mustOpen(t, t.TempDir())
	if err := s.Replace(sampleSnapshot()); err != nil {
		t.Fatalf("Replace: %v", err)
	}
	got := s.Snapshot()
	got.Conversations[0].ID = "mutated"
	got.Videos[0].ID = "mutated"
	got.People[0].DID = "mutated"
	if again := s.Snapshot(); again.Conversations[0].ID != "c1" || again.Videos[0].ID != "v1" || again.People[0].DID != "did:plc:me" {
		t.Fatalf("Snapshot shares memory with the store: %+v", again)
	}
}

func TestMarkSeenIgnoresEmptyIDs(t *testing.T) {
	s := mustOpen(t, t.TempDir())
	if err := s.MarkSeen([]string{"", "v1", "v1"}); err != nil {
		t.Fatalf("MarkSeen: %v", err)
	}
	if s.Seen("") {
		t.Fatal("empty ID marked seen")
	}
	if !s.Seen("v1") {
		t.Fatal("v1 not marked seen")
	}
}

func TestAddVideoPersistsAndKeepsSeenState(t *testing.T) {
	dir := t.TempDir()
	s := mustOpen(t, dir)
	if err := s.Replace(sampleSnapshot()); err != nil {
		t.Fatalf("Replace: %v", err)
	}
	if err := s.MarkSeen([]string{"v1"}); err != nil {
		t.Fatalf("MarkSeen: %v", err)
	}

	added := Video{
		ID:             "v2",
		ConversationID: "c1",
		AuthorDID:      "did:plc:me",
		CreatedAt:      at(2026, time.January, 7, 8),
		DurationMs:     9000,
		AspectWidth:    1080,
		AspectHeight:   1920,
		MediaKind:      MediaKindLocal,
		LocalPath:      "/tmp/me.mov",
	}
	if err := s.AddVideo(added); err != nil {
		t.Fatalf("AddVideo: %v", err)
	}

	got := s.Snapshot()
	if len(got.Videos) != 2 {
		t.Fatalf("videos = %+v, want the cached one and the added one", got.Videos)
	}
	if last := got.Videos[1]; last.ID != "v2" || last.MediaKind != MediaKindLocal || last.LocalPath != "/tmp/me.mov" {
		t.Fatalf("added video = %+v", last)
	}
	if !s.Seen("v1") {
		t.Fatal("AddVideo dropped the seen state")
	}
	if s.Seen("v2") {
		t.Fatal("AddVideo invented seen state for the new video")
	}

	reopened := mustOpen(t, dir)
	again := reopened.Snapshot()
	if len(again.Videos) != 2 || again.Videos[1].ID != "v2" {
		t.Fatalf("reopened videos = %+v, want v2 persisted", again.Videos)
	}
	if !reopened.Seen("v1") {
		t.Fatal("seen state did not survive AddVideo")
	}
}

func TestAddVideoRejectsUnusableVideos(t *testing.T) {
	cases := map[string]Video{
		"no id":                {ConversationID: "c1", AuthorDID: "did:plc:me"},
		"unknown conversation": {ID: "v2", ConversationID: "missing", AuthorDID: "did:plc:me"},
		"duplicate id":         {ID: "v1", ConversationID: "c1", AuthorDID: "did:plc:me"},
	}
	for name, video := range cases {
		t.Run(name, func(t *testing.T) {
			s := mustOpen(t, t.TempDir())
			if err := s.Replace(sampleSnapshot()); err != nil {
				t.Fatalf("Replace: %v", err)
			}
			if err := s.AddVideo(video); err == nil {
				t.Fatalf("AddVideo accepted a video with %s", name)
			}
			if got := s.Snapshot(); len(got.Videos) != 1 || got.Videos[0].ID != "v1" {
				t.Fatalf("rejected video changed the cache: %+v", got.Videos)
			}
		})
	}
}

func TestSeenIDsAndMergeSeen(t *testing.T) {
	s := mustOpen(t, t.TempDir())
	if err := s.MergeSeen([]string{"v3", "", "v1", "v3"}); err != nil {
		t.Fatalf("MergeSeen: %v", err)
	}
	if err := s.MergeSeen([]string{"v2", "v1"}); err != nil {
		t.Fatalf("MergeSeen second: %v", err)
	}
	got := s.SeenIDs()
	want := []string{"v1", "v2", "v3"}
	if len(got) != len(want) {
		t.Fatalf("SeenIDs = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("SeenIDs = %v, want %v", got, want)
		}
	}
	if !s.Seen("v2") {
		t.Fatal("Seen(v2) = false")
	}
	// MergeSeen keeps seen state across a snapshot replacement.
	if err := s.Replace(sampleSnapshot()); err != nil {
		t.Fatalf("Replace: %v", err)
	}
	if got := s.SeenIDs(); len(got) != 3 {
		t.Fatalf("SeenIDs after Replace = %v", got)
	}
}

func TestUpsertUpdateAndRemoveConversation(t *testing.T) {
	dir := t.TempDir()
	s := mustOpen(t, dir)

	conv := Conversation{
		ID:         "at://did:plc:me/space/app.sippy.temp.conversation/tid1",
		Kind:       waffle.KindDirect,
		OwnerDID:   "did:plc:me",
		MemberDIDs: []string{"did:plc:me", "did:plc:bob"},
		Since:      at(2026, time.January, 7, 10),
	}
	if err := s.UpsertConversation("did:plc:me", conv,
		Person{DID: "did:plc:me"},
		Person{DID: "did:plc:bob", Handle: "bob.test", DisplayName: "Bob"},
	); err != nil {
		t.Fatalf("UpsertConversation: %v", err)
	}
	got := s.Snapshot()
	if got.ViewerDID != "did:plc:me" {
		t.Fatalf("ViewerDID = %q, want did:plc:me", got.ViewerDID)
	}
	if len(got.Conversations) != 1 || got.Conversations[0].ID != conv.ID {
		t.Fatalf("conversations = %+v", got.Conversations)
	}
	if len(got.People) != 2 {
		t.Fatalf("people = %+v", got.People)
	}

	// Re-upserting replaces the conversation without duplicating and preserves hydrated person fields.
	conv.Days = []time.Weekday{time.Monday, time.Friday}
	if err := s.UpsertConversation("did:plc:me", conv, Person{DID: "did:plc:bob"}); err != nil {
		t.Fatalf("UpsertConversation second: %v", err)
	}
	got = s.Snapshot()
	if len(got.Conversations) != 1 || len(got.Conversations[0].Days) != 2 {
		t.Fatalf("updated conversation = %+v", got.Conversations)
	}
	for _, p := range got.People {
		if p.DID == "did:plc:bob" && (p.DisplayName != "Bob" || p.Handle != "bob.test") {
			t.Fatalf("UpsertConversation clobbered hydrated person: %+v", p)
		}
	}

	// UpdateConversation mutates in place and persists.
	if err := s.UpdateConversation(conv.ID, func(c *Conversation) bool {
		c.Title = "Updated"
		return true
	}); err != nil {
		t.Fatalf("UpdateConversation: %v", err)
	}
	if got := s.Snapshot(); got.Conversations[0].Title != "Updated" {
		t.Fatalf("title after UpdateConversation = %q", got.Conversations[0].Title)
	}

	// Add a video and mark seen, then remove conversation: video is gone, seen survives.
	if err := s.AddVideo(Video{
		ID: "v-dm-1", ConversationID: conv.ID, AuthorDID: "did:plc:bob",
		CreatedAt: at(2026, time.January, 7, 11), MediaKind: "encrypted",
	}); err != nil {
		t.Fatalf("AddVideo: %v", err)
	}
	if err := s.MarkSeen([]string{"v-dm-1"}); err != nil {
		t.Fatalf("MarkSeen: %v", err)
	}
	if err := s.RemoveConversation(conv.ID); err != nil {
		t.Fatalf("RemoveConversation: %v", err)
	}
	reopened := mustOpen(t, dir)
	after := reopened.Snapshot()
	if len(after.Conversations) != 0 || len(after.Videos) != 0 {
		t.Fatalf("after RemoveConversation = %+v", after)
	}
	if !reopened.Seen("v-dm-1") {
		t.Fatal("RemoveConversation dropped seen state")
	}
}

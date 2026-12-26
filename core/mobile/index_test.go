package mobile

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"tangled.org/agbocsardi.com/sippy/core/store"
	"tangled.org/agbocsardi.com/sippy/core/waffle"
)

var indexNow = time.Date(2026, time.January, 7, 12, 0, 0, 0, time.UTC)

func indexSnapshot() store.Snapshot {
	return store.Snapshot{
		Version:   store.SnapshotVersion,
		ViewerDID: "did:plc:me",
		Conversations: []store.Conversation{
			{ID: "c-anna", Kind: waffle.KindDirect, OwnerDID: "did:plc:me",
				MemberDIDs: []string{"did:plc:me", "did:plc:anna"}},
		},
		Videos: []store.Video{
			{ID: "v-anna-1", ConversationID: "c-anna", AuthorDID: "did:plc:anna",
				CreatedAt: indexNow, DurationMs: 8000, MediaKind: waffle.MediaKindPlain,
				VideoCID: "bafkrei-anna"},
		},
	}
}

func indexClient(t *testing.T) *WaffleClient {
	t.Helper()
	c, err := OpenWaffleClient(t.TempDir())
	if err != nil {
		t.Fatalf("OpenWaffleClient: %v", err)
	}
	data, err := json.Marshal(indexSnapshot())
	if err != nil {
		t.Fatalf("marshal snapshot: %v", err)
	}
	if err := c.ImportSnapshot(data); err != nil {
		t.Fatalf("ImportSnapshot: %v", err)
	}
	return c
}

func TestReuseSnapshotIndex(t *testing.T) {
	c := indexClient(t)
	first := c.snapshotView()
	if err := c.store.MarkSeen([]string{"v-anna-1"}); err != nil {
		t.Fatal(err)
	}
	if c.snapshotView() != first || !c.Waffle("v-anna-1").Seen {
		t.Fatal("seen state should update without rebuilding the index")
	}
	if err := c.store.AddVideo(store.Video{ID: "added", ConversationID: "c-anna"}); err != nil {
		t.Fatal(err)
	}
	second := c.snapshotView()
	if second == first || c.Waffle("added") == nil {
		t.Fatal("missing added video")
	}
	if err := c.store.Replace(indexSnapshot()); err != nil {
		t.Fatal(err)
	}
	if c.snapshotView() == second || c.Waffle("added") != nil {
		t.Fatal("stale index after replacement")
	}
}

func BenchmarkMobileRead(b *testing.B) {
	c, err := OpenWaffleClient(b.TempDir())
	if err != nil {
		b.Fatal(err)
	}
	s := indexSnapshot()
	s.Conversations = nil
	s.Videos = nil
	for i := range 50 {
		id := fmt.Sprint(i)
		s.Conversations = append(s.Conversations, store.Conversation{ID: id, MemberDIDs: []string{s.ViewerDID, "did:plc:anna"}})
		for j := range 40 {
			s.Videos = append(s.Videos, store.Video{ID: fmt.Sprintf("%d-%d", i, j), ConversationID: id, AuthorDID: "did:plc:anna", CreatedAt: indexNow})
		}
	}
	if err := c.store.Replace(s); err != nil {
		b.Fatal(err)
	}
	c.Conversations()
	b.ReportAllocs()
	for b.Loop() {
		c.Conversations()
		for range 50 {
			c.Person("did:plc:anna")
		}
		if _, err := c.Conversation("1", indexNow.UnixMilli(), "UTC"); err != nil {
			b.Fatal(err)
		}
	}
}

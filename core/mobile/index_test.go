package mobile

import (
	"fmt"
	"testing"

	"github.com/agbocsardi/waffle-app/core/store"
)

func TestReuseSnapshotIndex(t *testing.T) {
	c := clientWithSnapshot(t)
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
	if err := c.store.Replace(sampleSnapshot()); err != nil {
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
	s := sampleSnapshot()
	s.Conversations = nil
	s.Videos = nil
	for i := range 50 {
		id := fmt.Sprint(i)
		s.Conversations = append(s.Conversations, store.Conversation{ID: id, MemberDIDs: []string{s.ViewerDID, "did:plc:anna"}})
		for j := range 40 {
			s.Videos = append(s.Videos, store.Video{ID: fmt.Sprintf("%d-%d", i, j), ConversationID: id, AuthorDID: "did:plc:anna", CreatedAt: now})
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
		if _, err := c.Conversation("1", now.UnixMilli(), "UTC"); err != nil {
			b.Fatal(err)
		}
	}
}

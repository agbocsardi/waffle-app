package waffle

import (
	"reflect"
	"testing"
	"time"
)

var feedBase = time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)

var feedMembers = []string{"did:plc:alice", "did:plc:bob", "did:plc:carol"}

// feedIDs lists the IDs of a feed in order, with a "!" suffix on entries that
// are not published yet.
func feedIDs(entries []FeedEntry) []string {
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		id := e.ID
		if !e.Published {
			id += "!"
		}
		out = append(out, id)
	}
	return out
}

func TestMergeFeedPrefersPublished(t *testing.T) {
	// The upload job "3pending" publishes under the same record key, so the
	// stale job must not show up next to its record.
	pending := []PendingUpload{{ID: "3pending", AuthorDID: "did:plc:alice", CreatedAt: feedBase.Add(time.Hour)}}
	published := []Video{{ID: "vid-1", AuthorDID: "did:plc:alice", RKey: "3pending", CreatedAt: feedBase.Add(2 * time.Hour)}}

	got := MergeFeed(published, pending, feedMembers)
	if want := []string{"vid-1"}; !reflect.DeepEqual(feedIDs(got), want) {
		t.Fatalf("feed = %v, want %v", feedIDs(got), want)
	}
	if !got[0].Published {
		t.Fatalf("published record marked unpublished: %+v", got[0])
	}

	// A pending upload of another author under the same record key survives.
	other := []PendingUpload{{ID: "3pending", AuthorDID: "did:plc:bob", CreatedAt: feedBase}}
	got = MergeFeed(published, other, feedMembers)
	if want := []string{"vid-1", "3pending!"}; !reflect.DeepEqual(feedIDs(got), want) {
		t.Fatalf("feed = %v, want %v", feedIDs(got), want)
	}
}

func TestMergeFeedOrder(t *testing.T) {
	published := []Video{
		{ID: "b", AuthorDID: "did:plc:alice", RKey: "r1", CreatedAt: feedBase},
		{ID: "c", AuthorDID: "did:plc:bob", RKey: "r2", CreatedAt: feedBase.Add(2 * time.Hour)},
		{ID: "a", AuthorDID: "did:plc:carol", RKey: "r3", CreatedAt: feedBase},
	}
	pending := []PendingUpload{
		{ID: "job1", AuthorDID: "did:plc:alice", CreatedAt: feedBase.Add(time.Hour)},
		{ID: "job2", AuthorDID: "did:plc:bob", CreatedAt: feedBase.Add(2 * time.Hour)},
	}

	// Newest first; equal times fall back to ID descending, so "job2" beats
	// "c" and "b" beats "a".
	got := MergeFeed(published, pending, feedMembers)
	if want := []string{"job2!", "c", "job1!", "b", "a"}; !reflect.DeepEqual(feedIDs(got), want) {
		t.Fatalf("feed = %v, want %v", feedIDs(got), want)
	}

	// Nothing to merge still yields an empty, non-nil feed.
	if got := MergeFeed(nil, nil, nil); got == nil || len(got) != 0 {
		t.Fatalf("empty feed = %#v, want empty non-nil slice", got)
	}
}

func TestMergeFeedHidesFormerMembers(t *testing.T) {
	published := []Video{
		{ID: "v1", AuthorDID: "did:plc:alice", RKey: "r1", CreatedAt: feedBase},
		{ID: "v2", AuthorDID: "did:plc:mallory", RKey: "r2", CreatedAt: feedBase.Add(time.Hour)},
	}
	pending := []PendingUpload{{ID: "job", AuthorDID: "did:plc:mallory", CreatedAt: feedBase.Add(2 * time.Hour)}}

	got := MergeFeed(published, pending, feedMembers)
	if want := []string{"v1"}; !reflect.DeepEqual(feedIDs(got), want) {
		t.Fatalf("feed = %v, want %v", feedIDs(got), want)
	}
}

func TestUnreadCount(t *testing.T) {
	members := []string{"did:plc:alice", "did:plc:bob", "did:plc:carol"}
	videos := []Video{
		{ID: "v1", AuthorDID: "did:plc:bob", CreatedAt: feedBase.Add(time.Hour)},
		{ID: "v2", AuthorDID: "did:plc:alice", CreatedAt: feedBase.Add(2 * time.Hour)},   // own upload
		{ID: "v3", AuthorDID: "did:plc:carol", CreatedAt: feedBase.Add(3 * time.Hour)},   // member
		{ID: "v4", AuthorDID: "did:plc:mallory", CreatedAt: feedBase.Add(4 * time.Hour)}, // not a member
	}

	// Never seen: every other member's upload counts.
	if got := UnreadCount(videos, members, "did:plc:alice", nil); got != 2 {
		t.Fatalf("unread = %d, want 2", got)
	}

	// Seen before bob's and carol's uploads: only carol's is newer.
	seen := feedBase.Add(90 * time.Minute)
	if got := UnreadCount(videos, members, "did:plc:alice", &seen); got != 1 {
		t.Fatalf("unread after partial seen = %d, want 1", got)
	}

	// Seen after everything: nothing new.
	seen = feedBase.Add(5 * time.Hour)
	if got := UnreadCount(videos, members, "did:plc:alice", &seen); got != 0 {
		t.Fatalf("unread after full seen = %d, want 0", got)
	}

	// A video created in the same second as last-seen is not new: the web
	// prototype compared timestamps at one-second resolution.
	seen = feedBase.Add(time.Hour)
	fresh := []Video{{ID: "v5", AuthorDID: "did:plc:bob", CreatedAt: seen.Add(500 * time.Millisecond)}}
	if got := UnreadCount(fresh, members, "did:plc:alice", &seen); got != 0 {
		t.Fatalf("unread in same second = %d, want 0", got)
	}
	after := []Video{{ID: "v6", AuthorDID: "did:plc:bob", CreatedAt: seen.Add(time.Second)}}
	if got := UnreadCount(after, members, "did:plc:alice", &seen); got != 1 {
		t.Fatalf("unread in next second = %d, want 1", got)
	}

	// An author who left the conversation no longer makes videos unread.
	seen = feedBase
	if got := UnreadCount(videos, []string{"did:plc:alice", "did:plc:bob"}, "did:plc:alice", &seen); got != 1 {
		t.Fatalf("unread after author removal = %d, want 1", got)
	}

	// A viewer outside memberDIDs counts every member's upload; whether they
	// may see the conversation at all is decided by membership, not here.
	if got := UnreadCount(videos, members, "did:plc:nobody", nil); got != 3 {
		t.Fatalf("unread for non-member = %d, want 3", got)
	}
}

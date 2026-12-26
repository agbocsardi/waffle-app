package apitest

import (
	"encoding/json"
	"strings"
	. "tangled.org/agbocsardi.com/sippy/core/mobile"
	"testing"
	"time"

	"tangled.org/agbocsardi.com/sippy/core/store"
	"tangled.org/agbocsardi.com/sippy/core/waffle"
)

// now is a Wednesday at noon UTC, which is also noon in London in January.
var now = time.Date(2026, time.January, 7, 12, 0, 0, 0, time.UTC)

func at(y int, m time.Month, d, h int) time.Time {
	return time.Date(y, m, d, h, 0, 0, 0, time.UTC)
}

func sampleSnapshot() store.Snapshot {
	return store.Snapshot{
		Version:   store.SnapshotVersion,
		ViewerDID: "did:plc:me",
		People: []store.Person{
			{DID: "did:plc:me", Handle: "me.test", DisplayName: "Me", TimeZone: "Europe/London"},
			{DID: "did:plc:anna", Handle: "anna.test", DisplayName: "Anna", TimeZone: "Asia/Hong_Kong"},
			{DID: "did:plc:leo", Handle: "leo.test", DisplayName: "Leo", TimeZone: "Europe/London"},
			{DID: "did:plc:kat", Handle: "kat.test", DisplayName: "Kat", TimeZone: "Europe/London"},
			{DID: "did:plc:mum", Handle: "mum.test", DisplayName: "Mum", TimeZone: "Europe/London"},
			{DID: "did:plc:dad", Handle: "dad.test", DisplayName: "Dad", TimeZone: "Not/AZone"},
		},
		Conversations: []store.Conversation{
			{ID: "c-anna", Kind: waffle.KindDirect, OwnerDID: "did:plc:me",
				MemberDIDs: []string{"did:plc:me", "did:plc:anna"}, Days: nil, Since: at(2024, time.December, 1, 0)},
			{ID: "c-climb", Kind: waffle.KindGroup, Title: "Climbing crew", OwnerDID: "did:plc:me",
				MemberDIDs: []string{"did:plc:me", "did:plc:leo", "did:plc:kat"},
				Days:       []time.Weekday{time.Wednesday, time.Sunday}, Since: at(2025, time.October, 1, 0)},
			{ID: "c-mia", Kind: waffle.KindDirect, Title: "Mia", OwnerDID: "did:plc:me",
				MemberDIDs: []string{"did:plc:me", "did:plc:mia"}, Days: []time.Weekday{time.Wednesday}},
			{ID: "c-parents", Kind: waffle.KindGroup, OwnerDID: "did:plc:me",
				MemberDIDs: []string{"did:plc:me", "did:plc:mum", "did:plc:dad"},
				Days:       []time.Weekday{time.Wednesday}},
			// A 1:1 whose peer is not in the snapshot: named like an untitled group.
			{ID: "c-mystery", Kind: waffle.KindDirect, OwnerDID: "did:plc:me",
				MemberDIDs: []string{"did:plc:me", "did:plc:unknown"}, Days: []time.Weekday{time.Thursday}},
		},
		Videos: []store.Video{
			{ID: "v-anna-1", ConversationID: "c-anna", AuthorDID: "did:plc:anna",
				CreatedAt: at(2026, time.January, 7, 8), DurationMs: 8000, MediaKind: waffle.MediaKindPlain,
				VideoCID: "bafkrei-anna", LocalPath: "/tmp/anna.mp4"},
			{ID: "v-anna-old", ConversationID: "c-anna", AuthorDID: "did:plc:anna",
				CreatedAt: at(2025, time.December, 31, 10), DurationMs: 7000, MediaKind: waffle.MediaKindPlain},
			{ID: "v-leo-1", ConversationID: "c-climb", AuthorDID: "did:plc:leo",
				CreatedAt: at(2026, time.January, 7, 9), DurationMs: 11000, MediaKind: waffle.MediaKindPlain},
			{ID: "v-kat-1", ConversationID: "c-climb", AuthorDID: "did:plc:kat",
				CreatedAt: at(2026, time.January, 7, 2), DurationMs: 6000, MediaKind: waffle.MediaKindPlain},
			{ID: "v-kat-2", ConversationID: "c-climb", AuthorDID: "did:plc:kat",
				CreatedAt: at(2026, time.January, 7, 10), DurationMs: 5000, MediaKind: waffle.MediaKindPlain},
			{ID: "v-climb-prev", ConversationID: "c-climb", AuthorDID: "did:plc:leo",
				CreatedAt: at(2026, time.January, 5, 10), DurationMs: 9000, MediaKind: waffle.MediaKindPlain},
			{ID: "v-climb-sun", ConversationID: "c-climb", AuthorDID: "did:plc:kat",
				CreatedAt: at(2026, time.January, 4, 10), DurationMs: 9000, MediaKind: waffle.MediaKindPlain},
			{ID: "v-me-parents", ConversationID: "c-parents", AuthorDID: "did:plc:me",
				CreatedAt: at(2026, time.January, 7, 8), DurationMs: 9000, MediaKind: waffle.MediaKindPlain},
			{ID: "v-mum-parents", ConversationID: "c-parents", AuthorDID: "did:plc:mum",
				CreatedAt: at(2026, time.January, 7, 9), DurationMs: 9000, MediaKind: waffle.MediaKindPlain},
			{ID: "v-ghost", ConversationID: "c-climb", AuthorDID: "did:plc:ghost",
				CreatedAt: at(2026, time.January, 7, 11), DurationMs: 9000, MediaKind: waffle.MediaKindPlain},
		},
	}
}

func clientWithSnapshot(t *testing.T) *WaffleClient {
	t.Helper()
	c, err := OpenWaffleClient(t.TempDir())
	if err != nil {
		t.Fatalf("OpenWaffleClient: %v", err)
	}
	data, err := json.Marshal(sampleSnapshot())
	if err != nil {
		t.Fatalf("marshal snapshot: %v", err)
	}
	if err := c.ImportSnapshot(data); err != nil {
		t.Fatalf("ImportSnapshot: %v", err)
	}
	if err := c.MarkSeen(listOf("v-anna-old", "v-kat-1", "v-climb-prev", "v-climb-sun", "v-me-parents")); err != nil {
		t.Fatalf("MarkSeen: %v", err)
	}
	return c
}

func listOf(ids ...string) *StringList {
	list := NewStringList()
	for _, id := range ids {
		list.Add(id)
	}
	return list
}

func ids(list *WaffleList) []string {
	out := make([]string, 0, list.Len())
	for i := 0; i < list.Len(); i++ {
		out = append(out, list.Get(i).ID)
	}
	return out
}

func conversationIDs(list *ConversationList) []string {
	out := make([]string, 0, list.Len())
	for i := 0; i < list.Len(); i++ {
		out = append(out, list.Get(i).ID)
	}
	return out
}

func equalIDs(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

func TestOpenWaffleClientRejectsEmptyCacheDir(t *testing.T) {
	if _, err := OpenWaffleClient(""); err == nil {
		t.Fatal("OpenWaffleClient accepted an empty cache directory")
	}
}

func TestImportSnapshotRejectsBadJSON(t *testing.T) {
	c, err := OpenWaffleClient(t.TempDir())
	if err != nil {
		t.Fatalf("OpenWaffleClient: %v", err)
	}
	if err := c.ImportSnapshot([]byte("not json")); err == nil {
		t.Fatal("ImportSnapshot accepted malformed JSON")
	}
}

func TestToday(t *testing.T) {
	c := clientWithSnapshot(t)
	view, err := c.Today(now.UnixMilli(), "Europe/London")
	if err != nil {
		t.Fatalf("Today: %v", err)
	}

	wantNew := []string{"v-kat-2", "v-mum-parents", "v-leo-1", "v-anna-1"}
	if got := ids(view.New); !equalIDs(got, wantNew) {
		t.Fatalf("New = %v, want %v", got, wantNew)
	}
	if view.Quiet {
		t.Fatal("Quiet = true on a day with new waffles and pending turns")
	}

	wantTurns := []string{"c-anna", "c-climb", "c-mia"}
	gotTurns := make([]string, 0, view.YourTurn.Len())
	for i := 0; i < view.YourTurn.Len(); i++ {
		gotTurns = append(gotTurns, view.YourTurn.Get(i).Conversation.ID)
	}
	if !equalIDs(gotTurns, wantTurns) {
		t.Fatalf("YourTurn = %v, want %v", gotTurns, wantTurns)
	}

	for i := 0; i < view.YourTurn.Len(); i++ {
		turn := view.YourTurn.Get(i)
		switch turn.Conversation.ID {
		case "c-anna":
			if !turn.PeerSent || turn.SentCount != 1 || turn.Total != 2 {
				t.Fatalf("c-anna turn = %+v, want peer sent 1/2", turn)
			}
		case "c-climb":
			if turn.PeerSent || turn.SentCount != 2 || turn.Total != 3 {
				t.Fatalf("c-climb turn = %+v, want 2/3 and no single peer", turn)
			}
		case "c-mia":
			if turn.PeerSent || turn.SentCount != 0 || turn.Total != 2 {
				t.Fatalf("c-mia turn = %+v, want 0/2", turn)
			}
		}
	}

	if view.NextDueMs != 0 {
		t.Fatalf("NextDueMs = %d, want 0 while Today has content", view.NextDueMs)
	}
	if view.NextDue.Len() != 0 {
		t.Fatalf("NextDue = %v, want empty", conversationIDs(view.NextDue))
	}

	wantRecent := []string{"v-kat-2", "v-mum-parents", "v-leo-1", "v-anna-1", "v-kat-1", "v-climb-prev", "v-climb-sun", "v-anna-old"}
	if got := ids(view.Recent); !equalIDs(got, wantRecent) {
		t.Fatalf("Recent = %v, want %v", got, wantRecent)
	}
	for i := 0; i < view.Recent.Len(); i++ {
		if view.Recent.Get(i).AuthorDID == "did:plc:me" {
			t.Fatalf("Recent includes the viewer's own waffle: %+v", view.Recent.Get(i))
		}
	}
}

func TestTodayQuietDayNextDue(t *testing.T) {
	snap := store.Snapshot{
		Version:   store.SnapshotVersion,
		ViewerDID: "did:plc:me",
		People: []store.Person{
			{DID: "did:plc:me", Handle: "me.test", TimeZone: "Europe/London"},
			{DID: "did:plc:anna", Handle: "anna.test", TimeZone: "Europe/London"},
		},
		Conversations: []store.Conversation{
			{ID: "c-anna", Kind: waffle.KindDirect, MemberDIDs: []string{"did:plc:me", "did:plc:anna"},
				Days: []time.Weekday{time.Wednesday}},
			{ID: "c-friday", Kind: waffle.KindGroup, Title: "Friday crew",
				MemberDIDs: []string{"did:plc:me", "did:plc:anna"}, Days: []time.Weekday{time.Friday}},
		},
		Videos: []store.Video{
			{ID: "v-me", ConversationID: "c-anna", AuthorDID: "did:plc:me", CreatedAt: at(2026, time.January, 7, 8)},
			{ID: "v-anna-old", ConversationID: "c-anna", AuthorDID: "did:plc:anna", CreatedAt: at(2025, time.December, 31, 10)},
		},
	}

	c, err := OpenWaffleClient(t.TempDir())
	if err != nil {
		t.Fatalf("OpenWaffleClient: %v", err)
	}
	data, err := json.Marshal(snap)
	if err != nil {
		t.Fatalf("marshal snapshot: %v", err)
	}
	if err := c.ImportSnapshot(data); err != nil {
		t.Fatalf("ImportSnapshot: %v", err)
	}

	view, err := c.Today(now.UnixMilli(), "Europe/London")
	if err != nil {
		t.Fatalf("Today: %v", err)
	}
	if view.New.Len() != 0 {
		t.Fatalf("New = %v, want empty", ids(view.New))
	}
	if view.YourTurn.Len() != 0 {
		t.Fatalf("YourTurn = %d turns, want empty", view.YourTurn.Len())
	}
	if !view.Quiet {
		t.Fatal("Quiet = false on a quiet day")
	}
	if want := at(2026, time.January, 9, 0).UnixMilli(); view.NextDueMs != want {
		t.Fatalf("NextDueMs = %d, want %d (Friday midnight)", view.NextDueMs, want)
	}
	if got := conversationIDs(view.NextDue); !equalIDs(got, []string{"c-friday"}) {
		t.Fatalf("NextDue = %v, want [c-friday]", got)
	}
	// The quiet-day "last week" row still has the older waffle.
	if got := ids(view.Recent); !equalIDs(got, []string{"v-anna-old"}) {
		t.Fatalf("Recent = %v, want [v-anna-old]", got)
	}
}

func TestTodayHonoursViewerTimeZone(t *testing.T) {
	c := clientWithSnapshot(t)

	// At 12:00 UTC Kiritimati (UTC+14) is already Thursday, so Wednesday's
	// conversations are not due but the Thursday one is.
	view, err := c.Today(now.UnixMilli(), "Pacific/Kiritimati")
	if err != nil {
		t.Fatalf("Today: %v", err)
	}
	due := make(map[string]bool, view.YourTurn.Len())
	for i := 0; i < view.YourTurn.Len(); i++ {
		due[view.YourTurn.Get(i).Conversation.ID] = true
	}
	for _, id := range []string{"c-anna", "c-climb", "c-mia", "c-parents"} {
		if due[id] {
			t.Fatalf("%s is due on Wednesday in a Thursday time zone", id)
		}
	}
	if !due["c-mystery"] {
		t.Fatal("c-mystery is not due on Thursday in a Thursday time zone")
	}
}

func TestTodayBadTimeZone(t *testing.T) {
	c := clientWithSnapshot(t)
	if _, err := c.Today(now.UnixMilli(), "Not/AZone"); err == nil {
		t.Fatal("Today accepted an invalid time zone")
	}
	if _, err := c.Conversation("c-anna", now.UnixMilli(), "Not/AZone"); err == nil {
		t.Fatal("Conversation accepted an invalid time zone")
	}
	if _, err := c.Unseen("c-anna", now.UnixMilli(), "Not/AZone"); err == nil {
		t.Fatal("Unseen accepted an invalid time zone")
	}
}

func TestConversations(t *testing.T) {
	c := clientWithSnapshot(t)
	list := c.Conversations()
	if got, want := conversationIDs(list), []string{"c-anna", "c-climb", "c-mia", "c-parents", "c-mystery"}; !equalIDs(got, want) {
		t.Fatalf("Conversations = %v, want %v", got, want)
	}

	climb := list.Get(1)
	if climb.Kind != string(waffle.KindGroup) {
		t.Fatalf("Kind = %q, want group", climb.Kind)
	}
	if climb.DisplayName != "Climbing crew" {
		t.Fatalf("DisplayName = %q, want Climbing crew", climb.DisplayName)
	}
	if climb.OwnerDID != "did:plc:me" {
		t.Fatalf("OwnerDID = %q", climb.OwnerDID)
	}
	if climb.Members.Len() != 2 {
		t.Fatalf("Members = %d, want 2 (viewer excluded)", climb.Members.Len())
	}
	for i := 0; i < climb.Members.Len(); i++ {
		if climb.Members.Get(i).DID == "did:plc:me" {
			t.Fatal("Members includes the viewer")
		}
	}
	// Wednesday and Sunday: bit 3 and bit 0.
	if want := int64(1<<3 | 1<<0); climb.DaysMask != want {
		t.Fatalf("DaysMask = %d, want %d", climb.DaysMask, want)
	}
	if want := at(2025, time.October, 1, 0).UnixMilli(); climb.SinceMs != want {
		t.Fatalf("SinceMs = %d, want %d", climb.SinceMs, want)
	}
	if climb.Latest == nil || climb.Latest.ID != "v-kat-2" {
		t.Fatalf("Latest = %+v, want v-kat-2", climb.Latest)
	}

	// A conversation with no days is due on the default weekday, Wednesday.
	if anna := list.Get(0); anna.DaysMask != 1<<3 {
		t.Fatalf("c-anna DaysMask = %d, want Wednesday", anna.DaysMask)
	}
}

func TestConversationDisplayNames(t *testing.T) {
	c := clientWithSnapshot(t)
	cases := map[string]string{
		"c-anna":    "Anna",
		"c-climb":   "Climbing crew",
		"c-parents": "Untitled group",
		"c-mystery": "Untitled group",
	}
	for id, want := range cases {
		detail, err := c.Conversation(id, now.UnixMilli(), "Europe/London")
		if err != nil {
			t.Fatalf("Conversation(%q): %v", id, err)
		}
		if got := detail.Conversation.DisplayName; got != want {
			t.Fatalf("%s DisplayName = %q, want %q", id, got, want)
		}
	}
}

func TestConversationRoundsAndMyTurn(t *testing.T) {
	c := clientWithSnapshot(t)
	detail, err := c.Conversation("c-climb", now.UnixMilli(), "Europe/London")
	if err != nil {
		t.Fatalf("Conversation: %v", err)
	}

	if detail.Rounds.Len() != 2 {
		t.Fatalf("Rounds = %d, want 2 (current and last Sunday's)", detail.Rounds.Len())
	}
	current := detail.Rounds.Get(0)
	if !current.Current {
		t.Fatal("first round is not marked current")
	}
	if want := at(2026, time.January, 7, 0).UnixMilli(); current.StartMs != want {
		t.Fatalf("current StartMs = %d, want %d", current.StartMs, want)
	}
	if got, want := ids(current.Waffles), []string{"v-kat-2", "v-leo-1", "v-kat-1"}; !equalIDs(got, want) {
		t.Fatalf("current round = %v, want %v", got, want)
	}
	if !current.MyTurnPending {
		t.Fatal("MyTurnPending = false while the viewer has not posted and it is due today")
	}

	previous := detail.Rounds.Get(1)
	if previous.Current {
		t.Fatal("second round is marked current")
	}
	if want := at(2026, time.January, 4, 0).UnixMilli(); previous.StartMs != want {
		t.Fatalf("previous StartMs = %d, want %d", previous.StartMs, want)
	}
	if previous.MyTurnPending {
		t.Fatal("MyTurnPending is set on a past round")
	}
	// The departed member's video is not in the feed.
	if got, want := ids(previous.Waffles), []string{"v-climb-prev", "v-climb-sun"}; !equalIDs(got, want) {
		t.Fatalf("previous round = %v, want %v", got, want)
	}

	// The viewer already posted in c-parents, so it is not their turn.
	parents, err := c.Conversation("c-parents", now.UnixMilli(), "Europe/London")
	if err != nil {
		t.Fatalf("Conversation(c-parents): %v", err)
	}
	if parents.Rounds.Get(0).MyTurnPending {
		t.Fatal("MyTurnPending = true although the viewer posted this round")
	}
}

func TestConversationUnknown(t *testing.T) {
	c := clientWithSnapshot(t)
	if _, err := c.Conversation("nope", now.UnixMilli(), "Europe/London"); err == nil {
		t.Fatal("Conversation accepted an unknown id")
	}
}

func TestUnseenOrder(t *testing.T) {
	c := clientWithSnapshot(t)
	list, err := c.Unseen("c-climb", now.UnixMilli(), "Europe/London")
	if err != nil {
		t.Fatalf("Unseen: %v", err)
	}
	// Others' unseen in the current round, oldest first: play order.
	if got, want := ids(list), []string{"v-leo-1", "v-kat-2"}; !equalIDs(got, want) {
		t.Fatalf("Unseen = %v, want %v", got, want)
	}
	for i := 0; i < list.Len(); i++ {
		if list.Get(i).AuthorDID == "did:plc:me" {
			t.Fatalf("Unseen includes the viewer's own waffle: %+v", list.Get(i))
		}
	}
}

func TestUnseenSkipsPastRounds(t *testing.T) {
	c, err := OpenWaffleClient(t.TempDir())
	if err != nil {
		t.Fatalf("OpenWaffleClient: %v", err)
	}
	data, err := json.Marshal(sampleSnapshot())
	if err != nil {
		t.Fatalf("marshal snapshot: %v", err)
	}
	if err := c.ImportSnapshot(data); err != nil {
		t.Fatalf("ImportSnapshot: %v", err)
	}

	list, err := c.Unseen("c-anna", now.UnixMilli(), "Europe/London")
	if err != nil {
		t.Fatalf("Unseen: %v", err)
	}
	// v-anna-old is unseen too, but it is last round, so it is not for playing now.
	if got, want := ids(list), []string{"v-anna-1"}; !equalIDs(got, want) {
		t.Fatalf("Unseen = %v, want %v", got, want)
	}
}

func TestMarkSeenHidesFromNew(t *testing.T) {
	c := clientWithSnapshot(t)
	if err := c.MarkSeen(listOf("v-kat-2")); err != nil {
		t.Fatalf("MarkSeen: %v", err)
	}
	view, err := c.Today(now.UnixMilli(), "Europe/London")
	if err != nil {
		t.Fatalf("Today: %v", err)
	}
	for _, id := range ids(view.New) {
		if id == "v-kat-2" {
			t.Fatal("a seen waffle is still in New")
		}
	}
	if view.New.Get(0).Seen {
		t.Fatal("New carries a seen flag on its first waffle")
	}
}

func TestPerson(t *testing.T) {
	c := clientWithSnapshot(t)
	person := c.Person("did:plc:anna")
	if person == nil {
		t.Fatal("Person returned nil for a known DID")
	}
	if person.Handle != "anna.test" || person.DisplayName != "Anna" || person.TimeZone != "Asia/Hong_Kong" {
		t.Fatalf("Person = %+v", person)
	}
	if c.Person("did:plc:nobody") != nil {
		t.Fatal("Person returned someone for an unknown DID")
	}
	// An unparseable zone is passed through verbatim.
	if dad := c.Person("did:plc:dad"); dad == nil || dad.TimeZone != "Not/AZone" {
		t.Fatalf("Person(dad) = %+v, want the zone kept as-is", dad)
	}
}

func TestWaffleFields(t *testing.T) {
	c := clientWithSnapshot(t)
	view, err := c.Today(now.UnixMilli(), "Europe/London")
	if err != nil {
		t.Fatalf("Today: %v", err)
	}
	anna := view.New.Get(3)
	if anna.ID != "v-anna-1" || anna.ConversationID != "c-anna" || anna.AuthorDID != "did:plc:anna" {
		t.Fatalf("waffle identity = %+v", anna)
	}
	if want := at(2026, time.January, 7, 8).UnixMilli(); anna.CreatedAtMs != want {
		t.Fatalf("CreatedAtMs = %d, want %d", anna.CreatedAtMs, want)
	}
	if anna.DurationMs != 8000 || anna.MediaKind != waffle.MediaKindPlain || anna.VideoCID != "bafkrei-anna" || anna.LocalPath != "/tmp/anna.mp4" {
		t.Fatalf("waffle media = %+v", anna)
	}
	if anna.Seen {
		t.Fatal("unseen waffle reports Seen")
	}
}

func TestViewsClampFutureCreatedAt(t *testing.T) {
	snap := sampleSnapshot()
	// A record created after now is treated as created at now by the day rules,
	// and the views report that same time instead of the raw untrusted one.
	snap.Videos = append(snap.Videos, store.Video{
		ID: "v-future", ConversationID: "c-anna", AuthorDID: "did:plc:anna",
		CreatedAt: at(2026, time.January, 7, 18), MediaKind: waffle.MediaKindPlain,
	})

	c, err := OpenWaffleClient(t.TempDir())
	if err != nil {
		t.Fatalf("OpenWaffleClient: %v", err)
	}
	data, err := json.Marshal(snap)
	if err != nil {
		t.Fatalf("marshal snapshot: %v", err)
	}
	if err := c.ImportSnapshot(data); err != nil {
		t.Fatalf("ImportSnapshot: %v", err)
	}

	view, err := c.Today(now.UnixMilli(), "Europe/London")
	if err != nil {
		t.Fatalf("Today: %v", err)
	}
	first := view.New.Get(0)
	if first.ID != "v-future" {
		t.Fatalf("New first = %q, want v-future", first.ID)
	}
	if first.CreatedAtMs != now.UnixMilli() {
		t.Fatalf("CreatedAtMs = %d, want now (%d)", first.CreatedAtMs, now.UnixMilli())
	}

	unseen, err := c.Unseen("c-anna", now.UnixMilli(), "Europe/London")
	if err != nil {
		t.Fatalf("Unseen: %v", err)
	}
	if got := ids(unseen); !equalIDs(got, []string{"v-anna-1", "v-future"}) {
		t.Fatalf("Unseen = %v, want both waffles", got)
	}
	if last := unseen.Get(1); last.CreatedAtMs != now.UnixMilli() {
		t.Fatalf("Unseen CreatedAtMs = %d, want now (%d)", last.CreatedAtMs, now.UnixMilli())
	}
}

// clientIn opens the cache in dir and loads the shared snapshot, so a test can
// reopen the same cache as the apps do across a launch.
func clientIn(t *testing.T, dir string) *WaffleClient {
	t.Helper()
	c, err := OpenWaffleClient(dir)
	if err != nil {
		t.Fatalf("OpenWaffleClient: %v", err)
	}
	data, err := json.Marshal(sampleSnapshot())
	if err != nil {
		t.Fatalf("marshal snapshot: %v", err)
	}
	if err := c.ImportSnapshot(data); err != nil {
		t.Fatalf("ImportSnapshot: %v", err)
	}
	return c
}

func TestWaffleLookup(t *testing.T) {
	c := clientWithSnapshot(t)

	w := c.Waffle("v-anna-1")
	if w == nil {
		t.Fatal("Waffle returned nil for a known ID")
	}
	if w.ID != "v-anna-1" || w.ConversationID != "c-anna" || w.AuthorDID != "did:plc:anna" {
		t.Fatalf("waffle identity = %+v", w)
	}
	if want := at(2026, time.January, 7, 8).UnixMilli(); w.CreatedAtMs != want {
		t.Fatalf("CreatedAtMs = %d, want %d", w.CreatedAtMs, want)
	}
	if w.DurationMs != 8000 || w.MediaKind != waffle.MediaKindPlain || w.LocalPath != "/tmp/anna.mp4" {
		t.Fatalf("waffle media = %+v", w)
	}
	if w.Seen {
		t.Fatal("Seen = true for a waffle the viewer has not watched")
	}
	if seen := c.Waffle("v-kat-1"); seen == nil || !seen.Seen {
		t.Fatalf("v-kat-1 = %+v, want a seen waffle", seen)
	}
	if c.Waffle("v-nope") != nil {
		t.Fatal("Waffle returned a waffle for an unknown ID")
	}
}

func TestWafflesInGivenOrder(t *testing.T) {
	c := clientWithSnapshot(t)

	list := c.Waffles(listOf("v-kat-2", "v-nope", "v-anna-1", "v-kat-1"))
	if got, want := ids(list), []string{"v-kat-2", "v-anna-1", "v-kat-1"}; !equalIDs(got, want) {
		t.Fatalf("Waffles = %v, want %v in the order given", got, want)
	}
	if !list.Get(2).Seen {
		t.Fatal("Waffles lost a seen flag")
	}
	if got := c.Waffles(nil).Len(); got != 0 {
		t.Fatalf("Waffles(nil) = %d, want an empty list", got)
	}
	// The player's playlist is what the apps ask for: Unseen's IDs, then Waffles.
	unseen, err := c.Unseen("c-climb", now.UnixMilli(), "Europe/London")
	if err != nil {
		t.Fatalf("Unseen: %v", err)
	}
	playlist := NewStringList()
	for i := 0; i < unseen.Len(); i++ {
		playlist.Add(unseen.Get(i).ID)
	}
	if got, want := ids(c.Waffles(playlist)), ids(unseen); !equalIDs(got, want) {
		t.Fatalf("Waffles(Unseen ids) = %v, want %v", got, want)
	}
}

func TestAddLocalWaffle(t *testing.T) {
	dir := t.TempDir()
	c := clientIn(t, dir)

	w, err := c.AddLocalWaffle("c-anna", "/tmp/mine.mov", now.UnixMilli(), 12000, 1080, 1920)
	if err != nil {
		t.Fatalf("AddLocalWaffle: %v", err)
	}
	if !strings.HasPrefix(w.ID, "local:") {
		t.Fatalf("ID = %q, want a local: prefix", w.ID)
	}
	if w.ConversationID != "c-anna" || w.AuthorDID != "did:plc:me" {
		t.Fatalf("waffle identity = %+v, want the viewer's own", w)
	}
	if w.CreatedAtMs != now.UnixMilli() {
		t.Fatalf("CreatedAtMs = %d, want %d", w.CreatedAtMs, now.UnixMilli())
	}
	if w.DurationMs != 12000 || w.AspectWidth != 1080 || w.AspectHeight != 1920 {
		t.Fatalf("waffle media = %+v", w)
	}
	if w.MediaKind != store.MediaKindLocal || w.LocalPath != "/tmp/mine.mov" {
		t.Fatalf("waffle media = %+v, want local media at the recorded path", w)
	}
	if !w.Seen {
		t.Fatal("Seen = false for the viewer's own recording")
	}

	// A second recording gets its own ID.
	second, err := c.AddLocalWaffle("c-anna", "/tmp/mine2.mov", now.UnixMilli(), 3000, 720, 1280)
	if err != nil {
		t.Fatalf("AddLocalWaffle: %v", err)
	}
	if second.ID == w.ID {
		t.Fatalf("both recordings got the ID %q", w.ID)
	}

	// It is in the cache across a launch, with everything it carried.
	reopened, err := OpenWaffleClient(dir)
	if err != nil {
		t.Fatalf("reopen cache: %v", err)
	}
	cached := reopened.Waffle(w.ID)
	if cached == nil {
		t.Fatalf("the recording did not survive reopening the cache")
	}
	if cached.MediaKind != store.MediaKindLocal || cached.LocalPath != "/tmp/mine.mov" || cached.DurationMs != 12000 {
		t.Fatalf("reopened recording = %+v", cached)
	}
	if reopened.Waffle(second.ID) == nil {
		t.Fatal("the second recording did not survive reopening the cache")
	}
}

func TestAddLocalWaffleClearsYourTurn(t *testing.T) {
	c := clientWithSnapshot(t)

	before, err := c.Conversation("c-climb", now.UnixMilli(), "Europe/London")
	if err != nil {
		t.Fatalf("Conversation: %v", err)
	}
	if !before.Rounds.Get(0).MyTurnPending {
		t.Fatal("MyTurnPending = false before the viewer recorded")
	}

	mine, err := c.AddLocalWaffle("c-climb", "/tmp/mine.mov", now.UnixMilli(), 12000, 1080, 1920)
	if err != nil {
		t.Fatalf("AddLocalWaffle: %v", err)
	}

	view, err := c.Today(now.UnixMilli(), "Europe/London")
	if err != nil {
		t.Fatalf("Today: %v", err)
	}
	for i := 0; i < view.YourTurn.Len(); i++ {
		if id := view.YourTurn.Get(i).Conversation.ID; id == "c-climb" {
			t.Fatal("c-climb is still in YourTurn after the viewer recorded")
		}
	}

	after, err := c.Conversation("c-climb", now.UnixMilli(), "Europe/London")
	if err != nil {
		t.Fatalf("Conversation: %v", err)
	}
	current := after.Rounds.Get(0)
	if current.MyTurnPending {
		t.Fatal("MyTurnPending = true after the viewer recorded")
	}
	if got := current.Waffles.Get(0); got.ID != mine.ID || got.AuthorDID != "did:plc:me" {
		t.Fatalf("current round first waffle = %+v, want the new recording", got)
	}
}

func TestAddLocalWaffleDropsUnusableMediaFields(t *testing.T) {
	cases := []struct {
		name                string
		durationMs          int64
		width, height       int64
		wantDuration        int64
		wantWidth, wantHigh int64
	}{
		{"no duration or aspect", 0, 0, 0, 0, 0, 0},
		{"negative duration", -5, 1080, 1920, 0, 1080, 1920},
		{"duration over a day", 24*60*60*1000 + 1, 1080, 1920, 0, 1080, 1920},
		{"longest sane duration", 24 * 60 * 60 * 1000, 1080, 1920, 24 * 60 * 60 * 1000, 1080, 1920},
		{"negative width", 8000, -1080, 1920, 8000, 0, 0},
		{"zero height", 8000, 1080, 0, 8000, 0, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			client := clientWithSnapshot(t)
			w, err := client.AddLocalWaffle("c-anna", "/tmp/mine.mov", now.UnixMilli(), c.durationMs, c.width, c.height)
			if err != nil {
				t.Fatalf("AddLocalWaffle: %v", err)
			}
			if w.DurationMs != c.wantDuration || w.AspectWidth != c.wantWidth || w.AspectHeight != c.wantHigh {
				t.Fatalf("media = %d ms %dx%d, want %d ms %dx%d",
					w.DurationMs, w.AspectWidth, w.AspectHeight,
					c.wantDuration, c.wantWidth, c.wantHigh)
			}
		})
	}
}

func TestAddLocalWaffleRejectsWhatItCannotStore(t *testing.T) {
	snap := sampleSnapshot()
	snap.Conversations = append(snap.Conversations, store.Conversation{
		ID: "c-other", Kind: waffle.KindGroup, Title: "Others",
		MemberDIDs: []string{"did:plc:leo", "did:plc:kat"},
		Days:       []time.Weekday{time.Wednesday},
	})
	c, err := OpenWaffleClient(t.TempDir())
	if err != nil {
		t.Fatalf("OpenWaffleClient: %v", err)
	}
	data, err := json.Marshal(snap)
	if err != nil {
		t.Fatalf("marshal snapshot: %v", err)
	}
	if err := c.ImportSnapshot(data); err != nil {
		t.Fatalf("ImportSnapshot: %v", err)
	}
	before := totalWaffles(t, c)

	cases := map[string]struct {
		conversationID string
		localPath      string
		createdAtMs    int64
	}{
		"unknown conversation": {"c-nope", "/tmp/mine.mov", now.UnixMilli()},
		"viewer not a member":  {"c-other", "/tmp/mine.mov", now.UnixMilli()},
		"empty path":           {"c-anna", "", now.UnixMilli()},
		"blank path":           {"c-anna", "   ", now.UnixMilli()},
		"zero createdAt":       {"c-anna", "/tmp/mine.mov", 0},
		"negative createdAt":   {"c-anna", "/tmp/mine.mov", -1},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := c.AddLocalWaffle(tc.conversationID, tc.localPath, tc.createdAtMs, 8000, 1080, 1920); err == nil {
				t.Fatalf("AddLocalWaffle accepted %s", name)
			}
			if got := totalWaffles(t, c); got != before {
				t.Fatalf("a rejected recording changed the cache: %d videos, want %d", got, before)
			}
		})
	}
}

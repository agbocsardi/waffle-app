package apitest

import (
	. "tangled.org/agbocsardi.com/sippy/core/mobile"
	"testing"
	"time"

	"tangled.org/agbocsardi.com/sippy/core/store"
)

const (
	demoViewerDID    = "did:plc:robin"
	demoViewerHandle = "robin.bsky.social"
)

func loadSample(t *testing.T, c *WaffleClient, nowMs int64) {
	t.Helper()
	if err := c.LoadSample(demoViewerDID, demoViewerHandle, nowMs, "Europe/London"); err != nil {
		t.Fatalf("LoadSample: %v", err)
	}
}

func sampleClient(t *testing.T, nowMs int64) *WaffleClient {
	t.Helper()
	c, err := OpenWaffleClient(t.TempDir())
	if err != nil {
		t.Fatalf("OpenWaffleClient: %v", err)
	}
	loadSample(t, c, nowMs)
	return c
}

func TestLoadSamplePeopleAndConversations(t *testing.T) {
	c := sampleClient(t, now.UnixMilli())

	viewer := c.Person(demoViewerDID)
	if viewer == nil {
		t.Fatal("the sample has no viewer")
	}
	if viewer.DisplayName != "Robin" || viewer.Handle != demoViewerHandle || viewer.TimeZone != "Europe/London" {
		t.Fatalf("viewer = %+v, want Robin / %s / Europe/London", viewer, demoViewerHandle)
	}

	list := c.Conversations()
	if got, want := conversationIDs(list), []string{"anna", "climbing", "mia", "mum-and-dad"}; !equalIDs(got, want) {
		t.Fatalf("Conversations = %v, want %v", got, want)
	}

	wantNames := []string{"Anna", "Climbing crew", "Mia", "Mum & Dad"}
	wantMembers := []int{1, 4, 1, 2}
	for i := 0; i < list.Len(); i++ {
		conversation := list.Get(i)
		if got := conversation.DisplayName; got != wantNames[i] {
			t.Fatalf("%s DisplayName = %q, want %q", conversation.ID, got, wantNames[i])
		}
		if got := conversation.Members.Len(); got != wantMembers[i] {
			t.Fatalf("%s Members = %d, want %d", conversation.ID, got, wantMembers[i])
		}
		for j := 0; j < conversation.Members.Len(); j++ {
			if conversation.Members.Get(j).DID == demoViewerDID {
				t.Fatalf("%s lists the viewer as a member", conversation.ID)
			}
		}
	}

	kinds := map[string]string{
		"anna":        "direct",
		"climbing":    "group",
		"mia":         "direct",
		"mum-and-dad": "group",
	}
	for id, want := range kinds {
		detail, err := c.Conversation(id, now.UnixMilli(), "Europe/London")
		if err != nil {
			t.Fatalf("Conversation(%q): %v", id, err)
		}
		if got := detail.Conversation.Kind; got != want {
			t.Fatalf("%s Kind = %q, want %q", id, got, want)
		}
	}
}

func TestLoadSampleDays(t *testing.T) {
	// Wednesday: the demo's day, plus Mia's Sunday.
	c := sampleClient(t, now.UnixMilli())
	wantMasks := map[string]int64{
		"anna":        1 << 3,
		"climbing":    1 << 3,
		"mia":         1<<3 | 1<<0,
		"mum-and-dad": 1 << 3,
	}
	for id, want := range wantMasks {
		detail, err := c.Conversation(id, now.UnixMilli(), "Europe/London")
		if err != nil {
			t.Fatalf("Conversation(%q): %v", id, err)
		}
		if got := detail.Conversation.DaysMask; got != want {
			t.Fatalf("%s DaysMask = %d, want %d", id, got, want)
		}
	}

	// On a Sunday Mia is also due on Wednesday, not only today.
	sunday := time.Date(2026, time.January, 11, 12, 0, 0, 0, time.UTC)
	sundayClient := sampleClient(t, sunday.UnixMilli())
	mia, err := sundayClient.Conversation("mia", sunday.UnixMilli(), "Europe/London")
	if err != nil {
		t.Fatalf("Conversation(mia): %v", err)
	}
	if want := int64(1<<0 | 1<<3); mia.Conversation.DaysMask != want {
		t.Fatalf("Mia DaysMask on a Sunday = %d, want %d (Sunday and Wednesday)", mia.Conversation.DaysMask, want)
	}
}

func TestLoadSampleToday(t *testing.T) {
	c := sampleClient(t, now.UnixMilli())
	view, err := c.Today(now.UnixMilli(), "Europe/London")
	if err != nil {
		t.Fatalf("Today: %v", err)
	}

	// Leo two hours ago and Anna this morning are new; Sam five hours ago is seen.
	if got, want := ids(view.New), []string{"demo:climbing:0", "demo:anna:0"}; !equalIDs(got, want) {
		t.Fatalf("New = %v, want %v", got, want)
	}
	if view.Quiet {
		t.Fatal("Quiet = true on a day with new waffles and pending turns")
	}

	wantTurns := []string{"anna", "climbing", "mia"}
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
		case "anna":
			if !turn.PeerSent || turn.SentCount != 1 || turn.Total != 2 {
				t.Fatalf("anna turn = %+v, want the peer sent, 1/2", turn)
			}
		case "climbing":
			if turn.PeerSent || turn.SentCount != 2 || turn.Total != 5 {
				t.Fatalf("climbing turn = %+v, want 2/5 and no single peer", turn)
			}
		case "mia":
			if turn.PeerSent || turn.SentCount != 0 || turn.Total != 2 {
				t.Fatalf("mia turn = %+v, want nobody sent, 0/2", turn)
			}
		}
	}

	// Mum & Dad is done, so it is not the viewer's turn there.
	mumAndDad, err := c.Conversation("mum-and-dad", now.UnixMilli(), "Europe/London")
	if err != nil {
		t.Fatalf("Conversation(mum-and-dad): %v", err)
	}
	if mumAndDad.Rounds.Get(0).MyTurnPending {
		t.Fatal("Mum & Dad is still waiting on the viewer")
	}
}

func TestLoadSampleWaffles(t *testing.T) {
	c := sampleClient(t, now.UnixMilli())

	// The seed waffles carry their clip's real length and the bundled clip's path.
	durations := map[string]int64{
		"demo:anna:0":        8000,
		"demo:climbing:0":    11000,
		"demo:climbing:1":    7000,
		"demo:mum-and-dad:0": 9000,
		"demo:mum-and-dad:1": 8000,
	}
	for id, want := range durations {
		w := c.Waffle(id)
		if w == nil {
			t.Fatalf("Waffle(%q) = nil", id)
		}
		if w.DurationMs != want {
			t.Fatalf("%s DurationMs = %d, want %d", id, w.DurationMs, want)
		}
		if w.MediaKind != store.MediaKindLocal {
			t.Fatalf("%s MediaKind = %q, want local", id, w.MediaKind)
		}
		if want := w.LocalPath; len(want) < 11 || want[:5] != "demo:" || want[len(want)-4:] != ".mp4" {
			t.Fatalf("%s LocalPath = %q, want a demo: clip", id, want)
		}
		if w.AspectWidth != 360 || w.AspectHeight != 640 {
			t.Fatalf("%s aspect = %dx%d, want the clip's 360x640", id, w.AspectWidth, w.AspectHeight)
		}
		if !w.Seen && id != "demo:anna:0" && id != "demo:climbing:0" {
			t.Fatalf("%s is unseen, want the seeded seen flag", id)
		}
	}

	// Anna's 08:10 in Hong Kong is inside today's round, unseen.
	anna := c.Waffle("demo:anna:0")
	if anna.AuthorDID != "did:demo:anna" || anna.ConversationID != "anna" {
		t.Fatalf("anna waffle = %+v", anna)
	}
	if anna.Seen {
		t.Fatal("Anna's seeded waffle is seen")
	}

	// The viewer's own seeded waffles are mine and seen.
	for _, id := range []string{"demo:mum-and-dad:0"} {
		if w := c.Waffle(id); w.AuthorDID != demoViewerDID || !w.Seen {
			t.Fatalf("%s = %+v, want the viewer's own, seen", id, w)
		}
	}
}

func TestLoadSampleRounds(t *testing.T) {
	c := sampleClient(t, now.UnixMilli())

	anna, err := c.Conversation("anna", now.UnixMilli(), "Europe/London")
	if err != nil {
		t.Fatalf("Conversation(anna): %v", err)
	}
	// The current round and three earlier ones.
	if anna.Rounds.Len() != 4 {
		t.Fatalf("anna rounds = %d, want 4", anna.Rounds.Len())
	}
	current := anna.Rounds.Get(0)
	if !current.Current || !current.MyTurnPending {
		t.Fatalf("anna current round = %+v, want current and the viewer's turn", current)
	}
	if want := at(2026, time.January, 7, 0).UnixMilli(); current.StartMs != want {
		t.Fatalf("anna current StartMs = %d, want %d", current.StartMs, want)
	}
	if got, want := ids(current.Waffles), []string{"demo:anna:0"}; !equalIDs(got, want) {
		t.Fatalf("anna current waffles = %v, want %v", got, want)
	}

	// Every earlier round is full: the viewer and Anna both sent, and both are seen.
	for i := 1; i < anna.Rounds.Len(); i++ {
		round := anna.Rounds.Get(i)
		if round.Current {
			t.Fatalf("round %d is marked current", i)
		}
		if round.MyTurnPending {
			t.Fatalf("round %d waits on the viewer", i)
		}
		if round.Waffles.Len() != 2 {
			t.Fatalf("round %d has %d waffles, want the viewer and Anna", i, round.Waffles.Len())
		}
		authors := map[string]bool{}
		for j := 0; j < round.Waffles.Len(); j++ {
			w := round.Waffles.Get(j)
			authors[w.AuthorDID] = true
			if !w.Seen {
				t.Fatalf("round %d has an unseen waffle: %+v", i, w)
			}
		}
		if !authors[demoViewerDID] || !authors["did:demo:anna"] {
			t.Fatalf("round %d authors = %v, want the viewer and Anna", i, authors)
		}
		// Rounds are new to old and a week apart for a weekly conversation.
		if i > 1 && round.StartMs >= anna.Rounds.Get(i-1).StartMs {
			t.Fatalf("rounds are not newest first: %d before %d", round.StartMs, anna.Rounds.Get(i-1).StartMs)
		}
	}

	// Mum & Dad's current round is both of them, the viewer's at 08:02 first.
	parents, err := c.Conversation("mum-and-dad", now.UnixMilli(), "Europe/London")
	if err != nil {
		t.Fatalf("Conversation(mum-and-dad): %v", err)
	}
	if got, want := ids(parents.Rounds.Get(0).Waffles), []string{"demo:mum-and-dad:1", "demo:mum-and-dad:0"}; !equalIDs(got, want) {
		t.Fatalf("Mum & Dad current round = %v, want %v", got, want)
	}

	// Mia has not had a waffle this round, but the earlier rounds are there.
	mia, err := c.Conversation("mia", now.UnixMilli(), "Europe/London")
	if err != nil {
		t.Fatalf("Conversation(mia): %v", err)
	}
	if mia.Rounds.Len() != 4 || mia.Rounds.Get(0).Waffles.Len() != 0 {
		t.Fatalf("mia rounds = %d, current = %d waffles, want 4 and 0", mia.Rounds.Len(), mia.Rounds.Get(0).Waffles.Len())
	}
	if !mia.Rounds.Get(0).MyTurnPending {
		t.Fatal("Mia is not waiting on the viewer")
	}
}

func TestLoadSampleKeepsSeenState(t *testing.T) {
	c := sampleClient(t, now.UnixMilli())

	if err := c.MarkSeen(listOf("demo:anna:0")); err != nil {
		t.Fatalf("MarkSeen: %v", err)
	}
	// The next launch seeds again: the seen flag has to survive it.
	loadSample(t, c, now.UnixMilli())

	if anna := c.Waffle("demo:anna:0"); anna == nil || !anna.Seen {
		t.Fatalf("anna after re-seeding = %+v, want seen", anna)
	}
	view, err := c.Today(now.UnixMilli(), "Europe/London")
	if err != nil {
		t.Fatalf("Today: %v", err)
	}
	for _, id := range ids(view.New) {
		if id == "demo:anna:0" {
			t.Fatal("a seen waffle is back in New after re-seeding")
		}
	}
	// The seeded seen ones are still seen, and the seeded unseen ones still unseen.
	if sam := c.Waffle("demo:climbing:1"); sam == nil || !sam.Seen {
		t.Fatalf("Sam after re-seeding = %+v, want seen", sam)
	}
	if sam := c.Waffle("demo:climbing:0"); sam == nil || sam.Seen {
		t.Fatalf("Leo after re-seeding = %+v, want unseen", sam)
	}
}

func TestLoadSampleDeterministicIDs(t *testing.T) {
	c := sampleClient(t, now.UnixMilli())
	first := map[string][]string{}
	for _, id := range conversationIDs(c.Conversations()) {
		detail, err := c.Conversation(id, now.UnixMilli(), "Europe/London")
		if err != nil {
			t.Fatalf("Conversation(%q): %v", id, err)
		}
		var all []string
		for i := 0; i < detail.Rounds.Len(); i++ {
			all = append(all, ids(detail.Rounds.Get(i).Waffles)...)
		}
		first[id] = all
	}

	// A later launch, on another weekday: the day rules move, the IDs do not.
	later := now.AddDate(0, 0, 1)
	loadSample(t, c, later.UnixMilli())
	second := map[string][]string{}
	for _, id := range conversationIDs(c.Conversations()) {
		detail, err := c.Conversation(id, later.UnixMilli(), "Europe/London")
		if err != nil {
			t.Fatalf("Conversation(%q): %v", id, err)
		}
		var all []string
		for i := 0; i < detail.Rounds.Len(); i++ {
			all = append(all, ids(detail.Rounds.Get(i).Waffles)...)
		}
		second[id] = all
	}

	seen := map[string]bool{}
	for id, want := range first {
		if got := second[id]; !equalIDs(got, want) {
			t.Fatalf("%s IDs changed between launches: %v, then %v", id, want, got)
		}
		for _, waffleID := range want {
			if seen[waffleID] {
				t.Fatalf("duplicate waffle ID %q", waffleID)
			}
			seen[waffleID] = true
		}
	}
}

func TestLoadSampleBadTimeZone(t *testing.T) {
	c, err := OpenWaffleClient(t.TempDir())
	if err != nil {
		t.Fatalf("OpenWaffleClient: %v", err)
	}
	if err := c.LoadSample(demoViewerDID, demoViewerHandle, now.UnixMilli(), "Not/AZone"); err == nil {
		t.Fatal("LoadSample accepted an invalid time zone")
	}
	if c.Conversations().Len() != 0 {
		t.Fatal("a rejected LoadSample seeded the cache")
	}
}

func TestLoadSampleKeepsAnnaInTheRoundInAnyZone(t *testing.T) {
	// 12:00 UTC on Tuesday is Wednesday 02:00 in Kiritimati, and Anna's 08:10 in
	// Hong Kong is then Tuesday afternoon there: before today's round. The demo
	// must still open on a New waffle in the device's own zone.
	tuesdayNoon := time.Date(2026, time.January, 6, 12, 0, 0, 0, time.UTC)
	c, err := OpenWaffleClient(t.TempDir())
	if err != nil {
		t.Fatalf("OpenWaffleClient: %v", err)
	}
	if err := c.LoadSample(demoViewerDID, demoViewerHandle, tuesdayNoon.UnixMilli(), "Pacific/Kiritimati"); err != nil {
		t.Fatalf("LoadSample: %v", err)
	}

	view, err := c.Today(tuesdayNoon.UnixMilli(), "Pacific/Kiritimati")
	if err != nil {
		t.Fatalf("Today: %v", err)
	}
	found := false
	for i := 0; i < view.New.Len(); i++ {
		if view.New.Get(i).ID == "demo:anna:0" {
			found = true
		}
	}
	if !found {
		t.Fatalf("New = %v, want Anna's waffle in the round", ids(view.New))
	}
	anna, err := c.Conversation("anna", tuesdayNoon.UnixMilli(), "Pacific/Kiritimati")
	if err != nil {
		t.Fatalf("Conversation(anna): %v", err)
	}
	if got, want := ids(anna.Rounds.Get(0).Waffles), []string{"demo:anna:0"}; !equalIDs(got, want) {
		t.Fatalf("anna current round = %v, want %v", got, want)
	}
}

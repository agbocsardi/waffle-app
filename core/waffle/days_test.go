package waffle

import (
	"testing"
	"time"
)

// local builds a wall-clock time in loc, the way an app hands a day rule the
// viewer's clock.
func local(t *testing.T, loc *time.Location, y int, m time.Month, d, h, min int) time.Time {
	t.Helper()
	return time.Date(y, m, d, h, min, 0, 0, loc)
}

func testLoc(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatalf("load %s: %v", name, err)
	}
	return loc
}

func TestIsDue(t *testing.T) {
	utc := time.UTC
	// 2026-01-07 is a Wednesday.
	wednesday := local(t, utc, 2026, time.January, 7, 10, 0)
	tuesday := local(t, utc, 2026, time.January, 6, 10, 0)

	if !IsDue(nil, wednesday, utc) {
		t.Error("nil days should fall back to DefaultDays and be due on a Wednesday")
	}
	if !IsDue([]time.Weekday{}, wednesday, utc) {
		t.Error("empty days should fall back to DefaultDays and be due on a Wednesday")
	}
	if IsDue(nil, tuesday, utc) {
		t.Error("default days are Wednesday only")
	}
	if !IsDue([]time.Weekday{time.Wednesday, time.Wednesday}, wednesday, utc) {
		t.Error("a duplicated weekday still makes that day due")
	}
	if IsDue([]time.Weekday{time.Wednesday, time.Wednesday}, tuesday, utc) {
		t.Error("a duplicated weekday does not make another day due")
	}
	if IsDue([]time.Weekday{time.Wednesday}, tuesday, utc) {
		t.Error("Tuesday is not a Wednesday schedule")
	}
	if !IsDue([]time.Weekday{time.Weekday(42), time.Wednesday}, wednesday, utc) {
		t.Error("an out-of-range weekday is ignored, not fatal")
	}
	if !IsDue([]time.Weekday{time.Weekday(-1)}, wednesday, utc) {
		t.Error("a schedule of only invalid weekdays falls back to DefaultDays")
	}
}

func TestIsDueUsesViewerZone(t *testing.T) {
	tokyo := testLoc(t, "Asia/Tokyo")
	// 2026-01-07 16:00 UTC is Thursday 2026-01-08 01:00 in Tokyo.
	now := time.Date(2026, time.January, 7, 16, 0, 0, 0, time.UTC)
	days := []time.Weekday{time.Wednesday}

	if !IsDue(days, now, time.UTC) {
		t.Error("due on Wednesday in UTC")
	}
	if IsDue(days, now, tokyo) {
		t.Error("already Thursday in Tokyo, so not due")
	}
}

func TestCurrentRoundStartWeekWrap(t *testing.T) {
	utc := time.UTC
	// Monday 2026-01-12: the most recent Wednesday is the 7th.
	monday := local(t, utc, 2026, time.January, 12, 10, 0)
	got := CurrentRoundStart([]time.Weekday{time.Wednesday}, monday, utc)
	want := time.Date(2026, time.January, 7, 0, 0, 0, 0, utc)
	if !got.Equal(want) {
		t.Errorf("round start = %v, want %v", got, want)
	}

	// Exactly at a due day's midnight the round is that day's.
	wednesday := local(t, utc, 2026, time.January, 7, 0, 0)
	if got := CurrentRoundStart([]time.Weekday{time.Wednesday}, wednesday, utc); !got.Equal(wednesday) {
		t.Errorf("round start at midnight = %v, want %v", got, wednesday)
	}

	// Two due days a week: Friday belongs to Wednesday's round.
	friday := local(t, utc, 2026, time.January, 9, 10, 0)
	if got := CurrentRoundStart([]time.Weekday{time.Sunday, time.Wednesday}, friday, utc); !got.Equal(want) {
		t.Errorf("Wed+Sun round start on Friday = %v, want %v", got, want)
	}

	// Monday belongs to Sunday's round.
	sunday := time.Date(2026, time.January, 11, 0, 0, 0, 0, utc)
	if got := CurrentRoundStart([]time.Weekday{time.Sunday, time.Wednesday}, monday, utc); !got.Equal(sunday) {
		t.Errorf("Wed+Sun round start on Monday = %v, want %v", got, sunday)
	}
}

func TestRoundsBucketsAndOrders(t *testing.T) {
	utc := time.UTC
	conv := DayConversation{
		ID:         "conv",
		Kind:       KindGroup,
		MemberDIDs: []string{"did:plc:me", "did:plc:peer"},
		Days:       []time.Weekday{time.Wednesday},
	}
	now := local(t, utc, 2026, time.January, 12, 10, 0) // Monday
	video := func(id, convID, author string, at time.Time) DayVideo {
		return DayVideo{ID: id, ConversationID: convID, AuthorDID: author, CreatedAt: at}
	}
	videos := []DayVideo{
		video("vid-1", "conv", "did:plc:peer", local(t, utc, 2026, time.January, 7, 8, 0)),
		video("vid-2", "conv", "did:plc:peer", local(t, utc, 2026, time.January, 6, 23, 59)),
		video("vid-3", "conv", "did:plc:peer", local(t, utc, 2025, time.December, 17, 9, 0)),
		video("vid-gone", "conv", "did:plc:gone", local(t, utc, 2026, time.January, 7, 9, 0)),
		video("vid-other", "other", "did:plc:peer", local(t, utc, 2026, time.January, 7, 9, 0)),
		video("vid-b", "conv", "did:plc:me", local(t, utc, 2026, time.January, 8, 8, 0)),
		video("vid-a", "conv", "did:plc:me", local(t, utc, 2026, time.January, 8, 8, 0)),
	}

	rounds := Rounds(conv, videos, now, utc)
	if len(rounds) != 3 {
		t.Fatalf("got %d rounds, want 3 (empty Dec 24 round is omitted): %+v", len(rounds), rounds)
	}

	first := rounds[0]
	if !first.Current {
		t.Error("newest round is the current one")
	}
	if want := time.Date(2026, time.January, 7, 0, 0, 0, 0, utc); !first.Start.Equal(want) {
		t.Errorf("current round start = %v, want %v", first.Start, want)
	}
	// Newest first, same-time videos by ID descending.
	gotIDs := []string{}
	for _, v := range first.Videos {
		gotIDs = append(gotIDs, v.ID)
	}
	wantIDs := []string{"vid-b", "vid-a", "vid-1"}
	if len(gotIDs) != len(wantIDs) {
		t.Fatalf("current round videos = %v, want %v", gotIDs, wantIDs)
	}
	for i := range wantIDs {
		if gotIDs[i] != wantIDs[i] {
			t.Fatalf("current round videos = %v, want %v", gotIDs, wantIDs)
		}
	}

	if want := time.Date(2025, time.December, 31, 0, 0, 0, 0, utc); !rounds[1].Start.Equal(want) {
		t.Errorf("second round start = %v, want %v", rounds[1].Start, want)
	}
	if rounds[1].Current {
		t.Error("only the newest round is current")
	}
	if len(rounds[1].Videos) != 1 || rounds[1].Videos[0].ID != "vid-2" {
		t.Errorf("second round videos = %+v, want vid-2", rounds[1].Videos)
	}
	if want := time.Date(2025, time.December, 17, 0, 0, 0, 0, utc); !rounds[2].Start.Equal(want) {
		t.Errorf("third round start = %v, want %v", rounds[2].Start, want)
	}
}

func TestRoundsEmptyCurrentRoundIsPresent(t *testing.T) {
	utc := time.UTC
	conv := DayConversation{
		ID:         "conv",
		Kind:       KindDirect,
		MemberDIDs: []string{"did:plc:me", "did:plc:peer"},
		Days:       []time.Weekday{time.Friday},
	}
	now := local(t, utc, 2026, time.January, 9, 10, 0)

	rounds := Rounds(conv, nil, now, utc)
	if len(rounds) != 1 {
		t.Fatalf("got %d rounds, want only the current one", len(rounds))
	}
	if !rounds[0].Current {
		t.Error("the empty round is current")
	}
	if len(rounds[0].Videos) != 0 {
		t.Errorf("videos = %+v, want none", rounds[0].Videos)
	}
}

func TestRoundsAcrossDST(t *testing.T) {
	lon := testLoc(t, "Europe/London")
	conv := DayConversation{
		ID:         "conv",
		Kind:       KindDirect,
		MemberDIDs: []string{"did:plc:me", "did:plc:peer"},
		Days:       []time.Weekday{time.Sunday},
	}

	// 2026-03-29 is the Sunday the clocks go forward. Its midnight is still GMT.
	now := local(t, lon, 2026, time.March, 30, 12, 0)
	boundary := time.Date(2026, time.March, 29, 0, 0, 0, 0, lon)
	if got := CurrentRoundStart(conv.Days, now, lon); !got.Equal(boundary) {
		t.Fatalf("round start = %v, want %v", got, boundary)
	}
	if want := time.Date(2026, time.March, 29, 0, 0, 0, 0, time.UTC); !boundary.UTC().Equal(want) {
		t.Errorf("midnight on the transition day = %v UTC, want %v", boundary.UTC(), want)
	}

	videos := []DayVideo{
		{ID: "vid-at-midnight", ConversationID: "conv", AuthorDID: "did:plc:peer", CreatedAt: boundary},
		{ID: "vid-before", ConversationID: "conv", AuthorDID: "did:plc:peer", CreatedAt: local(t, lon, 2026, time.March, 28, 23, 59)},
	}
	rounds := Rounds(conv, videos, now, lon)
	if len(rounds) != 2 {
		t.Fatalf("got %d rounds, want 2", len(rounds))
	}
	if len(rounds[0].Videos) != 1 || rounds[0].Videos[0].ID != "vid-at-midnight" {
		t.Errorf("current round = %+v, want vid-at-midnight (midnight belongs to its own day)", rounds[0].Videos)
	}
	if want := time.Date(2026, time.March, 22, 0, 0, 0, 0, lon); !rounds[1].Start.Equal(want) {
		t.Errorf("previous round start = %v, want %v", rounds[1].Start, want)
	}

	// After the transition, midnight is BST: 2026-04-01 00:00 BST is 03-31 23:00Z.
	after := local(t, lon, 2026, time.April, 1, 12, 0)
	start := CurrentRoundStart([]time.Weekday{time.Wednesday}, after, lon)
	if got, want := start.UTC().Format(time.RFC3339), "2026-03-31T23:00:00Z"; got != want {
		t.Errorf("BST round start = %s, want %s", got, want)
	}
}

func TestTodayFiltersAndOrdersNew(t *testing.T) {
	utc := time.UTC
	convs := []DayConversation{
		{ID: "conv", Kind: KindDirect, MemberDIDs: []string{"did:plc:me", "did:plc:peer"}, Days: []time.Weekday{time.Friday}},
	}
	now := local(t, utc, 2026, time.January, 9, 10, 0) // Friday
	videos := []DayVideo{
		{ID: "unseen-newest", ConversationID: "conv", AuthorDID: "did:plc:peer", CreatedAt: local(t, utc, 2026, time.January, 9, 9, 0)},
		{ID: "unseen-older", ConversationID: "conv", AuthorDID: "did:plc:peer", CreatedAt: local(t, utc, 2026, time.January, 9, 8, 0)},
		{ID: "seen", ConversationID: "conv", AuthorDID: "did:plc:peer", CreatedAt: local(t, utc, 2026, time.January, 9, 9, 30), Seen: true},
		{ID: "mine", ConversationID: "conv", AuthorDID: "did:plc:me", CreatedAt: local(t, utc, 2026, time.January, 9, 9, 45)},
		{ID: "previous-round", ConversationID: "conv", AuthorDID: "did:plc:peer", CreatedAt: local(t, utc, 2026, time.January, 8, 9, 0)},
		{ID: "former-member", ConversationID: "conv", AuthorDID: "did:plc:gone", CreatedAt: local(t, utc, 2026, time.January, 9, 9, 0)},
		{ID: "other-conv", ConversationID: "other", AuthorDID: "did:plc:peer", CreatedAt: local(t, utc, 2026, time.January, 9, 9, 0)},
	}

	view := Today("did:plc:me", convs, videos, now, utc)
	got := []string{}
	for _, v := range view.New {
		got = append(got, v.ID)
	}
	want := []string{"unseen-newest", "unseen-older"}
	if len(got) != len(want) {
		t.Fatalf("New = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("New = %v, want %v", got, want)
		}
	}
}

func TestTodayFutureDatedVideo(t *testing.T) {
	utc := time.UTC
	convs := []DayConversation{
		{ID: "conv", Kind: KindDirect, MemberDIDs: []string{"did:plc:me", "did:plc:peer"}, Days: []time.Weekday{time.Friday}},
	}
	now := local(t, utc, 2026, time.January, 9, 10, 0)
	videos := []DayVideo{
		{ID: "from-the-future", ConversationID: "conv", AuthorDID: "did:plc:peer", CreatedAt: local(t, utc, 2026, time.January, 9, 23, 0)},
	}

	view := Today("did:plc:me", convs, videos, now, utc)
	if len(view.New) != 1 || view.New[0].ID != "from-the-future" {
		t.Fatalf("New = %+v, want the future-dated video treated as sent now", view.New)
	}
	if got := view.New[0].CreatedAt; got.After(now) {
		t.Errorf("New CreatedAt = %v, want it clamped to now %v", got, now)
	}

	// In the rounds view it lands in the current round, not a later one.
	rounds := Rounds(convs[0], videos, now, utc)
	if len(rounds) != 1 || !rounds[0].Current || len(rounds[0].Videos) != 1 {
		t.Fatalf("rounds = %+v, want one current round holding the video", rounds)
	}
}

func TestTodayYourTurn(t *testing.T) {
	utc := time.UTC
	convs := []DayConversation{
		{ID: "direct", Kind: KindDirect, MemberDIDs: []string{"did:plc:me", "did:plc:peer"}, Days: []time.Weekday{time.Friday}},
		{ID: "group", Kind: KindGroup, MemberDIDs: []string{"did:plc:me", "did:plc:b1", "did:plc:b2"}, Days: []time.Weekday{time.Friday}},
		{ID: "already-sent", Kind: KindGroup, MemberDIDs: []string{"did:plc:me", "did:plc:b1"}, Days: []time.Weekday{time.Friday}},
		{ID: "not-due", Kind: KindGroup, MemberDIDs: []string{"did:plc:me"}, Days: []time.Weekday{time.Wednesday}},
		{ID: "quiet-round", Kind: KindDirect, MemberDIDs: []string{"did:plc:me", "did:plc:peer2"}, Days: []time.Weekday{time.Friday}},
	}
	now := local(t, utc, 2026, time.January, 9, 10, 0) // Friday
	video := func(id, convID, author string, at time.Time) DayVideo {
		return DayVideo{ID: id, ConversationID: convID, AuthorDID: author, CreatedAt: at}
	}
	videos := []DayVideo{
		video("direct-1", "direct", "did:plc:peer", local(t, utc, 2026, time.January, 9, 8, 0)),
		video("group-1", "group", "did:plc:b1", local(t, utc, 2026, time.January, 9, 8, 0)),
		video("group-2", "group", "did:plc:b1", local(t, utc, 2026, time.January, 9, 8, 30)),
		video("group-3", "group", "did:plc:b2", local(t, utc, 2026, time.January, 9, 9, 0)),
		video("group-gone", "group", "did:plc:gone", local(t, utc, 2026, time.January, 9, 9, 30)),
		video("mine", "already-sent", "did:plc:me", local(t, utc, 2026, time.January, 9, 8, 0)),
		video("not-due-old", "not-due", "did:plc:peer", local(t, utc, 2026, time.January, 9, 8, 0)),
		// quiet-round's only video is in the round before today's.
		video("quiet-round-old", "quiet-round", "did:plc:peer2", local(t, utc, 2026, time.January, 8, 8, 0)),
	}

	view := Today("did:plc:me", convs, videos, now, utc)
	if len(view.YourTurn) != 3 {
		t.Fatalf("YourTurn = %+v, want direct, group, quiet-round", view.YourTurn)
	}

	direct := view.YourTurn[0]
	if direct.ConversationID != "direct" || !direct.PeerSent || direct.SentCount != 1 || direct.Total != 2 {
		t.Errorf("direct turn = %+v, want peer sent, 1 of 2", direct)
	}

	group := view.YourTurn[1]
	if group.ConversationID != "group" || group.PeerSent || group.SentCount != 2 || group.Total != 3 {
		t.Errorf("group turn = %+v, want no single peer, 2 of 3 (duplicate author counted once)", group)
	}

	quiet := view.YourTurn[2]
	if quiet.ConversationID != "quiet-round" || quiet.PeerSent || quiet.SentCount != 0 || quiet.Total != 2 {
		t.Errorf("quiet-round turn = %+v, want nobody sent in this round", quiet)
	}
}

func TestTodayNextDueOnlyWhenQuiet(t *testing.T) {
	utc := time.UTC
	convs := []DayConversation{
		{ID: "a", Kind: KindGroup, MemberDIDs: []string{"did:plc:me", "did:plc:x"}, Days: []time.Weekday{time.Sunday}},
		{ID: "b", Kind: KindGroup, MemberDIDs: []string{"did:plc:me", "did:plc:y"}, Days: []time.Weekday{time.Sunday, time.Wednesday}},
		{ID: "c", Kind: KindGroup, MemberDIDs: []string{"did:plc:me", "did:plc:z"}, Days: []time.Weekday{time.Wednesday}},
	}

	// Thursday 2026-01-08: nothing is due today and nothing has been sent.
	quiet := local(t, utc, 2026, time.January, 8, 10, 0)
	view := Today("did:plc:me", convs, nil, quiet, utc)
	if view.NextDue == nil {
		t.Fatal("NextDue is nil on a quiet day")
	}
	if want := time.Date(2026, time.January, 11, 0, 0, 0, 0, utc); !view.NextDue.Day.Equal(want) {
		t.Errorf("NextDue day = %v, want %v", view.NextDue.Day, want)
	}
	if len(view.NextDue.ConversationIDs) != 2 || view.NextDue.ConversationIDs[0] != "a" || view.NextDue.ConversationIDs[1] != "b" {
		t.Errorf("NextDue conversations = %v, want [a b] in input order", view.NextDue.ConversationIDs)
	}

	// Friday: "a" is not due but nobody sent in "b" or "c"... only a conversation
	// due today keeps the day busy, so pick Friday's schedule for a busy day.
	busyConvs := []DayConversation{
		{ID: "friday", Kind: KindGroup, MemberDIDs: []string{"did:plc:me", "did:plc:x"}, Days: []time.Weekday{time.Friday}},
	}
	busy := local(t, utc, 2026, time.January, 9, 10, 0)
	if view := Today("did:plc:me", busyConvs, nil, busy, utc); view.NextDue != nil {
		t.Errorf("NextDue = %+v, want nil when a conversation is due today", view.NextDue)
	}

	// New in the current round also keeps the day busy.
	sunday := local(t, utc, 2026, time.January, 11, 10, 0)
	busyByNew := []DayConversation{
		{ID: "a", Kind: KindGroup, MemberDIDs: []string{"did:plc:me", "did:plc:x"}, Days: []time.Weekday{time.Sunday, time.Wednesday}},
	}
	videos := []DayVideo{{ID: "v", ConversationID: "a", AuthorDID: "did:plc:x", CreatedAt: local(t, utc, 2026, time.January, 11, 9, 0)}}
	if view := Today("did:plc:me", busyByNew, videos, sunday, utc); view.NextDue != nil {
		t.Errorf("NextDue = %+v, want nil while a new video is waiting", view.NextDue)
	}
}

func TestNextReminders(t *testing.T) {
	utc := time.UTC
	wed := DayConversation{ID: "wed", Days: []time.Weekday{time.Wednesday}}
	sunMon := DayConversation{ID: "sunmon", Days: []time.Weekday{time.Sunday, time.Monday}}

	// Monday 2026-01-12 10:00 UTC: next due days are Wed Jan 14, Sun Jan 18, Mon Jan 19.
	now := local(t, utc, 2026, time.January, 12, 10, 0)
	got := NextReminders([]DayConversation{wed, sunMon}, now, utc, 3)
	want := []time.Time{
		time.Date(2026, time.January, 14, 0, 0, 0, 0, utc),
		time.Date(2026, time.January, 18, 0, 0, 0, 0, utc),
		time.Date(2026, time.January, 19, 0, 0, 0, 0, utc),
	}
	if len(got) != len(want) {
		t.Fatalf("NextReminders = %v, want %v", got, want)
	}
	for i := range want {
		if !got[i].Equal(want[i]) {
			t.Fatalf("NextReminders[%d] = %v, want %v", i, got[i], want[i])
		}
	}

	// A due day's own midnight is not strictly after now, so it is skipped.
	midnight := local(t, utc, 2026, time.January, 7, 0, 0)
	got = NextReminders([]DayConversation{wed}, midnight, utc, 1)
	if len(got) != 1 || !got[0].Equal(time.Date(2026, time.January, 14, 0, 0, 0, 0, utc)) {
		t.Fatalf("NextReminders at due-day midnight = %v, want Jan 14", got)
	}

	// Empty days use the Wednesday default; invalid weekdays alone do too.
	got = NextReminders([]DayConversation{{ID: "default"}}, now, utc, 1)
	if len(got) != 1 || !got[0].Equal(time.Date(2026, time.January, 14, 0, 0, 0, 0, utc)) {
		t.Fatalf("NextReminders default days = %v, want Jan 14", got)
	}
	got = NextReminders([]DayConversation{{ID: "bad", Days: []time.Weekday{time.Weekday(42)}}}, now, utc, 1)
	if len(got) != 1 || !got[0].Equal(time.Date(2026, time.January, 14, 0, 0, 0, 0, utc)) {
		t.Fatalf("NextReminders invalid days fallback = %v, want Jan 14", got)
	}

	// Time zone decides the calendar day: Wed 16:00 UTC is already Thu in Tokyo.
	tokyo := testLoc(t, "Asia/Tokyo")
	got = NextReminders([]DayConversation{wed}, time.Date(2026, time.January, 7, 16, 0, 0, 0, utc), tokyo, 1)
	wantTokyo := time.Date(2026, time.January, 14, 0, 0, 0, 0, tokyo)
	if len(got) != 1 || !got[0].Equal(wantTokyo) {
		t.Fatalf("NextReminders Tokyo = %v, want %v", got, wantTokyo)
	}
	if got[0].UTC().Format(time.RFC3339) != "2026-01-13T15:00:00Z" {
		t.Fatalf("NextReminders Tokyo instant = %s, want 2026-01-13T15:00:00Z", got[0].UTC().Format(time.RFC3339))
	}

	// Midnight DST spring-forward (America/Havana 2026-03-08 00:00 -> 01:00)
	// must still match Sunday rather than shifting weekday back to Saturday.
	havana := testLoc(t, "America/Havana")
	sun := DayConversation{ID: "sun", Days: []time.Weekday{time.Sunday}}
	sat := DayConversation{ID: "sat", Days: []time.Weekday{time.Saturday}}
	friEvening := time.Date(2026, time.March, 6, 18, 0, 0, 0, havana)
	gotSun := NextReminders([]DayConversation{sun}, friEvening, havana, 1)
	wantSun := time.Date(2026, time.March, 8, 0, 0, 0, 0, havana)
	if len(gotSun) != 1 || !gotSun[0].Equal(wantSun) {
		t.Fatalf("NextReminders Havana Sunday DST = %v, want %v", gotSun, wantSun)
	}
	gotSat := NextReminders([]DayConversation{sat}, friEvening, havana, 2)
	if len(gotSat) != 2 || gotSat[1].Sub(gotSat[0]) < 6*24*time.Hour {
		t.Fatalf("NextReminders Havana Saturday double-fired across midnight DST: %v", gotSat)
	}
}

func TestNextRemindersBoundsAndClamp(t *testing.T) {
	utc := time.UTC
	wed := DayConversation{ID: "wed", Days: []time.Weekday{time.Wednesday}}
	now := local(t, utc, 2026, time.January, 12, 10, 0)
	if got := NextReminders(nil, now, utc, 5); len(got) != 0 {
		t.Fatalf("NextReminders(nil) = %v, want empty", got)
	}
	if got := NextReminders([]DayConversation{wed}, now, utc, 0); len(got) != 0 {
		t.Fatalf("NextReminders(count=0) = %v, want empty", got)
	}
	if got := NextReminders([]DayConversation{wed}, now, utc, -3); len(got) != 0 {
		t.Fatalf("NextReminders(count=-3) = %v, want empty", got)
	}
	if got := NextReminders([]DayConversation{wed}, now, utc, 100); len(got) != 64 {
		t.Fatalf("NextReminders(count=100) = %d entries, want 64", len(got))
	}
	if got := NextReminders([]DayConversation{wed}, now, utc, 2); len(got) != 2 || !got[0].Before(got[1]) {
		t.Fatalf("NextReminders = %v, want 2 ascending times", got)
	}
}

func TestNextRemindersAcrossDST(t *testing.T) {
	lon := testLoc(t, "Europe/London")
	sunday := DayConversation{ID: "sun", Days: []time.Weekday{time.Sunday}}

	// Saturday before the spring-forward Sunday (2026-03-29).
	now := local(t, lon, 2026, time.March, 28, 12, 0)
	got := NextReminders([]DayConversation{sunday}, now, lon, 2)
	if len(got) != 2 {
		t.Fatalf("NextReminders = %v, want 2", got)
	}
	if got[0].UTC().Format(time.RFC3339) != "2026-03-29T00:00:00Z" {
		t.Errorf("pre-DST midnight = %s, want 2026-03-29T00:00:00Z", got[0].UTC().Format(time.RFC3339))
	}
	if got[1].UTC().Format(time.RFC3339) != "2026-04-04T23:00:00Z" {
		t.Errorf("post-DST midnight = %s, want 2026-04-04T23:00:00Z", got[1].UTC().Format(time.RFC3339))
	}
}

func TestTodayDefaultDays(t *testing.T) {
	utc := time.UTC
	convs := []DayConversation{
		{ID: "default", Kind: KindDirect, MemberDIDs: []string{"did:plc:me", "did:plc:peer"}},
	}
	// 2026-01-07 is a Wednesday, the default day.
	wednesday := local(t, utc, 2026, time.January, 7, 10, 0)
	view := Today("did:plc:me", convs, nil, wednesday, utc)
	if len(view.YourTurn) != 1 || view.YourTurn[0].ConversationID != "default" {
		t.Fatalf("YourTurn = %+v, want the default-schedule conversation", view.YourTurn)
	}
	if view.NextDue != nil {
		t.Errorf("NextDue = %+v, want nil on a busy day", view.NextDue)
	}
}

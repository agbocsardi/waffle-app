package mobile

// TEMPORARY. This file is the demo data from design/ui-build.md, as a cache
// snapshot: the two apps seed it on launch so the UI can be built before sync
// exists. It is not a rule, a record or a blob, and it is deleted when sync
// (wave 2b) replaces ImportSnapshot and LoadSample.
//
// The waffles are `local` media: their LocalPath is "demo:<name>.mp4", which the
// apps resolve to a clip in their bundle (fixtures/videos/demo), because a demo
// waffle has no record and no blob to play from.

import (
	"fmt"
	"time"

	"github.com/agbocsardi/waffle-app/core/store"
	"github.com/agbocsardi/waffle-app/core/waffle"
)

// The demo accounts. The viewer is passed in; everyone else has a made-up DID,
// since these accounts have no repository.
const (
	demoAnnaDID = "did:demo:anna"
	demoLeoDID  = "did:demo:leo"
	demoSamDID  = "did:demo:sam"
	demoKatDID  = "did:demo:kat"
	demoJoDID   = "did:demo:jo"
	demoMiaDID  = "did:demo:mia"
	demoMumDID  = "did:demo:mum"
	demoDadDID  = "did:demo:dad"
)

// The demo conversations, in the order the sketches list them.
const (
	demoAnnaConversationID    = "anna"
	demoCrewConversationID    = "climbing"
	demoMiaConversationID     = "mia"
	demoParentsConversationID = "mum-and-dad"
)

// demoClips are the bundled clips, in the order they are handed out.
var demoClips = []string{"anna", "leo", "mia", "mum"}

// demoClipDurationsMs are the bundled clips' real lengths, so a seeded waffle
// shows its length without the app loading four assets at launch.
var demoClipDurationsMs = map[string]int64{
	"anna": 8000,
	"leo":  11000,
	"mia":  7000,
	"mum":  9000,
}

// The bundled clips' shape: portrait, 360x640.
const (
	demoClipWidth  = 360
	demoClipHeight = 640
)

// LoadSample replaces the cache with the demo data from design/ui-build.md,
// built from nowMs in tz: the viewer, four conversations, today's waffles and
// three earlier rounds where everyone sent.
//
// The waffles have deterministic IDs, so the viewer's seen state survives the
// re-seed on every launch, and their LocalPath is "demo:<clip>.mp4" for the
// caller to resolve to a bundled clip. TEMPORARY: dev and demo data, deleted
// when sync lands.
func (c *WaffleClient) LoadSample(viewerDID, viewerHandle string, nowMs int64, tz string) error {
	loc, err := loadLocation(tz)
	if err != nil {
		return err
	}
	snap, seen := demoSnapshot(viewerDID, viewerHandle, time.UnixMilli(nowMs), tz, loc)
	if err := c.store.Replace(snap); err != nil {
		return err
	}
	// The demo's seen flags are cache state, like a player's, not snapshot data.
	return c.store.MarkSeen(seen)
}

// demoSnapshot builds the demo snapshot and the IDs of the waffles seeded as
// seen.
func demoSnapshot(viewerDID, viewerHandle string, now time.Time, tz string, loc *time.Location) (store.Snapshot, []string) {
	// Days come from the real current date, so the demo always opens on a due
	// day (design/ui-build.md, "Sample data").
	today := now.In(loc).Weekday()
	miaDays := []time.Weekday{today, time.Sunday}
	if today == time.Sunday {
		// On a Sunday "today" is already the Sunday, so Wednesday is the extra.
		miaDays = []time.Weekday{today, time.Wednesday}
	}

	people := []store.Person{
		{DID: viewerDID, Handle: viewerHandle, DisplayName: "Robin", TimeZone: tz},
		{DID: demoAnnaDID, Handle: "anna.bsky.social", DisplayName: "Anna", TimeZone: "Asia/Hong_Kong"},
		{DID: demoLeoDID, Handle: "leo.bsky.social", DisplayName: "Leo", TimeZone: "Europe/London"},
		{DID: demoSamDID, Handle: "sam.bsky.social", DisplayName: "Sam", TimeZone: "Europe/London"},
		{DID: demoKatDID, Handle: "kat.bsky.social", DisplayName: "Kat", TimeZone: "Europe/London"},
		{DID: demoJoDID, Handle: "jo.bsky.social", DisplayName: "Jo", TimeZone: "Europe/Berlin"},
		{DID: demoMiaDID, Handle: "mia.bsky.social", DisplayName: "Mia", TimeZone: "Europe/Lisbon"},
		{DID: demoMumDID, Handle: "mum.bsky.social", DisplayName: "Mum", TimeZone: "Europe/London"},
		{DID: demoDadDID, Handle: "dad.bsky.social", DisplayName: "Dad", TimeZone: "Europe/London"},
	}
	zones := make(map[string]string, len(people))
	for _, person := range people {
		zones[person.DID] = person.TimeZone
	}

	// The ages of the friendships, which the Friends rows show.
	since := func(weeks int) time.Time { return now.AddDate(0, 0, -7*weeks) }

	anna := store.Conversation{ID: demoAnnaConversationID, Kind: waffle.KindDirect, Title: "Anna", OwnerDID: viewerDID,
		MemberDIDs: []string{viewerDID, demoAnnaDID},
		Days:       []time.Weekday{today}, Since: since(48)}
	crew := store.Conversation{ID: demoCrewConversationID, Kind: waffle.KindGroup, Title: "Climbing crew", OwnerDID: viewerDID,
		MemberDIDs: []string{viewerDID, demoLeoDID, demoSamDID, demoKatDID, demoJoDID},
		Days:       []time.Weekday{today}, Since: since(7)}
	mia := store.Conversation{ID: demoMiaConversationID, Kind: waffle.KindDirect, Title: "Mia", OwnerDID: viewerDID,
		MemberDIDs: []string{viewerDID, demoMiaDID},
		Days:       miaDays, Since: since(12)}
	parents := store.Conversation{ID: demoParentsConversationID, Kind: waffle.KindGroup, Title: "Mum & Dad", OwnerDID: viewerDID,
		MemberDIDs: []string{viewerDID, demoMumDID, demoDadDID},
		Days:       []time.Weekday{today}, Since: since(30)}
	conversations := []store.Conversation{anna, crew, mia, parents}

	seed := &demoSeed{viewerDID: viewerDID, zones: zones, counts: make(map[string]int, len(conversations))}

	// Anna sent today at 08:10 Hong Kong time, unseen; the viewer has not sent.
	// In a zone where that lands before today's round (far east or west of Hong
	// Kong), keep her ten minutes into the round so the demo always opens with a
	// New waffle.
	seed.record(anna.ID, demoAnnaDID,
		withinRound(demoTimeOn(now, zones[demoAnnaDID], 8, 10), waffle.CurrentRoundStart(anna.Days, now, loc), 10*time.Minute),
		false)

	// Leo sent two hours ago, unseen, and Sam five hours ago, seen. Both stay
	// inside the round even when the app is first opened just after midnight.
	crewStart := waffle.CurrentRoundStart(crew.Days, now, loc)
	seed.record(crew.ID, demoLeoDID, withinRound(now.Add(-2*time.Hour), crewStart, 30*time.Minute), false)
	seed.record(crew.ID, demoSamDID, withinRound(now.Add(-5*time.Hour), crewStart, 20*time.Minute), true)

	// Mia: nobody has sent this round.

	// The viewer sent at 08:02 and Mum sent at 09:00, both seen: it is done.
	// Mum's time is London's, so keep it in the round the same way as Anna's.
	parentsStart := waffle.CurrentRoundStart(parents.Days, now, loc)
	seed.record(parents.ID, viewerDID, demoTimeOn(now, tz, 8, 2), true)
	seed.record(parents.ID, demoMumDID,
		withinRound(demoTimeOn(now, zones[demoMumDID], 9, 0), parentsStart, 20*time.Minute), true)

	// Every conversation: three earlier rounds where everyone sent.
	for _, conversation := range conversations {
		starts := demoRoundStarts(conversation.Days, now, loc, 4)
		for _, start := range starts[1:] {
			offset := 8 * time.Hour
			for _, did := range demoParticipants(conversation, viewerDID) {
				seed.record(conversation.ID, did, start.Add(offset), true)
				offset += 25 * time.Minute
			}
		}
	}

	return store.Snapshot{
		Version:       store.SnapshotVersion,
		ViewerDID:     viewerDID,
		People:        people,
		Conversations: conversations,
		Videos:        seed.videos,
	}, seed.seen
}

// demoSeed is the seeding in progress: the waffles so far, the IDs to mark seen,
// and the clip and per-conversation number the next waffle takes.
type demoSeed struct {
	viewerDID string
	zones     map[string]string
	videos    []store.Video
	seen      []string
	counts    map[string]int
	clip      int
}

// record adds one seeded waffle. The clip is handed out in turn, but the
// viewer's own waffles use mum.mp4 as the brief says, and still take their turn
// in the cycle so the others stay varied. IDs count per conversation, so they
// stay the same on every launch.
func (s *demoSeed) record(conversationID, authorDID string, at time.Time, seen bool) {
	clip := demoClips[s.clip%len(demoClips)]
	s.clip++
	if authorDID == s.viewerDID {
		clip = "mum"
	}
	number := s.counts[conversationID]
	s.counts[conversationID] = number + 1

	video := store.Video{
		ID:             fmt.Sprintf("demo:%s:%d", conversationID, number),
		ConversationID: conversationID,
		AuthorDID:      authorDID,
		CreatedAt:      at,
		DurationMs:     demoClipDurationsMs[clip],
		AspectWidth:    demoClipWidth,
		AspectHeight:   demoClipHeight,
		MediaKind:      store.MediaKindLocal,
		LocalPath:      "demo:" + clip + ".mp4",
	}
	s.videos = append(s.videos, video)
	if seen {
		s.seen = append(s.seen, video.ID)
	}
}

// demoTimeOn is when it was hour:minute on now's day in zone.
func demoTimeOn(now time.Time, zone string, hour, minute int) time.Time {
	loc, err := time.LoadLocation(zone)
	if err != nil {
		// Every zone here is a constant in this file; keep a defined time anyway.
		loc = time.UTC
	}
	local := now.In(loc)
	return time.Date(local.Year(), local.Month(), local.Day(), hour, minute, 0, 0, loc)
}

// withinRound moves at forward when it would fall before inset into the round,
// so a seed waffle is never in an earlier round.
func withinRound(at, start time.Time, inset time.Duration) time.Time {
	if earliest := start.Add(inset); at.Before(earliest) {
		return earliest
	}
	return at
}

// demoRoundStarts is the start of the most recent count due days, newest first.
func demoRoundStarts(days []time.Weekday, now time.Time, loc *time.Location, count int) []time.Time {
	starts := []time.Time{waffle.CurrentRoundStart(days, now, loc)}
	for len(starts) < count {
		// A second before the round's start is the previous due day.
		starts = append(starts, waffle.CurrentRoundStart(days, starts[len(starts)-1].Add(-time.Second), loc))
	}
	return starts
}

// demoParticipants is the members a round is seeded with, the viewer first.
func demoParticipants(conversation store.Conversation, viewerDID string) []string {
	out := []string{viewerDID}
	for _, did := range conversation.MemberDIDs {
		if did != viewerDID {
			out = append(out, did)
		}
	}
	return out
}

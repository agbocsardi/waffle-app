package waffle

import (
	"sort"
	"time"
)

// DefaultDays is the weekly schedule of a conversation that names none.
var DefaultDays = []time.Weekday{time.Wednesday}

// DayConversation is a conversation as the day rules see it: its current
// members and the weekdays a waffle is due on.
type DayConversation struct {
	ID string
	// Kind decides whether a conversation has one peer to report on.
	Kind Kind
	// MemberDIDs are the current members, viewer included.
	MemberDIDs []string
	// Days are the weekdays a waffle is due. Empty or nil means DefaultDays.
	Days []time.Weekday
}

// DayVideo is one video as the day rules see it.
type DayVideo struct {
	ID             string
	ConversationID string
	AuthorDID      string
	// CreatedAt is the record's createdAt, which a client declares and this
	// package therefore does not trust.
	CreatedAt time.Time
	// Seen is whether the viewer has watched the video.
	Seen bool
}

// Round is one due day's videos. A round runs from one due day's local
// midnight to the next due day's.
type Round struct {
	Start time.Time
	// Current marks the round that contains now; it is always present.
	Current bool
	// Videos are newest first, ties broken by ID descending.
	Videos []DayVideo
}

// Turn says how far into its current round a conversation is.
type Turn struct {
	ConversationID string
	// PeerSent is whether the peer of a 1:1 has sent in the current round. It
	// is false for groups, which have no single peer.
	PeerSent bool
	// SentCount is how many members sent in the current round.
	SentCount int
	// Total is how many members the conversation has, the viewer included.
	Total int
}

// NextDue is the next day something is due and which conversations are due
// then.
type NextDue struct {
	Day             time.Time
	ConversationIDs []string
}

// TodayView is the Today screen's day state.
type TodayView struct {
	// New is unseen videos by others in their conversation's current round,
	// newest first.
	New []DayVideo
	// YourTurn is the conversations due today with no video from the viewer in
	// the current round, in input order.
	YourTurn []Turn
	// NextDue is set only when New and YourTurn are both empty.
	NextDue *NextDue
}

// IsDue reports whether days schedules a waffle on now's day. The schedule is
// read in loc, so the viewer's time zone decides which day it is. Out-of-range
// weekdays are ignored; a schedule with no usable weekday falls back to
// DefaultDays.
func IsDue(days []time.Weekday, now time.Time, loc *time.Location) bool {
	_, ok := daySet(days)[now.In(loc).Weekday()]
	return ok
}

// CurrentRoundStart is the local midnight of the most recent due day on or
// before now's day. A round runs from one due day's midnight to the next due
// day's, so this is the start of the round now falls in.
func CurrentRoundStart(days []time.Weekday, now time.Time, loc *time.Location) time.Time {
	set := daySet(days)
	today := now.In(loc)
	for back := 0; back < 7; back++ {
		day := today.AddDate(0, 0, -back)
		if _, ok := set[day.Weekday()]; ok {
			return startOfDay(day, loc)
		}
	}
	// Unreachable: daySet is never empty. Keep a defined start anyway.
	return startOfDay(today, loc)
}

// Rounds buckets a conversation's videos by round, newest round first. Only
// videos of current members with a matching conversation are shown. An empty
// round is omitted unless it is the current one, which is always present.
func Rounds(c DayConversation, videos []DayVideo, now time.Time, loc *time.Location) []Round {
	current := CurrentRoundStart(c.Days, now, loc)
	members := memberSet(c.MemberDIDs)

	buckets := make(map[time.Time][]DayVideo, 4)
	for _, video := range videos {
		if video.ConversationID != c.ID {
			continue
		}
		if _, ok := members[video.AuthorDID]; !ok {
			continue
		}
		video = clampedToNow(video, now)
		start := CurrentRoundStart(c.Days, video.CreatedAt, loc)
		buckets[start] = append(buckets[start], video)
	}

	starts := make([]time.Time, 0, len(buckets)+1)
	for start := range buckets {
		starts = append(starts, start)
	}
	if _, ok := buckets[current]; !ok {
		starts = append(starts, current)
	}
	sort.Slice(starts, func(i, j int) bool { return starts[i].After(starts[j]) })

	out := make([]Round, 0, len(starts))
	for _, start := range starts {
		round := Round{Start: start, Current: start.Equal(current), Videos: buckets[start]}
		sortVideosNewestFirst(round.Videos)
		out = append(out, round)
	}
	return out
}

// Today collects the Today screen's day state: what is new, where it is the
// viewer's turn, and what is due next.
func Today(viewerDID string, convs []DayConversation, videos []DayVideo, now time.Time, loc *time.Location) TodayView {
	type conversationState struct {
		start   time.Time
		members map[string]struct{}
		due     bool
	}

	states := make(map[string]conversationState, len(convs))
	for _, c := range convs {
		states[c.ID] = conversationState{
			start:   CurrentRoundStart(c.Days, now, loc),
			members: memberSet(c.MemberDIDs),
			due:     IsDue(c.Days, now, loc),
		}
	}

	var view TodayView
	for _, video := range videos {
		state, ok := states[video.ConversationID]
		if !ok || video.AuthorDID == viewerDID || video.Seen {
			continue
		}
		if _, ok := state.members[video.AuthorDID]; !ok {
			continue
		}
		video = clampedToNow(video, now)
		if video.CreatedAt.Before(state.start) {
			continue
		}
		view.New = append(view.New, video)
	}
	sortVideosNewestFirst(view.New)

	for _, c := range convs {
		state := states[c.ID]
		if !state.due {
			continue
		}

		sent := make(map[string]struct{}, len(state.members))
		viewerSent := false
		for _, video := range videos {
			if video.ConversationID != c.ID {
				continue
			}
			if _, ok := state.members[video.AuthorDID]; !ok {
				continue
			}
			if clampedToNow(video, now).CreatedAt.Before(state.start) {
				continue
			}
			sent[video.AuthorDID] = struct{}{}
			if video.AuthorDID == viewerDID {
				viewerSent = true
			}
		}
		if viewerSent {
			continue
		}

		turn := Turn{ConversationID: c.ID, SentCount: len(sent), Total: len(state.members)}
		if c.Kind == KindDirect {
			for did := range state.members {
				if did == viewerDID {
					continue
				}
				_, turn.PeerSent = sent[did]
				break
			}
		}
		view.YourTurn = append(view.YourTurn, turn)
	}

	if len(view.New) == 0 && len(view.YourTurn) == 0 {
		view.NextDue = nextDue(convs, now, loc)
	}
	return view
}

// nextDue finds the first day 1 to 7 days after today on which a conversation
// is due, or nil when none is.
func nextDue(convs []DayConversation, now time.Time, loc *time.Location) *NextDue {
	today := now.In(loc)
	for ahead := 1; ahead <= 7; ahead++ {
		day := today.AddDate(0, 0, ahead)
		var ids []string
		for _, c := range convs {
			if IsDue(c.Days, day, loc) {
				ids = append(ids, c.ID)
			}
		}
		if len(ids) > 0 {
			return &NextDue{Day: startOfDay(day, loc), ConversationIDs: ids}
		}
	}
	return nil
}

// NextReminders returns up to count upcoming local-day start instants (midnight
// in loc) on which at least one conversation is due, strictly after now. The
// count is clamped to [0, 64]; a non-positive count or an empty conversation
// list returns nil. A due day's own midnight is not strictly after now and is
// therefore skipped, so reminders are always scheduled in the future. Empty or
// invalid schedules fall back to DefaultDays.
func NextReminders(conversations []DayConversation, now time.Time, loc *time.Location, count int) []time.Time {
	if count <= 0 || len(conversations) == 0 {
		return nil
	}
	if count > 64 {
		count = 64
	}
	sets := make([]map[time.Weekday]struct{}, len(conversations))
	for i, c := range conversations {
		sets[i] = daySet(c.Days)
	}
	local := now.In(loc)
	out := make([]time.Time, 0, count)
	// Any effective schedule has at least one weekday, so a due day appears
	// within every 7 days; bound the walk generously for the 64-reminder cap.
	for offset := 0; offset <= 7*count+7 && len(out) < count; offset++ {
		day := time.Date(local.Year(), local.Month(), local.Day()+offset, 0, 0, 0, 0, loc)
		if !day.After(now) {
			continue
		}
		// Derive the weekday from the calendar date in UTC so zones with a
		// 00:00 DST spring-forward (e.g. America/Havana) do not shift day
		// back to 23:00 on the previous weekday.
		weekday := time.Date(local.Year(), local.Month(), local.Day()+offset, 12, 0, 0, 0, time.UTC).Weekday()
		due := false
		for _, set := range sets {
			if _, ok := set[weekday]; ok {
				due = true
				break
			}
		}
		if due {
			out = append(out, day)
		}
	}
	return out
}

// EffectiveDays is the schedule the day rules apply: sorted, with out-of-range
// weekdays dropped and DefaultDays standing in for a schedule with no usable
// weekday. Callers show this schedule so a conversation with no days cannot be
// displayed as due on nothing.
func EffectiveDays(days []time.Weekday) []time.Weekday {
	set := daySet(days)
	out := make([]time.Weekday, 0, len(set))
	for day := time.Sunday; day <= time.Saturday; day++ {
		if _, ok := set[day]; ok {
			out = append(out, day)
		}
	}
	return out
}

// daySet is the weekdays a conversation is due on, with out-of-range weekdays
// dropped and DefaultDays standing in for a schedule with no usable weekday.
func daySet(days []time.Weekday) map[time.Weekday]struct{} {
	set := make(map[time.Weekday]struct{}, len(days))
	for _, day := range days {
		if day < time.Sunday || day > time.Saturday {
			continue
		}
		set[day] = struct{}{}
	}
	if len(set) == 0 {
		for _, day := range DefaultDays {
			set[day] = struct{}{}
		}
	}
	return set
}

// startOfDay is local midnight on t's day. Building it with time.Date lets the
// location pick the offset, so a day that starts or ends daylight saving time
// still starts at its own midnight.
func startOfDay(t time.Time, loc *time.Location) time.Time {
	local := t.In(loc)
	return time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, loc)
}

// clampedToNow treats a video created after now as created at now: createdAt
// is client-declared and so untrusted.
func clampedToNow(video DayVideo, now time.Time) DayVideo {
	if video.CreatedAt.After(now) {
		video.CreatedAt = now
	}
	return video
}

// sortVideosNewestFirst orders videos like MergeFeed: newest first, equal
// times by ID descending.
func sortVideosNewestFirst(videos []DayVideo) {
	sort.SliceStable(videos, func(i, j int) bool {
		if !videos[i].CreatedAt.Equal(videos[j].CreatedAt) {
			return videos[i].CreatedAt.After(videos[j].CreatedAt)
		}
		return videos[i].ID > videos[j].ID
	})
}

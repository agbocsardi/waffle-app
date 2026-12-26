// Package mobile is the gomobile-bindable facade over the Waffle core. Its
// exported signatures must stay within the types gomobile binds (strings,
// numbers, []byte, bool, error, structs of those and pointers to them), so it
// stays a thin wrapper over the real packages rather than holding logic.
package mobile

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"tangled.org/agbocsardi.com/sippy/core/atproto/oauth"
	"tangled.org/agbocsardi.com/sippy/core/atproto/social"
	"tangled.org/agbocsardi.com/sippy/core/atproto/spaces"
	"tangled.org/agbocsardi.com/sippy/core/atproto/transport"
	"tangled.org/agbocsardi.com/sippy/core/blob"
	"tangled.org/agbocsardi.com/sippy/core/mobile/internal/account"
	mobiledemo "tangled.org/agbocsardi.com/sippy/core/mobile/internal/demo"
	"tangled.org/agbocsardi.com/sippy/core/mobile/internal/keys"
	mobmedia "tangled.org/agbocsardi.com/sippy/core/mobile/internal/media"
	"tangled.org/agbocsardi.com/sippy/core/mobile/internal/netcfg"
	"tangled.org/agbocsardi.com/sippy/core/store"
	"tangled.org/agbocsardi.com/sippy/core/waffle"
)

// WaffleClient answers the apps' screen questions from the local cache and,
// when opened with NewWaffleClient, syncs with the user's PDS and conversation
// spaces. OpenWaffleClient opens a cache-only client for offline/dev views.
//
// Every view is built from one snapshot read, so a view never mixes two
// snapshots. Lists in the views are never nil: an empty view holds empty lists.
type WaffleClient struct {
	store    *store.Store
	cacheDir string
	social   *social.Client
	indexMu  sync.Mutex
	revision uint64
	index    *snapshotView
	// remote is nil for OpenWaffleClient (cache-only); NewWaffleClient wires
	// the signed-in session, network clients, listener and path to the cache.
	remote *remoteClient
}

// OpenWaffleClient opens the cache in cacheDir. A missing, corrupt or
// newer-than-this-build cache opens empty rather than failing: the apps can
// always show something, and the next ImportSnapshot replaces it.
func OpenWaffleClient(cacheDir string) (*WaffleClient, error) {
	if cacheDir == "" {
		return nil, fmt.Errorf("mobile: OpenWaffleClient needs a cache directory")
	}
	cache, err := store.Open(cacheDir)
	if err != nil {
		return nil, err
	}
	return &WaffleClient{store: cache, cacheDir: cacheDir}, nil
}

// Close releases any idle network connections owned by the client. It is safe
// to call repeatedly and on a client opened without a session.
func (c *WaffleClient) Close() {
	if c == nil || c.remote == nil {
		return
	}
	c.remote.close()
}

// ImportSnapshot replaces the cached data with a JSON store.Snapshot. The
// viewer's seen state survives the replacement. Entries the views cannot use
// (no ID, duplicate ID, a video of an unknown conversation) are dropped.
func (c *WaffleClient) ImportSnapshot(data []byte) error {
	var snap store.Snapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return fmt.Errorf("mobile: snapshot: %w", err)
	}
	return c.store.Replace(snap)
}

// Today answers the Today screen for the viewer's time zone at nowMs.
func (c *WaffleClient) Today(nowMs int64, tz string) (*TodayView, error) {
	loc, err := loadLocation(tz)
	if err != nil {
		return nil, err
	}
	view := c.snapshotView()
	now := time.UnixMilli(nowMs)

	day := waffle.Today(view.snap.ViewerDID, view.dayConversations(), view.dayVideos(), now, loc)

	out := &TodayView{
		New:      NewWaffleList(),
		YourTurn: NewTurnList(),
		NextDue:  NewConversationList(),
		Recent:   NewWaffleList(),
	}
	for _, video := range day.New {
		if cached, ok := view.videos[video.ID]; ok {
			out.New.add(view.waffleAt(view.snap.Videos[cached], video.CreatedAt))
		}
	}
	for _, turn := range day.YourTurn {
		conversation, ok := view.convs[turn.ConversationID]
		if !ok {
			continue
		}
		out.YourTurn.add(&Turn{
			Conversation: view.conversation(conversation),
			PeerSent:     turn.PeerSent,
			SentCount:    int64(turn.SentCount),
			Total:        int64(turn.Total),
		})
	}
	out.Quiet = out.New.Len() == 0 && out.YourTurn.Len() == 0
	if next := day.NextDue; next != nil {
		out.NextDueMs = next.Day.UnixMilli()
		for _, id := range next.ConversationIDs {
			if conversation, ok := view.convs[id]; ok {
				out.NextDue.add(view.conversation(conversation))
			}
		}
	}
	for _, video := range view.recentFromOthers(8) {
		out.Recent.add(view.waffle(video))
	}
	return out, nil
}

// Conversations answers the Friends screen: every conversation in snapshot
// order, each with its newest waffle.
func (c *WaffleClient) Conversations() *ConversationList {
	view := c.snapshotView()
	out := NewConversationList()
	for _, conversation := range view.snap.Conversations {
		out.add(view.conversation(conversation))
	}
	return out
}

// Conversation answers one conversation's screen: the conversation and its
// rounds, newest round first, the current round always present.
func (c *WaffleClient) Conversation(id string, nowMs int64, tz string) (*ConversationDetail, error) {
	loc, err := loadLocation(tz)
	if err != nil {
		return nil, err
	}
	view := c.snapshotView()
	conversation, ok := view.convs[id]
	if !ok {
		return nil, fmt.Errorf("mobile: unknown conversation %q", id)
	}
	now := time.UnixMilli(nowMs)
	rounds := waffle.Rounds(dayConversation(conversation), view.roundVideos(id), now, loc)

	detail := &ConversationDetail{
		Conversation: view.conversation(conversation),
		Rounds:       NewRoundList(),
	}
	dueToday := waffle.IsDue(conversation.Days, now, loc)
	viewerPosted := false
	for _, round := range rounds {
		if round.Current {
			viewerPosted = hasAuthor(round, view.snap.ViewerDID)
		}
	}
	for _, round := range rounds {
		viewRound := &Round{
			StartMs: round.Start.UnixMilli(),
			Current: round.Current,
			Waffles: NewWaffleList(),
		}
		if round.Current {
			viewRound.MyTurnPending = dueToday && !viewerPosted
		}
		for _, video := range round.Videos {
			if cached, ok := view.videos[video.ID]; ok {
				viewRound.Waffles.add(view.waffleAt(view.snap.Videos[cached], video.CreatedAt))
			}
		}
		detail.Rounds.add(viewRound)
	}
	return detail, nil
}

// Unseen is what a conversation's New thumbnail opens: other members' unwatched
// waffles in the current round, oldest first so they play in the order they
// arrived.
func (c *WaffleClient) Unseen(conversationID string, nowMs int64, tz string) (*WaffleList, error) {
	loc, err := loadLocation(tz)
	if err != nil {
		return nil, err
	}
	view := c.snapshotView()
	conversation, ok := view.convs[conversationID]
	if !ok {
		return nil, fmt.Errorf("mobile: unknown conversation %q", conversationID)
	}
	now := time.UnixMilli(nowMs)
	start := waffle.CurrentRoundStart(conversation.Days, now, loc)
	members := view.members[conversation.ID]

	var unseen []store.Video
	for _, i := range view.byConversation[conversation.ID] {
		video := view.snap.Videos[i]
		if video.AuthorDID == view.snap.ViewerDID {
			continue
		}
		if _, ok := members[video.AuthorDID]; !ok {
			continue
		}
		if c.store.Seen(video.ID) {
			continue
		}
		// createdAt is client-declared, so the day rules treat a future time as
		// now; the round boundary reads the same value.
		if clampedCreatedAt(video, now).Before(start) {
			continue
		}
		unseen = append(unseen, video)
	}
	oldestFirst(unseen)

	out := NewWaffleList()
	for _, video := range unseen {
		out.add(view.waffleAt(video, clampedCreatedAt(video, now)))
	}
	return out, nil
}

// MarkSeen records waffles as watched. It is how the player clears New.
func (c *WaffleClient) MarkSeen(ids *StringList) error {
	if c == nil || c.store == nil || ids == nil || ids.Len() == 0 {
		return nil
	}
	return c.store.MarkSeen(ids.items)
}

// Waffle returns one waffle by ID, or nil when the cache does not know it.
func (c *WaffleClient) Waffle(id string) *Waffle {
	view := c.snapshotView()
	video, ok := view.videos[id]
	if !ok {
		return nil
	}
	return view.waffle(view.snap.Videos[video])
}

// Waffles returns the waffles of ids in the order given, skipping IDs the cache
// does not know. It is how the player turns its playlist into waffles.
func (c *WaffleClient) Waffles(ids *StringList) *WaffleList {
	view := c.snapshotView()
	out := NewWaffleList()
	for i := 0; i < ids.Len(); i++ {
		if video, ok := view.videos[ids.Get(i)]; ok {
			out.add(view.waffle(view.snap.Videos[video]))
		}
	}
	return out
}

// AddLocalWaffle adds a waffle the viewer just recorded on this device, stored
// at localPath in the app's files, and returns it. Its author is the viewer, its
// media kind is "local" and its ID is fresh, so it is the viewer's own waffle
// everywhere the views read one: it leaves Your turn straight away.
//
// Temporary until PrepareSend: the recording has no record and no blob, so the
// cache entry and the file are the only copies. A duration or aspect ratio
// outside the ranges the record rules keep is stored as zero, since both are
// cosmetic.
func (c *WaffleClient) AddLocalWaffle(conversationID, localPath string, createdAtMs, durationMs, aspectWidth, aspectHeight int64) (*Waffle, error) {
	view := c.snapshotView()
	if _, ok := view.convs[conversationID]; !ok {
		return nil, fmt.Errorf("mobile: unknown conversation %q", conversationID)
	}
	if _, ok := view.members[conversationID][view.snap.ViewerDID]; !ok {
		return nil, fmt.Errorf("mobile: the viewer is not a member of %q", conversationID)
	}
	if strings.TrimSpace(localPath) == "" {
		return nil, fmt.Errorf("mobile: AddLocalWaffle needs the file's path")
	}
	if createdAtMs <= 0 {
		return nil, fmt.Errorf("mobile: AddLocalWaffle needs a created time, got %d", createdAtMs)
	}

	width, height := waffle.CleanAspect(aspectWidth, aspectHeight)
	video := store.Video{
		ID:             "local:" + rand.Text(),
		ConversationID: conversationID,
		AuthorDID:      view.snap.ViewerDID,
		CreatedAt:      time.UnixMilli(createdAtMs).UTC(),
		DurationMs:     waffle.CleanDurationMs(durationMs),
		AspectWidth:    width,
		AspectHeight:   height,
		MediaKind:      store.MediaKindLocal,
		LocalPath:      localPath,
	}
	if err := c.store.AddVideo(video); err != nil {
		return nil, err
	}
	// The viewer's own recording is never a new waffle to watch.
	if err := c.store.MarkSeen([]string{video.ID}); err != nil {
		return nil, err
	}
	return view.waffle(video), nil
}

// Person returns a person by DID, or nil when the snapshot does not know them.
func (c *WaffleClient) Person(did string) *Person {
	view := c.snapshotView()
	person, ok := view.people[did]
	if !ok {
		return nil
	}
	return personView(person)
}

// Waffle is one video as the apps show and play it.
type Waffle struct {
	ID             string
	ConversationID string
	AuthorDID      string
	CreatedAtMs    int64
	DurationMs     int64
	AspectWidth    int64
	AspectHeight   int64
	// MediaKind is "plain", "encrypted", "unknown" or "local". Only plain
	// media has blob references and can be played; local media is a recording
	// that lives on this device only (see AddLocalWaffle).
	MediaKind string
	VideoCID  string
	PosterCID string
	// LocalPath is the app's copy of the media on this device, if it has one.
	LocalPath string
	Seen      bool
}

// Person is one account as the apps show it.
type Person struct {
	DID         string
	Handle      string
	DisplayName string
	// TimeZone is the person's IANA zone, exactly as their profile gave it,
	// which may not parse. No view reads it yet; one that does must treat an
	// unparseable zone as UTC.
	TimeZone   string
	AvatarPath string
	// AvatarCID is the person's Sippy profile avatar blob CID, when set.
	AvatarCID string
	// AvatarURL is their public Bluesky avatar URL, used when they have no
	// Sippy profile.
	AvatarURL string
}

// Conversation is a conversation as the apps show it.
type Conversation struct {
	ID string
	// Kind is "group" or "direct".
	Kind string
	// DisplayName follows the core's title rules: a 1:1 is its peer's display
	// name (their handle when blank), an untitled group is "Untitled group".
	DisplayName string
	OwnerDID    string
	// Members are the other members, the viewer excluded, in snapshot order.
	Members *PersonList
	// DaysMask is the weekday schedule as bits, bit 0 Sunday through bit 6
	// Saturday, with the core's default standing in for an empty schedule.
	DaysMask int64
	SinceMs  int64
	// Latest is the newest waffle of any current member, or nil.
	Latest *Waffle
}

// Turn is how far into its current round a conversation is.
type Turn struct {
	Conversation *Conversation
	// PeerSent is whether the peer of a 1:1 sent in the current round; it is
	// always false for a group.
	PeerSent bool
	// SentCount is how many members sent in the current round; Total counts
	// every member, the viewer included.
	SentCount int64
	Total     int64
}

// Round is one due day's waffles, newest first.
type Round struct {
	StartMs int64
	Current bool
	Waffles *WaffleList
	// MyTurnPending is set on the current round when the conversation is due
	// today and the viewer has not posted in it yet.
	MyTurnPending bool
}

// TodayView is the Today screen's state at one moment.
type TodayView struct {
	// New is unseen waffles by others in their current round, newest first.
	New *WaffleList
	// YourTurn is the conversations due today with no waffle from the viewer in
	// the current round.
	YourTurn *TurnList
	// Quiet is true when New and YourTurn are both empty.
	Quiet bool
	// NextDueMs is when something is next due, or 0 when nothing is in the
	// coming week. NextDue lists the conversations due then.
	NextDueMs int64
	NextDue   *ConversationList
	// Recent is the newest waffles from others of any round, up to eight, for
	// the quiet day's rewatch row.
	Recent *WaffleList
}

// ConversationDetail is one conversation's screen.
type ConversationDetail struct {
	Conversation *Conversation
	// Rounds are newest first and always include the current round.
	Rounds *RoundList
}

// StringList is a gomobile-friendly list of strings, used for input.
type StringList struct {
	items []string
}

// NewStringList makes an empty list.
func NewStringList() *StringList {
	return &StringList{}
}

// Add appends a string.
func (l *StringList) Add(s string) {
	l.items = append(l.items, s)
}

// Len reports how many strings the list holds.
func (l *StringList) Len() int {
	if l == nil {
		return 0
	}
	return len(l.items)
}

// Get returns the string at i, or "" when i is out of range.
func (l *StringList) Get(i int) string {
	if l == nil || i < 0 || i >= len(l.items) {
		return ""
	}
	return l.items[i]
}

// WaffleList is a gomobile-friendly list of waffles.
type WaffleList struct {
	items []*Waffle
}

// NewWaffleList makes an empty list.
func NewWaffleList() *WaffleList {
	return &WaffleList{}
}

func (l *WaffleList) add(w *Waffle) {
	l.items = append(l.items, w)
}

// Len reports how many waffles the list holds.
func (l *WaffleList) Len() int {
	if l == nil {
		return 0
	}
	return len(l.items)
}

// Get returns the waffle at i, or nil when i is out of range.
func (l *WaffleList) Get(i int) *Waffle {
	if l == nil || i < 0 || i >= len(l.items) {
		return nil
	}
	return l.items[i]
}

// PersonList is a gomobile-friendly list of people.
type PersonList struct {
	items []*Person
}

// NewPersonList makes an empty list.
func NewPersonList() *PersonList {
	return &PersonList{}
}

func (l *PersonList) add(p *Person) {
	l.items = append(l.items, p)
}

// Len reports how many people the list holds.
func (l *PersonList) Len() int {
	if l == nil {
		return 0
	}
	return len(l.items)
}

// Get returns the person at i, or nil when i is out of range.
func (l *PersonList) Get(i int) *Person {
	if l == nil || i < 0 || i >= len(l.items) {
		return nil
	}
	return l.items[i]
}

// ConversationList is a gomobile-friendly list of conversations.
type ConversationList struct {
	items []*Conversation
}

// NewConversationList makes an empty list.
func NewConversationList() *ConversationList {
	return &ConversationList{}
}

func (l *ConversationList) add(c *Conversation) {
	l.items = append(l.items, c)
}

// Len reports how many conversations the list holds.
func (l *ConversationList) Len() int {
	if l == nil {
		return 0
	}
	return len(l.items)
}

// Get returns the conversation at i, or nil when i is out of range.
func (l *ConversationList) Get(i int) *Conversation {
	if l == nil || i < 0 || i >= len(l.items) {
		return nil
	}
	return l.items[i]
}

// TurnList is a gomobile-friendly list of turns.
type TurnList struct {
	items []*Turn
}

// NewTurnList makes an empty list.
func NewTurnList() *TurnList {
	return &TurnList{}
}

func (l *TurnList) add(t *Turn) {
	l.items = append(l.items, t)
}

// Len reports how many turns the list holds.
func (l *TurnList) Len() int {
	if l == nil {
		return 0
	}
	return len(l.items)
}

// Get returns the turn at i, or nil when i is out of range.
func (l *TurnList) Get(i int) *Turn {
	if l == nil || i < 0 || i >= len(l.items) {
		return nil
	}
	return l.items[i]
}

// RoundList is a gomobile-friendly list of rounds.
type RoundList struct {
	items []*Round
}

// NewRoundList makes an empty list.
func NewRoundList() *RoundList {
	return &RoundList{}
}

func (l *RoundList) add(r *Round) {
	l.items = append(l.items, r)
}

// Len reports how many rounds the list holds.
func (l *RoundList) Len() int {
	if l == nil {
		return 0
	}
	return len(l.items)
}

// Get returns the round at i, or nil when i is out of range.
func (l *RoundList) Get(i int) *Round {
	if l == nil || i < 0 || i >= len(l.items) {
		return nil
	}
	return l.items[i]
}

// snapshotView is one read of the cache, indexed for the views.
type snapshotView struct {
	client         *WaffleClient
	snap           store.Snapshot
	people         map[string]store.Person
	convs          map[string]store.Conversation
	members        map[string]map[string]struct{}
	videos         map[string]int
	byConversation map[string][]int
}

func (c *WaffleClient) snapshotView() *snapshotView {
	// Publish an immutable index once per snapshot. Concurrent readers can
	// finish using the previous one while a write invalidates it.
	c.indexMu.Lock()
	defer c.indexMu.Unlock()
	snap, revision := c.store.SnapshotSince(c.revision)
	if revision == c.revision {
		return c.index
	}
	view := &snapshotView{
		client:         c,
		snap:           snap,
		people:         make(map[string]store.Person, len(snap.People)),
		convs:          make(map[string]store.Conversation, len(snap.Conversations)),
		members:        make(map[string]map[string]struct{}, len(snap.Conversations)),
		videos:         make(map[string]int, len(snap.Videos)),
		byConversation: make(map[string][]int, len(snap.Conversations)),
	}
	for _, person := range snap.People {
		view.people[person.DID] = person
	}
	for _, conversation := range snap.Conversations {
		view.convs[conversation.ID] = conversation

		members := make(map[string]struct{}, len(conversation.MemberDIDs))
		for _, did := range conversation.MemberDIDs {
			members[did] = struct{}{}
		}
		view.members[conversation.ID] = members
	}
	for i, video := range snap.Videos {
		view.videos[video.ID] = i
		view.byConversation[video.ConversationID] = append(view.byConversation[video.ConversationID], i)
	}
	c.index, c.revision = view, revision
	return view
}

func (v *snapshotView) dayConversations() []waffle.DayConversation {
	out := make([]waffle.DayConversation, 0, len(v.snap.Conversations))
	for _, conversation := range v.snap.Conversations {
		out = append(out, dayConversation(conversation))
	}
	return out
}

// Rounds only buckets videos. The output waffles read live seen flags.
func (v *snapshotView) roundVideos(id string) []waffle.DayVideo {
	indices := v.byConversation[id]
	out := make([]waffle.DayVideo, 0, len(indices))
	for _, i := range indices {
		video := v.snap.Videos[i]
		out = append(out, waffle.DayVideo{ID: video.ID, ConversationID: video.ConversationID, AuthorDID: video.AuthorDID, CreatedAt: video.CreatedAt})
	}
	return out
}

func (v *snapshotView) dayVideos() []waffle.DayVideo {
	out := make([]waffle.DayVideo, 0, len(v.snap.Videos))
	for _, video := range v.snap.Videos {
		out = append(out, waffle.DayVideo{
			ID:             video.ID,
			ConversationID: video.ConversationID,
			AuthorDID:      video.AuthorDID,
			CreatedAt:      video.CreatedAt,
			Seen:           v.client.store.Seen(video.ID),
		})
	}
	return out
}

func (v *snapshotView) waffle(video store.Video) *Waffle {
	return v.waffleAt(video, video.CreatedAt)
}

// waffleAt builds a waffle with the created time the day rules used, so a view
// that clamped an untrusted future time does not display the raw one.
func (v *snapshotView) waffleAt(video store.Video, createdAt time.Time) *Waffle {
	return &Waffle{
		ID:             video.ID,
		ConversationID: video.ConversationID,
		AuthorDID:      video.AuthorDID,
		CreatedAtMs:    createdAt.UnixMilli(),
		DurationMs:     video.DurationMs,
		AspectWidth:    video.AspectWidth,
		AspectHeight:   video.AspectHeight,
		MediaKind:      video.MediaKind,
		VideoCID:       video.VideoCID,
		PosterCID:      video.PosterCID,
		LocalPath:      video.LocalPath,
		Seen:           v.client.store.Seen(video.ID),
	}
}

func (v *snapshotView) conversation(conversation store.Conversation) *Conversation {
	out := &Conversation{
		ID:       conversation.ID,
		Kind:     string(conversation.Kind),
		OwnerDID: conversation.OwnerDID,
		Members:  NewPersonList(),
		SinceMs:  conversation.Since.UnixMilli(),
	}
	peerName, peerHandle := "", ""
	for _, did := range conversation.MemberDIDs {
		if did == v.snap.ViewerDID {
			continue
		}
		person, ok := v.people[did]
		if !ok {
			continue
		}
		out.Members.add(personView(person))
		if peerName == "" && peerHandle == "" && conversation.Kind == waffle.KindDirect {
			peerName, peerHandle = person.DisplayName, person.Handle
		}
	}
	out.DisplayName = waffle.ConversationName(conversation.Kind, conversation.Title, peerName, peerHandle)
	for _, day := range waffle.EffectiveDays(conversation.Days) {
		out.DaysMask |= int64(1) << uint(day)
	}
	out.Latest = v.latest(conversation)
	return out
}

// latest is the conversation's newest waffle by a current member, so a video
// left behind by someone who left no longer shows on Friends.
func (v *snapshotView) latest(conversation store.Conversation) *Waffle {
	members := v.members[conversation.ID]
	found := false
	var newest store.Video
	for _, i := range v.byConversation[conversation.ID] {
		video := v.snap.Videos[i]
		if _, ok := members[video.AuthorDID]; !ok {
			continue
		}
		if !found || newer(video, newest) {
			newest = video
			found = true
		}
	}
	if !found {
		return nil
	}
	return v.waffle(newest)
}

// recentFromOthers is the newest waffles of any round, by current members other
// than the viewer, for the quiet day's rewatch row.
func (v *snapshotView) recentFromOthers(limit int) []store.Video {
	videos := make([]store.Video, 0, len(v.snap.Videos))
	for _, video := range v.snap.Videos {
		if video.AuthorDID == v.snap.ViewerDID {
			continue
		}
		members, ok := v.members[video.ConversationID]
		if !ok {
			continue
		}
		if _, ok := members[video.AuthorDID]; !ok {
			continue
		}
		videos = append(videos, video)
	}
	newestFirst(videos)
	if len(videos) > limit {
		videos = videos[:limit]
	}
	return videos
}

func dayConversation(conversation store.Conversation) waffle.DayConversation {
	return waffle.DayConversation{
		ID:         conversation.ID,
		Kind:       conversation.Kind,
		MemberDIDs: conversation.MemberDIDs,
		Days:       conversation.Days,
	}
}

func personView(person store.Person) *Person {
	return &Person{
		DID:         person.DID,
		Handle:      person.Handle,
		DisplayName: person.DisplayName,
		TimeZone:    person.TimeZone,
		AvatarPath:  person.AvatarPath,
		AvatarCID:   person.AvatarCID,
		AvatarURL:   person.AvatarURL,
	}
}

func loadLocation(tz string) (*time.Location, error) {
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return nil, fmt.Errorf("mobile: time zone %q: %w", tz, err)
	}
	return loc, nil
}

// hasAuthor reports whether a round holds a video by did.
func hasAuthor(round waffle.Round, did string) bool {
	for _, video := range round.Videos {
		if video.AuthorDID == did {
			return true
		}
	}
	return false
}

// clampedCreatedAt is the core's rule for an untrusted createdAt: a record
// created after now counts as created at now.
func clampedCreatedAt(video store.Video, now time.Time) time.Time {
	if video.CreatedAt.After(now) {
		return now
	}
	return video.CreatedAt
}

// newer is the core's feed order: newest first, equal times by ID descending.
func newer(a, b store.Video) bool {
	if !a.CreatedAt.Equal(b.CreatedAt) {
		return a.CreatedAt.After(b.CreatedAt)
	}
	return a.ID > b.ID
}

func older(a, b store.Video) bool {
	if !a.CreatedAt.Equal(b.CreatedAt) {
		return a.CreatedAt.Before(b.CreatedAt)
	}
	return a.ID < b.ID
}

func newestFirst(videos []store.Video) {
	sort.SliceStable(videos, func(i, j int) bool { return newer(videos[i], videos[j]) })
}

func oldestFirst(videos []store.Video) {
	sort.SliceStable(videos, func(i, j int) bool { return older(videos[i], videos[j]) })
}

// coreVersion is the bundled core version the native apps display.
const coreVersion = "0.1.0"

// VideoInfo is the flat form of a waffle.VideoRecord the apps can consume
// without touching Go types.
type VideoInfo struct {
	CreatedAt string
	// MediaKind is "plain", "encrypted" or "unknown". Only plain media has
	// blob references to play.
	MediaKind    string
	VideoCID     string
	VideoSize    int64
	PosterCID    string
	DurationMs   int64
	AspectWidth  int64
	AspectHeight int64
	// SegmentCount is the number of encrypted segments; zero for other media.
	SegmentCount int64
	// Playable reports whether this build can play the media: plain media with
	// a valid video blob, or encrypted media of the scheme the core implements.
	Playable bool
}

// Version reports the bundled core version.
func Version() string {
	return coreVersion
}

// CIDForRaw returns the raw CIDv1 of data.
func CIDForRaw(data []byte) (string, error) {
	return blob.CIDForRaw(bytes.NewReader(data))
}

// ParseVideoRecord decodes an app.sippy.temp.video record from untrusted
// repository data and flattens it for the apps. Media the core cannot play is
// returned with MediaKind set and Playable false, not as an error.
func ParseVideoRecord(raw []byte) (*VideoInfo, error) {
	var record waffle.VideoRecord
	if err := json.Unmarshal(raw, &record); err != nil {
		return nil, err
	}
	if err := record.Validate(); err != nil {
		return nil, fmt.Errorf("mobile: %w", err)
	}
	info := &VideoInfo{
		CreatedAt:    record.CreatedAt,
		MediaKind:    record.Media.Kind,
		DurationMs:   record.DurationMs,
		SegmentCount: int64(len(record.Media.Segments)),
		Playable:     record.Media.Playable(),
	}
	if record.AspectRatio != nil {
		info.AspectWidth = record.AspectRatio.Width
		info.AspectHeight = record.AspectRatio.Height
	}
	if record.Media.Kind == waffle.MediaKindPlain {
		info.VideoCID = record.Media.Video.Ref.Link
		info.VideoSize = record.Media.Video.Size
		if record.Media.Poster != nil {
			info.PosterCID = record.Media.Poster.Ref.Link
		}
	}
	return info, nil
}

// LoadSample replaces the cache with the demo data from design/ui-build.md,
// built from nowMs in tz.
func (c *WaffleClient) LoadSample(viewerDID, viewerHandle string, nowMs int64, tz string) error {
	loc, err := loadLocation(tz)
	if err != nil {
		return err
	}
	snap, seen := mobiledemo.Snapshot(viewerDID, viewerHandle, time.UnixMilli(nowMs), tz, loc)
	if err := c.store.Replace(snap); err != nil {
		return err
	}
	// The demo's seen flags are cache state, like a player's, not snapshot data.
	return c.store.MarkSeen(seen)
}

// Keyring is a gomobile-bindable handle to a user's unlocked identity-tied
// post-quantum account keys. Private key bytes stay inside Go.
type Keyring struct {
	inner *keys.Keyring
}

// RecoveryBackup bundles a sealed personal-space keyBackup record JSON and the
// freshly generated 32-byte recovery key to store in the OS password manager.
type RecoveryBackup struct {
	BackupJSON  []byte
	RecoveryKey []byte
}

// GenerateKeyring creates a new Keyring with one fresh hybrid ML-KEM-768 + X25519 keypair.
func GenerateKeyring() (*Keyring, error) {
	inner, err := keys.GenerateKeyring()
	if err != nil {
		return nil, err
	}
	return &Keyring{inner: inner}, nil
}

// ActiveKeyID returns the keyId of the active (newest) account key.
func (k *Keyring) ActiveKeyID() string {
	if k == nil || k.inner == nil {
		return ""
	}
	return k.inner.ActiveKeyID()
}

// Rotate generates a fresh hybrid PQ keypair, marks the previous active key as
// revoked for new wraps, and retains all previous private keys so past videos
// remain playable.
func (k *Keyring) Rotate() error {
	if k == nil || k.inner == nil {
		return errors.New("mobile: nil keyring")
	}
	return k.inner.Rotate()
}

// DeclarationJSON encodes an app.sippy.temp.declaration record for the user's
// public repo.
func (k *Keyring) DeclarationJSON() ([]byte, error) {
	if k == nil || k.inner == nil {
		return nil, errors.New("mobile: nil keyring")
	}
	return k.inner.DeclarationJSON()
}

// MemberKeyJSON encodes an app.sippy.temp.memberKey record for an in-space
// key override (or privacy-maximalist accounts without a public declaration).
func (k *Keyring) MemberKeyJSON() ([]byte, error) {
	if k == nil || k.inner == nil {
		return nil, errors.New("mobile: nil keyring")
	}
	return k.inner.MemberKeyJSON()
}

// SealBackupWithRecovery generates a 256-bit recovery key and returns the
// encrypted personal-space keyBackup record JSON alongside it.
func (k *Keyring) SealBackupWithRecovery(userDID string) (*RecoveryBackup, error) {
	if k == nil || k.inner == nil {
		return nil, errors.New("mobile: nil keyring")
	}
	backup, err := k.inner.SealBackupWithRecovery(userDID)
	if err != nil {
		return nil, err
	}
	return &RecoveryBackup{BackupJSON: backup.BackupJSON, RecoveryKey: backup.RecoveryKey}, nil
}

// SealBackupWithPassphrase seals the keyring under a user passphrase with
// Argon2id and returns the personal-space keyBackup record JSON.
func (k *Keyring) SealBackupWithPassphrase(userDID, passphrase string) ([]byte, error) {
	if k == nil || k.inner == nil {
		return nil, errors.New("mobile: nil keyring")
	}
	return k.inner.SealBackupWithPassphrase(userDID, passphrase)
}

// OpenKeyringWithRecovery decrypts a recovery-key-protected keyBackup record JSON.
func OpenKeyringWithRecovery(userDID string, recoveryKey, backupJSON []byte) (*Keyring, error) {
	inner, err := keys.OpenKeyringWithRecovery(userDID, recoveryKey, backupJSON)
	if err != nil {
		return nil, err
	}
	return &Keyring{inner: inner}, nil
}

// OpenKeyringWithPassphrase decrypts an Argon2id passphrase-protected keyBackup record JSON.
func OpenKeyringWithPassphrase(userDID, passphrase string, backupJSON []byte) (*Keyring, error) {
	inner, err := keys.OpenKeyringWithPassphrase(userDID, passphrase, backupJSON)
	if err != nil {
		return nil, err
	}
	return &Keyring{inner: inner}, nil
}

// WrapVideoKey wraps a 32-byte per-video CEK for the recipients listed in
// recipientsJSON (`[{"did":"did:plc:...","key":<PublicKeyEntry JSON>}]`) and
// returns the UTF-8 JSON envelope blob ready for UploadBlob.
func WrapVideoKey(spaceURI, authorDID, rkey string, cek, recipientsJSON []byte) ([]byte, error) {
	return keys.WrapVideoKey(spaceURI, authorDID, rkey, cek, recipientsJSON)
}

// UnwrapVideoKey opens a per-video PQ envelope blob using this unlocked Keyring.
func (k *Keyring) UnwrapVideoKey(spaceURI, authorDID, rkey, viewerDID string, envelopeJSON []byte) ([]byte, error) {
	if k == nil || k.inner == nil {
		return nil, errors.New("mobile: nil keyring")
	}
	return k.inner.UnwrapVideoKey(spaceURI, authorDID, rkey, viewerDID, envelopeJSON)
}

// SelectActiveKeyJSON applies waffle.SelectActiveKey to optional memberKey and
// declaration record JSONs and returns the chosen PublicKeyEntry JSON (or empty
// bytes when no usable key exists).
func SelectActiveKeyJSON(memberKeyJSON, declarationJSON []byte) ([]byte, error) {
	return keys.SelectActiveKeyJSON(memberKeyJSON, declarationJSON)
}

// ResolveSettingsJSON applies waffle.ResolveSettings (latest-wins with DID
// tie-break) to a JSON array of `{"did":"...","record":{...}}` entries and
// returns the winning SettingsRecord JSON (or empty bytes when none are valid).
func ResolveSettingsJSON(entriesJSON []byte) ([]byte, error) {
	return keys.ResolveSettingsJSON(entriesJSON)
}

func (k *Keyring) publicEntries() []waffle.PublicKeyEntry {
	if k == nil || k.inner == nil {
		return nil
	}
	return k.inner.PublicEntries()
}

// Errors a player can tell apart.
var (
	// ErrSegmentIndex means the segment index is outside the record's list.
	ErrSegmentIndex = mobmedia.ErrSegmentIndex
	// ErrBlobCID means a blob file's content does not hash to the CID the
	// record names.
	ErrBlobCID = mobmedia.ErrBlobCID
	// ErrBlobSize means a blob file is not the size the record declares.
	ErrBlobSize = mobmedia.ErrBlobSize
)

// MediaSource is the player's view of one encrypted waffle: the timeline the
// record describes and the plain fMP4 bytes behind it.
type MediaSource struct {
	inner *mobmedia.MediaSource
}

// OpenEncryptedMedia validates an app.sippy.temp.video record and opens the
// encrypted media it names from blobDir.
func OpenEncryptedMedia(recordJSON []byte, blobDir string, key []byte) (*MediaSource, error) {
	src, err := mobmedia.OpenEncryptedMedia(recordJSON, blobDir, key)
	if err != nil {
		return nil, err
	}
	return &MediaSource{inner: src}, nil
}

// OpenEncryptedMediaWithKeyring validates a record, unwraps its CEK with
// keyring and opens the MediaSource.
func OpenEncryptedMediaWithKeyring(recordJSON []byte, blobDir, spaceURI, authorDID, rkey, viewerDID string, keyring *Keyring) (*MediaSource, error) {
	if keyring == nil {
		return nil, errors.New("mobile: keyring is required")
	}
	src, err := mobmedia.OpenEncryptedMediaWithKeyring(recordJSON, blobDir, spaceURI, authorDID, rkey, viewerDID, keyring)
	if err != nil {
		return nil, err
	}
	return &MediaSource{inner: src}, nil
}

func newMediaSource(record waffle.VideoRecord, blobDir string, key []byte, fetcher func(ref spaces.BlobRef) ([]byte, error)) (*MediaSource, error) {
	src, err := mobmedia.NewSource(record, blobDir, key, fetcher)
	if err != nil {
		return nil, err
	}
	return &MediaSource{inner: src}, nil
}

func readLocalBlob(blobDir string, ref spaces.BlobRef) ([]byte, error) {
	return mobmedia.ReadLocal(blobDir, ref)
}

func writeBlobAtomic(dir, cid string, data []byte) error {
	return mobmedia.WriteBlobAtomic(dir, cid, data)
}

// SegmentCount is the number of segments in play order.
func (m *MediaSource) SegmentCount() int { return m.inner.SegmentCount() }

// SegmentDurationMs is segment i's duration, or 0 when out of range.
func (m *MediaSource) SegmentDurationMs(i int) int64 { return m.inner.SegmentDurationMs(i) }

// SegmentStartMs is segment i's start, or 0 when out of range.
func (m *MediaSource) SegmentStartMs(i int) int64 { return m.inner.SegmentStartMs(i) }

// DurationMs is the whole clip's duration.
func (m *MediaSource) DurationMs() int64 { return m.inner.DurationMs() }

// SegmentAt is the index of the segment covering positionMs.
func (m *MediaSource) SegmentAt(positionMs int64) int { return m.inner.SegmentAt(positionMs) }

// CodecInit returns the decrypted fragmented-MP4 init.
func (m *MediaSource) CodecInit() ([]byte, error) { return m.inner.CodecInit() }

// Segment returns decrypted segment i.
func (m *MediaSource) Segment(i int) ([]byte, error) { return m.inner.Segment(i) }

// HasMetadata reports whether the record carries an encrypted metadata blob.
func (m *MediaSource) HasMetadata() bool {
	return m != nil && m.inner != nil && m.inner.HasMetadata()
}

// MetadataJSON reads, verifies and decrypts the optional kind-4 metadata blob.
func (m *MediaSource) MetadataJSON() ([]byte, error) {
	if m == nil || m.inner == nil {
		return nil, nil
	}
	return m.inner.MetadataJSON()
}

// TranscriptSnippetAt returns the transcript utterance covering positionMs.
func (m *MediaSource) TranscriptSnippetAt(positionMs int64) (string, error) {
	if m == nil || m.inner == nil {
		return "", nil
	}
	return m.inner.TranscriptSnippetAt(positionMs)
}

// FormatReplySnippet formats a timestamped reply quote.
func (m *MediaSource) FormatReplySnippet(positionMs int64) (string, error) {
	if m == nil || m.inner == nil {
		return "", nil
	}
	return m.inner.FormatReplySnippet(positionMs)
}

// FormatNoteReply formats a viewer's timestamped note.
func (m *MediaSource) FormatNoteReply(positionMs int64, sender, note string) (string, error) {
	if m == nil || m.inner == nil {
		return "", nil
	}
	return m.inner.FormatNoteReply(positionMs, sender, note)
}

// DemoMediaKey is the fixed content key of the committed demo fixture.
func DemoMediaKey() []byte { return mobmedia.DemoMediaKey() }

// Profile is the gomobile-bindable view of a Sippy or Bluesky profile.
type Profile struct {
	DID         string
	Handle      string
	DisplayName string
	TimeZone    string
	AvatarCID   string
	AvatarURL   string
	UpdatedAtMs int64
	FromBluesky bool
}

// ProfileClient reads and writes public Sippy profile records and looks up
// Bluesky profiles for optional import.
type ProfileClient struct {
	spaces *spaces.Client
	social *social.Client
	inner  *account.ProfileClient
}

// NewProfileClient returns a ProfileClient backed by the core's SSRF-guarded
// HTTPS-only transport and identity resolver.
func NewProfileClient() (*ProfileClient, error) {
	inner, err := account.NewProfileClient()
	if err != nil {
		return nil, err
	}
	return &ProfileClient{inner: inner}, nil
}

func (c *ProfileClient) accountClient() *account.ProfileClient {
	if c == nil {
		return nil
	}
	if c.inner != nil {
		return c.inner
	}
	return account.NewProfileClientWith(c.spaces, c.social)
}

func profileFromAccount(p *account.Profile) *Profile {
	if p == nil {
		return nil
	}
	return &Profile{
		DID:         p.DID,
		Handle:      p.Handle,
		DisplayName: p.DisplayName,
		TimeZone:    p.TimeZone,
		AvatarCID:   p.AvatarCID,
		AvatarURL:   p.AvatarURL,
		UpdatedAtMs: p.UpdatedAtMs,
		FromBluesky: p.FromBluesky,
	}
}

func sessionToAccount(s *Session) *account.Session {
	if s == nil {
		return nil
	}
	return &account.Session{
		DID:           s.DID,
		PDSURL:        s.PDSURL,
		Issuer:        s.Issuer,
		ClientID:      s.ClientID,
		Scope:         s.Scope,
		AccessToken:   s.AccessToken,
		RefreshToken:  s.RefreshToken,
		ExpiresAtUnix: s.ExpiresAtUnix,
		DPoPNonce:     s.DPoPNonce,
	}
}

func sessionFromAccount(s account.Session) Session {
	return Session{
		DID:           s.DID,
		PDSURL:        s.PDSURL,
		Issuer:        s.Issuer,
		ClientID:      s.ClientID,
		Scope:         s.Scope,
		AccessToken:   s.AccessToken,
		RefreshToken:  s.RefreshToken,
		ExpiresAtUnix: s.ExpiresAtUnix,
		DPoPNonce:     s.DPoPNonce,
	}
}

// FetchProfile reads did's public app.sippy.temp.profile record.
func (c *ProfileClient) FetchProfile(did string) (*Profile, error) {
	p, err := c.accountClient().FetchProfile(did)
	if err != nil {
		return nil, err
	}
	return profileFromAccount(p), nil
}

// PreviewBlueskyImport returns the public Bluesky profile for actor.
func (c *ProfileClient) PreviewBlueskyImport(actor string) (*Profile, error) {
	p, err := c.accountClient().PreviewBlueskyImport(actor)
	if err != nil {
		return nil, err
	}
	return profileFromAccount(p), nil
}

// SaveProfile validates and writes the user's public app.sippy.temp.profile record.
func (c *ProfileClient) SaveProfile(session *Session, signer DPoPSigner, displayName, timeZone string, avatarBytes []byte, avatarMime string) (*Profile, error) {
	p, err := c.accountClient().SaveProfile(sessionToAccount(session), signer, displayName, timeZone, avatarBytes, avatarMime)
	if err != nil {
		return nil, err
	}
	return profileFromAccount(p), nil
}

// SaveProfileWithCoordinator refreshes the session via coord when needed and saves the profile.
func (c *ProfileClient) SaveProfileWithCoordinator(coord *SessionCoordinator, displayName, timeZone string, avatarBytes []byte, avatarMime string, removeAvatar bool) (*Profile, error) {
	if coord == nil {
		return nil, fmt.Errorf("mobile: session coordinator is required: %w", oauth.ErrInvalidInput)
	}
	p, err := c.accountClient().SaveProfileWithCoordinator(coordinatorAdapter{sc: coord}, displayName, timeZone, avatarBytes, avatarMime, removeAvatar)
	if err != nil {
		return nil, err
	}
	return profileFromAccount(p), nil
}

// SocialClient queries public ATProto AppView endpoints (Bluesky's public
// AppView) for handle autocomplete, optional profile display metadata, and
// opt-in follow-graph discovery.
type SocialClient struct {
	inner *account.SocialClient
}

// NewSocialClient returns a SocialClient backed by the core's SSRF-guarded
// HTTPS-only transport.
func NewSocialClient() (*SocialClient, error) {
	inner, err := account.NewSocialClient()
	if err != nil {
		return nil, err
	}
	return &SocialClient{inner: inner}, nil
}

// SearchHandlesJSON returns a JSON array of Actor suggestions for handle typeahead.
func (c *SocialClient) SearchHandlesJSON(query string, limit int) ([]byte, error) {
	return c.inner.SearchHandlesJSON(query, limit)
}

// FetchProfileJSON returns an actor's public profile metadata as JSON.
func (c *SocialClient) FetchProfileJSON(actor string) ([]byte, error) {
	return c.inner.FetchProfileJSON(actor)
}

// FetchFollowsJSON returns one page of an actor's Bluesky follows as JSON.
func (c *SocialClient) FetchFollowsJSON(actor, cursor string, limit int) ([]byte, error) {
	return c.inner.FetchFollowsJSON(actor, cursor, limit)
}

// SetDevNetwork points OAuth clients created from now on at a development AT
// Protocol network.
func SetDevNetwork(proxyURL string, caPEM []byte, plcURL string) error {
	return netcfg.SetDevNetwork(proxyURL, caPEM, plcURL)
}

// SetDNSServers tells the core which DNS servers the device is using.
func SetDNSServers(servers string) error { return netcfg.SetDNSServers(servers) }

func devNetworkConfig() (transport.Options, string) { return netcfg.Config() }

func lookupTXT(ctx context.Context, name string) ([]string, error) {
	return netcfg.LookupTXT(ctx, name)
}

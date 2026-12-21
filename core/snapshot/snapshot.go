// Package snapshot holds the shared shape of Waffle's local cache snapshot.
//
// It is a separate package so the cache (core/store) and the network sync
// engine (core/waffle) can both build the same Snapshot types without an
// import cycle. The core/store package aliases these types, so callers still
// use store.Snapshot, store.Conversation and so on.
package snapshot

import "time"

const (
	// SnapshotVersion is the only snapshot format this build reads and writes.
	SnapshotVersion = 1
	// MediaKindLocal is a waffle that only exists on this device: the viewer
	// just recorded it and it has not been published yet.
	MediaKindLocal = "local"
)

// Snapshot is everything the core knows at one point in time, as the apps read
// it.
type Snapshot struct {
	Version       int            `json:"version"`
	ViewerDID     string         `json:"viewerDid"`
	People        []Person       `json:"people"`
	Conversations []Conversation `json:"conversations"`
	Videos        []Video        `json:"videos"`
}

// Person is one account as the views show it.
type Person struct {
	DID         string `json:"did"`
	Handle      string `json:"handle"`
	DisplayName string `json:"displayName"`
	TimeZone    string `json:"timeZone"`
	AvatarPath  string `json:"avatarPath"`
	// AvatarCID is the CID of the avatar blob in the person's Sippy profile.
	AvatarCID string `json:"avatarCid,omitempty"`
	// AvatarURL is the public Bluesky avatar URL used when no Sippy profile
	// (and therefore no Sippy avatar blob) exists.
	AvatarURL string `json:"avatarUrl,omitempty"`
}

// Conversation is one Waffle conversation as the views see it.
type Conversation struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"`
	Title    string `json:"title"`
	OwnerDID string `json:"ownerDid"`
	// MemberDIDs are the current members, the viewer included.
	MemberDIDs []string `json:"memberDids"`
	// Days are the weekdays a waffle is due; empty means the default schedule.
	Days  []time.Weekday `json:"days"`
	Since time.Time      `json:"since"`
}

// Video is one waffle as the views see it.
type Video struct {
	ID             string    `json:"id"`
	ConversationID string    `json:"conversationId"`
	AuthorDID      string    `json:"authorDid"`
	CreatedAt      time.Time `json:"createdAt"`
	DurationMs     int64     `json:"durationMs"`
	AspectWidth    int64     `json:"aspectWidth"`
	AspectHeight   int64     `json:"aspectHeight"`
	MediaKind      string    `json:"mediaKind"`
	VideoCID       string    `json:"videoCid"`
	PosterCID      string    `json:"posterCid"`
	LocalPath      string    `json:"localPath"`
}

// Clone returns a copy that shares no slices with the receiver, so a caller
// cannot mutate the cache through it.
func (s Snapshot) Clone() Snapshot {
	out := s
	out.People = append([]Person(nil), s.People...)
	if s.Conversations != nil {
		out.Conversations = make([]Conversation, len(s.Conversations))
		for i, conversation := range s.Conversations {
			conversation.MemberDIDs = append([]string(nil), conversation.MemberDIDs...)
			conversation.Days = append([]time.Weekday(nil), conversation.Days...)
			out.Conversations[i] = conversation
		}
	}
	out.Videos = append([]Video(nil), s.Videos...)
	return out
}

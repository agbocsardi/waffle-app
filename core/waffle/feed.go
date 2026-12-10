package waffle

import (
	"sort"
	"time"
)

// Video is one published app.waffle.temp.video record as the feed and unread
// rules see it.
type Video struct {
	// ID identifies the video in the feed.
	ID string
	// AuthorDID is the account that published the record.
	AuthorDID string
	// RKey is the space record key the record is published under.
	RKey string
	// CreatedAt is the record's createdAt.
	CreatedAt time.Time
}

// PendingUpload is an upload that is still being published. Its ID becomes the
// record key once it publishes.
type PendingUpload struct {
	ID        string
	AuthorDID string
	CreatedAt time.Time
}

// FeedEntry is one item of a conversation feed.
type FeedEntry struct {
	ID        string
	AuthorDID string
	CreatedAt time.Time
	// Published marks a published record. An entry that is not published is an
	// upload the app is still working on.
	Published bool
}

// MergeFeed merges published videos with unfinished uploads, newest first, ties
// broken by ID descending. Only current members' entries are shown. A published
// record is authoritative: an upload of the same author and record key is never
// shown beside its own record.
func MergeFeed(published []Video, pending []PendingUpload, memberDIDs []string) []FeedEntry {
	members := memberSet(memberDIDs)
	type timedEntry struct {
		at    time.Time
		entry FeedEntry
	}

	entries := make([]timedEntry, 0, len(published)+len(pending))
	seen := make(map[string]struct{}, len(published))
	for _, video := range published {
		if _, ok := members[video.AuthorDID]; !ok {
			continue
		}
		seen[publishedKey(video.AuthorDID, video.RKey)] = struct{}{}
		entries = append(entries, timedEntry{at: video.CreatedAt, entry: FeedEntry{
			ID:        video.ID,
			AuthorDID: video.AuthorDID,
			CreatedAt: video.CreatedAt,
			Published: true,
		}})
	}
	for _, upload := range pending {
		if _, ok := members[upload.AuthorDID]; !ok {
			continue
		}
		if _, ok := seen[publishedKey(upload.AuthorDID, upload.ID)]; ok {
			continue
		}
		entries = append(entries, timedEntry{at: upload.CreatedAt, entry: FeedEntry{
			ID:        upload.ID,
			AuthorDID: upload.AuthorDID,
			CreatedAt: upload.CreatedAt,
		}})
	}

	// Published entries were added first, so a stable sort keeps a record ahead
	// of an upload that is identical in time and ID.
	sort.SliceStable(entries, func(i, j int) bool {
		if !entries[i].at.Equal(entries[j].at) {
			return entries[i].at.After(entries[j].at)
		}
		return entries[i].entry.ID > entries[j].entry.ID
	})

	out := make([]FeedEntry, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.entry)
	}
	return out
}

// UnreadCount counts the videos a viewer has not seen: videos by other current
// members of the conversation, created after lastSeen (all of them when
// lastSeen is nil). A video whose author left the conversation no longer
// counts, and neither does the viewer's own.
//
// Timestamps compare as UTC instants at one-second resolution, as the web
// prototype did.
func UnreadCount(videos []Video, memberDIDs []string, viewerDID string, lastSeen *time.Time) int {
	members := memberSet(memberDIDs)

	var seenAt int64
	seen := false
	if lastSeen != nil {
		seenAt, seen = lastSeen.UTC().Truncate(time.Second).Unix(), true
	}

	count := 0
	for _, video := range videos {
		if video.AuthorDID == viewerDID {
			continue
		}
		if _, ok := members[video.AuthorDID]; !ok {
			continue
		}
		if seen && video.CreatedAt.UTC().Truncate(time.Second).Unix() <= seenAt {
			continue
		}
		count++
	}
	return count
}

func memberSet(dids []string) map[string]struct{} {
	set := make(map[string]struct{}, len(dids))
	for _, did := range dids {
		set[did] = struct{}{}
	}
	return set
}

// publishedKey identifies a record by its author and record key.
func publishedKey(authorDID, rkey string) string {
	return authorDID + "\n" + rkey
}

package synccore

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"tangled.org/agbocsardi.com/sippy/core/atproto/spaces"
	"tangled.org/agbocsardi.com/sippy/core/snapshot"
)

func (e *Engine) Sync(ctx context.Context, viewer spaces.Account) (*Result, error) {
	if err := e.validate(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(viewer.DID) == "" {
		return nil, errors.New("waffle: sync needs a viewer DID")
	}
	snap := snapshot.Snapshot{Version: snapshot.SnapshotVersion, ViewerDID: viewer.DID}
	seenIDs := make(map[string]struct{})
	peopleAdded := make(map[string]struct{})
	addPerson := func(did string) {
		if did == "" {
			return
		}
		if _, ok := peopleAdded[did]; ok {
			return
		}
		peopleAdded[did] = struct{}{}
		snap.People = append(snap.People, snapshot.Person{DID: did})
	}
	addPerson(viewer.DID)

	type bookmarkEntry struct {
		rkey string
		rec  BookmarkRecord
	}
	var bookmarks []bookmarkEntry
	readStates := make(map[string]ReadStateRecord)

	_, pcred, ok, err := e.personalCredential(ctx, viewer, false)
	if err != nil {
		return nil, fmt.Errorf("waffle: sync personal space: %w", err)
	}
	if ok {
		records, err := e.listAll(ctx, pcred, viewer.DID, CollectionBookmark)
		if err != nil && !ignorableSpaceError(err) {
			return nil, fmt.Errorf("waffle: sync bookmarks: %w", err)
		}
		for _, record := range records {
			rec, valid := decodeBookmark(record.Value)
			if !valid {
				continue
			}
			bookmarks = append(bookmarks, bookmarkEntry{rkey: record.RKey, rec: rec})
		}
		rsRecords, err := e.listAll(ctx, pcred, viewer.DID, CollectionReadState)
		if err != nil && !ignorableSpaceError(err) {
			return nil, fmt.Errorf("waffle: sync readState: %w", err)
		}
		for _, record := range rsRecords {
			if rec, valid := decodeReadState(record.Value); valid {
				readStates[record.RKey] = rec
			}
		}
	}

	for _, bm := range bookmarks {
		if bm.rec.Archived {
			continue
		}
		space, validSpace := CanonicalConversationSpace(bm.rec.Space)
		if !validSpace {
			continue
		}
		owner, _, _ := parseConversationSpace(space)
		hints := make([]string, 0, len(e.KnownMembers[space])+len(e.KnownMembers[bm.rec.Space])+len(bm.rec.MemberDIDs))
		hints = append(hints, e.KnownMembers[space]...)
		hints = append(hints, e.KnownMembers[bm.rec.Space]...)
		hints = append(hints, bm.rec.MemberDIDs...)
		var members []string
		isAtgrp := false
		if owner != viewer.DID && bm.rec.Kind != KindDirect {
			_, _, isGroup, gerr := e.lookupAtgrp(ctx, viewer, owner)
			if gerr != nil {
				if errors.Is(gerr, ErrPermissionDenied) || errors.Is(gerr, spaces.ErrForbidden) {
					continue
				}
				return nil, gerr
			}
			if isGroup {
				isAtgrp = true
				gm, merr := e.listAtgrpMembersStrict(ctx, viewer, owner)
				if merr != nil {
					if ignorableSpaceError(merr) {
						continue
					}
					return nil, merr
				}
				members = gm
			}
		}
		cred, err := e.PDS.GetSpaceCredential(ctx, viewer, space, e.Signer)
		if err != nil {
			if ignorableSpaceError(err) {
				continue
			}
			return nil, fmt.Errorf("waffle: sync space %s credential: %w", space, err)
		}
		if len(members) == 0 {
			members = e.discoverMembers(ctx, viewer, space, owner, cred, hints)
		}
		var settingsEntries []MemberSettings
		var conversationVideos []snapshot.Video

		for _, member := range members {
			addPerson(member)
			// Settings: any member may write one; all valid ones compete.
			settingsRecords, err := e.listAll(ctx, cred, member, CollectionSettings)
			if err != nil && !ignorableSpaceError(err) {
				return nil, fmt.Errorf("waffle: sync settings %s %s: %w", space, member, err)
			}
			for _, record := range settingsRecords {
				if rec, valid := decodeSettings(record.Value); valid {
					settingsEntries = append(settingsEntries, MemberSettings{DID: member, Record: rec})
				}
			}
			// Videos: decode and validate every record from untrusted repos.
			videoRecords, err := e.listAll(ctx, cred, member, CollectionVideo)
			if err != nil && !ignorableSpaceError(err) {
				return nil, fmt.Errorf("waffle: sync videos %s %s: %w", space, member, err)
			}
			for _, record := range videoRecords {
				rec, createdAt, valid := decodeVideoRecord(record.Value)
				if !valid {
					continue
				}
				videoCID, posterCID := videoBlobRefs(rec)
				video := snapshot.Video{
					ID:             videoID(space, member, record.RKey),
					ConversationID: space,
					AuthorDID:      member,
					CreatedAt:      createdAt,
					DurationMs:     rec.DurationMs,
					MediaKind:      rec.Media.Kind,
					VideoCID:       videoCID,
					PosterCID:      posterCID,
				}
				if rec.AspectRatio != nil {
					video.AspectWidth = rec.AspectRatio.Width
					video.AspectHeight = rec.AspectRatio.Height
				}
				conversationVideos = append(conversationVideos, video)
			}
		}

		settings, hasSettings := ResolveSettings(settingsEntries)
		title := ""
		var days []time.Weekday
		if hasSettings {
			title = settings.Title
			for _, day := range settings.Days {
				days = append(days, time.Weekday(day))
			}
		}
		kind := conversationKind(owner, members, title)
		if isAtgrp {
			kind = KindGroup
		} else if bm.rec.Kind != "" {
			kind = bm.rec.Kind
		}
		if kind == KindDirect {
			title = ""
		}
		since, _ := time.Parse(time.RFC3339Nano, bm.rec.JoinedAt)
		snap.Conversations = append(snap.Conversations, snapshot.Conversation{
			ID:         space,
			Kind:       kind,
			Title:      title,
			OwnerDID:   owner,
			MemberDIDs: members,
			Days:       days,
			Since:      since.UTC(),
		})
		snap.Videos = append(snap.Videos, conversationVideos...)

		if rs, ok := readStates[bm.rkey]; ok {
			if lastSeen, err := time.Parse(time.RFC3339Nano, rs.LastSeenAt); err == nil {
				lastSeen = lastSeen.UTC()
				for _, video := range conversationVideos {
					if !video.CreatedAt.After(lastSeen) {
						seenIDs[video.ID] = struct{}{}
					}
				}
			}
		}
	}

	seen := make([]string, 0, len(seenIDs))
	for id := range seenIDs {
		seen = append(seen, id)
	}
	sort.Strings(seen)
	e.hydrateProfiles(ctx, &snap)
	return &Result{Snapshot: snap, Seen: seen}, nil
}

// hydrateProfiles fills each person's public profile best-effort. A Sippy
// profile record wins; only a missing record falls back to Bluesky. Any error
// or invalid record leaves that person's profile fields blank so sync never
// fails because one friend's profile is broken or offline.
func (e *Engine) hydrateProfiles(ctx context.Context, snap *snapshot.Snapshot) {
	for i := range snap.People {
		if ctx.Err() != nil {
			return
		}
		person := &snap.People[i]
		if person.DID == "" {
			continue
		}
		var rec ProfileRecord
		_, err := e.PDS.GetPublicRecord(ctx, person.DID, ProfileCollection, ProfileRKey, &rec)
		if err == nil {
			if ValidateProfileRecord(rec) != nil {
				continue
			}
			person.DisplayName = rec.DisplayName
			person.TimeZone = rec.TimeZone
			if rec.Avatar != nil {
				person.AvatarCID = rec.Avatar.Ref.Link
			}
			continue
		}
		if !errors.Is(err, spaces.ErrNotFound) || e.Social == nil {
			continue
		}
		profile, serr := e.Social.GetProfile(ctx, person.DID)
		if serr != nil || profile.DID != person.DID {
			continue
		}
		mapped, avatarURL := ProfileFromBluesky(profile, "", e.now())
		person.Handle = profile.Handle
		person.DisplayName = mapped.DisplayName
		person.AvatarURL = avatarURL
	}
}

// FetchVideoRecord reads and validates one app.sippy.temp.video record from
// an untrusted space repository.

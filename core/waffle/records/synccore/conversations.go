package synccore

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"tangled.org/agbocsardi.com/sippy/core/atproto/spaces"
	"tangled.org/agbocsardi.com/sippy/core/groupkeys"
	"tangled.org/agbocsardi.com/sippy/core/snapshot"
	"tangled.org/agbocsardi.com/sippy/core/waffle/records"
)

var readStateLocks sync.Map // personal-space key -> *sync.Mutex

func (e *Engine) StartDirectSpace(ctx context.Context, actor spaces.Account, peerDID string, days []int) (snapshot.Conversation, error) {
	if err := e.validate(); err != nil {
		return snapshot.Conversation{}, err
	}
	if !IsValidDID(actor.DID) {
		return snapshot.Conversation{}, errors.New("waffle: StartDirectSpace needs a valid actor DID")
	}
	peerDID = strings.TrimSpace(peerDID)
	if !validMemberDID(peerDID) {
		return snapshot.Conversation{}, fmt.Errorf("waffle: invalid peer DID %q", peerDID)
	}
	if peerDID == actor.DID {
		return snapshot.Conversation{}, errors.New("waffle: cannot start a direct conversation with yourself")
	}

	personal, pcred, hasPersonal, err := e.personalCredential(ctx, actor, false)
	if err != nil {
		return snapshot.Conversation{}, fmt.Errorf("waffle: check personal space: %w", err)
	}
	if hasPersonal {
		records, lerr := e.listAll(ctx, pcred, actor.DID, CollectionBookmark)
		if lerr != nil && !ignorableSpaceError(lerr) {
			return snapshot.Conversation{}, fmt.Errorf("waffle: list bookmarks: %w", lerr)
		}
		for _, record := range records {
			bm, valid := decodeBookmark(record.Value)
			if !valid {
				continue
			}
			space, validSpace := CanonicalConversationSpace(bm.Space)
			if !validSpace {
				continue
			}
			ownerDID, _, _ := parseConversationSpace(space)
			matchesOwnerDirect := ownerDID == actor.DID && bm.Kind == KindDirect && bm.PeerDID == peerDID
			matchesPeerDirect := ownerDID == peerDID && (bm.Kind == KindDirect || (bm.Kind == "" && bm.PeerDID == peerDID))
			if !matchesOwnerDirect && !matchesPeerDirect {
				// Legacy owner-owned direct bookmark without Kind/PeerDID: check
				// live member list and owner settings if owner == actor.
				if ownerDID == actor.DID && bm.Kind == "" {
					if listed, merr := e.listAllMembersStrict(ctx, actor, space); merr == nil {
						hasPeer := false
						for _, m := range listed {
							if m.DID == peerDID {
								hasPeer = true
								break
							}
						}
						if hasPeer && len(listed) <= 2 {
							if cred, cerr := e.PDS.GetSpaceCredential(ctx, actor, space, e.Signer); cerr == nil {
								oset, ofound, _ := e.readSettingsForMembers(ctx, cred, []string{actor.DID})
								if !ofound || strings.TrimSpace(oset.Title) == "" {
									matchesOwnerDirect = true
								}
							}
						}
					}
				}
			}
			if matchesOwnerDirect {
				// Owner re-starting existing 1:1: re-issue space access and unarchive bookmark.
				if err := e.PDS.PutMember(ctx, actor, space, peerDID, true, true); err != nil {
					return snapshot.Conversation{}, fmt.Errorf("waffle: grant peer access: %w", err)
				}
				if bm.Archived || bm.Kind != KindDirect || bm.PeerDID != peerDID || bm.Space != space {
					updated := bm
					updated.Space = space
					updated.Archived = false
					updated.Kind = KindDirect
					updated.PeerDID = peerDID
					if _, err := e.PDS.PutRecord(ctx, actor, personal, CollectionBookmark, record.RKey, updated); err != nil {
						return snapshot.Conversation{}, fmt.Errorf("waffle: update bookmark: %w", err)
					}
				}
				var convDays []time.Weekday
				if cred, cerr := e.PDS.GetSpaceCredential(ctx, actor, space, e.Signer); cerr == nil {
					if settings, found, serr := e.readSettingsForMembers(ctx, cred, []string{actor.DID, peerDID}); serr == nil && found {
						convDays = weekdaysFromInts(settings.Days)
					}
				}
				since, _ := time.Parse(time.RFC3339Nano, bm.JoinedAt)
				return snapshot.Conversation{
					ID:         space,
					Kind:       KindDirect,
					Title:      "",
					OwnerDID:   actor.DID,
					MemberDIDs: []string{actor.DID, peerDID},
					Days:       convDays,
					Since:      since.UTC(),
				}, nil
			}
			if matchesPeerDirect {
				// Peer owns the 1:1. If the viewer previously left (archived tombstone),
				// spec/conversations.md requires refusing until the owner invites them back.
				if bm.Archived {
					return snapshot.Conversation{}, fmt.Errorf("waffle: direct conversation was left; owner must re-invite: %w", ErrPermissionDenied)
				}
				cred, cerr := e.PDS.GetSpaceCredential(ctx, actor, space, e.Signer)
				if cerr != nil {
					if errors.Is(cerr, spaces.ErrForbidden) || errors.Is(cerr, spaces.ErrNotFound) {
						return snapshot.Conversation{}, fmt.Errorf("waffle: direct conversation was withdrawn; owner must re-invite: %w", ErrPermissionDenied)
					}
					return snapshot.Conversation{}, cerr
				}
				var convDays []time.Weekday
				if settings, found, serr := e.readSettingsForMembers(ctx, cred, []string{peerDID, actor.DID}); serr == nil && found {
					convDays = weekdaysFromInts(settings.Days)
				}
				since, _ := time.Parse(time.RFC3339Nano, bm.JoinedAt)
				return snapshot.Conversation{
					ID:         space,
					Kind:       KindDirect,
					Title:      "",
					OwnerDID:   peerDID,
					MemberDIDs: []string{peerDID, actor.DID},
					Days:       convDays,
					Since:      since.UTC(),
				}, nil
			}
		}
	}
	return e.CreateDirectSpace(ctx, actor, peerDID, days)
}

// CreateDirectSpace creates a 1:1 conversation space (empty title), grants
// peerDID read and write access, bookmarks it in the owner's personal space
// with explicit direct kind + peerDid, and cleans up the space on partial failure.
func (e *Engine) CreateDirectSpace(ctx context.Context, owner spaces.Account, peerDID string, days []int) (snapshot.Conversation, error) {
	if err := e.validate(); err != nil {
		return snapshot.Conversation{}, err
	}
	if !IsValidDID(owner.DID) {
		return snapshot.Conversation{}, errors.New("waffle: CreateDirectSpace needs a valid owner DID")
	}
	peerDID = strings.TrimSpace(peerDID)
	if !validMemberDID(peerDID) {
		return snapshot.Conversation{}, fmt.Errorf("waffle: invalid peer DID %q", peerDID)
	}
	if peerDID == owner.DID {
		return snapshot.Conversation{}, errors.New("waffle: cannot start a direct conversation with yourself")
	}
	now := e.now()
	settings := SettingsRecord{
		Type:      CollectionSettings,
		Title:     "",
		Days:      cloneInts(days),
		UpdatedAt: now.Format(time.RFC3339Nano),
	}
	if err := settings.Validate(); err != nil {
		return snapshot.Conversation{}, err
	}
	space, err := e.PDS.CreateSpace(ctx, owner, SpaceType)
	if err != nil {
		return snapshot.Conversation{}, fmt.Errorf("waffle: create direct space: %w", err)
	}
	spaceOwner, spaceKey, ok := parseConversationSpace(space)
	if !ok {
		return snapshot.Conversation{}, fmt.Errorf("waffle: create direct space returned invalid URI %q", space)
	}
	space = canonicalConversationSpace(spaceOwner, spaceKey)
	cleanup := func() {
		_ = e.PDS.DeleteSpace(ctx, owner, space)
	}
	if _, err := e.PDS.PutRecord(ctx, owner, space, CollectionSettings, RKeySelf, settings); err != nil {
		cleanup()
		return snapshot.Conversation{}, fmt.Errorf("waffle: write direct settings: %w", err)
	}
	if err := e.PDS.PutMember(ctx, owner, space, peerDID, true, true); err != nil {
		cleanup()
		return snapshot.Conversation{}, fmt.Errorf("waffle: grant peer access: %w", err)
	}
	personal, _, _, err := e.personalCredential(ctx, owner, true)
	if err != nil {
		cleanup()
		return snapshot.Conversation{}, fmt.Errorf("waffle: ensure personal space: %w", err)
	}
	bookmark := BookmarkRecord{
		Type:     CollectionBookmark,
		Space:    space,
		JoinedAt: now.Format(time.RFC3339Nano),
		Kind:     KindDirect,
		PeerDID:  peerDID,
	}
	if err := bookmark.Validate(); err != nil {
		cleanup()
		return snapshot.Conversation{}, err
	}
	if _, err := e.PDS.PutRecord(ctx, owner, personal, CollectionBookmark, spaceKey, bookmark); err != nil {
		cleanup()
		return snapshot.Conversation{}, fmt.Errorf("waffle: write bookmark: %w", err)
	}
	return snapshot.Conversation{
		ID:         space,
		Kind:       KindDirect,
		Title:      "",
		OwnerDID:   owner.DID,
		MemberDIDs: []string{owner.DID, peerDID},
		Days:       weekdaysFromInts(days),
		Since:      now,
	}, nil
}

// AcceptInvitation verifies that actor actually holds space access, writes or
// unarchives actor's personal-space bookmark (preserving existing preferences
// such as Muted), and returns the conversation.
func (e *Engine) AcceptInvitation(ctx context.Context, actor spaces.Account, space string) (snapshot.Conversation, error) {
	return e.AcceptInvitationWithHints(ctx, actor, space, nil)
}

// AcceptInvitationWithHints behaves like AcceptInvitation and merges optional
// out-of-band member DID hints for non-atgrp group spaces where non-owners
// cannot call simplespace.listMembers.
func (e *Engine) AcceptInvitationWithHints(ctx context.Context, actor spaces.Account, space string, memberHints []string) (snapshot.Conversation, error) {
	if err := e.validate(); err != nil {
		return snapshot.Conversation{}, err
	}
	if !IsValidDID(actor.DID) {
		return snapshot.Conversation{}, errors.New("waffle: AcceptInvitation needs a valid actor DID")
	}
	ownerDID, spaceKey, ok := parseConversationSpace(space)
	if !ok {
		return snapshot.Conversation{}, fmt.Errorf("waffle: invalid conversation space URI %q", space)
	}
	space = canonicalConversationSpace(ownerDID, spaceKey)
	if actor.DID == ownerDID {
		return snapshot.Conversation{}, fmt.Errorf("waffle: owner cannot accept own space: %w", ErrPermissionDenied)
	}
	cleanHints := filterValidDIDs(memberHints)
	auth, err := e.resolveSpaceAuthority(ctx, actor, space, cleanHints, false)
	if err != nil {
		return snapshot.Conversation{}, err
	}
	if auth.role == "" {
		return snapshot.Conversation{}, fmt.Errorf("waffle: not a member of %s: %w", space, ErrPermissionDenied)
	}
	personal, pcred, _, err := e.personalCredential(ctx, actor, true)
	if err != nil {
		return snapshot.Conversation{}, fmt.Errorf("waffle: ensure personal space: %w", err)
	}
	now := e.now()
	rkey := spaceKey
	joinedAt := now
	bookmark := BookmarkRecord{
		Type:     CollectionBookmark,
		Space:    space,
		JoinedAt: joinedAt.Format(time.RFC3339Nano),
		Kind:     auth.kind,
	}
	existing, lerr := e.listAll(ctx, pcred, actor.DID, CollectionBookmark)
	if lerr != nil {
		return snapshot.Conversation{}, fmt.Errorf("waffle: list bookmarks: %w", lerr)
	}
	for _, rec := range existing {
		bm, valid := decodeBookmark(rec.Value)
		if !valid {
			continue
		}
		bmSpace := bm.Space
		if c, ok := CanonicalConversationSpace(bmSpace); ok {
			bmSpace = c
		}
		if bmSpace != space {
			continue
		}
		rkey = rec.RKey
		// Preserve existing preferences (e.g. Muted) and only clear Archived.
		bookmark = bm
		bookmark.Space = space
		bookmark.Archived = false
		if !bm.Archived {
			if parsed, perr := time.Parse(time.RFC3339Nano, bm.JoinedAt); perr == nil {
				joinedAt = parsed.UTC()
			}
		} else {
			bookmark.JoinedAt = joinedAt.Format(time.RFC3339Nano)
		}
		if bookmark.Kind == "" {
			bookmark.Kind = auth.kind
		}
		break
	}
	if bookmark.Kind == KindDirect && bookmark.PeerDID == "" {
		bookmark.PeerDID = ownerDID
	}
	returnedMembers := auth.members
	if bookmark.Kind == KindGroup {
		mergedMembers := filterValidDIDs(append(append([]string(nil), bookmark.MemberDIDs...), auth.members...))
		if len(mergedMembers) > 0 {
			bookmark.MemberDIDs = mergedMembers
			returnedMembers = mergedMembers
		}
	}
	if err := bookmark.Validate(); err != nil {
		return snapshot.Conversation{}, err
	}
	if _, err := e.PDS.PutRecord(ctx, actor, personal, CollectionBookmark, rkey, bookmark); err != nil {
		return snapshot.Conversation{}, fmt.Errorf("waffle: write bookmark: %w", err)
	}
	title := auth.settings.Title
	if bookmark.Kind == KindDirect {
		title = ""
	}
	return snapshot.Conversation{
		ID:         space,
		Kind:       bookmark.Kind,
		Title:      title,
		OwnerDID:   ownerDID,
		MemberDIDs: returnedMembers,
		Days:       weekdaysFromInts(auth.settings.Days),
		Since:      joinedAt,
	}, nil
}

// RenameConversation enforces CanRename(kind, role), validates the new title,
// preserves the resolved schedule, and writes actor's shared settings record.
func (e *Engine) RenameConversation(ctx context.Context, actor spaces.Account, space, title string, memberHints []string) (SettingsRecord, error) {
	if err := e.validate(); err != nil {
		return SettingsRecord{}, err
	}
	newTitle, ok := records.RenameTitle(title)
	if !ok {
		return SettingsRecord{}, errors.New("waffle: RenameConversation needs a non-blank title of at most 100 characters")
	}
	canonical, ok := CanonicalConversationSpace(space)
	if !ok {
		return SettingsRecord{}, fmt.Errorf("waffle: invalid conversation space URI %q", space)
	}
	space = canonical
	auth, err := e.resolveSpaceAuthority(ctx, actor, space, memberHints, true)
	if err != nil {
		return SettingsRecord{}, err
	}
	if !records.CanRename(auth.kind, auth.role) {
		return SettingsRecord{}, fmt.Errorf("waffle: rename conversation: %w", ErrPermissionDenied)
	}
	rec := SettingsRecord{
		Type:      CollectionSettings,
		Title:     newTitle,
		Days:      cloneInts(auth.settings.Days),
		UpdatedAt: e.now().Format(time.RFC3339Nano),
	}
	if err := rec.Validate(); err != nil {
		return SettingsRecord{}, err
	}
	if _, err := e.PDS.PutRecord(ctx, actor, space, CollectionSettings, RKeySelf, rec); err != nil {
		return SettingsRecord{}, fmt.Errorf("waffle: write settings: %w", err)
	}
	return rec, nil
}

// CreateConversationSpace creates one app.sippy.temp.conversation group space
// (on the configured atgrp group host when Groups is set, otherwise on the
// owner's PDS), writes its initial shared settings, bookmarks it with explicit
// KindGroup in the owner's personal space, and cleans up on partial failure.
func (e *Engine) CreateConversationSpace(ctx context.Context, owner spaces.Account, title string, days []int) (string, error) {
	if err := e.validate(); err != nil {
		return "", err
	}
	if !IsValidDID(owner.DID) {
		return "", errors.New("waffle: CreateConversationSpace needs a valid owner DID")
	}
	now := e.now()
	cleanTitle := records.CreateTitle(title)
	settings := SettingsRecord{
		Type:      CollectionSettings,
		Title:     cleanTitle,
		Days:      cloneInts(days),
		UpdatedAt: now.Format(time.RFC3339Nano),
	}
	if err := settings.Validate(); err != nil {
		return "", err
	}

	var (
		space   string
		cleanup func()
	)
	if e.Groups != nil {
		desc, err := e.Groups.DescribeHost(ctx)
		if err != nil {
			return "", fmt.Errorf("waffle: describe group host: %w", err)
		}
		handle, err := e.RandomGroupHandle(desc.Domains[0])
		if err != nil {
			return "", fmt.Errorf("waffle: generate group handle: %w", err)
		}
		grp, err := e.Groups.CreateGroup(ctx, owner, handle, cleanTitle)
		if err != nil {
			return "", fmt.Errorf("waffle: create atgrp group: %w", err)
		}
		space, err = e.Groups.CreateSpace(ctx, owner, grp.DID, SpaceType)
		if err != nil {
			return "", fmt.Errorf("waffle: create group conversation space: %w", err)
		}
		cleanup = func() { _ = e.Groups.DeleteSpace(ctx, owner, grp.DID, space) }
	} else {
		var err error
		space, err = e.PDS.CreateSpace(ctx, owner, SpaceType)
		if err != nil {
			return "", fmt.Errorf("waffle: create conversation space: %w", err)
		}
		cleanup = func() { _ = e.PDS.DeleteSpace(ctx, owner, space) }
	}

	spaceOwner, spaceKey, ok := parseConversationSpace(space)
	if !ok {
		cleanup()
		return "", fmt.Errorf("waffle: create conversation space returned invalid URI %q", space)
	}
	space = canonicalConversationSpace(spaceOwner, spaceKey)
	if _, err := e.PDS.PutRecord(ctx, owner, space, CollectionSettings, RKeySelf, settings); err != nil {
		cleanup()
		return "", fmt.Errorf("waffle: write initial settings: %w", err)
	}
	personal, _, _, err := e.personalCredential(ctx, owner, true)
	if err != nil {
		cleanup()
		return "", fmt.Errorf("waffle: ensure personal space: %w", err)
	}
	bookmark := BookmarkRecord{
		Type:     CollectionBookmark,
		Space:    space,
		JoinedAt: now.Format(time.RFC3339Nano),
		Kind:     KindGroup,
	}
	if err := bookmark.Validate(); err != nil {
		cleanup()
		return "", err
	}
	if _, err := e.PDS.PutRecord(ctx, owner, personal, CollectionBookmark, spaceKey, bookmark); err != nil {
		cleanup()
		return "", fmt.Errorf("waffle: write bookmark: %w", err)
	}
	return space, nil
}

// FindCreatedGroup reconciles a retry of CreateGroup against the actor's
// durable personal-space bookmarks: it returns the newest unarchived group the
// actor owns, whose space is not in excludeIDs and whose resolved settings
// match the requested title and weekday set. This makes CreateGroup retryable
// after a local cache write failure without creating a duplicate remote group.
func (e *Engine) FindCreatedGroup(ctx context.Context, actor spaces.Account, title string, days []int, excludeIDs map[string]bool) (snapshot.Conversation, bool, error) {
	if err := e.validate(); err != nil {
		return snapshot.Conversation{}, false, err
	}
	if !IsValidDID(actor.DID) {
		return snapshot.Conversation{}, false, errors.New("waffle: FindCreatedGroup needs a valid actor DID")
	}
	desiredTitle := records.CreateTitle(title)
	_, pcred, hasPersonal, err := e.personalCredential(ctx, actor, false)
	if err != nil {
		return snapshot.Conversation{}, false, err
	}
	if !hasPersonal {
		return snapshot.Conversation{}, false, nil
	}
	records, err := e.listAll(ctx, pcred, actor.DID, CollectionBookmark)
	if err != nil {
		if ignorableSpaceError(err) {
			return snapshot.Conversation{}, false, nil
		}
		return snapshot.Conversation{}, false, fmt.Errorf("waffle: list bookmarks: %w", err)
	}
	var (
		best      snapshot.Conversation
		bestSince time.Time
		found     bool
	)
	for _, record := range records {
		bm, valid := decodeBookmark(record.Value)
		if !valid || bm.Archived {
			continue
		}
		if bm.Kind != "" && bm.Kind != KindGroup {
			continue
		}
		space, ok := CanonicalConversationSpace(bm.Space)
		if !ok || excludeIDs[space] {
			continue
		}
		ownerDID, _, _ := parseConversationSpace(space)
		cred, cerr := e.PDS.GetSpaceCredential(ctx, actor, space, e.Signer)
		if cerr != nil {
			if ignorableSpaceError(cerr) {
				continue
			}
			return snapshot.Conversation{}, false, fmt.Errorf("waffle: recovery credential %s: %w", space, cerr)
		}
		settings, settingsFound, lerr := e.readSettingsForMembers(ctx, cred, []string{actor.DID})
		if lerr != nil {
			if ignorableSpaceError(lerr) {
				continue
			}
			return snapshot.Conversation{}, false, lerr
		}
		if !settingsFound || settings.Type != CollectionSettings || settings.Title != desiredTitle || !sameWeekdaySet(settings.Days, days) {
			continue
		}
		auth, aerr := e.resolveSpaceAuthority(ctx, actor, space, nil, true)
		if aerr != nil {
			return snapshot.Conversation{}, false, aerr
		}
		if auth.role != roleOwner || auth.kind != KindGroup || !auth.hasSettings {
			continue
		}
		if !sameWeekdaySet(auth.settings.Days, days) || auth.settings.Title != desiredTitle {
			continue
		}
		since, _ := time.Parse(time.RFC3339Nano, bm.JoinedAt)
		conv := snapshot.Conversation{
			ID:         space,
			Kind:       KindGroup,
			Title:      auth.settings.Title,
			OwnerDID:   ownerDID,
			MemberDIDs: auth.members,
			Days:       weekdaysFromInts(auth.settings.Days),
			Since:      since.UTC(),
		}
		if !found || since.After(bestSince) {
			best = conv
			bestSince = since
			found = true
		}
	}
	if !found {
		return snapshot.Conversation{}, false, nil
	}
	return best, true, nil
}

func (e *Engine) UpdateConversationSettings(ctx context.Context, actor spaces.Account, space, title string, days []int) error {
	if err := e.validate(); err != nil {
		return err
	}
	canonical, ok := CanonicalConversationSpace(space)
	if !ok {
		return fmt.Errorf("waffle: invalid conversation space URI %q", space)
	}
	space = canonical
	rec := SettingsRecord{
		Type:      CollectionSettings,
		Title:     strings.TrimSpace(title),
		Days:      cloneInts(days),
		UpdatedAt: e.now().Format(time.RFC3339Nano),
	}
	if err := rec.Validate(); err != nil {
		return err
	}
	if _, err := e.PDS.PutRecord(ctx, actor, space, CollectionSettings, RKeySelf, rec); err != nil {
		return fmt.Errorf("waffle: write settings: %w", err)
	}
	return nil
}

// InviteMember enforces CanInvite(kind, role) and grants memberDID read and
// write access to a group conversation space (via atgrp AdmitMember or
// simplespace PutMember).
func (e *Engine) InviteMember(ctx context.Context, owner spaces.Account, space, memberDID string) error {
	if err := e.validate(); err != nil {
		return err
	}
	canonical, ok := CanonicalConversationSpace(space)
	if !ok {
		return fmt.Errorf("waffle: invalid conversation space URI %q", space)
	}
	space = canonical
	memberDID = strings.TrimSpace(memberDID)
	if !validMemberDID(memberDID) {
		return fmt.Errorf("waffle: invalid member DID %q", memberDID)
	}
	if memberDID == owner.DID {
		return errors.New("waffle: cannot invite yourself")
	}
	auth, err := e.resolveSpaceAuthority(ctx, owner, space, nil, true)
	if err != nil {
		return err
	}
	if !records.CanInvite(auth.kind, auth.role) {
		return fmt.Errorf("waffle: invite member: %w", ErrPermissionDenied)
	}
	if auth.isAtgrp {
		if err := auth.groupClient.AdmitMember(ctx, owner, auth.groupDID, memberDID); err != nil {
			return fmt.Errorf("waffle: admit group member: %w", err)
		}
		return nil
	}
	if err := e.PDS.PutMember(ctx, owner, space, memberDID, true, true); err != nil {
		return fmt.Errorf("waffle: invite member: %w", err)
	}
	return nil
}

// RemoveMember enforces CanRemoveOthers(kind, role), verifies memberDID is a
// current member, and revokes their access to a group conversation space.
func (e *Engine) RemoveMember(ctx context.Context, owner spaces.Account, space, memberDID string) error {
	if err := e.validate(); err != nil {
		return err
	}
	canonical, ok := CanonicalConversationSpace(space)
	if !ok {
		return fmt.Errorf("waffle: invalid conversation space URI %q", space)
	}
	space = canonical
	memberDID = strings.TrimSpace(memberDID)
	if !validMemberDID(memberDID) {
		return fmt.Errorf("waffle: invalid member DID %q", memberDID)
	}
	if memberDID == owner.DID {
		return fmt.Errorf("waffle: remove member: %w", ErrPermissionDenied)
	}
	auth, err := e.resolveSpaceAuthority(ctx, owner, space, nil, true)
	if err != nil {
		return err
	}
	if !records.CanRemoveOthers(auth.kind, auth.role) {
		return fmt.Errorf("waffle: remove member: %w", ErrPermissionDenied)
	}
	if !containsDID(auth.members, memberDID) {
		return fmt.Errorf("waffle: %s is not a member of %s: %w", memberDID, space, spaces.ErrNotFound)
	}
	if auth.isAtgrp {
		if err := auth.groupClient.EjectMember(ctx, owner, auth.groupDID, memberDID); err != nil {
			return fmt.Errorf("waffle: eject group member: %w", err)
		}
		return nil
	}
	if err := e.PDS.RemoveMember(ctx, owner, space, memberDID); err != nil {
		return fmt.Errorf("waffle: remove member: %w", err)
	}
	return nil
}

// WithdrawInvitation enforces CanWithdrawInvite(role), verifies inviteeDID is
// currently granted access, and revokes their space access on either a group
// or a 1:1 conversation owned by owner.
func (e *Engine) WithdrawInvitation(ctx context.Context, owner spaces.Account, space, inviteeDID string) error {
	if err := e.validate(); err != nil {
		return err
	}
	canonical, ok := CanonicalConversationSpace(space)
	if !ok {
		return fmt.Errorf("waffle: invalid conversation space URI %q", space)
	}
	space = canonical
	inviteeDID = strings.TrimSpace(inviteeDID)
	if !validMemberDID(inviteeDID) {
		return fmt.Errorf("waffle: invalid invitee DID %q", inviteeDID)
	}
	if inviteeDID == owner.DID {
		return fmt.Errorf("waffle: withdraw invitation: %w", ErrPermissionDenied)
	}
	auth, err := e.resolveSpaceAuthority(ctx, owner, space, nil, true)
	if err != nil {
		return err
	}
	if !records.CanWithdrawInvite(auth.role) {
		return fmt.Errorf("waffle: withdraw invitation: %w", ErrPermissionDenied)
	}
	if !containsDID(auth.members, inviteeDID) {
		return fmt.Errorf("waffle: %s is not a member or invitee of %s: %w", inviteeDID, space, spaces.ErrNotFound)
	}
	if auth.isAtgrp {
		if err := auth.groupClient.EjectMember(ctx, owner, auth.groupDID, inviteeDID); err != nil {
			return fmt.Errorf("waffle: eject group invitee: %w", err)
		}
		return nil
	}
	if err := e.PDS.RemoveMember(ctx, owner, space, inviteeDID); err != nil {
		return fmt.Errorf("waffle: withdraw invitation: %w", err)
	}
	return nil
}

func (e *Engine) findBookmarkRKey(ctx context.Context, actor spaces.Account, space string) (string, string, error) {
	personal, rkey, _, found, err := e.findPersonalBookmark(ctx, actor, space)
	if err != nil {
		return "", "", err
	}
	if !found {
		return "", "", fmt.Errorf("waffle: no bookmark for %s", space)
	}
	return personal, rkey, nil
}

// LeaveConversation enforces CanLeave(role), leaves an atgrp group when
// applicable, and idempotently removes readState FIRST then bookmark SECOND
// so retrying after any partial failure leaves no orphaned readState. A peer
// leaving a 1:1 archives the bookmark as a durable non-visible tombstone so
// the pair's single-conversation identity survives until the owner re-invites.
func (e *Engine) LeaveConversation(ctx context.Context, actor spaces.Account, space, bookmarkRKey string) error {
	if err := e.validate(); err != nil {
		return err
	}
	ownerDID, spaceKey, ok := parseConversationSpace(space)
	if !ok {
		return fmt.Errorf("waffle: invalid conversation space URI %q", space)
	}
	space = canonicalConversationSpace(ownerDID, spaceKey)
	if !IsValidDID(actor.DID) {
		return errors.New("waffle: LeaveConversation needs a valid actor DID")
	}
	if ownerDID != actor.DID && e.Groups != nil && strings.TrimSpace(e.Groups.Host) != "" && e.PDS.Resolve == nil {
		return fmt.Errorf("%w: cannot resolve group host for %s", ErrGroupHostRequired, ownerDID)
	}
	_ = bookmarkRKey // The bookmark key is looked up by space; caller-supplied keys are never trusted.

	personal, bmRKey, bm, foundBM, err := e.findPersonalBookmark(ctx, actor, space)
	if err != nil {
		return err
	}

	isAtgrp := false
	if ownerDID != actor.DID && !(foundBM && bm.Kind == KindDirect) {
		groupClient, info, isGroup, gerr := e.lookupAtgrp(ctx, actor, ownerDID)
		if gerr != nil {
			return gerr
		}
		if isGroup {
			isAtgrp = true
			role := atgrpRoleFromViewerRoles(info.ViewerRoles)
			switch {
			case role == roleOwner:
				return fmt.Errorf("waffle: leave group: %w", ErrPermissionDenied)
			case role == roleMember:
				if lerr := groupClient.LeaveGroup(ctx, actor, ownerDID); lerr != nil && !errors.Is(lerr, spaces.ErrNotFound) {
					if errors.Is(lerr, spaces.ErrForbidden) {
						return fmt.Errorf("waffle: leave group: %w (%w)", ErrPermissionDenied, lerr)
					}
					return fmt.Errorf("waffle: leave group: %w", lerr)
				}
			case foundBM:
				// Retry after LeaveGroup already succeeded on a previous attempt:
				// proceed to clean up remaining personal readState/bookmark.
			default:
				return fmt.Errorf("waffle: leave group: %w", ErrPermissionDenied)
			}
		}
	}

	if !isAtgrp {
		if actor.DID == ownerDID {
			return fmt.Errorf("waffle: owner cannot leave conversation: %w", ErrPermissionDenied)
		}
	}

	// Reject non-members who have neither a bookmark nor valid space access.
	if !isAtgrp && !foundBM {
		if _, cerr := e.PDS.GetSpaceCredential(ctx, actor, space, e.Signer); cerr != nil {
			if errors.Is(cerr, spaces.ErrForbidden) || errors.Is(cerr, spaces.ErrNotFound) {
				return fmt.Errorf("waffle: not a member of %s: %w (%w)", space, ErrPermissionDenied, cerr)
			}
			return cerr
		}
	}

	if personal == "" || !foundBM {
		return nil
	}

	isPeerDirect := !isAtgrp && ownerDID != actor.DID &&
		(bm.Kind == KindDirect || (bm.Kind == "" && bm.PeerDID == ownerDID))
	if isPeerDirect {
		// Delete readState first so a failure leaves the tombstone discoverable
		// on retry, then archive the bookmark instead of deleting the durable
		// 1:1 identity.
		if err := e.PDS.DeleteRecord(ctx, actor, personal, CollectionReadState, bmRKey); err != nil && !errors.Is(err, spaces.ErrNotFound) {
			return fmt.Errorf("waffle: delete readState: %w", err)
		}
		updated := bm
		updated.Space = space
		updated.Archived = true
		updated.Kind = KindDirect
		if updated.PeerDID == "" {
			updated.PeerDID = ownerDID
		}
		if err := updated.Validate(); err != nil {
			return err
		}
		if _, err := e.PDS.PutRecord(ctx, actor, personal, CollectionBookmark, bmRKey, updated); err != nil {
			return fmt.Errorf("waffle: archive bookmark: %w", err)
		}
		return nil
	}

	// Delete readState BEFORE bookmark so a partial failure on readState leaves
	// the bookmark discoverable on retry and never strands an orphaned readState.
	if err := e.PDS.DeleteRecord(ctx, actor, personal, CollectionReadState, bmRKey); err != nil && !errors.Is(err, spaces.ErrNotFound) {
		return fmt.Errorf("waffle: delete readState: %w", err)
	}
	if err := e.PDS.DeleteRecord(ctx, actor, personal, CollectionBookmark, bmRKey); err != nil && !errors.Is(err, spaces.ErrNotFound) {
		return fmt.Errorf("waffle: delete bookmark: %w", err)
	}
	return nil
}

// PushReadState writes the viewer's lastSeenAt cursor for a bookmarked
// conversation into their personal space, never regressing an existing newer
// remote lastSeenAt cursor.
func (e *Engine) PushReadState(ctx context.Context, actor spaces.Account, space, readStateRKey string, lastSeenAt time.Time) error {
	if err := e.validate(); err != nil {
		return err
	}
	if canonical, ok := CanonicalConversationSpace(space); ok {
		space = canonical
	}
	var (
		personal string
		pcred    spaces.Credential
	)
	if strings.TrimSpace(readStateRKey) == "" {
		var err error
		personal, readStateRKey, err = e.findBookmarkRKey(ctx, actor, space)
		if err != nil {
			return err
		}
		_, pcred, _, err = e.personalCredential(ctx, actor, false)
		if err != nil {
			return err
		}
	} else {
		var ok bool
		var err error
		personal, pcred, ok, err = e.personalCredential(ctx, actor, true)
		if err != nil {
			return err
		}
		if !ok {
			return errors.New("waffle: personal space unavailable")
		}
	}
	// Serialize the read-modify-write within this process so concurrent
	// pushes cannot both read the old cursor and let an older timestamp win.
	lockKey := actor.DID + "\x00" + personal + "\x00" + readStateRKey
	lockAny, _ := readStateLocks.LoadOrStore(lockKey, &sync.Mutex{})
	unlock := lockAny.(*sync.Mutex)
	unlock.Lock()
	defer unlock.Unlock()

	// Preserve monotonicity across restarts and cache evictions: fail closed
	// on transient read errors and malformed existing records; only proceed on
	// ErrNotFound or a strictly newer timestamp.
	var existing ReadStateRecord
	if _, gerr := e.PDS.GetRecord(ctx, pcred, actor.DID, CollectionReadState, readStateRKey, &existing); gerr == nil {
		if verr := existing.Validate(); verr != nil {
			return fmt.Errorf("waffle: existing readState is invalid: %w", verr)
		}
		remoteAt, perr := time.Parse(time.RFC3339Nano, existing.LastSeenAt)
		if perr != nil {
			return fmt.Errorf("waffle: existing readState has invalid lastSeenAt: %w", perr)
		}
		if !lastSeenAt.UTC().After(remoteAt.UTC()) {
			return nil
		}
	} else if !errors.Is(gerr, spaces.ErrNotFound) {
		return fmt.Errorf("waffle: read existing readState: %w", gerr)
	}
	rec := ReadStateRecord{
		Type:       CollectionReadState,
		LastSeenAt: lastSeenAt.UTC().Format(time.RFC3339Nano),
	}
	if err := rec.Validate(); err != nil {
		return err
	}
	if _, err := e.PDS.PutRecord(ctx, actor, personal, CollectionReadState, readStateRKey, rec); err != nil {
		return fmt.Errorf("waffle: write readState: %w", err)
	}
	return nil
}

// ConversationSettings reads all members' settings records for space and
// resolves the effective one with ResolveSettings.
func (e *Engine) ConversationSettings(ctx context.Context, viewer spaces.Account, space string, memberHints []string) (SettingsRecord, bool, error) {
	if err := e.validate(); err != nil {
		return SettingsRecord{}, false, err
	}
	owner, spaceKey, ok := parseConversationSpace(space)
	if !ok {
		return SettingsRecord{}, false, fmt.Errorf("waffle: invalid conversation space URI %q", space)
	}
	space = canonicalConversationSpace(owner, spaceKey)
	cred, err := e.PDS.GetSpaceCredential(ctx, viewer, space, e.Signer)
	if err != nil {
		return SettingsRecord{}, false, fmt.Errorf("waffle: conversation credential: %w", permissionDeniedWrap(err))
	}
	members := e.discoverMembers(ctx, viewer, space, owner, cred, memberHints)
	var entries []MemberSettings
	for _, member := range members {
		records, err := e.listAll(ctx, cred, member, CollectionSettings)
		if err != nil {
			if ignorableSpaceError(err) {
				continue
			}
			return SettingsRecord{}, false, err
		}
		for _, record := range records {
			if rec, valid := decodeSettings(record.Value); valid {
				entries = append(entries, MemberSettings{DID: member, Record: rec})
			}
		}
	}
	rec, found := ResolveSettings(entries)
	return rec, found, nil
}

// ActiveMemberKeys reads each member's in-space memberKey record first,
// falling back to their public app.sippy.temp.declaration record when absent
// (spec/group-keys.md §2), and returns the newest active supported public key
// per member for wrapping a video CEK.
func (e *Engine) ActiveMemberKeys(ctx context.Context, viewer spaces.Account, space string, memberHints []string) ([]groupkeys.Recipient, error) {
	if err := e.validate(); err != nil {
		return nil, err
	}
	owner, spaceKey, ok := parseConversationSpace(space)
	if !ok {
		return nil, fmt.Errorf("waffle: invalid conversation space URI %q", space)
	}
	space = canonicalConversationSpace(owner, spaceKey)
	if owner != viewer.DID && e.Groups != nil && strings.TrimSpace(e.Groups.Host) != "" && e.PDS.Resolve == nil {
		return nil, fmt.Errorf("%w: cannot resolve group host for %s", ErrGroupHostRequired, owner)
	}
	_, _, bookmark, hasBookmark, berr := e.findPersonalBookmark(ctx, viewer, space)
	if berr != nil {
		return nil, berr
	}
	var members []string
	resolvedAtgrp := false
	if owner != viewer.DID && !(hasBookmark && bookmark.Kind == KindDirect) {
		_, _, isGroup, gerr := e.lookupAtgrp(ctx, viewer, owner)
		if gerr != nil {
			return nil, gerr
		}
		if isGroup {
			gm, merr := e.listAtgrpMembersStrict(ctx, viewer, owner)
			if merr != nil {
				if errors.Is(merr, spaces.ErrForbidden) {
					return nil, fmt.Errorf("%w: %w", ErrPermissionDenied, merr)
				}
				return nil, merr
			}
			members = gm
			resolvedAtgrp = true
		}
	}
	if !resolvedAtgrp {
		if viewer.DID == owner {
			listed, lerr := e.listAllMembersStrict(ctx, viewer, space)
			if lerr != nil {
				return nil, lerr
			}
			raw := make([]string, 0, len(listed)+1)
			raw = append(raw, owner)
			for _, m := range listed {
				raw = append(raw, m.DID)
			}
			members = filterValidDIDs(raw)
		} else {
			mergedHints := append([]string(nil), memberHints...)
			if hasBookmark {
				mergedHints = append(mergedHints, bookmark.MemberDIDs...)
			}
			members = e.discoverMembers(ctx, viewer, space, owner, spaces.Credential{}, mergedHints)
		}
	}
	cred, err := e.PDS.GetSpaceCredential(ctx, viewer, space, e.Signer)
	if err != nil {
		return nil, fmt.Errorf("waffle: conversation credential: %w", permissionDeniedWrap(err))
	}
	recipients := make([]groupkeys.Recipient, 0, len(members))
	for _, member := range members {
		records, err := e.listAll(ctx, cred, member, CollectionMemberKey)
		if err != nil {
			if !ignorableSpaceError(err) {
				return nil, err
			}
			records = nil
		}
		var best PublicKeyEntry
		var bestTime time.Time
		found := false
		hasValidMemberKey := false
		for _, record := range records {
			memberKey, valid := decodeMemberKey(record.Value)
			if !valid {
				continue
			}
			hasValidMemberKey = true
			entry, ok := SelectActiveKey(&memberKey, nil)
			if !ok {
				continue
			}
			createdAt, err := time.Parse(time.RFC3339Nano, entry.CreatedAt)
			if err != nil {
				continue
			}
			if !found || createdAt.After(bestTime) || (createdAt.Equal(bestTime) && entry.KeyID > best.KeyID) {
				best = entry
				bestTime = createdAt
				found = true
			}
		}
		if !found && !hasValidMemberKey {
			// Fallback to public app.sippy.temp.declaration only when no valid
			// in-space memberKey override exists (spec/group-keys.md §2).
			// Propagate fetch/validation failures: only an explicit missing record
			// or a valid record with no usable key may omit a member.
			var decl DeclarationRecord
			if _, derr := e.PDS.GetPublicRecord(ctx, member, CollectionDeclaration, RKeySelf, &decl); derr != nil {
				if !errors.Is(derr, spaces.ErrNotFound) {
					return nil, fmt.Errorf("waffle: member declaration %s: %w", member, derr)
				}
			} else if verr := decl.Validate(); verr != nil {
				return nil, fmt.Errorf("waffle: member declaration %s: %w", member, verr)
			} else if entry, ok := SelectActiveKey(nil, &decl); ok {
				best = entry
				found = true
			}
		}
		if found {
			recipients = append(recipients, groupkeys.Recipient{
				DID:       member,
				KeyID:     best.KeyID,
				Algorithm: best.Algorithm,
				PublicKey: append([]byte(nil), best.PublicKey...),
			})
		}
	}
	return recipients, nil
}

// PublishDeclaration validates and writes actor's public app.sippy.temp.declaration
// record (rkey: self) to their public repository.

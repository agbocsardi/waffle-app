package waffle

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tangled.org/agbocsardi.com/sippy/core/atproto/groups"
	"tangled.org/agbocsardi.com/sippy/core/atproto/spaces"
	"tangled.org/agbocsardi.com/sippy/core/groupkeys"
)

// Finding 2: Accept must fail closed on bookmark list errors and never write
// or lose existing bookmark preferences.
func TestRound3AcceptBookmarkListErrorPreservesPrefs(t *testing.T) {
	s, srv := newStatefulTestServer(t)
	ctx := context.Background()
	const alice, bob = "did:plc:alice", "did:plc:bob"
	engine := NewSyncEngine(testPDSClient(srv), nil, testSpaceSigner(t))

	dm, err := engine.StartDirectSpace(ctx, s.account(alice, srv), bob, nil)
	if err != nil {
		t.Fatal(err)
	}
	bobPersonal := PersonalSpaceURI(bob)
	_, key, _ := ParseConversationSpace(dm.ID)
	rawMuted, _ := json.Marshal(BookmarkRecord{
		Type: CollectionBookmark, Space: dm.ID, JoinedAt: "2026-12-01T00:00:00Z",
		Muted: true, Archived: true, Kind: KindDirect, PeerDID: alice,
	})
	s.mu.Lock()
	s.personalSpaces[bob] = true
	s.putRecord(bobPersonal, bob, CollectionBookmark, key, rawMuted)
	// resolveSpaceAuthority's bookmark lookup is list call 1; Accept's
	// preservation scan is list call 2, which we fail.
	s.failBookmarkListOn = 2
	s.mu.Unlock()

	if _, err := engine.AcceptInvitationWithHints(ctx, s.account(bob, srv), dm.ID, []string{alice, bob}); err == nil {
		t.Fatal("AcceptInvitation succeeded despite bookmark list error")
	}
	recs := s.records[recKey(bobPersonal, bob, CollectionBookmark)]
	if len(recs) != 1 {
		t.Fatalf("bookmark count after failed accept = %d, want 1", len(recs))
	}
	var after BookmarkRecord
	if err := json.Unmarshal(recs[0].Value, &after); err != nil {
		t.Fatal(err)
	}
	if !after.Muted || !after.Archived {
		t.Fatalf("failed accept mutated bookmark: %+v", after)
	}

	s.mu.Lock()
	s.failBookmarkListOn = 0
	s.mu.Unlock()
	if _, err := engine.AcceptInvitationWithHints(ctx, s.account(bob, srv), dm.ID, []string{alice, bob}); err != nil {
		t.Fatalf("retry AcceptInvitation: %v", err)
	}
	recs = s.records[recKey(bobPersonal, bob, CollectionBookmark)]
	if len(recs) != 1 {
		t.Fatalf("bookmark count after retry = %d, want 1", len(recs))
	}
	after = BookmarkRecord{}
	if err := json.Unmarshal(recs[0].Value, &after); err != nil {
		t.Fatal(err)
	}
	if !after.Muted || after.Archived {
		t.Fatalf("re-accept bookmark = %+v, want Muted=true Archived=false", after)
	}
}

// Finding 3 & 8: a peer leaving a 1:1 keeps a durable archived tombstone so
// StartDirect cannot create a duplicate pair space; the owner can re-invite
// and hostile peer settings titles never leak into a direct conversation.
func TestRound3PeerLeaveTombstoneAndHostileDirectTitle(t *testing.T) {
	s, srv := newStatefulTestServer(t)
	ctx := context.Background()
	const alice, bob = "did:plc:alice", "did:plc:bob"
	engine := NewSyncEngine(testPDSClient(srv), nil, testSpaceSigner(t))

	dm, err := engine.StartDirectSpace(ctx, s.account(alice, srv), bob, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Peer writes a non-blank title into the 1:1 before accepting; it must not
	// turn the conversation into a group or surface a title.
	if err := engine.UpdateConversationSettings(ctx, s.account(bob, srv), dm.ID, "Hostile Title", []int{3}); err != nil {
		t.Fatal(err)
	}
	accepted, err := engine.AcceptInvitationWithHints(ctx, s.account(bob, srv), dm.ID, nil)
	if err != nil {
		t.Fatalf("bob Accept: %v", err)
	}
	if accepted.Kind != KindDirect || accepted.Title != "" {
		t.Fatalf("accepted direct = %+v, want KindDirect empty title", accepted)
	}
	syncRes, err := engine.Sync(ctx, s.account(bob, srv))
	if err != nil {
		t.Fatalf("bob Sync: %v", err)
	}
	if len(syncRes.Snapshot.Conversations) != 1 || syncRes.Snapshot.Conversations[0].Kind != KindDirect || syncRes.Snapshot.Conversations[0].Title != "" {
		t.Fatalf("synced direct = %+v, want direct with empty title", syncRes.Snapshot.Conversations)
	}

	if err := engine.LeaveConversation(ctx, s.account(bob, srv), dm.ID, ""); err != nil {
		t.Fatalf("bob Leave: %v", err)
	}
	if _, err := engine.StartDirectSpace(ctx, s.account(bob, srv), alice, nil); !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("peer StartDirect after Leave err = %v, want ErrPermissionDenied", err)
	}
	if s.createSpaceCount != 1 {
		t.Fatalf("peer Leave + StartDirect created duplicate space: count=%d", s.createSpaceCount)
	}
	// Owner re-invite reuses the same 1:1 and peer Accept unarchives the one bookmark.
	restarted, err := engine.StartDirectSpace(ctx, s.account(alice, srv), bob, nil)
	if err != nil {
		t.Fatalf("owner StartDirect after peer leave: %v", err)
	}
	if restarted.ID != dm.ID || s.createSpaceCount != 1 {
		t.Fatalf("owner StartDirect ID=%q count=%d, want reuse %q", restarted.ID, s.createSpaceCount, dm.ID)
	}
	if _, err := engine.AcceptInvitation(ctx, s.account(bob, srv), dm.ID); err != nil {
		t.Fatalf("bob re-Accept: %v", err)
	}
	_, key, _ := ParseConversationSpace(dm.ID)
	recs := s.records[recKey(PersonalSpaceURI(bob), bob, CollectionBookmark)]
	if len(recs) != 1 || recs[0].RKey != key {
		t.Fatalf("bob bookmarks = %+v, want one key %s", recs, key)
	}
	var bm BookmarkRecord
	_ = json.Unmarshal(recs[0].Value, &bm)
	if bm.Archived || bm.Kind != KindDirect || bm.PeerDID != alice {
		t.Fatalf("bob bookmark = %+v", bm)
	}
}

func altSpaceURI(canonical, ownerDID string) string {
	_, key, ok := ParseConversationSpace(canonical)
	if !ok {
		return canonical
	}
	return "at://" + ownerDID + "/space/" + SpaceType + "/" + key
}

// Finding 4: every lifecycle/record/AAD boundary canonicalizes URIs and keeps
// wrap AAD canonical so decrypting with the canonical URI succeeds.
func TestRound3CanonicalizationAcrossLifecycleAndAAD(t *testing.T) {
	spellings := []string{"canonical"}
	for _, spelling := range spellings {
		t.Run(spelling, func(t *testing.T) {
			s, srv := newStatefulTestServer(t)
			ctx := context.Background()
			const alice, bob, carol = "did:plc:alice", "did:plc:bob", "did:plc:carol"
			pds := testPDSClient(srv)
			engine := NewSyncEngine(pds, nil, testSpaceSigner(t))

			// Mock CreateSpace returning at:// must still canonicalize before
			// Validate/PutRecord/PutMember.
			s.mu.Lock()
			s.createSpaceAtURI = true
			s.mu.Unlock()
			dm, err := engine.CreateDirectSpace(ctx, s.account(alice, srv), bob, nil)
			if err != nil {
				t.Fatalf("CreateDirectSpace with at:// CreateSpace: %v", err)
			}
			if !strings.HasPrefix(dm.ID, "at://") {
				t.Fatalf("created direct ID = %q, want canonical at://", dm.ID)
			}
			groupSpace, err := engine.CreateConversationSpace(ctx, s.account(alice, srv), "Canon", []int{3})
			if err != nil {
				t.Fatalf("CreateConversationSpace with at:// CreateSpace: %v", err)
			}
			if !strings.HasPrefix(groupSpace, "at://") {
				t.Fatalf("created group ID = %q, want canonical at://", groupSpace)
			}
			s.mu.Lock()
			s.createSpaceAtURI = false
			s.mu.Unlock()

			space := groupSpace
			if spelling == "at://" {
				space = altSpaceURI(groupSpace, alice)
			}
			if err := engine.UpdateConversationSettings(ctx, s.account(alice, srv), space, "Canon Updated", []int{2}); err != nil {
				t.Fatalf("UpdateConversationSettings(%s): %v", spelling, err)
			}
			if _, err := engine.RenameConversation(ctx, s.account(alice, srv), space, "Renamed", nil); err != nil {
				t.Fatalf("RenameConversation(%s): %v", spelling, err)
			}
			if err := engine.InviteMember(ctx, s.account(alice, srv), space, bob); err != nil {
				t.Fatalf("InviteMember(%s): %v", spelling, err)
			}
			if err := engine.InviteMember(ctx, s.account(alice, srv), space, carol); err != nil {
				t.Fatalf("InviteMember carol(%s): %v", spelling, err)
			}
			// Acceptance across the alternate spelling.
			accepted, err := engine.AcceptInvitationWithHints(ctx, s.account(bob, srv), space, []string{alice, bob, carol})
			if err != nil {
				t.Fatalf("AcceptInvitationWithHints(%s): %v", spelling, err)
			}
			if accepted.ID != groupSpace {
				t.Fatalf("accepted ID = %q, want canonical %q", accepted.ID, groupSpace)
			}
			_, bobKey, _ := ParseConversationSpace(groupSpace)
			bobBM := s.records[recKey(PersonalSpaceURI(bob), bob, CollectionBookmark)]
			if len(bobBM) != 1 || bobBM[0].RKey != bobKey {
				t.Fatalf("bob bookmarks = %+v", bobBM)
			}
			var storedBM BookmarkRecord
			_ = json.Unmarshal(bobBM[0].Value, &storedBM)
			if storedBM.Space != groupSpace {
				t.Fatalf("bookmark space = %q, want canonical %q", storedBM.Space, groupSpace)
			}

			aliceKP, err := groupkeys.GenerateKeyPair(time.Date(2026, 12, 20, 1, 0, 0, 0, time.UTC))
			if err != nil {
				t.Fatal(err)
			}
			if err := engine.PublishMemberKey(ctx, s.account(alice, srv), space, MemberKeyRecord{
				Type: CollectionMemberKey,
				Keys: []PublicKeyEntry{{
					KeyID: aliceKP.KeyID, Algorithm: aliceKP.Algorithm,
					PublicKey: aliceKP.PublicKey(), CreatedAt: "2026-12-20T00:00:00Z",
				}},
			}); err != nil {
				t.Fatalf("PublishMemberKey(%s): %v", spelling, err)
			}
			if _, found, err := engine.ConversationSettings(ctx, s.account(alice, srv), space, nil); err != nil || !found {
				t.Fatalf("ConversationSettings(%s) = found %v err %v", spelling, found, err)
			}
			keys, err := engine.ActiveMemberKeys(ctx, s.account(alice, srv), space, nil)
			if err != nil || len(keys) == 0 {
				t.Fatalf("ActiveMemberKeys(%s) = %+v, %v", spelling, keys, err)
			}
			seenAt := time.Date(2026, 12, 20, 2, 0, 0, 0, time.UTC)
			if err := engine.PushReadState(ctx, s.account(bob, srv), space, "", seenAt); err != nil {
				t.Fatalf("PushReadState(%s): %v", spelling, err)
			}
			if len(s.records[recKey(PersonalSpaceURI(bob), bob, CollectionReadState)]) != 1 {
				t.Fatal("PushReadState did not store canonical readState")
			}

			// SealAndPublishVideo: AAD wraps with canonical space, record stored canonical.
			bobKP, err := groupkeys.GenerateKeyPair(time.Date(2026, 12, 20, 1, 5, 0, 0, time.UTC))
			if err != nil {
				t.Fatal(err)
			}
			recipients := []groupkeys.Recipient{
				{DID: alice, KeyID: aliceKP.KeyID, Algorithm: aliceKP.Algorithm, PublicKey: aliceKP.PublicKey()},
				{DID: bob, KeyID: bobKP.KeyID, Algorithm: bobKP.Algorithm, PublicKey: bobKP.PublicKey()},
			}
			rkey, rec, cek, err := engine.SealAndPublishVideo(ctx, s.account(alice, srv), space,
				[]byte("init"), [][]byte{[]byte("seg0")}, []int64{5000}, 640, 480, nil, recipients)
			if err != nil {
				t.Fatalf("SealAndPublishVideo(%s): %v", spelling, err)
			}
			videoRecs := s.records[recKey(groupSpace, alice, CollectionVideo)]
			found := false
			for _, r := range videoRecs {
				if r.RKey == rkey {
					found = true
				}
			}
			if !found {
				t.Fatalf("video record not stored under canonical space %q", groupSpace)
			}
			if _, err := engine.FetchVideoRecord(ctx, s.account(alice, srv), space, alice, rkey); err != nil {
				t.Fatalf("FetchVideoRecord(%s): %v", spelling, err)
			}
			initBytes, err := engine.DownloadVerifiedBlob(ctx, s.account(alice, srv), space, alice, rec.Media.Init)
			if err != nil || string(initBytes) == "" {
				t.Fatalf("DownloadVerifiedBlob(%s) err=%v", spelling, err)
			}
			envBytes := s.blobs[alice+"\n"+rec.Media.Key.Envelope.Ref.Link]
			gotCEK, err := groupkeys.UnwrapCEK(groupkeys.WrapContext{SpaceURI: groupSpace, AuthorDID: alice, RKey: rkey},
				bob, []*groupkeys.KeyPair{bobKP}, envBytes)
			if err != nil || string(gotCEK) != string(cek) {
				t.Fatalf("canonical AAD unwrap failed for %s: %v", spelling, err)
			}

			// Remove/Withdraw/Leave canonicalize their cache-visible operations too.
			if err := engine.LeaveConversation(ctx, s.account(bob, srv), space, ""); err != nil {
				t.Fatalf("LeaveConversation(%s): %v", spelling, err)
			}
			if err := engine.WithdrawInvitation(ctx, s.account(alice, srv), space, carol); err != nil {
				t.Fatalf("WithdrawInvitation(%s): %v", spelling, err)
			}
			if err := engine.RemoveMember(ctx, s.account(alice, srv), space, bob); err != nil {
				t.Fatalf("RemoveMember(%s): %v", spelling, err)
			}
		})
	}
}

// Findings 5, 6, 11: declaration fetch failures fail closed; atgrp authority is
// resolved when an explicitly configured group host matches the owner DID's
// resolved host; unresolvable authority with a configured host returns
// ErrGroupHostRequired; forbidden maps to ErrPermissionDenied.
func TestRound3ActiveMemberKeysAuthorityAndFailClosed(t *testing.T) {
	s, srv := newStatefulTestServer(t)
	ctx := context.Background()
	const alice, bob, carol = "did:plc:alice", "did:plc:bob", "did:plc:carol"
	pds := testPDSClient(srv)
	grpClient := &groups.Client{HTTP: srv.Client(), Spaces: pds, Host: srv.URL}
	engine := NewSyncEngine(pds, grpClient, testSpaceSigner(t))

	// Direct declaration error propagates instead of silently dropping bob.
	dm, err := engine.StartDirectSpace(ctx, s.account(alice, srv), bob, nil)
	if err != nil {
		t.Fatal(err)
	}
	bobKP, err := groupkeys.GenerateKeyPair(time.Date(2026, 12, 20, 1, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.PublishDeclaration(ctx, s.account(bob, srv), DeclarationRecord{
		Type: CollectionDeclaration,
		Keys: []PublicKeyEntry{{
			KeyID: bobKP.KeyID, Algorithm: bobKP.Algorithm, PublicKey: bobKP.PublicKey(), CreatedAt: "2026-12-20T00:00:00Z",
		}},
	}); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	s.failPublicRecord[bob+"\n"+CollectionDeclaration] = true
	s.mu.Unlock()
	if _, err := engine.ActiveMemberKeys(ctx, s.account(alice, srv), dm.ID, nil); err == nil {
		t.Fatal("ActiveMemberKeys swallowed declaration fetch error")
	}
	s.mu.Lock()
	delete(s.failPublicRecord, bob+"\n"+CollectionDeclaration)
	s.mu.Unlock()
	keys, err := engine.ActiveMemberKeys(ctx, s.account(alice, srv), dm.ID, nil)
	if err != nil || len(keys) != 1 || keys[0].DID != bob {
		t.Fatalf("ActiveMemberKeys after fixing declaration = %+v, %v", keys, err)
	}

	// atgrp group authority resolved without configured host.
	atgrpSpace, err := engine.CreateConversationSpace(ctx, s.account(alice, srv), "Lazy Host", []int{3})
	if err != nil {
		t.Fatal(err)
	}
	ownerDID, _, _ := ParseConversationSpace(atgrpSpace)
	if ownerDID == alice {
		t.Fatal("expected atgrp group-owned space")
	}
	if err := engine.InviteMember(ctx, s.account(alice, srv), atgrpSpace, bob); err != nil {
		t.Fatal(err)
	}
	if err := engine.InviteMember(ctx, s.account(alice, srv), atgrpSpace, carol); err != nil {
		t.Fatal(err)
	}
	carolKP, err := groupkeys.GenerateKeyPair(time.Date(2026, 12, 20, 1, 2, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.PublishDeclaration(ctx, s.account(carol, srv), DeclarationRecord{
		Type: CollectionDeclaration,
		Keys: []PublicKeyEntry{{
			KeyID: carolKP.KeyID, Algorithm: carolKP.Algorithm, PublicKey: carolKP.PublicKey(), CreatedAt: "2026-12-20T00:00:00Z",
		}},
	}); err != nil {
		t.Fatal(err)
	}
	// Configured group host matching owner DID resolves authoritative group
	// roles/members (including carol beyond partial hints).
	if _, err := engine.RenameConversation(ctx, s.account(alice, srv), atgrpSpace, "Resolved", nil); err != nil {
		t.Fatalf("owner Rename with matching configured host: %v", err)
	}
	if err := engine.InviteMember(ctx, s.account(alice, srv), atgrpSpace, "did:plc:dave"); err != nil {
		t.Fatalf("owner Invite with matching configured host: %v", err)
	}
	// Only a partial hint is supplied; authoritative group membership must still
	// include carol's key.
	keys, err = engine.ActiveMemberKeys(ctx, s.account(alice, srv), atgrpSpace, []string{alice, bob})
	if err != nil {
		t.Fatalf("configured-host ActiveMemberKeys: %v", err)
	}
	byDID := map[string]bool{}
	for _, k := range keys {
		byDID[k.DID] = true
	}
	if !byDID[bob] || !byDID[carol] {
		t.Fatalf("configured-host ActiveMemberKeys = %+v, want bob+carol authoritative members", keys)
	}
	// Member accept works through matching configured group authority too.
	if _, err := engine.AcceptInvitation(ctx, s.account(bob, srv), atgrpSpace); err != nil {
		t.Fatalf("member Accept with matching configured host: %v", err)
	}
	// Configured group host without a DID resolver cannot verify host match:
	// explicit actionable error.
	noResolvePDS := &spaces.Client{HTTP: srv.Client()}
	unavailable := NewSyncEngine(noResolvePDS, grpClient, testSpaceSigner(t))
	if _, err := unavailable.ActiveMemberKeys(ctx, s.account(alice, srv), atgrpSpace, nil); !errors.Is(err, ErrGroupHostRequired) {
		t.Fatalf("unavailable ActiveMemberKeys err = %v, want ErrGroupHostRequired", err)
	}
	if _, err := unavailable.RenameConversation(ctx, s.account(alice, srv), atgrpSpace, "X", nil); !errors.Is(err, ErrGroupHostRequired) {
		t.Fatalf("unavailable Rename err = %v, want ErrGroupHostRequired", err)
	}
	// Forbidden group lookup maps to ErrPermissionDenied.
	s.mu.Lock()
	s.getGroupForbidden = true
	s.mu.Unlock()
	if _, err := engine.RenameConversation(ctx, s.account(alice, srv), atgrpSpace, "X", nil); !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("forbidden Rename err = %v, want ErrPermissionDenied", err)
	}
	if _, err := engine.ActiveMemberKeys(ctx, s.account(alice, srv), atgrpSpace, nil); !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("forbidden ActiveMemberKeys err = %v, want ErrPermissionDenied", err)
	}
	s.mu.Lock()
	s.getGroupForbidden = false
	s.mu.Unlock()

	// Forbidden space credential maps to ErrPermissionDenied as well as
	// preserving spaces.ErrForbidden.
	const stranger = "did:plc:stranger"
	if _, err := engine.AcceptInvitation(ctx, s.account(stranger, srv), dm.ID); !errors.Is(err, ErrPermissionDenied) || !errors.Is(err, spaces.ErrForbidden) {
		t.Fatalf("stranger Accept err = %v, want ErrPermissionDenied+ErrForbidden", err)
	}
	if err := engine.LeaveConversation(ctx, s.account(stranger, srv), atgrpSpace, ""); !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("stranger Leave err = %v, want ErrPermissionDenied", err)
	}
	if err := engine.LeaveConversation(ctx, s.account(bob, srv), atgrpSpace, ""); err != nil {
		t.Fatal(err)
	}
	if err := engine.LeaveConversation(ctx, s.account(bob, srv), atgrpSpace, ""); !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("ex-member Leave retry err = %v, want ErrPermissionDenied", err)
	}
}

// Finding 10: PushReadState fails closed on malformed existing records and
// serializes concurrent read-modify-write pushes so an older push cannot win.
func TestRound3PushReadStateMalformedAndConcurrentMonotonic(t *testing.T) {
	s, srv := newStatefulTestServer(t)
	ctx := context.Background()
	const alice, bob = "did:plc:alice", "did:plc:bob"
	engine := NewSyncEngine(testPDSClient(srv), nil, testSpaceSigner(t))
	dm, err := engine.StartDirectSpace(ctx, s.account(alice, srv), bob, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, key, _ := ParseConversationSpace(dm.ID)
	personal := PersonalSpaceURI(alice)
	malformed := ReadStateRecord{Type: CollectionReadState, LastSeenAt: "not-a-timestamp"}
	s.mu.Lock()
	raw, _ := json.Marshal(malformed)
	s.putRecord(personal, alice, CollectionReadState, key, raw)
	s.mu.Unlock()
	if err := engine.PushReadState(ctx, s.account(alice, srv), dm.ID, "", time.Date(2026, 12, 20, 9, 30, 0, 0, time.UTC)); err == nil {
		t.Fatal("PushReadState overwrote malformed existing readState")
	}
	recs := s.records[recKey(personal, alice, CollectionReadState)]
	if len(recs) != 1 || string(recs[0].Value) != string(raw) {
		t.Fatalf("malformed readState was overwritten: %+v", recs)
	}

	// Reset to a valid older record and race two engines with reversed scheduling.
	initial := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	s.mu.Lock()
	s.records[recKey(personal, alice, CollectionReadState)] = nil
	s.mu.Unlock()
	if err := engine.PushReadState(ctx, s.account(alice, srv), dm.ID, "", initial); err != nil {
		t.Fatal(err)
	}
	older := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	newer := time.Date(2026, 12, 20, 11, 0, 0, 0, time.UTC)

	var puts atomic.Int32
	entered := make(chan struct{})
	release := make(chan struct{})
	s.mu.Lock()
	s.beforePutReadState = func() {
		if puts.Add(1) == 1 {
			close(entered)
			<-release
		}
	}
	s.mu.Unlock()

	engineA := NewSyncEngine(testPDSClient(srv), nil, testSpaceSigner(t))
	engineB := NewSyncEngine(testPDSClient(srv), nil, testSpaceSigner(t))
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	wg.Add(1)
	go func() {
		defer wg.Done()
		errs <- engineA.PushReadState(ctx, s.account(alice, srv), dm.ID, "", older)
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("first PushReadState never reached PutRecord")
	}
	wg.Add(1)
	bDone := make(chan struct{})
	go func() {
		defer wg.Done()
		defer close(bDone)
		errs <- engineB.PushReadState(ctx, s.account(alice, srv), dm.ID, "", newer)
	}()
	select {
	case <-bDone:
		// Without serialization B finishes while A is blocked, so releasing A
		// below would overwrite newer with older and fail the final assertion.
	case <-time.After(200 * time.Millisecond):
		// With serialization B is waiting on the per-cursor lock.
	}
	close(release)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent PushReadState: %v", err)
		}
	}
	recs = s.records[recKey(personal, alice, CollectionReadState)]
	if len(recs) != 1 {
		t.Fatalf("readState count = %d", len(recs))
	}
	var got ReadStateRecord
	if err := json.Unmarshal(recs[0].Value, &got); err != nil {
		t.Fatal(err)
	}
	if got.LastSeenAt != newer.Format(time.RFC3339Nano) {
		t.Fatalf("concurrent final lastSeenAt = %q, want newer %q", got.LastSeenAt, newer.Format(time.RFC3339Nano))
	}
}

// Finding 12: Leave never trusts a caller-supplied bookmark rkey for a
// different conversation; unrelated bookmarks and readState survive.
func TestRound3LeaveIgnoresUnrelatedBookmarkRKey(t *testing.T) {
	s, srv := newStatefulTestServer(t)
	ctx := context.Background()
	const alice, bob, carol = "did:plc:alice", "did:plc:bob", "did:plc:carol"
	engine := NewSyncEngine(testPDSClient(srv), nil, testSpaceSigner(t))

	dmA, err := engine.StartDirectSpace(ctx, s.account(alice, srv), bob, nil)
	if err != nil {
		t.Fatal(err)
	}
	dmB, err := engine.StartDirectSpace(ctx, s.account(carol, srv), bob, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := engine.AcceptInvitation(ctx, s.account(bob, srv), dmA.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.AcceptInvitation(ctx, s.account(bob, srv), dmB.ID); err != nil {
		t.Fatal(err)
	}
	_, keyA, _ := ParseConversationSpace(dmA.ID)
	_, keyB, _ := ParseConversationSpace(dmB.ID)
	bobPersonal := PersonalSpaceURI(bob)
	rsB, _ := json.Marshal(ReadStateRecord{Type: CollectionReadState, LastSeenAt: "2026-12-20T10:00:00Z"})
	s.mu.Lock()
	s.putRecord(bobPersonal, bob, CollectionReadState, keyB, rsB)
	s.mu.Unlock()

	// Leaving conversation A while supplying B's rkey must only touch A.
	if err := engine.LeaveConversation(ctx, s.account(bob, srv), dmA.ID, keyB); err != nil {
		t.Fatalf("Leave A with rkey B: %v", err)
	}
	bookmarks := s.records[recKey(bobPersonal, bob, CollectionBookmark)]
	foundB := false
	foundAArchived := false
	for _, rec := range bookmarks {
		switch rec.RKey {
		case keyB:
			foundB = true
		case keyA:
			var bm BookmarkRecord
			_ = json.Unmarshal(rec.Value, &bm)
			foundAArchived = bm.Archived
		}
	}
	if !foundB || !foundAArchived {
		t.Fatalf("bookmarks after Leave A with rkey B = %+v (foundB=%v archivedA=%v)", bookmarks, foundB, foundAArchived)
	}
	if len(s.records[recKey(bobPersonal, bob, CollectionReadState)]) != 1 {
		t.Fatal("unrelated readState B was deleted")
	}

	// Supplying a mismatched key for a space with no bookmark must not delete B.
	unknown := fmt.Sprintf("at://%s/space/%s/3k7unknown0001", alice, SpaceType)
	if err := engine.LeaveConversation(ctx, s.account(bob, srv), unknown, keyB); err == nil {
		t.Fatal("Leave of non-member space succeeded")
	}
	if len(s.records[recKey(bobPersonal, bob, CollectionReadState)]) != 1 {
		t.Fatal("non-member Leave deleted unrelated readState B")
	}
}

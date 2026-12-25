package waffle

import (
	"context"
	"errors"
	"strings"
	"testing"

	"tangled.org/agbocsardi.com/sippy/core/atproto/groups"
	"tangled.org/agbocsardi.com/sippy/core/atproto/spaces"
)

// Review round 4 finding 1: plain PDS group probes answering 404
// XRPCNotSupported (not only GroupNotFound) fall back to user-owned rules.
func TestRound4PlainPDSGroupProbeFallback(t *testing.T) {
	s, srv := newStatefulTestServer(t)
	ctx := context.Background()
	const alice, bob = "did:plc:alice", "did:plc:bob"
	engine := NewSyncEngine(testPDSClient(srv), nil, testSpaceSigner(t))
	space, err := engine.CreateConversationSpace(ctx, s.account(alice, srv), "Plain Group", []int{3})
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.InviteMember(ctx, s.account(alice, srv), space, bob); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	s.groupNotFoundName = "XRPCNotSupported"
	s.mu.Unlock()

	accepted, err := engine.AcceptInvitationWithHints(ctx, s.account(bob, srv), space, []string{alice, bob})
	if err != nil {
		t.Fatalf("Accept with plain PDS XRPCNotSupported probe: %v", err)
	}
	if accepted.ID != space || accepted.Kind != KindGroup {
		t.Fatalf("accepted = %+v", accepted)
	}
	res, err := engine.Sync(ctx, s.account(bob, srv))
	if err != nil {
		t.Fatalf("Sync with plain PDS XRPCNotSupported probe: %v", err)
	}
	if len(res.Snapshot.Conversations) != 1 || res.Snapshot.Conversations[0].ID != space {
		t.Fatalf("synced conversations = %+v", res.Snapshot.Conversations)
	}
}

// Review round 4 finding 2: atgrp Accept never ignores a failed
// GetSpaceCredential or settings read and never fakes acceptance.
func TestRound4AtgrpAcceptFailsClosedOnCredentialError(t *testing.T) {
	s, srv := newStatefulTestServer(t)
	ctx := context.Background()
	const alice, bob = "did:plc:alice", "did:plc:bob"
	pds := testPDSClient(srv)
	grpClient := &groups.Client{HTTP: srv.Client(), Spaces: pds, Host: srv.URL}
	engine := NewSyncEngine(pds, grpClient, testSpaceSigner(t))
	space, err := engine.CreateConversationSpace(ctx, s.account(alice, srv), "Atgrp", []int{3})
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.InviteMember(ctx, s.account(alice, srv), space, bob); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	s.denySpaceCredential[space] = true
	s.mu.Unlock()
	if _, err := engine.AcceptInvitation(ctx, s.account(bob, srv), space); !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("Accept with denied space credential err = %v, want ErrPermissionDenied", err)
	}
	if recs := s.records[recKey(PersonalSpaceURI(bob), bob, CollectionBookmark)]; len(recs) != 0 {
		t.Fatalf("failed atgrp Accept wrote bookmark: %+v", recs)
	}
	s.mu.Lock()
	delete(s.denySpaceCredential, space)
	s.mu.Unlock()
	if _, err := engine.AcceptInvitation(ctx, s.account(bob, srv), space); err != nil {
		t.Fatalf("Accept after credential restored: %v", err)
	}
}

// Review round 4 finding 3: Sync skips a conversation whose group authority is
// forbidden rather than aborting every other bookmark.
func TestRound4SyncSkipsForbiddenGroupAuthority(t *testing.T) {
	s, srv := newStatefulTestServer(t)
	ctx := context.Background()
	const alice, bob = "did:plc:alice", "did:plc:bob"
	pds := testPDSClient(srv)
	grpClient := &groups.Client{HTTP: srv.Client(), Spaces: pds, Host: srv.URL}
	engine := NewSyncEngine(pds, grpClient, testSpaceSigner(t))

	groupSpace, err := engine.CreateConversationSpace(ctx, s.account(alice, srv), "Forbidden", []int{3})
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.InviteMember(ctx, s.account(alice, srv), groupSpace, bob); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.AcceptInvitation(ctx, s.account(bob, srv), groupSpace); err != nil {
		t.Fatal(err)
	}
	dm, err := engine.StartDirectSpace(ctx, s.account(alice, srv), bob, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := engine.AcceptInvitation(ctx, s.account(bob, srv), dm.ID); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	s.getGroupForbidden = true
	s.mu.Unlock()
	res, err := engine.Sync(ctx, s.account(bob, srv))
	if err != nil {
		t.Fatalf("Sync aborted on one forbidden group authority: %v", err)
	}
	if len(res.Snapshot.Conversations) != 1 || res.Snapshot.Conversations[0].ID != dm.ID {
		t.Fatalf("synced conversations = %+v, want only direct %q", res.Snapshot.Conversations, dm.ID)
	}
	s.mu.Lock()
	s.getGroupForbidden = false
	s.mu.Unlock()
	res, err = engine.Sync(ctx, s.account(bob, srv))
	if err != nil {
		t.Fatalf("Sync after restoring group authority: %v", err)
	}
	if len(res.Snapshot.Conversations) != 2 {
		t.Fatalf("restored Sync conversations = %+v, want 2", res.Snapshot.Conversations)
	}
}

// Review round 4 findings 6 and 7: member-space 403 maps to permission denied;
// configured host failures map to ErrGroupHostRequired.
func TestRound4AtgrpMemberErrorsAndHostFailure(t *testing.T) {
	s, srv := newStatefulTestServer(t)
	ctx := context.Background()
	const alice, bob = "did:plc:alice", "did:plc:bob"
	pds := testPDSClient(srv)
	grpClient := &groups.Client{HTTP: srv.Client(), Spaces: pds, Host: srv.URL}
	engine := NewSyncEngine(pds, grpClient, testSpaceSigner(t))
	space, err := engine.CreateConversationSpace(ctx, s.account(alice, srv), "Members", []int{3})
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.InviteMember(ctx, s.account(alice, srv), space, bob); err != nil {
		t.Fatal(err)
	}
	ownerDID, _, _ := ParseConversationSpace(space)
	membersSpace := "at://" + ownerDID + "/space/" + atgrpMembersSpaceType + "/self"
	s.mu.Lock()
	s.denySpaceCredential[membersSpace] = true
	s.mu.Unlock()
	if _, err := engine.ActiveMemberKeys(ctx, s.account(alice, srv), space, nil); !errors.Is(err, ErrPermissionDenied) || !errors.Is(err, spaces.ErrForbidden) {
		t.Fatalf("ActiveMemberKeys member-space 403 = %v, want ErrPermissionDenied+ErrForbidden", err)
	}
	s.mu.Lock()
	delete(s.denySpaceCredential, membersSpace)
	s.getGroup500 = true
	s.mu.Unlock()
	if _, err := engine.ActiveMemberKeys(ctx, s.account(alice, srv), space, nil); !errors.Is(err, ErrGroupHostRequired) {
		t.Fatalf("ActiveMemberKeys configured-host 500 = %v, want ErrGroupHostRequired", err)
	}
	if _, err := engine.RenameConversation(ctx, s.account(alice, srv), space, "X", nil); !errors.Is(err, ErrGroupHostRequired) {
		t.Fatalf("Rename configured-host 500 = %v, want ErrGroupHostRequired", err)
	}
}

// Review round 4 finding 8: group-host CreateSpace returning the equivalent
// at:// spelling is canonicalized rather than rejected.
func TestRound4AtgrpCreateSpaceAtURI(t *testing.T) {
	s, srv := newStatefulTestServer(t)
	ctx := context.Background()
	const alice = "did:plc:alice"
	pds := testPDSClient(srv)
	grpClient := &groups.Client{HTTP: srv.Client(), Spaces: pds, Host: srv.URL}
	engine := NewSyncEngine(pds, grpClient, testSpaceSigner(t))
	s.mu.Lock()
	s.atgrpCreateSpaceAlt = true
	s.mu.Unlock()
	space, err := engine.CreateConversationSpace(ctx, s.account(alice, srv), "Alt Group", []int{3})
	if err != nil {
		t.Fatalf("CreateConversationSpace with at:// group CreateSpace: %v", err)
	}
	if !strings.HasPrefix(space, "at://") || !strings.Contains(space, "/space/") {
		t.Fatalf("space = %q, want canonical at://<owner>/space/...", space)
	}
	settings := s.records[recKey(space, alice, CollectionSettings)]
	if len(settings) == 0 {
		t.Fatal("initial settings not stored under canonical space")
	}
}

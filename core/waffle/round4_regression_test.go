package waffle

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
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

func TestGroupDiscoveryAbsentHostSkipsAtgrp(t *testing.T) {
	s, srv := newStatefulTestServer(t)
	ctx := context.Background()
	const alice, bob = "did:plc:alice", "did:plc:bob"

	// Simulate a plain PDS that rejects org.atgrp.internal.getGroup with 400 InvalidToken.
	s.mu.Lock()
	s.getGroupStatus = http.StatusBadRequest
	s.getGroupErrorName = "InvalidToken"
	s.mu.Unlock()

	engine := NewSyncEngine(testPDSClient(srv), nil, testSpaceSigner(t))
	dm, err := engine.StartDirectSpace(ctx, s.account(alice, srv), bob, nil)
	if err != nil {
		t.Fatalf("StartDirectSpace: %v", err)
	}
	accepted, err := engine.AcceptInvitation(ctx, s.account(bob, srv), dm.ID)
	if err != nil {
		t.Fatalf("AcceptInvitation without group host: %v", err)
	}
	if accepted.ID != dm.ID || accepted.Kind != KindDirect {
		t.Fatalf("accepted = %+v, want direct %s", accepted, dm.ID)
	}
	if _, err := engine.Sync(ctx, s.account(bob, srv)); err != nil {
		t.Fatalf("Sync without group host: %v", err)
	}
	if _, err := engine.ActiveMemberKeys(ctx, s.account(bob, srv), dm.ID, []string{alice, bob}); err != nil {
		t.Fatalf("ActiveMemberKeys without group host: %v", err)
	}
	if err := engine.LeaveConversation(ctx, s.account(bob, srv), dm.ID, ""); err != nil {
		t.Fatalf("LeaveConversation without group host: %v", err)
	}

	s.mu.Lock()
	calls := s.getGroupCalls
	s.mu.Unlock()
	if calls != 0 {
		t.Fatalf("getGroupCalls = %d, want 0 when no group host is configured", calls)
	}
}

func TestGroupDiscoveryMismatchedHostSkipsAtgrp(t *testing.T) {
	s, srv := newStatefulTestServer(t)
	ctx := context.Background()
	const alice, bob = "did:plc:alice", "did:plc:bob"

	var foreignCalls int
	foreignHost := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		foreignCalls++
		http.Error(w, `{"error":"UnexpectedCall"}`, http.StatusInternalServerError)
	}))
	t.Cleanup(foreignHost.Close)

	s.mu.Lock()
	s.getGroupStatus = http.StatusBadRequest
	s.getGroupErrorName = "InvalidToken"
	s.mu.Unlock()

	pds := testPDSClient(srv)
	mismatchedGroups := &groups.Client{HTTP: foreignHost.Client(), Spaces: pds, Host: foreignHost.URL}
	engine := NewSyncEngine(pds, mismatchedGroups, testSpaceSigner(t))

	dm, err := engine.StartDirectSpace(ctx, s.account(alice, srv), bob, nil)
	if err != nil {
		t.Fatalf("StartDirectSpace: %v", err)
	}
	if _, err := engine.AcceptInvitation(ctx, s.account(bob, srv), dm.ID); err != nil {
		t.Fatalf("AcceptInvitation with mismatched group host: %v", err)
	}
	if _, err := engine.Sync(ctx, s.account(bob, srv)); err != nil {
		t.Fatalf("Sync with mismatched group host: %v", err)
	}
	if _, err := engine.ActiveMemberKeys(ctx, s.account(bob, srv), dm.ID, []string{alice, bob}); err != nil {
		t.Fatalf("ActiveMemberKeys with mismatched group host: %v", err)
	}
	if err := engine.LeaveConversation(ctx, s.account(bob, srv), dm.ID, ""); err != nil {
		t.Fatalf("LeaveConversation with mismatched group host: %v", err)
	}

	s.mu.Lock()
	pdsGetGroupCalls := s.getGroupCalls
	s.mu.Unlock()
	if pdsGetGroupCalls != 0 || foreignCalls != 0 {
		t.Fatalf("unexpected org.atgrp calls: pds=%d foreign=%d, want 0/0", pdsGetGroupCalls, foreignCalls)
	}
}

func TestGroupDiscoveryMatchingHostAndErrorPropagation(t *testing.T) {
	t.Run("matching-host-group", func(t *testing.T) {
		s, srv := newStatefulTestServer(t)
		ctx := context.Background()
		const alice, bob = "did:plc:alice", "did:plc:bob"
		pds := testPDSClient(srv)
		// Uppercase scheme/trailing slash verifies SameHostOrigin normalization.
		grpClient := &groups.Client{HTTP: srv.Client(), Spaces: pds, Host: srv.URL + "/"}
		engine := NewSyncEngine(pds, grpClient, testSpaceSigner(t))

		space, err := engine.CreateConversationSpace(ctx, s.account(alice, srv), "Matched Group", []int{3})
		if err != nil {
			t.Fatalf("CreateConversationSpace: %v", err)
		}
		if err := engine.InviteMember(ctx, s.account(alice, srv), space, bob); err != nil {
			t.Fatalf("InviteMember: %v", err)
		}
		accepted, err := engine.AcceptInvitation(ctx, s.account(bob, srv), space)
		if err != nil {
			t.Fatalf("AcceptInvitation: %v", err)
		}
		if accepted.Kind != KindGroup {
			t.Fatalf("accepted.Kind = %q, want %q", accepted.Kind, KindGroup)
		}
		s.mu.Lock()
		calls := s.getGroupCalls
		s.mu.Unlock()
		if calls == 0 {
			t.Fatal("expected org.atgrp.internal.getGroup call for matching group host")
		}
	})

	for _, tc := range []struct {
		name      string
		status    int
		errName   string
		nonGroup  bool
		wantUnav  bool
		wantUnaut bool
	}{
		{name: "404-GroupNotFound-is-non-group", status: http.StatusNotFound, errName: "GroupNotFound", nonGroup: true},
		{name: "404-XRPCNotSupported-is-non-group", status: http.StatusNotFound, errName: "XRPCNotSupported", nonGroup: true},
		{name: "501-NotImplemented-is-non-group", status: http.StatusNotImplemented, errName: "NotImplemented", nonGroup: true},
		{name: "400-InvalidToken-propagates", status: http.StatusBadRequest, errName: "InvalidToken"},
		{name: "401-Unauthorized-propagates", status: http.StatusUnauthorized, errName: "InvalidToken", wantUnaut: true},
		{name: "500-InternalServerError-propagates", status: http.StatusInternalServerError, errName: "InternalServerError"},
		{name: "502-BadGateway-propagates", status: http.StatusBadGateway, errName: "BadGateway", wantUnav: true},
		{name: "503-ServiceUnavailable-propagates", status: http.StatusServiceUnavailable, errName: "ServiceUnavailable", wantUnav: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, srv := newStatefulTestServer(t)
			ctx := context.Background()
			const alice, bob = "did:plc:alice", "did:plc:bob"
			pds := testPDSClient(srv)
			plainEngine := NewSyncEngine(pds, nil, testSpaceSigner(t))
			dm, err := plainEngine.StartDirectSpace(ctx, s.account(alice, srv), bob, nil)
			if err != nil {
				t.Fatalf("StartDirectSpace: %v", err)
			}

			s.mu.Lock()
			s.getGroupStatus = tc.status
			s.getGroupErrorName = tc.errName
			s.mu.Unlock()

			grpClient := &groups.Client{HTTP: srv.Client(), Spaces: pds, Host: srv.URL}
			engine := NewSyncEngine(pds, grpClient, testSpaceSigner(t))
			got, err := engine.AcceptInvitation(ctx, s.account(bob, srv), dm.ID)
			if tc.nonGroup {
				if err != nil {
					t.Fatalf("AcceptInvitation status=%d err = %v, want non-group simplespace fallback", tc.status, err)
				}
				if got.ID != dm.ID || got.Kind != KindDirect {
					t.Fatalf("AcceptInvitation = %+v, want direct %s", got, dm.ID)
				}
				return
			}
			if err == nil {
				t.Fatalf("AcceptInvitation status=%d (%s) succeeded, want error propagation (must not downgrade to simplespace)", tc.status, tc.errName)
			}
			if !errors.Is(err, ErrGroupHostRequired) {
				t.Fatalf("err = %v, want ErrGroupHostRequired", err)
			}
			var xerr *spaces.XRPCError
			if !errors.As(err, &xerr) || xerr.Status != tc.status || xerr.Name != tc.errName {
				t.Fatalf("xrpc error = %+v (err=%v), want status=%d name=%q", xerr, err, tc.status, tc.errName)
			}
			if tc.wantUnaut && !errors.Is(err, spaces.ErrUnauthorized) {
				t.Fatalf("err = %v, want spaces.ErrUnauthorized", err)
			}
			if tc.wantUnav && !errors.Is(err, spaces.ErrUnavailable) {
				t.Fatalf("err = %v, want spaces.ErrUnavailable", err)
			}
		})
	}
}

package atbackend

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"waffle-app/internal/atproto/oauth"
	"waffle-app/internal/storage"
)

// fakeHandles resolves handles from a fixed table.
type fakeHandles map[string]string

func (h fakeHandles) ResolveHandle(ctx context.Context, raw string) (string, string, error) {
	handle := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(raw), "@"))
	if !strings.Contains(handle, ".") {
		return "", "", fmt.Errorf("bad handle: %w", oauth.ErrInvalidInput)
	}
	did, ok := h[handle]
	if !ok {
		return "", "", errors.New("no such handle")
	}
	return did, handle, nil
}

func (f *convFixture) withHandles() {
	f.srv.Handles = fakeHandles{
		convAliceHandle: convAliceDID,
		convBobHandle:   convBobDID,
		"carol.test":    "did:plc:carol", // never signed in to Waffle
	}
}

func TestCreateDirectConversation(t *testing.T) {
	f := newConvFixture(t)
	f.withHandles()

	rec := call(t, f.srv.createConversation, http.MethodPost, "/api/conversations", nil, convAlice,
		`{"kind":"direct","handle":"@Bob.Test"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d (%s), want 201", rec.Code, rec.Body.String())
	}
	got := decodeBody[conversationResponse](t, rec)
	if got.Kind != storage.KindDirect || got.Role != "owner" || got.Peer == nil ||
		got.Peer.DID != convBobDID || got.Peer.Handle != convBobHandle || got.Peer.Status != "invited" {
		t.Fatalf("body = %+v (peer %+v)", got, got.Peer)
	}
	if len(f.spaces.createdSpaces) != 1 {
		t.Fatalf("created spaces = %v", f.spaces.createdSpaces)
	}
	// Bob sees the invite; nothing is granted until he accepts.
	if len(f.spaces.putCalls) != 0 {
		t.Fatalf("put calls before accept = %v", f.spaces.putCalls)
	}
	invites := decodeBody[[]inviteResponse](t,
		call(t, f.srv.listInvites, http.MethodGet, "/api/invites", nil, convBob, ""))
	if len(invites) != 1 || invites[0].ConversationID != got.ID || invites[0].Kind != storage.KindDirect ||
		invites[0].InviterHandle != convAliceHandle {
		t.Fatalf("bob's invites = %+v", invites)
	}

	// Starting the same 1:1 again, from either side, opens the existing one.
	again := call(t, f.srv.createConversation, http.MethodPost, "/api/conversations", nil, convAlice,
		`{"kind":"direct","handle":"bob.test"}`)
	if again.Code != http.StatusOK || decodeBody[conversationResponse](t, again).ID != got.ID {
		t.Fatalf("repeat create = %d %s", again.Code, again.Body.String())
	}
	if len(f.spaces.createdSpaces) != 1 {
		t.Fatalf("repeat create made another space: %v", f.spaces.createdSpaces)
	}

	accepted := f.accept(t, got.ID, convBob)
	if accepted.Code != http.StatusOK {
		t.Fatalf("accept = %d %s", accepted.Code, accepted.Body.String())
	}
	joined := decodeBody[conversationResponse](t, accepted)
	if joined.Role != "member" || joined.Peer == nil || joined.Peer.DID != convAliceDID ||
		joined.Peer.Handle != convAliceHandle || joined.Peer.Status != "joined" {
		t.Fatalf("bob's view = %+v (peer %+v)", joined, joined.Peer)
	}
	fromBob := call(t, f.srv.createConversation, http.MethodPost, "/api/conversations", nil, convBob,
		`{"kind":"direct","handle":"alice.test"}`)
	if fromBob.Code != http.StatusOK || decodeBody[conversationResponse](t, fromBob).ID != got.ID {
		t.Fatalf("bob's create = %d %s", fromBob.Code, fromBob.Body.String())
	}
}

func TestCreateDirectConversationForSomeoneNotOnWaffle(t *testing.T) {
	f := newConvFixture(t)
	f.withHandles()

	rec := call(t, f.srv.createConversation, http.MethodPost, "/api/conversations", nil, convAlice,
		`{"kind":"direct","handle":"carol.test"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d (%s), want 201", rec.Code, rec.Body.String())
	}
	// The invite waits for carol's first sign-in.
	pending, err := f.db.ListATPInvitesForDID("did:plc:carol")
	if err != nil || len(pending) != 1 {
		t.Fatalf("carol's invites = %+v, %v", pending, err)
	}
}

func TestCreateDirectConversationRejectsBadInput(t *testing.T) {
	f := newConvFixture(t)
	f.withHandles()

	for _, tc := range []struct {
		body string
		code int
		err  string
	}{
		{`{"kind":"direct"}`, http.StatusBadRequest, "handle_required"},
		{`{"kind":"direct","handle":"nodot"}`, http.StatusBadRequest, "invalid_handle"},
		{`{"kind":"direct","handle":"ghost.test"}`, http.StatusNotFound, "handle_not_found"},
		{`{"kind":"direct","handle":"alice.test"}`, http.StatusBadRequest, "cannot_invite_self"},
		{`{"kind":"party"}`, http.StatusBadRequest, "invalid_kind"},
	} {
		rec := call(t, f.srv.createConversation, http.MethodPost, "/api/conversations", nil, convAlice, tc.body)
		if rec.Code != tc.code || decodeBody[map[string]string](t, rec)["error"] != tc.err {
			t.Fatalf("%s: %d %s, want %d %s", tc.body, rec.Code, rec.Body.String(), tc.code, tc.err)
		}
	}
	if len(f.spaces.createdSpaces) != 0 {
		t.Fatalf("created spaces = %v", f.spaces.createdSpaces)
	}
}

func TestCreateDirectGroupBackedNamesThePair(t *testing.T) {
	f := newConvFixture(t)
	f.withHandles()
	f.enableGroups()

	rec := call(t, f.srv.createConversation, http.MethodPost, "/api/conversations", nil, convAlice,
		`{"kind":"direct","handle":"bob.test"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d (%s), want 201", rec.Code, rec.Body.String())
	}
	if len(f.groups.displayNames) != 1 || f.groups.displayNames[0] != convAliceHandle+" & "+convBobHandle {
		t.Fatalf("group display names = %v", f.groups.displayNames)
	}
	id := decodeBody[conversationResponse](t, rec).ID
	if rec := f.accept(t, id, convBob); rec.Code != http.StatusOK {
		t.Fatalf("accept = %d %s", rec.Code, rec.Body.String())
	}
	if want := convGroupDID + "|" + convBobDID; len(f.groups.admitted) != 1 || f.groups.admitted[0] != want {
		t.Fatalf("admitted = %v", f.groups.admitted)
	}
}

func TestInviteMemberByHandle(t *testing.T) {
	f := newConvFixture(t)
	f.withHandles()
	f.seedConversation(t, "c1", "at://space/1", "Friends")

	invite := func(v Viewer, body string) map[string]string {
		rec := call(t, f.srv.inviteMember, http.MethodPost, "/api/conversations/c1/invites",
			map[string]string{"id": "c1"}, v, body)
		out := decodeBody[map[string]string](t, rec)
		out["status"] = fmt.Sprint(rec.Code)
		return out
	}

	if got := invite(convAlice, `{"handle":"bob.test"}`); got["status"] != "201" || got["did"] != convBobDID || got["role"] != "invited" {
		t.Fatalf("invite bob = %v", got)
	}
	// Members list shows the pending invite.
	members := decodeBody[struct {
		Members []memberResponse `json:"members"`
	}](t, call(t, f.srv.conversationMembers, http.MethodGet, "/api/conversations/c1/members",
		map[string]string{"id": "c1"}, convAlice, ""))
	if len(members.Members) != 2 || members.Members[1].Role != "invited" || members.Members[1].Handle != convBobHandle {
		t.Fatalf("members = %+v", members.Members)
	}

	if rec := f.accept(t, "c1", convBob); rec.Code != http.StatusOK {
		t.Fatalf("accept = %d %s", rec.Code, rec.Body.String())
	}
	if got := invite(convAlice, `{"handle":"bob.test"}`); got["status"] != "409" || got["error"] != "already_member" {
		t.Fatalf("re-invite member = %v", got)
	}
	// Only the owner invites.
	if got := invite(convBob, `{"handle":"carol.test"}`); got["status"] != "403" {
		t.Fatalf("member invite = %v", got)
	}
	if got := invite(convMallory, `{"handle":"carol.test"}`); got["status"] != "403" {
		t.Fatalf("outsider invite = %v", got)
	}
}

func TestDirectConversationsHaveNoAdminActions(t *testing.T) {
	f := newConvFixture(t)
	f.withHandles()
	rec := call(t, f.srv.createConversation, http.MethodPost, "/api/conversations", nil, convAlice,
		`{"kind":"direct","handle":"bob.test"}`)
	id := decodeBody[conversationResponse](t, rec).ID
	path := map[string]string{"id": id}

	if rec := call(t, f.srv.inviteMember, http.MethodPost, "/", path, convAlice, `{"handle":"carol.test"}`); rec.Code != http.StatusConflict {
		t.Fatalf("invite into 1:1 = %d %s", rec.Code, rec.Body.String())
	}
	if rec := call(t, f.srv.renameConversation, http.MethodPost, "/", path, convAlice, `{"title":"x"}`); rec.Code != http.StatusConflict {
		t.Fatalf("rename 1:1 = %d %s", rec.Code, rec.Body.String())
	}
}

func TestDeclineAndWithdrawInvite(t *testing.T) {
	f := newConvFixture(t)
	f.seedConversation(t, "c1", "at://space/1", "Friends")
	f.invite(t, "c1", convBob)

	decline := func(v Viewer) int {
		return call(t, f.srv.declineInvite, http.MethodPost, "/", map[string]string{"id": "c1"}, v, "").Code
	}
	if code := decline(convMallory); code != http.StatusNotFound {
		t.Fatalf("decline someone else's invite = %d", code)
	}
	if code := decline(convBob); code != http.StatusNoContent {
		t.Fatalf("decline = %d", code)
	}
	if rec := f.accept(t, "c1", convBob); rec.Code != http.StatusNotFound {
		t.Fatalf("accept after decline = %d", rec.Code)
	}

	f.invite(t, "c1", convBob)
	withdraw := func(v Viewer) int {
		return call(t, f.srv.withdrawInvite, http.MethodDelete, "/",
			map[string]string{"id": "c1", "did": convBobDID}, v, "").Code
	}
	if code := withdraw(convBob); code != http.StatusForbidden {
		t.Fatalf("invitee withdraw = %d", code)
	}
	if code := withdraw(convAlice); code != http.StatusNoContent {
		t.Fatalf("owner withdraw = %d", code)
	}
	if code := withdraw(convAlice); code != http.StatusNotFound {
		t.Fatalf("second withdraw = %d", code)
	}
	if len(f.spaces.putCalls) != 0 {
		t.Fatalf("put calls = %v, want none", f.spaces.putCalls)
	}
}

func TestAcceptRequiresAnInvite(t *testing.T) {
	f := newConvFixture(t)
	f.seedConversation(t, "c1", "at://space/1", "Friends")

	if rec := f.accept(t, "c1", convMallory); rec.Code != http.StatusNotFound {
		t.Fatalf("accept without invite = %d %s", rec.Code, rec.Body.String())
	}
	if len(f.spaces.putCalls) != 0 {
		t.Fatalf("put calls = %v", f.spaces.putCalls)
	}
}

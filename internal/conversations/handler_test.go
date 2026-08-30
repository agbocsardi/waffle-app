package conversations_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"
	"waffle-app/internal/auth"
	"waffle-app/internal/conversations"
	"waffle-app/internal/storage"
)

func setupTest(t *testing.T) (*storage.DB, *auth.Store) {
	t.Helper()

	f, err := os.CreateTemp("", "waffle_test_*.db")
	if err != nil {
		t.Fatalf("create temp db: %v", err)
	}
	f.Close()
	t.Cleanup(func() { os.Remove(f.Name()) })

	db, err := storage.New(f.Name())
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { db.Close() })

	return db, newSessionStore(t, db)
}

func newSessionStore(t *testing.T, db *storage.DB) *auth.Store {
	t.Helper()
	store, err := auth.NewStore(db.DB)
	if err != nil {
		t.Fatalf("create session store: %v", err)
	}
	return store
}

func authenticatedRequest(t *testing.T, sessions *auth.Store, username, method, target string) *http.Request {
	t.Helper()

	req, err := http.NewRequest(method, target, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}

	token, err := sessions.Create(username)
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	req.AddCookie(&http.Cookie{Name: "waffle_session", Value: token})
	return req
}

func TestCreate_WithoutSessionCreatesConversationAndSession(t *testing.T) {
	db, sessions := setupTest(t)

	body := bytes.NewBufferString(`{"name":"College Friends","username":"alice"}`)
	req, _ := http.NewRequest("POST", "/api/conversations", body)
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()

	h := conversations.NewHandler(db, sessions)
	h.Create(rr, req)

	if rr.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", rr.Code, rr.Body.String())
	}
	if len(rr.Result().Cookies()) == 0 {
		t.Fatal("expected a session cookie")
	}

	convs, err := db.GetConversationsByUsername("alice")
	if err != nil {
		t.Fatalf("GetConversationsByUsername: %v", err)
	}
	if len(convs) != 1 || convs[0].Name != "College Friends" {
		t.Fatalf("unexpected conversations: %+v", convs)
	}
}

func TestCreate_WithoutSessionRequiresUsername(t *testing.T) {
	db, sessions := setupTest(t)

	body := bytes.NewBufferString(`{"name":"College Friends"}`)
	req, _ := http.NewRequest("POST", "/api/conversations", body)
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()

	h := conversations.NewHandler(db, sessions)
	h.Create(rr, req)

	if rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", rr.Code)
	}
}

func TestCreate_UsesCookieConfig(t *testing.T) {
	db, sessions := setupTest(t)

	body := bytes.NewBufferString(`{"name":"College Friends","username":"alice"}`)
	req, _ := http.NewRequest("POST", "/api/conversations", body)
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()

	h := conversations.NewHandler(db, sessions)
	h.CookieConfig = auth.CookieConfig{Secure: true, MaxAge: 3600}
	h.Create(rr, req)

	cookies := rr.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("expected 1 cookie, got %d", len(cookies))
	}
	if !cookies[0].Secure || cookies[0].MaxAge != 3600 {
		t.Fatalf("cookie config was not applied: %+v", cookies[0])
	}
}

func TestMe_Unauthenticated(t *testing.T) {
	db, sessions := setupTest(t)

	req, _ := http.NewRequest("GET", "/api/me", nil)
	rr := httptest.NewRecorder()

	h := conversations.NewHandler(db, sessions)
	h.Me(rr, req)

	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rr.Code)
	}
}

func TestMe_ReturnsCurrentUserAndConversations(t *testing.T) {
	db, sessions := setupTest(t)

	if err := db.CreateConversation("conv-1", "invite-abc", "College Friends"); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if err := db.AddMember("conv-1", "alice"); err != nil {
		t.Fatalf("AddMember: %v", err)
	}

	req := authenticatedRequest(t, sessions, "alice", "GET", "/api/me")
	rr := httptest.NewRecorder()

	h := conversations.NewHandler(db, sessions)
	h.Me(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rr.Code, rr.Body.String())
	}

	var resp struct {
		Username      string `json:"username"`
		Conversations []struct {
			ID         string `json:"id"`
			InviteCode string `json:"invite_code"`
			Name       string `json:"name"`
		} `json:"conversations"`
	}
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}

	if resp.Username != "alice" {
		t.Fatalf("expected alice, got %q", resp.Username)
	}
	if len(resp.Conversations) != 1 {
		t.Fatalf("expected 1 conversation, got %d", len(resp.Conversations))
	}
	if resp.Conversations[0].ID != "conv-1" || resp.Conversations[0].Name != "College Friends" {
		t.Fatalf("unexpected conversations: %+v", resp.Conversations)
	}
}

func TestLogout_InvalidatesSessionCookie(t *testing.T) {
	db, sessions := setupTest(t)

	token, err := sessions.Create("alice")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	req := authenticatedRequest(t, sessions, "alice", "POST", "/api/logout")
	// authenticatedRequest creates a fresh token; overwrite with the known one
	req.Header.Del("Cookie")
	req.AddCookie(&http.Cookie{Name: "waffle_session", Value: token})
	rr := httptest.NewRecorder()

	h := conversations.NewHandler(db, sessions)
	h.CookieConfig = auth.CookieConfig{Secure: true, MaxAge: 3600}
	h.Logout(rr, req)

	if rr.Code != http.StatusNoContent {
		t.Fatalf("expected 204, got %d", rr.Code)
	}

	cookies := rr.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != "waffle_session" {
		t.Fatalf("expected one waffle_session cookie, got %+v", cookies)
	}
	if cookies[0].MaxAge != -1 {
		t.Fatalf("expected expired cookie, got MaxAge %d", cookies[0].MaxAge)
	}

	_, ok := sessions.Get(token)
	if ok {
		t.Fatal("expected session to be invalidated after logout")
	}
}

func TestMembers_RequiresAuthentication(t *testing.T) {
	db, sessions := setupTest(t)

	req, _ := http.NewRequest("GET", "/api/conversations/conv-1/members", nil)
	rr := httptest.NewRecorder()

	h := conversations.NewHandler(db, sessions)
	h.Members(rr, req)

	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rr.Code)
	}
}

func TestMembers_RequiresMembership(t *testing.T) {
	db, sessions := setupTest(t)

	if err := db.CreateConversation("conv-1", "invite-abc", "Test Group"); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if err := db.AddMember("conv-1", "bob"); err != nil {
		t.Fatalf("AddMember bob: %v", err)
	}

	req := authenticatedRequest(t, sessions, "alice", "GET", "/api/conversations/conv-1/members")
	req.SetPathValue("id", "conv-1")
	rr := httptest.NewRecorder()

	h := conversations.NewHandler(db, sessions)
	h.Members(rr, req)

	if rr.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", rr.Code)
	}
}

func TestMembers_ReturnsMembers(t *testing.T) {
	db, sessions := setupTest(t)

	if err := db.CreateConversation("conv-1", "invite-abc", "Test Group"); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if err := db.AddMember("conv-1", "alice"); err != nil {
		t.Fatalf("AddMember alice: %v", err)
	}
	if err := db.AddMember("conv-1", "bob"); err != nil {
		t.Fatalf("AddMember bob: %v", err)
	}

	req := authenticatedRequest(t, sessions, "alice", "GET", "/api/conversations/conv-1/members")
	req.SetPathValue("id", "conv-1")
	rr := httptest.NewRecorder()

	h := conversations.NewHandler(db, sessions)
	h.Members(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rr.Code, rr.Body.String())
	}

	var members []string
	if err := json.NewDecoder(rr.Body).Decode(&members); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(members) != 2 || members[0] != "alice" || members[1] != "bob" {
		t.Fatalf("unexpected members: %v", members)
	}
}

func TestSeen_RequiresAuthentication(t *testing.T) {
	db, sessions := setupTest(t)

	req, _ := http.NewRequest("POST", "/api/conversations/conv-1/seen", nil)
	rr := httptest.NewRecorder()

	h := conversations.NewHandler(db, sessions)
	h.Seen(rr, req)

	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rr.Code)
	}
}

func TestSeen_RequiresMembership(t *testing.T) {
	db, sessions := setupTest(t)

	if err := db.CreateConversation("conv-1", "invite-abc", "Test"); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if err := db.AddMember("conv-1", "bob"); err != nil {
		t.Fatalf("AddMember bob: %v", err)
	}

	req := authenticatedRequest(t, sessions, "alice", "POST", "/api/conversations/conv-1/seen")
	req.SetPathValue("id", "conv-1")
	rr := httptest.NewRecorder()

	h := conversations.NewHandler(db, sessions)
	h.Seen(rr, req)

	if rr.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", rr.Code)
	}
}

func TestSeen_MarksLastSeen(t *testing.T) {
	db, sessions := setupTest(t)

	if err := db.CreateConversation("conv-1", "invite-abc", "Test"); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if err := db.AddMember("conv-1", "alice"); err != nil {
		t.Fatalf("AddMember alice: %v", err)
	}

	times, err := db.GetSeenTimes("alice")
	if err != nil {
		t.Fatalf("GetSeenTimes: %v", err)
	}
	if _, ok := times["conv-1"]; ok {
		t.Fatal("expected alice unseen before mark")
	}

	before := time.Now().Add(-1 * time.Second)
	req := authenticatedRequest(t, sessions, "alice", "POST", "/api/conversations/conv-1/seen")
	req.SetPathValue("id", "conv-1")
	rr := httptest.NewRecorder()

	h := conversations.NewHandler(db, sessions)
	h.Seen(rr, req)

	if rr.Code != http.StatusNoContent {
		t.Fatalf("expected 204, got %d: %s", rr.Code, rr.Body.String())
	}

	times, err = db.GetSeenTimes("alice")
	if err != nil {
		t.Fatalf("GetSeenTimes: %v", err)
	}
	at, seen := times["conv-1"]
	if !seen {
		t.Fatal("expected alice seen=true after mark")
	}
	if at.Before(before) {
		t.Fatalf("expected marked time >= ~now, got %v", at)
	}
}

func TestList_IncludesNewCountAndLastSeen(t *testing.T) {
	db, sessions := setupTest(t)

	if err := db.CreateConversation("conv-1", "invite-abc", "Test"); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if err := db.AddMember("conv-1", "alice"); err != nil {
		t.Fatalf("AddMember alice: %v", err)
	}
	if err := db.AddMember("conv-1", "bob"); err != nil {
		t.Fatalf("AddMember bob: %v", err)
	}

	// Mark alice as having seen conv-1 at a known earlier time.
	seenAt := time.Now().Add(-2 * time.Hour)
	if err := db.MarkConversationSeen("conv-1", "alice", seenAt); err != nil {
		t.Fatalf("MarkConversationSeen: %v", err)
	}

	// A bob video uploaded AFTER alice's last seen -> new for alice.
	if err := db.CreateVideo("vid-1", "conv-1", "bob", "/v.mp4", 0); err != nil {
		t.Fatalf("CreateVideo: %v", err)
	}
	if _, err := db.Exec(`UPDATE videos SET uploaded_at = ? WHERE id = ?`, time.Now().UTC(), "vid-1"); err != nil {
		t.Fatalf("set uploaded_at: %v", err)
	}

	req := authenticatedRequest(t, sessions, "alice", "GET", "/api/conversations")
	rr := httptest.NewRecorder()

	h := conversations.NewHandler(db, sessions)
	h.List(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rr.Code, rr.Body.String())
	}

	var resp []struct {
		ID         string `json:"id"`
		NewCount   int    `json:"new_count"`
		LastSeenAt string `json:"last_seen_at"`
	}
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(resp) != 1 || resp[0].ID != "conv-1" {
		t.Fatalf("unexpected response: %+v", resp)
	}
	if resp[0].NewCount != 1 {
		t.Fatalf("expected new_count=1, got %d", resp[0].NewCount)
	}
	if resp[0].LastSeenAt == "" {
		t.Fatal("expected non-empty last_seen_at")
	}
}

// makeConversationWithOwner creates a conversation with `owner` as the owner
// member and `members` as plain members. Helper for management tests.
func makeConversationWithOwner(t *testing.T, db *storage.DB, convID, code, name, owner string, members ...string) {
	t.Helper()
	if err := db.CreateConversation(convID, code, name); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if err := db.AddMemberWithRole(convID, owner, "owner"); err != nil {
		t.Fatalf("AddMemberWithRole owner: %v", err)
	}
	for _, m := range members {
		if err := db.AddMember(convID, m); err != nil {
			t.Fatalf("AddMember %s: %v", m, err)
	}
	}
}

func TestList_IncludesRoleAndOwner(t *testing.T) {
	db, sessions := setupTest(t)
	makeConversationWithOwner(t, db, "conv-1", "invite-abc", "Test", "alice", "bob")

	req := authenticatedRequest(t, sessions, "bob", "GET", "/api/conversations")
	rr := httptest.NewRecorder()
	h := conversations.NewHandler(db, sessions)
	h.List(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp []struct {
		ID    string `json:"id"`
		Role  string `json:"role"`
		Owner string `json:"owner"`
	}
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(resp) != 1 || resp[0].ID != "conv-1" {
		t.Fatalf("unexpected response: %+v", resp)
	}
	if resp[0].Role != "member" {
		t.Errorf("expected bob role member, got %q", resp[0].Role)
	}
	if resp[0].Owner != "alice" {
		t.Errorf("expected owner alice, got %q", resp[0].Owner)
	}
}

func TestRotateInvite_OwnerGetsNewCodeAndOldInvalid(t *testing.T) {
	db, sessions := setupTest(t)
	makeConversationWithOwner(t, db, "conv-1", "invite-abc", "Test", "alice", "bob")

	req := authenticatedRequest(t, sessions, "alice", "POST", "/api/conversations/conv-1/rotate-invite")
	req.SetPathValue("id", "conv-1")
	rr := httptest.NewRecorder()
	h := conversations.NewHandler(db, sessions)
	h.RotateInvite(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp struct {
		InviteCode string `json:"invite_code"`
	}
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.InviteCode == "" || resp.InviteCode == "invite-abc" {
		t.Fatalf("expected a new non-empty invite code, got %q", resp.InviteCode)
	}
	if old, _ := db.GetConversationByInviteCode("invite-abc"); old != nil {
		t.Fatal("expected old invite code to be invalidated")
	}
	if got, _ := db.GetConversationByInviteCode(resp.InviteCode); got == nil || got.ID != "conv-1" {
		t.Fatalf("expected new code to resolve to conv-1, got %+v", got)
	}
}

func TestRotateInvite_NonOwnerForbidden(t *testing.T) {
	db, sessions := setupTest(t)
	makeConversationWithOwner(t, db, "conv-1", "invite-abc", "Test", "alice", "bob")

	req := authenticatedRequest(t, sessions, "bob", "POST", "/api/conversations/conv-1/rotate-invite")
	req.SetPathValue("id", "conv-1")
	rr := httptest.NewRecorder()
	h := conversations.NewHandler(db, sessions)
	h.RotateInvite(rr, req)

	if rr.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", rr.Code)
	}
	if got, _ := db.GetConversationByInviteCode("invite-abc"); got == nil {
		t.Fatal("expected original invite code unchanged after forbidden rotate")
	}
}

func TestRotateInvite_NonMemberForbidden(t *testing.T) {
	db, sessions := setupTest(t)
	makeConversationWithOwner(t, db, "conv-1", "invite-abc", "Test", "alice")

	req := authenticatedRequest(t, sessions, "eve", "POST", "/api/conversations/conv-1/rotate-invite")
	req.SetPathValue("id", "conv-1")
	rr := httptest.NewRecorder()
	h := conversations.NewHandler(db, sessions)
	h.RotateInvite(rr, req)

	if rr.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", rr.Code)
	}
}

func TestRename_OwnerRenamesGroup(t *testing.T) {
	db, sessions := setupTest(t)
	makeConversationWithOwner(t, db, "conv-1", "invite-abc", "Old", "alice")

	body := bytes.NewBufferString(`{"name":"New Name"}`)
	req := authenticatedRequest(t, sessions, "alice", "POST", "/api/conversations/conv-1/rename")
	req.SetPathValue("id", "conv-1")
	req.Body = io.NopCloser(body)
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	h := conversations.NewHandler(db, sessions)
	h.Rename(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.Name != "New Name" {
		t.Fatalf("expected New Name, got %q", resp.Name)
	}
	conv, _ := db.GetConversationByInviteCode("invite-abc")
	if conv == nil || conv.Name != "New Name" {
		t.Fatalf("expected db renamed, got %+v", conv)
	}
}

func TestRename_EmptyNameRejected(t *testing.T) {
	db, sessions := setupTest(t)
	makeConversationWithOwner(t, db, "conv-1", "invite-abc", "Old", "alice")

	body := bytes.NewBufferString(`{"name":"   "}`)
	req := authenticatedRequest(t, sessions, "alice", "POST", "/api/conversations/conv-1/rename")
	req.SetPathValue("id", "conv-1")
	req.Body = io.NopCloser(body)
	rr := httptest.NewRecorder()
	h := conversations.NewHandler(db, sessions)
	h.Rename(rr, req)

	if rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", rr.Code)
	}
}

func TestRename_NonOwnerForbidden(t *testing.T) {
	db, sessions := setupTest(t)
	makeConversationWithOwner(t, db, "conv-1", "invite-abc", "Old", "alice", "bob")

	body := bytes.NewBufferString(`{"name":"Hacked"}`)
	req := authenticatedRequest(t, sessions, "bob", "POST", "/api/conversations/conv-1/rename")
	req.SetPathValue("id", "conv-1")
	req.Body = io.NopCloser(body)
	rr := httptest.NewRecorder()
	h := conversations.NewHandler(db, sessions)
	h.Rename(rr, req)

	if rr.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", rr.Code)
	}
}

func TestRemoveMember_MemberCanLeave(t *testing.T) {
	db, sessions := setupTest(t)
	makeConversationWithOwner(t, db, "conv-1", "invite-abc", "Test", "alice", "bob")

	req := authenticatedRequest(t, sessions, "bob", "DELETE", "/api/conversations/conv-1/members/bob")
	req.SetPathValue("id", "conv-1")
	req.SetPathValue("username", "bob")
	rr := httptest.NewRecorder()
	h := conversations.NewHandler(db, sessions)
	h.RemoveMember(rr, req)

	if rr.Code != http.StatusNoContent {
		t.Fatalf("expected 204, got %d", rr.Code)
	}
	is, _ := db.IsMember("conv-1", "bob")
	if is {
		t.Fatal("expected bob removed after leave")
	}
}

func TestRemoveMember_OwnerRemovesOther(t *testing.T) {
	db, sessions := setupTest(t)
	makeConversationWithOwner(t, db, "conv-1", "invite-abc", "Test", "alice", "bob")

	req := authenticatedRequest(t, sessions, "alice", "DELETE", "/api/conversations/conv-1/members/bob")
	req.SetPathValue("id", "conv-1")
	req.SetPathValue("username", "bob")
	rr := httptest.NewRecorder()
	h := conversations.NewHandler(db, sessions)
	h.RemoveMember(rr, req)

	if rr.Code != http.StatusNoContent {
		t.Fatalf("expected 204, got %d", rr.Code)
	}
	is, _ := db.IsMember("conv-1", "bob")
	if is {
		t.Fatal("expected bob removed by owner")
	}
}

func TestRemoveMember_NonOwnerCannotRemoveOther(t *testing.T) {
	db, sessions := setupTest(t)
	makeConversationWithOwner(t, db, "conv-1", "invite-abc", "Test", "alice", "bob", "carol")

	req := authenticatedRequest(t, sessions, "bob", "DELETE", "/api/conversations/conv-1/members/carol")
	req.SetPathValue("id", "conv-1")
	req.SetPathValue("username", "carol")
	rr := httptest.NewRecorder()
	h := conversations.NewHandler(db, sessions)
	h.RemoveMember(rr, req)

	if rr.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", rr.Code)
	}
	is, _ := db.IsMember("conv-1", "carol")
	if !is {
		t.Fatal("expected carol still a member after forbidden remove")
	}
}

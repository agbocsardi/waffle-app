package conversations_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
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

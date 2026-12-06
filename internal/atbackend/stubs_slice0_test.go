package atbackend

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"waffle-app/internal/atproto/spaces"
)

func TestSlice0ConfigHandler(t *testing.T) {
	srv := &Server{DevLogin: true, DefaultPDS: "https://pds.example.com"}
	rec := httptest.NewRecorder()
	srv.Config(rec, httptest.NewRequest(http.MethodGet, "/api/config", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var got struct {
		Backend    string `json:"backend"`
		DevLogin   bool   `json:"dev_login"`
		DefaultPDS string `json:"default_pds"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if got.Backend != "atproto" || !got.DevLogin || got.DefaultPDS != "https://pds.example.com" {
		t.Fatalf("config = %+v", got)
	}
}

func TestSlice0StubsReturn501(t *testing.T) {
	srv := &Server{DevLogin: true}
	mux := http.NewServeMux()
	Register(mux, srv)

	cases := []struct{ method, path string }{
		{http.MethodPost, "/api/atproto/login"},
		{http.MethodGet, "/api/me"},
		{http.MethodPost, "/api/logout"},
		{http.MethodPost, "/api/conversations"},
		{http.MethodGet, "/api/conversations"},
		{http.MethodPost, "/api/conversations/join"},
		{http.MethodGet, "/api/conversations/c1/members"},
		{http.MethodPost, "/api/conversations/c1/seen"},
		{http.MethodPost, "/api/conversations/c1/rotate-invite"},
		{http.MethodPost, "/api/conversations/c1/rename"},
		{http.MethodDelete, "/api/conversations/c1/members/bob"},
		{http.MethodPost, "/api/upload"},
		{http.MethodGet, "/api/videos"},
		{http.MethodDelete, "/api/videos/v1"},
		{http.MethodGet, "/api/videos/v1/stream"},
		{http.MethodGet, "/api/videos/v1/poster"},
	}
	for _, tc := range cases {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
		if rec.Code != http.StatusNotImplemented {
			t.Errorf("%s %s = %d, want 501", tc.method, tc.path, rec.Code)
		}
	}
}

func TestSlice0LoginRouteOnlyWhenDevLogin(t *testing.T) {
	mux := http.NewServeMux()
	Register(mux, &Server{})

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/atproto/login", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("login without dev login = %d, want 404", rec.Code)
	}
}

func TestSlice0WriteUpstreamErr(t *testing.T) {
	cases := []struct {
		err  error
		want int
	}{
		{ErrReauthRequired, http.StatusUnauthorized},
		{spaces.ErrForbidden, http.StatusForbidden},
		{spaces.ErrNotFound, http.StatusNotFound},
		{errors.New("boom"), http.StatusBadGateway},
	}
	for _, tc := range cases {
		rec := httptest.NewRecorder()
		writeUpstreamErr(rec, tc.err)
		if rec.Code != tc.want {
			t.Errorf("writeUpstreamErr(%v) = %d, want %d", tc.err, rec.Code, tc.want)
		}
		var body map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Errorf("decode body for %v: %v", tc.err, err)
			continue
		}
		if body["error"] == "" {
			t.Errorf("missing error code for %v", tc.err)
		}
	}
}

func TestSlice0NewTID(t *testing.T) {
	for i := 0; i < 50; i++ {
		tid := newTID()
		if len(tid) != 13 {
			t.Fatalf("TID %q has length %d, want 13", tid, len(tid))
		}
		for _, r := range tid {
			if !containsRune(tidAlphabet, r) {
				t.Fatalf("TID %q has out-of-alphabet rune %q", tid, r)
			}
		}
	}
}

func containsRune(set string, r rune) bool {
	for _, candidate := range set {
		if candidate == r {
			return true
		}
	}
	return false
}

func TestSlice0VideoID(t *testing.T) {
	id := videoID("at://did:plc:a/space/app.waffle.conversation/1", "did:plc:a", "abc")
	if len(id) != 32 {
		t.Fatalf("videoID length = %d, want 32", len(id))
	}
	if id != videoID("at://did:plc:a/space/app.waffle.conversation/1", "did:plc:a", "abc") {
		t.Fatal("videoID is not deterministic")
	}
	if id == videoID("at://did:plc:a/space/app.waffle.conversation/2", "did:plc:a", "abc") {
		t.Fatal("videoID ignores the space")
	}
}

type slice0Accounts struct {
	mu        sync.Mutex
	refreshes []string
	fail      error
	account   spaces.Account
}

func (a *slice0Accounts) Account(ctx context.Context, did string) (spaces.Account, error) {
	if a.fail != nil {
		return spaces.Account{}, a.fail
	}
	return a.account, nil
}

func (a *slice0Accounts) ForceRefresh(ctx context.Context, did, rejectedAccessJWT string) (spaces.Account, error) {
	a.mu.Lock()
	a.refreshes = append(a.refreshes, rejectedAccessJWT)
	a.mu.Unlock()
	return spaces.Account{DID: did, PDS: a.account.PDS, AccessJWT: "fresh"}, nil
}

func TestSlice0WithAccountRefreshesOnce(t *testing.T) {
	accounts := &slice0Accounts{account: spaces.Account{DID: "did:plc:a", PDS: "https://pds.example.com", AccessJWT: "stale"}}
	srv := &Server{Accounts: accounts}

	var tokens []string
	err := srv.withAccount(context.Background(), "did:plc:a", func(acct spaces.Account) error {
		tokens = append(tokens, acct.AccessJWT)
		if acct.AccessJWT == "stale" {
			return spaces.ErrUnauthorized
		}
		return nil
	})
	if err != nil {
		t.Fatalf("withAccount: %v", err)
	}
	if len(tokens) != 2 || tokens[0] != "stale" || tokens[1] != "fresh" {
		t.Fatalf("tokens = %v", tokens)
	}
	if len(accounts.refreshes) != 1 || accounts.refreshes[0] != "stale" {
		t.Fatalf("refreshes = %v", accounts.refreshes)
	}
}

func TestSlice0WithAccountDoesNotRefreshOnOtherErrors(t *testing.T) {
	accounts := &slice0Accounts{account: spaces.Account{DID: "did:plc:a", PDS: "https://pds.example.com", AccessJWT: "stale"}}
	srv := &Server{Accounts: accounts}

	boom := errors.New("boom")
	err := srv.withAccount(context.Background(), "did:plc:a", func(spaces.Account) error { return boom })
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want %v", err, boom)
	}
	if len(accounts.refreshes) != 0 {
		t.Fatalf("refreshes = %v, want none", accounts.refreshes)
	}
}

func TestSlice0LockConversationSerialises(t *testing.T) {
	srv := &Server{}
	unlock := srv.lockConversation("c1")

	var wg sync.WaitGroup
	acquired := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		unlock2 := srv.lockConversation("c1")
		close(acquired)
		unlock2()
	}()

	select {
	case <-acquired:
		t.Fatal("second lock acquired before the first was released")
	default:
	}
	unlock()
	<-acquired
	wg.Wait()

	if len(srv.locks) != 0 {
		t.Fatalf("locks map not cleaned up: %+v", srv.locks)
	}
}

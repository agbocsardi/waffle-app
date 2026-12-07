package atbackend

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"waffle-app/internal/atproto/spaces"
)

// mutatingRoutes are the endpoints a cross-site page must not be able to call
// with the viewer's session cookie attached.
var mutatingRoutes = []struct{ method, path string }{
	{http.MethodPost, "/api/atproto/login"},
	{http.MethodPost, "/api/atproto/oauth/start"},
	{http.MethodPost, "/api/logout"},
	{http.MethodPost, "/api/conversations"},
	{http.MethodPost, "/api/conversations/c1/seen"},
	{http.MethodPost, "/api/conversations/c1/invites"},
	{http.MethodDelete, "/api/conversations/c1/invites/did:plc:bob"},
	{http.MethodPost, "/api/invites/i1/accept"},
	{http.MethodPost, "/api/invites/i1/decline"},
	{http.MethodPost, "/api/conversations/c1/rename"},
	{http.MethodDelete, "/api/conversations/c1/members/did:plc:bob"},
	{http.MethodPost, "/api/upload"},
	{http.MethodDelete, "/api/videos/v1"},
}

func TestMutationsRejectCrossSiteBrowsers(t *testing.T) {
	mux := http.NewServeMux()
	Register(mux, &Server{DevLogin: true, OAuthLogin: true})

	cases := map[string]map[string]string{
		"foreign origin":    {"Origin": "https://evil.example.com"},
		"cross-site fetch":  {"Sec-Fetch-Site": "cross-site"},
		"same-site sibling": {"Sec-Fetch-Site": "same-site"},
		"foreign referer":   {"Referer": "https://evil.example.com/page"},
	}
	for name, headers := range cases {
		for _, route := range mutatingRoutes {
			t.Run(name+" "+route.method+" "+route.path, func(t *testing.T) {
				r := httptest.NewRequest(route.method, route.path, strings.NewReader("{}"))
				for key, value := range headers {
					r.Header.Set(key, value)
				}
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, r)

				if rec.Code != http.StatusForbidden {
					t.Fatalf("status = %d, want 403 (%s)", rec.Code, rec.Body.String())
				}
				var body map[string]string
				if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
					t.Fatalf("decode body: %v", err)
				}
				if body["error"] != "forbidden" {
					t.Fatalf("error = %q, want forbidden", body["error"])
				}
			})
		}
	}
}

func TestMutationsAllowSameOriginBrowsers(t *testing.T) {
	mux := http.NewServeMux()
	Register(mux, &Server{DevLogin: true, OAuthLogin: true})

	cases := map[string]map[string]string{
		"matching origin": {"Origin": "http://example.com"},
		"same-origin fetch": {
			"Sec-Fetch-Site": "same-origin",
		},
		"typed navigation": {"Sec-Fetch-Site": "none"},
		"same-origin referer": {
			"Referer": "http://example.com/app",
		},
		"non-browser client": {},
	}
	for name, headers := range cases {
		for _, route := range mutatingRoutes {
			t.Run(name+" "+route.method+" "+route.path, func(t *testing.T) {
				r := httptest.NewRequest(route.method, route.path, strings.NewReader("{}"))
				for key, value := range headers {
					r.Header.Set(key, value)
				}
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, r)

				if rec.Code == http.StatusForbidden {
					t.Fatalf("same-origin request was rejected: %s", rec.Body.String())
				}
			})
		}
	}
}

func TestConfigHandler(t *testing.T) {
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

func TestLoginRouteOnlyWhenDevLogin(t *testing.T) {
	mux := http.NewServeMux()
	Register(mux, &Server{})

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/atproto/login", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("login without dev login = %d, want 404", rec.Code)
	}
}

func TestWriteUpstreamErr(t *testing.T) {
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

func TestNewTID(t *testing.T) {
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

func TestVideoID(t *testing.T) {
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

type serverTestAccounts struct {
	mu        sync.Mutex
	refreshes []string
	fail      error
	account   spaces.Account
}

func (a *serverTestAccounts) Account(ctx context.Context, did string) (spaces.Account, error) {
	if a.fail != nil {
		return spaces.Account{}, a.fail
	}
	return a.account, nil
}

func (a *serverTestAccounts) ForceRefresh(ctx context.Context, did, rejectedAccessJWT string) (spaces.Account, error) {
	a.mu.Lock()
	a.refreshes = append(a.refreshes, rejectedAccessJWT)
	a.mu.Unlock()
	return spaces.Account{DID: did, PDS: a.account.PDS, AccessJWT: "fresh"}, nil
}

func TestWithAccountRefreshesOnce(t *testing.T) {
	accounts := &serverTestAccounts{account: spaces.Account{DID: "did:plc:a", PDS: "https://pds.example.com", AccessJWT: "stale"}}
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

func TestWithAccountDoesNotRefreshOnOtherErrors(t *testing.T) {
	accounts := &serverTestAccounts{account: spaces.Account{DID: "did:plc:a", PDS: "https://pds.example.com", AccessJWT: "stale"}}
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

func TestLockConversationSerialises(t *testing.T) {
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

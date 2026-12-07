package atbackend

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"waffle-app/internal/atproto/session"
	"waffle-app/internal/atproto/spaces"
	"waffle-app/internal/auth"
	"waffle-app/internal/clientip"
	"waffle-app/internal/config"
	"waffle-app/internal/storage"
	"waffle-app/internal/videos"
)

const (
	authAliceDID    = "did:plc:alice"
	authAliceHandle = "alice.test"
)

var authNow = time.Date(2026, 5, 4, 12, 0, 0, 0, time.UTC)

// authLogin is a PasswordLogin whose outcome the test controls.
type authLogin struct {
	mu         sync.Mutex
	calls      int
	did        string
	handle     string
	err        error
	lastPDS    string
	lastID     string
	lastSecret string
	// onLogin stands in for the account store the real PasswordLogin writes to.
	onLogin func()
}

func (l *authLogin) Login(ctx context.Context, pdsURL, identifier, password string) (string, string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls++
	l.lastPDS, l.lastID, l.lastSecret = pdsURL, identifier, password
	if l.err != nil {
		return "", "", l.err
	}
	if l.onLogin != nil {
		l.onLogin()
	}
	return l.did, l.handle, nil
}

func (l *authLogin) args() (int, string, string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.calls, l.lastPDS, l.lastID
}

// authCreds records DropSession calls for the logout test.
type authCreds struct {
	mu   sync.Mutex
	gets int
	drop []string
}

func (c *authCreds) Get(context.Context, Viewer, string) (spaces.Credential, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gets++
	return spaces.Credential{}, nil
}

func (c *authCreds) DropSession(sessionKey string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.drop = append(c.drop, sessionKey)
}

func (c *authCreds) dropped() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.drop...)
}

type authFixture struct {
	srv    *Server
	db     *storage.DB
	login  *authLogin
	creds  *authCreds
	cookie auth.CookieConfig
}

func newAuthFixture(t *testing.T) *authFixture {
	t.Helper()

	f, err := os.CreateTemp("", "waffle_auth_*.db")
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

	fixture := &authFixture{
		db:     db,
		login:  &authLogin{did: authAliceDID, handle: authAliceHandle},
		creds:  &authCreds{},
		cookie: auth.CookieConfig{Secure: true, MaxAge: 3600},
	}
	// The real password login stores the account before a session can reference
	// it; the fake does just enough to satisfy that foreign key.
	fixture.login.onLogin = func() { fixture.seedAccount(t, authAliceDID, authAliceHandle) }

	fixture.srv = &Server{
		DB:         db,
		Cookie:     fixture.cookie,
		LoginSvc:   fixture.login,
		Creds:      fixture.creds,
		DevLogin:   true,
		DefaultPDS: "https://pds-a.waffle.local.snowglobe.at",
		Now:        func() time.Time { return authNow },
	}
	return fixture
}

// seedAccount stores an account whose sealed tokens are present but unreadable,
// which is all the handlers look at.
func (f *authFixture) seedAccount(t *testing.T, did, handle string) {
	t.Helper()
	if err := f.db.UpsertATPAccount(storage.ATPAccountRow{
		DID:           did,
		Handle:        handle,
		PDSURL:        "https://pds-a.waffle.local.snowglobe.at",
		AccessJWTEnc:  []byte{0x01, 0x02},
		RefreshJWTEnc: []byte{0x03, 0x04},
	}); err != nil {
		t.Fatalf("seed account: %v", err)
	}
}

// seedSession issues a browser session for the account and returns the raw
// cookie token.
func (f *authFixture) seedSession(t *testing.T, did string, expiresAt time.Time) string {
	t.Helper()
	f.seedAccount(t, did, authAliceHandle)
	token := sha256Hex("cookie-token-" + did)
	if err := f.db.CreateATPSession(token, did, expiresAt); err != nil {
		t.Fatalf("create session: %v", err)
	}
	return "cookie-token-" + did
}

func (f *authFixture) seedConversation(t *testing.T, id, did, title, invite string) {
	t.Helper()
	if _, err := f.db.Exec(
		`INSERT INTO atp_conversations (id, space_uri, owner_did, title, invite_code)
		 VALUES (?, ?, ?, ?, ?)`,
		id, "at://"+did+"/space/app.waffle.conversation/"+id, did, title, invite,
	); err != nil {
		t.Fatalf("insert conversation: %v", err)
	}
	if _, err := f.db.Exec(
		`INSERT INTO atp_members (conversation_id, did, handle, role) VALUES (?, ?, ?, ?)`,
		id, did, authAliceHandle, "owner",
	); err != nil {
		t.Fatalf("insert member: %v", err)
	}
}

func (f *authFixture) sessionCount(t *testing.T) int {
	t.Helper()
	var count int
	if err := f.db.QueryRow(`SELECT COUNT(*) FROM atp_sessions`).Scan(&count); err != nil {
		t.Fatalf("count sessions: %v", err)
	}
	return count
}

func sha256Hex(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func authPOST(body string) *http.Request {
	return httptest.NewRequest(http.MethodPost, "/api/atproto/login", strings.NewReader(body))
}

func withCookie(r *http.Request, name, value string) *http.Request {
	r.AddCookie(&http.Cookie{Name: name, Value: value})
	return r
}

func decodeJSON(t *testing.T, rec *httptest.ResponseRecorder, out any) {
	t.Helper()
	if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
}

func TestLoginIssuesAnATProtoSessionCookie(t *testing.T) {
	f := newAuthFixture(t)
	rec := httptest.NewRecorder()
	f.srv.Login(rec, authPOST(`{"pds_url":"https://pds-a.waffle.local.snowglobe.at","identifier":"alice.test","password":"hunter2"}`))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	var body struct {
		DID    string `json:"did"`
		Handle string `json:"handle"`
	}
	decodeJSON(t, rec, &body)
	if body.DID != authAliceDID || body.Handle != authAliceHandle {
		t.Fatalf("body = %+v", body)
	}

	calls, pds, identifier := f.login.args()
	if calls != 1 || pds != "https://pds-a.waffle.local.snowglobe.at" || identifier != "alice.test" {
		t.Fatalf("login service saw %d calls, %q, %q", calls, pds, identifier)
	}

	cookies := rec.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("cookies = %v, want exactly one", cookies)
	}
	cookie := cookies[0]
	if cookie.Name != ATPSessionCookieName {
		t.Fatalf("cookie name = %q", cookie.Name)
	}
	if cookie.Value == "" || cookie.Value == "hunter2" {
		t.Fatalf("cookie value = %q", cookie.Value)
	}
	if !cookie.HttpOnly || cookie.SameSite != http.SameSiteLaxMode || !cookie.Secure || cookie.Path != "/" {
		t.Fatalf("cookie attributes = %+v", cookie)
	}
	if cookie.MaxAge != 3600 {
		t.Fatalf("cookie MaxAge = %d, want 3600", cookie.MaxAge)
	}

	if f.sessionCount(t) != 1 {
		t.Fatalf("atp_sessions rows = %d, want 1", f.sessionCount(t))
	}
	var stored struct {
		hash      string
		did       string
		expiresAt time.Time
	}
	if err := f.db.QueryRow(`SELECT token_hash, did, expires_at FROM atp_sessions`).
		Scan(&stored.hash, &stored.did, &stored.expiresAt); err != nil {
		t.Fatalf("read session: %v", err)
	}
	if stored.did != authAliceDID {
		t.Fatalf("session did = %q", stored.did)
	}
	if stored.hash != sha256Hex(cookie.Value) {
		t.Fatal("session row does not hold the cookie's SHA-256 hash")
	}
	if stored.hash == cookie.Value {
		t.Fatal("the raw cookie token was stored")
	}
	if want := authNow.Add(3600 * time.Second); !stored.expiresAt.Equal(want) {
		t.Fatalf("session expiry = %v, want %v", stored.expiresAt, want)
	}

	// The SQLite backend's session table must stay untouched.
	var sqliteSessions int
	if err := f.db.QueryRow(`SELECT COUNT(*) FROM sessions`).Scan(&sqliteSessions); err != nil {
		t.Fatalf("count sqlite sessions: %v", err)
	}
	if sqliteSessions != 0 {
		t.Fatalf("sqlite sessions = %d, want 0", sqliteSessions)
	}
}

func TestLoginDefaultsToTheConfiguredPDS(t *testing.T) {
	f := newAuthFixture(t)
	rec := httptest.NewRecorder()
	f.srv.Login(rec, authPOST(`{"identifier":"alice.test","password":"hunter2"}`))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	if _, pds, _ := f.login.args(); pds != "https://pds-a.waffle.local.snowglobe.at" {
		t.Fatalf("login service saw PDS %q, want the configured default", pds)
	}
}

func TestLoginUsesDefaultSessionMaxAge(t *testing.T) {
	f := newAuthFixture(t)
	f.srv.Cookie = auth.CookieConfig{Secure: true}

	rec := httptest.NewRecorder()
	f.srv.Login(rec, authPOST(`{"identifier":"alice.test","password":"hunter2"}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}

	cookie := rec.Result().Cookies()[0]
	if cookie.MaxAge != int(defaultSessionMaxAge/time.Second) {
		t.Fatalf("cookie MaxAge = %d, want %d", cookie.MaxAge, int(defaultSessionMaxAge/time.Second))
	}
}

func TestLoginRejectsBadRequests(t *testing.T) {
	cases := map[string]string{
		"not json":       `{`,
		"no identifier":  `{"password":"hunter2"}`,
		"no password":    `{"identifier":"alice.test"}`,
		"empty body":     ``,
		"oversized body": `{"identifier":"` + strings.Repeat("a", 9<<10) + `","password":"x"}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			f := newAuthFixture(t)
			rec := httptest.NewRecorder()
			f.srv.Login(rec, authPOST(body))

			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400 (%s)", rec.Code, rec.Body.String())
			}
			if calls, _, _ := f.login.args(); calls != 0 {
				t.Fatalf("login service was called %d times", calls)
			}
			if len(rec.Result().Cookies()) != 0 {
				t.Fatal("a rejected sign-in still set a cookie")
			}
			if f.sessionCount(t) != 0 {
				t.Fatal("a rejected sign-in still created a session")
			}
		})
	}
}

func TestLoginRateLimit(t *testing.T) {
	f := newAuthFixture(t)
	f.srv.LoginLimiter = videos.NewRateLimiter(1, time.Hour)

	body := `{"identifier":"alice.test","password":"wrong"}`
	rec := httptest.NewRecorder()
	f.srv.Login(rec, authPOST(body))
	first := rec.Code

	rec = httptest.NewRecorder()
	f.srv.Login(rec, authPOST(body))
	if first == http.StatusTooManyRequests {
		t.Fatal("the first attempt was rate limited")
	}
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("second attempt = %d, want 429", rec.Code)
	}
	if calls, _, _ := f.login.args(); calls != 1 {
		t.Fatalf("login service calls = %d, want 1: the limited attempt must not reach the PDS", calls)
	}
}

func TestLoginErrorMapping(t *testing.T) {
	cases := []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{"invalid credentials", session.ErrInvalidCredentials, http.StatusUnauthorized, "invalid_credentials"},
		{"pds not allowed", session.ErrPDSNotAllowed, http.StatusBadRequest, "pds_not_allowed"},
		{"pds mismatch", session.ErrPDSMismatch, http.StatusBadGateway, "pds_mismatch"},
		{"upstream failure", errors.New("dial tcp: timeout"), http.StatusBadGateway, "login_failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newAuthFixture(t)
			f.login.err = tc.err

			rec := httptest.NewRecorder()
			f.srv.Login(rec, authPOST(`{"identifier":"alice.test","password":"hunter2"}`))
			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d (%s)", rec.Code, tc.status, rec.Body.String())
			}
			var body map[string]string
			decodeJSON(t, rec, &body)
			if body["error"] != tc.code {
				t.Fatalf("error = %q, want %q", body["error"], tc.code)
			}
			if strings.Contains(rec.Body.String(), "hunter2") {
				t.Fatal("the response contains the password")
			}
			if f.sessionCount(t) != 0 {
				t.Fatal("a failed sign-in still created a session")
			}
		})
	}
}

func TestLoginWithoutWiring(t *testing.T) {
	f := newAuthFixture(t)
	f.srv.LoginSvc = nil

	rec := httptest.NewRecorder()
	f.srv.Login(rec, authPOST(`{"identifier":"alice.test","password":"hunter2"}`))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
}

func TestMeReportsViewerAndConversations(t *testing.T) {
	f := newAuthFixture(t)
	token := f.seedSession(t, authAliceDID, authNow.Add(time.Hour))
	f.seedConversation(t, "conv-1", authAliceDID, "Family", "happy-blue-waffle")

	rec := httptest.NewRecorder()
	f.srv.Me(rec, withCookie(httptest.NewRequest(http.MethodGet, "/api/me", nil), ATPSessionCookieName, token))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	var body struct {
		DID           string `json:"did"`
		Handle        string `json:"handle"`
		Username      string `json:"username"`
		Conversations []struct {
			ID         string `json:"id"`
			Title      string `json:"title"`
			InviteCode string `json:"invite_code"`
			Role       string `json:"role"`
			OwnerDID   string `json:"owner_did"`
		} `json:"conversations"`
	}
	decodeJSON(t, rec, &body)

	if body.DID != authAliceDID || body.Handle != authAliceHandle || body.Username != authAliceHandle {
		t.Fatalf("viewer = %+v", body)
	}
	if len(body.Conversations) != 1 {
		t.Fatalf("conversations = %+v, want one", body.Conversations)
	}
	conv := body.Conversations[0]
	if conv.ID != "conv-1" || conv.Title != "Family" || conv.InviteCode != "happy-blue-waffle" || conv.Role != "owner" || conv.OwnerDID != authAliceDID {
		t.Fatalf("conversation = %+v", conv)
	}
}

func TestMeReturnsAnEmptyArrayNotNull(t *testing.T) {
	f := newAuthFixture(t)
	token := f.seedSession(t, authAliceDID, authNow.Add(time.Hour))

	rec := httptest.NewRecorder()
	f.srv.Me(rec, withCookie(httptest.NewRequest(http.MethodGet, "/api/me", nil), ATPSessionCookieName, token))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `"conversations":[]`) {
		t.Fatalf("body = %s, want an empty array", rec.Body.String())
	}
}

func TestMeRequiresALiveSession(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, f *authFixture) (token string)
		code  string
	}{
		{
			name: "expired session",
			setup: func(t *testing.T, f *authFixture) string {
				return f.seedSession(t, authAliceDID, authNow.Add(-time.Minute))
			},
			code: "unauthorized",
		},
		{
			name: "unknown token",
			setup: func(t *testing.T, f *authFixture) string {
				f.seedAccount(t, authAliceDID, authAliceHandle)
				return "not-a-session"
			},
			code: "unauthorized",
		},
		{
			name: "cleared tokens",
			setup: func(t *testing.T, f *authFixture) string {
				token := f.seedSession(t, authAliceDID, authNow.Add(time.Hour))
				if err := f.db.ClearATPAccountTokens(authAliceDID); err != nil {
					t.Fatalf("ClearATPAccountTokens: %v", err)
				}
				return token
			},
			code: "reauth_required",
		},
		{
			name: "no cookie",
			setup: func(t *testing.T, f *authFixture) string {
				return ""
			},
			code: "unauthorized",
		},
		{
			name: "blank cookie",
			setup: func(t *testing.T, f *authFixture) string {
				return "   "
			},
			code: "unauthorized",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newAuthFixture(t)
			token := tc.setup(t, f)

			r := httptest.NewRequest(http.MethodGet, "/api/me", nil)
			if token != "" {
				r = withCookie(r, ATPSessionCookieName, token)
			}
			rec := httptest.NewRecorder()
			f.srv.Me(rec, r)

			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401 (%s)", rec.Code, rec.Body.String())
			}
			var body map[string]string
			decodeJSON(t, rec, &body)
			if body["error"] != tc.code {
				t.Fatalf("error = %q, want %q", body["error"], tc.code)
			}
		})
	}
}

func TestMeWithSessionForMissingAccount(t *testing.T) {
	f := newAuthFixture(t)
	token := "orphan-token"
	// Foreign keys would cascade this session away with its account; disable them
	// to reach the handler's defensive "account row is gone" branch.
	if _, err := f.db.Exec(`PRAGMA foreign_keys = OFF`); err != nil {
		t.Fatalf("disable foreign keys: %v", err)
	}
	t.Cleanup(func() {
		if _, err := f.db.Exec(`PRAGMA foreign_keys = ON`); err != nil {
			t.Errorf("re-enable foreign keys: %v", err)
		}
	})
	if err := f.db.CreateATPSession(sha256Hex(token), "did:plc:ghost", authNow.Add(time.Hour)); err != nil {
		t.Fatalf("create session: %v", err)
	}

	rec := httptest.NewRecorder()
	f.srv.Me(rec, withCookie(httptest.NewRequest(http.MethodGet, "/api/me", nil), ATPSessionCookieName, token))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401 (%s)", rec.Code, rec.Body.String())
	}
}

func TestLogoutEndsTheSessionButKeepsAccountTokens(t *testing.T) {
	f := newAuthFixture(t)
	token := f.seedSession(t, authAliceDID, authNow.Add(time.Hour))
	if f.sessionCount(t) != 1 {
		t.Fatalf("sessions = %d, want 1", f.sessionCount(t))
	}

	r := withCookie(httptest.NewRequest(http.MethodPost, "/api/logout", nil), ATPSessionCookieName, token)
	rec := httptest.NewRecorder()
	f.srv.Logout(rec, r)

	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	if f.sessionCount(t) != 0 {
		t.Fatalf("sessions = %d, want 0", f.sessionCount(t))
	}

	// Owner credentials must survive: other members still join through them.
	row, err := f.db.GetATPAccount(authAliceDID)
	if err != nil {
		t.Fatalf("account row was deleted: %v", err)
	}
	if len(row.AccessJWTEnc) == 0 || len(row.RefreshJWTEnc) == 0 {
		t.Fatal("logout cleared the stored account tokens")
	}

	dropped := f.creds.dropped()
	if len(dropped) != 1 || dropped[0] != sha256Hex(token) {
		t.Fatalf("DropSession calls = %v, want the session key", dropped)
	}

	cookies := rec.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != ATPSessionCookieName {
		t.Fatalf("cookies = %v, want the session cookie cleared", cookies)
	}
	if cookies[0].Value != "" || cookies[0].MaxAge != -1 {
		t.Fatalf("clearing cookie = %+v", cookies[0])
	}

	// The cookie no longer authenticates.
	rec = httptest.NewRecorder()
	f.srv.Me(rec, withCookie(httptest.NewRequest(http.MethodGet, "/api/me", nil), ATPSessionCookieName, token))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("me after logout = %d, want 401", rec.Code)
	}
}

func TestLogoutWithoutCookieIsIdempotent(t *testing.T) {
	f := newAuthFixture(t)
	rec := httptest.NewRecorder()
	f.srv.Logout(rec, httptest.NewRequest(http.MethodPost, "/api/logout", nil))

	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	if dropped := f.creds.dropped(); len(dropped) != 0 {
		t.Fatalf("DropSession calls = %v, want none", dropped)
	}
}

func TestATProtoCookieIsIsolatedFromSQLiteSessions(t *testing.T) {
	f := newAuthFixture(t)
	f.seedAccount(t, authAliceDID, authAliceHandle)

	// A SQLite backend session exists, but its cookie is a different cookie name
	// and a different token space.
	if _, err := f.db.Exec(
		`INSERT INTO sessions (token, username, expires_at) VALUES (?, ?, ?)`,
		"sqlite-token", "alice", authNow.Add(time.Hour),
	); err != nil {
		t.Fatalf("insert sqlite session: %v", err)
	}

	rec := httptest.NewRecorder()
	f.srv.Me(rec, withCookie(httptest.NewRequest(http.MethodGet, "/api/me", nil), "waffle_session", "sqlite-token"))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("sqlite cookie authenticated the AT Protocol backend: %d", rec.Code)
	}

	// An AT Protocol cookie whose value happens to match a SQLite token is still
	// looked up in atp_sessions, where it does not exist.
	rec = httptest.NewRecorder()
	f.srv.Me(rec, withCookie(httptest.NewRequest(http.MethodGet, "/api/me", nil), ATPSessionCookieName, "sqlite-token"))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("AT Protocol cookie resolved from the sqlite sessions table: %d", rec.Code)
	}
}

func TestNewAuthWiring(t *testing.T) {
	f := newAuthFixture(t)

	key := make([]byte, session.SealerKeySize)
	resolve := func(context.Context, string) (string, error) {
		return "https://pds-a.waffle.local.snowglobe.at", nil
	}
	cfg := config.Config{SecretKey: key, DefaultPDS: "https://pds-c.waffle.local.snowglobe.at"}

	accounts, login, creds, err := NewAuthWiring(f.db, cfg, &http.Client{}, resolve, nil)
	if err != nil {
		t.Fatalf("NewAuthWiring: %v", err)
	}
	if accounts == nil || login == nil || creds == nil {
		t.Fatalf("wiring = %v, %v, %v", accounts, login, creds)
	}
	if any(accounts) != any(login) {
		t.Fatal("password sign-in and account lookup must share one account store")
	}

	cases := []struct {
		name   string
		db     *storage.DB
		cfg    config.Config
		client *http.Client
		res    func(context.Context, string) (string, error)
	}{
		{name: "no db", cfg: cfg, client: &http.Client{}, res: resolve},
		{name: "no http client", db: f.db, cfg: cfg, res: resolve},
		{name: "no resolver", db: f.db, cfg: cfg, client: &http.Client{}},
		{name: "bad secret key", db: f.db, cfg: config.Config{SecretKey: []byte("short")}, client: &http.Client{}, res: resolve},
		{name: "missing secret key", db: f.db, cfg: config.Config{}, client: &http.Client{}, res: resolve},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, _, err := NewAuthWiring(tc.db, tc.cfg, tc.client, tc.res, nil); err == nil {
				t.Fatal("want error")
			}
		})
	}
}

// TestLoginLimiterTrustedProxy checks that the login limiter buckets by the
// forwarded client address when, and only when, the peer is a trusted proxy.
func TestLoginLimiterTrustedProxy(t *testing.T) {
	login := func(f *authFixture, remoteAddr, xff string) int {
		req := authPOST(`{"identifier":"alice.test","password":"wrong"}`)
		req.RemoteAddr = remoteAddr
		if xff != "" {
			req.Header.Set("X-Forwarded-For", xff)
		}
		rec := httptest.NewRecorder()
		f.srv.Login(rec, req)
		return rec.Code
	}

	t.Run("trusted proxy gets a bucket per forwarded client", func(t *testing.T) {
		f := newAuthFixture(t)
		f.srv.LoginLimiter = videos.NewRateLimiter(1, time.Hour)
		f.srv.TrustedProxies = clientip.New([]netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")})

		if code := login(f, "127.0.0.1:5555", "198.51.100.1"); code == http.StatusTooManyRequests {
			t.Fatal("first client was rate limited")
		}
		if code := login(f, "127.0.0.1:5555", "198.51.100.2"); code == http.StatusTooManyRequests {
			t.Fatal("a different forwarded client shared the first client's bucket")
		}
		if code := login(f, "127.0.0.1:5555", "198.51.100.1"); code != http.StatusTooManyRequests {
			t.Fatalf("third attempt = %d, want 429 for the repeated client", code)
		}
	})

	t.Run("untrusted peer ignores the forwarded header", func(t *testing.T) {
		f := newAuthFixture(t)
		f.srv.LoginLimiter = videos.NewRateLimiter(1, time.Hour)
		f.srv.TrustedProxies = clientip.New([]netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")})

		if code := login(f, "203.0.113.9:5555", "198.51.100.1"); code == http.StatusTooManyRequests {
			t.Fatal("first attempt was rate limited")
		}
		if code := login(f, "203.0.113.9:5555", "198.51.100.2"); code != http.StatusTooManyRequests {
			t.Fatalf("second attempt = %d, want 429: a spoofed header must not create a new bucket", code)
		}
	})
}

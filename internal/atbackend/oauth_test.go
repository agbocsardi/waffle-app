package atbackend

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"waffle-app/internal/atproto/dpop"
	"waffle-app/internal/atproto/oauth"
	"waffle-app/internal/atproto/session"
	"waffle-app/internal/storage"
	"waffle-app/internal/videos"
)

const (
	oauthAliceDID = "did:plc:alice"
	oauthIssuer   = "https://auth.example.com"
	oauthPDS      = "https://pds.example.com"
	oauthPublic   = "https://waffle.example.com"
)

var oauthNow = time.Date(2026, 5, 4, 12, 0, 0, 0, time.UTC)

// fakeOAuthFlow is an OAuthFlow whose results the test controls.
type fakeOAuthFlow struct {
	mu sync.Mutex

	startCalls  int
	startInput  string
	startResult oauth.StartResult
	startErr    error

	exchangeCalls int
	exchangeInput oauth.CallbackInput
	exchangeState oauth.StoredState
	exchangeToken oauth.TokenSet
	exchangeErr   error
}

func (f *fakeOAuthFlow) Start(_ context.Context, input string) (oauth.StartResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.startCalls++
	f.startInput = input
	if f.startErr != nil {
		return oauth.StartResult{}, f.startErr
	}
	return f.startResult, nil
}

func (f *fakeOAuthFlow) Exchange(_ context.Context, cb oauth.CallbackInput, st oauth.StoredState) (oauth.TokenSet, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.exchangeCalls++
	f.exchangeInput, f.exchangeState = cb, st
	if f.exchangeErr != nil {
		return oauth.TokenSet{}, f.exchangeErr
	}
	return f.exchangeToken, nil
}

func (f *fakeOAuthFlow) starts() (int, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.startCalls, f.startInput
}

func (f *fakeOAuthFlow) exchange() (int, oauth.CallbackInput, oauth.StoredState) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.exchangeCalls, f.exchangeInput, f.exchangeState
}

// fakeOAuthStore records stored grants. Like the real store it writes the
// account row, because a browser session references it.
type fakeOAuthStore struct {
	db *storage.DB

	mu      sync.Mutex
	grants  []oauth.TokenSet
	handles []string
	err     error
}

func (s *fakeOAuthStore) StoreOAuthGrant(did, handle string, tokens oauth.TokenSet) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	if tokens.DID != did {
		return fmt.Errorf("grant DID %q stored as %q", tokens.DID, did)
	}
	if err := s.db.UpsertATPAccount(storage.ATPAccountRow{
		DID:           did,
		Handle:        handle,
		PDSURL:        tokens.PDSURL,
		AccessJWTEnc:  []byte{0x01},
		RefreshJWTEnc: []byte{0x02},
		AuthKind:      "oauth",
		OAuthIssuer:   tokens.Issuer,
		DPoPKeyEnc:    []byte{0x03},
	}); err != nil {
		return err
	}
	s.grants = append(s.grants, tokens)
	s.handles = append(s.handles, handle)
	return nil
}

func (s *fakeOAuthStore) stored() ([]oauth.TokenSet, []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]oauth.TokenSet(nil), s.grants...), append([]string(nil), s.handles...)
}

type oauthFixture struct {
	srv   *Server
	db    *storage.DB
	flow  *fakeOAuthFlow
	store *fakeOAuthStore
}

func newOAuthFixture(t *testing.T) *oauthFixture {
	t.Helper()

	f, err := os.CreateTemp("", "waffle_oauth_*.db")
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

	sealer, err := session.NewSealer(bytes.Repeat([]byte{0x2a}, session.SealerKeySize))
	if err != nil {
		t.Fatalf("NewSealer: %v", err)
	}

	fixture := &oauthFixture{
		db:    db,
		flow:  &fakeOAuthFlow{},
		store: &fakeOAuthStore{db: db},
	}
	fixture.srv = &Server{
		DB:         db,
		Cookie:     CookieConfig{Secure: true, MaxAge: 3600},
		OAuth:      fixture.flow,
		OAuthStore: fixture.store,
		Sealer:     sealer,
		OAuthConfig: oauth.ClientConfig{
			PublicURL: oauthPublic,
		},
		OAuthLogin: true,
		Now:        func() time.Time { return oauthNow },
	}
	return fixture
}

// seededState is one pending login written the way OAuthStart writes it.
type seededState struct {
	state    string
	verifier string
	dpopKey  *ecdsa.PrivateKey
}

func (f *oauthFixture) seedState(t *testing.T, state string) seededState {
	t.Helper()
	key, err := dpop.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	verifier := "verifier-" + state
	stateHash := hashSessionToken(state)

	verifierEnc, err := f.srv.Sealer.Seal([]byte(verifier), oauthStateAAD(stateHash, oauthPKCEVerifierColumn))
	if err != nil {
		t.Fatalf("seal verifier: %v", err)
	}
	keyDER, err := dpop.MarshalKey(key)
	if err != nil {
		t.Fatalf("MarshalKey: %v", err)
	}
	keyEnc, err := f.srv.Sealer.Seal(keyDER, oauthStateAAD(stateHash, oauthDPoPKeyColumn))
	if err != nil {
		t.Fatalf("seal dpop key: %v", err)
	}

	if err := f.db.CreateATPOAuthState(storage.ATPOAuthState{
		StateHash:   stateHash,
		ClientID:    oauthPublic + "/oauth/client-metadata.json",
		Issuer:      oauthIssuer,
		ExpectedDID: oauthAliceDID,
		PDSURL:      oauthPDS,
		RedirectURI: oauthPublic + "/oauth/callback",
		DPoPNonce:   "nonce-1",
		VerifierEnc: verifierEnc,
		DPoPKeyEnc:  keyEnc,
		ExpiresAt:   oauthNow.Add(oauthStateTTL),
	}, oauthNow); err != nil {
		t.Fatalf("CreateATPOAuthState: %v", err)
	}
	return seededState{state: state, verifier: verifier, dpopKey: key}
}

func (f *oauthFixture) callbackRequest(query url.Values, host string) *http.Request {
	target := "/oauth/callback"
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	r := httptest.NewRequest(http.MethodGet, target, nil)
	if host != "" {
		r.Host = host
	}
	// Every callback a browser makes carries the binding cookie OAuthStart set.
	if state := query.Get("state"); state != "" {
		r.AddCookie(&http.Cookie{Name: oauthTxCookieName, Value: hashSessionToken(state)})
	}
	return r
}

func (f *oauthFixture) callback(t *testing.T, query url.Values) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	f.srv.OAuthCallback(rec, f.callbackRequest(query, ""))
	return rec
}

func (f *oauthFixture) sessionCount(t *testing.T) int {
	t.Helper()
	var count int
	if err := f.db.QueryRow(`SELECT COUNT(*) FROM atp_sessions`).Scan(&count); err != nil {
		t.Fatalf("count sessions: %v", err)
	}
	return count
}

func (f *oauthFixture) pendingStates(t *testing.T) int {
	t.Helper()
	var count int
	if err := f.db.QueryRow(`SELECT COUNT(*) FROM atp_oauth_states`).Scan(&count); err != nil {
		t.Fatalf("count pending states: %v", err)
	}
	return count
}

// oauthTxCookie returns the login binding cookie a response sets.
func oauthTxCookie(t *testing.T, rec *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, cookie := range rec.Result().Cookies() {
		if cookie.Name == oauthTxCookieName {
			return cookie
		}
	}
	t.Fatalf("no %s cookie in the response", oauthTxCookieName)
	return nil
}

func oauthPOST(body string) *http.Request {
	return httptest.NewRequest(http.MethodPost, "/api/atproto/oauth/start", strings.NewReader(body))
}

func TestOAuthClientMetadata(t *testing.T) {
	f := newOAuthFixture(t)
	mux := http.NewServeMux()
	Register(mux, f.srv)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/oauth/client-metadata.json", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("content type = %q", ct)
	}

	var doc struct {
		ClientID              string   `json:"client_id"`
		RedirectURIs          []string `json:"redirect_uris"`
		DPoPBoundAccessTokens bool     `json:"dpop_bound_access_tokens"`
	}
	decodeJSON(t, rec, &doc)
	if doc.ClientID != oauthPublic+"/oauth/client-metadata.json" {
		t.Fatalf("client_id = %q", doc.ClientID)
	}
	if len(doc.RedirectURIs) != 1 || doc.RedirectURIs[0] != oauthPublic+"/oauth/callback" {
		t.Fatalf("redirect_uris = %v", doc.RedirectURIs)
	}
	if !doc.DPoPBoundAccessTokens {
		t.Fatal("metadata does not advertise DPoP-bound tokens")
	}

	// A loopback client publishes no metadata document.
	loopback := newOAuthFixture(t)
	loopback.srv.OAuthConfig = oauth.ClientConfig{LoopbackAddr: "127.0.0.1:8080"}
	rec = httptest.NewRecorder()
	loopback.srv.OAuthClientMetadata(rec, httptest.NewRequest(http.MethodGet, "/oauth/client-metadata.json", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("loopback metadata status = %d, want 404", rec.Code)
	}

	// Without OAuth the routes do not exist at all.
	mux = http.NewServeMux()
	Register(mux, &Server{})
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/oauth/client-metadata.json", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("metadata without oauth login = %d, want 404", rec.Code)
	}
	for _, target := range []string{"/api/atproto/oauth/start", "/oauth/callback"} {
		rec = httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, target, nil))
		if rec.Code != http.StatusNotFound && rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s without oauth login = %d, want 404", target, rec.Code)
		}
	}
}

func TestOAuthStartStoresSealedStateAndReturnsAuthorizeURL(t *testing.T) {
	f := newOAuthFixture(t)
	key, err := dpop.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	f.flow.startResult = oauth.StartResult{
		AuthorizeURL: oauthIssuer + "/authorize?request_uri=urn%3Aietf%3Aparams%3Aoauth%3Arequest_uri%3Aabc",
		State:        "state-1",
		PKCEVerifier: "pkce-verifier-1",
		ClientID:     oauthPublic + "/oauth/client-metadata.json",
		Issuer:       oauthIssuer,
		ExpectedDID:  oauthAliceDID,
		PDSURL:       oauthPDS,
		RedirectURI:  oauthPublic + "/oauth/callback",
		DPoPNonce:    "nonce-1",
		DPoPKey:      key,
	}

	rec := httptest.NewRecorder()
	f.srv.OAuthStart(rec, oauthPOST(`{"input":"alice.test"}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	var body struct {
		RedirectURL string `json:"redirect_url"`
	}
	decodeJSON(t, rec, &body)
	if body.RedirectURL != f.flow.startResult.AuthorizeURL {
		t.Fatalf("redirect_url = %q", body.RedirectURL)
	}
	if calls, input := f.flow.starts(); calls != 1 || input != "alice.test" {
		t.Fatalf("start saw %d calls for %q", calls, input)
	}

	st, err := f.db.ConsumeATPOAuthState(hashSessionToken("state-1"), oauthNow)
	if err != nil {
		t.Fatalf("ConsumeATPOAuthState: %v", err)
	}
	if st.Issuer != oauthIssuer || st.ExpectedDID != oauthAliceDID || st.PDSURL != oauthPDS {
		t.Fatalf("state = %+v", st)
	}
	if !st.ExpiresAt.Equal(oauthNow.Add(oauthStateTTL)) {
		t.Fatalf("state expires at %v, want %v", st.ExpiresAt, oauthNow.Add(oauthStateTTL))
	}

	tx := oauthTxCookie(t, rec)
	if tx.Value != hashSessionToken("state-1") {
		t.Fatalf("binding cookie = %q, want the state hash", tx.Value)
	}
	if !tx.HttpOnly || !tx.Secure || tx.SameSite != http.SameSiteLaxMode || tx.Path != oauthTxCookiePath {
		t.Fatalf("binding cookie is not protected: %+v", tx)
	}
	if tx.MaxAge != int(oauthStateTTL/time.Second) {
		t.Fatalf("binding cookie max age = %d", tx.MaxAge)
	}

	verifier, err := f.srv.Sealer.Open(st.VerifierEnc, oauthStateAAD(st.StateHash, oauthPKCEVerifierColumn))
	if err != nil {
		t.Fatalf("open verifier: %v", err)
	}
	if string(verifier) != "pkce-verifier-1" {
		t.Fatalf("verifier = %q", verifier)
	}
	keyDER, err := f.srv.Sealer.Open(st.DPoPKeyEnc, oauthStateAAD(st.StateHash, oauthDPoPKeyColumn))
	if err != nil {
		t.Fatalf("open dpop key: %v", err)
	}
	stored, err := dpop.ParseKey(keyDER)
	if err != nil {
		t.Fatalf("ParseKey: %v", err)
	}
	if !stored.Equal(key) {
		t.Fatal("stored DPoP key is not the one the flow generated")
	}
}

func TestOAuthStartRejectsForeignHost(t *testing.T) {
	f := newOAuthFixture(t)
	f.srv.AllowedHost = "waffle.example.com"
	f.srv.OAuthConfig = oauth.ClientConfig{PublicURL: oauthPublic}

	cases := map[string]struct {
		host   string
		origin string
	}{
		"wrong host":       {host: "evil.example.com"},
		"wrong origin":     {host: "waffle.example.com", origin: "https://evil.example.com"},
		"origin with port": {host: "waffle.example.com", origin: "https://waffle.example.com:8443"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			r := oauthPOST(`{"input":"alice.test"}`)
			r.Host = tc.host
			if tc.origin != "" {
				r.Header.Set("Origin", tc.origin)
			}
			rec := httptest.NewRecorder()
			f.srv.OAuthStart(rec, r)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("status = %d, want 403", rec.Code)
			}
			if calls, _ := f.flow.starts(); calls != 0 {
				t.Fatalf("oauth start ran for a foreign request (%d calls)", calls)
			}
		})
	}

	// The configured host with a matching origin is accepted.
	f.flow.startResult = oauth.StartResult{State: "s", PKCEVerifier: "v", AuthorizeURL: "/authorize", DPoPKey: mustKey(t)}
	r := oauthPOST(`{"input":"alice.test"}`)
	r.Host = "waffle.example.com"
	r.Header.Set("Origin", "https://waffle.example.com")
	rec := httptest.NewRecorder()
	f.srv.OAuthStart(rec, r)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
}

func TestOAuthCallbackRejectsMissingOrMismatchedTxCookie(t *testing.T) {
	success := url.Values{"code": {"abc"}, "state": {"state-1"}, "iss": {oauthIssuer}}
	denied := url.Values{"error": {"access_denied"}, "state": {"state-1"}}

	cases := map[string]struct {
		query  url.Values
		cookie string
	}{
		"missing cookie":      {query: success},
		"mismatched hash":     {query: success, cookie: hashSessionToken("state-2")},
		"denied without bind": {query: denied},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := newOAuthFixture(t)
			f.seedState(t, "state-1")

			r := f.callbackRequest(tc.query, "")
			r.Header.Del("Cookie")
			if tc.cookie != "" {
				r.AddCookie(&http.Cookie{Name: oauthTxCookieName, Value: tc.cookie})
			}
			rec := httptest.NewRecorder()
			f.srv.OAuthCallback(rec, r)

			if rec.Code != http.StatusSeeOther {
				t.Fatalf("status = %d, want 303", rec.Code)
			}
			if loc := rec.Header().Get("Location"); loc != "/?login_error=oauth_invalid" {
				t.Fatalf("location = %q", loc)
			}
			if calls, _, _ := f.flow.exchange(); calls != 0 {
				t.Fatal("an unbound callback reached the token exchange")
			}
			if f.sessionCount(t) != 0 {
				t.Fatal("an unbound callback issued a session")
			}
			if f.pendingStates(t) != 1 {
				t.Fatal("an unbound callback burnt the pending state")
			}
			if cleared := oauthTxCookie(t, rec); cleared.MaxAge >= 0 || cleared.Value != "" {
				t.Fatalf("binding cookie was not cleared: %+v", cleared)
			}
		})
	}
}

func mustKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	key, err := dpop.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	return key
}

func TestOAuthStartRejectsBadRequests(t *testing.T) {
	cases := map[string]struct {
		body   string
		status int
	}{
		"empty input":   {body: `{"input":""}`, status: http.StatusBadRequest},
		"not json":      {body: `{`, status: http.StatusBadRequest},
		"oversized":     {body: `{"input":"` + strings.Repeat("a", 9<<10) + `"}`, status: http.StatusBadRequest},
		"invalid input": {body: `{"input":"alice.test"}`, status: http.StatusBadRequest},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := newOAuthFixture(t)
			if name == "invalid input" {
				f.flow.startErr = fmt.Errorf("oauth: unparsable handle: %w", oauth.ErrInvalidInput)
			}
			rec := httptest.NewRecorder()
			f.srv.OAuthStart(rec, oauthPOST(tc.body))
			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d (%s)", rec.Code, tc.status, rec.Body.String())
			}
		})
	}

	// A flow failure that is not the caller's fault is reported as upstream.
	f := newOAuthFixture(t)
	f.flow.startErr = errors.New("oauth: pushed authorization request failed with status 500")
	rec := httptest.NewRecorder()
	f.srv.OAuthStart(rec, oauthPOST(`{"input":"alice.test"}`))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", rec.Code)
	}

	// OAuthStart needs the flow and sealer only; the store is the callback's.
	unwired := newOAuthFixture(t)
	unwired.srv.OAuthStore = nil
	unwired.flow.startResult = oauth.StartResult{State: "s", PKCEVerifier: "v", AuthorizeURL: "/authorize", DPoPKey: mustKey(t)}
	rec = httptest.NewRecorder()
	unwired.srv.OAuthStart(rec, oauthPOST(`{"input":"alice.test"}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}

	// Without a sealer the route reports itself unavailable.
	noSealer := newOAuthFixture(t)
	noSealer.srv.Sealer = nil
	rec = httptest.NewRecorder()
	noSealer.srv.OAuthStart(rec, oauthPOST(`{"input":"alice.test"}`))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
}

func TestOAuthStartRateLimited(t *testing.T) {
	f := newOAuthFixture(t)
	f.srv.LoginLimiter = videos.NewRateLimiter(1, time.Minute)
	f.flow.startErr = fmt.Errorf("oauth: invalid: %w", oauth.ErrInvalidInput)

	rec := httptest.NewRecorder()
	f.srv.OAuthStart(rec, oauthPOST(`{"input":"alice.test"}`))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("first status = %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	f.srv.OAuthStart(rec, oauthPOST(`{"input":"alice.test"}`))
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("second status = %d, want 429", rec.Code)
	}
}

func TestOAuthStartReportsCapacity(t *testing.T) {
	f := newOAuthFixture(t)
	f.flow.startResult = oauth.StartResult{State: "s", PKCEVerifier: "v", AuthorizeURL: "/authorize", DPoPKey: mustKey(t)}

	// Fill the pending-login table to its bound.
	tx, err := f.db.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	for i := 0; i < storage.MaxPendingOAuthStates; i++ {
		if _, err := tx.Exec(`
			INSERT INTO atp_oauth_states (
				state_hash, client_id, issuer, expected_did, pds_url, redirect_uri,
				dpop_nonce, pkce_verifier_enc, dpop_key_enc, expires_at
			) VALUES (?, '', '', '', '', '', '', X'00', X'00', ?)`,
			fmt.Sprintf("filler-%d", i), oauthNow.Add(time.Hour).Unix(),
		); err != nil {
			tx.Rollback()
			t.Fatalf("insert filler %d: %v", i, err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit fillers: %v", err)
	}

	rec := httptest.NewRecorder()
	f.srv.OAuthStart(rec, oauthPOST(`{"input":"alice.test"}`))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503 (%s)", rec.Code, rec.Body.String())
	}
	var body map[string]string
	decodeJSON(t, rec, &body)
	if body["error"] != "oauth_capacity" {
		t.Fatalf("error = %q", body["error"])
	}
}

func TestOAuthCallbackSetsNoStoreHeaders(t *testing.T) {
	f := newOAuthFixture(t)
	rec := f.callback(t, url.Values{"error": {"access_denied"}})
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
	if got := rec.Header().Get("Referrer-Policy"); got != "no-referrer" {
		t.Fatalf("Referrer-Policy = %q, want no-referrer", got)
	}
}

func TestOAuthCallbackDeniedLoginBurnsState(t *testing.T) {
	f := newOAuthFixture(t)
	f.seedState(t, "state-1")

	rec := f.callback(t, url.Values{"error": {"access_denied"}, "state": {"state-1"}})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", rec.Code)
	}
	if loc := rec.Header().Get("Location"); loc != "/?login_error=oauth_denied" {
		t.Fatalf("location = %q", loc)
	}
	if calls, _, _ := f.flow.exchange(); calls != 0 {
		t.Fatal("denied login reached the token exchange")
	}
	// The state is gone, so it cannot be replayed as a successful callback.
	rec = f.callback(t, url.Values{"code": {"abc"}, "state": {"state-1"}, "iss": {oauthIssuer}})
	if loc := rec.Header().Get("Location"); loc != "/?login_error=oauth_expired" {
		t.Fatalf("replayed state location = %q", loc)
	}
}

func TestOAuthCallbackRejectsMalformedCallbacks(t *testing.T) {
	cases := map[string]url.Values{
		"missing code":  {"state": {"state-1"}, "iss": {oauthIssuer}},
		"missing state": {"code": {"abc"}, "iss": {oauthIssuer}},
		"missing iss":   {"code": {"abc"}, "state": {"state-1"}},
		"unknown state": {"code": {"abc"}, "state": {"state-unknown"}, "iss": {oauthIssuer}},
	}
	want := map[string]string{
		"missing code":  "/?login_error=oauth_invalid",
		"missing state": "/?login_error=oauth_invalid",
		"missing iss":   "/?login_error=oauth_invalid",
		"unknown state": "/?login_error=oauth_expired",
	}
	for name, query := range cases {
		t.Run(name, func(t *testing.T) {
			f := newOAuthFixture(t)
			f.seedState(t, "state-1")
			rec := f.callback(t, query)
			if rec.Code != http.StatusSeeOther {
				t.Fatalf("status = %d, want 303", rec.Code)
			}
			if loc := rec.Header().Get("Location"); loc != want[name] {
				t.Fatalf("location = %q, want %q", loc, want[name])
			}
		})
	}
}

func TestOAuthCallbackRejectsForeignHost(t *testing.T) {
	f := newOAuthFixture(t)
	f.srv.AllowedHost = "waffle.example.com"
	f.seedState(t, "state-1")

	rec := httptest.NewRecorder()
	f.srv.OAuthCallback(rec, f.callbackRequest(url.Values{"code": {"abc"}, "state": {"state-1"}, "iss": {oauthIssuer}}, "evil.example.com"))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", rec.Code)
	}
	if loc := rec.Header().Get("Location"); loc != "/?login_error=oauth_invalid" {
		t.Fatalf("location = %q", loc)
	}
	// The state was not consumed by the foreign request.
	if _, err := f.db.ConsumeATPOAuthState(hashSessionToken("state-1"), oauthNow); err != nil {
		t.Fatalf("state was consumed by a foreign host: %v", err)
	}
}

func TestOAuthCallbackSignsTheBrowserIn(t *testing.T) {
	f := newOAuthFixture(t)
	seeded := f.seedState(t, "state-1")
	f.flow.exchangeToken = oauth.TokenSet{
		DID:          oauthAliceDID,
		PDSURL:       oauthPDS,
		Issuer:       oauthIssuer,
		Scope:        oauth.ScopeDefault,
		AccessToken:  "oauth-access",
		RefreshToken: "oauth-refresh",
		ExpiresAt:    oauthNow.Add(time.Hour),
		DPoPKey:      seeded.dpopKey,
		DPoPNonce:    "nonce-2",
	}

	rec := f.callback(t, url.Values{"code": {"abc"}, "state": {"state-1"}, "iss": {oauthIssuer}})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303 (%s)", rec.Code, rec.Body.String())
	}
	if loc := rec.Header().Get("Location"); loc != "/" {
		t.Fatalf("location = %q, want the home screen", loc)
	}

	calls, input, state := f.flow.exchange()
	if calls != 1 {
		t.Fatalf("exchange calls = %d, want 1", calls)
	}
	if input.Code != "abc" || input.State != "state-1" || input.Iss != oauthIssuer {
		t.Fatalf("callback input = %+v", input)
	}
	if state.PKCEVerifier != seeded.verifier {
		t.Fatalf("verifier = %q, want %q", state.PKCEVerifier, seeded.verifier)
	}
	if !state.DPoPKey.Equal(seeded.dpopKey) {
		t.Fatal("exchange did not receive the state's DPoP key")
	}
	if state.ClientID != oauthPublic+"/oauth/client-metadata.json" || state.RedirectURI != oauthPublic+"/oauth/callback" {
		t.Fatalf("stored state = %+v", state)
	}
	if state.DPoPNonce != "nonce-1" {
		t.Fatalf("dpop nonce = %q", state.DPoPNonce)
	}

	grants, handles := f.store.stored()
	if len(grants) != 1 || grants[0].DID != oauthAliceDID {
		t.Fatalf("stored grants = %+v", grants)
	}
	if handles[0] != oauthAliceDID {
		t.Fatalf("handle = %q, want the expected DID fallback", handles[0])
	}
	if f.sessionCount(t) != 1 {
		t.Fatalf("session rows = %d, want 1", f.sessionCount(t))
	}

	var session *http.Cookie
	for _, cookie := range rec.Result().Cookies() {
		if cookie.Name == ATPSessionCookieName {
			session = cookie
		}
	}
	if session == nil {
		t.Fatalf("no session cookie in %v", rec.Result().Cookies())
	}
	if !session.HttpOnly || !session.Secure {
		t.Fatalf("session cookie is not protected: %+v", session)
	}
	if session.Value == "" {
		t.Fatal("session cookie is empty")
	}
	if _, ok, err := f.db.GetATPSession(hashSessionToken(session.Value), oauthNow); err != nil || !ok {
		t.Fatalf("session cookie does not resolve (ok=%v, err=%v)", ok, err)
	}

	// A replayed callback cannot reuse the state.
	rec = f.callback(t, url.Values{"code": {"abc"}, "state": {"state-1"}, "iss": {oauthIssuer}})
	if loc := rec.Header().Get("Location"); loc != "/?login_error=oauth_expired" {
		t.Fatalf("replay location = %q", loc)
	}
	if calls, _, _ := f.flow.exchange(); calls != 1 {
		t.Fatalf("replayed callback reached the exchange (%d calls)", calls)
	}
}

func TestOAuthCallbackKeepsExistingHandle(t *testing.T) {
	f := newOAuthFixture(t)
	f.seedState(t, "state-1")
	f.flow.exchangeToken = oauth.TokenSet{DID: oauthAliceDID, PDSURL: oauthPDS, Issuer: oauthIssuer}
	if err := f.db.UpsertATPAccount(storage.ATPAccountRow{
		DID: oauthAliceDID, Handle: "alice.test", PDSURL: oauthPDS,
		AccessJWTEnc: []byte{0x01}, RefreshJWTEnc: []byte{0x02},
	}); err != nil {
		t.Fatalf("seed account: %v", err)
	}

	rec := f.callback(t, url.Values{"code": {"abc"}, "state": {"state-1"}, "iss": {oauthIssuer}})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d", rec.Code)
	}
	if _, handles := f.store.stored(); len(handles) != 1 || handles[0] != "alice.test" {
		t.Fatalf("handles = %v, want the stored handle", handles)
	}
}

func TestOAuthCallbackMapsExchangeFailures(t *testing.T) {
	cases := map[string]error{
		"issuer mix-up": fmt.Errorf("oauth: callback issuer %q does not match the stored issuer: %w", "https://evil.example.com", oauth.ErrMixUp),
		"server error":  errors.New("oauth: token exchange failed with status 500"),
	}
	for name, exchangeErr := range cases {
		t.Run(name, func(t *testing.T) {
			f := newOAuthFixture(t)
			f.seedState(t, "state-1")
			f.flow.exchangeErr = exchangeErr

			rec := f.callback(t, url.Values{"code": {"abc"}, "state": {"state-1"}, "iss": {"https://evil.example.com"}})
			if rec.Code != http.StatusSeeOther {
				t.Fatalf("status = %d, want 303", rec.Code)
			}
			if loc := rec.Header().Get("Location"); loc != "/?login_error=oauth_failed" {
				t.Fatalf("location = %q", loc)
			}
			if _, handles := f.store.stored(); len(handles) != 0 {
				t.Fatal("a failed exchange stored a grant")
			}
			if f.sessionCount(t) != 0 {
				t.Fatal("a failed exchange issued a browser session")
			}
			body := rec.Body.String()
			for _, secret := range []string{"abc", "oauth-access", "oauth-refresh"} {
				if strings.Contains(body, secret) {
					t.Fatalf("response body leaks %q: %s", secret, body)
				}
			}
		})
	}
}

func TestOAuthCallbackUnsealsWithMatchingState(t *testing.T) {
	f := newOAuthFixture(t)
	f.seedState(t, "state-1")
	f.seedState(t, "state-2")
	f.flow.exchangeToken = oauth.TokenSet{DID: oauthAliceDID, PDSURL: oauthPDS, Issuer: oauthIssuer}

	// The verifier sealed for state-1 must not open for state-2, so no state can
	// borrow another login's PKCE verifier.
	st2, err := f.db.ConsumeATPOAuthState(hashSessionToken("state-2"), oauthNow)
	if err != nil {
		t.Fatalf("consume state-2: %v", err)
	}
	if _, err := f.srv.Sealer.Open(st2.VerifierEnc, oauthStateAAD(hashSessionToken("state-1"), oauthPKCEVerifierColumn)); err == nil {
		t.Fatal("a verifier opened under another state hash")
	}

	rec := f.callback(t, url.Values{"code": {"abc"}, "state": {"state-1"}, "iss": {oauthIssuer}})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d", rec.Code)
	}
	if loc := rec.Header().Get("Location"); loc != "/" {
		t.Fatalf("location = %q", loc)
	}
}

func TestOAuthCallbackWithoutWiring(t *testing.T) {
	f := newOAuthFixture(t)
	f.seedState(t, "state-1")
	f.srv.OAuthStore = nil

	rec := f.callback(t, url.Values{"code": {"abc"}, "state": {"state-1"}, "iss": {oauthIssuer}})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", rec.Code)
	}
	if loc := rec.Header().Get("Location"); loc != "/?login_error=oauth_failed" {
		t.Fatalf("location = %q", loc)
	}
}

// TestOAuthClientMetadataRoutesAlwaysMounted keeps the callback reachable even
// when the client metadata document cannot be rendered.
func TestOAuthClientMetadataRoutesAlwaysMounted(t *testing.T) {
	mux := http.NewServeMux()
	Register(mux, &Server{OAuthLogin: true})

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/oauth/callback", nil))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("callback status = %d, want a redirect", rec.Code)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q", got)
	}
}

// TestOAuthConfigHandlerAdvertisesOAuth checks the config payload the app reads
// on boot.
func TestOAuthConfigHandlerAdvertisesOAuth(t *testing.T) {
	f := newOAuthFixture(t)
	rec := httptest.NewRecorder()
	f.srv.Config(rec, httptest.NewRequest(http.MethodGet, "/api/config", nil))

	var body struct {
		Backend    string `json:"backend"`
		DevLogin   bool   `json:"dev_login"`
		OAuthLogin bool   `json:"oauth_login"`
		DefaultPDS string `json:"default_pds"`
	}
	decodeJSON(t, rec, &body)
	if !body.OAuthLogin || body.DevLogin || body.Backend != "atproto" {
		t.Fatalf("config = %+v", body)
	}
}

func TestOAuthClientID(t *testing.T) {
	public, err := OAuthClientID(oauth.ClientConfig{PublicURL: oauthPublic})
	if err != nil {
		t.Fatalf("OAuthClientID: %v", err)
	}
	if public != oauthPublic+"/oauth/client-metadata.json" {
		t.Fatalf("public client id = %q", public)
	}

	loopback, err := OAuthClientID(oauth.ClientConfig{LoopbackAddr: "127.0.0.1:8080"})
	if err != nil {
		t.Fatalf("OAuthClientID: %v", err)
	}
	if !strings.HasPrefix(loopback, "http://localhost?") || !strings.Contains(loopback, "127.0.0.1%3A8080%2Foauth%2Fcallback") {
		t.Fatalf("loopback client id = %q", loopback)
	}

	if _, err := OAuthClientID(oauth.ClientConfig{}); err == nil {
		t.Fatal("OAuthClientID without a public or loopback origin: want error")
	}
}

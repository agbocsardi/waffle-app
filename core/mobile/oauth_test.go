package mobile

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/asn1"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"tangled.org/agbocsardi.com/sippy/core/mobile/internal/netcfg"
	"testing"
	"time"

	"tangled.org/agbocsardi.com/sippy/core/atproto/dpop"
	"tangled.org/agbocsardi.com/sippy/core/atproto/oauth"
)

// mobileTestNow is the fixed clock all mobile tests run on; production
// coordinators default to time.Now and tests override them with this seam.
var mobileTestNow = time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

func mobileTestClock() time.Time { return mobileTestNow }

const (
	testDID           = "did:plc:alice123"
	testNativeClient  = "https://ios.waffle.app/oauth/client-metadata.json"
	testRedirectURI   = "app.waffle.ios:/oauth/callback"
	testScope         = "atproto transition:generic"
	testAccessToken   = "access-1"
	testRefreshToken  = "refresh-1"
	testRotatedToken  = "refresh-2"
	testRotatedAccess = "access-2"
)

// platformSigner stands in for the key the apps hold in the Secure Enclave or
// Android Keystore: this package sees only its public coordinates and DER
// signatures over SHA-256 digests. It is deliberately not a
// dpop.PrivateKeySigner, so the adapter cannot lean on a software key.
type platformSigner struct {
	key *ecdsa.PrivateKey
	// signErr makes the signer fail, standing in for a locked or revoked key.
	signErr error

	mu    sync.Mutex
	calls int
}

func newPlatformSigner(t *testing.T) *platformSigner {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	return &platformSigner{key: key}
}

func (s *platformSigner) PublicKeyX() []byte {
	return padded(s.key.PublicKey.X, s.coordinateBytes())
}

func (s *platformSigner) PublicKeyY() []byte {
	return padded(s.key.PublicKey.Y, s.coordinateBytes())
}

// coordinateBytes is the curve's coordinate width, so the P-384 case can show
// that a non-P-256 signer is rejected.
func (s *platformSigner) coordinateBytes() int {
	return (s.key.Curve.Params().BitSize + 7) / 8
}

// Sign returns DER, as SecKeyCreateSignature and Android's SHA256withECDSA do.
func (s *platformSigner) Sign(digest []byte) ([]byte, error) {
	s.mu.Lock()
	s.calls++
	err := s.signErr
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return ecdsa.SignASN1(rand.Reader, s.key, digest)
}

func (s *platformSigner) callCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

// padded renders a coordinate as size big-endian bytes.
func padded(value *big.Int, size int) []byte {
	out := make([]byte, size)
	value.FillBytes(out)
	return out
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		panic(err)
	}
}

func testHTTPClient() *http.Client {
	return &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
}

// fixture is a PDS and an authorization server that trust each other, plus the
// OAuth client the tests start logins with.
type fixture struct {
	pds *httptest.Server
	as  *httptest.Server

	mu           sync.Mutex
	parForms     []url.Values
	parProofs    []string
	tokForms     []url.Values
	tokProofs    []string
	revokeForms  []url.Values
	revokeProofs []string
	// token handles requests to the token endpoint; nil means the default
	// authorization-code or refresh response.
	token http.HandlerFunc
	// nonce is sent as DPoP-Nonce on token responses.
	nonce string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{}

	f.pds = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/.well-known/oauth-protected-resource" {
			http.NotFound(w, r)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"resource":              f.pds.URL,
			"authorization_servers": []string{f.as.URL},
		})
	}))
	t.Cleanup(f.pds.Close)

	f.as = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/oauth-authorization-server":
			writeJSON(w, http.StatusOK, map[string]any{
				"issuer":                                f.as.URL,
				"authorization_endpoint":                f.as.URL + "/oauth/authorize",
				"token_endpoint":                        f.as.URL + "/oauth/token",
				"pushed_authorization_request_endpoint": f.as.URL + "/oauth/par",
				"revocation_endpoint":                   f.as.URL + "/oauth/revoke",
				"scopes_supported":                      []string{"atproto", "transition:generic"},
				"dpop_signing_alg_values_supported":     []string{"ES256"},
				"code_challenge_methods_supported":      []string{"S256"},
				"require_pushed_authorization_requests": true,
			})
		case "/oauth/revoke":
			if err := r.ParseForm(); err != nil {
				panic(err)
			}
			f.mu.Lock()
			f.revokeForms = append(f.revokeForms, r.PostForm)
			f.revokeProofs = append(f.revokeProofs, r.Header.Get("DPoP"))
			f.mu.Unlock()
			w.WriteHeader(http.StatusOK)
		case "/oauth/par":
			if err := r.ParseForm(); err != nil {
				panic(err)
			}
			f.mu.Lock()
			f.parForms = append(f.parForms, r.PostForm)
			f.parProofs = append(f.parProofs, r.Header.Get("DPoP"))
			f.mu.Unlock()
			writeJSON(w, http.StatusCreated, map[string]any{
				"request_uri": "urn:ietf:params:oauth:request_uri:waffle-1",
				"expires_in":  60,
			})
		case "/oauth/token":
			if err := r.ParseForm(); err != nil {
				panic(err)
			}
			f.mu.Lock()
			f.tokForms = append(f.tokForms, r.PostForm)
			f.tokProofs = append(f.tokProofs, r.Header.Get("DPoP"))
			handler, nonce := f.token, f.nonce
			f.mu.Unlock()
			if nonce != "" {
				w.Header().Set("DPoP-Nonce", nonce)
			}
			if handler != nil {
				handler(w, r)
				return
			}
			if r.PostForm.Get("grant_type") == "refresh_token" {
				writeJSON(w, http.StatusOK, map[string]any{
					"access_token":  testRotatedAccess,
					"token_type":    "DPoP",
					"expires_in":    1800,
					"refresh_token": testRotatedToken,
					"scope":         testScope,
					"sub":           testDID,
				})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"access_token":  testAccessToken,
				"token_type":    "DPoP",
				"expires_in":    3600,
				"refresh_token": testRefreshToken,
				"scope":         testScope,
				"sub":           testDID,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.as.Close)

	return f
}

// client returns the mobile client wired to the fixture. Only the unexported
// fields differ from what NewOAuthClient builds: the SSRF-guarded transport
// refuses loopback test servers, so tests inject the plain test client.
func (f *fixture) client(t *testing.T) *OAuthClient {
	t.Helper()
	return f.clientWithScope(t, "")
}

func (f *fixture) clientWithScope(t *testing.T, scope string) *OAuthClient {
	t.Helper()
	return &OAuthClient{
		clientID:    testNativeClient,
		redirectURI: testRedirectURI,
		oauth: oauth.NewClient(testHTTPClient(), func(context.Context, string) (string, error) { return f.pds.URL, nil }, oauth.ClientConfig{
			NativeClientID:    testNativeClient,
			NativeRedirectURI: testRedirectURI,
			Scope:             scope,
		}, nil, mobileTestClock),
	}
}

// setToken makes the token endpoint answer with handler.
func (f *fixture) setToken(handler http.HandlerFunc) {
	f.mu.Lock()
	f.token = handler
	f.mu.Unlock()
}

func (f *fixture) setNonce(nonce string) {
	f.mu.Lock()
	f.nonce = nonce
	f.mu.Unlock()
}

func (f *fixture) recorded() (pars, tokens []url.Values, octets []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	proofs := append(append([]string{}, f.parProofs...), f.tokProofs...)
	return append([]url.Values{}, f.parForms...), append([]url.Values{}, f.tokForms...), proofs
}

// login runs StartLogin and returns its result with the signer used.
func (f *fixture) login(t *testing.T, input string) (*LoginStart, *platformSigner) {
	t.Helper()
	signer := newPlatformSigner(t)
	start, err := f.client(t).StartLogin(input, signer)
	if err != nil {
		t.Fatalf("StartLogin: %v", err)
	}
	return start, signer
}

// callback builds the redirect URL the authorization server would produce.
func (f *fixture) callback(start *LoginStart, code, state, iss string) string {
	return testRedirectURI + "?code=" + url.QueryEscape(code) + "&state=" + url.QueryEscape(state) + "&iss=" + url.QueryEscape(iss)
}

func TestStartLogin(t *testing.T) {
	f := newFixture(t)
	start, signer := f.login(t, testDID)

	if start.State == "" {
		t.Fatal("LoginStart carries no state")
	}
	authURL, err := url.Parse(start.AuthorizeURL)
	if err != nil {
		t.Fatalf("parse authorize URL: %v", err)
	}
	if authURL.Scheme != "https" || authURL.Host != strings.TrimPrefix(f.as.URL, "https://") {
		t.Fatalf("authorize URL points at %q", start.AuthorizeURL)
	}
	if got := authURL.Query().Get("client_id"); got != testNativeClient {
		t.Fatalf("authorize client_id = %q, want %q", got, testNativeClient)
	}
	if got := authURL.Query().Get("request_uri"); !strings.HasPrefix(got, "urn:ietf:params:oauth:request_uri:") {
		t.Fatalf("authorize request_uri = %q", got)
	}

	pars, _, proofs := f.recorded()
	if len(pars) != 1 || len(proofs) != 1 {
		t.Fatalf("recorded %d PARs and %d proofs, want 1 each", len(pars), len(proofs))
	}
	if got := pars[0].Get("state"); got != start.State {
		t.Fatalf("PAR state = %q, want %q", got, start.State)
	}
	if got := pars[0].Get("client_id"); got != testNativeClient {
		t.Fatalf("PAR client_id = %q", got)
	}
	if got := pars[0].Get("redirect_uri"); got != testRedirectURI {
		t.Fatalf("PAR redirect_uri = %q", got)
	}
	if got := pars[0].Get("code_challenge_method"); got != "S256" {
		t.Fatalf("PAR code_challenge_method = %q", got)
	}
	verifyProof(t, proofs[0], signer)
	if signer.callCount() == 0 {
		t.Fatal("the app's signer was never asked to sign")
	}
}

// TestStartLoginUsesPermissionSetScope guards the native client's least-privilege
// scope: the permission set plus opaque blob uploads must be sent to PAR and
// returned unchanged when the provider grants it.
func TestStartLoginUsesPermissionSetScope(t *testing.T) {
	f := newFixture(t)
	client := f.clientWithScope(t, oauth.ScopePermissionSetTemp)
	signer := newPlatformSigner(t)
	start, err := client.StartLogin(testDID, signer)
	if err != nil {
		t.Fatalf("StartLogin: %v", err)
	}
	pars, _, _ := f.recorded()
	if len(pars) != 1 {
		t.Fatalf("recorded %d PARs, want 1", len(pars))
	}
	if got := pars[0].Get("scope"); got != oauth.ScopePermissionSetTemp {
		t.Fatalf("PAR scope = %q, want %q", got, oauth.ScopePermissionSetTemp)
	}

	f.setToken(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"access_token":  testAccessToken,
			"token_type":    "DPoP",
			"expires_in":    3600,
			"refresh_token": testRefreshToken,
			"scope":         oauth.ScopePermissionSetTemp,
			"sub":           testDID,
		})
	})
	session, err := client.CompleteLogin(f.callback(start, "code-1", start.State, f.as.URL), start.StoredState, signer)
	if err != nil {
		t.Fatalf("CompleteLogin: %v", err)
	}
	if session.Scope != oauth.ScopePermissionSetTemp {
		t.Fatalf("session scope = %q, want %q", session.Scope, oauth.ScopePermissionSetTemp)
	}
}

// TestStoredStateHoldsNoKeyMaterial guards the contract the app persists: the
// blob may carry the PKCE verifier and nonces, never a private key.
func TestStoredStateHoldsNoKeyMaterial(t *testing.T) {
	f := newFixture(t)
	start, _ := f.login(t, testDID)

	var stored map[string]any
	if err := json.Unmarshal(start.StoredState, &stored); err != nil {
		t.Fatalf("stored state is not JSON: %v", err)
	}
	allowed := map[string]bool{
		"state": true, "client_id": true, "issuer": true, "expected_did": true,
		"pds": true, "redirect_uri": true, "pkce_verifier": true, "dpop_nonce": true,
	}
	for key := range stored {
		if !allowed[key] {
			t.Fatalf("stored state carries unexpected field %q: %s", key, start.StoredState)
		}
	}
	for _, field := range []string{"state", "issuer", "pkce_verifier"} {
		if value, _ := stored[field].(string); value == "" {
			t.Fatalf("stored state is missing %q: %s", field, start.StoredState)
		}
	}
	if !strings.Contains(string(start.StoredState), `"pkce_verifier"`) {
		t.Fatalf("stored state carries no PKCE verifier: %s", start.StoredState)
	}
}

func TestCompleteLogin(t *testing.T) {
	f := newFixture(t)
	f.setNonce("nonce-2")
	start, signer := f.login(t, testDID)

	session, err := f.client(t).CompleteLogin(f.callback(start, "code-1", start.State, f.as.URL), start.StoredState, signer)
	if err != nil {
		t.Fatalf("CompleteLogin: %v", err)
	}
	if session.DID != testDID {
		t.Fatalf("session DID = %q", session.DID)
	}
	if session.Issuer != f.as.URL {
		t.Fatalf("session issuer = %q, want %q", session.Issuer, f.as.URL)
	}
	if session.PDSURL != f.pds.URL {
		t.Fatalf("session PDS = %q, want %q", session.PDSURL, f.pds.URL)
	}
	if session.Scope != testScope {
		t.Fatalf("session scope = %q", session.Scope)
	}
	if session.AccessToken != testAccessToken || session.RefreshToken != testRefreshToken {
		t.Fatalf("session tokens = %q/%q", session.AccessToken, session.RefreshToken)
	}
	if session.ClientID != testNativeClient {
		t.Fatalf("session client_id = %q", session.ClientID)
	}
	if session.DPoPNonce != "nonce-2" {
		t.Fatalf("session DPoP nonce = %q, want the one the server handed out", session.DPoPNonce)
	}
	if want := mobileTestNow.Add(time.Hour).Unix(); session.ExpiresAtUnix != want {
		t.Fatalf("session expiry = %d, want %d", session.ExpiresAtUnix, want)
	}

	_, tokens, proofs := f.recorded()
	if len(tokens) != 1 {
		t.Fatalf("recorded %d token requests, want 1", len(tokens))
	}
	if got := tokens[0].Get("code"); got != "code-1" {
		t.Fatalf("token code = %q", got)
	}
	if got := tokens[0].Get("grant_type"); got != "authorization_code" {
		t.Fatalf("token grant_type = %q", got)
	}
	if len(proofs) != 2 {
		t.Fatalf("recorded %d proofs, want 2", len(proofs))
	}
	verifyProof(t, proofs[1], signer)
}

func TestCompleteLoginRejectsStateMismatch(t *testing.T) {
	f := newFixture(t)
	start, signer := f.login(t, testDID)

	_, err := f.client(t).CompleteLogin(f.callback(start, "code-1", "not-the-stored-state", f.as.URL), start.StoredState, signer)
	if err == nil {
		t.Fatal("CompleteLogin accepted a callback with a foreign state")
	}
	if !errors.Is(err, oauth.ErrMixUp) {
		t.Fatalf("error = %v, want a mix-up", err)
	}
	if _, tokens, _ := f.recorded(); len(tokens) != 0 {
		t.Fatalf("%d token requests were made for a rejected callback", len(tokens))
	}
	if IsReauthRequired(err) {
		t.Fatal("a rejected callback must not be reported as re-authentication")
	}
}

func TestCompleteLoginRejectsIssuerMismatch(t *testing.T) {
	f := newFixture(t)
	start, signer := f.login(t, testDID)

	_, err := f.client(t).CompleteLogin(f.callback(start, "code-1", start.State, "https://other.example.com"), start.StoredState, signer)
	if !errors.Is(err, oauth.ErrMixUp) {
		t.Fatalf("error = %v, want a mix-up", err)
	}
	if _, tokens, _ := f.recorded(); len(tokens) != 0 {
		t.Fatalf("%d token requests were made for a rejected callback", len(tokens))
	}
}

func TestCompleteLoginRejectsUnusableInput(t *testing.T) {
	f := newFixture(t)
	start, signer := f.login(t, testDID)

	tests := []struct {
		name, callback string
		stored         []byte
	}{
		{name: "garbage stored state", callback: f.callback(start, "code-1", start.State, f.as.URL), stored: []byte("not json")},
		{name: "empty stored state", callback: f.callback(start, "code-1", start.State, f.as.URL), stored: nil},
		{name: "callback without a code", callback: testRedirectURI + "?state=" + url.QueryEscape(start.State) + "&iss=" + url.QueryEscape(f.as.URL), stored: start.StoredState},
		{name: "callback without a state", callback: testRedirectURI + "?code=code-1&iss=" + url.QueryEscape(f.as.URL), stored: start.StoredState},
		{name: "callback reporting an error", callback: testRedirectURI + "?error=access_denied&state=" + url.QueryEscape(start.State), stored: start.StoredState},
		{name: "callback is not a URL", callback: "not a url", stored: start.StoredState},
		{name: "callback on a foreign https host", callback: "https://evil.example.com/oauth/callback?code=code-1&state=" + url.QueryEscape(start.State) + "&iss=" + url.QueryEscape(f.as.URL), stored: start.StoredState},
		{name: "callback on another scheme", callback: "com.evil.app:/oauth/callback?code=code-1&state=" + url.QueryEscape(start.State) + "&iss=" + url.QueryEscape(f.as.URL), stored: start.StoredState},
		{name: "callback on another path", callback: "app.waffle.ios:/other?code=code-1&state=" + url.QueryEscape(start.State) + "&iss=" + url.QueryEscape(f.as.URL), stored: start.StoredState},
		{name: "callback with a duplicated state", callback: f.callback(start, "code-1", start.State, f.as.URL) + "&state=evil", stored: start.StoredState},
		{name: "callback with a duplicated code", callback: f.callback(start, "code-1", start.State, f.as.URL) + "&code=evil", stored: start.StoredState},
		{name: "stored state names another redirect", callback: f.callback(start, "code-1", start.State, f.as.URL), stored: []byte(`{"state":"` + start.State + `","client_id":"` + testNativeClient + `","issuer":"` + f.as.URL + `","redirect_uri":"https://evil.example.com/cb","pkce_verifier":"v"}`)},
		{name: "stored state names another client", callback: f.callback(start, "code-1", start.State, f.as.URL), stored: []byte(`{"state":"` + start.State + `","client_id":"https://evil.example.com/oauth/client-metadata.json","issuer":"` + f.as.URL + `","redirect_uri":"` + testRedirectURI + `","pkce_verifier":"v"}`)},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := f.client(t).CompleteLogin(test.callback, test.stored, signer)
			if err == nil {
				t.Fatal("CompleteLogin accepted unusable input")
			}
			if _, tokens, _ := f.recorded(); len(tokens) != 0 {
				t.Fatalf("%d token requests were made for rejected input", len(tokens))
			}
		})
	}
}

func TestRefreshRotatesSession(t *testing.T) {
	f := newFixture(t)
	start, signer := f.login(t, testDID)
	client := f.client(t)
	session, err := client.CompleteLogin(f.callback(start, "code-1", start.State, f.as.URL), start.StoredState, signer)
	if err != nil {
		t.Fatalf("CompleteLogin: %v", err)
	}

	refreshed, err := client.Refresh(session, signer)
	if err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if refreshed.AccessToken != testRotatedAccess || refreshed.RefreshToken != testRotatedToken {
		t.Fatalf("refreshed tokens = %q/%q", refreshed.AccessToken, refreshed.RefreshToken)
	}
	if refreshed.DID != session.DID || refreshed.Issuer != session.Issuer || refreshed.PDSURL != session.PDSURL {
		t.Fatalf("refresh moved the session: %+v", refreshed)
	}
	if refreshed.Scope != testScope {
		t.Fatalf("refreshed scope = %q", refreshed.Scope)
	}
	if want := mobileTestNow.Add(30 * time.Minute).Unix(); refreshed.ExpiresAtUnix != want {
		t.Fatalf("refreshed expiry = %d, want %d", refreshed.ExpiresAtUnix, want)
	}

	_, tokens, proofs := f.recorded()
	if len(tokens) != 2 {
		t.Fatalf("recorded %d token requests, want 2", len(tokens))
	}
	if got := tokens[1].Get("grant_type"); got != "refresh_token" {
		t.Fatalf("refresh grant_type = %q", got)
	}
	if got := tokens[1].Get("refresh_token"); got != testRefreshToken {
		t.Fatalf("refresh sent %q", got)
	}
	if got := tokens[1].Get("client_id"); got != testNativeClient {
		t.Fatalf("refresh client_id = %q", got)
	}
	if len(proofs) != 3 {
		t.Fatalf("recorded %d proofs, want one per request", len(proofs))
	}
	verifyProof(t, proofs[2], signer)
}

func TestRefreshReauthClassification(t *testing.T) {
	tests := []struct {
		name         string
		handler      http.HandlerFunc
		reauth       bool
		wantContains string
	}{
		{
			name: "rejected grant needs a new login",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant"})
			},
			reauth:       true,
			wantContains: "re-authentication",
		},
		{
			name: "server error is transient",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "server_error"})
			},
			reauth:       false,
			wantContains: "status 500",
		},
		{
			name: "wrong token type is a protocol failure, not a lost session",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				writeJSON(w, http.StatusOK, map[string]any{
					"access_token": "a", "token_type": "Bearer", "refresh_token": "r",
					"scope": testScope, "sub": testDID,
				})
			},
			reauth:       false,
			wantContains: "token_type",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			f := newFixture(t)
			start, signer := f.login(t, testDID)
			client := f.client(t)
			session, err := client.CompleteLogin(f.callback(start, "code-1", start.State, f.as.URL), start.StoredState, signer)
			if err != nil {
				t.Fatalf("CompleteLogin: %v", err)
			}

			f.setToken(test.handler)
			_, err = client.Refresh(session, signer)
			if err == nil {
				t.Fatal("Refresh accepted a failing token endpoint")
			}
			if !strings.Contains(err.Error(), test.wantContains) {
				t.Fatalf("error = %v, want containing %q", err, test.wantContains)
			}
			if got := IsReauthRequired(err); got != test.reauth {
				t.Fatalf("IsReauthRequired = %v, want %v (error %v)", got, test.reauth, err)
			}
		})
	}
}

func TestIsReauthRequired(t *testing.T) {
	if IsReauthRequired(nil) {
		t.Fatal("a nil error requires no re-authentication")
	}
	if IsReauthRequired(errors.New("network unreachable")) {
		t.Fatal("a transient error was reported as re-authentication")
	}
	if !IsReauthRequired(oauth.ErrReauthRequired) {
		t.Fatal("ErrReauthRequired was not recognised")
	}
	wrapped := context.DeadlineExceeded
	if IsReauthRequired(wrapped) {
		t.Fatal("a deadline was reported as re-authentication")
	}
}

func TestRefreshRejectsBadInput(t *testing.T) {
	f := newFixture(t)
	client := f.client(t)
	signer := newPlatformSigner(t)

	if _, err := client.Refresh(nil, signer); !errors.Is(err, oauth.ErrInvalidInput) {
		t.Fatalf("nil session error = %v", err)
	}
	if _, err := client.Refresh(&Session{}, signer); !errors.Is(err, oauth.ErrInvalidInput) {
		t.Fatalf("empty session error = %v", err)
	}
	foreign := &Session{DID: testDID, Issuer: f.as.URL, ClientID: "https://evil.example.com/oauth/client-metadata.json", RefreshToken: testRefreshToken}
	if _, err := client.Refresh(foreign, signer); !errors.Is(err, oauth.ErrInvalidInput) {
		t.Fatalf("foreign client error = %v", err)
	}
	if _, tokens, _ := f.recorded(); len(tokens) != 0 {
		t.Fatalf("%d token requests were made for rejected input", len(tokens))
	}
}

func TestSignOutRevokesRefreshToken(t *testing.T) {
	f := newFixture(t)
	start, signer := f.login(t, testDID)
	client := f.client(t)
	session, err := client.CompleteLogin(f.callback(start, "code-1", start.State, f.as.URL), start.StoredState, signer)
	if err != nil {
		t.Fatalf("CompleteLogin: %v", err)
	}
	if err := client.SignOut(session, signer); err != nil {
		t.Fatalf("SignOut: %v", err)
	}
	f.mu.Lock()
	forms := append([]url.Values{}, f.revokeForms...)
	proofs := append([]string{}, f.revokeProofs...)
	f.mu.Unlock()
	if len(forms) != 1 || len(proofs) != 1 {
		t.Fatalf("recorded %d revoke forms and %d proofs, want 1 each", len(forms), len(proofs))
	}
	if got := forms[0].Get("token"); got != testRefreshToken {
		t.Fatalf("revoked token = %q, want %q", got, testRefreshToken)
	}
	if got := forms[0].Get("token_type_hint"); got != "refresh_token" {
		t.Fatalf("token_type_hint = %q, want refresh_token", got)
	}
	if got := forms[0].Get("client_id"); got != testNativeClient {
		t.Fatalf("client_id = %q, want %q", got, testNativeClient)
	}
	verifyProof(t, proofs[0], signer)

	foreign := &Session{DID: testDID, Issuer: f.as.URL, ClientID: "https://evil.example.com/oauth/client-metadata.json", RefreshToken: testRefreshToken}
	if err := client.SignOut(foreign, signer); !errors.Is(err, oauth.ErrInvalidInput) {
		t.Fatalf("foreign SignOut error = %v", err)
	}
}

func TestNewOAuthClient(t *testing.T) {
	client, err := NewOAuthClient(testNativeClient, testRedirectURI)
	if err != nil {
		t.Fatalf("NewOAuthClient: %v", err)
	}
	if client == nil {
		t.Fatal("NewOAuthClient returned no client")
	}

	tests := []struct{ name, clientID, redirect string }{
		{name: "client id on http", clientID: "http://ios.waffle.app/oauth/client-metadata.json", redirect: testRedirectURI},
		{name: "client id with a port", clientID: "https://ios.waffle.app:8443/oauth/client-metadata.json", redirect: testRedirectURI},
		{name: "redirect that does not reverse the hostname", clientID: testNativeClient, redirect: "com.waffle.app:/oauth/callback"},
		{name: "redirect with a double slash", clientID: testNativeClient, redirect: "app.waffle.ios://oauth/callback"},
		{name: "empty client id", clientID: "", redirect: testRedirectURI},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := NewOAuthClient(test.clientID, test.redirect); err == nil {
				t.Fatal("NewOAuthClient accepted an unusable native client")
			}
		})
	}

	scoped, err := NewOAuthClientWithScope(testNativeClient, testRedirectURI, oauth.ScopePermissionSetTemp)
	if err != nil {
		t.Fatalf("NewOAuthClientWithScope: %v", err)
	}
	if scoped.oauth.Config.Scope != oauth.ScopePermissionSetTemp {
		t.Fatalf("scoped client scope = %q, want %q", scoped.oauth.Config.Scope, oauth.ScopePermissionSetTemp)
	}
	if _, err := NewOAuthClientWithScope(testNativeClient, testRedirectURI, "transition:generic"); err == nil {
		t.Fatal("NewOAuthClientWithScope accepted scope without atproto")
	}
}

func TestStartLoginRejectsBadSigner(t *testing.T) {
	f := newFixture(t)
	client := f.client(t)

	tests := []struct {
		name   string
		signer DPoPSigner
	}{
		{name: "nil signer"},
		{name: "short coordinates", signer: &platformSigner{key: &ecdsa.PrivateKey{PublicKey: ecdsa.PublicKey{Curve: elliptic.P256(), X: big.NewInt(1), Y: big.NewInt(1)}}}},
		{name: "coordinates off the curve", signer: &fixedSigner{x: make([]byte, 32), y: make([]byte, 32)}},
		{name: "coordinates from another curve", signer: newP384Signer(t)},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := client.StartLogin(testDID, test.signer); err == nil {
				t.Fatal("StartLogin accepted an unusable signer")
			}
			if _, forms, _ := f.recorded(); len(forms) != 0 {
				t.Fatal("a request was made before the signer was validated")
			}
		})
	}
}

// fixedSigner publishes the coordinates it is given.
type fixedSigner struct{ x, y []byte }

func (s *fixedSigner) PublicKeyX() []byte { return s.x }

func (s *fixedSigner) PublicKeyY() []byte { return s.y }

func (s *fixedSigner) Sign([]byte) ([]byte, error) { return nil, errors.New("no key") }

func newP384Signer(t *testing.T) *platformSigner {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatalf("generate P-384 key: %v", err)
	}
	return &platformSigner{key: key}
}

func TestSignerAdapter(t *testing.T) {
	t.Run("signature is DER in, raw out", func(t *testing.T) {
		signer := newPlatformSigner(t)
		adapter, err := newSignerAdapter(signer)
		if err != nil {
			t.Fatalf("newSignerAdapter: %v", err)
		}
		jwk := adapter.PublicJWK()
		if jwk.X != base64.RawURLEncoding.EncodeToString(signer.PublicKeyX()) || jwk.Y != base64.RawURLEncoding.EncodeToString(signer.PublicKeyY()) {
			t.Fatalf("adapter published %+v", jwk)
		}

		digest := sha256.Sum256([]byte("waffle"))
		raw, err := adapter.Sign(digest[:])
		if err != nil {
			t.Fatalf("Sign: %v", err)
		}
		if len(raw) != 64 {
			t.Fatalf("signature is %d bytes, want 64", len(raw))
		}
		if !ecdsa.Verify(&signer.key.PublicKey, digest[:], new(big.Int).SetBytes(raw[:32]), new(big.Int).SetBytes(raw[32:])) {
			t.Fatal("converted signature does not verify")
		}
	})

	t.Run("signer failures surface", func(t *testing.T) {
		signer := newPlatformSigner(t)
		signer.signErr = errors.New("key is locked")
		adapter, err := newSignerAdapter(signer)
		if err != nil {
			t.Fatalf("newSignerAdapter: %v", err)
		}
		if _, err := adapter.Sign(make([]byte, sha256.Size)); err == nil || !strings.Contains(err.Error(), "key is locked") {
			t.Fatalf("Sign error = %v", err)
		}
	})

	t.Run("malformed DER is rejected", func(t *testing.T) {
		n := elliptic.P256().Params().N
		cases := map[string][]byte{
			"empty":         {},
			"truncated":     {0x30, 0x06, 0x02, 0x01},
			"not a pair":    {0x30, 0x03, 0x02, 0x01, 0x01},
			"zero s":        derSignature(big.NewInt(1), new(big.Int)),
			"r equals n":    derSignature(n, big.NewInt(2)),
			"trailing junk": append(derSignature(big.NewInt(1), big.NewInt(2)), 0x00),
		}
		for name, der := range cases {
			t.Run(name, func(t *testing.T) {
				if _, err := rawFromDER(der); err == nil {
					t.Fatalf("rawFromDER accepted a %s signature", name)
				}
			})
		}
	})
}

// derSignature encodes a DER ECDSA signature without validation.
func derSignature(r, s *big.Int) []byte {
	encoded, err := asn1.Marshal(struct{ R, S *big.Int }{r, s})
	if err != nil {
		panic(err)
	}
	return encoded
}

// verifyProof checks a DPoP proof against the public coordinates of signer, the
// way an authorization server does, and that it carries no private material.
func verifyProof(t *testing.T, proof string, signer *platformSigner) {
	t.Helper()
	parts := strings.Split(proof, ".")
	if len(parts) != 3 {
		t.Fatalf("proof has %d segments, want 3", len(parts))
	}
	headerBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		t.Fatalf("decode header: %v", err)
	}
	var header struct {
		Typ string   `json:"typ"`
		Alg string   `json:"alg"`
		JWK dpop.JWK `json:"jwk"`
	}
	if err := json.Unmarshal(headerBytes, &header); err != nil {
		t.Fatalf("decode header: %v", err)
	}
	if header.Typ != "dpop+jwt" || header.Alg != "ES256" {
		t.Fatalf("proof header = %+v", header)
	}
	if header.JWK.X != base64.RawURLEncoding.EncodeToString(signer.PublicKeyX()) ||
		header.JWK.Y != base64.RawURLEncoding.EncodeToString(signer.PublicKeyY()) {
		t.Fatalf("proof was signed by another key: %+v", header.JWK)
	}

	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		t.Fatalf("decode signature: %v", err)
	}
	if len(signature) != 64 {
		t.Fatalf("signature is %d bytes, want 64", len(signature))
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	r := new(big.Int).SetBytes(signature[:32])
	s := new(big.Int).SetBytes(signature[32:])
	if !ecdsa.Verify(&signer.key.PublicKey, digest[:], r, s) {
		t.Fatal("proof signature does not verify against the app's key")
	}
}

// TestParseCallbackAcceptsBothRedirectForms pins that the registered redirect,
// custom scheme or app link, matches its own callback with a query attached.
func TestParseCallbackAcceptsBothRedirectForms(t *testing.T) {
	for _, redirect := range []string{
		"app.waffle.ios:/oauth/callback",
		"https://agbocsardi.github.io/waffle/oauth/android/callback",
	} {
		cb, err := oauth.ParseCallback(redirect+"?code=c&state=s&iss=https%3A%2F%2Fas.example.com", redirect)
		if err != nil {
			t.Fatalf("oauth.ParseCallback(%s): %v", redirect, err)
		}
		if cb.Code != "c" || cb.State != "s" || cb.Iss != "https://as.example.com" {
			t.Fatalf("oauth.ParseCallback(%s) = %+v", redirect, cb)
		}
	}
	if _, err := oauth.ParseCallback("https://agbocsardi.github.io/waffle/oauth/android/callback/extra?code=c&state=s", "https://agbocsardi.github.io/waffle/oauth/android/callback"); err == nil {
		t.Fatal("parseCallback accepted a longer path")
	}
}

func TestNewOAuthClientResolvesTXTThroughTheDeviceResolver(t *testing.T) {
	t.Cleanup(func() { clearDNSServers(t) })

	client, err := NewOAuthClient(testNativeClient, testRedirectURI)
	if err != nil {
		t.Fatalf("NewOAuthClient: %v", err)
	}
	if client.oauth.LookupTXT == nil {
		t.Fatal("the OAuth client does not resolve TXT through the app's DNS servers")
	}

	var called bool
	netcfg.SetTXT(func(context.Context, string) ([]string, error) {
		called = true
		return nil, errors.New("no record")
	})
	if _, err := client.oauth.LookupTXT(context.Background(), "_atproto.bsky.app"); err == nil {
		t.Fatal("the client did not report the resolver's error")
	}
	if !called {
		t.Fatal("the client ignored the configured resolver")
	}
}

func clearDNSServers(t *testing.T) {
	t.Helper()
	t.Cleanup(func() {
		if err := SetDNSServers(""); err != nil {
			t.Fatalf("clear DNS servers: %v", err)
		}
	})
}

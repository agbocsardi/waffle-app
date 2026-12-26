package oauth

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tangled.org/agbocsardi.com/sippy/core/atproto/dpop"
)

var oauthTestNow = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

const (
	testDID             = "did:plc:alice123"
	testClientID        = "http://localhost?redirect_uri=http%3A%2F%2F127.0.0.1%3A8080%2Foauth%2Fcallback&scope=atproto+transition%3Ageneric"
	testScope           = "atproto transition:generic"
	testPublicClientURL = "https://waffle.example.com"
	testClientIDPublic  = testPublicClientURL + "/oauth/client-metadata.json"
	defaultClientName   = "Sippy"
)

// testClientKey is a deterministic P-256 identity key (private scalar 1) used
// by the metadata/confidential-client tests.
func testClientKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	curve := elliptic.P256()
	return &ecdsa.PrivateKey{
		PublicKey: ecdsa.PublicKey{Curve: curve, X: curve.Params().Gx, Y: curve.Params().Gy},
		D:         big.NewInt(1),
	}
}

// call is one recorded request to a fixture endpoint.
type call struct {
	form  url.Values
	proof string
}

// fixture is a PDS and an authorization server that trust each other.
type fixture struct {
	did string

	pds *httptest.Server
	as  *httptest.Server

	mu       sync.Mutex
	pdsURL   string
	issuer   string
	doc      asDoc
	par      http.HandlerFunc
	token    http.HandlerFunc
	parLog   []call
	tokenLog []call

	parAttempts   atomic.Int64
	tokenAttempts atomic.Int64

	cli *Client
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{did: testDID}

	f.pds = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != protectedResourcePath {
			http.NotFound(w, r)
			return
		}
		writeJSON(w, http.StatusOK, validPRDoc(f.pdsOrigin(), f.authServer()))
	}))
	t.Cleanup(f.pds.Close)
	f.setPDSOrigin(f.pds.URL)

	f.as = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case authorizationServerPath:
			writeJSON(w, http.StatusOK, f.currentDoc())
		case "/oauth/par":
			f.parAttempts.Add(1)
			f.record(&f.parLog, r)
			if handler := f.parHandler(); handler != nil {
				handler(w, r)
				return
			}
			defaultPARHandler(w, r)
		case "/oauth/token":
			f.tokenAttempts.Add(1)
			f.record(&f.tokenLog, r)
			if handler := f.tokenHandler(); handler != nil {
				handler(w, r)
				return
			}
			defaultTokenHandler(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.as.Close)
	f.setIssuer(f.as.URL)

	f.cli = &Client{
		HTTP:       testHTTPClient(),
		ResolveDID: func(context.Context, string) (string, error) { return f.pdsOrigin(), nil },
		Config:     ClientConfig{LoopbackAddr: "127.0.0.1:8080"},
		Now:        func() time.Time { return oauthTestNow },
	}
	return f
}

func (f *fixture) setPDSOrigin(origin string) {
	f.mu.Lock()
	f.pdsURL = origin
	f.mu.Unlock()
}

func (f *fixture) setIssuer(issuer string) {
	f.mu.Lock()
	f.issuer = issuer
	f.doc = validASDoc(issuer)
	f.mu.Unlock()
}

func (f *fixture) pdsOrigin() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.pdsURL
}

func (f *fixture) authServer() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.issuer
}

func (f *fixture) currentDoc() asDoc {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.doc
}

func (f *fixture) editDoc(edit func(doc *asDoc)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	edit(&f.doc)
}

func (f *fixture) parHandler() http.HandlerFunc {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.par
}

func (f *fixture) tokenHandler() http.HandlerFunc {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.token
}

func (f *fixture) setPARHandler(handler http.HandlerFunc) {
	f.mu.Lock()
	f.par = handler
	f.mu.Unlock()
}

func (f *fixture) setTokenHandler(handler http.HandlerFunc) {
	f.mu.Lock()
	f.token = handler
	f.mu.Unlock()
}

func (f *fixture) record(log *[]call, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		panic(err)
	}
	entry := call{form: r.PostForm, proof: r.Header.Get("DPoP")}
	f.mu.Lock()
	*log = append(*log, entry)
	f.mu.Unlock()
}

func (f *fixture) parCalls() []call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]call(nil), f.parLog...)
}

func (f *fixture) tokenCalls() []call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]call(nil), f.tokenLog...)
}

// resolveTo makes the DID resolver answer with another PDS origin.
func (f *fixture) resolveTo(pds string) {
	f.cli.ResolveDID = func(context.Context, string) (string, error) { return pds, nil }
}

// defaultPARHandler accepts a well-formed pushed authorization request.
func defaultPARHandler(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("DPoP") == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request", "error_description": "missing DPoP proof"})
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"request_uri": "urn:ietf:params:oauth:request_uri:waffle-1",
		"expires_in":  60,
	})
}

// defaultTokenHandler issues a DPoP-bound token set for testDID.
func defaultTokenHandler(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, validTokenResponse())
}

// validTokenResponse is a compliant token response body.
func validTokenResponse() map[string]any {
	return map[string]any{
		"access_token":  "access-1",
		"token_type":    "DPoP",
		"expires_in":    3600,
		"refresh_token": "refresh-1",
		"scope":         testScope,
		"sub":           testDID,
	}
}

// start runs Start and returns its result.
func (f *fixture) start(t *testing.T, input string) StartResult {
	t.Helper()
	result, err := f.cli.Start(context.Background(), input)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	return result
}

// storedState is the state a caller would persist between Start and Exchange.
func (result StartResult) storedState() StoredState {
	return StoredState{
		ClientID:     result.ClientID,
		Issuer:       result.Issuer,
		ExpectedDID:  result.ExpectedDID,
		PDSURL:       result.PDSURL,
		RedirectURI:  result.RedirectURI,
		PKCEVerifier: result.PKCEVerifier,
		DPoPNonce:    result.DPoPNonce,
		DPoPKey:      result.DPoPKey,
		DPoPSigner:   result.DPoPSigner,
	}
}

// proofClaims decodes the payload of a DPoP proof JWT.
func proofClaims(t *testing.T, proof string) map[string]any {
	t.Helper()
	parts := strings.Split(proof, ".")
	if len(parts) != 3 {
		t.Fatalf("DPoP proof has %d segments, want 3", len(parts))
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("decode DPoP proof payload: %v", err)
	}
	claims := map[string]any{}
	if err := json.Unmarshal(payload, &claims); err != nil {
		t.Fatalf("decode DPoP proof claims: %v", err)
	}
	return claims
}

// wantProof checks that proof is a POST proof for endpoint.
func wantProof(t *testing.T, proof, endpoint string) map[string]any {
	t.Helper()
	if proof == "" {
		t.Fatal("request carried no DPoP proof")
	}
	claims := proofClaims(t, proof)
	if claims["htm"] != http.MethodPost {
		t.Fatalf("proof htm = %v, want POST", claims["htm"])
	}
	if claims["htu"] != endpoint {
		t.Fatalf("proof htu = %v, want %s", claims["htu"], endpoint)
	}
	if _, ok := claims["ath"]; ok {
		t.Fatalf("token request proof must not carry ath: %v", claims)
	}
	return claims
}

func TestStart(t *testing.T) {
	f := newFixture(t)
	result := f.start(t, testDID)

	if len(result.State) != 43 || len(result.PKCEVerifier) != 43 {
		t.Fatalf("state %q / verifier %q are not 43 characters", result.State, result.PKCEVerifier)
	}
	if result.Issuer != f.authServer() {
		t.Fatalf("issuer = %q, want %q", result.Issuer, f.authServer())
	}
	if result.ExpectedDID != testDID || result.PDSURL != f.pdsOrigin() {
		t.Fatalf("result = %+v", result)
	}
	if result.ClientID != testClientID {
		t.Fatalf("client id = %q, want %q", result.ClientID, testClientID)
	}
	if result.RedirectURI != "http://127.0.0.1:8080/oauth/callback" {
		t.Fatalf("redirect uri = %q", result.RedirectURI)
	}
	if result.DPoPKey == nil {
		t.Fatal("result carries no DPoP key")
	}

	wantAuthorize := f.authServer() + "/oauth/authorize?client_id=" +
		url.QueryEscape(testClientID) + "&request_uri=" + url.QueryEscape("urn:ietf:params:oauth:request_uri:waffle-1")
	if result.AuthorizeURL != wantAuthorize {
		t.Fatalf("authorize URL = %q, want %q", result.AuthorizeURL, wantAuthorize)
	}

	calls := f.parCalls()
	if len(calls) != 1 {
		t.Fatalf("PAR calls = %d, want 1", len(calls))
	}
	form := calls[0].form
	want := map[string]string{
		"client_id":             testClientID,
		"redirect_uri":          "http://127.0.0.1:8080/oauth/callback",
		"response_type":         "code",
		"scope":                 testScope,
		"state":                 result.State,
		"code_challenge":        codeChallenge(result.PKCEVerifier),
		"code_challenge_method": "S256",
	}
	for key, value := range want {
		if form.Get(key) != value {
			t.Fatalf("PAR form %s = %q, want %q (form %v)", key, form.Get(key), value, form)
		}
	}
	if form.Has("login_hint") != true {
		t.Fatalf("DID input should send login_hint: %v", form)
	}
	wantProof(t, calls[0].proof, f.authServer()+"/oauth/par")

	if result.DPoPNonce != "" {
		t.Fatalf("DPoP nonce = %q, want empty", result.DPoPNonce)
	}
}

func TestStartPKCEChallengeMatchesRFC7636(t *testing.T) {
	f := newFixture(t)
	result := f.start(t, testDID)

	digest := sha256.Sum256([]byte(result.PKCEVerifier))
	want := base64.RawURLEncoding.EncodeToString(digest[:])
	if got := f.parCalls()[0].form.Get("code_challenge"); got != want {
		t.Fatalf("challenge = %q, want %q", got, want)
	}
}

func TestStartHandle(t *testing.T) {
	f := newFixture(t)
	f.cli.handleToDID = func(context.Context, string) (string, error) { return testDID, nil }

	result := f.start(t, "Alice.Example.COM")
	if result.ExpectedDID != testDID {
		t.Fatalf("expected DID = %q", result.ExpectedDID)
	}
	if got := f.parCalls()[0].form.Get("login_hint"); got != "alice.example.com" {
		t.Fatalf("login_hint = %q, want alice.example.com", got)
	}
}

func TestStartDPoPNonceRetry(t *testing.T) {
	f := newFixture(t)
	var attempts atomic.Int64
	f.setPARHandler(func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) == 1 {
			w.Header().Set("DPoP-Nonce", "nonce-1")
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "use_dpop_nonce"})
			return
		}
		defaultPARHandler(w, r)
	})

	result := f.start(t, testDID)
	if got := f.parAttempts.Load(); got != 2 {
		t.Fatalf("PAR attempts = %d, want 2", got)
	}
	if result.DPoPNonce != "nonce-1" {
		t.Fatalf("DPoP nonce = %q, want nonce-1", result.DPoPNonce)
	}

	calls := f.parCalls()
	if _, ok := proofClaims(t, calls[0].proof)["nonce"]; ok {
		t.Fatal("the first proof must not carry a nonce")
	}
	if nonce := proofClaims(t, calls[1].proof)["nonce"]; nonce != "nonce-1" {
		t.Fatalf("retry proof nonce = %v, want nonce-1", nonce)
	}
}

func TestStartRejectsAmbiguousNonce(t *testing.T) {
	f := newFixture(t)
	f.setPARHandler(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("DPoP-Nonce", "nonce-1")
		w.Header().Add("DPoP-Nonce", "nonce-2")
		defaultPARHandler(w, r)
	})

	_, err := f.cli.Start(context.Background(), testDID)
	if err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("error = %v, want an ambiguity rejection", err)
	}
	if got := f.parAttempts.Load(); got != 1 {
		t.Fatalf("PAR attempts = %d, want 1", got)
	}
}

func TestStartFailures(t *testing.T) {
	tests := []struct {
		name     string
		handler  http.HandlerFunc
		want     string
		wantCode error
	}{
		{
			name: "server rejects the request",
			handler: func(w http.ResponseWriter, r *http.Request) {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request", "error_description": "bad client"})
			},
			want: "invalid_request",
		},
		{
			name: "server rejects the scope",
			handler: func(w http.ResponseWriter, r *http.Request) {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_scope", "error_description": "scope not declared"})
			},
			want: "invalid_scope",
		},
		{
			name: "missing request_uri",
			handler: func(w http.ResponseWriter, r *http.Request) {
				writeJSON(w, http.StatusCreated, map[string]any{"expires_in": 60})
			},
			want:     "request_uri",
			wantCode: ErrInvalidInput,
		},
		{
			name: "bad json",
			handler: func(w http.ResponseWriter, r *http.Request) {
				writeText(w, http.StatusCreated, "nope")
			},
			want: "decode",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			f := newFixture(t)
			f.setPARHandler(test.handler)

			_, err := f.cli.Start(context.Background(), testDID)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want containing %q", err, test.want)
			}
			if test.wantCode != nil && !errors.Is(err, test.wantCode) {
				t.Fatalf("error = %v, want %v", err, test.wantCode)
			}
		})
	}
}

func TestStartRequiresResolvableInput(t *testing.T) {
	f := newFixture(t)
	f.cli.ResolveDID = func(context.Context, string) (string, error) {
		return "", errors.New("unknown DID")
	}
	if _, err := f.cli.Start(context.Background(), testDID); err == nil {
		t.Fatal("want an error when the DID does not resolve")
	}
	if got := f.parAttempts.Load(); got != 0 {
		t.Fatalf("PAR attempts = %d, want none", got)
	}
}

func TestExchange(t *testing.T) {
	f := newFixture(t)
	result := f.start(t, testDID)

	tokens, err := f.cli.Exchange(context.Background(), CallbackInput{
		Code:  "code-1",
		State: result.State,
		Iss:   result.Issuer,
	}, result.storedState())
	if err != nil {
		t.Fatalf("Exchange: %v", err)
	}

	if tokens.DID != testDID || tokens.PDSURL != f.pdsOrigin() || tokens.Issuer != f.authServer() {
		t.Fatalf("token set = %+v", tokens)
	}
	if tokens.AccessToken != "access-1" || tokens.RefreshToken != "refresh-1" || tokens.Scope != testScope {
		t.Fatalf("token set = %+v", tokens)
	}
	if tokens.DPoPKey != result.DPoPKey {
		t.Fatal("token set did not keep the login DPoP key")
	}
	if want := oauthTestNow.Add(time.Hour); !tokens.ExpiresAt.Equal(want) {
		t.Fatalf("expiry = %v, want %v", tokens.ExpiresAt, want)
	}

	calls := f.tokenCalls()
	if len(calls) != 1 {
		t.Fatalf("token calls = %d, want 1", len(calls))
	}
	form := calls[0].form
	want := map[string]string{
		"grant_type":    "authorization_code",
		"code":          "code-1",
		"redirect_uri":  result.RedirectURI,
		"client_id":     result.ClientID,
		"code_verifier": result.PKCEVerifier,
	}
	for key, value := range want {
		if form.Get(key) != value {
			t.Fatalf("token form %s = %q, want %q", key, form.Get(key), value)
		}
	}
	wantProof(t, calls[0].proof, f.authServer()+"/oauth/token")
}

func TestExchangeIssuerMismatch(t *testing.T) {
	f := newFixture(t)
	result := f.start(t, testDID)

	_, err := f.cli.Exchange(context.Background(), CallbackInput{
		Code:  "code-1",
		State: result.State,
		Iss:   "https://evil.example.com",
	}, result.storedState())
	if !errors.Is(err, ErrMixUp) {
		t.Fatalf("error = %v, want ErrMixUp", err)
	}
	if got := f.tokenAttempts.Load(); got != 0 {
		t.Fatalf("token calls = %d, want none before the issuer is verified", got)
	}
}

func TestExchangeRequiresCodeAndState(t *testing.T) {
	f := newFixture(t)
	result := f.start(t, testDID)
	state := result.storedState()

	for _, cb := range []CallbackInput{
		{State: result.State, Iss: result.Issuer},
		{Code: "code-1", Iss: result.Issuer},
	} {
		if _, err := f.cli.Exchange(context.Background(), cb, state); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("callback %+v: error = %v, want ErrInvalidInput", cb, err)
		}
	}
}

func TestExchangeInvalidStoredState(t *testing.T) {
	f := newFixture(t)
	key, err := dpop.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	valid := StoredState{
		ClientID:     testClientID,
		Issuer:       f.authServer(),
		RedirectURI:  "http://127.0.0.1:8080/oauth/callback",
		PKCEVerifier: strings.Repeat("v", 43),
		DPoPKey:      key,
	}

	tests := []struct {
		name   string
		mutate func(state *StoredState)
	}{
		{name: "no client id", mutate: func(s *StoredState) { s.ClientID = "" }},
		{name: "no issuer", mutate: func(s *StoredState) { s.Issuer = "" }},
		{name: "no redirect uri", mutate: func(s *StoredState) { s.RedirectURI = "" }},
		{name: "no verifier", mutate: func(s *StoredState) { s.PKCEVerifier = "" }},
		{name: "no DPoP key", mutate: func(s *StoredState) { s.DPoPKey = nil }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			state := valid
			test.mutate(&state)
			_, err := f.cli.Exchange(context.Background(), CallbackInput{
				Code:  "code-1",
				State: "state",
				Iss:   state.Issuer,
			}, state)
			if !errors.Is(err, ErrInvalidInput) {
				t.Fatalf("error = %v, want ErrInvalidInput", err)
			}
		})
	}
}

func TestExchangeRejectsUnexpectedSubject(t *testing.T) {
	f := newFixture(t)
	result := f.start(t, testDID)

	state := result.storedState()
	state.ExpectedDID = "did:plc:someoneelse"
	_, err := f.cli.Exchange(context.Background(), CallbackInput{
		Code:  "code-1",
		State: result.State,
		Iss:   result.Issuer,
	}, state)
	if !errors.Is(err, ErrMixUp) {
		t.Fatalf("error = %v, want ErrMixUp", err)
	}
}

func TestExchangeRejectsAuthorizationServerMixUp(t *testing.T) {
	f := newFixture(t)
	result := f.start(t, testDID)

	// The account now resolves to a PDS that names a different issuer.
	other := newTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, validPRDoc(serverURLOf(r), "https://attacker.example.com"))
	}))
	f.resolveTo(other.URL)

	_, err := f.cli.Exchange(context.Background(), CallbackInput{
		Code:  "code-1",
		State: result.State,
		Iss:   result.Issuer,
	}, result.storedState())
	if !errors.Is(err, ErrMixUp) {
		t.Fatalf("error = %v, want ErrMixUp", err)
	}
}

func TestExchangeRejectsPDSDrift(t *testing.T) {
	f := newFixture(t)
	result := f.start(t, testDID)

	state := result.storedState()
	state.PDSURL = "https://old.example.com"
	_, err := f.cli.Exchange(context.Background(), CallbackInput{
		Code:  "code-1",
		State: result.State,
		Iss:   result.Issuer,
	}, state)
	if !errors.Is(err, ErrMixUp) {
		t.Fatalf("error = %v, want ErrMixUp", err)
	}
}

func TestExchangeDPoPNonceRetry(t *testing.T) {
	f := newFixture(t)
	result := f.start(t, testDID)

	var attempts atomic.Int64
	f.setTokenHandler(func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) == 1 {
			w.Header().Set("DPoP-Nonce", "token-nonce")
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "use_dpop_nonce"})
			return
		}
		defaultTokenHandler(w, r)
	})

	tokens, err := f.cli.Exchange(context.Background(), CallbackInput{
		Code:  "code-1",
		State: result.State,
		Iss:   result.Issuer,
	}, result.storedState())
	if err != nil {
		t.Fatalf("Exchange: %v", err)
	}
	if tokens.DPoPNonce != "token-nonce" {
		t.Fatalf("DPoP nonce = %q, want token-nonce", tokens.DPoPNonce)
	}
	calls := f.tokenCalls()
	if len(calls) != 2 {
		t.Fatalf("token calls = %d, want 2", len(calls))
	}
	if nonce := proofClaims(t, calls[1].proof)["nonce"]; nonce != "token-nonce" {
		t.Fatalf("retry proof nonce = %v, want token-nonce", nonce)
	}
}

func TestExchangeRejectsBadTokenResponses(t *testing.T) {
	tests := []struct {
		name   string
		body   func() map[string]any
		status int
		want   string
	}{
		{
			name: "bearer token type",
			body: func() map[string]any {
				response := validTokenResponse()
				response["token_type"] = "Bearer"
				return response
			},
			want: "is not DPoP",
		},
		{
			name: "missing access token",
			body: func() map[string]any {
				response := validTokenResponse()
				delete(response, "access_token")
				return response
			},
			want: "missing access_token",
		},
		{
			name: "missing refresh token",
			body: func() map[string]any {
				response := validTokenResponse()
				delete(response, "refresh_token")
				return response
			},
			want: "missing refresh_token",
		},
		{
			name: "subject is not a DID",
			body: func() map[string]any {
				response := validTokenResponse()
				response["sub"] = "alice"
				return response
			},
			want: "is not a DID",
		},
		{
			name: "scope without atproto",
			body: func() map[string]any {
				response := validTokenResponse()
				response["scope"] = "transition:generic"
				return response
			},
			want: "missing atproto",
		},
		{
			name: "scope without transition:generic",
			body: func() map[string]any {
				response := validTokenResponse()
				response["scope"] = "atproto"
				return response
			},
			want: "missing \"transition:generic\"",
		},
		{
			name:   "server error",
			status: http.StatusBadRequest,
			body: func() map[string]any {
				return map[string]any{"error": "invalid_grant"}
			},
			want: "invalid_grant",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			f := newFixture(t)
			result := f.start(t, testDID)
			f.setTokenHandler(func(w http.ResponseWriter, r *http.Request) {
				status := test.status
				if status == 0 {
					status = http.StatusOK
				}
				writeJSON(w, status, test.body())
			})

			_, err := f.cli.Exchange(context.Background(), CallbackInput{
				Code:  "code-1",
				State: result.State,
				Iss:   result.Issuer,
			}, result.storedState())
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want containing %q", err, test.want)
			}
		})
	}
}

func TestExchangeDefaultsMissingScope(t *testing.T) {
	f := newFixture(t)
	result := f.start(t, testDID)
	f.setTokenHandler(func(w http.ResponseWriter, r *http.Request) {
		response := validTokenResponse()
		delete(response, "scope")
		writeJSON(w, http.StatusOK, response)
	})

	tokens, err := f.cli.Exchange(context.Background(), CallbackInput{
		Code:  "code-1",
		State: result.State,
		Iss:   result.Issuer,
	}, result.storedState())
	if err != nil {
		t.Fatalf("Exchange: %v", err)
	}
	if tokens.Scope != testScope {
		t.Fatalf("scope = %q, want %q", tokens.Scope, testScope)
	}
}

func TestExchangeWithoutExpiry(t *testing.T) {
	f := newFixture(t)
	result := f.start(t, testDID)
	f.setTokenHandler(func(w http.ResponseWriter, r *http.Request) {
		response := validTokenResponse()
		delete(response, "expires_in")
		writeJSON(w, http.StatusOK, response)
	})

	tokens, err := f.cli.Exchange(context.Background(), CallbackInput{
		Code:  "code-1",
		State: result.State,
		Iss:   result.Issuer,
	}, result.storedState())
	if err != nil {
		t.Fatalf("Exchange: %v", err)
	}
	if !tokens.ExpiresAt.IsZero() {
		t.Fatalf("expiry = %v, want zero", tokens.ExpiresAt)
	}
}

func TestExchangeRediscoveresIssuer(t *testing.T) {
	f := newFixture(t)
	result := f.start(t, testDID)
	// The stored issuer must be rediscovered: break its metadata and the
	// exchange fails before any token request.
	f.editDoc(func(doc *asDoc) { doc.TokenEndpoint = "http://insecure.example.com/token" })

	_, err := f.cli.Exchange(context.Background(), CallbackInput{
		Code:  "code-1",
		State: result.State,
		Iss:   result.Issuer,
	}, result.storedState())
	if err == nil || !strings.Contains(err.Error(), "token_endpoint must use https") {
		t.Fatalf("error = %v, want the rediscovered metadata to be validated", err)
	}
	if got := f.tokenAttempts.Load(); got != 0 {
		t.Fatalf("token calls = %d, want none", got)
	}
}

func TestStartAndExchangeWithPublicClient(t *testing.T) {
	f := newFixture(t)
	f.cli.Config = ClientConfig{PublicURL: "https://waffle.example.com/", ClientName: "Waffle"}

	result := f.start(t, testDID)
	if result.ClientID != "https://waffle.example.com/oauth/client-metadata.json" {
		t.Fatalf("client id = %q", result.ClientID)
	}
	if result.RedirectURI != "https://waffle.example.com/oauth/callback" {
		t.Fatalf("redirect uri = %q", result.RedirectURI)
	}

	tokens, err := f.cli.Exchange(context.Background(), CallbackInput{
		Code:  "code-1",
		State: result.State,
		Iss:   result.Issuer,
	}, result.storedState())
	if err != nil {
		t.Fatalf("Exchange: %v", err)
	}
	if tokens.DID != testDID {
		t.Fatalf("DID = %q", tokens.DID)
	}
}

// wantClientAssertion checks that form carries a private_key_jwt client
// assertion for the expected client and audience.
func wantClientAssertion(t *testing.T, form url.Values, audience, clientID string, key *ecdsa.PrivateKey) {
	t.Helper()
	if got := form.Get("client_id"); got != clientID {
		t.Fatalf("client_id = %q, want %q", got, clientID)
	}
	if got := form.Get("client_assertion_type"); got != clientAssertionType {
		t.Fatalf("client_assertion_type = %q, want %q", got, clientAssertionType)
	}
	assertion := form.Get("client_assertion")
	if assertion == "" {
		t.Fatalf("form carries no client_assertion: %v", form)
	}
	wantKid := ClientConfig{PublicURL: testPublicClientURL, ClientKey: key}.KeyID()
	if kid := jwtHeader(t, assertion)["kid"]; kid != wantKid {
		t.Fatalf("client assertion kid = %v, want %q", kid, wantKid)
	}
	claims := jwtSegment(t, assertion, 1)
	for name, want := range map[string]string{"iss": clientID, "sub": clientID, "aud": audience} {
		if claims[name] != want {
			t.Fatalf("client assertion %s = %v, want %q", name, claims[name], want)
		}
	}
	verifyES256(t, assertion, key)
}

// wantNoClientAssertion checks that a public client sent no assertion.
func wantNoClientAssertion(t *testing.T, form url.Values) {
	t.Helper()
	if form.Has("client_assertion") || form.Has("client_assertion_type") {
		t.Fatalf("a public client sent a client assertion: %v", form)
	}
}

// newConfidentialFixture returns a fixture whose client signs every token
// request with a private_key_jwt assertion.
func newConfidentialFixture(t *testing.T) (*fixture, *ecdsa.PrivateKey) {
	t.Helper()
	f := newFixture(t)
	key := testClientKey(t)
	f.cli.Config = ClientConfig{PublicURL: testPublicClientURL, ClientKey: key}
	return f, key
}

func TestStartExchangeRefreshSendClientAssertion(t *testing.T) {
	f, key := newConfidentialFixture(t)
	clientID := testClientIDPublic

	result := f.start(t, testDID)
	if result.ClientID != clientID {
		t.Fatalf("client id = %q, want %q", result.ClientID, clientID)
	}
	calls := f.parCalls()
	if len(calls) != 1 {
		t.Fatalf("PAR calls = %d, want 1", len(calls))
	}
	wantClientAssertion(t, calls[0].form, f.authServer(), clientID, key)

	if _, err := f.cli.Exchange(context.Background(), CallbackInput{
		Code:  "code-1",
		State: result.State,
		Iss:   f.authServer(),
	}, result.storedState()); err != nil {
		t.Fatalf("Exchange: %v", err)
	}
	tokenCalls := f.tokenCalls()
	if len(tokenCalls) != 1 {
		t.Fatalf("token calls = %d, want 1", len(tokenCalls))
	}
	wantClientAssertion(t, tokenCalls[0].form, f.authServer(), clientID, key)

	if _, err := f.cli.Refresh(context.Background(), testDID, f.authServer(), clientID, "refresh-0", result.DPoPKey, ""); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	tokenCalls = f.tokenCalls()
	if len(tokenCalls) != 2 {
		t.Fatalf("token calls = %d, want 2", len(tokenCalls))
	}
	wantClientAssertion(t, tokenCalls[1].form, f.authServer(), clientID, key)
}

func TestPublicClientSendsNoAssertion(t *testing.T) {
	f := newFixture(t)
	result := f.start(t, testDID)
	if calls := f.parCalls(); len(calls) != 1 {
		t.Fatalf("PAR calls = %d, want 1", len(calls))
	} else {
		wantNoClientAssertion(t, calls[0].form)
	}

	if _, err := f.cli.Exchange(context.Background(), CallbackInput{
		Code:  "code-1",
		State: result.State,
		Iss:   f.authServer(),
	}, result.storedState()); err != nil {
		t.Fatalf("Exchange: %v", err)
	}
	calls := f.tokenCalls()
	if len(calls) != 1 {
		t.Fatalf("token calls = %d, want 1", len(calls))
	}
	wantNoClientAssertion(t, calls[0].form)
}

// TestNonceRetryMintsFreshAssertion covers the DPoP nonce retry: the second
// attempt must carry a new client assertion, because the server rejects a
// reused jti.
func TestNonceRetryMintsFreshAssertion(t *testing.T) {
	f, key := newConfidentialFixture(t)
	var attempts atomic.Int64
	f.setTokenHandler(func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) == 1 {
			w.Header().Set("DPoP-Nonce", "fresh-nonce")
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "use_dpop_nonce"})
			return
		}
		defaultTokenHandler(w, r)
	})

	tokens, err := f.cli.Refresh(context.Background(), testDID, f.authServer(), testClientIDPublic, "refresh-0", key, "")
	if err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if tokens.DPoPNonce != "fresh-nonce" {
		t.Fatalf("DPoP nonce = %q, want fresh-nonce", tokens.DPoPNonce)
	}

	calls := f.tokenCalls()
	if len(calls) != 2 {
		t.Fatalf("token calls = %d, want 2", len(calls))
	}
	for _, recorded := range calls {
		wantClientAssertion(t, recorded.form, f.authServer(), testClientIDPublic, key)
	}
	first := calls[0].form.Get("client_assertion")
	second := calls[1].form.Get("client_assertion")
	if first == second {
		t.Fatal("the nonce retry reused the client assertion, want a fresh jti")
	}
	if jtiFirst, jtiSecond := jwtSegment(t, first, 1)["jti"], jwtSegment(t, second, 1)["jti"]; jtiFirst == jtiSecond {
		t.Fatalf("both attempts carry jti %v", jtiFirst)
	}
}

const clientAssertionType = "urn:ietf:params:oauth:client-assertion-type:jwt-bearer"

func jwtSegment(t *testing.T, token string, index int) map[string]any {
	t.Helper()
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("token has %d segments, want 3: %q", len(parts), token)
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[index])
	if err != nil {
		t.Fatalf("decode segment %d: %v", index, err)
	}
	decoded := map[string]any{}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("decode segment %d JSON: %v", index, err)
	}
	return decoded
}

func jwtHeader(t *testing.T, token string) map[string]any {
	t.Helper()
	return jwtSegment(t, token, 0)
}

func verifyES256(t *testing.T, token string, key *ecdsa.PrivateKey) {
	t.Helper()
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("token has %d segments, want 3", len(parts))
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		t.Fatalf("decode signature: %v", err)
	}
	if len(signature) != 64 {
		t.Fatalf("signature is %d bytes, want 64", len(signature))
	}
	r := new(big.Int).SetBytes(signature[:32])
	s := new(big.Int).SetBytes(signature[32:])
	if s.Cmp(new(big.Int).Rsh(elliptic.P256().Params().N, 1)) > 0 {
		t.Fatal("signature is not low-S")
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if !ecdsa.Verify(&key.PublicKey, digest[:], r, s) {
		t.Fatal("token signature does not verify against the client key")
	}
}

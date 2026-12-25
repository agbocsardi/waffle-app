//go:build snowglobe

// Live proof that the native sign-in path in this package works against a
// local AT Protocol test network ("Snowglobe"): the real public mobile API, the
// real @atproto/oauth-provider, and no browser.
//
// The run needs the test network's HTTP proxy and CA, and the accounts of two
// users on different PDSes. Nothing here prints a password or a token.

package mobile

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"tangled.org/agbocsardi.com/sippy/core/atproto/dpop"
	"tangled.org/agbocsardi.com/sippy/core/atproto/transport"
)

const (
	snowglobeAndroidClientID = "https://agbocsardi.github.io/waffle/oauth/android/client-metadata.json"
	snowglobeAndroidRedirect = "https://agbocsardi.github.io/waffle/oauth/android/callback"

	defaultSnowglobePLCURL = "https://plc.waffle.local.snowglobe.at"
	defaultSnowglobePDSA   = "https://pds-a.waffle.local.snowglobe.at"
	defaultSnowglobePDSB   = "https://pds-b.waffle.local.snowglobe.at"

	// snowglobeUserAgent is an ordinary browser string: the PDS's login UI
	// endpoints reject requests that do not look like the app's own fetches.
	snowglobeUserAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 " +
		"(KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"

	// snowglobeAPIPath is the JSON API behind the provider's JavaScript UI.
	snowglobeAPIPath = "/@atproto/oauth-provider/~api"
)

func requireSnowglobeEnv(t *testing.T, key string) string {
	t.Helper()
	value := strings.TrimSpace(os.Getenv(key))
	if value == "" {
		t.Fatalf("required env var %s is unset (WAFFLE_SNOWGLOBE_PROXY is set, so the live test must not silently skip)", key)
	}
	return value
}

func snowglobeEnvOr(key, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return fallback
}

func TestSnowglobeNativeSignIn(t *testing.T) {
	proxyURL := strings.TrimSpace(os.Getenv("WAFFLE_SNOWGLOBE_PROXY"))
	if proxyURL == "" {
		t.Skip("WAFFLE_SNOWGLOBE_PROXY not set; skipping live Snowglobe sign-in test")
	}

	caFile := requireSnowglobeEnv(t, "WAFFLE_SNOWGLOBE_CA")
	caPEM, err := os.ReadFile(caFile)
	if err != nil {
		t.Fatalf("read WAFFLE_SNOWGLOBE_CA: %v", err)
	}
	aliceID := requireSnowglobeEnv(t, "WAFFLE_SNOWGLOBE_ALICE_IDENTIFIER")
	alicePassword := requireSnowglobeEnv(t, "WAFFLE_SNOWGLOBE_ALICE_PASSWORD")
	bobID := requireSnowglobeEnv(t, "WAFFLE_SNOWGLOBE_BOB_IDENTIFIER")
	bobPassword := requireSnowglobeEnv(t, "WAFFLE_SNOWGLOBE_BOB_PASSWORD")
	plcURL := snowglobeEnvOr("WAFFLE_PLC_URL", defaultSnowglobePLCURL)
	pdsA := snowglobeEnvOr("WAFFLE_SNOWGLOBE_PDS_A", defaultSnowglobePDSA)
	pdsB := snowglobeEnvOr("WAFFLE_SNOWGLOBE_PDS_B", defaultSnowglobePDSB)

	// The whole point of the hook: the apps' own entry point, pointed at the
	// test network, with nothing else about the client changed.
	if err := SetDevNetwork(proxyURL, caPEM, plcURL); err != nil {
		t.Fatalf("SetDevNetwork: %v", err)
	}
	t.Cleanup(func() { _ = SetDevNetwork("", nil, "") })

	oauthClient, err := NewOAuthClient(snowglobeAndroidClientID, snowglobeAndroidRedirect)
	if err != nil {
		t.Fatalf("NewOAuthClient: %v", err)
	}
	// The test signs requests to the PDS itself, so it builds the same transport
	// the core uses (a CA file is all this test needs).
	httpClient, err := transport.NewClient(transport.Options{ProxyURL: proxyURL, CAFile: caFile})
	if err != nil {
		t.Fatalf("transport.NewClient: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	// 1. Alice signs in on pds-a through the public mobile API.
	aliceSigner := newPlatformSigner(t)
	aliceStart, err := oauthClient.StartLogin(aliceID, aliceSigner)
	if err != nil {
		t.Fatalf("StartLogin(%s): %v", aliceID, err)
	}
	t.Logf("alice: authorize URL prepared (state %d chars)", len(aliceStart.State))

	callback := newSnowglobeLogin(t, httpClient).run(ctx, aliceStart.AuthorizeURL, aliceID, alicePassword)
	aliceSession, err := oauthClient.CompleteLogin(callback, aliceStart.StoredState, aliceSigner)
	if err != nil {
		t.Fatalf("CompleteLogin: %v", err)
	}
	t.Logf("alice: session for %s at %s, scope %q", aliceSession.DID, aliceSession.PDSURL, aliceSession.Scope)

	if want := storedExpectedDID(t, aliceStart.StoredState); aliceSession.DID != want {
		t.Fatalf("session DID = %q, want the DID the login resolved (%q)", aliceSession.DID, want)
	}
	if want := strings.TrimSpace(os.Getenv("WAFFLE_SNOWGLOBE_ALICE_DID")); want != "" && aliceSession.DID != want {
		t.Fatalf("session DID = %q, want WAFFLE_SNOWGLOBE_ALICE_DID %q", aliceSession.DID, want)
	}
	if aliceSession.PDSURL != pdsA {
		t.Fatalf("session PDS = %q, want %q", aliceSession.PDSURL, pdsA)
	}
	if aliceSession.Issuer != pdsA {
		t.Fatalf("session issuer = %q, want %q", aliceSession.Issuer, pdsA)
	}
	if !containsScope(aliceSession.Scope, "atproto") {
		t.Fatalf("session scope %q does not contain atproto", aliceSession.Scope)
	}
	if aliceSession.AccessToken == "" || aliceSession.RefreshToken == "" {
		t.Fatal("session carries no tokens")
	}

	// 2. The access token is DPoP-bound: one authenticated XRPC call proves it.
	whoIsIt := getSessionOverDPoP(t, ctx, httpClient, aliceSigner, aliceSession)
	if whoIsIt != aliceSession.DID {
		t.Fatalf("getSession returned %q, want %q", whoIsIt, aliceSession.DID)
	}
	t.Logf("alice: DPoP-bound getSession succeeded")

	// 3. Refresh rotates both tokens.
	refreshed, err := oauthClient.Refresh(aliceSession, aliceSigner)
	if err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if refreshed.DID != aliceSession.DID || refreshed.PDSURL != aliceSession.PDSURL {
		t.Fatalf("refreshed session moved to %q at %q", refreshed.DID, refreshed.PDSURL)
	}
	if refreshed.RefreshToken == aliceSession.RefreshToken {
		t.Fatal("refresh token did not rotate")
	}
	if refreshed.AccessToken == aliceSession.AccessToken {
		t.Fatal("access token did not rotate")
	}
	t.Logf("alice: refresh rotated the tokens")

	// 4. Refresh tokens are single use: the consumed one must be refused, and
	// the app must be told to sign in again rather than retry.
	if _, err := oauthClient.Refresh(aliceSession, aliceSigner); err == nil {
		t.Fatal("refreshing with the consumed refresh token succeeded, want a rejection")
	} else if !IsReauthRequired(err) {
		t.Fatalf("stale refresh error is not IsReauthRequired: %v", err)
	} else {
		t.Logf("alice: replaying the consumed refresh token is a reauth: %v", err)
	}

	// 5. A second account on another PDS, cross-PDS through the same client.
	bobSigner := newPlatformSigner(t)
	bobStart, err := oauthClient.StartLogin(bobID, bobSigner)
	if err != nil {
		t.Fatalf("StartLogin(%s): %v", bobID, err)
	}
	bobCallback := newSnowglobeLogin(t, httpClient).run(ctx, bobStart.AuthorizeURL, bobID, bobPassword)
	bobSession, err := oauthClient.CompleteLogin(bobCallback, bobStart.StoredState, bobSigner)
	if err != nil {
		t.Fatalf("bob CompleteLogin: %v", err)
	}
	if want := storedExpectedDID(t, bobStart.StoredState); bobSession.DID != want {
		t.Fatalf("bob session DID = %q, want %q", bobSession.DID, want)
	}
	if bobSession.DID == aliceSession.DID {
		t.Fatal("bob and alice are the same account")
	}
	if bobSession.PDSURL != pdsB {
		t.Fatalf("bob session PDS = %q, want %q (cross-PDS login)", bobSession.PDSURL, pdsB)
	}
	if !containsScope(bobSession.Scope, "atproto") {
		t.Fatalf("bob session scope %q does not contain atproto", bobSession.Scope)
	}
	t.Logf("bob: session for %s at %s (cross-PDS)", bobSession.DID, bobSession.PDSURL)
}

// storedExpectedDID reads the DID the login resolved, from the blob the app
// persists between StartLogin and CompleteLogin.
func storedExpectedDID(t *testing.T, stored []byte) string {
	t.Helper()
	var state struct {
		ExpectedDID string `json:"expected_did"`
	}
	if err := json.Unmarshal(stored, &state); err != nil {
		t.Fatalf("decode stored login state: %v", err)
	}
	if state.ExpectedDID == "" {
		t.Fatal("stored login state carries no expected DID")
	}
	return state.ExpectedDID
}

func containsScope(scope, want string) bool {
	for _, token := range strings.Fields(scope) {
		if token == want {
			return true
		}
	}
	return false
}

// getSessionOverDPoP calls com.atproto.server.getSession with the session's
// access token and a DPoP proof from the same key, retrying once on a nonce
// challenge, and returns the DID the PDS answers with.
func getSessionOverDPoP(t *testing.T, ctx context.Context, httpClient *http.Client, signer DPoPSigner, session *Session) string {
	t.Helper()

	adapter, err := newSignerAdapter(signer)
	if err != nil {
		t.Fatalf("newSignerAdapter: %v", err)
	}
	prover, err := dpop.NewProverWithSigner(adapter)
	if err != nil {
		t.Fatalf("NewProverWithSigner: %v", err)
	}
	prover.SetNonce(session.Issuer, session.DPoPNonce)

	endpoint := session.PDSURL + "/xrpc/com.atproto.server.getSession"
	for attempt := 0; ; attempt++ {
		proof, err := prover.Proof(http.MethodGet, endpoint, prover.Nonce(session.Issuer), session.AccessToken)
		if err != nil {
			t.Fatalf("sign DPoP proof: %v", err)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			t.Fatalf("build getSession request: %v", err)
		}
		req.Header.Set("Authorization", "DPoP "+session.AccessToken)
		req.Header.Set("DPoP", proof)
		req.Header.Set("Accept", "application/json")

		resp, err := httpClient.Do(req)
		if err != nil {
			t.Fatalf("getSession: %v", err)
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		resp.Body.Close()
		if readErr != nil {
			t.Fatalf("read getSession response: %v", readErr)
		}

		nonce, ok, err := dpop.ExtractNonce(resp.Header)
		if err != nil {
			t.Fatalf("read DPoP nonce: %v", err)
		}
		if ok {
			prover.SetNonce(session.Issuer, nonce)
		}
		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 && ok {
			continue
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("getSession: status %d (body redacted, %d bytes)", resp.StatusCode, len(body))
		}
		var out struct {
			DID string `json:"did"`
		}
		if err := json.Unmarshal(body, &out); err != nil {
			t.Fatalf("decode getSession: %v", err)
		}
		if out.DID == "" {
			t.Fatal("getSession returned no did")
		}
		return out.DID
	}
}

// --- driving the provider's interactive login without a browser ------------

// snowglobeLogin signs in and consents the way the authorization server's own
// single-page app does: the authorize URL renders that app, which then posts to
// the JSON API under snowglobeAPIPath with the CSRF cookie it was given, and
// finally navigates to the redirect the server hands back.
type snowglobeLogin struct {
	t    *testing.T
	http *http.Client
	// authorizeURL is the page the login started from; the provider checks it
	// as the referrer of later same-origin navigations.
	authorizeURL string
	// redirectURI is the callback the client registered; the consent redirect
	// must target it.
	redirectURI string
}

func newSnowglobeLogin(t *testing.T, httpClient *http.Client) *snowglobeLogin {
	return newSnowglobeLoginForRedirect(t, httpClient, snowglobeAndroidRedirect)
}

func newSnowglobeLoginForRedirect(t *testing.T, httpClient *http.Client, redirectURI string) *snowglobeLogin {
	t.Helper()
	// One cookie jar per attempt: each sign-in must look like a fresh browser,
	// exactly as a first sign-in on a device does.
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("cookie jar: %v", err)
	}
	return &snowglobeLogin{t: t, redirectURI: redirectURI, http: &http.Client{
		Transport: httpClient.Transport,
		Jar:       jar,
		// Never follow the redirect to the app's callback URL: in production the
		// OS hands that URL to the app, so the test only reads it.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// run performs the full interactive step and returns the callback URL the
// authorization server redirected to.
func (l *snowglobeLogin) run(ctx context.Context, authorizeURL, identifier, password string) string {
	l.t.Helper()

	l.authorizeURL = authorizeURL
	scope, callbackURL := l.authorize(ctx, authorizeURL)
	if callbackURL != "" {
		return callbackURL
	}

	did, ephemeralToken := l.signIn(ctx, authorizeURL, identifier, password)
	redirectURL := l.consent(ctx, authorizeURL, did, scope, ephemeralToken)
	return l.follow(ctx, redirectURL)
}

// authorize opens the authorize URL and returns the requested scope, or the
// callback URL directly when the server already had a session and redirected.
func (l *snowglobeLogin) authorize(ctx context.Context, authorizeURL string) (scope, callbackURL string) {
	l.t.Helper()

	req := l.newRequest(ctx, http.MethodGet, authorizeURL, nil)
	navigationHeaders(req)
	resp, body := l.do(req, "authorize page")
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		location := resp.Header.Get("Location")
		if location == "" {
			l.t.Fatalf("authorize page redirected with status %d and no Location", resp.StatusCode)
		}
		return "", location
	}
	if resp.StatusCode != http.StatusOK {
		l.t.Fatalf("authorize page: status %d", resp.StatusCode)
	}

	data := parseAuthorizeData(l.t, body)
	if data.RequestURI == "" {
		l.t.Fatal("authorize page carries no requestUri")
	}
	return data.Scope, ""
}

// signIn posts credentials to the provider's sign-in endpoint and returns the
// account DID and the ephemeral token that authenticates the following calls.
func (l *snowglobeLogin) signIn(ctx context.Context, authorizeURL, identifier, password string) (did, ephemeralToken string) {
	l.t.Helper()

	payload := map[string]any{
		"username": identifier,
		"password": password,
		"remember": false,
		"locale":   "en-US",
	}
	var out struct {
		Account struct {
			DID    string `json:"did"`
			Handle string `json:"handle"`
		} `json:"account"`
		EphemeralToken string `json:"ephemeralToken"`
	}
	l.postJSON(ctx, authorizeURL, snowglobeAPIPath+"/sign-in", payload, "", &out, "sign-in")

	if out.Account.DID == "" || out.EphemeralToken == "" {
		l.t.Fatal("sign-in answered without an account DID or an ephemeral token")
	}
	l.t.Logf("login: authenticated %s", out.Account.Handle)
	return out.Account.DID, out.EphemeralToken
}

// consent approves the request for the signed-in account and returns the URL
// the browser is meant to navigate to next.
func (l *snowglobeLogin) consent(ctx context.Context, authorizeURL, did, scope, ephemeralToken string) string {
	l.t.Helper()

	var out struct {
		URL string `json:"url"`
	}
	l.postJSON(ctx, authorizeURL, snowglobeAPIPath+"/consent", map[string]any{"did": did, "scope": scope}, ephemeralToken, &out, "consent")
	if out.URL == "" {
		l.t.Fatal("consent answered with no redirect URL")
	}
	return out.URL
}

// follow reads the redirect to the app's callback URL. The URL is the login's
// credential (it carries the authorization code), so failures report only its
// shape.
func (l *snowglobeLogin) follow(ctx context.Context, redirectURL string) string {
	l.t.Helper()

	req := l.newRequest(ctx, http.MethodGet, redirectURL, nil)
	navigationHeaders(req)
	// The provider wants a same-origin navigation: the page's own script is the
	// referrer, and the request is not a fresh top-level load.
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("Referer", l.authorizeURL)
	resp, body := l.do(req, "consent redirect")
	if resp.StatusCode < 300 || resp.StatusCode >= 400 {
		l.t.Fatalf("consent redirect: status %d, want the callback redirect (%d bytes of body)", resp.StatusCode, len(body))
	}
	callbackURL := resp.Header.Get("Location")
	if callbackURL == "" {
		l.t.Fatalf("consent redirect answered %d with no Location", resp.StatusCode)
	}
	parsed, err := url.Parse(callbackURL)
	if err != nil {
		l.t.Fatalf("parse callback URL: %v", err)
	}
	if !strings.HasPrefix(callbackURL, l.redirectURI+"?") {
		l.t.Fatalf("callback does not target the registered redirect: %s", parsed.Host+parsed.Path)
	}
	if parsed.Query().Get("code") == "" || parsed.Query().Get("state") == "" {
		l.t.Fatalf("callback carries no code or state (error %q)", parsed.Query().Get("error"))
	}
	return callbackURL
}

// postJSON posts to the provider's API with the headers its own JS app sends.
func (l *snowglobeLogin) postJSON(ctx context.Context, authorizeURL, path string, payload map[string]any, bearer string, out any, label string) {
	l.t.Helper()

	origin, err := url.Parse(authorizeURL)
	if err != nil {
		l.t.Fatalf("parse authorize URL: %v", err)
	}
	endpoint := &url.URL{Scheme: origin.Scheme, Host: origin.Host, Path: path}

	raw, err := json.Marshal(payload)
	if err != nil {
		l.t.Fatalf("marshal %s payload: %v", label, err)
	}
	req := l.newRequest(ctx, http.MethodPost, endpoint.String(), bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("Sec-Fetch-Mode", "same-origin")
	req.Header.Set("Sec-Fetch-Dest", "empty")
	req.Header.Set("Referer", authorizeURL)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if token := l.csrfToken(endpoint); token != "" {
		req.Header.Set("x-csrf-token", token)
	}

	resp, body := l.do(req, label)
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		// The API's errors carry an OAuth error name and description, never
		// credentials; report those and nothing else.
		var failure struct {
			Error       string `json:"error"`
			Description string `json:"error_description"`
		}
		_ = json.Unmarshal(body, &failure)
		l.t.Fatalf("%s: status %d (%s: %s)", label, resp.StatusCode, failure.Error, failure.Description)
	}
	if err := json.Unmarshal(body, out); err != nil {
		l.t.Fatalf("decode %s response: %v", label, err)
	}
}

// csrfToken is the token the authorize page's cookie jar handed out, returned as
// the header the API expects.
func (l *snowglobeLogin) csrfToken(endpoint *url.URL) string {
	for _, cookie := range l.http.Jar.Cookies(endpoint) {
		if cookie.Name == "csrf-token" {
			return cookie.Value
		}
	}
	return ""
}

func (l *snowglobeLogin) newRequest(ctx context.Context, method, target string, body io.Reader) *http.Request {
	l.t.Helper()
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		l.t.Fatalf("build %s request: %v", method, err)
	}
	return req
}

func (l *snowglobeLogin) do(req *http.Request, label string) (*http.Response, []byte) {
	l.t.Helper()
	resp, err := l.http.Do(req)
	if err != nil {
		l.t.Fatalf("%s: %v", label, err)
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	if readErr != nil {
		l.t.Fatalf("read %s response: %v", label, readErr)
	}
	return resp, body
}

// navigationHeaders make a request look like a browser opening a page: the
// provider rejects a navigation that does not announce itself as one.
func navigationHeaders(req *http.Request) {
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	req.Header.Set("Sec-Fetch-Site", "none")
	req.Header.Set("Sec-Fetch-Mode", "navigate")
	req.Header.Set("Sec-Fetch-Dest", "document")
	req.Header.Set("Sec-Fetch-User", "?1")
	req.Header.Set("User-Agent", snowglobeUserAgent)
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
}

// authorizeData is the state the authorize page hands its JavaScript app.
type authorizeData struct {
	RequestURI string `json:"requestUri"`
	Scope      string `json:"scope"`
	DID        string `json:"did"`
}

var authorizeDataRe = regexp.MustCompile(`window\["(__[A-Za-z]+)"\]=JSON\.parse\((".*?")\);`)
var errorDataRe = regexp.MustCompile(`window\["__errorData"\]`)

// parseAuthorizeData extracts window["__authorizeData"] from the authorize page.
func parseAuthorizeData(t *testing.T, body []byte) authorizeData {
	t.Helper()

	for _, match := range authorizeDataRe.FindAllSubmatch(body, -1) {
		if string(match[1]) != "__authorizeData" {
			continue
		}
		var encoded string
		if err := json.Unmarshal(match[2], &encoded); err != nil {
			t.Fatalf("decode authorize data string: %v", err)
		}
		var data authorizeData
		if err := json.Unmarshal([]byte(encoded), &data); err != nil {
			t.Fatalf("decode authorize data: %v", err)
		}
		return data
	}
	if errorDataRe.Match(body) {
		t.Fatalf("authorize page answered an error page (%d bytes); the OAuth request was rejected before login", len(body))
	}
	t.Fatalf("authorize page carries no __authorizeData (%d bytes)", len(body))
	return authorizeData{}
}

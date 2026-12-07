package oauth

import (
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/agbocsardi/waffle-app/core/atproto/dpop"
)

const (
	// maxTokenResponseBytes bounds a PAR or token response body.
	maxTokenResponseBytes = 64 << 10

	// randomBytes is the entropy behind state and PKCE verifiers. 32 bytes
	// base64url-encodes to 43 characters, the PKCE minimum.
	randomBytes = 32

	errNameInvalidGrant = "invalid_grant"
	// errNameInvalidClient marks a rejected client authentication, which says
	// nothing about the grant itself.
	errNameInvalidClient = "invalid_client"
	errNameDPoPNonce     = "use_dpop_nonce"
)

var b64 = base64.RawURLEncoding

// StartResult is a prepared authorization request: everything the caller must
// store until the callback arrives, plus the URL to send the user to.
type StartResult struct {
	AuthorizeURL string
	State        string
	PKCEVerifier string
	ClientID     string
	Issuer       string
	ExpectedDID  string
	PDSURL       string
	RedirectURI  string
	DPoPNonce    string
	DPoPKey      *ecdsa.PrivateKey
}

// CallbackInput is what the authorization server handed back to the redirect
// URI.
type CallbackInput struct {
	Code  string
	State string
	Iss   string
}

// StoredState is the per-login state kept between Start and Exchange.
type StoredState struct {
	ClientID     string
	Issuer       string
	ExpectedDID  string
	PDSURL       string
	RedirectURI  string
	PKCEVerifier string
	DPoPNonce    string
	DPoPKey      *ecdsa.PrivateKey
}

// TokenSet is a DPoP-bound authorized session.
type TokenSet struct {
	DID          string
	PDSURL       string
	Issuer       string
	Scope        string
	AccessToken  string
	RefreshToken string
	ExpiresAt    time.Time
	DPoPKey      *ecdsa.PrivateKey
	DPoPNonce    string
}

// parResponse is the pushed authorization request response.
type parResponse struct {
	RequestURI string `json:"request_uri"`
	ExpiresIn  int64  `json:"expires_in"`
}

// tokenResponse is the authorization server token response.
type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int64  `json:"expires_in"`
	RefreshToken string `json:"refresh_token"`
	Scope        string `json:"scope"`
	Sub          string `json:"sub"`
}

// Start resolves input, pushes an authorization request, and returns the URL
// to open. Nothing is exchanged until the callback arrives.
func (c *Client) Start(ctx context.Context, input string) (StartResult, error) {
	if err := c.validate(); err != nil {
		return StartResult{}, err
	}
	target, err := c.ResolveInput(ctx, input)
	if err != nil {
		return StartResult{}, err
	}
	clientID, redirectURI, err := c.Config.endpoints()
	if err != nil {
		return StartResult{}, err
	}

	state, err := randomToken()
	if err != nil {
		return StartResult{}, err
	}
	verifier, err := randomToken()
	if err != nil {
		return StartResult{}, err
	}
	key, err := dpop.GenerateKey()
	if err != nil {
		return StartResult{}, fmt.Errorf("oauth: generate DPoP key: %w", err)
	}
	prover, err := dpop.NewProver(key)
	if err != nil {
		return StartResult{}, fmt.Errorf("oauth: create DPoP prover: %w", err)
	}

	form := url.Values{
		"client_id":             {clientID},
		"redirect_uri":          {redirectURI},
		"response_type":         {"code"},
		"scope":                 {c.Config.scope()},
		"state":                 {state},
		"code_challenge":        {codeChallenge(verifier)},
		"code_challenge_method": {"S256"},
	}
	if target.LoginHint != "" {
		form.Set("login_hint", target.LoginHint)
	}

	status, body, err := c.postDPoP(ctx, target.Server.Issuer, target.Server.PAREndpoint, form, prover)
	if err != nil {
		return StartResult{}, err
	}
	if status != http.StatusCreated && status != http.StatusOK {
		return StartResult{}, fmt.Errorf("oauth: pushed authorization request failed with status %d (%s)", status, errorName(body))
	}

	var par parResponse
	if err := json.Unmarshal(body, &par); err != nil {
		return StartResult{}, fmt.Errorf("oauth: decode pushed authorization request: %w", err)
	}
	if !validRequestURI(par.RequestURI) {
		return StartResult{}, fmt.Errorf("oauth: pushed authorization request returned an unusable request_uri: %w", ErrInvalidInput)
	}

	authURL, err := url.Parse(target.Server.AuthorizationEndpoint)
	if err != nil {
		return StartResult{}, fmt.Errorf("oauth: parse authorization endpoint: %w", err)
	}
	q := authURL.Query()
	q.Set("client_id", clientID)
	q.Set("request_uri", par.RequestURI)
	authURL.RawQuery = q.Encode()
	authorizeURL := authURL.String()

	return StartResult{
		AuthorizeURL: authorizeURL,
		State:        state,
		PKCEVerifier: verifier,
		ClientID:     clientID,
		Issuer:       target.Server.Issuer,
		ExpectedDID:  target.ExpectedDID,
		PDSURL:       target.PDSURL,
		RedirectURI:  redirectURI,
		DPoPNonce:    prover.Nonce(target.Server.Issuer),
		DPoPKey:      key,
	}, nil
}

// Exchange turns an authorization code into a DPoP-bound token set.
//
// The callback's iss must equal the issuer recorded at Start; the issuer is
// then rediscovered from scratch and the token subject is resolved again to
// prove that issuer still fronts that account's PDS.
//
// Comparing cb.State with the value Start returned is the caller's job:
// StoredState carries no state because the state binds the callback to a
// browser session, which only the caller knows about.
func (c *Client) Exchange(ctx context.Context, cb CallbackInput, st StoredState) (TokenSet, error) {
	if err := c.validate(); err != nil {
		return TokenSet{}, err
	}
	if err := validateStoredState(st); err != nil {
		return TokenSet{}, err
	}
	if strings.TrimSpace(cb.Code) == "" || strings.TrimSpace(cb.State) == "" {
		return TokenSet{}, fmt.Errorf("oauth: callback code and state are required: %w", ErrInvalidInput)
	}
	if cb.Iss != st.Issuer {
		return TokenSet{}, fmt.Errorf("oauth: callback issuer %q does not match the stored issuer %q: %w", cb.Iss, st.Issuer, ErrMixUp)
	}

	server, err := c.FetchAuthServer(ctx, st.Issuer)
	if err != nil {
		return TokenSet{}, err
	}
	prover, err := dpop.NewProver(st.DPoPKey)
	if err != nil {
		return TokenSet{}, fmt.Errorf("oauth: create DPoP prover: %w", err)
	}
	prover.SetNonce(server.Issuer, st.DPoPNonce)

	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {cb.Code},
		"redirect_uri":  {st.RedirectURI},
		"client_id":     {st.ClientID},
		"code_verifier": {st.PKCEVerifier},
	}

	status, body, err := c.postDPoP(ctx, server.Issuer, server.TokenEndpoint, form, prover)
	if err != nil {
		return TokenSet{}, err
	}
	if status != http.StatusOK {
		return TokenSet{}, fmt.Errorf("oauth: token exchange failed with status %d (%s)", status, errorName(body))
	}

	tokens, err := decodeTokenResponse(body)
	if err != nil {
		return TokenSet{}, err
	}
	if err := tokens.check(); err != nil {
		return TokenSet{}, err
	}
	if st.ExpectedDID != "" && tokens.Sub != st.ExpectedDID {
		return TokenSet{}, fmt.Errorf("oauth: authorized account %q is not the expected account %q: %w", tokens.Sub, st.ExpectedDID, ErrMixUp)
	}
	scope, err := grantedScope(tokens.Scope, c.Config.scope())
	if err != nil {
		return TokenSet{}, err
	}

	pds, err := c.verifySubject(ctx, tokens.Sub, server.Issuer)
	if err != nil {
		return TokenSet{}, err
	}
	if st.PDSURL != "" && !sameOrigin(st.PDSURL, pds) {
		return TokenSet{}, fmt.Errorf("oauth: account %q is no longer hosted at %s but at %s: %w", tokens.Sub, st.PDSURL, pds, ErrMixUp)
	}

	return TokenSet{
		DID:          tokens.Sub,
		PDSURL:       pds,
		Issuer:       server.Issuer,
		Scope:        scope,
		AccessToken:  tokens.AccessToken,
		RefreshToken: tokens.RefreshToken,
		ExpiresAt:    expiresAt(tokens.ExpiresIn),
		DPoPKey:      st.DPoPKey,
		DPoPNonce:    prover.Nonce(server.Issuer),
	}, nil
}

// decodeTokenResponse decodes a token response body.
func decodeTokenResponse(body []byte) (tokenResponse, error) {
	var tokens tokenResponse
	if err := json.Unmarshal(body, &tokens); err != nil {
		return tokenResponse{}, fmt.Errorf("oauth: decode token response: %w", err)
	}
	return tokens, nil
}

// check validates the parts every token response must carry.
func (t tokenResponse) check() error {
	if !strings.EqualFold(strings.TrimSpace(t.TokenType), "DPoP") {
		return fmt.Errorf("oauth: token_type %q is not DPoP", t.TokenType)
	}
	if strings.TrimSpace(t.AccessToken) == "" {
		return fmt.Errorf("oauth: token response is missing access_token")
	}
	if strings.TrimSpace(t.RefreshToken) == "" {
		return fmt.Errorf("oauth: token response is missing refresh_token")
	}
	if !validDID(t.Sub) {
		return fmt.Errorf("oauth: token subject %q is not a DID", t.Sub)
	}
	return nil
}

// grantedScope reconciles the granted scope with the requested one. An empty
// grant means the server accepted the request unchanged (RFC 6749 §5.1).
func grantedScope(granted, requested string) (string, error) {
	scope := strings.TrimSpace(granted)
	effective := requested
	if scope != "" {
		effective = scope
	}

	have := scopeSet(effective)
	if !have["atproto"] {
		return "", fmt.Errorf("oauth: granted scope %q is missing atproto", effective)
	}
	for token := range scopeSet(requested) {
		if !have[token] {
			return "", fmt.Errorf("oauth: granted scope %q is missing %q", effective, token)
		}
	}
	return effective, nil
}

// scopeSet splits a space-delimited OAuth scope into a set.
func scopeSet(scope string) map[string]bool {
	set := make(map[string]bool)
	for _, token := range strings.Fields(scope) {
		set[token] = true
	}
	return set
}

// verifySubject proves that issuer still fronts the PDS hosting did, and
// returns that PDS origin.
func (c *Client) verifySubject(ctx context.Context, did, issuer string) (string, error) {
	pds, err := c.resolveDID(ctx, did)
	if err != nil {
		return "", err
	}
	resource, err := c.FetchProtectedResource(ctx, pds)
	if err != nil {
		return "", err
	}
	sole := resource.AuthorizationServers[0]
	if !sameOrigin(sole, issuer) {
		return "", fmt.Errorf("oauth: account %q is hosted at %s, whose authorization server is %s, not %s: %w",
			did, pds, sole, issuer, ErrMixUp)
	}
	return pds, nil
}

// postDPoP POSTs a form to endpoint with a DPoP proof, retrying once when the
// server answers with a nonce challenge. Nonces are recorded on prover for
// issuer. The form is re-encoded on every attempt so a confidential client
// mints a fresh client assertion (a new jti) for each request.
func (c *Client) postDPoP(ctx context.Context, issuer, endpoint string, form url.Values, prover *dpop.Prover) (int, []byte, error) {
	if prover == nil {
		return 0, nil, fmt.Errorf("oauth: DPoP prover is required: %w", ErrInvalidInput)
	}

	for attempt := 0; ; attempt++ {
		if err := c.Config.addClientAuth(form, issuer); err != nil {
			return 0, nil, err
		}
		encoded := form.Encode()

		proof, err := prover.Proof(http.MethodPost, endpoint, prover.Nonce(issuer), "")
		if err != nil {
			return 0, nil, fmt.Errorf("oauth: sign DPoP proof for %s: %w", endpoint, err)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(encoded))
		if err != nil {
			return 0, nil, fmt.Errorf("oauth: build request for %s: %w", endpoint, err)
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Accept", "application/json")
		req.Header.Set("DPoP", proof)

		resp, err := c.doer().Do(req)
		if err != nil {
			return 0, nil, fmt.Errorf("oauth: post to %s: %w", endpoint, err)
		}
		body, readErr := readBounded(resp.Body, maxTokenResponseBytes)
		resp.Body.Close()
		if readErr != nil {
			return 0, nil, fmt.Errorf("oauth: read response from %s: %w", endpoint, readErr)
		}

		nonce, ok, err := dpop.ExtractNonce(resp.Header)
		if err != nil {
			return 0, nil, err
		}
		if ok {
			prover.SetNonce(issuer, nonce)
		}

		wwwAuth := strings.Join(resp.Header.Values("WWW-Authenticate"), ", ")
		if dpop.IsNonceError(resp.StatusCode, wwwAuth, errorName(body)) {
			if attempt == 0 && ok {
				continue
			}
			return 0, nil, dpop.ErrNonceRequired
		}
		return resp.StatusCode, body, nil
	}
}

// errorName extracts the OAuth error code from an error response body.
func errorName(body []byte) string {
	var payload struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return ""
	}
	return strings.TrimSpace(payload.Error)
}

// validateStoredState rejects state that could never complete an exchange.
func validateStoredState(st StoredState) error {
	switch {
	case strings.TrimSpace(st.ClientID) == "":
		return fmt.Errorf("oauth: stored client_id is required: %w", ErrInvalidInput)
	case strings.TrimSpace(st.Issuer) == "":
		return fmt.Errorf("oauth: stored issuer is required: %w", ErrInvalidInput)
	case strings.TrimSpace(st.RedirectURI) == "":
		return fmt.Errorf("oauth: stored redirect_uri is required: %w", ErrInvalidInput)
	case strings.TrimSpace(st.PKCEVerifier) == "":
		return fmt.Errorf("oauth: stored PKCE verifier is required: %w", ErrInvalidInput)
	case st.DPoPKey == nil:
		return fmt.Errorf("oauth: stored DPoP key is required: %w", ErrInvalidInput)
	}
	return nil
}

// randomToken returns randomBytes of entropy base64url-encoded.
func randomToken() (string, error) {
	buf := make([]byte, randomBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("oauth: generate random value: %w", err)
	}
	return b64.EncodeToString(buf), nil
}

// codeChallenge derives the S256 PKCE challenge for verifier.
func codeChallenge(verifier string) string {
	digest := sha256.Sum256([]byte(verifier))
	return b64.EncodeToString(digest[:])
}

// validRequestURI reports whether a pushed request_uri is usable in an
// authorization URL.
func validRequestURI(raw string) bool {
	value := strings.TrimSpace(raw)
	if value == "" || value != raw || strings.ContainsAny(value, " \t\r\n#") {
		return false
	}
	for i := 0; i < len(value); i++ {
		if c := value[i]; c < 0x21 || c == 0x7f {
			return false
		}
	}
	return true
}

// expiresAt converts expires_in into an absolute expiry.
func expiresAt(seconds int64) time.Time {
	if seconds <= 0 {
		return time.Time{}
	}
	return time.Now().Add(time.Duration(seconds) * time.Second)
}

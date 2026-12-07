package mobile

import (
	"context"
	"crypto/ecdh"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/asn1"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/url"
	"strings"
	"time"

	"github.com/agbocsardi/waffle-app/core/atproto/dpop"
	"github.com/agbocsardi/waffle-app/core/atproto/identity"
	"github.com/agbocsardi/waffle-app/core/atproto/oauth"
	"github.com/agbocsardi/waffle-app/core/atproto/transport"
)

const (
	// plcDirectory is the DID directory the identity resolver reads.
	plcDirectory = "https://plc.directory"

	// loginTimeout bounds one sign-in step: discovery, PAR, and the exchange
	// that follows the callback. A hung PDS must not wedge the app's UI.
	loginTimeout = 60 * time.Second
	// refreshTimeout bounds one refresh, which re-discovers the issuer too.
	refreshTimeout = 30 * time.Second

	// coordinateBytes is the width of a P-256 public coordinate.
	coordinateBytes = 32
	// rawSignatureBytes is the width of an r||s ES256 signature.
	rawSignatureBytes = 2 * coordinateBytes
)

// DPoPSigner is a per-login P-256 key whose private scalar stays in the
// platform keystore: the Secure Enclave on iOS, the Android Keystore on
// Android. The core never sees the scalar, so it asks for the public
// coordinates once and for a signature of each proof.
//
// Coordinates are 32-byte big-endian x and y. Sign receives the 32-byte
// SHA-256 digest of the proof's signing input and returns the signature DER
// encoded (a SEQUENCE of two INTEGERs, as SecKeyCreateSignature with
// ecdsaSignatureDigestX962SHA256 and Android's "SHA256withECDSA" produce). The
// core converts DER to the raw r||s form DPoP requires and normalizes it to
// low-S, so a platform that returns the high-S form is fine.
type DPoPSigner interface {
	PublicKeyX() []byte
	PublicKeyY() []byte
	Sign(digest []byte) ([]byte, error)
}

// LoginStart is a prepared sign-in: the URL to open in the system browser, the
// state the callback must repeat, and the opaque state blob the app persists
// until the callback arrives.
type LoginStart struct {
	AuthorizeURL string
	State        string
	// StoredState is the JSON blob CompleteLogin needs. It holds the PKCE
	// verifier, the issuer and the expected DID, never key material.
	StoredState []byte
}

// Session is a DPoP-bound account session, the record the app stores.
//
// There is no Handle field: the core resolves accounts downward (DID to PDS),
// not upward, so the app reads the handle from the account profile it fetches.
type Session struct {
	DID           string
	PDSURL        string
	Issuer        string
	ClientID      string
	Scope         string
	AccessToken   string
	RefreshToken  string
	ExpiresAtUnix int64
	// DPoPNonce is the issuer's last DPoP nonce. Persist it with the session so
	// a fresh process does not have to absorb a nonce challenge.
	DPoPNonce string
}

// OAuthClient runs native OAuth sign-in against users' PDSes. It is a public
// OAuth client that publishes its metadata from static hosting; there is no
// Waffle backend and nothing holds a secret.
type OAuthClient struct {
	clientID    string
	redirectURI string
	oauth       *oauth.Client
}

// NewOAuthClient returns a native public OAuth client. clientID is the https
// URL of the client metadata document the app's (or Waffle's) static host
// serves, and redirectURI is the callback registered there: a custom scheme
// that reverses the clientID hostname, or an https URL on the same origin.
//
// Every request goes through the core's SSRF-guarded, https-only transport and
// every account is resolved through the identity resolver, exactly as the
// retired server wired them.
func NewOAuthClient(clientID, redirectURI string) (*OAuthClient, error) {
	config := oauth.ClientConfig{NativeClientID: clientID, NativeRedirectURI: redirectURI}
	if _, err := config.MetadataDocument(); err != nil {
		return nil, err
	}

	// SetDevNetwork may point both of these at a local test network; unset, they
	// are production defaults.
	opts, plcURL := devNetworkConfig()
	httpClient, err := transport.NewClient(opts)
	if err != nil {
		return nil, fmt.Errorf("mobile: build oauth transport: %w", err)
	}
	resolver, err := identity.NewResolver(httpClient, plcURL)
	if err != nil {
		return nil, fmt.Errorf("mobile: build identity resolver: %w", err)
	}

	return &OAuthClient{
		clientID:    clientID,
		redirectURI: redirectURI,
		oauth: &oauth.Client{
			HTTP:       httpClient,
			ResolveDID: resolver.PDSEndpoint,
			Config:     config,
			// Handle resolution goes to the device's nameservers when the app
			// reported them (SetDNSServers), never to a resolver of our own.
			LookupTXT: lookupTXT,
		},
	}, nil
}

// StartLogin prepares a sign-in for what the user typed: a handle, a DID, or a
// PDS host. It resolves the account, pushes the authorization request with
// PKCE and a DPoP proof signed by signer, and returns the URL to open in the
// system browser.
//
// The app persists LoginStart.StoredState and State until the callback arrives.
// The signer is not stored: the app passes the same key again to CompleteLogin.
func (c *OAuthClient) StartLogin(input string, signer DPoPSigner) (*LoginStart, error) {
	adapter, err := newSignerAdapter(signer)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(context.Background(), loginTimeout)
	defer cancel()

	start, err := c.oauth.StartWithSigner(ctx, input, adapter)
	if err != nil {
		return nil, err
	}
	stored, err := json.Marshal(storedLoginState{
		State:        start.State,
		ClientID:     start.ClientID,
		Issuer:       start.Issuer,
		ExpectedDID:  start.ExpectedDID,
		PDSURL:       start.PDSURL,
		RedirectURI:  start.RedirectURI,
		PKCEVerifier: start.PKCEVerifier,
		DPoPNonce:    start.DPoPNonce,
	})
	if err != nil {
		return nil, fmt.Errorf("mobile: encode stored login state: %w", err)
	}
	return &LoginStart{AuthorizeURL: start.AuthorizeURL, State: start.State, StoredState: stored}, nil
}

// CompleteLogin finishes a sign-in with the URL the authorization server sent
// to the callback. It compares the callback's state with the stored state in
// constant time, exchanges the code, and returns the session to store.
//
// The exchange also re-resolves the authorized account and requires its PDS to
// still name the issuer that started the login, so a token response alone can
// never move the session to another account.
func (c *OAuthClient) CompleteLogin(callbackURL string, storedState []byte, signer DPoPSigner) (*Session, error) {
	adapter, err := newSignerAdapter(signer)
	if err != nil {
		return nil, err
	}
	stored, err := decodeLoginState(storedState)
	if err != nil {
		return nil, err
	}
	if stored.ClientID != c.clientID {
		return nil, fmt.Errorf("mobile: stored login state was started for client %q, not %q: %w", stored.ClientID, c.clientID, oauth.ErrInvalidInput)
	}
	if stored.RedirectURI != c.redirectURI {
		return nil, fmt.Errorf("mobile: stored login state names redirect %q, not %q: %w", stored.RedirectURI, c.redirectURI, oauth.ErrInvalidInput)
	}
	callback, err := parseCallback(callbackURL, c.redirectURI)
	if err != nil {
		return nil, err
	}
	if subtle.ConstantTimeCompare([]byte(callback.State), []byte(stored.State)) != 1 {
		return nil, fmt.Errorf("mobile: callback state does not match the stored state: %w", oauth.ErrMixUp)
	}

	ctx, cancel := context.WithTimeout(context.Background(), loginTimeout)
	defer cancel()

	tokens, err := c.oauth.Exchange(ctx, oauth.CallbackInput{Code: callback.Code, State: callback.State, Iss: callback.Iss}, oauth.StoredState{
		ClientID:     stored.ClientID,
		Issuer:       stored.Issuer,
		ExpectedDID:  stored.ExpectedDID,
		PDSURL:       stored.PDSURL,
		RedirectURI:  stored.RedirectURI,
		PKCEVerifier: stored.PKCEVerifier,
		DPoPNonce:    stored.DPoPNonce,
		DPoPSigner:   adapter,
	})
	if err != nil {
		return nil, err
	}
	return sessionOf(tokens, c.clientID), nil
}

// Refresh rotates the tokens of an existing session. Refresh tokens are
// single-use, so the app must call this behind one lock per session and store
// the result atomically; the old refresh token is dead afterwards.
//
// A refresh the server definitively rejects is ErrReauthRequired, which
// IsReauthRequired reports: sign out and show the sign-in screen. Any other
// error keeps the session; retry with backoff and never drop the tokens on a
// nonce or network complaint.
func (c *OAuthClient) Refresh(session *Session, signer DPoPSigner) (*Session, error) {
	if session == nil {
		return nil, fmt.Errorf("mobile: session is required: %w", oauth.ErrInvalidInput)
	}
	if session.ClientID != c.clientID {
		return nil, fmt.Errorf("mobile: session belongs to client %q, not %q: %w", session.ClientID, c.clientID, oauth.ErrInvalidInput)
	}
	if strings.TrimSpace(session.DID) == "" || strings.TrimSpace(session.Issuer) == "" || strings.TrimSpace(session.RefreshToken) == "" {
		return nil, fmt.Errorf("mobile: session needs a DID, an issuer and a refresh token: %w", oauth.ErrInvalidInput)
	}
	adapter, err := newSignerAdapter(signer)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(context.Background(), refreshTimeout)
	defer cancel()

	tokens, err := c.oauth.RefreshWithSigner(ctx, session.DID, session.Issuer, session.ClientID, session.RefreshToken, adapter, session.DPoPNonce)
	if err != nil {
		return nil, err
	}
	refreshed := sessionOf(tokens, c.clientID)
	// A server that omits scope has not withdrawn the grant, so keep what the
	// session was granted rather than forgetting its permission set.
	if refreshed.Scope == "" {
		refreshed.Scope = session.Scope
	}
	return refreshed, nil
}

// IsReauthRequired reports whether err means the stored session is dead and the
// user has to sign in again, as opposed to a transient failure the app should
// retry with backoff.
func IsReauthRequired(err error) bool {
	return errors.Is(err, oauth.ErrReauthRequired)
}

// storedLoginState is the per-login state the app persists. It is JSON so the
// blob stays opaque to the apps, and it never holds key material.
type storedLoginState struct {
	State        string `json:"state"`
	ClientID     string `json:"client_id"`
	Issuer       string `json:"issuer"`
	ExpectedDID  string `json:"expected_did,omitempty"`
	PDSURL       string `json:"pds,omitempty"`
	RedirectURI  string `json:"redirect_uri"`
	PKCEVerifier string `json:"pkce_verifier"`
	DPoPNonce    string `json:"dpop_nonce,omitempty"`
}

// decodeLoginState decodes the stored blob and rejects state that could not
// complete an exchange.
func decodeLoginState(raw []byte) (storedLoginState, error) {
	var stored storedLoginState
	if len(raw) == 0 {
		return storedLoginState{}, fmt.Errorf("mobile: stored login state is empty: %w", oauth.ErrInvalidInput)
	}
	if err := json.Unmarshal(raw, &stored); err != nil {
		return storedLoginState{}, fmt.Errorf("mobile: decode stored login state: %v: %w", err, oauth.ErrInvalidInput)
	}
	switch {
	case strings.TrimSpace(stored.State) == "":
		return storedLoginState{}, fmt.Errorf("mobile: stored login state carries no state: %w", oauth.ErrInvalidInput)
	case strings.TrimSpace(stored.Issuer) == "":
		return storedLoginState{}, fmt.Errorf("mobile: stored login state carries no issuer: %w", oauth.ErrInvalidInput)
	case strings.TrimSpace(stored.RedirectURI) == "":
		return storedLoginState{}, fmt.Errorf("mobile: stored login state carries no redirect_uri: %w", oauth.ErrInvalidInput)
	case strings.TrimSpace(stored.PKCEVerifier) == "":
		return storedLoginState{}, fmt.Errorf("mobile: stored login state carries no PKCE verifier: %w", oauth.ErrInvalidInput)
	}
	return stored, nil
}

// callback is what the authorization server appended to the redirect URI.
type callback struct {
	Code  string
	State string
	Iss   string
}

// parseCallback reads code, state and iss from the callback URL. Both redirect
// forms parse: an https URL, and the opaque "app.waffle.ios:/oauth/callback"
// custom scheme.
func parseCallback(raw, redirectURI string) (callback, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return callback{}, fmt.Errorf("mobile: parse callback URL: %v: %w", err, oauth.ErrInvalidInput)
	}
	// Only the registered redirect may complete a login. The state check is the
	// real defence; this rejects a callback delivered to the wrong handler early.
	if callbackTarget(parsed) != redirectURI {
		return callback{}, fmt.Errorf("mobile: callback URL is not the registered redirect %q: %w", redirectURI, oauth.ErrInvalidInput)
	}
	query := parsed.Query()
	for _, name := range []string{"code", "state", "iss", "error"} {
		if len(query[name]) > 1 {
			return callback{}, fmt.Errorf("mobile: callback URL repeats %q: %w", name, oauth.ErrInvalidInput)
		}
	}
	if errorName := query.Get("error"); errorName != "" {
		return callback{}, fmt.Errorf("mobile: authorization server returned %s: %w", errorName, oauth.ErrInvalidInput)
	}
	cb := callback{
		Code:  query.Get("code"),
		State: query.Get("state"),
		Iss:   query.Get("iss"),
	}
	if strings.TrimSpace(cb.Code) == "" || strings.TrimSpace(cb.State) == "" {
		return callback{}, fmt.Errorf("mobile: callback URL carries no code or state: %w", oauth.ErrInvalidInput)
	}
	return cb, nil
}

// callbackTarget is the callback URL without its query and fragment, in the
// same form as the registered redirect: "scheme:/path" for a custom scheme,
// "https://host/path" for an app link.
func callbackTarget(u *url.URL) string {
	target := *u
	target.RawQuery, target.ForceQuery = "", false
	target.Fragment, target.RawFragment = "", ""
	return target.String()
}

// sessionOf flattens a token set into the bindable session record.
func sessionOf(tokens oauth.TokenSet, clientID string) *Session {
	var expiresAt int64
	if !tokens.ExpiresAt.IsZero() {
		expiresAt = tokens.ExpiresAt.Unix()
	}
	return &Session{
		DID:           tokens.DID,
		PDSURL:        tokens.PDSURL,
		Issuer:        tokens.Issuer,
		ClientID:      clientID,
		Scope:         tokens.Scope,
		AccessToken:   tokens.AccessToken,
		RefreshToken:  tokens.RefreshToken,
		ExpiresAtUnix: expiresAt,
		DPoPNonce:     tokens.DPoPNonce,
	}
}

// signerAdapter presents the app's keystore-backed key as a dpop.Signer, which
// is the seam the oauth and dpop packages already sign through.
type signerAdapter struct {
	signer DPoPSigner
	jwk    dpop.JWK
}

// newSignerAdapter validates the signer's public key and snapshots its JWK, so
// a session cannot be split across two public keys.
func newSignerAdapter(signer DPoPSigner) (*signerAdapter, error) {
	if signer == nil {
		return nil, fmt.Errorf("mobile: DPoP signer is required: %w", oauth.ErrInvalidInput)
	}
	x := signer.PublicKeyX()
	y := signer.PublicKeyY()
	if len(x) != coordinateBytes || len(y) != coordinateBytes {
		return nil, fmt.Errorf("mobile: DPoP signer coordinates are %d and %d bytes, want %d: %w", len(x), len(y), coordinateBytes, oauth.ErrInvalidInput)
	}
	// crypto/ecdh rejects coordinates that are not a point on P-256, which is
	// the check that keeps a broken signer from producing unusable proofs.
	point := make([]byte, 1+2*coordinateBytes)
	point[0] = 4
	copy(point[1:1+coordinateBytes], x)
	copy(point[1+coordinateBytes:], y)
	if _, err := ecdh.P256().NewPublicKey(point); err != nil {
		return nil, fmt.Errorf("mobile: DPoP signer public key is not a P-256 point: %v: %w", err, oauth.ErrInvalidInput)
	}
	return &signerAdapter{
		signer: signer,
		jwk: dpop.JWK{
			Kty: "EC",
			Crv: "P-256",
			X:   base64.RawURLEncoding.EncodeToString(x),
			Y:   base64.RawURLEncoding.EncodeToString(y),
		},
	}, nil
}

// PublicJWK publishes the signer's public coordinates in every proof header.
func (a *signerAdapter) PublicJWK() dpop.JWK {
	return a.jwk
}

// Sign forwards the digest to the platform key and normalizes its DER signature
// to the raw r||s form dpop.Signer requires.
func (a *signerAdapter) Sign(digest []byte) ([]byte, error) {
	if len(digest) != sha256.Size {
		return nil, fmt.Errorf("mobile: DPoP digest is %d bytes, want %d: %w", len(digest), sha256.Size, oauth.ErrInvalidInput)
	}
	der, err := a.signer.Sign(digest)
	if err != nil {
		return nil, fmt.Errorf("mobile: sign DPoP digest: %w", err)
	}
	return rawFromDER(der)
}

// rawFromDER converts a DER ECDSA signature into the 64-byte r||s form DPoP
// uses. Out-of-range values are rejected rather than truncated, because a
// signature the server cannot verify is a bug in the platform signer.
func rawFromDER(der []byte) ([]byte, error) {
	var parsed struct{ R, S *big.Int }
	rest, err := asn1.Unmarshal(der, &parsed)
	if err != nil {
		return nil, fmt.Errorf("mobile: DPoP signature is not DER: %w", err)
	}
	if len(rest) != 0 {
		return nil, errors.New("mobile: DPoP signature carries trailing bytes")
	}
	order := elliptic.P256().Params().N
	if parsed.R == nil || parsed.S == nil ||
		parsed.R.Sign() <= 0 || parsed.S.Sign() <= 0 ||
		parsed.R.Cmp(order) >= 0 || parsed.S.Cmp(order) >= 0 {
		return nil, errors.New("mobile: DPoP signature carries out-of-range r or s")
	}
	raw := make([]byte, rawSignatureBytes)
	parsed.R.FillBytes(raw[:coordinateBytes])
	parsed.S.FillBytes(raw[coordinateBytes:])
	return raw, nil
}

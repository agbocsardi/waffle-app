// Package clientcfg owns the OAuth client configuration: client identity
// modes, metadata documents, private_key_jwt authentication and loopback
// validation. It is a deep configuration module behind a small surface.
package clientcfg

import (
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"tangled.org/agbocsardi.com/sippy/core/atproto/dpop"
)

const (
	// ScopeDefault is the scope Waffle asks for while lexicon DNS records are
	// not yet published on a production domain: AT Protocol access with the
	// broad "transition:generic" permission set.
	ScopeDefault = "atproto transition:generic"

	// ScopePermissionSetTemp is the scoped OAuth permission string targeting
	// Sippy's draft permission-set lexicon (app.sippy.temp.authBasic) plus
	// opaque encrypted blob uploads.
	ScopePermissionSetTemp = "atproto include:app.sippy.temp.authBasic blob:application/octet-stream"

	// clientMetadataPath is where the client metadata document is served.
	clientMetadataPath = "/oauth/client-metadata.json"
	// callbackPath is the redirect URI path registered with the client.
	callbackPath = "/oauth/callback"

	// defaultClientName is published when ClientConfig.ClientName is empty.
	defaultClientName = "Sippy"

	// loopbackClientID is the portless loopback client_id from the AT Protocol
	// OAuth spec; the redirect URI and scope travel as its query parameters.
	loopbackClientID = "http://localhost"
)

var (
	// ErrReauthRequired reports a session that can no longer be refreshed.
	ErrReauthRequired = errors.New("oauth: re-authentication required")
	// ErrInvalidInput reports input that is malformed or unsupported.
	ErrInvalidInput = errors.New("oauth: invalid input")
	// ErrMixUp reports an issuer, subject, or PDS that does not match what the
	// login was started for.
	ErrMixUp = errors.New("oauth: issuer or PDS mix-up detected")
)

// ClientConfig describes the OAuth client Waffle presents to authorization
// servers. Exactly one mode applies: NativeClientID for a native app that
// publishes its metadata from static hosting, PublicURL for a deployed HTTPS
// client, LoopbackAddr for local development.
type ClientConfig struct {
	// PublicURL is the HTTPS origin (or path prefix) the app is served from.
	// When set, the client is a normal HTTPS client.
	PublicURL string
	// LoopbackAddr is the "host:port" the local server listens on, such as
	// "127.0.0.1:8080" or "[::1]:8080". It is used only when PublicURL is empty.
	LoopbackAddr string
	// NativeClientID is the full HTTPS URL of the static client metadata
	// document a native app publishes, such as
	// "https://ios.waffle.app/oauth/client-metadata.json". It makes the client
	// a native public client: application_type "native" and no client
	// authentication key, because Waffle has no backend to hold one.
	NativeClientID string
	// NativeRedirectURI is the app callback declared for a native client:
	// either a custom scheme that reverses the NativeClientID hostname
	// ("app.waffle.ios:/oauth/callback" for ios.waffle.app), or an HTTPS URL on
	// the NativeClientID origin that the app claims as a universal/app link.
	NativeRedirectURI string
	// Scope is the requested scope; empty means ScopeDefault.
	Scope string
	// ClientName is the display name; empty means "Waffle".
	ClientName string
	// ClientKey is the optional P-256 private key for a confidential OAuth
	// client using private_key_jwt; requires PublicURL.
	ClientKey *ecdsa.PrivateKey
}

// metadataDocument is the JSON body served at clientMetadataPath.
type metadataDocument struct {
	ClientID                string   `json:"client_id"`
	ClientName              string   `json:"client_name"`
	ClientURI               string   `json:"client_uri"`
	RedirectURIs            []string `json:"redirect_uris"`
	GrantTypes              []string `json:"grant_types"`
	ResponseTypes           []string `json:"response_types"`
	Scope                   string   `json:"scope"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
	// TokenEndpointAuthSigningAlg and JWKSURI are published only by a
	// confidential client, so the bytes a public client serves stay unchanged.
	TokenEndpointAuthSigningAlg string `json:"token_endpoint_auth_signing_alg,omitempty"`
	JWKSURI                     string `json:"jwks_uri,omitempty"`
	ApplicationType             string `json:"application_type"`
	DPoPBoundAccessTokens       bool   `json:"dpop_bound_access_tokens"`
}

// scope returns the requested scope, defaulting to ScopeDefault.
func (c ClientConfig) scope() string {
	if s := strings.TrimSpace(c.Scope); s != "" {
		return s
	}
	return ScopeDefault
}

// ScopeForPermissionSet builds a least-privilege ATProto OAuth scope string
// referencing a published permission-set lexicon NSID plus opaque encrypted
// blob uploads.
func ScopeForPermissionSet(nsid string) (string, error) {
	if !validNSID(nsid) {
		return "", fmt.Errorf("oauth: malformed permission-set NSID %q: %w", nsid, ErrInvalidInput)
	}
	return "atproto include:" + nsid + " blob:application/octet-stream", nil
}

func validNSID(raw string) bool {
	if raw == "" || strings.TrimSpace(raw) != raw || len(raw) > 317 {
		return false
	}
	parts := strings.Split(raw, ".")
	if len(parts) < 3 {
		return false
	}
	for i, part := range parts {
		if part == "" || len(part) > 63 {
			return false
		}
		last := i == len(parts)-1
		for j := 0; j < len(part); j++ {
			ch := part[j]
			isLower := ch >= 'a' && ch <= 'z'
			isUpper := ch >= 'A' && ch <= 'Z'
			isDigit := ch >= '0' && ch <= '9'
			if last {
				if j == 0 && !(isLower || isUpper) {
					return false
				}
				if !(isLower || isUpper || isDigit) {
					return false
				}
			} else {
				if (j == 0 || j == len(part)-1) && ch == '-' {
					return false
				}
				if i == 0 && j == 0 && isDigit {
					return false
				}
				if !(isLower || isDigit || ch == '-') {
					return false
				}
			}
		}
	}
	return true
}

// scopeSet splits a space-delimited OAuth scope into a set.
func scopeSet(scope string) map[string]bool {
	set := make(map[string]bool)
	for _, token := range strings.Fields(scope) {
		set[token] = true
	}
	return set
}

// GrantedScope reconciles the granted scope with the requested one. An empty
// grant means the server accepted the request unchanged (RFC 6749 §5.1).
func GrantedScope(granted, requested string) (string, error) {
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

// endpoints returns the client_id and redirect_uri for this configuration.
func (c ClientConfig) endpoints() (clientID, redirectURI string, err error) {
	if !scopeSet(c.scope())["atproto"] {
		return "", "", fmt.Errorf("oauth: scope %q must include atproto: %w", c.scope(), ErrInvalidInput)
	}
	if c.isNative() {
		return c.nativeEndpoints()
	}
	if c.Confidential() {
		if err := dpop.ValidateKey(c.ClientKey); err != nil {
			return "", "", fmt.Errorf("oauth: invalid client key (%v): %w", err, ErrInvalidInput)
		}
	}
	if public := strings.TrimSpace(c.PublicURL); public != "" {
		base, err := publicBase(public)
		if err != nil {
			return "", "", err
		}
		return base + clientMetadataPath, base + callbackPath, nil
	}

	// A loopback client_id is a bare http://localhost URL that no key can be
	// published under, so a confidential client needs a public URL.
	if c.Confidential() {
		return "", "", fmt.Errorf("oauth: a confidential client requires a public URL: %w", ErrInvalidInput)
	}

	origin, err := loopbackOrigin(c.LoopbackAddr)
	if err != nil {
		return "", "", err
	}
	redirectURI = origin + callbackPath
	clientID = loopbackClientID +
		"?redirect_uri=" + url.QueryEscape(redirectURI) +
		"&scope=" + url.QueryEscape(c.scope())
	return clientID, redirectURI, nil
}

// MetadataDocument renders the client metadata document for
// GET /oauth/client-metadata.json.
func (c ClientConfig) MetadataDocument() ([]byte, error) {
	clientID, redirectURI, err := c.endpoints()
	if err != nil {
		return nil, err
	}

	applicationType := "web"
	clientURI := strings.TrimRight(strings.TrimSpace(c.PublicURL), "/")
	if clientURI == "" {
		clientURI = originOf(redirectURI)
	}
	if c.isNative() {
		// A native callback is not a web origin, and the spec requires
		// client_uri to share the client_id hostname.
		applicationType = "native"
		clientURI = originOf(clientID)
	}
	name := strings.TrimSpace(c.ClientName)
	if name == "" {
		name = defaultClientName
	}

	authMethod := "none"
	signingAlg := ""
	jwksURI := ""
	if c.Confidential() {
		base, err := publicBase(strings.TrimSpace(c.PublicURL))
		if err != nil {
			return nil, err
		}
		authMethod = "private_key_jwt"
		signingAlg = "ES256"
		jwksURI = base + jwksPath
	}

	return json.Marshal(metadataDocument{
		ClientID:                    clientID,
		ClientName:                  name,
		ClientURI:                   clientURI,
		RedirectURIs:                []string{redirectURI},
		GrantTypes:                  []string{"authorization_code", "refresh_token"},
		ResponseTypes:               []string{"code"},
		Scope:                       c.scope(),
		TokenEndpointAuthMethod:     authMethod,
		TokenEndpointAuthSigningAlg: signingAlg,
		JWKSURI:                     jwksURI,
		ApplicationType:             applicationType,
		DPoPBoundAccessTokens:       true,
	})
}

// isNative reports whether this configuration describes a native app client.
// NativeClientID or NativeRedirectURI without its counterpart is a
// configuration error, not a fallback to another mode, so a half-configured
// native client never turns into a loopback one.
func (c ClientConfig) isNative() bool {
	return strings.TrimSpace(c.NativeClientID) != "" || strings.TrimSpace(c.NativeRedirectURI) != ""
}

// nativeEndpoints validates a native public client and returns its hosted
// client_id together with the app callback.
func (c ClientConfig) nativeEndpoints() (string, string, error) {
	if c.Confidential() {
		return "", "", fmt.Errorf("oauth: a native client cannot authenticate with a private key: %w", ErrInvalidInput)
	}
	if strings.TrimSpace(c.PublicURL) != "" || strings.TrimSpace(c.LoopbackAddr) != "" {
		return "", "", fmt.Errorf("oauth: a native client_id cannot be combined with a public URL or a loopback address: %w", ErrInvalidInput)
	}
	clientID, err := nativeClientID(c.NativeClientID)
	if err != nil {
		return "", "", err
	}
	redirectURI, err := nativeRedirectURI(clientID, c.NativeRedirectURI)
	if err != nil {
		return "", "", err
	}
	return clientID, redirectURI, nil
}

// nativeClientID validates the hosted client metadata URL of a native client.
// The atproto profile requires a fully qualified https URL with no port number,
// credentials, query, or fragment, and that exact URL is the client_id, so it
// has to be the document's own location.
func nativeClientID(raw string) (string, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return "", fmt.Errorf("oauth: native client_id is required: %w", ErrInvalidInput)
	}
	u, err := url.Parse(value)
	if err != nil {
		return "", fmt.Errorf("oauth: parse native client_id %q: %w", raw, ErrInvalidInput)
	}
	switch {
	case u.Scheme != "https":
		return "", fmt.Errorf("oauth: native client_id must use https: %w", ErrInvalidInput)
	case u.Host == "":
		return "", fmt.Errorf("oauth: native client_id must include a host: %w", ErrInvalidInput)
	case u.Port() != "":
		return "", fmt.Errorf("oauth: native client_id must not carry a port: %w", ErrInvalidInput)
	case u.User != nil, u.RawQuery != "", u.Fragment != "", u.Opaque != "":
		return "", fmt.Errorf("oauth: native client_id must not carry credentials, query, or fragment: %w", ErrInvalidInput)
	}
	return value, nil
}

// nativeRedirectURI validates the app callback against the client_id the way
// the atproto profile requires: a custom scheme must be the client_id hostname
// in reverse-domain order followed by ":/" and a path component, while an
// https URL must share the client_id origin (a universal or app link).
func nativeRedirectURI(clientID, raw string) (string, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return "", fmt.Errorf("oauth: native redirect_uri is required: %w", ErrInvalidInput)
	}
	base, err := url.Parse(clientID)
	if err != nil {
		return "", fmt.Errorf("oauth: parse native client_id %q: %w", clientID, ErrInvalidInput)
	}
	u, err := url.Parse(value)
	if err != nil || u.Scheme == "" {
		return "", fmt.Errorf("oauth: native redirect_uri %q is not an absolute URI: %w", raw, ErrInvalidInput)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("oauth: native redirect_uri %q must not carry credentials, query, or fragment: %w", raw, ErrInvalidInput)
	}

	if strings.EqualFold(u.Scheme, "http") {
		return "", fmt.Errorf("oauth: a native redirect_uri must not use http: %w", ErrInvalidInput)
	}
	if strings.EqualFold(u.Scheme, "https") {
		if u.Host == "" || !strings.EqualFold(u.Host, base.Host) {
			return "", fmt.Errorf("oauth: an https native redirect_uri must share the client_id origin: %w", ErrInvalidInput)
		}
		return value, nil
	}

	want := reversedHostname(base.Hostname())
	if !strings.EqualFold(u.Scheme, want) {
		return "", fmt.Errorf("oauth: native redirect_uri scheme %q must be the client_id hostname in reverse-domain order, %q: %w", u.Scheme, want, ErrInvalidInput)
	}
	if u.Host != "" || u.Opaque != "" || !strings.HasPrefix(u.Path, "/") || len(u.Path) < 2 {
		return "", fmt.Errorf("oauth: a custom-scheme native redirect_uri must be scheme:/path, got %q: %w", raw, ErrInvalidInput)
	}
	return value, nil
}

// reversedHostname turns a hostname into the reverse-domain form a native
// client's custom URL scheme must use: ios.waffle.app becomes app.waffle.ios.
func reversedHostname(host string) string {
	labels := strings.Split(strings.ToLower(host), ".")
	for i, j := 0, len(labels)-1; i < j; i, j = i+1, j-1 {
		labels[i], labels[j] = labels[j], labels[i]
	}
	return strings.Join(labels, ".")
}

// publicBase validates an HTTPS public URL and returns it without a trailing
// slash. A path prefix is kept so deployments under a subpath still work.
func publicBase(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("oauth: parse public URL %q: %w", raw, ErrInvalidInput)
	}
	switch {
	case u.Scheme != "https":
		return "", fmt.Errorf("oauth: public URL must use https: %w", ErrInvalidInput)
	case u.Host == "":
		return "", fmt.Errorf("oauth: public URL must include a host: %w", ErrInvalidInput)
	case u.User != nil, u.RawQuery != "", u.Fragment != "":
		return "", fmt.Errorf("oauth: public URL must not carry credentials, query, or fragment: %w", ErrInvalidInput)
	}
	return strings.TrimRight("https://"+u.Host+u.EscapedPath(), "/"), nil
}

// IsLoopbackAddr reports whether addr is a loopback listen address the AT
// Protocol OAuth loopback client can publish. Callers validate listen
// addresses with it so they never accept one whose client_id cannot be built.
func IsLoopbackAddr(addr string) bool {
	_, err := loopbackOrigin(addr)
	return err == nil
}

// loopbackOrigin normalizes a loopback listen address into the redirect origin
// the AT Protocol OAuth spec allows. The host is always numeric: "localhost"
// never appears in a redirect_uri.
func loopbackOrigin(addr string) (string, error) {
	raw := strings.TrimSpace(addr)
	if raw == "" {
		return "", fmt.Errorf("oauth: loopback address is required when no public URL is set: %w", ErrInvalidInput)
	}
	host, port, err := net.SplitHostPort(raw)
	if err != nil {
		return "", fmt.Errorf("oauth: loopback address %q must be host:port: %w", raw, ErrInvalidInput)
	}
	if !validPort(port) {
		return "", fmt.Errorf("oauth: loopback address %q has an invalid port: %w", raw, ErrInvalidInput)
	}

	switch strings.ToLower(strings.Trim(host, "[]")) {
	case "127.0.0.1", "localhost":
		return "http://127.0.0.1:" + port, nil
	case "::1":
		return "http://[::1]:" + port, nil
	default:
		return "", fmt.Errorf("oauth: loopback address %q must use 127.0.0.1, ::1, or localhost: %w", raw, ErrInvalidInput)
	}
}

// validPort reports whether port is a decimal port number in 1..65535.
func validPort(port string) bool {
	n, err := strconv.ParseUint(port, 10, 16)
	return err == nil && n > 0
}

// originOf reduces an absolute URL to scheme://host[:port].
func originOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// Scope reports the requested scope, defaulting to ScopeDefault.
func Scope(c ClientConfig) string { return c.scope() }

// Endpoints returns the client_id and redirect_uri for c.
func Endpoints(c ClientConfig) (clientID, redirectURI string, err error) {
	return c.endpoints()
}

// AddClientAuthAt adds client authentication to form at the given clock.
func AddClientAuthAt(c ClientConfig, form url.Values, audience string, now time.Time) error {
	return c.addClientAuthAt(form, audience, now)
}

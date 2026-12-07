// Package oauth implements the AT Protocol OAuth 2.0 profile: client metadata,
// authorization-server and protected-resource discovery, PAR-based login, and
// DPoP-bound authorization-code exchange and refresh.
//
// The package trusts nothing a callback URL claims. The issuer that started a
// login is the only issuer an exchange will talk to, and after every token
// response the subject DID is resolved again so the PDS it now lives on must
// still name that same issuer. Any disagreement is reported as ErrMixUp.
package oauth

import (
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"

	"github.com/agbocsardi/waffle-app/core/atproto/dpop"
)

const (
	// ScopeDefault is the scope Waffle asks for: AT Protocol access with the
	// broad "transition:generic" permission set.
	ScopeDefault = "atproto transition:generic"

	// clientMetadataPath is where the client metadata document is served.
	clientMetadataPath = "/oauth/client-metadata.json"
	// callbackPath is the redirect URI path registered with the client.
	callbackPath = "/oauth/callback"

	// defaultClientName is published when ClientConfig.ClientName is empty.
	defaultClientName = "Waffle"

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
// servers. Exactly one mode applies: PublicURL for a deployed HTTPS client,
// LoopbackAddr for local development.
type ClientConfig struct {
	// PublicURL is the HTTPS origin (or path prefix) the app is served from.
	// When set, the client is a normal HTTPS client.
	PublicURL string
	// LoopbackAddr is the "host:port" the local server listens on, such as
	// "127.0.0.1:8080" or "[::1]:8080". It is used only when PublicURL is empty.
	LoopbackAddr string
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

// endpoints returns the client_id and redirect_uri for this configuration.
func (c ClientConfig) endpoints() (clientID, redirectURI string, err error) {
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

	clientURI := strings.TrimRight(strings.TrimSpace(c.PublicURL), "/")
	if clientURI == "" {
		clientURI = originOf(redirectURI)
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
		ApplicationType:             "web",
		DPoPBoundAccessTokens:       true,
	})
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

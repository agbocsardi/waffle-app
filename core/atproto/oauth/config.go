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
	"net/url"
	"time"

	"tangled.org/agbocsardi.com/sippy/core/atproto/oauth/clientcfg"
)

const (
	// ScopeDefault is the scope Waffle asks for while lexicon DNS records are
	// not yet published on a production domain: AT Protocol access with the
	// broad "transition:generic" permission set.
	ScopeDefault = clientcfg.ScopeDefault

	// ScopePermissionSetTemp is the scoped OAuth permission string targeting
	// Sippy's draft permission-set lexicon (app.sippy.temp.authBasic) plus
	// opaque encrypted blob uploads.
	ScopePermissionSetTemp = clientcfg.ScopePermissionSetTemp
)

var (
	// ErrReauthRequired reports a session that can no longer be refreshed.
	ErrReauthRequired = clientcfg.ErrReauthRequired
	// ErrInvalidInput reports input that is malformed or unsupported.
	ErrInvalidInput = clientcfg.ErrInvalidInput
	// ErrMixUp reports an issuer, subject, or PDS that does not match what the
	// login was started for.
	ErrMixUp = clientcfg.ErrMixUp
)

// ClientConfig describes the OAuth client Waffle presents to authorization
// servers. Exactly one mode applies: NativeClientID for a native app that
// publishes its metadata from static hosting, PublicURL for a deployed HTTPS
// client, LoopbackAddr for local development.
type ClientConfig = clientcfg.ClientConfig

// MetadataDocument renders this client's metadata document.
func (c *Client) MetadataDocument() ([]byte, error) { return c.Config.MetadataDocument() }

// ScopeForPermissionSet builds a least-privilege ATProto OAuth scope string
// referencing a published permission-set lexicon NSID plus opaque encrypted
// blob uploads.
func ScopeForPermissionSet(nsid string) (string, error) {
	return clientcfg.ScopeForPermissionSet(nsid)
}

// IsLoopbackAddr reports whether addr is a loopback listen address the AT
// Protocol OAuth loopback client can publish.
func IsLoopbackAddr(addr string) bool {
	return clientcfg.IsLoopbackAddr(addr)
}

func configScope(c ClientConfig) string { return clientcfg.Scope(c) }

func configEndpoints(c ClientConfig) (string, string, error) { return clientcfg.Endpoints(c) }

func configAddClientAuthAt(c ClientConfig, form url.Values, audience string, now time.Time) error {
	return clientcfg.AddClientAuthAt(c, form, audience, now)
}

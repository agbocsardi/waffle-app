package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	// maxMetadataBytes bounds how much of a well-known document we read.
	maxMetadataBytes = 1 << 20
	// maxHandleDIDBytes bounds the handle verification document.
	maxHandleDIDBytes = 1 << 10

	protectedResourcePath   = "/.well-known/oauth-protected-resource"
	authorizationServerPath = "/.well-known/oauth-authorization-server"
	handleDIDPath           = "/.well-known/atproto-did"

	// txtHandlePrefix is the DNS TXT record name for handle verification.
	txtHandlePrefix = "_atproto."
	// txtDIDPrefix marks the DID inside a handle verification TXT record.
	txtDIDPrefix = "did="
)

// errNoTXTRecord marks a _atproto TXT record that is absent or could not be
// looked up, as opposed to one that is present but unusable.
var errNoTXTRecord = errors.New("oauth: no usable _atproto TXT record")

// AuthServerMetadata is the subset of RFC 8414 authorization-server metadata
// the AT Protocol profile needs, already validated.
type AuthServerMetadata struct {
	Issuer                string
	AuthorizationEndpoint string
	TokenEndpoint         string
	PAREndpoint           string
	RevocationEndpoint    string
	ScopesSupported       []string
	DPoPAlgs              []string
	RequirePAR            bool
}

// ProtectedResourceMetadata is the RFC 9728 document a PDS publishes.
type ProtectedResourceMetadata struct {
	Resource             string
	AuthorizationServers []string
}

// Target is a validated authorization target for a login attempt.
type Target struct {
	// ExpectedDID is the account the login must end up as, when known.
	ExpectedDID string
	// PDSURL is the PDS origin, empty when the input was an entryway.
	PDSURL string
	// LoginHint is passed to the authorization server to prefill the account.
	LoginHint string
	// Server is the validated metadata of the authorization server to use.
	Server AuthServerMetadata
}

// Client performs OAuth discovery and token requests.
//
// HTTP should be the guarded, no-redirect client from the transport package:
// every request is made with it, and redirects are never followed even if the
// supplied client would follow them. ResolveDID maps a DID to its PDS origin
// (identity.Resolver.PDSEndpoint).
type Client struct {
	HTTP       *http.Client
	ResolveDID func(context.Context, string) (string, error)
	Config     ClientConfig
	// Now optionally overrides the clock (tests / deterministic callers).
	Now func() time.Time

	// LookupTXT resolves DNS TXT records for handle verification. Nil means
	// net.DefaultResolver, which reads the system's resolver configuration and
	// so cannot work in an Android app. TXTLookup builds one from the device's
	// nameservers.
	LookupTXT func(context.Context, string) ([]string, error)
	// handleToDID resolves a handle to a DID. Nil means the built-in
	// .well-known/atproto-did lookup with a DNS TXT fallback.
	handleToDID func(context.Context, string) (string, error)
}

// authServerDocument is the wire form of the authorization-server metadata.
type authServerDocument struct {
	Issuer                string   `json:"issuer"`
	AuthorizationEndpoint string   `json:"authorization_endpoint"`
	TokenEndpoint         string   `json:"token_endpoint"`
	PAREndpoint           string   `json:"pushed_authorization_request_endpoint"`
	RevocationEndpoint    string   `json:"revocation_endpoint"`
	ScopesSupported       []string `json:"scopes_supported"`
	DPoPAlgs              []string `json:"dpop_signing_alg_values_supported"`
	CodeChallengeMethods  []string `json:"code_challenge_methods_supported"`
	RequirePAR            bool     `json:"require_pushed_authorization_requests"`
}

// protectedResourceDocument is the wire form of the protected-resource
// metadata.
type protectedResourceDocument struct {
	Resource             string   `json:"resource"`
	AuthorizationServers []string `json:"authorization_servers"`
}

// NewClient builds a Client with the given transport, DID resolver, client
// configuration, TXT lookup and clock. lookupTXT and now may be nil to use the
// production defaults.
func NewClient(httpClient *http.Client, resolveDID func(context.Context, string) (string, error), config ClientConfig, lookupTXT func(context.Context, string) ([]string, error), now func() time.Time) *Client {
	return &Client{
		HTTP:       httpClient,
		ResolveDID: resolveDID,
		Config:     config,
		LookupTXT:  lookupTXT,
		Now:        now,
	}
}

// currentTime returns the client's clock, defaulting to time.Now.
func (c *Client) currentTime() time.Time {
	if c != nil && c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// ResolveInput turns what a user typed into a validated Target.
//
// Accepted inputs are an explicit https server URL (PDS or entryway), a DID,
// and a handle. Handles and DIDs are never trusted to name their own
// authorization server: the DID is resolved through the identity resolver and
// only that PDS's published metadata is used.
func (c *Client) ResolveInput(ctx context.Context, input string) (Target, error) {
	if err := c.validate(); err != nil {
		return Target{}, err
	}
	raw := strings.TrimSpace(input)
	if raw == "" {
		return Target{}, fmt.Errorf("oauth: login input is required: %w", ErrInvalidInput)
	}

	if strings.HasPrefix(strings.ToLower(raw), "did:") {
		return c.targetFromDID(ctx, raw)
	}
	if u, err := url.Parse(raw); err == nil && u.Scheme != "" {
		if u.Scheme != "https" {
			return Target{}, fmt.Errorf("oauth: server URL must use https, got %q: %w", u.Scheme, ErrInvalidInput)
		}
		return c.targetFromServer(ctx, raw)
	}
	return c.targetFromHandle(ctx, raw)
}

// FetchProtectedResource reads and validates the protected-resource metadata
// published by pdsOrigin.
func (c *Client) FetchProtectedResource(ctx context.Context, pdsOrigin string) (ProtectedResourceMetadata, error) {
	origin, err := normaliseOrigin(pdsOrigin, "protected resource URL")
	if err != nil {
		return ProtectedResourceMetadata{}, err
	}

	var doc protectedResourceDocument
	if err := c.fetchJSON(ctx, origin+protectedResourcePath, "protected resource metadata", &doc); err != nil {
		return ProtectedResourceMetadata{}, err
	}
	if !sameOrigin(doc.Resource, origin) {
		return ProtectedResourceMetadata{}, fmt.Errorf("oauth: protected resource %q does not match %s", doc.Resource, origin)
	}
	if len(doc.AuthorizationServers) != 1 {
		return ProtectedResourceMetadata{}, fmt.Errorf("oauth: %s names %d authorization servers, want exactly 1", origin, len(doc.AuthorizationServers))
	}
	issuer, err := normaliseOrigin(doc.AuthorizationServers[0], "authorization server URL")
	if err != nil {
		return ProtectedResourceMetadata{}, err
	}
	return ProtectedResourceMetadata{Resource: origin, AuthorizationServers: []string{issuer}}, nil
}

// FetchAuthServer reads and validates the authorization-server metadata of
// issuer. The issuer must match exactly, every endpoint must be https, and the
// server must support ES256 DPoP proofs and S256 PKCE challenges.
func (c *Client) FetchAuthServer(ctx context.Context, issuer string) (AuthServerMetadata, error) {
	origin, err := normaliseOrigin(issuer, "authorization server issuer")
	if err != nil {
		return AuthServerMetadata{}, err
	}

	var doc authServerDocument
	if err := c.fetchJSON(ctx, origin+authorizationServerPath, "authorization server metadata", &doc); err != nil {
		return AuthServerMetadata{}, err
	}
	if doc.Issuer != origin {
		return AuthServerMetadata{}, fmt.Errorf("oauth: authorization server issuer %q does not match %s: %w", doc.Issuer, origin, ErrMixUp)
	}

	endpoints := []struct {
		label string
		raw   string
	}{
		{"authorization_endpoint", doc.AuthorizationEndpoint},
		{"token_endpoint", doc.TokenEndpoint},
		{"pushed_authorization_request_endpoint", doc.PAREndpoint},
	}
	validated := make(map[string]string, len(endpoints))
	for _, endpoint := range endpoints {
		value, err := endpointURL(endpoint.raw, endpoint.label)
		if err != nil {
			return AuthServerMetadata{}, err
		}
		validated[endpoint.label] = value
	}

	if !containsString(doc.DPoPAlgs, "ES256") {
		return AuthServerMetadata{}, fmt.Errorf("oauth: %s does not list ES256 in dpop_signing_alg_values_supported", origin)
	}
	if !containsString(doc.CodeChallengeMethods, "S256") {
		return AuthServerMetadata{}, fmt.Errorf("oauth: %s does not list S256 in code_challenge_methods_supported", origin)
	}

	var revocationEndpoint string
	if strings.TrimSpace(doc.RevocationEndpoint) != "" {
		revocationEndpoint, err = endpointURL(doc.RevocationEndpoint, "revocation_endpoint")
		if err != nil {
			return AuthServerMetadata{}, err
		}
	}

	return AuthServerMetadata{
		Issuer:                origin,
		AuthorizationEndpoint: validated["authorization_endpoint"],
		TokenEndpoint:         validated["token_endpoint"],
		PAREndpoint:           validated["pushed_authorization_request_endpoint"],
		RevocationEndpoint:    revocationEndpoint,
		ScopesSupported:       doc.ScopesSupported,
		DPoPAlgs:              doc.DPoPAlgs,
		RequirePAR:            doc.RequirePAR,
	}, nil
}

// targetFromServer handles an explicit https server URL. A PDS is tried
// first; a bare authorization server (an entryway without protected-resource
// metadata) is accepted as a fallback. This fallback is not used for DID or
// handle inputs.
func (c *Client) targetFromServer(ctx context.Context, raw string) (Target, error) {
	origin, err := normaliseOrigin(raw, "server URL")
	if err != nil {
		return Target{}, err
	}

	resource, resourceErr := c.FetchProtectedResource(ctx, origin)
	if resourceErr == nil {
		server, err := c.FetchAuthServer(ctx, resource.AuthorizationServers[0])
		if err != nil {
			return Target{}, err
		}
		return Target{PDSURL: origin, Server: server}, nil
	}

	server, authErr := c.FetchAuthServer(ctx, origin)
	if authErr != nil {
		return Target{}, fmt.Errorf("oauth: %s is neither a PDS nor an authorization server: %w: %w",
			origin, ErrInvalidInput, errors.Join(resourceErr, authErr))
	}
	// The account's PDS is only known once the token subject is resolved, so
	// no PDS origin is recorded here.
	return Target{Server: server}, nil
}

// targetFromDID resolves a DID to its PDS and then to that PDS's sole
// authorization server.
func (c *Client) targetFromDID(ctx context.Context, did string) (Target, error) {
	if !validDID(did) {
		return Target{}, fmt.Errorf("oauth: malformed DID %q: %w", did, ErrInvalidInput)
	}
	pds, err := c.resolveDID(ctx, did)
	if err != nil {
		return Target{}, err
	}
	resource, err := c.FetchProtectedResource(ctx, pds)
	if err != nil {
		return Target{}, err
	}
	server, err := c.FetchAuthServer(ctx, resource.AuthorizationServers[0])
	if err != nil {
		return Target{}, err
	}
	return Target{
		ExpectedDID: did,
		PDSURL:      pds,
		LoginHint:   did,
		Server:      server,
	}, nil
}

// targetFromHandle resolves a handle to its DID and then follows the DID path.
// The handle comes from the handle's own authoritative records
// (.well-known/atproto-did or a _atproto DNS TXT record) and the DID leg is
// resolved independently, so neither side can redirect the login to its own
// choice of server.
func (c *Client) targetFromHandle(ctx context.Context, raw string) (Target, error) {
	handle, err := normaliseHandle(raw)
	if err != nil {
		return Target{}, err
	}
	did, err := c.resolveHandleDID(ctx, handle)
	if err != nil {
		return Target{}, err
	}
	target, err := c.targetFromDID(ctx, did)
	if err != nil {
		return Target{}, err
	}
	target.LoginHint = handle
	return target, nil
}

// ResolveHandle validates and lowercases a handle and resolves it to its DID
// through the handle's own records. It returns the normalised handle with the
// DID; malformed input fails with ErrInvalidInput.
func (c *Client) ResolveHandle(ctx context.Context, raw string) (did, handle string, err error) {
	handle, err = normaliseHandle(strings.TrimPrefix(strings.TrimSpace(raw), "@"))
	if err != nil {
		return "", "", err
	}
	did, err = c.resolveHandleDID(ctx, handle)
	if err != nil {
		return "", "", err
	}
	return did, handle, nil
}

func (c *Client) resolveHandleDID(ctx context.Context, handle string) (string, error) {
	if c.handleToDID != nil {
		return c.handleToDID(ctx, handle)
	}
	return c.handleDID(ctx, handle)
}

// handleDID resolves handle through both AT Protocol mechanisms and requires
// them to agree when both answer. Only an absent or unresolvable DNS record
// lets the .well-known document answer alone: a record that names several DIDs
// is a conflict, and masking it with the .well-known DID would hide the
// ambiguity.
func (c *Client) handleDID(ctx context.Context, handle string) (string, error) {
	wellKnownDID, wellKnownErr := c.fetchWellKnownDID(ctx, handle)
	txtDIDs, txtErr := c.txtHandleDIDs(ctx, handle)

	switch {
	case len(txtDIDs) > 1:
		return "", fmt.Errorf("oauth: %q publishes %d different DIDs %q: %w",
			txtHandlePrefix+handle, len(txtDIDs), txtDIDs, ErrMixUp)
	case len(txtDIDs) == 1:
		if wellKnownErr == nil && txtDIDs[0] != wellKnownDID {
			return "", fmt.Errorf("oauth: handle %q publishes disagreeing DIDs (%q via DNS, %q via .well-known): %w",
				handle, txtDIDs[0], wellKnownDID, ErrMixUp)
		}
		return txtDIDs[0], nil
	case errors.Is(txtErr, errNoTXTRecord) && wellKnownErr == nil:
		return wellKnownDID, nil
	default:
		return "", fmt.Errorf("oauth: resolve handle %q: %w", handle, errors.Join(wellKnownErr, txtErr))
	}
}

// fetchWellKnownDID reads https://<handle>/.well-known/atproto-did.
func (c *Client) fetchWellKnownDID(ctx context.Context, handle string) (string, error) {
	target := "https://" + handle + handleDIDPath
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return "", fmt.Errorf("oauth: build handle request for %q: %w", handle, err)
	}
	req.Header.Set("Accept", "text/plain")

	resp, err := c.doer().Do(req)
	if err != nil {
		return "", fmt.Errorf("oauth: fetch handle document for %q: %w", handle, err)
	}
	defer resp.Body.Close()

	body, err := readBounded(resp.Body, maxHandleDIDBytes)
	if err != nil {
		return "", fmt.Errorf("oauth: read handle document for %q: %w", handle, err)
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("oauth: handle document for %q: unexpected status %d", handle, resp.StatusCode)
	}

	did := strings.TrimSpace(string(body))
	if !validDID(did) {
		return "", fmt.Errorf("oauth: handle document for %q is not a DID: %w", handle, ErrInvalidInput)
	}
	return did, nil
}

// txtHandleDIDs reads the distinct DIDs published by the _atproto TXT record.
// An absent or unresolvable record yields no DIDs and wraps errNoTXTRecord so
// the caller can fall back to .well-known; anything present but unusable is a
// hard error.
func (c *Client) txtHandleDIDs(ctx context.Context, handle string) ([]string, error) {
	records, err := c.lookupTXTs(ctx, txtHandlePrefix+handle)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errNoTXTRecord, err)
	}

	var dids []string
	seen := make(map[string]bool, len(records))
	for _, record := range records {
		value := strings.TrimSpace(record)
		if !strings.HasPrefix(value, txtDIDPrefix) {
			continue
		}
		did := strings.TrimSpace(strings.TrimPrefix(value, txtDIDPrefix))
		if !validDID(did) {
			return nil, fmt.Errorf("oauth: DNS TXT record for %q does not hold a DID: %w", handle, ErrInvalidInput)
		}
		if !seen[did] {
			seen[did] = true
			dids = append(dids, did)
		}
	}
	if len(dids) == 0 {
		return nil, fmt.Errorf("%w: %q does not name a DID", errNoTXTRecord, txtHandlePrefix+handle)
	}
	return dids, nil
}

// lookupTXTs resolves DNS TXT records, preferring the injected resolver.
func (c *Client) lookupTXTs(ctx context.Context, name string) ([]string, error) {
	if c.LookupTXT != nil {
		return c.LookupTXT(ctx, name)
	}
	return net.DefaultResolver.LookupTXT(ctx, name)
}

// fetchJSON GETs rawURL and decodes at most maxMetadataBytes of JSON into out.
func (c *Client) fetchJSON(ctx context.Context, rawURL, label string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return fmt.Errorf("oauth: build %s request: %w", label, err)
	}
	req.Header.Set("Accept", "application/json")

	resp, err := c.doer().Do(req)
	if err != nil {
		return fmt.Errorf("oauth: fetch %s: %w", label, err)
	}
	defer resp.Body.Close()

	body, err := readBounded(resp.Body, maxMetadataBytes)
	if err != nil {
		return fmt.Errorf("oauth: read %s: %w", label, err)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("oauth: fetch %s: unexpected status %d", label, resp.StatusCode)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("oauth: decode %s: %w", label, err)
	}
	return nil
}

// validate checks that the client can be used at all.
func (c *Client) validate() error {
	if c == nil {
		return fmt.Errorf("oauth: client is nil: %w", ErrInvalidInput)
	}
	if c.HTTP == nil {
		return fmt.Errorf("oauth: http client is required: %w", ErrInvalidInput)
	}
	if c.ResolveDID == nil {
		return fmt.Errorf("oauth: DID resolver is required: %w", ErrInvalidInput)
	}
	if _, _, err := configEndpoints(c.Config); err != nil {
		return err
	}
	return nil
}

// doer returns a copy of the configured client that never follows redirects,
// so discovery and token requests cannot be bounced to another host.
func (c *Client) doer() *http.Client {
	client := *c.HTTP
	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &client
}

// resolveDID maps did to its PDS origin and validates the result.
func (c *Client) resolveDID(ctx context.Context, did string) (string, error) {
	pds, err := c.ResolveDID(ctx, did)
	if err != nil {
		return "", fmt.Errorf("oauth: resolve DID %q: %w", did, err)
	}
	return normaliseOrigin(pds, "PDS endpoint")
}

// readBounded reads at most limit bytes and reports anything larger.
func readBounded(r io.Reader, limit int64) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limit {
		return nil, fmt.Errorf("oauth: response exceeds %d bytes", limit)
	}
	return body, nil
}

// normaliseOrigin validates raw as a bare https origin and returns it
// lowercased without a trailing slash.
func normaliseOrigin(raw, label string) (string, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return "", fmt.Errorf("oauth: %s is required: %w", label, ErrInvalidInput)
	}
	u, err := url.Parse(value)
	if err != nil {
		return "", fmt.Errorf("oauth: parse %s %q: %w", label, value, ErrInvalidInput)
	}
	switch {
	case u.Scheme != "https":
		return "", fmt.Errorf("oauth: %s must use https: %w", label, ErrInvalidInput)
	case u.Host == "":
		return "", fmt.Errorf("oauth: %s must include a host: %w", label, ErrInvalidInput)
	case u.User != nil, u.RawQuery != "", u.Fragment != "":
		return "", fmt.Errorf("oauth: %s must be a bare origin: %w", label, ErrInvalidInput)
	case u.Path != "" && u.Path != "/":
		return "", fmt.Errorf("oauth: %s must not include a path: %w", label, ErrInvalidInput)
	}
	return "https://" + strings.ToLower(u.Host), nil
}

// endpointURL validates an https endpoint URL from server metadata.
func endpointURL(raw, label string) (string, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return "", fmt.Errorf("oauth: %s is missing", label)
	}
	u, err := url.Parse(value)
	if err != nil {
		return "", fmt.Errorf("oauth: parse %s: %w", label, err)
	}
	switch {
	case u.Scheme != "https":
		return "", fmt.Errorf("oauth: %s must use https", label)
	case u.Host == "":
		return "", fmt.Errorf("oauth: %s must include a host", label)
	case u.User != nil, u.Fragment != "":
		return "", fmt.Errorf("oauth: %s must not carry credentials or a fragment", label)
	}
	return u.String(), nil
}

// sameOrigin reports whether raw names the same https origin as origin.
func sameOrigin(raw, origin string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return false
	}
	return strings.EqualFold(u.Scheme+"://"+u.Host, origin)
}

// containsString reports whether values contains want, ignoring case.
func containsString(values []string, want string) bool {
	for _, value := range values {
		if strings.EqualFold(value, want) {
			return true
		}
	}
	return false
}

// normaliseHandle validates an AT Protocol handle and returns it lowercased.
func normaliseHandle(raw string) (string, error) {
	handle := strings.ToLower(strings.TrimSpace(raw))
	if handle == "" {
		return "", fmt.Errorf("oauth: handle is required: %w", ErrInvalidInput)
	}
	if len(handle) > 253 {
		return "", fmt.Errorf("oauth: handle %q is too long: %w", raw, ErrInvalidInput)
	}
	if strings.ContainsAny(handle, " \t\r\n/\\?#@:") {
		return "", fmt.Errorf("oauth: handle %q contains invalid characters: %w", raw, ErrInvalidInput)
	}

	labels := strings.Split(handle, ".")
	if len(labels) < 2 {
		return "", fmt.Errorf("oauth: handle %q must have at least two segments: %w", raw, ErrInvalidInput)
	}
	for _, label := range labels {
		if !validHandleLabel(label) {
			return "", fmt.Errorf("oauth: handle %q has an invalid segment %q: %w", raw, label, ErrInvalidInput)
		}
	}
	if allDigits(labels[len(labels)-1]) {
		return "", fmt.Errorf("oauth: handle %q must not end in a numeric segment: %w", raw, ErrInvalidInput)
	}
	return handle, nil
}

// validHandleLabel reports whether label is 1..63 characters of letters,
// digits, and interior hyphens.
func validHandleLabel(label string) bool {
	if len(label) == 0 || len(label) > 63 {
		return false
	}
	if label[0] == '-' || label[len(label)-1] == '-' {
		return false
	}
	for i := 0; i < len(label); i++ {
		c := label[i]
		switch {
		case c >= 'a' && c <= 'z':
		case c >= '0' && c <= '9':
		case c == '-':
		default:
			return false
		}
	}
	return true
}

// allDigits reports whether s is non-empty and all digits.
func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// validDID reports whether raw is a syntactically plausible DID.
func validDID(raw string) bool {
	if raw == "" || raw != strings.TrimSpace(raw) || len(raw) > 512 {
		return false
	}
	rest, ok := strings.CutPrefix(raw, "did:")
	if !ok {
		return false
	}
	method, id, ok := strings.Cut(rest, ":")
	if !ok || method == "" || id == "" {
		return false
	}
	for i := 0; i < len(method); i++ {
		c := method[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') {
			return false
		}
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		switch {
		case c >= 'a' && c <= 'z':
		case c >= 'A' && c <= 'Z':
		case c >= '0' && c <= '9':
		case c == '.', c == '-', c == '_', c == ':', c == '%':
		default:
			return false
		}
	}
	return true
}

//go:build snowglobe

// SHIMMED WIRE BOUNDARY: live fixture tests that use this file prove SHIMMED
// wire behavior only, NOT production wire conformance.
//
// The current Snowglobe spaces-alpha PDS validates space references on the
// wire as at://<did>/space/<type>/<key>, while the production core and spec
// use at:space/<did>/<type>/<key> in space-ref parameters and record values
// (for example bookmark records). This test-only transport rewrites both
// directions for requests whose destination origin is a fixture PDS origin
// (pds-a/pds-b) and whose path is /xrpc/com.atproto.*: outgoing at:space refs
// become at://.../space/..., and incoming JSON responses become at:space/...
// again so core validators see their expected form. Production core wire
// format and the PDS are untouched; the coordinator owns the final decision
// on that mismatch. DPoP htu omits the query string and body, so rewriting
// after the client signs a request keeps the proof valid.
//
// Covered requests and shapes:
//   - Destination origin must be a configured fixture PDS origin (pds-a or
//     pds-b), and the request path must be exactly /xrpc/<nsid> with an NSID
//     starting com.atproto. (no extra segments, slashes, or dot segments).
//     The atgrp group host origin is NEVER rewritten, even for com.atproto
//     calls (DeleteSpace/AdmitMember/EjectMember's com.atproto.space.*
//     requests go to the group host and use core at:space refs there).
//   - Query key exactly "space" on those requests (enumerated from core call
//     sites; it is the only query key carrying a space ref).
//   - JSON string values that are a space ref or a record URI under a space
//     (anchored to did: authorities and transformed structurally, not by raw
//     byte regex).
//
// Intentionally uncovered paths: /xrpc/org.atgrp.* is NEVER shimmed (the
// Snowglobe atgrp group host expects core at:space refs in
// getGroupAuth/deleteSpace/AdmitMember/EjectMember), and requests to the
// group host's com.atproto.* endpoints are skipped by the host allowlist.
// Auth endpoints and app.bsky endpoints are untouched too. A group host origin
// must therefore be DISTINCT from every fixture PDS origin: if they overlap,
// the transport cannot tell a group-host com.atproto call from a PDS call, so
// the fixture rejects overlapping normalized origins instead of accepting
// them silently.
//
// Rewrite semantics and limits: JSON bodies are decoded into Go values and
// re-encoded only when a rewrite occurred; that is semantically lossless JSON
// for the PDS but NOT byte/order-preserving (object keys sort, whitespace is
// normalized, and encoding/json escapes HTML characters such as <>& in
// untouched strings). Non-JSON bodies such as blobs are untouched; a JSON
// string is rewritten only when the whole value is a space ref/record URI (a
// larger prose string that merely contains one is not); a user-prose field
// whose whole value happens to equal such a URI is indistinguishable
// structurally and is rewritten; requests outside the PDS origins or
// /xrpc/com.atproto.* are not shimmed.

package mobile

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"tangled.org/agbocsardi.com/sippy/core/atproto/transport"
)

const snowglobeShimMaxRewriteBody = 8 << 20

type snowglobeShimTransport struct {
	base    http.RoundTripper
	origins map[string]bool
}

// newSnowglobeShimHTTPClient wraps the Snowglobe test HTTP client in the
// two-way at:space <-> at:// wire shim, restricted to the given PDS origins.
// It is test-only (snowglobe build tag).
func newSnowglobeShimHTTPClient(opts transport.Options, pdsOrigins ...string) (*http.Client, error) {
	client, err := transport.NewClient(opts)
	if err != nil {
		return nil, err
	}
	origins := make(map[string]bool, len(pdsOrigins))
	for _, origin := range pdsOrigins {
		if normalized := snowglobeShimOriginString(origin); normalized != "" {
			origins[normalized] = true
		}
	}
	client.Transport = &snowglobeShimTransport{base: client.Transport, origins: origins}
	return client, nil
}

// snowglobeShimBuilder returns a SessionCoordinator/WaffleClient HTTP builder
// that shims only the given PDS origins.
func snowglobeShimBuilder(pdsOrigins ...string) func(transport.Options) (*http.Client, error) {
	origins := append([]string(nil), pdsOrigins...)
	return func(opts transport.Options) (*http.Client, error) {
		return newSnowglobeShimHTTPClient(opts, origins...)
	}
}

func snowglobeShimOriginString(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme == "" || parsed.Hostname() == "" {
		return ""
	}
	scheme := strings.ToLower(parsed.Scheme)
	host := strings.ToLower(parsed.Hostname())
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	port := parsed.Port()
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		port = ""
	}
	if port != "" {
		host += ":" + port
	}
	return scheme + "://" + host
}

func snowglobeShimPath(path string) bool {
	const xrpcPrefix = "/xrpc/"
	if !strings.HasPrefix(path, xrpcPrefix) {
		return false
	}
	nsid := strings.TrimPrefix(path, xrpcPrefix)
	if nsid == "" || nsid == "." || nsid == ".." || strings.ContainsAny(nsid, "/\\") || strings.Contains(nsid, "..") {
		return false
	}
	const nsidPrefix = "com.atproto."
	return strings.HasPrefix(nsid, nsidPrefix) && len(nsid) > len(nsidPrefix)
}

func (t *snowglobeShimTransport) shims(req *http.Request) bool {
	if req == nil || req.URL == nil || !t.origins[snowglobeShimOriginString(req.URL.Scheme+"://"+req.URL.Host)] {
		return false
	}
	return snowglobeShimPath(req.URL.Path)
}

func (t *snowglobeShimTransport) CloseIdleConnections() {
	if closer, ok := t.base.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
}

func (t *snowglobeShimTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req == nil {
		return nil, errors.New("mobile: nil snowglobe request")
	}
	rewritten := req.Clone(req.Context())
	shimmed := t.shims(req)
	if req.URL != nil {
		u := *req.URL
		if shimmed {
			if query := u.Query(); len(query) > 0 {
				if values, ok := query["space"]; ok {
					changed := false
					updated := make([]string, len(values))
					for i, value := range values {
						updated[i] = value
						if wire, ok := snowglobeWireSpaceRef(value); ok {
							updated[i] = wire
							changed = true
						}
					}
					if changed {
						query["space"] = updated
						u.RawQuery = query.Encode()
					}
				}
			}
		}
		rewritten.URL = &u
	}

	if shimmed && req.Body != nil && req.Body != http.NoBody &&
		strings.HasPrefix(strings.ToLower(req.Header.Get("Content-Type")), "application/json") {
		data, err := io.ReadAll(io.LimitReader(req.Body, snowglobeShimMaxRewriteBody+1))
		req.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("mobile: read snowglobe request body: %w", err)
		}
		if len(data) > snowglobeShimMaxRewriteBody {
			return nil, fmt.Errorf("mobile: snowglobe request body exceeds %d bytes", snowglobeShimMaxRewriteBody)
		}
		if rewrittenData, changed, err := snowglobeRewriteJSON(data, snowglobeWireSpaceRef); err == nil && changed {
			data = rewrittenData
		}
		rewritten.Body = io.NopCloser(bytes.NewReader(data))
		rewritten.ContentLength = int64(len(data))
		rewritten.GetBody = func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(data)), nil
		}
	}

	resp, err := t.base.RoundTrip(rewritten)
	if err != nil {
		return nil, err
	}
	if !shimmed || resp == nil || resp.Body == nil ||
		!strings.HasPrefix(strings.ToLower(resp.Header.Get("Content-Type")), "application/json") {
		return resp, nil
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, snowglobeShimMaxRewriteBody+1))
	resp.Body.Close()
	if err != nil {
		return nil, fmt.Errorf("mobile: read snowglobe response body: %w", err)
	}
	if len(data) > snowglobeShimMaxRewriteBody {
		return nil, fmt.Errorf("mobile: snowglobe response body exceeds %d bytes", snowglobeShimMaxRewriteBody)
	}
	if rewrittenData, changed, err := snowglobeRewriteJSON(data, snowglobeCoreSpaceRef); err == nil && changed {
		data = rewrittenData
	}
	resp.Body = io.NopCloser(bytes.NewReader(data))
	resp.ContentLength = int64(len(data))
	resp.Header.Set("Content-Length", strconv.Itoa(len(data)))
	return resp, nil
}

func snowglobeRewriteJSON(data []byte, rewrite func(string) (string, bool)) ([]byte, bool, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return data, false, nil
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return data, false, err
	}
	updated, changed := snowglobeRewriteJSONValue(value, rewrite)
	if !changed {
		return data, false, nil
	}
	encoded, err := json.Marshal(updated)
	if err != nil {
		return data, false, err
	}
	return encoded, true, nil
}

func snowglobeRewriteJSONValue(value any, rewrite func(string) (string, bool)) (any, bool) {
	switch typed := value.(type) {
	case string:
		if updated, ok := rewrite(typed); ok {
			return updated, true
		}
		return typed, false
	case []any:
		changed := false
		out := make([]any, len(typed))
		for i, item := range typed {
			updated, itemChanged := snowglobeRewriteJSONValue(item, rewrite)
			out[i] = updated
			changed = changed || itemChanged
		}
		return out, changed
	case map[string]any:
		changed := false
		out := make(map[string]any, len(typed))
		for key, item := range typed {
			updated, itemChanged := snowglobeRewriteJSONValue(item, rewrite)
			out[key] = updated
			changed = changed || itemChanged
		}
		return out, changed
	default:
		return value, false
	}
}

// snowglobeWireSpaceRef maps a core/spec at:space ref (or record URI under a
// space) to the PDS wire form at://<did>/space/...
func snowglobeWireSpaceRef(value string) (string, bool) {
	rest, ok := strings.CutPrefix(value, "at:space/")
	if !ok {
		return "", false
	}
	parts := strings.Split(rest, "/")
	if len(parts) < 3 || !strings.HasPrefix(parts[0], "did:") || parts[1] == "" || parts[2] == "" {
		return "", false
	}
	out := "at://" + parts[0] + "/space/" + parts[1] + "/" + parts[2]
	if len(parts) > 3 {
		out += "/" + strings.Join(parts[3:], "/")
	}
	return out, true
}

// snowglobeCoreSpaceRef maps a PDS wire at://<did>/space/... ref (or record
// URI under it) back to the core/spec at:space form.
func snowglobeCoreSpaceRef(value string) (string, bool) {
	rest, ok := strings.CutPrefix(value, "at://")
	if !ok {
		return "", false
	}
	parts := strings.Split(rest, "/")
	if len(parts) < 4 || !strings.HasPrefix(parts[0], "did:") || parts[1] != "space" || parts[2] == "" || parts[3] == "" {
		return "", false
	}
	out := "at:space/" + parts[0] + "/" + parts[2] + "/" + parts[3]
	if len(parts) > 4 {
		out += "/" + strings.Join(parts[4:], "/")
	}
	return out, true
}

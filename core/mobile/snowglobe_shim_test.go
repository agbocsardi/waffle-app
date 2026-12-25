//go:build snowglobe

// SHIMMED WIRE BOUNDARY: live fixture tests that use this file prove SHIMMED
// wire behavior only, NOT production wire conformance.
//
// The current Snowglobe spaces-alpha PDS validates space references on the
// wire as at://<did>/space/<type>/<key>, while the production core and spec
// use at:space/<did>/<type>/<key> in space-ref parameters and record values
// (for example bookmark records). This test-only transport rewrites both
// directions on the XRPC paths listed below: outgoing at:space refs become
// at://.../space/..., and incoming JSON responses become at:space/... again so
// core validators see their expected form. Production core wire format and
// the PDS are untouched; the coordinator owns the final decision on that
// mismatch. DPoP htu omits the query string and body, so rewriting after the
// client signs a request keeps the proof valid.
//
// Covered paths and shapes:
//   - /xrpc/com.atproto.* requests and JSON responses ONLY (this is the PDS
//     boundary that expects at:// space refs).
//   - Query key "space" on those paths (enumerated from core call sites; it is
//     the only query key carrying a space ref).
//   - JSON string values that are a space ref or a record URI under a space
//     (anchored to did: authorities and transformed structurally, not by raw
//     byte regex).
//
// Intentionally uncovered paths: /xrpc/org.atgrp.* is NOT shimmed because the
// Snowglobe atgrp group host already accepts core at:space refs in
// getGroupAuth/deleteSpace/AdmitMember/EjectMember (rewriting those to at://
// makes group creation fail with 400 InvalidRequest). Auth endpoints and
// app.bsky endpoints are also untouched.
//
// Known limitations: non-JSON bodies such as blobs are untouched; a JSON string
// is rewritten only when the whole value is a space ref/record URI (a larger
// prose string that merely contains one is not); a user-prose field whose whole
// value happens to equal such a URI is indistinguishable structurally and is
// rewritten; paths outside /xrpc/com.atproto.* are not shimmed.

package mobile

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"tangled.org/agbocsardi.com/sippy/core/atproto/transport"
)

const snowglobeShimMaxRewriteBody = 8 << 20

type snowglobeShimTransport struct {
	base http.RoundTripper
}

// newSnowglobeShimHTTPClient wraps the Snowglobe test HTTP client in the
// two-way at:space <-> at:// wire shim. It is test-only (snowglobe build tag).
func newSnowglobeShimHTTPClient(opts transport.Options) (*http.Client, error) {
	client, err := transport.NewClient(opts)
	if err != nil {
		return nil, err
	}
	client.Transport = &snowglobeShimTransport{base: client.Transport}
	return client, nil
}

func (t *snowglobeShimTransport) CloseIdleConnections() {
	if closer, ok := t.base.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
}

func snowglobeShimPath(path string) bool {
	return strings.Contains(path, "/xrpc/com.atproto.")
}

func (t *snowglobeShimTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req == nil {
		return nil, errors.New("mobile: nil snowglobe request")
	}
	rewritten := req.Clone(req.Context())
	shimPath := req.URL != nil && snowglobeShimPath(req.URL.Path)
	if req.URL != nil {
		u := *req.URL
		if shimPath {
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

	if shimPath && req.Body != nil && req.Body != http.NoBody &&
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
	if !shimPath || resp == nil || resp.Body == nil ||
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

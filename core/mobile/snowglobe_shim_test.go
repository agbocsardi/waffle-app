//go:build snowglobe

// SHIMMED WIRE BOUNDARY: live fixture tests that use this file prove SHIMMED
// wire behavior only, NOT production wire conformance.
//
// The current Snowglobe spaces-alpha PDS validates space references on the
// wire as at://<did>/space/<type>/<key>, while the production core and spec
// use at:space/<did>/<type>/<key> in space-ref parameters and record values
// (for example bookmark records). This test-only transport rewrites both
// directions for Snowglobe XRPC calls: outgoing at:space refs (query and JSON
// bodies) become at://.../space/..., and incoming JSON responses (including
// embedded record values) become at:space/... again so core validators see
// their expected form. Production core wire format and the PDS are untouched;
// the coordinator owns the final decision on that mismatch. DPoP htu omits
// the query string and body, so rewriting after the client signs a request
// keeps the proof valid.

package mobile

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"tangled.org/agbocsardi.com/sippy/core/atproto/transport"
)

const snowglobeShimMaxRewriteBody = 8 << 20

var (
	snowglobeShimRequestSpaceRe  = regexp.MustCompile(`at:space/([^"/]+)/([^"/]+)/([^"/]+)`)
	snowglobeShimResponseSpaceRe = regexp.MustCompile(`at://([^"/]+)/space/([^"/]+)/([^"/]+)`)
)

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

func (t *snowglobeShimTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req == nil {
		return nil, errors.New("mobile: nil snowglobe request")
	}
	rewritten := req.Clone(req.Context())
	if req.URL != nil {
		u := *req.URL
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
		rewritten.URL = &u
	}

	if req.URL != nil && req.Body != nil && req.Body != http.NoBody &&
		strings.Contains(req.URL.Path, "/xrpc/com.atproto.") &&
		strings.HasPrefix(strings.ToLower(req.Header.Get("Content-Type")), "application/json") {
		data, err := io.ReadAll(io.LimitReader(req.Body, snowglobeShimMaxRewriteBody+1))
		req.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("mobile: read snowglobe request body: %w", err)
		}
		if len(data) > snowglobeShimMaxRewriteBody {
			return nil, fmt.Errorf("mobile: snowglobe request body exceeds %d bytes", snowglobeShimMaxRewriteBody)
		}
		if bytes.Contains(data, []byte("at:space/")) {
			data = snowglobeShimRequestSpaceRe.ReplaceAll(data, []byte("at://$1/space/$2/$3"))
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
	if req.URL == nil || resp == nil || resp.Body == nil ||
		!strings.Contains(req.URL.Path, "/xrpc/com.atproto.") ||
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
	if bytes.Contains(data, []byte("at://")) {
		data = snowglobeShimResponseSpaceRe.ReplaceAll(data, []byte("at:space/$1/$2/$3"))
	}
	resp.Body = io.NopCloser(bytes.NewReader(data))
	resp.ContentLength = int64(len(data))
	resp.Header.Set("Content-Length", strconv.Itoa(len(data)))
	return resp, nil
}

func snowglobeWireSpaceRef(value string) (string, bool) {
	rest, ok := strings.CutPrefix(value, "at:space/")
	if !ok {
		return "", false
	}
	parts := strings.Split(rest, "/")
	if len(parts) != 3 || !strings.HasPrefix(parts[0], "did:") || parts[1] == "" || parts[2] == "" {
		return "", false
	}
	return "at://" + parts[0] + "/space/" + parts[1] + "/" + parts[2], true
}

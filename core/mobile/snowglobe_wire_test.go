//go:build snowglobe

// Test-only transport shim for the current Snowglobe spaces-alpha PDS. The
// PDS's lexicon validates space references as at://<did>/space/<type>/<key>,
// while the core and spec use at:space/<did>/<type>/<key> in space-ref
// parameters and record values. This adapts only outgoing Snowglobe XRPC calls
// so live fixture clients can talk to the PDS without changing production wire
// behavior. DPoP htu omits the query string and body, so rewriting after the
// client signs a request keeps the proof valid.

package mobile

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"

	"tangled.org/agbocsardi.com/sippy/core/atproto/transport"
)

const snowglobeFixtureMaxRewriteBody = 4 << 20

var snowglobeSpaceRefJSONRe = regexp.MustCompile(`at:space/([^"/]+)/([^"/]+)/([^"/]+)`)

type snowglobeSpaceRefTransport struct {
	base http.RoundTripper
}

func newSnowglobeFixtureHTTPClient(opts transport.Options) (*http.Client, error) {
	client, err := transport.NewClient(opts)
	if err != nil {
		return nil, err
	}
	client.Transport = &snowglobeSpaceRefTransport{base: client.Transport}
	return client, nil
}

func (t *snowglobeSpaceRefTransport) CloseIdleConnections() {
	if closer, ok := t.base.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
}

func (t *snowglobeSpaceRefTransport) RoundTrip(req *http.Request) (*http.Response, error) {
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

	if req.Body != nil && req.Body != http.NoBody &&
		strings.Contains(req.URL.Path, "/xrpc/com.atproto.") &&
		strings.HasPrefix(strings.ToLower(req.Header.Get("Content-Type")), "application/json") {
		data, err := io.ReadAll(io.LimitReader(req.Body, snowglobeFixtureMaxRewriteBody+1))
		req.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("mobile: read snowglobe request body: %w", err)
		}
		if len(data) > snowglobeFixtureMaxRewriteBody {
			return nil, fmt.Errorf("mobile: snowglobe request body exceeds %d bytes", snowglobeFixtureMaxRewriteBody)
		}
		if bytes.Contains(data, []byte("at:space/")) {
			data = snowglobeSpaceRefJSONRe.ReplaceAll(data, []byte("at://$1/space/$2/$3"))
		}
		rewritten.Body = io.NopCloser(bytes.NewReader(data))
		rewritten.ContentLength = int64(len(data))
		rewritten.GetBody = func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(data)), nil
		}
	}
	return t.base.RoundTrip(rewritten)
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

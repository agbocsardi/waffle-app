package oauth

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// testHTTPClient trusts the self-signed certificates of httptest TLS servers.
func testHTTPClient() *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
		},
	}
}

func newTLSServer(t *testing.T, handler http.Handler) *httptest.Server {
	t.Helper()
	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)
	return server
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		panic(err)
	}
}

func writeText(w http.ResponseWriter, status int, text string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(status)
	if _, err := w.Write([]byte(text)); err != nil {
		panic(err)
	}
}

// asDoc is the wire form used to serve authorization-server metadata in tests.
type asDoc struct {
	Issuer                string   `json:"issuer"`
	AuthorizationEndpoint string   `json:"authorization_endpoint"`
	TokenEndpoint         string   `json:"token_endpoint"`
	PAREndpoint           string   `json:"pushed_authorization_request_endpoint"`
	ScopesSupported       []string `json:"scopes_supported"`
	DPoPAlgs              []string `json:"dpop_signing_alg_values_supported"`
	CodeChallengeMethods  []string `json:"code_challenge_methods_supported"`
	RequirePAR            bool     `json:"require_pushed_authorization_requests"`
}

// validASDoc is a fully compliant metadata document for issuer.
func validASDoc(issuer string) asDoc {
	return asDoc{
		Issuer:                issuer,
		AuthorizationEndpoint: issuer + "/oauth/authorize",
		TokenEndpoint:         issuer + "/oauth/token",
		PAREndpoint:           issuer + "/oauth/par",
		ScopesSupported:       []string{"atproto", "transition:generic"},
		DPoPAlgs:              []string{"ES256"},
		CodeChallengeMethods:  []string{"S256"},
		RequirePAR:            true,
	}
}

// prDoc is the wire form of protected-resource metadata.
type prDoc struct {
	Resource             string   `json:"resource"`
	AuthorizationServers []string `json:"authorization_servers"`
}

// validPRDoc is protected-resource metadata for resource naming issuers.
func validPRDoc(resource string, issuers ...string) prDoc {
	return prDoc{Resource: resource, AuthorizationServers: issuers}
}

// wellKnownServer serves both well-known documents from mutable values, so a
// test can fill them in once the server URL is known.
func wellKnownServer(t *testing.T) (*httptest.Server, *asDoc, *prDoc) {
	t.Helper()
	as := &asDoc{}
	pr := &prDoc{}
	server := newTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case authorizationServerPath:
			writeJSON(w, http.StatusOK, as)
		case protectedResourcePath:
			writeJSON(w, http.StatusOK, pr)
		default:
			http.NotFound(w, r)
		}
	}))
	return server, as, pr
}

// testDiscoveryClient returns a client whose DID resolver always answers pds.
func testDiscoveryClient(pds string) *Client {
	return &Client{
		HTTP:       testHTTPClient(),
		ResolveDID: func(context.Context, string) (string, error) { return pds, nil },
		Config:     ClientConfig{LoopbackAddr: "127.0.0.1:8080"},
	}
}

func TestFetchProtectedResource(t *testing.T) {
	t.Run("valid", func(t *testing.T) {
		server, _, pr := wellKnownServer(t)
		*pr = validPRDoc(server.URL, server.URL)

		meta, err := testDiscoveryClient(server.URL).FetchProtectedResource(context.Background(), server.URL+"/")
		if err != nil {
			t.Fatalf("FetchProtectedResource: %v", err)
		}
		if meta.Resource != server.URL {
			t.Fatalf("resource = %q, want %q", meta.Resource, server.URL)
		}
		if len(meta.AuthorizationServers) != 1 || meta.AuthorizationServers[0] != server.URL {
			t.Fatalf("authorization servers = %v, want [%s]", meta.AuthorizationServers, server.URL)
		}
	})

	tests := []struct {
		name   string
		doc    func(origin string) prDoc
		status int
		want   string
	}{
		{
			name: "resource mismatch",
			doc:  func(string) prDoc { return validPRDoc("https://other.example.com", "https://as.example.com") },
			want: "does not match",
		},
		{
			name: "two authorization servers",
			doc: func(origin string) prDoc {
				return validPRDoc(origin, "https://a.example.com", "https://b.example.com")
			},
			want: "want exactly 1",
		},
		{
			name: "no authorization servers",
			doc:  func(origin string) prDoc { return validPRDoc(origin) },
			want: "want exactly 1",
		},
		{
			name: "authorization server not https",
			doc: func(origin string) prDoc {
				return validPRDoc(origin, "http://as.example.com")
			},
			want: "must use https",
		},
		{
			name:   "not found",
			status: http.StatusNotFound,
			want:   "unexpected status 404",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := newTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if test.status != 0 {
					w.WriteHeader(test.status)
					return
				}
				writeJSON(w, http.StatusOK, test.doc(serverURLOf(r)))
			}))

			_, err := testDiscoveryClient(server.URL).FetchProtectedResource(context.Background(), server.URL)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want containing %q", err, test.want)
			}
		})
	}
}

// serverURLOf rebuilds the server origin from the request.
func serverURLOf(r *http.Request) string {
	return "https://" + r.Host
}

func TestFetchProtectedResourceRejectsOversizedBody(t *testing.T) {
	server := newTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		if _, err := w.Write([]byte(strings.Repeat("a", maxMetadataBytes+1))); err != nil {
			panic(err)
		}
	}))

	_, err := testDiscoveryClient(server.URL).FetchProtectedResource(context.Background(), server.URL)
	if err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("error = %v, want size limit", err)
	}
}

func TestFetchProtectedResourceRejectsBadJSON(t *testing.T) {
	server := newTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeText(w, http.StatusOK, "not json")
	}))

	_, err := testDiscoveryClient(server.URL).FetchProtectedResource(context.Background(), server.URL)
	if err == nil || !strings.Contains(err.Error(), "decode") {
		t.Fatalf("error = %v, want decode failure", err)
	}
}

func TestFetchProtectedResourceRejectsBadOrigin(t *testing.T) {
	tests := []string{
		"",
		"http://pds.example.com",
		"pds.example.com",
		"https://pds.example.com/path",
		"https://pds.example.com?x=1",
		"https://user:pass@pds.example.com",
	}
	client := testDiscoveryClient("https://pds.example.com")
	for _, origin := range tests {
		if _, err := client.FetchProtectedResource(context.Background(), origin); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("origin %q: error = %v, want ErrInvalidInput", origin, err)
		}
	}
}

func TestFetchProtectedResourceDoesNotFollowRedirects(t *testing.T) {
	target := newTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, validPRDoc(serverURLOf(r), serverURLOf(r)))
	}))
	redirector := newTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))

	_, err := testDiscoveryClient(redirector.URL).FetchProtectedResource(context.Background(), redirector.URL)
	if err == nil || !strings.Contains(err.Error(), "unexpected status 307") {
		t.Fatalf("error = %v, want the redirect to be refused", err)
	}
}

func TestFetchAuthServer(t *testing.T) {
	t.Run("valid", func(t *testing.T) {
		server, as, _ := wellKnownServer(t)
		*as = validASDoc(server.URL)

		meta, err := testDiscoveryClient(server.URL).FetchAuthServer(context.Background(), server.URL+"/")
		if err != nil {
			t.Fatalf("FetchAuthServer: %v", err)
		}
		if meta.Issuer != server.URL {
			t.Fatalf("issuer = %q, want %q", meta.Issuer, server.URL)
		}
		if meta.TokenEndpoint != server.URL+"/oauth/token" {
			t.Fatalf("token endpoint = %q", meta.TokenEndpoint)
		}
		if meta.PAREndpoint != server.URL+"/oauth/par" || !meta.RequirePAR {
			t.Fatalf("PAR endpoint = %q requirePAR = %v", meta.PAREndpoint, meta.RequirePAR)
		}
		wantAuthServerMetadata(t, meta, server.URL)
	})

	tests := []struct {
		name   string
		mutate func(doc *asDoc)
		status int
		want   string
		mixUp  bool
	}{
		{
			name:   "issuer mismatch",
			mutate: func(doc *asDoc) { doc.Issuer = "https://evil.example.com" },
			want:   "does not match",
			mixUp:  true,
		},
		{
			name:   "missing PAR endpoint",
			mutate: func(doc *asDoc) { doc.PAREndpoint = "" },
			want:   "pushed_authorization_request_endpoint is missing",
		},
		{
			name:   "token endpoint over http",
			mutate: func(doc *asDoc) { doc.TokenEndpoint = "http://as.example.com/oauth/token" },
			want:   "token_endpoint must use https",
		},
		{
			name:   "authorization endpoint with credentials",
			mutate: func(doc *asDoc) { doc.AuthorizationEndpoint = "https://u:p@as.example.com/auth" },
			want:   "must not carry credentials",
		},
		{
			name:   "no ES256",
			mutate: func(doc *asDoc) { doc.DPoPAlgs = []string{"RS256"} },
			want:   "does not list ES256",
		},
		{
			name:   "no DPoP algorithms",
			mutate: func(doc *asDoc) { doc.DPoPAlgs = nil },
			want:   "does not list ES256",
		},
		{
			name:   "no S256 PKCE",
			mutate: func(doc *asDoc) { doc.CodeChallengeMethods = []string{"plain"} },
			want:   "does not list S256",
		},
		{
			name:   "server error",
			status: http.StatusInternalServerError,
			want:   "unexpected status 500",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server, as, _ := wellKnownServer(t)
			*as = validASDoc(server.URL)
			if test.mutate != nil {
				test.mutate(as)
			}
			if test.status != 0 {
				server = newTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(test.status)
				}))
			}

			_, err := testDiscoveryClient(server.URL).FetchAuthServer(context.Background(), server.URL)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want containing %q", err, test.want)
			}
			if test.mixUp != errors.Is(err, ErrMixUp) {
				t.Fatalf("error = %v, mix-up = %v", err, test.mixUp)
			}
		})
	}
}

// wantAuthServerMetadata checks the endpoint fields of valid metadata.
func wantAuthServerMetadata(t *testing.T, meta AuthServerMetadata, issuer string) {
	t.Helper()
	want := map[string]string{
		"authorization": issuer + "/oauth/authorize",
		"token":         issuer + "/oauth/token",
		"par":           issuer + "/oauth/par",
	}
	got := map[string]string{
		"authorization": meta.AuthorizationEndpoint,
		"token":         meta.TokenEndpoint,
		"par":           meta.PAREndpoint,
	}
	for key, value := range want {
		if got[key] != value {
			t.Fatalf("%s endpoint = %q, want %q", key, got[key], value)
		}
	}
}

func TestResolveInputServerURL(t *testing.T) {
	t.Run("pds", func(t *testing.T) {
		server, as, pr := wellKnownServer(t)
		*as = validASDoc(server.URL)
		*pr = validPRDoc(server.URL, server.URL)

		target, err := testDiscoveryClient(server.URL).ResolveInput(context.Background(), server.URL)
		if err != nil {
			t.Fatalf("ResolveInput: %v", err)
		}
		if target.ExpectedDID != "" || target.LoginHint != "" {
			t.Fatalf("expected an anonymous target, got %+v", target)
		}
		if target.PDSURL != server.URL || target.Server.Issuer != server.URL {
			t.Fatalf("target = %+v", target)
		}
	})

	t.Run("entryway fallback", func(t *testing.T) {
		server, as, _ := wellKnownServer(t)
		*as = validASDoc(server.URL)
		// No protected-resource metadata: the server is a bare entryway.

		target, err := testDiscoveryClient(server.URL).ResolveInput(context.Background(), server.URL+"/")
		if err != nil {
			t.Fatalf("ResolveInput: %v", err)
		}
		if target.PDSURL != "" {
			t.Fatalf("PDSURL = %q, want empty for an entryway", target.PDSURL)
		}
		if target.Server.Issuer != server.URL {
			t.Fatalf("issuer = %q", target.Server.Issuer)
		}
	})

	t.Run("neither", func(t *testing.T) {
		server := newTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.NotFound(w, r)
		}))
		_, err := testDiscoveryClient(server.URL).ResolveInput(context.Background(), server.URL)
		if !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("error = %v, want ErrInvalidInput", err)
		}
	})

	t.Run("plain http rejected", func(t *testing.T) {
		_, err := testDiscoveryClient("https://pds.example.com").ResolveInput(context.Background(), "http://pds.example.com")
		if !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("error = %v, want ErrInvalidInput", err)
		}
	})
}

func TestResolveInputDID(t *testing.T) {
	const did = "did:plc:alice123"

	t.Run("pds and auth server", func(t *testing.T) {
		server, as, pr := wellKnownServer(t)
		*as = validASDoc(server.URL)
		*pr = validPRDoc(server.URL, server.URL)

		target, err := testDiscoveryClient(server.URL).ResolveInput(context.Background(), did)
		if err != nil {
			t.Fatalf("ResolveInput: %v", err)
		}
		if target.ExpectedDID != did || target.LoginHint != did {
			t.Fatalf("target = %+v", target)
		}
		if target.PDSURL != server.URL || target.Server.Issuer != server.URL {
			t.Fatalf("target = %+v", target)
		}
	})

	t.Run("no direct auth server fallback", func(t *testing.T) {
		// The PDS publishes no protected-resource metadata but does answer at
		// the authorization-server well-known path. A DID must not fall back to
		// it, because only the PDS may name the issuer.
		server := newTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == authorizationServerPath {
				writeJSON(w, http.StatusOK, validASDoc(serverURLOf(r)))
				return
			}
			http.NotFound(w, r)
		}))

		_, err := testDiscoveryClient(server.URL).ResolveInput(context.Background(), did)
		if err == nil || !strings.Contains(err.Error(), "protected resource metadata") {
			t.Fatalf("error = %v, want protected-resource failure", err)
		}
	})

	t.Run("malformed did", func(t *testing.T) {
		_, err := testDiscoveryClient("https://pds.example.com").ResolveInput(context.Background(), "did:plc:")
		if !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("error = %v, want ErrInvalidInput", err)
		}
	})

	t.Run("resolver failure", func(t *testing.T) {
		client := &Client{
			HTTP: testHTTPClient(),
			ResolveDID: func(context.Context, string) (string, error) {
				return "", errors.New("boom")
			},
			Config: ClientConfig{LoopbackAddr: "127.0.0.1:8080"},
		}
		if _, err := client.ResolveInput(context.Background(), did); err == nil {
			t.Fatal("want an error when the DID does not resolve")
		}
	})
}

func TestResolveInputHandle(t *testing.T) {
	const (
		handle = "alice.example.com"
		did    = "did:plc:alice123"
	)

	for _, test := range []struct {
		name      string
		input     string
		wantHint  string
		wantError string
	}{
		{name: "handle", input: handle, wantHint: handle},
		{name: "uppercase handle", input: "Alice.Example.COM", wantHint: handle},
		{name: "single segment", input: "alice", wantError: "at least two segments"},
		{name: "numeric tld", input: "alice.123", wantError: "numeric"},
		{name: "host and port", input: "127.0.0.1:8080", wantError: "invalid characters"},
		{name: "host with scheme", input: "alice.example.com:8443", wantError: "must use https"},
		{name: "punycode", input: "alice.xn--p1ai", wantHint: "alice.xn--p1ai"},
	} {
		t.Run(test.name, func(t *testing.T) {
			server, as, pr := wellKnownServer(t)
			*as = validASDoc(server.URL)
			*pr = validPRDoc(server.URL, server.URL)

			client := testDiscoveryClient(server.URL)
			client.handleToDID = func(context.Context, string) (string, error) { return did, nil }

			target, err := client.ResolveInput(context.Background(), test.input)
			if test.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantError) {
					t.Fatalf("error = %v, want containing %q", err, test.wantError)
				}
				return
			}
			if err != nil {
				t.Fatalf("ResolveInput: %v", err)
			}
			if target.ExpectedDID != did {
				t.Fatalf("expected DID = %q, want %q", target.ExpectedDID, did)
			}
			if target.LoginHint != test.wantHint {
				t.Fatalf("login hint = %q, want %q", target.LoginHint, test.wantHint)
			}
		})
	}
}

func TestHandleWellKnownDID(t *testing.T) {
	const did = "did:plc:alice123"

	tests := []struct {
		name    string
		handler http.HandlerFunc
		want    string
		wantErr string
	}{
		{
			name: "valid",
			handler: func(w http.ResponseWriter, r *http.Request) {
				writeText(w, http.StatusOK, did+"\n")
			},
			want: did,
		},
		{
			name: "not a DID",
			handler: func(w http.ResponseWriter, r *http.Request) {
				writeText(w, http.StatusOK, "https://example.com")
			},
			wantErr: "is not a DID",
		},
		{
			name: "missing",
			handler: func(w http.ResponseWriter, r *http.Request) {
				http.NotFound(w, r)
			},
			wantErr: "unexpected status 404",
		},
		{
			name: "oversized",
			handler: func(w http.ResponseWriter, r *http.Request) {
				writeText(w, http.StatusOK, "did:plc:"+strings.Repeat("a", maxHandleDIDBytes))
			},
			wantErr: "exceeds",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := newTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != handleDIDPath {
					http.NotFound(w, r)
					return
				}
				test.handler(w, r)
			}))
			host := strings.TrimPrefix(server.URL, "https://")

			got, err := testDiscoveryClient("https://pds.example.com").fetchWellKnownDID(context.Background(), host)
			if test.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantErr) {
					t.Fatalf("error = %v, want containing %q", err, test.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("fetchWellKnownDID: %v", err)
			}
			if got != test.want {
				t.Fatalf("DID = %q, want %q", got, test.want)
			}
		})
	}
}

func TestHandleDID(t *testing.T) {
	const (
		did      = "did:plc:alice123"
		otherDID = "did:plc:other456"
	)
	server := newTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeText(w, http.StatusOK, did)
	}))
	host := strings.TrimPrefix(server.URL, "https://")

	t.Run("well-known only", func(t *testing.T) {
		client := testDiscoveryClient("https://pds.example.com")
		client.LookupTXT = func(context.Context, string) ([]string, error) {
			return nil, errors.New("no record")
		}
		got, err := client.handleDID(context.Background(), host)
		if err != nil {
			t.Fatalf("handleDID: %v", err)
		}
		if got != did {
			t.Fatalf("DID = %q, want %q", got, did)
		}
	})

	t.Run("txt only", func(t *testing.T) {
		client := testDiscoveryClient("https://pds.example.com")
		client.handleToDID = nil
		client.LookupTXT = func(context.Context, string) ([]string, error) {
			return []string{"v=other", "did=" + otherDID}, nil
		}
		// The well-known lookup for a reserved TLD fails without network I/O.
		got, err := client.handleDID(context.Background(), "alice.example.invalid")
		if err != nil {
			t.Fatalf("handleDID: %v", err)
		}
		if got != otherDID {
			t.Fatalf("DID = %q, want %q", got, otherDID)
		}
	})

	t.Run("sources agree", func(t *testing.T) {
		client := testDiscoveryClient("https://pds.example.com")
		client.LookupTXT = func(context.Context, string) ([]string, error) {
			return []string{"did=" + did}, nil
		}
		got, err := client.handleDID(context.Background(), host)
		if err != nil {
			t.Fatalf("handleDID: %v", err)
		}
		if got != did {
			t.Fatalf("DID = %q, want %q", got, did)
		}
	})

	t.Run("sources disagree", func(t *testing.T) {
		client := testDiscoveryClient("https://pds.example.com")
		client.LookupTXT = func(context.Context, string) ([]string, error) {
			return []string{"did=" + otherDID}, nil
		}
		_, err := client.handleDID(context.Background(), host)
		if !errors.Is(err, ErrMixUp) {
			t.Fatalf("error = %v, want ErrMixUp", err)
		}
	})

	t.Run("ambiguous txt records", func(t *testing.T) {
		client := testDiscoveryClient("https://pds.example.com")
		client.LookupTXT = func(context.Context, string) ([]string, error) {
			return []string{"did=" + did, "did=" + otherDID}, nil
		}
		_, err := client.handleDID(context.Background(), "alice.example.invalid")
		if !errors.Is(err, ErrMixUp) {
			t.Fatalf("error = %v, want ErrMixUp", err)
		}
	})

	// A DNS conflict must never be resolved by the .well-known document: a
	// handle that publishes two DIDs is ambiguous, not the well-known DID.
	t.Run("ambiguous txt records are not masked by well-known", func(t *testing.T) {
		client := testDiscoveryClient("https://pds.example.com")
		client.LookupTXT = func(context.Context, string) ([]string, error) {
			return []string{"did=" + did, "did=" + otherDID}, nil
		}
		if _, err := client.handleDID(context.Background(), host); !errors.Is(err, ErrMixUp) {
			t.Fatalf("error = %v, want ErrMixUp", err)
		}
	})

	// A malformed record is present but unusable, so it must not be masked by
	// the .well-known document either.
	t.Run("malformed txt record is not masked by well-known", func(t *testing.T) {
		client := testDiscoveryClient("https://pds.example.com")
		client.LookupTXT = func(context.Context, string) ([]string, error) {
			return []string{"did=not-a-did"}, nil
		}
		if _, err := client.handleDID(context.Background(), host); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("error = %v, want ErrInvalidInput", err)
		}
	})

	t.Run("txt record without did", func(t *testing.T) {
		client := testDiscoveryClient("https://pds.example.com")
		client.LookupTXT = func(context.Context, string) ([]string, error) {
			return []string{"v=spf1 -all"}, nil
		}
		_, err := client.handleDID(context.Background(), "alice.example.invalid")
		if err == nil {
			t.Fatal("want an error when no source names a DID")
		}
	})

	t.Run("both sources fail", func(t *testing.T) {
		client := testDiscoveryClient("https://pds.example.com")
		client.LookupTXT = func(context.Context, string) ([]string, error) {
			return nil, errors.New("nxdomain")
		}
		if _, err := client.handleDID(context.Background(), "alice.example.invalid"); err == nil {
			t.Fatal("want an error when neither source answers")
		}
	})
}

func TestNormaliseHandle(t *testing.T) {
	tests := []struct {
		in    string
		want  string
		error bool
	}{
		{in: "alice.example.com", want: "alice.example.com"},
		{in: "  Alice.Example.COM ", want: "alice.example.com"},
		{in: "a-b.c-d.example", want: "a-b.c-d.example"},
		{in: "alice.xn--p1ai", want: "alice.xn--p1ai"},
		{in: "", error: true},
		{in: "alice", error: true},
		{in: "alice.123", error: true},
		{in: "-alice.example.com", error: true},
		{in: "alice-.example.com", error: true},
		{in: "al ice.example.com", error: true},
		{in: "alice.example.com/path", error: true},
		{in: "alice.example.com:443", error: true},
		{in: "https://alice.example.com", error: true},
		{in: strings.Repeat("a", 64) + ".example.com", error: true},
	}
	for _, test := range tests {
		got, err := normaliseHandle(test.in)
		if test.error {
			if err == nil {
				t.Fatalf("normaliseHandle(%q) = %q, want an error", test.in, got)
			}
			continue
		}
		if err != nil {
			t.Fatalf("normaliseHandle(%q): %v", test.in, err)
		}
		if got != test.want {
			t.Fatalf("normaliseHandle(%q) = %q, want %q", test.in, got, test.want)
		}
	}
}

func TestValidDID(t *testing.T) {
	valid := []string{
		"did:plc:abc123",
		"did:web:example.com",
		"did:web:example.com:user:alice",
		"did:plc:AbC-_.123",
	}
	invalid := []string{
		"",
		"did:",
		"did:plc:",
		"did::abc",
		"did:PLC:abc",
		"did:plc:abc/def",
		"did:plc:abc#frag",
		"did:plc:abc?x=1",
		" did:plc:abc",
		"did:plc:abc ",
		strings.Repeat("a", 600),
	}
	for _, did := range valid {
		if !validDID(did) {
			t.Fatalf("validDID(%q) = false, want true", did)
		}
	}
	for _, did := range invalid {
		if validDID(did) {
			t.Fatalf("validDID(%q) = true, want false", did)
		}
	}
}

func TestClientValidation(t *testing.T) {
	tests := []struct {
		name   string
		client *Client
	}{
		{name: "nil client", client: nil},
		{name: "no http client", client: &Client{}},
		{name: "no resolver", client: &Client{HTTP: testHTTPClient()}},
		{
			name: "bad config",
			client: &Client{
				HTTP:       testHTTPClient(),
				ResolveDID: func(context.Context, string) (string, error) { return "", nil },
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := test.client.ResolveInput(context.Background(), "https://pds.example.com"); !errors.Is(err, ErrInvalidInput) {
				t.Fatalf("error = %v, want ErrInvalidInput", err)
			}
		})
	}
}

// TestFetchAuthServerRejectsTrailingSlashIssuer keeps the issuer byte-exact:
// stripping a slash would sign client assertions for an audience the server
// never named.
func TestFetchAuthServerRejectsTrailingSlashIssuer(t *testing.T) {
	server, as, _ := wellKnownServer(t)
	*as = validASDoc(server.URL + "/")

	if _, err := testDiscoveryClient(server.URL).FetchAuthServer(context.Background(), server.URL); !errors.Is(err, ErrMixUp) {
		t.Fatalf("error = %v, want ErrMixUp", err)
	}
}

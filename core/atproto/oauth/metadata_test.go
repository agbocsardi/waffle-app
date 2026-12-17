package oauth

import (
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"testing"
)

// decodeMetadata decodes a client metadata document.
func decodeMetadata(t *testing.T, cfg ClientConfig) map[string]any {
	t.Helper()
	body, err := cfg.MetadataDocument()
	if err != nil {
		t.Fatalf("MetadataDocument: %v", err)
	}
	doc := map[string]any{}
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatalf("decode metadata: %v", err)
	}
	return doc
}

func TestMetadataLoopback(t *testing.T) {
	tests := []struct {
		name     string
		addr     string
		redirect string
	}{
		{name: "ipv4", addr: "127.0.0.1:8080", redirect: "http://127.0.0.1:8080/oauth/callback"},
		{name: "localhost", addr: "localhost:8080", redirect: "http://127.0.0.1:8080/oauth/callback"},
		{name: "ipv6", addr: "[::1]:9090", redirect: "http://[::1]:9090/oauth/callback"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := ClientConfig{LoopbackAddr: test.addr}
			doc := decodeMetadata(t, cfg)

			wantClientID := "http://localhost?redirect_uri=" + url.QueryEscape(test.redirect) +
				"&scope=" + url.QueryEscape(ScopeDefault)
			if doc["client_id"] != wantClientID {
				t.Fatalf("client_id = %v, want %q", doc["client_id"], wantClientID)
			}

			redirects, ok := doc["redirect_uris"].([]any)
			if !ok || len(redirects) != 1 || redirects[0] != test.redirect {
				t.Fatalf("redirect_uris = %v, want [%s]", doc["redirect_uris"], test.redirect)
			}
			if strings.Contains(test.redirect, "localhost") {
				t.Fatalf("redirect_uri %q must not name localhost", test.redirect)
			}
			if doc["client_uri"] != originOf(test.redirect) {
				t.Fatalf("client_uri = %v, want %q", doc["client_uri"], originOf(test.redirect))
			}
		})
	}
}

func TestMetadataPublicClient(t *testing.T) {
	tests := []struct {
		name     string
		public   string
		clientID string
		redirect string
		clientUI string
	}{
		{
			name:     "origin",
			public:   "https://waffle.example.com",
			clientID: "https://waffle.example.com/oauth/client-metadata.json",
			redirect: "https://waffle.example.com/oauth/callback",
			clientUI: "https://waffle.example.com",
		},
		{
			name:     "trailing slash",
			public:   "https://waffle.example.com/",
			clientID: "https://waffle.example.com/oauth/client-metadata.json",
			redirect: "https://waffle.example.com/oauth/callback",
			clientUI: "https://waffle.example.com",
		},
		{
			name:     "subpath",
			public:   "https://example.com/waffle/",
			clientID: "https://example.com/waffle/oauth/client-metadata.json",
			redirect: "https://example.com/waffle/oauth/callback",
			clientUI: "https://example.com/waffle",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			doc := decodeMetadata(t, ClientConfig{PublicURL: test.public})
			if doc["client_id"] != test.clientID {
				t.Fatalf("client_id = %v, want %q", doc["client_id"], test.clientID)
			}
			if doc["client_uri"] != test.clientUI {
				t.Fatalf("client_uri = %v, want %q", doc["client_uri"], test.clientUI)
			}
			redirects, ok := doc["redirect_uris"].([]any)
			if !ok || len(redirects) != 1 || redirects[0] != test.redirect {
				t.Fatalf("redirect_uris = %v, want [%s]", doc["redirect_uris"], test.redirect)
			}
		})
	}
}

func TestMetadataDocumentFields(t *testing.T) {
	doc := decodeMetadata(t, ClientConfig{LoopbackAddr: "127.0.0.1:8080"})

	want := map[string]any{
		"client_name":                defaultClientName,
		"token_endpoint_auth_method": "none",
		"application_type":           "web",
		"dpop_bound_access_tokens":   true,
		"scope":                      ScopeDefault,
		"grant_types":                []any{"authorization_code", "refresh_token"},
		"response_types":             []any{"code"},
	}
	for key, value := range want {
		got, ok := doc[key]
		if !ok {
			t.Fatalf("metadata is missing %q", key)
		}
		switch wantValue := value.(type) {
		case []any:
			gotSlice, ok := got.([]any)
			if !ok || len(gotSlice) != len(wantValue) {
				t.Fatalf("%s = %v, want %v", key, got, value)
			}
			for i := range wantValue {
				if gotSlice[i] != wantValue[i] {
					t.Fatalf("%s = %v, want %v", key, got, value)
				}
			}
		default:
			if got != value {
				t.Fatalf("%s = %v, want %v", key, got, value)
			}
		}
	}
}

func TestMetadataCustomScopeAndName(t *testing.T) {
	cfg := ClientConfig{LoopbackAddr: "127.0.0.1:8080", Scope: "atproto", ClientName: "Waffle Dev"}
	doc := decodeMetadata(t, cfg)

	if doc["scope"] != "atproto" {
		t.Fatalf("scope = %v, want atproto", doc["scope"])
	}
	if doc["client_name"] != "Waffle Dev" {
		t.Fatalf("client_name = %v", doc["client_name"])
	}
	clientID, ok := doc["client_id"].(string)
	if !ok {
		t.Fatalf("client_id = %v", doc["client_id"])
	}
	if !strings.HasSuffix(clientID, "&scope="+url.QueryEscape("atproto")) {
		t.Fatalf("client_id = %q, want the custom scope", clientID)
	}
}

func TestMetadataRejectsBadConfig(t *testing.T) {
	tests := []struct {
		name string
		cfg  ClientConfig
	}{
		{name: "no configuration", cfg: ClientConfig{}},
		{name: "http public url", cfg: ClientConfig{PublicURL: "http://waffle.example.com"}},
		{name: "public url without scheme", cfg: ClientConfig{PublicURL: "waffle.example.com"}},
		{name: "public url with query", cfg: ClientConfig{PublicURL: "https://waffle.example.com?x=1"}},
		{name: "public url with fragment", cfg: ClientConfig{PublicURL: "https://waffle.example.com#x"}},
		{name: "public url with credentials", cfg: ClientConfig{PublicURL: "https://u:p@waffle.example.com"}},
		{name: "loopback without port", cfg: ClientConfig{LoopbackAddr: "127.0.0.1"}},
		{name: "loopback on 0.0.0.0", cfg: ClientConfig{LoopbackAddr: "0.0.0.0:8080"}},
		{name: "loopback on a hostname", cfg: ClientConfig{LoopbackAddr: "example.com:8080"}},
		{name: "loopback port zero", cfg: ClientConfig{LoopbackAddr: "127.0.0.1:0"}},
		{name: "loopback port out of range", cfg: ClientConfig{LoopbackAddr: "127.0.0.1:70000"}},
		{name: "loopback port not numeric", cfg: ClientConfig{LoopbackAddr: "127.0.0.1:http"}},
		{name: "loopback with scheme", cfg: ClientConfig{LoopbackAddr: "http://127.0.0.1:8080"}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := test.cfg.MetadataDocument(); !errors.Is(err, ErrInvalidInput) {
				t.Fatalf("error = %v, want ErrInvalidInput", err)
			}
			if _, _, err := test.cfg.endpoints(); !errors.Is(err, ErrInvalidInput) {
				t.Fatalf("endpoints error = %v, want ErrInvalidInput", err)
			}
		})
	}
}

func TestMetadataDefaultsScope(t *testing.T) {
	if got := (ClientConfig{}).scope(); got != ScopeDefault {
		t.Fatalf("scope() = %q, want %q", got, ScopeDefault)
	}
	if got := (ClientConfig{Scope: "  "}).scope(); got != ScopeDefault {
		t.Fatalf("scope() = %q, want %q", got, ScopeDefault)
	}
	if got := (ClientConfig{Scope: "atproto"}).scope(); got != "atproto" {
		t.Fatalf("scope() = %q, want atproto", got)
	}
}

// TestMetadataPublicClientUnchanged pins the exact bytes a public client
// publishes, so the confidential-client fields never leak into it.
func TestMetadataPublicClientUnchanged(t *testing.T) {
	body, err := ClientConfig{PublicURL: "https://waffle.example.com"}.MetadataDocument()
	if err != nil {
		t.Fatalf("MetadataDocument: %v", err)
	}
	want := `{"client_id":"https://waffle.example.com/oauth/client-metadata.json",` +
		`"client_name":"Waffle",` +
		`"client_uri":"https://waffle.example.com",` +
		`"redirect_uris":["https://waffle.example.com/oauth/callback"],` +
		`"grant_types":["authorization_code","refresh_token"],` +
		`"response_types":["code"],` +
		`"scope":"atproto transition:generic",` +
		`"token_endpoint_auth_method":"none",` +
		`"application_type":"web",` +
		`"dpop_bound_access_tokens":true}`
	if string(body) != want {
		t.Fatalf("public metadata = %s\nwant %s", body, want)
	}

	doc := decodeMetadata(t, ClientConfig{LoopbackAddr: "127.0.0.1:8080"})
	for _, key := range []string{"jwks_uri", "token_endpoint_auth_signing_alg"} {
		if _, ok := doc[key]; ok {
			t.Fatalf("public metadata carries %q: %v", key, doc)
		}
	}
	if doc["token_endpoint_auth_method"] != "none" {
		t.Fatalf("token_endpoint_auth_method = %v, want none", doc["token_endpoint_auth_method"])
	}
}

func TestMetadataConfidential(t *testing.T) {
	tests := []struct {
		name    string
		public  string
		jwksURI string
	}{
		{
			name:    "origin",
			public:  "https://waffle.example.com",
			jwksURI: "https://waffle.example.com/oauth/jwks.json",
		},
		{
			name:    "trailing slash",
			public:  "https://waffle.example.com/",
			jwksURI: "https://waffle.example.com/oauth/jwks.json",
		},
		{
			name:    "subpath",
			public:  "https://example.com/waffle/",
			jwksURI: "https://example.com/waffle/oauth/jwks.json",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := ClientConfig{PublicURL: test.public, ClientKey: testClientKey(t)}
			doc := decodeMetadata(t, cfg)

			if doc["token_endpoint_auth_method"] != "private_key_jwt" {
				t.Fatalf("token_endpoint_auth_method = %v, want private_key_jwt", doc["token_endpoint_auth_method"])
			}
			if doc["token_endpoint_auth_signing_alg"] != "ES256" {
				t.Fatalf("token_endpoint_auth_signing_alg = %v, want ES256", doc["token_endpoint_auth_signing_alg"])
			}
			if doc["jwks_uri"] != test.jwksURI {
				t.Fatalf("jwks_uri = %v, want %q", doc["jwks_uri"], test.jwksURI)
			}
			if got := doc["client_id"]; got != test.jwksURI[:len(test.jwksURI)-len(jwksPath)]+clientMetadataPath {
				t.Fatalf("client_id = %v", got)
			}
		})
	}
}

func TestConfidentialLoopbackRejected(t *testing.T) {
	cfg := ClientConfig{LoopbackAddr: "127.0.0.1:8080", ClientKey: testClientKey(t)}
	if _, err := cfg.MetadataDocument(); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("MetadataDocument error = %v, want ErrInvalidInput", err)
	}
	if _, _, err := cfg.endpoints(); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("endpoints error = %v, want ErrInvalidInput", err)
	}
	if _, err := cfg.JWKS(); err != nil {
		t.Fatalf("JWKS does not depend on the endpoint mode: %v", err)
	}
}

func TestScopeForPermissionSet(t *testing.T) {
	got, err := ScopeForPermissionSet("app.waffle.temp.authBasic")
	if err != nil {
		t.Fatalf("ScopeForPermissionSet: %v", err)
	}
	if got != ScopePermissionSetTemp {
		t.Fatalf("got %q, want %q", got, ScopePermissionSetTemp)
	}
	for _, bad := range []string{"", "authBasic", "app.waffle", "app.waffle.temp.authBasic extra", "app..waffle.authBasic", "https://waffle.app/authBasic"} {
		if _, err := ScopeForPermissionSet(bad); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("ScopeForPermissionSet(%q) error = %v, want ErrInvalidInput", bad, err)
		}
	}

	doc := decodeMetadata(t, ClientConfig{
		NativeClientID:    "https://ios.waffle.app/oauth/client-metadata.json",
		NativeRedirectURI: "app.waffle.ios:/oauth/callback",
		Scope:             ScopePermissionSetTemp,
	})
	if doc["scope"] != ScopePermissionSetTemp {
		t.Fatalf("metadata scope = %v, want %q", doc["scope"], ScopePermissionSetTemp)
	}
	if _, err := (ClientConfig{
		PublicURL: "https://waffle.example.com",
		Scope:     "include:app.waffle.temp.authBasic",
	}).MetadataDocument(); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("scope missing atproto error = %v, want ErrInvalidInput", err)
	}
	granted, err := grantedScope("blob:application/octet-stream include:app.waffle.temp.authBasic atproto", ScopePermissionSetTemp)
	if err != nil {
		t.Fatalf("grantedScope reordered permission set: %v", err)
	}
	if granted == "" {
		t.Fatal("empty granted scope")
	}
	if _, err := grantedScope("atproto include:app.waffle.temp.authBasic", ScopePermissionSetTemp); err == nil {
		t.Fatal("grantedScope accepted response missing blob scope")
	}
}

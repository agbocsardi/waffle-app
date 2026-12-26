package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

const (
	// testNativeClientID is the static client metadata document a native app
	// publishes. The custom-scheme tests reverse its hostname (ios.waffle.app
	// becomes app.waffle.ios), which the AT Protocol OAuth spec requires.
	testNativeClientID = "https://ios.waffle.app/oauth/client-metadata.json"
	// testIOSScheme is the iOS app's callback scheme: the bundle identifier.
	testIOSScheme = "app.waffle.ios"
)

func nativeConfig() ClientConfig {
	return ClientConfig{
		NativeClientID:    testNativeClientID,
		NativeRedirectURI: testIOSScheme + ":/oauth/callback",
	}
}

func TestMetadataNativeClient(t *testing.T) {
	doc := decodeMetadata(t, nativeConfig())

	want := map[string]any{
		"client_id":                  testNativeClientID,
		"client_name":                defaultClientName,
		"client_uri":                 "https://ios.waffle.app",
		"application_type":           "native",
		"token_endpoint_auth_method": "none",
		"scope":                      ScopeDefault,
		"grant_types":                []any{"authorization_code", "refresh_token"},
		"response_types":             []any{"code"},
		"dpop_bound_access_tokens":   true,
	}
	for key, value := range want {
		got, ok := doc[key]
		if !ok {
			t.Fatalf("metadata is missing %q", key)
		}
		if slice, ok := value.([]any); ok {
			gotSlice, ok := got.([]any)
			if !ok || len(gotSlice) != len(slice) {
				t.Fatalf("%s = %v, want %v", key, got, value)
			}
			for i := range slice {
				if gotSlice[i] != slice[i] {
					t.Fatalf("%s = %v, want %v", key, got, value)
				}
			}
			continue
		}
		if got != value {
			t.Fatalf("%s = %v, want %v", key, got, value)
		}
	}

	if len(doc) != 10 {
		t.Fatalf("metadata carries %d fields, want the 10 a native public client publishes: %v", len(doc), doc)
	}

	redirects, ok := doc["redirect_uris"].([]any)
	if !ok || len(redirects) != 1 || redirects[0] != testIOSScheme+":/oauth/callback" {
		t.Fatalf("redirect_uris = %v", doc["redirect_uris"])
	}
	// A native client is always public: no key material is ever published.
	for _, key := range []string{"jwks_uri", "token_endpoint_auth_signing_alg", "jwks"} {
		if _, ok := doc[key]; ok {
			t.Fatalf("native metadata carries %q: %v", key, doc)
		}
	}

	clientID, redirectURI, err := configEndpoints(nativeConfig())
	if err != nil {
		t.Fatalf("endpoints: %v", err)
	}
	if clientID != testNativeClientID || redirectURI != testIOSScheme+":/oauth/callback" {
		t.Fatalf("endpoints = %q, %q", clientID, redirectURI)
	}
}

// TestMetadataNativeUniversalLink covers the other redirect form the spec
// allows for native clients: an https URL on the client_id origin, which the
// app handles as a universal/app link.
func TestMetadataNativeUniversalLink(t *testing.T) {
	cfg := ClientConfig{
		NativeClientID:    testNativeClientID,
		NativeRedirectURI: "https://ios.waffle.app/oauth/callback",
	}
	doc := decodeMetadata(t, cfg)
	if doc["application_type"] != "native" {
		t.Fatalf("application_type = %v, want native", doc["application_type"])
	}
	redirects, _ := doc["redirect_uris"].([]any)
	if len(redirects) != 1 || redirects[0] != "https://ios.waffle.app/oauth/callback" {
		t.Fatalf("redirect_uris = %v", doc["redirect_uris"])
	}
}

func TestMetadataNativeRejectsBadConfig(t *testing.T) {
	tests := []struct {
		name string
		cfg  ClientConfig
	}{
		{
			name: "client id on http",
			cfg:  ClientConfig{NativeClientID: "http://ios.waffle.app/oauth/client-metadata.json", NativeRedirectURI: "app.waffle.ios:/cb"},
		},
		{
			name: "client id with a port",
			cfg:  ClientConfig{NativeClientID: "https://ios.waffle.app:8443/oauth/client-metadata.json", NativeRedirectURI: "app.waffle.ios:/cb"},
		},
		{
			name: "client id with a query",
			cfg:  ClientConfig{NativeClientID: testNativeClientID + "?v=1", NativeRedirectURI: "app.waffle.ios:/cb"},
		},
		{
			name: "client id with a fragment",
			cfg:  ClientConfig{NativeClientID: testNativeClientID + "#top", NativeRedirectURI: "app.waffle.ios:/cb"},
		},
		{
			name: "client id with credentials",
			cfg:  ClientConfig{NativeClientID: "https://u:p@ios.waffle.app/oauth/client-metadata.json", NativeRedirectURI: "app.waffle.ios:/cb"},
		},
		{
			name: "client id without a scheme",
			cfg:  ClientConfig{NativeClientID: "ios.waffle.app/oauth/client-metadata.json", NativeRedirectURI: "app.waffle.ios:/cb"},
		},
		{
			name: "redirect without a client id",
			cfg:  ClientConfig{NativeRedirectURI: "app.waffle.ios:/cb"},
		},
		{
			name: "missing redirect",
			cfg:  ClientConfig{NativeClientID: testNativeClientID},
		},
		{
			name: "scheme is not the reversed hostname",
			cfg:  ClientConfig{NativeClientID: testNativeClientID, NativeRedirectURI: "com.waffle.app:/cb"},
		},
		{
			name: "scheme doubles the slash",
			cfg:  ClientConfig{NativeClientID: testNativeClientID, NativeRedirectURI: "app.waffle.ios://cb"},
		},
		{
			name: "scheme without a path",
			cfg:  ClientConfig{NativeClientID: testNativeClientID, NativeRedirectURI: "app.waffle.ios:/"},
		},
		{
			name: "scheme without the single slash",
			cfg:  ClientConfig{NativeClientID: testNativeClientID, NativeRedirectURI: "app.waffle.ios:cb"},
		},
		{
			name: "redirect with a query",
			cfg:  ClientConfig{NativeClientID: testNativeClientID, NativeRedirectURI: "app.waffle.ios:/cb?x=1"},
		},
		{
			name: "http redirect",
			cfg:  ClientConfig{NativeClientID: testNativeClientID, NativeRedirectURI: "http://ios.waffle.app/cb"},
		},
		{
			name: "https redirect on another origin",
			cfg:  ClientConfig{NativeClientID: testNativeClientID, NativeRedirectURI: "https://waffle.app/oauth/callback"},
		},
		{
			name: "https redirect with a port",
			cfg:  ClientConfig{NativeClientID: testNativeClientID, NativeRedirectURI: "https://ios.waffle.app:8443/cb"},
		},
		{
			name: "native client_id with a public url",
			cfg:  ClientConfig{NativeClientID: testNativeClientID, NativeRedirectURI: "app.waffle.ios:/cb", PublicURL: "https://waffle.example.com"},
		},
		{
			name: "native client_id with a loopback address",
			cfg:  ClientConfig{NativeClientID: testNativeClientID, NativeRedirectURI: "app.waffle.ios:/cb", LoopbackAddr: "127.0.0.1:8080"},
		},
		{
			name: "native client_id with a private key",
			cfg:  ClientConfig{NativeClientID: testNativeClientID, NativeRedirectURI: "app.waffle.ios:/cb", ClientKey: testClientKey(t)},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := test.cfg.MetadataDocument(); !errors.Is(err, ErrInvalidInput) {
				t.Fatalf("MetadataDocument error = %v, want ErrInvalidInput", err)
			}
			if _, _, err := configEndpoints(test.cfg); !errors.Is(err, ErrInvalidInput) {
				t.Fatalf("endpoints error = %v, want ErrInvalidInput", err)
			}
		})
	}
}

// TestNativeClientFlow runs a login through a native public client and checks
// the authorization request carries the hosted client_id and the app callback.
func TestNativeClientFlow(t *testing.T) {
	f := newFixture(t)
	f.cli.Config = nativeConfig()

	result := f.start(t, testDID)
	if result.ClientID != testNativeClientID {
		t.Fatalf("client id = %q, want %q", result.ClientID, testNativeClientID)
	}
	if result.RedirectURI != testIOSScheme+":/oauth/callback" {
		t.Fatalf("redirect uri = %q", result.RedirectURI)
	}

	calls := f.parCalls()
	if len(calls) != 1 {
		t.Fatalf("PAR calls = %d, want 1", len(calls))
	}
	form := calls[0].form
	if got := form.Get("client_id"); got != testNativeClientID {
		t.Fatalf("PAR client_id = %q, want %q", got, testNativeClientID)
	}
	if got := form.Get("redirect_uri"); got != testIOSScheme+":/oauth/callback" {
		t.Fatalf("PAR redirect_uri = %q", got)
	}
	wantNoClientAssertion(t, form)

	if _, err := f.cli.Exchange(context.Background(), CallbackInput{
		Code:  "code-1",
		State: result.State,
		Iss:   result.Issuer,
	}, result.storedState()); err != nil {
		t.Fatalf("Exchange: %v", err)
	}
	tokenCalls := f.tokenCalls()
	if len(tokenCalls) != 1 {
		t.Fatalf("token calls = %d, want 1", len(tokenCalls))
	}
	if got := tokenCalls[0].form.Get("redirect_uri"); got != testIOSScheme+":/oauth/callback" {
		t.Fatalf("token redirect_uri = %q", got)
	}
	wantNoClientAssertion(t, tokenCalls[0].form)
}

func TestNativeReverseDomainScheme(t *testing.T) {
	tests := []struct {
		clientID string
		redirect string
		wantOK   bool
	}{
		{clientID: "https://ios.waffle.app/m.json", redirect: "app.waffle.ios:/cb", wantOK: true},
		{clientID: "https://waffle.example.com/m.json", redirect: "com.example.waffle:/cb", wantOK: true},
		{clientID: "https://waffle.example.com/m.json", redirect: "COM.EXAMPLE.WAFFLE:/cb", wantOK: true},
		{clientID: "https://waffle.example.com/m.json", redirect: "app.waffle.ios:/cb"},
		{clientID: "https://example.com/m.json", redirect: "example.com:/cb"},
	}
	for _, test := range tests {
		t.Run(test.clientID+" -> "+test.redirect, func(t *testing.T) {
			cfg := ClientConfig{NativeClientID: test.clientID, NativeRedirectURI: test.redirect}
			_, redirectURI, err := configEndpoints(cfg)
			if test.wantOK {
				if err != nil || redirectURI != test.redirect {
					t.Fatalf("endpoints = %q, %v, want %q", redirectURI, err, test.redirect)
				}
				return
			}
			if !errors.Is(err, ErrInvalidInput) {
				t.Fatalf("endpoints error = %v, want ErrInvalidInput", err)
			}
		})
	}
}

// TestNativeClientRejectsKeyBeforeAnyRequest keeps a native client public: a
// configured client key is a configuration error, not something to send.
func TestNativeClientRejectsKeyBeforeAnyRequest(t *testing.T) {
	f := newFixture(t)
	f.cli.Config = ClientConfig{
		NativeClientID:    testNativeClientID,
		NativeRedirectURI: testIOSScheme + ":/oauth/callback",
		ClientKey:         testClientKey(t),
	}
	if _, err := f.cli.Start(context.Background(), testDID); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("error = %v, want ErrInvalidInput", err)
	}
	if got := f.parAttempts.Load(); got != 0 {
		t.Fatalf("PAR attempts = %d, want none", got)
	}
}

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

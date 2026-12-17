package oauth

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/agbocsardi/waffle-app/core/atproto/dpop"
)

func TestRevokeUsesDPoPNonceRetryAndVerifiesIssuer(t *testing.T) {
	var revokeCalls atomic.Int32
	var lastForm url.Values
	var lastDPoP string
	var serverURL string

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case protectedResourcePath:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"resource":              serverURL,
				"authorization_servers": []string{serverURL},
			})
		case authorizationServerPath:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"issuer":                                serverURL,
				"authorization_endpoint":                serverURL + "/authorize",
				"token_endpoint":                        serverURL + "/token",
				"pushed_authorization_request_endpoint": serverURL + "/par",
				"revocation_endpoint":                   serverURL + "/revoke",
				"scopes_supported":                      []string{"atproto", "transition:generic"},
				"dpop_signing_alg_values_supported":     []string{"ES256"},
				"code_challenge_methods_supported":      []string{"S256"},
				"require_pushed_authorization_requests": true,
			})
		case "/revoke":
			raw, _ := io.ReadAll(r.Body)
			lastForm, _ = url.ParseQuery(string(raw))
			lastDPoP = r.Header.Get("DPoP")
			if revokeCalls.Add(1) == 1 {
				w.Header().Set("DPoP-Nonce", "revoke-nonce-1")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `{"error":"use_dpop_nonce"}`)
				return
			}
			w.WriteHeader(http.StatusOK)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	serverURL = srv.URL

	key, err := dpop.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	client := &Client{
		HTTP:   srv.Client(),
		Config: ClientConfig{PublicURL: "https://sippy.example"},
		ResolveDID: func(_ context.Context, did string) (string, error) {
			if did == "did:plc:alice" {
				return serverURL, nil
			}
			return "", ErrInvalidInput
		},
	}

	if err := client.Revoke(context.Background(), "did:plc:alice", serverURL, "https://sippy.example/oauth/client-metadata.json", "refresh-secret", key, ""); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if got := revokeCalls.Load(); got != 2 {
		t.Fatalf("revoke calls = %d, want 2 (with DPoP nonce retry)", got)
	}
	if lastForm.Get("token") != "refresh-secret" || lastForm.Get("token_type_hint") != "refresh_token" || lastForm.Get("client_id") != "https://sippy.example/oauth/client-metadata.json" {
		t.Fatalf("unexpected revoke form: %v", lastForm)
	}
	if strings.TrimSpace(lastDPoP) == "" {
		t.Fatal("missing DPoP proof on revoke")
	}
}

func TestRevokeNoEndpointIsNoOp(t *testing.T) {
	var serverURL string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case protectedResourcePath:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"resource":              serverURL,
				"authorization_servers": []string{serverURL},
			})
		case authorizationServerPath:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"issuer":                                serverURL,
				"authorization_endpoint":                serverURL + "/authorize",
				"token_endpoint":                        serverURL + "/token",
				"pushed_authorization_request_endpoint": serverURL + "/par",
				"scopes_supported":                      []string{"atproto"},
				"dpop_signing_alg_values_supported":     []string{"ES256"},
				"code_challenge_methods_supported":      []string{"S256"},
			})
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	serverURL = srv.URL

	key, _ := dpop.GenerateKey()
	client := &Client{
		HTTP:       srv.Client(),
		Config:     ClientConfig{PublicURL: "https://sippy.example"},
		ResolveDID: func(_ context.Context, _ string) (string, error) { return serverURL, nil },
	}
	if err := client.Revoke(context.Background(), "did:plc:alice", serverURL, "https://sippy.example/oauth/client-metadata.json", "tok", key, ""); err != nil {
		t.Fatalf("Revoke without revocation_endpoint should succeed as no-op: %v", err)
	}
}

func TestFetchAuthServerRejectsNonHTTPSRevocationEndpoint(t *testing.T) {
	var serverURL string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":                                serverURL,
			"authorization_endpoint":                serverURL + "/authorize",
			"token_endpoint":                        serverURL + "/token",
			"pushed_authorization_request_endpoint": serverURL + "/par",
			"revocation_endpoint":                   "http://insecure.example/revoke",
			"scopes_supported":                      []string{"atproto"},
			"dpop_signing_alg_values_supported":     []string{"ES256"},
			"code_challenge_methods_supported":      []string{"S256"},
		})
	}))
	defer srv.Close()
	serverURL = srv.URL

	client := &Client{
		HTTP:   srv.Client(),
		Config: ClientConfig{PublicURL: "https://sippy.example"},
	}
	if _, err := client.FetchAuthServer(context.Background(), serverURL); err == nil {
		t.Fatal("FetchAuthServer accepted non-https revocation_endpoint")
	}
}

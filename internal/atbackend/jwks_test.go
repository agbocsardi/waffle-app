package atbackend

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"waffle-app/internal/atproto/dpop"
	"waffle-app/internal/atproto/oauth"
)

// TestOAuthJWKS covers the published key set: it exists only for a deployed
// confidential client, and never carries the private scalar.
func TestOAuthJWKS(t *testing.T) {
	key, err := dpop.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}

	t.Run("public client", func(t *testing.T) {
		srv := &Server{OAuthConfig: oauth.ClientConfig{PublicURL: oauthPublic}}
		rec := httptest.NewRecorder()
		srv.OAuthJWKS(rec, httptest.NewRequest(http.MethodGet, "/oauth/jwks.json", nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404", rec.Code)
		}
	})

	t.Run("confidential loopback client", func(t *testing.T) {
		srv := &Server{OAuthConfig: oauth.ClientConfig{LoopbackAddr: "127.0.0.1:8080", ClientKey: key}}
		rec := httptest.NewRecorder()
		srv.OAuthJWKS(rec, httptest.NewRequest(http.MethodGet, "/oauth/jwks.json", nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404", rec.Code)
		}
	})

	t.Run("unconfigured", func(t *testing.T) {
		srv := &Server{}
		rec := httptest.NewRecorder()
		srv.OAuthJWKS(rec, httptest.NewRequest(http.MethodGet, "/oauth/jwks.json", nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404", rec.Code)
		}
	})

	t.Run("oauth login disabled", func(t *testing.T) {
		cfg := oauth.ClientConfig{PublicURL: oauthPublic, ClientKey: key}
		srv := &Server{OAuthConfig: cfg, OAuthLogin: false}

		mux := http.NewServeMux()
		Register(mux, srv)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/oauth/jwks.json", nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404", rec.Code)
		}
	})

	t.Run("confidential client", func(t *testing.T) {
		cfg := oauth.ClientConfig{PublicURL: oauthPublic, ClientKey: key}
		srv := &Server{OAuthConfig: cfg, OAuthLogin: true}

		mux := http.NewServeMux()
		Register(mux, srv)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/oauth/jwks.json", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (%s)", rec.Code, rec.Body.String())
		}
		if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
			t.Fatalf("Content-Type = %q", ct)
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "public, max-age=300" {
			t.Fatalf("Cache-Control = %q", cc)
		}
		if strings.Contains(rec.Body.String(), `"d"`) {
			t.Fatalf("response leaks the private scalar: %s", rec.Body.String())
		}

		var doc struct {
			Keys []map[string]any `json:"keys"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
			t.Fatalf("decode JWKS: %v", err)
		}
		if len(doc.Keys) != 1 {
			t.Fatalf("JWKS has %d keys, want 1", len(doc.Keys))
		}
		want := map[string]any{
			"kty": "EC",
			"crv": "P-256",
			"kid": cfg.KeyID(),
			"use": "sig",
			"alg": "ES256",
		}
		for name, value := range want {
			if doc.Keys[0][name] != value {
				t.Fatalf("key %s = %v, want %v", name, doc.Keys[0][name], value)
			}
		}

		// The served key must be usable to verify a client assertion.
		jwk := dpop.PublicJWK(key)
		if doc.Keys[0]["x"] != jwk.X || doc.Keys[0]["y"] != jwk.Y {
			t.Fatalf("key coordinates = %v/%v, want %q/%q", doc.Keys[0]["x"], doc.Keys[0]["y"], jwk.X, jwk.Y)
		}
	})
}

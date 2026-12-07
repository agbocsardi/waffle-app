package oauth

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/agbocsardi/waffle-app/core/atproto/dpop"
)

func TestRefresh(t *testing.T) {
	f := newFixture(t)
	key, err := dpop.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}

	tokens, err := f.cli.Refresh(context.Background(), testDID, f.authServer(), testClientID, "refresh-0", key, "")
	if err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if tokens.DID != testDID || tokens.PDSURL != f.pdsOrigin() || tokens.Issuer != f.authServer() {
		t.Fatalf("token set = %+v", tokens)
	}
	if tokens.AccessToken != "access-1" || tokens.RefreshToken != "refresh-1" {
		t.Fatalf("token set = %+v", tokens)
	}
	if tokens.DPoPKey != key {
		t.Fatal("token set did not keep the session DPoP key")
	}
	if remaining := time.Until(tokens.ExpiresAt); remaining < 59*time.Minute || remaining > 61*time.Minute {
		t.Fatalf("expiry in %v, want about an hour", remaining)
	}

	calls := f.tokenCalls()
	if len(calls) != 1 {
		t.Fatalf("token calls = %d, want 1", len(calls))
	}
	form := calls[0].form
	want := map[string]string{
		"grant_type":    "refresh_token",
		"refresh_token": "refresh-0",
		"client_id":     testClientID,
	}
	for name, value := range want {
		if form.Get(name) != value {
			t.Fatalf("token form %s = %q, want %q", name, form.Get(name), value)
		}
	}
	if form.Has("scope") || form.Has("code") {
		t.Fatalf("refresh form should carry neither scope nor code: %v", form)
	}
	wantProof(t, calls[0].proof, f.authServer()+"/oauth/token")
}

func TestRefreshInvalidGrantNeedsReauth(t *testing.T) {
	f := newFixture(t)
	key, err := dpop.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	f.setTokenHandler(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant"})
	})

	_, err = f.cli.Refresh(context.Background(), testDID, f.authServer(), testClientID, "stale", key, "")
	if !errors.Is(err, ErrReauthRequired) {
		t.Fatalf("error = %v, want ErrReauthRequired", err)
	}
}

func TestRefreshUnauthorizedNeedsReauth(t *testing.T) {
	f := newFixture(t)
	key, err := dpop.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	f.setTokenHandler(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_token"})
	})

	_, err = f.cli.Refresh(context.Background(), testDID, f.authServer(), testClientID, "stale", key, "")
	if !errors.Is(err, ErrReauthRequired) {
		t.Fatalf("error = %v, want ErrReauthRequired", err)
	}
}

func TestRefreshBadRequestIsNotReauth(t *testing.T) {
	f := newFixture(t)
	key, err := dpop.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	f.setTokenHandler(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
	})

	_, err = f.cli.Refresh(context.Background(), testDID, f.authServer(), testClientID, "token", key, "")
	if err == nil {
		t.Fatal("want an error")
	}
	if errors.Is(err, ErrReauthRequired) {
		t.Fatalf("error = %v, want a plain failure", err)
	}
	if !strings.Contains(err.Error(), "invalid_request") {
		t.Fatalf("error = %v, want the server error name", err)
	}
}

func TestRefreshDPoPNonceRetry(t *testing.T) {
	f := newFixture(t)
	key, err := dpop.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}

	var attempts atomic.Int64
	f.setTokenHandler(func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) == 1 {
			w.Header().Set("DPoP-Nonce", "refresh-nonce")
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "use_dpop_nonce"})
			return
		}
		defaultTokenHandler(w, r)
	})

	tokens, err := f.cli.Refresh(context.Background(), testDID, f.authServer(), testClientID, "refresh-0", key, "stale-nonce")
	if err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if tokens.DPoPNonce != "refresh-nonce" {
		t.Fatalf("DPoP nonce = %q, want refresh-nonce", tokens.DPoPNonce)
	}

	calls := f.tokenCalls()
	if len(calls) != 2 {
		t.Fatalf("token calls = %d, want 2", len(calls))
	}
	if nonce := proofClaims(t, calls[0].proof)["nonce"]; nonce != "stale-nonce" {
		t.Fatalf("first proof nonce = %v, want the stored stale-nonce", nonce)
	}
	if nonce := proofClaims(t, calls[1].proof)["nonce"]; nonce != "refresh-nonce" {
		t.Fatalf("retry proof nonce = %v, want refresh-nonce", nonce)
	}
}

func TestRefreshRejectsDifferentSubject(t *testing.T) {
	f := newFixture(t)
	key, err := dpop.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}

	_, err = f.cli.Refresh(context.Background(), "did:plc:someoneelse", f.authServer(), testClientID, "refresh-0", key, "")
	if !errors.Is(err, ErrMixUp) {
		t.Fatalf("error = %v, want ErrMixUp", err)
	}
}

func TestRefreshRejectsAuthorizationServerMixUp(t *testing.T) {
	f := newFixture(t)
	key, err := dpop.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}

	other := newTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, validPRDoc(serverURLOf(r), "https://attacker.example.com"))
	}))
	f.resolveTo(other.URL)

	if _, err := f.cli.Refresh(context.Background(), testDID, f.authServer(), testClientID, "refresh-0", key, ""); !errors.Is(err, ErrMixUp) {
		t.Fatalf("error = %v, want ErrMixUp", err)
	}
	// The refresh token must not reach an issuer that no longer fronts the
	// account's PDS.
	if calls := f.tokenCalls(); len(calls) != 0 {
		t.Fatalf("token calls = %d, want 0 before the issuer is verified", len(calls))
	}
}

func TestRefreshRejectsWrongTokenType(t *testing.T) {
	f := newFixture(t)
	key, err := dpop.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	f.setTokenHandler(func(w http.ResponseWriter, r *http.Request) {
		response := validTokenResponse()
		response["token_type"] = "bearer"
		writeJSON(w, http.StatusOK, response)
	})

	_, err = f.cli.Refresh(context.Background(), testDID, f.authServer(), testClientID, "refresh-0", key, "")
	if err == nil || !strings.Contains(err.Error(), "is not DPoP") {
		t.Fatalf("error = %v, want a token_type rejection", err)
	}
}

func TestRefreshRejectsMissingRotation(t *testing.T) {
	f := newFixture(t)
	key, err := dpop.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	f.setTokenHandler(func(w http.ResponseWriter, r *http.Request) {
		response := validTokenResponse()
		delete(response, "refresh_token")
		writeJSON(w, http.StatusOK, response)
	})

	_, err = f.cli.Refresh(context.Background(), testDID, f.authServer(), testClientID, "refresh-0", key, "")
	if err == nil || !strings.Contains(err.Error(), "missing refresh_token") {
		t.Fatalf("error = %v, want a rotation requirement", err)
	}
}

func TestRefreshValidation(t *testing.T) {
	f := newFixture(t)
	key, err := dpop.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	issuer := f.authServer()

	tests := []struct {
		name         string
		did          string
		issuer       string
		clientID     string
		refreshToken string
		noKey        bool
	}{
		{name: "no DID", did: "", issuer: issuer, clientID: testClientID, refreshToken: "t"},
		{name: "malformed DID", did: "did:plc:", issuer: issuer, clientID: testClientID, refreshToken: "t"},
		{name: "no client id", did: testDID, issuer: issuer, clientID: "", refreshToken: "t"},
		{name: "no refresh token", did: testDID, issuer: issuer, clientID: testClientID, refreshToken: ""},
		{name: "no DPoP key", did: testDID, issuer: issuer, clientID: testClientID, refreshToken: "t", noKey: true},
		{name: "insecure issuer", did: testDID, issuer: "http://as.example.com", clientID: testClientID, refreshToken: "t"},
		{name: "no issuer", did: testDID, issuer: "", clientID: testClientID, refreshToken: "t"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			dpopKey := key
			if test.noKey {
				dpopKey = nil
			}
			_, err := f.cli.Refresh(context.Background(), test.did, test.issuer, test.clientID, test.refreshToken, dpopKey, "")
			if !errors.Is(err, ErrInvalidInput) {
				t.Fatalf("error = %v, want ErrInvalidInput", err)
			}
		})
	}
	if got := f.tokenAttempts.Load(); got != 0 {
		t.Fatalf("token calls = %d, want none", got)
	}
}

func TestRefreshRediscoveresIssuer(t *testing.T) {
	f := newFixture(t)
	key, err := dpop.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	f.editDoc(func(doc *asDoc) { doc.Issuer = "https://evil.example.com" })

	_, err = f.cli.Refresh(context.Background(), testDID, f.authServer(), testClientID, "refresh-0", key, "")
	if !errors.Is(err, ErrMixUp) {
		t.Fatalf("error = %v, want ErrMixUp", err)
	}
	if got := f.tokenAttempts.Load(); got != 0 {
		t.Fatalf("token calls = %d, want none", got)
	}
}

// TestRefreshInvalidClientDoesNotRequireReauth keeps a rejected client
// assertion from destroying a refresh grant that is still good.
func TestRefreshInvalidClientDoesNotRequireReauth(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusBadRequest} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			f := newFixture(t)
			key, err := dpop.GenerateKey()
			if err != nil {
				t.Fatalf("GenerateKey: %v", err)
			}
			f.setTokenHandler(func(w http.ResponseWriter, r *http.Request) {
				writeJSON(w, status, map[string]string{"error": "invalid_client"})
			})

			_, err = f.cli.Refresh(context.Background(), testDID, f.authServer(), testClientID, "refresh-0", key, "")
			if err == nil {
				t.Fatal("want an error")
			}
			if errors.Is(err, ErrReauthRequired) {
				t.Fatalf("error = %v, want a plain failure: an invalid_client rejection says nothing about the grant", err)
			}
			if !strings.Contains(err.Error(), "invalid_client") {
				t.Fatalf("error = %v, want the server error name", err)
			}
		})
	}
}

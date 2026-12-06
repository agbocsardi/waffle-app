package session

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

// newTestServer starts a TLS test server, since the session layer refuses to
// talk to plain http origins.
func newTestServer(t *testing.T, h http.HandlerFunc) (*httptest.Server, *http.Client) {
	t.Helper()
	srv := httptest.NewTLSServer(h)
	t.Cleanup(srv.Close)
	return srv, srv.Client()
}

// testJWT builds an unsigned JWT with the given exp claim. Nothing verifies it:
// only the payload is ever read, to schedule a refresh.
func testJWT(exp time.Time) string {
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
	payload := base64.RawURLEncoding.EncodeToString([]byte(`{"exp":` + strconv.FormatInt(exp.Unix(), 10) + `}`))
	return header + "." + payload + "." + base64.RawURLEncoding.EncodeToString([]byte("signature"))
}

func TestCanonicalHTTPSOrigin(t *testing.T) {
	cases := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{in: "https://pds.example.com", want: "https://pds.example.com"},
		{in: "https://pds.example.com/", want: "https://pds.example.com"},
		{in: "HTTPS://PDS.Example.COM", want: "https://pds.example.com"},
		{in: "https://pds.example.com:8443", want: "https://pds.example.com:8443"},
		{in: "", wantErr: true},
		{in: "http://pds.example.com", wantErr: true},
		{in: "https://", wantErr: true},
		{in: "https://pds.example.com/xrpc", wantErr: true},
		{in: "https://user:pw@pds.example.com", wantErr: true},
		{in: "https://pds.example.com/?a=1", wantErr: true},
		{in: "https://pds.example.com/#frag", wantErr: true},
		{in: "pds.example.com", wantErr: true},
		{in: "ftp://pds.example.com", wantErr: true},
	}
	for _, tc := range cases {
		got, err := canonicalHTTPSOrigin(tc.in)
		if tc.wantErr {
			if err == nil {
				t.Errorf("canonicalHTTPSOrigin(%q) = %q, want error", tc.in, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("canonicalHTTPSOrigin(%q): %v", tc.in, err)
			continue
		}
		if got != tc.want {
			t.Errorf("canonicalHTTPSOrigin(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestCreateSession(t *testing.T) {
	var gotPath, gotMethod, gotBody, gotAuthz string
	srv, hc := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotMethod, gotAuthz = r.URL.Path, r.Method, r.Header.Get("Authorization")
		var body struct {
			Identifier string `json:"identifier"`
			Password   string `json:"password"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotBody = body.Identifier + "/" + body.Password
		writeJSONForTest(w, http.StatusOK, map[string]string{
			"did": "did:plc:alice", "handle": "alice.test",
			"accessJwt": "access-token", "refreshJwt": "refresh-token",
		})
	})

	tokens, err := CreateSession(context.Background(), hc, srv.URL, "alice.test", "hunter2")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if gotMethod != http.MethodPost || gotPath != "/xrpc/com.atproto.server.createSession" {
		t.Fatalf("request = %s %s", gotMethod, gotPath)
	}
	if gotBody != "alice.test/hunter2" {
		t.Fatalf("request body = %q", gotBody)
	}
	if gotAuthz != "" {
		t.Fatalf("createSession must not send Authorization, got %q", gotAuthz)
	}
	want := Tokens{DID: "did:plc:alice", Handle: "alice.test", PDS: srv.URL, AccessJWT: "access-token", RefreshJWT: "refresh-token"}
	if tokens != want {
		t.Fatalf("tokens = %+v, want %+v", tokens, want)
	}
}

func TestCreateSessionInvalidPassword(t *testing.T) {
	srv, hc := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSONForTest(w, http.StatusUnauthorized, map[string]string{"error": "AuthenticationRequired", "message": "bad password"})
	})

	_, err := CreateSession(context.Background(), hc, srv.URL, "alice.test", "wrong")
	if !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("err = %v, want ErrInvalidCredentials", err)
	}
	if strings.Contains(err.Error(), "wrong") {
		t.Fatalf("error leaks the password: %v", err)
	}
}

func TestCreateSessionUpstreamFailureIsNotACredentialFailure(t *testing.T) {
	srv, hc := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSONForTest(w, http.StatusInternalServerError, map[string]string{"error": "InternalServerError"})
	})

	_, err := CreateSession(context.Background(), hc, srv.URL, "alice.test", "hunter2")
	if err == nil {
		t.Fatal("want error")
	}
	if errors.Is(err, ErrInvalidCredentials) || errors.Is(err, ErrReauthRequired) {
		t.Fatalf("err = %v, should not map to a credential error", err)
	}
}

func TestCreateSessionRejectsIncompleteResponse(t *testing.T) {
	cases := map[string]string{
		"no did":     `{"handle":"alice.test","accessJwt":"a","refreshJwt":"r"}`,
		"no access":  `{"did":"did:plc:alice","handle":"alice.test","refreshJwt":"r"}`,
		"no refresh": `{"did":"did:plc:alice","handle":"alice.test","accessJwt":"a"}`,
		"not json":   `<html>`,
		"oversized":  `{"did":"did:plc:alice","handle":"` + strings.Repeat("h", maxXRPCResponse) + `"}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			srv, hc := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(body))
			})
			if _, err := CreateSession(context.Background(), hc, srv.URL, "alice.test", "hunter2"); err == nil {
				t.Fatalf("CreateSession accepted a %s response", name)
			}
		})
	}
}

func TestCreateSessionRejectsBadArguments(t *testing.T) {
	if _, err := CreateSession(context.Background(), nil, "https://pds.example.com", "alice.test", "pw"); err == nil {
		t.Error("nil http client: want error")
	}
	if _, err := CreateSession(context.Background(), http.DefaultClient, "http://pds.example.com", "alice.test", "pw"); err == nil {
		t.Error("plain http origin: want error")
	}
	if _, err := CreateSession(context.Background(), http.DefaultClient, "https://pds.example.com", " ", "pw"); err == nil {
		t.Error("blank identifier: want error")
	}
	if _, err := CreateSession(context.Background(), http.DefaultClient, "https://pds.example.com", "alice.test", ""); err == nil {
		t.Error("empty password: want error")
	}
}

func TestRefreshSession(t *testing.T) {
	var gotAuthz, gotPath string
	srv, hc := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		gotAuthz, gotPath = r.Header.Get("Authorization"), r.URL.Path
		if r.Method != http.MethodPost {
			t.Errorf("method = %s, want POST", r.Method)
		}
		writeJSONForTest(w, http.StatusOK, map[string]string{
			"did": "did:plc:alice", "handle": "alice.test",
			"accessJwt": "fresh-access", "refreshJwt": "fresh-refresh",
		})
	})

	tokens, err := RefreshSession(context.Background(), hc, srv.URL, "old-refresh")
	if err != nil {
		t.Fatalf("RefreshSession: %v", err)
	}
	if gotPath != "/xrpc/com.atproto.server.refreshSession" {
		t.Fatalf("path = %q", gotPath)
	}
	if gotAuthz != "Bearer old-refresh" {
		t.Fatalf("Authorization = %q, want bearer refresh token", gotAuthz)
	}
	if tokens.AccessJWT != "fresh-access" || tokens.RefreshJWT != "fresh-refresh" || tokens.PDS != srv.URL {
		t.Fatalf("tokens = %+v", tokens)
	}
}

func TestRefreshSessionMapsDefinitiveRejections(t *testing.T) {
	cases := []struct {
		name       string
		status     int
		errName    string
		wantReauth bool
	}{
		{"401", http.StatusUnauthorized, "", true},
		{"400 expired", http.StatusBadRequest, "ExpiredToken", true},
		{"400 invalid", http.StatusBadRequest, "InvalidToken", true},
		{"400 other", http.StatusBadRequest, "InvalidRequest", false},
		{"403", http.StatusForbidden, "Forbidden", false},
		{"500", http.StatusInternalServerError, "InternalServerError", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, hc := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
				body := map[string]string{}
				if tc.errName != "" {
					body["error"] = tc.errName
				}
				writeJSONForTest(w, tc.status, body)
			})
			_, err := RefreshSession(context.Background(), hc, srv.URL, "refresh")
			if err == nil {
				t.Fatal("want error")
			}
			if got := errors.Is(err, ErrReauthRequired); got != tc.wantReauth {
				t.Fatalf("ErrReauthRequired = %v, want %v (err: %v)", got, tc.wantReauth, err)
			}
		})
	}
}

func TestRefreshSessionWithoutToken(t *testing.T) {
	_, err := RefreshSession(context.Background(), http.DefaultClient, "https://pds.example.com", "")
	if !errors.Is(err, ErrReauthRequired) {
		t.Fatalf("err = %v, want ErrReauthRequired", err)
	}
}

func TestJWTExpiry(t *testing.T) {
	want := time.Unix(1800000000, 0).UTC()
	if got, ok := jwtExpiry(testJWT(want)); !ok || !got.Equal(want) {
		t.Fatalf("jwtExpiry = %v, %v; want %v", got, ok, want)
	}

	// Padded base64url is accepted too.
	padded := base64.URLEncoding.EncodeToString([]byte(`{"exp":1800000000}`))
	if got, ok := jwtExpiry("header." + padded + ".sig"); !ok || !got.Equal(want) {
		t.Fatalf("jwtExpiry(padded) = %v, %v; want %v", got, ok, want)
	}

	for _, bad := range []string{
		"",
		"not-a-jwt",
		"header.!!!.sig",
		"header." + base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"x"}`)) + ".sig",
		"header." + base64.RawURLEncoding.EncodeToString([]byte(`not json`)) + ".sig",
		"header." + base64.RawURLEncoding.EncodeToString([]byte(`{"exp":"1800000000"}`)) + ".sig",
	} {
		if got, ok := jwtExpiry(bad); ok {
			t.Errorf("jwtExpiry(%q) = %v, want no expiry", bad, got)
		}
	}
}

func writeJSONForTest(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

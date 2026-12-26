package browser

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"tangled.org/agbocsardi.com/sippy/core/atproto/dpop"
	"tangled.org/agbocsardi.com/sippy/core/atproto/oauth"
	"tangled.org/agbocsardi.com/sippy/core/waffle"
)

func TestPendingBoundToTabAndOrigin(t *testing.T) {
	c, err := New("https://free.example")
	if err != nil {
		t.Fatal(err)
	}
	p := Pending{State: "one", Expires: time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC), Login: oauth.StoredState{RedirectURI: "https://free.example/oauth/callback", ClientID: "https://free.example/oauth/client-metadata.json"}}
	for _, cb := range []string{"https://other.example/oauth/callback?state=one&code=a", "https://free.example/oauth/callback?state=two&code=a", "https://free.example/oauth/callback?state=one&code=a&code=b"} {
		if _, err := c.Complete(context.Background(), p, cb); !errors.Is(err, oauth.ErrInvalidInput) && !errors.Is(err, oauth.ErrMixUp) {
			t.Fatalf("bad callback reached exchange: %v", err)
		}
	}
	p.Expires = time.Time{}
	if _, err := c.Complete(context.Background(), p, "https://free.example/oauth/callback?state=one&code=a"); !errors.Is(err, oauth.ErrInvalidInput) {
		t.Fatal(err)
	}
	for _, origin := range []string{"http://free.example", "https://free.example:123", "https://free.example/path", "http://localhost:3000"} {
		if _, err := New(origin); err == nil {
			t.Fatal(origin)
		}
	}
}

func TestUploadReceipt(t *testing.T) {
	s, _ := waffle.NewSealer([]int64{22})
	s.Add(-1, []byte("init"))
	s.Add(0, []byte("segment"))
	r, _, _ := s.Finish()
	ref := r.Media.Init
	if err := checkReceipt(ref, ref); err != nil {
		t.Fatal(err)
	}
	if err := checkReceipt(ref, r.Media.Segments[0].Blob); err == nil {
		t.Fatal("unrelated receipt accepted")
	}
	ref.MimeType = "video/mp4"
	if err := checkReceipt(r.Media.Init, ref); err == nil {
		t.Fatal("wrong mime accepted")
	}
}

func TestRecordKey(t *testing.T) {
	if got := recordKey(1, 1); got != "2222222222323" {
		t.Fatal(got)
	}
	if recordKey(1, 1023) >= recordKey(2, 0) {
		t.Fatal("not chronological")
	}
}

func TestVerifiedDownload(t *testing.T) {
	s, _ := waffle.NewSealer([]int64{1000})
	init, _ := s.Add(-1, []byte("init"))
	s.Add(0, []byte("video"))
	r, key, _ := s.Finish()
	for _, offline := range []bool{false, true} {
		want := []byte("init")
		if offline {
			want = init
		}
		got, err := verifiedDownload(r, key, -1, init, offline)
		if err != nil || string(got) != string(want) {
			t.Fatalf("offline=%v, got %x, err %v", offline, got, err)
		}
		wrong := append([]byte(nil), key...)
		wrong[0] ^= 1
		if data, err := verifiedDownload(r, wrong, -1, init, offline); err == nil || data != nil {
			t.Fatal("returned unauthenticated data")
		}
	}
}

func TestLogoutRevokesAndClearsSession(t *testing.T) {
	var revoked string
	var serverURL string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/oauth-protected-resource":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"resource":              serverURL,
				"authorization_servers": []string{serverURL},
			})
		case "/.well-known/oauth-authorization-server":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"issuer":                                serverURL,
				"authorization_endpoint":                serverURL + "/authorize",
				"token_endpoint":                        serverURL + "/token",
				"pushed_authorization_request_endpoint": serverURL + "/par",
				"revocation_endpoint":                   serverURL + "/revoke",
				"scopes_supported":                      []string{"atproto"},
				"dpop_signing_alg_values_supported":     []string{"ES256"},
				"code_challenge_methods_supported":      []string{"S256"},
			})
		case "/revoke":
			_ = r.ParseForm()
			revoked = r.PostForm.Get("token")
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	serverURL = srv.URL

	key, err := dpop.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	c := &Client{
		clientID: "https://free.example/oauth/client-metadata.json",
		auth: oauth.Client{
			HTTP:       srv.Client(),
			Config:     oauth.ClientConfig{PublicURL: "https://free.example"},
			ResolveDID: func(context.Context, string) (string, error) { return serverURL, nil },
		},
	}
	if err := c.setSession(oauth.TokenSet{
		DID:          "did:plc:alice",
		Issuer:       serverURL,
		PDSURL:       serverURL,
		AccessToken:  "access-1",
		RefreshToken: "refresh-1",
		DPoPKey:      key,
	}); err != nil {
		t.Fatal(err)
	}

	if err := c.Logout(context.Background()); err != nil {
		t.Fatalf("Logout: %v", err)
	}
	if revoked != "refresh-1" {
		t.Fatalf("revoked token = %q, want refresh-1", revoked)
	}
	if c.tokens.RefreshToken != "" || c.tokens.AccessToken != "" || c.acct.DID != "" {
		t.Fatal("Logout left session state behind")
	}
	if err := c.Authorize(context.Background(), "did:plc:alice"); !errors.Is(err, oauth.ErrReauthRequired) {
		t.Fatalf("Authorize after Logout = %v, want ErrReauthRequired", err)
	}
}

func TestNewWithScopeMetadata(t *testing.T) {
	c, err := NewWithScope("https://free.example", oauth.ScopePermissionSetTemp)
	if err != nil {
		t.Fatalf("NewWithScope: %v", err)
	}
	doc, err := c.Metadata()
	if err != nil {
		t.Fatalf("Metadata: %v", err)
	}
	var parsed struct {
		Scope string `json:"scope"`
	}
	if err := json.Unmarshal(doc, &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed.Scope != oauth.ScopePermissionSetTemp {
		t.Fatalf("metadata scope = %q, want %q", parsed.Scope, oauth.ScopePermissionSetTemp)
	}
	if _, err := NewWithScope("https://free.example", "include:app.sippy.temp.authBasic"); !errors.Is(err, oauth.ErrInvalidInput) {
		t.Fatalf("NewWithScope without atproto = %v, want ErrInvalidInput", err)
	}
}

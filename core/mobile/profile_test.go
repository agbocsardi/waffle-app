package mobile

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/agbocsardi/waffle-app/core/atproto/social"
	"github.com/agbocsardi/waffle-app/core/atproto/spaces"
	"github.com/agbocsardi/waffle-app/core/blob"
	"github.com/agbocsardi/waffle-app/core/waffle"
)

func newTestProfileClient(pds, bluesky *httptest.Server) *ProfileClient {
	return &ProfileClient{
		spaces: &spaces.Client{
			HTTP: testHTTPClient(),
			Resolve: func(context.Context, string) (string, error) {
				return pds.URL, nil
			},
		},
		social: &social.Client{
			HTTP:    testHTTPClient(),
			BaseURL: bluesky.URL,
		},
	}
}

func TestNewProfileClient(t *testing.T) {
	c, err := NewProfileClient()
	if err != nil {
		t.Fatalf("NewProfileClient: %v", err)
	}
	if c == nil || c.spaces == nil || c.social == nil {
		t.Fatalf("NewProfileClient returned incomplete client: %+v", c)
	}
}

func TestProfileClientFetchProfileNative(t *testing.T) {
	avatarCID := cidOf(t, "alice-avatar")
	recordCID := cidOf(t, "alice-profile-record")
	socialCalls := 0

	pds := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/xrpc/com.atproto.repo.getRecord" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		if auth := r.Header.Get("Authorization"); auth != "" {
			t.Errorf("public profile read sent Authorization %q", auth)
		}
		q := r.URL.Query()
		if q.Get("repo") != "did:plc:alice" || q.Get("collection") != waffle.ProfileCollection || q.Get("rkey") != waffle.ProfileRKey {
			t.Errorf("getRecord query = %v", q)
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"uri": "at://did:plc:alice/app.waffle.temp.profile/self",
			"cid": recordCID,
			"value": map[string]any{
				"$type":       "app.waffle.temp.profile",
				"displayName": "Alice",
				"timeZone":    "Europe/Budapest",
				"updatedAt":   "2026-12-21T10:00:00Z",
				"avatar": map[string]any{
					"$type":    "blob",
					"ref":      map[string]any{"$link": avatarCID},
					"mimeType": "image/webp",
					"size":     4096,
				},
			},
		})
	}))
	defer pds.Close()

	bluesky := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		socialCalls++
		writeJSON(w, http.StatusOK, map[string]any{"did": "did:plc:alice", "handle": "alice.bsky.social"})
	}))
	defer bluesky.Close()

	c := newTestProfileClient(pds, bluesky)
	prof, err := c.FetchProfile("did:plc:alice")
	if err != nil {
		t.Fatalf("FetchProfile: %v", err)
	}
	want := Profile{
		DID:         "did:plc:alice",
		DisplayName: "Alice",
		TimeZone:    "Europe/Budapest",
		AvatarCID:   avatarCID,
		UpdatedAtMs: time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC).UnixMilli(),
	}
	if *prof != want {
		t.Fatalf("FetchProfile = %+v, want %+v", *prof, want)
	}
	if socialCalls != 0 {
		t.Fatalf("Bluesky was called %d times for a native Sippy profile", socialCalls)
	}
}

func TestProfileClientFetchProfileBlueskyFallback(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
	}{
		{"404 RecordNotFound", http.StatusNotFound, `{"error":"RecordNotFound"}`},
		{"404 plain", http.StatusNotFound, ``},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pds := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/xrpc/com.atproto.repo.getRecord" {
					t.Errorf("unexpected PDS path %s", r.URL.Path)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer pds.Close()

			blueskyCalls := 0
			bluesky := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				blueskyCalls++
				if r.URL.Path != "/xrpc/app.bsky.actor.getProfile" || r.URL.Query().Get("actor") != "did:plc:alice" {
					t.Errorf("unexpected AppView request %s?%s", r.URL.Path, r.URL.RawQuery)
				}
				writeJSON(w, http.StatusOK, map[string]any{
					"did":         "did:plc:alice",
					"handle":      "alice.bsky.social",
					"displayName": " Alice \tSmith ",
					"avatar":      "https://cdn.bsky.app/img/avatar/plain/did:plc:alice/avatar@jpeg",
				})
			}))
			defer bluesky.Close()

			c := newTestProfileClient(pds, bluesky)
			prof, err := c.FetchProfile("did:plc:alice")
			if err != nil {
				t.Fatalf("FetchProfile fallback: %v", err)
			}
			want := Profile{
				DID:         "did:plc:alice",
				Handle:      "alice.bsky.social",
				DisplayName: "Alice Smith",
				AvatarURL:   "https://cdn.bsky.app/img/avatar/plain/did:plc:alice/avatar@jpeg",
				FromBluesky: true,
			}
			if *prof != want {
				t.Fatalf("FetchProfile fallback = %+v, want %+v", *prof, want)
			}
			if blueskyCalls != 1 {
				t.Fatalf("Bluesky calls = %d, want 1", blueskyCalls)
			}
		})
	}
}

func TestProfileClientFetchProfileRejectsMalformedRecord(t *testing.T) {
	cases := map[string]string{
		"wrong type": `{"cid":"x","value":{"$type":"app.waffle.temp.declaration","updatedAt":"2026-12-21T10:00:00Z"}}`,
		"invalid timeZone": `{"cid":"x","value":{"$type":"app.waffle.temp.profile",` +
			`"timeZone":"Mars/Olympus","updatedAt":"2026-12-21T10:00:00Z"}}`,
		"missing updatedAt": `{"cid":"x","value":{"$type":"app.waffle.temp.profile","displayName":"Alice"}}`,
		"invalid avatar": `{"cid":"x","value":{"$type":"app.waffle.temp.profile",` +
			`"updatedAt":"2026-12-21T10:00:00Z","avatar":{"$type":"blob","ref":{"$link":"bad-cid"},` +
			`"mimeType":"image/jpeg","size":10}}}`,
		"value not object":   `{"cid":"x","value":"not-a-record"}`,
		"truncated response": `{"cid":"x","value":{"$type":`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			pds := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, body)
			}))
			defer pds.Close()

			blueskyCalls := 0
			bluesky := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				blueskyCalls++
				writeJSON(w, http.StatusOK, map[string]any{"did": "did:plc:alice", "handle": "alice.bsky.social"})
			}))
			defer bluesky.Close()

			c := newTestProfileClient(pds, bluesky)
			if _, err := c.FetchProfile("did:plc:alice"); err == nil {
				t.Fatal("FetchProfile accepted a malformed profile record")
			}
			if blueskyCalls != 0 {
				t.Fatalf("Bluesky fallback ran %d times for a malformed record", blueskyCalls)
			}
		})
	}
}

func TestProfileClientFetchProfileDoesNotFallbackOnPDSError(t *testing.T) {
	pds := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "InternalServerError"})
	}))
	defer pds.Close()

	blueskyCalls := 0
	bluesky := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		blueskyCalls++
		writeJSON(w, http.StatusOK, map[string]any{"did": "did:plc:alice", "handle": "alice.bsky.social"})
	}))
	defer bluesky.Close()

	c := newTestProfileClient(pds, bluesky)
	if _, err := c.FetchProfile("did:plc:alice"); err == nil {
		t.Fatal("FetchProfile succeeded on PDS 500")
	}
	if blueskyCalls != 0 {
		t.Fatalf("Bluesky fallback ran %d times on PDS 500, want 0", blueskyCalls)
	}
}

func TestProfileClientFetchProfileRejectsBadDID(t *testing.T) {
	calls := 0
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		http.NotFound(w, r)
	}))
	defer srv.Close()

	c := newTestProfileClient(srv, srv)
	for _, did := range []string{"", "   ", "alice.bsky.social", "did:", "did:plc:alice x"} {
		if _, err := c.FetchProfile(did); err == nil {
			t.Fatalf("FetchProfile(%q) succeeded, want error", did)
		}
	}
	if calls != 0 {
		t.Fatalf("FetchProfile made %d requests for invalid DIDs", calls)
	}
}

func TestProfileClientPreviewBlueskyImport(t *testing.T) {
	calls := 0
	bluesky := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/xrpc/app.bsky.actor.getProfile" || r.URL.Query().Get("actor") != "alice.bsky.social" {
			t.Errorf("unexpected AppView request %s?%s", r.URL.Path, r.URL.RawQuery)
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"did":         "did:plc:alice",
			"handle":      "alice.bsky.social",
			"displayName": " Alice \tSmith ",
			"avatar":      "https://cdn.bsky.app/img/avatar/plain/did:plc:alice/avatar@jpeg",
		})
	}))
	defer bluesky.Close()

	c := &ProfileClient{
		social: &social.Client{HTTP: testHTTPClient(), BaseURL: bluesky.URL},
	}
	prof, err := c.PreviewBlueskyImport("@alice.bsky.social")
	if err != nil {
		t.Fatalf("PreviewBlueskyImport: %v", err)
	}
	want := Profile{
		DID:         "did:plc:alice",
		Handle:      "alice.bsky.social",
		DisplayName: "Alice Smith",
		AvatarURL:   "https://cdn.bsky.app/img/avatar/plain/did:plc:alice/avatar@jpeg",
		FromBluesky: true,
	}
	if *prof != want {
		t.Fatalf("PreviewBlueskyImport = %+v, want %+v", *prof, want)
	}
	if calls != 1 {
		t.Fatalf("AppView calls = %d, want 1", calls)
	}
}

func TestProfileClientSaveProfileWithAvatar(t *testing.T) {
	avatarBytes := []byte("\x89PNG\r\n\x1a\n-fake-avatar-bytes")
	avatarCID, err := blob.CIDForRaw(bytes.NewReader(avatarBytes))
	if err != nil {
		t.Fatal(err)
	}
	recordCID := cidOf(t, "saved-profile-record")

	var uploaded []byte
	var putBody map[string]any
	uploadCalls, putCalls := 0, 0

	pds := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if auth := r.Header.Get("Authorization"); !strings.HasPrefix(auth, "DPoP ") {
			t.Errorf("Authorization = %q, want DPoP", auth)
		}
		if r.Header.Get("DPoP") == "" {
			t.Error("missing DPoP proof header")
		}
		switch r.URL.Path {
		case "/xrpc/com.atproto.repo.uploadBlob":
			uploadCalls++
			if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "image/png" {
				t.Errorf("upload request = %s %q", r.Method, r.Header.Get("Content-Type"))
			}
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("read upload body: %v", err)
			}
			uploaded = body
			cid, err := blob.CIDForRaw(bytes.NewReader(body))
			if err != nil {
				t.Errorf("hash uploaded body: %v", err)
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"blob": map[string]any{
					"$type":    "blob",
					"ref":      map[string]any{"$link": cid},
					"mimeType": "image/png",
					"size":     len(body),
				},
			})
		case "/xrpc/com.atproto.repo.putRecord":
			putCalls++
			if r.Method != http.MethodPost {
				t.Errorf("putRecord method = %s", r.Method)
			}
			if err := json.NewDecoder(r.Body).Decode(&putBody); err != nil {
				t.Errorf("decode putRecord body: %v", err)
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"uri": "at://did:plc:alice/app.waffle.temp.profile/self",
				"cid": recordCID,
			})
		default:
			t.Errorf("unexpected PDS path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer pds.Close()

	bluesky := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected Bluesky request %s", r.URL.Path)
		http.NotFound(w, r)
	}))
	defer bluesky.Close()

	c := newTestProfileClient(pds, bluesky)
	session := &Session{
		DID:         "did:plc:alice",
		PDSURL:      pds.URL,
		Issuer:      pds.URL,
		ClientID:    "https://ios.waffle.app/oauth/client-metadata.json",
		AccessToken: "access-token",
	}
	prof, err := c.SaveProfile(session, newPlatformSigner(t), "Alice", "Europe/Budapest", avatarBytes, "image/png")
	if err != nil {
		t.Fatalf("SaveProfile: %v", err)
	}
	if uploadCalls != 1 || putCalls != 1 {
		t.Fatalf("calls upload=%d put=%d, want 1 and 1", uploadCalls, putCalls)
	}
	if !bytes.Equal(uploaded, avatarBytes) {
		t.Fatalf("uploaded bytes mismatch")
	}
	if putBody["repo"] != "did:plc:alice" || putBody["collection"] != waffle.ProfileCollection || putBody["rkey"] != waffle.ProfileRKey {
		t.Fatalf("putRecord body = %v", putBody)
	}
	record, ok := putBody["record"].(map[string]any)
	if !ok {
		t.Fatalf("record = %T, want object", putBody["record"])
	}
	if record["$type"] != waffle.ProfileCollection || record["displayName"] != "Alice" || record["timeZone"] != "Europe/Budapest" {
		t.Fatalf("record fields = %v", record)
	}
	updatedAt, ok := record["updatedAt"].(string)
	if !ok {
		t.Fatalf("updatedAt = %T, want string", record["updatedAt"])
	}
	savedAt, err := time.Parse(time.RFC3339, updatedAt)
	if err != nil {
		t.Fatalf("updatedAt %q is not RFC3339: %v", updatedAt, err)
	}
	avatar, ok := record["avatar"].(map[string]any)
	if !ok {
		t.Fatalf("avatar = %T, want object", record["avatar"])
	}
	ref, _ := avatar["ref"].(map[string]any)
	if ref["$link"] != avatarCID || avatar["mimeType"] != "image/png" || int(avatar["size"].(float64)) != len(avatarBytes) {
		t.Fatalf("saved avatar = %v, want CID %s", avatar, avatarCID)
	}

	want := Profile{
		DID:         "did:plc:alice",
		DisplayName: "Alice",
		TimeZone:    "Europe/Budapest",
		AvatarCID:   avatarCID,
		UpdatedAtMs: savedAt.UnixMilli(),
	}
	if *prof != want {
		t.Fatalf("SaveProfile = %+v, want %+v", *prof, want)
	}
}

func TestProfileClientSaveProfileWithoutAvatar(t *testing.T) {
	var putBody map[string]any
	putCalls, uploadCalls := 0, 0
	pds := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/xrpc/com.atproto.repo.uploadBlob":
			uploadCalls++
			t.Errorf("uploadBlob called without avatar bytes")
			http.Error(w, "unexpected", http.StatusInternalServerError)
		case "/xrpc/com.atproto.repo.putRecord":
			putCalls++
			if err := json.NewDecoder(r.Body).Decode(&putBody); err != nil {
				t.Errorf("decode putRecord body: %v", err)
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"uri": "at://did:plc:alice/app.waffle.temp.profile/self",
				"cid": cidOf(t, "no-avatar-record"),
			})
		default:
			t.Errorf("unexpected PDS path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer pds.Close()

	bluesky := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer bluesky.Close()

	c := newTestProfileClient(pds, bluesky)
	session := &Session{
		DID:         "did:plc:alice",
		PDSURL:      pds.URL,
		Issuer:      pds.URL,
		ClientID:    "https://ios.waffle.app/oauth/client-metadata.json",
		AccessToken: "access-token",
	}
	prof, err := c.SaveProfile(session, newPlatformSigner(t), "Alice", "", nil, "")
	if err != nil {
		t.Fatalf("SaveProfile: %v", err)
	}
	if uploadCalls != 0 || putCalls != 1 {
		t.Fatalf("calls upload=%d put=%d, want 0 and 1", uploadCalls, putCalls)
	}
	record, _ := putBody["record"].(map[string]any)
	if _, hasAvatar := record["avatar"]; hasAvatar {
		t.Fatalf("record has avatar without avatar bytes: %v", record)
	}
	if _, hasTZ := record["timeZone"]; hasTZ {
		t.Fatalf("record has timeZone when empty: %v", record)
	}
	if record["$type"] != waffle.ProfileCollection || record["displayName"] != "Alice" {
		t.Fatalf("record fields = %v", record)
	}
	if prof.AvatarCID != "" || prof.TimeZone != "" || prof.DisplayName != "Alice" || prof.DID != "did:plc:alice" || prof.FromBluesky {
		t.Fatalf("SaveProfile = %+v", *prof)
	}
	if prof.UpdatedAtMs <= 0 {
		t.Fatalf("UpdatedAtMs = %d, want positive", prof.UpdatedAtMs)
	}
}

func TestProfileClientSaveProfileRejectsInvalidInput(t *testing.T) {
	validSession := func(pdsURL string) *Session {
		return &Session{
			DID:         "did:plc:alice",
			PDSURL:      pdsURL,
			Issuer:      pdsURL,
			ClientID:    "https://ios.waffle.app/oauth/client-metadata.json",
			AccessToken: "access-token",
		}
	}
	oversized := make([]byte, 1000001)
	cases := []struct {
		name        string
		session     func(string) *Session
		signer      func(*testing.T) DPoPSigner
		displayName string
		timeZone    string
		avatar      []byte
		avatarMime  string
	}{
		{"nil session", func(string) *Session { return nil }, func(t *testing.T) DPoPSigner { return newPlatformSigner(t) }, "Alice", "", nil, ""},
		{"session missing DID", func(u string) *Session { s := validSession(u); s.DID = ""; return s }, func(t *testing.T) DPoPSigner { return newPlatformSigner(t) }, "Alice", "", nil, ""},
		{"session missing PDS", func(u string) *Session { s := validSession(u); s.PDSURL = ""; return s }, func(t *testing.T) DPoPSigner { return newPlatformSigner(t) }, "Alice", "", nil, ""},
		{"session missing access token", func(u string) *Session { s := validSession(u); s.AccessToken = ""; return s }, func(t *testing.T) DPoPSigner { return newPlatformSigner(t) }, "Alice", "", nil, ""},
		{"nil signer", validSession, func(*testing.T) DPoPSigner { return nil }, "Alice", "", nil, ""},
		{"invalid timezone", validSession, func(t *testing.T) DPoPSigner { return newPlatformSigner(t) }, "Alice", "Mars/Olympus", nil, ""},
		{"Local timezone", validSession, func(t *testing.T) DPoPSigner { return newPlatformSigner(t) }, "Alice", "Local", nil, ""},
		{"long timezone", validSession, func(t *testing.T) DPoPSigner { return newPlatformSigner(t) }, "Alice", strings.Repeat("a", 65), nil, ""},
		{"displayName too long", validSession, func(t *testing.T) DPoPSigner { return newPlatformSigner(t) }, strings.Repeat("é", 65), "", nil, ""},
		{"displayName control char", validSession, func(t *testing.T) DPoPSigner { return newPlatformSigner(t) }, "Alice\nBob", "", nil, ""},
		{"bad avatar mime", validSession, func(t *testing.T) DPoPSigner { return newPlatformSigner(t) }, "Alice", "", []byte("avatar"), "image/gif"},
		{"oversized avatar", validSession, func(t *testing.T) DPoPSigner { return newPlatformSigner(t) }, "Alice", "", oversized, "image/jpeg"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			requests := 0
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "unexpected"})
			}))
			defer srv.Close()

			c := &ProfileClient{
				spaces: &spaces.Client{
					HTTP: testHTTPClient(),
					Resolve: func(context.Context, string) (string, error) {
						return srv.URL, nil
					},
				},
			}
			if _, err := c.SaveProfile(tc.session(srv.URL), tc.signer(t), tc.displayName, tc.timeZone, tc.avatar, tc.avatarMime); err == nil {
				t.Fatal("SaveProfile succeeded, want error")
			}
			if requests != 0 {
				t.Fatalf("SaveProfile made %d network requests, want 0", requests)
			}
		})
	}
}

func TestProfileClientSaveProfileRejectsMismatchedAvatarReceipt(t *testing.T) {
	avatarBytes := []byte("avatar-bytes")
	avatarCID, err := blob.CIDForRaw(bytes.NewReader(avatarBytes))
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]func(map[string]any){
		"cid":  func(blob map[string]any) { blob["ref"].(map[string]any)["$link"] = cidOf(t, "different-avatar") },
		"mime": func(blob map[string]any) { blob["mimeType"] = "image/jpeg" },
		"size": func(blob map[string]any) { blob["size"] = len(avatarBytes) + 1 },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			putCalls := 0
			pds := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/xrpc/com.atproto.repo.uploadBlob":
					ref := map[string]any{
						"$type":    "blob",
						"ref":      map[string]any{"$link": avatarCID},
						"mimeType": "image/png",
						"size":     len(avatarBytes),
					}
					mutate(ref)
					writeJSON(w, http.StatusOK, map[string]any{"blob": ref})
				case "/xrpc/com.atproto.repo.putRecord":
					putCalls++
					writeJSON(w, http.StatusOK, map[string]any{"uri": "at://did:plc:alice/x/y", "cid": "x"})
				default:
					http.NotFound(w, r)
				}
			}))
			defer pds.Close()

			c := newTestProfileClient(pds, pds)
			session := &Session{DID: "did:plc:alice", PDSURL: pds.URL, Issuer: pds.URL, AccessToken: "access-token"}
			if _, err := c.SaveProfile(session, newPlatformSigner(t), "Alice", "", avatarBytes, "image/png"); err == nil {
				t.Fatal("SaveProfile accepted a mismatched avatar upload receipt")
			}
			if putCalls != 0 {
				t.Fatalf("putRecord was called %d times after a bad avatar receipt", putCalls)
			}
		})
	}
}

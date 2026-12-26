package account

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"tangled.org/agbocsardi.com/sippy/core/atproto/social"
)

func TestSocialClientMobileBindings(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/xrpc/app.bsky.actor.searchActorsTypeahead":
			writeJSON(w, http.StatusOK, map[string]any{
				"actors": []map[string]any{
					{"did": "did:plc:alice", "handle": "alice.bsky.social", "displayName": "Alice"},
				},
			})
		case "/xrpc/app.bsky.actor.getProfile":
			writeJSON(w, http.StatusOK, map[string]any{
				"did": "did:plc:alice", "handle": "alice.bsky.social", "displayName": "Alice",
			})
		case "/xrpc/app.bsky.graph.getFollows":
			writeJSON(w, http.StatusOK, map[string]any{
				"cursor": "next-1",
				"follows": []map[string]any{
					{"did": "did:plc:bob", "handle": "bob.bsky.social", "displayName": "Bob"},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	if _, err := NewSocialClient(); err != nil {
		t.Fatalf("NewSocialClient: %v", err)
	}

	c := &SocialClient{client: &social.Client{HTTP: testHTTPClient(), BaseURL: srv.URL}}

	raw, err := c.SearchHandlesJSON("alice", 5)
	if err != nil {
		t.Fatalf("SearchHandlesJSON: %v", err)
	}
	var actors []social.Actor
	if err := json.Unmarshal(raw, &actors); err != nil || len(actors) != 1 || actors[0].Handle != "alice.bsky.social" {
		t.Fatalf("actors = %s, err = %v", raw, err)
	}

	profRaw, err := c.FetchProfileJSON("alice.bsky.social")
	if err != nil {
		t.Fatalf("FetchProfileJSON: %v", err)
	}
	var prof social.Profile
	if err := json.Unmarshal(profRaw, &prof); err != nil || prof.DID != "did:plc:alice" {
		t.Fatalf("profile = %s, err = %v", profRaw, err)
	}

	followsRaw, err := c.FetchFollowsJSON("did:plc:alice", "", 25)
	if err != nil {
		t.Fatalf("FetchFollowsJSON: %v", err)
	}
	var page social.FollowsPage
	if err := json.Unmarshal(followsRaw, &page); err != nil || page.Cursor != "next-1" || len(page.Follows) != 1 {
		t.Fatalf("follows = %s, err = %v", followsRaw, err)
	}
}

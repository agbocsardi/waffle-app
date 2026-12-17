package social

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSearchActorsTypeahead(t *testing.T) {
	var gotPath, gotQuery, gotLimit string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.Query().Get("q")
		gotLimit = r.URL.Query().Get("limit")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"actors": []map[string]any{
				{
					"did":         "did:plc:alice123",
					"handle":      "alice.bsky.social",
					"displayName": "Alice",
					"avatar":      "https://cdn.bsky.app/img/avatar/alice.jpg",
				},
				{
					"did":         "did:web:bob.example",
					"handle":      "bob.example",
					"displayName": "Bob",
					"avatar":      "javascript:alert(1)",
				},
				{
					"did":    "not-a-did",
					"handle": "bad.example",
				},
			},
		})
	}))
	defer srv.Close()

	c := &Client{HTTP: srv.Client(), BaseURL: srv.URL}
	actors, err := c.SearchActorsTypeahead(context.Background(), "  alice ", 5)
	if err != nil {
		t.Fatalf("SearchActorsTypeahead: %v", err)
	}
	if gotPath != "/xrpc/app.bsky.actor.searchActorsTypeahead" {
		t.Fatalf("path = %q", gotPath)
	}
	if gotQuery != "alice" || gotLimit != "5" {
		t.Fatalf("query=%q limit=%q", gotQuery, gotLimit)
	}
	if len(actors) != 2 {
		t.Fatalf("len(actors) = %d, want 2 (malformed DID filtered): %+v", len(actors), actors)
	}
	if actors[0].DID != "did:plc:alice123" || actors[0].Handle != "alice.bsky.social" || actors[0].Avatar != "https://cdn.bsky.app/img/avatar/alice.jpg" {
		t.Fatalf("actors[0] = %+v", actors[0])
	}
	if actors[1].Avatar != "" {
		t.Fatalf("non-https avatar was not stripped: %q", actors[1].Avatar)
	}
}

func TestSearchActorsTypeaheadEmptyQueryMakesNoRequest(t *testing.T) {
	called := false
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	c := &Client{HTTP: srv.Client(), BaseURL: srv.URL}
	actors, err := c.SearchActorsTypeahead(context.Background(), "   ", 8)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if len(actors) != 0 || called {
		t.Fatalf("empty query returned %v or called server=%v", actors, called)
	}
}

func TestGetProfileAndGetFollows(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/xrpc/app.bsky.actor.getProfile":
			if got := r.URL.Query().Get("actor"); got != "alice.bsky.social" {
				t.Errorf("getProfile actor = %q", got)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"did":            "did:plc:alice123",
				"handle":         "alice.bsky.social",
				"displayName":    "Alice",
				"description":    "hello",
				"avatar":         "https://cdn.bsky.app/img/avatar/alice.jpg",
				"followsCount":   12,
				"followersCount": 34,
			})
		case "/xrpc/app.bsky.graph.getFollows":
			if got := r.URL.Query().Get("actor"); got != "did:plc:alice123" {
				t.Errorf("getFollows actor = %q", got)
			}
			if got := r.URL.Query().Get("cursor"); got != "page-1" {
				t.Errorf("getFollows cursor = %q", got)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"cursor": "page-2",
				"follows": []map[string]any{
					{
						"did":         "did:plc:carol",
						"handle":      "carol.bsky.social",
						"displayName": "Carol",
						"avatar":      "https://cdn.bsky.app/img/avatar/carol.jpg",
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := &Client{HTTP: srv.Client(), BaseURL: srv.URL}
	prof, err := c.GetProfile(context.Background(), "alice.bsky.social")
	if err != nil {
		t.Fatalf("GetProfile: %v", err)
	}
	if prof.DID != "did:plc:alice123" || prof.DisplayName != "Alice" || prof.Description != "hello" {
		t.Fatalf("profile = %+v", prof)
	}

	page, err := c.GetFollows(context.Background(), "did:plc:alice123", "page-1", 50)
	if err != nil {
		t.Fatalf("GetFollows: %v", err)
	}
	if page.Cursor != "page-2" || len(page.Follows) != 1 || page.Follows[0].Handle != "carol.bsky.social" {
		t.Fatalf("follows page = %+v", page)
	}
}

func TestRejectsNonHTTPSBaseURLAndOversizedResponse(t *testing.T) {
	c := &Client{BaseURL: "http://public.api.bsky.app"}
	if _, err := c.SearchActorsTypeahead(context.Background(), "alice", 5); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("http baseURL error = %v, want ErrInvalidInput", err)
	}
	if _, err := c.GetProfile(context.Background(), ""); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("empty actor error = %v, want ErrInvalidInput", err)
	}

	big := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"actors":[{"did":"did:plc:x","handle":"` + strings.Repeat("a", maxResponseBytes+64) + `"}]}`))
	}))
	defer big.Close()

	bc := &Client{HTTP: big.Client(), BaseURL: big.URL}
	if _, err := bc.SearchActorsTypeahead(context.Background(), "a", 1); err == nil {
		t.Fatal("oversized response was accepted")
	}
}

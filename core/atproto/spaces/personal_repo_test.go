package spaces

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCreatePersonalSpace(t *testing.T) {
	var gotPath, gotMethod string
	var gotBody map[string]any
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotMethod = r.Method
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"space":"at:space/did:plc:alice/app.waffle.temp.personal/self"}`)
	}))
	defer server.Close()

	client := &Client{HTTP: server.Client()}
	owner := Account{DID: "did:plc:alice", PDS: server.URL, AccessJWT: "tok"}
	uri, err := client.CreatePersonalSpace(context.Background(), owner, "app.waffle.temp.personal")
	if err != nil {
		t.Fatalf("CreatePersonalSpace: %v", err)
	}
	if uri != "at:space/did:plc:alice/app.waffle.temp.personal/self" {
		t.Fatalf("uri = %q", uri)
	}
	if gotMethod != http.MethodPost || gotPath != "/xrpc/com.atproto.space.createSpace" {
		t.Fatalf("request = %s %s", gotMethod, gotPath)
	}
	if gotBody["spaceType"] != "app.waffle.temp.personal" || gotBody["skey"] != "self" {
		t.Fatalf("body = %v", gotBody)
	}
	policy, _ := gotBody["policy"].(map[string]any)
	if policy["$type"] != "com.atproto.personalspace.policy" {
		t.Fatalf("policy = %v", gotBody["policy"])
	}
}

func TestPutRecordInSpace(t *testing.T) {
	var gotPath string
	var gotBody map[string]any
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"uri":"at:space/did:plc:alice/app.waffle.temp.personal/self/did:plc:alice/app.waffle.temp.readState/3k7x","cid":"bafyreiabc"}`)
	}))
	defer server.Close()

	client := &Client{HTTP: server.Client()}
	acct := Account{DID: "did:plc:alice", PDS: server.URL, AccessJWT: "tok"}
	ref, err := client.PutRecord(context.Background(), acct,
		"at:space/did:plc:alice/app.waffle.temp.personal/self",
		"app.waffle.temp.readState", "3k7x",
		map[string]any{"$type": "app.waffle.temp.readState", "lastSeenAt": "2026-12-17T18:00:00Z"},
	)
	if err != nil {
		t.Fatalf("PutRecord: %v", err)
	}
	if ref.CID != "bafyreiabc" {
		t.Fatalf("ref = %+v", ref)
	}
	if gotPath != "/xrpc/com.atproto.space.putRecord" {
		t.Fatalf("path = %q", gotPath)
	}
	if gotBody["repo"] != "did:plc:alice" || gotBody["rkey"] != "3k7x" || gotBody["collection"] != "app.waffle.temp.readState" {
		t.Fatalf("body = %v", gotBody)
	}
	if _, err := client.PutRecord(context.Background(), acct, "at:space/x/y/z", "col", "", map[string]any{}); err == nil {
		t.Fatal("PutRecord accepted empty rkey")
	}
}

func TestPublicRepoPutGetDelete(t *testing.T) {
	var paths []string
	var lastAuth string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.Path)
		lastAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/xrpc/com.atproto.repo.putRecord":
			_, _ = io.WriteString(w, `{"uri":"at://did:plc:bob/app.waffle.temp.declaration/self","cid":"bafyreidecl"}`)
		case "/xrpc/com.atproto.repo.getRecord":
			if r.URL.Query().Get("repo") != "did:plc:bob" || r.URL.Query().Get("rkey") != "self" {
				t.Errorf("unexpected getRecord query: %s", r.URL.RawQuery)
			}
			_, _ = io.WriteString(w, `{"uri":"at://did:plc:bob/app.waffle.temp.declaration/self","cid":"bafyreidecl","value":{"$type":"app.waffle.temp.declaration","keys":[]}}`)
		case "/xrpc/com.atproto.repo.deleteRecord":
			_, _ = io.WriteString(w, `{}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
	defer server.Close()

	client := &Client{
		HTTP: server.Client(),
		Resolve: func(_ context.Context, did string) (string, error) {
			if did == "did:plc:bob" {
				return server.URL, nil
			}
			return "", ErrNotFound
		},
	}
	bob := Account{DID: "did:plc:bob", PDS: server.URL, AccessJWT: "bob-tok"}

	ref, err := client.PutPublicRecord(context.Background(), bob, "app.waffle.temp.declaration", "self", map[string]any{"$type": "app.waffle.temp.declaration"})
	if err != nil {
		t.Fatalf("PutPublicRecord: %v", err)
	}
	if ref.CID != "bafyreidecl" {
		t.Fatalf("ref = %+v", ref)
	}

	var got map[string]any
	cid, err := client.GetPublicRecord(context.Background(), "did:plc:bob", "app.waffle.temp.declaration", "self", &got)
	if err != nil {
		t.Fatalf("GetPublicRecord: %v", err)
	}
	if cid != "bafyreidecl" || got["$type"] != "app.waffle.temp.declaration" {
		t.Fatalf("got cid=%q value=%v", cid, got)
	}
	if lastAuth != "" {
		t.Fatalf("GetPublicRecord must be unauthenticated, got Authorization %q", lastAuth)
	}

	if err := client.DeletePublicRecord(context.Background(), bob, "app.waffle.temp.declaration", "self"); err != nil {
		t.Fatalf("DeletePublicRecord: %v", err)
	}
	if len(paths) != 3 {
		t.Fatalf("paths = %v", paths)
	}
}

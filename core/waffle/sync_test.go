package waffle

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"tangled.org/agbocsardi.com/sippy/core/atproto/dpop"
	"tangled.org/agbocsardi.com/sippy/core/atproto/httpsig"
	"tangled.org/agbocsardi.com/sippy/core/atproto/social"
	"tangled.org/agbocsardi.com/sippy/core/atproto/spaces"
	"tangled.org/agbocsardi.com/sippy/core/blob"
	"tangled.org/agbocsardi.com/sippy/core/groupkeys"
	"tangled.org/agbocsardi.com/sippy/core/media"
	"tangled.org/agbocsardi.com/sippy/core/store"
)

type capturedFP struct {
	Method string
	Path   string
	Query  url.Values
	Body   []byte
}

type fakeFP struct {
	t *testing.T

	mu            sync.Mutex
	requests      []capturedFP
	records       map[string][]spaces.Record // space\nrepo\ncollection -> records
	publicRecords map[string]json.RawMessage // repo\ncollection\nrkey -> value
	blobs         map[string][]byte          // repo\ncid -> bytes
	uploads       map[string][]byte
	uploaded      int

	members       map[string][]spaces.Member
	forbidden     map[string]bool
	createConvURI string
	personalURI   string
	personalReady bool
	corruptUpload bool
	listMembers   int
}

func newFakeFP(t *testing.T) (*fakeFP, *httptest.Server) {
	t.Helper()
	f := &fakeFP{
		t:             t,
		records:       make(map[string][]spaces.Record),
		publicRecords: make(map[string]json.RawMessage),
		blobs:         make(map[string][]byte),
		uploads:       make(map[string][]byte),
		members:       make(map[string][]spaces.Member),
		forbidden:     make(map[string]bool),
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(f.serveHTTP))
	t.Cleanup(srv.Close)
	return f, srv
}

func recKey(space, repo, collection string) string {
	return space + "\n" + repo + "\n" + collection
}

func (f *fakeFP) addRecord(space, repo, collection, rkey string, value any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var raw json.RawMessage
	switch v := value.(type) {
	case json.RawMessage:
		raw = append(json.RawMessage(nil), v...)
	case []byte:
		raw = append(json.RawMessage(nil), v...)
	default:
		encoded, err := json.Marshal(v)
		if err != nil {
			f.t.Fatalf("marshal seed record: %v", err)
		}
		raw = encoded
	}
	key := recKey(space, repo, collection)
	list := f.records[key]
	replaced := false
	for i := range list {
		if list[i].RKey == rkey {
			list[i].Value = raw
			list[i].CID = "cid-" + rkey
			replaced = true
			break
		}
	}
	if !replaced {
		list = append(list, spaces.Record{Collection: collection, RKey: rkey, CID: "cid-" + rkey, Value: raw})
	}
	f.records[key] = list
}

func (f *fakeFP) addPublicRecord(repo, collection, rkey string, value any) {
	var raw json.RawMessage
	switch v := value.(type) {
	case json.RawMessage:
		raw = append(json.RawMessage(nil), v...)
	case []byte:
		raw = append(json.RawMessage(nil), v...)
	default:
		encoded, err := json.Marshal(v)
		if err != nil {
			f.t.Fatalf("marshal seed public record: %v", err)
		}
		raw = encoded
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.publicRecords[repo+"\n"+collection+"\n"+rkey] = raw
}

func (f *fakeFP) addBlob(repo, cid string, data []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.blobs[repo+"\n"+cid] = append([]byte(nil), data...)
}

func (f *fakeFP) requestsCopy() []capturedFP {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]capturedFP(nil), f.requests...)
}

func (f *fakeFP) uploadsCopy() map[string][]byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[string][]byte, len(f.uploads))
	for k, v := range f.uploads {
		out[k] = append([]byte(nil), v...)
	}
	return out
}

func (f *fakeFP) serveHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, 8<<20))
	f.mu.Lock()
	f.requests = append(f.requests, capturedFP{Method: r.Method, Path: r.URL.Path, Query: r.URL.Query(), Body: body})
	f.mu.Unlock()

	write := func(status int, value any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(value)
	}

	switch r.URL.Path {
	case "/xrpc/com.atproto.server.describeServer":
		write(http.StatusOK, map[string]any{
			"did":                  "did:web:groups.example",
			"availableUserDomains": []string{".groups.example"},
		})
	case "/xrpc/com.atproto.server.getServiceAuth":
		write(http.StatusOK, map[string]any{"token": "svc-token"})
	case "/xrpc/org.atgrp.internal.getGroup":
		write(http.StatusNotFound, map[string]any{"error": "GroupNotFound"})
	case "/xrpc/com.atproto.repo.getRecord":
		q := r.URL.Query()
		key := q.Get("repo") + "\n" + q.Get("collection") + "\n" + q.Get("rkey")
		f.mu.Lock()
		raw, ok := f.publicRecords[key]
		f.mu.Unlock()
		if !ok {
			write(http.StatusNotFound, map[string]any{"error": "RecordNotFound"})
			return
		}
		write(http.StatusOK, map[string]any{
			"uri":   "at://" + q.Get("repo") + "/" + q.Get("collection") + "/" + q.Get("rkey"),
			"cid":   "cid-public",
			"value": raw,
		})
	case "/xrpc/com.atproto.space.getRecord":
		q := r.URL.Query()
		f.mu.Lock()
		recs := append([]spaces.Record(nil), f.records[recKey(q.Get("space"), q.Get("repo"), q.Get("collection"))]...)
		f.mu.Unlock()
		for _, rec := range recs {
			if rec.RKey == q.Get("rkey") {
				write(http.StatusOK, map[string]any{
					"uri":   "at://" + q.Get("repo") + "/space/" + rec.RKey,
					"cid":   rec.CID,
					"value": rec.Value,
				})
				return
			}
		}
		write(http.StatusNotFound, map[string]any{"error": "RecordNotFound"})
	case "/xrpc/com.atproto.space.getBlob":
		q := r.URL.Query()
		f.mu.Lock()
		data, ok := f.blobs[q.Get("repo")+"\n"+q.Get("cid")]
		f.mu.Unlock()
		if !ok {
			write(http.StatusNotFound, map[string]any{"error": "BlobNotFound"})
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	case "/xrpc/com.atproto.space.getDelegationToken":
		write(http.StatusOK, map[string]any{"token": "delegation-token"})
	case "/xrpc/com.atproto.space.getSpaceCredential":
		var req struct {
			Space string `json:"space"`
		}
		_ = json.Unmarshal(body, &req)
		f.mu.Lock()
		ready := req.Space != f.personalURI || f.personalReady
		denied := f.forbidden[req.Space]
		f.mu.Unlock()
		if denied {
			write(http.StatusForbidden, map[string]any{"error": "Forbidden", "message": "not a member"})
			return
		}
		if !ready {
			write(http.StatusNotFound, map[string]any{"error": "SpaceNotFound"})
			return
		}
		write(http.StatusOK, map[string]any{"credential": "cred-" + req.Space})
	case "/xrpc/com.atproto.space.listRecords":
		space := r.URL.Query().Get("space")
		repo := r.URL.Query().Get("repo")
		collection := r.URL.Query().Get("collection")
		f.mu.Lock()
		recs := append([]spaces.Record(nil), f.records[recKey(space, repo, collection)]...)
		f.mu.Unlock()
		encodeRecords := make([]map[string]any, 0, len(recs))
		for _, rec := range recs {
			encodeRecords = append(encodeRecords, map[string]any{
				"uri":        fmt.Sprintf("at://%s/space/%s", repo, rec.RKey),
				"cid":        rec.CID,
				"collection": rec.Collection,
				"rkey":       rec.RKey,
				"value":      rec.Value,
			})
		}
		write(http.StatusOK, map[string]any{"records": encodeRecords})
	case "/xrpc/com.atproto.space.putRecord":
		var req struct {
			Space      string          `json:"space"`
			Repo       string          `json:"repo"`
			Collection string          `json:"collection"`
			RKey       string          `json:"rkey"`
			Record     json.RawMessage `json:"record"`
		}
		if err := json.Unmarshal(body, &req); err != nil {
			f.t.Errorf("putRecord body: %v", err)
			write(http.StatusBadRequest, map[string]any{"error": "InvalidRequest"})
			return
		}
		f.addRecord(req.Space, req.Repo, req.Collection, req.RKey, req.Record)
		write(http.StatusOK, map[string]any{
			"uri": fmt.Sprintf("at://%s/space/%s/%s/%s", req.Space, req.Repo, req.Collection, req.RKey),
			"cid": "cid-" + req.RKey,
		})
	case "/xrpc/com.atproto.space.createRecord":
		var req struct {
			Space      string          `json:"space"`
			Repo       string          `json:"repo"`
			Collection string          `json:"collection"`
			RKey       string          `json:"rkey"`
			Record     json.RawMessage `json:"record"`
		}
		if err := json.Unmarshal(body, &req); err != nil {
			f.t.Errorf("createRecord body: %v", err)
			write(http.StatusBadRequest, map[string]any{"error": "InvalidRequest"})
			return
		}
		rkey := req.RKey
		if rkey == "" {
			rkey = "created-tid"
		}
		f.addRecord(req.Space, req.Repo, req.Collection, rkey, req.Record)
		write(http.StatusOK, map[string]any{
			"uri": fmt.Sprintf("at://%s/space/%s/%s/%s", req.Space, req.Repo, req.Collection, rkey),
			"cid": "cid-" + rkey,
		})
	case "/xrpc/com.atproto.space.deleteRecord":
		var req struct {
			Space      string `json:"space"`
			Repo       string `json:"repo"`
			Collection string `json:"collection"`
			RKey       string `json:"rkey"`
		}
		_ = json.Unmarshal(body, &req)
		f.mu.Lock()
		key := recKey(req.Space, req.Repo, req.Collection)
		var kept []spaces.Record
		for _, rec := range f.records[key] {
			if rec.RKey != req.RKey {
				kept = append(kept, rec)
			}
		}
		f.records[key] = kept
		f.mu.Unlock()
		write(http.StatusOK, map[string]any{})
	case "/xrpc/com.atproto.simplespace.createSpace":
		var req struct {
			SpaceType string `json:"spaceType"`
		}
		_ = json.Unmarshal(body, &req)
		f.mu.Lock()
		uri := f.createConvURI
		f.mu.Unlock()
		if uri == "" {
			uri = "at://did:plc:alice/space/" + req.SpaceType + "/3k7x2ab3cd4ef"
		}
		write(http.StatusOK, map[string]any{"uri": uri})
	case "/xrpc/com.atproto.space.createSpace":
		var req struct {
			SpaceType string `json:"spaceType"`
		}
		_ = json.Unmarshal(body, &req)
		f.mu.Lock()
		uri := f.personalURI
		f.personalReady = true
		f.mu.Unlock()
		if uri == "" {
			uri = "at://did:plc:alice/space/" + req.SpaceType + "/self"
		}
		write(http.StatusOK, map[string]any{"space": uri, "uri": uri})
	case "/xrpc/com.atproto.simplespace.listMembers":
		f.mu.Lock()
		f.listMembers++
		members := append([]spaces.Member(nil), f.members[r.URL.Query().Get("space")]...)
		f.mu.Unlock()
		write(http.StatusOK, map[string]any{"members": members})
	case "/xrpc/com.atproto.simplespace.putMember":
		var req struct {
			Space string `json:"space"`
			DID   string `json:"did"`
			Read  bool   `json:"read"`
			Write bool   `json:"write"`
		}
		_ = json.Unmarshal(body, &req)
		f.mu.Lock()
		list := f.members[req.Space]
		updated := false
		for i := range list {
			if list[i].DID == req.DID {
				list[i].Read = req.Read
				list[i].Write = req.Write
				updated = true
				break
			}
		}
		if !updated {
			list = append(list, spaces.Member{DID: req.DID, Read: req.Read, Write: req.Write})
		}
		f.members[req.Space] = list
		f.mu.Unlock()
		write(http.StatusOK, map[string]any{})
	case "/xrpc/com.atproto.simplespace.removeMember":
		var req struct {
			Space string `json:"space"`
			DID   string `json:"did"`
		}
		_ = json.Unmarshal(body, &req)
		f.mu.Lock()
		var kept []spaces.Member
		for _, m := range f.members[req.Space] {
			if m.DID != req.DID {
				kept = append(kept, m)
			}
		}
		f.members[req.Space] = kept
		f.mu.Unlock()
		write(http.StatusOK, map[string]any{})
	case "/xrpc/com.atproto.simplespace.deleteSpace":
		var req struct {
			Space string `json:"space"`
		}
		_ = json.Unmarshal(body, &req)
		f.mu.Lock()
		delete(f.members, req.Space)
		f.mu.Unlock()
		write(http.StatusOK, map[string]any{})
	case "/xrpc/com.atproto.repo.putRecord":
		var req struct {
			Repo       string          `json:"repo"`
			Collection string          `json:"collection"`
			RKey       string          `json:"rkey"`
			Record     json.RawMessage `json:"record"`
		}
		_ = json.Unmarshal(body, &req)
		f.addPublicRecord(req.Repo, req.Collection, req.RKey, req.Record)
		write(http.StatusOK, map[string]any{
			"uri": "at://" + req.Repo + "/" + req.Collection + "/" + req.RKey,
			"cid": "cid-public-" + req.RKey,
		})
	case "/xrpc/com.atproto.repo.uploadBlob":
		cid, err := blob.CIDForRaw(bytes.NewReader(body))
		if err != nil {
			f.t.Errorf("uploadBlob CID: %v", err)
			write(http.StatusInternalServerError, map[string]any{"error": "InternalServerError"})
			return
		}
		f.mu.Lock()
		f.uploaded++
		f.uploads[cid] = append([]byte(nil), body...)
		corrupt := f.corruptUpload
		f.mu.Unlock()
		link := cid
		if corrupt {
			link, _ = blob.CIDForRaw(strings.NewReader("different"))
		}
		write(http.StatusOK, map[string]any{"blob": map[string]any{
			"$type":    "blob",
			"ref":      map[string]any{"$link": link},
			"mimeType": r.Header.Get("Content-Type"),
			"size":     len(body),
		}})
	default:
		f.t.Errorf("unexpected fake PDS request: %s %s", r.Method, r.URL.Path)
		write(http.StatusNotFound, map[string]any{"error": "NotFound"})
	}
}

func testSpaceSigner(t *testing.T) spaces.RequestSigner {
	t.Helper()
	key, err := dpop.GenerateKey()
	if err != nil {
		t.Fatalf("dpop.GenerateKey: %v", err)
	}
	signer, err := httpsig.NewSigner(key)
	if err != nil {
		t.Fatalf("httpsig.NewSigner: %v", err)
	}
	return signer
}

func testPDSClient(srv *httptest.Server) *spaces.Client {
	return &spaces.Client{
		HTTP: srv.Client(),
		Resolve: func(context.Context, string) (string, error) {
			return srv.URL, nil
		},
	}
}

func testAccount(did string, srv *httptest.Server) spaces.Account {
	return spaces.Account{DID: did, PDS: srv.URL, AccessJWT: "access-token"}
}

func testBlobRef(t *testing.T, content, mime string) spaces.BlobRef {
	t.Helper()
	cid, err := blob.CIDForRaw(bytes.NewReader([]byte(content)))
	if err != nil {
		t.Fatalf("CIDForRaw: %v", err)
	}
	ref := spaces.BlobRef{Type: "blob", MimeType: mime, Size: int64(len(content))}
	ref.Ref.Link = cid
	return ref
}

func testPlainVideo(t *testing.T, createdAt string) VideoRecord {
	t.Helper()
	return VideoRecord{
		Type:       CollectionVideo,
		CreatedAt:  createdAt,
		DurationMs: 8000,
		Media: Media{
			Kind:  MediaKindPlain,
			Video: testBlobRef(t, "plain-video-"+createdAt, VideoMimeType),
		},
	}
}

func testEncryptedVideo(t *testing.T, createdAt string, withPoster bool) VideoRecord {
	t.Helper()
	poster := testBlobRef(t, "poster-"+createdAt, octetStreamMime)
	rec := VideoRecord{
		Type:        CollectionVideo,
		CreatedAt:   createdAt,
		DurationMs:  12000,
		AspectRatio: &AspectRatio{Width: 720, Height: 1280},
		Media: Media{
			Kind:   MediaKindEncrypted,
			Scheme: media.Scheme,
			Init:   testBlobRef(t, "init-"+createdAt, octetStreamMime),
			Segments: []Segment{{
				Blob:       testBlobRef(t, "seg-"+createdAt, octetStreamMime),
				DurationMs: 6000,
			}},
		},
	}
	if withPoster {
		rec.Media.Poster = &poster
	}
	return rec
}

func TestSyncPersonalSpaceConversationAndMalformedRecords(t *testing.T) {
	fake, srv := newFakeFP(t)
	ctx := context.Background()
	const viewer, bob, carol = "did:plc:viewer", "did:plc:bob", "did:plc:carol"
	personal := "at://" + viewer + "/space/" + SpaceTypePersonal + "/self"
	conv := "at://" + viewer + "/space/" + SpaceType + "/3k7x2ab3cd4ef"
	archived := "at://" + viewer + "/space/" + SpaceType + "/3k7x2ab3cd4eg"
	fake.personalURI = personal
	fake.personalReady = true

	// Bookmarks + read state in the viewer's personal space.
	fake.addRecord(personal, viewer, CollectionBookmark, "bm1", BookmarkRecord{
		Type: CollectionBookmark, Space: conv, JoinedAt: "2026-01-01T00:00:00Z",
	})
	fake.addRecord(personal, viewer, CollectionBookmark, "bm2", BookmarkRecord{
		Type: CollectionBookmark, Space: archived, JoinedAt: "2026-01-01T00:00:00Z", Archived: true,
	})
	fake.addRecord(personal, viewer, CollectionReadState, "bm1", ReadStateRecord{
		Type: CollectionReadState, LastSeenAt: "2026-12-17T12:00:00Z",
	})
	fake.addRecord(personal, viewer, CollectionReadState, "orphan", ReadStateRecord{
		Type: CollectionReadState, LastSeenAt: "2026-12-17T12:00:00Z",
	})

	fake.members[conv] = []spaces.Member{
		{DID: viewer, Read: true, Write: true},
		{DID: bob, Read: true, Write: true},
		{DID: carol, Read: true, Write: true},
	}

	// Settings: bob's newer record wins; carol's invalid records are dropped.
	fake.addRecord(conv, viewer, CollectionSettings, "self", SettingsRecord{
		Type: CollectionSettings, Title: "Old title", Days: []int{3}, UpdatedAt: "2026-12-17T10:00:00Z",
	})
	fake.addRecord(conv, bob, CollectionSettings, "self", SettingsRecord{
		Type: CollectionSettings, Title: "Crew", Days: []int{1, 3}, UpdatedAt: "2026-12-17T11:00:00Z",
	})
	fake.addRecord(conv, carol, CollectionSettings, "self", map[string]any{
		"$type": CollectionSettings, "title": "Bad days", "days": []int{9}, "updatedAt": "2026-12-17T12:00:00Z",
	})
	fake.addRecord(conv, carol, CollectionSettings, "other", json.RawMessage(`"not-an-object"`))

	// A valid memberKey for bob, and a malformed one for carol.
	kp, err := groupkeys.GenerateKeyPair(time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	fake.addRecord(conv, bob, CollectionMemberKey, "self", MemberKeyRecord{
		Type: CollectionMemberKey,
		Keys: []PublicKeyEntry{{
			KeyID: kp.KeyID, Algorithm: kp.Algorithm, PublicKey: kp.PublicKey(), CreatedAt: "2026-12-17T09:00:00Z",
		}},
	})
	fake.addRecord(conv, carol, CollectionMemberKey, "self", json.RawMessage(`{"$type":"app.sippy.temp.memberKey","keys":[]}`))

	// Videos: two before lastSeen (bob + viewer), one after (bob encrypted), one carol plain, plus malformed.
	before := testPlainVideo(t, "2026-12-17T11:00:00Z")
	fake.addRecord(conv, bob, CollectionVideo, "vid-a-before", before)
	viewerOwn := testPlainVideo(t, "2026-12-17T10:30:00Z")
	fake.addRecord(conv, viewer, CollectionVideo, "vid-viewer", viewerOwn)
	after := testEncryptedVideo(t, "2026-12-17T13:00:00Z", true)
	fake.addRecord(conv, bob, CollectionVideo, "vid-b-after", after)
	carolVideo := testPlainVideo(t, "2026-12-17T14:00:00Z")
	fake.addRecord(conv, carol, CollectionVideo, "vid-c-after", carolVideo)
	fake.addRecord(conv, carol, CollectionVideo, "vid-c-bad", json.RawMessage(`{"$type":"app.sippy.temp.video","createdAt":"2026-12-17T14:00:00Z","media":{"$type":"app.sippy.temp.defs#plainMedia","video":{"$type":"blob","ref":{"$link":"not-a-cid"},"mimeType":"video/mp4","size":10}}}`))
	fake.addRecord(conv, carol, CollectionVideo, "vid-c-bad-time", json.RawMessage(`{"$type":"app.sippy.temp.video","createdAt":"not-a-time","media":{"$type":"app.sippy.temp.defs#plainMedia","video":{"$type":"blob","ref":{"$link":"`+carolVideo.Media.Video.Ref.Link+`"},"mimeType":"video/mp4","size":1}}}`))

	engine := NewSyncEngine(testPDSClient(srv), nil, testSpaceSigner(t))
	engine.Now = func() time.Time { return time.Date(2026, 12, 17, 15, 0, 0, 0, time.UTC) }
	res, err := engine.Sync(ctx, testAccount(viewer, srv))
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if res == nil || res.Snapshot.Version != store.SnapshotVersion {
		t.Fatalf("result snapshot = %+v", res)
	}
	if res.Snapshot.ViewerDID != viewer {
		t.Fatalf("ViewerDID = %q", res.Snapshot.ViewerDID)
	}
	if len(res.Snapshot.Conversations) != 1 {
		t.Fatalf("conversations = %+v, want 1 (archived ignored)", res.Snapshot.Conversations)
	}
	c := res.Snapshot.Conversations[0]
	if c.ID != conv || c.Kind != KindGroup || c.Title != "Crew" || c.OwnerDID != viewer {
		t.Fatalf("conversation = %+v", c)
	}
	if len(c.MemberDIDs) != 3 {
		t.Fatalf("members = %v, want viewer,bob,carol", c.MemberDIDs)
	}
	memberSet := map[string]bool{}
	for _, did := range c.MemberDIDs {
		memberSet[did] = true
	}
	for _, did := range []string{viewer, bob, carol} {
		if !memberSet[did] {
			t.Fatalf("members missing %s: %v", did, c.MemberDIDs)
		}
	}
	if len(c.Days) != 2 || c.Days[0] != time.Monday || c.Days[1] != time.Wednesday {
		t.Fatalf("days = %v, want Monday and Wednesday", c.Days)
	}
	if c.Since.Format(time.RFC3339) != "2026-01-01T00:00:00Z" {
		t.Fatalf("since = %v", c.Since)
	}
	if len(res.Snapshot.Videos) != 4 {
		t.Fatalf("videos = %d: %+v, want 4 valid", len(res.Snapshot.Videos), res.Snapshot.Videos)
	}
	people := map[string]bool{}
	for _, p := range res.Snapshot.People {
		people[p.DID] = true
	}
	for _, did := range []string{viewer, bob, carol} {
		if !people[did] {
			t.Fatalf("people missing %s: %+v", did, res.Snapshot.People)
		}
	}

	var encryptedFound bool
	var seenBefore, seenAfter string
	for _, v := range res.Snapshot.Videos {
		if v.ConversationID != conv {
			t.Fatalf("video conversation = %q", v.ConversationID)
		}
		if v.AuthorDID == bob && v.CreatedAt.Equal(time.Date(2026, 12, 17, 11, 0, 0, 0, time.UTC)) {
			seenBefore = v.ID
		}
		if v.AuthorDID == bob && v.CreatedAt.Equal(time.Date(2026, 12, 17, 13, 0, 0, 0, time.UTC)) {
			seenAfter = v.ID
			encryptedFound = true
			if v.MediaKind != MediaKindEncrypted || v.AspectWidth != 720 || v.AspectHeight != 1280 ||
				v.DurationMs != 12000 || v.PosterCID != after.Media.Poster.Ref.Link {
				t.Fatalf("encrypted video = %+v", v)
			}
		}
	}
	if !encryptedFound {
		t.Fatal("valid encrypted carol/bob video missing")
	}
	if len(res.Seen) != 2 {
		t.Fatalf("seen = %v, want 2 videos at/before lastSeenAt", res.Seen)
	}
	seen := map[string]bool{}
	for _, id := range res.Seen {
		seen[id] = true
	}
	if seenBefore == "" || !seen[seenBefore] {
		t.Fatalf("seen = %v, want before video %q", res.Seen, seenBefore)
	}
	if seenAfter == "" || seen[seenAfter] {
		t.Fatalf("seen = %v, must not include after video %q", res.Seen, seenAfter)
	}
	// Orphaned readState rkey is ignored and never listed by readers.
	if fake.listMembers != 1 {
		t.Fatalf("ListMembers calls = %d, want 1 for owner", fake.listMembers)
	}
}

func TestSyncNonOwnerUsesKnownMembersAndDoesNotFailOnForbiddenListMembers(t *testing.T) {
	fake, srv := newFakeFP(t)
	ctx := context.Background()
	const viewer, owner, bob = "did:plc:viewer", "did:plc:owner", "did:plc:bob"
	personal := "at://" + viewer + "/space/" + SpaceTypePersonal + "/self"
	conv := "at://" + owner + "/space/" + SpaceType + "/3k7x2ab3cd4ef"
	fake.personalURI = personal
	fake.personalReady = true
	fake.addRecord(personal, viewer, CollectionBookmark, "bm1", BookmarkRecord{
		Type: CollectionBookmark, Space: conv, JoinedAt: "2026-01-01T00:00:00Z",
	})
	fake.addRecord(conv, bob, CollectionSettings, "self", SettingsRecord{
		Type: CollectionSettings, Title: "Remote", Days: []int{2}, UpdatedAt: "2026-12-17T11:00:00Z",
	})
	fake.addRecord(conv, bob, CollectionVideo, "vid1", testPlainVideo(t, "2026-12-17T11:30:00Z"))

	engine := NewSyncEngine(testPDSClient(srv), nil, testSpaceSigner(t))
	engine.KnownMembers = map[string][]string{conv: {owner, viewer, bob}}
	res, err := engine.Sync(ctx, testAccount(viewer, srv))
	if err != nil {
		t.Fatalf("Sync non-owner: %v", err)
	}
	if len(res.Snapshot.Conversations) != 1 {
		t.Fatalf("conversations = %+v", res.Snapshot.Conversations)
	}
	c := res.Snapshot.Conversations[0]
	if c.Kind != KindGroup || c.Title != "Remote" {
		t.Fatalf("conversation = %+v", c)
	}
	if len(c.MemberDIDs) != 3 {
		t.Fatalf("members = %v, want owner+viewer+hint bob", c.MemberDIDs)
	}
	if len(res.Snapshot.Videos) != 1 || res.Snapshot.Videos[0].AuthorDID != bob {
		t.Fatalf("videos = %+v", res.Snapshot.Videos)
	}
	if fake.listMembers != 0 {
		t.Fatalf("ListMembers called %d times for non-owner", fake.listMembers)
	}
}

func TestConversationManagementOperations(t *testing.T) {
	fake, srv := newFakeFP(t)
	ctx := context.Background()
	const alice, bob = "did:plc:alice", "did:plc:bob"
	personal := "at://" + alice + "/space/" + SpaceTypePersonal + "/self"
	conv := "at://" + alice + "/space/" + SpaceType + "/3k7x2ab3cd4ef"
	fake.personalURI = personal
	fake.personalReady = false
	fake.createConvURI = conv
	acct := testAccount(alice, srv)
	engine := NewSyncEngine(testPDSClient(srv), nil, testSpaceSigner(t))
	now := time.Date(2026, 12, 17, 18, 30, 0, 0, time.UTC)
	engine.Now = func() time.Time { return now }

	space, err := engine.CreateConversationSpace(ctx, acct, "  Book club  ", []int{1, 3})
	if err != nil {
		t.Fatalf("CreateConversationSpace: %v", err)
	}
	if space != conv {
		t.Fatalf("space = %q, want %q", space, conv)
	}

	var sawSettings, sawBookmark, sawCreatePersonal bool
	for _, req := range fake.requestsCopy() {
		switch req.Path {
		case "/xrpc/com.atproto.space.createSpace":
			var b map[string]any
			_ = json.Unmarshal(req.Body, &b)
			if b["spaceType"] == SpaceTypePersonal && b["skey"] == "self" {
				sawCreatePersonal = true
			}
		case "/xrpc/com.atproto.space.putRecord":
			var reqBody struct {
				Space      string          `json:"space"`
				Repo       string          `json:"repo"`
				Collection string          `json:"collection"`
				RKey       string          `json:"rkey"`
				Record     json.RawMessage `json:"record"`
			}
			_ = json.Unmarshal(req.Body, &reqBody)
			if reqBody.Collection == CollectionSettings {
				var s SettingsRecord
				_ = json.Unmarshal(reqBody.Record, &s)
				if reqBody.Space == conv && reqBody.RKey == "self" && s.Title == "Book club" &&
					len(s.Days) == 2 && s.Days[0] == 1 && s.Days[1] == 3 && s.Type == CollectionSettings &&
					s.UpdatedAt == now.Format(time.RFC3339Nano) {
					sawSettings = true
				}
			}
			if reqBody.Collection == CollectionBookmark {
				var b BookmarkRecord
				_ = json.Unmarshal(reqBody.Record, &b)
				if reqBody.Space == personal && reqBody.RKey == "3k7x2ab3cd4ef" && b.Space == conv &&
					b.JoinedAt == now.Format(time.RFC3339Nano) && b.Type == CollectionBookmark {
					sawBookmark = true
				}
			}
		}
	}
	if !sawCreatePersonal || !sawSettings || !sawBookmark {
		t.Fatalf("create personal=%v settings=%v bookmark=%v; requests=%+v", sawCreatePersonal, sawSettings, sawBookmark, fake.requestsCopy())
	}

	// Update settings.
	if err := engine.UpdateConversationSettings(ctx, acct, conv, "Renamed", []int{0, 6}); err != nil {
		t.Fatalf("UpdateConversationSettings: %v", err)
	}
	gotSettings := fake.records[recKey(conv, alice, CollectionSettings)]
	if len(gotSettings) != 1 {
		t.Fatalf("settings records = %+v", gotSettings)
	}
	var updated SettingsRecord
	if err := json.Unmarshal(gotSettings[0].Value, &updated); err != nil {
		t.Fatal(err)
	}
	if updated.Title != "Renamed" || len(updated.Days) != 2 || updated.Days[0] != 0 || updated.Days[1] != 6 {
		t.Fatalf("updated settings = %+v", updated)
	}
	if _, ok := ResolveSettings([]MemberSettings{{DID: alice, Record: updated}}); !ok {
		t.Fatal("updated settings did not validate")
	}

	// Invite member.
	if err := engine.InviteMember(ctx, acct, conv, bob); err != nil {
		t.Fatalf("InviteMember: %v", err)
	}
	var sawPutMember bool
	for _, req := range fake.requestsCopy() {
		if req.Path == "/xrpc/com.atproto.simplespace.putMember" {
			var b map[string]any
			_ = json.Unmarshal(req.Body, &b)
			if b["space"] == conv && b["did"] == bob && b["read"] == true && b["write"] == true {
				sawPutMember = true
			}
		}
	}
	if !sawPutMember {
		t.Fatal("InviteMember did not call putMember(read=true,write=true)")
	}

	// Push read state (explicit rkey).
	seenAt := time.Date(2026, 12, 17, 18, 0, 0, 0, time.UTC)
	if err := engine.PushReadState(ctx, acct, conv, "rs-explicit", seenAt); err != nil {
		t.Fatalf("PushReadState explicit: %v", err)
	}
	rs := fake.records[recKey(personal, alice, CollectionReadState)]
	if len(rs) != 1 || rs[0].RKey != "rs-explicit" {
		t.Fatalf("readState records = %+v", rs)
	}
	var rsRec ReadStateRecord
	if err := json.Unmarshal(rs[0].Value, &rsRec); err != nil {
		t.Fatal(err)
	}
	if rsRec.Type != CollectionReadState || rsRec.LastSeenAt != seenAt.Format(time.RFC3339Nano) {
		t.Fatalf("readState = %+v", rsRec)
	}

	// Push read state with empty rkey resolves from bookmark.
	fake.addRecord(personal, alice, CollectionBookmark, "bm-from-space", BookmarkRecord{
		Type: CollectionBookmark, Space: conv, JoinedAt: "2026-01-01T00:00:00Z",
	})
	if err := engine.PushReadState(ctx, acct, conv, "", seenAt.Add(time.Hour)); err != nil {
		t.Fatalf("PushReadState lookup: %v", err)
	}
	rs = fake.records[recKey(personal, alice, CollectionReadState)]
	if len(rs) != 2 {
		t.Fatalf("readState records after lookup = %+v", rs)
	}

	// Owner cannot leave their own conversation; a non-owner member can.
	if err := engine.LeaveConversation(ctx, acct, conv, "bm-from-space"); !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("owner LeaveConversation err = %v, want ErrPermissionDenied", err)
	}
	bobPersonal := "at://" + bob + "/space/" + SpaceTypePersonal + "/self"
	fake.personalURI = bobPersonal
	fake.personalReady = true
	fake.addRecord(bobPersonal, bob, CollectionBookmark, "bm-from-space", BookmarkRecord{
		Type: CollectionBookmark, Space: conv, JoinedAt: "2026-01-01T00:00:00Z",
	})
	fake.addRecord(bobPersonal, bob, CollectionReadState, "bm-from-space", ReadStateRecord{
		Type: CollectionReadState, LastSeenAt: "2026-12-17T18:00:00Z",
	})
	if err := engine.LeaveConversation(ctx, testAccount(bob, srv), conv, "bm-from-space"); err != nil {
		t.Fatalf("member LeaveConversation: %v", err)
	}
	remainingBookmarks := fake.records[recKey(bobPersonal, bob, CollectionBookmark)]
	for _, rec := range remainingBookmarks {
		if rec.RKey == "bm-from-space" {
			t.Fatalf("LeaveConversation left bookmark: %+v", remainingBookmarks)
		}
	}
	remainingRead := fake.records[recKey(bobPersonal, bob, CollectionReadState)]
	for _, rec := range remainingRead {
		if rec.RKey == "bm-from-space" {
			t.Fatalf("LeaveConversation left readState: %+v", remainingRead)
		}
	}
}

func TestLeaveConversationFindsBookmarkWhenRKeyEmpty(t *testing.T) {
	fake, srv := newFakeFP(t)
	ctx := context.Background()
	const owner, member = "did:plc:alice", "did:plc:bob"
	personal := "at://" + member + "/space/" + SpaceTypePersonal + "/self"
	conv := "at://" + owner + "/space/" + SpaceType + "/3k7x2ab3cd4ef"
	fake.personalURI = personal
	fake.personalReady = true
	fake.addRecord(personal, member, CollectionBookmark, "bm-lookup", BookmarkRecord{
		Type: CollectionBookmark, Space: conv, JoinedAt: "2026-01-01T00:00:00Z",
	})
	engine := NewSyncEngine(testPDSClient(srv), nil, testSpaceSigner(t))
	if err := engine.LeaveConversation(ctx, testAccount(member, srv), conv, ""); err != nil {
		t.Fatalf("LeaveConversation lookup: %v", err)
	}
	if recs := fake.records[recKey(personal, member, CollectionBookmark)]; len(recs) != 0 {
		t.Fatalf("bookmark survived: %+v", recs)
	}
}

func TestConversationSettingsAndActiveMemberKeysHelpers(t *testing.T) {
	fake, srv := newFakeFP(t)
	ctx := context.Background()
	const viewer, owner, bob = "did:plc:viewer", "did:plc:owner", "did:plc:bob"
	conv := "at://" + owner + "/space/" + SpaceType + "/3k7x2ab3cd4ef"
	fake.members[conv] = []spaces.Member{{DID: bob, Read: true, Write: true}}
	fake.members[conv] = append(fake.members[conv], spaces.Member{DID: viewer, Read: true, Write: true})
	fake.addRecord(conv, bob, CollectionSettings, "self", SettingsRecord{
		Type: CollectionSettings, Title: "Helpers", Days: []int{4}, UpdatedAt: "2026-12-17T11:00:00Z",
	})
	kp, err := groupkeys.GenerateKeyPair(time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	fake.addRecord(conv, bob, CollectionMemberKey, "self", MemberKeyRecord{
		Type: CollectionMemberKey,
		Keys: []PublicKeyEntry{{
			KeyID: kp.KeyID, Algorithm: kp.Algorithm, PublicKey: kp.PublicKey(), CreatedAt: "2026-12-17T09:00:00Z",
		}},
	})

	engine := NewSyncEngine(testPDSClient(srv), nil, testSpaceSigner(t))
	acct := testAccount(viewer, srv)
	settings, ok, err := engine.ConversationSettings(ctx, acct, conv, []string{owner, viewer, bob})
	if err != nil || !ok {
		t.Fatalf("ConversationSettings = %+v, %v, %v", settings, ok, err)
	}
	if settings.Title != "Helpers" || len(settings.Days) != 1 || settings.Days[0] != 4 {
		t.Fatalf("settings = %+v", settings)
	}
	keys, err := engine.ActiveMemberKeys(ctx, acct, conv, []string{owner, viewer, bob})
	if err != nil {
		t.Fatalf("ActiveMemberKeys: %v", err)
	}
	if len(keys) != 1 || keys[0].DID != bob || keys[0].KeyID != kp.KeyID {
		t.Fatalf("active keys = %+v", keys)
	}
}

func TestSealAndPublishVideoEncryptsUploadsVerifiesAndCreatesRecord(t *testing.T) {
	fake, srv := newFakeFP(t)
	ctx := context.Background()
	const alice, bob = "did:plc:alice", "did:plc:bob"
	space := "at://" + alice + "/space/" + SpaceType + "/3k7x2ab3cd4ef"
	now := time.Date(2026, 12, 17, 18, 0, 0, 0, time.UTC)
	engine := NewSyncEngine(testPDSClient(srv), nil, testSpaceSigner(t))
	engine.Now = func() time.Time { return now }

	aliceKP, err := groupkeys.GenerateKeyPair(time.Date(2026, 12, 17, 8, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	bobKP, err := groupkeys.GenerateKeyPair(time.Date(2026, 12, 17, 8, 5, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	recipients := []groupkeys.Recipient{
		{DID: alice, KeyID: aliceKP.KeyID, Algorithm: aliceKP.Algorithm, PublicKey: aliceKP.PublicKey()},
		{DID: bob, KeyID: bobKP.KeyID, Algorithm: bobKP.Algorithm, PublicKey: bobKP.PublicKey()},
	}
	initPlain := []byte("ftyp+moov-init")
	segments := [][]byte{[]byte("moof+mdat-0"), []byte("moof+mdat-1")}
	durations := []int64{6000, 4000}
	meta := media.Metadata{
		Language: "en",
		Transcript: []media.TranscriptSegment{{
			StartMs: 500, EndMs: 2500, Text: "hello there",
		}},
	}

	rkey, rec, cek, err := engine.SealAndPublishVideo(ctx, testAccount(alice, srv), space,
		initPlain, segments, durations, 720, 1280, &meta, recipients)
	if err != nil {
		t.Fatalf("SealAndPublishVideo: %v", err)
	}
	if len(rkey) != 13 {
		t.Fatalf("rkey = %q, want a 13-char TID", rkey)
	}
	if rec.Type != CollectionVideo || rec.Media.Kind != MediaKindEncrypted || rec.Media.Scheme != media.Scheme {
		t.Fatalf("record = %+v", rec)
	}
	if rec.DurationMs != 10000 || rec.AspectRatio == nil || rec.AspectRatio.Width != 720 || rec.AspectRatio.Height != 1280 {
		t.Fatalf("duration/aspect = %d %+v", rec.DurationMs, rec.AspectRatio)
	}
	if len(rec.Media.Segments) != 2 || rec.Media.Segments[0].DurationMs != 6000 || rec.Media.Segments[1].DurationMs != 4000 {
		t.Fatalf("segments = %+v", rec.Media.Segments)
	}
	if rec.Media.Metadata == nil || rec.Media.Key == nil || rec.Media.Key.Kind != MediaKeyKindRecipientEnvelope ||
		rec.Media.Key.Scheme != groupkeys.SchemeHybridMlKem768X25519V1 {
		t.Fatalf("metadata/key = %+v / %+v", rec.Media.Metadata, rec.Media.Key)
	}
	uploads := fake.uploadsCopy()
	if len(uploads) != 5 || fake.uploaded != 5 {
		t.Fatalf("uploads = %d unique %d, want init+2 segments+metadata+envelope", len(uploads), fake.uploaded)
	}
	if err := VerifyBlob(rec.Media.Init, uploads[rec.Media.Init.Ref.Link]); err != nil {
		t.Fatalf("init upload: %v", err)
	}
	for i, seg := range rec.Media.Segments {
		if err := VerifyBlob(seg.Blob, uploads[seg.Blob.Ref.Link]); err != nil {
			t.Fatalf("segment %d upload: %v", i, err)
		}
	}
	if err := VerifyBlob(*rec.Media.Metadata, uploads[rec.Media.Metadata.Ref.Link]); err != nil {
		t.Fatalf("metadata upload: %v", err)
	}
	if err := VerifyBlob(rec.Media.Key.Envelope, uploads[rec.Media.Key.Envelope.Ref.Link]); err != nil {
		t.Fatalf("envelope upload: %v", err)
	}
	if len(cek) != media.KeySize {
		t.Fatalf("cek length = %d", len(cek))
	}
	if gotInit, err := rec.OpenPart(cek, -1, uploads[rec.Media.Init.Ref.Link]); err != nil || !bytes.Equal(gotInit, initPlain) {
		t.Fatalf("OpenPart init = %q, err=%v", gotInit, err)
	}
	if gotSeg, err := rec.OpenPart(cek, 1, uploads[rec.Media.Segments[1].Blob.Ref.Link]); err != nil || !bytes.Equal(gotSeg, segments[1]) {
		t.Fatalf("OpenPart seg1 = %q, err=%v", gotSeg, err)
	}
	gotMeta, err := rec.OpenMetadata(cek, uploads[rec.Media.Metadata.Ref.Link])
	if err != nil || gotMeta.FormatReplySnippet(1000) != `0:01 re:"hello there"` {
		t.Fatalf("OpenMetadata = %+v, %v", gotMeta, err)
	}

	// The envelope unwraps with each recipient's private key.
	unwrapCtx := groupkeys.WrapContext{SpaceURI: space, AuthorDID: alice, RKey: rkey}
	envBytes := uploads[rec.Media.Key.Envelope.Ref.Link]
	for _, tc := range []struct {
		did string
		kp  *groupkeys.KeyPair
	}{{alice, aliceKP}, {bob, bobKP}} {
		got, err := groupkeys.UnwrapCEK(unwrapCtx, tc.did, []*groupkeys.KeyPair{tc.kp}, envBytes)
		if err != nil || !bytes.Equal(got, cek) {
			t.Fatalf("UnwrapCEK(%s) = %x, err=%v", tc.did, got, err)
		}
	}

	// The PDS received the record under the same rkey returned.
	var created bool
	for _, req := range fake.requestsCopy() {
		if req.Path != "/xrpc/com.atproto.space.createRecord" {
			continue
		}
		var body struct {
			Space      string `json:"space"`
			Collection string `json:"collection"`
			RKey       string `json:"rkey"`
		}
		_ = json.Unmarshal(req.Body, &body)
		if body.Space == space && body.Collection == CollectionVideo && body.RKey == rkey {
			created = true
		}
	}
	if !created {
		t.Fatal("video record was not created under the returned rkey")
	}

	// A PDS returning a different receipt must fail before any record is written.
	beforeCreate := 0
	for _, req := range fake.requestsCopy() {
		if req.Path == "/xrpc/com.atproto.space.createRecord" {
			beforeCreate++
		}
	}
	fake.mu.Lock()
	fake.corruptUpload = true
	fake.mu.Unlock()
	if _, _, _, err := engine.SealAndPublishVideo(ctx, testAccount(alice, srv), space,
		initPlain, segments, durations, 720, 1280, nil, nil); err == nil {
		t.Fatal("SealAndPublishVideo accepted a mismatched upload receipt")
	}
	afterCreate := 0
	for _, req := range fake.requestsCopy() {
		if req.Path == "/xrpc/com.atproto.space.createRecord" {
			afterCreate++
		}
	}
	if afterCreate != beforeCreate {
		t.Fatalf("createRecord count changed from %d to %d after rejected upload", beforeCreate, afterCreate)
	}
}

func TestSyncSeesReturnedRecordIDsSorted(t *testing.T) {
	// This guards deterministic Seen ordering when merging remote read state.
	fake, srv := newFakeFP(t)
	ctx := context.Background()
	const viewer = "did:plc:viewer"
	personal := "at://" + viewer + "/space/" + SpaceTypePersonal + "/self"
	conv := "at://" + viewer + "/space/" + SpaceType + "/3k7x2ab3cd4ef"
	fake.personalURI = personal
	fake.personalReady = true
	fake.addRecord(personal, viewer, CollectionBookmark, "bm1", BookmarkRecord{
		Type: CollectionBookmark, Space: conv, JoinedAt: "2026-01-01T00:00:00Z",
	})
	fake.addRecord(personal, viewer, CollectionReadState, "bm1", ReadStateRecord{
		Type: CollectionReadState, LastSeenAt: "2026-12-17T12:00:00Z",
	})
	fake.members[conv] = []spaces.Member{{DID: viewer, Read: true, Write: true}, {DID: "did:plc:bob", Read: true, Write: true}}
	fake.addRecord(conv, "did:plc:bob", CollectionVideo, "v2", testPlainVideo(t, "2026-12-17T11:00:00Z"))
	fake.addRecord(conv, "did:plc:bob", CollectionVideo, "v1", testPlainVideo(t, "2026-12-17T10:00:00Z"))
	engine := NewSyncEngine(testPDSClient(srv), nil, testSpaceSigner(t))
	res, err := engine.Sync(ctx, testAccount(viewer, srv))
	if err != nil {
		t.Fatal(err)
	}
	if !sort.StringsAreSorted(res.Seen) {
		t.Fatalf("Seen not sorted: %v", res.Seen)
	}
	if len(res.Snapshot.Videos) != 2 {
		t.Fatalf("videos = %+v", res.Snapshot.Videos)
	}
}

func TestParseVideoID(t *testing.T) {
	conv := "at://did:plc:alice/space/" + SpaceType + "/3k7x2ab3cd4ef"
	id := VideoID(conv, "did:plc:bob", "3k7x2ab3cd4eg")
	space, author, rkey, ok := ParseVideoID(id)
	if !ok || space != conv || author != "did:plc:bob" || rkey != "3k7x2ab3cd4eg" {
		t.Fatalf("ParseVideoID(%q) = %q, %q, %q, %v", id, space, author, rkey, ok)
	}
	alt := VideoID("at://did:plc:alice/space/"+SpaceType+"/3k7x2ab3cd4ef", "did:plc:bob", "3k7x2ab3cd4eg")
	if _, _, _, ok := ParseVideoID(alt); !ok {
		t.Fatalf("ParseVideoID rejected at:// space form %q", alt)
	}
	bad := []string{
		"",
		"at://did:plc:alice/space/" + SpaceType + "/tid",
		"not-a-space/did:plc:bob/rkey",
		"at://did:plc:alice/space/" + SpaceType + "/tid/bob/rkey",
		"at://did:plc:alice/space/" + SpaceType + "/tid/did:plc:bob/",
		"at://did:plc:alice/space/" + SpaceType + "/tid/did:plc:bob/bad|rkey",
		"at://did:plc:alice/space/" + SpaceType + "/tid/plc:bob/rkey",
		"at://did:plc:alice/space/" + SpaceType + "/tid/did:plc:bob/rkey/extra",
	}
	for _, raw := range bad {
		if _, _, _, ok := ParseVideoID(raw); ok {
			t.Errorf("ParseVideoID(%q) succeeded, want false", raw)
		}
	}
}

func TestSyncHydratesProfiles(t *testing.T) {
	fake, srv := newFakeFP(t)
	const viewer, bob, carol, dave = "did:plc:viewer", "did:plc:bob", "did:plc:carol", "did:plc:dave"
	personal := "at://" + viewer + "/space/" + SpaceTypePersonal + "/self"
	conv := "at://" + viewer + "/space/" + SpaceType + "/3k7x2ab3cd4ef"
	fake.personalURI = personal
	fake.personalReady = true
	fake.addRecord(personal, viewer, CollectionBookmark, "bm1", BookmarkRecord{
		Type: CollectionBookmark, Space: conv, JoinedAt: "2026-01-01T00:00:00Z",
	})
	fake.members[conv] = []spaces.Member{
		{DID: viewer, Read: true, Write: true},
		{DID: bob, Read: true, Write: true},
		{DID: carol, Read: true, Write: true},
		{DID: dave, Read: true, Write: true},
	}
	avatar := testBlobRef(t, "bob-avatar", "image/webp")
	fake.addPublicRecord(viewer, ProfileCollection, ProfileRKey, ProfileRecord{
		Type: ProfileCollection, DisplayName: "Viewer", UpdatedAt: "2026-12-21T10:00:00Z",
	})
	fake.addPublicRecord(bob, ProfileCollection, ProfileRKey, ProfileRecord{
		Type: ProfileCollection, DisplayName: "Bob Native", TimeZone: "Europe/Budapest",
		Avatar: &avatar, UpdatedAt: "2026-12-21T10:00:00Z",
	})
	fake.addPublicRecord(dave, ProfileCollection, ProfileRKey, ProfileRecord{
		Type: ProfileCollection, DisplayName: "Dave", TimeZone: "Mars/Olympus", UpdatedAt: "2026-12-21T10:00:00Z",
	})

	var socialMu sync.Mutex
	var socialActors []string
	socialSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/xrpc/app.bsky.actor.getProfile" {
			t.Errorf("unexpected social path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		actor := r.URL.Query().Get("actor")
		socialMu.Lock()
		socialActors = append(socialActors, actor)
		socialMu.Unlock()
		if actor != carol {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"ProfileNotFound"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"did": carol, "handle": "carol.bsky.social", "displayName": " Carol \tSmith ",
			"avatar": "https://cdn.bsky.app/carol.jpg",
		})
	}))
	defer socialSrv.Close()

	engine := NewSyncEngine(testPDSClient(srv), nil, testSpaceSigner(t))
	engine.Social = &social.Client{HTTP: socialSrv.Client(), BaseURL: socialSrv.URL}
	res, err := engine.Sync(context.Background(), testAccount(viewer, srv))
	if err != nil {
		t.Fatalf("Sync with profiles: %v", err)
	}
	people := make(map[string]int, len(res.Snapshot.People))
	for i, p := range res.Snapshot.People {
		people[p.DID] = i
	}
	bobPerson := res.Snapshot.People[people[bob]]
	if bobPerson.DisplayName != "Bob Native" || bobPerson.TimeZone != "Europe/Budapest" || bobPerson.AvatarCID != avatar.Ref.Link || bobPerson.Handle != "" || bobPerson.AvatarURL != "" {
		t.Fatalf("bob person = %+v", bobPerson)
	}
	carolPerson := res.Snapshot.People[people[carol]]
	if carolPerson.Handle != "carol.bsky.social" || carolPerson.DisplayName != "Carol Smith" || carolPerson.AvatarURL != "https://cdn.bsky.app/carol.jpg" || carolPerson.AvatarCID != "" || carolPerson.TimeZone != "" {
		t.Fatalf("carol person = %+v", carolPerson)
	}
	davePerson := res.Snapshot.People[people[dave]]
	if davePerson.DisplayName != "" || davePerson.TimeZone != "" || davePerson.Handle != "" || davePerson.AvatarURL != "" || davePerson.AvatarCID != "" {
		t.Fatalf("dave broken profile should stay blank: %+v", davePerson)
	}
	if len(socialActors) != 1 || socialActors[0] != carol {
		t.Fatalf("social calls = %v, want only carol", socialActors)
	}
}

func TestFetchVideoRecordAndDownloadVerifiedBlob(t *testing.T) {
	fake, srv := newFakeFP(t)
	ctx := context.Background()
	const viewer, bob = "did:plc:viewer", "did:plc:bob"
	conv := "at://" + viewer + "/space/" + SpaceType + "/3k7x2ab3cd4ef"
	rec := testPlainVideo(t, "2026-12-17T11:00:00Z")
	fake.addRecord(conv, bob, CollectionVideo, "vid1", rec)
	fake.addRecord(conv, bob, CollectionVideo, "bad", json.RawMessage(`{"$type":"app.sippy.temp.video","createdAt":"2026-12-17T11:00:00Z","media":{"$type":"app.sippy.temp.defs#plainMedia","video":{"$type":"blob","ref":{"$link":"bad-cid"},"mimeType":"video/mp4","size":10}}}`))

	engine := NewSyncEngine(testPDSClient(srv), nil, testSpaceSigner(t))
	acct := testAccount(viewer, srv)
	got, err := engine.FetchVideoRecord(ctx, acct, conv, bob, "vid1")
	if err != nil {
		t.Fatalf("FetchVideoRecord: %v", err)
	}
	if got.Type != CollectionVideo || got.CreatedAt != rec.CreatedAt || got.Media.Video.Ref.Link != rec.Media.Video.Ref.Link {
		t.Fatalf("FetchVideoRecord = %+v, want %+v", got, rec)
	}
	if _, err := engine.FetchVideoRecord(ctx, acct, conv, bob, "bad"); err == nil {
		t.Fatal("FetchVideoRecord accepted an invalid record")
	}
	for _, tc := range []struct {
		name, space, author, rkey string
	}{
		{"bad space", "not-a-space", bob, "vid1"},
		{"bad author", conv, "bob", "vid1"},
		{"empty rkey", conv, bob, ""},
		{"pipe rkey", conv, bob, "bad|rkey"},
	} {
		if _, err := engine.FetchVideoRecord(ctx, acct, tc.space, tc.author, tc.rkey); err == nil {
			t.Errorf("FetchVideoRecord(%s) succeeded, want error", tc.name)
		}
	}

	sealed := []byte("sealed blob bytes")
	ref := testBlobRef(t, string(sealed), octetStreamMime)
	fake.addBlob(bob, ref.Ref.Link, sealed)
	data, err := engine.DownloadVerifiedBlob(ctx, acct, conv, bob, ref)
	if err != nil {
		t.Fatalf("DownloadVerifiedBlob: %v", err)
	}
	if !bytes.Equal(data, sealed) {
		t.Fatalf("DownloadVerifiedBlob = %q, want %q", data, sealed)
	}

	// Credential reuse helper fetches a second blob without minting a new credential.
	cred, err := engine.PDS.GetSpaceCredential(ctx, acct, conv, engine.Signer)
	if err != nil {
		t.Fatalf("GetSpaceCredential: %v", err)
	}
	sealed2 := []byte("second sealed blob")
	ref2 := testBlobRef(t, string(sealed2), octetStreamMime)
	fake.addBlob(bob, ref2.Ref.Link, sealed2)
	data2, err := engine.DownloadVerifiedBlobWithCred(ctx, cred, bob, ref2)
	if err != nil || !bytes.Equal(data2, sealed2) {
		t.Fatalf("DownloadVerifiedBlobWithCred = %q, %v", data2, err)
	}

	// Corrupted bytes are rejected with a CID mismatch.
	corrupt := append([]byte(nil), sealed...)
	corrupt[0] ^= 0xff
	corruptRef := testBlobRef(t, string(sealed), octetStreamMime)
	fake.addBlob(bob, corruptRef.Ref.Link, corrupt)
	if _, err := engine.DownloadVerifiedBlob(ctx, acct, conv, bob, corruptRef); !errors.Is(err, ErrBlobCID) {
		t.Fatalf("DownloadVerifiedBlob corrupted = %v, want ErrBlobCID", err)
	}
	// Short bytes are rejected with a size mismatch.
	fake.addBlob(bob, corruptRef.Ref.Link, sealed[:len(sealed)-1])
	if _, err := engine.DownloadVerifiedBlob(ctx, acct, conv, bob, corruptRef); !errors.Is(err, ErrBlobSize) {
		t.Fatalf("DownloadVerifiedBlob short = %v, want ErrBlobSize", err)
	}
	// Invalid references are rejected before any request.
	badRef := ref
	badRef.Ref.Link = "../etc/passwd"
	if _, err := engine.DownloadVerifiedBlob(ctx, acct, conv, bob, badRef); err == nil {
		t.Fatal("DownloadVerifiedBlob accepted an invalid CID")
	}
	zeroRef := ref
	zeroRef.Size = 0
	if _, err := engine.DownloadVerifiedBlob(ctx, acct, conv, bob, zeroRef); err == nil {
		t.Fatal("DownloadVerifiedBlob accepted zero size")
	}
	tooBig := ref
	tooBig.Size = maxSegmentBytes + 1
	if _, err := engine.DownloadVerifiedBlob(ctx, acct, conv, bob, tooBig); err == nil {
		t.Fatal("DownloadVerifiedBlob accepted oversized ref")
	}
}

func TestSyncDoesNotMutateMissingPersonalSpace(t *testing.T) {
	fake, srv := newFakeFP(t)
	ctx := context.Background()
	const viewer = "did:plc:brandnew"
	fake.personalURI = "at://" + viewer + "/space/" + SpaceTypePersonal + "/self"
	fake.personalReady = false

	engine := NewSyncEngine(testPDSClient(srv), nil, testSpaceSigner(t))
	res, err := engine.Sync(ctx, testAccount(viewer, srv))
	if err != nil {
		t.Fatalf("Sync on missing personal space: %v", err)
	}
	if len(res.Snapshot.Conversations) != 0 || len(res.Snapshot.Videos) != 0 {
		t.Fatalf("expected empty snapshot, got %+v", res.Snapshot)
	}
	for _, req := range fake.requestsCopy() {
		if strings.HasSuffix(req.Path, ".createSpace") {
			t.Fatalf("read-only Sync called %s on missing personal space", req.Path)
		}
	}
	if _, _, ok := ParseConversationSpace("at://did:plc:a/space/" + SpaceType + "/tid/extra"); ok {
		t.Fatal("ParseConversationSpace accepted trailing segment")
	}
	if err := engine.InviteMember(ctx, testAccount(viewer, srv), "at://"+viewer+"/space/"+SpaceType+"/tid1", "not-a-did"); err == nil {
		t.Fatal("InviteMember accepted non-DID")
	}
}

func TestDirectConversationAndAcceptFlow(t *testing.T) {
	fake, srv := newFakeFP(t)
	ctx := context.Background()
	const alice, bob = "did:plc:alice", "did:plc:bob"
	alicePersonal := "at://" + alice + "/space/" + SpaceTypePersonal + "/self"
	bobPersonal := "at://" + bob + "/space/" + SpaceTypePersonal + "/self"
	dmSpace := "at://" + alice + "/space/" + SpaceType + "/3k7xdm1234567"
	fake.createConvURI = dmSpace
	fake.personalURI = alicePersonal
	fake.personalReady = false

	engine := NewSyncEngine(testPDSClient(srv), nil, testSpaceSigner(t))
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	engine.Now = func() time.Time { return now }

	if _, err := engine.CreateDirectSpace(ctx, testAccount(alice, srv), alice, nil); err == nil {
		t.Fatal("CreateDirectSpace accepted self-DM")
	}

	conv, err := engine.CreateDirectSpace(ctx, testAccount(alice, srv), bob, nil)
	if err != nil {
		t.Fatalf("CreateDirectSpace: %v", err)
	}
	if conv.ID != dmSpace || conv.Kind != KindDirect || conv.Title != "" || conv.OwnerDID != alice {
		t.Fatalf("created DM = %+v", conv)
	}
	if len(conv.MemberDIDs) != 2 || conv.MemberDIDs[0] != alice || conv.MemberDIDs[1] != bob {
		t.Fatalf("created DM members = %v", conv.MemberDIDs)
	}
	// Owner cannot accept their own space.
	if _, err := engine.AcceptInvitation(ctx, testAccount(alice, srv), dmSpace); !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("owner AcceptInvitation err = %v, want ErrPermissionDenied", err)
	}

	// Peer accepts the invitation: verifies credential, writes personal bookmark, returns KindDirect.
	fake.personalURI = bobPersonal
	fake.personalReady = false
	joined, err := engine.AcceptInvitation(ctx, testAccount(bob, srv), dmSpace)
	if err != nil {
		t.Fatalf("peer AcceptInvitation: %v", err)
	}
	if joined.ID != dmSpace || joined.Kind != KindDirect || joined.OwnerDID != alice {
		t.Fatalf("joined DM = %+v", joined)
	}
	bobBookmarks := fake.records[recKey(bobPersonal, bob, CollectionBookmark)]
	if len(bobBookmarks) != 1 || bobBookmarks[0].RKey != "3k7xdm1234567" {
		t.Fatalf("bob bookmarks = %+v", bobBookmarks)
	}

	// Re-accepting an archived bookmark unarchives it without creating a duplicate.
	fake.addRecord(bobPersonal, bob, CollectionBookmark, "3k7xdm1234567", BookmarkRecord{
		Type: CollectionBookmark, Space: dmSpace, JoinedAt: "2026-12-01T00:00:00Z", Archived: true,
	})
	if _, err := engine.AcceptInvitation(ctx, testAccount(bob, srv), dmSpace); err != nil {
		t.Fatalf("re-accept archived: %v", err)
	}
	bobBookmarks = fake.records[recKey(bobPersonal, bob, CollectionBookmark)]
	if len(bobBookmarks) != 1 {
		t.Fatalf("bob bookmarks after re-accept = %+v, want 1", bobBookmarks)
	}
	var unarchived BookmarkRecord
	if err := json.Unmarshal(bobBookmarks[0].Value, &unarchived); err != nil {
		t.Fatal(err)
	}
	if unarchived.Archived {
		t.Fatalf("re-accept left bookmark archived: %+v", unarchived)
	}

	// Forbidden space credential fails AcceptInvitation and writes no bookmark.
	const carol = "did:plc:carol"
	carolPersonal := "at://" + carol + "/space/" + SpaceTypePersonal + "/self"
	fake.personalURI = carolPersonal
	fake.personalReady = true
	fake.mu.Lock()
	fake.forbidden[dmSpace] = true
	fake.mu.Unlock()
	if _, err := engine.AcceptInvitation(ctx, testAccount(carol, srv), dmSpace); !errors.Is(err, spaces.ErrForbidden) {
		t.Fatalf("forbidden AcceptInvitation err = %v, want spaces.ErrForbidden", err)
	}
	if recs := fake.records[recKey(carolPersonal, carol, CollectionBookmark)]; len(recs) != 0 {
		t.Fatalf("forbidden AcceptInvitation wrote bookmark: %+v", recs)
	}
}

func TestLifecycleAuthorizationEnforcement(t *testing.T) {
	fake, srv := newFakeFP(t)
	ctx := context.Background()
	const alice, bob, carol = "did:plc:alice", "did:plc:bob", "did:plc:carol"
	groupSpace := "at://" + alice + "/space/" + SpaceType + "/3k7xgrp123456"
	directSpace := "at://" + alice + "/space/" + SpaceType + "/3k7xdm1234567"

	fake.members[groupSpace] = []spaces.Member{
		{DID: alice, Read: true, Write: true},
		{DID: bob, Read: true, Write: true},
	}
	fake.addRecord(groupSpace, alice, CollectionSettings, "self", SettingsRecord{
		Type: CollectionSettings, Title: "Crew", Days: []int{3}, UpdatedAt: "2026-12-20T10:00:00Z",
	})
	fake.members[directSpace] = []spaces.Member{
		{DID: alice, Read: true, Write: true},
		{DID: bob, Read: true, Write: true},
	}
	fake.addRecord(directSpace, alice, CollectionSettings, "self", SettingsRecord{
		Type: CollectionSettings, Title: "", UpdatedAt: "2026-12-20T10:00:00Z",
	})

	engine := NewSyncEngine(testPDSClient(srv), nil, testSpaceSigner(t))

	// Rename: group owner allowed; non-owner and 1:1 owner rejected.
	if _, err := engine.RenameConversation(ctx, testAccount(bob, srv), groupSpace, "Hijack", nil); !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("non-owner RenameConversation err = %v, want ErrPermissionDenied", err)
	}
	if _, err := engine.RenameConversation(ctx, testAccount(alice, srv), directSpace, "Named DM", nil); !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("1:1 owner RenameConversation err = %v, want ErrPermissionDenied", err)
	}
	if got, err := engine.RenameConversation(ctx, testAccount(alice, srv), groupSpace, "New Crew", nil); err != nil || got.Title != "New Crew" {
		t.Fatalf("group owner RenameConversation = %+v, %v", got, err)
	}

	// Invite: non-owner and 1:1 owner rejected; group owner allowed.
	if err := engine.InviteMember(ctx, testAccount(bob, srv), groupSpace, carol); !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("non-owner InviteMember err = %v, want ErrPermissionDenied", err)
	}
	if err := engine.InviteMember(ctx, testAccount(alice, srv), directSpace, carol); !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("1:1 owner InviteMember err = %v, want ErrPermissionDenied", err)
	}
	if err := engine.InviteMember(ctx, testAccount(alice, srv), groupSpace, carol); err != nil {
		t.Fatalf("group owner InviteMember: %v", err)
	}

	// RemoveMember: group owner allowed; non-owner, self, and 1:1 owner rejected.
	if err := engine.RemoveMember(ctx, testAccount(bob, srv), groupSpace, carol); !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("non-owner RemoveMember err = %v, want ErrPermissionDenied", err)
	}
	if err := engine.RemoveMember(ctx, testAccount(alice, srv), groupSpace, alice); !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("self RemoveMember err = %v, want ErrPermissionDenied", err)
	}
	if err := engine.RemoveMember(ctx, testAccount(alice, srv), directSpace, bob); !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("1:1 owner RemoveMember err = %v, want ErrPermissionDenied", err)
	}
	if err := engine.RemoveMember(ctx, testAccount(alice, srv), groupSpace, bob); err != nil {
		t.Fatalf("group owner RemoveMember: %v", err)
	}

	// WithdrawInvitation: owner allowed for both group and 1:1; non-owner and self rejected.
	if err := engine.WithdrawInvitation(ctx, testAccount(bob, srv), directSpace, alice); !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("non-owner WithdrawInvitation err = %v, want ErrPermissionDenied", err)
	}
	if err := engine.WithdrawInvitation(ctx, testAccount(alice, srv), directSpace, alice); !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("self WithdrawInvitation err = %v, want ErrPermissionDenied", err)
	}
	if err := engine.WithdrawInvitation(ctx, testAccount(alice, srv), directSpace, bob); err != nil {
		t.Fatalf("1:1 owner WithdrawInvitation: %v", err)
	}
	if err := engine.WithdrawInvitation(ctx, testAccount(alice, srv), groupSpace, carol); err != nil {
		t.Fatalf("group owner WithdrawInvitation: %v", err)
	}
}

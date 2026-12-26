package mobile

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"tangled.org/agbocsardi.com/sippy/core/mobile/internal/runtimecfg"
	"testing"
	"time"

	"tangled.org/agbocsardi.com/sippy/core/atproto/oauth"
	"tangled.org/agbocsardi.com/sippy/core/atproto/social"
	"tangled.org/agbocsardi.com/sippy/core/atproto/spaces"
	"tangled.org/agbocsardi.com/sippy/core/atproto/transport"
	"tangled.org/agbocsardi.com/sippy/core/blob"
	"tangled.org/agbocsardi.com/sippy/core/groupkeys"
	"tangled.org/agbocsardi.com/sippy/core/waffle"
)

type syncCapturedRequest struct {
	Method        string
	Path          string
	Query         url.Values
	Body          []byte
	Authorization string
}

type syncTestPDS struct {
	t *testing.T

	mu            sync.Mutex
	serverURL     string
	requests      []syncCapturedRequest
	records       map[string][]spaces.Record
	publicRecords map[string]json.RawMessage
	blobs         map[string][]byte
	profiles      map[string]any
	uploads       map[string][]byte
	uploaded      int

	didByPath map[string]string
	members   map[string][]spaces.Member
	forbidden map[string]bool

	groupRoles             map[string]map[string][]string
	groupForbiddenExmember bool
	failLeaveGroup         bool
	beforePutReadState     func()
	afterListRecordsRead   func(collection string)
	rejectedAccessTokens   map[string]bool

	personalURI       string
	personalReady     bool
	conversationURI   string
	refreshCalls      int
	rejectRefresh     bool
	refreshTokenUsed  string
	createdRecordBody []byte
	getGroupCalls     int
	getGroupStatus    int
	getGroupErrorName string

	didFor  func(string) string
	pathFor func(string) string
}

func newSyncTestPDS(t *testing.T) (*syncTestPDS, *httptest.Server) {
	t.Helper()
	f := &syncTestPDS{
		t:                    t,
		records:              make(map[string][]spaces.Record),
		publicRecords:        make(map[string]json.RawMessage),
		blobs:                make(map[string][]byte),
		profiles:             make(map[string]any),
		uploads:              make(map[string][]byte),
		didByPath:            make(map[string]string),
		members:              make(map[string][]spaces.Member),
		forbidden:            make(map[string]bool),
		groupRoles:           make(map[string]map[string][]string),
		rejectedAccessTokens: make(map[string]bool),
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(f.serveHTTP))
	f.serverURL = srv.URL
	host := strings.TrimPrefix(srv.URL, "https://")
	hostEncoded := strings.ReplaceAll(host, ":", "%3A")
	f.didFor = func(name string) string { return "did:web:" + hostEncoded + ":" + name }
	f.pathFor = func(name string) string { return "/" + name + "/did.json" }
	t.Cleanup(srv.Close)
	return f, srv
}

// didFor/pathFor are assigned after the test server URL is known.
func (f *syncTestPDS) registerDID(name string) string {
	did := f.didFor(name)
	f.didByPath[f.pathFor(name)] = did
	return did
}

func syncAccessToken(r *http.Request) string {
	auth := r.Header.Get("Authorization")
	for _, prefix := range []string{"Bearer ", "DPoP "} {
		if strings.HasPrefix(auth, prefix) {
			return strings.TrimPrefix(auth, prefix)
		}
	}
	return ""
}

func (f *syncTestPDS) tokenDID(r *http.Request) string {
	auth := r.Header.Get("Authorization")
	for _, prefix := range []string{"Bearer ", "DPoP "} {
		if strings.HasPrefix(auth, prefix) {
			tok := strings.TrimPrefix(auth, prefix)
			for _, p := range []string{"tok:", "svc:"} {
				if strings.HasPrefix(tok, p) {
					return strings.TrimPrefix(tok, p)
				}
			}
		}
	}
	return ""
}

func syncRecKey(space, repo, collection string) string {
	return space + "\n" + repo + "\n" + collection
}

func (f *syncTestPDS) addRecord(space, repo, collection, rkey string, value any) {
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
	key := syncRecKey(space, repo, collection)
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

func (f *syncTestPDS) recordsCopy(space, repo, collection string) []spaces.Record {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]spaces.Record(nil), f.records[syncRecKey(space, repo, collection)]...)
}

func (f *syncTestPDS) addPublicRecord(repo, collection, rkey string, value any) {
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

func (f *syncTestPDS) addBlob(repo, cid string, data []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.blobs[repo+"\n"+cid] = append([]byte(nil), data...)
}

func (f *syncTestPDS) addProfile(actor string, profile any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.profiles[actor] = profile
}

func (f *syncTestPDS) requestsCopy() []syncCapturedRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]syncCapturedRequest(nil), f.requests...)
}

func (f *syncTestPDS) uploadsCopy() map[string][]byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[string][]byte, len(f.uploads))
	for k, v := range f.uploads {
		out[k] = append([]byte(nil), v...)
	}
	return out
}

func (f *syncTestPDS) serveHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, 8<<20))
	f.mu.Lock()
	f.requests = append(f.requests, syncCapturedRequest{
		Method: r.Method, Path: r.URL.Path, Query: r.URL.Query(), Body: body, Authorization: r.Header.Get("Authorization"),
	})
	f.mu.Unlock()

	writeJSONResp := func(status int, value any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(value)
	}

	// DID documents for did:web test accounts.
	if did, ok := f.didByPath[r.URL.Path]; ok {
		writeJSONResp(http.StatusOK, map[string]any{
			"id": did,
			"service": []map[string]any{{
				"id": "#atproto_pds", "type": "AtprotoPersonalDataServer", "serviceEndpoint": f.serverURL,
			}},
		})
		return
	}
	switch r.URL.Path {
	case "/xrpc/com.atproto.server.describeServer":
		writeJSONResp(http.StatusOK, map[string]any{
			"did":                  "did:web:groups.example",
			"availableUserDomains": []string{".groups.example"},
		})
	case "/xrpc/com.atproto.server.getServiceAuth":
		writeJSONResp(http.StatusOK, map[string]any{"token": "svc:" + f.tokenDID(r)})
	case "/xrpc/org.atgrp.internal.getGroup":
		caller := f.tokenDID(r)
		gid := r.URL.Query().Get("group")
		f.mu.Lock()
		f.getGroupCalls++
		forcedStatus := f.getGroupStatus
		forcedErrName := f.getGroupErrorName
		rolesByUser, ok := f.groupRoles[gid]
		var roles []string
		if ok {
			roles = append([]string(nil), rolesByUser[caller]...)
		}
		forbiddenExmember := f.groupForbiddenExmember
		f.mu.Unlock()
		if forcedStatus != 0 {
			body := map[string]any{}
			if forcedErrName != "" {
				body["error"] = forcedErrName
			}
			writeJSONResp(forcedStatus, body)
			return
		}
		if !ok {
			writeJSONResp(http.StatusNotFound, map[string]any{"error": "GroupNotFound"})
			return
		}
		if len(roles) == 0 && forbiddenExmember {
			writeJSONResp(http.StatusForbidden, map[string]any{"error": "Forbidden"})
			return
		}
		writeJSONResp(http.StatusOK, map[string]any{"did": gid, "viewerRoles": roles})
	case "/xrpc/org.atgrp.leaveGroup":
		caller := f.tokenDID(r)
		var req struct {
			Group string `json:"group"`
		}
		_ = json.Unmarshal(body, &req)
		f.mu.Lock()
		fail := f.failLeaveGroup
		if !fail {
			if rolesByUser, ok := f.groupRoles[req.Group]; ok {
				delete(rolesByUser, caller)
			}
		}
		f.mu.Unlock()
		if fail {
			writeJSONResp(http.StatusForbidden, map[string]any{"error": "Forbidden"})
			return
		}
		writeJSONResp(http.StatusOK, map[string]any{})
	case "/.well-known/oauth-protected-resource":
		writeJSONResp(http.StatusOK, map[string]any{
			"resource":              f.serverURL,
			"authorization_servers": []string{f.serverURL},
		})
	case "/.well-known/oauth-authorization-server":
		writeJSONResp(http.StatusOK, map[string]any{
			"issuer":                                f.serverURL,
			"authorization_endpoint":                f.serverURL + "/oauth/authorize",
			"token_endpoint":                        f.serverURL + "/oauth/token",
			"revocation_endpoint":                   f.serverURL + "/oauth/revoke",
			"pushed_authorization_request_endpoint": f.serverURL + "/oauth/par",
			"scopes_supported":                      []string{"atproto", "transition:generic"},
			"dpop_signing_alg_values_supported":     []string{"ES256"},
			"code_challenge_methods_supported":      []string{"S256"},
		})
	case "/oauth/token":
		form, _ := url.ParseQuery(string(body))
		f.mu.Lock()
		f.refreshCalls++
		f.refreshTokenUsed = form.Get("refresh_token")
		reject := f.rejectRefresh
		f.mu.Unlock()
		if reject {
			writeJSONResp(http.StatusBadRequest, map[string]any{"error": "invalid_grant"})
			return
		}
		f.mu.Lock()
		viewer := ""
		for _, did := range f.didByPath {
			if strings.HasSuffix(did, ":viewer") {
				viewer = did
				break
			}
		}
		f.mu.Unlock()
		writeJSONResp(http.StatusOK, map[string]any{
			"access_token":  "access-new",
			"token_type":    "DPoP",
			"expires_in":    3600,
			"refresh_token": "refresh-new",
			"scope":         "atproto transition:generic",
			"sub":           viewer,
		})
	case "/xrpc/com.atproto.repo.getRecord":
		q := r.URL.Query()
		key := q.Get("repo") + "\n" + q.Get("collection") + "\n" + q.Get("rkey")
		f.mu.Lock()
		raw, ok := f.publicRecords[key]
		f.mu.Unlock()
		if !ok {
			writeJSONResp(http.StatusNotFound, map[string]any{"error": "RecordNotFound"})
			return
		}
		writeJSONResp(http.StatusOK, map[string]any{
			"uri":   "at://" + q.Get("repo") + "/" + q.Get("collection") + "/" + q.Get("rkey"),
			"cid":   "cid-public",
			"value": raw,
		})
	case "/xrpc/com.atproto.space.getRecord":
		q := r.URL.Query()
		f.mu.Lock()
		recs := append([]spaces.Record(nil), f.records[syncRecKey(q.Get("space"), q.Get("repo"), q.Get("collection"))]...)
		f.mu.Unlock()
		for _, rec := range recs {
			if rec.RKey == q.Get("rkey") {
				writeJSONResp(http.StatusOK, map[string]any{
					"uri":   "at://" + q.Get("repo") + "/space/" + rec.RKey,
					"cid":   rec.CID,
					"value": rec.Value,
				})
				return
			}
		}
		writeJSONResp(http.StatusNotFound, map[string]any{"error": "RecordNotFound"})
	case "/xrpc/com.atproto.space.getBlob":
		q := r.URL.Query()
		f.mu.Lock()
		data, ok := f.blobs[q.Get("repo")+"\n"+q.Get("cid")]
		f.mu.Unlock()
		if !ok {
			writeJSONResp(http.StatusNotFound, map[string]any{"error": "BlobNotFound"})
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	case "/xrpc/app.bsky.actor.getProfile":
		actor := r.URL.Query().Get("actor")
		f.mu.Lock()
		profile, ok := f.profiles[actor]
		f.mu.Unlock()
		if !ok {
			writeJSONResp(http.StatusNotFound, map[string]any{"error": "ProfileNotFound"})
			return
		}
		writeJSONResp(http.StatusOK, profile)
	case "/xrpc/com.atproto.space.getDelegationToken":
		f.mu.Lock()
		rejected := f.rejectedAccessTokens[syncAccessToken(r)]
		f.mu.Unlock()
		if rejected {
			writeJSONResp(http.StatusUnauthorized, map[string]any{"error": "invalid_token"})
			return
		}
		writeJSONResp(http.StatusOK, map[string]any{"token": "delegation-token"})
	case "/xrpc/com.atproto.space.getSpaceCredential":
		var req struct {
			Space string `json:"space"`
		}
		_ = json.Unmarshal(body, &req)
		f.mu.Lock()
		rejected := f.rejectedAccessTokens[syncAccessToken(r)]
		ready := req.Space != f.personalURI || f.personalReady
		denied := f.forbidden[req.Space]
		f.mu.Unlock()
		if rejected {
			writeJSONResp(http.StatusUnauthorized, map[string]any{"error": "invalid_token"})
			return
		}
		if denied {
			writeJSONResp(http.StatusForbidden, map[string]any{"error": "Forbidden", "message": "not a member"})
			return
		}
		if !ready {
			writeJSONResp(http.StatusNotFound, map[string]any{"error": "SpaceNotFound"})
			return
		}
		writeJSONResp(http.StatusOK, map[string]any{"credential": "credential"})
	case "/xrpc/com.atproto.space.listRecords":
		space := r.URL.Query().Get("space")
		repo := r.URL.Query().Get("repo")
		collection := r.URL.Query().Get("collection")
		f.mu.Lock()
		recs := append([]spaces.Record(nil), f.records[syncRecKey(space, repo, collection)]...)
		afterRead := f.afterListRecordsRead
		f.mu.Unlock()
		if afterRead != nil {
			afterRead(collection)
		}
		out := make([]map[string]any, 0, len(recs))
		for _, rec := range recs {
			out = append(out, map[string]any{
				"uri":        fmt.Sprintf("at://%s/space/%s", repo, rec.RKey),
				"cid":        rec.CID,
				"collection": rec.Collection,
				"rkey":       rec.RKey,
				"value":      rec.Value,
			})
		}
		writeJSONResp(http.StatusOK, map[string]any{"records": out})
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
			writeJSONResp(http.StatusBadRequest, map[string]any{"error": "InvalidRequest"})
			return
		}
		f.mu.Lock()
		hook := f.beforePutReadState
		f.mu.Unlock()
		if req.Collection == waffle.CollectionReadState && hook != nil {
			hook()
		}
		f.addRecord(req.Space, req.Repo, req.Collection, req.RKey, req.Record)
		writeJSONResp(http.StatusOK, map[string]any{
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
			writeJSONResp(http.StatusBadRequest, map[string]any{"error": "InvalidRequest"})
			return
		}
		f.mu.Lock()
		f.createdRecordBody = append([]byte(nil), req.Record...)
		f.mu.Unlock()
		f.addRecord(req.Space, req.Repo, req.Collection, req.RKey, req.Record)
		writeJSONResp(http.StatusOK, map[string]any{
			"uri": fmt.Sprintf("at://%s/space/%s/%s/%s", req.Space, req.Repo, req.Collection, req.RKey),
			"cid": "cid-" + req.RKey,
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
		key := syncRecKey(req.Space, req.Repo, req.Collection)
		var kept []spaces.Record
		for _, rec := range f.records[key] {
			if rec.RKey != req.RKey {
				kept = append(kept, rec)
			}
		}
		f.records[key] = kept
		f.mu.Unlock()
		writeJSONResp(http.StatusOK, map[string]any{})
	case "/xrpc/com.atproto.simplespace.createSpace":
		f.mu.Lock()
		uri := f.conversationURI
		f.mu.Unlock()
		writeJSONResp(http.StatusOK, map[string]any{"uri": uri})
	case "/xrpc/com.atproto.space.createSpace":
		f.mu.Lock()
		f.personalReady = true
		uri := f.personalURI
		f.mu.Unlock()
		writeJSONResp(http.StatusOK, map[string]any{"space": uri, "uri": uri})
	case "/xrpc/com.atproto.simplespace.listMembers":
		f.mu.Lock()
		members := append([]spaces.Member(nil), f.members[r.URL.Query().Get("space")]...)
		f.mu.Unlock()
		writeJSONResp(http.StatusOK, map[string]any{"members": members})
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
		replaced := false
		for i := range list {
			if list[i].DID == req.DID {
				list[i].Read, list[i].Write = req.Read, req.Write
				replaced = true
				break
			}
		}
		if !replaced {
			list = append(list, spaces.Member{DID: req.DID, Read: req.Read, Write: req.Write})
		}
		f.members[req.Space] = list
		f.mu.Unlock()
		writeJSONResp(http.StatusOK, map[string]any{})
	case "/xrpc/com.atproto.simplespace.removeMember":
		var req struct {
			Space string `json:"space"`
			DID   string `json:"did"`
		}
		_ = json.Unmarshal(body, &req)
		f.mu.Lock()
		list := f.members[req.Space]
		kept := make([]spaces.Member, 0, len(list))
		for _, m := range list {
			if m.DID != req.DID {
				kept = append(kept, m)
			}
		}
		f.members[req.Space] = kept
		f.mu.Unlock()
		writeJSONResp(http.StatusOK, map[string]any{})
	case "/xrpc/com.atproto.repo.uploadBlob":
		cid, err := blob.CIDForRaw(bytes.NewReader(body))
		if err != nil {
			f.t.Errorf("uploadBlob CID: %v", err)
			writeJSONResp(http.StatusInternalServerError, map[string]any{"error": "InternalServerError"})
			return
		}
		f.mu.Lock()
		f.uploaded++
		f.uploads[cid] = append([]byte(nil), body...)
		f.mu.Unlock()
		writeJSONResp(http.StatusOK, map[string]any{"blob": map[string]any{
			"$type":    "blob",
			"ref":      map[string]any{"$link": cid},
			"mimeType": r.Header.Get("Content-Type"),
			"size":     len(body),
		}})
	default:
		f.t.Errorf("unexpected sync fake PDS request: %s %s", r.Method, r.URL.Path)
		writeJSONResp(http.StatusNotFound, map[string]any{"error": "NotFound"})
	}
}

// Fields assigned by newSyncTestPDS via closures; declared separately so the
// struct literal above stays readable.
func init() {}

type syncRecordingListener struct {
	mu       sync.Mutex
	sessions []*Session
	data     []string
}

func (l *syncRecordingListener) SessionChanged(s *Session) {
	l.mu.Lock()
	defer l.mu.Unlock()
	copy := *s
	l.sessions = append(l.sessions, &copy)
}

func (l *syncRecordingListener) DataChanged(scope string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.data = append(l.data, scope)
}

func (l *syncRecordingListener) snapshot() ([]*Session, []string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]*Session(nil), l.sessions...), append([]string(nil), l.data...)
}

func newSyncWaffleClient(t *testing.T, srv *httptest.Server, session *Session, signer DPoPSigner, listener Listener) *WaffleClient {
	t.Helper()
	prev := runtimecfg.SyncClientBuilder
	runtimecfg.SyncClientBuilder = func(transport.Options) (*http.Client, error) {
		return srv.Client(), nil
	}
	t.Cleanup(func() { runtimecfg.SyncClientBuilder = prev })
	client, err := NewWaffleClient(session, signer, t.TempDir(), listener)
	if err != nil {
		t.Fatalf("NewWaffleClient: %v", err)
	}
	client.remote.coord.now = mobileTestClock
	client.social = &social.Client{HTTP: srv.Client(), BaseURL: srv.URL}
	return client
}

func syncTestVideoRecord(t *testing.T, createdAt string) waffle.VideoRecord {
	t.Helper()
	cid, err := blob.CIDForRaw(bytes.NewReader([]byte("video-bytes-" + createdAt)))
	if err != nil {
		t.Fatal(err)
	}
	ref := spaces.BlobRef{Type: "blob", MimeType: "video/mp4", Size: 10}
	ref.Ref.Link = cid
	return waffle.VideoRecord{
		Type:       waffle.CollectionVideo,
		CreatedAt:  createdAt,
		DurationMs: 8000,
		Media:      waffle.Media{Kind: waffle.MediaKindPlain, Video: ref},
	}
}

func TestNewWaffleClientSyncRefreshListenerAndViews(t *testing.T) {
	f, srv := newSyncTestPDS(t)
	viewer := f.registerDID("viewer")
	peer := f.registerDID("peer")
	personal := waffle.PersonalSpaceURI(viewer)
	conv := "at://" + viewer + "/space/" + waffle.SpaceType + "/3k7x2ab3cd4ef"
	f.personalURI = personal
	f.personalReady = true
	f.members[conv] = []spaces.Member{
		{DID: viewer, Read: true, Write: true},
		{DID: peer, Read: true, Write: true},
	}
	now := mobileTestNow
	f.addRecord(personal, viewer, waffle.CollectionBookmark, "bm1", waffle.BookmarkRecord{
		Type: waffle.CollectionBookmark, Space: conv, JoinedAt: now.Add(-time.Hour).Format(time.RFC3339Nano),
	})
	f.addRecord(personal, viewer, waffle.CollectionReadState, "bm1", waffle.ReadStateRecord{
		Type: waffle.CollectionReadState, LastSeenAt: now.Add(-30 * time.Minute).Format(time.RFC3339Nano),
	})
	f.addRecord(conv, viewer, waffle.CollectionSettings, "self", waffle.SettingsRecord{
		Type:      waffle.CollectionSettings,
		Title:     "Crew",
		Days:      []int{int(now.Weekday())},
		UpdatedAt: now.Add(-2 * time.Hour).Format(time.RFC3339Nano),
	})
	video := syncTestVideoRecord(t, now.Format(time.RFC3339Nano))
	f.addRecord(conv, peer, waffle.CollectionVideo, "vid1", video)

	session := &Session{
		DID:           viewer,
		PDSURL:        srv.URL,
		Issuer:        srv.URL,
		ClientID:      "https://ios.waffle.app/oauth/client-metadata.json",
		Scope:         "atproto transition:generic",
		AccessToken:   "access-old",
		RefreshToken:  "refresh-old",
		ExpiresAtUnix: mobileTestNow.Add(30 * time.Second).Unix(),
		DPoPNonce:     "nonce-old",
	}
	signer := newPlatformSigner(t)
	listener := &syncRecordingListener{}
	client := newSyncWaffleClient(t, srv, session, signer, listener)
	t.Cleanup(func() { client.Close() })

	if err := client.Sync(); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if f.refreshCalls != 1 || f.refreshTokenUsed != "refresh-old" {
		t.Fatalf("refresh calls = %d, used = %q", f.refreshCalls, f.refreshTokenUsed)
	}
	sessions, data := listener.snapshot()
	if len(sessions) != 1 {
		t.Fatalf("SessionChanged calls = %d, want 1", len(sessions))
	}
	if want := mobileTestNow.Add(time.Hour).Unix(); sessions[0].AccessToken != "access-new" || sessions[0].RefreshToken != "refresh-new" ||
		sessions[0].ExpiresAtUnix != want {
		t.Fatalf("SessionChanged session = %+v", sessions[0])
	}
	if len(data) != 1 || data[0] != "all" {
		t.Fatalf("DataChanged = %v, want [all]", data)
	}
	// Later space calls must use the refreshed token.
	var sawNewToken bool
	for _, req := range f.requestsCopy() {
		if strings.Contains(req.Path, "getDelegationToken") && req.Authorization == "DPoP access-new" {
			sawNewToken = true
		}
	}
	if !sawNewToken {
		t.Fatal("spaces calls did not use the refreshed access token")
	}

	convs := client.Conversations()
	if convs.Len() != 1 {
		t.Fatalf("Conversations().Len() = %d, want 1", convs.Len())
	}
	c := convs.Get(0)
	if c.ID != conv || c.Kind != string(waffle.KindGroup) || c.DisplayName != "Crew" {
		t.Fatalf("conversation = %+v", c)
	}
	if c.DaysMask != int64(1)<<uint(now.Weekday()) {
		t.Fatalf("DaysMask = %d, want weekday %d bit", c.DaysMask, now.Weekday())
	}
	if c.Members.Len() != 1 || c.Members.Get(0).DID != peer {
		t.Fatalf("members = %+v", c.Members)
	}

	today, err := client.Today(mobileTestNow.UnixMilli(), "UTC")
	if err != nil {
		t.Fatalf("Today: %v", err)
	}
	if today.New.Len() != 1 {
		t.Fatalf("Today.New.Len() = %d, want 1 unseen peer video", today.New.Len())
	}
	if today.New.Get(0).AuthorDID != peer || today.New.Get(0).ID == "" {
		t.Fatalf("Today.New[0] = %+v", today.New.Get(0))
	}
	if today.YourTurn.Len() != 1 {
		t.Fatalf("Today.YourTurn.Len() = %d, want 1", today.YourTurn.Len())
	}
	if today.Quiet {
		t.Fatal("Today.Quiet = true with new waffles")
	}

	client.Close()
	client.Close() // safe to call twice
}

func TestSyncRejectedRefreshSurfacesReauthRequired(t *testing.T) {
	f, srv := newSyncTestPDS(t)
	viewer := f.registerDID("viewer")
	personal := waffle.PersonalSpaceURI(viewer)
	f.personalURI = personal
	f.personalReady = true
	f.rejectRefresh = true
	session := &Session{
		DID:           viewer,
		PDSURL:        srv.URL,
		Issuer:        srv.URL,
		ClientID:      "https://ios.waffle.app/oauth/client-metadata.json",
		Scope:         "atproto transition:generic",
		AccessToken:   "access-old",
		RefreshToken:  "refresh-old",
		ExpiresAtUnix: mobileTestNow.Add(-time.Minute).Unix(),
	}
	listener := &syncRecordingListener{}
	client := newSyncWaffleClient(t, srv, session, newPlatformSigner(t), listener)
	defer client.Close()
	err := client.Sync()
	if err == nil {
		t.Fatal("Sync with rejected refresh succeeded")
	}
	if !IsReauthRequired(err) {
		t.Fatalf("Sync error = %v, want IsReauthRequired", err)
	}
	if _, data := listener.snapshot(); len(data) != 0 {
		t.Fatalf("DataChanged called on failed sync: %v", data)
	}
}

func TestConversationManagementMethods(t *testing.T) {
	f, srv := newSyncTestPDS(t)
	viewer := f.registerDID("viewer")
	peer := f.registerDID("peer")
	personal := waffle.PersonalSpaceURI(viewer)
	conv := "at://" + viewer + "/space/" + waffle.SpaceType + "/3k7x2ab3cd4ef"
	f.personalURI = personal
	f.personalReady = false
	f.conversationURI = conv
	f.members[conv] = []spaces.Member{{DID: viewer, Read: true, Write: true}, {DID: peer, Read: true, Write: true}}

	session := &Session{
		DID:           viewer,
		PDSURL:        srv.URL,
		Issuer:        srv.URL,
		ClientID:      "https://ios.waffle.app/oauth/client-metadata.json",
		Scope:         "atproto transition:generic",
		AccessToken:   "access",
		RefreshToken:  "refresh",
		ExpiresAtUnix: mobileTestNow.Add(time.Hour).Unix(),
	}
	listener := &syncRecordingListener{}
	client := newSyncWaffleClient(t, srv, session, newPlatformSigner(t), listener)
	defer client.Close()

	daysMask := (1 << 1) | (1 << 3) // Monday + Wednesday
	id, err := client.CreateGroup("  Book club  ", daysMask)
	if err != nil {
		t.Fatalf("CreateGroup: %v", err)
	}
	if id != conv {
		t.Fatalf("CreateGroup = %q, want %q", id, conv)
	}
	settingsRecs := f.recordsCopy(conv, viewer, waffle.CollectionSettings)
	if len(settingsRecs) != 1 {
		t.Fatalf("settings records = %+v", settingsRecs)
	}
	var settings waffle.SettingsRecord
	if err := json.Unmarshal(settingsRecs[0].Value, &settings); err != nil {
		t.Fatal(err)
	}
	if settings.Title != "Book club" || len(settings.Days) != 2 || settings.Days[0] != 1 || settings.Days[1] != 3 {
		t.Fatalf("created settings = %+v", settings)
	}
	bookmarks := f.recordsCopy(personal, viewer, waffle.CollectionBookmark)
	if len(bookmarks) != 1 || bookmarks[0].RKey != "3k7x2ab3cd4ef" {
		t.Fatalf("bookmarks = %+v", bookmarks)
	}
	var bookmark waffle.BookmarkRecord
	if err := json.Unmarshal(bookmarks[0].Value, &bookmark); err != nil {
		t.Fatal(err)
	}
	if bookmark.Space != conv {
		t.Fatalf("bookmark = %+v", bookmark)
	}

	// Rename preserves the days from the resolved settings.
	if err := client.Rename(conv, "Renamed crew"); err != nil {
		t.Fatalf("Rename: %v", err)
	}
	settingsRecs = f.recordsCopy(conv, viewer, waffle.CollectionSettings)
	if len(settingsRecs) != 1 {
		t.Fatalf("settings records after rename = %+v", settingsRecs)
	}
	if err := json.Unmarshal(settingsRecs[0].Value, &settings); err != nil {
		t.Fatal(err)
	}
	if settings.Title != "Renamed crew" || len(settings.Days) != 2 || settings.Days[0] != 1 || settings.Days[1] != 3 {
		t.Fatalf("renamed settings = %+v", settings)
	}
	if err := client.Rename(conv, "  "); err == nil {
		t.Fatal("Rename accepted a blank title")
	}

	// SetDays preserves the resolved title.
	sundayMask := 1 << 0
	if err := client.SetDays(conv, sundayMask); err != nil {
		t.Fatalf("SetDays: %v", err)
	}
	settingsRecs = f.recordsCopy(conv, viewer, waffle.CollectionSettings)
	if err := json.Unmarshal(settingsRecs[0].Value, &settings); err != nil {
		t.Fatal(err)
	}
	if settings.Title != "Renamed crew" || len(settings.Days) != 1 || settings.Days[0] != 0 {
		t.Fatalf("set days settings = %+v", settings)
	}

	// Invite by DID.
	if err := client.Invite(conv, peer); err != nil {
		t.Fatalf("Invite: %v", err)
	}
	var sawPutMember bool
	for _, req := range f.requestsCopy() {
		if req.Path != "/xrpc/com.atproto.simplespace.putMember" {
			continue
		}
		var body map[string]any
		_ = json.Unmarshal(req.Body, &body)
		if body["space"] == conv && body["did"] == peer && body["read"] == true && body["write"] == true {
			sawPutMember = true
		}
	}
	if !sawPutMember {
		t.Fatal("Invite did not putMember(read=true,write=true)")
	}
	// Cache should reflect the created group, rename, set days, and invited peer.
	convs := client.Conversations()
	if convs.Len() != 1 || convs.Get(0).DisplayName != "Renamed crew" || convs.Get(0).DaysMask != int64(sundayMask) || convs.Get(0).Members.Len() != 1 {
		t.Fatalf("cached conversation after lifecycle mutations = %+v", convs.Get(0))
	}

	// Remove removes peer from the group and updates the cache.
	if err := client.Remove(conv, peer); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if got := client.Conversations().Get(0); got.Members.Len() != 0 {
		t.Fatalf("cached members after Remove = %d, want 0", got.Members.Len())
	}

	// Owner cannot leave their own conversation.
	if err := client.Leave(conv); !IsPermissionDenied(err) {
		t.Fatalf("owner Leave err = %v, want IsPermissionDenied", err)
	}
}

func TestPublishEncryptedMediaWrapsUploadsAndUpdatesCache(t *testing.T) {
	f, srv := newSyncTestPDS(t)
	viewer := f.registerDID("viewer")
	peer := f.registerDID("peer")
	personal := waffle.PersonalSpaceURI(viewer)
	conv := "at://" + viewer + "/space/" + waffle.SpaceType + "/3k7x2ab3cd4ef"
	f.personalURI = personal
	f.personalReady = true
	f.members[conv] = []spaces.Member{
		{DID: viewer, Read: true, Write: true},
		{DID: peer, Read: true, Write: true},
	}
	now := mobileTestNow
	f.addRecord(personal, viewer, waffle.CollectionBookmark, "bm1", waffle.BookmarkRecord{
		Type: waffle.CollectionBookmark, Space: conv, JoinedAt: now.Add(-time.Hour).Format(time.RFC3339Nano),
	})
	f.addRecord(conv, viewer, waffle.CollectionSettings, "self", waffle.SettingsRecord{
		Type: waffle.CollectionSettings, Title: "Crew", Days: []int{int(now.Weekday())},
		UpdatedAt: now.Add(-time.Hour).Format(time.RFC3339Nano),
	})
	peerKey, err := groupkeys.GenerateKeyPair(now)
	if err != nil {
		t.Fatal(err)
	}
	f.addRecord(conv, peer, waffle.CollectionMemberKey, "self", waffle.MemberKeyRecord{
		Type: waffle.CollectionMemberKey,
		Keys: []waffle.PublicKeyEntry{{
			KeyID: peerKey.KeyID, Algorithm: peerKey.Algorithm, PublicKey: peerKey.PublicKey(),
			CreatedAt: now.Format(time.RFC3339Nano),
		}},
	})

	session := &Session{
		DID:           viewer,
		PDSURL:        srv.URL,
		Issuer:        srv.URL,
		ClientID:      "https://ios.waffle.app/oauth/client-metadata.json",
		Scope:         "atproto transition:generic",
		AccessToken:   "access",
		RefreshToken:  "refresh",
		ExpiresAtUnix: mobileTestNow.Add(time.Hour).Unix(),
	}
	listener := &syncRecordingListener{}
	client := newSyncWaffleClient(t, srv, session, newPlatformSigner(t), listener)
	defer client.Close()
	keyring, err := GenerateKeyring()
	if err != nil {
		t.Fatal(err)
	}
	client.AttachKeyring(keyring)
	if err := client.Sync(); err != nil {
		t.Fatalf("initial Sync: %v", err)
	}
	if client.Conversations().Len() != 1 {
		t.Fatalf("initial Sync did not cache the conversation")
	}

	staging := t.TempDir()
	initPlain := []byte("ftyp+moov-init-data")
	seg0 := []byte("moof+mdat-segment-0")
	seg1 := []byte("moof+mdat-segment-1")
	writeFile := func(name string, data []byte) {
		if err := os.WriteFile(filepath.Join(staging, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeFile("init.mp4", initPlain)
	writeFile("durations.json", []byte("[6000,4000]"))
	writeFile("seg-0.m4s", seg0)
	writeFile("seg-1.m4s", seg1)
	metadataJSON := []byte(`{"v":1,"language":"en","transcript":[{"startMs":0,"endMs":1500,"text":"hello there"}]}`)

	w, err := client.PublishEncryptedMedia(conv, staging, 720, 1280, metadataJSON)
	if err != nil {
		t.Fatalf("PublishEncryptedMedia: %v", err)
	}
	if w == nil || w.ConversationID != conv || w.AuthorDID != viewer || w.MediaKind != waffle.MediaKindEncrypted {
		t.Fatalf("published waffle = %+v", w)
	}
	if w.DurationMs != 10000 || w.AspectWidth != 720 || w.AspectHeight != 1280 {
		t.Fatalf("published metadata = %+v", w)
	}
	if w.CreatedAtMs == 0 {
		t.Fatal("published waffle has zero CreatedAtMs")
	}
	if !w.Seen {
		t.Fatal("published waffle should be marked seen locally")
	}
	if cached := client.Waffle(w.ID); cached == nil || cached.ID != w.ID || cached.MediaKind != waffle.MediaKindEncrypted || !cached.Seen {
		t.Fatalf("cache did not store published waffle: %+v", cached)
	}
	_, data := listener.snapshot()
	if len(data) < 2 || data[len(data)-1] != conv {
		t.Fatalf("DataChanged = %v, want final scope %q", data, conv)
	}

	videoRecs := f.recordsCopy(conv, viewer, waffle.CollectionVideo)
	if len(videoRecs) != 1 {
		t.Fatalf("video records = %+v", videoRecs)
	}
	rkey := videoRecs[0].RKey
	var rec waffle.VideoRecord
	if err := json.Unmarshal(videoRecs[0].Value, &rec); err != nil {
		t.Fatal(err)
	}
	if err := rec.Validate(); err != nil {
		t.Fatalf("published record Validate: %v", err)
	}
	if rec.Media.Key == nil || rec.Media.Key.Kind != waffle.MediaKeyKindRecipientEnvelope {
		t.Fatalf("published record key = %+v", rec.Media.Key)
	}
	uploads := f.uploadsCopy()
	if len(uploads) != 5 || f.uploaded != 5 {
		t.Fatalf("uploads = %d unique %d, want init+2 segments+metadata+envelope", len(uploads), f.uploaded)
	}
	envBytes := uploads[rec.Media.Key.Envelope.Ref.Link]
	if len(envBytes) == 0 {
		t.Fatal("envelope blob was not uploaded")
	}
	cek, err := keyring.UnwrapVideoKey(conv, viewer, rkey, viewer, envBytes)
	if err != nil {
		t.Fatalf("viewer keyring could not unwrap CEK: %v", err)
	}
	if got, err := rec.OpenPart(cek, -1, uploads[rec.Media.Init.Ref.Link]); err != nil || !bytes.Equal(got, initPlain) {
		t.Fatalf("OpenPart init = %q, err=%v", got, err)
	}
	if got, err := rec.OpenPart(cek, 1, uploads[rec.Media.Segments[1].Blob.Ref.Link]); err != nil || !bytes.Equal(got, seg1) {
		t.Fatalf("OpenPart segment 1 = %q, err=%v", got, err)
	}
	peerCek, err := groupkeys.UnwrapCEK(groupkeys.WrapContext{SpaceURI: conv, AuthorDID: viewer, RKey: rkey},
		peer, []*groupkeys.KeyPair{peerKey}, envBytes)
	if err != nil || !bytes.Equal(peerCek, cek) {
		t.Fatalf("peer could not unwrap CEK: err=%v", err)
	}
	gotMeta, err := rec.OpenMetadata(cek, uploads[rec.Media.Metadata.Ref.Link])
	if err != nil || gotMeta.FormatReplySnippet(500) != `0:00 re:"hello there"` {
		t.Fatalf("metadata = %+v err=%v", gotMeta, err)
	}
}

func TestReadStagingMediaRejectsSymlinksAndOversizedFiles(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "init.mp4")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "durations.json"), []byte(`[1000]`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "seg-0.m4s"), []byte("seg"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := readStagingMedia(dir); err == nil {
		t.Fatal("readStagingMedia accepted symlinked init.mp4")
	}

	// Oversized init.mp4 is rejected without reading unbounded memory.
	bigDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(bigDir, "init.mp4"), make([]byte, maxStagedInitBytes+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bigDir, "durations.json"), []byte(`[1000]`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bigDir, "seg-0.m4s"), []byte("seg"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := readStagingMedia(bigDir); err == nil {
		t.Fatal("readStagingMedia accepted oversized init.mp4")
	}
}

var _ = context.Background
var _ = oauth.ErrReauthRequired

func TestStartDirectAcceptWithdrawAndLeaveLifecycle(t *testing.T) {
	f, srv := newSyncTestPDS(t)
	owner := f.registerDID("viewer")
	peer := f.registerDID("peer")
	third := f.registerDID("third")
	dmConv := "at://" + owner + "/space/" + waffle.SpaceType + "/3k7xdm7654321"
	f.conversationURI = dmConv
	f.personalURI = waffle.PersonalSpaceURI(owner)
	f.personalReady = false
	f.members[dmConv] = []spaces.Member{{DID: owner, Read: true, Write: true}, {DID: peer, Read: true, Write: true}}

	ownerSession := &Session{
		DID: owner, PDSURL: srv.URL, Issuer: srv.URL,
		ClientID: "https://ios.waffle.app/oauth/client-metadata.json", Scope: "atproto transition:generic",
		AccessToken: "access", RefreshToken: "refresh", ExpiresAtUnix: mobileTestNow.Add(time.Hour).Unix(),
	}
	ownerListener := &syncRecordingListener{}
	ownerClient := newSyncWaffleClient(t, srv, ownerSession, newPlatformSigner(t), ownerListener)
	defer ownerClient.Close()

	// StartDirect creates a 1:1, updates local cache, and notifies listener.
	dm, err := ownerClient.StartDirect(peer)
	if err != nil {
		t.Fatalf("StartDirect: %v", err)
	}
	if dm == nil || dm.ID != dmConv || dm.Kind != string(waffle.KindDirect) || dm.OwnerDID != owner {
		t.Fatalf("StartDirect = %+v", dm)
	}
	if dm.Members.Len() != 1 || dm.Members.Get(0).DID != peer {
		t.Fatalf("StartDirect members = %d", dm.Members.Len())
	}
	_, scopes := ownerListener.snapshot()
	if len(scopes) == 0 || scopes[len(scopes)-1] != dmConv {
		t.Fatalf("owner DataChanged = %v, want %q", scopes, dmConv)
	}

	// Second StartDirect reuses the existing 1:1 (DirectPairKey deduplication).
	createSpaceBefore := 0
	for _, req := range f.requestsCopy() {
		if req.Path == "/xrpc/com.atproto.simplespace.createSpace" {
			createSpaceBefore++
		}
	}
	dmAgain, err := ownerClient.StartDirect(peer)
	if err != nil {
		t.Fatalf("StartDirect second: %v", err)
	}
	if dmAgain.ID != dmConv {
		t.Fatalf("StartDirect second ID = %q, want %q", dmAgain.ID, dmConv)
	}
	createSpaceAfter := 0
	for _, req := range f.requestsCopy() {
		if req.Path == "/xrpc/com.atproto.simplespace.createSpace" {
			createSpaceAfter++
		}
	}
	if createSpaceAfter != createSpaceBefore {
		t.Fatalf("StartDirect created a duplicate space (%d -> %d)", createSpaceBefore, createSpaceAfter)
	}

	// 1:1 permission enforcement: Rename, Invite, and Remove are rejected; Withdraw is allowed.
	if err := ownerClient.Rename(dmConv, "Cannot name DM"); !IsPermissionDenied(err) {
		t.Fatalf("1:1 Rename err = %v, want IsPermissionDenied", err)
	}
	if err := ownerClient.Invite(dmConv, third); !IsPermissionDenied(err) {
		t.Fatalf("1:1 Invite err = %v, want IsPermissionDenied", err)
	}
	if err := ownerClient.Remove(dmConv, peer); !IsPermissionDenied(err) {
		t.Fatalf("1:1 Remove err = %v, want IsPermissionDenied", err)
	}

	// Peer accepts the 1:1 invitation and sees it in cache immediately.
	f.personalURI = waffle.PersonalSpaceURI(peer)
	f.personalReady = false
	peerSession := &Session{
		DID: peer, PDSURL: srv.URL, Issuer: srv.URL,
		ClientID: "https://ios.waffle.app/oauth/client-metadata.json", Scope: "atproto transition:generic",
		AccessToken: "access-peer", RefreshToken: "refresh-peer", ExpiresAtUnix: mobileTestNow.Add(time.Hour).Unix(),
	}
	peerListener := &syncRecordingListener{}
	peerClient := newSyncWaffleClient(t, srv, peerSession, newPlatformSigner(t), peerListener)
	defer peerClient.Close()

	accepted, err := peerClient.Accept(dmConv)
	if err != nil {
		t.Fatalf("peer Accept: %v", err)
	}
	if accepted == nil || accepted.ID != dmConv || accepted.Kind != string(waffle.KindDirect) || accepted.OwnerDID != owner {
		t.Fatalf("peer Accept = %+v", accepted)
	}
	if peerClient.Conversations().Len() != 1 {
		t.Fatalf("peer cached conversations = %d, want 1", peerClient.Conversations().Len())
	}

	// Peer calling Leave clears local cache and leaves an archived durable 1:1
	// tombstone so StartDirect cannot create a duplicate pair space.
	if err := peerClient.Leave(dmConv); err != nil {
		t.Fatalf("peer Leave: %v", err)
	}
	if peerClient.Conversations().Len() != 0 {
		t.Fatalf("peer cached conversations after Leave = %d, want 0", peerClient.Conversations().Len())
	}
	if recs := f.recordsCopy(waffle.PersonalSpaceURI(peer), peer, waffle.CollectionBookmark); len(recs) != 1 {
		t.Fatalf("peer bookmarks after Leave = %+v, want 1 archived tombstone", recs)
	} else {
		var tombstone waffle.BookmarkRecord
		if err := json.Unmarshal(recs[0].Value, &tombstone); err != nil {
			t.Fatal(err)
		}
		if !tombstone.Archived || tombstone.Kind != waffle.KindDirect || tombstone.PeerDID != owner {
			t.Fatalf("peer leave tombstone = %+v", tombstone)
		}
	}
	if _, err := peerClient.StartDirect(owner); !IsPermissionDenied(err) {
		t.Fatalf("peer StartDirect after Leave err = %v, want IsPermissionDenied", err)
	}

	// Owner withdraws peer's invitation from the 1:1.
	if err := ownerClient.Withdraw(dmConv, peer); err != nil {
		t.Fatalf("owner Withdraw: %v", err)
	}
	if got := ownerClient.Conversations().Get(0); got.Members.Len() != 0 {
		t.Fatalf("owner cached members after Withdraw = %d, want 0", got.Members.Len())
	}

	// Once withdrawn (PDS denies space credential), peer Accept fails without bookmarking
	// or firing DataChanged, and peer StartDirect on an existing cached 1:1 is refused.
	f.mu.Lock()
	f.forbidden[dmConv] = true
	f.mu.Unlock()
	_, peerScopesBefore := peerListener.snapshot()
	if _, err := peerClient.Accept(dmConv); err == nil {
		t.Fatal("peer Accept succeeded when space credential is forbidden")
	}
	if peerClient.Conversations().Len() != 0 {
		t.Fatalf("forbidden Accept mutated cache: %d", peerClient.Conversations().Len())
	}
	if _, peerScopesAfter := peerListener.snapshot(); len(peerScopesAfter) != len(peerScopesBefore) {
		t.Fatalf("forbidden Accept fired DataChanged: %v -> %v", peerScopesBefore, peerScopesAfter)
	}
	if recs := f.recordsCopy(waffle.PersonalSpaceURI(peer), peer, waffle.CollectionBookmark); len(recs) != 1 {
		t.Fatalf("forbidden Accept changed bookmark count: %+v", recs)
	} else {
		var bm waffle.BookmarkRecord
		if err := json.Unmarshal(recs[0].Value, &bm); err != nil {
			t.Fatal(err)
		}
		if !bm.Archived || bm.Kind != waffle.KindDirect {
			t.Fatalf("forbidden Accept mutated tombstone: %+v", bm)
		}
	}

	// Seed peer's cache with the peer-owned 1:1 to verify StartDirect refuses after withdrawal.
	f.mu.Lock()
	f.forbidden[dmConv] = false
	f.mu.Unlock()
	if _, err := peerClient.Accept(dmConv); err != nil {
		t.Fatalf("peer re-accept before withdrawal check: %v", err)
	}
	// Peer StartDirect while access is valid returns the existing 1:1.
	gotExisting, err := peerClient.StartDirect(owner)
	if err != nil || gotExisting.ID != dmConv {
		t.Fatalf("peer StartDirect while active = %+v, %v", gotExisting, err)
	}
	// Now revoke access on PDS: peer StartDirect must be refused with IsPermissionDenied.
	f.mu.Lock()
	f.forbidden[dmConv] = true
	f.mu.Unlock()
	if _, err := peerClient.StartDirect(owner); !IsPermissionDenied(err) {
		t.Fatalf("peer StartDirect after withdrawal err = %v, want IsPermissionDenied", err)
	}
}

func TestStartDirectRefreshesExpiredSessionAndNotifiesListener(t *testing.T) {
	f, srv := newSyncTestPDS(t)
	owner := f.registerDID("viewer")
	peer := f.registerDID("peer")
	dmConv := "at://" + owner + "/space/" + waffle.SpaceType + "/3k7xdmrefresh"
	f.conversationURI = dmConv
	f.personalURI = waffle.PersonalSpaceURI(owner)
	f.personalReady = true

	session := &Session{
		DID: owner, PDSURL: srv.URL, Issuer: srv.URL,
		ClientID: "https://ios.waffle.app/oauth/client-metadata.json", Scope: "atproto transition:generic",
		AccessToken: "access-old", RefreshToken: "refresh-old",
		ExpiresAtUnix: mobileTestNow.Add(10 * time.Second).Unix(),
	}
	listener := &syncRecordingListener{}
	client := newSyncWaffleClient(t, srv, session, newPlatformSigner(t), listener)
	defer client.Close()

	dm, err := client.StartDirect(peer)
	if err != nil {
		t.Fatalf("StartDirect with near-expiry session: %v", err)
	}
	if dm == nil || dm.ID != dmConv {
		t.Fatalf("StartDirect = %+v", dm)
	}
	sessions, scopes := listener.snapshot()
	if len(sessions) != 1 || sessions[0].AccessToken != "access-new" {
		t.Fatalf("SessionChanged = %+v, want 1 refreshed session", sessions)
	}
	if len(scopes) != 1 || scopes[0] != dmConv {
		t.Fatalf("DataChanged = %v, want [%s]", scopes, dmConv)
	}
}

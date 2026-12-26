package waffle

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"tangled.org/agbocsardi.com/sippy/core/atproto/groups"
	"tangled.org/agbocsardi.com/sippy/core/atproto/spaces"
	"tangled.org/agbocsardi.com/sippy/core/blob"
	"tangled.org/agbocsardi.com/sippy/core/groupkeys"
)

// statefulTestServer simulates a real ATProto PDS + atgrp group host:
// - createSpace generates unique TIDs and records ownership
// - putMember / removeMember mutate live space membership
// - getSpaceCredential enforces membership (returns 403 for non-members)
// - atgrp endpoints track group membership, roles, and spaces
// - failure injection hooks allow testing partial failures and retries
type statefulTestServer struct {
	t *testing.T

	mu                  sync.Mutex
	spaceSeq            int
	groupSeq            int
	records             map[string][]spaces.Record
	publicRecords       map[string]json.RawMessage
	blobs               map[string][]byte
	members             map[string]map[string]spaces.Member // space -> did -> member
	spaceDeleted        map[string]bool
	personalSpaces      map[string]bool
	atgrpRoles          map[string]map[string][]string // groupDID -> userDID -> roles
	atgrpSpaces         map[string][]string            // groupDID -> space URIs
	createSpaceCount    int
	deleteSpaceCount    int
	failListMembers     bool
	failDeleteReadOnce  bool
	failPutBookmark     bool
	failListBookmarks   bool
	bookmarkListCount   int
	failBookmarkListOn  int
	failPublicRecord    map[string]bool
	createSpaceAtURI    bool
	getGroupForbidden   bool
	getGroup500         bool
	getGroupCalls       int
	getGroupStatus      int
	getGroupErrorName   string
	groupNotFoundName   string
	denySpaceCredential map[string]bool
	atgrpCreateSpaceAlt bool
	beforePutReadState  func()
}

func newStatefulTestServer(t *testing.T) (*statefulTestServer, *httptest.Server) {
	t.Helper()
	s := &statefulTestServer{
		t:                   t,
		records:             make(map[string][]spaces.Record),
		publicRecords:       make(map[string]json.RawMessage),
		blobs:               make(map[string][]byte),
		members:             make(map[string]map[string]spaces.Member),
		spaceDeleted:        make(map[string]bool),
		personalSpaces:      make(map[string]bool),
		atgrpRoles:          make(map[string]map[string][]string),
		atgrpSpaces:         make(map[string][]string),
		failPublicRecord:    make(map[string]bool),
		denySpaceCredential: make(map[string]bool),
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(s.serveHTTP))
	t.Cleanup(srv.Close)
	return s, srv
}

func (s *statefulTestServer) tokenDID(r *http.Request) string {
	auth := r.Header.Get("Authorization")
	for _, prefix := range []string{"Bearer ", "DPoP "} {
		if strings.HasPrefix(auth, prefix) {
			tok := strings.TrimPrefix(auth, prefix)
			if strings.HasPrefix(tok, "tok:") {
				return strings.TrimPrefix(tok, "tok:")
			}
			if strings.HasPrefix(tok, "svc:") {
				return strings.TrimPrefix(tok, "svc:")
			}
			if strings.HasPrefix(tok, "grp:") {
				return strings.TrimPrefix(tok, "grp:")
			}
		}
	}
	return ""
}

func (s *statefulTestServer) account(did string, srv *httptest.Server) spaces.Account {
	return spaces.Account{DID: did, PDS: srv.URL, AccessJWT: "tok:" + did}
}

func (s *statefulTestServer) putRecord(space, repo, collection, rkey string, val json.RawMessage) {
	key := recKey(space, repo, collection)
	list := s.records[key]
	for i := range list {
		if list[i].RKey == rkey {
			list[i].Value = append(json.RawMessage(nil), val...)
			s.records[key] = list
			return
		}
	}
	s.records[key] = append(list, spaces.Record{
		Collection: collection, RKey: rkey, CID: "cid-" + rkey, Value: append(json.RawMessage(nil), val...),
	})
}

func (s *statefulTestServer) serveHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, 8<<20))
	write := func(status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}

	switch r.URL.Path {
	case "/xrpc/com.atproto.server.describeServer":
		write(http.StatusOK, map[string]any{
			"did":                  "did:web:groups.example",
			"availableUserDomains": []string{".groups.example"},
		})
	case "/xrpc/com.atproto.server.getServiceAuth":
		did := s.tokenDID(r)
		write(http.StatusOK, map[string]any{"token": "svc:" + did})
	case "/xrpc/org.atgrp.internal.getGroupAuth":
		var req struct {
			Group string `json:"group"`
			Space string `json:"space"`
		}
		_ = json.Unmarshal(body, &req)
		write(http.StatusOK, map[string]any{"accessJwt": "grp:" + req.Group})
	case "/oauth/revoke":
		write(http.StatusOK, map[string]any{})
	case "/xrpc/org.atgrp.internal.createGroup":
		creator := s.tokenDID(r)
		s.mu.Lock()
		s.groupSeq++
		gid := fmt.Sprintf("did:plc:grp%d", s.groupSeq)
		s.atgrpRoles[gid] = map[string][]string{creator: {"owner", "member"}}
		membersSpace := "at://" + gid + "/space/" + atgrpMembersSpaceType + "/self"
		s.putRecord(membersSpace, gid, atgrpMembershipCollection, creator, json.RawMessage(`{"$type":"org.atgrp.membership","roles":["owner"]}`))
		s.mu.Unlock()
		write(http.StatusOK, map[string]any{
			"did":     gid,
			"members": membersSpace,
			"meta":    "at://" + gid + "/space/org.atgrp.meta/self",
		})
	case "/xrpc/org.atgrp.internal.getGroup":
		caller := s.tokenDID(r)
		gid := r.URL.Query().Get("group")
		s.mu.Lock()
		s.getGroupCalls++
		forcedStatus := s.getGroupStatus
		forcedErrName := s.getGroupErrorName
		forbidden := s.getGroupForbidden
		fail500 := s.getGroup500
		notFoundName := s.groupNotFoundName
		rolesByUser, ok := s.atgrpRoles[gid]
		var viewerRoles []string
		if ok {
			viewerRoles = append([]string(nil), rolesByUser[caller]...)
		}
		sp := append([]string(nil), s.atgrpSpaces[gid]...)
		s.mu.Unlock()
		if forcedStatus != 0 {
			body := map[string]any{}
			if forcedErrName != "" {
				body["error"] = forcedErrName
			}
			write(forcedStatus, body)
			return
		}
		if forbidden {
			write(http.StatusForbidden, map[string]any{"error": "Forbidden"})
			return
		}
		if fail500 {
			write(http.StatusInternalServerError, map[string]any{"error": "InternalServerError"})
			return
		}
		if !ok {
			if notFoundName == "" {
				notFoundName = "GroupNotFound"
			}
			write(http.StatusNotFound, map[string]any{"error": notFoundName})
			return
		}
		write(http.StatusOK, map[string]any{
			"did":         gid,
			"handle":      "wfgroup.groups.example",
			"displayName": "Group",
			"memberCount": len(rolesByUser),
			"viewerRoles": viewerRoles,
			"spaces":      sp,
		})
	case "/xrpc/org.atgrp.leaveGroup":
		caller := s.tokenDID(r)
		var req struct {
			Group string `json:"group"`
		}
		_ = json.Unmarshal(body, &req)
		s.mu.Lock()
		if rolesByUser, ok := s.atgrpRoles[req.Group]; ok {
			delete(rolesByUser, caller)
		}
		membersSpace := "at://" + req.Group + "/space/" + atgrpMembersSpaceType + "/self"
		key := recKey(membersSpace, req.Group, atgrpMembershipCollection)
		var kept []spaces.Record
		for _, rec := range s.records[key] {
			if rec.RKey != caller {
				kept = append(kept, rec)
			}
		}
		s.records[key] = kept
		s.mu.Unlock()
		write(http.StatusOK, map[string]any{})
	case "/xrpc/com.atproto.simplespace.createSpace":
		owner := s.tokenDID(r)
		s.mu.Lock()
		s.spaceSeq++
		s.createSpaceCount++
		key := fmt.Sprintf("3k7xseq%06d", s.spaceSeq)
		uri := "at://" + owner + "/space/" + SpaceType + "/" + key
		s.members[uri] = map[string]spaces.Member{owner: {DID: owner, Read: true, Write: true}}
		alt := "at://" + owner + "/space/" + SpaceType + "/" + key
		atForm := s.createSpaceAtURI
		s.mu.Unlock()
		if atForm {
			write(http.StatusOK, map[string]any{"uri": alt})
			return
		}
		write(http.StatusOK, map[string]any{"uri": uri})
	case "/xrpc/com.atproto.space.createSpace":
		caller := s.tokenDID(r)
		var req struct {
			SpaceType string `json:"spaceType"`
			SKey      string `json:"skey"`
		}
		_ = json.Unmarshal(body, &req)
		uri := "at://" + caller + "/space/" + req.SpaceType + "/" + req.SKey
		s.mu.Lock()
		if req.SpaceType == SpaceTypePersonal {
			s.personalSpaces[caller] = true
		} else {
			s.atgrpSpaces[caller] = append(s.atgrpSpaces[caller], uri)
		}
		altForm := s.atgrpCreateSpaceAlt && req.SpaceType == SpaceType
		s.mu.Unlock()
		if altForm {
			write(http.StatusOK, map[string]any{
				"space": "at://" + caller + "/space/" + req.SpaceType + "/" + req.SKey,
				"uri":   "at://" + caller + "/space/" + req.SpaceType + "/" + req.SKey,
			})
			return
		}
		write(http.StatusOK, map[string]any{"space": uri, "uri": uri})
	case "/xrpc/com.atproto.simplespace.deleteSpace", "/xrpc/com.atproto.space.deleteSpace":
		var req struct {
			Space string `json:"space"`
		}
		_ = json.Unmarshal(body, &req)
		s.mu.Lock()
		s.deleteSpaceCount++
		s.spaceDeleted[req.Space] = true
		delete(s.members, req.Space)
		s.mu.Unlock()
		write(http.StatusOK, map[string]any{})
	case "/xrpc/com.atproto.simplespace.putMember":
		var req struct {
			Space string `json:"space"`
			DID   string `json:"did"`
			Read  bool   `json:"read"`
			Write bool   `json:"write"`
		}
		_ = json.Unmarshal(body, &req)
		s.mu.Lock()
		if s.members[req.Space] == nil {
			s.members[req.Space] = make(map[string]spaces.Member)
		}
		s.members[req.Space][req.DID] = spaces.Member{DID: req.DID, Read: req.Read, Write: req.Write}
		s.mu.Unlock()
		write(http.StatusOK, map[string]any{})
	case "/xrpc/com.atproto.simplespace.removeMember":
		var req struct {
			Space string `json:"space"`
			DID   string `json:"did"`
		}
		_ = json.Unmarshal(body, &req)
		s.mu.Lock()
		delete(s.members[req.Space], req.DID)
		s.mu.Unlock()
		write(http.StatusOK, map[string]any{})
	case "/xrpc/com.atproto.simplespace.listMembers":
		space := r.URL.Query().Get("space")
		s.mu.Lock()
		fail := s.failListMembers
		mset := s.members[space]
		list := make([]spaces.Member, 0, len(mset))
		for _, m := range mset {
			list = append(list, m)
		}
		s.mu.Unlock()
		if fail {
			write(http.StatusInternalServerError, map[string]any{"error": "InternalServerError"})
			return
		}
		write(http.StatusOK, map[string]any{"members": list})
	case "/xrpc/com.atproto.space.getDelegationToken":
		did := s.tokenDID(r)
		write(http.StatusOK, map[string]any{"token": "del:" + did})
	case "/xrpc/com.atproto.space.getSpaceCredential":
		auth := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		caller := strings.TrimPrefix(auth, "del:")
		var req struct {
			Space string `json:"space"`
		}
		_ = json.Unmarshal(body, &req)
		s.mu.Lock()
		denied := s.denySpaceCredential[req.Space]
		deleted := s.spaceDeleted[req.Space]
		if denied {
			s.mu.Unlock()
			write(http.StatusForbidden, map[string]any{"error": "Forbidden"})
			return
		}
		if deleted {
			s.mu.Unlock()
			write(http.StatusNotFound, map[string]any{"error": "SpaceNotFound"})
			return
		}
		// Personal space check.
		if strings.Contains(req.Space, "/"+SpaceTypePersonal+"/") {
			owner := strings.Split(strings.TrimPrefix(req.Space, "at://"), "/")[0]
			ready := s.personalSpaces[owner] && caller == owner
			s.mu.Unlock()
			if !ready {
				write(http.StatusNotFound, map[string]any{"error": "SpaceNotFound"})
				return
			}
			write(http.StatusOK, map[string]any{"credential": "cred:" + caller})
			return
		}
		// atgrp space check (conversation or members space).
		owner := strings.Split(strings.TrimPrefix(req.Space, "at://"), "/")[0]
		if rolesByUser, isGroup := s.atgrpRoles[owner]; isGroup {
			_, allowed := rolesByUser[caller]
			s.mu.Unlock()
			if !allowed {
				write(http.StatusForbidden, map[string]any{"error": "Forbidden"})
				return
			}
			write(http.StatusOK, map[string]any{"credential": "cred:" + caller})
			return
		}
		// simplespace check: owner or listed member with Read==true.
		mset := s.members[req.Space]
		member, has := mset[caller]
		allowed := caller == owner || (has && member.Read)
		s.mu.Unlock()
		if !allowed {
			write(http.StatusForbidden, map[string]any{"error": "Forbidden"})
			return
		}
		write(http.StatusOK, map[string]any{"credential": "cred:" + caller})
	case "/xrpc/com.atproto.repo.uploadBlob":
		caller := s.tokenDID(r)
		cid, cerr := blob.CIDForRaw(strings.NewReader(string(body)))
		if cerr != nil {
			write(http.StatusInternalServerError, map[string]any{"error": "InternalServerError"})
			return
		}
		s.mu.Lock()
		s.blobs[caller+"\n"+cid] = append([]byte(nil), body...)
		s.mu.Unlock()
		write(http.StatusOK, map[string]any{"blob": map[string]any{
			"$type":    "blob",
			"ref":      map[string]any{"$link": cid},
			"mimeType": r.Header.Get("Content-Type"),
			"size":     len(body),
		}})
	case "/xrpc/com.atproto.space.createRecord":
		var req struct {
			Space      string          `json:"space"`
			Repo       string          `json:"repo"`
			Collection string          `json:"collection"`
			RKey       string          `json:"rkey"`
			Record     json.RawMessage `json:"record"`
		}
		_ = json.Unmarshal(body, &req)
		s.mu.Lock()
		s.putRecord(req.Space, req.Repo, req.Collection, req.RKey, req.Record)
		s.mu.Unlock()
		write(http.StatusOK, map[string]any{
			"uri": "at://" + req.Space + "/space/" + req.Repo + "/" + req.Collection + "/" + req.RKey,
			"cid": "cid-" + req.RKey,
		})
	case "/xrpc/com.atproto.space.getBlob":
		q := r.URL.Query()
		s.mu.Lock()
		data, ok := s.blobs[q.Get("repo")+"\n"+q.Get("cid")]
		s.mu.Unlock()
		if !ok {
			write(http.StatusNotFound, map[string]any{"error": "BlobNotFound"})
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	case "/xrpc/com.atproto.space.putRecord":
		var req struct {
			Space      string          `json:"space"`
			Repo       string          `json:"repo"`
			Collection string          `json:"collection"`
			RKey       string          `json:"rkey"`
			Record     json.RawMessage `json:"record"`
		}
		_ = json.Unmarshal(body, &req)
		s.mu.Lock()
		hook := s.beforePutReadState
		s.mu.Unlock()
		if req.Collection == CollectionReadState && hook != nil {
			hook()
		}
		s.mu.Lock()
		if req.Collection == CollectionBookmark && s.failPutBookmark {
			s.mu.Unlock()
			write(http.StatusInternalServerError, map[string]any{"error": "BookmarkWriteFailed"})
			return
		}
		s.putRecord(req.Space, req.Repo, req.Collection, req.RKey, req.Record)
		if req.Collection == atgrpMembershipCollection {
			if s.atgrpRoles[req.Repo] == nil {
				s.atgrpRoles[req.Repo] = make(map[string][]string)
			}
			s.atgrpRoles[req.Repo][req.RKey] = []string{"member"}
		}
		s.mu.Unlock()
		write(http.StatusOK, map[string]any{"uri": "at://" + req.Repo + "/space/" + req.RKey, "cid": "cid-" + req.RKey})
	case "/xrpc/com.atproto.space.deleteRecord":
		var req struct {
			Space      string `json:"space"`
			Repo       string `json:"repo"`
			Collection string `json:"collection"`
			RKey       string `json:"rkey"`
		}
		_ = json.Unmarshal(body, &req)
		s.mu.Lock()
		if req.Collection == CollectionReadState && s.failDeleteReadOnce {
			s.failDeleteReadOnce = false
			s.mu.Unlock()
			write(http.StatusInternalServerError, map[string]any{"error": "ReadStateDeleteFailed"})
			return
		}
		key := recKey(req.Space, req.Repo, req.Collection)
		var kept []spaces.Record
		for _, rec := range s.records[key] {
			if rec.RKey != req.RKey {
				kept = append(kept, rec)
			}
		}
		s.records[key] = kept
		if req.Collection == atgrpMembershipCollection {
			delete(s.atgrpRoles[req.Repo], req.RKey)
		}
		s.mu.Unlock()
		write(http.StatusOK, map[string]any{})
	case "/xrpc/com.atproto.space.listRecords":
		q := r.URL.Query()
		s.mu.Lock()
		failBookmarks := false
		if q.Get("collection") == CollectionBookmark {
			s.bookmarkListCount++
			failBookmarks = s.failListBookmarks || (s.failBookmarkListOn > 0 && s.bookmarkListCount == s.failBookmarkListOn)
		}
		recs := append([]spaces.Record(nil), s.records[recKey(q.Get("space"), q.Get("repo"), q.Get("collection"))]...)
		s.mu.Unlock()
		if failBookmarks {
			write(http.StatusInternalServerError, map[string]any{"error": "InternalServerError"})
			return
		}
		out := make([]map[string]any, 0, len(recs))
		for _, rec := range recs {
			out = append(out, map[string]any{
				"uri": "at://" + q.Get("repo") + "/space/" + rec.RKey, "cid": rec.CID,
				"collection": rec.Collection, "rkey": rec.RKey, "value": rec.Value,
			})
		}
		write(http.StatusOK, map[string]any{"records": out})
	case "/xrpc/com.atproto.space.getRecord":
		q := r.URL.Query()
		s.mu.Lock()
		recs := append([]spaces.Record(nil), s.records[recKey(q.Get("space"), q.Get("repo"), q.Get("collection"))]...)
		s.mu.Unlock()
		for _, rec := range recs {
			if rec.RKey == q.Get("rkey") {
				write(http.StatusOK, map[string]any{"uri": "at://" + q.Get("repo") + "/space/" + rec.RKey, "cid": rec.CID, "value": rec.Value})
				return
			}
		}
		write(http.StatusNotFound, map[string]any{"error": "RecordNotFound"})
	case "/xrpc/com.atproto.repo.putRecord":
		var req struct {
			Repo       string          `json:"repo"`
			Collection string          `json:"collection"`
			RKey       string          `json:"rkey"`
			Record     json.RawMessage `json:"record"`
		}
		_ = json.Unmarshal(body, &req)
		s.mu.Lock()
		s.publicRecords[req.Repo+"\n"+req.Collection+"\n"+req.RKey] = append(json.RawMessage(nil), req.Record...)
		s.mu.Unlock()
		write(http.StatusOK, map[string]any{"uri": "at://" + req.Repo + "/" + req.Collection + "/" + req.RKey, "cid": "cid-pub"})
	case "/xrpc/com.atproto.repo.getRecord":
		q := r.URL.Query()
		s.mu.Lock()
		failPublic := s.failPublicRecord[q.Get("repo")+"\n"+q.Get("collection")]
		raw, ok := s.publicRecords[q.Get("repo")+"\n"+q.Get("collection")+"\n"+q.Get("rkey")]
		s.mu.Unlock()
		if failPublic {
			write(http.StatusInternalServerError, map[string]any{"error": "InternalServerError"})
			return
		}
		if !ok {
			write(http.StatusNotFound, map[string]any{"error": "RecordNotFound"})
			return
		}
		write(http.StatusOK, map[string]any{"uri": "at://" + q.Get("repo") + "/" + q.Get("collection") + "/" + q.Get("rkey"), "cid": "cid-pub", "value": raw})
	default:
		s.t.Errorf("unexpected stateful test server request: %s %s", r.Method, r.URL.Path)
		write(http.StatusNotFound, map[string]any{"error": "NotFound"})
	}
}

// Finding 1: Real atgrp group authority (create, invite, accept multi-member,
// rename, remove, leave with real revocation).
func TestAtgrpGroupLifecycleAndRealRevocation(t *testing.T) {
	s, srv := newStatefulTestServer(t)
	ctx := context.Background()
	const alice, bob, carol = "did:plc:alice", "did:plc:bob", "did:plc:carol"

	pds := testPDSClient(srv)
	grpClient := &groups.Client{HTTP: srv.Client(), Spaces: pds, Host: srv.URL}
	engine := NewSyncEngine(pds, grpClient, testSpaceSigner(t))

	space, err := engine.CreateConversationSpace(ctx, s.account(alice, srv), "Weekend Crew", []int{3})
	if err != nil {
		t.Fatalf("CreateConversationSpace (atgrp): %v", err)
	}
	ownerDID, _, ok := ParseConversationSpace(space)
	if !ok || ownerDID == alice {
		t.Fatalf("atgrp space %q should be owned by group DID, not creator %s", space, alice)
	}

	// Owner admits Bob and Carol via atgrp AdmitMember.
	if err := engine.InviteMember(ctx, s.account(alice, srv), space, bob); err != nil {
		t.Fatalf("atgrp InviteMember bob: %v", err)
	}
	if err := engine.InviteMember(ctx, s.account(alice, srv), space, carol); err != nil {
		t.Fatalf("atgrp InviteMember carol: %v", err)
	}
	// Non-owner Bob cannot rename or invite.
	if _, err := engine.RenameConversation(ctx, s.account(bob, srv), space, "Hijack", nil); !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("non-owner atgrp Rename err = %v, want ErrPermissionDenied", err)
	}
	if err := engine.InviteMember(ctx, s.account(bob, srv), space, "did:plc:dave"); !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("non-owner atgrp Invite err = %v, want ErrPermissionDenied", err)
	}
	// Owner Alice CAN rename on atgrp-owned space!
	if got, err := engine.RenameConversation(ctx, s.account(alice, srv), space, "Sunday Crew", nil); err != nil || got.Title != "Sunday Crew" {
		t.Fatalf("owner atgrp Rename = %+v, %v", got, err)
	}

	// Finding 5: Non-owner Bob accepts and discovers ALL 3 members from org.atgrp.members!
	joined, err := engine.AcceptInvitation(ctx, s.account(bob, srv), space)
	if err != nil {
		t.Fatalf("bob AcceptInvitation (atgrp): %v", err)
	}
	if joined.Kind != KindGroup || len(joined.MemberDIDs) != 3 {
		t.Fatalf("bob joined = %+v, want KindGroup with 3 members", joined)
	}

	// Bob leaves via atgrp LeaveGroup: real revocation prevents Bob from re-accepting!
	if err := engine.LeaveConversation(ctx, s.account(bob, srv), space, ""); err != nil {
		t.Fatalf("bob LeaveConversation (atgrp): %v", err)
	}
	if _, err := engine.AcceptInvitation(ctx, s.account(bob, srv), space); !errors.Is(err, ErrPermissionDenied) && !errors.Is(err, spaces.ErrForbidden) {
		t.Fatalf("re-accept after atgrp Leave err = %v, want denied", err)
	}

	// Owner removes Carol via atgrp EjectMember.
	if err := engine.RemoveMember(ctx, s.account(alice, srv), space, carol); err != nil {
		t.Fatalf("owner RemoveMember carol: %v", err)
	}
	// Removing an already-removed non-member fails cleanly.
	if err := engine.RemoveMember(ctx, s.account(alice, srv), space, carol); err == nil {
		t.Fatal("RemoveMember succeeded for non-member carol")
	}
}

// Finding 2: ListMembers 500 fails closed; peer writing a non-blank title into
// a 1:1 CANNOT turn it into a group; 2-member group with blank title stays group.
func TestAuthorizationFailClosedAndTamperResistance(t *testing.T) {
	s, srv := newStatefulTestServer(t)
	ctx := context.Background()
	const alice, bob, carol = "did:plc:alice", "did:plc:bob", "did:plc:carol"
	engine := NewSyncEngine(testPDSClient(srv), nil, testSpaceSigner(t))

	dm, err := engine.StartDirectSpace(ctx, s.account(alice, srv), bob, nil)
	if err != nil {
		t.Fatalf("StartDirectSpace: %v", err)
	}

	// Peer writes a non-blank title into the 1:1 space.
	if err := engine.UpdateConversationSettings(ctx, s.account(bob, srv), dm.ID, "Not A Group", []int{3}); err != nil {
		t.Fatalf("peer UpdateConversationSettings: %v", err)
	}
	// Owner still CANNOT Invite, Rename, or Remove on the 1:1!
	if err := engine.InviteMember(ctx, s.account(alice, srv), dm.ID, carol); !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("1:1 Invite after peer title tamper err = %v, want ErrPermissionDenied", err)
	}
	if _, err := engine.RenameConversation(ctx, s.account(alice, srv), dm.ID, "Renamed", nil); !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("1:1 Rename after peer title tamper err = %v, want ErrPermissionDenied", err)
	}
	if err := engine.RemoveMember(ctx, s.account(alice, srv), dm.ID, bob); !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("1:1 Remove after peer title tamper err = %v, want ErrPermissionDenied", err)
	}

	// ListMembers 500 fails closed on authorization paths.
	s.mu.Lock()
	s.failListMembers = true
	s.mu.Unlock()
	if err := engine.InviteMember(ctx, s.account(alice, srv), dm.ID, carol); err == nil {
		t.Fatal("InviteMember succeeded when ListMembers returned 500")
	}
	if err := engine.WithdrawInvitation(ctx, s.account(alice, srv), dm.ID, bob); err == nil {
		t.Fatal("WithdrawInvitation succeeded when ListMembers returned 500")
	}
	s.mu.Lock()
	s.failListMembers = false
	s.mu.Unlock()

	// A 2-member group whose settings title is cleared still remains KindGroup (explicit bookmark Kind).
	grpSpace, err := engine.CreateConversationSpace(ctx, s.account(alice, srv), "Duo", []int{3})
	if err != nil {
		t.Fatalf("CreateConversationSpace: %v", err)
	}
	if err := engine.InviteMember(ctx, s.account(alice, srv), grpSpace, bob); err != nil {
		t.Fatalf("group InviteMember: %v", err)
	}
	if err := engine.UpdateConversationSettings(ctx, s.account(bob, srv), grpSpace, "", []int{3}); err != nil {
		t.Fatalf("clear group title: %v", err)
	}
	if _, err := engine.RenameConversation(ctx, s.account(alice, srv), grpSpace, "Still Group", nil); err != nil {
		t.Fatalf("2-member blank-title group Rename failed: %v", err)
	}
}

// Findings 3 & 4: Authoritative StartDirect dedup (no local cache needed) and
// Withdraw -> Sync -> StartDirect preserves 1:1 kind & reuses the same space.
func TestWithdrawSyncAndStartDirectPreservesIdentity(t *testing.T) {
	s, srv := newStatefulTestServer(t)
	ctx := context.Background()
	const alice, bob = "did:plc:alice", "did:plc:bob"
	engine := NewSyncEngine(testPDSClient(srv), nil, testSpaceSigner(t))

	dm, err := engine.StartDirectSpace(ctx, s.account(alice, srv), bob, nil)
	if err != nil {
		t.Fatalf("StartDirectSpace: %v", err)
	}
	// Withdraw bob from the 1:1.
	if err := engine.WithdrawInvitation(ctx, s.account(alice, srv), dm.ID, bob); err != nil {
		t.Fatalf("WithdrawInvitation: %v", err)
	}
	// Sync after withdrawal: must STILL classify dm.ID as KindDirect (not KindGroup)!
	res, err := engine.Sync(ctx, s.account(alice, srv))
	if err != nil {
		t.Fatalf("Sync after withdraw: %v", err)
	}
	if len(res.Snapshot.Conversations) != 1 || res.Snapshot.Conversations[0].Kind != KindDirect {
		t.Fatalf("synced conversation after withdraw = %+v, want KindDirect", res.Snapshot.Conversations)
	}
	// StartDirect again with ZERO local cache reuses dm.ID and re-grants access!
	restarted, err := engine.StartDirectSpace(ctx, s.account(alice, srv), bob, nil)
	if err != nil {
		t.Fatalf("StartDirectSpace after withdraw: %v", err)
	}
	if restarted.ID != dm.ID {
		t.Fatalf("StartDirectSpace created duplicate %q, want reuse %q", restarted.ID, dm.ID)
	}
	if s.createSpaceCount != 1 {
		t.Fatalf("createSpaceCount = %d, want 1", s.createSpaceCount)
	}
	// Bob can now accept because Alice re-granted access.
	if _, err := engine.AcceptInvitation(ctx, s.account(bob, srv), dm.ID); err != nil {
		t.Fatalf("bob AcceptInvitation after re-invite: %v", err)
	}
}

// Findings 6, 7, 8, 11, 12: Accept preserves Muted; Leave is idempotent on
// readState delete failure and rejects non-members; CreateDirectSpace cleans up
// space on bookmark failure; strict DID validation rejects garbage.
func TestBookmarkPrefsIdempotentLeaveCleanupAndStrictValidation(t *testing.T) {
	s, srv := newStatefulTestServer(t)
	ctx := context.Background()
	const alice, bob, stranger = "did:plc:alice", "did:plc:bob", "did:plc:stranger"
	engine := NewSyncEngine(testPDSClient(srv), nil, testSpaceSigner(t))

	// Strict DID validation.
	for _, bad := range []string{"did:", "did:plc:", "did:PLC:abc", "did:plc:a/b", "did:plc:a\nb", "did:plc:ünicode"} {
		if IsValidDID(bad) {
			t.Fatalf("IsValidDID(%q) = true, want false", bad)
		}
	}

	// Finding 8: Bookmark failure during CreateDirectSpace cleans up orphan space.
	s.mu.Lock()
	s.failPutBookmark = true
	s.mu.Unlock()
	if _, err := engine.CreateDirectSpace(ctx, s.account(alice, srv), bob, nil); err == nil {
		t.Fatal("CreateDirectSpace succeeded despite bookmark write failure")
	}
	if s.deleteSpaceCount != 1 {
		t.Fatalf("deleteSpaceCount = %d, want 1 orphan cleanup", s.deleteSpaceCount)
	}
	s.mu.Lock()
	s.failPutBookmark = false
	s.mu.Unlock()

	// Normal DM creation + Bob accept + mute + archive + re-accept preserves Muted!
	dm, err := engine.StartDirectSpace(ctx, s.account(alice, srv), bob, nil)
	if err != nil {
		t.Fatalf("StartDirectSpace: %v", err)
	}
	if _, err := engine.AcceptInvitation(ctx, s.account(bob, srv), dm.ID); err != nil {
		t.Fatalf("bob AcceptInvitation: %v", err)
	}
	_, spaceKey, _ := ParseConversationSpace(dm.ID)
	bobPersonal := PersonalSpaceURI(bob)
	rawMuted, _ := json.Marshal(BookmarkRecord{
		Type: CollectionBookmark, Space: dm.ID, JoinedAt: "2026-12-20T12:00:00Z",
		Muted: true, Archived: true, Kind: KindDirect, PeerDID: alice,
	})
	s.mu.Lock()
	s.putRecord(bobPersonal, bob, CollectionBookmark, spaceKey, rawMuted)
	s.mu.Unlock()

	if _, err := engine.AcceptInvitation(ctx, s.account(bob, srv), dm.ID); err != nil {
		t.Fatalf("bob re-AcceptInvitation: %v", err)
	}
	recs := s.records[recKey(bobPersonal, bob, CollectionBookmark)]
	var gotBM BookmarkRecord
	_ = json.Unmarshal(recs[0].Value, &gotBM)
	if !gotBM.Muted || gotBM.Archived {
		t.Fatalf("re-accepted bookmark = %+v, want Muted=true Archived=false", gotBM)
	}

	// Finding 11: Non-member stranger cannot Leave.
	if err := engine.LeaveConversation(ctx, s.account(stranger, srv), dm.ID, ""); !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("non-member Leave err = %v, want ErrPermissionDenied", err)
	}

	// Finding 7: Leave deletes readState first; if readState delete fails once,
	// bookmark survives so retry deletes BOTH readState and bookmark cleanly.
	rawRS, _ := json.Marshal(ReadStateRecord{Type: CollectionReadState, LastSeenAt: "2026-12-20T12:00:00Z"})
	s.mu.Lock()
	s.putRecord(bobPersonal, bob, CollectionReadState, spaceKey, rawRS)
	s.failDeleteReadOnce = true
	s.mu.Unlock()
	if err := engine.LeaveConversation(ctx, s.account(bob, srv), dm.ID, ""); err == nil {
		t.Fatal("LeaveConversation succeeded when readState delete failed")
	}
	// Retry succeeds and leaves no readState; the peer's 1:1 bookmark remains as
	// an archived durable pair tombstone until the owner re-invites.
	if err := engine.LeaveConversation(ctx, s.account(bob, srv), dm.ID, ""); err != nil {
		t.Fatalf("LeaveConversation retry: %v", err)
	}
	if len(s.records[recKey(bobPersonal, bob, CollectionReadState)]) != 0 {
		t.Fatalf("Leave retry left readState behind")
	}
	bmRecs := s.records[recKey(bobPersonal, bob, CollectionBookmark)]
	if len(bmRecs) != 1 {
		t.Fatalf("Leave retry bookmark count = %d, want 1 archived tombstone", len(bmRecs))
	}
	var tombstone BookmarkRecord
	if err := json.Unmarshal(bmRecs[0].Value, &tombstone); err != nil {
		t.Fatal(err)
	}
	if !tombstone.Archived || tombstone.Kind != KindDirect || tombstone.PeerDID != alice {
		t.Fatalf("peer leave tombstone = %+v", tombstone)
	}
}

// Android Defect #4: ActiveMemberKeys falls back to public declaration per
// spec/group-keys.md §2, and PublishDeclaration/PublishMemberKey/PutKeyBackup/GetKeyBackup round-trip.
func TestActiveMemberKeysDeclarationFallbackAndKeyBackup(t *testing.T) {
	s, srv := newStatefulTestServer(t)
	ctx := context.Background()
	const alice, bob = "did:plc:alice", "did:plc:bob"
	engine := NewSyncEngine(testPDSClient(srv), nil, testSpaceSigner(t))
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	dm, err := engine.StartDirectSpace(ctx, s.account(alice, srv), bob, nil)
	if err != nil {
		t.Fatalf("StartDirectSpace: %v", err)
	}
	bobKP, err := groupkeys.GenerateKeyPair(now)
	if err != nil {
		t.Fatal(err)
	}
	decl := DeclarationRecord{
		Type: CollectionDeclaration,
		Keys: []PublicKeyEntry{{
			KeyID: bobKP.KeyID, Algorithm: bobKP.Algorithm, PublicKey: bobKP.PublicKey(),
			CreatedAt: now.Format(time.RFC3339Nano),
		}},
	}
	if err := engine.PublishDeclaration(ctx, s.account(bob, srv), decl); err != nil {
		t.Fatalf("PublishDeclaration: %v", err)
	}
	// Bob has NO in-space memberKey — ActiveMemberKeys MUST fall back to Bob's public declaration!
	keys, err := engine.ActiveMemberKeys(ctx, s.account(alice, srv), dm.ID, nil)
	if err != nil {
		t.Fatalf("ActiveMemberKeys: %v", err)
	}
	if len(keys) != 1 || keys[0].DID != bob || keys[0].KeyID != bobKP.KeyID {
		t.Fatalf("ActiveMemberKeys = %+v, want bob declaration key %s", keys, bobKP.KeyID)
	}

	// PutKeyBackup / GetKeyBackup round-trip.
	recKey, err := groupkeys.NewRecoveryKey()
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := groupkeys.SealKeyBackupRecovery(bob, recKey, []*groupkeys.KeyPair{bobKP}, now)
	if err != nil {
		t.Fatal(err)
	}
	backupRec := KeyBackupRecordFromSealed(sealed)
	if err := engine.PutKeyBackup(ctx, s.account(bob, srv), backupRec); err != nil {
		t.Fatalf("PutKeyBackup: %v", err)
	}
	gotBackup, err := engine.GetKeyBackup(ctx, s.account(bob, srv))
	if err != nil {
		t.Fatalf("GetKeyBackup: %v", err)
	}
	opened, err := groupkeys.OpenKeyBackupRecovery(bob, recKey, gotBackup.ToSealed())
	if err != nil || len(opened) != 1 || opened[0].KeyID != bobKP.KeyID {
		t.Fatalf("OpenKeyBackupRecovery = (%+v, %v)", opened, err)
	}
}

// Review findings 2, 3, 4, 5, 10:
// - atgrp LeaveConversation retry succeeds after LeaveGroup succeeded and readState delete failed
// - PushReadState never regresses an existing newer remote readState (survives restart/eviction)
// - Accept accepts at://.../space/... URI and canonicalizes to at://.../space
// - Re-Accept without hints preserves merged group MemberDIDs
// - Non-owner Accept on 2-member group where peer wrote blank title preserves KindGroup via owner settings
func TestReviewRound2Regressions(t *testing.T) {
	s, srv := newStatefulTestServer(t)
	ctx := context.Background()
	const alice, bob, carol = "did:plc:alice", "did:plc:bob", "did:plc:carol"
	pds := testPDSClient(srv)
	grpClient := &groups.Client{HTTP: srv.Client(), Spaces: pds, Host: srv.URL}
	engine := NewSyncEngine(pds, grpClient, testSpaceSigner(t))

	// 1. atgrp LeaveConversation retry after partial failure (LeaveGroup succeeded, readState delete failed).
	atgrpSpace, err := engine.CreateConversationSpace(ctx, s.account(alice, srv), "Atgrp Retry", []int{3})
	if err != nil {
		t.Fatalf("CreateConversationSpace atgrp: %v", err)
	}
	if err := engine.InviteMember(ctx, s.account(alice, srv), atgrpSpace, bob); err != nil {
		t.Fatalf("atgrp InviteMember bob: %v", err)
	}
	if _, err := engine.AcceptInvitation(ctx, s.account(bob, srv), atgrpSpace); err != nil {
		t.Fatalf("bob AcceptInvitation: %v", err)
	}
	_, atgrpKey, _ := ParseConversationSpace(atgrpSpace)
	bobPersonal := PersonalSpaceURI(bob)
	rawRS, _ := json.Marshal(ReadStateRecord{Type: CollectionReadState, LastSeenAt: "2026-12-20T12:00:00Z"})
	s.mu.Lock()
	s.putRecord(bobPersonal, bob, CollectionReadState, atgrpKey, rawRS)
	s.failDeleteReadOnce = true
	s.mu.Unlock()
	if err := engine.LeaveConversation(ctx, s.account(bob, srv), atgrpSpace, ""); err == nil {
		t.Fatal("atgrp LeaveConversation succeeded despite readState delete failure")
	}
	// Retry MUST succeed even though LeaveGroup already removed Bob's ViewerRoles!
	if err := engine.LeaveConversation(ctx, s.account(bob, srv), atgrpSpace, ""); err != nil {
		t.Fatalf("atgrp LeaveConversation retry failed: %v", err)
	}
	if len(s.records[recKey(bobPersonal, bob, CollectionBookmark)]) != 0 || len(s.records[recKey(bobPersonal, bob, CollectionReadState)]) != 0 {
		t.Fatal("atgrp LeaveConversation retry left personal records behind")
	}

	// 2. PushReadState never regresses an existing newer remote readState.
	simpleEngine := NewSyncEngine(pds, nil, testSpaceSigner(t))
	dm, err := simpleEngine.StartDirectSpace(ctx, s.account(alice, srv), bob, nil)
	if err != nil {
		t.Fatalf("StartDirectSpace: %v", err)
	}
	tNewer := time.Date(2026, 12, 20, 15, 0, 0, 0, time.UTC)
	tOlder := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	if err := simpleEngine.PushReadState(ctx, s.account(alice, srv), dm.ID, "", tNewer); err != nil {
		t.Fatalf("PushReadState newer: %v", err)
	}
	if err := simpleEngine.PushReadState(ctx, s.account(alice, srv), dm.ID, "", tOlder); err != nil {
		t.Fatalf("PushReadState older: %v", err)
	}
	_, dmKey, _ := ParseConversationSpace(dm.ID)
	aliceRS := s.records[recKey(PersonalSpaceURI(alice), alice, CollectionReadState)]
	var gotRS ReadStateRecord
	_ = json.Unmarshal(aliceRS[0].Value, &gotRS)
	if gotRS.LastSeenAt != tNewer.Format(time.RFC3339Nano) {
		t.Fatalf("PushReadState regressed remote readState to %q, want %q", gotRS.LastSeenAt, tNewer.Format(time.RFC3339Nano))
	}

	// 3. Accept accepts at://<owner>/space/... form and canonicalizes to at://.../space
	atForm := "at://" + alice + "/space/" + SpaceType + "/" + dmKey
	acceptedAt, err := simpleEngine.AcceptInvitation(ctx, s.account(bob, srv), atForm)
	if err != nil {
		t.Fatalf("AcceptInvitation at:// form: %v", err)
	}
	if acceptedAt.ID != dm.ID {
		t.Fatalf("AcceptInvitation canonical ID = %q, want %q", acceptedAt.ID, dm.ID)
	}

	// 4. Re-Accept without hints preserves merged group MemberDIDs, AND non-owner
	// Accept on 2-member group where peer wrote blank title preserves KindGroup.
	grpSpace, err := simpleEngine.CreateConversationSpace(ctx, s.account(alice, srv), "Small Group", []int{3})
	if err != nil {
		t.Fatalf("CreateConversationSpace: %v", err)
	}
	if err := simpleEngine.InviteMember(ctx, s.account(alice, srv), grpSpace, bob); err != nil {
		t.Fatalf("InviteMember bob: %v", err)
	}
	// Peer writes blank title override; owner's own settings still has "Small Group".
	if err := simpleEngine.UpdateConversationSettings(ctx, s.account(bob, srv), grpSpace, "", []int{3}); err != nil {
		t.Fatalf("peer blank settings: %v", err)
	}
	firstJoin, err := simpleEngine.AcceptInvitationWithHints(ctx, s.account(bob, srv), grpSpace, []string{alice, bob, carol})
	if err != nil {
		t.Fatalf("AcceptInvitationWithHints: %v", err)
	}
	if firstJoin.Kind != KindGroup || len(firstJoin.MemberDIDs) != 3 {
		t.Fatalf("firstJoin = %+v, want KindGroup with 3 members", firstJoin)
	}
	// Re-Accept WITHOUT hints must preserve all 3 members in returned Conversation.
	reJoin, err := simpleEngine.AcceptInvitation(ctx, s.account(bob, srv), grpSpace)
	if err != nil {
		t.Fatalf("re-AcceptInvitation without hints: %v", err)
	}
	if len(reJoin.MemberDIDs) != 3 {
		t.Fatalf("reJoin.MemberDIDs = %v, want 3 preserved members", reJoin.MemberDIDs)
	}
}

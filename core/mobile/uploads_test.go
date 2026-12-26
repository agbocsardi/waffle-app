package mobile

import (
	"bytes"
	"encoding/base64"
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

	"tangled.org/agbocsardi.com/sippy/core/atproto/spaces"
	"tangled.org/agbocsardi.com/sippy/core/atproto/transport"
	"tangled.org/agbocsardi.com/sippy/core/blob"
	"tangled.org/agbocsardi.com/sippy/core/groupkeys"
	"tangled.org/agbocsardi.com/sippy/core/waffle"
)

type uploadCapturedRequest struct {
	Method        string
	Path          string
	Query         url.Values
	Body          []byte
	ContentType   string
	Authorization string
	DPoP          string
}

type uploadTestPDS struct {
	t *testing.T

	mu        sync.Mutex
	serverURL string
	hostEnc   string
	records   map[string][]spaces.Record
	uploads   map[string][]byte
	requests  []uploadCapturedRequest
	didByPath map[string]string
	members   map[string][]spaces.Member

	viewer string

	refreshCalls     int
	refreshExpiresIn int
	uploadBlobCalls  int
	createRecordCall int
	createdRecord    []byte

	nonceRequired        string
	nonceChallengeStatus int
	nonceChallengeBody   string

	rejectedAccessTokens map[string]bool
	rejectRefresh        bool
}

func newUploadTestPDS(t *testing.T) (*uploadTestPDS, *httptest.Server) {
	t.Helper()
	f := &uploadTestPDS{
		t:                    t,
		records:              make(map[string][]spaces.Record),
		uploads:              make(map[string][]byte),
		didByPath:            make(map[string]string),
		members:              make(map[string][]spaces.Member),
		refreshExpiresIn:     3600,
		nonceChallengeStatus: http.StatusUnauthorized,
		nonceChallengeBody:   `{"error":"use_dpop_nonce"}`,
		rejectedAccessTokens: make(map[string]bool),
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(f.serveHTTP))
	f.serverURL = srv.URL
	f.hostEnc = strings.ReplaceAll(strings.TrimPrefix(srv.URL, "https://"), ":", "%3A")
	t.Cleanup(srv.Close)
	return f, srv
}

func uploadRecKey(space, repo, collection string) string {
	return space + "\n" + repo + "\n" + collection
}

func (f *uploadTestPDS) registerDID(name string) string {
	did := "did:web:" + f.hostEnc + ":" + name
	f.mu.Lock()
	f.didByPath["/"+name+"/did.json"] = did
	if name == "viewer" {
		f.viewer = did
	}
	f.mu.Unlock()
	return did
}

func (f *uploadTestPDS) addRecord(space, repo, collection, rkey string, value any) {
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
	key := uploadRecKey(space, repo, collection)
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

func (f *uploadTestPDS) setMembers(space string, members []spaces.Member) {
	f.mu.Lock()
	f.members[space] = append([]spaces.Member(nil), members...)
	f.mu.Unlock()
}

func (f *uploadTestPDS) setNonceRequired(nonce string, status int, body string) {
	f.mu.Lock()
	f.nonceRequired = nonce
	if status != 0 {
		f.nonceChallengeStatus = status
	}
	if body != "" {
		f.nonceChallengeBody = body
	}
	f.mu.Unlock()
}

func (f *uploadTestPDS) recordsCopy(space, repo, collection string) []spaces.Record {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]spaces.Record(nil), f.records[uploadRecKey(space, repo, collection)]...)
}

func (f *uploadTestPDS) uploadsCopy() map[string][]byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[string][]byte, len(f.uploads))
	for k, v := range f.uploads {
		out[k] = append([]byte(nil), v...)
	}
	return out
}

func (f *uploadTestPDS) requestsCopy() []uploadCapturedRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]uploadCapturedRequest(nil), f.requests...)
}

func (f *uploadTestPDS) counts() (refresh, uploads, creates int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.refreshCalls, f.uploadBlobCalls, f.createRecordCall
}

func (f *uploadTestPDS) createdRecordCopy() []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]byte(nil), f.createdRecord...)
}

type uploadDPoPClaims struct {
	Nonce string `json:"nonce"`
	HTM   string `json:"htm"`
	HTU   string `json:"htu"`
	ATH   string `json:"ath"`
	JTI   string `json:"jti"`
}

func uploadDecodeProof(t *testing.T, proof string) uploadDPoPClaims {
	t.Helper()
	parts := strings.Split(proof, ".")
	if len(parts) != 3 {
		t.Fatalf("DPoP proof is not a JWT: %q", proof)
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("decode DPoP payload: %v", err)
	}
	var claims uploadDPoPClaims
	if err := json.Unmarshal(raw, &claims); err != nil {
		t.Fatalf("parse DPoP payload: %v", err)
	}
	return claims
}

func (f *uploadTestPDS) rejectAccess(w http.ResponseWriter, r *http.Request) bool {
	token := uploadAccessToken(r)
	f.mu.Lock()
	rejected := f.rejectedAccessTokens[token]
	f.mu.Unlock()
	if !rejected {
		return false
	}
	// Include a fresh DPoP-Nonce header like real servers do on every response;
	// classification must still use the invalid_token error body, not the header.
	w.Header().Set("DPoP-Nonce", "nonce-from-auth-error")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusUnauthorized)
	_, _ = io.WriteString(w, `{"error":"invalid_token"}`)
	return true
}

func (f *uploadTestPDS) checkNonce(w http.ResponseWriter, r *http.Request) bool {
	f.mu.Lock()
	required := f.nonceRequired
	status := f.nonceChallengeStatus
	body := f.nonceChallengeBody
	f.mu.Unlock()
	if required == "" {
		return false
	}
	claims := uploadDecodeProof(f.t, r.Header.Get("DPoP"))
	if claims.Nonce == required {
		return false
	}
	w.Header().Set("DPoP-Nonce", required)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
	return true
}

func uploadAccessToken(r *http.Request) string {
	auth := r.Header.Get("Authorization")
	for _, prefix := range []string{"Bearer ", "DPoP "} {
		if strings.HasPrefix(auth, prefix) {
			return strings.TrimPrefix(auth, prefix)
		}
	}
	return ""
}

func (f *uploadTestPDS) serveHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, 16<<20))
	f.mu.Lock()
	f.requests = append(f.requests, uploadCapturedRequest{
		Method:        r.Method,
		Path:          r.URL.Path,
		Query:         r.URL.Query(),
		Body:          body,
		ContentType:   r.Header.Get("Content-Type"),
		Authorization: r.Header.Get("Authorization"),
		DPoP:          r.Header.Get("DPoP"),
	})
	did, isDID := f.didByPath[r.URL.Path]
	viewer := f.viewer
	f.mu.Unlock()
	if isDID {
		writeJSON(w, http.StatusOK, map[string]any{
			"id": did,
			"service": []map[string]any{{
				"id": "#atproto_pds", "type": "AtprotoPersonalDataServer", "serviceEndpoint": f.serverURL,
			}},
		})
		return
	}

	switch r.URL.Path {
	case "/xrpc/com.atproto.server.describeServer":
		writeJSON(w, http.StatusOK, map[string]any{
			"did":                  "did:web:groups.example",
			"availableUserDomains": []string{".groups.example"},
		})
	case "/xrpc/com.atproto.server.getServiceAuth":
		writeJSON(w, http.StatusOK, map[string]any{"token": "svc-token"})
	case "/xrpc/org.atgrp.internal.getGroup":
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "GroupNotFound"})
	case "/.well-known/oauth-protected-resource":
		writeJSON(w, http.StatusOK, map[string]any{
			"resource":              f.serverURL,
			"authorization_servers": []string{f.serverURL},
		})
	case "/.well-known/oauth-authorization-server":
		writeJSON(w, http.StatusOK, map[string]any{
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
		f.mu.Lock()
		reject := f.rejectRefresh
		f.refreshCalls++
		n := f.refreshCalls
		expires := f.refreshExpiresIn
		f.mu.Unlock()
		if reject {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_grant"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"access_token":  fmt.Sprintf("access-new-%d", n),
			"token_type":    "DPoP",
			"expires_in":    expires,
			"refresh_token": fmt.Sprintf("refresh-new-%d", n),
			"scope":         testScope,
			"sub":           viewer,
		})
	case "/xrpc/com.atproto.space.getDelegationToken":
		writeJSON(w, http.StatusOK, map[string]any{"token": "delegation-token"})
	case "/xrpc/com.atproto.space.getSpaceCredential":
		writeJSON(w, http.StatusOK, map[string]any{"credential": "credential"})
	case "/xrpc/com.atproto.simplespace.listMembers":
		f.mu.Lock()
		members := append([]spaces.Member(nil), f.members[r.URL.Query().Get("space")]...)
		f.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"members": members})
	case "/xrpc/com.atproto.space.listRecords":
		space := r.URL.Query().Get("space")
		repo := r.URL.Query().Get("repo")
		collection := r.URL.Query().Get("collection")
		f.mu.Lock()
		recs := append([]spaces.Record(nil), f.records[uploadRecKey(space, repo, collection)]...)
		f.mu.Unlock()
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
		writeJSON(w, http.StatusOK, map[string]any{"records": out})
	case "/xrpc/com.atproto.repo.uploadBlob":
		if f.rejectAccess(w, r) {
			return
		}
		if f.checkNonce(w, r) {
			return
		}
		cid, err := blob.CIDForRaw(bytes.NewReader(body))
		if err != nil {
			f.t.Errorf("uploadBlob CID: %v", err)
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "InternalServerError"})
			return
		}
		mime := r.Header.Get("Content-Type")
		f.mu.Lock()
		f.uploadBlobCalls++
		f.uploads[cid] = append([]byte(nil), body...)
		f.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"blob": map[string]any{
			"$type":    "blob",
			"ref":      map[string]any{"$link": cid},
			"mimeType": mime,
			"size":     len(body),
		}})
	case "/xrpc/com.atproto.space.createRecord":
		if f.rejectAccess(w, r) {
			return
		}
		if f.checkNonce(w, r) {
			return
		}
		var req struct {
			Space      string          `json:"space"`
			Repo       string          `json:"repo"`
			Collection string          `json:"collection"`
			RKey       string          `json:"rkey"`
			Record     json.RawMessage `json:"record"`
		}
		if err := json.Unmarshal(body, &req); err != nil {
			f.t.Errorf("createRecord body: %v", err)
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "InvalidRequest"})
			return
		}
		f.mu.Lock()
		f.createRecordCall++
		f.createdRecord = append([]byte(nil), req.Record...)
		f.mu.Unlock()
		f.addRecord(req.Space, req.Repo, req.Collection, req.RKey, req.Record)
		writeJSON(w, http.StatusOK, map[string]any{
			"uri": fmt.Sprintf("at://%s/space/%s/%s/%s", req.Space, req.Repo, req.Collection, req.RKey),
			"cid": "cid-" + req.RKey,
		})
	case "/xrpc/com.atproto.repo.getRecord":
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "RecordNotFound"})
	default:
		f.t.Errorf("unexpected upload fake PDS request: %s %s", r.Method, r.URL.Path)
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "NotFound"})
	}
}

func installUploadHTTPClient(t *testing.T, srv *httptest.Server) {
	t.Helper()
	prev := runtimecfg.UploadClientBuilder
	runtimecfg.UploadClientBuilder = func(transport.Options) (*http.Client, error) {
		return srv.Client(), nil
	}
	t.Cleanup(func() { runtimecfg.UploadClientBuilder = prev })
}

type uploadRecordingListener struct {
	mu       sync.Mutex
	sessions []*Session
	data     []string
}

func (l *uploadRecordingListener) SessionChanged(s *Session) {
	l.mu.Lock()
	defer l.mu.Unlock()
	copied := *s
	l.sessions = append(l.sessions, &copied)
}

func (l *uploadRecordingListener) DataChanged(scope string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.data = append(l.data, scope)
}

func (l *uploadRecordingListener) snapshot() ([]*Session, []string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]*Session(nil), l.sessions...), append([]string(nil), l.data...)
}

type uploadFixture struct {
	pds     *uploadTestPDS
	srv     *httptest.Server
	viewer  string
	peer    string
	conv    string
	session *Session
	signer  *platformSigner
	peerKey *groupkeys.KeyPair
	cache   string
}

func newUploadFixture(t *testing.T, expiresIn time.Duration) *uploadFixture {
	t.Helper()
	pds, srv := newUploadTestPDS(t)
	viewer := pds.registerDID("viewer")
	peer := pds.registerDID("peer")
	conv := "at://" + viewer + "/space/" + waffle.SpaceType + "/3k7x2ab3cd4ef"
	pds.setMembers(conv, []spaces.Member{
		{DID: viewer, Read: true, Write: true},
		{DID: peer, Read: true, Write: true},
	})
	now := mobileTestNow
	peerKey, err := groupkeys.GenerateKeyPair(now)
	if err != nil {
		t.Fatal(err)
	}
	pds.addRecord(conv, peer, waffle.CollectionMemberKey, "self", waffle.MemberKeyRecord{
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
		ClientID:      testNativeClient,
		Scope:         testScope,
		AccessToken:   "access-1",
		RefreshToken:  "refresh-1",
		ExpiresAtUnix: mobileTestNow.Add(expiresIn).Unix(),
		DPoPNonce:     "nonce-old",
	}
	return &uploadFixture{
		pds:     pds,
		srv:     srv,
		viewer:  viewer,
		peer:    peer,
		conv:    conv,
		session: session,
		signer:  newPlatformSigner(t),
		peerKey: peerKey,
		cache:   t.TempDir(),
	}
}

func writeUploadStaging(t *testing.T, initData []byte, segments [][]byte, durations []int64) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "init.mp4"), initData, 0o600); err != nil {
		t.Fatal(err)
	}
	rawDurations, err := json.Marshal(durations)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "durations.json"), rawDurations, 0o600); err != nil {
		t.Fatal(err)
	}
	for i, segment := range segments {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("seg-%d.m4s", i)), segment, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func executeUploadHTTPRequest(t *testing.T, client *http.Client, req *HTTPRequest) (int, []byte, string) {
	t.Helper()
	var payload []byte
	switch {
	case req.BodyPath != "":
		data, err := os.ReadFile(req.BodyPath)
		if err != nil {
			t.Fatalf("read HTTPRequest.BodyPath %q: %v", req.BodyPath, err)
		}
		payload = data
	case len(req.BodyBytes) > 0:
		payload = req.BodyBytes
	default:
		t.Fatalf("HTTPRequest has neither BodyPath nor BodyBytes: %+v", req)
	}
	httpReq, err := http.NewRequest(req.Method, req.URL, bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	if req.ContentType != "" {
		httpReq.Header.Set("Content-Type", req.ContentType)
	}
	if req.Authorization != "" {
		httpReq.Header.Set("Authorization", req.Authorization)
	}
	if req.DPoP != "" {
		httpReq.Header.Set("DPoP", req.DPoP)
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		t.Fatalf("execute %s %s: %v", req.Method, req.URL, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	return resp.StatusCode, body, resp.Header.Get("DPoP-Nonce")
}

func uploadContains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func TestUploadManagerFullBackgroundLoop(t *testing.T) {
	f := newUploadFixture(t, time.Hour)
	installUploadHTTPClient(t, f.srv)
	listener := &uploadRecordingListener{}
	mgr, err := NewUploadManager(f.session, f.signer, f.cache, listener)
	if err != nil {
		t.Fatalf("NewUploadManager: %v", err)
	}
	mgr.coord.now = mobileTestClock
	defer mgr.Close()
	keyring, err := GenerateKeyring()
	if err != nil {
		t.Fatal(err)
	}
	mgr.AttachKeyring(keyring)

	initPlain := []byte("ftyp+moov-init-data")
	seg0 := []byte("moof+mdat-segment-0")
	seg1 := []byte("moof+mdat-segment-1")
	staging := writeUploadStaging(t, initPlain, [][]byte{seg0, seg1}, []int64{6000, 4000})
	metadataJSON := []byte(`{"v":1,"language":"en","transcript":[{"startMs":0,"endMs":1500,"text":"hello there"}]}`)

	uploadID, err := mgr.PrepareSend(f.conv, staging, 720, 1280, metadataJSON)
	if err != nil {
		t.Fatalf("PrepareSend: %v", err)
	}
	if uploadID == "" {
		t.Fatal("PrepareSend returned an empty upload ID")
	}
	_, data := listener.snapshot()
	if !uploadContains(data, "uploads") {
		t.Fatalf("PrepareSend DataChanged = %v, want uploads", data)
	}
	list := mgr.PendingUploads()
	if list == nil || list.Len() != 1 {
		t.Fatalf("PendingUploads = %+v", list)
	}
	pending := list.Get(0)
	if pending.ID != uploadID || pending.ConversationID != f.conv || pending.State != "pending" {
		t.Fatalf("pending job = %+v", pending)
	}
	if pending.CompletedSteps != 0 || pending.TotalSteps != 6 || pending.CreatedAtMs <= 0 {
		t.Fatalf("pending progress = %+v, want 0/6", pending)
	}

	var requests []*HTTPRequest
	for i := 0; ; i++ {
		if i > 10 {
			t.Fatal("upload loop did not finish")
		}
		req, err := mgr.UploadRequest(uploadID)
		if err != nil {
			t.Fatalf("UploadRequest step %d: %v", i, err)
		}
		requests = append(requests, req)
		if req.Method != http.MethodPost {
			t.Fatalf("request method = %q, want POST", req.Method)
		}
		if req.StepIndex != i || req.TotalSteps != 6 {
			t.Fatalf("request progress = %d/%d, want %d/6", req.StepIndex, req.TotalSteps, i)
		}
		if req.Authorization != "DPoP access-1" {
			t.Fatalf("Authorization = %q", req.Authorization)
		}
		if req.DPoP == "" {
			t.Fatal("request has no DPoP proof")
		}
		status, body, nonce := executeUploadHTTPRequest(t, f.srv.Client(), req)
		done, err := mgr.CompleteUpload(uploadID, status, body, nonce)
		if err != nil {
			t.Fatalf("CompleteUpload step %d (status %d): %v", i, status, err)
		}
		if done {
			break
		}
	}
	if len(requests) != 6 {
		t.Fatalf("executed %d requests, want 6", len(requests))
	}
	for i := 0; i < 5; i++ {
		if requests[i].URL != f.srv.URL+"/xrpc/com.atproto.repo.uploadBlob" {
			t.Fatalf("blob request %d URL = %q", i, requests[i].URL)
		}
		if requests[i].ContentType != "application/octet-stream" {
			t.Fatalf("blob request %d ContentType = %q", i, requests[i].ContentType)
		}
		if requests[i].BodyPath == "" || len(requests[i].BodyBytes) != 0 {
			t.Fatalf("blob request %d body = path %q bytes %d", i, requests[i].BodyPath, len(requests[i].BodyBytes))
		}
	}
	recordReq := requests[5]
	if recordReq.URL != f.srv.URL+"/xrpc/com.atproto.space.createRecord" {
		t.Fatalf("record request URL = %q", recordReq.URL)
	}
	if recordReq.ContentType != "application/json" || recordReq.BodyPath != "" || len(recordReq.BodyBytes) == 0 {
		t.Fatalf("record request = %+v", recordReq)
	}
	var createPayload struct {
		Repo       string          `json:"repo"`
		Space      string          `json:"space"`
		Collection string          `json:"collection"`
		RKey       string          `json:"rkey"`
		Record     json.RawMessage `json:"record"`
	}
	if err := json.Unmarshal(recordReq.BodyBytes, &createPayload); err != nil {
		t.Fatalf("decode createRecord payload: %v", err)
	}
	if createPayload.Repo != f.viewer || createPayload.Space != f.conv ||
		createPayload.Collection != waffle.CollectionVideo || createPayload.RKey == "" || len(createPayload.Record) == 0 {
		t.Fatalf("createRecord payload = %+v", createPayload)
	}

	if mgr.PendingUploads().Len() != 0 {
		t.Fatalf("PendingUploads after completion = %d, want 0", mgr.PendingUploads().Len())
	}
	if _, err := os.Stat(filepath.Join(f.cache, "uploads", uploadID)); !os.IsNotExist(err) {
		t.Fatalf("completed upload directory still exists: %v", err)
	}
	_, data = listener.snapshot()
	if count := strings.Count(strings.Join(data, ","), "uploads"); count < 2 {
		t.Fatalf("DataChanged = %v, want uploads on prepare and completion", data)
	}
	refreshCalls, uploadBlobCalls, createRecordCalls := f.pds.counts()
	if refreshCalls != 0 || uploadBlobCalls != 5 || createRecordCalls != 1 {
		t.Fatalf("PDS calls refresh=%d uploads=%d creates=%d, want 0/5/1", refreshCalls, uploadBlobCalls, createRecordCalls)
	}
	for _, captured := range f.pds.requestsCopy() {
		if captured.Path == "/xrpc/com.atproto.repo.uploadBlob" || captured.Path == "/xrpc/com.atproto.space.createRecord" {
			if !strings.HasPrefix(captured.Authorization, "DPoP ") || captured.DPoP == "" {
				t.Fatalf("PDS saw missing DPoP auth on %s: %+v", captured.Path, captured)
			}
		}
	}

	videoRecords := f.pds.recordsCopy(f.conv, f.viewer, waffle.CollectionVideo)
	if len(videoRecords) != 1 {
		t.Fatalf("video records = %+v", videoRecords)
	}
	rkey := videoRecords[0].RKey
	var rec waffle.VideoRecord
	if err := json.Unmarshal(videoRecords[0].Value, &rec); err != nil {
		t.Fatal(err)
	}
	if err := rec.Validate(); err != nil {
		t.Fatalf("uploaded record Validate: %v", err)
	}
	if rec.Media.Key == nil || rec.Media.Key.Kind != waffle.MediaKeyKindRecipientEnvelope {
		t.Fatalf("uploaded record key = %+v", rec.Media.Key)
	}
	uploads := f.pds.uploadsCopy()
	if len(uploads) != 5 {
		t.Fatalf("uploaded unique blobs = %d, want 5", len(uploads))
	}
	envBytes := uploads[rec.Media.Key.Envelope.Ref.Link]
	cek, err := keyring.UnwrapVideoKey(f.conv, f.viewer, rkey, f.viewer, envBytes)
	if err != nil {
		t.Fatalf("UnwrapVideoKey: %v", err)
	}
	if got, err := rec.OpenPart(cek, -1, uploads[rec.Media.Init.Ref.Link]); err != nil || !bytes.Equal(got, initPlain) {
		t.Fatalf("OpenPart init = %q, err=%v", got, err)
	}
	for i, want := range [][]byte{seg0, seg1} {
		got, err := rec.OpenPart(cek, i, uploads[rec.Media.Segments[i].Blob.Ref.Link])
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("OpenPart segment %d = %q, err=%v", i, got, err)
		}
	}
	gotMeta, err := rec.OpenMetadata(cek, uploads[rec.Media.Metadata.Ref.Link])
	if err != nil || gotMeta.FormatReplySnippet(500) != `0:00 re:"hello there"` {
		t.Fatalf("metadata = %+v, err=%v", gotMeta, err)
	}
	peerCEK, err := groupkeys.UnwrapCEK(groupkeys.WrapContext{SpaceURI: f.conv, AuthorDID: f.viewer, RKey: rkey},
		f.peer, []*groupkeys.KeyPair{f.peerKey}, envBytes)
	if err != nil || !bytes.Equal(peerCEK, cek) {
		t.Fatalf("peer UnwrapCEK err=%v", err)
	}
}

func TestUploadManagerDPoPNonceChallengeUpdatesCachedNonce(t *testing.T) {
	f := newUploadFixture(t, time.Hour)
	installUploadHTTPClient(t, f.srv)
	f.pds.setNonceRequired("nonce-1", http.StatusUnauthorized, `{"error":"use_dpop_nonce"}`)
	listener := &uploadRecordingListener{}
	mgr, err := NewUploadManager(f.session, f.signer, f.cache, listener)
	if err != nil {
		t.Fatal(err)
	}
	mgr.coord.now = mobileTestClock
	defer mgr.Close()
	keyring, err := GenerateKeyring()
	if err != nil {
		t.Fatal(err)
	}
	mgr.AttachKeyring(keyring)

	staging := writeUploadStaging(t, []byte("init"), [][]byte{[]byte("seg0")}, []int64{6000})
	uploadID, err := mgr.PrepareSend(f.conv, staging, 0, 0, nil)
	if err != nil {
		t.Fatal(err)
	}

	firstReq, err := mgr.UploadRequest(uploadID)
	if err != nil {
		t.Fatalf("first UploadRequest: %v", err)
	}
	firstClaims := uploadDecodeProof(t, firstReq.DPoP)
	if firstClaims.Nonce != "nonce-old" {
		t.Fatalf("first proof nonce = %q, want nonce-old", firstClaims.Nonce)
	}
	status, body, nonceHeader := executeUploadHTTPRequest(t, f.srv.Client(), firstReq)
	if status != http.StatusUnauthorized || nonceHeader != "nonce-1" {
		t.Fatalf("challenged response = status %d nonce %q body %s", status, nonceHeader, body)
	}
	done, err := mgr.CompleteUpload(uploadID, status, body, nonceHeader)
	if done || err == nil {
		t.Fatalf("CompleteUpload on nonce challenge = (%v, %v), want error", done, err)
	}
	if !IsUploadRetryable(err) {
		t.Fatalf("IsUploadRetryable(nonce challenge) = false, err=%v", err)
	}
	if _, uploads, creates := f.pds.counts(); uploads != 0 || creates != 0 {
		t.Fatalf("challenged request uploaded data: uploads=%d creates=%d", uploads, creates)
	}
	if job := mgr.PendingUploads().Get(0); job.CompletedSteps != 0 || job.State == "failed" {
		t.Fatalf("job after nonce challenge = %+v", job)
	}

	secondReq, err := mgr.UploadRequest(uploadID)
	if err != nil {
		t.Fatalf("second UploadRequest: %v", err)
	}
	secondClaims := uploadDecodeProof(t, secondReq.DPoP)
	if secondClaims.Nonce != "nonce-1" {
		t.Fatalf("retry proof nonce = %q, want nonce-1", secondClaims.Nonce)
	}
	if secondClaims.JTI == firstClaims.JTI {
		t.Fatal("retry reused the first DPoP proof")
	}
	if secondClaims.HTM != http.MethodPost || secondClaims.HTU != secondReq.URL || secondClaims.ATH == "" {
		t.Fatalf("retry proof claims = %+v", secondClaims)
	}
	status, body, nonce := executeUploadHTTPRequest(t, f.srv.Client(), secondReq)
	done, err = mgr.CompleteUpload(uploadID, status, body, nonce)
	if err != nil || done {
		t.Fatalf("retry CompleteUpload = (%v, %v)", done, err)
	}

	for i := 0; ; i++ {
		if i > 10 {
			t.Fatal("retry loop did not finish")
		}
		req, err := mgr.UploadRequest(uploadID)
		if err != nil {
			t.Fatalf("UploadRequest after retry: %v", err)
		}
		status, body, nonce := executeUploadHTTPRequest(t, f.srv.Client(), req)
		done, err := mgr.CompleteUpload(uploadID, status, body, nonce)
		if err != nil {
			t.Fatalf("CompleteUpload after retry: %v", err)
		}
		if done {
			break
		}
	}
	_, uploadCount, createCount := f.pds.counts()
	if uploadCount != 3 || createCount != 1 {
		t.Fatalf("PDS calls uploads=%d creates=%d, want 3/1", uploadCount, createCount)
	}
}

func TestUploadManagerUploadRequestRefreshesOAuthToken(t *testing.T) {
	f := newUploadFixture(t, time.Hour)
	installUploadHTTPClient(t, f.srv)
	mgr1, err := NewUploadManager(f.session, f.signer, f.cache, &uploadRecordingListener{})
	if err != nil {
		t.Fatal(err)
	}
	mgr1.coord.now = mobileTestClock
	keyring, err := GenerateKeyring()
	if err != nil {
		t.Fatal(err)
	}
	mgr1.AttachKeyring(keyring)
	staging := writeUploadStaging(t, []byte("init"), [][]byte{[]byte("seg0")}, []int64{6000})
	uploadID, err := mgr1.PrepareSend(f.conv, staging, 0, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	mgr1.Close()
	if refresh, _, _ := f.pds.counts(); refresh != 0 {
		t.Fatalf("PrepareSend refreshed with a valid token: %d calls", refresh)
	}

	expiring := *f.session
	expiring.ExpiresAtUnix = mobileTestNow.Add(30 * time.Second).Unix()
	listener := &uploadRecordingListener{}
	mgr2, err := NewUploadManager(&expiring, f.signer, f.cache, listener)
	if err != nil {
		t.Fatal(err)
	}
	mgr2.coord.now = mobileTestClock
	defer mgr2.Close()
	req, err := mgr2.UploadRequest(uploadID)
	if err != nil {
		t.Fatalf("UploadRequest: %v", err)
	}
	sessions, _ := listener.snapshot()
	if len(sessions) != 1 {
		t.Fatalf("SessionChanged calls = %d, want 1", len(sessions))
	}
	if sessions[0].AccessToken != "access-new-1" || sessions[0].RefreshToken != "refresh-new-1" {
		t.Fatalf("refreshed session = %+v", sessions[0])
	}
	if req.Authorization != "DPoP access-new-1" {
		t.Fatalf("request Authorization = %q, want new token", req.Authorization)
	}
	claims := uploadDecodeProof(t, req.DPoP)
	if claims.ATH == "" {
		t.Fatal("DPoP proof is not bound to the refreshed access token")
	}
	refresh, _, _ := f.pds.counts()
	if refresh != 1 {
		t.Fatalf("refresh calls = %d, want 1", refresh)
	}
	status, body, nonce := executeUploadHTTPRequest(t, f.srv.Client(), req)
	if done, err := mgr2.CompleteUpload(uploadID, status, body, nonce); err != nil || done {
		t.Fatalf("CompleteUpload = (%v, %v)", done, err)
	}
}

func TestUploadManagerReopenResumesMidUpload(t *testing.T) {
	f := newUploadFixture(t, time.Hour)
	installUploadHTTPClient(t, f.srv)
	mgr1, err := NewUploadManager(f.session, f.signer, f.cache, &uploadRecordingListener{})
	if err != nil {
		t.Fatal(err)
	}
	mgr1.coord.now = mobileTestClock
	keyring, err := GenerateKeyring()
	if err != nil {
		t.Fatal(err)
	}
	mgr1.AttachKeyring(keyring)
	initPlain := []byte("init-resume")
	seg0 := []byte("segment-0-resume")
	seg1 := []byte("segment-1-resume")
	staging := writeUploadStaging(t, initPlain, [][]byte{seg0, seg1}, []int64{6000, 4000})
	uploadID, err := mgr1.PrepareSend(f.conv, staging, 640, 480, nil)
	if err != nil {
		t.Fatal(err)
	}

	for completed := 0; completed < 2; {
		req, err := mgr1.UploadRequest(uploadID)
		if err != nil {
			t.Fatalf("mgr1 UploadRequest: %v", err)
		}
		status, body, nonce := executeUploadHTTPRequest(t, f.srv.Client(), req)
		done, err := mgr1.CompleteUpload(uploadID, status, body, nonce)
		if err != nil || done {
			t.Fatalf("mgr1 CompleteUpload = (%v, %v)", done, err)
		}
		completed++
	}
	pending := mgr1.PendingUploads()
	if pending.Len() != 1 || pending.Get(0).CompletedSteps != 2 || pending.Get(0).TotalSteps != 5 {
		t.Fatalf("mid-upload pending = %+v", pending.Get(0))
	}
	mgr1.Close()

	listener2 := &uploadRecordingListener{}
	mgr2, err := NewUploadManager(f.session, f.signer, f.cache, listener2)
	if err != nil {
		t.Fatalf("reopen NewUploadManager: %v", err)
	}
	mgr2.coord.now = mobileTestClock
	defer mgr2.Close()
	mgr2.AttachKeyring(keyring)
	pending = mgr2.PendingUploads()
	if pending.Len() != 1 || pending.Get(0).ID != uploadID || pending.Get(0).CompletedSteps != 2 {
		t.Fatalf("reopened pending = %+v", pending.Get(0))
	}
	for i := 0; ; i++ {
		if i > 10 {
			t.Fatal("resumed loop did not finish")
		}
		req, err := mgr2.UploadRequest(uploadID)
		if err != nil {
			t.Fatalf("mgr2 UploadRequest: %v", err)
		}
		if req.StepIndex != 2+i || req.TotalSteps != 5 {
			t.Fatalf("resumed request progress = %d/%d, want %d/5", req.StepIndex, req.TotalSteps, 2+i)
		}
		status, body, nonce := executeUploadHTTPRequest(t, f.srv.Client(), req)
		done, err := mgr2.CompleteUpload(uploadID, status, body, nonce)
		if err != nil {
			t.Fatalf("mgr2 CompleteUpload: %v", err)
		}
		if done {
			break
		}
	}
	_, uploads, creates := f.pds.counts()
	if uploads != 4 || creates != 1 {
		t.Fatalf("PDS calls uploads=%d creates=%d, want 4/1 (no duplicate reuploads)", uploads, creates)
	}
	videoRecords := f.pds.recordsCopy(f.conv, f.viewer, waffle.CollectionVideo)
	if len(videoRecords) != 1 {
		t.Fatalf("video records = %+v", videoRecords)
	}
	var rec waffle.VideoRecord
	if err := json.Unmarshal(videoRecords[0].Value, &rec); err != nil {
		t.Fatal(err)
	}
	blobs := f.pds.uploadsCopy()
	cek, err := keyring.UnwrapVideoKey(f.conv, f.viewer, videoRecords[0].RKey, f.viewer, blobs[rec.Media.Key.Envelope.Ref.Link])
	if err != nil {
		t.Fatalf("UnwrapVideoKey after resume: %v", err)
	}
	if got, err := rec.OpenPart(cek, -1, blobs[rec.Media.Init.Ref.Link]); err != nil || !bytes.Equal(got, initPlain) {
		t.Fatalf("OpenPart init = %q err=%v", got, err)
	}
	if got, err := rec.OpenPart(cek, 1, blobs[rec.Media.Segments[1].Blob.Ref.Link]); err != nil || !bytes.Equal(got, seg1) {
		t.Fatalf("OpenPart segment 1 = %q err=%v", got, err)
	}
	if _, data := listener2.snapshot(); !uploadContains(data, "uploads") {
		t.Fatalf("resumed completion DataChanged = %v, want uploads", data)
	}
}

func TestUploadManagerCancelRemovesPendingJobAndBlobs(t *testing.T) {
	f := newUploadFixture(t, time.Hour)
	installUploadHTTPClient(t, f.srv)
	listener := &uploadRecordingListener{}
	mgr, err := NewUploadManager(f.session, f.signer, f.cache, listener)
	if err != nil {
		t.Fatal(err)
	}
	mgr.coord.now = mobileTestClock
	defer mgr.Close()
	keyring, err := GenerateKeyring()
	if err != nil {
		t.Fatal(err)
	}
	mgr.AttachKeyring(keyring)
	staging := writeUploadStaging(t, []byte("init"), [][]byte{[]byte("seg0")}, []int64{6000})
	uploadID, err := mgr.PrepareSend(f.conv, staging, 0, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	jobDir := filepath.Join(f.cache, "uploads", uploadID)
	if _, err := os.Stat(jobDir); err != nil {
		t.Fatalf("prepared job directory missing: %v", err)
	}
	if mgr.PendingUploads().Len() != 1 {
		t.Fatal("PendingUploads did not include prepared job")
	}
	if err := mgr.CancelUpload(uploadID); err != nil {
		t.Fatalf("CancelUpload: %v", err)
	}
	if mgr.PendingUploads().Len() != 0 {
		t.Fatal("CancelUpload left a pending job")
	}
	if _, err := os.Stat(jobDir); !os.IsNotExist(err) {
		t.Fatalf("CancelUpload left staged blobs: %v", err)
	}
	if _, data := listener.snapshot(); !uploadContains(data, "uploads") {
		t.Fatalf("CancelUpload DataChanged = %v, want uploads", data)
	}
	reopened, err := NewUploadManager(f.session, f.signer, f.cache, &uploadRecordingListener{})
	if err != nil {
		t.Fatalf("reopen after cancel: %v", err)
	}
	reopened.coord.now = mobileTestClock
	defer reopened.Close()
	if reopened.PendingUploads().Len() != 0 {
		t.Fatal("canceled job reappeared after reopen")
	}
	if err := mgr.CancelUpload("missing"); err == nil {
		t.Fatal("CancelUpload accepted an unknown upload ID")
	}
}

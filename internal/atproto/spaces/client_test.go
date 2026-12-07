package spaces

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"waffle-app/internal/atproto/dpop"
)

const (
	ownerDID   = "did:plc:owner"
	viewerDID  = "did:plc:viewer"
	repoDID    = "did:plc:repo"
	memberDID  = "did:plc:member"
	spaceType  = "org.example.family"
	spaceURI   = "at://did:plc:owner/space/org.example.family/abc"
	ownerToken = "owner-token"
)

func testHTTPClient() *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, // test servers use self-signed certs
		},
	}
}

type capturedRequest struct {
	Method        string
	Path          string
	Query         url.Values
	Header        http.Header
	Body          []byte
	ContentLength int64
}

type fakePDS struct {
	response func(capturedRequest) (int, string)

	mu       sync.Mutex
	requests []capturedRequest
}

func newFakePDS(t *testing.T, response func(capturedRequest) (int, string)) (*httptest.Server, *fakePDS) {
	t.Helper()
	fake := &fakePDS{response: response}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			t.Errorf("read request body: %v", err)
		}
		request := capturedRequest{
			Method:        r.Method,
			Path:          r.URL.Path,
			Query:         r.URL.Query(),
			Header:        r.Header.Clone(),
			Body:          body,
			ContentLength: r.ContentLength,
		}
		fake.mu.Lock()
		fake.requests = append(fake.requests, request)
		fake.mu.Unlock()
		status, responseBody := fake.response(request)
		if status == 0 {
			status = http.StatusOK
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, responseBody)
	}))
	t.Cleanup(server.Close)
	return server, fake
}

func (f *fakePDS) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.requests)
}

func (f *fakePDS) last(t *testing.T) capturedRequest {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.requests) == 0 {
		t.Fatal("no requests recorded")
	}
	return f.requests[len(f.requests)-1]
}

type recordingSigner struct {
	mu      sync.Mutex
	calls   int
	headers http.Header
	err     error
}

func (s *recordingSigner) Sign(req *http.Request) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	s.headers = req.Header.Clone()
	if s.err != nil {
		return s.err
	}
	req.Header.Set("X-Test-Signature", "signed")
	return nil
}

func (s *recordingSigner) snapshot() (int, http.Header) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls, s.headers
}

func fixedResolver(endpoint string, calls *int32) func(context.Context, string) (string, error) {
	return func(_ context.Context, did string) (string, error) {
		if calls != nil {
			*calls++
		}
		return endpoint, nil
	}
}

func failingResolver(t *testing.T) func(context.Context, string) (string, error) {
	return func(context.Context, string) (string, error) {
		t.Error("resolver must not be called for bearer requests")
		return "", errors.New("unexpected resolve")
	}
}

func bearerAccount(pds, token string) Account {
	return Account{DID: ownerDID, PDS: pds, AccessJWT: token}
}

func decodeBody(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var decoded map[string]any
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("decode request body %q: %v", body, err)
	}
	return decoded
}

func TestCreateSpace(t *testing.T) {
	server, fake := newFakePDS(t, func(capturedRequest) (int, string) {
		return http.StatusOK, fmt.Sprintf(`{"uri":%q}`, spaceURI)
	})

	client := &Client{HTTP: testHTTPClient(), Resolve: failingResolver(t)}
	uri, err := client.CreateSpace(context.Background(), bearerAccount(server.URL, ownerToken), spaceType)
	if err != nil {
		t.Fatalf("CreateSpace: %v", err)
	}
	if uri != spaceURI {
		t.Fatalf("uri = %q, want %q", uri, spaceURI)
	}

	if fake.count() != 1 {
		t.Fatalf("requests = %d, want 1", fake.count())
	}
	request := fake.last(t)
	if request.Method != http.MethodPost {
		t.Errorf("method = %s, want POST", request.Method)
	}
	if want := "/xrpc/com.atproto.simplespace.createSpace"; request.Path != want {
		t.Errorf("path = %q, want %q", request.Path, want)
	}
	if got, want := request.Header.Get("Authorization"), "Bearer "+ownerToken; got != want {
		t.Errorf("Authorization = %q, want %q", got, want)
	}
	if got := request.Header.Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type = %q", got)
	}
	body := decodeBody(t, request.Body)
	if body["spaceType"] != spaceType {
		t.Errorf("spaceType = %v", body["spaceType"])
	}
	for _, field := range []string{"readPolicy", "writePolicy"} {
		policy, ok := body[field].(map[string]any)
		if !ok || policy["$type"] != "com.atproto.simplespace.defs#memberListPolicy" {
			t.Errorf("%s = %v", field, body[field])
		}
	}
	appAccess, ok := body["appAccess"].(map[string]any)
	if !ok || appAccess["$type"] != "com.atproto.simplespace.defs#open" {
		t.Errorf("appAccess = %v", body["appAccess"])
	}
	if len(body) != 4 {
		t.Errorf("body keys = %v", body)
	}
}

func TestPutMemberAndDeleteSpace(t *testing.T) {
	server, fake := newFakePDS(t, func(capturedRequest) (int, string) {
		return http.StatusOK, `{}`
	})
	client := &Client{HTTP: testHTTPClient(), Resolve: failingResolver(t)}
	owner := bearerAccount(server.URL, ownerToken)

	if err := client.PutMember(context.Background(), owner, spaceURI, memberDID, true, false); err != nil {
		t.Fatalf("PutMember: %v", err)
	}
	put := fake.last(t)
	if want := "/xrpc/com.atproto.simplespace.putMember"; put.Path != want {
		t.Errorf("path = %q, want %q", put.Path, want)
	}
	if got := put.Header.Get("Authorization"); got != "Bearer "+ownerToken {
		t.Errorf("Authorization = %q", got)
	}
	putBody := decodeBody(t, put.Body)
	if putBody["space"] != spaceURI || putBody["did"] != memberDID || putBody["read"] != true || putBody["write"] != false {
		t.Errorf("putMember body = %v", putBody)
	}

	if err := client.DeleteSpace(context.Background(), owner, spaceURI); err != nil {
		t.Fatalf("DeleteSpace: %v", err)
	}
	del := fake.last(t)
	if want := "/xrpc/com.atproto.simplespace.deleteSpace"; del.Path != want {
		t.Errorf("path = %q, want %q", del.Path, want)
	}
	delBody := decodeBody(t, del.Body)
	if delBody["space"] != spaceURI || len(delBody) != 1 {
		t.Errorf("deleteSpace body = %v", delBody)
	}
}

func TestListMembers(t *testing.T) {
	server, fake := newFakePDS(t, func(capturedRequest) (int, string) {
		return http.StatusOK, `{"members":[{"did":"did:plc:member","read":true,"write":false}],"cursor":"next-page"}`
	})
	client := &Client{HTTP: testHTTPClient(), Resolve: failingResolver(t)}

	members, cursor, err := client.ListMembers(context.Background(), bearerAccount(server.URL, ownerToken), spaceURI, "page-2")
	if err != nil {
		t.Fatalf("ListMembers: %v", err)
	}
	if cursor != "next-page" {
		t.Errorf("cursor = %q", cursor)
	}
	if len(members) != 1 || members[0].DID != memberDID || !members[0].Read || members[0].Write {
		t.Errorf("members = %+v", members)
	}
	request := fake.last(t)
	if request.Method != http.MethodGet {
		t.Errorf("method = %s, want GET", request.Method)
	}
	if request.Query.Get("space") != spaceURI || request.Query.Get("cursor") != "page-2" {
		t.Errorf("query = %v", request.Query)
	}
	if got := request.Header.Get("Authorization"); got != "Bearer "+ownerToken {
		t.Errorf("Authorization = %q", got)
	}
}

func TestUploadBlob(t *testing.T) {
	const blobJSON = `{"blob":{"$type":"blob","ref":{"$link":"bafyblob"},"mimeType":"video/mp4","size":9}}`
	server, fake := newFakePDS(t, func(capturedRequest) (int, string) {
		return http.StatusOK, blobJSON
	})
	client := &Client{HTTP: testHTTPClient(), Resolve: failingResolver(t)}

	blob, err := client.UploadBlob(context.Background(), bearerAccount(server.URL, ownerToken), "video/mp4", strings.NewReader("blob-data"), 9)
	if err != nil {
		t.Fatalf("UploadBlob: %v", err)
	}
	if blob.Ref.Link != "bafyblob" || blob.MimeType != "video/mp4" || blob.Size != 9 {
		t.Errorf("blob = %+v", blob)
	}
	request := fake.last(t)
	if want := "/xrpc/com.atproto.repo.uploadBlob"; request.Path != want {
		t.Errorf("path = %q, want %q", request.Path, want)
	}
	if got := request.Header.Get("Content-Type"); got != "video/mp4" {
		t.Errorf("Content-Type = %q", got)
	}
	if got := request.Header.Get("Authorization"); got != "Bearer "+ownerToken {
		t.Errorf("Authorization = %q", got)
	}
	if string(request.Body) != "blob-data" {
		t.Errorf("body = %q", request.Body)
	}
	if request.ContentLength != 9 {
		t.Errorf("ContentLength = %d, want 9", request.ContentLength)
	}

	// Unknown size must not be fabricated.
	streamed := struct{ io.Reader }{strings.NewReader("streamed")}
	if _, err := client.UploadBlob(context.Background(), bearerAccount(server.URL, ownerToken), "video/mp4", streamed, -1); err != nil {
		t.Fatalf("UploadBlob unknown size: %v", err)
	}
	if got := fake.last(t).ContentLength; got != -1 {
		t.Errorf("ContentLength = %d, want -1", got)
	}
}

func TestCreateRecordOmitsEmptyRKey(t *testing.T) {
	server, fake := newFakePDS(t, func(capturedRequest) (int, string) {
		return http.StatusOK, `{"uri":"at://did:plc:owner/space/org.example.family/abc/app.bsky.feed.post/1","cid":"bafyrecord"}`
	})
	client := &Client{HTTP: testHTTPClient(), Resolve: failingResolver(t)}
	author := bearerAccount(server.URL, ownerToken)

	ref, err := client.CreateRecord(context.Background(), author, spaceURI, "app.bsky.feed.post", "", map[string]any{"text": "hi"})
	if err != nil {
		t.Fatalf("CreateRecord: %v", err)
	}
	if ref.CID != "bafyrecord" || !strings.HasSuffix(ref.URI, "/app.bsky.feed.post/1") {
		t.Errorf("ref = %+v", ref)
	}
	request := fake.last(t)
	if want := "/xrpc/com.atproto.space.createRecord"; request.Path != want {
		t.Errorf("path = %q, want %q", request.Path, want)
	}
	if got := request.Header.Get("Authorization"); got != "Bearer "+ownerToken {
		t.Errorf("Authorization = %q", got)
	}
	body := decodeBody(t, request.Body)
	if body["space"] != spaceURI || body["repo"] != ownerDID || body["collection"] != "app.bsky.feed.post" {
		t.Errorf("body = %v", body)
	}
	if _, ok := body["rkey"]; ok {
		t.Errorf("rkey must be omitted when empty: %v", body)
	}
	if _, ok := body["validate"]; ok {
		t.Errorf("validate must not be sent: %v", body)
	}
	record, ok := body["record"].(map[string]any)
	if !ok || record["text"] != "hi" {
		t.Errorf("record = %v", body["record"])
	}

	if _, err := client.CreateRecord(context.Background(), author, spaceURI, "app.bsky.feed.post", "2", map[string]any{"text": "two"}); err != nil {
		t.Fatalf("CreateRecord with rkey: %v", err)
	}
	if got := decodeBody(t, fake.last(t).Body)["rkey"]; got != "2" {
		t.Errorf("rkey = %v", got)
	}
}

func TestGetSpaceCredential(t *testing.T) {
	viewerServer, viewerFake := newFakePDS(t, func(request capturedRequest) (int, string) {
		if want := "/xrpc/com.atproto.space.getDelegationToken"; request.Path != want {
			t.Errorf("viewer path = %q, want %q", request.Path, want)
		}
		return http.StatusOK, `{"token":"delegation-token"}`
	})
	spaceHostServer, spaceHostFake := newFakePDS(t, func(request capturedRequest) (int, string) {
		if want := "/xrpc/com.atproto.space.getSpaceCredential"; request.Path != want {
			t.Errorf("space host path = %q, want %q", request.Path, want)
		}
		return http.StatusOK, `{"credential":"space-credential"}`
	})

	var resolveCalls int32
	client := &Client{
		HTTP: testHTTPClient(),
		Resolve: func(_ context.Context, did string) (string, error) {
			resolveCalls++
			if did != ownerDID {
				t.Errorf("resolved %q, want space owner %q", did, ownerDID)
			}
			return spaceHostServer.URL, nil
		},
	}

	signer := &recordingSigner{}
	credential, err := client.GetSpaceCredential(context.Background(), viewerAccount(viewerServer.URL), spaceURI, signer)
	if err != nil {
		t.Fatalf("GetSpaceCredential: %v", err)
	}
	if credential.space != spaceURI || credential.token != "space-credential" || credential.signer != signer {
		t.Errorf("credential = %+v", credential)
	}
	if resolveCalls != 1 {
		t.Errorf("resolve calls = %d, want 1", resolveCalls)
	}

	delegation := viewerFake.last(t)
	if delegation.Method != http.MethodGet {
		t.Errorf("delegation method = %s", delegation.Method)
	}
	if got := delegation.Query.Get("space"); got != spaceURI {
		t.Errorf("delegation space = %q", got)
	}
	if got := delegation.Header.Get("Authorization"); got != "Bearer viewer-token" {
		t.Errorf("delegation Authorization = %q", got)
	}

	exchange := spaceHostFake.last(t)
	if exchange.Method != http.MethodPost {
		t.Errorf("exchange method = %s, want POST", exchange.Method)
	}
	if got := exchange.Header.Get("Authorization"); got != "Bearer delegation-token" {
		t.Errorf("exchange Authorization = %q", got)
	}
	if got := exchange.Header.Get("Atproto-Space-Audience"); got != "" {
		t.Errorf("exchange must not send audience header, got %q", got)
	}
	if got := exchange.Header.Get("Content-Type"); got != "application/json" {
		t.Errorf("exchange Content-Type = %q", got)
	}
	if got := decodeBody(t, exchange.Body)["space"]; got != spaceURI {
		t.Errorf("exchange body space = %v", got)
	}
	if calls, headers := signer.snapshot(); calls != 1 || headers.Get("Authorization") != "Bearer delegation-token" {
		t.Errorf("signer calls = %d, authorization = %q", calls, headers.Get("Authorization"))
	}
	if got := exchange.Header.Get("X-Test-Signature"); got != "signed" {
		t.Errorf("signed request did not reach the space host")
	}
}

func viewerAccount(pds string) Account {
	return Account{DID: viewerDID, PDS: pds, AccessJWT: "viewer-token"}
}

func TestGetSpaceCredentialDenied(t *testing.T) {
	viewerServer, _ := newFakePDS(t, func(capturedRequest) (int, string) {
		return http.StatusOK, `{"token":"delegation-token"}`
	})
	spaceHostServer, spaceHostFake := newFakePDS(t, func(capturedRequest) (int, string) {
		return http.StatusForbidden, `{"error":"UserNotAuthorized"}`
	})
	repoServer, repoFake := newFakePDS(t, func(capturedRequest) (int, string) {
		return http.StatusOK, `{"uri":"at://x","cid":"y","value":{}}`
	})
	client := &Client{
		HTTP: testHTTPClient(),
		Resolve: func(_ context.Context, did string) (string, error) {
			if did == ownerDID {
				return spaceHostServer.URL, nil
			}
			return repoServer.URL, nil
		},
	}

	credential, err := client.GetSpaceCredential(context.Background(), viewerAccount(viewerServer.URL), spaceURI, &recordingSigner{})
	if err == nil {
		t.Fatal("expected an error")
	}
	if !errors.Is(err, ErrForbidden) {
		t.Errorf("error = %v, want ErrForbidden", err)
	}
	if credential != (Credential{}) {
		t.Errorf("credential = %+v, want zero value", credential)
	}
	if spaceHostFake.count() != 1 {
		t.Errorf("space host requests = %d, want 1", spaceHostFake.count())
	}

	if _, err := client.GetRecord(context.Background(), credential, repoDID, "app.bsky.feed.post", "1", nil); err == nil {
		t.Fatal("expected an error for an unusable credential")
	}
	if repoFake.count() != 0 {
		t.Errorf("repo requests = %d, want 0", repoFake.count())
	}
}

func TestGetSpaceCredentialValidation(t *testing.T) {
	server, _ := newFakePDS(t, func(capturedRequest) (int, string) {
		return http.StatusOK, `{"token":"delegation-token","credential":"space-credential"}`
	})
	client := &Client{HTTP: testHTTPClient(), Resolve: fixedResolver(server.URL, nil)}
	viewer := viewerAccount(server.URL)

	tests := []struct {
		name   string
		client *Client
		viewer Account
		space  string
		signer RequestSigner
	}{
		{name: "nil signer", client: client, viewer: viewer, space: spaceURI, signer: nil},
		{name: "no at prefix", client: client, viewer: viewer, space: "did:plc:owner/space/x/y", signer: &recordingSigner{}},
		{name: "no space segment", client: client, viewer: viewer, space: "at://did:plc:owner/record/x/y", signer: &recordingSigner{}},
		{name: "owner not a did", client: client, viewer: viewer, space: "at://owner/space/x/y", signer: &recordingSigner{}},
		{name: "too short", client: client, viewer: viewer, space: "at://did:plc:owner/space/x", signer: &recordingSigner{}},
		{name: "empty viewer pds", client: client, viewer: viewerAccount(""), space: spaceURI, signer: &recordingSigner{}},
		{name: "http viewer pds", client: client, viewer: viewerAccount("http://127.0.0.1:1"), space: spaceURI, signer: &recordingSigner{}},
		{name: "no resolver", client: &Client{HTTP: testHTTPClient()}, viewer: viewer, space: spaceURI, signer: &recordingSigner{}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := test.client.GetSpaceCredential(context.Background(), test.viewer, test.space, test.signer); err == nil {
				t.Fatal("expected an error")
			}
		})
	}

	t.Run("resolver failure", func(t *testing.T) {
		broken := &Client{
			HTTP: testHTTPClient(),
			Resolve: func(context.Context, string) (string, error) {
				return "", errors.New("boom")
			},
		}
		if _, err := broken.GetSpaceCredential(context.Background(), viewer, spaceURI, &recordingSigner{}); err == nil {
			t.Fatal("expected an error")
		}
	})

	t.Run("empty delegation token", func(t *testing.T) {
		empty, _ := newFakePDS(t, func(capturedRequest) (int, string) {
			return http.StatusOK, `{"token":""}`
		})
		emptyClient := &Client{HTTP: testHTTPClient(), Resolve: fixedResolver(server.URL, nil)}
		if _, err := emptyClient.GetSpaceCredential(context.Background(), viewerAccount(empty.URL), spaceURI, &recordingSigner{}); err == nil {
			t.Fatal("expected an error")
		}
	})

	t.Run("empty credential", func(t *testing.T) {
		empty, _ := newFakePDS(t, func(capturedRequest) (int, string) {
			return http.StatusOK, `{"credential":""}`
		})
		emptyClient := &Client{HTTP: testHTTPClient(), Resolve: fixedResolver(empty.URL, nil)}
		if _, err := emptyClient.GetSpaceCredential(context.Background(), viewer, spaceURI, &recordingSigner{}); err == nil {
			t.Fatal("expected an error")
		}
	})
}

func spaceCredential(t *testing.T, signer RequestSigner) Credential {
	t.Helper()
	return Credential{space: spaceURI, token: "space-credential", signer: signer}
}

func TestGetRecord(t *testing.T) {
	server, fake := newFakePDS(t, func(capturedRequest) (int, string) {
		return http.StatusOK, `{"uri":"at://did:plc:repo/app.bsky.feed.post/1","cid":"bafyrecord","value":{"text":"hello space"}}`
	})
	signer := &recordingSigner{}
	client := &Client{HTTP: testHTTPClient(), Resolve: fixedResolver(server.URL, nil)}

	var value struct {
		Text string `json:"text"`
	}
	ref, err := client.GetRecord(context.Background(), spaceCredential(t, signer), repoDID, "app.bsky.feed.post", "1", &value)
	if err != nil {
		t.Fatalf("GetRecord: %v", err)
	}
	if ref.URI != "at://did:plc:repo/app.bsky.feed.post/1" || ref.CID != "bafyrecord" {
		t.Errorf("ref = %+v", ref)
	}
	if value.Text != "hello space" {
		t.Errorf("value = %+v", value)
	}

	request := fake.last(t)
	if request.Method != http.MethodGet {
		t.Errorf("method = %s, want GET", request.Method)
	}
	if want := "/xrpc/com.atproto.space.getRecord"; request.Path != want {
		t.Errorf("path = %q, want %q", request.Path, want)
	}
	if got := request.Query.Get("space"); got != spaceURI {
		t.Errorf("space = %q", got)
	}
	if got := request.Query.Get("repo"); got != repoDID {
		t.Errorf("repo = %q", got)
	}
	if got := request.Query.Get("collection"); got != "app.bsky.feed.post" {
		t.Errorf("collection = %q", got)
	}
	if got := request.Query.Get("rkey"); got != "1" {
		t.Errorf("rkey = %q", got)
	}
	if got, want := request.Header.Get("Authorization"), "ATPROTO-SPACE space-credential"; got != want {
		t.Errorf("Authorization = %q, want %q", got, want)
	}
	if got := request.Header.Get("Atproto-Space-Audience"); got != repoDID {
		t.Errorf("audience = %q, want %q", got, repoDID)
	}
	if got := request.Header.Get("Range"); got != "" {
		t.Errorf("unexpected Range header %q", got)
	}
	if calls, headers := signer.snapshot(); calls != 1 || headers.Get("Authorization") != "ATPROTO-SPACE space-credential" || headers.Get("Atproto-Space-Audience") != repoDID {
		t.Errorf("signer saw calls = %d, headers = %v", calls, headers)
	}
	if got := request.Header.Get("X-Test-Signature"); got != "signed" {
		t.Errorf("signature header = %q", got)
	}
}

func TestListRecordsParsesURIs(t *testing.T) {
	const body = `{
		"records":[
			{"uri":"at://did:plc:owner/space/org.example.family/abc/app.bsky.feed.post/one","cid":"cid-one","value":{"text":"one"}},
			{"uri":"at://did:plc:repo/app.bsky.feed.post/two","cid":"cid-two","value":{"text":"two"}},
			{"uri":"ignored","cid":"cid-three","collection":"app.bsky.feed.post","rkey":"three","value":{"text":"three"}}
		],
		"cursor":"next"
	}`
	server, fake := newFakePDS(t, func(capturedRequest) (int, string) {
		return http.StatusOK, body
	})
	client := &Client{HTTP: testHTTPClient(), Resolve: fixedResolver(server.URL, nil)}

	records, cursor, err := client.ListRecords(context.Background(), spaceCredential(t, &recordingSigner{}), repoDID, "app.bsky.feed.post", "cursor-1")
	if err != nil {
		t.Fatalf("ListRecords: %v", err)
	}
	if cursor != "next" {
		t.Errorf("cursor = %q", cursor)
	}
	if len(records) != 3 {
		t.Fatalf("records = %d, want 3", len(records))
	}
	for i, want := range []struct{ collection, rkey, cid string }{
		{"app.bsky.feed.post", "one", "cid-one"},
		{"app.bsky.feed.post", "two", "cid-two"},
		{"app.bsky.feed.post", "three", "cid-three"},
	} {
		got := records[i]
		if got.Collection != want.collection || got.RKey != want.rkey || got.CID != want.cid {
			t.Errorf("record %d = %+v, want %+v", i, got, want)
		}
		var value struct {
			Text string `json:"text"`
		}
		if err := json.Unmarshal(got.Value, &value); err != nil {
			t.Errorf("record %d value: %v", i, err)
		}
	}

	request := fake.last(t)
	if got := request.Query.Get("collection"); got != "app.bsky.feed.post" {
		t.Errorf("collection = %q", got)
	}
	if got := request.Query.Get("cursor"); got != "cursor-1" {
		t.Errorf("cursor = %q", got)
	}
	if got, want := request.Header.Get("Authorization"), "ATPROTO-SPACE space-credential"; got != want {
		t.Errorf("Authorization = %q", got)
	}
}

func TestListRecordsWithoutCollectionOrCursor(t *testing.T) {
	server, fake := newFakePDS(t, func(capturedRequest) (int, string) {
		return http.StatusOK, `{"records":[]}`
	})
	client := &Client{HTTP: testHTTPClient(), Resolve: fixedResolver(server.URL, nil)}

	records, cursor, err := client.ListRecords(context.Background(), spaceCredential(t, &recordingSigner{}), repoDID, "", "")
	if err != nil {
		t.Fatalf("ListRecords: %v", err)
	}
	if len(records) != 0 || cursor != "" {
		t.Errorf("records = %v, cursor = %q", records, cursor)
	}
	request := fake.last(t)
	if _, ok := request.Query["collection"]; ok {
		t.Errorf("collection must be omitted: %v", request.Query)
	}
	if _, ok := request.Query["cursor"]; ok {
		t.Errorf("cursor must be omitted: %v", request.Query)
	}
}

func TestGetBlob(t *testing.T) {
	const blob = "blob-bytes"
	server, fake := newFakePDS(t, func(capturedRequest) (int, string) {
		return http.StatusOK, blob
	})
	client := &Client{HTTP: testHTTPClient(), Resolve: fixedResolver(server.URL, nil)}

	body, size, err := client.GetBlob(context.Background(), spaceCredential(t, &recordingSigner{}), repoDID, "bafyblob")
	if err != nil {
		t.Fatalf("GetBlob: %v", err)
	}
	defer body.Close()
	data, err := io.ReadAll(body)
	if err != nil {
		t.Fatalf("read blob: %v", err)
	}
	if string(data) != blob {
		t.Errorf("blob = %q", data)
	}
	if size != int64(len(blob)) {
		t.Errorf("size = %d, want %d", size, len(blob))
	}

	request := fake.last(t)
	if want := "/xrpc/com.atproto.space.getBlob"; request.Path != want {
		t.Errorf("path = %q, want %q", request.Path, want)
	}
	if got := request.Query.Get("cid"); got != "bafyblob" {
		t.Errorf("cid = %q", got)
	}
	if got := request.Query.Get("space"); got != spaceURI {
		t.Errorf("space = %q", got)
	}
	if got := request.Query.Get("repo"); got != repoDID {
		t.Errorf("repo = %q", got)
	}
	for _, header := range []string{"Range", "If-Range"} {
		if got := request.Header.Get(header); got != "" {
			t.Errorf("%s header must not be sent, got %q", header, got)
		}
	}
	if got, want := request.Header.Get("Authorization"), "ATPROTO-SPACE space-credential"; got != want {
		t.Errorf("Authorization = %q", got)
	}
	if got := request.Header.Get("Atproto-Space-Audience"); got != repoDID {
		t.Errorf("audience = %q", got)
	}
	if got := request.Header.Get("X-Test-Signature"); got != "signed" {
		t.Errorf("signature header = %q", got)
	}
}

func TestGetBlobUnknownLength(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "chunk")
		w.(http.Flusher).Flush()
		_, _ = io.WriteString(w, "ed")
	}))
	t.Cleanup(server.Close)
	client := &Client{HTTP: testHTTPClient(), Resolve: fixedResolver(server.URL, nil)}

	body, size, err := client.GetBlob(context.Background(), spaceCredential(t, &recordingSigner{}), repoDID, "bafyblob")
	if err != nil {
		t.Fatalf("GetBlob: %v", err)
	}
	defer body.Close()
	if size != -1 {
		t.Errorf("size = %d, want -1 for unknown length", size)
	}
	data, err := io.ReadAll(body)
	if err != nil {
		t.Fatalf("read blob: %v", err)
	}
	if string(data) != "chunked" {
		t.Errorf("blob = %q", data)
	}
}

func TestGetBlobError(t *testing.T) {
	server, _ := newFakePDS(t, func(capturedRequest) (int, string) {
		return http.StatusNotFound, `{"error":"BlobNotFound"}`
	})
	client := &Client{HTTP: testHTTPClient(), Resolve: fixedResolver(server.URL, nil)}

	body, _, err := client.GetBlob(context.Background(), spaceCredential(t, &recordingSigner{}), repoDID, "bafyblob")
	if body != nil {
		t.Errorf("body = %v, want nil", body)
	}
	if !errors.Is(err, ErrNotFound) {
		t.Errorf("error = %v, want ErrNotFound", err)
	}
}

func TestSpaceReadValidation(t *testing.T) {
	server, fake := newFakePDS(t, func(capturedRequest) (int, string) {
		return http.StatusOK, `{"records":[]}`
	})
	client := &Client{HTTP: testHTTPClient(), Resolve: fixedResolver(server.URL, nil)}

	t.Run("zero credential", func(t *testing.T) {
		if _, err := client.GetRecord(context.Background(), Credential{}, repoDID, "app.bsky.feed.post", "1", nil); err == nil {
			t.Fatal("expected an error")
		}
	})
	t.Run("missing signer", func(t *testing.T) {
		cred := Credential{space: spaceURI, token: "token"}
		if _, _, err := client.ListRecords(context.Background(), cred, repoDID, "", ""); err == nil {
			t.Fatal("expected an error")
		}
	})
	t.Run("missing token", func(t *testing.T) {
		cred := Credential{space: spaceURI, signer: &recordingSigner{}}
		if _, err := client.GetRecord(context.Background(), cred, repoDID, "app.bsky.feed.post", "1", nil); err == nil {
			t.Fatal("expected an error")
		}
	})
	t.Run("invalid repo did", func(t *testing.T) {
		if _, err := client.GetRecord(context.Background(), spaceCredential(t, &recordingSigner{}), "repo", "app.bsky.feed.post", "1", nil); err == nil {
			t.Fatal("expected an error")
		}
	})
	t.Run("missing resolver", func(t *testing.T) {
		noResolver := &Client{HTTP: testHTTPClient()}
		if _, err := noResolver.GetRecord(context.Background(), spaceCredential(t, &recordingSigner{}), repoDID, "app.bsky.feed.post", "1", nil); err == nil {
			t.Fatal("expected an error")
		}
	})
	t.Run("resolver returns non-https", func(t *testing.T) {
		bad := &Client{HTTP: testHTTPClient(), Resolve: fixedResolver("http://pds.example.com", nil)}
		if _, err := bad.GetRecord(context.Background(), spaceCredential(t, &recordingSigner{}), repoDID, "app.bsky.feed.post", "1", nil); err == nil {
			t.Fatal("expected an error")
		}
	})
	t.Run("signer error", func(t *testing.T) {
		signer := &recordingSigner{err: errors.New("cannot sign")}
		if _, err := client.GetRecord(context.Background(), spaceCredential(t, signer), repoDID, "app.bsky.feed.post", "1", nil); err == nil {
			t.Fatal("expected an error")
		}
	})
	if fake.count() != 0 {
		t.Errorf("requests = %d, want 0", fake.count())
	}
}

func TestBearerCallsRejectInvalidAccounts(t *testing.T) {
	server, fake := newFakePDS(t, func(capturedRequest) (int, string) {
		return http.StatusOK, `{"uri":"at://x"}`
	})
	client := &Client{HTTP: testHTTPClient(), Resolve: failingResolver(t)}

	accounts := []Account{
		{DID: "", PDS: server.URL, AccessJWT: ownerToken},
		{DID: ownerDID, PDS: "", AccessJWT: ownerToken},
		{DID: ownerDID, PDS: server.URL, AccessJWT: ""},
		{DID: ownerDID, PDS: "http://127.0.0.1:1", AccessJWT: ownerToken},
		{DID: ownerDID, PDS: server.URL + "/path", AccessJWT: ownerToken},
		{DID: ownerDID, PDS: server.URL + "?x=1", AccessJWT: ownerToken},
	}
	for _, account := range accounts {
		if _, err := client.CreateSpace(context.Background(), account, spaceType); err == nil {
			t.Errorf("expected an error for account %+v", account)
		}
		if err := client.DeleteSpace(context.Background(), account, spaceURI); err == nil {
			t.Errorf("expected an error for account %+v", account)
		}
		if _, _, err := client.ListMembers(context.Background(), account, spaceURI, ""); err == nil {
			t.Errorf("expected an error for account %+v", account)
		}
		if _, err := client.UploadBlob(context.Background(), account, "video/mp4", strings.NewReader("x"), 1); err == nil {
			t.Errorf("expected an error for account %+v", account)
		}
		if _, err := client.CreateRecord(context.Background(), account, spaceURI, "app.bsky.feed.post", "", map[string]any{}); err == nil {
			t.Errorf("expected an error for account %+v", account)
		}
	}
	if fake.count() != 0 {
		t.Errorf("requests = %d, want 0", fake.count())
	}
}

func TestErrorMapping(t *testing.T) {
	mapped := []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{name: "401", status: http.StatusUnauthorized, body: `{"error":"AuthenticationRequired"}`, want: ErrUnauthorized},
		{name: "403", status: http.StatusForbidden, body: `{"error":"Forbidden"}`, want: ErrForbidden},
		{name: "404", status: http.StatusNotFound, body: `{"error":"NotFound"}`, want: ErrNotFound},
		{name: "400 UserNotAuthorized", status: http.StatusBadRequest, body: `{"error":"UserNotAuthorized"}`, want: ErrForbidden},
		{name: "400 AppNotAuthorized", status: http.StatusBadRequest, body: `{"error":"AppNotAuthorized"}`, want: ErrForbidden},
		{name: "400 NotAuthorized", status: http.StatusBadRequest, body: `{"error":"NotAuthorized"}`, want: ErrForbidden},
		{name: "400 BlobNotFound", status: http.StatusBadRequest, body: `{"error":"BlobNotFound"}`, want: ErrNotFound},
		{name: "400 RecordNotFound", status: http.StatusBadRequest, body: `{"error":"RecordNotFound"}`, want: ErrNotFound},
		{name: "400 SpaceNotFound", status: http.StatusBadRequest, body: `{"error":"SpaceNotFound"}`, want: ErrNotFound},
		{name: "400 SpaceDeleted", status: http.StatusBadRequest, body: `{"error":"SpaceDeleted"}`, want: ErrNotFound},
	}
	for _, test := range mapped {
		t.Run(test.name, func(t *testing.T) {
			server, _ := newFakePDS(t, func(capturedRequest) (int, string) {
				return test.status, test.body
			})
			client := &Client{HTTP: testHTTPClient(), Resolve: fixedResolver(server.URL, nil)}
			err := client.DeleteSpace(context.Background(), bearerAccount(server.URL, ownerToken), spaceURI)
			if !errors.Is(err, test.want) {
				t.Fatalf("error = %v, want %v", err, test.want)
			}
			var xerr *XRPCError
			if !errors.As(err, &xerr) || xerr.Status != test.status {
				t.Fatalf("error = %v, want *XRPCError with status %d", err, test.status)
			}
		})
	}

	unmapped := []struct {
		name   string
		status int
		body   string
	}{
		{name: "400 InvalidRequest", status: http.StatusBadRequest, body: `{"error":"InvalidRequest","message":"raw-upstream-secret-token"}`},
		{name: "400 unknown name", status: http.StatusBadRequest, body: `{"error":"SomethingElse"}`},
		{name: "500", status: http.StatusInternalServerError, body: `{"error":"InternalServerError","message":"raw-upstream-secret-token"}`},
		{name: "non json", status: http.StatusBadGateway, body: `not json`},
	}
	for _, test := range unmapped {
		t.Run(test.name, func(t *testing.T) {
			server, _ := newFakePDS(t, func(capturedRequest) (int, string) {
				return test.status, test.body
			})
			client := &Client{HTTP: testHTTPClient(), Resolve: fixedResolver(server.URL, nil)}
			err := client.DeleteSpace(context.Background(), bearerAccount(server.URL, ownerToken), spaceURI)
			if err == nil {
				t.Fatal("expected an error")
			}
			if errors.Is(err, ErrUnauthorized) || errors.Is(err, ErrForbidden) || errors.Is(err, ErrNotFound) {
				t.Errorf("error must not be mapped: %v", err)
			}
			var xerr *XRPCError
			if !errors.As(err, &xerr) || xerr.Status != test.status {
				t.Errorf("error = %v, want *XRPCError with status %d", err, test.status)
			}
			if strings.Contains(err.Error(), "raw-upstream-secret-token") {
				t.Errorf("error leaks upstream message: %v", err)
			}
		})
	}
}

func TestRemoveMember(t *testing.T) {
	server, fake := newFakePDS(t, func(capturedRequest) (int, string) {
		return http.StatusOK, `{}`
	})
	client := &Client{HTTP: testHTTPClient(), Resolve: failingResolver(t)}

	if err := client.RemoveMember(context.Background(), bearerAccount(server.URL, ownerToken), spaceURI, memberDID); err != nil {
		t.Fatalf("RemoveMember: %v", err)
	}

	if fake.count() != 1 {
		t.Fatalf("requests = %d, want 1", fake.count())
	}
	request := fake.last(t)
	if request.Method != http.MethodPost {
		t.Errorf("method = %s, want POST", request.Method)
	}
	if want := "/xrpc/com.atproto.simplespace.removeMember"; request.Path != want {
		t.Errorf("path = %q, want %q", request.Path, want)
	}
	if got, want := request.Header.Get("Authorization"), "Bearer "+ownerToken; got != want {
		t.Errorf("Authorization = %q, want %q", got, want)
	}
	if got := request.Header.Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", got)
	}
	if len(request.Query) != 0 {
		t.Errorf("query = %v, want none", request.Query)
	}
	body := decodeBody(t, request.Body)
	if body["space"] != spaceURI || body["did"] != memberDID {
		t.Errorf("removeMember body = %v", body)
	}
	if len(body) != 2 {
		t.Errorf("removeMember body keys = %v", body)
	}
}

func TestRemoveMemberValidatesArguments(t *testing.T) {
	server, fake := newFakePDS(t, func(capturedRequest) (int, string) {
		return http.StatusOK, `{}`
	})
	client := &Client{HTTP: testHTTPClient(), Resolve: failingResolver(t)}

	if err := client.RemoveMember(context.Background(), bearerAccount(server.URL, ownerToken), "", memberDID); err == nil {
		t.Error("expected empty space to be rejected")
	}
	if err := client.RemoveMember(context.Background(), bearerAccount(server.URL, ownerToken), spaceURI, ""); err == nil {
		t.Error("expected empty member DID to be rejected")
	}

	accounts := []Account{
		{DID: "", PDS: server.URL, AccessJWT: ownerToken},
		{DID: ownerDID, PDS: "", AccessJWT: ownerToken},
		{DID: ownerDID, PDS: server.URL, AccessJWT: ""},
		{DID: ownerDID, PDS: "http://127.0.0.1:1", AccessJWT: ownerToken},
		{DID: ownerDID, PDS: server.URL + "/path", AccessJWT: ownerToken},
	}
	for _, account := range accounts {
		if err := client.RemoveMember(context.Background(), account, spaceURI, memberDID); err == nil {
			t.Errorf("expected an error for account %+v", account)
		}
	}

	if fake.count() != 0 {
		t.Errorf("requests = %d, want 0", fake.count())
	}
}

func TestRemoveMemberErrorMapping(t *testing.T) {
	mapped := []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{name: "401", status: http.StatusUnauthorized, body: `{"error":"AuthenticationRequired"}`, want: ErrUnauthorized},
		{name: "403", status: http.StatusForbidden, body: `{"error":"Forbidden"}`, want: ErrForbidden},
		{name: "404", status: http.StatusNotFound, body: `{"error":"NotFound"}`, want: ErrNotFound},
	}
	for _, test := range mapped {
		t.Run(test.name, func(t *testing.T) {
			server, _ := newFakePDS(t, func(capturedRequest) (int, string) {
				return test.status, test.body
			})
			client := &Client{HTTP: testHTTPClient(), Resolve: failingResolver(t)}
			err := client.RemoveMember(context.Background(), bearerAccount(server.URL, ownerToken), spaceURI, memberDID)
			if !errors.Is(err, test.want) {
				t.Fatalf("error = %v, want %v", err, test.want)
			}
		})
	}

	t.Run("500 does not leak upstream text", func(t *testing.T) {
		server, _ := newFakePDS(t, func(capturedRequest) (int, string) {
			return http.StatusInternalServerError, `{"error":"InternalServerError","message":"raw-upstream-secret-token"}`
		})
		client := &Client{HTTP: testHTTPClient(), Resolve: failingResolver(t)}
		err := client.RemoveMember(context.Background(), bearerAccount(server.URL, ownerToken), spaceURI, memberDID)
		if err == nil {
			t.Fatal("expected an error")
		}
		if errors.Is(err, ErrUnauthorized) || errors.Is(err, ErrForbidden) || errors.Is(err, ErrNotFound) {
			t.Errorf("error must not be mapped: %v", err)
		}
		var xerr *XRPCError
		if !errors.As(err, &xerr) || xerr.Status != http.StatusInternalServerError {
			t.Fatalf("error = %v, want *XRPCError with status 500", err)
		}
		if strings.Contains(err.Error(), "raw-upstream-secret-token") {
			t.Errorf("error leaks upstream message: %v", err)
		}
	})
}

func TestXRPCErrorIs(t *testing.T) {
	tests := []struct {
		err    error
		target error
		want   bool
	}{
		{&XRPCError{Status: 401}, ErrUnauthorized, true},
		{&XRPCError{Status: 401}, ErrForbidden, false},
		{&XRPCError{Status: 403}, ErrForbidden, true},
		{&XRPCError{Status: 400, Name: "SpaceNotFound"}, ErrNotFound, true},
		{&XRPCError{Status: 400, Name: "SpaceDeleted"}, ErrNotFound, true},
		{&XRPCError{Status: 400, Name: "RecordNotFound"}, ErrNotFound, true},
		{&XRPCError{Status: 400, Name: "RepoNotFound"}, ErrNotFound, true},
		{&XRPCError{Status: 400, Name: "InvalidRequest"}, ErrNotFound, false},
		{&XRPCError{Status: 400, Name: "InvalidRequest"}, ErrForbidden, false},
		{&XRPCError{Status: 500}, ErrNotFound, false},
	}
	for _, test := range tests {
		if got := errors.Is(test.err, test.target); got != test.want {
			t.Errorf("errors.Is(%v, %v) = %v, want %v", test.err, test.target, got, test.want)
		}
	}
}

// --- Phase 3 Slice 0b: DeleteRecord and DPoP-bound account XRPC calls ---

// pdsStep is one scripted response of a steppedPDS.
type pdsStep struct {
	status int
	header http.Header
	body   string
}

type steppedPDS struct {
	mu       sync.Mutex
	requests []capturedRequest
}

func (s *steppedPDS) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.requests)
}

func (s *steppedPDS) request(t *testing.T, index int) capturedRequest {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if index >= len(s.requests) {
		t.Fatalf("request %d missing, recorded %d", index, len(s.requests))
	}
	return s.requests[index]
}

// newSteppedPDS serves steps in order, repeating the last one for any extra
// request (so an unexpected retry is visible in the recorded requests).
func newSteppedPDS(t *testing.T, steps ...pdsStep) (*httptest.Server, *steppedPDS) {
	t.Helper()
	if len(steps) == 0 {
		t.Fatal("newSteppedPDS needs at least one step")
	}
	fake := &steppedPDS{}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			t.Errorf("read request body: %v", err)
		}
		fake.mu.Lock()
		index := len(fake.requests)
		fake.requests = append(fake.requests, capturedRequest{
			Method:        r.Method,
			Path:          r.URL.Path,
			Query:         r.URL.Query(),
			Header:        r.Header.Clone(),
			Body:          body,
			ContentLength: r.ContentLength,
		})
		fake.mu.Unlock()

		step := steps[len(steps)-1]
		if index < len(steps) {
			step = steps[index]
		}
		for key, values := range step.header {
			for _, value := range values {
				w.Header().Add(key, value)
			}
		}
		status := step.status
		if status == 0 {
			status = http.StatusOK
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, step.body)
	}))
	t.Cleanup(server.Close)
	return server, fake
}

func nonceStep(status int, nonce, body string) pdsStep {
	header := http.Header{}
	if nonce != "" {
		header.Set("DPoP-Nonce", nonce)
	}
	return pdsStep{status: status, header: header, body: body}
}

func dpopAccount(t *testing.T, pds, token string) (Account, *dpop.Prover) {
	t.Helper()
	key, err := dpop.GenerateKey()
	if err != nil {
		t.Fatalf("dpop.GenerateKey: %v", err)
	}
	prover, err := dpop.NewProver(key)
	if err != nil {
		t.Fatalf("dpop.NewProver: %v", err)
	}
	return Account{DID: ownerDID, PDS: pds, AccessJWT: token, DPoP: prover}, prover
}

// proofClaims decodes the claims of the DPoP proof carried by request.
func proofClaims(t *testing.T, request capturedRequest) map[string]any {
	t.Helper()
	parts := strings.Split(request.Header.Get("DPoP"), ".")
	if len(parts) != 3 {
		t.Fatalf("DPoP proof is not a three-segment JWT: %q", request.Header.Get("DPoP"))
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("decode DPoP payload: %v", err)
	}
	var claims map[string]any
	if err := json.Unmarshal(raw, &claims); err != nil {
		t.Fatalf("decode DPoP claims: %v", err)
	}
	return claims
}

// proofHeader decodes the protected header of the DPoP proof.
func proofHeader(t *testing.T, request capturedRequest) map[string]any {
	t.Helper()
	parts := strings.Split(request.Header.Get("DPoP"), ".")
	if len(parts) != 3 {
		t.Fatalf("DPoP proof is not a three-segment JWT")
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		t.Fatalf("decode DPoP header: %v", err)
	}
	var header map[string]any
	if err := json.Unmarshal(raw, &header); err != nil {
		t.Fatalf("decode DPoP header JSON: %v", err)
	}
	return header
}

func accessTokenHash(token string) string {
	digest := sha256.Sum256([]byte(token))
	return base64.RawURLEncoding.EncodeToString(digest[:])
}

func TestDeleteRecord(t *testing.T) {
	server, fake := newFakePDS(t, func(capturedRequest) (int, string) {
		return http.StatusOK, `{}`
	})
	client := &Client{HTTP: testHTTPClient(), Resolve: failingResolver(t)}

	if err := client.DeleteRecord(context.Background(), bearerAccount(server.URL, ownerToken), spaceURI, "app.bsky.feed.post", "3abc"); err != nil {
		t.Fatalf("DeleteRecord: %v", err)
	}

	if fake.count() != 1 {
		t.Fatalf("requests = %d, want 1", fake.count())
	}
	request := fake.last(t)
	if request.Method != http.MethodPost {
		t.Errorf("method = %s, want POST", request.Method)
	}
	if want := "/xrpc/com.atproto.space.deleteRecord"; request.Path != want {
		t.Errorf("path = %q, want %q", request.Path, want)
	}
	if got, want := request.Header.Get("Authorization"), "Bearer "+ownerToken; got != want {
		t.Errorf("Authorization = %q, want %q", got, want)
	}
	if got := request.Header.Get("DPoP"); got != "" {
		t.Errorf("bearer request must not carry a DPoP proof, got %q", got)
	}
	if got := request.Header.Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type = %q", got)
	}
	if len(request.Query) != 0 {
		t.Errorf("query = %v, want none", request.Query)
	}
	body := decodeBody(t, request.Body)
	want := map[string]any{"space": spaceURI, "repo": ownerDID, "collection": "app.bsky.feed.post", "rkey": "3abc"}
	if len(body) != len(want) {
		t.Errorf("body = %v, want exactly %v", body, want)
	}
	for key, value := range want {
		if body[key] != value {
			t.Errorf("body[%q] = %v, want %v", key, body[key], value)
		}
	}
}

func TestDeleteRecordValidatesArguments(t *testing.T) {
	server, fake := newFakePDS(t, func(capturedRequest) (int, string) {
		return http.StatusOK, `{}`
	})
	client := &Client{HTTP: testHTTPClient(), Resolve: failingResolver(t)}
	owner := bearerAccount(server.URL, ownerToken)

	if err := client.DeleteRecord(context.Background(), owner, "", "app.bsky.feed.post", "1"); err == nil {
		t.Error("expected empty space to be rejected")
	}
	if err := client.DeleteRecord(context.Background(), owner, spaceURI, "", "1"); err == nil {
		t.Error("expected empty collection to be rejected")
	}
	if err := client.DeleteRecord(context.Background(), owner, spaceURI, "app.bsky.feed.post", ""); err == nil {
		t.Error("expected empty rkey to be rejected")
	}

	accounts := []Account{
		{DID: "", PDS: server.URL, AccessJWT: ownerToken},
		{DID: ownerDID, PDS: "", AccessJWT: ownerToken},
		{DID: ownerDID, PDS: server.URL, AccessJWT: ""},
		{DID: ownerDID, PDS: "http://127.0.0.1:1", AccessJWT: ownerToken},
		{DID: ownerDID, PDS: server.URL + "/path", AccessJWT: ownerToken},
	}
	for _, account := range accounts {
		if err := client.DeleteRecord(context.Background(), account, spaceURI, "app.bsky.feed.post", "1"); err == nil {
			t.Errorf("expected an error for account %+v", account)
		}
	}
	if fake.count() != 0 {
		t.Errorf("requests = %d, want 0", fake.count())
	}
}

func TestDeleteRecordErrorMapping(t *testing.T) {
	mapped := []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{name: "401", status: http.StatusUnauthorized, body: `{"error":"AuthenticationRequired"}`, want: ErrUnauthorized},
		{name: "403", status: http.StatusForbidden, body: `{"error":"Forbidden"}`, want: ErrForbidden},
		{name: "404", status: http.StatusNotFound, body: `{"error":"NotFound"}`, want: ErrNotFound},
		{name: "400 RecordNotFound", status: http.StatusBadRequest, body: `{"error":"RecordNotFound"}`, want: ErrNotFound},
		{name: "400 SpaceDeleted", status: http.StatusBadRequest, body: `{"error":"SpaceDeleted"}`, want: ErrNotFound},
		{name: "400 UserNotAuthorized", status: http.StatusBadRequest, body: `{"error":"UserNotAuthorized"}`, want: ErrForbidden},
	}
	for _, test := range mapped {
		t.Run(test.name, func(t *testing.T) {
			server, _ := newFakePDS(t, func(capturedRequest) (int, string) {
				return test.status, test.body
			})
			client := &Client{HTTP: testHTTPClient(), Resolve: failingResolver(t)}
			err := client.DeleteRecord(context.Background(), bearerAccount(server.URL, ownerToken), spaceURI, "app.bsky.feed.post", "1")
			if !errors.Is(err, test.want) {
				t.Fatalf("error = %v, want %v", err, test.want)
			}
		})
	}

	t.Run("500 does not leak upstream text", func(t *testing.T) {
		server, _ := newFakePDS(t, func(capturedRequest) (int, string) {
			return http.StatusInternalServerError, `{"error":"InternalServerError","message":"raw-upstream-secret-token"}`
		})
		client := &Client{HTTP: testHTTPClient(), Resolve: failingResolver(t)}
		err := client.DeleteRecord(context.Background(), bearerAccount(server.URL, ownerToken), spaceURI, "app.bsky.feed.post", "1")
		if err == nil {
			t.Fatal("expected an error")
		}
		if strings.Contains(err.Error(), "raw-upstream-secret-token") {
			t.Errorf("error leaks upstream message: %v", err)
		}
		if errors.Is(err, ErrUnauthorized) {
			t.Errorf("error must not be mapped: %v", err)
		}
	})
}

func TestDeleteRecordDPoP(t *testing.T) {
	server, fake := newSteppedPDS(t,
		pdsStep{status: http.StatusOK, header: http.Header{"Dpop-Nonce": {"rotated"}}, body: `{}`},
		pdsStep{status: http.StatusOK, body: `{}`},
	)
	account, _ := dpopAccount(t, server.URL, "dpop-token")
	client := &Client{HTTP: testHTTPClient(), Resolve: failingResolver(t)}

	if err := client.DeleteRecord(context.Background(), account, spaceURI, "app.bsky.feed.post", "1"); err != nil {
		t.Fatalf("DeleteRecord: %v", err)
	}

	first := fake.request(t, 0)
	if got, want := first.Header.Get("Authorization"), "DPoP dpop-token"; got != want {
		t.Errorf("Authorization = %q, want %q", got, want)
	}
	if first.Header.Get("DPoP") == "" {
		t.Fatal("DPoP proof missing")
	}
	header := proofHeader(t, first)
	if header["typ"] != "dpop+jwt" || header["alg"] != "ES256" {
		t.Errorf("proof header = %v", header)
	}
	jwk, ok := header["jwk"].(map[string]any)
	if !ok || jwk["kty"] != "EC" || jwk["crv"] != "P-256" {
		t.Fatalf("jwk = %v", header["jwk"])
	}
	if _, leaked := jwk["d"]; leaked {
		t.Error("proof header leaks the private scalar")
	}
	claims := proofClaims(t, first)
	if claims["nonce"] != nil {
		t.Errorf("first proof must not carry a nonce, got %v", claims["nonce"])
	}
	if claims["ath"] != accessTokenHash("dpop-token") {
		t.Errorf("ath = %v", claims["ath"])
	}
	if claims["htm"] != "POST" {
		t.Errorf("htm = %v", claims["htm"])
	}
	if want := server.URL + "/xrpc/com.atproto.space.deleteRecord"; claims["htu"] != want {
		t.Errorf("htu = %v, want %v", claims["htu"], want)
	}

	// The nonce issued by the first response is reused without a challenge.
	if err := client.DeleteRecord(context.Background(), account, spaceURI, "app.bsky.feed.post", "2"); err != nil {
		t.Fatalf("DeleteRecord: %v", err)
	}
	second := fake.request(t, 1)
	if got := proofClaims(t, second)["nonce"]; got != "rotated" {
		t.Errorf("second proof nonce = %v, want rotated", got)
	}
	if fake.count() != 2 {
		t.Errorf("requests = %d, want 2", fake.count())
	}
}

func TestDPoPBodylessGetRetriesNonceChallenge(t *testing.T) {
	// The challenge is signalled only through WWW-Authenticate here.
	challenge := nonceStep(http.StatusUnauthorized, "nonce-1", "")
	challenge.header.Set("WWW-Authenticate", `DPoP error="use_dpop_nonce"`)
	server, fake := newSteppedPDS(t, challenge, pdsStep{
		status: http.StatusOK,
		body:   `{"members":[{"did":"did:plc:member","read":true,"write":false}],"cursor":"next"}`,
	})
	account, _ := dpopAccount(t, server.URL, "dpop-token")
	client := &Client{HTTP: testHTTPClient(), Resolve: failingResolver(t)}

	members, cursor, err := client.ListMembers(context.Background(), account, spaceURI, "")
	if err != nil {
		t.Fatalf("ListMembers: %v", err)
	}
	if len(members) != 1 || cursor != "next" {
		t.Fatalf("members = %+v, cursor = %q", members, cursor)
	}
	if fake.count() != 2 {
		t.Fatalf("requests = %d, want 2", fake.count())
	}
	first := fake.request(t, 0)
	second := fake.request(t, 1)
	for i, request := range []capturedRequest{first, second} {
		if request.Method != http.MethodGet {
			t.Errorf("request %d method = %s, want GET", i, request.Method)
		}
		if len(request.Body) != 0 {
			t.Errorf("request %d body = %q, want none", i, request.Body)
		}
		if got := request.Header.Get("Authorization"); got != "DPoP dpop-token" {
			t.Errorf("request %d Authorization = %q", i, got)
		}
		if request.Query.Get("space") != spaceURI {
			t.Errorf("request %d query = %v", i, request.Query)
		}
	}
	if got := proofClaims(t, first)["nonce"]; got != nil {
		t.Errorf("first proof nonce = %v, want none", got)
	}
	if got := proofClaims(t, second)["nonce"]; got != "nonce-1" {
		t.Errorf("retried proof nonce = %v, want nonce-1", got)
	}
	if first.Header.Get("DPoP") == second.Header.Get("DPoP") {
		t.Error("the retry must carry a fresh proof")
	}
	if got := account.DPoP.Nonce(server.URL); got != "nonce-1" {
		t.Errorf("cached nonce = %q", got)
	}
}

func TestDPoPDelegationTokenRetriesNonceChallenge(t *testing.T) {
	challenge := nonceStep(http.StatusUnauthorized, "nonce-2", `{"error":"use_dpop_nonce"}`)
	viewerServer, viewerFake := newSteppedPDS(t, challenge, pdsStep{
		status: http.StatusOK,
		body:   `{"token":"delegation-token"}`,
	})
	spaceHostServer, spaceHostFake := newSteppedPDS(t, pdsStep{
		status: http.StatusOK,
		body:   `{"credential":"space-credential"}`,
	})
	account, _ := dpopAccount(t, viewerServer.URL, "viewer-token")
	client := &Client{HTTP: testHTTPClient(), Resolve: fixedResolver(spaceHostServer.URL, nil)}

	credential, err := client.GetSpaceCredential(context.Background(), account, spaceURI, &recordingSigner{})
	if err != nil {
		t.Fatalf("GetSpaceCredential: %v", err)
	}
	if credential.token != "space-credential" {
		t.Errorf("credential = %+v", credential)
	}
	if viewerFake.count() != 2 {
		t.Fatalf("delegation requests = %d, want 2", viewerFake.count())
	}
	retried := viewerFake.request(t, 1)
	if got := retried.Header.Get("Authorization"); got != "DPoP viewer-token" {
		t.Errorf("retried Authorization = %q", got)
	}
	if got := proofClaims(t, retried)["nonce"]; got != "nonce-2" {
		t.Errorf("retried proof nonce = %v, want nonce-2", got)
	}

	// The credential exchange itself stays Bearer + HTTP message signature.
	exchange := spaceHostFake.request(t, 0)
	if got := exchange.Header.Get("Authorization"); got != "Bearer delegation-token" {
		t.Errorf("exchange Authorization = %q", got)
	}
	if got := exchange.Header.Get("DPoP"); got != "" {
		t.Errorf("exchange must not carry a DPoP proof, got %q", got)
	}
}

func TestDPoPJSONPostReplaysIdenticalBody(t *testing.T) {
	server, fake := newSteppedPDS(t,
		nonceStep(http.StatusUnauthorized, "nonce-3", `{"error":"use_dpop_nonce","message":"raw-upstream-secret-token"}`),
		pdsStep{status: http.StatusOK, body: `{"uri":"at://did:plc:owner/space/org.example.family/abc/app.bsky.feed.post/1","cid":"bafyrecord"}`},
	)
	author, _ := dpopAccount(t, server.URL, "dpop-token")
	client := &Client{HTTP: testHTTPClient(), Resolve: failingResolver(t)}

	ref, err := client.CreateRecord(context.Background(), author, spaceURI, "app.bsky.feed.post", "1", map[string]any{"text": "hi"})
	if err != nil {
		t.Fatalf("CreateRecord: %v", err)
	}
	if ref.CID != "bafyrecord" {
		t.Errorf("ref = %+v", ref)
	}
	if fake.count() != 2 {
		t.Fatalf("requests = %d, want 2", fake.count())
	}
	first := fake.request(t, 0)
	second := fake.request(t, 1)
	if string(first.Body) != string(second.Body) {
		t.Errorf("replayed body differs:\n first = %s\nsecond = %s", first.Body, second.Body)
	}
	if len(first.Body) == 0 {
		t.Error("replayed body is empty")
	}
	if first.ContentLength != second.ContentLength {
		t.Errorf("ContentLength %d != %d", first.ContentLength, second.ContentLength)
	}
	if got := second.Header.Get("Content-Type"); got != "application/json" {
		t.Errorf("retried Content-Type = %q", got)
	}
	if got, want := second.Header.Get("Authorization"), "DPoP dpop-token"; got != want {
		t.Errorf("retried Authorization = %q, want %q", got, want)
	}
	if got := proofClaims(t, second)["nonce"]; got != "nonce-3" {
		t.Errorf("retried proof nonce = %v, want nonce-3", got)
	}
	if first.Header.Get("DPoP") == second.Header.Get("DPoP") {
		t.Error("the retry must carry a fresh proof")
	}
}

func TestDPoPUploadBlobRetriesIdenticalFileBytes(t *testing.T) {
	const blobJSON = `{"blob":{"$type":"blob","ref":{"$link":"bafyblob"},"mimeType":"video/mp4","size":9}}`
	server, fake := newSteppedPDS(t,
		nonceStep(http.StatusUnauthorized, "nonce-4", `{"error":"use_dpop_nonce"}`),
		pdsStep{status: http.StatusOK, body: blobJSON},
	)
	account, _ := dpopAccount(t, server.URL, "dpop-token")
	client := &Client{HTTP: testHTTPClient(), Resolve: failingResolver(t)}

	path := filepath.Join(t.TempDir(), "clip.mp4")
	if err := os.WriteFile(path, []byte("blob-data"), 0o600); err != nil {
		t.Fatalf("write temp blob: %v", err)
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatalf("open temp blob: %v", err)
	}
	defer file.Close()

	blob, err := client.UploadBlob(context.Background(), account, "video/mp4", file, 9)
	if err != nil {
		t.Fatalf("UploadBlob: %v", err)
	}
	if blob.Ref.Link != "bafyblob" {
		t.Errorf("blob = %+v", blob)
	}
	if fake.count() != 2 {
		t.Fatalf("requests = %d, want 2", fake.count())
	}
	first := fake.request(t, 0)
	second := fake.request(t, 1)
	for i, request := range []capturedRequest{first, second} {
		if got := string(request.Body); got != "blob-data" {
			t.Errorf("request %d body = %q, want blob-data", i, got)
		}
		if request.ContentLength != 9 {
			t.Errorf("request %d ContentLength = %d, want 9", i, request.ContentLength)
		}
		if got := request.Header.Get("Content-Type"); got != "video/mp4" {
			t.Errorf("request %d Content-Type = %q", i, got)
		}
		if got := request.Header.Get("Authorization"); got != "DPoP dpop-token" {
			t.Errorf("request %d Authorization = %q", i, got)
		}
	}
	if got := proofClaims(t, second)["nonce"]; got != "nonce-4" {
		t.Errorf("retried proof nonce = %v, want nonce-4", got)
	}

	// The caller's file must survive: net/http closes request bodies, so each
	// attempt has to read through a SectionReader instead of the *os.File.
	if _, err := file.Stat(); err != nil {
		t.Errorf("caller's file was closed: %v", err)
	}
	offset, err := file.Seek(0, io.SeekCurrent)
	if err != nil {
		t.Fatalf("seek caller's file: %v", err)
	}
	if offset != 0 {
		t.Errorf("caller's file offset = %d, want 0", offset)
	}
}

func TestDPoPUploadBlobUnrepeatableReaderReturnsNonceError(t *testing.T) {
	server, fake := newSteppedPDS(t,
		nonceStep(http.StatusUnauthorized, "nonce-5", `{"error":"use_dpop_nonce"}`),
		pdsStep{status: http.StatusOK, body: `{"blob":{"ref":{"$link":"bafyblob"}}}`},
	)
	account, _ := dpopAccount(t, server.URL, "dpop-token")
	client := &Client{HTTP: testHTTPClient(), Resolve: failingResolver(t)}

	streamed := struct{ io.Reader }{strings.NewReader("blob-data")}
	_, err := client.UploadBlob(context.Background(), account, "video/mp4", streamed, 9)
	if !errors.Is(err, dpop.ErrNonceRequired) {
		t.Fatalf("error = %v, want dpop.ErrNonceRequired", err)
	}
	if errors.Is(err, ErrUnauthorized) {
		t.Errorf("a nonce challenge must not surface as ErrUnauthorized: %v", err)
	}
	if fake.count() != 1 {
		t.Errorf("requests = %d, want 1 (no truncated retry)", fake.count())
	}
}

func TestDPoPNonceChallengeWithoutNonceHeaderIsNotUnauthorized(t *testing.T) {
	server, fake := newSteppedPDS(t, pdsStep{
		status: http.StatusUnauthorized,
		body:   `{"error":"use_dpop_nonce"}`,
	})
	account, _ := dpopAccount(t, server.URL, "dpop-token")
	client := &Client{HTTP: testHTTPClient(), Resolve: failingResolver(t)}

	err := client.DeleteRecord(context.Background(), account, spaceURI, "app.bsky.feed.post", "1")
	if !errors.Is(err, dpop.ErrNonceRequired) {
		t.Fatalf("error = %v, want dpop.ErrNonceRequired", err)
	}
	if errors.Is(err, ErrUnauthorized) {
		t.Errorf("callers must not see ErrUnauthorized (it would force a token refresh): %v", err)
	}
	if fake.count() != 1 {
		t.Errorf("requests = %d, want 1", fake.count())
	}
	if got := account.DPoP.Nonce(server.URL); got != "" {
		t.Errorf("cached nonce = %q, want empty", got)
	}
}

func TestDPoPRetryStillChallengedReturnsNonceError(t *testing.T) {
	server, fake := newSteppedPDS(t,
		nonceStep(http.StatusBadRequest, "nonce-6", `{"error":"use_dpop_nonce"}`),
		nonceStep(http.StatusBadRequest, "nonce-7", `{"error":"use_dpop_nonce"}`),
	)
	account, _ := dpopAccount(t, server.URL, "dpop-token")
	client := &Client{HTTP: testHTTPClient(), Resolve: failingResolver(t)}

	_, _, err := client.ListMembers(context.Background(), account, spaceURI, "")
	if !errors.Is(err, dpop.ErrNonceRequired) {
		t.Fatalf("error = %v, want dpop.ErrNonceRequired", err)
	}
	if errors.Is(err, ErrUnauthorized) {
		t.Errorf("error must not be ErrUnauthorized: %v", err)
	}
	if fake.count() != 2 {
		t.Errorf("requests = %d, want exactly 2 (one retry)", fake.count())
	}
}

func TestDPoPAmbiguousNonceHeaderFails(t *testing.T) {
	server, fake := newSteppedPDS(t, pdsStep{
		status: http.StatusOK,
		header: http.Header{"Dpop-Nonce": {"one", "two"}},
		body:   `{}`,
	})
	account, _ := dpopAccount(t, server.URL, "dpop-token")
	client := &Client{HTTP: testHTTPClient(), Resolve: failingResolver(t)}

	err := client.DeleteRecord(context.Background(), account, spaceURI, "app.bsky.feed.post", "1")
	if err == nil {
		t.Fatal("expected an ambiguous nonce header to fail the call")
	}
	if errors.Is(err, ErrUnauthorized) || errors.Is(err, dpop.ErrNonceRequired) {
		t.Errorf("error = %v, want the nonce header failure itself", err)
	}
	if fake.count() != 1 {
		t.Errorf("requests = %d, want 1", fake.count())
	}
	if got := account.DPoP.Nonce(server.URL); got != "" {
		t.Errorf("cached nonce = %q, want empty", got)
	}
}

func TestBearerModeIgnoresDPoPMachinery(t *testing.T) {
	t.Run("success still uses Bearer", func(t *testing.T) {
		server, fake := newSteppedPDS(t, pdsStep{
			status: http.StatusOK,
			header: http.Header{"Dpop-Nonce": {"ignored"}},
			body:   `{}`,
		})
		client := &Client{HTTP: testHTTPClient(), Resolve: failingResolver(t)}
		if err := client.DeleteRecord(context.Background(), bearerAccount(server.URL, ownerToken), spaceURI, "app.bsky.feed.post", "1"); err != nil {
			t.Fatalf("DeleteRecord: %v", err)
		}
		request := fake.request(t, 0)
		if got, want := request.Header.Get("Authorization"), "Bearer "+ownerToken; got != want {
			t.Errorf("Authorization = %q, want %q", got, want)
		}
		if got := request.Header.Get("DPoP"); got != "" {
			t.Errorf("bearer request carried a DPoP proof: %q", got)
		}
		if fake.count() != 1 {
			t.Errorf("requests = %d, want 1", fake.count())
		}
	})

	t.Run("nonce challenge is not retried", func(t *testing.T) {
		server, fake := newSteppedPDS(t,
			nonceStep(http.StatusUnauthorized, "nonce-8", `{"error":"use_dpop_nonce"}`),
			pdsStep{status: http.StatusOK, body: `{}`},
		)
		client := &Client{HTTP: testHTTPClient(), Resolve: failingResolver(t)}
		err := client.DeleteRecord(context.Background(), bearerAccount(server.URL, ownerToken), spaceURI, "app.bsky.feed.post", "1")
		if !errors.Is(err, ErrUnauthorized) {
			t.Fatalf("error = %v, want ErrUnauthorized", err)
		}
		if errors.Is(err, dpop.ErrNonceRequired) {
			t.Errorf("bearer mode must not report a DPoP nonce error: %v", err)
		}
		if fake.count() != 1 {
			t.Errorf("requests = %d, want 1", fake.count())
		}
	})
}

// --- Phase 6 Slice A: at:space/ URI forms, XRPC and ErrorFromResponse ---

func TestSpaceOwnerDIDParsesAtSpaceURI(t *testing.T) {
	tests := []struct {
		name  string
		space string
		want  string
		ok    bool
	}{
		{name: "at:space short form", space: "at:space/did:plc:owner/org.example.family/abc", want: ownerDID, ok: true},
		{name: "at:space long form", space: "at:space/did:plc:owner/org.example.family/abc/did:plc:owner/app.bsky.feed.post/1", want: ownerDID, ok: true},
		{name: "legacy at:// form", space: spaceURI, want: ownerDID, ok: true},
		{name: "at:space without key", space: "at:space/did:plc:owner/org.example.family", ok: false},
		{name: "at:space without type", space: "at:space/did:plc:owner//abc", ok: false},
		{name: "at:space owner is not a did", space: "at:space/owner/org.example.family/abc", ok: false},
		{name: "at:space empty", space: "at:space/", ok: false},
		{name: "no at prefix", space: "did:plc:owner/space/org.example.family/abc", ok: false},
		{name: "legacy without space segment", space: "at://did:plc:owner/record/org.example.family/abc", ok: false},
		{name: "empty", space: "", ok: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := spaceOwnerDID(test.space)
			if test.ok {
				if err != nil {
					t.Fatalf("spaceOwnerDID(%q): %v", test.space, err)
				}
				if got != test.want {
					t.Errorf("owner = %q, want %q", got, test.want)
				}
				return
			}
			if err == nil {
				t.Fatalf("spaceOwnerDID(%q) accepted an invalid space URI", test.space)
			}
			if got != "" {
				t.Errorf("owner = %q, want the empty string", got)
			}
		})
	}
}

func TestRecordPathFromURIParsesAtSpaceURI(t *testing.T) {
	tests := []struct {
		name       string
		uri        string
		collection string
		rkey       string
	}{
		{
			name:       "at:space record URI with repo",
			uri:        "at:space/did:plc:owner/org.example.family/abc/did:plc:owner/app.bsky.feed.post/one",
			collection: "app.bsky.feed.post",
			rkey:       "one",
		},
		{
			name:       "at:space record URI without repo",
			uri:        "at:space/did:plc:owner/org.example.family/abc/app.bsky.feed.post/two",
			collection: "app.bsky.feed.post",
			rkey:       "two",
		},
		{
			name: "at:space space URI has no record path",
			uri:  "at:space/did:plc:owner/org.example.family/abc",
		},
		{
			name:       "legacy space record URI",
			uri:        "at://did:plc:owner/space/org.example.family/abc/app.bsky.feed.post/three",
			collection: "app.bsky.feed.post",
			rkey:       "three",
		},
		{
			name:       "legacy repo record URI",
			uri:        "at://did:plc:repo/app.bsky.feed.post/four",
			collection: "app.bsky.feed.post",
			rkey:       "four",
		},
		{name: "unrelated scheme", uri: "https://example.com/a/b"},
		{name: "empty", uri: ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			collection, rkey := recordPathFromURI(test.uri)
			if collection != test.collection || rkey != test.rkey {
				t.Errorf("recordPathFromURI(%q) = (%q, %q), want (%q, %q)",
					test.uri, collection, rkey, test.collection, test.rkey)
			}
		})
	}
}

func TestListRecordsParsesAtSpaceURIs(t *testing.T) {
	const body = `{
		"records":[
			{"uri":"at:space/did:plc:owner/org.example.family/abc/did:plc:owner/app.bsky.feed.post/one","cid":"cid-one","value":{"text":"one"}},
			{"uri":"at:space/did:plc:owner/org.example.family/abc/app.bsky.feed.post/two","cid":"cid-two","value":{"text":"two"}},
			{"uri":"at:space/did:plc:owner/org.example.family/abc","cid":"cid-three","collection":"app.bsky.feed.post","rkey":"three","value":{"text":"three"}}
		],
		"cursor":"next"
	}`
	server, _ := newFakePDS(t, func(capturedRequest) (int, string) {
		return http.StatusOK, body
	})
	client := &Client{HTTP: testHTTPClient(), Resolve: fixedResolver(server.URL, nil)}

	records, cursor, err := client.ListRecords(context.Background(), spaceCredential(t, &recordingSigner{}), repoDID, "app.bsky.feed.post", "")
	if err != nil {
		t.Fatalf("ListRecords: %v", err)
	}
	if cursor != "next" {
		t.Errorf("cursor = %q", cursor)
	}
	if len(records) != 3 {
		t.Fatalf("records = %d, want 3", len(records))
	}
	for i, want := range []struct{ collection, rkey, cid string }{
		{"app.bsky.feed.post", "one", "cid-one"},
		{"app.bsky.feed.post", "two", "cid-two"},
		{"app.bsky.feed.post", "three", "cid-three"},
	} {
		got := records[i]
		if got.Collection != want.collection || got.RKey != want.rkey || got.CID != want.cid {
			t.Errorf("record %d = %+v, want %+v", i, got, want)
		}
	}
}

func TestXRPC(t *testing.T) {
	server, fake := newFakePDS(t, func(request capturedRequest) (int, string) {
		if want := "/xrpc/com.atproto.space.listRecords"; request.Path != want {
			t.Errorf("path = %q, want %q", request.Path, want)
		}
		return http.StatusOK, `{"records":[],"cursor":"next"}`
	})
	client := &Client{HTTP: testHTTPClient()}

	var out struct {
		Cursor string `json:"cursor"`
	}
	body := map[string]any{"space": spaceURI}
	if err := client.XRPC(context.Background(), bearerAccount(server.URL, ownerToken), http.MethodPost,
		"com.atproto.space.listRecords", url.Values{"repo": {repoDID}}, body, &out); err != nil {
		t.Fatalf("XRPC: %v", err)
	}
	if out.Cursor != "next" {
		t.Errorf("cursor = %q", out.Cursor)
	}

	request := fake.last(t)
	if request.Method != http.MethodPost {
		t.Errorf("method = %s, want POST", request.Method)
	}
	if got := request.Query.Get("repo"); got != repoDID {
		t.Errorf("query repo = %q", got)
	}
	if got, want := request.Header.Get("Authorization"), "Bearer "+ownerToken; got != want {
		t.Errorf("Authorization = %q, want %q", got, want)
	}
	if got := request.Header.Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type = %q", got)
	}
	if got := decodeBody(t, request.Body)["space"]; got != spaceURI {
		t.Errorf("body space = %v", got)
	}
}

func TestXRPCValidatesArguments(t *testing.T) {
	server, fake := newFakePDS(t, func(capturedRequest) (int, string) {
		return http.StatusOK, `{}`
	})
	client := &Client{HTTP: testHTTPClient()}

	if err := client.XRPC(context.Background(), bearerAccount(server.URL, ownerToken), http.MethodGet, " ", nil, nil, nil); err == nil {
		t.Error("expected an empty nsid to be rejected")
	}
	if err := client.XRPC(context.Background(), Account{DID: "owner"}, http.MethodGet, "com.atproto.server.describeServer", nil, nil, nil); err == nil {
		t.Error("expected an invalid account to be rejected")
	}
	if fake.count() != 0 {
		t.Errorf("requests = %d, want 0", fake.count())
	}
}

func TestErrorFromResponse(t *testing.T) {
	tests := []struct {
		name    string
		status  int
		body    string
		want    error
		wantErr string
	}{
		{name: "401", status: http.StatusUnauthorized, body: `{"error":"AuthenticationRequired"}`, want: ErrUnauthorized},
		{name: "403", status: http.StatusForbidden, body: `{"error":"UserNotAuthorized"}`, want: ErrForbidden},
		{name: "400 RecordNotFound", status: http.StatusBadRequest, body: `{"error":"RecordNotFound"}`, want: ErrNotFound},
		{name: "500 with message", status: http.StatusInternalServerError, body: `{"error":"InternalServerError","message":"raw-upstream-secret-token"}`},
		{name: "non json", status: http.StatusBadGateway, body: `oops`},
		{name: "empty body", status: http.StatusTeapot, body: ``},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server, _ := newFakePDS(t, func(capturedRequest) (int, string) {
				return test.status, test.body
			})
			resp, err := testHTTPClient().Get(server.URL + "/xrpc/com.atproto.space.listRecords")
			if err != nil {
				t.Fatalf("GET: %v", err)
			}
			defer resp.Body.Close()

			err = ErrorFromResponse(resp)
			var xerr *XRPCError
			if !errors.As(err, &xerr) {
				t.Fatalf("error = %v, want *XRPCError", err)
			}
			if xerr.Status != test.status {
				t.Errorf("status = %d, want %d", xerr.Status, test.status)
			}
			if test.want != nil && !errors.Is(err, test.want) {
				t.Errorf("error = %v, want %v", err, test.want)
			}
			if test.want == nil && (errors.Is(err, ErrUnauthorized) || errors.Is(err, ErrForbidden) || errors.Is(err, ErrNotFound)) {
				t.Errorf("error must not be mapped: %v", err)
			}
			if strings.Contains(err.Error(), "raw-upstream-secret-token") {
				t.Errorf("error leaks the upstream message: %v", err)
			}
		})
	}
}

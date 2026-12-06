package spaces

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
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

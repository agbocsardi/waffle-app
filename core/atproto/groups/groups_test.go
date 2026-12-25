package groups

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tangled.org/agbocsardi.com/sippy/core/atproto/spaces"
)

const (
	testHostDID    = "did:web:groups.example.com"
	testGroupDID   = "did:plc:group"
	testUserDID    = "did:plc:user"
	testMemberDID  = "did:plc:member"
	testSpaceType  = "org.example.videos"
	testServiceJWT = "service-jwt"
	testGroupJWT   = "group-jwt"
	testUserJWT    = "user-jwt"

	testDescribeNSID    = "com.atproto.server.describeServer"
	testGroupAuthNSID   = "org.atgrp.internal.getGroupAuth"
	testServiceAuthNSID = "com.atproto.server.getServiceAuth"

	testDescribePath  = "/xrpc/" + testDescribeNSID
	testGroupAuthPath = "/xrpc/" + testGroupAuthNSID
	testRevokePath    = "/oauth/revoke"

	nsidCreateGroupCall  = "org.atgrp.internal.createGroup"
	nsidRequestJoinCall  = "org.atgrp.requestJoin"
	nsidLeaveGroupCall   = "org.atgrp.leaveGroup"
	nsidGetGroupCall     = "org.atgrp.internal.getGroup"
	nsidCreateSpaceCall  = "com.atproto.space.createSpace"
	nsidDeleteSpaceCall  = "com.atproto.space.deleteSpace"
	nsidPutRecordCall    = "com.atproto.space.putRecord"
	nsidDeleteRecordCall = "com.atproto.space.deleteRecord"
)

func membersSpace() string {
	return "at://" + testGroupDID + "/space/org.atgrp.members/self"
}

func userAccount() spaces.Account {
	return spaces.Account{DID: testUserDID, PDS: "https://pds.example.com", AccessJWT: testUserJWT}
}

func testHTTPClient(t *testing.T) *http.Client {
	t.Helper()
	return &http.Client{
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // test servers use self-signed certs
		},
	}
}

// --- fake XRPC caller ---

type xrpcCall struct {
	Account spaces.Account
	Method  string
	NSID    string
	Query   url.Values
	Body    any
}

type fakeSpaces struct {
	mu      sync.Mutex
	calls   []xrpcCall
	respond func(xrpcCall) (string, error)
}

func (f *fakeSpaces) XRPC(_ context.Context, acct spaces.Account, method, nsid string, query url.Values, body, out any) error {
	call := xrpcCall{Account: acct, Method: method, NSID: nsid, Query: query, Body: body}
	f.mu.Lock()
	f.calls = append(f.calls, call)
	respond := f.respond
	f.mu.Unlock()
	if respond == nil {
		return nil
	}
	payload, err := respond(call)
	if err != nil {
		return err
	}
	if payload == "" || out == nil {
		return nil
	}
	return json.Unmarshal([]byte(payload), out)
}

func (f *fakeSpaces) byNSID(nsid string) []xrpcCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	var matches []xrpcCall
	for _, call := range f.calls {
		if call.NSID == nsid {
			matches = append(matches, call)
		}
	}
	return matches
}

func (f *fakeSpaces) countNSID(nsid string) int {
	return len(f.byNSID(nsid))
}

func (f *fakeSpaces) one(t *testing.T, nsid string) xrpcCall {
	t.Helper()
	calls := f.byNSID(nsid)
	if len(calls) != 1 {
		t.Fatalf("xrpc calls %s = %d, want 1", nsid, len(calls))
	}
	return calls[0]
}

func (f *fakeSpaces) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

// --- fake group host ---

type hostRequest struct {
	Method string
	Path   string
	Query  url.Values
	Header http.Header
	Body   []byte
}

type fakeHost struct {
	url string

	mu       sync.Mutex
	requests []hostRequest
}

func newFakeHost(t *testing.T, handle func(hostRequest) (int, http.Header, string)) *fakeHost {
	t.Helper()
	fake := &fakeHost{}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			t.Errorf("read request body: %v", err)
		}
		request := hostRequest{
			Method: r.Method,
			Path:   r.URL.Path,
			Query:  r.URL.Query(),
			Header: r.Header.Clone(),
			Body:   body,
		}
		fake.mu.Lock()
		fake.requests = append(fake.requests, request)
		fake.mu.Unlock()

		status, header, payload := handle(request)
		for key, values := range header {
			for _, value := range values {
				w.Header().Add(key, value)
			}
		}
		if status == 0 {
			status = http.StatusOK
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, payload)
	}))
	t.Cleanup(server.Close)
	fake.url = server.URL
	return fake
}

// newGroupHost serves a healthy describeServer, one scripted group
// authorization endpoint (nil authorize mints a token) and oauth revoke.
func newGroupHost(t *testing.T, authorize func(hostRequest) (int, http.Header, string)) *fakeHost {
	t.Helper()
	return newFakeHost(t, func(request hostRequest) (int, http.Header, string) {
		switch request.Path {
		case testDescribePath:
			return http.StatusOK, nil, fmt.Sprintf(`{"did":%q,"availableUserDomains":[".groups.example.com"]}`, testHostDID)
		case testGroupAuthPath:
			if authorize != nil {
				return authorize(request)
			}
			return http.StatusOK, nil, fmt.Sprintf(`{"accessJwt":%q}`, testGroupJWT)
		case testRevokePath:
			return http.StatusOK, nil, `{}`
		}
		t.Errorf("unexpected host request %s %s", request.Method, request.Path)
		return http.StatusNotFound, nil, `{"error":"NotFound"}`
	})
}

func (f *fakeHost) all() []hostRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]hostRequest(nil), f.requests...)
}

func (f *fakeHost) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.requests)
}

func (f *fakeHost) withPath(path string) []hostRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	var matches []hostRequest
	for _, request := range f.requests {
		if request.Path == path {
			matches = append(matches, request)
		}
	}
	return matches
}

func (f *fakeHost) only(t *testing.T, path string) hostRequest {
	t.Helper()
	requests := f.withPath(path)
	if len(requests) != 1 {
		t.Fatalf("host requests to %s = %d, want 1", path, len(requests))
	}
	return requests[0]
}

// --- helpers ---

func newClient(t *testing.T, hostURL string) (*Client, *fakeSpaces) {
	t.Helper()
	fake := &fakeSpaces{respond: respondServiceAuth}
	return &Client{HTTP: testHTTPClient(t), Spaces: fake, Host: hostURL}, fake
}

func respondServiceAuth(call xrpcCall) (string, error) {
	if call.NSID == testServiceAuthNSID {
		return fmt.Sprintf(`{"token":%q}`, testServiceJWT), nil
	}
	return "", fmt.Errorf("unexpected nsid %q", call.NSID)
}

// respondScript answers service auth with a token and delegates every other
// NSID to script.
func respondScript(script map[string]string) func(xrpcCall) (string, error) {
	return func(call xrpcCall) (string, error) {
		if call.NSID == testServiceAuthNSID {
			return fmt.Sprintf(`{"token":%q}`, testServiceJWT), nil
		}
		payload, ok := script[call.NSID]
		if !ok {
			return "", fmt.Errorf("unexpected nsid %q", call.NSID)
		}
		return payload, nil
	}
}

func decodeBody(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var decoded map[string]any
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("decode request body %q: %v", body, err)
	}
	return decoded
}

// bodyMap renders a request body struct as the JSON it was encoded to.
func bodyMap(t *testing.T, value any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode request body: %v", err)
	}
	return decodeBody(t, raw)
}

// dpopClaims decodes the claims of the DPoP proof carried by request.
func dpopClaims(t *testing.T, request hostRequest) map[string]any {
	t.Helper()
	proof := request.Header.Get("DPoP")
	parts := strings.Split(proof, ".")
	if len(parts) != 3 {
		t.Fatalf("DPoP proof is not a three-segment JWT: %q", proof)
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

func assertRevoked(t *testing.T, host *fakeHost, token string) {
	t.Helper()
	requests := host.withPath(testRevokePath)
	if len(requests) != 1 {
		t.Fatalf("revoke requests = %d, want 1", len(requests))
	}
	request := requests[0]
	if request.Method != http.MethodPost {
		t.Errorf("revoke method = %s, want POST", request.Method)
	}
	if got := request.Header.Get("Content-Type"); got != "application/x-www-form-urlencoded" {
		t.Errorf("revoke Content-Type = %q", got)
	}
	form, err := url.ParseQuery(string(request.Body))
	if err != nil {
		t.Fatalf("decode revoke form: %v", err)
	}
	if got := form.Get("token"); got != token {
		t.Errorf("revoke token = %q, want %q", got, token)
	}
}

// --- tests ---

func TestClientRejectsNilHTTPOrBadHost(t *testing.T) {
	shared := &fakeSpaces{respond: respondServiceAuth}
	tests := []struct {
		name  string
		build func() *Client
	}{
		{name: "nil client", build: func() *Client { return nil }},
		{name: "nil http", build: func() *Client { return &Client{Spaces: shared, Host: "https://groups.example.com"} }},
		{name: "nil spaces", build: func() *Client {
			return &Client{HTTP: testHTTPClient(t), Host: "https://groups.example.com"}
		}},
		{name: "empty host", build: func() *Client { return &Client{HTTP: testHTTPClient(t), Spaces: shared} }},
		{name: "http host", build: func() *Client {
			return &Client{HTTP: testHTTPClient(t), Spaces: shared, Host: "http://groups.example.com"}
		}},
		{name: "host with path", build: func() *Client {
			return &Client{HTTP: testHTTPClient(t), Spaces: shared, Host: "https://groups.example.com/xrpc"}
		}},
		{name: "host with query", build: func() *Client {
			return &Client{HTTP: testHTTPClient(t), Spaces: shared, Host: "https://groups.example.com?x=1"}
		}},
		{name: "host with fragment", build: func() *Client {
			return &Client{HTTP: testHTTPClient(t), Spaces: shared, Host: "https://groups.example.com#top"}
		}},
		{name: "host with userinfo", build: func() *Client {
			return &Client{HTTP: testHTTPClient(t), Spaces: shared, Host: "https://user:pass@groups.example.com"}
		}},
		{name: "host without hostname", build: func() *Client {
			return &Client{HTTP: testHTTPClient(t), Spaces: shared, Host: "https://"}
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			client := test.build()
			ctx := context.Background()
			user := userAccount()
			if _, err := client.DescribeHost(ctx); err == nil {
				t.Error("DescribeHost accepted an invalid client")
			}
			if _, err := client.CreateGroup(ctx, user, "waffle", "Waffle"); err == nil {
				t.Error("CreateGroup accepted an invalid client")
			}
			if _, err := client.CreateSpace(ctx, user, testGroupDID, testSpaceType); err == nil {
				t.Error("CreateSpace accepted an invalid client")
			}
			if err := client.DeleteSpace(ctx, user, testGroupDID, membersSpace()); err == nil {
				t.Error("DeleteSpace accepted an invalid client")
			}
			if err := client.RequestJoin(ctx, user, testGroupDID); err == nil {
				t.Error("RequestJoin accepted an invalid client")
			}
			if err := client.AdmitMember(ctx, user, testGroupDID, testMemberDID); err == nil {
				t.Error("AdmitMember accepted an invalid client")
			}
			if err := client.EjectMember(ctx, user, testGroupDID, testMemberDID); err == nil {
				t.Error("EjectMember accepted an invalid client")
			}
			if err := client.LeaveGroup(ctx, user, testGroupDID); err == nil {
				t.Error("LeaveGroup accepted an invalid client")
			}
			if _, err := client.GetGroup(ctx, user, testGroupDID); err == nil {
				t.Error("GetGroup accepted an invalid client")
			}
		})
	}
	if got := shared.count(); got != 0 {
		t.Errorf("xrpc calls = %d, want 0", got)
	}
}

func TestClientRejectsInvalidDIDs(t *testing.T) {
	host := newGroupHost(t, nil)
	client, xrpc := newClient(t, host.url)
	ctx := context.Background()

	for _, did := range []string{"", "plc:group", "did:plc:group/evil", "did:plc:group with space", "did:plc:group\n"} {
		user := userAccount()
		if _, err := client.CreateSpace(ctx, user, did, testSpaceType); err == nil {
			t.Errorf("CreateSpace accepted group DID %q", did)
		}
		if err := client.DeleteSpace(ctx, user, did, membersSpace()); err == nil {
			t.Errorf("DeleteSpace accepted group DID %q", did)
		}
		if err := client.RequestJoin(ctx, user, did); err == nil {
			t.Errorf("RequestJoin accepted group DID %q", did)
		}
		if err := client.AdmitMember(ctx, user, did, testMemberDID); err == nil {
			t.Errorf("AdmitMember accepted group DID %q", did)
		}
		if err := client.AdmitMember(ctx, user, testGroupDID, did); err == nil {
			t.Errorf("AdmitMember accepted member DID %q", did)
		}
		if err := client.EjectMember(ctx, user, testGroupDID, did); err == nil {
			t.Errorf("EjectMember accepted member DID %q", did)
		}
		if err := client.LeaveGroup(ctx, user, did); err == nil {
			t.Errorf("LeaveGroup accepted group DID %q", did)
		}
		if _, err := client.GetGroup(ctx, user, did); err == nil {
			t.Errorf("GetGroup accepted group DID %q", did)
		}
		broken := user
		broken.DID = did
		if _, err := client.CreateGroup(ctx, broken, "waffle", "Waffle"); err == nil {
			t.Errorf("CreateGroup accepted user DID %q", did)
		}
	}

	if _, err := client.CreateSpace(ctx, userAccount(), testGroupDID, ""); err == nil {
		t.Error("CreateSpace accepted an empty space type")
	}
	if _, err := client.CreateGroup(ctx, userAccount(), "", "Waffle"); err == nil {
		t.Error("CreateGroup accepted an empty handle")
	}
	if got := xrpc.count(); got != 0 {
		t.Errorf("xrpc calls = %d, want 0", got)
	}
	if got := host.count(); got != 0 {
		t.Errorf("host requests = %d, want 0", got)
	}
}

func TestDescribeHostCachesSuccessNotFailure(t *testing.T) {
	var attempts atomic.Int32
	host := newFakeHost(t, func(request hostRequest) (int, http.Header, string) {
		if request.Path != testDescribePath {
			t.Errorf("path = %q, want %q", request.Path, testDescribePath)
		}
		if got := request.Header.Get("Authorization"); got != "" {
			t.Errorf("describeServer must be unauthenticated, got Authorization %q", got)
		}
		switch attempts.Add(1) {
		case 1:
			return http.StatusInternalServerError, nil, `{"error":"InternalServerError"}`
		case 2:
			return http.StatusOK, nil, `{"did":"web:groups.example.com","availableUserDomains":[".groups.example.com"]}`
		case 3:
			return http.StatusOK, nil, fmt.Sprintf(`{"did":%q}`, testHostDID)
		case 4:
			return http.StatusOK, nil, fmt.Sprintf(`{"did":%q,"availableUserDomains":["groups.example.com"]}`, testHostDID)
		}
		return http.StatusOK, nil, fmt.Sprintf(`{"did":%q,"availableUserDomains":[".groups.example.com"]}`, testHostDID)
	})
	client := &Client{HTTP: testHTTPClient(t), Spaces: &fakeSpaces{}, Host: host.url}
	ctx := context.Background()

	var xerr *spaces.XRPCError
	if _, err := client.DescribeHost(ctx); !errors.As(err, &xerr) || xerr.Status != http.StatusInternalServerError {
		t.Fatalf("error = %v, want an *spaces.XRPCError with status 500", err)
	}
	for i := 0; i < 3; i++ {
		if _, err := client.DescribeHost(ctx); err == nil {
			t.Fatalf("attempt %d accepted an invalid description", i+2)
		}
	}

	desc, err := client.DescribeHost(ctx)
	if err != nil {
		t.Fatalf("DescribeHost: %v", err)
	}
	if desc.DID != testHostDID {
		t.Errorf("did = %q, want %q", desc.DID, testHostDID)
	}
	if len(desc.Domains) != 1 || desc.Domains[0] != ".groups.example.com" {
		t.Errorf("domains = %v", desc.Domains)
	}

	// A cached success must be served without another round trip.
	again, err := client.DescribeHost(ctx)
	if err != nil {
		t.Fatalf("cached DescribeHost: %v", err)
	}
	if again.DID != desc.DID {
		t.Errorf("cached did = %q, want %q", again.DID, desc.DID)
	}
	if got := host.count(); got != 5 {
		t.Errorf("host requests = %d, want 5 (four failures plus one cached success)", got)
	}
}

func TestDescribeHostTrailingSlashHost(t *testing.T) {
	host := newGroupHost(t, nil)
	client := &Client{HTTP: testHTTPClient(t), Spaces: &fakeSpaces{}, Host: host.url + "/"}
	desc, err := client.DescribeHost(context.Background())
	if err != nil {
		t.Fatalf("DescribeHost: %v", err)
	}
	if desc.DID != testHostDID {
		t.Errorf("did = %q", desc.DID)
	}
	if got := len(host.withPath(testDescribePath)); got != 1 {
		t.Errorf("describe requests = %d, want 1", got)
	}
}

func TestCreateGroupUsesServiceAuthAndApprovalPolicy(t *testing.T) {
	host := newGroupHost(t, nil)
	client, xrpc := newClient(t, host.url)
	xrpc.respond = respondScript(map[string]string{
		nsidCreateGroupCall: `{"did":"did:plc:newgroup","members":"at://did:plc:newgroup/space/org.atgrp.members/self","meta":"at://did:plc:newgroup/space/org.atgrp.meta/self"}`,
	})

	group, err := client.CreateGroup(context.Background(), userAccount(), "waffle", "Waffle Group")
	if err != nil {
		t.Fatalf("CreateGroup: %v", err)
	}
	if group.DID != "did:plc:newgroup" {
		t.Errorf("did = %q", group.DID)
	}
	if group.MembersSpace != "at://did:plc:newgroup/space/org.atgrp.members/self" {
		t.Errorf("members space = %q", group.MembersSpace)
	}
	if group.MetaSpace != "at://did:plc:newgroup/space/org.atgrp.meta/self" {
		t.Errorf("meta space = %q", group.MetaSpace)
	}

	auth := xrpc.one(t, testServiceAuthNSID)
	if auth.Method != http.MethodGet {
		t.Errorf("service auth method = %s, want GET", auth.Method)
	}
	if auth.Account.DID != testUserDID || auth.Account.AccessJWT != testUserJWT {
		t.Errorf("service auth account = %+v", auth.Account)
	}
	if got := auth.Query.Get("aud"); got != testHostDID {
		t.Errorf("service auth aud = %q, want %q", got, testHostDID)
	}
	if got := auth.Query.Get("lxm"); got != nsidCreateGroupCall {
		t.Errorf("service auth lxm = %q, want %q", got, nsidCreateGroupCall)
	}
	exp, err := strconv.ParseInt(auth.Query.Get("exp"), 10, 64)
	if err != nil {
		t.Fatalf("service auth exp = %q: %v", auth.Query.Get("exp"), err)
	}
	if until := time.Until(time.Unix(exp, 0)); until <= 0 || until > 2*time.Minute {
		t.Errorf("service auth exp is %v from now, want about a minute", until)
	}

	create := xrpc.one(t, nsidCreateGroupCall)
	if create.Method != http.MethodPost {
		t.Errorf("create group method = %s, want POST", create.Method)
	}
	if create.Account.DID != testUserDID || create.Account.AccessJWT != testServiceJWT {
		t.Errorf("create group account = %+v", create.Account)
	}
	if create.Account.DPoP != nil {
		t.Error("create group uses the service token as a bearer token")
	}
	if create.Account.PDS != host.url {
		t.Errorf("create group PDS = %q, want the group host", create.Account.PDS)
	}
	body := bodyMap(t, create.Body)
	if body["handle"] != "waffle" || body["displayName"] != "Waffle Group" {
		t.Errorf("create group body = %v", body)
	}
	if body["joinPolicy"] != "approval" {
		t.Errorf("joinPolicy = %v, want approval", body["joinPolicy"])
	}
	if len(body) != 3 {
		t.Errorf("create group body keys = %v", body)
	}
}

func TestCreateGroupRejectsMissingDID(t *testing.T) {
	host := newGroupHost(t, nil)
	client, xrpc := newClient(t, host.url)
	xrpc.respond = respondScript(map[string]string{nsidCreateGroupCall: `{"members":"x"}`})
	if _, err := client.CreateGroup(context.Background(), userAccount(), "waffle", "Waffle"); err == nil {
		t.Fatal("expected a createGroup response without a did to fail")
	}
}

func TestGroupAuthBearerPlusDPoPNoATH(t *testing.T) {
	host := newGroupHost(t, nil)
	client, xrpc := newClient(t, host.url)
	xrpc.respond = respondScript(map[string]string{nsidPutRecordCall: `{}`})

	if err := client.AdmitMember(context.Background(), userAccount(), testGroupDID, testMemberDID); err != nil {
		t.Fatalf("AdmitMember: %v", err)
	}

	auth := host.only(t, testGroupAuthPath)
	if auth.Method != http.MethodPost {
		t.Errorf("group auth method = %s, want POST", auth.Method)
	}
	if got := auth.Header.Get("Authorization"); got != "Bearer "+testServiceJWT {
		t.Errorf("group auth Authorization = %q", got)
	}
	if got := auth.Header.Get("Content-Type"); got != "application/json" {
		t.Errorf("group auth Content-Type = %q", got)
	}
	claims := dpopClaims(t, auth)
	if _, ok := claims["ath"]; ok {
		t.Error("group auth proof must not be bound to an access token")
	}
	if _, ok := claims["nonce"]; ok {
		t.Error("the first group auth proof must not carry a nonce")
	}
	if claims["htm"] != http.MethodPost {
		t.Errorf("htm = %v, want POST", claims["htm"])
	}
	if want := host.url + testGroupAuthPath; claims["htu"] != want {
		t.Errorf("htu = %v, want %q", claims["htu"], want)
	}
	body := decodeBody(t, auth.Body)
	if body["group"] != testGroupDID {
		t.Errorf("group auth body group = %v", body["group"])
	}
	if body["space"] != membersSpace() {
		t.Errorf("group auth body space = %v, want %q", body["space"], membersSpace())
	}
	if len(body) != 2 {
		t.Errorf("group auth body keys = %v", body)
	}

	if got := len(host.withPath(testDescribePath)); got != 1 {
		t.Errorf("describe requests = %d, want 1", got)
	}
	if got := xrpc.one(t, testServiceAuthNSID).Query.Get("lxm"); got != testGroupAuthNSID {
		t.Errorf("service auth lxm = %q, want %q", got, testGroupAuthNSID)
	}

	put := xrpc.one(t, nsidPutRecordCall)
	if put.Account.DID != testGroupDID {
		t.Errorf("group XRPC account DID = %q, want %q", put.Account.DID, testGroupDID)
	}
	if put.Account.AccessJWT != testGroupJWT {
		t.Errorf("group XRPC token = %q", put.Account.AccessJWT)
	}
	if put.Account.DPoP == nil {
		t.Error("group XRPC must use the group auth DPoP prover")
	}
	if put.Account.PDS != host.url {
		t.Errorf("group XRPC PDS = %q, want the group host", put.Account.PDS)
	}

	assertRevoked(t, host, testGroupJWT)
}

func TestGroupAuthNonceRetryOnce(t *testing.T) {
	var attempts atomic.Int32
	host := newGroupHost(t, func(hostRequest) (int, http.Header, string) {
		if attempts.Add(1) == 1 {
			header := http.Header{}
			header.Set("DPoP-Nonce", "nonce-1")
			return http.StatusBadRequest, header, `{"error":"use_dpop_nonce"}`
		}
		return http.StatusOK, nil, fmt.Sprintf(`{"accessJwt":%q}`, testGroupJWT)
	})
	client, xrpc := newClient(t, host.url)
	var requestedSpace string
	xrpc.respond = func(call xrpcCall) (string, error) {
		if call.NSID == testServiceAuthNSID {
			return fmt.Sprintf(`{"token":%q}`, testServiceJWT), nil
		}
		if call.NSID == nsidCreateSpaceCall {
			body := bodyMap(t, call.Body)
			skey, _ := body["skey"].(string)
			requestedSpace = "at://" + testGroupDID + "/space/" + testSpaceType + "/" + skey
			return fmt.Sprintf(`{"space":%q}`, requestedSpace), nil
		}
		return "", fmt.Errorf("unexpected nsid %q", call.NSID)
	}

	uri, err := client.CreateSpace(context.Background(), userAccount(), testGroupDID, testSpaceType)
	if err != nil {
		t.Fatalf("CreateSpace: %v", err)
	}
	if uri != requestedSpace {
		t.Errorf("space = %q, want %q", uri, requestedSpace)
	}
	if !strings.HasPrefix(uri, "at://"+testGroupDID+"/space/"+testSpaceType+"/") {
		t.Errorf("space = %q, unexpected prefix", uri)
	}
	skey := strings.TrimPrefix(uri, "at://"+testGroupDID+"/space/"+testSpaceType+"/")
	if !isValidTID(skey) {
		t.Errorf("skey = %q, want valid 13-char TID", skey)
	}

	requests := host.withPath(testGroupAuthPath)
	if len(requests) != 2 {
		t.Fatalf("group auth requests = %d, want one retry", len(requests))
	}
	if _, ok := dpopClaims(t, requests[0])["nonce"]; ok {
		t.Error("the first group auth proof must not carry a nonce")
	}
	if got := dpopClaims(t, requests[1])["nonce"]; got != "nonce-1" {
		t.Errorf("retry nonce = %v, want the challenged nonce", got)
	}

	create := xrpc.one(t, nsidCreateSpaceCall)
	if create.Account.DPoP == nil {
		t.Fatal("group XRPC must use the group auth DPoP prover")
	}
	if got := create.Account.DPoP.Nonce(host.url); got != "nonce-1" {
		t.Errorf("group XRPC nonce = %q, want the nonce from the group auth challenge", got)
	}
	assertRevoked(t, host, testGroupJWT)
}

func TestGroupAuthSecondChallengeFails(t *testing.T) {
	host := newGroupHost(t, func(hostRequest) (int, http.Header, string) {
		header := http.Header{}
		header.Set("DPoP-Nonce", "nonce-1")
		return http.StatusBadRequest, header, `{"error":"use_dpop_nonce"}`
	})
	client, xrpc := newClient(t, host.url)

	err := client.DeleteSpace(context.Background(), userAccount(), testGroupDID, membersSpace())
	if err == nil {
		t.Fatal("expected a second nonce challenge to fail")
	}
	var xerr *spaces.XRPCError
	if !errors.As(err, &xerr) || xerr.Status != http.StatusBadRequest {
		t.Fatalf("error = %v, want *spaces.XRPCError with status 400", err)
	}
	if got := len(host.withPath(testGroupAuthPath)); got != 2 {
		t.Errorf("group auth requests = %d, want exactly one retry", got)
	}
	if got := xrpc.countNSID(nsidDeleteSpaceCall); got != 0 {
		t.Errorf("delete space calls = %d, want 0", got)
	}
	if got := len(host.withPath(testRevokePath)); got != 0 {
		t.Errorf("revoke calls = %d, want none without a token", got)
	}
}

func TestCreateSpaceSendsPolicyValidatesURIAndRevokes(t *testing.T) {
	prefix := "at://" + testGroupDID + "/space/" + testSpaceType + "/"

	t.Run("success", func(t *testing.T) {
		host := newGroupHost(t, nil)
		client, xrpc := newClient(t, host.url)
		var echoed string
		xrpc.respond = func(call xrpcCall) (string, error) {
			if call.NSID == testServiceAuthNSID {
				return fmt.Sprintf(`{"token":%q}`, testServiceJWT), nil
			}
			if call.NSID == nsidCreateSpaceCall {
				body := bodyMap(t, call.Body)
				skey, _ := body["skey"].(string)
				echoed = prefix + skey
				return fmt.Sprintf(`{"space":%q}`, echoed), nil
			}
			return "", fmt.Errorf("unexpected nsid %q", call.NSID)
		}

		uri, err := client.CreateSpace(context.Background(), userAccount(), testGroupDID, testSpaceType)
		if err != nil {
			t.Fatalf("CreateSpace: %v", err)
		}
		if uri != echoed {
			t.Errorf("space = %q, want %q", uri, echoed)
		}

		create := xrpc.one(t, nsidCreateSpaceCall)
		if create.Method != http.MethodPost {
			t.Errorf("create space method = %s, want POST", create.Method)
		}
		body := bodyMap(t, create.Body)
		skey, _ := body["skey"].(string)
		if body["spaceType"] != testSpaceType || !isValidTID(skey) {
			t.Errorf("create space body = %v, want valid TID skey", body)
		}
		auth := host.only(t, testGroupAuthPath)
		if got := decodeBody(t, auth.Body)["space"]; got != prefix+skey {
			t.Errorf("group auth space = %v, want %q", got, prefix+skey)
		}
		if len(body) != 3 {
			t.Errorf("create space body keys = %v", body)
		}
		policy, ok := body["policy"].(map[string]any)
		if !ok {
			t.Fatalf("policy = %v", body["policy"])
		}
		if policy["$type"] != "org.atgrp.policy" {
			t.Errorf("policy type = %v", policy["$type"])
		}
		if policy["publicRead"] != false {
			t.Errorf("publicRead = %v, want false", policy["publicRead"])
		}
		grants, ok := policy["grants"].([]any)
		if !ok || len(grants) != 1 {
			t.Fatalf("grants = %v", policy["grants"])
		}
		grant, ok := grants[0].(map[string]any)
		if !ok {
			t.Fatalf("grant = %v", grants[0])
		}
		if grant["role"] != "member" || grant["read"] != true || grant["write"] != true {
			t.Errorf("grant = %v", grant)
		}
		assertRevoked(t, host, testGroupJWT)
	})

	t.Run("mismatched uri", func(t *testing.T) {
		host := newGroupHost(t, nil)
		client, xrpc := newClient(t, host.url)
		xrpc.respond = respondScript(map[string]string{
			nsidCreateSpaceCall: `{"space":"at://did:plc:other/space/org.example.videos/self"}`,
		})
		if _, err := client.CreateSpace(context.Background(), userAccount(), testGroupDID, testSpaceType); err == nil {
			t.Fatal("expected a mismatched space URI to be rejected")
		}
		assertRevoked(t, host, testGroupJWT)
	})

	t.Run("distinct tids across spaces", func(t *testing.T) {
		host := newGroupHost(t, nil)
		client, xrpc := newClient(t, host.url)
		xrpc.respond = func(call xrpcCall) (string, error) {
			if call.NSID == testServiceAuthNSID {
				return fmt.Sprintf(`{"token":%q}`, testServiceJWT), nil
			}
			if call.NSID == nsidCreateSpaceCall {
				body := bodyMap(t, call.Body)
				skey, _ := body["skey"].(string)
				return fmt.Sprintf(`{"space":%q}`, prefix+skey), nil
			}
			return "", fmt.Errorf("unexpected nsid %q", call.NSID)
		}
		first, err := client.CreateSpace(context.Background(), userAccount(), testGroupDID, testSpaceType)
		if err != nil {
			t.Fatalf("first CreateSpace: %v", err)
		}
		second, err := client.CreateSpace(context.Background(), userAccount(), testGroupDID, testSpaceType)
		if err != nil {
			t.Fatalf("second CreateSpace: %v", err)
		}
		if first == second {
			t.Fatalf("two CreateSpace calls produced identical URIs %q", first)
		}
	})

	t.Run("xrpc error", func(t *testing.T) {
		host := newGroupHost(t, nil)
		client, xrpc := newClient(t, host.url)
		xrpc.respond = func(call xrpcCall) (string, error) {
			if call.NSID == testServiceAuthNSID {
				return fmt.Sprintf(`{"token":%q}`, testServiceJWT), nil
			}
			return "", &spaces.XRPCError{Status: http.StatusForbidden, Name: "Forbidden"}
		}
		if _, err := client.CreateSpace(context.Background(), userAccount(), testGroupDID, testSpaceType); !errors.Is(err, spaces.ErrForbidden) {
			t.Fatalf("error = %v, want ErrForbidden", err)
		}
		assertRevoked(t, host, testGroupJWT)
	})
}

func TestDeleteSpaceUsesFreshGroupAuth(t *testing.T) {
	host := newGroupHost(t, nil)
	client, xrpc := newClient(t, host.url)
	xrpc.respond = respondScript(map[string]string{nsidDeleteSpaceCall: `{}`})

	for i := 0; i < 2; i++ {
		if err := client.DeleteSpace(context.Background(), userAccount(), testGroupDID, membersSpace()); err != nil {
			t.Fatalf("DeleteSpace: %v", err)
		}
	}

	if got := len(host.withPath(testGroupAuthPath)); got != 2 {
		t.Errorf("group auth requests = %d, want one per group call", got)
	}
	if got := xrpc.countNSID(testServiceAuthNSID); got != 2 {
		t.Errorf("service auth calls = %d, want one per group call", got)
	}
	deletes := xrpc.byNSID(nsidDeleteSpaceCall)
	if len(deletes) != 2 {
		t.Fatalf("delete space calls = %d, want 2", len(deletes))
	}
	for _, call := range deletes {
		if call.Account.DID != testGroupDID || call.Account.AccessJWT != testGroupJWT || call.Account.DPoP == nil {
			t.Errorf("delete space account = %+v", call.Account)
		}
		body := bodyMap(t, call.Body)
		if body["space"] != membersSpace() || len(body) != 1 {
			t.Errorf("delete space body = %v", body)
		}
	}
	if got := len(host.withPath(testRevokePath)); got != 2 {
		t.Errorf("revoke calls = %d, want 2", got)
	}
}

func TestRequestJoin(t *testing.T) {
	host := newGroupHost(t, nil)
	client, xrpc := newClient(t, host.url)
	xrpc.respond = respondScript(map[string]string{nsidRequestJoinCall: `{}`})

	if err := client.RequestJoin(context.Background(), userAccount(), testGroupDID); err != nil {
		t.Fatalf("RequestJoin: %v", err)
	}

	if got := xrpc.one(t, testServiceAuthNSID).Query.Get("lxm"); got != nsidRequestJoinCall {
		t.Errorf("service auth lxm = %q, want %q", got, nsidRequestJoinCall)
	}
	join := xrpc.one(t, nsidRequestJoinCall)
	if join.Method != http.MethodPost {
		t.Errorf("request join method = %s, want POST", join.Method)
	}
	if join.Account.DID != testUserDID || join.Account.AccessJWT != testServiceJWT || join.Account.DPoP != nil {
		t.Errorf("request join account = %+v", join.Account)
	}
	body := bodyMap(t, join.Body)
	if body["group"] != testGroupDID || len(body) != 1 {
		t.Errorf("request join body = %v", body)
	}
	if got := len(host.withPath(testGroupAuthPath)); got != 0 {
		t.Errorf("group auth requests = %d, want none", got)
	}
}

func TestAdmitMemberPutRecordShape(t *testing.T) {
	host := newGroupHost(t, nil)
	client, xrpc := newClient(t, host.url)
	xrpc.respond = respondScript(map[string]string{nsidPutRecordCall: `{}`})

	before := time.Now().Add(-time.Minute)
	if err := client.AdmitMember(context.Background(), userAccount(), testGroupDID, testMemberDID); err != nil {
		t.Fatalf("AdmitMember: %v", err)
	}

	auth := host.only(t, testGroupAuthPath)
	if got := decodeBody(t, auth.Body)["space"]; got != membersSpace() {
		t.Errorf("group auth space = %v, want %q", got, membersSpace())
	}

	put := xrpc.one(t, nsidPutRecordCall)
	if put.Method != http.MethodPost {
		t.Errorf("put record method = %s, want POST", put.Method)
	}
	body := bodyMap(t, put.Body)
	want := map[string]any{
		"repo":       testGroupDID,
		"space":      membersSpace(),
		"collection": "org.atgrp.membership",
		"rkey":       testMemberDID,
	}
	if len(body) != 5 {
		t.Errorf("put record body keys = %v", body)
	}
	for key, value := range want {
		if body[key] != value {
			t.Errorf("put record body[%q] = %v, want %v", key, body[key], value)
		}
	}
	record, ok := body["record"].(map[string]any)
	if !ok {
		t.Fatalf("record = %v", body["record"])
	}
	if record["$type"] != "org.atgrp.membership" {
		t.Errorf("record type = %v", record["$type"])
	}
	roles, ok := record["roles"].([]any)
	if !ok || len(roles) != 1 || roles[0] != "member" {
		t.Errorf("roles = %v", record["roles"])
	}
	raw, ok := record["createdAt"].(string)
	if !ok {
		t.Fatalf("createdAt = %v", record["createdAt"])
	}
	createdAt, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		t.Fatalf("createdAt = %q: %v", raw, err)
	}
	if createdAt.Before(before) || createdAt.After(time.Now().Add(time.Minute)) {
		t.Errorf("createdAt = %v, want the current time", createdAt)
	}
	assertRevoked(t, host, testGroupJWT)
}

func TestEjectMemberDeleteRecordShape(t *testing.T) {
	host := newGroupHost(t, nil)
	client, xrpc := newClient(t, host.url)
	xrpc.respond = respondScript(map[string]string{nsidDeleteRecordCall: `{}`})

	if err := client.EjectMember(context.Background(), userAccount(), testGroupDID, testMemberDID); err != nil {
		t.Fatalf("EjectMember: %v", err)
	}

	auth := host.only(t, testGroupAuthPath)
	if got := decodeBody(t, auth.Body)["space"]; got != membersSpace() {
		t.Errorf("group auth space = %v, want %q", got, membersSpace())
	}

	del := xrpc.one(t, nsidDeleteRecordCall)
	if del.Method != http.MethodPost {
		t.Errorf("delete record method = %s, want POST", del.Method)
	}
	if del.Account.DID != testGroupDID || del.Account.DPoP == nil {
		t.Errorf("delete record account = %+v", del.Account)
	}
	body := bodyMap(t, del.Body)
	want := map[string]any{
		"repo":       testGroupDID,
		"space":      membersSpace(),
		"collection": "org.atgrp.membership",
		"rkey":       testMemberDID,
	}
	if len(body) != len(want) {
		t.Errorf("delete record body = %v, want exactly %v", body, want)
	}
	for key, value := range want {
		if body[key] != value {
			t.Errorf("delete record body[%q] = %v, want %v", key, body[key], value)
		}
	}
	assertRevoked(t, host, testGroupJWT)
}

func TestLeaveGroup(t *testing.T) {
	host := newGroupHost(t, nil)
	client, xrpc := newClient(t, host.url)
	xrpc.respond = respondScript(map[string]string{nsidLeaveGroupCall: `{}`})

	if err := client.LeaveGroup(context.Background(), userAccount(), testGroupDID); err != nil {
		t.Fatalf("LeaveGroup: %v", err)
	}

	if got := xrpc.one(t, testServiceAuthNSID).Query.Get("lxm"); got != nsidLeaveGroupCall {
		t.Errorf("service auth lxm = %q, want %q", got, nsidLeaveGroupCall)
	}
	leave := xrpc.one(t, nsidLeaveGroupCall)
	if leave.Method != http.MethodPost {
		t.Errorf("leave group method = %s, want POST", leave.Method)
	}
	if leave.Account.DID != testUserDID || leave.Account.AccessJWT != testServiceJWT || leave.Account.DPoP != nil {
		t.Errorf("leave group account = %+v", leave.Account)
	}
	body := bodyMap(t, leave.Body)
	if body["group"] != testGroupDID || len(body) != 1 {
		t.Errorf("leave group body = %v", body)
	}
	if got := len(host.withPath(testGroupAuthPath)); got != 0 {
		t.Errorf("group auth requests = %d, want none", got)
	}
}

func TestGetGroup(t *testing.T) {
	const payload = `{"did":"did:plc:group","handle":"waffle.groups.example.com","displayName":"Waffle","memberCount":3,"viewerRoles":["member","admin"],"spaces":["at://did:plc:group/space/org.example.videos/self"]}`
	host := newGroupHost(t, nil)
	client, xrpc := newClient(t, host.url)
	xrpc.respond = respondScript(map[string]string{nsidGetGroupCall: payload})

	info, err := client.GetGroup(context.Background(), userAccount(), testGroupDID)
	if err != nil {
		t.Fatalf("GetGroup: %v", err)
	}
	if info.DID != testGroupDID || info.Handle != "waffle.groups.example.com" || info.DisplayName != "Waffle" {
		t.Errorf("group info = %+v", info)
	}
	if info.MemberCount != 3 {
		t.Errorf("member count = %d", info.MemberCount)
	}
	if len(info.ViewerRoles) != 2 || info.ViewerRoles[0] != "member" || info.ViewerRoles[1] != "admin" {
		t.Errorf("viewer roles = %v", info.ViewerRoles)
	}
	if len(info.Spaces) != 1 || info.Spaces[0] != "at://did:plc:group/space/org.example.videos/self" {
		t.Errorf("spaces = %v", info.Spaces)
	}

	if got := xrpc.one(t, testServiceAuthNSID).Query.Get("lxm"); got != nsidGetGroupCall {
		t.Errorf("service auth lxm = %q, want %q", got, nsidGetGroupCall)
	}
	call := xrpc.one(t, nsidGetGroupCall)
	if call.Method != http.MethodGet {
		t.Errorf("get group method = %s, want GET", call.Method)
	}
	if got := call.Query.Get("group"); got != testGroupDID {
		t.Errorf("get group query = %q", got)
	}
	if call.Account.DID != testUserDID || call.Account.AccessJWT != testServiceJWT || call.Account.DPoP != nil {
		t.Errorf("get group account = %+v", call.Account)
	}
}

func TestErrorsAreXRPCError(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{name: "401 unauthorized", status: http.StatusUnauthorized, body: `{"error":"AuthenticationRequired"}`, want: spaces.ErrUnauthorized},
		{name: "403 forbidden", status: http.StatusForbidden, body: `{"error":"Forbidden"}`, want: spaces.ErrForbidden},
		{name: "400 record not found", status: http.StatusBadRequest, body: `{"error":"RecordNotFound"}`, want: spaces.ErrNotFound},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			host := newGroupHost(t, func(hostRequest) (int, http.Header, string) {
				return test.status, nil, test.body
			})
			client, xrpc := newClient(t, host.url)

			err := client.AdmitMember(context.Background(), userAccount(), testGroupDID, testMemberDID)
			if !errors.Is(err, test.want) {
				t.Fatalf("error = %v, want %v", err, test.want)
			}
			var xerr *spaces.XRPCError
			if !errors.As(err, &xerr) || xerr.Status != test.status {
				t.Fatalf("error = %v, want *spaces.XRPCError with status %d", err, test.status)
			}
			if got := xrpc.countNSID(nsidPutRecordCall); got != 0 {
				t.Errorf("put record calls = %d, want 0", got)
			}
			if got := len(host.withPath(testRevokePath)); got != 0 {
				t.Errorf("revoke calls = %d, want none without a token", got)
			}
		})
	}

	t.Run("service auth failure", func(t *testing.T) {
		host := newGroupHost(t, nil)
		client, xrpc := newClient(t, host.url)
		xrpc.respond = func(xrpcCall) (string, error) {
			return "", &spaces.XRPCError{Status: http.StatusUnauthorized}
		}
		err := client.RequestJoin(context.Background(), userAccount(), testGroupDID)
		if !errors.Is(err, spaces.ErrUnauthorized) {
			t.Fatalf("error = %v, want ErrUnauthorized", err)
		}
		if got := len(host.withPath(testGroupAuthPath)); got != 0 {
			t.Errorf("group auth requests = %d, want none", got)
		}
	})
}

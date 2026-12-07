package atbackend

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"waffle-app/internal/atproto/groups"
	"waffle-app/internal/atproto/spaces"
	"waffle-app/internal/storage"
)

// convAccounts is a fake AccountSource keyed by DID.
type convAccounts struct {
	mu        sync.Mutex
	accounts  map[string]spaces.Account
	errs      map[string]error
	refreshed []string
}

func (a *convAccounts) Account(ctx context.Context, did string) (spaces.Account, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err, ok := a.errs[did]; ok {
		return spaces.Account{}, err
	}
	acct, ok := a.accounts[did]
	if !ok {
		return spaces.Account{}, errors.New("no account for " + did)
	}
	return acct, nil
}

func (a *convAccounts) ForceRefresh(ctx context.Context, did, rejectedAccessJWT string) (spaces.Account, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.refreshed = append(a.refreshed, did)
	if err, ok := a.errs[did]; ok {
		return spaces.Account{}, err
	}
	acct := a.accounts[did]
	acct.AccessJWT = "fresh"
	a.accounts[did] = acct
	return acct, nil
}

// convSpaces is a fake SpacesAPI that records the calls the handlers make.
type convSpaces struct {
	mu sync.Mutex

	nextSpaceURI string

	createSpaceErr  error
	putMemberErr    error
	removeMemberErr error
	deleteSpaceErr  error

	createdSpaces []string
	putCalls      []string
	removeCalls   []string
	deletedSpaces []string

	// onPutMember and onRemoveMember run inside the matching call, so a test
	// can assert ordering or force a failure at that point.
	onPutMember    func()
	onRemoveMember func()
}

func (f *convSpaces) CreateSpace(ctx context.Context, owner spaces.Account, spaceType string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.createSpaceErr != nil {
		return "", f.createSpaceErr
	}
	if spaceType != SpaceType {
		return "", errors.New("unexpected space type " + spaceType)
	}
	uri := f.nextSpaceURI
	if uri == "" {
		uri = "at://" + owner.DID + "/space/app.waffle.conversation/new"
	}
	f.createdSpaces = append(f.createdSpaces, uri)
	return uri, nil
}

func (f *convSpaces) PutMember(ctx context.Context, owner spaces.Account, space, did string, read, write bool) error {
	if f.onPutMember != nil {
		f.onPutMember()
	}
	f.mu.Lock()
	f.putCalls = append(f.putCalls, space+"|"+did)
	err := f.putMemberErr
	f.mu.Unlock()
	if !read || !write {
		return errors.New("PutMember must grant read and write")
	}
	return err
}

func (f *convSpaces) RemoveMember(ctx context.Context, owner spaces.Account, space, did string) error {
	if f.onRemoveMember != nil {
		f.onRemoveMember()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removeCalls = append(f.removeCalls, space+"|"+did)
	return f.removeMemberErr
}

func (f *convSpaces) DeleteSpace(ctx context.Context, owner spaces.Account, space string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deletedSpaces = append(f.deletedSpaces, space)
	return f.deleteSpaceErr
}

func (f *convSpaces) ListMembers(ctx context.Context, owner spaces.Account, space, cursor string) ([]spaces.Member, string, error) {
	return nil, "", nil
}

func (f *convSpaces) UploadBlob(ctx context.Context, author spaces.Account, mime string, body io.Reader, size int64) (spaces.BlobRef, error) {
	return spaces.BlobRef{}, nil
}

func (f *convSpaces) CreateRecord(ctx context.Context, author spaces.Account, space, collection, rkey string, record any) (spaces.RecordRef, error) {
	return spaces.RecordRef{}, nil
}

func (f *convSpaces) DeleteRecord(ctx context.Context, author spaces.Account, space, collection, rkey string) error {
	return nil
}

func (f *convSpaces) GetSpaceCredential(ctx context.Context, viewer spaces.Account, space string, signer spaces.RequestSigner) (spaces.Credential, error) {
	return spaces.Credential{}, nil
}

func (f *convSpaces) GetRecord(ctx context.Context, cred spaces.Credential, repoDID, collection, rkey string, out any) (spaces.RecordRef, error) {
	return spaces.RecordRef{}, nil
}

func (f *convSpaces) ListRecords(ctx context.Context, cred spaces.Credential, repoDID, collection, cursor string) ([]spaces.Record, string, error) {
	return nil, "", nil
}

func (f *convSpaces) GetBlob(ctx context.Context, cred spaces.Credential, space, cid string) (io.ReadCloser, int64, error) {
	return nil, 0, nil
}

// convGroups is a fake GroupsAPI that records the group-host calls the
// handlers make and can fail any of them on demand.
type convGroups struct {
	mu sync.Mutex

	desc        groups.Description
	describeErr error

	nextGroupDID string
	nextSpaceURI string

	createGroupErr error
	createSpaceErr error
	deleteSpaceErr error
	requestJoinErr error
	admitErr       error
	ejectErr       error
	leaveErr       error

	// onRequestJoin and onAdmit run inside the matching call.
	onRequestJoin func()
	onAdmit       func()

	describeCalls       int
	handles             []string
	displayNames        []string
	createdGroups       []groups.Group
	createdSpaces       []string // groupDID|spaceType
	createSpaceAttempts int
	deletedSpaces       []string // groupDID|space
	requestJoins        []string // groupDID|viewerDID
	admitted            []string // groupDID|memberDID
	ejected             []string // groupDID|memberDID
	left                []string // groupDID|viewerDID
}

func (f *convGroups) DescribeHost(ctx context.Context) (groups.Description, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.describeCalls++
	if f.describeErr != nil {
		return groups.Description{}, f.describeErr
	}
	return f.desc, nil
}

func (f *convGroups) CreateGroup(ctx context.Context, user spaces.Account, handle, displayName string) (groups.Group, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.createGroupErr != nil {
		return groups.Group{}, f.createGroupErr
	}
	did := f.nextGroupDID
	if did == "" {
		did = convGroupDID
	}
	group := groups.Group{DID: did, MembersSpace: did + "/members", MetaSpace: did + "/meta"}
	f.handles = append(f.handles, handle)
	f.displayNames = append(f.displayNames, displayName)
	f.createdGroups = append(f.createdGroups, group)
	return group, nil
}

func (f *convGroups) CreateSpace(ctx context.Context, user spaces.Account, groupDID, spaceType string) (string, error) {
	f.mu.Lock()
	f.createSpaceAttempts++
	err := f.createSpaceErr
	uri := f.nextSpaceURI
	f.mu.Unlock()
	if err != nil {
		return "", err
	}
	if uri == "" {
		uri = convGroupSpaceURI
	}
	f.mu.Lock()
	f.createdSpaces = append(f.createdSpaces, groupDID+"|"+spaceType)
	f.mu.Unlock()
	return uri, nil
}

func (f *convGroups) DeleteSpace(ctx context.Context, user spaces.Account, groupDID, space string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deletedSpaces = append(f.deletedSpaces, groupDID+"|"+space)
	return f.deleteSpaceErr
}

func (f *convGroups) RequestJoin(ctx context.Context, user spaces.Account, groupDID string) error {
	if f.onRequestJoin != nil {
		f.onRequestJoin()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requestJoins = append(f.requestJoins, groupDID+"|"+user.DID)
	return f.requestJoinErr
}

func (f *convGroups) AdmitMember(ctx context.Context, user spaces.Account, groupDID, memberDID string) error {
	if f.onAdmit != nil {
		f.onAdmit()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.admitted = append(f.admitted, groupDID+"|"+memberDID)
	return f.admitErr
}

func (f *convGroups) EjectMember(ctx context.Context, user spaces.Account, groupDID, memberDID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ejected = append(f.ejected, groupDID+"|"+memberDID)
	return f.ejectErr
}

func (f *convGroups) LeaveGroup(ctx context.Context, user spaces.Account, groupDID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.left = append(f.left, groupDID+"|"+user.DID)
	return f.leaveErr
}

// convFixture is one test server plus its fakes and database.
type convFixture struct {
	srv      *Server
	db       *storage.DB
	spaces   *convSpaces
	accounts *convAccounts
	groups   *convGroups
}

const (
	convAliceDID    = "did:plc:alice"
	convBobDID      = "did:plc:bob"
	convMalloryDID  = "did:plc:mallory"
	convAliceHandle = "alice.test"
	convBobHandle   = "bob.test"

	convGroupDID      = "did:plc:wafflegroup"
	convGroupDomain   = ".groups.test"
	convGroupSpaceURI = "at:space/did:plc:wafflegroup/1"
)

var (
	convAlice   = Viewer{DID: convAliceDID, Handle: convAliceHandle}
	convBob     = Viewer{DID: convBobDID, Handle: convBobHandle}
	convMallory = Viewer{DID: convMalloryDID, Handle: "mallory.test"}
	// convNow is the fixed server clock for these tests.
	convNow = time.Date(2026, 5, 4, 12, 0, 0, 0, time.UTC)
)

func newConvFixture(t *testing.T) *convFixture {
	t.Helper()

	f, err := os.CreateTemp("", "waffle_conv_*.db")
	if err != nil {
		t.Fatalf("create temp db: %v", err)
	}
	f.Close()
	t.Cleanup(func() { os.Remove(f.Name()) })

	db, err := storage.New(f.Name())
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { db.Close() })

	for _, acct := range []struct{ did, handle string }{
		{convAliceDID, convAliceHandle},
		{convBobDID, convBobHandle},
		{convMalloryDID, "mallory.test"},
	} {
		if _, err := db.Exec(
			`INSERT INTO atp_accounts (did, handle, pds_url, access_jwt_enc, refresh_jwt_enc)
			 VALUES (?, ?, 'https://pds.test', x'00', x'00')`,
			acct.did, acct.handle,
		); err != nil {
			t.Fatalf("insert account: %v", err)
		}
	}

	spaceClient := &convSpaces{}
	accounts := &convAccounts{
		accounts: map[string]spaces.Account{
			convAliceDID:   {DID: convAliceDID, PDS: "https://pds.test", AccessJWT: "alice-token"},
			convBobDID:     {DID: convBobDID, PDS: "https://pds.test", AccessJWT: "bob-token"},
			convMalloryDID: {DID: convMalloryDID, PDS: "https://pds.test", AccessJWT: "mallory-token"},
		},
		errs: map[string]error{},
	}

	srv := &Server{
		DB:       db,
		Accounts: accounts,
		Spaces:   spaceClient,
		Now:      func() time.Time { return convNow },
	}
	groupClient := &convGroups{
		desc: groups.Description{DID: "did:plc:grouphost", Domains: []string{convGroupDomain}},
	}
	return &convFixture{srv: srv, db: db, spaces: spaceClient, accounts: accounts, groups: groupClient}
}

// enableGroups wires the fake group-host client, making the server create and
// join group-owned spaces instead of personal ones.
func (f *convFixture) enableGroups() {
	f.srv.Groups = f.groups
}

// seedConversation stores a conversation owned by alice without touching the
// fake space client.
func (f *convFixture) seedConversation(t *testing.T, id, spaceURI, title string) {
	t.Helper()
	if err := f.db.CreateATPConversation(id, spaceURI, convAliceDID, convAliceHandle, title); err != nil {
		t.Fatalf("seed conversation: %v", err)
	}
}

// seedGroupConversation stores a group-backed conversation owned by alice.
func (f *convFixture) seedGroupConversation(t *testing.T, id, spaceURI, title string) {
	t.Helper()
	if err := f.db.CreateATPConversationInGroup(id, spaceURI, convGroupDID, convAliceDID, convAliceHandle, title); err != nil {
		t.Fatalf("seed group conversation: %v", err)
	}
}

// invite records a pending invitation from alice, bypassing handle lookup.
func (f *convFixture) invite(t *testing.T, convID string, v Viewer) {
	t.Helper()
	if err := f.db.CreateATPInvite(convID, v.DID, v.Handle, convAliceDID); err != nil {
		t.Fatalf("seed invite: %v", err)
	}
}

// accept runs the accept handler for convID as v.
func (f *convFixture) accept(t *testing.T, convID string, v Viewer) *httptest.ResponseRecorder {
	t.Helper()
	return call(t, f.srv.acceptInvite, http.MethodPost, "/api/invites/"+convID+"/accept",
		map[string]string{"id": convID}, v, "")
}

// call runs a handler core with a path parameter and JSON body.
func call(t *testing.T, core func(http.ResponseWriter, *http.Request, Viewer), method, target string, pathValues map[string]string, v Viewer, body string) *httptest.ResponseRecorder {
	t.Helper()
	var r *http.Request
	if body == "" {
		r = httptest.NewRequest(method, target, nil)
	} else {
		r = httptest.NewRequest(method, target, strings.NewReader(body))
	}
	for k, val := range pathValues {
		r.SetPathValue(k, val)
	}
	rec := httptest.NewRecorder()
	core(rec, r, v)
	return rec
}

func decodeBody[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var out T
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	return out
}

func TestConvCreateConversation(t *testing.T) {
	f := newConvFixture(t)
	f.spaces.nextSpaceURI = "at://did:plc:alice/space/app.waffle.conversation/1"

	rec := call(t, f.srv.createConversation, http.MethodPost, "/api/conversations", nil, convAlice,
		`{"title":"  Friends  "}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d (%s), want 201", rec.Code, rec.Body.String())
	}

	got := decodeBody[map[string]any](t, rec)
	if got["title"] != "Friends" || got["role"] != "owner" || got["owner_did"] != convAliceDID {
		t.Fatalf("body = %v", got)
	}
	if got["space_uri"] != f.spaces.nextSpaceURI {
		t.Fatalf("space_uri = %v, want %s", got["space_uri"], f.spaces.nextSpaceURI)
	}
	id, _ := got["id"].(string)
	if id == "" || got["kind"] != "group" {
		t.Fatalf("missing id or kind: %v", got)
	}

	conv, err := f.db.GetATPConversation(id)
	if err != nil {
		t.Fatalf("GetATPConversation: %v", err)
	}
	if conv.Title != "Friends" || conv.Kind != "group" || conv.OwnerDID != convAliceDID {
		t.Fatalf("stored conversation = %+v", conv)
	}
	role, isMember, err := f.db.ATPMemberRole(id, convAliceDID)
	if err != nil || !isMember || role != "owner" {
		t.Fatalf("owner membership = %q %v %v", role, isMember, err)
	}
	if len(f.spaces.createdSpaces) != 1 {
		t.Fatalf("created spaces = %v", f.spaces.createdSpaces)
	}
}

func TestConvCreateConversationDefaultsTitle(t *testing.T) {
	f := newConvFixture(t)

	rec := call(t, f.srv.createConversation, http.MethodPost, "/api/conversations", nil, convAlice, "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d (%s), want 201", rec.Code, rec.Body.String())
	}
	got := decodeBody[map[string]any](t, rec)
	if got["title"] != defaultConversationTitle {
		t.Fatalf("title = %v, want %q", got["title"], defaultConversationTitle)
	}
}

func TestConvCreateConversationTruncatesLongTitle(t *testing.T) {
	f := newConvFixture(t)

	rec := call(t, f.srv.createConversation, http.MethodPost, "/api/conversations", nil, convAlice,
		`{"title":"`+strings.Repeat("x", maxConversationTitle+20)+`"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d (%s), want 201", rec.Code, rec.Body.String())
	}
	got := decodeBody[map[string]any](t, rec)
	if title, _ := got["title"].(string); len(title) != maxConversationTitle {
		t.Fatalf("title length = %d, want %d", len(title), maxConversationTitle)
	}
}

func TestConvCreateConversationSpaceFailure(t *testing.T) {
	f := newConvFixture(t)
	f.spaces.createSpaceErr = spaces.ErrForbidden

	rec := call(t, f.srv.createConversation, http.MethodPost, "/api/conversations", nil, convAlice, `{}`)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d (%s), want 403", rec.Code, rec.Body.String())
	}
	if got := f.conversationCount(t); got != 0 {
		t.Fatalf("conversations = %d, want 0", got)
	}
}

func TestConvCreateConversationReauthSignsOut(t *testing.T) {
	f := newConvFixture(t)
	f.accounts.errs[convAliceDID] = ErrReauthRequired

	rec := call(t, f.srv.createConversation, http.MethodPost, "/api/conversations", nil, convAlice, `{}`)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d (%s), want 401", rec.Code, rec.Body.String())
	}
}

func TestConvCreateConversationCleansUpSpaceOnDBFailure(t *testing.T) {
	f := newConvFixture(t)
	f.seedConversation(t, "existing", "at://space/existing", "Existing")
	f.spaces.nextSpaceURI = "at://space/existing" // force the UNIQUE space_uri failure

	rec := call(t, f.srv.createConversation, http.MethodPost, "/api/conversations", nil, convAlice, `{}`)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d (%s), want 500", rec.Code, rec.Body.String())
	}
	if len(f.spaces.deletedSpaces) != 1 || f.spaces.deletedSpaces[0] != "at://space/existing" {
		t.Fatalf("deleted spaces = %v, want cleanup of the new space", f.spaces.deletedSpaces)
	}
	if got := f.conversationCount(t); got != 1 {
		t.Fatalf("conversations = %d, want only the existing one", got)
	}
}

func TestConvListConversationsEmptyArray(t *testing.T) {
	f := newConvFixture(t)

	rec := call(t, f.srv.listConversations, http.MethodGet, "/api/conversations", nil,
		Viewer{DID: "did:plc:nobody", Handle: "nobody.test"}, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if body := strings.TrimSpace(rec.Body.String()); body != "[]" {
		t.Fatalf("body = %q, want []", body)
	}
}

func TestConvListConversationsNewCount(t *testing.T) {
	f := newConvFixture(t)
	f.seedConversation(t, "c1", "at://space/1", "Friends")
	if err := f.db.AddATPMember("c1", convBobDID, convBobHandle, "member"); err != nil {
		t.Fatalf("add member: %v", err)
	}
	seedConvVideo(t, f.db, "c1", "v1", convBobDID, convNow.Add(-time.Hour))

	rec := call(t, f.srv.listConversations, http.MethodGet, "/api/conversations", nil, convAlice, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	got := decodeBody[[]map[string]any](t, rec)
	if len(got) != 1 {
		t.Fatalf("conversations = %v", got)
	}
	c := got[0]
	if c["id"] != "c1" || c["title"] != "Friends" || c["kind"] != "group" ||
		c["role"] != "owner" || c["owner_did"] != convAliceDID {
		t.Fatalf("conversation = %v", c)
	}
	if c["new_count"] != float64(1) {
		t.Fatalf("new_count = %v, want 1", c["new_count"])
	}
	if _, ok := c["created_at"].(string); !ok {
		t.Fatalf("created_at missing: %v", c)
	}
}

func TestAcceptInvite(t *testing.T) {
	f := newConvFixture(t)
	f.seedConversation(t, "c1", "at://space/1", "Friends")
	f.invite(t, "c1", convBob)

	rec := f.accept(t, "c1", convBob)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	got := decodeBody[map[string]any](t, rec)
	if got["id"] != "c1" || got["role"] != "member" || got["owner_did"] != convAliceDID || got["title"] != "Friends" {
		t.Fatalf("body = %v", got)
	}
	if len(f.spaces.putCalls) != 1 || f.spaces.putCalls[0] != "at://space/1|"+convBobDID {
		t.Fatalf("put calls = %v", f.spaces.putCalls)
	}
	role, isMember, err := f.db.ATPMemberRole("c1", convBobDID)
	if err != nil || !isMember || role != "member" {
		t.Fatalf("membership = %q %v %v", role, isMember, err)
	}
}

func TestAcceptConversationOwnerReauth(t *testing.T) {
	f := newConvFixture(t)
	f.seedConversation(t, "c1", "at://space/1", "Friends")
	f.invite(t, "c1", convBob)
	f.accounts.errs[convAliceDID] = ErrReauthRequired

	rec := f.accept(t, "c1", convBob)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d (%s), want 503", rec.Code, rec.Body.String())
	}
	if _, isMember, err := f.db.ATPMemberRole("c1", convBobDID); err != nil || isMember {
		t.Fatalf("membership = %v, %v; want none", isMember, err)
	}
}

func TestAcceptConversationLocalFailureRevokesRemotely(t *testing.T) {
	f := newConvFixture(t)
	f.seedConversation(t, "c1", "at://space/1", "Friends")
	f.invite(t, "c1", convBob)
	// Closing the database after the remote grant makes the local member write
	// fail, which must trigger the compensating RemoveMember.
	f.spaces.onPutMember = func() { f.db.Close() }

	rec := f.accept(t, "c1", convBob)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d (%s), want 500", rec.Code, rec.Body.String())
	}
	if len(f.spaces.removeCalls) != 1 || f.spaces.removeCalls[0] != "at://space/1|"+convBobDID {
		t.Fatalf("remove calls = %v, want the compensating revoke", f.spaces.removeCalls)
	}
}

func TestMembers(t *testing.T) {
	f := newConvFixture(t)
	f.seedConversation(t, "c1", "at://space/1", "Friends")
	if err := f.db.AddATPMember("c1", convBobDID, convBobHandle, "member"); err != nil {
		t.Fatalf("add member: %v", err)
	}

	rec := call(t, f.srv.conversationMembers, http.MethodGet, "/api/conversations/c1/members",
		map[string]string{"id": "c1"}, convBob, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	got := decodeBody[struct {
		Members []map[string]any `json:"members"`
	}](t, rec)
	if len(got.Members) != 2 {
		t.Fatalf("members = %v", got.Members)
	}
	first := got.Members[0]
	if first["did"] != convAliceDID || first["handle"] != convAliceHandle || first["role"] != "owner" {
		t.Fatalf("owner row = %v", first)
	}
	second := got.Members[1]
	if second["did"] != convBobDID || second["handle"] != convBobHandle || second["role"] != "member" {
		t.Fatalf("member row = %v", second)
	}
}

func TestMembersRejectsNonMember(t *testing.T) {
	f := newConvFixture(t)
	f.seedConversation(t, "c1", "at://space/1", "Friends")

	rec := call(t, f.srv.conversationMembers, http.MethodGet, "/api/conversations/c1/members",
		map[string]string{"id": "c1"}, convMallory, "")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d (%s), want 403", rec.Code, rec.Body.String())
	}
}

func TestMarkSeen(t *testing.T) {
	f := newConvFixture(t)
	f.seedConversation(t, "c1", "at://space/1", "Friends")
	if err := f.db.AddATPMember("c1", convBobDID, convBobHandle, "member"); err != nil {
		t.Fatalf("add member: %v", err)
	}
	seedConvVideo(t, f.db, "c1", "v1", convAliceDID, convNow.Add(-time.Hour))

	if got := f.newCount(t, convBobDID); got != 1 {
		t.Fatalf("new_count before seen = %d, want 1", got)
	}

	rec := call(t, f.srv.markSeen, http.MethodPost, "/api/conversations/c1/seen",
		map[string]string{"id": "c1"}, convBob, "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d (%s), want 204", rec.Code, rec.Body.String())
	}

	members, err := f.db.ListATPMembers("c1")
	if err != nil {
		t.Fatalf("ListATPMembers: %v", err)
	}
	var bobSeen *time.Time
	for _, m := range members {
		if m.DID == convBobDID {
			bobSeen = m.LastSeenAt
		}
	}
	if bobSeen == nil || !bobSeen.Equal(convNow) {
		t.Fatalf("last_seen_at = %v, want %v", bobSeen, convNow)
	}

	// A video older than the seen time is no longer new.
	if got := f.newCount(t, convBobDID); got != 0 {
		t.Fatalf("new_count after seen = %d, want 0", got)
	}
}

func TestMarkSeenRejectsNonMember(t *testing.T) {
	f := newConvFixture(t)
	f.seedConversation(t, "c1", "at://space/1", "Friends")

	rec := call(t, f.srv.markSeen, http.MethodPost, "/api/conversations/c1/seen",
		map[string]string{"id": "c1"}, convMallory, "")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d (%s), want 403", rec.Code, rec.Body.String())
	}
}

func TestRenameConversation(t *testing.T) {
	f := newConvFixture(t)
	f.seedConversation(t, "c1", "at://space/1", "Friends")

	rec := call(t, f.srv.renameConversation, http.MethodPost, "/api/conversations/c1/rename",
		map[string]string{"id": "c1"}, convAlice, `{"title":"  Old Friends  "}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	if title := decodeBody[map[string]any](t, rec)["title"]; title != "Old Friends" {
		t.Fatalf("title = %v", title)
	}
	conv, err := f.db.GetATPConversation("c1")
	if err != nil {
		t.Fatalf("GetATPConversation: %v", err)
	}
	if conv.Title != "Old Friends" {
		t.Fatalf("stored title = %q", conv.Title)
	}
}

func TestRenameConversationOwnerOnly(t *testing.T) {
	f := newConvFixture(t)
	f.seedConversation(t, "c1", "at://space/1", "Friends")
	if err := f.db.AddATPMember("c1", convBobDID, convBobHandle, "member"); err != nil {
		t.Fatalf("add member: %v", err)
	}

	rec := call(t, f.srv.renameConversation, http.MethodPost, "/api/conversations/c1/rename",
		map[string]string{"id": "c1"}, convBob, `{"title":"Hijacked"}`)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d (%s), want 403", rec.Code, rec.Body.String())
	}
	conv, err := f.db.GetATPConversation("c1")
	if err != nil {
		t.Fatalf("GetATPConversation: %v", err)
	}
	if conv.Title != "Friends" {
		t.Fatalf("title changed to %q", conv.Title)
	}
}

func TestRenameConversationRejectsBadTitles(t *testing.T) {
	f := newConvFixture(t)
	f.seedConversation(t, "c1", "at://space/1", "Friends")

	for _, body := range []string{`{"title":"   "}`, `{"title":"` + strings.Repeat("x", maxConversationTitle+1) + `"}`} {
		rec := call(t, f.srv.renameConversation, http.MethodPost, "/api/conversations/c1/rename",
			map[string]string{"id": "c1"}, convAlice, body)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status for %s = %d (%s), want 400", body, rec.Code, rec.Body.String())
		}
	}
}

func TestRemoveMemberOwnerRemovesMember(t *testing.T) {
	f := newConvFixture(t)
	f.seedConversation(t, "c1", "at://space/1", "Friends")
	if err := f.db.AddATPMember("c1", convBobDID, convBobHandle, "member"); err != nil {
		t.Fatalf("add member: %v", err)
	}
	// The remote revoke must happen while the local membership still exists.
	memberPresentAtRevoke := false
	f.spaces.onRemoveMember = func() {
		_, isMember, _ := f.db.ATPMemberRole("c1", convBobDID)
		memberPresentAtRevoke = isMember
	}

	rec := call(t, f.srv.removeMember, http.MethodDelete, "/api/conversations/c1/members/"+convBobDID,
		map[string]string{"id": "c1", "username": convBobDID}, convAlice, "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d (%s), want 204", rec.Code, rec.Body.String())
	}
	if !memberPresentAtRevoke {
		t.Fatal("local membership was deleted before the remote revoke")
	}
	if len(f.spaces.removeCalls) != 1 || f.spaces.removeCalls[0] != "at://space/1|"+convBobDID {
		t.Fatalf("remove calls = %v", f.spaces.removeCalls)
	}
	if _, isMember, err := f.db.ATPMemberRole("c1", convBobDID); err != nil || isMember {
		t.Fatalf("membership = %v, %v; want none", isMember, err)
	}
}

func TestRemoveMemberSelf(t *testing.T) {
	f := newConvFixture(t)
	f.seedConversation(t, "c1", "at://space/1", "Friends")
	if err := f.db.AddATPMember("c1", convBobDID, convBobHandle, "member"); err != nil {
		t.Fatalf("add member: %v", err)
	}

	rec := call(t, f.srv.removeMember, http.MethodDelete, "/api/conversations/c1/members/"+convBobDID,
		map[string]string{"id": "c1", "username": convBobDID}, convBob, "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d (%s), want 204", rec.Code, rec.Body.String())
	}
	if len(f.spaces.removeCalls) != 1 || f.spaces.removeCalls[0] != "at://space/1|"+convBobDID {
		t.Fatalf("remove calls = %v", f.spaces.removeCalls)
	}
	if _, isMember, err := f.db.ATPMemberRole("c1", convBobDID); err != nil || isMember {
		t.Fatalf("membership = %v, %v; want none", isMember, err)
	}
}

func TestRemoveMemberCannotRemoveOther(t *testing.T) {
	f := newConvFixture(t)
	f.seedConversation(t, "c1", "at://space/1", "Friends")
	for _, member := range []struct{ did, handle string }{{convBobDID, convBobHandle}, {convMalloryDID, "mallory.test"}} {
		if err := f.db.AddATPMember("c1", member.did, member.handle, "member"); err != nil {
			t.Fatalf("add member: %v", err)
		}
	}

	rec := call(t, f.srv.removeMember, http.MethodDelete, "/api/conversations/c1/members/"+convMalloryDID,
		map[string]string{"id": "c1", "username": convMalloryDID}, convBob, "")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d (%s), want 403", rec.Code, rec.Body.String())
	}
	if len(f.spaces.removeCalls) != 0 {
		t.Fatalf("remove calls = %v, want none", f.spaces.removeCalls)
	}
	if _, isMember, err := f.db.ATPMemberRole("c1", convMalloryDID); err != nil || !isMember {
		t.Fatalf("mallory membership = %v, %v; want intact", isMember, err)
	}
}

func TestRemoveMemberOwnerCannotLeave(t *testing.T) {
	f := newConvFixture(t)
	f.seedConversation(t, "c1", "at://space/1", "Friends")

	rec := call(t, f.srv.removeMember, http.MethodDelete, "/api/conversations/c1/members/"+convAliceDID,
		map[string]string{"id": "c1", "username": convAliceDID}, convAlice, "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d (%s), want 409", rec.Code, rec.Body.String())
	}
	if len(f.spaces.removeCalls) != 0 {
		t.Fatalf("remove calls = %v, want none", f.spaces.removeCalls)
	}
	if _, isMember, err := f.db.ATPMemberRole("c1", convAliceDID); err != nil || !isMember {
		t.Fatalf("owner membership = %v, %v; want intact", isMember, err)
	}
}

func TestRemoveMemberUnknownTarget(t *testing.T) {
	f := newConvFixture(t)
	f.seedConversation(t, "c1", "at://space/1", "Friends")

	rec := call(t, f.srv.removeMember, http.MethodDelete, "/api/conversations/c1/members/"+convBobDID,
		map[string]string{"id": "c1", "username": convBobDID}, convAlice, "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d (%s), want 404", rec.Code, rec.Body.String())
	}
	if len(f.spaces.removeCalls) != 0 {
		t.Fatalf("remove calls = %v, want none", f.spaces.removeCalls)
	}
}

func TestRemoveMemberRejectsNonMember(t *testing.T) {
	f := newConvFixture(t)
	f.seedConversation(t, "c1", "at://space/1", "Friends")

	rec := call(t, f.srv.removeMember, http.MethodDelete, "/api/conversations/c1/members/"+convAliceDID,
		map[string]string{"id": "c1", "username": convAliceDID}, convMallory, "")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d (%s), want 403", rec.Code, rec.Body.String())
	}
}

func TestRemoveMemberRemoteFailureKeepsLocal(t *testing.T) {
	f := newConvFixture(t)
	f.seedConversation(t, "c1", "at://space/1", "Friends")
	if err := f.db.AddATPMember("c1", convBobDID, convBobHandle, "member"); err != nil {
		t.Fatalf("add member: %v", err)
	}
	f.spaces.removeMemberErr = spaces.ErrForbidden

	rec := call(t, f.srv.removeMember, http.MethodDelete, "/api/conversations/c1/members/"+convBobDID,
		map[string]string{"id": "c1", "username": convBobDID}, convAlice, "")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d (%s), want 403", rec.Code, rec.Body.String())
	}
	if _, isMember, err := f.db.ATPMemberRole("c1", convBobDID); err != nil || !isMember {
		t.Fatalf("membership = %v, %v; want intact after a remote failure", isMember, err)
	}
}

func TestRemoveMemberOwnerReauth(t *testing.T) {
	f := newConvFixture(t)
	f.seedConversation(t, "c1", "at://space/1", "Friends")
	if err := f.db.AddATPMember("c1", convBobDID, convBobHandle, "member"); err != nil {
		t.Fatalf("add member: %v", err)
	}
	f.accounts.errs[convAliceDID] = ErrReauthRequired

	rec := call(t, f.srv.removeMember, http.MethodDelete, "/api/conversations/c1/members/"+convBobDID,
		map[string]string{"id": "c1", "username": convBobDID}, convBob, "")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d (%s), want 503", rec.Code, rec.Body.String())
	}
	if _, isMember, err := f.db.ATPMemberRole("c1", convBobDID); err != nil || !isMember {
		t.Fatalf("membership = %v, %v; want intact", isMember, err)
	}
}

// conversationCount reports how many atp_conversations rows exist.
func (f *convFixture) conversationCount(t *testing.T) int {
	t.Helper()
	var count int
	if err := f.db.QueryRow(`SELECT COUNT(*) FROM atp_conversations`).Scan(&count); err != nil {
		t.Fatalf("count conversations: %v", err)
	}
	return count
}

// newCount reports the viewer's unread count for the only seeded conversation.
func (f *convFixture) newCount(t *testing.T, did string) int {
	t.Helper()
	summaries, err := f.db.ListATPConversationsForDID(did)
	if err != nil {
		t.Fatalf("ListATPConversationsForDID: %v", err)
	}
	if len(summaries) != 1 {
		t.Fatalf("conversations = %+v, want 1", summaries)
	}
	return summaries[0].NewCount
}

// seedConvVideo inserts an atp_videos row, standing in for the upload slice.
func seedConvVideo(t *testing.T, db *storage.DB, convID, id, authorDID string, createdAt time.Time) {
	t.Helper()
	if _, err := db.Exec(
		`INSERT INTO atp_videos
		   (id, conversation_id, author_did, rkey, record_cid, video_cid, video_size, created_at)
		 VALUES (?, ?, ?, ?, 'bafyrec', 'bafyvid', 100, ?)`,
		id, convID, authorDID, id, createdAt.Format(time.RFC3339Nano),
	); err != nil {
		t.Fatalf("seed video: %v", err)
	}
}

func TestConvCreateConversationPersonalWhenNoGroups(t *testing.T) {
	f := newConvFixture(t)
	f.spaces.nextSpaceURI = "at://did:plc:alice/space/app.waffle.conversation/personal"

	rec := call(t, f.srv.createConversation, http.MethodPost, "/api/conversations", nil, convAlice,
		`{"title":"Personal"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d (%s), want 201", rec.Code, rec.Body.String())
	}

	id, _ := decodeBody[map[string]any](t, rec)["id"].(string)
	conv, err := f.db.GetATPConversation(id)
	if err != nil {
		t.Fatalf("GetATPConversation: %v", err)
	}
	if conv.GroupDID != "" {
		t.Fatalf("group_did = %q, want empty for a personal conversation", conv.GroupDID)
	}
	if conv.SpaceURI != f.spaces.nextSpaceURI {
		t.Fatalf("space_uri = %q, want %q", conv.SpaceURI, f.spaces.nextSpaceURI)
	}
	if f.groups.describeCalls != 0 || len(f.groups.createdGroups) != 0 || len(f.groups.createdSpaces) != 0 {
		t.Fatalf("group host was used for a personal conversation: %+v", f.groups)
	}
}

func TestConvCreateConversationGroupBacked(t *testing.T) {
	f := newConvFixture(t)
	f.enableGroups()

	rec := call(t, f.srv.createConversation, http.MethodPost, "/api/conversations", nil, convAlice,
		`{"title":"  Group Waffle  "}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d (%s), want 201", rec.Code, rec.Body.String())
	}

	got := decodeBody[map[string]any](t, rec)
	if got["role"] != "owner" || got["owner_did"] != convAliceDID || got["title"] != "Group Waffle" {
		t.Fatalf("body = %v", got)
	}
	if got["space_uri"] != convGroupSpaceURI {
		t.Fatalf("space_uri = %v, want %s", got["space_uri"], convGroupSpaceURI)
	}

	id, _ := got["id"].(string)
	conv, err := f.db.GetATPConversation(id)
	if err != nil {
		t.Fatalf("GetATPConversation: %v", err)
	}
	if conv.GroupDID != convGroupDID {
		t.Fatalf("group_did = %q, want %q", conv.GroupDID, convGroupDID)
	}
	if conv.SpaceURI != convGroupSpaceURI || conv.Title != "Group Waffle" || conv.OwnerDID != convAliceDID {
		t.Fatalf("stored conversation = %+v", conv)
	}
	if role, isMember, err := f.db.ATPMemberRole(id, convAliceDID); err != nil || !isMember || role != "owner" {
		t.Fatalf("owner membership = %q %v %v", role, isMember, err)
	}

	if len(f.groups.createdGroups) != 1 || len(f.groups.createdSpaces) != 1 {
		t.Fatalf("group calls = %+v", f.groups)
	}
	if handle := f.groups.handles[0]; !regexp.MustCompile(`^wf[a-z2-7]{10}\.groups\.test$`).MatchString(handle) {
		t.Fatalf("group handle = %q, want wf + 10 base32 chars + domain", handle)
	}
	if f.groups.displayNames[0] != "Group Waffle" {
		t.Fatalf("group display name = %q", f.groups.displayNames[0])
	}
	if f.groups.createdSpaces[0] != convGroupDID+"|"+SpaceType {
		t.Fatalf("created space = %q, want the group did and the waffle space type", f.groups.createdSpaces[0])
	}
	if len(f.spaces.createdSpaces) != 0 {
		t.Fatalf("personal spaces = %v, want none for a group-backed conversation", f.spaces.createdSpaces)
	}
}

func TestConvCreateGroupSpace401DoesNotReplayCreateGroup(t *testing.T) {
	f := newConvFixture(t)
	f.enableGroups()
	f.groups.createSpaceErr = &spaces.XRPCError{Status: http.StatusUnauthorized, Name: "AuthRequired"}

	rec := call(t, f.srv.createConversation, http.MethodPost, "/api/conversations", nil, convAlice, `{}`)
	// A bare upstream 401 is not ErrReauthRequired, so writeUpstreamErr reports 502.
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d (%s), want 502", rec.Code, rec.Body.String())
	}
	// withAccount retries CreateSpace once after a refresh, but CreateGroup must
	// never be replayed: that would mint a duplicate orphaned group.
	if f.groups.createSpaceAttempts != 2 {
		t.Fatalf("create space attempts = %d, want 2", f.groups.createSpaceAttempts)
	}
	if len(f.groups.createdGroups) != 1 {
		t.Fatalf("created groups = %d, want exactly 1", len(f.groups.createdGroups))
	}
	if got := f.conversationCount(t); got != 0 {
		t.Fatalf("conversations = %d, want 0", got)
	}
	if len(f.groups.deletedSpaces) != 0 {
		t.Fatalf("deleted spaces = %v, want none", f.groups.deletedSpaces)
	}
}

func TestConvCreateGroupSpaceFailure(t *testing.T) {
	f := newConvFixture(t)
	f.enableGroups()
	f.groups.createSpaceErr = errors.New("host exploded")

	rec := call(t, f.srv.createConversation, http.MethodPost, "/api/conversations", nil, convAlice, `{}`)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d (%s), want 502", rec.Code, rec.Body.String())
	}
	if got := f.conversationCount(t); got != 0 {
		t.Fatalf("conversations = %d, want 0", got)
	}
	if len(f.groups.deletedSpaces) != 0 {
		t.Fatalf("deleted spaces = %v, want none", f.groups.deletedSpaces)
	}
}

func TestConvCreateGroupDescribeHostFailure(t *testing.T) {
	f := newConvFixture(t)
	f.enableGroups()
	f.groups.describeErr = spaces.ErrForbidden

	rec := call(t, f.srv.createConversation, http.MethodPost, "/api/conversations", nil, convAlice, `{}`)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d (%s), want 403", rec.Code, rec.Body.String())
	}
	if len(f.groups.createdGroups) != 0 {
		t.Fatalf("created groups = %v, want none", f.groups.createdGroups)
	}
}

func TestConvCreateGroupDBFailureDeletesSpace(t *testing.T) {
	f := newConvFixture(t)
	f.enableGroups()
	f.seedConversation(t, "existing", convGroupSpaceURI, "Existing")
	f.groups.nextSpaceURI = convGroupSpaceURI // force the UNIQUE space_uri failure

	rec := call(t, f.srv.createConversation, http.MethodPost, "/api/conversations", nil, convAlice, `{}`)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d (%s), want 500", rec.Code, rec.Body.String())
	}
	want := []string{convGroupDID + "|" + convGroupSpaceURI}
	if len(f.groups.deletedSpaces) != 1 || f.groups.deletedSpaces[0] != want[0] {
		t.Fatalf("deleted spaces = %v, want %v", f.groups.deletedSpaces, want)
	}
	if got := f.conversationCount(t); got != 1 {
		t.Fatalf("conversations = %d, want only the existing one", got)
	}
}

func TestAcceptGroupConversationRequestAndAdmit(t *testing.T) {
	f := newConvFixture(t)
	f.enableGroups()
	f.seedGroupConversation(t, "c1", convGroupSpaceURI, "Friends")
	f.invite(t, "c1", convBob)

	rec := f.accept(t, "c1", convBob)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	got := decodeBody[map[string]any](t, rec)
	if got["id"] != "c1" || got["role"] != "member" || got["owner_did"] != convAliceDID {
		t.Fatalf("body = %v", got)
	}
	if want := convGroupDID + "|" + convBobDID; len(f.groups.requestJoins) != 1 || f.groups.requestJoins[0] != want {
		t.Fatalf("request joins = %v, want %v", f.groups.requestJoins, want)
	}
	if want := convGroupDID + "|" + convBobDID; len(f.groups.admitted) != 1 || f.groups.admitted[0] != want {
		t.Fatalf("admitted = %v, want %v", f.groups.admitted, want)
	}
	if len(f.spaces.putCalls) != 0 {
		t.Fatalf("personal put calls = %v, want none", f.spaces.putCalls)
	}
	if role, isMember, err := f.db.ATPMemberRole("c1", convBobDID); err != nil || !isMember || role != "member" {
		t.Fatalf("membership = %q %v %v", role, isMember, err)
	}
}

func TestAcceptGroupAlreadyPendingAdmits(t *testing.T) {
	f := newConvFixture(t)
	f.enableGroups()
	f.seedGroupConversation(t, "c1", convGroupSpaceURI, "Friends")
	f.invite(t, "c1", convBob)
	f.groups.requestJoinErr = &spaces.XRPCError{Status: http.StatusConflict, Name: "AlreadyPending"}

	rec := f.accept(t, "c1", convBob)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	if len(f.groups.admitted) != 1 {
		t.Fatalf("admitted = %v, want the owner to admit the pending viewer", f.groups.admitted)
	}
	if _, isMember, err := f.db.ATPMemberRole("c1", convBobDID); err != nil || !isMember {
		t.Fatalf("membership = %v, %v; want member", isMember, err)
	}
}

func TestAcceptGroupAlreadyMemberReconcilesWithoutAdmitOrEject(t *testing.T) {
	f := newConvFixture(t)
	f.enableGroups()
	f.seedGroupConversation(t, "c1", convGroupSpaceURI, "Friends")
	f.invite(t, "c1", convBob)
	f.groups.requestJoinErr = &spaces.XRPCError{Status: http.StatusConflict, Name: "AlreadyMember"}

	rec := f.accept(t, "c1", convBob)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	if len(f.groups.admitted) != 0 {
		t.Fatalf("admitted = %v, want none for an existing group member", f.groups.admitted)
	}
	if role, isMember, err := f.db.ATPMemberRole("c1", convBobDID); err != nil || !isMember || role != "member" {
		t.Fatalf("membership = %q %v %v", role, isMember, err)
	}
}

func TestAcceptGroupLocalFailureEjectsOnlyWhenAdmitted(t *testing.T) {
	t.Run("admitted", func(t *testing.T) {
		f := newConvFixture(t)
		f.enableGroups()
		f.seedGroupConversation(t, "c1", convGroupSpaceURI, "Friends")
		f.invite(t, "c1", convBob)
		f.invite(t, "c1", convBob)
		// Closing the database after the admit makes the local member write fail,
		// which must trigger the compensating EjectMember.
		f.groups.onAdmit = func() { f.db.Close() }

		rec := f.accept(t, "c1", convBob)
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d (%s), want 500", rec.Code, rec.Body.String())
		}
		if want := convGroupDID + "|" + convBobDID; len(f.groups.ejected) != 1 || f.groups.ejected[0] != want {
			t.Fatalf("ejected = %v, want %v", f.groups.ejected, want)
		}
	})

	t.Run("already member", func(t *testing.T) {
		f := newConvFixture(t)
		f.enableGroups()
		f.seedGroupConversation(t, "c1", convGroupSpaceURI, "Friends")
		f.invite(t, "c1", convBob)
		f.groups.requestJoinErr = &spaces.XRPCError{Status: http.StatusConflict, Name: "AlreadyMember"}
		f.groups.onRequestJoin = func() { f.db.Close() }

		rec := f.accept(t, "c1", convBob)
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d (%s), want 500", rec.Code, rec.Body.String())
		}
		if len(f.groups.ejected) != 0 {
			t.Fatalf("ejected = %v, want none: the member was already upstream", f.groups.ejected)
		}
	})
}

func TestAcceptGroupOwnerReauth503(t *testing.T) {
	f := newConvFixture(t)
	f.enableGroups()
	f.seedGroupConversation(t, "c1", convGroupSpaceURI, "Friends")
	f.invite(t, "c1", convBob)
	f.accounts.errs[convAliceDID] = ErrReauthRequired

	rec := f.accept(t, "c1", convBob)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d (%s), want 503", rec.Code, rec.Body.String())
	}
	if got := decodeBody[map[string]any](t, rec)["error"]; got != "owner_reauth_required" {
		t.Fatalf("error = %v, want owner_reauth_required", got)
	}
	if _, isMember, err := f.db.ATPMemberRole("c1", convBobDID); err != nil || isMember {
		t.Fatalf("membership = %v, %v; want none", isMember, err)
	}
}

func TestAcceptGroupViewerReauth401(t *testing.T) {
	f := newConvFixture(t)
	f.enableGroups()
	f.seedGroupConversation(t, "c1", convGroupSpaceURI, "Friends")
	f.invite(t, "c1", convBob)
	f.accounts.errs[convBobDID] = ErrReauthRequired

	rec := f.accept(t, "c1", convBob)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d (%s), want 401", rec.Code, rec.Body.String())
	}
	if len(f.groups.requestJoins) != 0 {
		t.Fatalf("request joins = %v, want none", f.groups.requestJoins)
	}
}

func TestAcceptGroupUnavailableWhenNoGroupHost503(t *testing.T) {
	f := newConvFixture(t)
	f.seedGroupConversation(t, "c1", convGroupSpaceURI, "Friends")
	f.invite(t, "c1", convBob)

	rec := f.accept(t, "c1", convBob)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d (%s), want 503", rec.Code, rec.Body.String())
	}
	if got := decodeBody[map[string]any](t, rec)["error"]; got != "group_host_unavailable" {
		t.Fatalf("error = %v, want group_host_unavailable", got)
	}
	if len(f.spaces.putCalls) != 0 {
		t.Fatalf("personal put calls = %v, want none", f.spaces.putCalls)
	}
	if _, isMember, err := f.db.ATPMemberRole("c1", convBobDID); err != nil || isMember {
		t.Fatalf("membership = %v, %v; want none", isMember, err)
	}
}

func TestAcceptPersonalConversationWithGroupsEnabled(t *testing.T) {
	f := newConvFixture(t)
	f.enableGroups()
	f.seedConversation(t, "c1", "at://space/1", "Friends")
	f.invite(t, "c1", convBob)

	rec := f.accept(t, "c1", convBob)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	if len(f.spaces.putCalls) != 1 || f.spaces.putCalls[0] != "at://space/1|"+convBobDID {
		t.Fatalf("put calls = %v", f.spaces.putCalls)
	}
	if len(f.groups.requestJoins) != 0 || len(f.groups.admitted) != 0 {
		t.Fatalf("group calls = %v %v, want none for a personal conversation", f.groups.requestJoins, f.groups.admitted)
	}
}

func TestRemoveGroupMemberEjects(t *testing.T) {
	f := newConvFixture(t)
	f.enableGroups()
	f.seedGroupConversation(t, "c1", convGroupSpaceURI, "Friends")
	if err := f.db.AddATPMember("c1", convBobDID, convBobHandle, "member"); err != nil {
		t.Fatalf("add member: %v", err)
	}
	f.spaces.onRemoveMember = func() { t.Fatal("personal RemoveMember used for a group conversation") }

	rec := call(t, f.srv.removeMember, http.MethodDelete, "/api/conversations/c1/members/"+convBobDID,
		map[string]string{"id": "c1", "username": convBobDID}, convAlice, "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d (%s), want 204", rec.Code, rec.Body.String())
	}
	if want := convGroupDID + "|" + convBobDID; len(f.groups.ejected) != 1 || f.groups.ejected[0] != want {
		t.Fatalf("ejected = %v, want %v", f.groups.ejected, want)
	}
	if _, isMember, err := f.db.ATPMemberRole("c1", convBobDID); err != nil || isMember {
		t.Fatalf("membership = %v, %v; want none", isMember, err)
	}
}

func TestRemoveGroupMemberAlreadyGone(t *testing.T) {
	cases := []struct {
		name     string
		err      error
		wantCode int
		gone     bool
	}{
		{"record not found", &spaces.XRPCError{Status: http.StatusNotFound, Name: "RecordNotFound"}, http.StatusNoContent, true},
		{"generic 404", &spaces.XRPCError{Status: http.StatusNotFound}, http.StatusNotFound, false},
		{"space not found", &spaces.XRPCError{Status: http.StatusNotFound, Name: "SpaceNotFound"}, http.StatusNotFound, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newConvFixture(t)
			f.enableGroups()
			f.seedGroupConversation(t, "c1", convGroupSpaceURI, "Friends")
			f.invite(t, "c1", convBob)
			if err := f.db.AddATPMember("c1", convBobDID, convBobHandle, "member"); err != nil {
				t.Fatalf("add member: %v", err)
			}
			f.groups.ejectErr = tc.err

			rec := call(t, f.srv.removeMember, http.MethodDelete, "/api/conversations/c1/members/"+convBobDID,
				map[string]string{"id": "c1", "username": convBobDID}, convAlice, "")
			if rec.Code != tc.wantCode {
				t.Fatalf("status = %d (%s), want %d", rec.Code, rec.Body.String(), tc.wantCode)
			}
			_, isMember, err := f.db.ATPMemberRole("c1", convBobDID)
			if err != nil {
				t.Fatalf("ATPMemberRole: %v", err)
			}
			if tc.gone && isMember {
				t.Fatal("membership kept after the member was already gone upstream")
			}
			if !tc.gone && !isMember {
				t.Fatal("membership dropped after an upstream failure")
			}
		})
	}
}

func TestRemoveGroupUnavailableWhenNoGroupHost503(t *testing.T) {
	f := newConvFixture(t)
	f.seedGroupConversation(t, "c1", convGroupSpaceURI, "Friends")
	if err := f.db.AddATPMember("c1", convBobDID, convBobHandle, "member"); err != nil {
		t.Fatalf("add member: %v", err)
	}

	rec := call(t, f.srv.removeMember, http.MethodDelete, "/api/conversations/c1/members/"+convBobDID,
		map[string]string{"id": "c1", "username": convBobDID}, convAlice, "")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d (%s), want 503", rec.Code, rec.Body.String())
	}
	if got := decodeBody[map[string]any](t, rec)["error"]; got != "group_host_unavailable" {
		t.Fatalf("error = %v, want group_host_unavailable", got)
	}
	if len(f.spaces.removeCalls) != 0 {
		t.Fatalf("personal remove calls = %v, want none", f.spaces.removeCalls)
	}
	if _, isMember, err := f.db.ATPMemberRole("c1", convBobDID); err != nil || !isMember {
		t.Fatalf("membership = %v, %v; want intact", isMember, err)
	}
}

func TestSelfLeaveGroupUsesLeaveGroup(t *testing.T) {
	t.Run("stale owner session", func(t *testing.T) {
		f := newConvFixture(t)
		f.enableGroups()
		f.seedGroupConversation(t, "c1", convGroupSpaceURI, "Friends")
		f.invite(t, "c1", convBob)
		if err := f.db.AddATPMember("c1", convBobDID, convBobHandle, "member"); err != nil {
			t.Fatalf("add member: %v", err)
		}
		// A member's own leave must not need the owner's credentials.
		f.accounts.errs[convAliceDID] = ErrReauthRequired

		rec := call(t, f.srv.removeMember, http.MethodDelete, "/api/conversations/c1/members/"+convBobDID,
			map[string]string{"id": "c1", "username": convBobDID}, convBob, "")
		if rec.Code != http.StatusNoContent {
			t.Fatalf("status = %d (%s), want 204", rec.Code, rec.Body.String())
		}
		if want := convGroupDID + "|" + convBobDID; len(f.groups.left) != 1 || f.groups.left[0] != want {
			t.Fatalf("left = %v, want %v", f.groups.left, want)
		}
		if len(f.groups.ejected) != 0 {
			t.Fatalf("ejected = %v, want none for a self-leave", f.groups.ejected)
		}
		if _, isMember, err := f.db.ATPMemberRole("c1", convBobDID); err != nil || isMember {
			t.Fatalf("membership = %v, %v; want none", isMember, err)
		}
	})

	t.Run("already gone upstream", func(t *testing.T) {
		f := newConvFixture(t)
		f.enableGroups()
		f.seedGroupConversation(t, "c1", convGroupSpaceURI, "Friends")
		f.invite(t, "c1", convBob)
		if err := f.db.AddATPMember("c1", convBobDID, convBobHandle, "member"); err != nil {
			t.Fatalf("add member: %v", err)
		}
		f.groups.leaveErr = &spaces.XRPCError{Status: http.StatusNotFound, Name: "NotAMember"}

		rec := call(t, f.srv.removeMember, http.MethodDelete, "/api/conversations/c1/members/"+convBobDID,
			map[string]string{"id": "c1", "username": convBobDID}, convBob, "")
		if rec.Code != http.StatusNoContent {
			t.Fatalf("status = %d (%s), want 204", rec.Code, rec.Body.String())
		}
		if _, isMember, err := f.db.ATPMemberRole("c1", convBobDID); err != nil || isMember {
			t.Fatalf("membership = %v, %v; want none", isMember, err)
		}
	})
}

func TestRemovePersonalMemberWithGroupsEnabled(t *testing.T) {
	f := newConvFixture(t)
	f.enableGroups()
	f.seedConversation(t, "c1", "at://space/1", "Friends")
	if err := f.db.AddATPMember("c1", convBobDID, convBobHandle, "member"); err != nil {
		t.Fatalf("add member: %v", err)
	}

	rec := call(t, f.srv.removeMember, http.MethodDelete, "/api/conversations/c1/members/"+convBobDID,
		map[string]string{"id": "c1", "username": convBobDID}, convAlice, "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d (%s), want 204", rec.Code, rec.Body.String())
	}
	if len(f.spaces.removeCalls) != 1 || f.spaces.removeCalls[0] != "at://space/1|"+convBobDID {
		t.Fatalf("remove calls = %v", f.spaces.removeCalls)
	}
	if len(f.groups.ejected) != 0 || len(f.groups.left) != 0 {
		t.Fatalf("group calls = %v %v, want none for a personal conversation", f.groups.ejected, f.groups.left)
	}
}

// seedDirect stores a 1:1 between alice (owner) and bob with bob's invite.
func (f *convFixture) seedDirect(t *testing.T, id, spaceURI string) {
	t.Helper()
	if err := f.db.CreateATPDirectConversation(id, spaceURI, "", convAliceDID, convAliceHandle, convBobDID, convBobHandle); err != nil {
		t.Fatalf("seed direct conversation: %v", err)
	}
}

// startDirect runs the create handler for a 1:1 with bob as v.
func (f *convFixture) startDirect(t *testing.T, v Viewer) *httptest.ResponseRecorder {
	t.Helper()
	return call(t, f.srv.createConversation, http.MethodPost, "/api/conversations", nil, v,
		`{"kind":"direct","handle":"`+convBobHandle+`"}`)
}

func TestRemoveMemberReadsDIDPathValue(t *testing.T) {
	f := newConvFixture(t)
	f.seedConversation(t, "c1", "at://space/1", "Friends")
	if err := f.db.AddATPMember("c1", convBobDID, convBobHandle, "member"); err != nil {
		t.Fatalf("add member: %v", err)
	}

	// The route parameter is {did}; the handler must read it, not {username}.
	rec := call(t, f.srv.removeMember, http.MethodDelete, "/api/conversations/c1/members/"+convBobDID,
		map[string]string{"id": "c1", "did": convBobDID}, convAlice, "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d (%s), want 204", rec.Code, rec.Body.String())
	}
	if _, isMember, err := f.db.ATPMemberRole("c1", convBobDID); err != nil || isMember {
		t.Fatalf("membership = %v, %v; want none", isMember, err)
	}
}

func TestRemoveDirectPeerRejected(t *testing.T) {
	f := newConvFixture(t)
	f.seedDirect(t, "d1", "at://space/d1")
	if rec := f.accept(t, "d1", convBob); rec.Code != http.StatusOK {
		t.Fatalf("accept = %d %s", rec.Code, rec.Body.String())
	}

	// A 1:1 has no admin: the owner cannot remove the other person.
	rec := call(t, f.srv.removeMember, http.MethodDelete, "/api/conversations/d1/members/"+convBobDID,
		map[string]string{"id": "d1", "did": convBobDID}, convAlice, "")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d (%s), want 403", rec.Code, rec.Body.String())
	}
	if got := decodeBody[map[string]string](t, rec)["error"]; got != "cannot_remove_direct_peer" {
		t.Fatalf("error = %q, want cannot_remove_direct_peer", got)
	}
	if len(f.spaces.removeCalls) != 0 {
		t.Fatalf("remove calls = %v, want none", f.spaces.removeCalls)
	}
	if _, isMember, err := f.db.ATPMemberRole("d1", convBobDID); err != nil || !isMember {
		t.Fatalf("bob membership = %v, %v; want intact", isMember, err)
	}

	// Leaving is still the peer's own choice.
	rec = call(t, f.srv.removeMember, http.MethodDelete, "/api/conversations/d1/members/"+convBobDID,
		map[string]string{"id": "d1", "did": convBobDID}, convBob, "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("self leave = %d (%s), want 204", rec.Code, rec.Body.String())
	}
	if _, isMember, err := f.db.ATPMemberRole("d1", convBobDID); err != nil || isMember {
		t.Fatalf("bob membership = %v, %v; want none", isMember, err)
	}
}

func TestDirectReopenAfterPeerLeaves(t *testing.T) {
	f := newConvFixture(t)
	f.withHandles()

	created := f.startDirect(t, convAlice)
	if created.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", created.Code, created.Body.String())
	}
	id := decodeBody[conversationResponse](t, created).ID
	if rec := f.accept(t, id, convBob); rec.Code != http.StatusOK {
		t.Fatalf("accept = %d %s", rec.Code, rec.Body.String())
	}
	if rec := call(t, f.srv.removeMember, http.MethodDelete, "/",
		map[string]string{"id": id, "did": convBobDID}, convBob, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("leave = %d %s", rec.Code, rec.Body.String())
	}

	// Starting the 1:1 again restores bob's invite instead of failing.
	again := f.startDirect(t, convAlice)
	if again.Code != http.StatusOK {
		t.Fatalf("reopen = %d %s", again.Code, again.Body.String())
	}
	got := decodeBody[conversationResponse](t, again)
	if got.ID != id || !got.Pending || got.Peer == nil || got.Peer.Status != "invited" {
		t.Fatalf("reopened = %+v (peer %+v)", got, got.Peer)
	}
	if got := f.inviteCount(t, id); got != 1 {
		t.Fatalf("invites = %d, want 1", got)
	}
	if rec := f.accept(t, id, convBob); rec.Code != http.StatusOK {
		t.Fatalf("second accept = %d %s", rec.Code, rec.Body.String())
	}
}

func TestDirectReopenAfterPeerDeclines(t *testing.T) {
	f := newConvFixture(t)
	f.withHandles()

	created := f.startDirect(t, convAlice)
	if created.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", created.Code, created.Body.String())
	}
	id := decodeBody[conversationResponse](t, created).ID
	if rec := call(t, f.srv.declineInvite, http.MethodPost, "/",
		map[string]string{"id": id}, convBob, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("decline = %d %s", rec.Code, rec.Body.String())
	}

	again := f.startDirect(t, convAlice)
	if again.Code != http.StatusOK {
		t.Fatalf("reopen = %d %s", again.Code, again.Body.String())
	}
	got := decodeBody[conversationResponse](t, again)
	if got.ID != id || !got.Pending || got.Peer == nil || got.Peer.Status != "invited" {
		t.Fatalf("reopened = %+v (peer %+v)", got, got.Peer)
	}

	// The peer who declined cannot reopen from their own side.
	selfStart := call(t, f.srv.createConversation, http.MethodPost, "/api/conversations", nil, convBob,
		`{"kind":"direct","handle":"`+convAliceHandle+`"}`)
	if selfStart.Code != http.StatusConflict {
		t.Fatalf("decliner reopen = %d %s, want 409", selfStart.Code, selfStart.Body.String())
	}
}

func TestDirectStartKeepsPendingInvite(t *testing.T) {
	f := newConvFixture(t)
	f.withHandles()

	created := f.startDirect(t, convAlice)
	if created.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", created.Code, created.Body.String())
	}
	id := decodeBody[conversationResponse](t, created).ID

	again := f.startDirect(t, convAlice)
	if again.Code != http.StatusOK {
		t.Fatalf("repeat create = %d %s", again.Code, again.Body.String())
	}
	got := decodeBody[conversationResponse](t, again)
	if got.ID != id || !got.Pending || got.Peer == nil || got.Peer.Status != "invited" {
		t.Fatalf("repeat create = %+v (peer %+v)", got, got.Peer)
	}
	if got := f.inviteCount(t, id); got != 1 {
		t.Fatalf("invites = %d, want 1", got)
	}
}

func TestSimultaneousDirectStartsProvisionOnce(t *testing.T) {
	f := newConvFixture(t)
	f.withHandles()

	codes := make([]int, 2)
	var wg sync.WaitGroup
	for i := range codes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			codes[i] = f.startDirect(t, convAlice).Code
		}(i)
	}
	wg.Wait()

	created := 0
	for _, code := range codes {
		switch code {
		case http.StatusCreated:
			created++
		case http.StatusOK:
		default:
			t.Fatalf("codes = %v, want only 201 and 200", codes)
		}
	}
	if created != 1 {
		t.Fatalf("codes = %v, want exactly one create", codes)
	}
	if got := f.conversationCount(t); got != 1 {
		t.Fatalf("conversations = %d, want 1", got)
	}
	if len(f.spaces.createdSpaces) != 1 {
		t.Fatalf("created spaces = %v, want exactly one", f.spaces.createdSpaces)
	}
}

func TestDirectInsertConflictWithoutPairRowIs500(t *testing.T) {
	f := newConvFixture(t)
	f.withHandles()
	f.seedConversation(t, "existing", "at://space/existing", "Existing")
	// Reuse the existing space URI, so the direct insert fails UNIQUE while no
	// row for the pair exists to answer with.
	f.spaces.nextSpaceURI = "at://space/existing"

	rec := f.startDirect(t, convAlice)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d (%s), want 500", rec.Code, rec.Body.String())
	}
	if got := f.conversationCount(t); got != 1 {
		t.Fatalf("conversations = %d, want only the existing one", got)
	}
}

func TestConcurrentInviteAndAcceptLeaveNoStaleInvite(t *testing.T) {
	f := newConvFixture(t)
	f.withHandles()
	f.seedConversation(t, "c1", "at://space/1", "Friends")
	f.invite(t, "c1", convBob)

	var acceptCode, inviteCode int
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		acceptCode = f.accept(t, "c1", convBob).Code
	}()
	go func() {
		defer wg.Done()
		inviteCode = call(t, f.srv.inviteMember, http.MethodPost, "/api/conversations/c1/invites",
			map[string]string{"id": "c1"}, convAlice, `{"handle":"bob.test"}`).Code
	}()
	wg.Wait()

	if acceptCode != http.StatusOK {
		t.Fatalf("accept = %d, want 200", acceptCode)
	}
	if inviteCode != http.StatusCreated && inviteCode != http.StatusConflict {
		t.Fatalf("invite = %d, want 201 or 409", inviteCode)
	}
	if _, isMember, err := f.db.ATPMemberRole("c1", convBobDID); err != nil || !isMember {
		t.Fatalf("membership = %v, %v; want member", isMember, err)
	}
	if _, err := f.db.GetATPInvite("c1", convBobDID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("invite left behind for a member: %v", err)
	}
}

// inviteCount reports how many pending invites the conversation holds.
func (f *convFixture) inviteCount(t *testing.T, convID string) int {
	t.Helper()
	invites, err := f.db.ListATPInvitesForConversation(convID)
	if err != nil {
		t.Fatalf("ListATPInvitesForConversation: %v", err)
	}
	return len(invites)
}

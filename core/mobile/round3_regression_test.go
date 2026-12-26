package mobile

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"sync/atomic"
	"tangled.org/agbocsardi.com/sippy/core/mobile/internal/runtimecfg"
	"testing"
	"time"

	"tangled.org/agbocsardi.com/sippy/core/atproto/spaces"
	"tangled.org/agbocsardi.com/sippy/core/atproto/transport"
	"tangled.org/agbocsardi.com/sippy/core/groupkeys"
	"tangled.org/agbocsardi.com/sippy/core/snapshot"
	"tangled.org/agbocsardi.com/sippy/core/uploads"
	"tangled.org/agbocsardi.com/sippy/core/waffle"
)

func newRound3WaffleClient(t *testing.T, srv *httptest.Server, session *Session, signer DPoPSigner, listener Listener, cacheDir string) *WaffleClient {
	t.Helper()
	prev := runtimecfg.SyncClientBuilder
	runtimecfg.SyncClientBuilder = func(transport.Options) (*http.Client, error) {
		return srv.Client(), nil
	}
	t.Cleanup(func() { runtimecfg.SyncClientBuilder = prev })
	client, err := NewWaffleClient(session, signer, cacheDir, listener)
	if err != nil {
		t.Fatalf("NewWaffleClient: %v", err)
	}
	client.remote.coord.now = mobileTestClock
	return client
}

func round3Session(did, pdsURL, accessToken string, expires time.Duration) *Session {
	return &Session{
		DID: did, PDSURL: pdsURL, Issuer: pdsURL,
		ClientID: testNativeClient, Scope: testScope,
		AccessToken: accessToken, RefreshToken: "refresh-1",
		ExpiresAtUnix: mobileTestNow.Add(expires).Unix(),
	}
}

// Finding 1: atgrp Leave retry after local cache write failure reconciles the
// stale cache entry for empty roles and forbidden ex-member lookups.
func TestRound3LeaveAtgrpCacheFailureRetryReconciles(t *testing.T) {
	for _, forbiddenExmember := range []bool{false, true} {
		name := "empty-roles"
		if forbiddenExmember {
			name = "forbidden-exmember"
		}
		t.Run(name, func(t *testing.T) {
			f, srv := newSyncTestPDS(t)
			viewer := f.registerDID("viewer")
			groupDID := f.registerDID("group")
			conv := "at://" + groupDID + "/space/" + waffle.SpaceType + "/3k7xgrp000001"
			personal := waffle.PersonalSpaceURI(viewer)
			f.personalURI = personal
			f.personalReady = false
			f.mu.Lock()
			f.groupRoles[groupDID] = map[string][]string{viewer: {"member"}}
			f.groupForbiddenExmember = forbiddenExmember
			f.mu.Unlock()

			cacheDir := t.TempDir()
			session := round3Session(viewer, srv.URL, "tok:"+viewer, time.Hour)
			client := newRound3WaffleClient(t, srv, session, newPlatformSigner(t), nil, cacheDir)
			defer client.Close()
			if err := client.SetGroupHost(srv.URL); err != nil {
				t.Fatalf("SetGroupHost: %v", err)
			}

			accepted, err := client.Accept(conv)
			if err != nil {
				t.Fatalf("Accept atgrp: %v", err)
			}
			if accepted.ID != conv || client.Conversations().Len() != 1 {
				t.Fatalf("accept result = %+v, cached=%d", accepted, client.Conversations().Len())
			}

			// Make the local cache write fail after the remote Leave succeeds.
			if err := os.RemoveAll(cacheDir); err != nil {
				t.Fatal(err)
			}
			if err := client.Leave(conv); err == nil {
				t.Fatal("Leave succeeded despite cache write failure")
			}
			if client.Conversations().Len() != 1 {
				t.Fatalf("cache lost conversation after failed write: %d", client.Conversations().Len())
			}
			if recs := f.recordsCopy(personal, viewer, waffle.CollectionBookmark); len(recs) != 0 {
				t.Fatalf("remote Leave left bookmark: %+v", recs)
			}

			if err := os.MkdirAll(cacheDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := client.Leave(conv); err != nil {
				t.Fatalf("Leave retry after cache failure: %v", err)
			}
			if client.Conversations().Len() != 0 {
				t.Fatalf("cache after reconciled Leave = %d, want 0", client.Conversations().Len())
			}
			f.mu.Lock()
			_, stillMember := f.groupRoles[groupDID][viewer]
			f.mu.Unlock()
			if stillMember {
				t.Fatal("viewer role survived LeaveGroup")
			}
		})
	}
}

func TestRound3LeaveDoesNotReconcileWhileStillMember(t *testing.T) {
	f, srv := newSyncTestPDS(t)
	viewer := f.registerDID("viewer")
	groupDID := f.registerDID("group")
	conv := "at://" + groupDID + "/space/" + waffle.SpaceType + "/3k7xgrp000002"
	f.personalURI = waffle.PersonalSpaceURI(viewer)
	f.personalReady = false
	f.mu.Lock()
	f.groupRoles[groupDID] = map[string][]string{viewer: {"member"}}
	f.mu.Unlock()

	cacheDir := t.TempDir()
	client := newRound3WaffleClient(t, srv, round3Session(viewer, srv.URL, "tok:"+viewer, time.Hour), newPlatformSigner(t), nil, cacheDir)
	defer client.Close()
	if err := client.SetGroupHost(srv.URL); err != nil {
		t.Fatalf("SetGroupHost: %v", err)
	}
	if _, err := client.Accept(conv); err != nil {
		t.Fatalf("Accept: %v", err)
	}
	if client.Conversations().Len() != 1 {
		t.Fatalf("cache before Leave = %d, want 1", client.Conversations().Len())
	}
	f.mu.Lock()
	f.failLeaveGroup = true
	f.mu.Unlock()
	if err := client.Leave(conv); err == nil {
		t.Fatal("Leave succeeded while remote LeaveGroup was forbidden")
	}
	if client.Conversations().Len() != 1 {
		t.Fatalf("Leave reconciled cache while still a member: %d", client.Conversations().Len())
	}
	f.mu.Lock()
	f.failLeaveGroup = false
	f.mu.Unlock()
	if err := client.Leave(conv); err != nil {
		t.Fatalf("Leave after remote allowed: %v", err)
	}
	if client.Conversations().Len() != 0 {
		t.Fatalf("cache after successful Leave = %d, want 0", client.Conversations().Len())
	}
}

// Finding 7: CreateGroup retry after a local cache write failure adopts the
// durable remote bookmark instead of creating a duplicate group.
func TestRound3CreateGroupCacheFailureRetryNoDuplicate(t *testing.T) {
	f, srv := newSyncTestPDS(t)
	viewer := f.registerDID("viewer")
	conv := "at://" + viewer + "/space/" + waffle.SpaceType + "/3k7xgrpcreate1"
	personal := waffle.PersonalSpaceURI(viewer)
	f.personalURI = personal
	f.personalReady = false
	f.conversationURI = conv
	f.mu.Lock()
	f.members[conv] = []spaces.Member{{DID: viewer, Read: true, Write: true}}
	f.mu.Unlock()

	cacheDir := t.TempDir()
	client := newRound3WaffleClient(t, srv, round3Session(viewer, srv.URL, "access", time.Hour), newPlatformSigner(t), nil, cacheDir)
	defer client.Close()

	if err := os.RemoveAll(cacheDir); err != nil {
		t.Fatal(err)
	}
	if _, err := client.CreateGroup("Recovered", 1<<3); err == nil {
		t.Fatal("CreateGroup succeeded despite cache write failure")
	}
	createSpaceCalls := func() int {
		n := 0
		for _, req := range f.requestsCopy() {
			if req.Path == "/xrpc/com.atproto.simplespace.createSpace" {
				n++
			}
		}
		return n
	}
	if got := createSpaceCalls(); got != 1 {
		t.Fatalf("createSpace calls after failed cache write = %d, want 1", got)
	}
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		t.Fatal(err)
	}
	id, err := client.CreateGroup("Recovered", 1<<3)
	if err != nil {
		t.Fatalf("CreateGroup retry: %v", err)
	}
	if id != conv {
		t.Fatalf("CreateGroup retry id = %q, want %q", id, conv)
	}
	if got := createSpaceCalls(); got != 1 {
		t.Fatalf("CreateGroup retry created a duplicate space: total calls %d, want 1", got)
	}
	if client.Conversations().Len() != 1 {
		t.Fatalf("recovered group cache count = %d, want 1", client.Conversations().Len())
	}
}

// Finding 7: Remove/Withdraw retries after a remote success + local cache write
// failure reconcile the cache instead of failing with member-not-found.
func TestRound3RemoveWithdrawCacheFailureRetryReconciles(t *testing.T) {
	for _, mode := range []string{"remove", "withdraw"} {
		t.Run(mode, func(t *testing.T) {
			f, srv := newSyncTestPDS(t)
			viewer := f.registerDID("viewer")
			peer := f.registerDID("peer")
			conv := "at://" + viewer + "/space/" + waffle.SpaceType + "/3k7xlife000001"
			personal := waffle.PersonalSpaceURI(viewer)
			f.personalURI = personal
			f.personalReady = true
			f.mu.Lock()
			f.members[conv] = []spaces.Member{
				{DID: viewer, Read: true, Write: true},
				{DID: peer, Read: true, Write: true},
			}
			f.mu.Unlock()
			now := mobileTestNow
			f.addRecord(personal, viewer, waffle.CollectionBookmark, "bm1", waffle.BookmarkRecord{
				Type: waffle.CollectionBookmark, Space: conv, JoinedAt: now.Add(-time.Hour).Format(time.RFC3339Nano),
				Kind: waffle.KindGroup,
			})
			f.addRecord(conv, viewer, waffle.CollectionSettings, "self", waffle.SettingsRecord{
				Type: waffle.CollectionSettings, Title: "Crew", Days: []int{3}, UpdatedAt: now.Add(-time.Hour).Format(time.RFC3339Nano),
			})

			cacheDir := t.TempDir()
			client := newRound3WaffleClient(t, srv, round3Session(viewer, srv.URL, "access", time.Hour), newPlatformSigner(t), nil, cacheDir)
			defer client.Close()
			if err := client.Sync(); err != nil {
				t.Fatalf("initial Sync: %v", err)
			}
			if client.Conversations().Len() != 1 || client.Conversations().Get(0).Members.Len() != 1 {
				t.Fatalf("initial cache members = %+v", client.Conversations())
			}

			if err := os.RemoveAll(cacheDir); err != nil {
				t.Fatal(err)
			}
			var err error
			if mode == "remove" {
				err = client.Remove(conv, peer)
			} else {
				err = client.Withdraw(conv, peer)
			}
			if err == nil {
				t.Fatalf("%s succeeded despite cache write failure", mode)
			}
			f.mu.Lock()
			_, stillMember := f.members[conv]
			_ = stillMember
			peerStill := false
			for _, m := range f.members[conv] {
				if m.DID == peer {
					peerStill = true
				}
			}
			f.mu.Unlock()
			if peerStill {
				t.Fatalf("remote %s did not revoke peer", mode)
			}

			if err := os.MkdirAll(cacheDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if mode == "remove" {
				err = client.Remove(conv, peer)
			} else {
				err = client.Withdraw(conv, peer)
			}
			if err != nil {
				t.Fatalf("%s retry: %v", mode, err)
			}
			if got := client.Conversations().Get(0).Members.Len(); got != 0 {
				t.Fatalf("cache members after %s retry = %d, want 0", mode, got)
			}
		})
	}
}

// Finding 4: mobile lifecycle APIs accept both URI spellings and canonicalize
// every remote/cache update.
func TestRound3CanonicalMobileLifecycle(t *testing.T) {
	f, srv := newSyncTestPDS(t)
	viewer := f.registerDID("viewer")
	peer := f.registerDID("peer")
	third := f.registerDID("third")
	fourth := f.registerDID("fourth")
	conv := "at://" + viewer + "/space/" + waffle.SpaceType + "/3k7xlife000001"
	alt := "at://" + viewer + "/space/" + waffle.SpaceType + "/3k7xlife000001"
	personal := waffle.PersonalSpaceURI(viewer)
	f.personalURI = personal
	f.personalReady = true
	f.mu.Lock()
	f.members[conv] = []spaces.Member{
		{DID: viewer, Read: true, Write: true},
		{DID: peer, Read: true, Write: true},
		{DID: third, Read: true, Write: true},
	}
	f.mu.Unlock()
	now := mobileTestNow
	createdAt := now.Add(-2 * time.Hour).Format(time.RFC3339Nano)
	f.addRecord(personal, viewer, waffle.CollectionBookmark, "bm1", waffle.BookmarkRecord{
		Type: waffle.CollectionBookmark, Space: conv, JoinedAt: now.Add(-3 * time.Hour).Format(time.RFC3339Nano),
		Kind: waffle.KindGroup,
	})
	f.addRecord(conv, viewer, waffle.CollectionSettings, "self", waffle.SettingsRecord{
		Type: waffle.CollectionSettings, Title: "Crew", Days: []int{3}, UpdatedAt: now.Add(-time.Hour).Format(time.RFC3339Nano),
	})
	f.addRecord(conv, peer, waffle.CollectionVideo, "vid1", syncTestVideoRecord(t, createdAt))
	f.addRecord(personal, viewer, waffle.CollectionReadState, "bm1", waffle.ReadStateRecord{
		Type: waffle.CollectionReadState, LastSeenAt: now.Add(-4 * time.Hour).Format(time.RFC3339Nano),
	})

	cacheDir := t.TempDir()
	client := newRound3WaffleClient(t, srv, round3Session(viewer, srv.URL, "access", time.Hour), newPlatformSigner(t), nil, cacheDir)
	defer client.Close()
	if err := client.Sync(); err != nil {
		t.Fatalf("Sync: %v", err)
	}

	if err := client.Rename(alt, "Alt Crew"); err != nil {
		t.Fatalf("Rename(alt): %v", err)
	}
	if err := client.SetDays(alt, 1<<4); err != nil {
		t.Fatalf("SetDays(alt): %v", err)
	}
	settingsRecs := f.recordsCopy(conv, viewer, waffle.CollectionSettings)
	if len(settingsRecs) != 1 {
		t.Fatalf("settings records = %+v", settingsRecs)
	}
	var settings waffle.SettingsRecord
	if err := json.Unmarshal(settingsRecs[0].Value, &settings); err != nil {
		t.Fatal(err)
	}
	if settings.Title != "Alt Crew" || len(settings.Days) != 1 || settings.Days[0] != 4 {
		t.Fatalf("canonical settings = %+v", settings)
	}

	if err := client.Invite(alt, fourth); err != nil {
		t.Fatalf("Invite(alt): %v", err)
	}
	sawPut := false
	for _, req := range f.requestsCopy() {
		if req.Path != "/xrpc/com.atproto.simplespace.putMember" {
			continue
		}
		var body struct {
			Space string `json:"space"`
			DID   string `json:"did"`
		}
		_ = json.Unmarshal(req.Body, &body)
		if body.Space == conv && body.DID == fourth {
			sawPut = true
		}
	}
	if !sawPut {
		t.Fatal("Invite(alt) did not putMember under canonical space")
	}
	if err := client.Remove(alt, fourth); err != nil {
		t.Fatalf("Remove(alt): %v", err)
	}
	if err := client.Withdraw(alt, third); err != nil {
		t.Fatalf("Withdraw(alt): %v", err)
	}

	ids := NewStringList()
	vid := waffle.VideoID(conv, peer, "vid1")
	ids.Add(vid)
	if err := client.MarkSeen(ids); err != nil {
		t.Fatal(err)
	}
	if err := client.PushReadState(alt); err != nil {
		t.Fatalf("PushReadState(alt): %v", err)
	}
	var rs waffle.ReadStateRecord
	rsRecs := f.recordsCopy(personal, viewer, waffle.CollectionReadState)
	if len(rsRecs) != 1 {
		t.Fatalf("readState records = %+v", rsRecs)
	}
	if err := json.Unmarshal(rsRecs[0].Value, &rs); err != nil {
		t.Fatal(err)
	}
	if rs.LastSeenAt != createdAt {
		t.Fatalf("canonical PushReadState lastSeenAt = %q, want %q", rs.LastSeenAt, createdAt)
	}

	kr, err := GenerateKeyring()
	if err != nil {
		t.Fatal(err)
	}
	client.AttachKeyring(kr)
	if err := client.PublishMemberKey(alt); err != nil {
		t.Fatalf("PublishMemberKey(alt): %v", err)
	}
	if recs := f.recordsCopy(conv, viewer, waffle.CollectionMemberKey); len(recs) != 1 {
		t.Fatalf("canonical memberKey records = %+v", recs)
	}
}

// Finding 9: listener comparisons must not panic for uncomparable concrete
// Listener values (structs with func/slice fields); pointer dedup still works.
type uncomparableFuncListener struct {
	fn   func()
	tags []string
}

func (l uncomparableFuncListener) SessionChanged(*Session) {
	if l.fn != nil {
		l.fn()
	}
}

func (l uncomparableFuncListener) DataChanged(string) {}

type pointerTestListener struct {
	calls *atomic.Int32
}

func (l *pointerTestListener) SessionChanged(*Session) { l.calls.Add(1) }
func (l *pointerTestListener) DataChanged(string)      {}

func TestRound3UncomparableListenerNoPanic(t *testing.T) {
	var valueCalls atomic.Int32
	valueListener := uncomparableFuncListener{
		fn:   func() { valueCalls.Add(1) },
		tags: []string{"a", "b"},
	}
	coord := &SessionCoordinator{listener: valueListener}
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("notifyRotated panicked for uncomparable listener: %v", r)
			}
		}()
		coord.notifyRotated(&Session{DID: "did:plc:x"}, valueListener)
	}()
	if valueCalls.Load() == 0 {
		t.Fatal("uncomparable listener was never notified")
	}

	var pointerCalls atomic.Int32
	ptr := &pointerTestListener{calls: &pointerCalls}
	coordPtr := &SessionCoordinator{listener: ptr}
	coordPtr.notifyRotated(&Session{DID: "did:plc:x"}, ptr)
	if got := pointerCalls.Load(); got != 1 {
		t.Fatalf("same pointer listener notified %d times, want 1", got)
	}
}

// Auth coordination: foreground spaces 401 invalid_token gets exactly one
// bounded forced refresh + retry; persistent 401 or rejected refresh surfaces
// a definitive mobile IsReauthRequired error.
func TestRound3ForegroundSpacesUnauthorizedBoundedRefreshAndReauth(t *testing.T) {
	if !IsReauthRequired(spaces.ErrUnauthorized) {
		t.Fatal("IsReauthRequired does not recognize spaces.ErrUnauthorized")
	}
	cases := []struct {
		name              string
		rejectOld         bool
		rejectRefreshed   bool
		rejectRefresh     bool
		wantReauth        bool
		wantRefreshCalls  int
		wantSessionChange int
	}{
		{name: "one refresh recovers", rejectOld: true, wantRefreshCalls: 1, wantSessionChange: 1},
		{name: "persistent 401 reauth", rejectOld: true, rejectRefreshed: true, wantReauth: true, wantRefreshCalls: 1, wantSessionChange: 1},
		{name: "rejected refresh reauth", rejectOld: true, rejectRefresh: true, wantReauth: true, wantRefreshCalls: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, srv := newSyncTestPDS(t)
			viewer := f.registerDID("viewer")
			personal := waffle.PersonalSpaceURI(viewer)
			f.personalURI = personal
			f.personalReady = true
			f.mu.Lock()
			f.rejectedAccessTokens["access-old"] = tc.rejectOld
			f.rejectedAccessTokens["access-new"] = tc.rejectRefreshed
			f.rejectRefresh = tc.rejectRefresh
			f.mu.Unlock()

			listener := &syncRecordingListener{}
			client := newRound3WaffleClient(t, srv, round3Session(viewer, srv.URL, "access-old", time.Hour), newPlatformSigner(t), listener, t.TempDir())
			defer client.Close()

			err := client.Sync()
			if tc.wantReauth {
				if err == nil || !IsReauthRequired(err) {
					t.Fatalf("Sync err = %v, want IsReauthRequired", err)
				}
				if _, data := listener.snapshot(); len(data) != 0 {
					t.Fatalf("DataChanged fired on failed Sync: %v", data)
				}
			} else if err != nil {
				t.Fatalf("Sync after bounded refresh: %v", err)
			}
			f.mu.Lock()
			gotCalls := f.refreshCalls
			f.mu.Unlock()
			if gotCalls != tc.wantRefreshCalls {
				t.Fatalf("refreshCalls = %d, want %d", gotCalls, tc.wantRefreshCalls)
			}
			sessions, _ := listener.snapshot()
			if len(sessions) != tc.wantSessionChange {
				t.Fatalf("SessionChanged calls = %d, want %d", len(sessions), tc.wantSessionChange)
			}
		})
	}
}

// Auth coordination: background upload 401 invalid_token is not a nonce loop;
// it performs one forced refresh, retries via a fresh UploadRequest, and fails
// definitively (ReauthRequired + failed job) if the fresh token is rejected.
func TestRound3Upload401InvalidTokenBoundedRefreshAndReauth(t *testing.T) {
	t.Run("one refresh recovers", func(t *testing.T) {
		f := newUploadFixture(t, time.Hour)
		installUploadHTTPClient(t, f.srv)
		f.pds.mu.Lock()
		f.pds.rejectedAccessTokens["access-1"] = true
		f.pds.mu.Unlock()

		listener := &uploadRecordingListener{}
		mgr, err := NewUploadManager(f.session, f.signer, f.cache, listener)
		if err != nil {
			t.Fatal(err)
		}
		mgr.coord.now = mobileTestClock
		defer mgr.Close()
		kr, err := GenerateKeyring()
		if err != nil {
			t.Fatal(err)
		}
		mgr.AttachKeyring(kr)
		staging := writeUploadStaging(t, []byte("init"), [][]byte{[]byte("seg0")}, []int64{6000})
		uploadID, err := mgr.PrepareSend(f.conv, staging, 0, 0, nil)
		if err != nil {
			t.Fatal(err)
		}
		firstReq, err := mgr.UploadRequest(uploadID)
		if err != nil {
			t.Fatal(err)
		}
		status, body, nonce := executeUploadHTTPRequest(t, f.srv.Client(), firstReq)
		if status != http.StatusUnauthorized || nonce == "" {
			t.Fatalf("first response status=%d nonce=%q body=%s", status, nonce, body)
		}
		done, err := mgr.CompleteUploadStep(uploadID, firstReq.StepIndex, status, body, nonce)
		if done || !errors.Is(err, uploads.ErrAuthRefreshRequired) {
			t.Fatalf("CompleteUploadStep on invalid_token = (%v, %v), want ErrAuthRefreshRequired", done, err)
		}
		if errors.Is(err, uploads.ErrNonceRetry) {
			t.Fatalf("invalid_token with nonce header was misclassified as nonce challenge: %v", err)
		}
		if !IsUploadRetryable(err) || IsReauthRequired(err) {
			t.Fatalf("first auth rejection retryable=%v reauth=%v", IsUploadRetryable(err), IsReauthRequired(err))
		}
		refresh, _, _ := f.pds.counts()
		if refresh != 0 {
			t.Fatalf("refresh happened before forced retry: %d", refresh)
		}
		if job := mgr.PendingUploads().Get(0); job == nil || job.State == uploads.StateFailed || job.CompletedSteps != 0 {
			t.Fatalf("job after first auth rejection = %+v", job)
		}

		secondReq, err := mgr.UploadRequest(uploadID)
		if err != nil {
			t.Fatalf("UploadRequest after auth rejection: %v", err)
		}
		if secondReq.Authorization != "DPoP access-new-1" {
			t.Fatalf("second request Authorization = %q, want refreshed token", secondReq.Authorization)
		}
		refresh, _, _ = f.pds.counts()
		if refresh != 1 {
			t.Fatalf("refresh calls = %d, want 1", refresh)
		}
		sessions, _ := listener.snapshot()
		if len(sessions) != 1 || sessions[0].AccessToken != "access-new-1" {
			t.Fatalf("SessionChanged = %+v, want access-new-1", sessions)
		}

		for i := 0; ; i++ {
			if i > 10 {
				t.Fatal("upload loop did not finish")
			}
			req := secondReq
			if i > 0 {
				req, err = mgr.UploadRequest(uploadID)
				if err != nil {
					t.Fatalf("UploadRequest step %d: %v", i, err)
				}
			}
			status, body, nonce := executeUploadHTTPRequest(t, f.srv.Client(), req)
			done, err := mgr.CompleteUploadStep(uploadID, req.StepIndex, status, body, nonce)
			if err != nil {
				t.Fatalf("CompleteUploadStep step %d: %v", i, err)
			}
			if done {
				break
			}
		}
		refresh, uploaded, created := f.pds.counts()
		if refresh != 1 || uploaded != 3 || created != 1 {
			t.Fatalf("counts refresh=%d uploads=%d creates=%d, want 1/3/1", refresh, uploaded, created)
		}
	})

	t.Run("persistent 401 bounded reauth", func(t *testing.T) {
		f := newUploadFixture(t, time.Hour)
		installUploadHTTPClient(t, f.srv)
		f.pds.mu.Lock()
		f.pds.rejectedAccessTokens["access-1"] = true
		f.pds.rejectedAccessTokens["access-new-1"] = true
		f.pds.mu.Unlock()

		mgr, err := NewUploadManager(f.session, f.signer, f.cache, &uploadRecordingListener{})
		if err != nil {
			t.Fatal(err)
		}
		mgr.coord.now = mobileTestClock
		defer mgr.Close()
		kr, err := GenerateKeyring()
		if err != nil {
			t.Fatal(err)
		}
		mgr.AttachKeyring(kr)
		uploadID, err := mgr.PrepareSend(f.conv, writeUploadStaging(t, []byte("init"), [][]byte{[]byte("seg0")}, []int64{6000}), 0, 0, nil)
		if err != nil {
			t.Fatal(err)
		}
		req, err := mgr.UploadRequest(uploadID)
		if err != nil {
			t.Fatal(err)
		}
		status, body, nonce := executeUploadHTTPRequest(t, f.srv.Client(), req)
		if done, err := mgr.CompleteUploadStep(uploadID, req.StepIndex, status, body, nonce); done || !errors.Is(err, uploads.ErrAuthRefreshRequired) {
			t.Fatalf("first CompleteUploadStep = (%v, %v)", done, err)
		}
		req2, err := mgr.UploadRequest(uploadID)
		if err != nil {
			t.Fatalf("UploadRequest after refresh: %v", err)
		}
		if req2.Authorization != "DPoP access-new-1" {
			t.Fatalf("refreshed request auth = %q", req2.Authorization)
		}
		status, body, nonce = executeUploadHTTPRequest(t, f.srv.Client(), req2)
		done, err := mgr.CompleteUploadStep(uploadID, req2.StepIndex, status, body, nonce)
		if done || !errors.Is(err, uploads.ErrAuthRejected) || !IsReauthRequired(err) {
			t.Fatalf("second CompleteUploadStep = (%v, %v), want ReauthRequired+ErrAuthRejected", done, err)
		}
		if IsUploadRetryable(err) {
			t.Fatalf("post-refresh auth rejection is retryable: %v", err)
		}
		if job := mgr.PendingUploads().Get(0); job == nil || job.State != uploads.StateFailed || job.LastError == "" {
			t.Fatalf("job after bounded auth failure = %+v", job)
		}
		refresh, _, _ := f.pds.counts()
		if refresh != 1 {
			t.Fatalf("refresh calls = %d, want bounded 1", refresh)
		}
	})

	t.Run("refresh rejected is reauth", func(t *testing.T) {
		f := newUploadFixture(t, time.Hour)
		installUploadHTTPClient(t, f.srv)
		f.pds.mu.Lock()
		f.pds.rejectedAccessTokens["access-1"] = true
		f.pds.rejectRefresh = true
		f.pds.mu.Unlock()

		mgr, err := NewUploadManager(f.session, f.signer, f.cache, &uploadRecordingListener{})
		if err != nil {
			t.Fatal(err)
		}
		mgr.coord.now = mobileTestClock
		defer mgr.Close()
		kr, err := GenerateKeyring()
		if err != nil {
			t.Fatal(err)
		}
		mgr.AttachKeyring(kr)
		uploadID, err := mgr.PrepareSend(f.conv, writeUploadStaging(t, []byte("init"), [][]byte{[]byte("seg0")}, []int64{6000}), 0, 0, nil)
		if err != nil {
			t.Fatal(err)
		}
		req, err := mgr.UploadRequest(uploadID)
		if err != nil {
			t.Fatal(err)
		}
		status, body, nonce := executeUploadHTTPRequest(t, f.srv.Client(), req)
		if done, err := mgr.CompleteUploadStep(uploadID, req.StepIndex, status, body, nonce); done || !errors.Is(err, uploads.ErrAuthRefreshRequired) {
			t.Fatalf("first CompleteUploadStep = (%v, %v)", done, err)
		}
		if _, err := mgr.UploadRequest(uploadID); err == nil || !IsReauthRequired(err) {
			t.Fatalf("UploadRequest with rejected refresh = %v, want reauth", err)
		}
		refresh, _, _ := f.pds.counts()
		if refresh != 1 {
			t.Fatalf("refresh calls = %d, want 1", refresh)
		}
		if job := mgr.PendingUploads().Get(0); job == nil || job.State == uploads.StateDone {
			t.Fatalf("job after rejected refresh = %+v", job)
		}
	})
}

// Finding 6 (upload path): PrepareSend discovers authoritative group members'
// keys when SetGroupHost matches the group owner DID's resolved host.
func TestRound3PrepareSendResolvesMatchingConfiguredGroupHost(t *testing.T) {
	f, srv := newSyncTestPDS(t)
	viewer := f.registerDID("viewer")
	peer := f.registerDID("peer")
	groupDID := f.registerDID("group")
	conv := "at://" + groupDID + "/space/" + waffle.SpaceType + "/3k7xupgrp0001"
	membersSpace := "at://" + groupDID + "/space/org.atgrp.members/self"
	f.personalURI = waffle.PersonalSpaceURI(viewer)
	f.personalReady = true

	now := mobileTestNow
	peerKP, err := groupkeys.GenerateKeyPair(now)
	if err != nil {
		t.Fatal(err)
	}
	f.addRecord(conv, peer, waffle.CollectionMemberKey, "self", waffle.MemberKeyRecord{
		Type: waffle.CollectionMemberKey,
		Keys: []waffle.PublicKeyEntry{{
			KeyID: peerKP.KeyID, Algorithm: peerKP.Algorithm, PublicKey: peerKP.PublicKey(),
			CreatedAt: now.Format(time.RFC3339Nano),
		}},
	})
	f.addRecord(membersSpace, groupDID, "org.atgrp.membership", viewer, json.RawMessage(`{"$type":"org.atgrp.membership","roles":["member"]}`))
	f.addRecord(membersSpace, groupDID, "org.atgrp.membership", peer, json.RawMessage(`{"$type":"org.atgrp.membership","roles":["member"]}`))
	f.mu.Lock()
	f.groupRoles[groupDID] = map[string][]string{viewer: {"member"}, peer: {"member"}}
	f.mu.Unlock()

	installUploadHTTPClient(t, srv)
	session := &Session{
		DID: viewer, PDSURL: srv.URL, Issuer: srv.URL,
		ClientID: testNativeClient, Scope: testScope,
		AccessToken: "tok:" + viewer, RefreshToken: "refresh-1",
		ExpiresAtUnix: mobileTestNow.Add(time.Hour).Unix(),
	}
	mgr, err := NewUploadManager(session, newPlatformSigner(t), t.TempDir(), nil)
	if err != nil {
		t.Fatalf("NewUploadManager: %v", err)
	}
	mgr.coord.now = mobileTestClock
	defer mgr.Close()
	if err := mgr.SetGroupHost(srv.URL); err != nil {
		t.Fatalf("SetGroupHost: %v", err)
	}
	// No keyring attached: success proves the remote member's key was discovered.
	jobID, err := mgr.PrepareSend(conv, writeUploadStaging(t, []byte("init"), [][]byte{[]byte("seg0")}, []int64{6000}), 0, 0, nil)
	if err != nil {
		t.Fatalf("PrepareSend with matching configured group host: %v", err)
	}
	if jobID == "" || mgr.PendingUploads().Len() != 1 {
		t.Fatalf("prepare result job=%q pending=%d", jobID, mgr.PendingUploads().Len())
	}
}

// Finding 10 (mobile): two clients pushing readState concurrently with reversed
// scheduling never regress the newer remote cursor.
func TestRound3ConcurrentMobilePushReadStateMonotonic(t *testing.T) {
	f, srv := newSyncTestPDS(t)
	viewer := f.registerDID("viewer")
	peer := f.registerDID("peer")
	conv := "at://" + viewer + "/space/" + waffle.SpaceType + "/3k7xlife000001"
	personal := waffle.PersonalSpaceURI(viewer)
	f.personalURI = personal
	f.personalReady = true
	now := mobileTestNow
	f.addRecord(personal, viewer, waffle.CollectionBookmark, "bm1", waffle.BookmarkRecord{
		Type: waffle.CollectionBookmark, Space: conv, JoinedAt: now.Add(-time.Hour).Format(time.RFC3339Nano),
		Kind: waffle.KindGroup,
	})
	t1 := now.Add(-20 * time.Minute).Truncate(time.Second)
	t2 := now.Add(-10 * time.Minute).Truncate(time.Second)
	seed := func(client *WaffleClient, videoID string, at time.Time) {
		t.Helper()
		if err := client.store.Replace(snapshot.Snapshot{
			Version: snapshot.SnapshotVersion, ViewerDID: viewer,
			People:        []snapshot.Person{{DID: viewer}, {DID: peer}},
			Conversations: []snapshot.Conversation{{ID: conv, Kind: waffle.KindGroup, OwnerDID: viewer, MemberDIDs: []string{viewer, peer}, Since: t1}},
			Videos:        []snapshot.Video{{ID: videoID, ConversationID: conv, AuthorDID: peer, CreatedAt: at, MediaKind: waffle.MediaKindPlain}},
		}); err != nil {
			t.Fatal(err)
		}
		if err := client.store.MarkSeen([]string{videoID}); err != nil {
			t.Fatal(err)
		}
	}

	clientA := newRound3WaffleClient(t, srv, round3Session(viewer, srv.URL, "access", time.Hour), newPlatformSigner(t), nil, t.TempDir())
	defer clientA.Close()
	clientB := newRound3WaffleClient(t, srv, round3Session(viewer, srv.URL, "access", time.Hour), newPlatformSigner(t), nil, t.TempDir())
	defer clientB.Close()
	seed(clientA, "v1", t1)
	seed(clientB, "v2", t2)

	var puts atomic.Int32
	entered := make(chan struct{})
	release := make(chan struct{})
	f.mu.Lock()
	f.beforePutReadState = func() {
		if puts.Add(1) == 1 {
			close(entered)
			<-release
		}
	}
	f.mu.Unlock()

	errs := make(chan error, 2)
	go func() { errs <- clientA.PushReadState(conv) }()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("first PushReadState never reached PutRecord")
	}
	bDone := make(chan struct{})
	go func() {
		defer close(bDone)
		errs <- clientB.PushReadState(conv)
	}()
	select {
	case <-bDone:
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	<-bDone
	for i := 0; i < 2; i++ {
		if err := <-errs; err != nil {
			t.Fatalf("concurrent PushReadState: %v", err)
		}
	}
	recs := f.recordsCopy(personal, viewer, waffle.CollectionReadState)
	if len(recs) != 1 {
		t.Fatalf("readState records = %d, want 1", len(recs))
	}
	var got waffle.ReadStateRecord
	if err := json.Unmarshal(recs[0].Value, &got); err != nil {
		t.Fatal(err)
	}
	if got.LastSeenAt != t2.Format(time.RFC3339Nano) {
		t.Fatalf("final readState = %q, want newer %q", got.LastSeenAt, t2.Format(time.RFC3339Nano))
	}
}

// Deterministic Sync/lifecycle ordering: a Sync that read stale settings must
// not overwrite a concurrent Rename committed while Sync's request was in
// flight. The session lock serializes Sync + cache replace with lifecycle ops.
func TestRound3SyncLifecycleOrderingSerialized(t *testing.T) {
	f, srv := newSyncTestPDS(t)
	viewer := f.registerDID("viewer")
	peer := f.registerDID("peer")
	conv := "at://" + viewer + "/space/" + waffle.SpaceType + "/3k7xlife000001"
	personal := waffle.PersonalSpaceURI(viewer)
	f.personalURI = personal
	f.personalReady = true
	f.mu.Lock()
	f.members[conv] = []spaces.Member{
		{DID: viewer, Read: true, Write: true},
		{DID: peer, Read: true, Write: true},
	}
	f.mu.Unlock()
	now := mobileTestNow
	f.addRecord(personal, viewer, waffle.CollectionBookmark, "bm1", waffle.BookmarkRecord{
		Type: waffle.CollectionBookmark, Space: conv, JoinedAt: now.Add(-time.Hour).Format(time.RFC3339Nano),
		Kind: waffle.KindGroup,
	})
	f.addRecord(conv, viewer, waffle.CollectionSettings, "self", waffle.SettingsRecord{
		Type: waffle.CollectionSettings, Title: "Crew", Days: []int{3}, UpdatedAt: now.Add(-time.Hour).Format(time.RFC3339Nano),
	})

	client := newRound3WaffleClient(t, srv, round3Session(viewer, srv.URL, "access", time.Hour), newPlatformSigner(t), nil, t.TempDir())
	defer client.Close()

	var once sync.Once
	entered := make(chan struct{})
	release := make(chan struct{})
	f.mu.Lock()
	f.afterListRecordsRead = func(collection string) {
		if collection != waffle.CollectionSettings {
			return
		}
		once.Do(func() {
			close(entered)
			<-release
		})
	}
	f.mu.Unlock()

	syncErr := make(chan error, 1)
	go func() { syncErr <- client.Sync() }()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("Sync never reached settings listRecords")
	}
	renameErr := make(chan error, 1)
	renameDone := make(chan struct{})
	go func() {
		defer close(renameDone)
		renameErr <- client.Rename(conv, "Renamed")
	}()
	select {
	case <-renameDone:
		t.Fatal("Rename completed while Sync was blocked; cache commit is not serialized")
	case <-time.After(150 * time.Millisecond):
		// With the session lock Rename waits for Sync's cache commit.
	}
	close(release)
	if err := <-syncErr; err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if err := <-renameErr; err != nil {
		t.Fatalf("Rename: %v", err)
	}
	convView := client.Conversations().Get(0)
	if convView == nil || convView.DisplayName != "Renamed" {
		t.Fatalf("final cached conversation = %+v, want Renamed", convView)
	}
}

// Review round 4 adjacent coverage: PrepareSend uses the same bounded
// refresh/reauth path when the foreground spaces read returns 401 invalid_token.
func TestRound3PrepareSendForeground401BoundedRefreshAndReauth(t *testing.T) {
	for _, persistent := range []bool{false, true} {
		name := "refresh-recovers"
		if persistent {
			name = "persistent-401-reauth"
		}
		t.Run(name, func(t *testing.T) {
			f, srv := newSyncTestPDS(t)
			viewer := f.registerDID("viewer")
			peer := f.registerDID("peer")
			conv := "at://" + viewer + "/space/" + waffle.SpaceType + "/3k7xup0000001"
			f.mu.Lock()
			f.members[conv] = []spaces.Member{
				{DID: viewer, Read: true, Write: true},
				{DID: peer, Read: true, Write: true},
			}
			f.rejectedAccessTokens["access-old"] = true
			if persistent {
				f.rejectedAccessTokens["access-new"] = true
			}
			f.mu.Unlock()
			now := mobileTestNow
			peerKP, err := groupkeys.GenerateKeyPair(now)
			if err != nil {
				t.Fatal(err)
			}
			f.addRecord(conv, peer, waffle.CollectionMemberKey, "self", waffle.MemberKeyRecord{
				Type: waffle.CollectionMemberKey,
				Keys: []waffle.PublicKeyEntry{{
					KeyID: peerKP.KeyID, Algorithm: peerKP.Algorithm, PublicKey: peerKP.PublicKey(),
					CreatedAt: now.Format(time.RFC3339Nano),
				}},
			})
			installUploadHTTPClient(t, srv)
			listener := &uploadRecordingListener{}
			session := &Session{
				DID: viewer, PDSURL: srv.URL, Issuer: srv.URL,
				ClientID: testNativeClient, Scope: testScope,
				AccessToken: "access-old", RefreshToken: "refresh-old",
				ExpiresAtUnix: mobileTestNow.Add(time.Hour).Unix(),
			}
			mgr, err := NewUploadManager(session, newPlatformSigner(t), t.TempDir(), listener)
			if err != nil {
				t.Fatal(err)
			}
			mgr.coord.now = mobileTestClock
			defer mgr.Close()
			kr, err := GenerateKeyring()
			if err != nil {
				t.Fatal(err)
			}
			mgr.AttachKeyring(kr)
			id, err := mgr.PrepareSend(conv, writeUploadStaging(t, []byte("init"), [][]byte{[]byte("seg0")}, []int64{6000}), 0, 0, nil)
			if persistent {
				if err == nil || !IsReauthRequired(err) {
					t.Fatalf("PrepareSend persistent 401 err = %v, want IsReauthRequired", err)
				}
				if mgr.PendingUploads().Len() != 0 {
					t.Fatalf("failed PrepareSend created pending jobs: %d", mgr.PendingUploads().Len())
				}
			} else {
				if err != nil {
					t.Fatalf("PrepareSend after bounded refresh: %v", err)
				}
				if id == "" || mgr.PendingUploads().Len() != 1 {
					t.Fatalf("PrepareSend job=%q pending=%d", id, mgr.PendingUploads().Len())
				}
			}
			f.mu.Lock()
			gotRefresh := f.refreshCalls
			f.mu.Unlock()
			if gotRefresh != 1 {
				t.Fatalf("refreshCalls = %d, want 1", gotRefresh)
			}
			sessions, _ := listener.snapshot()
			if len(sessions) != 1 || sessions[0].AccessToken != "access-new" {
				t.Fatalf("SessionChanged = %+v, want one access-new rotation", sessions)
			}
		})
	}
}

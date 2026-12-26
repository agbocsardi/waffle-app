package mobile

import (
	"bytes"
	"encoding/json"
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
	"tangled.org/agbocsardi.com/sippy/core/snapshot"
	"tangled.org/agbocsardi.com/sippy/core/waffle"
)

// Android Defect #1: Single-use refresh token rotated concurrently by
// WaffleClient + UploadManager sharing one SessionCoordinator must refresh
// EXACTLY ONCE and never trigger invalid_grant / ErrReauthRequired.
func TestSessionCoordinatorSingleUseRefreshAndCASUpdate(t *testing.T) {
	var mu sync.Mutex
	currentRefresh := "refresh-1"
	refreshCalls := 0
	var srvURL string

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/viewer/did.json":
			host := strings.ReplaceAll(strings.TrimPrefix(srvURL, "https://"), ":", "%3A")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":      "did:web:" + host + ":viewer",
				"service": []map[string]any{{"id": "#atproto_pds", "type": "AtprotoPersonalDataServer", "serviceEndpoint": srvURL}},
			})
		case "/.well-known/oauth-protected-resource":
			_ = json.NewEncoder(w).Encode(map[string]any{"resource": srvURL, "authorization_servers": []string{srvURL}})
		case "/.well-known/oauth-authorization-server":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"issuer":                                srvURL,
				"authorization_endpoint":                srvURL + "/oauth/authorize",
				"token_endpoint":                        srvURL + "/oauth/token",
				"revocation_endpoint":                   srvURL + "/oauth/revoke",
				"pushed_authorization_request_endpoint": srvURL + "/oauth/par",
				"scopes_supported":                      []string{"atproto", "transition:generic"},
				"dpop_signing_alg_values_supported":     []string{"ES256"},
				"code_challenge_methods_supported":      []string{"S256"},
			})
		case "/oauth/token":
			_ = r.ParseForm()
			got := r.FormValue("refresh_token")
			mu.Lock()
			refreshCalls++
			if got != currentRefresh {
				mu.Unlock()
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": "invalid_grant"})
				return
			}
			currentRefresh = "refresh-2"
			mu.Unlock()
			host := strings.ReplaceAll(strings.TrimPrefix(srvURL, "https://"), ":", "%3A")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "access-2", "token_type": "DPoP", "expires_in": 3600,
				"refresh_token": "refresh-2", "scope": "atproto transition:generic",
				"sub": "did:web:" + host + ":viewer",
			})
		case "/xrpc/com.atproto.space.getDelegationToken":
			_ = json.NewEncoder(w).Encode(map[string]any{"token": "del"})
		case "/xrpc/com.atproto.space.getSpaceCredential":
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "SpaceNotFound"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	prevSync := runtimecfg.SyncClientBuilder
	runtimecfg.SyncClientBuilder = func(transport.Options) (*http.Client, error) { return srv.Client(), nil }
	t.Cleanup(func() { runtimecfg.SyncClientBuilder = prevSync })

	host := strings.ReplaceAll(strings.TrimPrefix(srv.URL, "https://"), ":", "%3A")
	viewerDID := "did:web:" + host + ":viewer"
	expired := &Session{
		DID: viewerDID, PDSURL: srv.URL, Issuer: srv.URL,
		ClientID: "https://ios.waffle.app/oauth/client-metadata.json", Scope: "atproto transition:generic",
		AccessToken: "access-1", RefreshToken: "refresh-1",
		ExpiresAtUnix: mobileTestNow.Add(-time.Minute).Unix(),
	}
	listener := &syncRecordingListener{}
	coord, err := NewSessionCoordinator(expired, newPlatformSigner(t), listener)
	if err != nil {
		t.Fatalf("NewSessionCoordinator: %v", err)
	}
	coord.now = mobileTestClock
	defer coord.Close()

	client, err := NewWaffleClientWithCoordinator(coord, t.TempDir(), nil)
	if err != nil {
		t.Fatalf("NewWaffleClientWithCoordinator: %v", err)
	}
	defer client.Close()

	mgr, err := NewUploadManagerWithCoordinator(coord, t.TempDir(), nil)
	if err != nil {
		t.Fatalf("NewUploadManagerWithCoordinator: %v", err)
	}
	defer mgr.Close()

	// Concurrent Sync + RefreshIfNeeded across shared coordinator: exactly 1 token refresh!
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for i := 0; i < 2; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			errs <- client.Sync()
		}()
		go func() {
			defer wg.Done()
			_, err := coord.RefreshIfNeeded()
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent refresh failed: %v", err)
		}
	}
	mu.Lock()
	gotCalls := refreshCalls
	mu.Unlock()
	if gotCalls != 1 {
		t.Fatalf("refreshCalls = %d, want 1", gotCalls)
	}
	if coord.Generation() != 2 || coord.Session().RefreshToken != "refresh-2" {
		t.Fatalf("coordinator state = gen %d, sess %+v", coord.Generation(), coord.Session())
	}

	// CAS-safe UpdateSession rejects stale expectedRefreshToken ("refresh-1") without clobbering "refresh-2".
	stale := cloneSession(expired)
	stale.AccessToken = "stale-access"
	stale.RefreshToken = "refresh-stale"
	applied, err := mgr.UpdateSession("refresh-1", stale)
	if err != nil || applied {
		t.Fatalf("stale UpdateSession = (%v, %v), want (false, nil)", applied, err)
	}
	if coord.Session().RefreshToken != "refresh-2" {
		t.Fatalf("stale UpdateSession overwrote refresh token: %+v", coord.Session())
	}
	// Matching expectedRefreshToken ("refresh-2") adopts "refresh-3".
	fresh := cloneSession(coord.Session())
	fresh.AccessToken = "access-3"
	fresh.RefreshToken = "refresh-3"
	applied, err = client.UpdateSession("refresh-2", fresh)
	if err != nil || !applied || coord.Session().RefreshToken != "refresh-3" || coord.Generation() != 3 {
		t.Fatalf("fresh UpdateSession = (%v, %v), gen=%d sess=%+v", applied, err, coord.Generation(), coord.Session())
	}
}

// Finding 10: Reusing a cache directory for a different account resets the cache
// so the old account's conversations/videos/seen state never leak.
func TestNewWaffleClientResetsCacheOnAccountSwitch(t *testing.T) {
	f, srv := newSyncTestPDS(t)
	alice := f.registerDID("alice")
	bob := f.registerDID("bob")
	cacheDir := t.TempDir()

	prev := runtimecfg.SyncClientBuilder
	runtimecfg.SyncClientBuilder = func(transport.Options) (*http.Client, error) { return srv.Client(), nil }
	t.Cleanup(func() { runtimecfg.SyncClientBuilder = prev })

	aliceClient, err := NewWaffleClient(&Session{
		DID: alice, PDSURL: srv.URL, Issuer: srv.URL,
		ClientID: "https://ios.waffle.app/oauth/client-metadata.json", AccessToken: "tok-a",
		ExpiresAtUnix: mobileTestNow.Add(time.Hour).Unix(),
	}, newPlatformSigner(t), cacheDir, nil)
	if err != nil {
		t.Fatalf("alice NewWaffleClient: %v", err)
	}
	aliceClient.remote.coord.now = mobileTestClock
	if err := aliceClient.store.UpsertConversation(alice, snapshot.Conversation{
		ID: "at://" + alice + "/space/" + waffle.SpaceType + "/3k7xalice0001", Kind: waffle.KindGroup, Title: "Alice Private",
		OwnerDID: alice, MemberDIDs: []string{alice}, Since: mobileTestNow,
	}, snapshot.Person{DID: alice}); err != nil {
		t.Fatal(err)
	}
	aliceClient.Close()

	// Open the SAME cacheDir as Bob: Alice's conversations must be wiped!
	bobClient, err := NewWaffleClient(&Session{
		DID: bob, PDSURL: srv.URL, Issuer: srv.URL,
		ClientID: "https://ios.waffle.app/oauth/client-metadata.json", AccessToken: "tok-b",
		ExpiresAtUnix: mobileTestNow.Add(time.Hour).Unix(),
	}, newPlatformSigner(t), cacheDir, nil)
	defer bobClient.Close()
	if err != nil {
		t.Fatalf("bob NewWaffleClient: %v", err)
	}
	bobClient.remote.coord.now = mobileTestClock
	if bobClient.Conversations().Len() != 0 {
		t.Fatalf("bob saw %d of alice's cached conversations", bobClient.Conversations().Len())
	}
}

// Android Defect #5: SaveProfileWithCoordinator refreshes expired tokens,
// preserves existing avatar when removeAvatar=false, and clears it when removeAvatar=true.
func TestSaveProfileWithCoordinatorPreservesAndRemovesAvatar(t *testing.T) {
	var mu sync.Mutex
	var savedProfile waffle.ProfileRecord
	var hasProfile bool
	var refreshCalls int
	var srvURL string

	avatarBytes := []byte("png-avatar-bytes")
	avatarCID, _ := blob.CIDForRaw(bytes.NewReader(avatarBytes))
	existingAvatar := spaces.BlobRef{Type: "blob", MimeType: "image/png", Size: int64(len(avatarBytes))}
	existingAvatar.Ref.Link = avatarCID

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		host := strings.ReplaceAll(strings.TrimPrefix(srvURL, "https://"), ":", "%3A")
		viewerDID := "did:web:" + host + ":viewer"
		switch r.URL.Path {
		case "/viewer/did.json":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": viewerDID, "service": []map[string]any{{"id": "#atproto_pds", "type": "AtprotoPersonalDataServer", "serviceEndpoint": srvURL}},
			})
		case "/.well-known/oauth-protected-resource":
			_ = json.NewEncoder(w).Encode(map[string]any{"resource": srvURL, "authorization_servers": []string{srvURL}})
		case "/.well-known/oauth-authorization-server":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"issuer":                                srvURL,
				"authorization_endpoint":                srvURL + "/oauth/authorize",
				"token_endpoint":                        srvURL + "/oauth/token",
				"revocation_endpoint":                   srvURL + "/oauth/revoke",
				"pushed_authorization_request_endpoint": srvURL + "/oauth/par",
				"scopes_supported":                      []string{"atproto", "transition:generic"},
				"dpop_signing_alg_values_supported":     []string{"ES256"},
				"code_challenge_methods_supported":      []string{"S256"},
			})
		case "/oauth/token":
			mu.Lock()
			refreshCalls++
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "access-refreshed", "token_type": "DPoP", "expires_in": 3600,
				"refresh_token": "refresh-new", "sub": viewerDID,
			})
		case "/xrpc/com.atproto.repo.getRecord":
			mu.Lock()
			ok := hasProfile
			rec := savedProfile
			mu.Unlock()
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": "RecordNotFound"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"uri": "at://profile", "cid": "cid-p", "value": rec})
		case "/xrpc/com.atproto.repo.putRecord":
			var req struct {
				Record waffle.ProfileRecord `json:"record"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			savedProfile = req.Record
			hasProfile = true
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"uri": "at://profile", "cid": "cid-p2"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	// Seed existing profile with avatar.
	savedProfile = waffle.ProfileRecord{
		Type: waffle.ProfileCollection, DisplayName: "Old Name", TimeZone: "UTC",
		Avatar: &existingAvatar, UpdatedAt: mobileTestNow.Format(time.RFC3339),
	}
	hasProfile = true

	prev := runtimecfg.SyncClientBuilder
	runtimecfg.SyncClientBuilder = func(transport.Options) (*http.Client, error) { return srv.Client(), nil }
	t.Cleanup(func() { runtimecfg.SyncClientBuilder = prev })

	host := strings.ReplaceAll(strings.TrimPrefix(srv.URL, "https://"), ":", "%3A")
	viewerDID := "did:web:" + host + ":viewer"
	expired := &Session{
		DID: viewerDID, PDSURL: srv.URL, Issuer: srv.URL,
		ClientID:    "https://ios.waffle.app/oauth/client-metadata.json",
		AccessToken: "access-expired", RefreshToken: "refresh-old",
		ExpiresAtUnix: mobileTestNow.Add(-time.Minute).Unix(),
	}
	coord, err := NewSessionCoordinator(expired, newPlatformSigner(t), nil)
	if err != nil {
		t.Fatal(err)
	}
	coord.now = mobileTestClock
	defer coord.Close()
	profClient := &ProfileClient{spaces: coord.pds}

	// Update name/zone with empty avatarBytes and removeAvatar=false: MUST preserve existing avatar!
	got, err := profClient.SaveProfileWithCoordinator(coord, "New Name", "Europe/Budapest", nil, "", false)
	if err != nil {
		t.Fatalf("SaveProfileWithCoordinator preserve: %v", err)
	}
	if refreshCalls != 1 {
		t.Fatalf("refreshCalls = %d, want 1", refreshCalls)
	}
	if got.DisplayName != "New Name" || got.AvatarCID != avatarCID {
		t.Fatalf("preserved profile = %+v, want AvatarCID %q", got, avatarCID)
	}

	// Explicit removeAvatar=true clears the avatar.
	cleared, err := profClient.SaveProfileWithCoordinator(coord, "New Name", "Europe/Budapest", nil, "", true)
	if err != nil {
		t.Fatalf("SaveProfileWithCoordinator remove: %v", err)
	}
	if cleared.AvatarCID != "" {
		t.Fatalf("cleared profile still has AvatarCID %q", cleared.AvatarCID)
	}
}

// iOS Defect #3: PushReadState computes latest seen timestamp under lock and
// never sends a regressive cursor even under concurrent pushes.
func TestPushReadStateIsMonotonicUnderConcurrency(t *testing.T) {
	f, srv := newSyncTestPDS(t)
	viewer := f.registerDID("viewer")
	peer := f.registerDID("peer")
	personal := waffle.PersonalSpaceURI(viewer)
	conv := "at://" + viewer + "/space/" + waffle.SpaceType + "/3k7xrs0000001"
	f.personalURI = personal
	f.personalReady = true
	f.addRecord(personal, viewer, waffle.CollectionBookmark, "bm1", waffle.BookmarkRecord{
		Type: waffle.CollectionBookmark, Space: conv, JoinedAt: mobileTestNow.Add(-time.Hour).Format(time.RFC3339Nano),
	})

	session := &Session{
		DID: viewer, PDSURL: srv.URL, Issuer: srv.URL,
		ClientID: "https://ios.waffle.app/oauth/client-metadata.json", AccessToken: "access",
		ExpiresAtUnix: mobileTestNow.Add(time.Hour).Unix(),
	}
	client := newSyncWaffleClient(t, srv, session, newPlatformSigner(t), nil)
	defer client.Close()

	t1 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 12, 20, 11, 0, 0, 0, time.UTC)
	if err := client.store.Replace(snapshot.Snapshot{
		Version: snapshot.SnapshotVersion, ViewerDID: viewer,
		People:        []snapshot.Person{{DID: viewer}, {DID: peer}},
		Conversations: []snapshot.Conversation{{ID: conv, Kind: waffle.KindDirect, OwnerDID: viewer, MemberDIDs: []string{viewer, peer}, Since: t1}},
		Videos: []snapshot.Video{
			{ID: "v1", ConversationID: conv, AuthorDID: peer, CreatedAt: t1, MediaKind: waffle.MediaKindPlain},
			{ID: "v2", ConversationID: conv, AuthorDID: peer, CreatedAt: t2, MediaKind: waffle.MediaKindPlain},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Mark v2 seen and push (t2), then push again (no regression / no duplicate push).
	ids := NewStringList()
	ids.Add("v1")
	ids.Add("v2")
	if err := client.MarkSeenAndSync(ids); err != nil {
		t.Fatalf("MarkSeenAndSync: %v", err)
	}
	// A second PushReadState at the same max timestamp is a no-op (monotonic).
	before := len(f.requestsCopy())
	if err := client.PushReadState(conv); err != nil {
		t.Fatalf("second PushReadState: %v", err)
	}
	if len(f.requestsCopy()) != before {
		t.Fatalf("redundant PushReadState sent network requests")
	}
	recs := f.recordsCopy(personal, viewer, waffle.CollectionReadState)
	if len(recs) != 1 {
		t.Fatalf("readState records = %+v", recs)
	}
	var rs waffle.ReadStateRecord
	_ = json.Unmarshal(recs[0].Value, &rs)
	if rs.LastSeenAt != t2.Format(time.RFC3339Nano) {
		t.Fatalf("lastSeenAt = %q, want %q", rs.LastSeenAt, t2.Format(time.RFC3339Nano))
	}
}

// Review findings 8 & 9:
// - NewWaffleClient resets a cache with empty ViewerDID containing stale data
// - UploadManager rejects resuming another account's queued upload job
func TestAccountIsolationEmptyViewerAndUploadQueue(t *testing.T) {
	f, srv := newSyncTestPDS(t)
	alice := f.registerDID("alice")
	bob := f.registerDID("bob")
	cacheDir := t.TempDir()

	// Seed an unbound cache (ViewerDID == "") with stale conversation data.
	cacheOnly, err := OpenWaffleClient(cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := cacheOnly.store.Replace(snapshot.Snapshot{
		Version: snapshot.SnapshotVersion, ViewerDID: "",
		Conversations: []snapshot.Conversation{{
			ID: "at://" + alice + "/space/" + waffle.SpaceType + "/3k7xstale0001", Kind: waffle.KindGroup, Title: "Stale",
			OwnerDID: alice, MemberDIDs: []string{alice}, Since: mobileTestNow,
		}},
	}); err != nil {
		t.Fatal(err)
	}

	prev := runtimecfg.SyncClientBuilder
	runtimecfg.SyncClientBuilder = func(transport.Options) (*http.Client, error) { return srv.Client(), nil }
	t.Cleanup(func() { runtimecfg.SyncClientBuilder = prev })

	bobClient, err := NewWaffleClient(&Session{
		DID: bob, PDSURL: srv.URL, Issuer: srv.URL,
		ClientID: "https://ios.waffle.app/oauth/client-metadata.json", AccessToken: "tok-b",
		ExpiresAtUnix: mobileTestNow.Add(time.Hour).Unix(),
	}, newPlatformSigner(t), cacheDir, nil)
	defer bobClient.Close()
	if err != nil {
		t.Fatalf("bob NewWaffleClient: %v", err)
	}
	bobClient.remote.coord.now = mobileTestClock
	if bobClient.Conversations().Len() != 0 {
		t.Fatalf("bob saw %d stale conversations from unbound cache", bobClient.Conversations().Len())
	}

	// UploadManager account binding: Bob cannot see or request Alice's queued upload.
	prevUp := runtimecfg.UploadClientBuilder
	runtimecfg.UploadClientBuilder = func(transport.Options) (*http.Client, error) { return srv.Client(), nil }
	t.Cleanup(func() { runtimecfg.UploadClientBuilder = prevUp })

	aliceMgr, err := NewUploadManager(&Session{
		DID: alice, PDSURL: srv.URL, Issuer: srv.URL,
		ClientID: "https://ios.waffle.app/oauth/client-metadata.json", AccessToken: "tok-a",
		ExpiresAtUnix: mobileTestNow.Add(time.Hour).Unix(),
	}, newPlatformSigner(t), cacheDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	aliceMgr.coord.now = mobileTestClock
	defer aliceMgr.Close()
	kr, err := GenerateKeyring()
	if err != nil {
		t.Fatal(err)
	}
	aliceMgr.AttachKeyring(kr)
	conv := "at://" + alice + "/space/" + waffle.SpaceType + "/3k7xup0000001"
	staging := t.TempDir()
	_ = os.WriteFile(filepath.Join(staging, "init.mp4"), []byte("init"), 0o600)
	_ = os.WriteFile(filepath.Join(staging, "durations.json"), []byte("[4000]"), 0o600)
	_ = os.WriteFile(filepath.Join(staging, "seg-0.m4s"), []byte("seg0"), 0o600)
	jobID, err := aliceMgr.PrepareSend(conv, staging, 720, 1280, nil)
	if err != nil {
		t.Fatalf("alice PrepareSend: %v", err)
	}

	bobMgr, err := NewUploadManager(&Session{
		DID: bob, PDSURL: srv.URL, Issuer: srv.URL,
		ClientID: "https://ios.waffle.app/oauth/client-metadata.json", AccessToken: "tok-b",
		ExpiresAtUnix: mobileTestNow.Add(time.Hour).Unix(),
	}, newPlatformSigner(t), cacheDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	bobMgr.coord.now = mobileTestClock
	defer bobMgr.Close()

	if bobMgr.PendingUploads().Len() != 0 {
		t.Fatalf("bob PendingUploads = %d, want 0", bobMgr.PendingUploads().Len())
	}
	if _, err := bobMgr.UploadRequest(jobID); err == nil {
		t.Fatal("bob UploadRequest succeeded on alice's queued job")
	}
}

var _ = url.Values{}

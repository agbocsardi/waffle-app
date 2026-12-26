package mobile

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"tangled.org/agbocsardi.com/sippy/core/blob"
	"testing"
	"time"

	"tangled.org/agbocsardi.com/sippy/core/atproto/spaces"
	"tangled.org/agbocsardi.com/sippy/core/groupkeys"
	"tangled.org/agbocsardi.com/sippy/core/media"
	"tangled.org/agbocsardi.com/sippy/core/store"
	"tangled.org/agbocsardi.com/sippy/core/waffle"
)

func setupSyncConversation(t *testing.T, f *syncTestPDS, viewer, peer string) (personal, conv string) {
	t.Helper()
	personal = waffle.PersonalSpaceURI(viewer)
	conv = "at://" + viewer + "/space/" + waffle.SpaceType + "/3k7x2ab3cd4ef"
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
	return personal, conv
}

type remoteMediaEnv struct {
	f       *syncTestPDS
	srv     *httptest.Server
	client  *WaffleClient
	keyring *Keyring
	viewer  string
	peer    string
	conv    string
}

func newRemoteMediaEnv(t *testing.T, expiresIn time.Duration, listener Listener) *remoteMediaEnv {
	t.Helper()
	f, srv := newSyncTestPDS(t)
	viewer := f.registerDID("viewer")
	peer := f.registerDID("peer")
	_, conv := setupSyncConversation(t, f, viewer, peer)
	session := &Session{
		DID:           viewer,
		PDSURL:        srv.URL,
		Issuer:        srv.URL,
		ClientID:      "https://ios.waffle.app/oauth/client-metadata.json",
		Scope:         "atproto transition:generic",
		AccessToken:   "access-old",
		RefreshToken:  "refresh-old",
		ExpiresAtUnix: mobileTestNow.Add(expiresIn).Unix(),
		DPoPNonce:     "nonce-old",
	}
	client := newSyncWaffleClient(t, srv, session, newPlatformSigner(t), listener)
	t.Cleanup(func() { client.Close() })
	keyring, err := GenerateKeyring()
	if err != nil {
		t.Fatalf("GenerateKeyring: %v", err)
	}
	client.AttachKeyring(keyring)
	return &remoteMediaEnv{f: f, srv: srv, client: client, keyring: keyring, viewer: viewer, peer: peer, conv: conv}
}

type sealedRemoteMedia struct {
	record         waffle.VideoRecord
	initPlain      []byte
	segPlain       [][]byte
	meta           media.Metadata
	sealedInit     []byte
	sealedSegments [][]byte
	sealedMeta     []byte
	envelope       []byte
}

func buildSealedRemoteMedia(t *testing.T, keyring *Keyring, viewer, peer, conv, rkey string) *sealedRemoteMedia {
	t.Helper()
	recipient, ok := keyring.activeRecipient(viewer)
	if !ok {
		t.Fatal("keyring has no active recipient")
	}
	sealer, err := waffle.NewSealer([]int64{6000, 4000})
	if err != nil {
		t.Fatalf("NewSealer: %v", err)
	}
	fx := &sealedRemoteMedia{
		initPlain: []byte("ftyp+moov-init-data"),
		segPlain:  [][]byte{[]byte("moof+mdat-segment-0"), []byte("moof+mdat-segment-1")},
		meta: media.Metadata{
			Language: "en",
			Transcript: []media.TranscriptSegment{{
				StartMs: 0, EndMs: 1500, Text: "hello there",
			}},
		},
	}
	fx.sealedInit, err = sealer.Add(-1, fx.initPlain)
	if err != nil {
		t.Fatalf("seal init: %v", err)
	}
	for i, plain := range fx.segPlain {
		sealed, err := sealer.Add(i, plain)
		if err != nil {
			t.Fatalf("seal segment %d: %v", i, err)
		}
		fx.sealedSegments = append(fx.sealedSegments, sealed)
	}
	fx.sealedMeta, err = sealer.AddMetadata(fx.meta)
	if err != nil {
		t.Fatalf("seal metadata: %v", err)
	}
	rec, cek, err := sealer.Finish()
	if err != nil {
		t.Fatalf("Finish: %v", err)
	}
	envelope, err := groupkeys.WrapCEK(groupkeys.WrapContext{
		SpaceURI: conv, AuthorDID: peer, RKey: rkey,
	}, cek, []groupkeys.Recipient{recipient})
	if err != nil {
		t.Fatalf("WrapCEK: %v", err)
	}
	if err := rec.AttachKeyEnvelope(groupkeys.SchemeHybridMlKem768X25519V1, envelope); err != nil {
		t.Fatalf("AttachKeyEnvelope: %v", err)
	}
	if err := rec.Validate(); err != nil {
		t.Fatalf("record Validate: %v", err)
	}
	fx.record = rec
	fx.envelope = envelope
	return fx
}

func (fx *sealedRemoteMedia) seed(f *syncTestPDS, peer, conv, rkey string) {
	f.addRecord(conv, peer, waffle.CollectionVideo, rkey, fx.record)
	f.addBlob(peer, fx.record.Media.Init.Ref.Link, fx.sealedInit)
	for i, seg := range fx.record.Media.Segments {
		f.addBlob(peer, seg.Blob.Ref.Link, fx.sealedSegments[i])
	}
	if fx.record.Media.Metadata != nil {
		f.addBlob(peer, fx.record.Media.Metadata.Ref.Link, fx.sealedMeta)
	}
	f.addBlob(peer, fx.record.Media.Key.Envelope.Ref.Link, fx.envelope)
}

func countPDSRequests(f *syncTestPDS, path string) int {
	n := 0
	for _, req := range f.requestsCopy() {
		if req.Path == path {
			n++
		}
	}
	return n
}

func TestSyncHydratesProfiles(t *testing.T) {
	f, srv := newSyncTestPDS(t)
	viewer := f.registerDID("viewer")
	peerA := f.registerDID("alice")
	peerB := f.registerDID("bob")
	peerC := f.registerDID("carol")
	peerD := f.registerDID("dave")
	personal := waffle.PersonalSpaceURI(viewer)
	conv := "at://" + viewer + "/space/" + waffle.SpaceType + "/3k7x2ab3cd4ef"
	f.personalURI = personal
	f.personalReady = true
	f.members[conv] = []spaces.Member{
		{DID: viewer, Read: true, Write: true},
		{DID: peerA, Read: true, Write: true},
		{DID: peerB, Read: true, Write: true},
		{DID: peerC, Read: true, Write: true},
		{DID: peerD, Read: true, Write: true},
	}
	now := mobileTestNow
	f.addRecord(personal, viewer, waffle.CollectionBookmark, "bm1", waffle.BookmarkRecord{
		Type: waffle.CollectionBookmark, Space: conv, JoinedAt: now.Add(-time.Hour).Format(time.RFC3339Nano),
	})
	f.addRecord(conv, viewer, waffle.CollectionSettings, "self", waffle.SettingsRecord{
		Type: waffle.CollectionSettings, Title: "Crew", Days: []int{int(now.Weekday())},
		UpdatedAt: now.Add(-time.Hour).Format(time.RFC3339Nano),
	})
	avatarCID := cidOf(t, "alice-avatar")
	avatarRef := spaces.BlobRef{Type: "blob", MimeType: "image/webp", Size: 4096}
	avatarRef.Ref.Link = avatarCID
	f.addPublicRecord(viewer, waffle.ProfileCollection, waffle.ProfileRKey, waffle.ProfileRecord{
		Type: waffle.ProfileCollection, DisplayName: "Robin", TimeZone: "Europe/London", UpdatedAt: "2026-12-21T10:00:00Z",
	})
	f.addPublicRecord(peerA, waffle.ProfileCollection, waffle.ProfileRKey, waffle.ProfileRecord{
		Type: waffle.ProfileCollection, DisplayName: "Alice", TimeZone: "Europe/Budapest",
		Avatar: &avatarRef, UpdatedAt: "2026-12-21T10:00:00Z",
	})
	f.addPublicRecord(peerC, waffle.ProfileCollection, waffle.ProfileRKey, waffle.ProfileRecord{
		Type: waffle.ProfileCollection, DisplayName: "Carol", TimeZone: "Mars/Olympus", UpdatedAt: "2026-12-21T10:00:00Z",
	})
	f.addPublicRecord(peerD, waffle.ProfileCollection, waffle.ProfileRKey, json.RawMessage(`"not-an-object"`))
	f.addProfile(peerB, map[string]any{
		"did": peerB, "handle": "bob.bsky.social", "displayName": " Bob \tSmith ",
		"avatar": "https://cdn.bsky.app/bob.jpg",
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
	client := newSyncWaffleClient(t, srv, session, newPlatformSigner(t), nil)
	defer client.Close()
	if err := client.Sync(); err != nil {
		t.Fatalf("Sync: %v", err)
	}

	alice := client.Person(peerA)
	if alice == nil || alice.DisplayName != "Alice" || alice.TimeZone != "Europe/Budapest" ||
		alice.AvatarCID != avatarCID || alice.Handle != "" || alice.AvatarURL != "" {
		t.Fatalf("Alice person = %+v", alice)
	}
	bob := client.Person(peerB)
	if bob == nil || bob.Handle != "bob.bsky.social" || bob.DisplayName != "Bob Smith" ||
		bob.AvatarURL != "https://cdn.bsky.app/bob.jpg" || bob.TimeZone != "" || bob.AvatarCID != "" {
		t.Fatalf("Bob person = %+v", bob)
	}
	carol := client.Person(peerC)
	if carol == nil || carol.DisplayName != "" || carol.TimeZone != "" || carol.Handle != "" || carol.AvatarURL != "" {
		t.Fatalf("Carol broken profile should stay blank: %+v", carol)
	}
	dave := client.Person(peerD)
	if dave == nil || dave.DisplayName != "" || dave.TimeZone != "" || dave.Handle != "" || dave.AvatarURL != "" {
		t.Fatalf("Dave malformed profile should stay blank: %+v", dave)
	}
	// Only the missing Sippy profile fell back to Bluesky.
	var socialActors []string
	for _, req := range f.requestsCopy() {
		if req.Path == "/xrpc/app.bsky.actor.getProfile" {
			socialActors = append(socialActors, req.Query.Get("actor"))
		}
	}
	if len(socialActors) != 1 || socialActors[0] != peerB {
		t.Fatalf("social profile calls = %v, want only Bob", socialActors)
	}
}

func TestOpenRemoteMediaStreamsAndCaches(t *testing.T) {
	env := newRemoteMediaEnv(t, time.Hour, nil)
	const rkey = "3k7x2ab3cd4eg"
	fx := buildSealedRemoteMedia(t, env.keyring, env.viewer, env.peer, env.conv, rkey)
	fx.seed(env.f, env.peer, env.conv, rkey)

	id := waffle.VideoID(env.conv, env.peer, rkey)
	source, err := env.client.OpenRemoteMedia(id)
	if err != nil {
		t.Fatalf("OpenRemoteMedia: %v", err)
	}
	if source.SegmentCount() != 2 || source.DurationMs() != 10000 {
		t.Fatalf("timeline = %d segments, %d ms", source.SegmentCount(), source.DurationMs())
	}
	init, err := source.CodecInit()
	if err != nil || !bytes.Equal(init, fx.initPlain) {
		t.Fatalf("CodecInit = %q, err=%v", init, err)
	}
	for i, want := range fx.segPlain {
		got, err := source.Segment(i)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("Segment(%d) = %q, err=%v", i, got, err)
		}
	}
	gotNote, err := source.FormatNoteReply(1000, "Alice", "nice")
	if err != nil {
		t.Fatalf("FormatNoteReply: %v", err)
	}
	if want := fx.meta.FormatNoteReply(1000, "Alice", "nice"); gotNote != want {
		t.Fatalf("FormatNoteReply = %q, want %q", gotNote, want)
	}

	blobDir := filepath.Join(env.client.cacheDir, "blobs")
	for _, cid := range []string{
		fx.record.Media.Init.Ref.Link,
		fx.record.Media.Segments[0].Blob.Ref.Link,
		fx.record.Media.Segments[1].Blob.Ref.Link,
		fx.record.Media.Metadata.Ref.Link,
		fx.record.Media.Key.Envelope.Ref.Link,
	} {
		if _, err := os.Stat(filepath.Join(blobDir, cid)); err != nil {
			t.Fatalf("cached blob %s missing: %v", cid, err)
		}
	}
	firstGetBlobs := countPDSRequests(env.f, "/xrpc/com.atproto.space.getBlob")
	if firstGetBlobs != 5 {
		t.Fatalf("getBlob requests = %d, want 5 (envelope+init+2 segments+metadata)", firstGetBlobs)
	}

	// Reading again and reopening the same media hits the disk cache.
	if _, err := source.CodecInit(); err != nil {
		t.Fatalf("second CodecInit: %v", err)
	}
	if _, err := source.Segment(0); err != nil {
		t.Fatalf("second Segment(0): %v", err)
	}
	if _, err := source.FormatNoteReply(1000, "Alice", "nice"); err != nil {
		t.Fatalf("second FormatNoteReply: %v", err)
	}
	second, err := env.client.OpenRemoteMedia(id)
	if err != nil {
		t.Fatalf("second OpenRemoteMedia: %v", err)
	}
	if _, err := second.CodecInit(); err != nil {
		t.Fatalf("reopened CodecInit: %v", err)
	}
	if _, err := second.Segment(1); err != nil {
		t.Fatalf("reopened Segment(1): %v", err)
	}
	if got := countPDSRequests(env.f, "/xrpc/com.atproto.space.getBlob"); got != firstGetBlobs {
		t.Fatalf("getBlob requests after cached reads = %d, want %d", got, firstGetBlobs)
	}
}

func TestOpenRemoteMediaRejectsCorruptedBlobsWithoutCaching(t *testing.T) {
	t.Run("segment CID mismatch", func(t *testing.T) {
		env := newRemoteMediaEnv(t, time.Hour, nil)
		const rkey = "3k7x2ab3cd4eg"
		fx := buildSealedRemoteMedia(t, env.keyring, env.viewer, env.peer, env.conv, rkey)
		fx.seed(env.f, env.peer, env.conv, rkey)
		cid := fx.record.Media.Segments[0].Blob.Ref.Link
		corrupt := append([]byte(nil), fx.sealedSegments[0]...)
		corrupt[0] ^= 0xff
		env.f.addBlob(env.peer, cid, corrupt)

		source, err := env.client.OpenRemoteMedia(waffle.VideoID(env.conv, env.peer, rkey))
		if err != nil {
			t.Fatalf("OpenRemoteMedia: %v", err)
		}
		if _, err := source.CodecInit(); err != nil {
			t.Fatalf("CodecInit: %v", err)
		}
		if _, err := source.Segment(0); !errors.Is(err, waffle.ErrBlobCID) {
			t.Fatalf("Segment(0) of corrupted blob = %v, want ErrBlobCID", err)
		}
		path := filepath.Join(env.client.cacheDir, "blobs", cid)
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("corrupted blob was written to cache: %v", err)
		}
	})
	t.Run("key envelope CID mismatch", func(t *testing.T) {
		env := newRemoteMediaEnv(t, time.Hour, nil)
		const rkey = "3k7x2ab3cd4eg"
		fx := buildSealedRemoteMedia(t, env.keyring, env.viewer, env.peer, env.conv, rkey)
		fx.seed(env.f, env.peer, env.conv, rkey)
		cid := fx.record.Media.Key.Envelope.Ref.Link
		corrupt := append([]byte(nil), fx.envelope...)
		corrupt[0] ^= 0xff
		env.f.addBlob(env.peer, cid, corrupt)

		if _, err := env.client.OpenRemoteMedia(waffle.VideoID(env.conv, env.peer, rkey)); !errors.Is(err, waffle.ErrBlobCID) {
			t.Fatalf("OpenRemoteMedia with corrupted envelope = %v, want ErrBlobCID", err)
		}
		path := filepath.Join(env.client.cacheDir, "blobs", cid)
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("corrupted envelope was written to cache: %v", err)
		}
	})
}

func TestOpenRemoteMediaRefreshesSessionAndNotifies(t *testing.T) {
	listener := &syncRecordingListener{}
	env := newRemoteMediaEnv(t, 30*time.Second, listener)
	const rkey = "3k7x2ab3cd4eg"
	fx := buildSealedRemoteMedia(t, env.keyring, env.viewer, env.peer, env.conv, rkey)
	fx.seed(env.f, env.peer, env.conv, rkey)

	source, err := env.client.OpenRemoteMedia(waffle.VideoID(env.conv, env.peer, rkey))
	if err != nil {
		t.Fatalf("OpenRemoteMedia: %v", err)
	}
	if _, err := source.CodecInit(); err != nil {
		t.Fatalf("CodecInit: %v", err)
	}
	sessions, _ := listener.snapshot()
	if len(sessions) != 1 || sessions[0].AccessToken != "access-new" {
		t.Fatalf("SessionChanged = %+v, want one refreshed session", sessions)
	}
	if env.f.refreshCalls != 1 {
		t.Fatalf("refresh calls = %d, want 1", env.f.refreshCalls)
	}
}

func TestNextRemindersMobile(t *testing.T) {
	snap := store.Snapshot{
		Version:   store.SnapshotVersion,
		ViewerDID: "did:plc:me",
		Conversations: []store.Conversation{{
			ID: "c-wed", Kind: waffle.KindGroup,
			MemberDIDs: []string{"did:plc:me", "did:plc:peer"},
			Days:       []time.Weekday{time.Wednesday},
			Since:      time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC),
		}},
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	client, err := OpenWaffleClient(t.TempDir())
	if err != nil {
		t.Fatalf("OpenWaffleClient: %v", err)
	}
	if err := client.ImportSnapshot(raw); err != nil {
		t.Fatalf("ImportSnapshot: %v", err)
	}
	nowMs := time.Date(2026, time.January, 12, 10, 0, 0, 0, time.UTC).UnixMilli()
	list, err := client.NextReminders(nowMs, "UTC", 3)
	if err != nil {
		t.Fatalf("NextReminders: %v", err)
	}
	if list == nil || list.Len() != 3 {
		t.Fatalf("NextReminders list = %v, want 3 entries", list)
	}
	want := []int64{
		time.Date(2026, time.January, 14, 0, 0, 0, 0, time.UTC).UnixMilli(),
		time.Date(2026, time.January, 21, 0, 0, 0, 0, time.UTC).UnixMilli(),
		time.Date(2026, time.January, 28, 0, 0, 0, 0, time.UTC).UnixMilli(),
	}
	for i, w := range want {
		if got := list.Get(i); got != w {
			t.Errorf("NextReminders[%d] = %d, want %d", i, got, w)
		}
	}
	if empty, err := client.NextReminders(nowMs, "UTC", 0); err != nil || empty == nil || empty.Len() != 0 {
		t.Fatalf("NextReminders(count=0) = %v, %v; want non-nil empty list", empty, err)
	}
	if _, err := client.NextReminders(nowMs, "Mars/Olympus", 1); err == nil {
		t.Fatal("NextReminders accepted an invalid time zone")
	}

	// DST boundary: Sunday 2026-03-29 in London starts at 00:00 GMT, the next
	// Sunday 2026-04-05 starts at 00:00 BST (23:00 UTC on Apr 4).
	dstSnap := store.Snapshot{
		Version:   store.SnapshotVersion,
		ViewerDID: "did:plc:me",
		Conversations: []store.Conversation{{
			ID: "c-sun", Kind: waffle.KindGroup,
			MemberDIDs: []string{"did:plc:me", "did:plc:peer"},
			Days:       []time.Weekday{time.Sunday},
			Since:      time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC),
		}},
	}
	dstRaw, err := json.Marshal(dstSnap)
	if err != nil {
		t.Fatal(err)
	}
	dstClient, err := OpenWaffleClient(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := dstClient.ImportSnapshot(dstRaw); err != nil {
		t.Fatal(err)
	}
	before := time.Date(2026, time.March, 28, 12, 0, 0, 0, time.UTC).UnixMilli()
	dstList, err := dstClient.NextReminders(before, "Europe/London", 2)
	if err != nil {
		t.Fatalf("NextReminders DST: %v", err)
	}
	if dstList.Len() != 2 ||
		dstList.Get(0) != time.Date(2026, time.March, 29, 0, 0, 0, 0, time.UTC).UnixMilli() ||
		dstList.Get(1) != time.Date(2026, time.April, 4, 23, 0, 0, 0, time.UTC).UnixMilli() {
		t.Fatalf("NextReminders DST = [%d, %d]", dstList.Get(0), dstList.Get(1))
	}
}

func TestMarkSeenAndSyncAndPushReadState(t *testing.T) {
	env := newRemoteMediaEnv(t, time.Hour, nil)
	v1 := syncTestVideoRecord(t, "2026-12-17T11:00:00Z")
	v2 := syncTestVideoRecord(t, "2026-12-17T12:00:00Z")
	env.f.addRecord(env.conv, env.peer, waffle.CollectionVideo, "vid1", v1)
	env.f.addRecord(env.conv, env.peer, waffle.CollectionVideo, "vid2", v2)
	if err := env.client.Sync(); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	id1 := waffle.VideoID(env.conv, env.peer, "vid1")
	id2 := waffle.VideoID(env.conv, env.peer, "vid2")
	if env.client.Waffle(id1) == nil || env.client.Waffle(id2) == nil {
		t.Fatal("Sync did not cache the seeded videos")
	}

	// With no locally seen videos there is nothing to push.
	if err := env.client.PushReadState(env.conv); err != nil {
		t.Fatalf("PushReadState with no seen videos: %v", err)
	}
	personal := waffle.PersonalSpaceURI(env.viewer)
	if recs := env.f.recordsCopy(personal, env.viewer, waffle.CollectionReadState); len(recs) != 0 {
		t.Fatalf("readState written without seen videos: %+v", recs)
	}

	// MarkSeenAndSync marks locally and pushes the latest seen time.
	if err := env.client.MarkSeenAndSync(listOf(id1)); err != nil {
		t.Fatalf("MarkSeenAndSync: %v", err)
	}
	if !env.client.Waffle(id1).Seen {
		t.Fatal("MarkSeenAndSync did not mark the video locally")
	}
	recs := env.f.recordsCopy(personal, env.viewer, waffle.CollectionReadState)
	if len(recs) != 1 || recs[0].RKey != "bm1" {
		t.Fatalf("readState records = %+v", recs)
	}
	var rs waffle.ReadStateRecord
	if err := json.Unmarshal(recs[0].Value, &rs); err != nil {
		t.Fatal(err)
	}
	want1 := time.Date(2026, time.December, 17, 11, 0, 0, 0, time.UTC).Format(time.RFC3339Nano)
	if rs.Type != waffle.CollectionReadState || rs.LastSeenAt != want1 {
		t.Fatalf("readState after MarkSeenAndSync = %+v, want lastSeenAt %s", rs, want1)
	}

	// Local MarkSeen followed by PushReadState advances the cursor.
	if err := env.client.MarkSeen(listOf(id2)); err != nil {
		t.Fatalf("MarkSeen: %v", err)
	}
	if err := env.client.PushReadState(env.conv); err != nil {
		t.Fatalf("PushReadState: %v", err)
	}
	recs = env.f.recordsCopy(personal, env.viewer, waffle.CollectionReadState)
	if len(recs) != 1 {
		t.Fatalf("readState records after push = %+v", recs)
	}
	if err := json.Unmarshal(recs[0].Value, &rs); err != nil {
		t.Fatal(err)
	}
	want2 := time.Date(2026, time.December, 17, 12, 0, 0, 0, time.UTC).Format(time.RFC3339Nano)
	if rs.LastSeenAt != want2 {
		t.Fatalf("readState after PushReadState = %+v, want lastSeenAt %s", rs, want2)
	}
}

func cidOf(t *testing.T, s string) string {
	t.Helper()
	cid, err := blob.CIDForRaw(bytes.NewReader([]byte(s)))
	if err != nil {
		t.Fatalf("blob.CIDForRaw: %v", err)
	}
	return cid
}

func listOf(ids ...string) *StringList {
	list := NewStringList()
	for _, id := range ids {
		list.Add(id)
	}
	return list
}

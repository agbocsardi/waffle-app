package mobile

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"tangled.org/agbocsardi.com/sippy/core/atproto/spaces"
	"tangled.org/agbocsardi.com/sippy/core/groupkeys"
	"tangled.org/agbocsardi.com/sippy/core/waffle"
)

func TestMobileGroupDiscoveryAbsentAndMismatchedHostZeroAtgrpCalls(t *testing.T) {
	for _, configureMismatched := range []bool{false, true} {
		name := "absent-host"
		if configureMismatched {
			name = "mismatched-host"
		}
		t.Run(name, func(t *testing.T) {
			f, srv := newSyncTestPDS(t)
			alice := f.registerDID("alice")
			bob := f.registerDID("bob")
			conv := "at://" + alice + "/space/" + waffle.SpaceType + "/3k7xplain0001"
			f.personalURI = waffle.PersonalSpaceURI(bob)
			f.personalReady = false
			f.mu.Lock()
			f.members[conv] = []spaces.Member{{DID: bob, Read: true, Write: true}}
			// Plain PDS rejects org.atgrp.internal.getGroup with 400 InvalidToken.
			f.getGroupStatus = http.StatusBadRequest
			f.getGroupErrorName = "InvalidToken"
			f.mu.Unlock()

			now := mobileTestNow
			aliceKP, err := groupkeys.GenerateKeyPair(now)
			if err != nil {
				t.Fatal(err)
			}
			f.addRecord(conv, alice, waffle.CollectionMemberKey, "self", waffle.MemberKeyRecord{
				Type: waffle.CollectionMemberKey,
				Keys: []waffle.PublicKeyEntry{{
					KeyID: aliceKP.KeyID, Algorithm: aliceKP.Algorithm, PublicKey: aliceKP.PublicKey(),
					CreatedAt: now.Format(time.RFC3339Nano),
				}},
			})

			var foreignCalls int
			foreignHost := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				foreignCalls++
				http.Error(w, `{"error":"UnexpectedCall"}`, http.StatusInternalServerError)
			}))
			t.Cleanup(foreignHost.Close)

			cacheDir := t.TempDir()
			session := round3Session(bob, srv.URL, "tok:"+bob, time.Hour)
			client := newRound3WaffleClient(t, srv, session, newPlatformSigner(t), nil, cacheDir)
			defer client.Close()
			if configureMismatched {
				if err := client.SetGroupHost(foreignHost.URL); err != nil {
					t.Fatalf("SetGroupHost: %v", err)
				}
			}

			accepted, err := client.Accept(conv)
			if err != nil {
				t.Fatalf("Accept: %v", err)
			}
			if accepted.ID != conv {
				t.Fatalf("accepted ID = %q, want %q", accepted.ID, conv)
			}
			if err := client.Sync(); err != nil {
				t.Fatalf("Sync: %v", err)
			}

			installUploadHTTPClient(t, srv)
			mgr, err := NewUploadManager(session, newPlatformSigner(t), t.TempDir(), nil)
			if err != nil {
				t.Fatalf("NewUploadManager: %v", err)
			}
			mgr.coord.now = mobileTestClock
			defer mgr.Close()
			if configureMismatched {
				if err := mgr.SetGroupHost(foreignHost.URL); err != nil {
					t.Fatalf("UploadManager SetGroupHost: %v", err)
				}
			}
			if _, err := mgr.PrepareSend(conv, writeUploadStaging(t, []byte("init"), [][]byte{[]byte("seg0")}, []int64{6000}), 0, 0, nil); err != nil {
				t.Fatalf("PrepareSend: %v", err)
			}

			// Exercise Leave retry cache reconciliation with zero org.atgrp calls.
			if err := os.RemoveAll(cacheDir); err != nil {
				t.Fatal(err)
			}
			if err := client.Leave(conv); err == nil {
				t.Fatal("Leave succeeded despite missing cacheDir")
			}
			if err := os.MkdirAll(cacheDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := client.Leave(conv); err != nil {
				t.Fatalf("Leave retry: %v", err)
			}

			f.mu.Lock()
			pdsCalls := f.getGroupCalls
			f.mu.Unlock()
			if pdsCalls != 0 || foreignCalls != 0 {
				t.Fatalf("org.atgrp calls pds=%d foreign=%d, want 0/0", pdsCalls, foreignCalls)
			}
		})
	}
}

func TestMobileGroupDiscoveryMatchingHostPropagatesAuthAndUpstreamFailures(t *testing.T) {
	for _, tc := range []struct {
		name        string
		status      int
		errName     string
		wantReauth  bool
		wantUnavail bool
	}{
		{name: "400-InvalidToken", status: http.StatusBadRequest, errName: "InvalidToken"},
		{name: "401-Unauthorized", status: http.StatusUnauthorized, errName: "InvalidToken", wantReauth: true},
		{name: "503-ServiceUnavailable", status: http.StatusServiceUnavailable, errName: "ServiceUnavailable", wantUnavail: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, srv := newSyncTestPDS(t)
			alice := f.registerDID("alice")
			bob := f.registerDID("viewer")
			conv := "at://" + alice + "/space/" + waffle.SpaceType + "/3k7xgrpfail01"
			f.personalURI = waffle.PersonalSpaceURI(bob)
			f.personalReady = false
			f.mu.Lock()
			f.members[conv] = []spaces.Member{{DID: bob, Read: true, Write: true}}
			f.getGroupStatus = tc.status
			f.getGroupErrorName = tc.errName
			f.mu.Unlock()

			cacheDir := t.TempDir()
			client := newRound3WaffleClient(t, srv, round3Session(bob, srv.URL, "tok:"+bob, time.Hour), newPlatformSigner(t), nil, cacheDir)
			defer client.Close()
			if err := client.SetGroupHost(srv.URL); err != nil {
				t.Fatalf("SetGroupHost: %v", err)
			}

			_, err := client.Accept(conv)
			if err == nil {
				t.Fatalf("Accept status=%d (%s) succeeded, want error propagation", tc.status, tc.errName)
			}
			if !IsGroupHostRequired(err) {
				t.Fatalf("Accept err = %v, want IsGroupHostRequired", err)
			}
			var xerr *spaces.XRPCError
			if !errors.As(err, &xerr) || xerr.Status != tc.status || xerr.Name != tc.errName {
				t.Fatalf("xrpc error = %+v (err=%v), want status=%d name=%q", xerr, err, tc.status, tc.errName)
			}
			if tc.wantReauth && !IsReauthRequired(err) {
				t.Fatalf("Accept 401 err = %v, want IsReauthRequired", err)
			}
			if tc.wantUnavail && !errors.Is(err, spaces.ErrUnavailable) {
				t.Fatalf("Accept 503 err = %v, want spaces.ErrUnavailable", err)
			}
			if client.Conversations().Len() != 0 {
				t.Fatalf("failed Accept polluted cache: %d conversations", client.Conversations().Len())
			}
		})
	}
}

//go:build snowglobe

package atbackend

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"waffle-app/internal/atproto/httpsig"
	"waffle-app/internal/atproto/spaces"
	"waffle-app/internal/storage"
)

// e2eAccount is one signed-in live account.
type e2eAccount struct {
	DID    string `json:"did"`
	Handle string `json:"handle"`
}

// e2eConversation is the create-conversation response the group flow asserts on.
type e2eConversation struct {
	ID       string `json:"id"`
	SpaceURI string `json:"space_uri"`
}

// e2eVideo is one entry of the video list.
type e2eVideo struct {
	ID     string `json:"id"`
	Status string `json:"status"`
}

// loginE2E signs one client in and returns the resulting account.
func loginE2E(t *testing.T, c *http.Client, baseURL, pds, identifier, password string) e2eAccount {
	t.Helper()

	resp, body := doJSON(t, c, http.MethodPost, baseURL+"/api/atproto/login", map[string]string{
		"pds_url": pds, "identifier": identifier, "password": password,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login %s status = %d body=%s", identifier, resp.StatusCode, string(body))
	}
	var acct e2eAccount
	if err := json.Unmarshal(body, &acct); err != nil {
		t.Fatalf("decode login for %s: %v", identifier, err)
	}
	return acct
}

// inviteAndAcceptE2E has the owner invite handle and the invitee accept,
// requiring both to succeed.
func inviteAndAcceptE2E(t *testing.T, owner, invitee *http.Client, baseURL, convID, handle string) {
	t.Helper()

	resp, body := doJSON(t, owner, http.MethodPost, baseURL+"/api/conversations/"+convID+"/invites", map[string]string{
		"handle": handle,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("invite %s status = %d body=%s", handle, resp.StatusCode, string(body))
	}
	resp, body = doJSON(t, invitee, http.MethodPost, baseURL+"/api/invites/"+convID+"/accept", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("accept status = %d body=%s", resp.StatusCode, string(body))
	}
}

// uploadE2E posts the MP4 fixture to a conversation and returns the status.
func uploadE2E(t *testing.T, c *http.Client, baseURL, convID, fixturePath string) int {
	t.Helper()

	fixture, err := os.ReadFile(fixturePath)
	if err != nil {
		t.Fatalf("read MP4 fixture %s: %v", fixturePath, err)
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if err := mw.WriteField("conversation_id", convID); err != nil {
		t.Fatalf("write conversation_id: %v", err)
	}
	fw, err := mw.CreateFormFile("file", "bob.mp4")
	if err != nil {
		t.Fatalf("CreateFormFile: %v", err)
	}
	if _, err := fw.Write(fixture); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	mw.Close()

	req, err := http.NewRequest(http.MethodPost, baseURL+"/api/upload", &buf)
	if err != nil {
		t.Fatalf("new upload request: %v", err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("upload status = %d body=%s", resp.StatusCode, string(body))
	}
	return resp.StatusCode
}

// listVideosE2E lists a conversation's videos, requiring a complete (not
// partial) feed, and returns the items.
func listVideosE2E(t *testing.T, c *http.Client, baseURL, convID string) []e2eVideo {
	t.Helper()

	resp, body := doJSON(t, c, http.MethodGet, baseURL+"/api/videos?conversation_id="+url.QueryEscape(convID), nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list videos status = %d body=%s", resp.StatusCode, string(body))
	}
	if got := resp.Header.Get("X-Waffle-Partial"); got != "" {
		t.Fatalf("list videos marked partial (%q) body=%s", got, string(body))
	}
	var items []e2eVideo
	if err := json.Unmarshal(body, &items); err != nil {
		t.Fatalf("decode video list: %v", err)
	}
	return items
}

// waitForReadyVideo polls a conversation's feed until a published video shows
// up and returns its ID.
func waitForReadyVideo(t *testing.T, c *http.Client, baseURL, convID string) string {
	t.Helper()

	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		for _, item := range listVideosE2E(t, c, baseURL, convID) {
			if item.Status == "error" {
				t.Fatal("upload job failed")
			}
			if item.Status == "ready" {
				return item.ID
			}
		}
		time.Sleep(300 * time.Millisecond)
	}
	t.Fatal("timed out waiting for uploaded video to become ready")
	return ""
}

// streamE2E reads the first bytes of a video through a Range request.
func streamE2E(t *testing.T, c *http.Client, baseURL, videoID string) {
	t.Helper()

	req, err := http.NewRequest(http.MethodGet, baseURL+"/api/videos/"+videoID+"/stream", nil)
	if err != nil {
		t.Fatalf("new stream request: %v", err)
	}
	req.Header.Set("Range", "bytes=0-63")
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	streamBytes, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent {
		t.Fatalf("stream status = %d, want 206", resp.StatusCode)
	}
	if len(streamBytes) != 64 {
		t.Fatalf("stream len = %d, want 64", len(streamBytes))
	}
	if got := resp.Header.Get("Cache-Control"); got != "private, no-cache" {
		t.Fatalf("Cache-Control = %q, want private, no-cache", got)
	}
}

// spaceCredentialE2E exchanges a space credential at the host for one account,
// proving whether that account still holds the space grant.
func spaceCredentialE2E(t *testing.T, srv *Server, sp *spaces.Client, did, spaceURI string) error {
	t.Helper()

	acct, err := srv.Accounts.Account(context.Background(), did)
	if err != nil {
		t.Fatalf("load account %s: %v", did, err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate signing key: %v", err)
	}
	signer, err := httpsig.NewSigner(key)
	if err != nil {
		t.Fatalf("httpsig.NewSigner: %v", err)
	}
	_, err = sp.GetSpaceCredential(context.Background(), acct, spaceURI, signer)
	return err
}

// removeMemberE2E deletes one membership and returns the status.
func removeMemberE2E(t *testing.T, c *http.Client, baseURL, convID, did string) int {
	t.Helper()

	resp, body := doJSON(t, c, http.MethodDelete,
		baseURL+"/api/conversations/"+convID+"/members/"+url.PathEscape(did), nil)
	// The endpoint answers 204 No Content; a 200 is equally a success.
	if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusOK {
		t.Fatalf("remove %s status = %d body=%s", did, resp.StatusCode, string(body))
	}
	return resp.StatusCode
}

// TestSnowglobeGroupConversation runs the full group-backed conversation flow
// against a live Snowglobe group host: a group-owned space, joined members, a
// published video, and revocation proven by a fresh host credential exchange.
func TestSnowglobeGroupConversation(t *testing.T) {
	groupHost := strings.TrimSpace(os.Getenv("WAFFLE_SNOWGLOBE_GROUP_HOST"))
	if groupHost == "" {
		t.Skip("WAFFLE_SNOWGLOBE_GROUP_HOST not set; skipping live Snowglobe group E2E test")
	}

	proxyURL := requireE2EEnv(t, "WAFFLE_SNOWGLOBE_PROXY")
	caFile := requireE2EEnv(t, "WAFFLE_SNOWGLOBE_CA")
	plcURL := strings.TrimSpace(os.Getenv("WAFFLE_PLC_URL"))
	if plcURL == "" {
		plcURL = e2ePLC
	}
	aliceID := requireE2EEnv(t, "WAFFLE_SNOWGLOBE_ALICE_IDENTIFIER")
	alicePW := requireE2EEnv(t, "WAFFLE_SNOWGLOBE_ALICE_PASSWORD")
	bobID := requireE2EEnv(t, "WAFFLE_SNOWGLOBE_BOB_IDENTIFIER")
	bobPW := requireE2EEnv(t, "WAFFLE_SNOWGLOBE_BOB_PASSWORD")
	charlieID := requireE2EEnv(t, "WAFFLE_SNOWGLOBE_CHARLIE_IDENTIFIER")
	charliePW := requireE2EEnv(t, "WAFFLE_SNOWGLOBE_CHARLIE_PASSWORD")

	fixturePath := filepath.Join("..", "..", "fixtures", "out", "bob.mp4")
	if _, err := os.Stat(fixturePath); err != nil {
		t.Fatalf("MP4 fixture %s: %v", fixturePath, err)
	}

	secretKey := make([]byte, 32)
	if _, err := rand.Read(secretKey); err != nil {
		t.Fatalf("rand key: %v", err)
	}

	dbPath := filepath.Join(t.TempDir(), "waffle-group-e2e.db")
	cacheDir := filepath.Join(t.TempDir(), "blobcache")
	tmpDir := filepath.Join(t.TempDir(), "uploads")
	if err := os.MkdirAll(tmpDir, 0o700); err != nil {
		t.Fatalf("mkdir tmpDir: %v", err)
	}

	db, err := storage.New(dbPath)
	if err != nil {
		t.Fatalf("storage.New: %v", err)
	}
	t.Cleanup(func() { db.Close() })

	ts, srv, sp := buildE2EServer(t, db, e2eServerOptions{
		proxyURL:  proxyURL,
		caFile:    caFile,
		plcURL:    plcURL,
		secretKey: secretKey,
		cacheDir:  cacheDir,
		tmpDir:    tmpDir,
		groupHost: groupHost,
	})
	t.Cleanup(srv.Queue.Stop)
	t.Cleanup(ts.Close)

	aliceClient := newCookieClient(t)
	bobClient := newCookieClient(t)
	charlieClient := newCookieClient(t)

	// 1. Alice (pds-a) and Bob/Charlie (pds-b) sign in.
	alice := loginE2E(t, aliceClient, ts.URL, e2ePDSA, aliceID, alicePW)
	bob := loginE2E(t, bobClient, ts.URL, e2ePDSB, bobID, bobPW)
	charlie := loginE2E(t, charlieClient, ts.URL, e2ePDSB, charlieID, charliePW)

	// 2. Alice creates a conversation backed by a group-owned space.
	resp, body := doJSON(t, aliceClient, http.MethodPost, ts.URL+"/api/conversations", map[string]string{
		"title": "Snowglobe Group Waffle",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create conversation status = %d body=%s", resp.StatusCode, string(body))
	}
	var conv e2eConversation
	if err := json.Unmarshal(body, &conv); err != nil {
		t.Fatalf("decode conversation: %v", err)
	}
	if conv.ID == "" || conv.SpaceURI == "" {
		t.Fatalf("incomplete conversation response: %+v", conv)
	}
	stored, err := db.GetATPConversation(conv.ID)
	if err != nil {
		t.Fatalf("GetATPConversation: %v", err)
	}
	if stored.GroupDID == "" {
		t.Fatalf("conversation %s has no group_did; the group host was not used", conv.ID)
	}
	if !strings.HasPrefix(stored.SpaceURI, "at:space/"+stored.GroupDID+"/") {
		t.Fatalf("space_uri = %q, want the group-owned at:space URI for %s", stored.SpaceURI, stored.GroupDID)
	}
	t.Cleanup(func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		acct, err := srv.Accounts.Account(cleanCtx, alice.DID)
		if err == nil {
			_ = srv.Groups.DeleteSpace(cleanCtx, acct, stored.GroupDID, stored.SpaceURI)
		}
	})

	// 3. Alice invites Bob by handle and Bob accepts.
	inviteAndAcceptE2E(t, aliceClient, bobClient, ts.URL, conv.ID, bob.Handle)

	// 4. Bob uploads the fixture and waits for the job to publish it.
	uploadE2E(t, bobClient, ts.URL, conv.ID, fixturePath)
	videoID := waitForReadyVideo(t, bobClient, ts.URL, conv.ID)
	if videoID == "" {
		t.Fatal("no published video id")
	}

	// 5. Bob sees a complete feed and can stream his own video.
	listVideosE2E(t, bobClient, ts.URL, conv.ID)
	streamE2E(t, bobClient, ts.URL, videoID)

	// 6. Alice sees a complete feed, the video and its poster.
	listVideosE2E(t, aliceClient, ts.URL, conv.ID)
	streamE2E(t, aliceClient, ts.URL, videoID)
	posterResp, err := aliceClient.Get(ts.URL + "/api/videos/" + videoID + "/poster")
	if err != nil {
		t.Fatalf("alice poster: %v", err)
	}
	posterBytes, _ := io.ReadAll(posterResp.Body)
	posterResp.Body.Close()
	if posterResp.StatusCode != http.StatusOK || !strings.HasPrefix(posterResp.Header.Get("Content-Type"), "image/jpeg") || len(posterBytes) == 0 {
		t.Fatalf("poster status=%d ct=%q len=%d", posterResp.StatusCode, posterResp.Header.Get("Content-Type"), len(posterBytes))
	}

	// 7. Charlie joins and then leaves on his own credentials; the host must
	// refuse a fresh space credential for him afterwards.
	inviteAndAcceptE2E(t, aliceClient, charlieClient, ts.URL, conv.ID, charlie.Handle)
	removeMemberE2E(t, charlieClient, ts.URL, conv.ID, charlie.DID)
	if err := spaceCredentialE2E(t, srv, sp, charlie.DID, stored.SpaceURI); !errors.Is(err, spaces.ErrForbidden) {
		t.Fatalf("host-side GetSpaceCredential for self-left charlie = %v, want ErrForbidden", err)
	}
	// 8. Alice removes Bob; his feed is forbidden and the host refuses him too.
	removeMemberE2E(t, aliceClient, ts.URL, conv.ID, bob.DID)
	bobListResp, bobListBody := doJSON(t, bobClient, http.MethodGet,
		ts.URL+"/api/videos?conversation_id="+url.QueryEscape(conv.ID), nil)
	if bobListResp.StatusCode != http.StatusForbidden {
		t.Fatalf("removed bob list = %d body=%s, want 403", bobListResp.StatusCode, string(bobListBody))
	}
	if err := spaceCredentialE2E(t, srv, sp, bob.DID, stored.SpaceURI); !errors.Is(err, spaces.ErrForbidden) {
		t.Fatalf("host-side GetSpaceCredential for removed bob = %v, want ErrForbidden", err)
	}
}

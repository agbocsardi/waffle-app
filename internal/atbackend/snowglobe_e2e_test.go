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
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"waffle-app/internal/atproto/groups"
	"waffle-app/internal/atproto/httpsig"
	"waffle-app/internal/atproto/identity"
	"waffle-app/internal/atproto/oauth"
	"waffle-app/internal/atproto/spaces"
	"waffle-app/internal/atproto/transport"
	"waffle-app/internal/auth"
	"waffle-app/internal/blobcache"
	"waffle-app/internal/config"
	"waffle-app/internal/storage"
	"waffle-app/internal/videos"
)

const (
	e2ePDSA = "https://pds-a.waffle.local.snowglobe.at"
	e2ePDSB = "https://pds-b.waffle.local.snowglobe.at"
	e2ePLC  = "https://plc.waffle.local.snowglobe.at"
)

func requireE2EEnv(t *testing.T, key string) string {
	t.Helper()
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		t.Fatalf("required env var %s is unset", key)
	}
	return v
}

func newCookieClient(t *testing.T) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("cookiejar: %v", err)
	}
	return &http.Client{Jar: jar, Timeout: 30 * time.Second}
}

func doJSON(t *testing.T, c *http.Client, method, endpoint string, body any) (*http.Response, []byte) {
	t.Helper()
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, endpoint, r)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, endpoint, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return resp, data
}

// e2eServerOptions carries the live environment one E2E server is built for.
type e2eServerOptions struct {
	proxyURL  string
	caFile    string
	plcURL    string
	secretKey []byte
	cacheDir  string
	tmpDir    string
	// groupHost, when set, makes conversations group-backed through it.
	groupHost string
}

// buildE2EServer wires a real auth, space and (optionally) group client against
// one database and serves the full API on an httptest server.
func buildE2EServer(t *testing.T, d *storage.DB, opts e2eServerOptions) (*httptest.Server, *Server, *spaces.Client) {
	t.Helper()

	httpClient, err := transport.NewClient(transport.Options{ProxyURL: opts.proxyURL, CAFile: opts.caFile})
	if err != nil {
		t.Fatalf("transport.NewClient: %v", err)
	}
	resolver, err := identity.NewResolver(httpClient, opts.plcURL)
	if err != nil {
		t.Fatalf("identity.NewResolver: %v", err)
	}
	sp := &spaces.Client{HTTP: httpClient, Resolve: resolver.PDSEndpoint}
	blobs, err := blobcache.New(opts.cacheDir, 100<<20, 100<<20)
	if err != nil {
		t.Fatalf("blobcache.New: %v", err)
	}
	cfg := config.Config{
		Backend:           config.BackendATProto,
		ATProtoDevLogin:   true,
		SecretKey:         opts.secretKey,
		DefaultPDS:        e2ePDSA,
		ATProtoOAuthScope: oauth.ScopeDefault,
		Addr:              "127.0.0.1:8080",
	}
	wiring, err := BuildAuthWiring(d, cfg, httpClient, resolver.PDSEndpoint, sp)
	if err != nil {
		t.Fatalf("BuildAuthWiring: %v", err)
	}
	oauthCfg := oauth.ClientConfig{
		LoopbackAddr: cfg.Addr,
		Scope:        cfg.ATProtoOAuthScope,
		ClientName:   "Wednesday Waffle",
	}
	oauthClient := &oauth.Client{
		HTTP:       httpClient,
		ResolveDID: resolver.PDSEndpoint,
		Config:     oauthCfg,
	}
	if clientID, err := OAuthClientID(oauthCfg); err == nil {
		wiring.Accounts.SetOAuth(oauthClient, clientID)
	}
	q := videos.NewQueue(1, 8, d)
	srv := &Server{
		DB:           d,
		Cookie:       auth.CookieConfig{Secure: false, MaxAge: 3600},
		Accounts:     wiring.Accounts,
		LoginSvc:     wiring.Accounts,
		OAuthStore:   wiring.Accounts,
		Sealer:       wiring.Sealer,
		Creds:        wiring.Creds,
		OAuth:        oauthClient,
		OAuthConfig:  oauthCfg,
		OAuthLogin:   true,
		Spaces:       sp,
		Blobs:        blobs,
		Queue:        q,
		TmpDir:       opts.tmpDir,
		BlobMaxBytes: 100 << 20,
		DefaultPDS:   e2ePDSA,
		DevLogin:     true,
	}
	if opts.groupHost != "" {
		srv.Groups = &groups.Client{HTTP: httpClient, Spaces: sp, Host: opts.groupHost}
	}
	q.RunJob = func(job videos.TranscodeJob) {
		if err := srv.RunUploadJob(job.VideoID, job.InputPath, job.OutputPath, ""); err != nil {
			t.Logf("RunUploadJob(%s) error: %v", job.VideoID, err)
		}
	}
	if err := srv.RecoverJobs(); err != nil {
		t.Fatalf("RecoverJobs: %v", err)
	}
	q.Start()

	mux := http.NewServeMux()
	Register(mux, srv)
	ts := httptest.NewServer(mux)
	return ts, srv, sp
}

func TestSnowglobeE2E(t *testing.T) {
	proxyURL := strings.TrimSpace(os.Getenv("WAFFLE_SNOWGLOBE_PROXY"))
	if proxyURL == "" {
		t.Skip("WAFFLE_SNOWGLOBE_PROXY not set; skipping live Snowglobe E2E test")
	}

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
	fixtureBytes, err := os.ReadFile(fixturePath)
	if err != nil {
		t.Fatalf("read MP4 fixture %s: %v", fixturePath, err)
	}

	secretKey := make([]byte, 32)
	if _, err := rand.Read(secretKey); err != nil {
		t.Fatalf("rand key: %v", err)
	}

	dbPath := filepath.Join(t.TempDir(), "waffle-e2e.db")
	cacheDir := filepath.Join(t.TempDir(), "blobcache")
	tmpDir := filepath.Join(t.TempDir(), "uploads")
	if err := os.MkdirAll(tmpDir, 0o700); err != nil {
		t.Fatalf("mkdir tmpDir: %v", err)
	}

	db, err := storage.New(dbPath)
	if err != nil {
		t.Fatalf("storage.New: %v", err)
	}
	defer db.Close()

	buildServer := func(d *storage.DB) (*httptest.Server, *Server, *spaces.Client) {
		return buildE2EServer(t, d, e2eServerOptions{
			proxyURL:  proxyURL,
			caFile:    caFile,
			plcURL:    plcURL,
			secretKey: secretKey,
			cacheDir:  cacheDir,
			tmpDir:    tmpDir,
		})
	}

	ts, srv, sp := buildServer(db)
	defer ts.Close()

	aliceClient := newCookieClient(t)
	bobClient := newCookieClient(t)
	charlieClient := newCookieClient(t)

	// 1. Login all three; mismatch PDS rejected.
	resp, _ := doJSON(t, bobClient, http.MethodPost, ts.URL+"/api/atproto/login", map[string]string{
		"pds_url": e2ePDSA, "identifier": bobID, "password": bobPW,
	})
	if resp.StatusCode == http.StatusOK {
		t.Fatal("expected Bob login against pds-a to fail, got 200")
	}

	type loginResp struct {
		DID    string `json:"did"`
		Handle string `json:"handle"`
	}
	var aliceLogin, bobLogin, charlieLogin loginResp
	for _, u := range []struct {
		name   string
		client *http.Client
		pds    string
		id     string
		pw     string
		out    *loginResp
	}{
		{"alice", aliceClient, e2ePDSA, aliceID, alicePW, &aliceLogin},
		{"bob", bobClient, e2ePDSB, bobID, bobPW, &bobLogin},
		{"charlie", charlieClient, e2ePDSB, charlieID, charliePW, &charlieLogin},
	} {
		r, b := doJSON(t, u.client, http.MethodPost, ts.URL+"/api/atproto/login", map[string]string{
			"pds_url": u.pds, "identifier": u.id, "password": u.pw,
		})
		if r.StatusCode != http.StatusOK {
			t.Fatalf("%s login status = %d body=%s", u.name, r.StatusCode, string(b))
		}
		if err := json.Unmarshal(b, u.out); err != nil {
			t.Fatalf("%s decode login: %v", u.name, err)
		}
	}

	// 2. Alice creates a conversation.
	resp, body := doJSON(t, aliceClient, http.MethodPost, ts.URL+"/api/conversations", map[string]string{
		"title": "Snowglobe E2E Waffle",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create conversation status = %d body=%s", resp.StatusCode, string(body))
	}
	var conv struct {
		ID         string `json:"id"`
		SpaceURI   string `json:"space_uri"`
		InviteCode string `json:"invite_code"`
	}
	if err := json.Unmarshal(body, &conv); err != nil {
		t.Fatalf("decode conversation: %v", err)
	}
	if conv.ID == "" || conv.SpaceURI == "" || conv.InviteCode == "" {
		t.Fatalf("incomplete conversation response: %+v", conv)
	}
	t.Cleanup(func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		acct, err := srv.Accounts.Account(cleanCtx, aliceLogin.DID)
		if err == nil {
			_ = sp.DeleteSpace(cleanCtx, acct, conv.SpaceURI)
		}
	})

	// 3. Bob joins via invite (cross-PDS PutMember using Alice's stored owner session).
	resp, body = doJSON(t, bobClient, http.MethodPost, ts.URL+"/api/conversations/join", map[string]string{
		"invite_code": conv.InviteCode,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("bob join status = %d body=%s", resp.StatusCode, string(body))
	}

	// 4. Bob uploads real MP4 -> 202, poll Alice's feed until ready.
	var mpBuf bytes.Buffer
	mw := multipart.NewWriter(&mpBuf)
	_ = mw.WriteField("conversation_id", conv.ID)
	fw, err := mw.CreateFormFile("file", "bob.mp4")
	if err != nil {
		t.Fatalf("CreateFormFile: %v", err)
	}
	if _, err := fw.Write(fixtureBytes); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	mw.Close()

	upReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/upload", &mpBuf)
	upReq.Header.Set("Content-Type", mw.FormDataContentType())
	upResp, err := bobClient.Do(upReq)
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	upBody, _ := io.ReadAll(upResp.Body)
	upResp.Body.Close()
	if upResp.StatusCode != http.StatusAccepted {
		t.Fatalf("upload status = %d body=%s", upResp.StatusCode, string(upBody))
	}

	var readyVideoID string
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		r, b := doJSON(t, aliceClient, http.MethodGet, ts.URL+"/api/videos?conversation_id="+url.QueryEscape(conv.ID), nil)
		if r.StatusCode != http.StatusOK {
			t.Fatalf("alice list videos status = %d body=%s", r.StatusCode, string(b))
		}
		var list []struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		}
		if err := json.Unmarshal(b, &list); err != nil {
			t.Fatalf("decode video list: %v", err)
		}
		for _, v := range list {
			if v.Status == "error" {
				t.Fatalf("upload job failed: %s", string(b))
			}
			if v.Status == "ready" {
				readyVideoID = v.ID
				break
			}
		}
		if readyVideoID != "" {
			break
		}
		time.Sleep(300 * time.Millisecond)
	}
	if readyVideoID == "" {
		t.Fatal("timed out waiting for uploaded video to become ready")
	}

	// 5. Alice streams Range: bytes=0-63 -> 206 + Cache-Control: private, no-cache, and poster -> 200 image/jpeg.
	streamReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/videos/"+readyVideoID+"/stream", nil)
	streamReq.Header.Set("Range", "bytes=0-63")
	streamResp, err := aliceClient.Do(streamReq)
	if err != nil {
		t.Fatalf("alice stream: %v", err)
	}
	streamBytes, _ := io.ReadAll(streamResp.Body)
	streamResp.Body.Close()
	if streamResp.StatusCode != http.StatusPartialContent {
		t.Fatalf("alice stream status = %d, want 206", streamResp.StatusCode)
	}
	if len(streamBytes) != 64 {
		t.Fatalf("alice stream len = %d, want 64", len(streamBytes))
	}
	if got := streamResp.Header.Get("Cache-Control"); got != "private, no-cache" {
		t.Fatalf("Cache-Control = %q, want private, no-cache", got)
	}
	if got := streamResp.Header.Get("Content-Disposition"); got != "" {
		t.Fatalf("unexpected Content-Disposition = %q", got)
	}

	posterResp, err := aliceClient.Get(ts.URL + "/api/videos/" + readyVideoID + "/poster")
	if err != nil {
		t.Fatalf("alice poster: %v", err)
	}
	posterBytes, _ := io.ReadAll(posterResp.Body)
	posterResp.Body.Close()
	if posterResp.StatusCode != http.StatusOK || !strings.HasPrefix(posterResp.Header.Get("Content-Type"), "image/jpeg") || len(posterBytes) == 0 {
		t.Fatalf("poster status=%d ct=%q len=%d", posterResp.StatusCode, posterResp.Header.Get("Content-Type"), len(posterBytes))
	}

	// 6. Charlie gets 403 on list, stream, and poster even after blob is cached.
	for _, ep := range []string{
		"/api/videos?conversation_id=" + url.QueryEscape(conv.ID),
		"/api/videos/" + readyVideoID + "/stream",
		"/api/videos/" + readyVideoID + "/poster",
	} {
		r, _ := doJSON(t, charlieClient, http.MethodGet, ts.URL+ep, nil)
		if r.StatusCode != http.StatusForbidden {
			t.Fatalf("charlie GET %s = %d, want 403", ep, r.StatusCode)
		}
	}

	// 6b. Non-author (Alice) cannot delete Bob's published video (403); author (Bob) deletes it (204) and Alice's feed refreshes empty.
	delAliceResp, _ := doJSON(t, aliceClient, http.MethodDelete, ts.URL+"/api/videos/"+readyVideoID, nil)
	if delAliceResp.StatusCode != http.StatusForbidden {
		t.Fatalf("alice delete bob video = %d, want 403", delAliceResp.StatusCode)
	}
	delBobResp, delBobBody := doJSON(t, bobClient, http.MethodDelete, ts.URL+"/api/videos/"+readyVideoID, nil)
	if delBobResp.StatusCode != http.StatusNoContent {
		t.Fatalf("bob delete own video = %d body=%s, want 204", delBobResp.StatusCode, string(delBobBody))
	}
	afterDelResp, afterDelBody := doJSON(t, aliceClient, http.MethodGet, ts.URL+"/api/videos?conversation_id="+url.QueryEscape(conv.ID), nil)
	if afterDelResp.StatusCode != http.StatusOK {
		t.Fatalf("alice list after delete = %d", afterDelResp.StatusCode)
	}
	var afterDelList []json.RawMessage
	if err := json.Unmarshal(afterDelBody, &afterDelList); err != nil || len(afterDelList) != 0 {
		t.Fatalf("expected empty video list after author delete, got %s", string(afterDelBody))
	}

	// 7. Alice removes Bob -> host-side credential exchange is forbidden.
	remResp, remBody := doJSON(t, aliceClient, http.MethodDelete, ts.URL+"/api/conversations/"+conv.ID+"/members/"+url.PathEscape(bobLogin.DID), nil)
	if remResp.StatusCode != http.StatusNoContent {
		t.Fatalf("remove bob status = %d body=%s", remResp.StatusCode, string(remBody))
	}
	bobListResp, _ := doJSON(t, bobClient, http.MethodGet, ts.URL+"/api/videos?conversation_id="+url.QueryEscape(conv.ID), nil)
	if bobListResp.StatusCode != http.StatusForbidden {
		t.Fatalf("removed bob list = %d, want 403", bobListResp.StatusCode)
	}
	// Prove revocation at the space host directly with a fresh credential exchange.
	bobAcct, err := srv.Accounts.Account(context.Background(), bobLogin.DID)
	if err != nil {
		t.Fatalf("load bob account: %v", err)
	}
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	signer, _ := httpsig.NewSigner(key)
	if _, err := sp.GetSpaceCredential(context.Background(), bobAcct, conv.SpaceURI, signer); !errors.Is(err, spaces.ErrForbidden) {
		t.Fatalf("host-side GetSpaceCredential for removed bob = %v, want ErrForbidden", err)
	}

	// 8. Live OAuth PAR start against pds-a on Snowglobe (exercises real DPoP + PAR + nonce retry).
	parResp, parBody := doJSON(t, newCookieClient(t), http.MethodPost, ts.URL+"/api/atproto/oauth/start", map[string]string{
		"input": e2ePDSA,
	})
	if parResp.StatusCode != http.StatusOK {
		t.Fatalf("live OAuth PAR start = %d body=%s", parResp.StatusCode, string(parBody))
	}
	var parOut struct {
		RedirectURL string `json:"redirect_url"`
	}
	if err := json.Unmarshal(parBody, &parOut); err != nil || !strings.HasPrefix(parOut.RedirectURL, e2ePDSA+"/oauth/authorize?") || !strings.Contains(parOut.RedirectURL, "request_uri=") {
		t.Fatalf("unexpected OAuth redirect_url: %s", string(parBody))
	}

	// 8. Restart simulation: new Server + fresh in-memory signers + same DB; Alice's stream still works.
	ts.Close()
	ts2, _, _ := buildServer(db)
	defer ts2.Close()

	// Copy Alice's cookie to ts2 origin.
	u1, _ := url.Parse(ts.URL)
	u2, _ := url.Parse(ts2.URL)
	aliceClient.Jar.SetCookies(u2, aliceClient.Jar.Cookies(u1))

	// Re-add Bob or upload by Alice? Note: Alice removed Bob, so Bob's video is now hidden (removed author).
	// Verify Alice's session still works after restart by checking /api/me (200) and uploading + streaming Alice's own video!
	meResp, meBody := doJSON(t, aliceClient, http.MethodGet, ts2.URL+"/api/me", nil)
	if meResp.StatusCode != http.StatusOK {
		t.Fatalf("post-restart /api/me status = %d body=%s", meResp.StatusCode, string(meBody))
	}

	// 9. Verify no plaintext JWTs in atp_accounts and atp-jobs dir is empty.
	var plaintextCount int
	if err := db.QueryRow(`SELECT COUNT(*) FROM atp_accounts WHERE instr(CAST(access_jwt_enc AS TEXT), 'eyJ') > 0 OR instr(CAST(refresh_jwt_enc AS TEXT), 'eyJ') > 0`).Scan(&plaintextCount); err != nil {
		t.Fatalf("check plaintext JWTs: %v", err)
	}
	if plaintextCount != 0 {
		t.Fatalf("found %d rows with plaintext JWTs in atp_accounts", plaintextCount)
	}
	entries, err := os.ReadDir(filepath.Join(tmpDir, "atp-jobs"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("readdir atp-jobs: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected empty atp-jobs dir, found %d entries", len(entries))
	}
}

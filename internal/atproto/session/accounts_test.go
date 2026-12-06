package session

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"waffle-app/internal/atproto/dpop"
	"waffle-app/internal/atproto/oauth"
	"waffle-app/internal/storage"
)

// testJWTClaims builds an unsigned JWT whose payload carries exp and a unique
// id, so two issued tokens are never byte-identical.
func testJWTClaims(exp time.Time, id string) string {
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
	payload := base64.RawURLEncoding.EncodeToString([]byte(
		`{"exp":` + strconv.FormatInt(exp.Unix(), 10) + `,"jti":"` + id + `"}`))
	return header + "." + payload + ".c2ln"
}

// fakePDS is a TLS stand-in for a PDS session server.
type fakePDS struct {
	srv *httptest.Server
	hc  *http.Client

	mu           sync.Mutex
	createCalls  int
	refreshCalls int
	lastPassword string
	lastRefresh  string
	seq          int

	createStatus   int
	createErrName  string
	refreshStatus  int
	refreshErrName string
	refreshDelay   time.Duration
	refreshDID     string

	did          string
	handle       string
	accessExpiry time.Time
}

func newFakePDS(t *testing.T, did string, accessExpiry time.Time) *fakePDS {
	t.Helper()
	f := &fakePDS{did: did, handle: "alice.test", accessExpiry: accessExpiry}
	f.srv = httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	f.hc = f.srv.Client()
	return f
}

func (f *fakePDS) resolve(ctx context.Context, did string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if did != f.did {
		return "", fmt.Errorf("fake pds: unknown DID %q", did)
	}
	return f.srv.URL, nil
}

func (f *fakePDS) calls() (int, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.createCalls, f.refreshCalls
}

func (f *fakePDS) serve(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/xrpc/com.atproto.server.createSession":
		var body struct {
			Identifier string `json:"identifier"`
			Password   string `json:"password"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)

		f.mu.Lock()
		f.createCalls++
		f.lastPassword = body.Password
		f.seq++
		status, name, did, handle := f.createStatus, f.createErrName, f.did, f.handle
		access := testJWTClaims(f.accessExpiry, fmt.Sprintf("access-%d", f.seq))
		refresh := testJWTClaims(f.accessExpiry.Add(24*time.Hour), fmt.Sprintf("refresh-%d", f.seq))
		f.mu.Unlock()

		if status != 0 {
			writeJSONForTest(w, status, map[string]string{"error": name})
			return
		}
		writeJSONForTest(w, http.StatusOK, map[string]string{
			"did": did, "handle": handle, "accessJwt": access, "refreshJwt": refresh,
		})

	case "/xrpc/com.atproto.server.refreshSession":
		f.mu.Lock()
		f.refreshCalls++
		f.lastRefresh = strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		f.seq++
		status, name, did, handle := f.refreshStatus, f.refreshErrName, f.did, f.handle
		delay, refreshDID := f.refreshDelay, f.refreshDID
		access := testJWTClaims(f.accessExpiry, fmt.Sprintf("access-%d", f.seq))
		refresh := testJWTClaims(f.accessExpiry.Add(24*time.Hour), fmt.Sprintf("refresh-%d", f.seq))
		f.mu.Unlock()

		if delay > 0 {
			time.Sleep(delay)
		}
		if status != 0 {
			writeJSONForTest(w, status, map[string]string{"error": name})
			return
		}
		if refreshDID != "" {
			did = refreshDID
		}
		writeJSONForTest(w, http.StatusOK, map[string]string{
			"did": did, "handle": handle, "accessJwt": access, "refreshJwt": refresh,
		})

	default:
		http.NotFound(w, r)
	}
}

func openTestDB(t *testing.T) *storage.DB {
	t.Helper()
	f, err := os.CreateTemp("", "waffle_session_test_*.db")
	if err != nil {
		t.Fatalf("create temp file: %v", err)
	}
	f.Close()
	t.Cleanup(func() { os.Remove(f.Name()) })

	db, err := storage.New(f.Name())
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func newTestAccounts(t *testing.T, db *storage.DB, hc *http.Client, resolve func(context.Context, string) (string, error), allowed ...string) *PasswordAccounts {
	t.Helper()
	return NewPasswordAccounts(db, testSealer(t), hc, resolve, allowed)
}

func mustLogin(t *testing.T, accounts *PasswordAccounts, origin string) (string, string) {
	t.Helper()
	did, handle, err := accounts.Login(context.Background(), origin, "alice.test", "hunter2")
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	return did, handle
}

func TestLoginStoresSealedTokens(t *testing.T) {
	expiry := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	pds := newFakePDS(t, "did:plc:alice", expiry)
	db := openTestDB(t)
	accounts := newTestAccounts(t, db, pds.hc, pds.resolve, pds.srv.URL)

	did, handle := mustLogin(t, accounts, pds.srv.URL)
	if did != "did:plc:alice" || handle != "alice.test" {
		t.Fatalf("Login = %q, %q", did, handle)
	}

	row, err := db.GetATPAccount(did)
	if err != nil {
		t.Fatalf("GetATPAccount: %v", err)
	}
	if row.PDSURL != pds.srv.URL || row.Handle != "alice.test" {
		t.Fatalf("row = %+v", row)
	}
	if len(row.AccessJWTEnc) == 0 || len(row.RefreshJWTEnc) == 0 {
		t.Fatalf("tokens were not stored: %+v", row)
	}
	if bytes.Contains(row.AccessJWTEnc, []byte("access-")) || bytes.Contains(row.RefreshJWTEnc, []byte("refresh-")) {
		t.Fatal("stored tokens are not sealed")
	}

	account, err := accounts.Account(context.Background(), did)
	if err != nil {
		t.Fatalf("Account: %v", err)
	}
	if account.DID != did || account.PDS != pds.srv.URL {
		t.Fatalf("account = %+v", account)
	}
	if _, ok := jwtExpiry(account.AccessJWT); !ok {
		t.Fatalf("access token is not a JWT: %q", account.AccessJWT)
	}

	creates, refreshes := pds.calls()
	if creates != 1 || refreshes != 0 {
		t.Fatalf("pds calls = %d creates, %d refreshes", creates, refreshes)
	}
}

func TestLoginSendsPasswordOnlyToAllowlistedPDS(t *testing.T) {
	pds := newFakePDS(t, "did:plc:alice", time.Now().Add(time.Hour))
	db := openTestDB(t)
	accounts := newTestAccounts(t, db, pds.hc, pds.resolve, "https://pds-somewhere-else.example.com")

	did, _, err := accounts.Login(context.Background(), pds.srv.URL, "alice.test", "hunter2")
	if !errors.Is(err, ErrPDSNotAllowed) {
		t.Fatalf("err = %v, want ErrPDSNotAllowed", err)
	}
	if did != "" {
		t.Fatalf("Login returned DID %q on rejection", did)
	}
	if strings.Contains(err.Error(), "hunter2") {
		t.Fatalf("error leaks the password: %v", err)
	}
	if creates, _ := pds.calls(); creates != 0 {
		t.Fatalf("password was sent to a non-allowlisted PDS (%d createSession calls)", creates)
	}
	if _, err := db.GetATPAccount("did:plc:alice"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("account stored despite rejection: %v", err)
	}
}

func TestLoginWithoutAllowlistFailsClosed(t *testing.T) {
	pds := newFakePDS(t, "did:plc:alice", time.Now().Add(time.Hour))
	db := openTestDB(t)
	accounts := newTestAccounts(t, db, pds.hc, pds.resolve)

	if _, _, err := accounts.Login(context.Background(), pds.srv.URL, "alice.test", "hunter2"); !errors.Is(err, ErrPDSNotAllowed) {
		t.Fatalf("err = %v, want ErrPDSNotAllowed", err)
	}
	if creates, _ := pds.calls(); creates != 0 {
		t.Fatalf("password was sent with an empty allowlist (%d calls)", creates)
	}
}

func TestLoginRejectsPDSMismatch(t *testing.T) {
	pds := newFakePDS(t, "did:plc:alice", time.Now().Add(time.Hour))
	db := openTestDB(t)
	resolve := func(ctx context.Context, did string) (string, error) {
		return "https://pds-b.example.com", nil
	}
	accounts := newTestAccounts(t, db, pds.hc, resolve, pds.srv.URL)

	_, _, err := accounts.Login(context.Background(), pds.srv.URL, "alice.test", "hunter2")
	if !errors.Is(err, ErrPDSMismatch) {
		t.Fatalf("err = %v, want ErrPDSMismatch", err)
	}
	if _, err := db.GetATPAccount("did:plc:alice"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("tokens stored despite a PDS mismatch: %v", err)
	}
}

func TestLoginRejectsUnknownDID(t *testing.T) {
	pds := newFakePDS(t, "did:plc:alice", time.Now().Add(time.Hour))
	db := openTestDB(t)
	resolve := func(ctx context.Context, did string) (string, error) {
		return "", errors.New("not found")
	}
	accounts := newTestAccounts(t, db, pds.hc, resolve, pds.srv.URL)

	if _, _, err := accounts.Login(context.Background(), pds.srv.URL, "alice.test", "hunter2"); err == nil {
		t.Fatal("Login accepted an account whose DID does not resolve")
	}
	if _, err := db.GetATPAccount("did:plc:alice"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("tokens stored despite an unresolvable DID: %v", err)
	}
}

func TestLoginWithoutResolverFailsClosed(t *testing.T) {
	pds := newFakePDS(t, "did:plc:alice", time.Now().Add(time.Hour))
	db := openTestDB(t)
	accounts := newTestAccounts(t, db, pds.hc, nil, pds.srv.URL)

	if _, _, err := accounts.Login(context.Background(), pds.srv.URL, "alice.test", "hunter2"); err == nil {
		t.Fatal("Login without a DID resolver: want error")
	}
	if creates, _ := pds.calls(); creates != 0 {
		t.Fatalf("password was sent without a DID resolver (%d calls)", creates)
	}
}

func TestLoginRejectsWrongPassword(t *testing.T) {
	pds := newFakePDS(t, "did:plc:alice", time.Now().Add(time.Hour))
	pds.createStatus = http.StatusUnauthorized
	pds.createErrName = "AuthenticationRequired"
	db := openTestDB(t)
	accounts := newTestAccounts(t, db, pds.hc, pds.resolve, pds.srv.URL)

	_, _, err := accounts.Login(context.Background(), pds.srv.URL, "alice.test", "wrong")
	if !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("err = %v, want ErrInvalidCredentials", err)
	}
	if _, err := db.GetATPAccount("did:plc:alice"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("account stored after a rejected password: %v", err)
	}
}

func TestLoginFallsBackToDIDForMissingHandle(t *testing.T) {
	pds := newFakePDS(t, "did:plc:alice", time.Now().Add(time.Hour))
	pds.handle = ""
	db := openTestDB(t)
	accounts := newTestAccounts(t, db, pds.hc, pds.resolve, pds.srv.URL)

	_, handle := mustLogin(t, accounts, pds.srv.URL)
	if handle != "did:plc:alice" {
		t.Fatalf("handle = %q, want the DID", handle)
	}
}

func TestAccountWithoutStoredAccount(t *testing.T) {
	pds := newFakePDS(t, "did:plc:alice", time.Now().Add(time.Hour))
	db := openTestDB(t)
	accounts := newTestAccounts(t, db, pds.hc, pds.resolve, pds.srv.URL)

	if _, err := accounts.Account(context.Background(), "did:plc:nobody"); !errors.Is(err, ErrReauthRequired) {
		t.Fatalf("err = %v, want ErrReauthRequired", err)
	}
}

func TestAccountWithClearedTokens(t *testing.T) {
	pds := newFakePDS(t, "did:plc:alice", time.Now().Add(time.Hour))
	db := openTestDB(t)
	accounts := newTestAccounts(t, db, pds.hc, pds.resolve, pds.srv.URL)
	did, _ := mustLogin(t, accounts, pds.srv.URL)

	if err := db.ClearATPAccountTokens(did); err != nil {
		t.Fatalf("ClearATPAccountTokens: %v", err)
	}
	if _, err := accounts.Account(context.Background(), did); !errors.Is(err, ErrReauthRequired) {
		t.Fatalf("err = %v, want ErrReauthRequired", err)
	}
	if refreshes := func() int { _, r := pds.calls(); return r }(); refreshes != 0 {
		t.Fatalf("refresh attempted with cleared tokens (%d calls)", refreshes)
	}
}

func TestAccountRefreshesExpiringAccessToken(t *testing.T) {
	// Inside the 5 minute refresh window, so every read refreshes.
	pds := newFakePDS(t, "did:plc:alice", time.Now().Add(time.Minute))
	db := openTestDB(t)
	accounts := newTestAccounts(t, db, pds.hc, pds.resolve, pds.srv.URL)
	did, _ := mustLogin(t, accounts, pds.srv.URL)

	_, beforeAccess, _, err := accounts.openTokens(mustRow(t, db, did))
	if err != nil {
		t.Fatalf("openTokens: %v", err)
	}

	account, err := accounts.Account(context.Background(), did)
	if err != nil {
		t.Fatalf("Account: %v", err)
	}
	if _, refreshes := pds.calls(); refreshes != 1 {
		t.Fatalf("refreshes = %d, want 1", refreshes)
	}
	if account.AccessJWT == beforeAccess {
		t.Fatal("Account returned the stale access token")
	}

	_, afterAccess, _, err := accounts.openTokens(mustRow(t, db, did))
	if err != nil {
		t.Fatalf("openTokens: %v", err)
	}
	if afterAccess != account.AccessJWT {
		t.Fatal("refreshed tokens were not stored")
	}
}

func TestAccountKeepsFreshAccessToken(t *testing.T) {
	pds := newFakePDS(t, "did:plc:alice", time.Now().Add(time.Hour))
	db := openTestDB(t)
	accounts := newTestAccounts(t, db, pds.hc, pds.resolve, pds.srv.URL)
	did, _ := mustLogin(t, accounts, pds.srv.URL)

	for i := 0; i < 3; i++ {
		if _, err := accounts.Account(context.Background(), did); err != nil {
			t.Fatalf("Account: %v", err)
		}
	}
	if _, refreshes := pds.calls(); refreshes != 0 {
		t.Fatalf("refreshes = %d, want 0", refreshes)
	}
}

func TestForceRefreshRotatesTokens(t *testing.T) {
	pds := newFakePDS(t, "did:plc:alice", time.Now().Add(time.Hour))
	db := openTestDB(t)
	accounts := newTestAccounts(t, db, pds.hc, pds.resolve, pds.srv.URL)
	did, _ := mustLogin(t, accounts, pds.srv.URL)

	stale, err := accounts.Account(context.Background(), did)
	if err != nil {
		t.Fatalf("Account: %v", err)
	}

	fresh, err := accounts.ForceRefresh(context.Background(), did, stale.AccessJWT)
	if err != nil {
		t.Fatalf("ForceRefresh: %v", err)
	}
	if fresh.DID != did || fresh.PDS != pds.srv.URL {
		t.Fatalf("account = %+v", fresh)
	}
	if fresh.AccessJWT == stale.AccessJWT {
		t.Fatal("ForceRefresh did not rotate the access token")
	}
	if _, refreshes := pds.calls(); refreshes != 1 {
		t.Fatalf("refreshes = %d, want 1", refreshes)
	}

	stored, err := accounts.Account(context.Background(), did)
	if err != nil {
		t.Fatalf("Account: %v", err)
	}
	if stored.AccessJWT != fresh.AccessJWT {
		t.Fatal("rotated token was not stored")
	}
}

func TestForceRefreshSkipsWhenAnotherRefreshWon(t *testing.T) {
	pds := newFakePDS(t, "did:plc:alice", time.Now().Add(time.Hour))
	db := openTestDB(t)
	accounts := newTestAccounts(t, db, pds.hc, pds.resolve, pds.srv.URL)
	did, _ := mustLogin(t, accounts, pds.srv.URL)

	stale, err := accounts.Account(context.Background(), did)
	if err != nil {
		t.Fatalf("Account: %v", err)
	}
	first, err := accounts.ForceRefresh(context.Background(), did, stale.AccessJWT)
	if err != nil {
		t.Fatalf("ForceRefresh: %v", err)
	}

	second, err := accounts.ForceRefresh(context.Background(), did, stale.AccessJWT)
	if err != nil {
		t.Fatalf("ForceRefresh: %v", err)
	}
	if second.AccessJWT != first.AccessJWT {
		t.Fatal("second refresh rotated an already fresh account")
	}
	if _, refreshes := pds.calls(); refreshes != 1 {
		t.Fatalf("refreshes = %d, want 1 (dedup failed)", refreshes)
	}
}

func TestForceRefreshSerialisesConcurrentCallers(t *testing.T) {
	pds := newFakePDS(t, "did:plc:alice", time.Now().Add(time.Hour))
	pds.refreshDelay = 30 * time.Millisecond
	db := openTestDB(t)
	accounts := newTestAccounts(t, db, pds.hc, pds.resolve, pds.srv.URL)
	did, _ := mustLogin(t, accounts, pds.srv.URL)

	stale, err := accounts.Account(context.Background(), did)
	if err != nil {
		t.Fatalf("Account: %v", err)
	}

	const callers = 8
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		results []string
	)
	wg.Add(callers)
	for i := 0; i < callers; i++ {
		go func() {
			defer wg.Done()
			account, err := accounts.ForceRefresh(context.Background(), did, stale.AccessJWT)
			if err != nil {
				t.Errorf("ForceRefresh: %v", err)
				return
			}
			mu.Lock()
			results = append(results, account.AccessJWT)
			mu.Unlock()
		}()
	}
	wg.Wait()

	if _, refreshes := pds.calls(); refreshes != 1 {
		t.Fatalf("refreshes = %d, want 1 for concurrent callers", refreshes)
	}
	if len(results) != callers {
		t.Fatalf("got %d results, want %d", len(results), callers)
	}
	for _, token := range results {
		if token != results[0] {
			t.Fatalf("callers saw different tokens: %q vs %q", token, results[0])
		}
	}
}

func TestForceRefreshInvalidatesDefinitiveRejection(t *testing.T) {
	pds := newFakePDS(t, "did:plc:alice", time.Now().Add(time.Hour))
	db := openTestDB(t)
	accounts := newTestAccounts(t, db, pds.hc, pds.resolve, pds.srv.URL)
	did, _ := mustLogin(t, accounts, pds.srv.URL)

	if err := db.CreateATPSession("session-hash", did, time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("CreateATPSession: %v", err)
	}

	pds.mu.Lock()
	pds.refreshStatus = http.StatusUnauthorized
	pds.mu.Unlock()

	stale, err := accounts.Account(context.Background(), did)
	if err != nil {
		t.Fatalf("Account: %v", err)
	}
	if _, err := accounts.ForceRefresh(context.Background(), did, stale.AccessJWT); !errors.Is(err, ErrReauthRequired) {
		t.Fatalf("err = %v, want ErrReauthRequired", err)
	}

	row := mustRow(t, db, did)
	if len(row.AccessJWTEnc) != 0 || len(row.RefreshJWTEnc) != 0 {
		t.Fatalf("stored tokens survived a definitive rejection: %+v", row)
	}
	if _, ok, err := db.GetATPSession("session-hash", time.Now()); err != nil || ok {
		t.Fatalf("browser session survived a definitive rejection (ok=%v, err=%v)", ok, err)
	}
	if _, err := accounts.Account(context.Background(), did); !errors.Is(err, ErrReauthRequired) {
		t.Fatalf("Account err = %v, want ErrReauthRequired", err)
	}
}

func TestForceRefreshExpiredTokenAlsoInvalidates(t *testing.T) {
	pds := newFakePDS(t, "did:plc:alice", time.Now().Add(time.Hour))
	db := openTestDB(t)
	accounts := newTestAccounts(t, db, pds.hc, pds.resolve, pds.srv.URL)
	did, _ := mustLogin(t, accounts, pds.srv.URL)

	if err := db.CreateATPSession("session-hash", did, time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("CreateATPSession: %v", err)
	}
	pds.mu.Lock()
	pds.refreshStatus = http.StatusBadRequest
	pds.refreshErrName = "ExpiredToken"
	pds.mu.Unlock()

	stale, err := accounts.Account(context.Background(), did)
	if err != nil {
		t.Fatalf("Account: %v", err)
	}
	if _, err := accounts.ForceRefresh(context.Background(), did, stale.AccessJWT); !errors.Is(err, ErrReauthRequired) {
		t.Fatalf("err = %v, want ErrReauthRequired", err)
	}
	if _, ok, _ := db.GetATPSession("session-hash", time.Now()); ok {
		t.Fatal("browser session survived an expired refresh token")
	}
}

func TestForceRefreshKeepsTokensOnTransientFailure(t *testing.T) {
	pds := newFakePDS(t, "did:plc:alice", time.Now().Add(time.Hour))
	db := openTestDB(t)
	accounts := newTestAccounts(t, db, pds.hc, pds.resolve, pds.srv.URL)
	did, _ := mustLogin(t, accounts, pds.srv.URL)

	if err := db.CreateATPSession("session-hash", did, time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("CreateATPSession: %v", err)
	}
	before := mustRow(t, db, did)

	pds.mu.Lock()
	pds.refreshStatus = http.StatusInternalServerError
	pds.mu.Unlock()

	stale, err := accounts.Account(context.Background(), did)
	if err != nil {
		t.Fatalf("Account: %v", err)
	}
	_, err = accounts.ForceRefresh(context.Background(), did, stale.AccessJWT)
	if err == nil {
		t.Fatal("ForceRefresh: want error")
	}
	if errors.Is(err, ErrReauthRequired) {
		t.Fatalf("err = %v, a transient failure must not require re-login", err)
	}

	after := mustRow(t, db, did)
	if !bytes.Equal(before.AccessJWTEnc, after.AccessJWTEnc) || !bytes.Equal(before.RefreshJWTEnc, after.RefreshJWTEnc) {
		t.Fatal("tokens changed after a transient refresh failure")
	}
	if _, ok, _ := db.GetATPSession("session-hash", time.Now()); !ok {
		t.Fatal("browser session dropped after a transient refresh failure")
	}
}

func TestForceRefreshRejectsAnotherDID(t *testing.T) {
	pds := newFakePDS(t, "did:plc:alice", time.Now().Add(time.Hour))
	db := openTestDB(t)
	accounts := newTestAccounts(t, db, pds.hc, pds.resolve, pds.srv.URL)
	did, _ := mustLogin(t, accounts, pds.srv.URL)
	before := mustRow(t, db, did)

	pds.mu.Lock()
	pds.refreshDID = "did:plc:mallory"
	pds.mu.Unlock()

	stale, err := accounts.Account(context.Background(), did)
	if err != nil {
		t.Fatalf("Account: %v", err)
	}
	if _, err := accounts.ForceRefresh(context.Background(), did, stale.AccessJWT); err == nil {
		t.Fatal("ForceRefresh accepted a refresh for another account")
	}

	after := mustRow(t, db, did)
	if !bytes.Equal(before.AccessJWTEnc, after.AccessJWTEnc) {
		t.Fatal("tokens were replaced by another account's refresh response")
	}
}

func TestAccountRefusesRowWithRewrittenPDS(t *testing.T) {
	pds := newFakePDS(t, "did:plc:alice", time.Now().Add(time.Hour))
	db := openTestDB(t)
	accounts := newTestAccounts(t, db, pds.hc, pds.resolve, pds.srv.URL)
	did, _ := mustLogin(t, accounts, pds.srv.URL)

	// A token sealed for one PDS must not travel to another: rewriting pds_url
	// makes the associated data differ, so the token no longer opens.
	if _, err := db.Exec(`UPDATE atp_accounts SET pds_url = ? WHERE did = ?`, "https://pds-evil.example.com", did); err != nil {
		t.Fatalf("rewrite pds_url: %v", err)
	}
	if _, err := accounts.Account(context.Background(), did); err == nil {
		t.Fatal("Account unsealed a token whose PDS was rewritten")
	}
}

func TestForceRefreshWithoutStoredAccount(t *testing.T) {
	pds := newFakePDS(t, "did:plc:alice", time.Now().Add(time.Hour))
	db := openTestDB(t)
	accounts := newTestAccounts(t, db, pds.hc, pds.resolve, pds.srv.URL)

	if _, err := accounts.ForceRefresh(context.Background(), "did:plc:nobody", "stale"); !errors.Is(err, ErrReauthRequired) {
		t.Fatalf("err = %v, want ErrReauthRequired", err)
	}
	if _, refreshes := pds.calls(); refreshes != 0 {
		t.Fatalf("refreshes = %d, want 0", refreshes)
	}
}

func TestKeyedMutexReleasesUnusedEntries(t *testing.T) {
	var locks keyedMutex
	unlock := locks.lock("did:plc:alice")
	locks.mu.Lock()
	if len(locks.locks) != 1 {
		locks.mu.Unlock()
		t.Fatalf("locks = %d, want 1", len(locks.locks))
	}
	locks.mu.Unlock()
	unlock()

	locks.mu.Lock()
	defer locks.mu.Unlock()
	if len(locks.locks) != 0 {
		t.Fatalf("locks map kept %d entries after unlock", len(locks.locks))
	}
}

func mustRow(t *testing.T, db *storage.DB, did string) *storage.ATPAccountRow {
	t.Helper()
	row, err := db.GetATPAccount(did)
	if err != nil {
		t.Fatalf("GetATPAccount(%q): %v", did, err)
	}
	return row
}

const (
	oauthTestIssuer = "https://auth.example.com"
	oauthTestPDS    = "https://pds.example.com"
)

// fakeOAuthRefresher is an OAuthRefresher whose outcome the test controls.
type fakeOAuthRefresher struct {
	mu sync.Mutex

	calls      int
	lastDID    string
	lastIssuer string
	lastClient string
	lastGrant  string
	lastNonce  string
	lastKey    *ecdsa.PrivateKey

	// tokens is returned on success; its DPoPKey is replaced with the key the
	// caller passed, matching a real refresh.
	tokens oauth.TokenSet
	err    error
	delay  time.Duration

	// onRefresh runs inside the call, for observing lock interactions.
	onRefresh func()
}

func (f *fakeOAuthRefresher) Refresh(_ context.Context, did, issuer, clientID, refreshToken string, dpopKey *ecdsa.PrivateKey, dpopNonce string) (oauth.TokenSet, error) {
	f.mu.Lock()
	f.calls++
	f.lastDID, f.lastIssuer, f.lastClient = did, issuer, clientID
	f.lastGrant, f.lastNonce, f.lastKey = refreshToken, dpopNonce, dpopKey
	tokens, err, delay, hook := f.tokens, f.err, f.delay, f.onRefresh
	f.mu.Unlock()

	if delay > 0 {
		time.Sleep(delay)
	}
	if hook != nil {
		hook()
	}
	if err != nil {
		return oauth.TokenSet{}, err
	}
	tokens.DPoPKey = dpopKey
	return tokens, nil
}

func (f *fakeOAuthRefresher) snapshot() (int, string, string, string, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls, f.lastDID, f.lastIssuer, f.lastClient, f.lastNonce
}

// oauthGrant builds a token set for did with a fresh DPoP key.
func oauthGrant(t *testing.T, did, issuer, pds string, expires time.Time, seq int) oauth.TokenSet {
	t.Helper()
	key, err := dpop.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	return oauth.TokenSet{
		DID:          did,
		PDSURL:       pds,
		Issuer:       issuer,
		Scope:        oauth.ScopeDefault,
		AccessToken:  fmt.Sprintf("oauth-access-%d", seq),
		RefreshToken: fmt.Sprintf("oauth-refresh-%d", seq),
		ExpiresAt:    expires,
		DPoPKey:      key,
		DPoPNonce:    fmt.Sprintf("nonce-%d", seq),
	}
}

func newOAuthAccounts(t *testing.T) (*PasswordAccounts, *fakeOAuthRefresher) {
	t.Helper()
	db := openTestDB(t)
	accounts := newTestAccounts(t, db, &http.Client{}, nil)
	refresher := &fakeOAuthRefresher{}
	accounts.SetOAuth(refresher, "https://waffle.example.com/oauth/client-metadata.json")
	return accounts, refresher
}

func TestStoreOAuthGrantStoresSealedDPoPSession(t *testing.T) {
	accounts, _ := newOAuthAccounts(t)
	expiry := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	grant := oauthGrant(t, "did:plc:alice", oauthTestIssuer, oauthTestPDS, expiry, 1)

	if err := accounts.StoreOAuthGrant("did:plc:alice", "alice.test", grant); err != nil {
		t.Fatalf("StoreOAuthGrant: %v", err)
	}

	row := mustRow(t, accounts.db, "did:plc:alice")
	if row.AuthKind != authKindOAuth {
		t.Fatalf("auth kind = %q, want %q", row.AuthKind, authKindOAuth)
	}
	if row.OAuthIssuer != oauthTestIssuer || row.Handle != "alice.test" || row.PDSURL != oauthTestPDS {
		t.Fatalf("row = %+v", row)
	}
	if !row.AccessExpiresAt.Equal(expiry) {
		t.Fatalf("access expiry = %v, want %v", row.AccessExpiresAt, expiry)
	}
	if len(row.DPoPKeyEnc) == 0 {
		t.Fatal("dpop key was not stored")
	}
	for name, blob := range map[string][]byte{
		"access": row.AccessJWTEnc, "refresh": row.RefreshJWTEnc, "dpop": row.DPoPKeyEnc,
	} {
		if bytes.Contains(blob, []byte("oauth-")) {
			t.Fatalf("%s secret is stored in the clear", name)
		}
	}

	account, err := accounts.Account(context.Background(), "did:plc:alice")
	if err != nil {
		t.Fatalf("Account: %v", err)
	}
	if account.AccessJWT != grant.AccessToken || account.PDS != oauthTestPDS {
		t.Fatalf("account = %+v", account)
	}
	if account.DPoP == nil {
		t.Fatal("oauth account has no DPoP prover")
	}
	if got := account.DPoP.Nonce(oauthTestIssuer); got != grant.DPoPNonce {
		t.Fatalf("prover nonce = %q, want %q", got, grant.DPoPNonce)
	}

	// The cached prover is reused rather than rebuilt.
	if accounts.nonceFor("did:plc:alice", oauthTestIssuer) != grant.DPoPNonce {
		t.Fatal("grant nonce was not cached for refresh")
	}
}

func TestStoreOAuthGrantRejectsMismatchedDID(t *testing.T) {
	accounts, _ := newOAuthAccounts(t)
	grant := oauthGrant(t, "did:plc:mallory", oauthTestIssuer, oauthTestPDS, time.Now().Add(time.Hour), 1)

	if err := accounts.StoreOAuthGrant("did:plc:alice", "alice.test", grant); err == nil {
		t.Fatal("StoreOAuthGrant accepted a grant for another DID")
	}
	if _, err := accounts.db.GetATPAccount("did:plc:alice"); err == nil {
		t.Fatal("rejected grant was stored")
	}
}

func TestStoreOAuthGrantReplacesPasswordSession(t *testing.T) {
	pds := newFakePDS(t, "did:plc:alice", time.Now().Add(time.Hour))
	db := openTestDB(t)
	accounts := newTestAccounts(t, db, pds.hc, pds.resolve, pds.srv.URL)

	did, handle := mustLogin(t, accounts, pds.srv.URL)
	before := mustRow(t, db, did)
	if before.AuthKind != authKindPassword {
		t.Fatalf("auth kind after password login = %q", before.AuthKind)
	}

	grant := oauthGrant(t, did, oauthTestIssuer, oauthTestPDS, time.Now().Add(time.Hour), 1)
	if err := accounts.StoreOAuthGrant(did, handle, grant); err != nil {
		t.Fatalf("StoreOAuthGrant: %v", err)
	}

	after := mustRow(t, db, did)
	if after.AuthKind != authKindOAuth || after.OAuthIssuer != oauthTestIssuer {
		t.Fatalf("row was not replaced by the oauth grant: %+v", after)
	}

	account, err := accounts.Account(context.Background(), did)
	if err != nil {
		t.Fatalf("Account: %v", err)
	}
	if account.DPoP == nil || account.AccessJWT != grant.AccessToken {
		t.Fatalf("account is not the oauth session: %+v", account)
	}
	if _, refreshes := pds.calls(); refreshes != 0 {
		t.Fatalf("password refresh ran for an oauth account (%d calls)", refreshes)
	}
}

func TestAccountRefreshesExpiringOAuthToken(t *testing.T) {
	accounts, refresher := newOAuthAccounts(t)
	// Inside the refresh window, so every read refreshes.
	grant := oauthGrant(t, "did:plc:alice", oauthTestIssuer, oauthTestPDS, time.Now().Add(time.Minute), 1)
	if err := accounts.StoreOAuthGrant("did:plc:alice", "alice.test", grant); err != nil {
		t.Fatalf("StoreOAuthGrant: %v", err)
	}
	refresher.tokens = oauthGrant(t, "did:plc:alice", oauthTestIssuer, oauthTestPDS, time.Now().Add(time.Hour), 2)
	rotated := refresher.tokens.AccessToken

	account, err := accounts.Account(context.Background(), "did:plc:alice")
	if err != nil {
		t.Fatalf("Account: %v", err)
	}
	if account.AccessJWT != rotated {
		t.Fatalf("access token = %q, want the rotated one", account.AccessJWT)
	}
	if account.DPoP == nil {
		t.Fatal("refreshed oauth account has no DPoP prover")
	}

	calls, did, issuer, client, nonce := refresher.snapshot()
	if calls != 1 || did != "did:plc:alice" || issuer != oauthTestIssuer {
		t.Fatalf("refresh saw %d calls, %q, %q", calls, did, issuer)
	}
	if client != "https://waffle.example.com/oauth/client-metadata.json" {
		t.Fatalf("client id = %q", client)
	}
	if nonce != grant.DPoPNonce {
		t.Fatalf("nonce = %q, want the stored grant nonce %q", nonce, grant.DPoPNonce)
	}

	row := mustRow(t, accounts.db, "did:plc:alice")
	if row.AuthKind != authKindOAuth || row.OAuthIssuer != oauthTestIssuer || row.Handle != "alice.test" {
		t.Fatalf("row after refresh = %+v", row)
	}
	if !row.AccessExpiresAt.After(time.Now()) {
		t.Fatalf("access expiry was not updated: %v", row.AccessExpiresAt)
	}
	if got := accounts.nonceFor("did:plc:alice", oauthTestIssuer); got != refresher.tokens.DPoPNonce {
		t.Fatalf("cached nonce = %q, want %q", got, refresher.tokens.DPoPNonce)
	}
}

func TestAccountKeepsFreshOAuthToken(t *testing.T) {
	accounts, refresher := newOAuthAccounts(t)
	grant := oauthGrant(t, "did:plc:alice", oauthTestIssuer, oauthTestPDS, time.Now().Add(time.Hour), 1)
	if err := accounts.StoreOAuthGrant("did:plc:alice", "alice.test", grant); err != nil {
		t.Fatalf("StoreOAuthGrant: %v", err)
	}

	for i := 0; i < 3; i++ {
		if _, err := accounts.Account(context.Background(), "did:plc:alice"); err != nil {
			t.Fatalf("Account: %v", err)
		}
	}
	if calls, _, _, _, _ := refresher.snapshot(); calls != 0 {
		t.Fatalf("refreshes = %d, want 0", calls)
	}
}

func TestAccountTreatsOAuthSessionWithoutKeyAsGone(t *testing.T) {
	accounts, _ := newOAuthAccounts(t)
	grant := oauthGrant(t, "did:plc:alice", oauthTestIssuer, oauthTestPDS, time.Now().Add(time.Hour), 1)
	if err := accounts.StoreOAuthGrant("did:plc:alice", "alice.test", grant); err != nil {
		t.Fatalf("StoreOAuthGrant: %v", err)
	}
	if err := accounts.db.ClearATPAccountTokens("did:plc:alice"); err != nil {
		t.Fatalf("ClearATPAccountTokens: %v", err)
	}

	if _, err := accounts.Account(context.Background(), "did:plc:alice"); !errors.Is(err, ErrReauthRequired) {
		t.Fatalf("err = %v, want ErrReauthRequired", err)
	}
}

func TestAccountRefusesOAuthRowWithRewrittenPDS(t *testing.T) {
	accounts, _ := newOAuthAccounts(t)
	grant := oauthGrant(t, "did:plc:alice", oauthTestIssuer, oauthTestPDS, time.Now().Add(time.Hour), 1)
	if err := accounts.StoreOAuthGrant("did:plc:alice", "alice.test", grant); err != nil {
		t.Fatalf("StoreOAuthGrant: %v", err)
	}

	// The sealed secrets are bound to the stored PDS origin, so rewriting it
	// must make them unreadable rather than let them travel.
	if _, err := accounts.db.Exec(`UPDATE atp_accounts SET pds_url = ? WHERE did = ?`, "https://pds-evil.example.com", "did:plc:alice"); err != nil {
		t.Fatalf("rewrite pds_url: %v", err)
	}
	if _, err := accounts.Account(context.Background(), "did:plc:alice"); err == nil {
		t.Fatal("Account unsealed an oauth token whose PDS was rewritten")
	}
}

func TestForceRefreshRotatesOAuthTokens(t *testing.T) {
	accounts, refresher := newOAuthAccounts(t)
	grant := oauthGrant(t, "did:plc:alice", oauthTestIssuer, oauthTestPDS, time.Now().Add(time.Hour), 1)
	if err := accounts.StoreOAuthGrant("did:plc:alice", "alice.test", grant); err != nil {
		t.Fatalf("StoreOAuthGrant: %v", err)
	}

	stale, err := accounts.Account(context.Background(), "did:plc:alice")
	if err != nil {
		t.Fatalf("Account: %v", err)
	}
	refresher.tokens = oauthGrant(t, "did:plc:alice", oauthTestIssuer, oauthTestPDS, time.Now().Add(time.Hour), 2)

	fresh, err := accounts.ForceRefresh(context.Background(), "did:plc:alice", stale.AccessJWT)
	if err != nil {
		t.Fatalf("ForceRefresh: %v", err)
	}
	if fresh.AccessJWT == stale.AccessJWT || fresh.DPoP == nil || fresh.PDS != oauthTestPDS {
		t.Fatalf("account = %+v", fresh)
	}

	// The rejected token was rotated, so a second caller that saw it is served
	// the fresh session without another rotation.
	deduped, err := accounts.ForceRefresh(context.Background(), "did:plc:alice", stale.AccessJWT)
	if err != nil {
		t.Fatalf("ForceRefresh: %v", err)
	}
	if deduped.AccessJWT != fresh.AccessJWT || deduped.DPoP == nil {
		t.Fatalf("deduped account = %+v", deduped)
	}
	if calls, _, _, _, _ := refresher.snapshot(); calls != 1 {
		t.Fatalf("refresh calls = %d, want 1 (dedup failed)", calls)
	}
}

func TestForceRefreshOAuthSerialisesConcurrentCallers(t *testing.T) {
	accounts, refresher := newOAuthAccounts(t)
	grant := oauthGrant(t, "did:plc:alice", oauthTestIssuer, oauthTestPDS, time.Now().Add(time.Hour), 1)
	if err := accounts.StoreOAuthGrant("did:plc:alice", "alice.test", grant); err != nil {
		t.Fatalf("StoreOAuthGrant: %v", err)
	}
	stale, err := accounts.Account(context.Background(), "did:plc:alice")
	if err != nil {
		t.Fatalf("Account: %v", err)
	}
	refresher.tokens = oauthGrant(t, "did:plc:alice", oauthTestIssuer, oauthTestPDS, time.Now().Add(time.Hour), 2)
	refresher.delay = 30 * time.Millisecond

	const callers = 8
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		results []string
	)
	wg.Add(callers)
	for i := 0; i < callers; i++ {
		go func() {
			defer wg.Done()
			account, err := accounts.ForceRefresh(context.Background(), "did:plc:alice", stale.AccessJWT)
			if err != nil {
				t.Errorf("ForceRefresh: %v", err)
				return
			}
			if account.DPoP == nil {
				t.Error("refreshed account lost its DPoP prover")
				return
			}
			mu.Lock()
			results = append(results, account.AccessJWT)
			mu.Unlock()
		}()
	}
	wg.Wait()

	if calls, _, _, _, _ := refresher.snapshot(); calls != 1 {
		t.Fatalf("refresh calls = %d, want 1 for concurrent callers", calls)
	}
	for _, token := range results {
		if token != results[0] {
			t.Fatalf("callers saw different tokens: %q vs %q", token, results[0])
		}
	}
}

func TestForceRefreshOAuthInvalidatesOnDefinitiveRejection(t *testing.T) {
	accounts, refresher := newOAuthAccounts(t)
	grant := oauthGrant(t, "did:plc:alice", oauthTestIssuer, oauthTestPDS, time.Now().Add(time.Hour), 1)
	if err := accounts.StoreOAuthGrant("did:plc:alice", "alice.test", grant); err != nil {
		t.Fatalf("StoreOAuthGrant: %v", err)
	}
	if err := accounts.db.CreateATPSession("session-hash", "did:plc:alice", time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("CreateATPSession: %v", err)
	}
	stale, err := accounts.Account(context.Background(), "did:plc:alice")
	if err != nil {
		t.Fatalf("Account: %v", err)
	}

	refresher.err = fmt.Errorf("oauth: refresh rejected the grant: %w", oauth.ErrReauthRequired)
	if _, err := accounts.ForceRefresh(context.Background(), "did:plc:alice", stale.AccessJWT); !errors.Is(err, ErrReauthRequired) {
		t.Fatalf("err = %v, want ErrReauthRequired", err)
	}

	row := mustRow(t, accounts.db, "did:plc:alice")
	if row.AuthKind != authKindOAuth || row.Handle != "alice.test" {
		t.Fatalf("account row was lost: %+v", row)
	}
	if len(row.AccessJWTEnc) != 0 || len(row.RefreshJWTEnc) != 0 || len(row.DPoPKeyEnc) != 0 {
		t.Fatalf("stored secrets survived a definitive rejection: %+v", row)
	}
	if _, ok, err := accounts.db.GetATPSession("session-hash", time.Now()); err != nil || ok {
		t.Fatalf("browser session survived a definitive rejection (ok=%v, err=%v)", ok, err)
	}
	if accounts.nonceFor("did:plc:alice", oauthTestIssuer) != "" {
		t.Fatal("cached prover survived a definitive rejection")
	}
	if _, err := accounts.Account(context.Background(), "did:plc:alice"); !errors.Is(err, ErrReauthRequired) {
		t.Fatalf("Account err = %v, want ErrReauthRequired", err)
	}
}

func TestForceRefreshOAuthKeepsTokensOnTransientFailure(t *testing.T) {
	accounts, refresher := newOAuthAccounts(t)
	grant := oauthGrant(t, "did:plc:alice", oauthTestIssuer, oauthTestPDS, time.Now().Add(time.Hour), 1)
	if err := accounts.StoreOAuthGrant("did:plc:alice", "alice.test", grant); err != nil {
		t.Fatalf("StoreOAuthGrant: %v", err)
	}
	before := mustRow(t, accounts.db, "did:plc:alice")
	stale, err := accounts.Account(context.Background(), "did:plc:alice")
	if err != nil {
		t.Fatalf("Account: %v", err)
	}

	refresher.err = errors.New("oauth: refresh failed with status 500")
	if _, err := accounts.ForceRefresh(context.Background(), "did:plc:alice", stale.AccessJWT); err == nil {
		t.Fatal("ForceRefresh: want error")
	} else if errors.Is(err, ErrReauthRequired) {
		t.Fatalf("err = %v, a transient failure must not require re-login", err)
	}

	after := mustRow(t, accounts.db, "did:plc:alice")
	if !bytes.Equal(before.AccessJWTEnc, after.AccessJWTEnc) || !bytes.Equal(before.DPoPKeyEnc, after.DPoPKeyEnc) {
		t.Fatal("secrets changed after a transient refresh failure")
	}
	if accounts.nonceFor("did:plc:alice", oauthTestIssuer) != grant.DPoPNonce {
		t.Fatal("cached prover was dropped after a transient refresh failure")
	}
}

func TestForceRefreshOAuthWithoutRefresherFails(t *testing.T) {
	db := openTestDB(t)
	accounts := newTestAccounts(t, db, &http.Client{}, nil)
	grant := oauthGrant(t, "did:plc:alice", oauthTestIssuer, oauthTestPDS, time.Now().Add(time.Hour), 1)
	if err := accounts.StoreOAuthGrant("did:plc:alice", "alice.test", grant); err != nil {
		t.Fatalf("StoreOAuthGrant: %v", err)
	}

	if _, err := accounts.ForceRefresh(context.Background(), "did:plc:alice", grant.AccessToken); err == nil {
		t.Fatal("ForceRefresh without an oauth refresher: want error")
	}
}

func TestForceRefreshRejectsAnotherOAuthDID(t *testing.T) {
	accounts, refresher := newOAuthAccounts(t)
	grant := oauthGrant(t, "did:plc:alice", oauthTestIssuer, oauthTestPDS, time.Now().Add(time.Hour), 1)
	if err := accounts.StoreOAuthGrant("did:plc:alice", "alice.test", grant); err != nil {
		t.Fatalf("StoreOAuthGrant: %v", err)
	}
	before := mustRow(t, accounts.db, "did:plc:alice")
	stale, err := accounts.Account(context.Background(), "did:plc:alice")
	if err != nil {
		t.Fatalf("Account: %v", err)
	}

	refresher.tokens = oauthGrant(t, "did:plc:mallory", oauthTestIssuer, oauthTestPDS, time.Now().Add(time.Hour), 2)
	if _, err := accounts.ForceRefresh(context.Background(), "did:plc:alice", stale.AccessJWT); err == nil {
		t.Fatal("ForceRefresh accepted a refresh for another account")
	}

	after := mustRow(t, accounts.db, "did:plc:alice")
	if !bytes.Equal(before.AccessJWTEnc, after.AccessJWTEnc) {
		t.Fatal("secrets were replaced by another account's refresh response")
	}
}

func TestProverCacheEvictsLeastRecentlyUsed(t *testing.T) {
	accounts, _ := newOAuthAccounts(t)

	accountNow := time.Now()
	accounts.now = func() time.Time { return accountNow }
	for i := 0; i < maxCachedProvers; i++ {
		// Each grant lands a second later, so the first one is the oldest.
		accountNow = accountNow.Add(time.Second)
		did := fmt.Sprintf("did:plc:user%d", i)
		grant := oauthGrant(t, did, oauthTestIssuer, oauthTestPDS, accountNow.Add(time.Hour), 1)
		if err := accounts.StoreOAuthGrant(did, "", grant); err != nil {
			t.Fatalf("StoreOAuthGrant: %v", err)
		}
	}

	accounts.proversMu.Lock()
	full := len(accounts.provers)
	accounts.proversMu.Unlock()
	if full != maxCachedProvers {
		t.Fatalf("cache holds %d provers, want %d", full, maxCachedProvers)
	}

	// One more account pushes out the least recently used entry.
	accountNow = accountNow.Add(time.Second)
	newcomer := oauthGrant(t, "did:plc:newcomer", oauthTestIssuer, oauthTestPDS, accountNow.Add(time.Hour), 1)
	if err := accounts.StoreOAuthGrant("did:plc:newcomer", "", newcomer); err != nil {
		t.Fatalf("StoreOAuthGrant: %v", err)
	}

	accounts.proversMu.Lock()
	defer accounts.proversMu.Unlock()
	if len(accounts.provers) != maxCachedProvers {
		t.Fatalf("cache grew to %d entries", len(accounts.provers))
	}
	if _, ok := accounts.provers["did:plc:user0"]; ok {
		t.Fatal("least recently used prover was not evicted")
	}
	if _, ok := accounts.provers["did:plc:newcomer"]; !ok {
		t.Fatal("new prover was not cached")
	}
}

func TestStoreOAuthGrantSharesThePerDIDLock(t *testing.T) {
	pds := newFakePDS(t, "did:plc:alice", time.Now().Add(time.Hour))
	db := openTestDB(t)
	accounts := newTestAccounts(t, db, pds.hc, pds.resolve, pds.srv.URL)
	accounts.SetOAuth(&fakeOAuthRefresher{}, "https://waffle.example.com/oauth/client-metadata.json")

	const rounds = 10
	grants := make([]oauth.TokenSet, rounds)
	for i := range grants {
		grants[i] = oauthGrant(t, "did:plc:alice", oauthTestIssuer, oauthTestPDS, time.Now().Add(time.Hour), i)
	}

	var wg sync.WaitGroup
	wg.Add(2 * rounds)
	for i := 0; i < rounds; i++ {
		go func() {
			defer wg.Done()
			if _, _, err := accounts.Login(context.Background(), pds.srv.URL, "alice.test", "hunter2"); err != nil {
				t.Errorf("Login: %v", err)
			}
		}()
		go func(i int) {
			defer wg.Done()
			if err := accounts.StoreOAuthGrant("did:plc:alice", "alice.test", grants[i]); err != nil {
				t.Errorf("StoreOAuthGrant: %v", err)
			}
		}(i)
	}
	wg.Wait()

	// However the sign-ins interleaved, the row is one whole session, never a
	// password row with an OAuth key or the other way round.
	row := mustRow(t, db, "did:plc:alice")
	switch row.AuthKind {
	case authKindOAuth:
		if len(row.DPoPKeyEnc) == 0 || row.OAuthIssuer != oauthTestIssuer {
			t.Fatalf("oauth row is incomplete: %+v", row)
		}
	case authKindPassword:
		if len(row.DPoPKeyEnc) != 0 || row.OAuthIssuer != "" {
			t.Fatalf("password row carries oauth fields: %+v", row)
		}
	default:
		t.Fatalf("unexpected auth kind %q", row.AuthKind)
	}

	account, err := accounts.Account(context.Background(), "did:plc:alice")
	if err != nil {
		t.Fatalf("Account: %v", err)
	}
	if account.AccessJWT == "" || account.PDS == "" {
		t.Fatalf("account = %+v", account)
	}
	if (row.AuthKind == authKindOAuth) != (account.DPoP != nil) {
		t.Fatalf("account auth scheme does not match the stored kind: %+v", account)
	}
}

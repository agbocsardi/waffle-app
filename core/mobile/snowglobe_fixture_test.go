//go:build snowglobe

// Test-only fixture for live Snowglobe tests with two accounts on different
// PDSes. It reads credentials from the environment (see
// scripts/snowglobe-fixture-accounts), signs both accounts in through the
// mobile OAuth client, and hands the caller per-account sessions, coordinators
// and WaffleClients. Close revokes both grants and best-effort removes tracked
// spaces and records. The Snowglobe CLI has no account-delete command and the
// fixture has no admin credentials, so deterministic accounts are reused.

package mobile

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"tangled.org/agbocsardi.com/sippy/core/atproto/identity"
	"tangled.org/agbocsardi.com/sippy/core/atproto/oauth"
	"tangled.org/agbocsardi.com/sippy/core/atproto/spaces"
	"tangled.org/agbocsardi.com/sippy/core/atproto/transport"
	"tangled.org/agbocsardi.com/sippy/core/waffle"
)

const (
	snowglobeFixtureLoginTimeout   = 3 * time.Minute
	snowglobeFixtureCleanupTimeout = 45 * time.Second
	snowglobeFixtureLoopbackAddr   = "127.0.0.1:45123"
)

// snowglobeFixtureScope grants the development token the permissions the
// spaces-alpha PDS checks. Its canonical space scope carries the concrete
// account DID and action order the provider returns after resolving "self"
// and normalizing, so the core's granted-scope check sees the exact token.
func snowglobeFixtureScope(did string) string {
	return "atproto transition:generic space:*?authority=" + did +
		"&collection=*&action=read_self&action=read&action=create&action=update&action=delete" +
		"&manage=create&manage=update&manage=delete"
}

// SnowglobeAccount is one signed-in disposable account of a SnowglobeFixture.
type SnowglobeAccount struct {
	Name        string
	Identifier  string
	DID         string
	Session     *Session
	Signer      DPoPSigner
	CacheDir    string
	OAuth       *OAuthClient
	Coordinator *SessionCoordinator
	Client      *WaffleClient
}

// SpacesAccount returns a fresh authenticated spaces.Account for the account,
// refreshing its OAuth session through the shared coordinator when needed.
func (a *SnowglobeAccount) SpacesAccount(ctx context.Context) (spaces.Account, error) {
	if a == nil || a.Coordinator == nil {
		return spaces.Account{}, errors.New("mobile: snowglobe account is not initialized")
	}
	acct, _, err := a.Coordinator.ensureAccount(ctx, nil)
	return acct, err
}

type snowglobeTrackedSpace struct {
	owner *SnowglobeAccount
	space string
}

type snowglobeTrackedRecord struct {
	owner      *SnowglobeAccount
	space      string
	collection string
	rkey       string
}

// SnowglobeFixture is a repeatable two-account setup against the local
// Snowglobe test network: Alice on pds-a and Bob on pds-b, each with a native
// OAuth session, session coordinator and empty WaffleClient cache.
type SnowglobeFixture struct {
	HTTP      *http.Client
	Spaces    *spaces.Client
	PDSA      string
	PDSB      string
	PLCURL    string
	Alice     *SnowglobeAccount
	Bob       *SnowglobeAccount
	t         *testing.T
	resolver  *identity.Resolver
	mu        sync.Mutex
	accounts  []*SnowglobeAccount
	records   []snowglobeTrackedRecord
	spaceList []snowglobeTrackedSpace
	closeOnce sync.Once
}

// NewSnowglobeFixture requires the Snowglobe env vars; without
// WAFFLE_SNOWGLOBE_PROXY it skips the calling test. It installs the dev
// network, signs in Alice on PDSA and Bob on PDSB through the mobile OAuth
// client, and registers Close with t.Cleanup.
func NewSnowglobeFixture(t *testing.T) *SnowglobeFixture {
	t.Helper()

	proxyURL := strings.TrimSpace(os.Getenv("WAFFLE_SNOWGLOBE_PROXY"))
	if proxyURL == "" {
		t.Skip("WAFFLE_SNOWGLOBE_PROXY not set; skipping live Snowglobe fixture")
	}
	caFile := requireSnowglobeEnv(t, "WAFFLE_SNOWGLOBE_CA")
	caPEM, err := os.ReadFile(caFile)
	if err != nil {
		t.Fatalf("read WAFFLE_SNOWGLOBE_CA: %v", err)
	}
	aliceID, alicePassword := snowglobeFixtureCredentials(t, "WAFFLE_SNOWGLOBE_ALICE")
	bobID, bobPassword := snowglobeFixtureCredentials(t, "WAFFLE_SNOWGLOBE_BOB")
	plcURL := snowglobeEnvOr("WAFFLE_PLC_URL", defaultSnowglobePLCURL)
	pdsA := snowglobeEnvOr("WAFFLE_SNOWGLOBE_PDS_A", defaultSnowglobePDSA)
	pdsB := snowglobeEnvOr("WAFFLE_SNOWGLOBE_PDS_B", defaultSnowglobePDSB)
	if pdsA == pdsB {
		t.Fatalf("Snowglobe fixture needs two different PDSes, both are %q", pdsA)
	}

	httpClient, err := transport.NewClient(transport.Options{ProxyURL: proxyURL, CAFile: caFile})
	if err != nil {
		t.Fatalf("transport.NewClient: %v", err)
	}
	resolver, err := identity.NewResolver(httpClient, plcURL)
	if err != nil {
		t.Fatalf("identity.NewResolver: %v", err)
	}

	f := &SnowglobeFixture{
		HTTP: httpClient,
		Spaces: &spaces.Client{
			HTTP:    httpClient,
			Resolve: resolver.PDSEndpoint,
		},
		PDSA:     pdsA,
		PDSB:     pdsB,
		PLCURL:   plcURL,
		t:        t,
		resolver: resolver,
	}
	t.Cleanup(f.Close)

	if err := SetDevNetwork(proxyURL, caPEM, plcURL); err != nil {
		t.Fatalf("SetDevNetwork: %v", err)
	}

	f.Alice = f.signInAccount("alice", "WAFFLE_SNOWGLOBE_ALICE", aliceID, alicePassword, pdsA)
	f.Bob = f.signInAccount("bob", "WAFFLE_SNOWGLOBE_BOB", bobID, bobPassword, pdsB)
	if f.Alice.DID == f.Bob.DID {
		t.Fatalf("Snowglobe fixture accounts on %s and %s resolved to the same DID", pdsA, pdsB)
	}
	return f
}

// newSnowglobeFixtureOAuthClient builds the same mobile OAuthClient entry
// points over a Snowglobe-only loopback public client. Loopback clients let a
// local fixture request the spaces-alpha permission scope without changing the
// production native client metadata.
func newSnowglobeFixtureOAuthClient(scope string) (*OAuthClient, error) {
	config := oauth.ClientConfig{LoopbackAddr: snowglobeFixtureLoopbackAddr, Scope: scope}
	doc, err := config.MetadataDocument()
	if err != nil {
		return nil, err
	}
	var metadata struct {
		ClientID     string   `json:"client_id"`
		RedirectURIs []string `json:"redirect_uris"`
	}
	if err := json.Unmarshal(doc, &metadata); err != nil {
		return nil, err
	}
	if metadata.ClientID == "" || len(metadata.RedirectURIs) == 0 {
		return nil, errors.New("mobile: loopback client metadata is incomplete")
	}
	opts, plcURL := devNetworkConfig()
	httpClient, err := transport.NewClient(opts)
	if err != nil {
		return nil, err
	}
	resolver, err := identity.NewResolver(httpClient, plcURL)
	if err != nil {
		return nil, err
	}
	return &OAuthClient{
		clientID:    metadata.ClientID,
		redirectURI: metadata.RedirectURIs[0],
		oauth: &oauth.Client{
			HTTP:       httpClient,
			ResolveDID: resolver.PDSEndpoint,
			Config:     config,
			LookupTXT:  lookupTXT,
		},
	}, nil
}

// resolveAccountDID resolves an env identifier (handle or DID) to the account
// DID before the OAuth client is built, so the requested space scope names
// this account's concrete authority.
func (f *SnowglobeFixture) resolveAccountDID(identifier string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	client := &oauth.Client{
		HTTP:       f.HTTP,
		ResolveDID: f.resolver.PDSEndpoint,
		Config:     oauth.ClientConfig{LoopbackAddr: snowglobeFixtureLoopbackAddr, Scope: oauth.ScopeDefault},
		LookupTXT:  lookupTXT,
	}
	target, err := client.ResolveInput(ctx, identifier)
	if err != nil {
		return "", err
	}
	if target.ExpectedDID == "" {
		return "", errors.New("mobile: resolved identifier has no DID")
	}
	return target.ExpectedDID, nil
}

func snowglobeFixtureCredentials(t *testing.T, prefix string) (identifier, password string) {
	t.Helper()
	identifier = strings.TrimSpace(os.Getenv(prefix + "_IDENTIFIER"))
	if identifier == "" {
		identifier = strings.TrimSpace(os.Getenv(prefix + "_HANDLE"))
	}
	if identifier == "" {
		t.Fatalf("required env var %s_IDENTIFIER (or %s_HANDLE) is unset (WAFFLE_SNOWGLOBE_PROXY is set, so the live test must not silently skip)", prefix, prefix)
	}
	password = requireSnowglobeEnv(t, prefix+"_PASSWORD")
	return identifier, password
}

func (f *SnowglobeFixture) signInAccount(name, prefix, identifier, password, pdsURL string) *SnowglobeAccount {
	f.t.Helper()

	did, err := f.resolveAccountDID(identifier)
	if err != nil {
		f.t.Fatalf("snowglobe fixture: %s resolve identifier: %v", name, err)
	}
	oauthClient, err := newSnowglobeFixtureOAuthClient(snowglobeFixtureScope(did))
	if err != nil {
		f.t.Fatalf("snowglobe fixture: %s OAuth client: %v", name, err)
	}

	signer := newPlatformSigner(f.t)
	start, err := oauthClient.StartLogin(identifier, signer)
	if err != nil {
		f.t.Fatalf("snowglobe fixture: %s StartLogin: %v", name, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), snowglobeFixtureLoginTimeout)
	defer cancel()
	callback := newSnowglobeLoginForRedirect(f.t, f.HTTP, oauthClient.redirectURI).run(ctx, start.AuthorizeURL, identifier, password)
	session, err := oauthClient.CompleteLogin(callback, start.StoredState, signer)
	if err != nil {
		f.t.Fatalf("snowglobe fixture: %s CompleteLogin: %v", name, err)
	}
	if session.DID == "" || session.AccessToken == "" || session.RefreshToken == "" {
		f.t.Fatalf("snowglobe fixture: %s session is missing DID or tokens", name)
	}
	if session.PDSURL != pdsURL {
		f.t.Fatalf("snowglobe fixture: %s session PDS = %q, want %q", name, session.PDSURL, pdsURL)
	}
	if session.Issuer != pdsURL {
		f.t.Fatalf("snowglobe fixture: %s session issuer = %q, want %q", name, session.Issuer, pdsURL)
	}
	if want := strings.TrimSpace(os.Getenv(prefix + "_DID")); want != "" && session.DID != want {
		f.t.Fatalf("snowglobe fixture: %s session DID = %q, want %s_DID %q", name, session.DID, prefix, want)
	}

	coord, err := NewSessionCoordinator(session, signer, nil)
	if err != nil {
		_ = oauthClient.SignOut(session, signer)
		f.t.Fatalf("snowglobe fixture: %s NewSessionCoordinator: %v", name, err)
	}
	cacheDir := f.t.TempDir()
	client, err := NewWaffleClientWithCoordinator(coord, cacheDir, nil)
	if err != nil {
		coord.Close()
		_ = oauthClient.SignOut(coord.Session(), signer)
		f.t.Fatalf("snowglobe fixture: %s NewWaffleClientWithCoordinator: %v", name, err)
	}

	account := &SnowglobeAccount{
		Name:        name,
		Identifier:  identifier,
		DID:         session.DID,
		Session:     session,
		Signer:      signer,
		CacheDir:    cacheDir,
		OAuth:       oauthClient,
		Coordinator: coord,
		Client:      client,
	}
	f.mu.Lock()
	f.accounts = append(f.accounts, account)
	f.mu.Unlock()
	return account
}

// TrackSpace schedules a best-effort DeleteSpace during Close. Call it for
// every conversation or other space a test creates, with the space's owner.
func (f *SnowglobeFixture) TrackSpace(owner *SnowglobeAccount, spaceURI string) {
	if owner == nil || strings.TrimSpace(spaceURI) == "" {
		f.t.Fatalf("snowglobe fixture: TrackSpace needs an owner and space URI")
	}
	f.mu.Lock()
	f.spaceList = append(f.spaceList, snowglobeTrackedSpace{owner: owner, space: strings.TrimSpace(spaceURI)})
	f.mu.Unlock()
}

// TrackRecord schedules a best-effort DeleteRecord during Close, before any
// tracked space deletion. owner is the account whose PDS holds the record.
func (f *SnowglobeFixture) TrackRecord(owner *SnowglobeAccount, spaceURI, collection, rkey string) {
	if owner == nil || strings.TrimSpace(spaceURI) == "" || strings.TrimSpace(collection) == "" || strings.TrimSpace(rkey) == "" {
		f.t.Fatalf("snowglobe fixture: TrackRecord needs an owner, space, collection and rkey")
	}
	f.mu.Lock()
	f.records = append(f.records, snowglobeTrackedRecord{
		owner:      owner,
		space:      strings.TrimSpace(spaceURI),
		collection: strings.TrimSpace(collection),
		rkey:       strings.TrimSpace(rkey),
	})
	f.mu.Unlock()
}

// Close deletes tracked records and spaces best-effort, signs both accounts out
// through the OAuth revocation path, closes clients/coordinators, and clears
// the dev network override. It is idempotent and registered with t.Cleanup.
func (f *SnowglobeFixture) Close() {
	if f == nil {
		return
	}
	f.closeOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), snowglobeFixtureCleanupTimeout)
		defer cancel()

		f.mu.Lock()
		records := append([]snowglobeTrackedRecord(nil), f.records...)
		spaceList := append([]snowglobeTrackedSpace(nil), f.spaceList...)
		accounts := append([]*SnowglobeAccount(nil), f.accounts...)
		f.mu.Unlock()

		for i := len(records) - 1; i >= 0; i-- {
			record := records[i]
			if f.Spaces == nil {
				break
			}
			acct, err := record.owner.SpacesAccount(ctx)
			if err != nil {
				f.t.Logf("snowglobe fixture: cleanup record %s/%s for %s: %v", record.collection, record.rkey, record.owner.Name, err)
				continue
			}
			if err := f.Spaces.DeleteRecord(ctx, acct, record.space, record.collection, record.rkey); err != nil && !errors.Is(err, spaces.ErrNotFound) {
				f.t.Logf("snowglobe fixture: cleanup record %s/%s for %s: %v", record.collection, record.rkey, record.owner.Name, err)
			}
		}
		for i := len(spaceList) - 1; i >= 0; i-- {
			space := spaceList[i]
			if f.Spaces == nil {
				break
			}
			acct, err := space.owner.SpacesAccount(ctx)
			if err != nil {
				f.t.Logf("snowglobe fixture: cleanup space %s for %s: %v", space.space, space.owner.Name, err)
				continue
			}
			if err := f.Spaces.DeleteSpace(ctx, acct, space.space); err != nil && !errors.Is(err, spaces.ErrNotFound) {
				f.t.Logf("snowglobe fixture: cleanup space %s for %s: %v", space.space, space.owner.Name, err)
			}
		}

		for _, account := range accounts {
			if account.Client != nil {
				account.Client.Close()
			}
			if account.Coordinator == nil {
				continue
			}
			if current := account.Coordinator.Session(); current != nil && account.OAuth != nil {
				if err := account.OAuth.SignOut(current, account.Signer); err != nil {
					f.t.Logf("snowglobe fixture: sign out %s: %v", account.Name, err)
				}
			}
			account.Coordinator.Close()
		}
		_ = SetDevNetwork("", nil, "")
	})
}

// TestSnowglobeTwoAccountFixture is the bounded live smoke for the fixture:
// both accounts sign in on different PDSes with empty clients, tracked
// cleanup runs, and teardown revokes the refresh grant.
func TestSnowglobeTwoAccountFixture(t *testing.T) {
	f := NewSnowglobeFixture(t)

	if got := f.Alice.Client.Conversations().Len(); got != 0 {
		t.Fatalf("alice fixture client cache has %d conversations, want 0", got)
	}
	if got := f.Bob.Client.Conversations().Len(); got != 0 {
		t.Fatalf("bob fixture client cache has %d conversations, want 0", got)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	aliceAccount, err := f.Alice.SpacesAccount(ctx)
	if err != nil {
		t.Fatalf("alice SpacesAccount: %v", err)
	}
	spaceURI, err := f.Spaces.CreateSpace(ctx, aliceAccount, waffle.SpaceType)
	if err != nil {
		t.Fatalf("create tracked fixture space: %v", err)
	}
	f.TrackSpace(f.Alice, spaceURI)
	const collection = "app.sippy.temp.fixtureSmoke"
	if _, err := f.Spaces.PutRecord(ctx, aliceAccount, spaceURI, collection, "self", map[string]any{
		"$type":     collection,
		"createdAt": time.Now().UTC().Format(time.RFC3339),
	}); err != nil {
		t.Fatalf("write tracked fixture record: %v", err)
	}
	f.TrackRecord(f.Alice, spaceURI, collection, "self")

	t.Logf("fixture ready: alice %s on %s, bob %s on %s", f.Alice.DID, f.PDSA, f.Bob.DID, f.PDSB)

	revoked := []struct {
		name   string
		oauth  *OAuthClient
		sess   *Session
		signer DPoPSigner
	}{
		{"alice", f.Alice.OAuth, cloneSession(f.Alice.Coordinator.Session()), f.Alice.Signer},
		{"bob", f.Bob.OAuth, cloneSession(f.Bob.Coordinator.Session()), f.Bob.Signer},
	}
	f.Close()
	for _, item := range revoked {
		if _, err := item.oauth.Refresh(item.sess, item.signer); err == nil {
			t.Errorf("%s refresh after fixture teardown succeeded; sign-out did not revoke the refresh token", item.name)
		} else if !IsReauthRequired(err) {
			t.Errorf("%s refresh after fixture teardown is not IsReauthRequired: %v", item.name, err)
		}
	}
}

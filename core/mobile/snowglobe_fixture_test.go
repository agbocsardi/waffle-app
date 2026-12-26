//go:build snowglobe

// Test-only fixture for live Snowglobe tests with two accounts on different
// PDSes. It reads credentials from the environment (see
// scripts/snowglobe-fixture-accounts), signs both accounts in through the
// mobile OAuth client, and hands the caller per-account sessions, coordinators
// and WaffleClients. Setup and Close reconcile deterministic account state
// through the PDS APIs; Close revokes both grants and returns cleanup errors.
// Its HTTP clients use the production transport, so live tests exercise the
// production wire format end to end.

package mobile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"tangled.org/agbocsardi.com/sippy/core/mobile/internal/runtimecfg"
	"testing"
	"time"

	"tangled.org/agbocsardi.com/sippy/core/atproto/groups"
	"tangled.org/agbocsardi.com/sippy/core/atproto/identity"
	"tangled.org/agbocsardi.com/sippy/core/atproto/oauth"
	"tangled.org/agbocsardi.com/sippy/core/atproto/spaces"
	"tangled.org/agbocsardi.com/sippy/core/atproto/transport"
	"tangled.org/agbocsardi.com/sippy/core/waffle"
)

const (
	snowglobeFixtureLoginTimeout   = 3 * time.Minute
	snowglobeFixtureCleanupTimeout = 45 * time.Second
	snowglobeFixtureStateTimeout   = 60 * time.Second
	snowglobeFixtureLoopbackAddr   = "127.0.0.1:45123"
)

// snowglobeFixtureScope grants the development token the permissions the
// spaces-alpha PDS checks. The wildcard space authority is deliberate: setup
// and teardown must list and clear every space a deterministic fixture account
// holds data in. The token carries the canonical action/collection/manage
// order the provider returns, so the core's granted-scope check sees the exact
// requested token.
func snowglobeFixtureScope() string {
	return "atproto transition:generic space:*?authority=*&collection=*" +
		"&action=read_self&action=read&action=create&action=update&action=delete" +
		"&manage=create&manage=update&manage=delete"
}

// SnowglobeAccount is one signed-in disposable account of a SnowglobeFixture.
type SnowglobeAccount struct {
	Name        string
	Identifier  string
	DID         string
	Signer      DPoPSigner
	CacheDir    string
	OAuth       *OAuthClient
	Coordinator *SessionCoordinator
	Client      *WaffleClient

	loginSession *Session
	signedOut    bool
}

// Session returns a copy of the account's current session from its shared
// coordinator, so callers see refreshed tokens rather than the login-time
// snapshot. Treat the returned value as immutable; the coordinator rotates it.
func (a *SnowglobeAccount) Session() *Session {
	if a == nil {
		return nil
	}
	if a.Coordinator != nil {
		if current := a.Coordinator.Session(); current != nil {
			return current
		}
	}
	return cloneSession(a.loginSession)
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
	done  bool
}

type snowglobeTrackedRecord struct {
	owner      *SnowglobeAccount
	space      string
	collection string
	rkey       string
	done       bool
}

type snowglobeSpaceRecord struct {
	collection string
	rkey       string
}

// SnowglobeFixture is a repeatable two-account setup against the local
// Snowglobe test network: Alice on pds-a and Bob on pds-b, each with a mobile
// OAuth session, session coordinator and empty WaffleClient cache.
type SnowglobeFixture struct {
	HTTP           *http.Client
	Spaces         *spaces.Client
	PDSA           string
	PDSB           string
	PLCURL         string
	Alice          *SnowglobeAccount
	Bob            *SnowglobeAccount
	t              *testing.T
	mu             sync.Mutex
	closeMu        sync.Mutex
	accounts       []*SnowglobeAccount
	trackedRecords []*snowglobeTrackedRecord
	trackedSpaces  []*snowglobeTrackedSpace
	groupHosts     map[string]bool
	stateClean     bool
	closeErr       error
	warnings       []string
}

// NewSnowglobeFixture requires the Snowglobe env vars; without
// WAFFLE_SNOWGLOBE_PROXY it skips the calling test. It installs the dev
// network, signs in Alice on PDSA and Bob on PDSB through the mobile OAuth
// client, clears leftovers from earlier runs, ensures each personal space
// exists, and registers Close with t.Cleanup.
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
	pdsA := snowglobeFixturePDSSetting("WAFFLE_SNOWGLOBE_PDS_A", "WAFFLE_SNOWGLOBE_ALICE_PDS", defaultSnowglobePDSA)
	pdsB := snowglobeFixturePDSSetting("WAFFLE_SNOWGLOBE_PDS_B", "WAFFLE_SNOWGLOBE_BOB_PDS", defaultSnowglobePDSB)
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
		PDSA:       pdsA,
		PDSB:       pdsB,
		PLCURL:     plcURL,
		t:          t,
		groupHosts: make(map[string]bool),
	}
	for _, host := range strings.Split(os.Getenv("WAFFLE_SNOWGLOBE_GROUP_HOST"), ",") {
		host = strings.TrimSpace(host)
		if host == "" {
			continue
		}
		normalized, err := f.normalizeGroupHost(host)
		if err != nil {
			t.Fatalf("snowglobe fixture: WAFFLE_SNOWGLOBE_GROUP_HOST: %v", err)
		}
		f.groupHosts[normalized] = true
	}
	t.Cleanup(func() {
		if err := f.Close(); err != nil {
			t.Errorf("snowglobe fixture teardown: %v", err)
		}
	})

	if err := SetDevNetwork(proxyURL, caPEM, plcURL); err != nil {
		t.Fatalf("SetDevNetwork: %v", err)
	}

	f.Alice = f.signInAccount("alice", "WAFFLE_SNOWGLOBE_ALICE", aliceID, alicePassword, pdsA)
	f.Bob = f.signInAccount("bob", "WAFFLE_SNOWGLOBE_BOB", bobID, bobPassword, pdsB)
	if f.Alice.DID == f.Bob.DID {
		t.Fatalf("Snowglobe fixture accounts on %s and %s resolved to the same DID", pdsA, pdsB)
	}

	ctx, cancel := context.WithTimeout(context.Background(), snowglobeFixtureStateTimeout)
	defer cancel()
	if err := f.resetAccountState(ctx); err != nil {
		t.Fatalf("snowglobe fixture: reset account state before test: %v", err)
	}
	for _, account := range []*SnowglobeAccount{f.Alice, f.Bob} {
		if err := f.EnsurePersonalSpace(ctx, account); err != nil {
			t.Fatalf("snowglobe fixture: ensure %s personal space: %v", account.Name, err)
		}
	}
	return f
}

func snowglobeFixturePDSSetting(primary, alias, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(primary)); value != "" {
		return value
	}
	if value := strings.TrimSpace(os.Getenv(alias)); value != "" {
		return value
	}
	return fallback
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
	httpClient, err := runtimecfg.SyncClientBuilder(opts)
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
		oauth:       oauth.NewClient(httpClient, resolver.PDSEndpoint, config, lookupTXT, nil),
	}, nil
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

	oauthClient, err := newSnowglobeFixtureOAuthClient(snowglobeFixtureScope())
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

	// Register the account as soon as a token exists so any later setup
	// failure still reaches the fixture's revocation path.
	account := &SnowglobeAccount{
		Name:         name,
		Identifier:   identifier,
		DID:          session.DID,
		Signer:       signer,
		OAuth:        oauthClient,
		loginSession: cloneSession(session),
	}
	f.mu.Lock()
	f.accounts = append(f.accounts, account)
	f.mu.Unlock()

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

	coord, err := newSessionCoordinatorWithBuilder(session, signer, nil, runtimecfg.SyncClientBuilder)
	if err != nil {
		f.t.Fatalf("snowglobe fixture: %s NewSessionCoordinator: %v", name, err)
	}
	account.Coordinator = coord
	cacheDir := f.t.TempDir()
	client, err := NewWaffleClientWithCoordinator(coord, cacheDir, nil)
	if err != nil {
		coord.Close()
		f.t.Fatalf("snowglobe fixture: %s NewWaffleClientWithCoordinator: %v", name, err)
	}
	account.CacheDir = cacheDir
	account.Client = client
	return account
}

// EnsurePersonalSpace creates the account's personal space through the PDS's
// simplespace endpoint if it is absent; SpaceAlreadyExists is success. The
// fixture calls this during setup and exposes it for tests that reset state.
func (f *SnowglobeFixture) EnsurePersonalSpace(ctx context.Context, account *SnowglobeAccount) error {
	if account == nil {
		return errors.New("mobile: snowglobe account is required")
	}
	acct, err := account.SpacesAccount(ctx)
	if err != nil {
		return err
	}
	body := map[string]any{
		"spaceType":   waffle.SpaceTypePersonal,
		"skey":        "self",
		"readPolicy":  map[string]any{"$type": "com.atproto.simplespace.defs#memberListPolicy"},
		"writePolicy": map[string]any{"$type": "com.atproto.simplespace.defs#memberListPolicy"},
		"appAccess":   map[string]any{"$type": "com.atproto.simplespace.defs#open"},
	}
	err = f.Spaces.XRPC(ctx, acct, http.MethodPost, "com.atproto.simplespace.createSpace", nil, body, nil)
	if err == nil {
		return nil
	}
	var xerr *spaces.XRPCError
	if errors.As(err, &xerr) && xerr.Name == "SpaceAlreadyExists" {
		return nil
	}
	return err
}

// normalizeGroupHost validates a strict HTTPS bare-origin atgrp host URL
// (no userinfo, path other than "/", query, or fragment), normalizes case and
// default ports, and rejects an origin that overlaps either fixture PDS
// origin. A group host sharing a PDS origin is ambiguous to reconcile/scrape:
// the fixture cannot tell group-host com.atproto calls from PDS calls on the
// same origin.

func snowglobeFixtureOriginString(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme == "" || parsed.Hostname() == "" {
		return ""
	}
	scheme := strings.ToLower(parsed.Scheme)
	host := strings.ToLower(parsed.Hostname())
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	port := parsed.Port()
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		port = ""
	}
	if port != "" {
		host += ":" + port
	}
	return scheme + "://" + host
}

func (f *SnowglobeFixture) normalizeGroupHost(hostURL string) (string, error) {
	raw := strings.TrimSpace(hostURL)
	if raw == "" {
		return "", errors.New("group host URL is required")
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("parse group host URL %q: %w", hostURL, err)
	}
	switch {
	case !strings.EqualFold(parsed.Scheme, "https"):
		return "", fmt.Errorf("group host %q must use https", hostURL)
	case parsed.Host == "" || parsed.Hostname() == "":
		return "", fmt.Errorf("group host %q must include a host", hostURL)
	case parsed.User != nil:
		return "", fmt.Errorf("group host %q must not include userinfo", hostURL)
	case parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" || strings.Contains(raw, "#"):
		return "", fmt.Errorf("group host %q must not include a query or fragment", hostURL)
	case parsed.Path != "" && parsed.Path != "/":
		return "", fmt.Errorf("group host %q must be a bare origin without a path", hostURL)
	}
	normalized := snowglobeFixtureOriginString(raw)
	if normalized == "" {
		return "", fmt.Errorf("invalid group host URL %q", hostURL)
	}
	for _, pds := range []string{f.PDSA, f.PDSB} {
		if pdsNormalized := snowglobeFixtureOriginString(pds); pdsNormalized != "" && normalized == pdsNormalized {
			return "", fmt.Errorf("group host %q overlaps fixture PDS origin %q; point group host at a distinct origin", hostURL, pds)
		}
	}
	return normalized, nil
}

// ValidateGroupHost reports whether hostURL is a valid group host distinct
// from both fixture PDS origins.
func (f *SnowglobeFixture) ValidateGroupHost(hostURL string) error {
	if f == nil {
		return errors.New("mobile: snowglobe fixture is not initialized")
	}
	_, err := f.normalizeGroupHost(hostURL)
	return err
}

// SetGroupHost configures account's WaffleClient to use hostURL after checking
// that its normalized origin is valid and distinct from both fixture PDSes.
func (f *SnowglobeFixture) SetGroupHost(account *SnowglobeAccount, hostURL string) error {
	if f == nil || account == nil || account.Client == nil {
		return errors.New("mobile: snowglobe fixture SetGroupHost needs an initialized account")
	}
	normalized, err := f.normalizeGroupHost(hostURL)
	if err != nil {
		return err
	}
	return account.Client.SetGroupHost(normalized)
}

// TrackGroupHost adds a group-host origin to reconciliation (for hosts not
// set through a fixture WaffleClient.SetGroupHost). WAFFLE_SNOWGLOBE_GROUP_HOST
// may carry a comma-separated list for startup reconciliation too.
func (f *SnowglobeFixture) TrackGroupHost(hostURL string) {
	hostURL = strings.TrimSpace(hostURL)
	if hostURL == "" {
		f.t.Fatalf("snowglobe fixture: TrackGroupHost needs a host URL")
	}
	normalized, err := f.normalizeGroupHost(hostURL)
	if err != nil {
		f.t.Fatalf("snowglobe fixture: TrackGroupHost: %v", err)
	}
	f.mu.Lock()
	if f.groupHosts == nil {
		f.groupHosts = make(map[string]bool)
	}
	f.groupHosts[normalized] = true
	f.mu.Unlock()
}

// TrackSpace schedules a best-effort DeleteSpace during Close. The fixture
// also reconciles all fixture-account spaces at setup and teardown; this is an
// explicit extra attempt for tests that want to name a space directly.
func (f *SnowglobeFixture) TrackSpace(owner *SnowglobeAccount, spaceURI string) {
	if owner == nil || strings.TrimSpace(spaceURI) == "" {
		f.t.Fatalf("snowglobe fixture: TrackSpace needs an owner and space URI")
	}
	f.mu.Lock()
	f.trackedSpaces = append(f.trackedSpaces, &snowglobeTrackedSpace{owner: owner, space: strings.TrimSpace(spaceURI)})
	f.mu.Unlock()
}

// TrackRecord schedules a best-effort DeleteRecord during Close, before any
// tracked space deletion. owner is the account whose PDS holds the record.
func (f *SnowglobeFixture) TrackRecord(owner *SnowglobeAccount, spaceURI, collection, rkey string) {
	if owner == nil || strings.TrimSpace(spaceURI) == "" || strings.TrimSpace(collection) == "" || strings.TrimSpace(rkey) == "" {
		f.t.Fatalf("snowglobe fixture: TrackRecord needs an owner, space, collection and rkey")
	}
	f.mu.Lock()
	f.trackedRecords = append(f.trackedRecords, &snowglobeTrackedRecord{
		owner:      owner,
		space:      strings.TrimSpace(spaceURI),
		collection: strings.TrimSpace(collection),
		rkey:       strings.TrimSpace(rkey),
	})
	f.mu.Unlock()
}

// Close reconciles deterministic account state, signs both accounts out
// through the OAuth revocation path, closes clients/coordinators, and clears
// the dev network override. It returns joined cleanup errors (also exposed by
// CloseError) and is safe to call again to retry failed steps.
func (f *SnowglobeFixture) Close() error {
	if f == nil {
		return nil
	}
	f.closeMu.Lock()
	defer f.closeMu.Unlock()

	f.mu.Lock()
	stateClean := f.stateClean
	accounts := append([]*SnowglobeAccount(nil), f.accounts...)
	records := append([]*snowglobeTrackedRecord(nil), f.trackedRecords...)
	spacesList := append([]*snowglobeTrackedSpace(nil), f.trackedSpaces...)
	f.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), snowglobeFixtureCleanupTimeout)
	defer cancel()

	var errs []error
	var trackedErrs []error
	for i := len(records) - 1; i >= 0; i-- {
		record := records[i]
		f.mu.Lock()
		done := record.done
		f.mu.Unlock()
		if done {
			continue
		}
		acct, err := record.owner.SpacesAccount(ctx)
		if err != nil {
			trackedErrs = append(trackedErrs, fmt.Errorf("cleanup record %s/%s for %s: %w", record.collection, record.rkey, record.owner.Name, err))
			continue
		}
		if err := f.Spaces.DeleteRecord(ctx, acct, record.space, record.collection, record.rkey); err != nil && !errors.Is(err, spaces.ErrNotFound) {
			trackedErrs = append(trackedErrs, fmt.Errorf("cleanup record %s/%s for %s: %w", record.collection, record.rkey, record.owner.Name, err))
			continue
		}
		f.mu.Lock()
		record.done = true
		f.mu.Unlock()
	}
	for i := len(spacesList) - 1; i >= 0; i-- {
		space := spacesList[i]
		f.mu.Lock()
		done := space.done
		f.mu.Unlock()
		if done {
			continue
		}
		acct, err := space.owner.SpacesAccount(ctx)
		if err != nil {
			trackedErrs = append(trackedErrs, fmt.Errorf("cleanup space %s for %s: %w", space.space, space.owner.Name, err))
			continue
		}
		if err := f.Spaces.DeleteSpace(ctx, acct, space.space); err != nil && !errors.Is(err, spaces.ErrNotFound) {
			trackedErrs = append(trackedErrs, fmt.Errorf("cleanup space %s for %s: %w", space.space, space.owner.Name, err))
			continue
		}
		f.mu.Lock()
		space.done = true
		f.mu.Unlock()
	}

	cleanupFailed := false
	if len(trackedErrs) > 0 {
		errs = append(errs, trackedErrs...)
		cleanupFailed = true
	}
	if !stateClean {
		if err := f.resetAccountState(ctx); err != nil {
			errs = append(errs, fmt.Errorf("reset account state: %w", err))
			cleanupFailed = true
		} else {
			f.mu.Lock()
			f.stateClean = true
			f.mu.Unlock()
		}
	}
	if cleanupFailed {
		// Keep the sessions live so a later Close can retry cleanup before
		// sign-out; the error is surfaced now by Close/CloseError or the
		// t.Cleanup wrapper.
		if devErr := SetDevNetwork("", nil, ""); devErr != nil {
			errs = append(errs, fmt.Errorf("clear dev network: %w", devErr))
		}
		result := errors.Join(errs...)
		f.mu.Lock()
		f.closeErr = result
		f.mu.Unlock()
		return result
	}

	for _, account := range accounts {
		if account.Client != nil {
			account.Client.Close()
		}
		f.mu.Lock()
		signedOut := account.signedOut
		f.mu.Unlock()
		if !signedOut {
			session := account.Session()
			if session == nil || account.OAuth == nil {
				f.mu.Lock()
				account.signedOut = true
				f.mu.Unlock()
			} else if err := account.OAuth.SignOut(session, account.Signer); err != nil {
				errs = append(errs, fmt.Errorf("sign out %s: %w", account.Name, err))
			} else {
				f.mu.Lock()
				account.signedOut = true
				f.mu.Unlock()
			}
		}
		if account.Coordinator != nil {
			account.Coordinator.Close()
		}
	}
	if err := SetDevNetwork("", nil, ""); err != nil {
		errs = append(errs, fmt.Errorf("clear dev network: %w", err))
	}
	result := errors.Join(errs...)
	f.mu.Lock()
	f.closeErr = result
	f.mu.Unlock()
	return result
}

// CloseError returns the hard error recorded by the most recent Close call.
func (f *SnowglobeFixture) CloseError() error {
	if f == nil {
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.closeErr
}

// CloseWarnings returns best-effort cleanup warnings (for example unsupported
// or unreachable group-host endpoints) recorded so far. Warnings never fail
// Close and never block sign-out.
func (f *SnowglobeFixture) CloseWarnings() []string {
	if f == nil {
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.warnings...)
}

func (f *SnowglobeFixture) warnf(format string, args ...any) {
	message := fmt.Sprintf(format, args...)
	f.mu.Lock()
	f.warnings = append(f.warnings, message)
	f.mu.Unlock()
	if f.t != nil {
		f.t.Logf("snowglobe fixture warning: %s", message)
	}
}

// resetAccountState reconciles deterministic fixture-account state that the
// PDS APIs expose: all spaces returned by com.atproto.space.listSpaces for the
// accounts (and each account's records in them), owned non-personal spaces,
// the known Sippy public profile/declaration records, and groups on configured
// or discovered atgrp hosts. Personal spaces themselves are kept. State the
// APIs cannot enumerate is listed in docs/dev-snowglobe.md.
func (f *SnowglobeFixture) resetAccountState(ctx context.Context) error {
	f.mu.Lock()
	accounts := append([]*SnowglobeAccount(nil), f.accounts...)
	f.mu.Unlock()

	type accountState struct {
		account *SnowglobeAccount
		acct    spaces.Account
		list    []string
	}
	var states []accountState
	var errs []error
	for _, account := range accounts {
		if account.Coordinator == nil {
			continue
		}
		acct, err := account.SpacesAccount(ctx)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s spaces account: %w", account.Name, err))
			continue
		}
		list, err := f.listAccountSpaces(ctx, acct)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s list spaces: %w", account.Name, err))
			continue
		}
		for _, space := range list {
			records, err := f.listSpaceRecords(ctx, acct, space)
			if err != nil {
				if !errors.Is(err, spaces.ErrNotFound) {
					errs = append(errs, fmt.Errorf("%s list records in %s: %w", account.Name, space, err))
				}
				continue
			}
			for _, record := range records {
				if err := f.Spaces.DeleteRecord(ctx, acct, space, record.collection, record.rkey); err != nil && !errors.Is(err, spaces.ErrNotFound) {
					errs = append(errs, fmt.Errorf("%s delete record %s/%s in %s: %w", account.Name, record.collection, record.rkey, space, err))
				}
			}
		}
		for _, publicRecord := range [][2]string{
			{waffle.ProfileCollection, "self"},
			{waffle.CollectionDeclaration, "self"},
		} {
			if err := f.Spaces.DeletePublicRecord(ctx, acct, publicRecord[0], publicRecord[1]); err != nil && !errors.Is(err, spaces.ErrNotFound) {
				errs = append(errs, fmt.Errorf("%s delete public record %s/%s: %w", account.Name, publicRecord[0], publicRecord[1], err))
			}
		}
		states = append(states, accountState{account: account, acct: acct, list: list})
	}

	for _, state := range states {
		for _, space := range state.list {
			if snowglobeFixtureCanonicalSpace(space) == waffle.PersonalSpaceURI(state.account.DID) {
				continue
			}
			if snowglobeFixtureSpaceOwner(space) != state.account.DID {
				continue
			}
			if err := f.Spaces.DeleteSpace(ctx, state.acct, space); err != nil && !errors.Is(err, spaces.ErrNotFound) {
				errs = append(errs, fmt.Errorf("%s delete space %s: %w", state.account.Name, space, err))
			}
		}
	}
	f.resetGroupHostState(ctx, accounts)
	return errors.Join(errs...)
}

func (f *SnowglobeFixture) configuredGroupHosts() []string {
	f.mu.Lock()
	hosts := make(map[string]bool, len(f.groupHosts))
	for host := range f.groupHosts {
		hosts[host] = true
	}
	accounts := append([]*SnowglobeAccount(nil), f.accounts...)
	f.mu.Unlock()
	for _, account := range accounts {
		if account.Client == nil || account.Client.remote == nil {
			continue
		}
		account.Client.remote.mu.Lock()
		host := strings.TrimSpace(account.Client.remote.groupHost)
		account.Client.remote.mu.Unlock()
		if host == "" {
			continue
		}
		normalized, err := f.normalizeGroupHost(host)
		if err != nil {
			f.warnf("ignoring client group host %q: %v", host, err)
			continue
		}
		hosts[normalized] = true
	}
	out := make([]string, 0, len(hosts))
	for host := range hosts {
		out = append(out, host)
	}
	sort.Strings(out)
	return out
}

func (f *SnowglobeFixture) groupHostAccount(ctx context.Context, acct spaces.Account, hostURL, hostDID, lxm string) (spaces.Account, error) {
	query := url.Values{
		"aud": {hostDID},
		"lxm": {lxm},
	}
	var out struct {
		Token string `json:"token"`
	}
	if err := f.Spaces.XRPC(ctx, acct, http.MethodGet, "com.atproto.server.getServiceAuth", query, nil, &out); err != nil {
		return spaces.Account{}, err
	}
	if out.Token == "" {
		return spaces.Account{}, errors.New("mobile: group host service auth token is empty")
	}
	return spaces.Account{DID: acct.DID, PDS: hostURL, AccessJWT: out.Token}, nil
}

func (f *SnowglobeFixture) resetGroupHostState(ctx context.Context, accounts []*SnowglobeAccount) {
	for _, host := range f.configuredGroupHosts() {
		hostURL := strings.TrimRight(strings.TrimSpace(host), "/")
		if hostURL == "" {
			continue
		}
		client := &groups.Client{HTTP: f.HTTP, Spaces: f.Spaces, Host: hostURL}
		desc, err := client.DescribeHost(ctx)
		if err != nil {
			f.warnf("group host %s describe skipped: %v", hostURL, err)
			continue
		}
		if desc.DID == "" {
			f.warnf("group host %s reported no DID; skipping group cleanup", hostURL)
			continue
		}
		groupsByDID := make(map[string][]*SnowglobeAccount)
		for _, account := range accounts {
			if account.Coordinator == nil {
				continue
			}
			acct, err := account.SpacesAccount(ctx)
			if err != nil {
				f.warnf("%s spaces account for group host %s skipped: %v", account.Name, hostURL, err)
				continue
			}
			hostAcct, err := f.groupHostAccount(ctx, acct, hostURL, desc.DID, "org.atgrp.internal.getActorGroups")
			if err != nil {
				f.warnf("%s group host %s service auth skipped: %v", account.Name, hostURL, err)
				continue
			}
			var out struct {
				Groups []struct {
					DID string `json:"did"`
				} `json:"groups"`
			}
			if err := f.Spaces.XRPC(ctx, hostAcct, http.MethodGet, "org.atgrp.internal.getActorGroups", url.Values{"actor": {account.DID}}, nil, &out); err != nil {
				f.warnf("%s group host %s list groups skipped: %v", account.Name, hostURL, err)
				continue
			}
			for _, group := range out.Groups {
				if did := strings.TrimSpace(group.DID); did != "" {
					groupsByDID[did] = append(groupsByDID[did], account)
				}
			}
		}
		groupDIDs := make([]string, 0, len(groupsByDID))
		for did := range groupsByDID {
			groupDIDs = append(groupDIDs, did)
		}
		sort.Strings(groupDIDs)
		for _, groupDID := range groupDIDs {
			var deleted bool
			var groupErrs []error
			for _, account := range groupsByDID[groupDID] {
				acct, err := account.SpacesAccount(ctx)
				if err != nil {
					groupErrs = append(groupErrs, fmt.Errorf("%s spaces account: %w", account.Name, err))
					continue
				}
				hostAcct, err := f.groupHostAccount(ctx, acct, hostURL, desc.DID, "org.atgrp.internal.deleteGroup")
				if err != nil {
					groupErrs = append(groupErrs, fmt.Errorf("%s service auth: %w", account.Name, err))
					continue
				}
				if err := f.Spaces.XRPC(ctx, hostAcct, http.MethodPost, "org.atgrp.internal.deleteGroup", nil, map[string]any{"group": groupDID}, nil); err != nil {
					groupErrs = append(groupErrs, fmt.Errorf("%s delete group: %w", account.Name, err))
					continue
				}
				deleted = true
				break
			}
			if !deleted {
				f.warnf("group host %s delete group %s skipped: %v", hostURL, groupDID, errors.Join(groupErrs...))
			}
		}
	}
}

func (f *SnowglobeFixture) listAccountSpaces(ctx context.Context, acct spaces.Account) ([]string, error) {
	var (
		list   []string
		seen   = make(map[string]bool)
		cursor string
	)
	for page := 0; page < 100; page++ {
		query := url.Values{"limit": {"100"}}
		if cursor != "" {
			query.Set("cursor", cursor)
		}
		var out struct {
			Cursor string `json:"cursor"`
			Spaces []struct {
				URI string `json:"uri"`
			} `json:"spaces"`
		}
		if err := f.Spaces.XRPC(ctx, acct, http.MethodGet, "com.atproto.space.listSpaces", query, nil, &out); err != nil {
			return nil, err
		}
		for _, item := range out.Spaces {
			if item.URI != "" && !seen[item.URI] {
				seen[item.URI] = true
				list = append(list, item.URI)
			}
		}
		if out.Cursor == "" || len(out.Spaces) == 0 {
			return list, nil
		}
		if out.Cursor == cursor {
			return nil, errors.New("listSpaces cursor did not advance")
		}
		cursor = out.Cursor
	}
	return nil, errors.New("listSpaces exceeded page limit")
}

func (f *SnowglobeFixture) listSpaceRecords(ctx context.Context, acct spaces.Account, space string) ([]snowglobeSpaceRecord, error) {
	var (
		records []snowglobeSpaceRecord
		seen    = make(map[string]bool)
		cursor  string
	)
	for page := 0; page < 100; page++ {
		query := url.Values{
			"space":         {space},
			"repo":          {acct.DID},
			"limit":         {"100"},
			"excludeValues": {"true"},
		}
		if cursor != "" {
			query.Set("cursor", cursor)
		}
		var out struct {
			Cursor  string `json:"cursor"`
			Records []struct {
				URI        string `json:"uri"`
				Collection string `json:"collection"`
				RKey       string `json:"rkey"`
			} `json:"records"`
		}
		if err := f.Spaces.XRPC(ctx, acct, http.MethodGet, "com.atproto.space.listRecords", query, nil, &out); err != nil {
			return nil, err
		}
		for _, item := range out.Records {
			collection, rkey := item.Collection, item.RKey
			if collection == "" || rkey == "" {
				parsedCollection, parsedRKey := snowglobeFixtureRecordPath(item.URI)
				if collection == "" {
					collection = parsedCollection
				}
				if rkey == "" {
					rkey = parsedRKey
				}
			}
			if collection == "" || rkey == "" {
				continue
			}
			key := collection + "\x00" + rkey
			if !seen[key] {
				seen[key] = true
				records = append(records, snowglobeSpaceRecord{collection: collection, rkey: rkey})
			}
		}
		if out.Cursor == "" || len(out.Records) == 0 {
			return records, nil
		}
		if out.Cursor == cursor {
			return nil, errors.New("listRecords cursor did not advance")
		}
		cursor = out.Cursor
	}
	return nil, errors.New("listRecords exceeded page limit")
}

func snowglobeFixtureRecordPath(uri string) (collection, rkey string) {
	if rest, ok := strings.CutPrefix(uri, "at://"); ok {
		parts := strings.Split(rest, "/")
		if len(parts) < 3 {
			return "", ""
		}
		if parts[1] == "space" {
			if len(parts) < 5 {
				return "", ""
			}
			return parts[len(parts)-2], parts[len(parts)-1]
		}
		return parts[1], parts[2]
	}
	return "", ""
}

func snowglobeFixtureCanonicalSpace(spaceURI string) string {
	if rest, ok := strings.CutPrefix(spaceURI, "at://"); ok {
		parts := strings.Split(rest, "/")
		if len(parts) == 4 && parts[1] == "space" && parts[0] != "" && parts[2] != "" && parts[3] != "" {
			return "at://" + parts[0] + "/space/" + parts[2] + "/" + parts[3]
		}
	}
	return spaceURI
}

func snowglobeFixtureSpaceOwner(spaceURI string) string {
	if rest, ok := strings.CutPrefix(spaceURI, "at://"); ok {
		parts := strings.Split(rest, "/")
		if len(parts) >= 4 && parts[1] == "space" && strings.HasPrefix(parts[0], "did:") {
			return parts[0]
		}
	}
	return ""
}

// TestSnowglobeTwoAccountFixture is the bounded live smoke for the fixture:
// both accounts sign in on different PDSes, their personal spaces exist, both
// WaffleClients sync cleanly, tracked state is cleaned up, and teardown revokes
// both refresh grants.
func TestSnowglobeTwoAccountFixture(t *testing.T) {
	f := NewSnowglobeFixture(t)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for _, account := range []*SnowglobeAccount{f.Alice, f.Bob} {
		if err := f.EnsurePersonalSpace(ctx, account); err != nil {
			t.Fatalf("%s EnsurePersonalSpace: %v", account.Name, err)
		}
		if got := account.Client.Conversations().Len(); got != 0 {
			t.Fatalf("%s fixture client cache has %d conversations, want 0", account.Name, got)
		}
		if err := account.Client.Sync(); err != nil {
			t.Fatalf("%s WaffleClient.Sync: %v", account.Name, err)
		}
	}

	aliceAccount, err := f.Alice.SpacesAccount(ctx)
	if err != nil {
		t.Fatalf("alice SpacesAccount: %v", err)
	}
	spaceURI, err := f.Spaces.CreateSpace(ctx, aliceAccount, waffle.SpaceType)
	if err != nil {
		t.Fatalf("create tracked fixture space: %v", err)
	}
	f.TrackSpace(f.Alice, spaceURI)
	const fixtureTimestamp = "2026-12-25T12:00:00Z"
	settings := waffle.SettingsRecord{
		Type:      waffle.CollectionSettings,
		Title:     "Fixture bookmark round-trip",
		Days:      []int{3},
		UpdatedAt: fixtureTimestamp,
	}
	if err := settings.Validate(); err != nil {
		t.Fatalf("fixture settings record: %v", err)
	}
	if _, err := f.Spaces.PutRecord(ctx, aliceAccount, spaceURI, waffle.CollectionSettings, "self", settings); err != nil {
		t.Fatalf("write fixture settings record: %v", err)
	}
	f.TrackRecord(f.Alice, spaceURI, waffle.CollectionSettings, "self")
	if err := f.Spaces.PutMember(ctx, aliceAccount, spaceURI, f.Alice.DID, true, true); err != nil {
		t.Fatalf("put fixture space owner member: %v", err)
	}
	personalSpace := waffle.PersonalSpaceURI(f.Alice.DID)
	bookmark := waffle.BookmarkRecord{
		Type:     waffle.CollectionBookmark,
		Space:    spaceURI,
		JoinedAt: fixtureTimestamp,
		Kind:     waffle.KindGroup,
	}
	if err := bookmark.Validate(); err != nil {
		t.Fatalf("fixture bookmark record: %v", err)
	}
	if _, err := f.Spaces.PutRecord(ctx, aliceAccount, personalSpace, waffle.CollectionBookmark, "fixturebookmark", bookmark); err != nil {
		t.Fatalf("write fixture bookmark record: %v", err)
	}
	f.TrackRecord(f.Alice, personalSpace, waffle.CollectionBookmark, "fixturebookmark")

	if err := f.Alice.Client.Sync(); err != nil {
		t.Fatalf("alice WaffleClient.Sync after bookmark write: %v", err)
	}
	foundBookmark := false
	conversations := f.Alice.Client.Conversations()
	for i := 0; i < conversations.Len(); i++ {
		if conversations.Get(i).ID == spaceURI {
			foundBookmark = true
			break
		}
	}
	if !foundBookmark {
		t.Fatalf("bookmark round-trip through production transport failed: conversation %s missing after Sync", spaceURI)
	}

	groupOpsProved := 0
	for _, rawHost := range strings.Split(os.Getenv("WAFFLE_SNOWGLOBE_GROUP_HOST"), ",") {
		host := strings.TrimRight(strings.TrimSpace(rawHost), "/")
		if host == "" {
			continue
		}
		if err := f.SetGroupHost(f.Alice, host); err != nil {
			t.Fatalf("SetGroupHost(%s): %v", host, err)
		}
		groupSpace, err := f.Alice.Client.CreateGroup("Fixture group ops", 1<<3)
		if err != nil {
			t.Fatalf("CreateGroup via group host %s: %v", host, err)
		}
		groupDID, _, ok := waffle.ParseConversationSpace(groupSpace)
		if !ok {
			t.Fatalf("group conversation space %q is not canonical", groupSpace)
		}
		groupClient := &groups.Client{HTTP: f.HTTP, Spaces: f.Spaces, Host: host}
		bobAccount, err := f.Bob.SpacesAccount(ctx)
		if err != nil {
			t.Fatalf("bob SpacesAccount for group ops: %v", err)
		}
		if err := groupClient.RequestJoin(ctx, bobAccount, groupDID); err != nil {
			t.Fatalf("group RequestJoin via %s: %v", host, err)
		}
		if err := groupClient.AdmitMember(ctx, aliceAccount, groupDID, f.Bob.DID); err != nil {
			t.Fatalf("group AdmitMember via %s: %v", host, err)
		}
		if err := groupClient.EjectMember(ctx, aliceAccount, groupDID, f.Bob.DID); err != nil {
			t.Fatalf("group EjectMember via %s: %v", host, err)
		}
		if err := groupClient.DeleteSpace(ctx, aliceAccount, groupDID, groupSpace); err != nil {
			t.Fatalf("group DeleteSpace via %s: %v", host, err)
		}
		groupOpsProved++
	}

	t.Logf("fixture ready: alice %s on %s, bob %s on %s; bookmark round-trip ok; group ops via atgrp hosts=%d", f.Alice.DID, f.PDSA, f.Bob.DID, f.PDSB, groupOpsProved)

	revoked := []struct {
		name   string
		oauth  *OAuthClient
		sess   *Session
		signer DPoPSigner
	}{
		{"alice", f.Alice.OAuth, f.Alice.Session(), f.Alice.Signer},
		{"bob", f.Bob.OAuth, f.Bob.Session(), f.Bob.Signer},
	}
	if err := f.Close(); err != nil {
		t.Fatalf("fixture Close: %v", err)
	}
	if f.CloseError() != nil {
		t.Fatalf("CloseError after successful Close = %v", f.CloseError())
	}
	if err := f.Close(); err != nil {
		t.Fatalf("second fixture Close: %v", err)
	}
	for _, item := range revoked {
		if _, err := item.oauth.Refresh(item.sess, item.signer); err == nil {
			t.Errorf("%s refresh after fixture teardown succeeded; sign-out did not revoke the refresh token", item.name)
		} else if !IsReauthRequired(err) {
			t.Errorf("%s refresh after fixture teardown is not IsReauthRequired: %v", item.name, err)
		}
	}
}

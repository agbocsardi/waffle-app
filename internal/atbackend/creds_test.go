package atbackend

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"

	"waffle-app/internal/atproto/httpsig"
	"waffle-app/internal/atproto/spaces"
)

var _ CredentialSource = (*Creds)(nil)

// credsAccounts is an AccountSource whose refresh behaviour the test controls.
type credsAccounts struct {
	mu         sync.Mutex
	account    spaces.Account
	accountErr error
	fresh      spaces.Account
	refreshErr error
	refreshes  []string
}

func (a *credsAccounts) Account(ctx context.Context, did string) (spaces.Account, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.accountErr != nil {
		return spaces.Account{}, a.accountErr
	}
	return a.account, nil
}

func (a *credsAccounts) ForceRefresh(ctx context.Context, did, rejectedAccessJWT string) (spaces.Account, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.refreshes = append(a.refreshes, rejectedAccessJWT)
	if a.refreshErr != nil {
		return spaces.Account{}, a.refreshErr
	}
	return a.fresh, nil
}

func (a *credsAccounts) refreshCalls() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.refreshes...)
}

// credsSpaces records every credential exchange and replays queued errors.
type credsSpaces struct {
	mu      sync.Mutex
	spaces  []string
	tokens  []string
	signers []spaces.RequestSigner
	errs    []error
}

func (s *credsSpaces) GetSpaceCredential(ctx context.Context, viewer spaces.Account, space string, signer spaces.RequestSigner) (spaces.Credential, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.spaces = append(s.spaces, space)
	s.tokens = append(s.tokens, viewer.AccessJWT)
	s.signers = append(s.signers, signer)
	if len(s.errs) > 0 {
		err := s.errs[0]
		s.errs = s.errs[1:]
		if err != nil {
			return spaces.Credential{}, err
		}
	}
	return spaces.Credential{}, nil
}

func (s *credsSpaces) calls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.spaces)
}

func (s *credsSpaces) usedTokens() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.tokens...)
}

func (s *credsSpaces) usedSigners() []spaces.RequestSigner {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]spaces.RequestSigner(nil), s.signers...)
}

// Unused SpacesAPI surface for the credential source.

func (s *credsSpaces) CreateSpace(context.Context, spaces.Account, string) (string, error) {
	return "", errors.New("unused")
}

func (s *credsSpaces) PutMember(context.Context, spaces.Account, string, string, bool, bool) error {
	return errors.New("unused")
}

func (s *credsSpaces) RemoveMember(context.Context, spaces.Account, string, string) error {
	return errors.New("unused")
}

func (s *credsSpaces) ListMembers(context.Context, spaces.Account, string, string) ([]spaces.Member, string, error) {
	return nil, "", errors.New("unused")
}

func (s *credsSpaces) DeleteSpace(context.Context, spaces.Account, string) error {
	return errors.New("unused")
}

func (s *credsSpaces) UploadBlob(context.Context, spaces.Account, string, io.Reader, int64) (spaces.BlobRef, error) {
	return spaces.BlobRef{}, errors.New("unused")
}

func (s *credsSpaces) CreateRecord(context.Context, spaces.Account, string, string, string, any) (spaces.RecordRef, error) {
	return spaces.RecordRef{}, errors.New("unused")
}

func (s *credsSpaces) DeleteRecord(context.Context, spaces.Account, string, string, string) error {
	return errors.New("unused")
}

func (s *credsSpaces) GetRecord(context.Context, spaces.Credential, string, string, string, any) (spaces.RecordRef, error) {
	return spaces.RecordRef{}, errors.New("unused")
}

func (s *credsSpaces) ListRecords(context.Context, spaces.Credential, string, string, string) ([]spaces.Record, string, error) {
	return nil, "", errors.New("unused")
}

func (s *credsSpaces) GetBlob(context.Context, spaces.Credential, string, string) (io.ReadCloser, int64, error) {
	return nil, 0, errors.New("unused")
}

const credsSpace = "at://did:plc:owner/space/app.waffle.conversation/abc"

var credsViewer = Viewer{DID: "did:plc:alice", Handle: "alice.test", SessionKey: "session-key-1"}

func newCredsFixture() (*Creds, *credsAccounts, *credsSpaces) {
	accounts := &credsAccounts{
		account: spaces.Account{DID: credsViewer.DID, PDS: "https://pds.test", AccessJWT: "stale-access"},
		fresh:   spaces.Account{DID: credsViewer.DID, PDS: "https://pds.test", AccessJWT: "fresh-access"},
	}
	spaces := &credsSpaces{}
	return NewCreds(accounts, spaces), accounts, spaces
}

func TestCredsGetReusesTheSessionSigner(t *testing.T) {
	creds, _, sp := newCredsFixture()

	for i := 0; i < 2; i++ {
		if _, err := creds.Get(context.Background(), credsViewer, credsSpace); err != nil {
			t.Fatalf("Get: %v", err)
		}
	}

	signers := sp.usedSigners()
	if len(signers) != 2 {
		t.Fatalf("GetSpaceCredential calls = %d, want 2", len(signers))
	}
	if signers[0] == nil || signers[1] == nil {
		t.Fatal("credential was requested without a request signer")
	}
	if signers[0] != signers[1] {
		t.Fatal("the same session got two different signing keys")
	}
	if id := signers[0].(*httpsig.Signer).KeyID(); !strings.HasPrefix(id, "did:key:z") {
		t.Fatalf("signer key id = %q, want a did:key", id)
	}
	if tokens := sp.usedTokens(); tokens[0] != "stale-access" || tokens[1] != "stale-access" {
		t.Fatalf("tokens = %v", tokens)
	}
}

func TestCredsGetMintsOneSignerPerSession(t *testing.T) {
	creds, _, sp := newCredsFixture()

	other := credsViewer
	other.SessionKey = "session-key-2"
	for _, v := range []Viewer{credsViewer, other} {
		if _, err := creds.Get(context.Background(), v, credsSpace); err != nil {
			t.Fatalf("Get: %v", err)
		}
	}

	signers := sp.usedSigners()
	if signers[0] == signers[1] {
		t.Fatal("two sessions share one signing key")
	}
	if signers[0].(*httpsig.Signer).KeyID() == signers[1].(*httpsig.Signer).KeyID() {
		t.Fatal("two sessions share one signing key id")
	}
}

func TestCredsGetRefreshesOnceOnUnauthorized(t *testing.T) {
	creds, accounts, sp := newCredsFixture()
	sp.errs = []error{spaces.ErrUnauthorized}

	if _, err := creds.Get(context.Background(), credsViewer, credsSpace); err != nil {
		t.Fatalf("Get: %v", err)
	}

	if calls := sp.calls(); calls != 2 {
		t.Fatalf("GetSpaceCredential calls = %d, want 2 (one retry)", calls)
	}
	if tokens := sp.usedTokens(); tokens[1] != "fresh-access" {
		t.Fatalf("retry used token %q, want the refreshed one", tokens[1])
	}
	if refreshes := accounts.refreshCalls(); len(refreshes) != 1 || refreshes[0] != "stale-access" {
		t.Fatalf("refreshes = %v, want the rejected access token", refreshes)
	}
	if signers := sp.usedSigners(); signers[0] != signers[1] {
		t.Fatal("the retry used a different signing key")
	}
}

func TestCredsGetMintsFreshCredentialsEveryCall(t *testing.T) {
	creds, accounts, sp := newCredsFixture()

	if _, err := creds.Get(context.Background(), credsViewer, credsSpace); err != nil {
		t.Fatalf("Get: %v", err)
	}
	if _, err := creds.Get(context.Background(), credsViewer, credsSpace); err != nil {
		t.Fatalf("Get: %v", err)
	}

	if calls := sp.calls(); calls != 2 {
		t.Fatalf("GetSpaceCredential calls = %d, want 2 (no credential memoisation)", calls)
	}
	if refreshes := accounts.refreshCalls(); len(refreshes) != 0 {
		t.Fatalf("refreshes = %v, want none", refreshes)
	}
}

func TestCredsGetDoesNotRefreshOnOtherErrors(t *testing.T) {
	creds, accounts, sp := newCredsFixture()
	boom := errors.New("boom")
	sp.errs = []error{boom}

	_, err := creds.Get(context.Background(), credsViewer, credsSpace)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want %v", err, boom)
	}
	if calls := sp.calls(); calls != 1 {
		t.Fatalf("GetSpaceCredential calls = %d, want 1", calls)
	}
	if refreshes := accounts.refreshCalls(); len(refreshes) != 0 {
		t.Fatalf("refreshes = %v, want none", refreshes)
	}
}

func TestCredsGetReportsAccountAndRefreshFailures(t *testing.T) {
	creds, accounts, sp := newCredsFixture()
	accounts.accountErr = ErrReauthRequired
	if _, err := creds.Get(context.Background(), credsViewer, credsSpace); !errors.Is(err, ErrReauthRequired) {
		t.Fatalf("err = %v, want ErrReauthRequired", err)
	}
	if calls := sp.calls(); calls != 0 {
		t.Fatalf("GetSpaceCredential calls = %d, want 0", calls)
	}

	creds, accounts, sp = newCredsFixture()
	accounts.refreshErr = ErrReauthRequired
	sp.errs = []error{spaces.ErrUnauthorized}
	if _, err := creds.Get(context.Background(), credsViewer, credsSpace); !errors.Is(err, ErrReauthRequired) {
		t.Fatalf("err = %v, want ErrReauthRequired", err)
	}
	if calls := sp.calls(); calls != 1 {
		t.Fatalf("GetSpaceCredential calls = %d, want 1", calls)
	}
}

func TestCredsDropSessionForgetsTheSigner(t *testing.T) {
	creds, _, sp := newCredsFixture()

	if _, err := creds.Get(context.Background(), credsViewer, credsSpace); err != nil {
		t.Fatalf("Get: %v", err)
	}
	creds.DropSession(credsViewer.SessionKey)
	if _, err := creds.Get(context.Background(), credsViewer, credsSpace); err != nil {
		t.Fatalf("Get: %v", err)
	}

	signers := sp.usedSigners()
	if signers[0] == signers[1] {
		t.Fatal("DropSession kept the old signing key")
	}
	if signers[0].(*httpsig.Signer).KeyID() == signers[1].(*httpsig.Signer).KeyID() {
		t.Fatal("DropSession did not produce a new key")
	}
}

func TestCredsGetRejectsBadInput(t *testing.T) {
	creds, _, sp := newCredsFixture()

	if _, err := creds.Get(context.Background(), credsViewer, ""); err == nil {
		t.Fatal("empty space: want error")
	}
	noKey := credsViewer
	noKey.SessionKey = ""
	if _, err := creds.Get(context.Background(), noKey, credsSpace); err == nil {
		t.Fatal("empty session key: want error")
	}
	if calls := sp.calls(); calls != 0 {
		t.Fatalf("GetSpaceCredential calls = %d, want 0", calls)
	}

	var unconfigured Creds
	if _, err := unconfigured.Get(context.Background(), credsViewer, credsSpace); err == nil {
		t.Fatal("unconfigured Creds: want error")
	}
	unconfigured.DropSession("x") // must not panic
}

func TestCredsConcurrentGetsShareOneSigner(t *testing.T) {
	creds, _, sp := newCredsFixture()

	const callers = 16
	var wg sync.WaitGroup
	wg.Add(callers)
	for i := 0; i < callers; i++ {
		go func() {
			defer wg.Done()
			if _, err := creds.Get(context.Background(), credsViewer, credsSpace); err != nil {
				t.Errorf("Get: %v", err)
			}
		}()
	}
	wg.Wait()

	signers := sp.usedSigners()
	if len(signers) != callers {
		t.Fatalf("GetSpaceCredential calls = %d, want %d", len(signers), callers)
	}
	for _, signer := range signers[1:] {
		if signer != signers[0] {
			t.Fatal("concurrent calls minted more than one signer for a session")
		}
	}
}

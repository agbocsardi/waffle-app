package oauth

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"math/big"
	"strings"
	"testing"

	"github.com/agbocsardi/waffle-app/core/atproto/dpop"
)

// platformSigner stands in for a Secure Enclave or Keystore key: the oauth
// package sees only the public JWK and digest signatures. It always returns
// the high-S form, which a platform API may produce, so the proof path is
// exercised through the prover's normalization too.
type platformSigner struct {
	key *ecdsa.PrivateKey
}

func (s platformSigner) PublicJWK() dpop.JWK { return dpop.PublicJWK(s.key) }

func (s platformSigner) Sign(digest []byte) ([]byte, error) {
	r, sValue, err := ecdsa.Sign(rand.Reader, s.key, digest)
	if err != nil {
		return nil, err
	}
	sValue = new(big.Int).Sub(elliptic.P256().Params().N, sValue)
	raw := make([]byte, 64)
	r.FillBytes(raw[:32])
	sValue.FillBytes(raw[32:])
	return raw, nil
}

// staticSigner publishes a fixed JWK and fails every signature.
type staticSigner struct{ jwk dpop.JWK }

func (s staticSigner) PublicJWK() dpop.JWK { return s.jwk }

func (s staticSigner) Sign([]byte) ([]byte, error) { return nil, errors.New("no key") }

// verifyProofWithHeaderJWK verifies a DPoP proof against the public key in its
// own header and returns that JWK, the way an authorization server checks one.
func verifyProofWithHeaderJWK(t *testing.T, proof string) dpop.JWK {
	t.Helper()
	parts := strings.Split(proof, ".")
	if len(parts) != 3 {
		t.Fatalf("proof has %d segments, want 3", len(parts))
	}
	published, ok := jwtHeader(t, proof)["jwk"].(map[string]any)
	if !ok {
		t.Fatalf("proof header carries no jwk: %v", jwtHeader(t, proof))
	}
	x, err := base64.RawURLEncoding.DecodeString(published["x"].(string))
	if err != nil {
		t.Fatalf("decode jwk x: %v", err)
	}
	y, err := base64.RawURLEncoding.DecodeString(published["y"].(string))
	if err != nil {
		t.Fatalf("decode jwk y: %v", err)
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		t.Fatalf("decode signature: %v", err)
	}
	if len(signature) != 64 {
		t.Fatalf("signature is %d bytes, want 64", len(signature))
	}
	pub := &ecdsa.PublicKey{Curve: elliptic.P256(), X: new(big.Int).SetBytes(x), Y: new(big.Int).SetBytes(y)}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	r := new(big.Int).SetBytes(signature[:32])
	s := new(big.Int).SetBytes(signature[32:])
	if !ecdsa.Verify(pub, digest[:], r, s) {
		t.Fatal("proof signature does not verify against its header jwk")
	}
	if s.Cmp(new(big.Int).Rsh(elliptic.P256().Params().N, 1)) > 0 {
		t.Fatal("proof signature is not low-S")
	}
	return dpop.JWK{
		Kty: published["kty"].(string),
		Crv: published["crv"].(string),
		X:   published["x"].(string),
		Y:   published["y"].(string),
	}
}

// TestStartExchangeRefreshWithSigner runs a whole session on a key the package
// never sees, as a native app must.
func TestStartExchangeRefreshWithSigner(t *testing.T) {
	f := newFixture(t)
	key, err := dpop.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	signer := platformSigner{key: key}

	result, err := f.cli.StartWithSigner(context.Background(), testDID, signer)
	if err != nil {
		t.Fatalf("StartWithSigner: %v", err)
	}
	if result.DPoPKey != nil {
		t.Fatal("a signer-backed login must not expose a software key")
	}
	if result.DPoPSigner != dpop.Signer(signer) {
		t.Fatalf("result signer = %v, want the supplied signer", result.DPoPSigner)
	}
	if got, want := verifyProofWithHeaderJWK(t, f.parCalls()[0].proof), signer.PublicJWK(); got != want {
		t.Fatalf("PAR proof jwk = %+v, want %+v", got, want)
	}

	state := result.storedState()
	state.DPoPKey = nil
	tokens, err := f.cli.Exchange(context.Background(), CallbackInput{
		Code:  "code-1",
		State: result.State,
		Iss:   result.Issuer,
	}, state)
	if err != nil {
		t.Fatalf("Exchange: %v", err)
	}
	if tokens.DPoPKey != nil {
		t.Fatal("the token set must not carry a software key")
	}
	if tokens.DPoPSigner != dpop.Signer(signer) {
		t.Fatal("the token set did not keep the session signer")
	}
	if got, want := verifyProofWithHeaderJWK(t, f.tokenCalls()[0].proof), signer.PublicJWK(); got != want {
		t.Fatalf("token proof jwk = %+v, want %+v", got, want)
	}

	refreshed, err := f.cli.RefreshWithSigner(context.Background(), testDID, f.authServer(), result.ClientID, "refresh-1", tokens.DPoPSigner, tokens.DPoPNonce)
	if err != nil {
		t.Fatalf("RefreshWithSigner: %v", err)
	}
	if refreshed.DPoPSigner != dpop.Signer(signer) {
		t.Fatal("the refreshed token set did not keep the session signer")
	}
	calls := f.tokenCalls()
	if len(calls) != 2 {
		t.Fatalf("token calls = %d, want 2", len(calls))
	}
	if got, want := verifyProofWithHeaderJWK(t, calls[1].proof), signer.PublicJWK(); got != want {
		t.Fatalf("refresh proof jwk = %+v, want %+v", got, want)
	}
}

// TestSoftwareLoginReturnsSoftwareSigner keeps the web and test flows able to
// persist a PKCS#8 key.
func TestSoftwareLoginReturnsSoftwareSigner(t *testing.T) {
	f := newFixture(t)
	result := f.start(t, testDID)
	if result.DPoPKey == nil {
		t.Fatal("a software login must return the generated key")
	}
	want := (dpop.PrivateKeySigner{Key: result.DPoPKey}).PublicJWK()
	if got := result.DPoPSigner.PublicJWK(); got != want {
		t.Fatalf("result signer jwk = %+v, want %+v", got, want)
	}

	tokens, err := f.cli.Exchange(context.Background(), CallbackInput{
		Code:  "code-1",
		State: result.State,
		Iss:   result.Issuer,
	}, result.storedState())
	if err != nil {
		t.Fatalf("Exchange: %v", err)
	}
	if tokens.DPoPKey != result.DPoPKey {
		t.Fatal("the token set lost the software key")
	}
}

// TestStoredStateSignerWinsOverKey covers a caller that accidentally keeps a
// stale software key next to the live hardware signer: the signer must win.
func TestStoredStateSignerWinsOverKey(t *testing.T) {
	f := newFixture(t)
	enclaveKey, err := dpop.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	signer := platformSigner{key: enclaveKey}
	staleKey, err := dpop.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}

	result, err := f.cli.StartWithSigner(context.Background(), testDID, signer)
	if err != nil {
		t.Fatalf("StartWithSigner: %v", err)
	}
	state := result.storedState()
	state.DPoPKey = staleKey

	if _, err := f.cli.Exchange(context.Background(), CallbackInput{
		Code:  "code-1",
		State: result.State,
		Iss:   result.Issuer,
	}, state); err != nil {
		t.Fatalf("Exchange: %v", err)
	}
	if got, want := verifyProofWithHeaderJWK(t, f.tokenCalls()[0].proof), signer.PublicJWK(); got != want {
		t.Fatalf("token proof jwk = %+v, want the signer's %+v", got, want)
	}
}

func TestStartRejectsBadSigner(t *testing.T) {
	f := newFixture(t)
	_, err := f.cli.StartWithSigner(context.Background(), testDID, staticSigner{})
	if err == nil {
		t.Fatal("want a signer without a usable public key to be rejected")
	}
	if got := f.parAttempts.Load(); got != 0 {
		t.Fatalf("PAR attempts = %d, want none", got)
	}
}

func TestRefreshWithSignerValidation(t *testing.T) {
	f := newFixture(t)
	if _, err := f.cli.RefreshWithSigner(context.Background(), testDID, f.authServer(), testClientID, "refresh-0", nil, ""); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("error = %v, want ErrInvalidInput", err)
	}
	if _, err := f.cli.RefreshWithSigner(context.Background(), testDID, f.authServer(), testClientID, "refresh-0", staticSigner{}, ""); err == nil {
		t.Fatal("want a signer without a usable public key to be rejected")
	}
	if got := f.tokenAttempts.Load(); got != 0 {
		t.Fatalf("token calls = %d, want none", got)
	}
}

// TestCallerSoftwareSignerExposesKeyConsistently keeps StartResult.DPoPKey and
// TokenSet.DPoPKey in agreement for a caller-supplied software signer, by value
// or by pointer.
func TestCallerSoftwareSignerExposesKeyConsistently(t *testing.T) {
	key, err := dpop.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	for name, signer := range map[string]dpop.Signer{
		"value":   dpop.PrivateKeySigner{Key: key},
		"pointer": &dpop.PrivateKeySigner{Key: key},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			result, err := f.cli.StartWithSigner(context.Background(), testDID, signer)
			if err != nil {
				t.Fatalf("StartWithSigner: %v", err)
			}
			if result.DPoPKey != key {
				t.Fatal("StartResult.DPoPKey is not the caller's software key")
			}
			tokens, err := f.cli.Exchange(context.Background(), CallbackInput{
				Code:  "code-1",
				State: result.State,
				Iss:   result.Issuer,
			}, result.storedState())
			if err != nil {
				t.Fatalf("Exchange: %v", err)
			}
			if tokens.DPoPKey != key {
				t.Fatal("TokenSet.DPoPKey is not the caller's software key")
			}
		})
	}
}

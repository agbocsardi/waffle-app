package clientcfg

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/url"
	"strings"
	"testing"
	"time"
)

const (
	// testPublicClientURL is the deployed origin used by confidential-client
	// tests.
	testPublicClientURL = "https://waffle.example.com"
	// testClientIDPublic is the client_id a confidential client publishes.
	testClientIDPublic = testPublicClientURL + "/oauth/client-metadata.json"
	// testIssuerURLAud is an authorization server used as the assertion audience.
	testIssuerURLAud = "https://auth.example.com"

	// generatorX and generatorY are the P-256 base point coordinates, which
	// testClientKey publishes as the private scalar 1.
	generatorX = "axfR8uEsQkf4vOblY6RA8ncDfYEt6zOg9KE5RdiYwpY"
	generatorY = "T-NC4v4af5uO5-tKfA-eFivOM1drMV7Oy7ZAaDe_UfU"
	// generatorKid is the RFC 7638 thumbprint of that public key.
	generatorKid = "xx0BcA-wMohw8atYDJOe6peGModklG2wRHBlXHMvl0M"
)

// testClientKey is a deterministic P-256 key so thumbprints can be checked
// against a fixed value. It is a test key and used for nothing else.
func testClientKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	curve := elliptic.P256()
	return &ecdsa.PrivateKey{
		PublicKey: ecdsa.PublicKey{Curve: curve, X: curve.Params().Gx, Y: curve.Params().Gy},
		D:         big.NewInt(1),
	}
}

// confidentialConfig is an HTTPS client with a signing key, the deployed mode.
func confidentialConfig(t *testing.T) ClientConfig {
	t.Helper()
	return ClientConfig{PublicURL: testPublicClientURL, ClientKey: testClientKey(t)}
}

// jwtSegment decodes one base64url JWT segment into a generic map.
func jwtSegment(t *testing.T, token string, index int) map[string]any {
	t.Helper()
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("token has %d segments, want 3: %q", len(parts), token)
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[index])
	if err != nil {
		t.Fatalf("decode segment %d: %v", index, err)
	}
	decoded := map[string]any{}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("decode segment %d JSON: %v", index, err)
	}
	return decoded
}

// jwtHeader decodes a token header.
func jwtHeader(t *testing.T, token string) map[string]any {
	t.Helper()
	return jwtSegment(t, token, 0)
}

// verifyES256 checks a token's signature against key.
func verifyES256(t *testing.T, token string, key *ecdsa.PrivateKey) {
	t.Helper()
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("token has %d segments, want 3", len(parts))
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		t.Fatalf("decode signature: %v", err)
	}
	if len(signature) != 64 {
		t.Fatalf("signature is %d bytes, want 64", len(signature))
	}
	r := new(big.Int).SetBytes(signature[:32])
	s := new(big.Int).SetBytes(signature[32:])
	if s.Cmp(new(big.Int).Rsh(elliptic.P256().Params().N, 1)) > 0 {
		t.Fatal("signature is not low-S")
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if !ecdsa.Verify(&key.PublicKey, digest[:], r, s) {
		t.Fatal("token signature does not verify against the client key")
	}
}

func TestConfidential(t *testing.T) {
	if (ClientConfig{PublicURL: testPublicClientURL}).Confidential() {
		t.Fatal("a client without a key must be public")
	}
	if !confidentialConfig(t).Confidential() {
		t.Fatal("a client with a key must be confidential")
	}
}

func TestKeyIDThumbprint(t *testing.T) {
	if got := (ClientConfig{PublicURL: testPublicClientURL}).KeyID(); got != "" {
		t.Fatalf("KeyID without a key = %q, want empty", got)
	}

	cfg := confidentialConfig(t)
	canonical := `{"crv":"P-256","kty":"EC","x":"` + generatorX + `","y":"` + generatorY + `"}`
	digest := sha256.Sum256([]byte(canonical))
	want := base64.RawURLEncoding.EncodeToString(digest[:])
	if want != generatorKid {
		t.Fatalf("test constant kid = %q, want the computed %q", generatorKid, want)
	}

	got := cfg.KeyID()
	if got != want {
		t.Fatalf("KeyID() = %q, want %q", got, want)
	}
	if len(got) != 43 {
		t.Fatalf("KeyID() is %d characters, want a 43-character thumbprint", len(got))
	}
	if again := cfg.KeyID(); again != got {
		t.Fatalf("KeyID() is not stable: %q then %q", got, again)
	}
}

func TestJWKSOmitsPrivateScalar(t *testing.T) {
	if _, err := (ClientConfig{PublicURL: testPublicClientURL}).JWKS(); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("JWKS without a key error = %v, want ErrInvalidInput", err)
	}

	cfg := confidentialConfig(t)
	raw, err := cfg.JWKS()
	if err != nil {
		t.Fatalf("JWKS: %v", err)
	}
	if strings.Contains(string(raw), `"d"`) {
		t.Fatalf("JWKS leaks the private scalar: %s", raw)
	}

	var doc struct {
		Keys []map[string]any `json:"keys"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("decode JWKS: %v", err)
	}
	if len(doc.Keys) != 1 {
		t.Fatalf("JWKS has %d keys, want 1", len(doc.Keys))
	}
	want := map[string]any{
		"kty": "EC",
		"crv": "P-256",
		"x":   generatorX,
		"y":   generatorY,
		"kid": cfg.KeyID(),
		"use": "sig",
		"alg": "ES256",
	}
	got := doc.Keys[0]
	for key, value := range want {
		if got[key] != value {
			t.Fatalf("JWKS key %s = %v, want %v", key, got[key], value)
		}
	}
	if len(got) != len(want) {
		t.Fatalf("JWKS key has extra members: %v", got)
	}
}

func TestClientAssertionClaims(t *testing.T) {
	key := testClientKey(t)
	cfg := ClientConfig{PublicURL: testPublicClientURL, ClientKey: key}
	now := time.Date(2026, 5, 4, 12, 0, 0, 0, time.UTC)

	assertion, err := cfg.clientAssertion(testClientIDPublic, testIssuerURLAud, now)
	if err != nil {
		t.Fatalf("clientAssertion: %v", err)
	}

	header := jwtHeader(t, assertion)
	if header["alg"] != "ES256" || header["typ"] != "JWT" {
		t.Fatalf("header = %v", header)
	}
	if header["kid"] != cfg.KeyID() {
		t.Fatalf("header kid = %v, want the client thumbprint", header["kid"])
	}
	verifyES256(t, assertion, key)

	claims := jwtSegment(t, assertion, 1)
	wantStrings := map[string]string{
		"iss": testClientIDPublic,
		"sub": testClientIDPublic,
		"aud": testIssuerURLAud,
	}
	for name, value := range wantStrings {
		if claims[name] != value {
			t.Fatalf("claim %s = %v, want %q", name, claims[name], value)
		}
	}
	if claims["iat"] != float64(now.Unix()) {
		t.Fatalf("iat = %v, want %d", claims["iat"], now.Unix())
	}
	if claims["exp"] != float64(now.Add(clientAssertionTTL).Unix()) {
		t.Fatalf("exp = %v, want %d", claims["exp"], now.Add(clientAssertionTTL).Unix())
	}
	jti, ok := claims["jti"].(string)
	if !ok || jti == "" {
		t.Fatalf("jti = %v, want a random id", claims["jti"])
	}

	second, err := cfg.clientAssertion(testClientIDPublic, testIssuerURLAud, now)
	if err != nil {
		t.Fatalf("clientAssertion: %v", err)
	}
	if jwtSegment(t, second, 1)["jti"] == jti {
		t.Fatal("two assertions share a jti")
	}

	if _, err := cfg.clientAssertion("", testIssuerURLAud, now); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("missing client_id error = %v, want ErrInvalidInput", err)
	}
	if _, err := cfg.clientAssertion(testClientIDPublic, "", now); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("missing audience error = %v, want ErrInvalidInput", err)
	}
	if _, err := (ClientConfig{PublicURL: testPublicClientURL}).clientAssertion(testClientIDPublic, testIssuerURLAud, now); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("assertion without a key error = %v, want ErrInvalidInput", err)
	}
}

func TestAddClientAuth(t *testing.T) {
	form := url.Values{"client_id": {testClientIDPublic}}
	if err := (ClientConfig{PublicURL: testPublicClientURL}).addClientAuth(form, testIssuerURLAud); err != nil {
		t.Fatalf("addClientAuth on a public client: %v", err)
	}
	if form.Has("client_assertion") || form.Has("client_assertion_type") {
		t.Fatalf("a public client sent a client assertion: %v", form)
	}

	cfg := confidentialConfig(t)
	form = url.Values{"client_id": {testClientIDPublic}}
	if err := cfg.addClientAuth(form, testIssuerURLAud); err != nil {
		t.Fatalf("addClientAuth: %v", err)
	}
	if got := form.Get("client_id"); got != testClientIDPublic {
		t.Fatalf("client_id = %q, want it kept next to the assertion", got)
	}
	if got := form.Get("client_assertion_type"); got != clientAssertionType {
		t.Fatalf("client_assertion_type = %q", got)
	}
	if form.Get("client_assertion") == "" {
		t.Fatal("no client_assertion was set")
	}
}

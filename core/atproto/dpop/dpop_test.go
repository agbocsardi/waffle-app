package dpop

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

func mustKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	key, err := GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	return key
}

func mustProver(t *testing.T, key *ecdsa.PrivateKey) *Prover {
	t.Helper()
	prover, err := NewProver(key)
	if err != nil {
		t.Fatalf("NewProver: %v", err)
	}
	return prover
}

func decodeSegment(t *testing.T, segment string) map[string]any {
	t.Helper()
	raw, err := base64.RawURLEncoding.DecodeString(segment)
	if err != nil {
		t.Fatalf("decode segment %q: %v", segment, err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("decode segment JSON %q: %v", raw, err)
	}
	return decoded
}

// splitProof splits a JWT and decodes its header and payload.
func splitProof(t *testing.T, proof string) (map[string]any, map[string]any, []byte) {
	t.Helper()
	parts := strings.Split(proof, ".")
	if len(parts) != 3 {
		t.Fatalf("proof has %d segments, want 3: %q", len(parts), proof)
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		t.Fatalf("decode signature: %v", err)
	}
	return decodeSegment(t, parts[0]), decodeSegment(t, parts[1]), signature
}

func TestKeyRoundTrip(t *testing.T) {
	key := mustKey(t)
	der, err := MarshalKey(key)
	if err != nil {
		t.Fatalf("MarshalKey: %v", err)
	}
	parsed, err := ParseKey(der)
	if err != nil {
		t.Fatalf("ParseKey: %v", err)
	}
	if parsed.D.Cmp(key.D) != 0 {
		t.Errorf("parsed key differs from the original")
	}
	if err := ValidateKey(parsed); err != nil {
		t.Errorf("ValidateKey(parsed) = %v", err)
	}
}

func TestMarshalKeyRejectsInvalidKeys(t *testing.T) {
	if _, err := MarshalKey(nil); err == nil {
		t.Error("expected a nil key to be rejected")
	}
	if _, err := ParseKey(nil); err == nil {
		t.Error("expected an empty DER to be rejected")
	}
	if _, err := ParseKey([]byte("not a key")); err == nil {
		t.Error("expected garbage DER to be rejected")
	}
}

func TestParseKeyRejectsNonP256(t *testing.T) {
	p384, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatalf("generate P-384 key: %v", err)
	}
	p384DER, err := x509.MarshalPKCS8PrivateKey(p384)
	if err != nil {
		t.Fatalf("marshal P-384 key: %v", err)
	}
	if _, err := ParseKey(p384DER); err == nil {
		t.Error("expected a P-384 key to be rejected")
	}

	rsaKey, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatalf("generate RSA key: %v", err)
	}
	rsaDER, err := x509.MarshalPKCS8PrivateKey(rsaKey)
	if err != nil {
		t.Fatalf("marshal RSA key: %v", err)
	}
	if _, err := ParseKey(rsaDER); err == nil {
		t.Error("expected an RSA key to be rejected")
	}
}

func TestNewProverRejectsInvalidKeys(t *testing.T) {
	t.Run("nil", func(t *testing.T) {
		if _, err := NewProver(nil); err == nil {
			t.Fatal("expected an error")
		}
	})
	t.Run("non P-256", func(t *testing.T) {
		p384, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
		if err != nil {
			t.Fatalf("generate P-384 key: %v", err)
		}
		if _, err := NewProver(p384); err == nil {
			t.Fatal("expected an error")
		}
	})
	t.Run("zero scalar", func(t *testing.T) {
		key := mustKey(t)
		key.D = big.NewInt(0)
		if _, err := NewProver(key); err == nil {
			t.Fatal("expected an error")
		}
	})
	t.Run("mismatched public key", func(t *testing.T) {
		key := mustKey(t)
		other := mustKey(t)
		key.PublicKey = other.PublicKey
		if _, err := NewProver(key); err == nil {
			t.Fatal("expected an error")
		}
	})
}

func TestProofHeaderAndClaims(t *testing.T) {
	key := mustKey(t)
	prover := mustProver(t, key)

	rawURL := "https://pds.example.com/xrpc/com.atproto.space.createRecord?space=at%3A%2Fx&repo=did%3Aplc%3Aa#fragment"
	proofTime := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	prover.now = func() time.Time { return proofTime }
	proof, err := prover.Proof(http.MethodPost, rawURL, "nonce-1", "access-token")
	if err != nil {
		t.Fatalf("Proof: %v", err)
	}

	header, claims, _ := splitProof(t, proof)

	if header["typ"] != "dpop+jwt" {
		t.Errorf("typ = %v", header["typ"])
	}
	if header["alg"] != "ES256" {
		t.Errorf("alg = %v", header["alg"])
	}
	jwk, ok := header["jwk"].(map[string]any)
	if !ok {
		t.Fatalf("jwk = %v", header["jwk"])
	}
	if jwk["kty"] != "EC" || jwk["crv"] != "P-256" {
		t.Errorf("jwk = %v", jwk)
	}
	if _, leaked := jwk["d"]; leaked {
		t.Error("jwk must never carry the private scalar")
	}
	wantX := make([]byte, 32)
	wantY := make([]byte, 32)
	key.X.FillBytes(wantX)
	key.Y.FillBytes(wantY)
	if jwk["x"] != base64.RawURLEncoding.EncodeToString(wantX) {
		t.Errorf("jwk x does not match the public key: %v", jwk["x"])
	}
	if jwk["y"] != base64.RawURLEncoding.EncodeToString(wantY) {
		t.Errorf("jwk y does not match the public key: %v", jwk["y"])
	}
	if len(jwk) != 4 {
		t.Errorf("jwk keys = %v, want exactly kty/crv/x/y", jwk)
	}

	if claims["htm"] != "POST" {
		t.Errorf("htm = %v", claims["htm"])
	}
	if want := "https://pds.example.com/xrpc/com.atproto.space.createRecord"; claims["htu"] != want {
		t.Errorf("htu = %v, want %v", claims["htu"], want)
	}
	if claims["nonce"] != "nonce-1" {
		t.Errorf("nonce = %v", claims["nonce"])
	}
	digest := sha256.Sum256([]byte("access-token"))
	if want := base64.RawURLEncoding.EncodeToString(digest[:]); claims["ath"] != want {
		t.Errorf("ath = %v, want %v", claims["ath"], want)
	}
	jti, ok := claims["jti"].(string)
	if !ok || jti == "" {
		t.Errorf("jti = %v", claims["jti"])
	} else if raw, err := base64.RawURLEncoding.DecodeString(jti); err != nil || len(raw) != jtiBytes {
		t.Errorf("jti decodes to %d bytes (err %v), want %d", len(raw), err, jtiBytes)
	}
	iat, ok := claims["iat"].(float64)
	if !ok {
		t.Fatalf("iat = %v", claims["iat"])
	}
	if want := proofTime.Unix(); int64(iat) != want {
		t.Errorf("iat = %d, want %d", int64(iat), want)
	}
	if len(claims) != 6 {
		t.Errorf("claims = %v, want exactly jti/htm/htu/iat/nonce/ath", claims)
	}
}

func TestProofOmitsNonceAndAccessTokenHash(t *testing.T) {
	prover := mustProver(t, mustKey(t))
	proof, err := prover.Proof(http.MethodGet, "https://pds.example.com/xrpc/x", "", "")
	if err != nil {
		t.Fatalf("Proof: %v", err)
	}
	_, claims, _ := splitProof(t, proof)
	if _, ok := claims["nonce"]; ok {
		t.Errorf("nonce must be omitted, claims = %v", claims)
	}
	if _, ok := claims["ath"]; ok {
		t.Errorf("ath must be omitted, claims = %v", claims)
	}
	if len(claims) != 4 {
		t.Errorf("claims = %v, want exactly jti/htm/htu/iat", claims)
	}
	if claims["htm"] != "GET" {
		t.Errorf("htm = %v", claims["htm"])
	}
}

func TestProofJTIUnique(t *testing.T) {
	prover := mustProver(t, mustKey(t))
	seen := make(map[string]struct{}, 8)
	for i := 0; i < 8; i++ {
		proof, err := prover.Proof(http.MethodGet, "https://pds.example.com/xrpc/x", "", "")
		if err != nil {
			t.Fatalf("Proof: %v", err)
		}
		_, claims, _ := splitProof(t, proof)
		jti, _ := claims["jti"].(string)
		if _, dup := seen[jti]; dup {
			t.Fatalf("duplicate jti %q", jti)
		}
		seen[jti] = struct{}{}
	}
}

func TestProofSignatureIsRawES256(t *testing.T) {
	prover := mustProver(t, mustKey(t))
	proof, err := prover.Proof(http.MethodPost, "https://pds.example.com/xrpc/x", "", "token")
	if err != nil {
		t.Fatalf("Proof: %v", err)
	}
	parts := strings.Split(proof, ".")
	header, _, signature := splitProof(t, proof)

	if len(signature) != 64 {
		t.Fatalf("signature length = %d, want 64", len(signature))
	}
	r := new(big.Int).SetBytes(signature[:32])
	s := new(big.Int).SetBytes(signature[32:])

	n := elliptic.P256().Params().N
	halfN := new(big.Int).Rsh(new(big.Int).Set(n), 1)
	if s.Cmp(halfN) > 0 {
		t.Errorf("signature is not low-S normalized")
	}

	jwk, _ := header["jwk"].(map[string]any)
	x, err := base64.RawURLEncoding.DecodeString(jwk["x"].(string))
	if err != nil {
		t.Fatalf("decode jwk x: %v", err)
	}
	y, err := base64.RawURLEncoding.DecodeString(jwk["y"].(string))
	if err != nil {
		t.Fatalf("decode jwk y: %v", err)
	}
	pub := &ecdsa.PublicKey{Curve: elliptic.P256(), X: new(big.Int).SetBytes(x), Y: new(big.Int).SetBytes(y)}

	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if !ecdsa.Verify(pub, digest[:], r, s) {
		t.Error("signature does not verify against the header JWK")
	}
}

func TestProofCanonicalHTU(t *testing.T) {
	prover := mustProver(t, mustKey(t))
	tests := []struct {
		name   string
		url    string
		want   string
		reject bool
	}{
		{name: "plain", url: "https://pds.example.com/xrpc/x", want: "https://pds.example.com/xrpc/x"},
		{name: "query stripped", url: "https://pds.example.com/xrpc/x?a=1&b=2", want: "https://pds.example.com/xrpc/x"},
		{name: "fragment stripped", url: "https://pds.example.com/xrpc/x#top", want: "https://pds.example.com/xrpc/x"},
		{name: "query and fragment stripped", url: "https://pds.example.com/xrpc/x?a=1#top", want: "https://pds.example.com/xrpc/x"},
		{name: "port kept", url: "https://pds.example.com:8443/xrpc/x", want: "https://pds.example.com:8443/xrpc/x"},
		{name: "empty path becomes root", url: "https://pds.example.com", want: "https://pds.example.com/"},
		{name: "escaped path kept", url: "https://pds.example.com/xrpc/a%20b", want: "https://pds.example.com/xrpc/a%20b"},
		{name: "relative rejected", url: "/xrpc/x", reject: true},
		{name: "empty rejected", url: "", reject: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			proof, err := prover.Proof(http.MethodGet, test.url, "", "")
			if test.reject {
				if err == nil {
					t.Fatalf("expected %q to be rejected", test.url)
				}
				return
			}
			if err != nil {
				t.Fatalf("Proof: %v", err)
			}
			_, claims, _ := splitProof(t, proof)
			if claims["htu"] != test.want {
				t.Errorf("htu = %v, want %v", claims["htu"], test.want)
			}
		})
	}
}

func TestProofRejectsInvalidCalls(t *testing.T) {
	var nilProver *Prover
	if _, err := nilProver.Proof(http.MethodGet, "https://pds.example.com/x", "", ""); err == nil {
		t.Error("expected a nil prover to be rejected")
	}
	prover := mustProver(t, mustKey(t))
	if _, err := prover.Proof("", "https://pds.example.com/x", "", ""); err == nil {
		t.Error("expected an empty method to be rejected")
	}
	if _, err := prover.Proof(http.MethodGet, "https://pds.example.com/x", "nonce", ""); err != nil {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestProverNonceCache(t *testing.T) {
	prover := mustProver(t, mustKey(t))
	if got := prover.Nonce("https://a.example.com"); got != "" {
		t.Errorf("empty cache returned %q", got)
	}

	prover.SetNonce("https://a.example.com", "nonce-a")
	prover.SetNonce("https://b.example.com", "nonce-b")
	if got := prover.Nonce("https://a.example.com"); got != "nonce-a" {
		t.Errorf("a = %q", got)
	}
	if got := prover.Nonce("https://b.example.com"); got != "nonce-b" {
		t.Errorf("b = %q", got)
	}
	if got := prover.Nonce("https://c.example.com"); got != "" {
		t.Errorf("c = %q, want empty", got)
	}

	// Origins are matched case-insensitively and without a trailing slash.
	if got := prover.Nonce("https://A.example.com/"); got != "nonce-a" {
		t.Errorf("normalized lookup = %q", got)
	}

	// Empty values never overwrite a cached nonce.
	prover.SetNonce("https://a.example.com", "")
	prover.SetNonce("", "ignored")
	if got := prover.Nonce("https://a.example.com"); got != "nonce-a" {
		t.Errorf("a after empty set = %q", got)
	}
	if got := prover.Nonce(""); got != "" {
		t.Errorf("originless nonce = %q", got)
	}

	var nilProver *Prover
	nilProver.SetNonce("https://a.example.com", "x")
	if got := nilProver.Nonce("https://a.example.com"); got != "" {
		t.Errorf("nil prover nonce = %q", got)
	}

	// Concurrent proofs and nonce updates must be race-free.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			if _, err := prover.Proof(http.MethodGet, "https://a.example.com/x", prover.Nonce("https://a.example.com"), "token"); err != nil {
				t.Errorf("Proof: %v", err)
			}
		}()
		go func() {
			defer wg.Done()
			prover.SetNonce("https://a.example.com", "rotating")
		}()
	}
	wg.Wait()
}

func TestExtractNonce(t *testing.T) {
	t.Run("absent", func(t *testing.T) {
		nonce, ok, err := ExtractNonce(http.Header{})
		if nonce != "" || ok || err != nil {
			t.Fatalf("nonce = %q, ok = %v, err = %v", nonce, ok, err)
		}
	})
	t.Run("nil header", func(t *testing.T) {
		nonce, ok, err := ExtractNonce(nil)
		if nonce != "" || ok || err != nil {
			t.Fatalf("nonce = %q, ok = %v, err = %v", nonce, ok, err)
		}
	})
	t.Run("single", func(t *testing.T) {
		header := http.Header{}
		header.Set("DPoP-Nonce", "abc")
		nonce, ok, err := ExtractNonce(header)
		if nonce != "abc" || !ok || err != nil {
			t.Fatalf("nonce = %q, ok = %v, err = %v", nonce, ok, err)
		}
	})
	t.Run("trimmed", func(t *testing.T) {
		header := http.Header{}
		header.Set("DPoP-Nonce", "  abc \t")
		nonce, ok, err := ExtractNonce(header)
		if nonce != "abc" || !ok || err != nil {
			t.Fatalf("nonce = %q, ok = %v, err = %v", nonce, ok, err)
		}
	})
	t.Run("duplicate rejected", func(t *testing.T) {
		header := http.Header{}
		header.Add("DPoP-Nonce", "one")
		header.Add("DPoP-Nonce", "two")
		if _, ok, err := ExtractNonce(header); err == nil || ok {
			t.Fatalf("ambiguous header must fail, ok = %v, err = %v", ok, err)
		}
	})
	t.Run("empty rejected", func(t *testing.T) {
		header := http.Header{}
		header.Set("DPoP-Nonce", "   ")
		if _, ok, err := ExtractNonce(header); err == nil || ok {
			t.Fatalf("empty header must fail, ok = %v, err = %v", ok, err)
		}
	})
	t.Run("control characters rejected", func(t *testing.T) {
		for _, value := range []string{"a\nb", "a\rb", "a\x00b", "a\x7fb"} {
			header := http.Header{}
			header.Set("DPoP-Nonce", value)
			if _, ok, err := ExtractNonce(header); err == nil || ok {
				t.Fatalf("value %q must fail, ok = %v, err = %v", value, ok, err)
			}
		}
	})
}

func TestIsNonceError(t *testing.T) {
	tests := []struct {
		name    string
		status  int
		wwwAuth string
		errName string
		want    bool
	}{
		{name: "401 error name", status: http.StatusUnauthorized, errName: "use_dpop_nonce", want: true},
		{name: "400 error name", status: http.StatusBadRequest, errName: "use_dpop_nonce", want: true},
		{name: "quoted challenge", status: http.StatusUnauthorized, wwwAuth: `DPoP error="use_dpop_nonce"`, want: true},
		{name: "unquoted challenge", status: http.StatusUnauthorized, wwwAuth: `DPoP error=use_dpop_nonce`, want: true},
		{name: "challenge with description", status: http.StatusUnauthorized, wwwAuth: `DPoP error="use_dpop_nonce", error_description="nonce required"`, want: true},
		{name: "other challenge", status: http.StatusUnauthorized, wwwAuth: `DPoP error="invalid_token"`, want: false},
		{name: "no signal", status: http.StatusUnauthorized, want: false},
		{name: "other error name", status: http.StatusUnauthorized, errName: "AuthenticationRequired", want: false},
		{name: "wrong status", status: http.StatusForbidden, errName: "use_dpop_nonce", want: false},
		{name: "success status", status: http.StatusOK, errName: "use_dpop_nonce", want: false},
		{name: "server error", status: http.StatusInternalServerError, wwwAuth: `DPoP error="use_dpop_nonce"`, want: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := IsNonceError(test.status, test.wwwAuth, test.errName); got != test.want {
				t.Errorf("IsNonceError(%d, %q, %q) = %v, want %v", test.status, test.wwwAuth, test.errName, got, test.want)
			}
		})
	}
}

func TestErrNonceRequiredIsDistinct(t *testing.T) {
	if errors.Is(ErrNonceRequired, http.ErrNotSupported) {
		t.Error("ErrNonceRequired unexpectedly matches another error")
	}
}

// TestSignES256LowSVerifies checks that the exported ES256 signer produces a
// 64-byte low-S signature that plain crypto/ecdsa can verify, so other packages
// can sign JWTs without duplicating the raw signature encoding.
func TestSignES256LowSVerifies(t *testing.T) {
	key := mustKey(t)
	signingInput := "eyJhbGciOiJFUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiJkaWQ6cGxjOmFsaWNlIn0"

	signature, err := SignES256(key, signingInput)
	if err != nil {
		t.Fatalf("SignES256: %v", err)
	}
	if len(signature) != 64 {
		t.Fatalf("signature is %d bytes, want 64", len(signature))
	}

	r := new(big.Int).SetBytes(signature[:32])
	s := new(big.Int).SetBytes(signature[32:])
	halfN := new(big.Int).Rsh(elliptic.P256().Params().N, 1)
	if s.Cmp(halfN) > 0 {
		t.Fatalf("signature S is high: %x", s)
	}

	digest := sha256.Sum256([]byte(signingInput))
	if !ecdsa.Verify(&key.PublicKey, digest[:], r, s) {
		t.Fatal("signature does not verify against the signing key")
	}

	other, err := SignES256(key, signingInput)
	if err != nil {
		t.Fatalf("SignES256: %v", err)
	}
	if len(other) != 64 || string(other) == string(signature) {
		t.Fatal("two signatures of the same input are identical, want fresh randomness")
	}

	if _, err := SignES256(nil, signingInput); err == nil {
		t.Fatal("SignES256 with a nil key: want an error")
	}
	p384, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatalf("generate P-384 key: %v", err)
	}
	if _, err := SignES256(p384, signingInput); err == nil {
		t.Fatal("SignES256 with a P-384 key: want an error")
	}
}

// TestPublicJWKCoordinates checks the exported public JWK carries the key's
// fixed-width coordinates and never the private scalar.
func TestPublicJWKCoordinates(t *testing.T) {
	key := mustKey(t)
	jwk := PublicJWK(key)
	if jwk.Kty != "EC" || jwk.Crv != "P-256" {
		t.Fatalf("jwk = %+v", jwk)
	}
	wantX := base64.RawURLEncoding.EncodeToString(key.X.FillBytes(make([]byte, 32)))
	wantY := base64.RawURLEncoding.EncodeToString(key.Y.FillBytes(make([]byte, 32)))
	if jwk.X != wantX || jwk.Y != wantY {
		t.Fatalf("jwk coordinates = %q/%q, want %q/%q", jwk.X, jwk.Y, wantX, wantY)
	}

	if got := PublicJWK(nil); got != (JWK{}) {
		t.Fatalf("PublicJWK(nil) = %+v, want zero JWK", got)
	}
	p384, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatalf("generate P-384 key: %v", err)
	}
	if got := PublicJWK(p384); got != (JWK{}) {
		t.Fatalf("PublicJWK(p384) = %+v, want zero JWK", got)
	}
}

// enclaveSigner behaves like a Secure Enclave or Android Keystore key: it
// hands out the public JWK and signs digests, but the private scalar never
// leaves it. highS makes it return the non-canonical signature form those
// platform APIs are allowed to produce.
type enclaveSigner struct {
	key   *ecdsa.PrivateKey
	highS bool
	signs int
}

func (s *enclaveSigner) PublicJWK() JWK { return PublicJWK(s.key) }

func (s *enclaveSigner) Sign(digest []byte) ([]byte, error) {
	r, sValue, err := ecdsa.Sign(rand.Reader, s.key, digest)
	if err != nil {
		return nil, err
	}
	if s.highS {
		sValue = new(big.Int).Sub(elliptic.P256().Params().N, sValue)
	}
	raw := make([]byte, 64)
	r.FillBytes(raw[:32])
	sValue.FillBytes(raw[32:])
	s.signs++
	return raw, nil
}

// staticSigner publishes a fixed JWK and returns fixed bytes from Sign, so
// construction and proof-time validation can be tested separately.
type staticSigner struct {
	jwk JWK
	sig []byte
	err error
}

func (s staticSigner) PublicJWK() JWK { return s.jwk }

func (s staticSigner) Sign([]byte) ([]byte, error) { return s.sig, s.err }

// verifyProofWithHeaderJWK verifies a proof with only the public key carried
// in its header, the way an authorization server does, and returns r and s.
func verifyProofWithHeaderJWK(t *testing.T, proof string) (*big.Int, *big.Int) {
	t.Helper()
	parts := strings.Split(proof, ".")
	if len(parts) != 3 {
		t.Fatalf("proof has %d segments, want 3", len(parts))
	}
	header := decodeSegment(t, parts[0])
	published, ok := header["jwk"].(map[string]any)
	if !ok {
		t.Fatalf("proof header carries no jwk: %v", header)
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
		t.Fatal("proof signature does not verify against the header JWK")
	}
	return r, s
}

func wantLowS(t *testing.T, value *big.Int) {
	t.Helper()
	if halfN := new(big.Int).Rsh(elliptic.P256().Params().N, 1); value.Cmp(halfN) > 0 {
		t.Fatalf("signature S is not low-S: %x", value)
	}
}

func TestNewProverWithSignerCustomSigner(t *testing.T) {
	key := mustKey(t)
	signer := &enclaveSigner{key: key}
	prover, err := NewProverWithSigner(signer)
	if err != nil {
		t.Fatalf("NewProverWithSigner: %v", err)
	}

	proof, err := prover.Proof(http.MethodPost, "https://pds.example.com/xrpc/x", "nonce-1", "access-token")
	if err != nil {
		t.Fatalf("Proof: %v", err)
	}
	if signer.signs != 1 {
		t.Fatalf("signer was called %d times, want 1", signer.signs)
	}

	// The header must publish exactly the signer's public key.
	header := decodeSegment(t, strings.Split(proof, ".")[0])
	published, _ := header["jwk"].(map[string]any)
	want := diagJWK(t, signer.PublicJWK())
	for name, value := range want {
		if published[name] != value {
			t.Fatalf("header jwk %s = %v, want %v", name, published[name], value)
		}
	}
	if _, leaked := published["d"]; leaked {
		t.Fatal("the header must never carry the private scalar")
	}

	_, s := verifyProofWithHeaderJWK(t, proof)
	wantLowS(t, s)
}

// diagJWK renders a JWK as the decoded header map carries it, for comparison.
func diagJWK(t *testing.T, jwk JWK) map[string]any {
	t.Helper()
	raw, err := json.Marshal(jwk)
	if err != nil {
		t.Fatalf("marshal jwk: %v", err)
	}
	decoded := map[string]any{}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("decode jwk: %v", err)
	}
	return decoded
}

// TestNewProverWithSignerMatchesNewProver pins the software signer to the
// existing prover: the signed header (and so the published JWK) is byte
// identical and both proofs verify.
func TestNewProverWithSignerMatchesNewProver(t *testing.T) {
	key := mustKey(t)
	plain := mustProver(t, key)
	wrapped, err := NewProverWithSigner(PrivateKeySigner{Key: key})
	if err != nil {
		t.Fatalf("NewProverWithSigner: %v", err)
	}
	if got, want := wrapped.jwk, plain.jwk; got != want {
		t.Fatalf("signer jwk = %+v, want %+v", got, want)
	}
	wrappedJWK := (PrivateKeySigner{Key: key}).PublicJWK()
	if wrappedJWK != PublicJWK(key) {
		t.Fatalf("PrivateKeySigner.PublicJWK() = %+v, want %+v", wrappedJWK, PublicJWK(key))
	}

	plainProof, err := plain.Proof(http.MethodPost, "https://pds.example.com/xrpc/x", "", "")
	if err != nil {
		t.Fatalf("Proof: %v", err)
	}
	wrappedProof, err := wrapped.Proof(http.MethodPost, "https://pds.example.com/xrpc/x", "", "")
	if err != nil {
		t.Fatalf("Proof: %v", err)
	}
	if got, want := strings.Split(wrappedProof, ".")[0], strings.Split(plainProof, ".")[0]; got != want {
		t.Fatalf("signer proof header = %q, want byte-identical to %q", got, want)
	}
	verifyProofWithHeaderJWK(t, plainProof)
	verifyProofWithHeaderJWK(t, wrappedProof)
}

func TestProverNormalizesHighSSignature(t *testing.T) {
	signer := &enclaveSigner{key: mustKey(t), highS: true}
	prover, err := NewProverWithSigner(signer)
	if err != nil {
		t.Fatalf("NewProverWithSigner: %v", err)
	}

	for i := 0; i < 8; i++ {
		proof, err := prover.Proof(http.MethodGet, "https://pds.example.com/xrpc/x", "", "")
		if err != nil {
			t.Fatalf("Proof: %v", err)
		}
		_, s := verifyProofWithHeaderJWK(t, proof)
		wantLowS(t, s)
	}
	if signer.signs != 8 {
		t.Fatalf("signer was called %d times, want 8", signer.signs)
	}
}

// coordinate renders one fixed-width base64url P-256 coordinate.
func coordinate(value byte) string {
	return base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{value}, 32))
}

func TestNewProverWithSignerRejectsBadSigners(t *testing.T) {
	key := mustKey(t)
	p384, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatalf("generate P-384 key: %v", err)
	}

	tests := []struct {
		name   string
		signer Signer
	}{
		{name: "nil", signer: nil},
		{name: "zero software signer", signer: PrivateKeySigner{}},
		{name: "non P-256 software key", signer: PrivateKeySigner{Key: p384}},
		{name: "zero jwk", signer: staticSigner{}},
		{name: "wrong key type", signer: staticSigner{jwk: JWK{Kty: "RSA", Crv: "P-256", X: PublicJWK(key).X, Y: PublicJWK(key).Y}}},
		{name: "wrong curve", signer: staticSigner{jwk: JWK{Kty: "EC", Crv: "P-384", X: PublicJWK(key).X, Y: PublicJWK(key).Y}}},
		{name: "short coordinate", signer: staticSigner{jwk: JWK{Kty: "EC", Crv: "P-256", X: "AQID", Y: PublicJWK(key).Y}}},
		{name: "not base64url", signer: staticSigner{jwk: JWK{Kty: "EC", Crv: "P-256", X: "not/base64+", Y: PublicJWK(key).Y}}},
		{name: "point not on the curve", signer: staticSigner{jwk: JWK{
			Kty: "EC",
			Crv: "P-256",
			X:   coordinate(2),
			Y:   coordinate(3),
		}}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := NewProverWithSigner(test.signer); err == nil {
				t.Fatal("want an error")
			}
		})
	}
}

func TestProofRejectsBadSignatureEncoding(t *testing.T) {
	key := mustKey(t)
	valid := func() staticSigner {
		sig := make([]byte, 64)
		digest := sha256.Sum256(nil)
		r, sValue, err := ecdsa.Sign(rand.Reader, key, digest[:])
		if err != nil {
			t.Fatalf("sign: %v", err)
		}
		r.FillBytes(sig[:32])
		sValue.FillBytes(sig[32:])
		return staticSigner{jwk: PublicJWK(key), sig: sig}
	}

	t.Run("signer failure", func(t *testing.T) {
		signer := valid()
		signer.err = errors.New("key unavailable")
		prover, err := NewProverWithSigner(signer)
		if err != nil {
			t.Fatalf("NewProverWithSigner: %v", err)
		}
		if _, err := prover.Proof(http.MethodGet, "https://pds.example.com/x", "", ""); err == nil || !strings.Contains(err.Error(), "key unavailable") {
			t.Fatalf("error = %v, want the signer error", err)
		}
	})

	t.Run("wrong signature length", func(t *testing.T) {
		signer := valid()
		signer.sig = signer.sig[:63]
		prover, err := NewProverWithSigner(signer)
		if err != nil {
			t.Fatalf("NewProverWithSigner: %v", err)
		}
		if _, err := prover.Proof(http.MethodGet, "https://pds.example.com/x", "", ""); err == nil || !strings.Contains(err.Error(), "64") {
			t.Fatalf("error = %v, want a signature length rejection", err)
		}
	})

	t.Run("out of range signature", func(t *testing.T) {
		signer := valid()
		for i := range signer.sig {
			signer.sig[i] = 0xff
		}
		prover, err := NewProverWithSigner(signer)
		if err != nil {
			t.Fatalf("NewProverWithSigner: %v", err)
		}
		if _, err := prover.Proof(http.MethodGet, "https://pds.example.com/x", "", ""); err == nil {
			t.Fatal("want an out-of-range signature to be rejected")
		}
	})

	t.Run("valid signature", func(t *testing.T) {
		prover, err := NewProverWithSigner(valid())
		if err != nil {
			t.Fatalf("NewProverWithSigner: %v", err)
		}
		if _, err := prover.Proof(http.MethodGet, "https://pds.example.com/x", "", ""); err != nil {
			t.Fatalf("Proof: %v", err)
		}
	})
}

func TestPrivateKeySignerSignValidation(t *testing.T) {
	key := mustKey(t)
	digest := sha256.Sum256([]byte("input"))

	signature, err := PrivateKeySigner{Key: key}.Sign(digest[:])
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	verifyRawES256(t, &key.PublicKey, digest[:], signature)

	if _, err := (PrivateKeySigner{Key: key}).Sign(nil); err == nil {
		t.Fatal("want a nil digest to be rejected")
	}
	if _, err := (PrivateKeySigner{Key: key}).Sign(digest[:16]); err == nil {
		t.Fatal("want a short digest to be rejected")
	}
	if _, err := (PrivateKeySigner{}).Sign(digest[:]); err == nil {
		t.Fatal("want a nil key to be rejected")
	}
}

// verifyRawES256 checks a raw R||S signature against a public key.
func verifyRawES256(t *testing.T, pub *ecdsa.PublicKey, digest, signature []byte) {
	t.Helper()
	if len(signature) != 64 {
		t.Fatalf("signature is %d bytes, want 64", len(signature))
	}
	r := new(big.Int).SetBytes(signature[:32])
	s := new(big.Int).SetBytes(signature[32:])
	if !ecdsa.Verify(pub, digest, r, s) {
		t.Fatal("signature does not verify")
	}
}

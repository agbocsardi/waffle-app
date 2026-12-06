package dpop

import (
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
	if err := validateKey(parsed); err != nil {
		t.Errorf("validateKey(parsed) = %v", err)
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
	before := time.Now().Unix()
	proof, err := prover.Proof(http.MethodPost, rawURL, "nonce-1", "access-token")
	if err != nil {
		t.Fatalf("Proof: %v", err)
	}
	after := time.Now().Unix()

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
	if int64(iat) < before || int64(iat) > after {
		t.Errorf("iat = %d, want within [%d, %d]", int64(iat), before, after)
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

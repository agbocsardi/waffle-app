package httpsig

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"math/big"
	"net/http"
	"strings"
	"testing"
)

// Fixed test key: SHA-256("waffle-app httpsig test key") treated as a P-256
// scalar. The compressed public key and did:key below were derived
// independently with OpenSSL and a standalone base58btc implementation.
const (
	testKeyHex  = "13408069412f4caa28b576399f0e4ada8abb38e36a38a9761a259d1a934465ef"
	testKeyID   = "did:key:zDnaegV3mZo8Efd9QDTUZMMskYYHyQHPXFhnyQb3RRjCX8CXi"
	otherKeyHex = "072d8e8044e79d9e95bd7ed0af4a749956e730b87000729030783f7860e3ae58"

	exchangeAuth = "Bearer eyJhbGciOiJFUzI1NiJ9.eyJzdWIiOiJkaWQ6cGxjOmRpZDp3ZWI6ZXhhbXBsZS5jb20ifQ.c2ln"
	spaceAuth    = "ATPROTO-SPACE abc123"
	spaceAud     = "did:plc:audienceexample000000000"

	exchangeInput = `("authorization");keyid="` + testKeyID + `"`
	spaceInput    = `("authorization" "atproto-space-audience")`

	exchangeBase = `"authorization": ` + exchangeAuth + "\n" +
		`"@signature-params": ` + exchangeInput
	spaceBase = `"authorization": ` + spaceAuth + "\n" +
		`"atproto-space-audience": ` + spaceAud + "\n" +
		`"@signature-params": ` + spaceInput
)

func mustKey(t *testing.T, hexScalar string) *ecdsa.PrivateKey {
	t.Helper()
	d, ok := new(big.Int).SetString(hexScalar, 16)
	if !ok {
		t.Fatalf("bad scalar %q", hexScalar)
	}
	key, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), d.FillBytes(make([]byte, 32)))
	if err != nil {
		t.Fatalf("parse key: %v", err)
	}
	return key
}

func mustSigner(t *testing.T, key *ecdsa.PrivateKey) *Signer {
	t.Helper()
	s, err := NewSigner(key)
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	return s
}

func newRequest(auth string, audiences ...string) *http.Request {
	req, _ := http.NewRequest(http.MethodGet, "https://relay.example/xrpc/com.atproto.space.getBlob", nil)
	if auth != "" {
		req.Header.Set(authorizationHeader, auth)
	}
	for _, aud := range audiences {
		req.Header.Add(audienceHeader, aud)
	}
	return req
}

// verification is what an independent verifier sees on the wire.
type verification struct {
	base, input string
	raw         []byte
	header      string
}

func signAndInspect(t *testing.T, s *Signer, req *http.Request) verification {
	t.Helper()
	if err := s.Sign(req); err != nil {
		t.Fatalf("Sign: %v", err)
	}

	header := req.Header.Get("Signature")
	input := req.Header.Get("Signature-Input")
	const label = "atproto-space="
	if !strings.HasPrefix(input, label) {
		t.Fatalf("Signature-Input %q lacks %q prefix", input, label)
	}
	if !strings.HasPrefix(header, label+":") || !strings.HasSuffix(header, ":") {
		t.Fatalf("Signature %q is not of the form atproto-space=:b64:", header)
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSuffix(strings.TrimPrefix(header, label+":"), ":"))
	if err != nil {
		t.Fatalf("decode signature: %v", err)
	}

	base := reconstructBase(req)
	return verification{base: base, input: strings.TrimPrefix(input, label), raw: raw, header: header}
}

// reconstructBase rebuilds the signature base from request headers alone.
func reconstructBase(req *http.Request) string {
	auth := strings.Trim(req.Header.Get(authorizationHeader), " \t")
	params := strings.TrimPrefix(req.Header.Get("Signature-Input"), signatureLabel+"=")
	var b strings.Builder
	b.WriteString(`"authorization": ` + auth + "\n")
	if aud := req.Header.Get(audienceHeader); aud != "" {
		b.WriteString(`"atproto-space-audience": ` + strings.Trim(aud, " \t") + "\n")
	}
	b.WriteString(`"@signature-params": ` + params)
	return b.String()
}

func verifyRaw(pub *ecdsa.PublicKey, base string, raw []byte) bool {
	if len(raw) != 64 {
		return false
	}
	digest := sha256.Sum256([]byte(base))
	r := new(big.Int).SetBytes(raw[:32])
	s := new(big.Int).SetBytes(raw[32:])
	return ecdsa.Verify(pub, digest[:], r, s)
}

func TestKeyIDDerivedFromPublicKey(t *testing.T) {
	s := mustSigner(t, mustKey(t, testKeyHex))
	if got := s.KeyID(); got != testKeyID {
		t.Fatalf("KeyID() = %q, want %q", got, testKeyID)
	}
	if !strings.HasPrefix(s.KeyID(), "did:key:zDn") {
		t.Fatalf("KeyID() = %q, want did:key:zDn... (p256-pub multicodec)", s.KeyID())
	}
}

func TestNewSignerRejectsInvalidKeys(t *testing.T) {
	if _, err := NewSigner(nil); err == nil {
		t.Fatal("NewSigner(nil) succeeded, want error")
	}
	p384, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatalf("generate P-384 key: %v", err)
	}
	if _, err := NewSigner(p384); err == nil {
		t.Fatal("NewSigner(P-384) succeeded, want error")
	}
	nilCoords := &ecdsa.PrivateKey{PublicKey: ecdsa.PublicKey{Curve: elliptic.P256()}}
	if _, err := NewSigner(nilCoords); err == nil {
		t.Fatal("NewSigner(nil coordinates) succeeded, want error")
	}
	offCurve := mustKey(t, testKeyHex)
	offCurve.X = big.NewInt(1)
	offCurve.Y = big.NewInt(2)
	if _, err := NewSigner(offCurve); err == nil {
		t.Fatal("NewSigner(off-curve) succeeded, want error")
	}
	mismatched := mustKey(t, testKeyHex)
	other := mustKey(t, otherKeyHex)
	mismatched.PublicKey = other.PublicKey
	if _, err := NewSigner(mismatched); err == nil {
		t.Fatal("NewSigner(mismatched public key) succeeded, want error")
	}
}

func TestSignExchangeGolden(t *testing.T) {
	s := mustSigner(t, mustKey(t, testKeyHex))
	req := newRequest(exchangeAuth)

	v := signAndInspect(t, s, req)

	if v.base != exchangeBase {
		t.Fatalf("signature base:\n got %q\nwant %q", v.base, exchangeBase)
	}
	if v.input != exchangeInput {
		t.Fatalf("Signature-Input params = %q, want %q", v.input, exchangeInput)
	}
	if len(v.raw) != 64 {
		t.Fatalf("raw signature length = %d, want 64", len(v.raw))
	}
	if !verifyRaw(&s.key.PublicKey, exchangeBase, v.raw) {
		t.Fatal("independent ecdsa.Verify rejected exchange signature")
	}
}

func TestSignSpaceReadGolden(t *testing.T) {
	s := mustSigner(t, mustKey(t, testKeyHex))
	req := newRequest(spaceAuth, spaceAud)

	v := signAndInspect(t, s, req)

	if v.base != spaceBase {
		t.Fatalf("signature base:\n got %q\nwant %q", v.base, spaceBase)
	}
	if v.input != spaceInput {
		t.Fatalf("Signature-Input params = %q, want %q", v.input, spaceInput)
	}
	if len(v.raw) != 64 {
		t.Fatalf("raw signature length = %d, want 64", len(v.raw))
	}
	if !verifyRaw(&s.key.PublicKey, spaceBase, v.raw) {
		t.Fatal("independent ecdsa.Verify rejected space-read signature")
	}
}

func TestSignatureIsRawLowSAndAlwaysVerifies(t *testing.T) {
	s := mustSigner(t, mustKey(t, testKeyHex))
	halfN := new(big.Int).Rsh(elliptic.P256().Params().N, 1)

	for i := 0; i < 200; i++ {
		req := newRequest(spaceAuth, spaceAud)
		v := signAndInspect(t, s, req)

		if len(v.raw) != 64 {
			t.Fatalf("iteration %d: raw signature length = %d, want 64", i, len(v.raw))
		}
		sVal := new(big.Int).SetBytes(v.raw[32:])
		if sVal.Cmp(halfN) > 0 {
			t.Fatalf("iteration %d: high-S signature (s > N/2)", i)
		}
		if !verifyRaw(&s.key.PublicKey, spaceBase, v.raw) {
			t.Fatalf("iteration %d: signature does not verify", i)
		}
	}
}

func TestWrongKeyFailsVerification(t *testing.T) {
	signer := mustSigner(t, mustKey(t, testKeyHex))
	other := mustKey(t, otherKeyHex)

	for _, tc := range []struct {
		name string
		req  *http.Request
		base string
	}{
		{"exchange", newRequest(exchangeAuth), exchangeBase},
		{"space", newRequest(spaceAuth, spaceAud), spaceBase},
	} {
		v := signAndInspect(t, signer, tc.req)
		if verifyRaw(&other.PublicKey, tc.base, v.raw) {
			t.Fatalf("%s: signature verified under the wrong key", tc.name)
		}
	}
}

func TestTamperedHeadersFailVerification(t *testing.T) {
	s := mustSigner(t, mustKey(t, testKeyHex))
	pub := &s.key.PublicKey

	t.Run("authorization", func(t *testing.T) {
		v := signAndInspect(t, s, newRequest(exchangeAuth))
		tampered := strings.Replace(exchangeAuth, "c2ln", "c2lnX", 1)
		base := strings.Replace(v.base, exchangeAuth, tampered, 1)
		if verifyRaw(pub, base, v.raw) {
			t.Fatal("signature verified over tampered Authorization")
		}
		if !verifyRaw(pub, v.base, v.raw) {
			t.Fatal("sanity: untampered base must verify")
		}
	})

	t.Run("audience", func(t *testing.T) {
		v := signAndInspect(t, s, newRequest(spaceAuth, spaceAud))
		base := strings.Replace(v.base, spaceAud, spaceAud+"x", 1)
		if verifyRaw(pub, base, v.raw) {
			t.Fatal("signature verified over tampered Atproto-Space-Audience")
		}
		if !verifyRaw(pub, v.base, v.raw) {
			t.Fatal("sanity: untampered base must verify")
		}
	})
}

func TestSignRejectsInvalidRequests(t *testing.T) {
	s := mustSigner(t, mustKey(t, testKeyHex))

	tests := []struct {
		name string
		req  *http.Request
	}{
		{"nil request", nil},
		{"missing authorization", newRequest("")},
		{"empty authorization", newRequest("   ")},
		{"basic scheme", newRequest("Basic dXNlcjpwYXNz")},
		{"bearer without token", newRequest("Bearer")},
		{"bearer trailing space only", newRequest("Bearer ")},
		{"bearer internal space", newRequest("Bearer a b")},
		{"space without token", newRequest("ATPROTO-SPACE", spaceAud)},
		{"space trailing space only", newRequest("ATPROTO-SPACE ", spaceAud)},
		{"space internal space", newRequest("ATPROTO-SPACE a b", spaceAud)},
		{"lowercase bearer", newRequest("bearer token")},
		{"bearer with audience", newRequest(exchangeAuth, spaceAud)},
		{"bearer with empty audience", newRequest(exchangeAuth, "")},
		{"space without audience", newRequest(spaceAuth)},
		{"space with empty audience", newRequest(spaceAuth, "  ")},
		{"embedded CRLF in auth", newRequest(exchangeAuth + "\r\ninjected: 1")},
		{"trailing LF in auth", newRequest(exchangeAuth + "\n")},
		{"embedded CRLF in audience", newRequest(spaceAuth, spaceAud+"\r\ninjected: 1")},
		{"trailing LF in audience", newRequest(spaceAuth, spaceAud+"\n")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if err := s.Sign(tc.req); err == nil {
				t.Fatal("Sign succeeded, want error")
			}
		})
	}

	t.Run("duplicate authorization", func(t *testing.T) {
		req := newRequest(exchangeAuth)
		req.Header.Add(authorizationHeader, exchangeAuth)
		if err := s.Sign(req); err == nil {
			t.Fatal("Sign succeeded with duplicate Authorization, want error")
		}
	})

	t.Run("duplicate audience", func(t *testing.T) {
		req := newRequest(spaceAuth, spaceAud, spaceAud)
		if err := s.Sign(req); err == nil {
			t.Fatal("Sign succeeded with duplicate Atproto-Space-Audience, want error")
		}
	})
}

func TestSignTrimsHeaderValues(t *testing.T) {
	s := mustSigner(t, mustKey(t, testKeyHex))
	req := newRequest("  "+spaceAuth+"  ", "  "+spaceAud+"  ")

	v := signAndInspect(t, s, req)
	if v.base != spaceBase {
		t.Fatalf("signature base:\n got %q\nwant %q", v.base, spaceBase)
	}
	if !verifyRaw(&s.key.PublicKey, spaceBase, v.raw) {
		t.Fatal("trimmed signature does not verify")
	}
}

func TestDIDKeyVectorBase58(t *testing.T) {
	// Standard base58btc vector (from the Bitcoin base58 test vectors).
	got := base58btcEncode([]byte("hello world"))
	if got != "StV1DL6CwTryKyV" {
		t.Fatalf("base58btcEncode(%q) = %q, want StV1DL6CwTryKyV", "hello world", got)
	}
	got = base58btcEncode([]byte{0x00, 0x00, 0x28, 0x7f, 0xb4, 0xcd})
	if got != "11233QC4" {
		t.Fatalf("base58btcEncode leading zeros = %q, want 11233QC4", got)
	}
	if got := didKey(mustKey(t, testKeyHex)); got != testKeyID {
		t.Fatalf("didKey = %q, want %q", got, testKeyID)
	}
}

package session

import (
	"bytes"
	"testing"
)

func testSealer(t *testing.T) *Sealer {
	t.Helper()
	sealer, err := NewSealer(bytes.Repeat([]byte{0x2a}, SealerKeySize))
	if err != nil {
		t.Fatalf("NewSealer: %v", err)
	}
	return sealer
}

func TestNewSealerRequires32ByteKey(t *testing.T) {
	for _, size := range []int{0, 16, 24, 31, 33, 64} {
		if _, err := NewSealer(bytes.Repeat([]byte{1}, size)); err == nil {
			t.Errorf("NewSealer with %d bytes: want error, got nil", size)
		}
	}
	if _, err := NewSealer(nil); err == nil {
		t.Error("NewSealer(nil): want error, got nil")
	}
}

func TestSealerRoundTrip(t *testing.T) {
	sealer := testSealer(t)
	aad := AccountAAD("did:plc:alice", "https://pds-a.example.com", accessJWTColumn)

	blob, err := sealer.Seal([]byte("access-jwt"), aad)
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	if len(blob) != 1+sealerNonceSize+len("access-jwt")+16 {
		t.Fatalf("sealed length = %d, want %d", len(blob), 1+sealerNonceSize+len("access-jwt")+16)
	}
	if blob[0] != sealerVersion {
		t.Fatalf("version byte = %d, want %d", blob[0], sealerVersion)
	}
	if bytes.Contains(blob, []byte("access-jwt")) {
		t.Fatal("sealed blob contains the plaintext")
	}

	got, err := sealer.Open(blob, aad)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if string(got) != "access-jwt" {
		t.Fatalf("Open = %q, want %q", got, "access-jwt")
	}

	empty, err := sealer.Seal(nil, aad)
	if err != nil {
		t.Fatalf("Seal(nil): %v", err)
	}
	if plain, err := sealer.Open(empty, aad); err != nil || len(plain) != 0 {
		t.Fatalf("Open(empty) = %q, %v", plain, err)
	}
}

func TestSealerUsesFreshNonce(t *testing.T) {
	sealer := testSealer(t)
	aad := AccountAAD("did:plc:alice", "https://pds-a.example.com", accessJWTColumn)

	first, err := sealer.Seal([]byte("same"), aad)
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	second, err := sealer.Seal([]byte("same"), aad)
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	if bytes.Equal(first, second) {
		t.Fatal("two seals of the same plaintext are identical: nonce is not fresh")
	}
	if bytes.Equal(first[1:1+sealerNonceSize], second[1:1+sealerNonceSize]) {
		t.Fatal("two seals reused the same nonce")
	}
}

func TestSealerRejectsTampering(t *testing.T) {
	sealer := testSealer(t)
	aad := AccountAAD("did:plc:alice", "https://pds-a.example.com", accessJWTColumn)
	blob, err := sealer.Seal([]byte("refresh-jwt"), aad)
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}

	cases := []struct {
		name   string
		mutate func([]byte) []byte
	}{
		{"version", func(b []byte) []byte { out := clone(b); out[0] = 0x02; return out }},
		{"nonce", func(b []byte) []byte { out := clone(b); out[1] ^= 0xff; return out }},
		{"ciphertext", func(b []byte) []byte { out := clone(b); out[len(out)-1] ^= 0xff; return out }},
		{"truncated", func(b []byte) []byte { return clone(b[:len(b)-1]) }},
		{"empty", func([]byte) []byte { return nil }},
		{"tag only", func(b []byte) []byte { return clone(b[:1+sealerNonceSize]) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := sealer.Open(tc.mutate(blob), aad); err == nil {
				t.Fatalf("Open accepted a tampered blob (%s)", tc.name)
			}
		})
	}
}

func TestSealerRejectsWrongAAD(t *testing.T) {
	sealer := testSealer(t)
	const (
		did = "did:plc:alice"
		pds = "https://pds-a.example.com"
	)
	blob, err := sealer.Seal([]byte("access-jwt"), AccountAAD(did, pds, accessJWTColumn))
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}

	other := map[string]string{
		"other did":       AccountAAD("did:plc:bob", pds, accessJWTColumn),
		"other pds":       AccountAAD(did, "https://pds-b.example.com", accessJWTColumn),
		"other column":    AccountAAD(did, pds, refreshJWTColumn),
		"empty aad":       "",
		"prefix only":     sealerAADPrefix,
		"did prefix only": sealerAADPrefix + did,
	}
	for name, aad := range other {
		if _, err := sealer.Open(blob, aad); err == nil {
			t.Errorf("Open accepted the wrong associated data (%s)", name)
		}
	}
}

func TestAccountAADIsUnambiguous(t *testing.T) {
	// Shifting bytes between fields must change the associated data, otherwise a
	// DID/PDS/column swap could authenticate.
	if AccountAAD("did:plc:a", "https://pds.x", "c") == AccountAAD("did:plc:a\x00https://pds.x", "", "c") {
		t.Fatal("AccountAAD is ambiguous across field boundaries")
	}
	if AccountAAD("did:plc:a", "https://pds.x", "col") == AccountAAD("did:plc:a", "https://pds.x\x00col", "") {
		t.Fatal("AccountAAD is ambiguous between pds and column")
	}
	if AccountAAD("did:plc:a", "https://pds.x", "c") != AccountAAD("did:plc:a", "https://pds.x", "c") {
		t.Fatal("AccountAAD is not deterministic")
	}
}

func TestSealerUnconfigured(t *testing.T) {
	var nilSealer *Sealer
	if _, err := nilSealer.Seal([]byte("x"), ""); err == nil {
		t.Error("nil Sealer.Seal: want error")
	}
	if _, err := nilSealer.Open([]byte("x"), ""); err == nil {
		t.Error("nil Sealer.Open: want error")
	}
	var empty Sealer
	if _, err := empty.Seal([]byte("x"), ""); err == nil {
		t.Error("zero Sealer.Seal: want error")
	}
	if _, err := empty.Open([]byte("x"), ""); err == nil {
		t.Error("zero Sealer.Open: want error")
	}
}

func clone(b []byte) []byte {
	return append([]byte(nil), b...)
}

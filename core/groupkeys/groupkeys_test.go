package groupkeys

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func TestGenerateKeyPairAndKeyID(t *testing.T) {
	now := time.Date(2026, 12, 17, 18, 0, 0, 0, time.UTC)
	kp, err := GenerateKeyPair(now)
	if err != nil {
		t.Fatalf("GenerateKeyPair: %v", err)
	}
	pub := kp.PublicKey()
	if len(pub) != HybridPublicKeySize {
		t.Fatalf("PublicKey len = %d, want %d", len(pub), HybridPublicKeySize)
	}
	if len(kp.KeyID) != 32 {
		t.Fatalf("KeyID = %q (len %d), want 32-char lowercase hex", kp.KeyID, len(kp.KeyID))
	}
	if kp.Algorithm != SchemeHybridMlKem768X25519V1 {
		t.Fatalf("Algorithm = %q", kp.Algorithm)
	}
	if err := VerifyPublicKey(kp.KeyID, kp.Algorithm, pub); err != nil {
		t.Fatalf("VerifyPublicKey: %v", err)
	}
	if err := VerifyPublicKey("00000000000000000000000000000000", kp.Algorithm, pub); err == nil {
		t.Fatal("VerifyPublicKey accepted mismatched keyId")
	}
	if err := VerifyPublicKey(kp.KeyID, kp.Algorithm, pub[:32]); err == nil {
		t.Fatal("VerifyPublicKey accepted truncated publicKey")
	}
}

func TestWrapUnwrapCEKRoundTripAndRotation(t *testing.T) {
	now := time.Date(2026, 12, 17, 18, 0, 0, 0, time.UTC)
	alice, err := GenerateKeyPair(now)
	if err != nil {
		t.Fatalf("alice key: %v", err)
	}
	bobOld, err := GenerateKeyPair(now)
	if err != nil {
		t.Fatalf("bob old key: %v", err)
	}
	bobNew, err := GenerateKeyPair(now.Add(time.Hour))
	if err != nil {
		t.Fatalf("bob new key: %v", err)
	}
	charlie, err := GenerateKeyPair(now)
	if err != nil {
		t.Fatalf("charlie key: %v", err)
	}

	ctx := WrapContext{
		SpaceURI:  "at://did:plc:group1/space/app.sippy.temp.conversation/3k7x2ab3cd4ef",
		AuthorDID: "did:plc:alice",
		RKey:      "3k7x2ab3cd4ff",
	}
	cek := bytes.Repeat([]byte{0xab}, 32)

	envJSON, err := WrapCEK(ctx, cek, []Recipient{
		{DID: "did:plc:alice", KeyID: alice.KeyID, Algorithm: alice.Algorithm, PublicKey: alice.PublicKey()},
		{DID: "did:plc:bob", KeyID: bobOld.KeyID, Algorithm: bobOld.Algorithm, PublicKey: bobOld.PublicKey()},
	})
	if err != nil {
		t.Fatalf("WrapCEK: %v", err)
	}

	// Verify envelope JSON uses unpadded base64 and version 1.
	var wire struct {
		V          int    `json:"v"`
		Scheme     string `json:"scheme"`
		Recipients []struct {
			DID        string `json:"did"`
			KeyID      string `json:"keyId"`
			EphPub     string `json:"ephPub"`
			KemCt      string `json:"kemCt"`
			WrappedCek string `json:"wrappedCek"`
		} `json:"recipients"`
	}
	if err := json.Unmarshal(envJSON, &wire); err != nil {
		t.Fatalf("decode envelope: %v", err)
	}
	if wire.V != 1 || wire.Scheme != SchemeHybridMlKem768X25519V1 || len(wire.Recipients) != 2 {
		t.Fatalf("unexpected envelope header: v=%d scheme=%q recipients=%d", wire.V, wire.Scheme, len(wire.Recipients))
	}
	for _, r := range wire.Recipients {
		if bytes.Contains([]byte(r.EphPub+r.KemCt+r.WrappedCek), []byte("=")) {
			t.Fatalf("envelope base64 must be unpadded: %+v", r)
		}
	}

	// Alice unwraps her own video.
	gotAlice, err := UnwrapCEK(ctx, "did:plc:alice", []*KeyPair{alice}, envJSON)
	if err != nil {
		t.Fatalf("alice unwrap: %v", err)
	}
	if !bytes.Equal(gotAlice, cek) {
		t.Fatalf("alice CEK mismatch")
	}

	// Bob rotates his key but retains bobOld in his keyring: old video still opens!
	gotBob, err := UnwrapCEK(ctx, "did:plc:bob", []*KeyPair{bobNew, bobOld}, envJSON)
	if err != nil {
		t.Fatalf("bob unwrap after rotation: %v", err)
	}
	if !bytes.Equal(gotBob, cek) {
		t.Fatalf("bob CEK mismatch")
	}

	// Charlie (joined later / not wrapped) cannot unwrap.
	if _, err := UnwrapCEK(ctx, "did:plc:charlie", []*KeyPair{charlie}, envJSON); !errors.Is(err, ErrNoMatchingRecipient) {
		t.Fatalf("charlie error = %v, want ErrNoMatchingRecipient", err)
	}
}

func TestUnwrapRejectsContextSwapAndTampering(t *testing.T) {
	now := time.Date(2026, 12, 17, 18, 0, 0, 0, time.UTC)
	bob, err := GenerateKeyPair(now)
	if err != nil {
		t.Fatalf("bob key: %v", err)
	}
	ctx := WrapContext{
		SpaceURI:  "at://did:plc:alice/space/app.sippy.temp.conversation/3k7x2ab3cd4ef",
		AuthorDID: "did:plc:alice",
		RKey:      "3k7x2ab3cd4ff",
	}
	cek := bytes.Repeat([]byte{0x55}, 32)
	envJSON, err := WrapCEK(ctx, cek, []Recipient{
		{DID: "did:plc:bob", KeyID: bob.KeyID, Algorithm: bob.Algorithm, PublicKey: bob.PublicKey()},
	})
	if err != nil {
		t.Fatalf("WrapCEK: %v", err)
	}

	// Transplanting to another space, author, or rkey must fail authentication.
	for name, badCtx := range map[string]WrapContext{
		"wrong space":  {SpaceURI: "at://did:plc:evil/space/app.sippy.temp.conversation/3k7x2ab3cd4ef", AuthorDID: ctx.AuthorDID, RKey: ctx.RKey},
		"wrong author": {SpaceURI: ctx.SpaceURI, AuthorDID: "did:plc:evil", RKey: ctx.RKey},
		"wrong rkey":   {SpaceURI: ctx.SpaceURI, AuthorDID: ctx.AuthorDID, RKey: "3k7x2ab3cd400"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := UnwrapCEK(badCtx, "did:plc:bob", []*KeyPair{bob}, envJSON); !errors.Is(err, ErrAuth) {
				t.Fatalf("error = %v, want ErrAuth", err)
			}
		})
	}

	// Tampered kemCt or wrappedCek must fail authentication.
	var m map[string]any
	if err := json.Unmarshal(envJSON, &m); err != nil {
		t.Fatal(err)
	}
	recs := m["recipients"].([]any)
	rec0 := recs[0].(map[string]any)
	origCt := rec0["kemCt"].(string)
	if origCt[0] == 'A' {
		rec0["kemCt"] = "B" + origCt[1:]
	} else {
		rec0["kemCt"] = "A" + origCt[1:]
	}
	tampered, _ := json.Marshal(m)
	if _, err := UnwrapCEK(ctx, "did:plc:bob", []*KeyPair{bob}, tampered); !errors.Is(err, ErrAuth) {
		t.Fatalf("tampered kemCt error = %v, want ErrAuth", err)
	}
}

func TestKeyBackupRecoveryAndPassphraseRoundTrip(t *testing.T) {
	now := time.Date(2026, 12, 17, 18, 0, 0, 0, time.UTC)
	k1, err := GenerateKeyPair(now)
	if err != nil {
		t.Fatal(err)
	}
	k2, err := GenerateKeyPair(now.Add(24 * time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	userDID := "did:plc:alice"

	// 1. Recovery key mode
	recoveryKey, err := NewRecoveryKey()
	if err != nil {
		t.Fatalf("NewRecoveryKey: %v", err)
	}
	sealedRec, err := SealKeyBackupRecovery(userDID, recoveryKey, []*KeyPair{k1, k2}, now)
	if err != nil {
		t.Fatalf("SealKeyBackupRecovery: %v", err)
	}
	if sealedRec.Protection.Type != ProtectionRecoveryKeyV1 || len(sealedRec.Nonce) != 12 {
		t.Fatalf("unexpected recovery backup shape: %+v", sealedRec.Protection)
	}
	openedRec, err := OpenKeyBackupRecovery(userDID, recoveryKey, sealedRec)
	if err != nil {
		t.Fatalf("OpenKeyBackupRecovery: %v", err)
	}
	if len(openedRec) != 2 || openedRec[0].KeyID != k1.KeyID || openedRec[1].KeyID != k2.KeyID {
		t.Fatalf("opened recovery keyring mismatch: %d keys", len(openedRec))
	}
	// Wrong DID or wrong recovery key fails authentication.
	if _, err := OpenKeyBackupRecovery("did:plc:bob", recoveryKey, sealedRec); !errors.Is(err, ErrAuth) {
		t.Fatalf("wrong DID error = %v, want ErrAuth", err)
	}
	wrongKey := append([]byte{}, recoveryKey...)
	wrongKey[0] ^= 0xff
	if _, err := OpenKeyBackupRecovery(userDID, wrongKey, sealedRec); !errors.Is(err, ErrAuth) {
		t.Fatalf("wrong recovery key error = %v, want ErrAuth", err)
	}

	// Prove the restored keypair actually unwraps a CEK wrapped to k1!
	ctx := WrapContext{SpaceURI: "at://did:plc:alice/space/app.sippy.temp.conversation/3k7x2ab3cd4ef", AuthorDID: userDID, RKey: "3k7x2ab3cd4ff"}
	cek := bytes.Repeat([]byte{0x77}, 32)
	env, err := WrapCEK(ctx, cek, []Recipient{{DID: userDID, KeyID: k1.KeyID, Algorithm: k1.Algorithm, PublicKey: k1.PublicKey()}})
	if err != nil {
		t.Fatal(err)
	}
	gotCek, err := UnwrapCEK(ctx, userDID, openedRec, env)
	if err != nil || !bytes.Equal(gotCek, cek) {
		t.Fatalf("restored keyring failed to unwrap CEK: err=%v", err)
	}

	// 2. Passphrase Argon2id mode
	params := DefaultArgon2Params()
	sealedPass, err := SealKeyBackupPassphrase(userDID, "correct horse battery staple", params, []*KeyPair{k1}, now)
	if err != nil {
		t.Fatalf("SealKeyBackupPassphrase: %v", err)
	}
	if sealedPass.Protection.Type != ProtectionPassphraseArgon2idV1 {
		t.Fatalf("unexpected protection type: %q", sealedPass.Protection.Type)
	}
	openedPass, err := OpenKeyBackupPassphrase(userDID, "correct horse battery staple", sealedPass)
	if err != nil {
		t.Fatalf("OpenKeyBackupPassphrase: %v", err)
	}
	if len(openedPass) != 1 || openedPass[0].KeyID != k1.KeyID {
		t.Fatalf("opened passphrase keyring mismatch")
	}
	if _, err := OpenKeyBackupPassphrase(userDID, "wrong passphrase", sealedPass); !errors.Is(err, ErrAuth) {
		t.Fatalf("wrong passphrase error = %v, want ErrAuth", err)
	}

	// Reject weak or absurd Argon2id parameters on untrusted backups.
	weak := sealedPass
	weak.Protection.MemoryKiB = 1024
	if _, err := OpenKeyBackupPassphrase(userDID, "correct horse battery staple", weak); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("weak argon2 error = %v, want ErrInvalidInput", err)
	}
	absurd := sealedPass
	absurd.Protection.MemoryKiB = MaxArgon2MemoryKiB + 1
	if _, err := OpenKeyBackupPassphrase(userDID, "correct horse battery staple", absurd); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("absurd argon2 error = %v, want ErrInvalidInput", err)
	}
}

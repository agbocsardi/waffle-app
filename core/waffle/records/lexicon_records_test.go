package records

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"tangled.org/agbocsardi.com/sippy/core/atproto/spaces"
	"tangled.org/agbocsardi.com/sippy/core/blob"
	"tangled.org/agbocsardi.com/sippy/core/groupkeys"
	"tangled.org/agbocsardi.com/sippy/core/media"
)

func TestSettingsRecordAndResolveLatestWins(t *testing.T) {
	t1 := "2026-12-17T10:00:00Z"
	t2 := "2026-12-17T12:00:00Z"

	rec := SettingsRecord{
		Type:      CollectionSettings,
		Title:     "Ski Trip",
		Days:      []int{0, 3},
		UpdatedAt: t2,
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatalf("marshal settings: %v", err)
	}
	var got SettingsRecord
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal settings: %v", err)
	}
	if err := got.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if got.Title != "Ski Trip" || len(got.Days) != 2 || got.Days[0] != 0 || got.Days[1] != 3 {
		t.Fatalf("got = %+v", got)
	}

	// Reject bad weekday or missing updatedAt.
	bad := SettingsRecord{Type: CollectionSettings, Days: []int{7}, UpdatedAt: t2}
	if err := bad.Validate(); err == nil {
		t.Fatal("Validate accepted weekday 7")
	}

	// Latest-wins resolution across members (with deterministic DID tie-break).
	resolved, ok := ResolveSettings([]MemberSettings{
		{DID: "did:plc:alice", Record: SettingsRecord{Type: CollectionSettings, Title: "Old", Days: []int{3}, UpdatedAt: t1}},
		{DID: "did:plc:bob", Record: SettingsRecord{Type: CollectionSettings, Title: "Bob Wins Tie", Days: []int{0}, UpdatedAt: t2}},
		{DID: "did:plc:alice", Record: SettingsRecord{Type: CollectionSettings, Title: "Alice Tie", Days: []int{5}, UpdatedAt: t2}},
		{DID: "did:plc:evil", Record: SettingsRecord{Type: "wrong.type", Title: "Bad", UpdatedAt: "2099-01-01T00:00:00Z"}},
	})
	if !ok {
		t.Fatal("ResolveSettings returned ok=false")
	}
	if resolved.Title != "Bob Wins Tie" {
		t.Fatalf("resolved.Title = %q, want %q", resolved.Title, "Bob Wins Tie")
	}
}

func TestBookmarkAndReadStateRecords(t *testing.T) {
	bm := BookmarkRecord{
		Type:     CollectionBookmark,
		Space:    "at://did:plc:alice/space/app.sippy.temp.conversation/3k7x2ab3cd4ef",
		JoinedAt: "2026-12-17T18:00:00Z",
		Muted:    true,
	}
	raw, err := json.Marshal(bm)
	if err != nil {
		t.Fatal(err)
	}
	var gotBM BookmarkRecord
	if err := json.Unmarshal(raw, &gotBM); err != nil {
		t.Fatal(err)
	}
	if err := gotBM.Validate(); err != nil {
		t.Fatalf("bookmark Validate: %v", err)
	}
	if !gotBM.Muted || gotBM.Archived {
		t.Fatalf("gotBM = %+v", gotBM)
	}

	// Reject non-space URI.
	badBM := bm
	badBM.Space = "https://example.com/not-a-space"
	if err := badBM.Validate(); err == nil {
		t.Fatal("bookmark accepted non-space URI")
	}

	rs := ReadStateRecord{
		Type:       CollectionReadState,
		LastSeenAt: "2026-12-17T18:05:00Z",
	}
	rawRS, err := json.Marshal(rs)
	if err != nil {
		t.Fatal(err)
	}
	var gotRS ReadStateRecord
	if err := json.Unmarshal(rawRS, &gotRS); err != nil {
		t.Fatal(err)
	}
	if err := gotRS.Validate(); err != nil {
		t.Fatalf("readState Validate: %v", err)
	}
}

func TestKeyBackupRecordRoundTripWithGroupKeys(t *testing.T) {
	now := time.Date(2026, 12, 17, 18, 0, 0, 0, time.UTC)
	kp, err := groupkeys.GenerateKeyPair(now)
	if err != nil {
		t.Fatal(err)
	}
	recKey, err := groupkeys.NewRecoveryKey()
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := groupkeys.SealKeyBackupRecovery("did:plc:alice", recKey, []*groupkeys.KeyPair{kp}, now)
	if err != nil {
		t.Fatal(err)
	}
	rec := KeyBackupRecordFromSealed(sealed)
	if err := rec.Validate(); err != nil {
		t.Fatalf("KeyBackupRecord.Validate: %v", err)
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	var decoded KeyBackupRecord
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if err := decoded.Validate(); err != nil {
		t.Fatalf("decoded KeyBackupRecord.Validate: %v", err)
	}
	restored, err := groupkeys.OpenKeyBackupRecovery("did:plc:alice", recKey, decoded.ToSealed())
	if err != nil || len(restored) != 1 || restored[0].KeyID != kp.KeyID {
		t.Fatalf("restore via JSON round-trip failed: err=%v restored=%d", err, len(restored))
	}

	// Open union: unknown protection type decodes cleanly without failing Unmarshal.
	unknownJSON := `{"$type":"app.sippy.temp.keyBackup","protection":{"$type":"app.sippy.temp.defs#futureHsmV2"},"nonce":{"$bytes":"AAAAAAAAAAAAAAAA"},"ciphertext":{"$bytes":"BBBBBBBBBBBBBBBBBBBBBB"},"updatedAt":"2026-12-17T18:00:00Z"}`
	var unk KeyBackupRecord
	if err := json.Unmarshal([]byte(unknownJSON), &unk); err != nil {
		t.Fatalf("unmarshal unknown protection: %v", err)
	}
	if unk.Protection.Kind != BackupProtectionKindUnknown {
		t.Fatalf("Protection.Kind = %q, want unknown", unk.Protection.Kind)
	}
}

func TestDeclarationMemberKeyAndSelectActiveKey(t *testing.T) {
	now := time.Date(2026, 12, 17, 18, 0, 0, 0, time.UTC)
	pubOld, err := groupkeys.GenerateKeyPair(now)
	if err != nil {
		t.Fatal(err)
	}
	pubNew, err := groupkeys.GenerateKeyPair(now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	spaceKey, err := groupkeys.GenerateKeyPair(now.Add(2 * time.Hour))
	if err != nil {
		t.Fatal(err)
	}

	decl := DeclarationRecord{
		Type: CollectionDeclaration,
		Keys: []PublicKeyEntry{
			{
				KeyID:     pubOld.KeyID,
				Algorithm: pubOld.Algorithm,
				PublicKey: pubOld.PublicKey(),
				CreatedAt: now.Format(time.RFC3339),
				RevokedAt: now.Add(30 * time.Minute).Format(time.RFC3339),
			},
			{
				KeyID:     pubNew.KeyID,
				Algorithm: pubNew.Algorithm,
				PublicKey: pubNew.PublicKey(),
				CreatedAt: now.Add(time.Hour).Format(time.RFC3339),
			},
		},
	}
	raw, err := json.Marshal(decl)
	if err != nil {
		t.Fatal(err)
	}
	var gotDecl DeclarationRecord
	if err := json.Unmarshal(raw, &gotDecl); err != nil {
		t.Fatal(err)
	}
	if err := gotDecl.Validate(); err != nil {
		t.Fatalf("declaration Validate: %v", err)
	}
	if !bytes.Equal(gotDecl.Keys[1].PublicKey, pubNew.PublicKey()) {
		t.Fatal("publicKey bytes did not round-trip")
	}

	// Without memberKey, selects newest non-revoked key from declaration.
	active, ok := SelectActiveKey(nil, &gotDecl)
	if !ok || active.KeyID != pubNew.KeyID {
		t.Fatalf("SelectActiveKey(decl only) = %q (%v), want %q", active.KeyID, ok, pubNew.KeyID)
	}

	// With in-space memberKey, memberKey takes precedence (tinfoil-hat / override).
	mk := MemberKeyRecord{
		Type: CollectionMemberKey,
		Keys: []PublicKeyEntry{{
			KeyID:     spaceKey.KeyID,
			Algorithm: spaceKey.Algorithm,
			PublicKey: spaceKey.PublicKey(),
			CreatedAt: now.Add(2 * time.Hour).Format(time.RFC3339),
		}},
	}
	if err := mk.Validate(); err != nil {
		t.Fatalf("memberKey Validate: %v", err)
	}
	active, ok = SelectActiveKey(&mk, &gotDecl)
	if !ok || active.KeyID != spaceKey.KeyID {
		t.Fatalf("SelectActiveKey(memberKey override) = %q (%v), want %q", active.KeyID, ok, spaceKey.KeyID)
	}
}

func TestVideoRecordEncryptedMetadataAndRecipientEnvelopeKey(t *testing.T) {
	validCID := cidOf(t, "sample-blob")
	metaBlob := spaces.BlobRef{Type: "blob", MimeType: octetStreamMime, Size: 2048}
	metaBlob.Ref.Link = validCID
	envBlob := spaces.BlobRef{Type: "blob", MimeType: octetStreamMime, Size: 17000}
	envBlob.Ref.Link = validCID
	initBlob := spaces.BlobRef{Type: "blob", MimeType: octetStreamMime, Size: 1024}
	initBlob.Ref.Link = validCID
	segBlob := spaces.BlobRef{Type: "blob", MimeType: octetStreamMime, Size: 1000000}
	segBlob.Ref.Link = validCID

	rec := VideoRecord{
		Type:      CollectionVideo,
		CreatedAt: "2026-12-17T18:00:00Z",
		Media: Media{
			Kind:     MediaKindEncrypted,
			Scheme:   "app.sippy.temp.defs#schemeSegmentedAesGcmV1",
			Init:     initBlob,
			Segments: []Segment{{Blob: segBlob, DurationMs: 6000}},
			Metadata: &metaBlob,
			Key: &MediaKey{
				Kind:     MediaKeyKindRecipientEnvelope,
				Scheme:   groupkeys.SchemeHybridMlKem768X25519V1,
				Envelope: envBlob,
			},
		},
	}
	if err := rec.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	var got VideoRecord
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if err := got.Validate(); err != nil {
		t.Fatalf("round-trip Validate: %v", err)
	}
	if got.Media.Metadata == nil || got.Media.Metadata.Size != 2048 {
		t.Fatalf("Metadata = %+v", got.Media.Metadata)
	}
	if got.Media.Key == nil || got.Media.Key.Kind != MediaKeyKindRecipientEnvelope || got.Media.Key.Envelope.Size != 17000 {
		t.Fatalf("Key = %+v", got.Media.Key)
	}
}

// TestEmittedRecordsPassGoatLexValidate marshals real records built by
// core/waffle + core/groupkeys + core/media and checks them against the
// Lexicon schemas using `goat lex validate` when goat is installed.
func TestEmittedRecordsPassGoatLexValidate(t *testing.T) {
	goatPath, err := exec.LookPath("goat")
	if err != nil {
		t.Skip("goat not on PATH; skipping schema cross-check")
	}
	catalog := filepath.Join("..", "..", "..", "lexicons")
	now := time.Date(2026, 12, 17, 18, 0, 0, 0, time.UTC)

	kp, err := groupkeys.GenerateKeyPair(now)
	if err != nil {
		t.Fatal(err)
	}
	cek, err := media.NewContentKey()
	if err != nil {
		t.Fatal(err)
	}
	metaPlain, err := media.MarshalMetadata(media.Metadata{
		Language: "en",
		Transcript: []media.TranscriptSegment{
			{StartMs: 29000, EndMs: 33500, Text: "and then the cat jumped in the soup"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	metaSealed, err := media.Seal(cek, media.KindMetadata, 0, 1, metaPlain)
	if err != nil {
		t.Fatal(err)
	}
	metaCID, err := blob.CIDForRaw(bytes.NewReader(metaSealed))
	if err != nil {
		t.Fatal(err)
	}

	spaceURI := "at://did:plc:ewvi7nxzyoun6zhxrhs64oiz/space/app.sippy.temp.conversation/3k7x2ab3cd4ef"
	envBytes, err := groupkeys.WrapCEK(
		groupkeys.WrapContext{SpaceURI: spaceURI, AuthorDID: "did:plc:alice", RKey: "3k7x2ab3cd4ff"},
		cek,
		[]groupkeys.Recipient{{DID: "did:plc:alice", KeyID: kp.KeyID, Algorithm: kp.Algorithm, PublicKey: kp.PublicKey()}},
	)
	if err != nil {
		t.Fatal(err)
	}
	envCID, err := blob.CIDForRaw(bytes.NewReader(envBytes))
	if err != nil {
		t.Fatal(err)
	}

	makeBlob := func(cid string, size int64) spaces.BlobRef {
		b := spaces.BlobRef{Type: "blob", MimeType: octetStreamMime, Size: size}
		b.Ref.Link = cid
		return b
	}
	metaRef := makeBlob(metaCID, int64(len(metaSealed)))

	recKey, err := groupkeys.NewRecoveryKey()
	if err != nil {
		t.Fatal(err)
	}
	sealedRec, err := groupkeys.SealKeyBackupRecovery("did:plc:alice", recKey, []*groupkeys.KeyPair{kp}, now)
	if err != nil {
		t.Fatal(err)
	}
	sealedPass, err := groupkeys.SealKeyBackupPassphrase("did:plc:alice", "correct horse battery staple", groupkeys.DefaultArgon2Params(), []*groupkeys.KeyPair{kp}, now)
	if err != nil {
		t.Fatal(err)
	}

	pubEntry := PublicKeyEntry{
		KeyID:     kp.KeyID,
		Algorithm: kp.Algorithm,
		PublicKey: kp.PublicKey(),
		CreatedAt: now.Format(time.RFC3339),
	}

	samples := map[string]any{
		"video": VideoRecord{
			Type:        CollectionVideo,
			CreatedAt:   now.Format(time.RFC3339),
			DurationMs:  35000,
			AspectRatio: &AspectRatio{Width: 720, Height: 1280},
			Media: Media{
				Kind:     MediaKindEncrypted,
				Scheme:   media.Scheme,
				Init:     makeBlob(cidOf(t, "init"), 1024),
				Segments: []Segment{{Blob: makeBlob(cidOf(t, "seg0"), 100000), DurationMs: 6000}},
				Metadata: &metaRef,
				Key: &MediaKey{
					Kind:     MediaKeyKindRecipientEnvelope,
					Scheme:   groupkeys.SchemeHybridMlKem768X25519V1,
					Envelope: makeBlob(envCID, int64(len(envBytes))),
				},
			},
		},
		"settings": SettingsRecord{
			Type:      CollectionSettings,
			Title:     "Ski Trip",
			Days:      []int{0, 3},
			UpdatedAt: now.Format(time.RFC3339),
		},
		"memberKey": MemberKeyRecord{
			Type: CollectionMemberKey,
			Keys: []PublicKeyEntry{pubEntry},
		},
		"declaration": DeclarationRecord{
			Type: CollectionDeclaration,
			Keys: []PublicKeyEntry{pubEntry},
		},
		"bookmark": BookmarkRecord{
			Type:     CollectionBookmark,
			Space:    spaceURI,
			JoinedAt: now.Format(time.RFC3339),
		},
		"readState": ReadStateRecord{
			Type:       CollectionReadState,
			LastSeenAt: now.Format(time.RFC3339),
		},
		"keyBackup_recovery":   KeyBackupRecordFromSealed(sealedRec),
		"keyBackup_passphrase": KeyBackupRecordFromSealed(sealedPass),
	}

	dir := t.TempDir()
	for name, rec := range samples {
		t.Run(name, func(t *testing.T) {
			raw, err := json.Marshal(rec)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			p := filepath.Join(dir, name+".json")
			if err := os.WriteFile(p, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(goatPath, "lex", "validate", "-c", catalog, p)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("goat lex validate failed for %s: %v\noutput: %s\njson: %s", name, err, out, raw)
			}
		})
	}
}

package keys_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	. "tangled.org/agbocsardi.com/sippy/core/mobile"
	"testing"

	"tangled.org/agbocsardi.com/sippy/core/atproto/spaces"
	"tangled.org/agbocsardi.com/sippy/core/blob"
	"tangled.org/agbocsardi.com/sippy/core/groupkeys"
	"tangled.org/agbocsardi.com/sippy/core/media"
	"tangled.org/agbocsardi.com/sippy/core/waffle"
)

func TestKeyringBackupRotationAndEndToEndPlaybackWithTranscript(t *testing.T) {
	// 1. Alice and Bob generate identity-tied PQ keyrings.
	alice, err := GenerateKeyring()
	if err != nil {
		t.Fatalf("alice GenerateKeyring: %v", err)
	}
	bob, err := GenerateKeyring()
	if err != nil {
		t.Fatalf("bob GenerateKeyring: %v", err)
	}
	if alice.ActiveKeyID() == "" || bob.ActiveKeyID() == "" {
		t.Fatal("empty active key ID")
	}

	// 2. Bob backs up with Recovery Key AND with Passphrase, restores on a new device.
	recBackup, err := bob.SealBackupWithRecovery("did:plc:bob")
	if err != nil {
		t.Fatalf("SealBackupWithRecovery: %v", err)
	}
	bobRestored, err := OpenKeyringWithRecovery("did:plc:bob", recBackup.RecoveryKey, recBackup.BackupJSON)
	if err != nil {
		t.Fatalf("OpenKeyringWithRecovery: %v", err)
	}
	if bobRestored.ActiveKeyID() != bob.ActiveKeyID() {
		t.Fatalf("restored ActiveKeyID = %q, want %q", bobRestored.ActiveKeyID(), bob.ActiveKeyID())
	}

	passBackupJSON, err := bob.SealBackupWithPassphrase("did:plc:bob", "correct horse battery staple")
	if err != nil {
		t.Fatalf("SealBackupWithPassphrase: %v", err)
	}
	bobPassRestored, err := OpenKeyringWithPassphrase("did:plc:bob", "correct horse battery staple", passBackupJSON)
	if err != nil {
		t.Fatalf("OpenKeyringWithPassphrase: %v", err)
	}
	if bobPassRestored.ActiveKeyID() != bob.ActiveKeyID() {
		t.Fatalf("passphrase restored ActiveKeyID mismatch")
	}

	// 3. Alice discovers Bob's active public key via SelectActiveKeyJSON.
	bobDeclJSON, err := bob.DeclarationJSON()
	if err != nil {
		t.Fatalf("bob DeclarationJSON: %v", err)
	}
	bobActiveJSON, err := SelectActiveKeyJSON(nil, bobDeclJSON)
	if err != nil {
		t.Fatalf("SelectActiveKeyJSON: %v", err)
	}
	aliceDeclJSON, err := alice.DeclarationJSON()
	if err != nil {
		t.Fatalf("alice DeclarationJSON: %v", err)
	}
	aliceActiveJSON, err := SelectActiveKeyJSON(nil, aliceDeclJSON)
	if err != nil {
		t.Fatalf("alice SelectActiveKeyJSON: %v", err)
	}

	// 4. Alice seals a video (init + 1 segment + encrypted transcript metadata)
	//    and wraps its CEK to Alice + Bob using WrapVideoKey.
	cek, err := media.NewContentKey()
	if err != nil {
		t.Fatal(err)
	}
	blobDir := t.TempDir()
	writeBlob := func(plain []byte, kind media.Kind, idx uint32) spaces.BlobRef {
		sealed, err := media.Seal(cek, kind, idx, 1, plain)
		if err != nil {
			t.Fatalf("seal kind %d: %v", kind, err)
		}
		cid, err := blob.CIDForRaw(bytes.NewReader(sealed))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(blobDir, cid), sealed, 0o600); err != nil {
			t.Fatal(err)
		}
		ref := spaces.BlobRef{Type: "blob", MimeType: "application/octet-stream", Size: int64(len(sealed))}
		ref.Ref.Link = cid
		return ref
	}

	initPlain := []byte("ftyp+moov")
	segPlain := []byte("moof+mdat")
	metaPlain, err := media.MarshalMetadata(media.Metadata{
		Language: "en",
		Transcript: []media.TranscriptSegment{
			{StartMs: 29000, EndMs: 33500, Text: "and then the cat jumped in the soup"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	initRef := writeBlob(initPlain, media.KindInit, 0)
	segRef := writeBlob(segPlain, media.KindSegment, 0)
	metaRef := writeBlob(metaPlain, media.KindMetadata, 0)

	spaceURI := "at://did:plc:alice/space/app.sippy.temp.conversation/3k7x2ab3cd4ef"
	rkey := "3k7x2ab3cd4ff"
	recipientsJSON := []byte(`[{"did":"did:plc:alice","key":` + string(aliceActiveJSON) + `},{"did":"did:plc:bob","key":` + string(bobActiveJSON) + `}]`)
	envBytes, err := WrapVideoKey(spaceURI, "did:plc:alice", rkey, cek, recipientsJSON)
	if err != nil {
		t.Fatalf("WrapVideoKey: %v", err)
	}
	envCID, err := blob.CIDForRaw(bytes.NewReader(envBytes))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(blobDir, envCID), envBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	envRef := spaces.BlobRef{Type: "blob", MimeType: "application/octet-stream", Size: int64(len(envBytes))}
	envRef.Ref.Link = envCID

	rec := waffle.VideoRecord{
		Type:      waffle.CollectionVideo,
		CreatedAt: "2026-12-17T18:00:00Z",
		Media: waffle.Media{
			Kind:     waffle.MediaKindEncrypted,
			Scheme:   media.Scheme,
			Init:     initRef,
			Segments: []waffle.Segment{{Blob: segRef, DurationMs: 35000}},
			Metadata: &metaRef,
			Key: &waffle.MediaKey{
				Kind:     waffle.MediaKeyKindRecipientEnvelope,
				Scheme:   groupkeys.SchemeHybridMlKem768X25519V1,
				Envelope: envRef,
			},
		},
	}
	recJSON, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}

	// 5. Bob rotates his key AFTER the video was posted — his rotated keyring STILL opens it!
	oldBobKeyID := bobRestored.ActiveKeyID()
	if err := bobRestored.Rotate(); err != nil {
		t.Fatalf("bob Rotate: %v", err)
	}
	if bobRestored.ActiveKeyID() == oldBobKeyID {
		t.Fatal("Rotate did not produce a new ActiveKeyID")
	}

	src, err := OpenEncryptedMediaWithKeyring(recJSON, blobDir, spaceURI, "did:plc:alice", rkey, "did:plc:bob", bobRestored)
	if err != nil {
		t.Fatalf("OpenEncryptedMediaWithKeyring: %v", err)
	}
	gotInit, err := src.CodecInit()
	if err != nil || !bytes.Equal(gotInit, initPlain) {
		t.Fatalf("CodecInit = %q, err=%v", gotInit, err)
	}
	gotSeg, err := src.Segment(0)
	if err != nil || !bytes.Equal(gotSeg, segPlain) {
		t.Fatalf("Segment(0) = %q, err=%v", gotSeg, err)
	}
	if !src.HasMetadata() {
		t.Fatal("HasMetadata = false, want true")
	}
	snip, err := src.TranscriptSnippetAt(29500)
	if err != nil || snip != "and then the cat jumped in the soup" {
		t.Fatalf("TranscriptSnippetAt = %q, err=%v", snip, err)
	}
	reply, err := src.FormatReplySnippet(29500)
	if err != nil || reply != `0:29 re:"and then the cat jumped in the soup"` {
		t.Fatalf("FormatReplySnippet = %q, err=%v", reply, err)
	}
	noteReply, err := src.FormatNoteReply(29500, "", "HAHAHHAA that's so funny")
	if err != nil || noteReply != "0:29 re:\"and then the cat jumped in the soup\"\n> HAHAHHAA that's so funny" {
		t.Fatalf("FormatNoteReply = %q, err=%v", noteReply, err)
	}
	groupReply, err := src.FormatNoteReply(10000, "Alice", "wait really?")
	if err != nil || groupReply != "Alice 0:10 > wait really?" {
		t.Fatalf("FormatNoteReply(group, no transcript) = %q, err=%v", groupReply, err)
	}
}

func TestResolveSettingsJSON(t *testing.T) {
	in := []byte(`[
		{"did":"did:plc:alice","record":{"$type":"app.sippy.temp.settings","title":"Old","days":[3],"updatedAt":"2026-12-17T10:00:00Z"}},
		{"did":"did:plc:bob","record":{"$type":"app.sippy.temp.settings","title":"New","days":[0,3],"updatedAt":"2026-12-17T12:00:00Z"}}
	]`)
	out, err := ResolveSettingsJSON(in)
	if err != nil {
		t.Fatalf("ResolveSettingsJSON: %v", err)
	}
	var got waffle.SettingsRecord
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	if got.Title != "New" || len(got.Days) != 2 {
		t.Fatalf("got = %+v", got)
	}
}

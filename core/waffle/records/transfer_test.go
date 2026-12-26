package records

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"tangled.org/agbocsardi.com/sippy/core/groupkeys"
	"tangled.org/agbocsardi.com/sippy/core/media"
)

func TestSegmentTransfer(t *testing.T) {
	s, err := NewSealer([]int64{6000, 327})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Finish(); err == nil {
		t.Fatal("published incomplete clip")
	}
	var parts [][]byte
	for i, plain := range []string{"init", "first", "last"} {
		sealed, err := s.Add(i-1, []byte(plain))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Add(i-1, []byte("overwrite")); err == nil {
			t.Fatal("reused a nonce")
		}
		parts = append(parts, sealed)
	}
	record, key, err := s.Finish()
	if err != nil {
		t.Fatal(err)
	}
	wire, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(key, media.DemoKey()) || bytes.Contains(wire, []byte("wrappedKey")) {
		t.Fatal("unexpected key")
	}
	var got VideoRecord
	if err = json.Unmarshal(wire, &got); err != nil {
		t.Fatal(err)
	}
	if got.DurationMs != 6327 || !got.Media.Playable() {
		t.Fatalf("bad playback record: %s", wire)
	}
	for i, want := range []string{"init", "first", "last"} {
		plain, err := got.OpenPart(key, i-1, parts[i])
		if err != nil || string(plain) != want {
			t.Fatalf("part %d: %s %v", i, plain, err)
		}
	}
	parts[1][0] ^= 1
	if _, err := got.OpenPart(key, 0, parts[1]); err == nil {
		t.Fatal("tampered part")
	}
	if _, err := got.OpenPart(key, 1, parts[1]); err == nil {
		t.Fatal("misplaced part")
	}
	if _, err := got.OpenPart(key, -2, nil); err == nil {
		t.Fatal("bad index")
	}
	got.Media.Scheme = "future"
	if _, err := got.OpenPart(key, -1, parts[0]); err == nil {
		t.Fatal("unknown scheme")
	}
}

func TestSegmentLimits(t *testing.T) {
	for _, ds := range [][]int64{nil, {0}, {60001}, make([]int64, 1001)} {
		if _, err := NewSealer(ds); err == nil {
			t.Fatal("bad durations")
		}
	}
	s, _ := NewSealer([]int64{1})
	for _, b := range [][]byte{nil, make([]byte, 200000)} {
		if _, err := s.Add(-1, b); err == nil {
			t.Fatal("bad init")
		}
	}
	if _, err := s.Add(-1, []byte{1}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Add(0, make([]byte, 5000000)); err == nil {
		t.Fatal("oversized segment")
	}
}

func TestSealerMetadataAndPQKeyEnvelope(t *testing.T) {
	s, err := NewSealer([]int64{6000})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Add(-1, []byte("init")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Add(0, []byte("seg0")); err != nil {
		t.Fatal(err)
	}
	sealedMeta, err := s.AddMetadata(media.Metadata{
		Language: "en",
		Transcript: []media.TranscriptSegment{
			{StartMs: 1000, EndMs: 5000, Text: "hello from wasm"},
		},
	})
	if err != nil {
		t.Fatalf("AddMetadata: %v", err)
	}
	// Cannot seal metadata twice (never reuse nonce).
	if _, err := s.AddMetadata(media.Metadata{Language: "en"}); err == nil {
		t.Fatal("AddMetadata allowed second call")
	}

	kp, err := groupkeys.GenerateKeyPair(time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	record, key, err := s.Finish()
	if err != nil {
		t.Fatalf("Finish: %v", err)
	}
	envBytes, err := groupkeys.WrapCEK(
		groupkeys.WrapContext{
			SpaceURI:  "at://did:plc:alice/space/app.sippy.temp.conversation/3k7x2ab3cd4ef",
			AuthorDID: "did:plc:alice",
			RKey:      "3k7x2ab3cd4ff",
		},
		key,
		[]groupkeys.Recipient{{DID: "did:plc:alice", KeyID: kp.KeyID, Algorithm: kp.Algorithm, PublicKey: kp.PublicKey()}},
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := record.AttachKeyEnvelope(groupkeys.SchemeHybridMlKem768X25519V1, envBytes); err != nil {
		t.Fatalf("AttachKeyEnvelope: %v", err)
	}
	if err := record.Validate(); err != nil {
		t.Fatalf("Validate after AttachKeyEnvelope: %v", err)
	}

	gotMeta, err := record.OpenMetadata(key, sealedMeta)
	if err != nil {
		t.Fatalf("OpenMetadata: %v", err)
	}
	if gotMeta.SnippetAt(2500) != "hello from wasm" {
		t.Fatalf("SnippetAt(2500) = %q", gotMeta.SnippetAt(2500))
	}
}

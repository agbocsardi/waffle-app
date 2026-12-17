package media

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"errors"
	"testing"
)

func testKey(t *testing.T, fill byte) []byte {
	t.Helper()
	return bytes.Repeat([]byte{fill}, KeySize)
}

func TestNewContentKey(t *testing.T) {
	first, err := NewContentKey()
	if err != nil {
		t.Fatalf("NewContentKey: %v", err)
	}
	if len(first) != KeySize {
		t.Fatalf("key length = %d, want %d", len(first), KeySize)
	}
	second, err := NewContentKey()
	if err != nil {
		t.Fatalf("NewContentKey: %v", err)
	}
	if bytes.Equal(first, second) {
		t.Fatal("two content keys are equal")
	}
}

func TestSealOpenRoundTrip(t *testing.T) {
	key := testKey(t, 1)
	cases := []struct {
		name    string
		kind    Kind
		index   uint32
		count   uint32
		payload []byte
	}{
		{"init", KindInit, 0, 3, []byte("ftyp+moov")},
		{"segment", KindSegment, 1, 3, bytes.Repeat([]byte("moof+mdat"), 100)},
		{"last segment", KindSegment, 2, 3, []byte("short last segment")},
		{"poster", KindPoster, 0, 3, []byte{0xff, 0xd8, 0xff}},
		{"metadata", KindMetadata, 0, 3, []byte(`{"v":1,"transcript":[{"startMs":0,"endMs":4200,"text":"hi"}]}`)},
		{"empty plaintext", KindSegment, 0, 1, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			sealed, err := Seal(key, c.kind, c.index, c.count, c.payload)
			if err != nil {
				t.Fatalf("Seal: %v", err)
			}
			if want := len(c.payload) + TagSize; len(sealed) != want {
				t.Fatalf("sealed length = %d, want %d (ciphertext plus tag only)", len(sealed), want)
			}
			opened, err := Open(key, c.kind, c.index, c.count, sealed)
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			if !bytes.Equal(opened, c.payload) {
				t.Fatalf("Open = %x, want %x", opened, c.payload)
			}
		})
	}
}

// TestSealedBytesMatchLayout pins the wire format: anyone building these blobs
// elsewhere must produce exactly these bytes.
func TestSealedBytesMatchLayout(t *testing.T) {
	key := testKey(t, 7)
	for _, kind := range []Kind{KindInit, KindSegment, KindPoster, KindMetadata} {
		// Init and poster live at index 0; a segment at its own position.
		var index uint32
		if kind == KindSegment {
			index = 2
		}
		const count uint32 = 5
		plaintext := []byte("payload for kind " + string(rune('0'+kind)))

		block, err := aes.NewCipher(key)
		if err != nil {
			t.Fatalf("aes.NewCipher: %v", err)
		}
		gcm, err := cipher.NewGCM(block)
		if err != nil {
			t.Fatalf("cipher.NewGCM: %v", err)
		}

		nonce := make([]byte, NonceSize)
		nonce[0] = byte(kind)
		binary.BigEndian.PutUint64(nonce[4:], uint64(index))

		ad := append([]byte(Scheme), 0x00, byte(kind))
		ad = binary.BigEndian.AppendUint32(ad, index)
		ad = binary.BigEndian.AppendUint32(ad, count)

		want := gcm.Seal(nil, nonce, plaintext, ad)
		got, err := Seal(key, kind, index, count, plaintext)
		if err != nil {
			t.Fatalf("Seal kind %d: %v", kind, err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("kind %d: Seal = %x, want %x", kind, got, want)
		}
	}
}

func TestOpenRejectsTamperedBlobs(t *testing.T) {
	key := testKey(t, 2)
	plaintext := []byte("a sealed segment")
	sealed, err := Seal(key, KindSegment, 1, 4, plaintext)
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}

	cases := map[string][]byte{
		"flipped ciphertext bit": flipped(sealed, 0),
		"flipped tag bit":        flipped(sealed, len(sealed)-1),
		"truncated tag":          sealed[:len(sealed)-1],
		"empty":                  {},
		"tag only":               sealed[len(sealed)-TagSize:],
		"appended byte":          append(append([]byte{}, sealed...), 0x00),
		"swapped halves":         append(append([]byte{}, sealed[8:]...), sealed[:8]...),
	}
	for name, bad := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := Open(key, KindSegment, 1, 4, bad); err == nil {
				t.Fatal("Open accepted tampered bytes")
			}
		})
	}
}

func flipped(data []byte, at int) []byte {
	out := append([]byte{}, data...)
	out[at] ^= 0x01
	return out
}

func TestOpenRejectsWrongKeyKindIndexOrCount(t *testing.T) {
	key := testKey(t, 3)
	sealed, err := Seal(key, KindSegment, 1, 4, []byte("segment one"))
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}

	for name, open := range map[string]func() error{
		"wrong key":   func() error { _, err := Open(testKey(t, 4), KindSegment, 1, 4, sealed); return err },
		"wrong kind":  func() error { _, err := Open(key, KindInit, 0, 4, sealed); return err },
		"wrong index": func() error { _, err := Open(key, KindSegment, 2, 4, sealed); return err },
		"wrong count": func() error { _, err := Open(key, KindSegment, 1, 5, sealed); return err },
	} {
		t.Run(name, func(t *testing.T) {
			err := open()
			if !errors.Is(err, ErrAuth) {
				t.Fatalf("error = %v, want ErrAuth", err)
			}
		})
	}
}

func TestSealUsesADistinctNoncePerKindAndIndex(t *testing.T) {
	key := testKey(t, 5)
	plaintext := []byte("same plaintext every time")
	seen := map[string]string{}
	add := func(label string, kind Kind, index uint32) {
		t.Helper()
		sealed, err := Seal(key, kind, index, 4, plaintext)
		if err != nil {
			t.Fatalf("Seal %s: %v", label, err)
		}
		if other, ok := seen[string(sealed)]; ok {
			t.Fatalf("%s sealed the same bytes as %s", label, other)
		}
		seen[string(sealed)] = label
	}
	add("init", KindInit, 0)
	add("poster", KindPoster, 0)
	add("metadata", KindMetadata, 0)
	for index := uint32(0); index < 4; index++ {
		add("segment "+string(rune('0'+index)), KindSegment, index)
	}
}

func TestSealValidatesKeyKindIndexAndCount(t *testing.T) {
	key := testKey(t, 6)
	sealed := func() []byte {
		t.Helper()
		out, err := Seal(key, KindSegment, 0, 1, []byte("x"))
		if err != nil {
			t.Fatalf("Seal: %v", err)
		}
		return out
	}

	keyErr := func(key []byte) bool {
		_, err := Seal(key, KindSegment, 0, 1, []byte("x"))
		return errors.Is(err, ErrKeySize)
	}
	for name, bad := range map[string][]byte{
		"nil":       nil,
		"empty":     {},
		"too short": testKey(t, 0)[:16],
		"aes-192":   testKey(t, 0)[:24],
		"31 bytes":  testKey(t, 0)[:31],
		"33 bytes":  append(testKey(t, 0), 0),
	} {
		t.Run("key "+name, func(t *testing.T) {
			if !keyErr(bad) {
				t.Fatalf("Seal accepted a %d-byte key", len(bad))
			}
			if _, err := Open(bad, KindSegment, 0, 1, sealed()); !errors.Is(err, ErrKeySize) {
				t.Fatalf("Open error = %v, want ErrKeySize", err)
			}
		})
	}

	for _, kind := range []Kind{0, 5, 255} {
		if _, err := Seal(key, kind, 0, 1, nil); !errors.Is(err, ErrKind) {
			t.Errorf("Seal kind %d: error = %v, want ErrKind", kind, err)
		}
		if _, err := Open(key, kind, 0, 1, sealed()); !errors.Is(err, ErrKind) {
			t.Errorf("Open kind %d: error = %v, want ErrKind", kind, err)
		}
	}

	for _, kind := range []Kind{KindInit, KindSegment, KindPoster, KindMetadata} {
		if _, err := Seal(key, kind, 0, 0, nil); !errors.Is(err, ErrCount) {
			t.Errorf("kind %d count 0: error = %v, want ErrCount", kind, err)
		}
		if _, err := Open(key, kind, 0, 0, sealed()); !errors.Is(err, ErrCount) {
			t.Errorf("kind %d count 0: error = %v, want ErrCount", kind, err)
		}
	}

	for _, index := range []uint32{2, 3, 1 << 20} {
		if _, err := Seal(key, KindSegment, index, 2, nil); !errors.Is(err, ErrIndex) {
			t.Errorf("segment index %d of 2: error = %v, want ErrIndex", index, err)
		}
		if _, err := Open(key, KindSegment, index, 2, sealed()); !errors.Is(err, ErrIndex) {
			t.Errorf("segment index %d of 2: error = %v, want ErrIndex", index, err)
		}
	}

	// Init, poster and metadata live at index 0 only.
	for _, kind := range []Kind{KindInit, KindPoster, KindMetadata} {
		if _, err := Seal(key, kind, 1, 2, nil); !errors.Is(err, ErrIndex) {
			t.Errorf("kind %d index 1: error = %v, want ErrIndex", kind, err)
		}
	}
}

func TestSegmentStarts(t *testing.T) {
	cases := []struct {
		name       string
		durations  []int64
		wantStarts []int64
		wantTotal  int64
	}{
		{"nil", nil, nil, 0},
		{"empty", []int64{}, nil, 0},
		{"single", []int64{6000}, []int64{0}, 6000},
		{"many", []int64{6000, 6000, 1234}, []int64{0, 6000, 12000}, 13234},
		{"short middle", []int64{1, 59999, 2}, []int64{0, 1, 60000}, 60002},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			starts, total := SegmentStarts(c.durations)
			if len(starts) != len(c.wantStarts) {
				t.Fatalf("starts = %v, want %v", starts, c.wantStarts)
			}
			for i := range c.wantStarts {
				if starts[i] != c.wantStarts[i] {
					t.Fatalf("starts = %v, want %v", starts, c.wantStarts)
				}
			}
			if total != c.wantTotal {
				t.Fatalf("total = %d, want %d", total, c.wantTotal)
			}
		})
	}
}

func TestSegmentAt(t *testing.T) {
	durations := []int64{6000, 6000, 3000}
	cases := []struct {
		name string
		pos  int64
		want int
	}{
		{"negative", -1, 0},
		{"far negative", -100000, 0},
		{"start", 0, 0},
		{"last ms of first", 5999, 0},
		{"first ms of second", 6000, 1},
		{"last ms of second", 11999, 1},
		{"first ms of third", 12000, 2},
		{"last ms", 14999, 2},
		{"exactly total", 15000, 2},
		{"past end", 15001, 2},
		{"far past end", 1 << 40, 2},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := SegmentAt(durations, c.pos); got != c.want {
				t.Fatalf("SegmentAt(%d) = %d, want %d", c.pos, got, c.want)
			}
		})
	}

	if got := SegmentAt(nil, 5000); got != 0 {
		t.Fatalf("SegmentAt(empty) = %d, want 0", got)
	}
	if got := SegmentAt([]int64{100}, 1<<40); got != 0 {
		t.Fatalf("SegmentAt(single, past end) = %d, want 0", got)
	}
}

func TestMetadataRoundTripAndSnippetAt(t *testing.T) {
	in := Metadata{
		Language: "en",
		Transcript: []TranscriptSegment{
			{StartMs: 0, EndMs: 4200, Text: "Hey everyone"},
			{StartMs: 29000, EndMs: 33500, Text: "and then the cat jumped in the soup"},
		},
	}
	raw, err := MarshalMetadata(in)
	if err != nil {
		t.Fatalf("MarshalMetadata: %v", err)
	}
	key := testKey(t, 9)
	sealed, err := Seal(key, KindMetadata, 0, 6, raw)
	if err != nil {
		t.Fatalf("Seal metadata: %v", err)
	}
	opened, err := Open(key, KindMetadata, 0, 6, sealed)
	if err != nil {
		t.Fatalf("Open metadata: %v", err)
	}
	got, err := UnmarshalMetadata(opened)
	if err != nil {
		t.Fatalf("UnmarshalMetadata: %v", err)
	}
	if got.V != MetadataVersion || got.Language != "en" || len(got.Transcript) != 2 {
		t.Fatalf("got = %+v", got)
	}
	if s := got.SnippetAt(29500); s != "and then the cat jumped in the soup" {
		t.Fatalf("SnippetAt(29500) = %q", s)
	}
	// Right after a punchline (within 2s grace window) catches the just-finished segment.
	if s := got.SnippetAt(34500); s != "and then the cat jumped in the soup" {
		t.Fatalf("SnippetAt(34500 grace) = %q", s)
	}
	// Far away from any segment returns empty.
	if s := got.SnippetAt(10000); s != "" {
		t.Fatalf("SnippetAt(10000) = %q, want empty", s)
	}
	if r := got.FormatReplySnippet(29500); r != `0:29 re:"and then the cat jumped in the soup"` {
		t.Fatalf("FormatReplySnippet(29500) = %q", r)
	}
	if r := got.FormatReplySnippet(10000); r != "0:10" {
		t.Fatalf("FormatReplySnippet(10000) = %q, want 0:10", r)
	}
	if r := got.FormatNoteReply(29500, "", "HAHAHHAA that's so funny"); r != "0:29 re:\"and then the cat jumped in the soup\"\n> HAHAHHAA that's so funny" {
		t.Fatalf("FormatNoteReply(29500, note) = %q", r)
	}
	if r := got.FormatNoteReply(29500, "Anna", "wait really??"); r != "Anna 0:29 re:\"and then the cat jumped in the soup\"\n> wait really??" {
		t.Fatalf("FormatNoteReply(29500, sender+note) = %q", r)
	}
	if r := got.FormatNoteReply(10000, "", "wait is that the new flat??"); r != "0:10 > wait is that the new flat??" {
		t.Fatalf("FormatNoteReply(10000, no transcript) = %q", r)
	}
	if r := got.FormatNoteReply(10000, "Anna", "congrats!"); r != "Anna 0:10 > congrats!" {
		t.Fatalf("FormatNoteReply(10000, sender, no transcript) = %q", r)
	}
	if r := got.FormatNoteReply(29500, "", "  "); r != `0:29 re:"and then the cat jumped in the soup"` {
		t.Fatalf("FormatNoteReply(29500, empty note) = %q", r)
	}
	if ts := FormatTimestamp(3729000); ts != "1:02:09" {
		t.Fatalf("FormatTimestamp(3729000) = %q, want 1:02:09", ts)
	}
}

func TestMetadataRejectsUnknownVersionAndBadBounds(t *testing.T) {
	if _, err := UnmarshalMetadata([]byte(`{"v":2,"transcript":[]}`)); !errors.Is(err, ErrMetadataVersion) {
		t.Fatalf("v=2 error = %v, want ErrMetadataVersion", err)
	}
	if _, err := MarshalMetadata(Metadata{
		Transcript: []TranscriptSegment{{StartMs: 5000, EndMs: 4000, Text: "backwards"}},
	}); err == nil {
		t.Fatal("MarshalMetadata accepted startMs > endMs")
	}
	// Unknown extra fields from future clients are ignored cleanly.
	got, err := UnmarshalMetadata([]byte(`{"v":1,"futureField":true,"transcript":[{"startMs":10,"endMs":20,"text":"ok"}]}`))
	if err != nil {
		t.Fatalf("UnmarshalMetadata with unknown field: %v", err)
	}
	if got.SnippetAt(15) != "ok" {
		t.Fatalf("SnippetAt(15) = %q", got.SnippetAt(15))
	}
}

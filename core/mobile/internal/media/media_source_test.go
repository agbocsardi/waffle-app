package media_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	. "tangled.org/agbocsardi.com/sippy/core/mobile"
	"testing"

	"tangled.org/agbocsardi.com/sippy/core/atproto/spaces"
	"tangled.org/agbocsardi.com/sippy/core/blob"
	"tangled.org/agbocsardi.com/sippy/core/media"
	"tangled.org/agbocsardi.com/sippy/core/waffle"
)

// mediaFixture is a tiny encrypted media record built in a temporary directory,
// in the shape OpenEncryptedMedia reads: blobs/<cid> files and a record naming
// them. The plaintexts are fake fMP4 boxes; the committed fixture is the real
// one.
type mediaFixture struct {
	blobDir  string
	key      []byte
	record   waffle.VideoRecord
	init     []byte
	segments [][]byte
}

// testKey is a content key of the right length that is not the demo key.
func testKey() []byte {
	return bytes.Repeat([]byte{0x42}, media.KeySize)
}

// blobRefFor writes sealed to blobDir under its raw CID and returns the record
// reference to it.
func blobRefFor(t *testing.T, blobDir string, sealed []byte) spaces.BlobRef {
	t.Helper()
	cid, err := blob.CIDForRaw(bytes.NewReader(sealed))
	if err != nil {
		t.Fatalf("blob.CIDForRaw: %v", err)
	}
	if err := os.WriteFile(filepath.Join(blobDir, cid), sealed, 0o644); err != nil {
		t.Fatalf("write blob: %v", err)
	}
	var ref spaces.BlobRef
	ref.Type = "blob"
	ref.Ref.Link = cid
	ref.MimeType = "application/octet-stream"
	ref.Size = int64(len(sealed))
	return ref
}

// newMediaFixture seals an init and one segment per duration under a test key.
func newMediaFixture(t *testing.T, durations []int64) *mediaFixture {
	t.Helper()
	blobDir := filepath.Join(t.TempDir(), "blobs")
	if err := os.MkdirAll(blobDir, 0o755); err != nil {
		t.Fatalf("mkdir blobs: %v", err)
	}
	key := testKey()
	count := uint32(len(durations))

	initPlain := append([]byte{0, 0, 0, 0x18}, []byte("ftypiso5test-init")...)
	initSealed, err := media.Seal(key, media.KindInit, 0, count, initPlain)
	if err != nil {
		t.Fatalf("seal init: %v", err)
	}
	record := waffle.VideoRecord{
		Type:      waffle.CollectionVideo,
		CreatedAt: "2026-01-01T00:00:00Z",
		Media: waffle.Media{
			Kind:   waffle.MediaKindEncrypted,
			Scheme: media.Scheme,
			Init:   blobRefFor(t, blobDir, initSealed),
		},
	}

	var segments [][]byte
	for i, duration := range durations {
		plain := append([]byte("moof"), []byte("segment-"+strconv.Itoa(i))...)
		sealed, err := media.Seal(key, media.KindSegment, uint32(i), count, plain)
		if err != nil {
			t.Fatalf("seal segment %d: %v", i, err)
		}
		record.Media.Segments = append(record.Media.Segments, waffle.Segment{
			Blob:       blobRefFor(t, blobDir, sealed),
			DurationMs: duration,
		})
		segments = append(segments, plain)
	}
	return &mediaFixture{
		blobDir:  blobDir,
		key:      key,
		record:   record,
		init:     initPlain,
		segments: segments,
	}
}

// recordJSON marshals the fixture's record, applying mutate first when given.
func (f *mediaFixture) recordJSON(t *testing.T, mutate func(*waffle.VideoRecord)) []byte {
	t.Helper()
	record := f.record
	if mutate != nil {
		mutate(&record)
	}
	raw, err := json.Marshal(record)
	if err != nil {
		t.Fatalf("marshal record: %v", err)
	}
	return raw
}

func TestOpenEncryptedMediaTimeline(t *testing.T) {
	f := newMediaFixture(t, []int64{6000, 6000, 5042})
	source, err := OpenEncryptedMedia(f.recordJSON(t, nil), f.blobDir, f.key)
	if err != nil {
		t.Fatalf("OpenEncryptedMedia: %v", err)
	}

	if got, want := source.SegmentCount(), 3; got != want {
		t.Fatalf("SegmentCount() = %d, want %d", got, want)
	}
	if got, want := source.DurationMs(), int64(17042); got != want {
		t.Fatalf("DurationMs() = %d, want %d", got, want)
	}
	wantStarts := []int64{0, 6000, 12000}
	for i, want := range wantStarts {
		if got := source.SegmentStartMs(i); got != want {
			t.Errorf("SegmentStartMs(%d) = %d, want %d", i, got, want)
		}
	}
	wantDurations := []int64{6000, 6000, 5042}
	for i, want := range wantDurations {
		if got := source.SegmentDurationMs(i); got != want {
			t.Errorf("SegmentDurationMs(%d) = %d, want %d", i, got, want)
		}
	}
	if got := source.SegmentDurationMs(3); got != 0 {
		t.Errorf("SegmentDurationMs(3) = %d, want 0 for an index past the end", got)
	}
	if got := source.SegmentStartMs(-1); got != 0 {
		t.Errorf("SegmentStartMs(-1) = %d, want 0 for an index before the start", got)
	}

	positions := []struct {
		positionMs int64
		want       int
	}{
		{-1, 0},
		{0, 0},
		{5999, 0},
		{6000, 1},
		{11999, 1},
		{12000, 2},
		{17041, 2},
		{999999, 2},
	}
	for _, c := range positions {
		if got := source.SegmentAt(c.positionMs); got != c.want {
			t.Errorf("SegmentAt(%d) = %d, want %d", c.positionMs, got, c.want)
		}
	}
}

func TestMediaSourceRoundTrip(t *testing.T) {
	f := newMediaFixture(t, []int64{2000, 2000})
	source, err := OpenEncryptedMedia(f.recordJSON(t, nil), f.blobDir, f.key)
	if err != nil {
		t.Fatalf("OpenEncryptedMedia: %v", err)
	}

	init, err := source.CodecInit()
	if err != nil {
		t.Fatalf("CodecInit: %v", err)
	}
	if !bytes.Equal(init, f.init) {
		t.Fatalf("CodecInit() = %q, want %q", init, f.init)
	}
	for i, want := range f.segments {
		got, err := source.Segment(i)
		if err != nil {
			t.Fatalf("Segment(%d): %v", i, err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("Segment(%d) = %q, want %q", i, got, want)
		}
	}
}

func TestOpenEncryptedMediaWrongKey(t *testing.T) {
	f := newMediaFixture(t, []int64{6000})
	wrong := bytes.Repeat([]byte{0x43}, media.KeySize)
	source, err := OpenEncryptedMedia(f.recordJSON(t, nil), f.blobDir, wrong)
	if err != nil {
		t.Fatalf("OpenEncryptedMedia with wrong key must not fail until a blob is opened: %v", err)
	}
	if _, err := source.CodecInit(); !errors.Is(err, media.ErrAuth) {
		t.Fatalf("CodecInit with wrong key: %v, want an authentication failure", err)
	}
	if _, err := source.Segment(0); !errors.Is(err, media.ErrAuth) {
		t.Fatalf("Segment with wrong key: %v, want an authentication failure", err)
	}
}

func TestOpenEncryptedMediaBadKeySize(t *testing.T) {
	f := newMediaFixture(t, []int64{6000})
	if _, err := OpenEncryptedMedia(f.recordJSON(t, nil), f.blobDir, f.key[:16]); !errors.Is(err, media.ErrKeySize) {
		t.Fatalf("OpenEncryptedMedia with a short key: %v, want ErrKeySize", err)
	}
}

func TestMediaSourceTamperedBlob(t *testing.T) {
	f := newMediaFixture(t, []int64{6000, 6000})
	// Replace the second segment's sealed bytes with a length-preserving lie.
	ref := f.record.Media.Segments[1].Blob.Ref.Link
	path := filepath.Join(f.blobDir, ref)
	sealed, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read blob: %v", err)
	}
	sealed[0] ^= 0xff
	if err := os.WriteFile(path, sealed, 0o644); err != nil {
		t.Fatalf("write blob: %v", err)
	}

	source, err := OpenEncryptedMedia(f.recordJSON(t, nil), f.blobDir, f.key)
	if err != nil {
		t.Fatalf("OpenEncryptedMedia: %v", err)
	}
	if _, err := source.Segment(1); !errors.Is(err, ErrBlobCID) {
		t.Fatalf("Segment of a tampered blob: %v, want ErrBlobCID", err)
	}
	if _, err := source.Segment(0); err != nil {
		t.Fatalf("Segment of an untouched blob: %v", err)
	}
}

func TestMediaSourceMissingBlob(t *testing.T) {
	f := newMediaFixture(t, []int64{6000, 6000})
	path := filepath.Join(f.blobDir, f.record.Media.Segments[0].Blob.Ref.Link)
	if err := os.Remove(path); err != nil {
		t.Fatalf("remove blob: %v", err)
	}
	source, err := OpenEncryptedMedia(f.recordJSON(t, nil), f.blobDir, f.key)
	if err != nil {
		t.Fatalf("OpenEncryptedMedia: %v", err)
	}
	if _, err := source.Segment(0); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Segment of a missing blob: %v, want a not-exist error", err)
	}
}

func TestMediaSourceBadIndex(t *testing.T) {
	f := newMediaFixture(t, []int64{6000, 4000})
	source, err := OpenEncryptedMedia(f.recordJSON(t, nil), f.blobDir, f.key)
	if err != nil {
		t.Fatalf("OpenEncryptedMedia: %v", err)
	}
	for _, index := range []int{-1, 2, 99} {
		if _, err := source.Segment(index); !errors.Is(err, ErrSegmentIndex) {
			t.Errorf("Segment(%d): %v, want ErrSegmentIndex", index, err)
		}
	}
}

func TestOpenEncryptedMediaRejectsUnplayable(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*waffle.VideoRecord)
	}{
		{"unknown scheme", func(r *waffle.VideoRecord) {
			r.Media.Scheme = "app.sippy.temp.defs#schemeNotThisBuild"
		}},
		{"plain media", func(r *waffle.VideoRecord) {
			r.Media = waffle.Media{Kind: waffle.MediaKindPlain}
		}},
		{"no segments", func(r *waffle.VideoRecord) {
			r.Media.Segments = nil
		}},
		{"non-canonical segment CID", func(r *waffle.VideoRecord) {
			r.Media.Segments[0].Blob.Ref.Link = "../../etc/passwd"
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newMediaFixture(t, []int64{6000, 6000})
			if _, err := OpenEncryptedMedia(f.recordJSON(t, c.mutate), f.blobDir, f.key); err == nil {
				t.Fatal("OpenEncryptedMedia accepted an unplayable record")
			}
		})
	}
}

func TestOpenEncryptedMediaNeedsBlobDir(t *testing.T) {
	f := newMediaFixture(t, []int64{6000})
	if _, err := OpenEncryptedMedia(f.recordJSON(t, nil), "", f.key); err == nil {
		t.Fatal("OpenEncryptedMedia accepted an empty blob directory")
	}
}

// TestDemoFixture opens the committed fixture with DemoMediaKey: the demo key
// must match the sealed blobs, every segment must decrypt, and the plaintext
// must be the fMP4 boxes a player expects.
func TestDemoFixture(t *testing.T) {
	dir := filepath.Join("..", "..", "..", "..", "fixtures", "media", "demo-encrypted")
	raw, err := os.ReadFile(filepath.Join(dir, "record.json"))
	if err != nil {
		t.Fatalf("read fixture record: %v", err)
	}
	if got := len(DemoMediaKey()); got != media.KeySize {
		t.Fatalf("DemoMediaKey length = %d, want %d", got, media.KeySize)
	}
	source, err := OpenEncryptedMedia(raw, filepath.Join(dir, "blobs"), DemoMediaKey())
	if err != nil {
		t.Fatalf("OpenEncryptedMedia: %v", err)
	}
	if source.SegmentCount() < 2 {
		t.Fatalf("SegmentCount() = %d, want the fixture split into segments", source.SegmentCount())
	}
	if source.DurationMs() <= 0 {
		t.Fatalf("DurationMs() = %d, want a positive duration", source.DurationMs())
	}
	var lastStart int64
	for i := 0; i < source.SegmentCount(); i++ {
		start := source.SegmentStartMs(i)
		if start < lastStart {
			t.Fatalf("SegmentStartMs(%d) = %d runs backwards", i, start)
		}
		lastStart = start
		if got := source.SegmentAt(start); got != i {
			t.Fatalf("SegmentAt(%d) = %d, want %d", start, got, i)
		}
	}

	init, err := source.CodecInit()
	if err != nil {
		t.Fatalf("CodecInit: %v", err)
	}
	if !isBox(init, "ftyp") {
		t.Fatalf("init does not start with an ftyp box: % x", init[:min(8, len(init))])
	}
	for i := 0; i < source.SegmentCount(); i++ {
		segment, err := source.Segment(i)
		if err != nil {
			t.Fatalf("Segment(%d): %v", i, err)
		}
		if !isBox(segment, "styp") && !isBox(segment, "moof") {
			t.Fatalf("segment %d does not start with an styp or moof box: % x", i, segment[:min(8, len(segment))])
		}
	}
}

// isBox reports whether data starts with the ISO BMFF box type name.
func isBox(data []byte, name string) bool {
	return len(data) >= 8 && string(data[4:8]) == name
}

func TestMediaSourceBlobSizeMustMatchRecord(t *testing.T) {
	f := newMediaFixture(t, []int64{6000, 6000})
	// A file longer than the record says is refused before it is hashed or
	// decrypted, so a hostile blob cannot be read into memory whole.
	path := filepath.Join(f.blobDir, f.record.Media.Segments[1].Blob.Ref.Link)
	sealed, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read blob: %v", err)
	}
	if err := os.WriteFile(path, append(sealed, make([]byte, 1<<20)...), 0o644); err != nil {
		t.Fatalf("write blob: %v", err)
	}
	source, err := OpenEncryptedMedia(f.recordJSON(t, nil), f.blobDir, f.key)
	if err != nil {
		t.Fatalf("OpenEncryptedMedia: %v", err)
	}
	if _, err := source.Segment(1); !errors.Is(err, ErrBlobSize) {
		t.Fatalf("Segment of an oversized blob: %v, want ErrBlobSize", err)
	}
	// Shorter than the record says is refused too.
	if err := os.WriteFile(path, sealed[:len(sealed)-1], 0o644); err != nil {
		t.Fatalf("write blob: %v", err)
	}
	if _, err := source.Segment(1); !errors.Is(err, ErrBlobSize) {
		t.Fatalf("Segment of a short blob: %v, want ErrBlobSize", err)
	}
}

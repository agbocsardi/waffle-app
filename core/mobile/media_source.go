package mobile

// Player read path (media spike). OpenEncryptedMedia turns a record into a
// MediaSource the apps play from: it decrypts the init and the segments that a
// manifest needs. This is the LOCAL-DIRECTORY stand-in for the network fetcher:
// a real reader fetches each blob from the author's PDS by CID and decrypts it
// with the group key, while here the blobs come from a directory on disk. The
// decryption, the CID check and the timeline arithmetic are the shipped rules,
// so only the fetch swaps out later.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/agbocsardi/waffle-app/core/atproto/spaces"
	"github.com/agbocsardi/waffle-app/core/blob"
	"github.com/agbocsardi/waffle-app/core/media"
	"github.com/agbocsardi/waffle-app/core/waffle"
)

// Errors a player can tell apart.
var (
	// ErrSegmentIndex means the segment index is outside the record's list.
	ErrSegmentIndex = errors.New("mobile: segment index out of range")
	// ErrBlobCID means a blob file's content does not hash to the CID the
	// record names: local storage changed under the record, so it is not the
	// blob that was sealed.
	ErrBlobCID = errors.New("mobile: blob content does not match its CID")
	// ErrBlobSize means a blob file is not the size the record declares. The
	// declared size is bounded by the lexicon, so reading stops there.
	ErrBlobSize = errors.New("mobile: blob file size does not match the record")
)

// MediaSource is the player's view of one encrypted waffle: the timeline the
// record describes and the plain fMP4 bytes behind it. It holds no network
// code and no state the apps must maintain; every call reads the blob it needs
// from the directory the source was opened on, so a segment that fails to
// decrypt or hash does not poison the others.
type MediaSource struct {
	blobDir   string
	key       []byte
	count     uint32
	initRef   spaces.BlobRef
	segments  []waffle.Segment
	durations []int64
	starts    []int64
	total     int64
}

// OpenEncryptedMedia validates an app.waffle.temp.video record and opens the
// encrypted media it names from blobDir, where each blob is a file named by its
// raw CID. key is the 32-byte content key; this build cannot read the record's
// placeholder key fields, so the caller supplies it.
//
// The record comes from an untrusted repository, so it is decoded and validated
// before anything is read, and only media this build can play is accepted.
// Each blob's file is hashed before use: a file whose bytes are not the CID the
// record names is rejected, not decrypted.
//
// This is the spike's local-directory source, not the network fetcher; see the
// file comment.
func OpenEncryptedMedia(recordJSON []byte, blobDir string, key []byte) (*MediaSource, error) {
	var record waffle.VideoRecord
	if err := json.Unmarshal(recordJSON, &record); err != nil {
		return nil, fmt.Errorf("mobile: media record: %w", err)
	}
	if err := record.Validate(); err != nil {
		return nil, err
	}
	if record.Media.Kind != waffle.MediaKindEncrypted {
		return nil, fmt.Errorf("mobile: media is %s, not encrypted", record.Media.Kind)
	}
	// Validate checks the shape for every scheme; Playable adds that this build
	// implements the scheme.
	if !record.Media.Playable() {
		return nil, fmt.Errorf("mobile: media scheme %q is not playable", record.Media.Scheme)
	}
	if len(key) != media.KeySize {
		return nil, media.ErrKeySize
	}
	if blobDir == "" {
		return nil, fmt.Errorf("mobile: OpenEncryptedMedia needs a blob directory")
	}

	durations := make([]int64, len(record.Media.Segments))
	for i, segment := range record.Media.Segments {
		durations[i] = segment.DurationMs
	}
	starts, total := media.SegmentStarts(durations)
	return &MediaSource{
		blobDir:   blobDir,
		key:       append([]byte(nil), key...),
		count:     uint32(len(record.Media.Segments)),
		initRef:   record.Media.Init,
		segments:  record.Media.Segments,
		durations: durations,
		starts:    starts,
		total:     total,
	}, nil
}

// SegmentCount is the number of segments in play order.
func (m *MediaSource) SegmentCount() int {
	return int(m.count)
}

// SegmentDurationMs is segment i's duration. An index outside the list returns
// 0, so a manifest builder can ask without special-casing.
func (m *MediaSource) SegmentDurationMs(i int) int64 {
	if i < 0 || i >= len(m.durations) {
		return 0
	}
	return m.durations[i]
}

// SegmentStartMs is segment i's start, the sum of the durations before it. An
// index outside the list returns 0.
func (m *MediaSource) SegmentStartMs(i int) int64 {
	if i < 0 || i >= len(m.starts) {
		return 0
	}
	return m.starts[i]
}

// DurationMs is the whole clip's duration, the sum of the segment durations.
func (m *MediaSource) DurationMs() int64 {
	return m.total
}

// SegmentAt is the index of the segment covering positionMs, clamped to the
// first and last segment, so a seek never needs its own bounds checks.
func (m *MediaSource) SegmentAt(positionMs int64) int {
	return media.SegmentAt(m.durations, positionMs)
}

// CodecInit returns the decrypted fragmented-MP4 init (ftyp + moov). It is not
// called Init because gomobile turns any Go method named Init* into an
// Objective-C initializer, which clang rejects: "init methods must return a type
// related to the receiver type".
func (m *MediaSource) CodecInit() ([]byte, error) {
	return m.open(media.KindInit, 0, m.initRef)
}

// Segment returns decrypted segment i, which starts with its fMP4 boxes
// (styp/moof + mdat). An index outside [0, SegmentCount()) fails with
// ErrSegmentIndex.
func (m *MediaSource) Segment(i int) ([]byte, error) {
	if i < 0 || i >= int(m.count) {
		return nil, fmt.Errorf("%w: %d of %d", ErrSegmentIndex, i, m.count)
	}
	return m.open(media.KindSegment, uint32(i), m.segments[i].Blob)
}

// open reads the blob a reference names and decrypts it as its place in the
// record: kind and index, with the record's segment count.
func (m *MediaSource) open(kind media.Kind, index uint32, ref spaces.BlobRef) ([]byte, error) {
	sealed, err := m.readBlob(ref.Ref.Link, ref.Size)
	if err != nil {
		return nil, err
	}
	plain, err := media.Open(m.key, kind, index, m.count, sealed)
	if err != nil {
		return nil, fmt.Errorf("mobile: open %s %d: %w", kindName(kind), index, err)
	}
	return plain, nil
}

// readBlob loads one blob file by CID and checks it is the declared size and
// hashes to that CID. The CID is validated first, so it is a safe file name and
// not, for example, a path traversal. The record's size is already bounded by
// the lexicon, and at most one byte more is read, so an oversized file is never
// held in memory whole.
func (m *MediaSource) readBlob(cid string, size int64) ([]byte, error) {
	if err := blob.ValidateCID(cid); err != nil {
		return nil, fmt.Errorf("mobile: blob reference: %w", err)
	}
	file, err := os.Open(filepath.Join(m.blobDir, cid))
	if err != nil {
		return nil, fmt.Errorf("mobile: read blob %s: %w", cid, err)
	}
	defer file.Close()
	sealed, err := io.ReadAll(io.LimitReader(file, size+1))
	if err != nil {
		return nil, fmt.Errorf("mobile: read blob %s: %w", cid, err)
	}
	if int64(len(sealed)) != size {
		return nil, fmt.Errorf("%w: %s", ErrBlobSize, cid)
	}
	actual, err := blob.CIDForRaw(bytes.NewReader(sealed))
	if err != nil {
		return nil, fmt.Errorf("mobile: hash blob %s: %w", cid, err)
	}
	if actual != cid {
		return nil, fmt.Errorf("%w: %s", ErrBlobCID, cid)
	}
	return sealed, nil
}

// kindName names a blob kind for an error message.
func kindName(kind media.Kind) string {
	switch kind {
	case media.KindInit:
		return "init"
	case media.KindSegment:
		return "segment"
	case media.KindPoster:
		return "poster"
	}
	return "blob"
}

// DemoMediaKey is the fixed content key of the committed demo fixture in
// fixtures/media/demo-encrypted, so the apps can play it on the simulator and
// emulator before group keys exist. TEMPORARY: public test material, never used
// for real media.
func DemoMediaKey() []byte {
	return media.DemoKey()
}

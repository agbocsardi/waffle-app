package media

// Player read path (media spike). OpenEncryptedMedia turns a record into a
// MediaSource the apps play from: it decrypts the init and the segments that a
// manifest needs. This is the LOCAL-DIRECTORY stand-in for the network fetcher:
// a real reader fetches each blob from the author's PDS by CID and decrypts it
// with the group key, while here the blobs come from a directory on disk. The
// decryption, the CID check and the timeline arithmetic are the shipped rules,
// so only the fetch swaps out later.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"tangled.org/agbocsardi.com/sippy/core/atproto/spaces"
	"tangled.org/agbocsardi.com/sippy/core/blob"
	coremedia "tangled.org/agbocsardi.com/sippy/core/media"
	"tangled.org/agbocsardi.com/sippy/core/waffle"
)

// Errors a player can tell apart.
var (
	// ErrSegmentIndex means the segment index is outside the record's list.
	ErrSegmentIndex = errors.New("mobile: segment index out of range")
	// ErrBlobCID means a blob file's content does not hash to the CID the
	// record names: local storage changed under the record, so it is not the
	// blob that was sealed.
	ErrBlobCID = waffle.ErrBlobCID
	// ErrBlobSize means a blob file is not the size the record declares. The
	// declared size is bounded by the lexicon, so reading stops there.
	ErrBlobSize = waffle.ErrBlobSize
)

// MediaSource is the player's view of one encrypted waffle: the timeline the
// record describes and the plain fMP4 bytes behind it. It holds no network
// code and no state the apps must maintain; every call reads the blob it needs
// from the directory the source was opened on, so a segment that fails to
// decrypt or hash does not poison the others.
type MediaSource struct {
	blobDir     string
	key         []byte
	count       uint32
	initRef     spaces.BlobRef
	metadataRef *spaces.BlobRef
	segments    []waffle.Segment
	durations   []int64
	starts      []int64
	total       int64
	// fetcher downloads and returns verified blob bytes when a blob is not in
	// blobDir. Nil keeps the source local-directory only.
	fetcher func(ref spaces.BlobRef) ([]byte, error)
}

// OpenEncryptedMedia validates an app.sippy.temp.video record and opens the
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
func parseVideoRecord(recordJSON []byte) (waffle.VideoRecord, error) {
	var record waffle.VideoRecord
	if err := json.Unmarshal(recordJSON, &record); err != nil {
		return waffle.VideoRecord{}, fmt.Errorf("mobile: media record: %w", err)
	}
	if err := record.Validate(); err != nil {
		return waffle.VideoRecord{}, err
	}
	return record, nil
}

func requireBlobDir(blobDir, caller string) error {
	if blobDir == "" {
		return fmt.Errorf("mobile: %s needs a blob directory", caller)
	}
	return nil
}

func OpenEncryptedMedia(recordJSON []byte, blobDir string, key []byte) (*MediaSource, error) {
	record, err := parseVideoRecord(recordJSON)
	if err != nil {
		return nil, err
	}
	return newMediaSource(record, blobDir, key, nil)
}

// newMediaSource validates a decoded video record and builds the timeline and
// blob access for it. fetcher may be nil for a local-directory-only source.
// NewSource validates record and builds a MediaSource over blobDir.
func NewSource(record waffle.VideoRecord, blobDir string, key []byte, fetcher func(ref spaces.BlobRef) ([]byte, error)) (*MediaSource, error) {
	return newMediaSource(record, blobDir, key, fetcher)
}

func newMediaSource(record waffle.VideoRecord, blobDir string, key []byte, fetcher func(ref spaces.BlobRef) ([]byte, error)) (*MediaSource, error) {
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
	if len(key) != coremedia.KeySize {
		return nil, coremedia.ErrKeySize
	}
	if err := requireBlobDir(blobDir, "OpenEncryptedMedia"); err != nil {
		return nil, err
	}

	durations := make([]int64, len(record.Media.Segments))
	for i, segment := range record.Media.Segments {
		durations[i] = segment.DurationMs
	}
	starts, total := coremedia.SegmentStarts(durations)
	return &MediaSource{
		blobDir:     blobDir,
		key:         append([]byte(nil), key...),
		count:       uint32(len(record.Media.Segments)),
		initRef:     record.Media.Init,
		metadataRef: record.Media.Metadata,
		segments:    record.Media.Segments,
		durations:   durations,
		starts:      starts,
		total:       total,
		fetcher:     fetcher,
	}, nil
}

// Keyring unwraps a per-video content key envelope.
type Keyring interface {
	UnwrapVideoKey(spaceURI, authorDID, rkey, viewerDID string, envelopeJSON []byte) ([]byte, error)
}

// OpenEncryptedMediaWithKeyring validates an app.sippy.temp.video record,
// reads and verifies its post-quantum key envelope blob from blobDir, unwraps
// the per-video CEK using keyring, and opens the MediaSource for playback and
// encrypted transcript access.
func OpenEncryptedMediaWithKeyring(recordJSON []byte, blobDir, spaceURI, authorDID, rkey, viewerDID string, keyring Keyring) (*MediaSource, error) {
	if keyring == nil {
		return nil, errors.New("mobile: keyring is required")
	}
	record, err := parseVideoRecord(recordJSON)
	if err != nil {
		return nil, err
	}
	if record.Media.Kind != waffle.MediaKindEncrypted || record.Media.Key == nil || record.Media.Key.Kind != waffle.MediaKeyKindRecipientEnvelope {
		return nil, errors.New("mobile: video record has no supported PQ key envelope")
	}
	if err := requireBlobDir(blobDir, "OpenEncryptedMediaWithKeyring"); err != nil {
		return nil, err
	}
	tmp := &MediaSource{blobDir: blobDir}
	envBytes, err := tmp.readBlob(record.Media.Key.Envelope)
	if err != nil {
		return nil, fmt.Errorf("mobile: read key envelope: %w", err)
	}
	cek, err := keyring.UnwrapVideoKey(spaceURI, authorDID, rkey, viewerDID, envBytes)
	if err != nil {
		return nil, err
	}
	return newMediaSource(record, blobDir, cek, nil)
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
	return coremedia.SegmentAt(m.durations, positionMs)
}

// CodecInit returns the decrypted fragmented-MP4 init (ftyp + moov). It is not
// called Init because gomobile turns any Go method named Init* into an
// Objective-C initializer, which clang rejects: "init methods must return a type
// related to the receiver type".
func (m *MediaSource) CodecInit() ([]byte, error) {
	return m.open(coremedia.KindInit, 0, m.initRef)
}

// Segment returns decrypted segment i, which starts with its fMP4 boxes
// (styp/moof + mdat). An index outside [0, SegmentCount()) fails with
// ErrSegmentIndex.
func (m *MediaSource) Segment(i int) ([]byte, error) {
	if i < 0 || i >= int(m.count) {
		return nil, fmt.Errorf("%w: %d of %d", ErrSegmentIndex, i, m.count)
	}
	return m.open(coremedia.KindSegment, uint32(i), m.segments[i].Blob)
}

// HasMetadata reports whether the record carries an optional encrypted
// metadata blob (kind 4, e.g. on-device timestamped transcript).
func (m *MediaSource) HasMetadata() bool {
	return m != nil && m.metadataRef != nil
}

// MetadataJSON reads, verifies, and decrypts the optional kind-4 metadata blob.
// Returns nil bytes and nil error when the record has no metadata blob.
func (m *MediaSource) MetadataJSON() ([]byte, error) {
	if m == nil || m.metadataRef == nil {
		return nil, nil
	}
	return m.open(coremedia.KindMetadata, 0, *m.metadataRef)
}

// TranscriptSnippetAt decrypts the video's encrypted metadata blob and returns
// the transcript utterance covering positionMs (or empty string if absent).
func (m *MediaSource) TranscriptSnippetAt(positionMs int64) (string, error) {
	raw, err := m.MetadataJSON()
	if err != nil || len(raw) == 0 {
		return "", err
	}
	meta, err := coremedia.UnmarshalMetadata(raw)
	if err != nil {
		if errors.Is(err, coremedia.ErrMetadataVersion) {
			return "", nil
		}
		return "", err
	}
	return meta.SnippetAt(positionMs), nil
}

// FormatReplySnippet formats a copyable timestamped reply quote for external
// chat apps, e.g. `0:29 re:"and then the cat jumped in the soup"` (or `0:29`
// when no transcript covers positionMs).
func (m *MediaSource) FormatReplySnippet(positionMs int64) (string, error) {
	meta, err := m.decodedMetadata()
	if err != nil {
		return "", err
	}
	return meta.FormatReplySnippet(positionMs), nil
}

// FormatNoteReply formats a viewer's timestamped note (for the After sheet's
// copy/share button), automatically quoting the encrypted transcript segment
// covering positionMs when present.
func (m *MediaSource) FormatNoteReply(positionMs int64, sender, note string) (string, error) {
	meta, err := m.decodedMetadata()
	if err != nil {
		return "", err
	}
	return meta.FormatNoteReply(positionMs, sender, note), nil
}

func (m *MediaSource) decodedMetadata() (coremedia.Metadata, error) {
	raw, err := m.MetadataJSON()
	if err != nil {
		return coremedia.Metadata{}, err
	}
	if len(raw) == 0 {
		return coremedia.Metadata{}, nil
	}
	meta, err := coremedia.UnmarshalMetadata(raw)
	if err != nil {
		if errors.Is(err, coremedia.ErrMetadataVersion) {
			return coremedia.Metadata{}, nil
		}
		return coremedia.Metadata{}, err
	}
	return meta, nil
}

// open reads the blob a reference names and decrypts it as its place in the
// record: kind and index, with the record's segment count.
func (m *MediaSource) open(kind coremedia.Kind, index uint32, ref spaces.BlobRef) ([]byte, error) {
	sealed, err := m.readBlob(ref)
	if err != nil {
		return nil, err
	}
	plain, err := coremedia.Open(m.key, kind, index, m.count, sealed)
	if err != nil {
		return nil, fmt.Errorf("mobile: open %s %d: %w", kindName(kind), index, err)
	}
	return plain, nil
}

// readBlob loads one blob file by CID and checks it is the declared size and
// hashes to that CID. The CID is validated first, so it is a safe file name and
// not, for example, a path traversal. The record's size is already bounded by
// the lexicon, and at most one byte more is read, so an oversized file is never
// held in memory whole. When the file is missing and a fetcher is configured,
// the verified fetched bytes are written atomically to the cache before use.
func (m *MediaSource) readBlob(ref spaces.BlobRef) ([]byte, error) {
	cid, size := ref.Ref.Link, ref.Size
	if err := blob.ValidateCID(cid); err != nil {
		return nil, fmt.Errorf("mobile: blob reference: %w", err)
	}
	path := filepath.Join(m.blobDir, cid)
	sealed, err := readCachedBlob(path, cid, ref, size)
	if err == nil {
		return sealed, nil
	}
	if !errors.Is(err, os.ErrNotExist) || m.fetcher == nil {
		return nil, err
	}
	sealed, err = m.fetcher(ref)
	if err != nil {
		return nil, fmt.Errorf("mobile: fetch blob %s: %w", cid, err)
	}
	if err := waffle.VerifyBlob(ref, sealed); err != nil {
		return nil, fmt.Errorf("%w: %s", err, cid)
	}
	// The cache is an optimization; if writing it fails, the verified bytes are
	// still usable for this read.
	_ = writeBlobAtomic(m.blobDir, cid, sealed)
	return sealed, nil
}

// ReadLocal loads and verifies one sealed blob from blobDir by CID.
func ReadLocal(blobDir string, ref spaces.BlobRef) ([]byte, error) {
	cid, size := ref.Ref.Link, ref.Size
	if err := blob.ValidateCID(cid); err != nil {
		return nil, fmt.Errorf("mobile: blob reference: %w", err)
	}
	return readCachedBlob(filepath.Join(blobDir, cid), cid, ref, size)
}

// WriteBlobAtomic caches verified blob bytes under dir/cid atomically.
func WriteBlobAtomic(dir, cid string, data []byte) error { return writeBlobAtomic(dir, cid, data) }

func readCachedBlob(path, cid string, ref spaces.BlobRef, size int64) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("mobile: read blob %s: %w", cid, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("mobile: read blob %s: not a regular file", cid)
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("mobile: read blob %s: %w", cid, err)
	}
	defer file.Close()
	sealed, err := io.ReadAll(io.LimitReader(file, size+1))
	if err != nil {
		return nil, fmt.Errorf("mobile: read blob %s: %w", cid, err)
	}
	if err := waffle.VerifyBlob(ref, sealed); err != nil {
		return nil, fmt.Errorf("%w: %s", err, cid)
	}
	return sealed, nil
}

// writeBlobAtomic writes verified blob bytes to dir/cid through a temporary
// file in the same directory and a rename, so a crash never leaves a partial
// blob under its CID name.
func writeBlobAtomic(dir, cid string, data []byte) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".blob-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, filepath.Join(dir, cid))
}

// kindName names a blob kind for an error message.
func kindName(kind coremedia.Kind) string {
	switch kind {
	case coremedia.KindInit:
		return "init"
	case coremedia.KindSegment:
		return "segment"
	case coremedia.KindPoster:
		return "poster"
	case coremedia.KindMetadata:
		return "metadata"
	}
	return "blob"
}

// DemoMediaKey is the fixed content key of the committed demo fixture in
// fixtures/media/demo-encrypted, so the apps can play it on the simulator and
// emulator before group keys exist. TEMPORARY: public test material, never used
// for real coremedia.
func DemoMediaKey() []byte {
	return coremedia.DemoKey()
}

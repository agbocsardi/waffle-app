// Package media implements Waffle's encrypted media format: one fresh
// AES-256-GCM content key per video, and the init, every segment and the poster
// each sealed as its own blob.
//
// # Byte layout
//
// A sealed blob is the GCM ciphertext followed by the 16-byte tag:
//
//	sealed = ciphertext ‖ tag
//
// The 12-byte nonce is never stored; it is derived from the blob's place, so
// every blob of a video has a distinct nonce without any extra bytes:
//
//	nonce[0]    blob kind (1 init, 2 segment, 3 poster, 4 metadata)
//	nonce[1:4]  zero
//	nonce[4:12] index as uint64 big-endian (0 for init, poster and metadata)
//
// The associated data binds the blob to its record:
//
//	Scheme bytes ‖ 0x00 ‖ kind byte ‖ index as uint32 big-endian ‖
//	count as uint32 big-endian
//
// The 0x00 separates the scheme name from the binary fields. count is the
// video's segment count for every kind, so a blob cannot move to another
// position, another video or a shortened segment list without failing
// authentication. Because the key is unique per video, a nonce only has to be
// unique within one video.
package media

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
)

// Scheme is the record's media scheme these blobs belong to.
const Scheme = "app.waffle.temp.defs#schemeSegmentedAesGcmV1"

// Kind names the blob a sealed value holds.
type Kind byte

const (
	// KindInit is the fragmented-MP4 init (codec setup).
	KindInit Kind = 1
	// KindSegment is one media segment.
	KindSegment Kind = 2
	// KindPoster is the still frame.
	KindPoster Kind = 3
	// KindMetadata is the optional private JSON metadata blob (transcripts, etc.).
	KindMetadata Kind = 4

	// KeySize is the content key length: AES-256.
	KeySize = 32
	// NonceSize is the GCM nonce length.
	NonceSize = 12
	// TagSize is the GCM tag length appended to every ciphertext.
	TagSize = 16
)

// Errors a caller can tell apart.
var (
	// ErrKeySize means the content key is not KeySize bytes.
	ErrKeySize = errors.New("media: content key must be 32 bytes")
	// ErrKind means the blob kind is not one of KindInit, KindSegment,
	// KindPoster or KindMetadata.
	ErrKind = errors.New("media: unknown blob kind")
	// ErrIndex means the index does not address the blob: init, poster and
	// metadata use index 0, a segment index must be below count.
	ErrIndex = errors.New("media: blob index out of range")
	// ErrCount means count is zero.
	ErrCount = errors.New("media: segment count must be positive")
	// ErrSealed means the sealed blob is shorter than a tag.
	ErrSealed = errors.New("media: sealed blob is too short")
	// ErrAuth means the blob did not authenticate: wrong key, kind, index or
	// count, or tampered, truncated or extended bytes.
	ErrAuth = errors.New("media: blob authentication failed")
)

// NewContentKey returns a fresh random 256-bit content key for one video.
func NewContentKey() ([]byte, error) {
	key := make([]byte, KeySize)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("media: read random key: %w", err)
	}
	return key, nil
}

// Seal encrypts and authenticates one blob. index, count and kind must match
// the blob's place in the record: init and poster take index 0, a segment takes
// its position, and count is the video's segment count for every kind.
func Seal(key []byte, kind Kind, index, count uint32, plaintext []byte) ([]byte, error) {
	aead, nonce, ad, err := setup(key, kind, index, count)
	if err != nil {
		return nil, err
	}
	return aead.Seal(nil, nonce, plaintext, ad), nil
}

// Open decrypts and authenticates one blob sealed by Seal with the same key,
// kind, index and count. Any mismatch, or any change to the sealed bytes,
// returns an error wrapping ErrAuth.
func Open(key []byte, kind Kind, index, count uint32, sealed []byte) ([]byte, error) {
	aead, nonce, ad, err := setup(key, kind, index, count)
	if err != nil {
		return nil, err
	}
	if len(sealed) < TagSize {
		return nil, ErrSealed
	}
	plaintext, err := aead.Open(nil, nonce, sealed, ad)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrAuth, err)
	}
	return plaintext, nil
}

// setup checks the frame and builds the AEAD, nonce and associated data for a
// blob's place.
func setup(key []byte, kind Kind, index, count uint32) (cipher.AEAD, []byte, []byte, error) {
	if len(key) != KeySize {
		return nil, nil, nil, ErrKeySize
	}
	if kind != KindInit && kind != KindSegment && kind != KindPoster && kind != KindMetadata {
		return nil, nil, nil, ErrKind
	}
	if count == 0 {
		return nil, nil, nil, ErrCount
	}
	if kind == KindSegment {
		if index >= count {
			return nil, nil, nil, ErrIndex
		}
	} else if index != 0 {
		return nil, nil, nil, ErrIndex
	}

	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("media: cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("media: gcm: %w", err)
	}
	return aead, nonceFor(kind, index), associatedData(kind, index, count), nil
}

// nonceFor derives the blob's nonce; see the package comment.
func nonceFor(kind Kind, index uint32) []byte {
	nonce := make([]byte, NonceSize)
	nonce[0] = byte(kind)
	binary.BigEndian.PutUint64(nonce[4:], uint64(index))
	return nonce
}

// associatedData derives the blob's associated data; see the package comment.
func associatedData(kind Kind, index, count uint32) []byte {
	ad := make([]byte, 0, len(Scheme)+1+1+4+4)
	ad = append(ad, Scheme...)
	ad = append(ad, 0x00, byte(kind))
	ad = binary.BigEndian.AppendUint32(ad, index)
	ad = binary.BigEndian.AppendUint32(ad, count)
	return ad
}

// demoContentKey is the fixed content key of the demo fixtures in
// fixtures/media/demo-encrypted. It is public test material, spelled out so it
// can never be mistaken for a secret: never seal real media with it.
const demoContentKey = "waffle-demo-media-key-32-bytes!!"

// DemoKey returns a copy of the demo fixtures' content key. It exists so the
// apps and the fixture generator can open the committed demo media; real keys
// come from the record's group key (spec/group-keys.md). TEMPORARY: demo and
// test material only.
func DemoKey() []byte {
	return []byte(demoContentKey)
}

// SegmentStarts returns the start time of every segment in milliseconds, the
// sum of the durations before it, and the total duration. Starts are computed,
// never stored, so a record cannot disagree with itself. An empty list has no
// starts and a zero total.
func SegmentStarts(durationsMs []int64) ([]int64, int64) {
	if len(durationsMs) == 0 {
		return nil, 0
	}
	starts := make([]int64, len(durationsMs))
	var total int64
	for i, duration := range durationsMs {
		starts[i] = total
		total += duration
	}
	return starts, total
}

// SegmentAt returns the index of the segment covering positionMs. A position
// before the start clamps to the first segment and one at or past the end
// clamps to the last, so a player never has to special-case its bounds. The
// durations must be positive, as record validation guarantees; an empty list
// returns 0.
func SegmentAt(durationsMs []int64, positionMs int64) int {
	last := len(durationsMs) - 1
	if last < 0 || positionMs < 0 {
		return 0
	}
	var start int64
	for i, duration := range durationsMs {
		if positionMs < start+duration {
			return i
		}
		start += duration
	}
	return last
}

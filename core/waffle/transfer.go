package waffle

import (
	"bytes"
	"errors"
	"fmt"
	"time"

	"github.com/agbocsardi/waffle-app/core/atproto/spaces"
	"github.com/agbocsardi/waffle-app/core/blob"
	"github.com/agbocsardi/waffle-app/core/media"
)

// Sealer consumes a single encode in order. Only references survive each
// call, so the app can persist and release ciphertext one fragment at a time.
// Use from one goroutine. Retry uploads from sealed bytes, never by resealing.
type Sealer struct {
	key    []byte
	record VideoRecord
	next   int
}

func NewSealer(durations []int64) (*Sealer, error) {
	if len(durations) == 0 || len(durations) > maxSegments {
		return nil, errors.New("invalid segment count")
	}
	m := Media{Kind: MediaKindEncrypted, Scheme: media.Scheme, Segments: make([]Segment, len(durations))}
	for i, d := range durations {
		if d < minSegmentDurationMs || d > maxSegmentDurationMs {
			return nil, fmt.Errorf("invalid segment duration at %d", i)
		}
		m.Segments[i].DurationMs = d
	}
	key, err := media.NewContentKey()
	if err != nil {
		return nil, err
	}
	_, total := media.SegmentStarts(durations)
	return &Sealer{key: key, next: -1, record: VideoRecord{Type: CollectionVideo, CreatedAt: time.Now().UTC().Format(time.RFC3339Nano), DurationMs: total, Media: m}}, nil
}

// Add takes the init at -1 followed by segments 0 through count-1.
func (s *Sealer) Add(i int, plain []byte) ([]byte, error) {
	m := &s.record.Media
	if i != s.next || i >= len(m.Segments) {
		return nil, errors.New("unexpected media part")
	}
	kind, index, limit := media.KindInit, uint32(0), maxInitBytes
	ref := &m.Init
	if i >= 0 {
		kind, index, limit = media.KindSegment, uint32(i), maxSegmentBytes
		ref = &m.Segments[i].Blob
	}
	if len(plain) == 0 || len(plain) > limit-media.TagSize {
		return nil, fmt.Errorf("invalid part size at %d", i)
	}
	sealed, err := media.Seal(s.key, kind, index, uint32(len(m.Segments)), plain)
	if err != nil {
		return nil, err
	}
	s.next++
	cid, err := blob.CIDForRaw(bytes.NewReader(sealed))
	if err != nil {
		return nil, err
	}
	ref.Type, ref.MimeType, ref.Size, ref.Ref.Link = "blob", octetStreamMime, int64(len(sealed)), cid
	return sealed, nil
}

// Finish returns the publishable record separately from the local content key.
func (s *Sealer) Finish() (VideoRecord, []byte, error) {
	if err := s.record.Validate(); err != nil {
		return VideoRecord{}, nil, err
	}
	return s.record, bytes.Clone(s.key), nil
}

// PartRef rejects unplayable records before the caller requests any bytes.
func (r VideoRecord) PartRef(i int) (spaces.BlobRef, error) {
	if r.Type != CollectionVideo || r.Media.Kind != MediaKindEncrypted || !r.Media.Playable() {
		return spaces.BlobRef{}, errors.New("expected playable encrypted video")
	}
	if i == -1 {
		return r.Media.Init, nil
	}
	if i < 0 || i >= len(r.Media.Segments) {
		return spaces.BlobRef{}, errors.New("invalid segment index")
	}
	return r.Media.Segments[i].Blob, nil
}

// OpenPart checks the wire bytes before handing authenticated fMP4 to a player.
func (r VideoRecord) OpenPart(key []byte, i int, sealed []byte) ([]byte, error) {
	ref, err := r.PartRef(i)
	if err != nil {
		return nil, err
	}
	if err = VerifyBlob(ref, sealed); err != nil {
		return nil, err
	}
	kind, index := media.KindSegment, uint32(i)
	if i == -1 {
		kind, index = media.KindInit, 0
	}
	return media.Open(key, kind, index, uint32(len(r.Media.Segments)), sealed)
}

var (
	ErrBlobSize = errors.New("blob size does not match the record")
	ErrBlobCID  = errors.New("blob content does not match its CID")
)

func VerifyBlob(ref spaces.BlobRef, sealed []byte) error {
	if int64(len(sealed)) != ref.Size {
		return ErrBlobSize
	}
	cid, err := blob.CIDForRaw(bytes.NewReader(sealed))
	if err != nil {
		return err
	}
	if cid != ref.Ref.Link {
		return ErrBlobCID
	}
	return nil
}

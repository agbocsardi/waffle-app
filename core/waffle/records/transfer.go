package records

import (
	"bytes"
	"errors"
	"fmt"
	"time"

	"tangled.org/agbocsardi.com/sippy/core/atproto/spaces"
	"tangled.org/agbocsardi.com/sippy/core/blob"
	"tangled.org/agbocsardi.com/sippy/core/media"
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

// AddMetadata seals optional private JSON metadata (e.g. on-device timestamped
// transcript) as blob kind 4 under the video's content key. May be called at
// most once per Sealer so the kind-4 nonce is never reused.
func (s *Sealer) AddMetadata(meta media.Metadata) ([]byte, error) {
	m := &s.record.Media
	if m.Metadata != nil {
		return nil, errors.New("metadata already sealed")
	}
	plain, err := media.MarshalMetadata(meta)
	if err != nil {
		return nil, err
	}
	if len(plain) > maxMetadataBlobBytes-media.TagSize {
		return nil, errors.New("metadata exceeds maximum blob size")
	}
	sealed, err := media.Seal(s.key, media.KindMetadata, 0, uint32(len(m.Segments)), plain)
	if err != nil {
		return nil, err
	}
	cid, err := blob.CIDForRaw(bytes.NewReader(sealed))
	if err != nil {
		return nil, err
	}
	ref := spaces.BlobRef{Type: "blob", MimeType: octetStreamMime, Size: int64(len(sealed))}
	ref.Ref.Link = cid
	m.Metadata = &ref
	return sealed, nil
}

// AttachKeyEnvelope hashes a recipient PQ envelope blob and attaches it to
// r.Media.Key as a #recipientEnvelopeKey union member.
func (r *VideoRecord) AttachKeyEnvelope(scheme string, envelope []byte) error {
	if r.Media.Kind != MediaKindEncrypted {
		return errors.New("expected encrypted media")
	}
	if scheme == "" || len(scheme) > maxSchemeBytes {
		return errors.New("invalid key scheme")
	}
	if len(envelope) == 0 || len(envelope) > maxEnvelopeBlobBytes {
		return errors.New("invalid key envelope size")
	}
	cid, err := blob.CIDForRaw(bytes.NewReader(envelope))
	if err != nil {
		return err
	}
	ref := spaces.BlobRef{Type: "blob", MimeType: octetStreamMime, Size: int64(len(envelope))}
	ref.Ref.Link = cid
	r.Media.Key = &MediaKey{
		Kind:     MediaKeyKindRecipientEnvelope,
		Scheme:   scheme,
		Envelope: ref,
	}
	return nil
}

// OpenMetadata verifies, decrypts, and parses the optional kind-4 metadata
// blob attached to r.
func (r VideoRecord) OpenMetadata(key, sealed []byte) (media.Metadata, error) {
	if r.Type != CollectionVideo || r.Media.Kind != MediaKindEncrypted || !r.Media.Playable() {
		return media.Metadata{}, errors.New("expected playable encrypted video")
	}
	if r.Media.Metadata == nil {
		return media.Metadata{}, errors.New("record has no metadata blob")
	}
	if err := VerifyBlob(*r.Media.Metadata, sealed); err != nil {
		return media.Metadata{}, err
	}
	plain, err := media.Open(key, media.KindMetadata, 0, uint32(len(r.Media.Segments)), sealed)
	if err != nil {
		return media.Metadata{}, err
	}
	return media.UnmarshalMetadata(plain)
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

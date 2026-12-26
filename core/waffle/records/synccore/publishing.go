package synccore

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"

	"tangled.org/agbocsardi.com/sippy/core/atproto/spaces"
	"tangled.org/agbocsardi.com/sippy/core/groupkeys"
	"tangled.org/agbocsardi.com/sippy/core/media"
)

func (e *Engine) FetchVideoRecord(ctx context.Context, viewer spaces.Account, space, authorDID, rkey string) (VideoRecord, error) {
	if err := e.validate(); err != nil {
		return VideoRecord{}, err
	}
	canonical, ok := CanonicalConversationSpace(space)
	if !ok {
		return VideoRecord{}, fmt.Errorf("waffle: invalid conversation space URI %q", space)
	}
	space = canonical
	if !validVideoAuthorDID(authorDID) {
		return VideoRecord{}, fmt.Errorf("waffle: invalid author DID %q", authorDID)
	}
	if !validVideoRKey(rkey) {
		return VideoRecord{}, fmt.Errorf("waffle: invalid video record key %q", rkey)
	}
	cred, err := e.PDS.GetSpaceCredential(ctx, viewer, space, e.Signer)
	if err != nil {
		return VideoRecord{}, fmt.Errorf("waffle: conversation credential: %w", permissionDeniedWrap(err))
	}
	var rec VideoRecord
	if _, err := e.PDS.GetRecord(ctx, cred, authorDID, CollectionVideo, rkey, &rec); err != nil {
		return VideoRecord{}, fmt.Errorf("waffle: get video record: %w", err)
	}
	if err := rec.Validate(); err != nil {
		return VideoRecord{}, err
	}
	return rec, nil
}

func (e *Engine) DownloadVerifiedBlob(ctx context.Context, viewer spaces.Account, space, authorDID string, ref spaces.BlobRef) ([]byte, error) {
	if err := e.validate(); err != nil {
		return nil, err
	}
	canonical, ok := CanonicalConversationSpace(space)
	if !ok {
		return nil, fmt.Errorf("waffle: invalid conversation space URI %q", space)
	}
	space = canonical
	if !validVideoAuthorDID(authorDID) {
		return nil, fmt.Errorf("waffle: invalid author DID %q", authorDID)
	}
	if err := validateDownloadBlobRef(ref); err != nil {
		return nil, err
	}
	cred, err := e.PDS.GetSpaceCredential(ctx, viewer, space, e.Signer)
	if err != nil {
		return nil, fmt.Errorf("waffle: conversation credential: %w", permissionDeniedWrap(err))
	}
	return e.DownloadVerifiedBlobWithCred(ctx, cred, authorDID, ref)
}

// DownloadVerifiedBlobWithCred downloads and verifies one blob using an
// existing space credential, so callers can reuse it across init and segments.
func (e *Engine) DownloadVerifiedBlobWithCred(ctx context.Context, cred spaces.Credential, authorDID string, ref spaces.BlobRef) ([]byte, error) {
	if err := e.validate(); err != nil {
		return nil, err
	}
	if !validVideoAuthorDID(authorDID) {
		return nil, fmt.Errorf("waffle: invalid author DID %q", authorDID)
	}
	if err := validateDownloadBlobRef(ref); err != nil {
		return nil, err
	}
	body, _, err := e.PDS.GetBlob(ctx, cred, authorDID, ref.Ref.Link)
	if err != nil {
		return nil, fmt.Errorf("waffle: get blob: %w", err)
	}
	defer body.Close()
	data, err := io.ReadAll(io.LimitReader(body, ref.Size+1))
	if err != nil {
		return nil, fmt.Errorf("waffle: read blob: %w", err)
	}
	if err := VerifyBlob(ref, data); err != nil {
		return nil, fmt.Errorf("%w: %s", err, ref.Ref.Link)
	}
	return data, nil
}

func (e *Engine) PublishDeclaration(ctx context.Context, actor spaces.Account, rec DeclarationRecord) error {
	if err := e.validate(); err != nil {
		return err
	}
	if !IsValidDID(actor.DID) {
		return errors.New("waffle: PublishDeclaration needs a valid actor DID")
	}
	if err := rec.Validate(); err != nil {
		return err
	}
	if _, err := e.PDS.PutPublicRecord(ctx, actor, CollectionDeclaration, RKeySelf, rec); err != nil {
		return fmt.Errorf("waffle: publish declaration: %w", err)
	}
	return nil
}

// PublishMemberKey validates and writes actor's in-space app.sippy.temp.memberKey
// record (rkey: self) inside conversation space.
func (e *Engine) PublishMemberKey(ctx context.Context, actor spaces.Account, space string, rec MemberKeyRecord) error {
	if err := e.validate(); err != nil {
		return err
	}
	if !IsValidDID(actor.DID) {
		return errors.New("waffle: PublishMemberKey needs a valid actor DID")
	}
	canonical, ok := CanonicalConversationSpace(space)
	if !ok {
		return fmt.Errorf("waffle: invalid conversation space URI %q", space)
	}
	space = canonical
	if err := rec.Validate(); err != nil {
		return err
	}
	if _, err := e.PDS.PutRecord(ctx, actor, space, CollectionMemberKey, RKeySelf, rec); err != nil {
		return fmt.Errorf("waffle: publish memberKey: %w", err)
	}
	return nil
}

// PutKeyBackup validates and writes actor's encrypted app.sippy.temp.keyBackup
// record (rkey: self) into their personal space (creating it if needed).
func (e *Engine) PutKeyBackup(ctx context.Context, actor spaces.Account, rec KeyBackupRecord) error {
	if err := e.validate(); err != nil {
		return err
	}
	if !IsValidDID(actor.DID) {
		return errors.New("waffle: PutKeyBackup needs a valid actor DID")
	}
	if err := rec.Validate(); err != nil {
		return err
	}
	personal, _, _, err := e.personalCredential(ctx, actor, true)
	if err != nil {
		return fmt.Errorf("waffle: ensure personal space: %w", err)
	}
	if _, err := e.PDS.PutRecord(ctx, actor, personal, CollectionKeyBackup, RKeySelf, rec); err != nil {
		return fmt.Errorf("waffle: put keyBackup: %w", err)
	}
	return nil
}

// GetKeyBackup reads and validates actor's encrypted app.sippy.temp.keyBackup
// record from their personal space.
func (e *Engine) GetKeyBackup(ctx context.Context, actor spaces.Account) (KeyBackupRecord, error) {
	if err := e.validate(); err != nil {
		return KeyBackupRecord{}, err
	}
	if !IsValidDID(actor.DID) {
		return KeyBackupRecord{}, errors.New("waffle: GetKeyBackup needs a valid actor DID")
	}
	_, pcred, ok, err := e.personalCredential(ctx, actor, false)
	if err != nil {
		return KeyBackupRecord{}, fmt.Errorf("waffle: personal space credential: %w", err)
	}
	if !ok {
		return KeyBackupRecord{}, fmt.Errorf("waffle: keyBackup: %w", spaces.ErrNotFound)
	}
	var rec KeyBackupRecord
	if _, err := e.PDS.GetRecord(ctx, pcred, actor.DID, CollectionKeyBackup, RKeySelf, &rec); err != nil {
		return KeyBackupRecord{}, fmt.Errorf("waffle: get keyBackup: %w", err)
	}
	if err := rec.Validate(); err != nil {
		return KeyBackupRecord{}, err
	}
	return rec, nil
}

func (e *Engine) SealAndPublishVideo(ctx context.Context, actor spaces.Account, space string, initData []byte, segments [][]byte, durationsMs []int64, aspectW, aspectH int64, meta *media.Metadata, recipientKeys []groupkeys.Recipient) (rkey string, record VideoRecord, cek []byte, err error) {
	if err := e.validate(); err != nil {
		return "", VideoRecord{}, nil, err
	}
	canonical, ok := CanonicalConversationSpace(space)
	if !ok {
		return "", VideoRecord{}, nil, fmt.Errorf("waffle: invalid conversation space URI %q", space)
	}
	space = canonical
	if len(segments) != len(durationsMs) {
		return "", VideoRecord{}, nil, errors.New("waffle: segment count does not match durations")
	}
	sealer, err := NewSealer(durationsMs)
	if err != nil {
		return "", VideoRecord{}, nil, err
	}
	sealedInit, err := sealer.Add(-1, initData)
	if err != nil {
		return "", VideoRecord{}, nil, err
	}
	sealedSegments := make([][]byte, len(segments))
	for i := range segments {
		sealed, err := sealer.Add(i, segments[i])
		if err != nil {
			return "", VideoRecord{}, nil, err
		}
		sealedSegments[i] = sealed
	}
	var sealedMeta []byte
	if meta != nil {
		sealedMeta, err = sealer.AddMetadata(*meta)
		if err != nil {
			return "", VideoRecord{}, nil, err
		}
	}
	rec, cek, err := sealer.Finish()
	if err != nil {
		return "", VideoRecord{}, nil, err
	}
	if w, h := CleanAspect(aspectW, aspectH); w > 0 && h > 0 {
		rec.AspectRatio = &AspectRatio{Width: w, Height: h}
	}
	rkey, err = newTID(e.now())
	if err != nil {
		return "", VideoRecord{}, nil, err
	}
	var envelope []byte
	if len(recipientKeys) > 0 {
		envelope, err = groupkeys.WrapCEK(groupkeys.WrapContext{
			SpaceURI:  space,
			AuthorDID: actor.DID,
			RKey:      rkey,
		}, cek, recipientKeys)
		if err != nil {
			return "", VideoRecord{}, nil, err
		}
		if err := rec.AttachKeyEnvelope(groupkeys.SchemeHybridMlKem768X25519V1, envelope); err != nil {
			return "", VideoRecord{}, nil, err
		}
	}
	if err := rec.Validate(); err != nil {
		return "", VideoRecord{}, nil, err
	}
	upload := func(ref spaces.BlobRef, data []byte) error {
		if err := VerifyBlob(ref, data); err != nil {
			return err
		}
		got, err := e.PDS.UploadBlob(ctx, actor, ref.MimeType, bytes.NewReader(data), ref.Size)
		if err != nil {
			return err
		}
		if got != ref {
			return errors.New("waffle: PDS returned a different blob receipt")
		}
		return nil
	}
	if err := upload(rec.Media.Init, sealedInit); err != nil {
		return "", VideoRecord{}, nil, fmt.Errorf("waffle: upload init: %w", err)
	}
	for i, segment := range rec.Media.Segments {
		if err := upload(segment.Blob, sealedSegments[i]); err != nil {
			return "", VideoRecord{}, nil, fmt.Errorf("waffle: upload segment %d: %w", i, err)
		}
	}
	if rec.Media.Metadata != nil {
		if err := upload(*rec.Media.Metadata, sealedMeta); err != nil {
			return "", VideoRecord{}, nil, fmt.Errorf("waffle: upload metadata: %w", err)
		}
	}
	if rec.Media.Key != nil {
		if err := upload(rec.Media.Key.Envelope, envelope); err != nil {
			return "", VideoRecord{}, nil, fmt.Errorf("waffle: upload key envelope: %w", err)
		}
	}
	if _, err := e.PDS.CreateRecord(ctx, actor, space, CollectionVideo, rkey, rec); err != nil {
		return "", VideoRecord{}, nil, fmt.Errorf("waffle: create video record: %w", err)
	}
	return rkey, rec, cek, nil
}

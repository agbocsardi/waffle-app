package browser

import (
	"bytes"
	"context"
	"errors"

	"github.com/agbocsardi/waffle-app/core/atproto/spaces"
	"github.com/agbocsardi/waffle-app/core/waffle"
)

const rkeySelf = "self"

func (c *Client) CreatePersonalSpace(ctx context.Context) (string, error) {
	return c.pds.CreatePersonalSpace(ctx, c.acct, waffle.SpaceTypePersonal)
}

func (c *Client) PutBookmark(ctx context.Context, personalSpace, rkey string, rec waffle.BookmarkRecord) error {
	if err := rec.Validate(); err != nil {
		return err
	}
	_, err := c.pds.PutRecord(ctx, c.acct, personalSpace, waffle.CollectionBookmark, rkey, rec)
	return err
}

func (c *Client) PutReadState(ctx context.Context, personalSpace, rkey string, rec waffle.ReadStateRecord) error {
	if err := rec.Validate(); err != nil {
		return err
	}
	_, err := c.pds.PutRecord(ctx, c.acct, personalSpace, waffle.CollectionReadState, rkey, rec)
	return err
}

func (c *Client) PutKeyBackup(ctx context.Context, personalSpace string, rec waffle.KeyBackupRecord) error {
	if err := rec.Validate(); err != nil {
		return err
	}
	_, err := c.pds.PutRecord(ctx, c.acct, personalSpace, waffle.CollectionKeyBackup, rkeySelf, rec)
	return err
}

func (c *Client) PutSettings(ctx context.Context, convSpace string, rec waffle.SettingsRecord) error {
	if err := rec.Validate(); err != nil {
		return err
	}
	_, err := c.pds.PutRecord(ctx, c.acct, convSpace, waffle.CollectionSettings, rkeySelf, rec)
	return err
}

func (c *Client) PutMemberKey(ctx context.Context, convSpace string, rec waffle.MemberKeyRecord) error {
	if err := rec.Validate(); err != nil {
		return err
	}
	_, err := c.pds.PutRecord(ctx, c.acct, convSpace, waffle.CollectionMemberKey, rkeySelf, rec)
	return err
}

func (c *Client) PutDeclaration(ctx context.Context, rec waffle.DeclarationRecord) error {
	if err := rec.Validate(); err != nil {
		return err
	}
	_, err := c.pds.PutPublicRecord(ctx, c.acct, waffle.CollectionDeclaration, rkeySelf, rec)
	return err
}

func (c *Client) DeleteDeclaration(ctx context.Context) error {
	return c.pds.DeletePublicRecord(ctx, c.acct, waffle.CollectionDeclaration, rkeySelf)
}

func (c *Client) GetDeclaration(ctx context.Context, did string) (waffle.DeclarationRecord, error) {
	var rec waffle.DeclarationRecord
	if _, err := c.pds.GetPublicRecord(ctx, did, waffle.CollectionDeclaration, rkeySelf, &rec); err != nil {
		return waffle.DeclarationRecord{}, err
	}
	if err := rec.Validate(); err != nil {
		return waffle.DeclarationRecord{}, err
	}
	return rec, nil
}

func (c *Client) UploadMetadata(ctx context.Context, r waffle.VideoRecord, sealed []byte) error {
	if r.Media.Kind != waffle.MediaKindEncrypted || r.Media.Metadata == nil {
		return errors.New("video record has no encrypted metadata blob")
	}
	return c.uploadVerifiedBlob(ctx, *r.Media.Metadata, sealed)
}

func (c *Client) UploadKeyEnvelope(ctx context.Context, r waffle.VideoRecord, envelope []byte) error {
	if r.Media.Kind != waffle.MediaKindEncrypted || r.Media.Key == nil || r.Media.Key.Kind != waffle.MediaKeyKindRecipientEnvelope {
		return errors.New("video record has no PQ recipient key envelope")
	}
	return c.uploadVerifiedBlob(ctx, r.Media.Key.Envelope, envelope)
}

func (c *Client) uploadVerifiedBlob(ctx context.Context, ref spaces.BlobRef, data []byte) error {
	if err := waffle.VerifyBlob(ref, data); err != nil {
		return err
	}
	got, err := c.pds.UploadBlob(ctx, c.acct, ref.MimeType, bytes.NewReader(data), ref.Size)
	if err != nil {
		return err
	}
	return checkReceipt(ref, got)
}

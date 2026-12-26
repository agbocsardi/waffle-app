package waffle

import (
	"time"

	"tangled.org/agbocsardi.com/sippy/core/atproto/social"
	"tangled.org/agbocsardi.com/sippy/core/atproto/spaces"
	"tangled.org/agbocsardi.com/sippy/core/groupkeys"
	recordpkg "tangled.org/agbocsardi.com/sippy/core/waffle/records"
)

const (
	CollectionVideo    = recordpkg.CollectionVideo
	SpaceType          = recordpkg.SpaceType
	VideoMimeType      = recordpkg.VideoMimeType
	TypePlainMedia     = recordpkg.TypePlainMedia
	TypeEncryptedMedia = recordpkg.TypeEncryptedMedia
	MediaKindPlain     = recordpkg.MediaKindPlain
	MediaKindEncrypted = recordpkg.MediaKindEncrypted
	MediaKindUnknown   = recordpkg.MediaKindUnknown
	MaxDurationMs      = recordpkg.MaxDurationMs

	SpaceTypePersonal                      = recordpkg.SpaceTypePersonal
	CollectionSettings                     = recordpkg.CollectionSettings
	CollectionMemberKey                    = recordpkg.CollectionMemberKey
	CollectionBookmark                     = recordpkg.CollectionBookmark
	CollectionReadState                    = recordpkg.CollectionReadState
	CollectionKeyBackup                    = recordpkg.CollectionKeyBackup
	CollectionDeclaration                  = recordpkg.CollectionDeclaration
	TypeRecipientEnvelopeKey               = recordpkg.TypeRecipientEnvelopeKey
	MediaKeyKindRecipientEnvelope          = recordpkg.MediaKeyKindRecipientEnvelope
	MediaKeyKindUnknown                    = recordpkg.MediaKeyKindUnknown
	BackupProtectionKindRecoveryKey        = recordpkg.BackupProtectionKindRecoveryKey
	BackupProtectionKindPassphraseArgon2id = recordpkg.BackupProtectionKindPassphraseArgon2id
	BackupProtectionKindUnknown            = recordpkg.BackupProtectionKindUnknown

	ProfileCollection     = recordpkg.ProfileCollection
	ProfileRKey           = recordpkg.ProfileRKey
	MaxProfileAvatarBytes = recordpkg.MaxProfileAvatarBytes

	maxSegmentBytes = recordpkg.MaxSegmentBytes
	octetStreamMime = recordpkg.OctetStreamMime
)

type (
	Media             = recordpkg.Media
	Segment           = recordpkg.Segment
	AspectRatio       = recordpkg.AspectRatio
	VideoRecord       = recordpkg.VideoRecord
	MediaKey          = recordpkg.MediaKey
	SettingsRecord    = recordpkg.SettingsRecord
	MemberSettings    = recordpkg.MemberSettings
	BookmarkRecord    = recordpkg.BookmarkRecord
	ReadStateRecord   = recordpkg.ReadStateRecord
	BackupProtection  = recordpkg.BackupProtection
	KeyBackupRecord   = recordpkg.KeyBackupRecord
	PublicKeyEntry    = recordpkg.PublicKeyEntry
	DeclarationRecord = recordpkg.DeclarationRecord
	MemberKeyRecord   = recordpkg.MemberKeyRecord
	ProfileRecord     = recordpkg.ProfileRecord
	Sealer            = recordpkg.Sealer
)

var (
	ErrBlobSize = recordpkg.ErrBlobSize
	ErrBlobCID  = recordpkg.ErrBlobCID
)

func CleanDurationMs(ms int64) int64 { return recordpkg.CleanDurationMs(ms) }

func CleanAspect(width, height int64) (int64, int64) {
	return recordpkg.CleanAspect(width, height)
}

func ResolveSettings(entries []MemberSettings) (SettingsRecord, bool) {
	return recordpkg.ResolveSettings(entries)
}

func KeyBackupRecordFromSealed(s groupkeys.SealedBackup) KeyBackupRecord {
	return recordpkg.KeyBackupRecordFromSealed(s)
}

func SelectActiveKey(memberKey *MemberKeyRecord, declaration *DeclarationRecord) (PublicKeyEntry, bool) {
	return recordpkg.SelectActiveKey(memberKey, declaration)
}

func ValidateProfileRecord(r ProfileRecord) error {
	return recordpkg.ValidateProfileRecord(r)
}

func ProfileFromBluesky(p social.Profile, timeZone string, now time.Time) (ProfileRecord, string) {
	return recordpkg.ProfileFromBluesky(p, timeZone, now)
}

func NewSealer(durations []int64) (*Sealer, error) { return recordpkg.NewSealer(durations) }

func VerifyBlob(ref spaces.BlobRef, sealed []byte) error {
	return recordpkg.VerifyBlob(ref, sealed)
}

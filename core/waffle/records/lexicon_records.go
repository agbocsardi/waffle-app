package records

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"time"
	"unicode/utf8"

	"strings"

	"tangled.org/agbocsardi.com/sippy/core/atproto/spaces"
	"tangled.org/agbocsardi.com/sippy/core/groupkeys"
)

// Kind is a conversation kind; string alias so snapshots can carry it.
type Kind = string

const (
	// KindGroup is a named group conversation, owned by an atgrp group.
	KindGroup Kind = "group"
	// KindDirect is a 1:1 between two accounts.
	KindDirect Kind = "direct"
)

// IsValidDID reports whether did conforms to strict AT Protocol DID syntax.
func IsValidDID(did string) bool {
	if len(did) < len("did:a:b") || len(did) > 2048 {
		return false
	}
	if !strings.HasPrefix(did, "did:") {
		return false
	}
	rest := did[len("did:"):]
	sep := strings.IndexByte(rest, ':')
	if sep <= 0 || sep == len(rest)-1 {
		return false
	}
	method := rest[:sep]
	for i := 0; i < len(method); i++ {
		c := method[i]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')) {
			return false
		}
	}
	id := rest[sep+1:]
	if id[len(id)-1] == ':' || id[len(id)-1] == '%' {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		ok := (c >= 'a' && c <= 'z') ||
			(c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') ||
			c == '.' || c == '-' || c == '_' || c == ':' || c == '%'
		if !ok {
			return false
		}
	}
	return true
}

func validSpaceKey(key string) bool {
	if len(key) == 0 || len(key) > 512 || key == "." || key == ".." {
		return false
	}
	for i := 0; i < len(key); i++ {
		c := key[i]
		ok := (c >= 'a' && c <= 'z') ||
			(c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') ||
			c == '.' || c == '-' || c == '_' || c == '~' || c == ':'
		if !ok {
			return false
		}
	}
	return true
}

// ParseConversationSpace extracts the owner DID and space key from
// at://<owner>/space/<type>/<key>.
func ParseConversationSpace(uri string) (owner, key string, ok bool) {
	if strings.HasPrefix(uri, "at://") {
		parts := strings.Split(strings.TrimPrefix(uri, "at://"), "/")
		if len(parts) == 4 && IsValidDID(parts[0]) && parts[1] == "space" && parts[2] == SpaceType && validSpaceKey(parts[3]) {
			return parts[0], parts[3], true
		}
	}
	return "", "", false
}

const (
	// SpaceTypePersonal is the owner-only personal sync space type.
	SpaceTypePersonal = "app.sippy.temp.personal"

	// CollectionSettings holds shared conversation settings inside a conversation space.
	CollectionSettings = "app.sippy.temp.settings"
	// CollectionMemberKey holds per-space public PQ keys inside a conversation space.
	CollectionMemberKey = "app.sippy.temp.memberKey"
	// CollectionBookmark holds cold per-conversation membership entries in a personal space.
	CollectionBookmark = "app.sippy.temp.bookmark"
	// CollectionReadState holds hot per-conversation lastSeenAt sidecar cursors in a personal space.
	CollectionReadState = "app.sippy.temp.readState"
	// CollectionKeyBackup holds the encrypted PQ keyring in a personal space.
	CollectionKeyBackup = "app.sippy.temp.keyBackup"
	// CollectionDeclaration holds optional public-repo Sippy membership & PQ keys.
	CollectionDeclaration = "app.sippy.temp.declaration"

	// TypeRecipientEnvelopeKey is the $type of per-video PQ key envelopes in encryptedMedia.key.
	TypeRecipientEnvelopeKey = "app.sippy.temp.defs#recipientEnvelopeKey"

	// MediaKeyKindRecipientEnvelope identifies a #recipientEnvelopeKey union member.
	MediaKeyKindRecipientEnvelope = "recipientEnvelope"
	// MediaKeyKindUnknown identifies an unrecognized encryptedMedia.key union member.
	MediaKeyKindUnknown = "unknown"

	// BackupProtectionKindRecoveryKey identifies a #recoveryKeyV1 union member.
	BackupProtectionKindRecoveryKey = "recoveryKey"
	// BackupProtectionKindPassphraseArgon2id identifies a #passphraseArgon2idV1 union member.
	BackupProtectionKindPassphraseArgon2id = "passphraseArgon2id"
	// BackupProtectionKindUnknown identifies an unrecognized keyBackup.protection union member.
	BackupProtectionKindUnknown = "unknown"

	maxMetadataBlobBytes  = 1000000
	maxEnvelopeBlobBytes  = 512000
	maxSettingsTitleRunes = 100
	maxSettingsTitleBytes = 1000
	maxSpaceURIBytes      = 512
	maxPublicKeyCount     = 16
	minKeyIDBytes         = 16
	maxKeyIDBytes         = 128
	minPublicKeyBytes     = 32
	maxPublicKeyBytes     = 4096
	maxBackupCipherBytes  = 8192
)

// MediaKey is the open union on encryptedMedia.key describing how readers
// obtain the per-video content encryption key (spec/group-keys.md).
type MediaKey struct {
	// Kind is MediaKeyKindRecipientEnvelope or MediaKeyKindUnknown.
	Kind string
	// Scheme is the key-wrapping token for recipientEnvelope keys.
	Scheme string
	// Envelope is the recipient envelope blob for recipientEnvelope keys.
	Envelope spaces.BlobRef
}

// UnmarshalJSON decodes the open encryptedMedia.key union.
func (k *MediaKey) UnmarshalJSON(data []byte) error {
	if string(bytes.TrimSpace(data)) == "null" {
		return nil
	}
	var env struct {
		Type     string          `json:"$type"`
		Scheme   json.RawMessage `json:"scheme"`
		Envelope json.RawMessage `json:"envelope"`
	}
	if err := json.Unmarshal(data, &env); err != nil {
		return err
	}
	switch env.Type {
	case TypeRecipientEnvelopeKey:
		k.Kind = MediaKeyKindRecipientEnvelope
		k.Scheme = decodeString(env.Scheme)
		k.Envelope = decodeBlobRef(env.Envelope)
	default:
		k.Kind = MediaKeyKindUnknown
	}
	return nil
}

// MarshalJSON encodes MediaKey in its lexicon shape.
func (k MediaKey) MarshalJSON() ([]byte, error) {
	switch k.Kind {
	case MediaKeyKindRecipientEnvelope:
		return json.Marshal(struct {
			Type     string         `json:"$type"`
			Scheme   string         `json:"scheme"`
			Envelope spaces.BlobRef `json:"envelope"`
		}{TypeRecipientEnvelopeKey, k.Scheme, k.Envelope})
	default:
		return []byte("{}"), nil
	}
}

func (k MediaKey) validate() error {
	switch k.Kind {
	case MediaKeyKindRecipientEnvelope:
		if k.Scheme == "" || len(k.Scheme) > maxSchemeBytes {
			return fmt.Errorf("key scheme of %d bytes is outside [1, %d]", len(k.Scheme), maxSchemeBytes)
		}
		if err := validateBlob(k.Envelope, octetStreamMime, maxEnvelopeBlobBytes); err != nil {
			return fmt.Errorf("key envelope blob: %w", err)
		}
	case MediaKeyKindUnknown:
		// Open union: unrecognized future schemes decode cleanly.
	default:
		return fmt.Errorf("unknown media key kind %q", k.Kind)
	}
	return nil
}

// SettingsRecord is app.sippy.temp.settings (rkey: "self") inside a
// conversation space. Any member may write their own record; newest updatedAt
// wins (see ResolveSettings).
type SettingsRecord struct {
	Type      string `json:"$type"`
	Title     string `json:"title,omitempty"`
	Days      []int  `json:"days,omitempty"`
	UpdatedAt string `json:"updatedAt"`
}

// Validate checks SettingsRecord against the lexicon constraints.
func (s SettingsRecord) Validate() error {
	if s.Type != CollectionSettings {
		return fmt.Errorf("waffle: settings type %q is not %s", s.Type, CollectionSettings)
	}
	if _, err := time.Parse(time.RFC3339Nano, s.UpdatedAt); err != nil {
		return fmt.Errorf("waffle: settings updatedAt: %w", err)
	}
	if len(s.Title) > maxSettingsTitleBytes || utf8.RuneCountInString(s.Title) > maxSettingsTitleRunes {
		return fmt.Errorf("waffle: settings title exceeds limits")
	}
	if len(s.Days) > 7 {
		return fmt.Errorf("waffle: settings days length %d > 7", len(s.Days))
	}
	for _, d := range s.Days {
		if d < 0 || d > 6 {
			return fmt.Errorf("waffle: settings weekday %d outside [0, 6]", d)
		}
	}
	return nil
}

// MemberSettings pairs a member's DID with their settings record for
// latest-wins resolution.
type MemberSettings struct {
	DID    string
	Record SettingsRecord
}

// ResolveSettings picks the valid settings record with the newest updatedAt
// instant, breaking ties deterministically by DID descending. Invalid records
// are ignored.
func ResolveSettings(entries []MemberSettings) (SettingsRecord, bool) {
	var best MemberSettings
	var bestTime time.Time
	found := false
	for _, e := range entries {
		if e.DID == "" || e.Record.Validate() != nil {
			continue
		}
		t, err := time.Parse(time.RFC3339Nano, e.Record.UpdatedAt)
		if err != nil {
			continue
		}
		if !found || t.After(bestTime) || (t.Equal(bestTime) && e.DID > best.DID) {
			best = e
			bestTime = t
			found = true
		}
	}
	return best.Record, found
}

// BookmarkRecord is app.sippy.temp.bookmark (rkey: tid) inside the user's
// personal space. Kind, PeerDID and MemberDIDs are optional metadata preserved
// across restarts and withdrawals so 1:1 identity and group hints stay coherent.
type BookmarkRecord struct {
	Type       string   `json:"$type"`
	Space      string   `json:"space"`
	JoinedAt   string   `json:"joinedAt"`
	Muted      bool     `json:"muted,omitempty"`
	Archived   bool     `json:"archived,omitempty"`
	Kind       Kind     `json:"kind,omitempty"`
	PeerDID    string   `json:"peerDid,omitempty"`
	MemberDIDs []string `json:"memberDids,omitempty"`
}

// Validate checks BookmarkRecord against the lexicon constraints.
func (b BookmarkRecord) Validate() error {
	if b.Type != CollectionBookmark {
		return fmt.Errorf("waffle: bookmark type %q is not %s", b.Type, CollectionBookmark)
	}
	if _, _, ok := ParseConversationSpace(b.Space); !ok || len(b.Space) > maxSpaceURIBytes {
		return fmt.Errorf("waffle: invalid bookmark space URI %q", b.Space)
	}
	if _, err := time.Parse(time.RFC3339Nano, b.JoinedAt); err != nil {
		return fmt.Errorf("waffle: bookmark joinedAt: %w", err)
	}
	if b.Kind != "" && b.Kind != KindDirect && b.Kind != KindGroup {
		return fmt.Errorf("waffle: invalid bookmark kind %q", b.Kind)
	}
	if b.PeerDID != "" && !IsValidDID(b.PeerDID) {
		return fmt.Errorf("waffle: invalid bookmark peerDid %q", b.PeerDID)
	}
	if len(b.MemberDIDs) > 500 {
		return fmt.Errorf("waffle: bookmark memberDids length %d > 500", len(b.MemberDIDs))
	}
	for _, did := range b.MemberDIDs {
		if !IsValidDID(did) {
			return fmt.Errorf("waffle: invalid bookmark memberDid %q", did)
		}
	}
	return nil
}

// ReadStateRecord is app.sippy.temp.readState (rkey: matching bookmark tid)
// inside the user's personal space.
type ReadStateRecord struct {
	Type       string `json:"$type"`
	LastSeenAt string `json:"lastSeenAt"`
}

// Validate checks ReadStateRecord against the lexicon constraints.
func (r ReadStateRecord) Validate() error {
	if r.Type != CollectionReadState {
		return fmt.Errorf("waffle: readState type %q is not %s", r.Type, CollectionReadState)
	}
	if _, err := time.Parse(time.RFC3339Nano, r.LastSeenAt); err != nil {
		return fmt.Errorf("waffle: readState lastSeenAt: %w", err)
	}
	return nil
}

// BackupProtection is the open union on keyBackup.protection.
type BackupProtection struct {
	Kind      string
	Salt      []byte
	Time      uint32
	MemoryKiB uint32
	Threads   uint8
}

// UnmarshalJSON decodes the open keyBackup.protection union.
func (p *BackupProtection) UnmarshalJSON(data []byte) error {
	if string(bytes.TrimSpace(data)) == "null" {
		return nil
	}
	var env struct {
		Type      string          `json:"$type"`
		Salt      json.RawMessage `json:"salt"`
		Time      uint32          `json:"time"`
		MemoryKiB uint32          `json:"memoryKiB"`
		Threads   uint8           `json:"threads"`
	}
	if err := json.Unmarshal(data, &env); err != nil {
		return err
	}
	switch env.Type {
	case groupkeys.ProtectionRecoveryKeyV1:
		p.Kind = BackupProtectionKindRecoveryKey
		p.Salt = decodeBytesMax(env.Salt, groupkeys.MaxSaltSize)
	case groupkeys.ProtectionPassphraseArgon2idV1:
		p.Kind = BackupProtectionKindPassphraseArgon2id
		p.Salt = decodeBytesMax(env.Salt, groupkeys.MaxSaltSize)
		p.Time = env.Time
		p.MemoryKiB = env.MemoryKiB
		p.Threads = env.Threads
	default:
		p.Kind = BackupProtectionKindUnknown
	}
	return nil
}

// MarshalJSON encodes BackupProtection in its lexicon shape.
func (p BackupProtection) MarshalJSON() ([]byte, error) {
	switch p.Kind {
	case BackupProtectionKindRecoveryKey:
		return json.Marshal(struct {
			Type string       `json:"$type"`
			Salt atprotoBytes `json:"salt"`
		}{groupkeys.ProtectionRecoveryKeyV1, encodeAtprotoBytes(p.Salt)})
	case BackupProtectionKindPassphraseArgon2id:
		return json.Marshal(struct {
			Type      string       `json:"$type"`
			Salt      atprotoBytes `json:"salt"`
			Time      uint32       `json:"time"`
			MemoryKiB uint32       `json:"memoryKiB"`
			Threads   uint8        `json:"threads"`
		}{
			Type:      groupkeys.ProtectionPassphraseArgon2idV1,
			Salt:      encodeAtprotoBytes(p.Salt),
			Time:      p.Time,
			MemoryKiB: p.MemoryKiB,
			Threads:   p.Threads,
		})
	default:
		return []byte("{}"), nil
	}
}

// KeyBackupRecord is app.sippy.temp.keyBackup (rkey: "self") inside the user's
// personal space.
type KeyBackupRecord struct {
	Type       string           `json:"$type"`
	Protection BackupProtection `json:"protection"`
	Nonce      []byte           `json:"nonce"`
	Ciphertext []byte           `json:"ciphertext"`
	UpdatedAt  string           `json:"updatedAt"`
}

// UnmarshalJSON decodes KeyBackupRecord with atproto $bytes fields.
func (k *KeyBackupRecord) UnmarshalJSON(data []byte) error {
	var aux struct {
		Type       string           `json:"$type"`
		Protection BackupProtection `json:"protection"`
		Nonce      json.RawMessage  `json:"nonce"`
		Ciphertext json.RawMessage  `json:"ciphertext"`
		UpdatedAt  string           `json:"updatedAt"`
	}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	k.Type = aux.Type
	k.Protection = aux.Protection
	k.Nonce = decodeBytesMax(aux.Nonce, groupkeys.BackupNonceSize)
	k.Ciphertext = decodeBytesMax(aux.Ciphertext, maxBackupCipherBytes)
	k.UpdatedAt = aux.UpdatedAt
	return nil
}

// MarshalJSON encodes KeyBackupRecord with unpadded atproto $bytes fields.
func (k KeyBackupRecord) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Type       string           `json:"$type"`
		Protection BackupProtection `json:"protection"`
		Nonce      atprotoBytes     `json:"nonce"`
		Ciphertext atprotoBytes     `json:"ciphertext"`
		UpdatedAt  string           `json:"updatedAt"`
	}{
		Type:       k.Type,
		Protection: k.Protection,
		Nonce:      encodeAtprotoBytes(k.Nonce),
		Ciphertext: encodeAtprotoBytes(k.Ciphertext),
		UpdatedAt:  k.UpdatedAt,
	})
}

// Validate checks KeyBackupRecord against the lexicon constraints.
func (k KeyBackupRecord) Validate() error {
	if k.Type != CollectionKeyBackup {
		return fmt.Errorf("waffle: keyBackup type %q is not %s", k.Type, CollectionKeyBackup)
	}
	if _, err := time.Parse(time.RFC3339Nano, k.UpdatedAt); err != nil {
		return fmt.Errorf("waffle: keyBackup updatedAt: %w", err)
	}
	if len(k.Nonce) != groupkeys.BackupNonceSize {
		return fmt.Errorf("waffle: keyBackup nonce length %d != %d", len(k.Nonce), groupkeys.BackupNonceSize)
	}
	if len(k.Ciphertext) < 16 || len(k.Ciphertext) > maxBackupCipherBytes {
		return fmt.Errorf("waffle: keyBackup ciphertext length %d outside [16, %d]", len(k.Ciphertext), maxBackupCipherBytes)
	}
	switch k.Protection.Kind {
	case BackupProtectionKindRecoveryKey:
		if len(k.Protection.Salt) < groupkeys.MinSaltSize || len(k.Protection.Salt) > groupkeys.MaxSaltSize {
			return fmt.Errorf("waffle: keyBackup salt length %d out of range", len(k.Protection.Salt))
		}
	case BackupProtectionKindPassphraseArgon2id:
		if len(k.Protection.Salt) < groupkeys.MinSaltSize || len(k.Protection.Salt) > groupkeys.MaxSaltSize {
			return fmt.Errorf("waffle: keyBackup salt length %d out of range", len(k.Protection.Salt))
		}
		if k.Protection.Time < groupkeys.MinArgon2Time || k.Protection.Time > groupkeys.MaxArgon2Time {
			return fmt.Errorf("waffle: keyBackup argon2 time %d out of range", k.Protection.Time)
		}
		if k.Protection.MemoryKiB < groupkeys.MinArgon2MemoryKiB || k.Protection.MemoryKiB > groupkeys.MaxArgon2MemoryKiB {
			return fmt.Errorf("waffle: keyBackup argon2 memoryKiB %d out of range", k.Protection.MemoryKiB)
		}
		if k.Protection.Threads < groupkeys.MinArgon2Threads || k.Protection.Threads > groupkeys.MaxArgon2Threads {
			return fmt.Errorf("waffle: keyBackup argon2 threads %d out of range", k.Protection.Threads)
		}
	case BackupProtectionKindUnknown:
		// Open union: future protection modes decode cleanly.
	default:
		return fmt.Errorf("waffle: keyBackup missing protection")
	}
	return nil
}

// KeyBackupRecordFromSealed converts a groupkeys.SealedBackup into a KeyBackupRecord.
func KeyBackupRecordFromSealed(s groupkeys.SealedBackup) KeyBackupRecord {
	var kind string
	switch s.Protection.Type {
	case groupkeys.ProtectionRecoveryKeyV1:
		kind = BackupProtectionKindRecoveryKey
	case groupkeys.ProtectionPassphraseArgon2idV1:
		kind = BackupProtectionKindPassphraseArgon2id
	default:
		kind = BackupProtectionKindUnknown
	}
	return KeyBackupRecord{
		Type: CollectionKeyBackup,
		Protection: BackupProtection{
			Kind:      kind,
			Salt:      s.Protection.Salt,
			Time:      s.Protection.Time,
			MemoryKiB: s.Protection.MemoryKiB,
			Threads:   s.Protection.Threads,
		},
		Nonce:      s.Nonce,
		Ciphertext: s.Ciphertext,
		UpdatedAt:  s.UpdatedAt.UTC().Format(time.RFC3339),
	}
}

// ToSealed converts a KeyBackupRecord into a groupkeys.SealedBackup for opening.
func (k KeyBackupRecord) ToSealed() groupkeys.SealedBackup {
	var protType string
	switch k.Protection.Kind {
	case BackupProtectionKindRecoveryKey:
		protType = groupkeys.ProtectionRecoveryKeyV1
	case BackupProtectionKindPassphraseArgon2id:
		protType = groupkeys.ProtectionPassphraseArgon2idV1
	}
	updatedAt, _ := time.Parse(time.RFC3339Nano, k.UpdatedAt)
	return groupkeys.SealedBackup{
		Protection: groupkeys.BackupProtection{
			Type:      protType,
			Salt:      k.Protection.Salt,
			Time:      k.Protection.Time,
			MemoryKiB: k.Protection.MemoryKiB,
			Threads:   k.Protection.Threads,
		},
		Nonce:      k.Nonce,
		Ciphertext: k.Ciphertext,
		UpdatedAt:  updatedAt,
	}
}

// PublicKeyEntry is app.sippy.temp.defs#publicKey.
type PublicKeyEntry struct {
	KeyID     string
	Algorithm string
	PublicKey []byte
	CreatedAt string
	RevokedAt string
}

// UnmarshalJSON decodes PublicKeyEntry with atproto $bytes publicKey.
func (p *PublicKeyEntry) UnmarshalJSON(data []byte) error {
	var aux struct {
		KeyID     string          `json:"keyId"`
		Algorithm string          `json:"algorithm"`
		PublicKey json.RawMessage `json:"publicKey"`
		CreatedAt string          `json:"createdAt"`
		RevokedAt string          `json:"revokedAt"`
	}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	p.KeyID = aux.KeyID
	p.Algorithm = aux.Algorithm
	p.PublicKey = decodeBytesMax(aux.PublicKey, maxPublicKeyBytes)
	p.CreatedAt = aux.CreatedAt
	p.RevokedAt = aux.RevokedAt
	return nil
}

// MarshalJSON encodes PublicKeyEntry with unpadded atproto $bytes publicKey.
func (p PublicKeyEntry) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		KeyID     string       `json:"keyId"`
		Algorithm string       `json:"algorithm"`
		PublicKey atprotoBytes `json:"publicKey"`
		CreatedAt string       `json:"createdAt"`
		RevokedAt string       `json:"revokedAt,omitempty"`
	}{
		KeyID:     p.KeyID,
		Algorithm: p.Algorithm,
		PublicKey: encodeAtprotoBytes(p.PublicKey),
		CreatedAt: p.CreatedAt,
		RevokedAt: p.RevokedAt,
	})
}

func (p PublicKeyEntry) validate() error {
	if len(p.KeyID) < minKeyIDBytes || len(p.KeyID) > maxKeyIDBytes {
		return fmt.Errorf("keyId length %d outside [%d, %d]", len(p.KeyID), minKeyIDBytes, maxKeyIDBytes)
	}
	if p.Algorithm == "" || len(p.Algorithm) > maxSchemeBytes {
		return fmt.Errorf("algorithm length %d outside [1, %d]", len(p.Algorithm), maxSchemeBytes)
	}
	if len(p.PublicKey) < minPublicKeyBytes || len(p.PublicKey) > maxPublicKeyBytes {
		return fmt.Errorf("publicKey length %d outside [%d, %d]", len(p.PublicKey), minPublicKeyBytes, maxPublicKeyBytes)
	}
	if _, err := time.Parse(time.RFC3339Nano, p.CreatedAt); err != nil {
		return fmt.Errorf("createdAt: %w", err)
	}
	if p.RevokedAt != "" {
		if _, err := time.Parse(time.RFC3339Nano, p.RevokedAt); err != nil {
			return fmt.Errorf("revokedAt: %w", err)
		}
	}
	if p.Algorithm == groupkeys.SchemeHybridMlKem768X25519V1 {
		if err := groupkeys.VerifyPublicKey(p.KeyID, p.Algorithm, p.PublicKey); err != nil {
			return err
		}
	}
	return nil
}

// DeclarationRecord is app.sippy.temp.declaration (rkey: "self") in the user's
// public repository.
type DeclarationRecord struct {
	Type string           `json:"$type"`
	Keys []PublicKeyEntry `json:"keys"`
}

// Validate checks DeclarationRecord against the lexicon constraints.
func (d DeclarationRecord) Validate() error {
	if d.Type != CollectionDeclaration {
		return fmt.Errorf("waffle: declaration type %q is not %s", d.Type, CollectionDeclaration)
	}
	return validatePublicKeyList("declaration", d.Keys)
}

// MemberKeyRecord is app.sippy.temp.memberKey (rkey: "self") inside a private
// conversation space.
type MemberKeyRecord struct {
	Type string           `json:"$type"`
	Keys []PublicKeyEntry `json:"keys"`
}

// Validate checks MemberKeyRecord against the lexicon constraints.
func (m MemberKeyRecord) Validate() error {
	if m.Type != CollectionMemberKey {
		return fmt.Errorf("waffle: memberKey type %q is not %s", m.Type, CollectionMemberKey)
	}
	return validatePublicKeyList("memberKey", m.Keys)
}

func validatePublicKeyList(label string, keys []PublicKeyEntry) error {
	if len(keys) < 1 || len(keys) > maxPublicKeyCount {
		return fmt.Errorf("waffle: %s keys count %d outside [1, %d]", label, len(keys), maxPublicKeyCount)
	}
	for i, k := range keys {
		if err := k.validate(); err != nil {
			return fmt.Errorf("waffle: %s key %d: %w", label, i, err)
		}
	}
	return nil
}

// SelectActiveKey chooses the recipient's active public key per
// spec/group-keys.md: prefer an in-space memberKey record when present, falling
// back to their public declaration, and pick the newest non-revoked key using a
// supported algorithm.
func SelectActiveKey(memberKey *MemberKeyRecord, declaration *DeclarationRecord) (PublicKeyEntry, bool) {
	if memberKey != nil && memberKey.Validate() == nil {
		if entry, ok := newestActiveSupportedKey(memberKey.Keys); ok {
			return entry, true
		}
	}
	if declaration != nil && declaration.Validate() == nil {
		if entry, ok := newestActiveSupportedKey(declaration.Keys); ok {
			return entry, true
		}
	}
	return PublicKeyEntry{}, false
}

func newestActiveSupportedKey(keys []PublicKeyEntry) (PublicKeyEntry, bool) {
	var best PublicKeyEntry
	var bestTime time.Time
	found := false
	for _, k := range keys {
		if k.RevokedAt != "" || k.Algorithm != groupkeys.SchemeHybridMlKem768X25519V1 {
			continue
		}
		if err := groupkeys.VerifyPublicKey(k.KeyID, k.Algorithm, k.PublicKey); err != nil {
			continue
		}
		t, err := time.Parse(time.RFC3339Nano, k.CreatedAt)
		if err != nil {
			continue
		}
		if !found || t.After(bestTime) || (t.Equal(bestTime) && k.KeyID > best.KeyID) {
			best = k
			bestTime = t
			found = true
		}
	}
	return best, found
}

func encodeAtprotoBytes(b []byte) atprotoBytes {
	return atprotoBytes{Bytes: base64.RawStdEncoding.EncodeToString(b)}
}

func decodeBytesMax(raw json.RawMessage, maxLen int) []byte {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var wrapper struct {
		Bytes *string `json:"$bytes"`
	}
	if err := json.Unmarshal(raw, &wrapper); err != nil || wrapper.Bytes == nil {
		return nil
	}
	decoded, err := base64.StdEncoding.DecodeString(*wrapper.Bytes)
	if err != nil {
		decoded, err = base64.RawStdEncoding.DecodeString(*wrapper.Bytes)
	}
	if err != nil || len(decoded) > maxLen {
		return nil
	}
	return decoded
}

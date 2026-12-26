package keys

import (
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"tangled.org/agbocsardi.com/sippy/core/groupkeys"
	"tangled.org/agbocsardi.com/sippy/core/waffle"
)

// Keyring is a gomobile-bindable handle to a user's unlocked identity-tied
// post-quantum account keys. Private key bytes stay inside Go.
type Keyring struct {
	mu      sync.RWMutex
	keys    []*groupkeys.KeyPair // newest active key is last
	revoked map[string]string    // keyId -> RFC3339 revokedAt
}

// RecoveryBackup bundles a sealed personal-space keyBackup record JSON and the
// freshly generated 32-byte recovery key to store in the OS password manager.
type RecoveryBackup struct {
	BackupJSON  []byte
	RecoveryKey []byte
}

// GenerateKeyring creates a new Keyring with one fresh hybrid ML-KEM-768 + X25519 keypair.
func GenerateKeyring() (*Keyring, error) {
	kp, err := groupkeys.GenerateKeyPair(time.Now().UTC())
	if err != nil {
		return nil, err
	}
	return &Keyring{
		keys:    []*groupkeys.KeyPair{kp},
		revoked: make(map[string]string),
	}, nil
}

// ActiveKeyID returns the keyId of the active (newest) account key.
func (k *Keyring) ActiveKeyID() string {
	if k == nil {
		return ""
	}
	k.mu.RLock()
	defer k.mu.RUnlock()
	if len(k.keys) == 0 {
		return ""
	}
	return k.keys[len(k.keys)-1].KeyID
}

// Rotate generates a fresh hybrid PQ keypair, marks the previous active key as
// revoked for new wraps, and retains all previous private keys so past videos
// remain playable.
func (k *Keyring) Rotate() error {
	if k == nil {
		return errors.New("mobile: nil keyring")
	}
	now := time.Now().UTC()
	kp, err := groupkeys.GenerateKeyPair(now)
	if err != nil {
		return err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if len(k.keys) > 0 {
		prev := k.keys[len(k.keys)-1].KeyID
		if _, exists := k.revoked[prev]; !exists {
			k.revoked[prev] = now.Format(time.RFC3339)
		}
	}
	k.keys = append(k.keys, kp)
	return nil
}

// PublicEntries returns the public key entries for declarations and member keys.
func (k *Keyring) PublicEntries() []waffle.PublicKeyEntry { return k.publicEntries() }

func (k *Keyring) publicEntries() []waffle.PublicKeyEntry {
	k.mu.RLock()
	defer k.mu.RUnlock()
	out := make([]waffle.PublicKeyEntry, 0, len(k.keys))
	for _, kp := range k.keys {
		out = append(out, waffle.PublicKeyEntry{
			KeyID:     kp.KeyID,
			Algorithm: kp.Algorithm,
			PublicKey: kp.PublicKey(),
			CreatedAt: kp.CreatedAt.UTC().Format(time.RFC3339),
			RevokedAt: k.revoked[kp.KeyID],
		})
	}
	return out
}

func (k *Keyring) snapshot() []*groupkeys.KeyPair {
	k.mu.RLock()
	defer k.mu.RUnlock()
	return append([]*groupkeys.KeyPair(nil), k.keys...)
}

// DeclarationJSON encodes an app.sippy.temp.declaration record for the user's
// public repo.
func (k *Keyring) DeclarationJSON() ([]byte, error) {
	if k == nil {
		return nil, errors.New("mobile: nil keyring")
	}
	rec := waffle.DeclarationRecord{
		Type: waffle.CollectionDeclaration,
		Keys: k.publicEntries(),
	}
	if err := rec.Validate(); err != nil {
		return nil, err
	}
	return json.Marshal(rec)
}

// MemberKeyJSON encodes an app.sippy.temp.memberKey record for an in-space
// key override (or privacy-maximalist accounts without a public declaration).
func (k *Keyring) MemberKeyJSON() ([]byte, error) {
	if k == nil {
		return nil, errors.New("mobile: nil keyring")
	}
	rec := waffle.MemberKeyRecord{
		Type: waffle.CollectionMemberKey,
		Keys: k.publicEntries(),
	}
	if err := rec.Validate(); err != nil {
		return nil, err
	}
	return json.Marshal(rec)
}

func sealBackupJSON(sealed groupkeys.SealedBackup) ([]byte, error) {
	rec := waffle.KeyBackupRecordFromSealed(sealed)
	if err := rec.Validate(); err != nil {
		return nil, err
	}
	return json.Marshal(rec)
}

func decodeKeyBackup(backupJSON []byte) (waffle.KeyBackupRecord, error) {
	var rec waffle.KeyBackupRecord
	if err := json.Unmarshal(backupJSON, &rec); err != nil {
		return waffle.KeyBackupRecord{}, fmt.Errorf("mobile: decode keyBackup: %w", err)
	}
	if err := rec.Validate(); err != nil {
		return waffle.KeyBackupRecord{}, err
	}
	return rec, nil
}

// SealBackupWithRecovery generates a 256-bit recovery key and returns the
// encrypted personal-space keyBackup record JSON alongside it.
func (k *Keyring) SealBackupWithRecovery(userDID string) (*RecoveryBackup, error) {
	if k == nil {
		return nil, errors.New("mobile: nil keyring")
	}
	recKey, err := groupkeys.NewRecoveryKey()
	if err != nil {
		return nil, err
	}
	sealed, err := groupkeys.SealKeyBackupRecovery(userDID, recKey, k.snapshot(), time.Now().UTC())
	if err != nil {
		return nil, err
	}
	raw, err := sealBackupJSON(sealed)
	if err != nil {
		return nil, err
	}
	return &RecoveryBackup{BackupJSON: raw, RecoveryKey: recKey}, nil
}

// SealBackupWithPassphrase seals the keyring under a user passphrase with
// Argon2id and returns the personal-space keyBackup record JSON.
func (k *Keyring) SealBackupWithPassphrase(userDID, passphrase string) ([]byte, error) {
	if k == nil {
		return nil, errors.New("mobile: nil keyring")
	}
	sealed, err := groupkeys.SealKeyBackupPassphrase(userDID, passphrase, groupkeys.DefaultArgon2Params(), k.snapshot(), time.Now().UTC())
	if err != nil {
		return nil, err
	}
	return sealBackupJSON(sealed)
}

// OpenKeyringWithRecovery decrypts a recovery-key-protected keyBackup record JSON.
func OpenKeyringWithRecovery(userDID string, recoveryKey, backupJSON []byte) (*Keyring, error) {
	rec, err := decodeKeyBackup(backupJSON)
	if err != nil {
		return nil, err
	}
	keys, err := groupkeys.OpenKeyBackupRecovery(userDID, recoveryKey, rec.ToSealed())
	if err != nil {
		return nil, err
	}
	return &Keyring{keys: keys, revoked: make(map[string]string)}, nil
}

// OpenKeyringWithPassphrase decrypts an Argon2id passphrase-protected keyBackup record JSON.
func OpenKeyringWithPassphrase(userDID, passphrase string, backupJSON []byte) (*Keyring, error) {
	rec, err := decodeKeyBackup(backupJSON)
	if err != nil {
		return nil, err
	}
	keys, err := groupkeys.OpenKeyBackupPassphrase(userDID, passphrase, rec.ToSealed())
	if err != nil {
		return nil, err
	}
	return &Keyring{keys: keys, revoked: make(map[string]string)}, nil
}

// WrapVideoKey wraps a 32-byte per-video CEK for the recipients listed in
// recipientsJSON (`[{"did":"did:plc:...","key":<PublicKeyEntry JSON>}]`) and
// returns the UTF-8 JSON envelope blob ready for UploadBlob.
func WrapVideoKey(spaceURI, authorDID, rkey string, cek, recipientsJSON []byte) ([]byte, error) {
	var items []struct {
		DID string                `json:"did"`
		Key waffle.PublicKeyEntry `json:"key"`
	}
	if err := json.Unmarshal(recipientsJSON, &items); err != nil {
		return nil, fmt.Errorf("mobile: decode recipients: %w", err)
	}
	recs := make([]groupkeys.Recipient, 0, len(items))
	for _, it := range items {
		recs = append(recs, groupkeys.Recipient{
			DID:       it.DID,
			KeyID:     it.Key.KeyID,
			Algorithm: it.Key.Algorithm,
			PublicKey: it.Key.PublicKey,
		})
	}
	return groupkeys.WrapCEK(groupkeys.WrapContext{
		SpaceURI:  spaceURI,
		AuthorDID: authorDID,
		RKey:      rkey,
	}, cek, recs)
}

// UnwrapVideoKey opens a per-video PQ envelope blob using this unlocked Keyring.
func (k *Keyring) UnwrapVideoKey(spaceURI, authorDID, rkey, viewerDID string, envelopeJSON []byte) ([]byte, error) {
	if k == nil {
		return nil, errors.New("mobile: nil keyring")
	}
	return groupkeys.UnwrapCEK(groupkeys.WrapContext{
		SpaceURI:  spaceURI,
		AuthorDID: authorDID,
		RKey:      rkey,
	}, viewerDID, k.snapshot(), envelopeJSON)
}

// SelectActiveKeyJSON applies waffle.SelectActiveKey to optional memberKey and
// declaration record JSONs and returns the chosen PublicKeyEntry JSON (or empty
// bytes when no usable key exists).
func SelectActiveKeyJSON(memberKeyJSON, declarationJSON []byte) ([]byte, error) {
	var mk *waffle.MemberKeyRecord
	if len(memberKeyJSON) > 0 {
		var tmp waffle.MemberKeyRecord
		if err := json.Unmarshal(memberKeyJSON, &tmp); err == nil {
			mk = &tmp
		}
	}
	var decl *waffle.DeclarationRecord
	if len(declarationJSON) > 0 {
		var tmp waffle.DeclarationRecord
		if err := json.Unmarshal(declarationJSON, &tmp); err == nil {
			decl = &tmp
		}
	}
	active, ok := waffle.SelectActiveKey(mk, decl)
	if !ok {
		return nil, nil
	}
	return json.Marshal(active)
}

// ResolveSettingsJSON applies waffle.ResolveSettings (latest-wins with DID
// tie-break) to a JSON array of `{"did":"...","record":{...}}` entries and
// returns the winning SettingsRecord JSON (or empty bytes when none are valid).
func ResolveSettingsJSON(entriesJSON []byte) ([]byte, error) {
	var raw []struct {
		DID    string                `json:"did"`
		Record waffle.SettingsRecord `json:"record"`
	}
	if err := json.Unmarshal(entriesJSON, &raw); err != nil {
		return nil, fmt.Errorf("mobile: decode settings entries: %w", err)
	}
	entries := make([]waffle.MemberSettings, len(raw))
	for i, r := range raw {
		entries[i] = waffle.MemberSettings{DID: r.DID, Record: r.Record}
	}
	resolved, ok := waffle.ResolveSettings(entries)
	if !ok {
		return nil, nil
	}
	return json.Marshal(resolved)
}

// ActiveRecipient returns the newest non-revoked recipient key for did.
func (k *Keyring) ActiveRecipient(did string) (groupkeys.Recipient, bool) {
	if k == nil {
		return groupkeys.Recipient{}, false
	}
	k.mu.RLock()
	defer k.mu.RUnlock()
	for i := len(k.keys) - 1; i >= 0; i-- {
		kp := k.keys[i]
		if _, revoked := k.revoked[kp.KeyID]; revoked {
			continue
		}
		return groupkeys.Recipient{
			DID:       did,
			KeyID:     kp.KeyID,
			Algorithm: kp.Algorithm,
			PublicKey: kp.PublicKey(),
		}, true
	}
	return groupkeys.Recipient{}, false
}

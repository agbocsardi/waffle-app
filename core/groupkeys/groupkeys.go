// Package groupkeys implements Sippy's post-quantum hybrid key wrapping
// (ML-KEM-768 + X25519) and encrypted personal-space key backups per
// spec/group-keys.md.
package groupkeys

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/mlkem"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"golang.org/x/crypto/argon2"
)

const (
	// SchemeHybridMlKem768X25519V1 is the lexicon token for hybrid ML-KEM-768 + X25519 wrapping.
	SchemeHybridMlKem768X25519V1 = "app.waffle.temp.defs#keySchemeHybridMlKem768X25519V1"
	// ProtectionRecoveryKeyV1 is the lexicon $type for recovery-key backup protection.
	ProtectionRecoveryKeyV1 = "app.waffle.temp.defs#recoveryKeyV1"
	// ProtectionPassphraseArgon2idV1 is the lexicon $type for Argon2id passphrase backup protection.
	ProtectionPassphraseArgon2idV1 = "app.waffle.temp.defs#passphraseArgon2idV1"

	// Key and wire sizes.
	X25519PubSize          = 32
	X25519PrivSize         = 32
	MLKEM768PubSize        = mlkem.EncapsulationKeySize768 // 1184
	MLKEM768SeedSize       = mlkem.SeedSize                // 64
	MLKEM768CiphertextSize = mlkem.CiphertextSize768       // 1088
	HybridPublicKeySize    = X25519PubSize + MLKEM768PubSize
	CEKSize                = 32
	WrappedCEKSize         = CEKSize + 16 // 48
	RecoveryKeySize        = 32
	BackupNonceSize        = 12
	EnvelopeVersion        = 1
	KeyringVersion         = 1

	// Argon2id parameter bounds mirroring the lexicon and spec/group-keys.md.
	MinSaltSize        = 16
	MaxSaltSize        = 32
	MinArgon2Time      = 3
	MaxArgon2Time      = 100
	MinArgon2MemoryKiB = 65536
	MaxArgon2MemoryKiB = 1048576
	MinArgon2Threads   = 1
	MaxArgon2Threads   = 16

	keyIDDomain       = "sippy-key-id-v1\x00"
	wrapSaltDomain    = "sippy-wrap-salt-v1\x00"
	wrapInfoDomain    = "sippy-wrap-v1\x00"
	backupRecDomain   = "sippy-keybackup-recovery-v1\x00"
	backupAADDomain   = "sippy-keybackup-v1\x00"
	maxBackupCipher   = 8192
	maxEnvelopeBytes  = 512000
	maxRecipients     = 512
	maxKeyringEntries = 64
)

var (
	// ErrInvalidInput means caller arguments or untrusted record fields failed validation.
	ErrInvalidInput = errors.New("groupkeys: invalid input")
	// ErrUnsupportedScheme means the envelope or key uses an algorithm this build does not implement.
	ErrUnsupportedScheme = errors.New("groupkeys: unsupported scheme")
	// ErrNoMatchingRecipient means no wrap entry matched the viewer's DID and unlocked keyring.
	ErrNoMatchingRecipient = errors.New("groupkeys: no matching recipient entry")
	// ErrAuth means AEAD authentication failed (wrong key, wrong context, or tampered bytes).
	ErrAuth = errors.New("groupkeys: authentication failed")
)

// KeyPair is one identity-tied hybrid post-quantum account keypair.
type KeyPair struct {
	KeyID     string
	Algorithm string
	CreatedAt time.Time

	x25519Priv *ecdh.PrivateKey
	mlkemDK    *mlkem.DecapsulationKey768
	pubBytes   [HybridPublicKeySize]byte
}

// PublicKey returns a copy of the 1216-byte wire public key (X25519 || ML-KEM-768).
func (k *KeyPair) PublicKey() []byte {
	out := make([]byte, HybridPublicKeySize)
	copy(out, k.pubBytes[:])
	return out
}

// GenerateKeyPair creates a fresh hybrid X25519 + ML-KEM-768 account keypair.
func GenerateKeyPair(now time.Time) (*KeyPair, error) {
	xPriv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("groupkeys: generate x25519: %w", err)
	}
	mDK, err := mlkem.GenerateKey768()
	if err != nil {
		return nil, fmt.Errorf("groupkeys: generate mlkem768: %w", err)
	}
	return newKeyPair(xPriv, mDK, now.UTC())
}

func newKeyPair(xPriv *ecdh.PrivateKey, mDK *mlkem.DecapsulationKey768, createdAt time.Time) (*KeyPair, error) {
	xPub := xPriv.PublicKey().Bytes()
	mPub := mDK.EncapsulationKey().Bytes()
	if len(xPub) != X25519PubSize || len(mPub) != MLKEM768PubSize {
		return nil, ErrInvalidInput
	}
	kp := &KeyPair{
		Algorithm:  SchemeHybridMlKem768X25519V1,
		CreatedAt:  createdAt.UTC(),
		x25519Priv: xPriv,
		mlkemDK:    mDK,
	}
	copy(kp.pubBytes[:X25519PubSize], xPub)
	copy(kp.pubBytes[X25519PubSize:], mPub)
	kp.KeyID = KeyIDForPublicKey(kp.pubBytes[:])
	return kp, nil
}

// KeyIDForPublicKey returns the deterministic 32-character lowercase hex
// fingerprint of a public key wire encoding.
func KeyIDForPublicKey(pub []byte) string {
	h := sha256.New()
	h.Write([]byte(keyIDDomain))
	h.Write(pub)
	sum := h.Sum(nil)
	return hex.EncodeToString(sum[:16])
}

// VerifyPublicKey validates an untrusted public key entry against its keyId and algorithm.
func VerifyPublicKey(keyID, algorithm string, pub []byte) error {
	if algorithm != SchemeHybridMlKem768X25519V1 {
		return fmt.Errorf("%w: %q", ErrUnsupportedScheme, algorithm)
	}
	if len(pub) != HybridPublicKeySize {
		return fmt.Errorf("%w: publicKey is %d bytes, want %d", ErrInvalidInput, len(pub), HybridPublicKeySize)
	}
	if _, err := ecdh.X25519().NewPublicKey(pub[:X25519PubSize]); err != nil {
		return fmt.Errorf("%w: invalid x25519 public key: %v", ErrInvalidInput, err)
	}
	if _, err := mlkem.NewEncapsulationKey768(pub[X25519PubSize:]); err != nil {
		return fmt.Errorf("%w: invalid mlkem768 encapsulation key: %v", ErrInvalidInput, err)
	}
	wantID := KeyIDForPublicKey(pub)
	if subtle.ConstantTimeCompare([]byte(keyID), []byte(wantID)) != 1 {
		return fmt.Errorf("%w: keyId does not match publicKey", ErrInvalidInput)
	}
	return nil
}

// Recipient identifies one conversation member key to wrap a video CEK for.
type Recipient struct {
	DID       string
	KeyID     string
	Algorithm string
	PublicKey []byte
}

// RecipientPublicKey is an alias for Recipient used by callers that name the
// public key being wrapped to.
type RecipientPublicKey = Recipient

// WrapContext binds every wrapped CEK to the exact space, author and record key.
type WrapContext struct {
	SpaceURI  string
	AuthorDID string
	RKey      string
}

func (c WrapContext) validate() error {
	if strings.TrimSpace(c.SpaceURI) == "" || strings.TrimSpace(c.AuthorDID) == "" || strings.TrimSpace(c.RKey) == "" {
		return fmt.Errorf("%w: spaceURI, authorDID and rkey are required", ErrInvalidInput)
	}
	return nil
}

func wrapInfo(ctx WrapContext, recipientDID, keyID string) string {
	return wrapInfoDomain + ctx.SpaceURI + "\x00" + ctx.AuthorDID + "\x00" + ctx.RKey + "\x00" + recipientDID + "\x00" + keyID
}

func wrapSalt(ephPub, kemCt, recipientPub []byte) []byte {
	h := sha256.New()
	h.Write([]byte(wrapSaltDomain))
	h.Write(ephPub)
	h.Write(kemCt)
	h.Write(recipientPub)
	return h.Sum(nil)
}

type envelopeWire struct {
	V          int                  `json:"v"`
	Scheme     string               `json:"scheme"`
	Recipients []recipientEntryWire `json:"recipients"`
}

type recipientEntryWire struct {
	DID        string `json:"did"`
	KeyID      string `json:"keyId"`
	EphPub     string `json:"ephPub"`
	KemCt      string `json:"kemCt"`
	WrappedCek string `json:"wrappedCek"`
}

// WrapCEK wraps a 32-byte per-video content encryption key for each recipient
// and encodes the JSON envelope blob specified in spec/group-keys.md.
func WrapCEK(ctx WrapContext, cek []byte, recipients []Recipient) ([]byte, error) {
	if err := ctx.validate(); err != nil {
		return nil, err
	}
	if len(cek) != CEKSize {
		return nil, fmt.Errorf("%w: cek must be %d bytes", ErrInvalidInput, CEKSize)
	}
	if len(recipients) == 0 || len(recipients) > maxRecipients {
		return nil, fmt.Errorf("%w: recipients count %d out of range", ErrInvalidInput, len(recipients))
	}

	env := envelopeWire{
		V:          EnvelopeVersion,
		Scheme:     SchemeHybridMlKem768X25519V1,
		Recipients: make([]recipientEntryWire, 0, len(recipients)),
	}
	for _, r := range recipients {
		if strings.TrimSpace(r.DID) == "" {
			return nil, fmt.Errorf("%w: recipient DID is required", ErrInvalidInput)
		}
		if err := VerifyPublicKey(r.KeyID, r.Algorithm, r.PublicKey); err != nil {
			return nil, err
		}
		xPub, err := ecdh.X25519().NewPublicKey(r.PublicKey[:X25519PubSize])
		if err != nil {
			return nil, fmt.Errorf("%w: x25519 public key: %v", ErrInvalidInput, err)
		}
		mEK, err := mlkem.NewEncapsulationKey768(r.PublicKey[X25519PubSize:])
		if err != nil {
			return nil, fmt.Errorf("%w: mlkem768 encapsulation key: %v", ErrInvalidInput, err)
		}

		ephPriv, err := ecdh.X25519().GenerateKey(rand.Reader)
		if err != nil {
			return nil, fmt.Errorf("groupkeys: generate ephemeral x25519: %w", err)
		}
		ssECDH, err := ephPriv.ECDH(xPub)
		if err != nil {
			return nil, fmt.Errorf("groupkeys: x25519 ecdh: %w", err)
		}
		if isAllZero(ssECDH) {
			return nil, fmt.Errorf("%w: degenerate x25519 shared secret", ErrInvalidInput)
		}
		ssPQ, ctPQ := mEK.Encapsulate()

		ephPubBytes := ephPriv.PublicKey().Bytes()
		ikm := make([]byte, 0, len(ssPQ)+len(ssECDH))
		ikm = append(ikm, ssPQ...)
		ikm = append(ikm, ssECDH...)

		salt := wrapSalt(ephPubBytes, ctPQ, r.PublicKey)
		info := wrapInfo(ctx, r.DID, r.KeyID)
		kek, err := hkdf.Key(sha256.New, ikm, salt, info, CEKSize)
		if err != nil {
			return nil, fmt.Errorf("groupkeys: derive wrap key: %w", err)
		}
		wrapped, err := sealZeroNonce(kek, []byte(info), cek)
		if err != nil {
			return nil, err
		}
		env.Recipients = append(env.Recipients, recipientEntryWire{
			DID:        r.DID,
			KeyID:      r.KeyID,
			EphPub:     base64.RawStdEncoding.EncodeToString(ephPubBytes),
			KemCt:      base64.RawStdEncoding.EncodeToString(ctPQ),
			WrappedCek: base64.RawStdEncoding.EncodeToString(wrapped),
		})
	}

	out, err := json.Marshal(env)
	if err != nil {
		return nil, fmt.Errorf("groupkeys: encode envelope: %w", err)
	}
	if len(out) > maxEnvelopeBytes {
		return nil, fmt.Errorf("%w: envelope %d bytes exceeds %d", ErrInvalidInput, len(out), maxEnvelopeBytes)
	}
	return out, nil
}

// UnwrapCEK opens the first wrap entry in envelopeJSON matching viewerDID and a
// keyId in keyring, returning the 32-byte per-video content encryption key.
func UnwrapCEK(ctx WrapContext, viewerDID string, keyring []*KeyPair, envelopeJSON []byte) ([]byte, error) {
	if err := ctx.validate(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(viewerDID) == "" {
		return nil, fmt.Errorf("%w: viewerDID is required", ErrInvalidInput)
	}
	if len(envelopeJSON) == 0 || len(envelopeJSON) > maxEnvelopeBytes {
		return nil, fmt.Errorf("%w: envelope size %d out of range", ErrInvalidInput, len(envelopeJSON))
	}
	var env envelopeWire
	if err := json.Unmarshal(envelopeJSON, &env); err != nil {
		return nil, fmt.Errorf("%w: decode envelope: %v", ErrInvalidInput, err)
	}
	if env.V != EnvelopeVersion || env.Scheme != SchemeHybridMlKem768X25519V1 {
		return nil, fmt.Errorf("%w: v=%d scheme=%q", ErrUnsupportedScheme, env.V, env.Scheme)
	}

	keysByID := make(map[string]*KeyPair, len(keyring))
	for _, kp := range keyring {
		if kp != nil && kp.KeyID != "" {
			keysByID[kp.KeyID] = kp
		}
	}

	var lastErr error
	for _, entry := range env.Recipients {
		if entry.DID != viewerDID {
			continue
		}
		kp, ok := keysByID[entry.KeyID]
		if !ok {
			continue
		}
		ephPubBytes, err := decodeBase64(entry.EphPub)
		if err != nil || len(ephPubBytes) != X25519PubSize {
			lastErr = fmt.Errorf("%w: invalid ephPub", ErrAuth)
			continue
		}
		ctPQ, err := decodeBase64(entry.KemCt)
		if err != nil || len(ctPQ) != MLKEM768CiphertextSize {
			lastErr = fmt.Errorf("%w: invalid kemCt", ErrAuth)
			continue
		}
		wrapped, err := decodeBase64(entry.WrappedCek)
		if err != nil || len(wrapped) != WrappedCEKSize {
			lastErr = fmt.Errorf("%w: invalid wrappedCek", ErrAuth)
			continue
		}
		ephPub, err := ecdh.X25519().NewPublicKey(ephPubBytes)
		if err != nil {
			lastErr = fmt.Errorf("%w: invalid ephPub curve point", ErrAuth)
			continue
		}
		ssECDH, err := kp.x25519Priv.ECDH(ephPub)
		if err != nil || isAllZero(ssECDH) {
			lastErr = fmt.Errorf("%w: ecdh failed", ErrAuth)
			continue
		}
		ssPQ, err := kp.mlkemDK.Decapsulate(ctPQ)
		if err != nil {
			lastErr = fmt.Errorf("%w: mlkem decapsulate failed", ErrAuth)
			continue
		}
		ikm := make([]byte, 0, len(ssPQ)+len(ssECDH))
		ikm = append(ikm, ssPQ...)
		ikm = append(ikm, ssECDH...)

		salt := wrapSalt(ephPubBytes, ctPQ, kp.pubBytes[:])
		info := wrapInfo(ctx, viewerDID, kp.KeyID)
		kek, err := hkdf.Key(sha256.New, ikm, salt, info, CEKSize)
		if err != nil {
			return nil, fmt.Errorf("groupkeys: derive unwrap key: %w", err)
		}
		cek, err := openZeroNonce(kek, []byte(info), wrapped)
		if err != nil {
			lastErr = err
			continue
		}
		if len(cek) != CEKSize {
			lastErr = fmt.Errorf("%w: unexpected CEK length", ErrAuth)
			continue
		}
		return cek, nil
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, ErrNoMatchingRecipient
}

// NewRecoveryKey generates a random 256-bit recovery key for keyBackup.
func NewRecoveryKey() ([]byte, error) {
	key := make([]byte, RecoveryKeySize)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("groupkeys: generate recovery key: %w", err)
	}
	return key, nil
}

// Argon2Params holds KDF parameters for passphraseArgon2idV1 key backups.
type Argon2Params struct {
	Time      uint32
	MemoryKiB uint32
	Threads   uint8
}

// DefaultArgon2Params returns safe default Argon2id parameters (64 MiB, 3 iterations, 1 thread).
func DefaultArgon2Params() Argon2Params {
	return Argon2Params{
		Time:      MinArgon2Time,
		MemoryKiB: MinArgon2MemoryKiB,
		Threads:   1,
	}
}

func (p Argon2Params) validate() error {
	if p.Time < MinArgon2Time || p.Time > MaxArgon2Time {
		return fmt.Errorf("%w: argon2 time %d out of [%d, %d]", ErrInvalidInput, p.Time, MinArgon2Time, MaxArgon2Time)
	}
	if p.MemoryKiB < MinArgon2MemoryKiB || p.MemoryKiB > MaxArgon2MemoryKiB {
		return fmt.Errorf("%w: argon2 memoryKiB %d out of [%d, %d]", ErrInvalidInput, p.MemoryKiB, MinArgon2MemoryKiB, MaxArgon2MemoryKiB)
	}
	if p.Threads < MinArgon2Threads || p.Threads > MaxArgon2Threads {
		return fmt.Errorf("%w: argon2 threads %d out of [%d, %d]", ErrInvalidInput, p.Threads, MinArgon2Threads, MaxArgon2Threads)
	}
	return nil
}

// BackupProtection describes how the keyBackup wrapping key is derived.
type BackupProtection struct {
	Type      string
	Salt      []byte
	Time      uint32
	MemoryKiB uint32
	Threads   uint8
}

// SealedBackup is the encrypted payload stored in app.waffle.temp.keyBackup.
type SealedBackup struct {
	Protection BackupProtection
	Nonce      []byte
	Ciphertext []byte
	UpdatedAt  time.Time
}

type keyringWire struct {
	V    int                `json:"v"`
	Keys []keyringEntryWire `json:"keys"`
}

type keyringEntryWire struct {
	KeyID        string `json:"keyId"`
	Algorithm    string `json:"algorithm"`
	X25519Priv   string `json:"x25519Priv"`
	MLKEM768Seed string `json:"mlkem768Seed"`
	CreatedAt    string `json:"createdAt"`
}

// SealKeyBackupRecovery encrypts keyring for storage in personal-space keyBackup
// under a 32-byte auto-generated recovery key.
func SealKeyBackupRecovery(userDID string, recoveryKey []byte, keyring []*KeyPair, now time.Time) (SealedBackup, error) {
	if strings.TrimSpace(userDID) == "" || len(recoveryKey) != RecoveryKeySize {
		return SealedBackup{}, fmt.Errorf("%w: userDID and 32-byte recoveryKey are required", ErrInvalidInput)
	}
	salt := make([]byte, MaxSaltSize)
	if _, err := rand.Read(salt); err != nil {
		return SealedBackup{}, fmt.Errorf("groupkeys: generate salt: %w", err)
	}
	backupKey, err := hkdf.Key(sha256.New, recoveryKey, salt, backupRecDomain+userDID, CEKSize)
	if err != nil {
		return SealedBackup{}, fmt.Errorf("groupkeys: derive recovery backup key: %w", err)
	}
	prot := BackupProtection{Type: ProtectionRecoveryKeyV1, Salt: salt}
	return sealKeyBackup(userDID, backupKey, prot, keyring, now)
}

// SealKeyBackupPassphrase encrypts keyring for storage in personal-space keyBackup
// under a user-chosen passphrase hardened with Argon2id.
func SealKeyBackupPassphrase(userDID, passphrase string, params Argon2Params, keyring []*KeyPair, now time.Time) (SealedBackup, error) {
	if strings.TrimSpace(userDID) == "" || passphrase == "" {
		return SealedBackup{}, fmt.Errorf("%w: userDID and non-empty passphrase are required", ErrInvalidInput)
	}
	if err := params.validate(); err != nil {
		return SealedBackup{}, err
	}
	salt := make([]byte, MinSaltSize)
	if _, err := rand.Read(salt); err != nil {
		return SealedBackup{}, fmt.Errorf("groupkeys: generate salt: %w", err)
	}
	backupKey := argon2.IDKey([]byte(passphrase), salt, params.Time, params.MemoryKiB, params.Threads, CEKSize)
	prot := BackupProtection{
		Type:      ProtectionPassphraseArgon2idV1,
		Salt:      salt,
		Time:      params.Time,
		MemoryKiB: params.MemoryKiB,
		Threads:   params.Threads,
	}
	return sealKeyBackup(userDID, backupKey, prot, keyring, now)
}

// OpenKeyBackupRecovery decrypts a recovery-key-protected keyBackup and restores the keyring.
func OpenKeyBackupRecovery(userDID string, recoveryKey []byte, backup SealedBackup) ([]*KeyPair, error) {
	if strings.TrimSpace(userDID) == "" || len(recoveryKey) != RecoveryKeySize {
		return nil, fmt.Errorf("%w: userDID and 32-byte recoveryKey are required", ErrInvalidInput)
	}
	if backup.Protection.Type != ProtectionRecoveryKeyV1 {
		return nil, fmt.Errorf("%w: backup protection %q is not %s", ErrUnsupportedScheme, backup.Protection.Type, ProtectionRecoveryKeyV1)
	}
	if len(backup.Protection.Salt) < MinSaltSize || len(backup.Protection.Salt) > MaxSaltSize {
		return nil, fmt.Errorf("%w: salt length %d out of range", ErrInvalidInput, len(backup.Protection.Salt))
	}
	backupKey, err := hkdf.Key(sha256.New, recoveryKey, backup.Protection.Salt, backupRecDomain+userDID, CEKSize)
	if err != nil {
		return nil, fmt.Errorf("groupkeys: derive recovery backup key: %w", err)
	}
	return openKeyBackup(userDID, backupKey, backup)
}

// OpenKeyBackupPassphrase decrypts an Argon2id passphrase-protected keyBackup and restores the keyring.
func OpenKeyBackupPassphrase(userDID, passphrase string, backup SealedBackup) ([]*KeyPair, error) {
	if strings.TrimSpace(userDID) == "" || passphrase == "" {
		return nil, fmt.Errorf("%w: userDID and non-empty passphrase are required", ErrInvalidInput)
	}
	if backup.Protection.Type != ProtectionPassphraseArgon2idV1 {
		return nil, fmt.Errorf("%w: backup protection %q is not %s", ErrUnsupportedScheme, backup.Protection.Type, ProtectionPassphraseArgon2idV1)
	}
	if len(backup.Protection.Salt) < MinSaltSize || len(backup.Protection.Salt) > MaxSaltSize {
		return nil, fmt.Errorf("%w: salt length %d out of range", ErrInvalidInput, len(backup.Protection.Salt))
	}
	params := Argon2Params{
		Time:      backup.Protection.Time,
		MemoryKiB: backup.Protection.MemoryKiB,
		Threads:   backup.Protection.Threads,
	}
	if err := params.validate(); err != nil {
		return nil, err
	}
	backupKey := argon2.IDKey([]byte(passphrase), backup.Protection.Salt, params.Time, params.MemoryKiB, params.Threads, CEKSize)
	return openKeyBackup(userDID, backupKey, backup)
}

func sealKeyBackup(userDID string, backupKey []byte, prot BackupProtection, keyring []*KeyPair, now time.Time) (SealedBackup, error) {
	if len(keyring) == 0 || len(keyring) > maxKeyringEntries {
		return SealedBackup{}, fmt.Errorf("%w: keyring size %d out of range", ErrInvalidInput, len(keyring))
	}
	payload := keyringWire{V: KeyringVersion, Keys: make([]keyringEntryWire, 0, len(keyring))}
	for _, kp := range keyring {
		if kp == nil || kp.x25519Priv == nil || kp.mlkemDK == nil {
			return SealedBackup{}, fmt.Errorf("%w: nil keypair in keyring", ErrInvalidInput)
		}
		payload.Keys = append(payload.Keys, keyringEntryWire{
			KeyID:        kp.KeyID,
			Algorithm:    kp.Algorithm,
			X25519Priv:   base64.RawStdEncoding.EncodeToString(kp.x25519Priv.Bytes()),
			MLKEM768Seed: base64.RawStdEncoding.EncodeToString(kp.mlkemDK.Bytes()),
			CreatedAt:    kp.CreatedAt.UTC().Format(time.RFC3339),
		})
	}
	plain, err := json.Marshal(payload)
	if err != nil {
		return SealedBackup{}, fmt.Errorf("groupkeys: encode keyring: %w", err)
	}
	nonce := make([]byte, BackupNonceSize)
	if _, err := rand.Read(nonce); err != nil {
		return SealedBackup{}, fmt.Errorf("groupkeys: generate backup nonce: %w", err)
	}
	block, err := aes.NewCipher(backupKey)
	if err != nil {
		return SealedBackup{}, fmt.Errorf("groupkeys: cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return SealedBackup{}, fmt.Errorf("groupkeys: gcm: %w", err)
	}
	aad := []byte(backupAADDomain + userDID + "\x00" + prot.Type)
	ct := aead.Seal(nil, nonce, plain, aad)
	if len(ct) > maxBackupCipher {
		return SealedBackup{}, fmt.Errorf("%w: backup ciphertext %d bytes exceeds %d", ErrInvalidInput, len(ct), maxBackupCipher)
	}
	return SealedBackup{
		Protection: prot,
		Nonce:      nonce,
		Ciphertext: ct,
		UpdatedAt:  now.UTC(),
	}, nil
}

func openKeyBackup(userDID string, backupKey []byte, backup SealedBackup) ([]*KeyPair, error) {
	if len(backup.Nonce) != BackupNonceSize {
		return nil, fmt.Errorf("%w: nonce must be %d bytes", ErrInvalidInput, BackupNonceSize)
	}
	if len(backup.Ciphertext) < 16 || len(backup.Ciphertext) > maxBackupCipher {
		return nil, fmt.Errorf("%w: ciphertext size %d out of range", ErrInvalidInput, len(backup.Ciphertext))
	}
	block, err := aes.NewCipher(backupKey)
	if err != nil {
		return nil, fmt.Errorf("groupkeys: cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("groupkeys: gcm: %w", err)
	}
	aad := []byte(backupAADDomain + userDID + "\x00" + backup.Protection.Type)
	plain, err := aead.Open(nil, backup.Nonce, backup.Ciphertext, aad)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrAuth, err)
	}
	var wire keyringWire
	if err := json.Unmarshal(plain, &wire); err != nil {
		return nil, fmt.Errorf("%w: decode keyring: %v", ErrInvalidInput, err)
	}
	if wire.V != KeyringVersion || len(wire.Keys) == 0 || len(wire.Keys) > maxKeyringEntries {
		return nil, fmt.Errorf("%w: invalid keyring version or size", ErrInvalidInput)
	}
	out := make([]*KeyPair, 0, len(wire.Keys))
	for _, entry := range wire.Keys {
		if entry.Algorithm != SchemeHybridMlKem768X25519V1 {
			return nil, fmt.Errorf("%w: %q", ErrUnsupportedScheme, entry.Algorithm)
		}
		xBytes, err := decodeBase64(entry.X25519Priv)
		if err != nil || len(xBytes) != X25519PrivSize {
			return nil, fmt.Errorf("%w: invalid x25519 private key", ErrInvalidInput)
		}
		mSeed, err := decodeBase64(entry.MLKEM768Seed)
		if err != nil || len(mSeed) != MLKEM768SeedSize {
			return nil, fmt.Errorf("%w: invalid mlkem768 seed", ErrInvalidInput)
		}
		xPriv, err := ecdh.X25519().NewPrivateKey(xBytes)
		if err != nil {
			return nil, fmt.Errorf("%w: parse x25519 private key: %v", ErrInvalidInput, err)
		}
		mDK, err := mlkem.NewDecapsulationKey768(mSeed)
		if err != nil {
			return nil, fmt.Errorf("%w: parse mlkem768 seed: %v", ErrInvalidInput, err)
		}
		createdAt, err := time.Parse(time.RFC3339, entry.CreatedAt)
		if err != nil {
			createdAt = time.Time{}
		}
		kp, err := newKeyPair(xPriv, mDK, createdAt)
		if err != nil {
			return nil, err
		}
		if entry.KeyID != "" && kp.KeyID != entry.KeyID {
			return nil, fmt.Errorf("%w: restored keyId mismatch", ErrInvalidInput)
		}
		out = append(out, kp)
	}
	return out, nil
}

func sealZeroNonce(key, aad, plaintext []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("groupkeys: cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("groupkeys: gcm: %w", err)
	}
	var zeroNonce [BackupNonceSize]byte
	return aead.Seal(nil, zeroNonce[:], plaintext, aad), nil
}

func openZeroNonce(key, aad, ciphertext []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("groupkeys: cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("groupkeys: gcm: %w", err)
	}
	var zeroNonce [BackupNonceSize]byte
	out, err := aead.Open(nil, zeroNonce[:], ciphertext, aad)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrAuth, err)
	}
	return out, nil
}

func decodeBase64(s string) ([]byte, error) {
	if b, err := base64.RawStdEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	return base64.StdEncoding.DecodeString(s)
}

func isAllZero(b []byte) bool {
	var acc byte
	for _, v := range b {
		acc |= v
	}
	return acc == 0
}

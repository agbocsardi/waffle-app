# Sippy group keys and post-quantum key wrapping

Status: **design contract** (2026-12-17). Defines how per-video AES-256-GCM
content encryption keys (CEKs, see [media.md](media.md)) reach conversation
members and how each user's identity-tied keys sync across devices without a
Sippy backend.

## Goals

- **Post-quantum confidentiality from day one:** protect against
  harvest-now-decrypt-later attacks by combining **ML-KEM-768** (FIPS 203) with
  **X25519** for key wrapping, paired with AES-256-GCM for media blobs.
- **Zero backend, zero ordering server:** no MLS Delivery Service required;
  group membership changes cannot fork or desync.
- **Identity-tied, multi-device sync:** one rotatable PQ account keypair per
  AT Protocol DID, backed up encrypted in the user's Personal Space so iOS,
  Android, web and alt clients unlock full history without per-device state.
- **Optional membership privacy:** normal users publish their public key in
  `declaration` for handle-based invites; privacy-maximalist users may omit
  `declaration` and publish their key only inside private Conversation Spaces.
- **New members see new videos only:** adding someone wraps *future* videos to
  their key; past videos stay sealed (optional history sharing can be added
  later as a sidecar record without breaking `video`).

## 1. Account keypair (`keySchemeHybridMlKem768X25519V1`)

Each account generates a hybrid post-quantum keypair:

- **Classical:** X25519 (`32`-byte public key, `32`-byte private scalar)
- **Post-quantum:** ML-KEM-768 (`1184`-byte encapsulation key, `64`-byte
  decapsulation seed `d ‖ z`, matching Go stdlib `crypto/mlkem`)

### Public key wire format

`publicKey` is `1216` raw bytes:

```
x25519_pub (32 bytes) ‖ mlkem768_ek (1184 bytes)
```

### Key identifier (`keyId`)

Deterministic 32-character lowercase hex string:

```
keyId = hex(SHA-256("sippy-key-id-v1\x00" ‖ publicKey)[0:16])
```

Readers verify `keyId` matches `publicKey` on untrusted key records and reject
mismatches.

## 2. Publishing and discovering public keys

Two locations are supported; both carry the same `#publicKey` structure
(`keyId`, `algorithm`, `publicKey`, `createdAt`, optional `revokedAt`):

1. **Public repo (default, Germ style):** `app.sippy.temp.declaration`
   (`rkey: "literal:self"`), holding `keys: [#publicKey]` (1–16 entries).
   Lets friends invite a user by handle before sharing a space.
2. **In-space override / tinfoil-hat mode:** `app.sippy.temp.memberKey`
   (`rkey: "literal:self"`) inside a `conversation` space, holding
   `keys: [#publicKey]` (1–16 entries). Lets users who omit `declaration`
   participate via out-of-band invite links without revealing Sippy usage in
   their public repo.

### Recipient key selection

When sealing a video for a conversation's current members (always including the
author themselves so their other devices and alt clients can play it):

1. For each member DID, check `memberKey` (`rkey: "self"`) in this space first;
   if absent, read `declaration` (`rkey: "self"`) from their public repo.
2. Pick the newest non-revoked key entry whose `algorithm` is supported
   (`#keySchemeHybridMlKem768X25519V1`), verifying `keyId` and byte length
   (`1216` bytes).
3. If a current member has no usable public key yet (e.g. pending invitee),
   skip them for this video; once they publish a key, subsequent videos wrap
   for them. Fetch or validation failures other than an explicit not-found are
   errors that fail key resolution closed rather than silently omitting an
   intended member.

## 3. Wrapping and unwrapping a video CEK

Each video has a fresh random 32-byte AES-256-GCM content key `CEK`
([media.md](media.md)). For each recipient `(recipientDID, keyId, publicKey)`:

### Context string (`info`)

Binds the wrap to the exact space, record and recipient so wraps cannot be
transplanted across records or conversations:

```
info = "sippy-wrap-v1\x00"
     ‖ spaceURI ‖ "\x00"
     ‖ authorDID ‖ "\x00"
     ‖ rkey ‖ "\x00"
     ‖ recipientDID ‖ "\x00"
     ‖ keyId
```

(All components UTF-8 bytes; `spaceURI` is the canonical `at://<owner>/space/<type>/<key>` URI.)

### Wrap (sender)

1. Split `publicKey` into `x25519_pub` (32 B) and `mlkem768_ek` (1184 B).
2. Generate ephemeral X25519 keypair `(eph_priv, eph_pub)` and compute
   `ss_ecdh = X25519(eph_priv, x25519_pub)` (32 B). Reject all-zero output.
3. Run `ss_pq, ct_pq = ML-KEM-768.Encaps(mlkem768_ek)` (`ss_pq` 32 B,
   `ct_pq` 1088 B).
4. Derive 32-byte key-encryption key `KEK` with HKDF-SHA256:
   - `IKM = ss_pq ‖ ss_ecdh` (64 B)
   - `salt = SHA-256("sippy-wrap-salt-v1\x00" ‖ eph_pub ‖ ct_pq ‖ publicKey)` (32 B)
   - `info = context string above`
5. Seal `CEK` (32 B) with AES-256-GCM:
   - key = `KEK`
   - nonce = 12 zero bytes (safe: `KEK` is freshly derived per wrap from
     ephemeral randomness)
   - AAD = `info`
   - `wrappedCek = ciphertext ‖ tag` (48 B)

### Unwrap (recipient)

1. Find the entry in `recipients` matching `(viewerDID, keyId)` where `keyId`
   exists in the viewer's unlocked keyring.
2. Validate lengths (`ephPub` 32 B, `kemCt` 1088 B, `wrappedCek` 48 B).
3. Compute `ss_ecdh = X25519(x25519_priv, eph_pub)` and
   `ss_pq = ML-KEM-768.Decaps(mlkem768_dk, ct_pq)`.
4. Recompute `salt`, `info`, `KEK`, and open `wrappedCek` with AES-256-GCM
   (nonce = 12 zero bytes, AAD = `info`).
5. On tag failure, reject; never fall back to unauthenticated bytes.

## 4. Envelope blob in `encryptedMedia.key`

`encryptedMedia.key` is an **open union**. For this scheme, the member is
`app.sippy.temp.defs#recipientEnvelopeKey`:

- `scheme`: `app.sippy.temp.defs#keySchemeHybridMlKem768X25519V1`
- `envelope`: `blob` (`application/octet-stream`, `maxSize: 512000` — ~512 KB,
  supporting ~300 recipients while keeping the `video` record JSON tiny)

The envelope blob is UTF-8 JSON (unpadded standard base64 for binary fields,
matching Go atproto tooling):

```json
{
  "v": 1,
  "scheme": "app.sippy.temp.defs#keySchemeHybridMlKem768X25519V1",
  "recipients": [
    {
      "did": "did:plc:...",
      "keyId": "0123456789abcdef0123456789abcdef",
      "ephPub": "<unpadded base64, 32 B>",
      "kemCt": "<unpadded base64, 1088 B>",
      "wrappedCek": "<unpadded base64, 48 B>"
    }
  ]
}
```

For a 1:1 (2 recipients) the envelope is ~3.5 KB; for a 10-person group it is
~17 KB. Because `encryptedMedia.key` is an open union, future schemes (e.g.
PQ-MLS for very large groups) can be added as new union variants without
changing `video` or `encryptedMedia`.

## 5. Encrypted key backup in Personal Space (`keyBackup`)

To keep iOS, Android, web and alt clients seamlessly synced without exposing
private keys to the user's PDS, the user stores `app.sippy.temp.keyBackup`
(`rkey: "literal:self"`) inside their `personal` space
(`com.atproto.personalspace.policy`).

### Plaintext keyring payload (before sealing)

UTF-8 JSON containing every active and rotated private key for this DID:

```json
{
  "v": 1,
  "keys": [
    {
      "keyId": "0123456789abcdef0123456789abcdef",
      "algorithm": "app.sippy.temp.defs#keySchemeHybridMlKem768X25519V1",
      "x25519Priv": "<unpadded base64, 32 B>",
      "mlkem768Seed": "<unpadded base64, 64 B>",
      "createdAt": "2026-12-17T18:00:00Z"
    }
  ]
}
```

### Protection modes (`protection` open union)

The `keyBackup` record stores `protection` (open union), `nonce` (12 random
bytes), `ciphertext` (up to 8 KB — enough for 25+ rotated account keys), and
`updatedAt`. Two modes are defined so
apps can default to an unbreakable auto-generated Recovery Key (saved in iCloud
Keychain / Google Password Manager / 1Password) while also supporting a
user-chosen passphrase:

1. **`#recoveryKeyV1` (default):**
   - Secret: 32 random bytes generated on device (displayed to the user as
     bech32 / grouped base32 or diceware words and saved in the OS password
     manager).
   - Record carries `salt` (16–32 random bytes).
   - `backupKey = HKDF-SHA256(secret, salt, "sippy-keybackup-recovery-v1\x00" ‖ userDID)` (32 B).
2. **`#passphraseArgon2idV1` (optional user passphrase):**
   - Record carries `salt` (16–32 random bytes), `time` (iterations, ≥ 3),
     `memoryKiB` (≥ 65536, i.e. 64 MiB), `threads` (≥ 1, ≤ 16).
   - Clients enforce those minimum floors when creating backups and reject
     absurd ceilings (e.g. `memoryKiB > 1048576`) on untrusted records.
   - `backupKey = Argon2id(UTF8(passphrase), salt, time, memoryKiB, threads, 32)`.

### Sealing `keyBackup`

- Cipher: AES-256-GCM under `backupKey`
- Nonce: fresh random 12 bytes on every write (never reused on rotation or
  passphrase change)
- AAD: `"sippy-keybackup-v1\x00" ‖ userDID ‖ "\x00" ‖ protection.$type`

## 6. Rotation and membership lifecycle

- **Key rotation:** generate a new PQ keypair, append it to `keyBackup` (keep
  all previous private keys so historical videos remain playable!), seal with a
  fresh nonce, write `keyBackup`, then publish the new public key in
  `declaration` (and any `memberKey` records), optionally setting `revokedAt`
  on the old public key.
- **Adding a member:** future videos include their DID in `recipients`. Past
  videos are not re-wrapped in v1.
- **Removing a member:** revoke their Space access (`removeMember` /
  `EjectMember`) and omit their DID from future videos.
- **Lost recovery secret:** the PDS cannot recover the keyring. The user can
  generate a fresh keypair (replacing `keyBackup` and rotating `declaration`)
  to receive all future videos, forfeiting only videos wrapped to the lost key.

# Sippy (Waffle) records

A Sippy conversation is an AT Protocol space of type
`app.sippy.temp.conversation` (`key: "tid"`). It is either owned by one
account (1:1 or solo staging) or by an `atgrp` group (named group, one or more
spaces per group). Personal cross-device sync lives in an owner-only
`app.sippy.temp.personal` space (`key: "literal:self"`). Conversation kinds,
roles, titles, permissions, feed and unread rules are fixed in
[conversations.md](conversations.md).

The schemas live in [`lexicons/app/waffle/temp/`](../lexicons/app/waffle/temp/);
[lexicon.md](lexicon.md) records why they look like this, [media.md](media.md)
defines blob sealing and metadata transcripts, and [group-keys.md](group-keys.md)
defines hybrid post-quantum key wrapping. This file describes the shapes
`core/waffle` reads and validates today.

## `app.sippy.temp.video` (conversation space, `rkey: tid`)

One posted video, written by its author into the conversation's space.

| Field | Type | Notes |
| --- | --- | --- |
| `$type` | string | `app.sippy.temp.video`. Anything else is rejected by validation. |
| `createdAt` | RFC 3339 string | Client-declared recording time. Round/week bucketing is derived from it, never stored. |
| `media` | open union, required | `app.sippy.temp.defs#encryptedMedia`, `app.sippy.temp.defs#plainMedia` (dev/tests only), or a type this build does not know. |
| `durationMs` | integer, optional | Cosmetic. Readers treat a malformed value or one outside `(0, 86400000]` as unknown (0) and never reject the record for it. |
| `aspectRatio` | object, optional | `{width, height}`, both positive integers. Dropped silently when malformed. |

### The media union

The union is open, so a record always decodes; the decoded kind and
`Media.Playable()` say whether the video can be played:

- `#encryptedMedia` — end-to-end encrypted media, an init blob plus segment
  blobs ([media.md](media.md)). Kind `encrypted`. It carries:
  - `scheme`: the encryption scheme. Only
    `app.sippy.temp.defs#schemeSegmentedAesGcmV1` is implemented, and the media
    is playable only for it.
  - `init`: the encrypted init blob (`application/octet-stream`, ≤ 200 kB).
  - `segments`: 1 to 1000 `{blob, durationMs}` entries in play order, each
    `durationMs` from 1 ms to 60 s and blob ≤ 5 MB. Start times are computed
    from the durations by the core, never stored.
  - `poster`, optional: encrypted still frame (`application/octet-stream`,
    ≤ 1.1 MB). Dropped silently when malformed.
  - `metadata`, optional: encrypted private JSON blob (`application/octet-stream`,
    ≤ 1 MB; on-device timestamped transcripts and future private per-video
    metadata, sealed as blob kind 4). Dropped silently when malformed.
  - `key`, open union (optional during `.temp.` transition; required in stable):
    `#recipientEnvelopeKey` (`scheme` + `envelope` blob ≤ 512 kB, see
    [group-keys.md](group-keys.md)) or an unknown future key type.
- `#plainMedia` — unencrypted media (`video/mp4` ≤ 100 MB, optional JPEG/WebP
  poster ≤ 1 MB). Development and tests only; dropped before stable.
- any other or missing `$type` — kind `unknown`, carrying no blob references.

## `app.sippy.temp.settings` (conversation space, `rkey: literal:self`)

Shared conversation settings: optional `title` (≤ 100 runes / 1000 bytes),
optional `days` (1–7 weekdays `0`..`6`), and required RFC 3339 `updatedAt`. Any
member may write their own record; `waffle.ResolveSettings` picks the newest
valid `updatedAt` (tie-breaking deterministically by DID descending).

## `app.sippy.temp.memberKey` (conversation space, `rkey: literal:self`) and `app.sippy.temp.declaration` (public repo, `rkey: literal:self`)

Both carry `keys` (1–16 `#publicKey` entries: `keyId`, `algorithm`,
`publicKey` `$bytes`, `createdAt`, optional `revokedAt`). For supported
algorithms (`#keySchemeHybridMlKem768X25519V1`), validation verifies `keyId`
and the 1216-byte hybrid key encoding via `groupkeys.VerifyPublicKey`.
`waffle.SelectActiveKey` prefers an in-space `memberKey` over a public
`declaration` and returns the newest non-revoked supported key.

## Personal space (`app.sippy.temp.personal`, `key: literal:self`)

- `app.sippy.temp.bookmark` (`rkey: tid`): cold membership record (`space`
  `at://.../space/...` URI ≤ 512 bytes, `joinedAt`, optional `muted`, `archived`,
  `kind` (`direct`/`group`), `peerDid` for 1:1 identity across cache clears and
  withdrawals, and `memberDids` for non-owner group sync hints).
- `app.sippy.temp.readState` (`rkey: tid`, matching its `bookmark` `rkey`):
  hot unread cursor (`lastSeenAt`).
- `app.sippy.temp.keyBackup` (`rkey: literal:self`): encrypted PQ keyring
  (`protection` open union of `#recoveryKeyV1` and `#passphraseArgon2idV1`,
  12-byte `nonce`, ≤ 8192-byte `ciphertext`, `updatedAt`), bridged to
  `core/groupkeys` via `KeyBackupRecordFromSealed` and `ToSealed`.

### Private browser preview

The web experiment uses an owner-only member-list space for the signed-in
author's recordings. It reuses the conversation space type and existing
video collection. This is staging for one account, with no peer invitations
or new conversation kind. The browser allocates one TID per staged recording
and retains it for upload retries. Key envelopes are omitted in the local
preview; only the origin's local library holds the key needed to read the
upload.

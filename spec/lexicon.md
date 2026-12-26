# Sippy (Waffle) lexicon design notes

Status: **draft, development namespace**. The draft JSON schemas live in
[`lexicons/app/waffle/temp/`](../lexicons/app/waffle/temp/) and pass
`goat lex lint` (updated 2026-12-21). Nothing is published. `core/waffle` still
reads the earlier `.temp.` video shape until ported (see [records.md](records.md)
and §6). On 2026-12-07 a plain video, an encrypted-placeholder video and a
reaction were written into a real `app.sippy.temp.conversation` space on
Snowglobe and read back unchanged (throwaway probe, not committed).

## 1. Decisions so far

| Decision | Choice | Why |
| --- | --- | --- |
| Namespace | `app.sippy.temp.*` until the production Sippy domain is bought | Third-party use effectively freezes a lexicon. `.temp.` signals "not stable" and keeps us free to rename once (e.g. `app.sippy.*`). |
| A video check-in | A single encrypted video. Nothing else is required | Product: a check-in is just a video. |
| Space layout (2026-12-17) | **One** unified `conversation` space (`key: "tid"`) for 1:1s, `atgrp` groups, and solo staging — plus **one** `personal` space (`key: "literal:self"`) per user | Groups aren't artificially capped at one conversation; `atgrp`'s `getGroup` lists spaces anyway. `personal` syncs each user's convo list and unread state across iOS/Android/web and alt clients. Note: `core/atproto/groups/groups.go` currently uses `skey: "self"` and must switch to `tid`. |
| Personal space split (2026-12-17) | Two sidecar collections sharing the same `rkey` (`tid`): `bookmark` (cold: `space`, `joinedAt`, future `muted`/`archived`) and `readState` (hot: `lastSeenAt`) | Prevents frequent `lastSeenAt` writes from clobbering cold prefs or alt-client fields across devices, with negligible overhead (parallel `listRecords` to the user's own PDS). |
| Shared convo settings (2026-12-17) | Shared `settings` record (`rkey: "literal:self"`) inside `conversation`: optional `title`, `days`, plus `updatedAt`; **latest-wins** | Waffle days are shared by the conversation, and a group with multiple Sippy spaces needs per-space titles. Any member can write their own `settings` (`rkey: "self"`); apps pick the newest `updatedAt` (tie-break by DID) — chill UX, lets either friend in a 1:1 change days. |
| Encryption (2026-12-17) | **E2EE-only in the stable schema** (`plainMedia` dropped before stable; `media` stays an open union) | Spaces give access control, not confidentiality: PDSes and authorised apps can read plaintext space data. Dropping `plainMedia` in stable makes privacy a hard guarantee. |
| Plaintext metadata (2026-12-17) | **Drop plaintext `alt`**; keep only `createdAt` + optional `durationMs` and `aspectRatio` in the clear | Plaintext `alt` leaks private video content to PDSes. Rounds/weeks are derived in `core/` from `createdAt`, never stored. |
| Media format (2026-12-10) | HEVC + AAC, stored like HLS: an encrypted init blob plus ~6 s encrypted segment blobs, listed in the record | Seeking fetches one small blob, no per-blob PDS limit matters, no hard length cut-off. See [media.md](media.md). |
| Encrypted `metadata` blob (2026-12-17) | Optional `metadata` blob (`application/octet-stream`) on `encryptedMedia`, sealed with the per-video AES-256-GCM key | Stores on-device timestamped transcripts (for copyable `0:29 re:"<snippet>"` reply snippets) and any future private per-video metadata with zero PDS leaks and without bloating repo JSON or changing the lexicon. |
| Key wrapping / PQ readiness (2026-12-17) | **Per-video hybrid PQ wrapping** (ML-KEM-768 + X25519) via an **open `key` union** on `encryptedMedia`, with **identity-tied account keys** (encrypted backup in `personal` space) | AES-256-GCM blobs are already quantum-resistant; hybrid ML-KEM-768 + X25519 (Go stdlib `crypto/mlkem`) makes key wrapping PQ too, with zero ordering server (unlike MLS, impossible to fork!). Identity-tied keys (1 wrap per member, ~1.2 KB each) keep iOS, Android, web, and alt clients seamlessly in sync. Keeping `keys: [...]` as a list supports rotation and future multi-device without schema changes, and the open `key` union leaves room for PQ-MLS later. |
| Reactions & replies (2026-12-17) | **Drop `reaction` from v1**; use copyable timestamped transcript snippets into external chat apps | Keeps v1 small and avoids turning Sippy into another chat app. Adding a new `reaction` collection later is always non-breaking. |
| Public `declaration` (2026-12-17) | Optional `declaration` (`rkey: "literal:self"`) in user's public repo (Germ style) | Publishes *"I use Sippy"* + public PQ device keys so friends can invite by handle. Optional: privacy-maximalist users can omit it and join via out-of-band invite links + in-space device keys. |
| Public `profile` (2026-12-21) | Optional `profile` (`rkey: "literal:self"`) in user's public repo: display name, avatar, optional IANA `timeZone`; optional Bluesky import | Friends see who sent a waffle and when it was recorded in the sender's local time. `timeZone` is optional for users who prefer not to publish it, and the apps can offer to import a Bluesky profile's display name and avatar (re-uploading the avatar to the user's PDS; `timeZone` is chosen on device). |

## 2. Rules we follow (from the atproto docs)

These are the constraints that make lexicon mistakes expensive. Sources at the end.

- **Published schemas only grow.** New fields must be optional; required fields
  cannot be removed or made optional; types and size limits cannot change;
  closed `enum`s cannot gain values. Anything else needs a new NSID (`fooV2`)
  and every app then handles both, forever. Old records cannot be migrated: they
  sit in every user's own PDS.
- **Require as little as possible.** `video` requires only `media` and
  `createdAt`.
- **Prefer extensible forms:** `knownValues` + `token`s instead of closed
  `enum`s; open unions instead of a single `ref`; arrays of objects instead of
  bare strings.
- **DIDs, not handles,** for any reference to an account in a record.
- **Every text field** gets `maxGraphemes` plus `maxLength` (10 to 20 bytes per
  grapheme). Every main definition gets a `description`.
- **Shared types** go in a `.defs` lexicon (`*.defs`).
- **Booleans** are phrased so `false` is the default.
- **Sidecar records** (same record key, different collection) extend a record
  without breaking strong references to it.
- **NSID authority is DNS.** `app.sippy.foo` is owned by whoever controls
  `sippy.app`. Publishing means a `_lexicon.<authority>` TXT record pointing at
  a DID, plus `com.atproto.lexicon.schema` records in that account. Permission
  sets are published and resolved the same way, so the OAuth consent screen
  depends on the domain too.
- **Blob permissions cannot go in a permission set** (caught by `goat lex lint`):
  blob upload scopes are requested directly by the client alongside
  `include:<namespace>.authBasic`.

## 3. Target schema map (as of 2026-12-17)

Names shown under `app.sippy.temp.*` until the production domain is bought.

### Conversation Space: `app.sippy.temp.conversation` (`type: "space"`)

- `key: "tid"`: fresh TID per conversation — used uniformly for 1:1s (user DID
  authority, `simplespace`), `atgrp` groups (group DID authority, `org.atgrp.policy`),
  and solo staging spaces.
- `collections`: `video`, `settings`, `memberKey`.

#### `app.sippy.temp.video` (`type: "record"`, `key: "tid"`)

- `media` (required): open union. In the stable schema, only `#encryptedMedia`
  (open so new encrypted formats can be added without `videoV2`). During
  development in `.temp.`, `#plainMedia` still exists for existing tests.
- `createdAt` (required): client-declared recording time. Round/week bucketing
  is derived in `core/` from this, never stored.
- Optional and cosmetic: `durationMs`, `aspectRatio` (same shape as
  `app.bsky.embed.defs#aspectRatio`). No plaintext `alt`.

#### `app.sippy.temp.settings` (`type: "record"`, `key: "literal:self"`)

- Shared conversation settings written inside the `conversation` space:
  optional `title` (for groups with multiple Sippy spaces, or custom titles),
  optional `days` (shared Waffle weekdays), and required `updatedAt`.
- Any member may write their own `settings` record (`rkey: "self"`); readers
  pick the record with the newest `updatedAt` (tie-breaking deterministically
  by DID).

#### `app.sippy.temp.memberKey` (`type: "record"`, `key: "literal:self"`)

- Per-space public PQ key list (`keys: [#publicKey]`) written inside a
  `conversation` space for privacy-maximalist users who omit a public
  `declaration`, or to override keys per space (see [group-keys.md](group-keys.md)).

### Personal Space: `app.sippy.temp.personal` (`type: "space"`)

- `key: "literal:self"`: one per user, created under
  `com.atproto.personalspace.policy` (readable only by the account owner).
- Collections syncing across iOS, Android, web, and alt clients:
  - `app.sippy.temp.bookmark` (`key: "tid"`): cold membership record — `space`
    (required `at://.../space/...` URI), `joinedAt` (required datetime), and optional
    prefs (`muted`, `archived`, default `false`).
  - `app.sippy.temp.readState` (`key: "tid"`): hot unread cursor sharing the
    same `rkey` as its `bookmark` — `lastSeenAt` (required datetime). Orphaned
    `readState` records without a matching `bookmark` are ignored by readers.
  - `app.sippy.temp.keyBackup` (`key: "literal:self"`): passphrase /
    recovery-key encrypted copy of the user's PQ account private key(s) so any
    device or alt client unlocks full history while keeping the PDS blind
    (see [group-keys.md](group-keys.md)).

### Public Repo: `app.sippy.temp.declaration` (`type: "record"`) *(optional)*

- `key: "literal:self"` in the user's public repo (Germ pattern).
- Signals *"this account uses Sippy"* and publishes a list (`keys: [...]`) of
  the user's public PQ account key(s) (`keyId`, algorithm token, public key
  bytes) so friends can invite them by handle — a list allows clean key
  rotation over time.
- Optional: users who want to hide even Sippy membership omit this record and
  join via out-of-band invite links + in-space public key records.

### Public Repo: `app.sippy.temp.profile` (`type: "record"`) *(optional)*

- `key: "literal:self"` in the user's public repo.
- `displayName` (optional, ≤ 64 graphemes / 640 bytes), `avatar` blob
  (optional, `image/png`, `image/jpeg` or `image/webp`, ≤ 1 MB), optional
  `timeZone` (IANA identifier, e.g. `Europe/Budapest`, ≤ 64 bytes), and
  required `updatedAt`.
- `timeZone` is optional so users can keep their time zone private: when
  present, friends show a waffle's recording time and the friend's current
  local time in that zone; when omitted, only the viewer's zone is used.
- If the user has a Bluesky profile, the apps offer to import its display name
  and avatar (while `timeZone` is optionally set on device). The avatar is
  downloaded from Bluesky and re-uploaded to the user's PDS, with receipt
  CID/size/MIME verified before the profile record is written.

### Shared definitions: `app.sippy.temp.defs`

- `encryptedMedia`: HLS-style encrypted video ([media.md](media.md)):
  - `scheme` (`knownValues`: `#schemeSegmentedAesGcmV1`)
  - `init` (encrypted fMP4 init blob, `application/octet-stream`, ≤ 200 kB)
  - `segments` (1–1000 `#encryptedSegment`, in play order)
  - `poster` (optional encrypted still frame, `application/octet-stream`, ≤ 1.1 MB)
  - `metadata` (optional encrypted JSON blob, `application/octet-stream` — holds
    on-device timestamped transcripts and any future private per-video metadata,
    sealed under the same per-video key with its own AAD label)
  - `key` (open union — replaces the current `keyRef`/`wrappedKey` placeholders
    once `spec/group-keys.md` is settled; sized/structured for hybrid PQ such as
    ML-KEM-768/1024 + X25519 or PQ-MLS)
- `encryptedSegment`: `blob` (`application/octet-stream`, ≤ 5 MB) and
  `durationMs` (1 ms–60 s). Start times are summed by `core/`, never stored.
- `schemeSegmentedAesGcmV1` (`type: "token"`): each blob (`init`, `segments`,
  `poster`, `metadata`) sealed separately with AES-256-GCM under a fresh
  per-video content key, bound to its role/position.
- `aspectRatio`: `{width, height}`, positive integers.
- `plainMedia`: currently present in `.temp.` for tests; dropped before stable.

### Permission set: `app.sippy.temp.authBasic` (`type: "permission-set"`)

- Bundles OAuth permissions for `conversation` spaces (`video`, `settings`,
  manage spaces), the user's `personal` space, and the public `declaration`
  and `profile` records.
- Requested as `include:app.sippy.temp.authBasic` plus a separate `blob:` scope
  for uploads. The native apps request this scope; the authorization server
  resolves the permission-set and space lexicons, so they must be published
  before sign-in with it can succeed. The fixture's wildcard `space:` scope is
  test-only reconciliation and never belongs in hosted client metadata.

## 4. Replies & external chat handoff

Instead of building in-app text chat or v1 emoji reactions (`reaction.json`
removed from v1 scope):

- **Copyable timestamped transcript snippet:** on-device transcription produces
  timestamped text (stored inside the encrypted `metadata` blob, or transcribed
  locally on demand), letting viewers copy e.g. `0:29 re:"<snippet>"` straight
  into WhatsApp/Signal/iMessage/Germ.
- **Optional Germ DM handoff:** show a "message on Germ" button on a member's
  profile when they publish `com.germnetwork.declaration`.
- **Future additions (non-breaking):** video responses (`reply` optional field
  on `video`) or emoji `reaction` records can always be added later without
  breaking published schemas.

## 5. Open questions

- **Q1. Size limits confirmation.** Confirm segment/init/poster/metadata/envelope
  `maxSize` bounds against real encoder, transcript and group-wrap output before
  publishing, since size limits cannot change once published.
- **Q2. Deleting a video.** Deleting the record unreferences its blobs; verify
  PDS blob GC behaviour for orphaned encrypted blobs.

## 6. Path to stable

1. Implement [group-keys.md](group-keys.md) and encrypted `metadata` (blob kind
   4 in [media.md](media.md)) in `core/`.
2. Update `core/atproto/groups/groups.go` from `skey: "self"` to `tid`, and
   port `core/waffle` + apps to `settings`, `personal` (`bookmark`, `readState`,
   `keyBackup`), `declaration`/`memberKey`, and `encryptedMedia.key`.
3. Confirm Q1 size limits on real devices.
4. Buy the production Sippy domain; rename `app.sippy.temp.*` once to the
   final NSID authority, drop `plainMedia`, and make `encryptedMedia.key`
   required.
5. Rename the apps' OAuth scope, hosted metadata `scope` and lexicons from
   `include:app.sippy.temp.authBasic` to `include:<ns>.authBasic` plus `blob:`.
6. Run `goat lex lint` and `goat lex breaking` against published versions on
   every subsequent change.
7. Publish `_lexicon` TXT records and run `goat lex publish`.

## Sources

- [Lexicon Style Guide](https://atproto.com/guides/lexicon-style-guide)
- [Lexicon spec: evolution, publication and resolution](https://atproto.com/specs/lexicon)
- [Paul Frazee, Guidance on Authoring Lexicons](https://www.pfrazee.com/blog/lexicon-guidance)
- [Permissions spec (permission sets, space permissions)](https://atproto.com/specs/permission)
- [NSID spec](https://atproto.com/specs/nsid), [Record key spec](https://atproto.com/specs/record-key)
- [Proposal 0016: Atproto Spaces](https://github.com/bluesky-social/proposals/blob/main/0016-permissioned-data/README.md)
- [bluesky-social/bulletin (space + permission-set examples)](https://github.com/bluesky-social/bulletin)
- [Germ: Render a Germ DM button in your AppView](https://mark-germ.leaflet.pub/3mem22lhe222t), [germ-network/lexicon](https://github.com/germ-network/lexicon/)
- [AT Messaging Proto (E2EE MLS draft)](https://github.com/ATProtocol-Community/atmessaging-proto)

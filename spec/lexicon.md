# Waffle lexicon design notes

Status: **draft, development namespace**. The schemas live in
[`lexicons/app/waffle/temp/`](../lexicons/app/waffle/temp/) and pass
`goat lex lint`. Nothing is published. On 2026-12-07 a plain video, an
encrypted-placeholder video and a reaction were written into a real
`app.waffle.temp.conversation` space on Snowglobe and read back unchanged
(throwaway probe, not committed); `goat lex validate` accepts sample records and
rejects one without `media`. This document records what we decided,
why, and what is still open, so the design can be picked up later without
re-reading the research.

## 1. Decisions so far (2026-12-07)

| Decision | Choice | Why |
| --- | --- | --- |
| Namespace | `app.waffle.temp.*` until the production domain is bought | Third-party use effectively freezes a lexicon. `.temp.` signals "not stable" and keeps us free to rename. The final NSID authority is the domain we buy (see §5). |
| A waffle | A single video. Nothing else is required | Product: a waffle is just a video. |
| Encryption | Yes, end-to-end, designed in from day one | Spaces give access control, not confidentiality: PDSes and authorised apps can read space data. Adding encryption later would force a `videoV2`. |
| Media field | An open union of `plainMedia` and `encryptedMedia` | Lets us ship plain first (or keep it for tests) and add or replace encryption schemes without breaking the record. |
| Reactions/replies | Sketch only (`reaction`), replies undecided | See §4. |
| Media format (2026-12-10) | HEVC + AAC, stored like HLS: an encrypted init blob plus ~6 s encrypted segment blobs, listed in the record | Seeking fetches one small blob, no per-blob PDS limit matters, no hard length cut-off. See [media.md](media.md). |

## 2. Rules we follow (from the atproto docs)

These are the constraints that make lexicon mistakes expensive. Sources at the end.

- **Published schemas only grow.** New fields must be optional; required fields
  cannot be removed or made optional; types and size limits cannot change;
  closed `enum`s cannot gain values. Anything else needs a new NSID (`fooV2`)
  and every app then handles both, forever. Old records cannot be migrated: they
  sit in every user's own PDS.
- **Require as little as possible.** `video` requires only `media` and
  `createdAt`.
- **Prefer extensible forms:** `knownValues` instead of `enum`; open unions
  instead of a single `ref`; arrays of objects instead of bare strings.
- **DIDs, not handles,** for any reference to an account in a record.
- **Every text field** gets `maxGraphemes` plus `maxLength` (10 to 20 bytes per
  grapheme). Every main definition gets a `description`.
- **Shared types** go in a `.defs` lexicon (`app.waffle.temp.defs`).
- **Booleans** are phrased so `false` is the default.
- **Sidecar records** (same record key, different collection) extend a record
  without breaking strong references to it. That is our extension path for
  per-waffle metadata we have not thought of yet.
- **NSID authority is DNS.** `app.waffle.foo` is owned by whoever controls
  `waffle.app`. Publishing means a `_lexicon.<authority>` TXT record pointing at
  a DID, plus `com.atproto.lexicon.schema` records in that account. Permission
  sets are published and resolved the same way, so the OAuth consent screen
  depends on the domain too.
- **Blob permissions cannot go in a permission set** (caught by `goat lex lint`):
  blob upload scopes are requested directly by the client alongside
  `include:app.waffle.temp.authBasic`.

## 3. The schemas

### `app.waffle.temp.conversation` (space type)

- `key: tid`: the space key. A 1:1 or group gets a fresh TID when created.
- Authority: the owner's DID for a 1:1, an atgrp group DID for a group (as the
  prototype did). One space type for both kinds. The kind (group/direct) is
  currently app state, not schema; see open question Q5.
- `collections`: `video`, `reaction`. Other record types can still be written,
  but need extra permissions, so new collections should be added here when
  they are introduced.

### `app.waffle.temp.video` (record)

- `media` (required): open union of `defs#plainMedia` or `defs#encryptedMedia`.
- `createdAt` (required): client-declared recording time. Week bucketing
  ("Wednesday") is computed in the core from this, never stored, so the rule
  can change without touching records.
- Optional and cosmetic: `durationMs`, `aspectRatio` (same shape as
  `app.bsky.embed.defs#aspectRatio`), `alt`.
- `alt` is currently **plaintext even when the media is encrypted**, which leaks
  the description. See Q2.
- Record key `tid`. The core (`core/waffle/records.go`) reads this shape: it
  decodes the union, validates `plainMedia` and treats `encryptedMedia` as
  recognised but not yet decodable. See [records.md](records.md).

### `app.waffle.temp.defs`

- `plainMedia`: `video` blob (`video/mp4`, HEVC ≤ 720p, ≤ 30 fps) plus optional
  `poster` (`image/jpeg`/`image/webp`). Development and tests only; the apps
  publish `encryptedMedia`.
- `encryptedMedia`: the video stored like an HLS stream ([media.md](media.md)).
  `scheme`, `init` (encrypted fMP4 init blob, ≤ 200 kB), `segments` (1–1000
  `#encryptedSegment`, in play order), optional `poster` (≤ 1.1 MB). All blobs
  `application/octet-stream`. `keyRef`/`wrappedKey` are still placeholders until
  `spec/group-keys.md` (Q1).
- `encryptedSegment`: `blob` (≤ 5 MB) and `durationMs` (1 ms–60 s), both
  required. Start times are summed by the core, never stored.
- `schemeSegmentedAesGcmV1` token: each blob sealed separately with AES-256-GCM
  under a fresh per-video content key, bound to its position. Replaces the
  earlier single-blob `schemeChunkedAesGcmV1` placeholder, which needed byte-range
  reads to seek.

### `app.waffle.temp.reaction` (record, sketch)

- `subject` (`com.atproto.repo.strongRef` to a video), `emoji` (1 grapheme),
  `createdAt`. Written by the reacting member into the same space, so everyone
  in the conversation sees it, and nobody else.
- Not encrypted: an emoji plus a reference reveals little, but it does reveal
  who reacted to what. See Q3.

### `app.waffle.temp.authBasic` (permission set)

- One space permission: all Waffle conversations (`authority: *`), read and
  write `video`/`reaction`, and manage (create/update/delete) spaces.
- Requested as `include:app.waffle.temp.authBasic` plus a separate `blob:` scope
  for uploads. Not wired into the apps yet: they still request
  `atproto transition:generic`.

## 4. Reactions, responses, replies (brainstorm)

Three different things that are easy to conflate:

1. **Reactions:** a tap (emoji) on a waffle. Cheap, many per waffle. The
   `reaction` record covers this.
2. **Video responses:** a waffle made in answer to another. This could simply be
   an optional `reply` field on `video` (a `strongRef` to the waffle answered),
   added later as an optional field, which the evolution rules allow. No new
   collection needed.
3. **Text conversation:** chatting about a waffle, or in general. This is
   messaging, which is its own hard problem (E2EE, multi-device, delivery).

### Reusing Germ DM (or another messenger) for text replies

**What Germ is:** an E2EE messenger on MLS (IETF RFC 9420), tied to atproto
identities. It publishes `com.germnetwork.declaration` records: an account that
has one has bound its DID to Germ keys, and the record says who may see a
"message me" button (`messageMe.showButtonTo`: `everyone` or `usersIFollow`)
plus a `messageMeUrl`. An app renders a button that opens Germ with the fragment
`#<profile DID>+<viewer DID>`.

**Options:**

| Option | Pros | Cons |
| --- | --- | --- |
| A. Hand off to Germ (deep link from a waffle or profile) | No messaging to build; real E2EE; follows the convention Germ published for apps | Leaves Waffle; 1:1 only through that link, no group context; no link back to the specific waffle (the URL fragment carries only DIDs); depends on Germ being installed and the other person having a declaration |
| B. Our own encrypted comment records in the space | Stays in Waffle; group context; tied to the waffle | We build message encryption, ordering and notifications; overlaps with what a messenger already solves |
| C. Adopt a shared E2EE messaging standard (AT Messaging Proto, the community MLS working-group draft) | Interoperable; MLS groups map naturally onto Waffle groups | Still a draft; heavy to implement now |
| D. No text at all; only reactions and video responses | Truest to "a waffle is just a video" | Users may want quick words |

Current leaning (not decided): **D now, A as a convenience.** Show a "message
on Germ" button on a member's profile when they have a
`com.germnetwork.declaration`, and keep text conversation out of Waffle's
records. Revisit C if MLS ends up being the group-key mechanism for our video
encryption anyway (Q1), since then the group state exists already.

## 5. Open questions

- **Q1. Group key management.** How do members get the key that unwraps each
  video's content key? Options: MLS (one MLS group per conversation; reusable
  for messaging, see §4C), or a simpler scheme (per-epoch group key wrapped to
  each member's device key, rotated on membership change). Decides the real
  shape of `encryptedMedia` (`keyRef`/`wrappedKey`). Goes in
  `spec/group-keys.md`.
- **Q2. What metadata stays plaintext?** Today `createdAt`, `durationMs`,
  `aspectRatio`, `alt` and reaction emoji are visible to the PDS and authorised
  apps. Options: move cosmetic metadata (and `alt`) inside an encrypted envelope
  blob, keeping only `createdAt` in clear for ordering. Segment count and
  durations are also in clear, and reveal the length about as well as
  `durationMs` does.
- **Q3. Encrypt reactions?** Same trade-off as Q2, at much higher volume.
- **Q4. Device keys.** Encryption needs per-device keys published somewhere
  (a declaration record?), which means another collection, probably a public
  `app.waffle.temp.declaration` (`literal:self`), the atproto pattern for "this
  account uses Waffle". It could also carry key packages if we use MLS.
- **Q5. Kind (group vs 1:1) in the schema?** Today it is app state. Two space
  types (`conversation`, `direct`) would make it explicit and let the consent
  screen differ; one type is simpler. No data written yet, so free to decide.
- **Q6. Seen/unread state.** Personal, not shared: a personal space
  (`com.atproto.personalspace.policy`) record per conversation, or local only.
- **Q7. Deleting a waffle** is deleting the record; with encryption, also make
  sure the ciphertext blob is unreferenced. Nothing to model.
- **Q8. Size limits.** Mostly settled by segmenting: a segment is ≤ 5 MB
  (about 2 MB at the 2.5 Mbps cap), below every PDS per-blob limit seen (5 MB
  to 300 MB), and a video is ≤ 1000 segments. `plainMedia.video` stays at
  100 MB for development. Size constraints cannot change after publishing, so
  confirm them from real encoder output in the media spike.

## 6. Path to stable

1. Buy the domain; decide the final authority (e.g. `app.<domain>` or
   `<tld>.<name>`). Every `app.waffle.temp` NSID gets renamed once.
2. Settle Q1, Q2, Q4, Q5 and Q8; prove [media.md](media.md) in the media
   spike; write `spec/group-keys.md` and replace the `keyRef`/`wrappedKey`
   placeholders.
3. Port the core (`core/waffle`) and both apps to the final shapes; switch the
   apps' OAuth scope to the permission set plus blob scope.
4. Run `goat lex lint`, then `goat lex breaking` against the published versions
   on every later change.
5. Publish: `_lexicon` TXT records for each authority group, then
   `goat lex publish` from the account that owns them.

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

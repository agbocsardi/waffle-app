# Waffle records

A Waffle conversation is an AT Protocol space of type
`app.waffle.temp.conversation`. It is either owned by one account (1:1) or by an
atgrp group (named group). Conversation kinds, roles, titles, permissions, feed
and unread rules are fixed in [conversations.md](conversations.md).

The schemas live in [`lexicons/app/waffle/temp/`](../lexicons/app/waffle/temp/);
[lexicon.md](lexicon.md) records why they look like this. This file describes
the shape `core/waffle` reads today.

## `app.waffle.temp.video`

One posted video, written by its author into the conversation's space.

| Field | Type | Notes |
| --- | --- | --- |
| `$type` | string | `app.waffle.temp.video`. Anything else is rejected by validation. |
| `createdAt` | RFC 3339 string | Client-declared recording time. Week bucketing is derived from it, never stored. |
| `media` | open union, required | `app.waffle.temp.defs#plainMedia`, `app.waffle.temp.defs#encryptedMedia`, or a type this build does not know. |
| `durationMs` | integer, optional | Cosmetic. Readers treat a malformed value or one outside `(0, 86400000]` as unknown (0) and never reject the record for it. |
| `aspectRatio` | object, optional | `{width, height}`, both positive integers. Dropped silently when malformed. |
| `alt` | string, optional | Accessibility description, `maxLength` 10000 bytes, `maxGraphemes` 1000. Dropped silently when over a limit or not a string. |

### The media union

The union is open, so a record always decodes; the decoded kind and
`Media.Playable()` say whether the video can be played:

- `#plainMedia` — unencrypted media. `video` is a blob with mime `video/mp4` and
  an optional `poster` blob (`image/jpeg` or `image/webp`). Kind `plain`.
- `#encryptedMedia` — end-to-end encrypted media, an init blob plus segment
  blobs ([media.md](media.md)). Kind `encrypted`. It carries:
  - `scheme`: the encryption scheme. Only
    `app.waffle.temp.defs#schemeSegmentedAesGcmV1` is implemented, and the media
    is playable only for it. A record with another scheme still decodes and its
    blobs are still checked against the lexicon, but this build cannot play it.
  - `init`: the encrypted init blob.
  - `segments`: 1 to 1000 `{blob, durationMs}` entries in play order, each
    `durationMs` from 1 ms to 60 s. Start times are computed from the durations
    by the core, never stored.
  - `poster`, optional: the encrypted still frame.
  - `keyRef` and `wrappedKey`, placeholders until `spec/group-keys.md`: the
    group key the content key is wrapped under, and the wrap itself.
    `wrappedKey` is an atproto `bytes` value, `{"$bytes": "<standard base64>"}`.

  Every encrypted blob is `application/octet-stream`: init at most 200 kB,
  segment at most 5 MB, poster at most 1.1 MB.
- any other or missing `$type` — kind `unknown`, carrying no blob references.
  New schemes can appear without breaking readers.

### Validation

Records come from other people's repositories, so readers must treat them as
untrusted input. A record is rejected when:

- its `$type` is not `app.waffle.temp.video`, or
- its media is `plain` and the `video` blob is not a valid raw CIDv1, does not
  carry mime `video/mp4`, or has a size outside 1 byte to 100 MB (the lexicon's
  `maxSize`), or
- its media is `encrypted` and the `init` blob is not a valid CID, not
  `application/octet-stream`, or sized outside 1 byte to 200 kB, or `segments`
  is not 1 to 1000 entries, or a segment's `durationMs` is outside 1 ms to 60 s,
  or a segment blob is not a valid CID, not `application/octet-stream`, or sized
  outside 1 byte to 5 MB. These lexicon limits hold whatever the scheme.

The segment durations and blobs are required data, so a bad one rejects the
record. A poster is optional decoration and is dropped instead: a plain poster
that is not a valid CID, not `image/jpeg`/`image/webp`, or sized outside 1 byte
to 1 MB, and an encrypted poster that is not a valid CID, not
`application/octet-stream`, or sized outside 1 byte to 1.1 MB. The placeholder
key fields are also dropped when unusable rather than failing the record: a
`keyRef` over 512 bytes, or a `wrappedKey` that is not a `{"$bytes": "<base64>"}`
object, is not standard base64 (RFC 4648 §4, padded or not), or decodes to more
than 512 bytes. The core writes `$bytes` unpadded: Go atproto tooling reads it
unpadded and fails on padding. An encrypted media's `scheme` must be 1 to 256
bytes, and a `segments` list longer than 1000 is refused while it is read.

Encrypted media of another scheme, and unknown media, are accepted: they are
valid records this build cannot play. `Media.Playable()` is true for plain media
with a valid video blob and for encrypted media of the implemented scheme with a
valid init and segment list, and false otherwise.

The optional cosmetic fields (`durationMs`, `aspectRatio`, `alt`) never fail a
record. Graphemes are counted as runes when checking `alt`, because the Go
standard library has no grapheme segmentation; a value made of combining
sequences can therefore be dropped more readily than the lexicon strictly
requires.

### Private browser preview

The web experiment uses an owner-only member-list space for the signed-in
author's recordings. It reuses the conversation space type and existing
video collection. This is staging for one account, with no peer invitations
or new conversation kind. The browser allocates one TID per staged recording
and retains it for upload retries. Key placeholders are omitted. Only the
origin's local library holds the envelope needed to read the upload.

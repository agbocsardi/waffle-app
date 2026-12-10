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

The union is open, so a record always decodes; the decoded kind says whether the
video is playable:

- `#plainMedia` — unencrypted media. `video` is a blob with mime `video/mp4` and
  an optional `poster` blob (`image/jpeg` or `image/webp`). Kind `plain`.
- `#encryptedMedia` — end-to-end encrypted media, an init blob plus segment
  blobs ([media.md](media.md)). Recognised by its `$type`; the core does not
  decode its fields yet. Kind `encrypted`, carrying no blob references.
- any other or missing `$type` — kind `unknown`, carrying no blob references.
  New schemes can appear without breaking readers.

### Validation

Records come from other people's repositories, so readers must treat them as
untrusted input. A record is rejected when:

- its `$type` is not `app.waffle.temp.video`, or
- its media is `plain` and the `video` blob is not a valid raw CIDv1, does not
  carry mime `video/mp4`, or has a size outside 1 byte to 100 MB (the lexicon's
  `maxSize`).

Encrypted and unknown media are accepted, since they are valid records this
build simply cannot play. A `plainMedia` poster that is not a valid CID, not
`image/jpeg`/`image/webp`, or sized outside 1 byte to 1 MB is dropped rather than failing the record: it is optional decoration.

The optional cosmetic fields (`durationMs`, `aspectRatio`, `alt`) never fail a
record. Graphemes are counted as runes when checking `alt`, because the Go
standard library has no grapheme segmentation; a value made of combining
sequences can therefore be dropped more readily than the lexicon strictly
requires.

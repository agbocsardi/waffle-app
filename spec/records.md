# Waffle records

> Superseded by the draft lexicons in `lexicons/` and [lexicon.md](lexicon.md). This
> file describes the shape the current core still reads (`app.waffle.video`).

A Waffle conversation is an AT Protocol space of type `app.waffle.conversation`.
It is either owned by one account (1:1) or by an atgrp group (named group).
Conversation kinds, roles, titles, permissions, feed and unread rules are fixed
in [conversations.md](conversations.md).

## `app.waffle.video`

One posted video, written by its author into the conversation's space.

| Field | Type | Notes |
| --- | --- | --- |
| `$type` | string | `app.waffle.video` |
| `createdAt` | RFC 3339 string | |
| `video` | blob | `video/mp4`, H.264 ≤ 1280×720, ≤ 30 fps, AAC audio |
| `poster` | blob, optional | `image/jpeg` (or `image/webp`) frame |
| `durationMs` | integer, optional | Cosmetic. Readers treat a malformed value or one outside `(0, 86400000]` as unknown (0) and never reject the record for it. |

Records come from other people's repositories, so readers must treat them as
untrusted input.

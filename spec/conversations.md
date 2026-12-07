# Waffle conversations

A Waffle conversation is an AT Protocol space of type `app.waffle.conversation`
(see [records.md](records.md)). This spec fixes the rules both apps share,
implemented once in `core/waffle` (`conversations.go`, `feed.go`,
`grouphandle.go`). Apps must call the core instead of reimplementing them.

## Kinds and roles

| Kind | Meaning |
| --- | --- |
| `group` | Named group conversation, run by an atgrp group host. |
| `direct` | 1:1 between two accounts. |

| Role | Meaning |
| --- | --- |
| `owner` | Created the conversation and runs it. |
| `member` | Joined the conversation. |
| `invited` | Pending invitation; not a member yet. |

A 1:1 has exactly one owner and one peer; the peer is `invited` until they
accept, then `member`, and `invited` again if they left, declined or were
withdrawn (starting the 1:1 again re-issues the invitation).

## 1:1 identity

A pair of DIDs has one order-independent key, `DirectPairKey(a, b)`: the two
DIDs sorted lexicographically and joined by a single space, e.g.
`did:plc:alice did:plc:bob`. The web prototype stored exactly this format, so
the keys of existing conversations stay valid. One 1:1 exists per pair,
whichever side started it.

## Titles

- Creating a group trims the requested title, falls back to `New Conversation`
  when it is blank, and truncates it to 100 runes.
- Renaming trims the requested title and rejects it when blank or longer than
  100 runes; the old title stays.
- A 1:1 has no title. It is displayed as the peer's handle; an untitled group is
  displayed as `Untitled group`.

## Permissions

The caller's role decides; a non-member holds no role and may do nothing.

| Action | Rule | Otherwise |
| --- | --- | --- |
| Rename | group and owner | rejected: a 1:1 has no title |
| Invite | group and owner | rejected: a 1:1 has no admin |
| Withdraw an invitation | owner (group or 1:1) | rejected |
| Remove another member | group and owner | rejected: a 1:1 owner cannot drop the peer |
| Leave (remove self) | member (group or 1:1) | rejected: the owner cannot leave |

A pending invitation is cancelled by withdrawing it, not by removing a member:
the invitee is not a member yet.

## Feed order

A conversation feed merges published `app.waffle.video` records with uploads
that are still being published:

- A published record is authoritative. An upload is dropped when a published
  record of the same author and record key exists, since the upload publishes
  under that key.
- Entries are ordered newest first by created time; equal times are ordered by
  ID descending. A record keeps the place of an upload identical in both.

## Unread count

A video counts as unread for a viewer when all hold:

- its author is not the viewer,
- its author is still a member of the conversation,
- the viewer never opened the conversation, or the video was created after the
  viewer's last-seen time. Times compare at one-second resolution, as the web
  prototype did, so a video in the same second as last-seen is not unread.

## Group handles

A group created for a conversation gets a handle of the form
`wf` + 10 lowercase base32 characters (`a`–`z`, `2`–`7`) + the group host's
domain, e.g. `wfabc234567.groups.example`. The random part comes from the
system's cryptographic random source; modulo bias is ruled out because 32
divides 256.

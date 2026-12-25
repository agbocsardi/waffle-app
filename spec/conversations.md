# Waffle conversations

A Waffle conversation is an AT Protocol space of type `app.sippy.temp.conversation`
(see [records.md](records.md)). This spec fixes the rules both apps share,
implemented once in `core/waffle` (`conversations.go`, `days.go`, `feed.go`,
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
withdrawn. Only the owner starting the 1:1 again re-issues the invitation; the
peer starting it is refused until the owner invites them back. When a peer
leaves a 1:1, the peer's personal bookmark is archived as a durable
non-visible tombstone rather than deleted, so the pair keeps one identity
across cache clears and peer-initiated `StartDirect` remains refused until the
owner re-invites.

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
- A 1:1 has no title. It is displayed as the peer's display name, trimmed, or
  their bare handle when the display name is blank; an untitled group, or a
  1:1 whose peer is unknown, is displayed as `Untitled group`.
  Decorations such as an `@` prefix are per-platform presentation, not part of
  the name.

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

A conversation feed merges published `app.sippy.temp.video` records with uploads
that are still being published:

- Only entries by current members are shown. Videos and uploads of someone who
  left or was removed disappear from the feed.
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
  viewer's last-seen time. Times compare as UTC instants at one-second
  resolution, so a video in the same second as last-seen is not unread. (The web
  prototype compared the first 19 characters of stored UTC strings; comparing
  instants gives the same result for UTC and stays correct for other offsets.)

## Waffle days

A conversation is due on one or more weekdays. The day rules live in
`core/waffle/days.go` and are pure: the caller passes the clock and the viewer's
time zone, and nothing reads storage, the network or the system clock. Whose
zone decides a day is provisional (the viewer's, per
[core-api.md](core-api.md)); the rules themselves do not depend on that choice.

- A conversation with no days is due on `DefaultDays`, Wednesday.
- A conversation is **due today** when today's weekday in the viewer's zone is
  one of its days. Duplicated weekdays are ignored, and a weekday value outside
  Sunday to Saturday is ignored; a schedule left with no usable weekday falls
  back to `DefaultDays`.
- A **round** runs from one due day's local midnight to the next due day's
  local midnight. The **current round** starts at the local midnight of the most
  recent due day on or before today. Midnight is a wall-clock time in the
  viewer's zone, so a round that spans a daylight-saving change is 23 or 25
  hours long rather than always 24.
- **Rounds** buckets a conversation's videos by the round they fall in, newest
  round first, and videos newest first with equal times ordered by ID
  descending. Only current members' videos count, and only videos of that
  conversation. A round with no videos is omitted unless it is the current one,
  which is always present so the app can show an empty round.
- A video created after the caller's `now` is treated as created at `now`: its
  created time is client-declared and therefore untrusted.
- **New** is the unseen videos by other current members in their conversation's
  current round, newest first across all conversations.
- **Your turn** is the conversations due today with no video from the viewer in
  the current round, in input order. It reports how many members sent in the
  round (`SentCount`, distinct authors) out of all members including the viewer
  (`Total`), and for a 1:1 whether the peer sent (`PeerSent`), which is always
  false for a group.
- **Next due** is reported only when New and Your turn are both empty: the first
  day one to seven days after today, at local midnight, on which at least one
  conversation is due, with those conversations in input order. It is absent
  when nothing is due in that window.

A conversation leaves your turn once the viewer has a video in the current
round; a peer or group member sending does not remove it.

## Group handles

A group created for a conversation gets a handle of the form
`wf` + 10 lowercase base32 characters (`a`–`z`, `2`–`7`) + the group host's
domain, e.g. `wfabc234567.groups.example`. The random part comes from the
system's cryptographic random source; modulo bias is ruled out because 32
divides 256.

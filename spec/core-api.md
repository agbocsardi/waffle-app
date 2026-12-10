# Waffle core API (draft)

The API `core/mobile` exposes to the apps. Waffle runs no backend: this client
talks to PDSes and the group host directly. Status: **draft**; built in waves.

## Principles

- One client object per signed-in session. It refreshes tokens and keeps a
  local cache in a directory the app passes in.
- The core returns structured data, never display text. The apps format
  ("2 of 5 in", "5:41 pm there", dates).
- All calls block; apps call them off the main thread.
- Times are unix milliseconds; time zones are IANA identifiers.
- gomobile limits: no slices of structs or maps across the boundary, so lists
  are `XList{Len(), Get(i)}` wrappers.

## Calls

```go
// lifecycle (wave 2a: cache only; session, sync and listener arrive in 2b)
OpenWaffleClient(cacheDir string) (*WaffleClient, error)
ImportSnapshot(snapshotJSON []byte) error
NewWaffleClient(session *Session, signer DPoPSigner, cacheDir string, l Listener) (*WaffleClient, error) // wave 2b
type Listener interface { SessionChanged(s *Session); DataChanged(scope string) } // wave 2b
(c) Sync() error // wave 2b
(c) Close()

// Today
(c) Today(nowMs int64, tz string) (*TodayView, error)
  TodayView{ New *WaffleList; YourTurn *TurnList; Quiet bool; NextDueMs int64; NextDue *ConversationList; Recent *WaffleList }
  Turn{ Conversation *Conversation; PeerSent bool; SentCount, Total int64 }
(c) NextReminders(nowMs int64, tz string, count int) Int64List // wave 2b

// Friends + conversation
(c) Conversations() *ConversationList
(c) Conversation(id string, nowMs int64, tz string) (*ConversationDetail, error)
(c) Person(did string) *Person

// Player
(c) Unseen(conversationID string, nowMs int64, tz string) (*WaffleList, error)
(c) MarkSeen(ids *StringList) error
(c) MediaInfo(waffleID string) (*MediaInfo, error)        // segment count, start times, durations (media.md)
(c) MediaInit(waffleID string) ([]byte, error)            // decrypted fMP4 init
(c) MediaSegment(waffleID string, index int) ([]byte, error) // decrypted fMP4 segment
(c) Poster(waffleID string) ([]byte, error)

// Send (the app runs the background transfer)
(c) PrepareSend(convID, filePath string, durationMs, w, h int64) (string, error)
(c) UploadRequest(uploadID string) (*HTTPRequest, error) // fresh DPoP, just in time
(c) CompleteUpload(uploadID string, status int, body []byte) error
(c) PendingUploads() UploadList
(c) CancelUpload(uploadID string) error

// People + profile
(c) ResolveHandle(handle string) (*Person, error)
(c) MyProfile() / SaveProfile(name, tz, photoPath) / BlueskyProfile()

// Conversation management (rules in core/waffle)
(c) StartDirect(handle) / CreateGroup(title, days) / Rename / SetDays
(c) Invite / Withdraw / Remove / Leave
(c) Invitations() / Accept(id) / Decline(id)
```

## Wave 2a: cache and views

Shipped: `core/store` (the cache) and the read-only views in
`core/mobile/client.go`. No network code; `ImportSnapshot` feeds the cache with
a sample snapshot now and with a sync result in wave 2b.

### Snapshot

`cacheDir/cache.json` holds the snapshot plus the viewer's seen state, written
atomically (temporary file in the same directory, fsync, rename), so it is never
seen half-written:

```json
{
  "snapshot": {
    "version": 1,
    "viewerDid": "did:plc:...",
    "people": [{"did": "", "handle": "", "displayName": "", "timeZone": "", "avatarPath": ""}],
    "conversations": [{"id": "", "kind": "direct", "title": "", "ownerDid": "", "memberDids": [], "days": [3], "since": "2025-01-01T00:00:00Z"}],
    "videos": [{"id": "", "conversationId": "", "authorDid": "", "createdAt": "2025-01-01T00:00:00Z", "durationMs": 0, "aspectWidth": 0, "aspectHeight": 0, "mediaKind": "plain", "videoCid": "", "posterCid": "", "localPath": ""}]
  },
  "seen": ["<video id>"]
}
```

`days` are weekday numbers (bit meaning as in Go: 0 Sunday), `since` and
`createdAt` are RFC 3339, and `memberDids` includes the viewer. `seen` is the
only part the core writes itself; it is local-only (see the provisional answers).

### The cache is disposable

Nothing in it is the source of truth. A missing file, a corrupt file, or a
`version` this build does not read opens as an empty cache and is replaced by
the next write; `OpenWaffleClient` fails only when the directory cannot be
created. `Replace` keeps the seen state across a snapshot, rejects a snapshot
from a newer format, and drops what the views cannot use: a person, conversation
or video with no ID, a duplicate ID (the first entry wins), and a video whose
conversation is not in the snapshot. A seen ID is kept even when its video is
gone, since a later snapshot may bring it back. Writes are concurrency-safe.

### Views

Times cross as unix milliseconds, zones as IANA identifiers (an identifier Go
cannot load is an error). The day state comes from the core rules
(`waffle.Today`, `waffle.Rounds`, `waffle.CurrentRoundStart`); the views map it
to flat gomobile structs and add nothing.

| Type | Fields |
| --- | --- |
| `Waffle` | ID, ConversationID, AuthorDID, CreatedAtMs, DurationMs, AspectWidth, AspectHeight, MediaKind, VideoCID, PosterCID, LocalPath, Seen |
| `Person` | DID, Handle, DisplayName, TimeZone, AvatarPath |
| `Conversation` | ID, Kind, DisplayName, OwnerDID, Members (`*PersonList`, viewer excluded), DaysMask, SinceMs, Latest (`*Waffle`) |
| `Turn` | Conversation, PeerSent, SentCount, Total |
| `Round` | StartMs, Current, Waffles, MyTurnPending |
| `ConversationDetail` | Conversation, Rounds |
| `TodayView` | New, YourTurn, Quiet, NextDueMs, NextDue, Recent |

- `DisplayName` applies the title rules in
  [conversations.md](conversations.md): a 1:1 is the peer's handle, an untitled
  group or a 1:1 with an unknown peer is `Untitled group`.
- `DaysMask` is the effective schedule, bit 0 Sunday through bit 6 Saturday, so
  a conversation with no days shows the core default, Wednesday.
- `Latest` is the conversation's newest waffle by a current member.
- `New` is newest first. `Recent` is the newest eight waffles from others of any
  round, for the quiet day's rewatch row. `Quiet` is true when `New` and
  `YourTurn` are both empty; `NextDueMs` is 0 and `NextDue` empty when nothing is
  due in the coming week.
- `Unseen` is other members' unseen waffles of the current round, oldest first,
  which is play order.
- `MyTurnPending` is set on the current round when the conversation is due today
  and the viewer has not posted in that round.
- A `createdAt` after now is clamped to now by the day rules, and a view fed by
  them reports the clamped time.
- A person's zone is kept verbatim because it comes from their profile; a future view
  that reads one treats an unparseable zone as UTC.
- Lists are `Len()`/`Get(i)` wrappers and are never nil. `StringList` (with
  `NewStringList`/`Add`) is input only.

## Build order

1. Day rules (pure, `core/waffle`) and the `app.waffle.temp.video` record port.
2. Read path on plain media: `Sync`, `Conversations`, `Today`, media reads.
3. Send. 4. Profile. 5. Conversation management. 6. Encryption behind
   the media reads / `PrepareSend`.

## Provisional answers (to decide later)

Used so implementation can start; each is easy to change.

| Question | Provisional |
| --- | --- |
| Whose time zone decides a waffle day | The viewer's |
| Where seen state lives | Local cache only |
| Invite discovery without a server | Deferred to wave 5 |
| New-waffle notifications | Background fetch + `Sync`; reminders are local |
| DPoP proof for long uploads | `UploadRequest` mints one per attempt |
| Profile time zone visibility | Deferred to wave 4 |

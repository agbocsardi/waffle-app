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
// lifecycle
NewWaffleClient(session *Session, signer DPoPSigner, cacheDir string, l Listener) (*WaffleClient, error)
type Listener interface { SessionChanged(s *Session); DataChanged(scope string) }
(c) Sync() error
(c) Close()

// Today
(c) Today(nowMs int64, tz string) (*TodayView, error)
  TodayView{ New WaffleList; YourTurn TurnList; Quiet *QuietDay; LastWeek WaffleList }
  Turn{ Conversation; PeerSent bool; SentCount, Total int; PeerTZ string }
  QuietDay{ NextDueDay int64; Due ConversationList }
(c) NextReminders(nowMs int64, tz string, count int) Int64List

// Friends + conversation
(c) Conversations() (ConversationList, error)
(c) Conversation(id string, nowMs int64, tz string) (*ConversationDetail, error)

// Player
(c) Unseen(conversationID string) WaffleList
(c) MarkSeen(waffleIDs StringList) error
(c) OpenMedia(waffleID string) (*MediaSource, error) // Size, ContentType, ReadAt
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

## Build order

1. Day rules (pure, `core/waffle`) and the `app.waffle.temp.video` record port.
2. Read path on plain media: `Sync`, `Conversations`, `Today`, `OpenMedia`.
3. Send. 4. Profile. 5. Conversation management. 6. Encryption behind
   `OpenMedia` / `PrepareSend`.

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

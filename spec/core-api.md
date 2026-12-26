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
// lifecycle & session coordination
OpenWaffleClient(cacheDir string) (*WaffleClient, error) // wave 2a: cache only
ImportSnapshot(snapshotJSON []byte) error
LoadSample(viewerDID, viewerHandle string, nowMs int64, tz string) error // wave 3a: demo data, temporary
NewSessionCoordinator(session *Session, signer DPoPSigner, l Listener) (*SessionCoordinator, error)
  (sc) Session() *Session / Generation() int64 / RefreshIfNeeded() (*Session, error) / Close()
  (sc) UpdateSession(expectedRefreshToken string, next *Session) (bool, error)
NewWaffleClient(session *Session, signer DPoPSigner, cacheDir string, l Listener) (*WaffleClient, error) // wave 2b
NewWaffleClientWithCoordinator(coord *SessionCoordinator, cacheDir string, l Listener) (*WaffleClient, error)
type Listener interface { SessionChanged(s *Session); DataChanged(scope string) } // wave 2b
(c) UpdateSession(expectedRefreshToken string, next *Session) (bool, error)
(c) SetGroupHost(hostURL string) error
(c) Sync() error // wave 2b: personal space + bookmarked conversations (serialized with cache commit)
(c) AttachKeyring(kr *Keyring) // wave 2b: viewer PQ keys for publish
(c) PublishDeclaration() error / PublishMemberKey(conversationID string) error
(c) PublishKeyBackup(backupJSON []byte) error / FetchKeyBackup() ([]byte, error)
(c) Close()

// Today
(c) Today(nowMs int64, tz string) (*TodayView, error)
  TodayView{ New *WaffleList; YourTurn *TurnList; Quiet bool; NextDueMs int64; NextDue *ConversationList; Recent *WaffleList }
  Turn{ Conversation *Conversation; PeerSent bool; SentCount, Total int64 }
(c) NextReminders(nowMs int64, tz string, count int) (*Int64List, error) // wave 2b

// Friends + conversation
(c) Conversations() *ConversationList
(c) Conversation(id string, nowMs int64, tz string) (*ConversationDetail, error)
(c) Person(did string) *Person

// Player
(c) Waffle(id string) *Waffle                            // nil when unknown
(c) Waffles(ids *StringList) *WaffleList                 // in the order given
(c) Unseen(conversationID string, nowMs int64, tz string) (*WaffleList, error)
(c) MarkSeen(ids *StringList) error
(c) MarkSeenAndSync(ids *StringList) error // local first, then push readState
(c) PushReadState(conversationID string) error
(c) Poster(waffleID string) ([]byte, error)

// Player media: local spike and network-backed remote playback
OpenEncryptedMedia(recordJSON []byte, blobDir string, key []byte) (*MediaSource, error)
(c) OpenRemoteMedia(waffleID string) (*MediaSource, error)
  (m) SegmentCount() int              // segments in play order
  (m) SegmentDurationMs(i int) int64  // from the record
  (m) SegmentStartMs(i int) int64     // sum of the durations before i (media.md)
  (m) DurationMs() int64
  (m) SegmentAt(positionMs int64) int // the segment covering a position
  (m) CodecInit() ([]byte, error)     // decrypted fMP4 init
  (m) Segment(i int) ([]byte, error)  // decrypted fMP4 segment
DemoMediaKey() []byte                 // TEMPORARY: the committed demo fixture's public key

// Send (the app runs the background transfer)
(c) AddLocalWaffle(conversationID, localPath string, createdAtMs, durationMs, aspectWidth, aspectHeight int64) (*Waffle, error) // wave 3a: cache only, until PrepareSend
(c) PrepareSend(convID, filePath string, durationMs, w, h int64) (string, error)
(c) UploadRequest(uploadID string) (*HTTPRequest, error) // fresh DPoP, just in time
(c) CompleteUpload(uploadID string, status int, body []byte) error
(c) PendingUploads() UploadList
(c) CancelUpload(uploadID string) error

// People + profile
(c) ResolveHandle(handle string) (*Person, error)
(c) MyProfile() / SaveProfile(name, tz, photoPath) / BlueskyProfile()

// Conversation management (rules in core/waffle)
(c) StartDirect(handleOrDID string) (*Conversation, error)
(c) CreateGroup(title string, daysMask int) (string, error)
(c) Accept(conversationID string) (*Conversation, error) // verifies space credential + bookmarks
(c) AcceptWithHints(conversationID string, memberDIDs *StringList) (*Conversation, error)
(c) Rename(conversationID, title string) error           // group owner only
(c) SetDays(conversationID string, daysMask int) error
(c) Invite(conversationID, handleOrDID string) error     // group owner only
(c) Remove(conversationID, handleOrDID string) error     // group owner only
(c) Withdraw(conversationID, handleOrDID string) error   // group or 1:1 owner
(c) Leave(conversationID string) error                   // non-owner member only
IsPermissionDenied(err error) bool
IsGroupHostRequired(err error) bool
// Protocol-blocked in serverless ATProto Spaces (no inbound invite inbox):
// (c) Invitations() / Decline(id) — deferred until upstream discovery exists
(c) PublishEncryptedMedia(conversationID, stagingDir string, aspectW, aspectH int64, metadataJSON []byte) (*Waffle, error) // wave 2b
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
    "people": [{"did": "", "handle": "", "displayName": "", "timeZone": "", "avatarPath": "", "avatarCid": "", "avatarUrl": ""}],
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
| `Person` | DID, Handle, DisplayName, TimeZone, AvatarPath, AvatarCID, AvatarURL |
| `Conversation` | ID, Kind, DisplayName, OwnerDID, Members (`*PersonList`, viewer excluded), DaysMask, SinceMs, Latest (`*Waffle`) |
| `Turn` | Conversation, PeerSent, SentCount, Total |
| `Round` | StartMs, Current, Waffles, MyTurnPending |
| `ConversationDetail` | Conversation, Rounds |
| `TodayView` | New, YourTurn, Quiet, NextDueMs, NextDue, Recent |

- `DisplayName` applies the title rules in
  [conversations.md](conversations.md): a 1:1 is the peer's display name (their
  handle when blank), an untitled group or a 1:1 with an unknown peer is
  `Untitled group`. Apps show it as given.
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

## Wave 2b: network sync and conversation management

Shipped: `NewWaffleClient`, `Listener`, `Sync`, the conversation-management
subset above, `AttachKeyring`, `Close` and `PublishEncryptedMedia` over the
AT Proto spaces endpoints (`core/waffle/sync.go`, `core/mobile/sync.go`).
`OpenWaffleClient`, `ImportSnapshot`, `LoadSample` and `AddLocalWaffle` keep
working unchanged.

### Session and listener

`NewWaffleClient` validates the session and DPoP signer, opens the cache, and
wires the SSRF-guarded transport, identity resolver, OAuth client, spaces
client and a per-session space request signer. Callbacks on `Listener` report
session token rotation (`SessionChanged` with the new `*Session`) and cache
updates (`DataChanged`, `"all"` after sync, the conversation space URI after
publish). Listener comparison is safe for uncomparable concrete types
(structs with func/slice fields); equal pointers are deduplicated.

`Sync` (and the other network calls) refresh the OAuth token when it is
expired or within 60 seconds of expiry, serialized behind one mutex. If a
signed-in request surfaces `spaces.ErrUnauthorized` (for example a `401
invalid_token`), the client performs exactly one forced refresh through the
coordinator and retries once. A second 401 maps to
`oauth.ErrReauthRequired`, and `IsReauthRequired(err)` recognizes both
`oauth.ErrReauthRequired` and `spaces.ErrUnauthorized`; the app drops the
stored session and signs in again. A definitively rejected refresh surfaces
the same reauth state; transient refresh failures stay retryable. Calling
`Close` is safe on clients opened either way and may be repeated.

### Personal-space-backed sync

Remote state lives in the viewer's personal space
`at://<viewerDID>/space/app.sippy.temp.personal/self`:

- `app.sippy.temp.bookmark` (`rkey: tid`): listed under the viewer's repo;
  archived bookmarks are skipped. Each non-archived bookmark names a
  conversation space `at://<ownerDID>/space/app.sippy.temp.conversation/<tid>`.
  Invalid bookmark records are dropped.
- `app.sippy.temp.readState` (`rkey` matching a bookmark): orphaned cursors
  are ignored. A valid `lastSeenAt` marks every video of that conversation
  created at or before that instant as locally seen during sync.

A missing or not-yet-created personal space is handled gracefully as an empty
account (sync still succeeds with no bookmarks). For each bookmarked
conversation the engine obtains a space credential, discovers members from
`com.atproto.simplespace.listMembers` when the viewer owns the space, otherwise
from the owner, viewer, previously cached member DIDs and known hints, and
reads every member's `settings`, `memberKey` and `video` records in that
space. Settings resolve with `waffle.ResolveSettings` (newest `updatedAt`, DID
tie-break); days convert to `time.Weekday`. Member keys are validated (and
used by publish). Every video record is decoded and validated from untrusted
bytes; malformed records, bad timestamps, invalid media or unknown collections
are dropped without failing the sync. Missing/forbidden spaces or member
listings are skipped rather than aborting the whole sync.

The resulting snapshot replaces the local cache snapshot after merging the
remotely seen video IDs (existing seen state is retained), and
`Listener.DataChanged("all")` fires. Conversation IDs are their space URIs;
video IDs are stable per space/author/record key. Every person in the snapshot
is hydrated best-effort from their public `app.sippy.temp.profile` record
(`displayName`, `timeZone`, avatar CID); only when that record is missing does
sync fall back to the public Bluesky profile (`handle`, sanitized display name,
avatar URL). A profile fetch or validation failure leaves that person's
profile fields blank and never fails sync. Local-only recordings are replaced
by the remote snapshot on sync.

### Conversation management

All conversation lifecycle mutations refresh the OAuth session when near expiry
(firing `Listener.SessionChanged`), enforce the shared authorization rules in
`core/waffle/conversations.go` (surfacing violations through
`IsPermissionDenied`), update the local cache atomically so read views reflect
the change immediately, and fire `Listener.DataChanged` (the conversation space
URI, or `"all"` after `Leave`).

All lifecycle APIs use the canonical `at://<owner>/space/<type>/<key>`
space URI before record writes, AADs, authorization, and cache updates, and
canonicalize a space URI returned by `CreateSpace` before validating it.

- `CreateGroup(title, daysMask)` creates a conversation space
  (`app.sippy.temp.conversation`), writes the initial shared `settings` record
  (`title` via `waffle.CreateTitle`, `days` from the weekday mask, bit 0
  Sunday), ensures the viewer's personal space exists, writes its `bookmark`
  under the space key, and upserts the group in the local cache. A retry after
  a local cache write failure reconciles the durable personal-space bookmark
  and matching settings (not already cached) before creating, so it returns
  the same group instead of creating a duplicate remote space.
- `StartDirect(handleOrDID)` resolves a handle when needed, rejects self-DMs,
  and enforces one 1:1 per DID pair (`waffle.DirectPairKey`). If the viewer
  already owns a cached 1:1 with the peer, it re-issues space access via
  `putMember` and returns that conversation; if the peer owns it, access is
  verified with `GetSpaceCredential` and refused with `IsPermissionDenied` when
  withdrawn. A peer-owned archived 1:1 tombstone (from the peer leaving) also
  refuses with `IsPermissionDenied` until the owner re-invites. Otherwise it
  creates a 1:1 space with an empty title, grants the peer read/write access,
  writes the personal bookmark, and returns `*Conversation`.
- `Accept(conversationID)` accepts an out-of-band conversation space URI by
  first verifying real space access via `GetSpaceCredential` (never faking
  acceptance when forbidden or missing, and rejecting self-accept by the owner),
  reads resolved settings/members, writes or unarchives the personal-space
  bookmark idempotently, updates the local cache, and returns `*Conversation`.
  A bookmark listing failure fails closed without writing or changing prefs.
  A 1:1 always returns and caches an empty title even if a peer wrote hostile
  settings.
- `Rename(conversationID, title)` enforces `waffle.CanRename` (group owner
  only; 1:1s have no title), validates through `waffle.RenameTitle`, preserves
  resolved days, and updates the cached title.
- `SetDays(conversationID, daysMask)` changes only the schedule, preserving the
  title; any member may write their own `settings` (`rkey: self`) using
  latest-wins semantics.
- `Invite(conversationID, handleOrDID)` enforces `waffle.CanInvite` (group
  owner only; 1:1s cannot add members), resolves a handle when needed, calls
  `com.atproto.simplespace.putMember` with read and write access, and adds the
  member to the local cache.
- `Remove(conversationID, handleOrDID)` enforces `waffle.CanRemoveOthers`
  (group owner only; never self; a 1:1 owner cannot remove the peer), calls
  `com.atproto.simplespace.removeMember`, and removes the member from the local
  cache. If a previous attempt removed the member remotely but failed to update
  the cache, retrying reconciles the cached member instead of failing not-found.
- `Withdraw(conversationID, handleOrDID)` enforces `waffle.CanWithdrawInvite`
  (owner of a group or 1:1; never self), calls
  `com.atproto.simplespace.removeMember`, and removes the invitee from the local
  cache. Because `simplespace` `listMembers` does not distinguish pending vs
  bookmarked members (bookmarks live in each user's private personal space),
  withdrawing revokes the target DID's space access on the owner's PDS. Its
  retry also reconciles a stale local cache after a remote success.
- `Leave(conversationID)` enforces `waffle.CanLeave` (non-owner member only;
  owners cannot leave), deletes the viewer's personal-space `readState`
  sidecar, and removes the conversation from the local cache. For a peer in a
  peer-owned 1:1, the personal `bookmark` is archived as a durable non-visible
  tombstone (not deleted) so the one-conversation-per-pair identity survives;
  for all other leaves the bookmark is deleted. Caller-supplied bookmark keys
  are ignored in favor of the bookmark matched by canonical space. An atgrp
  Leave retry after a local cache write failure reconciles the stale cache
  entry only after confirming the viewer has no active role left (empty role
  list, or a 403/404/501 group lookup on the matching configured group host);
  an owner, admin, or member role preserves the local conversation. When no
  group host is configured or the owner DID resolves to another host, no
  `org.atgrp` call is made.
  (`simplespace` `removeMember` is owner-only, so leaving removes the
  conversation from the viewer's account across their devices.)
- Atgrp group-owned conversations only probe an explicitly configured group
  host (`SetGroupHost`), and only when the owner DID resolves to that host.
  When no group host is configured, or when the owner DID resolves to a
  different host (such as a plain user PDS), the client uses user-owned
  simplespace rules with zero `org.atgrp` calls. On a genuine group lookup
  against the matching configured group host, only HTTP `404` and `501` are
  treated as non-group (falling back to user-owned simplespace rules); auth
  failures (`400 InvalidToken`, `401`), forbidden responses (`403`, wrapped in
  `ErrPermissionDenied`), upstream `5xx` responses, and DID-resolution failures
  fail closed and propagate (`ErrGroupHostRequired` / `IsGroupHostRequired`
  wrapping the underlying error) rather than downgrading into "not a group".
  Atgrp authority resolution and `Accept` fail closed on credential or settings
  read errors instead of faking access. `Sync` skips one forbidden group
  authority rather than aborting other bookmarks. For user-owned simplespace
  groups, non-owner membership discovery remains limited to known/cached
  member DIDs and supplied hints because `listMembers` is owner-only; atgrp
  member lists are authoritative through the group host.
- `ActiveMemberKeys` fails closed on declaration fetch/validation errors
  (only an explicit not-found or a valid record with no usable key skips a
  member) and uses the authoritative group member list rather than partial
  hints when an explicitly configured atgrp group host matches the owner DID's
  resolved host.

**Protocol-blocked operations:** Serverless ATProto Spaces (`simplespace`) has
no inbound invitation inbox or "spaces shared with me" discovery endpoint, and
non-owners cannot revoke their own entry on an owner's PDS. `Invitations()` and
`Decline(id)` are therefore blocked upstream and intentionally not stubbed;
invitations are shared out-of-band (space URI / native share sheet) and
accepted via `Accept(conversationID)`. Additionally, `atgrp` currently exposes
no `deleteGroup` endpoint, so if `CreateSpace` fails after
`org.atgrp.internal.createGroup` succeeds, the newly created group cannot be
deleted automatically (subsequent failures after `CreateSpace` clean up the
space via `DeleteSpace`).

### Encrypted publish

`PublishEncryptedMedia` reads `init.mp4`, `durations.json` (`[]int64`), and
`seg-0.m4s`..`seg-(n-1).m4s` from `stagingDir`. Optional `metadataJSON` is
sealed as the kind-4 metadata blob. The core seals every blob under a fresh
per-video CEK with `waffle.NewSealer`, wraps the CEK for active `memberKey`
recipients of the conversation plus the attached viewer keyring (active key),
and attaches the recipient envelope to the record. It uploads the init, every
segment, metadata and envelope with receipts verified byte-for-byte against
the record's blob refs, then creates the `app.sippy.temp.video` record under a
fresh TID. The local cache gains the video (`MediaKind` `encrypted`, stable
video ID, duration/aspect from the record) and `Listener.DataChanged` fires
with the conversation URI. Publishing fails if no recipient key is available
or any blob receipt differs.

## Wave 3a: demo data and local waffles

The three calls the apps need to drop their in-app `SampleStore` for the core
client. Still no network code: a waffle recorded on this device is a cache entry
until `PrepareSend` (wave 2b) publishes it.

```go
(c) LoadSample(viewerDID, viewerHandle string, nowMs int64, tz string) error  // TEMPORARY demo data
(c) Waffle(id string) *Waffle                          // nil when unknown
(c) Waffles(ids *StringList) *WaffleList               // in the order given, unknown IDs skipped
(c) AddLocalWaffle(conversationID, localPath string, createdAtMs, durationMs, aspectWidth, aspectHeight int64) (*Waffle, error)
```

- `LoadSample` replaces the cache with the demo data in
  [ui-build.md](../design/ui-build.md) ("Sample data"): the viewer (display name
  "Robin", zone `tz`), four conversations with their members and days, today's
  waffles with their seen flags, and three earlier rounds where everyone sent.
  Days come from `nowMs` in `tz`, so the demo always opens on a due day. Seen
  flags go through the cache's seen state, and waffle IDs are deterministic
  (`demo:<conversation>:<n>`), so seen state survives the re-seed on every
  launch. TEMPORARY: dev and demo data, deleted when sync lands.
- `Waffle`/`Waffles` answer the player: one waffle by ID, or a playlist in the
  order given. `Seen` is filled as in the other views.
- `AddLocalWaffle` stores the waffle the viewer just recorded on this device.
  Its author is the viewer, its media kind is `local`, its ID is fresh
  (`local:` + random), and `localPath` is the app's copy of the file. It fails
  on an unknown conversation, a viewer who is not a member, an empty
  `localPath`, and a `createdAtMs` of zero or less. A `durationMs` or aspect
  ratio outside the ranges records keep is stored as 0, since both are
  cosmetic. The views read it like any other waffle of the viewer's, so the
  conversation leaves Your turn at once.

`local` is a cache media kind, not a record one: such a waffle has no record,
no CID and no blob yet, so only the cache entry and the app's file hold it. The
media kind a view returns is therefore one of `plain`, `encrypted`, `unknown`
(a record's union) or `local`.

The demo's waffles have a `LocalPath` of `demo:<clip>.mp4` (`demo:anna.mp4`,
`demo:leo.mp4`, `demo:mia.mp4`, `demo:mum.mp4`), which each app resolves to a
clip in its own bundle (`fixtures/videos/demo`). Only demo data uses that
prefix: a `local` waffle added for a recording carries a plain file path.

## Wave 2b remote media, reminders and read state

`NextReminders(nowMs, tz, count)` returns up to `count` (clamped to `[0, 64]`)
upcoming local-day start instants (midnight in `tz`) on which at least one
cached conversation is due, as unix milliseconds in an `Int64List`. A day's own
midnight is not strictly after `nowMs` and is skipped, so reminders are always
in the future. Empty or invalid schedules fall back to the default Wednesday;
DST transitions use the location's own midnight.

`OpenRemoteMedia(waffleID)` requires a signed-in client with an attached
`Keyring`. It parses the stable video ID into space/author/rkey, fetches and
validates the `app.sippy.temp.video` record, requires playable encrypted media
with a recipient key envelope, fetches and verifies the envelope blob (using
the local blob cache first), unwraps the per-video CEK, and returns the same
`MediaSource` player view. Missing init/segment/metadata blobs are fetched on
demand from the author's PDS through the signed-in session (refreshing OAuth
tokens and firing `Listener.SessionChanged` when needed), verified against the
record's size and CID, and written atomically to `cacheDir/blobs/<cid>`
(best-effort for on-demand media blobs so a full disk still serves verified
bytes). Unverified bytes are never cached. Repeated reads hit the disk cache with
no extra blob requests.

`PushReadState(conversationID)` computes the latest `CreatedAt` among locally
seen videos of that conversation (if any) and writes the viewer's
`app.sippy.temp.readState` sidecar in their personal space. The remote
read-modify-write is serialized per cursor in-process and fails closed on
malformed existing readState; a valid newer remote cursor is never regressed.
`MarkSeenAndSync` marks the given IDs seen locally first, then best-effort
pushes readState for each affected conversation when signed in: local state
always succeeds offline, a local write error is returned directly, and a
remote push failure is returned after the local write has succeeded.

### Resumable background uploads (`core/uploads` + `mobile.UploadManager`)

Native background transfer engines (iOS `URLSessionUploadTask` from file,
Android `WorkManager`) drive `mobile.UploadManager` so large encrypted check-ins
survive app suspension and process restarts without holding a whole clip in RAM:

```go
NewUploadManager(session *Session, signer DPoPSigner, cacheDir string, listener Listener) (*UploadManager, error)
NewUploadManagerWithCoordinator(coord *SessionCoordinator, cacheDir string, listener Listener) (*UploadManager, error)
(m) UpdateSession(expectedRefreshToken string, next *Session) (bool, error)
(m) SetGroupHost(hostURL string) error
(m) AttachKeyring(kr *Keyring)
(m) PrepareSend(conversationID, stagingDir string, aspectW, aspectH int64, metadataJSON []byte) (string, error)
(m) UploadRequest(uploadID string) (*HTTPRequest, error)
(m) CompleteUpload(uploadID string, status int, body []byte, dpopNonce string) (bool, error)
(m) CompleteUploadStep(uploadID string, stepIndex int, status int, body []byte, dpopNonce string) (bool, error)
(m) RetryUpload(uploadID string) error
(m) PendingUploads() *UploadList
(m) CancelUpload(uploadID string) error
(m) Close()
IsUploadRetryable(err error) bool
```

- `PrepareSend` fetches active conversation member keys, streams one staged
  segment at a time (`init.mp4`, `seg-<i>.m4s`, rejecting symlinks and oversized
  files), seals each blob + optional encrypted `metadata` + PQ key envelope
  atomically into `cacheDir/uploads/<jobID>/<cid>`, and persists `queue.json`
  atomically.
- `UploadRequest(uploadID)` refreshes OAuth tokens if near expiry (firing
  `Listener.SessionChanged` outside locks) and mints a fresh just-in-time DPoP
  proof for the next incomplete step: file-backed `BodyPath` for
  `com.atproto.repo.uploadBlob` steps, then JSON `BodyBytes` for
  `com.atproto.space.createRecord`.
- `CompleteUploadStep` (preferred over `CompleteUpload`) takes
  `HTTPRequest.StepIndex`, ignores duplicate completions for already-completed
  steps idempotently, rejects out-of-order steps without mutating state,
  validates exact blob receipts AND non-empty `uri`/`cid` record receipts,
  caches any returned `DPoP-Nonce` header on the PDS origin, treats
  `status <= 0` / `400 use_dpop_nonce` (or an otherwise-empty 401 with a fresh
  `DPoP-Nonce` header) / `408` / `429` / `5xx` as retryable without advancing,
  persists permanent 4xx / bad-receipt failures as `failed` with `LastError`,
  and deletes staged blobs once the record step completes (or on
  `CancelUpload`). A `401` carrying an explicit auth error such as
  `invalid_token` is not a nonce challenge: the first rejection returns
  `uploads.ErrAuthRefreshRequired` and persists one bounded retry, the next
  `UploadRequest` claims and performs one forced OAuth refresh (persisted across
  restart). Duplicate stale 401s delivered before the refresh is claimed stay
  refresh-required; a rejection received after the refresh was issued marks the
  job `failed` with `uploads.ErrAuthRejected`, which the mobile facade wraps as
  `oauth.ErrReauthRequired`. `IsUploadRetryable` includes the refresh-required
  error, not the final rejection.
- `RetryUpload(uploadID)` clears permanent failure and the bounded auth-retry
  state on a `failed` job after verifying remaining staged blobs exist on disk,
  restoring it to `pending` / `uploading` / `publishing` for the next run.
- `core/uploads.Queue` reloads `queue.json` under an advisory directory lock
  (`.queue.lock`) before every read/mutation so multiple instances over the
  same directory stay coherent.
- `ProfileClient.SaveProfileWithCoordinator(coord, displayName, timeZone, avatarBytes, avatarMime, removeAvatar)`
  refreshes tokens via `coord`, shares its DPoP prover/nonces, preserves the
  existing published avatar when `avatarBytes` is empty and `removeAvatar` is
  false, and clears it only when `removeAvatar` is true.

## Media spike: the player's read path

The player's media calls for the [media.md](media.md) playback spike. They are
**(spike)**: they read the blobs from a local directory, which stands in for the
network fetcher, so the call shape will change when fetching lands; the
decryption, the CID check and the timeline are the final rules.

`OpenEncryptedMedia` decodes a record and validates it before reading anything,
then requires the media to be encrypted and playable by this build. It returns
a `MediaSource` that computes the timeline the way the record describes it
(`SegmentStartMs` is the sum of the durations before a segment, never a stored
value) and decrypts one blob on demand:

- `blobDir` holds one file per blob, named by its raw CID. Each file must be
  exactly the record's declared size (itself bounded by the lexicon; reading
  stops one byte past it) and is hashed before use; bytes of another size or
  that do not hash to the record's CID are rejected, so untrusted local storage
  cannot feed the player something else or exhaust memory.
- `key` is the 32-byte content key, passed in: the record's `keyRef` and
  `wrappedKey` are placeholders until `spec/group-keys.md`.
- `Segment(i)` fails with the segment-index error for an index outside
  `[0, SegmentCount())`, and `SegmentDurationMs`/`SegmentStartMs` answer 0 there
  so a manifest builder needs no bounds checks of its own.
- `SegmentAt(positionMs)` clamps to the first and last segment, which is what a
  seek to either end needs.

`DemoMediaKey` returns the committed demo fixture's key
(`fixtures/media/demo-encrypted`, built by `scripts/make-encrypted-demo`):
public test material for the simulator and emulator, never used for real media.

## Build order

1. Day rules (pure, `core/waffle`) and the `app.sippy.temp.video` record port.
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

## Browser experiment

`core/cmd/wasm` exposes the same Go packages in one dedicated worker. One
command runs at a time. JSON carries metadata and transferable byte arrays
carry individual fragments. `begin/seal/finish` stage a clip, `timeline/open`
read it. `demo` is read-only. `login/complete/logout` own a tab session.
`space/upload/publish` use the signed-in author's private space.
`read/download` get a space credential, check the remote record against the
saved draft and open bounded blobs. A content key stays local to the browser.

For offline storage, `download` with `offline: true` still authenticates the
part but returns the original ciphertext. A player request returns plaintext.
Neither path releases any bytes on a size, CID or authentication failure.

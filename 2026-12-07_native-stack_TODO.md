# Native stack (core + iOS + Android) TODO

## 2026-12-25 · Live integration merge status

- [x] Merge independently reviewed lifecycle, shared session, upload retry/completion, key publication and cache reconciliation core (`186294d`). Core vet/tests and targeted race tests passed again on the merged source.
- [x] Merge reviewed iOS live-account integration (`620bdc5`), built against core `186294d`. The source branch passed 68 tests on iPhone 17 / iOS 27.3, a device build and a simulator launch smoke check; final independent review found no blocking defects.
- [ ] Integrate Android with final core `186294d`, rebuild bindings, rerun unit/instrumentation tests and get a fresh independent review before merging. Prior Android snapshot `6a854f8` passed 63 JVM and 21 emulator tests against older core `7756999`; those results do not validate the final integration.
- [ ] Validate the merged native live-account flows against real PDS/Snowglobe accounts, including two-account send/playback and restart recovery. Physical-device checks remain open. No push or deployment performed in this merge wave.


- [x] Restructure repo: Go core in `core/`, SwiftUI app in `ios/`, Compose app in `android/`, `spec/`, `scripts/`
- [x] Remove the Go web server and PWA (tagged `web-prototype`)
- [x] gomobile spike (Android): `core/mobile` facade, `scripts/build-core-mobile`, `.aar` called from the Compose app
- [x] gomobile (iOS): static `WaffleCore.xcframework` linked into the SwiftUI app
- [x] Run the Android app on an emulator and confirm the core loads (instrumented smoke test)
- [x] DPoP `Signer` seam in `core/atproto/dpop` + `StartWithSigner`/`RefreshWithSigner`
- [x] gomobile sign-in API in `core/mobile` with a natively implemented `DPoPSigner`
- [x] Native OAuth core: `spec/oauth.md`, native public-client metadata validation
- [x] Native OAuth decisions: app links; dev host on GitHub Pages; real domain later via marque.at
- [x] Host the static dev client metadata + assetlinks.json (agbocsardi.github.io)
- [x] Wire Android sign-in: Custom Tabs + verified app link callback (Keystore DPoP key, sealed session, refresh, sign-out)
- [x] Core: handle (DNS TXT) resolution on mobile: `mobile.SetDNSServers`
- [x] Android/iOS apps call `SetDNSServers` with the device DNS at launch and on network change
- [x] Native sign-in end-to-end against Snowglobe in Go (`TestSnowglobeNativeSignIn`: login, DPoP request, refresh rotation, replay = reauth, cross-PDS)
- [x] Native sign-in tap-through on Snowglobe: Android (Alice, Bob) + iOS (Alice), restart persistence, sign-out (`docs/dev-snowglobe.md`)
- [ ] Real-account sign-in on a physical phone (user)
- [x] Draft lexicons under `app.waffle.temp.*` (`lexicons/`, `spec/lexicon.md`), lint-clean
- [x] Lexicon open questions settled (`spec/lexicon.md`): unified `conversation` (`tid`) + `personal` (`literal:self`) spaces, shared latest-wins `settings`, E2EE-only stable `video`, open PQ `key` union, encrypted `metadata` transcript blob, dropped `reaction` from v1, optional public `declaration` + `memberKey` (only real-device size confirmation & PDS blob GC remain)
- [x] Port `core/waffle` to the `temp` video shape (media union)
- [ ] Switch apps to the permission-set scope
- [x] Wire iOS sign-in: Secure Enclave DPoP key, ASWebAuthenticationSession + `io.github.agbocsardi` scheme, Keychain session
- [ ] Buy production domain (marque.at), move metadata + app links, iOS universal link (needs paid Apple account)
- [x] Port conversation/feed/invite rules into `core/waffle` + `spec/conversations.md`
- [x] Media format decided: HEVC + AAC, HLS-style encrypted segments (`spec/media.md`, lexicon `encryptedMedia`)
- [x] Media spike, no-phone parts: core segment crypto + `encryptedMedia` decode; Snowglobe upload + orphan-blob attachment window; simulator/emulator encrypted HEVC playback with seeking (iOS timings are playback-position proxies, not rendered-frame latency)
- [ ] Media spike (`spec/media.md` § "The spike must prove"): HEVC fMP4 segments from both encoders, decrypted local-playlist playback with ~1 s seek on real phones, blob upload + orphan window on Snowglobe
- [ ] Recorders: HEVC instead of H.264, 2:00 becomes a soft target (Android done: CameraX HEVC, 2.5 Mbps cap, 24 fps cap, 100-minute hard stop; iOS `CameraModel.maximumDuration` still hard-stops at 120 s)
- [x] Group key management, `spec/group-keys.md` + `core/groupkeys` (hybrid ML-KEM-768 + X25519 per-video wrapping, identity-tied account keys, Recovery Key + Argon2id `keyBackup`) + `core/mobile` gomobile bridge
- [ ] Recording + transcode to 720p H.264 on device (AVFoundation / CameraX + Media3 Transformer)
- [ ] Background upload (URLSession background / WorkManager)
- [x] CI running core vet/race/WASM + lexicon lint on Tangled Spindle (`.tangled/workflows/core.yml`, `.tangled/workflows/lexicons.yml`)
- [x] UI round 1a (Android): onboarding, Today + quiet day, Friends, conversation, invite sheet, Settings, Profile on sample data (`design/ui-build.md`)
- [x] UI round 1a (iOS): the same screens in SwiftUI
- [x] UI round 1b: player with notes, after sheet, camera record + review, iOS + Android
- [ ] Apply the 2.5 Mbps cap to HEVC takes when segmenting (the iOS movie output cannot set it)
- [x] UI round 1c polish (Android): shared depth buttons, custom typography, honey-only scheme, insets, player/after/review/record fixes (`design/ui-build.md`)
- [ ] UI round 1c polish (iOS): the same round in SwiftUI
- [ ] Try real capture on a physical iPhone and Android phone (flip, sound, 2:00 stop, 720p H.264)
- [x] Per-conversation waffle days (shared latest-wins `settings` record schema + `waffle.ResolveSettings` + `core/mobile.ResolveSettingsJSON`, day rules in core; UI picker pending)
- [x] Move the apps' temporary `SampleStore` rules (due today, rounds, new, your turn) into the core (Android done 2026-12-10; iOS done 2026-12-10)
- [x] Verify the Eurosky sign-up URL (portal.eurosky.tech/create-account)
- [x] Core API wave 1: day rules in `core/waffle` (A); `app.waffle.temp.video` record port (B) (`spec/core-api.md`)
- [x] Core API wave 2a: local cache + `WaffleClient` views (Today, Conversations, Conversation, MarkSeen) fed by a snapshot, no network
- [x] Core API wave 2b: network `Sync` (personal-space bookmarks/readState, profile hydration, settings/video sync), conversation management, `OpenRemoteMedia`, `NextReminders`, `MarkSeenAndSync`, and resumable background upload seam (`core/uploads` + `mobile.UploadManager`)
- [x] Core API wave 3a: `Waffle`/`Waffles` lookup, `AddLocalWaffle`, shared `LoadSample` seed in the core
- [x] Wave 3b: iOS and Android replace `SampleStore` with the core client (formatting stays in the apps)
  - [x] iOS: `WaffleStore` over the core client; Today, Friends, conversation, player and send read it
  - [x] Android: the app reads Today, Friends, conversation rounds and the player from `WaffleClient`; `SampleStore` deleted, wording stays in the app
- [x] Android performance pass 1 (branch `android/perf`): R8 + baseline profile, Go start off main, thumbnail disk cache, instant player open, quick motion
- [x] Android performance pass 2 (branch `android/perf`, tricks from the iOS pass): conversations preloaded and refreshed after sends, cache opened during the session load, codec query off main, cached formatter and zone list
- [ ] Android performance: measure on a real phone (cold start, New tap to first frame); macrobenchmark-generated profile if the wildcard one falls short

- [x] iOS performance pass 1 (branch `ios-perf`): formatters, thumbnails, avatars, player, camera, launch, conversations
- [x] iOS performance pass 2: off-main network/audio setup, instant cached New taps, posters, 1 Hz record timer, local-file playback, atomic launch snapshots and bounded thumbnail prefetch
- [x] Independent iOS performance review: two rounds; all five reported findings addressed, none waived
- [ ] iOS performance on a physical phone: open-to-record and tap-to-next latency, scroll hitches (Instruments), audio across playback/Record/Review/Retake and failed-take recovery
- [ ] Decide `spec/core-api.md` provisional answers
- [x] Profile record with photo, display name and time zone (lexicon + spec), optional Bluesky profile import (`design/README.md`)

## Log

### 2026-12-07

Restructured for the native stack. Kept the stdlib-only AT Protocol packages
(dpop, httpsig, identity, oauth, spaces, groups, transport) and the raw CID
code as module `github.com/agbocsardi/waffle-app/core`. Moved the
`app.waffle.video` record and its lenient duration decoding into `core/waffle`.
Deleted the server-only code: atbackend, SQLite storage, sealed password
sessions, FFmpeg pipeline, blob cache, config, deploy, web PWA. The Snowglobe
integration test now checks blob bytes directly instead of going through the
removed HTTP cache. Added an XcodeGen SwiftUI skeleton (not built here: no Xcode
on this Mac) and a Gradle Compose skeleton (AGP 9.5.3, Kotlin 2.5.0, Gradle 9.9.3).

Next: gomobile spike, which decides whether Go stays as the core language.

Later the same day: accepted Android SDK licenses, installed platform 37.2 +
NDK r29; compileSdk bumped to 37.2 (current AndroidX needs it). Ran three
DeepSeek-V4.1-Flash workers in worktrees, each reviewed by GLM-5.3:
- A (gomobile): review found `go mod tidy` stripped x/mobile; fixed by pinning
  gomobile/gobind as go tools. Also: reject records with non-canonical video
  CIDs (exported `blob.ValidateCID`), drop invalid posters.
- B (domain rules): all rules matched the prototype; added the missing
  "feed hides former members" rule to `MergeFeed`, spec wording fixes.
- C (native OAuth + DPoP Signer): review clean; fixed DPoPKey reporting
  inconsistency for caller software signers and two citations.
All review findings were fixed; none waived. Next: native OAuth decisions
(domain, callback type), signer bridge, emulator run, Xcode for iOS.

### 2026-12-07 (evening)

Second batch (DeepSeek workers, GLM reviewers): D = `core/mobile` OAuth API
(review: refresh token now only sent after the issuer is verified; callback must
be the registered redirect); F = emulator + instrumented smoke test (fixed the
emulator start script: bounded wait, AVD-specific); E = Android sign-in (review
fixes: device-transfer backup exclusion, orphan key sweep, exact callback
filter, stray-callback guard, fsync). Xcode 27.2 + iOS 27.2 simulator runtime
installed; iOS skeleton and WaffleCore.xcframework build. Live Snowglobe test
(`TestSnowglobePrivateVideo`) passes against uhl via its proxy. Running: H (DNS
for handles), G (iOS sign-in). User wants native sign-in verified end-to-end on
Snowglobe before trying a real account.
H merged: Go resolves TXT only with its pure-Go client on every platform, and
without /etc/resolv.conf falls back to loopback; `mobile.SetDNSServers` lets the
app pass device DNS. Review fixes: doc wording; waived the bundled spec §10
item 6 rewrite (verified accurate). I running: Snowglobe end-to-end Go test.
I merged: `mobile.SetDevNetwork(proxy, caPEM, plc)` + live Go E2E sign-in on
Snowglobe passes (Alice pds-a, Bob pds-b). Review fix: documented that a dev
proxy is a DID-resolution trust root (dev builds only). Waived nits: no
concurrent-set test for the mutex (locking verified by reading), brittle page
regex in the live test helper.
G merged (iOS sign-in). Review fixes: blocking core calls moved off Swift's
cooperative pool (refresh serialised explicitly), stale DPoP keys cleaned up,
build-core-mobile takes android|ios. Review claimed access control makes the
software key non-exportable; a simulator probe showed it does not, so the spec
now documents the software fallback as exportable and simulator-only.
J merged: debug-only Snowglobe wiring (CA injected from WAFFLE_DEV_CA, never
committed; release builds verified clean on both platforms, even with the env
var set), device DNS reported in all builds. Tap-through passed on the Android
emulator (Alice, Bob) and iOS simulator (Alice), incl. restart persistence and
sign-out. Review fixes: iOS re-reports DNS on network change (NWPathMonitor),
res_9_ndestroy, doc wording. Mac Wi-Fi auto-proxy was enabled for the iOS run
and turned off again (a disabled PAC URL string remains).

Lexicon research + draft: `lexicons/app/waffle/temp/` (conversation space,
video with plain|encrypted media union, reaction sketch, defs, permission set),
lint-clean with `goat lex lint` (it caught blob perms in a permission set).
`spec/lexicon.md` records decisions (temp namespace, E2EE from day one, waffle =
video), the rules, Germ DM options for replies, and open questions Q1–Q8.

### 2026-12-10

First UI sketches in `design/sketches/` (Today, player with notes, record,
Friends, conversation, quiet day, settings, profile; iOS and Android). The
decisions are in `design/README.md`: no autoplay, throwaway notes, one recording
for one conversation, time zone on profiles. Copy and logo are still to be done.

### 2026-12-10 (evening)

UI round 1a on iOS: the shell (sign-out moved to Settings), onboarding (welcome,
sign-in, create an account, how accounts work), Today including the quiet day,
Friends, a conversation, the invite sheet, Settings and Profile, all on a
temporary `SampleStore` that holds the seeded conversations and the day rules
(`design/ui-build.md`). Player and Record are black placeholders for round 1b;
the Record placeholder can send the bundled clip so the "Your turn → done →
quiet day" flow is testable. Verified on the iPhone 18 Pro simulator in light
and dark; `scripts/test-ios` green.

### 2026-12-10 (Android round 1a)

Android now runs the sketched UI on sample data: the demo clips are an assets
source dir (no copies), Navigation Compose replaces the one-screen stub with a
signed-out and a signed-in graph, and Today/Friends/Conversation/Settings/
Profile are Material 3 with dynamic colour and a honey-seeded fallback. Player
and Record are black placeholders with a close button; "Pretend send" attaches
mum.mp4 so the Your turn -> done -> quiet day flow is walkable now. The demo
clips' real durations are seeded, so a badge and the eventual player agree.
Verified on the API 36 emulator in light and dark, signed out and signed in,
including the photo picker, the time picker and the time zone sheet. Next: round 1b
(player with notes, camera record).

### 2026-12-10 (core API)

Sketched the core API the UI needs (`spec/core-api.md`), with provisional
answers to its open questions so work can start. Wave 1 delegated: day rules
(A) and the temp video record port (B); DeepSeek implementers, GPT-6 Luna reviewers.

Wave 1 merged. A (day rules, `core/waffle/days.go`): review clean. B (temp
video record): review found blob size and poster mime unchecked, and
`spec/conversations.md` on old NSIDs; fixed by me (`125f980`), none waived.
Wave 2 split: the spaces API has no "list my spaces" call and the prototype
tracked membership in its server DB, so network sync waits on discovery (2b);
2a builds the cache and views behind a snapshot so the apps can switch first.

### 2026-12-10 (night)

UI round 1b on iOS: the player is real (layer playback, segment progress, tap
left/right/tap to move, "8:10 am their time" only across zones, seen on end or
on moving past), notes are stamped with the playback time of the waffle they
were typed over and copied in place, "Pause while I type" works, and the After
sheet carries them out (copy, share, Next chip, "Record yours" when it is my
turn). Record is a real capture session (front camera, H.264 720p ≤ 30 fps,
two-minute hard stop, serial queue) with Review looping the clip before Send;
Send lands on Today. Camera, microphone and no-camera states are inline, and a
simulator can post a bundled clip in DEBUG.

Walked on the iPhone 18 Pro simulator with a throwaway XCUITest harness (no
Simulator app on this Xcode install): Today → player → notes → After → copy
(checked the simulator pasteboard) → Next → After → Record yours → no camera →
demo clip → Review → Send → Today updated; pause by tap; pause while typing;
Record from a Today row and from a conversation's Your turn tile; denied
camera; close with notes; notes discarded. The simulator has no camera device,
so capture itself, the flip button and the timer under real recording still
need a phone. Android 1b remains.
Wave 2a merged (`core/store` cache, `core/mobile/client.go` views). Review:
one nit (unused `personLocation` helper), removed by me; nothing waived.

### 2026-12-10 (UI round 1b merged)

Both apps now run the whole sketched loop on sample data: watch with stamped
notes, After sheet, record, review, send. GPT-6 Luna reviewed each round; all
findings were fixed, except Android's clamping of seeded demo times into the
current round, waived because it only affects sample data. Real capture has run only on the Android emulator's
virtual camera; iOS capture is unrun (no simulator camera).

Media format decided with the user: HEVC + AAC (AV1 dropped), 720p or less.
Checked PDS blob limits: Bluesky advertises 300 MB; Eurosky, Northsky
(reference PDS) and Blacksky do not advertise one, so it may be as low as
5 MB. Hence HLS-style storage: an encrypted init + ~6 s encrypted segment blobs
(~2 MB each), listed in the record, so seeking fetches one blob and no
per-blob limit matters. No hard length cut-off; 2:00 is a target. Written up in
`spec/media.md`; lexicon `encryptedMedia` rewritten (lint-clean with goat).
Encryption details and playback are a proposal for the media spike to prove.
Wave 3a merged (lookup, `AddLocalWaffle`, `LoadSample`); review clean. The two
SampleStore seeds had drifted in 8 places; the core seed follows the brief, then Swift.

### 2026-12-10 (wave 3b, iOS)

iOS dropped `SampleStore`: `WaffleStore` seeds the cache with
`MobileOpenWaffleClient` + `LoadSample` from `Application Support/waffle-cache`,
and every screen question (Today, Conversations, Conversation, Unseen,
MarkSeen) goes to the core through a `WaffleCore` actor, so nothing blocks the
main actor. Send is `AddLocalWaffle` with the saved file, its duration and
aspect. The rules, the seed data, `currentRoundStart` and `isDueToday` are
deleted; wording, schedule names, weeks, local times and the `demo:` clip
lookup stay in the app.

Walked on the iPhone 18 Pro Max simulator (the 18 Pro was held by another
session) with a throwaway DEBUG launch argument standing in for sign-in, since
Snowglobe sign-in needs credentials: Today showed Leo and Anna in New and Anna
(Already sent · 11:57 pm there), Climbing crew (2 of 5 in) and Mia (Nobody yet
today) in Your turn, with Mum & Dad absent; playing a New waffle to the end and
its After sheet's "Next" left New empty; the Climbing crew conversation showed
this week's Leo and Sam with the dashed Your turn tile and three earlier rounds;
Friends read "Thursdays · 48 weeks", "Thursdays · 5 people", "Thu & Sun · 12
weeks" and "Thursdays · 3 people"; the simulator's no-camera path sent a demo
clip for Anna and she left Your turn. Seen state survived a relaunch, but a
sent recording did not: `LoadSample` replaces the cache, so only seen state
survives (the core's documented contract). `scripts/test-ios` green.
### 2026-12-10 (UI round 1c, iOS)

Polish round on iOS, per `design/ui-build.md` "Polish (round 1c)" and screen 12:
one button style with depth (gradient, top highlight, soft shadow, spring press,
light haptic) used by every custom button; large titles tracked -0.5; the player
and the camera screens got the sketch's shade (light top, black 55% bottom) and
the same recipient chip and close X on Record and Review (the X discards the
take); group stacks read with both initials; the After sheet sizes to its
content and drops the whole notes section when nothing was typed; a line typed
but not sent is submitted when the waffle ends, the player moves on, or the
player closes. Today rows wrap instead of truncating, and Profile's automatic
time zone row is no longer a link.

iOS recording follows `spec/media.md`: HEVC when the hardware offers it (H.264
otherwise), 720p, ≤ 30 fps, 2.5 Mbps cap and a 2 s keyframe interval when the
movie file output takes the compression keys, 64 kbps AAC when it takes the
audio bitrate. 2:00 is now only a colour change on the timer; the single hard
stop is 6000 s, and reaching it counts as a finished clip.

Walked on the iPhone 17 simulator: Today (row wrapping, stacked avatars, button
depth), player with notes and the shade, After with and without notes (fitted
sheet), Record (no-camera state, demo clip), Review (close X, chip, Retake/Send),
Profile (automatic row not a link, tap target back when off), Welcome, Sign in,
Create an account. Capture itself, the timer's honey at 2:00 and the encoder
settings still need a phone: the simulator has no camera. Android 1c remains.
Also unrun on a phone: the HEVC/average-bitrate/keyframe/audio settings, which
are chosen at runtime from `supportedOutputSettingsKeys`.

### 2026-12-10 (Android wave 3b)

Android reads the core client instead of `SampleStore`: `data/WaffleStore.kt`
opens the cache at `filesDir/waffle-cache` when the session signs in, seeds
`LoadSample` with the session DID (the profile's handle and zone) and reloads
both tabs; returning to the foreground reseeds when the calendar day has moved
on. Today (`New`, `YourTurn`, `Quiet`, `NextDue`, `Recent`), Friends
(`Conversations`), a conversation (`Conversation` → rounds, `MyTurnPending`),
the player (`Unseen`, `Waffles` in the given order, `MarkSeen`) and sending
(`AddLocalWaffle` with the recorded file, now, length and aspect from the
review player) all come from `WaffleClient`, off the main thread into Compose
state. The seed data and every rule over it are gone; the app keeps dates,
clocks, durations and the wordings built from core fields (`Display.kt`), and
resolves `demo:<clip>` paths to the bundled clips. Walked on the
waffle-api36 emulator: New → player → clip ends → After sheet ("Record yours",
"Next · Leo, Climbing crew") → back with the waffle out of New; Record →
camera → Review → Send left Your turn and showed the sent waffle in the
conversation; Friends rows and a conversation's rounds (dashed "Your turn"
tile on the due round) drawn from the core; relaunch kept the seen state.
Not walked: the multi-waffle playlist bar (the demo only ever has one unseen
waffle per conversation) and the quiet day. Review: a send could race the
new-day reseed (now one lock for every cache write) and load failures were only
logged (now loading/loaded/failed with an inline Retry on Today); both fixed,
re-review clean. The core now names a 1:1 by the peer's display name
(`33a16fa`), so rows read "Anna".

### 2026-12-10 (wave 3b, iOS merged with UI round 1c)

Merged `main` into the iOS core-client branch, which brought polish rounds 1c
(iOS then Android) and the Android swap. Both sides kept: Record hands Review
the chip, the close X and the inline "Couldn't save. Try again." with Send still
there; the After sheet sizes to its content and drops the empty notes section,
and still says when the next conversation would not load; the player's
end-of-sitting check (notes kept, another New waffle, or Your turn) asks
`store.today` from the core instead of the deleted `SampleStore`; the debug
no-camera demo clip resolves through `MediaClip`. HEVC capture, the 6000 s hard
stop and 2:00 as a timer colour are `CameraModel`'s alone; no data rule moved
back into Swift.

### 2026-12-10 (UI round 1c, Android)

Polished the Android app on the user's three complaints: kerning, overlapping
shapes and flat buttons. Typography is the app's own (0 tracking for body and
label, negative for title and larger), the honey scheme is always used instead
of dynamic colour, and every button is the shared `ui/components/WaffleButtons.kt`
set (top gradient, 1dp highlight, a hand-drawn soft shadow in the button's own
colour, a 0.97 spring press with haptics and the Material 3 Expressive corner
morph). Notes file themselves on Send, when the run ends and when the screen
closes; the After sheet lost the grey plate behind the drag handle and its
empty notes section; the player, camera and review share one 36dp close disc;
Today stopped repeating a direct conversation's name and stacked avatars show
both initials; Profile, Settings and a conversation clear the gesture bar; and
Review gained a close X, the recipient chip and a top shade.

Recording now follows `spec/media.md`: the pinned CameraX can choose the
encoder, so takes are HEVC with a 2.5 Mbps video cap, 64 kbps mono AAC and a
24 fps cap (no transcoding pass needed), and 2:00 is a target the timer marks
rather than a stop; the hard stop is the 100-minute segment budget. Verified on
the API 36 emulator: a pulled take is `hevc`/`hvc1`, Main profile, AAC-LC. The
emulator's software HEVC encoder drops takes at 30 fps, which is why the cap is
24.

### 2026-12-10 (wave 3b merged)

Both apps now read the core client; `SampleStore` is gone everywhere. iOS took
three review rounds: app-side 1:1 naming (fixed in the core instead, `33a16fa`:
display name, handle fallback), swallowed failures (inline Today Retry, Review
"Couldn't save", Friends caption), a re-seed/send race (one lock per whole core
operation) and stale rows after an account switch (fixed by me, `7a0fb7f`).
Nothing waived. Not verified on a phone: Send clearing Your turn after a real
capture, and the Today Retry state. Next: wave 2b (network sync) and the media spike.

### 2026-12-10 (media spike part 1)

`core/media` seals and opens init/segment/poster blobs (AES-256-GCM, position
bound in the nonce and AD); `core/waffle` decodes and validates the whole
`encryptedMedia`. Review: missing/overlong scheme passed, oversized segment
lists were fully allocated before the limit, unpadded `$bytes` dropped; fixed by
me (`6b973e0`). Waived: the reviewer's "use base64url" — the atproto data model
specifies standard base64; the core now reads padded and unpadded and writes
unpadded. Next: Snowglobe upload test (2) and simulator playback (3).

### 2026-12-10 (media spike parts 2 and 3a)

3a merged: encrypted demo fixture (35 s HEVC, 6 segments, 3.2 MB) and the core's
local `MediaSource`; review found unbounded blob reads, fixed by me (`66c0166`).
2 merged: live Snowglobe test uploads 22 sealed blobs (40 MiB) in 2.5 s and a
cross-PDS member reads and decrypts them all; `Range` not honoured (segments
were the right call); a blob can still be attached after 5 min unreferenced.
Review: Range result is version-specific and the orphan check proves attachment,
not an unreferenced read; spec scoped accordingly (`1ce695d`). Waived: making the
test read the blob before referencing it — attaching after a wait is the
property uploads rely on. Running: 3b playback on iOS and Android.

### 2026-12-10 (media spike playback merged)

Merged both playback spikes after independent review by
`pi/openai-codex/gpt-6.1-sol`. Fixed all four P2 findings and the P3 range-overflow
finding; none waived. iOS invalidates suspended opens on dismissal and stops
late-created listeners; its UI and spec now describe timings as playback-position
proxies, not rendered frames. The spec's playback description now matches the
loopback HTTP delivery required by AVPlayer. Android pauses on backgrounding,
including when fixture loading finishes after the activity stops. Its future
open timer includes fixture loading; historical measurements explicitly exclude
that work. Both platforms still decrypt only in memory through the core.

Android unit tests/debug build and both platforms' Debug/Release builds pass.
iOS tests and post-fix runtime playback were not run to keep all emulators and
simulators shut down. Physical-device decoding, visible-frame latency, audio by
ear and hardware-encoder segmentation remain to verify.

### 2026-12-11 (Android performance, branch `android/perf`)

Release builds now go through R8 (103 to 70 MB) with a wildcard baseline profile
covering all app and gomobile binding code. The Go runtime starts on a
background thread behind a latch that AuthRepository waits on, and the window
is paper-coloured from the first frame. Thumbnails are scaled, deduplicated and
disk-cached as JPEGs; the player opens on its first frame from the store's
cached unseen playlists, with the still under the surface until video renders;
the progress bar is read only while drawing. Navigation lost its 700 ms default
crossfade (240 ms shared axis, 150 ms tabs, 180 ms media fade). Camera warms up
after Today's first frame, Friends' stills prefetch, spinners wait 400 ms,
the record timer ticks per second, and button shadows are cached.

Measured on the API 36 emulator: signed-out cold start is unchanged within
noise (median ~610 ms both); a Perfetto trace shows it is EGL setup and the
emulator's software GPU, not app code. Signed-in flows checked by eye on an
R8 release with a temporary local demo session (not committed): Today, New to
player (no black frame), Record, Review, Send, Friends. Not on a real phone.

Pass 2, borrowing from the iOS pass: the store re-reads every conversation's
rounds after each read of the lists, so a conversation opens whole and an open
one follows sends; Friends rows prefetch their newest rounds' stills. The core
cache opens on the setup thread while the session loads (start() now tracks
the viewer it started for, since an open client no longer means started).
CameraX's codec query runs once off main and is warmed with the camera. Date
formatter and zone list are cached. Checked on the emulator with the same
temporary demo session: a conversation shows rounds and stills on its first
frame, and after Record → Send the new waffle is there on the next open.

### 2026-12-10 (iOS performance pass 1, branch `ios-perf`)

Profiled by reading every screen's render path; fixed what costs per frame or
per tap. Formatters are reused (one `DateFormatter` was built per row render).
Thumbnails draw from memory on the first pass, persist as JPEGs in Caches, are
sized for the largest tile (540×960, not 720p), decode off-main and are
prefetched after each store read. Avatar photos are stored as a 512 px JPEG
(UserDefaults held the raw pick) and decoded once at avatar size. The player's
10 Hz clock now redraws only the segment bar; the next clip is parsed while the
current one plays; audio activation is off-main. The camera never `queue.sync`s
from the main thread (timer and shutter did), the timer is its own view, and one
shared capture session survives between recordings and is configured (not
running) after launch. Launch seeds the store once instead of twice and reads
the Keychain off-main. Conversations open from a prefetched cache, render rounds
lazily and follow sends. Button shadows come from the plain shape.

Verified on the iPhone 17 simulator with demo data (temporary sign-in bypass,
not committed): Today, Friends, a conversation, player to After sheet, demo
record → Review → Send. 19 unit tests pass; Debug and Release build. Not
verified: anything needing a real camera (prewarm, shutter, timer), timings on a
phone, and whether configuring the session early touches other apps' audio.

### 2026-12-11 (iOS performance pass 2 finished, branch `ios-perf`)

Finished the interrupted launch refactor: each seed/write plus screen read is
one non-suspending core-actor operation, returning a sequence-numbered snapshot.
It replaces the cross-actor lock and several main-actor hops. Stored-session
loading starts this alongside token refresh; the initial tabs are built only
once their local data has answered. Duplicate launch requests do not seed twice.
Viewer checks protect both publication and actor-side operations from late
requests after an account switch. Cached unseen lists are valid only in the
same local day and time zone; otherwise the core answers again.

The preceding pass-2 commits moved core network configuration and all playback
audio calls off-main, opened cached New playlists in the tap handler, kept a
poster over startup, used immediate local-file playback, matched the launch
colour, ticked the recording clock once per shown second, and delayed Send's
spinner. The earlier simulator probes reported player model setup falling from
70–130 ms to about 5 ms after moving audio category setup; these are historical
simulator observations, not a physical-device benchmark or a fresh comparison.

Borrowed the newest-round thumbnail prefetch from Android: a visible Friends
row now warms its first three rounds, not only its latest clip. Speculative
thumbnail work is deduplicated and drained by one worker instead of spawning a
decoder per URL. Visible requests still share the normal in-flight cache.

Independent review found four P2 issues: playback/capture audio queue races,
Flip during shutter startup, a recording-start timestamp erased after await,
and cached unseen lists surviving a day/zone change. All addressed. Capture and
playback now share a serial queue, and capture stops for Review and restarts on
Retake. Re-review found failed takes would then leave capture stopped without a
Retake button; capture now stops only on success. No findings waived. Also
protected the fast-failure callback ordering and permission completion after
dismissal. Removed launch camera prewarming: retaining the configured session
still speeds subsequent opens, without speculative microphone setup at launch.

Runtime found another race: the last watched conversation could briefly count
as its own Next before MarkSeen committed, leaving an empty After sheet. Both
the sheet and its presentation decision now exclude the current conversation.

Validation: `scripts/test-ios` passes all 19 existing tests; Debug and Release
simulator builds pass (existing gomobile nullability warnings remain). Walked
Today → Friends → conversation; demo Record → Review → Retake → Review → Send;
the sent waffle appeared in the already-open conversation and left Your turn.
Walked New → playback → After → Next → last playback → Today without an empty
sheet. This used a temporary simulator-only demo-shell source edit, removed
before final builds/tests; no authentication bypass or probes are committed.
The iPhone 18 Pro simulator started for this check was shut down afterward.

Still needs a physical iPhone: capture, startup/flip/timer callback races under
real hardware, microphone/audio transitions and failure recovery, measured
latency and Instruments scrolling. Physical-device validation was not run,
and no new speedup numbers are claimed. Work remains on `ios-perf`, not merged
into main.

### 2026-12-12 (combined mobile performance, perf/mobile-smooth)

Combined android/perf and ios-perf from local main. Both now share an index
per core snapshot, with video offsets grouped by conversation. Seen flags
stay live. On an M1 Pro with GOMAXPROCS=2, BenchmarkMobileRead (Friends,
50 person lookups and one detail, 2,000 videos, warm cache) went from a
median 10.93 ms to 0.069 ms over three runs. Allocations dropped from
41.69 MB to 47 KB per iteration. This measures Go reads only. Core tests
and the race detector for mobile and store passed.

Both apps now limit video thumbnail extraction to two concurrent requests
and prefetch one clip at a time. iOS creates the cache directory off the
UI thread. Android resets posters when the clip changes, builds the playlist
lookup off main, checks the session/day/zone before reusing New, and skips
history reloads on watch-only updates.

Passed scripts/test-ios (20 tests including concurrent thumbnails) and
scripts/test-android (10 tests and debug APK). Release builds passed for
iOS Simulator and Android R8. Verified baseline.prof and baseline.profm in
the APK. Physical-device frame pacing, camera and playback timings remain open.

### 2026-12-12 (free PWA experiment, shared media)

- [x] Prepare encrypted drafts a fragment at a time in Go, independently of
  filesystem or PDS. Share the blob verifier with mobile. Core tests pass.
- [x] Compile public OAuth, signed private space reads, upload and encrypted
  media to a Go/Wasm worker. Core tests pass. Live browser CORS still to test.
- [x] Add an authenticated download mode for the browser's offline cache.
  Both output modes reject incorrect keys before returning data.
- [x] Add an installable static web preview with camera and file input,
  HEVC/AAC transcoding, encrypted offline storage, private uploads,
  streaming, eviction and signed re-download. Native-codec builds exclude
  the software codec packages. See pwa/README.md for hosting and tradeoffs.
- [x] Test desktop Chrome and WebKit, the shared fixture, a mock camera,
  offline reload, software codecs, a 128-second clip, mock PDS retry and
  corruption handling. Live Snowglobe preflight and PAR passed. All ten
  browser tests passed with the optional live test enabled.
- [ ] Verify authenticated web transfers on live Spaces, installed phones,
  long-clip memory, codec redistribution, key recovery and friend delivery.
- [x] Review the web distribution packages and expose licenses and matching
  MPL sources from the footer. Confirmed the hosted default excludes the
  optional codec workers. Patent coverage and software codec clearance remain open.
- [x] Prefer direct HEVC/AAC camera recording in the PWA and verify the
  remuxed segments before encryption. Tested synthetic Chrome capture and
  Chromium/WebKit remuxing. Physical phone coverage remains unverified.
- [ ] Check direct recording, saving, playback and seeking on Galaxy S and A
  phones in Chrome and Samsung Internet, plus iPhone Safari.

### 2026-12-12 · Studio web preview

Combined the mobile performance and free web preview work. The PWA uses Sippy
art, a quiet library state and explicit copy about local storage and sharing.
Kept the original browser data and protocol identifiers.

### 2026-12-13

- [x] Try Sippy on Today in SwiftUI and Compose. Show the mug only on quiet days. Keep the Waffle identifiers intact.
- [ ] Check playback and interrupted recording on hardware before expanding the rename.
- [x] Match the Welcome screen to Today on both platforms. Keep sign-in and account creation unchanged.
- [x] Match Friends, tab selection and Settings to Today. Checked Friends and Settings with demo data.

### 2026-12-17 · Lexicon design, PQ keys, Lean 4 oracle & encrypted transcripts

- [x] Settled the full Sippy lexicon (`spec/lexicon.md`, `lexicons/app/waffle/temp/`): unified `conversation` (`key: tid`) + owner-only `personal` (`key: literal:self`) spaces, latest-wins `settings`, sidecar `bookmark` + `readState`, `keyBackup`, optional public `declaration` + in-space `memberKey`, E2EE-only stable `video` without plaintext `alt`, dropped v1 `reaction` in favor of copyable timestamped transcript snippets. All 11 schemas pass `goat lex lint` and `goat lex validate`.
- [x] Specified and implemented hybrid post-quantum key wrapping (`spec/group-keys.md`, `core/groupkeys`): ML-KEM-768 + X25519 (`crypto/mlkem`), per-video recipient envelope blob, identity-tied rotatable account keys, Recovery Key + Argon2id `keyBackup`.
- [x] Switched `core/atproto/groups.CreateSpace` from `skey: "self"` to monotonic ATProto TIDs, added `CreatePersonalSpace`, `PutRecord`, and public repo `put`/`get`/`delete` in `core/atproto/spaces`.
- [x] Added encrypted `metadata` blob (kind 4) + shared `FormatReplySnippet` (`0:29 re:"..."`, 2s trailing grace window) in `core/media`, exposed through `core/waffle`, `core/mobile`, `core/browser`, `core/cmd/wasm`, and wired into the PWA player (`Copy reply` + best-effort browser speech capture).
- [x] Added Lean 4 formal oracle + differential trace fuzzer (`spec/lean/Sippy.lean`, `spec/lean/Main.lean`, `core/cmd/verifyoracle`, `scripts/verify-lean`): zero `sorry`/`admit`/`axiom`, 40 exhaustive permission checks and 30,016 fuzzed transitions per seed offset verified against real `core/waffle` + real ML-KEM-768/X25519 crypto.

### 2026-12-17 · ATProto Product Guidelines pass (`feat/product-guidelines`)

- [x] Real RFC 7009 DPoP-bound OAuth revocation on sign-out (`core/atproto/oauth/revoke.go`, `core/mobile.OAuthClient.SignOut`, `core/browser.Client.Logout`, WASM `logout`, `spec/oauth.md`).
- [x] Permission-set OAuth scope readiness (`oauth.ScopePermissionSetTemp`, `oauth.ScopeForPermissionSet`, `mobile.NewOAuthClientWithScope`, `browser.NewWithScope`, `core/cmd/webmetadata`, `spec/oauth.md`); default stays `transition:generic` until `_lexicon` DNS records are published on the production domain.
- [x] Handle typeahead + opt-in Bluesky profile & follow-graph discovery via public AppView (`core/atproto/social`, `core/mobile.SocialClient`, `core/browser/social.go`, WASM `searchHandles`/`getProfile`/`getFollows`).
- [x] PWA polish (`pwa/`): Open Graph / Twitter Card metadata, handle-first sign-in with `<datalist>` typeahead, and accessible live encrypted captions synced to playback with a toggle; verified in Playwright Chromium tests.

### 2026-12-21 · Sippy profile lexicon and mobile profile client

- [x] Added `app.waffle.temp.profile` lexicon (`literal:self` public repo record: optional display name, avatar, IANA time zone, required `updatedAt`) and added it to `app.waffle.temp.authBasic` repo permissions; all lexicons pass `goat lex lint`.
- [x] Added `core/waffle` profile validation and Bluesky mapping (`ValidateProfileRecord`, `ProfileFromBluesky`), with `goat lex validate` cross-check in tests and `spec/lexicon.md` documentation.
- [x] Added gomobile-bindable `core/mobile.ProfileClient` / `Profile` (`NewProfileClient`, `FetchProfile` with Bluesky fallback, `PreviewBlueskyImport`, `SaveProfile` with verified avatar upload and DPoP proof), plus httptest TLS unit tests.

### 2026-12-21 · Core API wave 2b (network sync, conversations, encrypted publish)

- [x] Added a shared `core/snapshot` package (aliased by `core/store`) so `core/waffle` can assemble `store.Snapshot` values without an import cycle; added atomic `Store.ReplaceWithSeen` and `Store.AddVideoEnsuringConversation` alongside `SeenIDs` / `MergeSeen`.
- [x] Implemented `core/waffle/sync.go`: read-only personal-space bookmark/readState sync, owner `ListMembers` + non-owner member fallback from known DIDs, latest-wins settings, malformed-record resilience, remote seen IDs, create/update settings, invite, leave, push readState, and encrypted `SealAndPublishVideo` with verified blob receipts.
- [x] Implemented `core/mobile/sync.go`: `NewWaffleClient`, `Listener`, serialized OAuth refresh (60 s skew, `ErrReauthRequired`), `AttachKeyring`, `Close`, `Sync`, `CreateGroup`/`Rename`/`SetDays`/`Invite`/`Leave`, and bounded/symlink-safe `PublishEncryptedMedia` from staged init/segments/durations with PQ envelope wrapping.
- [x] Documented wave 2b in `spec/core-api.md`. Tests: `./scripts/test-core`, `go vet`, `-race`, WASM build.

### 2026-12-21 · Remote loop completion, resumable background uploads & Tangled Spindle CI

- [x] Completed `WaffleClient` remote loop (`core/waffle/days.go`, `core/waffle/sync.go`, `core/mobile/media_source.go`, `core/mobile/remote_media.go`): profile hydration during `Sync` (Sippy profile with Bluesky fallback), on-demand verified encrypted `OpenRemoteMedia` with atomic local blob caching, DST-safe `NextReminders`, and `PushReadState`/`MarkSeenAndSync`.
- [x] Implemented resumable background-upload seam (`core/uploads/queue.go`, `core/mobile/uploads.go`): streaming one-segment-at-a-time sealing to disk, atomic `queue.json` persistence, just-in-time DPoP proofs + auto token refresh (`UploadRequest`), PDS nonce caching + exact blob receipt verification (`CompleteUpload`), and crash/restart resumption.
- [x] Added path-gated Tangled Spindle CI workflows (`.tangled/workflows/core.yml` for Go vet/race/WASM and `.tangled/workflows/lexicons.yml` for `goat lex lint` only on `lexicons/**` changes).
- [x] Renamed Go module path to `tangled.org/agbocsardi.com/sippy/core`, draft lexicon namespace to `app.sippy.temp.*` (with re-sealed `fixtures/media/demo-encrypted/`), default OAuth `client_name` to `Sippy`, and PWA package to `sippy-pwa`.
- [ ] On MacBook: rename native iOS/Android bundle IDs (`app.waffle.*` -> `app.sippy.*`), `WaffleCore.xcframework` / `waffle-core.aar`, and hosted `assetlinks.json` / OAuth metadata URLs alongside production domain setup.

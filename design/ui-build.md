# UI build, round 1: sketches to working apps on sample data

Brief for building the sketched UI (`design/sketches/*.html`, decisions in
`design/README.md`) in both native apps. Both apps implement the same thing.

## Scope

- Every sketched screen, on **sample data that lives in the app**. There is no
  core data API yet. Keep all sample data and the "today" rules below in one
  file per platform (`SampleStore`), clearly marked as temporary. They move to
  the core later (core is the single implementation of data rules).
- Real sign-in and sign-out stay exactly as they work today (`AuthModel` /
  `AuthViewModel`). Only their screens change.
- Real front-camera recording to a local file and real playback. No upload, no
  transcoding, no notifications, no network calls beyond existing sign-in.
- No new unit tests. Existing tests and the build must stay green.
- On-screen copy: use the sketch copy as placeholders. It will be rewritten.
  Never use gendered pronouns for people ("5:41 pm there", not "for her").

## Look

Native first: system components where they exist (iOS: SwiftUI `TabView`,
`NavigationStack`, `List`/`Form`, sheets, `ShareLink`, `PhotosPicker`.
Android: Material 3 `NavigationBar`, carousel, `ListItem`, `Switch`, buttons,
bottom sheets, photo picker). Match the sketches' layout, spacing and hierarchy,
not their exact pixels.

Colours (light / dark):

| Token | Light | Dark | Use |
| --- | --- | --- | --- |
| paper | `#F7F5F2` | `#151413` | screen background (iOS) |
| ink | `#1D1C1A` | `#F3F0EB` | text, primary buttons |
| sub | `#8C877F` | `#9A948B` | secondary text |
| line | `#E8E4DD` | `#2A2826` | separators |
| honey | `#E39B2D` | `#E39B2D` | "new" ring/dot, tint, toggles |
| rec | `#E5483B` | `#E5483B` | record only |

Android uses dynamic colour on Android 12+ and a honey-seeded Material 3 scheme
otherwise; honey and rec stay fixed. Support dark mode on both.

Avatars without a photo: a circle with the initial on a per-person colour.
Video thumbnails: a frame grabbed from the clip (`AVAssetImageGenerator` /
`MediaMetadataRetriever`), cached in memory. Portrait aspect, never stretched.

## Sample data

Me: Robin, `robin.bsky.social`, time zone `Europe/London` (or the profile's).

| Conversation | Kind | Members (time zone) | Days |
| --- | --- | --- | --- |
| Anna | direct | Anna (`Asia/Hong_Kong`) | today's weekday only |
| Climbing crew | group | Leo, Sam, Kat (`Europe/London`), Jo (`Europe/Berlin`) | today's weekday |
| Mia | direct | Mia (`Europe/Lisbon`) | today's weekday + Sunday (or + Wednesday if today is Sunday) |
| Mum & Dad | group | Mum, Dad (`Europe/London`) | today's weekday |

Days are built from the real current date so the demo always opens on a due
day. Seed waffles (times relative to now):

- Anna: Anna sent today at 08:10 Hong Kong time, unseen. I have not sent.
- Climbing crew: Leo sent today 2 h ago, unseen. Sam sent today 5 h ago, seen.
  I have not sent.
- Mia: nobody has sent this round.
- Mum & Dad: I sent today at 08:02, Mum sent today, seen. (So it is done.)
- Every conversation: three earlier rounds where everyone sent.

Clips: `fixtures/videos/demo/{anna,leo,mia,mum}.mp4` (portrait, H.264). Bundle
the whole folder (iOS: a folder resource in `project.yml`; Android: add the folder
as an assets source dir in Gradle, do not copy the files). Assign clips by
cycling through them; my own seed waffles use `mum.mp4`.

State is in memory, except settings and profile, which persist
(`UserDefaults` / `SharedPreferences`). New recordings are saved under the
app's files directory and added to the store until the app is killed.

## Rules (temporary, in `SampleStore`)

- A conversation is **due today** if today's weekday, in my time zone, is one of
  its days.
- Its **current round** starts at the start of the most recent due day on or
  before today, in my time zone.
- **New**: waffles by others in their conversation's current round that I have
  not seen, newest first.
- **Your turn**: conversations due today with no waffle from me in the current
  round. Subtitle: direct and the peer has sent: "Already sent"; nobody sent:
  "Nobody yet today"; group: "N of M in" (M includes me). For a direct
  conversation whose peer's time zone differs from mine, append "· 5:41 pm
  there" (peer's current local time).
- Once I send, the conversation leaves Your turn.
- **Quiet day**: no New and no Your turn. Show the thermos and “That’s it for today.” Include the next due
  weekday and which conversations are due then, and a "Last week" row of recent
  waffles to rewatch.
- A waffle is **seen** once it has played to the end or the viewer moved past it.
- Show anyone's local time only when their time zone differs from mine.

## Screens

Signed out:

1. **Welcome**: thermos and Sippy wordmark, tagline, **Sign in**, **Create an account**, "How accounts work".
2. **Sign in**: one handle field (`@` prefix), helper text, **Continue** runs the
   existing sign-in. Busy and errors inline, no alerts.
3. **Create an account**: Eurosky ("Hosted in Europe") then Bluesky ("The
   largest provider"); each opens the provider's sign-up page in the system
   browser (Eurosky `https://portal.eurosky.tech/create-account`, Bluesky `https://bsky.app`; keep
   both URLs as constants in one place). "Already have one somewhere else? Sign
   in" link.
4. **How accounts work**: a sheet reachable from 1-3, four numbered points
   (copy in `design/sketches/welcome.html`), **Got it**.

Signed in: two tabs, **Today** and **Friends**.

The Today pilot uses paper, moss actions and a labeled honey New badge in both appearances. Welcome uses the same palette. Player controls keep their existing colors. Waffle remains the installed name during the pilot.

5. **Today**: Sippy wordmark, date and weekday, my avatar top right (opens
   Settings). "New" horizontal row of portrait thumbnails with a honey ring
   (iOS) or dot (Android), sender name, group name, duration. "Your turn" list
   rows with a **Record** button. Quiet day state as above. Tapping a New
   thumbnail opens the Player for that conversation's unseen waffles.
6. **Friends**: one row per conversation (avatar or stacked avatars, name,
   "Wednesdays · N weeks" / "Wed & Sun · 5 people", latest thumbnail). A "+"
   button opens an "Invite" sheet: start a 1:1 by handle or DID through the
   core's `StartDirect` (reopening the existing conversation when there is
   one), or paste a shared conversation invite link and accept it through the
   core's `Accept`. Busy state and errors stay inline; success opens the
   returned conversation; a conversation's share action sends its invite link
   through the system share sheet.
7. **Conversation** (push from Friends): header avatar, name, "Every Wednesday"
   (plus "· 5:41 pm in Hong Kong" for a direct peer in another zone). A share
   action hands out the conversation space URI as the invite link. Rounds,
   newest first, labelled "This week" or the date. Direct: theirs and mine side
   by side; mine is a dashed "Your turn" tile (tap to record) when due and
   missing. Group: a row of everyone's waffles for that round. Tapping a waffle
   opens the Player for just that waffle.
8. **Settings** (from the avatar; sheet on iOS, screen on Android): profile row
   (opens Profile); Notifications: "Waffle day reminder" switch, "Remind me at"
   time, "New waffles" switch (stored only); Watching: "Pause while I type"
   (default off); Account: provider host, **Sign out** (real).
9. **Profile**: a "Use your Bluesky profile?" card (**Use it** fills name
   "Robin", **Not now** hides it; remember the choice); photo with "Change
   photo" (system photo picker, stored locally); display name field; handle
   (read-only, from the session if known); Time zone: "Set automatically"
   switch (on = device zone) or a searchable picker of zone identifiers, and the
   footer "Friends see your local time next to your waffles."

Media (round 1b):

10. **Player**: full screen, black, plays on open, no system controls. Tap
    toggles pause. Segment progress bar for several waffles; sender avatar,
    name and "8:10 am their time" (only if the zone differs) and close X.
    At the bottom a notes field: each submitted line is added above the field
    with the playback time ("0:09 wait is that the new flat??"). With "Pause while
    I type" on, focusing the field pauses and leaving it resumes. Copy icon in
    the field copies all notes.
11. **After** (when the last waffle ends, or the user closes with notes): the
    last frame dimmed, a sheet "Your notes for Anna" (group: "Your notes", each
    line prefixed with the sender's name when there are several senders) with
    **Copy** (plain lines "0:09 text") and **Share** (system share sheet),
    **Record yours for Anna** when it is my turn there, and a "Next · Leo,
    Climbing crew" chip when other New waffles remain. Nothing autoplays.
    Notes are discarded when this closes.
12. **Record**: front camera full screen, close X, a non-interactive chip
    ("Anna · 5:43 pm there", or the group name), elapsed timer "0:42" that
    turns honey after 2:00 (a target, not a limit; recording continues; the only
    hard stop is ~100 minutes, `spec/media.md`), shutter (tap start/stop), flip
    camera. Then **Review**: loops the
    clip with **Retake** and **Send**. Send adds it to the store as my waffle
    now and returns to Today. Camera or mic denied, or no camera (simulator):
    an inline message on the screen, with a button to open system settings when
    denied. Record per `spec/media.md` "Recording": HEVC, ≤ 720p, ≤ 30 fps,
    ≤ 2.5 Mbps, AAC 64 kbps, aspect ratio kept. Segmenting and encryption come
    later with upload.

## Polish (round 1c)

- **Buttons have depth, not glass.** Primary and record buttons: a subtle
  vertical gradient (about 8% lighter at the top), a 1 px inner highlight on the
  top edge, a soft shadow (y 2-3, blur 8, 15-20% opacity of the button colour),
  and press feedback (scale to 0.97 with a spring; iOS light haptic). Secondary
  buttons: the same shape with a hairline border and a faint shadow. One shared
  button style per platform, used everywhere.
- **Type.** iOS: system font, large titles tracking -0.5. Android: a custom
  Material 3 `Typography` with letter spacing 0 for body and label styles and
  slightly negative for display/headline/title, so text is not airy.
- **Brand colour on Android.** No dynamic colour: always the honey scheme.
- **Insets.** Nothing sits under the status bar, the gesture bar or the
  navigation bar unless it is a full-bleed video; scrolling lists get bottom
  content padding so their last item clears the bar.

## Out of scope

Upload, encryption, the core API, notifications, group management, the logo,
final copy.

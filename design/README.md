# Design scratchpad

Rough UI sketches, not specs. Open the HTML files in `sketches/` in a browser.
The on-screen copy and the logo are placeholders and still to be rewritten.

## Decisions so far (2026-12-10)

- Two tabs. **Today** is where you watch and record. **Friends** is the
  archive (rewatch only). Settings opens from the avatar on Today.
- Today shows new waffles at the top and "your turn" conversations below. A
  conversation leaves the list once you have sent. On a day with nothing due,
  Today says when the next waffle is due.
- Nothing autoplays. After a waffle, a "Next" chip waits for a tap.
- Notes while watching: each line is stamped with the video time. The notes can
  be copied or shared out, and are thrown away when the player closes.
- Pausing the video while typing is a setting (default: keep playing).
- One recording goes to one conversation. If several people should get the same
  video, that is a group.
- Profiles have a photo, display name and **time zone**. If the user has a
  Bluesky profile, the app offers to import it. The time zone is used to show
  when a waffle was recorded in the sender's local time, and the friend's
  current local time on Today, in a conversation and while recording. Only
  show the friend's time when it differs from yours.
- Native per platform, no heavy glass. iOS: SwiftUI with a solid floating tab
  bar. Android: Material 3 Expressive (carousel, grouped lists, dynamic
  colour, navigation bar). Both use the same layout.
- One accent colour (honey) for new things; red only means record.
- First run: a welcome screen with **Sign in** and **Create an account**. Sign
  in takes an AT Protocol handle and hands off to the provider's OAuth page.
  Create an account links out to a provider's sign-up (Eurosky first, then
  Bluesky) and comes back to sign in. A "How accounts work" sheet, reachable
  from every step, explains the account model in a few plain points.

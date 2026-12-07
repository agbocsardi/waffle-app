# Waffle App — Continuation Plan

Picked up from the polish pass on 2026-06-13. Current state: backups, human-readable invites, auth flow, member list, video deletion, and copy-invite-code are all in.

## Next Up (high value, doable next session)

1. **Lazy-load videos / thumbnails**
   - Only load the first video automatically; others get a poster/tap-to-play.
   - Helps mobile data and scroll performance when a group has many waffles.

2. **Manual refresh + pull-to-refresh**
   - Add a refresh button on the conversation detail.
   - Consider pull-to-refresh for the home list and detail feed.
   - [x] DONE (2026-06-18): pull-to-refresh + a Refresh button on both home and conversation views, sharing one `refresh()`.

3. **"New" indicators for unwatched videos**
   - Track last-seen timestamp per user/conversation.
   - Show a dot or "New" label on videos uploaded after that time.
   - [x] DONE (2026-06-18)

4. **Invite code rotation**
   - Add `POST /api/conversations/{id}/rotate-invite` (owner only).
   - Update the displayed code and invalidate old invite links.

5. **Rate-limit join attempts**
   - Protect against brute-force guessing of invite codes.
   - Per-IP or global bucket for `/api/conversations/join`.

## Medium-term polish

6. **Leave / rename group**
   - Allow a user to leave a conversation.
   - Allow the creator to rename the group.

7. **Remove members**
   - Creator can remove a member from the group.

8. **Video duration and better metadata**
   - Extract duration during transcoding or upload.
   - Show it in the feed alongside uploader/time.

9. **Owner / admin role**
   - Add `role` to members table (`owner`, `member`).
   - Restrict rotate-invite, rename, remove-member to owner.

10. **Push notifications (PWA)**
    - Notify members when a new waffle is uploaded.
    - Requires service worker push subscription and a backend trigger.

## Dev / ops

11. **Add Quadlet example**
    - We have systemd units; add a Podman Quadlet variant for rootless container deployment.

12. **Health endpoint**
    - Add `GET /api/health` for monitoring: DB reachable, videos dir writable.

13. **Frontend tests**
    - Add basic JS unit tests or Rodney-based E2E smoke tests.

14. **Fixture improvements**
    - Add a script to seed a dev database with users, groups, and videos for quick UI testing.

---

When resuming, run `go test ./...` and check Rodney screenshots on `390x844` before committing.


## ATProto Spaces Backend (`atproto-spaces` branch — 2026-12-06)

- [x] **Phase 1 (Core ATProto Spaces packages, stdlib-only):** `internal/atproto/{transport,httpsig,identity,spaces}` + `internal/blobcache` (verified disk cache, singleflight, Range `206` serving) + live Snowglobe cross-PDS test against `uhl`.
- [x] **Phase 2 (Live server wiring & UI):** `internal/atproto/session` (AES-256-GCM sealed tokens), `internal/atbackend` (separate `waffle_atp_session` cookie, conversations/invites, ffmpeg→PDS upload pipeline, auth-before-cache scoped Range proxy), `web/` ATProto UI + boot config, live Snowglobe E2E (`TestSnowglobeE2E`).
- [x] **Phase 3 (OAuth 2.0 + DPoP & Published Video Deletion):** `internal/atproto/dpop` (RFC 9449 ES256), `internal/atproto/oauth` (PAR, PKCE S256, anti-mix-up checks, loopback & public client metadata, refresh), `com.atproto.space.deleteRecord` + watermarked chunked upstream pruning, `web/` OAuth login UI + SW `/oauth/` bypass (`v18`), full Gemini 4 Neon audits & fixes.
- [x] **Phase 4 (Confidential OAuth, Ops Hardening & Video Duration):**
  - Confidential OAuth client (`private_key_jwt` + `GET /oauth/jwks.json` + `WAFFLE_OAUTH_CLIENT_KEY` + RFC 7638 `kid` + fresh `jti` on DPoP nonce retry + exact issuer matching + `invalid_client` non-wiping refresh).
  - Ops hardening (`GET /api/health` on both backends, `internal/clientip` + `WAFFLE_TRUSTED_PROXIES` for Caddy, `idx_atp_sessions_exp` + startup/hourly `PurgeExpiredATPSessions`, graceful HTTP + queue + purge shutdown, `DEPLOYMENT.md` & `README.md` docs).
  - Video duration extraction (`ffprobe` -> `VideoRecord.DurationMs` with forgiving unmarshal + `atp_videos.duration_ms` + `.duration-pill` in `web/app.js`, SW `v19`), full Gemini 4 Neon audit & fixes.
- [x] **Phase 5 — Performance & Storage Efficiency Pass (Playback, Uploading & Storage):**
  - **Watching / playback:** tap-to-play poster cards (`renderVideoMedia`, zero `<video>` until tap, synchronous iOS `play()`), keyed non-destructive DOM reconciliation (fixes polling destroying active playback), `Cache-Control: private, no-cache` + strong `ETag`/`304` on both backends (preserves immediate revocation while caching media locally), CID `?v=` cache-busting on ATProto media URLs, exclusive single-video playback.
  - **Uploading / transcoding:** shared `internal/media` package fixing portrait scaling (`1280x720`/`720x1280` orientation-aware box, even dimensions, High 4.0, CRF 24, `veryfast`, 30fps cap, `-g 60`, 96k AAC, metadata/chapter strip), conservative `-c copy` remux fast-path, short-clip `-ss 0` poster fallback, streaming multipart uploads (`MultipartReader`) with early non-member rejection, `<progress>` upload bar + 495 MiB client guard + 10m timeout.
  - **Storage & sync:** SQLite startup `videos.Recover` (resubmits pending, sweeps orphan/ready/error `original_*` and crashed `upload-*.part`), accurate transcoded `size_bytes` quota + `MarkVideoReady` delete-race cleanup, queue-full rollback, visibility-aware polling backoff (`3→5→10→15s`), SW `v21`.
- [x] **Phase 6 (`atgrp` Group-Host Integration):**
  - `internal/atproto/groups`: stdlib-only `atgrp` wire client (`DescribeHost`, `CreateGroup` with `joinPolicy: "approval"`, `CreateSpace` with `org.atgrp.policy`, `DeleteSpace`, `RequestJoin`, `AdmitMember`, `EjectMember`, `LeaveGroup`, `GetGroup`, PDS service-auth + ephemeral DPoP `getGroupAuth` + nonce propagation + `/oauth/revoke`).
  - `spaces.Client`: dual `at://` and `at:space/` URI parsing, exported `XRPC` & `ErrorFromResponse`.
  - `storage` + `config` + `atbackend`: additive `atp_conversations.group_did`, `WAFFLE_ATPROTO_GROUP_HOST` (opt-in, SQLite-safe), separate `withAccount` calls for `CreateGroup`/`CreateSpace`, retryable `JoinConversation` (request + admit + bounded compensation), self-leave via `org.atgrp.leaveGroup`, `503 group_host_unavailable` when host unset on existing group rows, `TestSnowglobeGroupConversation` E2E, full Gemini 4 Neon audit & fixes.
  - Note: live `atgrp` v0.6 group/space/membership/leave calls all verified `200 OK` against `uhl`; cross-PDS `getDelegationToken` awaits Snowglobe PDS upgrade from `spaces-alpha` v0.5.32 to Spaces v0.6.
- [x] **Live browser UX pass (2026-12-07):** walked the live ATProto/Snowglobe dev server at 390×844 (dev login → home → create → upload → poster → delete). Fixed: home header wrapping, empty status lines that left dead space, feed buried under member/manage panels (moved below the feed), duplicate duration pill, stale "Processing video…" after upload, invite pill/copy wrapping, long handles wrapping the video meta, home cards showing raw invite codes. SW `v22`. Tap-to-play verified on a real iPhone over `tailscale serve` HTTPS with dev login.
- [x] **SQLite backend removed (2026-12-07):** AT Protocol is the only backend. `WAFFLE_BACKEND`/`WAFFLE_UPLOAD_QUOTA_BYTES` gone, `WAFFLE_SECRET_KEY` now always required; legacy SQLite tables in old DBs are left alone.
- [x] **1:1 vs groups, handle invites (2026-12-07):** `atp_conversations.kind` (`group`/`direct`) with one 1:1 per DID pair (`direct_key`), `atp_invites` keyed by invitee DID (works for people who never signed in). Invite codes removed everywhere (table rebuilt to drop `invite_code`). API: create `{kind, title|handle}`, `POST/DELETE /api/conversations/{id}/invites`, `GET /api/invites`, `POST /api/invites/{id}/accept|decline`. 1:1s are named after the peer and have no rename/invite/member admin. Minimal UI: Invites panel, "Waffle with someone", "New group", owner "Add someone", share-sheet nudge for non-Waffle invitees. Verified live on Snowglobe (alice→bob 1:1 cross-PDS accept + upload; charlie group invite + accept) and `TestSnowglobeE2E`. SW `v23`.
- [ ] **Next:**
  - UI redesign pass (user is dreaming it up).
  - Notify invitees automatically (e.g. Bluesky DM via `transition:chat.bsky` + a Waffle sender account) instead of the manual share nudge.
  - Real-device iPhone standalone PWA OAuth redirect + cookie test.
  - Re-run `TestSnowglobeGroupConversation` end-to-end once Snowglobe ships a Spaces v0.6 PDS image.

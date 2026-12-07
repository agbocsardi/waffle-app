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
- [ ] **Phase 5:**
  - Optional `atgrp` (`gh.waffle.local.snowglobe.at`) group-host integration for group-owned Spaces independent of a single creator's PDS.
  - Real-device iPhone standalone PWA OAuth redirect + cookie test & deployment docs.
- [ ] **Performance & Storage Efficiency Pass (Playback, Uploading & Storage):**
  - **Watching / playback:** poster thumbnails (generated during transcode, stored alongside video or as small blob) + lazy-load / tap-to-play so feeds don't eagerly fetch every MP4; `preload="metadata"` vs `none`; immutable `Cache-Control` + `ETag`/`304` on CID-addressed video & poster streams; prefetching next/first unwatched video in `blobcache` on conversation open; instant seek via `-movflags +faststart` + tuned GOP/keyframe interval.
  - **Uploading / transcoding:** faststart + optimal H.264/AAC CRF/preset/maxrate & resolution/FPS cap (e.g. 720p30) for smallest Safari-compatible files with fast encode; hardware/thread tuning where available; skip redundant re-encode when input already meets profile (remux fast path); real upload progress bar (`XMLHttpRequest` upload progress) + optimistic local preview while transcoding/publishing.
  - **Storage efficiency:** `blobcache` size budget + LRU eviction tuning, cleanup of orphaned upload temp files, bounded SQLite WAL checkpointing, evaluating HEVC (`hvc1`) vs H.264 tradeoffs for iPhone/browser support.
  - **Network / sync:** conditional/incremental `ListRecords` sync (avoid redundant full rescans when unchanged), debounced/visibility-aware polling, gzip/brotli on JSON API responses.

# Wednesday Waffle TODO

## Checklist

- [x] Add authenticated video streaming/playback.
- [x] Redesign frontend around mobile conversation cards and feed.
- [x] Add PWA manifest, service worker, icons, and iOS meta tags.
- [x] Add `/api/me` and secure cookie config.
- [x] Add persistent sessions.
- [x] Add logout.
- [x] Add upload progress and transcoding status polling.
- [x] Improve FFmpeg output for iPhone/Safari.
- [x] Add bounded transcoding worker queue.
- [x] Add invite links and native share.
- [x] Add production config/env variables.
- [x] Add Caddy deployment docs.
- [x] Add Podman pod setup for Caddy-backed local/deployment testing.
- [x] Add Rodney-based mobile screenshot workflow.
- [x] Add backups.
- [x] Add rate limits.
- [x] Add quotas.
- [x] Add human-readable invite codes.
- [x] Improve record-vs-upload video picker UX.
- [x] Add loading/empty/error states across the app.
- [x] Add production service management docs, e.g. systemd/Quadlet.

## Log

### 2026-06-13

- Polished mobile frontend: subtle logout link, button loading states, friendlier empty states.
- Replaced single file picker with "Record" and "Choose" buttons (uses `capture="environment"`).
- Cleaner video cards with relative time and processing indicator.
- Added per-user upload rate limiting and storage quotas.
- Added `size_bytes` to the `videos` table.
- Added env vars `WAFFLE_UPLOAD_RATE_LIMIT`, `WAFFLE_UPLOAD_RATE_WINDOW`, and `WAFFLE_UPLOAD_QUOTA_BYTES`.
- Added bounded FFmpeg transcode queue (`internal/videos.Queue`) with configurable worker and buffer sizes.
- Uploads now submit to the queue and return HTTP 503 when the queue is full.
- Added env vars `WAFFLE_TRANSCODE_WORKERS` and `WAFFLE_TRANSCODE_QUEUE`.
- Replaced in-memory sessions with SQLite-backed persistent sessions using a `sessions` table.
- Added session expiry checks and a 30-day default cookie lifetime.
- Added `POST /api/logout` endpoint and frontend log-out button.
- Bumped service worker cache to v7 after changing `index.html` and `app.js`.
- Updated README with the logout endpoint.
- Added `internal/backup` package with SQLite `VACUUM INTO` snapshot and recursive videos copy.
- Added `cmd/backup` CLI for one-off backups.
- Added `WAFFLE_BACKUP_DIR` and `WAFFLE_BACKUP_RETENTION` config options.
- Backups are pruned to the configured retention count.
- Added backup/restore docs to `README.md` and `DEPLOYMENT.md`.
- Added example systemd service and timer units in `deploy/systemd/`.
- Marked backups and production service management docs complete.
- Added `internal/invitecodes` package using an embedded BIP39 word list.
- New conversations now get human-readable invite codes like `happy-blue-waffle`.
- Stored the word list in `internal/invitecodes/words.txt` so it ships with the repo.
- Updated README and SPECS invite code examples.
- Marked human-readable invite codes complete.
- Added `fixtures/generate.sh` for dummy test videos and ignored generated `fixtures/out/`.
- Polished auth screen: separate username field for creating groups, invite-code format hint, divider, input trimming, and inline validation.
- Added loading state during session restore to avoid auth-screen flash.
- Invite links (`?invite=code`) now work for logged-in users too.
- Added `GET /api/conversations/{id}/members` and member list in the detail view.
- Added `DELETE /api/videos/{id}` so uploaders can delete their own waffles.
- Added a "Copy Code" button next to the invite code.
- Added "Delete" buttons on videos uploaded by the current user.
- Improved `timeAgo` to show seconds.
- Bumped service worker cache to v9.

### 2026-06-12

- Created the implementation tracker.
- Added authenticated video streaming via `/api/videos/{id}/stream`.
- Added backend tests for ready-video range playback, forbidden non-member access, pending video conflicts, and stream URLs in video listings.
- Added simple frontend playback for ready videos.
- Added `/api/me` for reload state.
- Fixed first-time conversation creation so a new user can create a group without already being logged in.
- Replaced manual conversation ID entry with tappable conversation cards and selected-conversation upload.
- Added basic PWA manifest, service worker, and iOS app metadata/icons.
- Added upload progress and auto-refresh for pending/processing videos.
- Added SQLite foreign key enforcement, WAL, busy timeout, and useful indexes.
- Improved FFmpeg args for iPhone/Safari-compatible MP4 output.
- Added configurable secure cookies and env-based production config.
- Added shareable invite links using `?invite=code` and native share/copy fallback.
- Added `DEPLOYMENT.md` with the Caddy-based public hosting shape.
- Added `AGENTS.md` with project workflow rules.
- Used Rodney to inspect phone-sized UI states and completed a mobile-first visual polish pass.
- Added Podman pod setup with separate app and Caddy containers; tested locally at `http://127.0.0.1:8081`.
- Added `.gitignore` for local DB/video/Podman/Rodney data.
- New ideas added: persistent sessions, logout, human-readable invites, better record/upload UX, loading/error states, backups/rate limits/quotas, bounded FFmpeg queue, and production service management docs.
- Next: persistent sessions/logout, rate limits/quotas, and bounded FFmpeg worker queue.

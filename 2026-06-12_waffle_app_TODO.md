# Wednesday Waffle TODO

## Checklist

- [x] Add authenticated video streaming/playback.
- [x] Redesign frontend around mobile conversation cards and feed.
- [x] Add PWA manifest, service worker, icons, and iOS meta tags.
- [ ] Add `/api/me`, persistent sessions, logout, and secure cookie config.
- [ ] Add upload progress and transcoding status polling.
- [ ] Improve FFmpeg output for iPhone/Safari.
- [ ] Add bounded transcoding worker queue.
- [ ] Add invite links and native share.
- [ ] Add production config/env variables.
- [ ] Add Caddy deployment docs.
- [ ] Add backups, rate limits, and quotas before wider sharing.

## Log

### 2026-06-12

- Created the implementation tracker.
- Added authenticated video streaming via `/api/videos/{id}/stream`.
- Added backend tests for ready-video range playback, forbidden non-member access, pending video conflicts, and stream URLs in video listings.
- Added simple frontend playback for ready videos.
- Added `/api/me` for reload state.
- Fixed first-time conversation creation so a new user can create a group without already being logged in.
- Replaced manual conversation ID entry with tappable conversation cards and selected-conversation upload.
- Added basic PWA manifest, service worker, and iOS app metadata/icons.
- Next: upload progress/status polling and stronger session/security work.

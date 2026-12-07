# Wednesday Waffle

A lightweight webapp for hosting weekly short video check-ins between friends.
Accounts are AT Protocol (Bluesky) identities, and conversations and videos
live in AT Protocol spaces. A conversation is either a 1:1 with one other
person or a named group; people are added by handle and join by accepting the
invite.

## Prerequisites

- [Go 1.25+](https://go.dev/dl/)
- [FFmpeg](https://ffmpeg.org/) installed and on your `PATH`

```bash
# macOS
brew install go ffmpeg
```

## Running

The server refuses to start without `WAFFLE_SECRET_KEY`, which encrypts the AT
Protocol credentials it stores. Generate one for local development:

```bash
WAFFLE_ADDR=127.0.0.1:8080 \
  WAFFLE_SECRET_KEY="$(openssl rand -base64 32)" \
  go run ./cmd/server
```

Server starts on `http://127.0.0.1:8080`. A loopback `WAFFLE_ADDR` is what lets
the OAuth client run without a published HTTPS origin.

Environment variables:

- `WAFFLE_ADDR` — bind address (default `:8080`)
- `WAFFLE_DB` — SQLite path (default `./waffle.db`)
- `WAFFLE_VIDEOS_DIR` — transient upload and transcode scratch files (default `./videos`); published videos live in AT Protocol spaces
- `WAFFLE_SECURE_COOKIES` — set `true` when served over HTTPS
- `WAFFLE_SESSION_MAX_AGE` — session cookie lifetime in seconds (default 30 days)
- `WAFFLE_TRANSCODE_WORKERS` — max concurrent FFmpeg jobs (default `2`)
- `WAFFLE_TRANSCODE_QUEUE` — max queued transcode jobs (default `10`)
- `WAFFLE_UPLOAD_RATE_LIMIT` — max uploads per user per window (default `10`)
- `WAFFLE_UPLOAD_RATE_WINDOW` — rate-limit window in seconds (default `3600`)
- `WAFFLE_BACKUP_DIR` — directory for timestamped backups (empty disables backups)
- `WAFFLE_BACKUP_RETENTION` — number of backups to keep (default `7`)
- `WAFFLE_TRUSTED_PROXIES` — comma-separated IPs/CIDRs whose `X-Forwarded-For` header is believed, e.g. `127.0.0.1,::1` behind Caddy (default: trust nobody)

AT Protocol:

- `WAFFLE_SECRET_KEY` — base64 key encrypting stored AT Protocol credentials (exactly 32 bytes)
- `WAFFLE_PUBLIC_URL` — port-free HTTPS origin published as the OAuth client id
- `WAFFLE_OAUTH_CLIENT_KEY` — base64 PKCS#8 P-256 key making the OAuth client confidential (requires `WAFFLE_PUBLIC_URL`)
- `WAFFLE_ATPROTO_DEFAULT_PDS` — PDS origin suggested at sign-in
- `WAFFLE_ATPROTO_OAUTH_SCOPE` — requested OAuth scope
- `WAFFLE_ATPROTO_GROUP_HOST` — optional HTTPS origin of an atgrp group host; new conversations get a group-owned space instead of a personal one
- `WAFFLE_BLOB_CACHE_DIR` — on-disk blob cache directory (default `./blobcache`)
- `WAFFLE_BLOB_CACHE_MAX_BYTES` / `WAFFLE_BLOB_MAX_BYTES` — cache and single-blob budgets

See `DEPLOYMENT.md` for the OAuth client key one-liner and the health probe.

## Backups

Run a one-off backup:

```bash
go run ./cmd/backup
```

The command copies the SQLite database (via `VACUUM INTO`) and the videos directory into a timestamped folder under `WAFFLE_BACKUP_DIR`. Older backups are pruned to `WAFFLE_BACKUP_RETENTION` copies.

For production, schedule this command daily with cron or a systemd timer.

## Testing

```bash
go test ./...
```

---

## API Reference

### Health check

```bash
curl -fsS http://127.0.0.1:8080/api/health
# {"status":"ok","backend":"atproto"}
```

`GET /api/health` returns `200` when the database answers and every configured
directory accepts a write, and `503` with the failed component names otherwise
(`{"status":"degraded","backend":"...","failed":["database"]}`). The probe
creates and removes a temp file, so restrict the route to local monitoring when
publishing the app.

### Conversations, invites and members

All routes need a signed-in session (`waffle_atp_session` cookie from OAuth or
the dev password login).

| Route | Purpose |
| --- | --- |
| `GET /api/me` | Viewer, their conversations and pending invites |
| `POST /api/conversations` | `{"kind":"group","title":"Friends"}` creates a group; `{"kind":"direct","handle":"bob.bsky.social"}` starts a 1:1 (returns the existing 1:1 with `200` when there is one) |
| `GET /api/conversations` | Conversations with `kind`, unread count and, for a 1:1, `peer` (`did`, `handle`, `status`: `joined`/`invited`/`gone`) |
| `POST /api/conversations/{id}/invites` | Owner invites `{"handle":"..."}` into a group |
| `DELETE /api/conversations/{id}/invites/{did}` | Owner withdraws a pending invite |
| `GET /api/invites` | The viewer's pending invites |
| `POST /api/invites/{id}/accept` | Join the conversation (the owner must have a live session) |
| `POST /api/invites/{id}/decline` | Drop the invite |
| `GET /api/conversations/{id}/members` | Members plus pending invites (`role`: `owner`/`member`/`invited`) |
| `POST /api/conversations/{id}/rename` | Owner renames a group |
| `DELETE /api/conversations/{id}/members/{did}` | Leave, or the owner removes a member |
| `POST /api/conversations/{id}/seen` | Mark the feed seen |

Handles resolve through the handle's own `.well-known/atproto-did` or DNS TXT
record, so people who have never used Waffle can be invited: the invite waits
for their first sign-in.

### Videos

| Route | Purpose |
| --- | --- |
| `POST /api/upload` | multipart `conversation_id` then `file`; accepted with `202`, transcoded and published in the background |
| `GET /api/videos?conversation_id=<id>` | Feed |
| `GET /api/videos/{id}/stream`, `/poster` | Authenticated, range-capable media |
| `DELETE /api/videos/{id}` | Uploader deletes their own video |

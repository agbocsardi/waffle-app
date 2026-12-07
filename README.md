# Wednesday Waffle

A lightweight webapp for hosting weekly short video check-ins between friends.

## Prerequisites

- [Go 1.21+](https://go.dev/dl/) (tested with 1.26)
- [FFmpeg](https://ffmpeg.org/) installed and on your `PATH`

```bash
# macOS
brew install go ffmpeg
```

## Running

```bash
go run ./cmd/server
```

Server starts on `http://localhost:8080`.

Environment variables:

- `WAFFLE_ADDR` — bind address (default `:8080`)
- `WAFFLE_DB` — SQLite path (default `./waffle.db`)
- `WAFFLE_VIDEOS_DIR` — uploaded video storage (default `./videos`)
- `WAFFLE_PUBLIC_URL` — public URL for invite links
- `WAFFLE_SECURE_COOKIES` — set `true` when served over HTTPS
- `WAFFLE_SESSION_MAX_AGE` — session cookie lifetime in seconds (default 30 days)
- `WAFFLE_TRANSCODE_WORKERS` — max concurrent FFmpeg jobs (default `2`)
- `WAFFLE_TRANSCODE_QUEUE` — max queued transcode jobs (default `10`)
- `WAFFLE_UPLOAD_RATE_LIMIT` — max uploads per user per window (default `10`)
- `WAFFLE_UPLOAD_RATE_WINDOW` — rate-limit window in seconds (default `3600`)
- `WAFFLE_UPLOAD_QUOTA_BYTES` — per-user total storage quota in bytes (default `1073741824`, 1 GB)
- `WAFFLE_BACKUP_DIR` — directory for timestamped backups (empty disables backups)
- `WAFFLE_BACKUP_RETENTION` — number of backups to keep (default `7`)
- `WAFFLE_TRUSTED_PROXIES` — comma-separated IPs/CIDRs whose `X-Forwarded-For` header is believed, e.g. `127.0.0.1,::1` behind Caddy (default: trust nobody)

AT Protocol backend only:

- `WAFFLE_BACKEND=atproto` — serve conversations and videos from AT Protocol spaces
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
# {"status":"ok","backend":"sqlite"}
```

`GET /api/health` returns `200` when the database answers and every configured
directory accepts a write, and `503` with the failed component names otherwise
(`{"status":"degraded","backend":"...","failed":["database"]}`). The probe
creates and removes a temp file, so restrict the route to local monitoring when
publishing the app.

### Join a conversation
Creates a session for the user if the invite code is valid.

```bash
POST /api/conversations/join
Content-Type: application/json

{ "invite_code": "happy-blue-waffle", "username": "alice" }
```

Response sets a `waffle_session` cookie used for all subsequent requests.

---

### Create a conversation
Requires authentication. The creator is automatically added as a member.

```bash
POST /api/conversations
Content-Type: application/json

{ "name": "College Friends" }
```

Response:
```json
{ "id": "...", "invite_code": "happy-blue-waffle", "name": "College Friends" }
```

---

### List your conversations

```bash
GET /api/conversations
```

---

### Log out

```bash
POST /api/logout
```

Clears the `waffle_session` cookie and invalidates the session on the server.

---

### Upload a video

```bash
POST /api/upload
Content-Type: multipart/form-data

fields:
  - file            (video file, supported: .mp4 .mov .avi .mkv)
  - conversation_id (string)
```

Upload is accepted immediately (HTTP 202). Transcoding to 720p MP4 happens in the background with up to 3 retries. Original file is deleted only after successful transcoding.

---

### List conversation members

```bash
GET /api/conversations/<id>/members
```

Response:
```json
["alice", "bob"]
```

---

### Delete a video

```bash
DELETE /api/videos/<id>
```

Only the uploader can delete their own video.

---

### List videos in a conversation

```bash
GET /api/videos?conversation_id=<id>
```

Response:
```json
[
  {
    "id": "...",
    "uploader": "alice",
    "status": "ready",
    "uploaded_at": "2026-02-20T12:00:00Z"
  }
]
```

Video statuses: `pending`, `ready`, `error`.

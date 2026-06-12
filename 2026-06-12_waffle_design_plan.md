# Wednesday Waffle Design & Deployment Plan

## Goal

Make Wednesday Waffle feel good for friends on phones, especially iPhone, while safely exposing it on a public HTTPS subdomain like:

```text
https://waffle.example.com
```

This MacBook is the development machine only. The public deployment should happen later on a separate always-on server/VPS/home server. Friends should eventually only need a normal browser URL.

## Target Architecture

```text
Friend's iPhone/browser
  ↓ HTTPS
waffle.example.com
  ↓ DNS points the name to the deployment server
Deployment server / VPS / home-server tunnel
  ↓ Caddy reverse proxy, public front door
127.0.0.1:8080 Go app, private back room
  ↓
SQLite database + local video storage
```

Plain-English pieces:

- **DNS**: the internet phonebook. It tells browsers where `waffle.example.com` lives.
- **Caddy**: a free program installed on the server. It is the public front door.
- **Reverse proxy**: Caddy receives public HTTPS traffic, then forwards it privately to the Go app.
- **Go app**: should not be directly exposed. It should listen only on localhost.

Caddy is not a paid service. It is free/open-source server software. The things that may cost money are the domain name and the deployment server.

Docker is parked for now. It can be useful later, but it is not required for the first secure deployment design.

## Secure Web Exposure Plan

### 1. Subdomain and DNS

Create a DNS record for the app:

```text
waffle.example.com → server public IP
```

Options:

- VPS: use an `A` record pointing to the VPS IP.
- Home server: use Cloudflare Tunnel, Tailscale Funnel, or a similar tunnel so the home network does not need open inbound ports.
- Platform deployment: use a `CNAME` to the provider-assigned hostname.

### 2. HTTPS/TLS

Use automatic TLS with Let's Encrypt. Caddy is the simplest option and is free to install on the deployment server.

Example Caddyfile:

```caddyfile
waffle.example.com {
    reverse_proxy 127.0.0.1:8080

    encode zstd gzip

    header {
        Strict-Transport-Security "max-age=31536000; includeSubDomains"
        X-Content-Type-Options "nosniff"
        X-Frame-Options "DENY"
        Referrer-Policy "same-origin"
    }

    request_body {
        max_size 600MB
    }
}
```

TLS is required for:

- secure cookies
- iPhone PWA install behavior
- camera/media APIs
- general privacy

### 3. App binding and firewall

The Go server should listen only on localhost in production:

```text
127.0.0.1:8080
```

Only ports 80 and 443 should be public, and those should go to Caddy. The SQLite database and video files should never be directly web-accessible.

On the MacBook during development, local access is fine. Do not treat the MacBook as the final public server.

### 4. Secure cookies and sessions

Current sessions are in memory. This should change before public deployment.

Recommended changes:

- persist sessions in SQLite, or use signed secure cookies
- add session expiration
- add logout
- set cookie flags:

```go
HttpOnly: true
Secure: true
SameSite: http.SameSiteLaxMode
Path: "/"
```

Also add:

```http
GET /api/me
```

So the frontend can restore login state after refresh or PWA reopen.

### 5. Authentication model

Invite-code-only access is okay for a small friend app, but it is not strong security if links leak.

Minimum public-safe model:

- invite links are long/random enough
- rate-limit join attempts
- allow invite rotation/regeneration
- show member list
- allow removing members later

Better future model:

- magic-link login
- passkeys
- simple per-user PIN/password

### 6. Video privacy

Videos should not be served by a static `/videos` file server.

Add authenticated video routes:

```http
GET /api/videos/{id}/stream
DELETE /api/videos/{id}
```

Each route must verify that the current user belongs to the video's conversation.

The stream route should support HTTP range requests so iPhone Safari can play and scrub videos smoothly.

### 7. Upload safety

Because uploads are public-facing, protect the server from abuse:

- keep max upload size
- enforce reverse proxy body-size limits
- validate file extension and MIME/content type
- add per-user or per-conversation quotas
- add rate limits
- run FFmpeg with timeouts
- limit concurrent transcodes
- do not let uploaded filenames control filesystem paths

### 8. FFmpeg hardening and iPhone compatibility

Improve transcoding output for Safari/iPhone:

```bash
ffmpeg -i input \
  -vf "scale='min(1280,iw)':-2" \
  -c:v libx264 \
  -profile:v baseline \
  -level 3.1 \
  -pix_fmt yuv420p \
  -c:a aac \
  -movflags +faststart \
  output.mp4
```

Also run FFmpeg through a bounded worker queue instead of spawning unlimited goroutines.

### 9. Backups and recovery

Back up:

- `waffle.db`
- `videos/`
- app config/env file

Use daily automated backups before inviting friends.

For SQLite, enable WAL mode and use proper backup commands or stop the app briefly during backups.

### 10. Production config

Move hardcoded values to environment variables:

```bash
WAFFLE_ADDR=127.0.0.1:8080
WAFFLE_DB=/var/lib/waffle/waffle.db
WAFFLE_VIDEOS_DIR=/var/lib/waffle/videos
WAFFLE_PUBLIC_URL=https://waffle.example.com
WAFFLE_SECURE_COOKIES=true
```

## Functionality Improvements

### Priority 1: Real video playback

Add an authenticated video streaming endpoint and render videos in the feed with:

```html
<video controls playsinline preload="metadata"></video>
```

This is the biggest missing feature right now.

### Priority 2: Mobile-first conversation UI

Replace manual conversation ID entry with a real flow:

```text
Home
  Conversation cards

Conversation detail
  Invite/share button
  Upload/record video
  Feed of videos
```

Users should never need to copy/paste internal conversation IDs.

### Priority 3: PWA support

Add:

- `manifest.webmanifest`
- service worker
- app icons
- iOS meta tags
- theme color
- install-friendly layout

The service worker should cache the app shell, not private videos.

### Priority 4: Upload progress and processing state

Current upload UX uses alerts. Replace with:

- upload progress bar
- pending/processing cards
- auto-refresh while transcoding
- clear error state
- retry option

### Priority 5: Persistent login

Add `/api/me` and persistent sessions so the PWA works after refresh, app close, or server restart.

### Priority 6: Transcoding queue

Replace one goroutine per upload with a bounded queue:

- max 1–2 concurrent FFmpeg jobs
- statuses: `pending`, `processing`, `ready`, `error`
- retry failed jobs
- resume pending jobs on app startup

### Priority 7: Better invite sharing

Use shareable invite links:

```text
https://waffle.example.com/join/abc123
```

On iPhone, use native sharing when available:

```js
navigator.share({ title: "Join my Waffle", url })
```

Fallback to copy-to-clipboard.

### Priority 8: Database and efficiency

Add SQLite production settings:

```sql
PRAGMA journal_mode = WAL;
PRAGMA busy_timeout = 5000;
PRAGMA foreign_keys = ON;
```

Add indexes:

```sql
CREATE INDEX IF NOT EXISTS idx_members_username
ON members(username);

CREATE INDEX IF NOT EXISTS idx_videos_conversation_uploaded
ON videos(conversation_id, uploaded_at DESC);
```

## Suggested Build Order

1. Add authenticated video streaming/playback.
2. Redesign the frontend around mobile conversation cards and feed pages.
3. Add PWA manifest, service worker, icons, and iOS meta tags.
4. Add `/api/me`, persistent sessions, logout, and secure cookie config.
5. Add upload progress and transcoding status polling.
6. Improve FFmpeg output for iPhone/Safari.
7. Add bounded transcoding worker queue.
8. Add invite links and native share.
9. Add production config/env variables.
10. Add Caddy deployment docs for `waffle.example.com`.
11. Choose the actual deployment server.
12. Add backups, rate limits, and quotas before wider sharing.

## Minimum Before Friends Use It Publicly

Do these before sending the link around:

- HTTPS with a real certificate through Caddy
- app bound to localhost behind Caddy
- secure cookies
- persistent sessions or signed cookies
- authenticated video streaming, not static public files
- upload size/rate limits
- FFmpeg timeout and concurrency limits
- daily backups
- basic PWA install support

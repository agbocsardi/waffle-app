# Wednesday Waffle Deployment Notes

This MacBook is for development. Deploy publicly on an always-on server/VPS/home server.

## Recommended shape

```text
Internet
  ↓ HTTPS
waffle.example.com
  ↓
Caddy on ports 80/443
  ↓ private localhost
Waffle app on 127.0.0.1:8080
  ↓
SQLite + videos directory
```

## DNS

Create a DNS record for the chosen subdomain:

```text
waffle.example.com → deployment server public IP
```

DNS only points the name at the server. Caddy handles HTTPS.

## App environment

Example production env:

```bash
export WAFFLE_ADDR=127.0.0.1:8080
export WAFFLE_DB=/var/lib/waffle/waffle.db
export WAFFLE_VIDEOS_DIR=/var/lib/waffle/videos
export WAFFLE_PUBLIC_URL=https://waffle.example.com
export WAFFLE_SECURE_COOKIES=true
export WAFFLE_SESSION_MAX_AGE=2592000
export WAFFLE_TRANSCODE_WORKERS=2
export WAFFLE_TRANSCODE_QUEUE=10
export WAFFLE_UPLOAD_RATE_LIMIT=10
export WAFFLE_UPLOAD_RATE_WINDOW=3600
export WAFFLE_UPLOAD_QUOTA_BYTES=1073741824
export WAFFLE_BACKUP_DIR=/var/lib/waffle/backups
export WAFFLE_BACKUP_RETENTION=7
export WAFFLE_TRUSTED_PROXIES=127.0.0.1,::1
```

`WAFFLE_TRUSTED_PROXIES` names the proxies whose `X-Forwarded-For` header the
app believes, so login rate limiting sees the real client address instead of
Caddy's. Behind Caddy on the same host that is `127.0.0.1,::1`. Leave it unset
when the app is reachable directly: anyone who can reach the app could
then spoof the header and dodge rate limits.

Run the app behind Caddy, not directly on the public internet.

### AT Protocol backend

The AT Protocol backend (`WAFFLE_BACKEND=atproto`) needs extra settings:

```bash
export WAFFLE_BACKEND=atproto
export WAFFLE_SECRET_KEY=$(head -c 32 /dev/urandom | base64)
export WAFFLE_PUBLIC_URL=https://waffle.example.com
export WAFFLE_OAUTH_CLIENT_KEY=...
export WAFFLE_BLOB_CACHE_DIR=/var/lib/waffle/blobcache
export WAFFLE_ATPROTO_DEFAULT_PDS=https://pds.example.com
```

`WAFFLE_OAUTH_CLIENT_KEY` makes the OAuth client confidential (it signs
`private_key_jwt` assertions instead of relying on a public client id). Generate
a P-256 key and encode its PKCS#8 DER form as standard base64:

```bash
openssl genpkey -algorithm EC -pkeyopt ec_paramgen_curve:P-256 \
  | openssl pkcs8 -topk8 -nocrypt -outform DER \
  | base64 | tr -d '\n'
```

Notes:

- A confidential client needs a published metadata document, so the key requires
  `WAFFLE_PUBLIC_URL`; a loopback-only development server cannot use one.
- The server clock must be roughly in sync (NTP), because the client assertion is
  time-bounded and authorization servers reject skewed clocks.
- Setting, removing, or replacing this single key invalidates existing OAuth
  refresh tokens: every signed-in AT Protocol user has to sign in again.

The backend also purges expired browser sessions at startup and hourly, and
requires `WAFFLE_SECRET_KEY` to decode to exactly 32 bytes.

#### Group host (optional)

Setting `WAFFLE_ATPROTO_GROUP_HOST` to an `https` origin (e.g.
`https://groups.example.com`) opts into group-owned conversations. Leave it
unset to keep the default personal-Space behaviour.

- The group host applies only to conversations created while it is set.
  Existing conversations are untouched, and changing or removing the setting
  does not migrate group-backed rows: their videos and members stay where they
  are. If the group host is removed, membership changes on those rows fail with
  `503`.
- The conversation owner must be signed in to admit new members through the
  invite link or to eject members. Members can leave on their own with
  `org.atgrp.leaveGroup` even when the owner's session is stale.
- If group creation succeeds but space creation fails afterwards, the orphaned
  group DID is written to the log for manual cleanup.
- `atgrp` v0.6 mints `at:space/<did>/<type>/<skey>` space URIs; cross-PDS video
  reading and writing in a group-owned space requires member PDSes that support
  Spaces v0.6 (older `spaces-alpha` v0.5 PDSes only accept `at://<did>/space/...`
  URIs).

## Caddyfile

```caddyfile
waffle.example.com {
    # The health probe writes a temp file per request, so keep it internal.
    @health path /api/health
    handle @health {
        @external not remote_ip private_ranges
        respond @external "forbidden" 403
        reverse_proxy 127.0.0.1:8080
    }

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

## Health check

`GET /api/health` reports whether the app can serve traffic:

```bash
curl -fsS http://127.0.0.1:8080/api/health
# {"status":"ok","backend":"sqlite"}
```

It answers `200` when the database returns from a `SELECT 1` and every configured
directory accepts a temp-file write; otherwise `503` with the failed component
names, e.g. `{"status":"degraded","backend":"atproto","failed":["blob_cache_dir"]}`.
Paths and error text never appear in the body.

Because each request probes with a small write, restrict the route: let Caddy
answer only internal/private addresses (see the Caddyfile above) rather than
exposing it to the public internet. Monitoring on the host can poll
`http://127.0.0.1:8080/api/health` directly.

## Firewall

Only ports `80` and `443` should be public. The app port, database, and videos directory should not be public.

## Backups

Automated backups are built in. Set `WAFFLE_BACKUP_DIR` and run:

```bash
go run ./cmd/backup
```

This creates a timestamped folder like `backups/backup_20260613_090000/` containing:

- `waffle.db` — a consistent SQLite snapshot created with `VACUUM INTO`
- `videos/` — a copy of the videos directory

Older backups are pruned to `WAFFLE_BACKUP_RETENTION` copies.

Schedule the command daily. Example cron entry:

```cron
0 3 * * * cd /opt/waffle && /opt/waffle/waffle-backup >> /var/log/waffle-backup.log 2>&1
```

Make sure the cron environment includes the same `WAFFLE_*` variables as the running app, or source them from `/etc/waffle/env`.

### Restore

1. Stop the app.
2. Pick the backup directory to restore, e.g. `backups/backup_20260613_090000/`.
3. Replace the live database and videos:

   ```bash
   sudo systemctl stop waffle
   cp backups/backup_20260613_090000/waffle.db /var/lib/waffle/waffle.db
   rm -rf /var/lib/waffle/videos
   cp -a backups/backup_20260613_090000/videos /var/lib/waffle/videos
   sudo systemctl start waffle
   ```

Also back up the app environment/config file separately.

## Before sharing widely

Still recommended before broader use:

- persistent sessions or signed cookies (done)
- logout (done)
- rate limits (done)
- storage quotas (done)
- bounded FFmpeg worker queue (done)
- daily backups (done)

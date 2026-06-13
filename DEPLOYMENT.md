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
```

Run the app behind Caddy, not directly on the public internet.

## Caddyfile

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

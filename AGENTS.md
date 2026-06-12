# Waffle App Agent Rules

These rules apply when working in this repository.

## Workflow

- Keep responses brief.
- Check `git status --short` before making changes.
- Use small, atomic commits.
- Commit only files touched for that change.
- Commit messages should capture the brief “why” behind the change.
- Keep the working tree clean between tasks when practical.
- Update the project TODO/log file when completing meaningful chunks.

## Testing

- Use red-green TDD as much as practical for backend behavior.
- Write failing tests first for new Go behavior.
- Run `go test ./...` before committing code changes.
- For frontend-only visual/CSS changes, run existing tests and use visual inspection.

## Mobile UI Testing

- Use `uvx rodney` for phone-sized browser screenshots instead of guessing.
- Preferred screenshot viewport: `390x844` for iPhone-like checks.
- Use Rodney to inspect logged-out, home, and conversation-detail states.
- Remove `.rodney/` before committing.
- Bump the service worker cache name when changing cached frontend assets.

Useful Rodney flow:

```bash
uvx rodney start --local
uvx rodney open http://127.0.0.1:8080
uvx rodney screenshot -w 390 -h 844 /tmp/waffle-ui.png
uvx rodney stop
rm -rf .rodney
```

## Dev LAN Deployment

- This MacBook is for development only.
- For iPhone LAN testing, run the app in tmux on `0.0.0.0:8080`.
- Use temporary dev data unless intentionally testing persistence.

Example:

```bash
mkdir -p /tmp/waffle-dev/videos
WAFFLE_ADDR=0.0.0.0:8080 \
WAFFLE_DB=/tmp/waffle-dev/waffle.db \
WAFFLE_VIDEOS_DIR=/tmp/waffle-dev/videos \
WAFFLE_SECURE_COOKIES=false \
tmux new-session -d -s waffle-dev 'go run ./cmd/server'
```

Monitor:

```bash
tmux capture-pane -t waffle-dev -p -S -120
tmux attach -t waffle-dev
```

## Production Direction

- Public deployment should happen on a separate always-on server/VPS/home server.
- Use Caddy as the public HTTPS front door.
- The Go app should bind to localhost in production, e.g. `127.0.0.1:8080`.
- Do not expose the SQLite DB or videos directory directly.
- Docker is parked for now; not required for the current deployment plan.

## Frontend/Product Principles

- Design mobile-first, especially for iPhone Safari/PWA use.
- Avoid browser `alert()` for normal app feedback; prefer inline status messages.
- Avoid trapping users in a conversation; provide a clear home/dashboard and back navigation.
- Do not require users to copy/paste internal conversation IDs.
- Use shareable invite links and native share/copy fallback.
- Keep inputs at `16px` or larger to avoid iPhone auto-zoom.
- Preserve video aspect ratio with `height: auto` and `object-fit: contain`.

## Backend/Product Principles

- Videos must be served through authenticated routes, not direct static file access.
- Support HTTP range requests for iPhone video playback.
- Keep uploads bounded by size and eventually by rate/quota.
- FFmpeg output should be Safari/iPhone-compatible.
- Prefer environment variables for deployment config.
- SQLite should use WAL, busy timeout, foreign keys, and useful indexes.

## Python/Tooling

- Use `uv`/`uvx` for Python tools.
- Do not use `pip install` directly.

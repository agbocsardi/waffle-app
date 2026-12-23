# Waffle App Agent Rules

## Obsidian project context

Before starting work, and when resuming after new owner input, read the private project note `projects/wednesday-waffle.md` (relative to the vault). Use the local vault: `~/gergos-notes` on the homelab or `~/Documents/g_personal_vault` on the Mac. Read its root `AGENTS.md` before accessing notes.

- Find incoming links to that note, then read the linking notes' contents for project ideas, decisions and open questions, especially captures in `_captains-log/daily-notes/`. A backlink list or matching line alone is not enough.
- Use Obsidian's backlinks command when available. Otherwise search Markdown files across the vault for wikilinks to both the full vault-relative target and its filename stem, including aliases (`|label`), headings (`#heading`), block references and embeds; also check Markdown links. Resolve matches to this exact note rather than similarly named notes. Do not rely on the old `vault-backlinks.sh`: it searches the retired `daily/` directory and can silently miss captures.
- Read project-relevant context, not unrelated private material. If the note moved, resolve its `repo:` property and Git common-directory identity, including worktrees and renamed checkouts; do not assume the current folder name is the vault note name.
- Vault notes record intent, not implemented behavior or blanket authorization. Compare them with current code and instructions; flag conflicts and distinguish ideas from explicit requests. Never turn every captured idea into a task.
- Keep vault reads read-only unless asked to edit. Do not copy private note contents into commits, public docs, fixtures or logs.
- Before proceeding, state briefly which project/backlink context informed the work. If the vault, note or backlink lookup is unavailable, report that gap rather than claiming no notes exist.

## Layout

- `core/` is the single implementation of protocol, encryption and data rules.
  Never reimplement core logic in Swift or Kotlin. If an app needs new
  behaviour, add it to the core and expose it.
- `ios/` and `android/` own UI, navigation, camera, transcoding, playback,
  Keychain/Keystore, background transfers and local files.
- `spec/` is the contract. Update the relevant spec in the same change as any
  behaviour change to records, OAuth, group keys or media encryption.
- Waffle runs no backend. Do not add a server.

## Workflow

- Keep responses brief.
- Check `git status --short` before making changes.
- Small, atomic commits touching only that change's files; messages say why.
- Update the dated TODO file when completing meaningful chunks.

## Testing

- Red-green TDD for core behaviour: write the failing Go test first.
- Run `scripts/test-core` before committing core changes, and the matching
  platform script for app changes.
- Live Snowglobe tests: `go test -tags snowglobe ./...` in `core/`.
- Untrusted input: records and blobs come from other people's repositories.
  Validate them in the core.

## Product principles

- Native feel per platform: SwiftUI conventions on iOS, Material 3 on Android.
- No `alert()`-style interruptions for normal feedback; use inline status.
- Never trap users in a conversation; clear home and back navigation.
- Never ask users to copy internal IDs; invite by handle, share links natively.
- Preserve video aspect ratio. Published video is HEVC + AAC, ≤ 720p, ≤ 30 fps,
  stored as encrypted HLS-style segments (`spec/media.md`). No hard length cut-off.

## Tooling

- Python tools via `uv`/`uvx`, never `pip install`.
- Android: use the Gradle wrapper (`android/gradlew`).
- iOS: `ios/project.yml` is the source of truth; the `.xcodeproj` is generated
  and ignored.

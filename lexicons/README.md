# Sippy (Waffle) lexicons

Draft AT Protocol schemas for Sippy, under the development namespace
`app.waffle.temp.*`. Nothing here is published or stable: records written with
these NSIDs may be abandoned without migration. The design notes, open questions
and path to a stable namespace are in [`spec/lexicon.md`](../spec/lexicon.md),
media sealing in [`spec/media.md`](../spec/media.md), and post-quantum key
wrapping in [`spec/group-keys.md`](../spec/group-keys.md).

| NSID | Type | Purpose |
| --- | --- | --- |
| `app.waffle.temp.conversation` | space | Unified group, 1:1, or solo conversation (`key: tid`) |
| `app.waffle.temp.video` | record | One encrypted video check-in inside a conversation space |
| `app.waffle.temp.settings` | record | Shared conversation title & check-in days (latest-wins) |
| `app.waffle.temp.memberKey` | record | In-space public PQ keys (override / tinfoil-hat mode) |
| `app.waffle.temp.personal` | space | Owner-only personal sync space (`key: literal:self`) |
| `app.waffle.temp.bookmark` | record | Cold conversation membership entry in personal space |
| `app.waffle.temp.readState` | record | Hot `lastSeenAt` sidecar cursor in personal space |
| `app.waffle.temp.keyBackup` | record | Encrypted PQ keyring backup in personal space |
| `app.waffle.temp.declaration` | record | Optional public repo declaration & PQ keys for handle invites |
| `app.waffle.temp.defs` | defs | Media, PQ envelope, public key, backup protection, tokens |
| `app.waffle.temp.authBasic` | permission-set | OAuth consent bundle (+ separate `blob:` scope) |

Check them with the official linter:

```bash
goat lex lint
```

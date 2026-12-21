# Sippy (Waffle) lexicons

Draft AT Protocol schemas for Sippy, under the development namespace
`app.sippy.temp.*`. Nothing here is published or stable: records written with
these NSIDs may be abandoned without migration. The design notes, open questions
and path to a stable namespace are in [`spec/lexicon.md`](../spec/lexicon.md),
media sealing in [`spec/media.md`](../spec/media.md), and post-quantum key
wrapping in [`spec/group-keys.md`](../spec/group-keys.md).

| NSID | Type | Purpose |
| --- | --- | --- |
| `app.sippy.temp.conversation` | space | Unified group, 1:1, or solo conversation (`key: tid`) |
| `app.sippy.temp.video` | record | One encrypted video check-in inside a conversation space |
| `app.sippy.temp.settings` | record | Shared conversation title & check-in days (latest-wins) |
| `app.sippy.temp.memberKey` | record | In-space public PQ keys (override / tinfoil-hat mode) |
| `app.sippy.temp.personal` | space | Owner-only personal sync space (`key: literal:self`) |
| `app.sippy.temp.bookmark` | record | Cold conversation membership entry in personal space |
| `app.sippy.temp.readState` | record | Hot `lastSeenAt` sidecar cursor in personal space |
| `app.sippy.temp.keyBackup` | record | Encrypted PQ keyring backup in personal space |
| `app.sippy.temp.declaration` | record | Optional public repo declaration & PQ keys for handle invites |
| `app.sippy.temp.defs` | defs | Media, PQ envelope, public key, backup protection, tokens |
| `app.sippy.temp.authBasic` | permission-set | OAuth consent bundle (+ separate `blob:` scope) |

Check them with the official linter:

```bash
goat lex lint
```

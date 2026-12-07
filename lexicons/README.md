# Waffle lexicons

Draft AT Protocol schemas for Waffle, under the development namespace
`app.waffle.temp.*`. Nothing here is published or stable: records written with
these NSIDs may be abandoned without migration. The design notes, open questions
and the path to a stable namespace are in [`spec/lexicon.md`](../spec/lexicon.md).

| NSID | Type | Purpose |
| --- | --- | --- |
| `app.waffle.temp.conversation` | space | A group or 1:1 conversation |
| `app.waffle.temp.video` | record | One waffle (a video) |
| `app.waffle.temp.reaction` | record | Emoji reaction to a waffle (sketch) |
| `app.waffle.temp.defs` | defs | Plain/encrypted media variants, aspect ratio |
| `app.waffle.temp.authBasic` | permission-set | OAuth consent bundle |

Check them with the official linter:

```bash
go run github.com/bluesky-social/goat@latest lex lint
```

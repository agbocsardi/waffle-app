# Waffle specs

Cross-platform contracts. The core, iOS app and Android app must agree with
these. Change a spec before changing behaviour on any platform.

| Spec | Status |
| --- | --- |
| [records.md](records.md) | `app.waffle.temp.video` record and media union implemented in `core/waffle` |
| [conversations.md](conversations.md) | Implemented in `core/waffle` |
| [oauth.md](oauth.md) | Client rules implemented in `core/atproto/oauth` + `core/atproto/dpop`; native sign-in API implemented in `core/mobile`; metadata hosting and app wiring pending |
| [lexicon.md](lexicon.md) | Draft `app.waffle.temp.*` schemas in `lexicons/` (pass `goat lex lint`); design notes and path to stable |
| [core-api.md](core-api.md) | Draft; wave 1 in progress |
| [group-keys.md](group-keys.md) | Decided: hybrid PQ ML-KEM-768 + X25519 per-video wrapping, identity-tied account keys, encrypted `keyBackup` |
| [media.md](media.md) | Decided: HEVC + AAC, HLS-style encrypted segments + encrypted `metadata` blob (on-device transcripts) |
| [lean/Sippy.lean](lean/Sippy.lean) | Lean 4 formal oracle (zero `sorry`) + differential trace fuzzer run via `scripts/verify-lean` |

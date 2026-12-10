# Waffle specs

Cross-platform contracts. The core, iOS app and Android app must agree with
these. Change a spec before changing behaviour on any platform.

| Spec | Status |
| --- | --- |
| [records.md](records.md) | `app.waffle.temp.video` record and media union implemented in `core/waffle` |
| [conversations.md](conversations.md) | Implemented in `core/waffle` |
| [oauth.md](oauth.md) | Client rules implemented in `core/atproto/oauth` + `core/atproto/dpop`; native sign-in API implemented in `core/mobile`; metadata hosting and app wiring pending |
| [lexicon.md](lexicon.md) | Draft `app.waffle.temp.*` schemas in `lexicons/`; design notes and open questions |
| [core-api.md](core-api.md) | Draft; wave 1 in progress |
| group-keys.md | To write: group key management |
| [media.md](media.md) | Decided: HEVC + AAC, HLS-style encrypted segments; encryption and playback details pending the media spike |

# Native stack (core + iOS + Android) TODO

- [x] Restructure repo: Go core in `core/`, SwiftUI app in `ios/`, Compose app in `android/`, `spec/`, `scripts/`
- [x] Remove the Go web server and PWA (tagged `web-prototype`)
- [ ] gomobile spike: bind a tiny `core` API (`waffle.Core`) to an `.xcframework` and an `.aar`, call it from both apps
- [ ] Platform hooks: core calls native for DPoP signing (Secure Enclave / Keystore), token storage, HTTP
- [ ] Native OAuth: public client metadata, app-link/universal-link callback, `spec/oauth.md`
- [ ] Port feed/conversation/invite logic from the old `internal/atbackend` into `core/waffle`
- [ ] Encrypted media spike: format + AVPlayer resource loader + Media3 DataSource seeking on real devices, `spec/encrypted-media.md`
- [ ] Group key management, `spec/group-keys.md`
- [ ] Recording + transcode to 720p H.264 on device (AVFoundation / CameraX + Media3 Transformer)
- [ ] Background upload (URLSession background / WorkManager)
- [ ] CI running `scripts/test-*`

## Log

### 2026-12-07

Restructured for the native stack. Kept the stdlib-only AT Protocol packages
(dpop, httpsig, identity, oauth, spaces, groups, transport) and the raw CID
code as module `github.com/agbocsardi/waffle-app/core`. Moved the
`app.waffle.video` record and its lenient duration decoding into `core/waffle`.
Deleted the server-only code: atbackend, SQLite storage, sealed password
sessions, FFmpeg pipeline, blob cache, config, deploy, web PWA. The Snowglobe
integration test now checks blob bytes directly instead of going through the
removed HTTP cache. Added an XcodeGen SwiftUI skeleton (not built here: no Xcode
on this Mac) and a Gradle Compose skeleton (AGP 9.5.3, Kotlin 2.5.0, Gradle 9.9.3).

Next: gomobile spike, which decides whether Go stays as the core language.

# Native stack (core + iOS + Android) TODO

- [x] Restructure repo: Go core in `core/`, SwiftUI app in `ios/`, Compose app in `android/`, `spec/`, `scripts/`
- [x] Remove the Go web server and PWA (tagged `web-prototype`)
- [x] gomobile spike (Android): `core/mobile` facade, `scripts/build-core-mobile`, `.aar` called from the Compose app
- [ ] gomobile spike (iOS): build `.xcframework` and call it from SwiftUI (needs Xcode)
- [ ] Run the Android app on an emulator/device and confirm the core loads
- [x] DPoP `Signer` seam in `core/atproto/dpop` + `StartWithSigner`/`RefreshWithSigner`
- [ ] gomobile bridge so Swift/Kotlin can implement the DPoP signer (gomobile can't bind Go interfaces implemented natively as-is)
- [x] Native OAuth core: `spec/oauth.md`, native public-client metadata validation
- [x] Native OAuth decisions: app links; dev host on GitHub Pages; real domain later via marque.at
- [x] Host the static dev client metadata + assetlinks.json (agbocsardi.github.io)
- [ ] Wire Android sign-in: Custom Tabs + verified app link callback
- [ ] Wire iOS sign-in: ASWebAuthenticationSession + `io.github.agbocsardi` scheme
- [ ] Buy production domain (marque.at), move metadata + app links, iOS universal link (needs paid Apple account)
- [x] Port conversation/feed/invite rules into `core/waffle` + `spec/conversations.md`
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

Later the same day: accepted Android SDK licenses, installed platform 37.2 +
NDK r29; compileSdk bumped to 37.2 (current AndroidX needs it). Ran three
DeepSeek-V4.1-Flash workers in worktrees, each reviewed by GLM-5.3:
- A (gomobile): review found `go mod tidy` stripped x/mobile; fixed by pinning
  gomobile/gobind as go tools. Also: reject records with non-canonical video
  CIDs (exported `blob.ValidateCID`), drop invalid posters.
- B (domain rules): all rules matched the prototype; added the missing
  "feed hides former members" rule to `MergeFeed`, spec wording fixes.
- C (native OAuth + DPoP Signer): review clean; fixed DPoPKey reporting
  inconsistency for caller software signers and two citations.
All review findings were fixed; none waived. Next: native OAuth decisions
(domain, callback type), signer bridge, emulator run, Xcode for iOS.

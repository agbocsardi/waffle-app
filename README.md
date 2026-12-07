# Wednesday Waffle

Weekly short video check-ins between friends, built on AT Protocol. Accounts
are AT Protocol (Bluesky) identities. Conversations and videos live in AT
Protocol spaces on the users' own PDSes. Named groups are run by an atgrp group
host. Waffle runs no backend of its own.

One shared engine, two native apps:

```
core/      Go: AT Protocol, OAuth + DPoP, spaces, atgrp groups, Waffle records
ios/       Swift + SwiftUI app (XcodeGen spec)
android/   Kotlin + Jetpack Compose app (Gradle)
spec/      Cross-platform contracts: record schemas, OAuth, encryption
fixtures/  Shared test inputs (videos, protocol, crypto)
scripts/   test-core, test-ios, test-android, test-all
```

The core is bundled into each app via gomobile (`scripts/build-core-mobile`). It is
not a server. The native apps own UI, camera, transcoding, playback, secure key
storage and background transfers.

The Go web server and PWA prototype were removed on 2026-12-07. Its last
version is tagged `web-prototype` in git.

## Prerequisites

- Go 1.26+ for `core/` (x/mobile, used by `scripts/build-core-mobile`)
- JDK 17+ and the Android SDK (platform 37.2) for `android/`
- Xcode 26+ and [XcodeGen](https://github.com/yonaskolb/XcodeGen) for `ios/`
- FFmpeg for `fixtures/videos/generate.sh`

## Testing

```bash
scripts/build-core-mobile  # gomobile bind: Android .aar, iOS .xcframework
scripts/test-core      # go vet + go test in core/
scripts/test-android   # unit tests + debug APK
scripts/test-android-device   # instrumented tests on the connected device/emulator
scripts/start-android-emulator  # boot the waffle-api36 AVD headless and wait for boot
scripts/test-ios       # xcodegen + xcodebuild test
scripts/test-all
```

Live cross-PDS tests against Snowglobe are behind the `snowglobe` build tag:
`cd core && go test -tags snowglobe ./...`.

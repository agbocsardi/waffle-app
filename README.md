# Wednesday Waffle

Weekly short video check-ins between friends, built on AT Protocol. Accounts
are AT Protocol (Bluesky) identities. Conversations and videos live in AT
Protocol spaces on the users' own PDSes. Named groups are run by an atgrp group
host. Waffle runs no backend of its own.

One shared engine, two native apps and a free web experiment:

```
core/      Go: AT Protocol, OAuth + DPoP, spaces, atgrp groups, Waffle records
ios/       Swift + SwiftUI app (XcodeGen spec)
android/   Kotlin + Jetpack Compose app (Gradle)
pwa/       Static installable web preview (Go/Wasm + browser media APIs)
spec/      Cross-platform contracts: record schemas, OAuth, encryption
fixtures/  Shared test inputs (videos, protocol, crypto)
scripts/   test-core, test-ios, test-android, test-all
```

The core is bundled into each app via gomobile (`scripts/build-core-mobile`). It is
not a server. The native apps own UI, camera, transcoding, playback, secure key
storage and background transfers.

The [free PWA preview](pwa/README.md) records, encrypts and plays locally,
and supports private uploads and offline downloads on compatible PDSes.
The preview keeps keys in this browser. Friend delivery and key recovery
are pending. The retired server-based prototype is tagged `web-prototype`.

## Prerequisites

- Go 1.26+ for `core/` (x/mobile, used by `scripts/build-core-mobile`)
- JDK 17+ and the Android SDK (platform 37.2) for `android/`
- Xcode 26+ and [XcodeGen](https://github.com/yonaskolb/XcodeGen) for `ios/`
- FFmpeg for `fixtures/videos/generate.sh`

## Android sign-in (development)

Sign-in is the AT Protocol OAuth flow of `spec/oauth.md`: a Custom Tab to the
account's PDS, an app-link callback into `MainActivity`, and an encrypted session
next to a per-login DPoP key in AndroidKeyStore.

`android/app/src/main/java/app/waffle/android/auth/OAuthConfig.kt` holds the three
OAuth values (client metadata URL, redirect and scope), and the app-link intent
filter in `AndroidManifest.xml` repeats the redirect's host and path. All three
must match `https://agbocsardi.github.io/waffle/oauth/android/client-metadata.json`
(as `client_id`, `redirect_uris` and `scope`); moving to the production domain
is one edit there plus the hosted files.

On an emulator or device, check that Android verified the callback link (it
needs network and the debug keystore's key in
`https://agbocsardi.github.io/.well-known/assetlinks.json`):

```bash
adb shell pm get-app-links app.waffle.android   # agbocsardi.github.io: verified
```

## Sign-in against the local test network (development)

Debug builds can be pointed at a local AT Protocol test network ("Snowglobe")
with `WAFFLE_DEV_CA=<ca.crt>` at build time; the CA is injected into the debug
build and never committed, and a release build cannot install a proxy or an
extra trust root at all. `docs/dev-snowglobe.md` has the full tap-through:
emulator/simulator proxy and CA setup, and how to undo it.

## Testing

```bash
scripts/build-core-mobile  # gomobile bind: Android .aar + iOS .xcframework (or pass android|ios)
scripts/test-core      # go vet + go test in core/
scripts/test-pwa       # static build, Chrome and WebKit (see pwa/README.md)
scripts/test-android   # unit tests + debug APK
scripts/test-android-device   # instrumented tests on the connected device/emulator
scripts/start-android-emulator  # boot the waffle-api36 AVD headless and wait for boot
scripts/test-ios       # core framework, then xcodegen + xcodebuild test
scripts/test-all
```

Live cross-PDS tests against Snowglobe are behind the `snowglobe` build tag:
`cd core && go test -tags snowglobe ./...`.

The live sign-in test takes the network's `WAFFLE_SNOWGLOBE_PROXY` and
`WAFFLE_SNOWGLOBE_CA` (a CA file) plus `WAFFLE_SNOWGLOBE_ALICE_IDENTIFIER`,
`_ALICE_PASSWORD`, `_BOB_IDENTIFIER` and `_BOB_PASSWORD` (handles or DIDs; Alice
on pds-a, Bob on pds-b). Optional: `WAFFLE_PLC_URL`, `WAFFLE_SNOWGLOBE_PDS_A`,
`_PDS_B`, `_ALICE_DID`. Without the proxy it skips; with it, missing values fail.
`scripts/snowglobe-fixture-accounts` provisions the deterministic disposable
accounts for the two-account fixture and writes those variables plus
`WAFFLE_SNOWGLOBE_PDS_A`/`_PDS_B` to a mode-0600 env file without printing
passwords (see `docs/dev-snowglobe.md`).

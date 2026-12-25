# Native sign-in on the local test network

The Snowglobe test network is where native sign-in is proven before any real
account is used: real PDS, real `@atproto/oauth-provider`, real browser, real
platform key store. The Go-only proof is `core/mobile/snowglobe_oauth_test.go`
(behind the `snowglobe` build tag); this page is the on-device tap-through.

Nothing here belongs in a release build. `SetDevNetwork` installs an HTTP proxy
and an extra CA, and the proxy answers `plc.directory`, so it becomes a trust
root for DID resolution (`spec/oauth.md` §4). Both apps call it from debug code
only, and the CA is never committed.

## What the test network is

| Thing | Value |
| --- | --- |
| Domains | `*.waffle.local.snowglobe.at` (PDS `pds-a`, `pds-b`, PLC `plc`) |
| Reachable only through | HTTP proxy `http://100.114.42.125:1080` |
| TLS | chains to a private CA, kept outside the repo |
| PLC directory | `https://plc.waffle.local.snowglobe.at` |

The proxy allows those hosts and refuses everything else, so a device proxy
cannot be used for the callback host: see the app-link note for Android.

## Two-account Go fixture

Live tests that need two accounts on different PDSes use the test-only fixture
in `core/mobile/snowglobe_fixture_test.go` (build tag `snowglobe`).
`scripts/snowglobe-fixture-accounts [env-file]` provisions its deterministic
disposable accounts with Snowglobe's own `snowglobe account` command:
`sippy-fixture-a` on `pds-a` (prefix `WAFFLE_SNOWGLOBE_ALICE`) and
`sippy-fixture-b` on `pds-b` (prefix `WAFFLE_SNOWGLOBE_BOB`). Run it from the
folder with `snowglobe.yml`, or set `SNOWGLOBE_DIR`; set `SNOWGLOBE_BIN` when
the CLI is not on `PATH`. It writes a mode-0600 env file (default
`${XDG_STATE_HOME:-$HOME/.local/state}/sippy/snowglobe-fixture.env`) and prints
only its path and the account DIDs, never passwords. Load it and add the
network settings outside it:

```bash
scripts/snowglobe-fixture-accounts # or pass env-file
set -a; . "$HOME/.local/state/sippy/snowglobe-fixture.env"; set +a
export WAFFLE_SNOWGLOBE_PROXY=http://100.114.42.125:1080
export WAFFLE_SNOWGLOBE_CA=/path/to/snowglobe-ca.crt
```

The env file carries `_HANDLE`, `_IDENTIFIER`, `_DID`, `_PASSWORD` and `_PDS`
for both prefixes. Rerunning the script finds the same accounts through
`snowglobe account`; keep the env file, because it holds the generated
passwords.

`NewSnowglobeFixture(t)` skips without `WAFFLE_SNOWGLOBE_PROXY`; otherwise it
requires `WAFFLE_SNOWGLOBE_CA`, the Alice/Bob identifiers (or handles) and
passwords, and honours optional `WAFFLE_PLC_URL`, `WAFFLE_SNOWGLOBE_PDS_A` and
`_PDS_B`. It signs each account in through the mobile `OAuthClient` over a
test-only loopback public client, because Snowglobe's spaces-alpha PDS checks
explicit `space:` permissions that the production native client metadata does
not declare. The returned fixture has `Alice` and `Bob` (each with `Identifier`,
`DID`, `Session`, `Signer`, `OAuth`, `Coordinator` and a `WaffleClient` on an
empty cache), both PDS addresses (`PDSA`, `PDSB`), `Spaces` and `HTTP`.

Register spaces and records a test creates with `TrackSpace` and `TrackRecord`;
`Close` (also registered with `t.Cleanup`) deletes tracked records then spaces
best-effort, signs both accounts out through `OAuthClient.SignOut` so their
refresh tokens are revoked, closes clients and clears `SetDevNetwork`.

Teardown does not delete the accounts: `snowglobe account` has no delete
command and the fixture has no Snowglobe admin credentials, so reruns reuse
the same deterministic accounts. Removing them requires the Snowglobe admin
API or `snowglobe down -v`; deleting the env file loses the login for those
names. Record/space deletion is best-effort and failures are logged rather
than failing the test. Blobs are left to the PDS's own retention (`spec/media.md`).

## How the apps reach it

Both platforms call, before the first OAuth client exists (spec §4):

```
SetDevNetwork("http://100.114.42.125:1080", <CA PEM>, "https://plc.waffle.local.snowglobe.at")
SetDNSServers(<the device's nameservers>)
```

The second call is not dev-only. Go resolves `_atproto` TXT records through its
pure Go client, which reads `/etc/resolv.conf`, and neither platform guarantees
that file: an Android app has none, and the iOS simulator sees the Mac's, which
may carry no usable nameserver lines. Without the call, handle
sign-in fails while DID sign-in keeps working.

**Where the CA comes from.** Neither platform commits it. Both read the file
named by `WAFFLE_DEV_CA` at build time:

- Android: `android/app/build.gradle.kts` turns it into a `DEV_NETWORK_CA_PEM`
  build-config field in the debug variant only; with nothing named, the field is
  empty and `DevNetwork.install()` does nothing.
- iOS: `ios/project.yml` has a script phase that copies the file into the debug
  app bundle as `dev-ca.pem`; `DevNetwork.install()` returns quietly when the
  resource is absent.

`android/app/src/release/.../DevNetwork.kt` is a no-op and the release APK
carries no proxy, no CA and no `DEV_NETWORK_CA_PEM` field (checked with `strings`
over the dex files).

## Prepare the device

The in-app browser is an OS browser, so the device itself has to trust the CA
and reach the proxy.

### Android emulator

```bash
# Point the browser at the proxy (set as the device's global http_proxy).
WAFFLE_EMULATOR_PROXY=100.114.42.125:1080 scripts/start-android-emulator
```

`WAFFLE_EMULATOR_PROXY` is off by default and cleared on the next plain run. It
is applied as the device's global proxy rather than the emulator's own
`-http-proxy` flag: that flag intercepts every connection, and on the API 36
image it answers proxied names with `127.0.0.1` where nothing listens, so even
plain HTTP fails (verified by hand). The global setting is what Chrome honours,
it uses `CONNECT` with the hostname so no local DNS is needed, and the app's own
traffic is unaffected because the core installs its own proxy.

Install the CA as a user certificate. The Settings UI route
(*Security & privacy → More security & privacy → Encryption & credentials →
Install a certificate → CA certificate*) rejects this CA's file with "This file
can't be used as a VPN & app user certificate" on the API 36 image, so write it
into the user store directly (the emulator runs `google_apis`, which allows
`adb root`):

```bash
hash="$(openssl x509 -inform PEM -subject_hash_old -in "$WAFFLE_DEV_CA" | head -1)"
adb root
adb push "$WAFFLE_DEV_CA" "/data/misc/user/0/cacerts-added/$hash.0"
adb shell "chown system:system /data/misc/user/0/cacerts-added/$hash.0; chmod 644 /data/misc/user/0/cacerts-added/$hash.0"
adb reboot   # the trust store is read at boot
```

Chrome trusts user-installed CAs, so a Custom Tab is enough; the app itself does
its own TLS through the core, which is why no `network_security_config` is
needed.

The proxy refuses the app-link host, so Android cannot verify
`agbocsardi.github.io` while it is set. Approve the link by hand for this
emulator (verification otherwise needs the network):

```bash
adb shell pm set-app-links --package app.waffle.android 2 agbocsardi.github.io
adb shell pm get-app-links app.waffle.android   # agbocsardi.github.io: approved
```

Resetting it afterwards is `pm reset-app-links app.waffle.android`.

### iOS simulator

```bash
xcrun simctl boot "iPhone 17"
xcrun simctl keychain booted add-root-cert "$WAFFLE_DEV_CA"
```

The simulator uses the Mac's network settings, so the Mac has to route only the
test network's hosts through the proxy. A PAC file does that without touching
the rest of the Mac's traffic — the OAuth callback host and everything else stay
direct. Serve the PAC over loopback (a sandboxed simulator process reading a
`file://` PAC is not reliable) and point the Wi-Fi service at it:

```bash
cat > /tmp/waffle-snowglobe.pac <<'PAC'
function FindProxyForURL(url, host) {
  if (host === "waffle.local.snowglobe.at" || dnsDomainIs(host, ".waffle.local.snowglobe.at")) {
    return "PROXY 100.114.42.125:1080";
  }
  return "DIRECT";
}
PAC
(cd /tmp && python3 -m http.server 8099 --bind 127.0.0.1 &)
networksetup -setautoproxyurl Wi-Fi "http://127.0.0.1:8099/waffle-snowglobe.pac"
networksetup -setautoproxystate Wi-Fi on
```

Undo it when finished (see below). The change needs no `sudo`; if a variant of
it does on another Mac, stop instead of working around it.

## Build and sign in

```bash
WAFFLE_DEV_CA=/path/to/snowglobe-ca.crt scripts/test-android      # debug APK
WAFFLE_DEV_CA=/path/to/snowglobe-ca.crt scripts/test-ios          # builds + unit tests
```

Run the app, enter a test handle (a handle on `pds-a` or `pds-b`), and press
sign in. The PDS login page loads in the Custom Tab (Android) or
`ASWebAuthenticationSession` (iOS), the password is typed there, the consent
page appears, *Authorize* returns the callback to the app, and the signed-in
screen shows the account's DID. Sign out, then sign in again with an account on
the other PDS, and relaunch once to confirm the session survives.

The iOS tap-through was driven by a temporary `WaffleUITests` target that typed
the handle and password, scrolled the consent page and tapped *Authorize*; it was
deleted after the run, so the repo carries only the two screens it drives.

## Undo

```bash
networksetup -setautoproxystate Wi-Fi off          # iOS simulator
pkill -f "http.server 8099"
adb shell settings put global http_proxy :0       # Android emulator
adb emu kill; xcrun simctl shutdown all
rm -f /tmp/waffle-snowglobe.pac /tmp/waffle-creds.txt
```

`scripts/start-android-emulator` clears the emulator proxy itself on the next
run without `WAFFLE_EMULATOR_PROXY`.

## Results

On 2026-12-07 both platforms signed in against the same test network, with the
same account on each, and the same flow on Android for an account on the second
PDS:

| Platform | Account | Result |
| --- | --- | --- |
| Android emulator (API 36, Chrome Custom Tab) | Alice, `pds-a` | signed in, DID matches the network's record, survived a restart, signed out |
| Android emulator | Bob, `pds-b` | signed in, DID matches the network's record |
| iOS simulator (27.2, `ASWebAuthenticationSession`) | Alice, `pds-a` | signed in, DID matches, survived a restart, signed out |

Both in-app browsers reached the test network's PDS login page, and both showed
the consent page with `https://agbocsardi.github.io/waffle/oauth/.../client-metadata.json`
as the client, which is the metadata document the PDS fetched itself.

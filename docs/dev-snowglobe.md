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
the CLI is not on `PATH`. A relative env-file argument and a relative
`SNOWGLOBE_BIN` resolve against the invoking directory before changing to
`SNOWGLOBE_DIR`; an env file inside this repository is refused. It writes a
mode-0600 env file (default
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
for both prefixes, plus `WAFFLE_SNOWGLOBE_PDS_A` and `_PDS_B` for the fixture.
Rerunning the script finds the same accounts through `snowglobe account`; keep
the env file, because it holds the generated passwords.

`NewSnowglobeFixture(t)` skips without `WAFFLE_SNOWGLOBE_PROXY`; otherwise it
requires `WAFFLE_SNOWGLOBE_CA`, the Alice/Bob identifiers (or handles) and
passwords, and reads `WAFFLE_SNOWGLOBE_PDS_A`/`_B` (falling back to the
script's `WAFFLE_SNOWGLOBE_ALICE_PDS`/`BOB_PDS`, then the defaults), plus
optional `WAFFLE_PLC_URL` and comma-separated `WAFFLE_SNOWGLOBE_GROUP_HOST`
(for startup reconciliation of atgrp hosts). It signs each account in through
the mobile `OAuthClient` over a test-only loopback public client with a wildcard
`space:` scope for reconciliation, because Snowglobe's spaces-alpha PDS checks
explicit `space:` permissions the production native client metadata does not
declare. The returned fixture has `Alice` and `Bob` (each with `Identifier`,
`DID`, `Signer`, `OAuth`, `Coordinator`, `Client` and `Session()` returning the
coordinator's current session copy rather than a stale login snapshot), both
PDS addresses (`PDSA`, `PDSB`), `Spaces` and `HTTP`.

**State reconciliation — exact coverage.** Setup and `Close` reconcile the
fixture accounts through the PDS APIs (hard failures, retryable): list spaces
with `com.atproto.space.listSpaces`; list each account's records in those
spaces with `com.atproto.space.listRecords` (falling back to parsing record
URIs when collection/rkey fields are absent) and delete them; delete owned
non-personal spaces; delete the known Sippy public `profile` and `declaration`
records. Group-host reconciliation is **best-effort only**: for every atgrp host
in `WAFFLE_SNOWGLOBE_GROUP_HOST`, discovered from a fixture
`WaffleClient.SetGroupHost` at teardown, or added with `TrackGroupHost`, the
fixture attempts `org.atgrp.internal.getActorGroups` and
`org.atgrp.internal.deleteGroup`. Per `spec/core-api.md`, atgrp currently
exposes no `deleteGroup` endpoint, so unsupported answers (404/501/not
supported), unreachable/transient list or delete errors are recorded as
warnings (logged and returned by `CloseWarnings()`), never fail `Close`, and
never block sign-out. Group cleanup is not guaranteed. The fixture then calls
`EnsurePersonalSpace(ctx, account)` (also exported for tests), which creates
`app.sippy.temp.personal` with `skey=self` through
`com.atproto.simplespace.createSpace` and treats `SpaceAlreadyExists` as
success. Call `TrackSpace`/`TrackRecord` for explicit extra cleanup; a failed
tracked deletion is returned as a retryable `Close` error. Coverage limits:
public repo collections other than profile/declaration cannot be enumerated
through the PDS API; group-host state that is not a group returned by
`getActorGroups` (or a host not configured/discovered, such as a host set only
on an `UploadManager`) is not touched; and a member PDS can retain a
peer-owned space's metadata row (with no records) after its authority deletes
the space because the member PDS has no API to drop it.

**SHIMMED WIRE BOUNDARY.** `core/mobile/snowglobe_shim_test.go` is a test-only
two-way transport shim: the current Snowglobe spaces-alpha PDS validates
space-references as `at://<did>/space/<type>/<key>`, while the production core
and spec use `at:space/<did>/<type>/<key>`. Exact shim scope:
- Destination origin must be a fixture PDS origin (`pds-a` or `pds-b`) AND
  the request path must be exactly `/xrpc/<nsid>` (one NSID segment starting
  `com.atproto.`, no extra slashes or dot segments), for both request and JSON
  response. The atgrp group host origin is NEVER rewritten, even for its
  `com.atproto.space.*` calls (`DeleteSpace`/`AdmitMember`/`EjectMember` go to
  the group host with core `at:space` refs). Because the shim cannot tell PDS
  calls from group-host calls on the same origin, group host URLs are validated
  as strict HTTPS bare origins (no userinfo, path other than `/`, query, or
  fragment), normalized for case/default ports, and rejected with a clear error
  when they overlap a fixture PDS origin (`WAFFLE_SNOWGLOBE_GROUP_HOST`,
  `TrackGroupHost`, and fixture `SetGroupHost` reject invalid or overlapping
  values; the env path fails before sign-in). Use those fixture APIs rather
  than setting an overlapping host directly on a `WaffleClient` (direct overlap
  is unsupported and warned/skipped during cleanup).
- Query key exactly `space` on those requests (enumerated from core call
  sites; it is the only query key carrying a space ref).
- JSON string values whose entire value is a space ref or record URI under a
  space, anchored to `did:` authorities and rewritten structurally (not by raw
  byte regex): outgoing `at:space/...` becomes `at://.../space/...`, incoming
  `at://.../space/...` becomes `at:space/...` including embedded record values.

Intentionally uncovered paths: `/xrpc/org.atgrp.*` and any request to the group
host are NOT shimmed because the Snowglobe atgrp group host expects core
`at:space` refs in `getGroupAuth`/`deleteSpace`/`AdmitMember`/`EjectMember` and
its `com.atproto.*` endpoints (rewriting them to `at://` makes group creation
fail with 400 InvalidRequest); auth and `app.bsky` endpoints are untouched too.
Rewrite semantics: JSON bodies are decoded to Go values and re-encoded only
when a value changed; this is semantically lossless for the PDS but not
byte/order-preserving (object keys sort, whitespace normalizes, and
`encoding/json` HTML-escapes `<>&` in untouched strings). Other known shim
limitations: non-JSON bodies such as blobs are untouched; a JSON string is
rewritten only when its whole value is a space/record ref, so a larger prose
string containing one is left alone, while a user-prose field whose whole value
happens to equal such a URI is indistinguishable and would be rewritten. When
`WAFFLE_SNOWGLOBE_GROUP_HOST` is set, the live smoke also exercises group
creation plus `RequestJoin`/`AdmitMember`/`EjectMember`/`DeleteSpace` through
the shim. DPoP
proofs stay valid because htu omits the query and body. Live fixture tests
using this shim prove **shimmed wire behavior only, not production wire
conformance**; the production core wire format and the PDS are unchanged
pending the coordinator's decision. Core personal-space creation also calls
`com.atproto.space.createSpace`, which this PDS does not implement (502), so
the fixture ensures the personal space through the simplespace endpoint above.
Without an existing personal space, `WaffleClient.Sync` fails with PDS `400
InvalidRequest` rather than `spaces.ErrNotFound` because the missing-space
`getSpaceCredential` path is not mapped; `EnsurePersonalSpace` avoids that
precondition, and the live smoke exercises `Sync` on both accounts plus a
bookmark write/read-back round-trip through the two-way shim.

**Teardown guarantees and limits.** `Close` (also registered with `t.Cleanup`)
runs state reconciliation and tracked cleanup first while sessions are still
live. If that PDS/tracked cleanup fails, `Close` returns the joined error
without signing out, leaving the sessions live so a later `Close` can retry
failed cleanup (failed tracked entries stay retryable; the `t.Cleanup` wrapper
fails the test on a non-nil error; startup of the next fixture also reconciles
leftovers with fresh logins). Group-host cleanup errors are warnings only and
do not trigger this path. Only after cleanup succeeds does `Close` attempt OAuth
sign-out for every signed-in account so refresh tokens are revoked; failed
sign-outs are returned, and another `Close` retries only accounts not yet
signed out. It then closes clients/coordinators and clears `SetDevNetwork`.
Hard errors are readable with `CloseError()`; best-effort warnings with
`CloseWarnings()`. Accounts themselves are not deleted (Snowglobe CLI has no
account-delete command and the fixture has no admin credentials), so
deterministic accounts are reused. Manual cleanup for the limits above is
`snowglobe down -v` or the Snowglobe admin deleteAccount endpoint. Deleting the
env file loses the login for the deterministic names, and blobs are left to
the PDS's own retention (`spec/media.md`). Do not use the same deterministic
accounts concurrently.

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

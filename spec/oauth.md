# Waffle OAuth

Native sign-in for Waffle, following the AT Protocol OAuth profile. Account
identities are AT Protocol (Bluesky) DIDs; Waffle is a public native OAuth
client that talks to the user's PDS directly. Waffle runs no backend, so there
is no server-side session store, no client secret, and nothing to hold a key.

Status: the client-side rules are implemented in `core/atproto/oauth` and
`core/atproto/dpop`, and the bindable sign-in API the apps call is implemented
in `core/mobile` (verified through the Android `.aar`; the iOS framework needs
Xcode, which was not installed when this was written). The whole flow has also
been driven end to end against a real PDS on the local Snowglobe test network,
not just against fakes (§10.11). Hosting the metadata document and the app-side
browser, Keychain and Keystore wiring are not
implemented yet; the native stack TODO covers them. This spec is the contract
for both.

Citations are to the AT Protocol OAuth specification
(<https://atproto.com/specs/oauth>), referred to as [OAuth §Section], and to the
standards it profiles: RFC 9449 (DPoP), RFC 7636 (PKCE), RFC 9126 (PAR),
RFC 8252 (native apps), RFC 8414 (authorization-server metadata), RFC 9728
(protected-resource metadata), and
draft-ietf-oauth-client-id-metadata-document.

## 1. Roles

| Party | In Waffle |
| --- | --- |
| Resource server | The account's PDS (`https://*.host`) |
| Authorization server | The same PDS, or an entryway fronting several PDSes |
| OAuth client | The Waffle app on the device: one client per platform |
| Waffle backend | None. Static files only, see §2 |

The account DID is the identity anchor. Resolving it to a DID document yields
the PDS, and only that PDS's published metadata may name the authorization
server [OAuth §Identity Authentication].

The profile has two client types [OAuth §Types of Clients], and Waffle is
always the second:

- *confidential*: authenticates to the authorization server with a private key
  published in its metadata. Requires a server to hold the key. Waffle has none.
- *public*: no client authentication key, only a `client_id`. Any key material
  belongs to an individual session, not to the client.

## 2. What is hosted: static client metadata only

The `client_id` is an HTTPS URL and the client metadata document is fetched from
exactly that URL [OAuth §Clients, §Client ID Metadata Document]. Serving it
needs a static file host (Pages, CDN, object storage); it must return HTTP 200
with `Content-Type: application/json` and must not redirect. Nothing on that
host is dynamic, and no authorization server ever calls back into it with
session state.

`client_id` rules [OAuth §Clients; the extra exclusions follow
draft-ietf-oauth-client-id-metadata-document and are Waffle's own tightening]:

- absolute `https://` URL, no port number [OAuth §Clients]; no credentials, no
  query, no fragment;
- the path may be anything, but the URL must be the document's own location;
- the document's `client_id` field must repeat the URL byte for byte.

### Client metadata document

iOS, custom-scheme callback:

```json
{
  "client_id": "https://ios.waffle.app/oauth/client-metadata.json",
  "client_name": "Waffle",
  "client_uri": "https://ios.waffle.app",
  "redirect_uris": ["app.waffle.ios:/oauth/callback"],
  "grant_types": ["authorization_code", "refresh_token"],
  "response_types": ["code"],
  "scope": "atproto include:app.sippy.temp.authBasic blob:application/octet-stream",
  "token_endpoint_auth_method": "none",
  "application_type": "native",
  "dpop_bound_access_tokens": true
}
```

Android is the same document with the Android hosts and scheme. A universal-link
variant keeps one origin for both platforms:

```json
{
  "client_id": "https://waffle.app/oauth/ios/client-metadata.json",
  "client_uri": "https://waffle.app",
  "redirect_uris": ["https://waffle.app/oauth/ios/callback"],
  "application_type": "native",
  "token_endpoint_auth_method": "none",
  "dpop_bound_access_tokens": true,
  "grant_types": ["authorization_code", "refresh_token"],
  "response_types": ["code"],
  "scope": "atproto include:app.sippy.temp.authBasic blob:application/octet-stream"
}
```

Field requirements [OAuth §Client ID Metadata Document]:

| Field | Value | Why |
| --- | --- | --- |
| `client_id` | the document URL | exact match required |
| `application_type` | `native` | app uses an OS browser and an app callback [OAuth §Types of Clients] |
| `token_endpoint_auth_method` | `none` | public client; a native app has nowhere to keep a verifiable secret |
| `dpop_bound_access_tokens` | `true` | DPoP is mandatory [OAuth §DPoP] |
| `redirect_uris` | one, see §3 | at least one required |
| `grant_types` | `authorization_code`, `refresh_token` | refresh is declared only if used, and Waffle uses it |
| `response_types` | `["code"]` | only the authorization-code grant exists |
| `scope` | `atproto include:<ns>.authBasic blob:application/octet-stream` (current draft NSID: `app.sippy.temp.authBasic`) | `atproto` is required; `include:` selects the permission set, and blob uploads need a separate `blob:` scope because permission sets cannot contain blob permissions. `transition:generic` grants no Spaces permissions [OAuth §Authorization Scopes, §Transitional Scopes; Permissions §Space]. The authorization server rejects a PAR whose scope is not declared here or whose permission-set/space lexicons cannot be resolved, so the hosted metadata and app config change together |
| `client_name`, `client_uri` | optional, `client_uri` must share the `client_id` hostname | may be hidden by servers for untrusted clients [OAuth §Security Considerations] |
| `jwks`, `jwks_uri`, `token_endpoint_auth_signing_alg` | absent | confidential-client only; `none` is never valid as a signing alg |

`core/atproto/oauth.ClientConfig.MetadataDocument` renders exactly this document
from `NativeClientID`, `NativeRedirectURI`, `Scope` and `ClientName`, and rejects
a native client that also carries a `PublicURL`, a `LoopbackAddr` or a
`ClientKey`.

Each app variant gets its own `client_id`; the profile explicitly allows
distinct ids for distinct variants of the same software [OAuth §Clients].

### Development host

Until the production domain is bought (planned: through marque.at), the
documents are served from GitHub Pages at `https://agbocsardi.github.io`
(repo `agbocsardi/agbocsardi.github.io`). It holds only static files:

| Path | Purpose |
| --- | --- |
| `/waffle/oauth/android/client-metadata.json` | Android `client_id`; redirect `https://agbocsardi.github.io/waffle/oauth/android/callback` (app link) |
| `/waffle/oauth/ios/client-metadata.json` | iOS `client_id`; redirect `io.github.agbocsardi:/oauth/callback` (custom scheme) |
| `/.well-known/assetlinks.json` | verifies the app link for package `app.waffle.android`, signed with this Mac's Android debug key |
| `/waffle/oauth/android/callback` | fallback page shown when the app is not installed |

iOS uses the custom scheme because universal links need the Associated Domains
entitlement, which a free Apple account can't use. Swapping to the real domain
changes the two `client_id`s, the redirects, the scheme and the hosted files;
no core code changes.

## 3. Redirect and callback

Allowed forms for a native client [OAuth §Authorization Requests → Request
Fields]:

1. **Custom scheme.** The scheme is the `client_id` hostname in reverse-domain
   order, followed by a single `:`, a single `/`, and a path component. For
   `https://ios.waffle.app/...` the scheme is `app.waffle.ios`, so
   `app.waffle.ios:/oauth/callback` is valid and `com.waffle.app:/callback`,
   `app.waffle.ios://callback` and `app.waffle.ios:callback` are not.
2. **HTTPS on the `client_id` origin.** Same scheme, host and port as the
   `client_id`; any path. This is the universal-link / Android app-link form.

The registered `redirect_uri` carries no query, credentials or fragment: the
authorization server appends `code`, `state` and `iss` itself.

Platform mechanics:

- iOS: `ASWebAuthenticationSession` with `callbackURLScheme`, one session per
  sign-in attempt, `prefersEphemeralWebBrowserSession` left off so the PDS
  login session can be reused. The app must use the system browser, not a
  `WKWebView` [RFC 8252 §8.12, which applies via OAuth 2.1 / BCP 212].
- Android: Custom Tabs via `androidx.browser`, an `intent-filter` on the
  callback scheme (or an `autoVerify` app link for form 2), launched with
  `FLAG_ACTIVITY_NEW_TASK` and no embedded `WebView` [OAuth §Introduction, RFC
  8252 §8.12].

Callback parameters [OAuth §Summary of Authorization Flow]: `code`, `state`,
`iss`. The app compares `state` with the value it stored before opening the
browser, in constant time and once, and never puts session data inside `state`
itself. `iss` must equal the issuer stored at start; the core enforces that
check in `Exchange` and reports a mismatch as `oauth.ErrMixUp`.
`CompleteLogin` also requires the callback URL, minus its query, to equal the
registered redirect URI exactly, and rejects a callback that repeats `code`,
`state`, `iss` or `error`.

## 4. Sign-in sequence

| # | Actor | Step | Reference |
| --- | --- | --- | --- |
| 1 | App | Ask for handle, DID, or PDS host | OAuth §Identity Authentication |
| 2 | Core | `OAuthClient.StartLogin` resolves the handle (bidirectional verification) or DID document to the PDS, and fetches and validates the protected-resource and authorization-server metadata | OAuth §Identity Authentication, §Server Metadata |
| 3 | App | Create a per-session P-256 key in the Secure Enclave / Keystore (§5) and pass it to the core as a `DPoPSigner` | OAuth §DPoP |
| 4 | Core | Random `state`, PKCE S256 verifier, PAR with a DPoP proof; return the authorize URL plus the opaque `StoredState` blob | OAuth §PKCE, §PAR |
| 5 | App | Persist `StoredState` (the PKCE verifier, issuer, expected DID and nonce; never key material) and open the authorize URL in the system browser | OAuth §Summary of Authorization Flow |
| 6 | AS | Authenticate the user, show the consent screen, redirect to the callback with `code`, `state`, `iss` | OAuth §Authorization Interface |
| 7 | App | Hand the callback URL, the stored blob and the same `DPoPSigner` to `OAuthClient.CompleteLogin` | — |
| 8 | Core | Check `state` against the stored one in constant time, then exchange the code with the PKCE verifier and a DPoP proof; require `token_type: DPoP`, a refresh token, `scope` containing `atproto`, and `sub`; re-resolve the subject DID and re-fetch the resource and authorization-server metadata so the PDS still names that issuer | OAuth §Summary of Authorization Flow, §Identity Authentication |
| 9 | App | Store the returned `Session` next to the key handle (§6), show the account | — |

PAR and PKCE are mandatory for every client type and are always used
[OAuth §Authorization Requests, §PKCE, §PAR]. The authorize URL carries only
`client_id` and `request_uri`; every other authorization-request parameter went
to the PAR endpoint.

The account is only trusted after step 8: a token response alone proves nothing
about which account the authorization server is authoritative for [OAuth
§Identity Authentication].

### The API the apps call

The apps never implement OAuth. `core/mobile` exports one bindable surface, and
every signature stays within the types gomobile binds (strings, numbers,
`[]byte`, `bool`, `error`, structs of those and pointers to them):

```go
func NewOAuthClient(clientID, redirectURI string) (*OAuthClient, error)
func NewOAuthClientWithScope(clientID, redirectURI, scope string) (*OAuthClient, error)
func SetDNSServers(servers string) error
func (c *OAuthClient) StartLogin(input string, signer DPoPSigner) (*LoginStart, error)
func (c *OAuthClient) CompleteLogin(callbackURL string, storedState []byte, signer DPoPSigner) (*Session, error)
func (c *OAuthClient) Refresh(session *Session, signer DPoPSigner) (*Session, error)
func (c *OAuthClient) SignOut(session *Session, signer DPoPSigner) error
func IsReauthRequired(err error) bool
func SetDevNetwork(proxyURL string, caPEM []byte, plcURL string) error
```

`NewOAuthClient` builds a native public client, so it rejects any `client_id`
or redirect the rules in §2 and §3 do not allow. Its HTTP traffic goes through
the core's SSRF-guarded, https-only transport and DID resolution through the
identity resolver, so a loopback or private address is never a valid PDS.

`SetDNSServers` is the one piece of resolver configuration the core cannot
read from the OS: Go has no cgo path for DNS TXT records
(`net/lookup_unix.go` sends every TXT query through the pure Go client), so
`_atproto` lookups use what Go parsed out of `/etc/resolv.conf` — a file
Android apps do not have. There the pure Go client falls back to the loopback
stub in `net/defaultNS`, and a handle that publishes a TXT record (`bsky.app`)
fails with `connection refused` while DID sign-in keeps working and A/AAAA
lookups still go through the platform resolver.

| | `SetDNSServers` |
| --- | --- |
| Argument | Comma-separated IP addresses, v4 or v6, a zone allowed: exactly what Android's `ConnectivityManager.getLinkProperties(activeNetwork).getDnsServers()` returns |
| Rejected | Hostnames and `host:port` forms. The port is always 53, and a hostname would have to be resolved through the resolver being replaced. A rejected value leaves the previous setting in place |
| When | Before `StartLogin`, and again on every network change (Android: default network's `onLinkPropertiesChanged`/`onAvailable`), because nameservers belong to the network. It also applies to clients created earlier: a client reads it on each lookup |
| Clearing | `""` returns to the system resolver, which is the behaviour without the call |
| Scope | `_atproto` TXT only. A/AAAA and https still go through the platform resolver, so certificates, proxies and VPN split tunnels are untouched |

No DNS-over-HTTPS fallback exists, deliberately: atproto handle resolution uses
the system's DNS, so the app's own network policy (split DNS, VPN, private DNS)
keeps applying instead of every handle query going to a third party. Where the
OS cannot supply nameservers at all, handle resolution needs the call. iOS runs
the same pure Go TXT path, so whether it needs the call without it depends on
whether `/etc/resolv.conf` exists there, which is unverified on a device: pass
the servers on both platforms.

| Type | Fields |
| --- | --- |
| `LoginStart` | `AuthorizeURL`, `State`, `StoredState []byte` |
| `Session` | `DID`, `PDSURL`, `Issuer`, `ClientID`, `Scope`, `AccessToken`, `RefreshToken`, `ExpiresAtUnix int64`, `DPoPNonce` |

`StoredState` is an opaque JSON blob the app persists between login and
callback. It holds the `state`, `client_id`, issuer, expected DID, PDS URL,
redirect URI, PKCE verifier and last DPoP nonce. It never holds key material:
the DPoP key stays in the platform keystore and is supplied again on
completion. A blob belonging to another `client_id` is rejected, so a session
cannot be moved between app variants.

`Session` has no handle field: the core resolves accounts downward (DID to PDS),
not upward, so the app reads the handle from the profile it fetches. `ClientID`
is carried so a stored session can be checked against the client that owns it.

`Refresh` is the §7 rule in one call: it takes the stored session and the same
signer, and returns the rotated session. `IsReauthRequired(err)` is the one
classification both Kotlin and Swift use to tell a dead session (sign out) from
a transient failure (retry with backoff). Every call is bounded by an internal
context timeout (60 s to sign in, 30 s to refresh), so a PDS that accepts a
connection and then stalls cannot block the app's UI forever.

Pass `IsReauthRequired` only an exception thrown by a core call. Catch narrowly
around each Go call: a foreign exception (an `IOException` from app code, an
`NSError` from Foundation) carries no Go error and always reports `false`.

`SetDevNetwork` is the one development-only switch. It points OAuth clients
created afterwards at a local AT Protocol test network: an HTTP(S) proxy that is
the only way to reach that network's hosts, the private CA their TLS chains to,
and optionally a replacement PLC directory. Three empty values restore
production, a rejected call leaves the previous setting in place, and every
value is validated at the call so a bad hook cannot fail mid-sign-in. The core's
transport sends only `*.waffle.local.snowglobe.at` and `plc.directory` through a
proxy and trusts the extra CA only on that route, so TLS to a real PDS is still
checked against the system roots. With a proxy installed, though, the proxy and
its CA are a trust root for DID resolution (it answers `plc.directory`) and could
point a production DID at another PDS. Clients that already exist keep their
transport. Ship it in development builds only, never in a release build.

## 5. The DPoP key

DPoP is required for PAR, token and refresh requests and for every request to
the PDS, and each session has its own key [OAuth §DPoP, §Tokens and Session
Lifetime]. ES256 (P-256) is the mandatory algorithm.

The private scalar must never exist outside the platform keystore:

| | iOS | Android |
| --- | --- | --- |
| Storage | Secure Enclave (`kSecAttrTokenIDSecureEnclave`), P-256, non-exportable; a software Keychain key only where no enclave exists (simulators), and that key *is* exportable | Android Keystore, `EC`/`secp256r1`, `setIsStrongBoxBacked` where the device has it |
| Sign | `SecKeyCreateSignature` with `ecdsaSignatureDigestX962SHA256` (a prehashed digest, which is what `Sign` receives), or CryptoKit `signature(for: SHA256Digest)` | `Signature.getInstance("SHA256withECDSA")` |
| Encoding | CryptoKit's `rawRepresentation` is already `r‖s`; `SecKeyCreateSignature` returns DER, so convert | DER → raw `r‖s` |

`core/atproto/dpop.Signer` is the seam: `PublicJWK()` plus
`Sign(digest []byte)`, where the digest is SHA-256 over the JWT signing input.
The core hashes, calls the signer, and normalizes the returned `r‖s` to the
low-S form atproto deployments require, so a platform API that returns the
high-S form is fine. The public JWK is snapshotted at `NewProverWithSigner`, so a
session cannot be split across two public keys.

`core/atproto/dpop.Signer` cannot be bound to the native apps as it is, because
it publishes a `dpop.JWK` struct. The app-facing seam is
`mobile.DPoPSigner`, which gomobile binds as an interface the app implements in
Kotlin or Swift:

```go
type DPoPSigner interface {
	PublicKeyX() []byte   // 32-byte big-endian P-256 x
	PublicKeyY() []byte   // 32-byte big-endian P-256 y
	Sign(digest []byte) ([]byte, error) // SHA-256 digest in, DER signature out
}
```

`Sign` returns **DER** (a SEQUENCE of two INTEGERs), because that is what both
platform APIs produce with a prehashed digest: `SecKeyCreateSignature` with
`ecdsaSignatureDigestX962SHA256` on iOS and `Signature.getInstance("SHA256withECDSA")`
on Android. The core parses the DER, rejects out-of-range `r`/`s` instead of
truncating them, converts to `r‖s` and normalizes to low-S. A CryptoKit signer
that produces `rawRepresentation` must DER-encode it first.

The core validates the signer before any request: both coordinates must be 32
bytes and a point on P-256, and the public key is snapshotted, so a broken or
swapped platform key fails at the call that used it rather than mid-session.

DPoP nonces are per issuer and cached in memory by the core, which retries once
on a `use_dpop_nonce` challenge before surfacing `dpop.ErrNonceRequired`
[OAuth §DPoP]. The nonce travels with the stored session (per issuer) so a
fresh process can start with it.

The key is per login, not per app install: a second account on the same device
gets its own key and its own tokens.

## 6. Where tokens live

Store the session record next to the key handle, never in a plain preferences
file and never in a synced backup:

- iOS Keychain: `kSecClassGenericPassword` item, service `app.waffle.session`,
  `kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly` (background upload keeps
  working; the item never leaves the device), access group shared with any
  extension that uploads.
- Android: token JSON encrypted with an AES-GCM key held in the Keystore (an
  encrypted preferences or DataStore file), excluded from backup
  (`android:allowBackup="false"` or a backup rule that skips it).

The record holds: DID, issuer, PDS URL, granted scope, access token, refresh
token, expiry, DPoP key handle (a keystore tag; never key material), the last
DPoP nonce per issuer, and the client metadata URL. Access tokens are opaque;
only expiry matters [OAuth §Tokens and Session Lifetime].

## 7. Refresh

- Refresh tokens are single-use and rotate on every refresh; the new token
  replaces the old one, so exactly one refresh may be in flight per session
  [OAuth §Tokens and Session Lifetime]. The app serialises refresh behind one
  lock (an actor on iOS, a `Mutex` on Android) and writes the rotated token
  atomically with the rest of the session.
- Call `OAuthClient.Refresh` (§4) with the stored `Session` and the same
  `DPoPSigner`; internally that is `oauth.Client.RefreshWithSigner` with the
  session's nonce. The core re-discovers the issuer and checks that the
  session DID's PDS still names it *before* sending the refresh token, then
  requires the same `sub` in the response.
- `oauth.ErrReauthRequired` (a definitively rejected grant) means sign out and
  show the sign-in screen. Any other error keeps the session: retry with
  backoff and, if it persists, surface an inline "reconnecting" state. Never
  discard a session on a nonce or network complaint.
- Public clients should expect a session lifetime of about two weeks and
  access tokens shorter than 30 minutes [OAuth §Tokens and Session Lifetime], so
  re-authentication is normal, not exceptional. Refresh proactively at, say,
  half of the access token's lifetime so a request never fails on expiry.
- If an authenticated API call still returns a `401 invalid_token` (not a DPoP
  nonce challenge), the mobile core performs exactly one forced refresh through
  the single session coordinator and retries once. A second 401 or a rejected
  refresh surfaces as `oauth.ErrReauthRequired` (also via
  `MobileIsReauthRequired`); it must not be treated as a DPoP nonce loop.

## 8. Sign-out

Sign-out is both server-side (when supported) and local:

1. Call `OAuthClient.SignOut(session, signer)` (or `browser.Client.Logout` on
   the web). The core fetches authorization-server metadata, verifies the issuer
   still fronts the account's PDS, and if `revocation_endpoint` is advertised,
   posts an RFC 7009 DPoP-bound revocation (`token=<refresh_token>`,
   `token_type_hint=refresh_token`, `client_id=<client_id>`) with automatic
   `use_dpop_nonce` retry. If `revocation_endpoint` is absent, it succeeds as a
   no-op.
2. Regardless of whether the network revocation succeeds (e.g., offline), clear
   local state in this order: delete the session record (tokens, nonces, DID),
   destroy the DPoP key (delete the Keychain/Keystore entry), and clear
   in-memory state. Destroying the key ensures abandoned tokens cannot be used
   even if revocation could not reach the server.

## 9. Rules the core enforces

| Rule | Where |
| --- | --- |
| `client_id` is https, no port, credentials, query or fragment; exact URL | `ClientConfig.NativeClientID`, `nativeClientID` |
| native redirect is a reversed-hostname scheme with `:/path`, or https on the client_id origin | `nativeRedirectURI` |
| native clients are public, single-mode | `nativeEndpoints` |
| `application_type: native`, `token_endpoint_auth_method: none`, `dpop_bound_access_tokens: true` | `ClientConfig.MetadataDocument` |
| PKCE S256, mandatory PAR, random single-use `state` | `Start` / `StartWithSigner` |
| DPoP ES256 on every token request, nonce retry | `dpop.Prover`, `postDPoP` |
| callback `iss` equals the stored issuer | `Exchange` (`ErrMixUp`) |
| `sub` equals the expected DID, or is resolved and its PDS must name that issuer | `Exchange`, `verifySubject` |
| authorization-server metadata is https with a matching issuer, ES256 DPoP and S256 PKCE | `FetchAuthServer` |
| `token_type: DPoP`, refresh token present, `scope` contains `atproto` | `tokenResponse.check`, `grantedScope` |
| the signer's coordinates are a P-256 point, and its DER signatures convert to in-range `r‖s` | `newSignerAdapter`, `rawFromDER` |
| callback `state` equals the persisted state, compared in constant time | `OAuthClient.CompleteLogin` (`ErrMixUp`) |
| callback URL is the registered redirect; no repeated callback parameters | `parseCallback` |
| refresh verifies the issuer still fronts the account's PDS before sending the refresh token | `RefreshWithSigner` |
| sign-out revokes the refresh token at `revocation_endpoint` (HTTPS, DPoP-bound) after verifying the issuer fronts the PDS | `RevokeWithSigner`, `OAuthClient.SignOut`, `browser.Client.Logout` |
| stored login state and stored session belong to this `client_id` | `decodeLoginState`, `OAuthClient.Refresh` |
| every sign-in and refresh call is bounded by a context timeout | `StartLogin`, `CompleteLogin`, `Refresh` |
| `_atproto` TXT lookups use the app-supplied nameservers when set, otherwise the system resolver; only IP addresses are accepted | `oauth.TXTLookup`, `mobile.SetDNSServers` |

## 10. Open questions

These are unresolved or unverified; do not read them as agreed behaviour.

1. **Production domain.** Decided: app links/universal links on one origin,
   domain to be bought through marque.at. Development uses the GitHub Pages
   host above. Nothing has been checked against a real PDS yet.
2. **iOS callback.** Development uses a custom scheme (free Apple account, no
   Associated Domains). Production should move iOS to a universal link on the
   real domain once there is a paid Apple Developer account, since custom
   schemes can be claimed by another app (RFC 8252 §8.1).
3. **Native key handle → Go.** Resolved, contrary to the earlier note here:
   gomobile does bind Go interfaces to native implementations. A Go interface
   whose methods use only bindable types becomes a Java interface (and an
   Objective-C protocol) the app can implement, and gomobile generates the
   reverse proxy that calls back into it. Verified by building the Android
   `.aar`: `javap` on `classes.jar` shows
   `public interface app.waffle.core.mobile.DPoPSigner { byte[] publicKeyX();
   byte[] publicKeyY(); byte[] sign(byte[]) throws Exception; }` plus
   `Mobile$proxyDPoPSigner`, the Go-side proxy for a Java implementation. No
   reverse callback registry or cgo shim is needed; `mobile.DPoPSigner` (§5) is
   the seam. The same interface is generated as the ObjC protocol
   `MobileDPoPSigner` (`publicKeyX`, `publicKeyY`, `sign:error:`) in
   `WaffleCore.xcframework`, which `scripts/build-core-mobile` now builds with
   Xcode installed. Neither has been run against a device's keystore yet.

   Related and still unverified on a device: whether a caught error can be
   handed back to `IsReauthRequired`. In Java the thrown error is
   `go.Universe.proxyerror`, which implements `go.Seq.Proxy` and carries the
   original Go error's reference number, so passing it back recovers the same
   `error` value and `errors.Is` works. That reasoning is from the generated
   code, not from a run on a phone.
4. **Missing-nonce responses.** The profile says a client must reject a response
   that omits `DPoP-Nonce` when the request carried DPoP. The core currently
   treats an absent nonce as acceptable and only requires a retry when the
   server answers with `use_dpop_nonce`. Do real PDSes enforce the strict rule?
   If so, the core needs a stricter check.
5. **Token revocation.** Implemented via RFC 7009 `revocation_endpoint`
   discovery + DPoP-bound revocation (§8), falling back cleanly to local
   cleanup when an authorization server omits `revocation_endpoint` or is
   unreachable. Live revocation behaviour against a real PDS should be verified
   in the Snowglobe test suite.
6. **Signature encoding.** Does CryptoKit/SecKey ever return the high-S form for
   P-256, and does Android's `SHA256withECDSA`? The core normalizes either way,
   but the DER → raw conversion and low-S behaviour should be checked on real
   devices before it is depended on.
7. **Token storage protection level.** Whether sessions need biometric
   (`kSecAccessControl` / Keystore user authentication) or simply
   device-unlocked is undecided; background upload and biometric prompts
   interact.
8. **Client metadata caching.** Servers may cache the metadata document with
   unspecified TTLs, so a change to `client_name`/`redirect_uris` is not
   instant. Whether to version the document URL per release is undecided.
9. **Missing `scope` in a token response.** The profile requires servers always
   to return the granted scopes and clients to reject a response without them,
   while the core still falls back to the requested scope (RFC 6749 §5.1). That
   is existing behaviour, not something this change settled; tightening it is a
   separate decision.
10. **Loopback mode.** `LoopbackAddr` remains for local development and tests
   [OAuth §Localhost Client Development]. It has no place in a shipped app; is
   it worth keeping once the native path works?
11. **Plain DNS for handle resolution.** `SetDNSServers` queries the network's
   nameservers on UDP/TCP 53. Android's Private DNS can force DNS-over-TLS for
   the platform resolver, and a network that blocks port 53 would fail these
   queries even though the platform resolver works. Unverified on a device;
   the fallback is the current behaviour, which fails everywhere on Android.
   iOS runs the same pure Go TXT client, reading `/etc/resolv.conf` if it
   exists there; also unverified on a device.
12. **Local test network (Snowglobe).** Resolved enough for the client: native
   sign-in now runs end to end against a real PDS on Snowglobe's local test
   network (`core/mobile/snowglobe_oauth_test.go`, behind the `snowglobe` build
   tag), with `SetDevNetwork` (§4) supplying the proxy, CA and PLC directory.
   What that run established:

   - the PDS fetched and accepted the hosted client metadata document
     (`client_id_metadata_document_supported: true`, `token_endpoint_auth_method:
     none`), PAR and the DPoP-bound exchange succeeded, and the granted scope was
     exactly `atproto transition:generic`;
   - the callback carried `code`, `state` and `iss`, and `iss` matched the stored
     issuer;
   - a DPoP-bound `com.atproto.server.getSession` worked with the access token,
     so the token really is sender-constrained;
   - refreshing rotated both tokens, and replaying the consumed refresh token
     was answered `400 invalid_grant`, which the core reports as
     `ErrReauthRequired` — the single-use rule in §7 holds against a real
     provider, not just in fakes;
   - handles resolve through `.well-known/atproto-did` over the proxy: the
     network's handles are not in public DNS, so their `_atproto` TXT record is
     unresolvable and the document decides, as §4's resolver allows. A handle
     login therefore works without DNS access; a DID always does.

   Deviations from the profile: none observed. The provider's interactive login
   is a single-page app whose JSON endpoints (under
   `/@atproto/oauth-provider/~api/`) reject requests that do not look like the
   app's own fetches — they require browser fetch metadata (`Sec-Fetch-Site`,
   `Sec-Fetch-Mode` and a same-origin `Referer`). That is UI plumbing, not part
   of the OAuth contract: the apps use an OS browser, and only the live test
   imitates those headers. Still unverified against a real provider: whether it
   rejects a DPoP request whose response omits `DPoP-Nonce` (item 4), and every
   rule that depends on a platform key store rather than a Go key (items 3, 5,
   6).

## Browser experiment

The free web client uses the existing public web configuration at the root
of a dedicated HTTPS origin. Generate `/oauth/client-metadata.json` with
`core/cmd/webmetadata` for that origin and internally rewrite
`/oauth/callback` to the static shell. Local development uses numeric loopback
and the loopback client ID. The browser has no UDP DNS API. A handle needs a
CORS-readable well-known document, or the user can enter the provider HTTPS
URL. Go uses fetch with credentials omitted and redirects rejected.

The same tab holds an encrypted pending login across the redirect for up to
ten minutes. The worker checks client, redirect, expiry, state and issuer.
A per-login software DPoP key and rotating session live only in worker memory
after exchange. Reloading requires sign-in again. Sign-out revokes the refresh
token at the authorization server (best-effort) and clears the worker session.
Saved local recordings are device data, independent of login.

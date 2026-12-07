# Waffle OAuth

Native sign-in for Waffle, following the AT Protocol OAuth profile. Account
identities are AT Protocol (Bluesky) DIDs; Waffle is a public native OAuth
client that talks to the user's PDS directly. Waffle runs no backend, so there
is no server-side session store, no client secret, and nothing to hold a key.

Status: the client-side rules are implemented in `core/atproto/oauth` and
`core/atproto/dpop`. Hosting the metadata document and the app-side browser,
Keychain and Keystore wiring are not implemented yet; the native stack TODO
covers them. This spec is the contract for both.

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
  "scope": "atproto transition:generic",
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
  "scope": "atproto transition:generic"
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
| `scope` | `atproto transition:generic` | `atproto` is required; `transition:generic` covers record writes and blob uploads [OAuth §Authorization Scopes, §Transitional Scopes] |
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

## 4. Sign-in sequence

| # | Actor | Step | Reference |
| --- | --- | --- | --- |
| 1 | App | Ask for handle, DID, or PDS host | OAuth §Identity Authentication |
| 2 | Core | Resolve handle (bidirectional verification) or DID document to the PDS; fetch protected-resource and authorization-server metadata and validate them | OAuth §Identity Authentication, §Server Metadata |
| 3 | App | Create a per-session P-256 key in the Secure Enclave / Keystore (§5) and wrap it as a `dpop.Signer` | OAuth §DPoP |
| 4 | Core | `StartWithSigner`: random `state`, PKCE S256 verifier, PAR with a DPoP proof; return the authorize URL plus `StoredState` | OAuth §PKCE, §PAR |
| 5 | App | Persist `StoredState` (includes the PKCE verifier, issuer, expected DID, DPoP key handle) and open the authorize URL in the system browser | OAuth §Summary of Authorization Flow |
| 6 | AS | Authenticate the user, show the consent screen, redirect to the callback with `code`, `state`, `iss` | OAuth §Authorization Interface |
| 7 | App | Check `state`; call `Exchange` with the callback and `StoredState` | — |
| 8 | Core | Exchange the code with the PKCE verifier and a DPoP proof; require `token_type: DPoP`, a refresh token, `scope` containing `atproto`, and `sub`; re-resolve the subject DID and re-fetch the resource and authorization-server metadata so the PDS still names that issuer | OAuth §Summary of Authorization Flow, §Identity Authentication |
| 9 | App | Store the tokens next to the key handle (§6), show the account | — |

PAR and PKCE are mandatory for every client type and are always used
[OAuth §Authorization Requests, §PKCE, §PAR]. The authorize URL carries only
`client_id` and `request_uri`; every other authorization-request parameter went
to the PAR endpoint.

The account is only trusted after step 8: a token response alone proves nothing
about which account the authorization server is authoritative for [OAuth
§Identity Authentication].

## 5. The DPoP key

DPoP is required for PAR, token and refresh requests and for every request to
the PDS, and each session has its own key [OAuth §DPoP, §Tokens and Session
Lifetime]. ES256 (P-256) is the mandatory algorithm.

The private scalar must never exist outside the platform keystore:

| | iOS | Android |
| --- | --- | --- |
| Storage | Secure Enclave (`kSecAttrTokenIDSecureEnclave`), P-256, non-exportable | Android Keystore, `EC`/`secp256r1`, `setIsStrongBoxBacked` where the device has it |
| Sign | `SecKeyCreateSignature` with `ecdsaSignatureDigestX962SHA256` (a prehashed digest, which is what `Sign` receives), or CryptoKit `signature(for: SHA256Digest)` | `Signature.getInstance("SHA256withECDSA")` |
| Encoding | CryptoKit's `rawRepresentation` is already `r‖s`; `SecKeyCreateSignature` returns DER, so convert | DER → raw `r‖s` |

`core/atproto/dpop.Signer` is the seam: `PublicJWK()` plus
`Sign(digest []byte)`, where the digest is SHA-256 over the JWT signing input.
The core hashes, calls the signer, and normalizes the returned `r‖s` to the
low-S form atproto deployments require, so a platform API that returns the
high-S form is fine. The public JWK is snapshotted at `NewProverWithSigner`, so a
session cannot be split across two public keys.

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
- Call `oauth.Client.RefreshWithSigner` with `TokenSet.DPoPSigner` and
  `TokenSet.DPoPNonce`. The core re-discovers the issuer, requires the same
  `sub`, and re-checks the subject's PDS and authorization server.
- `oauth.ErrReauthRequired` (a definitively rejected grant) means sign out and
  show the sign-in screen. Any other error keeps the session: retry with
  backoff and, if it persists, surface an inline "reconnecting" state. Never
  discard a session on a nonce or network complaint.
- Public clients should expect a session lifetime of about two weeks and
  access tokens shorter than 30 minutes [OAuth §Tokens and Session Lifetime], so
  re-authentication is normal, not exceptional. Refresh proactively at, say,
  half of the access token's lifetime so a request never fails on expiry.

## 8. Sign-out

Local, in this order: delete the session record (tokens, nonces, DID), then
destroy the DPoP key (delete the Keychain/Keystore entry), then clear in-memory
state. Destroying the key is what makes the abandoned tokens unusable to anyone
who later reads the device.

The atproto profile defines no token revocation endpoint, so sign-out cannot
tell the authorization server anything: the session ends when its refresh token
expires, or when the user deletes the OAuth session in the PDS's own session
management interface [OAuth §Authorization Interface]. See §10.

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

## 10. Open questions

These are unresolved or unverified; do not read them as agreed behaviour.

1. **Production domain.** Decided: app links/universal links on one origin,
   domain to be bought through marque.at. Development uses the GitHub Pages
   host above. Nothing has been checked against a real PDS yet.
2. **iOS callback.** Development uses a custom scheme (free Apple account, no
   Associated Domains). Production should move iOS to a universal link on the
   real domain once there is a paid Apple Developer account, since custom
   schemes can be claimed by another app (RFC 8252 §8.1).
3. **Native key handle → Go.** gomobile binds Go types into Swift/Kotlin, not
   Swift/Kotlin implementations into Go interfaces, so `dpop.Signer` cannot
   cross the binding directly. The likely answer is a reverse callback bridge
   (register a Java/Swift signing callback with the Go core at startup) or a
   cgo/Objective-C shim. Untested.
4. **Missing-nonce responses.** The profile says a client must reject a response
   that omits `DPoP-Nonce` when the request carried DPoP. The core currently
   treats an absent nonce as acceptable and only requires a retry when the
   server answers with `use_dpop_nonce`. Do real PDSes enforce the strict rule?
   If so, the core needs a stricter check.
5. **Token revocation.** No revocation endpoint exists in the profile, so
   sign-out is local only (§8). Confirm that deleting the session in the PDS web
   UI is the only server-side revocation path for a public native client.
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

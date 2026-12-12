# Sippy for the web

A free, installable private preview alongside the native apps. The same Go core
runs on the device as WebAssembly. A static origin serves files, and the
browser talks directly to AT Protocol providers. There is no app backend.

The Sippy pilot uses the studio’s check-in artwork and color roles from
`ae46776`. The assets live in this checkout and are included in the offline
shell. Sign-in may still show Wednesday Waffle. The provider identity, app
ID, storage, and protocol names remain unchanged.

## Try it locally

Use Go 1.26+, Node 22.12+ and npm. From this directory run

```sh
npm ci
npm run build
npm run preview
```

Open the printed **127.0.0.1** URL. Use that exact origin each time. The
loopback OAuth redirect and all local keys depend on it. For a phone, use
HTTPS on a dedicated host as described below.

1. Choose **Watch an example** to open the six encrypted fragments shared
   with the native playback tests. Seek to 0:29 and back to 0:03.
2. **Open camera** requests video and audio. Record, review, then **Encrypt &
   save**. You can also choose a local MP4, MOV or WebM with audio. After
   the service worker installs, reload offline and play a saved clip.
3. For an account on a Spaces-capable provider, **Sign in** with a handle
   or provider HTTPS URL. The latter also works around handles that publish
   only DNS records. Only the provider sees the login screen. A successful
   login alone does not establish support for Spaces.
4. **Upload privately** writes to a new member-list space without inviting
   anyone. It reuses that space for later uploads by this account in this
   browser. Keep the tab open. **Play from PDS** streams a fresh signed read.
   **Remove download** keeps the key and record. **Download** restores the
   authenticated ciphertext for offline use.

**Use test recordings.** The library belongs to this browser profile. Anyone
with access to the profile can play local videos after sign-out. The device key
is a non-exportable WebCrypto key in IndexedDB. Clearing site data, eviction,
switching browser storage contexts or losing this device can make an upload
unreadable. Signing back in does not recover keys. Forgetting a video deletes
the local key and cache and leaves the encrypted PDS record in place.
No group key agreement, friend delivery or cross-device recovery is implemented.

## How it works

- The camera first requests HEVC Main and AAC-LC from MediaRecorder.
  [Safari 18.4](https://webkit.org/blog/16574/webkit-features-in-safari-18-4/)
  and [Chrome 136](https://developer.chrome.com/release-notes/136) added
  HEVC recording. Availability depends on the phone and browser.
  Compatible camera clips are repackaged without decoding or encoding.
  To check a phone, record 10 seconds, save, look for “without re-encoding”,
  then play and seek past six seconds. Test Chrome and Samsung Internet
  separately on Galaxy phones. No account or upload is needed.
- Other captures and imported files use Mediabunny and WebCodecs
  to transcode and fragment the result, applying
  rotation and preserving aspect ratio. It targets HEVC Main (hvc1), up to
  1280×720 or 720×1280 at 30 fps and 1.8 Mbps, with 64 kbps mono AAC-LC.
  Keyframes are requested every two seconds. A small allowance for audio
  alignment keeps fragments near six seconds. Bitrate is a target, not a
  strict peak guarantee. Two minutes is a prompt. The 1,000-segment wire
  limit is checked at mux time.
- The full development build can use a threaded x265 worker at up to
  640×360 or 360×640, 24 fps and 650 kbps with at most four requested
  codec threads. It can also use a software AAC encoder. WebCodecs and
  input decoders are still needed. Unsupported combinations fail inline.
  No raw capture or alternative playback rendition can be published.
- The [media contract](../spec/media.md) authenticates the final segment
  count. Only after muxing can Go generate a fresh key, encrypt and hash
  each part. Blob objects hold the source and muxed output until then.
  Memory and temporary storage grow with clip length. App-managed storage
  contains ciphertext, public metadata and locally wrapped keys. Browsers
  may spool temporary blobs to disk.
- A dedicated worker serializes Go commands. Media moves in transferable
  byte arrays. OAuth uses the [public web configuration](../spec/oauth.md)
  with a per-login software DPoP key. Tokens are in worker memory for this
  tab only. Reload requires another login. Same-origin scripts can access
  device data, so keep this origin dedicated to this app.
- Uploads retry individual encrypted blobs, check each returned reference
  against the expected CID, size and MIME type, then create the record.
  Retrying after a reload resends the same ciphertext with the same record
  key. A lost create response is checked by reading the record. Web Locks
  serialize writes across tabs. Transfers run in the foreground.
- Signed downloads check the PDS record against the staged one, then verify
  the declared size, CID and AES-GCM tag of each blob. Media Source Extensions
  buffer the current segment and two ahead, dropping distant data as the
  user seeks. Safari's [ManagedMediaSource](https://developer.mozilla.org/en-US/docs/Web/API/ManagedMediaSource)
  path disables remote playback. Without MSE the app assembles the entire
  clip. If native HEVC playback also fails the capability check, the full
  build can decode in software and make a temporary AVC or VP9 rendition.
  This fallback takes more time and memory before playback starts.
- The versioned service worker caches an allowlist of app files, including
  the worker and any bundled software codecs. OAuth requests, private blobs
  and demo media are excluded. Test the demo online.

## Static hosting

Build for the exact root origin, with no trailing slash, path or port.

```sh
WAFFLE_ORIGIN=https://free.example npm run build
```

Publish only the generated `dist/` directory. Serve the generated app and
`/oauth/client-metadata.json` over HTTPS. The metadata must return JSON with
status 200. Internally rewrite `/oauth/callback` to `/index.html`, preserving
the browser URL and query. Suppress callback query strings in access logs.
Apply [the response headers](public/_headers) to pages and workers. A host
that reads `_headers` and `_redirects` can use the supplied files. Serve Wasm
as `application/wasm`, enable Brotli or gzip, and revalidate the unversioned
shell and service worker. The Go binary measured about 13 MB raw and 3.5 MB
gzipped on the development Mac.

With an origin configured, the build defaults to native browser codecs.
The build checks that neither optional codec package entered the bundle.
`WAFFLE_SOFTWARE_CODECS=1` includes the experimental fallback and requires
cross-origin isolation for software encoding. Review redistribution of
the actual FFmpeg and x265 binaries before offering that build publicly.
The [x265 project](https://x265.readthedocs.io/en/stable/introduction.html)
describes GPL and commercial licensing. The JS wrapper's license alone
does not describe the bundled binaries.

## Verification and release gates

The browser tests use installed Google Chrome, Playwright WebKit, ffmpeg and
ffprobe. Install the WebKit test binary with `npx playwright install webkit`
after `npm ci`. From the repository root run

```sh
scripts/test-core
scripts/test-pwa
```

To add a live, signed-out Snowglobe check, set `WAFFLE_SNOWGLOBE_PROXY` and
`NODE_EXTRA_CA_CERTS` to the [test proxy and CA](../docs/dev-snowglobe.md).
The runner routes only provider discovery and PAR through the test proxy.
It checks CORS preflights separately and stops before interactive login.

On 2026-12-12, desktop Chrome and WebKit on macOS encoded the eight-second
portrait fixture. FFprobe confirmed HEVC Main, AAC-LC, aspect ratio, frame
rate and a keyframe at the start of both fragments after the Go round trip.
FFmpeg decoded the result. Chrome also passed forced software encode and
playback, simulated camera capture, offline reload and a 128-second seek test.
The browser OAuth and PDS test uses an intercepted test provider including
a failed upload, retry, signed reads, re-download and corrupted blob.

Snowglobe accepted the Wasm client's PAR after a DPoP nonce challenge and
allowed the tested preflights. Still needed before a public launch:

- Verify actual sign-in, upload, read and removal policies on target PDSes.
  Check CORS on real responses including exposed DPoP nonce headers. The
  existing Go Snowglobe tests establish native transfer behavior separately.
- Exercise installed iOS and Android PWAs with real microphones, orientation
  changes, interruptions, low storage and long clips. Measure heat, memory
  and battery on a phone. Desktop WebKit does not establish iPhone behavior.
- Implement shared group keys and recovery in Go before friend delivery.
  Preserve the paid apps' advantages in hardware-backed keys, dependable
  background work and native camera and playback integration.

## Distribution checklist (2026-12-12)

- Build with `WAFFLE_ORIGIN` set and `WAFFLE_SOFTWARE_CODECS=0` for the
  browser-codec edition. Keep the entire `licenses/` directory. The footer
  links to Go's BSD terms, idb's ISC notice and Mediabunny's MPL 2.0 terms
  and versioned source. The build uses `tar` to package the installed MPL
  source. Verify the download on the deployed origin. See
  [Mozilla's MPL FAQ](https://www.mozilla.org/en-US/MPL/2.0/FAQ/).
- Keep the software-codec build local pending distribution review. The MIT
  HEVC wrapper embeds FFmpeg and x265 in the threaded worker. The separate
  AAC worker embeds LGPL FFmpeg. Bundling wrapper sources alone does not
  provide the underlying codecs' corresponding source or relinking materials.
  Review [FFmpeg's licensing guidance](https://ffmpeg.org/legal.html) and
  [x265's licensing options](https://x265.readthedocs.io/en/stable/introduction.html).
- Patent coverage is a separate question. Confirm how the platform codecs,
  the paid apps, and private video sent directly between users' PDSes are
  treated in launch markets. [Access Advance](https://accessadvance.com/vdp-pool-license-scope/)
  lists messaging in its distribution program. [Via LA](https://www.via-la.com/licensing-programs/aac/)
  distinguishes AAC codec products from distributing encoded audio.

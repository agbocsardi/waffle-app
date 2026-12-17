# Waffle media

How a waffle is recorded, stored and played. Decided 2026-12-10. The parts
marked **(spike)** are a proposal the encrypted-media spike must prove on real
phones before they are final.

## Goals

- As good a picture as possible in as small a file as possible.
- Playback starts within a second or two and can jump anywhere, back or forth,
  soon after it starts.
- No hard cut-off on length, and no worrying about any PDS's blob size limit.

## Recording

| | |
| --- | --- |
| Video | HEVC (H.265), Main profile, `hvc1` tag |
| Size | 720p or less: long side ≤ 1280, short side ≤ 720; aspect ratio kept |
| Frame rate | ≤ 30 fps |
| Quality | the platform's hardware encoder aims for constant quality, capped at 2.5 Mbps |
| Audio | AAC-LC, 64 kbps |
| Length | aim for 2 minutes; no cut-off at 2:00 (see below) |

**Length.** The recorder shows 2:00 as a target: after it the timer changes
colour and recording continues. The only hard limit is the lexicon's segment
count (1000 segments of about 6 s, roughly 100 minutes), which no normal waffle
reaches; the recorder stops there.

## Segments, like HLS

A waffle is not one file. It is stored the way HLS streams are: a small **init**
file (codec setup) and a list of **segments** of about 6 seconds each, every one
its own blob on the author's PDS.

- Fragmented MP4 (CMAF): the init is `ftyp`+`moov`; each segment is
  `moof`+`mdat` and starts on a keyframe.
- A keyframe every 2 seconds; segments are cut at the first keyframe after
  6 seconds. The last segment is shorter.
- At the bitrate cap a segment is about 2 MB, so every blob stays far below any
  PDS's per-blob limit (the lowest seen is 5 MB). Length is bounded by the
  account's storage, not by a blob limit.

**Why.** Seeking needs no special server support: to jump to 1:30 the player
looks up the segment covering 1:30 in the record, fetches that one blob,
decrypts it and plays. Uploads retry segment by segment. Uploading while still
recording is possible later.

## The record is the playlist

`app.waffle.temp.video` with `media` = `app.waffle.temp.defs#encryptedMedia`:

| Field | Required | Meaning |
| --- | --- | --- |
| `scheme` | yes | `app.waffle.temp.defs#schemeSegmentedAesGcmV1` |
| `init` | yes | encrypted init blob |
| `segments` | yes | ordered list of `{ blob, durationMs }`, 1 to 1000 entries |
| `poster` | no | encrypted still frame (JPEG) |
| `metadata` | no | encrypted private JSON blob (on-device timestamped transcript and future per-video metadata) |
| `key` | yes (target) | open union describing how readers obtain the per-video CEK; see [group-keys.md](group-keys.md) (`keyRef`/`wrappedKey` remain temporary placeholders in `core/waffle` until ported) |

A segment's start time is the sum of the durations before it; it is computed by
the core, never stored, so the record cannot disagree with itself. Blob
references are content hashes (CIDs), so no segment can be swapped.

All blobs are `application/octet-stream`: init ≤ 200 kB, segment ≤ 5 MB, poster
≤ 1.1 MB, metadata ≤ 1 MB. Segment durations are 1 ms to 60 s.

`plainMedia` (one unencrypted `video/mp4`) stays for development and tests only.
The apps never publish it.

## Encryption

Implemented in [`core/media`](../core/media/media.go), which is the reference
sealer and opener; this section is the contract for anyone building these blobs
outside it.

- Each waffle gets a fresh random 256-bit content key.
- Every blob (init, each segment, poster, optional metadata) is sealed
  separately with AES-256-GCM under that key. The sealed bytes are the
  ciphertext plus the 16-byte tag, so encryption adds 16 bytes per blob and
  compresses nothing; video is compressed before it is encrypted.
- The 12-byte nonce is derived from the blob's place and never stored; a sealed
  blob is exactly `ciphertext ‖ tag`:

  | Nonce bytes | Value |
  | --- | --- |
  | 0 | blob kind: 1 init, 2 segment, 3 poster, 4 metadata |
  | 1–3 | zero |
  | 4–11 | segment index as uint64 big-endian; 0 for init, poster and metadata |

- Associated data binds each blob to its place:

  ```
  scheme UTF-8 bytes ‖ 0x00 ‖ kind ‖ index as uint32 big-endian ‖
  count as uint32 big-endian
  ```

  `count` is the video's segment count for every kind, so a blob moved to
  another position, another video or a shorter segment list fails to
  authenticate. The `0x00` separates the scheme name from the binary fields;
  encrypted, truncated or extended bytes fail too. The key is unique per video,
  so a nonce only has to be unique within one video.
- Init, poster and metadata live at index 0; a segment's index is below `count`.
- The content key reaches readers through `encryptedMedia.key` as defined in
  [group-keys.md](group-keys.md).

### Encrypted metadata blob (kind 4)

The optional `metadata` blob holds private per-video metadata that must never
be visible to PDSes — primarily on-device timestamped transcripts powering
copyable reply snippets (`0:29 re:"<snippet>"`).

Before sealing (as blob kind `4`, index `0`), it is UTF-8 JSON (≤ 1 MB sealed):

```json
{
  "v": 1,
  "language": "en",
  "transcript": [
    { "startMs": 0, "endMs": 4200, "text": "Hey everyone..." },
    { "startMs": 29000, "endMs": 33500, "text": "and then the cat jumped in the soup" }
  ]
}
```

- `v` (integer, required): format version, currently `1`. Readers ignore
  unknown fields and treat an unknown future `v` as unreadable metadata without
  failing video playback.
- `language` (string, optional): BCP 47 tag reported by the on-device speech
  recognizer (e.g. `"en"`, `"hu"`).
- `transcript` (array, optional): ordered list of `{ startMs, endMs, text }`
  segments (`0 <= startMs <= endMs`, UTF-8 `text`, whitespace collapsed to one
  line). Viewers pick the segment overlapping `positionMs`, or the most
  recently finished segment within a 2-second grace window (`SnippetGraceMs`)
  so tapping Reply right after a sentence still quotes it. Formatted by
  `core/media.FormatReplySnippet` as `0:29 re:"<snippet>"` (`1:02:09` for
  clips of at least one hour, or bare `0:29` when no transcript covers that
  timestamp). When copying a viewer's After-sheet note,
  `core/media.FormatNoteReply` puts the quote on line 1 and `> <note>` on line 2
  (or `0:29 > <note>` when no transcript covers that timestamp, with an optional
  sender prefix when notes span multiple senders).
- Future private fields (e.g. `caption`, `chapters`) can be added inside this
  encrypted JSON without modifying the AT Protocol lexicon.

## Upload

1. Record into segments.
2. Encrypt each blob.
3. Upload the init, segments and poster with `uploadBlob`, each retried on its
   own, in the background.
4. Write the record once every blob is uploaded.

A PDS deletes blobs no record references after some time, so step 4 must
follow soon after the last upload (spike: measure that window).

## Playback

- The core reads the record, computes segment start times, fetches and decrypts
  blobs, and hands the app plain fMP4 bytes.
- The app builds a local HLS media playlist (`EXT-X-MAP` for the init, one
  `EXTINF` per segment) and plays it with the system player: AVPlayer through a
  loopback HTTP server on iOS (the resource-loader approach did not deliver HLS
  segments in the simulator spike), Media3 with a custom data source on Android.
- New waffles are fetched in the background when they arrive, so most play from
  local storage. Opening one before then streams segment by segment.

**(spike)** `mobile.OpenEncryptedMedia` currently opens the blobs from a local
directory, one file per CID, instead of fetching them: only the fetch is a
stand-in. It validates the record, hashes each file against its CID before
decrypting it, and answers `CodecInit()` and `Segment(i)` in plain fMP4.

### The local playlist

It is a VOD playlist over the record's own segments, not a stream the app
muxes: the init and each segment the player asks for come from `CodecInit()` and
`Segment(i)`.

```
#EXTM3U
#EXT-X-VERSION:7
#EXT-X-TARGETDURATION:6
#EXT-X-MEDIA-SEQUENCE:0
#EXT-X-PLAYLIST-TYPE:VOD
#EXT-X-MAP:URI="init.mp4"
#EXTINF:6.000,
seg0.m4s
#EXTINF:6.000,
seg1.m4s
#EXTINF:6.000,
seg2.m4s
#EXTINF:6.000,
seg3.m4s
#EXTINF:6.000,
seg4.m4s
#EXTINF:5.042,
seg5.m4s
#EXT-X-ENDLIST
```

- `EXT-X-VERSION:7`, the version that covers fragmented MP4 with `EXT-X-MAP`
  and HEVC.
- `EXT-X-TARGETDURATION` is the longest segment duration rounded up to a whole
  second: `ceil(max(SegmentDurationMs(i)) / 1000)`.
- One `EXTINF` per segment, `SegmentDurationMs(i)` in seconds with three
  decimals, in play order.
- `EXT-X-ENDLIST` in the same write: the video is not live, so the player must
  not wait for more segments.
- The URIs are the app's own names. Its loopback server (iOS) or data source
  (Android) maps `init.mp4` to `CodecInit()` and `seg<i>.m4s` to `Segment(i)`, so
  neither ever sees a sealed blob.
- A seek to `positionMs` uses `SegmentAt(positionMs)` to know which segment must
  be ready first.

The committed demo fixture (`fixtures/media/demo-encrypted`, generated by
`scripts/make-encrypted-demo`) is one such record: 35 s of HEVC at 360x640,
six segments of 6 s, a poster, and the public demo key the apps load with
`mobile.DemoMediaKey()`. It is test material only.

## The spike must prove

1. Both hardware encoders write HEVC fMP4 segments as above (AVAssetWriter
   segment output; Media3 Transformer or muxer).
2. Both players play the decrypted segments from a local playlist and seek to
   any point within about a second.
3. Upload of ~20 blobs then the record works on Snowglobe spaces, and how long
   an unreferenced blob survives.
4. Space blob reads have no limits on blob count per record.

### Measured on Snowglobe

Live run 2026-12-10 against the local Snowglobe network (Alice on `pds-a`,
Bob on `pds-b`, through its proxy): 20 segments of 2 MiB plus a 1 kB init and a
50 kB poster, each sealed with `core/media` and uploaded as its own
`application/octet-stream` blob; then the record; then a cross-PDS member read
and decrypted all 22 blobs.

| Step | Measurement |
| --- | --- |
| Upload, one 2 MiB segment (sealed) | 77–302 ms, usually 90–140 ms |
| Upload, 1 kB init / 50 kB poster | 108 ms / 57 ms |
| Upload, all 22 blobs (40 MiB) | 2.5 s |
| Read + decrypt, one 2 MiB segment | 620 ms – 1.0 s |
| Read + decrypt, all 22 blobs (40 MiB) | 16.3 s |
| `Range: bytes=0-1023` on a segment | not honoured by the Snowglobe PDS tested that day: `200` with the whole 2 097 168-byte blob, no `Content-Range`. Other PDS versions may differ; the segment design does not depend on it |
| Unreferenced blob after waiting | a 2 MiB segment left unreferenced for 5 min could still be attached to a new record, then read and decrypted. Reading it while unreferenced was not tested |

- [x] 3 — 22 sealed blobs then the record uploaded and read back as a
  cross-PDS member; an uploaded blob could still be attached to a record after
  5 minutes unreferenced (a lower bound, not the PDS's actual clean-up time).
- [x] 4 — one record's 20 segment blobs were all read back and decrypted to
  their original bytes; no per-record blob limit was hit.

### Measured on the iOS simulator

2026-12-10, iPhone simulator (iOS 27.2) on an Apple-silicon Mac, the committed
demo fixture (35 s, six HEVC segments) through `OpenEncryptedMedia`, DEBUG
screen Settings → Developer → Encrypted playback test.

- **Delivery:** AVPlayer does not ask an `AVAssetResourceLoaderDelegate` for
  HLS media segments, so a custom URL scheme stalls on the first segment. The
  app instead serves the playlist, init and segments from memory over a
  loopback HTTP server (`127.0.0.1`, random port, random path token, `Range`
  supported), started and stopped with the player. Decrypted bytes are never
  written to disk.
- **Open → playback-position proxy:** 573 ms, including opening the record
  and decrypting the init and first segment. The timer stops when playback is
  `.playing` and its position advances past zero, not on a rendered-frame signal.
- **Exact-seek playback-position proxy** (zero tolerance; 0:03, 0:14, 0:29,
  0:08, run twice): 47 / 60 / 113 ms min / median / max. The timer stops when
  playback is `.playing` within 0.2 s of the target; this is not visible-frame
  latency. Seeks into a not-yet-played segment (0:14, 0:29) take ~100 ms,
  including the core decrypting it.
- Simulator numbers: a phone decodes HEVC in hardware but has a slower CPU, so
  confirm on a device. Audio was not checked by ear.

- [x] 2 (iOS, simulator) — plays and seeks; the playback-position proxy is
  well under a second. Visible-frame latency still needs verification on a device.

### Measured on the Android emulator

2026-12-10, `waffle-spike` AVD (Android 16) on an Apple-silicon Mac, the
committed demo fixture (35 s, six HEVC segments) through `OpenEncryptedMedia`,
debug screen Settings → Developer → Encrypted playback test. The host was under
heavy load from other emulators (load average ~100).

- **Delivery:** Media3 `HlsMediaSource` over a custom `DataSource` on a
  `waffle-media:` scheme. It answers the playlist, init and each segment from
  the core in memory; nothing decrypted is written to disk. The sealed fixture
  is copied once from the APK into the cache, because the core reads one file
  per CID.
- **Decoders:** `c2.goldfish.hevc.decoder` (the emulator's host-backed HEVC)
  and `c2.android.aac.decoder`.
- **Player preparation → first frame:** 1372 ms on the first opening,
  904 ms on a subsequent opening. These historical timings exclude the fixture
  copy, core source opening and playlist construction: their timer began after
  those steps. The screen now starts its timer before fixture loading; no new
  end-to-end measurements have been taken.
- **Seeks** (0:03, 0:14, 0:29, 0:08, run twice; time to the first rendered
  frame within 1.5 s of the target): 222 / ~805 / 1041 ms min / median / max;
  no errors.
- Emulator numbers under load: confirm on a device. Audio was not checked by
  ear.

- [x] 2 (Android, emulator) — plays and seeks anywhere in about a second.

### Browser staging

The browser uses the same wire format. Once muxing determines all durations,
`waffle.NewSealer` fixes the count and creates a fresh key. Feed the init at
index -1, then segments from 0 in order. Persist the returned ciphertext for
retries. Only a complete set yields a record and a separate local key. As in
the playback spike, key distribution is outside this format. No group key,
plaintext key or demo key is published. `VideoRecord.OpenPart` checks the
record, size, raw CID and GCM tag before returning player bytes.

### Free web preview

The browser first requests HEVC Main and AAC-LC from MediaRecorder.
After review, camera captures within the dimension, average frame rate
and average video bitrate limits can be remuxed without re-encoding.
The worker checks the resulting codec strings, fragment sizes, durations
and opening video keyframes before handing the fragments to the core.
If copying fails or a check fails, the original capture follows the same
WebCodecs conversion path as imported files. The optional software path
trades resolution for encoding time (360p at 24 fps). The recorders request
two-second keyframes and accept up to 50 ms of audio alignment around a
six-second fragment boundary. The last duration uses the muxed track end.
The two-minute indicator changes color while recording continues. The
browser learns the final count during muxing and rejects over 1,000 parts.

Playback uses MediaSource or ManagedMediaSource when the recorded codecs
are supported. The fallback uses a local Blob and may transcode a temporary
playback copy. Only the authenticated HEVC/AAC fragments are uploaded.
See the [web preview notes](../pwa/README.md) for measurements and limits.

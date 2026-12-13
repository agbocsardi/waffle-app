import {
  Input,
  MP4,
  BlobSource,
  Conversion,
  Output,
  Mp4OutputFormat,
  WebMOutputFormat,
  BufferTarget,
  canEncodeVideo,
} from 'mediabunny'

async function codecs(init) {
  const input = new Input({ formats: [MP4], source: new BlobSource(new Blob([init])) })
  try {
    const video = await (await input.getPrimaryVideoTrack()).getCodecParameterString()
    const audio = await (await input.getPrimaryAudioTrack()).getCodecParameterString()
    return 'video/mp4; codecs="' + video + ', ' + audio + '"'
  } finally {
    input.dispose()
  }
}

// Last resort for systems without native HEVC playback. This temporary
// rendition is never persisted, hashed or passed to the uploader.
async function compatibilityCopy(blob, report, signal) {
  const { registerHevcDecoder } = SOFTWARE_CODECS && (await import('@snazzah/mediabunny-hevc'))
  registerHevcDecoder({ threads: 2 })
  const input = new Input({ formats: [MP4], source: new BlobSource(blob) })
  try {
    const avc = await canEncodeVideo('avc')
    const target = new BufferTarget()
    const output = new Output({
      format: avc ? new Mp4OutputFormat() : new WebMOutputFormat(),
      target,
    })
    const job = await Conversion.init({
      input,
      output,
      tracks: 'primary',
      video: { codec: avc ? 'avc' : 'vp9', bitrate: 1400000 },
      audio: { codec: avc ? 'aac' : 'opus' },
    })
    if (!job.isValid || job.utilizedTracks.length !== 2)
      throw Error('This browser cannot play HEVC and AAC. Try Safari or Chrome on another device.')
    job.onProgress = (p) => report('Preparing playback · ' + Math.floor(100 * p) + '%')
    signal.throwIfAborted()
    const cancel = () => job.cancel()
    signal.addEventListener('abort', cancel, { once: true })
    try {
      await job.execute()
    } finally {
      signal.removeEventListener('abort', cancel)
    }
    return new Blob([target.buffer], { type: avc ? 'video/mp4' : 'video/webm' })
  } finally {
    input.dispose()
  }
}

function once(target, event, signal) {
  return new Promise((resolve, reject) => {
    const clean = () => {
      target.removeEventListener(event, ok)
      target.removeEventListener('error', fail)
      signal.removeEventListener('abort', fail)
    }
    const ok = () => {
      clean()
      resolve()
    }
    const fail = () => {
      clean()
      reject(signal.reason || Error('The player could not decode this video.'))
    }
    target.addEventListener(event, ok)
    target.addEventListener('error', fail)
    signal.addEventListener('abort', fail, { once: true })
  })
}

export async function play(video, source, signal, report, fail) {
  const { starts, duration, part } = source
  signal.throwIfAborted()
  const init = await part(-1)
  const mime = await codecs(init)
  signal.throwIfAborted()
  const Media = window.MediaSource || window.ManagedMediaSource
  let url
  function attach(object) {
    signal.throwIfAborted()
    video.disableRemotePlayback = true
    video.src = url = URL.createObjectURL(object)
    signal.addEventListener(
      'abort',
      () => {
        video.pause()
        video.removeAttribute('src')
        video.load()
        URL.revokeObjectURL(url)
      },
      { once: true },
    )
  }
  video.addEventListener('error', () => fail(Error('This browser could not play the video.')), {
    signal,
  })
  function ready() {
    report('')
    video.play().catch(() => {
      /* The platform may require a tap on Play. */
    })
  }
  if (!Media?.isTypeSupported(mime)) {
    const native = video.canPlayType(mime)
    if (!native && !SOFTWARE_CODECS)
      throw Error('This device can’t play HEVC. Try a different browser or device.')
    const parts = [init]
    for (let i = 0; i < starts.length; i++) {
      signal.throwIfAborted()
      report('Opening · ' + (i + 1) + ' of ' + starts.length)
      parts.push(new Blob([await part(i)]))
    }
    const blob = new Blob(parts, { type: 'video/mp4' })
    parts.length = 0
    attach(SOFTWARE_CODECS && !native ? await compatibilityCopy(blob, report, signal) : blob)
    ready()
    return
  }
  const media = new Media()
  const opened = once(media, 'sourceopen', signal)
  attach(media)
  await opened
  const buffer = media.addSourceBuffer(mime)
  async function append(data) {
    signal.throwIfAborted()
    buffer.appendBuffer(data)
    await once(buffer, 'updateend', signal)
  }
  await append(init)
  media.duration = duration / 1000
  const position = () =>
    Math.max(
      0,
      starts.findLastIndex((ms) => ms <= video.currentTime * 1000),
    )
  function buffered(i) {
    const middle = (starts[i] + (starts[i + 1] ?? duration)) / 2000
    const ranges = buffer.buffered
    for (let r = 0; r < ranges.length; r++)
      if (ranges.start(r) <= middle && middle <= ranges.end(r)) return true
    return false
  }
  async function trim(at) {
    const before = starts[at - 1] / 1000
    const after = starts[at + 3] / 1000
    if (at > 1 && buffer.buffered.length && buffer.buffered.start(0) < before - 0.1) {
      buffer.remove(0, before)
      await once(buffer, 'updateend', signal)
    }
    const ranges = buffer.buffered
    if (ranges.length && ranges.end(ranges.length - 1) > after + 0.1) {
      buffer.remove(after, Infinity)
      await once(buffer, 'updateend', signal)
    }
  }
  let pumping = false,
    started = false,
    failed = false
  // A seek supersedes pending prefetch. Keep only the current, adjacent and
  // next two fragments; the source buffer can also evict data independently.
  async function pump() {
    if (pumping || failed || signal.aborted) return
    pumping = true
    try {
      const requested = new Set()
      while (!signal.aborted) {
        const at = position()
        const next = [at, at + 1, at + 2].find(
          (i) => i < starts.length && !requested.has(i) && !buffered(i),
        )
        if (next === undefined) break
        requested.add(next)
        const data = await part(next)
        signal.throwIfAborted()
        const current = position()
        if (next < current || next > current + 2) continue
        await trim(current)
        await append(data)
        if (!started) {
          started = true
          ready()
        }
        if (next === starts.length - 1 && media.readyState === 'open') media.endOfStream()
      }
    } catch (err) {
      failed = true
      if (!signal.aborted) fail(err)
    } finally {
      pumping = false
    }
  }
  for (const event of ['timeupdate', 'seeking', 'waiting'])
    video.addEventListener(event, pump, { signal })
  await pump()
}

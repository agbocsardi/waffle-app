import {
  VideoSample,
  EncodedPacketSink,
  Input,
  MP4,
  QTFF,
  WEBM,
  MATROSKA,
  BlobSource,
  Output,
  Mp4OutputFormat,
  NullTarget,
  Conversion,
  canEncodeVideo,
  canEncodeAudio,
} from 'mediabunny'

function size(width, height, software) {
  const scale = Math.min(
    1,
    (software ? 640 : 1280) / Math.max(width, height),
    (software ? 360 : 720) / Math.min(width, height),
  )
  const even = (n) => Math.max(2, 2 * Math.round((n * scale) / 2))
  return {
    width: even(width),
    height: even(height),
    frameRate: software ? 24 : 30,
    bitrate: software ? 650000 : 1800000,
  }
}

async function verifyFragments(parts, durations) {
  if (parts[0].size > 200000 - 16) throw Error('Large initialization segment')
  for (const [i, duration] of durations.entries()) {
    const part = parts[i + 1]
    if (duration < 1 || duration > 8200 || part.size > 5000000 - 16)
      throw Error('Incompatible recording segment')
    const fragment = new Input({
      formats: [MP4],
      source: new BlobSource(new Blob([parts[0], part])),
    })
    try {
      const sink = new EncodedPacketSink(await fragment.getPrimaryVideoTrack())
      const first = await sink.getFirstPacket({ verifyKeyPackets: true })
      if (first?.type !== 'key') throw Error('Missing random access frame')
    } finally {
      fragment.dispose()
    }
  }
}

async function encode(file, forceSoftware, direct = false) {
  const input = new Input({ formats: [MP4, QTFF, WEBM, MATROSKA], source: new BlobSource(file) })
  try {
    const video = await input.getPrimaryVideoTrack(),
      audio = await input.getPrimaryAudioTrack()
    if (!video || !audio) throw Error('Choose a video with sound.')
    const w = await video.getDisplayWidth(),
      h = await video.getDisplayHeight()
    if (direct) {
      if (
        Math.max(w, h) > 1280 ||
        Math.min(w, h) > 720 ||
        !/^(hvc1|hev1)\.1\./.test(await video.getCodecParameterString()) ||
        (await audio.getCodecParameterString()) !== 'mp4a.40.2'
      )
        throw Error('Capture needs conversion')
      const stats = await video.computePacketStats()
      if (!(stats.averagePacketRate <= 30 && stats.averageBitrate <= 2500000))
        throw Error('Capture exceeds video limits')
    }
    const software =
      !direct && (forceSoftware || !(await canEncodeVideo('hevc', size(w, h, false))))
    if (software && !SOFTWARE_CODECS)
      throw Error('HEVC encoding is unavailable on this device. Try a different browser or device.')
    if (SOFTWARE_CODECS && software) {
      if (!crossOriginIsolated)
        throw Error('Software HEVC needs cross-origin isolation. Check the static host headers.')
      const { registerHevcEncoder } = await import('@snazzah/mediabunny-hevc')
      registerHevcEncoder({ threads: Math.min(4, navigator.hardwareConcurrency || 2) })
    }
    if (
      !direct &&
      SOFTWARE_CODECS &&
      (await video.getCodec()) === 'hevc' &&
      !(await video.canDecode())
    ) {
      const { registerHevcDecoder } = await import('@snazzah/mediabunny-hevc')
      registerHevcDecoder({ threads: 2 })
    }
    const sound = { bitrate: 64000, sampleRate: 48000, numberOfChannels: 1 }
    if (!direct && SOFTWARE_CODECS && (forceSoftware || !(await canEncodeAudio('aac', sound)))) {
      const { registerAacEncoder } = await import('@mediabunny/aac-encoder')
      registerAacEncoder()
    }
    // Blob parts can be spooled by the browser. Do not retain frame buffers or
    // assemble a second, monolithic MP4 in the JavaScript heap.
    const parts = [],
      starts = []
    let ftyp, moof
    const output = new Output({
      target: new NullTarget(),
      format: new Mp4OutputFormat({
        fastStart: 'fragmented',
        minimumFragmentDuration: 5.95,
        onFtyp: (data) => (ftyp = data),
        onMoov: (data) => parts.push(new Blob([ftyp, data])),
        onMoof(data, _, time) {
          if (starts.length >= 1000) throw Error('This recording exceeds the 1,000 segment limit.')
          starts.push(Math.round(time * 1000))
          moof = data
        },
        onMdat(data) {
          parts.push(new Blob([moof, data]))
          moof = null
        },
      }),
    })
    const conversion = await Conversion.init({
      input,
      output,
      tracks: 'primary',
      tags: {},
      copy: direct ? { mode: 'forced' } : undefined,
      video: direct
        ? { codec: 'hevc' }
        : {
            codec: 'hevc',
            process: SOFTWARE_CODECS && software ? planar : undefined,
            ...size(w, h, software),
            keyFrameInterval: 2,
            allowTransformationMetadata: false,
            fit: 'contain',
          },
      audio: direct ? { codec: 'aac' } : { codec: 'aac', ...sound, forceTranscode: true },
    })
    if (!conversion.isValid || conversion.utilizedTracks.length !== 2)
      throw Error(
        'This browser cannot convert both picture and sound. Try a different source or browser.',
      )
    let percent = -1
    conversion.onProgress = (p) => {
      const next = Math.floor(100 * p)
      if (next !== percent) postMessage({ percent: (percent = next), direct, software })
    }
    await conversion.execute()
    if (!starts.length || starts.length !== parts.length - 1)
      throw Error('The encoder produced no complete movie.')
    // Use the muxed track end, including any resampling or encoder delay.
    const result = new Input({ formats: [MP4], source: new BlobSource(new Blob(parts)) })
    try {
      const end = Math.round(1000 * (await result.computeDuration()))
      const v = await (await result.getPrimaryVideoTrack()).getCodecParameterString()
      const a = await (await result.getPrimaryAudioTrack()).getCodecParameterString()
      if (!v?.startsWith('hvc1.1.') || a !== 'mp4a.40.2')
        throw Error('The encoder did not produce HEVC Main and AAC-LC.')
      starts[0] = 0
      const durations = starts.map((start, i) => (starts[i + 1] ?? end) - start)
      if (direct) await verifyFragments(parts, durations)
      postMessage({ parts, durations, software, direct })
    } finally {
      result.dispose()
    }
  } finally {
    input.dispose()
  }
}

onmessage = async ({ data }) => {
  if (data.recorded && !data.forceSoftware) {
    try {
      return await encode(data.file, false, true)
    } catch {
      /* Browser capture settings are advisory. Convert from the original. */
    }
  }
  await encode(data.file, data.forceSoftware).catch((e) => postMessage({ error: e.message }))
}

// WebCodecs only guarantees explicit conversion to RGB. The software
// encoder expects tightly packed I420 even after a canvas resize.
let surface
function planar(sample) {
  const w = sample.displayWidth,
    h = sample.displayHeight
  if (!surface || surface.canvas.width !== w || surface.canvas.height !== h)
    surface = new OffscreenCanvas(w, h).getContext('2d', { willReadFrequently: true })
  const ctx = surface
  sample.draw(ctx, 0, 0, w, h)
  const rgba = ctx.getImageData(0, 0, w, h).data
  const n = w * h,
    yuv = new Uint8Array((n * 3) / 2)
  let u = n,
    v = n + n / 4
  // Studio-range BT.601. Subsample chroma over each 2x2 square.
  for (let y = 0; y < h; y += 2)
    for (let x = 0; x < w; x += 2) {
      let r = 0,
        g = 0,
        b = 0
      for (let j = 0; j < 4; j++) {
        const i = (y + (j >> 1)) * w + x + (j & 1),
          k = 4 * i
        const red = rgba[k],
          green = rgba[k + 1],
          blue = rgba[k + 2]
        r += red
        g += green
        b += blue
        yuv[i] = 16 + ((66 * red + 129 * green + 25 * blue + 128) >> 8)
      }
      yuv[u++] = 128 + ((-38 * r - 74 * g + 112 * b + 512) >> 10)
      yuv[v++] = 128 + ((112 * r - 94 * g - 18 * b + 512) >> 10)
    }
  return new VideoSample(yuv, {
    format: 'I420',
    codedWidth: w,
    codedHeight: h,
    timestamp: sample.timestamp,
    duration: sample.duration,
  })
}

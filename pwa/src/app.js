import { call } from './core.js'
import { list, remove, upload, download, evict, save, source, protect, recover } from './library.js'

const el = (id) => document.getElementById(id)
const video = el('video')
let did, task, stream, recorder, recognition, timer, url, file, recorded, transcript, activeMedia
let captionsEnabled = true
let typeaheadTimer, typeaheadSeq = 0
const show = (id, yes = true) => (el(id).hidden = !yes)
const report = (message) => (el('status').textContent = message)
const clock = (seconds) =>
  Math.floor(seconds / 60) + ':' + String(Math.floor(seconds % 60)).padStart(2, '0')
const date = new Intl.DateTimeFormat(undefined, {
  month: 'short',
  day: 'numeric',
  hour: 'numeric',
  minute: '2-digit',
})
el('today').textContent = new Date().toLocaleDateString(undefined, { weekday: 'long' })

function stopCamera() {
  clearInterval(timer)
  if (recognition) {
    try {
      recognition.stop()
    } catch {
      /* ignore */
    }
    recognition = null
  }
  if (recorder?.state === 'recording') recorder.stop()
  recorder = null
  for (const track of stream?.getTracks() || []) track.stop()
  stream = null
  video.srcObject = null
}

function clear() {
  document.querySelector('form button').disabled = false
  el('record').disabled = false
  task?.abort()
  task = null
  stopCamera()
  video.pause()
  video.removeAttribute('src')
  video.load()
  if (url) URL.revokeObjectURL(url)
  url = file = activeMedia = null
  video.controls = false
  video.muted = false
  video.style.transform = ''
  video.hidden = false
  el('captions').textContent = ''
  show('captions', false)
  for (const id of [
    'record',
    'timer',
    'again',
    'save',
    'reply',
    'captionsToggle',
    'cancel',
    'auth',
  ])
    show(id, false)
  report('')
}

function studio(title) {
  clear()
  window.scrollTo(0, 0)
  show('library', false)
  show('account', false)
  show('studio')
  show('back')
  el('heading').textContent = title
  task = new AbortController()
  return task.signal
}

async function home(message = '') {
  clear()
  show('studio', false)
  show('library')
  show('account')
  report(message)
  await render()
}

function error(err) {
  if (err.name === 'AbortError') return
  report(
    err.name === 'QuotaExceededError'
      ? 'Storage is full. Free up some space and try again.'
      : err.message,
  )
}

function action(text, fn) {
  const b = document.createElement('button')
  b.textContent = text
  b.className = 'outline'
  b.onclick = fn
  return b
}

async function render() {
  const clips = await list()
  el('items').replaceChildren()
  for (const clip of clips) {
    const accountMatches = did && (!clip.did || clip.did === did)
    const signIn = () => {
      show('auth')
      el('auth').scrollIntoView()
    }
    const row = action('', () =>
      clip.remoteOnly && !accountMatches ? signIn() : watch(clip, clip.remoteOnly),
    )
    row.className = 'clip'
    row.innerHTML = '<span class="play">▶</span><span></span><span>›</span>'
    const info = document.createElement('small')
    info.textContent =
      clock(clip.record.durationMs / 1000) +
      ' · ' +
      (clip.remoteOnly
        ? 'On PDS only'
        : clip.published
          ? 'Private upload · Offline'
          : 'On this device')
    row.children[1].textContent = date.format(clip.created)
    row.children[1].append(info)
    const actions = document.createElement('div')
    actions.className = 'row actions'
    const label = clip.published ? 'Play from PDS' : 'Upload privately'
    actions.append(
      action(
        accountMatches
          ? label
          : did
            ? 'Switch account'
            : 'Sign in to ' + (clip.published ? 'download' : 'upload'),
        () => {
          if (!accountMatches) return signIn()
          if (clip.published) watch(clip, true)
          else transfer(clip, upload)
        },
      ),
    )
    if (accountMatches && clip.published) {
      actions.append(
        action(clip.remoteOnly ? 'Download' : 'Remove download', async () => {
          if (clip.remoteOnly) return transfer(clip, download)
          try {
            await evict(clip.id)
            await home('Removed the offline video. Its key is still on this device.')
          } catch (err) {
            error(err)
          }
        }),
      )
    }
    const removeButton = action(clip.published ? 'Forget video' : 'Remove', () => {
      const warning = document.createElement('small')
      warning.textContent = clip.published
        ? 'This deletes your only key. The encrypted upload will stay on your PDS.'
        : 'This permanently deletes the recording from this device.'
      actions.replaceChildren(
        warning,
        action(clip.published ? 'Delete key' : 'Delete local copy', async () => {
          try {
            await navigator.locks.request('waffle-upload', () => remove(clip.id))
            await render()
          } catch (err) {
            error(err)
          }
        }),
        action('Keep', render),
      )
    })
    actions.append(removeButton)
    el('items').append(row, actions)
  }
}

async function watch(clip, remote) {
  const signal = studio(remote ? 'Private upload' : clip ? 'Your video' : 'Example check-in')
  video.controls = true
  report(remote ? 'Downloading from your PDS…' : 'Opening encrypted video…')
  try {
    const [{ play }, media] = await Promise.all([import('./player.js'), source(clip, remote)])
    signal.throwIfAborted()
    activeMedia = { media, metaPromise: null, metadata: null }
    show('reply')
    activeMedia.metaPromise = media.metadata().catch(() => null)
    activeMedia.metaPromise.then((meta) => {
      if (signal.aborted || !activeMedia || activeMedia.media !== media) return
      if (meta?.transcript?.length) {
        activeMedia.metadata = meta
        captionsEnabled = true
        el('captionsToggle').textContent = 'Hide captions'
        el('captionsToggle').setAttribute('aria-pressed', 'true')
        show('captionsToggle')
        updateCaptions()
      }
    })
    await play(video, media, signal, report, (err) => {
      if (!signal.aborted) error(err)
    })
  } catch (err) {
    if (!signal.aborted) error(err)
  }
}

function updateCaptions() {
  const segs = activeMedia?.metadata?.transcript
  if (!captionsEnabled || !segs?.length) {
    el('captions').textContent = ''
    show('captions', false)
    return
  }
  const ms = Math.max(0, Math.round((video.currentTime || 0) * 1000))
  const hit = segs.find((s) => ms >= s.startMs && ms <= s.endMs)
  el('captions').textContent = hit ? hit.text : ''
  show('captions', Boolean(hit))
}

function toggleCaptions() {
  captionsEnabled = !captionsEnabled
  el('captionsToggle').textContent = captionsEnabled ? 'Hide captions' : 'Show captions'
  el('captionsToggle').setAttribute('aria-pressed', String(captionsEnabled))
  updateCaptions()
}

async function copyReply() {
  if (!activeMedia) return
  try {
    if (!activeMedia.metaPromise) {
      activeMedia.metaPromise = activeMedia.media.metadata().catch(() => null)
    }
    const metadata = (await activeMedia.metaPromise) || {}
    const positionMs = Math.max(0, Math.round((video.currentTime || 0) * 1000))
    const snippet = await call('formatReply', { metadata, positionMs })
    if (navigator.clipboard?.writeText) {
      await navigator.clipboard.writeText(snippet).catch(() => {})
    }
    report('Copied: ' + snippet)
  } catch (err) {
    error(err)
  }
}

async function transfer(clip, operation) {
  const saving = operation === download
  const signal = studio(saving ? 'Save offline' : 'Private upload')
  video.hidden = true
  report('Keep Sippy open until the transfer finishes.')
  try {
    if (saving) await download(clip, report, signal)
    else await upload(clip, did, report, signal)
    if (!signal.aborted)
      await home(
        saving
          ? 'Downloaded for offline playback.'
          : 'Uploaded privately. Choose Play from PDS to download and watch.',
      )
  } catch (err) {
    if (!signal.aborted)
      await home(
        saving
          ? 'Download incomplete. ' + err.message
          : 'Upload incomplete. Check your connection and that your provider supports Spaces and browser access. Your local copy is safe. ' +
              err.message,
      )
  }
}

async function camera() {
  const signal = studio('New check-in')
  try {
    const tracks = await navigator.mediaDevices.getUserMedia({
      video: {
        facingMode: 'user',
        width: { ideal: 1280 },
        height: { ideal: 720 },
        frameRate: { ideal: 30, max: 30 },
      },
      audio: true,
    })
    if (signal.aborted) {
      tracks.getTracks().forEach((t) => t.stop())
      return
    }
    stream = tracks
    video.srcObject = stream
    video.muted = true
    video.style.transform = 'scaleX(-1)'
    await video.play()
    signal.throwIfAborted()
    show('timer')
    el('timer').className = ''
    el('timer').textContent = '0:00'
    el('record').textContent = 'Start recording'
    show('record')
  } catch (err) {
    if (!signal.aborted)
      await home('Camera or microphone unavailable. Check permissions or choose a video instead.')
  }
}

let tryHevc = true

function startCapture(stream) {
  const preferred = [
    'video/mp4;codecs=hvc1.1.6.L93.B0,mp4a.40.2',
    'video/mp4;codecs=hvc1,mp4a.40.2',
  ]
  for (const mimeType of [
    ...(tryHevc ? preferred : []),
    'video/webm;codecs=vp8,opus',
    'video/mp4;codecs=avc1.42E01E,mp4a.40.2',
    'video/mp4',
    '',
  ]) {
    if (mimeType && !MediaRecorder.isTypeSupported(mimeType)) continue
    const direct = preferred.includes(mimeType)
    try {
      const capture = new MediaRecorder(stream, {
        ...(mimeType && { mimeType }),
        videoBitsPerSecond: direct ? 1800000 : 2500000,
        audioBitsPerSecond: direct ? 64000 : 96000,
        ...(direct && { videoKeyFrameIntervalDuration: 2000 }),
      })
      capture.start(1000)
      return { capture, direct }
    } catch (error) {
      if (!mimeType) throw error
    }
  }
}

function toggleRecord() {
  if (recorder) {
    el('record').disabled = true
    if (recognition) {
      try {
        recognition.stop()
      } catch {
        /* ignore */
      }
      recognition = null
    }
    if (recorder.state !== 'inactive') recorder.stop()
    return
  }
  const signal = task.signal
  try {
    const chunks = []
    transcript = []
    const { capture, direct } = startCapture(stream)
    recorder = capture
    const start = performance.now()
    const SpeechRec = window.SpeechRecognition || window.webkitSpeechRecognition
    if (SpeechRec) {
      try {
        const sr = new SpeechRec()
        sr.continuous = true
        sr.interimResults = false
        sr.lang = navigator.language || 'en-US'
        let segStart = 0
        sr.onresult = (e) => {
          for (let i = e.resultIndex; i < e.results.length; i++) {
            if (!e.results[i].isFinal) continue
            const text = e.results[i][0]?.transcript?.trim()
            const endMs = Math.max(segStart, Math.round(performance.now() - start))
            if (text) transcript.push({ startMs: segStart, endMs, text })
            segStart = endMs
          }
        }
        sr.onerror = () => {}
        sr.start()
        recognition = sr
      } catch {
        recognition = null
      }
    }
    capture.ondataavailable = (e) => {
      if (e.data.size) chunks.push(e.data)
    }
    capture.onerror = () => {
      if (signal.aborted) return
      if (direct) tryHevc = false
      home('Recording interrupted. Please try again.')
    }
    capture.onstop = () => {
      if (signal.aborted) return
      if (!chunks.length) {
        if (direct) tryHevc = false
        home('No recording captured. Please try again.')
        return
      }
      review(new Blob(chunks, { type: capture.mimeType }), true, transcript)
    }
    if (direct) report('Recording in HEVC')
    el('record').textContent = 'Stop recording'
    timer = setInterval(() => {
      const elapsed = (performance.now() - start) / 1000
      el('timer').textContent = clock(elapsed)
      el('timer').classList.toggle('long', elapsed >= 120)
    }, 250)
  } catch (err) {
    home('Recording unavailable in this browser. Choose a video instead.')
  }
}

function review(blob, fromCamera, capturedTranscript = null) {
  studio('Review your check-in')
  file = blob
  recorded = fromCamera
  transcript = capturedTranscript
  video.controls = true
  video.src = url = URL.createObjectURL(blob)
  show('save')
  show('again', recorded)
  report('Your video stays here until you choose to upload it.')
}

async function encrypt() {
  const signal = task.signal
  video.pause()
  show('again', false)
  show('save', false)
  show('cancel')
  report('Preparing video…')
  try {
    const { direct } = await save(file, report, signal, recorded, transcript)
    if (!signal.aborted)
      await home(
        direct
          ? 'Saved and encrypted on this device without re-encoding.'
          : 'Saved and encrypted on this device.',
      )
  } catch (err) {
    if (signal.aborted) return
    show('cancel', false)
    show('again', recorded)
    show('save')
    error(err)
  }
}

function session(account) {
  did = account
  el('account').textContent = did ? 'Account' : 'Sign in'
  show('signed', !!did)
  show('logout', !!did)
  document.querySelector('form').hidden = !!did
}

document.querySelector('form').onsubmit = async (e) => {
  e.preventDefault()
  const button = e.target.querySelector('button')
  task = new AbortController()
  const signal = task.signal
  button.disabled = true
  report('Connecting to your provider…')
  try {
    const { URL, Pending } = await call('login', {
      origin: location.origin,
      input: el('provider').value.trim().replace(/^@/, ''),
    })
    const pending = await protect('login', Pending)
    if (signal.aborted) return
    sessionStorage.setItem('pending', JSON.stringify(pending))
    location.assign(URL)
  } catch (err) {
    if (signal.aborted) return
    report(
      'Sign-in unavailable. For handles without web discovery, try your provider’s HTTPS URL. ' +
        err.message,
    )
    button.disabled = false
  }
}

async function init() {
  if (location.pathname === '/oauth/callback') {
    const callback = location.href
    history.replaceState(null, '', '/')
    const saved = sessionStorage.getItem('pending')
    sessionStorage.removeItem('pending')
    if (!saved) throw Error('Sign-in expired. Start again in this tab.')
    report('Finishing sign-in…')
    const pending = await recover('login', JSON.parse(saved))
    session(await call('complete', { origin: location.origin, callback, pending }))
    report('Signed in for this tab.')
  }
}

el('logout').onclick = async () => {
  await call('logout')
  session(null)
  await home('Signed out.')
}
el('account').onclick = () => show('auth', el('auth').hidden)
el('camera').onclick = camera
el('record').onclick = toggleRecord
el('again').onclick = camera
el('choose').onclick = () => el('file').click()
el('file').onchange = (e) => {
  const blob = e.target.files[0]
  if (blob) review(blob, false)
  e.target.value = ''
}
el('save').onclick = encrypt
el('reply').onclick = copyReply
el('captionsToggle').onclick = toggleCaptions
video.addEventListener('timeupdate', updateCaptions)
el('provider').addEventListener('input', () => {
  clearTimeout(typeaheadTimer)
  const raw = el('provider').value.trim().replace(/^@/, '')
  const listEl = el('handles')
  if (raw.length < 2 || raw.includes('://') || raw.startsWith('did:')) {
    listEl.replaceChildren()
    return
  }
  const seq = ++typeaheadSeq
  typeaheadTimer = setTimeout(async () => {
    try {
      const actors = await call('searchHandles', { query: raw, limit: 6 })
      if (seq !== typeaheadSeq) return
      listEl.replaceChildren(
        ...(actors || []).map((a) => {
          const opt = document.createElement('option')
          opt.value = a.handle
          if (a.displayName) opt.label = a.displayName
          return opt
        }),
      )
    } catch {
      /* ignore offline/typeahead errors */
    }
  }, 180)
})
el('cancel').onclick = () => review(file, recorded, transcript)
el('demo').onclick = () => watch(null, false)
el('back').onclick = () => home()
el('home').onclick = (e) => {
  e.preventDefault()
  home()
}
window.addEventListener('pagehide', clear)
window.addEventListener('pageshow', (e) => {
  if (e.persisted) home()
})
document.addEventListener('visibilitychange', () => {
  if (document.hidden) video.pause()
  else if (stream) video.play().catch(() => {})
})
session(null)
init()
  .catch(error)
  .finally(() => render().catch(error))
if ('serviceWorker' in navigator)
  navigator.serviceWorker.register('/sw.js').catch(() => report('Offline mode unavailable.'))

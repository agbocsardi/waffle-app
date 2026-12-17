import { openDB } from 'idb'
import { call, encode } from './core.js'

const db = openDB('waffle', 1, {
  upgrade(db) {
    for (const store of ['clips', 'parts', 'device', 'spaces']) db.createObjectStore(store)
  },
})

// WebCrypto protects local storage only. The Go engine owns every byte
// of the published format. Never upload the local envelope with the record.
async function deviceKey() {
  const store = await db
  let key = await store.get('device', 'key')
  if (!key) {
    const candidate = await crypto.subtle.generateKey({ name: 'AES-GCM', length: 256 }, false, [
      'encrypt',
      'decrypt',
    ])
    const tx = store.transaction('device', 'readwrite')
    key = await tx.store.get('key')
    if (!key) {
      key = candidate
      await tx.store.add(key, 'key')
    }
    await tx.done
  }
  return key
}

const bytes = (s) => new TextEncoder().encode(s)
export async function protect(label, value) {
  const iv = crypto.getRandomValues(new Uint8Array(12))
  const data = await crypto.subtle.encrypt(
    { name: 'AES-GCM', iv, additionalData: bytes(label) },
    await deviceKey(),
    bytes(JSON.stringify(value)),
  )
  return { iv: [...iv], data: [...new Uint8Array(data)] }
}
export async function recover(label, envelope) {
  const data = await crypto.subtle.decrypt(
    { name: 'AES-GCM', iv: new Uint8Array(envelope.iv), additionalData: bytes(label) },
    await deviceKey(),
    new Uint8Array(envelope.data),
  )
  return JSON.parse(new TextDecoder().decode(data))
}

// A killed tab cannot run finally. The browser releases its lock, so the
// next session can reclaim unpublished fragments without racing another tab.
async function cleanup() {
  const store = await db
  const id = await store.get('device', 'staging')
  if (!id) return
  if (!(await store.get('clips', id))) await remove(id)
  await store.delete('device', 'staging')
}

export async function list() {
  await navigator.locks.request('waffle-stage', { ifAvailable: true }, (lock) => lock && cleanup())
  return (await (await db).getAll('clips')).sort((a, b) => b.created - a.created)
}

export async function remove(id) {
  const tx = (await db).transaction(['clips', 'parts'], 'readwrite')
  await Promise.all([
    tx.objectStore('clips').delete(id),
    tx.objectStore('parts').delete(IDBKeyRange.bound([id, -1], [id, 1000])),
    tx.objectStore('parts').delete([id, 'meta']),
    tx.done,
  ])
}

export async function save(file, report, signal, recorded = false, transcript = null) {
  const store = await db
  const id = crypto.randomUUID()
  const progress = ({ software, percent, direct }) =>
    report(
      (direct ? 'Packaging HEVC' : software ? 'Software encoding' : 'Encoding') +
        ' · ' +
        percent +
        '%',
    )
  let result
  try {
    result = await encode(file, progress, signal, false, recorded)
  } catch (err) {
    signal.throwIfAborted()
    if (
      !SOFTWARE_CODECS ||
      !crossOriginIsolated ||
      !err.message.match(/encoder|encoding|HEVC Main/i)
    )
      throw err
    report('Trying the software encoder…')
    result = await encode(file, progress, signal, true)
  }
  const { parts, durations } = result
  return navigator.locks.request('waffle-stage', { signal }, async () => {
    await cleanup()
    await store.put('device', id, 'staging')
    try {
      await call('begin', { durations })
      for (const [i, part] of parts.entries()) {
        signal.throwIfAborted()
        report('Encrypting · ' + (i + 1) + ' of ' + parts.length)
        const sealed = await call(
          'seal',
          { index: i - 1 },
          new Uint8Array(await part.arrayBuffer()),
        )
        await store.put('parts', sealed, [id, i - 1])
        parts[i] = null
      }
      if (transcript?.length) {
        signal.throwIfAborted()
        const sealedMeta = await call('sealMetadata', {
          metadata: { language: navigator.language || 'en', transcript },
        })
        await store.put('parts', sealedMeta, [id, 'meta'])
      }
      const { key, record, rkey } = await call('finish')
      const clip = { record, rkey, id, created: Date.now(), envelope: await protect(id, key) }
      signal.throwIfAborted()
      await store.add('clips', clip, id)
      return { clip, direct: result.direct }
    } catch (err) {
      await remove(id)
      throw err
    } finally {
      await store.delete('device', 'staging')
    }
  })
}

export async function upload(clip, did, report, signal) {
  return navigator.locks.request('waffle-upload', { signal }, async () => {
    const store = await db
    const current = await store.get('clips', clip.id)
    if (!current || current.published || (current.did && current.did !== did))
      throw Error('Refresh your library before uploading.')
    let space = await store.get('spaces', did)
    if (!space) {
      report('Creating a private space…')
      space = await call('space', { did })
      await store.put('spaces', space, did)
    }
    const { id, record, rkey } = current
    Object.assign(current, { space, did })
    await store.put('clips', current, id)
    const count = record.media.segments.length
    for (let index = -1; index < count; index++) {
      for (let attempt = 0; ; attempt++) {
        signal.throwIfAborted()
        report((attempt ? 'Retrying' : 'Uploading') + ' · ' + (index + 2) + ' of ' + (count + 1))
        const part = await store.get('parts', [id, index])
        if (!part) throw Error('Missing local fragment.')
        try {
          await call('upload', { did, record, index }, part)
          break
        } catch (err) {
          if (attempt === 2 || !navigator.onLine) throw err
          await new Promise((resolve) => setTimeout(resolve, 500 * 2 ** attempt))
        }
      }
    }
    if (record.media.metadata) {
      const sealedMeta = await store.get('parts', [id, 'meta'])
      if (sealedMeta) {
        signal.throwIfAborted()
        report('Uploading encrypted transcript…')
        await call('uploadMetadata', { did, record }, sealedMeta)
      }
    }
    signal.throwIfAborted()
    report('Saving the record…')
    await call('publish', { space, did, record, rkey })
    current.published = true
    await store.put('clips', current, id)
  })
}

async function fixture(path, limit) {
  const res = await fetch('/demo/' + path)
  if (!res.ok) throw Error('Example unavailable. Reconnect and try again.')
  const reader = res.body.getReader(),
    data = new Uint8Array(limit)
  let offset = 0
  try {
    for (;;) {
      const { done, value } = await reader.read()
      if (done) return data.slice(0, offset)
      data.set(value, offset)
      offset += value.length
    }
  } finally {
    await reader.cancel()
  }
}

// Each source supplies one verified plaintext part per request. Download
// always goes to the PDS, even when a local copy of this clip exists.
export async function source(clip, remote) {
  const demo = !clip
  const record = demo
    ? JSON.parse(new TextDecoder().decode(await fixture('record.json', 512000)))
    : clip.record
  const timeline = await call('timeline', { record })
  const key = demo ? null : await recover(clip.id, clip.envelope)
  if (remote) await call('read', { record, space: clip.space, rkey: clip.rkey, did: clip.did })
  return {
    ...timeline,
    async part(index) {
      if (demo) {
        const ref = index < 0 ? record.media.init : record.media.segments[index].blob
        return call('demo', { record, index }, await fixture('blobs/' + ref.ref.$link, ref.size))
      }
      if (remote) return call('download', { record, index, key, did: clip.did })
      const sealed = await (await db).get('parts', [clip.id, index])
      return call('open', { record, index, key }, sealed)
    },
    async metadata() {
      if (demo || !record.media?.metadata) return null
      if (remote) {
        const raw = await call('downloadMetadata', { record, key, did: clip.did })
        return JSON.parse(new TextDecoder().decode(raw))
      }
      const sealed = await (await db).get('parts', [clip.id, 'meta'])
      if (!sealed) return null
      return call('openMetadata', { record, key }, sealed)
    },
  }
}

// Evict only the bytes we can fetch again. The record and wrapped content
// key are the only way this browser can find and open the remote copy.
export async function evict(id) {
  await navigator.locks.request('waffle-upload', async () => {
    const store = await db
    const tx = store.transaction(['clips', 'parts'], 'readwrite')
    const clips = tx.objectStore('clips')
    const clip = await clips.get(id)
    if (!clip?.published) throw Error('Refresh your library before removing the download.')
    clip.remoteOnly = true
    await Promise.all([
      clips.put(clip, id),
      tx.objectStore('parts').delete(IDBKeyRange.bound([id, -1], [id, 1000])),
      tx.objectStore('parts').delete([id, 'meta']),
      tx.done,
    ])
  })
}

export async function download(clip, report, signal) {
  await navigator.locks.request('waffle-upload', { signal }, async () => {
    const store = await db
    const current = await store.get('clips', clip.id)
    if (!current?.published || current.did !== clip.did)
      throw Error('Refresh your library before downloading.')
    const { record, did, id, space, rkey } = current
    const key = await recover(id, current.envelope)
    await call('read', { record, did, space, rkey })
    const count = record.media.segments.length
    for (let index = -1; index < count; index++) {
      signal.throwIfAborted()
      report('Downloading · ' + (index + 2) + ' of ' + (count + 1))
      const sealed = await call('download', { offline: true, record, index, key, did })
      signal.throwIfAborted()
      // Each verified part matches the pinned CID, so an interrupted download
      // cannot change the contents of a previously complete local copy.
      await store.put('parts', sealed, [id, index])
    }
    if (record.media.metadata) {
      signal.throwIfAborted()
      const sealedMeta = await call('downloadMetadata', { offline: true, record, key, did })
      await store.put('parts', sealedMeta, [id, 'meta'])
    }
    current.remoteOnly = false
    await store.put('clips', current, id)
  })
}

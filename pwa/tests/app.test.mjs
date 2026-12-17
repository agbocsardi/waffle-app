import { execFileSync } from 'node:child_process'
import { join } from 'node:path'
import { tmpdir } from 'node:os'
import { mkdtempSync, rmSync } from 'node:fs'
import test from 'node:test'
import assert from 'node:assert/strict'
import { preview } from 'vite'
import { chromium, webkit } from 'playwright'
import { createHash } from 'node:crypto'

async function open(t, engine) {
  const server = await preview({ preview: { port: 0 } })
  t.after(() => server.close())
  const browser = await engine.launch(
    engine === chromium
      ? {
          channel: 'chrome',
          args: ['--use-fake-device-for-media-stream', '--use-fake-ui-for-media-stream'],
        }
      : {},
  )
  t.after(() => browser.close())
  const page = await browser.newPage({ viewport: { width: 390, height: 844 } })
  page.on('console', (m) => {
    if (m.type() !== 'log') console.log(m.text().slice(0, 320))
  })
  page.on('pageerror', console.error)
  page.setDefaultTimeout(20000)
  const origin = server.resolvedUrls.local[0]
  await page.goto(origin)
  return { page, origin }
}

async function played(page, after = 0) {
  try {
    await page.waitForFunction(
      (time) =>
        document.querySelector('video').currentTime > time &&
        document.querySelector('video').readyState >= 2,
      after,
    )
  } catch (e) {
    throw Error((await page.locator('#status').textContent()) || e.message)
  }
}
for (const engine of [chromium, webkit]) {
  test(engine.name() + ' plays and seeks in the native encrypted fixture', async (t) => {
    const { page } = await open(t, engine)
    const start = Date.now()
    await page.click('#demo')
    assert.equal(await page.locator('video').evaluate((v) => v.controls), true)
    await played(page)
    const first = Date.now()
    for (const pos of [29, 3, 14]) {
      await page.locator('video').evaluate((v, p) => {
        v.currentTime = p
      }, pos)
      await played(page, pos + 0.1)
    }
    console.log({ firstMs: first - start, threeSeeksMs: Date.now() - first })
    await page.click('#back')
  })
}

test('camera, encrypted local replay and offline reload', async (t) => {
  const { page } = await open(t, chromium)
  await page.click('#camera')
  await page.click('#record')
  await page.waitForFunction(() => document.querySelector('#timer').textContent === '0:03')
  await page.click('#record')
  await page.click('#save')
  await page.waitForFunction(
    () => document.querySelector('#items .clip') || !document.querySelector('#save').hidden,
  )
  assert.equal(await page.locator('#items .clip').count(), 1, await page.textContent('#status'))
  await page.evaluate(async () => {
    await navigator.serviceWorker.ready
  })
  await page.context().setOffline(true)
  await page.reload()
  await page.click('#items .clip')
  await played(page)
})

function mockPDS(page, origin) {
  const issuer = 'https://provider.test',
    did = 'did:plc:aaaaaaaaaaaaaaaaaaaaaaaa'
  const headers = {
    'access-control-allow-origin': '*',
    'access-control-expose-headers': 'DPoP-Nonce',
    'access-control-allow-headers': '*',
    'access-control-allow-methods': 'GET,POST,OPTIONS',
  }
  let state,
    redirect,
    record,
    challenge,
    revokedToken = null,
    tries = 0
  const blobs = new Map(),
    reads = []
  page.route('https://**/*', async (route) => {
    const req = route.request(),
      url = new URL(req.url()),
      path = url.pathname
    const json = (value, status = 200) => route.fulfill({ json: value, headers, status })
    if (req.method() === 'OPTIONS') return route.fulfill({ headers, status: 204 })
    if (url.host === 'plc.directory')
      return json({
        id: did,
        service: [
          { id: '#atproto_pds', type: 'AtprotoPersonalDataServer', serviceEndpoint: issuer },
        ],
      })
    if (url.origin !== issuer) return route.abort()
    if (path === '/.well-known/oauth-protected-resource')
      return json({ resource: issuer, authorization_servers: [issuer] })
    if (path === '/.well-known/oauth-authorization-server')
      return json({
        issuer,
        authorization_endpoint: issuer + '/authorize',
        token_endpoint: issuer + '/token',
        pushed_authorization_request_endpoint: issuer + '/par',
        revocation_endpoint: issuer + '/revoke',
        dpop_signing_alg_values_supported: ['ES256'],
        code_challenge_methods_supported: ['S256'],
      })
    if (path === '/revoke') {
      assert.ok(req.headers().dpop)
      revokedToken = new URLSearchParams(req.postData()).get('token')
      return route.fulfill({ status: 200, headers })
    }
    if (path === '/par') {
      const form = new URLSearchParams(req.postData())
      redirect = form.get('redirect_uri')
      assert.equal(redirect, origin + 'oauth/callback')
      challenge = form.get('code_challenge')
      state = form.get('state')
      assert.ok(req.headers().dpop)
      return json({ request_uri: 'urn:ietf:params:oauth:request_uri:example', expires_in: 90 }, 201)
    }
    if (path === '/authorize')
      return route.fulfill({
        status: 302,
        headers: {
          location: redirect + '?' + new URLSearchParams({ state, iss: issuer, code: 'example' }),
        },
      })
    if (path === '/token') {
      const verifier = new URLSearchParams(req.postData()).get('code_verifier')
      assert.equal(createHash('sha256').update(verifier).digest('base64url'), challenge)
      assert.ok(req.headers().dpop)
      return json({
        token_type: 'DPoP',
        sub: did,
        access_token: 'test',
        refresh_token: 'refresh',
        scope: 'atproto transition:generic',
        expires_in: 3600,
      })
    }
    const ns = path.split('.').at(-1)
    if (['getBlob', 'getRecord', 'getSpaceCredential'].includes(ns))
      assert.ok(req.headers().signature)
    else assert.ok(req.headers().dpop)
    switch (ns) {
      case 'createSpace':
        return json({ uri: 'at:space/' + did + '/app.waffle.temp.conversation/one' })
      case 'uploadBlob': {
        const body = req.postDataBuffer()
        if (!tries++) return json({ error: 'Unavailable' }, 503)
        const digest = createHash('sha256').update(body).digest()
        const prefix = Buffer.from([1, 85, 18, 32])
        const bits = Array.from(Buffer.concat([prefix, digest]), (b) =>
          b.toString(2).padStart(8, '0'),
        ).join('')
        const cid =
          'b' +
          bits
            .match(/.{1,5}/g)
            .map((group) => 'abcdefghijklmnopqrstuvwxyz234567'[parseInt(group.padEnd(5, '0'), 2)])
            .join('')
        assert.equal(body.includes(Buffer.from('ftyp')), false)
        blobs.set(cid, body)
        return json({
          blob: {
            $type: 'blob',
            ref: { $link: cid },
            mimeType: 'application/octet-stream',
            size: body.length,
          },
        })
      }
      case 'createRecord': {
        const body = req.postDataJSON()
        record = body.record
        assert.equal(blobs.size, record.media.segments.length + 1)
        assert.equal(record.media.wrappedKey, undefined)
        return json({
          uri: 'at://' + did + '/app.waffle.temp.video/' + body.rkey,
          cid: 'recordcid',
        })
      }
      case 'getDelegationToken':
        return json({ token: 'test-delegation' })
      case 'getSpaceCredential':
        return json({ credential: 'test-space' })
      case 'getRecord':
        return json({ value: record })
      case 'getBlob': {
        const cid = url.searchParams.get('cid')
        reads.push(cid)
        return route.fulfill({
          body: blobs.get(cid),
          headers,
          contentType: 'application/octet-stream',
        })
      }
      default:
        return route.abort()
    }
  })
  return { blobs, reads, getRevokedToken: () => revokedToken }
}

test('OAuth, private upload retry, remote reads, corruption rejection', async (t) => {
  const { page, origin } = await open(t, chromium)
  const { blobs, reads, getRevokedToken } = mockPDS(page, origin)
  await page.setInputFiles('#file', '../fixtures/videos/demo/anna.mp4')
  await page.click('#save')
  await page.waitForFunction(
    () => document.querySelector('#items .clip') || !document.querySelector('#save').hidden,
  )
  assert.equal(await page.locator('#items .clip').count(), 1, await page.textContent('#status'))
  await page.click('#account')
  await page.fill('#provider', 'https://provider.test')
  await page.click('form button')
  try {
    await page.getByText('Upload privately', { exact: true }).click()
    await page.getByText('Play from PDS', { exact: true }).click()
  } catch (err) {
    throw Error((await page.textContent('#status')) || err.message)
  }
  await played(page)
  assert.ok(reads.length >= 2)
  await page.click('#back')
  await page.getByText('Remove download', { exact: true }).click()
  await page.getByText('Download', { exact: true }).click()
  await page.waitForFunction(() =>
    document.querySelector('#status').textContent.includes('Downloaded for offline'),
  )
  assert.ok(reads.length >= blobs.size + 2)
  blobs.get(reads[0])[0] ^= 1
  await page.getByText('Play from PDS', { exact: true }).click()
  await page.waitForFunction(() => document.querySelector('#status').textContent.includes('CID'))
  assert.equal(await page.locator('video').evaluate((v) => v.currentTime), 0)
  await page.click('#back')
  await page.click('#account')
  await page.click('#logout')
  await page.waitForFunction(() =>
    document.querySelector('#status').textContent.includes('Signed out'),
  )
  assert.equal(getRevokedToken(), 'refresh')
  await page.context().setOffline(true)
  await page.click('#items .clip')
  await played(page)
})

test(
  'plays a local compatibility copy when both native HEVC paths are unavailable',
  { timeout: 100000 },
  async (t) => {
    const { page } = await open(t, chromium)
    await page.evaluate(() => {
      MediaSource.isTypeSupported = () => false
      HTMLMediaElement.prototype.canPlayType = () => ''
    })
    await page.click('#demo')
    page.setDefaultTimeout(75000)
    await played(page)
    assert.equal(await page.locator('video').evaluate((v) => v.videoWidth), 360)
  },
)

test(
  'a recording longer than two minutes seeks across evicted segments',
  { timeout: 180000 },
  async (t) => {
    const { page } = await open(t, chromium)
    const dir = mkdtempSync(join(tmpdir(), 'waffle-'))
    t.after(() => rmSync(dir, { recursive: true }))
    const file = join(dir, 'long.mp4')
    execFileSync('ffmpeg', [
      '-v',
      'error',
      '-stream_loop',
      '15',
      '-i',
      '../fixtures/videos/demo/anna.mp4',
      '-c',
      'copy',
      file,
    ])
    await page.setInputFiles('#file', file)
    await page.click('#save')
    await page.waitForFunction(
      () => document.querySelector('#items .clip') || !document.querySelector('#save').hidden,
      null,
      { timeout: 150000 },
    )
    assert.equal(await page.locator('#items .clip').count(), 1, await page.textContent('#status'))
    await page.click('#items .clip')
    await played(page)
    assert.ok(await page.locator('video').evaluate((v) => v.duration > 127))
    for (const time of [126, 44, 82, 5]) {
      await page.locator('video').evaluate((v, p) => {
        v.currentTime = p
      }, time)
      await played(page, time + 0.1)
    }
  },
)

test('copy reply formats timestamp and encrypted transcript via Go WASM', async (t) => {
  const { page } = await open(t, chromium)
  await page.click('#demo')
  await played(page)
  await page.locator('video').evaluate((v) => {
    v.currentTime = 29
  })
  await played(page, 29.1)
  await page.click('#reply')
  await page.waitForFunction(() =>
    document.querySelector('#status').textContent.startsWith('Copied: 0:29'),
  )
  // Exercise sealMetadata -> openMetadata -> formatReply (incl. 2s grace window) directly in the WASM worker.
  const result = await page.evaluate(async () => {
    const worker = new Worker('/worker.js', { type: 'module' })
    let seq = 0
    const send = (request, bytes = new Uint8Array()) =>
      new Promise((resolve, reject) => {
        const id = ++seq
        const onMsg = ({ data }) => {
          if (data.id !== id) return
          worker.removeEventListener('message', onMsg)
          if (data.error) reject(Error(data.error))
          else resolve(data.value)
        }
        worker.addEventListener('message', onMsg)
        worker.postMessage({ id, request, bytes }, [bytes.buffer])
      })
    try {
      await send({ op: 'begin', durations: [35000] })
      await send({ op: 'seal', index: -1 }, new TextEncoder().encode('init'))
      await send({ op: 'seal', index: 0 }, new TextEncoder().encode('seg0'))
      const sealedMeta = await send({
        op: 'sealMetadata',
        metadata: {
          language: 'en',
          transcript: [
            { startMs: 29000, endMs: 33500, text: 'and then the cat jumped in the soup' },
          ],
        },
      })
      const { record, key } = await send({ op: 'finish' })
      const opened = await send({ op: 'openMetadata', record, key }, sealedMeta)
      const direct = await send({ op: 'formatReply', metadata: opened, positionMs: 29500 })
      const grace = await send({ op: 'formatReply', metadata: opened, positionMs: 34500 })
      return { direct, grace, hasMetaBlob: Boolean(record.media.metadata) }
    } finally {
      worker.terminate()
    }
  })
  assert.equal(result.hasMetaBlob, true)
  assert.equal(result.direct, '0:29 re:"and then the cat jumped in the soup"')
  assert.equal(result.grace, '0:34 re:"and then the cat jumped in the soup"')
})

test('product guidelines: Open Graph tags, handle typeahead, and encrypted captions', async (t) => {
  const { page } = await open(t, chromium)

  // 1. Open Graph + Twitter metadata for shareable links
  const meta = await page.evaluate(() => ({
    desc: document.querySelector('meta[name="description"]')?.content,
    ogType: document.querySelector('meta[property="og:type"]')?.content,
    ogTitle: document.querySelector('meta[property="og:title"]')?.content,
    ogDesc: document.querySelector('meta[property="og:description"]')?.content,
    ogImage: document.querySelector('meta[property="og:image"]')?.content,
    twitter: document.querySelector('meta[name="twitter:card"]')?.content,
    placeholder: document.querySelector('#provider')?.placeholder,
  }))
  assert.ok(meta.desc)
  assert.equal(meta.ogType, 'website')
  assert.ok(meta.ogTitle?.includes('Sippy'))
  assert.ok(meta.ogDesc)
  assert.equal(meta.ogImage, '/icon-512.png')
  assert.equal(meta.twitter, 'summary')
  assert.equal(meta.placeholder, 'alice.bsky.social')

  // 2. Handle typeahead via Go WASM -> public AppView
  let typeaheadQuery = ''
  await page.route('https://public.api.bsky.app/xrpc/app.bsky.actor.searchActorsTypeahead*', (route) => {
    const u = new URL(route.request().url())
    typeaheadQuery = u.searchParams.get('q')
    return route.fulfill({
      status: 200,
      headers: { 'access-control-allow-origin': '*' },
      json: {
        actors: [
          { did: 'did:plc:alice', handle: 'alice.bsky.social', displayName: 'Alice' },
          { did: 'did:plc:alicia', handle: 'alicia.example', displayName: 'Alicia' },
        ],
      },
    })
  })
  await page.click('#account')
  await page.fill('#provider', 'ali')
  await page.waitForFunction(() => document.querySelectorAll('#handles option').length === 2)
  assert.equal(typeaheadQuery, 'ali')
  const options = await page.evaluate(() =>
    Array.from(document.querySelectorAll('#handles option'), (o) => o.value),
  )
  assert.deepEqual(options, ['alice.bsky.social', 'alicia.example'])

  // 3. Encrypted captions rendered during playback and toggleable
  await page.addInitScript(() => {
    window.SpeechRecognition = class {
      start() {
        setTimeout(() => {
          this.onresult?.({
            resultIndex: 0,
            results: [{ isFinal: true, 0: { transcript: 'coffee is ready on the table' } }],
          })
        }, 400)
      }
      stop() {}
    }
  })
  await page.reload()
  await page.click('#camera')
  await page.click('#record')
  await page.waitForFunction(() => document.querySelector('#timer').textContent === '0:02')
  await page.click('#record')
  await page.click('#save')
  await page.waitForFunction(
    () => document.querySelector('#items .clip') || !document.querySelector('#save').hidden,
  )
  await page.click('#items .clip')
  await played(page)
  await page.waitForFunction(() => !document.querySelector('#captionsToggle').hidden)
  await page.locator('video').evaluate((v) => {
    v.currentTime = 0.2
    v.dispatchEvent(new Event('timeupdate'))
  })
  await page.waitForFunction(() =>
    document.querySelector('#captions').textContent.includes('coffee is ready'),
  )
  await page.click('#captionsToggle')
  assert.equal(await page.locator('#captions').evaluate((c) => c.hidden), true)
  assert.equal(await page.locator('#captionsToggle').getAttribute('aria-pressed'), 'false')
})

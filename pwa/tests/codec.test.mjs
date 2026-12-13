import test from 'node:test'
import assert from 'node:assert/strict'
import { preview } from 'vite'
import { chromium, webkit } from 'playwright'
import { readFileSync, mkdtempSync, writeFileSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { execFileSync } from 'node:child_process'
import { join } from 'node:path'

for (const [engine, force] of [
  [chromium, false],
  [chromium, true],
  [webkit, false],
]) {
  test(
    engine.name() + (force ? ' software' : ' preferred') + ' → shared Go → ffprobe',
    { timeout: 90000 },
    async (t) => {
      const server = await preview({ preview: { port: 0 } })
      t.after(() => server.close())
      const browser = await engine.launch(engine === chromium ? { channel: 'chrome' } : {})
      t.after(() => browser.close())
      const page = await browser.newPage()
      page.on('console', (m) => {
        if (m.type() !== 'log') console.log(m.text().slice(0, 250))
      })
      page.on('pageerror', console.error)
      await page.goto(server.resolvedUrls.local[0])
      const data = await page.evaluate(
        async ({ source, force }) => {
          const { call, encode } = await import('/core.js')
          const start = performance.now()
          const file = new Blob([Uint8Array.from(atob(source), (c) => c.charCodeAt(0))], {
            type: 'video/mp4',
          })
          const { parts, durations, software } = await encode(
            file,
            () => {},
            new AbortController().signal,
            force,
            true,
          )
          const encoded = performance.now()
          if (!force) {
            const copied = await encode(
              new Blob(parts),
              () => {},
              new AbortController().signal,
              false,
              true,
            )
            if (!copied.direct || copied.parts.length !== parts.length)
              throw Error('HEVC capture was re-encoded')
            parts.splice(0, parts.length, ...copied.parts)
            durations.splice(0, durations.length, ...copied.durations)
          }
          await call('begin', { durations })
          const sealed = []
          for (const [i, part] of parts.entries())
            sealed.push(
              await call('seal', { index: i - 1 }, new Uint8Array(await part.arrayBuffer())),
            )
          const { record, key } = await call('finish')
          const plain = []
          for (const [i, part] of sealed.entries())
            plain.push(await call('open', { record, key, index: i - 1 }, part))
          const opened = performance.now()
          const movie = await new Promise((resolve) => {
            const r = new FileReader()
            r.onload = () => resolve(r.result.split(',')[1])
            r.readAsDataURL(new Blob(plain))
          })
          return {
            movie,
            sizes: plain.map((p) => p.length),
            software,
            durations,
            encodeMs: Math.round(encoded - start),
            cryptoAndLoadMs: Math.round(opened - encoded),
          }
        },
        { source: readFileSync('../fixtures/videos/demo/anna.mp4', 'base64'), force },
      )
      const { movie, ...stats } = data
      console.log(stats)
      assert.equal(stats.durations.length, 2)
      const dir = mkdtempSync(join(tmpdir(), 'waffle-'))
      t.after(() => rmSync(dir, { recursive: true }))
      const file = join(dir, 'clip.mp4')
      writeFileSync(file, Buffer.from(movie, 'base64'))
      const { streams } = JSON.parse(
        execFileSync('ffprobe', ['-v', 'error', '-show_streams', '-of', 'json', file]),
      )
      const v = streams.find((s) => s.codec_type === 'video'),
        a = streams.find((s) => s.codec_type === 'audio')
      assert.equal(v.codec_tag_string, 'hvc1')
      assert.equal(v.profile, 'Main')
      assert.equal(v.width * 16, v.height * 9)
      assert.ok(v.width <= 720 && v.height <= 1280)
      const [frames, seconds] = v.avg_frame_rate.split('/').map(Number)
      assert.ok(frames / seconds <= 30.01)
      assert.ok(Math.abs(Number(v.duration) - 8) < 0.15)
      if (force) assert.equal(stats.software, true)
      const bytes = readFileSync(file)
      const init = bytes.subarray(0, stats.sizes[0])
      assert.equal(init.toString('ascii', 4, 8), 'ftyp')
      let offset = init.length
      for (const size of stats.sizes.slice(1)) {
        const fragment = bytes.subarray(offset, offset + size)
        assert.equal(fragment.toString('ascii', 4, 8), 'moof')
        const packets = execFileSync(
          'ffprobe',
          [
            '-v',
            'error',
            '-select_streams',
            'v:0',
            '-show_entries',
            'packet=flags',
            '-of',
            'csv=p=0',
            'pipe:0',
          ],
          { input: Buffer.concat([init, fragment]), encoding: 'utf8' },
        )
        assert.ok(packets.startsWith('K'), 'each segment must start on a key frame')
        offset += size
      }
      assert.equal(a.codec_name, 'aac')
      assert.equal(a.profile, 'LC')
      execFileSync('ffmpeg', ['-v', 'error', '-xerror', '-i', file, '-f', 'null', '-'])
    },
  )
}

import { build } from 'esbuild'
import { execFileSync } from 'node:child_process'
import {
  existsSync,
  cpSync,
  writeFileSync,
  mkdirSync,
  rmSync,
  readFileSync,
  readdirSync,
} from 'node:fs'
import { resolve } from 'node:path'
import { createHash } from 'node:crypto'
import { Resvg } from '@resvg/resvg-js'

const out = resolve('dist')
// Include the experimental codecs in local builds. Publishing the full
// build requires an explicit choice after codec distribution review.
const software =
  process.env.WAFFLE_SOFTWARE_CODECS === undefined
    ? !process.env.WAFFLE_ORIGIN
    : process.env.WAFFLE_SOFTWARE_CODECS === '1'
rmSync(out, { force: true, recursive: true })
cpSync('public', out, { recursive: true })
const go = (...args) => execFileSync('go', args, { cwd: '../core' })
const root = go('env', 'GOROOT').toString().trim()
execFileSync(
  'go',
  ['build', '-trimpath', '-ldflags=-s -w', '-o', out + '/core.wasm', './cmd/wasm'],
  { cwd: '../core', env: { ...process.env, GOOS: 'js', GOARCH: 'wasm' } },
)
if (process.env.WAFFLE_ORIGIN) {
  mkdirSync(out + '/oauth')
  writeFileSync(
    out + '/oauth/client-metadata.json',
    go('run', './cmd/webmetadata', process.env.WAFFLE_ORIGIN),
  )
}
const result = await build({
  metafile: true,
  define: { SOFTWARE_CODECS: String(software) },
  entryPoints: ['src/app.js', 'src/core.js', 'src/worker.js', 'src/encode.js'],
  outdir: out,
  bundle: true,
  format: 'esm',
  target: 'es2022',
  splitting: true,
  minify: true,
  alias: { 'go-runtime': root + '/lib/wasm/wasm_exec.js' },
})
if (
  !software &&
  Object.keys(result.metafile.inputs).some(
    (path) => path.includes('mediabunny-hevc') || path.includes('aac-encoder'),
  )
)
  throw Error('Software codec included in native build')
mkdirSync(out + '/licenses')
cpSync(
  existsSync(root + '/LICENSE') ? root + '/LICENSE' : root + '/../LICENSE',
  out + '/licenses/Go.txt',
)
const packages = ['mediabunny', 'idb']
if (software) {
  packages.push('@snazzah/mediabunny-hevc', '@mediabunny/aac-encoder')
  cpSync('node_modules/@mediabunny/aac-encoder/licenses/ffmpeg', out + '/licenses/ffmpeg', {
    recursive: true,
  })
}
// Keep source downloads next to the exact build they accompany. They are
// outside the service worker's shell, so installation never downloads them.
const notices = ['<li><a href="Go.txt">Go runtime and standard library (BSD)</a></li>']
for (const name of packages) {
  const dir = 'node_modules/' + name
  const { version, license } = JSON.parse(readFileSync(dir + '/package.json', 'utf8'))
  const base = name.split('/').pop()
  cpSync(dir + '/LICENSE', out + '/licenses/' + base + '.txt')
  let source = ''
  if (license === 'MPL-2.0') {
    const archive = base + '-' + version + '.tar.gz'
    execFileSync('tar', [
      '-czf',
      out + '/licenses/' + archive,
      '-C',
      dir,
      'src',
      'LICENSE',
      'README.md',
      'package.json',
    ])
    source = ' · <a download href="' + archive + '">Original source (tar.gz)</a>'
  }
  notices.push(`<li><a href="${base}.txt">${name} ${version} (${license})</a>${source}</li>`)
}
if (software) {
  notices.push(
    '<li><a href="ffmpeg/COPYING.LGPLv2.1">FFmpeg in the AAC encoder (LGPL 2.1+)</a></li>',
  )
  notices.push(
    '<li>Experimental HEVC worker includes FFmpeg and <a href="https://x265.readthedocs.io/en/stable/introduction.html">x265</a>. The wrapper’s MIT license applies only to the wrapper.</li>',
  )
}
writeFileSync(
  out + '/licenses/index.html',
  `<!doctype html>
<html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>Waffle · Software licenses</title><link rel="stylesheet" href="/style.css">
<main><h1>Software licenses</h1><ul>${notices.join('\n')}</ul>
<a href="/">Back to Waffle</a></main></html>`,
)
if (software)
  for (const file of ['codec.worker.js', 'hevc.js', 'hevc-mt.js'])
    cpSync('node_modules/@snazzah/mediabunny-hevc/dist/' + file, out + '/' + file)
cpSync('../fixtures/media/demo-encrypted', out + '/demo', { recursive: true })
for (const width of [192, 512]) {
  const icon = new Resvg(readFileSync('public/icon.svg'), {
    fitTo: { mode: 'width', value: width },
  })
  writeFileSync(out + '/icon-' + width + '.png', icon.render().asPng())
}
const shell = readdirSync(out)
  .filter((f) => !f.startsWith('_') && /\.(js|wasm|webmanifest|png|svg|html|css)$/.test(f))
  .map((f) => '/' + f)
const sw = readFileSync('src/sw.js', 'utf8')
const hash = createHash('sha256').update(sw)
for (const file of shell) hash.update(file).update(readFileSync(out + file))
writeFileSync(
  out + '/sw.js',
  'const shell=' +
    JSON.stringify(shell) +
    ', version="waffle-' +
    hash.digest('hex').slice(0, 16) +
    '";\n' +
    sw,
)

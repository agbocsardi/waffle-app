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
for (const name of packages)
  cpSync('node_modules/' + name + '/LICENSE', out + '/licenses/' + name.split('/').pop() + '.txt')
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

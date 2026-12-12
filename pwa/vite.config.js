import { readFileSync } from 'node:fs'

// Exercise exactly the headers the static host must serve.
const headers = Object.fromEntries(
  readFileSync('public/_headers', 'utf8')
    .trim()
    .split('\n')
    .slice(1)
    .map((line) => {
      const colon = line.indexOf(':')
      return [line.slice(0, colon).trim(), line.slice(colon + 1).trim()]
    }),
)
export default { preview: { host: '127.0.0.1', headers } }

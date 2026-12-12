import 'go-runtime'
async function init() {
  const go = new Go()
  const { instance } = await WebAssembly.instantiateStreaming(fetch('/core.wasm'), go.importObject)
  go.run(instance)
}
const ready = init()
let queue = Promise.resolve()
onmessage = ({ data: { id, request, bytes } }) => {
  queue = queue.then(async () => {
    try {
      await ready
      const value = await new Promise((resolve, reject) =>
        self.waffle(JSON.stringify(request), bytes, (err, result) =>
          err ? reject(Error(err)) : resolve(result),
        ),
      )
      if (typeof value === 'string') postMessage({ id, value: JSON.parse(value) })
      else postMessage({ id, value }, [value.buffer])
    } catch (e) {
      postMessage({ id, error: e.message })
    }
  })
}

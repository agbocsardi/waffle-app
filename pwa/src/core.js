let worker,
  seq = 0
const waiting = new Map()
export function call(op, params = {}, bytes = new Uint8Array()) {
  if (!worker) {
    worker = new Worker('/worker.js', { type: 'module' })
    worker.onmessage = ({ data: { id, error, value } }) => {
      const p = waiting.get(id)
      waiting.delete(id)
      if (error) p.reject(Error(error))
      else p.resolve(value)
    }
    worker.onerror = () => {
      for (const p of waiting.values())
        p.reject(Error('Could not load the Waffle engine. Reload to try again.'))
      waiting.clear()
      worker.terminate()
      worker = null
    }
  }
  return new Promise((resolve, reject) => {
    const id = ++seq
    waiting.set(id, { resolve, reject })
    worker.postMessage({ id, request: { op, ...params }, bytes }, [bytes.buffer])
  })
}

export function encode(file, progress, signal, forceSoftware = false, recorded = false) {
  return new Promise((resolve, reject) => {
    const encoder = new Worker('/encode.js', { type: 'module' })
    const abort = () => finish(reject, signal.reason)
    function finish(fn, value) {
      signal.removeEventListener('abort', abort)
      encoder.terminate()
      fn(value)
    }
    signal.addEventListener('abort', abort, { once: true })
    encoder.onmessage = ({ data }) => {
      if (data.error) finish(reject, Error(data.error))
      else if (data.parts) finish(resolve, data)
      else progress(data)
    }
    encoder.onerror = (event) => finish(reject, Error(event.message || 'Encoder unavailable.'))
    encoder.postMessage({ file, forceSoftware, recorded })
  })
}

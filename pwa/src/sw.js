// The generated allowlist contains only immutable build inputs. No OAuth,
// demo, private media or cross-origin response enters this cache.
self.addEventListener('install', (event) =>
  event.waitUntil(caches.open(version).then((cache) => cache.addAll(shell))),
)
self.addEventListener('activate', (event) =>
  event.waitUntil(
    (async () => {
      for (const key of await caches.keys())
        if (key.startsWith('waffle-') && key !== version) await caches.delete(key)
      await clients.claim()
    })(),
  ),
)
self.addEventListener('fetch', (event) => {
  const { request } = event
  const url = new URL(request.url)
  if (request.method !== 'GET' || url.origin !== location.origin || url.search) return
  const path = url.pathname === '/' ? '/index.html' : url.pathname
  if (shell.includes(path))
    event.respondWith(
      caches.open(version).then(async (cache) => (await cache.match(path)) || fetch(request)),
    )
})

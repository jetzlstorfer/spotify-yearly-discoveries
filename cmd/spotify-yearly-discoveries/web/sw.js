const CACHE_NAME = 'yearly-discoveries-shell-v3';
const SHELL_URL = '/';
const STATIC_ASSETS = ['/manifest.webmanifest', '/icon.svg'];

function cacheable(response, path) {
  return response.ok && !response.redirected && response.type === 'basic' &&
    response.url === self.location.origin + path &&
    !/\bprivate\b/i.test(response.headers.get('Cache-Control') || '');
}

self.addEventListener('install', event => {
  event.waitUntil((async () => {
    const cache = await caches.open(CACHE_NAME);
    for (const url of STATIC_ASSETS) {
      const response = await fetch(url, {credentials: 'omit', cache: 'reload'});
      if (!cacheable(response, url)) {
        throw new Error(`Could not cache app shell asset: ${url}`);
      }
      await cache.put(url, response);
    }

    const shell = await fetch(SHELL_URL, {credentials: 'omit', cache: 'reload'});
    if (!cacheable(shell, SHELL_URL)) {
      throw new Error('Could not cache the public app shell.');
    }
    await cache.put(SHELL_URL, shell);
    await self.skipWaiting();
  })());
});

self.addEventListener('activate', event => {
  event.waitUntil((async () => {
    const cacheNames = await caches.keys();
    await Promise.all(cacheNames
      .filter(name => name.startsWith('yearly-discoveries-shell-') && name !== CACHE_NAME)
      .map(name => caches.delete(name)));
    await self.clients.claim();
  })());
});

self.addEventListener('fetch', event => {
  const request = event.request;
  const url = new URL(request.url);
  if (url.origin !== self.location.origin || request.method !== 'GET') return;

  const isAppShellNavigation = url.pathname === SHELL_URL || /^\/t\/[A-Za-z0-9_-]+\/?$/.test(url.pathname);
  if (request.mode === 'navigate' && isAppShellNavigation) {
    event.respondWith((async () => {
      let response;
      try {
        response = await fetch(request);
      } catch {
        try {
          const cache = await caches.open(CACHE_NAME);
          const shell = await cache.match(SHELL_URL);
          if (shell) return shell;
        } catch (error) {
          console.warn('Could not read the offline app shell cache.', error);
        }
        return new Response(
          '<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Offline</title><p>Connect once to prepare the app shell. Only tapes previously saved on this device are available offline.</p>',
          {headers: {'Content-Type': 'text/html; charset=utf-8', 'Cache-Control': 'no-store'}}
        );
      }
      if (url.pathname === SHELL_URL && !url.search && cacheable(response, SHELL_URL)) {
        try {
          const cache = await caches.open(CACHE_NAME);
          await cache.put(SHELL_URL, response.clone());
        } catch (error) {
          console.warn('Could not update the offline app shell cache.', error);
        }
      }
      return response;
    })());
    return;
  }

  if (STATIC_ASSETS.includes(url.pathname)) {
    event.respondWith((async () => {
      try {
        const cache = await caches.open(CACHE_NAME);
        const asset = await cache.match(url.pathname);
        if (asset) return asset;
      } catch (error) {
        console.warn('Could not read the app shell asset cache.', error);
      }
      return fetch(request);
    })());
  }
});

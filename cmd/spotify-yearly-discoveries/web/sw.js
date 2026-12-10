const CACHE_NAME = 'yearly-discoveries-shell-v1';
const SHELL_URL = '/';
const STATIC_ASSETS = ['/manifest.webmanifest', '/icon.svg'];

self.addEventListener('install', event => {
  event.waitUntil((async () => {
    const cache = await caches.open(CACHE_NAME);
    for (const url of STATIC_ASSETS) {
      const response = await fetch(url, {credentials: 'same-origin'});
      if (!response.ok || response.type !== 'basic') {
        throw new Error(`Could not cache app shell asset: ${url}`);
      }
      await cache.put(url, response);
    }

    const shell = await fetch(SHELL_URL, {credentials: 'same-origin'});
    if (!shell.ok || shell.redirected || new URL(shell.url).origin !== self.location.origin) {
      throw new Error('Could not cache the authenticated app shell.');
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

  if (request.mode === 'navigate' && url.pathname === SHELL_URL) {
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
          '<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Offline</title><p>Connect once while signed in to prepare the app shell. Spotify discoveries are not saved offline.</p>',
          {headers: {'Content-Type': 'text/html; charset=utf-8', 'Cache-Control': 'no-store'}}
        );
      }
      if (response.ok && !response.redirected && new URL(response.url).origin === self.location.origin) {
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

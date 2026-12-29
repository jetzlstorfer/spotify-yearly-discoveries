const assert = require('node:assert/strict');
const {readFileSync} = require('node:fs');
const {join} = require('node:path');
const {test} = require('node:test');
const {createContext, runInContext} = require('node:vm');

const origin = 'https://mixtapes.example';
const code = readFileSync(join(__dirname, 'sw.js'), 'utf8');

function response(body, status = 200, path = '/', redirected = false) {
  const result = new Response(body, {status});
  Object.defineProperties(result, {
    url:{value:origin + path}, type:{value:'basic'}, redirected:{value:redirected}
  });
  return result;
}

function worker() {
  const listeners = new Map();
  const stores = new Map();
  const context = createContext({
    URL, Response, console,
    self:{
      location:{origin},
      addEventListener:(name, callback) => listeners.set(name, callback),
      skipWaiting:async () => {}, clients:{claim:async () => {}}
    },
    caches:{
      open:async name => {
        if (!stores.has(name)) stores.set(name, new Map());
        const store = stores.get(name);
        return {
          match:async key => store.get(key)?.clone(),
          put:async (key, value) => { store.set(key, value.clone()); }
        };
      },
      keys:async () => Array.from(stores.keys()),
      delete:async name => stores.delete(name)
    },
    fetch:async () => { throw new TypeError('Network unavailable'); }
  });
  runInContext(code, context);
  return {
    context, stores,
    async lifecycle(name) {
      let done;
      listeners.get(name)({waitUntil:promise => { done = promise; }});
      await done;
    },
    request(path, method = 'GET', mode = 'navigate') {
      let result;
      listeners.get('fetch')({
        request:{url:new URL(path, origin).href, method, mode},
        respondWith:promise => { result = promise; }
      });
      return result;
    }
  };
}

test('the worker never intercepts APIs, auth, writes, or external images', () => {
  const sw = worker();
  for (const path of ['/api/songs?year=2025', '/api/config', '/api/shares', '/api/shared-tapes/abc', '/login', '/callback', '/api/callback?code=one&state=two', '/logout', 'https://images.example/album.jpg']) {
    assert.equal(sw.request(path), undefined, path);
  }
  assert.ok(sw.request('/t/abc'));
  assert.equal(sw.request('/api/playlists', 'POST', 'cors'), undefined);
  assert.equal(sw.request('/', 'POST'), undefined);
});

test('install caches only the generic shell and required static assets', async () => {
  const sw = worker();
  sw.context.fetch = async path => response(path === '/' ? 'identity-free shell' : 'static asset', 200, path);
  await sw.lifecycle('install');
  const cache = [...sw.stores.values()][0];
  assert.deepEqual([...cache.keys()].sort(), ['/', '/icon.svg', '/manifest.webmanifest']);
  assert.equal(await cache.get('/').text(), 'identity-free shell');
});

test('install refuses to cache a login redirect', async () => {
  const sw = worker();
  sw.context.fetch = async path => response('login', 200, path, path === '/');
  await assert.rejects(sw.lifecycle('install'), /app shell/);
  assert.ok([...sw.stores.values()].every(cache => !cache.has('/')));
});

test('offline navigation reopens only the cached shell', async () => {
  const sw = worker();
  sw.context.fetch = async path => response('identity-free shell', 200, path);
  await sw.lifecycle('install');
  sw.context.fetch = async () => { throw new TypeError('Offline'); };
  const result = await sw.request('/');
  assert.equal(await result.text(), 'identity-free shell');
});

test('offline shared-tape navigation reopens the generic shell without caching tape data', async () => {
  const sw = worker();
  sw.context.fetch = async path => response('identity-free shell', 200, path);
  await sw.lifecycle('install');
  sw.context.fetch = async () => { throw new TypeError('Offline'); };
  const result = await sw.request('/t/abc123');
  assert.equal(await result.text(), 'identity-free shell');
  const cache = [...sw.stores.values()][0];
  assert.deepEqual([...cache.keys()].sort(), ['/', '/icon.svg', '/manifest.webmanifest']);
});

test('live auth redirects and failures are never masked by the cached shell', async () => {
  for (const status of [302, 401, 403, 503]) {
    const sw = worker();
    sw.context.fetch = async path => response('cached shell', 200, path);
    await sw.lifecycle('install');
    sw.context.fetch = async () => response('live response', status);
    const result = await sw.request('/');
    assert.equal(result.status, status);
    assert.equal(await result.text(), 'live response');
    const cached = [...sw.stores.values()][0].get('/');
    assert.equal(await cached.text(), 'cached shell');
  }
});

test('a missing offline shell explains that only previously saved tapes are available', async () => {
  const sw = worker();
  const result = await sw.request('/');
  assert.ok((await result.text()).includes('Only tapes previously saved on this device are available offline'));
});

test('an installed v2 shell upgrades without retaining private or tape responses', async () => {
  const sw = worker();
  sw.stores.set('yearly-discoveries-shell-v2', new Map([['/', response('old')]]));
  sw.stores.set('unrelated-app', new Map());
  sw.context.fetch = async (path, options) => {
    assert.equal(options.credentials, 'omit');
    return response('new', 200, path);
  };
  await sw.lifecycle('install');
  await sw.lifecycle('activate');
  assert.equal(sw.stores.has('yearly-discoveries-shell-v2'), false);
  assert.equal(sw.stores.has('unrelated-app'), true);
  for (const path of ['/', '/t/abc', '/?code=sensitive']) {
    sw.context.fetch = async () => {
      const result = response('not the generic shell', 200, path);
      if (path === '/') result.headers.set('Cache-Control', 'private, no-store');
      return result;
    };
    assert.equal(await (await sw.request(path)).text(), 'not the generic shell');
  }
  sw.context.fetch = async () => { throw new TypeError('Offline'); };
  assert.equal(await (await sw.request('/')).text(), 'new');
});

test('blocked shell storage keeps the offline explanation and online assets usable', async () => {
  const sw = worker();
  const warnings = [];
  sw.context.console = {warn:message => warnings.push(message)};
  sw.context.caches.open = async () => { throw new Error('Storage unavailable'); };
  assert.ok((await (await sw.request('/')).text()).includes('Only tapes previously saved on this device are available offline'));
  sw.context.fetch = async () => response('live icon', 200, '/icon.svg');
  assert.equal(await (await sw.request('/icon.svg', 'GET', 'cors')).text(), 'live icon');
  assert.equal(warnings.length, 2);
});

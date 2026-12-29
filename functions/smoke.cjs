const assert = require('node:assert/strict');
const {readFileSync} = require('node:fs');
const {join} = require('node:path');

const base = 'http://127.0.0.1:7071';
const id = 'a'.repeat(32);
const web = join(__dirname, '..', 'cmd', 'spotify-yearly-discoveries', 'web');

async function request(path, status, options = {}) {
  const result = await fetch(base + path, {redirect: 'manual', ...options});
  assert.equal(result.status, status, `${options.method || 'GET'} ${path}`);
  assert.match(result.headers.get('cache-control') || '', /no-store|no-cache/, path);
  return result;
}

async function smoke() {
  for (const [path, file, mime] of [
    ['/', 'index.html', 'text/html'],
    ['/index.html', 'index.html', 'text/html'],
    ['/faq', 'faq.html', 'text/html'],
    ['/faq.html', 'faq.html', 'text/html'],
    [`/t/${id}`, 'index.html', 'text/html'],
    ['/sw.js', 'sw.js', 'application/javascript'],
    ['/manifest.webmanifest', 'manifest.webmanifest', 'application/manifest+json'],
    ['/icon.svg', 'icon.svg', 'image/svg+xml'],
    ['/tailwind.min.css', 'tailwind.min.css', 'text/css'],
  ]) {
    for (const method of ['GET', 'HEAD']) {
      const result = await request(path, 200, {method});
      assert.equal(result.headers.get('content-type')?.split(';')[0], mime, path);
      if (path === '/sw.js') assert.equal(result.headers.get('service-worker-allowed'), '/');
      if (path.startsWith('/t/')) assert.equal(result.headers.get('referrer-policy'), 'no-referrer');
      const body = Buffer.from(await result.arrayBuffer());
      const expected = method === 'HEAD' ? Buffer.alloc(0) : readFileSync(join(web, file));
      assert.ok(body.equals(expected), `unexpected ${method} body for ${path}`);
    }
  }
  for (const path of ['/missing.js', '/api/missing', '/t/invalid', '/songs']) {
    await request(path, 404);
  }
  assert.ok((await (await request('/api/config', 200)).json()).startYear);
  const login = await request('/api/login', 302);
  const target = new URL(login.headers.get('location'));
  assert.equal(target.searchParams.get('redirect_uri'), 'https://mixtape.example/api/callback');
  const cookie = login.headers.get('set-cookie');
  assert.ok(cookie.startsWith(`oauth_state=${target.searchParams.get('state')};`));
  for (const flag of [/HttpOnly/i, /Secure/i, /SameSite=Lax/i, /Path=\//i]) assert.match(cookie, flag);
  await request('/api/callback?state=wrong&code=fixture', 403, {headers: {cookie: cookie.split(';')[0]}});
  for (const path of ['/api/me', '/api/songs?year=2025', `/api/jobs/${id}`]) {
    const result = await request(path, 401);
    assert.match(result.headers.get('cache-control'), /private/);
    assert.equal((await result.json()).code, 'unauthorized');
  }
  await request('/api/playlists', 401, {method: 'POST', headers: {origin: base}, body: '{}'});
  await request('/api/shares', 403, {method: 'POST', headers: {origin: 'https://other.example'}, body: '{}'});
  await request(`/api/shares/${id}`, 401, {method: 'DELETE'});
  const logout = await request('/api/logout', 303);
  assert.equal(logout.headers.get('location'), '/');
  assert.match(logout.headers.get('set-cookie'), /^session=;/);
}

smoke().catch(error => {
  console.error(error);
  process.exitCode = 1;
});

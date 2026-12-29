const assert = require('node:assert/strict');
const {mkdtempSync, readFileSync, rmSync} = require('node:fs');
const {tmpdir} = require('node:os');
const {join} = require('node:path');
const {test} = require('node:test');
const {runInNewContext} = require('node:vm');
const buildBridge = require('./build-bridge.cjs');

test('the Free bridge forwards only public paths, never callback data or referrers', t => {
  const dir = mkdtempSync(join(tmpdir(), 'bridge-'));
  t.after(() => rmSync(dir, {recursive: true, force: true}));
  const out = join(dir, 'site');
  assert.throws(() => buildBridge('other.example/path', out), /hostname/);
  buildBridge('mixtape.example', out);
  const config = JSON.parse(readFileSync(join(out, 'staticwebapp.config.json')));
  assert.equal(config.globalHeaders['Referrer-Policy'], 'no-referrer');
  assert.ok(config.routes.some(rule => rule.route === '/t/*' && rule.rewrite === '/index.html'));
  const script = readFileSync(join(out, 'index.html'), 'utf8').match(/<script>([^]*?)<\/script>/)[1];
  const tape = '/t/' + 'a'.repeat(32);
  for (const [pathname, target] of [
    ['/', '/'], ['/index.html', '/'], ['/faq', '/faq'], ['/faq.html', '/faq'], [tape, tape],
    ['/t/bad', null], ['//other.example', null], ['/api/callback', null], ['/callback', null],
  ]) {
    let destination;
    const location = {origin: 'https://old.example', pathname, search: '?code=private&next=evil', hash: '#private',
      replace: url => { destination = url; }};
    runInNewContext(script, {location});
    assert.equal(destination, target ? 'https://mixtape.example' + target : undefined, pathname);
  }
});

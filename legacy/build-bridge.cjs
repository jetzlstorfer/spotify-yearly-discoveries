const {mkdirSync, writeFileSync} = require('node:fs');
const {join} = require('node:path');

function buildBridge(hostname, output) {
  if (!/^([a-z0-9]([a-z0-9-]*[a-z0-9])?\.)+[a-z]{2,}$/.test(hostname)) {
    throw new Error('Set CANONICAL_HOSTNAME to the approved DNS hostname only.');
  }
  const origin = `https://${hostname}`;
  mkdirSync(output);
  writeFileSync(join(output, 'staticwebapp.config.json'), JSON.stringify({
    routes: ['/faq', '/faq.html', '/t/*'].map(route => ({route, rewrite: '/index.html'})),
    globalHeaders: {'Cache-Control': 'no-store', 'Referrer-Policy': 'no-referrer'},
  }, null, 2));
  writeFileSync(join(output, 'index.html'), `<!doctype html>
<meta charset="utf-8">
<meta name="referrer" content="no-referrer">
<title>Yearly Discoveries has moved</title>
<a href="${origin}/">Open Yearly Discoveries at its new address</a>
<script>
  const path = location.pathname;
  const target = /^\\/t\\/[a-f0-9]{32}$/.test(path) ? path :
    path === '/faq' || path === '/faq.html' ? '/faq' :
    path === '/' || path === '/index.html' ? '/' : null;
  if (target && location.origin !== '${origin}') location.replace('${origin}' + target);
</script>
`);
  // Installed PWAs will update their existing root registration on the old origin.
  writeFileSync(join(output, 'sw.js'), `self.addEventListener('install', event => event.waitUntil(self.skipWaiting()));
self.addEventListener('activate', event => event.waitUntil((async () => {
  const names = await caches.keys();
  await Promise.all(names.filter(name => name.startsWith('yearly-discoveries-shell-')).map(name => caches.delete(name)));
  await self.registration.unregister();
})()));
`);
}

if (require.main === module) buildBridge(process.env.CANONICAL_HOSTNAME, process.argv[2]);
module.exports = buildBridge;

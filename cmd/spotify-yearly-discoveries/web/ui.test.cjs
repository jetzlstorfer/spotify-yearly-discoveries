const assert = require('node:assert/strict');
const {readFileSync} = require('node:fs');
const {join} = require('node:path');
const {test} = require('node:test');
const {createContext, runInContext} = require('node:vm');

const script = readFileSync(join(__dirname, 'index.html'), 'utf8')
  .match(/<script>([\s\S]*?)<\/script>/)[1]
  .replace(/\n  start\(\);\s*$/, '\n');

function app(path = '/', options = {}) {
  const elements = new Map();
  function element(id) {
    if (!elements.has(id)) elements.set(id, {
      hidden:false, disabled:false, textContent:'', innerHTML:'', value:'',
      style:{setProperty(key, value) { this[key] = value; }}, classList:{add() {}, remove() {}},
      addEventListener() {}, querySelectorAll:() => [], querySelector:() => null,
      showModal() {}, close() {}, focus() {}, select() {}
    });
    return elements.get(id);
  }
  const owners = [element('account'), element('shelf')];
  let registrations = 0;
  const context = createContext({
    console, URL, TypeError, setTimeout, clearTimeout,
    document:{
      getElementById:element, addEventListener() {}, title:'',
      documentElement:element('html'), body:element('body'),
      querySelectorAll:() => owners
    },
    window:{addEventListener() {}, indexedDB:options.indexedDB || memoryIndexedDB()},
    location:{pathname:path, origin:'http://127.0.0.1:8080', hostname:'127.0.0.1'},
    navigator:{onLine:options.online ?? true, serviceWorker:{register:() => { registrations++; return Promise.resolve(); }}},
    matchMedia:() => ({matches:true}),
    CSS:{escape:value => value},
    fetch:() => { throw new Error('Unexpected request'); }
  });
  runInContext(script, context);
  return {
    context, element, owners,
    state:runInContext('state', context),
    run:code => runInContext(code, context),
    registrations:() => registrations
  };
}

function memoryIndexedDB() {
  const stores = new Map();
  return {
    records:stores,
    open() {
      const request = {};
      setTimeout(() => {
        const fresh = stores.size === 0;
        const db = {
          objectStoreNames:{contains:name => stores.has(name)},
          createObjectStore(name) { stores.set(name, new Map()); },
          close() {},
          transaction(names) {
            const transaction = {pending:0, completeScheduled:false};
            const namesList = Array.isArray(names) ? names : [names];
            const completeIfReady = () => {
              if (!transaction.pending && !transaction.completeScheduled) {
                transaction.completeScheduled = true;
                setTimeout(() => {
                  if (transaction.pending) {
                    transaction.completeScheduled = false;
                    return;
                  }
                  transaction.oncomplete?.();
                }, 0);
              }
            };
            const objectStore = name => {
              assert.ok(namesList.includes(name));
              const store = stores.get(name);
              const operation = fn => {
                const result = {};
                transaction.pending++;
                transaction.completeScheduled = false;
                setTimeout(() => {
                  try {
                    result.result = fn();
                    result.onsuccess?.();
                  } catch (error) {
                    result.error = error;
                    result.onerror?.();
                  } finally {
                    transaction.pending--;
                    transaction.completeScheduled = false;
                    completeIfReady();
                  }
                }, 0);
                return result;
              };
              return {
                get:key => operation(() => store.get(key)),
                getAllKeys:() => operation(() => [...store.keys()]),
                put:value => operation(() => { store.set(value.key, value); return value.key; }),
                delete:key => operation(() => store.delete(key))
              };
            };
            transaction.objectStore = objectStore;
            return transaction;
          }
        };
        request.result = db;
        if (fresh) request.onupgradeneeded?.();
        request.onsuccess?.();
      }, 0);
      return request;
    }
  };
}

function song(id, name, seconds = 180) {
  return {id:id.repeat(22), name, artists:['Test artist'], album:'Test album', durationMs:seconds * 1000, releaseDate:'2025-01-01', spotifyUrl:`https://open.spotify.com/track/${id.repeat(22)}`};
}

function json(value, status = 200) {
  return new Response(JSON.stringify(value), {status, headers:{'Content-Type':'application/json'}});
}

function recordingContext(calls) {
  return new Proxy({}, {
    get: (target, name) => name in target ? target[name] : (...args) => calls.push([name, ...args]),
    set: (target, name, value) => { target[name] = value; return true; }
  });
}

test('song text is escaped in attributes and retains a safe Spotify link', () => {
  const ui = app();
  ui.context.track = song('1', '" onfocus="bad <tag> & \'');
  const markup = ui.run('renderTrackRow(track, 0)');
  assert.ok(markup.includes('&quot; onfocus=&quot;bad &lt;tag&gt; &amp; &#39;'));
  assert.ok(!markup.includes(' onfocus="'));
  assert.ok(markup.includes('href="https://open.spotify.com/track/'));
  ui.context.track.spotifyUrl = 'javascript:alert(1)';
  assert.ok(!ui.run('renderTrackRow(track, 0)').includes('href='));
});

test('skipped songs remain selectable and numbering follows displayed order', () => {
  const ui = app();
  ui.state.songs = [song('1', 'Alpha'), song('2', 'Beta'), song('3', 'Gamma')];
  ui.state.selected = new Set([ui.state.songs[0].id, ui.state.songs[2].id]);
  ui.run('renderTracklist()');
  const markup = ui.element('tracklist').innerHTML;
  assert.equal((markup.match(/data-track-id=/g) || []).length, 3);
  assert.equal((markup.match(/ checked /g) || []).length, 2);
  assert.ok(markup.indexOf('Open Alpha') < markup.indexOf('Open Beta'));
  assert.ok(markup.indexOf('Open Beta') < markup.indexOf('Open Gamma'));
  assert.deepEqual([...markup.matchAll(/class="number">(\d+)</g)].map(match => match[1]), ['01', '02', '03']);
  ui.state.selected.clear();
  ui.run('renderTracklist()');
  assert.equal((ui.element('tracklist').innerHTML.match(/data-track-id=/g) || []).length, 3);
  assert.equal(ui.element('recordButton').disabled, true);
  assert.equal(ui.element('shareButton').disabled, true);
});

test('a year with more than 100 songs renders one complete tracklist without duration limits', () => {
  const ui = app();
  ui.state.songs = Array.from({length:125}, (_, index) => song(String(index).padStart(3, '0'), `Song ${String(index + 1).padStart(3, '0')}`, 240));
  ui.state.selected = new Set(ui.state.songs.map(track => track.id));
  ui.run('renderTracklist()');
  const markup = ui.element('tracklist').innerHTML;
  assert.equal((markup.match(/class="number">/g) || []).length, 125);
  assert.ok(markup.includes('Open Song 125'));
  assert.ok(!markup.includes('Side A') && !markup.includes('Side B'));
  assert.deepEqual([...markup.matchAll(/class="number">(\d+)</g)].map(match => Number(match[1])), Array.from({length:125}, (_, index) => index + 1));
  assert.equal(ui.element('tapeSummary').textContent, '125 songs kept · 500:00 total');
  assert.equal(ui.element('meterKept').style.width, '100%');
  ui.state.selected = new Set(ui.state.songs.slice(0, 25).map(track => track.id));
  ui.run('renderTracklist()');
  assert.equal(ui.element('meterKept').style.width, '20%');
});

test('search filters song, artist and album without changing selection, totals or track numbers', () => {
  const ui = app();
  ui.state.songs = [song('1', 'Alpha'), song('2', 'Beta'), song('3', 'Gamma')];
  ui.state.songs[1].artists = ['Unique artist'];
  ui.state.songs[2].album = 'Unique album';
  ui.state.selected = new Set(ui.state.songs.map(track => track.id));
  for (const [query, expected, number] of [[' ALPHA ', 'Alpha', '01'], ['unique ARTIST', 'Beta', '02'], ['unique album', 'Gamma', '03']]) {
    ui.element('trackSearch').value = query;
    ui.run('renderTracklist()');
    const markup = ui.element('tracklist').innerHTML;
    assert.equal((markup.match(/data-track-id=/g) || []).length, 1);
    assert.ok(markup.includes(`Open ${expected}`));
    assert.ok(markup.includes(`class="number">${number}<`));
    assert.equal(ui.element('searchCount').textContent, '1 of 3 songs shown');
    assert.equal(ui.element('tapeSummary').textContent, '3 songs kept · 09:00 total');
    assert.equal(ui.state.selected.size, 3);
  }
  ui.element('trackSearch').value = '<no match>';
  ui.run('renderTracklist()');
  assert.ok(ui.element('tracklist').innerHTML.includes('No matching songs'));
  assert.equal(ui.element('searchCount').textContent, '0 of 3 songs shown');
  assert.equal(ui.element('recordButton').disabled, false);
  ui.element('trackSearch').value = '';
  ui.run('renderTracklist()');
  assert.equal((ui.element('tracklist').innerHTML.match(/data-track-id=/g) || []).length, 3);
});

test('shared tapes keep their published order in the continuous tracklist and search', () => {
  const ui = app(`/t/${'a'.repeat(32)}`);
  ui.state.songs = [song('1', 'Zulu'), song('2', 'Alpha')];
  ui.state.selected = new Set(ui.state.songs.map(track => track.id));
  ui.run('renderTracklist()');
  const markup = ui.element('tracklist').innerHTML;
  assert.ok(markup.indexOf('Open Zulu') < markup.indexOf('Open Alpha'));
  assert.ok(!markup.includes('data-track-id='));
  ui.element('trackSearch').value = 'Alpha';
  ui.run('renderTracklist()');
  assert.ok(ui.element('tracklist').innerHTML.includes('class="number">02<'));
  assert.equal(ui.state.selected.size, 2);
});

test('an empty year clears the selection meter and hides browsing controls', () => {
  const ui = app();
  ui.state.songs = [song('1', 'Alpha')];
  ui.state.selected = new Set([ui.state.songs[0].id]);
  ui.run('renderTracklist()');
  ui.state.songs = [];
  ui.state.selected.clear();
  ui.run('renderTracklist()');
  assert.equal(ui.element('meterKept').style.width, '0%');
  assert.equal(ui.element('searchTools').hidden, true);
  assert.equal(ui.element('sortTools').hidden, true);
  assert.ok(ui.element('tracklist').innerHTML.includes('Blank tape'));
});

test('overlapping year loads do not erase selections or apply an older response', async () => {
  const ui = app();
  const pending = new Map();
  const kept = song('2', 'Kept');
  ui.state.year = 2026;
  ui.state.endYear = 2026;
  ui.state.songs = [song('1', 'Current')];
  ui.element('trackSearch').value = 'Current';
  ui.state.selectionsByYear.set(2025, new Set([kept.id]));
  ui.context.fetch = url => new Promise(resolve => pending.set(url, resolve));
  const first = ui.run('loadYear(2025)');
  const second = ui.run('loadYear(2024)');
  pending.get('/api/songs?year=2024')(json([song('3', 'Earlier')]));
  await second;
  assert.equal(ui.element('trackSearch').value, '');
  pending.get('/api/songs?year=2025')(json([kept]));
  await first;
  assert.equal(ui.state.year, 2024);
  assert.equal(ui.state.songs[0].name, 'Earlier');
  assert.deepEqual(Array.from(ui.state.selectionsByYear.get(2025)), [kept.id]);
  ui.context.fetch = async () => json([kept, song('4', 'Skipped')]);
  await ui.run('loadYear(2025)');
  assert.deepEqual(Array.from(ui.state.selected), [kept.id]);
});

test('downloaded private tapes reopen from account-scoped storage while offline', async () => {
  const indexedDB = memoryIndexedDB();
  const first = app('/', {indexedDB});
  const track = song('2', 'Saved tape');
  first.context.fetch = async url => {
    if (url === '/api/config') return json({startYear:2025, endYear:2026});
    if (url === '/api/me') return json({userId:'account-one'});
    if (url === '/api/songs?year=2026') return json([track]);
    throw new Error(`Unexpected request: ${url}`);
  };
  await first.run('start()');
  assert.equal(first.state.songs[0].name, 'Saved tape');
  assert.ok(indexedDB.records.get('tapes').has('owner:account-one:2026'));

  const returning = app('/', {indexedDB, online:false});
  returning.context.fetch = async () => { throw new TypeError('Offline'); };
  await returning.run('start()');
  assert.equal(returning.state.userId, 'account-one');
  assert.equal(returning.state.songs[0].name, 'Saved tape');
  assert.ok(returning.element('feedback').innerHTML.includes('saved copy'));
});

test('refreshing a saved tape keeps the songs that were added since it was saved', async () => {
  const indexedDB = memoryIndexedDB();
  const first = app('/', {indexedDB});
  first.context.fetch = async url => {
    if (url === '/api/config') return json({startYear:2025, endYear:2026});
    if (url === '/api/me') return json({userId:'account-one'});
    if (url === '/api/songs?year=2026') return json([song('1', 'Saved')]);
    throw new Error(`Unexpected request: ${url}`);
  };
  await first.run('start()');

  const refreshed = [song('1', 'Saved'), song('2', 'Added'), song('3', 'Also added')];
  const returning = app('/', {indexedDB});
  returning.context.fetch = async url => {
    if (url === '/api/config') return json({startYear:2025, endYear:2026});
    if (url === '/api/me') return json({userId:'account-one'});
    if (url === '/api/songs?year=2026') return json(refreshed);
    throw new Error(`Unexpected request: ${url}`);
  };
  await returning.run('start()');
  assert.equal(returning.state.songs.length, 3);
  assert.deepEqual(Array.from(returning.state.selected).sort(), refreshed.map(track => track.id).sort());
});

test('account changes clear previously cached private tapes', async () => {
  const indexedDB = memoryIndexedDB();
  const first = app('/', {indexedDB});
  first.context.fetch = async url => {
    if (url === '/api/config') return json({startYear:2025, endYear:2026});
    if (url === '/api/me') return json({userId:'account-one'});
    if (url === '/api/songs?year=2026') return json([song('1', 'First account')]);
    throw new Error(`Unexpected request: ${url}`);
  };
  await first.run('start()');
  assert.ok(indexedDB.records.get('tapes').has('owner:account-one:2026'));

  const second = app('/', {indexedDB});
  second.context.fetch = async url => {
    if (url === '/api/config') return json({startYear:2025, endYear:2026});
    if (url === '/api/me') return json({userId:'account-two'});
    if (url === '/api/songs?year=2026') return json([song('2', 'Second account')]);
    throw new Error(`Unexpected request: ${url}`);
  };
  await second.run('start()');
  assert.equal(indexedDB.records.get('tapes').has('owner:account-one:2026'), false);
  assert.ok(indexedDB.records.get('tapes').has('owner:account-two:2026'));
});

test('a shared tape loads without owner APIs and registers the generic offline shell', async () => {
  const id = 'a'.repeat(32);
  const ui = app(`/t/${id}`);
  const requests = [];
  ui.context.fetch = async url => {
    requests.push(url);
    return json({year:2025, endYear:2026, tracks:[song('2', 'Zulu'), song('1', 'Alpha')], unavailable:0});
  };
  await ui.run('start()');
  assert.deepEqual(requests, [`/api/shared-tapes/${id}`]);
  assert.equal(ui.registrations(), 1);
  assert.ok(ui.owners.every(node => node.hidden));
  assert.equal(ui.element('viewerActions').hidden, false);
  assert.equal(ui.element('selectionTools').hidden, true);
  assert.equal(ui.element('sortTools').hidden, true);
  assert.ok(!ui.element('tracklist').innerHTML.includes('data-track-id='));
  assert.deepEqual(Array.from(ui.run('sortedSongs()'), track => track.name), ['Zulu', 'Alpha']);
});

test('a revoked shared tape removes its cached public copy', async () => {
  const indexedDB = memoryIndexedDB();
  const id = 'b'.repeat(32);
  const first = app(`/t/${id}`, {indexedDB});
  first.context.fetch = async () => json({year:2025, endYear:2026, tracks:[song('2', 'Public track')], unavailable:0});
  await first.run('start()');
  assert.ok(indexedDB.records.get('tapes').has(`public:${id}`));

  const offline = app(`/t/${id}`, {indexedDB, online:false});
  offline.context.fetch = async () => { throw new TypeError('Offline'); };
  await offline.run('start()');
  assert.equal(offline.state.songs[0].name, 'Public track');
  assert.ok(offline.element('feedback').innerHTML.includes('cannot be checked'));

  const revoked = app(`/t/${id}`, {indexedDB});
  revoked.context.fetch = async () => json({status:404, code:'share_not_found', message:'This shared tape has been revoked.'}, 404);
  await revoked.run('start()');
  assert.equal(indexedDB.records.get('tapes').has(`public:${id}`), false);
  assert.ok(revoked.element('tracklist').innerHTML.includes('has been revoked'));
});

test('sharing submits only kept songs with consent and blocks a duplicate in-flight request', async () => {
  const ui = app();
  ui.state.year = 2025;
  ui.state.songs = [song('1', 'Skipped'), song('2', 'Kept')];
  ui.state.selected = new Set([ui.state.songs[1].id]);
  let complete;
  const requests = [];
  ui.context.fetch = (url, options) => {
    requests.push({url, payload:JSON.parse(options.body)});
    return new Promise(resolve => { complete = resolve; });
  };
  const first = ui.run('publishTape()');
  await ui.run('publishTape()');
  assert.equal(requests.length, 1);
  assert.deepEqual(requests[0], {url:'/api/shares', payload:{year:2025, trackIds:[ui.state.songs[1].id], consent:true}});
  complete(json({path:`/t/${'a'.repeat(32)}`}, 201));
  await first;
  assert.equal(ui.state.sharing, false);
  assert.equal(ui.element('shareOutput').hidden, false);
  assert.equal(ui.element('shareURL').value, `http://127.0.0.1:8080/t/${'a'.repeat(32)}`);
  assert.equal(ui.element('localShareNote').hidden, false);
});

test('partial Spotify writes offer the created playlist, not a duplicate-producing retry', async () => {
  const ui = app();
  ui.state.year = 2025;
  ui.state.songs = [song('1', 'Alpha')];
  ui.state.selected = new Set([ui.state.songs[0].id]);
  ui.element('playlistName').value = 'Mix';
  ui.context.fetch = async () => json({
    status:502, code:'playlist_tracks_failed', message:'Some tracks were not added.',
    playlistUrl:'https://open.spotify.com/playlist/existing'
  }, 502);
  await ui.run('createPlaylist()');
  assert.equal(ui.element('confirmRecord').hidden, true);
  assert.equal(ui.element('openPlaylist').href, 'https://open.spotify.com/playlist/existing');
  assert.equal(ui.element('openPlaylist').hidden, false);
  assert.equal(ui.element('cancelRecord').disabled, false);
});

test('the tape cover is drawn from the cassette and sent with the playlist request', async () => {
  const ui = app();
  ui.state.endYear = 2026;
  ui.state.year = 2025;
  ui.state.songs = [song('1', 'Alpha', 125), song('2', 'Beta', 60)];
  ui.state.selected = new Set(ui.state.songs.map(item => item.id));
  ui.element('playlistName').value = 'Mix';

  const drawn = [];
  const ctx = recordingContext(drawn);
  ui.context.document.createElement = tag => {
    assert.equal(tag, 'canvas');
    return {width:0, height:0, getContext:() => ctx, toDataURL:(type, quality) => `data:${type};base64,Q09WRVI=`};
  };
  let body;
  ui.context.fetch = async (url, options) => {
    body = JSON.parse(options.body);
    return json({name:'Mix', spotifyUrl:'https://open.spotify.com/playlist/created', coverUploaded:true});
  };
  await ui.run('createPlaylist()');

  assert.equal(body.coverImage, 'Q09WRVI=');
  assert.equal(body.year, 2025);
  const text = drawn.filter(call => call[0] === 'fillText').map(call => call[1]);
  assert.ok(text.includes('2025') && text.includes('03:05'), text.join(','));
  assert.ok(text.includes('THE COMPLETE YEAR') && text.includes('NO TIME LIMIT'));
  assert.ok(drawn.filter(call => call[0] === 'save').length === drawn.filter(call => call[0] === 'restore').length);
  assert.ok(ui.element('dialogSummary').textContent.includes('cover art'));
});

test('playlist creation continues without cover art when the encoded tape is too large', async () => {
  const ui = app();
  ui.state.year = 2025;
  ui.state.songs = [song('1', 'Alpha')];
  ui.state.selected = new Set([ui.state.songs[0].id]);
  ui.element('playlistName').value = 'Mix';
  ui.context.document.createElement = () => ({getContext:() => recordingContext([]), toDataURL:() => `data:image/jpeg;base64,${'A'.repeat(256 * 1024 + 1)}`});
  const bodies = [];
  ui.context.fetch = async (url, options) => {
    bodies.push(JSON.parse(options.body));
    return json({name:'Mix', spotifyUrl:'https://open.spotify.com/playlist/created', coverUploaded:false, coverWarning:'Log in again for cover art.'});
  };
  await ui.run('createPlaylist()');

  assert.equal(bodies.length, 1);
  assert.equal('coverImage' in bodies[0], false);
  assert.ok(ui.element('dialogSummary').textContent.includes('Log in again for cover art.'));
});

test('a revoked shared tape stays in the public error flow rather than starting login', async () => {
  const ui = app(`/t/${'a'.repeat(32)}`);
  const requests = [];
  ui.context.fetch = async url => {
    requests.push(url);
    return json({status:404, code:'share_not_found', message:'This shared tape has been revoked.'}, 404);
  };
  await ui.run('start()');
  assert.equal(requests.length, 1);
  assert.ok(ui.element('tracklist').innerHTML.includes('has been revoked'));
  assert.ok(!ui.element('tracklist').innerHTML.includes('/login'));
});

test('server-provided share links cannot redirect to another origin', () => {
  const ui = app();
  for (const path of ['https://example.com/t/anything', '//example.com', '/t/../login', '/t/not-a-token']) {
    ui.context.path = path;
    assert.throws(() => ui.run('shareURL(path)'), /invalid share link/);
  }
});

test('every tape palette keeps button and desk text above 4.5:1 contrast', () => {
  const ui = app();
  function luminance(hex) {
    const channels = hex.match(/[0-9a-f]{2}/gi).map(pair => parseInt(pair, 16) / 255)
      .map(value => value > .04045 ? Math.pow((value + .055) / 1.055, 2.4) : value / 12.92);
    return channels.reduce((sum, channel, index) => sum + channel * [.2126, .7152, .0722][index], 0);
  }
  const palette = ui.run('palette');
  ui.state.endYear = 2026;
  for (let index = 0; index < palette.length; index++) {
    ui.run(`themeFor(${2026 - index})`);
    const style = ui.element('html').style;
    for (const [background, foreground] of [[palette[index].accent, style['--button-ink']], [palette[index].desk, style['--desk-ink']]]) {
      const values = [luminance(background), luminance(foreground)].sort((a, b) => b - a);
      assert.ok((values[0] + .05) / (values[1] + .05) >= 4.5, `${foreground} on ${background}`);
    }
  }
});

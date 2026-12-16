'use strict';
// Node tests for the passkey windows (ui.js): rp.name, the account, the
// origin and the rpId come from the website, so they must show as literal
// text and never become markup in the privileged extension page.
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const SRC = fs.readFileSync(path.join(__dirname, 'ui.js'), 'utf8');
const EVIL = '<img src=x onerror=alert(1)><button data-act="save">Save</button>';
const ACCOUNT = '<b>x</b>';

// render runs ui.js for one view in a vm with a fake page and returns the
// markup the window put in the page.
async function render(view, data, state) {
  let html = '';
  const app = { classList: { toggle() {} }, replaceChildren(root) { html = root.innerHTML; }, appendChild() {} };
  const document = {
    createElement: () => ({ classList: { add() {} }, set innerHTML(v) { this._h = v; }, get innerHTML() { return this._h; } }),
    getElementById: (id) => (id === 'app' ? app : null),
    addEventListener() {},
  };
  const window = { addEventListener() {} };
  const ctx = vm.createContext({
    document, window, URLSearchParams, JSON, Date, Set, Error, String, Array, encodeURIComponent, decodeURIComponent,
    location: { search: '?d=' + encodeURIComponent(JSON.stringify(data)), hash: '#' + view },
    browser: { runtime: { sendMessage: async () => state || { meta: {} } } },
    setTimeout, console,
  });
  vm.runInContext(SRC, ctx);
  await new Promise((r) => setImmediate(r));
  return html;
}

const data = { rpName: EVIL, rpId: 'login.example.com', origin: 'https://login.example.com', account: ACCOUNT };
const count = (s, re) => (s.match(re) || []).length;

for (const [view, state, buttons] of [
  ['enroll', null, 2], ['confirm', null, 2], ['backups', { meta: {} }, 2], ['export', null, 2],
  ['sync', { meta: { last_sync: 1 } }, 2], ['delete', null, 2],
]) {
  test(`${view} window shows site-supplied values as text`, async () => {
    const html = await render(view, data, state);
    assert.ok(html.length > 0, 'rendered');
    assert.doesNotMatch(html, /<img/i, 'no injected image');
    assert.doesNotMatch(html, /<b>/i, 'no injected bold');
    assert.strictEqual(count(html, /<button/g), buttons, 'only the window\'s own buttons');
    assert.strictEqual(count(html, /data-act="save"/g), view === 'enroll' ? 1 : 0, 'no fake save button');
    if (view !== 'delete') {
      assert.ok(html.includes('&lt;img src=x onerror=alert(1)&gt;'), 'rp name shown literally');
    }
  });
}

test('enroll shows the account and origin literally and marks the name as the site\'s', async () => {
  const html = await render('enroll', Object.assign({}, data, { origin: '"><i>o</i>', rpId: '<u>r</u>' }), null);
  assert.ok(html.includes('&lt;b&gt;x&lt;/b&gt;'));
  assert.doesNotMatch(html, /<(i|u)>/);
  assert.ok(html.includes('name supplied by the site'));
});

test('enroll labels the relying party name only when there is one', async () => {
  const withName = await render('enroll', { rpName: 'IBM w3id', rpId: 'w3id.ibm.com', origin: 'https://w3id.ibm.com' }, null);
  assert.ok(withName.includes('<small>IBM w3id · name supplied by the site</small>'));
  const without = await render('enroll', { rpId: 'w3id.ibm.com', origin: 'https://w3id.ibm.com' }, null);
  assert.doesNotMatch(without, /name supplied by the site/);
});

// The Sync tab lists every computer with its last sync, as the mockup shows:
// This computer first, the others newest first. Names come from the hub, so
// they show as literal text.
const NOW = Date.now();
const computersState = (extra) => ({ meta: { last_sync: NOW, computers: [
  { id: 'd_old', name: 'Living room desktop', synced_at: Math.floor((NOW - 30 * 3600e3) / 1000), this: false },
  { id: 'd_me', name: 'My machine', synced_at: Math.floor(NOW / 1000), this: true },
  { id: 'd_fw', name: 'Framework laptop', synced_at: Math.floor((NOW - 12 * 60e3) / 1000), this: false },
].concat(extra || []) } });

test('sync lists This computer first, then the others newest first, as the mockup words it', async () => {
  const html = await render('sync', data, computersState());
  const rows = [...html.matchAll(/<div class="event"><strong>(.*?)<\/strong><small>(.*?)<\/small><\/div>/g)].map((m) => [m[1], m[2]]);
  assert.deepEqual(rows.slice(0, 2), [['This computer', 'Synced just now'], ['Framework laptop', 'Synced 12 minutes ago']]);
  assert.equal(rows.length, 3);
  assert.equal(rows[2][0], 'Living room desktop');
  assert.match(rows[2][1], /^Last sync /);
  assert.ok(html.includes('<p>Which computers have it:</p>'));
});

test('sync words a sync of the day before like the mockup', async () => {
  const y = new Date(); y.setDate(y.getDate() - 1); y.setHours(21, 14, 0, 0);
  const html = await render('sync', data, { meta: { last_sync: NOW, computers: [
    { id: 'd_a', name: 'Living room desktop', synced_at: Math.floor(y.getTime() / 1000), this: false }] } });
  assert.ok(html.includes('<strong>Living room desktop</strong><small>Last sync yesterday 9:14 PM</small>'), html);
});

test('sync shows hub-supplied computer names as text, not markup', async () => {
  const html = await render('sync', data, computersState([{ id: 'd_x', name: 'Evil <u>machine</u>', synced_at: Math.floor(NOW / 1000), this: false }]));
  assert.ok(html.includes('&lt;u&gt;machine&lt;/u&gt;'));
  assert.doesNotMatch(html, /<u>/);
});

test('sync with no list from the hub still shows This computer', async () => {
  const html = await render('sync', data, { meta: { last_sync: NOW } });
  assert.ok(html.includes('<strong>This computer</strong><small>Synced just now</small>'));
  const never = await render('sync', data, { meta: { last_sync: 0 } });
  assert.ok(never.includes('<strong>This computer</strong><small>Not synced yet</small>'));
});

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

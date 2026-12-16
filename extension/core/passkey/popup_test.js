'use strict';
// Node tests for the passkey view in the toolbar popup (popup.js): the
// states of the approved mockup, the actions that go to the background,
// and that every value the site supplied shows as text. The page is a
// small fake DOM: popup.js only uses createElement, textContent, append,
// setAttribute, dataset and addEventListener.
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

class Node {
  constructor(tag) { this.tag = tag; this.children = []; this.dataset = {}; this.attrs = {}; this.handlers = {}; this.className = ''; this._t = ''; }
  set textContent(v) { this._t = String(v); this.children = []; }
  get textContent() { return this._t + this.children.map((c) => (typeof c === 'string' ? c : c.textContent)).join(''); }
  append(...xs) { this.children.push(...xs); }
  replaceChildren(...xs) { this.children = xs; this._t = ''; }
  setAttribute(k, v) { this.attrs[k] = String(v); }
  addEventListener(ev, fn) { this.handlers[ev] = fn; }
  all(pred, out = []) { for (const c of this.children) { if (typeof c !== 'string') { if (pred(c)) { out.push(c); } c.all(pred, out); } } return out; }
  buttons() { return this.all((n) => n.tag === 'button'); }
  button(label) { return this.buttons().find((b) => b.textContent === label); }
  click() { return this.handlers.click({ target: this }); }
}

function rig(replies) {
  const created = [];
  const document = { createElement: (tag) => { const n = new Node(tag); created.push(tag); return n; } };
  const sent = [];
  const send = async (cmd, extra) => { sent.push(Object.assign({ cmd }, extra)); const r = replies[cmd]; return typeof r === 'function' ? r(extra) : r; };
  const ctx = vm.createContext({ document, Date, Intl, Math, Number, String, Array, Object, JSON, globalThis: {} });
  ctx.globalThis = ctx;
  vm.runInContext(fs.readFileSync(path.join(__dirname, 'popup.js'), 'utf8'), ctx);
  const root = new Node('div');
  const view = ctx.PKPopup.create({ root, send });
  return { root, view, sent, created };
}

const NOW = Date.now();
const two = [
  { rp_id: 'login.example.com', rp_name: 'Example Cloud', origin: 'https://login.example.com', account: 'sam@example.com',
    created: 1, last_backup: Math.floor((NOW - 3600e3) / 1000), sync: 'synced', last_sync: Math.floor((NOW - 240e3) / 1000), staged: false },
  { rp_id: 'mail.example.com', rp_name: 'Example Mail', origin: 'https://mail.example.com', account: 'pat@example.com',
    created: 1, last_backup: 0, sync: 'off', last_sync: 0, staged: false },
];

test('the list has one card per passkey, with the site name marked as the site\'s own', async () => {
  const r = rig({ list: { creds: two, has_store: true } });
  await r.view.load();
  const cards = r.root.all((n) => n.tag === 'section' && n.className === 'window');
  assert.equal(cards.length, 2);
  const t = cards[0].textContent;
  assert.match(t, /Example Cloud/);
  assert.match(t, /login\.example\.com · name supplied by the site/);
  assert.match(t, /sam@example\.com/);
  assert.match(t, /Unverified · supplied by the site/);
  assert.match(t, /Last backed up: /);
  assert.match(t, /Synced through your hub/);
  assert.match(t, /Synced 4 minutes ago/);
  assert.match(cards[1].textContent, /Not backed up/);
  assert.match(cards[1].textContent, /Not synced/);
  assert.deepEqual(cards[0].buttons().map((b) => b.textContent), ['Backups', 'Sync', 'Delete passkey']);
  assert.equal(cards[0].button('Delete passkey').className, 'danger');
});

test('the footer holds Restore from file and Lock now outside the scrolling list', async () => {
  const r = rig({ list: { creds: two, has_store: true } });
  await r.view.load();
  const foot = r.root.all((n) => n.className === 'foot')[0];
  assert.deepEqual(foot.buttons().map((b) => b.textContent), ['Restore from file', 'Lock now']);
  const scroll = r.root.all((n) => n.className === 'scroll')[0];
  assert.equal(scroll.all((n) => n === foot).length, 0);
});

test('no passkeys: Restore from file is the one primary button', async () => {
  const r = rig({ list: { creds: [], has_store: true } });
  await r.view.load();
  assert.match(r.root.textContent, /No passkeys on this computer/);
  assert.deepEqual(r.root.buttons().map((b) => [b.textContent, b.className]), [['Restore from file', 'primary']]);
});

test('locked: only Unlock passkeys, no Restore, no list', async () => {
  const r = rig({ list: { creds: [], locked: true, has_store: true } });
  await r.view.load();
  assert.match(r.root.textContent, /Passkeys locked/);
  assert.match(r.root.textContent, /Scheduled jobs can’t use locked passkeys\./);
  assert.deepEqual(r.root.buttons().map((b) => [b.textContent, b.className]), [['Unlock passkeys', 'primary']]);
});

test('Backups, Sync and Delete ask the background to open that window for that passkey', async () => {
  const r = rig({ list: { creds: two, has_store: true }, window: { ok: true } });
  await r.view.load();
  const card = r.root.all((n) => n.className === 'window')[1];
  await card.button('Backups').click();
  await card.button('Sync').click();
  await card.button('Delete passkey').click();
  assert.deepEqual(r.sent.filter((s) => s.cmd === 'window'), ['backups', 'sync', 'delete'].map((view) =>
    ({ cmd: 'window', view, rp_id: 'mail.example.com', account: 'pat@example.com' })));
});

test('Restore from file opens the restore window; Unlock opens the unlock window', async () => {
  let locked = { creds: [], has_store: true };
  const r = rig({ list: () => locked, window: { ok: true } });
  await r.view.load();
  await r.root.button('Restore from file').click();
  locked = { creds: [], locked: true, has_store: true };
  await r.view.load();
  await r.root.button('Unlock passkeys').click();
  assert.deepEqual(r.sent.filter((s) => s.cmd === 'window'), [{ cmd: 'window', view: 'import' }, { cmd: 'window', view: 'unlock' }]);
});

test('Lock now locks and shows the locked view', async () => {
  let st = { creds: two, has_store: true };
  const r = rig({ list: () => st, lock: () => { st = { creds: [], locked: true, has_store: true }; return { ok: true }; } });
  await r.view.load();
  await r.root.button('Lock now').click();
  assert.ok(r.sent.some((s) => s.cmd === 'lock'));
  assert.match(r.root.textContent, /Passkeys locked/);
});

test('after the unlock window closes unlocked, the list appears', async () => {
  let st = { creds: [], locked: true, has_store: true };
  const r = rig({ list: () => st, window: () => { st = { creds: two, has_store: true }; return { ok: true, unlocked: true }; } });
  await r.view.load();
  await r.root.button('Unlock passkeys').click();
  assert.match(r.root.textContent, /Example Cloud/);
});

test('site-supplied values show as text and never become elements', async () => {
  const evil = '<img src=x onerror=alert(1)>';
  const r = rig({ list: { creds: [Object.assign({}, two[0], { rp_name: evil, account: evil, rp_id: evil })], has_store: true } });
  await r.view.load();
  assert.ok(!r.created.includes('img'));
  assert.ok(r.root.textContent.includes(evil));
});

test('a failed action shows a message instead of failing silently', async () => {
  const r = rig({ list: { creds: two, has_store: true }, window: { error: 'locked' } });
  await r.view.load();
  await r.root.all((n) => n.className === 'window')[0].button('Backups').click();
  assert.match(r.root.textContent, /Couldn’t open that window/);
});

test('an unreachable background shows the retry message', async () => {
  const r = rig({ list: () => { throw new Error('gone'); } });
  await r.view.load();
  assert.match(r.root.textContent, /Couldn’t read your passkeys/);
});

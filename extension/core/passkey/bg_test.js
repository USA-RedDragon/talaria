'use strict';
// Node tests for the passkey background's hub-facing ops, run by
// passkey_node_test.go: the credential metadata the daemon may read, and
// the windows the hub may ask it to open. bg.js runs in a vm with a fake
// browser; the crypto is real.
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const RPID = 'login.example.com';
const ORIGIN = 'https://login.example.com';

function rig() {
  const storage = {};
  const opened = [];
  const event = () => ({ fns: [], addListener(fn) { this.fns.push(fn); }, removeListener() {} });
  const browser = {
    storage: { local: {
      get: async (keys) => Object.fromEntries(keys.filter((k) => k in storage).map((k) => [k, storage[k]])),
      set: async (o) => { Object.assign(storage, JSON.parse(JSON.stringify(o))); },
    } },
    runtime: { getURL: (p) => 'moz-extension://x/' + p },
    windows: {
      create: async (o) => { opened.push(o.url); return { id: opened.length }; },
      remove: async () => {},
      onRemoved: event(),
    },
  };
  const ctx = { browser, crypto: globalThis.crypto, TextEncoder, TextDecoder, URL, URLSearchParams, btoa, atob,
    setTimeout: () => 0, clearTimeout() {}, console };
  ctx.self = ctx;
  ctx.globalThis = ctx;
  vm.createContext(ctx);
  for (const f of ['lib.js', 'authn.js', 'sync.js', 'bg.js']) {
    vm.runInContext(fs.readFileSync(path.join(__dirname, f), 'utf8'), ctx, { filename: f });
  }
  // Sync is off: no daemon in these tests.
  ctx.talariaPasskeySend = () => {};
  return { pk: ctx.talariaPasskey, opened, storage, setSend: (fn) => { ctx.talariaPasskeySend = fn; } };
}

async function enrolled(r) {
  await r.pk.state.ready;
  r.pk.state.meta.synced = false;
  const out = await r.pk.unlock('pw');
  assert.equal(out.ok, true, JSON.stringify(out));
  await r.pk.state.authn.create({ rpId: RPID, origin: ORIGIN, challenge: 'c0', rpName: 'Example Login',
    user: { id: 'dXNlci0x', name: 'jacob@example.com', displayName: 'Jacob' } });
}

test('creds reports metadata only, never keys, ids or user handles', async () => {
  const r = rig();
  await enrolled(r);
  const before = Date.now();
  const out = await r.pk.creds();
  assert.equal(out.creds.length, 1);
  const c = out.creds[0];
  assert.deepEqual(Object.keys(c).sort(),
    ['account', 'created', 'last_backup', 'last_sync', 'origin', 'rp_id', 'rp_name', 'staged', 'sync'].sort());
  assert.equal(c.rp_name, 'Example Login');
  assert.equal(c.rp_id, RPID);
  assert.equal(c.origin, ORIGIN);
  assert.equal(c.account, 'jacob@example.com');
  assert.equal(c.staged, true);
  assert.equal(c.sync, 'off');
  assert.equal(c.last_backup, 0);
  assert.ok(c.created > 0 && c.created <= Math.ceil(before / 1000));
  const raw = JSON.stringify(out);
  for (const secret of [Object.keys(r.pk.state.store.creds)[0], 'dXNlci0x', r.pk.state.store.creds[Object.keys(r.pk.state.store.creds)[0]].pkcs8]) {
    assert.ok(!raw.includes(secret), 'creds leaked ' + secret);
  }
});

test('creds while locked is empty and says so', async () => {
  const r = rig();
  await r.pk.state.ready;
  const out = await r.pk.creds();
  assert.deepEqual(out, { creds: [], locked: true });
});

test('a backup after a credential was made counts as its last backup', async () => {
  const r = rig();
  await enrolled(r);
  await r.pk.uiCommand({ cmd: 'export', passphrase: 'bk' }, {});
  const c = (await r.pk.creds()).creds[0];
  assert.ok(c.last_backup >= c.created);
});

test('open opens the Backups or Delete window for a held passkey only', async () => {
  const r = rig();
  await enrolled(r);
  assert.deepEqual(await r.pk.open({ rp_id: RPID, origin: ORIGIN, window: 'backups' }), { opened: true });
  assert.match(r.opened.at(-1), /passkey\.html\?.*#backups$/);
  assert.deepEqual(await r.pk.open({ rp_id: RPID, origin: ORIGIN, window: 'delete' }), { opened: true });
  assert.match(r.opened.at(-1), /#delete$/);
  const n = r.opened.length;
  assert.deepEqual(await r.pk.open({ rp_id: 'other.example', origin: 'https://other.example', window: 'delete' }), { opened: false });
  assert.deepEqual(await r.pk.open({ rp_id: RPID, origin: ORIGIN, window: 'eval' }), { opened: false });
  assert.equal(r.opened.length, n);
});

test('Backups opens on a computer with no passkey yet, so a backup can be restored', async () => {
  const r = rig();
  await r.pk.state.ready;
  r.pk.state.meta.synced = false;
  assert.equal((await r.pk.unlock('pw')).ok, true);
  assert.deepEqual(await r.pk.open({ rp_id: RPID, origin: ORIGIN, window: 'backups' }), { opened: true });
  assert.match(r.opened.at(-1), /#backups$/);
  assert.deepEqual(await r.pk.open({ rp_id: RPID, origin: ORIGIN, window: 'delete' }), { opened: false });
});

test('open while locked asks to unlock first', async () => {
  const r = rig();
  await r.pk.state.ready;
  assert.deepEqual(await r.pk.open({ rp_id: RPID, origin: ORIGIN, window: 'backups' }), { opened: true });
  assert.match(r.opened.at(-1), /#unlock$/);
});

test('the delete window removes the passkey of that site and pushes the change', async () => {
  const r = rig();
  await enrolled(r);
  const out = await r.pk.uiCommand({ cmd: 'delete', rp_id: RPID }, {});
  assert.equal(out.ok, true, JSON.stringify(out));
  assert.equal(out.deleted, 1);
  assert.deepEqual((await r.pk.creds()).creds, []);
  // A keyless tombstone stays, so the deletion wins the vault merge.
  const left = Object.values(r.pk.state.store.creds);
  assert.equal(left.length, 1);
  assert.ok(left[0].deleted && !left[0].pkcs8);
  assert.equal((await r.pk.status({ rp_id: RPID })).enrolled, false);
  assert.equal((await r.pk.status({ rp_id: RPID })).rp_name, '');
  const pushed = r.storage.passkey_store;
  assert.ok(pushed && pushed.ct, 'the deletion was persisted');
});

test('a backup restores into a fresh profile with its own backup passphrase', async () => {
  const a = rig();
  await enrolled(a);
  const id = Object.keys(a.pk.state.store.creds)[0];
  a.pk.state.authn.confirm(id);
  const out = await a.pk.uiCommand({ cmd: 'export', passphrase: 'backup words' }, {});
  assert.ok(out.blob && out.blob.ct);
  const b = rig();
  await b.pk.state.ready;
  b.pk.state.meta.synced = false;
  assert.equal((await b.pk.unlock('other unlock')).ok, true);
  const wrong = await b.pk.uiCommand({ cmd: 'restore', blob: out.blob, passphrase: 'pw' }, {});
  assert.ok(wrong.error, 'the unlock passphrase of A must not open a backup made with its own passphrase');
  const res = await b.pk.uiCommand({ cmd: 'restore', blob: out.blob, passphrase: 'backup words' }, {});
  assert.equal(res.ok, true, JSON.stringify(res));
  const st = await b.pk.status({ rp_id: RPID });
  assert.equal(st.enrolled, true);
  assert.equal(st.rp_name, 'Example Login');
  assert.equal(st.account, 'jacob@example.com');
});

test('a sync keeps the hub\'s list of computers for the Sync tab', async () => {
  const r = rig();
  await r.pk.state.ready;
  r.pk.state.meta.synced = false;
  assert.equal((await r.pk.unlock('pw')).ok, true);
  r.pk.state.meta.synced = true;
  const list = [
    { id: 'd_1', name: 'Framework laptop', synced_at: 1800000000, this: false },
    { id: 'd_2', name: 'desktop', synced_at: 1800000100, this: true },
  ];
  let vault = '';
  r.setSend((msg) => {
    const res = msg.args.action === 'get' ? { version: vault ? 1 : 0, vault, computers: [] } : { version: 1, computers: list };
    if (msg.args.action === 'put') { vault = msg.args.vault; }
    setImmediate(() => r.pk.daemonAnswer({ id: msg.id, ok: true, result: res }));
  });
  assert.equal(await r.pk.syncNow(), true);
  const st = await r.pk.uiCommand({ cmd: 'state' }, {});
  assert.deepEqual(st.meta.computers, list);
  assert.equal(Object.keys(JSON.parse(JSON.stringify(st))).includes('vault'), false);
});

const POPUP = { url: 'moz-extension://x/pagechat.html' };

test('list gives the popup metadata only, and whether a store exists', async () => {
  const r = rig();
  await enrolled(r);
  const out = await r.pk.uiCommand({ cmd: 'list' }, POPUP);
  assert.equal(out.has_store, true);
  assert.equal(out.creds.length, 1);
  assert.equal(out.creds[0].rp_name, 'Example Login');
  const id = Object.keys(r.pk.state.store.creds)[0];
  for (const secret of [id, 'dXNlci0x', r.pk.state.store.creds[id].pkcs8]) {
    assert.ok(!JSON.stringify(out).includes(secret), 'list leaked ' + secret);
  }
});

test('list while locked says locked and carries no passkeys', async () => {
  const r = rig();
  await r.pk.state.ready;
  assert.deepEqual(await r.pk.uiCommand({ cmd: 'list' }, POPUP), { creds: [], locked: true, has_store: false });
});

test('the popup opens Backups, Sync and Delete for one passkey, with the stored name and account', async () => {
  const r = rig();
  await enrolled(r);
  for (const view of ['backups', 'sync', 'delete']) {
    const out = await r.pk.uiCommand({ cmd: 'window', view, rp_id: RPID, account: 'jacob@example.com' }, POPUP);
    assert.equal(out.ok, true, JSON.stringify(out));
    assert.match(r.opened.at(-1), new RegExp('passkey\\.html\\?.*#' + view + '$'));
    const d = JSON.parse(decodeURIComponent(r.opened.at(-1).match(/&d=([^#]+)/)[1]));
    assert.deepEqual(d, { rpId: RPID, origin: ORIGIN, rpName: 'Example Login', account: 'jacob@example.com' });
  }
});

test('the popup window command refuses unknown views, unknown sites and callers outside the extension pages', async () => {
  const r = rig();
  await enrolled(r);
  const n = r.opened.length;
  assert.ok((await r.pk.uiCommand({ cmd: 'window', view: 'export', rp_id: RPID }, POPUP)).error);
  assert.ok((await r.pk.uiCommand({ cmd: 'window', view: 'delete', rp_id: 'other.example' }, POPUP)).error);
  assert.ok((await r.pk.uiCommand({ cmd: 'window', view: 'backups', rp_id: RPID }, { url: 'https://evil.example/' })).error);
  assert.ok((await r.pk.uiCommand({ cmd: 'list' }, { url: 'https://evil.example/' })).error);
  assert.equal(r.opened.length, n);
});

test('the popup restores from a file even with no passkey, but not while locked', async () => {
  const r = rig();
  await r.pk.state.ready;
  const locked = await r.pk.uiCommand({ cmd: 'window', view: 'import' }, POPUP);
  assert.equal(locked.error, 'locked');
  r.pk.state.meta.synced = false;
  assert.equal((await r.pk.unlock('pw')).ok, true);
  assert.equal((await r.pk.uiCommand({ cmd: 'window', view: 'import' }, POPUP)).ok, true);
  assert.match(r.opened.at(-1), /#import$/);
});

test('the popup Unlock opens the extension\'s unlock window and says whether it unlocked', async () => {
  const r = rig();
  await r.pk.state.ready;
  const pending = r.pk.uiCommand({ cmd: 'window', view: 'unlock' }, POPUP);
  await new Promise((res) => setImmediate(res));
  assert.match(r.opened.at(-1), /#unlock$/);
  assert.ok(!r.opened.at(-1).includes('&d='), 'no passphrase or data goes in the window url');
  await r.pk.uiCommand({ cmd: 'answer', flow: 'flow1', answer: null }, {});
  assert.deepEqual(await pending, { ok: true, unlocked: false });
});

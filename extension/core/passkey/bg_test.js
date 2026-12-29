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

function rig(storage = {}) {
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
    assert.ok(!raw.includes(secret), 'creds leaked credential material');
  }
});

test('creds while locked is empty and says so', async () => {
  const r = rig();
  await r.pk.state.ready;
  const out = await r.pk.creds();
  assert.deepEqual(out, { creds: [], locked: true, selectable: true });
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
    assert.ok(!JSON.stringify(out).includes(secret), 'list leaked credential material');
  }
});

test('list while locked says locked and carries no passkeys', async () => {
  const r = rig();
  await r.pk.state.ready;
  assert.deepEqual(await r.pk.uiCommand({ cmd: 'list' }, POPUP), { creds: [], locked: true, selectable: true, has_store: false });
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

async function confirmKey(r, name, origin = ORIGIN) {
  const key = await r.pk.state.authn.create({ rpId: RPID, origin, challenge: 'fixture-create', rpName: 'Example Login',
    user: { id: btoa(name), name } });
  assert.equal((await r.pk.uiCommand({ cmd: 'confirm', credential: key.id }, {})).ok, true);
  return key;
}

function respondToGet(r, decision) {
  const requests = [], uses = [];
  r.setSend(({ type, id, args }) => {
    if (type === 'passkey_request') { requests.push(args); }
    if (type === 'passkey_use') { uses.push(args); }
    setImmediate(() => r.pk.daemonAnswer({ id, ok: true, result: type === 'passkey_request' ? decision : {} }));
  });
  return { requests, uses };
}

function get(r, opts = {}, origin = ORIGIN) {
  return r.pk.ceremony({ op: 'get', opts: { rpId: RPID, challenge: 'fixture-get', ...opts } },
    { url: origin + '/login', frameId: 0, tab: { id: 1 } });
}

test('a selected grant signs with the picked passkey, not the first credential on the site', async () => {
  const r = rig();
  await enrolled(r);
  const first = await confirmKey(r, 'first@example.test');
  const second = await confirmKey(r, 'second@example.test');
  const out = await r.pk.creds();
  assert.equal(out.selectable, true, 'must advertise account-binding capability');
  assert.equal(out.locked, false);
  assert.equal(out.creds.find((c) => c.staged).selection, undefined);
  const a = out.creds.find((c) => c.account === 'first@example.test');
  const b = out.creds.find((c) => c.account === 'second@example.test');
  assert.ok(/^v1\.[A-Za-z0-9_-]{43}$/.test(a.selection), 'first key must have an opaque selection');
  assert.ok(/^v1\.[A-Za-z0-9_-]{43}$/.test(b.selection), 'second key must have an opaque selection');
  assert.ok(a.selection !== b.selection, 'the two keys must have different selections');
  const raw = JSON.stringify(out);
  for (const [id, c] of Object.entries(r.pk.state.store.creds)) {
    assert.ok(![id, c.user.id, c.pkcs8].some((v) => raw.includes(v)), 'metadata leaked credential material');
  }
  const { requests, uses } = respondToGet(r, { allow: true, scope: 'selected', selection: b.selection });
  const actual = await get(r, { allowCredentials: [first.id, second.id] });
  assert.ok(actual.result?.id === second.id && actual.result?.response.signature, 'the selected credential must sign');
  assert.ok(!Object.hasOwn(actual.result, 'selection'), 'the selection must not go to the site');
  assert.equal(requests.length, 1);
  assert.equal(requests[0].selectable, true);
  assert.ok(!JSON.stringify(requests).includes(b.selection), 'the site cannot send any credential selection hint');
  assert.equal(uses.length, 1);
  assert.equal(uses[0].account, 'second@example.test');
});

test('selected grants do not fall back for a missing, malformed, stale or ineligible selection', async (t) => {
  const r = rig();
  await enrolled(r);
  const first = await confirmKey(r, 'first@example.test');
  const second = await confirmKey(r, 'second@example.test');
  const choice = (await r.pk.creds()).creds.find((c) => c.account === 'second@example.test').selection;
  assert.ok(choice, 'the candidate must be selectable before the negative cases');
  for (const [name, selection, opts, origin, scope] of [
    ['missing selection', undefined],
    ['unsupported version', 'v2.' + choice.slice(3)],
    ['unknown selection', 'v1.' + 'A'.repeat(43)],
    ['RP allowlist excludes selected credential', choice, { allowCredentials: [first.id] }],
    ['malformed RP allowlist', choice, { allowCredentials: second.id }],
    ['other port on the same RP', choice, {}, ORIGIN + ':8443'],
    ['non-selected grant carrying a selection', choice, {}, ORIGIN, 'device'],
  ]) {
    await t.test(name, async () => {
      const { uses } = respondToGet(r, { allow: true, scope: scope || 'selected', selection });
      const failed = await get(r, opts, origin);
      assert.ok(failed.error && !failed.result && !failed.decline, 'a bound grant must not fall back to any authenticator');
      assert.equal(uses.length, 1);
      assert.equal(uses[0].account, '');
      assert.ok(uses[0].result !== 'ok');
    });
  }
  const { uses } = respondToGet(r, { allow: true, scope: 'device' });
  const legacy = await get(r, { allowCredentials: [second.id] });
  assert.ok(legacy.result?.id === second.id, 'legacy authorization must still use WebAuthn eligibility');
  assert.equal(uses[0].account, 'second@example.test');
});

test('selections survive a background restart but are local to one browser profile', async () => {
  const r = rig();
  await enrolled(r);
  const key = await confirmKey(r, 'first@example.test');
  const pick = async (rig) => (await rig.pk.creds()).creds.find((c) => !c.staged).selection;
  const choice = await pick(r);
  assert.ok(choice, 'a confirmed key must have a selection');
  const restarted = rig(r.storage);
  assert.equal((await restarted.pk.unlock('pw')).ok, true);
  assert.ok(await pick(restarted) === choice, 'the reference must survive unlock in the same profile');
  respondToGet(restarted, { allow: true, scope: 'selected', selection: choice });
  assert.ok((await get(restarted)).result?.id === key.id, 'the saved selection must remain usable');

  const clonedVault = rig({ passkey_store: r.storage.passkey_store, passkey_meta: r.storage.passkey_meta });
  assert.equal((await clonedVault.pk.unlock('pw')).ok, true);
  assert.ok(await pick(clonedVault) !== choice, 'sharing the credential vault must not share a selection');
  respondToGet(clonedVault, { allow: true, scope: 'selected', selection: choice });
  assert.ok((await get(clonedVault)).error, 'another profile cannot spend the old selection');
});

test('deleting or replacing the selected key cannot authorize a different or restored key', async () => {
  const r = rig();
  await enrolled(r);
  const key = await confirmKey(r, 'work@example.test');
  const previous = (await r.pk.creds()).creds.find((c) => !c.staged).selection;
  assert.ok(previous, 'the original key must have a selection');
  const { blob } = await r.pk.uiCommand({ cmd: 'export', passphrase: 'fixture backup' }, {});
  assert.ok(blob && blob.ct, 'the backup must be available');
  assert.equal((await r.pk.uiCommand({ cmd: 'delete', rp_id: RPID }, {})).ok, true);

  const replacement = await confirmKey(r, 'work@example.test');
  respondToGet(r, { allow: true, scope: 'selected', selection: previous });
  assert.ok((await get(r)).error, 'another key with the same account label must not inherit the grant');

  assert.equal((await r.pk.uiCommand({ cmd: 'restore', blob, passphrase: 'fixture backup' }, {})).ok, true);
  const both = (await r.pk.creds()).creds.filter((c) => !c.staged);
  assert.equal(both.length, 2);
  assert.ok(both.every((c) => c.selection && c.selection !== previous), 'restoring an old key must not revive the grant');
  assert.ok((await get(r, { allowCredentials: [key.id, replacement.id] })).error, 'the old selection must remain refused');

  const newChoice = both[0].selection;
  respondToGet(r, { allow: true, scope: 'selected', selection: newChoice });
  const renewed = await get(r);
  assert.ok(renewed.result, 'a new permission may authorize a restored or replacement key');
});

test('vault sync may replace the selected record with an identical copy during signing', async () => {
  const r = rig();
  await enrolled(r);
  const key = await confirmKey(r, 'work@example.test');
  const choice = (await r.pk.creds()).creds.find((c) => !c.staged).selection;
  assert.ok(choice, 'the selected credential must be live');
  const authn = r.pk.state.authn;
  const realGet = authn.get.bind(authn);
  authn.get = async (options) => {
    const out = await realGet(options);
    authn.store.creds[key.id] = { ...authn.store.creds[key.id] };
    return out;
  };
  respondToGet(r, { allow: true, scope: 'selected', selection: choice });
  assert.ok((await get(r)).result?.id === key.id, 'an unchanged credential must remain usable after a vault merge');
});

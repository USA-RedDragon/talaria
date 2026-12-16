'use strict';
// Node tests for vault sync: two extension instances converge on the same
// credentials, a stale version is refused, and the daemon never sees
// plaintext.
const test = require('node:test');
const assert = require('node:assert');
const { Authenticator, merge } = require('./authn.js');
const { sync } = require('./sync.js');

const RPID = 'login.example.com';
const ORIGIN = 'https://login.example.com';
const PW = 'correct horse';

// fakeHub is the hub's vault API: version, blob, compare-and-swap writes.
function fakeHub() {
  let version = 0;
  let blob = '';
  const puts = [];
  return {
    hub: {
      async get() { return { version, vault: blob }; },
      async put(ifVersion, vault) {
        puts.push({ ifVersion, vault });
        if (ifVersion !== version) {
          const err = new Error('version_conflict');
          err.code = 'version_conflict';
          throw err;
        }
        version += 1;
        blob = vault;
        return { version };
      },
    },
    puts,
    peek() { return { version, blob }; },
  };
}

// transportOf adapts a fakeHub to the daemon's vault call shape.
function transportOf(hub) {
  return async (call) => {
    if (call.action === 'get') { return hub.get(); }
    return hub.put(call.version, call.vault);
  };
}

test('two instances converge on the same credentials', async () => {
  const { hub } = fakeHub();
  const a = new Authenticator();
  const b = new Authenticator();
  const inA = await a.create({ rpId: RPID, origin: ORIGIN, challenge: 'c0', user: { id: 'dXNlci0x', name: 'jacob' } });
  a.confirm(inA.id);
  // A pushes first.
  await sync(a.store, PW, transportOf(hub));
  // B unlocks with the same passphrase and pulls: it sees A's credential.
  await sync(b.store, PW, transportOf(hub));
  assert.ok(b.store.creds[inA.id], 'B has the credential A made');
  const inB = await b.create({ rpId: RPID, origin: ORIGIN, challenge: 'c1', user: { id: 'dXNlci0x', name: 'jacob' } });
  b.confirm(inB.id);
  await sync(b.store, PW, transportOf(hub));
  // A syncs again and converges on both.
  await sync(a.store, PW, transportOf(hub));
  assert.ok(a.store.creds[inB.id], 'A has the credential B made');
  assert.deepEqual(Object.keys(a.store.creds).sort(), Object.keys(b.store.creds).sort());
  // The stored blob decrypts to the merged set.
  const got = await Authenticator.decrypt((await hub.get()).vault, PW);
  assert.deepEqual(Object.keys(got).sort(), Object.keys(b.store.creds).sort());
});

test('a stale version pulls, merges and retries instead of overwriting', async () => {
  const fake = fakeHub();
  const a = new Authenticator();
  const inA = await a.create({ rpId: RPID, origin: ORIGIN, challenge: 'c0', user: { id: 'u' } });
  a.confirm(inA.id);
  await sync(a.store, PW, transportOf(fake.hub));
  const b = new Authenticator();
  await sync(b.store, PW, transportOf(fake.hub));
  // Both hold version 1. B writes a new credential; A's next write is stale.
  const inB = await b.create({ rpId: RPID, origin: ORIGIN, challenge: 'c1', user: { id: 'u' } });
  b.confirm(inB.id);
  await sync(b.store, PW, transportOf(fake.hub));
  const before = fake.peek();
  const version = await sync(a.store, PW, transportOf(fake.hub));
  assert.ok(version >= before.version, 'the retry wrote a newer version');
  assert.ok(a.store.creds[inB.id], 'the retry kept the other device\'s credential');
  assert.ok(a.store.creds[inA.id]);
});

test('the wrong passphrase never writes a vault', async () => {
  const { hub } = fakeHub();
  const a = new Authenticator();
  await a.create({ rpId: RPID, origin: ORIGIN, challenge: 'c0', user: { id: 'u' } });
  await sync(a.store, PW, transportOf(hub));
  const before = await hub.get();
  // A second device that cannot decrypt the hub's vault writes nothing.
  const b = new Authenticator();
  await assert.rejects(() => sync(b.store, 'wrong horse', transportOf(hub)), /OperationError|decryption/);
  const got = await hub.get();
  assert.deepEqual(got, before, 'the vault did not change');
});

test('the blob never carries plaintext', async () => {
  const fake = fakeHub();
  const a = new Authenticator();
  await a.create({ rpId: RPID, origin: ORIGIN, challenge: 'c0', user: { id: 'dXNlci0x', name: 'jacob' } });
  await sync(a.store, PW, transportOf(fake.hub));
  const blob = fake.peek().blob;
  assert.ok(!blob.includes('pkcs8') && !blob.includes('BEGIN'), 'no key material in the blob');
  assert.ok(JSON.parse(blob).ct, 'the blob is the AES-GCM envelope');
  void merge;
});

test('a deletion syncs: the other computer drops the passkey and it never comes back', async () => {
  const { hub } = fakeHub();
  const t = transportOf(hub);
  const a = new Authenticator({ creds: {} });
  const created = await a.create({ rpId: RPID, origin: ORIGIN, challenge: 'c', user: { id: 'dQ', name: 'j' } });
  a.confirm(created.id);
  await sync(a.store, PW, t);
  const b = { creds: {} };
  await sync(b, PW, t);
  assert.ok(b.creds[created.id] && b.creds[created.id].pkcs8);
  a.remove(RPID);
  assert.deepEqual(a.usable(RPID), []);
  await sync(a.store, PW, t);
  // B still holds the live copy locally; the tombstone wins the merge.
  await sync(b, PW, t);
  assert.ok(!b.creds[created.id].pkcs8, 'B kept the key of a deleted passkey');
  assert.deepEqual(new Authenticator(b).usable(RPID), []);
  // The tombstone carries no key material.
  assert.deepEqual(Object.keys(b.creds[created.id]).sort(), ['deleted', 'rpId']);
});

test('restoring a deleted passkey from a backup beats the older tombstone', () => {
  const live = { rpId: RPID, pkcs8: 'k', confirmed: true, restored: 2000 };
  const tomb = { rpId: RPID, deleted: 1000 };
  assert.equal(merge({ x: live }, { x: tomb }).x, live);
  assert.equal(merge({ x: tomb }, { x: live }).x, live);
  // A deletion after the restore wins again.
  const later = { rpId: RPID, deleted: 3000 };
  assert.equal(merge({ x: live }, { x: later }).x, later);
});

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

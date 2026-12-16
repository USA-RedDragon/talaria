'use strict';
// Node tests for the passkey library and authenticator, run by
// passkey_node_test.go. No browser, no virtual authenticator: the crypto is
// exercised directly.
const test = require('node:test');
const assert = require('node:assert');
const nodeCrypto = require('node:crypto');
const PK = require('./lib.js');
const { Authenticator, merge } = require('./authn.js');

const RPID = 'login.example.com';
const ORIGIN = 'https://login.example.com';

test('scrypt matches node crypto', async () => {
  const salt = nodeCrypto.randomBytes(16);
  const mine = Buffer.from(await PK.scrypt('pw', new Uint8Array(salt), 1024, 8, 1, 32)).toString('hex');
  const ref = nodeCrypto.scryptSync('pw', salt, 32, { N: 1024, r: 8, p: 1 }).toString('hex');
  assert.equal(mine, ref);
});

test('cbor and base64url round trip', () => {
  const b64u = PK.b64u(new Uint8Array([0, 1, 2, 250, 255]));
  assert.equal(b64u, 'AAEC-v8');
  assert.deepEqual(Array.from(PK.unb64u(b64u)), [0, 1, 2, 250, 255]);
});

test('p1363 to der carries the integer shape', () => {
  const sig = new Uint8Array(64).fill(0x01);
  sig[0] = 0x80; // forces the leading zero byte on r
  const der = PK.p1363ToDer(sig);
  assert.equal(der[0], 0x30);
  assert.equal(der[2], 0x02);
  assert.equal(der[3], 33); // r with the zero byte
});

test('get signs with signCount 0 and the granted flags', async () => {
  const a = new Authenticator();
  const created = await a.create({ rpId: RPID, origin: ORIGIN, challenge: 'c0', user: { id: 'dXNlci0x', name: 'jacob', displayName: 'Jacob' } });
  // Staged credentials never sign.
  await assert.rejects(() => a.get({ rpId: RPID, origin: ORIGIN, challenge: 'c1', allow: true, grant: { id: 'g', scope: 'device', uv: false } }),
    /refused: no credential/);
  assert.ok(a.confirm(created.id));
  const as = await a.get({ rpId: RPID, origin: ORIGIN, challenge: 'c1', allow: true, grant: { id: 'g', scope: 'device', uv: false } });
  const data = PK.unb64u(as.response.authenticatorData);
  assert.equal(data[32] & 0x01, 0x01, 'UP set');
  assert.equal(data[32] & 0x04, 0, 'UV clear when the RP does not require it');
  const count = (data[33] << 24) | (data[34] << 16) | (data[35] << 8) | data[36];
  assert.equal(count, 0, 'signCount stays 0');
});

test('UV is set when the RP requires it, under any grant', async () => {
  const a = new Authenticator();
  const created = await a.create({ rpId: RPID, origin: ORIGIN, challenge: 'c0', user: { id: 'dXNlci0x' } });
  a.confirm(created.id);
  for (const uv of [true, false]) {
    const as = await a.get({ rpId: RPID, origin: ORIGIN, challenge: 'c1', allow: true, userVerification: 'required',
      grant: { id: 'g', scope: 'device', uv } });
    const data = PK.unb64u(as.response.authenticatorData);
    assert.equal((data[32] & 0x05) === 0x05, true, 'UP and UV set');
  }
  const att = PK.unb64u(created.response.attestationObject);
  const hash = new Uint8Array(await crypto.subtle.digest('SHA-256', new TextEncoder().encode(RPID)));
  let at = -1;
  for (let i = 0; i + 33 <= att.length && at < 0; i++) {
    if (hash.every((b, j) => att[i + j] === b)) { at = i; }
  }
  assert.ok(at >= 0, 'rpIdHash found in the attestation');
  assert.equal(att[at + 32], 0x45, 'create sets UP|UV|AT');
});

test('no allowance signs nothing', async () => {
  const a = new Authenticator();
  const created = await a.create({ rpId: RPID, origin: ORIGIN, challenge: 'c0', user: { id: 'dXNlci0x' } });
  a.confirm(created.id);
  await assert.rejects(() => a.get({ rpId: RPID, origin: ORIGIN, challenge: 'c1', allow: false }),
    /refused: no approval/);
  assert.equal(a.store.audit.at(-1).result, 'refused: no approval');
});

test('an origin that is not the site is refused', async () => {
  const a = new Authenticator();
  const created = await a.create({ rpId: RPID, origin: ORIGIN, challenge: 'c0', user: { id: 'dXNlci0x' } });
  a.confirm(created.id);
  await assert.rejects(() => a.get({ rpId: RPID, origin: 'https://evil.example.com', challenge: 'c1', allow: true,
    grant: { id: 'g', scope: 'device', uv: false } }), /refused: rpId does not match origin/);
});

test('excludeCredentials refuses a re-enrollment', async () => {
  const a = new Authenticator();
  const created = await a.create({ rpId: RPID, origin: ORIGIN, challenge: 'c0', user: { id: 'dXNlci0x' } });
  await assert.rejects(() => a.create({ rpId: RPID, origin: ORIGIN, challenge: 'c1', excludeCredentials: [created.id] }),
    /refused: excluded/);
});

test('backup restore keeps credentials, wrong passphrase restores nothing', async () => {
  const a = new Authenticator();
  const created = await a.create({ rpId: RPID, origin: ORIGIN, challenge: 'c0', user: { id: 'dXNlci0x', name: 'jacob' } });
  const blob = await a.backup('correct horse');
  await assert.rejects(() => Authenticator.restore(blob, 'wrong horse'), /OperationError/);
  const restored = await Authenticator.restore(blob, 'correct horse');
  // Restored credentials are staged: restoring a key does not confirm it.
  assert.equal(restored.store.creds[created.id].confirmed, false);
  restored.confirm(created.id);
  const as = await restored.get({ rpId: RPID, origin: ORIGIN, challenge: 'c1', allow: true, grant: { id: 'g', scope: 'device', uv: false } });
  const data = PK.unb64u(as.response.authenticatorData);
  assert.equal((data[33] << 24) | (data[34] << 16) | (data[35] << 8) | data[36], 0);
});

test('merge is a union by credential id and keeps confirmations', () => {
  const local = { a: { rpId: RPID, confirmed: false }, b: { rpId: RPID, confirmed: true } };
  const remote = { b: { rpId: RPID, confirmed: false }, c: { rpId: RPID, confirmed: true } };
  const out = merge(local, remote);
  assert.deepEqual(Object.keys(out).sort(), ['a', 'b', 'c']);
  assert.equal(out.a.confirmed, false);
  assert.equal(out.b.confirmed, true, 'local confirmation wins');
  assert.equal(out.c.confirmed, true);
});

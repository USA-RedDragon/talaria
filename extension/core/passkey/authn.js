// The extension-held software passkey authenticator (ES256, attestation fmt
// none). UP=1 only under the daemon's allowance for the exact rpId and
// origin; UV=1 only when the allowance says the approval was verified with a
// fresh Authentik sign-in. signCount is always 0, as synced passkeys from
// Apple, Google and 1Password report: the RP's challenge is the replay
// protection. Credentials are staged (unconfirmed) until the site accepted
// them and the user confirmed they are listed; staged credentials never sign.
'use strict';
var AUTHN = (function () {
  const PK = typeof module !== 'undefined' ? require('./lib.js') : self.PK;
  const { b64u, unb64u, concat, cbor, p1363ToDer, scrypt, te } = PK;
  const UV_WINDOW_MS = 5 * 60 * 1000;
  const AAGUID = new Uint8Array(16);
  const sha256 = async (b) => new Uint8Array(await crypto.subtle.digest('SHA-256', b));
  const u32 = (n) => Uint8Array.of((n >>> 24) & 0xff, (n >>> 16) & 0xff, (n >>> 8) & 0xff, n & 0xff);
  const u16 = (n) => Uint8Array.of((n >> 8) & 0xff, n & 0xff);

  function hostOf(origin) { return new URL(origin).hostname; }

  class Authenticator {
    // store: { creds: {id: {rpId, user, pkcs8, confirmed}}, audit: [] }
    constructor(store) {
      this.store = store || {};
      this.store.creds = this.store.creds || {};
      this.store.audit = this.store.audit || [];
    }

    audit(op, rpId, origin, grant, up, uv, result) {
      this.store.audit.push({ time: Date.now(), op, site: rpId, origin, grant: grant ? grant.id : null,
        scope: grant ? grant.scope : null, authTime: grant ? grant.authTime : null, up, uv,
        mode: 'pre-approved, unattended', result });
    }

    // usable returns the credential ids of rpId that may sign: confirmed,
    // not deleted.
    usable(rpId, allowCredentials = []) {
      return Object.keys(this.store.creds).filter((k) => this.store.creds[k].rpId === rpId &&
        this.store.creds[k].confirmed !== false && !this.store.creds[k].deleted &&
        (!allowCredentials.length || allowCredentials.includes(k)));
    }

    async create({ rpId, origin, challenge, user, rpName, excludeCredentials = [] }) {
      for (const c of excludeCredentials) {
        if (this.store.creds[c] && !this.store.creds[c].deleted) { this.audit('create', rpId, origin, null, false, false, 'refused: excluded'); throw new Error('refused: excluded'); }
      }
      const kp = await crypto.subtle.generateKey({ name: 'ECDSA', namedCurve: 'P-256' }, true, ['sign', 'verify']);
      const jwk = await crypto.subtle.exportKey('jwk', kp.publicKey);
      const pkcs8 = new Uint8Array(await crypto.subtle.exportKey('pkcs8', kp.privateKey));
      const id = crypto.getRandomValues(new Uint8Array(16));
      const cose = cbor(new Map([[1, 2], [3, -7], [-1, 1], [-2, unb64u(jwk.x)], [-3, unb64u(jwk.y)]]));
      // No UV bit on create: enrollment is the user's own device prompt,
      // not a verified approval.
      const flags = 0x01 | 0x40;
      const authData = concat(await sha256(te.encode(rpId)), Uint8Array.of(flags), u32(0), AAGUID, u16(id.length), id, cose);
      const clientData = te.encode(JSON.stringify({ type: 'webauthn.create', challenge, origin, crossOrigin: false }));
      const att = cbor(new Map([['fmt', 'none'], ['attStmt', new Map()], ['authData', authData]]));
      const cid = b64u(id);
      // Staged: the site has not confirmed it yet.
      this.store.creds[cid] = { rpId, origin, user, rpName: rpName || null, pkcs8: b64u(pkcs8), confirmed: false, count: 0,
        created: Date.now() };
      this.audit('create', rpId, origin, null, true, false, 'ok, unconfirmed');
      return { id: cid, rawId: cid, type: 'public-key',
        response: { clientDataJSON: b64u(clientData), attestationObject: b64u(att), transports: ['internal'] },
        clientExtensionResults: {}, authenticatorAttachment: 'platform' };
    }

    // confirm marks a staged credential active, after the site accepted it
    // and the user saw it listed.
    confirm(id) {
      const c = this.store.creds[id];
      if (!c) { return false; }
      c.confirmed = true;
      return true;
    }

    // remove deletes every passkey of rpId. Each leaves a tombstone, its id
    // with no key, so the deletion wins the vault merge on every computer.
    remove(rpId) {
      let n = 0;
      for (const [id, c] of Object.entries(this.store.creds)) {
        if (c.rpId === rpId && !c.deleted) {
          this.store.creds[id] = { rpId, deleted: Date.now() };
          n++;
        }
      }
      return n;
    }

    async get({ rpId, origin, challenge, allowCredentials = [], userVerification, allow, grant }) {
      if (!allow) {
        this.audit('get', rpId, origin, grant || null, false, false, 'refused: no approval');
        throw new Error('refused: no approval');
      }
      if (hostOf(origin) !== rpId) {
        this.audit('get', rpId, origin, grant || null, false, false, 'refused: rpId does not match origin');
        throw new Error('refused: rpId does not match origin');
      }
      const uv = !!(grant && grant.uv);
      if (userVerification === 'required' && !uv) {
        this.audit('get', rpId, origin, grant, false, false, 'refused: verification required');
        throw new Error('refused: verification required');
      }
      const ids = this.usable(rpId, allowCredentials);
      if (!ids.length) { this.audit('get', rpId, origin, grant, false, false, 'refused: no credential'); throw new Error('refused: no credential'); }
      const cred = this.store.creds[ids[0]];
      // signCount 0 always: synced passkeys report no counter; the RP's
      // challenge is the replay protection.
      const flags = 0x01 | (uv ? 0x04 : 0);
      const authData = concat(await sha256(te.encode(rpId)), Uint8Array.of(flags), u32(0));
      const clientData = te.encode(JSON.stringify({ type: 'webauthn.get', challenge, origin, crossOrigin: false }));
      const key = await crypto.subtle.importKey('pkcs8', unb64u(cred.pkcs8), { name: 'ECDSA', namedCurve: 'P-256' }, false, ['sign']);
      const sig = await crypto.subtle.sign({ name: 'ECDSA', hash: 'SHA-256' }, key, concat(authData, await sha256(clientData)));
      this.audit('get', rpId, origin, grant, true, uv, 'ok');
      return { id: ids[0], rawId: ids[0], type: 'public-key',
        response: { clientDataJSON: b64u(clientData), authenticatorData: b64u(authData), signature: b64u(p1363ToDer(sig)),
          userHandle: cred.user ? cred.user.id : null },
        clientExtensionResults: {}, authenticatorAttachment: 'platform' };
    }

    // Backup and the vault blob share one envelope format: scrypt
    // N=2^14 r=8 p=1 + AES-256-GCM over the credentials JSON.
    async backup(passphrase) {
      const salt = crypto.getRandomValues(new Uint8Array(16)), iv = crypto.getRandomValues(new Uint8Array(12));
      const k = await crypto.subtle.importKey('raw', await scrypt(passphrase, salt, 16384, 8, 1, 32), 'AES-GCM', false, ['encrypt']);
      const ct = new Uint8Array(await crypto.subtle.encrypt({ name: 'AES-GCM', iv }, k, te.encode(JSON.stringify(this.store.creds))));
      return JSON.stringify({ v: 1, kdf: 'scrypt-16384-8-1', salt: b64u(salt), iv: b64u(iv), ct: b64u(ct) });
    }

    static async decrypt(blob, passphrase) {
      const b = JSON.parse(blob);
      const k = await crypto.subtle.importKey('raw', await scrypt(passphrase, unb64u(b.salt), 16384, 8, 1, 32), 'AES-GCM', false, ['decrypt']);
      const pt = await crypto.subtle.decrypt({ name: 'AES-GCM', iv: unb64u(b.iv) }, k, unb64u(b.ct));
      return JSON.parse(new TextDecoder().decode(pt));
    }

    static async restore(blob, passphrase) {
      const creds = await Authenticator.decrypt(blob, passphrase);
      return new Authenticator({ creds, audit: [] });
    }
  }

  // merge folds credentials by id: union, local wins on the same id. A
  // deletion (tombstone) on either side wins over a live key.
  function merge(local, remote) {
    const out = Object.assign({}, remote, local);
    for (const id of Object.keys(out)) {
      const l = local[id], r = remote[id];
      if (l && r && (l.deleted || r.deleted)) {
        // Two tombstones: either. A tombstone and a key restored from a
        // backup after it: the key. Otherwise the deletion wins.
        const tomb = l.deleted ? l : r, other = l.deleted ? r : l;
        out[id] = !other.deleted && (other.restored || 0) > tomb.deleted ? other : tomb;
        continue;
      }
      // A credential confirmed on either side is confirmed.
      if (l && r && r.confirmed === true) { out[id] = Object.assign({}, l, { confirmed: true }); }
    }
    return out;
  }

  return { Authenticator, UV_WINDOW_MS, merge };
})();
if (typeof module !== 'undefined') module.exports = AUTHN;

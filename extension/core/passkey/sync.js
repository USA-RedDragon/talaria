// Vault sync: every Talaria extension of the same user gets the same passkeys
// through the hub. The hub stores only the end-to-end encrypted blob; the
// extension encrypts it with a key derived from the unlock passphrase, the
// same scrypt + AES-GCM envelope as backups. Writes are versioned
// compare-and-swap: on a conflict the extension pulls, merges by credential
// id and retries, so two devices never overwrite each other.
'use strict';
var PKSYNC = (function () {
  const PK = typeof module !== 'undefined' ? require('./lib.js') : self.PK;
  const AUTHN = typeof module !== 'undefined' ? require('./authn.js') : self.AUTHN;
  const { Authenticator, merge } = AUTHN;
  const RETRIES = 5;

  // transport answers the daemon's vault calls:
  //   {action: "get"} -> {version, vault} (vault "" when the hub has none)
  //   {action: "put", version, vault} -> {version}
  // It throws {code: "version_conflict"} when the version was stale.

  // sync merges the local credentials with the hub's and pushes the result.
  // It returns the new vault version, and sets store.creds to the merged set.
  // When info is given, info.computers is set to the hub's list of computers
  // that have the vault (id, name, synced_at, this): metadata only.
  async function sync(store, passphrase, transport, retries, info) {
    const n = retries == null ? RETRIES : retries;
    for (let i = 0; ; i++) {
      const remote = await transport({ action: 'get' });
      const remoteCreds = remote.vault ? await Authenticator.decrypt(remote.vault, passphrase) : {};
      const merged = merge(store.creds || {}, remoteCreds);
      store.creds = merged;
      const blob = await new Authenticator({ creds: merged, audit: [] }).backup(passphrase);
      try {
        const out = await transport({ action: 'put', version: remote.version, vault: blob });
        if (info) { info.computers = Array.isArray(out.computers) ? out.computers : []; }
        return out.version;
      } catch (err) {
        if (!err || err.code !== 'version_conflict' || i >= n - 1) {
          throw err;
        }
        // Another device wrote first: pull, merge and retry.
      }
    }
  }

  return { sync, RETRIES };
})();
if (typeof module !== 'undefined') module.exports = PKSYNC;

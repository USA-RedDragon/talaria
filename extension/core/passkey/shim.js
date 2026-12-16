// MAIN world, untrusted: only relays. The page can see and tamper with this
// script, so it holds no keys and makes no decisions. When the daemon did
// not allow the ceremony it declines and Firefox's own WebAuthn runs.
(() => {
  const creds = navigator.credentials;
  const nativeCreate = creds.create.bind(creds), nativeGet = creds.get.bind(creds);
  const pending = new Map();
  let seq = 0;
  window.__talariaPaths = [];
  const b64u = (buf) => {
    const b = new Uint8Array(ArrayBuffer.isView(buf) ? buf.buffer.slice(buf.byteOffset, buf.byteOffset + buf.byteLength) : buf);
    let s = ''; for (const c of b) s += String.fromCharCode(c);
    return btoa(s).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
  };
  const ab = (s) => {
    s = s.replace(/-/g, '+').replace(/_/g, '/'); while (s.length % 4) s += '=';
    const bin = atob(s), out = new Uint8Array(bin.length);
    for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
    return out.buffer;
  };
  window.addEventListener('message', (e) => {
    if (e.source !== window || typeof e.data !== 'string' || !e.data.startsWith('talaria-passkey-reply:')) return;
    const msg = JSON.parse(e.data.slice('talaria-passkey-reply:'.length));
    const done = pending.get(msg.id);
    if (done) { pending.delete(msg.id); done(msg); }
  });
  const ask = (op, opts) => new Promise((res) => {
    const id = ++seq; pending.set(id, res);
    window.postMessage('talaria-passkey:' + JSON.stringify({ id, op, opts }), window.location.origin);
  });
  const ids = (list) => (list || []).map((c) => b64u(c.id));
  const toCred = (r) => {
    const resp = { clientDataJSON: ab(r.response.clientDataJSON) };
    for (const k of ['attestationObject', 'authenticatorData', 'signature']) if (r.response[k]) resp[k] = ab(r.response[k]);
    if (r.response.userHandle) resp.userHandle = ab(r.response.userHandle);
    resp.getTransports = () => r.response.transports || [];
    return { id: r.id, rawId: ab(r.rawId), type: r.type, response: resp, authenticatorAttachment: r.authenticatorAttachment,
      getClientExtensionResults: () => ({}), toJSON: () => r };
  };
  creds.create = async (options) => {
    const pk = options && options.publicKey;
    if (!pk) return nativeCreate(options);
    const r = await ask('create', { rpId: pk.rp && pk.rp.id, rpName: pk.rp && pk.rp.name,
      challenge: b64u(pk.challenge),
      user: { id: b64u(pk.user.id), name: pk.user.name, displayName: pk.user.displayName },
      excludeCredentials: ids(pk.excludeCredentials) });
    if (r.decline) { window.__talariaPaths.push('native-create'); return nativeCreate(options); }
    if (r.error) throw new DOMException(r.error, 'NotAllowedError');
    window.__talariaPaths.push('talaria-create');
    return toCred(r.result);
  };
  creds.get = async (options) => {
    const pk = options && options.publicKey;
    if (!pk) return nativeGet(options);
    const r = await ask('get', { rpId: pk.rpId, challenge: b64u(pk.challenge), allowCredentials: ids(pk.allowCredentials),
      userVerification: pk.userVerification });
    if (r.decline) { window.__talariaPaths.push('native-get'); return nativeGet(options); }
    if (r.error) throw new DOMException(r.error, 'NotAllowedError');
    window.__talariaPaths.push('talaria-get');
    return toCred(r.result);
  };
})();

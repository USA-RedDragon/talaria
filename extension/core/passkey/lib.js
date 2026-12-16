// Throwaway spike library: base64url, minimal CBOR encoder, ECDSA P1363->DER, scrypt.
// Shared by the background (bg.js) and the test harness in node.
'use strict';
var PK = (function () {
  const te = new TextEncoder();

  function b64u(buf) {
    const b = buf instanceof Uint8Array ? buf : new Uint8Array(buf);
    let s = '';
    for (let i = 0; i < b.length; i++) s += String.fromCharCode(b[i]);
    return btoa(s).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
  }
  function unb64u(s) {
    s = s.replace(/-/g, '+').replace(/_/g, '/');
    while (s.length % 4) s += '=';
    const bin = atob(s);
    const out = new Uint8Array(bin.length);
    for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
    return out;
  }
  function concat(...parts) {
    const n = parts.reduce((a, p) => a + p.length, 0);
    const out = new Uint8Array(n);
    let o = 0;
    for (const p of parts) { out.set(p, o); o += p.length; }
    return out;
  }

  // ---- minimal CBOR (canonical enough for fmt none + COSE EC2 key) ----
  function cborHead(major, n) {
    if (n < 24) return Uint8Array.of((major << 5) | n);
    if (n < 0x100) return Uint8Array.of((major << 5) | 24, n);
    if (n < 0x10000) return Uint8Array.of((major << 5) | 25, n >> 8, n & 0xff);
    return Uint8Array.of((major << 5) | 26, (n >>> 24) & 0xff, (n >>> 16) & 0xff, (n >>> 8) & 0xff, n & 0xff);
  }
  function cbor(v) {
    if (typeof v === 'number') {
      if (!Number.isInteger(v)) throw new Error('cbor: ints only');
      return v >= 0 ? cborHead(0, v) : cborHead(1, -1 - v);
    }
    if (typeof v === 'string') { const b = te.encode(v); return concat(cborHead(3, b.length), b); }
    if (v instanceof Uint8Array) return concat(cborHead(2, v.length), v);
    if (v instanceof Map) {
      const parts = [cborHead(5, v.size)];
      for (const [k, x] of v) parts.push(cbor(k), cbor(x));
      return concat(...parts);
    }
    throw new Error('cbor: unsupported ' + typeof v);
  }

  // WebCrypto ECDSA gives r||s (64 bytes); WebAuthn wants ASN.1 DER.
  function p1363ToDer(sig) {
    const s = new Uint8Array(sig);
    const int = (b) => {
      let i = 0;
      while (i < b.length - 1 && b[i] === 0) i++;
      b = b.slice(i);
      if (b[0] & 0x80) b = concat(Uint8Array.of(0), b);
      return concat(Uint8Array.of(0x02, b.length), b);
    };
    const r = int(s.slice(0, 32)), t = int(s.slice(32));
    return concat(Uint8Array.of(0x30, r.length + t.length), r, t);
  }

  // ---- scrypt (RFC 7914) over HMAC-SHA256 ----
  // Firefox caps crypto.subtle.deriveBits for PBKDF2 (a 1024-byte ask fails),
  // so PBKDF2 itself is computed here with WebCrypto's HMAC-SHA256, which has
  // no such cap. Verified against node:crypto in lib_test.js.
  async function hmacKey(key) {
    return crypto.subtle.importKey('raw', key, { name: 'HMAC', hash: 'SHA-256' }, false, ['sign']);
  }
  async function pbkdf2(pw, salt, len) {
    const k = await hmacKey(pw);
    const out = new Uint8Array(len);
    const block = new Uint8Array(salt.length + 4);
    block.set(salt);
    for (let i = 1, off = 0; off < len; i++, off += 32) {
      block[salt.length] = (i >>> 24) & 0xff;
      block[salt.length + 1] = (i >>> 16) & 0xff;
      block[salt.length + 2] = (i >>> 8) & 0xff;
      block[salt.length + 3] = i & 0xff;
      // PBKDF2 with c=1 (RFC 7914 scrypt): T_1 = U_1 = HMAC(pw, salt || INT(i)).
      const t = new Uint8Array(await crypto.subtle.sign('HMAC', k, block));
      out.set(t.subarray(0, Math.min(32, len - off)), off);
    }
    return out;
  }
  function salsa(B) { // B: Uint32Array(16), in place salsa20/8
    const x = B.slice();
    const R = (a, b) => (a << b) | (a >>> (32 - b));
    for (let i = 0; i < 8; i += 2) {
      x[4] ^= R(x[0] + x[12], 7); x[8] ^= R(x[4] + x[0], 9); x[12] ^= R(x[8] + x[4], 13); x[0] ^= R(x[12] + x[8], 18);
      x[9] ^= R(x[5] + x[1], 7); x[13] ^= R(x[9] + x[5], 9); x[1] ^= R(x[13] + x[9], 13); x[5] ^= R(x[1] + x[13], 18);
      x[14] ^= R(x[10] + x[6], 7); x[2] ^= R(x[14] + x[10], 9); x[6] ^= R(x[2] + x[14], 13); x[10] ^= R(x[6] + x[2], 18);
      x[3] ^= R(x[15] + x[11], 7); x[7] ^= R(x[3] + x[15], 9); x[11] ^= R(x[7] + x[3], 13); x[15] ^= R(x[11] + x[7], 18);
      x[1] ^= R(x[0] + x[3], 7); x[2] ^= R(x[1] + x[0], 9); x[3] ^= R(x[2] + x[1], 13); x[0] ^= R(x[3] + x[2], 18);
      x[6] ^= R(x[5] + x[4], 7); x[7] ^= R(x[6] + x[5], 9); x[4] ^= R(x[7] + x[6], 13); x[5] ^= R(x[4] + x[7], 18);
      x[11] ^= R(x[10] + x[9], 7); x[8] ^= R(x[11] + x[10], 9); x[9] ^= R(x[8] + x[11], 13); x[10] ^= R(x[9] + x[8], 18);
      x[12] ^= R(x[15] + x[14], 7); x[13] ^= R(x[12] + x[15], 9); x[14] ^= R(x[13] + x[12], 13); x[15] ^= R(x[14] + x[13], 18);
    }
    for (let i = 0; i < 16; i++) B[i] = (B[i] + x[i]) | 0;
  }
  function blockMix(B, Y, r) { // B,Y: Uint32Array(32r)
    const X = B.slice((2 * r - 1) * 16, 2 * r * 16);
    for (let i = 0; i < 2 * r; i++) {
      for (let j = 0; j < 16; j++) X[j] ^= B[i * 16 + j];
      salsa(X);
      const off = ((i & 1) ? r + (i >> 1) : (i >> 1)) * 16;
      Y.set(X, off);
    }
    B.set(Y);
  }
  async function scrypt(pw, salt, N, r, p, dkLen) {
    if (typeof pw === 'string') pw = te.encode(pw);
    const B8 = await pbkdf2(pw, salt, p * 128 * r);
    const B = new Uint32Array(B8.buffer.slice(0)); // little-endian host assumed (x86/arm)
    const w = 32 * r;
    const V = new Uint32Array(w * N), Y = new Uint32Array(w);
    for (let k = 0; k < p; k++) {
      const X = B.subarray(k * w, (k + 1) * w);
      for (let i = 0; i < N; i++) { V.set(X, i * w); blockMix(X, Y, r); }
      for (let i = 0; i < N; i++) {
        const j = X[(2 * r - 1) * 16] & (N - 1);
        for (let t = 0; t < w; t++) X[t] ^= V[j * w + t];
        blockMix(X, Y, r);
      }
    }
    return pbkdf2(pw, new Uint8Array(B.buffer), dkLen);
  }

  return { b64u, unb64u, concat, cbor, p1363ToDer, scrypt, te };
})();
if (typeof module !== 'undefined') module.exports = PK;

'use strict';
// Nilai "auth" akun FarGrip dari email + password, sama dengan acctSecrets di acctkey.go. Password akun tidak pernah
// dikirim ke hub: yang dikirim PBKDF2-SHA256(password, "bebasdesk-auth-v1|" + email, 200.000 putaran). Dipakai halaman
// admin hub (admin.js) dan situs hub di browser (webhub.js). WebCrypto bila ada (HTTPS / localhost); hub lewat http biasa tidak punya crypto.subtle, jadi ada
// cadangan JS murni. Uji: node tests/acctauth.test.js (vektor yang sama dengan acctkey_test.go).
((root) => {
  const AUTH_ITER = 200000;
  const K = new Uint32Array([
    0x428a2f98, 0x71374491, 0xb5c0fbcf, 0xe9b5dba5, 0x3956c25b, 0x59f111f1, 0x923f82a4, 0xab1c5ed5, 0xd807aa98, 0x12835b01,
    0x243185be, 0x550c7dc3, 0x72be5d74, 0x80deb1fe, 0x9bdc06a7, 0xc19bf174, 0xe49b69c1, 0xefbe4786, 0x0fc19dc6, 0x240ca1cc,
    0x2de92c6f, 0x4a7484aa, 0x5cb0a9dc, 0x76f988da, 0x983e5152, 0xa831c66d, 0xb00327c8, 0xbf597fc7, 0xc6e00bf3, 0xd5a79147,
    0x06ca6351, 0x14292967, 0x27b70a85, 0x2e1b2138, 0x4d2c6dfc, 0x53380d13, 0x650a7354, 0x766a0abb, 0x81c2c92e, 0x92722c85,
    0xa2bfe8a1, 0xa81a664b, 0xc24b8b70, 0xc76c51a3, 0xd192e819, 0xd6990624, 0xf40e3585, 0x106aa070, 0x19a4c116, 0x1e376c08,
    0x2748774c, 0x34b0bcb5, 0x391c0cb3, 0x4ed8aa4a, 0x5b9cca4f, 0x682e6ff3, 0x748f82ee, 0x78a5636f, 0x84c87814, 0x8cc70208,
    0x90befffa, 0xa4506ceb, 0xbef9a3f7, 0xc67178f2]);
  const IV = [0x6a09e667, 0xbb67ae85, 0x3c6ef372, 0xa54ff53a, 0x510e527f, 0x9b05688c, 0x1f83d9ab, 0x5be0cd19];
  const W = new Int32Array(64);
  // compress: satu blok 64 byte (16 kata big-endian di w[0..15]) ke state h (8 kata)
  function compress(h, w) {
    for (let i = 0; i < 16; i++) W[i] = w[i];
    for (let i = 16; i < 64; i++) {
      const a = W[i - 15], b = W[i - 2];
      W[i] = (((a >>> 7) | (a << 25)) ^ ((a >>> 18) | (a << 14)) ^ (a >>> 3)) + W[i - 7] +
        (((b >>> 17) | (b << 15)) ^ ((b >>> 19) | (b << 13)) ^ (b >>> 10)) + W[i - 16] | 0;
    }
    let a = h[0], b = h[1], c = h[2], d = h[3], e = h[4], f = h[5], g = h[6], k = h[7];
    for (let i = 0; i < 64; i++) {
      const t1 = k + (((e >>> 6) | (e << 26)) ^ ((e >>> 11) | (e << 21)) ^ ((e >>> 25) | (e << 7))) + ((e & f) ^ (~e & g)) + K[i] + W[i] | 0;
      const t2 = (((a >>> 2) | (a << 30)) ^ ((a >>> 13) | (a << 19)) ^ ((a >>> 22) | (a << 10))) + ((a & b) ^ (a & c) ^ (b & c)) | 0;
      k = g; g = f; f = e; e = d + t1 | 0; d = c; c = b; b = a; a = t1 + t2 | 0;
    }
    h[0] = h[0] + a | 0; h[1] = h[1] + b | 0; h[2] = h[2] + c | 0; h[3] = h[3] + d | 0;
    h[4] = h[4] + e | 0; h[5] = h[5] + f | 0; h[6] = h[6] + g | 0; h[7] = h[7] + k | 0;
  }
  // sha256From: hash pesan msg yang didahului prefixLen byte yang sudah diproses ke state h (untuk HMAC)
  function sha256From(h0, msg, prefixLen) {
    const h = Int32Array.from(h0);
    const total = msg.length + 9;
    const buf = new Uint8Array(Math.ceil(total / 64) * 64);
    buf.set(msg);
    buf[msg.length] = 0x80;
    const bits = (prefixLen + msg.length) * 8;
    const dv = new DataView(buf.buffer);
    dv.setUint32(buf.length - 8, Math.floor(bits / 0x100000000));
    dv.setUint32(buf.length - 4, bits >>> 0);
    const w = new Int32Array(16);
    for (let o = 0; o < buf.length; o += 64) {
      for (let i = 0; i < 16; i++) w[i] = dv.getInt32(o + i * 4);
      compress(h, w);
    }
    return h;
  }
  function pbkdf2JS(pw, salt, iter) {
    let key = pw;
    if (key.length > 64) {
      const hk = sha256From(IV, key, 0);
      key = new Uint8Array(32);
      const kv = new DataView(key.buffer);
      for (let i = 0; i < 8; i++) kv.setInt32(i * 4, hk[i]);
    }
    const pad = (x) => {
      const w = new Int32Array(16), b = new Uint8Array(64);
      for (let i = 0; i < 64; i++) b[i] = (key[i] || 0) ^ x;
      const dv = new DataView(b.buffer);
      for (let i = 0; i < 16; i++) w[i] = dv.getInt32(i * 4);
      const h = Int32Array.from(IV);
      compress(h, w);
      return h;
    };
    const ist = pad(0x36), ost = pad(0x5c);
    // U1 = HMAC(pw, salt || 00000001)
    const s1 = new Uint8Array(salt.length + 4);
    s1.set(salt);
    s1[salt.length + 3] = 1;
    const inner = sha256From(ist, s1, 64);
    // blok tetap untuk pesan 32 byte setelah kunci (64 byte): panjang (64 + 32) * 8 = 768 bit
    const blk = new Int32Array(16);
    blk[8] = 0x80000000 | 0;
    blk[15] = 768;
    const u = new Int32Array(8), t = new Int32Array(8), hs = new Int32Array(8);
    const hmac32 = (msg8) => { // HMAC dari pesan 32 byte (8 kata) → u
      for (let i = 0; i < 8; i++) blk[i] = msg8[i];
      hs.set(ist); compress(hs, blk);
      for (let i = 0; i < 8; i++) blk[i] = hs[i];
      u.set(ost); compress(u, blk);
    };
    for (let i = 0; i < 8; i++) blk[i] = inner[i];
    u.set(ost); compress(u, blk);
    t.set(u);
    for (let n = 1; n < iter; n++) {
      hmac32(u);
      for (let i = 0; i < 8; i++) t[i] ^= u[i];
    }
    const out = new Uint8Array(32), ov = new DataView(out.buffer);
    for (let i = 0; i < 8; i++) ov.setInt32(i * 4, t[i]);
    return out;
  }
  const toHex = (b) => [...b].map((x) => x.toString(16).padStart(2, '0')).join('');
  async function derive(label, email, pw, iter, forceJS) {
    email = email.trim().toLowerCase();
    const enc = new TextEncoder(), p = enc.encode(pw), s = enc.encode(label + '|' + email);
    const subtle = !forceJS && globalThis.crypto && globalThis.crypto.subtle;
    if (subtle) {
      try {
        const key = await subtle.importKey('raw', p, 'PBKDF2', false, ['deriveBits']);
        return toHex(new Uint8Array(await subtle.deriveBits({ name: 'PBKDF2', hash: 'SHA-256', salt: s, iterations: iter }, key, 256)));
      } catch { /* jatuh ke JS */ }
    }
    return toHex(pbkdf2JS(p, s, iter));
  }

  const auth = (email, pw, iter = AUTH_ITER, forceJS = false) => derive('bebasdesk-auth-v1', email, pw, iter, forceJS);
  // kunci perangkat akun (devKey di acctkey.go): dipakai situs hub (webhub.js), tidak pernah dikirim ke hub
  const device = (email, pw, iter = AUTH_ITER, forceJS = false) => derive('bebasdesk-device-v1', email, pw, iter, forceJS);

  const api = { auth, device, AUTH_ITER, _pbkdf2JS: pbkdf2JS };
  root.BDAcctAuth = api;
  if (typeof module === 'object' && module.exports) module.exports = api;
})(typeof window !== 'undefined' ? window : globalThis);

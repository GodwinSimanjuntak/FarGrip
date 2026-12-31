// Verifikasi sambungan v2 di sisi pengendali: SPAKE2 (RFC 9382) di P-256 + HMAC fingerprint DTLS.
// Pasangan Go-nya ada di pake.go; testdata/pake_vectors.json memastikan keduanya menghitung hal yang sama.
//
// Ditulis tanpa crypto.subtle karena halaman ini juga dibuka lewat http://<IP-LAN>:8780, yang bagi
// browser bukan "secure context" (crypto.subtle tidak ada di sana). crypto.getRandomValues tetap ada.
(function (root) {
  'use strict';

  // ---------------- SHA-256 / HMAC / HKDF ----------------
  const K256 = new Uint32Array([
    0x428a2f98, 0x71374491, 0xb5c0fbcf, 0xe9b5dba5, 0x3956c25b, 0x59f111f1, 0x923f82a4, 0xab1c5ed5,
    0xd807aa98, 0x12835b01, 0x243185be, 0x550c7dc3, 0x72be5d74, 0x80deb1fe, 0x9bdc06a7, 0xc19bf174,
    0xe49b69c1, 0xefbe4786, 0x0fc19dc6, 0x240ca1cc, 0x2de92c6f, 0x4a7484aa, 0x5cb0a9dc, 0x76f988da,
    0x983e5152, 0xa831c66d, 0xb00327c8, 0xbf597fc7, 0xc6e00bf3, 0xd5a79147, 0x06ca6351, 0x14292967,
    0x27b70a85, 0x2e1b2138, 0x4d2c6dfc, 0x53380d13, 0x650a7354, 0x766a0abb, 0x81c2c92e, 0x92722c85,
    0xa2bfe8a1, 0xa81a664b, 0xc24b8b70, 0xc76c51a3, 0xd192e819, 0xd6990624, 0xf40e3585, 0x106aa070,
    0x19a4c116, 0x1e376c08, 0x2748774c, 0x34b0bcb5, 0x391c0cb3, 0x4ed8aa4a, 0x5b9cca4f, 0x682e6ff3,
    0x748f82ee, 0x78a5636f, 0x84c87814, 0x8cc70208, 0x90befffa, 0xa4506ceb, 0xbef9a3f7, 0xc67178f2,
  ]);
  const rotr = (x, n) => (x >>> n) | (x << (32 - n));

  function sha256(msg) {
    const len = msg.length;
    const nb = ((len + 9 + 63) >> 6) << 6;
    const m = new Uint8Array(nb);
    m.set(msg);
    m[len] = 0x80;
    const dv = new DataView(m.buffer);
    dv.setUint32(nb - 8, Math.floor(len / 0x20000000)); // panjang dalam bit, 64-bit big-endian
    dv.setUint32(nb - 4, (len << 3) >>> 0);
    const H = new Uint32Array([0x6a09e667, 0xbb67ae85, 0x3c6ef372, 0xa54ff53a, 0x510e527f, 0x9b05688c, 0x1f83d9ab, 0x5be0cd19]);
    const W = new Uint32Array(64);
    for (let off = 0; off < nb; off += 64) {
      for (let i = 0; i < 16; i++) W[i] = dv.getUint32(off + i * 4);
      for (let i = 16; i < 64; i++) {
        const a = W[i - 15], b = W[i - 2];
        W[i] = W[i - 16] + (rotr(a, 7) ^ rotr(a, 18) ^ (a >>> 3)) + W[i - 7] + (rotr(b, 17) ^ rotr(b, 19) ^ (b >>> 10));
      }
      let a = H[0], b = H[1], c = H[2], d = H[3], e = H[4], f = H[5], g = H[6], h = H[7];
      for (let i = 0; i < 64; i++) {
        const t1 = (h + (rotr(e, 6) ^ rotr(e, 11) ^ rotr(e, 25)) + ((e & f) ^ (~e & g)) + K256[i] + W[i]) | 0;
        const t2 = ((rotr(a, 2) ^ rotr(a, 13) ^ rotr(a, 22)) + ((a & b) ^ (a & c) ^ (b & c))) | 0;
        h = g; g = f; f = e; e = (d + t1) | 0; d = c; c = b; b = a; a = (t1 + t2) | 0;
      }
      H[0] += a; H[1] += b; H[2] += c; H[3] += d; H[4] += e; H[5] += f; H[6] += g; H[7] += h;
    }
    const out = new Uint8Array(32);
    const odv = new DataView(out.buffer);
    for (let i = 0; i < 8; i++) odv.setUint32(i * 4, H[i]);
    return out;
  }

  function concat(...parts) {
    let n = 0;
    for (const p of parts) n += p.length;
    const out = new Uint8Array(n);
    let o = 0;
    for (const p of parts) { out.set(p, o); o += p.length; }
    return out;
  }
  const utf8 = (s) => new TextEncoder().encode(s);

  function hmac(key, msg) {
    if (key.length > 64) key = sha256(key);
    const ip = new Uint8Array(64 + msg.length), op = new Uint8Array(96);
    for (let i = 0; i < 64; i++) {
      const k = i < key.length ? key[i] : 0;
      ip[i] = k ^ 0x36; op[i] = k ^ 0x5c;
    }
    ip.set(msg, 64);
    op.set(sha256(ip), 64);
    return sha256(op);
  }

  // HKDF-SHA256 (RFC 5869) dengan salt kosong dan keluaran 32 byte
  const hkdf32 = (ikm, info) => hmac(hmac(new Uint8Array(32), ikm), concat(info, [1]));

  // ---------------- angka & hex ----------------
  function toHex(b) {
    let s = '';
    for (const x of b) s += (x < 16 ? '0' : '') + x.toString(16);
    return s;
  }
  function fromHex(s) {
    if (typeof s !== 'string' || s.length % 2 || !/^[0-9a-fA-F]*$/.test(s)) return null;
    const out = new Uint8Array(s.length / 2);
    for (let i = 0; i < out.length; i++) out[i] = parseInt(s.substr(i * 2, 2), 16);
    return out;
  }
  const toBig = (b) => (b.length ? BigInt('0x' + toHex(b)) : 0n);
  function be32(n) {
    const out = new Uint8Array(32);
    for (let i = 31; i >= 0; i--) { out[i] = Number(n & 0xffn); n >>= 8n; }
    return out;
  }
  function eq(a, b) {
    if (!a || !b || a.length !== b.length) return false;
    let d = 0;
    for (let i = 0; i < a.length; i++) d |= a[i] ^ b[i];
    return d === 0;
  }

  // ---------------- P-256 ----------------
  const P = 0xffffffff00000001000000000000000000000000ffffffffffffffffffffffffn;
  const N = 0xffffffff00000000ffffffffffffffffbce6faada7179e84f3b9cac2fc632551n;
  const B = 0x5ac635d8aa3a93e7b3ebbd55769886bc651d06b0cc53b0f63bce3c3e27d2604bn;
  const G = { x: 0x6b17d1f2e12c4247f8bce6e563a440f277037d812deb33a0f4a13945d898c296n, y: 0x4fe342e2fe1a7f9b8ee7eb4a7c0f9e162bce33576b315ececbb6406837bf51f5n };
  // M dan N dari RFC 9382 (sama dengan pake.go)
  const PM = { x: 0x886e2f97ace46e55ba9dd7242579f2993b64e16ef3dcab95afd497333d8fa12fn, y: 0x5ff355163e43ce224e0b0e65ff02ac8e5c7be09419c785e0ca547d55a12e2d20n };
  const PN = { x: 0xd8bbd6c639c62937b04d997f38c3770719c629d7014d49a24b4f98baa1292b49n, y: 0x07d60aa6bfade45008a636337f5168c64d9bd36034808cd564490b1e656edbe7n };

  const md = (a, m = P) => { const r = a % m; return r < 0n ? r + m : r; };
  function inv(a) { // invers modulo P (Euclid diperluas)
    let t = 0n, nt = 1n, r = P, nr = md(a);
    while (nr) { const q = r / nr; [t, nt] = [nt, t - q * nt]; [r, nr] = [nr, r - q * nr]; }
    return md(t);
  }
  const INF = { X: 0n, Y: 1n, Z: 0n }; // koordinat Jacobian; Z = 0 = titik tak hingga
  const jac = (a) => ({ X: a.x, Y: a.y, Z: 1n });
  function dbl(p) { // a = -3 (dbl-2001-b)
    if (p.Z === 0n || p.Y === 0n) return INF;
    const delta = md(p.Z * p.Z), gamma = md(p.Y * p.Y), beta = md(p.X * gamma);
    const alpha = md(3n * (p.X - delta) * (p.X + delta));
    const X = md(alpha * alpha - 8n * beta);
    const Z = md((p.Y + p.Z) * (p.Y + p.Z) - gamma - delta);
    const Y = md(alpha * (4n * beta - X) - 8n * gamma * gamma);
    return { X, Y, Z };
  }
  function add(p, q) { // add-2007-bl
    if (p.Z === 0n) return q;
    if (q.Z === 0n) return p;
    const z1 = md(p.Z * p.Z), z2 = md(q.Z * q.Z);
    const u1 = md(p.X * z2), u2 = md(q.X * z1);
    const s1 = md(p.Y * q.Z * z2), s2 = md(q.Y * p.Z * z1);
    const h = md(u2 - u1), r = md(2n * (s2 - s1));
    if (h === 0n) return r === 0n ? dbl(p) : INF;
    const i = md(4n * h * h), j = md(h * i), v = md(u1 * i);
    const X = md(r * r - j - 2n * v);
    const Y = md(r * (v - X) - 2n * s1 * j);
    const Z = md(((p.Z + q.Z) * (p.Z + q.Z) - z1 - z2) * h);
    return { X, Y, Z };
  }
  function affine(p) {
    if (p.Z === 0n) return null;
    const zi = inv(p.Z), zi2 = md(zi * zi);
    return { x: md(p.X * zi2), y: md(p.Y * zi2 * zi) };
  }
  function mul(a, k) {
    let r = INF, q = jac(a);
    for (k = md(k, N); k > 0n; k >>= 1n) {
      if (k & 1n) r = add(r, q);
      q = dbl(q);
    }
    return r;
  }
  const encPt = (a) => concat([4], be32(a.x), be32(a.y));
  function decPt(b) { // hanya SEC1 tak terkompresi; titik di luar kurva ditolak
    if (!b || b.length !== 65 || b[0] !== 4) return null;
    const x = toBig(b.subarray(1, 33)), y = toBig(b.subarray(33));
    if (x >= P || y >= P || md(y * y) !== md(x * x * x - 3n * x + B)) return null;
    return { x, y };
  }

  // ---------------- SPAKE2 ----------------
  const CLIENT_ID = utf8('bebasdesk-client');

  function pakeW(mode, hostID, secret) {
    const inp = mode + '\n' + hostID + '\n' + secret;
    const w = md(toBig(concat(sha256(utf8('bebasdesk-pake-w0\n' + inp)), sha256(utf8('bebasdesk-pake-w1\n' + inp)))), N);
    return w === 0n ? 1n : w;
  }
  const aad = (mode, action, name) => 'bebasdesk-v2\n' + mode + '\n' + action + '\n' + name;
  function randScalar() {
    const b = new Uint8Array(48);
    root.crypto.getRandomValues(b);
    return md(toBig(b), N - 1n) + 1n;
  }
  function le64(n) {
    const b = new Uint8Array(8);
    new DataView(b.buffer).setUint32(0, n, true);
    return b;
  }

  // client({w, hostID, mode, action, name}) -> {pake: pA hex, finish(pB, cB) -> {conf, key, proved(pub, idp)} | null}
  // proved: yang menjawab memegang kunci identitas pub, jadi memang PC itu dan bukan PC lain di akunnya (pakeid.go).
  // w = skalar hex 32 byte (mode akun: dari aplikasi) atau null bila password diberikan di o.password.
  function client(o) {
    const w = o.w ? toBig(fromHex(o.w) || new Uint8Array(0)) : pakeW(o.mode, o.hostID, o.password || '');
    if (w <= 0n || w >= N) throw new Error('w tidak valid');
    const x = o.x || randScalar();
    const pA = encPt(affine(add(mul(G, x), mul(PM, w))));
    return {
      pake: toHex(pA),
      finish(pBhex, cBhex) {
        const pB = fromHex(pBhex), q = decPt(pB);
        if (!q) return null;
        const wn = affine(mul(PN, w));
        const t = affine(add(jac(q), { X: wn.x, Y: md(-wn.y), Z: 1n }));
        if (!t) return null;
        const k = affine(mul(t, x));
        if (!k) return null;
        const host = utf8(o.hostID);
        const kb = encPt(k), wb = be32(w);
        const tt = concat(le64(CLIENT_ID.length), CLIENT_ID, le64(host.length), host,
          le64(pA.length), pA, le64(pB.length), pB, le64(kb.length), kb, le64(wb.length), wb);
        const h = sha256(tt), kc = hkdf32(h.subarray(16), utf8('ConfirmationKeys' + aad(o.mode, o.action || '', o.name || '')));
        if (!eq(hmac(kc.subarray(16), tt), fromHex(cBhex))) return null; // password salah atau balasan dipalsukan
        return { conf: toHex(hmac(kc.subarray(0, 16), tt)), key: h.slice(0, 16), proved: (pub, idp) => idProved(x, tt, pub, idp) };
      },
    };
  }

  function idProved(x, tt, pub, idp) {
    const s = decPt(fromHex(pub)), z = s && affine(mul(s, x));
    return !!z && eq(hmac(sha256(concat(utf8('bebasdesk-id-v1\n'), encPt(z))), tt), fromHex(idp));
  }

  // fingerprint DTLS dari SDP; '' bila tidak ada atau berbeda-beda antarbaris
  function fingerprint(sdp) {
    let fp = '';
    for (let line of String(sdp || '').split('\n')) {
      line = line.trim();
      if (!line.startsWith('a=fingerprint:')) continue;
      const f = line.slice(14).trim().split(/\s+/);
      if (f.length !== 2 || !f[0]) return '';
      const v = f[0].toLowerCase() + ' ' + f[1].toUpperCase();
      if (fp && fp !== v) return '';
      fp = v;
    }
    return fp;
  }
  function sdpMac(key, role, sdp) {
    const fp = fingerprint(sdp);
    return fp && key && key.length ? toHex(hmac(key, utf8('bebasdesk-sdp-v2\n' + role + '\n' + fp))) : '';
  }
  function sdpMacOK(key, role, sdp, mac) {
    const want = sdpMac(key, role, sdp);
    return !!want && eq(utf8(want), utf8(String(mac || '').toLowerCase()));
  }

  // bukti pengontrol yang menyambung ulang: kunci sesi lama atas konfirmasi verifikasi yang baru (backMAC di pake.go)
  const backMac = (key, conf) => toHex(hmac(key, utf8('bebasdesk-kembali-v1\n' + conf)));

  // unseal membuka jawaban yang disegel dengan kunci sesi pembuktian (Sealer di wakekey.go): AES-GCM, nonce 12 byte di depannya. Gagal =
  // bukan dari PC itu, diubah di jalan, atau halaman http biasa yang tidak punya crypto.subtle.
  async function unseal(key, label, text) {
    const raw = Uint8Array.from(atob(text), (c) => c.charCodeAt(0)), sub = root.crypto.subtle;
    const k = await sub.importKey('raw', hkdf32(key, utf8(label)), 'AES-GCM', false, ['decrypt']);
    return new Uint8Array(await sub.decrypt({ name: 'AES-GCM', iv: raw.subarray(0, 12) }, k, raw.subarray(12)));
  }

  const api = {
    client, backMac, sdpMac, sdpMacOK, fingerprint, unseal,
    w: (mode, hostID, secret) => toHex(be32(pakeW(mode, hostID, secret))),
    _t: { sha256, hmac, hkdf32, toHex, fromHex },
  };
  root.BDPake = api;
  if (typeof module === 'object' && module.exports) module.exports = api;
})(typeof window !== 'undefined' ? window : globalThis);

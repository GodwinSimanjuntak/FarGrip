// Uji web/pake.js: vektor bersama dengan pake.go (testdata/pake_vectors.json) dan pembanding node:crypto.
// Jalankan: node tests/pake.test.js
'use strict';
const assert = require('node:assert');
const nodeCrypto = require('node:crypto');
const fs = require('node:fs');
const path = require('node:path');
const P = require('../web/pake.js');

let ok = 0;
function test(name, f) {
  try { f(); ok++; console.log('ok   ' + name); } catch (e) { console.log('GAGAL ' + name + '\n  ' + (e && e.stack || e)); process.exitCode = 1; }
}

test('SHA-256 sama dengan node:crypto untuk panjang 0..300', () => {
  for (let n = 0; n <= 300; n++) {
    const b = nodeCrypto.randomBytes(n);
    assert.strictEqual(P._t.toHex(P._t.sha256(b)), nodeCrypto.createHash('sha256').update(b).digest('hex'), 'panjang ' + n);
  }
  assert.strictEqual(P._t.toHex(P._t.sha256(new TextEncoder().encode('abc'))), 'ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad');
});

test('HMAC-SHA256 sama dengan node:crypto (kunci pendek dan > 64 byte)', () => {
  for (const kl of [0, 16, 32, 64, 65, 100]) {
    const k = nodeCrypto.randomBytes(kl), m = nodeCrypto.randomBytes(77);
    assert.strictEqual(P._t.toHex(P._t.hmac(k, m)), nodeCrypto.createHmac('sha256', k).update(m).digest('hex'));
  }
});

test('HKDF sama dengan node:crypto', () => {
  const ikm = nodeCrypto.randomBytes(16), info = Buffer.from('ConfirmationKeys apa saja');
  const want = Buffer.from(nodeCrypto.hkdfSync('sha256', ikm, Buffer.alloc(0), info, 32)).toString('hex');
  assert.strictEqual(P._t.toHex(P._t.hkdf32(ikm, info)), want);
});

const vectors = JSON.parse(fs.readFileSync(path.join(__dirname, '..', 'testdata', 'pake_vectors.json'), 'utf8'));
for (const v of vectors) {
  test('vektor Go: ' + v.Mode + ' ' + v.HostID + ' ' + (v.Action || 'sesi'), () => {
    assert.strictEqual(P.w(v.Mode, v.HostID, v.Secret), v.W, 'w');
    const o = { hostID: v.HostID, mode: v.Mode, action: v.Action, name: v.Name, x: BigInt('0x' + v.X) };
    // mode akun: w datang dari aplikasi (hex); mode password: dihitung dari password di halaman
    const c = P.client(v.Mode === 'acct' ? { ...o, w: v.W } : { ...o, password: v.Secret });
    assert.strictEqual(c.pake, v.PA, 'pA');
    const r = c.finish(v.PB, v.CB);
    assert.ok(r, 'konfirmasi host ditolak');
    assert.strictEqual(r.conf, v.CA, 'cA');
    assert.strictEqual(P._t.toHex(r.key), v.Ke, 'Ke');
    assert.strictEqual(P.sdpMac(r.key, 'offer', v.Offer), v.OfferMAC, 'MAC offer');
    assert.ok(P.sdpMacOK(r.key, 'offer', v.Offer, v.OfferMAC.toUpperCase()));
    assert.ok(!P.sdpMacOK(r.key, 'answer', v.Offer, v.OfferMAC), 'MAC offer diterima sebagai answer');
    assert.strictEqual(P.backMac(r.key, v.CA), v.BackMAC, 'bukti menyambung ulang');
    assert.ok(r.proved(v.Pub, v.Idp), 'bukti identitas host ditolak');
    const other = vectors.find((x) => x !== v);
    assert.ok(!r.proved(other.Pub, v.Idp) && !r.proved(v.Pub, other.Idp), 'bukti identitas PC lain diterima');
    for (const bad of [undefined, '', 'zz', '04']) assert.ok(!r.proved(v.Pub, bad) && !r.proved(bad, v.Idp), 'bukti identitas rusak diterima');
    // balasan yang diubah sedikit saja harus ditolak
    const flip = (h) => (h.slice(0, -1) + (h.endsWith('0') ? '1' : '0'));
    assert.strictEqual(c.finish(v.PB, flip(v.CB)), null, 'cB palsu diterima');
    assert.strictEqual(c.finish(flip(v.PB), v.CB), null, 'pB palsu diterima');
    assert.strictEqual(c.finish('04', v.CB), null);
    assert.strictEqual(c.finish('zz', v.CB), null);
  });
}

test('password salah: konfirmasi host ditolak', () => {
  const v = vectors[0];
  const c = P.client({ hostID: v.HostID, mode: 'pw', password: v.Secret + 'x', name: v.Name, x: BigInt('0x' + v.X) });
  assert.notStrictEqual(c.pake, v.PA);
  assert.strictEqual(c.finish(v.PB, v.CB), null);
});

test('fingerprint: baris berbeda / tidak ada = kosong', () => {
  assert.strictEqual(P.fingerprint('a=fingerprint:SHA-256 ab:cd\r\na=fingerprint:sha-256 AB:CD\r\n'), 'sha-256 AB:CD');
  assert.strictEqual(P.fingerprint('a=fingerprint:sha-256 AA\r\na=fingerprint:sha-256 BB\r\n'), '');
  assert.strictEqual(P.fingerprint('v=0\r\n'), '');
  assert.strictEqual(P.sdpMac(new Uint8Array(16), 'offer', 'v=0\r\n'), '');
});

test('kecepatan: satu verifikasi < 400 ms', () => {
  const t = Date.now();
  const v = vectors[1];
  const c = P.client({ hostID: v.HostID, mode: 'pw', password: v.Secret, name: v.Name, action: v.Action });
  c.finish(v.PB, v.CB); // ditolak (x acak), tapi semua perkalian titik tetap dihitung
  const ms = Date.now() - t;
  console.log('     (' + ms + ' ms)');
  assert.ok(ms < 400, ms + ' ms');
});

console.log(process.exitCode ? 'ADA YANG GAGAL' : ok + ' uji lolos');

// Uji web/acctauth.js: nilai "auth" akun sama dengan acctSecrets (acctkey.go), lewat WebCrypto maupun cadangan JS.
// Jalankan: node tests/acctauth.test.js
'use strict';
const assert = require('node:assert');
const nodeCrypto = require('node:crypto');
const A = require('../web/acctauth.js');

let ok = 0;
async function test(name, f) {
  try { await f(); ok++; console.log('ok   ' + name); } catch (e) { console.log('GAGAL ' + name + '\n  ' + (e && e.stack || e)); process.exitCode = 1; }
}

// sama dengan TestAcctAuthVectors di acctkey_test.go (dihitung terpisah dengan hashlib.pbkdf2_hmac Python)
const VECTORS = [
  ['admin@contoh.id', 'rahasia-admin-123', '4cddc0aae30cc36ef923a3fe92b13e7660fa239b5da2a8ec0173c913181756df', 'e997216e1160d9802c5293b22ecb8b3d75f7cfaba48b21d46398df3c8aa3ac0e'],
  ['  Ünï@Contoh.id ', 'pässwörd-ñ', '50214885598876241aa1d56de04c736453f5e3ca4500afe78beb2d3bc6e07a20', 'd9f9fee3df782ddb62a63e4342b3cc95930115ca3f9660c3d2d453535c6719e9'],
];

(async () => {
  await test('vektor bersama dengan Go lewat WebCrypto', async () => {
    assert.ok(globalThis.crypto && globalThis.crypto.subtle, 'node tanpa WebCrypto');
    for (const [email, pw, want, dev] of VECTORS) {
      assert.strictEqual(await A.auth(email, pw), want, email);
      assert.strictEqual(await A.device(email, pw), dev, email);
    }
  });
  await test('vektor bersama dengan Go lewat cadangan JS (hub http tanpa crypto.subtle)', async () => {
    for (const [email, pw, want, dev] of VECTORS) {
      assert.strictEqual(await A.auth(email, pw, A.AUTH_ITER, true), want, email);
      assert.strictEqual(await A.device(email, pw, A.AUTH_ITER, true), dev, email);
    }
  });
  await test('PBKDF2 JS sama dengan node:crypto (password pendek, 64 byte, > 64 byte; garam panjang)', async () => {
    for (const pl of [0, 1, 32, 63, 64, 65, 100, 200]) {
      for (const sl of [0, 5, 55, 56, 64, 119, 120, 300]) {
        const pw = nodeCrypto.randomBytes(pl), salt = nodeCrypto.randomBytes(sl);
        for (const iter of [1, 2, 37]) {
          const want = nodeCrypto.pbkdf2Sync(pw, salt, iter, 32, 'sha256').toString('hex');
          assert.strictEqual(Buffer.from(A._pbkdf2JS(pw, salt, iter)).toString('hex'), want, `pw ${pl} garam ${sl} putaran ${iter}`);
        }
      }
    }
  });
  await test('cadangan JS cukup cepat untuk 200.000 putaran', async () => {
    const t0 = Date.now();
    await A.auth('a@b.c', 'password', A.AUTH_ITER, true);
    const ms = Date.now() - t0;
    console.log('     ' + ms + ' ms');
    assert.ok(ms < 5000, ms + ' ms');
  });
  console.log(ok + ' uji lolos');
})();

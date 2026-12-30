// Client uji ujung-ke-ujung: web/pake.js lewat hub sungguhan ke authGate Go (dipanggil connauth_test.go).
// node tests/e2e-client.js <ws://hub> <id host> <password | w akun (hex)> [pw|acct] [kunci identitas PC itu]
// Keluar 0 = tersambung dan kedua MAC fingerprint cocok; selain itu alasan gagal di stdout.
'use strict';
const P = require('../web/pake.js');
const [base, id, secret, mode = 'pw', pub = ''] = process.argv.slice(2);
const ws = new WebSocket(base + '/ws/client');
let pk = null, key = null;
function done(code, msg) { console.log(msg); try { ws.close(); } catch { /* */ } process.exit(code); }
setTimeout(() => done(3, 'timeout'), 10000);
const send = (m) => ws.send(JSON.stringify(m));
ws.onopen = () => {
  const o = { hostID: id, mode, name: 'NODE-UJI' };
  if (mode === 'acct') o.w = secret; else o.password = secret;
  pk = P.client(o);
  send({ t: 'connect', id, v: 2, mode, name: 'NODE-UJI', pake: pk.pake });
};
ws.onmessage = (ev) => {
  const m = JSON.parse(ev.data);
  if (m.t === 'pake') {
    const r = pk.finish(m.pake, m.conf);
    if (!r) { send({ t: 'bye' }); return done(2, mode === 'acct' ? 'acct-bad' : 'bad-password'); }
    if (pub && !r.proved(pub, m.idp)) { send({ t: 'bye' }); return done(2, 'acct-other'); }
    key = r.key;
    send({ t: 'pake-ok', conf: r.conf });
  } else if (m.t === 'offer') {
    if (!P.sdpMacOK(key, 'offer', m.sdp, m.mac)) { send({ t: 'bye' }); return done(4, 'tampered'); }
    const sdp = 'v=0\r\na=fingerprint:sha-256 11:22:33:44:55:66:77:88:99:AA:BB:CC:DD:EE:FF:00:11:22:33:44:55:66:77:88:99:AA:BB:CC:DD:EE:FF:00\r\n';
    send({ t: 'answer', sdp, mac: P.sdpMac(key, 'answer', sdp) });
  } else if (m.t === 'done') done(0, 'ok');
  else if (m.t === 'reject' || m.t === 'error') done(5, m.reason || 'reject');
};
ws.onerror = () => done(6, 'ws-error');

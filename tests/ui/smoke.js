'use strict';
// Tes tampilan aplikasi FarGrip di Chromium headless, tanpa Windows.
// Halaman web/ disajikan oleh server kecil dengan API lokal tiruan (/api/local/...), dan window.chrome.webview
// dipalsukan supaya halaman berjalan dalam "mode aplikasi" (dasbor). Pesan ke aplikasi (postMessage) dicatat.
//
// Jalankan:  node tests/ui/smoke.js            (semua skenario)
//            node tests/ui/smoke.js akun        (hanya skenario yang namanya mengandung "akun")
//            BD_JEDA=100 node tests/ui/smoke.js (tiap jawaban API tiruan terlambat 100 ms; 10-400 = acak per jawaban)
// Skenario menunggu keadaannya, bukan sekian ms: semuanya harus tetap lulus dengan BD_JEDA sampai 400.
// Butuh paket npm "playwright" dengan Chromium terpasang.

const http = require('http');
const fs = require('fs');
const path = require('path');
const goFile = require('../go-file');
const { chromium } = require('playwright');

const WEB = path.join(__dirname, '..', '..', 'web');
const TYPES = { '.html': 'text/html', '.js': 'text/javascript', '.css': 'text/css', '.png': 'image/png', '.svg': 'image/svg+xml' };

// ---------- API lokal tiruan ----------
function baseState() {
  return {
    local: {
      id: '111222333', password: 'pw-pc-ini', urls: ['http://192.168.1.5:8780/#111222333'], encoder: 'h264_nvenc', name: 'PC-INI',
      hub: 'https://hub.contoh.id', port: 8780, ffmpeg: { state: 'ok' }, autostart: false, sessions: 0, allowRemote: true,
      version: '1.0.0', dropZone: false, clipInvite: false, live: [],
    },
    peers: [{ id: '444555666', name: 'PC-KANTOR', addr: '192.168.1.9:8780', via: 'LAN', ago: 100 }],
    acct: { loggedIn: true, email: 'gilang@contoh.id', hasKey: true },
    devices: [],
    guards: [], // HP dan penjaga yang bukan PC (bangun.go)
    settings: {
      hub: 'https://hub.contoh.id', turn: '', restart: false, proxy: '', wakeOnLan: false, wakeRelay: true, autoUpdate: false, dropZone: false,
      clipInvite: false, version: '1.0.0', lockOnDisconnect: false, keepAwake: false, closeQuit: false, allowRemote: true,
      allowAcct: true, allowFiles: true, rotatePassword: false, fileDir: 'C:\\Users\\a\\Downloads\\FarGrip', fileDirCustom: false,
      verify: '',
    },
    // seperti PC yang dipasang lewat installer: layanan terpasang dan jalan (tanpa pemberitahuan layanan di dasbor)
    service: { installed: true, running: true, agent: true },
    log: [], // permintaan POST yang masuk: { url, body }
  };
}

const [JEDA_MIN, JEDA_MAX = JEDA_MIN] = (process.env.BD_JEDA || '0').split('-').map(Number); // ms, lihat kepala berkas
function startServer(state) {
  const srv = http.createServer((req, res) => {
    const u = new URL(req.url, 'http://x');
    // yang terlambat hanya jawabannya, permintaannya langsung diterima dan dicatat. state.jeda = jeda minimal satu skenario
    const jeda = Math.max(state.jeda || 0, JEDA_MIN + Math.random() * (JEDA_MAX - JEDA_MIN));
    if (jeda > 0 && u.pathname.startsWith('/api/')) {
      const end = res.end.bind(res);
      res.end = (...a) => { setTimeout(() => end(...a), jeda); return res; };
    }
    let body = '';
    req.setEncoding('utf8'); // huruf yang terpotong di antara dua potongan
    req.on('data', (c) => { body += c; });
    req.on('end', () => {
      const json = (v, code = 200) => { res.writeHead(code, { 'Content-Type': 'application/json' }); res.end(JSON.stringify(v)); };
      let parsed = null;
      try { parsed = body ? JSON.parse(body) : null; } catch { parsed = body; }
      req.raw = body;
      if (req.method === 'POST') state.log.push({ url: u.pathname, body: parsed });
      // API lokal wajib token aplikasi (header X-BD-Token, atau ?bdt= untuk <img>), seperti LocalOnly di hub.go;
      // permintaan tanpa token dicatat dan membuat skenario gagal (lihat runner)
      if (u.pathname === '/api/local' || u.pathname.startsWith('/api/local/') || u.pathname === '/api/peers') {
        if ((req.headers['x-bd-token'] || u.searchParams.get('bdt')) !== 'tok-uji') {
          (state.tokless = state.tokless || []).push(req.method + ' ' + u.pathname);
          res.writeHead(403); return res.end('forbidden');
        }
      }
      const custom = state.routes && state.routes[u.pathname];
      if (custom) return custom(req, res, parsed, json);
      switch (u.pathname) {
        case '/api/local': return json(state.local);
        case '/api/peers': return json(state.peers);
        case '/api/id': return json({ id: state.local.id, name: state.local.name });
        case '/api/ice': return json([]);
        case '/api/local/settings': return json(state.settings);
        case '/api/local/service': return json(state.service);
        case '/api/local/vault': { // DPAPI tiruan: isi yang "dienkripsi" tidak memuat password-nya
          const items = (parsed && parsed.items) || [];
          const seal = (x) => 'dpapi:' + Buffer.from(x).toString('base64').split('').reverse().join('');
          const open = (x) => (typeof x === 'string' && x.startsWith('dpapi:') ? Buffer.from(x.slice(6).split('').reverse().join(''), 'base64').toString() : null);
          return json({ items: items.map(parsed.action === 'seal' ? seal : open) });
        }
        case '/api/local/account/devices': return json({ devices: state.devices, guards: state.guards }); // guards null = hub versi lama
        case '/api/local/account':
          if (req.method === 'GET') return json(state.acct);
          if (parsed && parsed.action === 'token') return json({ token: 'tok' });
          if (parsed && parsed.action === 'password') return json(state.acct);
          if (parsed && parsed.action === 'delete') { state.acct = { loggedIn: false, email: '' }; return json(state.acct); }
          return json(state.acct);
        case '/api/local/account/wallpaper':
        case '/api/local/wallpaper':
          res.writeHead(404); return res.end();
      }
      if (u.pathname.startsWith('/api/')) return json({});
      const f = path.join(WEB, path.normalize(u.pathname === '/' ? '/index.html' : u.pathname));
      if (!f.startsWith(WEB) || !fs.existsSync(f)) { res.writeHead(404); return res.end(); }
      res.writeHead(200, { 'Content-Type': TYPES[path.extname(f)] || 'application/octet-stream' });
      fs.createReadStream(f).pipe(res);
    });
  });
  return new Promise((ok) => srv.listen(0, '127.0.0.1', () => ok(srv)));
}

// Sistem file tiruan bergaya Windows ("C:\\Users\\a\\x.txt"), dipakai di server tes (API file lokal PC ini) dan di
// halaman (PC remote lewat kanal file). Isi file = teks ASCII.
const FAKEFS_SRC = `class FakeFS {
  constructor(tree) {
    this.dirs = new Set(); this.files = new Map();
    for (const [p, v] of Object.entries(tree)) { if (v === null) this.mkdirAll(p); else { this.mkdirAll(this.parent(p)); this.files.set(p, v); } }
  }
  isRoot(p) { return /^[A-Z]:\\\\$/.test(p); }
  parent(p) { if (this.isRoot(p)) return ''; const i = p.lastIndexOf('\\\\'); const d = p.slice(0, i); return /^[A-Z]:$/.test(d) ? d + '\\\\' : d; }
  name(p) { return p.slice(p.lastIndexOf('\\\\') + 1); }
  join(d, rel) { return d.replace(/\\\\$/, '') + '\\\\' + rel.replace(/\\//g, '\\\\'); }
  mkdirAll(p) { while (p && !this.dirs.has(p)) { this.dirs.add(p); p = this.parent(p); } }
  kids(p) {
    const out = [];
    for (const d of this.dirs) if (d !== p && this.parent(d) === p) out.push({ name: this.name(d), dir: true, mtime: 1765000000000 });
    for (const [f, c] of this.files) if (this.parent(f) === p) out.push({ name: this.name(f), size: c.length, mtime: 1765000000000 });
    return out.sort((a, b) => (a.dir === b.dir ? a.name.toLowerCase() < b.name.toLowerCase() ? -1 : 1 : a.dir ? -1 : 1));
  }
  ls(p) {
    const dl = [...this.dirs].find((d) => /Downloads$/.test(d));
    if (!p) return { path: '', roots: [{ name: 'Dokumen', path: [...this.dirs].find((d) => /Documents$/.test(d)) || [...this.dirs].find((d) => /Dokumen$/.test(d)) || 'C:\\\\', kind: 'place' }, ...(dl ? [{ name: 'Unduhan', path: dl, kind: 'place' }] : []), ...[...this.dirs].filter((d) => this.isRoot(d)).map((d) => ({ name: d.slice(0, 2), path: d, kind: 'drive' }))] };
    if (!this.dirs.has(p)) return { path: p, err: 'Folder / file tidak ditemukan' };
    return { path: p, parent: this.parent(p), entries: this.kids(p) };
  }
  walk(p) {
    if (!this.dirs.has(p) || this.isRoot(p)) return { err: 'pilih folder (bukan drive) untuk dikirim utuh' };
    const files = [], go = (d, rel) => { files.push({ rel, dir: true }); for (const k of this.kids(d)) { if (k.dir) go(this.join(d, k.name), rel + '/' + k.name); else files.push({ rel: rel + '/' + k.name, size: k.size }); } };
    go(p, this.name(p));
    return { files, size: files.reduce((n, f) => n + (f.size || 0), 0), skipped: 0 };
  }
  create(dir, rel) {
    if (!this.dirs.has(dir) || /(^|[\\\\/])\\.\\.([\\\\/]|$)/.test(rel)) return { err: 'nama / path file tidak valid' };
    let p = this.join(dir, rel); this.mkdirAll(this.parent(p));
    const m = /^(.*?)(\\.[^.\\\\]*)?$/.exec(p);
    for (let i = 1; this.files.has(p) || this.dirs.has(p); i++) p = m[1] + ' (' + i + ')' + (m[2] || '');
    this.files.set(p, ''); return { path: p };
  }
  mkdir(dir, rel) { if (!this.dirs.has(dir)) return { err: 'folder tidak ditemukan' }; const p = this.join(dir, rel); this.mkdirAll(p); return { path: p }; }
}`;
const FakeFS = eval('(' + FAKEFS_SRC + ')');

// API file lokal tiruan (fslocal.go) di server tes; hanya untuk token 'tok-uji'
function fakeLocalFS(st, tree) {
  const fs = new FakeFS(tree), w = new Map();
  st.fs = fs; st.fsCalls = [];
  const guard = (fn) => (req, res, body, json) => {
    st.fsCalls.push(req.url);
    if (req.headers['x-bd-token'] !== 'tok-uji') { res.writeHead(403); return res.end('forbidden'); }
    const q = new URL(req.url, 'http://x').searchParams;
    return fn(q, body, json, res);
  };
  st.routes = Object.assign({}, st.routes, {
    '/api/local/fs/ls': guard((q, b, json) => json(fs.ls(q.get('path') || ''))),
    '/api/local/fs/walk': guard((q, b, json) => json(fs.walk(q.get('path')))),
    '/api/local/fs/read': guard((q, b, json, res) => {
      const c = fs.files.get(q.get('path'));
      if (c === undefined) { res.writeHead(404); return res.end('Folder / file tidak ditemukan'); }
      const off = +q.get('off'), len = +q.get('len');
      res.writeHead(200, { 'Content-Type': 'application/octet-stream' }); res.end(c.slice(off, off + len));
    }),
    '/api/local/fs/open': guard((q, b, json) => { const r = fs.create(b.dir, b.rel); if (r.err) return json(r); const id = 'w' + w.size; w.set(id, { path: r.path, size: b.size, got: 0 }); return json({ id, path: r.path }); }),
    '/api/local/fs/chunk': guard((q, b, json) => {
      const x = w.get(q.get('id')); if (!x) return json({ err: 'unduhan tidak ditemukan' });
      const data = typeof b === 'string' ? b : String(b);
      if (x.got + data.length > x.size) { fs.files.delete(x.path); w.delete(q.get('id')); return json({ err: 'isi file melebihi ukurannya' }); }
      fs.files.set(x.path, fs.files.get(x.path) + data); x.got += data.length; return json({ got: x.got });
    }),
    '/api/local/fs/close': guard((q, b, json) => {
      const x = w.get(b.id); w.delete(b.id); if (!x) return json({ err: 'unduhan tidak ditemukan' });
      if (!b.ok || x.got !== x.size) { fs.files.delete(x.path); return json({ removed: true }); }
      return json({ path: x.path });
    }),
    '/api/local/fs/mkdir': guard((q, b, json) => json(fs.mkdir(b.dir, b.rel))),
  });
  return fs;
}

// CSP halaman /admin persis seperti hub (adminCSP di reports.go)
const ADMIN_CSP = (() => {
  const src = goFile('reports.go');
  const m = /const adminCSP = ((?:"[^"]*"\s*\+?\s*)+)/.exec(src);
  return m[1].match(/"[^"]*"/g).map((x) => x.slice(1, -1)).join('');
})();
// pesan akun persis seperti yang dikirim aplikasi (konstanta di acctclient.go)
const acctMsg = (name) => new RegExp('\\b' + name + '\\s*= `([^`]+)`', 'i').exec(goFile('acctclient.go'))[1];
const ADMIN_AUTH = (email, pw) => require('crypto').pbkdf2Sync(pw, 'bebasdesk-auth-v1|' + email, 200000, 32, 'sha256').toString('hex');

// kalimat host SYSTEM untuk kiriman file, persis seperti yang dikirim PC itu (denyRecv di filedest.go)
const RECV_SYSTEM = /system: +"([^"]*belum bisa menerima file[^"]*)"/i.exec(goFile('filedest.go'))[1];

// Hub tiruan untuk halaman admin: akun admin@contoh.id (admin) dan user@contoh.id (bukan admin), laporan, gambar,
// dan ringkasan diagnostik. st.adm mencatat apa yang diterima hub.
function fakeAdminHub(st, jpg) {
  const now = Math.floor(Date.now() / 1000);
  const adm = st.adm = { logins: [], logouts: [], imgAuth: [], posts: [], expire: false, diagDays: [] };
  const users = { 'admin@contoh.id': { auth: ADMIN_AUTH('admin@contoh.id', 'rahasia-admin-123'), tok: 'tok-admin' },
    'user@contoh.id': { auth: ADMIN_AUTH('user@contoh.id', 'password-user'), tok: 'tok-user' } };
  const xss = '<img src=x onerror="window.__xss=1">Tambahkan mode gelap';
  adm.reports = [
    { ref: 'BD-20261218-AAAAAA', at: now - 300, kind: 'bug', head: 'Task Manager tidak bisa diklik', version: '1.5.0', images: 1, hasLog: true },
    { ref: 'BD-20261217-BBBBBB', at: now - 90000, kind: 'saran', head: xss },
    { ref: 'BD-20261210-CCCCCC', at: now - 8 * 86400, kind: 'bug', head: 'Sudah beres', version: '1.4.0', done: true },
  ];
  const details = {
    'BD-20261218-AAAAAA': { text: 'Task Manager tidak bisa diklik\nsaat CPU 100%', contact: 'wa 0812-1111', sys: { versi: '1.5.0', windows: 'Windows 11 23H2 (22631)', asal: 'sesi' }, log: '2026/12/18 08:00:01 host jalan\n2026/12/18 08:00:02 sesi mulai' },
    'BD-20261217-BBBBBB': { text: xss, sys: { versi: '1.5.0' } },
    'BD-20261210-CCCCCC': { text: 'Sudah beres', sys: { versi: '1.4.0' } },
  };
  const who = (req) => {
    if (adm.expire) return 'expired';
    const t = (req.headers.authorization || '').replace(/^Bearer /, '');
    return Object.keys(users).find((e) => users[e].tok === t) || '';
  };
  const guard = (fn) => (req, res, body, json) => {
    const email = who(req);
    if (!email || email === 'expired') return json({ error: 'Sesi berakhir, silakan masuk lagi' }, 401);
    if (email !== 'admin@contoh.id') return json({ error: 'Akun ' + email + ' bukan admin hub ini.' }, 403);
    return fn(req, res, body, json);
  };
  const day = (back) => new Date(Date.now() - back * 86400000).toISOString().slice(0, 10);
  const series = (n) => [...Array(n)].map((_, i) => ({ day: day(n - 1 - i), installs: [3, 5, 4, 0, 6, 8, 7][i % 7], crashes: [0, 1, 0, 0, 2, 0, 1][i % 7], fails: [1, 0, 2, 0, 1, 1, 1][i % 7], sessions: [9, 12, 10, 0, 15, 20, 18][i % 7] }));
  st.routes = Object.assign({}, st.routes, {
    '/admin': (req, res) => {
      res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8', 'Content-Security-Policy': ADMIN_CSP, 'Cache-Control': 'no-cache' });
      res.end(fs.readFileSync(path.join(WEB, 'admin.html')));
    },
    '/api/account/login': (req, res, body, json) => {
      adm.logins.push(body);
      const u = users[(body.email || '').trim().toLowerCase()];
      if (!u || body.password !== u.auth) return json({ error: 'Email atau password salah' }, 401);
      return json({ email: body.email, token: u.tok });
    },
    '/api/account/logout': (req, res, body, json) => { adm.logouts.push(req.headers.authorization || ''); return json({ ok: true }); },
    '/api/admin/me': guard((req, res, body, json) => json({ email: 'admin@contoh.id' })),
    '/api/admin/reports': guard((req, res, body, json) => json(adm.reports)),
    '/api/admin/report': guard((req, res, body, json) => {
      if (req.method === 'POST') {
        adm.posts.push(body);
        const r = adm.reports.find((x) => x.ref === body.ref);
        if (!r) return json({ error: 'Laporan tidak ditemukan' }, 404);
        if (body.delete) adm.reports = adm.reports.filter((x) => x !== r);
        else r.done = !!body.done;
        return json({ ok: true });
      }
      const ref = new URL(req.url, 'http://x').searchParams.get('ref');
      const r = adm.reports.find((x) => x.ref === ref);
      if (!r) return json({ error: 'Laporan tidak ditemukan' }, 404);
      return json({ ...r, ...details[ref] });
    }),
    '/api/admin/report/img': guard((req, res) => {
      adm.imgAuth.push(req.headers.authorization);
      res.writeHead(200, { 'Content-Type': 'image/jpeg' });
      res.end(jpg);
    }),
    '/api/admin/diag': guard((req, res, body, json) => {
      const days = +new URL(req.url, 'http://x').searchParams.get('days') || 7;
      adm.diagDays.push(days);
      const daily = series(days);
      return json({
        days, installs: 12, daily,
        versions: [{ k: '1.5.0', n: 9 }, { k: '1.4.0', n: 3 }],
        crashes: [{ sig: 'panic: runtime error: index out of range [#] with length # @ main.(*Host).handleInput', n: 4, installs: 2, versions: ['1.4.0', '1.5.0'], last: now - 3600, where: 'app', example: 'panic: runtime error: index out of range [5] with length 3\n\ngoroutine 42 [running]:\nmain.(*Host).handleInput(0xc000123456)' }],
        jsErrors: [{ sig: '<b>TypeError</b>: x is undefined @ app.js:120', n: 2, installs: 1, versions: ['1.5.0'], last: now - 60, where: 'sesi', example: '<b>TypeError</b>: x is undefined' }],
        fails: [{ k: 'ice-failed', n: 5 }, { k: 'need-password', n: 1 }],
        sessions: [{ via: 'LAN', n: 20, durMed: 1200, rttMed: 2.5, fpsMed: 58, kbpsMed: 28000 }, { via: 'relay', n: 3, durMed: 300, rttMed: 90, fpsMed: 30, kbpsMed: 4000 }],
      });
    }),
  });
  return adm;
}
// Hub tiruan untuk halaman /bangun (bangun.go): kode sekali pakai, cookie, daftar PC, dan jawabannya. Kalimatnya dibaca dari
// sumber Go, jadi yang diuji kalimat yang memang dikirim hub.
const BANGUN_GO = ['bangun.go', 'wolhub.go', 'waker.go'].map(goFile).join('\n');
const bangunMsg = (start) => new RegExp('"(' + start + '[^"]*)"').exec(BANGUN_GO)[1];
const [KODE_HP, KODE_PENJAGA, PARUH] = ['a1', 'b2', 'c3'].map((x, i) => x.repeat(i < 2 ? 16 : 64)); // 32 dan 128 huruf hex
function fakeBangunHub(st) {
  const hub = st.bangun = { codes: new Set([KODE_HP]), paired: false, end: '', keepCookie: true, down: false, posts: [], urls: [], pcs: [], sent: { net: 'same', relays: ['Pi Rumah'], relayed: 1 } };
  const COOKIE = 'bd_bangun_uji=1';
  st.browser = true;
  const route = (f) => (req, res, body, json) => {
    hub.urls.push(req.url);
    if (hub.down) return req.socket.destroy();
    if (req.method === 'POST') {
      hub.posts.push({ url: req.url, body });
      if (req.headers.origin !== 'http://' + req.headers.host) return json({ error: bangunMsg('Permintaan ini hanya diterima') }, 403);
    }
    return f(res, body, json, (req.headers.cookie || '').includes(COOKIE));
  };
  const member = (f) => route((res, body, json, cookie) => {
    if (!cookie) return json({ error: bangunMsg('HP atau browser ini belum dipasangkan'), why: 'none' }, 401);
    if (hub.end === 'again') return json({ error: bangunMsg('Password akun sudah diganti, jadi HP'), why: 'again' }, 401);
    if (hub.end || !hub.paired) return json({ error: bangunMsg('HP atau browser ini sudah dikeluarkan'), why: 'removed' }, 401);
    return f(res, body, json);
  });
  st.routes = Object.assign({}, st.routes, {
    '/bangun': (req, res) => {
      hub.urls.push(req.url);
      res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8', 'Content-Security-Policy': ADMIN_CSP, 'Referrer-Policy': 'no-referrer', 'Cache-Control': 'no-cache' });
      res.end(fs.readFileSync(path.join(WEB, 'bangun.html')));
    },
    '/api/bangun/pasang': route((res, body, json) => {
      if (body.code === KODE_PENJAGA) return json({ error: bangunMsg('Tautan ini untuk penjaga') }, 409);
      if (!hub.codes.delete(body.code)) return json({ error: bangunMsg('Tautan ini sudah dipakai') }, 410);
      hub.paired = true;
      hub.end = '';
      if (hub.keepCookie) res.setHeader('Set-Cookie', COOKIE + '; Path=/api/bangun; HttpOnly; SameSite=Strict');
      return json({ id: '123412341234', name: 'HP Uji', kind: 'phone' });
    }),
    '/api/bangun/pc': member((res, body, json) => json({ name: 'HP Uji', pcs: hub.pcs })),
    '/api/bangun/nyala': member((res, body, json) => (hub.sent.error ? json({ error: hub.sent.error, why: hub.sent.why }, 409) : json(hub.sent))),
    '/api/bangun/lupa': member((res, body, json) => {
      hub.paired = false;
      res.setHeader('Set-Cookie', 'bd_bangun_uji=; Path=/api/bangun; Max-Age=0');
      return json({ ok: true });
    }),
  });
  hub.pc = (id, name, more) => ({ id, name, online: false, last: Math.floor(Date.now() / 1000) - 7200, why: '', net: 'same', relays: ['Pi Rumah'], ...more });
  hub.sentTo = (name) => hub.posts.filter((p) => p.url === '/api/bangun/' + name).map((p) => p.body);
  return hub;
}
// Halaman hub seperti yang disajikan servernya: halaman umum dalam dua bahasa disusun kode Go (halaman.go), jadi diambil dari sana, sekali
// untuk semua skenario.
const SITE = ['/', '/download', '/security', '/help', '/license', '/privacy', '/terms'];
let sitePages = null;
function fakeSite(st) {
  st.browser = true;
  if (!sitePages) sitePages = JSON.parse(require('child_process').execFileSync('go', ['run', './tools/situs', ...SITE, ...SITE.map((p) => '/id' + p), '/login', '/app'], { cwd: path.join(WEB, '..'), maxBuffer: 1 << 26 }));
  st.routes = Object.assign({}, st.routes, Object.fromEntries(Object.entries(sitePages).map(([p, v]) => [p, (req, res) => { res.writeHead(v.status, v.headers); res.end(v.body); }])));
}
// yang tampil di halaman /bangun
const bangunLook = (page) => page.evaluate(() => {
  const text = (e) => (e && e.checkVisibility() ? e.innerText.replace(/\s+/g, ' ').trim() : '');
  return { note: text(document.querySelector('#bnNoteText')), retry: text(document.querySelector('#bnRetry')), bad: document.querySelector('#bnNote').classList.contains('bad'), pair: text(document.querySelector('#bnPair')) !== '',
    rows: Object.fromEntries([...document.querySelectorAll('.bn-pc')].filter((li) => li.checkVisibility()).map((li) => [li.querySelector('.bn-name').textContent, { state: text(li.querySelector('.bn-state')), last: text(li.querySelector('.bn-last')),
      plan: text(li.querySelector('.bn-plan')), msg: text(li.querySelector('.bn-msg')), go: text(li.querySelector(':scope > .bn-btn')), check: text(li.querySelector('.bn-check')) }])),
    guard: text(document.querySelector('#bnGuard')), hash: location.href.includes('#') };
}).catch(() => ({ rows: {} }));
async function bangunIs(page, cond, what, ms = 5000) {
  await waitFor(page, async () => cond(await bangunLook(page)), ms);
  const v = await bangunLook(page);
  expect(cond(v), what + ': ' + JSON.stringify(v));
  return v;
}
// kode, paruh kunci, atau cookie di tempat apa pun yang terbaca skrip atau tinggal di browser
async function bangunSecrets(page) {
  return page.evaluate(async (list) => {
    const seen = [location.href, document.cookie, document.documentElement.outerHTML, ...[...document.querySelectorAll('input')].map((i) => i.value), JSON.stringify(history.state)];
    for (const s of [localStorage, sessionStorage]) for (let i = 0; i < s.length; i++) seen.push(s.key(i) + '=' + s.getItem(s.key(i)));
    seen.push(...(await indexedDB.databases()).map((d) => d.name), ...(await caches.keys()));
    return { found: seen.filter((s) => list.some((x) => s.includes(x))), keys: [...Object.keys(localStorage), ...Object.keys(sessionStorage)] };
  }, [KODE_HP, KODE_PENJAGA, PARUH, 'bd_bangun']);
}

// API laporan tiruan di aplikasi (diag_windows.go): pratinjau, kirim (st.fb.fail = galat dari hub), antrean diagnostik
function fakeFeedback(st) {
  const fb = st.fb = { posts: [], gets: [], fail: '', hubError: '', queue: [] };
  st.routes = Object.assign({}, st.routes, {
    '/api/local/feedback': (req, res, body, json) => {
      if (req.method === 'POST') {
        fb.posts.push(body);
        return fb.fail ? json({ error: fb.fail }, 502) : json({ ref: 'BD-20261218-K3F9QZ' });
      }
      fb.gets.push(req.url);
      const from = new URL(req.url, 'http://x').searchParams.get('from');
      return json({ sys: { versi: '1.5.0', windows: 'Windows 11 23H2 (build 22631)', asal: from, id: '111 222 333', akun: 'gilang@contoh.id' },
        log: '===== fargrip.log (aplikasi) =====\n08:00:01 host jalan\nproxy password=[disensor]\n', hub: 'https://hub.contoh.id', hubError: fb.hubError });
    },
    '/api/local/diag': (req, res, body, json) => (req.method === 'POST' ? json({ queued: 0 })
      : json({ on: st.settings.diag === 'on', events: fb.queue, hub: 'https://hub.contoh.id' })),
    '/api/local/settings': (req, res, body, json) => { if (req.method === 'POST') Object.assign(st.settings, body); return json(st.settings); },
  });
  return fb;
}
async function pngOf(browser, w, h, color) { // PNG sungguhan untuk lampiran laporan
  const c = await browser.newContext();
  const url = await (await c.newPage()).evaluate(([w, h, color]) => {
    const cv = document.createElement('canvas'); cv.width = w; cv.height = h;
    const g = cv.getContext('2d'); g.fillStyle = color; g.fillRect(0, 0, w, h); g.fillStyle = '#fff'; g.fillRect(10, 10, w / 3, h / 3);
    return cv.toDataURL('image/png');
  }, [w, h, color]);
  await c.close();
  return Buffer.from(url.split(',')[1], 'base64');
}
const diagPosts = (st) => st.log.filter((l) => l.url === '/api/local/diag').flatMap((l) => (l.body && l.body.events) || []);

async function adminJPEG(browser) { // JPEG sungguhan untuk lampiran (dibuat Chromium)
  const c = await browser.newContext();
  const url = await (await c.newPage()).evaluate(() => {
    const cv = document.createElement('canvas'); cv.width = 40; cv.height = 24;
    const g = cv.getContext('2d'); g.fillStyle = '#c03'; g.fillRect(0, 0, 40, 24);
    return cv.toDataURL('image/jpeg');
  });
  await c.close();
  return Buffer.from(url.split(',')[1], 'base64');
}
const cspWatch = async (pg) => pg.addInitScript(() => {
  window.__csp = [];
  document.addEventListener('securitypolicyviolation', (e) => window.__csp.push(e.violatedDirective + ' ' + e.blockedURI));
});
async function adminLogin(page, email, pw) {
  await page.fill('#adEmail', email);
  await page.fill('#adPw', pw);
  await page.click('#adLoginGo');
}

// Sesi di HP: layar sentuh sungguhan (lewat CDP) dan gambar PC 1920 x 1080 dari kanvas.
//   droid = jembatan aplikasi Android tiruan (MainActivity.java); yang dipanggil halaman tercatat di window.__droid
async function openTouch(ctx, { droid = false, viewport = { width: 390, height: 800 }, scale = 1, storage = {}, account = true, routes = {} } = {}) {
  const st = baseState();
  Object.assign(st, { browser: true, storage, pageOpts: { viewport, deviceScaleFactor: scale, hasTouch: true, isMobile: true } });
  st.routes = {
    '/api/account/me': (req, res, b, json) => (account && req.headers.authorization ? json({ email: 'gilang@contoh.id' }) : json({ error: 'x' }, 401)),
    '/api/account/devices': (req, res, b, json) => json({ devices: [{ id: '444555666', name: 'PC-KANTOR', online: true, count: 0, last: 1 }] }),
    '/api/account/wallpaper': (req, res) => { res.writeHead(404); res.end(); },
    ...routes,
  };
  if (account) st.storage = { ...storage, 'bd.webacct': JSON.stringify({ email: 'gilang@contoh.id', token: 'tok-web', key: 'kunci' }) };
  const { page } = await openSession({ open: (s, before) => ctx.open(s, async (pg) => {
    await before(pg);
    if (droid) await pg.addInitScript(() => {
      const D = window.__droid = { calls: [], clip: '', at: 1, files: {}, codecs: ['video/VP8', 'video/H264'] }, say = (n) => (...a) => { D.calls.push([n, ...a]); };
      RTCRtpReceiver.getCapabilities = () => ({ codecs: D.codecs.map((mimeType) => ({ mimeType })) });
      window.FarGripAndroid = {
        version: () => '0.2.0', web: () => '2.0.5', lang: () => 'id',
        session: say('session'), bars: say('bars'), landscape: say('landscape'), useHub: say('useHub'), view: say('view'), fail: say('fail'),
        setClip: (t) => { D.clip = t; D.at++; }, clip: () => { D.calls.push(['clip']); return D.clip; }, clipAt: () => String(D.at),
        begin: (name, mime) => { const id = String(Object.keys(D.files).length + 1); D.files[id] = { name, mime, b64: '' }; return D.full ? '' : id; },
        chunk: (id, b) => { D.files[id].b64 += b; return true; }, end: (id) => { D.files[id].done = true; return true; },
        canSave: () => D.may !== false, askSave: () => { D.calls.push(['askSave']); setTimeout(() => { if (D.say) D.may = true; droidMay(!!D.say); }, 20); },
        sys: () => JSON.stringify({ versi: '0.2.0', android: '15', hp: 'Pixel 8' }), log: () => 'log dari HP',
      };
    });
  }, '?web=1') }, st);
  page.setDefaultTimeout(8000);
  const cdp = await page.context().newCDPSession(page);
  const send = (type, ...pts) => cdp.send('Input.dispatchTouchEvent', { type, touchPoints: pts.map(([x, y], id) => ({ x, y, id })) });
  const L = {
    page, st, send,
    connect: async () => {
      await page.evaluate(() => { connect('444555666', '', 'wss://hub.contoh.id'); });
      await must(page, () => sessionUp(page), 8000);
      await page.evaluate((i) => {
        window.__pcs[0].dcs.ctrl.push(i);
        const c = document.createElement('canvas'), g = c.getContext('2d'); c.width = 1920; c.height = 1080;
        const paint = () => { g.fillStyle = '#246'; g.fillRect(0, 0, 1920, 1080); g.fillStyle = '#fff'; g.fillRect(860, 440, 200, 200); };
        paint(); setInterval(paint, 100); video.srcObject = c.captureStream(10); video.play();
      }, { ...hostInfo('ok'), host: 'PC-KANTOR' });
      await must(page, () => page.evaluate(() => video.videoWidth === 1920));
    },
    // yang dikirim ke PC itu selama f, posisi dibulatkan
    sent: async (f) => {
      const n = await page.evaluate(() => window.__pcs[0].dcs.input.sent.length);
      await f(); await page.waitForTimeout(60);
      return page.evaluate((from) => window.__pcs[0].dcs.input.sent.slice(from).map((m) => (m[0] === 'm' ? 'm ' + m[1].toFixed(2) + ' ' + m[2].toFixed(2) : m.slice(0, 3).join(' '))), n);
    },
    tap: async (x, y, hold = 0) => { await send('touchStart', [x, y]); if (hold) await page.waitForTimeout(hold); await send('touchEnd'); },
    // jari-jari bergeser serentak dari a ke b, dalam beberapa langkah
    move: async (a, b, { hold = 0, steps = 6, up = true } = {}) => {
      await send('touchStart', ...a);
      if (hold) await page.waitForTimeout(hold);
      for (let i = 1; i <= steps; i++) { await send('touchMove', ...a.map(([x, y], k) => [x + (b[k][0] - x) * i / steps, y + (b[k][1] - y) * i / steps])); await page.waitForTimeout(16); }
      if (up) await send('touchEnd');
    },
    zoom: () => page.evaluate(() => ({ s: +Z.s.toFixed(2), x: Math.round(Z.x), y: Math.round(Z.y) })),
    calls: (n) => page.evaluate((x) => window.__droid.calls.filter((c) => c[0] === x), n),
    shot: async (n) => { if (process.env.BD_SHOT_DIR) await page.screenshot({ path: path.join(process.env.BD_SHOT_DIR, 'sentuh-' + n + '.png') }); },
  };
  return L;
}

// Situs hub dengan Google tiruan: /google/<permintaan> langsung kembali membawa tiketnya, seperti sesudah orangnya memilih akun Google
// (google.go). H.step = langkah yang diminta hub sesudah itu: '' = langsung masuk, 'new', 'link', 'sure', atau 'denied'.
const G_FLOW = 'a'.repeat(32), G_TICKET = 'b'.repeat(64);
const gList = (page) => must(page, async () => { try { return (await page.$$('#devList .dev-item')).length === 1; } catch (e) { if (/destroyed|navigation/i.test(e.message)) return false; throw e; } }, 8000, 'daftar PC');
// kolom dan tombol di form masuk, dari atas ke bawah
const formOrder = (page) => page.$$eval('#authForm :is(button, input)', (l) => l.filter((e) => e.checkVisibility()).map((e) => [e.getBoundingClientRect(), e.id || e.textContent.trim()]).sort(([a], [b]) => (Math.abs(a.y + a.height / 2 - b.y - b.height / 2) > 4 ? a.y - b.y : a.x - b.x)).map(([, n]) => n).join());
async function openGoogle(ctx, { step = '', noPw = true, storage = {}, devices, acct, before, query = '?web=1', tabs = false } = {}) {
  const st = baseState();
  const H = { step, noPw, mail: 'gilang@contoh.id', starts: [], finishes: [], logins: [], cuts: [], passwords: [], deletes: [], forgots: [], checks: [], logouts: [], toks: new Set(['gtok-web', 'tok-kunci']), auth: '' };
  Object.assign(st, { browser: true, tabs, storage: { ...storage, ...(acct ? { 'bd.webacct': JSON.stringify(acct) } : {}) } });
  const mine = (req) => H.toks.has((req.headers.authorization || '').replace('Bearer ', ''));
  const guard = (f) => (req, res, b, json) => (mine(req) ? f(req, res, b, json) : json({ error: 'Sesi berakhir, silakan masuk lagi' }, 401));
  const proof = (b) => b.flow === G_FLOW && b.secret === 'rahasia-peminta' && b.ticket === G_TICKET;
  const late = { error: 'Permintaan masuk itu sudah dipakai atau kedaluwarsa. Mulai lagi dari tombol Google.', why: 'expired' };
  st.routes = {
    '/api/version': (req, res, b, json) => json({ hub: '0.3.0', web: 'x', google: H.at || 'http://' + req.headers.host }),
    '/api/account/google/start': async (req, res, b, json) => { H.starts.push({ ...b, tok: req.headers.authorization || '' }); await H.slow; json({ flow: G_FLOW, secret: 'rahasia-peminta', code: 'K7F-3QX', url: (H.at || 'http://' + req.headers.host) + '/google/' + G_FLOW, minutes: 10 }); },
    ['/google/' + G_FLOW]: (req, res) => { res.writeHead(303, { Location: '/' + query + '#google=' + G_TICKET }); res.end(); },
    '/api/account/google/finish': (req, res, b, json) => {
      H.finishes.push(b);
      if (H.mute) return; // hub yang tidak menjawab
      if (H.wait) { const w = H.wait; H.wait = null; return w.then(() => json({ email: H.mail, token: 'gtok-web', google: true })); }
      if (!proof(b)) return json(late, 410);
      if (H.step === 'denied') return json({ error: 'Masuk dengan Google dibatalkan.', why: 'denied' }, 400);
      if (H.step === 'sure') return json({ step: 'sure' });
      if (H.step === 'new' && !b.create) return json({ step: 'new', email: H.mail });
      if (H.step === 'link') {
        if (!b.password) return json({ step: 'link', email: H.mail, noPw: !!H.other });
        return b.password === H.auth ? json({ email: H.mail, token: 'tok-kunci' }) : json({ error: 'Email atau password salah' }, 401);
      }
      return json({ email: H.mail, token: 'gtok-web', google: true, noPw: H.noPw, ...(H.step === 'new' ? { fresh: true } : {}) });
    },
    '/api/account/google/cut': guard((req, res, b, json) => { H.cuts.push(b); json({ ok: true }); }),
    '/api/account/me': guard((req, res, b, json) => json({ email: H.mail, google: !H.cuts.length, noPw: H.noPw })),
    '/api/account/login': (req, res, b, json) => { H.logins.push(b); return b.password === H.auth ? json({ email: b.email, token: 'tok-kunci' }) : json({ error: 'Email atau password salah' }, 401); },
    '/api/account/password': guard((req, res, b, json) => { H.passwords.push(b); H.noPw = false; json({ email: H.mail, token: 'tok-kunci' }); }),
    '/api/account/delete': guard((req, res, b, json) => { H.deletes.push(b); json({ ok: true }); }),
    '/api/account/forgot': (req, res, b, json) => { H.forgots.push(b); json(b.reset ? (H.late ? { error: 'Sudah terlalu lama sejak kodenya dimasukkan. Minta kode baru, lalu coba lagi.', why: 'late' } : { email: b.email, token: 'tok-kunci', ...(b.flow ? { google: true } : { cut: true }) }) : { sent: true }, b.reset && H.late ? 410 : 200); },
    '/api/account/forgot/check': (req, res, b, json) => { H.checks.push(b); return b.code === '123456' ? json({ reset: 'tiket-uji' }) : json({ error: 'Kode salah atau sudah kedaluwarsa', why: 'code' }, 400); },
    '/api/account/logout': (req, res, b, json) => { H.logouts.push(req.headers.authorization); json({ ok: true }); },
    '/api/account/wallpaper': (req, res) => { res.writeHead(404); res.end(); },
    '/api/account/devices': guard((req, res, b, json) => json({ devices: devices || [{ id: '444555666', name: 'PC-KANTOR', online: true, count: 0, last: 1 }] })),
  };
  const { page } = await ctx.open(st, async (pg) => {
    await pg.addInitScript(() => { // hub tiruan: permintaan sambungnya dicatat, dan tidak dijawab
      window.__ws = [];
      window.WebSocket = class { constructor() { this.readyState = 1; setTimeout(() => this.onopen && this.onopen(), 10); } send(m) { m = JSON.parse(m); if (m.t === 'connect') window.__ws.push(m); } close() { this.readyState = 3; } };
    });
    if (before) await before(pg);
  }, query);
  page.setDefaultTimeout(8000);
  H.auth = await page.evaluate(() => BDAcctAuth.auth('gilang@contoh.id', 'password-akun-uji'));
  H.key = await page.evaluate(() => BDAcctAuth.device('gilang@contoh.id', 'password-akun-uji'));
  return { page, st, H, acct: () => page.evaluate(() => JSON.parse(sessionStorage.getItem('bd.webacct') || localStorage.getItem('bd.webacct') || 'null')),
    modes: () => page.evaluate(() => window.__ws.map((m) => m.mode)),
    // sesi yang baru diminta tersambung, lalu berakhir
    met: () => page.evaluate(() => { S.id = '444555666'; onConnected(); hook('connected', S.id, 'PC-KANTOR'); endSession(''); }) };
}

// Situs hub di HP, dan geseran layar sambutannya (web/sambut.js)
const onPhone = (ctx, opts = {}) => ({ ...ctx, open: (st, b, q) => { st.pageOpts = { viewport: { width: 390, height: 800 }, hasTouch: true, isMobile: true, ...opts }; return ctx.open(st, b, q); } });
const slide = (page) => page.evaluate(() => { const at = document.querySelector('.hello-lines').getBoundingClientRect().left; return [...document.querySelectorAll('.hello-lines p')].filter((e) => getComputedStyle(e).visibility === 'visible').map((e) => (Math.abs(e.getBoundingClientRect().left - at) < 1 ? e.textContent : '(bergeser)')).join(); });
async function swipe(page, dx, { dy = 0, steps = 8, rest = 0, up = true } = {}) { // dari tengah gambarnya
  page.fingers = page.fingers || await page.context().newCDPSession(page);
  const r = await page.locator('.hello-pics').boundingBox(), x = r.x + r.width / 2 - dx / 2, y = r.y + r.height / 2 - dy / 2;
  const send = (type, ...pts) => page.fingers.send('Input.dispatchTouchEvent', { type, touchPoints: pts.map(([px, py]) => ({ x: px, y: py, id: 0 })) });
  await send('touchStart', [x, y]);
  for (let i = 1; i <= steps; i++) { await send('touchMove', [x + dx * i / steps, y + dy * i / steps]); await page.waitForTimeout(16); }
  if (rest) await page.waitForTimeout(rest);
  if (up) await send('touchEnd');
}

// Lupa password: jawaban tiruan untuk dua langkah pertamanya (null = password barunya), lalu dari kode ke password baru di layar
const resetReply = (b) => (b.new ? null : b.code ? { reset: 'tiket-uji' } : { sent: true });
async function codeStep(page, code = '123456') {
  await waitFor(page, () => visible(page, '#authCode'));
  await page.fill('#authCode', code); await page.click('#authGo');
  await waitFor(page, () => visible(page, '#authPw2'));
}
async function newPwStep(page, pw) { await page.fill('#authPw', pw); await page.fill('#authPw2', pw); }

// ---------- alat bantu ----------
async function openApp(browser, state, query = '?app=1', before = null) {
  // dipakai lewat ctx.open: runner yang menutup halaman & server, juga saat skenario gagal
  const srv = await startServer(state);
  const port = srv.address().port;
  const opts = { viewport: { width: 1200, height: 780 }, locale: 'id-ID', ...state.pageOpts }; // pageOpts: mis. { locale: 'en-US' }
  const page = state.tabs ? await (await browser.newContext(opts)).newPage() : await browser.newPage(opts); // tabs: page.context() boleh membuka tab lain
  const errors = [];
  page.on('pageerror', (e) => errors.push(String(e)));
  // Permintaan halaman ini yang belum terjawab (lihat settled dan advance). Yang masih terbuka saat halaman dimuat ulang
  // tidak pernah dikabarkan selesai atau gagal, jadi catatannya mulai dari kosong lagi; begitu juga yang baru dikirim
  // halaman lama sesudah itu, sampai halaman barunya menggantikannya.
  page.waiting = new Set();
  let leaving = null; // permintaan halaman barunya
  page.on('request', (r) => {
    if (r.isNavigationRequest() && r.frame() === page.mainFrame()) { page.waiting.clear(); leaving = r; } else if (leaving) return;
    page.waiting.add(r);
  });
  page.on('framenavigated', (f) => { if (f === page.mainFrame()) leaving = null; });
  for (const done of ['requestfinished', 'requestfailed']) page.on(done, (r) => { page.waiting.delete(r); if (done === 'requestfailed' && r === leaving) leaving = null; });
  await page.addInitScript(({ storage, tok, browser }) => {
    window.__posts = [];
    if (!browser) { // state.browser: browser biasa / HP, bukan jendela aplikasi
      window.chrome = { webview: { postMessage: (s) => { try { window.__posts.push(JSON.parse(s)); } catch { window.__posts.push(s); } } } };
      if (tok) Object.defineProperty(window, 'bdToken', { value: tok }); // seperti skrip awal WebView2 aplikasi
    }
    for (const [k, v] of Object.entries(storage || {})) localStorage.setItem(k, v);
  }, { storage: state.storage || {}, tok: state.noToken ? '' : 'tok-uji', browser: !!state.browser });
  if (state.viewport) await page.setViewportSize(state.viewport);
  if (before) await before(page);
  await page.goto(`http://127.0.0.1:${port}/${query}`);
  await page.waitForTimeout(400);
  await settled(page);
  return { page, errors, state, close: async () => { await page.close(); srv.close(); } };
}
// Jendela sesi (app.js) dengan hub dan WebRTC tiruan: tidak ada jaringan sungguhan.
//   host.reply  - PC itu menjawab 'connect' dengan offer (false = diam saja)
//   host.open   - koneksi WebSocket ke hub / PC itu terbuka (false = menggantung)
//   host.offer  - isi tambahan pesan offer (mis. ice: relay bawaan hub)
//   host.dead   - alamat yang tidak terjangkau: soketnya gagal seketika (window.__dead; '' = semuanya)
//   host.early  - kandidat ICE yang dikirim PC itu sebelum offer-nya (host versi lama)
//   ticket      - isi tiket sesi (id, password, base, acct)
//   clock       - pasang jam tiruan Playwright (batas waktu bisa dimajukan tanpa menunggu)
async function openSession(ctx, st, { ticket, host = {}, clock = false } = {}) {
  st.routes = Object.assign({}, st.routes, {
    '/api/local/ticket': (req, res, body, json) => json(ticket || { id: '444555666', password: '' }),
  });
  const { page, errors, close } = await ctx.open(st, async (pg) => {
    if (clock) await pg.clock.install();
    await pg.route(/^https?:\/\/(hub\.contoh\.id|192\.168\.1\.9:8780)\//, (r) => r.fulfill({ json: [] }));
    await pg.addInitScript(({ h, fsSrc }) => {
      window.FakeFS = eval('(' + fsSrc + ')');
      window.__ws = []; window.__pcs = []; window.__dead = h.dead || [];
      const cfg = Object.assign({ reply: true, open: true }, h);
      class FakeDC {
        constructor(label) { this.label = label; this.readyState = 'open'; this.sent = []; this.bufferedAmount = 0; this.ls = {}; }
        send(d) { this.sent.push(typeof d === 'string' && this.label !== 'term' ? JSON.parse(d) : d); if (this.onsend) this.onsend(d); }
        addEventListener(t, f) { (this.ls[t] = this.ls[t] || []).push(f); }
        removeEventListener(t, f) { this.ls[t] = (this.ls[t] || []).filter((x) => x !== f); }
        close() { this.readyState = 'closed'; }
        push(m) { this.onmessage && this.onmessage({ data: JSON.stringify(m) }); }
      }
      window.__RealPC = window.RTCPeerConnection;
      class FakePC {
        constructor(config) {
          const cable = config && (config.iceServers || []).some((x) => /^turn:127\.0\.0\.1:/.test(x.urls[0])); // sesi lewat jalan kabel (cableway.go)
          if (config && 'iceTransportPolicy' in config && !cable) return (window.__lendPC = new window.__RealPC(config)); // Mikrofon & kamera (mickam.js): sungguhan
          this.config = config; this.connectionState = 'new'; this.dcs = {}; this.closed = false; this.remote = false; this.cands = []; window.__pcs.push(this); }
        async setRemoteDescription() { this.remote = true; }
        async createAnswer() { return { type: 'answer', sdp: 'v=0 jawaban-tiruan' }; }
        async setLocalDescription() {
          if (window.__pcs.indexOf(this) < (cfg.stuck || 0)) return; // jalurnya tidak pernah tersambung
          setTimeout(() => {
            for (const l of cfg.channels || ['input', 'ctrl', 'file']) { const dc = new FakeDC(l); this.dcs[l] = dc; this.ondatachannel && this.ondatachannel({ channel: dc }); }
            this.connectionState = 'connected'; this.onconnectionstatechange && this.onconnectionstatechange();
          }, 5);
        }
        async addIceCandidate(c) { if (!this.remote) throw new Error('InvalidStateError: belum ada offer'); this.cands.push(c.candidate); }
        async getStats() { return new Map(); }
        getConfiguration() { return this.config; }
        close() { this.closed = true; this.connectionState = 'closed'; }
      }
      class FakeWS {
        constructor(url) {
          this.url = url; this.readyState = 0; this.sent = []; window.__ws.push(this);
          if (window.__dead.some((s) => url.includes(s))) setTimeout(() => this.close(), 5); // tidak terjangkau: gagal seketika
          else if (cfg.open) setTimeout(() => { this.readyState = 1; this.onopen && this.onopen(); }, 5);
        }
        send(d) {
          const m = JSON.parse(d); this.sent.push(m);
          if (m.t === 'connect' && cfg.reply) {
            setTimeout(() => {
              for (const c of cfg.early || []) this.push({ t: 'ice', candidate: { candidate: c } });
              this.push(Object.assign({ t: 'offer', sdp: 'v=0 offer-tiruan' }, cfg.offer));
            }, 5);
          }
        }
        close() { if (this.readyState === 3) return; this.readyState = 3; setTimeout(() => this.onclose && this.onclose(), 0); }
        push(m) { this.onmessage && this.onmessage({ data: JSON.stringify(m) }); }
      }
      window.WebSocket = FakeWS;
      window.RTCPeerConnection = FakePC;
      // clipboard gambar: PNG uji (derau, tidak termampat), potongan seperti dari host, tombol & paste tiruan
      window.__makePNG = async (w, h, seed) => {
        const c = document.createElement('canvas'); c.width = w; c.height = h;
        const g = c.getContext('2d'), im = g.createImageData(w, h);
        let r = seed;
        for (let i = 0; i < im.data.length; i++) { r = (Math.imul(r, 1103515245) + 12345) >>> 0; im.data[i] = i % 4 === 3 ? 255 : r >>> 24; }
        g.putImageData(im, 0, 0);
        return new Uint8Array(await (await new Promise((ok) => c.toBlob(ok, 'image/png'))).arrayBuffer());
      };
      const b64 = (u) => { let s = ''; for (let i = 0; i < u.length; i++) s += String.fromCharCode(u[i]); return btoa(s); };
      window.__sendFromHost = (u, id) => {
        const n = Math.ceil(u.length / 32768);
        for (let i = 0; i < n; i++) {
          window.__pcs[0].dcs.ctrl.push({ t: 'clipimg', id, i, n, d: b64(u.subarray(i * 32768, (i + 1) * 32768)) });
          if (i === 0) window.__pcs[0].dcs.ctrl.push({ t: 'cursor', hidden: true }); // pesan lain boleh menyela
        }
        return n;
      };
      window.__join = (chunks) => {
        const parts = chunks.sort((a, b) => a.i - b.i).map((m) => Uint8Array.from(atob(m.d), (ch) => ch.charCodeAt(0)));
        const out = new Uint8Array(parts.reduce((k, p) => k + p.length, 0));
        let o = 0; for (const p of parts) { out.set(p, o); o += p.length; }
        return out;
      };
      window.__same = (a, b) => a.length === b.length && a.every((v, i) => v === b[i]);
      window.__key = (type, code) => window.dispatchEvent(new KeyboardEvent(type, { code, key: code === 'KeyV' ? 'v' : 'Control', ctrlKey: code === 'ControlLeft' ? type === 'keydown' : true, bubbles: true, cancelable: true }));
      // file tiruan: [nama, tipe, ukuran]
      const mkFiles = (list) => { const dt = new DataTransfer(); for (const [n, t, z] of list) dt.items.add(new File([new Uint8Array(z).fill(7)], n, { type: t })); return dt; };
      window.__pasteFiles = (list) => window.dispatchEvent(new ClipboardEvent('paste', { clipboardData: mkFiles(list), bubbles: true, cancelable: true }));
      window.__drop = (x, y, list) => document.getElementById('stage').dispatchEvent(new DragEvent('drop', { dataTransfer: mkFiles(list), clientX: x, clientY: y, bubbles: true, cancelable: true }));
      // PC itu tiruan di kanal file: catat file yang diterima, jawab 'saved' (folder window.__dir); 'clipfiles' disimpan
      // di __clipMsg dan baru dijawab oleh tes
      window.__fakeFileHost = () => {
        const dc = window.__pcs[0].dcs.file;
        dc.got = []; dc.cur = null; dc.clipMsg = null;
        dc.onsend = (d) => {
          if (typeof d !== 'string') { if (dc.cur) dc.cur.got += d.byteLength; return; }
          const m = JSON.parse(d);
          if (m.t === 'begin') dc.cur = Object.assign({ got: 0 }, m);
          if (m.t === 'end') {
            const c = dc.cur; dc.got.push(c);
            setTimeout(() => dc.push({ t: 'saved', name: c.name, path: (window.__dir || 'C:\\Users\\a\\Downloads\\FarGrip') + '\\' + c.name }), 5);
          }
          if (m.t === 'clipfiles') dc.clipMsg = m;
        };
      };
      // PC itu menolak setiap kiriman file dengan kalimat text. Pesan dicatat di dc.log.
      window.__refuseFiles = (text) => {
        const dc = window.__pcs[window.__pcs.length - 1].dcs.file;
        dc.log = [];
        dc.onsend = (d) => {
          if (typeof d !== 'string') return;
          const m = JSON.parse(d); dc.log.push(m);
          if (m.t === 'begin') setTimeout(() => dc.push({ t: 'error', text }), 1);
        };
      };
      // PC remote tiruan untuk jendela Transfer file: ls / walk / mkdir / get / begin to:'dir' di FakeFS; opts.slow =
      // jeda per potongan unduhan (ms). Pesan dicatat di dc.log.
      window.__fakeRemote = (tree, opts = {}) => {
        const dc = window.__pcs[0].dcs.file, fs = new FakeFS(tree);
        window.__rfs = fs; dc.log = []; dc.aborted = 0;
        let cur = null, abort = false;
        const reply = (m) => setTimeout(() => dc.push(m), 1);
        dc.onsend = (d) => {
          if (typeof d !== 'string') { if (cur) fs.files.set(cur.path, fs.files.get(cur.path) + new TextDecoder().decode(d)); return; }
          const m = JSON.parse(d); dc.log.push(m);
          if (m.t === 'ls') { const r = fs.ls(m.path); reply(Object.assign({ t: 'ls', id: m.id, last: true }, r)); }
          if (m.t === 'walk') reply(Object.assign({ t: 'walk', id: m.id, last: true }, fs.walk(m.path)));
          if (m.t === 'mkdir') reply(Object.assign({ t: 'mkdir', id: m.id }, fs.mkdir(m.dir, m.rel)));
          if (m.t === 'dl-abort') { abort = true; dc.aborted++; }
          if (m.t === 'get') {
            const c = fs.files.get(m.path);
            if (c === undefined) return reply({ t: 'dl-error', id: m.id, text: 'Folder / file tidak ditemukan' });
            abort = false;
            reply({ t: 'dl-begin', id: m.id, name: fs.name(m.path), size: c.length });
            const bytes = new TextEncoder().encode(c);
            let off = 0;
            const step = () => {
              if (abort) { // isi yang masih di jalan tetap datang sebentar, baru dl-stop
                setTimeout(() => { dc.onmessage({ data: bytes.slice(0, 16384).buffer }); dc.onmessage({ data: bytes.slice(0, 16384).buffer }); dc.push({ t: 'dl-stop', id: m.id }); }, 1500);
                return;
              }
              if (off >= bytes.length) { dc.push({ t: 'dl-end', id: m.id }); return; }
              const part = bytes.slice(off, off + 16384); off += part.length;
              dc.onmessage({ data: part.buffer });
              setTimeout(step, opts.slow || 0);
            };
            setTimeout(step, 2);
          }
          if (m.t === 'begin') {
            const r = m.to === 'dir' ? fs.create(m.dir, m.rel || m.name) : fs.create('C:\\Users\\r\\Downloads\\FarGrip', m.name);
            if (r.err) { cur = null; return reply({ t: 'error', text: r.err }); }
            cur = { path: r.path };
          }
          if (m.t === 'end' && cur) { const pth = cur.path; cur = null; reply({ t: 'saved', name: fs.name(pth), path: pth }); }
        };
        return fs;
      };
      window.__paste = (u) => {
        const dt = new DataTransfer();
        dt.items.add(new File([u], 'image.png', { type: 'image/png' }));
        window.dispatchEvent(new ClipboardEvent('paste', { clipboardData: dt, bubbles: true, cancelable: true }));
      };
    }, { h: host, fsSrc: FAKEFS_SRC });
  }, '?app=1&s=tiket-uji');
  return { page, errors, close };
}
// ---------- Mikrofon & kamera (web/mickam.js) ----------
// Jendela sesi dengan PC remote tiruan yang memegang kontraknya dan sungguh menerima suara dan gambarnya lewat WebRTC Chromium.
// Mikrofon dan kameranya perangkat tiruan Chromium (lihat run). window.__lend = PC remote itu:
//   state   jawabannya untuk "look"; refuse = sebab "off" untuk setiap "on"
//   log     semua pesan dari halaman; odd = pesan yang isinya bukan teks, angka, atau true/false
//   seen    potongan suara yang tiba: { n, at, v } (nomor, waktu, sampel)
// opts: st = keadaan yang sudah disiapkan (baseState); host = tambahan pesan info; http = alamat http di browser; tone = mikrofon tiruan nada 1000 Hz; rate = AudioContext 24 kHz
//   menolak mikrofonnya, seperti Firefox
async function must(page, cond, ms = 5000, what = '') { // waitFor yang gagal bila keadaannya tidak pernah tercapai
  await waitFor(page, cond, ms);
  if (!(await cond())) throw new Error('tidak pernah tercapai: ' + (what || String(cond).replace(/\s+/g, ' ').slice(0, 200)) + '; panel: ' + await page.evaluate(() => { const c = document.getElementById('lend'); return (c.hidden ? 'tertutup' : c.innerText.replace(/\s+/g, ' ')) + '; toast: ' + document.getElementById('toast').textContent; }));
}
async function openLend(ctx, opts = {}) {
  const st = opts.st || Object.assign(baseState(), { storage: Object.assign({}, opts.storage) });
  const inner = { ...ctx, open: (s, before, query) => ctx.open(s, async (pg) => {
    await before(pg);
    await pg.addInitScript(({ http, tone, rate }) => {
      if (http) Object.defineProperty(window, 'isSecureContext', { value: false });
      window.__tracks = []; window.__asked = []; window.__deny = {};
      const md = navigator.mediaDevices, real = md.getUserMedia.bind(md);
      md.getUserMedia = async (c) => {
        const kind = c.audio ? 'mic' : 'cam';
        window.__asked.push({ kind, id: ((c.audio || c.video).deviceId || {}).exact || '' });
        if (window.__deny[kind]) throw new DOMException('uji', window.__deny[kind]);
        let s;
        if (tone && kind === 'mic') {
          const ctx = new AudioContext(), o = ctx.createOscillator(), d = ctx.createMediaStreamDestination();
          o.frequency.value = 1000; o.connect(d); o.start(); s = d.stream;
        } else s = await real(c);
        window.__tracks.push(...s.getTracks());
        return s;
      };
      if (rate) {
        const make = AudioContext.prototype.createMediaStreamSource;
        AudioContext.prototype.createMediaStreamSource = function (s) { if (this.sampleRate === 24000) throw new DOMException('uji', 'NotSupportedError'); return make.call(this, s); };
      }
      const L = window.__lend = { log: [], odd: [], seen: [], links: [], refuse: '', deaf: false, fickle: false, video: null,
        state: { mic: 'ready', micname: 'CABLE Output (VB-Audio Virtual Cable)', cam: 'ready', camname: 'OBS Virtual Camera', use: '', add: false, quiet: '', self: false } };
      const say = (m) => { const c = window.__pcs[window.__pcs.length - 1].dcs.ctrl; if (c && c.readyState === 'open') c.push({ t: 'mickam', ...m }); };
      L.say = say;
      L.tell = () => say({ a: 'state', ...L.state });
      L.cur = () => L.links[L.links.length - 1];
      L.got = async (raw) => {
        const m = JSON.parse(raw);
        if (m.t !== 'mickam') return;
        L.log.push(m);
        if (Object.values(m).some((v) => !['string', 'number', 'boolean'].includes(typeof v))) L.odd.push(raw);
        if (m.a === 'look') { L.tell(); return; }
        if (m.a === 'on') {
          if (L.refuse) { say({ a: 'off', id: m.id, why: L.refuse }); return; }
          for (const l of L.links) l.pc.close();
          const l = { id: m.id, sdp: m.sdp, pc: new window.__RealPC({}), early: [], dc: null };
          L.links.push(l);
          if (L.deaf) return;
          l.pc.onicecandidate = (e) => { if (e.candidate && e.candidate.candidate) say({ a: 'ice', id: l.id, c: JSON.stringify(e.candidate) }); };
          l.pc.ondatachannel = (e) => {
            l.dc = e.channel; l.dc.binaryType = 'arraybuffer';
            if (L.fickle) l.dc.onopen = () => l.pc.close();
            l.dc.onmessage = (x) => { const v = new DataView(x.data); L.seen.push({ n: v.getUint16(0, true), at: performance.now(), size: x.data.byteLength, v: Array.from({ length: (x.data.byteLength - 2) / 2 }, (_, i) => v.getInt16(2 + 2 * i, true)) }); };
          };
          l.pc.ontrack = (e) => { L.video = document.createElement('video'); L.video.muted = true; L.video.srcObject = new MediaStream([e.track]); L.video.play().catch(() => {}); };
          await l.pc.setRemoteDescription({ type: 'offer', sdp: m.sdp });
          for (const c of l.early) await l.pc.addIceCandidate(c);
          l.early = null;
          await l.pc.setLocalDescription(await l.pc.createAnswer());
          say({ a: 'answer', id: l.id, sdp: l.pc.localDescription.sdp });
          return;
        }
        const l = L.links.find((x) => x.id === m.id);
        if (!l) return;
        if (m.a === 'ice') { if (l.early) l.early.push(JSON.parse(m.c)); else l.pc.addIceCandidate(JSON.parse(m.c)); }
        if (m.a === 'off') l.pc.close();
      };
    }, { http: !!opts.http, tone: !!opts.tone, rate: !!opts.rate });
  }, query) };
  const { page } = await openSession(inner, st, opts.session);
  if (!(await page.evaluate(() => APP))) await page.evaluate(() => { connect('444555666', '', 'wss://hub.contoh.id'); });
  const info = { ...hostInfo('ok'), caps: ['privacy', 'hostmute', 'lockafter', 'secure', 'fetch', 'mickam'], ...opts.host };
  const L = {
    page, st, info,
    ready: async () => { // sesinya tersambung (lagi), dan PC itu memperkenalkan diri
      await must(page, () => sessionUp(page), 10000);
      await page.evaluate((i) => { const c = window.__pcs[window.__pcs.length - 1].dcs.ctrl; c.onsend = (d) => { if (typeof d === 'string') window.__lend.got(d); }; c.push(i); }, info);
    },
    open: async () => { await page.click('#ccBtn'); await page.click('#bLend'); },
    host: (f, a) => page.evaluate(f, a),
    sent: (a) => page.evaluate((x) => window.__lend.log.filter((m) => m.a === x), a),
    lit: () => page.evaluate(() => window.__tracks.filter((t) => t.readyState === 'live').map((t) => t.kind).sort().join()),
    text: (sel = '#lend') => page.evaluate((s) => { const e = document.querySelector(s); return e.checkVisibility() ? e.innerText.replace(/\s+/g, ' ') : ''; }, sel),
    toggled: (sel) => page.getAttribute(sel, 'aria-checked'),
    // potongan yang tiba sejak sekarang, sampai ada n buah
    pieces: async (n, what) => {
      const from = await page.evaluate(() => window.__lend.seen.length);
      await must(page, () => page.evaluate((x) => window.__lend.seen.length >= x, from + n), 12000, 'suara tidak sampai: ' + what);
      return page.evaluate(([a, b]) => window.__lend.seen.slice(a, b), [from, from + n]);
    },
    quiet: async (what) => {
      const count = () => page.evaluate(() => window.__lend.seen.length);
      let was = await count();
      for (let i = 0; i < 20; i++) { await page.waitForTimeout(300); const now = await count(); if (now === was) return; was = now; }
      throw new Error('masih ada suara: ' + what);
    },
    picture: (what) => must(page, async () => { // gambarnya sampai dan berganti
      const at = () => page.evaluate(() => { const v = window.__lend.video; return v && v.videoWidth ? v.getVideoPlaybackQuality().totalVideoFrames : 0; });
      const a = await at(); await page.waitForTimeout(400); return a > 0 && (await at()) > a;
    }, 12000, 'gambar tidak sampai: ' + what),
  };
  await L.ready();
  return L;
}
// ctx untuk openSession yang membuka halamannya seperti browser HP: layar kecil, sentuh, bukan jendela aplikasi
const phone = (ctx) => ({
  open: (s, before, q) => ctx.open(s, async (pg) => {
    await before(pg);
    await pg.setViewportSize({ width: 390, height: 844 });
    await pg.addInitScript(() => {
      const mm = window.matchMedia.bind(window);
      window.matchMedia = (x) => (x === '(pointer: coarse)' ? { matches: true, addEventListener() {} } : mm(x));
      Object.defineProperty(window, 'chrome', { value: {} }); // browser biasa, bukan aplikasi
    });
  }, q),
});
// pesan "relay" dari jendela sesi ke dasbor: [{name, args}]
const relays = async (page) => (await posts(page)).filter((m) => m && m.cmd === 'relay').map((m) => ({ name: m.name, args: m.args }));
const sessionUp = (page) => page.evaluate(() => window.__pcs.length > 0 && window.__pcs[window.__pcs.length - 1].connectionState === 'connected');
// jendela sesi sudah mulai menyambung, jadi batas waktu tahapnya (PHASES di app.js) sudah berjalan
const dialing = (page) => page.evaluate(() => window.__ws.length > 0);
// dasbor sudah membaca daftar mesin akun dan mengenali PC itu di sana (namanya bisa sudah tampil dari jaringan lokal)
const inAcct = (page, id) => page.evaluate((x) => window.shell.acctDev(x), id);

// Layanan layar kunci tiruan: GET ke-n setelah permintaan pasang dijawab step(n), sebelum itu dijawab before (bawaannya belum
// terpasang: dasbor menawarkan Pasang). svc.polls = jumlah GET itu.
function mockService(st, step, before = { installed: false, running: false, agent: false, pid: 0 }) {
  const svc = { polls: -1 };
  st.service = before;
  st.routes = Object.assign({}, st.routes, {
    '/api/local/service': (req, res, body, json) => {
      if (req.method === 'POST') { svc.polls = 0; return json({ ok: true }); }
      if (svc.polls < 0) return json(st.service);
      return json(step(++svc.polls));
    },
  });
  return svc;
}
// Halaman yang baru dibuka selesai memuat data awalnya: dasbornya tergambar dan tidak ada permintaan yang menggantung.
// Dilihat dua kali berturut-turut, karena jawaban yang satu memicu permintaan berikutnya (akun, lalu cek ke hub, lalu
// daftar mesin). Tanpa ini jawabannya bisa menyusul di tengah skenario, atau permintaannya baru dijawab setelah skenario
// mengubah keadaan server tiruan.
async function settled(page) {
  const drawn = () => page.evaluate(() => { const s = document.querySelector('#shell'); return !s || s.hidden || !!s.dataset.view; });
  let calm = 0;
  await waitFor(page, async () => { calm = page.waiting.size === 0 && await drawn() ? calm + 1 : 0; return calm >= 2; });
}
async function reload(page) { await page.reload(); await settled(page); }
// jam tiruan + setiap toast yang tampil dicatat ke `list`; di halaman juga ke window.__toastLog bersama waktunya
// menurut jam halaman (jam tiruan), untuk mengukur jeda yang dijanjikan aplikasi dengan jam yang sama
function watchToasts(list) {
  return async (pg) => {
    await pg.clock.install();
    await pg.exposeFunction('__toast', (s) => { list.push(s); });
    await pg.addInitScript(() => {
      window.__toastLog = [];
      document.addEventListener('DOMContentLoaded', () => {
        const t = document.getElementById('toast');
        new MutationObserver(() => {
          if (t.hidden) return;
          window.__toastLog.push({ at: Date.now(), text: t.textContent });
          window.__toast(t.textContent);
        }).observe(t, { childList: true, subtree: true, attributes: true });
      });
    });
  };
}
// pemberitahuan layanan di dasbor > Pasang > Pasang (konfirmasi); tunggu permintaannya sampai
async function askInstall(page, svc) {
  for (let i = 0; i < 100 && !(await visible(page, '#svcBannerGo')); i++) await page.waitForTimeout(20);
  await page.click('#svcBannerGo');
  await page.click('#cfGo');
  for (let i = 0; i < 100 && svc.polls < 0; i++) await page.waitForTimeout(20);
  expect(svc.polls === 0, 'permintaan pasang layanan tidak dikirim');
}
// majukan jam tiruan per 0,5 detik sampai until() benar atau ms habis; tiap langkah menunggu fetch sungguhan terjawab
// dulu, supaya jawaban yang terlambat tidak menghabiskan jatah ms
async function advance(page, ms, until = () => false) {
  for (let t = 0; t < ms; t += 500) {
    if (until()) return t;
    await page.clock.runFor(500);
    await page.waitForTimeout(15);
    await waitFor(page, () => page.waiting.size === 0);
  }
  return ms;
}

// status PC yang mati di judul kartunya; waktunya hanya bila hub atau riwayat menyebutnya
const OFFLINE = /^Offline(, terakhir tersambung .+)?$/;
// Lompatan jam yang panjang: tiap timer jalan sekali, bukan ratusan kali, lalu permintaan yang menyusul ditunggu sampai habis.
async function jump(page, ms) {
  await page.clock.fastForward(ms);
  await page.clock.runFor(1100);
  await waitFor(page, () => page.waiting.size === 0, 10000);
}

// PC-KANTOR (lewat LAN, password tersimpan) yang menjawab permintaan daftar aplikasi seperti apps.go, dengan segel sungguhan. Di halaman:
// __apps = [[nama, target, warna ikon]], __appsDeny = alasan menolak, __appsBreak = jawabannya diubah di jalan, __asked = aksi yang diminta.
async function openApps(ctx, patch = {}) {
  const st = baseState();
  st.acct = { loggedIn: true, email: 'gilang@contoh.id', hasKey: false };
  st.storage = { 'bd.devices': JSON.stringify([{ id: '444555666', name: 'PC-KANTOR', last: 1, quick: [], pw: 'rahasia-kantor' }]), 'bd.sel': '444555666' };
  Object.assign(st, patch);
  const { page } = await ctx.open(st, (pg) => pg.addInitScript(() => {
    window.__asked = []; window.__appsDeny = ''; window.__appsBreak = false;
    const A = 'shell:AppsFolder' + String.fromCharCode(92);
    window.__apps = [['Google Chrome', A + 'Chrome', '#1a73e8'], ['access', A + 'Access', '#a4262c'], ['Excel', A + 'Excel', ''], ['Notepad', A + '{1AC1} x' + String.fromCharCode(92) + 'notepad.exe', '#0f6cbd']];
    const icon = async (color) => {
      if (!color) return new Uint8Array();
      const c = document.createElement('canvas'); c.width = c.height = 48;
      const g = c.getContext('2d'); g.fillStyle = color; g.beginPath(); g.arc(24, 24, 20, 0, 7); g.fill();
      return new Uint8Array(await (await new Promise((ok) => { c.toBlob(ok, 'image/png'); })).arrayBuffer());
    };
    window.__appsHold = null; // janji yang ditunggu sebelum dijawab
    const reply = async () => { // appsReply + PackApps
      await window.__appsHold;
      const icons = await Promise.all(window.__apps.map((a) => icon(a[2]))), te = new TextEncoder();
      const head = te.encode(JSON.stringify({ apps: window.__apps.map((a, i) => ({ n: a[0], t: a[1], ...(icons[i].length ? { i: icons[i].length } : {}) })) }));
      const n = new Uint8Array(new Uint32Array([head.length]).buffer), all = new Uint8Array(await new Blob([n, head, ...icons]).arrayBuffer());
      const iv = crypto.getRandomValues(new Uint8Array(12));
      const k = await crypto.subtle.importKey('raw', BDPake._t.hkdf32(new Uint8Array(16).fill(7), te.encode('bebasdesk-daftar-aplikasi')), 'AES-GCM', false, ['encrypt']);
      const raw = new Uint8Array(await new Blob([iv, await crypto.subtle.encrypt({ name: 'AES-GCM', iv }, k, all)]).arrayBuffer());
      if (window.__appsBreak) raw[40] ^= 1;
      const s = btoa(Array.from(raw, (c) => String.fromCharCode(c)).join('')), z = Math.ceil(s.length / 3);
      return [{ t: 'pending', reason: 'apps', sdp: s.slice(0, z) }, { t: 'pending', reason: 'apps', sdp: s.slice(z, 2 * z) }, { t: 'done', reason: 'apps', sdp: s.slice(2 * z) }];
    };
    const Real = window.WebSocket;
    window.WebSocket = class {
      constructor(url) {
        if (!String(url).includes('192.168.1.9')) return new Real(url);
        this.readyState = 0;
        setTimeout(() => { this.readyState = 1; this.onopen && this.onopen(); }, 5);
      }
      send(d) {
        const m = JSON.parse(d);
        if (m.t === 'connect') { window.__asked.push(m.action || ''); setTimeout(() => this.push({ t: 'pake', pake: 'p', conf: 'c' }), 5); }
        if (m.t === 'pake-ok') {
          if (window.__appsDeny) setTimeout(() => this.push({ t: 'reject', reason: window.__appsDeny }), 5);
          else reply().then((l) => { for (const x of l) this.push(x); });
        }
      }
      close() { this.readyState = 3; }
      push(m) { if (this.onmessage) this.onmessage({ data: JSON.stringify(m) }); }
    };
  }));
  await page.evaluate(() => { window.authFinish = (a) => (a.msg.mode === 'pw' ? { conf: 'c', key: new Uint8Array(16).fill(7) } : { err: 'acct-bad' }); }); // buktinya dianggap sah
  const names = () => page.$$eval('#qlList .ql-row', (l) => l.filter((x) => !x.hidden).map((x) => x.textContent).join());
  const say = async () => ((await visible(page, '#qlSay')) ? (await page.textContent('#qlSay span')) + ((await visible(page, '#qlSay button')) ? ' [' + await page.textContent('#qlSay button') + ']' : '') : '');
  const add = () => page.click('#quick .ql-add');
  const ready = () => waitFor(page, async () => (await names()) !== '');
  return { st, page, names, say, add, ready };
}

// Dasbor dengan PC-KANTOR yang mati dan boleh dinyalakan dari jauh. wol.rep = jawaban /api/local/wol; jam halaman tiruan.
async function openWake(ctx, hasKey = true) {
  const st = baseState(), wol = { rep: { net: 'same', relays: ['777888999'], relayed: 1, here: false, local: 2 } };
  st.acct.hasKey = hasKey;
  st.peers = [];
  st.devices = [{ id: '444555666', name: 'PC-KANTOR', online: false, count: 0, last: 1, wake: true }, { id: '777888999', name: 'PC-RUMAH', online: true, count: 0 }];
  st.storage = { 'bd.sel': '444555666' };
  st.routes = { '/api/local/wol': (req, res, body, json) => json(body && !body.check && wol.sent ? wol.sent : wol.rep, wol.rep.error ? 404 : 200) };
  const t0 = new Date('2026-12-17T08:00:00Z').getTime();
  const { page } = await ctx.open(st, async (pg) => { await pg.clock.install({ time: t0 }); });
  await waitFor(page, () => page.$('#devList .dev-item[title^="PC-KANTOR"]'));
  await page.click('#shell .nav-item[data-view="all"]');
  await page.click('#devList .dev-item[title^="PC-KANTOR"]');
  const sent = async () => st.log.filter((x) => x.url === '/api/local/wol' && !(x.body && x.body.check)).map((x) => x.body);
  // "Offline, terakhir tersambung …" dibaca sebagai Offline: waktunya tidak ikut diuji di sini
  const pill = async () => (await page.textContent('#devState')).trim().replace(/^Offline, (terakhir tersambung|last connected) .+$/, 'Offline');
  // ask = tombol utamanya (hanya menyalakan), askGo = menu titik tiga. Yang jalannya pasti langsung terkirim; selain itu dialognya terbuka, dan go() menyetujuinya
  let n = 0;
  const pressed = async (press) => { n = (await sent()).length; await press(); await waitFor(page, async () => (await sent()).length > n || await visible(page, '#cfModal')); };
  const ask = () => pressed(() => page.click('#devActions [data-act="go"]'));
  const askGo = () => pressed(async () => { await page.click('#devMenuBtn'); await page.click('#devMenu button:has-text("Nyalakan, lalu sambungkan")'); });
  const go = async () => { if (await visible(page, '#cfModal')) { n = (await sent()).length; await page.click('#cfGo'); } await waitFor(page, async () => (await sent()).length > n); };
  return { st, page, wol, sent, ask, askGo, pill, go };
}
// /api/local/wakeprep tiruan: kartu kabel yang belum diatur dan Wi-Fi. refuse = izin Windows ditolak; finish = laporan langkah
// Administrator; late = penjaganya hilang saat ujinya dimulai; result = ujinya selesai.
function fakePrep(st) {
  const cards = [
    { id: '{11111111-2222-3333-4444-555555555555}', name: 'Ethernet', dev: 'Kartu Kabel Uji', wired: true, up: true, wake: 'off', magic: 'off', fix: true, advice: ['fast'] },
    { id: '{22222222-2222-3333-4444-555555555555}', name: 'Wi-Fi', dev: 'Kartu Nirkabel Uji', wired: false, up: true, wake: 'on', magic: 'on', fix: false, advice: ['wifi', 'fast'] },
  ];
  const wp = { facts: { cards, fast: 'on', sleep: true, timer: true }, undo: false, notes: {}, step: undefined, asked: [], tests: [], guard: { why: '', relays: ['100000000001'], guards: [{ id: '100000000001', name: 'Raspberry Pi' }] } };
  wp.finish = (changed, error, reboot) => {
    for (const c of changed) {
      if (c.what === 'fast') wp.facts.fast = c.to; else cards[0][c.what] = c.to;
      if (c.to === 'on' && c.what !== 'fast') { wp.undo = true; cards[0].fix = false; }
    }
    wp.step = { undo: false, changed, error, reboot };
  };
  wp.result = (kind, state, why) => { const at = Date.UTC(2026, 11, 17, 8) / 1000; wp.notes = { ...wp.notes, trial: undefined, last: { kind, state, why, at } }; if (state) wp.notes[kind] = { ok: state === 'ok', at, card: 'Ethernet' }; };
  st.routes = { ...st.routes, '/api/local/wakeprep': (req, res, b, json) => {
    if (req.method === 'GET') return json({ notes: wp.notes, undo: wp.undo, step: wp.step, ...(/notes=1/.test(req.url) ? {} : { facts: wp.facts }) });
    if (b.action === 'apply' || b.action === 'undo') {
      wp.asked.push(b); wp.step = undefined;
      return wp.refuse ? json({ error: 'Izin Administrator ditolak atau dibatalkan' }, 400) : json({ ok: true });
    }
    if (b.action === 'check') return json(wp.guard);
    if (b.action === 'seen') { if (wp.notes.last && wp.notes.last.why !== 'ask') delete wp.notes.last; return json({ ok: true }); }
    if (b.action === 'answer') { if (b.self) wp.result('off', 'ok'); else wp.result('off', 'fail', 'pressed'); return json({ ok: true }); }
    if (wp.noTimer && b.timer) return json({ why: 'timer' }, 409); // Windows tidak bisa memasang pengatur waktunya
    if (wp.late) { wp.guard = wp.late; return json(wp.late, 409); }
    wp.tests.push(b);
    wp.notes = { ...wp.notes, trial: { kind: b.kind }, last: undefined };
    return json({ ok: true, timer: b.kind === 'sleep' });
  }, '/api/local/settings': (req, res, b, json) => json(Object.assign(st.settings, b || {})) };
  return wp;
}
// Pengaturan › Umum dengan bagian "HP dan penjaga". api(body) = jawaban /api/local/account untuk pair / unpair.
const KODE = '0123456789abcdef0123456789abcdef', KIDS = ['aaaaaaaaaaaaaaaa', 'bbbbbbbbbbbbbbbb'];
async function openGuards(ctx, st, api = () => ({ ok: true })) {
  st.routes = { '/api/local/account': (req, res, body, json) => { const a = body && /pair/.test(body.action) && api(body); return json(a || st.acct, a && a.error ? 409 : 200); }, ...st.routes };
  const logs = [], urls = [];
  const { page } = await ctx.open(st, async (pg) => {
    await pg.clock.install({ time: new Date('2026-12-17T08:00:00Z').getTime() });
    pg.on('console', (m) => logs.push(m.text())); pg.on('request', (q) => urls.push(q.url()));
  });
  await page.click('#mainMenuBtn');
  await page.click('#mainMenu [data-go="set"]');
  await waitFor(page, () => visible(page, '#wkRow'));
  await settled(page);
  const asked = (action) => st.log.filter((x) => x.url === '/api/local/account' && x.body && x.body.action === action).map((x) => x.body);
  const rows = () => page.$$eval('#wkList [data-guard]', (l) => l.map((e) => [e.querySelector('b').textContent, ...[...e.querySelectorAll('small')].map((x) => x.textContent), [...e.querySelectorAll('button')].map((b) => b.textContent || b.title).join('+')].join(' | ')));
  const poll = async () => { await page.evaluate(() => window.shell.acctChanged()); await page.clock.runFor(300); await settled(page); }; // kabar hub: daftarnya dimuat ulang
  return { page, logs, urls, asked, rows, poll };
}
// Dicari dan diukur dalam satu langkah di halaman. page.$eval mengambil elemennya dulu, baru mengukurnya: bila dasbor
// menggambar ulang daftarnya di antara keduanya, yang terukur elemen lama yang sudah dilepas ("tidak terlihat").
const visible = (page, sel) => page.evaluate((s) => { const e = document.querySelector(s); return !!e && !e.hidden && !!(e.offsetWidth || e.offsetHeight); }, sel).catch(() => false);
// tunggu sampai cond() benar (paling lama ms): untuk hasil yang bergantung pada fetch sungguhan, bukan jeda tetap
async function waitFor(page, cond, ms = 3000) {
  for (let t = 0; t < ms && !(await cond()); t += 25) await page.waitForTimeout(25);
}
// Jendela Transfer file sudah diam: tidak ada transfer, dan kedua panel selesai dimuat. Selama dimuat ulang (sesudah
// transfer, atau saat jendelanya dibuka lagi) panel masih menampilkan daftar lama; begitu jawabannya datang, barisnya bisa
// bergeser dan pilihannya dilupakan. Jadi klik ke baris menunggu ini dulu: nama file yang sudah terlihat belum cukup.
// Kirim / Ambil yang redup: tetap bisa ditekan (untuk menyebut alasannya), jadi ditekan lewat click() dan bukan page.click()
const fmDim = (page, id) => page.$eval(id, (b) => b.disabled || b.getAttribute('aria-disabled') === 'true');
const fmPress = async (page, id) => { await page.evaluate(() => { document.getElementById('toast').textContent = ''; }); await page.$eval(id, (b) => b.click()); return page.textContent('#toast'); };
const fmIdle = (page, ms) => waitFor(page, () => page.evaluate(() => !FM.busy && !FM.L.loading && !FM.R.loading), ms);
const stored = (page) => page.evaluate(() => JSON.parse(localStorage.getItem('bd.devices') || '[]'));
// pesan 'info' dari PC itu di awal sesi; lockscreen = bisakah layar kuncinya dijangkau dari jauh (No. 22)
const hostInfo = (lockscreen) => ({
  t: 'info', host: 'PC-KANTOR', encoder: 'h264_nvenc', monitors: [{ W: 1920, H: 1080, Primary: true }],
  settings: { bitrate: 10000, fps: 60, monitor: 0, drawCursor: false, maxWidth: 0 }, audio: false,
  caps: ['privacy', 'hostmute', 'lockafter', 'secure', 'fetch'], system: false, viewOnly: false, lockscreen,
});
// Clipboard Windows tiruan di balik /api/local/clip: set() = disalin program lain di PC ini. slow = ms sebelum menjawab.
function localClip(st, text) {
  const c = { seq: 40, kind: 'text', text, extra: null, busy: false, slow: 0, posts: 0, asked: [], set(t, kind = 'text', extra = null) { Object.assign(c, { seq: c.seq + 3, kind, text: t, extra }); } };
  st.routes = Object.assign({}, st.routes, {
    '/api/local/clip': (req, res, body, json) => {
      const q = new URL(req.url, 'http://x').searchParams;
      setTimeout(() => {
        if (req.method === 'POST') {
          c.posts++;
          if (q.has('seq') && +q.get('seq') !== c.seq) return json({ seq: c.seq }, 409);
          if (c.busy) return json({ seq: c.seq }, 503);
          c.set(req.headers['content-type'] === 'image/png' ? 'PNG' : req.raw, req.headers['content-type'] === 'image/png' ? 'image' : 'text');
          return json({ seq: c.seq });
        }
        c.asked.push(q.has('peek') ? 'peek' : 'isi');
        if (q.has('peek') || +q.get('have') === c.seq && q.get('have') !== '') return json({ seq: c.seq });
        return json({ seq: c.seq, kind: c.kind, ...(c.kind === 'text' && !c.extra ? { text: c.text } : {}), ...c.extra });
      }, c.slow);
    },
  });
  return c;
}
const clipInfo = () => Object.assign(hostInfo('ok'), { caps: ['secure', 'fetch', 'clipimg', 'cliptext', 'dropto', 'pastefiles', 'early'] });
// Sisi PC remote di sesi yang sedang tersambung. Tombol dan isi clipboard yang sampai ditulis sebagai satu baris, mis. "Ctrl+ c:teks V+ V- Ctrl-".
function clipSide(page) {
  const last = (f, x) => page.evaluate(([src, y]) => { const pc = window.__pcs[window.__pcs.length - 1]; return eval('(' + src + ')')(pc.dcs, y); }, [f.toString(), x]);
  const line = (list) => list.filter((m) => m[0] === 'c' || m[0] === 'k').map((m) => (m[0] === 'c' ? 'c:' + m[1] : m[1].replace(/^Control.*/, 'Ctrl').replace(/^Shift.*/, 'Shift').replace(/^Key/, '') + (m[2] ? '+' : '-'))).join(' ');
  const side = {
    push: async (...list) => { for (const m of list) await last((dcs, y) => { dcs.ctrl.push(y); }, m); },
    ctrl: (t) => last((dcs, y) => dcs.ctrl.sent.filter((m) => m.t === y), t),
    texts: () => last((dcs) => dcs.input.sent.filter((m) => m[0] === 'c').map((m) => m[1])),
    focus: async () => { await page.evaluate(() => window.dispatchEvent(new Event('focus'))); await page.waitForTimeout(60); await page.evaluate(() => CB.q); },
    since: async () => line(await last((dcs) => dcs.input.sent.slice(window.__mark))),
    // tekan daftar tombol; hasil = yang sampai di PC itu, sesudah semuanya dilepas
    keys: async (list, paste, late = 0) => {
      await last((dcs, [l, p, ms]) => {
        window.__mark = dcs.input.sent.length;
        const drop = () => { const dt = new DataTransfer(); dt.setData('text/plain', p); window.dispatchEvent(new ClipboardEvent('paste', { clipboardData: dt, bubbles: true, cancelable: true })); };
        for (const [type, code] of l) {
          const ctrl = l.some((k) => k[1] === 'ControlLeft'), shift = l.some((k) => k[1] === 'ShiftLeft');
          window.dispatchEvent(new KeyboardEvent(type, { code, ctrlKey: ctrl, shiftKey: shift, bubbles: true, cancelable: true }));
          if (type === 'keydown' && code === 'KeyV' && typeof p === 'string') { if (ms) setTimeout(drop, ms); else drop(); }
        }
      }, [list, paste, late]);
      const end = list[list.length - 1][1];
      await waitFor(page, () => last((dcs, code) => dcs.input.sent.slice(window.__mark).some((m) => m[0] === 'k' && m[1] === code && !m[2]), end), 4000);
      return side.since();
    },
    paste: (text, late) => side.keys([['keydown', 'ControlLeft'], ['keydown', 'KeyV'], ['keyup', 'KeyV'], ['keyup', 'ControlLeft']], text, late),
  };
  return side;
}
const posts = (page) => page.evaluate(() => window.__posts);
// permintaan mode privasi yang dikirim lewat koneksi ke-n, tanpa kode pemiliknya (acak)
const privSent = (page, n) => page.evaluate((i) => window.__pcs[i].dcs.ctrl.sent.filter((m) => m.t === 'privacy').map(({ owner, ...m }) => m), n);
const failPc = (page) => page.evaluate(() => { const pc = window.__pcs[window.__pcs.length - 1]; pc.connectionState = 'failed'; pc.onconnectionstatechange(); });
// Sesi dengan jalur yang bisa mati tanpa kabar (pulse di app.js): tiap PeerConnection tiruan menerima data sampai dead = true.
// routes = jawaban layanan lokal tambahan; stuck = jalur sambungan pertama tidak pernah tersambung (dikembalikan sebelum tersambung)
async function openWatched(ctx, { password = 'rahasia', routes, stuck = 0 } = {}) {
  const before = ctx.open;
  const { page } = await openSession({ ...ctx, open: (s, f, q) => before(s, async (pg) => {
    await f(pg);
    await pg.addInitScript(() => {
      let real, n = 0;
      Object.defineProperty(window, 'BDPake', { get: () => real, set: (v) => { real = v; v.sdpMacOK = () => true;
        v.client = () => { const i = ++n; return { pake: 'pA', finish: () => ({ conf: 'cA' + i, key: new Uint8Array(16).fill(i), proved: () => true }) }; }; } });
      setInterval(() => { for (const pc of window.__pcs) if (!pc.dead && pc.connectionState !== 'new') pc.rx = (pc.rx || 0) + 1000; }, 100);
      window.RTCPeerConnection.prototype.getStats = async function () { return new Map([['T', { type: 'transport', bytesReceived: this.rx || 0 }]]); };
    });
  }, q) }, Object.assign(baseState(), { routes }), { ticket: { id: '444555666', password }, host: { reply: false, stuck }, clock: true });
  await advance(page, 1000);
  const N = netOf(page);
  await N.pake(0); await N.offer(0);
  if (stuck) return { page };
  expect(await sessionUp(page) && await page.evaluate(() => S.connected), 'sesi tiruan tidak tersambung');
  await page.evaluate(() => video.dispatchEvent(new Event('playing')));
  await advance(page, 6000);
  return { page };
}
const netOf = (page) => ({
  die: () => page.evaluate(() => { window.__pcs[window.__pcs.length - 1].dead = true; }),
  live: () => page.evaluate(() => { window.__pcs[window.__pcs.length - 1].dead = false; }),
  dials: () => page.evaluate(() => window.__ws.length),
  ws: (i) => page.evaluate((n) => { const w = window.__ws[n]; return { state: w.readyState, sent: w.sent.map((m) => m.t).filter((t) => t !== 'ice' && t !== 'answer'), mac: (w.sent.find((m) => m.t === 'pake-ok') || {}).mac }; }, i),
  pake: async (i) => { await page.evaluate((n) => { if (S.auth && S.auth.mode === 'ask') return; window.__ws[n].push({ t: 'pake', pake: 'pB', conf: 'cB' }); }, i); await advance(page, 500); },
  offer: async (i) => { await page.evaluate((n) => window.__ws[n].push({ t: 'offer', sdp: 'v=0 offer-tiruan', mac: 'x' }), i); await advance(page, 500); },
  note: () => page.evaluate(() => { const w = document.querySelector('#waiting'); return w.hidden ? '' : w.firstChild.textContent; }),
});
// bar sesi: bagian yang bertumpuk atau keluar layar
const barClash = (page) => page.evaluate(() => {
  const seen = (e) => e.checkVisibility() && e.getBoundingClientRect().width > 0;
  const list = [...document.querySelectorAll('#hostName, #badge, #privBadge, #bar .sb-right > button, #bar .sb-win button')].filter(seen);
  const r = list.map((e) => [e.id || e.className, e.getBoundingClientRect()]).sort((a, b) => a[1].left - b[1].left);
  const out = r.filter(([, x]) => x.left < -1 || x.right > innerWidth + 1).map(([n]) => n + ' keluar layar');
  for (let i = 1; i < r.length; i++) if (r[i][1].left < r[i - 1][1].right - 1) out.push(r[i - 1][0] + ' x ' + r[i][0]);
  return out;
});
function expect(cond, msg) { if (!cond) throw new Error(msg); }
// Alat warna untuk dijalankan di dalam halaman (dikirim sebagai teks ke page.evaluate): rgba() menerima warna CSS apa
// pun (rgb(), #hex, color(srgb ...), hasil color-mix) lewat kanvas; lum() dan ratio() mengikuti rumus kontras WCAG.
// Panggil eval()-nya sebelum `await` pertama: di halaman ber-CSP (/admin) DevTools hanya mengizinkan eval() selama
// bagian sinkron panggilan page.evaluate itu; sesudahnya CSP menolaknya dengan EvalError.
const COLOR_SRC = String(function colorTools() {
  const cv = document.createElement('canvas'); cv.width = cv.height = 1;
  const cx = cv.getContext('2d', { willReadFrequently: true });
  const memo = new Map();
  const rgba = (c) => {
    if (memo.has(c)) return memo.get(c);
    cx.clearRect(0, 0, 1, 1); cx.fillStyle = c; cx.fillRect(0, 0, 1, 1);
    const d = cx.getImageData(0, 0, 1, 1).data, v = [d[0], d[1], d[2], d[3] / 255];
    memo.set(c, v); return v;
  };
  const lum = (c) => { const f = (v) => { v /= 255; return v <= 0.03928 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4; }; return 0.2126 * f(c[0]) + 0.7152 * f(c[1]) + 0.0722 * f(c[2]); };
  const over = (top, bot) => { const a = top[3]; return [0, 1, 2].map((i) => top[i] * a + bot[i] * (1 - a)).concat(1); };
  const ratio = (a, b) => { const x = lum(a), y = lum(b); return (Math.max(x, y) + 0.05) / (Math.min(x, y) + 0.05); };
  return { rgba, lum, over, ratio };
});
// Audit kontras (tema): tiap teks yang terlihat di dalam `rootSel` dibandingkan dengan latar efektifnya, yaitu latar
// leluhur terdekat yang tidak tembus pandang (lapisan semi-transparan digabung). Dilewati: teks di atas gradien,
// kontrol nonaktif, dan elemen yang sengaja dipudarkan (opacity < 1). Hasilnya daftar teks yang kontrasnya di bawah
// `min`: menangkap "tulisan gelap di atas latar gelap" setelah tema diganti. unhide = tampilkan dulu semua bagian
// yang tersembunyi di dalam root (catatan, panel tab lain, menu) supaya ikut diperiksa, lalu kembalikan.
// Yang dinilai keadaan akhirnya, jadi hasilnya sama kapan pun audit ini dipanggil: transisi CSS yang sedang berjalan
// (hover, saklar, #adDiag yang selesai memuat) langsung diselesaikan, bukan ditunggu, dan :hover mengikuti tata letak
// terakhir. Pengukurannya sendiri tanpa await: tidak ada transisi baru yang sempat mulai di tengahnya.
async function contrastIssues(page, rootSel, min, unhide = false) {
  return page.evaluate(async ({ rootSel, min, unhide, src }) => {
    const { rgba, over, ratio } = eval('(' + src + ')')();
    const settle = () => { // berulang: warna akhir induknya bisa memulai transisi di anak yang mewarisinya
      for (let i = 0; i < 50; i++) {
        const run = document.getAnimations().filter((a) => a instanceof CSSTransition);
        if (!run.length) return;
        run.forEach((a) => a.finish());
      }
      throw new Error('transisi CSS di halaman tidak habis-habis');
    };
    settle();
    // Bila tata letak bergeser di bawah mouse yang diam, Chromium baru memperbarui :hover pada frame berikutnya. Animasi
    // kosong ini selesai paling cepat di frame kedua, juga di halaman berjam tiruan (rAF di sana bukan frame sungguhan).
    await document.documentElement.animate(null, 1).finished;
    function backdrop(el) { // null = tidak bisa dihitung (gradien di jalurnya)
      const layers = [];
      for (let e = el; e; e = e.parentElement) {
        const cs = getComputedStyle(e);
        if (cs.backgroundImage.includes('gradient')) return null;
        const c = rgba(cs.backgroundColor);
        if (c[3] > 0) { layers.push(c); if (c[3] >= 0.999) break; }
      }
      let base = layers.length && layers[layers.length - 1][3] >= 0.999 ? layers.pop() : [255, 255, 255, 1];
      while (layers.length) base = over(layers.pop(), base);
      return base;
    }
    const dimmed = (el) => { for (let e = el; e; e = e.parentElement) if (parseFloat(getComputedStyle(e).opacity) < 1) return true; return false; };
    const name = (el) => el.tagName.toLowerCase() + (el.id ? '#' + el.id : el.classList.length ? '.' + [...el.classList].join('.') : '');
    const where = (el) => { const p = []; for (let e = el, i = 0; e && e !== document.body && i < 3; e = e.parentElement, i++) p.unshift(name(e)); return p.join(' > '); };
    const out = new Map();
    const check = (el, text) => {
      if (!el.checkVisibility({ checkVisibilityCSS: true, visibilityProperty: true }) || el.closest(':disabled, [aria-disabled="true"]') || dimmed(el)) return;
      const bg = backdrop(el); if (!bg) return;
      let fg = rgba(getComputedStyle(el).color); if (fg[3] < 0.999) fg = over(fg, bg);
      const r = ratio(fg, bg);
      if (r < min && !out.has(where(el))) out.set(where(el), where(el) + ' "' + text.trim().slice(0, 20) + '" ' + r.toFixed(2));
    };
    const undo = [];
    for (const root of document.querySelectorAll(rootSel)) {
      if (unhide) {
        for (const e of root.querySelectorAll('[hidden]')) { e.hidden = false; undo.push(() => { e.hidden = true; }); }
        for (const e of root.querySelectorAll('.pop:not(.show)')) { e.classList.add('show'); undo.push(() => e.classList.remove('show')); }
      }
      settle();
      const tw = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
      for (let n = tw.nextNode(); n; n = tw.nextNode()) {
        const el = n.parentElement;
        if (!n.nodeValue.trim() || !el || el.closest('svg, script, style, option')) continue;
        const rg = document.createRange(); rg.selectNodeContents(n);
        const b = rg.getBoundingClientRect();
        if (b.width >= 1 && b.height >= 1) check(el, n.nodeValue);
      }
      for (const el of root.querySelectorAll('input:not([type=checkbox]):not([type=radio]), select, textarea')) if (el.offsetWidth) check(el, el.value || el.placeholder || el.tagName);
    }
    undo.forEach((f) => f());
    return [...out.values()];
  }, { rootSel, min, unhide, src: COLOR_SRC });
}
// Pasangan warna palet yang memang dipakai sebagai teks di atas latar (shell.css): teks biasa, aksen sebagai teks,
// pil / catatan status, galat. Diperiksa langsung dari token di `scopeSel`, jadi keadaan yang tidak sedang tampil
// (mis. catatan peringatan, pil "Sedang diremote") ikut terjaga. min = [teks, teks paling pudar (--ink4)].
const PALETTE_PAIRS = [
  ['--ink', '--bg'], ['--ink', '--bg2'], ['--ink', '--bg3'], ['--ink', '--aksen-bg'],
  ['--ink2', '--bg'], ['--ink2', '--bg2'], ['--ink2', '--bg3'], ['--ink3', '--bg'], ['--ink3', '--bg2'],
  ['--aksen-ink', '--bg'], ['--aksen-ink', '--bg2'], ['--aksen-ink', '--aksen-bg'],
  ['--ok', '--bg'], ['--ok', '--bg2'], ['--warn', '--warn-bg'], ['--warn', '--bg'], ['--bad', '--bad-bg'], ['--bad', '--bg'], ['--bad', '--bg2'],
  ['--ink4', '--bg'], ['--ink4', '--bg2'],
];
function paletteIssues(page, scopeSel, min) {
  return page.evaluate(({ scopeSel, min, pairs, src }) => {
    const { rgba, ratio } = eval('(' + src + ')')();
    const cs = getComputedStyle(document.querySelector(scopeSel));
    const out = [];
    for (const [fg, bg] of pairs) {
      const a = cs.getPropertyValue(fg).trim(), b = cs.getPropertyValue(bg).trim();
      if (!a || !b) { out.push(scopeSel + ': token ' + (a ? bg : fg) + ' tidak ada'); continue; }
      const r = ratio(rgba(a), rgba(b)), need = fg === '--ink4' ? min[1] : min[0];
      if (r < need) out.push(scopeSel + ': ' + fg + ' ' + a + ' di atas ' + bg + ' ' + b + ' = ' + r.toFixed(2) + ' (minimal ' + need + ')');
    }
    return out;
  }, { scopeSel, min, pairs: PALETTE_PAIRS, src: COLOR_SRC });
}
// Tema diganti dari jendela lain (dokumen lain ber-origin sama; di sini iframe), seperti dasbor <-> jendela sesi.
// Hasilnya jumlah animasi warna (CSS transition) yang berjalan tepat setelah halaman ini berganti tema: harus 0,
// karena semua warna pindah serentak (theme.js memasang kelas theme-swap). -1 = tema tidak berganti.
function themeFromOtherWindow(page, value) {
  return page.evaluate(async (v) => {
    const root = document.documentElement, before = root.dataset.theme;
    const f = document.createElement('iframe'); f.src = '/style.css'; f.hidden = true;
    const loaded = new Promise((r) => { f.onload = r; });
    document.body.append(f); await loaded;
    f.contentWindow.localStorage.setItem('bd.theme', v);
    f.remove();
    for (let i = 0; i < 400 && root.dataset.theme === before; i++) await new Promise((r) => setTimeout(r, 5));
    if (root.dataset.theme === before) return -1;
    return document.getAnimations().filter((a) => a instanceof CSSTransition).length;
  }, value);
}
// Kartu PC tanpa wallpaper (#previewPh): luminans tiap warna gradien latarnya (0 = hitam, 1 = putih) dan kontras
// huruf awalnya terhadap warna latar yang paling dekat dengannya.
async function phLook(page) {
  // ikonnya baru tampil setelah permintaan wallpaper PC itu dijawab "tidak ada"
  await waitFor(page, () => page.evaluate(() => !document.querySelector('#previewImg[src]')));
  return page.$eval('#preview .ph', (e, src) => {
    const { rgba, lum, ratio } = eval('(' + src + ')')();
    const cs = getComputedStyle(e), bg = rgba(getComputedStyle(e.closest('.preview')).backgroundColor), ink = rgba(cs.color);
    const r3 = (v) => Math.round(v * 1000) / 1000;
    return { shown: cs.visibility === 'visible' && !!e.querySelector('svg') && e.offsetWidth > 0, bg: r3(lum(bg)), ratio: r3(ratio(ink, bg)) };
  }, COLOR_SRC);
}

// ---------- skenario ----------
const SCENARIOS = {
  // Alat ukurnya sendiri: hasil audit kontras tidak bergantung pada kapan ia dipanggil, juga di halaman ber-CSP. Dulu
  // audit menunggu transisi yang sedang berjalan (paling lama 1 detik), lalu eval()-nya ditolak CSP halaman admin, jadi
  // skenario admin gagal acak: hanya bila #adDiag kebetulan belum selesai memudar. Di sini transisinya semenit, jadi
  // pasti masih berjalan saat diukur, dan yang dilaporkan harus keadaan akhirnya.
  async 'alat uji: audit kontras menilai keadaan akhir walau transisi masih berjalan'(ctx) {
    const st = baseState();
    fakeAdminHub(st);
    const { page } = await ctx.open(st, cspWatch, 'admin');
    await waitFor(page, () => visible(page, '#adLogin'));
    const running = await page.evaluate(() => {
      document.styleSheets[0].insertRule('#ujiMouse:hover { color: #000 !important; }');
      const add = (id, from, to) => { // tulisannya di elemen anak: warna, latar, dan pudarnya dari induk
        const p = document.createElement('p'), s = document.createElement('span');
        p.id = id; s.textContent = 'Teks uji'; p.append(s);
        p.style.transition = s.style.transition = 'all 60s';
        Object.assign(p.style, { color: '#000', backgroundColor: '#fff' }, from);
        document.querySelector('.ad-login-card').append(p);
        getComputedStyle(s).color; // gaya awalnya terpasang dulu, jadi penggantiannya beranimasi
        Object.assign(p.style, to);
      };
      add('ujiJadiTerbaca', { color: '#fff' }, { color: '#000' });
      add('ujiJadiPudar', {}, { color: '#eee' });
      add('ujiLatarTerbaca', { backgroundColor: '#000' }, { backgroundColor: '#fff' });
      add('ujiLatarGelap', {}, { backgroundColor: '#111' });
      add('ujiSelesaiMemuat', { color: '#eee', opacity: '.55' }, { opacity: '1' }); // seperti #adDiag: tidak lagi pudar
      add('ujiMouse', { color: '#eee', position: 'fixed', left: '0', bottom: '0' }); // hanya terbaca saat di bawah mouse
      return document.getAnimations().filter((a) => a instanceof CSSTransition).length;
    });
    expect(running >= 5, 'transisi uji tidak berjalan: ' + running);
    await page.hover('#ujiMouse');
    await page.evaluate(() => { document.querySelector('#ujiMouse').style.bottom = '300px'; }); // bergeser dari bawah mouse
    const found = (await contrastIssues(page, '#adLogin', 3)).map((x) => (/#(uji\w+)/.exec(x) || ['', x])[1]);
    expect(found.join() === 'ujiJadiPudar,ujiLatarGelap,ujiSelesaiMemuat,ujiMouse', 'yang dilaporkan audit: ' + found.join());
    const csp = await page.evaluate(() => window.__csp);
    expect(csp.length === 0, 'pelanggaran CSP: ' + csp.join(', '));
  },

  // Mode gelap. Belum dipilih = ikut tema perangkat; bisa dipilih di Pengaturan › Umum dan di menu; pilihan diingat,
  // berlaku tanpa memuat ulang (juga bila diubah dari jendela lain), dan dikabarkan ke jendela Windows-nya. Semua layar
  // dasbor, menu, dan dialog diaudit kontrasnya di tema gelap (minimal 3) dan terang (minimal 2,3: abu paling pudar
  // di desain terang). BD_SHOT_DIR=folder menyimpan tangkapan layar tiap layar untuk diperiksa mata.
  async 'tema: mode gelap bisa dipilih, diingat, dan semua layar tetap terbaca'(ctx) {
    const st = baseState();
    const now = Date.now();
    st.devices = [{ id: '444555666', name: 'PC-KANTOR', online: true, count: 0 }, { id: '777888999', name: 'LAPTOP-RUMAH', online: false, count: 0 }];
    st.storage = { 'bd.devices': JSON.stringify([{ id: '222333444', name: 'PC-GUDANG', last: now - 3600e3, fav: true, quick: [{ name: 'Notepad', target: 'notepad.exe' }] }]) };
    st.local.sessions = 1;
    st.local.live = [{ sid: 's1', from: 'GILANG-PC (36.86.1.2)', view: false, since: now - 65000 }, { sid: 's2', from: 'HP-TEMAN', view: true, since: now - 5000 }];
    const upd = { current: '1.0.0', latest: '1.1.0', newer: true, busy: false, ready: false, progress: 0, error: '', installed: true, dev: false };
    st.routes = { '/api/local/update': (req, res, body, json) => json(upd) };
    const { page } = await ctx.open(st);
    const theme = () => page.evaluate(() => document.documentElement.dataset.theme);
    const bgOf = (sel) => page.$eval(sel, (e) => getComputedStyle(e).backgroundColor);
    const told = async () => (await posts(page)).filter((m) => m.cmd === 'theme').pop() || {};
    const pick = () => page.$eval('#setTheme', (e) => e.value);
    // color-scheme: kontrol bawaan browser (daftar pilihan <select>, scrollbar, kotak centang) ikut gelap / terang
    const scheme = () => page.evaluate(() => ['#shell', '#aboutModal'].map((s) => getComputedStyle(document.querySelector(s)).colorScheme).join(' '));
    const LIGHT = 'rgb(255, 255, 255)', DARK = 'rgb(21, 23, 26)'; // = --bg dan theme.go
    await waitFor(page, () => visible(page, '#vLive'), 6000); // ada sesi masuk: halaman "sedang dikendalikan" terbuka sendiri, sekali

    // belum dipilih, perangkat terang: terang
    expect((await theme()) === 'light' && (await bgOf('#shell')) === LIGHT && (await scheme()) === 'light light', 'awal bukan tema terang: ' + await scheme());
    let m = await told();
    expect(m.on === false && m.text === 'system', 'tema awal tidak dikabarkan ke aplikasi: ' + JSON.stringify(m));
    // perangkat pindah ke gelap: dasbor ikut tanpa dimuat ulang
    await page.emulateMedia({ colorScheme: 'dark' });
    await waitFor(page, async () => (await theme()) === 'dark');
    expect((await theme()) === 'dark' && (await bgOf('#shell')) === DARK && (await bgOf('body')) === DARK, 'tidak ikut tema gelap perangkat: ' + await bgOf('#shell'));
    expect((await scheme()) === 'dark dark', 'kontrol bawaan (daftar pilihan, scrollbar) tidak ikut gelap: ' + await scheme());
    m = await told();
    expect(m.on === true && m.text === 'system', 'tema gelap tidak dikabarkan ke aplikasi: ' + JSON.stringify(m));
    // Pengaturan › Umum › Tema: Terang, walau perangkat gelap
    await page.click('#mainMenuBtn');
    expect((await page.textContent('#menuThemeText')) === 'Mode terang' && (await page.getAttribute('#menuThemeIc', 'href')) === '#i-sun', 'menu tidak menawarkan mode terang');
    await page.click('#mainMenu [data-go="set"]');
    await waitFor(page, () => visible(page, '#setTheme'));
    expect((await pick()) === 'system' && /Mengikuti tema aplikasi di Windows \(sekarang gelap\)/.test(await page.textContent('#setThemeDesc')), 'setelan Tema awal: ' + await pick());
    await page.selectOption('#setTheme', 'light');
    expect((await theme()) === 'light' && (await bgOf('#shell')) === LIGHT, 'pilihan Terang tidak dipakai');
    expect((await page.textContent('#setThemeDesc')) === 'Dasbor dan dialog selalu terang. Jendela sesi remote selalu gelap.', 'keterangan pilihan Terang: ' + await page.textContent('#setThemeDesc'));
    expect((await page.evaluate(() => localStorage.getItem('bd.theme'))) === 'light', 'pilihan Terang tidak disimpan');
    m = await told();
    expect(m.on === false && m.text === 'light', 'pilihan Terang tidak dikabarkan: ' + JSON.stringify(m));
    // menu: Mode gelap
    await page.click('#mainMenuBtn');
    expect((await page.textContent('#menuThemeText')) === 'Mode gelap' && (await page.getAttribute('#menuThemeIc', 'href')) === '#i-moon', 'menu tidak menawarkan mode gelap');
    await page.click('#mainMenu [data-go="theme"]');
    expect((await theme()) === 'dark' && (await pick()) === 'dark', 'menu Mode gelap tidak dipakai');
    expect((await page.textContent('#setThemeDesc')) === 'Dasbor dan dialog selalu gelap. Jendela sesi remote selalu gelap.', 'keterangan pilihan Gelap: ' + await page.textContent('#setThemeDesc'));
    expect(!(await visible(page, '#mainMenu')), 'menu tidak tertutup setelah tema dipilih');
    m = await told();
    expect(m.on === true && m.text === 'dark', 'pilihan Gelap tidak dikabarkan: ' + JSON.stringify(m));
    // menu sekali lagi: balik ke terang, lalu gelap lagi (tombolnya bolak-balik, bukan "selalu gelap")
    await page.click('#mainMenuBtn');
    expect((await page.textContent('#menuThemeText')) === 'Mode terang', 'menu tidak menawarkan mode terang setelah gelap dipilih');
    await page.click('#mainMenu [data-go="theme"]');
    expect((await theme()) === 'light' && (await pick()) === 'light' && (await page.evaluate(() => localStorage.getItem('bd.theme'))) === 'light', 'menu Mode terang tidak dipakai');
    m = await told();
    expect(m.on === false && m.text === 'light', 'pilihan Terang dari menu tidak dikabarkan: ' + JSON.stringify(m));
    await page.click('#mainMenuBtn');
    await page.click('#mainMenu [data-go="theme"]');
    expect((await theme()) === 'dark' && (await page.evaluate(() => localStorage.getItem('bd.theme'))) === 'dark', 'menu tidak kembali ke mode gelap');
    // dibuka lagi saat perangkat terang: pilihan Gelap tetap, dan dipasang di <head> sebelum halaman digambar
    await page.emulateMedia({ colorScheme: 'light' });
    await reload(page);
    await waitFor(page, () => visible(page, '#shell'));
    expect((await theme()) === 'dark' && (await bgOf('#shell')) === DARK, 'pilihan Gelap tidak diingat setelah dibuka lagi');
    expect(await page.evaluate(() => { const t = document.querySelector('head > script[src="theme.js"]'); return !!t && !t.async && !t.defer; }), 'theme.js tidak dimuat di <head>, jadi dasbor gelap sempat tampil terang');
    m = await told();
    expect(m.on === true && m.text === 'dark', 'tema tersimpan tidak dikabarkan saat dibuka: ' + JSON.stringify(m));

    // ---- semua layar tetap terbaca: sekali di gelap, sekali di terang ----
    const shotDir = process.env.BD_SHOT_DIR;
    const bad = [], seen = new Set(); // elemen yang sama (mis. sidebar) cukup dilaporkan sekali, di layar pertama ia terlihat
    async function look(tag, name, root, min, unhide) {
      const add = (x, note) => { if (!seen.has(tag + x)) { seen.add(tag + x); bad.push(tag + ' / ' + name + note + ': ' + x); } };
      for (const x of await contrastIssues(page, root, min, false)) add(x, '');
      if (shotDir) await page.screenshot({ path: path.join(shotDir, tag + '-' + name + '.png') });
      if (unhide) for (const x of await contrastIssues(page, root, min, true)) add(x, ' (semua bagian)');
    }
    async function walk(tag, min) {
      await page.click('#navLive');
      await waitFor(page, () => visible(page, '#vLive'));
      await look(tag, 'sedang-dikendalikan', '#shell', min, true);
      await page.click('#shell .nav-item[data-view="all"]');
      await waitFor(page, () => visible(page, '#vDevice'));
      await page.click('#shell .dev-item >> nth=0');
      await look(tag, 'perangkat', '#shell', min, true);
      await page.click('#devMenuBtn');
      await look(tag, 'menu-perangkat', '#shell', min, false);
      await page.keyboard.press('Escape');
      for (const v of ['start', 'fav']) {
        await page.click('#shell .nav-item[data-view="' + v + '"]');
        await look(tag, 'tampilan-' + v, '#shell', min, true);
      }
      await page.click('#mainMenuBtn');
      await look(tag, 'menu', '#shell', min, false);
      await page.click('#mainMenu [data-go="me"]');
      await waitFor(page, () => visible(page, '#vMe'));
      await look(tag, 'pc-ini', '#shell', min, true);
      await page.click('#mainMenuBtn');
      await page.click('#mainMenu [data-go="set"]');
      await waitFor(page, () => visible(page, '#setTheme'));
      for (const t of ['umum', 'aman', 'kbd', 'net']) {
        await page.click('#vSet [data-tab="' + t + '"]');
        await look(tag, 'pengaturan-' + t, '#shell', min, t === 'umum');
      }
      await page.click('#sideAcct');
      await look(tag, 'menu-akun', '#shell', min, false);
      await page.keyboard.press('Escape');
      // dialog: tiap dialog ditampilkan apa adanya (isi tetapnya), satu per satu
      for (const id of await page.$$eval('.modal', (ms) => ms.map((x) => x.id))) {
        await page.evaluate((i) => { document.getElementById(i).hidden = false; }, id);
        await look(tag, 'dialog-' + id, '#' + id, min, true);
        await page.evaluate((i) => { document.getElementById(i).hidden = true; }, id);
      }
      await page.evaluate(() => toast('Disimpan', 'Urungkan', () => {}, 60000));
      await look(tag, 'toast', '#toast', min, false);
      await page.evaluate(() => { document.querySelector('#toast').hidden = true; });
    }
    await walk('gelap', 3);
    expect((await theme()) === 'dark', 'tema berubah sendiri selama dipakai');
    // palet: halaman, menu, dan dialog (dua terakhir satu tingkat lebih terang); toast tidak menyatu dengan halaman
    for (const sc of ['#shell', '#mainMenu', '#aboutModal .modal-box']) bad.push(...(await paletteIssues(page, sc, [4.5, 3])).map((x) => 'gelap / palet ' + x));
    expect((await bgOf('#mainMenu')) === 'rgb(30, 33, 37)' && (await bgOf('#aboutModal .modal-box')) === 'rgb(30, 33, 37)', 'menu / dialog tidak lebih terang dari halaman: ' + await bgOf('#mainMenu'));
    await page.evaluate(() => toast('Disimpan'));
    expect((await bgOf('#toast')) === 'rgb(45, 49, 55)', 'toast di tema gelap: ' + await bgOf('#toast'));
    await page.evaluate(() => { document.querySelector('#toast').hidden = true; });
    // kartu PC tanpa wallpaper: huruf awalnya terang di atas latar gelap (gradien, tidak ikut audit di atas)
    await page.click('#shell .nav-item[data-view="all"]');
    await page.click('#shell .dev-item >> nth=0');
    let ph = await phLook(page);
    expect(ph.shown && ph.bg < 0.05 && ph.ratio >= 1.3, 'kartu tanpa wallpaper di tema gelap (latar harus gelap, ikon terlihat): ' + JSON.stringify(ph));
    // Ikuti Windows lagi (perangkat terang): terang, pilihan tersimpan dihapus
    await page.click('#mainMenuBtn');
    await page.click('#mainMenu [data-go="set"]');
    await page.click('#vSet [data-tab="umum"]'); // tab terakhir yang dibuka diingat
    await waitFor(page, () => visible(page, '#setTheme'));
    await page.selectOption('#setTheme', 'system');
    expect((await theme()) === 'light' && (await page.evaluate(() => localStorage.getItem('bd.theme'))) === null, 'Ikuti Windows tidak menghapus pilihan');
    m = await told();
    expect(m.on === false && m.text === 'system', 'Ikuti Windows tidak dikabarkan: ' + JSON.stringify(m));
    await walk('terang', 2.3);
    for (const sc of ['#shell', '#mainMenu', '#aboutModal .modal-box']) bad.push(...(await paletteIssues(page, sc, [4.2, 2.3])).map((x) => 'terang / palet ' + x));
    expect((await bgOf('#mainMenu')) === LIGHT && (await bgOf('#aboutModal .modal-box')) === LIGHT, 'menu / dialog di tema terang: ' + await bgOf('#mainMenu'));
    expect(!bad.length, 'teks sulit dibaca:\n        ' + bad.join('\n        '));
    await page.click('#shell .nav-item[data-view="all"]');
    await page.click('#shell .dev-item >> nth=0');
    ph = await phLook(page);
    expect(ph.shown && ph.bg > 0.8 && ph.ratio >= 1.3, 'kartu tanpa wallpaper di tema terang (latar harus terang, ikon terlihat): ' + JSON.stringify(ph));

    // tema diubah dari jendela lain: dasbor ini langsung ikut, semua warna serentak (tanpa animasi per tombol)
    const anim = await themeFromOtherWindow(page, 'dark');
    expect((await theme()) === 'dark' && (await bgOf('#shell')) === DARK && (await pick()) === 'dark', 'tema dari jendela lain tidak diikuti');
    expect(anim === 0, 'warna tidak berganti serentak: ' + anim + ' animasi masih berjalan setelah tema berganti');
    m = await told();
    expect(m.on === true && m.text === 'dark', 'tema dari jendela lain tidak dikabarkan ke aplikasi: ' + JSON.stringify(m));
  },

  // Halaman di browser biasa / HP tidak punya setelan tema: ia mengikuti tema perangkat, juga saat perangkat berganti
  // tema ketika halaman sedang terbuka, dan tetap terbaca di keduanya (lebar desktop dan HP). Tidak ada yang dikabarkan
  // ke aplikasi (ini bukan jendela aplikasi), tidak ada yang disimpan, dan API lokal tidak disentuh.
  async 'tema: halaman browser dan HP ikut tema perangkat'(ctx) {
    const st = baseState();
    st.browser = true;
    st.storage = { 'bd.recent': JSON.stringify([{ id: '444555666', name: 'PC-KANTOR', t: 1 }, { id: '777888999', name: '', t: 0 }]) };
    const { page } = await ctx.open(st, async (pg) => { await pg.emulateMedia({ colorScheme: 'dark' }); }, '?web=1');
    const shotDir = process.env.BD_SHOT_DIR;
    const theme = () => page.evaluate(() => document.documentElement.dataset.theme);
    const bgOf = (sel) => page.$eval(sel, (e) => getComputedStyle(e).backgroundColor);
    const LIGHT = 'rgb(255, 255, 255)', DARK = 'rgb(21, 23, 26)'; // = --bg dan theme.go
    expect(await visible(page, '#home') && !(await visible(page, '#shell')), 'halaman browser tidak tampil');
    expect((await theme()) === 'dark' && (await bgOf('#home')) === DARK && (await bgOf('body')) === DARK, 'halaman browser tidak gelap di perangkat bertema gelap: ' + await bgOf('#home'));
    expect((await page.$eval('#go', (e) => getComputedStyle(e).backgroundColor)) === 'rgb(29, 91, 216)', 'tombol Sambungkan kehilangan warnanya');
    await page.fill('#fid', '12'); // pesan galat di bawah form ikut diperiksa
    await page.fill('#fpw', 'x');
    await page.click('#go');
    expect((await page.textContent('#status')) === 'ID tidak valid', 'galat tidak tampil di bawah form');
    const bad = [];
    async function look(tag, min) {
      for (const vp of [{ n: 'desktop', width: 1200, height: 780 }, { n: 'hp', width: 390, height: 844 }]) {
        await page.setViewportSize({ width: vp.width, height: vp.height });
        for (const x of await contrastIssues(page, '#home', min, false)) bad.push(tag + ' / ' + vp.n + ': ' + x);
        if (shotDir) await page.screenshot({ path: path.join(shotDir, tag + '-browser-' + vp.n + '.png') });
      }
      await page.setViewportSize({ width: 1200, height: 780 });
    }
    await look('gelap', 3);
    await page.emulateMedia({ colorScheme: 'light' }); // perangkat pindah ke terang selagi halaman terbuka
    await waitFor(page, async () => (await theme()) === 'light');
    expect((await theme()) === 'light' && (await bgOf('#home')) === LIGHT && (await bgOf('body')) === LIGHT, 'halaman browser tidak ikut kembali terang: ' + await bgOf('#home'));
    await look('terang', 2.3);
    expect(!bad.length, 'teks sulit dibaca:\n        ' + bad.join('\n        '));
    expect((await page.evaluate(() => localStorage.getItem('bd.theme'))) === null, 'halaman browser menyimpan pilihan tema');
    expect(!(await posts(page)).length, 'halaman browser mengirim pesan ke aplikasi: ' + JSON.stringify(await posts(page)));
    expect(!(st.tokless || []).length, 'browser memanggil API lokal: ' + JSON.stringify(st.tokless));
  },

  // Situs hub di browser: dasbor aplikasi dengan akun lewat API hub (webhub.js)
  async 'situs hub: masuk, dasbor, sambung, ganti password, keluar'(ctx) {
    const st = baseState();
    st.browser = true;
    let tok = 'tok-web', auth = '', logout = 0, changed = null, answer = null;
    const authed = (req) => req.headers.authorization === 'Bearer ' + tok;
    const guard = (f) => (req, res, b, json) => (authed(req) ? f(req, res, b, json) : json({ error: 'x' }, 401));
    st.routes = {
      '/api/account/me': guard((req, res, b, json) => json({ email: 'gilang@contoh.id' })),
      '/api/account/login': (req, res, b, json) => (b.password === auth ? json({ email: b.email, token: tok }) : json({ error: 'Email atau password salah' }, 401)),
      '/api/account/logout': (req, res, b, json) => { logout++; json({ ok: true }); },
      '/api/account/password': guard((req, res, b, json) => { changed = b; tok = 'tok-baru'; answer = () => json({ email: 'gilang@contoh.id', token: tok }); }),
      '/api/account/wallpaper': guard((req, res) => { res.writeHead(404); res.end(); }),
      '/api/account/devices': guard((req, res, b, json) => json({ devices: [
        { id: '777888999', name: 'PC-MATI', online: false, count: 0, last: 1 }, { id: '444555666', name: '<b>PC-KANTOR</b>', online: true, count: 0, last: 1 }] })),
    };
    const shotDir = process.env.BD_SHOT_DIR;
    const { page } = await ctx.open(st, async (pg) => {
      await pg.addInitScript(() => { // hub tiruan: catat pesan connect, lalu tolak seperti PC dengan kunci akun lama
        window.__ws = [];
        window.WebSocket = class { constructor() { this.readyState = 1; setTimeout(() => this.onopen && this.onopen(), 10); }
          send(m) { m = JSON.parse(m); window.__ws.push(m); if (m.t === 'connect') setTimeout(() => this.onmessage && this.onmessage({ data: JSON.stringify({ t: 'reject', reason: 'acct-bad' }) }), 20); }
          close() { this.readyState = 3; } };
      });
    }, '?web=1');
    const shot = async (n) => {
      if (!shotDir) return;
      for (const [k, w, h] of [['desktop', 1200, 780], ['hp', 390, 844]]) {
        await page.setViewportSize({ width: w, height: h }); await page.waitForTimeout(150);
        await page.screenshot({ path: path.join(shotDir, 'situs-' + n + '-' + k + '.png') });
      }
      await page.setViewportSize({ width: 1200, height: 780 });
    };
    // tidak ada yang keluar dari layar HP
    const fits = async (n) => {
      await page.setViewportSize({ width: 360, height: 740 });
      const bad = await page.evaluate(() => {
        const r = [...document.querySelectorAll('#titlebar button, .view:not([hidden]) button, #authModal:not([hidden]) :is(button, input)')].filter((e) => e.offsetParent)
          .map((e) => [e.id || e.textContent.trim(), e.getBoundingClientRect()]);
        const out = r.filter(([, b]) => b.right > innerWidth + 1 || b.left < -1).map(([t]) => t);
        const bar = [...document.querySelectorAll('#titlebar .nav-item, #sideAcct, #mainMenuBtn')].filter((e) => e.offsetParent).map((e) => e.getBoundingClientRect());
        for (let i = 1; i < bar.length; i++) if (bar[i].left < bar[i - 1].right - 1) out.push('title bar bertumpuk');
        return out;
      });
      await page.setViewportSize({ width: 1200, height: 780 });
      expect(!bad.length, n + ': keluar dari layar HP: ' + bad.join(', '));
    };
    await waitFor(page, () => visible(page, '#authModal'));
    expect(await visible(page, '#authModal') && await visible(page, '#helloShow') && !(await page.isVisible('#titlebar')) && !(await visible(page, '#home')), 'halaman login tidak tampil, atau masih dengan baris atas');
    await shot('login'); await fits('login');
    // menu ☰ sebelum masuk akun ada di Mulai Sesi: tiap isinya bisa diklik (pilihan bahasa, mode gelap, bantuan)
    await page.click('#authById'); await waitFor(page, () => visible(page, '#vStart'));
    expect(!(await visible(page, '#authModal')) && !(await visible(page, '#hello')) && await page.isVisible('#titlebar'), 'halaman login masih ada di Mulai Sesi');
    for (const width of [1200, 390]) {
      await page.setViewportSize({ width, height: 780 });
      await page.click('#mainMenuBtn');
      const items = await page.evaluate(() => [...document.querySelectorAll('#mainMenu :is(button, a)')].filter((e) => e.checkVisibility()).map((e) => { const r = e.getBoundingClientRect(); return [e.textContent.trim(), e.contains(document.elementFromPoint(r.x + r.width / 2, r.y + r.height / 2))]; }));
      expect(items.length >= 4 && items.every((x) => x[1]), 'menu sebelum masuk akun tertutup, ' + width + ' px: ' + JSON.stringify(items));
      await page.keyboard.press('Escape');
      expect(!(await visible(page, '#mainMenu')) && await visible(page, '#vStart'), 'Esc tidak hanya menutup menunya');
    }
    await page.setViewportSize({ width: 1200, height: 780 });
    await page.click('#sideAcct'); await waitFor(page, () => visible(page, '#authModal'));
    expect(!(await page.locator('#shell .main').isVisible()), 'dasbor di belakang halaman login masih ada');
    auth = await page.evaluate(() => BDAcctAuth.auth('gilang@contoh.id', 'password-akun-uji'));
    await page.fill('#authEmail', 'Gilang@Contoh.id'); await page.fill('#authPw', 'salah-sekali');
    await page.click('#authGo');
    await waitFor(page, async () => (await page.textContent('#authErr')) === 'Email atau password salah');
    expect((await page.textContent('#authErr')) === 'Email atau password salah', 'galat login tidak tampil');
    await page.fill('#authPw', 'password-akun-uji');
    await page.click('#authGo');
    await waitFor(page, async () => (await page.$$('#devList .dev-item')).length === 2);
    expect(!(await visible(page, '#authModal')) && (await page.textContent('#devName')) === '<b>PC-KANTOR</b>', 'dasbor tidak terbuka setelah masuk');
    expect(!JSON.stringify(st.log).includes('password-akun-uji'), 'password asli terkirim ke hub');
    expect(await page.evaluate(() => !localStorage.getItem('bd.webacct') && !!sessionStorage.getItem('bd.webacct')), 'sesi tanpa "Tetap masuk" tersimpan permanen');
    for (const s of ['.nav-item[data-view="me"]', '[data-win="min"]', '#devActions [data-act="terminal"]', '#svcBanner', '#diagBanner', '#updBanner']) expect(!(await visible(page, s)), s + ' hanya untuk aplikasi Windows');
    await page.waitForTimeout(4200); // toast hilang
    await shot('dasbor'); await fits('dasbor');
    await page.click('#mainMenuBtn'); expect(await visible(page, '#mainMenu a'), 'tautan unduh tidak ada'); await shot('menu'); await page.keyboard.press('Escape');
    await page.click('#devActions [data-act="go"]');
    await waitFor(page, () => visible(page, '#pwModal'));
    const c = (await page.evaluate(() => window.__ws)).find((m) => m.t === 'connect');
    expect(c && c.id === '444555666' && c.mode === 'acct' && c.pake.length === 130 && !c.password, 'permintaan sambung salah: ' + JSON.stringify(c));
    // PC tujuan menampilkan browser dan perangkatnya, bukan hanya alamat IP
    expect(/^(Chrome|Browser) di \w+$/.test(c.name), 'nama browser tidak dikirim: ' + c.name);
    const W = 'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/159.0.0.0 Safari/537.36';
    const names = await page.evaluate((l) => l.map((n) => browserName(n)), [{ userAgent: W }, { userAgent: W, brave: {} }, { userAgent: W + ' Edg/159.0.0.0' }, { userAgent: W + ' OPR/120.0.0.0' },
      { userAgent: 'Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:150.0) Gecko/20100101 Firefox/150.0' },
      { userAgent: 'Mozilla/5.0 (Linux; Android 10; K) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/159.0.0.0 Mobile Safari/537.36' },
      { userAgent: 'Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Mobile/15E148 Safari/604.1' },
      { userAgent: 'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Safari/605.1.15', maxTouchPoints: 5 }, { userAgent: '' }]);
    expect(names.join() === 'Chrome di Windows,Brave di Windows,Edge di Windows,Opera di Windows,Firefox di Windows,Chrome di Android,Safari di iPhone,Safari di iPad,Browser', 'nama browser: ' + names.join());
    expect((await page.textContent('#pwErr')).startsWith('Kunci akun di PC itu berbeda') && !(await visible(page, '#pwRemember')), 'dialog password PC salah');
    await page.fill('#pwInput', 'pw-pc'); await page.click('#pwForm .primary');
    await waitFor(page, async () => (await page.evaluate(() => window.__ws)).filter((m) => m.t === 'connect').length === 2);
    expect((await page.evaluate(() => window.__ws)).filter((m) => m.t === 'connect')[1].mode === 'pw', 'jalan ke password PC tidak dipakai');
    await page.waitForTimeout(200); await page.keyboard.press('Escape');
    // sesi berjalan di tab yang sama, lalu kembali ke dasbor
    await page.evaluate(() => { S.id = '444555666'; onConnected(); hook('connected', S.id, 'PC-KANTOR'); });
    expect(await visible(page, '#session') && !(await visible(page, '#shell')), 'layar sesi tidak menggantikan dasbor');
    await page.evaluate(() => endSession('Sambungan ke PC itu terputus'));
    expect(!(await visible(page, '#session')) && await visible(page, '#shell') && !(await visible(page, '#home')), 'dasbor tidak kembali setelah sesi');
    expect((await page.textContent('body')).includes('Sambungan ke PC itu terputus') && !(await page.isDisabled('#preview')), 'alasan putus tidak dikabarkan atau dasbor macet');
    // Mulai Sesi: galat tampil di form dan tombolnya hidup lagi
    await page.click('.nav-item[data-view="start"]'); await shot('mulai'); await fits('mulai');
    await page.fill('#stTarget', '12'); await page.fill('#stPass', 'x'); await page.click('#stForm .go');
    await waitFor(page, async () => (await page.textContent('#stStatus')) === 'ID tidak valid');
    expect((await page.textContent('#stStatus')) === 'ID tidak valid' && !(await page.isDisabled('#stForm .go')), 'form Mulai Sesi macet');
    // ganti password akun dari situs
    await page.click('#sideAcct'); await page.click('#acctPwBtn');
    await page.fill('#acpwOld', 'password-akun-uji'); await page.fill('#acpwNew', 'password-baru-uji'); await page.fill('#acpwNew2', 'password-baru-uji');
    await page.click('#acpwGo');
    // daftar PC diperbarui selagi jawabannya ditunggu: token lama sudah ditolak hub, tetapi sesi ini tidak berakhir
    await waitFor(page, () => !!answer);
    const n = st.log.length; await page.evaluate(() => window.shell.acctChanged());
    await waitFor(page, () => st.log.slice(n).some((x) => x.url.startsWith('/api/account/devices')));
    await page.waitForTimeout(200);
    expect(!(await visible(page, '#authModal')), 'login terbuka di tengah ganti password');
    answer();
    await waitFor(page, async () => !(await visible(page, '#acpwModal')));
    expect(!(await visible(page, '#authModal')) && changed && changed.password === auth && changed.new === await page.evaluate(() => BDAcctAuth.auth('gilang@contoh.id', 'password-baru-uji')), 'ganti password salah: ' + JSON.stringify(changed));
    expect(await page.evaluate(() => BDAcctAuth.device('gilang@contoh.id', 'password-baru-uji').then((k) => JSON.parse(sessionStorage.getItem('bd.webacct')).key === k)), 'kunci perangkat tidak ikut berganti');
    // token dicabut di tempat lain: kembali ke login
    tok = 'dicabut';
    await waitFor(page, () => visible(page, '#authModal'), 8000);
    expect((await page.textContent('#authErr')) === 'Sesi berakhir, silakan masuk lagi', 'sesi berakhir tidak dikabarkan');
    tok = 'tok-web';
    await page.fill('#authPw', 'password-akun-uji'); await page.check('#authKeep'); await page.click('#authGo');
    await waitFor(page, async () => (await page.$$('#devList .dev-item')).length === 2);
    expect(await page.evaluate(() => !!localStorage.getItem('bd.webacct')), '"Tetap masuk" tidak menyimpan sesi');
    // overlay privasi yang diubahnya, dengan fotonya, tidak tinggal di browser itu untuk pemakai berikutnya
    const overlays = () => page.evaluate(async () => [localStorage.getItem('bd.overlay') !== null || Overlay.own().length > 0, (await indexedDB.databases()).some((d) => d.name === 'fargrip-overlay')].join());
    await page.evaluate(async () => Overlay.put({ id: 'own-uji', title: 'Foto', sub: '', bg: '#000000', fg: '#FFFFFF', pic: await Overlay.keepPic(new Blob([new Uint8Array([1, 2, 3])])) }));
    expect((await overlays()) === 'true,true', 'overlay-nya tidak tersimpan selama tetap masuk: ' + (await overlays()));
    await page.click('#sideAcct'); await page.click('#acctLogout');
    await waitFor(page, () => visible(page, '#authModal'));
    await waitFor(page, async () => (await overlays()) === 'false,false');
    expect(logout === 1 && await page.evaluate(() => !sessionStorage.getItem('bd.webacct') && !localStorage.getItem('bd.webacct')), 'keluar tidak membersihkan sesi');
    expect(!(st.tokless || []).length, 'situs hub memanggil API lokal: ' + (st.tokless || []).join(', '));
  },

  // Browser tidak bisa mengirim sinyal menyala sendiri: diperiksa dulu di hub, dikirim lewat penjaga sesudah disetujui
  async 'situs hub: menyalakan PC lewat penjaga'(ctx) {
    const st = baseState();
    st.browser = true;
    let see = { net: 'none', relays: [], relayed: 0, macs: ['aa:bb:cc:dd:ee:ff'] }, hit = see;
    const asked = [];
    st.routes = {
      '/api/account/me': (req, res, b, json) => json({ email: 'a@contoh.id' }),
      '/api/account/wallpaper': (req, res) => { res.writeHead(404); res.end(); },
      '/api/account/devices': (req, res, b, json) => json({ devices: [
        { id: '444555666', name: 'PC-KANTOR', online: false, count: 0, last: 1, wake: true }, { id: '777888999', name: 'PC-RUMAH', online: true, count: 0, last: 1 }] }),
      '/api/account/wake': (req, res, b, json) => { asked.push(req.method); json(req.method === 'GET' ? see : hit); },
    };
    const { page } = await ctx.open(st, async (pg) => {
      await pg.addInitScript(() => localStorage.setItem('bd.webacct', JSON.stringify({ email: 'a@contoh.id', token: 't', key: '00'.repeat(32) })));
    }, '?web=1');
    await waitFor(page, async () => (await page.$$('#devList .dev-item')).length === 2);
    await page.click('#devList .dev-item[title^="PC-KANTOR"]');
    const ask = () => page.click('#devActions [data-act="go"]');
    const said = (re) => waitFor(page, async () => re.test(await page.textContent('#toast')));
    await ask(); await said(/^Tidak ada penjaga yang menyala/);
    expect(/^Tidak ada penjaga yang menyala/.test(await page.textContent('#toast')) && !(await visible(page, '#cfModal')), 'tanpa penjaga: ' + await page.textContent('#toast'));
    // belum pasti satu jaringan: ditanyakan dulu
    see = { net: 'unknown', relays: ['777888999'], relayed: 1, macs: ['aa:bb:cc:dd:ee:ff'] };
    await ask(); await waitFor(page, () => visible(page, '#cfModal'));
    const plan = await page.textContent('#cfText');
    expect(asked.join() === 'GET,GET', 'sinyal dikirim sebelum disetujui: ' + asked.join());
    expect(/lewat PC-RUMAH/.test(plan) && !/PC ini|aa:bb/.test(plan), 'dialog salah untuk browser: ' + plan);
    await page.click('#cfModal [data-close]');
    // pasti satu jaringan: langsung dikirim, dan yang tidak memastikan disebut
    asked.length = 0;
    see = { net: 'same', relays: ['777888999'], relayed: 1, macs: ['aa:bb:cc:dd:ee:ff'] }; hit = { ...see, relays: [], relayed: 0 };
    await ask(); await said(/tidak memastikan/);
    expect(!(await visible(page, '#cfModal')) && asked.join() === 'GET,POST', 'ditanyakan padahal pasti: ' + asked.join());
    expect((await page.textContent('#devState')).startsWith('Offline'), 'sinyal yang tidak pasti ikut dihitung');
    hit = see;
    await ask();
    await waitFor(page, async () => (await page.textContent('#devState')).startsWith('Menyalakan') && (await page.textContent('#toast')).includes('dikirim ke')); // hitungannya mulai sebelum hub menjawab
    expect((await page.textContent('#toast')) === 'Sinyal menyala dikirim ke PC-KANTOR lewat PC-RUMAH.', 'pesan: ' + await page.textContent('#toast'));
    expect(asked.join() === 'GET,POST,GET,POST', 'urutan permintaan: ' + asked.join());
  },

  // Browser di PC yang juga ada di daftar: ditanya sekali sebelum menyambung, lalu PC itu tidak bisa diremote dari sini.
  async 'situs hub: browser tidak meremote PC-nya sendiri'(ctx) {
    const st = baseState();
    st.browser = true;
    const dev = (id, name, near) => ({ id, name, online: true, count: 0, last: 1, near });
    st.routes = {
      '/api/account/me': (req, res, b, json) => json({ email: 'a@contoh.id' }),
      '/api/account/wallpaper': (req, res) => { res.writeHead(404); res.end(); },
      '/api/account/devices': (req, res, b, json) => json({ devices: [dev('111222333', 'RUMAH', true), dev('444555666', 'SEBELAH', true), dev('777888999', 'JAUH', false)] }),
    };
    const { page } = await ctx.open(st, async (pg) => {
      await pg.addInitScript(() => {
        Object.defineProperty(navigator, 'userAgent', { get: () => 'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/159.0.0.0 Safari/537.36' });
        if (!localStorage.getItem('bd.webacct')) localStorage.setItem('bd.webacct', JSON.stringify({ email: 'a@contoh.id', token: 't', key: '00'.repeat(32) }));
        window.__ws = [];
        window.WebSocket = class { constructor() { this.readyState = 1; setTimeout(() => this.onopen && this.onopen(), 10); }
          send(m) { m = JSON.parse(m); if (m.t === 'connect') { window.__ws.push(m.id); setTimeout(() => this.onmessage && this.onmessage({ data: JSON.stringify({ t: 'error', reason: 'offline' }) }), 20); } }
          close() { this.readyState = 3; } };
      });
    }, '?web=1');
    const sent = () => page.evaluate(() => window.__ws.join());
    const pick = (n) => page.click('#devList .dev-item:has-text("' + n + '")');
    const idle = () => waitFor(page, async () => !(await page.isDisabled('#preview')));
    await waitFor(page, async () => (await page.$$('#devList .dev-item')).length === 3);
    // jaringan lain: langsung, tanpa pertanyaan
    await pick('JAUH'); await page.click('#devActions [data-act="go"]');
    await waitFor(page, async () => (await sent()) === '777888999');
    expect((await sent()) === '777888999' && !(await visible(page, '#selfModal')), 'PC di jaringan lain ikut ditanya');
    await idle();
    // satu jaringan, bukan PC ini: ditanya sekali lalu tersambung
    await pick('SEBELAH'); await page.click('#devActions [data-act="go"]');
    await waitFor(page, () => visible(page, '#selfModal'));
    expect((await sent()) === '777888999' && (await page.textContent('#selfTitle')) === 'Kamu sedang memakai SEBELAH?', 'tersambung sebelum dijawab');
    if (process.env.BD_SHOT_DIR) await page.screenshot({ path: path.join(process.env.BD_SHOT_DIR, 'self-tanya.png') });
    await page.click('#selfNo');
    await waitFor(page, async () => (await sent()) === '777888999,444555666');
    await idle(); await page.click('#devActions [data-act="go"]');
    await waitFor(page, async () => (await sent()) === '777888999,444555666,444555666');
    expect((await sent()) === '777888999,444555666,444555666' && !(await visible(page, '#selfModal')), 'pertanyaan diulang: ' + await sent());
    await idle();
    // PC ini: tidak tersambung, tombolnya mati, juga setelah dimuat ulang dan lewat Mulai Sesi
    await pick('RUMAH'); await page.click('#devActions [data-act="go"]');
    await waitFor(page, () => visible(page, '#selfModal')); await page.click('#selfYes');
    expect(await page.isDisabled('#preview') && await page.isDisabled('#devActions [data-act="go"]'), 'PC ini masih bisa disambungkan');
    await page.reload();
    await waitFor(page, async () => (await page.$$('#devList .dev-item')).length === 3);
    const last = await page.$eval('#devList .dev-item:last-child', (b) => b.innerText.replace(/\s+/g, ' '));
    expect(/RUMAH.*PC ini/.test(last), 'PC ini tidak ditandai di daftar: ' + last);
    await pick('RUMAH'); expect(await page.isDisabled('#preview'), 'tanda PC ini hilang setelah dimuat ulang');
    if (process.env.BD_SHOT_DIR) { await page.waitForTimeout(200); await page.screenshot({ path: path.join(process.env.BD_SHOT_DIR, 'self-kartu.png') }); }
    await page.click('.nav-item[data-view="start"]');
    await page.fill('#stTarget', '111222333'); await page.fill('#stPass', 'x'); await page.click('#stForm .go');
    await page.waitForTimeout(300);
    expect((await sent()) === '' && /Kamu sedang memakai RUMAH/.test(await page.textContent('#toast')) && !(await page.isDisabled('#stForm .go')), 'Mulai Sesi meremote PC ini');
    // salah jawab: bisa diubah lewat menu
    await page.evaluate(() => document.querySelector('#devList .dev-item:last-child').click());
    await page.click('#devMenuBtn'); await page.click('#devMenu button:has-text("Bukan PC yang saya pakai")');
    await page.click('#devActions [data-act="go"]');
    await waitFor(page, async () => (await sent()) === '111222333');
    expect((await sent()) === '111222333', 'tanda PC ini tidak bisa dibatalkan');
  },

  // Brave dengan Shields: navigator.keyboard kosong, jadi caranya ditunjukkan. Tab lama memuat ulang dirinya saat hub
  // menyajikan versi web baru, tetapi tidak saat orang sedang mengetik.
  async 'situs hub: petunjuk Brave dan versi baru dimuat sendiri'(ctx) {
    const st = baseState();
    st.browser = true;
    let web = 'v1';
    st.routes = {
      '/api/version': (req, res, b, json) => json({ hub: '0.3.0', latest: null, web }),
      '/api/account/me': (req, res, b, json) => json({ email: 'a@contoh.id' }),
      '/api/account/wallpaper': (req, res) => { res.writeHead(404); res.end(); },
      '/api/account/devices': (req, res, b, json) => json({ devices: [{ id: '444555666', name: 'KANTOR', online: true, count: 0, last: 1 }] }),
    };
    const { page } = await ctx.open(st, async (pg) => {
      await pg.addInitScript(() => {
        Object.defineProperty(navigator, 'brave', { value: {} });
        Object.defineProperty(navigator, 'keyboard', { value: localStorage.getItem('uji.shields') === 'off' ? { lock: async () => {} } : null });
        localStorage.setItem('uji.muat', String(Number(localStorage.getItem('uji.muat') || 0) + 1));
        if (!sessionStorage.getItem('bd.webacct')) sessionStorage.setItem('bd.webacct', JSON.stringify({ email: 'a@contoh.id', token: 't', key: '00'.repeat(32) }));
      });
    }, '?web=1');
    const loads = () => page.evaluate(() => Number(localStorage.getItem('uji.muat'))).catch(() => 0);
    const tick = () => page.evaluate(() => { document.dispatchEvent(new Event('visibilitychange')); });
    await waitFor(page, () => visible(page, '#keyBanner'));
    expect(await visible(page, '#keyBanner') && /ikon singa/.test(await page.textContent('#keyBanner')), 'petunjuk Shields tidak tampil di Brave');
    if (process.env.BD_SHOT_DIR) { await page.waitForTimeout(300); await page.screenshot({ path: path.join(process.env.BD_SHOT_DIR, 'brave-petunjuk.png') }); }
    await page.evaluate(() => webKeys());
    expect(/matikan Shields/.test(await page.textContent('#toast')), 'pesan saat tersambung di Brave: ' + await page.textContent('#toast'));
    // versi sama: tidak dimuat ulang
    await tick(); await page.waitForTimeout(300);
    const n = await loads();
    // versi baru saat mengetik: ditunda
    await page.click('.nav-item[data-view="start"]'); await page.fill('#stTarget', '123');
    web = 'v2'; await tick(); await page.waitForTimeout(400);
    expect(await loads() === n && (await page.inputValue('#stTarget')) === '123', 'halaman dimuat ulang saat orang mengetik');
    await page.fill('#stTarget', '');
    await page.evaluate(() => localStorage.setItem('uji.shields', 'off'));
    await tick();
    await waitFor(page, async () => (await loads()) === n + 1);
    await waitFor(page, async () => (await page.$$('#devList .dev-item')).length === 1);
    expect(await loads() === n + 1 && !(await visible(page, '#authModal')), 'versi baru tidak dimuat sendiri atau login hilang');
    expect(!(await visible(page, '#keyBanner')), 'petunjuk masih tampil setelah Shields dimatikan');
  },

  // Jendela sesi remote selalu gelap, apa pun temanya (isinya layar PC lain); hanya dialognya yang ikut tema, juga saat
  // tema diganti dari dasbor selagi sesi berjalan. Ke aplikasi ia selalu meminta bingkai gelap dan tidak pernah ikut
  // mengabarkan pilihan tema (itu urusan dasbor: kalau ikut, pilihan tersimpan bisa tertimpa).
  async 'tema: jendela sesi tetap gelap, dialognya ikut tema'(ctx) {
    const st = baseState();
    st.storage = { 'bd.theme': 'light' };
    const { page } = await openSession(ctx, st);
    await waitFor(page, () => sessionUp(page));
    await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), hostInfo('ok'));
    const shotDir = process.env.BD_SHOT_DIR;
    const theme = () => page.evaluate(() => document.documentElement.dataset.theme);
    const bgOf = (sel) => page.$eval(sel, (e) => getComputedStyle(e).backgroundColor);
    const told = async () => (await posts(page)).filter((m) => m.cmd === 'theme');
    const sessionDark = async () => (await visible(page, '#session')) && (await bgOf('body')) === 'rgb(21, 23, 26)' && (await bgOf('#session')) === 'rgb(0, 0, 0)'
      && !(await page.evaluate(() => document.body.classList.contains('dash')));
    const openPriv = async () => {
      await page.click('#ccBtn');
      await page.click('#bSec');
      await waitFor(page, () => visible(page, '#secModal'));
      expect(await visible(page, '#secModal') && (await page.$$('#privGrid .priv-card')).length === 19, 'jendela Keamanan tidak terbuka');
    };
    const bad = [];
    // tema terang: sesi tetap gelap, dialognya terang
    expect((await theme()) === 'light' && await sessionDark(), 'jendela sesi tidak gelap di tema terang: body ' + await bgOf('body'));
    await openPriv();
    expect((await bgOf('#secModal .modal-box')) === 'rgb(255, 255, 255)', 'dialog sesi di tema terang: ' + await bgOf('#secModal .modal-box'));
    for (const x of await contrastIssues(page, '#secModal', 2.3, true)) bad.push('terang: ' + x);
    if (shotDir) await page.screenshot({ path: path.join(shotDir, 'terang-sesi-dialog.png') });
    // tema diganti di dasbor selagi dialog terbuka: dialognya langsung ikut, tombolnya tidak sempat tak terbaca
    const anim = await themeFromOtherWindow(page, 'dark');
    expect((await theme()) === 'dark' && await sessionDark(), 'jendela sesi berubah saat tema diganti: body ' + await bgOf('body'));
    expect(anim === 0, 'warna dialog tidak berganti serentak: ' + anim + ' animasi masih berjalan setelah tema berganti');
    expect((await bgOf('#secModal .modal-box')) === 'rgb(30, 33, 37)', 'dialog sesi tidak ikut tema gelap: ' + await bgOf('#secModal .modal-box'));
    for (const x of await contrastIssues(page, '#secModal', 3, true)) bad.push('gelap: ' + x);
    if (shotDir) await page.screenshot({ path: path.join(shotDir, 'gelap-sesi-dialog.png') });
    expect(!bad.length, 'teks dialog sesi sulit dibaca:\n        ' + bad.join('\n        '));
    await page.keyboard.press('Escape');
    expect(!(await visible(page, '#secModal')), 'dialog tidak tertutup');
    if (shotDir) await page.screenshot({ path: path.join(shotDir, 'gelap-sesi.png') });
    // ke aplikasi: bingkai gelap saja, tanpa pilihan tema
    const t = await told();
    expect(t.length > 0 && t.every((m) => m.on === true && m.text === undefined), 'pesan tema dari jendela sesi: ' + JSON.stringify(t));
  },

  // Dialog Masuk: tautan "Lupa password?" ada di baris tombol (kiri), sejajar dengan tombolnya, bukan menggantung di
  // bawah baris itu. Di semua mode (Masuk, Daftar, Lupa password) baris tombol adalah bagian paling bawah dialog.
  // Masuk dengan Google di situs hub: satu klik sampai daftar PC, lalu password tiap PC sekali saja di browser ini
  async 'google: situs hub, dari tombol sampai PC pertama'(ctx) {
    const { page, H, acct, modes, met } = await openGoogle(ctx);
    await must(page, () => visible(page, '#authGoogle'));
    expect((await formOrder(page)) === 'authEmail,authPw,authShow,authKeep,authGo,authForgot,authGoogle,authOtherGo', 'urutan formnya: ' + await formOrder(page));
    await page.click('#authOtherGo'); expect(await visible(page, '#authGoogle'), 'tombolnya tidak ada di Daftar');
    await page.click('#authOtherGo'); await page.click('#authForgot'); expect(!(await visible(page, '#authGoogle')), 'tombolnya tampil di Lupa password');
    await page.click('#authBack'); expect((await page.textContent('#authTitle')) === 'Masuk ke FarGrip', 'Kembali dari Lupa password: ' + await page.textContent('#authTitle'));
    await page.check('#authKeep'); await page.click('#authGoogle');
    await gList(page);
    expect(H.starts.length === 1 && H.starts[0].app === 'web' && !H.starts[0].aim && !H.starts[0].tok, 'permintaannya: ' + JSON.stringify(H.starts));
    expect(H.finishes.length === 1 && H.finishes[0].ticket === G_TICKET && !H.finishes[0].password, 'penyelesaiannya: ' + JSON.stringify(H.finishes));
    expect(!(await visible(page, '#authModal')) && !page.url().includes('#') && !page.url().includes(G_TICKET), 'halaman masuk masih ada, atau tiketnya tinggal di alamat: ' + page.url());
    const a = await acct();
    expect(a.token === 'gtok-web' && !a.key && a.email === 'gilang@contoh.id' && await page.evaluate(() => !!localStorage.getItem('bd.webacct') && !sessionStorage.getItem('bd.google')), 'yang tersimpan: ' + JSON.stringify(a));
    // PC pertama: langsung ditanya password-nya, tanpa mencoba kunci akun yang memang tidak ada
    await page.click('#devActions [data-act="go"]');
    await must(page, () => visible(page, '#pwModal'));
    expect((await modes()).length === 0 && (await page.textContent('#pwErr')) === '' && await page.isChecked('#pwRemember') && /Ingat password di perangkat ini/.test(await page.textContent('#pwForm')), 'dialog password PC-nya');
    await page.fill('#pwInput', 'rahasia-pc'); await page.click('#pwForm .primary');
    await must(page, async () => (await modes()).join() === 'pw');
    await met();
    const kept = async () => (await page.evaluate(() => JSON.stringify({ ...localStorage, ...sessionStorage })));
    const VK = /\bvk\\":/; // kunci password PC di dalam simpanan akunnya (JSON di dalam JSON)
    await must(page, async () => /pwEnc/.test(await kept()) && VK.test(await kept()));
    expect(!(await kept()).includes('rahasia-pc'), 'password PC-nya tersimpan polos');
    // sekali saja: juga sesudah halamannya dibuka lagi
    await page.click('#devActions [data-act="go"]');
    await must(page, async () => (await modes()).join() === 'pw,pw');
    await page.reload(); await gList(page);
    await page.click('#devActions [data-act="go"]');
    await must(page, async () => (await modes()).join() === 'pw');
    expect(!(await visible(page, '#pwModal')), 'password PC-nya ditanya lagi');
    // tokennya dicabut atau habis: kuncinya ikut hilang, jadi password yang diingat tidak terbaca lagi, dan ditanya sekali lagi
    await page.reload(); await gList(page);
    H.toks.delete('gtok-web'); await page.evaluate(() => window.shell.acctChanged());
    await must(page, () => visible(page, '#authGoogle'));
    expect(!VK.test(await kept()), 'kunci password PC masih tersimpan sesudah masuknya berakhir');
    H.toks.add('gtok-web'); await page.check('#authKeep'); await page.click('#authGoogle');
    await gList(page);
    await page.waitForTimeout(150); await page.click('#devActions [data-act="go"]');
    await must(page, () => visible(page, '#pwModal'));
    await page.fill('#pwInput', 'rahasia-pc'); await page.click('#pwForm .primary'); await must(page, async () => (await modes()).join() === 'pw'); await met();
    await must(page, async () => VK.test(await kept()));
    // keluar dengan sengaja: tidak ada yang tertinggal yang bisa dibuka
    await page.reload(); await gList(page);
    await page.click('#sideAcct'); await page.click('#acctLogout');
    await must(page, () => visible(page, '#authGoogle'));
    expect(!VK.test(await kept()) && !/pwEnc/.test(await kept()), 'password PC, atau kuncinya, masih tersimpan sesudah keluar');
    // tanpa "Tetap masuk" hanya diingat selama tab ini terbuka, dan itu yang dijanjikan kotaknya
    await page.click('#authGoogle'); await gList(page);
    await page.waitForTimeout(150); await page.click('#devActions [data-act="go"]');
    await must(page, () => visible(page, '#pwModal'));
    expect(/Ingat password selama tab ini terbuka/.test(await page.textContent('#pwForm')), 'janji kotaknya: ' + await page.textContent('#pwForm'));
  },

  async 'google: situs hub, akun baru dan akun yang sudah ada'(ctx) {
    // belum ada akunnya: ditanyakan dulu; dari Daftar, yang aturannya sudah tampil, langsung dibuat
    let { page, H, acct } = await openGoogle(ctx, { step: 'new' });
    const toast = () => page.textContent('#toast');
    await must(page, () => visible(page, '#authGoogle')); await page.click('#authGoogle');
    await must(page, async () => (await page.textContent('#authTitle')) === 'Buat akun FarGrip?');
    expect((await page.textContent('#authSub')).includes('gilang@contoh.id') && !(await visible(page, '#authEmail')) && !(await visible(page, '#authPw')) && !(await visible(page, '#authGoogle')), 'layar akun baru');
    expect(!(await acct()), 'sudah masuk sebelum disetujui');
    await page.click('#authBack'); expect((await page.textContent('#authTitle')) === 'Masuk ke FarGrip' && await visible(page, '#authEmail'), 'Kembali');
    await page.click('#authGoogle'); await must(page, async () => (await page.textContent('#authGo')) === 'Buat akun');
    await page.reload(); await must(page, async () => (await page.textContent('#authGo')) === 'Buat akun'); // dimuat ulang di tengah jalan
    await page.click('#authGo');
    await must(page, async () => (await toast()).startsWith('Akun dibuat. Kamu sudah masuk sebagai gilang@contoh.id'));
    expect(H.finishes.pop().create === '1' && (await acct()).token === 'gtok-web', 'akunnya tidak dibuat');
    ({ page, H, acct } = await openGoogle(ctx, { step: 'new' }));
    await must(page, () => visible(page, '#authGoogle')); await page.click('#authOtherGo'); await page.click('#authGoogle');
    await must(page, async () => (await toast()).startsWith('Akun dibuat'));
    expect(H.finishes.length === 1, 'ditanya lagi walau dari Daftar');
    // emailnya sudah punya akun: password akunnya sekali, dan browser ini langsung memegang kuncinya
    ({ page, H, acct } = await openGoogle(ctx, { step: 'link' }));
    await must(page, () => visible(page, '#authGoogle')); await page.check('#authKeep'); await page.click('#authGoogle');
    await must(page, async () => (await page.textContent('#authTitle')) === 'Sambungkan Google');
    await page.click('#authGo'); expect((await page.textContent('#authErr')) === 'Isi password akunnya', 'tanpa password');
    await page.fill('#authPw', 'salah-sekali'); await page.click('#authGo');
    await must(page, async () => (await page.textContent('#authErr')) === 'Email atau password salah');
    await page.fill('#authPw', 'password-akun-uji'); await page.click('#authGo');
    await must(page, async () => (await toast()).startsWith('Masuk sebagai'));
    expect((await acct()).key === H.key && !JSON.stringify(H).includes('password-akun-uji'), 'kunci akunnya, atau password asli terkirim: ' + JSON.stringify(H.finishes));
    // lupa password di sana: kode email sekaligus menyambungkan Google
    ({ page, H, acct } = await openGoogle(ctx, { step: 'link' }));
    await must(page, () => visible(page, '#authGoogle')); await page.click('#authGoogle');
    await must(page, async () => (await page.textContent('#authTitle')) === 'Sambungkan Google');
    await page.click('#authForgot'); expect((await page.inputValue('#authEmail')) === 'gilang@contoh.id', 'emailnya harus diketik lagi');
    await page.click('#authGo'); await codeStep(page); await newPwStep(page, 'password-baru-uji'); await page.click('#authGo');
    await must(page, async () => (await toast()).startsWith('Password diganti'));
    expect(!H.checks[0].flow && !H.checks[0].new && H.forgots[1].reset === 'tiket-uji' && !H.forgots[1].code && H.forgots[1].flow === G_FLOW && H.forgots[1].ticket === G_TICKET && !/Google ikut terputus/.test(await toast()), 'Google tidak ikut tersambung: ' + JSON.stringify(H.forgots));
    // akun itu memakai akun Google lain dan tidak punya password: langsung ke kode email
    ({ page, H, acct } = await openGoogle(ctx, { step: 'link' })); H.other = true;
    await must(page, () => visible(page, '#authGoogle')); await page.click('#authGoogle');
    await must(page, async () => /akun Google lain/.test(await page.textContent('#authSub')));
    expect((await page.inputValue('#authEmail')) === 'gilang@contoh.id' && (await page.textContent('#authGo')) === 'Kirim kode', 'jalan lewat kode email');
  },

  async 'google: situs hub, dibatalkan, tautan orang lain, dan hub tanpa Google'(ctx) {
    let { page, st, H, acct } = await openGoogle(ctx, { step: 'denied' });
    await must(page, () => visible(page, '#authGoogle')); await page.click('#authGoogle');
    await must(page, async () => (await page.textContent('#authErr')) === 'Masuk dengan Google dibatalkan.');
    expect(await visible(page, '#authEmail') && await visible(page, '#authGoogle') && !(await acct()), 'formnya tidak kembali');
    // tautan hasil masuk orang lain: browser ini tidak punya rahasianya, jadi hub pun tidak ditanya
    ({ page, st, H, acct } = await openGoogle(ctx));
    await must(page, () => visible(page, '#authGoogle'));
    await page.goto(page.url().replace(/#.*/, '') + '#google=' + G_TICKET); await page.reload();
    await must(page, async () => /sudah dipakai atau kedaluwarsa/.test(await page.textContent('#authErr')));
    expect(!H.finishes.length && !(await acct()) && !page.url().includes(G_TICKET), 'tiket orang lain dipakai: ' + JSON.stringify(H.finishes));
    // alamat lama hub: tombolnya membawa ke alamat umumnya, karena Google hanya kembali ke sana
    H.at = 'https://fargrip.contoh.id';
    await page.route('https://fargrip.contoh.id/**', (r) => r.fulfill({ body: 'alamat umum' }));
    await page.reload(); await must(page, () => visible(page, '#authGoogle')); await page.click('#authGoogle');
    await must(page, async () => page.url() === 'https://fargrip.contoh.id/login');
    // hub tanpa Google, di situsnya dan di aplikasi
    for (const app of [false, true]) {
      const s = baseState(); s.acct = { loggedIn: false, email: '' }; s.browser = !app;
      s.routes = { '/api/version': (req, res, b, json) => json({ hub: '0.3.0', web: 'x' }), '/api/account/me': (req, res, b, json) => json({ error: 'x' }, 401) };
      const p = (await ctx.open(s, null, app ? '?app=1' : '?web=1')).page;
      if (app) await p.click('#sideAcct');
      await must(p, () => visible(p, '#authEmail')); await p.waitForTimeout(200);
      expect(!(await visible(p, '#authG')), (app ? 'aplikasi' : 'situs') + ': tombolnya tampil');
    }
  },

  // Aplikasi Windows: browsernya terpisah, jadi di sini kodenya tampil dan keadaannya ditanyakan ke layanan lokal (googleapp.go)
  async 'google: aplikasi menunggu browser'(ctx) {
    const st = baseState(); st.acct = { loggedIn: false, email: '' };
    st.local.site = 'https://contoh.id'; st.local.hub = 'https://contoh.id';
    let now = { step: '' }; const done = [];
    st.routes = { '/api/local/account': (req, res, b, json) => {
      if (req.method === 'GET') return json({ ...st.acct, googleOn: true });
      if (!/^google/.test(b.action)) return json(st.acct);
      done.push(b);
      if (b.action === 'google') now = { step: 'wait', code: 'K7F-3QX' };
      if (b.action === 'google-stop') now = { step: '' };
      if (b.action === 'google-go') { if (b.password === 'salah') return json({ error: 'Password akun sekarang salah.' }, 401); st.acct = { loggedIn: true, email: 'gilang@contoh.id', hasKey: !!b.password, google: true, ...(b.password ? {} : { bare: true, noPw: true }) }; now = { step: 'done', ...st.acct }; }
      return json(now);
    } };
    const { page } = await ctx.open(st);
    const click = async () => { await page.click('#sideAcct'); await must(page, () => visible(page, '#authGoogle')); await page.click('#authGoogle'); await must(page, async () => (await visible(page, '#authGCode')) && now.step === 'wait'); };
    const acts = () => done.map((b) => b.action).filter((a) => a !== 'google-state').join();
    await page.click('#sideAcct'); await must(page, () => visible(page, '#authGoogle'));
    expect((await formOrder(page)) === 'Masuk,Daftar,authEmail,authPw,authShow,authGo,Batal,authForgot,authGoogle', 'urutan formnya di aplikasi: ' + await formOrder(page)); await page.click('#authGoogle');
    await must(page, async () => (await page.textContent('#authGCode')) === 'K7F-3QX');
    expect(done[0].lang === 'id' && !done[0].create && (await page.textContent('#authTitle')) === 'Masuk dengan Google' && !(await visible(page, '#authEmail')) && !(await visible(page, '.auth-tabs')), 'layar tunggunya: ' + JSON.stringify(done[0]));
    await page.click('#authGo'); await must(page, async () => (await acts()) === 'google,google-open');
    await page.click('#authModal [data-close]'); await must(page, async () => (await acts()) === 'google,google-open,google-stop');
    const n = done.length; await page.waitForTimeout(1300);
    expect(done.length === n && !(await visible(page, '#authModal')), 'masih bertanya sesudah dibatalkan');
    // belum ada akunnya
    await click(); now = { step: 'new', email: 'gilang@contoh.id' };
    await must(page, async () => (await page.textContent('#authGo')) === 'Buat akun'); expect(await visible(page, '#authRules a'), 'aturannya tidak tampil');
    await page.click('#authGo'); await must(page, async () => !(await visible(page, '#authModal')) && (await page.textContent('#acctName')) === 'gilang');
    expect(done.filter((b) => b.action === 'google-go').pop().create === '1', 'dibuat tanpa disetujui');
    // akun lama: password akunnya, salah lalu benar
    st.acct = { loggedIn: false, email: '' }; now = { step: '' }; await page.reload(); await page.waitForTimeout(300);
    await click(); now = { step: 'link', email: 'gilang@contoh.id', noPw: false };
    await must(page, () => visible(page, '#authPw')); expect(await page.evaluate(() => document.activeElement.id) === 'authPw', 'kursornya tidak di kolom password');
    await page.fill('#authPw', 'salah'); await page.click('#authGo'); await must(page, async () => /salah/.test(await page.textContent('#authErr')));
    await page.fill('#authPw', 'password-akun-uji'); await page.click('#authGo'); await must(page, async () => (await page.textContent('#acctName')) === 'gilang');
    // gagal di browser
    st.acct = { loggedIn: false, email: '' }; now = { step: '' }; await page.reload(); await page.waitForTimeout(300);
    await click(); now = { step: 'fail', error: 'Itu akun Google lain, bukan yang tersambung ke akun FarGrip ini.' };
    await must(page, async () => /akun Google lain/.test(await page.textContent('#authErr'))); expect(await visible(page, '#authEmail'), 'formnya tidak kembali');
  },

  // Akun yang masuk lewat Google: password akun dibuat atau dimasukkan belakangan, Google diputus, akun dihapus
  async 'google: password akun, putus, dan hapus akun'(ctx) {
    for (const app of [true, false]) {
      const what = app ? 'aplikasi: ' : 'situs: ', bare = { loggedIn: true, email: 'gilang@contoh.id', hasKey: false, bare: true, google: true };
      let page, posted = [], now = { step: '' }, H = null, st = null;
      const open = async (more) => {
        if (app) {
          st = baseState(); st.acct = { ...bare, ...more }; posted = [];
          st.routes = { '/api/local/account': (req, res, b, json) => {
            if (req.method === 'GET') return json({ ...st.acct, googleOn: true });
            if (b.action !== 'google-state') posted.push(b);
            if (b.action === 'google') now = { step: 'sure' }; if (b.action === 'google-stop') now = { step: '' };
            if (/^google(-stop|-state)?$/.test(b.action)) return json(now);
            if (b.password === 'salah') return json({ error: 'Password akun sekarang salah.' }, 403);
            now = { step: '' };
            st.acct = b.action === 'delete' ? { loggedIn: false, email: '' } : b.action === 'google-cut' ? { loggedIn: true, email: bare.email, hasKey: true } : { loggedIn: true, email: bare.email, hasKey: true, google: true };
            return json(st.acct);
          } };
          ({ page } = await ctx.open(st)); page.setDefaultTimeout(8000);
        } else {
          ({ page, H, st } = await openGoogle(ctx, { step: 'sure', noPw: !!more.noPw, storage: {}, acct: { email: bare.email, token: 'gtok-web', key: '' } }));
          await gList(page);
        }
        await must(page, async () => (await page.textContent('#acctPwText')) !== 'Ganti password');
      };
      const toast = () => page.textContent('#toast');
      // belum punya password akun: dipastikan lewat Google, lalu dibuat
      await open({ noPw: true });
      expect((await page.textContent('#acctPwText')) === 'Buat password akun' && !(await page.$eval('#sideAcct', (e) => e.classList.contains('warn'))), what + 'menunya, atau ditandai seperti akun versi lama');
      await page.click('#sideAcct'); expect((await visible(page, '#acctDel')) === !app && !(await visible(page, '#acctCut')), what + 'isi menu akun'); await page.click('#acctPwBtn');
      expect(await visible(page, '#acpwGoogle') && !(await visible(page, '#acpwOld')) && !(await visible(page, '#acpwNew')) && !(await visible(page, '#acpwGo')), what + 'langkah pertamanya');
      await page.click('#acpwGoogle'); await must(page, () => visible(page, '#acpwNew'));
      expect(!(await visible(page, '#acpwOld')) && !(await visible(page, '#acpwGoogle')) && !(await visible(page, '#acpwForgot')), what + 'langkah keduanya');
      await page.fill('#acpwNew', 'pendek'); await page.click('#acpwGo'); expect(/minimal 12/.test(await page.textContent('#acpwErr')), what + 'password pendek diterima');
      await page.fill('#acpwNew', 'password-akun-uji'); await page.fill('#acpwNew2', 'password-akun-uji'); await page.click('#acpwGo');
      await must(page, async () => (await toast()).startsWith('Password akun dibuat.'));
      expect((await page.textContent('#acctPwText')) === 'Ganti password', what + 'menunya sesudah punya password');
      if (app) expect(posted.find((b) => b.action === 'google').aim === 'sure' && posted.find((b) => b.action === 'password').new === 'password-akun-uji', JSON.stringify(posted));
      else expect(H.starts[0].aim === 'sure' && H.starts[0].tok === 'Bearer gtok-web' && H.passwords[0].flow === G_FLOW && H.passwords[0].new === H.auth && !H.passwords[0].password, JSON.stringify(H.passwords));
      // sudah punya di tempat lain: cukup dimasukkan
      await open({});
      expect((await page.textContent('#acctPwText')) === 'Masukkan password akun', what + 'menunya bila password akunnya sudah ada');
      await page.click('#sideAcct'); await page.click('#acctPwBtn');
      expect((await page.textContent('#acpwOldLab')) === 'Password akun' && !(await visible(page, '#acpwNew')) && await visible(page, '#acpwForgot'), what + 'dialognya');
      await page.fill('#acpwOld', 'salah'); await page.click('#acpwGo'); await must(page, async () => /salah/.test(await page.textContent('#acpwErr')));
      await page.fill('#acpwOld', 'password-akun-uji'); await page.click('#acpwGo'); await must(page, async () => (await toast()).startsWith('Password akun dimasukkan.'));
      if (!app) { const a = await page.evaluate(() => JSON.parse(sessionStorage.getItem('bd.webacct') || localStorage.getItem('bd.webacct'))); expect(a.key === H.key && a.token === 'tok-kunci' && H.logouts.join() === 'Bearer gtok-web', JSON.stringify([a, H.logouts])); }
      // putuskan Google
      if (app) { await page.click('#mainMenuBtn'); await page.click('#mainMenu [data-go="set"]'); await must(page, () => visible(page, '#setGoogleCut')); await page.click('#setGoogleCut'); } else { await page.click('#sideAcct'); await page.click('#acctCut'); }
      await page.fill('#acpwOld', 'password-akun-uji'); await page.click('#acpwGo'); await must(page, async () => (await toast()).startsWith('Google sudah diputus'));
      if (app) await must(page, async () => !(await visible(page, '#setGoogleCard'))); else expect(H.cuts[0].password === H.auth, JSON.stringify(H.cuts));
      // hapus akun tanpa password akun; yang dibatalkan membuang buktinya
      await open({ noPw: true });
      const del = async () => { if (app) { if (!(await visible(page, '#setDelAcct'))) { await page.click('#mainMenuBtn'); await page.click('#mainMenu [data-go="set"]'); } await page.click('#setDelAcct'); } else { await page.click('#sideAcct'); await page.click('#acctDel'); } };
      await del(); expect(await visible(page, '#acpwGoogle') && !(await visible(page, '#acpwOld')), what + 'hapus akun meminta password yang tidak ada');
      await page.click('#acpwGoogle'); await must(page, async () => (await visible(page, '#acpwGo')) && (await page.textContent('#acpwGo')) === 'Hapus akun');
      await page.click('#acpwModal [data-close]'); await page.waitForTimeout(150);
      if (app) expect(posted[posted.length - 1].action === 'google-stop' && !posted.some((b) => b.action === 'delete'), JSON.stringify(posted));
      await del(); await page.click('#acpwGoogle'); await must(page, async () => (await visible(page, '#acpwGo')) && (await page.textContent('#acpwGo')) === 'Hapus akun');
      await page.click('#acpwGo'); await must(page, async () => (await toast()) === 'Akun dihapus');
      if (app) expect(!posted[posted.length - 1].password, JSON.stringify(posted)); else { expect(H.deletes[0].flow === G_FLOW && !H.deletes[0].password, JSON.stringify(H.deletes)); await must(page, () => visible(page, '#authModal')); }
    }
  },

  // PC yang masuk lewat Google tanpa password akun tidak memegang kunci akun: PC lain langsung memakai password-nya
  async 'google: PC tanpa kunci akun di mata PC lain'(ctx) {
    const st = baseState();
    st.acct = { loggedIn: true, email: 'gilang@contoh.id', hasKey: true };
    st.devices = [{ id: '444555666', name: 'PC-GOOGLE', online: true, count: 0, last: 1, noKey: true, pub: 'p' }];
    const { page } = await ctx.open(st);
    await page.click('#preview');
    expect(await visible(page, '#pwModal') && (await page.textContent('#pwErr')) === '' && !(await posts(page)).some((m) => m && m.cmd === 'openSession'), 'kunci akun dicoba dulu ke PC yang tidak memegangnya');
    await page.keyboard.press('Escape');
    page.on('dialog', (d) => d.accept());
    await page.click('#devMenuBtn'); await page.click('#devMenu button:has(use[href="#i-info"])');
    await page.click('#ifRemove');
    await must(page, async () => /Password PC lain yang tersimpan di sana tidak ikut terhapus/.test(await page.textContent('#toast')));
    expect(!(await visible(page, '#rmModal')), 'ditawari mengganti password akun, padahal PC itu tidak memegang kuncinya');
    // di PC itu sendiri: pilihan yang butuh kunci akun mengatakan sebabnya
    const s2 = baseState();
    s2.acct = { loggedIn: true, email: 'gilang@contoh.id', hasKey: false, bare: true, google: true, noPw: true };
    s2.local.verify = 'acct'; s2.settings.verify = 'acct';
    const p2 = (await ctx.open(s2)).page;
    await p2.click('#mainMenuBtn'); await p2.click('#mainMenu [data-go="set"]');
    await must(p2, () => visible(p2, '#setRelayBare')); expect(!(await visible(p2, '#setRelayOld')), 'disebut akun versi lama');
    await p2.click('.nav-item[data-view="me"]');
    expect(/butuh password akun/.test(await p2.textContent('body')), 'sebab PC ini tidak bisa diremote');
  },

  // Bantuan dan Keamanan menjelaskan masuk dengan Google hanya di hub yang menerimanya
  async 'google: penjelasannya di halaman umum'(ctx) {
    for (const on of [false, true]) for (const [p, n] of [['help', 1], ['security', 1], ['privacy', 0]]) {
      const st = baseState(); fakeSite(st); st.storage = { 'bd.lang': 'id' };
      st.routes['/api/version'] = (req, res, b, json) => json({ hub: '0.3.0', web: 'x', ...(on ? { google: 'https://contoh.id' } : {}) });
      const { page } = await ctx.open(st, cspWatch, p);
      await page.waitForTimeout(150);
      const got = await page.$$eval('[data-google]', (l) => l.map((e) => e.checkVisibility()));
      expect(got.length === n && got.every((x) => x === on), p + (on ? ' dengan' : ' tanpa') + ' Google: ' + got.join());
      expect(!(await page.evaluate(() => window.__csp)).length, p + ': CSP');
    }
  },

  // Halaman /google: siapa, untuk perangkat mana, dan kodenya; tiketnya baru diserahkan sesudah disetujui
  async 'google: halaman persetujuan'(ctx) {
    const csp = /const adminCSP = ((?:"[^"]*"\s*\+?\s*)+)/.exec(goFile('reports.go'))[1].match(/"[^"]*"/g).map((x) => JSON.parse(x)).join('');
    const open = async (look, { hash = '#' + G_FLOW + '.' + G_TICKET, query = '', storage = {} } = {}) => {
      const st = baseState(); st.browser = true; st.storage = storage; const asked = [], went = [];
      const html = (req, res) => { res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8', 'Content-Security-Policy': csp }); res.end(fs.readFileSync(path.join(WEB, 'google.html'), 'utf8').replace('<html lang="id"', '<html lang="id" data-utama="en"')); };
      st.routes = { '/google': html, '/api/account/google/look': (req, res, b, json) => { asked.push(b); json(...look); },
        ['/google/' + G_FLOW]: (req, res) => { went.push('lagi'); res.end('google'); }, ['/google/' + G_FLOW + '/' + G_TICKET]: (req, res) => { went.push('kembali'); res.end('aplikasi'); } };
      const { page } = await ctx.open(st, cspWatch, 'google' + query + hash);
      return { page, asked, went };
    };
    const ok = { app: 'app', name: '<b>PC</b>-KANTOR', code: 'K7F-3QX', email: 'gilang@contoh.id', sure: false, back: '/google/' + G_FLOW + '/' + G_TICKET };
    let { page, asked, went } = await open([ok], { query: '?l=id' });
    await must(page, async () => (await page.textContent('#ggTitle')) === 'Masuk ke FarGrip?');
    expect(asked.length === 1 && asked[0].flow === G_FLOW && asked[0].ticket === G_TICKET && !asked[0].secret, JSON.stringify(asked));
    expect((await page.textContent('#ggName')) === '<b>PC</b>-KANTOR' && (await page.textContent('#ggMail')) === 'gilang@contoh.id' && (await page.textContent('#ggCode')) === 'K7F-3QX', 'yang ditampilkan');
    expect(!page.url().includes(G_TICKET) && !went.length, 'tiketnya tinggal di alamat, atau diserahkan tanpa disetujui: ' + page.url());
    expect(!(await page.evaluate(() => window.__csp)).length, 'CSP: ' + JSON.stringify(await page.evaluate(() => window.__csp)));
    const seen = await page.$eval('#ggGo', (e) => { const c = getComputedStyle(e); return [c.color, c.backgroundColor, e.getBoundingClientRect().height]; });
    expect(seen[0] === 'rgb(255, 255, 255)' && seen[1] === 'rgb(29, 91, 216)' && seen[2] >= 44, 'tombolnya: ' + seen.join());
    if (process.env.BD_SHOT_DIR) await page.screenshot({ path: path.join(process.env.BD_SHOT_DIR, 'google-setuju.png') });
    await page.evaluate(() => { document.documentElement.dataset.theme = 'dark'; }); await page.waitForTimeout(300);
    const dark = await contrastIssues(page, 'body', 4.5); expect(!dark.length, 'tema gelap: ' + dark.join('; '));
    await page.click('[data-lang="en"]'); await must(page, async () => (await page.textContent('#ggTitle')) === 'Sign in to FarGrip?'); // dimuat ulang tanpa kehilangan permintaannya
    await page.click('#ggGo'); await must(page, async () => went.join() === 'kembali');
    ({ page, went } = await open([{ ...ok, why: 'denied', error: 'Masuk dengan Google dibatalkan.', email: '' }]));
    await must(page, async () => (await page.textContent('#ggSub')) === 'Sign-in with Google was cancelled.');
    expect(!(await visible(page, '#ggFacts')), 'akun kosong ditampilkan'); await page.click('#ggGo'); await must(page, async () => went.join() === 'lagi');
    ({ page } = await open([{ error: 'x', why: 'expired' }, 410])); await must(page, async () => (await page.textContent('#ggTitle')) === 'This request has ended');
    for (const [hash, title] of [['#selesai', 'Selesai'], ['#lanjut', 'Satu langkah lagi'], ['#gagal', 'Belum berhasil'], ['#habis', 'Permintaan ini sudah berakhir'], ['', 'Permintaan ini sudah berakhir'], ['#constructor', 'Permintaan ini sudah berakhir'], ['#' + G_FLOW, 'Permintaan ini sudah berakhir']]) {
      const x = await open([ok], { hash, query: '?l=id' });
      expect((await x.page.textContent('#ggTitle')) === title && !x.asked.length && !(await visible(x.page, '#ggSlip')), hash + ': ' + (await x.page.textContent('#ggTitle')));
    }
  },

  // "Tetap masuk" menurut kotaknya saat itu, juga sesudah tombol Google sempat ditekan lalu dibatalkan
  async 'google: Tetap masuk mengikuti kotaknya'(ctx) {
    for (const keep of [true, false]) {
      const { page } = await openGoogle(ctx, { step: 'denied', noPw: false });
      await must(page, () => visible(page, '#authGoogle'));
      await page.setChecked('#authKeep', !keep); await page.click('#authGoogle');
      await must(page, async () => /dibatalkan/.test(await page.textContent('#authErr')));
      expect(await page.isChecked('#authKeep') === !keep, 'kotaknya berubah sesudah kembali dari Google');
      await page.setChecked('#authKeep', keep);
      await page.fill('#authEmail', 'gilang@contoh.id'); await page.fill('#authPw', 'password-akun-uji'); await page.click('#authGo'); await gList(page);
      const at = await page.evaluate(() => (localStorage.getItem('bd.webacct') ? 'tetap' : sessionStorage.getItem('bd.webacct') ? 'tab ini' : 'belum masuk'));
      expect(at === (keep ? 'tetap' : 'tab ini'), 'kotaknya ' + (keep ? '' : 'tidak ') + 'dicentang, masuknya: ' + at);
    }
  },

  // Beberapa tab di satu browser: yang satu tidak mengeluarkan yang lain, dan tidak menimpa simpanannya
  async 'google: beberapa tab'(ctx) {
    const { page: a, st, H } = await openGoogle(ctx, { noPw: false, tabs: true });
    const at = (p) => p.evaluate(() => (JSON.parse(localStorage.getItem('bd.webacct') || 'null') || {}).token || '');
    const tab = async () => { const p = await a.context().newPage(); p.setDefaultTimeout(8000); await p.goto(a.url().replace(/#.*/, '')); return p; };
    st.routes['/api/account/logout'] = (req, res, b, json) => { H.toks.delete((req.headers.authorization || '').replace('Bearer ', '')); json({ ok: true }); };
    await must(a, () => visible(a, '#authGoogle')); await a.check('#authKeep'); await a.click('#authGoogle'); await gList(a);
    const b = await tab(); await gList(b);
    // password akunnya dimasukkan di satu tab: token lamanya dicabut, dan tab yang lain memakai yang baru
    await a.click('#sideAcct'); await a.click('#acctPwBtn'); await a.fill('#acpwOld', 'password-akun-uji'); await a.click('#acpwGo');
    await must(a, async () => /^Password akun dimasukkan/.test(await a.textContent('#toast')));
    await b.evaluate(() => window.shell.acctChanged());
    await must(b, async () => (await b.textContent('#acctPwText')) === 'Ganti password');
    expect((await at(b)) === 'tok-kunci' && !(await visible(b, '#authModal')), 'tab lain menghapus masuknya: ' + await at(b));
    // keluar di satu tab tidak menghapus nama yang baru diberikan di tab lain
    await b.evaluate(() => { const l = JSON.parse(localStorage.getItem('bd.devices') || '[]'); localStorage.setItem('bd.devices', JSON.stringify([...l.filter((x) => x.id !== '444555666'), { id: '444555666', name: 'NAMA-BARU', own: 'gilang@contoh.id' }])); });
    await a.click('#sideAcct'); await a.click('#acctLogout'); await must(a, () => visible(a, '#authGoogle'));
    expect(/NAMA-BARU/.test(await a.evaluate(() => localStorage.getItem('bd.devices'))), 'nama PC dari tab lain hilang');
    // password PC yang diingat di tab yang tidak "tetap masuk" tidak menimpa akun lain yang tetap masuk di browser ini
    H.toks.add('gtok-web'); await a.uncheck('#authKeep'); await a.click('#authGoogle'); await gList(a);
    await a.evaluate(() => localStorage.setItem('bd.webacct', JSON.stringify({ email: 'lain@contoh.id', token: 'tok-lain', key: 'k' })));
    await a.click('#devActions [data-act="go"]'); await must(a, () => visible(a, '#pwModal')); await a.fill('#pwInput', 'rahasia-pc'); await a.click('#pwForm .primary');
    await must(a, async () => (await a.evaluate(() => window.__ws.length)) === 1); await a.evaluate(() => { S.id = '444555666'; onConnected(); hook('connected', S.id, 'PC-KANTOR'); endSession(''); });
    await must(a, async () => /"vk"/.test(await a.evaluate(() => sessionStorage.getItem('bd.webacct'))));
    expect((await at(a)) === 'tok-lain', 'akun lain di browser ini tertimpa: ' + await at(a));
  },

  // PC yang hilang masih memegang kunci akun: dari perangkat yang masuk lewat Google pun password akunnya harus sungguh diganti
  async 'google: PC hilang dikeluarkan'(ctx) {
    const { page, H, acct } = await openGoogle(ctx, { noPw: false, acct: { email: 'gilang@contoh.id', token: 'gtok-web', key: '' }, devices: [{ id: '444555666', name: 'LAPTOP', online: true, count: 0, last: 1, pub: 'p', keyOld: false }] });
    await gList(page); page.on('dialog', (d) => d.accept());
    await page.click('#devMenuBtn'); await page.click('#devMenu button:has(use[href="#i-info"])'); await page.click('#ifRemove');
    await must(page, () => visible(page, '#rmModal')); await page.click('#rmGo');
    await must(page, () => visible(page, '#acpwNew'));
    expect((await page.textContent('#acpwTitle')) === 'Ganti password akun' && await visible(page, '#acpwOld'), 'dialognya: ' + await page.textContent('#acpwTitle'));
    await page.fill('#acpwOld', 'password-akun-uji'); await page.fill('#acpwNew', 'password-baru-uji'); await page.fill('#acpwNew2', 'password-baru-uji'); await page.click('#acpwGo');
    await must(page, async () => /^Password akun diganti/.test(await page.textContent('#toast')));
    expect(H.passwords.length === 1 && H.passwords[0].password === H.auth && H.passwords[0].new && H.passwords[0].new !== H.auth && (await acct()).key && (await page.textContent('#acctPwText')) === 'Ganti password', JSON.stringify(H.passwords));
  },

  // Password akunnya dibuat di perangkat lain selagi halaman ini terbuka: menunya ikut, dan yang terlanjur membuatnya diarahkan
  async 'google: keadaan akun yang berubah di perangkat lain'(ctx) {
    const bare = { email: 'gilang@contoh.id', token: 'gtok-web', key: '' };
    let { page, st, H } = await openGoogle(ctx, { step: 'sure', noPw: true, acct: bare });
    const label = () => page.textContent('#acctPwText');
    await must(page, async () => (await label()) === 'Buat password akun');
    H.noPw = false; await page.click('#sideAcct'); await must(page, async () => (await label()) === 'Masukkan password akun');
    await page.click('#acctPwBtn'); expect((await page.textContent('#acpwTitle')) === 'Masukkan password akun', 'dialognya: ' + await page.textContent('#acpwTitle'));
    // sudah sampai di langkah kedua
    ({ page, st, H } = await openGoogle(ctx, { step: 'sure', noPw: true, acct: bare }));
    st.routes['/api/account/password'] = (req, res, b, json) => { H.passwords.push(b); json(H.late ? { error: 'Permintaan masuk itu sudah dipakai atau kedaluwarsa. Mulai lagi dari tombol Google.', why: 'expired' } : { error: 'Akun ini sudah punya password akun, dibuat di perangkat lain. Masukkan password itu.' }, H.late ? 410 : 409); };
    const second = async () => { await page.click('#acpwGoogle'); await must(page, () => visible(page, '#acpwNew')); await page.fill('#acpwNew', 'password-baru-uji'); await page.fill('#acpwNew2', 'password-baru-uji'); await page.click('#acpwGo'); };
    await must(page, async () => (await label()) === 'Buat password akun'); await page.click('#sideAcct'); await page.click('#acctPwBtn');
    // bukti dari Google yang kedaluwarsa: tombolnya ada di sana juga, dan mengulanginya jalan
    H.late = true; await second(); await must(page, async () => /kedaluwarsa/.test(await page.textContent('#acpwErr')));
    expect(await visible(page, '#acpwGoogle') && await visible(page, '#acpwNew'), 'disuruh mulai dari tombol Google yang tidak ada');
    H.late = false; H.noPw = false; await second();
    await must(page, async () => (await page.textContent('#acpwTitle')) === 'Masukkan password akun');
    expect(/baru saja dibuat di perangkat lain/.test(await page.textContent('#acpwErr')) && await visible(page, '#acpwOld') && !(await visible(page, '#acpwNew')) && !(await visible(page, '#acpwGoogle')), 'arahannya: ' + await page.textContent('#acpwErr'));
    await page.fill('#acpwOld', 'password-akun-uji'); await page.click('#acpwGo'); await must(page, async () => /^Password akun dimasukkan/.test(await page.textContent('#toast')));
    // PC yang hanya menerima kunci akun: sebabnya bukan "belum masuk akun yang sama"
    ({ page } = await openGoogle(ctx, { noPw: false, acct: bare })); await gList(page);
    await page.evaluate(() => window.shell.relay('status', '444555666', [REASONS['acct-only'], true, 'acct-only']));
    await must(page, async () => /^PC-KANTOR hanya menerima perangkat yang memegang password akun/.test(await page.textContent('#toast')));
    // "Putuskan semua sesi" di PC yang meminta password: password-nya bisa diisi
    await page.evaluate(() => {
      window.WebSocket = class { constructor() { this.readyState = 1; setTimeout(() => this.onopen(), 5); } send(m) { if (JSON.parse(m).t === 'connect') setTimeout(() => this.onmessage({ data: JSON.stringify({ t: 'reject', reason: 'need-password' }) }), 5); } close() {} };
      document.querySelector('#devKick').click();
    });
    await must(page, () => visible(page, '#pwModal')); expect((await page.textContent('#pwTitle')) === 'Putuskan semua sesi di PC-KANTOR' && await visible(page, '#pwInput'), await page.textContent('#pwTitle'));
  },

  // Jawaban yang terlambat, dan hub yang sebentar tidak menjawab
  async 'google: jawaban hub yang terlambat'(ctx) {
    // situs: dibatalkan lalu masuk dengan password selagi hub ditanya: halamannya tidak dibawa ke Google
    let { page, st, H, acct } = await openGoogle(ctx, { noPw: false }), go; const hold = () => { H.slow = new Promise((r) => { go = r; }); };
    await must(page, () => visible(page, '#authGoogle')); hold();
    await page.click('#authGoogle'); await must(page, async () => H.starts.length === 1);
    await page.fill('#authEmail', 'gilang@contoh.id'); await page.fill('#authPw', 'password-akun-uji'); await page.click('#authGo'); await gList(page);
    const url = page.url(); go(); await page.waitForTimeout(400);
    expect(page.url() === url && (await acct()).key === H.key && !(await visible(page, '#authModal')) && !(await page.evaluate(() => sessionStorage.getItem('bd.google'))), 'dibawa pergi sesudah masuk: ' + page.url());
    // dialog "Buat password akun" yang ditutup selagi hub ditanya tidak terbuka lagi sendiri
    ({ page, st, H, acct } = await openGoogle(ctx, { step: 'sure', acct: { email: 'gilang@contoh.id', token: 'gtok-web', key: '' } })); await must(page, async () => (await page.textContent('#acctPwText')) === 'Buat password akun'); hold();
    await page.click('#sideAcct'); await page.click('#acctPwBtn'); await page.click('#acpwGoogle'); await must(page, async () => H.starts.length === 1);
    await page.click('#acpwModal [data-close]'); go(); await page.waitForTimeout(400);
    expect(!(await visible(page, '#acpwModal')) && !(await visible(page, '#authModal')) && !H.finishes.length, 'dialognya kembali sendiri');
    // dibatalkan persis sebelum hub menjawab: tokennya dicabut lagi, dan tidak ada yang masuk
    ({ page, st, H, acct } = await openGoogle(ctx, { step: 'new' })); await must(page, () => visible(page, '#authGoogle')); await page.click('#authGoogle');
    await must(page, async () => (await page.textContent('#authGo')) === 'Buat akun'); H.wait = new Promise((r) => { go = r; });
    await page.click('#authGo'); await must(page, async () => H.finishes.length === 2); await page.click('#authBack'); go();
    await must(page, async () => H.logouts.join() === 'Bearer gtok-web'); expect(!(await acct()) && await visible(page, '#authEmail'), 'tetap masuk sesudah dibatalkan');
    // hub sebentar tidak menjawab: tombolnya tetap seperti terakhir diketahui, dan muncul begitu diketahui
    for (const known of ['1', '0']) {
      ({ page, st, H } = await openGoogle(ctx, { before: (pg) => pg.addInitScript((k) => { if (!localStorage.getItem('bd.googleOn')) localStorage.setItem('bd.googleOn', k); }, known) }));
      const v = st.routes['/api/version']; st.routes['/api/version'] = (req, res) => { res.writeHead(502); res.end('x'); };
      await page.evaluate((k) => localStorage.setItem('bd.googleOn', k), known); await page.reload(); await must(page, () => visible(page, '#authEmail')); await page.waitForTimeout(250);
      expect(await visible(page, '#authGoogle') === (known === '1') && await page.evaluate(() => localStorage.getItem('bd.googleOn')) === known, 'tombolnya berubah tanpa jawaban hub, dari ' + known);
      st.routes['/api/version'] = v; if (known === '0') await must(page, () => visible(page, '#authGoogle'), 8000);
    }
  },

  // Tab situsnya sendiri tidak berakhir di halaman tanpa jalan keluar, dan aplikasinya tidak dibawa ke situs
  async 'google: permintaan yang berakhir di hub'(ctx) {
    let { page, st, H } = await openGoogle(ctx);
    const html = (req, res) => { res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' }); res.end(fs.readFileSync(path.join(WEB, 'google.html'), 'utf8')); };
    const app = (req, res) => { res.writeHead(303, { Location: '/?web=1' }); res.end(); }; // alamat /login dijawab halaman yang sama; bagian '#'-nya ikut terbawa
    Object.assign(st.routes, { '/google': html, '/login': app, ['/google/' + G_FLOW]: (req, res) => { res.writeHead(303, { Location: '/google#habis' }); res.end(); } });
    await must(page, () => visible(page, '#authGoogle')); await page.click('#authGoogle');
    await must(page, async () => /sudah dipakai atau kedaluwarsa/.test(await page.textContent('#authErr')));
    expect(await visible(page, '#authGoogle') && !page.url().includes('#'), 'formnya tidak siap dicoba lagi: ' + page.url());
    // sudah masuk, lalu mundur ke halaman Google: kembali ke daftar PC-nya, tanpa galat
    st.routes['/google/' + G_FLOW] = (req, res) => { res.writeHead(303, { Location: '/?web=1#google=' + G_TICKET }); res.end(); };
    await page.click('#authGoogle'); await gList(page);
    await page.goto(new URL('/google#habis', page.url()).href); await gList(page); await page.waitForTimeout(300);
    expect(!(await visible(page, '#authModal')) && !/kedaluwarsa/.test(await page.textContent('#toast')), 'yang sudah masuk disuruh mengulang');
  },

  // Papan ketik, layar kecil, dan tema gelap
  async 'google: papan ketik, layar kecil, dan tema gelap'(ctx) {
    const mail = 'gilang.ramadhan.kusumawardhana.putra@perusahaan-nusantara.contoh.id';
    for (const lang of ['id', 'en']) {
      const small = { ...ctx, open: (st, b, q) => { st.pageOpts = { viewport: { width: 360, height: 700 } }; return ctx.open(st, b, q); } };
      const { page, H } = await openGoogle(small, { step: 'new', storage: { 'bd.lang': lang, 'bd.theme': 'dark' } }); H.mail = mail;
      await must(page, () => visible(page, '#authGoogle')); await page.click('#authGoogle'); await must(page, async () => (await page.textContent('#authSub')).includes(mail));
      const wide = await page.evaluate(() => [...document.querySelectorAll('#authModal *')].filter((e) => e.checkVisibility() && e.scrollWidth > e.clientWidth + 1 && getComputedStyle(e).display !== 'inline').map((e) => e.id || e.className));
      expect(!wide.length && await page.evaluate(() => document.documentElement.scrollWidth <= 360), lang + ': melebihi lebar layar: ' + wide.join());
      expect(!(await contrastIssues(page, '#authModal', 4.5)).length, lang + ': ' + (await contrastIssues(page, '#authModal', 4.5)).join('; '));
    }
    // tombol utamanya langsung terpilih; Enter yang ditekan berkali-kali hanya mengirim sekali
    const st = baseState(); st.acct = { loggedIn: false, email: '' }; let now = { step: '' }, sent = 0;
    st.routes = { '/api/local/account': (req, res, b, json) => {
      if (req.method === 'GET') return json({ ...st.acct, googleOn: true });
      if (b.action === 'google') now = { step: 'wait', code: 'K7F-3QX' };
      if (b.action === 'password') { sent++; return setTimeout(() => json({ error: 'Password akun sekarang salah.' }, 403), 400); }
      return json(now);
    } };
    const { page } = await ctx.open(st);
    await page.click('#sideAcct'); await must(page, () => visible(page, '#authGoogle')); await page.click('#authGoogle'); await must(page, () => visible(page, '#authGCode'));
    now = { step: 'new', email: mail }; await must(page, async () => (await page.textContent('#authGo')) === 'Buat akun');
    expect(await page.evaluate(() => document.activeElement.id) === 'authGo', 'yang terpilih: ' + await page.evaluate(() => document.activeElement.id));
    st.acct = { loggedIn: true, email: 'gilang@contoh.id', hasKey: true }; now = { step: '' }; await page.reload(); await must(page, async () => (await page.textContent('#acctPwText')) === 'Ganti password' && (await page.textContent('#acctName')) === 'gilang');
    await page.click('#sideAcct'); await page.click('#acctPwBtn'); await page.fill('#acpwOld', 'password-lama-uji'); await page.fill('#acpwNew', 'password-baru-uji'); await page.fill('#acpwNew2', 'password-baru-uji');
    for (let i = 0; i < 3; i++) await page.keyboard.press('Enter');
    await must(page, async () => /salah/.test(await page.textContent('#acpwErr'))); expect(sent === 1, 'terkirim ' + sent + ' kali');
  },

  async 'akun: dialog Masuk, Lupa password di baris tombol'(ctx) {
    const st = baseState();
    st.acct = { loggedIn: false, email: '' };
    const { page } = await ctx.open(st);
    await page.click('#sideAcct');
    await waitFor(page, () => visible(page, '#authModal'));
    const lay = () => page.evaluate(() => {
      const r = (s) => { const e = document.querySelector(s); return e.offsetWidth ? e.getBoundingClientRect() : null; };
      const row = r('#authModal .modal-row'), link = r('#authForgot'), go = r('#authGo'), no = r('#authModal .modal-row [data-close]'), em = r('#authEmail');
      const lastBlock = [...document.querySelectorAll('#authModal .modal-body > *')].filter((e) => e.offsetWidth).pop();
      return {
        last: lastBlock && lastBlock.classList.contains('modal-row'), // tidak ada yang menggantung di bawah baris tombol
        start: Math.round(go.left - em.left), order: go.right <= no.left,
        link: link && { inRow: link.top >= row.top && link.bottom <= row.bottom, right: link.left >= no.right, end: Math.round(row.right - link.right), mid: Math.round(Math.abs((link.top + link.bottom) - (go.top + go.bottom)) / 2) },
      };
    });
    let l = await lay();
    expect(l.link && l.link.inRow && l.link.right && l.link.mid <= 1 && l.link.end <= 1, 'Lupa password tidak di baris tombol: ' + JSON.stringify(l));
    expect(l.last && l.order && l.start === 0, 'baris tombol dialog Masuk: ' + JSON.stringify(l));
    await page.click('#authModal [data-auth="register"]');
    l = await lay();
    expect(!l.link && l.last && l.order && l.start === 0 && (await page.textContent('#authGo')) === 'Daftar', 'baris tombol di mode Daftar: ' + JSON.stringify(l));
    await page.click('#authModal [data-auth="login"]');
    await page.click('#authForgot'); // tautannya tetap berfungsi
    l = await lay();
    expect((await page.textContent('#authTitle')) === 'Lupa password' && (await page.textContent('#authGo')) === 'Kirim kode' && !l.link && l.last, 'mode Lupa password: ' + JSON.stringify(l));
    expect((await page.evaluate(() => document.activeElement.id)) === 'authEmail', 'fokus tidak pindah ke kolom email');
    if (process.env.BD_SHOT_DIR) {
      await page.click('#authModal [data-auth="login"]');
      await page.screenshot({ path: path.join(process.env.BD_SHOT_DIR, 'dialog-masuk.png') });
    }
  },

  // Password akun ditolak: pesannya sama untuk salah ketik, email yang tidak terdaftar, dan akun versi lama, jadi panjang
  // karena sekalian menunjuk ke "Lupa password?". Harus terbaca utuh di dalam dialog, dan tautannya bisa langsung dipakai.
  async 'akun: password ditolak menunjuk ke Lupa password'(ctx) {
    const st = baseState();
    st.acct = { loggedIn: false, email: '' };
    let tolak = '';
    st.routes = { '/api/local/account': (req, res, body, json) => {
      if (req.method !== 'POST') return json(st.acct);
      if (body.action === 'login') return json({ error: acctMsg('acctBadLogin') }, 401);
      if (body.action !== 'forgot') return json({ error: acctMsg('acctBadPw') }, 403);
      if (tolak) return json({ error: tolak }, 501);
      return json(resetReply(body) || (st.acct = { loggedIn: true, email: body.email, hasKey: true }));
    } };
    const { page } = await ctx.open(st);
    const fits = (modal, err) => page.evaluate(([modal, err]) => {
      const box = document.querySelector(modal + ' .modal-box').getBoundingClientRect(), e = document.querySelector(err), r = e.getBoundingClientRect();
      const row = document.querySelector(modal + ' .modal-row').getBoundingClientRect();
      return r.height > 0 && r.left >= box.left && r.right <= box.right && r.bottom <= row.top && row.bottom <= box.bottom && box.bottom <= innerHeight && e.scrollWidth <= e.clientWidth;
    }, [modal, err]);
    const bad = [];
    for (const theme of ['light', 'dark']) {
      await page.evaluate((t) => { document.documentElement.dataset.theme = t; }, theme);
      await page.click('#sideAcct');
      await page.fill('#authEmail', 'lama@contoh.id');
      await page.fill('#authPw', 'password-lama');
      st.log.length = 0;
      await page.click('#authGo');
      await waitFor(page, async () => (await page.textContent('#authErr')) !== '');
      expect((await page.textContent('#authErr')) === acctMsg('acctBadLogin'), 'pesan masuk ditolak: ' + await page.textContent('#authErr'));
      expect(await visible(page, '#authModal') && await fits('#authModal', '#authErr'), 'pesan masuk ditolak tidak muat di dialog (' + theme + ')');
      expect(st.log.filter((x) => x.url === '/api/local/account').length === 1, 'permintaan masuk diulang sendiri: ' + JSON.stringify(st.log));
      for (const x of await contrastIssues(page, '#authErr', 4.5)) bad.push(theme + ': ' + x);
      if (process.env.BD_SHOT_DIR) await page.screenshot({ path: path.join(process.env.BD_SHOT_DIR, 'masuk-ditolak-' + theme + '.png') });
      await page.click('#authForgot');
      expect((await page.textContent('#authTitle')) === 'Lupa password' && (await page.textContent('#authErr')) === '', 'tautan Lupa password setelah ditolak');
      expect((await page.inputValue('#authEmail')) === 'lama@contoh.id', 'email harus diketik ulang di Lupa password');
      await page.click('#authModal [data-close]');
    }
    // ganti password di PC yang masih masuk: tautannya sama
    st.acct = { loggedIn: true, email: 'lama@contoh.id', hasKey: true };
    await reload(page);
    await waitFor(page, async () => (await page.textContent('#acctName')) === 'lama');
    await page.click('#sideAcct');
    await page.click('#acctPwBtn');
    await page.fill('#acpwOld', 'password-lama');
    await page.fill('#acpwNew', 'password-baru-1');
    await page.fill('#acpwNew2', 'password-baru-1');
    await page.click('#acpwGo');
    await waitFor(page, async () => (await page.textContent('#acpwErr')) !== '');
    expect((await page.textContent('#acpwErr')) === acctMsg('acctBadPw') && await fits('#acpwModal', '#acpwErr'), 'pesan password sekarang salah: ' + await page.textContent('#acpwErr'));
    if (process.env.BD_SHOT_DIR) await page.screenshot({ path: path.join(process.env.BD_SHOT_DIR, 'ganti-password-ditolak.png') });
    const reset = async (title) => !(await visible(page, '#acpwModal')) && await visible(page, '#authModal') && (await page.textContent('#authTitle')) === title
      && (await page.inputValue('#authEmail')) === 'lama@contoh.id' && !(await visible(page, '#authModal .auth-tabs')); // email sudah terisi, tanpa tab Masuk / Daftar
    await page.click('#acpwForgot');
    expect(await reset('Lupa password'), 'Lupa password dari dialog ganti password: ' + await page.textContent('#authTitle'));
    await page.click('#authModal [data-close]');
    // PC yang masuk sejak versi lama (tanpa kunci akun): password sekarang pasti ditolak, jadi menunya langsung ke kode
    // email, dan PC ini tidak keluar dari akun sebelum password barunya jadi
    st.acct = { loggedIn: true, email: 'lama@contoh.id', hasKey: false };
    await reload(page);
    await waitFor(page, async () => (await page.textContent('#acctName')) === 'lama');
    st.log.length = 0;
    await page.click('#sideAcct');
    expect((await page.textContent('#acctPwBtn')).trim() === 'Buat password akun baru', 'menu akun di PC tanpa kunci akun: ' + await page.textContent('#acctPwBtn'));
    if (process.env.BD_SHOT_DIR) await page.screenshot({ path: path.join(process.env.BD_SHOT_DIR, 'menu-akun-lama.png') });
    await page.click('#acctPwBtn');
    expect(await reset('Buat password akun baru') && /versi lama/.test(await page.textContent('#authSub')), 'password baru dari menu akun: ' + await page.textContent('#authTitle') + ' / ' + await page.textContent('#authSub'));
    if (process.env.BD_SHOT_DIR) await page.screenshot({ path: path.join(process.env.BD_SHOT_DIR, 'password-akun-baru.png') });
    tolak = 'Server ini belum bisa mengirim email. Hubungi pengelola server.';
    await page.click('#authGo');
    await waitFor(page, async () => (await page.textContent('#authErr')) !== '');
    expect((await page.textContent('#authErr')) === tolak && (await page.textContent('#acctName')) === 'lama', 'server tanpa email: ' + await page.textContent('#authErr') + ', akun: ' + await page.textContent('#acctName'));
    tolak = '';
    await page.click('#authGo');
    await codeStep(page); await newPwStep(page, 'password-baru-1');
    if (process.env.BD_SHOT_DIR) await page.screenshot({ path: path.join(process.env.BD_SHOT_DIR, 'lupa-password-masih-masuk.png') });
    await page.click('#authGo');
    await waitFor(page, async () => !(await visible(page, '#authModal')));
    const sent = st.log.filter((x) => x.url === '/api/local/account').map((x) => x.body);
    expect(!sent.some((b) => b.action === 'logout') && sent.length === 4 && sent[2].code === '123456' && !sent[2].new && sent[3].reset === 'tiket-uji' && !sent[3].code && sent[3].new === 'password-baru-1' && sent[3].email === 'lama@contoh.id', 'permintaan lupa password: ' + JSON.stringify(sent));
    expect(!(await visible(page, '#authModal')) && (await page.textContent('#acctSub')) === 'lama@contoh.id' && (await page.textContent('#acctPwBtn')).trim() === 'Ganti password',
      'setelah password baru, akun belum punya kunci: ' + await page.textContent('#acctSub') + ', menu: ' + await page.textContent('#acctPwBtn'));
    expect(!bad.length, 'pesan masuk ditolak sulit dibaca:\n        ' + bad.join('\n        '));
  },

  // Lupa password dan Daftar meminta password baru di kolom yang tadi dipakai untuk masuk. Dulu password yang baru saja
  // ditolak tertinggal di sana, dan titik-titiknya menutupi tulisan "Password baru". Yang hanya mengisi ulangannya jadi
  // memakai password lama lagi (pada akun lama, hub pernah menerimanya dalam bentuk asli), dan yang mengetik password baru
  // menyambungnya ke yang lama. Kode dari permintaan sebelumnya juga tertinggal, jadi kode baru tidak bisa diketik.
  async 'akun: password lama tidak ikut ke kolom password baru'(ctx) {
    const st = baseState();
    st.acct = { loggedIn: false, email: '' };
    let hold = false, answer = null;
    st.routes = { '/api/local/account': (req, res, body, json) => {
      if (req.method !== 'POST') return json(st.acct);
      if (body.action === 'login') return json({ error: acctMsg('acctBadLogin') }, 401);
      if (body.code === '111111') return json({ error: 'Kode salah atau sudah kedaluwarsa', why: 'code' }, 400);
      if (body.code || body.new) return json(resetReply(body) || (st.acct = { loggedIn: true, email: body.email, hasKey: true }));
      answer = () => json({ sent: true });
      if (!hold) answer();
    } };
    const { page } = await ctx.open(st);
    // yang terlihat di dialog, urut dari atas: "tulisan kolom: isinya"
    const fields = () => page.$$eval('#authModal input:not([type="checkbox"])', (l) => l.filter((e) => e.offsetWidth).map((e) => e.closest('.fld').querySelector('small').textContent + ': ' + e.value).join(' | '));
    const SENT = 'Kode 6 angka dari email: ', FRESH = 'Password baru:  | Ulangi password: ';
    const type = async (sel, text) => { await page.click(sel); await page.keyboard.type(text); }; // seperti orang: menambah isi kolom, tidak menggantinya
    const refused = async () => {
      await page.click('#authModal [data-auth="login"]');
      await page.fill('#authEmail', 'lama@contoh.id'); await page.fill('#authPw', 'password-lama');
      await page.click('#authGo');
      await waitFor(page, async () => (await page.textContent('#authErr')) !== '');
    };
    const sendCode = async () => { await page.click('#authGo'); await waitFor(page, () => visible(page, '#authCode')); };
    await page.click('#sideAcct');
    await refused();
    await page.click('#authForgot');
    await sendCode();
    expect((await fields()) === SENT, 'kode terkirim setelah password ditolak: ' + await fields());
    if (process.env.BD_SHOT_DIR) await page.screenshot({ path: path.join(process.env.BD_SHOT_DIR, 'lupa-password-kode-terkirim.png') });
    // kode salah: yang diketik tetap ada, tinggal dibetulkan. Minta kode baru: mulai kosong lagi
    await type('#authCode', '111111');
    await page.click('#authGo');
    await waitFor(page, async () => (await page.textContent('#authErr')) !== '');
    expect((await page.textContent('#authErr')) === 'Kode salah atau sudah kedaluwarsa' && (await fields()) === SENT + '111111', 'kode salah: ' + await page.textContent('#authErr') + ' / ' + await fields());
    await page.click('#authBack'); await refused();
    await page.click('#authForgot');
    await sendCode();
    expect((await fields()) === SENT, 'minta kode sekali lagi: ' + await fields());
    await page.click('#authBack'); await refused();
    await page.click('#authModal [data-auth="register"]');
    expect((await fields()) === 'Email: lama@contoh.id | Password:  | Ulangi password: ', 'Daftar setelah password ditolak: ' + await fields());
    // sebaliknya tetap terisi: "Email ini sudah terdaftar. Silakan masuk." tinggal pindah ke Masuk
    await page.fill('#authPw', 'password-lama');
    await page.click('#authModal [data-auth="login"]');
    expect((await fields()) === 'Email: lama@contoh.id | Password: password-lama', 'dari Daftar ke Masuk: ' + await fields());
    // jawaban "kode terkirim" datang saat orangnya sudah kembali ke Masuk dan mengetik password lamanya: formnya tidak berganti sendiri
    await page.click('#authForgot');
    hold = true; answer = null;
    await page.click('#authGo');
    await waitFor(page, () => !!answer);
    await page.click('#authModal [data-auth="login"]');
    await page.fill('#authPw', 'password-lama');
    hold = false; answer(); await page.waitForTimeout(150);
    expect((await fields()) === 'Email: lama@contoh.id | Password: password-lama', 'kode terkirim saat sudah kembali ke Masuk: ' + await fields());
    await page.click('#authForgot'); await sendCode();
    await page.waitForTimeout(60); await page.keyboard.type('222222'); // fokusnya sudah di kolom kode
    await page.keyboard.press('Enter'); await waitFor(page, () => visible(page, '#authPw2'));
    expect((await fields()) === FRESH, 'langkah password barunya: ' + await fields());
    await page.keyboard.type('password-baru-1'); await type('#authPw2', 'password-baru-1');
    await page.click('#authGo');
    await waitFor(page, async () => !(await visible(page, '#authModal')));
    const last = st.log.filter((x) => x.url === '/api/local/account').pop().body;
    expect(!(await visible(page, '#authModal')) && last.reset === 'tiket-uji' && last.new === 'password-baru-1' && last.email === 'lama@contoh.id', 'password baru: ' + await page.textContent('#authErr') + ' ' + JSON.stringify(last));
    // PC yang masih masuk, dari menu akun
    for (const n of ['pertama', 'kedua']) {
      await page.click('#sideAcct'); await page.click('#acctPwBtn'); await page.click('#acpwForgot');
      await sendCode();
      expect((await fields()) === SENT, 'permintaan kode ' + n + ' dari menu akun: ' + await fields());
      await page.fill('#authCode', '111111');
      await page.click('#authModal [data-close]');
    }
  },

  // Ada update: tombol "Update" bertitik merah di title bar (tetap ada walau banner dijawab "Nanti"), klik membuka dialog
  // update; menu ikut bertitik merah. Tinggal mulai ulang: tombolnya "Mulai ulang". Sudah terbaru / build dev: tidak ada.
  async 'update: tombol Update bertitik merah di title bar'(ctx) {
    const st = baseState();
    const upd = { current: '1.0.0', latest: '1.1.0', newer: true, busy: false, ready: false, progress: 0, error: '', installed: true, dev: false };
    st.routes = { '/api/local/update': (req, res, body, json) => json(upd) };
    const { page } = await ctx.open(st);
    await waitFor(page, () => visible(page, '#tbUpd'));
    const dot = () => page.$eval('#tbUpd .red-dot', (e) => { const c = getComputedStyle(e); return c.display === 'none' ? 'tersembunyi' : c.backgroundColor; });
    expect(await visible(page, '#tbUpd') && (await page.textContent('#tbUpdText')) === 'Update', 'tombol Update tidak tampil');
    expect((await dot()) === 'rgb(192, 38, 45)', 'titik merah: ' + await dot());
    expect(/1\.1\.0 tersedia \(sekarang 1\.0\.0\)/.test(await page.getAttribute('#tbUpd', 'title')), 'keterangan tombol');
    await page.click('#updBannerLater'); // banner disembunyikan, tombol tetap, juga saat aplikasi dibuka lagi
    expect(!(await visible(page, '#updBanner')) && await visible(page, '#tbUpd'), 'tombol ikut hilang setelah "Nanti"');
    await reload(page);
    await waitFor(page, () => visible(page, '#tbUpd'));
    expect(!(await visible(page, '#updBanner')) && await visible(page, '#tbUpd') && (await dot()) === 'rgb(192, 38, 45)', 'setelah "Nanti" dan dibuka lagi, tombol hilang');
    await page.click('#tbUpd');
    await waitFor(page, () => visible(page, '#updGo'));
    expect(await visible(page, '#updGo') && (await page.textContent('#updGo')) === 'Pasang update', 'klik tombol tidak membuka dialog pemasangan');
    await page.click('#updModal [data-close]');
    await page.click('#mainMenuBtn');
    expect(await visible(page, '#menuUpdDot') && /Update tersedia \(1\.1\.0\)/.test(await page.textContent('#mainMenu [data-go="update"]')), 'menu tanpa titik merah');
    await page.keyboard.press('Escape');
    // sedang dipasang, lalu tinggal mulai ulang
    Object.assign(upd, { busy: true, progress: 40 });
    await reload(page);
    await waitFor(page, async () => (await page.textContent('#tbUpdText')) === 'Memasang 40%');
    expect(await visible(page, '#tbUpd') && (await page.textContent('#tbUpdText')) === 'Memasang 40%', 'tombol saat memasang: ' + await page.textContent('#tbUpdText'));
    Object.assign(upd, { busy: false, ready: true });
    await reload(page);
    await waitFor(page, async () => (await page.textContent('#tbUpdText')) === 'Mulai ulang');
    expect(await visible(page, '#tbUpd') && (await dot()) !== 'tersembunyi' && (await page.textContent('#tbUpdText')) === 'Mulai ulang',
      'tombol mulai ulang: ' + await page.textContent('#tbUpdText'));
    // dicek lagi dari menu dan ternyata sudah versi terbaru: tombol dan titik hilang tanpa memuat ulang
    Object.assign(upd, { newer: false, ready: false });
    await page.click('#mainMenuBtn');
    await page.click('#mainMenu [data-go="update"]');
    await waitFor(page, async () => /sudah versi terbaru/.test(await page.textContent('#updText')));
    await page.click('#updModal [data-close]');
    expect(!(await visible(page, '#tbUpd')) && (await page.$eval('#menuUpdDot', (e) => e.hidden)), 'tombol tampil padahal sudah terbaru');
    expect((await page.textContent('#menuUpdText')) === 'Cek update', 'menu tidak kembali ke "Cek update"');
    // build dev: tidak ada tombol walau hub punya versi lebih baru
    Object.assign(upd, { newer: true, dev: true });
    await reload(page);
    await page.waitForTimeout(600);
    expect(!(await visible(page, '#tbUpd')), 'tombol tampil di build dev');
  },

  // No. 4: PC yang baru masuk akun langsung muncul di dasbor PC akun lain: hub mengabari aplikasi, dan dasbor memuat ulang
  // daftar mesin akun saat itu juga, bukan menunggu cek berkala 4 detik (jam tiruan: cek berkala tidak sempat jalan).
  async 'title bar: tidak ada yang bertumpuk di jendela kecil'(ctx) {
    const st = baseState();
    st.local.sessions = 2;
    st.local.live = [{ sid: 's1', from: 'A', addr: '1.2.3.4', view: false, since: Date.now() }, { sid: 's2', from: 'B', addr: '1.2.3.5', view: true, since: Date.now() }];
    st.routes = { '/api/local/update': (req, res, b, json) => json({ current: '1.0.0', latest: '1.1.0', newer: true, busy: true, progress: 100 }) };
    const { page } = await ctx.open(st);
    await waitFor(page, () => visible(page, '#tbUpd'));
    for (const [live, upd] of [[true, true], [true, false], [false, true]]) {
      for (const w of [640, 700, 721, 800, 900, 940, 941, 1000, 1080, 1081, 1200, 1201, 1300]) {
        await page.setViewportSize({ width: w, height: 480 });
        const bad = await page.evaluate(([lv, up]) => {
          document.querySelector('#navLive').hidden = !lv; document.querySelector('#tbUpd').hidden = !up;
          const r = [...document.querySelectorAll('#titlebar button')].filter((b) => b.offsetParent && !b.closest('.pop')).map((b) => [b.textContent.trim() || b.title, b.getBoundingClientRect()]);
          const out = r.filter(([, x]) => x.right > innerWidth + 1).map(([n]) => n + ' keluar layar');
          for (let i = 1; i < r.length; i++) if (r[i][1].left < r[i - 1][1].right - 1) out.push(r[i - 1][0] + ' x ' + r[i][0]);
          return out;
        }, [live, upd]);
        expect(!bad.length, 'lebar ' + w + ' (dikendalikan ' + live + ', update ' + upd + '): ' + bad.join(', '));
      }
    }
  },

  async 'akun: perangkat baru langsung muncul'(ctx) {
    const st = baseState();
    st.devices = [{ id: '444555666', name: 'PC-KANTOR', online: true, count: 0 }];
    const t0 = new Date('2026-12-17T08:00:00Z').getTime();
    // jam sudah berhenti sebelum halaman dibuka: selama apa pun membukanya, cek berkala 4 detik hanya jalan bila dimajukan
    const { page } = await ctx.open(st, async (pg) => { await pg.clock.install({ time: t0 }); await pg.clock.pauseAt(t0 + 1000); });
    const names = () => page.$$eval('#devList .dev-item .nm b', (e) => e.map((x) => x.textContent));
    await waitFor(page, () => inAcct(page, '444555666'));
    expect(await inAcct(page, '444555666') && (await names()).includes('PC-KANTOR'), 'daftar awal mesin akun: ' + (await names()).join(','));
    st.devices.push({ id: '777888999', name: 'LAPTOP-BARU', online: true, count: 0 });
    await page.clock.runFor(1000);
    await page.waitForTimeout(100);
    expect(!(await names()).includes('LAPTOP-BARU'), 'cek berkala jalan lebih cepat dari dugaan tes');
    await page.evaluate(() => window.shell.acctChanged()); // kabar "acct-devs" dari hub, diteruskan aplikasi
    await page.evaluate(() => window.shell.acctChanged()); // kabar beruntun digabung
    await page.clock.runFor(300);
    await waitFor(page, async () => (await names()).includes('LAPTOP-BARU'), 2000);
    expect((await names()).includes('LAPTOP-BARU'), 'PC yang baru masuk akun tidak langsung muncul: ' + (await names()).join(','));
  },

  // Wake-on-LAN (BUG-10): sebelum mengirim, dialog menyebut lewat siapa sinyalnya sampai; sesudahnya kartu PC itu
  // menghitung, lalu menulis "Menyala" begitu PC itu mendaftar, atau menampilkan daftar cek setelah 3 menit.
  async 'nyalakan PC: hitungan, Menyala, lalu daftar cek'(ctx) {
    const { st, page, sent, ask, pill, go } = await openWake(ctx);
    await ask(); // penjaganya pasti satu jaringan: tidak ada yang ditanyakan
    expect(!(await visible(page, '#cfModal')) && (await sent()).length === 1, 'ditanyakan padahal pasti: ' + await page.textContent('#cfText'));
    await waitFor(page, async () => (await pill()).startsWith('Menyalakan… 0:0') && (await page.textContent('#toast')).includes('dikirim ke')); // hitungannya mulai sebelum hub menjawab
    expect((await sent()).length === 1 && (await page.textContent('#toast')).includes('dikirim ke PC-KANTOR lewat PC-RUMAH'), 'sesudah dikirim: ' + JSON.stringify(await sent()) + ' ' + await page.textContent('#toast'));
    await page.clock.runFor(42000);
    expect(/^Menyalakan… 0:[45]\d$/.test(await pill()), 'hitungan: ' + await pill());
    st.devices[0].online = true; // PC itu mendaftar ke hub
    await page.evaluate(() => window.shell.acctChanged());
    await waitFor(page, async () => { await page.clock.runFor(1000); return (await pill()) === 'Menyala'; });
    expect((await pill()) === 'Menyala' && !(await visible(page, '#devWake')), 'sesudah mendaftar: ' + await pill());
    expect((await page.textContent('#toast')).includes('PC-KANTOR sudah menyala'), 'kabar menyala: ' + await page.textContent('#toast'));
    await waitFor(page, async () => { await page.clock.runFor(20000); return (await pill()) === 'Siap'; });
    expect((await pill()) === 'Siap', '"Menyala" tidak kembali ke "Siap": ' + await pill());

    // PC itu mati lagi, dan kali ini tidak pernah menyala
    st.devices[0].online = false;
    await waitFor(page, async () => { await page.clock.runFor(4000); return OFFLINE.test(await pill()); });
    await ask(); await go();
    await waitFor(page, async () => (await pill()).startsWith('Menyalakan…'));
    await page.clock.runFor(170000);
    expect(/^Menyalakan… 2:[45]\d$/.test(await pill()) && !(await visible(page, '#devWake')), 'belum 3 menit: ' + await pill());
    await page.clock.runFor(15000);
    expect(await visible(page, '#devWake') && OFFLINE.test(await pill()), 'daftar cek tidak muncul setelah 3 menit: ' + await pill());
    const tips = await page.$$eval('#devWake li', (l) => l.map((x) => x.textContent));
    for (const w of ['Penjaga', 'BIOS', 'kartu jaringan', 'Shut down atau Sleep']) expect(tips.some((x) => x.includes(w)), 'daftar cek tanpa "' + w + '": ' + tips.join(' | '));
    for (const theme of ['light', 'dark']) {
      await page.evaluate((x) => { document.documentElement.dataset.theme = x; }, theme);
      const bad = await contrastIssues(page, '#devWake', 4.5);
      expect(!bad.length, theme + ': ' + bad.join(', '));
    }
    await page.setViewportSize({ width: 640, height: 640 });
    const over = await page.$eval('#devWake', (e) => e.scrollWidth - e.clientWidth);
    expect(over <= 0, 'daftar cek melebar keluar ' + over + 'px di jendela kecil');
    expect(!(await visible(page, '#devWakeOld')), 'daftar cek menyebut akun versi lama padahal kunci akunnya ada');
    await page.click('#devWakeRetry');
    await waitFor(page, async () => (await pill()).startsWith('Menyalakan… 0:0'));
    expect((await sent()).length === 3 && !(await visible(page, '#devWake')), '"Coba lagi" tidak memulai hitungan baru: ' + await pill());
    await page.clock.runFor(185000);
    expect(await visible(page, '#devWake'), 'daftar cek tidak muncul lagi setelah percobaan kedua');
    await page.click('#devWakeClose');
    expect(!(await visible(page, '#devWake')), 'daftar cek tidak bisa ditutup');
  },

  // Tidak pernah lagi "Sinyal menyala dikirim" begitu saja saat tidak ada yang bisa meneruskannya
  async 'nyalakan PC: jalannya disebut apa adanya'(ctx) {
    const { page, wol, sent, ask, askGo, go, pill } = await openWake(ctx);
    const txt = () => page.textContent('#cfText');
    const cases = [
      ['tanpa penjaga', { net: 'none', relays: [], relayed: 0 }, 'Tidak ada penjaga yang menyala', 'Tetap coba', 'kemungkinan besar tidak sampai'],
      ['jaringan tidak dikenal', { net: 'unknown', relays: ['777888999'], relayed: 1 }, 'Belum diketahui siapa yang satu jaringan', 'Tetap coba', 'Belum pasti'],
      ['tanpa penjaga di akun', { net: 'unknown', relays: [], relayed: 0 }, 'Tidak ada penjaga lain yang bisa membantu sekarang', 'Tetap coba', 'Belum pasti'],
      ['hub versi lama', { net: 'old', relays: [], relayed: 2, local: 0 }, 'PC ini tidak mengirim apa pun', 'Tetap coba', 'PC ini tidak mengirim apa pun'],
      ['penjaga tidak memastikan', { net: 'same', relays: ['777888999'], relayed: 1 }, '', '', 'PC-RUMAH tidak memastikan', { relays: [], relayed: 0 }],
      ['lewat PC versi lama', { net: 'unknown', relays: ['777888999'], relayed: 1 }, 'dicoba lewat PC-RUMAH', 'Tetap coba', 'lewat 1 PC lain yang masih versi lama. Belum pasti', { relays: [] }],
      ['satu jaringan', { net: 'none', relays: [], relayed: 0, here: true }, '', '', 'langsung dari PC ini'],
      ['satu jaringan, MAC tanpa tanda tangan', { net: 'none', relays: [], relayed: 0, here: true, macs: ['02:00:00:00:00:01'] }, 'PC ini satu jaringan dengan PC itu, jadi sinyal menyala dikirim langsung dari sini. Alamat kartu jaringannya (02:00:00:00:00:01) hanya menurut server', 'Nyalakan', 'langsung dari PC ini'],
      ['MAC tanpa tanda tangan', { net: 'unknown', relays: [], relayed: 0, macs: ['02:00:00:00:00:01'] }, '(02:00:00:00:00:01) hanya menurut server dan belum bisa diperiksa PC ini: PC itu memakai FarGrip versi lama, atau belum pernah online bersamaan', 'Tetap coba', 'Belum pasti'],
    ];
    // router di sana diganti selagi PC itu mati: hub hanya bisa menebak, dan dialognya mengatakan begitu. guess hanya di pemeriksaan
    const G = { net: 'none', relays: [], relayed: 0, guess: ['777888999', '123456789012'], guards: [{ id: '123456789012', name: 'Kotak Dapur' }] };
    cases.push(['dugaan', G, 'dulu PC-RUMAH dan Kotak Dapur satu jaringan dengannya. Mungkin routernya diganti selagi PC itu mati. Ini hanya dugaan', 'Tetap coba', 'lewat PC-RUMAH, yang dulu satu jaringan dengannya. Belum pasti sampai', { relays: ['777888999'], relayed: 1, guess: undefined }],
      ['dugaan, tidak memastikan', { ...G, net: 'unknown' }, 'Ini hanya dugaan', 'Tetap coba', 'PC-RUMAH dan Kotak Dapur tidak memastikan', { guess: undefined }],
      ['dugaan dan yang tidak dikenal', { ...G, net: 'unknown', relays: ['888999000'], relayed: 1 }, 'Ini hanya dugaan: sinyal bisa dicoba lewat sana, dan berhasil hanya kalau masih satu jaringan. Sinyal juga dicoba lewat 888 999 000, yang jaringannya belum diketahui', 'Tetap coba', 'lewat PC-RUMAH dan 888 999 000. Belum pasti ada yang satu jaringan', { relays: ['777888999', '888999000'], relayed: 2, guess: undefined }],
      ['dugaan tidak diperlukan', { ...G, here: true }, '', '', 'langsung dari PC ini', { guess: undefined }]);
    // tidak satu paket pun keluar dari PC ini: tidak pernah ditulis "dikirim dari PC ini"
    const mute = [
      ['tidak terkirim, satu jaringan', { net: 'none', relays: [], relayed: 0, here: true, local: 0 }, '', '', 'Sinyal menyala tidak terkirim'],
      ['tidak terkirim, tanpa penjaga', { net: 'none', relays: [], relayed: 0, local: 0 }, 'dengan "Bantu menyalakan PC lain" aktif', 'Tetap coba', 'Sinyal menyala tidak terkirim'],
      ['tidak terkirim, penjaga tidak memastikan', { net: 'same', relays: ['777888999'], relayed: 1, local: 0 }, '', '', 'PC-RUMAH tidak memastikan', { relays: [], relayed: 0 }],
      ['hub versi lama, sendirian', { net: 'old', relays: [], relayed: 0, local: 0 }, 'Perbarui server dulu', 'Tetap coba', 'server masih versi lama, dan tidak ada PC lain'],
      ['tidak terkirim, dicoba lewat PC lain', { net: 'unknown', relays: ['777888999'], relayed: 1, local: 0 }, 'Belum diketahui', 'Tetap coba', 'Sinyal dikirim lewat PC-RUMAH. Belum pasti'],
      ['tidak terkirim, ada penjaga', { net: 'same', relays: ['777888999'], relayed: 1, here: true, local: 0 }, '', '', 'dikirim ke PC-KANTOR lewat PC-RUMAH'],
    ];
    for (const [name, rep, want, btn, after, sentRep] of [...mute, ...cases]) { // sentRep = beda jawaban sesudah mengirim
      wol.rep = { here: false, local: 2, ...rep };
      wol.sent = { ...wol.rep, ...sentRep };
      const n = (await sent()).length;
      await ask();
      if (rep.guess && !rep.here) expect(await visible(page, '#cfAdd'), name + ': "Tambah penjaga" hilang');
      const asked = await visible(page, '#cfModal'); // want kosong = jalannya pasti, jadi langsung terkirim
      expect(asked === !!want && (!want || (await txt()).includes(want) && (await page.textContent('#cfGo')) === btn), name + ': ' + (asked ? await txt() + ' [' + await page.textContent('#cfGo') + ']' : 'tanpa dialog'));
      await go();
      await waitFor(page, async () => (await page.textContent('#toast')).includes(after));
      const s = await sent(), b = s[s.length - 1] || {};
      expect(s.length === n + 1 && !!b.old === (rep.net === 'old') && JSON.stringify(b.macs) === JSON.stringify(rep.macs) && !!b.guess === (!!rep.guess && !rep.here), name + ', permintaan: ' + JSON.stringify(b));
      expect((await page.textContent('#toast')).includes(after), name + ', sesudahnya: ' + await page.textContent('#toast'));
      expect(rep.net !== 'old' || !(await page.textContent('#toast')).includes('firewall'), name + ': menyalahkan firewall padahal tidak ada yang dikirim');
      const p = await pill(), none = rep.local === 0 && !{ ...rep, ...sentRep }.relayed;
      expect(none ? OFFLINE.test(p) : p.startsWith('Menyalakan…'), name + ', kartu: ' + p);
      if (!none) await page.click('#devActions [data-act="go"]'); // Batal, lalu yang berikutnya
    }
    // menu titik tiga: pertanyaan yang sama, dan menyebut bahwa sesinya dibuka sesudahnya
    wol.rep = { here: false, local: 2, net: 'unknown', relays: [], relayed: 0 };
    await askGo();
    expect((await page.textContent('#cfTitle')) === 'Nyalakan PC-KANTOR, lalu sambungkan?' && (await page.textContent('#cfGo')) === 'Tetap coba', 'dari menu: ' + await page.textContent('#cfTitle'));
    await page.click('#cfModal [data-close]');
    // galat dari hub ditampilkan, tanpa dialog dan tanpa hitungan
    wol.rep = { error: 'PC itu belum mengizinkan dinyalakan dari jauh' };
    await page.evaluate(() => { document.querySelector('#devWakeClose').click(); });
    await page.click('#devActions [data-act="go"]');
    await waitFor(page, async () => (await page.textContent('#toast')).includes('belum mengizinkan'));
    expect(!(await visible(page, '#cfModal')) && OFFLINE.test((await page.textContent('#devState')).trim()), 'galat pemeriksaan membuka dialog atau hitungan');
  },

  // Akun tanpa kunci akun (masuk sejak sebelum 15 Desember): PC lain yang menyala tetap tidak bisa menjadi penjaga, dan
  // sebabnya disebut di dialog, daftar cek, dan Pengaturan.
  async 'nyalakan PC: akun versi lama'(ctx) {
    const { page, wol, ask, pill, go } = await openWake(ctx, false);
    wol.rep = { net: 'unknown', relays: [], relayed: 0, here: false, local: 2, macs: ['02:00:00:00:00:01'] };
    await ask();
    let txt = await page.textContent('#cfText');
    expect(txt.includes('Akunmu dari FarGrip versi lama, jadi PC lain') && txt.includes('"Buat password akun baru"') && !txt.includes('Tidak ada'), 'dialog: ' + txt);
    // tanpa kunci bangun, menyalakan PC-PC itu bersamaan tidak membuat alamatnya bisa diperiksa
    expect(txt.includes('(02:00:00:00:00:01) hanya menurut server dan belum bisa diperiksa PC ini. Lanjutkan') && !txt.includes('online bersamaan'), 'sebab alamat yang tidak berlaku untuk akun versi lama: ' + txt);
    await page.click('#cfModal [data-close]');
    wol.rep = { ...wol.rep, relays: ['777888999'], relayed: 1 }; // PC-RUMAH masih versi lama: menuruti hub
    await ask();
    txt = await page.textContent('#cfText');
    expect(txt.includes('dicoba lewat PC-RUMAH') && txt.includes('jadi PC lainnya di akunmu belum bisa membantu'), 'dialog dengan PC versi lama: ' + txt);
    await go();
    // hitungan 3 menit baru mulai saat jawabannya sampai di halaman
    await waitFor(page, async () => (await pill()).startsWith('Menyalakan…'));
    await page.clock.runFor(185000);
    await waitFor(page, () => visible(page, '#devWakeOld'));
    expect(await visible(page, '#devWakeOld'), 'daftar cek tidak menyebut akun versi lama');
    await page.click('#mainMenuBtn');
    await page.click('#mainMenu [data-go="set"]');
    await waitFor(page, () => visible(page, '#setRelayOld'));
    expect(await visible(page, '#setRelayOld'), 'Pengaturan menampilkan peran penjaga menyala tanpa catatan');
  },

  async 'pengaturan: layar boleh mati dan terkunci saat sesi ditinggal'(ctx) {
    const st = baseState(); // tanpa awayLock: aplikasi versi lama, bawaannya menyala
    const { page } = await ctx.open(st);
    await page.click('#mainMenuBtn');
    await page.click('#mainMenu [data-go="set"]');
    await waitFor(page, () => page.isChecked('#setAwayLock'));
    expect(await page.isChecked('#setAwayLock'), 'bawaannya harus menyala');
    if (process.env.BD_SHOT_DIR) await page.screenshot({ path: path.join(process.env.BD_SHOT_DIR, 'pengaturan-ditinggal.png') });
    await page.click('#setAwayLock');
    const told = async () => /dijaga menyala sampai sesi terakhir yang boleh mengendalikan berakhir/.test(await page.textContent('#toast'));
    await waitFor(page, told);
    const got = st.log.filter((r) => r.body && 'awayLock' in r.body);
    expect(got.length === 1 && got[0].body.awayLock === false && await told(), 'tidak tersimpan: ' + JSON.stringify(got) + ' / ' + (await page.textContent('#toast')));
  },

  async 'pengaturan: bantu menyalakan PC lain'(ctx) {
    const st = baseState();
    st.routes = { '/api/local/settings': (req, res, body, json) => { if (req.method === 'POST') Object.assign(st.settings, body); return json(st.settings); } };
    const { page } = await ctx.open(st);
    await page.click('#mainMenuBtn');
    await page.click('#mainMenu [data-go="set"]');
    await waitFor(page, () => page.$eval('#setRelay', (e) => e.checked && !e.disabled));
    expect(await page.$eval('#setRelay', (e) => e.checked), 'bawaan harus menyala');
    expect(!(await visible(page, '#setRelayOld')), 'catatan akun versi lama tampil padahal kunci akunnya ada');
    await page.click('.switch:has(#setRelay)');
    await waitFor(page, async () => st.settings.wakeRelay === false);
    expect(st.settings.wakeRelay === false && !(await page.$eval('#setRelay', (e) => e.checked)), 'sakelar tidak tersimpan: ' + JSON.stringify(st.log.slice(-1)));
  },

  // Tautan sekali pakai untuk HP: kode QR dibuat di PC ini, dan tautannya hanya ada selama dialognya terbuka
  async 'pengaturan: HP dipasangkan lewat kode QR'(ctx) {
    const st = baseState(), link = 'https://hub.contoh.id/bangun#' + KODE, QR = require(path.join(WEB, 'qr.js'));
    const { page, logs, urls, asked, rows, poll } = await openGuards(ctx, st, (b) => ({ link, kind: b.kind, name: b.name, minutes: 10 }));
    await page.click('#wkAdd');
    expect((await page.inputValue('#wkKind')) === 'phone' && (await page.$$eval('#wkKind option', (l) => l.map((o) => o.text + (o.disabled ? ' (mati)' : '')).join())) === 'HP atau browser,Perangkat Linux', 'pilihan jenis');
    await page.click('#wkGo');
    expect((await page.textContent('#wkErr')).includes('Beri nama dulu') && !asked('pair').length, 'tanpa nama tetap diminta: ' + await page.textContent('#wkErr'));
    await page.fill('#wkName', 'HP Gilang');
    await page.click('#wkGo');
    await waitFor(page, () => visible(page, '#wkQR'));
    expect(JSON.stringify(asked('pair')) === JSON.stringify([{ action: 'pair', kind: 'phone', name: 'HP Gilang', id: '' }]), 'permintaan: ' + JSON.stringify(asked('pair')));
    const qr = await page.$eval('#wkQR', (e) => { const s = e.querySelector('svg'), c = getComputedStyle(s); return { box: s.getAttribute('viewBox'), d: s.firstChild.getAttribute('d'), w: s.getBoundingClientRect().width, ink: c.fill, back: getComputedStyle(e).backgroundColor }; });
    const want = QR.path(link);
    expect(qr.d === want.d && qr.box === `0 0 ${want.size} ${want.size}` && qr.w >= 200 && qr.ink === 'rgb(0, 0, 0)' && qr.back === 'rgb(255, 255, 255)', 'kode QR tidak berisi tautannya: ' + JSON.stringify({ ...qr, d: qr.d.length }));
    const left = () => page.textContent('#wkLeft');
    expect(/^Hanya bisa dipakai sekali, selama 10 menit\. Sisa waktu (10:00|9:5\d)\.$/.test(await left()) && !(await visible(page, '#wkCmd')), 'keterangan: ' + await left());
    await page.evaluate(() => { document.execCommand = (c) => { if (c === 'copy') window.__salin = document.activeElement.value; return true; }; });
    await page.click('#wkCopy');
    expect((await page.evaluate(() => window.__salin)) === link, 'yang disalin: ' + await page.evaluate(() => window.__salin));
    if (process.env.BD_SHOT_DIR) await page.screenshot({ path: path.join(process.env.BD_SHOT_DIR, 'pasangkan-hp.png') });
    for (const theme of ['light', 'dark']) {
      await page.evaluate((x) => { document.documentElement.dataset.theme = x; }, theme);
      const bad = await contrastIssues(page, '#wkModal', 4.5);
      expect(!bad.length, theme + ': ' + bad.join(', '));
    }

    // kedaluwarsa: kodenya hilang, dan yang baru bisa langsung dibuat
    await jump(page, 9 * 60000);
    expect(await visible(page, '#wkQR') && /Sisa waktu (1:00|0:\d\d)\./.test(await left()), 'belum 10 menit: ' + await left());
    await jump(page, 61000);
    expect(!(await visible(page, '#wkQR')) && !(await visible(page, '#wkCopy')) && await visible(page, '#wkOver') && (await page.textContent('#wkGo')) === 'Buat tautan baru', 'sesudah 10 menit tautannya masih ditawarkan');
    await page.click('#wkGo');
    await waitFor(page, () => visible(page, '#wkQR'));
    expect(await visible(page, '#wkQR') && asked('pair').length === 2, 'tautan baru tidak dibuat');

    // HP itu memakai tautannya: dialog menutup sendiri dan barisnya muncul
    st.guards = [{ id: '100000000001', name: 'HP Gilang', kind: 'phone', online: false, last: Date.parse('2026-12-17T08:10:00Z') / 1000, again: false }];
    await poll();
    expect(!(await visible(page, '#wkModal')) && (await page.textContent('#toast')) === 'HP Gilang sudah dipasangkan', 'sesudah dipakai: ' + await page.textContent('#toast'));
    expect((await rows()).join() === 'HP Gilang | HP atau browser, terakhir dipakai baru saja | Keluarkan dari akun', 'baris: ' + await rows());

    // ditutup dengan Esc: tautannya tidak tinggal di halaman, simpanan, log, atau permintaan mana pun
    await page.click('#wkAdd');
    await page.fill('#wkName', 'Browser kantor');
    await page.click('#wkGo');
    await waitFor(page, () => visible(page, '#wkQR'));
    await page.keyboard.press('Escape');
    await page.clock.runFor(1000);
    const trace = await page.evaluate(() => document.documentElement.outerHTML + JSON.stringify([{ ...localStorage }, { ...sessionStorage }, window.__posts]));
    const own = new URL(page.url()).origin;
    expect(!trace.includes(KODE) && !(await page.$('#wkQR svg')) && !logs.concat(urls).some((x) => x.includes(KODE)) && urls.every((u) => u.startsWith(own) || u.startsWith('data:')), 'tautan tertinggal, atau halaman menghubungi alamat lain');
  },

  async 'pengaturan: penjaga Linux dipasangkan dengan satu perintah'(ctx) {
    const st = baseState(), link = 'https://hub.contoh.id/bangun#' + KODE + '.' + 'c'.repeat(128);
    let rep = { error: 'Kunci untuk penjaga sedang disiapkan. Tunggu sekitar satu menit, lalu coba lagi.' };
    const { page, asked } = await openGuards(ctx, st, (b) => (rep.error ? rep : { ...rep, kind: b.kind, name: b.name }));
    await page.click('#wkAdd');
    await page.selectOption('#wkKind', 'guard');
    expect((await page.textContent('#wkSub')).includes('PC Windows tidak perlu ditambahkan'), 'penjelasan jenisnya: ' + await page.textContent('#wkSub'));
    await page.fill('#wkName', 'Raspberry Pi');
    await page.click('#wkGo');
    await waitFor(page, async () => !!(await page.textContent('#wkErr')));
    expect((await page.textContent('#wkErr')) === rep.error && await visible(page, '#wkName') && !(await visible(page, '#wkCmd')), 'galat: ' + await page.textContent('#wkErr'));
    rep = { link, minutes: 10 };
    await page.click('#wkGo');
    await waitFor(page, () => visible(page, '#wkCmd'));
    const cmd = "fargrip-linux penjaga pasang '" + link + "'";
    expect((await page.textContent('#wkCmd')) === cmd && !(await visible(page, '#wkQR')) && !(await page.textContent('#wkErr')) && asked('pair').every((b) => b.kind === 'guard'), 'perintah: ' + await page.textContent('#wkCmd'));
    await page.evaluate(() => { document.execCommand = (c) => { if (c === 'copy') window.__salin = document.activeElement.value; return true; }; });
    await page.click('#wkCopy');
    expect((await page.evaluate(() => window.__salin)) === cmd && (await page.textContent('#wkLeft')).includes('selama 10 menit'), 'yang disalin bukan perintahnya');
    if (process.env.BD_SHOT_DIR) await page.screenshot({ path: path.join(process.env.BD_SHOT_DIR, 'pasangkan-linux.png') });
  },

  // Jenisnya terkunci selama tautannya diminta, dan yang tampil menurut jenis di jawabannya: tautan penjaga memuat paruh kunci
  async 'pengaturan: jenis perangkat tidak bisa berganti selagi tautannya dibuat'(ctx) {
    const st = baseState(), hold = [], head = 'https://hub.contoh.id/bangun#' + KODE;
    st.routes = { '/api/local/account': (req, res, body, json) => (body && body.action === 'pair' ? hold.push(json) : json(st.acct)) };
    const { page } = await openGuards(ctx, st);
    const locked = () => page.$eval('#wkKind', (e) => e.disabled);
    for (const [kind, out, link] of [['phone', '#wkQR', head], ['guard', '#wkCmd', head + '.' + 'c'.repeat(128)]]) {
      await page.click('#wkAdd');
      await page.selectOption('#wkKind', kind);
      await page.fill('#wkName', 'Uji');
      await page.click('#wkGo');
      await waitFor(page, async () => hold.length === 1);
      expect(hold.length === 1 && await locked(), kind + ': jenisnya masih bisa diganti');
      await page.evaluate((k) => { const e = document.querySelector('#wkKind'); e.value = k; e.dispatchEvent(new Event('change')); }, kind === 'phone' ? 'guard' : 'phone');
      hold.pop()({ link, kind, name: 'Uji', minutes: 10 });
      await waitFor(page, () => visible(page, '#wkCopy'));
      expect(await visible(page, out) && !(await visible(page, out === '#wkQR' ? '#wkCmd' : '#wkQR')) && !(await locked()), kind + ': tautannya tampil sebagai jenis lain');
      await page.click('#wkModal [data-close]');
      await page.clock.runFor(1100);
    }
  },

  // Daftar: nama, jenis, menyala atau tidak, terakhir dipakai; penjaga yang belum mengenal kunci sebuah PC; PC tanpa penjaga
  async 'pengaturan: daftar HP dan penjaga'(ctx) {
    const st = baseState(), now = Date.parse('2026-12-17T08:00:00Z') / 1000;
    st.devices = [{ id: '111222333', name: 'PC-INI', online: true, wake: true, kids: [KIDS[1], KIDS[0]] }, { id: '444555666', name: 'PC-KANTOR', online: false, wake: true, last: now - 7200 },
      { id: '777888999', name: 'PC-RUMAH', online: true, wake: true, kids: [KIDS[0]] }, { id: '222333444', name: 'PC-GUDANG', online: true, wake: false, kids: ['dddddddddddddddd'] }];
    st.guards = [{ id: '100000000001', name: 'Raspberry Pi', kind: 'guard', online: true, last: now, again: false, kids: [KIDS[1]] }, { id: '100000000002', name: 'NAS', kind: 'guard', online: false, last: now - 7200, again: false },
      { id: '100000000003', name: 'HP Gilang', kind: 'phone', online: false, last: now - 86400, again: true }];
    const nets = { '111222333': { net: 'same', here: true }, '444555666': { net: 'none', here: false }, '777888999': { net: 'none', here: true } };
    st.routes = { '/api/local/wol': (req, res, body, json) => json({ relays: [], relayed: 0, local: 0, ...nets[body.id] }),
      '/api/local/settings': (req, res, body, json) => { if (req.method === 'POST') Object.assign(st.settings, body); return json(st.settings); } };
    const { page, asked, rows, poll } = await openGuards(ctx, st, (b) => { if (b.action === 'unpair') st.guards = st.guards.filter((g) => g.id !== b.id); return { ok: true, link: 'https://hub.contoh.id/bangun#' + KODE, kind: b.kind, name: b.name, minutes: 10 }; });
    const want = ['Raspberry Pi | Perangkat Linux, menyala | Belum bisa menyalakan PC-RUMAH. Pasangkan ulang supaya bisa. | Pasangkan ulang+Keluarkan dari akun',
      'NAS | Perangkat Linux, offline, terakhir dipakai 2 jam lalu | Keluarkan dari akun',
      'HP Gilang | HP atau browser, harus dipasangkan ulang karena password akun sudah diganti | Pasangkan ulang+Keluarkan dari akun'];
    expect(JSON.stringify(await rows()) === JSON.stringify(want), 'daftar: ' + JSON.stringify(await rows()));
    // PC-RUMAH satu jaringan dengan PC ini, yang membantu menyalakannya; begitu perannya dimatikan, PC-RUMAH ikut disebut
    const bare = async () => (await visible(page, '#wkBare') ? page.textContent('#wkBare') : '');
    await waitFor(page, async () => /jaringan: PC-KANTOR\./.test(await bare()));
    expect(/jaringan: PC-KANTOR\./.test(await bare()), 'PC tanpa penjaga: ' + await bare());
    expect(st.log.filter((x) => x.url === '/api/local/wol').every((x) => x.body.check === true), 'membuka Pengaturan mengirim sinyal menyala');
    await page.click('.switch:has(#setRelay)');
    await waitFor(page, async () => /PC-KANTOR dan PC-RUMAH\./.test(await bare()));
    expect(/PC-KANTOR dan PC-RUMAH\./.test(await bare()), 'peran penjaga PC ini dimatikan: ' + await bare());
    if (process.env.BD_SHOT_DIR) { await page.$eval('#wkRow', (e) => e.scrollIntoView()); await page.screenshot({ path: path.join(process.env.BD_SHOT_DIR, 'penjaga-daftar.png') }); }
    for (const theme of ['light', 'dark']) {
      await page.evaluate((x) => { document.documentElement.dataset.theme = x; }, theme);
      const bad = await contrastIssues(page, '#vSet', 4.5);
      expect(!bad.length, theme + ': ' + bad.join(', '));
    }

    // dipasangkan ulang: baris yang sama, jenisnya tetap; selesai begitu tandanya hilang
    await page.click('[data-guard="100000000003"] .btn');
    expect((await page.textContent('#wkTitle')) === 'Pasangkan ulang HP Gilang' && await page.$eval('#wkKind', (e) => e.disabled && e.value === 'phone') && (await page.inputValue('#wkName')) === 'HP Gilang', 'dialog pasangkan ulang');
    await page.click('#wkGo');
    await waitFor(page, () => visible(page, '#wkQR'));
    expect(asked('pair')[0].id === '100000000003', 'ID baris tidak dikirim: ' + JSON.stringify(asked('pair')));
    await poll();
    expect(await visible(page, '#wkModal'), 'dialog menutup sebelum HP itu dipasangkan ulang');
    st.guards[2] = { ...st.guards[2], again: false };
    await poll();
    expect(!(await visible(page, '#wkModal')) && !(await rows())[2].includes('Pasangkan ulang'), 'sesudah dipasangkan ulang: ' + (await rows())[2]);
    // begitu juga penjaga yang sekarang mengenal kuncinya
    await page.click('[data-guard="100000000001"] .btn');
    await page.click('#wkGo');
    await waitFor(page, () => visible(page, '#wkCmd'));
    st.guards[0] = { ...st.guards[0], kids: KIDS };
    await poll();
    expect(!(await visible(page, '#wkModal')) && !(await rows())[0].includes('Belum bisa'), 'penjaga yang sudah mengenal kuncinya: ' + (await rows())[0]);

    // dikeluarkan: ditanya dulu
    await page.click('[data-guard="100000000002"] .ico');
    expect((await page.textContent('#cfTitle')) === 'Keluarkan NAS dari akun?' && !(await visible(page, '#cfAdd')) && !asked('unpair').length, 'pertanyaan: ' + await page.textContent('#cfTitle'));
    await page.click('#cfModal [data-close]');
    expect(!asked('unpair').length && (await rows()).length === 3, 'dibatalkan, tapi tetap dikeluarkan');
    await page.click('[data-guard="100000000002"] .ico');
    await page.click('#cfGo');
    await waitFor(page, async () => (await rows()).length === 2);
    expect((await rows()).length === 2 && JSON.stringify(asked('unpair')) === JSON.stringify([{ action: 'unpair', id: '100000000002' }]), 'permintaan: ' + JSON.stringify(asked('unpair')));
  },

  async 'pengaturan: HP dan penjaga, hub versi lama dan tanpa akun'(ctx) {
    const st = baseState();
    st.guards = null;
    const { page, poll } = await openGuards(ctx, st);
    expect((await page.textContent('#wkNote')).includes('Perbarui server dulu') && await visible(page, '#wkNote') && await page.$eval('#wkAdd', (e) => e.disabled), 'hub versi lama: ' + await page.textContent('#wkNote'));
    st.guards = [];
    await poll();
    expect(!(await visible(page, '#wkNote')) && await page.$eval('#wkAdd', (e) => !e.disabled), 'hub yang sudah diperbarui: ' + await page.textContent('#wkNote'));
    st.guards = [{ id: '100000000001', name: 'NAS', kind: 'guard', online: true, last: 1, again: false }];
    await poll();
    st.routes['/api/local/account/devices'] = (req, res, body, json) => json({ error: 'x' }, 502);
    await poll();
    expect((await page.textContent('#wkNote')).includes('belum bisa dimuat') && (await page.textContent('#wkList')).includes('offline'), 'hub tidak terjangkau: ' + await page.textContent('#wkNote') + ' / ' + await page.textContent('#wkList'));
    const s2 = baseState();
    s2.acct = { loggedIn: false, email: '' };
    const b = await openGuards(ctx, s2);
    expect((await b.page.textContent('#wkNote')).includes('Masuk akun dulu') && await b.page.$eval('#wkAdd', (e) => e.disabled), 'tamu: ' + await b.page.textContent('#wkNote'));
  },

  // Password akun baru mengakhiri semua kredensialnya: namanya disebut, dan barisnya tinggal dengan tandanya
  async 'akun: password baru menyebut HP dan penjaga yang harus dipasangkan ulang'(ctx) {
    for (const how of ['ganti', 'lupa']) {
      const st = baseState();
      st.guards = [{ id: '100000000001', name: 'Raspberry Pi', kind: 'guard', online: true, last: 1, again: false }, { id: '100000000002', name: 'HP Gilang', kind: 'phone', online: false, last: 1, again: false }];
      st.routes = { '/api/local/account': (req, res, body, json) => {
        if (body && body.action === 'forgot' && !body.new) return json(resetReply(body));
        if (body && (body.action === 'forgot' || body.action === 'password')) st.guards = st.guards.map((g) => ({ ...g, online: false, again: true }));
        return json(st.acct);
      } };
      const { page } = await ctx.open(st);
      await settled(page);
      await page.click('#sideAcct');
      await page.click('#acctPwBtn');
      if (how === 'ganti') {
        await page.fill('#acpwOld', 'password-lama-1');
        await page.fill('#acpwNew', 'password-baru-12'); await page.fill('#acpwNew2', 'password-baru-12');
        await page.click('#acpwGo');
      } else {
        await page.click('#acpwForgot');
        await page.click('#authGo');
        await codeStep(page); await newPwStep(page, 'password-baru-12');
        await page.click('#authGo');
      }
      await waitFor(page, () => visible(page, '#agModal'));
      expect(await visible(page, '#agModal') && (await page.textContent('#agText')).includes('dipasangkan ulang: Raspberry Pi dan HP Gilang.'), how + ': ' + await page.textContent('#agText'));
      await page.click('#agGo');
      await waitFor(page, async () => (await page.$$('#wkList .btn')).length === 2, 6000);
      expect(await visible(page, '#wkRow') && (await page.$$eval('#wkList .btn', (l) => l.map((b) => b.textContent).join())) === 'Pasangkan ulang,Pasangkan ulang', how + ', di Pengaturan: ' + await page.textContent('#wkList'));
    }
  },

  // Tombol utama PC yang mati dan disetel untuk Wake-on-LAN: "Nyalakan" / "Turn on", dan kembali "Sambungkan" begitu PC itu menyala. PC mati
  // yang tidak disetel tetap "Sambungkan" yang redup
  async 'nyalakan PC: tombol utamanya'(ctx) {
    const { st, page, sent, ask, pill, go } = await openWake(ctx);
    const btn = () => page.$eval('#devActions [data-act="go"]', (b) => [b.textContent.trim(), b.querySelector('use').getAttribute('href'), b.disabled].join());
    const opened = async () => (await posts(page)).filter((m) => m && m.cmd === 'openSession').length;
    const on = async (yes) => { st.devices[0].online = yes; await page.evaluate(() => window.shell.acctChanged()); await page.clock.runFor(300); await settled(page); await page.clock.runFor(1100); };
    expect((await btn()) === 'Nyalakan,#i-power,false' && (await page.textContent('#previewText')) === 'Nyalakan' && (await page.getAttribute('#preview', 'aria-label')) === 'Nyalakan PC-KANTOR', 'PC yang mati: ' + await btn());
    if (process.env.BD_SHOT_DIR) await page.screenshot({ path: path.join(process.env.BD_SHOT_DIR, 'nyalakan.png') });
    await ask();
    expect(!(await visible(page, '#cfModal')) && (await sent()).length === 1, 'tidak langsung menyalakan: ' + await page.textContent('#cfTitle'));
    await waitFor(page, async () => (await btn()).startsWith('Batal') && (await page.textContent('#toast')).startsWith('Sinyal menyala dikirim ke PC-KANTOR'));
    const mid = async () => (await page.textContent('#previewText')) + ' / ' + await page.textContent('#previewState');
    expect((await btn()) === 'Batal,#i-x,false' && await page.isDisabled('#preview') && (await pill()).startsWith('Menyalakan… 0:0') && (await mid()) === 'Menyalakan… / Bisa disambungkan begitu PC itu menyala', 'selagi menunggu: ' + await btn() + ' / ' + await pill() + ' / ' + await mid());
    if (process.env.BD_SHOT_DIR) await page.screenshot({ path: path.join(process.env.BD_SHOT_DIR, 'menyalakan.png') });
    await page.click('#devActions [data-act="go"]'); // Batal: bisa dicoba lagi
    expect((await btn()) === 'Nyalakan,#i-power,false' && (await page.textContent('#toast')) === 'Dibatalkan. PC-KANTOR mungkin tetap menyala.', 'sesudah Batal: ' + await btn() + ' / ' + await page.textContent('#toast'));
    await jump(page, 20000); await ask(); await go(); await waitFor(page, async () => (await btn()).startsWith('Batal'));
    await jump(page, 42000); await on(true);
    expect((await btn()) === 'Sambungkan,#i-remote,false' && (await opened()) === 0, 'sesudah menyala: ' + await btn() + ', sesi ' + await opened());
    expect((await page.textContent('#toast')).startsWith('PC-KANTOR sudah menyala') && await visible(page, '#toast button'), 'kabarnya: ' + await page.textContent('#toast'));
    await page.click('#toast button'); expect((await opened()) === 1, 'Sambungkan di kabarnya tidak membuka sesi');
    // gambarnya sama dengan tombolnya
    await on(false); await jump(page, 61000);
    const n = (await sent()).length;
    await page.click('#preview'); await waitFor(page, async () => (await sent()).length > n && (await btn()).startsWith('Batal'));
    expect((await sent()).length === n + 1 && (await btn()) === 'Batal,#i-x,false' && (await opened()) === 1, 'dari gambarnya: ' + await btn());
    await page.click('#devActions [data-act="go"]');
    // tidak disetel untuk Wake-on-LAN
    st.devices[0].wake = false; await on(false);
    expect((await btn()) === 'Sambungkan,#i-remote,true' && await page.isDisabled('#preview'), 'tanpa Wake-on-LAN: ' + await btn());
    st.devices[0].wake = true; await page.evaluate(() => localStorage.setItem('bd.lang', 'en')); await page.reload(); await waitFor(page, () => page.$('#devList .dev-item[title^="PC-KANTOR"]')); await page.click('#devList .dev-item[title^="PC-KANTOR"]');
    await waitFor(page, async () => (await btn()).startsWith('Turn on')); expect((await btn()) === 'Turn on,#i-power,false', 'bahasa Inggris: ' + await btn());
  },

  // Menu ⋮ PC yang mati, "Nyalakan, lalu sambungkan": sesinya dibuka sendiri begitu PC itu mendaftar
  async 'bangunkan dan sambung: sesi terbuka sendiri, Batal, dan 3 menit'(ctx) {
    const { st, page, sent, pill, go, askGo } = await openWake(ctx);
    const opened = async () => (await posts(page)).filter((m) => m && m.cmd === 'openSession');
    const main = () => page.textContent('#devActions [data-act="go"] span');
    const on = async (yes) => { st.devices[0].online = yes; await page.evaluate(() => window.shell.acctChanged()); await page.clock.runFor(300); await settled(page); await page.clock.runFor(1100); };
    expect((await main()) === 'Nyalakan' && await page.$eval('#devActions [data-act="terminal"]', (e) => e.disabled), 'tombol PC yang mati: ' + await main());
    if (process.env.BD_SHOT_DIR) await page.screenshot({ path: path.join(process.env.BD_SHOT_DIR, 'bangunkan.png') });
    await askGo();
    expect(!(await visible(page, '#cfModal')) && (await sent()).length === 1, 'ditanyakan padahal pasti: ' + await page.textContent('#cfTitle'));
    await waitFor(page, async () => (await main()) === 'Batal');
    await jump(page, 42000);
    expect(/^Menyalakan… 0:4\d$/.test(await pill()) && (await main()) === 'Batal' && (await page.textContent('#previewState')) === 'Sesi dibuka begitu PC itu menyala' && !(await opened()).length, 'selagi menunggu: ' + await pill() + ' [' + await main() + ']');
    if (process.env.BD_SHOT_DIR) await page.screenshot({ path: path.join(process.env.BD_SHOT_DIR, 'membangunkan.png') });
    await on(true);
    let got = await opened();
    expect(got.length === 1 && got[0].id === '444555666' && got[0].acct === true && !got[0].password, 'sesi tidak dibuka sendiri dengan akun: ' + JSON.stringify(got));
    expect((await pill()) === 'Menyala' && (await main()) === 'Sambungkan', 'sesudah menyala: ' + await pill() + ' [' + await main() + ']');
    await jump(page, 10000);
    expect((await opened()).length === 1, 'sesi dibuka lebih dari sekali');

    // Batal: PC-nya boleh menyala, sesinya tidak dibuka
    await on(false);
    await jump(page, 61000);
    await askGo();
    await go();
    await waitFor(page, async () => (await main()) === 'Batal');
    await page.click('#devActions [data-act="go"]');
    expect((await pill()) === 'Offline' && (await main()) === 'Nyalakan', 'sesudah Batal: ' + await pill());
    await on(true);
    expect((await opened()).length === 1, 'sesi tetap dibuka sesudah Batal');

    // 3 menit: daftar cek, dan yang menyala sesudahnya hanya ditawarkan
    await on(false);
    await askGo();
    await go();
    await waitFor(page, async () => (await main()) === 'Batal');
    await jump(page, 181000);
    expect(await visible(page, '#devWake') && (await pill()) === 'Offline' && (await main()) === 'Nyalakan', 'daftar cek tidak muncul: ' + await pill());
    await on(true);
    expect((await opened()).length === 1 && (await page.textContent('#toast')).startsWith('PC-KANTOR sudah menyala'), 'menyala sesudah 3 menit: ' + await page.textContent('#toast'));
    await page.click('#toast button');
    got = await opened();
    expect(got.length === 2 && got[1].id === '444555666', 'tawaran menyambung tidak membuka sesi: ' + JSON.stringify(got));

    // baris di Favorit hanya menyalakan, seperti tombol utamanya: kemajuannya di halaman PC itu, dan sesinya ditawarkan
    await page.evaluate(() => { document.querySelector('#devMenuBtn').click(); [...document.querySelectorAll('#devMenu button')].find((b) => b.textContent === 'Jadikan favorit').click(); });
    await on(false);
    await page.click('#shell .nav-item[data-view="fav"]');
    expect((await page.textContent('#allGrid .ri-act')) === 'Nyalakan', 'baris Favorit: ' + await page.textContent('#allGrid'));
    const n = (await sent()).length;
    await page.click('#allGrid .ri-act'); await waitFor(page, async () => (await sent()).length > n);
    await waitFor(page, async () => await visible(page, '#vDevice') && (await main()) === 'Batal');
    expect(await visible(page, '#vDevice') && (await main()) === 'Batal' && (await page.textContent('#previewText')) === 'Menyalakan…', 'kemajuannya tidak ditampilkan');
  },

  // PC yang butuh password: dialognya muncul begitu PC itu menyala, tapi tidak menimpa dialog lain
  async 'bangunkan dan sambung: aturan sambungan biasa'(ctx) {
    const { st, page, go, askGo } = await openWake(ctx, false); // akun versi lama: tanpa kunci akun
    const opened = async () => (await posts(page)).filter((m) => m && m.cmd === 'openSession');
    const wake = async () => { st.devices[0].online = false; await page.evaluate(() => window.shell.acctChanged()); await page.clock.runFor(300); await settled(page); await askGo(); await go(); await waitFor(page, async () => (await page.textContent('#devState')).includes('Membangunkan')); };
    const up = async () => { st.devices[0].online = true; await page.evaluate(() => window.shell.acctChanged()); await page.clock.runFor(300); await settled(page); await page.clock.runFor(1100); };
    await wake();
    await up();
    expect(await visible(page, '#pwModal') && (await page.textContent('#pwTitle')) === 'Sambungkan ke PC-KANTOR' && !(await opened()).length, 'password tidak ditanyakan');
    await page.click('#pwModal [data-close]');
    await wake();
    await page.evaluate(() => { document.querySelector('#toolsModal').hidden = false; });
    await up();
    expect(!(await visible(page, '#pwModal')) && (await page.textContent('#toast')).startsWith('PC-KANTOR sudah menyala'), 'dialog password menimpa dialog lain');
    await page.evaluate(() => { document.querySelector('#toolsModal').hidden = true; });
  },

  // Jawaban dan daftar yang terlambat, dan klik di antara keduanya: sesinya terbuka tepat sekali, atau tidak sama sekali
  async 'bangunkan dan sambung: jawaban yang terlambat'(ctx) {
    const { st, page, wol, sent, pill, go, askGo } = await openWake(ctx);
    const opened = async () => (await posts(page)).filter((m) => m && m.cmd === 'openSession').length;
    const main = () => page.textContent('#devActions [data-act="go"] span');
    const list = async () => { await page.evaluate(() => window.shell.acctChanged()); await page.clock.runFor(300); };
    const on = async (yes) => { st.devices[0].online = yes; await list(); await settled(page); };
    const start = async () => { await waitFor(page, async () => (await main()) === 'Nyalakan'); await askGo(); await go(); await waitFor(page, async () => (await main()) === 'Batal'); };
    const hold = []; // jawaban yang ditahan: dilepas oleh skenario ini

    // "Batal" diklik saat daftar LAN sudah menyebut PC itu menyala, tapi kartunya belum digambar ulang
    await start();
    await settled(page);
    st.peers = [{ id: '444555666', name: 'PC-KANTOR', addr: '192.168.1.9:8780', via: 'LAN', ago: 100 }];
    const shown = await page.evaluate(async () => { await loadPeers(); const b = document.querySelector('#devActions [data-act="go"]'), t = b.textContent.trim(); b.click(); return t; });
    await page.clock.runFor(1100);
    expect(shown === 'Batal' && (await opened()) === 0 && (await main()) === 'Sambungkan', '"Batal" membuka sesi: ' + shown + ', ' + await opened());

    // PC-nya sudah menyala dan disambungi sebelum hub menjawab perintahnya
    st.peers = []; await on(false); await jump(page, 20000);
    st.routes['/api/local/wol'] = (req, res, body, json) => { if (body.check) json(wol.rep); else hold.push((v, code) => json(v || wol.rep, code)); };
    await start();
    expect((await pill()).startsWith('Menyalakan…') && hold.length === 1, 'belum ditunggu selagi perintahnya dikirim: ' + await pill());
    st.devices[0].online = true;
    await page.evaluate(() => window.shell.acctChanged());
    await page.clock.runFor(200);
    await waitFor(page, async () => (await main()) === 'Sambungkan');
    // dicek dan diklik sekaligus: aplikasinya membuka sesinya sendiri sesaat lagi, dan klik sesudah itu memang membuka yang kedua
    await page.evaluate(() => { if (!window.__posts.some((m) => m.cmd === 'openSession')) document.querySelector('#devActions [data-act="go"]').click(); });
    hold.pop()();
    await settled(page);
    await page.clock.runFor(2100);
    expect((await opened()) === 1, 'sesi dibuka ' + await opened() + ' kali');

    // ditolak: tidak ditunggu, dan sebabnya ditulis
    await on(false); await jump(page, 20000);
    await start();
    hold.pop()({ error: 'Server FarGrip tidak bisa dihubungi' }, 502);
    await waitFor(page, async () => (await pill()) === 'Offline');
    expect((await pill()) === 'Offline' && (await main()) === 'Nyalakan' && (await page.textContent('#toast')) === 'Server FarGrip tidak bisa dihubungi', 'sesudah galat: ' + await pill() + ' / ' + await page.textContent('#toast'));
    // dibatalkan sebelum dijawab: jawabannya tidak memulai hitungan lagi
    await start();
    await page.click('#devActions [data-act="go"]');
    hold.pop()();
    await settled(page);
    await page.clock.runFor(1100);
    expect((await pill()) === 'Offline' && (await page.textContent('#toast')).startsWith('Dibatalkan'), 'jawaban sesudah Batal: ' + await pill() + ' / ' + await page.textContent('#toast'));
    expect((await sent()).length === 4, 'perintah yang dikirim: ' + (await sent()).length);

    // daftar yang diminta selagi PC itu masih menyala, dan baru datang selagi ia dibangunkan
    st.routes['/api/local/wol'] = (req, res, body, json) => json(wol.rep);
    await jump(page, 20000);
    await on(true);
    let late = null;
    st.routes['/api/local/account/devices'] = (req, res, body, json) => { const v = { devices: st.devices.map((x) => ({ ...x })), guards: [] }; if (!late) late = () => json(v); else json(v); };
    await list();
    await waitFor(page, async () => !!late);
    st.devices[0].online = false;
    await list();
    await start();
    late();
    await settled(page);
    await page.clock.runFor(1100);
    expect((await opened()) === 1 && (await main()) === 'Batal', 'daftar lama dianggap kabar bahwa PC itu menyala: ' + await opened() + ' [' + await main() + ']');
    await on(true);
    await page.clock.runFor(1100);
    expect((await opened()) === 2, 'sesi tidak dibuka saat PC itu sungguh menyala: ' + await opened());
  },

  // Penjaga menerima satu perintah per 10 detik (429): PC yang baru saja dikirimi sinyal tetap ditunggu
  async 'bangunkan dan sambung: Batal lalu langsung diulang'(ctx) {
    const { st, page, wol, sent, pill, go, askGo } = await openWake(ctx);
    const main = () => page.textContent('#devActions [data-act="go"] span'), toast = () => page.textContent('#toast');
    const often = 'PC lain di akunmu baru saja diminta mengirim sinyal menyala. Coba lagi 10 detik lagi.';
    let last = 0;
    const now = () => page.evaluate(() => Date.now());
    st.routes['/api/local/wol'] = (req, res, body, json) => (body.check || !last ? json(wol.rep) : json({ error: often }, 429));
    const start = async () => { await askGo(); await go(); };
    await start();
    last = await now();
    await waitFor(page, async () => (await main()) === 'Batal');
    await page.clock.runFor(6000);
    await page.click('#devActions [data-act="go"]');
    expect((await pill()) === 'Offline', 'sesudah Batal: ' + await pill());
    await start();
    await waitFor(page, async () => (await toast()).startsWith('Sinyal menyala ke PC-KANTOR baru saja dikirim'));
    expect((await sent()).length === 2 && (await main()) === 'Batal' && /^Menyalakan… 0:(0[6-9]|1\d)$/.test(await pill()) && (await toast()).startsWith('Sinyal menyala ke PC-KANTOR baru saja dikirim'), 'tidak ditunggu sejak sinyal pertama: ' + await pill() + ' / ' + await toast());
    st.devices[0].online = true;
    await page.evaluate(() => window.shell.acctChanged()); await page.clock.runFor(300); await settled(page); await page.clock.runFor(1100);
    expect((await posts(page)).filter((m) => m && m.cmd === 'openSession').length === 1, 'sesi tidak dibuka');
    // sinyal terakhir ke PC itu sudah lama: penjaganya sibuk dengan PC lain, jadi penolakannya ditulis apa adanya
    st.devices[0].online = false;
    await page.evaluate(() => window.shell.acctChanged()); await page.clock.runFor(300); await settled(page);
    await jump(page, 20000);
    await start();
    await waitFor(page, async () => (await toast()) === often);
    expect((await toast()) === often && (await pill()) === 'Offline', 'penolakan karena PC lain: ' + await toast() + ' / ' + await pill());
  },

  // Berganti bahasa memuat ulang dasbor: PC yang sedang dibangunkan tetap ditunggu, juga daftar ceknya
  async 'bangunkan dan sambung: tetap ditunggu sesudah berganti bahasa'(ctx) {
    const { st, page, pill, go } = await openWake(ctx);
    const opened = async () => (await posts(page)).filter((m) => m && m.cmd === 'openSession');
    const main = () => page.textContent('#devActions [data-act="go"] span');
    const lang = async (v) => {
      await page.click('#mainMenuBtn');
      await page.click('#mainMenu [data-go="set"]');
      await waitFor(page, () => visible(page, '#setLang'));
      await Promise.all([page.waitForNavigation(), page.selectOption('#setLang', v)]);
    };
    const start = async () => { await page.evaluate(() => document.querySelector('#toolsModal [data-pw="terminal"]').click()); await waitFor(page, async () => (await main()) === 'Batal'); };
    await start(); // Terminal: pilihan sesinya ikut
    await jump(page, 42000);
    // daftar PC baru datang beberapa detik sesudah dimuat ulang
    const slow = [];
    st.routes['/api/local/account/devices'] = (req, res, body, json) => { slow.push(() => json({ devices: st.devices, guards: [] })); };
    await lang('en');
    await waitFor(page, async () => slow.length > 0);
    await page.clock.runFor(3000);
    delete st.routes['/api/local/account/devices'];
    for (const f of slow) f();
    await settled(page);
    await page.click('#shell .nav-item[data-view="all"]');
    await page.click('#devList .dev-item[title^="PC-KANTOR"]');
    expect(/^Turning on… 0:[45]\d$/.test(await pill()) && (await main()) === 'Cancel', 'sesudah berganti bahasa: ' + await pill() + ' [' + await main() + ']');
    st.devices[0].online = true;
    await page.evaluate(() => window.shell.acctChanged()); await page.clock.runFor(300); await settled(page); await page.clock.runFor(1100);
    const got = await opened();
    expect(got.length === 1 && got[0].id === '444555666' && got[0].opts.term === true, 'sesi tidak dibuka: ' + JSON.stringify(got));
    await lang('id');
    await settled(page);
    expect(!(await opened()).length, 'sesi dibuka lagi sesudah dimuat ulang');
    st.devices[0].online = false;
    await page.evaluate(() => window.shell.acctChanged()); await page.clock.runFor(300); await settled(page);
    await page.click('#shell .nav-item[data-view="all"]');
    await page.click('#devList .dev-item[title^="PC-KANTOR"]');
    await start();
    await jump(page, 181000);
    expect(await visible(page, '#devWake'), 'daftar cek tidak muncul');
    await lang('en');
    await settled(page);
    await page.clock.runFor(1100);
    await page.click('#shell .nav-item[data-view="all"]');
    await page.click('#devList .dev-item[title^="PC-KANTOR"]');
    expect(await visible(page, '#devWake') && (await pill()) === 'Offline', 'daftar cek hilang sesudah berganti bahasa');
  },

  async 'bangunkan dan sambung: tanpa penjaga, dialognya menuju Tambah'(ctx) {
    const { st, page, wol, sent, ask } = await openWake(ctx);
    const text = () => page.textContent('#cfText');
    const start = async () => { await page.click('#devActions [data-act="go"]'); await waitFor(page, () => visible(page, '#cfModal')); };
    wol.rep = { net: 'none', relays: [], relayed: 0, here: false, local: 2 };
    await start();
    expect((await text()).includes('Tidak ada penjaga yang menyala di jaringan PC itu') && (await page.textContent('#cfGo')) === 'Tetap coba' && await visible(page, '#cfAdd'), 'dialog: ' + await text());
    await page.click('#cfAdd');
    await waitFor(page, () => visible(page, '#wkModal'));
    expect(!(await visible(page, '#cfModal')) && await visible(page, '#vSet') && (await page.inputValue('#wkKind')) === 'guard' && !(await sent()).length, '"Tambah penjaga" tidak membuka dialognya, atau sinyal terkirim');
    await page.click('#wkModal [data-close]');
    // penjaga yang bukan PC disebut namanya, bukan nomornya
    st.guards = [{ id: '100000000001', name: 'Raspberry Pi', kind: 'guard', online: true, last: 1, again: false }];
    wol.rep = { net: 'same', relays: ['100000000002', '777888999'], relayed: 2, here: false, local: 2, guards: [{ id: '100000000002', name: 'NAS' }] };
    await page.click('#shell .nav-item[data-view="all"]');
    await ask();
    await waitFor(page, async () => (await page.textContent('#toast')).includes('lewat NAS dan PC-RUMAH.'));
    expect(!(await visible(page, '#cfModal')) && (await page.textContent('#toast')) === 'Sinyal menyala dikirim ke PC-KANTOR lewat NAS dan PC-RUMAH.', 'nama penjaga: ' + await page.textContent('#toast'));
    await page.click('#devActions [data-act="go"]'); // Batal
    // Sleep: "di depan PC-nya" hanya untuk PC yang tidak bisa dinyalakan dari jauh
    const sleep = async (d) => { await page.click(`#devList .dev-item[title^="${d}"]`); await page.click('#devActions [data-act="more"]'); await page.click('#toolsModal [data-pw="sleep"]'); const t = await text(); await page.click('#cfModal [data-close]'); return t; };
    expect((await sleep('PC-RUMAH')).includes('sampai dibangunkan dari depan PC-nya'), 'PC yang tidak bisa dinyalakan dari jauh');
    st.devices[1].wake = true;
    await page.evaluate(() => window.shell.acctChanged()); await page.clock.runFor(300); await settled(page);
    const t = await sleep('PC-RUMAH');
    expect(t.includes('Dari jauh bisa dengan tombol Nyalakan') && !t.includes('depan PC-nya'), 'PC yang bisa dinyalakan dari jauh: ' + t);
    // PC yang dikeluarkan dari akun bisa pernah memasangkan salah satunya
    page.on('dialog', (d) => d.accept());
    await page.click('#devMenuBtn');
    await page.click('#devMenu button:has(use[href="#i-info"])');
    await page.click('#ifRemove');
    await waitFor(page, () => visible(page, '#rmModal'));
    expect(await visible(page, '#rmGuards') && (await page.textContent('#rmGuards')).includes('Yang terdaftar sekarang: Raspberry Pi.'), 'dialog sesudah PC dikeluarkan: ' + await page.textContent('#rmGuards'));
  },

  // Wizard "Siapkan dan uji" (wakeprep.go): kartu, BIOS, uji.
  async 'siapkan bangun: kartu diatur, uji Sleep berhasil, lalu Shut down gagal'(ctx) {
    const st = baseState();
    st.settings.wakeOnLan = true;
    const wp = fakePrep(st);
    const { page } = await openGuards(ctx, st);
    const text = (sel) => page.textContent(sel);
    const facts = () => page.$$eval('#wpFacts > div', (l) => l.map((e) => e.children[1].textContent).join(' | '));
    const next = async (ms = 2100) => { await page.clock.runFor(ms); await settled(page); };
    expect((await text('#wpState')) === 'Belum diuji.', 'baris Pengaturan: ' + await text('#wpState'));
    await page.click('#setWakeCheck');
    await waitFor(page, () => visible(page, '#wpFacts'));
    expect((await text('#wpStep')) === 'Langkah 1 dari 3' && (await facts()) === 'Kabel | Belum | Belum | Nyala', 'keadaan kartu: ' + await facts());
    expect((await text('#wpGo')) === 'Atur sekarang' && !(await page.isChecked('#wpFast')) && /bisa terputus sebentar/.test(await text('#wpDrop')) && !(await visible(page, '#wpLink')), 'langkah pertama: ' + await text('#wpGo'));
    expect(/Fast Startup/.test(await text('#wpTips')), 'saran Fast Startup: ' + await text('#wpTips'));

    // izin Windows ditolak: tidak ada yang berubah, dan bisa dicoba lagi
    wp.refuse = true;
    await page.click('#wpGo');
    await waitFor(page, async () => /ditolak/.test(await text('#wpErr')));
    expect(/Izin Administrator ditolak/.test(await text('#wpErr')) && (await facts()) === 'Kabel | Belum | Belum | Nyala' && await page.isEnabled('#wpGo'), 'izin ditolak: ' + await text('#wpErr'));
    wp.refuse = false;
    await page.click('#wpGo');
    await waitFor(page, async () => wp.asked.length === 2);
    expect(/Menunggu izin/.test(await text('#wpDone')) && await page.isDisabled('#wpGo'), 'selagi menunggu: ' + await text('#wpDone'));
    wp.finish([{ card: 'Ethernet', what: 'wake', from: 'off', to: 'on' }, { card: 'Ethernet', what: 'magic', from: 'off', to: 'on' }]);
    for (let i = 0; i < 8 && !/ boleh /.test(await text('#wpDone')); i++) await next(1100);
    expect(wp.asked[1].card === wp.facts.cards[0].id && wp.asked[1].noFast === false, 'yang diminta: ' + JSON.stringify(wp.asked));
    expect((await text('#wpDone')) === 'Ethernet boleh membangunkan PC ini.Ethernet bereaksi pada sinyal menyala.' && (await facts()) === 'Kabel | Ya | Ya | Nyala', 'laporannya: ' + await text('#wpDone') + ' / ' + await facts());
    expect((await text('#wpGo')) === 'Lanjut' && (await text('#wpLink')) === 'Kembalikan setelan semula', 'sesudah diatur: ' + await text('#wpGo'));
    await page.check('#wpFast');
    expect((await text('#wpGo')) === 'Atur sekarang', 'Fast Startup dicentang: ' + await text('#wpGo'));
    await page.uncheck('#wpFast');

    await page.click('#wpGo');
    const bios = await text('#wpBios');
    expect(await visible(page, '#wpBios') && /Wake on LAN/.test(bios) && /Power On by PCI-E/.test(bios) && /ErP/.test(bios) && /Deep Sleep/.test(bios), 'daftar BIOS: ' + bios);
    await page.click('#wpGo');
    await waitFor(page, () => page.isEnabled('#wpSleepGo'));
    expect((await text('#wpGuard')) === 'Penjaga untuk ujinya: Raspberry Pi.' && (await text('#wpSleepRes')) === 'belum diuji' && (await text('#wpOffRes')) === 'belum diuji', 'sebelum diuji: ' + await text('#wpGuard'));

    // Sleep: ditanyakan dulu, dan Batal tidak mengirim apa pun
    await page.click('#wpSleepGo');
    expect(/Raspberry Pi membangunkannya 30 detik kemudian/.test(await text('#wpAsk')) && /Windows membangunkan PC ini sesudah 3 menit/.test(await text('#wpAskNote')), 'pertanyaannya: ' + await text('#wpAsk'));
    await page.click('#wpNext');
    expect(!wp.tests.length && await visible(page, '#wpRows'), 'Batal tetap menguji');
    await page.click('#wpSleepGo');
    await page.click('#wpGo');
    await waitFor(page, async () => /sedang berjalan/.test(await text('#wpVerdict')));
    expect(wp.tests.length === 1 && wp.tests[0].kind === 'sleep' && wp.tests[0].card === wp.facts.cards[0].id && await page.isDisabled('#wpOffGo'), 'selagi diuji: ' + JSON.stringify(wp.tests));
    wp.result('sleep', 'ok');
    for (let i = 0; i < 8 && !/Berhasil/.test(await text('#wpVerdict')); i++) await next();
    expect(/membangunkan PC ini dari Sleep/.test(await text('#wpVerdict')) && (await text('#wpSleepRes')) === 'bisa dari Sleep, 17 Des 2026', 'berhasil: ' + await text('#wpSleepRes'));
    // Windows menyebut kartu lain sebagai yang membangunkannya: namanya ikut disebut
    wp.notes.sleep.via = 'Wi-Fi';
    await page.click('#wpNext'); await page.click('#wpNext');
    await page.click('#wpModal [data-close]');
    await page.click('#setWakeCheck');
    await waitFor(page, async () => /lewat/.test(await text('#wpState')));
    expect(/^Hasil uji: bisa dari Sleep lewat Wi-Fi; Shut down belum diuji\.$/.test(await text('#wpState')), 'baris Pengaturan: ' + await text('#wpState'));
    await waitFor(page, () => visible(page, '#wpFacts'));
    await page.click('#wpGo'); await page.click('#wpGo');
    await waitFor(page, () => page.isEnabled('#wpOffGo'));
    expect((await text('#wpSleepRes')) === 'bisa dari Sleep lewat Wi-Fi, 17 Des 2026', 'kartu lain: ' + await text('#wpSleepRes'));
    delete wp.notes.sleep.via;

    // Shut down: teksnya menyebut harus ada orang; hasilnya datang saat dasbor dibuka lagi
    await waitFor(page, () => page.isEnabled('#wpOffGo'));
    await page.click('#wpOffGo');
    expect(/tetap mati, jadi harus ada orang di sini\. Kalau sesudah 5 menit PC ini masih mati, tekan tombol dayanya\./.test(await text('#wpAskNote')) && /seperti lewat Start › Shut down/.test(await text('#wpAsk')) && /Hasilnya tampil saat FarGrip dibuka lagi/.test(await text('#wpAsk')), 'pertanyaan Shut down: ' + await text('#wpAskNote'));
    await page.click('#wpGo');
    await waitFor(page, async () => /sedang dimatikan/.test(await text('#wpVerdict')));
    wp.result('off', 'fail', 'late');
    await reload(page);
    await waitFor(page, async () => /Gagal: sinyalnya tidak menyalakan/.test(await text('#toast')));
    expect(await visible(page, '#toast'), 'hasil Shut down saat dibuka lagi: ' + await text('#toast'));
    await page.click('#toast button');
    await waitFor(page, async () => await visible(page, '#wpTest') && await page.isEnabled('#wpOffGo'));
    expect((await text('#wpOffRes')) === 'gagal, 17 Des 2026' && /Pakai Sleep, bukan Shut down/.test(await text('#wpHint')), 'hanya Sleep yang berhasil: ' + await text('#wpHint'));
    await waitFor(page, async () => wp.notes.last === undefined);
    expect(wp.notes.last === undefined, 'hasil yang sudah tampil tidak ditandai terbaca');
    for (const theme of ['light', 'dark']) {
      await page.evaluate((v) => bdTheme.set(v), theme);
      const bad = await contrastIssues(page, '#wpModal', 4.5);
      expect(!bad.length, 'kontras ' + theme + ': ' + bad.join(' | '));
    }
    await page.click('#wpModal [data-close]');
    await page.click('#mainMenuBtn');
    await page.click('#mainMenu [data-go="set"]');
    expect(/bisa dari Sleep; gagal dari Shut down\. Pakai Sleep/.test(await text('#wpState')), 'baris Pengaturan: ' + await text('#wpState'));
  },

  async 'siapkan bangun: Wi-Fi, sedang diremote, dan setelan dikembalikan'(ctx) {
    const st = baseState();
    st.settings.wakeOnLan = true;
    st.local.sessions = 1;
    const wp = fakePrep(st);
    wp.facts.timer = false; wp.undo = true;
    Object.assign(wp.facts.cards[0], { wake: 'on', magic: 'on', fix: false });
    const { page } = await openGuards(ctx, st);
    const text = (sel) => page.textContent(sel);
    await page.click('#setWakeCheck');
    await waitFor(page, () => visible(page, '#wpFacts'));
    expect(/PERHATIAN: PC ini sedang diremote/.test(await text('#wpDrop')), 'peringatan selagi diremote: ' + await text('#wpDrop'));
    await page.selectOption('#wpPick', wp.facts.cards[1].id);
    expect(/hanya bisa dibangunkan dari Sleep, dan hanya di sebagian laptop\. Kabel LAN lebih baik/.test(await text('#wpTips')) && /^Wi-Fi/.test(await page.textContent('#wpFacts dd')), 'Wi-Fi: ' + await text('#wpTips'));
    await page.click('#wpLink');
    await waitFor(page, async () => wp.asked.length === 1);
    wp.undo = false;
    wp.facts.cards[1].up = false; // Wi-Fi-nya lepas: ujinya akan lewat kabel, dan hasilnya bukan milik kartu ini
    wp.finish([{ card: 'Ethernet', what: 'wake', from: 'on', to: 'off' }, { what: 'fast', from: 'off', to: 'on' }], 'Wi-Fi: kartu jaringannya sedang tidak terpasang');
    for (let i = 0; i < 8 && !(await text('#wpErr')); i++) { await page.clock.runFor(1100); await settled(page); }
    expect(wp.asked[0].action === 'undo' && (await text('#wpDone')) === 'Ethernet tidak lagi boleh membangunkan PC ini.Fast Startup dinyalakan lagi.' && /sedang tidak terpasang/.test(await text('#wpErr')) && !(await visible(page, '#wpLink')), 'dikembalikan: ' + await text('#wpDone') + ' / ' + await text('#wpErr'));
    await page.click('#wpGo');
    await page.click('#wpGo');
    await waitFor(page, async () => /sedang tidak tersambung/.test(await text('#wpGuard')));
    expect(/^Kartu ini sedang tidak tersambung ke jaringan/.test(await text('#wpGuard')) && !(await page.isEnabled('#wpSleepGo')) && !(await page.isEnabled('#wpOffGo')) && (await text('#wpGo')) === 'Cek lagi', 'kartu lepas: ' + await text('#wpGuard') + ' [' + await text('#wpGo') + ']');
    wp.facts.cards[1].up = true;
    await page.click('#wpGo');
    await waitFor(page, () => page.isEnabled('#wpSleepGo'));
    await page.click('#wpSleepGo');
    expect(/semua sesinya akan terputus.*tetap tidur: harus ada orang di sini/.test(await text('#wpAskNote')), 'diremote, tanpa pengatur waktu: ' + await text('#wpAskNote'));
    await page.setViewportSize({ width: 390, height: 700 });
    const over = await page.$eval('#wpModal .modal-body', (e) => e.scrollWidth - e.clientWidth);
    expect(over <= 0, 'dialognya melebar ' + over + 'px di layar sempit');
  },

  // Hasil uji Shut down yang hanya cocok jamnya ditanyakan, dan aplikasi yang mulai di tray menunggu jendelanya dibuka.
  async 'siapkan bangun: PC ini menyala sendiri atau tidak, sesudah mulai di tray'(ctx) {
    for (const [self, res, verdict] of [[true, 'bisa dari Shut down, 17 Des 2026', /^Berhasil/], [false, 'gagal, 17 Des 2026', /^Gagal: PC ini tidak menyala sendiri/]]) {
      const st = baseState(), wp = fakePrep(st);
      wp.result('off', '', 'ask');
      const { page } = await ctx.open(st, async (pg) => {
        await pg.clock.install({ time: new Date('2026-12-17T08:05:00Z').getTime() });
        await pg.addInitScript(() => { window.__hid = !sessionStorage.dibuka; Object.defineProperty(document, 'hidden', { get: () => window.__hid }); });
      });
      const text = (sel) => page.textContent(sel);
      const acts = () => st.log.filter((x) => x.url === '/api/local/wakeprep').map((x) => x.body.action);
      const open = async () => {
        await waitFor(page, () => visible(page, '#wpVerdict'));
        expect(/^Sesudah uji Shut down tanggal 17 Des 2026.*benar-benar mati dulu, lalu menyala sendiri/.test(await text('#wpVerdict')) && (await text('#wpGo')) === 'Ya, menyala sendiri' && (await text('#wpNext')) === 'Tidak' && !(await visible(page, '#wpRows')), 'pertanyaannya: ' + await text('#wpVerdict') + ' [' + await text('#wpGo') + ']');
      };
      await page.clock.runFor(60000); await settled(page);
      expect(!(await visible(page, '#wpModal')) && !acts().length, 'jendelanya masih di tray: ' + acts());
      await page.evaluate(() => { window.__hid = false; sessionStorage.dibuka = '1'; document.dispatchEvent(new Event('visibilitychange')); });
      await open();
      // ditutup tanpa dijawab: belum terbukti, dan ditanyakan lagi berikutnya
      await page.click('#wpModal [data-close]');
      expect((await page.textContent('#wpState')) === 'Hasil uji: Sleep belum diuji; Shut down belum terbukti.' && !!wp.notes.last, 'belum dijawab: ' + await text('#wpState'));
      await reload(page);
      await open();
      await page.click(self ? '#wpGo' : '#wpNext');
      await waitFor(page, () => visible(page, '#wpRows'));
      expect((await text('#wpOffRes')) === res && verdict.test(await text('#wpVerdict')) && st.log.some((x) => x.body && x.body.action === 'answer' && x.body.self === self), 'dijawab ' + self + ': ' + await text('#wpOffRes') + ' / ' + await text('#wpVerdict'));
      await waitFor(page, async () => acts().includes('seen'));
      expect(!wp.notes.last, 'hasilnya tidak ditandai terbaca');
    }
    // setelan kartunya diganti sesudah uji itu: pertanyaannya tidak berlaku lagi
    {
      const st = baseState(), wp = fakePrep(st);
      const { page } = await openGuards(ctx, st);
      const text = (sel) => page.textContent(sel);
      wp.result('off', '', 'ask');
      await page.click('#setWakeCheck');
      await waitFor(page, () => visible(page, '#wpFacts'));
      await page.click('#wpModal [data-close]'); // dibuka lagi: sekarang halamannya mengenal pertanyaan itu
      await page.click('#setWakeCheck');
      await waitFor(page, () => visible(page, '#wpFacts'));
      await page.click('#wpGo');
      await waitFor(page, async () => wp.asked.length === 1);
      wp.notes = {}; // Go tidak menyebutnya lagi (wakeTester.view)
      wp.finish([{ card: 'Ethernet', what: 'magic', from: 'off', to: 'on' }]);
      for (let i = 0; i < 8 && !/bereaksi/.test(await text('#wpDone')); i++) { await page.clock.runFor(1100); await settled(page); }
      await page.click('#wpGo');
      await page.click('#wpGo');
      await waitFor(page, () => page.isEnabled('#wpOffGo'));
      expect(await visible(page, '#wpRows') && !(await text('#wpVerdict')) && (await text('#wpOffRes')) === 'belum diuji', 'masih menanyakan uji dengan setelan lama: ' + await text('#wpVerdict'));
    }
    // hasil lain: pemberitahuannya juga menunggu
    const st = baseState(), wp = fakePrep(st);
    wp.result('off', 'fail', 'late');
    const { page } = await ctx.open(st, async (pg) => { await pg.addInitScript(() => { window.__hid = true; Object.defineProperty(document, 'hidden', { get: () => window.__hid }); }); });
    await settled(page);
    expect(!(await visible(page, '#toast')) && !!wp.notes.last, 'pemberitahuan di jendela yang tersembunyi');
    await page.evaluate(() => { window.__hid = false; document.dispatchEvent(new Event('visibilitychange')); });
    await waitFor(page, () => visible(page, '#toast'));
    expect(/^Gagal: sinyalnya tidak menyalakan/.test(await page.textContent('#toast')), 'sesudah dibuka: ' + await page.textContent('#toast'));
  },

  async 'siapkan bangun: pengatur waktu, Modern Standby, dan perlu dimulai ulang'(ctx) {
    const st = baseState();
    st.settings.wakeOnLan = true;
    const wp = fakePrep(st);
    const { page } = await openGuards(ctx, st);
    const text = (sel) => page.textContent(sel);
    await page.click('#setWakeCheck');
    await waitFor(page, () => visible(page, '#wpFacts'));
    await page.click('#wpGo');
    await waitFor(page, async () => wp.asked.length === 1);
    wp.finish([{ card: 'Ethernet', what: 'magic', from: 'off', to: 'on' }, { card: 'Ethernet', what: 'any', from: 'on', to: 'off' }], undefined, true);
    for (let i = 0; i < 8 && !/dimulai ulang/.test(await text('#wpDone')); i++) { await page.clock.runFor(1100); await settled(page); }
    expect(/^Berlaku sesudah PC ini dimulai ulang:Ethernet bereaksi/.test(await text('#wpDone')) && /bukan lalu lintas jaringan biasa\./.test(await text('#wpDone')), 'perlu dimulai ulang: ' + await text('#wpDone'));
    // janji pengatur waktu tidak bisa dipenuhi: PC ini belum ditidurkan, dan pertanyaannya berganti
    wp.noTimer = true;
    await page.click('#wpGo');
    await page.click('#wpGo');
    await waitFor(page, () => page.isEnabled('#wpSleepGo'));
    await page.click('#wpSleepGo');
    await page.click('#wpGo');
    await waitFor(page, async () => /tetap tidur/.test(await text('#wpAskNote')));
    expect(!wp.tests.length && await visible(page, '#wpAsk') && /tetap tidur: harus ada orang/.test(await text('#wpAskNote')) && /pengatur waktu/.test(await text('#wpTestErr')), 'tanpa pengatur waktu: ' + await text('#wpAskNote'));
    await page.click('#wpGo');
    await waitFor(page, async () => wp.tests.length === 1);
    expect(wp.tests.length === 1 && wp.tests[0].timer === false, 'sesudah ditanya lagi: ' + JSON.stringify(wp.tests));
    wp.result('sleep', '', 'unsure');
    for (let i = 0; i < 8 && !/tidak mencatat/.test(await text('#wpVerdict')); i++) { await page.clock.runFor(2100); await settled(page); }
    await page.click('#wpModal [data-close]');
    Object.assign(wp.facts, { sleep: false, standby: true });
    wp.facts.cards[0].advice = ['locked', 'standby'];
    await page.click('#setWakeCheck');
    await waitFor(page, async () => /Modern Standby/.test(await text('#wpTips')));
    expect(/Allow the computer to turn off this device/.test(await text('#wpTips')), 'saran Device Manager: ' + await text('#wpTips'));
    await page.click('#wpGo');
    await page.click('#wpGo');
    await waitFor(page, () => page.isEnabled('#wpOffGo'));
    expect(!(await visible(page, '#wpSleepGo')) && /tidak bisa diuji/.test(await text('#wpSleepRes')) && await page.isEnabled('#wpOffGo'), 'Modern Standby: ' + await text('#wpSleepRes'));
  },

  // Tanpa penjaga yang cocok ujinya tidak bisa dimulai, dan sebabnya disebut.
  async 'siapkan bangun: tanpa penjaga, versi lama, dan izin yang mati'(ctx) {
    const st = baseState(), wp = fakePrep(st);
    wp.guard = { why: 'none', relays: [] };
    const { page } = await openGuards(ctx, st);
    const text = (sel) => page.textContent(sel);
    expect(!(await visible(page, '#wpState')), 'izinnya mati dan belum pernah diuji: tidak ada yang perlu ditulis');
    // menyalakan izinnya menawarkan wizard ini
    await page.click('.tgl:has(#setWake)');
    await waitFor(page, async () => /Siapkan dan uji/.test(await text('#toast')));
    await page.click('#toast button');
    await waitFor(page, () => visible(page, '#wpFacts'));
    await page.click('#wpNext');
    await page.click('#wpGo');
    const why = async (re, name, go) => {
      await waitFor(page, async () => re.test(await text('#wpGuard')));
      expect(re.test(await text('#wpGuard')) && await page.isDisabled('#wpSleepGo') && await page.isDisabled('#wpOffGo') && (await text('#wpGo')) === go, name + ': ' + await text('#wpGuard') + ' [' + await text('#wpGo') + ']');
    };
    await why(/butuh penjaga di jaringan ini, dan tidak ada yang sedang menyala/, 'tanpa penjaga', 'Cek lagi');
    expect((await text('#wpLink')) === 'Tambah penjaga', 'tautan Tambah penjaga');
    for (const [code, re] of [['old', /masih versi lama.*Perbarui FarGrip di sana/], ['hub', /Server FarGrip-mu masih versi lama.*Perbarui server/], ['unknown', /Belum pasti ada penjaga/], ['key', /belum punya kunci/], ['login', /Masuk akun dulu/]]) {
      wp.guard = { why: code, relays: [] };
      await page.click('#wpGo');
      await why(re, code, 'Cek lagi');
    }
    wp.guard = { why: 'off', relays: [] };
    st.settings.wakeOnLan = false;
    await page.evaluate(() => { document.querySelector('#wpModal [data-close]').click(); document.querySelector('#mainMenu [data-go="set"]').click(); });
    await settled(page);
    await page.click('#setWakeCheck');
    await waitFor(page, () => visible(page, '#wpFacts'));
    await page.click('#wpNext');
    await page.click('#wpGo');
    await why(/masih mati\. Nyalakan dulu/, 'izinnya mati', 'Nyalakan izinnya');
    wp.guard = { why: '', relays: ['100000000001'], guards: [{ id: '100000000001', name: 'Raspberry Pi' }] };
    await page.click('#wpGo');
    for (let i = 0; i < 6 && !(await page.isEnabled('#wpSleepGo')); i++) { await page.clock.runFor(1100); await settled(page); }
    expect(st.settings.wakeOnLan === true && await page.isEnabled('#wpSleepGo'), 'izin dinyalakan dari wizard: ' + await text('#wpGuard'));
    // penjaganya mati tepat sebelum diuji: PC ini tidak ditidurkan
    wp.late = { why: 'none', relays: [] };
    await page.click('#wpSleepGo');
    await page.click('#wpGo');
    await why(/tidak ada yang sedang menyala/, 'penjaga baru saja mati', 'Cek lagi');
    await page.click('#wpLink');
    await waitFor(page, () => visible(page, '#wkModal'));
    expect(!(await visible(page, '#wpModal')) && (await page.inputValue('#wkKind')) === 'guard', '"Tambah penjaga" tidak membuka dialognya');
  },

  // Baris "Bahasa / Language" di Pengaturan
  async 'bahasa: diganti dari Pengaturan, dasbor dimuat ulang dan kembali ke sana'(ctx) {
    const st = baseState();
    // sesi yang sudah jalan tidak boleh merebut halaman sesudah dimuat ulang
    st.local.sessions = 1; st.local.live = [{ sid: 's1', from: 'PC-LAIN (192.168.1.7)', since: Date.now() - 60000 }];
    // jawaban /api/local selalu datang sesudah jawaban akun: halamannya sudah digambar sekali tanpa daftar sesi
    st.routes = { '/api/local': (req, res, body, json) => setTimeout(() => json(st.local), 300) };
    // pesan ke aplikasi dari halaman sebelum dimuat ulang ikut dicatat
    const { page } = await ctx.open(st, (pg) => pg.addInitScript(() => {
      const send = window.chrome.webview.postMessage;
      window.chrome.webview.postMessage = (s) => { sessionStorage.setItem('uji.kabar', (sessionStorage.getItem('uji.kabar') || '') + s + '\n'); send(s); };
    }));
    const told = () => page.evaluate(() => (sessionStorage.getItem('uji.kabar') || '').split('\n').filter(Boolean).map((s) => JSON.parse(s)).filter((m) => m.cmd === 'lang').map((m) => m.text).join());
    const box = () => page.$eval('#setLang', (e) => e.value);
    expect((await told()) === 'id' && (await box()) === 'id', 'bahasa awal: ' + await told() + ' / ' + await box());
    const ganti = async (v) => {
      await page.click('#mainMenuBtn');
      await page.click('#mainMenu [data-go="set"]');
      await waitFor(page, () => visible(page, '#setLang'));
      await Promise.all([page.waitForNavigation(), page.selectOption('#setLang', v)]);
      await settled(page);
    };
    await ganti('en');
    const look = () => page.evaluate(() => [document.documentElement.lang, localStorage.getItem('bd.lang'), sessionStorage.getItem('bd.langSwitched'), document.querySelector('#toast').hidden ? '' : document.querySelector('#toast').textContent].join('|'));
    expect((await look()) === 'en|en||Language changed' && (await box()) === 'en', 'sesudah memilih English: ' + await look());
    expect(await visible(page, '#vSet') && await visible(page, '#setLang'), 'tidak kembali ke Pengaturan');
    await waitFor(page, async () => /^Current version/.test(await page.textContent('#setVer')));
    expect((await page.textContent('#setVer')) === 'Current version: 1.0.0.', 'isi Pengaturan tidak dimuat: ' + await page.textContent('#setVer'));
    expect((await told()) === 'id,en,en', 'kabar ke aplikasi (saat dibuka, saat dipilih, saat dibuka lagi): ' + await told());
    await page.waitForTimeout(1200); // render berkala
    expect(await visible(page, '#vSet'), 'sesi yang sudah jalan merebut halaman');
    if (process.env.BD_SHOT_DIR) await page.screenshot({ path: path.join(process.env.BD_SHOT_DIR, 'pengaturan-inggris.png') });
    // dimuat ulang tanpa berganti bahasa: halaman awal seperti biasa
    await reload(page);
    expect(!(await visible(page, '#vSet')) && (await box()) === 'en', 'Pengaturan terbuka lagi tanpa diminta');
    await ganti('id');
    expect((await look()) === 'id|id||Bahasa diganti' && await visible(page, '#vSet'), 'kembali ke Indonesia: ' + await look());
    // katalognya tidak sampai: dikatakan apa adanya
    st.routes['/i18n-en-shell.js'] = (req, res) => { res.writeHead(404); res.end(); };
    await ganti('en');
    expect(/^id\|id\|\|Bahasa Inggris tidak berhasil dimuat/.test(await look()) && (await box()) === 'id', 'katalog hilang: ' + await look());
    // pilihannya ikut kembali, jadi tidak berganti sendiri nanti, dan English bisa dipilih lagi
    delete st.routes['/i18n-en-shell.js'];
    await reload(page);
    expect(/^id\|id\|/.test(await look()), 'berganti sendiri sesudah gagal: ' + await look());
    await ganti('en');
    expect((await look()) === 'en|en||Language changed', 'tidak bisa dicoba lagi: ' + await look());
  },

  async 'bahasa: ditolak selagi permintaan sambungan menunggu, atau bila tidak bisa disimpan'(ctx) {
    const st = baseState();
    const { page } = await ctx.open(st, (pg) => pg.addInitScript(() => {
      const set = Storage.prototype.setItem;
      Storage.prototype.setItem = function (k, v) { if (k === 'bd.lang' && !window.__bisa) throw new Error('penyimpanan penuh'); return set.call(this, k, v); };
    }));
    await page.click('#mainMenuBtn');
    await page.click('#mainMenu [data-go="set"]');
    await waitFor(page, () => visible(page, '#setLang'));
    await page.evaluate(() => { window.__sama = true; });
    const pilih = async () => { await page.selectOption('#setLang', 'en'); return page.evaluate(() => [window.__sama, document.querySelector('#setLang').value, localStorage.getItem('bd.lang'), document.querySelector('#toast').textContent, window.__posts.filter((m) => m.cmd === 'lang').length].join('|')); };
    let got = await pilih();
    expect(got === 'true|id||Pilihan bahasa tidak bisa disimpan di PC ini.|1', 'simpanan gagal: ' + got);
    await page.evaluate(() => { window.__bisa = true; window.shell.askApprove('ab12', 'PC-LAIN (192.168.1.7)', ''); });
    got = await pilih();
    expect(got === 'true|id||Jawab dulu permintaan sambungan yang sedang menunggu, lalu ganti bahasa.|1', 'permintaan menunggu: ' + got);
    expect(await visible(page, '#apModal'), 'permintaan yang menunggu tidak ditampilkan lagi');
    expect(!(await posts(page)).some((m) => m && m.cmd === 'approve'), 'mengganti bahasa menjawab permintaannya');
    await page.click('#apDeny');
    await Promise.all([page.waitForNavigation(), page.selectOption('#setLang', 'en')]);
    await settled(page);
    expect((await page.evaluate(() => bdLang.lang)) === 'en', 'sesudah dijawab, bahasa tetap tidak bisa diganti');
  },

  // Bahasa Inggris: kalimat dengan nama dan jumlah, dan teks dari Go. Yang disimpan dan dibandingkan tetap teks aslinya.
  async 'bahasa: dasbor berbahasa Inggris'(ctx) {
    const st = baseState(), t = [];
    st.storage = { 'bd.lang': 'en' };
    st.devices = [{ id: '777888999', name: 'PC-GUDANG', online: true, count: 1 }, { id: '777888998', name: 'PC-TOKO', online: true, count: 2 }, { id: '777888997', name: 'PC-LAMA', out: true, last: Math.floor(Date.now() / 1000) }];
    const failed = 'Update ke versi 1.1.0 tidak berhasil';
    st.routes = {
      '/api/local/update': (req, res, body, json) => json({ current: '1.0.0', latest: '1.1.0', newer: true, error: failed, failed }),
      '/i18n-en-host.js': (req, res) => {
        res.writeHead(200, { 'Content-Type': 'text/javascript' });
        res.end(`bdLang.addHost('en', 'host', ${JSON.stringify({ [failed]: 'The update to 1.1.0 failed', 'exe lama tertahan': 'the old exe is in use' })}, [["Menyalin {rest}", "Copying {rest}"]]);`);
      },
    };
    const svc = mockService(st, (n) => (n < 3 ? { installed: false, running: false, agent: false, progress: 'Menyalin ffmpeg' } : { installed: false, running: false, agent: false, result: 'gagal: exe lama tertahan' }));
    const { page } = await ctx.open(st, watchToasts(t));
    const side = await page.$$eval('#devList .dev-item', (l) => l.map((b) => b.title + ' / ' + ((b.querySelector('.live-badge') || {}).title || '')));
    const want = ['PC-GUDANG, account / 1 device is controlling that PC', 'PC-TOKO, account / 2 devices are controlling that PC', 'PC-LAMA, signed out / '];
    expect(want.every((x) => side.includes(x)), 'daftar perangkat: ' + JSON.stringify(side));
    // kabar gagal dari Go tampil dalam bahasa Inggris, dan "Nanti" tetap mengenalinya di cek berikutnya
    await waitFor(page, () => visible(page, '#updBanner'));
    expect((await page.textContent('#updBannerText')) === 'The update to 1.1.0 failed' && (await page.textContent('#updBannerGo')) === 'Try again', 'pemberitahuan update: ' + await page.textContent('#updBanner'));
    await page.click('#updBannerLater');
    await page.clock.fastForward(5 * 60 * 1000);
    await waitFor(page, () => page.waiting.size === 0);
    await page.waitForTimeout(200);
    expect(!(await visible(page, '#updBanner')), '"Nanti" tidak berlaku: ' + await page.textContent('#updBannerText'));
    // tahap dan hasil pemasangan layanan
    await askInstall(page, svc);
    await advance(page, 20000, () => t.some((x) => /^Failed/.test(x)));
    expect(t.includes('Copying ffmpeg') && t.includes('Failed: the old exe is in use'), 'kabar pemasangan: ' + JSON.stringify(t));
    // aksi daya: satu kalimat utuh per aksi
    await page.evaluate(() => window.shell.relay('status', '777888999', ['x', true, 'acct-other']));
    expect(await visible(page, '#imModal') && (await page.textContent('#imTitle')) === "The device that answered isn't PC-GUDANG", 'dialog menurut kode: ' + await page.textContent('#imTitle'));
    await page.click('#imModal [data-close]');
    await page.click('#devList .dev-item[title^="PC-GUDANG"]');
    await page.click('#devActions [data-act="more"]');
    await page.click('#toolsModal [data-pw="sleep"]');
    expect((await page.textContent('#cfTitle')) === 'Put PC-GUDANG to sleep?' && (await page.textContent('#cfGo')) === 'Sleep', 'dialog Sleep: ' + await page.textContent('#cfTitle'));
    // katalog dasbor lengkap: tidak ada teks shell.js yang dicari tanpa hasil (yang tersisa milik app.js)
    const missing = await page.evaluate(() => [...bdLang.missing]);
    const own = fs.readFileSync(path.join(WEB, 'shell.js'), 'utf8');
    expect(!missing.some((k) => own.includes("tr('" + k + "'")), 'tanpa versi Inggris: ' + missing.filter((k) => own.includes("tr('" + k + "'")).join(' | '));
  },

  // Teks tetap di index.html (web/i18n-en-html.js) dan tulisan yang dicetak shell.css; teks dari skrip tidak diperiksa di sini
  async 'pengaturan: teks tetap dan tulisan CSS dalam bahasa Inggris'(ctx) {
    for (const [lang, want] of [
      ['id', { nav: 'Perangkat', out: 'Keluar', quit: 'Keluar', hint: 'Belum pasang di PC itu? Unduh FarGrip untuk Windows, gratis. ID dan password tampil di jendela FarGrip di PC tersebut.', on: 'Nyala', off: 'Mati', or: 'atau', none: 'Belum diatur' }],
      ['en', { nav: 'Devices', out: 'Sign out', quit: 'Quit', hint: 'Not installed on that PC yet? Download FarGrip for Windows, free of charge. The ID and password are shown in the FarGrip window on that PC.', on: 'On', off: 'Off', or: 'or', none: 'Not set' }],
    ]) {
      const st = baseState();
      st.storage = { ...st.storage, 'bd.lang': lang };
      const { page } = await ctx.open(st);
      await page.click('#mainMenuBtn');
      await page.click('#mainMenu [data-go="set"]');
      await waitFor(page, () => page.$('#hkList .keys'));
      const got = await page.evaluate(() => {
        const text = (sel) => document.querySelector(sel).textContent.replace(/\s+/g, ' ').trim();
        const css = (e) => getComputedStyle(e, '::before').content.replace(/"/g, '');
        const box = document.querySelector('#setAwake'), word = box.closest('.tgl').querySelector('.tgl-txt');
        const print = (on) => { box.checked = on; return css(word); };
        const keys = document.querySelector('#hkList .keys'); keys.textContent = '';
        return { nav: text('[data-view="all"] span'), out: text('#acctLogout'), quit: text('#vMe [data-me="quit"]'), hint: text('#dlHint'),
          on: print(true), off: print(false), or: css(document.querySelector('.keys + .keys')), none: css(keys) };
      });
      expect(JSON.stringify(got) === JSON.stringify(want), lang + ': ' + JSON.stringify(got));
    }
  },

  // Kartu PC remote memakai wallpaper PC itu: PC itu mengirim JPEG kecil per potongan saat sesi mulai, jendela sesi
  // merakit dan menyimpannya per ID. Data yang bukan JPEG base64 / potongan tidak sah tidak disimpan.
  async 'wallpaper: dikirim PC remote saat sesi, disimpan per PC'(ctx) {
    const st = baseState();
    const { page } = await openSession(ctx, st);
    await waitFor(page, () => sessionUp(page));
    await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), hostInfo('ok'));
    const b64 = await page.evaluate(() => {
      const c = document.createElement('canvas'); c.width = 64; c.height = 36;
      const g = c.getContext('2d'); g.fillStyle = '#c03'; g.fillRect(0, 0, 32, 36); g.fillStyle = '#03c'; g.fillRect(32, 0, 32, 36);
      return c.toDataURL('image/jpeg').split(',')[1];
    });
    const push = (m) => page.evaluate((x) => window.__pcs[0].dcs.ctrl.push(x), m);
    const stored = () => page.evaluate(() => localStorage.getItem('bd.wall.444555666'));
    const half = Math.ceil(b64.length / 2);
    // bukan JPEG / di luar batas: diabaikan
    await push({ t: 'wall', i: 0, n: 1, d: 'PHNjcmlwdD5hbGVydCgxKTwvc2NyaXB0Pg==' });
    await push({ t: 'wall', i: 5, n: 2, d: b64 });
    await push({ t: 'wall', i: 0, n: 99, d: b64 });
    await page.waitForTimeout(50);
    expect((await stored()) === null, 'data yang bukan wallpaper JPEG tersimpan: ' + String(await stored()).slice(0, 60));
    // dua potongan, urutan terbalik
    await push({ t: 'wall', i: 1, n: 2, d: b64.slice(half) });
    await page.waitForTimeout(30);
    expect((await stored()) === null, 'tersimpan sebelum semua potongan datang');
    await push({ t: 'wall', i: 0, n: 2, d: b64.slice(0, half) });
    await waitFor(page, async () => (await stored()) !== null);
    expect((await stored()) === 'data:image/jpeg;base64,' + b64, 'wallpaper tidak tersimpan utuh');
  },

  // Dasbor: kartu PC lewat ID + password memakai wallpaper dari sesi terakhir; mesin akun memakai wallpaper dari hub dan
  // salinan sesi sebagai cadangan bila hub gagal; tanpa keduanya ikon PC. Wallpaper baru dari jendela sesi langsung
  // dipakai kartu yang sedang terbuka.
  async 'wallpaper: kartu PC remote memakai wallpaper-nya'(ctx) {
    const st = baseState();
    // JPEG sungguhan (gambar yang gagal dimuat kembali ke ikon PC)
    const genCtx = await ctx.browser.newContext();
    const made = await (await genCtx.newPage()).evaluate(() => ['#c03', '#03c', '#0a3'].map((c) => {
      const cv = document.createElement('canvas'); cv.width = 32; cv.height = 18;
      const g = cv.getContext('2d'); g.fillStyle = c; g.fillRect(0, 0, 32, 18);
      return cv.toDataURL('image/jpeg');
    }));
    await genCtx.close();
    const jpg = (name) => made[['merah', 'biru', 'hijau'].indexOf(name)];
    st.storage = {
      'bd.devices': JSON.stringify([{ id: '444555666', name: 'PC-KANTOR', last: 1, quick: [] }, { id: '222333444', name: 'PC-GUDANG', last: 1, quick: [] }]),
      'bd.sel': '444555666',
      'bd.wall.444555666': jpg('merah'), 'bd.wall.777888999': jpg('biru'),
    };
    st.devices = [{ id: '777888999', name: 'LAPTOP-RUMAH', online: true, count: 0 }];
    const { page } = await ctx.open(st);
    const src = () => page.getAttribute('#previewImg', 'src');
    await waitFor(page, async () => (await src()) === jpg('merah'));
    expect((await src()) === jpg('merah'), 'PC lewat ID + password tanpa wallpaper: ' + String(await src()).slice(0, 40));
    // mesin akun: hub dulu; hub 404 di server tiruan, jadi cadangan salinan sesi
    await page.click('#devList .dev-item[title^="LAPTOP-RUMAH"]');
    await waitFor(page, async () => (await src()) === jpg('biru'), 4000);
    expect((await src()) === jpg('biru'), 'mesin akun tanpa cadangan wallpaper: ' + String(await src()).slice(0, 60));
    // belum pernah disambung: ikon PC
    await page.click('#devList .dev-item[title^="PC-GUDANG"]');
    await waitFor(page, async () => (await src()) === null);
    expect((await src()) === null && (await page.$eval('#preview .ph svg', (s) => s.getBoundingClientRect().width > 40 && getComputedStyle(s).visibility === 'visible')), 'PC tanpa wallpaper tidak memakai ikon PC');
    // jendela sesi (dokumen lain, origin sama; di sini iframe) menyimpan wallpaper baru: kartu yang terbuka langsung ikut
    await page.evaluate(async (v) => {
      const f = document.createElement('iframe'); f.src = '/style.css'; f.hidden = true;
      const loaded = new Promise((r) => { f.onload = r; });
      document.body.append(f); await loaded;
      f.contentWindow.localStorage.setItem('bd.wall.222333444', v);
      f.remove();
    }, jpg('hijau'));
    await waitFor(page, async () => (await src()) === jpg('hijau'));
    expect((await src()) === jpg('hijau'), 'kartu tidak memakai wallpaper baru dari jendela sesi');
  },

  // Gambar di dasbor tidak bisa diseret seperti gambar di halaman web: wallpaper di kartu PC offline (tanpa lapisan
  // hover di atasnya) dulu bisa ditarik keluar dengan bayangan gambar. Diuji dengan seret mouse sungguhan.
  async 'wallpaper: gambar di kartu tidak bisa diseret'(ctx) {
    const st = baseState();
    const genCtx = await ctx.browser.newContext();
    const jpg = await (await genCtx.newPage()).evaluate(() => {
      const cv = document.createElement('canvas'); cv.width = 64; cv.height = 36;
      const g = cv.getContext('2d'); g.fillStyle = '#777'; g.fillRect(0, 0, 64, 36);
      return cv.toDataURL('image/jpeg');
    });
    await genCtx.close();
    st.storage = {
      'bd.devices': JSON.stringify([{ id: '777888999', name: 'PC-RUMAH', last: 1, quick: [] }]),
      'bd.sel': '777888999',
      'bd.wall.777888999': jpg,
    };
    const { page } = await ctx.open(st);
    await waitFor(page, async () => (await page.getAttribute('#previewImg', 'src')) === jpg);
    expect(await page.evaluate(() => document.querySelector('#preview').disabled), 'kartu PC offline tidak nonaktif');
    await page.evaluate(() => { window.__drags = []; window.addEventListener('dragstart', (e) => window.__drags.push(e.defaultPrevented)); });
    const b = await page.locator('#previewImg').boundingBox();
    const x = b.x + b.width * 0.3, y = b.y + b.height * 0.4;
    const hit = await page.evaluate(([px, py]) => { const el = document.elementFromPoint(px, py); return el && el.id; }, [x, y]);
    expect(hit === 'previewImg', 'titik seret bukan di gambar wallpaper: ' + hit);
    await page.mouse.move(x, y);
    await page.mouse.down();
    await page.mouse.move(x + 80, y + 50, { steps: 10 });
    await page.mouse.up();
    const drags = await page.evaluate(() => window.__drags);
    expect(!drags.some((prevented) => !prevented), 'wallpaper di kartu bisa diseret (' + drags.length + ' dragstart)');
    // semua gambar di dasbor, termasuk wallpaper PC ini
    const loose = await page.evaluate(() => [...document.images]
      .filter((i) => i.draggable && getComputedStyle(i).webkitUserDrag !== 'none').map((i) => i.id || i.src.slice(0, 40)));
    expect(loose.length === 0, 'gambar yang masih bisa diseret: ' + loose.join(', '));
  },

  // Lapor bug / saran dari dasbor: menu ☰, Bug / Saran (log ikut untuk bug), gambar lewat pilih berkas dan Ctrl+V
  // (diubah ke JPEG, maks 3, bisa dihapus), pratinjau data yang dikirim, galat dari hub tetap menyimpan isian, nomor
  // laporan setelah terkirim, dan hub tanpa HTTPS menolak sebelum dikirim.
  async 'laporan: lapor bug dari dasbor dengan gambar dan log'(ctx) {
    const st = baseState();
    st.jeda = 150; // jawaban selalu terlambat: isi dialog yang lupa ditunggu ketahuan di tiap putaran, bukan gagal acak
    const fb = fakeFeedback(st);
    const png = await pngOf(ctx.browser, 900, 600, '#c03');
    const { page } = await ctx.open(st);
    await page.click('#mainMenuBtn');
    await page.click('#mainMenu [data-go="report"]');
    await waitFor(page, () => visible(page, '#fbModal'));
    await waitFor(page, async () => fb.gets.length > 0);
    const focused = () => page.evaluate(() => document.activeElement.id === 'fbText');
    await waitFor(page, focused);
    expect(await focused(), 'kursor tidak di kotak cerita');
    expect((await page.getAttribute('[data-fbkind="bug"]', 'aria-pressed')) === 'true' && (await page.isChecked('#fbLog')), 'bawaan: Bug dengan log');
    await waitFor(page, async () => /hub\.contoh\.id/.test(await page.textContent('#fbHub'))); // baru terisi setelah jawabannya diproses
    expect(/hub\.contoh\.id/.test(await page.textContent('#fbHub')), 'tujuan laporan tidak disebut: ' + (await page.textContent('#fbHub')));
    // saran: log tidak ikut (selama belum diubah sendiri)
    await page.click('[data-fbkind="saran"]');
    expect(!(await page.isChecked('#fbLog')) && /usul|ditambah/.test(await page.getAttribute('#fbText', 'placeholder')), 'saran: log / petunjuk');
    await page.click('[data-fbkind="bug"]');
    expect(await page.isChecked('#fbLog'), 'bug: log tidak kembali dicentang');
    // kosong: ditolak tanpa dikirim
    await page.click('#fbGo');
    expect(/Ceritakan dulu/.test(await page.textContent('#fbErr')) && fb.posts.length === 0, 'laporan kosong: ' + (await page.textContent('#fbErr')));
    await page.fill('#fbText', 'Task Manager di PC remote tidak bisa diklik');
    await page.fill('#fbContact', 'wa 0812');
    // gambar: pilih berkas, lalu tempel
    await page.setInputFiles('#fbFile', { name: 'layar.png', mimeType: 'image/png', buffer: png });
    await waitFor(page, async () => (await page.$$('#fbImgs .fb-img')).length === 1);
    await page.evaluate(async () => {
      const c = document.createElement('canvas'); c.width = 60; c.height = 40; c.getContext('2d').fillRect(0, 0, 60, 40);
      const blob = await new Promise((ok) => c.toBlob(ok, 'image/png'));
      const dt = new DataTransfer(); dt.items.add(new File([blob], 'image.png', { type: 'image/png' }));
      document.querySelector('#fbText').dispatchEvent(new ClipboardEvent('paste', { clipboardData: dt, bubbles: true, cancelable: true }));
    });
    await waitFor(page, async () => (await page.$$('#fbImgs .fb-img')).length === 2);
    expect((await page.inputValue('#fbText')) === 'Task Manager di PC remote tidak bisa diklik', 'tempel gambar mengubah teks');
    await page.setInputFiles('#fbFile', [{ name: 'a.png', mimeType: 'image/png', buffer: png }, { name: 'b.png', mimeType: 'image/png', buffer: png }]);
    await waitFor(page, async () => /Maksimal 3/.test(await page.textContent('#fbErr')));
    expect((await page.$$('#fbImgs .fb-img')).length === 3 && !(await page.$('#fbImgs .fb-add')), 'batas 3 gambar');
    await page.click('#fbImgs .fb-img:nth-child(3) .x');
    expect((await page.$$('#fbImgs .fb-img')).length === 2 && !!(await page.$('#fbImgs .fb-add')), 'hapus gambar');
    // pratinjau data yang ikut
    await page.click('#fbPrevBtn');
    const prev = await page.textContent('#fbPrev');
    expect(prev.includes('Windows 11 23H2 (build 22631)') && prev.includes('gilang@contoh.id') && prev.includes('host jalan') && prev.includes('2 gambar'), 'pratinjau: ' + prev);
    await page.uncheck('#fbLog');
    expect((await page.textContent('#fbPrev')).includes('Log tidak disertakan') && !(await page.textContent('#fbPrev')).includes('host jalan'), 'pratinjau tanpa log');
    await page.check('#fbLog');
    // hub menolak: pesan tampil, isian tetap
    fb.fail = 'Hub tidak bisa dihubungi. Periksa internet, lalu coba lagi.';
    await page.click('#fbGo');
    await waitFor(page, async () => /Hub tidak bisa dihubungi/.test(await page.textContent('#fbErr')));
    expect((await page.inputValue('#fbText')).startsWith('Task Manager') && (await page.$$('#fbImgs .fb-img')).length === 2, 'isian hilang setelah gagal');
    // terkirim
    fb.fail = '';
    await page.click('#fbGo');
    await waitFor(page, () => visible(page, '#fbDone'));
    expect((await page.textContent('#fbRef')) === 'BD-20261218-K3F9QZ', 'nomor laporan');
    const body = fb.posts[fb.posts.length - 1];
    expect(body.kind === 'bug' && body.text === 'Task Manager di PC remote tidak bisa diklik' && body.contact === 'wa 0812' && body.from === 'dasbor' &&
      body.includeLog === true && !body.session, 'isi laporan: ' + JSON.stringify({ ...body, images: (body.images || []).length }));
    expect(body.images.length === 2 && body.images.every((b) => b.startsWith('/9j/') && b.length * 0.75 < 1400 * 1024), 'gambar bukan JPEG kecil');
    await page.click('#fbDoneClose');
    expect(!(await visible(page, '#fbModal')), 'dialog tidak tertutup');
    // dibuka lagi: kosong
    await page.click('#mainMenuBtn');
    await page.click('#mainMenu [data-go="report"]');
    await waitFor(page, () => visible(page, '#fbForm'));
    expect((await page.inputValue('#fbText')) === '' && (await page.$$('#fbImgs .fb-img')).length === 0, 'isian lama tersisa setelah terkirim');
    // draf tidak hilang saat ditutup dengan Esc / klik latar
    await page.fill('#fbText', 'draf');
    await page.keyboard.press('Escape');
    expect(!(await visible(page, '#fbModal')), 'Esc tidak menutup');
    await page.click('#mainMenuBtn');
    await page.click('#mainMenu [data-go="help"]');
    await page.click('#helpReport');
    await waitFor(page, () => visible(page, '#fbModal'));
    expect((await page.inputValue('#fbText')) === 'draf' && !(await visible(page, '#helpModal')), 'draf hilang / Bantuan tidak membuka laporan');
    await page.mouse.click(5, 5); // latar: isian ada, dialog tetap terbuka
    expect(await visible(page, '#fbModal'), 'klik latar menutup dialog yang berisi');
    // hub tanpa HTTPS: tombol Kirim mati, sebab tampil
    await page.keyboard.press('Escape');
    await settled(page); // jawaban untuk dialog yang barusan ditutup sudah datang, jadi tidak menyusul jawaban yang baru
    fb.hubError = 'Laporan hanya bisa dikirim lewat hub HTTPS, supaya isinya tidak terkirim polos';
    await page.click('#mainMenuBtn');
    await page.click('#mainMenu [data-go="report"]');
    await waitFor(page, async () => /HTTPS/.test(await page.textContent('#fbErr')));
    expect(await page.isDisabled('#fbGo'), 'Kirim tetap aktif tanpa HTTPS');
  },

  // Bahasa Inggris: teks dialog, dan sebab gagal yang dikirim Go; data yang ikut terkirim tampil apa adanya
  async 'laporan: dialog dan galat dari aplikasi dalam bahasa Inggris'(ctx) {
    const st = baseState();
    st.storage = { ...st.storage, 'bd.lang': 'en' };
    const fb = fakeFeedback(st);
    const { page } = await ctx.open(st);
    const text = (s) => page.textContent(s);
    await page.click('#mainMenuBtn');
    await page.click('#mainMenu [data-go="report"]');
    await waitFor(page, async () => (await text('#fbHub')) === 'The report is sent to hub.contoh.id.');
    expect((await text('#fbHub')) === 'The report is sent to hub.contoh.id.', 'tujuan: ' + (await text('#fbHub')));
    expect(/^What happened\?/.test(await page.getAttribute('#fbText', 'placeholder')) && (await text('#fbImgs .fb-add')) === '+ Choose image', 'petunjuk / tombol gambar');
    await page.click('#fbGo');
    expect((await text('#fbErr')) === 'Describe the problem first.', 'laporan kosong: ' + (await text('#fbErr')));
    const png = await pngOf(ctx.browser, 90, 60, '#c03');
    await page.setInputFiles('#fbFile', [{ name: 'a.png', mimeType: 'image/png', buffer: png }, { name: 'rusak {n}.png', mimeType: 'image/png', buffer: Buffer.from('bukan gambar') }]);
    await waitFor(page, async () => /rusak/.test(await text('#fbErr')));
    expect((await text('#fbErr')) === 'The image "rusak {n}.png" couldn\'t be read.' && (await page.getAttribute('#fbImgs .x', 'aria-label')) === 'Remove image 1', 'gambar: ' + (await text('#fbErr')));
    await page.click('#fbPrevBtn');
    const prev = await text('#fbPrev');
    expect(prev.includes('versi1.5.0') && prev.includes('asaldasbor') && prev.includes('(aplikasi)') && prev.includes('[disensor]') && prev.endsWith('1 image is included.'), 'pratinjau: ' + prev);
    await page.fill('#fbText', 'Task Manager');
    for (const [id, en] of [['Hub menolak laporan (kode 507)', 'The hub refused the report (code 507)'], ['kalimat hub versi lain', 'kalimat hub versi lain']]) {
      fb.fail = id;
      await page.click('#fbGo');
      await waitFor(page, async () => (await text('#fbErr')) === en);
      expect((await text('#fbErr')) === en && (await text('#fbGo')) === 'Send', 'galat dari Go: ' + (await text('#fbErr')));
    }
    expect(fb.posts.length === 2 && fb.posts[1].from === 'dasbor' && fb.posts[1].kind === 'bug', 'isi laporan ikut berubah');
    await page.keyboard.press('Escape');
    await settled(page);
    fb.hubError = 'Laporan hanya bisa dikirim lewat hub HTTPS, supaya isinya tidak terkirim polos';
    await page.click('#mainMenuBtn');
    await page.click('#mainMenu [data-go="report"]');
    await waitFor(page, async () => /^Reports can only be sent through an HTTPS hub/.test(await text('#fbErr')));
    expect(/^Reports can only be sent through an HTTPS hub/.test(await text('#fbErr')) && (await page.isDisabled('#fbGo')), 'hub tanpa HTTPS: ' + (await text('#fbErr')));
  },

  // Izin data diagnostik: ditanya sekali lewat pemberitahuan di dasbor (Izinkan / Jangan / Rincian) sampai dijawab, lalu
  // diatur di Pengaturan › Umum beserta isi antrean yang menunggu dikirim. Host lama (tanpa isian diag) tidak bertanya.
  async 'laporan: izin data diagnostik ditanya sekali, bisa diubah di Pengaturan'(ctx) {
    const st = baseState();
    st.settings.diag = '';
    const fb = fakeFeedback(st);
    fb.queue = [{ t: 'fail', reason: 'ice-failed', ct: 1765000000000 }, { t: 'session', via: 'LAN', dur: 600, rtt: 2 }];
    const { page } = await ctx.open(st);
    await waitFor(page, () => visible(page, '#diagBanner'));
    expect(await visible(page, '#diagBanner') && /Bantu perbaiki FarGrip/.test(await page.textContent('#diagBanner')), 'pemberitahuan izin tidak tampil');
    await page.click('#diagBannerMore');
    await waitFor(page, async () => /data menunggu dikirim/.test(await page.textContent('#diagQueueText')));
    expect(await visible(page, '#diagAsk') && !(await visible(page, '#diagClose')) && (await page.textContent('#diagHub')) === 'https://hub.contoh.id', 'rincian: tombol / hub');
    expect(/Tidak pernah dikirim/.test(await page.textContent('#diagModal')) && (await page.textContent('#diagQueue')).includes('ice-failed'), 'rincian: isi');
    await page.click('#diagYes');
    await waitFor(page, async () => !(await visible(page, '#diagBanner')));
    expect(st.settings.diag === 'on' && !(await visible(page, '#diagModal')) && !(await visible(page, '#diagBanner')), 'izinkan: ' + st.settings.diag);
    // Pengaturan › Umum
    await page.click('#mainMenuBtn');
    await page.click('#mainMenu [data-go="set"]');
    await page.click('#vSet .tab[data-tab="umum"]');
    await waitFor(page, () => page.isChecked('#setDiag'));
    expect(await page.isChecked('#setDiag'), 'sakelar data diagnostik tidak menyala');
    await page.click('#setDiagView');
    await waitFor(page, () => visible(page, '#diagQueue'));
    expect(!(await visible(page, '#diagAsk')) && await visible(page, '#diagClose'), 'lihat data: tanpa tombol izin');
    await page.click('#diagClose [data-close]');
    await page.click('#setDiag');
    await waitFor(page, async () => st.settings.diag === 'off');
    expect(st.settings.diag === 'off' && !(await visible(page, '#diagBanner')), 'matikan dari Pengaturan: ' + st.settings.diag);
    await page.click('#setReport');
    await waitFor(page, () => visible(page, '#fbModal'));
    expect(await visible(page, '#fbModal'), 'Tulis laporan di Pengaturan');
    // "Jangan" juga menjawab
    const st2 = baseState();
    st2.settings.diag = '';
    fakeFeedback(st2);
    const b = await ctx.open(st2);
    await waitFor(b.page, () => visible(b.page, '#diagBanner'));
    await b.page.click('#diagBannerNo');
    await waitFor(b.page, async () => !(await visible(b.page, '#diagBanner')));
    expect(st2.settings.diag === 'off', 'Jangan: ' + st2.settings.diag);
    // host lama / browser: tidak bertanya
    const st3 = baseState();
    const c = await ctx.open(st3);
    await c.page.waitForTimeout(300);
    expect(!(await visible(c.page, '#diagBanner')), 'host tanpa isian diag bertanya');
    const st4 = baseState();
    st4.browser = true;
    st4.settings.diag = '';
    const d = await ctx.open(st4, null, '?web=1');
    await d.page.waitForTimeout(300);
    expect(!(await visible(d.page, '#diagBanner')) && !(await d.page.evaluate(() => window.bdFeedback.isOpen())), 'browser bertanya');
  },

  // Lapor bug dari jendela sesi (Pusat Kontrol): tombol yang ditekan selama dialog terbuka tidak dikirim ke PC itu,
  // ringkasan kualitas sesi ikut (tanpa ID / nama PC itu), ringkasan sesi dan galat tampilan masuk data diagnostik,
  // dan sambungan yang gagal tercatat dengan kodenya.
  async 'laporan: dari jendela sesi, ringkasan sesi dan galat'(ctx) {
    const st = baseState();
    const fb = fakeFeedback(st);
    const { page } = await openSession(ctx, st, { clock: true });
    await page.waitForTimeout(300);
    await page.clock.runFor(300);
    await waitFor(page, () => sessionUp(page));
    await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), Object.assign(hostInfo('ok'), { version: '1.4.9' }));
    await page.clock.runFor(100);
    await page.click('#ccBtn');
    expect(await visible(page, '#bReport'), 'Lapor bug tidak ada di Pusat Kontrol');
    await page.click('#bReport');
    await waitFor(page, () => visible(page, '#fbModal'));
    await page.clock.runFor(100);
    await waitFor(page, async () => fb.gets.length > 0);
    const inputs = () => page.evaluate(() => window.__pcs[0].dcs.input.sent.length);
    const before = await inputs();
    await page.focus('#fbGo');
    await page.keyboard.press('KeyX');
    await page.keyboard.press('ArrowLeft');
    await page.keyboard.press('Control+KeyA');
    await page.focus('#fbText');
    await page.keyboard.type('Layar kedip saat pindah monitor');
    expect((await inputs()) === before, 'tombol di dialog terkirim ke PC itu: ' + ((await inputs()) - before));
    expect(fb.gets[0].includes('from=sesi') && fb.gets[0].includes('s=') && decodeURIComponent(fb.gets[0]).includes('"ver":"1.4.9"'), 'pratinjau tanpa ringkasan sesi: ' + fb.gets[0]);
    await page.click('#fbGo');
    await page.clock.runFor(100);
    await waitFor(page, () => visible(page, '#fbDone'));
    const body = fb.posts[0];
    expect(body.from === 'sesi' && body.session && body.session.enc === 'h264_nvenc' && body.session.ver === '1.4.9' &&
      !JSON.stringify(body.session).includes('444555666') && !JSON.stringify(body.session).includes('PC-KANTOR'), 'ringkasan sesi: ' + JSON.stringify(body.session));
    await page.click('#fbDoneClose');
    // dialog tertutup: tombol kembali ke PC itu
    await page.keyboard.press('KeyB');
    expect((await inputs()) > before, 'tombol tidak lagi terkirim setelah dialog ditutup');
    // galat tampilan: sekali per galat
    for (let i = 0; i < 2; i++) {
      await page.evaluate(() => {
        const err = new TypeError('x is undefined');
        err.stack = 'TypeError: x is undefined\n    at kirim (http://127.0.0.1:9/app.js?v=3:120:5)\n    at http://127.0.0.1:9/shell.js:40:2';
        window.dispatchEvent(new ErrorEvent('error', { message: 'Uncaught TypeError: x is undefined', filename: 'http://127.0.0.1:9/app.js?v=3', lineno: 120, colno: 5, error: err }));
      });
    }
    await page.clock.runFor(100);
    await waitFor(page, async () => diagPosts(st).some((e) => e.t === 'jserr'));
    const js = diagPosts(st).filter((e) => e.t === 'jserr');
    expect(js.length === 1 && js[0].where === 'sesi' && js[0].src === 'app.js' && js[0].line === 120 &&
      js[0].stack === 'TypeError: x is undefined\n    at kirim (app.js:120:5)\n    at shell.js:40:2', 'galat tampilan: ' + JSON.stringify(js));
    // sesi selesai: ringkasannya masuk data diagnostik
    await page.clock.runFor(8000);
    await page.click('#ccBtn');
    await page.click('#bQuit');
    await page.clock.runFor(300);
    await waitFor(page, async () => diagPosts(st).some((e) => e.t === 'session'));
    const se = diagPosts(st).find((e) => e.t === 'session');
    expect(se && se.dur >= 8 && se.term === false && typeof se.via === 'string' && !JSON.stringify(se).includes('444555666'), 'ringkasan sesi: ' + JSON.stringify(se));
    // gagal menyambung: kodenya tercatat
    const st2 = baseState();
    const b = await openSession(ctx, st2, { ticket: { id: '777888999', password: '' }, host: { open: false }, clock: true });
    await waitFor(b.page, () => dialing(b.page));
    await b.page.clock.runFor(11000);
    await waitFor(b.page, async () => diagPosts(st2).some((e) => e.t === 'fail'));
    const f = diagPosts(st2).find((e) => e.t === 'fail');
    expect(f && f.reason === 'no-hub' && f.phase === 'sambung', 'sambungan gagal: ' + JSON.stringify(f));
  },

  // Halaman admin hub (/admin): masuk dengan password akun FarGrip (yang dikirim hanya nilai turunannya, seperti
  // aplikasi), akun bukan admin ditolak dan tokennya langsung dicabut, isi laporan tidak pernah dipasang sebagai HTML,
  // gambar diambil dengan token, tandai selesai / hapus, cari, sesi berakhir kembali ke halaman masuk, tanpa
  // pelanggaran CSP hub.
  async 'admin: masuk dan kelola laporan di hub'(ctx) {
    const st = baseState();
    const adm = fakeAdminHub(st, await adminJPEG(ctx.browser));
    const { page } = await ctx.open(st, cspWatch, 'admin');
    await waitFor(page, () => visible(page, '#adLogin'));
    expect(await visible(page, '#adLogin') && !(await visible(page, '#adTabs')), 'halaman masuk tidak tampil');
    // password salah: pesan hub tampil, password mentah tidak pernah dikirim
    await adminLogin(page, 'admin@contoh.id', 'salah-banget');
    await waitFor(page, async () => (await page.textContent('#adLoginErr')) !== '', 8000);
    expect(/salah/.test(await page.textContent('#adLoginErr')), 'galat password salah: ' + (await page.textContent('#adLoginErr')));
    expect(adm.logins.length === 1 && /^[0-9a-f]{64}$/.test(adm.logins[0].password) && !JSON.stringify(adm.logins).includes('salah-banget'), 'password mentah terkirim: ' + JSON.stringify(adm.logins));
    // akun biasa: ditolak, token yang baru dibuat langsung dicabut
    await adminLogin(page, 'user@contoh.id', 'password-user');
    await waitFor(page, async () => /bukan admin/.test(await page.textContent('#adLoginErr')), 8000);
    expect(/bukan admin/.test(await page.textContent('#adLoginErr')), 'akun bukan admin tidak dijelaskan');
    expect(adm.logouts.includes('Bearer tok-user'), 'token akun bukan admin tidak dicabut: ' + JSON.stringify(adm.logouts));
    expect(!(await page.evaluate(() => sessionStorage.getItem('bd.admin.tok'))), 'token akun bukan admin tersimpan');
    // admin: daftar laporan yang belum selesai
    await adminLogin(page, 'admin@contoh.id', 'rahasia-admin-123');
    await waitFor(page, () => visible(page, '#vLaporan'), 8000);
    await waitFor(page, async () => (await page.$$('#adList .ad-item')).length === 2);
    expect((await page.$$('#adList .ad-item')).length === 2, 'laporan belum selesai: ' + (await page.$$('#adList .ad-item')).length);
    expect((await page.textContent('#adOpenCount')) === '2' && (await page.textContent('#adWhoEmail')) === 'admin@contoh.id', 'jumlah / email admin');
    const chips = await page.$$eval('#adFilter button', (bs) => bs.map((b) => b.textContent.replace(/\s+/g, ' ').trim()));
    expect(chips.join('|') === 'Belum selesai 2|Bug 2|Saran 1|Semua 3', 'angka saringan: ' + chips.join('|'));
    // isi laporan = teks, bukan HTML
    expect(await page.evaluate(() => window.__xss === undefined && !document.querySelector('img[src="x"]')), 'isi laporan dipasang sebagai HTML');
    expect((await page.textContent('#adList')).includes('<img src=x'), 'isi laporan tidak tampil apa adanya');
    // detail + gambar lewat token + log
    await page.click('#adList .ad-item[data-ref="BD-20261218-AAAAAA"]');
    await waitFor(page, async () => (await page.textContent('#adDetail')).includes('saat CPU 100%'));
    const det = await page.textContent('#adDetail');
    expect(det.includes('wa 0812-1111') && det.includes('Windows 11 23H2 (22631)') && det.includes('BD-20261218-AAAAAA'), 'detail laporan: ' + det.slice(0, 200));
    await waitFor(page, () => page.evaluate(() => { const i = document.querySelector('#adDetail .ad-imgs img'); return !!i && i.complete && i.naturalWidth > 0; }));
    expect(await page.evaluate(() => { const i = document.querySelector('#adDetail .ad-imgs img'); return i.naturalWidth === 40 && i.src.startsWith('blob:'); }), 'gambar lampiran tidak tampil');
    expect(adm.imgAuth.length >= 1 && adm.imgAuth.every((a) => a === 'Bearer tok-admin'), 'gambar diambil tanpa token: ' + JSON.stringify(adm.imgAuth));
    const logShown = () => page.$eval('#adDetail .ad-log', (e) => e.checkVisibility());
    expect(!(await logShown()), 'log langsung terbuka');
    await page.click('#adDetail details > summary');
    expect((await logShown()) && (await page.textContent('#adDetail .ad-log')).includes('sesi mulai'), 'log tidak tampil');
    // tandai selesai: hilang dari "Belum selesai"
    await page.click('#adDetail .ad-d-acts .btn:not(.ad-danger)');
    await waitFor(page, async () => (await page.$$('#adList .ad-item')).length === 1);
    expect(JSON.stringify(adm.posts[0]) === '{"ref":"BD-20261218-AAAAAA","done":true}', 'tandai selesai: ' + JSON.stringify(adm.posts));
    expect((await page.textContent('#adOpenCount')) === '1', 'jumlah belum selesai tidak berkurang');
    await page.click('#adFilter button[data-f="all"]');
    await waitFor(page, async () => (await page.$$('#adList .ad-item')).length === 3);
    expect(await page.$eval('#adList .ad-item[data-ref="BD-20261218-AAAAAA"]', (b) => b.classList.contains('done')), 'laporan selesai tidak ditandai');
    // laporan dengan HTML di dalamnya: detail tetap teks
    await page.click('#adList .ad-item[data-ref="BD-20261217-BBBBBB"]');
    await waitFor(page, async () => (await page.textContent('#adDetail .ad-text')).includes('Tambahkan mode gelap'));
    expect(await page.evaluate(() => window.__xss === undefined && !document.querySelector('img[src="x"]')), 'detail laporan dipasang sebagai HTML');
    // hapus (dengan konfirmasi)
    page.once('dialog', (d) => d.accept());
    await page.click('#adDetail .ad-danger');
    await waitFor(page, async () => !(await page.$('#adList .ad-item[data-ref="BD-20261217-BBBBBB"]')));
    expect(adm.posts.some((p) => p.ref === 'BD-20261217-BBBBBB' && p.delete === true) && (await page.textContent('#adDetail')).includes('dihapus'), 'hapus laporan');
    // cari
    await page.fill('#adSearch', 'beres');
    expect((await page.$$('#adList .ad-item')).length === 1 && (await page.textContent('#adList')).includes('Sudah beres'), 'pencarian');
    await page.fill('#adSearch', 'tidak-ada-apa-apa');
    expect((await page.textContent('#adList')).includes('Tidak ada laporan yang cocok'), 'pencarian tanpa hasil');
    // muat ulang halaman: tetap masuk (token di tab ini)
    await reload(page);
    await waitFor(page, () => visible(page, '#vLaporan'), 8000);
    expect(await visible(page, '#vLaporan') && !(await visible(page, '#adLogin')), 'keluar sendiri setelah halaman dimuat ulang');
    // sesi berakhir di hub: kembali ke halaman masuk dengan penjelasan
    adm.expire = true;
    await page.click('#adReload');
    await waitFor(page, () => visible(page, '#adLogin'));
    expect(/Sesi berakhir/.test(await page.textContent('#adLoginErr')) && !(await page.evaluate(() => sessionStorage.getItem('bd.admin.tok'))), 'sesi berakhir');
    adm.expire = false;
    // keluar: token dicabut di hub
    await adminLogin(page, 'admin@contoh.id', 'rahasia-admin-123');
    await waitFor(page, () => visible(page, '#vLaporan'), 8000);
    await page.click('#adLogout');
    await waitFor(page, () => visible(page, '#adLogin'));
    expect(adm.logouts.filter((a) => a === 'Bearer tok-admin').length === 1, 'keluar tidak mencabut token: ' + JSON.stringify(adm.logouts));
    const csp = await page.evaluate(() => window.__csp);
    expect(csp.length === 0, 'pelanggaran CSP: ' + csp.join(', '));
    // hub lewat http biasa (bukan localhost / Tailscale): masuk ditolak sebelum password dikirim
    const p2 = await ctx.browser.newPage();
    const sent = [];
    await p2.route('http://hub.contoh.id/**', (r) => {
      const u = new URL(r.request().url());
      if (u.pathname.startsWith('/api/')) { sent.push(u.pathname); return r.fulfill({ status: 401, json: { error: 'x' } }); }
      const f = path.join(WEB, u.pathname === '/admin' ? 'admin.html' : u.pathname);
      if (!f.startsWith(WEB) || !fs.existsSync(f)) return r.fulfill({ status: 404, body: '' });
      return r.fulfill({ status: 200, contentType: TYPES[path.extname(f)] || 'text/html', body: fs.readFileSync(f) });
    });
    await p2.goto('http://hub.contoh.id/admin');
    await waitFor(p2, async () => /HTTPS/.test(await p2.textContent('#adLoginErr')));
    expect(/HTTPS/.test(await p2.textContent('#adLoginErr')) && (await p2.isDisabled('#adLoginGo')) && (await p2.isDisabled('#adPw')), 'hub http: masuk tidak ditolak');
    expect(sent.length === 0, 'hub http: permintaan terkirim ' + sent.join(','));
    await p2.close();
  },

  // Halaman admin, bagian Diagnostik: angka ringkas, grafik PC aktif per hari (batang <= 24px, tinggi sebanding,
  // tooltip lewat mouse dan keyboard, tabel), crash / galat sebagai teks, rentang 30 hari, terbaca di tema terang
  // dan gelap, dan di HP daftar laporan berganti ke detail.
  async 'admin: diagnostik, tema, dan tampilan HP'(ctx) {
    const st = baseState();
    const adm = fakeAdminHub(st, await adminJPEG(ctx.browser));
    const { page } = await ctx.open(st, cspWatch, 'admin#diagnostik');
    // selesai dimuat untuk rentang itu: selama memuat, data lama tetap tampil tapi pudar (.busy), dan teks yang pudar
    // dilewati audit kontras, jadi jumlah batang saja tidak cukup sebagai tanda siap
    const loaded = async (days, ms) => {
      const ok = () => page.evaluate((n) => !document.querySelector('#adDiag.busy') && document.querySelectorAll('#adDaily .ad-col').length === n, days);
      await waitFor(page, ok, ms);
      expect(await ok(), 'Diagnostik ' + days + ' hari tidak selesai dimuat');
    };
    await adminLogin(page, 'admin@contoh.id', 'rahasia-admin-123');
    await loaded(7, 8000);
    expect(await visible(page, '#vDiagnostik'), 'tab Diagnostik tidak terbuka dari alamat #diagnostik');
    const tiles = await page.$$eval('.ad-tile strong', (t) => t.map((x) => x.textContent));
    expect(tiles.join('|') === '12|4|6|84', 'angka ringkas: ' + tiles.join('|'));
    const bars = await page.$$eval('#adDaily .ad-col i', (is) => is.map((i) => { const r = i.getBoundingClientRect(); return { h: r.height, w: r.width }; }));
    expect(bars.every((b) => b.w <= 24.5), 'batang lebih dari 24px: ' + JSON.stringify(bars.map((b) => b.w)));
    expect(Math.abs(bars[5].h / bars[2].h - 2) < 0.05 && bars[3].h <= 1.5, 'tinggi batang tidak sebanding: ' + JSON.stringify(bars.map((b) => Math.round(b.h))));
    const ticks = await page.$$eval('#adDaily .ad-yax span', (s) => s.map((x) => x.textContent));
    expect(ticks.join(',') === '0,2,4,6,8', 'sumbu Y (puncak 8): ' + ticks.join(','));
    // tooltip: mouse dan keyboard
    await page.hover('#adDaily .ad-col:nth-child(6)');
    await waitFor(page, () => visible(page, '#adTip'));
    expect((await page.textContent('#adTip strong')) === '8 PC aktif' && (await page.textContent('#adTip')).includes('20 sesi'), 'tooltip: ' + (await page.textContent('#adTip')));
    await page.mouse.move(5, 5);
    await page.focus('#adDaily .ad-col:nth-child(3)');
    expect((await page.textContent('#adTip strong')) === '4 PC aktif', 'tooltip lewat keyboard: ' + (await page.textContent('#adTip')));
    expect((await page.getAttribute('#adDaily .ad-col:nth-child(3)', 'aria-label')).includes('4 PC aktif'), 'label batang untuk pembaca layar');
    await page.click('#vDiagnostik .ad-table-view summary');
    expect((await page.$$('#adDailyTable tr')).length === 8, 'tabel harian');
    // crash / galat tampil sebagai teks
    expect((await page.textContent('#adCrashes')).includes('index out of range [#]') && (await page.textContent('#adCrashes')).includes('2 PC'), 'kelompok crash');
    expect(await page.evaluate(() => !document.querySelector('#adJs code b, #adJs pre b') && document.querySelector('#adJs code').textContent.startsWith('<b>TypeError')), 'galat JS dipasang sebagai HTML');
    expect((await page.$$eval('#adFails .nm', (x) => x.map((e) => e.textContent))).join(',') === 'ice-failed,need-password', 'alasan gagal');
    const lan = await page.$$eval('#adSessions tr', (rs) => rs.map((r) => [...r.children].map((c) => c.textContent).join('|')).find((x) => x.startsWith('LAN')));
    expect(lan === 'LAN|20|20 mnt|3 ms|58|28,0 Mbps', 'baris sesi LAN: ' + lan);
    // rentang 30 hari
    await page.click('#adRange button[data-d="30"]');
    await loaded(30);
    expect(adm.diagDays.includes(30), 'rentang 30 hari');
    const xl = await page.$$eval('#adDaily .ad-xax span', (s) => s.map((x) => x.getBoundingClientRect()));
    expect(xl.every((r, i) => i === 0 || r.left >= xl[i - 1].right + 4), 'label tanggal bertumpuk');
    // tema terang dan gelap terbaca, di kedua tab
    const bad = [];
    for (const x of await contrastIssues(page, '.admin', 2.3)) bad.push('terang diagnostik: ' + x);
    await page.click('#adTabs .ad-tab[data-tab="laporan"]');
    await waitFor(page, async () => (await page.$$('#adList .ad-item')).length === 2);
    await page.click('#adList .ad-item[data-ref="BD-20261218-AAAAAA"]');
    await waitFor(page, async () => (await page.textContent('#adDetail')).includes('saat CPU 100%'));
    for (const x of await contrastIssues(page, '.admin', 2.3)) bad.push('terang laporan: ' + x);
    await page.emulateMedia({ colorScheme: 'dark' });
    await waitFor(page, () => page.evaluate(() => document.documentElement.dataset.theme === 'dark'));
    for (const x of await contrastIssues(page, '.admin', 3)) bad.push('gelap laporan: ' + x);
    expect(await page.evaluate(() => getComputedStyle(document.querySelector('.admin')).backgroundColor) === 'rgb(21, 23, 26)', 'latar gelap');
    await page.click('#adTabs .ad-tab[data-tab="diagnostik"]');
    await loaded(30); // rentang yang tadi dipilih, dimuat ulang
    for (const x of await contrastIssues(page, '.admin', 3)) bad.push('gelap diagnostik: ' + x);
    expect(bad.length === 0, 'kontras kurang:\n  ' + bad.join('\n  '));
    // HP: daftar dulu, lalu detail dengan tombol kembali. Huruf dipaksa DejaVu Sans (lebih lebar dari Inter; runner CI
    // tanpa Inter memakainya), supaya "tidak melebar keluar layar" juga teruji dengan huruf yang lebar.
    await page.emulateMedia({ colorScheme: 'light' });
    st.routes['/uji-huruf-lebar.css'] = (req, res) => { // dari origin yang sama: lolos CSP style-src 'self'
      res.writeHead(200, { 'Content-Type': 'text/css' });
      res.end('.admin, .admin * { font-family: "DejaVu Sans", Verdana, sans-serif !important; }');
    };
    await page.addStyleTag({ url: new URL('/uji-huruf-lebar.css', page.url()).href });
    await page.setViewportSize({ width: 390, height: 800 });
    await page.click('#adTabs .ad-tab[data-tab="laporan"]');
    await waitFor(page, async () => (await page.$$('#adList .ad-item')).length === 2);
    await page.click('#adSplit .ad-back').catch(() => {});
    await waitFor(page, () => visible(page, '#adList'));
    expect(await visible(page, '#adList') && !(await visible(page, '#adDetail')), 'HP: daftar laporan');
    await page.click('#adList .ad-item[data-ref="BD-20261218-AAAAAA"]');
    await waitFor(page, async () => (await page.textContent('#adDetail')).includes('saat CPU 100%'));
    expect(await visible(page, '#adDetail') && !(await visible(page, '#adList')), 'HP: detail laporan');
    const wide = () => page.evaluate(() => [...document.querySelectorAll('.admin *')].filter((e) => e.checkVisibility() && e.getBoundingClientRect().right > innerWidth + 0.5)
      .map((e) => (e.id ? '#' + e.id : e.className) + ' ' + Math.round(e.getBoundingClientRect().right)));
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 1), 'HP: halaman melebar keluar layar: ' + (await wide()).join(', '));
    await page.click('#adTabs .ad-tab[data-tab="diagnostik"]');
    await loaded(30);
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 1), 'HP: Diagnostik melebar keluar layar: ' + (await wide()).join(', '));
    await page.click('#adTabs .ad-tab[data-tab="laporan"]');
    await waitFor(page, async () => (await page.textContent('#adDetail')).includes('saat CPU 100%'));
    await page.click('#adDetail .ad-back');
    expect(await visible(page, '#adList'), 'HP: kembali ke daftar');
    const csp = await page.evaluate(() => window.__csp);
    expect(csp.length === 0, 'pelanggaran CSP: ' + csp.join(', '));
  },

  // Halaman umum hub (situs.go): halaman depan di "/", aplikasinya di /login dan /app
  async 'situs hub: halaman depan, /login dan /app'(ctx) {
    const st = baseState(), T0 = 'tok-web';
    fakeSite(st);
    st.routes['/api/account/me'] = (req, res, b, json) => (req.headers.authorization === 'Bearer ' + T0 ? json({ email: 'gilang@contoh.id' }) : json({ error: 'x' }, 401));
    st.routes['/api/account/login'] = (req, res, b, json) => json({ email: b.email, token: T0 });
    st.routes['/api/account/devices'] = (req, res, b, json) => json({ devices: [] });
    st.routes['/api/account/logout'] = (req, res, b, json) => json({ ok: true });
    const { page } = await ctx.open(st, cspWatch, '');
    const at = () => { const u = new URL(page.url()); return u.pathname + u.hash; }, go = (p) => page.goto(new URL(p, page.url()).href);
    const until = async (cond, what) => { await waitFor(page, cond); expect(await cond(), what + ' (di ' + at() + ')'); };
    // belum memilih bahasa: Inggris, di halaman depan dan di aplikasinya; pilihan Indonesia disimpan
    expect((await page.textContent('h1')) === 'Your PC, from anywhere.' && (await page.evaluate(() => document.documentElement.lang)) === 'en', 'tanpa pilihan bahasa: ' + await page.textContent('h1'));
    await go('/login');
    await until(() => visible(page, '#authModal'), '/login tanpa pilihan bahasa');
    expect((await page.textContent('#authTitle')) === 'Sign in to FarGrip', '/login tanpa pilihan bahasa: ' + await page.textContent('#authTitle'));
    await go('/');
    await Promise.all([page.waitForNavigation(), page.click('.bahasa [data-lang=id]')]);
    expect(at() === '/id/' && (await page.textContent('h1')) === 'Buka PC-mu dari mana saja.', 'halaman depan: ' + at() + ' ' + await page.textContent('h1'));
    expect(JSON.stringify(await page.$$eval('.buka .aksi a', (a) => a.map((x) => x.textContent + ' ' + x.getAttribute('href')))) === '["Unduh untuk Windows /id/download","Masuk /login"]', 'tombol halaman depan');
    // gambarnya satu, sesuai bahasa, tema, dan lebar layarnya; HP tidak melebar
    const shots = () => page.$$eval('.layar img', (a) => a.filter((x) => x.checkVisibility()).map((x) => x.getAttribute('src').replace(/^\/situs\/|\.webp$/g, '')).join());
    expect((await shots()) === 'perangkat-id-terang,sesi-id-terang,bangun-id-terang', 'gambar: ' + await shots());
    await page.emulateMedia({ colorScheme: 'dark' });
    await page.setViewportSize({ width: 360, height: 780 });
    await waitFor(page, () => page.evaluate(() => document.documentElement.dataset.theme === 'dark'));
    expect((await shots()) === 'hp-id-gelap,sesihp-id-gelap,bangun-id-gelap', 'gambar di HP, gelap: ' + await shots());
    for (const p of SITE) { // alamat biasa mengantar pembaca Indonesia ke halaman Indonesianya
      await go(p);
      await until(async () => at() === '/id' + p && (await page.$$eval('.kaki a[href="/id/license"]', (a) => a.map((x) => x.textContent).join())) === 'Sumber terbuka', 'kaki halaman ' + p);
      expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), 'melebar di HP: ' + p);
      for (const theme of ['light', 'dark']) {
        await page.emulateMedia({ colorScheme: theme });
        await waitFor(page, () => page.evaluate((x) => document.documentElement.dataset.theme === x && !document.documentElement.classList.contains('theme-swap'), theme));
        await page.evaluate(() => document.querySelectorAll('details').forEach((d) => { d.open = true; }));
        const bad = await contrastIssues(page);
        expect(!bad.length, 'kontras ' + p + ' ' + theme + ': ' + JSON.stringify(bad).slice(0, 300));
      }
    }
    await page.emulateMedia({ colorScheme: 'light' });
    await page.setViewportSize({ width: 1200, height: 780 });
    // bahasa: disimpan, dan berlaku juga di halaman lain dan di aplikasinya
    await go('/');
    await Promise.all([page.waitForNavigation(), page.click('.bahasa [data-lang=en]')]);
    expect(at() === '/' && (await page.textContent('h1')) === 'Your PC, from anywhere.' && (await page.evaluate(() => document.documentElement.lang)) === 'en' && (await shots()).startsWith('perangkat-en-terang'), 'halaman depan berbahasa Inggris');
    await go('/login');
    await waitFor(page, () => visible(page, '#authModal'));
    expect((await page.textContent('#authTitle')) === 'Sign in to FarGrip', 'bahasa di /login');
    await page.evaluate(() => localStorage.setItem('bd.lang', 'id'));
    // tautan lama "alamat-hub/#ID" sampai di aplikasinya dengan ID itu
    await go('/#444555666');
    await until(async () => at() === '/login#444555666' && visible(page, '#stTarget'), 'tautan ber-ID');
    expect((await page.inputValue('#stTarget')).replace(/\s/g, '') === '444555666', 'ID dari tautan: ' + await page.inputValue('#stTarget'));
    await go('/');
    await until(async () => at() === '/id/', 'halaman depan dengan pilihan Indonesia');
    await page.evaluate(() => { location.hash = '777888999'; }); // ditempel selagi halaman depan terbuka
    await until(async () => at() === '/login#777888999', 'ID yang ditempel');
    // masuk: /login jadi /app, halaman depan menawarkan dasbornya, dan keluar kembali ke /login
    await go('/login');
    await waitFor(page, () => visible(page, '#authModal'));
    expect((await page.getAttribute('.tb-brand', 'href')) === '/', 'logo di /login tidak menuju halaman depan');
    await page.fill('#authEmail', 'gilang@contoh.id');
    await page.fill('#authPw', 'password-panjang');
    await page.click('#authGo');
    await waitFor(page, async () => !(await visible(page, '#authModal')));
    expect(at() === '/app', 'alamat sesudah masuk: ' + at());
    await reload(page);
    expect(at() === '/app' && !(await visible(page, '#authModal')), 'dimuat ulang di /app');
    await page.click('.tb-brand');
    await until(async () => at() === '/id/' && (await page.$$eval('[data-masuk]', (a) => a.map((x) => x.textContent + x.getAttribute('href')).join())) === 'Buka dasbor/login,Buka dasbor/login', 'tombol halaman depan sesudah masuk');
    await page.click('.buka [data-masuk]');
    await until(async () => at() === '/app', 'Buka dasbor');
    await page.click('#sideAcct');
    await page.click('#acctLogout');
    await until(async () => at() === '/login' && visible(page, '#authModal'), 'sesudah keluar');
    const csp = await page.evaluate(() => window.__csp);
    expect(csp.length === 0, 'pelanggaran CSP: ' + csp.join(', '));
  },

  // Lupa password: email, lalu kodenya sendiri, lalu password barunya. Yang salah disebut di langkahnya masing-masing
  async 'lupa password: tiga langkah'(ctx) {
    const st = baseState(); st.acct = { loggedIn: false, email: '' };
    let old = false, late = false;
    st.routes = { '/api/local/account': (req, res, b, json) => {
      if (req.method !== 'POST') return json(st.acct);
      if (b.new && late) return json({ error: 'Sudah terlalu lama sejak kodenya dimasukkan. Minta kode baru, lalu coba lagi.', why: 'late' }, 410);
      if (b.new) return json(st.acct = { loggedIn: true, email: b.email, hasKey: true });
      if (b.code && old) return json({ later: true });
      if (b.code && b.code !== '123456') return json({ error: 'Kode salah atau sudah kedaluwarsa', why: 'code' }, 400);
      return json(resetReply(b));
    } };
    const { page } = await ctx.open(st, (pg) => pg.clock.install());
    const tick = async (ms) => { await page.clock.runFor(ms); await settled(page); };
    const look = () => page.evaluate(() => { const v = (e) => e.checkVisibility(); return [document.querySelector('#authTitle').textContent, ...[...document.querySelectorAll('#authModal .fld input')].filter(v).map((e) => e.id), ...[...document.querySelectorAll('#authModal .modal-row > *')].filter(v).map((e) => e.textContent)].join(' | '); });
    const is = async (want, what) => { await waitFor(page, async () => (await look()) === want); expect((await look()) === want, what + ': ' + await look()); };
    const err = () => page.textContent('#authErr'), sent = () => st.log.filter((x) => x.url === '/api/local/account' && x.body).map((x) => x.body);
    const MAIL = 'Lupa password | authEmail | Kirim kode | Batal', CODE = 'Masukkan kode dari email | authCode | Lanjut | Batal | Kembali | Kirim lagi', NEW = 'Buat password baru | authPw | authPw2 | Ganti password | Batal | Kembali';
    await page.click('#sideAcct'); await page.click('#authForgot'); await is(MAIL, 'langkah pertama');
    await page.mouse.click(6, 400); expect(!(await visible(page, '#authModal')), 'klik di luar dialog di langkah pertama'); await page.click('#sideAcct'); await page.click('#authForgot');
    await page.click('#authGo'); expect((await err()) === 'Isi email akun kamu', 'tanpa email: ' + await err());
    await page.fill('#authEmail', 'gilang@contoh.id'); await page.click('#authGo'); await is(CODE + ' (30)', 'langkah kedua');
    expect(/sudah dikirim ke gilang@contoh\.id, kalau alamat itu terdaftar/.test(await page.textContent('#authSub')) && !(await visible(page, '#authModal .auth-tabs')) && await page.isDisabled('#authAgain'), 'langkah kedua: ' + await page.textContent('#authSub'));
    await page.mouse.click(6, 400); await is(CODE + ' (30)', 'klik di luar dialog: yang baru kembali dari emailnya bisa mengklik di mana saja');
    await page.fill('#authCode', '12 45'); await page.click('#authGo'); expect((await err()) === 'Kode terdiri dari 6 angka' && sent().length === 1, 'bukan enam angka: ' + await err());
    // yang salah langsung disebut di sini; sesudah lima kali, bahwa kodenya sendiri tidak berlaku lagi
    for (let i = 1; i <= 5; i++) {
      await page.fill('#authCode', '00000' + i); await page.click('#authGo'); await waitFor(page, () => sent().length === 1 + i); await tick(50);
      expect((await err()) === (i < 5 ? 'Kode salah atau sudah kedaluwarsa' : 'Sudah 5 kali salah, jadi kode itu tidak berlaku lagi. Pilih "Kirim lagi" untuk kode baru.') && (await look()).startsWith('Masukkan kode'), 'salah ke-' + i + ': ' + await err());
    }
    // Kirim lagi: menunggu sebentar, lalu mulai dari kolom kosong
    await tick(31000); await is(CODE, 'sesudah menunggu'); await page.click('#authAgain'); await is(CODE + ' (30)', 'sesudah Kirim lagi');
    expect((await err()) === '' && (await page.inputValue('#authCode')) === '' && /^Kode baru sudah dikirim ke gilang@contoh\.id/.test(await page.textContent('#authSub')) && !sent().pop().code, 'kode baru: ' + await page.textContent('#authSub'));
    await page.fill('#authCode', '123456'); await page.keyboard.press('Enter'); await is(NEW, 'langkah ketiga');
    const checked = sent().length;
    expect(!sent().some((b) => b.new) && (await page.inputValue('#authCode')) === '' && /^Untuk akun gilang@contoh\.id/.test(await page.textContent('#authSub')) && await visible(page, '#authNote'), 'langkah ketiga: ' + JSON.stringify(sent().pop()));
    // tidak sama: disebut begitu ketikannya menyimpang, bukan selagi masih mungkin sama
    const pair = async () => (await visible(page, '#authPwErr') ? await page.textContent('#authPwErr') : '');
    await page.fill('#authPw', 'kalimat-rahasia'); await page.click('#authPw2'); await page.keyboard.type('kalimat'); expect((await pair()) === '', 'disebut selagi masih diketik: ' + await pair());
    await page.keyboard.type('x'); expect((await pair()) === 'Password dan ulangannya tidak sama', 'yang menyimpang tidak disebut');
    await page.keyboard.press('Backspace'); expect((await pair()) === '', 'sudah dibetulkan'); await page.click('#authShow'); expect((await pair()) !== '', 'ditinggalkan sebelum lengkap');
    await page.click('#authGo'); expect((await pair()) !== '' && sent().length === checked && await page.evaluate(() => document.activeElement.id) === 'authPw2', 'dikirim walau tidak sama');
    // Kembali satu langkah, dan maju lagi tanpa memeriksa kode yang sama dua kali (di hub kodenya sudah habis)
    await page.click('#authBack'); await waitFor(page, async () => (await look()).startsWith('Masukkan kode')); expect((await look()).startsWith('Masukkan kode') && (await page.inputValue('#authCode')) === '123456' && (await page.inputValue('#authPw')) === '', 'Kembali dari password baru: ' + await look());
    await page.click('#authGo'); await is(NEW, 'maju lagi'); expect(sent().length === checked, 'kode yang sudah benar diperiksa lagi');
    await page.click('#authBack'); await page.click('#authBack'); await is(MAIL, 'Kembali ke email'); expect((await page.inputValue('#authEmail')) === 'gilang@contoh.id', 'emailnya hilang');
    // menutup dialognya membuang semuanya
    await page.click('#authGo'); await waitFor(page, () => visible(page, '#authCode')); await page.fill('#authCode', '123456'); await page.click('#authGo'); await is(NEW, 'sekali lagi'); await newPwStep(page, 'kalimat-rahasia');
    await page.click('#authModal [data-close]'); expect((await page.evaluate(() => [...document.querySelectorAll('#authCode, #authPw, #authPw2')].map((e) => e.value).join(''))) === '', 'isiannya tertinggal di dialog yang ditutup');
    await page.click('#sideAcct'); await page.click('#authForgot'); await is(MAIL, 'dibuka lagi');
    // terlalu lama di langkah terakhir: kembali ke email, dengan sebabnya
    const through = async () => { await page.fill('#authEmail', 'gilang@contoh.id'); await page.click('#authGo'); await waitFor(page, () => visible(page, '#authCode')); await page.fill('#authCode', '123456'); await page.click('#authGo'); await is(NEW, 'sampai langkah ketiga'); await newPwStep(page, 'kalimat-rahasia'); await page.click('#authGo'); };
    late = true; await through(); await is(MAIL, 'tiketnya habis'); expect(/^Sudah terlalu lama/.test(await err()) && (await page.inputValue('#authEmail')) === 'gilang@contoh.id', 'sebabnya: ' + await err()); late = false;
    // hub sebelum 0.3.2: kodenya baru diperiksa bersama password barunya
    old = true; await through(); await waitFor(page, async () => !(await visible(page, '#authModal')));
    expect(JSON.stringify(sent().pop()) === JSON.stringify({ action: 'forgot', email: 'gilang@contoh.id', code: '123456', new: 'kalimat-rahasia' }) && (await page.textContent('#acctName')) === 'gilang', 'ke hub lama: ' + JSON.stringify(sent().pop()));
  },

  // Tiap langkah punya tempat di riwayat browser HP, dan tombol Kembali HP di aplikasi Android berjalan sama. Kode, tiket, dan passwordnya
  // tidak tertinggal di mana pun sesudah halamannya dimuat ulang
  async 'lupa password: Kembali dan muat ulang di HP'(ctx) {
    const title = (page) => page.evaluate(() => (Hello.on ? 'sambutan' : document.querySelector('#authModal').hidden ? 'dasbor' : document.querySelector('#authTitle').textContent));
    const is = (page, t) => must(page, async () => (await title(page)) === t, 3000, t);
    const go = async (page) => {
      await page.fill('#authEmail', 'gilang@contoh.id'); await page.tap('#authGo'); await is(page, 'Masukkan kode dari email');
      await page.fill('#authCode', '123456'); await page.tap('#authGo'); await is(page, 'Buat password baru'); await newPwStep(page, 'kalimat-rahasia');
    };
    const { page, st, H } = await openGoogle(onPhone(ctx));
    await page.tap('#helloIn'); await page.tap('#authForgot'); await is(page, 'Lupa password'); await go(page);
    for (const t of ['Masukkan kode dari email', 'Lupa password', 'Masuk ke FarGrip', 'sambutan']) { await page.goBack(); await is(page, t); }
    await page.tap('#helloIn'); await page.tap('#authForgot'); await go(page);
    for (const t of ['Masukkan kode dari email', 'Lupa password', 'Masuk ke FarGrip']) { await page.tap('#authBack'); await is(page, t); }
    expect(!(await visible(page, '#authBack')), '"Kembali" di form masuk'); await page.goBack(); await is(page, 'sambutan');
    // dimuat ulang di langkah kode, lalu di langkah terakhir dengan password-nya ditampilkan: mulai dari awal, dan Kembali sesudahnya tidak
    // berhenti di langkah yang sudah tidak ada
    const clean = async (what) => {
      await page.reload(); await is(page, 'sambutan'); await must(page, () => page.evaluate(() => history.state === null)); await page.waitForTimeout(100);
      const left = await page.evaluate(() => JSON.stringify([{ ...localStorage }, { ...sessionStorage }, location.href, [...document.querySelectorAll('input')].map((e) => e.value)]));
      expect(!/654321|123456|tiket-uji|kalimat-rahasia/.test(left), what + ', tertinggal sesudah dimuat ulang: ' + left);
    };
    await page.tap('#helloIn'); await page.tap('#authForgot'); await page.fill('#authEmail', 'gilang@contoh.id'); await page.tap('#authGo'); await is(page, 'Masukkan kode dari email'); await page.fill('#authCode', '654321'); await clean('langkah kode');
    await page.tap('#helloIn'); await page.tap('#authForgot'); await go(page); await page.check('#authShow'); await clean('langkah password');
    // tiketnya habis: kembali ke email, dan riwayatnya ikut
    H.late = true; await page.tap('#helloIn'); await page.tap('#authForgot'); await go(page); await page.tap('#authGo'); await is(page, 'Lupa password');
    expect(/^Sudah terlalu lama/.test(await page.textContent('#authErr')), 'sebabnya: ' + await page.textContent('#authErr')); await page.goBack(); await is(page, 'Masuk ke FarGrip'); H.late = false;
    // sampai jadi: dasbornya, tanpa sisa langkah di riwayat
    await page.tap('#authForgot'); await go(page); await page.tap('#authGo'); await gList(page); await must(page, () => page.evaluate(() => history.state === null));
    expect((await title(page)) === 'dasbor' && H.forgots[H.forgots.length - 1].reset === 'tiket-uji' && !JSON.stringify(H).includes('kalimat-rahasia'), 'password baru: ' + JSON.stringify(H.forgots.pop()));
    // yang sudah masuk, dari menu akun
    await page.evaluate(() => { document.querySelector('#toast').hidden = true; }); await page.tap('#sideAcct'); await page.tap('#acctPwBtn'); await page.tap('#acpwForgot'); await is(page, 'Lupa password'); await go(page); expect(await visible(page, '#authBack'), 'tanpa tombol Kembali di layarnya');
    await page.tap('#authBack'); await is(page, 'Masukkan kode dari email'); await page.goBack(); await is(page, 'Lupa password'); await page.goBack(); await is(page, 'dasbor'); expect((await page.$$('#devList .dev-item')).length === 1, 'keluar dari akun');
    await page.tap('#sideAcct'); await page.tap('#acctPwBtn'); await page.tap('#acpwForgot'); await go(page); await page.reload(); await gList(page); await must(page, () => page.evaluate(() => history.state === null), 3000, 'riwayat yang dimuat ulang');
    expect((await title(page)) === 'dasbor', 'dimuat ulang selagi masuk akun: ' + await title(page));

    // server diperbarui selagi kodenya diambil dari aplikasi email: halamannya baru memuat ulang dirinya sesudah langkahnya ditinggalkan
    await page.evaluate(() => { localStorage.clear(); sessionStorage.clear(); }); await page.reload(); await is(page, 'sambutan');
    const back = () => page.evaluate(() => { window.__lama = 1; document.dispatchEvent(new Event('visibilitychange')); }), still = async (t) => { await back(); await page.waitForTimeout(300); expect((await title(page)) === t && await page.evaluate(() => window.__lama === 1), 'dimuat ulang di langkah "' + t + '": ' + await title(page)); };
    st.routes['/api/version'] = (req, res, b, json) => json({ hub: '0.3.0', web: 'baru' });
    await page.tap('#helloIn'); await page.tap('#authForgot'); await page.fill('#authEmail', 'gilang@contoh.id'); await page.tap('#authGo'); await is(page, 'Masukkan kode dari email'); await still('Masukkan kode dari email');
    await page.fill('#authCode', '123456'); await page.tap('#authGo'); await is(page, 'Buat password baru'); await still('Buat password baru');
    for (const t of ['Masukkan kode dari email', 'Lupa password', 'Masuk ke FarGrip', 'sambutan']) { await page.goBack(); await is(page, t); }
    await back(); await must(page, () => page.evaluate(() => !window.__lama).catch(() => false), 3000, 'versi barunya');

    const got = []; let old = false;
    const { page: p } = await openTouch(ctx, { droid: true, account: false, routes: {
      '/api/account/forgot': (req, res, b, json) => { got.push(b); json({ sent: true }); },
      '/api/account/forgot/check': (req, res, b, json) => { if (old) { res.writeHead(404); res.end('404 page not found'); } else json({ reset: 'tiket-uji' }); },
    } });
    await is(p, 'sambutan'); await p.tap('#helloIn'); await p.tap('#authForgot'); await go(p);
    for (const t of ['Masukkan kode dari email', 'Lupa password', 'Masuk ke FarGrip', 'sambutan']) { expect(await p.evaluate(() => bdBack()) === true, 'Kembali Android menuju ' + t); await is(p, t); }
    expect(await p.evaluate(() => bdBack()) === false, 'Kembali Android di layar sambutan');
    // aplikasinya bisa lebih baru daripada hubnya: sebelum 0.3.2 kodenya baru diperiksa bersama password barunya
    old = true; await p.tap('#helloIn'); await p.tap('#authForgot'); await go(p); await p.tap('#authGo'); await must(p, () => !!got[got.length - 1].new);
    const last = got.pop(); expect(last.code === '123456' && !last.reset && last.new.length > 20 && !JSON.stringify(last).includes('kalimat-rahasia'), 'ke hub lama: ' + JSON.stringify(last));
    // yang sudah masuk, dari menu akun: tombol Kembali Android tidak menutup semuanya sekaligus
    const { page: q } = await openTouch(ctx, { droid: true, routes: { '/api/account/forgot': (req, res, b, json) => json({ sent: true }), '/api/account/forgot/check': (req, res, b, json) => json({ reset: 'tiket-uji' }) } });
    await must(q, async () => (await q.$$('#devList .dev-item')).length === 1); await q.tap('#sideAcct'); await q.tap('#acctPwBtn'); await q.tap('#acpwForgot'); await go(q);
    for (const t of ['Masukkan kode dari email', 'Lupa password', 'dasbor']) { expect(await q.evaluate(() => bdBack()) === true, 'Kembali Android menuju ' + t); await is(q, t); }
  },

  async 'lupa password: muat di semua layar HP'(ctx) {
    const cases = [], out = [];
    for (const [width, height] of [[360, 600], [320, 568], [800, 360], [820, 1180]]) for (const k of [1, 2]) for (const inside of [false, true]) cases.push({ width, height, k, inside, lang: cases.length % 3 ? 'id' : 'en', theme: cases.length % 4 < 2 ? 'light' : 'dark' });
    const acct = { email: 'gilang@contoh.id', token: 'gtok-web', key: '00'.repeat(32) };
    const { page } = await openGoogle(onPhone(ctx), { noPw: false });
    for (const c of cases) {
      const look = async (step, q) => {
        await must(page, () => visible(page, q), 3000, step);
        const what = `${c.width}x${c.height}, huruf ${c.k}x, ${c.lang}, ${c.inside ? 'sudah masuk' : 'tamu'}, ${step}: `;
        await page.evaluate((k) => { const l = [...document.querySelectorAll('#authModal *')].filter((e) => !e.dataset.f); for (const [e, f] of l.map((e) => [e, parseFloat(getComputedStyle(e).fontSize)])) { e.dataset.f = 1; e.style.fontSize = f * k + 'px'; } }, c.k); // ukuran huruf dari setelan HP
        for (const b of await page.evaluate(() => {
          const l = [], box = document.querySelector('#authModal'), seen = [...box.querySelectorAll('.modal-row > *, .fld input, .check')].filter((e) => e.checkVisibility()), at = seen.map((e) => e.getBoundingClientRect());
          if (box.scrollWidth > box.clientWidth || document.documentElement.scrollWidth > innerWidth) l.push('melebihi lebar layar');
          seen.forEach((e, i) => {
            const r = at[i], n = e.id || e.textContent;
            if (r.left < 0 || r.right > innerWidth) l.push(n + ' keluar layar');
            if (e.matches('.modal-row > *, input:not([type="checkbox"])') && r.height < 43.5 || e.matches('button') && e.scrollWidth > e.clientWidth + 1) l.push(n + ' terlalu kecil atau terpotong');
            for (let j = 0; j < i; j++) if (r.left < at[j].right - 1 && at[j].left < r.right - 1 && r.top < at[j].bottom - 1 && at[j].top < r.bottom - 1) l.push(n + ' menimpa ' + (seen[j].id || seen[j].textContent));
          });
          return l;
        })) out.push(what + b);
        if (c.k === 1) for (const b of await contrastIssues(page, '#authModal', 4.5)) out.push(what + b);
      };
      await page.setViewportSize({ width: c.width, height: c.height });
      await page.evaluate(({ c, acct }) => { localStorage.setItem('bd.lang', c.lang); localStorage.setItem('bd.theme', c.theme); sessionStorage.clear(); if (c.inside) localStorage.setItem('bd.webacct', JSON.stringify(acct)); else localStorage.removeItem('bd.webacct'); }, { c, acct });
      await page.reload();
      if (c.inside) { await gList(page); await page.tap('#sideAcct'); await page.tap('#acctPwBtn'); await page.tap('#acpwForgot'); } else { await must(page, () => visible(page, '#helloIn')); await page.tap('#helloUp'); await look('daftar', '#authPw2'); await page.tap('#authOtherGo'); await look('masuk', '#authForgot'); await page.tap('#authForgot'); }
      await page.fill('#authEmail', 'nama.yang.panjang.sekali@perusahaan.contoh.id'); await look('email', '#authEmail'); await page.click('#authGo');
      await must(page, () => visible(page, '#authCode')); await page.fill('#authCode', '000000'); await page.click('#authGo'); await must(page, async () => (await page.textContent('#authErr')) !== ''); await look('kode', '#authCode');
      await page.fill('#authCode', '123456'); await page.click('#authGo'); await must(page, () => visible(page, '#authPw2')); await page.fill('#authPw', 'kalimat-rahasia'); await page.fill('#authPw2', 'lain'); await look('password', '#authPwErr');
    }
    expect(!out.length, out.join('\n      '));
  },

  async 'sambutan: geseran, tombolnya, dan kembali'(ctx) {
    const { page, H } = await openGoogle(onPhone(ctx));
    const is = (t) => must(page, async () => (await slide(page)) === t, 3000, 'geseran "' + t + '"');
    const seen = async (l) => (await Promise.all(l.map((x) => visible(page, x)))).join();
    expect(await visible(page, '#hello') && !(await visible(page, '#authModal')) && await seen(['.index', '#sideAcct', '#helloIn', '#helloUp', '#helloId']) === 'false,false,true,true,true', 'layar sambutan: ' + await seen(['#hello', '#authModal', '.index', '#sideAcct']));
    // tanpa baris atas, dan gambarnya mulai dari tepi layar
    const bare = async (what) => { for (const q of ['#titlebar', '.tb-brand', '#tbBack', '#mainMenuBtn']) expect(!(await page.isVisible(q)), 'baris atasnya masih ada ' + what + ': ' + q); };
    await bare('di layar sambutan'); expect(await page.evaluate(() => document.querySelector('.hello-pics').getBoundingClientRect().top) === 0, 'gambarnya tidak mulai dari tepi atas');
    expect((await page.textContent('.hello-show > p')) === 'Remote mesin Anda' && /di mana pun, kapan pun, dari perangkat apa pun$/.test(await page.textContent('#hello h1')), 'kalimatnya');
    // berputar ke dua arah, dan yang tidak jadi digeser kembali ke tempatnya
    await is('di mana pun');
    for (const t of ['kapan pun', 'dari perangkat apa pun', 'di mana pun']) { await swipe(page, -240); await is(t); }
    for (const t of ['dari perangkat apa pun', 'kapan pun', 'di mana pun']) { await swipe(page, 240); await is(t); }
    await swipe(page, -70, { steps: 3 }); await is('kapan pun'); // usapan pendek yang cepat
    await swipe(page, -120, { rest: 150 }); await is('kapan pun'); // ditahan dulu, belum separuh layar
    await swipe(page, 6, { dy: -200 }); await is('kapan pun'); // ke atas
    // selagi jarinya di layar: baris pertamanya diam, baris kedua dan gambarnya ikut jarinya
    const x = () => page.evaluate(() => ['.hello-show > p', '.hello-lines p:nth-child(2)', '.hello-pics img:nth-child(3)'].map((q) => Math.round(document.querySelector(q).getBoundingClientRect().left)));
    const before = await x(); await swipe(page, -126, { up: false }); const now = await x();
    expect(now[0] === before[0] && now[1] < before[1] - 100 && now[2] < 390 - 100, 'letaknya selagi digeser: ' + JSON.stringify([before, now]));
    await page.waitForTimeout(150); await page.fingers.send('Input.dispatchTouchEvent', { type: 'touchEnd', touchPoints: [] }); await is('kapan pun');

    // Masuk dan Daftar membuka formnya, tanpa papan ketik yang menutupi tombol Google; Kembali di layar dan di browser
    const form = async () => [await page.textContent('#authTitle'), await page.textContent('#authOther'), await page.evaluate(() => document.activeElement.id)].join(' | ');
    await page.tap('#helloIn'); await must(page, () => visible(page, '#authGoogle'));
    await must(page, async () => (await form()) === 'Masuk ke FarGrip | Belum punya akun? Daftar | authTitle', 3000, 'form masuk');
    expect(!(await visible(page, '#hello')) && await seen(['.auth-tabs', '.auth-side', '#authSub']) === 'false,false,false', 'bagian form di HP: ' + await seen(['.auth-tabs', '.auth-side', '#authSub']));
    expect((await formOrder(page)) === 'authEmail,authPw,authShow,authKeep,authGo,authForgot,authGoogle,authOtherGo', 'urutan formnya di HP: ' + await formOrder(page));
    await bare('di form');
    expect(await page.evaluate(() => { const r = document.querySelector('#authModal').getBoundingClientRect(), at = document.elementFromPoint(20, 20); return r.top === 0 && r.bottom === innerHeight && !!at.closest('#authModal'); }), 'formnya tidak sehalaman penuh');
    await page.tap('#authOtherGo'); expect((await form()) === 'Buat akun FarGrip | Sudah punya akun? Masuk | authTitle' && await visible(page, '#authPw2') && await visible(page, '#authSub'), await form());
    await page.goBack(); await must(page, () => visible(page, '#hello')); await is('kapan pun'); await bare('sesudah Kembali');
    await page.tap('#helloUp'); await must(page, () => visible(page, '#authPw2')); expect((await form()).startsWith('Buat akun FarGrip'), await form());
    await page.goBack(); await must(page, () => visible(page, '#hello')); expect(!(await visible(page, '#authModal')), 'formnya masih ada');
    // dimuat ulang selagi formnya terbuka, dan Maju di browser: Kembali sesudahnya tetap ke layar sambutan
    await page.tap('#helloIn'); await must(page, () => visible(page, '#authModal')); await page.reload(); await must(page, () => visible(page, '#hello'));
    await page.tap('#helloIn'); await must(page, () => visible(page, '#authModal')); await page.goBack(); await must(page, () => visible(page, '#hello'), 3000, 'sesudah dimuat ulang');
    await page.goForward(); await page.waitForTimeout(100); await page.tap('#helloUp'); await must(page, () => visible(page, '#authPw2')); await page.goBack(); await must(page, () => visible(page, '#hello'), 3000, 'sesudah Maju');
    await page.tap('#helloIn'); await page.click('#authForgot'); expect((await page.textContent('#authTitle')) === 'Lupa password' && !(await visible(page, '#authOther')), 'lupa password');
    await page.tap('#authBack'); await must(page, async () => (await page.textContent('#authTitle')) === 'Masuk ke FarGrip' && !(await visible(page, '#hello')), 3000, 'Kembali dari Lupa password');
    await page.goBack(); await must(page, () => visible(page, '#hello'));
    // tamu: ID PC, tanpa akun
    await page.tap('#helloId'); await must(page, () => visible(page, '#vStart'));
    expect(await page.evaluate(() => document.activeElement.id) === 'stTarget' && await seen(['.index', '#sideAcct', '#tbBack', '#hello', '#mainMenuBtn']) === 'false,false,true,false,true', 'Mulai Sesi tanpa akun: ' + await seen(['.index', '#sideAcct', '#tbBack', '#hello']));
    await page.tap('#tbBack'); await must(page, () => visible(page, '#hello'));

    // masuk: dasbornya terbuka, dan langkah tadi tidak tertinggal di riwayat. Keluar: layar sambutan lagi, tombolnya tidak tertutup pemberitahuan
    await page.tap('#helloIn'); await page.fill('#authEmail', 'gilang@contoh.id'); await page.fill('#authPw', 'password-akun-uji'); await page.tap('#authGo'); await gList(page);
    await must(page, () => page.evaluate(() => history.state === null));
    expect(H.logins.length === 1 && !(await visible(page, '#hello')) && await seen(['.index', '#sideAcct', '#tbBack']) === 'true,true,false', 'dasbor sesudah masuk');
    await page.waitForTimeout(100); expect((await page.$$('#devList .dev-item')).length === 1 && !(await visible(page, '#hello')), 'kembali ke layar sambutan padahal sudah masuk');
    await must(page, async () => !(await visible(page, '#toast')), 6000);
    await page.tap('#sideAcct'); await page.tap('#acctLogout'); await must(page, () => visible(page, '#hello'));
    expect(!(await visible(page, '#toast')) && !(await visible(page, '#authModal')) && await seen(['.index', '#sideAcct']) === 'false,false', 'sesudah keluar');
    // masuknya berakhir selagi dasbornya terbuka: formnya langsung, dengan sebabnya
    await page.tap('#helloIn'); await page.fill('#authEmail', 'gilang@contoh.id'); await page.fill('#authPw', 'password-akun-uji'); await page.tap('#authGo'); await gList(page);
    H.toks.clear(); await must(page, async () => (await page.textContent('#authErr')) === 'Sesi berakhir, silakan masuk lagi', 9000);
    expect(!(await visible(page, '#hello')) && await visible(page, '#authModal'), 'layar sambutan menutupi sebabnya'); await page.goBack(); await must(page, () => visible(page, '#hello'), 3000, 'Kembali dari form yang terbuka sendiri');
    // ketukan tepat sesudah usapan tidak hilang: Chromium membuangnya bila usapan ke samping itu dibiarkan jadi urusannya (sambut.js)
    for (const [b, field] of [['#helloIn', '#authPw'], ['#helloUp', '#authPw2']]) {
      await swipe(page, -240); await page.tap(b); await must(page, () => visible(page, field), 3000, b + ' tepat sesudah usapan');
      await page.goBack(); await must(page, () => visible(page, '#hello'));
    }
  },

  async 'sambutan: bergeser sendiri sampai disentuh'(ctx) {
    const open = async (opts) => { const { page } = await openGoogle(onPhone(ctx, opts)); await must(page, async () => (await slide(page)) === 'di mana pun'); return page; };
    const [auto, tapped, below, calm] = await Promise.all([open(), open(), open(), open({ reducedMotion: 'reduce' })]);
    await tapped.tap('.hello-pics'); await below.tap('.hello-dots');
    let mid = 0; for (const t0 = Date.now(); Date.now() - t0 < 7500 && (await slide(auto)) !== 'kapan pun';) { if (/bergeser/.test(await slide(auto))) mid++; await auto.waitForTimeout(40); }
    expect((await slide(auto)) === 'kapan pun' && mid > 5, 'tidak bergeser sendiri pelan-pelan: ' + await slide(auto) + ', ' + mid + ' gambar di tengah jalan');
    await auto.waitForTimeout(900);
    expect([await slide(tapped), await slide(below), await slide(calm)].join('|') === 'di mana pun|di mana pun|di mana pun', 'bergeser padahal disentuh, atau gerak dikurangi: ' + [await slide(tapped), await slide(below), await slide(calm)].join('|'));
    await swipe(calm, -240); await calm.waitForTimeout(60); expect((await slide(calm)) === 'kapan pun', 'usapan dengan gerak dikurangi: ' + await slide(calm));
    // tab yang ditinggal tidak menghabiskan baterai, dan jalan lagi sesudah dibuka
    const away = (on) => auto.evaluate((x) => { Object.defineProperty(document, 'hidden', { value: x, configurable: true }); document.dispatchEvent(new Event('visibilitychange')); }, on);
    await away(true); await auto.waitForTimeout(5200); expect((await slide(auto)) === 'kapan pun', 'bergeser selagi tidak terlihat');
    await away(false); await must(auto, async () => (await slide(auto)) === 'dari perangkat apa pun', 7000);
  },

  async 'sambutan: muat di semua layar HP'(ctx) {
    const cases = [];
    for (const [width, height] of [[360, 600], [320, 568], [390, 844], [430, 932], [800, 360], [568, 320], [820, 1180], [1180, 820]]) for (const k of [1, 1.15, 2]) cases.push({ width, height, k, lang: cases.length % 2 ? 'en' : 'id', theme: cases.length % 4 < 2 ? 'light' : 'dark' });
    const out = [];
    const { page } = await openGoogle(onPhone(ctx));
    for (const c of cases) {
      const what = `${c.width}x${c.height}, huruf ${c.k}x, ${c.lang}, ${c.theme}: `;
      await page.setViewportSize({ width: c.width, height: c.height });
      await page.evaluate((v) => { localStorage.setItem('bd.lang', v.lang); localStorage.setItem('bd.theme', v.theme); }, c);
      await page.reload(); await must(page, () => visible(page, '#hello'));
      await page.evaluate((k) => { const l = [...document.querySelectorAll('#hello, #hello *')].map((e) => [e, parseFloat(getComputedStyle(e).fontSize)]); for (const [e, f] of l) e.style.fontSize = f * k + 'px'; }, c.k); // ukuran huruf dari setelan HP
      const bad = await page.evaluate((k) => {
        const l = [], q = (x) => document.querySelector(x), box = q('#hello'), pic = q('.hello-pics').getBoundingClientRect();
        for (const n of ['#helloIn', '#helloUp', '#helloId']) {
          const e = q(n), r = e.getBoundingClientRect();
          if (r.left < 0 || r.right > innerWidth || r.top < 0 || r.bottom > innerHeight || !e.contains(document.elementFromPoint(r.x + r.width / 2, r.y + r.height / 2))) l.push(n + ' tidak utuh di layar');
          if (r.height < 44 || e.scrollWidth > e.clientWidth + 1) l.push(n + ' terlalu kecil atau terpotong');
        }
        if (document.documentElement.scrollWidth > innerWidth || box.scrollWidth > box.clientWidth) l.push('melebihi lebar layar');
        if (Math.abs(q('#helloIn').offsetWidth - q('#helloUp').offsetWidth) > 1 || k < 2 && q('#helloIn').offsetTop !== q('#helloUp').offsetTop) l.push('dua tombolnya tidak sama lebar atau tidak sebaris');
        for (const p of [...document.querySelectorAll('.hello-show p')]) if (p.scrollWidth > p.clientWidth + 1 || p.scrollHeight > (p.closest('.hello-lines') || p).clientHeight + parseFloat(getComputedStyle(p).fontSize) / 4) l.push('terpotong: ' + p.textContent); // seperempat huruf: jarak barisnya rapat, jadi kotak hurufnya sedikit keluar
        if (pic.height < 100 || pic.width < innerWidth / 2 - 1) l.push('gambarnya ' + Math.round(pic.width) + 'x' + Math.round(pic.height));
        if (k < 2 && box.scrollHeight > box.clientHeight + 1 && innerHeight > 330) l.push('harus digulir: ' + box.scrollHeight + ' di ' + box.clientHeight);
        return l;
      }, c.k);
      for (const b of bad) out.push(what + b);
      if (c.k !== 1) continue;
      for (const b of await contrastIssues(page, '#hello', 4.5)) out.push(what + b);
      await swipe(page, -Math.round((await page.locator('.hello-pics').boundingBox()).width * 0.6), { rest: 120 }); // separuh lebar gambarnya, bukan separuh layar
      const there = async () => ['kapan pun', 'at any time'].includes(await slide(page)); await waitFor(page, there);
      if (!(await there())) out.push(what + 'usapannya: ' + await slide(page));
    }
    expect(!out.length, out.join('\n      '));
  },

  // Yang di 127.0.0.1 dianggap PC di jaringan sendiri; hub sungguhan punya nama, dan di sana tidak ada halaman lain yang berkelebat dulu
  async 'sambutan: lukisan pertama'(ctx) {
    const { page } = await openGoogle(onPhone(ctx));
    const at = new URL(page.url()).origin;
    await page.route('https://hub.contoh.id/**', async (r) => { const u = new URL(r.request().url()); await r.fulfill({ response: await r.fetch({ url: at + (u.pathname === '/login' ? '/' : u.pathname) + u.search }) }); });
    await page.addInitScript(() => {
      const l = window.__seen = [], look = () => {
        const k = ['#home', '#vStart', '#authModal', '.index', '#sideAcct', '#hello'].filter((x) => { const e = document.querySelector(x); return !!e && e.checkVisibility({ visibilityProperty: true }); }).join(' ');
        if (document.body && l[l.length - 1] !== k) l.push(k);
        requestAnimationFrame(look);
      };
      requestAnimationFrame(look);
    });
    const cdp = await page.context().newCDPSession(page); await cdp.send('Emulation.setCPUThrottlingRate', { rate: 6 });
    await page.goto('https://hub.contoh.id/login'); await must(page, () => visible(page, '#hello')); await page.waitForTimeout(500);
    expect((await page.evaluate(() => window.__seen.filter(Boolean))).join() === '#hello', 'yang terlukis: ' + JSON.stringify(await page.evaluate(() => window.__seen)));
    // tautan ber-ID langsung ke Mulai Sesi, dan Kembali-nya ke layar sambutan
    await page.goto('about:blank'); await page.goto('https://hub.contoh.id/login#444555666'); await must(page, async () => await visible(page, '#vStart') && (await page.inputValue('#stTarget')) === '444 555 666');
    expect(!(await page.evaluate(() => window.__seen)).some((k) => /#hello|#home/.test(k)), 'tautan ber-ID: ' + JSON.stringify(await page.evaluate(() => window.__seen)));
    await page.tap('#tbBack'); await must(page, () => visible(page, '#hello'));
  },

  // Di situs untuk komputer ia menemani form masuk di kirinya. Di aplikasi Windows tidak ada: di sana formnya dialog kecil
  async 'sambutan: di komputer, di samping formnya'(ctx) {
    const asked = [], listen = async (pg) => { pg.on('request', (r) => { if (/sambut-/.test(r.url())) asked.push(r.url()); }); };
    const { page } = await openGoogle(ctx, { before: listen }); await must(page, () => visible(page, '#authGoogle'));
    const seen = async (pg, l) => (await Promise.all(l.map((x) => pg.isVisible(x)))).join();
    const look = ['.hello-pics', '.hello-lines', '#authOther', '#authById', '.hello-do', '#titlebar', '.auth-tabs', '#authSub'];
    expect(await seen(page, look) === 'true,true,true,true,false,false,false,false', 'situs di komputer: ' + await seen(page, look));
    await must(page, async () => new Set(asked).size === 3, 5000, 'tiga gambar');
    // gambarnya di kiri, formnya di kanan, dan tidak ada yang bertumpuk atau keluar; di jendela yang sempit atau pendek hanya formnya
    for (const [width, height] of [[1440, 900], [1920, 950], [2560, 1300], [1366, 650], [1024, 600], [960, 620], [940, 700], [700, 620], [1200, 460]]) for (const reg of [false, true]) {
      const what = width + 'x' + height + (reg ? ', daftar: ' : ', masuk: ');
      await page.setViewportSize({ width, height });
      if (((await page.textContent('#authTitle')) === 'Buat akun FarGrip') !== reg) await page.click('#authOtherGo');
      const v = await page.evaluate(() => { const r = (q) => { const e = document.querySelector(q), b = e.getBoundingClientRect(); return e.checkVisibility({ visibilityProperty: true }) && b.width ? [b.left, b.top, b.right, b.bottom].map(Math.round) : null; };
        const m = document.querySelector('#authModal'); return { pic: r('.hello-pics'), text: r('.hello-lines'), dots: r('.hello-dots'), form: r('#authForm'), title: r('#authTitle'), wide: document.documentElement.scrollWidth > innerWidth || m.scrollWidth > m.clientWidth, over: m.scrollHeight > m.clientHeight }; });
      const side = width >= 960 && height >= 480;
      expect(!!v.pic === side && !v.wide && v.title[1] >= 0 && v.form[2] <= width && v.form[2] - v.form[0] >= Math.min(396, width - 32), what + JSON.stringify(v));
      if (side) expect(v.pic[0] === 0 && v.pic[1] === 0 && v.pic[2] < v.form[0] && v.pic[3] > height * 0.55 && v.text[2] <= v.pic[2] + 1 && v.dots[3] <= height, what + JSON.stringify(v));
      if (!v.over) expect(Math.abs((v.title[1]) - (height - v.form[3])) < 90, what + 'formnya tidak di tengah: ' + JSON.stringify(v));
    }
    await page.setViewportSize({ width: 1440, height: 900 }); if ((await page.textContent('#authTitle')) !== 'Masuk ke FarGrip') await page.click('#authOtherGo');
    for (const theme of ['light', 'dark']) {
      await page.emulateMedia({ colorScheme: theme }); await waitFor(page, () => page.evaluate((x) => document.documentElement.dataset.theme === x && !document.documentElement.classList.contains('theme-swap'), theme));
      for (const q of ['#hello', '#authModal']) { const bad = await contrastIssues(page, q, 4.5); expect(!bad.length, 'kontras ' + q + ' ' + theme + ': ' + JSON.stringify(bad).slice(0, 300)); }
    }
    // kolom emailnya langsung terpilih, dan tetap terpilih selagi gambarnya digeser dengan mouse
    await page.reload(); await must(page, () => visible(page, '#authGoogle')); await must(page, () => page.evaluate(() => document.activeElement.id === 'authEmail'), 3000, 'kolom email');
    const drag = async (dx) => { const r = await page.locator('.hello-pics').boundingBox(), x = r.x + r.width / 2, y = r.y + r.height / 2; await page.mouse.move(x - dx / 2, y); await page.mouse.down(); await page.mouse.move(x + dx / 2, y, { steps: 6 }); await page.mouse.up(); };
    await must(page, async () => (await slide(page)) === 'di mana pun'); await drag(-420); await must(page, async () => (await slide(page)) === 'kapan pun', 3000, 'digeser dengan mouse');
    expect(await page.evaluate(() => document.activeElement.id) === 'authEmail', 'menggeser gambar melepas kolom yang sedang diketik');
    // lupa password dan kembali tanpa tab; tanpa akun ke Mulai Sesi, dan dari sana kembali ke form dengan gambarnya
    await page.click('#authForgot'); expect((await page.textContent('#authTitle')) === 'Lupa password' && await seen(page, ['.hello-pics', '#authBack', '#authOther', '#authById']) === 'true,true,false,false', 'lupa password');
    await page.click('#authBack'); expect((await page.textContent('#authTitle')) === 'Masuk ke FarGrip', 'Kembali');
    await page.click('#authById'); await must(page, () => visible(page, '#vStart'));
    expect(await seen(page, ['#hello', '#authModal', '#titlebar']) === 'false,false,true' && await page.evaluate(() => document.activeElement.id) === 'stTarget', 'Mulai Sesi tanpa akun');
    await page.click('#sideAcct'); await must(page, () => visible(page, '#authModal')); expect(await seen(page, ['.hello-pics', '#titlebar']) === 'true,false', 'form yang dibuka lagi');
    // masuk menutup semuanya, dan keluar membukanya lagi
    await page.fill('#authEmail', 'gilang@contoh.id'); await page.fill('#authPw', 'password-akun-uji'); await page.click('#authGo'); await gList(page);
    expect(await seen(page, ['#hello', '#authModal', '#titlebar']) === 'false,false,true', 'dasbor sesudah masuk');
    await page.click('#sideAcct'); await page.click('#acctLogout'); await must(page, () => visible(page, '#authModal')); expect(await seen(page, ['.hello-pics', '#authById']) === 'true,true', 'sesudah keluar');

    const before = asked.length, st = baseState(); st.acct = { loggedIn: false, email: '' };
    const app = (await ctx.open(st, listen)).page; await app.click('#sideAcct'); await must(app, () => visible(app, '#authModal'));
    expect(await seen(app, ['#hello', '#tbBack', '#authOther', '#authNoAcct', '.auth-tabs', '#authSub']) === 'false,false,false,false,true,true', 'aplikasi Windows: ' + await seen(app, ['#hello', '#tbBack', '#authOther', '#authNoAcct', '.auth-tabs', '#authSub']));
    await app.waitForTimeout(300); expect(asked.length === before, 'aplikasi Windows mengunduh gambarnya: ' + asked.slice(before).join());
    const seenHp = [], hp = (await openGoogle(onPhone(ctx), { before: async (pg) => { pg.on('request', (r) => { if (/sambut-/.test(r.url())) seenHp.push(r.url()); }); } })).page; await must(hp, async () => new Set(seenHp).size === 3, 5000, 'tiga gambar di HP');
    await must(hp, () => hp.evaluate(() => [...document.querySelectorAll('.hello-pics img')].every((i) => i.complete && i.naturalWidth > 1000)));
  },

  async 'sambutan: tombol Kembali di aplikasi Android'(ctx) {
    const guest = await openTouch(ctx, { droid: true, account: false }), page = guest.page, back = () => page.evaluate(() => bdBack());
    await must(page, () => visible(page, '#hello')); expect(await back() === false, 'Kembali di layar sambutan tidak menutup aplikasinya');
    // menunya ada di Mulai Sesi: Kembali menutup menu itu dulu, lalu kembali ke layar sambutan
    await page.tap('#helloId'); await must(page, () => visible(page, '#vStart')); await page.tap('#mainMenuBtn');
    expect(await back() === true && !(await visible(page, '#mainMenu')) && !(await visible(page, '#hello')), 'Kembali tidak menutup menu'); expect(await back() === true && await visible(page, '#hello'), 'Kembali dari Mulai Sesi');
    const seen = (x) => page.evaluate((q) => document.querySelector(q).checkVisibility({ visibilityProperty: true }), x); // yang di belakang layar sambutan tetap punya ukuran
    for (const [b, sel] of [['#helloIn', '#authModal'], ['#helloUp', '#authPw2'], ['#helloId', '#vStart']]) {
      await page.tap(b); await must(page, () => seen(sel));
      expect(await back() === true && await seen('#hello') && !(await seen(sel)) && await back() === false, 'Kembali sesudah ' + b);
    }
    expect(await page.evaluate(() => history.length) === 2 || await page.evaluate(() => history.state) === null, 'riwayat halaman dipakai di aplikasi');
    // yang sudah masuk: password baru lewat email ditutup ke dasbornya, dan Kembali di dasbor tidak membuka layar sambutan
    const mine = await openTouch(ctx, { droid: true }), p = mine.page; await must(p, async () => (await p.$$('#devList .dev-item')).length === 1);
    await p.tap('#sideAcct'); await p.tap('#acctPwBtn'); await p.tap('#acpwForgot'); await must(p, () => visible(p, '#authModal'));
    expect(await p.evaluate(() => bdBack()) === true && !(await visible(p, '#authModal')) && !(await visible(p, '#hello')) && await p.evaluate(() => bdBack()) === false, 'Kembali dari password baru');
  },

  // Yang dibaca mesin pencari dan browser tanpa JavaScript: isinya sudah dalam bahasa alamatnya. Pilihan yang tersimpan hanya memindahkan
  // pembaca Indonesia dari alamat biasa, tidak pernah sebaliknya.
  async 'situs hub: bahasa menurut alamatnya'(ctx) {
    const st = baseState();
    fakeSite(st);
    const { page } = await ctx.open(st, cspWatch, 'privacy');
    const origin = new URL(page.url()).origin, look = (p) => p.evaluate(() => ({ at: location.pathname, lang: document.documentElement.lang, h1: document.querySelector('h1').textContent, saved: localStorage.getItem('bd.lang'), shown: document.querySelector('h1').checkVisibility({ visibilityProperty: true }), on: (document.querySelector('.bahasa [aria-pressed="true"]') || { dataset: {} }).dataset.lang }));
    const is = async (p, want, what) => { await waitFor(p, async () => JSON.stringify(await look(p).catch(() => 0)) === JSON.stringify(want)); expect(JSON.stringify(await look(p)) === JSON.stringify(want), what + ': ' + JSON.stringify(await look(p))); };
    const plain = await ctx.browser.newContext({ javaScriptEnabled: false }), p1 = await plain.newPage();
    try {
      for (const p of SITE) for (const [pre, lang, menu] of [['', 'en', 'Download,Security,Help,Wake a PC'], ['/id', 'id', 'Unduh,Keamanan,Bantuan,Nyalakan PC']]) {
        await p1.goto(origin + pre + p);
        expect(await p1.locator('html').getAttribute('lang') === lang && (await p1.locator('.menu a').allTextContents()).join() === menu && await p1.locator('h1').isVisible(), 'tanpa JavaScript: ' + pre + p);
        expect((await p1.locator('.layar img').evaluateAll((l) => l.filter((x) => x.checkVisibility()).map((x) => x.className.split(' ')[0]))).every((x) => x === lang), 'gambar tanpa JavaScript: ' + pre + p);
      }
    } finally { await plain.close(); }
    await is(page, { at: '/privacy', lang: 'en', h1: 'Privacy', saved: null, shown: true, on: 'en' }, 'belum memilih');
    // datang langsung ke halaman Indonesia: aplikasinya ikut berbahasa Indonesia
    await page.goto(origin + '/id/privacy');
    await is(page, { at: '/id/privacy', lang: 'id', h1: 'Privasi', saved: 'id', shown: true, on: 'id' }, 'langsung ke /id/');
    await page.goto(origin + '/terms?a=1#hukum');
    await waitFor(page, async () => page.url() === origin + '/id/terms?a=1#hukum');
    expect(page.url() === origin + '/id/terms?a=1#hukum', 'pilihan Indonesia di alamat biasa: ' + page.url());
    await page.click('.bahasa [data-lang=en]');
    await is(page, { at: '/terms', lang: 'en', h1: 'Terms of use', saved: 'en', shown: true, on: 'en' }, 'pindah ke Inggris');
    await page.goto(origin + '/id/help');
    await is(page, { at: '/id/help', lang: 'id', h1: 'Bantuan', saved: 'en', shown: true, on: 'id' }, 'pilihan Inggris di /id/');
    // katalog skripnya tidak sampai: halamannya tetap utuh dan dalam bahasanya
    st.routes['/i18n-en-situs.js'] = (req, res) => { res.writeHead(500); res.end(); };
    await page.goto(origin + '/help');
    await is(page, { at: '/help', lang: 'en', h1: 'Help', saved: 'en', shown: true, on: 'en' }, 'tanpa katalog');
    expect(!(await page.evaluate(() => window.__csp)).length, 'pelanggaran CSP: ' + await page.evaluate(() => window.__csp.join()));
  },

  // /download membaca /dl/rilis.json tiap kali dibuka; isinya selalu jadi teks, dan semua tautannya ke /dl/ di alamat yang dibuka.
  // Aplikasi Android dari /dl/android.json, yang terbit sendiri; di HP Android ia di urutan pertama.
  // Permintaan izin dari beberapa orang sekaligus: satu per satu, dan klik yang ditujukan ke yang lama tidak mengizinkan yang baru
  async 'persetujuan: permintaan baru menunggu giliran'(ctx) {
    const { page } = await ctx.open(baseState(), async (pg) => { await pg.clock.install({ time: new Date('2026-12-17T08:00:00Z').getTime() }); });
    const ask = (id, who, kind) => page.evaluate((a) => window.shell.askApprove(...a), [id, who, kind || '']);
    const sent = async () => (await posts(page)).filter((m) => m && m.cmd === 'approve').map((m) => m.id + ' ' + m.text).join();
    const text = () => page.textContent('#apText'), can = async () => [await page.isEnabled('#apAllow'), await page.isEnabled('#apView'), await page.isEnabled('#apDeny')].join();
    await ask('a1', 'TEMAN (36.86.1.2)');
    expect(await visible(page, '#apModal') && /^TEMAN \(36\.86\.1\.2\) ingin tersambung/.test(await text()) && /ditulis perangkat itu sendiri/.test(await text()), 'permintaan pertama: ' + await text());
    expect(await can() === 'false,false,true' && await page.evaluate(() => document.activeElement.id) === 'apDeny', 'Izinkan bisa ditekan begitu muncul: ' + await can());
    await page.clock.runFor(1100);
    expect(await can() === 'true,true,true', 'sesudah sedetik: ' + await can());
    await ask('a2', 'PENIPU (6.6.6.6)');
    await ask('a3', '140.213.9.9', 'term');
    expect(/^TEMAN/.test(await text()) && /ada 2 permintaan lain/.test(await page.textContent('#apLeft')), 'yang tampil diganti permintaan baru: ' + await text());
    // dua klik beruntun: yang kedua jatuh di permintaan berikutnya
    await page.evaluate(() => { const b = document.querySelector('#apAllow'); b.click(); b.click(); });
    expect(await sent() === 'a1 allow' && /^PENIPU/.test(await text()) && await can() === 'false,false,true', 'klik beruntun: ' + await sent() + ' / ' + await text());
    expect(await page.evaluate(() => document.activeElement.id) === 'apDeny', 'fokusnya tidak di Tolak');
    // di luar dialognya tidak menutup apa pun; Escape berarti Tolak
    await page.mouse.click(5, 5);
    expect(await visible(page, '#apModal'), 'klik di luar menutup pertanyaannya');
    await page.keyboard.press('Escape');
    expect(await sent() === 'a1 allow,a2 deny' && /^140\.213\.9\.9 ingin membuka Terminal/.test(await text()) && /kalau kamu mengenalnya/.test(await text()) && !(await visible(page, '#apView')), 'Escape: ' + await sent() + ' / ' + await text());
    await ask('a4', 'LAIN (6.6.6.7)');
    await page.evaluate(() => window.shell.approveGone('a4')); // yang menunggu pergi lebih dulu
    expect(!/permintaan lain/.test(await page.textContent('#apLeft')), 'yang sudah pergi masih dihitung');
    await page.evaluate(() => window.shell.approveGone('a3'));
    expect(!(await visible(page, '#apModal')), 'dialognya tertinggal');
    await ask('a5', '');
    expect(/^Perangkat tak dikenal ingin tersambung/.test(await text()) && await visible(page, '#apView'), 'sesudah semuanya selesai: ' + await text());
    await page.clock.runFor(1100);
    await page.click('#apView');
    expect(await sent() === 'a1 allow,a2 deny,a5 view' && !(await visible(page, '#apModal')), 'jawabannya: ' + await sent());
  },
  // Syarat dan privasi layanan bawaan: di formulir daftar dan di Tentang, hanya bagi yang memakai hub itu; di aplikasi dibuka browser PC
  async 'aturan layanan: hanya untuk hub bawaan'(ctx) {
    for (const [hub, site, want] of [['', 'https://fargrip.com', true], ['https://fargrip.com', 'https://fargrip.com', true], ['https://desk.contoh.id', 'https://fargrip.com', false], ['', '', false]]) {
      const st = baseState(), opened = [], what = JSON.stringify([hub, site]);
      Object.assign(st.local, { hub, site });
      Object.assign(st, { acct: { loggedIn: false, email: '' } });
      st.routes = { '/api/local/site': (req, res, b, json) => { opened.push(b.page); return json({ ok: true }); } };
      const { page } = await ctx.open(st, cspWatch);
      await page.click('#mainMenuBtn'); await page.click('#mainMenu [data-go="about"]');
      await waitFor(page, () => visible(page, '#aboutModal'));
      expect(await visible(page, '#aboutRules') === want, 'Tentang, ' + what);
      if (want) await page.click('#aboutRules [data-rule="privacy"]');
      await page.click('#aboutModal .modal-row [data-close]');
      await page.click('#sideAcct');
      await waitFor(page, () => visible(page, '#authModal'));
      expect(!(await visible(page, '#authRules')), 'masuk akun menampilkan aturannya, ' + what);
      await page.click('[data-auth="register"]');
      expect(await visible(page, '#authRules') === want, 'daftar, ' + what);
      if (want) {
        const url = page.url();
        await page.click('#authRules [data-rule="terms"]');
        await waitFor(page, async () => opened.length === 2);
        expect(opened.join() === 'privacy,terms' && page.url() === url && page.context().pages().length === 1, 'yang dibuka: ' + opened.join() + ' ' + page.url());
      }
    }
  },
  // Lisensi GPL-3.0 dan kode sumbernya bisa dibuka dari aplikasi, dari web, dan dari HP
  async 'tentang: lisensi dan kode sumber'(ctx) {
    const st = baseState(), opened = [];
    st.routes = Object.assign({}, st.routes, { '/api/local/opensource': (req, res, b, json) => { opened.push(req.method); return json({ ok: true }); } });
    const about = async (page) => { await page.click('#mainMenuBtn'); await page.click('#mainMenu [data-go="about"]'); await waitFor(page, () => visible(page, '#aboutModal')); };
    const list = (page) => page.$$eval('#licList .lic', (l) => l.map((d) => d.querySelector('span').textContent + ' = ' + d.querySelector('small').textContent));
    let { page } = await ctx.open(st, cspWatch);
    await about(page);
    expect(/ GPL-3\.0/.test(await page.textContent('#aboutModal')) && /Copyright © 2026 Godwin Nathaniel Simanjuntak \(Preman Hosting\)/.test(await page.textContent('#aboutModal')), 'Tentang tidak menyebut lisensi dan pemiliknya');
    const url = page.url(), tabs = page.context().pages().length;
    await page.click('#aboutSrc');
    await waitFor(page, async () => opened.length > 0);
    expect(opened.join() === 'POST' && page.url() === url && page.context().pages().length === tabs, 'Kode sumber di aplikasi: ' + opened.join() + ' ' + page.url());
    await page.click('#aboutLic');
    await waitFor(page, async () => (await list(page)).length > 0);
    const all = await list(page);
    expect(all[0] === 'FarGrip = GNU GPL 3' && all.length > 15 && /^ffmpeg [\d.]+ = GNU GPL 3$/.test(all[1]) && all.includes('github.com/pion = MIT'), 'daftar lisensi: ' + all.join(' | '));
    expect(!(await visible(page, '#aboutModal')) && !(await page.$$eval('.lic pre', (l) => l.filter((x) => x.checkVisibility()).length)), 'yang tampil lebih dulu bukan daftarnya');
    await page.click('.lic >> nth=0');
    const text = await page.$eval('.lic pre', (e) => e.innerText);
    expect(/^Copyright \(C\) 2026 Godwin Nathaniel Simanjuntak \(Preman Hosting\)\nSource code: https:/.test(text) && /GNU GENERAL PUBLIC LICENSE/.test(text) && /why-not-lgpl\.html>\.$/.test(text), 'isi lisensinya: ' + text.slice(0, 200) + ' … ' + text.slice(-80));
    for (const theme of ['light', 'dark']) {
      await page.emulateMedia({ colorScheme: theme });
      await waitFor(page, () => page.evaluate((x) => document.documentElement.dataset.theme === x && !document.documentElement.classList.contains('theme-swap'), theme));
      const bad = await contrastIssues(page, '#licModal');
      expect(!bad.length, 'kontras ' + theme + ': ' + JSON.stringify(bad).slice(0, 300));
    }
    // dibuka lagi: tidak diunduh ulang
    await page.click('#licModal .modal-row [data-close]');
    st.routes['/lisensi.txt'] = (req, res) => { res.writeHead(500); res.end(); };
    await about(page); await page.click('#aboutLic');
    expect((await list(page)).length === all.length, 'dibuka lagi: ' + (await list(page)).length);
    // tidak bisa diambil: dikatakan, dan dicoba lagi saat dibuka berikutnya
    await reload(page);
    await about(page); await page.click('#aboutLic');
    await waitFor(page, async () => /belum bisa dibuka/.test(await page.textContent('#licList')));
    delete st.routes['/lisensi.txt'];
    await page.keyboard.press('Escape');
    await about(page); await page.click('#aboutLic');
    await waitFor(page, async () => (await list(page)).length === all.length);
    expect((await list(page)).length === all.length, 'dicoba lagi: ' + await page.textContent('#licList'));
    expect(!(await page.evaluate(() => window.__csp)).length, 'pelanggaran CSP: ' + await page.evaluate(() => window.__csp.join()));

    // di web dan di HP: tautan biasa, dan daftarnya muat di layar sempit
    const web = await openTouch(ctx, { viewport: { width: 360, height: 640 } });
    page = web.page;
    await page.evaluate(() => { const c = document.querySelector('#aboutModal'); c.hidden = false; });
    expect(await page.$eval('#aboutSrc', (a) => a.getAttribute('href') + ' ' + a.target + ' ' + a.rel) === '/source _blank noopener', 'tautan kode sumber di web');
    expect(await page.$eval('#aboutSrc', (a) => { let kept = false; a.addEventListener('click', (e) => { kept = !e.defaultPrevented; e.preventDefault(); }); a.click(); return kept; }), 'tautannya dicegat di web');
    await page.tap('#aboutLic');
    await waitFor(page, async () => (await list(page)).length === all.length);
    await page.tap('.lic summary >> nth=0');
    const fit = await page.evaluate(() => { const b = document.querySelector('.lic-box').getBoundingClientRect(), p = document.querySelector('.lic pre'), s = [...document.querySelectorAll('.lic summary')].map((x) => x.getBoundingClientRect().height); return { in: b.left >= 0 && b.right <= innerWidth && b.bottom <= innerHeight, wide: document.querySelector('.lic-box .modal-body').scrollWidth <= document.querySelector('.lic-box .modal-body').clientWidth && p.scrollWidth <= p.clientWidth, low: Math.min(...s) }; });
    expect(fit.in && fit.wide && fit.low >= 44, 'di layar HP: ' + JSON.stringify(fit));
  },
  async 'situs hub: /download'(ctx) {
    const st = baseState(), H = 'AB'.repeat(32), APK = 'CD'.repeat(32);
    let rilis = null, versi = '7.6.5', apk = null;
    fakeSite(st);
    st.routes['/dl/android.json'] = (req, res, b, json) => (apk ? json(apk) : json({}, 404));
    st.routes['/dl/rilis.json'] = (req, res, b, json) => (rilis ? json(rilis('http://' + req.headers.host + '/dl/')) : json({}, 404));
    st.routes['/api/version'] = (req, res, b, json) => (versi ? json({ hub: '1', latest: { version: versi }, web: 'x' }) : json({}, 502));
    const { page } = await ctx.open(st, cspWatch, 'download');
    await Promise.all([page.waitForNavigation(), page.click('.bahasa [data-lang=id]')]);
    const look = async (p = page) => { await waitFor(p, async () => (await p.$('#udAtas')) && !(await p.$('#udMemuat'))); return p.evaluate(() => ({ h1: document.querySelector('h1').textContent, top: document.querySelector('#udAtas').innerText.replace(/\s+/g, ' ').trim(),
      links: [...document.querySelectorAll('#udAtas a, #udBawah a')].map((a) => a.getAttribute('href').replace(location.origin, '')), folds: [...document.querySelectorAll('#udBawah details')].map((d) => d.querySelector('summary').textContent + (d.open ? ' terbuka' : '')), low: document.querySelector('#udBawah').textContent, tags: document.querySelectorAll('#udBawah b, #udBawah img').length })); };
    // hub belum punya rilis.json: versi dari /api/version, installer yang selalu terbaru
    let v = await look();
    expect(v.top === 'Unduh untuk Windows Versi 7.6.5' && v.links.join() === '/dl/FarGrip-Setup.exe' && !v.low, 'tanpa rilis.json: ' + JSON.stringify(v));
    // hub tidak menjawab: tidak ada tombol unduh yang mati, dan bisa dicoba lagi di tempat
    versi = '';
    await reload(page);
    v = await look();
    expect(v.top === 'Unduhan sedang tidak tersedia, coba lagi sebentar. Coba lagi' && !v.links.length, 'hub tidak menjawab: ' + JSON.stringify(v));
    const file = (dl, kind, name, more) => ({ kind, file: name, url: dl + name, size: 33600000, sha256: H, ...more });
    rilis = (dl) => ({ name: 'NamaBaru', version: '9.9.9', date: '2026-12-23', files: [file(dl, 'windows-installer', 'Pasang.exe'), file(dl, 'windows-portable', 'x.exe', { url: 'https://lain.contoh.id/dl/x.exe' }), file(dl, 'linux-arm', 'l', { url: dl + '../api/version' }), file(dl, 'linux-arm64', 'm', { url: 'https://lain.contoh.id/m' }), file(dl, 'linux-amd64', 'linux')],
      notes: [{ version: '9.9.9', date: '2026-12-23', id: ['Baru <b>satu</b>'], en: ['New'] }, { version: '9.9.8', date: '2026-11-30', id: ['Lama <img src=x>'], en: ['Old'] }] });
    await page.click('#udAtas button');
    await waitFor(page, async () => (await page.textContent('h1')) === 'Unduh NamaBaru');
    v = await look();
    expect(v.h1 === 'Unduh NamaBaru' && (await page.title()) === 'Unduh NamaBaru untuk Windows dan Android', 'judul mengikuti nama di rilis.json: ' + v.h1 + ', ' + await page.title());
    expect(v.top === 'Unduh untuk Windows Versi 9.9.9, 23 Desember 2026, 34 MB Unduh versi portable (satu berkas, tanpa dipasang, 34 MB) SHA-256 installer, untuk memastikan berkasnya asli ' + H.toLowerCase(), 'isi atas: ' + v.top);
    expect(v.links.join() === '/dl/Pasang.exe,/dl/x.exe,/dl/linux', 'tautan (semua dari /dl/ alamat yang dibuka; yang di luar /dl/ tidak ada): ' + v.links.join());
    expect(v.folds.join() === 'Untuk Linux,Versi sebelumnya' && v.low.includes('Baru <b>satu</b>') && v.low.includes('Lama <img src=x>') && !v.tags, 'isi bawah: ' + JSON.stringify(v));
    await page.click('.bahasa [data-lang=en]');
    await waitFor(page, async () => (await page.textContent('h1').catch(() => '')) === 'Download NamaBaru');
    v = await look();
    expect(v.top.startsWith('Download for Windows Version 9.9.9, 23 December 2026, 34 MB') && v.low.includes('New') && !v.low.includes('Baru'), 'berbahasa Inggris: ' + JSON.stringify(v));
    // hub tanpa aplikasi Android: hanya Windows, selebar halamannya
    const hp = (p = page) => p.evaluate(() => { const e = document.querySelector('#udHp'), r = (x) => document.querySelector(x).getBoundingClientRect(), pc = r('#udAtas'), b = e.querySelector('a');
      return { seen: e.checkVisibility(), text: document.querySelector('#udApk').innerText.replace(/\s+/g, ' ').trim(), link: b ? b.getAttribute('href').replace(location.origin, '') : '', blue: [...document.querySelectorAll('.pasang .utama')].map((a) => a.textContent).join(),
        dy: Math.round(r('#udApk').top - pc.top), dx: Math.round(r('#udApk').left - pc.left), steps: Math.round(r('#udHp .langkah').top - r('.unduhan:not(#udHp) .langkah').top), over: document.documentElement.scrollWidth - innerWidth }; });
    let h = await hp();
    expect(!h.seen && h.blue === 'Download for Windows', 'tanpa android.json: ' + JSON.stringify(h));
    // ada: bersebelahan dan sejajar di layar lebar, Windows tetap yang biru
    apk = { version: '1.2.3', date: '2026-12-27', file: 'FarGrip-1.2.3.apk', size: 457439, sha256: APK, android: 8, beta: true };
    await Promise.all([page.waitForNavigation(), page.click('.bahasa [data-lang=id]')]);
    await look(); h = await hp();
    expect(h.seen && h.text === 'Unduh untuk Android Versi 1.2.3, 27 Desember 2026, 0,5 MB Masih versi uji coba, untuk Android 8 ke atas. SHA-256 APK, untuk memastikan berkasnya asli ' + APK.toLowerCase(), 'aplikasi Android: ' + h.text);
    expect(h.link === '/dl/FarGrip-1.2.3.apk' && h.blue === 'Unduh untuk Windows' && !h.dy && h.dx > 300 && !h.steps && h.over <= 0, 'letak di layar lebar: ' + JSON.stringify(h));
    // sudah bukan uji coba, dan berkas di luar /dl/ tidak pernah ditautkan
    apk = { ...apk, beta: false };
    await reload(page); await look();
    expect((await hp()).text.includes('0,5 MB Untuk Android 8 ke atas. SHA-256'), 'bukan uji coba: ' + (await hp()).text);
    for (const file of ['../api/version', 'https://lain.contoh.id/dl/x.apk', '', null]) {
      apk = { ...apk, file };
      await reload(page); await look();
      expect(!(await hp()).seen, 'berkas ' + file + ' tetap ditawarkan');
    }
    apk = { ...apk, file: 'FarGrip-1.2.3.apk' };
    // HP Android: aplikasinya di atas dan biru, juga bila rilis Windows sedang tidak terbaca; halaman depan menawarkannya
    const c2 = await ctx.browser.newContext({ viewport: { width: 412, height: 839 }, isMobile: true, hasTouch: true, userAgent: 'Mozilla/5.0 (Linux; Android 10; K) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/159.0.0.0 Mobile Safari/537.36' }), p2 = await c2.newPage();
    await cspWatch(p2);
    try {
      const origin = new URL(page.url()).origin;
      await p2.goto(origin + '/');
      await waitFor(p2, async () => (await p2.textContent('[data-unduh]')) === 'Download for Android');
      expect((await p2.textContent('.tutup .tbl')) === 'Download for Windows', 'tombol untuk PC-nya ikut berubah');
      await p2.click('[data-unduh]');
      await look(p2); h = await hp(p2);
      expect(h.seen && h.blue === 'Download for Android' && h.dy < 0 && !h.dx && h.over <= 0, 'di HP: ' + JSON.stringify(h));
      rilis = null; versi = '';
      await p2.reload(); await look(p2); h = await hp(p2);
      expect(h.seen && h.link === '/dl/FarGrip-1.2.3.apk' && (await p2.textContent('#udAtas')).includes('Try again'), 'Windows tidak terbaca: ' + JSON.stringify(h));
      apk = null;
      await p2.goto(origin + '/');
      await p2.waitForLoadState('networkidle');
      expect((await p2.textContent('[data-unduh]')) === 'Download for Windows', 'halaman depan menawarkan aplikasi yang tidak ada');
      const c = await p2.evaluate(() => window.__csp);
      expect(c.length === 0, 'pelanggaran CSP di HP: ' + c.join(', '));
    } finally { await c2.close(); }
    const csp = await page.evaluate(() => window.__csp);
    expect(csp.length === 0, 'pelanggaran CSP: ' + csp.join(', '));
  },

  // Halaman /bangun, memasangkan: tautannya ditukarkan sekali dan hilang dari alamat; yang sudah dipakai, yang untuk penjaga,
  // yang untuk hub lain, dan yang terpotong dijelaskan; tautan yang ditempel jalan; tidak ada rahasia yang tinggal di browser.
  async 'bangun: memasangkan lewat tautan, dan tautan yang ditolak'(ctx) {
    const st = baseState(), hub = fakeBangunHub(st);
    hub.pcs = [hub.pc('444555666', 'PC-KANTOR')];
    const { page } = await ctx.open(st, cspWatch, 'bangun#' + KODE_HP);
    let v = await bangunIs(page, (x) => x.rows['PC-KANTOR'], 'pembukaan pertama');
    expect(v.note === 'Sudah dipasangkan sebagai HP Uji.' && !v.pair && !v.hash, 'sesudah dipasangkan: ' + JSON.stringify(v));
    expect(JSON.stringify(hub.sentTo('pasang')) === JSON.stringify([{ code: KODE_HP, kind: 'phone' }]), 'penukaran: ' + JSON.stringify(hub.sentTo('pasang')));
    const origin = new URL(page.url()).origin;
    // dimuat ulang: masih dipasangkan, tanpa penukaran kedua
    await reload(page);
    await bangunIs(page, (x) => x.rows['PC-KANTOR'], 'dimuat ulang');
    expect(hub.sentTo('pasang').length === 1, 'kode ditukarkan lagi saat dimuat ulang');
    // tautan yang sama diketuk lagi di tab itu: hanya bagian '#'-nya berubah, halamannya tidak dimuat ulang
    const len = await page.evaluate(() => history.length);
    await page.evaluate((k) => { location.hash = k; }, KODE_HP);
    v = await bangunIs(page, (x) => x.bad, 'tautan dipakai kedua kali');
    expect(/sudah dipakai atau kedaluwarsa. Buat yang baru/.test(v.note) && /masih dipasangkan/.test(v.note) && v.rows['PC-KANTOR'] && !v.hash, 'tautan bekas di HP yang sudah dipasangkan: ' + JSON.stringify(v));
    await page.goBack(); // riwayatnya tidak menyimpan kode
    expect(len >= 1 && !(await bangunLook(page)).hash, 'kode masih ada di riwayat');

    // browser lain, belum dipasangkan
    const p2 = await (await ctx.browser.newContext({ locale: 'id-ID' })).newPage();
    await cspWatch(p2);
    try {
      await p2.goto(origin + '/bangun#' + KODE_HP);
      v = await bangunIs(p2, (x) => x.bad && x.pair, 'tautan bekas di browser lain');
      expect(/sudah dipakai atau kedaluwarsa/.test(v.note) && !/masih dipasangkan/.test(v.note), 'tautan bekas: ' + v.note);
      expect(/aplikasi FarGrip, lalu Pengaturan › Umum › HP dan penjaga › Tambah/.test(await p2.textContent('#bnSteps')) && !(await p2.$('input[type=password]')), 'cara memasangkan');
      // tautan untuk penjaga: tidak ada yang dikirim
      const before = hub.posts.length;
      await p2.goto(origin + '/bangun#' + KODE_PENJAGA + '.' + PARUH + '.' + PARUH);
      v = await bangunIs(p2, (x) => /untuk penjaga/.test(x.note), 'tautan penjaga');
      expect(v.bad && v.pair && !v.hash && /buat tautan untuk HP/.test(v.note), 'tautan penjaga: ' + JSON.stringify(v));
      const paste = async (text) => { await p2.fill('#bnLink', text); await p2.click('#bnPairGo'); };
      await paste(origin + '/bangun#' + KODE_PENJAGA + '.' + PARUH);
      await bangunIs(p2, (x) => /untuk penjaga/.test(x.note), 'tautan penjaga ditempel');
      expect(await p2.inputValue('#bnLink') === '', 'paruh kunci tinggal di kolomnya');
      await paste('https://hub.contoh.id/bangun#' + KODE_HP);
      await bangunIs(p2, (x) => /hub lain \(hub\.contoh\.id\)/.test(x.note), 'tautan hub lain');
      await paste(origin + '/bangun#' + KODE_HP.slice(0, 20));
      await bangunIs(p2, (x) => /tidak lengkap/.test(x.note), 'tautan terpotong');
      expect(hub.posts.length === before, 'tautan yang ditolak di halaman tetap dikirim: ' + JSON.stringify(hub.posts.slice(before)));
      // hub tidak terjangkau: kodenya bisa dicoba lagi tanpa tautan baru
      hub.codes.add(KODE_HP);
      hub.down = true;
      await paste('Ini tautannya: ' + origin + '/bangun#' + KODE_HP + '.\nBerlaku 10 menit');
      await bangunIs(p2, (x) => /tidak bisa dihubungi/.test(x.note), 'hub tidak terjangkau');
      hub.down = false;
      await p2.click('#bnRetry');
      await bangunIs(p2, (x) => x.rows['PC-KANTOR'] && /Sudah dipasangkan/.test(x.note), 'tautan yang ditempel');
      for (const p of [page, p2]) {
        const s = await bangunSecrets(p);
        expect(!s.found.length && s.keys.join() === 'bd.lang', 'yang tersimpan di browser: ' + JSON.stringify(s)); // hanya bahasanya (fresh di i18n.js)
      }
      expect(!hub.urls.some((u) => u.includes(KODE_HP) || u.includes(KODE_PENJAGA)) && !JSON.stringify(hub.posts).includes(PARUH), 'kode atau paruh kunci terkirim lewat alamat');
      expect((await p2.evaluate(() => window.__csp)).length === 0 && (await page.evaluate(() => window.__csp)).length === 0, 'pelanggaran CSP');
    } finally { await p2.context().close(); }
  },

  // Halaman /bangun tanpa cookie: caranya dijelaskan, juga bila browsernya menolak cookie, sebelum atau sesudah kodenya dipakai.
  async 'bangun: tanpa cookie, dan kredensial yang berakhir'(ctx) {
    const st = baseState(), hub = fakeBangunHub(st);
    hub.pcs = [hub.pc('444555666', 'PC-KANTOR')];
    const { page } = await ctx.open(st, null, 'bangun');
    let v = await bangunIs(page, (x) => x.pair, 'belum dipasangkan');
    expect(v.note === '' && /Layar Utama iPhone/.test(await page.textContent('#bnIcon')), 'belum dipasangkan: ' + JSON.stringify(v));
    // browser menolak cookie: kodenya tidak dihabiskan. Seperti Chromium yang data situsnya diblokir di setelan,
    // navigator.cookieEnabled tetap true; yang ditulis ke document.cookie hilang begitu saja.
    const p2 = await (await ctx.browser.newContext({ locale: 'id-ID' })).newPage();
    try {
      await p2.addInitScript(() => { Object.defineProperty(document, 'cookie', { get: () => '', set: () => {} }); });
      await p2.goto(new URL('/bangun#' + KODE_HP, page.url()).href);
      v = await bangunIs(p2, (x) => /menolak cookie/.test(x.note), 'cookie ditolak');
      expect(v.pair && !v.hash && hub.posts.length === 0, 'kode dihabiskan walau cookie ditolak: ' + JSON.stringify(hub.posts));
    } finally { await p2.context().close(); }
    // browser membuang cookie diam-diam
    hub.keepCookie = false;
    await page.fill('#bnLink', KODE_HP);
    await page.click('#bnPairGo');
    await bangunIs(page, (x) => x.pair && /tidak menyimpan cookie/.test(x.note), 'cookie dibuang');
    // dipasangkan, lalu berakhir di tempat lain
    hub.keepCookie = true;
    for (const [end, re] of [['removed', /sudah dikeluarkan dari akun/], ['again', /Password akun sudah diganti/]]) {
      hub.codes.add(KODE_HP);
      await page.fill('#bnLink', KODE_HP);
      await page.click('#bnPairGo');
      await bangunIs(page, (x) => x.rows['PC-KANTOR'], 'dipasangkan ulang');
      hub.end = end;
      await page.click('.bn-pc .bn-btn');
      v = await bangunIs(page, (x) => x.pair && x.bad, 'kredensial berakhir (' + end + ')');
      expect(re.test(v.note), end + ': ' + v.note);
    }
    // tautan yang ditolak dibuka di HP yang kredensialnya sudah berakhir: sebab penolakannya tidak tertimpa
    const p3 = await (await ctx.browser.newContext({ locale: 'id-ID', storageState: await page.context().storageState() })).newPage(); // dengan cookie HP itu
    try {
      await p3.goto(new URL('/bangun#' + KODE_PENJAGA + '.' + PARUH, page.url()).href);
      v = await bangunIs(p3, (x) => x.pair, 'tautan penjaga di HP yang sudah berakhir');
      expect(v.bad && /untuk penjaga/.test(v.note), 'sebab penolakan tertimpa: ' + v.note);
    } finally { await p3.context().close(); }
    // lupakan HP ini: ditanya dulu, lalu berakhir di hub dan cookie-nya hilang
    hub.codes.add(KODE_HP);
    await page.fill('#bnLink', KODE_HP);
    await page.click('#bnPairGo');
    await bangunIs(page, (x) => x.rows['PC-KANTOR'], 'dipasangkan ulang');
    await page.click('#bnForget');
    await page.click('#bnAskNo');
    expect(await visible(page, '#bnForget') && hub.sentTo('lupa').length === 0, 'batal melupakan');
    await page.click('#bnForget');
    await page.click('#bnAskGo');
    await bangunIs(page, (x) => x.pair && /sudah dilupakan/.test(x.note), 'melupakan');
    expect(!hub.paired && (await page.context().cookies(new URL('/api/bangun', page.url()).href)).length === 0, 'kredensial atau cookie masih ada');
    await reload(page);
    v = await bangunIs(page, (x) => x.pair, 'sesudah dilupakan');
    expect(v.note === '', 'sesudah dilupakan: ' + v.note);
  },

  // Halaman /bangun, daftar dan menyalakan: tiga jawaban soal penjaga sebelum mencoba, PC yang hanya bisa dari aplikasi,
  // hitungan lalu "Menyala", dan daftar cek setelah 3 menit.
  async 'bangun: daftar PC, menyalakan, dan daftar cek 3 menit'(ctx) {
    const st = baseState(), hub = fakeBangunHub(st);
    const list = hub.pcs = [
      hub.pc('444555666', 'PC-KANTOR'),
      hub.pc('111222333', 'PC-LAMA', { net: 'unknown', relays: ['PC-RUMAH', 'Pi Rumah'] }),
      hub.pc('222333444', 'PC-SENDIRI', { net: 'none', relays: [] }),
      hub.pc('333444555', 'PC-ENTAH', { net: 'unknown', relays: [] }),
      hub.pc('555666777', 'PC-APLIKASI', { net: '', relays: [], why: 'app' }),
      hub.pc('666777888', 'PC-KUNCI', { relays: [], why: 'key' }),
      hub.pc('777888999', 'PC-NYALA', { online: true }),
    ];
    const { page } = await ctx.open(st, async (pg) => { await pg.clock.install(); }, 'bangun#' + KODE_HP);
    let v = await bangunIs(page, (x) => Object.keys(x.rows).length === 7, 'daftar PC');
    const r = v.rows, off = Object.entries(r).filter(([n]) => n !== 'PC-NYALA');
    expect(off.every(([, x]) => x.state === 'Offline' && x.last === 'terakhir tersambung 2 jam lalu') && r['PC-NYALA'].state === 'Menyala' && !r['PC-NYALA'].last && !r['PC-NYALA'].plan, 'keadaan PC: ' + JSON.stringify(r));
    expect(/lewat Pi Rumah, yang sedang menyala di jaringan yang sama/.test(r['PC-KANTOR'].plan) && r['PC-KANTOR'].go === 'Nyalakan', 'same: ' + JSON.stringify(r['PC-KANTOR']));
    expect(/^Belum diketahui siapa/.test(r['PC-LAMA'].plan) && /lewat PC-RUMAH dan Pi Rumah;/.test(r['PC-LAMA'].plan) && r['PC-LAMA'].go === 'Tetap coba', 'unknown: ' + JSON.stringify(r['PC-LAMA']));
    expect(/^Tidak ada penjaga yang menyala di jaringan PC itu/.test(r['PC-SENDIRI'].plan) && /Tidak ada penjaga yang menyala sekarang/.test(r['PC-ENTAH'].plan) && /^Penjaga = /.test(v.guard), 'tanpa penjaga: ' + JSON.stringify(v));
    expect(/hanya bisa dinyalakan dari aplikasi/.test(r['PC-APLIKASI'].plan) && /Pasangkan ulang penjaganya/.test(r['PC-KUNCI'].plan), 'hanya dari aplikasi: ' + JSON.stringify(r));
    expect(['PC-SENDIRI', 'PC-ENTAH', 'PC-APLIKASI', 'PC-KUNCI', 'PC-NYALA'].every((n) => !r[n].go), 'tombol di PC yang tidak bisa dicoba');
    const row = (name) => page.locator('.bn-pc', { has: page.locator('.bn-name', { hasText: new RegExp('^' + name + '$') }) });
    const go = (name) => row(name).locator(':scope > .bn-btn').click();
    // berhasil
    await go('PC-KANTOR');
    v = await bangunIs(page, (x) => /^Membangunkan… 0:0/.test(x.rows['PC-KANTOR'].state), 'hitungan');
    expect(v.rows['PC-KANTOR'].msg === 'Sinyal menyala dikirim ke PC-KANTOR lewat Pi Rumah.' && !v.rows['PC-KANTOR'].go, 'sesudah mengirim: ' + JSON.stringify(v.rows['PC-KANTOR']));
    expect(JSON.stringify(hub.sentTo('nyala')) === '[{"id":"444555666"}]', 'perintah: ' + JSON.stringify(hub.sentTo('nyala')));
    await advance(page, 42000);
    await bangunIs(page, (x) => /^Membangunkan… 0:4\d$/.test(x.rows['PC-KANTOR'].state), 'hitungan 42 detik');
    // dimuat ulang selagi menunggu: hitungannya lanjut, dan yang diingat hanya ID dan waktunya. Dimuat ulang tepat sesudah
    // sebuah pemeriksaan: permintaan yang mulai selagi halamannya diganti tidak pernah dikabarkan selesai, dan advance() menunggunya.
    const asked = hub.urls.length;
    await advance(page, 6000, () => hub.urls.length > asked);
    await reload(page);
    await bangunIs(page, (x) => x.rows['PC-KANTOR'] && /^Membangunkan… 0:[45]\d$/.test(x.rows['PC-KANTOR'].state), 'hitungan sesudah dimuat ulang');
    const kept = await page.evaluate(() => JSON.stringify({ ...sessionStorage }));
    expect(/^\{"bd\.bangun":"\{\\"444555666\\":\d+\}"\}$/.test(kept), 'yang diingat selagi menunggu: ' + kept);
    list[0].online = true;
    await advance(page, 10000, () => false);
    await bangunIs(page, (x) => x.rows['PC-KANTOR'].state === 'Menyala' && x.rows['PC-KANTOR'].msg === 'PC-KANTOR sudah menyala', 'menyala');
    expect(await page.evaluate(() => sessionStorage.length) === 0, 'perintah yang sudah berhasil masih diingat');
    // mati lagi dalam semenit itu
    list[0].online = false;
    await advance(page, 16000);
    await bangunIs(page, (x) => x.rows['PC-KANTOR'].state === 'Offline' && !x.rows['PC-KANTOR'].msg && x.rows['PC-KANTOR'].go === 'Nyalakan', 'mati lagi sesudah menyala');
    // penjaga tidak memastikan; ditolak hub: tidak ada hitungan
    hub.sent = { net: 'same', relays: [], relayed: 0 };
    await go('PC-LAMA');
    await bangunIs(page, (x) => x.rows['PC-LAMA'].state === 'Offline' && /PC-RUMAH dan Pi Rumah tidak memastikan/.test(x.rows['PC-LAMA'].msg), 'tidak dipastikan');
    hub.sent = { error: bangunMsg('Penjaga yang sedang menyala belum bisa memeriksa'), why: 'key' };
    await go('PC-LAMA');
    await bangunIs(page, (x) => x.rows['PC-LAMA'].state === 'Offline' && /jadi akan menolaknya/.test(x.rows['PC-LAMA'].msg), 'ditolak hub');
    // 3 menit tanpa hasil: daftar cek, lalu Tutup
    hub.sent = { net: 'unknown', relays: ['Pi Rumah'], relayed: 2 };
    await go('PC-LAMA');
    v = await bangunIs(page, (x) => /^Membangunkan/.test(x.rows['PC-LAMA'].state), 'hitungan kedua');
    expect(/lewat Pi Rumah dan lewat 1 PC lain yang masih versi lama\. Belum pasti ada yang satu jaringan dengan PC-LAMA\.$/.test(v.rows['PC-LAMA'].msg), 'pesan versi lama: ' + v.rows['PC-LAMA'].msg);
    await advance(page, 150000); // jam halaman juga ikut waktu sungguhan, jadi disisakan jarak
    expect(!(await bangunLook(page)).rows['PC-LAMA'].check, 'daftar cek sebelum 3 menit');
    await advance(page, 36000);
    v = await bangunIs(page, (x) => x.rows['PC-LAMA'].check, 'daftar cek');
    expect(/^PC ini belum menyala setelah 3 menit\. Periksa:.*Penjaga:.*BIOS:.*kartu jaringan:.*Shut down atau Sleep:/.test(v.rows['PC-LAMA'].check) && v.rows['PC-LAMA'].state === 'Offline', 'isi daftar cek: ' + v.rows['PC-LAMA'].check);
    await row('PC-LAMA').locator('.bn-check .bn-btn', { hasText: 'Tutup' }).click();
    await bangunIs(page, (x) => !x.rows['PC-LAMA'].check && x.rows['PC-LAMA'].go === 'Tetap coba', 'daftar cek ditutup');
    // internet HP hilang: daftarnya tetap, dan pemberitahuannya hilang sendiri
    hub.down = true;
    await advance(page, 16000);
    await bangunIs(page, (x) => /tidak bisa dihubungi/.test(x.note) && x.rows['PC-LAMA'], 'internet hilang');
    hub.down = false;
    await advance(page, 16000);
    await bangunIs(page, (x) => !x.note && x.rows['PC-LAMA'], 'internet kembali');
    // menyalakan dan melupakan tanpa internet: dikatakan apa yang gagal, dan hilang sendiri sesudah hub terjangkau lagi
    hub.down = true;
    await go('PC-KANTOR');
    await bangunIs(page, (x) => x.rows['PC-KANTOR'].msg === 'Perintahnya belum pasti sampai di hub. Coba lagi.' && x.rows['PC-KANTOR'].go === 'Nyalakan', 'menyalakan tanpa internet');
    await bangunIs(page, (x) => /^Hub tidak bisa dihubungi/.test(x.note), 'pemberitahuan tanpa internet');
    await page.click('#bnForget');
    await page.click('#bnAskGo');
    v = await bangunIs(page, (x) => /^HP ini belum pasti dilupakan/.test(x.note), 'melupakan tanpa internet');
    expect(v.retry === 'Lupakan' && await visible(page, '#bnForget'), 'tombol sesudah gagal melupakan: ' + JSON.stringify(v.retry));
    await advance(page, 16000);
    expect(/^HP ini belum pasti dilupakan/.test((await bangunLook(page)).note), 'sebabnya tertimpa selagi hub belum terjangkau');
    hub.down = false;
    await advance(page, 16000);
    await bangunIs(page, (x) => !x.note && !x.rows['PC-KANTOR'].msg && x.rows['PC-KANTOR'].go === 'Nyalakan', 'sesudah hub terjangkau lagi');
    expect(hub.paired && hub.sentTo('lupa').length === 0, 'HP dilupakan tanpa ditekan lagi');
    // jawaban hub yang hanya berlaku sebentar: tetap terbaca sesudah daftar berikutnya, lalu hilang
    hub.sent = { error: bangunMsg('PC lain di akunmu baru saja diminta') };
    await go('PC-KANTOR');
    await bangunIs(page, (x) => /Coba lagi 10 detik lagi/.test(x.rows['PC-KANTOR'].msg) && x.rows['PC-KANTOR'].go === 'Nyalakan', 'terlalu cepat');
    await advance(page, 4000);
    expect(/Coba lagi 10 detik lagi/.test((await bangunLook(page)).rows['PC-KANTOR'].msg), 'pesan 10 detik hilang terlalu cepat');
    await advance(page, 14000);
    await bangunIs(page, (x) => !x.rows['PC-KANTOR'].msg, 'pesan 10 detik tertinggal');
  },

  // Halaman /bangun di layar 320 px dengan huruf yang lebar, tema terang dan gelap, dan bahasa Inggris lewat tombolnya.
  async 'bangun: layar sempit, dua tema, dan bahasa Inggris'(ctx) {
    const st = baseState(), hub = fakeBangunHub(st);
    st.pageOpts = { viewport: { width: 320, height: 640 }, hasTouch: true, isMobile: true };
    st.routes['/uji-huruf-lebar.css'] = (req, res) => { // dari origin yang sama: lolos CSP style-src 'self'
      res.writeHead(200, { 'Content-Type': 'text/css' });
      res.end('body, body * { font-family: "DejaVu Sans", Verdana, sans-serif !important; }');
    };
    hub.pcs = [hub.pc('444555666', 'PC-KANTOR-DENGAN-NAMA-YANG-PANJANG'), hub.pc('111222333', 'PC-LAMA', { net: 'unknown' }), hub.pc('222333444', 'PC-SENDIRI', { net: 'none', relays: [] })];
    const { page } = await ctx.open(st, async (pg) => { await cspWatch(pg); await pg.clock.install(); }, 'bangun#' + KODE_PENJAGA + '.' + PARUH);
    const wide = () => page.addStyleTag({ url: new URL('/uji-huruf-lebar.css', page.url()).href });
    const check = async (what) => {
      for (const theme of ['light', 'dark']) {
        await page.emulateMedia({ colorScheme: theme });
        await waitFor(page, () => page.evaluate((t) => document.documentElement.dataset.theme === t, theme));
        const bad = await contrastIssues(page, '#home', 4.5);
        expect(!bad.length, what + ', ' + theme + ', kontras: ' + bad.join(' | '));
        expect(await page.evaluate(() => getComputedStyle(document.body).backgroundColor) === (theme === 'dark' ? 'rgb(21, 23, 26)' : 'rgb(255, 255, 255)'), what + ': latar ' + theme);
      }
      const fit = await page.evaluate(() => ({ over: document.documentElement.scrollWidth - innerWidth, cut: [...document.querySelectorAll('#home *')].filter((e) => e.checkVisibility() && e.getBoundingClientRect().right > innerWidth + 0.5).map((e) => e.id || e.className),
        small: [...document.querySelectorAll('#home button, #home input')].filter((e) => e.checkVisibility() && e.getBoundingClientRect().height < 44).map((e) => e.id || e.className) }));
      expect(fit.over <= 0 && !fit.cut.length && !fit.small.length, what + ', 320 px: ' + JSON.stringify(fit));
    };
    await wide();
    await bangunIs(page, (x) => x.pair && x.bad, 'layar memasangkan');
    await check('memasangkan');
    await page.fill('#bnLink', KODE_HP);
    await page.tap('#bnPairGo');
    await bangunIs(page, (x) => Object.keys(x.rows).length === 3, 'daftar PC');
    await check('daftar');
    // satu PC sedang dibangunkan, satu lagi sudah lewat 3 menit
    await page.locator('.bn-pc > .bn-btn').nth(1).tap();
    await bangunIs(page, (x) => /^Membangunkan/.test(x.rows['PC-LAMA'].state), 'dibangunkan');
    await advance(page, 190000, () => false);
    await page.locator('.bn-pc > .bn-btn').first().tap();
    await bangunIs(page, (x) => x.rows['PC-LAMA'].check && /^Membangunkan/.test(x.rows['PC-KANTOR-DENGAN-NAMA-YANG-PANJANG'].state), 'daftar cek dan hitungan');
    await page.tap('#bnForget');
    await check('daftar cek');
    // Inggris: seluruh halaman, juga kalimat dari hub
    await Promise.all([page.waitForNavigation(), page.tap('[data-lang="en"]')]);
    await settled(page);
    await wide();
    let v = await bangunIs(page, (x) => Object.keys(x.rows).length === 3, 'daftar Inggris');
    const en = async () => page.evaluate(() => ({ lang: document.documentElement.lang, on: document.querySelector('[data-lang][aria-pressed="true"]').dataset.lang, title: document.title, missing: [...bdLang.missing], text: document.querySelector('#home').innerText }));
    let e = await en();
    expect(e.lang === 'en' && e.on === 'en' && e.title === 'Wake a PC · FarGrip' && !e.missing.length && /Wake a PC from anywhere/.test(e.text), 'bahasa Inggris: ' + JSON.stringify(e));
    // yang sedang dibangunkan dan daftar ceknya tetap ada sesudah ganti bahasa
    expect(/^Waking… /.test(v.rows['PC-KANTOR-DENGAN-NAMA-YANG-PANJANG'].state) && /^The PC still isn't on/.test(v.rows['PC-LAMA'].check) && /^No wake helper is on/.test(v.rows['PC-SENDIRI'].plan), 'daftar Inggris: ' + JSON.stringify(v.rows));
    await check('daftar Inggris');
    await page.locator('.bn-check .bn-btn', { hasText: 'Close' }).nth(1).tap();
    await bangunIs(page, (x) => !x.rows['PC-LAMA'].check && x.rows['PC-LAMA'].go === 'Try anyway', 'daftar cek ditutup, Inggris');
    hub.end = 'again';
    await page.locator('.bn-pc > .bn-btn').nth(1).tap();
    v = await bangunIs(page, (x) => x.pair && x.bad, 'berakhir, Inggris');
    e = await en();
    expect(/^The account password was changed/.test(v.note) && !e.missing.length && !/\b(yang|tidak|dan|untuk)\b/i.test(e.text), 'berakhir, Inggris: ' + JSON.stringify([v.note, e]));
    await check('memasangkan Inggris');
    await page.fill('#bnLink', KODE_PENJAGA);
    await page.tap('#bnPairGo');
    await bangunIs(page, (x) => /^This link is for a wake helper/.test(x.note), 'penolakan hub, Inggris');
    expect(JSON.stringify((await bangunSecrets(page)).keys) === '["bd.lang"]', 'yang tersimpan selain bahasa');
    expect((await page.evaluate(() => window.__csp)).length === 0, 'pelanggaran CSP');
  },

  // Halaman di browser biasa / HP: satu kolom terang dengan warna dan font yang sama dengan aplikasi, form lalu PC
  // terakhir. Di HP tidak melebar keluar layar. Tanpa token, browser tidak memanggil API lokal sama sekali.
  async 'browser: satu kolom terang, juga di HP'(ctx) {
    const st = baseState();
    st.browser = true;
    st.storage = { 'bd.recent': JSON.stringify([{ id: '444555666', name: 'PC-KANTOR', t: 1 }, { id: '777888999', name: '', t: 0 }]) };
    const { page } = await ctx.open(st, null, '?web=1');
    expect(await page.evaluate(() => !document.body.classList.contains('app') && document.body.classList.contains('dash')), 'halaman browser tidak memakai tampilan dasbor aplikasi');
    expect(await visible(page, '#home') && !(await visible(page, '#shell')), 'halaman browser tidak tampil');
    const look = await page.evaluate(() => {
      const cs = (sel, p) => getComputedStyle(document.querySelector(sel))[p];
      const aksen = document.createElement('i'); aksen.style.color = 'var(--aksen)'; document.body.append(aksen);
      const biru = getComputedStyle(aksen).color; aksen.remove();
      return { bg: cs('#home', 'backgroundColor'), go: cs('#go', 'backgroundColor'), biru };
    });
    expect(look.bg === 'rgb(255, 255, 255)' && look.go === look.biru, 'gaya tidak sama dengan aplikasi: ' + JSON.stringify(look));
    // PC terakhir: klik mengisi ID lalu pindah ke password
    expect((await page.$$eval('#recentList button', (e) => e.map((x) => x.textContent))).join('|') === '444 555 666PC-KANTOR|777 888 999', 'daftar PC terakhir');
    await page.click('#recentList button');
    expect((await page.inputValue('#fid')) === '444 555 666' && (await page.evaluate(() => document.activeElement.id)) === 'fpw', 'klik PC terakhir tidak mengisi ID');
    await page.fill('#fid', '12');
    await page.fill('#fpw', 'x');
    await page.click('#go');
    expect((await page.textContent('#status')) === 'ID tidak valid' && /err/.test(await page.getAttribute('#status', 'class')), 'galat tidak tampil di bawah form');
    expect(!(st.tokless || []).length, 'browser memanggil API lokal: ' + JSON.stringify(st.tokless));
    // HP
    await page.setViewportSize({ width: 390, height: 844 });
    const hp = await page.evaluate(() => ({
      over: document.documentElement.scrollWidth - innerWidth,
      inFont: Math.min(...['#fid', '#fpw'].map((s) => parseFloat(getComputedStyle(document.querySelector(s)).fontSize))), // < 16px: HP memperbesar halaman saat diketik
      go: document.querySelector('#go').getBoundingClientRect().width, form: document.querySelector('#form').getBoundingClientRect().width,
    }));
    expect(hp.over <= 0 && hp.inFont >= 16 && Math.abs(hp.go - hp.form) < 2, 'tampilan HP: ' + JSON.stringify(hp));
    expect(await visible(page, '#recentList button'), 'di HP PC terakhir tetap ada');
  },

  // Dua tombol bahasa di halaman awal: bahasa yang dipakai ditandai, pilihannya
  // tersimpan, ID yang sudah diketik tetap ada sesudah halaman dimuat ulang, dan password tidak ikut ke alamat.
  async 'browser: pengunjung baru halaman PC di LAN mendapat bahasa Inggris'(ctx) {
    const st = baseState();
    Object.assign(st, { browser: true, pageOpts: { locale: 'de-DE' } });
    const { page } = await ctx.open(st, null, '?web=1#777888999');
    const look = () => page.evaluate(() => [bdLang.lang, localStorage.getItem('bd.lang'), document.documentElement.lang].join());
    expect(await look() === 'en,en,en', 'pertama kali: ' + await look());
    await reload(page);
    expect(await look() === 'en,en,en', 'dibuka lagi: ' + await look());
    // yang sudah memakainya sejak bawaannya Indonesia tidak berubah
    await page.evaluate(() => { localStorage.clear(); localStorage.setItem('bd.theme', 'light'); });
    await reload(page);
    expect(await look() === 'id,,id', 'yang sudah pernah: ' + await look());
  },
  async 'browser: tombol bahasa menyimpan pilihan dan memuat ulang halaman'(ctx) {
    const st = baseState();
    st.browser = true;
    const { page } = await ctx.open(st, null, '?web=1#777888999');
    const press = (l) => page.click(`#home [data-lang="${l}"]`);
    const look = () => page.evaluate(() => ({ lang: bdLang.lang, on: [...document.querySelectorAll('#home [data-lang][aria-pressed="true"]')].map((b) => b.dataset.lang).join(), n: document.querySelectorAll('#home [data-lang][aria-pressed]').length,
      kept: localStorage.getItem('bd.lang'), id: document.querySelector('#fid').value, url: location.search + location.hash })).catch(() => ({}));
    const is = async (want, what) => {
      await waitFor(page, async () => JSON.stringify(await look()) === JSON.stringify(want), 5000);
      expect(JSON.stringify(await look()) === JSON.stringify(want), what + ': ' + JSON.stringify(await look()));
    };
    await is({ lang: 'id', on: 'id', n: 2, kept: 'id', id: '777 888 999', url: '?web=1#777888999' }, 'browser berbahasa Indonesia'); // langsung disimpan (fresh di i18n.js)
    await page.evaluate(() => { window.__same_doc = true; });
    await press('id'); // bahasa yang sedang dipakai: tersimpan, tanpa muat ulang
    expect(await page.evaluate(() => window.__same_doc && localStorage.getItem('bd.lang')) === 'id', 'memilih bahasa yang sama memuat ulang, atau tidak tersimpan');
    await page.fill('#fid', '444555666');
    await page.fill('#fpw', 'rahasia-uji');
    await press('en');
    await is({ lang: 'en', on: 'en', n: 2, kept: 'en', id: '444 555 666', url: '?web=1#444555666' }, 'ke Inggris');
    await settled(page);
    await page.fill('#fid', '12');
    await page.evaluate(() => document.querySelector('#go').click());
    expect((await page.textContent('#status')) === 'Invalid ID', 'pesan form: ' + await page.textContent('#status'));
    // kolom kosong: ID dari alamat yang lama tidak kembali
    await page.fill('#fid', '');
    await press('id');
    await is({ lang: 'id', on: 'id', n: 2, kept: 'id', id: '', url: '?web=1' }, 'kembali ke Indonesia');
    await settled(page);
    // simpanan diblokir: tidak dimuat ulang, dan sebabnya dikatakan
    await page.evaluate(() => { Storage.prototype.setItem = () => { throw new Error('diblokir'); }; });
    await press('en');
    expect((await page.textContent('#status')) === 'Pilihan bahasa tidak bisa disimpan di browser ini', 'simpanan diblokir: ' + await page.textContent('#status'));
  },

  // Browser biasa di PC ini (mis. pengguna Windows lain membuka 127.0.0.1:8780) tidak punya token aplikasi: semua API
  // lokal ditolak, ID / password PC ini tidak pernah tampil, dan halamannya tidak rusak.
  async 'keamanan: tanpa token aplikasi, data PC ini tertutup'(ctx) {
    const st = baseState();
    st.noToken = true;
    const { page } = await ctx.open(st);
    await page.waitForTimeout(300);
    expect((st.tokless || []).some((x) => x.endsWith('/api/local')), 'halaman tidak mencoba API lokal: ' + JSON.stringify(st.tokless));
    const shown = await page.evaluate(() => document.body.innerText);
    expect(!shown.includes('pw-pc-ini') && !shown.includes('111 222 333'), 'data PC ini tampil tanpa token');
  },

  // Tamu / perangkat yang baru install tidak boleh masuk dengan ID + password: "Hanya perangkat di akun saya". Pilihannya
  // tersimpan (dan kembali bila aplikasi menolak, mis. PC ini belum masuk akun), kartu PC ini menyatakan password tidak
  // dipakai dan tidak ikut disalin, lalu memperingatkan bila PC ini keluar dari akun.
  async 'keamanan: hanya perangkat di akun saya'(ctx) {
    const st = baseState();
    let refuse = 'Masuk akun FarGrip dulu di PC ini';
    st.routes = {
      '/api/local/settings': (req, res, body, json) => {
        if (req.method !== 'POST') return json(st.settings);
        if (refuse) return json({ error: refuse });
        Object.assign(st.settings, body);
        if (body && 'verify' in body) st.local.verify = body.verify;
        return json(st.settings);
      },
      '/api/local/account': (req, res, body, json) => {
        if (req.method === 'POST' && body && body.action === 'logout') st.acct = { loggedIn: false, email: '' };
        return json(st.acct);
      },
    };
    const toasts = [];
    const { page } = await ctx.open(st, async (pg) => {
      await pg.exposeFunction('__toast', (t) => { toasts.push(t); });
      await pg.addInitScript(() => {
        document.addEventListener('DOMContentLoaded', () => {
          const t = document.getElementById('toast');
          new MutationObserver(() => { if (!t.hidden) window.__toast(t.textContent); }).observe(t, { childList: true, subtree: true, attributes: true });
        });
      });
    });
    await page.click('#mainMenuBtn');
    await page.click('#mainMenu [data-go="set"]');
    await page.click('#vSet [data-tab="aman"]');
    expect(/akun saya/.test(await page.$eval('#setVerify option[value="acct"]', (o) => o.textContent)), 'pilihan "Hanya perangkat di akun saya" tidak ada');
    // ditolak aplikasi: pesannya tampil dan pilihan kembali ke ID + password
    await page.selectOption('#setVerify', 'acct');
    await waitFor(page, async () => toasts.some((t) => t.includes(refuse)));
    expect(toasts.some((t) => t.includes(refuse)), 'penolakan tidak ditampilkan: ' + toasts.join(' | '));
    expect((await page.$eval('#setVerify', (e) => e.value)) === '', 'pilihan tidak kembali setelah ditolak');
    refuse = '';
    await page.selectOption('#setVerify', 'acct');
    await waitFor(page, async () => toasts.some((t) => /ID \+ password ditolak/.test(t)));
    expect(st.log.some((x) => x.url === '/api/local/settings' && x.body && x.body.verify === 'acct'), 'pilihan tidak dikirim ke aplikasi');
    expect((await page.$eval('#setVerify', (e) => e.value)) === 'acct', 'pilihan tidak tersimpan');
    // PC ini: password tidak dipakai, catatan info
    await page.click('#mainMenuBtn');
    await page.click('#mainMenu [data-go="me"]');
    expect((await page.textContent('#mePw')) === 'Tidak dipakai', 'password masih ditampilkan sebagai password yang berlaku');
    expect(await visible(page, '#meVerifyNote'), 'catatan hanya-akun tidak tampil');
    const note = await page.$eval('#meVerifyNote', (e) => ({ c: e.className, t: e.textContent }));
    expect(/info/.test(note.c) && !/bad/.test(note.c) && /ID \+ password ditolak/.test(note.t), 'catatan: ' + JSON.stringify(note));
    // salin: password tidak ikut
    await page.evaluate(() => { window.__copied = []; window.copyText = (t) => window.__copied.push(t); });
    await page.click('#vMe [data-me="copypw"]');
    await waitFor(page, async () => toasts.some((t) => /Password tidak dipakai/.test(t)));
    expect(toasts.some((t) => /Password tidak dipakai/.test(t)), 'salin password tanpa penjelasan');
    await page.click('.nav-item[data-view="start"]');
    expect((await page.textContent('#stPw')) === 'Tidak dipakai' && (await visible(page, '#stVerifyNote')), 'Mulai Sesi masih menawarkan password');
    await page.click('#vStart [data-me="copyboth"]');
    const copied = await page.evaluate(() => window.__copied);
    expect(copied.length === 1 && copied[0] === 'ID: 111 222 333', 'yang tersalin: ' + JSON.stringify(copied));
    // keluar akun: PC ini tidak bisa diremote siapa pun, peringatannya merah
    await page.click('#sideAcct');
    await page.click('#acctLogout');
    await page.click('#mainMenuBtn');
    await page.click('#mainMenu [data-go="me"]');
    await waitFor(page, async () => /bad/.test(await page.$eval('#meVerifyNote', (e) => e.className)));
    const warn = await page.$eval('#meVerifyNote', (e) => ({ c: e.className, t: e.textContent }));
    expect(/Tidak bisa diremote/.test(await page.textContent('#meState')), 'tidak ada yang bisa menyambung, tetapi statusnya: ' + await page.textContent('#meState'));
    expect(/bad/.test(warn.c) && /tidak bisa diremote/.test(warn.t) && /belum masuk akun/.test(warn.t), 'peringatan setelah keluar akun: ' + JSON.stringify(warn));
  },

  // BUG-14: akses akun PC ini dicabut dari perangkat lain. PC ini tetap di hub bawaan tanpa akun, dan dasbor mengatakan apa
  // yang masih bisa (atau bahwa tidak ada yang bisa menyambung), dengan jalan keluarnya, juga di Pengaturan › Jaringan.
  async 'akun: dicabut dari perangkat lain, dasbor mengatakan apa yang masih bisa'(ctx) {
    const st = baseState();
    st.settings.hub = '';
    st.local.verify = '';
    st.routes = {
      '/api/local/account/devices': (req, res, body, json) => json(st.acct.loggedIn ? { devices: [] } : { devices: [], loggedIn: false }),
      '/api/local/account': (req, res, body, json) => {
        if (req.method === 'POST' && body.action === 'login') { st.acct = { loggedIn: true, email: body.email, hasKey: true }; st.local.hubNoAcct = false; }
        return json(st.acct);
      },
      '/api/local/settings': (req, res, body, json) => {
        if (req.method === 'POST' && body.leaveHub) { st.local.hubNoAcct = false; st.local.hub = ''; }
        return json(st.settings);
      },
    };
    const { page } = await ctx.open(st);
    const pill = () => page.textContent('#meState'), text = () => page.textContent('#goneText');
    const jaringan = async () => { await page.click('#mainMenuBtn'); await page.click('#mainMenu [data-go="set"]'); await page.click('#vSet [data-tab="net"]'); };
    const pcIni = async () => { await page.click('#mainMenuBtn'); await page.click('#mainMenu [data-go="me"]'); };
    await waitFor(page, async () => (await page.textContent('#acctName')) === 'gilang');
    expect(!(await visible(page, '#goneBanner')), 'pemberitahuan tampil selagi masuk akun');
    // password akun diganti di PC lain
    st.acct = { loggedIn: false, email: '', hasKey: false };
    st.local.hubNoAcct = true;
    await page.evaluate(() => window.shell.acctChanged());
    await waitFor(page, () => visible(page, '#goneBanner'), 8000);
    await pcIni();
    // sebabnya menurut hub; hub versi lama tidak menyebutnya, jadi kalimatnya menyebut kedua kemungkinan
    for (const [why, say, not] of [['expired', /^Akses akun PC ini sudah habis masa berlakunya.*Tidak ada yang mencabutnya/, /dicabut dari perangkat lain/],
      ['', /^PC ini sudah keluar dari akun: aksesnya dicabut dari perangkat lain, atau habis masa berlakunya/, /Tidak ada yang mencabutnya/],
      ['ended', /^Akses akun PC ini dicabut dari perangkat lain, jadi/, /habis/]]) {
      st.local.acctGone = why;
      await waitFor(page, async () => say.test(await text()), 8000);
      expect(say.test(await text()) && !not.test(await text()), 'sebab "' + why + '": ' + await text());
    }
    for (const [verify, allow, say, state] of [
      ['', true, /dicabut dari perangkat lain.*tetap bisa diremote lewat internet dengan ID \+ password\.$/, /Siap diremote/],
      ['pw+ask', true, /dengan ID \+ password, setelah disetujui di PC ini\.$/, /Siap diremote/],
      ['ask', true, /lewat internet dengan ID, setelah disetujui di PC ini\.$/, /Siap diremote/],
      ['acct', true, /Tidak ada yang bisa meremote PC ini, karena PC ini hanya menerima perangkat di akun\.$/, /^\s*Tidak bisa diremote\s*$/],
      ['', false, /Tidak ada yang bisa meremote PC ini, karena remote dimatikan di Pengaturan\.$/, /Remote dimatikan/],
    ]) {
      st.local.verify = verify; st.local.allowRemote = allow;
      await waitFor(page, async () => say.test(await text()) && state.test(await pill()), 8000);
      expect(say.test(await text()) && state.test(await pill()), 'verifikasi "' + verify + '", remote ' + allow + ': ' + await text() + ' | ' + await pill());
    }
    st.local.verify = ''; st.local.allowRemote = true;
    await jaringan();
    expect(/Hub bawaan FarGrip, tanpa akun/.test(await page.textContent('#setHubVal')) && await visible(page, '#setHubStay'), 'Jaringan: ' + await page.textContent('#setHubVal'));
    for (const theme of ['light', 'dark']) {
      await page.evaluate((t) => { document.documentElement.dataset.theme = t; }, theme);
      const bad = [...await contrastIssues(page, '#goneBanner', 4.5), ...await contrastIssues(page, '#setHubStay', 4.5)];
      expect(!bad.length, 'kontras ' + theme + ': ' + bad.join(' | '));
      if (process.env.BD_SHOT_DIR) await page.screenshot({ path: path.join(process.env.BD_SHOT_DIR, 'akun-dicabut-' + theme + '.png') });
    }
    // Lepas dari hub: ditanya dulu, lalu semuanya hilang
    for (const btn of ['#goneLeave', '#setHubLeave']) {
      await page.click(btn);
      expect(await visible(page, '#cfModal') && /hanya bisa diremote dari jaringan yang sama/.test(await page.textContent('#cfText')), btn + ': ' + await page.textContent('#cfText'));
      if (btn === '#goneLeave') await page.click('#cfModal [data-close]');
    }
    expect(!st.log.some((x) => x.body && x.body.leaveHub), 'dilepas tanpa menunggu jawaban');
    await page.click('#cfGo');
    await waitFor(page, async () => !(await visible(page, '#goneBanner')));
    expect(st.log.some((x) => x.url === '/api/local/settings' && x.body && x.body.leaveHub === true), '"Lepas dari hub" tidak dikirim ke aplikasi');
    expect(!(await visible(page, '#goneBanner')) && !(await visible(page, '#setHubStay')) && /Tidak dipakai/.test(await page.textContent('#setHubVal')), 'masih tampil sesudah dilepas');
    // Masuk lagi
    st.local.hubNoAcct = true;
    await waitFor(page, () => visible(page, '#goneBanner'), 8000);
    await page.click('#goneLogin');
    expect((await page.textContent('#authTitle')) === 'Masuk ke FarGrip', '"Masuk lagi" tidak membuka dialog masuk');
    await page.fill('#authEmail', 'gilang@contoh.id'); await page.fill('#authPw', 'password-baru-1');
    await page.click('#authGo');
    await waitFor(page, async () => !(await visible(page, '#goneBanner')));
    expect(!(await visible(page, '#goneBanner')), 'pemberitahuan tertinggal sesudah masuk lagi');
  },

  // BUG-14: dialog yang mengeluarkan PC lain dari akun mengatakan nasib PC itu, sebelum dan sesudahnya.
  async 'akun: ganti password, hapus akun, dan hapus PC menyebut nasib PC lain'(ctx) {
    const st = baseState();
    st.peers = [];
    st.devices = [{ id: '444555666', name: 'PC-KANTOR', online: true }];
    const { page } = await ctx.open(st);
    const asked = [];
    page.on('dialog', (d) => { asked.push(d.message()); d.accept(); });
    const says = (t) => /keluar/.test(t) && /ID \+ password[^.;]*tetap bisa diremote/.test(t) && /hanya menerima perangkat di akun[^.]*tidak bisa diremote sampai ada yang masuk akun/.test(t);
    await waitFor(page, async () => (await page.textContent('#acctName')) === 'gilang');
    await page.click('#sideAcct'); await page.click('#acctPwBtn');
    expect(says(await page.textContent('#acpwSub')), 'ganti password: ' + await page.textContent('#acpwSub'));
    await page.click('#acpwModal [data-close]');
    for (const hub of ['https://hub.contoh.id', '']) { // PC ini sendiri: tanpa alamat hub, ia lepas dari hub bawaan
      st.settings.hub = hub;
      await page.click('.nav-item[data-view="all"]');
      await page.click('#mainMenuBtn'); await page.click('#mainMenu [data-go="set"]');
      await page.click('#vSet [data-tab="net"]');
      await waitFor(page, async () => (hub ? /hub\.contoh/ : /lewat akun kamu/).test(await page.textContent('#setHubVal')));
      await page.click('#vSet [data-tab="umum"]');
      await page.evaluate(() => document.querySelector('#setDelAcct').click());
      const t = await page.textContent('#acpwSub');
      expect(says(t) && /PC ini juga lepas dari hub/.test(t) === !hub, 'hapus akun (hub "' + hub + '"): ' + t);
      await page.click('#acpwModal [data-close]');
    }
    await page.click('.nav-item[data-view="all"]');
    await page.click('#shell .dev-item:has-text("PC-KANTOR")');
    await page.click('#devMenuBtn'); await page.click('#devMenu button:has-text("Detail perangkat")');
    await page.click('#ifRemove');
    await waitFor(page, () => visible(page, '#rmModal'));
    expect(asked.length === 1 && says(asked[0]), 'pertanyaan hapus PC: ' + asked.join(' | '));
    expect(says(await page.textContent('#rmModal')), 'sesudah hapus PC: ' + await page.textContent('#rmModal'));
  },

  // BUG-37: PC yang keluar dari akun tetapi masih tersambung ke hub (isian out) punya keadaan sendiri: tombolnya aktif dan
  // langsung memakai password PC itu. PC yang mati, dan semua PC di hub versi lama (tanpa isian out), tetap "Offline".
  async 'akun: PC yang keluar dari akun bisa disambung dengan password-nya'(ctx) {
    const st = baseState();
    st.peers = [];
    const out = { id: '777888999', name: 'PC-RUMAH', online: false, count: 0, out: true };
    st.devices = [{ id: '444555666', name: 'PC-KANTOR', online: true, count: 0, out: false }, out, { id: '888999000', name: 'PC-GUDANG', online: false, count: 0, out: false }];
    const { page } = await ctx.open(st);
    const pick = async (name) => { await page.click('#shell .dev-item:has-text("' + name + '")'); await waitFor(page, async () => (await page.textContent('#devName')) === name); };
    const card = () => page.evaluate(() => ({
      pill: document.querySelector('#devState').textContent.trim(), note: !!document.querySelector('#devOut')?.offsetWidth, side: document.querySelector('.dev-item.sel').textContent,
      mati: ['#preview', '#devActions [data-act="go"]', '#devActions [data-act="terminal"]'].filter((s) => document.querySelector(s).disabled).length,
    }));
    const opened = async () => (await posts(page)).filter((m) => m && m.cmd === 'openSession');
    const last = async (n) => { await waitFor(page, async () => (await opened()).length === n); const l = await opened(); expect(l.length === n, n + ' jendela sesi diharapkan: ' + JSON.stringify(l)); return l[n - 1]; };
    await waitFor(page, async () => (await page.$$('#shell .dev-item')).length === 3);
    await page.click('.nav-item[data-view="all"]');

    // tiga keadaan
    await pick('PC-KANTOR');
    let c = await card();
    expect(c.pill === 'Siap' && !c.note && !c.mati && c.side === 'PC-KANTOR', 'PC online: ' + JSON.stringify(c));
    await pick('PC-GUDANG');
    c = await card();
    expect(OFFLINE.test(c.pill) && !c.note && c.mati === 3 && /Offline/.test(c.side), 'PC mati: ' + JSON.stringify(c));
    await pick('PC-RUMAH');
    c = await card();
    expect(c.pill === 'Keluar dari akun' && c.note && !c.mati && /Keluar dari akun/.test(c.side), 'PC keluar dari akun: ' + JSON.stringify(c));
    const note = await page.textContent('#devOut');
    expect(/keluar dari akunmu/.test(note) && /Masuk akun lagi di sana/.test(note) && /dari jauh sesudah tersambung/.test(note), 'penjelasan kartu: ' + note);
    for (const theme of ['light', 'dark']) {
      await page.evaluate((t) => { document.documentElement.dataset.theme = t; }, theme);
      const bad = [...await contrastIssues(page, '#vDevice .dev-head', 4.5), ...await contrastIssues(page, '#devOut', 4.5), ...await contrastIssues(page, '.dev-item.sel', 4.5)];
      expect(!bad.length, 'kontras ' + theme + ': ' + bad.join(' | '));
      if (process.env.BD_SHOT_DIR) await page.screenshot({ path: path.join(process.env.BD_SHOT_DIR, 'akun-pc-keluar-' + theme + '.png') });
    }
    await page.click('#devMenuBtn'); await page.click('#devMenu button:has-text("Detail perangkat")');
    expect(/Keluar dari akun/.test(await page.textContent('#ifRows')), 'detail: ' + await page.textContent('#ifRows'));
    await page.click('#infoModal [data-close]');

    // Sambungkan dan Terminal: password-nya ditanyakan, lalu yang tersimpan dipakai; kunci akun tidak pernah dicoba
    await page.click('#devActions [data-act="terminal"]');
    await waitFor(page, () => visible(page, '#pwModal'));
    expect(await visible(page, '#pwModal'), 'password PC itu tidak ditanyakan');
    await page.fill('#pwInput', 'rahasia-rumah');
    await page.check('#pwRemember');
    await page.click('#pwForm button[type=submit]');
    let o = await last(1);
    expect(o.id === out.id && o.password === 'rahasia-rumah' && !o.acct && o.opts.term, 'Terminal: ' + JSON.stringify(o));
    await page.evaluate((id) => window.shell.relay('connected', id, [id, 'PC-RUMAH']), out.id);
    await page.click('#devActions [data-act="go"]');
    o = await last(2);
    expect(o.password === 'rahasia-rumah' && !o.acct && !(await visible(page, '#pwModal')), 'password tersimpan: ' + JSON.stringify(o));
    expect(!(await page.evaluate((id) => window.shell.acctDev(id), out.id)), 'Mulai Sesi tanpa password masih mencoba kunci akun');
    // terlihat juga di jaringan yang sama: tetap tanpa kunci akun
    st.peers = [{ id: out.id, name: 'PC-RUMAH', addr: '192.168.1.8:8780', via: 'LAN', ago: 100 }];
    await waitFor(page, () => page.evaluate(() => S.peers.length === 1), 6000);
    expect((await card()).pill === 'Keluar dari akun', 'di LAN: ' + JSON.stringify(await card()));
    await page.click('#preview');
    o = await last(3);
    expect(o.password === 'rahasia-rumah' && !o.acct, 'lewat LAN: ' + JSON.stringify(o));
    st.peers = [];
    await waitFor(page, () => page.evaluate(() => S.peers.length === 0), 6000);

    // ubin ini digambar selagi PC-nya keluar dari akun
    await page.click('#quick .ql-add'); await page.click('#qlOwn');
    await page.fill('#qlName', 'Catatan'); await page.fill('#qlTarget', 'notepad');
    await page.click('#qoForm button[type=submit]');
    await waitFor(page, async () => !!(await page.$('#quick .ql-item')));

    // masuk akun lagi di sana: kembali seperti biasa
    out.online = true; out.out = false;
    await page.evaluate(() => window.shell.acctChanged());
    await waitFor(page, async () => (await card()).pill === 'Siap');
    expect(!(await card()).note, 'penjelasan tertinggal sesudah masuk akun lagi');
    await page.click('#devActions [data-act="go"]');
    o = await last(4);
    expect(o.acct && !o.password, 'sesudah masuk akun lagi: ' + JSON.stringify(o));
    // ubin Peluncur Cepat mengikuti keadaan PC-nya saat diklik, juga bila berubah selagi kartunya terbuka
    await page.click('#quick .ql-item');
    o = await last(5);
    expect(o.acct && !o.password && o.opts.launch === 'notepad', 'ubin sesudah masuk akun lagi: ' + JSON.stringify(o));
    out.online = false; out.out = true;
    await page.evaluate(() => window.shell.acctChanged());
    await waitFor(page, async () => (await card()).pill === 'Keluar dari akun');
    await page.click('#quick .ql-item');
    o = await last(6);
    expect(!o.acct && o.password === 'rahasia-rumah' && o.opts.launch === 'notepad', 'ubin sesudah keluar dari akun: ' + JSON.stringify(o));
    // hub versi lama: tanpa isian out
    out.online = false; delete out.out;
    await page.evaluate(() => window.shell.acctChanged());
    await waitFor(page, async () => OFFLINE.test((await card()).pill));
    c = await card();
    expect(OFFLINE.test(c.pill) && !c.note && c.mati === 3, 'hub versi lama: ' + JSON.stringify(c));
  },

  // BUG-37: pesan sesudah password akun diganti mengatakan bagaimana PC lain tampil dan cara menyambungnya; hub versi lama
  // (tanpa isian out) menampilkannya "Offline", jadi jalannya Mulai Sesi.
  async 'akun: pesan sesudah ganti password menyebut cara menyambung ke PC lain'(ctx) {
    const mark = /tampil "Keluar dari akun" di daftar sampai ada yang masuk akun lagi di sana/, start = /tampil "Offline".*lewat Mulai Sesi dengan ID dan password/;
    for (const [hub, dev, say, not] of [['baru', { out: false }, mark, start], ['lama', {}, start, mark]]) {
      for (const lupa of [false, true]) {
        const st = baseState();
        st.peers = [];
        st.devices = [{ id: '444555666', name: 'PC-KANTOR', online: true, count: 0, ...dev }];
        if (lupa) st.acct = { loggedIn: false, email: '' };
        st.routes = { '/api/local/account': (req, res, body, json) => {
          if (req.method === 'POST' && body.action === 'forgot') {
            if (!body.new) return json(resetReply(body));
            st.acct = { loggedIn: true, email: body.email, hasKey: true };
          }
          return json(st.acct);
        } };
        const { page } = await ctx.open(st);
        if (lupa) {
          await waitFor(page, () => visible(page, '#vStart'));
          await page.click('#sideAcct'); await page.click('#authForgot');
          await page.fill('#authEmail', 'gilang@contoh.id'); await page.click('#authGo');
          await codeStep(page); await newPwStep(page, 'password-baru-1');
          await page.click('#authGo');
        } else {
          await waitFor(page, async () => !!(await page.$('#shell .dev-item')));
          await page.click('#sideAcct'); await page.click('#acctPwBtn');
          await page.fill('#acpwOld', 'password-lama'); await page.fill('#acpwNew', 'password-baru-1'); await page.fill('#acpwNew2', 'password-baru-1');
          await page.click('#acpwGo');
        }
        await waitFor(page, async () => /[Pp]assword.*diganti/.test(await page.textContent('#toast')));
        const t = await page.textContent('#toast');
        expect(say.test(t) && !not.test(t), 'hub ' + hub + (lupa ? ', lupa password' : '') + ': ' + t);
        expect(/versi lama tampil "Offline"/.test(t) === (hub === 'baru'), 'hub ' + hub + ', PC versi lama: ' + t);
      }
    }
  },

  // No. 6: "Ganti password" di menu akun harus membuka dialog password akun, bukan dialog sambung ke PC lain,
  // walaupun sebelumnya dialog password PC lain pernah dibuka.
  async 'akun: ganti password membuka dialog akun'(ctx) {
    const st = baseState();
    const { page } = await ctx.open(st);
    // buka dialog password PC-KANTOR dulu, lalu batal (dulu: st.ask tertinggal dan dipakai dialog akun)
    await page.click('#preview');
    expect(await visible(page, '#pwModal'), 'dialog password PC tidak terbuka');
    await page.click('#pwModal [data-close]');
    // menu akun > Ganti password
    await page.click('#sideAcct');
    await page.click('#acctPwBtn');
    expect(await visible(page, '#acpwModal'), 'dialog ganti password akun tidak terbuka');
    expect(!(await visible(page, '#pwModal')), 'dialog sambung ke PC lain ikut terbuka');
    expect((await page.textContent('#acpwTitle')) === 'Ganti password akun', 'judul dialog akun salah');
    await page.fill('#acpwOld', 'password-lama');
    await page.fill('#acpwNew', 'password-baru-1');
    await page.fill('#acpwNew2', 'password-baru-1');
    await page.click('#acpwGo');
    const isCall = (x) => x.url === '/api/local/account' && x.body && x.body.action === 'password';
    await waitFor(page, async () => st.log.some(isCall) && !(await visible(page, '#acpwModal')));
    const call = st.log.find(isCall);
    expect(call, 'permintaan ganti password tidak dikirim (pesan dialog: "' + await page.textContent('#acpwErr') + '", dialog terbuka: ' +
      await visible(page, '#acpwModal') + ', isi lama: "' + await page.inputValue('#acpwOld') + '", POST: ' + JSON.stringify(st.log.map((x) => x.url)) + ')');
    expect(call.body.password === 'password-lama' && call.body.new === 'password-baru-1', 'isi permintaan ganti password salah');
    const leaked = (await posts(page)).filter((m) => m && m.cmd === 'openSession');
    expect(!leaked.length, 'password akun terkirim sebagai sambungan ke PC lain: ' + JSON.stringify(leaked));
    expect(!(await visible(page, '#acpwModal')), 'dialog akun tidak tertutup setelah berhasil');
  },

  async 'akun: hapus akun membuka dialog akun'(ctx) {
    const st = baseState();
    const { page } = await ctx.open(st);
    await page.click('#mainMenuBtn');
    await page.click('#mainMenu [data-go="set"]');
    await page.waitForTimeout(300);
    await page.click('#setDelAcct');
    expect(await visible(page, '#acpwModal'), 'dialog hapus akun tidak terbuka');
    expect((await page.textContent('#acpwTitle')) === 'Hapus akun FarGrip?', 'judul dialog hapus akun salah');
    expect(!(await visible(page, '#acpwNew')), 'kolom password baru tampil saat hapus akun');
    await page.fill('#acpwOld', 'password-akun');
    await page.click('#acpwGo');
    await page.waitForTimeout(300);
    expect(st.log.some((x) => x.body && x.body.action === 'delete' && x.body.password === 'password-akun'), 'permintaan hapus akun tidak dikirim');
  },

  // KAM-03: PC yang dikeluarkan masih memegang kunci akun. Pemilik diberi tahu apa yang masih bisa dilakukan PC itu, dan
  // ganti password akun tinggal sekali klik, tetapi tidak dipaksa.
  async 'akun: setelah PC dikeluarkan, dialog menjelaskan sisa aksesnya dan menawarkan ganti password'(ctx) {
    const st = baseState();
    st.peers = [];
    st.devices = [{ id: '444555666', name: 'PC-KANTOR', online: true }, { id: '777888999', name: 'PC-GUDANG', online: false }];
    let answer = null;
    st.routes = { '/api/local/account/devices': (req, res, body, json) => {
      if (req.method === 'POST' && answer) return json(answer, answer.error ? 502 : 200);
      if (req.method === 'POST') st.devices = st.devices.filter((d) => d.id !== body.id);
      json({ devices: st.devices });
    } };
    const { page } = await ctx.open(st);
    page.on('dialog', (d) => d.accept());
    const remove = async (name) => { // menu perangkat › Detail perangkat › Hapus
      await waitFor(page, async () => !!(await page.$('#shell .dev-item:has-text("' + name + '")')));
      await page.click('#shell .nav-item[data-view="all"]');
      await page.click('#shell .dev-item:has-text("' + name + '")');
      await page.click('#devMenuBtn');
      await page.click('#devMenu button:has-text("Detail perangkat")');
      await page.click('#ifRemove');
    };
    // hub gagal menghapus, atau PC ini sendiri sudah keluar: tidak pernah bilang "dikeluarkan"
    for (const [a, re] of [[{ error: 'Server menolak permintaan' }, /Gagal mengeluarkan dari akun: Server menolak/], [{ devices: [], loggedIn: false }, /sudah tidak masuk akun/]]) {
      answer = a;
      await remove('PC-KANTOR');
      await waitFor(page, async () => re.test(await page.textContent('#toast')));
      expect(re.test(await page.textContent('#toast')) && !(await visible(page, '#rmModal')), 'gagal menghapus: ' + await page.textContent('#toast'));
    }
    answer = null;
    await remove('PC-KANTOR');
    await waitFor(page, () => visible(page, '#rmModal'));
    const text = await page.textContent('#rmModal');
    expect(/PC-KANTOR dikeluarkan dari akun/.test(text) && /masih bisa mengendalikan PC lain di akun kamu tanpa password, sampai password akun diganti/.test(text), 'isi dialog: ' + text);
    const btns = await page.$$eval('#rmModal button', (l) => l.map((b) => [b.textContent, b.classList.contains('primary')]));
    expect(JSON.stringify(btns) === '[["Ganti password sekarang",true],["Nanti",false]]', 'tombol: ' + JSON.stringify(btns));
    for (const dark of [false, true]) {
      await page.evaluate((d) => { document.documentElement.dataset.theme = d ? 'dark' : 'light'; }, dark);
      const bad = await contrastIssues(page, '#rmModal', 4.5);
      expect(!bad.length, 'kontras: ' + bad.join(' | '));
    }
    await page.click('#rmModal [data-close]');
    expect(!(await visible(page, '#rmModal')) && !(await visible(page, '#acpwModal')), '"Nanti" tidak menutup, atau memaksa ganti password');
    await remove('PC-GUDANG');
    await waitFor(page, () => visible(page, '#rmModal'));
    await page.click('#rmGo');
    expect(!(await visible(page, '#rmModal')) && await visible(page, '#acpwModal') && (await page.textContent('#acpwTitle')) === 'Ganti password akun', '"Ganti password sekarang" tidak membuka dialog ganti password');
    // PC yang bukan bagian akun: tidak ada yang perlu dijelaskan
    await page.click('#acpwModal [data-close]');
    st.peers = [{ id: '444555666', name: 'PC-KANTOR', addr: '192.168.1.9:8780', via: 'LAN', ago: 100 }];
    await page.evaluate(() => localStorage.setItem('bd.devices', JSON.stringify([{ id: '444555666', name: 'PC-KANTOR', last: 1, quick: [] }])));
    await page.reload();
    await page.waitForTimeout(400);
    await remove('PC-KANTOR');
    await waitFor(page, async () => /Dihapus dari daftar/.test(await page.textContent('#toast')));
    expect(!(await visible(page, '#rmModal')), 'dialog akun muncul untuk PC di luar akun');
  },

  // BUG-65: PC yang sudah keluar dari akun tidak lagi memegang kuncinya: cukup dihapus, tanpa pertanyaan dan tanpa tawaran
  // ganti password.
  async 'akun: PC yang sudah keluar dari akun cukup dihapus dari daftar'(ctx) {
    for (const state of [{ out: true }, { out: false, keyOld: true }]) { // menyala tanpa akun; mati, password akun diganti sejak itu
      const st = baseState();
      st.peers = [];
      st.devices = [{ id: '444555666', name: 'PC-KANTOR', online: false, pub: '04aa', ...state }, { id: '777888999', name: 'PC-GUDANG', online: true, out: false, pub: '04bb' }];
      st.routes = { '/api/local/account/devices': (req, res, body, json) => {
        if (req.method === 'POST') st.devices = st.devices.filter((d) => d.id !== body.id);
        json({ devices: st.devices });
      } };
      const { page } = await ctx.open(st);
      const asked = [];
      page.on('dialog', (d) => { asked.push(d.message()); d.accept(); });
      await waitFor(page, async () => !!(await page.$('#devList .dev-item:has-text("PC-KANTOR")')));
      await page.click('.nav-item[data-view="all"]');
      await page.click('#devList .dev-item:has-text("PC-KANTOR")');
      await page.click('#devMenuBtn'); await page.click('#devMenu button:has-text("Detail perangkat")');
      await page.click('#ifRemove');
      await waitFor(page, async () => /PC-KANTOR/.test(await page.textContent('#toast')));
      expect((await page.textContent('#toast')) === 'PC-KANTOR sudah keluar dari akun, jadi cukup dihapus dari daftar', 'pesan: ' + await page.textContent('#toast'));
      expect(!asked.length && !(await visible(page, '#rmModal')), 'masih ditanya atau ditawari ganti password: ' + asked.join(' | '));
      expect(st.devices.length === 1 && (await page.$$('#devList .dev-item')).length === 1, 'tidak terhapus dari akun');
    }
  },

  // Dialog sesudah menghapus PC yang mati: hub yang belum tahu kunci mana yang dipegangnya (keyOld tidak dikirim) tidak boleh
  // membuat orang mengganti password sekali lagi.
  async 'akun: menghapus PC yang mati, tawaran ganti password menyebut pengecualiannya bila hub belum tahu'(ctx) {
    for (const [what, state, unless] of [['belum diketahui', { online: false }, true], ['kuncinya masih berlaku', { online: false, keyOld: false }, false], ['menyala, hub lama', { online: true }, false]]) {
      const st = baseState();
      st.peers = [];
      st.devices = [{ id: '444555666', name: 'PC-KANTOR', pub: '04aa', ...state }];
      const { page } = await ctx.open(st);
      page.on('dialog', (d) => d.accept());
      await waitFor(page, async () => !!(await page.$('#devList .dev-item')));
      await page.click('.nav-item[data-view="all"]');
      await page.click('#devMenuBtn'); await page.click('#devMenu button:has-text("Detail perangkat")');
      await page.click('#ifRemove');
      await waitFor(page, () => visible(page, '#rmModal'));
      expect(await visible(page, '#rmModal') && (await visible(page, '#rmUnless')) === unless, what + ': pengecualian ' + await visible(page, '#rmUnless'));
    }
  },

  // BUG-39: PC dengan versi lama (hub tidak punya kunci identitasnya) lepas dari hub begitu akunnya dicabut, jadi semua
  // dialog yang menjanjikan "ID + password tetap bisa" menyebut namanya. Tanpa PC seperti itu tidak ada peringatan.
  async 'akun: dialog memperingatkan tentang PC dengan FarGrip versi lama'(ctx) {
    const PCS = (pub, out) => [['111222333', 'PC-INI', '04cc'], ['444555666', 'PC-KANTOR', pub], ['777888999', 'PC-GUDANG', '04bb']]
      .map(([id, name, p]) => ({ id, name, online: true, count: 0, ...(out ? { out: false } : {}), ...(p && pub !== null ? { pub: p } : {}) }));
    const OLD = /^Terakhir terlihat memakai FarGrip versi lama, atau belum terlihat sejak server diperbarui: PC-KANTOR\. PC dengan versi lama bisa tidak terjangkau lewat internet.*sudah diperbarui dulu\.$/;
    const HUB = /^Server FarGrip-mu masih versi lama, jadi versi FarGrip di PC lain tidak diketahui\./;
    for (const [what, devices, want] of [['satu PC versi lama', PCS('', true), OLD], ['semua sudah baru', PCS('04aa', true), null], ['hub versi lama', PCS(null, false), HUB]]) {
      const st = baseState();
      st.peers = [];
      st.devices = devices;
      st.routes = { '/api/local/account': (req, res, body, json) => json(body && body.action === 'forgot' ? resetReply(body) : st.acct) };
      const { page } = await ctx.open(st);
      const asked = [];
      page.on('dialog', (d) => { asked.push(d.message()); d.accept(); });
      const check = async (sel, name) => {
        const text = await page.textContent(sel + ' .old-pcs'), seen = await visible(page, sel + ' .old-pcs');
        expect(want ? seen && want.test(text) : !seen && !text, what + ', ' + name + ': ' + seen + ' ' + text);
      };
      await waitFor(page, async () => (await page.$$('#devList .dev-item')).length === 2);
      await page.click('#sideAcct'); await page.click('#acctPwBtn');
      await check('#acpwModal', 'ganti password');
      if (want) {
        const bad = await contrastIssues(page, '#acpwModal', 4.5);
        expect(!bad.length, 'kontras: ' + bad.join(' | '));
        if (process.env.BD_SHOT_DIR) await page.screenshot({ path: path.join(process.env.BD_SHOT_DIR, 'pc-versi-lama.png') });
      }
      await page.click('#acpwForgot');
      await page.click('#authGo'); await waitFor(page, () => visible(page, '#authCode'));
      expect(!(await visible(page, '#authModal .old-pcs')), what + ': memperingatkan sebelum password barunya diminta');
      await codeStep(page);
      await check('#authModal', 'lupa password');
      await page.click('#authModal [data-close]');
      await page.click('#mainMenuBtn'); await page.click('#mainMenu [data-go="set"]');
      await waitFor(page, () => page.evaluate(() => !document.querySelector('#setDelAcct').disabled));
      await page.evaluate(() => document.querySelector('#setDelAcct').click());
      await check('#acpwModal', 'hapus akun');
      await page.click('#acpwModal [data-close]');
      await page.click('.nav-item[data-view="all"]');
      for (const [name, warned] of [['PC-GUDANG', want === HUB], ['PC-KANTOR', !!want]]) { // pertanyaannya hanya tentang PC yang dihapus
        await page.click('#shell .dev-item:has-text("' + name + '")');
        await page.click('#devMenuBtn'); await page.click('#devMenu button:has-text("Detail perangkat")');
        asked.length = 0;
        await page.click('#ifRemove');
        await waitFor(page, () => visible(page, '#rmModal'));
        expect(asked.length === 1 && /versi lama/.test(asked[0]) === warned, what + ', hapus ' + name + ': ' + asked.join(' | '));
        if (name === 'PC-GUDANG') await check('#rmModal', 'sesudah hapus PC');
        await page.click('#rmModal [data-close]');
        await waitFor(page, async () => !!(await page.$('#shell .dev-item:has-text("PC-KANTOR")'))); // server tiruan tidak menghapus
      }
    }
  },

  // Semua PC versi lama disebut namanya, kecuali yang sudah keluar dari akun. "Lupa password" selagi belum masuk akun belum
  // tahu daftar PC-nya: peringatannya umum.
  async 'akun: peringatan versi lama menyebut semua nama, dan umum bila daftarnya tidak diketahui'(ctx) {
    const st = baseState();
    st.peers = [];
    st.devices = ['A', 'B', 'C', 'D', 'E'].map((n, i) => ({ id: '10000000' + i, name: 'PC-' + n, online: false, out: false }));
    st.devices.push({ id: '200000001', name: 'PC-GANTI', online: false, out: false, keyOld: true }, { id: '200000002', name: 'PC-KELUAR', online: false, out: true });
    st.routes = { '/api/local/account': (req, res, body, json) => json(body && body.action === 'forgot' ? resetReply(body) : st.acct) };
    const { page } = await ctx.open(st);
    await waitFor(page, async () => (await page.$$('#devList .dev-item')).length === 7);
    await page.click('#sideAcct'); await page.click('#acctPwBtn');
    const text = await page.textContent('#acpwModal .old-pcs');
    expect(/^Terakhir terlihat memakai FarGrip versi lama, atau belum terlihat sejak server diperbarui: PC-A, PC-B, PC-C, PC-D dan PC-E\./.test(text), 'nama: ' + text);
    st.acct = { loggedIn: false, email: '' };
    await reload(page);
    await page.click('#sideAcct');
    await page.click('#authForgot');
    await page.fill('#authEmail', 'gilang@contoh.id');
    await page.click('#authGo'); await waitFor(page, () => visible(page, '#authCode'));
    expect(!(await visible(page, '#authModal .old-pcs')), 'memperingatkan sebelum password barunya diminta');
    await codeStep(page);
    expect(await visible(page, '#authModal .old-pcs') && /^PC dengan versi lama bisa tidak terjangkau/.test(await page.textContent('#authModal .old-pcs')), 'lupa password tanpa akun: ' + await page.textContent('#authModal .old-pcs'));
  },

  // Mulai Sesi dengan alamat IP: sebelum PC itu menyebut ID-nya, kabar jendela sesi lain bukan untuk form ini. Dulu password
  // tersimpan PC lain itu dicoba ke alamat yang sedang ditunggu.
  async 'sambung: kabar sesi lain tidak masuk ke Mulai Sesi yang menunggu alamat IP'(ctx) {
    const st = baseState();
    st.storage = { 'bd.devices': JSON.stringify([{ id: '444555666', name: 'PC-KANTOR', last: 5, quick: [], own: 'gilang@contoh.id', pw: 'rahasia-kantor' }]) };
    let answer = null;
    const { page } = await ctx.open(st, (pg) => pg.route(/192\.168\.1\.77:8780\/api\/id/, (rt) => { answer = () => rt.fulfill({ json: { id: '777888999', name: 'PC-GUDANG' }, headers: { 'Access-Control-Allow-Origin': '*' } }); }));
    const opened = async () => (await posts(page)).filter((m) => m.cmd === 'openSession');
    const relay = (name, id, args) => page.evaluate(([n, i, a]) => window.shell.relay(n, i, a), [name, id, args]);
    const waiting = async (when) => expect((await page.textContent('#stStatus')) === 'Menyambungkan…' && await page.evaluate(() => document.querySelector('#stForm .go').disabled), when + ': ' + await page.textContent('#stStatus'));
    await page.click('.nav-item[data-view="start"]');
    await page.fill('#stTarget', '192.168.1.77');
    await page.click('#stForm .go');
    await waitFor(page, () => !!answer);
    const other = async (when) => {
      await relay('status', '444555666', ['PC itu tidak bisa disambungkan tanpa password.', true, 'need-password']);
      await relay('ended', '444555666', ['Sesi ditutup oleh PC itu', 'lain']);
      expect(!(await opened()).some((m) => m.password), when + ': password PC lain dipakai: ' + JSON.stringify(await opened()));
      await waiting(when);
    };
    await other('sebelum ID-nya diketahui');
    await answer();
    await waitFor(page, async () => (await opened()).length === 1);
    await other('sesudah ID-nya diketahui');
    await relay('status', '777888999', ['PC itu sedang tidak online', true, 'offline']);
    expect((await page.textContent('#stStatus')) === 'PC itu sedang tidak online' && !(await page.evaluate(() => document.querySelector('#stForm .go').disabled)), 'kabarnya sendiri: ' + await page.textContent('#stStatus'));
  },

  // Alamat IP yang tidak pernah menjawab (firewall membuang paketnya): ada pesannya dan formnya bisa dipakai lagi. Jawaban yang
  // datang sesudah orangnya menyambung ke PC lain tidak membuka jendela kedua.
  async 'sambung: alamat IP yang diam tidak ditunggu selamanya'(ctx) {
    const st = baseState();
    const held = [];
    const { page } = await ctx.open(st, async (pg) => { await pg.clock.install(); await pg.route(/192\.168\.1\.7[78]:8780\/api\/id/, (rt) => { held.push(rt); }); });
    const opened = async () => (await posts(page)).filter((m) => m.cmd === 'openSession').map((m) => m.id);
    const go = async (to) => { await page.fill('#stTarget', to); await page.click('#stForm .go'); };
    await page.click('.nav-item[data-view="start"]');
    await go('192.168.1.77');
    await waitFor(page, () => held.length === 1);
    for (let t = 0; t < 9; t++) await page.clock.runFor(1000);
    await waitFor(page, async () => /firewall/.test(await page.textContent('#stStatus')));
    expect(/tidak bisa dihubungi langsung/.test(await page.textContent('#stStatus')) && !(await page.evaluate(() => document.querySelector('#stForm .go').disabled)), 'sesudah 9 detik: ' + await page.textContent('#stStatus'));
    await go('192.168.1.78');
    await waitFor(page, () => held.length === 2);
    await page.evaluate(() => openSession({ id: '444555666', name: 'PC-KANTOR' }));
    await held[1].fulfill({ json: { id: '777888999', name: 'PC-GUDANG' }, headers: { 'Access-Control-Allow-Origin': '*' } });
    await page.waitForTimeout(200);
    expect((await opened()).join() === '444555666', 'jawaban yang terlambat membuka sesi lagi: ' + (await opened()).join());
  },

  // BUG-64: PC itu menolak kunci akun. Password-nya yang tersimpan dicoba sekali dulu, baru sesudah itu ditanyakan.
  async 'akun: kunci akun ditolak, password tersimpan dicoba sekali sebelum ditanyakan'(ctx) {
    const st = baseState();
    st.devices = [{ id: '444555666', name: 'PC-KANTOR', online: true, count: 0 }, { id: '777888999', name: 'PC-GUDANG', online: true, count: 0 }];
    st.storage = { 'bd.devices': JSON.stringify([{ id: '444555666', name: 'PC-KANTOR', last: 5, quick: [], own: 'gilang@contoh.id', pw: 'rahasia-kantor' }]) };
    const { page } = await ctx.open(st);
    const opened = async () => (await posts(page)).filter((m) => m.cmd === 'openSession').map((m) => [m.id, m.password, m.acct, JSON.stringify(m.opts || {})].join('|'));
    const refuse = (id, code) => page.evaluate(([i, c]) => window.shell.relay('status', i, [REASONS[c], true, c]), [id, code]);
    await waitFor(page, () => inAcct(page, '444555666') && inAcct(page, '777888999'));
    await page.click('.nav-item[data-view="all"]');
    await page.click('#devList .dev-item:has-text("PC-KANTOR")');
    await page.click('#devActions [data-act="terminal"]');
    await refuse('444555666', 'acct-bad');
    await waitFor(page, async () => (await opened()).length === 2);
    expect((await opened()).join() === '444555666||true|{"term":true},444555666|rahasia-kantor|false|{"term":true}', 'sesudah kunci akun ditolak: ' + (await opened()).join());
    expect(!(await visible(page, '#pwModal')), 'password yang sudah tersimpan ditanyakan');
    // yang tersimpan ternyata salah: ditanyakan, tidak dicoba lagi
    await refuse('444555666', 'bad-password');
    await waitFor(page, () => visible(page, '#pwModal'));
    expect(await visible(page, '#pwModal') && /Password salah/.test(await page.textContent('#pwErr')) && (await opened()).length === 2, 'sesudah password tersimpan ditolak: ' + (await opened()).join());
    await page.click('#pwForm [data-close]');
    // tanpa password tersimpan: langsung ditanyakan, juga bila PC itu mematikan akses akun
    await page.click('#devList .dev-item:has-text("PC-GUDANG")');
    await page.click('#preview');
    await refuse('777888999', 'acct-disabled');
    await waitFor(page, () => visible(page, '#pwModal'));
    expect((await opened()).length === 3 && /tidak mengizinkan akses dari akun/.test(await page.textContent('#pwErr')) && /PC-GUDANG/.test(await page.textContent('#pwTitle')), 'tanpa simpanan: ' + (await opened()).join());
  },

  // Sama lewat Mulai Sesi dengan kolom password kosong, dengan ID maupun alamat IP.
  async 'akun: kunci akun ditolak dari Mulai Sesi, password tersimpan dicoba sekali'(ctx) {
    for (const [target, base] of [['444555666', undefined], ['ADDR', 'ws://']]) {
      const st = baseState();
      st.devices = [{ id: '444555666', name: 'PC-KANTOR', online: true, count: 0 }];
      st.storage = { 'bd.devices': JSON.stringify([{ id: '444555666', name: 'PC-KANTOR', last: 5, quick: [], own: 'gilang@contoh.id', pw: 'rahasia-kantor' }]) };
      st.routes = { '/api/id': (req, res, body, json) => json({ id: '444555666', name: 'PC-KANTOR' }) };
      const { page } = await ctx.open(st, (pg) => pg.route(/192\.168\.1\.9:8780\/api\/id/, (r) => r.fulfill({ json: { id: '444555666', name: 'PC-KANTOR' }, headers: { 'Access-Control-Allow-Origin': '*' } })));
      const opened = async () => (await posts(page)).filter((m) => m.cmd === 'openSession');
      await waitFor(page, () => inAcct(page, '444555666'));
      await page.click('.nav-item[data-view="start"]');
      await page.fill('#stTarget', target === 'ADDR' ? '192.168.1.9' : target);
      await page.click('#stForm .go');
      await waitFor(page, async () => (await opened()).length === 1);
      await page.evaluate(() => window.shell.relay('status', '444555666', [REASONS['acct-bad'], true, 'acct-bad']));
      await waitFor(page, async () => (await opened()).length === 2);
      const o = await opened(), want = base && 'ws://192.168.1.9:8780';
      expect(o.length === 2 && o[0].acct === true && o[0].password === '' && o[1].acct === false && o[1].password === 'rahasia-kantor' && o[0].base === want && o[1].base === want, target + ': ' + JSON.stringify(o));
      expect(!(await visible(page, '#pwModal')), 'password yang sudah tersimpan ditanyakan');
    }
  },

  // Perintah daya: kunci akun ditolak, password tersimpan dikirim sekali, dan yang salah tidak diulang.
  async 'daya: kunci akun ditolak, password tersimpan dicoba sekali'(ctx) {
    const st = baseState();
    st.devices = [{ id: '444555666', name: 'PC-KANTOR', online: true, count: 0 }];
    st.storage = { 'bd.devices': JSON.stringify([{ id: '444555666', name: 'PC-KANTOR', last: 5, quick: [], own: 'gilang@contoh.id', pw: 'rahasia-kantor' }]) };
    st.routes = { '/api/local/account': (req, res, body, json) => json(body && body.action === 'pakew' ? { w: '11'.repeat(32) } : st.acct) };
    const { page } = await ctx.open(st, (pg) => pg.addInitScript(() => {
      window.__sent = [];
      window.WebSocket = class {
        constructor() { this.readyState = 0; setTimeout(() => { this.readyState = 1; this.onopen(); }, 5); }
        send(d) {
          const m = JSON.parse(d);
          if (m.t !== 'connect') return;
          window.__sent.push(m.mode + ':' + m.action);
          setTimeout(() => this.onmessage({ data: JSON.stringify({ t: 'reject', reason: m.mode === 'acct' ? 'acct-disabled' : window.__say || 'rate-limit' }) }), 5);
        }
        close() { this.readyState = 3; }
      };
    }));
    const sent = () => page.evaluate(() => window.__sent.splice(0).join());
    await waitFor(page, () => inAcct(page, '444555666'));
    await page.click('.nav-item[data-view="all"]');
    await page.click('#devActions [data-act="more"]');
    await page.click('#toolsModal [data-pw="restart"]');
    await page.click('#cfGo');
    await waitFor(page, async () => /Terlalu banyak|percobaan/.test(await page.textContent('#toast')));
    const got = await sent();
    expect(got === 'acct:restart,pw:restart' && !(await visible(page, '#pwModal')), 'yang dikirim: ' + got);
    // "Putuskan semua sesi" juga
    await page.evaluate(() => { document.querySelector('#toast').textContent = ''; document.querySelector('#devKick').click(); });
    await waitFor(page, async () => /Terlalu banyak|percobaan/.test(await page.textContent('#toast')));
    const kick = await sent();
    expect(kick === 'acct:kick,pw:kick', 'putuskan semua sesi: ' + kick);
    // "Tetap kunci" yang ditolak karena password: dialognya tetap tentang mengunci
    await page.evaluate(() => { window.__say = 'no-lockscreen'; document.querySelector('#toolsModal [data-pw="lock"]').click(); });
    await page.click('#cfGo');
    await waitFor(page, async () => (await page.textContent('#cfTitle')) === 'Tetap kunci PC-KANTOR?' && await visible(page, '#cfModal'));
    await page.evaluate(() => { window.__say = 'need-password'; });
    await page.click('#cfGo');
    await waitFor(page, () => visible(page, '#pwModal'));
    const lock = [await page.textContent('#pwTitle'), await page.textContent('#pwForm .primary'), await page.textContent('#pwSub')];
    expect(lock[0] === 'Kunci layar PC-KANTOR' && lock[1] === 'Tetap kunci' && /^Layar PC itu dikunci/.test(lock[2]), 'dialog sesudah "Tetap kunci": ' + lock.join(' | '));
    await page.fill('#pwInput', 'x');
    await sent();
    await page.click('#pwForm .primary');
    await waitFor(page, () => page.evaluate(() => window.__sent.length > 0));
    const again = await sent();
    expect(again === 'pw:lock-anyway', 'yang dikirim sesudahnya: ' + again);
  },

  // BUG-11: password kosong = minta izin di PC itu (mode "ask"). PC yang meminta password: password-nya baru ditanyakan.
  async 'sambung: password boleh kosong, ditanyakan hanya bila PC itu memintanya'(ctx) {
    const st = baseState();
    st.acct.hasKey = false; // tanpa kunci akun = dialog password
    const { page } = await ctx.open(st);
    const opened = async () => (await posts(page)).filter((m) => m.cmd === 'openSession').map((m) => [m.id, m.password, m.acct].join('|'));
    const need = (id) => page.evaluate((i) => window.shell.relay('status', i, [REASONS['need-password'], true, 'need-password']), id);
    const WHY = 'PC itu tidak bisa disambungkan tanpa password. Isi password yang tampil di PC itu.';
    // Mulai Sesi
    await page.click('.nav-item[data-view="start"]');
    await page.fill('#stTarget', '987654321');
    await page.click('#stForm .go');
    await waitFor(page, async () => (await opened()).length === 1);
    expect((await opened()).join() === '987654321||false', 'Mulai Sesi: ' + (await opened()).join());
    await need('987654321');
    expect((await page.textContent('#stStatus')) === WHY && (await page.evaluate(() => document.activeElement.id)) === 'stPass' && !(await visible(page, '#pwModal')), 'sesudah ditolak: ' + await page.textContent('#stStatus'));
    // dialog password
    await page.click('.nav-item[data-view="all"]');
    await page.click('#preview');
    await waitFor(page, () => visible(page, '#pwModal'));
    expect(/Password boleh kosong kalau PC itu cukup minta izin/.test(await page.textContent('#pwSub')), 'petunjuk: ' + await page.textContent('#pwSub'));
    await page.click('#pwForm .primary');
    await waitFor(page, async () => (await opened()).length === 2);
    expect((await opened())[1] === '444555666||false', 'dialog: ' + (await opened()).join());
    await need('444555666');
    await waitFor(page, () => visible(page, '#pwModal'));
    expect((await page.textContent('#pwErr')) === WHY && !/boleh kosong/.test(await page.textContent('#pwSub')), 'dialog sesudah ditolak: ' + await page.textContent('#pwErr') + ' / ' + await page.textContent('#pwSub'));
    await page.click('#pwForm [data-close]');
    // tersambung tanpa password: tidak ada password yang diingat
    await page.click('#preview'); await waitFor(page, () => visible(page, '#pwModal')); await page.click('#pwForm .primary');
    await waitFor(page, async () => (await opened()).length === 3);
    await page.evaluate(() => window.shell.relay('connected', '444555666', ['444555666', 'PC-KANTOR']));
    const d = (await stored(page)).find((x) => x.id === '444555666');
    expect(d && !('pw' in d) && !d.pwEnc, 'password kosong tersimpan: ' + JSON.stringify(d));
    // perintah daya dan Terminal tetap wajib password
    for (const open of ['#toolsModal [data-pw="restart"]', '#toolsModal [data-pw="terminal"]']) {
      await page.evaluate((s) => document.querySelector(s).click(), open);
      await waitFor(page, () => visible(page, '#pwModal'));
      await page.click('#pwForm .primary');
      expect(await visible(page, '#pwModal') && (await opened()).length === 3 && !/boleh kosong/.test(await page.textContent('#pwSub')), open + ' diterima tanpa password');
      await page.click('#pwForm [data-close]');
    }
  },

  // Jendela sesi dan halaman browser: mode "ask" sampai ke PC itu. Host sebelum verifikasi v2 menjawab 'bad-password';
  // password apa pun tidak berlaku di sana, jadi tidak ditanyakan.
  async 'sambung: tanpa password dikirim sebagai mode minta izin'(ctx) {
    for (const [reason, want] of [['need-password', 'need-password'], ['bad-password', 'old-host']]) {
      const { page } = await openSession(ctx, baseState(), { host: { reply: false } });
      await waitFor(page, () => page.evaluate(() => window.__ws.length && window.__ws[0].sent.length > 0));
      const m = await page.evaluate(() => window.__ws[0].sent[0]);
      expect(m.mode === 'ask' && !m.pake && !m.action, 'permintaan: ' + JSON.stringify(m));
      await page.evaluate((r) => window.__ws[0].push({ t: 'reject', reason: r }), reason);
      await waitFor(page, async () => (await relays(page)).some((x) => x.name === 'status' && x.args[1]));
      const s = (await relays(page)).find((x) => x.name === 'status' && x.args[1]);
      expect(s && s.args[2] === want, reason + ': ' + JSON.stringify(s));
    }
    const st = baseState();
    st.browser = true; // tanpa token: tidak ada permintaan API lokal, juga sesudah gagal (diperiksa runner)
    const { page } = await openSession(phone(ctx), st, { host: { reply: false } });
    await page.fill('#fid', '444555666');
    await page.click('#go');
    await waitFor(page, () => page.evaluate(() => window.__ws.length && window.__ws[0].sent.length > 0));
    expect((await page.evaluate(() => window.__ws[0].sent[0].mode)) === 'ask', 'halaman browser tidak meminta izin');
    await page.evaluate(() => window.__ws[0].push({ t: 'pending' }));
    await waitFor(page, async () => /Menunggu persetujuan/.test(await page.textContent('#status')));
    await page.evaluate(() => window.__ws[0].push({ t: 'reject', reason: 'need-password' }));
    await waitFor(page, async () => /tanpa password/.test(await page.textContent('#status')));
    expect((await page.evaluate(() => document.activeElement.id)) === 'fpw' && !(await page.evaluate(() => document.querySelector('#go').disabled)), 'kolom password tidak siap diisi');
  },

  // BUG-38: baris Hub publik menampilkan hub yang sungguh dipakai (sama dengan dialog Tentang), dan dialognya mengatakan apa
  // yang terjadi bila dikosongkan.
  async 'pengaturan: Hub publik menampilkan hub yang sungguh dipakai'(ctx) {
    const ON = { loggedIn: true, email: 'gilang@contoh.id', hasKey: true }, OFF = { loggedIn: false, email: '' };
    for (const [what, typed, used, acct, stay, row, tip, def] of [
      ['diketik, sama dengan hub bawaan', 'https://bawaan.contoh.id', 'https://bawaan.contoh.id', ON, false, /^https:\/\/bawaan\.contoh\.id$/, /sama dengan hub bawaan FarGrip, jadi mengosongkannya tidak memutus PC ini\.$/, true],
      ['diketik', 'https://hub.contoh.id', 'https://hub.contoh.id', ON, false, /^https:\/\/hub\.contoh\.id$/, /PERHATIAN: kalau dikosongkan, PC ini keluar dari akun dan hanya bisa diremote dari jaringan yang sama\.$/],
      ['diketik, tanpa akun', 'https://hub.contoh.id', 'https://hub.contoh.id', OFF, false, /^https:\/\/hub\.contoh\.id$/, /Kosongkan kalau cukup satu jaringan\.$/],
      ['bawaan, masuk akun', '', 'https://bawaan.contoh.id', ON, false, /^Hub bawaan FarGrip, lewat akun kamu\.$/, /Selama kosong, PC ini memakai hub bawaan FarGrip.*keluar dari akun\.$/],
      ['bawaan, tanpa akun', '', 'https://bawaan.contoh.id', OFF, true, /^Hub bawaan FarGrip, tanpa akun\.$/, /sampai kamu memilih "Lepas dari hub"\.$/],
      ['tanpa hub', '', '', OFF, false, /^Tidak dipakai\./, /Kosongkan kalau cukup satu jaringan\.$/],
    ]) {
      const st = baseState();
      st.settings.hub = typed; st.local.hub = used; st.local.hubNoAcct = stay; st.local.hubDef = !!def; st.acct = acct;
      const { page } = await ctx.open(st);
      await page.click('#mainMenuBtn'); await page.click('#mainMenu [data-go="set"]');
      await page.click('#vSet [data-tab="net"]');
      await waitFor(page, async () => row.test(await page.textContent('#setHubVal')));
      expect(row.test(await page.textContent('#setHubVal')), what + ': ' + await page.textContent('#setHubVal'));
      await page.click('#setHubEdit');
      expect(tip.test(await page.textContent('#netText')), what + ', dialog: ' + await page.textContent('#netText'));
      for (const [value, say] of [['', 'Disimpan. Alamat hub dikosongkan.'], ['https://lain.contoh.id', 'Disimpan. PC ini langsung tersambung ke hub itu.']]) {
        if (!(await visible(page, '#netModal'))) await page.click('#setHubEdit');
        await page.fill('#netInput', value);
        await page.click('#netForm .primary');
        await waitFor(page, async () => (await page.textContent('#toast')) === say);
        expect((await page.textContent('#toast')) === say, what + ', disimpan "' + value + '": ' + await page.textContent('#toast'));
      }
    }
  },

  // idChangedAt di /api/local: ID diganti karena berkas pengaturannya rusak. Yang sudah ditutup tidak tampil lagi sampai
  // ID-nya berganti sekali lagi; aplikasi yang tidak mengirimnya tidak menampilkan apa pun.
  async 'dasbor: pemberitahuan ID PC ini berganti'(ctx) {
    const st = baseState();
    const { page } = await ctx.open(st);
    const local = async (t) => { st.local.idChangedAt = t; await page.evaluate(() => loadLocal()); await page.waitForTimeout(1200); };
    expect(!(await visible(page, '#idBanner')), 'tampil tanpa idChangedAt');
    await local(1766480000);
    expect(await visible(page, '#idBanner') && /ID PC ini berganti karena berkas pengaturannya rusak/.test(await page.textContent('#idBanner')), 'tidak tampil');
    const bad = await contrastIssues(page, '#idBanner', 4.5);
    expect(!bad.length, 'kontras: ' + bad.join(' | '));
    await page.click('#idBannerClose');
    expect(!(await visible(page, '#idBanner')), 'tidak tertutup');
    await reload(page);
    await page.waitForTimeout(300);
    expect(!(await visible(page, '#idBanner')), 'tampil lagi sesudah ditutup');
    await local(1766490000);
    expect(await visible(page, '#idBanner'), 'ID yang berganti lagi tidak diberitahukan');
  },

  // unsaved di /api/local: perubahan yang belum bisa ditulis ke config.json. Hilang sendiri begitu tersimpan.
  async 'dasbor: pemberitahuan perubahan belum tersimpan'(ctx) {
    const st = baseState();
    const { page } = await ctx.open(st);
    const local = async (on) => { st.local.unsaved = on; await page.evaluate(() => loadLocal()); await page.waitForTimeout(1200); };
    expect(!(await visible(page, '#saveBanner')), 'tampil tanpa unsaved');
    await local(true);
    expect(await visible(page, '#saveBanner') && /belum tersimpan.*%APPDATA%\\FarGrip/.test(await page.textContent('#saveBanner')), 'tidak tampil');
    const bad = await contrastIssues(page, '#saveBanner', 4.5);
    expect(!bad.length, 'kontras: ' + bad.join(' | '));
    await local(undefined);
    expect(!(await visible(page, '#saveBanner')), 'masih tampil sesudah tersimpan');
  },

  // Metode verifikasi dengan "minta izin": pesannya mengatakan bahwa perangkat di akun yang sama tidak ditanya, hanya bila benar.
  async 'pengaturan: minta izin tidak berlaku untuk perangkat akun'(ctx) {
    for (const [what, set, want] of [['masuk akun', () => {}, true], ['akses akun dimatikan', (st) => { st.settings.allowAcct = false; }, false],
      ['tanpa akun', (st) => { st.acct = { loggedIn: false }; }, false]]) {
      const st = baseState();
      set(st);
      const { page } = await ctx.open(st);
      await page.click('#mainMenuBtn');
      await page.click('#mainMenu [data-go="set"]');
      await page.click('#vSet [data-tab="aman"]');
      for (const [v, say] of [['pw+ask', 'Setelah password benar'], ['ask', 'tidak butuh password']]) {
        await page.selectOption('#setVerify', v);
        await waitFor(page, async () => (await page.textContent('#toast')).includes(say));
        const got = await page.textContent('#toast');
        expect(got.includes(say) && got.includes('Perangkat di akunmu tetap masuk tanpa ditanya') === want, what + ', ' + v + ': ' + got);
      }
    }
  },

  // Catatan di bawah "Bisukan PC remote" tetap di dalam submenunya, dan kartu dialog privasi utuh di HP (dua bahasa).
  async 'sesi: isi jendela Keamanan tidak terpotong'(ctx) {
    for (const lang of ['id', 'en']) for (const hp of ['', 'hp', 'hp-datar']) {
      const st = baseState();
      st.storage = { 'bd.lang': lang };
      const what = lang + ', ' + (hp || 'aplikasi') + ': ';
      const { page } = await openSession(hp ? phone(ctx) : ctx, st);
      if (hp) await page.evaluate(() => { connect('444555666', '', 'wss://hub.contoh.id'); });
      await waitFor(page, () => sessionUp(page), 8000);
      await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), hostInfo('ok'));
      if (hp === 'hp-datar') await page.setViewportSize({ width: 844, height: 390 });
      await page.evaluate(() => document.querySelector('#bSec').click());
      await waitFor(page, () => visible(page, '#secModal'));
      // di HP yang digulir naik turun hanya jendelanya; kartunya digeser ke samping
      const inner = await page.$eval('#privGrid', (g) => g.scrollHeight - g.clientHeight);
      expect(!hp || inner <= 0, what + 'daftar kartunya bergulir sendiri di dalam jendela: ' + inner);
      const cut = await page.evaluate(() => {
        const cards = [...document.querySelectorAll('#privGrid .priv-card')], out = [];
        const last = cards[cards.length - 1];
        last.scrollIntoView({ block: 'nearest', inline: 'nearest' });
        for (const c of cards) {
          const box = c.getBoundingClientRect(), rg = document.createRange();
          rg.selectNodeContents(c.querySelector('.nm'));
          const t = rg.getBoundingClientRect();
          if (t.height && (t.top < box.top - 1 || t.bottom > box.bottom + 1 || t.right > box.right + 1)) out.push(c.dataset.id || 'terakhir');
        }
        const l = last.getBoundingClientRect(), b = document.querySelector('#secModal .modal-body').getBoundingClientRect();
        if (l.bottom > b.bottom + 1 || l.right > b.right + 1) out.push('kartu terakhir di luar jendela');
        // pilihan di kolom sebelahnya: teks, sakelar, dan kotak pilihnya di dalam jendela, dan bisa digulir sampai yang terakhir
        const body = document.querySelector('#secModal .modal-body');
        if (body.scrollWidth > body.clientWidth) out.push('jendelanya melebar ' + (body.scrollWidth - body.clientWidth));
        for (const e of document.querySelectorAll('#secModal :is(.sec-row, .sec-pick, .sec-foot, .sec-note)')) {
          if (!e.checkVisibility()) continue; // keterangan yang kosong
          e.scrollIntoView({ block: 'nearest' });
          const r = e.getBoundingClientRect(), v = body.getBoundingClientRect();
          if (e.scrollWidth > e.clientWidth + 1 || r.left < v.left || r.right > v.right || (r.height && r.bottom > v.bottom + 1)) out.push(e.textContent.trim().slice(0, 40));
        }
        return out;
      });
      expect(!cut.length, what + 'terpotong di jendela Keamanan: ' + cut.join(', '));
      if (process.env.BD_SHOT_DIR) await page.screenshot({ path: path.join(process.env.BD_SHOT_DIR, 'privasi-' + lang + (hp && '-' + hp) + '.png') });
      // Sesuaikan: semua isiannya terjangkau, dan pratinjaunya tetap terlihat sebagian besar selagi yang terakhir dipakai
      for (const card of ['new', 'terminal']) {
        await page.evaluate((id) => (id === 'new' ? document.querySelector('#privGrid [data-id="new"]').click() : ovOpen(privOf(id))), card);
        if (card === 'new') await page.setInputFiles('#ovFile', { name: 'a.png', mimeType: 'image/png', buffer: await pngOf(ctx.browser, 64, 36, '#c81e1e') });
        if (card === 'new') await waitFor(page, () => visible(page, '#ovFitRow'));
        const bad = await page.evaluate(() => {
          const body = document.querySelector('#ovEdit'), out = [];
          if (body.scrollWidth > body.clientWidth) out.push('melebar ' + (body.scrollWidth - body.clientWidth));
          for (const e of body.querySelectorAll('button, input, textarea, select, label')) {
            if (!e.checkVisibility()) continue;
            e.scrollIntoView({ block: 'nearest' });
            const r = e.getBoundingClientRect(), v = body.getBoundingClientRect(), look = document.querySelector('#ovView').getBoundingClientRect();
            if ((e.tagName === 'BUTTON' && e.scrollWidth > e.clientWidth + 1) || r.left < v.left || r.right > v.right || r.bottom > v.bottom + 1) out.push(e.textContent.trim().slice(0, 30) || e.id);
            if (Math.min(look.bottom, v.bottom) - Math.max(look.top, v.top) < look.height * 0.9) out.push('pratinjaunya tergulir di ' + (e.id || e.textContent.trim().slice(0, 30)));
          }
          return out;
        });
        expect(!bad.length, what + 'editor ' + card + ': ' + bad.join(', '));
        if (process.env.BD_SHOT_DIR) await page.screenshot({ path: path.join(process.env.BD_SHOT_DIR, 'sesuaikan-' + card + '-' + lang + (hp && '-' + hp) + '.png') });
        await page.evaluate(() => document.querySelector('#ovBack').click());
      }
    }
  },

  // KAM-03, temuan X-bd288743b9: perangkat yang sudah dikeluarkan masih memegang kunci akun, jadi yang menjawab harus
  // membuktikan kunci identitas PC yang dituju. Kriptonya diuji di pake.test.js dan pakeid_test.go; di sini alurnya.
  async 'sambung: mode akun hanya ke PC yang dituju'(ctx) {
    const LAN = 'ws://192.168.1.9:8780/ws/client', HUB = 'wss://hub.contoh.id/ws/client';
    for (const c of [
      { name: 'PC yang dituju, langsung', pub: 'S', idp: 'bukti S', url: LAN, ok: true },
      { name: 'perangkat lain memakai ID-nya', pub: 'S', idp: 'bukti lain', url: LAN, why: /yang menjawab bukan PC itu/ },
      // tanpa bukti padahal PC itu punya: password baru ditawarkan setelah hub juga tidak bisa memastikannya
      { name: 'jawaban tanpa bukti, PC aslinya di hub', pub: 'S', url: LAN, retry: { t: 'pake', pake: 'pB', conf: 'cB', idp: 'bukti S' }, ok: true },
      { name: 'jawaban tanpa bukti, juga di hub', pub: 'S', url: LAN, retry: { t: 'pake', pake: 'pB', conf: 'cB' }, why: /Belum bisa dipastikan.*Pakai password-nya/ },
      { name: 'jawaban tanpa bukti, tidak ada di hub', pub: 'S', url: LAN, retry: { t: 'error', reason: 'offline' }, why: /Belum bisa dipastikan.*Pakai password-nya/ },
      { name: 'jawaban tanpa bukti, tanpa hub', pub: 'S', url: LAN, noHub: true, why: /Belum bisa dipastikan.*Pakai password-nya/ },
      { name: 'host versi lama', url: HUB, ok: true },
      { name: 'ID-nya terdaftar di hub lokal PC ini', url: HUB, here: true, ok: true },
      { name: 'host versi lama, tidak ada di hub', url: HUB, error: 'offline', why: /Belum bisa dipastikan.*Pakai password-nya/ },
      { name: 'host versi lama, tanpa hub', noHub: true, why: /Belum bisa dipastikan.*Pakai password-nya/ },
      { name: 'PC mati', offline: true, url: HUB, error: 'offline', why: /sedang tidak online/ },
    ]) {
      const st = baseState();
      if (c.noHub) st.local.hub = '';
      if (c.offline) st.peers = [];
      st.storage = { 'bd.acctDevs': JSON.stringify({ email: 'gilang@contoh.id', devices: [{ id: '444555666', name: 'PC-KANTOR', last: 0, pub: c.pub }] }) };
      st.routes = { '/api/local/account': (req, res, body, json) => json(req.method === 'POST' ? { w: '01' } : st.acct) };
      if (c.here) st.routes['/api/peers'] = (req, res, body, json) => json([{ id: '444555666', name: 'PC-KANTOR', addr: req.headers.host, via: 'LAN', ago: 100 }]);
      const before = ctx.open;
      const { page } = await openSession({ ...ctx, open: (s, f, q) => before(s, async (pg) => {
        await f(pg);
        await pg.addInitScript(() => { // PAKE tiruan yang selalu lolos: yang menjawab memang memegang kunci akun
          let real;
          Object.defineProperty(window, 'BDPake', { get: () => real, set: (v) => { real = v; v.sdpMacOK = () => true;
            v.client = () => ({ pake: 'pA', finish: () => ({ conf: 'cA', key: new Uint8Array(16), proved: (pub, idp) => idp === 'bukti ' + pub }) }); } });
        });
      }, q) }, st, { ticket: { id: '444555666', password: '', acct: true }, host: { reply: false } });
      if (c.url) {
        await waitFor(page, () => page.evaluate(() => !!window.__ws[0] && window.__ws[0].sent.length > 0));
        const url = await page.evaluate(() => window.__ws[0] && window.__ws[0].url);
        expect(url === c.url, c.name + ': disambung lewat ' + url);
        await page.evaluate((m) => window.__ws[0].push(m), c.error ? { t: 'error', reason: c.error } : { t: 'pake', pake: 'pB', conf: 'cB', idp: c.idp });
      }
      const last = c.retry ? 1 : 0; // sambungan yang menentukan hasilnya
      if (c.retry) {
        await waitFor(page, () => page.evaluate(() => !!window.__ws[1] && window.__ws[1].sent.length > 0));
        const urls = await page.evaluate(() => window.__ws.map((w) => w.url));
        expect(urls.join() === [LAN, HUB].join(), c.name + ': disambung lewat ' + urls);
        expect(!(await relays(page)).some((x) => x.name === 'status' && x.args[1]), c.name + ': password ditawarkan sebelum bertanya ke hub');
        await page.evaluate((m) => window.__ws[1].push(m), c.retry);
      }
      const sent = () => page.evaluate((i) => (window.__ws[i] ? window.__ws[i].sent.map((m) => m.t) : []), last);
      if (c.ok) {
        await waitFor(page, async () => (await sent()).includes('pake-ok'));
        expect((await sent()).includes('pake-ok'), c.name + ': bukti tidak diterima');
        continue;
      }
      const why = async () => (await relays(page)).find((x) => x.name === 'status' && x.args[1]);
      await waitFor(page, async () => !!(await why()));
      expect(c.why.test(((await why()) || { args: [''] }).args[0]) && !(await sent()).includes('pake-ok'), c.name + ': ' + JSON.stringify(await why()) + ', terkirim ' + (await sent()));
      expect((await page.evaluate(() => window.__ws.length)) === (c.url ? last + 1 : 0), c.name + ': jumlah sambungan');
    }
  },

  // Aksi daya memakai pemeriksaan yang sama; PC yang belum bisa dipastikan ditawari password-nya.
  async 'daya: mode akun hanya ke PC yang dituju'(ctx) {
    for (const c of [
      { name: 'perangkat lain', pub: 'S', idp: 'bukti lain', host: '192.168.1.9', other: true },
      { name: 'tanpa bukti di LAN, PC aslinya di hub', pub: 'S', idp: 'bukti S', lanIdp: '', host: '192.168.1.9,hub.contoh.id', toast: /Layar PC-KANTOR dikunci/ },
      { name: 'PC yang dituju', pub: 'S', idp: 'bukti S', host: '192.168.1.9', toast: /Layar PC-KANTOR dikunci/ },
      { name: 'port PC di LAN terblokir', pub: 'S', idp: 'bukti S', blocked: true, host: '192.168.1.9,hub.contoh.id', toast: /Layar PC-KANTOR dikunci/ },
      { name: 'host versi lama, tidak ada di hub', host: 'hub.contoh.id', ask: true },
    ]) {
      const st = baseState();
      st.devices = [{ id: '444555666', name: 'PC-KANTOR', online: false, pub: c.pub }];
      st.storage = { 'bd.sel': '444555666' };
      st.routes = { '/api/local/account': (req, res, body, json) => json(req.method === 'POST' ? { w: '01' } : st.acct) };
      const { page } = await ctx.open(st, async (pg) => {
        await pg.addInitScript(({ idp, lanIdp, blocked }) => {
          window.__urls = [];
          window.WebSocket = class {
            constructor(url) { this.lan = /192/.test(url); window.__urls.push(new URL(url).hostname); setTimeout(() => { const f = blocked && this.lan ? this.onclose : this.onopen; if (f) f(); }, 5); }
            send(d) {
              const m = JSON.parse(d), re = (x) => setTimeout(() => this.onmessage && this.onmessage({ data: JSON.stringify(x) }), 5);
              if (m.t === 'connect') re(idp ? { t: 'pake', pake: 'pB', conf: 'cB', idp: this.lan && lanIdp !== undefined ? lanIdp : idp } : { t: 'error', reason: 'offline' });
              if (m.t === 'pake-ok') re({ t: 'done' });
            }
            close() { /* */ }
          };
        }, { idp: c.idp, lanIdp: c.lanIdp, blocked: !!c.blocked });
      });
      await page.evaluate(() => { BDPake.client = () => ({ pake: 'pA', finish: () => ({ conf: 'cA', key: new Uint8Array(16), proved: (pub, idp) => idp === 'bukti ' + pub }) }); });
      await waitFor(page, () => page.evaluate(() => /444555666/.test(localStorage.getItem('bd.acctDevs') || '')));
      await page.click('#devActions [data-act="more"]');
      await page.click('#toolsModal [data-pw="lock"]');
      await page.click('#cfGo');
      if (c.ask) {
        await waitFor(page, () => visible(page, '#pwModal'));
        expect(await visible(page, '#pwModal') && /Belum bisa dipastikan/.test(await page.textContent('#pwErr')), c.name + ': password tidak diminta');
      } else if (c.other) { // terlalu penting dan panjang untuk toast
        await waitFor(page, () => visible(page, '#imModal'));
        const text = await page.textContent('#imModal');
        expect(await visible(page, '#imModal') && /Yang menjawab bukan PC-KANTOR/.test(text) && /ganti password akun sekarang/.test(text), c.name + ': ' + text);
        for (const dark of [false, true]) {
          await page.evaluate((d) => { document.documentElement.dataset.theme = d ? 'dark' : 'light'; }, dark);
          const bad = await contrastIssues(page, '#imModal', 4.5);
          expect(!bad.length, 'kontras: ' + bad.join(' | '));
        }
        await page.click('#imModal [data-close]');
        for (const name of ['status', 'ended']) { // kabar yang sama dari jendela sesi
          await page.evaluate((n) => window.shell.relay(n, '444555666', [REASONS['acct-other'], true]), name);
          expect(await visible(page, '#imModal'), name + ': dialog tidak muncul');
          if (name === 'status') await page.click('#imModal [data-close]');
        }
        await page.click('#imGo');
        expect(!(await visible(page, '#imModal')) && await visible(page, '#acpwModal'), '"Ganti password sekarang" tidak membuka dialog ganti password');
      } else {
        await waitFor(page, async () => c.toast.test(await page.textContent('#toast')));
        expect(c.toast.test(await page.textContent('#toast')), c.name + ': ' + (await page.textContent('#toast')));
      }
      expect((await page.evaluate(() => window.__urls)).join() === c.host, c.name + ': disambung lewat ' + (await page.evaluate(() => window.__urls)));
    }
  },

  // No. 1: PC milik akun yang sama tetap bisa disambung tanpa password saat server (hub) tidak terjangkau,
  // asal terlihat di LAN / Tailscale. Daftar mesin akun diingat dari kunjungan sebelumnya.
  async 'akun: PC akun di LAN tetap tanpa password saat hub mati'(ctx) {
    const st = baseState();
    st.storage = { 'bd.acctDevs': JSON.stringify({ email: 'gilang@contoh.id', devices: [{ id: '444555666', name: 'PC-KANTOR', last: 0, pub: 'S' }] }) };
    st.routes = { '/api/local/account/devices': (req, res, body, json) => json({ error: 'Server FarGrip tidak bisa dihubungi' }, 502) };
    const { page } = await ctx.open(st);
    await waitFor(page, () => inAcct(page, '444555666'));
    await page.click('#preview');
    await page.waitForTimeout(200);
    expect(!(await visible(page, '#pwModal')), 'masih ditanya password padahal PC itu milik akun yang sama');
    const open = (await posts(page)).filter((m) => m && m.cmd === 'openSession');
    expect(open.length === 1 && open[0].id === '444555666' && open[0].acct === true && !open[0].password, 'sambungan akun tidak dibuka: ' + JSON.stringify(open));
    // PC itu ternyata tanpa kunci akun: password-nya diminta. Pesannya menunjuk menu yang memberinya kunci, bukan masuk
    // ulang: di akun lama, password yang benar pun ditolak sesudah keluar
    await page.evaluate(() => window.shell.relay('status', '444555666', [REASONS['acct-none'], true]));
    const why = await page.textContent('#pwErr');
    expect(await visible(page, '#pwModal') && /menu akun › Buat password akun baru\).*Pakai password-nya/.test(why) && !/masuk ulang/i.test(why), 'PC itu tanpa kunci akun: ' + why);
  },

  async 'akun: masuk sebelum pembaruan (tanpa kunci) memakai password'(ctx) {
    const st = baseState();
    st.acct = { loggedIn: true, email: 'gilang@contoh.id', hasKey: false };
    st.devices = [{ id: '444555666', name: 'PC-KANTOR', online: true, count: 0 }];
    const { page } = await ctx.open(st);
    await waitFor(page, async () => (await page.textContent('#acctName')) === 'gilang');
    // hub menolak password yang benar pun (akunnya masih bentuk lama), jadi petunjuknya password baru, bukan masuk ulang
    const hint = await page.evaluate(() => { const e = document.querySelector('#acctSub'); return { text: e.textContent, whole: e.offsetWidth > 0 && e.scrollWidth <= e.clientWidth, title: document.querySelector('#sideAcct').title }; });
    expect(hint.text === 'Buat password akun baru' && hint.whole && /^Buat password akun baru supaya/.test(hint.title), 'petunjuk di tombol akun: ' + JSON.stringify(hint));
    // tulisannya disembunyikan di jendela sempit: cincin merah di avatar menggantikannya di semua ukuran itu
    for (const width of [1081, 1080, 1000, 941, 940, 760]) {
      await page.setViewportSize({ width, height: 780 });
      const see = await page.evaluate(() => ({ text: document.querySelector('#acctSub').offsetWidth > 0, ring: getComputedStyle(document.querySelector('#acctAv')).boxShadow !== 'none' }));
      expect(see.text !== see.ring, 'petunjuk di jendela ' + width + ' px: ' + JSON.stringify(see));
    }
    await page.setViewportSize({ width: 1200, height: 780 });
    await page.click('#preview');
    expect(await visible(page, '#pwModal') && (await page.textContent('#pwErr')) === '', 'tanpa kunci akun seharusnya diminta password PC itu, tanpa menyuruh masuk ulang: ' + await page.textContent('#pwErr'));
  },

  // Hub menolak token PC ini (password akun dibuat baru di PC lain, atau PC ini dihapus dari akun) dan aplikasi keluar dari
  // akun: dasbor yang terbuka ikut. Dulu ia terus menampilkan akun itu sampai dibuka ulang, dan petunjuk "Buat password akun
  // baru" yang tertinggal membuat orang mengganti password sekali lagi, sehingga PC yang tadi membuatnya ikut keluar.
  async 'akun: token ditolak hub, dasbor ikut keluar'(ctx) {
    const st = baseState();
    const old = { loggedIn: true, email: 'lama@contoh.id', hasKey: false }, out = { loggedIn: false, email: '', hasKey: false };
    st.acct = old;
    st.devices = [{ id: '444555666', name: 'PC-KANTOR', online: true, count: 0 }];
    let held = null, asked = 0;
    st.routes = {
      '/api/local/account/devices': (req, res, body, json) => { asked++; json(st.acct.loggedIn ? { devices: st.devices } : { devices: [], loggedIn: false }); },
      '/api/local/account': (req, res, body, json) => {
        if (req.method !== 'POST') return json(st.acct);
        if (!body.new) return json(resetReply(body));
        held = () => json(st.acct = { loggedIn: true, email: body.email, hasKey: true }); // hub belum menjawab
      },
    };
    const { page } = await ctx.open(st);
    const poll = async () => { const n = asked; await page.evaluate(() => window.shell.acctChanged()); await waitFor(page, () => asked > n); await page.waitForTimeout(150); }; // kabar hub, selain cek tiap 4 detik
    await waitFor(page, () => visible(page, '#vDevice'));
    // password baru sedang dibuat di sini: hub sudah mencabut token lama, tetapi jawabannya belum sampai
    await page.click('#sideAcct'); await page.click('#acctPwBtn'); await page.click('#authGo');
    await codeStep(page); await newPwStep(page, 'password-baru-1');
    await page.click('#authGo');
    await waitFor(page, () => !!held);
    st.acct = out;
    await poll();
    expect((await page.textContent('#acctName')) === 'lama' && await visible(page, '#vDevice') && await visible(page, '#authModal'), 'dasbor keluar dari akun selagi password baru dibuat di PC ini: ' + await page.textContent('#acctName'));
    held();
    await waitFor(page, async () => !(await visible(page, '#authModal')));
    await poll();
    expect((await page.textContent('#acctSub')) === 'lama@contoh.id' && await visible(page, '#vDevice') && (await page.textContent('#devCount')) === '1', 'setelah password baru: ' + await page.textContent('#acctSub') + ', ' + await page.textContent('#devCount') + ' PC');
    // password diganti di PC lain
    st.acct = old;
    await reload(page);
    await waitFor(page, async () => (await page.textContent('#acctSub')) === 'Buat password akun baru');
    st.acct = out;
    await poll();
    await waitFor(page, async () => (await page.textContent('#acctName')) !== 'lama');
    const now = { name: await page.textContent('#acctName'), warn: await page.$eval('#sideAcct', (e) => e.classList.contains('warn')), start: await visible(page, '#vStart') };
    expect(now.name === 'Masuk / Daftar' && !now.warn && now.start, 'dasbor setelah tokennya ditolak: ' + JSON.stringify(now));
    await page.click('#sideAcct');
    expect((await page.textContent('#authTitle')) === 'Masuk ke FarGrip' && await visible(page, '#authModal .auth-tabs'), 'tombol akun setelah keluar: ' + await page.textContent('#authTitle'));
  },

  // No. 14: hub kehilangan PC itu (internet PC itu ke hub sempat putus, atau akun di sana masuk/keluar) sementara
  // jalur langsung masih hidup: sesi tidak boleh ikut berakhir.
  async 'sesi: tetap jalan saat hub kehilangan PC itu'(ctx) {
    const st = baseState();
    const { page } = await openSession(ctx, st);
    await waitFor(page, () => sessionUp(page));
    expect(await sessionUp(page), 'sesi tiruan tidak tersambung');
    await page.evaluate(() => window.__ws[0].push({ t: 'bye', reason: 'host-offline' }));
    await page.waitForTimeout(300);
    const r = await relays(page);
    expect(!r.some((x) => x.name === 'ended'), 'sesi diakhiri: ' + JSON.stringify(r));
    expect(await page.evaluate(() => !window.__pcs[0].closed), 'koneksi WebRTC ditutup');
    expect(!(await posts(page)).some((m) => m && m.cmd === 'destroy'), 'jendela sesi ditutup');
  },

  async 'sesi: keluar pamit juga lewat kanal langsung'(ctx) {
    const st = baseState();
    const { page } = await openSession(ctx, st);
    await waitFor(page, () => sessionUp(page));
    expect(await sessionUp(page), 'sesi tiruan tidak tersambung');
    await page.evaluate(() => document.querySelector('#bQuit').click());
    await page.waitForTimeout(400);
    const ctrl = await page.evaluate(() => window.__pcs[0].dcs.ctrl.sent);
    expect(ctrl.some((m) => m.t === 'bye'), 'tidak pamit lewat kanal ctrl: ' + JSON.stringify(ctrl));
    expect(await page.evaluate(() => window.__ws[0].sent.some((m) => m.t === 'bye')), 'tidak pamit lewat hub');
    expect(await page.evaluate(() => window.__pcs[0].closed), 'koneksi WebRTC tidak ditutup');
  },

  async 'sesi: diputus dari PC itu lewat kanal langsung, tanpa sambung ulang'(ctx) {
    const st = baseState();
    const { page } = await openSession(ctx, st);
    await waitFor(page, () => sessionUp(page));
    expect(await sessionUp(page), 'sesi tiruan tidak tersambung');
    await page.evaluate(() => window.__pcs[0].dcs.ctrl.push({ t: 'bye', reason: 'diputus dari PC ini' }));
    await page.waitForTimeout(2500); // sambung ulang otomatis (kalau salah terpicu) mulai setelah 1,5 detik
    const ended = (await relays(page)).find((x) => x.name === 'ended');
    expect(ended && ended.args[0] === 'Sesi diputus oleh orang di PC itu', 'pesan akhir salah: ' + JSON.stringify(ended));
    expect(await page.evaluate(() => window.__ws.length) === 1, 'menyambung ulang padahal diputus dengan sengaja');
  },

  // Host versi lama bisa mengirim alamatnya sebelum offer; yang terbuang biasanya alamat kabelnya. Berlaku juga untuk jendela
  // Terminal, dan sambungan ulang tidak memakai alamat dari sambungan sebelumnya.
  async 'sesi: alamat yang datang sebelum offer tetap dipakai'(ctx) {
    for (const opts of [{}, { term: true }]) {
      const tag = opts.term ? 'terminal' : 'layar';
      const early = ['candidate:1 1 udp 1 192.0.2.5 50000 typ host', 'candidate:2 1 udp 1 192.0.2.6 50000 typ host'], late = 'candidate:3 1 udp 1 192.0.2.7 50000 typ srflx';
      const { page } = await openSession(ctx, baseState(), { ticket: { id: '444555666', password: '', opts }, host: Object.assign({ early }, opts.term ? { channels: ['ctrl', 'term'] } : {}) });
      await waitFor(page, () => sessionUp(page));
      expect(await sessionUp(page), tag + ': sesi tiruan tidak tersambung');
      await page.evaluate((c) => window.__ws[0].push({ t: 'ice', candidate: { candidate: c } }), late);
      const cands = (i) => page.evaluate((n) => (window.__pcs[n] ? window.__pcs[n].cands : null), i);
      await waitFor(page, async () => (await cands(0)).length === 3);
      expect(JSON.stringify(await cands(0)) === JSON.stringify([...early, late]), tag + ': alamat yang dipakai salah: ' + JSON.stringify(await cands(0)));
      if (opts.term) continue; // terminal tidak menyambung ulang sendiri
      await page.evaluate(() => { const pc = window.__pcs[0]; pc.connectionState = 'failed'; pc.onconnectionstatechange(); });
      await waitFor(page, async () => ((await cands(1)) || []).length === 2);
      expect(JSON.stringify(await cands(1)) === JSON.stringify(early), tag + ': alamat di sambungan ulang salah: ' + JSON.stringify(await cands(1)));
    }
  },

  // Satu langkah perundingan yang tidak pernah selesai (Chromium, bila sambungannya ditutup di tengahnya) tidak menahan sambungan
  // berikutnya di jendela yang sama, dan kalau ternyata selesai belakangan, jawabannya tidak terkirim ke sambungan yang baru.
  async 'sesi: langkah yang macet tidak menahan sambung ulang berikutnya'(ctx) {
    const { page } = await openSession(ctx, baseState(), { clock: true });
    await advance(page, 1500);
    expect(await sessionUp(page), 'sesi tiruan tidak tersambung');
    await page.evaluate(() => {
      const P = window.RTCPeerConnection.prototype, set = P.setRemoteDescription;
      P.setRemoteDescription = function (d) { return window.__pcs.indexOf(this) === 1 ? new Promise((ok) => { window.__late = ok; }) : set.call(this, d); };
    });
    const answers = () => page.evaluate(() => window.__ws.map((w) => w.sent.filter((m) => m.t === 'answer').length).join());
    await failPc(page);
    await advance(page, 3000);
    expect((await answers()) === '1,0' && await page.evaluate(() => !!window.__late), 'percobaan pertama tidak macet: ' + await answers());
    await page.evaluate(() => window.__ws[1].push({ t: 'bye', reason: 'diputus dari PC ini' })); // menunggu di belakang langkah itu
    await advance(page, 25000); // batas waktu membuka jalur habis, lalu percobaan kedua
    expect((await answers()) === '1,0,1' && await sessionUp(page) && await page.evaluate(() => S.connected), 'sambungan kedua tidak dijawab: ' + await answers());
    await page.evaluate(() => window.__late());
    await advance(page, 500);
    expect((await answers()) === '1,0,1', 'jawaban sambungan lama terkirim: ' + await answers());
    expect(!(await relays(page)).some((x) => x.name === 'ended'), 'sesinya berakhir');
  },

  // Jalur langsung yang gagal (Chromium menyatakannya "failed" sesudah ±15 detik), dari sisi mana pun kabarnya, hanya menghabiskan satu
  // percobaan: yang berikutnya tetap jalan, sampai tiga kali.
  async 'sesi: percobaan sambung ulang yang gagal dilanjutkan sampai tiga kali'(ctx) {
    const { page } = await openSession(ctx, baseState(), { clock: true });
    await advance(page, 1500);
    expect(await sessionUp(page), 'sesi tiruan tidak tersambung');
    await page.evaluate(() => { window.RTCPeerConnection.prototype.setLocalDescription = async function () {}; }); // jalurnya tidak pernah terbuka
    const dials = () => page.evaluate(() => window.__ws.length);
    const ended = async () => (await relays(page)).find((x) => x.name === 'ended');
    await failPc(page);
    await advance(page, 2000);
    expect((await dials()) === 2, 'percobaan pertama: ' + await dials());
    await failPc(page);
    await advance(page, 3500);
    expect((await dials()) === 3 && !(await ended()), 'percobaan kedua: ' + await dials() + ' ' + JSON.stringify(await ended()));
    await page.evaluate(() => window.__ws[2].push({ t: 'bye', reason: 'timeout menyambung' }));
    await advance(page, 5000);
    expect((await dials()) === 4 && !(await ended()), 'percobaan ketiga: ' + await dials() + ' ' + JSON.stringify(await ended()));
    await failPc(page);
    await advance(page, 10000);
    expect((await dials()) === 4 && !!(await ended()), 'sesudah tiga kali: ' + await dials() + ' ' + JSON.stringify(await ended()));
  },

  // Jaringan perangkat ini sendiri mati: soketnya gagal seketika, jadi tiga percobaan habis dalam belasan detik padahal PC itu masih
  // menunggu. Percobaan yang tidak sampai ke mana-mana tidak dihitung: diulang sampai ±55 detik sesudah putus, tanpa memberondong,
  // dan langsung begitu jaringannya kembali.
  async 'sesi: jaringan perangkat ini mati, disambung ulang sampai 55 detik'(ctx) {
    // jaringannya mati 6 detik sebelum browser menyebutnya; to = maju sampai sekian detik sesudahnya (jam halamannya juga berjalan sendiri)
    const to = async (page, s) => { while (await page.evaluate(() => Date.now() - window.__cut) < s * 1000) await advance(page, 500); };
    const cut = async (peers) => {
      const st = baseState();
      if (!peers) st.peers = [];
      const { page } = await openSession(ctx, st, { clock: true });
      await advance(page, 1500, () => sessionUp(page));
      await advance(page, 500);
      expect(await sessionUp(page), 'sesi tiruan tidak tersambung');
      await page.evaluate(() => { window.__cut = Date.now() - 6000; window.__dead = ['']; const pc = window.__pcs[0]; pc.connectionState = 'disconnected'; pc.onconnectionstatechange(); });
      await to(page, 16.5); // 10 detik sesudah "disconnected"
      return page;
    };
    const ended = async (page) => (await relays(page)).find((x) => x.name === 'ended');
    const waiting = (page) => page.evaluate(() => document.querySelector('#waiting').firstChild.textContent);
    let page = await cut(true);
    expect((await waiting(page)) === 'Koneksi putus. Menyambung ulang (1/3)…', 'awalnya: ' + await waiting(page));
    await to(page, 48);
    expect(!(await ended(page)) && /^Koneksi putus dan belum bisa disambung lagi\. Masih dicoba sampai ±\d+ detik lagi…$/.test(await waiting(page)), 'sesudah 48 detik: ' + JSON.stringify(await ended(page)) + ' ' + await waiting(page));
    const dials = await page.evaluate(() => window.__ws.length);
    expect(dials > 6 && dials <= 26, 'sambungan yang dicoba selama 32 detik: ' + dials);
    expect(await page.evaluate(() => { const n = S.seq; window.__dead = []; window.dispatchEvent(new Event('online')); return S.seq === n + 1; }), 'jaringannya kembali, tetapi jedanya tetap ditunggu');
    for (let i = 0; i < 8 && !(await sessionUp(page)); i++) await advance(page, 500);
    expect(await sessionUp(page) && await page.evaluate(() => S.connected && !S.reconnecting), 'tidak langsung tersambung begitu jaringannya kembali');
    expect((await page.evaluate(() => window.__ws.length)) <= dials + 2, 'lebih dari satu sambungan dibuka: ' + dials + ' lalu ' + await page.evaluate(() => window.__ws.length));

    page = await cut(false);
    await to(page, 52);
    expect(!(await ended(page)), 'menyerah terlalu cepat: ' + JSON.stringify(await ended(page)));
    await to(page, 61);
    expect(/^Server FarGrip tidak bisa dihubungi/.test(((await ended(page)) || { args: [''] }).args[0]), 'sesudah batas waktunya: ' + JSON.stringify(await ended(page)));
    const last = await page.evaluate(() => window.__ws.length);
    await advance(page, 10000);
    expect((await page.evaluate(() => window.__ws.length)) === last, 'masih mencoba sesudah menyerah');

    page = await cut(false);
    await advance(page, 5000);
    await page.click('#waiting button');
    await advance(page, 5000);
    const e = await ended(page);
    expect(e && e.args[0] === '' && await page.evaluate(() => !S.reconnecting), 'tombol berhenti: ' + JSON.stringify(e));
  },

  // PC yang terlihat di jaringan tapi portnya terblokir (jaringan Public, firewall lain) dicoba sekali lewat hub. Tanpa hub, dan
  // untuk alamat yang diketik orangnya, pesannya tetap; PC yang tidak dikenal hub mendapat satu pesan yang sama.
  async 'sambung: PC di LAN yang portnya terblokir dicoba lewat hub'(ctx) {
    const LAN = 'ws://192.168.1.9:8780/ws/client', HUB = 'wss://hub.contoh.id/ws/client';
    for (const c of [
      { name: 'password', ticket: { password: 'rahasia' }, urls: [LAN, HUB], ok: true },
      { name: 'akun', ticket: { password: '', acct: true }, urls: [LAN, HUB], ok: true },
      { name: 'terminal', ticket: { password: 'rahasia', opts: { term: true } }, urls: [LAN, HUB], ok: true },
      { name: 'tidak dijawab sama sekali', silent: true, ticket: { password: 'rahasia' }, urls: [HUB], ok: true },
      { name: 'tidak terdaftar di hub', ticket: { password: 'rahasia' }, urls: [LAN, HUB], offline: true },
      { name: 'hub juga mati', ticket: { password: 'rahasia' }, urls: [LAN, HUB], dead: [''] },
      { name: 'tanpa hub', noHub: true, ticket: { password: 'rahasia' }, urls: [LAN] },
      { name: 'alamat yang diketik', ticket: { password: 'rahasia', base: 'ws://192.168.1.9:8780' }, urls: [LAN] },
    ]) {
      const st = baseState(), before = ctx.open;
      if (c.noHub) st.local.hub = '';
      st.storage = { 'bd.acctDevs': JSON.stringify({ email: 'uji@contoh.id', devices: [{ id: '444555666', name: 'PC-KANTOR', last: 0, pub: 'S' }] }) };
      st.routes = { '/api/local/account': (req, res, body, json) => json(req.method === 'POST' ? { w: '01' } : st.acct) };
      const { page } = await openSession({ ...ctx, open: (s, f, q) => before(s, async (pg) => {
        await f(pg);
        if (c.silent) await pg.route(/^http:\/\/192\.168\.1\.9:8780\//, () => {}); // port yang diam: tidak pernah dijawab
        await pg.addInitScript(() => {
          let real;
          Object.defineProperty(window, 'BDPake', { get: () => real, set: (v) => { real = v; v.sdpMacOK = () => true;
            v.client = () => ({ pake: 'pA', finish: () => ({ conf: 'cA', key: new Uint8Array(16), proved: () => true }) }); } });
        });
      }, q) }, st, { ticket: { id: '444555666', ...c.ticket }, host: { reply: false, dead: c.dead || ['192.168.1.9'] } });
      const urls = () => page.evaluate(() => window.__ws.map((w) => w.url));
      const why = async () => (await relays(page)).find((x) => x.name === 'status' && x.args[1]);
      if (c.ok || c.offline) {
        await waitFor(page, () => page.evaluate(() => { const w = window.__ws[window.__ws.length - 1]; return !!w && w.sent.length > 0; }), 9000);
        await page.evaluate((m) => window.__ws[window.__ws.length - 1].push(m), c.offline ? { t: 'error', reason: 'offline' } : { t: 'pake', pake: 'pB', conf: 'cB', idp: 'x' });
      }
      if (c.ok) {
        await waitFor(page, () => page.evaluate(() => window.__ws[window.__ws.length - 1].sent.some((m) => m.t === 'pake-ok')));
        expect(await page.evaluate(() => window.__ws[window.__ws.length - 1].sent.some((m) => m.t === 'pake-ok')) && !(await why()), c.name + ': tidak diteruskan lewat hub: ' + JSON.stringify(await why()));
      } else {
        await waitFor(page, async () => !!(await why()));
        expect(/^PC itu tidak bisa dihubungi langsung/.test(((await why()) || { args: [''] }).args[0]), c.name + ': ' + JSON.stringify(await why()));
        await page.waitForTimeout(300);
        expect((await relays(page)).filter((x) => x.name === 'status' && x.args[1]).length === 1, c.name + ': pesannya lebih dari satu');
      }
      expect((await urls()).join() === c.urls.join(), c.name + ': disambung lewat ' + await urls());
    }
  },

  // Halaman yang ditinggalkan (×, Kembali, muat ulang) pamit lebih dulu, supaya PC itu tidak menunggunya. Jendela Terminal yang
  // kehilangan jaringan tidak pamit: PC itu bisa sedang menunggu jendela Remote dari pengontrol yang sama.
  async 'sesi: halaman yang ditinggalkan pamit, terminal yang putus tidak'(ctx) {
    const byes = (page) => page.evaluate(() => JSON.stringify([window.__ws[0], window.__pcs[0].dcs.ctrl].map((c) => c.sent.filter((m) => m.t === 'bye'))));
    const { page } = await openSession(ctx, baseState());
    await waitFor(page, () => sessionUp(page));
    await page.evaluate(() => window.dispatchEvent(new PageTransitionEvent('pagehide')));
    expect((await byes(page)) === '[[{"t":"bye"}],[{"t":"bye"}]]', 'halaman ditinggalkan: ' + await byes(page));
    const t = (await openSession(ctx, baseState(), { ticket: { id: '444555666', password: '', opts: { term: true } }, host: { channels: ['ctrl', 'term'] } })).page;
    await waitFor(t, () => sessionUp(t));
    await failPc(t);
    expect((await byes(t)) === '[[],[{"t":"bye","again":true}]]', 'terminal putus: ' + await byes(t));
  },

  // PC itu berhenti menunggu selagi jaringan putus, dan password sekali pakainya sudah berganti. "Password salah" menyesatkan:
  // tidak ada yang salah diketik. Tidak diulang juga: PC itu menghitung tiap percobaan sebagai password yang salah.
  async 'sesi: password yang berganti selagi jaringannya putus'(ctx) {
    for (const how of ['bukti PC itu tidak cocok', 'PC itu menolak bukti kita']) {
      const before = ctx.open;
      const { page } = await openSession({ ...ctx, open: (s, f, q) => before(s, async (pg) => {
        await f(pg);
        await pg.addInitScript(() => {
          let real;
          Object.defineProperty(window, 'BDPake', { get: () => real, set: (v) => { real = v; v.sdpMacOK = () => true;
            v.client = () => ({ pake: 'pA', finish: () => (window.__beda ? null : { conf: 'cA', key: new Uint8Array(16).fill(7), proved: () => true }) }); } });
        });
      }, q) }, baseState(), { ticket: { id: '444555666', password: 'sekali-pakai' }, host: { reply: false }, clock: true });
      await advance(page, 1000);
      await page.evaluate(() => { const w = window.__ws[0]; w.push({ t: 'pake', pake: 'pB', conf: 'cB' }); w.push({ t: 'offer', sdp: 'v=0 offer-tiruan', mac: 'x' }); });
      await advance(page, 500);
      expect(await sessionUp(page), how + ': sesi tiruan tidak tersambung');
      await failPc(page);
      await advance(page, 2000);
      await page.evaluate((own) => { window.__beda = own; const w = window.__ws[1]; w.push({ t: 'pake', pake: 'pB', conf: 'cB' }); if (!own) w.push({ t: 'reject', reason: 'bad-password' }); }, how === 'bukti PC itu tidak cocok');
      await advance(page, 500);
      const ended = await page.evaluate(() => window.__posts.filter((m) => m.cmd === 'relay' && m.name === 'ended').map((m) => m.args));
      expect(ended.length === 1 && ended[0][1] === 'pw-changed' && /^Password PC itu sudah diganti selagi sambungannya putus\./.test(ended[0][0]), how + ': ' + JSON.stringify(ended));
      await advance(page, 12000);
      expect(await page.evaluate(() => window.__ws.length) === 2, how + ': masih dicoba lagi, ' + await page.evaluate(() => window.__ws.length) + ' sambungan');
    }
    // dasbor: password tersimpan yang tidak berlaku lagi dilupakan, dan yang baru ditanyakan beserta sebabnya
    const st = baseState();
    st.storage = { 'bd.devices': JSON.stringify([{ id: '444555666', name: 'PC-KANTOR', pw: 'lama-sekali', last: 1 }]) };
    const { page } = await ctx.open(st);
    await page.evaluate(() => window.shell.relay('ended', '444555666', [REASONS['pw-changed'], 'pw-changed']));
    expect(await visible(page, '#pwModal') && /sudah diganti selagi sambungannya putus/.test(await page.textContent('#pwErr')), 'dialog password: ' + await page.textContent('#pwErr'));
    expect(!(await page.evaluate(() => localStorage.getItem('bd.devices') || '')).includes('lama-sekali'), 'password lama masih tersimpan');
  },

  // Safari menyimpan halaman yang ditinggalkan dan menampilkannya lagi lewat tombol Maju: yang tampil halaman awal dengan kolom
  // password kosong, bukan sesi mati yang lalu menyambung sendiri.
  async 'browser: halaman yang disimpan browser tidak menyambung lagi sendiri'(ctx) {
    const st = baseState();
    st.browser = true; st.noToken = true;
    const { page } = await openSession({ ...ctx, open: (s, f) => ctx.open(s, f, '') }, st, { clock: true });
    await advance(page, 1000);
    await page.evaluate(() => { document.querySelector('#fid').value = '444555666'; document.querySelector('#fpw').value = ''; document.querySelector('#go').click(); });
    for (let i = 0; i < 10 && !(await page.evaluate(() => S.connected)); i++) await advance(page, 500);
    expect(await page.evaluate(() => S.connected), 'sesi tiruan di browser tidak tersambung');
    await page.evaluate(() => { document.querySelector('#fpw').value = 'rahasia-tetap'; window.dispatchEvent(new PageTransitionEvent('pagehide', { persisted: true })); });
    const n = await page.evaluate(() => window.__ws.length);
    await page.evaluate(() => window.dispatchEvent(new PageTransitionEvent('pageshow', { persisted: true })));
    await advance(page, 20000);
    const v = await page.evaluate(() => ({ home: !document.querySelector('#home').hidden, sesi: !document.querySelector('#session').hidden, pw: document.querySelector('#fpw').value, up: S.connected, ws: window.__ws.length }));
    expect(v.home && !v.sesi && v.pw === '' && !v.up && v.ws === n, 'sesudah Kembali lalu Maju: ' + JSON.stringify(v));
  },

  // Jaringan putus sebentar ke PC yang memakai "password baru setiap sesi selesai" dan "kunci setelah sesi": PC itu menunda
  // keduanya bila tahu kita sedang menyambung ulang (bukan pamit) dan bahwa yang kembali memang kita (bukti dengan kunci sesi yang
  // putus, juga di percobaan berikutnya). Pamit yang sungguhan tetap pamit biasa.
  async 'sesi: sambung ulang memberi tahu PC itu, pamit tetap pamit'(ctx) {
    const before = ctx.open;
    const { page } = await openSession({ ...ctx, open: (s, f, q) => before(s, async (pg) => {
      await f(pg);
      await pg.addInitScript(() => { // PAKE tiruan: tiap verifikasi mendapat kunci dan konfirmasi sendiri; buktinya yang asli
        let real, n = 0;
        localStorage.setItem('bd.cc', JSON.stringify({ lockAfter: true }));
        Object.defineProperty(window, 'BDPake', { get: () => real, set: (v) => { real = v; v.sdpMacOK = () => true;
          v.client = () => { const i = ++n; return { pake: 'pA', finish: () => ({ conf: 'cA' + i, key: new Uint8Array(16).fill(i), proved: () => true }) }; }; } });
      });
    }, q) }, baseState(), { ticket: { id: '444555666', password: 'sekali-pakai' }, host: { reply: false }, clock: true });
    const answer = async (i, offer) => {
      await page.evaluate(([n, o]) => { const w = window.__ws[n]; w.push({ t: 'pake', pake: 'pB', conf: 'cB' }); if (o) w.push({ t: 'offer', sdp: 'v=0 offer-tiruan', mac: 'x' }); }, [i, offer]);
      await advance(page, 500);
    };
    const proof = (i) => page.evaluate((n) => window.__ws[n].sent.filter((m) => m.t === 'pake-ok').map((m) => m.mac || '').join(), i);
    const want = (key, n) => page.evaluate(([k, c]) => BDPake.backMac(new Uint8Array(16).fill(k), 'cA' + c), [key, n]);
    const ctrl = (i, t) => page.evaluate(([n, k]) => JSON.stringify(window.__pcs[n].dcs.ctrl.sent.filter((m) => m.t === k)), [i, t]);
    const hubBye = (i) => page.evaluate((n) => window.__ws[n].sent.some((m) => m.t === 'bye'), i);
    await advance(page, 1000);
    await answer(0, true);
    expect(await sessionUp(page) && (await proof(0)) === '', 'sambungan pertama: bukti ' + await proof(0));
    await failPc(page);
    expect(!(await hubBye(0)) && (await ctrl(0, 'bye')) === '[{"t":"bye","again":true}]' && await page.evaluate(() => window.__ws[0].readyState === 3), 'pamit padahal menyambung ulang: ' + await ctrl(0, 'bye'));
    await advance(page, 2000);
    await answer(1, false); // buktinya diterima, tetapi jawabannya tidak pernah datang
    expect((await proof(1)) === await want(1, 2), 'bukti di percobaan pertama: ' + await proof(1));
    await advance(page, 19000);
    await answer(2, true);
    expect((await proof(2)) === await want(1, 3) && !(await hubBye(1)), 'bukti di percobaan kedua: ' + await proof(2));
    expect(await page.evaluate(() => S.connected) && (await ctrl(1, 'lockafter')) === '[{"t":"lockafter","on":true}]', 'sesudah tersambung lagi: ' + await ctrl(1, 'lockafter'));
    await page.evaluate(() => localStorage.setItem('bd.cc', JSON.stringify({ lockAfter: false }))); // dimatikan selagi putus berikutnya
    await failPc(page);
    await advance(page, 2000);
    await answer(3, true);
    expect((await proof(3)) === await want(3, 4) && (await ctrl(2, 'lockafter')) === '[{"t":"lockafter","on":false}]', 'putus kedua: ' + await proof(3) + ' ' + await ctrl(2, 'lockafter'));
    await page.evaluate(() => { window.__last = window.__pcs[2].dcs.ctrl; document.querySelector('#bQuit').click(); });
    expect(await hubBye(3) && (await page.evaluate(() => JSON.stringify(window.__last.sent.filter((m) => m.t === 'bye')))) === '[{"t":"bye"}]', 'pamit yang sungguhan');
  },

  // VPN yang dimatikan, dinyalakan, atau pindah lokasi di tengah sesi mematikan jalur langsungnya tanpa kabar. Browser baru menyebutnya
  // sesudah ±7 detik; dulu sambung ulangnya baru dimulai 10 detik sesudah itu, dan gambarnya beku selama 20 detik.
  async 'sesi: jaringan berganti, pindah ke sambungan baru dalam beberapa detik'(ctx) {
    const { page } = await openWatched(ctx);
    const N = netOf(page);
    await N.die();
    await advance(page, 1000);
    expect((await N.dials()) === 1, 'sudah diketuk sesudah sedetik');
    await advance(page, 1500);
    const k = await N.ws(1);
    expect((await N.dials()) === 2 && k.sent.join() === 'connect', 'sesudah 2,5 detik: ' + (await N.dials()) + ' ' + JSON.stringify(k));
    expect(await page.evaluate(() => S.connected && !window.__pcs[0].closed) && !(await visible(page, '#waiting')), 'sesi yang lama sudah dilepas sebelum PC itu menjawab');
    await N.pake(1);
    const m = await N.ws(1);
    expect(m.sent.join() === 'connect,pake-ok' && m.mac === await page.evaluate(() => BDPake.backMac(new Uint8Array(16).fill(1), 'cA2')), 'bukti pengontrol yang kembali: ' + JSON.stringify(m));
    expect((await N.note()) === 'Koneksi putus. Menyambung ulang…' && await page.evaluate(() => window.__pcs[0].closed), 'selama pindah: ' + await N.note());
    await N.offer(1);
    expect(await page.evaluate(() => S.connected && !S.reconnecting) && (await N.dials()) === 2, 'tidak tersambung lagi lewat sambungan yang sama');
    // berlaku lagi untuk pergantian berikutnya
    await advance(page, 6000);
    await N.die();
    await advance(page, 2500);
    expect((await N.dials()) === 3, 'pergantian kedua: ' + await N.dials());
  },

  // Jaringan yang hanya tersendat: datanya kembali sebelum PC itu menjawab, atau persis saat menjawab. Sesinya diteruskan, tidak ada yang
  // terlihat, dan ketukannya ditutup.
  async 'sesi: jaringan yang hanya tersendat tidak disambung ulang'(ctx) {
    const { page } = await openWatched(ctx);
    const N = netOf(page);
    await N.die();
    await advance(page, 2500);
    expect((await N.dials()) === 2, 'tidak diketuk');
    await N.live();
    await advance(page, 1000);
    expect((await N.ws(1)).state === 3 && await page.evaluate(() => S.connected && window.__pcs.length === 1 && !S.knock), 'ketukannya tidak dibatalkan: ' + JSON.stringify(await N.ws(1)));
    await N.die();
    await advance(page, 2500);
    await page.evaluate(() => { const pc = window.__pcs[0]; pc.dead = false; pc.rx += 5000; window.__ws[2].push({ t: 'pake', pake: 'pB', conf: 'cB' }); }); // pulse belum sempat melihatnya
    await advance(page, 1500);
    expect((await N.ws(2)).sent.join() === 'connect' && await page.evaluate(() => S.connected && window.__pcs.length === 1 && !window.__pcs[0].closed), 'pindah padahal datanya sudah kembali: ' + JSON.stringify(await N.ws(2)));
    // tersendat lama: orangnya diberi tahu di atas gambarnya, dan pesannya hilang begitu datanya kembali
    await N.die();
    await advance(page, 5500);
    expect((await N.note()) === 'Koneksi putus. Menyambung ulang…' && await page.evaluate(() => S.connected), 'sesudah 5,5 detik: ' + await N.note());
    await N.live();
    await advance(page, 1000);
    expect(!(await visible(page, '#waiting')), 'pesannya tertinggal: ' + await N.note());
    expect(!(await relays(page)).some((x) => x.name === 'ended'), 'sesinya berakhir');
  },

  // VPN pengontrol yang baru menyala hanya mengubah jalan keluarnya: gambarnya terus datang, tetapi mouse dan ketikan tidak sampai. PC itu
  // yang mengabarkannya, atau browser.
  async 'sesi: gambarnya datang tetapi yang dikirim tidak sampai, tetap pindah'(ctx) {
    for (const how of ['kabar PC itu', 'browser']) {
      const { page } = await openWatched(ctx);
      const N = netOf(page);
      const deaf = (on) => page.evaluate(([h, x]) => { const pc = window.__pcs[0]; if (h === 'browser') { pc.connectionState = x ? 'disconnected' : 'connected'; pc.onconnectionstatechange(); } else pc.dcs.ctrl.push({ t: 'deaf', on: x }); }, [how, on]);
      await deaf(true);
      await advance(page, 1000);
      expect((await N.dials()) === 2, how + ': tidak diketuk');
      await deaf(false);
      await advance(page, 1000);
      expect((await N.ws(1)).state === 3, how + ': sampai lagi, tetapi ketukannya tidak dibatalkan');
      await deaf(true);
      await advance(page, 1000);
      await N.pake(2);
      expect((await N.ws(2)).sent.join() === 'connect,pake-ok', how + ': tidak pindah selagi gambarnya masih datang: ' + JSON.stringify(await N.ws(2)));
    }
  },

  // PC itu yang jaringannya berganti: hub masih memakai koneksinya yang lama sampai PC itu mendaftar lagi, lalu mengabarkannya. Ketukan
  // yang tidak dijawab paling banyak empat semenit: PC itu menghitungnya sebagai password yang salah, dan menolak sesudah lima.
  async 'sesi: jaringan PC itu yang berganti, diketuk lagi begitu ia terdaftar'(ctx) {
    let { page } = await openWatched(ctx);
    let N = netOf(page);
    await N.die();
    await advance(page, 2500);
    await page.evaluate(() => window.__ws[1].push({ t: 'bye', reason: 'host-offline' }));
    await advance(page, 1000);
    expect((await N.dials()) === 3 && (await N.ws(2)).sent.join() === 'connect', 'tidak langsung diketuk lagi: ' + await N.dials());
    await N.pake(2); await N.offer(2);
    expect(await page.evaluate(() => S.connected && !S.reconnecting), 'tidak tersambung lagi');

    // VPN-nya butuh 20 detik untuk tersambung: selama itu hub menjawab PC itu tidak ada. Yang tidak sampai ke sana tidak dijatah
    ({ page } = await openWatched(ctx));
    N = netOf(page);
    await N.die();
    for (let i = 0; i < 40; i++) {
      await advance(page, 500);
      await page.evaluate(() => { for (const w of window.__ws.slice(1)) if (w.readyState === 1 && w.sent.length && !w.told) { w.told = true; w.push({ t: 'error', reason: 'offline' }); } });
    }
    const late = await N.dials();
    expect(late >= 6 && late <= 9, 'ketukan selama 20 detik: ' + (late - 1));
    for (let i = 0; i < 8 && (await N.dials()) === late; i++) await advance(page, 500);
    await advance(page, 500);
    await N.pake((await N.dials()) - 1);
    expect((await N.ws((await N.dials()) - 1)).sent.join() === 'connect,pake-ok', 'PC itu sudah kembali, tetapi tidak diketuk: ' + await N.dials());

    ({ page } = await openWatched(ctx));
    N = netOf(page);
    await N.die();
    await advance(page, 45000);
    const n = await N.dials() - 1;
    expect(n >= 3 && n <= 4 && !(await relays(page)).some((x) => x.name === 'ended'), 'ketukan selama 45 detik: ' + n);
    await advance(page, 14000);
    const e = (await relays(page)).find((x) => x.name === 'ended');
    expect(e && e.args[1] === 'koneksi failed', 'sesudah waktunya habis: ' + JSON.stringify(e));

    ({ page } = await openWatched(ctx));
    N = netOf(page);
    await N.die();
    await advance(page, 2500);
    // ditolak, mis. passwordnya diganti selagi sesi ini jalan: tidak diketuk lagi, tetapi jalurnya masih boleh hidup lagi
    await page.evaluate(() => window.__ws[1].push({ t: 'reject', reason: 'bad-password' }));
    const ended = async () => (await relays(page)).find((x) => x.name === 'ended');
    await advance(page, 5000);
    expect(!(await ended()) && (await N.dials()) === 2, 'langsung berakhir, atau diketuk lagi: ' + JSON.stringify(await ended()) + ' ' + await N.dials());
    await N.live();
    await advance(page, 1500);
    expect(await page.evaluate(() => S.connected) && !(await visible(page, '#waiting')), 'jalurnya hidup lagi, tetapi sesinya tidak diteruskan');
    await N.die();
    await advance(page, 2500);
    await page.evaluate(() => window.__ws[2].push({ t: 'reject', reason: 'bad-password' }));
    await advance(page, 15000);
    expect(((await ended()) || { args: [] }).args[1] === 'pw-changed', 'ditolak, dan jalurnya tetap mati: ' + JSON.stringify(await ended()));
  },

  // Sesi yang disetujui orang di sana tanpa password tidak diketuk: menyambung ulang berarti menanyai orang itu lagi.
  async 'sesi: yang disetujui tanpa password tidak diketuk'(ctx) {
    const { page } = await openWatched(ctx, { password: '' });
    const N = netOf(page);
    await N.die();
    await advance(page, 6000);
    expect((await N.dials()) === 1 && await page.evaluate(() => S.connected), 'diketuk: ' + await N.dials());
    await page.evaluate(() => { const pc = window.__pcs[0]; pc.connectionState = 'disconnected'; pc.onconnectionstatechange(); });
    await advance(page, 12000);
    expect((await N.dials()) === 2, 'sambung ulang yang biasa: ' + await N.dials());
  },

  // Permintaan pertama yang masih lewat koneksi hub PC itu yang lama: dicoba sekali lagi, bukan langsung "sedang offline".
  async 'sambung: PC itu baru saja terdaftar lagi di hub, dicoba sekali lagi'(ctx) {
    const { page } = await openSession(ctx, baseState(), { host: { reply: false }, clock: true });
    await advance(page, 1000);
    const dials = () => page.evaluate(() => window.__ws.length);
    const bye = (i) => page.evaluate((n) => window.__ws[n].push({ t: 'bye', reason: 'host-offline' }), i);
    await bye(0);
    await advance(page, 1500);
    expect((await dials()) === 2 && !(await relays(page)).some((x) => x.name === 'ended'), 'tidak dicoba lagi: ' + await dials());
    await bye(1);
    await advance(page, 1500);
    expect((await dials()) === 2 && (await relays(page)).some((x) => x.name === 'ended'), 'sesudah dua kali: ' + await dials());
  },

  // Hub yang menjawab "offline" bukan percobaan yang sampai ke PC itu: PC itu bisa sedang mendaftar lagi, jadi diulang sampai waktunya
  // habis, bukan tiga kali.
  async 'sesi: PC itu belum terdaftar lagi di hub, sambung ulangnya tidak menyerah'(ctx) {
    const { page } = await openSession(ctx, baseState(), { clock: true });
    await advance(page, 1500);
    expect(await sessionUp(page), 'sesi tiruan tidak tersambung');
    await page.evaluate(() => { const P = window.WebSocket.prototype, send = P.send; window.__off = true;
      P.send = function (d) { if (!window.__off || JSON.parse(d).t !== 'connect') return send.call(this, d); this.sent.push(JSON.parse(d)); setTimeout(() => this.push({ t: 'error', reason: 'offline' }), 5); }; });
    await failPc(page);
    await advance(page, 20000);
    const n = await page.evaluate(() => window.__ws.length);
    expect(n >= 5 && n <= 9 && !(await relays(page)).some((x) => x.name === 'ended'), 'percobaan selama 20 detik: ' + (n - 1));
    await page.evaluate(() => { window.__off = false; });
    for (let i = 0; i < 10 && !(await page.evaluate(() => S.connected)); i++) await advance(page, 500);
    expect(await page.evaluate(() => S.connected && !S.reconnecting), 'tidak tersambung sesudah PC itu terdaftar lagi');
  },

  // Selagi menyambung ulang gambar terakhir tetap tampil, bukan layar hitam. Sambungan yang ditinggalkan mengirim satu gambar kosong
  // terakhir: itu tidak menutup pesannya.
  async 'sesi: gambar terakhir tetap tampil selagi menyambung ulang'(ctx) {
    const { page } = await openSession(ctx, baseState());
    await waitFor(page, () => sessionUp(page));
    await page.evaluate(() => {
      const c = window.__layar = document.createElement('canvas'); c.width = 640; c.height = 360;
      const g = c.getContext('2d'); g.fillStyle = '#2f7d32'; g.fillRect(0, 0, 640, 360);
      video.srcObject = c.captureStream(10); video.play(); window.__tik = setInterval(() => g.fillRect(0, 0, 640, 360), 50);
    });
    await waitFor(page, () => page.evaluate(() => video.videoWidth === 640 && document.querySelector('#waiting').hidden));
    await page.evaluate(() => { window.RTCPeerConnection.prototype.setLocalDescription = async function () {}; }); // jalur yang baru belum terbuka
    await failPc(page);
    await waitFor(page, () => page.evaluate(() => video.poster.startsWith('blob:')));
    const over = await page.evaluate(async () => {
      video.srcObject = null; // sambungan yang baru belum punya gambar
      const im = new Image(); im.src = video.poster; await im.decode();
      const c = document.createElement('canvas'); c.width = c.height = 1; c.getContext('2d').drawImage(im, 0, 0, 1, 1);
      video.dispatchEvent(new Event('playing'));
      return { size: im.naturalWidth + 'x' + im.naturalHeight, green: c.getContext('2d').getImageData(0, 0, 1, 1).data[1] > 90, note: !document.querySelector('#waiting').hidden, dim: document.querySelector('#waiting').classList.contains('over') };
    });
    expect(over.size === '640x360' && over.green && over.note && over.dim, 'selagi menyambung ulang: ' + JSON.stringify(over));
    await page.evaluate(() => { S.reconnecting = false; S.connected = true; video.dispatchEvent(new Event('playing')); }); // gambar pertama sambungan yang baru
    expect(await page.evaluate(() => !video.poster && document.querySelector('#waiting').hidden && !document.querySelector('#waiting').classList.contains('over')), 'gambar lama tertinggal sesudah tersambung lagi');
  },

  // PC itu tidur (lid ditutup, Start › Sleep), dimatikan, atau FarGrip di sana ditutup orangnya: jendela sesinya langsung tertutup dengan
  // sebabnya, tanpa tiga kali sambung ulang. Kabarnya bisa sampai lewat kanal langsung atau lewat hub; setelah itu jalur langsung dan hub
  // ikut putus karena PC itu mati, atau programnya sudah berhenti.
  async 'sesi: PC itu tidur, dimatikan, atau FarGrip di sana ditutup, jendelanya langsung tertutup'(ctx) {
    const texts = {
      'pc dimatikan': 'PC itu dimatikan, jadi sesi berakhir.',
      'pc tidur': 'PC itu masuk mode tidur, jadi sesi berakhir. Bangunkan PC itu dulu untuk menyambung lagi.',
      'fargrip ditutup': 'FarGrip di PC itu ditutup, jadi sesi berakhir.',
    };
    await Promise.all(Object.keys(texts).flatMap((reason) => [['ctrl', {}], ['hub', {}], ['ctrl', { term: true }]].map(async ([via, opts]) => {
      const st = baseState();
      const { page, errors } = await openSession(ctx, st, { ticket: { id: '444555666', password: '', opts }, host: opts.term ? { channels: ['ctrl', 'term'] } : {}, clock: true });
      const tag = reason + ', ' + via + (opts.term ? ' (terminal)' : '');
      await advance(page, 1500);
      expect(await sessionUp(page), tag + ': sesi tiruan tidak tersambung');
      await page.evaluate(([v, why]) => {
        const m = { t: 'bye', reason: why }, pc = window.__pcs[0], ws = window.__ws[0];
        if (v === 'hub') ws.push(m); else pc.dcs.ctrl.push(m);
        ws.push({ t: 'bye', reason: 'host-offline' });
        pc.connectionState = 'failed'; if (pc.onconnectionstatechange) pc.onconnectionstatechange();
      }, [via, reason]);
      const closed = async () => (await posts(page)).some((m) => m && m.cmd === 'destroy');
      await page.clock.runFor(300);
      expect(await closed(), tag + ': jendela sesi tidak langsung ditutup');
      await page.clock.runFor(30000); // tiga percobaan sambung ulang (kalau salah terpicu) selesai dalam ±10 detik
      const ended = (await relays(page)).find((x) => x.name === 'ended');
      expect(ended && ended.args[0] === texts[reason], tag + ': pesan akhir salah: ' + JSON.stringify(ended));
      expect(await page.evaluate(() => window.__ws.length) === 1, tag + ': menyambung ulang ke PC itu');
      expect(errors.length === 0, tag + ': galat halaman: ' + errors.join(' | '));
    })));
  },

  // Shutdown dari jendela sesi ke PC yang FarGrip-nya versi lama: ia tidak mengabarkan bahwa Windows-nya dimatikan, jadi sambungan yang
  // putus sesudahnya langsung menutup jendelanya. Restart, dan putus tanpa Shutdown, tetap menyambung ulang.
  async 'sesi: Shutdown ke PC versi lama menutup jendelanya begitu sambungannya putus'(ctx) {
    await Promise.all([['shutdown', true, true], ['restart', true, false], ['shutdown', false, false], ['', true, false]].map(async ([act, yes, shut]) => {
      const st = baseState();
      const { page, errors } = await openSession(ctx, st, { ticket: { id: '444555666', password: '', opts: {} }, clock: true });
      const tag = (act || 'tanpa perintah') + (yes ? '' : ', dibatalkan');
      await advance(page, 1500);
      expect(await sessionUp(page), tag + ': sesi tiruan tidak tersambung');
      page.on('dialog', (d) => { if (yes) d.accept(); else d.dismiss(); });
      if (act) await page.$eval(`[data-power="${act}"]`, (b) => b.click());
      const sent = await page.evaluate(() => window.__pcs[0].dcs.ctrl.sent.filter((m) => m.t === 'power').map((m) => m.action).join());
      expect(sent === (act && yes ? act : ''), tag + ': terkirim ' + sent);
      await page.clock.runFor(8000); // hitungan mundurnya, lalu Windows berakhir
      await failPc(page);
      await page.clock.runFor(300);
      const closed = (await posts(page)).some((m) => m && m.cmd === 'destroy');
      expect(closed === shut, tag + ': jendelanya ' + (closed ? 'tertutup' : 'tidak tertutup'));
      if (!shut) { expect(/Menyambung ulang/.test(await page.textContent('#waiting')), tag + ': tidak menyambung ulang: ' + (await page.textContent('#waiting'))); return; }
      const ended = (await relays(page)).find((x) => x.name === 'ended');
      expect(ended && ended.args[0] === 'PC itu dimatikan, jadi sesi berakhir.', tag + ': pesan akhirnya ' + JSON.stringify(ended));
      expect(errors.length === 0, tag + ': galat halaman: ' + errors.join(' | '));
    }));
    // datanya berhenti tanpa kabar, sebelum browser menyebutnya putus
    const { page } = await openWatched(ctx);
    page.on('dialog', (d) => d.accept());
    await page.$eval('[data-power="shutdown"]', (b) => b.click());
    await netOf(page).die();
    await advance(page, 4000);
    const ended = (await relays(page)).find((x) => x.name === 'ended');
    expect(ended && ended.args[0] === 'PC itu dimatikan, jadi sesi berakhir.', 'putus tanpa kabar: ' + JSON.stringify(ended));
    expect((await netOf(page).dials()) === 1, 'PC yang dimatikan masih dihubungi lagi');
  },

  async 'sesi: diputus karena akses akunnya dicabut, tanpa sambung ulang'(ctx) {
    const st = baseState();
    const { page } = await openSession(ctx, st);
    await page.waitForTimeout(300);
    expect(await sessionUp(page), 'sesi tiruan tidak tersambung');
    await page.evaluate(() => window.__pcs[0].dcs.ctrl.push({ t: 'bye', reason: 'akses akun dicabut' }));
    await page.waitForTimeout(2500);
    const ended = (await relays(page)).find((x) => x.name === 'ended');
    expect(ended && /akses akun ke PC itu sudah dicabut/.test(ended.args[0]), 'pesan akhir salah: ' + JSON.stringify(ended));
    expect(await page.evaluate(() => window.__ws.length) === 1, 'menyambung ulang padahal aksesnya dicabut');
  },

  // No. 8: kegagalan ketahuan per tahap (belasan detik), bukan setelah 90 detik.
  async 'sambung: PC itu diam, gagal dalam 15 detik'(ctx) {
    const st = baseState();
    const { page } = await openSession(ctx, st, { host: { reply: false }, clock: true });
    await waitFor(page, () => dialing(page));
    await page.clock.runFor(16000);
    const s = (await relays(page)).find((x) => x.name === 'status' && x.args[1]);
    expect(s && /tidak menjawab/.test(s.args[0]), 'tidak ada pesan "tidak menjawab": ' + JSON.stringify(s));
    expect((await posts(page)).some((m) => m && m.cmd === 'destroy'), 'jendela sesi tidak ditutup');
  },

  async 'sambung: server tidak terjangkau, gagal dalam 10 detik'(ctx) {
    const st = baseState();
    const { page } = await openSession(ctx, st, { ticket: { id: '777888999', password: '' }, host: { open: false }, clock: true });
    await waitFor(page, () => dialing(page));
    await page.clock.runFor(11000);
    const s = (await relays(page)).find((x) => x.name === 'status' && x.args[1]);
    expect(s && /Server FarGrip tidak bisa dihubungi/.test(s.args[0]), 'pesan salah: ' + JSON.stringify(s));
  },

  async 'sambung: PC di LAN tidak terjangkau, pesannya tentang PC itu'(ctx) {
    const st = baseState();
    const { page } = await openSession(ctx, st, { host: { open: false }, clock: true });
    await waitFor(page, () => dialing(page));
    const at = await page.evaluate(() => Date.now()), find = async () => (await relays(page)).find((x) => x.name === 'status' && x.args[1]);
    // 5 detik langsung dan 5 detik lewat hub, ditambah jeda jawaban API tiruan
    while (!(await find()) && await page.evaluate((t) => Date.now() - t, at) < 13000) await advance(page, 500);
    const s = await find();
    expect(s && /PC itu tidak bisa dihubungi langsung.*firewall di PC itu mungkin memblokir FarGrip/.test(s.args[0]), 'pesan salah: ' + JSON.stringify(s));
  },

  // No. 20: memasang layanan bisa lama (mengunduh ffmpeg ±100 MB). Selama tahapnya bergerak, halaman terus menunggu
  // dan menampilkan tahap itu, bukan menyerah dengan "belum ada hasil" setelah ~40 detik.
  // Layanan selalu dipakai tanpa setelan. Pengaturan › Keamanan tidak lagi punya baris layanan dan
  // akses tanpa pengawasan; bila layanan belum terpasang / versi lama / tidak jalan, dasbor menawarkan pasang sekali.
  async 'layanan: pemberitahuan pasang di dasbor, tanpa setelan di Pengaturan'(ctx) {
    const banner = async (page) => ({ shown: await visible(page, '#svcBanner'), text: await page.textContent('#svcBannerText'),
      go: (await visible(page, '#svcBannerGo')) ? await page.textContent('#svcBannerGo') : '', later: await visible(page, '#svcBannerLater') });
    const open = async (service) => {
      const st = baseState();
      st.service = service;
      const { page } = await ctx.open(st);
      await page.waitForTimeout(300); // keadaan layanan dibaca saat dasbor mulai
      return { st, page };
    };
    // terpasang dan jalan (lewat installer): tidak ada pemberitahuan
    let { st, page } = await open({ installed: true, running: true, agent: true });
    let b = await banner(page);
    expect(!b.shown, 'pemberitahuan tampil padahal layanan aktif: ' + JSON.stringify(b));
    await page.click('#mainMenuBtn');
    await page.click('#mainMenu [data-go="set"]');
    await page.click('#vSet [data-tab="aman"]');
    expect(!(await page.$('#svcBtn')) && !(await page.$('#setUnatt')), 'baris layanan / akses tanpa pengawasan masih ada di Pengaturan');
    const aman = await page.$eval('#vSet', (v) => v.innerText);
    expect(!/Akses tanpa pengawasan|Layar kunci & UAC/.test(aman), 'Pengaturan masih menyebut setelan yang dihapus');
    const help = await page.textContent('#helpModal');
    expect(!/Akses tanpa pengawasan|Pengaturan › Keamanan/.test(help) && /pemberitahuan layanan di dasbor/.test(help), 'Bantuan masih menyebut setelan yang dihapus');
    // belum terpasang: Pasang (konfirmasi menyebut izin Administrator), Nanti menyembunyikan
    ({ st, page } = await open({ installed: false, running: false, agent: false }));
    await waitFor(page, () => visible(page, '#svcBanner'));
    b = await banner(page);
    expect(b.shown && /Pasang layanan FarGrip sekali/.test(b.text) && /Task Manager/.test(b.text) && b.go === 'Pasang' && b.later, 'belum terpasang: ' + JSON.stringify(b));
    await page.click('#svcBannerGo');
    await waitFor(page, () => visible(page, '#cfModal'));
    expect(/izin Administrator/.test(await page.textContent('#cfText')) && (await page.textContent('#cfGo')) === 'Pasang', 'konfirmasi: ' + (await page.textContent('#cfText')));
    await page.click('#cfModal [data-close]');
    await page.click('#svcBannerLater');
    expect(!(await visible(page, '#svcBanner')), '"Nanti" tidak menyembunyikan pemberitahuan');
    // beda versi (yang lama bisa aplikasinya) / tidak jalan / dipegang pengguna Windows lain
    ({ page } = await open({ installed: true, running: true, agent: true, stale: true }));
    await waitFor(page, () => visible(page, '#svcBanner'));
    b = await banner(page);
    expect(/beda versi/.test(b.text) && /Mulai ulang FarGrip/.test(b.text) && !/versi lama/.test(b.text) && b.go === 'Perbarui layanan', 'beda versi: ' + JSON.stringify(b));
    ({ page } = await open({ installed: true, running: false, agent: false }));
    await waitFor(page, () => visible(page, '#svcBanner'));
    b = await banner(page);
    expect(/tidak berjalan/.test(b.text) && b.go === 'Pasang ulang', 'tidak jalan: ' + JSON.stringify(b));
    // belum ada pemilik (dipasang alat penyebar aplikasi, atau dari versi yang sangat lama): dipasang ulang pengguna ini
    ({ page } = await open({ installed: true, running: true, agent: true, noOwner: true }));
    await waitFor(page, () => visible(page, '#svcBanner'));
    b = await banner(page);
    expect(/belum punya pemilik/.test(b.text) && b.go === 'Pasang ulang' && b.later, 'belum ada pemilik: ' + JSON.stringify(b));
    // identitas dari versi yang belum mengenal pemilik tetap dipakai di layar login: password lamanya masih berlaku di sana
    expect(/tidak bisa diremote, atau layar login-nya masih menerima password yang lama/.test(b.text), 'belum ada pemilik, tapi sudah ada identitasnya: ' + b.text);
    const cmd = '"C:\\Program Files\\FarGrip\\FarGrip.exe" service install -owner "PC-KERJA\\budi santoso"';
    ({ page } = await open({ installed: true, running: true, agent: true, otherOwner: true, ownerCmd: cmd }));
    await waitFor(page, () => visible(page, '#svcBanner'));
    b = await banner(page);
    expect(/pengguna Windows lain/.test(b.text) && /Administrator PC ini bisa memindahkannya/.test(b.text) && !b.go && !b.later, 'dipegang pengguna lain: ' + JSON.stringify(b));
    expect(b.text.includes(': ' + cmd + '. ') && /installer, menghapusnya lalu memasangnya lagi/.test(b.text), 'cara memindahkan pemiliknya: ' + b.text); // exe portable tidak bisa dihapus dari Windows
    // host.json rusak: pemiliknya pernah ada tapi tidak terbaca lagi, dan password yang lama pun tidak berlaku. Memasang ulang mencatatnya lagi
    ({ page } = await open({ installed: true, running: true, agent: true, damaged: true }));
    await waitFor(page, () => visible(page, '#svcBanner'));
    b = await banner(page);
    expect(/rusak/.test(b.text) && /PC ini tidak bisa diremote\. Pasang ulang/.test(b.text) && !/belum punya pemilik/.test(b.text) && b.go === 'Pasang ulang' && b.later, 'host.json rusak: ' + JSON.stringify(b));
  },

  async 'layanan: pemasangan lama ditunggu selama ada kemajuan'(ctx) {
    const st = baseState(), t = [];
    const svc = mockService(st, (n) => (n <= 40 // 40 x 1,5 detik: lewat batas lama (~40 detik)
      ? { installed: false, running: false, agent: false, progress: 'Mengunduh komponen video (ffmpeg, ±100 MB)… ' + n * 2 + '%' }
      : { installed: true, running: true, agent: true, result: 'ok' }));
    const { page } = await ctx.open(st, watchToasts(t));
    await askInstall(page, svc);
    await advance(page, 150000, () => t.includes('Layanan terpasang'));
    expect(svc.polls > 40, 'halaman berhenti bertanya ke layanan setelah ' + svc.polls + ' kali: ' + JSON.stringify(t.slice(-2)));
    expect(t.some((x) => /Mengunduh komponen video.*\d+%/.test(x)), 'tahap pemasangan tidak ditampilkan: ' + JSON.stringify(t));
    expect(!t.some((x) => /Belum ada/.test(x)), 'menyerah padahal pemasangan masih bergerak: ' + JSON.stringify(t.slice(-2)));
    expect(t[t.length - 1] === 'Layanan terpasang', 'hasil akhir tidak ditampilkan: ' + JSON.stringify(t.slice(-2)));
  },

  async 'layanan: pemasangan yang macet dilaporkan'(ctx) {
    const st = baseState(), t = [];
    const svc = mockService(st, () => ({ installed: false, running: false, agent: false, progress: 'Mengunduh komponen video (ffmpeg, ±100 MB)… 37%' }));
    const { page } = await ctx.open(st, watchToasts(t));
    await askInstall(page, svc);
    const stuck = () => t.some((x) => /tidak bergerak lagi sejak: Mengunduh komponen video.*37%/.test(x));
    await advance(page, 400000, stuck);
    expect(stuck(), 'macet tidak dilaporkan: ' + JSON.stringify(t.slice(-2)));
    // jeda diukur dengan jam halaman, dari tahap terakhir tampil sampai pemasangan dinyatakan macet: hitungan langkah
    // advance() tidak cocok untuk ini, karena jam halaman juga bisa maju di luar runFor (di CI terukur selisih ±3 detik)
    const log = await page.evaluate(() => window.__toastLog);
    const from = log.find((x) => /^Mengunduh komponen video.*37%/.test(x.text));
    const to = log.find((x) => /tidak bergerak lagi sejak/.test(x.text));
    const waited = to.at - from.at;
    expect(waited > 180000, 'menyerah terlalu cepat: ' + waited + ' ms (jam halaman) sejak tahap terakhir');
    // setelah menyerah, keadaan layanan dibaca sekali lagi dan tawaran pasangnya kembali; sesudah itu tidak ada lagi
    await waitFor(page, () => visible(page, '#svcBanner'));
    expect(await visible(page, '#svcBanner'), 'tawaran pasang tidak kembali setelah menyerah');
    const n = svc.polls;
    await advance(page, 10000);
    expect(svc.polls === n, 'masih terus bertanya setelah menyerah');
  },

  // Layanan yang terpasang tanpa pemilik tidak disebut berhasil: jalan keluarnya hanya ada di kabar ini.
  async 'layanan: pemasangan tanpa pemilik menyebut caranya'(ctx) {
    const st = baseState(), t = [];
    const why = 'layanan sudah jalan, tapi pemiliknya tidak bisa dicatat: tidak diketahui siapa pemakai PC ini. Cara mencatatnya: -owner "NAMA-PC\\nama"';
    const svc = mockService(st, () => ({ installed: true, running: true, agent: true, result: 'gagal: ' + why }));
    const { page } = await ctx.open(st, watchToasts(t));
    await askInstall(page, svc);
    await advance(page, 20000, () => t.some((x) => /^Gagal|^Layanan terpasang/.test(x)));
    expect(t[t.length - 1] === 'Gagal: ' + why, 'kabar pemasangan: ' + JSON.stringify(t));
  },

  // Pemasang tidak bisa menulis kabarnya bila folder log layanan sedang ditahan program lain: yang menentukan keadaan layanannya.
  // Layanan yang prosesnya masih sama, atau tetap tanpa pemilik, tidak disebut terpasang.
  async 'layanan: pemasang tidak memberi kabar'(ctx) {
    const none = { installed: false, running: false, agent: false, pid: 0 }, up = { installed: true, running: true, agent: true, pid: 200 };
    const old = Object.assign({}, up, { pid: 100 }), noOwner = Object.assign({}, old, { noOwner: true }), stale = Object.assign({}, old, { stale: true });
    const damaged = Object.assign({}, old, { damaged: true });
    for (const [what, before, after, want] of [
      ['baru dipasang', none, up, /^Layanan terpasang$/],
      ['tidak terpasang', none, none, /^Belum ada hasil\./],
      ['terpasang, tidak jalan', none, Object.assign({}, up, { running: false, agent: false, pid: 0 }), /^Belum ada hasil\./],
      ['terpasang, versi lain', none, Object.assign({}, up, { stale: true }), /^Belum ada hasil\./],
      ['pemiliknya sekarang tercatat', noOwner, up, /^Layanan terpasang$/],
      ['tanpa pemilik, tidak ada yang berubah', noOwner, noOwner, /^Belum ada hasil\./],
      // proses barunya mulai pada detik ke-30, dan penolakan sinkronnya baru ada 18 detik kemudian
      ['dipasang ulang, tetap tanpa pemilik', noOwner, (n) => (n <= 20 ? noOwner : Object.assign({}, up, { noOwner: n > 32 })), /^Belum ada hasil\./],
      ['host.json rusak, pemiliknya sekarang tercatat', damaged, up, /^Layanan terpasang$/],
      ['dipasang ulang, host.json tetap rusak', damaged, (n) => (n <= 20 ? damaged : Object.assign({}, up, { damaged: n > 32 })), /^Belum ada hasil\./],
      ['tanda beda versi hilang, tapi prosesnya sama', stale, old, /^Belum ada hasil\./],
      ['beda versi, sekarang diperbarui', stale, up, /^Layanan terpasang$/],
    ]) {
      const st = baseState(), t = [], now = (n) => (typeof after === 'function' ? after(n) : after);
      const svc = mockService(st, now, before);
      const { page } = await ctx.open(st, watchToasts(t));
      await askInstall(page, svc);
      const said = () => t.some((x) => /^Layanan terpasang|^Belum ada/.test(x));
      await advance(page, 80000, said);
      expect(want.test(t[t.length - 1]), what + ': ' + JSON.stringify(t));
      const log = await page.evaluate(() => window.__toastLog);
      expect(log[log.length - 1].at - log[0].at > 35000, what + ': menyimpulkan terlalu cepat');
      const s = now(svc.polls), trouble = !s.installed || !s.running || !!s.stale || !!s.noOwner || !!s.damaged;
      if (trouble) await waitFor(page, () => visible(page, '#svcBanner'));
      expect((await visible(page, '#svcBanner')) === trouble, what + ': pemberitahuan layanan di dasbor');
    }
  },

  // No. 17: password PC lain yang diingat tidak pernah tersimpan polos di localStorage.
  async 'password: simpanan lama dienkripsi dan tetap dipakai'(ctx) {
    const st = baseState();
    st.acct = { loggedIn: true, email: 'gilang@contoh.id', hasKey: false }; // daftar butuh akun; tanpa kunci akun = jalur password
    st.storage = { 'bd.devices': JSON.stringify([{ id: '444555666', name: 'PC-KANTOR', last: 1, quick: [], pw: 'rahasia-kantor' }]) };
    const { page } = await ctx.open(st);
    await waitFor(page, async () => (await stored(page))[0].pwEnc);
    const raw = await page.evaluate(() => localStorage.getItem('bd.devices'));
    expect(!raw.includes('rahasia-kantor'), 'password masih polos di localStorage: ' + raw);
    expect(JSON.parse(raw)[0].pwEnc, 'password tidak dienkripsi: ' + raw);
    await page.click('#preview');
    await waitFor(page, async () => (await posts(page)).some((m) => m && m.cmd === 'openSession'));
    expect(!(await visible(page, '#pwModal')), 'password tersimpan tidak dipakai');
    const open = (await posts(page)).filter((m) => m && m.cmd === 'openSession');
    expect(open.length === 1 && open[0].password === 'rahasia-kantor', 'sambungan tidak memakai password tersimpan: ' + JSON.stringify(open));
  },

  async 'password: diingat terenkripsi, dipakai lagi setelah aplikasi dibuka ulang'(ctx) {
    const st = baseState();
    st.acct = { loggedIn: true, email: 'gilang@contoh.id', hasKey: false }; // daftar butuh akun; tanpa kunci akun = jalur password
    const a = await ctx.open(st);
    await a.page.click('#preview');
    await a.page.fill('#pwInput', 'rahasia-kantor');
    expect(await a.page.isChecked('#pwRemember'), '"Ingat password" tidak tercentang');
    await a.page.click('#pwForm button[type=submit]');
    await a.page.evaluate(() => window.shell.relay('connected', '444555666', ['444555666', 'PC-KANTOR']));
    await waitFor(a.page, async () => (await stored(a.page)).some((x) => x.pwEnc));
    const raw = await a.page.evaluate(() => localStorage.getItem('bd.devices'));
    expect(!raw.includes('rahasia-kantor'), 'password tersimpan polos: ' + raw);
    expect(JSON.parse(raw).some((x) => x.id === '444555666' && x.pwEnc), 'password tidak diingat: ' + raw);
    // aplikasi dibuka lagi: password dibuka dari brankas, tidak ditanya lagi
    const st2 = baseState();
    st2.acct = st.acct;
    st2.storage = { 'bd.devices': raw };
    const b = await ctx.open(st2);
    await b.page.click('#preview');
    await waitFor(b.page, async () => (await posts(b.page)).some((m) => m && m.cmd === 'openSession') || (await visible(b.page, '#pwModal')));
    expect(!(await visible(b.page, '#pwModal')), 'ditanya password lagi');
    const open = (await posts(b.page)).filter((m) => m && m.cmd === 'openSession');
    expect(open.length === 1 && open[0].password === 'rahasia-kantor', 'password yang dibuka salah: ' + JSON.stringify(open));
  },

  async 'password: yang tidak bisa dibuka dilupakan'(ctx) {
    const st = baseState();
    st.acct = { loggedIn: true, email: 'gilang@contoh.id', hasKey: false }; // daftar butuh akun; tanpa kunci akun = jalur password
    st.storage = { 'bd.devices': JSON.stringify([{ id: '444555666', name: 'PC-KANTOR', last: 1, quick: [], pwEnc: 'dari-akun-windows-lain' }]) };
    const { page } = await ctx.open(st);
    await waitFor(page, async () => !(await stored(page))[0].pwEnc);
    await page.click('#preview');
    expect(await visible(page, '#pwModal'), 'password yang tidak terbaca tidak ditanyakan');
    const raw = await page.evaluate(() => localStorage.getItem('bd.devices'));
    expect(!JSON.parse(raw)[0].pwEnc, 'simpanan yang tidak terbaca tidak dilupakan: ' + raw);
  },

  // No. 22: mengunci PC yang layar kuncinya tidak terjangkau dari jauh membuat PC itu tidak bisa diremote lagi.
  async 'kunci: sesi memperingatkan sebelum mengunci PC tanpa layanan layar kunci'(ctx) {
    const st = baseState();
    const { page } = await openSession(ctx, st);
    await waitFor(page, () => sessionUp(page));
    const ctrl = () => page.evaluate(() => window.__pcs[0].dcs.ctrl.sent);
    await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), hostInfo('none'));
    const dialogs = [];
    let accept = false;
    page.on('dialog', (d) => { dialogs.push(d.message()); if (accept) d.accept(); else d.dismiss(); });
    await page.$eval('[data-power="lock"]', (b) => b.click());
    expect(dialogs.length === 1 && /Layanan layar kunci belum aktif di PC itu/.test(dialogs[0]), 'tidak ada peringatan: ' + JSON.stringify(dialogs));
    expect(!(await ctrl()).some((m) => m.t === 'power'), 'PC itu tetap dikunci walau dibatalkan');
    accept = true;
    await page.$eval('[data-power="lock"]', (b) => b.click());
    await waitFor(page, async () => (await ctrl()).some((m) => m.t === 'power'));
    expect((await ctrl()).some((m) => m.t === 'power' && m.action === 'lock'), 'tidak dikunci setelah disetujui');
    // Ctrl+Alt+Del juga hanya sampai lewat layanan itu; satu kalimat untuk semua keadaan yang menghalanginya
    await page.$eval('[data-combo="ControlLeft,AltLeft,Delete"]', (b) => b.click());
    const cad = await page.textContent('#toast');
    expect(/Ctrl\+Alt\+Del hanya sampai/.test(cad) && /aktif/.test(cad) && /versinya sama/.test(cad) && /Remote Desktop/.test(cad), 'Ctrl+Alt+Del yang tidak sampai: ' + cad);
    // layanannya terpasang tapi versi lain: yang lama bisa layanannya, bisa juga FarGrip yang belum dimulai ulang sesudah update
    await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), hostInfo('stale'));
    accept = false;
    for (const sel of ['[data-power="lock"]', '#secLock']) {
      await page.$eval(sel, (b) => b.click());
      const d = dialogs.pop();
      expect(/beda versi/.test(d) && /mulai ulang FarGrip/.test(d) && /perbarui layanannya/.test(d) && !/versi lama|tombol Pasang/.test(d), sel + ' dengan layanan versi lain: ' + d);
    }
    await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), hostInfo('other-session'));
    await page.$eval('[data-power="lock"]', (b) => b.click());
    const rdp = dialogs.pop();
    expect(/Remote Desktop/.test(rdp) && !/belum aktif|beda versi|tombol Pasang/.test(rdp), 'mengunci PC yang dipakai lewat Remote Desktop: ' + rdp);
    expect((await ctrl()).filter((m) => m.t === 'power' || m.t === 'lockafter').length === 1, 'PC itu tetap dikunci walau dibatalkan: ' + JSON.stringify(await ctrl()));
    // "Kunci setelah sesi" sudah menyala sejak sesi lain: diperingatkan saat tersambung, dengan sebab yang sama
    accept = true;
    await page.$eval('#secLock', (b) => b.click());
    for (const [state, why] of [['stale', /beda versi/], ['other-session', /Remote Desktop/], ['none', /belum aktif/]]) {
      await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), hostInfo(state));
      await waitFor(page, async () => why.test(await page.textContent('#toast')));
      const said = await page.textContent('#toast');
      expect(/^"Kunci setelah sesi" menyala/.test(said) && why.test(said), 'kunci setelah sesi, layanan ' + state + ': ' + said);
    }
  },

  // "Matikan layar": overlay hitam, dan monitornya dimatikan di PC itu. Hasilnya menyusul, dan yang ditulis hanya yang benar: monitor yang
  // tidak bisa dimatikan dari jauh disebut begitu, juga PC yang FarGrip-nya belum bisa.
  async 'privasi: "Matikan layar" menyebut monitor mana yang sungguh mati'(ctx) {
    const st = baseState();
    st.storage = { 'bd.hotkeys': JSON.stringify({ priv: 'Ctrl+Alt+KeyP' }) };
    const { page } = await openSession(ctx, st);
    await waitFor(page, () => sessionUp(page));
    await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), hostInfo('ok'));
    const push = (m) => page.evaluate((x) => { const l = window.__pcs; l[l.length - 1].dcs.ctrl.push(x); }, m);
    const reply = (m) => push({ t: 'privacy', ok: true, on: true, clicks: true, guard: true, ...m });
    const toast = async () => ((await visible(page, '#toast')) ? (await page.textContent('#toast')).trim() : '');
    const quiet = () => page.evaluate(() => { document.querySelector('#toast').hidden = true; });
    const badge = async () => ((await visible(page, '#privBadge')) ? (await page.textContent('#privBadge')).trim() : '');
    const marks = () => page.$$eval('#privGrid .priv-card.sel', (l) => l.map((b) => b.textContent.trim()).join(' | '));
    await page.click('#ccBtn');
    await page.click('#bSec');
    expect((await marks()) === 'Tidak ada' && await visible(page, '#privGrid [data-id="off"]'), '"Matikan layar" tidak terlihat di jendela Keamanan');
    if (process.env.BD_SHOT_DIR) await page.screenshot({ path: path.join(process.env.BD_SHOT_DIR, 'sesi-matikan-layar.png') });
    await page.click('#privGrid [data-id="off"]');
    expect((await marks()) === 'Matikan layar', 'yang diklik belum bertanda selagi PC itu ditunggu: ' + (await marks()));
    const [asked] = await privSent(page, 0);
    expect(JSON.stringify(asked) === '{"t":"privacy","on":true,"spec":{"bg":"#000000","fg":"#FFFFFF","title":"","sub":"","mono":false,"dark":true,"lang":"id","id":"off","keep":false}}', 'permintaannya: ' + JSON.stringify(asked));
    await quiet();
    await reply({ dark: true });
    expect((await toast()) === '' && (await badge()) === 'Layar PC remote digelapkan' && (await marks()) === 'Matikan layar', 'begitu diminta: ' + (await toast()) + ' / ' + (await badge()) + ' / ' + (await marks()));
    for (const [n, off, said, tag] of [ // yang berhasil cukup di lencananya
      [1, 1, '', 'Monitor PC remote dimatikan'],
      [2, 2, '', 'Monitor PC remote dimatikan'],
      [3, 1, '1 dari 3 monitor PC remote sudah mati. Sisanya tidak bisa dimatikan dari jauh, jadi hanya digelapkan.', 'Layar PC remote digelapkan'],
      [1, 0, 'Monitor PC remote tidak bisa dimatikan dari jauh, jadi hanya digelapkan.', 'Layar PC remote digelapkan'],
      [0, 0, 'Monitor PC remote tidak bisa dimatikan dari jauh, jadi hanya digelapkan.', 'Layar PC remote digelapkan'],
    ]) {
      await push({ t: 'privmon', n, off });
      expect((await toast()) === said && (await badge()) === tag, `${off} dari ${n}: ${await toast()} / ${await badge()}`);
      await quiet();
    }
    // hasilnya sampai sebelum jawabannya
    for (const [off, said, tag] of [[0, 'Monitor PC remote tidak bisa dimatikan dari jauh, jadi hanya digelapkan.', 'Layar PC remote digelapkan'], [1, '', 'Monitor PC remote dimatikan']]) {
      await page.evaluate(() => document.querySelector('#privGrid [data-id="off"]').click());
      await push({ t: 'privmon', n: 1, off });
      await quiet();
      await reply({ dark: true });
      expect((await toast()) === said && (await badge()) === tag, 'hasil yang mendahului: ' + (await toast()) + ' / ' + (await badge()));
    }
    // tersambung ulang: diminta lagi, dan pesannya tidak berulang
    await failPc(page);
    await waitFor(page, () => page.evaluate(() => window.__pcs.length > 1 && S.connected), 8000);
    await push(hostInfo('ok'));
    const [again] = await privSent(page, 1);
    expect(again && again.again === true && again.spec.dark === true, 'sesudah tersambung ulang: ' + JSON.stringify(again));
    await reply({ dark: true });
    await push({ t: 'privmon', n: 1, off: 0 });
    expect((await toast()) === '' && (await badge()) === 'Layar PC remote digelapkan', 'pesan sesudah tersambung ulang: ' + (await toast()) + ' / ' + (await badge()));
    // preset lain: kabar monitor yang terlambat tidak berpengaruh
    await page.evaluate(() => document.querySelector('#privGrid [data-id="black"]').click());
    await reply({});
    await push({ t: 'privmon', n: 1, off: 1 });
    expect((await toast()) === '' && (await badge()) === 'Layar PC remote digelapkan' && (await marks()) === 'Gelapkan layar', 'preset lain: ' + (await toast()) + ' / ' + (await badge()) + ' / ' + (await marks()));
    // FarGrip di PC itu versi lama: layarnya hanya digelapkan, dan sebabnya disebut
    await page.evaluate(() => document.querySelector('#privGrid [data-id="off"]').click());
    await reply({});
    expect((await toast()) === 'Layar PC remote digelapkan. Monitornya belum bisa dimatikan: FarGrip di sana versi lama. Perbarui dulu.'
      && (await badge()) === 'Layar PC remote digelapkan' && (await marks()) === 'Gelapkan layar', 'PC versi lama: ' + (await toast()) + ' / ' + (await badge()) + ' / ' + (await marks()));
    // tombol fungsinya mematikan, lalu memakai yang terakhir dipilih
    await page.keyboard.press('Control+Alt+KeyP');
    await reply({ on: false });
    expect(!(await badge()) && (await marks()) === 'Tidak ada', 'tombol fungsi tidak mematikannya: ' + (await badge()) + ' / ' + (await marks()));
    await page.keyboard.press('Control+Alt+KeyP');
    const last = (await privSent(page, 1)).pop();
    expect(last.on === true && last.spec.dark === true, 'tombol fungsi: ' + JSON.stringify(last));
  },

  // Monitor yang tidak menuruti perintahnya sendiri (layar laptop, DisplayPort): PC itu menyebut yang belum ada, dan layar virtualnya dipasang dari
  // sini dengan sekali klik. Sesudahnya monitornya langsung dimatikan.
  async 'privasi: layar virtual dipasang dari sesi supaya monitornya sungguh mati'(ctx) {
    const { page } = await openSession(ctx, baseState());
    await waitFor(page, () => sessionUp(page));
    const push = (m) => page.evaluate((x) => window.__pcs[0].dcs.ctrl.push(x), m);
    const setups = () => page.evaluate(() => window.__pcs[0].dcs.ctrl.sent.filter((m) => m.t === 'privsetup').length);
    const toast = async () => ((await visible(page, '#toast')) ? (await page.textContent('#toast')).trim() : '');
    const badge = async () => (await page.textContent('#privBadge')).trim();
    await push(hostInfo('ok'));
    const off = async () => { await page.$eval('#privGrid [data-id="off"]', (b) => b.click()); await push({ t: 'privacy', ok: true, on: true, clicks: true, guard: true, dark: true }); };
    await off();
    await push({ t: 'privmon', n: 1, off: 0, need: 'pasang' });
    expect((await toast()) === 'Monitor di PC itu baru digelapkan. Supaya sungguh mati, pasang layar virtual sekali di sana. Tidak perlu restart.Pasang' && (await badge()) === 'Layar PC remote digelapkan', 'belum terpasang: ' + (await toast()) + ' / ' + (await badge()));
    if (process.env.BD_SHOT_DIR) await page.screenshot({ path: path.join(process.env.BD_SHOT_DIR, 'sesi-pasang-layar-virtual.png') });
    await page.click('#toast button');
    expect((await setups()) === 1 && (await toast()) === 'Memasang layar virtual di PC remote…', 'sesudah Pasang: ' + (await setups()) + ' ' + (await toast()));
    await push({ t: 'privsetup', ok: true });
    await push({ t: 'privmon', n: 1, off: 1 });
    expect((await toast()) === '' && (await badge()) === 'Monitor PC remote dimatikan', 'sesudah mati: ' + (await toast()) + ' / ' + (await badge()));
    // gagal, dan sebabnya disebut
    await off();
    await push({ t: 'privmon', n: 2, off: 1, need: 'pasang' });
    await page.click('#toast button');
    await push({ t: 'privsetup', ok: false, err: 'PC ini bukan x64' });
    expect((await toast()) === 'Layar virtual tidak bisa dipasang: PC ini bukan x64', 'gagal: ' + (await toast()));
    // layanannya belum ada: tidak ada yang bisa dipasang dari sini
    await off();
    await push({ t: 'privmon', n: 1, off: 0, need: 'layanan' });
    expect(/^Monitor di PC itu hanya digelapkan\. Supaya sungguh mati, pasang dulu layanan FarGrip/.test(await toast()) && !(await page.$('#toast button')), 'tanpa layanan: ' + (await toast()));
    // Windows-nya terkunci: monitornya menyusul, tanpa pemberitahuan lagi
    await off();
    await push({ t: 'privmon', n: 1, off: 0, need: 'kunci' });
    expect((await toast()) === 'Windows di PC itu sedang terkunci. Monitornya dimatikan begitu kuncinya dibuka.' && (await badge()) === 'Layar PC remote digelapkan', 'terkunci: ' + (await toast()) + ' / ' + (await badge()));
    // dinyalakan lagi sendiri di awal sesi atau sesudah menyambung ulang: tidak ditawari berulang
    for (const why of ['again', 'last', 'kept']) {
      await page.evaluate((w) => { document.querySelector('#toast').hidden = true; S.privWhy = w; }, why);
      await push({ t: 'privmon', n: 1, off: 0, need: 'pasang' });
      expect((await toast()) === '', why + ', ditawari lagi: ' + (await toast()));
    }
    await page.evaluate(() => { S.privWhy = ''; setViewOnly(true); privSetup(); });
    expect((await setups()) === 2 && (await toast()) === 'Tidak bisa saat mode lihat saja', 'diminta dari sesi yang hanya melihat: ' + (await toast()));
  },

  // Jendela Keamanan: semuanya di satu tempat, dan tiap kartu langsung berlaku di PC itu. Yang ditolak kembali ke yang sungguh tampil di sana.
  // Permintaan "off" dari versi lama, yang menyuruh Windows mematikan layarnya, tidak pernah dikirim lagi.
  async 'privasi: kartu di jendela Keamanan langsung berlaku'(ctx) {
    const st = baseState();
    st.storage = { 'bd.cc': JSON.stringify({ privLast: 'off' }) };
    const { page } = await openSession(ctx, st);
    await waitFor(page, () => sessionUp(page));
    await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), hostInfo('ok'));
    const sent = () => privSent(page, 0);
    const reply = (m) => page.evaluate((x) => window.__pcs[0].dcs.ctrl.push(x), { t: 'privacy', ...m });
    const saved = () => page.evaluate(() => JSON.parse(localStorage.getItem('bd.cc')).privLast);
    const toastIs = async (re) => re.test(await page.textContent('#toast'));
    const picked = () => page.$$eval('#privGrid .priv-card', (l) => l.filter((b) => b.classList.contains('sel') && b.getAttribute('aria-selected') === 'true').map((b) => b.dataset.id).join());
    const biasa = JSON.stringify({ t: 'privacy', on: true, spec: { bg: '#0A2540', fg: '#8EE0FF', title: 'Layar privasi aktif.', sub: 'PC ini sedang dipakai secara pribadi.', mono: false, scene: 'aurora', lang: 'id', id: 'privacy', keep: false } });
    // satu klik dari Pusat Kontrol, tanpa submenu; isinya semua yang dulu tersebar di menu bertingkat
    await page.click('#ccBtn');
    await page.click('#bSec');
    expect(await visible(page, '#secModal') && !(await visible(page, '#ccMenu')) && !(await page.$('#ccMenu .cm-item #bSec')), 'jendela Keamanan tidak terbuka, atau menunya masih menutupi');
    const cards = await page.$$eval('#privGrid .priv-card', (l) => l.map((b) => b.textContent.trim()));
    expect(cards.slice(0, 5).join() === 'Tidak ada,Gelapkan layar,Matikan layar,Buat sendiri,Akuarium' && cards.pop() === 'Putih', 'kartunya: ' + cards.join());
    const rows = await page.$$eval('#secModal section:last-child > *', (l) => l.map((e) => (e.querySelector('select') ? e.firstChild.textContent : e.textContent).trim()).filter(Boolean));
    expect(rows.join(' | ') === 'Selama sesi | Bisukan PC remote | Putus otomatis saat idle | Setelah sesi selesai | Layar privasi | Kunci PC remote | Kembalikan suara PC remote', 'pilihannya: ' + rows.join(' | '));
    expect(/Ctrl\+Alt\+Shift\+F12/.test(await page.textContent('#secModal')) && (await picked()) === 'none', 'pintasan darurat tidak disebut, atau yang terpilih ' + (await picked()));
    if (process.env.BD_SHOT_DIR) await page.screenshot({ path: path.join(process.env.BD_SHOT_DIR, 'sesi-mode-privasi.png') });
    // ditolak: disebut di sana juga, dan pilihannya kembali
    await page.click('#privGrid [data-id="privacy"]');
    expect(JSON.stringify((await sent())[0]) === biasa && (await picked()) === 'privacy', 'permintaannya: ' + JSON.stringify(await sent()) + ' ' + (await picked()));
    await reply({ ok: false, on: false, err: 'uji' });
    expect(await toastIs(/tidak bisa dinyalakan: uji/) && (await page.textContent('#privErr')) === 'uji' && (await saved()) === 'off' && (await picked()) === 'none', 'penolakan tidak dikabarkan: ' + (await page.textContent('#toast')) + ' ' + (await picked()));
    // pratinjau: yang menyala di sana, atau yang terakhir dipakai
    await page.click('#privPrev');
    expect(await visible(page, '#privPreview') && (await page.$eval('#privPreview .pf', (e) => getComputedStyle(e).backgroundColor + e.children.length)) === 'rgb(0, 0, 0)0', 'pratinjau "Matikan layar", yang terakhir dipakai, tidak hitam seluruhnya');
    await page.keyboard.press('Escape');
    expect(!(await visible(page, '#privPreview')) && await visible(page, '#secModal'), 'Esc di pratinjau ikut menutup jendelanya');
    await page.click('#privGrid [data-id="privacy"]');
    expect((await sent()).length === 2 && JSON.stringify((await sent())[1]) === biasa && !(await page.textContent('#privErr')), 'dicoba lagi: ' + JSON.stringify(await sent()));
    await reply({ ok: true, on: true });
    expect(await visible(page, '#privBadge') && (await page.textContent('#privBadge')).trim() === 'Overlay privasi aktif' && await toastIs(/^Overlay privasi aktif/) && await visible(page, '#secModal'), 'overlay yang menyala tidak ditandai, atau jendelanya tertutup sendiri');
    // dibuka lagi: yang menyala langsung terlihat dan terpilih; "Tidak ada" memperlihatkan desktop PC itu dari gambar sesinya
    await page.keyboard.press('Escape');
    await page.evaluate(() => { const c = document.createElement('canvas'); c.width = 64; c.height = 36; const g = c.getContext('2d'); g.fillStyle = '#12a0ff'; g.fillRect(0, 0, 64, 36); window.__real = CanvasRenderingContext2D.prototype.drawImage;
      CanvasRenderingContext2D.prototype.drawImage = function (src, ...a) { return window.__real.call(this, src === video ? c : src, ...a); }; Object.defineProperty(video, 'videoWidth', { configurable: true, get: () => 64 }); });
    await page.click('#ccBtn');
    await page.click('#bSec');
    expect((await page.evaluate(() => document.activeElement.dataset.id)) === 'privacy', 'yang menyala tidak terpilih waktu dibuka lagi');
    expect((await page.$eval('#privGrid [data-id="none"] canvas', (c) => [...c.getContext('2d').getImageData(90, 50, 1, 1).data].join())) === '18,160,255,255', '"Tidak ada" tidak memperlihatkan desktopnya');
    await page.click('#privPrev');
    expect(/Layar privasi aktif/.test(await page.textContent('#privPreview')), 'pratinjau: ' + (await page.textContent('#privPreview')));
    await page.click('#privPreview');
    // PC itu tidak menyebut overlay-nya tembus klik: versi lama, jadi kliknya memang belum sampai
    expect(await toastIs(/klik dan scroll dari sini belum sampai; keyboard tetap jalan/), 'tidak diberi tahu bahwa klik belum sampai: ' + (await page.textContent('#toast')));
    expect((await saved()) === 'privacy', 'preset terakhir tersimpan: ' + (await saved()));
    // Tidak ada, lalu Gelapkan layar
    await page.evaluate(() => { document.querySelector('#toast').hidden = true; });
    await page.click('#privGrid [data-id="none"]');
    await reply({ ok: true, on: false });
    expect(!(await visible(page, '#privBadge')) && !(await visible(page, '#toast')), 'mode privasi tidak mati, atau diberitahukan: ' + (await page.textContent('#toast')));
    await page.click('#privGrid [data-id="black"]');
    await reply({ ok: true, on: true });
    expect((await picked()) === 'black' && (await saved()) === 'black', 'Gelapkan layar tidak ditandai menyala');
    // PC itu tidak menjawab: tandanya kembali ke yang sungguh tampil di sana
    await page.click('#privGrid [data-id="tv"]');
    expect((await picked()) === 'tv', 'yang diklik: ' + (await picked()));
    await waitFor(page, async () => (await picked()) === 'black', 8000);
    expect(await toastIs(/tidak menjawab perintah privasi/), 'tidak dijawab: ' + (await page.textContent('#toast')));
    const all = await sent();
    expect(all.length === 5 && JSON.stringify(all[3].spec) === '{"bg":"#000000","fg":"#FFFFFF","title":"","sub":"","mono":false,"lang":"id","id":"black","keep":false}', 'Gelapkan layar: ' + JSON.stringify(all));
    expect((await page.textContent('#privBadge')).trim() === 'Layar PC remote digelapkan', 'lencana: ' + (await page.textContent('#privBadge')));
    expect(!all.some((m) => m.spec && 'off' in m.spec), 'permintaan off masih dikirim: ' + JSON.stringify(all));
  },

  // Selama jendela Keamanan terbuka, keyboard-nya untuk PC ini: Enter dan Esc di sana tidak ikut tertekan di PC remote, juga Win dan Alt+Tab.
  // Jendelanya tertutup bersama sesinya, dan gambar desktop PC itu tidak tertinggal di halaman ini.
  async 'privasi: jendela Keamanan memegang keyboard, dan tertutup bersama sesinya'(ctx) {
    const { page } = await openSession(ctx, baseState());
    await waitFor(page, () => sessionUp(page));
    await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), hostInfo('ok'));
    const keys = () => page.evaluate(() => window.__pcs[0].dcs.input.sent.filter((m) => m[0] === 'k').map((m) => m.slice(1, 3).join(':')).join(' '));
    const hook = async () => (await posts(page)).filter((m) => m && m.cmd === 'capture').pop().on;
    expect((await hook()) === true, 'tombol sistem belum untuk PC remote di awal sesi');
    await page.keyboard.down('Shift'); // masih ditahan waktu jendelanya dibuka: dilepas di sana
    await page.click('#ccBtn');
    await page.click('#bSec');
    await page.keyboard.up('Shift');
    expect((await keys()) === 'ShiftLeft:1 ShiftLeft:0' && (await hook()) === false, 'waktu dibuka: ' + (await keys()) + ', tombol sistem ' + (await hook()));
    await page.keyboard.press('Tab');
    await page.keyboard.press('Enter');
    expect((await privSent(page, 0)).map((m) => m.spec.id).join() === 'black', 'Enter di kartu: ' + JSON.stringify(await privSent(page, 0)));
    await page.evaluate(() => window.__pcs[0].dcs.ctrl.push({ t: 'privacy', ok: true, on: true, clicks: true, guard: true }));
    await page.click('#privPrev');
    await page.keyboard.press('Escape');
    expect(!(await visible(page, '#privPreview')) && await visible(page, '#secModal'), 'Esc di pratinjau ikut menutup jendelanya');
    for (let i = 0; i < 3; i++) await page.keyboard.down('Escape'); // ditahan: ulangannya datang sesudah jendelanya tertutup
    await page.keyboard.up('Escape');
    expect(!(await visible(page, '#secModal')) && (await hook()) === true, 'Esc tidak menutupnya, atau tombol sistemnya tidak kembali');
    expect((await keys()) === 'ShiftLeft:1 ShiftLeft:0', 'tombol di jendela itu sampai ke PC remote: ' + (await keys()));
    await page.keyboard.press('a');
    expect((await keys()) === 'ShiftLeft:1 ShiftLeft:0 KeyA:1 KeyA:0', 'sesudah ditutup: ' + (await keys()));
    await page.keyboard.press('Escape'); // yang berikutnya untuk PC itu lagi, juga lepasnya
    expect((await keys()).endsWith('KeyA:0 Escape:1 Escape:0'), 'Esc sesudahnya: ' + (await keys()));
    for (const [how, close] of [['tombol ×', () => page.click('#secModal .sec-x')], ['klik di luarnya', () => page.mouse.click(4, 300)]]) {
      await page.click('#ccBtn');
      await page.click('#bSec');
      expect(await visible(page, '#secModal') && (await hook()) === false, how + ': dibuka lagi, tombol sistem ' + (await hook()));
      await close();
      expect(!(await visible(page, '#secModal')) && (await hook()) === true, how + ' tidak menutupnya, atau tombol sistemnya tidak kembali');
    }
    // sesinya berakhir selagi jendela dan pratinjaunya terbuka
    await page.evaluate(() => { const c = document.querySelector('#privGrid .self canvas').getContext('2d'); c.fillStyle = '#12a0ff'; c.fillRect(0, 0, 192, 108); document.querySelector('#bSec').click(); document.querySelector('#privPrev').click(); });
    expect(await visible(page, '#privPreview'), 'pratinjau tidak terbuka');
    await page.evaluate(() => document.querySelector('#bQuit').click());
    expect(!(await visible(page, '#privPreview')) && !(await visible(page, '#secModal')) && (await hook()) !== true, 'masih terbuka sesudah sesinya berakhir');
    expect((await page.$eval('#privGrid .self canvas', (c) => [...c.getContext('2d').getImageData(90, 50, 1, 1).data].join())) === '0,0,0,0', 'gambar desktop PC itu tertinggal');
  },

  // Tombol fungsi dijalankan di sini. Ctrl dan Alt-nya sering dilepas lebih dulu selagi hurufnya masih ditahan: ulangan hurufnya tidak
  // diteruskan, karena lepasnya juga tidak, dan tombolnya akan tersangkut di PC remote.
  async 'sesi: tombol fungsi yang ditahan tidak tersangkut di PC remote'(ctx) {
    const st = baseState();
    st.storage = { 'bd.hotkeys': JSON.stringify({ priv: 'Ctrl+Alt+KeyP' }) };
    const { page } = await openSession(ctx, st);
    await waitFor(page, () => sessionUp(page));
    await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), hostInfo('ok'));
    const held = () => page.evaluate(() => { const down = new Set(); for (const m of window.__pcs[0].dcs.input.sent) if (m[0] === 'k') down[m[2] ? 'add' : 'delete'](m[1]); return [...down].join(); });
    const p = () => page.evaluate(() => window.__pcs[0].dcs.input.sent.filter((m) => m[0] === 'k' && m[1] === 'KeyP').map((m) => m[2]).join());
    for (const k of ['Control', 'Alt', 'p', 'p']) await page.keyboard.down(k);
    for (const k of ['Alt', 'Control']) await page.keyboard.up(k);
    await page.keyboard.down('p'); // masih ditahan
    await page.keyboard.up('p');
    expect((await privSent(page, 0)).length === 1, 'tombol fungsinya jalan ' + (await privSent(page, 0)).length + ' kali');
    expect((await held()) === '' && (await p()) === '', 'tersangkut di PC remote: ' + (await held()) + ', P: ' + (await p()));
    await page.keyboard.press('p'); // sesudahnya huruf biasa lagi
    expect((await p()) === '1,0', 'P sesudahnya: ' + (await p()));
    // lepasnya terlewat karena jendela lain di depan: huruf yang sama sesudahnya tetap dilepas di sana
    await page.evaluate(() => { S.hkUp = 'KeyP'; });
    await page.keyboard.press('p');
    expect((await p()) === '1,0,1,0' && (await held()) === '', 'P sesudah lepas yang terlewat: ' + (await p()));
  },

  // Teks layar privasi ditulis dalam bahasa pengontrol, dan permintaannya menyebut bahasa itu (spec.lang) supaya PC itu menulis
  // petunjuk pintasannya dalam bahasa yang sama. Batas PC itu: judul 120 huruf, baris kedua 400 (privacy.go).
  async 'privasi: permintaan menyebut bahasa pengontrol'(ctx) {
    for (const [lang, title] of [[undefined, 'PC ini sedang diakses dari jauh.'], ['id', 'PC ini sedang diakses dari jauh.'], ['en', 'This PC is being accessed remotely.']]) {
      const st = baseState();
      if (lang) st.storage = { 'bd.lang': lang };
      const { page } = await openSession(ctx, st);
      await waitFor(page, () => sessionUp(page));
      await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), hostInfo('ok'));
      const ids = await page.evaluate(() => { PRIV.forEach((p) => privSend(true, p.id)); return PRIV.map((p) => p.id); });
      const sent = await privSent(page, 0), what = 'pilihan ' + lang + ': ';
      expect(sent.length === ids.length && sent.every((m) => m.spec.lang === (lang || 'id')), what + JSON.stringify(sent.map((m) => m.spec.lang)));
      expect(sent[ids.indexOf('accessed')].spec.title === title, what + JSON.stringify(sent[ids.indexOf('accessed')]));
      // begitu juga nama perangkat ini di dialog izin PC itu
      const names = await page.evaluate(() => ['(Windows NT 10.0; Win64; x64) Chrome/159.0.0.0 Edg/159.0.0.0', '(Linux; Android 15; Pixel; wv) Chrome/159.0.0.0'].map((ua) => browserName({ userAgent: 'Mozilla/5.0 ' + ua })).join());
      expect(names === (lang === 'en' ? 'Edge on Windows,App on Android' : 'Edge di Windows,Aplikasi di Android'), what + 'nama perangkat ' + names);
      expect(sent.every((m) => [...m.spec.title].length <= 120 && [...m.spec.sub].length <= 400), what + 'teks lebih panjang dari batas PC itu');
      await page.evaluate(() => privSend(false));
      expect(JSON.stringify((await privSent(page, 0)).pop()) === '{"t":"privacy","on":false}', what + 'mematikan: ' + JSON.stringify((await privSent(page, 0)).pop()));
    }
  },

  // Mode privasi dan bisukan tidak ada di PC itu: host SYSTEM yang terbaru pun tidak punya keduanya, jadi sebabnya bukan versi
  // lama. PC yang memang versi lama tetap disebut begitu.
  async 'keamanan: fitur yang tidak ada di PC itu disebut sebabnya'(ctx) {
    const { page } = await openSession(ctx, baseState());
    await waitFor(page, () => sessionUp(page));
    for (const [nama, info, sebab] of [
      ['host SYSTEM', { caps: ['secure'], system: true }, (f) => `FarGrip di PC itu belum dibuka oleh pengguna Windows-nya, jadi belum ada ${f}. Masuk ke Windows di PC itu, lalu buka FarGrip di sana.`],
      ['versi lama', { caps: ['secure'], system: false }, (f) => `PC remote masih memakai FarGrip versi lama, jadi belum ada ${f}. Salin versi terbaru ke PC itu.`],
      ['versi lama tanpa daftar fitur', { caps: undefined, system: undefined }, (f) => `PC remote masih memakai FarGrip versi lama, jadi belum ada ${f}. Salin versi terbaru ke PC itu.`],
    ]) {
      await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), Object.assign(hostInfo('ok'), info));
      for (const [sel, fitur] of [['#privGrid [data-id="black"]', 'mode privasi'], ['#secMute', 'bisukan PC remote']]) {
        await page.evaluate((s) => { document.querySelector('#toast').textContent = ''; document.querySelector(s).click(); }, sel);
        const t = await page.textContent('#toast');
        expect(t.includes(sebab(fitur)), `${nama}, ${sel}: ${t}`);
      }
    }
    const terkirim = await page.evaluate(() => window.__pcs[0].dcs.ctrl.sent.filter((m) => m.t === 'privacy' || m.t === 'hostmute'));
    expect(terkirim.length === 0, 'fitur yang tidak ada tetap diminta: ' + JSON.stringify(terkirim));
  },

  // Keadaan menurut jawaban PC itu: menyala (klik sampai, input di sana diblokir atau tidak), masih dipakai pengontrol lain,
  // ditolak beserta sebabnya, dan dimatikan orang di depan PC itu.
  async 'privasi: keadaan dan penolakan dari PC itu tampil apa adanya'(ctx) {
    const { page } = await openSession(ctx, baseState());
    await waitFor(page, () => sessionUp(page));
    await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), hostInfo('ok'));
    const reply = (m) => page.evaluate((x) => window.__pcs[0].dcs.ctrl.push(x), { t: 'privacy', ...m });
    const toast = async () => ((await visible(page, '#toast')) ? (await page.textContent('#toast')).trim() : '');
    const badge = async () => ((await visible(page, '#privBadge')) ? (await page.textContent('#privBadge')).trim() : '');
    const black = () => page.evaluate(() => { document.querySelector('#toast').hidden = true; document.querySelector('#privGrid [data-id="black"]').click(); });
    await black();
    await reply({ ok: true, on: true, clicks: true, guard: true });
    expect((await toast()) === '', 'menyala, diberitahukan padahal sudah ada lencananya: ' + (await toast()));
    expect((await badge()) === 'Layar PC remote digelapkan', 'lencana: ' + (await badge()));
    if (process.env.BD_SHOT_DIR) await page.screenshot({ path: path.join(process.env.BD_SHOT_DIR, 'sesi-gelapkan-layar.png') });
    await black();
    await reply({ ok: true, on: true, clicks: true, guard: false });
    expect((await toast()) === 'Layar PC remote digelapkan. Keyboard dan mouse di sana tidak diblokir.', 'input tidak diblokir: ' + (await toast()));
    // ganti preset ditolak: yang lama masih tampil di sana
    await page.evaluate(() => { document.querySelector('#bSec').click(); document.querySelector('#privGrid [data-id="afk"]').click(); });
    await reply({ ok: false, on: true, err: 'uji' });
    expect(/tidak bisa dinyalakan: uji$/.test(await toast()) && (await badge()) === 'Layar PC remote digelapkan', 'preset ditolak: ' + (await toast()) + ' / ' + (await badge()));
    await page.evaluate(() => document.querySelector('#privGrid [data-id="none"]').click());
    await reply({ ok: true, on: false, held: true });
    expect(/Pengontrol lain masih menyalakannya/.test(await toast()) && !(await badge()), 'masih dipakai pengontrol lain: ' + (await toast()));
    await black();
    await reply({ ok: false, on: false, err: 'Windows di PC itu terlalu lama' });
    expect((await toast()) === 'Mode privasi tidak bisa dinyalakan: Windows di PC itu terlalu lama' && !(await badge()), 'penolakan: ' + (await toast()));
    expect(await page.$eval('#privGrid [data-id="none"]', (b) => b.classList.contains('sel')), 'pilihannya tidak kembali ke Tidak ada');
    await black();
    await reply({ ok: true, on: true, clicks: true, guard: true });
    await reply({ ok: false, on: false, killed: true, err: 'Layar privasi dimatikan oleh orang di depan PC itu' });
    expect((await toast()) === 'Layar privasi dimatikan oleh orang di depan PC itu' && !(await badge()), 'dimatikan di sana: ' + (await toast()));
    // dicoba lagi oleh orangnya: PC itu menolak, sebabnya tampil, dan pengontrol tidak meminta lagi sendiri
    await black();
    const stopped = 'Orang di depan PC itu sudah mengakhiri mode privasi, jadi mode ini tidak bisa dinyalakan lagi selama sesi ini';
    await reply({ ok: false, on: false, err: stopped });
    expect((await toast()) === 'Mode privasi tidak bisa dinyalakan: ' + stopped && !(await badge()), 'penolakan setelah pintasan darurat: ' + (await toast()));
    expect(await page.$eval('#privGrid [data-id="none"]', (b) => b.classList.contains('sel')), 'pilihannya tidak kembali ke Tidak ada setelah pintasan darurat');
    if (process.env.BD_SHOT_DIR) await page.screenshot({ path: path.join(process.env.BD_SHOT_DIR, 'sesi-privasi-ditolak.png') });
    const asked = (await privSent(page, 0)).length;
    await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), hostInfo('ok'));
    expect((await privSent(page, 0)).length === asked, 'diminta lagi tanpa disuruh: ' + JSON.stringify(await privSent(page, 0)));
    await failPc(page); // tersambung ulang: tidak dinyalakan lagi
    await waitFor(page, () => page.evaluate(() => window.__pcs.length > 1 && S.connected), 8000);
    await page.evaluate((m) => window.__pcs[1].dcs.ctrl.push(m), hostInfo('ok'));
    expect((await privSent(page, 1)).length === 0, 'dinyalakan lagi padahal dimatikan di sana: ' + JSON.stringify(await privSent(page, 1)));
  },

  // Sambungan putus sebentar: tidak ada "matikan" ke PC itu, dan setelah tersambung lagi preset yang sama dipasang lagi
  // dengan kode pemilik yang sama. Sesi yang diakhiri dengan sengaja membuka layar PC itu dulu, baru pamit.
  async 'privasi: dipasang lagi setelah sambung ulang, dimatikan dulu saat sesi diakhiri'(ctx) {
    const { page } = await openSession(ctx, baseState());
    await waitFor(page, () => sessionUp(page));
    await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), hostInfo('ok'));
    await page.evaluate(() => document.querySelector('#privGrid [data-id="black"]').click());
    await page.evaluate(() => { window.__pcs[0].dcs.ctrl.push({ t: 'privacy', ok: true, on: true, clicks: true, guard: true }); setViewOnly(true); });
    await failPc(page);
    await waitFor(page, () => page.evaluate(() => window.__pcs.length > 1 && S.connected), 8000);
    expect(!(await visible(page, '#privBadge')), 'lencana tampil sebelum PC itu menjawab');
    for (let i = 0; i < 2; i++) await page.evaluate((m) => window.__pcs[1].dcs.ctrl.push(m), hostInfo('ok')); // info datang berulang
    const raw = (n) => page.evaluate((i) => window.__pcs[i].dcs.ctrl.sent.filter((m) => m.t === 'privacy' || m.t === 'bye'), n);
    const [first, second] = [(await raw(0)).filter((m) => m.t === 'privacy'), await raw(1)];
    expect(first.length === 1, 'dimatikan saat menyambung ulang: ' + JSON.stringify(first));
    expect(second.length === 1 && second[0].again === true && JSON.stringify(second[0].spec) === JSON.stringify(first[0].spec), 'tidak dipasang lagi: ' + JSON.stringify(second));
    expect(/^[0-9a-f]{32}$/.test(first[0].owner) && second[0].owner === first[0].owner, 'kode pemilik: ' + first[0].owner + ' / ' + second[0].owner);
    await page.evaluate(() => { document.querySelector('#toast').hidden = true; window.__pcs[1].dcs.ctrl.push({ t: 'privacy', ok: true, on: true, clicks: true, guard: true }); });
    expect(await visible(page, '#privBadge') && !(await visible(page, '#toast')), 'setelah tersambung ulang: ' + (await page.textContent('#toast')));
    await page.evaluate(() => document.querySelector('#bQuit').click());
    const end = (await raw(1)).slice(1).map((m) => m.t + (m.t === 'privacy' ? ':' + m.on : ''));
    expect(end.join() === 'privacy:false,bye', 'urutan saat diakhiri: ' + end.join());
    // putus selagi PC itu ditunggu, dan sesudahnya PC itu tidak bisa menyalakannya: tandanya tidak tertinggal di kartu yang diklik, juga
    // bila kabar dari PC itu sampai sebelum sambungannya disebut tersambung
    const q = (await openSession(ctx, baseState())).page;
    await waitFor(q, () => sessionUp(q));
    await q.evaluate((m) => { window.__pcs[0].dcs.ctrl.push(m); document.querySelector('#bSec').click(); document.querySelector('#privGrid [data-id="tv"]').click(); }, hostInfo('ok'));
    await q.evaluate((m) => {
      const was = new WeakMap();
      Object.defineProperty(RTCPeerConnection.prototype, 'onconnectionstatechange', { configurable: true, set(f) { was.set(this, f); },
        get() { return () => { if (this.connectionState === 'connected') this.dcs.ctrl.push(m); was.get(this)(); }; } });
    }, { ...hostInfo('ok'), caps: ['secure'], system: true });
    await failPc(q);
    await waitFor(q, () => q.evaluate(() => window.__pcs.length > 1 && S.connected), 8000);
    const left = await q.$$eval('#privGrid .priv-card.sel', (l) => l.map((b) => b.dataset.id).join());
    expect(left === 'none', 'tanda yang tertinggal sesudah sambungan putus: ' + left);
    // sama bila jendela sesinya yang ditutup (tombol ×, Alt+F4)
    const w = (await openSession(ctx, baseState())).page;
    await waitFor(w, () => sessionUp(w));
    await w.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), hostInfo('ok'));
    await w.evaluate(() => { document.querySelector('#privGrid [data-id="black"]').click(); window.__pcs[0].dcs.ctrl.push({ t: 'privacy', ok: true, on: true, clicks: true, guard: true }); window.__ctrl = window.__pcs[0].dcs.ctrl; bdApp.closing(); });
    const shut = await w.evaluate(() => window.__ctrl.sent.filter((m) => m.t === 'privacy' || m.t === 'bye').slice(1).map((m) => m.t + (m.t === 'privacy' ? ':' + m.on : '')).join());
    expect(shut === 'privacy:false,bye', 'urutan saat jendela sesi ditutup: ' + shut);
  },

  // Pilihan di jendela sesi diingat per PC di perangkat ini, dan dipasang lagi di sesi berikutnya: FarGrip di PC itu kembali ke bawaannya tiap kali
  // dimulai ulang. PC lain, penonton lain, dan setelan yang tidak dikenal PC versi lama tidak ikut berubah.
  async 'setelan per PC: sesi berikutnya dimulai dengan pilihan yang sama'(ctx) {
    const info = (set, more) => ({ ...hostInfo('ok'), monitors: [{ W: 1920, H: 1080, Primary: true }, { W: 1280, H: 1024 }],
      settings: { bitrate: 0, fps: 60, monitor: 0, drawCursor: false, maxWidth: 0, mode: '', ...set }, ...more });
    const open = async (storage, id = '444555666') => {
      const { page } = await openSession(ctx, Object.assign(baseState(), { storage }), { ticket: { id, password: '' } });
      await waitFor(page, () => sessionUp(page));
      return Object.assign(page, {
        push: (m) => page.evaluate((x) => { const l = window.__pcs; l[l.length - 1].dcs.ctrl.push(x); }, m),
        sent: (t) => page.evaluate((x) => { const l = window.__pcs; return l[l.length - 1].dcs.ctrl.sent.filter((m) => m.t === x); }, t),
        mem: () => page.evaluate(() => ({ ...localStorage })),
        state: () => page.evaluate(() => [document.querySelector('#audio').muted ? 'bisu' : 'bersuara', document.querySelector('#bSound').classList.contains('on') ? 'menyala' : 'mati',
          document.querySelector('#stats').hidden ? 'tanpa statistik' : 'statistik', document.querySelector('#secMute').checked ? 'PC bisu' : 'PC bersuara'].join(', ')),
      });
    };
    const chip = (page, box, text) => page.$$eval(box + ' .qchip', (l, t) => l.find((b) => b.textContent.startsWith(t)).click(), text);
    const plain = 'bersuara, menyala, tanpa statistik, PC bersuara', mine = 'bisu, mati, statistik, PC bisu';
    let p = await open({});
    await p.push(info());
    expect(!(await p.sent('settings')).length && !(await p.sent('hostmute')).length && (await p.state()) === plain, 'sesi pertama mengubah sesuatu: ' + JSON.stringify(await p.sent('settings')) + ' ' + (await p.state()));
    await chip(p, '#qcFps', '30');
    await p.push(info({ fps: 30 }));
    await chip(p, '#qcRes', '1280');
    await p.push(info({ fps: 30, maxWidth: 1280 }));
    await p.$$eval('#mScreen button', (l) => l[1].click());
    await p.push(info({ fps: 30, maxWidth: 1280, monitor: 1, bitrate: 20000 })); // bitrate-nya diganti penonton lain: bukan pilihan di sini
    for (const id of ['#secMute', '#bSound', '#bStats']) await p.$eval(id, (b) => b.click());
    expect((await p.state()) === mine, 'pilihannya tidak jalan: ' + (await p.state()));
    const mem = await p.mem();
    // FarGrip di sana baru dimulai ulang
    const want = { bitrate: 0, fps: 30, monitor: 1, drawCursor: false, maxWidth: 1280, mode: '' };
    const same = (got, exp) => JSON.stringify(Object.entries(got || {}).sort()) === JSON.stringify(Object.entries(exp).sort());
    p = await open(mem);
    await p.push(info());
    await p.push(info());
    let set = await p.sent('settings'), mute = await p.sent('hostmute');
    expect(set.length === 1 && same(set[0].settings, want), 'gambar di sesi berikutnya: ' + JSON.stringify(set));
    expect(mute.length === 1 && mute[0].on === true && (await p.state()) === mine, 'suara dan statistik di sesi berikutnya: ' + JSON.stringify(mute) + ' ' + (await p.state()));
    // tersambung ulang di jendela yang sama, juga ke FarGrip yang baru dimulai ulang
    await p.push(info(want));
    await failPc(p);
    await waitFor(p, () => p.evaluate(() => window.__pcs.length > 1 && S.connected), 8000);
    await p.push(info());
    set = await p.sent('settings');
    expect(set.length === 1 && same(set[0].settings, want) && (await p.state()) === mine, 'sesudah menyambung ulang: ' + JSON.stringify(set) + ' ' + (await p.state()));
    for (const [what, m, exp] of [
      ['PC itu masih memakainya', info(want), null],
      ['ada penonton lain', info({}, { viewers: 1 }), null],
      ['hanya boleh melihat', info({}, { viewOnly: true }), null],
      ['monitornya dicabut', info({}, { monitors: [{ W: 1920, H: 1080, Primary: true }] }), { ...want, monitor: 0 }],
      ['PC versi lama tanpa mode', info({ mode: undefined, bitrate: 5000 }), { bitrate: 0, fps: 30, monitor: 1, drawCursor: false, maxWidth: 1280 }],
    ]) {
      p = await open(mem);
      await p.push(m);
      set = await p.sent('settings');
      expect(exp ? set.length === 1 && same(set[0].settings, exp) : !set.length, what + ': ' + JSON.stringify(set));
      expect((await p.mem())['bd.pc.444555666'] === mem['bd.pc.444555666'], what + ': ingatannya berubah');
    }
    p = await open(mem, '777888999');
    await p.push(info({ fps: 144 }));
    expect(!(await p.sent('settings')).length && !(await p.sent('hostmute')).length && (await p.state()) === plain, 'PC lain ikut berubah: ' + JSON.stringify(await p.sent('settings')) + ' ' + (await p.state()));
    // yang belum pernah diganti orangnya pun kembali: sementara itu diganti dari perangkat lain
    p = await open(await p.mem(), '777888999');
    await p.push(info({ fps: 30 }));
    set = await p.sent('settings');
    expect(set.length === 1 && set[0].settings.fps === 144, 'diganti dari perangkat lain: ' + JSON.stringify(set));
  },

  // Layar penuh jendela aplikasi ikut diingat; Terminal tidak mengubahnya.
  async 'setelan per PC: layar penuh aplikasi'(ctx) {
    const full = async (page) => (await posts(page)).filter((m) => m && m.cmd === 'fullscreen').map((m) => m.on).join();
    const st = baseState();
    let { page } = await openSession(ctx, st);
    await waitFor(page, () => sessionUp(page));
    expect((await full(page)) === '', 'layar penuh tanpa diminta: ' + (await full(page)));
    await page.evaluate(() => bdApp.fullscreen(true));
    const mem = await page.evaluate(() => ({ ...localStorage }));
    ({ page } = await openSession(ctx, Object.assign(baseState(), { storage: mem })));
    await waitFor(page, () => sessionUp(page));
    expect((await full(page)) === 'true', 'sesi berikutnya: ' + (await full(page)));
    await page.evaluate(() => { bdApp.fullscreen(true); bdApp.fullscreen(false); });
    expect(JSON.parse((await page.evaluate(() => ({ ...localStorage })))['bd.pc.444555666']).full === false, 'keluar dari layar penuh tidak diingat');
  },

  // Tamu di browser tidak meninggalkan jejak di perangkat yang mungkin dipinjamnya: ingatannya berakhir bersama tabnya. Yang masuk akun disimpan.
  async 'setelan per PC: tamu di browser tidak meninggalkan jejak'(ctx) {
    for (const account of [false, true]) {
      const { page, connect } = await openTouch(ctx, { account });
      await connect();
      await page.evaluate(() => document.querySelector('#bSound').click());
      const at = await page.evaluate(() => [localStorage, sessionStorage].map((s) => Object.keys(s).filter((k) => k.startsWith('bd.pc.')).length).join());
      expect(at === (account ? '1,0' : '0,1'), (account ? 'dengan akun' : 'tamu') + ': tersimpan di ' + at);
    }
  },

  // Layar privasi yang menyala waktu PC itu terakhir ditinggal dinyalakan lagi di sesi berikutnya. Tidak bila sejak itu dimatikan dari perangkat
  // lain, atau dengan pintasan darurat di PC itu: di sana orangnya harus memintanya lagi.
  async 'privasi: menyala lagi di sesi berikutnya ke PC yang sama'(ctx) {
    const open = async (storage, more) => {
      const { page } = await openSession(ctx, Object.assign(baseState(), { storage }));
      await waitFor(page, () => sessionUp(page));
      const push = (m) => page.evaluate((x) => { const l = window.__pcs; l[l.length - 1].dcs.ctrl.push(x); }, m);
      await page.evaluate(() => { document.querySelector('#toast').hidden = true; });
      await push({ ...hostInfo('ok'), ...more });
      return Object.assign(page, { push, reply: (m) => push({ t: 'privacy', ok: true, on: true, clicks: true, guard: true, ...m }),
        toast: async () => ((await visible(page, '#toast')) ? (await page.textContent('#toast')).trim() : ''),
        badge: async () => ((await visible(page, '#privBadge')) ? (await page.textContent('#privBadge')).trim() : ''),
        priv: () => page.evaluate(() => JSON.parse(localStorage.getItem('bd.pc.444555666') || '{}').priv),
        mem: () => page.evaluate(() => ({ ...localStorage })) });
    };
    let p = await open({});
    expect(!(await privSent(p, 0)).length, 'menyala tanpa pernah diminta');
    await p.evaluate(() => { window.__ctrl = window.__pcs[0].dcs.ctrl; document.querySelector('#privGrid [data-id="black"]').click(); });
    await p.reply({ at: 5000 });
    const mem = await p.mem();
    await p.evaluate(() => document.querySelector('#bQuit').click());
    const end = await p.evaluate(() => window.__ctrl.sent.filter((m) => m.t === 'privacy').map(({ owner, ...m }) => m).pop());
    expect(JSON.stringify(end) === '{"t":"privacy","on":false,"end":true}', 'saat sesi diakhiri: ' + JSON.stringify(end));
    expect(JSON.stringify((await relays(p)).filter((r) => r.name === 'ended')) === '[{"name":"ended","args":["","",""]}]', 'kabar ke dasbor: ' + JSON.stringify(await relays(p)));
    expect((await p.priv()) === 'black', 'mengakhiri sesi dianggap mematikan layar privasi: ' + (await p.priv()));

    p = await open(mem, { privStop: 5000, privOff: 4000 }); // keduanya dari sebelum layarnya dinyalakan
    const [asked] = await privSent(p, 0);
    expect(asked && asked.on === true && asked.again === true && asked.spec.id === 'black', 'sesi berikutnya: ' + JSON.stringify(asked));
    await p.reply({ at: 6000 });
    expect((await p.toast()) === '' && (await p.badge()) === 'Layar PC remote digelapkan', 'cukup lencananya: ' + (await p.toast()) + ' / ' + (await p.badge()));
    if (process.env.BD_SHOT_DIR) await p.screenshot({ path: path.join(process.env.BD_SHOT_DIR, 'sesi-privasi-lagi.png') });
    await p.evaluate(() => document.querySelector('#privGrid [data-id="none"]').click());
    expect(JSON.stringify((await privSent(p, 0)).pop()) === '{"t":"privacy","on":false}', '"Tidak ada": ' + JSON.stringify((await privSent(p, 0)).pop()));
    await p.reply({ on: false });
    expect((await p.priv()) === '' && !(await p.badge()), 'masih diingat sesudah dimatikan: ' + (await p.priv()));

    p = await open(mem, { privOff: 9000 });
    expect(!(await privSent(p, 0)).length && (await p.toast()) === '' && (await p.priv()) === '', 'dimatikan dari perangkat lain: ' + JSON.stringify(await privSent(p, 0)) + ' ' + (await p.toast()));
    p = await open(mem, { privStop: 9000 });
    expect(!(await privSent(p, 0)).length && (await p.toast()) === 'Orang di PC itu mematikan layar privasinya, jadi tidak dinyalakan lagi sendiri.Nyalakan', 'dimatikan orang di sana: ' + JSON.stringify(await privSent(p, 0)) + ' ' + (await p.toast()));
    await p.click('#toast button');
    expect((await privSent(p, 0)).length === 1 && !(await privSent(p, 0))[0].again, 'tombol Nyalakan: ' + JSON.stringify(await privSent(p, 0)));
    p = await open(mem, { viewOnly: true });
    expect(!(await privSent(p, 0)).length && (await p.priv()) === 'black', 'diminta dari sesi yang hanya melihat');

    // PC itu masih di layar masuk Windows: belum bisa, dan disebut. Begitu FarGrip-nya terbuka, layarnya digelapkan.
    p = await open(mem, { caps: ['secure'], system: true });
    expect(!(await privSent(p, 0)).length && /^Mode privasi tidak menyala lagi/.test(await p.toast()), 'di layar masuk Windows: ' + (await p.toast()));
    await failPc(p);
    await waitFor(p, () => p.evaluate(() => window.__pcs.length > 1 && S.connected), 8000);
    await p.push(hostInfo('ok'));
    expect((await privSent(p, 1)).length === 1, 'sesudah masuk Windows: ' + JSON.stringify(await privSent(p, 1)));
    // dimatikan di sana selama sesi: tidak diingat lagi
    await p.reply({ at: 7000 });
    await p.push({ t: 'privacy', ok: false, on: false, killed: true, err: 'Layar privasi dimatikan oleh orang di depan PC itu' });
    expect((await p.priv()) === '', 'masih diingat padahal dimatikan di sana');
  },

  // "Setelah sesi selesai": layarnya terbuka lagi, atau dipegang PC itu, seterusnya atau sampai disentuh. Sesi berikutnya, juga dari
  // perangkat lain, menyebutnya dan bisa mematikannya. PC versi lama tidak bisa, dan pilihannya menyebut itu.
  async 'privasi: tetap menyala setelah sesi'(ctx) {
    const caps = [...hostInfo('ok').caps, 'privkeep', 'privtouch'], keep = 'keep', open_ = '';
    const open = async (storage, more) => {
      const { page } = await openSession(ctx, Object.assign(baseState(), { storage }));
      await waitFor(page, () => sessionUp(page));
      const push = (m) => page.evaluate((x) => { const l = window.__pcs; l[l.length - 1].dcs.ctrl.push(x); }, m);
      await page.evaluate(() => { document.querySelector('#toast').hidden = true; window.__ctrl = window.__pcs[0].dcs.ctrl; });
      await push({ ...hostInfo('ok'), caps, ...more });
      return Object.assign(page, { push, reply: (m) => push({ t: 'privacy', ok: true, on: true, clicks: true, guard: true, at: 5000, ...m }),
        toast: async () => ((await visible(page, '#toast')) ? (await page.textContent('#toast')).trim() : ''),
        badge: async () => ((await visible(page, '#privBadge')) ? (await page.textContent('#privBadge')).trim() : ''),
        after: () => page.$eval('#privAfter', (b) => b.value || 'buka'),
        pick: (v) => page.$eval('#privAfter', (b, x) => { b.value = x; b.dispatchEvent(new Event('change', { bubbles: true })); }, v),
        press: (id) => page.$eval(id, (b) => b.click()),
        quit: async () => { await page.evaluate(() => document.querySelector('#bQuit').click()); return [await page.evaluate(() => window.__ctrl.sent.filter((m) => m.t === 'privacy' || m.t === 'bye').pop().t + ' ' + window.__ctrl.sent.filter((m) => m.t === 'privacy' && !m.on).length), (await relays(page)).filter((r) => r.name === 'ended')[0].args[2]].join(); },
        mem: () => page.evaluate(() => ({ ...localStorage })) });
    };
    let p = await open({});
    expect((await p.after()) === 'buka', 'menyala tanpa diminta: ' + (await p.after()));
    await p.pick(keep);
    expect((await p.after()) === 'keep' && (await p.toast()) === '' && !(await privSent(p, 0)).length, 'dinyalakan sebelum layarnya gelap: ' + (await p.toast()));
    await p.press('#privGrid [data-id="off"]');
    await p.reply({ dark: true });
    await p.push({ t: 'privmon', n: 1, off: 1 });
    await p.pick(open_);
    await p.reply({ dark: true });
    expect((await p.toast()) === '' && (await p.badge()) === 'Monitor PC remote dimatikan' && (await p.after()) === 'buka', 'dimatikan selagi layarnya gelap: ' + (await p.toast()) + ' / ' + (await p.badge()));
    // dari dialognya, sampai disentuh
    await p.press('#bSec');
    await p.selectOption('#privAfter', 'touch');
    await p.reply({ dark: true });
    expect(/mengetik atau mengklik/.test(await p.textContent('#privAfterNote')), 'keterangannya: ' + (await p.textContent('#privAfterNote')));
    if (process.env.BD_SHOT_DIR) await p.screenshot({ path: path.join(process.env.BD_SHOT_DIR, 'sesi-overlay-dialog.png') });
    await p.keyboard.press('Escape');
    expect((await p.toast()) === '' && (await p.after()) === 'touch', 'sampai disentuh: ' + (await p.toast()) + ' / ' + (await p.after()));
    await p.pick(keep);
    await p.pick(keep); // sudah terpilih: tidak dikirim lagi
    await p.reply({ dark: true });
    expect((await p.toast()) === '' && (await p.after()) === 'keep', 'dinyalakan lagi: ' + (await p.toast()));
    const sent = (await privSent(p, 0)).map((m) => [m.spec.id, m.spec.keep, m.spec.touch, !!m.again].join());
    expect(sent.join(' ') === 'off,true,,false off,false,,true off,true,true,true off,true,,true', 'permintaannya: ' + sent.join(' '));
    const mem = await p.mem();
    expect((await p.quit()) === 'bye 0,keep', 'layarnya dibuka saat sesi selesai');
    // sama bila jendelanya yang ditutup
    p = await open(mem);
    await p.reply({ dark: true });
    await p.evaluate(() => bdApp.closing());
    expect(!(await p.evaluate(() => window.__ctrl.sent.some((m) => m.t === 'privacy' && !m.on))) && (await relays(p)).find((r) => r.name === 'ended').args[2] === 'keep', 'jendelanya ditutup: ' + JSON.stringify(await relays(p)));

    // sesi berikutnya dari perangkat lain, yang tidak mengingat apa-apa
    p = await open({}, { kept: 'kucing', keptTouch: true });
    let [asked] = await privSent(p, 0);
    expect(asked && asked.again === true && !asked.same && asked.spec.scene === 'kucing' && asked.spec.keep === true && asked.spec.touch === true && (await p.after()) === 'touch', 'dari perangkat lain, sampai disentuh: ' + JSON.stringify(asked));
    await p.reply();
    expect((await p.badge()) === 'Overlay privasi aktif' && (await p.quit()) === 'bye 0,touch', 'sampai disentuh: ' + (await p.badge()));
    p = await open({}, { kept: 'black' });
    [asked] = await privSent(p, 0);
    expect(asked && asked.again === true && asked.spec.id === 'black' && asked.spec.keep === true && asked.spec.touch === undefined && (await p.after()) === 'keep', 'dari perangkat lain: ' + JSON.stringify(asked));
    await p.reply();
    expect((await p.toast()) === '' && (await p.badge()) === 'Layar PC remote digelapkan', 'cukup lencananya: ' + (await p.toast()) + ' / ' + (await p.badge()));
    await p.press('#privGrid [data-id="none"]');
    await p.reply({ on: false });
    expect(!(await p.badge()) && (await p.quit()) === 'bye 1,', 'dimatikan dari sana: ' + (await p.badge()));
    // preset yang belum dikenal di sini tetap dipegang PC itu, dan bisa dimatikan
    p = await open({}, { kept: 'baru' });
    expect(!(await privSent(p, 0)).length && (await p.badge()) === 'Overlay privasi aktif', 'preset yang tidak dikenal: ' + (await p.badge()));
    await p.press('#privGrid [data-id="none"]');
    expect(JSON.stringify((await privSent(p, 0)).pop()) === '{"t":"privacy","on":false}', 'preset yang tidak dikenal tidak bisa dimatikan');

    // PC versi lama: layarnya dibuka seperti biasa
    p = await open(mem, { caps: hostInfo('ok').caps });
    await p.reply({ dark: true });
    expect((await p.after()) === 'buka', 'terpilih di PC versi lama: ' + (await p.after()));
    await p.pick(keep);
    expect((await p.toast()) === 'PC remote masih memakai FarGrip versi lama, jadi layar privasinya selalu terbuka lagi setelah sesi. Perbarui FarGrip di sana dulu.' && (await p.after()) === 'buka', 'PC versi lama: ' + (await p.toast()));
    expect((await p.quit()) === 'bye 1,', 'PC versi lama: layarnya tidak dibuka saat sesi selesai');
    // 2.0.8: bisa tetap menyala, belum bisa sampai disentuh
    p = await open({}, { caps: [...hostInfo('ok').caps, 'privkeep'] });
    await p.press('#bSec');
    await p.selectOption('#privAfter', 'touch');
    expect(/^PC remote masih memakai FarGrip versi lama, jadi layar privasinya belum bisa dibuka dengan menyentuh PC-nya/.test(await p.toast()) && (await p.after()) === 'buka', 'FarGrip 2.0.8 di sana: ' + (await p.toast()) + ' / ' + (await p.after()));

    // dasbor mengingatkannya
    const { page } = await ctx.open(baseState());
    await page.evaluate(() => window.shell.relay('ended', '444555666', ['', '', 'touch']));
    expect(/^Layar privasi di .+ tetap menyala sampai ada yang mengetik atau mengklik di sana\.$/.test((await page.textContent('#toast')).trim()), 'dasbor, sampai disentuh: ' + (await page.textContent('#toast')));
    await page.evaluate(() => window.shell.relay('ended', '444555666', ['', '', 'keep']));
    expect(/^Layar privasi di .+ tetap menyala\. Untuk mematikannya, masuk lagi ke PC itu lalu pilih "Tidak ada"\.$/.test((await page.textContent('#toast')).trim()), 'dasbor: ' + (await page.textContent('#toast')));
  },

  // Kartu overlay bergerak selama dialognya terbuka, dan pratinjaunya gambar yang sama dengan yang digambar PC itu (TestScenesMatch), selebar
  // layar ini. Yang meminta sedikit gerak mendapat gambar diam.
  async 'privasi: kartu overlay bergerak, pratinjaunya selebar layar'(ctx) {
    const { page } = await openSession(ctx, baseState());
    await waitFor(page, () => sessionUp(page));
    await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), hostInfo('ok'));
    const look = () => page.$$eval('#privGrid canvas[data-scene]', (l) => l.map((c) => c.toDataURL()));
    const drawn = () => page.evaluate(() => { const real = Pemandangan.paint; window.__paints = 0; if (!Pemandangan.real) { Pemandangan.real = real; Pemandangan.paint = (...a) => { window.__paints++; return real(...a); }; } });
    await drawn();
    await page.evaluate(() => document.querySelector('#bSec').click());
    const first = await look(), names = await page.$$eval('#privGrid .priv-card', (l) => l.map((b) => b.textContent.trim()));
    expect(first.length === 14 && new Set(first).size === 14, 'gambar kartunya: ' + first.length + ', berbeda ' + new Set(first).size);
    expect(names.slice(4, 7).join() === 'Akuarium,Hujan malam,Perapian' && names.every(Boolean), 'nama kartunya: ' + names.join());
    await waitFor(page, async () => (await look()).every((s, i) => s !== first[i] || i === 12 || i === 13)); // layar biru dan pembaruan: persennya naik pelan
    // pratinjau: kanvas selebar layar, tiap titik kotak bulat; kartunya berhenti digambar di belakangnya
    const yes = () => page.evaluate(() => window.__pcs[0].dcs.ctrl.push({ t: 'privacy', ok: true, on: true, clicks: true, guard: true }));
    await page.click('#privGrid [data-id="kucing"]');
    await yes();
    await page.click('#privPrev');
    const big = await page.$eval('#privPreview canvas', (c) => { const r = c.getBoundingClientRect(); return { dot: r.width / c.width, tall: r.height / c.height, over: [r.width - innerWidth, r.height - innerHeight], text: c.textContent, w: c.width }; });
    expect(big.dot === big.tall && Number.isInteger(big.dot * 100) && big.over.every((x) => x >= 0 && x < big.dot) && /Sst, lagi tidur/.test(big.text), 'pratinjaunya: ' + JSON.stringify(big));
    if (process.env.BD_SHOT_DIR) await page.screenshot({ path: path.join(process.env.BD_SHOT_DIR, 'sesi-overlay-pratinjau.png') });
    // pratinjau yang polos tidak menghentikan kartunya
    await page.click('#privPreview');
    await page.click('#privGrid [data-id="white"]');
    await yes();
    await page.click('#privPrev');
    await page.waitForTimeout(60);
    await page.click('#privPreview');
    const after = await look();
    await waitFor(page, async () => (await look())[0] !== after[0]);
    await page.keyboard.press('Escape');
    expect(!(await visible(page, '#privPreview')) && !(await visible(page, '#secModal')), 'Esc tidak menutupnya');
    await page.waitForTimeout(100);
    await page.evaluate(() => { window.__paints = 0; });
    await page.waitForTimeout(300);
    expect((await page.evaluate(() => window.__paints)) === 0, 'masih digambar sesudah dialognya ditutup');
    // "Jangan putar animasi": semuanya diam, juga di PC itu; hanya jamnya yang tetap berganti
    const others = () => page.$$eval('#privGrid .priv-card:not([data-id="jam"]) canvas[data-scene]', (l) => l.map((c) => c.toDataURL()).join());
    const calm = async (why) => {
      const a = await others(), clock = await page.$eval('#privGrid [data-id="jam"] canvas', (c) => c.toDataURL());
      await page.evaluate(() => { window.__paints = 0; });
      await waitFor(page, () => page.$eval('#privGrid [data-id="jam"] canvas', (c, was) => c.toDataURL() !== was, clock), 4000);
      const n = await page.evaluate(() => window.__paints);
      expect((await others()) === a && n > 0 && n < 5, why + ': digambar ' + n + ' kali, atau ada kartu yang bergerak');
    };
    await page.evaluate(() => document.querySelector('#bSec').click());
    await page.click('#privGrid [data-id="black"]');
    await yes();
    const before = (await privSent(page, 0)).length;
    expect(!(await page.isChecked('#privStill')), 'bawaannya animasinya diputar');
    await page.click('label:has(> .switch > #privStill)');
    await calm('dimatikan');
    if (process.env.BD_SHOT_DIR) await page.screenshot({ path: path.join(process.env.BD_SHOT_DIR, 'sesi-overlay-diam.png') });
    let sent = (await privSent(page, 0)).slice(before - 1);
    expect(sent.length === 1 && sent[0].spec.still === undefined, 'layar hitam dikirim lagi, atau disebut diam: ' + JSON.stringify(sent));
    await page.click('#privGrid [data-id="tv"]');
    await yes();
    await page.keyboard.press('Escape');
    await page.evaluate(() => document.querySelector('#bSec').click());
    expect(await page.isChecked('#privStill'), 'pilihannya tidak diingat');
    await page.click('label:has(> .switch > #privStill)');
    sent = (await privSent(page, 0)).slice(before - 1);
    expect(sent.length === 3 && sent[1].spec.still === true && sent[1].spec.scene === 'tv' && sent[2].spec.still === undefined && sent[2].again === true, 'permintaannya: ' + JSON.stringify(sent.slice(1)));
    const moving = await look();
    await waitFor(page, async () => (await look())[10] !== moving[10]); // TV-nya bergerak lagi
    await page.emulateMedia({ reducedMotion: 'reduce' });
    await page.waitForTimeout(100);
    await calm('sistemnya meminta sedikit gerak');
  },

  // Teks tiap overlay bawaan bisa diganti: pratinjaunya mengikuti ketikan, dan layar PC itu mengikuti sesudah orangnya berhenti mengetik. Emoji
  // digambar di sini, dan sampai di sana sebelum permintaannya.
  async 'privasi: teks overlay bisa diganti sendiri'(ctx) {
    const st = baseState();
    const { page } = await openSession(ctx, st);
    await waitFor(page, () => sessionUp(page));
    const info = { ...hostInfo('ok'), caps: [...hostInfo('ok').caps, 'privown'] };
    const push = (m) => page.evaluate((x) => window.__pcs[0].dcs.ctrl.push(x), m);
    const yes = (m) => push({ t: 'privacy', ok: true, on: true, clicks: true, guard: true, ...m });
    const wire = () => page.evaluate(() => window.__pcs[0].dcs.ctrl.sent.filter((m) => /^priv/.test(m.t)));
    const saved = () => page.evaluate(() => (JSON.parse(localStorage.getItem('bd.overlay')) || {}).text);
    const look = () => page.$eval('#ovView canvas', (c) => c.toDataURL());
    await push(info);
    await page.click('#ccBtn');
    await page.click('#bSec');
    // tanpa overlay yang menyala: yang terakhir dipakai, dan tidak ada yang dikirim
    await page.click('#privEdit');
    expect((await page.textContent('#ovName')) === 'Aurora' && (await page.textContent('#ovUse')) === 'Pakai' && !(await page.textContent('#ovLive')), 'tanpa overlay: ' + (await page.textContent('#ovName')));
    await page.click('#ovBack');
    expect(!(await wire()).length, 'membuka editornya menyalakan layarnya');
    await page.click('#privGrid [data-id="black"]');
    await yes();
    expect(await page.isDisabled('#privEdit') && (await page.getAttribute('#privEdit', 'title')) === 'Pilih overlay-nya dulu', '"Gelapkan layar" bisa diberi tulisan'); // sengaja: layar hitam ya layar hitam
    await page.click('#privGrid [data-id="kucing"]');
    await yes();
    const before = (await wire()).length;
    await page.click('#privEdit');
    expect((await page.textContent('#ovName')) === 'Kucing tidur' && !(await visible(page, '#secTitle')) && !(await visible(page, '#privGrid')) && (await page.inputValue('#ovTitle')) === 'Sst, lagi tidur.' && (await page.inputValue('#ovSub')) === 'Jangan dibangunkan, jangan diklik.', 'editornya: ' + (await page.textContent('#ovName')) + ' / ' + (await page.inputValue('#ovTitle')));
    expect(!(await visible(page, '#ovReset')) && !(await visible(page, '#ovOwn')) && !(await visible(page, '#ovDel')) && (await page.textContent('#ovLive')) === 'Tampil di PC remote' && (await page.textContent('#ovUse')) === 'Selesai', 'tombol yang tidak berlaku tampil, atau tidak disebut sedang tampil');
    const was = await look();
    await page.fill('#ovTitle', 'Balik jam 3 “ya” 😴');
    await page.focus('#ovSub');
    await page.keyboard.press('End');
    await page.keyboard.type(' Résumé');
    expect((await look()) !== was, 'pratinjaunya tidak berubah');
    expect((await page.evaluate(() => window.__pcs[0].dcs.input.sent.filter((m) => m[0] === 'k').length)) === 0, 'ketikannya sampai ke PC remote');
    await waitFor(page, async () => (await wire()).slice(before).some((m) => m.t === 'privacy'), 3000);
    const got = (await wire()).slice(before), last = got[got.length - 1], file = got.filter((m) => m.t === 'privpic');
    expect(last.spec.title === 'Balik jam 3 "ya" 😴' && last.spec.sub === 'Jangan dibangunkan, jangan diklik. Resume' && last.spec.marks === '😴' && last.spec.scene === 'kucing' && last.spec.id === 'kucing' && !last.again, 'permintaannya: ' + JSON.stringify(last));
    expect(file.length === 1 && got[0] === file[0] && file[0].id === last.spec.sheet && /^[0-9a-f]{16}$/.test(file[0].id) && Buffer.from(file[0].d, 'base64').length === 4536, 'gambar emojinya: ' + JSON.stringify(got.map((m) => m.t)));
    expect(new Set(Buffer.from(file[0].d, 'base64')).size > 8, 'emojinya tidak tergambar');
    expect((await saved()).kucing.title === 'Balik jam 3 “ya” 😴' && await visible(page, '#ovReset'), 'tidak tersimpan: ' + JSON.stringify(await saved()));
    await yes();
    // berhenti mengetik sesaat saja: satu permintaan, dan gambar emoji yang sudah sampai tidak dikirim lagi
    const n = (await wire()).length;
    await page.keyboard.type('!');
    await page.keyboard.type('!!');
    await page.keyboard.press('Escape'); // menutup editornya: yang belum terkirim dikirim sekarang
    await waitFor(page, async () => (await wire()).length > n, 2000);
    await page.waitForTimeout(700);
    const more = (await wire()).slice(n);
    expect(more.length === 1 && more[0].t === 'privacy' && more[0].spec.sub.endsWith('Resume!!!'), 'sesudah Esc: ' + JSON.stringify(more));
    expect(await visible(page, '#privGrid') && await visible(page, '#secTitle') && (await page.evaluate(() => document.activeElement.dataset.id)) === 'kucing', 'Esc tidak kembali ke kartunya');
    await yes();
    // pilihan lain berganti: tulisannya tetap ikut
    await page.click('label:has(> .switch > #privStill)');
    const kept = (await wire()).pop();
    expect(kept.again === true && !kept.same && kept.spec.still === true && kept.spec.sub.endsWith('Resume!!!') && kept.spec.sheet === last.spec.sheet, '"Jangan putar animasi": ' + JSON.stringify(kept));
    await yes();
    // teks bawaannya kembali
    await page.click('#privEdit');
    await page.click('#ovReset');
    expect((await page.inputValue('#ovTitle')) === 'Sst, lagi tidur.' && !(await visible(page, '#ovReset')) && !(await saved()).kucing, 'tidak kembali: ' + (await page.inputValue('#ovTitle')));
    await page.click('#ovUse');
    await waitFor(page, async () => (await wire()).pop().spec.title === 'Sst, lagi tidur.' && !(await wire()).pop().spec.marks, 2000);
    await yes();
    // tulisan yang dihapus sungguh hilang, juga di Terminal, yang hanya punya satu isian
    await page.click('#privGrid [data-id="terminal"]');
    await yes();
    await page.click('#privEdit');
    expect(!(await visible(page, '#ovTitle')) && (await page.textContent('#ovSubName')) === 'Teks' && /SYSTEM LOG/.test(await page.inputValue('#ovSub')), 'Terminal: ' + (await page.textContent('#ovSubName')));
    await page.fill('#ovSub', '');
    await page.click('#ovUse');
    await waitFor(page, async () => (await wire()).pop().spec.sub === '', 2000);
    await yes();
    // PC versi lama: emoji-nya dihapus dari tulisannya, tidak ada gambar yang dikirim, dan sebabnya disebut
    await push(hostInfo('ok'));
    await page.evaluate(() => { Overlay.setText('afk', { title: 'Ngopi ☕ dulu', sub: 'x' }); document.querySelector('#toast').hidden = true; });
    const k = (await wire()).length;
    await page.click('#privGrid [data-id="afk"]');
    await yes();
    const old = (await wire()).slice(k);
    expect(old.length === 1 && old[0].spec.title === 'Ngopi dulu' && !('marks' in old[0].spec) && /Ubahanmu tidak tampil seutuhnya/.test(await page.textContent('#toast')), 'PC versi lama: ' + JSON.stringify(old) + ' ' + (await page.textContent('#toast')));
  },

  // Overlay buatan sendiri: gambar atau warna, dengan teks. PC itu menerima gambar jadi, berpotong-potong, dan hanya yang belum dipegangnya.
  async 'privasi: overlay buatan sendiri'(ctx) {
    const st = baseState();
    const { page } = await openSession(ctx, st);
    await waitFor(page, () => sessionUp(page));
    const push = (m) => page.evaluate((x) => window.__pcs[0].dcs.ctrl.push(x), m);
    const yes = (m) => push({ t: 'privacy', ok: true, on: true, clicks: true, guard: true, ...m });
    const wire = () => page.evaluate(() => window.__pcs[0].dcs.ctrl.sent.filter((m) => /^priv/.test(m.t)));
    const ids = () => page.$$eval('#privGrid .priv-card', (l) => l.map((b) => b.dataset.id));
    const dot = (sel, x, y) => page.$eval(sel, (c, at) => [...c.getContext('2d').getImageData(c.width * at[0], c.height * at[1], 1, 1).data].slice(0, 3).join(), [x, y]);
    const files = (l) => { const out = {}; for (const m of l) if (m.t === 'privpic') (out[m.id] = out[m.id] || []).push(Buffer.from(m.d, 'base64')); return Object.fromEntries(Object.entries(out).map(([k, v]) => [k, Buffer.concat(v)])); };
    const pick = (el, v) => page.$eval(el, (e, x) => { e.value = x; e.dispatchEvent(new Event('input', { bubbles: true })); }, v);
    const stored = () => page.evaluate(async () => { const d = await new Promise((ok) => { const r = indexedDB.open('fargrip-overlay', 1); r.onupgradeneeded = () => r.result.createObjectStore('pic'); r.onsuccess = () => ok(r.result); }); const n = await new Promise((ok) => { const q = d.transaction('pic').objectStore('pic').getAllKeys(); q.onsuccess = () => ok(q.result.length); }); d.close(); return n; });
    page.on('dialog', (d) => d.accept());
    await push({ ...hostInfo('ok'), caps: [...hostInfo('ok').caps, 'privown'] });
    await page.click('#ccBtn');
    await page.click('#bSec');
    // dibuka lalu ditinggal: tidak ada kartu kosong, dan tidak ada yang dikirim
    await page.click('#privGrid [data-id="new"]');
    expect((await page.textContent('#ovName')) === 'Overlay buatanmu' && (await page.textContent('#ovUse')) === 'Pakai' && !(await visible(page, '#ovPicDel')) && !(await visible(page, '#ovFitRow')) && !(await visible(page, '#ovDel')), 'editor yang baru: ' + (await page.textContent('#ovName')));
    await page.click('#ovBack');
    expect((await ids()).length === 19 && !(await wire()).length, 'kartu kosong tertinggal: ' + (await ids()).join());
    // gambar, warna, dan teks
    await page.click('#privGrid [data-id="new"]');
    await page.setInputFiles('#ovFile', { name: 'catatan.txt', mimeType: 'text/plain', buffer: Buffer.from('bukan gambar') });
    await waitFor(page, async () => (await page.textContent('#ovErr')) === 'Gambar ini tidak bisa dibuka. Coba JPG atau PNG.');
    await page.setInputFiles('#ovFile', { name: 'latar.png', mimeType: 'image/png', buffer: await pngOf(ctx.browser, 2400, 1500, '#1ea05a') });
    await waitFor(page, () => visible(page, '#ovPicDel'), 8000);
    expect(!(await page.textContent('#ovErr')) && (await page.textContent('#ovPick')) === 'Ganti gambar', 'galatnya masih tampil');
    await waitFor(page, async () => { const [r, g, b] = (await dot('#ovView canvas', 0.02, 0.5)).split(',').map(Number); return Math.abs(r - 30) < 6 && Math.abs(g - 160) < 6 && Math.abs(b - 90) < 6; });
    await page.fill('#ovTitle', 'Lagi rapat');
    await page.fill('#ovSub', 'Sampai jam 3');
    await pick('#ovBg', '#112233');
    await pick('#ovFg', '#ffee00');
    await pick('#ovSize', 'l');
    await pick('#ovPos', 'top');
    await pick('#ovFit', '1'); // utuh: 2400 x 1500 di layar 16:9, sisanya warna latar
    expect((await dot('#ovView canvas', 0.01, 0.5)) === '17,34,51', 'warna latarnya tidak terlihat di sisi gambar yang utuh: ' + (await dot('#ovView canvas', 0.01, 0.5)));
    if (process.env.BD_SHOT_DIR) await page.screenshot({ path: path.join(process.env.BD_SHOT_DIR, 'sesi-overlay-sendiri.png') });
    expect(!(await wire()).length, 'dikirim sebelum dipakai');
    // layarnya ditutup sekarang juga, dengan warna dan tulisannya; gambarnya menyusul begitu jadi
    const quick = await page.evaluate(() => { document.querySelector('#ovUse').click(); return window.__pcs[0].dcs.ctrl.sent.filter((m) => /^priv/.test(m.t)); });
    expect(quick.length === 1 && quick[0].on === true && !quick[0].again && quick[0].spec.bg === '#112233' && quick[0].spec.title === 'Lagi rapat' && !quick[0].spec.pic && !quick[0].spec.layer, 'tidak langsung ditutup: ' + JSON.stringify(quick));
    await waitFor(page, async () => (await wire()).length === 2, 4000);
    const ask = (await wire())[1], sp = ask.spec, own = sp.id;
    expect(/^own-/.test(own) && own === quick[0].spec.id && sp.bg === '#112233' && sp.fg === '#ffee00' && sp.title === 'Lagi rapat' && sp.sub === 'Sampai jam 3' && sp.whole === true && !sp.scene && /^[0-9a-f]{16}$/.test(sp.pic) && /^[0-9a-f]{16}$/.test(sp.layer), 'permintaannya: ' + JSON.stringify(ask));
    await yes();
    expect((await ids()).indexOf(own) === 4 && (await page.textContent(`#privGrid [data-id="${own}"]`)).trim() === 'Lagi rapat' && await page.$eval(`#privGrid [data-id="${own}"]`, (b) => b.classList.contains('sel')), 'kartunya: ' + (await ids()).join());
    // PC itu menyebut yang belum dipegangnya
    await yes({ need: [sp.pic, sp.layer] });
    await waitFor(page, async () => Object.keys(files(await wire())).length === 2, 4000);
    await page.waitForTimeout(200);
    const f = files(await wire());
    expect(f[sp.pic][0] === 0xff && f[sp.pic][1] === 0xd8 && f[sp.layer].subarray(1, 4).toString() === 'PNG' && f[sp.layer].readUInt32BE(16) === 1920 && f[sp.layer].readUInt32BE(20) === 1080, 'berkasnya: ' + Object.values(f).map((b) => b.length + ' ' + b.subarray(0, 4).toString('hex')).join(', '));
    expect((await wire()).filter((m) => m.t === 'privpic').every((m) => m.i < m.n && m.d.length <= 44000), 'potongannya terlalu besar');
    await push({ t: 'privpic', id: sp.pic, ok: true });
    await push({ t: 'privpic', id: sp.layer, ok: false, err: 'gambarnya tidak bisa dibaca di PC itu' });
    expect((await page.textContent('#toast')) === 'Gambar overlay tidak bisa dipasang di PC remote: gambarnya tidak bisa dibaca di PC itu', 'penolakannya: ' + (await page.textContent('#toast')));
    // diubah selagi tampil: hanya tulisannya yang dikirim, dan lebih dulu dari permintaannya
    const n = (await wire()).length;
    await page.click('#privEdit');
    expect((await page.textContent('#ovUse')) === 'Selesai' && (await page.textContent('#ovLive')) === 'Tampil di PC remote', 'tidak disebut sedang tampil');
    await page.fill('#ovTitle', 'Lagi rapat lagi');
    await waitFor(page, async () => (await wire()).slice(n).some((m) => m.t === 'privacy'), 4000);
    const next = (await wire()).slice(n), sent = Object.keys(files(next)), end = next[next.length - 1];
    expect(end.t === 'privacy' && end.spec.pic === sp.pic && end.spec.layer !== sp.layer && sent.join() === end.spec.layer, 'yang dikirim: ' + JSON.stringify(next.map((m) => m.t + ' ' + (m.id || m.spec.layer))));
    await yes();
    await page.click('#ovUse');
    // dua kartu diklik beruntun: hanya yang terakhir yang diminta
    const k = (await wire()).length;
    await page.evaluate((id) => { Overlay.put({ ...Overlay.get(id), title: 'baru' }); document.querySelector(`#privGrid [data-id="${id}"]`).click(); document.querySelector('#privGrid [data-id="black"]').click(); }, own);
    await page.waitForTimeout(500);
    expect((await wire()).slice(k).map((m) => m.spec && m.spec.id).join() === 'black', 'diminta: ' + (await wire()).slice(k).map((m) => m.spec && m.spec.id).join());
    await yes();
    // foto besar di HP yang lambat: editornya ditutup, atau overlay-nya sudah dipakai, sebelum gambarnya siap. Gambarnya menyusul
    await page.evaluate(() => { const real = Overlay.shrink; Overlay.shrink = async (f) => { await new Promise((r) => { window.__go = r; }); return real(f); }; });
    const photo = { name: 'foto.png', mimeType: 'image/png', buffer: await pngOf(ctx.browser, 640, 360, '#c81e1e') };
    await page.click('#privGrid [data-id="new"]');
    await page.setInputFiles('#ovFile', photo);
    await page.fill('#ovTitle', 'Foto');
    expect(await page.isDisabled('#ovPick') && (await page.textContent('#ovPick')) === 'Menyiapkan…', 'selagi disiapkan: ' + (await page.textContent('#ovPick')));
    const m = (await wire()).length;
    await page.click('#ovUse');
    await waitFor(page, async () => (await wire()).length === m + 2); // warnanya, lalu tulisannya
    await yes();
    await yes();
    await page.evaluate(() => window.__go());
    await waitFor(page, async () => /^[0-9a-f]{16}$/.test((await wire()).pop().spec?.pic || ''), 4000);
    const after = (await wire()).slice(m), late = after[0].spec.id, shot = after[after.length - 1];
    expect(after.filter((x) => x.t === 'privacy').length === 3 && !after[0].spec.pic && !after[1].spec.pic && shot.spec.id === late && after[after.length - 2].t === 'privpic' && after[after.length - 2].id === shot.spec.pic, 'fotonya menyusul: ' + JSON.stringify(after.map((x) => x.t + ' ' + (x.id || x.spec.pic || ''))));
    await yes();
    await waitFor(page, async () => { const [r, g] = (await dot(`#privGrid [data-id="${late}"] canvas`, 0.5, 0.9)).split(',').map(Number); return Math.abs(r - 200) < 8 && Math.abs(g - 30) < 8; });
    await page.click('#privGrid [data-id="black"]');
    await yes();
    await page.click('#privGrid [data-id="new"]');
    await page.setInputFiles('#ovFile', photo);
    await page.click('#ovBack'); // tanpa teks, dan belum tersimpan
    const l0 = (await wire()).length;
    await page.evaluate(() => window.__go());
    await waitFor(page, async () => (await ids()).filter((x) => x.startsWith('own-')).length === 3);
    expect((await wire()).length === l0, 'dikirim padahal tidak dipakai');
    await page.evaluate((id) => { for (const o of Overlay.own()) if (o.id !== id) Overlay.drop(o.id); privCards(); renderPriv(); }, own);
    // editornya dibuka lagi selagi fotonya disiapkan: fotonya tetap masuk, dan ketikan berikutnya tidak membuangnya
    await page.evaluate((id) => ovOpen(privOf(id)), own);
    const oldPic = await page.evaluate((id) => Overlay.get(id).pic, own);
    await page.setInputFiles('#ovFile', photo);
    await page.click('#ovBack');
    await page.evaluate((id) => ovOpen(privOf(id)), own);
    await page.evaluate(() => window.__go());
    await waitFor(page, () => page.evaluate(([id, was]) => Overlay.get(id).pic !== was, [own, oldPic]));
    await page.fill('#ovTitle', 'Lagi rapat');
    expect(await page.evaluate(([id, was]) => { const p = Overlay.get(id).pic; return !!p && p !== was; }, [own, oldPic]), 'fotonya hilang sesudah editornya dibuka lagi');
    await page.click('#ovBack');
    // tertinggal di perangkat ini, dengan gambarnya, dan dihapus bersama gambarnya
    await waitFor(page, async () => (await stored()) === 1); // gambar kedua overlay yang dihapus ikut terhapus
    await page.evaluate(() => { document.querySelector('#privGrid').textContent = ''; renderPriv(); });
    await waitFor(page, async () => { const [r, g] = (await dot(`#privGrid [data-id="${own}"] canvas`, 0.5, 0.9)).split(',').map(Number); return Math.abs(r - 200) < 8 && Math.abs(g - 30) < 8; });
    // dihapus selagi tampil di sana: layarnya diganti hitam, tidak pernah dibuka
    await page.click(`#privGrid [data-id="${own}"]`);
    await yes();
    await page.click('#privEdit');
    const d = (await wire()).length;
    await page.click('#ovDel');
    expect(!(await ids()).includes(own) && await visible(page, '#privGrid'), 'kartunya tidak hilang: ' + (await ids()).join());
    await page.waitForTimeout(600);
    expect((await wire()).slice(d).map((x) => (x.spec ? x.spec.id : x.t + x.on)).join() === 'black', 'sesudah dihapus: ' + JSON.stringify((await wire()).slice(d)));
    await yes();
    await waitFor(page, async () => (await stored()) === 0);
    // yang tidak sedang tampil: Tidak ada, lalu Sesuaikan
    await page.click('#privGrid [data-id="new"]');
    await page.fill('#ovTitle', 'Sebentar');
    await page.click('#ovUse');
    await yes();
    await page.click('#privGrid [data-id="none"]');
    await push({ t: 'privacy', ok: true, on: false });
    await page.click('#privEdit');
    expect((await page.inputValue('#ovTitle')) === 'Sebentar' && (await page.textContent('#ovUse')) === 'Pakai', 'yang terakhir dipakai tidak terbuka: ' + (await page.textContent('#ovName')));
    const z = (await wire()).length;
    await page.click('#ovDel');
    await page.waitForTimeout(100);
    expect((await wire()).length === z && !(await ids()).some((x) => x.startsWith('own-')), 'menghapusnya mengirim sesuatu ke PC itu');
  },

  // Ubahan yang terlambat: layar yang baru saja dimatikan tidak menyala lagi karena ketikan terakhir, dan gambar overlay yang sudah ditinggalkan tidak
  // menahan yang berikutnya di jaringan yang lambat.
  async 'privasi: ubahan overlay yang terlambat'(ctx) {
    const st = baseState();
    st.storage = { 'bd.hotkeys': JSON.stringify({ priv: 'Ctrl+Alt+KeyP' }) };
    const { page } = await openSession(ctx, st);
    await waitFor(page, () => sessionUp(page));
    const push = (m) => page.evaluate((x) => window.__pcs[0].dcs.ctrl.push(x), m);
    const yes = (m) => push({ t: 'privacy', ok: true, on: true, clicks: true, guard: true, ...m });
    const wire = () => page.evaluate(() => window.__pcs[0].dcs.ctrl.sent.filter((m) => /^priv/.test(m.t)));
    const slow = (n) => page.evaluate((x) => Object.defineProperty(window.__pcs[0].dcs.ctrl, 'bufferedAmount', { configurable: true, writable: true, value: x }), n);
    await push({ ...hostInfo('ok'), caps: [...hostInfo('ok').caps, 'privown'] });
    await page.evaluate(() => { document.querySelector('#bSec').click(); document.querySelector('#privGrid [data-id="kucing"]').click(); });
    await yes();
    await page.click('#privEdit');
    await page.fill('#ovTitle', 'Terlambat');
    await page.evaluate(() => privSend(false)); // tombol fungsinya
    await page.waitForTimeout(700); // PC itu belum menjawab
    expect(JSON.stringify((await wire()).pop()) === '{"t":"privacy","owner":' + JSON.stringify(await page.evaluate(() => S.privOwner)) + ',"on":false}', 'menyala lagi: ' + JSON.stringify((await wire()).pop()));
    await push({ t: 'privacy', ok: true, on: false });
    expect((await page.textContent('#ovUse')) === 'Pakai' && !(await page.textContent('#ovLive')), 'masih disebut sedang tampil');
    // PC itu mengakhirinya selagi editornya terbuka: ubahannya tetap tersimpan, dan tidak ada yang dikirim
    await page.click('#ovUse');
    await yes();
    await page.click('#privEdit');
    await push({ t: 'privacy', ok: false, on: false, killed: true, err: 'Layar privasi dimatikan oleh orang di depan PC itu' });
    const n = (await wire()).length;
    await page.fill('#ovTitle', 'Sesudahnya');
    await page.waitForTimeout(700);
    expect((await wire()).length === n && (await page.evaluate(() => Overlay.text('kucing').title)) === 'Sesudahnya', 'dikirim sesudah diakhiri di sana: ' + JSON.stringify((await wire()).slice(n)));
    await page.click('#ovBack');
    // gambar yang masih menunggu giliran ditinggalkan begitu overlay lain dipilih
    await page.evaluate(() => { Overlay.setText('tv', { title: 'Satu 😴', sub: '' }); Overlay.setText('jam', { title: 'Dua 🔥', sub: '' }); });
    await page.click('#privGrid [data-id="tv"]');
    const one = (await wire()).pop().spec.sheet;
    await slow(1e6);
    await yes({ need: [one] });
    await page.click('#privGrid [data-id="jam"]');
    const two = (await wire()).pop().spec.sheet;
    await yes({ need: [two] });
    await slow(0);
    await waitFor(page, async () => (await wire()).some((m) => m.t === 'privpic'));
    await page.waitForTimeout(100);
    const sent = (await wire()).filter((m) => m.t === 'privpic').map((m) => m.id);
    expect(one !== two && sent.join() === two, 'gambar yang dikirim: ' + sent.join() + ', harusnya hanya ' + two);
    // foto di jaringan yang lambat: diminta berkali-kali dan teksnya terus diganti, tetapi dikirim sekali saja
    const starts = async (id) => (await wire()).filter((m) => m.t === 'privpic' && m.id === id && m.i === 0).length;
    const last = async () => (await wire()).filter((m) => m.t === 'privacy').pop();
    await page.click('#privGrid [data-id="new"]');
    await page.setInputFiles('#ovFile', { name: 'foto.png', mimeType: 'image/png', buffer: await pngOf(ctx.browser, 1200, 800, '#1ea05a') });
    await waitFor(page, () => visible(page, '#ovPicDel'), 8000);
    await page.fill('#ovTitle', 'Satu');
    await page.click('#ovUse');
    await waitFor(page, async () => !!(await last()).spec.pic, 4000);
    const { pic, layer } = (await last()).spec;
    await slow(1e6);
    await yes({ need: [pic, layer] });
    await yes({ need: [pic, layer] });
    await page.click('#privEdit');
    await page.fill('#ovTitle', 'Dua');
    await page.waitForTimeout(700);
    await page.evaluate(() => { const a = document.querySelector('#privAfter'); a.value = 'keep'; }); // pilihan lain selagi ubahannya belum terkirim: keduanya sampai
    await page.evaluate(() => { S.info.caps.push('privkeep'); setPrivAfter('keep'); });
    await page.fill('#ovTitle', 'Tiga');
    await page.waitForTimeout(700);
    await slow(0);
    await waitFor(page, async () => { const a = await last(); return a.spec.title === 'Tiga' && !!a.spec.layer; }, 5000);
    const end = (await last()).spec;
    expect(end.pic === pic && end.layer !== layer && end.keep === true && !(await last()).same, 'yang terakhir: ' + JSON.stringify(await last()));
    expect((await starts(pic)) === 1 && (await starts(end.layer)) === 1 && (await starts(layer)) === 0, 'foto dikirim ' + (await starts(pic)) + ' kali, tulisan terakhir ' + (await starts(end.layer)) + ', tulisan yang sudah diganti ' + (await starts(layer)));
    await push({ t: 'privpic', id: pic, ok: true });
    await push({ t: 'privpic', id: end.layer, ok: true });
    await yes({ need: [pic] }); // dibuang PC itu sesudah sampai: dikirim lagi
    await waitFor(page, async () => (await starts(pic)) === 2);
    // diakhiri di PC itu selagi ubahannya dikirim: tidak menyala lagi sendiri
    await slow(1e6);
    await page.fill('#ovTitle', 'Empat');
    await page.waitForTimeout(700);
    const q = (await wire()).filter((m) => m.t === 'privacy').length;
    await push({ t: 'privacy', ok: false, on: false, killed: true, err: 'Layar privasi dimatikan karena Ctrl+Alt+Shift+F12 diketik dari jauh' });
    await slow(0);
    await page.waitForTimeout(500);
    expect((await wire()).filter((m) => m.t === 'privacy').length === q && !(await visible(page, '#privBadge')), 'menyala lagi sesudah diakhiri: ' + JSON.stringify(await last()));
    // sesinya berakhir selagi editornya terbuka: gambar desktop PC itu tidak tertinggal
    await page.evaluate(() => { const c = document.createElement('canvas'); c.width = 64; c.height = 36; c.getContext('2d').fillRect(0, 0, 64, 36); const real = CanvasRenderingContext2D.prototype.drawImage;
      CanvasRenderingContext2D.prototype.drawImage = function (src, ...a) { return real.call(this, src === video ? c : src, ...a); }; Object.defineProperty(video, 'videoWidth', { configurable: true, get: () => 64 }); });
    await page.evaluate(() => document.querySelector('#bQuit').click());
    expect(!(await visible(page, '#secModal')) && (await page.$eval('#privGrid .self canvas', (c) => [...c.getContext('2d').getImageData(90, 50, 1, 1).data].join())) === '0,0,0,0', 'gambar desktop PC itu tertinggal');
  },

  // Layar yang ditinggal menyala perangkat lain: isinya tidak diganti dari sini sampai orangnya memintanya, juga overlay buatan perangkat itu yang tidak
  // dikenal di sini. Pilihan "Setelah sesi selesai" dan sambung ulang tetap sampai ke PC itu.
  async 'privasi: overlay dari perangkat lain'(ctx) {
    const caps = [...hostInfo('ok').caps, 'privkeep', 'privtouch', 'privown'];
    const open = async (info, storage) => {
      const st = baseState();
      st.storage = storage || {};
      const { page } = await openSession(ctx, st);
      await waitFor(page, () => sessionUp(page));
      await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), { ...hostInfo('ok'), caps, ...info });
      return Object.assign(page, {
        sent: (n = 0) => page.evaluate((i) => window.__pcs[i].dcs.ctrl.sent.filter((m) => /^priv/.test(m.t)), n),
        say: (m) => page.evaluate((x) => { const l = window.__pcs; l[l.length - 1].dcs.ctrl.push({ t: 'privacy', ok: true, on: true, clicks: true, guard: true, ...x }); }, m || {}),
        after: (v) => page.evaluate((x) => { const a = document.querySelector('#privAfter'); a.value = x; a.dispatchEvent(new Event('change', { bubbles: true })); }, v),
      });
    };
    // overlay buatan perangkat lain
    let p = await open({ kept: 'own-lain', keptTouch: true, keptText: ['Punya B', ''] });
    let [ask] = await p.sent();
    expect(ask.spec.id === 'own-lain' && ask.again === true && ask.same === true && ask.spec.keep === true && ask.spec.touch === true && ask.spec.bg === '#000000', 'diambil alih: ' + JSON.stringify(ask));
    await p.after('keep'); // sebelum PC itu menjawab
    ask = (await p.sent()).pop();
    expect(ask.spec.id === 'own-lain' && ask.same === true && ask.spec.touch === undefined, 'pilihan sebelum dijawab hilang: ' + JSON.stringify(ask));
    await p.after('touch');
    await p.say();
    await p.evaluate(() => document.querySelector('#bSec').click());
    expect((await p.textContent('#privBadge')).trim() === 'Overlay privasi aktif' && !(await p.$('#privGrid .sel')) && await p.isDisabled('#privEdit'), 'overlay yang tidak dikenal: ' + (await p.textContent('#privBadge')));
    await p.after('keep');
    ask = (await p.sent()).pop();
    expect(ask.spec.id === 'own-lain' && ask.same === true && ask.spec.keep === true && ask.spec.touch === undefined, '"Tetap menyala" tidak sampai: ' + JSON.stringify(ask));
    await p.say();
    await p.after('');
    ask = (await p.sent()).pop();
    expect(ask.spec.id === 'own-lain' && ask.same === true && ask.spec.keep === false, '"Layarnya terbuka lagi" tidak sampai: ' + JSON.stringify(ask));
    await p.say();
    await failPc(p);
    await waitFor(p, () => p.evaluate(() => window.__pcs.length > 1 && S.connected), 8000);
    await p.evaluate((m) => window.__pcs[1].dcs.ctrl.push(m), { ...hostInfo('ok'), caps });
    ask = (await p.sent(1))[0];
    expect(ask && ask.spec.id === 'own-lain' && ask.again === true && ask.same === true, 'sesudah tersambung ulang: ' + JSON.stringify(ask));
    // overlay bawaan yang teksnya diganti di perangkat lain
    p = await open({ kept: 'kucing', keptText: ['Punya B', 'x'] });
    [ask] = await p.sent();
    expect(ask.same === true && ask.spec.id === 'kucing', 'teksnya diganti waktu diambil alih: ' + JSON.stringify(ask));
    await p.say();
    await p.evaluate(() => document.querySelector('#bSec').click());
    await p.click('#privEdit');
    expect((await p.textContent('#ovUse')) === 'Pakai' && !(await p.textContent('#ovLive')), 'teks di sini disebut sedang tampil di sana');
    const n = (await p.sent()).length;
    await p.fill('#ovTitle', 'Punya A');
    await p.waitForTimeout(700);
    expect((await p.sent()).length === n, 'dikirim sebelum diminta: ' + JSON.stringify((await p.sent()).slice(n)));
    await p.click('#ovUse');
    ask = (await p.sent()).pop();
    expect(!ask.same && !ask.again && ask.spec.title === 'Punya A', '"Pakai": ' + JSON.stringify(ask));
    await p.say();
    await p.after('keep');
    ask = (await p.sent()).pop();
    expect(!ask.same && ask.spec.title === 'Punya A', 'sesudah dipakai: ' + JSON.stringify(ask));
    // teksnya sama dengan di sini: langsung bisa diubah
    p = await open({ kept: 'kucing', keptText: ['Sst, lagi tidur.', 'Jangan dibangunkan, jangan diklik.'] });
    [ask] = await p.sent();
    await p.say();
    await p.evaluate(() => document.querySelector('#bSec').click());
    await p.click('#privEdit');
    expect(!ask.same && (await p.textContent('#ovUse')) === 'Selesai', 'teks yang sama dianggap milik perangkat lain: ' + JSON.stringify(ask));
    // yang diingat untuk PC ini sudah tidak ada: layarnya tetap ditutup, dengan yang hitam
    p = await open({}, { 'bd.pc.444555666': JSON.stringify({ priv: 'own-hilang', keep: true, at: 5 }) });
    [ask] = await p.sent();
    expect(ask && ask.spec.id === 'black' && ask.again === true && ask.spec.keep === true, 'overlay yang sudah tidak ada: ' + JSON.stringify(ask));
    p = await open({}, { 'bd.pc.444555666': JSON.stringify({ priv: 'preset-lama', at: 5 }) });
    expect(!(await p.sent()).length, 'preset yang tidak dikenal menyalakan sesuatu: ' + JSON.stringify(await p.sent()));
  },

  // Situs di perangkat yang mungkin dipinjam: overlay yang diubah hanya diingat tab ini, kecuali orangnya memilih tetap masuk di sana.
  async 'privasi: overlay yang diubah tidak tertinggal di perangkat pinjaman'(ctx) {
    const { page } = await openSession(ctx, baseState());
    await waitFor(page, () => sessionUp(page));
    const left = () => page.evaluate(() => [localStorage.getItem('bd.overlay') !== null, sessionStorage.getItem('bd.overlay') !== null].join());
    await page.evaluate(async () => { WEB = true; Overlay.setText('afk', { title: 'a', sub: 'b' }); window.__pic = await Overlay.keepPic(new Blob([new Uint8Array([1, 2, 3])])); });
    expect((await left()) === 'false,true', 'tamu: ' + (await left()));
    const inDb = () => page.evaluate(() => new Promise((ok) => { const r = indexedDB.open('fargrip-overlay', 1); r.onupgradeneeded = () => r.result.createObjectStore('pic'); r.onsuccess = () => { const q = r.result.transaction('pic').objectStore('pic').getAllKeys(); q.onsuccess = () => { r.result.close(); ok(q.result.length); }; }; }));
    expect((await inDb()) === 0, 'gambar tamu tersimpan di perangkatnya');
    await page.evaluate(async () => { localStorage.setItem('bd.webacct', '{}'); Overlay.setText('tv', { title: 'c', sub: 'd' }); await Overlay.keepPic(new Blob([new Uint8Array([1, 2, 3])])); });
    expect((await left()) === 'true,true' && (await page.evaluate(() => Overlay.text('afk') === undefined && Overlay.text('tv').title === 'c')) && (await inDb()) === 1, 'tetap masuk: ' + (await left()));
  },

  async 'privasi: blokir keyboard dan mouse bisa diatur di Pengaturan'(ctx) {
    const st = baseState(); // tanpa privacyBlock: aplikasi versi lama, bawaannya menyala
    const { page } = await ctx.open(st);
    await page.click('#mainMenuBtn');
    await page.click('#mainMenu [data-go="set"]');
    await page.click('#vSet [data-tab="aman"]');
    await waitFor(page, () => page.isChecked('#setPrivBlock'));
    expect(await page.isChecked('#setPrivBlock'), 'bawaannya harus menyala');
    if (process.env.BD_SHOT_DIR) await page.screenshot({ path: path.join(process.env.BD_SHOT_DIR, 'pengaturan-privasi.png') });
    await page.click('#setPrivBlock');
    await waitFor(page, () => st.log.some((r) => r.body && 'privacyBlock' in r.body));
    const told = async () => /tetap berfungsi/.test(await page.textContent('#toast'));
    await waitFor(page, told);
    const got = st.log.filter((r) => r.body && 'privacyBlock' in r.body);
    expect(got.length === 1 && got[0].body.privacyBlock === false && await told(), 'tidak tersimpan: ' + JSON.stringify(got) + ' / ' + (await page.textContent('#toast')));
  },

  // Label LAN di pengontrol (host lama tidak mengirim keputusannya): sambungan host ke host belum tentu LAN. PC beda
  // rumah bisa tersambung langsung lewat IPv6/IP publik, dan alamat privat lewat VPN ber-RTT tinggi juga bukan LAN.
  async 'jalur: hanya alamat lokal ber-RTT rendah yang dilabeli LAN'(ctx) {
    const st = baseState();
    const { page } = await openSession(ctx, st);
    await waitFor(page, () => sessionUp(page));
    await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), hostInfo('ok'));
    const badgeAt = async (rtt, address) => {
      await page.evaluate(([r, a]) => {
        window.__pcs[0].getStats = async () => new Map([
          ['v', { type: 'inbound-rtp', kind: 'video', bytesReceived: 5e6, framesPerSecond: 60, frameWidth: 1920, frameHeight: 1080 }],
          ['p', { type: 'candidate-pair', nominated: true, state: 'succeeded', currentRoundTripTime: r, localCandidateId: 'l', remoteCandidateId: 'r' }],
          ['l', { type: 'local-candidate', candidateType: 'host' }],
          ['r', { type: 'remote-candidate', candidateType: 'host', address: a }],
        ]);
      }, [rtt, address]);
      // tunggu statistik baru terpasang (RTT tiap langkah berbeda), baru baca labelnya
      await waitFor(page, async () => (await page.textContent('#badge')).endsWith(` ${Math.round(rtt * 1000)} ms`));
      return page.textContent('#badge');
    };
    const far = await badgeAt(0.047, '10.8.0.6');
    expect(/^P2P · 47 ms$/.test(far), 'alamat lokal ber-RTT 47 ms (VPN) dilabeli: ' + far);
    const v6 = await badgeAt(0.005, '2001:db8:1::25');
    expect(/^P2P · 5 ms$/.test(v6), 'PC beda rumah lewat IPv6 (host ke host) dilabeli: ' + v6);
    const pub = await badgeAt(0.006, '36.86.1.2');
    expect(/^P2P · 6 ms$/.test(pub), 'PC beda rumah lewat IP publik dilabeli: ' + pub);
    const near = await badgeAt(0.001, '192.168.1.9');
    expect(/^LAN · 1 ms$/.test(near), 'LAN sungguhan dilabeli: ' + near);
    const ts = await badgeAt(0.002, '100.101.1.2');
    expect(/^Tailscale · 2 ms$/.test(ts), 'Tailscale dilabeli: ' + ts);
    const ts6 = await badgeAt(0.003, 'fd7a:115c:a1e0::2');
    expect(/^Tailscale · 3 ms$/.test(ts6), 'Tailscale lewat IPv6 dilabeli: ' + ts6);
    const mdns = await badgeAt(0.004, '0f1e2d3c-uji.local');
    expect(/^LAN · 4 ms$/.test(mdns), 'nama .local dilabeli: ' + mdns);
  },

  // Daftar perangkat: PC yang terlihat lewat VPN ditulis dengan nama VPN-nya, bukan "internet".
  async 'perangkat: PC yang terlihat lewat Tailscale ditulis Tailscale'(ctx) {
    const st = baseState();
    st.acct = { loggedIn: true, email: 'uji@contoh.id', hasKey: false }; // daftar butuh akun
    st.peers[0].via = 'Tailscale';
    const { page } = await ctx.open(st);
    await waitFor(page, async () => (await page.textContent('body')).includes('Tailscale'));
    const text = await page.evaluate(() => [...document.querySelectorAll('body *')].filter((e) => !e.children.length && /Tailscale/.test(e.textContent)
      && e.checkVisibility()).map((e) => e.textContent.trim()));
    expect(text.some((s) => /^(Siap, lewat |Siap disambungkan lewat )?Tailscale$/.test(s)), 'jalur di daftar perangkat: ' + JSON.stringify(text));
  },

  // Pindah ke layar kunci / UAC lewat layanan: gambar tetap jalan, tanpa toast pemberitahuan.
  async 'layar kunci: lewat layanan tanpa toast'(ctx) {
    const st = baseState();
    const { page } = await openSession(ctx, st);
    await waitFor(page, () => sessionUp(page));
    await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), hostInfo('ok'));
    await page.evaluate(() => window.__pcs[0].dcs.ctrl.push({ t: 'secure', on: true, agent: true, svc: 'ok' }));
    await page.waitForTimeout(300);
    const t = await page.textContent('#toast');
    expect(!/Layar kunci \/ UAC dibuka/.test(t), 'toast layar kunci masih muncul: ' + t);
    expect(await page.$eval('#secureNote', (e) => e.hidden), 'catatan layar kunci tampil padahal lewat layanan');
  },

  // Terminal remote: jendela terminal tanpa layar (term.js). Sambungan meminta action "term", PowerShell PC itu tampil
  // di xterm, ketikan dikirim mentah lewat kanal "term", ukuran jendela lewat ctrl, dan jendela tertutup saat selesai.
  async 'terminal: PowerShell PC itu di jendela terminal, tanpa layar'(ctx) {
    const st = baseState();
    const { page, errors } = await openSession(ctx, st, { ticket: { id: '444555666', password: '', name: 'PC-KANTOR', opts: { term: true } }, host: { channels: ['ctrl', 'term'] } });
    await waitFor(page, () => sessionUp(page));
    await waitFor(page, () => page.evaluate(() => !!window.__term));
    const connect = await page.evaluate(() => window.__ws[0].sent.find((m) => m.t === 'connect'));
    expect(connect && connect.action === 'term', 'permintaan sambung tidak meminta terminal: ' + JSON.stringify(connect));
    await page.evaluate(() => window.__pcs[0].dcs.ctrl.push({ t: 'info', host: 'PC-KANTOR', term: true }));
    await waitFor(page, async () => (await posts(page)).some((m) => m && m.cmd === 'title' && m.text === 'PC-KANTOR · Terminal'));
    expect((await posts(page)).some((m) => m && m.cmd === 'title' && m.text === 'PC-KANTOR · Terminal'), 'judul jendela bukan terminal');
    expect(await visible(page, '#termWrap') && !(await visible(page, '#stage')) && !(await visible(page, '#ccBtn')), 'jendela terminal masih memakai tampilan layar remote');
    expect(!(await visible(page, '#termWait')), 'teks menunggu masih tampil setelah tersambung');
    expect((await page.textContent('#badge')).startsWith('Terminal'), 'label sesi: ' + (await page.textContent('#badge')));
    // jalur menurut PC itu, seperti di jendela sesi (dulu selalu "P2P")
    await page.evaluate(() => {
      window.__pcs[0].getStats = async () => new Map([
        ['p', { type: 'candidate-pair', nominated: true, state: 'succeeded', currentRoundTripTime: 0.001, localCandidateId: 'l', remoteCandidateId: 'r' }],
        ['l', { type: 'local-candidate', candidateType: 'host' }], ['r', { type: 'remote-candidate', candidateType: 'prflx' }],
      ]);
      window.__pcs[0].dcs.ctrl.push({ t: 'net', path: 'lan', via: 'Ethernet', lan: true, near: true });
    });
    await waitFor(page, async () => (await page.textContent('#badge')) === 'Terminal · LAN · 1 ms');
    expect((await page.textContent('#badge')) === 'Terminal · LAN · 1 ms', 'jalur terminal: ' + (await page.textContent('#badge')));
    const sizes = () => page.evaluate(() => window.__pcs[0].dcs.ctrl.sent.filter((m) => m.t === 'tsize'));
    await waitFor(page, async () => (await sizes()).length > 0);
    const s1 = (await sizes()).pop();
    expect(s1 && s1.cols > 20 && s1.rows > 5, 'ukuran terminal tidak dikirim: ' + JSON.stringify(s1));
    // keluaran PowerShell (VT, UTF-8) tampil
    await page.evaluate(() => window.__pcs[0].dcs.term.onmessage({ data: new TextEncoder().encode('Windows PowerShell\r\nPS C:\\Users\\a> \x1b[32mhijau\x1b[0m').buffer }));
    const screen = () => page.evaluate(() => { const b = window.__term.buffer.active; let t = ''; for (let i = 0; i < b.length; i++) t += b.getLine(i).translateToString(true) + '\n'; return t; });
    await waitFor(page, async () => /PS C:\\Users\\a> hijau/.test(await screen()));
    expect(/PS C:\\Users\\a> hijau/.test(await screen()), 'keluaran PowerShell tidak tampil: ' + JSON.stringify(await screen()));
    // ketikan ke PowerShell, bukan ke kanal input layar
    await page.click('#termBox');
    await page.keyboard.type('dir');
    await page.keyboard.press('Enter');
    const typed = () => page.evaluate(() => window.__pcs[0].dcs.term.sent.join(''));
    await waitFor(page, async () => (await typed()) === 'dir\r');
    expect((await typed()) === 'dir\r', 'ketikan ke terminal: ' + JSON.stringify(await typed()));
    expect(await page.evaluate(() => !window.__pcs[0].dcs.input), 'sesi terminal membuka kanal input layar');
    // Ctrl+C tanpa teks terpilih = ^C ke PowerShell (menghentikan perintah)
    await page.keyboard.press('Control+c');
    await waitFor(page, async () => (await typed()).endsWith('\x03'));
    expect((await typed()).endsWith('\x03'), 'Ctrl+C tidak diteruskan: ' + JSON.stringify(await typed()));
    if (process.env.BD_SHOT_DIR) {
      await page.evaluate(() => window.__pcs[0].dcs.term.onmessage({ data: new TextEncoder().encode('\r\n    Directory: C:\\Users\\a\r\n\r\nMode                 LastWriteTime         Length Name\r\n----                 -------------         ------ ----\r\nd-r---        17/12/2026     09.12                Desktop\r\n-a----        17/12/2026     10.03          12045 catatan.txt\r\n\r\nPS C:\\Users\\a> ').buffer }));
      await page.waitForTimeout(300);
      await page.screenshot({ path: require('path').join(process.env.BD_SHOT_DIR, 'terminal.png') });
    }
    // jendela mengecil: ukuran baru dikirim
    await page.setViewportSize({ width: 640, height: 400 });
    await waitFor(page, async () => { const s = (await sizes()).pop(); return s && s.cols < s1.cols; });
    const s2 = (await sizes()).pop();
    expect(s2.cols < s1.cols && s2.rows <= s1.rows, 'ukuran baru tidak dikirim: ' + JSON.stringify([s1, s2]));
    // PowerShell selesai (exit): jendela tertutup sendiri
    await page.evaluate(() => window.__pcs[0].dcs.ctrl.push({ t: 'texit', code: 0 }));
    await waitFor(page, async () => (await posts(page)).some((m) => m && m.cmd === 'destroy'), 3000);
    expect((await posts(page)).some((m) => m && m.cmd === 'destroy'), 'jendela terminal tidak tertutup setelah PowerShell selesai');
    expect(errors.length === 0, 'galat halaman: ' + errors.join(' | '));
  },

  // Shell gagal dijalankan di PC itu: pesannya tetap terbaca (jendela tidak langsung tertutup)
  async 'terminal: galat PowerShell tetap terbaca'(ctx) {
    const st = baseState();
    const { page } = await openSession(ctx, st, { ticket: { id: '444555666', password: '', opts: { term: true } }, host: { channels: ['ctrl', 'term'] } });
    await waitFor(page, () => sessionUp(page));
    await waitFor(page, () => page.evaluate(() => !!window.__term));
    await page.evaluate(() => window.__pcs[0].dcs.ctrl.push({ t: 'texit', err: 'PowerShell tidak bisa dijalankan di PC itu: akses ditolak' }));
    const screen = () => page.evaluate(() => { const b = window.__term.buffer.active; let t = ''; for (let i = 0; i < b.length; i++) t += b.getLine(i).translateToString(true) + '\n'; return t; });
    await waitFor(page, async () => /akses ditolak/.test(await screen()));
    expect(/akses ditolak/.test(await screen()), 'galat tidak tampil di terminal');
    await page.evaluate(() => window.__pcs[0].dcs.ctrl.push({ t: 'bye', reason: 'shell gagal' })); // host menutup sesinya
    await page.waitForTimeout(1200);
    expect(!(await posts(page)).some((m) => m && m.cmd === 'destroy'), 'jendela tertutup sebelum galatnya terbaca');
    expect(/akses ditolak/.test(await screen()), 'galat hilang dari terminal');
  },

  // Bahasa Inggris: pemberitahuan di dalam terminal, juga galat yang dikirim PC itu
  async 'terminal: pemberitahuan dalam bahasa Inggris'(ctx) {
    const start = async () => {
      const st = baseState();
      st.storage = { ...st.storage, 'bd.lang': 'en' };
      const { page } = await openSession(ctx, st, { ticket: { id: '444555666', password: '', opts: { term: true } }, host: { channels: ['ctrl', 'term'] } });
      await waitFor(page, () => sessionUp(page));
      await waitFor(page, () => page.evaluate(() => !!window.__term));
      const screen = () => page.evaluate(() => { const b = window.__term.buffer.active; let t = ''; for (let i = 0; i < b.length; i++) t += b.getLine(i).translateToString(true) + (b.getLine(i + 1)?.isWrapped ? '' : '\n'); return t; });
      const shows = async (re, what) => { await waitFor(page, async () => re.test(await screen())); expect(re.test(await screen()), what + ': ' + JSON.stringify((await screen()).trim())); };
      return { page, shows, push: (m) => page.evaluate((x) => window.__pcs[0].dcs.ctrl.push(x), m) };
    };
    const a = await start();
    await a.push({ t: 'texit', err: 'PowerShell tidak bisa dijalankan di PC itu: Akses ditolak' });
    await a.shows(/\[PowerShell couldn't be started on that PC: Access denied\]/, 'galat');
    const b = await start();
    await b.page.evaluate(() => termLost(''));
    await b.shows(/\[The connection to that PC was lost\. Close this window, then open Terminal again from the dashboard\.\]/, 'putus');
    const d = await start(); // sebab yang sudah diakhiri titik: tidak jadi dua titik
    await d.page.evaluate(() => termLost(REASONS['koneksi failed']));
    await d.shows(/hotspot\)\. Close this window, then/, 'putus dengan sebab');
    const c = await start();
    await c.push({ t: 'texit', code: 3 });
    await c.shows(/\[PowerShell has ended \(code 3\)\]/, 'selesai');
  },

  // Tombol Terminal di dasbor (dan "Buka terminal" di Alat lainnya) membuka jendela terminal, bukan sesi layar
  async 'terminal: tombol Terminal di dasbor membuka jendela terminal'(ctx) {
    const st = baseState(); // masuk akun: tamu tanpa akun tidak punya daftar perangkat
    const { page } = await ctx.open(st);
    const opened = async () => (await posts(page)).filter((m) => m && m.cmd === 'openSession');
    await page.click('#devActions [data-act="terminal"]');
    await waitFor(page, () => visible(page, '#pwModal'));
    await page.fill('#pwInput', 'rahasia-kantor');
    await page.click('#pwForm button[type=submit]');
    await waitFor(page, async () => (await opened()).length === 1);
    let o = (await opened())[0];
    expect(o && o.opts && o.opts.term === true && !o.opts.launch && o.password === 'rahasia-kantor', 'tombol Terminal: ' + JSON.stringify(o));
    await page.evaluate(() => window.shell.ended(''));
    await page.click('#devActions [data-act="more"]');
    await page.click('#toolsList [data-pw="terminal"]');
    await waitFor(page, () => visible(page, '#pwModal')); // jendela pertama tertutup sebelum tersambung: password belum diingat
    await page.fill('#pwInput', 'rahasia-kantor');
    await page.click('#pwForm button[type=submit]');
    await waitFor(page, async () => (await opened()).length === 2);
    o = (await opened())[1];
    expect(o && o.opts && o.opts.term === true && !o.opts.launch, 'Alat lainnya › Buka terminal: ' + JSON.stringify(o));
  },

  // Di PC tujuan: dialog persetujuan Terminal menyebut risikonya dan tidak menawarkan "Lihat saja"; Terminal yang aktif
  // muncul di halaman "PC ini sedang dikendalikan"
  async 'terminal: persetujuan dan daftar sedang dikendalikan'(ctx) {
    const st = baseState();
    const { page } = await ctx.open(st);
    await page.evaluate(() => window.shell.askApprove('a1', 'LAPTOP-OPS (36.86.1.2)', 'term'));
    await waitFor(page, () => visible(page, '#apModal'));
    expect((await page.textContent('#apTitle')) === 'Ada yang ingin membuka Terminal PC ini', 'judul: ' + (await page.textContent('#apTitle')));
    expect(/LAPTOP-OPS.*Terminal \(PowerShell\).*perintah apa pun/.test(await page.textContent('#apText')), 'isi: ' + (await page.textContent('#apText')));
    expect(!(await visible(page, '#apView')), '"Lihat saja" ditawarkan untuk Terminal');
    await page.click('#apAllow');
    await waitFor(page, async () => (await posts(page)).some((m) => m && m.cmd === 'approve' && m.id === 'a1' && m.text === 'allow'));
    expect((await posts(page)).some((m) => m && m.cmd === 'approve' && m.id === 'a1' && m.text === 'allow'), 'jawaban tidak dikirim');
    await page.evaluate(() => window.shell.askApprove('a2', 'HP-TEMAN', ''));
    await waitFor(page, () => visible(page, '#apModal'));
    expect(await visible(page, '#apView') && (await page.textContent('#apTitle')) === 'Ada yang ingin meremote PC ini', 'dialog sesi biasa berubah');
    await page.click('#apDeny');
    st.local.sessions = 1;
    st.local.live = [{ sid: 't1', from: 'LAPTOP-OPS (36.86.1.2)', view: false, term: true, since: Date.now() - 5000 }];
    await waitFor(page, () => visible(page, '#vLive'), 6000);
    const row = await page.$eval('#liveList .live-row', (r) => r.innerText.replace(/\s+/g, ' '));
    expect(/LAPTOP-OPS/.test(row) && /Terminal/.test(row) && !/Kontrol penuh/.test(row), 'daftar sedang dikendalikan: ' + row);
  },

  // Clipboard selalu dipegang bersama, tanpa sakelar: yang disalin di sini selama sesi terkirim ke PC itu saat jendela aktif lagi
  // (isi dari sebelum sesi tidak), yang disalin di sana masuk ke sini, dan pilihan "mati" dari versi lama dilupakan.
  async 'clipboard: teks dua arah, selalu menyala'(ctx) {
    const st = Object.assign(baseState(), { storage: { 'bd.clipsync': '0' } });
    const clip = localClip(st, 'password-lama');
    const { page } = await openSession(ctx, st);
    await waitFor(page, () => sessionUp(page));
    await page.evaluate(() => { window.__front = true; document.hasFocus = () => window.__front; });
    const S1 = clipSide(page);
    await S1.push(clipInfo());
    await must(page, async () => (await S1.ctrl('clipsync')).length === 1);
    expect(JSON.stringify(await S1.ctrl('clipsync')) === '[{"t":"clipsync","on":true,"new":true}]', 'PC itu tidak diberi tahu: ' + JSON.stringify(await S1.ctrl('clipsync')));
    expect(!(await page.$('#bClipSync')) && (await page.evaluate(() => localStorage.getItem('bd.clipsync'))) === null, 'sakelar lama atau pilihannya masih ada');
    await must(page, async () => clip.asked.length === 1);
    expect(clip.asked[0] === 'peek', 'isi dari sebelum sesi dibaca: ' + clip.asked);
    // isi dari sebelum sesi tidak terkirim sendiri; salinan baru terkirim saat jendela aktif lagi, sekali
    await S1.focus();
    expect((await S1.texts()).length === 0, 'isi clipboard dari sebelum sesi terkirim: ' + JSON.stringify(await S1.texts()));
    clip.set('teks baru dari PC ini');
    await S1.focus(); await S1.focus();
    expect(JSON.stringify(await S1.texts()) === '["teks baru dari PC ini"]', 'salinan baru: ' + JSON.stringify(await S1.texts()));
    // info dikirim ulang (setelan gambar diubah di sesi mana pun): titik awal tidak dipasang ulang, dan PC itu tidak diberi tahu lagi
    clip.set('disalin sebelum info ulang');
    await S1.push(clipInfo());
    await S1.focus();
    expect(JSON.stringify(await S1.texts()) === '["teks baru dari PC ini","disalin sebelum info ulang"]', 'salinan hilang setelah info ulang: ' + JSON.stringify(await S1.texts()));
    expect((await S1.ctrl('clipsync')).length === 1, 'clipsync dikirim ulang tiap info');
    // dari PC itu: masuk ke sini tanpa pemberitahuan, dan tidak dikirim balik
    await page.evaluate(() => { document.querySelector('#toast').hidden = true; });
    await S1.push({ t: 'clipnew' }, { t: 'clip', text: 'dari PC remote' });
    await must(page, async () => clip.text === 'dari PC remote');
    expect(!(await visible(page, '#toast')), 'salinan yang berhasil diberitahukan: ' + (await page.textContent('#toast')));
    await S1.focus();
    expect((await S1.texts()).length === 2, 'isi dari PC itu dikirim balik: ' + JSON.stringify(await S1.texts()));
    // Ctrl+C di sana lalu langsung pindah ke jendela lain: tetap masuk, walau jendela ini sudah tidak aktif
    await page.evaluate(() => { window.__front = false; S.lastIn = Date.now() - 300; });
    await S1.push({ t: 'clipnew' }, { t: 'clip', text: 'buru-buru' });
    await must(page, async () => clip.text === 'buru-buru');
    // orang lain yang menyalin di sana selagi jendela ini ditinggal: yang dikerjakan di sini tidak tertimpa, sampai jendelanya dibuka lagi
    await page.evaluate(() => { S.lastIn = Date.now() - 60000; });
    await S1.push({ t: 'clipnew' }, { t: 'clip', text: 'milik orang di sana' });
    await page.waitForTimeout(150);
    expect(clip.text === 'buru-buru' && !(await visible(page, '#toast')), 'clipboard di sini tertimpa: ' + clip.text);
    await page.evaluate(() => { window.__front = true; });
    await S1.focus();
    expect(clip.text === 'milik orang di sana', 'isinya hilang sesudah jendelanya dibuka: ' + clip.text);
    // sama, tetapi di sini sempat menyalin yang lain: yang terakhir itu yang berlaku di kedua sisi
    await page.evaluate(() => { window.__front = false; S.lastIn = Date.now() - 60000; });
    await S1.push({ t: 'clipnew' }, { t: 'clip', text: 'milik orang di sana 2' });
    await page.waitForTimeout(100);
    clip.set('disalin di sini belakangan');
    await page.evaluate(() => { window.__front = true; });
    await S1.focus();
    expect(clip.text === 'disalin di sini belakangan' && (await S1.texts()).pop() === 'disalin di sini belakangan', 'yang terakhir disalin kalah: ' + clip.text + ' / ' + (await S1.texts()).pop());
    // program lain di sini menuliskan isi yang sama sekali lagi: tidak dikirim lagi. Isi yang sama datang dari sana: di sini tidak ditulis
    // ulang, supaya tabel dari Excel di sini tetap tabel
    const n = (await S1.texts()).length, posts = clip.posts;
    clip.set('disalin di sini belakangan');
    await S1.focus();
    await S1.push({ t: 'clipnew' }, { t: 'clip', text: 'disalin di sini belakangan' });
    await page.waitForTimeout(150);
    expect((await S1.texts()).length === n && clip.posts === posts, 'isi yang sama ditulis atau dikirim ulang');
    // clipboard PC ini sedang dipegang program lain dan browser juga menolak: ditawarkan dengan sekali klik
    clip.busy = true;
    await page.evaluate(() => { Object.defineProperty(navigator.clipboard, 'writeText', { configurable: true, value: async () => { throw new Error('ditolak'); } }); });
    await S1.push({ t: 'clipnew' }, { t: 'clip', text: 'tertahan' });
    await must(page, () => visible(page, '#toast'));
    expect((await page.textContent('#toast')) === 'Clipboard remote berubahSalin', 'yang ditolak: ' + (await page.textContent('#toast')));
    await page.click('#toast button');
    expect(!(await visible(page, '#toast')), 'sesudah Salin: ' + (await page.textContent('#toast')));
    clip.busy = false;
    // clipboard PC itu yang sedang dipegang program lain
    await S1.push({ t: 'clip-err' });
    expect(/sedang dipakai program lain, coba tempel lagi/.test(await page.textContent('#toast')), 'clip-err: ' + (await page.textContent('#toast')));
    // koneksi putus lalu tersambung ulang: sesi baru di PC itu diberi tahu lagi, dan yang disalin selama putus menyusul
    clip.set('disalin saat putus');
    await failPc(page);
    await must(page, () => page.evaluate(() => window.__pcs.length === 2 && window.__pcs[1].connectionState === 'connected' && !!window.__pcs[1].dcs.ctrl), 8000);
    await S1.focus();
    expect((await S1.texts()).length === 0, 'terkirim sebelum sambungan baru siap: ' + JSON.stringify(await S1.texts()));
    await S1.push(clipInfo());
    await must(page, async () => (await S1.ctrl('clipsync')).length === 1);
    await S1.focus();
    expect(JSON.stringify(await S1.texts()) === '["disalin saat putus"]', 'sesudah sambung ulang: ' + JSON.stringify(await S1.texts()));
  },

  // Ctrl+V hanya mengirim yang lebih baru dari milik PC itu, dan V-nya selalu sesudah isinya. Dulu isi lama di sini menimpa file atau
  // tabel yang barusan disalin di sana.
  async 'clipboard: Ctrl+V memakai yang terakhir disalin, di sisi mana pun'(ctx) {
    const st = baseState(), clip = localClip(st, 'dari sebelum sesi');
    const { page } = await openSession(ctx, st);
    await waitFor(page, () => sessionUp(page));
    const S1 = clipSide(page);
    await S1.push(clipInfo());
    await must(page, async () => clip.asked.length === 1);
    // isi dari sebelum sesi ikut waktu Ctrl+V, dan urutannya tetap walau tombolnya sudah dilepas sebelum isinya terbaca
    clip.slow = 120;
    let x = await S1.paste();
    expect(x === 'Ctrl+ c:dari sebelum sesi V+ V- Ctrl-', 'Ctrl+V pertama: ' + x);
    clip.slow = 0;
    x = await S1.paste();
    expect(x === 'Ctrl+ V+ V- Ctrl-', 'isi yang sudah ada di sana dikirim lagi: ' + x);
    // file disalin di PC itu (tidak bisa dipindahkan ke sini): Ctrl+V menempel file itu, bukan teks lama dari sini
    await S1.push({ t: 'clipnew' });
    x = await S1.paste();
    expect(x === 'Ctrl+ V+ V- Ctrl-', 'file yang disalin di sana tertimpa: ' + x);
    // juga bila clipboard di sini sempat berganti tanpa jendelanya ditinggal, sebelum file itu disalin
    clip.set('ditulis program lain di sini');
    await page.evaluate(() => { document.hasFocus = () => true; });
    await S1.push({ t: 'clipnew' });
    x = await S1.paste();
    expect(x === 'Ctrl+ V+ V- Ctrl-', 'file di sana kalah dari isi yang lebih lama di sini: ' + x);
    // begitu juga teksnya, yang di sana mungkin tabel
    await S1.push({ t: 'clipnew' }, { t: 'clip', text: 'tabel\tdari\tExcel\r\n' });
    await must(page, async () => /tabel/.test(clip.text));
    x = await S1.paste();
    expect(x === 'Ctrl+ V+ V- Ctrl-', 'tabel di sana ditimpa teksnya: ' + x);
    // disalin lagi di sini: yang ini yang terbaru, juga tanpa sempat mengaktifkan jendelanya
    clip.set('terbaru dari sini');
    x = await S1.paste();
    expect(x === 'Ctrl+ c:terbaru dari sini V+ V- Ctrl-', 'yang terbaru dari sini: ' + x);
    // isinya sudah tidak ada di sana (dikosongkan, atau diganti pengontrol lain): dikirim lagi
    await S1.push({ t: 'clipnew', gone: true });
    x = await S1.paste();
    expect(x === 'Ctrl+ c:terbaru dari sini V+ V- Ctrl-', 'sesudah hilang di sana: ' + x);
    // jendela diaktifkan dan Ctrl+V ditekan saat itu juga: isinya tetap mendahului V, sekali saja
    clip.set('cepat'); clip.slow = 60;
    await page.evaluate(() => { window.dispatchEvent(new Event('focus')); });
    x = await S1.paste();
    expect(x === 'Ctrl+ c:cepat V+ V- Ctrl-', 'fokus lalu langsung Ctrl+V: ' + x);
    clip.slow = 0;
    // Ctrl+C lalu Ctrl+V dalam sekejap: kabar dari sana belum datang, jadi ditunggu
    clip.set('gambar', 'image');
    await page.evaluate(() => { window.__mark = window.__pcs[0].dcs.input.sent.length; __key('keydown', 'ControlLeft'); __key('keydown', 'KeyC'); __key('keyup', 'KeyC'); __key('keydown', 'KeyV'); __key('keyup', 'KeyV'); __key('keyup', 'ControlLeft'); });
    await page.waitForTimeout(120);
    expect(!/V\+/.test(await S1.since()), 'V tidak menunggu kabar dari sana: ' + await S1.since());
    await S1.push({ t: 'clipnew' });
    await must(page, async () => /Ctrl-$/.test(await S1.since()));
    expect(await S1.since() === 'Ctrl+ C+ C- V+ V- Ctrl-', 'Ctrl+C lalu Ctrl+V: ' + await S1.since());
    // Ctrl+V dua kali beruntun, yang kedua selagi yang pertama masih mencari isinya: isinya sekali, V dua kali
    clip.set('beruntun'); clip.slow = 80;
    x = await S1.keys([['keydown', 'ControlLeft'], ['keydown', 'KeyV'], ['keyup', 'KeyV'], ['keydown', 'KeyV'], ['keyup', 'KeyV'], ['keyup', 'ControlLeft']]);
    expect(x === 'Ctrl+ c:beruntun V+ V- V+ V- Ctrl-', 'dua kali beruntun: ' + x);
    clip.slow = 0;
    // isi dari sana yang terlambat, sesudah yang lebih baru dikirim dari sini: tidak masuk ke sini, dan tidak dianggap dipegang di sana
    await S1.push({ t: 'clipnew' });
    await page.evaluate(() => CB.q);
    clip.set('lebih baru');
    await S1.focus();
    await S1.push({ t: 'clip', text: 'terlambat dari sana' });
    await page.waitForTimeout(100);
    expect(clip.text === 'lebih baru', 'tertimpa isi yang terlambat: ' + clip.text);
    clip.set('terlambat dari sana');
    x = await S1.paste();
    expect(x === 'Ctrl+ c:terlambat dari sana V+ V- Ctrl-', 'isi yang tidak ada di sana dianggap sudah ada: ' + x);
    // Shift+Insert sama dengan Ctrl+V
    clip.set('lewat Shift+Insert');
    x = await S1.keys([['keydown', 'ShiftLeft'], ['keydown', 'Insert'], ['keyup', 'Insert'], ['keyup', 'ShiftLeft']]);
    expect(x === 'Shift+ c:lewat Shift+Insert Insert+ Insert- Shift-', 'Shift+Insert: ' + x);
    // aplikasi tidak menjawab: tombolnya tidak tertahan lama
    st.routes['/api/local/clip'] = () => {};
    const t0 = Date.now();
    x = await S1.paste();
    expect(/V\+ V- Ctrl-$/.test(x) && Date.now() - t0 < 2500, 'aplikasi yang diam menahan tombol: ' + x + ' (' + (Date.now() - t0) + ' ms)');
    x = await S1.keys([['keydown', 'KeyA'], ['keyup', 'KeyA']]);
    expect(x === 'A+ A-', 'sesudahnya: ' + x);
  },

  // Teks di atas batas satu pesan dipotong-potong, dua arah. Dulu hilang tanpa kabar, dan Ctrl+V-nya tidak menempel apa pun.
  async 'clipboard: teks yang sangat panjang'(ctx) {
    const st = baseState(), clip = localClip(st, '');
    const { page } = await openSession(ctx, st);
    await waitFor(page, () => sessionUp(page));
    await page.evaluate(() => { document.hasFocus = () => true; });
    const S1 = clipSide(page);
    await S1.push(clipInfo());
    await must(page, async () => clip.asked.length === 1);
    const long = 'baris é 😀\r\n'.repeat(40000); // 640 KB
    // ke sana: Ctrl+V ditekan begitu semuanya sampai
    clip.set(long);
    let x = await S1.paste();
    expect(x === 'Ctrl+ Ctrl-', 'V mendahului isinya: ' + x.slice(0, 80));
    await must(page, async () => { const p = await S1.ctrl('cliptext'); return p.length > 0 && p.length === p[0].n; });
    const parts = await S1.ctrl('cliptext');
    expect(await page.evaluate(([p, t]) => new TextDecoder().decode(__join(p)) === t, [parts, long]), 'isinya berubah di jalan');
    expect((await page.textContent('#toast')).startsWith('Mengirim teks'), 'kemajuannya: ' + await page.textContent('#toast'));
    await S1.push({ t: 'cliptext-ok', id: parts[0].id });
    expect(JSON.stringify((await S1.ctrl('combo')).map((m) => m.keys)) === '[["ControlLeft","KeyV"]]', 'Ctrl+V tidak ditekan sesudah sampai');
    expect(!(await visible(page, '#toast')), 'kemajuannya tertinggal di layar');
    x = await S1.paste();
    expect(x === 'Ctrl+ V+ V- Ctrl-' && (await S1.ctrl('cliptext')).length === parts.length, 'dikirim dua kali: ' + x);
    // ditolak PC itu
    clip.set(long + 'x');
    await S1.paste();
    await must(page, async () => (await S1.ctrl('cliptext')).length > parts.length);
    await S1.push({ t: 'cliptext-err', id: (await S1.ctrl('cliptext')).pop().id, err: 'Teks tidak bisa dimasukkan ke clipboard PC itu' });
    expect(/^Teks tidak bisa ditempel di PC remote: Teks tidak bisa dimasukkan/.test(await page.textContent('#toast')) && (await S1.ctrl('combo')).length === 1, 'penolakan: ' + await page.textContent('#toast'));
    // dari sana
    await page.evaluate((t) => {
      const u = new TextEncoder().encode(t), n = Math.ceil(u.length / 32768), c = window.__pcs[0].dcs.ctrl;
      c.push({ t: 'clipnew' });
      for (let i = 0; i < n; i++) { let s = ''; for (const b of u.subarray(i * 32768, (i + 1) * 32768)) s += String.fromCharCode(b); c.push({ t: 'cliptext', id: '9', i, n, d: btoa(s) }); }
    }, 'dari sana ' + long);
    await must(page, async () => clip.text === 'dari sana ' + long);
    // di atas 8 MB, ke mana pun: dikatakan, dan V tidak menempel isi yang lain
    clip.set('', 'text', { big: true });
    x = await S1.paste();
    expect(x === 'Ctrl+ Ctrl-' && /^Teks terlalu panjang/.test(await page.textContent('#toast')), 'terlalu panjang: ' + x + ' / ' + await page.textContent('#toast'));
    await S1.push({ t: 'cliptext-big' });
    expect(/terlalu panjang untuk disalin ke sini/.test(await page.textContent('#toast')), 'terlalu panjang dari sana: ' + await page.textContent('#toast'));
    // PC itu versi lama: sampai batas satu pesan masih utuh, di atasnya disebut sebabnya
    await S1.push(hostInfo('ok'));
    const mid = 'y'.repeat(230 * 1024);
    clip.set(mid);
    x = await S1.paste();
    expect(x === 'Ctrl+ c:' + mid + ' V+ V- Ctrl-', '230 KB ke PC versi lama: ' + x.length);
    clip.set(long);
    x = await S1.paste();
    expect(x === 'Ctrl+ Ctrl-' && /update FarGrip di sana/.test(await page.textContent('#toast')), 'panjang ke PC versi lama: ' + x.slice(0, 60) + ' / ' + await page.textContent('#toast'));
  },

  // Halaman di browser tidak tahu kapan clipboard-nya berganti: isinya baru terlihat waktu Ctrl+V, dan hanya bisa berganti selagi
  // jendelanya ditinggal.
  async 'clipboard: di browser'(ctx) {
    const { page } = await openSession(ctx, Object.assign(baseState(), { browser: true }));
    await page.evaluate(() => { connect('444555666', '', 'wss://hub.contoh.id'); });
    await waitFor(page, () => page.evaluate(() => S.connected), 8000);
    expect(!(await page.evaluate(() => NUMBERED || APP)), 'halaman ini harus halaman biasa');
    const S1 = clipSide(page);
    await page.evaluate(() => {
      window.__front = true; document.hasFocus = () => window.__front;
      Object.defineProperty(navigator.clipboard, 'writeText', { configurable: true, value: async (t) => { window.__wrote = t; } });
    });
    await S1.push(clipInfo());
    await must(page, async () => (await S1.ctrl('clipsync')).length === 1);
    let x = await S1.paste('baris satu\nbaris dua');
    expect(x === 'Ctrl+ c:baris satu\r\nbaris dua V+ V- Ctrl-', 'Ctrl+V pertama (akhir baris untuk Windows): ' + JSON.stringify(x));
    // event paste-nya terlambat, dan tombolnya sudah dilepas: isinya tetap mendahului V
    await page.evaluate(() => window.dispatchEvent(new Event('blur')));
    x = await S1.paste('terlambat', 300);
    expect(x === 'Ctrl+ c:terlambat V+ V- Ctrl-', 'event yang terlambat: ' + x);
    // disalin di sana selagi jendela ini aktif: isi lama di sini tidak dikirim, tanpa menunggu apa pun
    await S1.push({ t: 'clipnew' });
    x = await S1.paste('terlambat');
    expect(x === 'Ctrl+ V+ V- Ctrl-', 'file yang disalin di sana tertimpa: ' + x);
    // jendelanya ditinggal lalu dibuka lagi: isi yang sama tidak dikirim, yang baru dikirim
    await page.evaluate(() => window.dispatchEvent(new Event('blur')));
    x = await S1.paste('terlambat');
    expect(x === 'Ctrl+ V+ V- Ctrl-', 'isi lama dikirim sesudah jendelanya dibuka lagi: ' + x);
    await page.evaluate(() => window.dispatchEvent(new Event('blur')));
    x = await S1.paste('baru di sini');
    expect(x === 'Ctrl+ c:baru di sini V+ V- Ctrl-', 'yang baru di sini: ' + x);
    // teks dari sana: masuk ke clipboard ini tanpa \r, dan ditempel balik tanpa dikirim
    await S1.push({ t: 'clipnew' }, { t: 'clip', text: 'a\r\nb' });
    await must(page, () => page.evaluate(() => window.__wrote === 'a\nb'));
    await page.evaluate(() => window.dispatchEvent(new Event('blur')));
    x = await S1.paste('a\nb');
    expect(x === 'Ctrl+ V+ V- Ctrl-', 'isi dari sana dikirim balik: ' + x);
    // jendelanya tidak aktif: browser menolak menulis, jadi ditawarkan
    await page.evaluate(() => { window.__front = false; });
    await S1.push({ t: 'clipnew' }, { t: 'clip', text: 'c' });
    await must(page, async () => (await page.textContent('#toast')) === 'Clipboard remote berubahSalin');
    // browser tidak menyerahkan apa pun: tombolnya tidak tertahan lama
    // Ctrl+V lagi selagi yang pertama masih menunggu browser: isinya tetap sampai sebelum V yang pertama
    await page.evaluate(() => { window.__front = true; window.dispatchEvent(new Event('blur')); });
    x = await S1.keys([['keydown', 'ControlLeft'], ['keydown', 'KeyV'], ['keyup', 'KeyV'], ['keydown', 'KeyV'], ['keyup', 'KeyV'], ['keyup', 'ControlLeft']], 'dua kali', 200);
    expect(x === 'Ctrl+ c:dua kali V+ V- V+ V- Ctrl-', 'dua kali beruntun di browser: ' + x);
    await page.evaluate(() => { window.dispatchEvent(new Event('blur')); });
    const t0 = Date.now();
    x = await S1.paste(null);
    expect(x === 'Ctrl+ V+ V- Ctrl-' && Date.now() - t0 < 2000, 'tanpa event paste: ' + x + ' (' + (Date.now() - t0) + ' ms)');
  },

  // Tolak kendali balik: jendela sesi menyebut ID PC ini saat menyambung (PC yang sedang kita kendalikan menolaknya),
  // mengabari aplikasi PC mana yang sedang dikendalikannya (selalu ID yang dituju, apa pun yang disebut PC itu) selama sesi, dan
  // melepasnya saat sesi selesai, juga di jendela terminal. Penolakan "reverse" dijelaskan dengan kalimat.
  async 'sesi: PC yang sedang dikendalikan tidak bisa balik mengendalikan PC ini'(ctx) {
    const { page } = await openSession(ctx, baseState());
    await waitFor(page, () => sessionUp(page));
    const connect = await page.evaluate(() => window.__ws[0].sent.find((m) => m.t === 'connect'));
    expect(connect && connect.caller === '111222333', 'ID PC ini tidak ikut saat menyambung: ' + JSON.stringify(connect));
    const peers = async (pg) => (await posts(pg)).filter((m) => m && m.cmd === 'peer').map((m) => m.id);
    expect((await peers(page)).length === 0, 'PC itu dicatat sebelum sesi siap: ' + JSON.stringify(await peers(page)));
    await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), hostInfo('ok')); // host lama: tanpa hid
    await waitFor(page, async () => (await peers(page)).length >= 1);
    expect(JSON.stringify(await peers(page)) === '["444555666"]', 'PC yang dikendalikan (host lama): ' + JSON.stringify(await peers(page)));
    // PC yang nakal menyebut ID PC ini, atau ID lain, sebagai ID-nya: kendali balik dari sana harus tetap ditolak
    for (const hid of ['111222333', '444555667']) await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), { ...hostInfo('ok'), hid });
    await waitFor(page, async () => (await peers(page)).length >= 3);
    expect((await peers(page)).join() === '444555666,444555666,444555666', 'ID yang disebut PC itu dipercaya: ' + JSON.stringify(await peers(page)));
    await page.evaluate(() => document.querySelector('#bQuit').click());
    await waitFor(page, async () => (await peers(page)).length >= 4);
    expect((await peers(page))[3] === '', 'tidak dilepas saat sesi selesai: ' + JSON.stringify(await peers(page)));
    // terminal: dicatat saat tersambung, dilepas saat sambungannya putus (jendelanya tetap terbuka)
    const t = await openSession(ctx, baseState(), { ticket: { id: '444555666', password: '', name: 'PC-KANTOR', opts: { term: true } }, host: { channels: ['ctrl', 'term'] } });
    await waitFor(t.page, () => sessionUp(t.page));
    const tc = await t.page.evaluate(() => window.__ws[0].sent.find((m) => m.t === 'connect'));
    expect(tc && tc.caller === '111222333' && tc.action === 'term', 'terminal tanpa ID PC ini: ' + JSON.stringify(tc));
    await t.page.evaluate(() => window.__pcs[0].dcs.ctrl.push({ t: 'info', host: 'PC-KANTOR', term: true, hid: '111222333' }));
    await waitFor(t.page, async () => (await peers(t.page)).length >= 1);
    expect(JSON.stringify(await peers(t.page)) === '["444555666"]', 'terminal: PC yang dikendalikan: ' + JSON.stringify(await peers(t.page)));
    await t.page.evaluate(() => { const pc = window.__pcs[0]; pc.connectionState = 'failed'; pc.onconnectionstatechange(); });
    await waitFor(t.page, async () => (await peers(t.page)).length >= 2);
    expect((await peers(t.page))[1] === '' && !(await posts(t.page)).some((m) => m && m.cmd === 'destroy'), 'terminal putus: ' + JSON.stringify(await peers(t.page)));
    // ditolak PC itu karena PC itu sedang mengendalikan PC ini
    const b = await openSession(ctx, baseState(), { host: { reply: false } });
    await waitFor(b.page, () => b.page.evaluate(() => window.__ws.length > 0 && window.__ws[0].sent.some((m) => m.t === 'connect')));
    await b.page.evaluate(() => window.__ws[0].push({ t: 'reject', reason: 'reverse' }));
    await waitFor(b.page, async () => (await relays(b.page)).some((x) => x.name === 'status' && x.args[1]));
    const s = (await relays(b.page)).find((x) => x.name === 'status' && x.args[1]);
    expect(s && /PC itu sedang mengendalikan PC ini/.test(s.args[0]), 'pesan penolakan: ' + JSON.stringify(s));
    expect(!(await peers(b.page)).some((x) => x), 'PC yang menolak dicatat sebagai dikendalikan: ' + JSON.stringify(await peers(b.page)));
  },

  // 15 menit tidak dipakai: PC itu berhenti menahan layarnya. Pengontrol diberi tahu tanpa mengakhiri sesi, dan
  // pemberitahuannya hilang begitu PC itu mengabari sesinya dipakai lagi.
  async 'sesi: PC yang ditinggal 15 menit dijelaskan'(ctx) {
    const { page } = await openSession(ctx, baseState());
    await waitFor(page, () => sessionUp(page));
    await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), hostInfo('ok'));
    const push = (m) => page.evaluate((x) => window.__pcs[0].dcs.ctrl.push(x), m);
    const text = () => page.textContent('#awayNote');
    expect(!(await visible(page, '#awayNote')), 'pemberitahuan tampil sebelum ada kabar');
    await push({ t: 'away', on: true });
    await waitFor(page, () => visible(page, '#awayNote'));
    if (process.env.BD_SHOT_DIR) await page.screenshot({ path: path.join(process.env.BD_SHOT_DIR, 'sesi-ditinggal.png') });
    expect(await visible(page, '#awayNote') && /ditinggal 15 menit/.test(await text()) && /boleh mati dan terkunci menurut aturan Windows/.test(await text())
      && /tetap tersambung/.test(await text()) && /Gerakkan mouse di sini untuk melanjutkan/.test(await text()), 'isi pemberitahuan: ' + await text());
    expect(await sessionUp(page), 'sesi berakhir karena ditinggal');
    // pemberitahuannya tidak menangkap mouse: gerakan di atasnya tetap sampai ke PC itu
    const sent = () => page.evaluate(() => window.__pcs[0].dcs.input.sent.length);
    const before = await sent();
    const box = await page.locator('#awayNote').boundingBox();
    // layarnya mati sebelum gambar pertama (sesi baru): posisi mouse belum bisa dihitung, tapi gerakannya tetap sampai
    await page.mouse.move(box.x + 5, box.y + box.height + 60);
    await page.mouse.move(box.x + 25, box.y + box.height + 80);
    await waitFor(page, async () => (await sent()) > before);
    const wake = await page.evaluate(() => window.__pcs[0].dcs.input.sent.at(-1));
    expect(JSON.stringify(typeof wake === 'string' ? JSON.parse(wake) : wake) === '["r",0,0]', 'gerakan sebelum ada gambar: ' + JSON.stringify(wake));
    const still = await sent();
    await page.evaluate(() => document.querySelector('#stage').dispatchEvent(new MouseEvent('mousemove', { bubbles: true, movementX: 0, movementY: 0 })));
    expect((await sent()) === still, 'mousemove tanpa gerakan dihitung sebagai orang');
    const hit = await page.evaluate(([x, y]) => !!document.elementFromPoint(x, y).closest('#awayNote'), [box.x + box.width / 2, box.y + box.height / 2]);
    expect(!hit, 'pemberitahuan menutup gambar dari mouse');
    await page.evaluate(() => { const v = document.querySelector('#video'); Object.defineProperty(v, 'videoWidth', { value: 1920, configurable: true }); Object.defineProperty(v, 'videoHeight', { value: 1080, configurable: true }); });
    await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
    await waitFor(page, async () => (await sent()) > still);
    expect((await sent()) > still, 'gerakan mouse tidak dikirim ke PC itu');
    // bersama pemberitahuan lain, keduanya terbaca
    await push({ t: 'elev', on: true, app: 'Taskmgr', svc: 'none' });
    await waitFor(page, () => visible(page, '#elevNote'));
    const [a, b] = [await page.locator('#elevNote').boundingBox(), await page.locator('#awayNote').boundingBox()];
    expect(a.y + a.height <= b.y, 'dua pemberitahuan bertumpuk: ' + JSON.stringify([a, b]));
    await push({ t: 'away', on: false });
    await waitFor(page, async () => !(await visible(page, '#awayNote')));
    expect(!(await visible(page, '#awayNote')), 'pemberitahuan tidak hilang setelah dipakai lagi');
    // pengontrol yang memilih "Mode lihat saja" tidak mengirim gerakan mouse, jadi petunjuknya berbeda
    await page.evaluate(() => document.querySelector('#bView').click());
    await push({ t: 'away', on: true });
    await waitFor(page, () => visible(page, '#awayNote'));
    expect(/matikan "Mode lihat saja".*gerakkan mouse di sini/.test(await text()), 'mode lihat: ' + await text());
  },

  // HP: sentuhan pertama hanya membangunkan PC yang ditinggal. Sebagai klik ia jatuh di tempat yang tidak terlihat: layar
  // PC itu bisa sudah mati, dan tanpa gambar posisinya tidak ikut terkirim.
  async 'sentuh: ketuk, klik ganda, tahan, drag, scroll, dan pinggiran hitam'(ctx) {
    const { page, connect, sent, tap, move, shot } = await openTouch(ctx);
    await connect(); await shot('tegak');
    // gambarnya 390 x 219 px di tengah layar: dari 290 sampai 510
    let got = await sent(() => tap(195, 400));
    expect(got.join() === 'm 0.50 0.50,b 0 1,b 0 0', 'ketukan: ' + got);
    // ketukan kedua yang meleset sedikit: titiknya sama persis, supaya Windows menghitungnya klik ganda
    await page.waitForTimeout(500);
    got = await sent(async () => { await tap(100, 400); await tap(106, 405); });
    expect(got.length === 6 && got[0] === got[3] && got[0].startsWith('m 0.26'), 'klik ganda: ' + got);
    await page.waitForTimeout(500);
    got = await sent(async () => { await tap(100, 400); await tap(200, 405); });
    expect(got.length === 6 && got[0] !== got[3], 'dua ketukan di tempat berbeda: ' + got);
    await page.waitForTimeout(500);
    got = await sent(() => tap(195, 400, 700));
    expect(got.join() === 'm 0.50 0.50,b 2 1,b 2 0', 'ditahan lalu dilepas: ' + got);
    got = await sent(() => move([[100, 400]], [[200, 420]]));
    expect(got[1] === 'b 0 1' && got[got.length - 1] === 'b 0 0' && got[got.length - 2].startsWith('m 0.51'), 'drag: ' + got);
    got = await sent(() => move([[100, 400]], [[200, 420]], { hold: 700 }));
    expect(got[1] === 'b 0 1' && got[got.length - 1] === 'b 0 0' && !got.some((m) => m.startsWith('b 2')), 'ditahan lalu digeser: ' + got);
    got = await sent(() => move([[150, 400], [250, 400]], [[150, 340], [250, 340]]));
    expect(got.filter((m) => m.startsWith('w')).length > 1 && got.every((m) => /^(m|w 0 -)/.test(m)), 'dua jari: ' + got);
    for (const y of [120, 700]) {
      got = await sent(async () => { await tap(195, y); await tap(195, y, 700); await move([[195, y]], [[195, 420]]); });
      expect(!got.length, 'sentuhan di pinggiran hitam sampai ke PC itu: ' + got);
    }
    got = await sent(() => tap(195, 515)); // sedikit di bawah taskbar: masih dianggap taskbar
    expect(got[0] === 'm 0.50 1.00' && got.length === 3, 'ketukan persis di tepi gambar: ' + got);
  },

  async 'sentuh: cubit memperbesar, satu jari menggeser gambarnya, dan ketukan tetap di tempatnya'(ctx) {
    const { page, connect, sent, tap, move, zoom, shot } = await openTouch(ctx, { viewport: { width: 800, height: 360 } });
    await connect(); await shot('mendatar');
    let got = await sent(() => move([[350, 200], [450, 200]], [[250, 200], [550, 200]]));
    let z = await zoom();
    expect(z.s > 2 && z.s < 3.2 && !got.some((m) => /^[bw]/.test(m)), 'cubit: ' + JSON.stringify([z, got]));
    expect(/perbesar|Geser satu jari/.test(await page.textContent('#toast')), 'petunjuk menggeser: ' + await page.textContent('#toast'));
    await shot('diperbesar');
    // titik yang sama di gambar tetap tersentuh di tempat ia terlihat
    const spot = () => page.evaluate(() => { const r = video.getBoundingClientRect(), k = Math.min(r.width / 1920, r.height / 1080); return [r.left + r.width / 2 + 0.1 * 1920 * k, r.top + r.height / 2 + 0.05 * 1080 * k]; }); // titik 0,60 0,55
    got = await sent(async () => tap(...await spot()));
    expect(got.join() === 'm 0.60 0.55,b 0 1,b 0 0', 'ketukan di gambar yang diperbesar: ' + got);
    await page.waitForTimeout(400);
    got = await sent(() => move([[400, 200]], [[300, 180]]));
    const y = await zoom();
    expect(!got.length && y.x < z.x - 60 && y.y < z.y - 5, 'satu jari menggeser gambar: ' + JSON.stringify([z, y, got]));
    got = await sent(async () => tap(...await spot()));
    expect(got[0] === 'm 0.60 0.55', 'ketukan sesudah digeser: ' + got);
    await move([[400, 200]], [[4000, 200]]);
    const r = await page.evaluate(() => { const v = video.getBoundingClientRect(), w = 1920 * Math.min(v.width / 1920, v.height / 1080); return v.left + (v.width - w) / 2; });
    expect(Math.abs(r) < 1.5, 'tepi kiri gambar masuk ke layar: ' + r);
    got = await sent(() => move([[400, 200]], [[340, 180]], { hold: 700 }));
    expect(got[1] === 'b 0 1' && got[got.length - 1] === 'b 0 0', 'ditahan lalu digeser di gambar yang diperbesar: ' + got);
    // keyboard HP terbuka: ukurannya tetap, dan tempat klik terakhir tetap terlihat; tertutup lagi: seperti semula
    await move([[250, 200], [550, 200]], [[380, 200], [420, 200]]);
    z = await zoom();
    expect(z.s === 1 && !z.x && !z.y, 'cubit ke dalam tidak mengembalikan gambarnya: ' + JSON.stringify(z));
    await page.waitForTimeout(400);
    await tap(400, 330);
    const wide = () => page.evaluate(() => Math.round(video.getBoundingClientRect().height * 16 / 9));
    const w0 = await wide();
    await page.tap('#ccBtn'); await page.tap('#bKeys');
    expect(!(await visible(page, '#ccMenu')), 'panelnya masih menutupi gambar saat mengetik');
    await page.setViewportSize({ width: 800, height: 190 });
    await must(page, async () => (await zoom()).s > 2);
    const click = await page.evaluate(() => { const v = video.getBoundingClientRect(), s = stage.getBoundingClientRect(); return [v.top + v.height * (330 / 360) - s.top, s.height]; });
    expect(Math.abs(await wide() - w0) < 12 && click[0] > 10 && click[0] < click[1] - 10, 'gambar selagi keyboard terbuka: ' + JSON.stringify([w0, await wide(), click]));
    await shot('keyboard-mendatar');
    await page.setViewportSize({ width: 800, height: 360 }); // keyboard ditutup dengan tombol Kembali
    await must(page, async () => (await zoom()).s === 1 && !(await visible(page, '#modBar')));
    expect(await page.evaluate(() => document.activeElement.id) !== 'kbd', 'kolom keyboard masih aktif sesudah keyboardnya tertutup');
    // HP diputar: gambarnya utuh lagi
    await move([[350, 200], [450, 200]], [[250, 200], [550, 200]]);
    await page.setViewportSize({ width: 390, height: 800 });
    await must(page, async () => (await zoom()).s === 1);
  },

  async 'sentuh: tombol pojok dan panelnya'(ctx) {
    for (const lang of ['id', 'en']) {
      const { page, connect, sent, tap, move, shot } = await openTouch(ctx, { storage: { 'bd.lang': lang } });
      await connect();
      const box = (s) => page.evaluate((x) => { const r = document.querySelector(x).getBoundingClientRect(); return [r.left, r.top, r.right, r.bottom].map(Math.round); }, s);
      await page.evaluate(() => { document.querySelector('#privGrid [data-id="black"]').click(); window.__pcs[0].dcs.ctrl.push({ t: 'privacy', ok: true, on: true, clicks: true, guard: true }); });
      for (const [width, height] of [[320, 568], [390, 800], [600, 960], [568, 320], [800, 360], [1280, 720]]) {
        await page.setViewportSize({ width, height });
        const what = lang + ' ' + width + 'x' + height + ': ';
        expect((await box('#stage')).join() === [0, 0, width, height].join(), what + 'gambarnya tidak memenuhi layar: ' + await box('#stage'));
        const knob = await box('#ccBtn');
        expect(knob.join() === [width - 56, 8, width - 8, 56].join(), what + 'tombol pojok: ' + knob);
        expect(!(await visible(page, '#hostName')) && !(await visible(page, '#bFile')), what + 'isi panelnya tampil sebelum tombolnya ditekan');
        await page.tap('#ccBtn');
        await page.evaluate(() => Promise.all(document.querySelector('#ccMenu').getAnimations().map((a) => a.finished)));
        await page.evaluate(() => { document.querySelector('#badge').textContent = 'Relay · 1200 ms'; });
        const bad = await page.evaluate(() => {
          const m = document.querySelector('#ccMenu'), M = m.getBoundingClientRect(), x = document.querySelector('#ccBtn').getBoundingClientRect(), out = [];
          if (M.left < 0 || Math.round(M.right) !== innerWidth || Math.round(M.height) !== innerHeight || m.scrollWidth > m.clientWidth) out.push('panelnya: ' + JSON.stringify([M, m.scrollWidth, m.clientWidth]));
          for (const e of m.querySelectorAll('#hostName, #badge, #privBadge, .cp-tiles > button, .cp-rail > button, .cp-seg > button')) {
            if (!e.checkVisibility()) continue;
            const r = e.getBoundingClientRect(), rg = document.createRange();
            rg.selectNodeContents(e); const t = rg.getBoundingClientRect(), n = e.id || e.textContent;
            if (r.left < M.left || r.right > M.right + 1) out.push(n + ' keluar panel');
            if (e.tagName === 'BUTTON' && (t.left < r.left - 1 || t.right > r.right + 1 || t.bottom > r.bottom + 1)) out.push(n + ' tulisannya terpotong');
            if (r.top < x.bottom && r.bottom > x.top && r.right > x.left && r.left < x.right) out.push(n + ' tertutup tombol tutup');
            if (e.tagName === 'BUTTON' && r.height < 40) out.push(n + ' terlalu kecil untuk jari');
          }
          return out;
        });
        expect(!bad.length, what + bad.join(', '));
        if (width === 390 || width === 800) await shot('panel-' + lang + '-' + width);
        // submenunya terbuka di dalam panel, juga di tablet
        await page.tap('.cm-item:has(#qcBitrate) > .cm');
        const q = await box('#qcBitrate'), M = await box('#ccMenu');
        expect(q[2] > q[0] && q[0] >= M[0] && q[2] <= M[2], what + 'submenu Kualitas di luar panel: ' + [q, M].join(' | '));
        await page.tap('.cm-item:has(#qcBitrate) > .cm');
        await page.tap('#ccBtn');
        expect(!(await visible(page, '#ccMenu')), what + 'tombol tutup tidak menutup');
      }
      if (lang === 'en') continue;
      // digeser turun di tepi kanan: tidak terbuka, dan tempatnya diingat; di layar lain ia tetap di dalam layar
      let got = await sent(() => move([[1248, 32]], [[1240, 400]]));
      expect(!got.length && !(await visible(page, '#ccMenu')) && (await box('#ccBtn'))[1] > 340, 'tombol pojok tidak ikut digeser: ' + await box('#ccBtn'));
      await page.setViewportSize({ width: 800, height: 360 });
      const low = await box('#ccBtn');
      expect(low[1] > 150 && low[3] <= 360, 'tombol pojok sesudah HP diputar: ' + low);
      await tap((low[0] + low[2]) / 2, (low[1] + low[3]) / 2);
      await must(page, () => visible(page, '#ccMenu'));
      expect((await box('#ccBtn'))[1] === 8, 'tombol tutupnya tidak di atas: ' + await box('#ccBtn'));
      // Desktop dan Semua jendela: tombolnya terkirim dan panelnya menepi
      await page.tap('.cp-rail [data-combo="MetaLeft,KeyD"]');
      got = await page.evaluate(() => JSON.stringify(window.__pcs[0].dcs.ctrl.sent.filter((m) => m.t === 'combo')));
      expect(got === '[{"t":"combo","keys":["MetaLeft","KeyD"]}]' && !(await visible(page, '#ccMenu')), 'Desktop: ' + got);
    }
  },

  async 'sentuh: mengetik dengan keyboard HP'(ctx) {
    const { page, connect } = await openTouch(ctx);
    await connect();
    const ime = await page.context().newCDPSession(page);
    // yang sampai di PC itu, dirangkai seperti kolom teks biasa
    const typed = () => page.evaluate(() => {
      let t = '';
      for (const m of window.__pcs[0].dcs.input.sent) {
        if (m[0] === 't') t += m[1];
        if (m[0] === 'k' && m[2] === 1) t = m[1] === 'Backspace' ? [...t].slice(0, -1).join('') : t + (m[1] === 'Enter' ? '\n' : '<' + m[1] + '>');
      }
      return t;
    });
    const clear = () => page.evaluate(() => { window.__pcs[0].dcs.input.sent.length = 0; });
    await page.tap('#ccBtn'); await page.tap('#bKeys');
    expect(await visible(page, '#modBar') && await page.evaluate(() => document.activeElement.id) === 'kbd', 'keyboard tidak terbuka dari panelnya');
    // kata yang masih disusun langsung terkirim, dan koreksi otomatis menggantinya
    for (const t of ['s', 'se', 'sel', 'selmat']) await ime.send('Input.imeSetComposition', { text: t, selectionStart: t.length, selectionEnd: t.length });
    expect(await typed() === 'selmat', 'kata yang sedang disusun: ' + await typed());
    await ime.send('Input.insertText', { text: 'selamat ' });
    expect(await typed() === 'selamat ', 'koreksi otomatis: ' + await typed());
    await ime.send('Input.insertText', { text: 'pagi 😀' });
    expect(await typed() === 'selamat pagi 😀', 'emoji: ' + await typed());
    const del = (n) => page.evaluate((x) => { for (let i = 0; i < x; i++) document.execCommand('delete'); }, n);
    await del(3);
    expect(await typed() === 'selamat pag', 'tombol hapus: ' + JSON.stringify(await typed()));
    await clear();
    await page.evaluate(() => document.execCommand('insertLineBreak'));
    await del(2); // menghapus yang sudah ada di PC itu, sebelum ketikan ini
    expect(await page.evaluate(() => JSON.stringify(window.__pcs[0].dcs.input.sent.filter((m) => m[2] === 1).map((m) => m[1]))) === '["Enter","Backspace","Backspace"]', 'Enter lalu hapus: ' + await page.evaluate(() => JSON.stringify(window.__pcs[0].dcs.input.sent)));
    await clear();
    await page.tap('#modBar [data-mod="ControlLeft"]'); await ime.send('Input.insertText', { text: 'a' });
    const keys = await page.evaluate(() => window.__pcs[0].dcs.input.sent.map((m) => m.slice(1).join(' ')).join());
    expect(keys === 'ControlLeft 1,KeyA 1,KeyA 0,ControlLeft 0', 'Ctrl+A dari bilah tombol: ' + keys);
    expect(await page.evaluate(() => document.activeElement.id) === 'kbd', 'keyboard-nya tertutup oleh bilah tombol');
    // teks panjang tidak menumpuk di kolom tersembunyinya
    for (let i = 0; i < 12; i++) await ime.send('Input.insertText', { text: 'kalimat yang cukup panjang untuk menguji ' });
    expect((await page.inputValue('#kbd')).length < 500, 'isi kolom keyboard: ' + (await page.inputValue('#kbd')).length);
  },

  // Aplikasi Android: yang dikerjakan jembatannya (di sini tiruan; yang asli di android/)
  async 'android: sesi, tombol Kembali, dan layar HP'(ctx) {
    const { page, connect, calls, tap } = await openTouch(ctx, { droid: true });
    const back = () => page.evaluate(() => bdBack());
    const last = async (n) => { const l = await calls(n); return l.length ? JSON.stringify(l[l.length - 1].slice(1)) : ''; };
    expect(await last('bars') === '["rgb(255, 255, 255)",false]', 'warna bar HP di dasbor: ' + await last('bars'));
    expect(!(await page.$$eval('a[href="/download"]', (l) => l.filter((e) => e.checkVisibility()).length)) && await page.evaluate(() => getComputedStyle(document.querySelector('#mainMenu a[href="/download"]')).display) === 'none', 'aplikasi HP menawarkan unduhan Windows');
    // dasbor: menu dan dialog dulu, lalu aplikasinya ke latar belakang
    await page.click('#mainMenuBtn');
    expect(await back() === true && !(await visible(page, '#mainMenu')), 'Kembali tidak menutup menu');
    await page.evaluate(() => { document.querySelector('#mainMenu [data-go="about"]').click(); });
    expect(/0\.2\.0/.test(await page.textContent('#aboutRows')), 'Tentang: ' + await page.textContent('#aboutRows'));
    expect(await back() === true && !(await visible(page, '#aboutModal')) && await back() === false, 'Kembali di dasbor');
    expect(!(await calls('session')).length, 'dasbor dianggap sesi');

    await connect();
    await must(page, async () => await last('session') === '[true,"PC-KANTOR"]');
    expect(/^\["rgb\((\d+), (\d+), (\d+)\)",true\]$/.test(await last('bars')), 'warna bar HP di sesi: ' + await last('bars'));
    await page.tap('#ccBtn');
    expect(!(await visible(page, '#bFull')) && await visible(page, '#bLand') && await visible(page, '#bReport'), 'isi panel di aplikasi');
    expect(await last('landscape') === '[true]' && await page.evaluate(() => document.querySelector('#bLand').classList.contains('on')), 'sesi tidak dibuka mendatar: ' + await last('landscape'));
    await page.tap('#bLand');
    expect(await last('landscape') === '[false]' && !(await page.evaluate(() => document.querySelector('#bLand').classList.contains('on'))), 'Selalu mendatar tidak bisa dimatikan: ' + await last('landscape'));
    expect(await back() === true && !(await visible(page, '#ccMenu')), 'Kembali tidak menutup panel');
    await page.tap('#ccBtn'); await page.tap('#bKeys');
    expect(await back() === true && !(await visible(page, '#modBar')) && await page.evaluate(() => S.connected), 'Kembali saat mengetik');
    await page.tap('#ccBtn'); await page.tap('#bFile'); await must(page, () => visible(page, '#fm'));
    expect(await back() === true && !(await visible(page, '#fm')), 'Kembali tidak menutup Transfer file');
    // sekali = peringatan, dua kali = putus; yang kedua terlambat dihitung sebagai yang pertama
    expect(await back() === true && await page.evaluate(() => S.connected) && /sekali lagi untuk memutus/.test(await page.textContent('#toast')), 'Kembali yang pertama memutus sesi');
    await tap(195, 400);
    expect(await back() === true && !(await page.evaluate(() => S.connected)), 'Kembali yang kedua tidak memutus sesi');
    await must(page, async () => await last('session') === '[false,""]');
    // sesi berikutnya memakai pilihan yang tersimpan
    await page.evaluate(() => { window.__pcs.length = 0; window.__droid.calls.length = 0; });
    await connect();
    await must(page, async () => await last('landscape') === '[false]');
    // ke aplikasi lain: sebentar tidak apa-apa, lebih dari 3 menit diputus
    const away = (on) => page.evaluate((x) => { Object.defineProperty(document, 'hidden', { value: x, configurable: true }); document.dispatchEvent(new Event('visibilitychange')); }, on);
    await page.clock.install();
    await away(true); await page.clock.fastForward(170000); await away(false); await page.clock.fastForward(60000);
    expect(await page.evaluate(() => S.connected), 'pindah aplikasi sebentar memutus sesi');
    await away(true); await page.evaluate(() => { FM.busy = true; }); await page.clock.fastForward(200000);
    expect(await page.evaluate(() => S.connected), 'kiriman file terputus karena pindah aplikasi');
    await page.evaluate(() => { FM.busy = false; }); await page.clock.fastForward(30000);
    expect(!(await page.evaluate(() => S.connected)), 'sesi yang ditinggal tidak diputus');
  },

  async 'android: clipboard dan file'(ctx) {
    const { page, connect, calls } = await openTouch(ctx, { droid: true });
    await connect();
    const push = (m) => page.evaluate((x) => window.__pcs[0].dcs.ctrl.push(x), m);
    const D = (f) => page.evaluate(f);
    // disalin di PC itu: masuk ke clipboard HP, dan tidak dikirim balik
    await push({ t: 'clip', text: 'dari PC' });
    await must(page, () => D(() => window.__droid.clip === 'dari PC'));
    const clips = () => page.evaluate(() => window.__pcs[0].dcs.input.sent.filter((m) => m[0] === 'c').map((m) => m[1]).join('|'));
    await D(() => window.dispatchEvent(new Event('focus')));
    await page.waitForTimeout(100);
    expect(await clips() === '', 'salinan PC itu dikirim balik: ' + await clips());
    // isi clipboard HP hanya dibaca bila berubah: Android menampilkan pemberitahuan tiap kali
    const n = (await calls('clip')).length;
    for (let i = 0; i < 3; i++) await D(() => window.dispatchEvent(new Event('focus')));
    expect((await calls('clip')).length === n, 'clipboard HP dibaca tanpa perubahan');
    await D(() => { window.__droid.clip = 'dari HP'; window.__droid.at++; window.dispatchEvent(new Event('focus')); });
    await must(page, async () => await clips() === 'dari HP');

    // gambar yang disalin di PC itu dan unduhan lain: disimpan lewat aplikasinya, utuh
    const size = 1000 * 1000 + 7;
    await page.evaluate((k) => {
      const b = new Uint8Array(k); for (let i = 0; i < k; i++) b[i] = (i * 31) & 255;
      const a = document.createElement('a'); a.href = URL.createObjectURL(new Blob([b], { type: 'application/pdf' })); a.download = 'laporan 1.pdf'; a.click(); setTimeout(() => URL.revokeObjectURL(a.href), 60000);
    }, size);
    await must(page, () => D(() => window.__droid.files[1] && window.__droid.files[1].done));
    const f = await page.evaluate(() => { const x = window.__droid.files[1], b = atob(x.b64); let ok = true; for (let i = 0; i < b.length; i++) if (b.charCodeAt(i) !== ((i * 31) & 255)) { ok = false; break; } return [x.name, x.mime, b.length, ok]; });
    expect(f.join() === `laporan 1.pdf,application/pdf,${size},true`, 'file yang disimpan: ' + f);
    expect(/laporan 1\.pdf tersimpan di folder Download/.test(await page.textContent('#toast')), 'kabar simpan: ' + await page.textContent('#toast'));
    await page.tap('#toast button');
    expect(JSON.stringify(await calls('view')) === '[["view","1"]]', 'Buka: ' + JSON.stringify(await calls('view')));
    await page.evaluate(() => { window.__droid.full = true; const a = document.createElement('a'); a.href = URL.createObjectURL(new Blob(['x'])); a.download = 'penuh.txt'; document.body.append(a); a.click(); a.remove(); });
    await must(page, async () => /penuh\.txt tidak bisa disimpan/.test(await page.textContent('#toast')));
    // Android 9 ke bawah: ditanya izinnya dulu, dan sesudah diizinkan filenya langsung disimpan
    const get = (n) => page.evaluate((x) => { const a = document.createElement('a'); a.href = URL.createObjectURL(new Blob(['x'])); a.download = x; a.click(); }, n);
    await page.evaluate(() => { Object.assign(window.__droid, { full: false, may: false, say: false }); });
    await get('ditolak.txt');
    await must(page, async () => /ditolak\.txt belum disimpan\. Izinkan/.test(await page.textContent('#toast')));
    await page.evaluate(() => { window.__droid.say = true; });
    await get('boleh.txt');
    await must(page, async () => /boleh\.txt tersimpan/.test(await page.textContent('#toast')));
    expect((await calls('askSave')).length === 2 && !(await page.evaluate(() => Object.values(window.__droid.files).some((x) => x.name === 'ditolak.txt'))), 'izin penyimpanan');
  },

  // Google di aplikasi Android: halamannya di browser HP, dan browsernya kembali lewat fargrip:// (MainActivity.came)
  async 'android: masuk dengan Google lewat browser'(ctx) {
    const bridge = (pg) => pg.addInitScript(() => {
      const D = window.__droid = { opened: [], back: localStorage.getItem('uji-kembali') || '' }, no = () => {};
      window.FarGripAndroid = { version: () => '0.3.0', web: () => '2.0.5', lang: () => 'id', session: no, bars: no, landscape: no, useHub: no, clipAt: () => '', sys: () => JSON.stringify({ hp: 'Pixel 8' }), log: () => '',
        browse: (u) => D.opened.push(u), google: () => { const b = D.back; D.back = ''; localStorage.removeItem('uji-kembali'); return b; } };
      const now = Date.now.bind(Date); window.__skew = 0; Date.now = () => now() + window.__skew;
    });
    let { page, H, acct } = await openGoogle(ctx, { before: bridge });
    const opened = () => page.evaluate(() => window.__droid.opened);
    const arrive = (s, twice) => page.evaluate(([x, n]) => { while (n--) { window.__droid.back = x; bdGoogle(); } }, [s, twice ? 2 : 1]);
    await page.click('#helloIn'); await must(page, () => visible(page, '#authGoogle')); await page.click('#authGoogle');
    await must(page, async () => (await page.textContent('#authGCode')) === 'K7F-3QX');
    expect((await opened()).length === 1 && (await opened())[0].endsWith('/google/' + G_FLOW) && H.starts[0].app === 'droid' && H.starts[0].name === 'Pixel 8', JSON.stringify([await opened(), H.starts]));
    await page.click('#authGo'); await must(page, async () => (await opened()).length === 2);
    await arrive('c'.repeat(32) + '/' + G_TICKET); await page.waitForTimeout(150);
    expect(!H.finishes.length && await visible(page, '#authGCode'), 'permintaan lain diterima');
    await arrive(G_FLOW + '/' + G_TICKET);
    await gList(page);
    expect((await acct()).token === 'gtok-web' && await page.evaluate(() => !!localStorage.getItem('bd.webacct')), 'tidak masuk, atau harus masuk lagi tiap dibuka');
    // aplikasinya ditutup HP selagi browsernya di depan
    ({ page, H, acct } = await openGoogle(ctx, { before: bridge }));
    await page.click('#helloIn'); await must(page, () => visible(page, '#authGoogle')); await page.click('#authGoogle'); await must(page, () => visible(page, '#authGCode'));
    await page.evaluate((x) => localStorage.setItem('uji-kembali', x), G_FLOW + '/' + G_TICKET); await page.reload();
    await gList(page);
    // ditutup selagi hub ditanya: dilanjutkan begitu dibuka lagi. Tautannya yang datang dua kali tidak membuang masuknya
    ({ page, H, acct } = await openGoogle(ctx, { before: bridge }));
    await page.click('#helloIn'); await must(page, () => visible(page, '#authGoogle')); await page.click('#authGoogle'); await must(page, () => visible(page, '#authGCode'));
    H.mute = true; await arrive(G_FLOW + '/' + G_TICKET); await must(page, async () => H.finishes.length === 1);
    H.mute = false; await page.reload(); await gList(page);
    ({ page, H, acct } = await openGoogle(ctx, { before: bridge }));
    await page.click('#helloIn'); await must(page, () => visible(page, '#authGoogle')); await page.click('#authGoogle'); await must(page, () => visible(page, '#authGCode'));
    await arrive(G_FLOW + '/' + G_TICKET, true); await gList(page); await arrive(G_FLOW + '/' + G_TICKET); await page.waitForTimeout(200);
    expect(H.finishes.length === 1 && (await acct()).token === 'gtok-web' && !(await visible(page, '#authModal')), 'tautan yang sama dipakai dua kali: ' + H.finishes.length);
    // ditinggalkan: membuka browsernya lagi sesudah 10 menit, atau menunggu setengah jam, mengatakan bahwa permintaannya berakhir
    for (const late of [11, 31]) {
      ({ page, H, acct } = await openGoogle(ctx, { before: bridge }));
      await page.click('#helloIn'); await must(page, () => visible(page, '#authGoogle')); await page.click('#authGoogle'); await must(page, () => visible(page, '#authGCode'));
      await page.evaluate((m) => { window.__skew = m * 60000; }, late);
      if (late === 11) { await page.waitForTimeout(1200); expect(await visible(page, '#authGCode'), 'berhenti menunggu selagi orangnya bisa sedang menyetujui'); await page.click('#authGo'); }
      await must(page, async () => /kedaluwarsa/.test(await page.textContent('#authErr')) && await visible(page, '#authEmail'));
      expect((await opened()).length === 1, 'permintaan yang sudah berakhir dibuka lagi');
    }
    // "Masuk / Daftar" ditekan selagi menunggu: yang ditunggu ditinggalkan, dan formnya tidak berganti sendiri lagi
    await page.click('#authGoogle'); await must(page, () => visible(page, '#authGCode'));
    await page.evaluate(() => document.querySelector('#sideAcct').click()); await page.waitForTimeout(1300);
    expect(await visible(page, '#authEmail') && !(await visible(page, '#authGCode')), 'form masuknya berganti sendiri');
    // tombol Kembali HP: dari menunggu Google ke formnya, lalu ke layar sambutan, lalu ke latar belakang
    await page.click('#authGoogle'); await must(page, () => visible(page, '#authGCode'));
    const back = () => page.evaluate(() => bdBack());
    expect(await back() === true && await visible(page, '#authEmail') && !(await visible(page, '#authGCode')), 'Kembali selagi menunggu Google');
    expect(await back() === true && await visible(page, '#hello') && !(await visible(page, '#authModal')) && await back() === false, 'Kembali dari form masuk');
    // APK lama belum bisa menerima kembalinya: tombolnya tidak ditawarkan
    ({ page } = await openGoogle(ctx, { before: async (pg) => { await bridge(pg); await pg.addInitScript(() => { delete window.FarGripAndroid.browse; delete window.FarGripAndroid.google; }); } }));
    await page.click('#helloIn'); await must(page, () => visible(page, '#authEmail')); await page.waitForTimeout(200);
    expect(!(await visible(page, '#authG')), 'tombolnya tampil di APK lama');
  },

  async 'android: versi tampilan, bahasa, dan lapor bug'(ctx) {
    for (const [hub, file, want] of [['2.0.6', 200, true], ['2.0.5', 200, false], ['2.0.6', 404, false], ['2.0.4', 200, false], ['0.3.0', 200, true]]) { // 0.3.0 sesudah 2.0.10
      const { page, calls } = await openTouch(ctx, { droid: true, routes: {
        '/api/version': (req, res, b, json) => json({ hub, latest: hub, web: 'x' }),
        '/droid.js': (req, res) => { res.writeHead(file === 200 || !/\?hub/.test(req.url) ? 200 : 404, { 'Content-Type': 'text/javascript' }); res.end(req.method === 'HEAD' ? undefined : fs.readFileSync(path.join(WEB, 'droid.js'))); },
      } });
      await must(page, async () => (await calls('useHub')).length === 1);
      expect(JSON.stringify(await calls('useHub')) === JSON.stringify([['useHub', want]]), `hub ${hub}, droid.js ${file}: ` + JSON.stringify(await calls('useHub')));
    }
    const reports = [];
    const { page, connect } = await openTouch(ctx, { droid: true, routes: { '/api/feedback': (req, res, body, json) => { reports.push(body); json({ ref: 'FB-1234' }); } } });
    // WebView yang tidak mengenal H.264: sebabnya disebutkan, bukan layar hitam saja; yang mengenal tidak diberi pesan itu
    const cannot = async () => /tidak bisa memutar video H\.264/.test(await page.textContent('#toast'));
    await page.evaluate(() => { window.__droid.codecs = ['video/VP8', 'video/rtx']; });
    await connect();
    expect(await cannot(), 'tanpa H.264 tidak dijelaskan: ' + await page.textContent('#toast'));
    await page.evaluate(() => { endSession(''); window.__pcs.length = 0; window.__droid.codecs.push('video/H264'); document.querySelector('#toast').textContent = ''; });
    await connect();
    expect(!(await cannot()), 'pesan H.264 di HP yang bisa memutarnya');
    await page.tap('#ccBtn'); await page.tap('#bReport');
    await must(page, async () => /log dari HP/.test(await page.textContent('#fbPrev')));
    await page.fill('#fbText', 'gambarnya berhenti saat HP diputar');
    await page.tap('#fbGo');
    await must(page, async () => /FB-1234/.test(await page.textContent('#fbRef')) && await visible(page, '#fbDone'));
    const r = reports[0];
    expect(reports.length === 1 && r.kind === 'bug' && r.log === 'log dari HP' && r.sys.hp === 'Pixel 8' && r.sys.asal === 'sesi' && r.sys.akun === 'gilang@contoh.id' && Object.values(r.sys).every((v) => typeof v === 'string'), 'laporannya: ' + JSON.stringify(reports));
    expect(await page.evaluate(() => bdBack()) === true && !(await visible(page, '#fbModal')) && await page.evaluate(() => S.connected), 'Kembali tidak menutup dialog laporan');
    // tanpa akun: halaman masuk, dengan "Tetap masuk" sudah tercentang
    const t = await openTouch(ctx, { droid: true, account: false });
    expect(await t.page.isChecked('#authKeep') && !(await t.page.$$eval('a[href="/download"]', (l) => l.filter((e) => e.checkVisibility()).length)), 'halaman masuk di aplikasi');
  },

  async 'sentuh: mode trackpad'(ctx) {
    const { page, connect, send, sent, tap, move, zoom, shot } = await openTouch(ctx, { viewport: { width: 800, height: 360 } });
    await connect();
    await page.tap('#ccBtn');
    expect(!(await visible(page, '#bGame')) && !(await visible(page, '#bLand')), 'menu yang tidak berguna di browser HP tampil');
    await page.tap('#bPad'); await shot('panel-mendatar');
    expect(/Geser jari untuk menggerakkan/.test(await page.textContent('#toast')) && await visible(page, '#padCur'), 'mode trackpad tidak menyala');
    let got = await sent(() => tap(200, 300)); // di luar panelnya: hanya menutupnya
    expect(!got.length && !(await visible(page, '#ccMenu')), 'menutup panel mengeklik PC itu: ' + got);
    got = await sent(() => tap(700, 300));
    expect(got.join() === 'm 0.50 0.50,b 0 1,b 0 0', 'ketukan di trackpad: ' + got);
    got = await sent(() => move([[600, 100]], [[540, 160]]));
    const p = () => page.evaluate(() => { const c = document.querySelector('#padCur').getBoundingClientRect(), v = stage.getBoundingClientRect(); return [c.left - v.left, c.top - v.top]; });
    const [x, y] = got[got.length - 1].split(' ').slice(1).map(Number);
    expect(got.every((m) => m.startsWith('m ')) && x < 0.5 && y > 0.5, 'kursor: ' + got);
    const at = await p(), want = [400 + (x - 0.5) * 640, 180 + (y - 0.5) * 360];
    expect(Math.hypot(at[0] - want[0], at[1] - want[1]) < 8, 'kursornya digambar di tempat lain: ' + JSON.stringify([at, want]));
    await shot('trackpad');
    got = await sent(async () => { await send('touchStart', [500, 200]); await send('touchStart', [500, 200], [580, 200]); await send('touchEnd', [500, 200]); await send('touchEnd'); });
    expect(got.join() === got[0] + ',b 2 1,b 2 0' && got[0].startsWith('m '), 'dua jari diketuk = klik kanan: ' + got);
    got = await sent(() => move([[600, 100]], [[660, 100]], { hold: 700 }));
    expect(got[1] === 'b 0 1' && got[got.length - 1] === 'b 0 0', 'ditahan lalu digeser: ' + got);
    // diperbesar: gambarnya mengikuti kursor
    await move([[350, 200], [450, 200]], [[250, 200], [550, 200]]);
    for (let i = 0; i < 8; i++) await move([[500, 200]], [[100, 200]]);
    const q = await p(), z = await zoom();
    expect(z.s > 2 && z.x > 100 && q[0] > -5 && q[0] < 800, 'gambar tidak mengikuti kursor: ' + JSON.stringify([q, z]));
    // bentuk kursor PC itu ikut
    await page.evaluate(() => window.__pcs[0].dcs.ctrl.push({ t: 'cursor', css: 'text' }));
    expect(await page.evaluate(() => document.querySelector('#padCur use').getAttribute('href')) === '#s-tiang', 'kursor teks tidak ikut');
    await page.evaluate(() => window.__pcs[0].dcs.ctrl.push({ t: 'cursor', hidden: true }));
    expect(!(await visible(page, '#padCur')), 'kursor yang disembunyikan PC itu tetap digambar');
  },

  async 'sesi: di HP sentuhan pertama hanya membangunkan PC yang ditinggal'(ctx) {
    const hp = {
      open: (s, before, q) => ctx.open(s, async (pg) => {
        await before(pg);
        await pg.setViewportSize({ width: 390, height: 844 });
        await pg.addInitScript(() => {
          const mm = window.matchMedia.bind(window);
          window.matchMedia = (x) => (x === '(pointer: coarse)' ? { matches: true, addEventListener() {} } : mm(x));
          Object.defineProperty(window, 'chrome', { value: {} }); // browser biasa, bukan aplikasi
        });
      }, q),
    };
    const { page } = await openSession(hp, baseState());
    await page.evaluate(() => { connect('444555666', '', 'wss://hub.contoh.id'); });
    await waitFor(page, () => page.evaluate(() => S.connected), 8000);
    await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), hostInfo('ok'));
    const away = (on) => page.evaluate((x) => window.__pcs[0].dcs.ctrl.push({ t: 'away', on: x }), on);
    // fingers = jumlah jari; tahan = ditahan melewati batas klik kanan; geser = digeser seperti drag
    const touch = (o = {}) => page.evaluate(async ({ fingers = 1, tahan, geser }) => {
      const sent = window.__pcs[0].dcs.input.sent, from = sent.length, st = document.querySelector('#stage');
      const ev = (t, id, x) => st.dispatchEvent(new PointerEvent(t, { pointerId: id, pointerType: 'touch', clientX: x, clientY: 400, bubbles: true, cancelable: true }));
      for (let i = 1; i <= fingers; i++) ev('pointerdown', i, 100 * i);
      if (tahan) await new Promise((ok) => setTimeout(ok, 700));
      if (geser) ev('pointermove', 1, 180);
      for (let i = 1; i <= fingers; i++) ev('pointerup', i, 100 * i);
      return JSON.stringify(sent.slice(from));
    }, o);
    const wake = '[["r",0,0]]';
    await away(true);
    await waitFor(page, () => visible(page, '#awayNote'));
    expect(/Sentuh gambar PC itu untuk melanjutkan/.test(await page.textContent('#awayNote')), 'petunjuk di HP: ' + await page.textContent('#awayNote'));
    for (const o of [{}, { tahan: true }, { geser: true }, { fingers: 2 }]) {
      const got = await touch(o);
      expect(got === wake, 'sentuhan ' + JSON.stringify(o) + ' tanpa gambar: ' + got);
    }
    await page.evaluate(() => { const v = document.querySelector('#video'); Object.defineProperty(v, 'videoWidth', { value: 1920, configurable: true }); Object.defineProperty(v, 'videoHeight', { value: 1080, configurable: true }); });
    let got = await touch();
    expect(got === wake, 'sentuhan dengan gambar terakhir: ' + got);
    await away(false);
    await waitFor(page, async () => !(await visible(page, '#awayNote')));
    got = await touch();
    expect(/^\[\["m",[\d.]+,[\d.]+\],\["b",0,1\],\["b",0,0\]\]$/.test(got), 'sentuhan setelah dipakai lagi harus klik: ' + got);
    await page.evaluate(() => document.querySelector('#bView').click());
    await away(true);
    await waitFor(page, () => visible(page, '#awayNote'));
    expect(/matikan "Mode lihat saja".*sentuh gambar PC itu/.test(await page.textContent('#awayNote')), 'mode lihat di HP: ' + await page.textContent('#awayNote'));
  },

  // Gerak mouse punya kanal sendiri yang tidak mengirim ulang; aturan urutannya ada di moveorder.go. Klik dan tombol tetap di kanal
  // andal, didahului gerakan terakhir. PC versi lama tidak membuka kanal itu: semuanya lewat kanal andal, tanpa pesan baru.
  async 'sesi: gerak mouse lewat kanal sendiri, klik tetap di kanal andal'(ctx) {
    const mulai = async (channels, viewOnly = false) => {
      const { page } = await openSession(ctx, baseState(), { host: { channels } });
      await waitFor(page, () => sessionUp(page));
      await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), { ...hostInfo('ok'), viewOnly });
      await page.evaluate(() => {
        const v = document.querySelector('#video'), st = document.querySelector('#stage');
        Object.defineProperty(v, 'videoWidth', { value: 1000 }); Object.defineProperty(v, 'videoHeight', { value: 500 });
        st.getBoundingClientRect = () => ({ left: 0, top: 0, width: 1000, height: 500 });
        window.__ev = (t, x, o) => st.dispatchEvent(new MouseEvent(t, { bubbles: true, cancelable: true, clientX: x, clientY: 250, ...o }));
        // salinan klik dan tombol (["x", ...]) di __copies: diuji tersendiri
        window.__copies = [];
        window.__sent = () => ['input', 'move'].map((l) => { const c = window.__pcs[0].dcs[l]; if (!c) return ''; const all = c.sent.splice(0); window.__copies.push(...all.filter((m) => m[0] === 'x')); return JSON.stringify(all.filter((m) => m[0] !== 'x')); });
      });
      return page;
    };
    const langkah = (page) => page.evaluate(() => {
      window.__ev('mousemove', 100); window.__ev('mousemove', 200);
      window.__ev('mousedown', 200, { button: 0 });
      window.__ev('mousemove', 300);
      window.__ev('mouseup', 300, { button: 0 });
      return window.__sent();
    });
    const sama = (got, want, what) => expect(got[0] === want[0] && got[1] === want[1], what + ': ' + JSON.stringify(got));

    const page = await mulai(['input', 'move', 'ctrl', 'file']);
    sama(await langkah(page), ['[["nop"],["m",0.2,0.5,3],["b",0,1],["m",0.3,0.5,4],["b",0,0]]',
      '[["m",0.1,0.5,1,1],["m",0.2,0.5,2,1],["m",0.3,0.5,4,2]]'], 'gerak, klik, dan seret');
    // mouse berhenti: posisi terakhir, yang bisa saja hilang, dikirim sekali lagi lewat kanal andal
    await page.evaluate(() => window.__ev('mousemove', 400));
    await waitFor(page, () => page.evaluate(() => window.__pcs[0].dcs.input.sent.length > 0));
    await page.waitForTimeout(150);
    sama(await page.evaluate(() => window.__sent()), ['[["m",0.4,0.5,5]]', '[["m",0.4,0.5,5,3]]'], 'mouse berhenti');
    // roda dan tombol juga di posisi terakhir
    sama(await page.evaluate(() => {
      window.__ev('mousemove', 500); document.querySelector('#stage').dispatchEvent(new WheelEvent('wheel', { deltaY: 100, bubbles: true, cancelable: true }));
      window.__ev('mousemove', 600); sendKey('KeyA', true); sendKey('KeyA', false);
      return window.__sent();
    }), ['[["m",0.5,0.5,6],["w",0,-120],["m",0.6,0.5,7],["k","KeyA",1],["k","KeyA",0]]', '[["m",0.5,0.5,6,3],["m",0.6,0.5,7,4]]'], 'roda dan tombol');
    // mode game: jumlah geraknya, jadi yang hilang terbawa pesan berikutnya
    sama(await page.evaluate(() => {
      let di = document.querySelector('#stage');
      Object.defineProperty(document, 'pointerLockElement', { configurable: true, get: () => di });
      S.game = true;
      window.__ev('mousemove', 0, { movementX: 5, movementY: -2 }); window.__ev('mousemove', 0, { movementX: 3, movementY: 1 });
      window.__ev('mousedown', 0, { button: 2 });
      window.__ev('mousemove', 0, { movementX: -10, movementY: 0 });
      S.game = false; di = null;
      window.__ev('mousemove', 700);
      return window.__sent();
    }), ['[["nop"],["R",8,-1,9],["b",2,1],["R",-2,-1,10],["nop"]]', '[["R",5,-2,8,7],["R",8,-1,9,7],["R",-2,-1,10,8],["m",0.7,0.5,11,9]]'], 'mode game');
    // Yang mengabarkan gerakannya saat itu juga (pointerrawupdate) menggantikan mousemove, yang menunggu gambar layar berikutnya. Paling
    // sering tiap 4 ms, dan yang masih menunggu mendahului klik.
    const cepat = await mulai(['input', 'move', 'ctrl', 'file']);
    await cepat.evaluate(() => {
      window.__raw = (x, o) => document.querySelector('#stage').dispatchEvent(new PointerEvent('pointerrawupdate', { bubbles: true, pointerType: 'mouse', clientX: x, clientY: 250, ...o }));
    });
    sama(await cepat.evaluate(() => {
      window.__raw(50, { pointerType: 'pen' }); window.__ev('mousemove', 100); // pena punya jalannya sendiri, dan tidak mematikan mousemove
      window.__raw(200); window.__raw(300); window.__ev('mousemove', 300);
      window.__ev('mousedown', 300, { button: 0 });
      return window.__sent();
    }), ['[["nop"],["m",0.3,0.5,4],["b",0,1]]', '[["m",0.1,0.5,1,1],["m",0.2,0.5,2,1],["m",0.3,0.5,3,1]]'], 'gerakan saat itu juga');
    const jejak = await cepat.evaluate(async () => {
      await new Promise((ok) => setTimeout(ok, 100));
      window.__sent();
      let di = document.querySelector('#stage');
      Object.defineProperty(document, 'pointerLockElement', { configurable: true, get: () => di });
      S.game = true;
      const end = performance.now() + 100;
      let n = 0;
      while (performance.now() < end) { window.__raw(0, { movementX: 1, movementY: -2 }); n++; await new Promise((ok) => { const c = new MessageChannel(); c.port1.onmessage = ok; c.port2.postMessage(0); }); }
      await new Promise((ok) => setTimeout(ok, 20));
      S.game = false; di = null;
      return { n, sent: JSON.parse(window.__sent()[1]) };
    });
    const akhir = jejak.sent.at(-1);
    expect(jejak.sent.length >= 8 && jejak.sent.length <= 30 && jejak.n > 60, 'mouse game: ' + jejak.n + ' gerakan menjadi ' + jejak.sent.length + ' kiriman');
    expect(akhir[0] === 'R' && akhir[1] === jejak.n && akhir[2] === -2 * jejak.n, 'gerakannya ada yang hilang: ' + JSON.stringify(akhir) + ' dari ' + jejak.n);
    // tombol yang ditahan: ulangannya ditandai, dan seperti isi clipboard tidak ikut dihitung, jadi gerakan tidak menunggunya
    await page.waitForTimeout(150);
    sama(await page.evaluate(() => {
      window.__sent();
      sendKey('KeyW', true); window.__ev('mousemove', 550); sendKey('KeyW', true); sendIn('c', 'x'); window.__ev('mousemove', 650); sendKey('KeyW', false);
      return window.__sent();
    }), ['[["k","KeyW",1],["k","KeyW",1,1],["c","x"],["m",0.65,0.5,13],["k","KeyW",0]]', '[["m",0.55,0.5,12,10],["m",0.65,0.5,13,10]]'], 'tombol ditahan');
    // Klik, roda, dan tombol disalin lewat kanal gerak mouse: langsung, lalu tiga kali lagi dalam 100 ms, dengan posisinya
    const salinan = (page, f) => page.evaluate(async (src) => {
      window.__sent(); window.__copies = [];
      const c = window.__pcs[0].dcs.move, real = c.send, start = performance.now(), at = [], was = S.mv.clips;
      c.send = function (d) { at.push(Math.round(performance.now() - start)); return real.call(this, d); };
      const io = [];
      await (0, eval)('(' + src + ')')(() => io.push(JSON.parse(window.__sent()[0])));
      await new Promise((ok) => setTimeout(ok, 250));
      delete c.send;
      window.__sent();
      return { copies: window.__copies, at, io, acts: S.mv.acts, clips: S.mv.clips, was, seq: S.mv.seq };
    }, f.toString());
    await page.waitForTimeout(150);
    let v = await salinan(page, () => { window.__ev('mousedown', 250, { button: 0 }); });
    const klik = JSON.stringify(['x', v.acts, v.clips, ['m', 0.25, 0.5, v.seq], ['b', 0, 1]]);
    expect(v.copies.length === 4 && v.copies.every((m) => JSON.stringify(m) === klik), 'salinan klik: ' + JSON.stringify(v));
    expect(v.at[0] < 15 && v.at[1] - v.at[0] >= 15 && v.at[3] - v.at[1] >= 60 && v.at[3] < 180, 'waktunya: ' + v.at);
    // yang tertulis bersamaan satu paket, dan yang barusan ikut lagi selama belum empat kali
    v = await salinan(page, async () => { window.__ev('mouseup', 250, { button: 0 }); await new Promise((ok) => setTimeout(ok, 5)); sendKey('ControlLeft', true); sendKey('KeyC', true); });
    expect(JSON.stringify(v.copies[1]) === JSON.stringify(['x', v.acts - 2, v.clips, ['m', 0.25, 0.5, v.seq], ['b', 0, 0], ['k', 'ControlLeft', 1], ['k', 'KeyC', 1]]) && v.copies.length === 5,
      'yang beruntun: ' + JSON.stringify(v.copies));
    // sesudah isi clipboard: hitungannya naik, dan yang sebelumnya tidak disalin lagi
    v = await salinan(page, () => { sendKey('KeyC', false); sendIn('c', 'isi'); sendKey('KeyV', true); });
    expect(v.clips === v.was + 1 && v.copies.length === 4 && v.copies.every((m) => m[1] === v.acts && m[2] === v.clips && m.at(-1)[1] === 'KeyV' && !JSON.stringify(m).includes('KeyC')), 'sesudah clipboard: ' + JSON.stringify(v.copies));
    v = await salinan(page, () => { sendIn('t', 'x'.repeat(600)); });
    expect(!v.copies.length, 'teks panjang ikut disalin');
    // ulangan tombol: lewat kanal andal ke PC yang belum mengenalnya, selain itu hanya sekali lewat kanal gerak mouse
    const tahan = (sent) => { sendKey('KeyV', true); sent(); };
    v = await salinan(page, tahan);
    expect(JSON.stringify(v.io) === '[[["k","KeyV",1,1]]]' && !v.copies.length, 'ulangan ke PC yang belum mengenalnya: ' + JSON.stringify(v));
    await page.evaluate(() => { S.info = { ...S.info, caps: [...(S.info.caps || []), 'early'] }; });
    v = await salinan(page, tahan);
    expect(JSON.stringify(v.io) === '[[]]' && JSON.stringify(v.copies) === JSON.stringify([['x', v.acts + 1, v.clips, ['k', 'KeyV', 1, 1]]]), 'ulangan tombol: ' + JSON.stringify(v));
    // klik pertama tanpa gerakan sebelumnya (layar sentuh): posisinya bernomor juga, kalau tidak salinannya jatuh di posisi yang lama
    const sentuh = await mulai(['input', 'move', 'ctrl', 'file']);
    v = await salinan(sentuh, () => { window.__ev('mousedown', 400, { button: 0 }); });
    expect(JSON.stringify(v.copies.at(-1)) === '["x",1,0,["nop"],["m",0.4,0.5,1],["b",0,1]]', 'klik pertama: ' + JSON.stringify(v.copies));
    // lihat saja: tidak ada yang dikirim, juga posisi terakhir yang masih menunggu
    await page.evaluate(() => document.querySelector('#bView').click());
    await page.evaluate(() => { window.__sent(); window.__ev('mousemove', 800); window.__ev('mousedown', 800, { button: 0 }); window.__ev('mouseup', 800, { button: 0 }); });
    await page.waitForTimeout(150);
    sama(await page.evaluate(() => { window.__copies = []; return window.__sent(); }), ['[]', '[]'], 'lihat saja');
    expect(!(await page.evaluate(() => window.__copies.length)), 'lihat saja, tetapi kliknya disalin');

    const lama = await mulai(['input', 'ctrl', 'file']);
    sama(await langkah(lama), ['[["m",0.1,0.5],["m",0.2,0.5],["m",0.2,0.5],["b",0,1],["m",0.3,0.5],["b",0,0]]', ''], 'PC versi lama');
    await lama.waitForTimeout(150);
    sama(await lama.evaluate(() => window.__sent()), ['[]', ''], 'PC versi lama, mouse berhenti');
    const lihat = await mulai(['input', 'move', 'ctrl', 'file'], true);
    await langkah(lihat);
    await lihat.waitForTimeout(150);
    sama(await lihat.evaluate(() => window.__sent()), ['[]', '[]'], 'PC yang hanya mengizinkan melihat');
  },

  // Sambung lewat alamat: ID-nya menurut PC di alamat itu. Yang menjawab dengan ID PC ini padahal bukan PC ini ditolak
  // (sesinya akan tercatat sebagai sesi ke PC ini sendiri); alamat PC ini sendiri dan ID lain tetap disambungkan.
  async 'mulai sesi: PC di alamat lain yang mengaku memakai ID PC ini ditolak'(ctx) {
    const { page } = await ctx.open(baseState());
    let id = '111 222 333';
    await page.route(/^http:\/\/192\.168\.1\.(5|9):8780\/api\/id/, (r) => r.fulfill({ json: { id, name: 'PC-X' } }));
    await page.click('.nav-item[data-view="start"]');
    const opened = async () => (await posts(page)).filter((m) => m && m.cmd === 'openSession');
    const dial = async (to) => {
      await page.fill('#stTarget', to);
      await page.fill('#stPass', 'x');
      await page.click('#stForm .go');
    };
    await dial('192.168.1.9');
    await waitFor(page, async () => /memakai ID yang sama/.test(await page.textContent('#vStart')));
    expect(/PC di 192\.168\.1\.9:8780 memakai ID yang sama dengan PC ini/.test(await page.textContent('#vStart')), 'tidak dijelaskan: ' + (await page.textContent('#vStart')));
    expect((await opened()).length === 0, 'tetap disambungkan: ' + JSON.stringify(await opened()));
    expect(await page.$eval('#stForm .go', (b) => !b.disabled), 'tombol Sambung tetap mati');
    id = '111222333';
    await dial('192.168.1.5'); // alamat PC ini sendiri
    await waitFor(page, async () => (await opened()).length >= 1);
    expect((await opened()).length === 1 && (await opened())[0].id === '111222333', 'alamat PC ini sendiri: ' + JSON.stringify(await opened()));
    await page.evaluate(() => window.shell.relay('status', '111222333', ['uji', true])); // jendelanya memberi kabar, formulirnya bebas lagi
    id = '444555666';
    await waitFor(page, () => page.$eval('#stForm .go', (b) => !b.disabled));
    await dial('192.168.1.9');
    await waitFor(page, async () => (await opened()).length >= 2);
    expect((await opened()).length === 2 && (await opened())[1].base === 'ws://192.168.1.9:8780', 'ID lain: ' + JSON.stringify(await opened()));
  },

  // Jendela Administrator (Task Manager) di depan di PC itu tanpa layanan: Windows menolak semua klik dan ketikan dari
  // jauh. Pengontrol diberi tahu sebab dan jalan keluarnya sesuai keadaan layanan, dan pemberitahuannya hilang lagi.
  async 'sesi: jendela Administrator di PC itu dijelaskan'(ctx) {
    const st = baseState();
    const { page } = await openSession(ctx, st);
    await waitFor(page, () => sessionUp(page));
    await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), hostInfo('none'));
    const push = (m) => page.evaluate((x) => window.__pcs[0].dcs.ctrl.push(x), m);
    const note = async () => ({ shown: await visible(page, '#elevNote'), title: await page.textContent('#elevTitle'), text: await page.textContent('#elevText') });
    expect(!(await visible(page, '#elevNote')), 'pemberitahuan tampil sebelum ada kabar');
    await push({ t: 'elev', on: true, app: 'Taskmgr', svc: 'none' });
    await waitFor(page, () => visible(page, '#elevNote'));
    let n = await note();
    expect(n.shown, 'pemberitahuan jendela Administrator tidak tampil');
    expect(n.title === 'Task Manager di PC itu berjalan sebagai Administrator', 'judul: ' + n.title);
    expect(/^Windows menolak klik dan ketikan dari jauh selama jendela ini di depan\. /.test(n.text), 'sebab tidak disebut: ' + n.text);
    expect(/pasang layanan FarGrip sekali/.test(n.text) && /tombol Pasang/.test(n.text) && /Tutup atau minimize/.test(n.text), 'jalan keluar tanpa layanan: ' + n.text);
    await push({ t: 'elev', on: true, app: 'regedit', svc: 'stale' });
    await waitFor(page, async () => /beda versi/.test(await page.textContent('#elevText')));
    n = await note();
    expect(n.title.startsWith('Registry Editor ') && /mulai ulang FarGrip/.test(n.text) && /perbarui layanannya/.test(n.text), 'layanan versi lain: ' + JSON.stringify(n));
    // layanannya melayani sesi Windows lain: memasang atau memperbaruinya tidak menolong, jadi tidak disarankan
    const away = /Remote Desktop, atau oleh pengguna Windows lain/, wrong = /beda versi|perbarui|pasang layanan|tombol Pasang|agent\.log/i;
    await push({ t: 'elev', on: true, app: 'regedit', svc: 'other-session' });
    await waitFor(page, async () => away.test(await page.textContent('#elevText')));
    n = await note();
    expect(away.test(n.text) && /Tutup atau minimize/.test(n.text) && !wrong.test(n.text), 'dibuka lewat Remote Desktop: ' + n.text);
    await push({ t: 'elev', on: true, app: 'agen', svc: 'agent-down' });
    await waitFor(page, async () => /agent\.log/.test(await page.textContent('#elevText')));
    n = await note();
    expect(n.text.includes('agent.log dari PC itu: di C:\\ProgramData\\FarGrip, atau C:\\ProgramData\\BebasDesk.'), 'path log agen rusak: ' + n.text);
    expect(n.title === 'agen di PC itu berjalan sebagai Administrator', 'nama exe lain dipakai apa adanya: ' + n.title);
    await push({ t: 'elev', on: false });
    await waitFor(page, async () => !(await visible(page, '#elevNote')));
    expect(!(await visible(page, '#elevNote')), 'pemberitahuan tidak hilang saat jendela itu tidak lagi di depan');
    // pesan layar kunci "agen tidak menjawab" juga menyebut path log yang utuh (dulu garis miringnya hilang)
    await push({ t: 'secure', on: true, agent: false, svc: 'agent-down' });
    await waitFor(page, () => visible(page, '#secureNote'));
    const sec = await page.textContent('#secureText');
    expect(sec.includes('agent.log dari PC itu: di C:\\ProgramData\\FarGrip, atau C:\\ProgramData\\BebasDesk.'), 'path log agen di catatan layar kunci rusak: ' + sec);
    // layanan versi lain tidak melayani aplikasi di sana: yang disarankan mulai ulang dan perbarui layanannya, bukan mengirim log
    await push({ t: 'secure', on: true, agent: false, svc: 'stale' });
    await waitFor(page, async () => /beda versi/.test(await page.textContent('#secureText')));
    const old = await page.textContent('#secureText');
    expect(/mulai ulang FarGrip/.test(old) && /perbarui layanannya/.test(old) && !/agent\.log/.test(old), 'layanan versi lain di layar kunci: ' + old);
    await push({ t: 'secure', on: true, agent: false, svc: 'other-session' });
    await waitFor(page, async () => away.test(await page.textContent('#secureText')));
    const rdp = await page.textContent('#secureText');
    expect(away.test(rdp) && /tidak bisa ditampilkan/.test(rdp) && !wrong.test(rdp), 'layar kunci lewat Remote Desktop: ' + rdp);
  },

  // No. 2: halaman "PC ini sedang dikendalikan" terbuka sendiri saat ada yang mengendalikan: siapa (nama/alamat), jenis
  // akses, durasi berjalan, putus per perangkat dan semua; sesi habis -> kembali ke halaman sebelumnya.
  async 'dikendalikan: halaman terbuka sendiri dan bisa memutus per perangkat'(ctx) {
    const st = baseState();
    const { page } = await ctx.open(st);
    const shown = () => page.evaluate(() => { const v = [...document.querySelectorAll('section.view')].find((x) => !x.hidden); return v ? v.id : ''; });
    expect(!(await visible(page, '#vLive')) && !(await visible(page, '#navLive')), 'halaman terbuka padahal tidak ada sesi');
    const before = await shown();
    const now = Date.now();
    st.local.sessions = 2;
    st.local.live = [
      { sid: 's1', from: 'GILANG-PC (36.86.1.2)', view: false, since: now - 65000 },
      { sid: 's2', from: 'HP-TEMAN', view: true, since: now - 5000 },
    ];
    await waitFor(page, () => visible(page, '#vLive'), 6000);
    expect(await visible(page, '#vLive'), 'halaman sedang dikendalikan tidak terbuka sendiri');
    const rows = await page.$$eval('#liveList .live-row', (rs) => rs.map((r) => r.innerText.replace(/\s+/g, ' ')));
    expect(rows.length === 2 && /GILANG-PC/.test(rows[0]) && /36\.86\.1\.2/.test(rows[0]) && /Kontrol penuh/.test(rows[0])
      && /HP-TEMAN/.test(rows[1]) && /Hanya melihat/.test(rows[1]), 'daftar: ' + JSON.stringify(rows));
    expect(!(await page.$('#liveList .view')), 'elemen daftar memakai kelas halaman "view"');
    const t1 = await page.textContent('#liveList .live-row[data-sid="s1"] .live-time');
    expect(/^1:(0[5-9]|1\d)$/.test(t1), 'durasi: ' + t1);
    await page.waitForTimeout(1100);
    const t2 = await page.textContent('#liveList .live-row[data-sid="s1"] .live-time');
    expect(t2 !== t1, 'durasi tidak berjalan: ' + t1 + ' -> ' + t2);
    expect(await visible(page, '#navLive') && (await page.textContent('#liveNavCount')) === '2', 'entri sidebar');
    // putus satu perangkat
    await page.click('#liveList .live-row[data-sid="s2"] button');
    const kicked = (sid) => st.log.some((l) => l.url === '/api/local/kick' && (sid ? l.body && l.body.sid === sid : !(l.body && l.body.sid)));
    await waitFor(page, async () => kicked('s2'));
    expect(kicked('s2'), 'putus per perangkat tidak dikirim');
    expect(!kicked(''), 'putus satu perangkat memutus semua');
    // putus semua
    await page.click('#liveKickAll');
    await waitFor(page, async () => kicked(''));
    expect(kicked(''), 'putus semua tidak dikirim');
    // semua sesi selesai: kembali ke halaman sebelumnya
    st.local.sessions = 0;
    st.local.live = [];
    await waitFor(page, async () => !(await visible(page, '#vLive')), 6000);
    const after = await shown();
    expect(after === before, 'tidak kembali ke halaman sebelumnya: ' + before + ' -> ' + after);
    expect(!(await visible(page, '#navLive')), 'entri sidebar masih ada setelah sesi selesai');
  },

  // Pemberitahuan update: dasbor menawarkan versi baru dari hub, "Nanti" berlaku per versi, dan pemasangan berjalan
  // di tempat (tanpa uninstall/install ulang) sampai tinggal mulai ulang.
  async 'update: dasbor memberi tahu update tersedia dan memasangnya di tempat'(ctx) {
    const st = baseState();
    const upd = { current: '1.0.0', latest: '1.1.0', newer: true, busy: false, ready: false, progress: 0, error: '', installed: true, dev: false };
    st.routes = { '/api/local/update': (req, res, body, json) => {
      if (req.method === 'POST' && body && body.action === 'install') {
        upd.busy = true; upd.progress = 40;
        setTimeout(() => { upd.busy = false; upd.ready = true; }, 300);
      }
      return json(upd);
    } };
    const { page } = await ctx.open(st);
    const text = () => page.textContent('#updBanner');
    await waitFor(page, () => visible(page, '#updBanner'));
    expect(/FarGrip 1\.1\.0 tersedia \(sekarang 1\.0\.0\)/.test(await text()), 'teks banner: ' + await text());
    // "Nanti": hilang, dan versi yang sama tidak ditawarkan lagi walau aplikasi dibuka ulang
    await page.click('#updBannerLater');
    expect(!(await visible(page, '#updBanner')), 'banner tidak hilang setelah Nanti');
    await reload(page);
    await page.waitForTimeout(500);
    expect(!(await visible(page, '#updBanner')), 'versi yang dijawab Nanti ditawarkan lagi');
    // versi yang lebih baru: ditawarkan lagi
    upd.latest = '1.2.0';
    await reload(page);
    await waitFor(page, () => visible(page, '#updBanner'));
    expect(/FarGrip 1\.2\.0 tersedia/.test(await text()), 'versi lebih baru tidak ditawarkan: ' + await text());
    await page.click('#updBannerGo');
    await waitFor(page, async () => /sudah terpasang/.test(await text()));
    expect(st.log.some((l) => l.url === '/api/local/update' && l.body && l.body.action === 'install'), 'pemasangan tidak diminta');
    expect(/sudah terpasang/.test(await text()) && (await page.textContent('#updBannerGo')) === 'Mulai ulang', 'tidak menawarkan mulai ulang: ' + await text());
    await page.click('#updBannerGo');
    await waitFor(page, async () => st.log.some((l) => l.body && l.body.action === 'restart'));
    expect(st.log.some((l) => l.url === '/api/local/update' && l.body && l.body.action === 'restart'), 'mulai ulang tidak diminta');
  },

  // Label dan perlakuan jalur menurut PC itu, yang tahu kartu jaringan mana yang dipakai: jaringan pribadi (Tailscale) yang secepat LAN
  // jujur ditulis dengan namanya tapi tanpa buffer, dan hanya VPN sungguhan yang disebut VPN; label berganti begitu PC itu menilai ulang jalurnya. Host lama tidak mengirimnya.
  async 'jalur: label dan perlakuan menurut PC itu (LAN, VPN, P2P, Relay)'(ctx) {
    const st = baseState();
    const { page } = await openSession(ctx, st);
    await waitFor(page, () => sessionUp(page));
    await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), hostInfo('ok'));
    await page.evaluate(() => {
      const pc = window.__pcs[0];
      window.__rxA = { jitterBufferTarget: 0 };
      pc.ontrack({ track: new AudioContext().createMediaStreamDestination().stream.getAudioTracks()[0], receiver: window.__rxA });
      window.__rtt = 0; window.__cand = ['host', 'host', '100.101.1.2'];
      pc.getStats = async () => new Map([
        ['v', { type: 'inbound-rtp', kind: 'video', bytesReceived: 5e6, framesPerSecond: 60, frameWidth: 1920, frameHeight: 1080 }],
        ['p', { type: 'candidate-pair', nominated: true, state: 'succeeded', currentRoundTripTime: window.__rtt / 1000, localCandidateId: 'l', remoteCandidateId: 'r' }],
        ['l', { type: 'local-candidate', candidateType: window.__cand[0] }],
        ['r', { type: 'remote-candidate', candidateType: window.__cand[1], address: window.__cand[2] }],
      ]);
      document.querySelector('#stats').hidden = false;
    });
    let rtt = 0;
    // RTT tiap langkah berbeda: menandai statistik yang sudah memakai keadaan baru
    const at = async (net, cand) => {
      rtt++;
      await page.evaluate(([n, c, r]) => {
        window.__rtt = r;
        if (c) window.__cand = c;
        window.__pcs[0].dcs.ctrl.push({ t: 'net', kbps: 30000, max: 30000, ...n });
      }, [net, cand, rtt]);
      await waitFor(page, async () => (await page.textContent('#badge')).endsWith(` ${rtt} ms`));
      return { badge: await page.textContent('#badge'), line: (await page.textContent('#stats')).split('\n').find((l) => l.startsWith('jalur')),
        audio: await page.evaluate(() => window.__rxA.jitterBufferTarget) };
    };
    const check = async (what, net, cand, label, line, audio) => {
      const got = await at(net, cand);
      expect(got.badge === `${label} · ${rtt} ms` && got.line === `jalur     ${line}  rtt ${rtt} ms` && got.audio === audio,
        what + ': ' + JSON.stringify(got));
    };
    await check('LAN', { lan: true, near: true, path: 'lan', via: 'Ethernet' }, null, 'LAN', 'LAN (Ethernet)', 0);
    await check('Tailscale langsung', { lan: true, near: true, path: 'vpn', via: 'Tailscale' }, null, 'Tailscale', 'Tailscale, perlakuan LAN', 0);
    await check('Tailscale lewat DERP', { lan: false, near: false, path: 'vpn', via: 'Tailscale' }, null, 'Tailscale', 'Tailscale', 80);
    await check('ZeroTier', { lan: false, near: false, path: 'vpn', via: 'ZeroTier' }, null, 'ZeroTier', 'ZeroTier', 80);
    await check('VPN langganan', { lan: false, near: false, path: 'vpn', via: 'Proton VPN' }, null, 'VPN', 'VPN (Proton VPN)', 80);
    await check('LAN yang padat', { lan: false, near: false, path: 'lan', via: 'Wi-Fi' }, null, 'LAN', 'LAN (Wi-Fi), perlakuan internet', 80);
    await check('internet', { lan: false, near: false, path: 'p2p', via: 'Ethernet' }, ['host', 'prflx', '192.168.1.5'], 'P2P', 'P2P (Ethernet)', 80);
    await check('relay terlihat dari sini', { lan: false, near: false, path: 'p2p', via: 'Ethernet' }, ['relay', 'prflx', '192.168.1.5'], 'Relay', 'Relay', 80);
    // host lama: hanya "lan"; Tailscale dikenali dari alamatnya, selebihnya mengikuti kata PC itu
    await check('host lama, internet', { lan: false }, ['host', 'host', '192.168.1.5'], 'P2P', 'P2P', 80);
    await check('host lama, LAN', { lan: true }, ['host', 'host', '192.168.1.5'], 'LAN', 'LAN', 0);
    await check('host lama, Tailscale', { lan: false }, ['host', 'host', '100.101.1.2'], 'Tailscale', 'Tailscale', 80);
    await check('path tak dikenal', { lan: true, path: 'constructor', via: 7 }, ['host', 'host', '192.168.1.5'], 'LAN', 'LAN', 0);
  },
  // VPN langganan yang menutup jalan langsung: orangnya diberi tahu sekali per sesi apa yang harus dilakukan, dan di sisi mana. Jaringan
  // pribadi (Tailscale) yang jauh, dan VPN yang dekat, tidak.
  async 'jalur: sesi yang memutar lewat VPN diberi tahu sekali'(ctx) {
    const run = async (shut, net) => {
      const st = baseState();
      if (shut) st.routes = { '/api/local/jalan': (req, res, body, json) => json({ ice: null, lan: '', wan: '', any: '', vpn: shut }) };
      const { page, close } = await openSession(ctx, st);
      await waitFor(page, () => sessionUp(page));
      await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), hostInfo('ok'));
      const out = await page.evaluate(async ([n]) => {
        clearInterval(S.statsTimer);
        const seen = [], real = toast; let rtt = 0;
        toast = (t, ...x) => { if (/jalan langsung/.test(t)) seen.push(t); return real(t, ...x); };
        window.__pcs[0].getStats = async () => new Map([
          ['v', { type: 'inbound-rtp', kind: 'video', bytesReceived: 5e6, framesPerSecond: 60, frameWidth: 1920, frameHeight: 1080 }],
          ['p', { type: 'candidate-pair', nominated: true, state: 'succeeded', currentRoundTripTime: rtt / 1000, localCandidateId: 'l', remoteCandidateId: 'r' }],
          ['l', { type: 'local-candidate', candidateType: 'srflx' }], ['r', { type: 'remote-candidate', candidateType: 'srflx', address: '180.242.1.2' }]]);
        window.__pcs[0].dcs.ctrl.push({ t: 'net', kbps: 4000, max: 14000, lan: false, near: false, ...n });
        const secs = async (ms, k) => { rtt = ms; for (let i = 0; i < k; i++) await updateStats(); return seen.length; };
        return { near: await secs(60, 8), brief: await secs(180, 4), calm: await secs(60, 1), far: await secs(180, 5), more: await secs(180, 9), text: seen[0] || '' };
      }, [net]);
      expect(!S0(out), 'terlalu dini: ' + JSON.stringify(out));
      await close();
      return out;
    };
    const S0 = (o) => o.near || o.brief || o.calm;
    let o = await run('', { path: 'vpn', via: 'ExpressVPN', shut: 'ExpressVPN' });
    expect(o.far === 1 && o.more === 1 && /^Sesi ini memutar lewat ExpressVPN di PC itu, jadi lambat\./.test(o.text), 'VPN di PC itu: ' + JSON.stringify(o));
    o = await run('Proton VPN', { path: 'p2p', via: '' });
    expect(o.far === 1 && o.more === 1 && /^Sesi ini memutar lewat Proton VPN di perangkat ini, jadi lambat\./.test(o.text), 'VPN di sini: ' + JSON.stringify(o));
    // VPN kantor yang hanya membawa jaringan kantornya: PC itu tidak menyebutnya menutup apa pun
    o = await run('', { path: 'vpn', via: 'Fortinet' });
    expect(o.more === 0, 'VPN kantor: ' + JSON.stringify(o));
    o = await run('', { path: 'vpn', via: 'Tailscale', shut: 'Tailscale' });
    expect(o.more === 0, 'jaringan pribadi: ' + JSON.stringify(o));
    o = await run('', { path: 'p2p', via: '' });
    expect(o.more === 0, 'jalan langsung yang jauh: ' + JSON.stringify(o));
  },
  // PC pengontrol memakai VPN yang membawa semua lalu lintasnya: sesinya hanya memakai pintu-pintu jalan kabel dari aplikasi. Bagi PC itu
  // kandidatnya alamat biasa, dan labelnya bukan Relay. Percobaan yang tidak pernah tersambung diulang tanpa jalan itu.
  async 'jalur: jalan kabel selama PC pengontrol memakai VPN'(ctx) {
    const st = baseState();
    const door = (n) => ({ urls: [`turn:127.0.0.1:${n}?transport=udp`], username: 'u', credential: 'p' });
    const way = { id: 'jalan-1', lan: '192.168.100.12', wan: '140.213.1.2', any: '10.2.0.2', vpn: 'Proton VPN', ice: [door(1), door(2), door(3)] };
    const hub = { urls: ['turn:203.0.113.1:3478?transport=udp'], username: 'h', credential: 'k' };
    const asked = [];
    st.routes = { '/api/local/jalan': (req, res, body, json) => {
      asked.push(req.method === 'POST' ? body : 'cari');
      return json(req.method === 'POST' ? { ...way, ice: [...way.ice, door(4)] } : way);
    } };
    const { page } = await openSession(ctx, st, { host: { offer: { ice: [hub] } } });
    await waitFor(page, () => sessionUp(page));
    await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), hostInfo('ok'));
    const conf = await page.evaluate(() => window.__pcs[0].config);
    // relay hub hanya lewat pintunya: yang dicapai sendiri, lewat VPN, tidak ikut
    expect(conf.iceTransportPolicy === 'relay' && conf.iceServers.map((x) => x.urls[0].split('?')[0]).join() === 'turn:127.0.0.1:1,turn:127.0.0.1:2,turn:127.0.0.1:3,turn:127.0.0.1:4',
      'server ICE sesi: ' + JSON.stringify(conf));
    expect(JSON.stringify(asked) === JSON.stringify(['cari', { id: 'jalan-1', hub: [hub] }]), 'yang ditanyakan ke aplikasi: ' + JSON.stringify(asked));

    const sent = await page.evaluate(() => {
      const ws = window.__ws[window.__ws.length - 1], n = ws.sent.length;
      const cand = (addr, url) => { const c = { candidate: `candidate:7 1 udp 41885439 ${addr} 50001 typ relay raddr 0.0.0.0 rport 0 generation 0 ufrag ab`, sdpMid: '0', sdpMLineIndex: 0 };
        window.__pcs[0].onicecandidate({ candidate: { ...c, url, toJSON: () => c } }); };
      // Chromium menyebut server asalnya. 140.213.9.9: operator memberi soket ini alamat publik lain daripada yang ditemukan saat jalannya
      // dicari. 203.0.113.1 datang dua kali: relay hub lewat pintunya, dan relay hub yang dicapai sendiri.
      const door = (i) => `turn:127.0.0.1:${i}?transport=udp`;
      cand('192.168.100.12', door(1)); cand('140.213.9.9', door(2)); cand('10.2.0.2', door(3)); cand('203.0.113.1', door(4)); cand('203.0.113.1', 'turn:203.0.113.1:3478?transport=udp');
      // WebView2 lama tidak menyebutnya: dikenali dari alamatnya
      for (const a of ['192.168.100.12', '140.213.1.2', '10.2.0.2', '203.0.113.1', '140.213.9.9']) cand(a);
      const c = { candidate: 'candidate:9 1 udp 2113937151 0f1e2d3c-uji.local 50002 typ host generation 0 ufrag ab', sdpMid: '0', sdpMLineIndex: 0 };
      window.__pcs[0].onicecandidate({ candidate: { ...c, toJSON: () => c } });
      return ws.sent.slice(n).map((m) => m.candidate.candidate.split(' ').slice(3, 8).join(' '));
    });
    const host = '2122260223 192.168.100.12 50001 typ host', pub = (a) => `1686052607 ${a} 50001 typ srflx`, hubRelay = '41885439 203.0.113.1 50001 typ relay';
    expect(JSON.stringify(sent) === JSON.stringify([host, pub('140.213.9.9'), hubRelay, hubRelay, host, pub('140.213.1.2'), hubRelay, pub('140.213.9.9'), '2113937151 0f1e2d3c-uji.local 50002 typ host']),
      'kandidat yang ditawarkan: ' + JSON.stringify(sent, null, 1));

    // label menurut PC itu, juga walau browser menyebut pintunya "relay"; relay hub tetap relay
    const badge = async (addr, rtt, url) => {
      await page.evaluate(([a, r, u]) => {
        window.__pcs[0].getStats = async () => new Map([
          ['v', { type: 'inbound-rtp', kind: 'video', bytesReceived: 5e6, framesPerSecond: 60, frameWidth: 1920, frameHeight: 1080 }],
          ['p', { type: 'candidate-pair', nominated: true, state: 'succeeded', currentRoundTripTime: r / 1000, localCandidateId: 'l', remoteCandidateId: 'r' }],
          ['l', { type: 'local-candidate', candidateType: 'relay', address: a, url: u }], ['r', { type: 'remote-candidate', candidateType: 'srflx', address: '180.242.1.2' }]]);
        window.__pcs[0].dcs.ctrl.push({ t: 'net', kbps: 4000, max: 14000, lan: false, near: false, path: 'p2p', via: '' });
      }, [addr, rtt, url]);
      await waitFor(page, async () => (await page.textContent('#badge')).endsWith(` ${rtt} ms`));
      return page.textContent('#badge');
    };
    for (const [a, rtt, want, url] of [['140.213.1.2', 45, 'P2P · 45 ms'], ['192.168.100.12', 46, 'P2P · 46 ms'], ['203.0.113.1', 47, 'Relay · 47 ms'], ['140.213.9.9', 48, 'P2P · 48 ms'],
      ['140.213.9.9', 49, 'P2P · 49 ms', 'turn:127.0.0.1:2?transport=udp'], ['203.0.113.1', 50, 'Relay · 50 ms', 'turn:127.0.0.1:4?transport=udp'], ['203.0.113.1', 51, 'Relay · 51 ms', 'turn:203.0.113.1:3478?transport=udp']]) {
      const got = await badge(a, rtt, url);
      expect(got === want, `pasangan lewat ${a}: "${got}", harusnya "${want}"`);
    }

    // sesi yang sudah tersambung lalu putus mencari jalannya lagi; yang tidak pernah tersambung sekali ini tanpa jalan itu
    const again = await page.evaluate(() => {
      const c = S.conn, look = () => { connect(c.id, c.password, c.base, c.acct); return !!S.way; };
      const out = [look()]; S.cable = { lan: 'x' }; out.push(look(), look()); return out;
    });
    expect(again.join() === 'true,false,true', 'mencari jalan kabel lagi: ' + again.join());
  },
  // Jalan kabel yang tidak tersambung (hub tanpa relay, atau PC yang hanya terjangkau lewat VPN-nya) dicoba sekali lagi di tempat tanpa jalan
  // itu, dan sesi yang menyambung ulang lewat moveTo mencari jalannya lagi.
  async 'jalur: jalan kabel yang tidak tersambung dicoba lagi tanpa jalan itu'(ctx) {
    const door = (n) => ({ urls: [`turn:127.0.0.1:${n}?transport=udp`], username: 'u', credential: 'p' });
    const way = { id: 'jalan-1', lan: '192.168.100.12', wan: '140.213.1.2', any: '10.2.0.2', vpn: 'Proton VPN', ice: [door(1), door(2), door(3)] };
    const plain = (page) => page.evaluate(() => ({ pcs: window.__pcs.length, ws: window.__ws.length, closed: window.__pcs[0].closed, policy: window.__pcs[1].config.iceTransportPolicy || '',
      doors: window.__pcs[1].config.iceServers.filter((x) => /127\.0\.0\.1/.test(x.urls[0])).length, bye: window.__ws[0].sent.some((m) => m.t === 'bye'), state: window.__ws[0].readyState }));
    // disetujui orang di sana, tanpa kunci: sambungan pertamanya dipamiti, dan yang kedua sesi baru
    let st = baseState(), gets = 0;
    st.routes = { '/api/local/jalan': (req, res, body, json) => { if (req.method !== 'POST') gets++; return json(way); } };
    let { page, close } = await openSession(ctx, st, { host: { stuck: 1 }, clock: true });
    await waitFor(page, () => page.evaluate(() => window.__pcs.length === 1 && window.__pcs[0].remote));
    const first = await page.evaluate(() => ({ policy: window.__pcs[0].config.iceTransportPolicy, ws: window.__ws.length }));
    expect(first.policy === 'relay' && first.ws === 1, 'percobaan pertama: ' + JSON.stringify(first));
    // selama belum tersambung, kandidat relay ditawarkan lagi dengan port asal lain: PC itu memberinya jatah pemeriksaan baru
    const relays = () => page.evaluate(() => window.__ws[0].sent.filter((m) => m.t === 'ice').map((m) => m.candidate.candidate.split(' ').slice(4).join(' ')));
    await page.evaluate(() => {
      const hub = 'turn:203.0.113.1:3478?transport=udp', lan = 'turn:127.0.0.1:1?transport=udp'; // server asal kandidatnya, menurut Chromium
      for (const [addr, tail, url] of [['203.0.113.1', ' raddr 0.0.0.0 rport 0 generation 0', hub], ['203.0.113.7', '', hub], ['192.168.100.12', ' raddr 0.0.0.0 rport 0', lan]]) {
        const c = { candidate: `candidate:7 1 udp 41885439 ${addr} 50001 typ relay${tail}`, sdpMid: '0', sdpMLineIndex: 0 };
        window.__pcs[0].onicecandidate({ candidate: { ...c, url, toJSON: () => c } });
      }
    });
    const A = '203.0.113.1 50001 typ relay raddr 0.0.0.0 rport ', B = '203.0.113.7 50001 typ relay', L = '192.168.100.12 50001 typ host';
    expect(JSON.stringify(await relays()) === JSON.stringify([A + '0 generation 0', B, L]), 'kandidat pertama: ' + JSON.stringify(await relays()));
    await advance(page, 1600);
    expect(JSON.stringify((await relays()).slice(3)) === JSON.stringify([A + '1 generation 0', B + ' raddr 0.0.0.0 rport 1']), 'ditawarkan lagi sesudah 1,5 detik: ' + JSON.stringify((await relays()).slice(3)));
    await advance(page, 1500);
    expect(JSON.stringify((await relays()).slice(5)) === JSON.stringify([A + '2 generation 0', B + ' raddr 0.0.0.0 rport 2']), 'ditawarkan lagi sesudah 3 detik: ' + JSON.stringify((await relays()).slice(5)));
    await advance(page, 3900);
    expect(await page.evaluate(() => window.__pcs.length) === 1 && (await relays()).length === 7, 'dicoba lagi sebelum waktunya');
    await advance(page, 1500);
    await waitFor(page, () => sessionUp(page));
    let got = await plain(page);
    expect(got.pcs === 2 && got.ws === 2 && got.closed && got.policy === '' && got.doors === 0 && got.bye && got.state === 3, 'percobaan kedua: ' + JSON.stringify(got));
    expect(gets === 1, 'jalan kabel dicari ' + gets + ' kali, harusnya sekali');
    await advance(page, 30000);
    expect(await page.evaluate(() => window.__pcs.length === 2 && S.connected), 'sesudah tersambung masih dicoba lagi');
    await close();

    // dengan password: PC itu mengenali sambungan kedua dari kunci yang pertama, jadi tidak dipamiti (password sekali pakai tidak berganti)
    ({ page } = await openWatched(ctx, { routes: { '/api/local/jalan': (req, res, body, json) => json(way) }, stuck: 1 }));
    const N = netOf(page);
    await waitFor(page, () => page.evaluate(() => window.__pcs.length === 1 && window.__pcs[0].remote));
    await advance(page, 8500);
    expect((await N.dials()) === 2, 'tidak dicoba lagi: ' + await N.dials());
    await N.pake(1);
    const m = await N.ws(1);
    expect(m.sent.join() === 'connect,pake-ok' && m.mac === await page.evaluate(() => BDPake.backMac(new Uint8Array(16).fill(1), 'cA2')), 'bukti sambungan kedua: ' + JSON.stringify(m));
    await N.offer(1);
    got = await plain(page);
    expect(await page.evaluate(() => S.connected) && got.pcs === 2 && got.policy === '' && got.doors === 0 && !got.bye, 'percobaan kedua dengan password: ' + JSON.stringify(got));
  },
  // VPN yang dinyalakan di tengah sesi: sambungan penggantinya mencari jalan kabel lagi, dan yang lama tidak dipakai ulang.
  async 'jalur: VPN dinyalakan di tengah sesi, sambungan barunya lewat jalan kabel'(ctx) {
    const door = (n) => ({ urls: [`turn:127.0.0.1:${n}?transport=udp`], username: 'u', credential: 'p' });
    let vpn = false, gets = 0;
    const routes = { '/api/local/jalan': (req, res, body, json) => {
      if (req.method !== 'POST') gets++;
      return json(vpn ? { id: 'jalan-' + gets, lan: '192.168.100.12', wan: '140.213.1.2', any: '10.2.0.2', vpn: 'Proton VPN', ice: [door(1), door(2), door(3)] } : null);
    } };
    const { page } = await openWatched(ctx, { routes });
    const N = netOf(page);
    expect(gets === 1 && !(await page.evaluate(() => window.__pcs[0].config.iceTransportPolicy)), 'tanpa VPN: ' + gets);
    vpn = true;
    await N.die();
    await advance(page, 2500);
    await N.pake(1); await N.offer(1);
    const got = await page.evaluate(() => ({ up: S.connected, pcs: window.__pcs.length, policy: window.__pcs[1].config.iceTransportPolicy, doors: window.__pcs[1].config.iceServers.length }));
    expect(got.up && got.pcs === 2 && got.policy === 'relay' && got.doors === 3 && gets === 2, 'sesudah VPN menyala: ' + JSON.stringify(got) + ', dicari ' + gets + ' kali');
  },
  // Update yang tidak berhasil dijelaskan di dasbor, siapa pun yang memulainya: yang baru ketahuan sesudah FarGrip dimulai ulang,
  // yang dipasang dari dialog, dan yang otomatis. "Nanti" menyembunyikannya sampai ada yang berubah atau FarGrip dibuka lagi.
  async 'update: yang tidak berhasil dijelaskan di dasbor'(ctx) {
    const st = baseState();
    const LAMA = 'Update ke versi 1.1.0 tidak berhasil: sesudah dimulai ulang, FarGrip masih versi 1.0.0. Coba pasang lagi, atau pakai installer versi terbaru.';
    const DITAHAN = 'Update ke versi 1.1.0 tidak berhasil, jadi FarGrip masih versi 1.0.0. Sebabnya: exe lama tidak bisa diganti: sedang dipakai program lain. Coba lagi; kalau tetap begitu, mulai ulang PC ini dulu.';
    const upd = { current: '1.0.0', busy: false, ready: false, progress: 0, error: LAMA, failed: LAMA, installed: true, dev: false };
    let hasil = DITAHAN; // hasil pemasangan berikutnya; '' = terpasang
    st.routes = { '/api/local/update': (req, res, body, json) => {
      if (req.method === 'POST' && body && body.action === 'install') {
        Object.assign(upd, { busy: true, progress: 40, error: '', failed: '' });
        setTimeout(() => Object.assign(upd, { busy: false, ready: !hasil, error: hasil, failed: hasil }), 300);
      } else if (/check=1/.test(req.url)) Object.assign(upd, { latest: '1.1.0', newer: true });
      return json(upd);
    } };
    const { page } = await ctx.open(st, (pg) => pg.clock.install());
    const banner = async () => (await visible(page, '#updBanner') ? await page.textContent('#updBannerText') + ' [' + (await visible(page, '#updBannerGo') ? await page.textContent('#updBannerGo') : '') + ']' : '');
    const tampil = async (want, when) => { await waitFor(page, async () => (await banner()) === want); expect((await banner()) === want, when + ': ' + (await banner() || 'tidak ada pemberitahuan')); };
    const nanti = async () => { await page.click('#updBannerLater'); await page.clock.fastForward(5 * 60 * 1000); await page.waitForTimeout(300); }; // cek berkala dasbor
    // hub belum dicek: yang bisa dilakukan mengeceknya
    await tampil(LAMA + ' [Cek update]', 'baru dibuka lagi');
    // "Nanti" sebelum hub dicek tidak melupakan versi yang sudah pernah dijawab "Nanti"
    await page.evaluate(() => localStorage.setItem('bd.updSkip', '1.1.0'));
    await nanti();
    expect((await banner()) === '' && (await page.evaluate(() => localStorage.getItem('bd.updSkip'))) === '1.1.0', '"Nanti" sebelum hub dicek: ' + await banner());
    await page.reload();
    await tampil(LAMA + ' [Cek update]', 'dibuka sekali lagi');
    await page.click('#updBannerGo');
    await waitFor(page, () => visible(page, '#updGo'));
    expect((await page.textContent('#updErr')) === LAMA && await visible(page, '#updErr'), 'dialog update tidak menjelaskannya: ' + await page.textContent('#updErr'));
    // dicoba lagi dari dialog, dan gagal karena sebab lain
    await page.click('#updGo');
    await waitFor(page, async () => (await page.textContent('#updErr')) === DITAHAN, 5000);
    expect((await page.textContent('#updErr')) === DITAHAN, 'dialog update: ' + await page.textContent('#updErr'));
    await page.click('#updModal [data-close]');
    await tampil(DITAHAN + ' [Coba lagi]', 'sesudah gagal dari dialog');
    // "Nanti": cek berkala tidak memunculkannya lagi, juga tidak menawarkan versi yang sama tanpa menyebut gagalnya
    await nanti();
    expect((await banner()) === '', '"Nanti" tidak berlaku: ' + await banner());
    upd.latest = '1.2.0';
    await page.clock.fastForward(5 * 60 * 1000);
    await tampil(DITAHAN + ' [Coba lagi]', 'versi baru sesudah "Nanti"');
    await nanti();
    await page.reload();
    await tampil(DITAHAN + ' [Coba lagi]', 'dibuka lagi sesudah "Nanti"');
    // gagal dari dasbor, lalu update otomatis mencoba lagi dan gagal karena sebab lain selagi dasbornya terbuka
    await page.click('#updBannerGo');
    await waitFor(page, async () => /Memasang/.test(await banner()));
    await tampil(DITAHAN + ' [Coba lagi]', 'sesudah gagal dari dasbor');
    upd.error = upd.failed = LAMA;
    await page.clock.fastForward(5 * 60 * 1000);
    await tampil(LAMA + ' [Coba lagi]', 'sesudah update otomatis gagal');
    // rilisnya ditarik dari hub: tidak ada lagi yang perlu diulang
    upd.newer = false;
    await page.clock.fastForward(5 * 60 * 1000);
    await tampil('', 'versi ini sudah yang terbaru');
    // berhasil
    upd.newer = true; hasil = '';
    await page.clock.fastForward(5 * 60 * 1000);
    await tampil(LAMA + ' [Coba lagi]', 'rilisnya kembali');
    await page.click('#updBannerGo');
    await waitFor(page, async () => /sudah terpasang/.test(await banner()), 5000);
    expect(/^Update FarGrip 1\.2\.0 sudah terpasang\..* \[Mulai ulang\]$/.test(await banner()), 'berhasil, tapi: ' + await banner());
  },

  // Audio: lewat internet diberi buffer 80 ms (suara tidak putus-putus saat paket datang tidak rata), di LAN 0; video
  // tetap tanpa buffer. Statistik menampilkan buffer audio dan berapa persen suara yang putus.
  async 'audio: buffer audio mengikuti jalur, video tetap tanpa buffer'(ctx) {
    const st = baseState();
    const { page } = await openSession(ctx, st);
    await waitFor(page, () => sessionUp(page));
    await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), hostInfo('ok'));
    await page.evaluate(() => {
      const pc = window.__pcs[0];
      window.__rxA = { jitterBufferTarget: 0 };
      window.__rxV = { jitterBufferTarget: 0, playoutDelayHint: 1 };
      const vt = document.createElement('canvas').captureStream().getVideoTracks()[0];
      const at = new AudioContext().createMediaStreamDestination().stream.getAudioTracks()[0];
      pc.ontrack({ track: vt, receiver: window.__rxV });
      pc.ontrack({ track: at, receiver: window.__rxA });
    });
    const targets = () => page.evaluate(() => [window.__rxA.jitterBufferTarget, window.__rxV.jitterBufferTarget, window.__rxV.playoutDelayHint]);
    let tg = await targets();
    expect(tg[0] === 80 && tg[1] === 0 && tg[2] === 0, 'jalur belum diketahui: audio harus 80 ms, video 0: ' + JSON.stringify(tg));
    await page.evaluate(() => window.__pcs[0].dcs.ctrl.push({ t: 'net', kbps: 30000, max: 30000, lan: true }));
    tg = await targets();
    expect(tg[0] === 0, 'LAN: buffer audio harus 0: ' + JSON.stringify(tg));
    await page.evaluate(() => window.__pcs[0].dcs.ctrl.push({ t: 'net', kbps: 10000, max: 10000, lan: false }));
    tg = await targets();
    expect(tg[0] === 80 && tg[1] === 0, 'internet: buffer audio 80 ms, video 0: ' + JSON.stringify(tg));
    // statistik audio: tiap detik 48000 sampel diterima, 960 di antaranya ditambal (2%)
    await page.evaluate(() => {
      let k = 0;
      window.__pcs[0].getStats = async () => {
        k++;
        return new Map([
          ['v', { type: 'inbound-rtp', kind: 'video', bytesReceived: 5e6 * k, framesPerSecond: 60, frameWidth: 1920, frameHeight: 1080 }],
          ['a', { type: 'inbound-rtp', kind: 'audio', totalSamplesReceived: 48000 * k, concealedSamples: 960 * k,
            jitterBufferDelay: 0.08 * 50 * k, jitterBufferEmittedCount: 50 * k, packetsLost: 7 * k, packetsReceived: 93 * k, codecId: 'c63' }],
          ['c63', { type: 'codec', mimeType: 'audio/red', payloadType: 63 }],
        ]);
      };
      document.querySelector('#stats').hidden = false;
    });
    await waitFor(page, async () => /audio\s+buffer 80 ms\s+putus 2\.0%\s+hilang 7\.0%\s+RED/.test(await page.textContent('#stats')), 5000);
    const stats = await page.textContent('#stats');
    expect(/audio\s+buffer 80 ms\s+putus 2\.0%\s+hilang 7\.0%\s+RED/.test(stats), 'statistik audio (putus, hilang di jalan, RED): ' + stats);
  },

  // Layar kunci / UAC lewat agen: kursor tidak digambar ke video, jadi panah biasa di jendela sesi yang menunjukkan
  // posisi (tidak ada kursor kedua yang tertinggal); setelah kembali ke desktop, bentuk kursor PC itu dipakai lagi.
  async 'layar kunci: kursor panah biasa tanpa kursor kedua'(ctx) {
    const st = baseState();
    const { page } = await openSession(ctx, st);
    await waitFor(page, () => sessionUp(page));
    await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), hostInfo('ok'));
    const cur = () => page.$eval('#stage', (e) => e.style.cursor);
    await page.evaluate(() => window.__pcs[0].dcs.ctrl.push({ t: 'cursor', hidden: true }));
    expect(await cur() === 'none', 'kursor tersembunyi di desktop: ' + await cur());
    await page.evaluate(() => window.__pcs[0].dcs.ctrl.push({ t: 'secure', on: true, agent: true, svc: 'ok' }));
    expect(await cur() === 'default', 'layar kunci: harus panah biasa, bukan ' + await cur());
    await page.evaluate(() => window.__pcs[0].dcs.ctrl.push({ t: 'secure', on: false, agent: true, svc: 'ok' }));
    expect(await cur() === 'none', 'kembali ke desktop: bentuk kursor PC itu dipakai lagi, bukan ' + await cur());
    // penonton yang memilih kursor digambar ke video: tetap tanpa kursor lokal di layar kunci
    await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), Object.assign(hostInfo('ok'), { settings: { bitrate: 10000, fps: 60, monitor: 0, drawCursor: true, maxWidth: 0 } }));
    await page.evaluate(() => window.__pcs[0].dcs.ctrl.push({ t: 'secure', on: true, agent: true, svc: 'ok' }));
    expect(await cur() === 'none', 'kursor digambar ke video: kursor lokal tidak ikut tampil, bukan ' + await cur());
  },

  // Kursor standar Windows disebut namanya dan digambar browser sendiri, jadi membalik warna dan berputar. Isi pesannya dari PC itu dan
  // masuk ke CSS: yang bukan nama yang dikenal atau PNG di dalam pesannya sendiri tidak pernah dipasang (KAM-54).
  async 'kursor PC remote: nama standar, gambar, dan isi yang tidak sah'(ctx) {
    const st = baseState();
    const { page } = await openSession(ctx, st);
    await waitFor(page, () => sessionUp(page));
    await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), hostInfo('ok'));
    const png = 'data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==';
    const cur = async (m) => { await page.evaluate((c) => window.__pcs[0].dcs.ctrl.push({ t: 'cursor', ...c }), m); return page.$eval('#stage', (e) => e.style.cursor); };
    for (const css of ['text', 'crosshair', 'wait', 'progress', 'default']) {
      const got = await cur({ css, img: png, hx: 1, hy: 2 });
      expect(got === css, `kursor standar ${css} dipasang sebagai ${got}`);
    }
    const img = await cur({ img: png, hx: 1, hy: 2 });
    expect(img.includes(png) && img.endsWith('1 2, default'), 'kursor buatan aplikasi, juga dari PC versi lama: ' + img);
    const asked = [];
    page.on('request', (r) => { if (/kursor-uji/.test(r.url())) asked.push(r.url()); });
    for (const m of [{ img: 'https://127.0.0.1/kursor-uji.png', hx: 0, hy: 0 }, { img: png + ') 0 0, url(https://127.0.0.1/kursor-uji.png', hx: 0, hy: 0 },
      { css: 'url(https://127.0.0.1/kursor-uji.png), auto', hx: 0, hy: 0 }, { img: png, hx: '0 0, url(https://127.0.0.1/kursor-uji.png)', hy: 0 }, { img: ['x'], hx: 0, hy: 0 }, {}]) {
      const got = await cur(m);
      expect(got === 'default', JSON.stringify(m).slice(0, 80) + ' dipasang sebagai ' + got);
    }
    expect(asked.length === 0, 'browser menghubungi alamat dari pesan kursor: ' + asked);
    expect(await cur({ hidden: true }) === 'none', 'kursor yang disembunyikan');
  },

  // Clipboard gambar, PC remote → PC ini: Win+Shift+S / Print Screen di PC remote datang per potongan dan masuk ke
  // clipboard PC ini (jendela fokus); kalau jendela tidak fokus, toast "Salin" yang memasukkannya.
  async 'clipboard: gambar dari PC remote masuk ke clipboard PC ini'(ctx) {
    const st = baseState();
    const { page } = await openSession(ctx, st);
    await waitFor(page, () => sessionUp(page));
    await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), Object.assign(hostInfo('ok'), { caps: ['secure', 'fetch', 'clipimg'] }));
    const n = await page.evaluate(async () => {
      window.__clipWrites = [];
      Object.defineProperty(navigator.clipboard, 'write', { configurable: true, value: async (items) => { window.__clipWrites.push(new Uint8Array(await (await items[0].getType('image/png')).arrayBuffer())); } });
      window.__focus = true; document.hasFocus = () => window.__focus;
      window.__png = await __makePNG(200, 150, 7);
      return __sendFromHost(window.__png, 'g1');
    });
    expect(n >= 3, 'gambar uji harus beberapa potongan: ' + n);
    await waitFor(page, () => page.evaluate(() => window.__clipWrites.length > 0));
    expect(await page.evaluate(() => window.__clipWrites.length === 1 && __same(window.__clipWrites[0], window.__png)), 'gambar tidak masuk utuh ke clipboard PC ini');
    expect(!(await visible(page, '#toast')), 'gambar yang tersalin diberitahukan: ' + await page.textContent('#toast'));
    // jendela tidak fokus: ditawarkan lewat toast
    await page.evaluate(async () => { window.__focus = false; window.__png2 = await __makePNG(40, 30, 9); __sendFromHost(window.__png2, 'g2'); });
    await waitFor(page, async () => (await page.textContent('#toast')).includes('berisi gambar'));
    expect(await page.evaluate(() => window.__clipWrites.length === 1), 'clipboard diisi padahal jendela tidak fokus');
    await page.click('#toast button');
    await waitFor(page, () => page.evaluate(() => window.__clipWrites.length > 1));
    expect(await page.evaluate(() => window.__clipWrites.length === 2 && __same(window.__clipWrites[1], window.__png2)), 'tombol Salin tidak memasukkan gambar');
    expect(!(await visible(page, '#toast')), 'sesudah Salin: ' + await page.textContent('#toast'));
    // gambar terlalu besar di PC itu: diberi tahu
    await page.evaluate(() => window.__pcs[0].dcs.ctrl.push({ t: 'clipimg-big', size: 12 * 1048576 }));
    expect((await page.textContent('#toast')).includes('terlalu besar'), 'toast gambar besar: ' + await page.textContent('#toast'));
  },

  // Clipboard gambar, PC ini → PC remote: Ctrl+V dengan gambar di clipboard PC ini mengirim gambarnya dulu; Ctrl+V
  // baru ditekan di PC remote setelah PC itu menjawab gambarnya sudah ada di clipboard-nya.
  async 'clipboard: tempel gambar dikirim dulu, Ctrl+V setelah sampai'(ctx) {
    const st = baseState();
    const { page } = await openSession(ctx, st);
    await waitFor(page, () => sessionUp(page));
    const info = Object.assign(hostInfo('ok'), { caps: ['secure', 'fetch', 'clipimg'] });
    await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), info);
    const sent = () => page.evaluate(() => ({ ctrl: window.__pcs[0].dcs.ctrl.sent, input: window.__pcs[0].dcs.input.sent }));
    const clear = () => page.evaluate(() => { window.__pcs[0].dcs.ctrl.sent.length = 0; window.__pcs[0].dcs.input.sent.length = 0; });
    const vDown = (x) => x.input.some((m) => m[0] === 'k' && m[1] === 'KeyV' && m[2] === 1);
    await page.evaluate(async () => { window.__png = await __makePNG(200, 150, 3); window.__pngB = await __makePNG(190, 150, 4); });
    // Ctrl ditahan, V ditekan, lalu keduanya dilepas sebelum gambarnya sampai
    await clear();
    await page.evaluate(() => { __key('keydown', 'ControlLeft'); __key('keydown', 'KeyV'); __paste(window.__png); });
    await waitFor(page, async () => (await sent()).ctrl.filter((m) => m.t === 'clipimg').length > 0);
    let x = await sent();
    const chunks = x.ctrl.filter((m) => m.t === 'clipimg');
    expect(chunks.length >= 3 && chunks.every((m) => m.n === chunks.length && m.id === chunks[0].id), 'potongan gambar: ' + chunks.length);
    expect(await page.evaluate((c) => __same(__join(c), window.__png), chunks), 'isi gambar yang dikirim berubah');
    expect(!vDown(x), 'V ditekan di PC remote sebelum gambarnya sampai');
    await page.evaluate(() => { __key('keyup', 'KeyV'); __key('keyup', 'ControlLeft'); });
    x = await sent();
    expect(!x.input.some((m) => m[1] === 'KeyV'), 'V dilepas di PC remote padahal belum ditekan: ' + JSON.stringify(x.input));
    await page.evaluate((id) => window.__pcs[0].dcs.ctrl.push({ t: 'clipimg-ok', id }), chunks[0].id);
    x = await sent();
    expect(x.ctrl.some((m) => m.t === 'combo' && JSON.stringify(m.keys) === '["ControlLeft","KeyV"]'), 'Ctrl+V tidak ditekan di PC remote setelah gambar sampai: ' + JSON.stringify(x.ctrl.filter((m) => m.t !== 'clipimg')));
    // gambar yang sama sekali lagi: sudah ada di clipboard PC itu, jadi langsung V
    await clear();
    await page.evaluate(() => { __key('keydown', 'ControlLeft'); __key('keydown', 'KeyV'); __paste(window.__png); __key('keyup', 'KeyV'); __key('keyup', 'ControlLeft'); });
    await waitFor(page, async () => vDown(await sent()));
    expect(vDown(await sent()) && !(await sent()).ctrl.some((m) => m.t === 'clipimg'), 'gambar yang sudah ada di sana dikirim lagi');
    // Ctrl masih ditahan saat jawabannya datang: cukup V. Ctrl+V yang diulang karena tidak sabar tidak mengirimnya dari awal.
    await clear();
    await page.evaluate(() => { __key('keydown', 'ControlLeft'); __key('keydown', 'KeyV'); __paste(window.__pngB); });
    await waitFor(page, async () => (await sent()).ctrl.some((m) => m.t === 'clipimg'));
    let id = (await sent()).ctrl.find((m) => m.t === 'clipimg').id;
    await page.evaluate(() => { __key('keyup', 'KeyV'); window.dispatchEvent(new Event('blur')); __key('keydown', 'ControlLeft'); __key('keydown', 'KeyV'); __paste(window.__pngB); });
    await page.waitForTimeout(150);
    expect((await sent()).ctrl.filter((m) => m.t === 'clipimg').every((m) => m.id === id) && !vDown(await sent()), 'Ctrl+V kedua mengirim gambar yang sama dari awal');
    await page.evaluate(() => { window.__pcs[0].dcs.input.sent.length = 0; });
    await page.evaluate((i) => window.__pcs[0].dcs.ctrl.push({ t: 'clipimg-ok', id: i }), id);
    x = await sent();
    const vs = x.input.filter((m) => m[1] === 'KeyV').map((m) => m[2]).join('');
    expect(vs === '10' && !x.ctrl.some((m) => m.t === 'combo'), 'Ctrl masih ditahan: harus V turun-naik saja: ' + JSON.stringify(x.input));
    await page.evaluate(() => { __key('keyup', 'KeyV'); __key('keyup', 'ControlLeft'); });
    // PC itu menolak: tidak ada Ctrl+V, pengguna diberi tahu
    await clear();
    await page.evaluate(() => { __key('keydown', 'ControlLeft'); __key('keydown', 'KeyV'); __paste(window.__png); __key('keyup', 'KeyV'); __key('keyup', 'ControlLeft'); });
    await waitFor(page, async () => (await sent()).ctrl.some((m) => m.t === 'clipimg'));
    id = (await sent()).ctrl.find((m) => m.t === 'clipimg').id;
    await page.evaluate((i) => window.__pcs[0].dcs.ctrl.push({ t: 'clipimg-err', id: i, err: 'Tidak tersedia di sesi ini' }), id);
    x = await sent();
    expect(!vDown(x) && !x.ctrl.some((m) => m.t === 'combo'), 'Ctrl+V tetap ditekan padahal gambar ditolak');
    expect((await page.textContent('#toast')).includes('Tidak tersedia di sesi ini'), 'toast penolakan: ' + await page.textContent('#toast'));
    // gambar yang barusan datang dari PC remote tidak dikirim balik: langsung Ctrl+V
    await page.evaluate(async () => {
      Object.defineProperty(navigator.clipboard, 'write', { configurable: true, value: async () => {} });
      document.hasFocus = () => true;
      window.__fromHost = await __makePNG(64, 48, 5);
      __sendFromHost(window.__fromHost, 'h1');
    });
    await page.waitForTimeout(150); // sidik gambar dihitung
    await clear();
    await page.evaluate(() => { __key('keydown', 'ControlLeft'); __key('keydown', 'KeyV'); __paste(window.__fromHost); });
    await waitFor(page, async () => vDown(await sent()));
    x = await sent();
    expect(vDown(x) && !x.ctrl.some((m) => m.t === 'clipimg'), 'gambar dari PC remote dikirim balik: ' + x.ctrl.filter((m) => m.t === 'clipimg').length + ' potongan');
    await page.evaluate(() => { __key('keyup', 'KeyV'); __key('keyup', 'ControlLeft'); });
    // PC itu versi lama (tanpa clipimg): Ctrl+V biasa, pengguna diberi tahu
    await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), hostInfo('ok'));
    await clear();
    await page.evaluate(() => { __key('keydown', 'ControlLeft'); __key('keydown', 'KeyV'); __paste(window.__png); });
    await waitFor(page, async () => vDown(await sent()));
    x = await sent();
    expect(vDown(x) && !x.ctrl.some((m) => m.t === 'clipimg'), 'PC versi lama: harus Ctrl+V biasa');
    expect((await page.textContent('#toast')).includes('belum bisa menerima gambar'), 'toast PC versi lama: ' + await page.textContent('#toast'));
  },

  // File dari PC ini langsung ke folder PC remote (bukan Downloads): Ctrl+C file di File Explorer PC ini, Ctrl+V di
  // sesi → file dikirim ke folder tempel PC itu dan masuk ke clipboard-nya; Ctrl+V baru ditekan di sana setelah siap.
  async 'file: Ctrl+V file dari PC ini ditempel di folder PC remote'(ctx) {
    const st = baseState();
    const { page } = await openSession(ctx, st);
    await waitFor(page, () => sessionUp(page));
    await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), Object.assign(hostInfo('ok'), { caps: ['secure', 'fetch', 'clipimg', 'dropto', 'pastefiles'] }));
    await page.evaluate(() => { __fakeFileHost(); window.__toasts = []; new MutationObserver(() => { const t = document.getElementById('toast'); if (!t.hidden) window.__toasts.push(t.textContent); }).observe(document.getElementById('toast'), { childList: true, subtree: true, attributes: true }); });
    const st2 = () => page.evaluate(() => {
      const dc = window.__pcs[0].dcs;
      return { file: dc.file.sent.filter((m) => m && m.t), got: dc.file.got, clip: dc.file.clipMsg, ctrl: dc.ctrl.sent, input: dc.input.sent, toasts: window.__toasts };
    });
    const vDown = (x) => x.input.some((m) => m[0] === 'k' && m[1] === 'KeyV' && m[2] === 1);
    await page.evaluate(() => { __key('keydown', 'ControlLeft'); __key('keydown', 'KeyV'); __pasteFiles([['foto liburan.jpg', 'image/jpeg', 70000], ['catatan.txt', 'text/plain', 12]]); });
    await waitFor(page, async () => !!(await st2()).clip, 5000);
    let x = await st2();
    const begins = x.file.filter((m) => m.t === 'begin');
    expect(begins.length === 2 && begins.every((m) => m.to === 'clip' && m.batch === begins[0].batch) && /^[a-z0-9]{1,40}$/.test(begins[0].batch),
      'file tempel harus satu kiriman "clip": ' + JSON.stringify(begins));
    expect(x.got.map((g) => g.name + ':' + g.got).join('|') === 'foto liburan.jpg:70000|catatan.txt:12', 'isi file: ' + JSON.stringify(x.got));
    expect(x.clip && x.clip.batch === begins[0].batch, 'clipfiles tidak dikirim untuk kiriman itu');
    expect(!vDown(x), 'V ditekan di PC remote sebelum file siap di clipboard-nya');
    expect(!x.toasts.some((t) => t.includes('Tersimpan di remote')), 'toast folder sementara tidak perlu tampil: ' + x.toasts.join(' / '));
    await page.evaluate(() => { __key('keyup', 'KeyV'); __key('keyup', 'ControlLeft'); });
    await page.evaluate((b) => window.__pcs[0].dcs.file.push({ t: 'clipfiles-ok', batch: b, n: 2 }), begins[0].batch);
    x = await st2();
    expect(x.ctrl.some((m) => m.t === 'combo' && JSON.stringify(m.keys) === '["ControlLeft","KeyV"]'), 'Ctrl+V tidak ditekan di PC remote setelah file siap');
    expect(x.toasts.some((t) => /^Mengirim .+ 100%/.test(t)) && !(await visible(page, '#toast')), 'kemajuannya tertinggal di layar: ' + await page.textContent('#toast'));
    // PC itu gagal mengisi clipboard: tidak ada Ctrl+V
    await page.evaluate(() => { window.__pcs[0].dcs.ctrl.sent.length = 0; window.__pcs[0].dcs.file.clipMsg = null; });
    await page.evaluate(() => { __key('keydown', 'ControlLeft'); __key('keydown', 'KeyV'); __pasteFiles([['a.pdf', 'application/pdf', 100]]); __key('keyup', 'KeyV'); __key('keyup', 'ControlLeft'); });
    await waitFor(page, async () => !!(await st2()).clip, 5000);
    x = await st2();
    await page.evaluate((b) => window.__pcs[0].dcs.file.push({ t: 'clipfiles-err', batch: b, text: 'clipboard PC tujuan sedang dipakai, coba tempel lagi' }), x.clip.batch);
    x = await st2();
    expect(!x.ctrl.some((m) => m.t === 'combo'), 'Ctrl+V tetap ditekan padahal file gagal masuk clipboard');
    expect((await page.textContent('#toast')).includes('sedang dipakai'), 'toast gagal: ' + await page.textContent('#toast'));
    // PC itu versi lama: Ctrl+V biasa dengan pemberitahuan, file tidak dikirim
    await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), hostInfo('ok'));
    await page.evaluate(() => { window.__pcs[0].dcs.input.sent.length = 0; window.__pcs[0].dcs.file.sent.length = 0; });
    await page.evaluate(() => { __key('keydown', 'ControlLeft'); __key('keydown', 'KeyV'); __pasteFiles([['b.docx', 'application/msword', 10]]); });
    await waitFor(page, async () => vDown(await st2()));
    x = await st2();
    expect(vDown(x) && !x.file.some((m) => m.t === 'begin'), 'PC versi lama: harus Ctrl+V biasa tanpa kirim file');
    expect((await page.textContent('#toast')).includes('belum bisa menerima file'), 'toast PC versi lama: ' + await page.textContent('#toast'));
  },

  // File yang diseret dari folder PC ini ke jendela sesi masuk ke folder File Explorer / Desktop PC remote yang ada
  // di titik lepas (PC itu yang menentukan foldernya), bukan ke Downloads.
  async 'file: diseret ke jendela sesi masuk ke folder di titik lepas'(ctx) {
    const st = baseState();
    const { page } = await openSession(ctx, st);
    await waitFor(page, () => sessionUp(page));
    await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), Object.assign(hostInfo('ok'), { caps: ['secure', 'fetch', 'clipimg', 'dropto', 'pastefiles'] }));
    expect((await page.getAttribute('#stage', 'data-drop')).includes('folder atau Desktop'), 'teks area lepas belum menyebut folder tujuan');
    // gambar PC remote 1920x1080; titik (25%, 75%) di gambar itu
    const pt = await page.evaluate(() => {
      __fakeFileHost(); window.__dir = 'C:\\Users\\a\\Desktop';
      const v = document.getElementById('video');
      Object.defineProperty(v, 'videoWidth', { configurable: true, get: () => 1920 });
      Object.defineProperty(v, 'videoHeight', { configurable: true, get: () => 1080 });
      const r = document.getElementById('stage').getBoundingClientRect(), sc = Math.min(r.width / 1920, r.height / 1080);
      const dw = 1920 * sc, dh = 1080 * sc, ox = r.left + (r.width - dw) / 2, oy = r.top + (r.height - dh) / 2;
      return { x: ox + 0.25 * dw, y: oy + 0.75 * dh, outX: r.left + 2, outY: oy > r.top + 4 ? r.top + 2 : oy + dh + 2, letter: oy > r.top + 4 || oy + dh < r.bottom - 4 || ox > r.left + 4 };
    });
    await page.evaluate((p) => __drop(p.x, p.y, [['a.jpg', 'image/jpeg', 5000], ['b.png', 'image/png', 3000]]), pt);
    await waitFor(page, async () => (await page.textContent('#toast')).includes('2 file tersimpan'), 5000);
    const begins = (await page.evaluate(() => window.__pcs[0].dcs.file.sent.filter((m) => m && m.t === 'begin')));
    expect(begins.length === 2 && begins.every((m) => m.to === 'drop' && m.batch === begins[0].batch), 'kiriman seret harus "drop": ' + JSON.stringify(begins));
    expect(Math.abs(begins[0].x - 0.25) < 0.002 && Math.abs(begins[0].y - 0.75) < 0.002, 'titik lepas: ' + begins[0].x + ',' + begins[0].y);
    expect((await page.textContent('#toast')).includes('2 file tersimpan di remote: C:\\Users\\a\\Desktop'), 'toast: ' + await page.textContent('#toast'));
    // dilepas di pinggiran hitam (bukan di gambar PC remote): ke folder file kiriman seperti biasa
    if (pt.letter) {
      await page.evaluate(() => { window.__pcs[0].dcs.file.sent.length = 0; window.__dir = ''; });
      await page.evaluate((p) => __drop(p.outX, p.outY, [['c.txt', 'text/plain', 10]]), pt);
      await waitFor(page, async () => (await page.evaluate(() => window.__pcs[0].dcs.file.sent.some((m) => m && m.t === 'begin'))));
      const b = await page.evaluate(() => window.__pcs[0].dcs.file.sent.find((m) => m && m.t === 'begin'));
      expect(b && !b.to, 'di luar gambar harus ke folder file kiriman: ' + JSON.stringify(b));
      await waitFor(page, async () => (await page.textContent('#toast')).includes('Tersimpan di remote'));
    }
    // PC itu versi lama: tanpa tujuan (folder file kiriman)
    await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), hostInfo('ok'));
    await page.evaluate(() => { window.__pcs[0].dcs.file.sent.length = 0; });
    await page.evaluate((p) => __drop(p.x, p.y, [['d.txt', 'text/plain', 10]]), pt);
    await waitFor(page, async () => (await page.evaluate(() => window.__pcs[0].dcs.file.sent.some((m) => m && m.t === 'begin'))));
    const old = await page.evaluate(() => window.__pcs[0].dcs.file.sent.find((m) => m && m.t === 'begin'));
    expect(old && !old.to, 'PC versi lama tidak boleh diberi tujuan baru: ' + JSON.stringify(old));
  },

  // Transfer file dua panel: kiri folder PC ini (API file lokal), kanan folder PC remote (kanal file). Jelajah dengan
  // klik dua kali, pilih banyak, Kirim → / ← Ambil (folder utuh, termasuk folder kosong), klik dua kali file = pindah
  // ke seberang tanpa menimpa; selama jendela terbuka tombol tidak diteruskan ke PC remote, Esc menutup.
  async 'transfer: dua panel, kirim dan ambil file serta folder'(ctx) {
    const st = baseState();
    st.jeda = 35; // panel PC ini selalu terlambat dimuat ulang: klik yang tidak menunggu fmIdle mengenai baris yang salah
    const lfs = fakeLocalFS(st, {
      'C:\\': null, 'C:\\Users\\a\\Dokumen\\laporan.txt': 'L'.repeat(1500), 'C:\\Users\\a\\Dokumen\\Foto\\a.jpg': 'a'.repeat(70000),
      'C:\\Users\\a\\Dokumen\\Foto\\sub\\b.jpg': 'b'.repeat(10), 'C:\\Users\\a\\Dokumen\\Foto\\kosong': null,
    });
    const { page } = await openSession(ctx, st);
    await waitFor(page, () => sessionUp(page));
    await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), Object.assign(hostInfo('ok'), { caps: ['secure', 'fetch', 'fs'] }));
    await page.evaluate(() => {
      __fakeRemote({ 'D:\\': null, 'D:\\Kerja\\remote.txt': 'R'.repeat(40000), 'D:\\Kerja\\Arsip\\x\\y.txt': 'YYYYY', 'D:\\Kerja\\Arsip\\kosong': null });
    });
    await page.evaluate(() => document.getElementById('bFile').click());
    const rows = (side) => page.$$eval(`#fm${side} .fm-row .fm-n`, (e) => e.map((x) => x.textContent));
    const idle = () => fmIdle(page, 10000);
    await waitFor(page, async () => (await rows('L')).includes('Dokumen') && (await rows('R')).includes('D:'));
    expect(await visible(page, '#fm'), 'jendela Transfer file tidak terbuka');
    expect((await rows('L')).includes('Dokumen') && (await rows('R')).includes('D:'), 'daftar awal: ' + JSON.stringify([await rows('L'), await rows('R')]));
    const at = async (side, name) => { const i = (await rows(side)).indexOf(name); expect(i >= 0, `${name} tidak ada di panel ${side}: ${await rows(side)}`); return `#fm${side} .fm-row[data-i="${i}"]`; };
    await page.dblclick(await at('L', 'Dokumen'));
    await waitFor(page, async () => (await rows('L')).includes('laporan.txt'));
    await page.dblclick(await at('R', 'D:'));
    await waitFor(page, async () => (await rows('R')).includes('Kerja'));
    await page.dblclick(await at('R', 'Kerja'));
    await waitFor(page, async () => (await rows('R')).includes('remote.txt'));
    expect(await page.inputValue('#fmR .fm-path') === 'D:\\Kerja', 'path kanan: ' + await page.inputValue('#fmR .fm-path'));
    expect(JSON.stringify(await rows('L')) === '["Foto","laporan.txt"]', 'folder di atas file: ' + await rows('L'));
    // pilih file + folder (Ctrl+klik), Kirim →
    await page.click(await at('L', 'laporan.txt'));
    await page.click(await at('L', 'Foto'), { modifiers: ['Control'] });
    expect((await page.textContent('#fmL .fm-info')).includes('2 dipilih'), 'info pilihan: ' + await page.textContent('#fmL .fm-info'));
    await page.click('#fmSend');
    await waitFor(page, () => page.evaluate(() => window.__rfs.files.has('D:\\Kerja\\Foto\\sub\\b.jpg')), 10000);
    await idle();
    const rfs = () => page.evaluate(() => [...window.__rfs.files].map(([q, c]) => q + ':' + c.length).sort());
    let r = await rfs();
    for (const want of ['D:\\Kerja\\laporan.txt:1500', 'D:\\Kerja\\Foto\\a.jpg:70000', 'D:\\Kerja\\Foto\\sub\\b.jpg:10']) expect(r.includes(want), 'di PC remote tidak ada ' + want + ': ' + r);
    expect(await page.evaluate(() => window.__rfs.dirs.has('D:\\Kerja\\Foto\\kosong')), 'folder kosong tidak ikut dibuat di PC remote');
    const begins = await page.evaluate(() => window.__pcs[0].dcs.file.log.filter((m) => m.t === 'begin'));
    expect(begins.length === 3 && begins.every((m) => m.to === 'dir' && m.dir === 'D:\\Kerja'), 'kiriman harus ke folder yang dibuka: ' + JSON.stringify(begins));
    expect(begins.some((m) => m.rel === 'Foto/sub/b.jpg'), 'path relatif isi folder: ' + JSON.stringify(begins.map((m) => m.rel)));
    expect((await page.textContent('#toast')).includes('3 file selesai'), 'ringkasan kirim: ' + await page.textContent('#toast'));
    await waitFor(page, async () => (await rows('R')).includes('Foto'));
    expect((await rows('R')).includes('Foto'), 'panel PC remote tidak dimuat ulang setelah kirim');
    // ← ambil file + folder dari PC remote
    await page.click(await at('R', 'remote.txt'));
    await page.click(await at('R', 'Arsip'), { modifiers: ['Control'] });
    await page.click('#fmGet');
    await waitFor(page, async () => lfs.files.get('C:\\Users\\a\\Dokumen\\Arsip\\x\\y.txt') === 'YYYYY', 10000);
    await idle();
    expect((lfs.files.get('C:\\Users\\a\\Dokumen\\remote.txt') || '').length === 40000, 'isi unduhan: ' + (lfs.files.get('C:\\Users\\a\\Dokumen\\remote.txt') || '').length);
    expect(lfs.dirs.has('C:\\Users\\a\\Dokumen\\Arsip\\kosong'), 'folder kosong dari PC remote tidak ikut dibuat');
    expect(await page.evaluate(() => window.__pcs[0].dcs.file.log.filter((m) => m.t === 'get').every((m) => m.big === true)), 'unduhan ke disk harus tanpa batas memori');
    expect((await page.textContent('#toast')).includes('2 file selesai'), 'ringkasan ambil: ' + await page.textContent('#toast'));
    if (process.env.BD_SHOT) { // tangkapan layar jendela Transfer file untuk diperiksa mata: BD_SHOT=berkas.png
      await page.click(await at('R', 'Foto')); await page.click(await at('L', 'laporan.txt'));
      await page.screenshot({ path: process.env.BD_SHOT });
    }
    // klik dua kali file: pindah ke seberang, nama yang sudah ada tidak ditimpa
    await page.dblclick(await at('L', 'laporan.txt'));
    await waitFor(page, async () => (await rfs()).includes('D:\\Kerja\\laporan (1).txt:1500'), 10000);
    expect((await rfs()).includes('D:\\Kerja\\laporan (1).txt:1500') && (await rfs()).includes('D:\\Kerja\\laporan.txt:1500'), 'klik dua kali / nama sama: ' + await rfs());
    await idle();
    // tombol tidak diteruskan ke PC remote; tangkapan tombol sistem dilepas; Esc menutup
    const n0 = await page.evaluate(() => window.__pcs[0].dcs.input.sent.length);
    await page.keyboard.press('KeyA');
    expect(await page.evaluate(() => window.__pcs[0].dcs.input.sent.length) === n0, 'tombol diteruskan ke PC remote saat jendela Transfer file terbuka');
    expect((await posts(page)).some((m) => m && m.cmd === 'capture' && m.on === false), 'tangkapan tombol sistem tidak dilepas');
    await page.keyboard.press('Escape');
    expect(!(await visible(page, '#fm')), 'Esc tidak menutup jendela Transfer file');
    expect(st.fsCalls.length > 0, 'API file lokal tidak dipakai');
  },

  // BUG-24: folder yang lambat dibaca tidak menggantikan folder yang dibuka sesudahnya, juga bila yang lambat itu gagal, di
  // kedua panel, lewat klik maupun path yang diketik. Selama folder tujuannya dimuat, tidak ada yang bisa dikirim ke sana.
  async 'transfer: folder yang lambat tidak menggantikan folder yang dibuka sesudahnya'(ctx) {
    const st = baseState();
    fakeLocalFS(st, { 'C:\\': null, 'C:\\Lambat\\l.txt': 'l', 'C:\\Rusak': null, 'C:\\Cepat\\c.txt': 'c', 'C:\\Asal\\kirim.txt': 'K'.repeat(20000), 'C:\\Asal\\Isi\\dalam.txt': 'D' });
    const ls = st.routes['/api/local/fs/ls'];
    st.routes['/api/local/fs/ls'] = (req, res, body, json) => {
      const q = decodeURIComponent(req.url);
      setTimeout(() => (/Rusak/.test(q) ? json({ err: 'Folder / file tidak ditemukan' }) : ls(req, res, body, json)), /Lambat|Rusak/.test(q) ? 700 : 0);
    };
    const { page } = await openSession(ctx, st);
    await waitFor(page, () => sessionUp(page));
    await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), Object.assign(hostInfo('ok'), { caps: ['secure', 'fetch', 'fs'] }));
    await page.evaluate(() => {
      __fakeRemote({ 'D:\\': null, 'D:\\Lambat\\l.txt': 'l', 'D:\\Rusak': null, 'D:\\Cepat\\c.txt': 'c', 'D:\\Tujuan\\ada.txt': 'x' });
      const real = window.fmReq;
      window.fmReq = async (m, ...a) => {
        if (m.t === 'ls' && /Lambat|Rusak/.test(m.path)) await new Promise((ok) => setTimeout(ok, 700));
        if (m.t === 'ls' && /Rusak/.test(m.path)) throw new Error('tidak ada');
        return real(m, ...a);
      };
      localStorage.setItem('bd.fm.L', 'C:\\'); localStorage.setItem('bd.fm.R.444555666', 'D:\\');
      document.getElementById('bFile').click();
    });
    await fmIdle(page, 8000);
    const at = (s) => page.evaluate((x) => FM[x].path + '|' + FM[x].rows.map((y) => y.name).join(), s);
    const typed = async (s, p) => { await page.fill(`#fm${s} .fm-path`, p); await page.press(`#fm${s} .fm-path`, 'Enter'); };
    for (const [s, root] of [['L', 'C:\\'], ['R', 'D:\\']]) {
      for (const slow of ['Lambat', 'Rusak']) {
        await page.dblclick(`#fm${s} .fm-row:has(.fm-n:text-is("${slow}"))`);
        await typed(s, root + 'Cepat');
        await waitFor(page, async () => (await at(s)).startsWith(root + 'Cepat'));
        await page.waitForTimeout(900);
        expect(await at(s) === root + 'Cepat|c.txt' && !(await page.evaluate((x) => FM[x].loading, s)), `panel ${s}, sesudah ${slow}: ${await at(s)}`);
        expect(!/tidak ditemukan|tidak ada/.test(await page.textContent('#toast')), 'galat folder yang sudah ditinggalkan tampil: ' + await page.textContent('#toast'));
        await typed(s, root);
        await fmIdle(page);
      }
    }
    // kotak path menulis folder yang tampil, jadi tujuan kiriman: sesudah path yang tidak bisa dibuka, dan path yang belum di-Enter
    for (const [s, root] of [['L', 'C:\\'], ['R', 'D:\\']]) {
      await typed(s, root + 'Rusak');
      await waitFor(page, async () => (await page.inputValue(`#fm${s} .fm-path`)) === root);
      expect((await page.inputValue(`#fm${s} .fm-path`)) === root, `panel ${s}, path yang gagal: ${await page.inputValue(`#fm${s} .fm-path`)}`);
      await page.fill(`#fm${s} .fm-path`, root + 'Cepat');
      // jendelanya ditinggalkan (Alt+Tab): kotaknya mendapat "blur" tetapi tetap aktif, dan ketikannya tidak hilang
      await page.evaluate((x) => { const b = fmEl(FM[x]).querySelector('.fm-path'); b.focus(); b.dispatchEvent(new FocusEvent('blur')); }, s);
      expect((await page.inputValue(`#fm${s} .fm-path`)) === root + 'Cepat', `panel ${s}, jendela ditinggalkan: ${await page.inputValue(`#fm${s} .fm-path`)}`);
      await page.click(`#fm${s} .fm-info`);
      await page.evaluate((x) => fmEl(FM[x]).querySelector('.fm-path').blur(), s);
      expect((await page.inputValue(`#fm${s} .fm-path`)) === root, `panel ${s}, path yang tidak dibuka: ${await page.inputValue(`#fm${s} .fm-path`)}`);
    }
    // folder tujuan masih dimuat: tidak dikirim, lewat tombol maupun klik dua kali
    await typed('L', 'C:\\Asal'); await typed('R', 'D:\\Tujuan');
    await fmIdle(page);
    await page.click('#fmL .fm-row:has(.fm-n:text-is("kirim.txt"))');
    expect(!(await fmDim(page, '#fmSend')), 'Kirim seharusnya bisa');
    await typed('R', 'D:\\Lambat');
    expect(await fmDim(page, '#fmSend'), 'Kirim menyala selagi folder tujuannya dimuat');
    await page.dblclick('#fmL .fm-row:has(.fm-n:text-is("kirim.txt"))');
    expect(/Folder tujuan masih dimuat/.test(await page.textContent('#toast')) && !(await page.evaluate(() => window.__pcs[0].dcs.file.log.some((m) => m.t === 'begin'))), 'terkirim ke folder yang belum pasti');
    await fmIdle(page);
    // transfer selesai selagi folder lain sedang dibuka: panelnya tetap menuju folder itu
    await typed('R', 'D:\\Tujuan');
    await fmIdle(page);
    await page.click('#fmL .fm-row:has(.fm-n:text-is("kirim.txt"))');
    await page.evaluate(() => { const run = window.fmUpload; window.fmUpload = async (j) => { await run(j); fmGo(FM.R, 'D:\\Lambat'); }; });
    await page.click('#fmSend');
    await waitFor(page, async () => /1 file selesai/.test(await page.textContent('#toast')));
    await fmIdle(page);
    expect(await at('R') === 'D:\\Lambat|l.txt' && await page.evaluate(() => window.__rfs.files.has('D:\\Tujuan\\kirim.txt')), 'sesudah transfer: ' + await at('R'));
  },

  // Panel tujuan yang masih menampilkan daftar drive dan folder umum: file masuk ke tempat yang disorot di sana, atau ke Unduhan, dan
  // folder itu lalu terbuka. Berlaku untuk tombol, klik dua kali, dan seret. Tombol yang redup menyebut alasannya saat ditekan.
  async 'transfer: panel tujuan yang belum membuka folder memakai Unduhan atau tempat yang disorot'(ctx) {
    const st = baseState();
    const lfs = fakeLocalFS(st, { 'C:\\': null, 'C:\\Users\\a\\Downloads': null, 'C:\\Users\\a\\Documents\\punya.txt': 'p'.repeat(20) });
    const { page } = await openSession(ctx, st);
    await waitFor(page, () => sessionUp(page));
    await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), Object.assign(hostInfo('ok'), { caps: ['secure', 'fetch', 'fs'] }));
    await page.evaluate(() => {
      __fakeRemote({ 'D:\\Kerja\\satu.txt': '1', 'D:\\Kerja\\dua.txt': '22', 'D:\\Kerja\\tiga.txt': '333', 'C:\\Users\\r\\Downloads': null, 'C:\\Users\\r\\Documents': null });
      localStorage.setItem('bd.fm.R.444555666', 'D:\\Kerja');
      document.getElementById('bFile').click();
    });
    await waitFor(page, () => page.evaluate(() => FM.R.path === 'D:\\Kerja' && FM.L.rows.length === 3));
    await fmIdle(page);
    const row = (s, n) => `#fm${s} .fm-row:has(.fm-n:text-is("${n}"))`;
    const foot = (s) => page.textContent(`#fm${s} .fm-info`);
    const home = async (s) => { await page.click(`#fm${s} .fm-home`); await fmIdle(page); };
    const done = async () => { await waitFor(page, async () => /file selesai/.test(await page.textContent('#toast')), 8000); await fmIdle(page); };
    const rfs = (f) => page.evaluate((x) => window.__rfs.files.has(x), f);
    const begins = () => page.evaluate(() => window.__pcs[0].dcs.file.log.filter((m) => m.t === 'begin').length);
    // belum ada yang dipilih: keduanya redup, dan alasannya menyebut sisi yang benar
    expect(await fmDim(page, '#fmSend') && await fmDim(page, '#fmGet'), 'belum ada yang dipilih, tapi tombolnya menyala');
    let why = await fmPress(page, '#fmGet');
    expect(why === 'Pilih dulu yang mau diambil di PC remote', 'alasan Ambil: ' + why);
    // file dipilih di kanan, kiri masih daftar drive: Ambil menyala dan tujuannya tertulis
    await page.click(row('R', 'satu.txt'));
    expect(!(await fmDim(page, '#fmGet')) && await foot('L') === 'Yang diambil masuk ke Unduhan', 'Ambil redup, atau tujuannya tidak tertulis: ' + await foot('L'));
    why = await fmPress(page, '#fmSend');
    expect(why === 'Buka dulu foldernya di PC ini, lalu pilih yang mau dikirim' && await begins() === 0, 'alasan Kirim: ' + why);
    await page.click('#fmGet');
    await done();
    expect(lfs.files.get('C:\\Users\\a\\Downloads\\satu.txt') === '1', 'tidak masuk ke Unduhan: ' + [...lfs.files.keys()]);
    expect(await page.evaluate(() => FM.L.path + '|' + FM.L.rows.map((x) => x.name)) === 'C:\\Users\\a\\Downloads|satu.txt', 'Unduhan tidak terbuka di panel kiri');
    // tempat yang disorot (klik sekali) menjadi tujuannya, dan bukan sesuatu yang bisa dikirim
    await home('L');
    await page.click(row('L', 'Dokumen'));
    expect(await foot('L') === 'Yang diambil masuk ke Dokumen' && await fmDim(page, '#fmSend'), 'tempat yang disorot: ' + await foot('L'));
    await page.dblclick(row('R', 'dua.txt'));
    await done();
    expect(lfs.files.get('C:\\Users\\a\\Documents\\dua.txt') === '22', 'klik dua kali tidak masuk ke tempat yang disorot: ' + [...lfs.files.keys()]);
    // arah sebaliknya: panel PC remote di daftar drive
    await home('R');
    await page.click(row('L', 'punya.txt'));
    expect(!(await fmDim(page, '#fmSend')) && await foot('R') === 'Yang dikirim masuk ke Unduhan', 'Kirim redup, atau tujuannya tidak tertulis: ' + await foot('R'));
    why = await fmPress(page, '#fmGet');
    expect(why === 'Buka dulu foldernya di PC remote, lalu pilih yang mau diambil', 'alasan Ambil: ' + why);
    await page.click('#fmSend');
    await done();
    expect(await rfs('C:\\Users\\r\\Downloads\\punya.txt') && await page.evaluate(() => FM.R.path) === 'C:\\Users\\r\\Downloads', 'tidak masuk ke Unduhan PC remote');
    await page.click('#fmL .fm-list', { position: { x: 20, y: 300 } }); // bagian kosong: pilihannya dilepas
    why = await fmPress(page, '#fmSend');
    expect(why === 'Pilih dulu yang mau dikirim di PC ini', 'alasan Kirim: ' + why);
    // diseret ke daftar itu: ke tempat yang ditunjuk, disorot selama ditunjuk; dilepas di bagian kosong = Unduhan
    const drag = (type, from, to, files, text) => page.evaluate(([type, from, to, files, text]) => {
      const dt = window.__dt = type === 'dragstart' ? new DataTransfer() : window.__dt || new DataTransfer();
      for (const n of files || []) dt.items.add(new File(['isi'], n, { type: 'text/plain' }));
      const el = document.querySelector(from || to);
      (text ? el.querySelector('.fm-n').firstChild : el).dispatchEvent(new DragEvent(type, { dataTransfer: dt, bubbles: true, cancelable: true }));
    }, [type, from, to, files, text]);
    const at = async (s, n) => { const i = await page.$$eval(`#fm${s} .fm-row .fm-n`, (e, x) => e.findIndex((y) => y.textContent === x), n); return `#fm${s} .fm-row[data-i="${i}"]`; };
    await page.evaluate(() => fmGo(FM.R, 'D:\\Kerja')); await home('L');
    await drag('dragstart', await at('R', 'tiga.txt'));
    await drag('dragover', null, await at('L', 'Dokumen'));
    expect(await foot('L') === 'Yang diambil masuk ke Dokumen', 'yang ditunjuk seretan tidak disorot: ' + await foot('L'));
    await drag('dragleave', null, '#fmL');
    expect(await foot('L') === 'Yang diambil masuk ke Unduhan', 'sorotan seretan tertinggal: ' + await foot('L'));
    await drag('dragover', null, await at('L', 'Dokumen'));
    await drag('drop', null, await at('L', 'Dokumen'));
    await done();
    expect(lfs.files.get('C:\\Users\\a\\Documents\\tiga.txt') === '333', 'seret ke Dokumen: ' + [...lfs.files.keys()]);
    await home('L');
    await drag('dragstart', await at('R', 'tiga.txt'));
    await drag('drop', null, '#fmL .fm-list');
    await done();
    expect(lfs.files.get('C:\\Users\\a\\Downloads\\tiga.txt') === '333', 'seret ke bagian kosong: ' + [...lfs.files.keys()]);
    // file dari File Explorer ke daftar drive PC remote; seperti di Firefox, yang ditunjuk seretannya teks barisnya
    await home('R');
    await page.evaluate(() => { window.__dt = null; });
    await drag('drop', null, await at('R', 'Dokumen'), ['dari-explorer.txt'], true);
    await done();
    expect(await rfs('C:\\Users\\r\\Documents\\dari-explorer.txt'), 'file Explorer tidak masuk ke tempat yang ditunjuk');
    // selagi ada yang berjalan, dan PC remote yang daftarnya tidak memuat Unduhan
    await page.evaluate(() => { FM.busy = true; fmInfo(FM.L); });
    expect(await fmDim(page, '#fmGet') && await fmPress(page, '#fmGet') === 'Masih ada transfer yang berjalan', 'alasan selagi berjalan: ' + await page.textContent('#toast'));
    await page.evaluate(() => { FM.busy = false; window.__rfs.dirs.delete('C:\\Users\\r\\Downloads'); });
    await home('R');
    await page.evaluate(() => fmGo(FM.L, 'C:\\Users\\a\\Documents'));
    await page.click(row('L', 'punya.txt'));
    expect(await foot('R') === 'Pilih drive atau folder' && await fmPress(page, '#fmSend') === 'Buka dulu folder tujuan di PC remote', 'tanpa Unduhan: ' + await foot('R') + ' / ' + await page.textContent('#toast'));
  },

  // Isi folder yang diambil dibaca dulu (walk). Panel yang berpindah selagi itu tidak mengubah asal maupun tujuannya.
  async 'transfer: panel yang berpindah selagi disiapkan tidak mengubah tujuannya'(ctx) {
    const st = baseState();
    const lfs = fakeLocalFS(st, { 'C:\\': null, 'C:\\Tujuan': null, 'C:\\Lain': null });
    const { page } = await openSession(ctx, st);
    await waitFor(page, () => sessionUp(page));
    await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), Object.assign(hostInfo('ok'), { caps: ['secure', 'fetch', 'fs'] }));
    await page.evaluate(() => {
      __fakeRemote({ 'D:\\Asal\\Isi\\dalam.txt': 'DDD', 'D:\\Lain': null });
      const real = window.fmReq;
      window.fmReq = async (m, ...a) => { if (m.t === 'walk') await new Promise((ok) => { window.__lanjut = ok; }); return real(m, ...a); };
      localStorage.setItem('bd.fm.L', 'C:\\Tujuan'); localStorage.setItem('bd.fm.R.444555666', 'D:\\Asal');
      document.getElementById('bFile').click();
    });
    await waitFor(page, () => page.evaluate(() => FM.R.path === 'D:\\Asal' && FM.L.path === 'C:\\Tujuan'));
    await fmIdle(page);
    await page.click('#fmR .fm-row:has(.fm-n:text-is("Isi"))');
    await page.click('#fmGet');
    await waitFor(page, () => page.evaluate(() => !!window.__lanjut));
    await page.evaluate(() => Promise.all([fmGo(FM.L, 'C:\\Lain'), fmGo(FM.R, 'D:\\Lain')]));
    await page.evaluate(() => window.__lanjut());
    await waitFor(page, async () => /file selesai/.test(await page.textContent('#toast')));
    expect(lfs.files.get('C:\\Tujuan\\Isi\\dalam.txt') === 'DDD', 'tersimpan di: ' + [...lfs.files.keys()].join() + ' / ' + await page.textContent('#toast'));
  },

  // Batal di tengah unduhan: file setengah jadi dihapus, PC remote diminta berhenti, dan unduhan berikutnya tidak
  // tercampur sisa isinya. PC versi lama: folder tidak bisa dibuka, file dikirim ke folder file kiriman seperti dulu.
  // Folder lain dibuka selagi folder baru sedang dibuat: panelnya tidak ditarik kembali ke folder yang tadi
  async 'transfer: pindah folder selagi folder baru dibuat'(ctx) {
    const { page } = await openSession(ctx, baseState());
    page.on('dialog', (d) => d.accept('Baru'));
    await waitFor(page, () => sessionUp(page));
    await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), Object.assign(hostInfo('ok'), { caps: ['secure', 'fetch', 'fs'] }));
    await page.evaluate(() => {
      __fakeRemote({ 'D:\\Kerja\\satu.txt': 'x', 'D:\\Kerja\\Arsip': null });
      const real = window.fmReq; // jawaban "folder dibuat" datang belakangan
      window.fmReq = (m, ...a) => (m.t === 'mkdir' ? new Promise((ok) => { window.__jadi = ok; }).then(() => real(m, ...a)) : real(m, ...a));
      localStorage.setItem('bd.fm.R.444555666', 'D:\\Kerja');
      document.getElementById('bFile').click();
    });
    const at = () => page.evaluate(() => (FM.R.loading ? '' : FM.R.path));
    await waitFor(page, async () => (await at()) === 'D:\\Kerja');
    await page.evaluate(() => { window.__buat = fmMkdir(FM.R); });
    await page.evaluate(() => fmGo(FM.R, 'D:\\Kerja\\Arsip'));
    await page.evaluate(() => { window.__jadi(); return window.__buat; });
    await waitFor(page, async () => !!(await at()));
    expect((await at()) === 'D:\\Kerja\\Arsip', 'ditarik ke ' + await at());
    // tetap di folder itu: folder barunya langsung tampil
    await page.evaluate(() => { window.__buat = fmMkdir(FM.R); });
    await page.evaluate(() => { window.__jadi(); return window.__buat; });
    expect(await page.evaluate(() => FM.R.items.some((x) => x.name === 'Baru')), 'folder baru tidak tampil');
  },

  async 'transfer: batal di tengah dan PC versi lama'(ctx) {
    const st = baseState();
    const lfs = fakeLocalFS(st, { 'C:\\Users\\a\\Dokumen\\catatan.txt': 'c'.repeat(100) });
    const { page } = await openSession(ctx, st, { });
    await waitFor(page, () => sessionUp(page));
    await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), Object.assign(hostInfo('ok'), { caps: ['secure', 'fetch', 'fs'] }));
    await page.evaluate(() => {
      // 2,3 MB: isi ditulis ke disk per 1 MB, jadi batal terjadi setelah potongan pertama tertulis
      __fakeRemote({ 'D:\\Besar\\film.mp4': 'F'.repeat(16384 * 140), 'D:\\Besar\\kedua.bin': 'K'.repeat(16384 * 100), 'C:\\Users\\r\\Downloads\\FarGrip': null }, { slow: 20 });
      localStorage.setItem('bd.fm.L', 'C:\\Users\\a\\Dokumen'); localStorage.setItem('bd.fm.R.444555666', 'D:\\Besar');
    });
    await page.evaluate(() => document.getElementById('bFile').click());
    const rows = (side) => page.$$eval(`#fm${side} .fm-row .fm-n`, (e) => e.map((x) => x.textContent));
    const at = async (side, name) => { const i = (await rows(side)).indexOf(name); expect(i >= 0, `${name} tidak ada di panel ${side}: ${await rows(side)}`); return `#fm${side} .fm-row[data-i="${i}"]`; };
    await waitFor(page, async () => (await rows('L')).includes('catatan.txt') && (await rows('R')).includes('film.mp4'));
    expect((await rows('R')).includes('film.mp4'), 'folder terakhir PC remote tidak dibuka lagi: ' + await rows('R'));
    await page.click(await at('R', 'film.mp4'));
    await page.click('#fmGet');
    await waitFor(page, async () => st.fsCalls.some((u) => u.startsWith('/api/local/fs/chunk')), 8000);
    expect(await visible(page, '#fmQueue'), 'bilah kemajuan tidak tampil');
    await page.click('#fmCancel');
    await fmIdle(page, 8000);
    expect((await page.textContent('#toast')).includes('Transfer dibatalkan'), 'toast batal: ' + await page.textContent('#toast'));
    expect(!lfs.files.has('C:\\Users\\a\\Dokumen\\film.mp4'), 'file setengah jadi tidak dihapus');
    expect(await page.evaluate(() => window.__pcs[0].dcs.file.aborted) >= 1, 'PC remote tidak diminta berhenti (dl-abort)');
    // unduhan berikutnya bersih: sisa film.mp4 yang masih datang (1,5 detik setelah batal) tidak tercampur
    await page.click(await at('R', 'kedua.bin'));
    await page.click('#fmGet');
    await fmIdle(page, 15000);
    const kedua = lfs.files.get('C:\\Users\\a\\Dokumen\\kedua.bin') || '';
    expect(kedua.length === 16384 * 100 && !kedua.includes('F'), 'unduhan setelah batal tercampur / tidak lengkap: ' + kedua.length + ' byte, ada F: ' + kedua.includes('F'));
    // PC versi lama (tanpa fs): panel kanan memberi tahu, Kirim → ke folder file kiriman
    await page.keyboard.press('Escape');
    await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), hostInfo('ok'));
    await page.evaluate(() => document.getElementById('bFile').click());
    await waitFor(page, async () => (await page.textContent('#fmR .fm-list')).includes('versi lama'));
    expect((await page.textContent('#fmR .fm-list')).includes('versi lama'), 'panel kanan PC versi lama: ' + await page.textContent('#fmR .fm-list'));
    await fmIdle(page); // dibuka lagi = dimuat ulang
    await page.click(await at('L', 'catatan.txt'));
    await page.click('#fmSend');
    await waitFor(page, () => page.evaluate(() => (window.__rfs.files.get('C:\\Users\\r\\Downloads\\FarGrip\\catatan.txt') || '').length === 100), 8000);
    const b = await page.evaluate(() => window.__pcs[0].dcs.file.log.filter((m) => m.t === 'begin').pop());
    expect(b && !b.to && b.name === 'catatan.txt', 'PC versi lama: harus kiriman biasa: ' + JSON.stringify(b));
    expect(await page.evaluate(() => window.__rfs.files.get('C:\\Users\\r\\Downloads\\FarGrip\\catatan.txt').length) === 100, 'isi file ke PC versi lama');
  },

  // Kalimat dari PC itu (file, unduhan, clipboard, privasi, encoder) dan dari API lokal dicari di katalog host saat tiba;
  // yang tidak dikenal tampil apa adanya. Nama tempat awal ("Dokumen") ikut diterjemahkan, folder bernama sama tidak.
  // Tanpa pilihan bahasa, semuanya tampil seperti yang dikirim.
  async 'bahasa: teks dari PC itu diterjemahkan saat tiba di jendela sesi'(ctx) {
    const host = [{ 'Folder tidak ada': 'No such folder', Dokumen: 'Documents', 'Kerja sama': 'Teamwork', 'bawaan Windows': 'Windows built-in' }, [['tidak bisa disimpan: {rest}', 'could not save: {rest}']]];
    const from = 'tidak bisa disimpan: Folder tidak ada', into = 'could not save: No such folder', asing = 'kalimat baru';
    for (const en of [false, true]) {
      const st = baseState(), t = en ? into : from, isi = (a, b) => (en ? b : a);
      if (en) st.storage = { 'bd.lang': 'en' };
      fakeLocalFS(st, { 'C:\\Users\\a\\Documents\\catatan.txt': 'c' });
      st.routes['/i18n-en-host.js'] = (req, res) => { res.writeHead(200, { 'Content-Type': 'text/javascript' }); res.end(`bdLang.addHost('en', 'host', ${JSON.stringify(host[0])}, ${JSON.stringify(host[1])});`); };
      const { page } = await openSession(ctx, st);
      await waitFor(page, () => sessionUp(page));
      expect((await page.evaluate(() => bdLang.lang)) === isi('id', 'en'), 'bahasa halaman: ' + await page.evaluate(() => bdLang.lang));
      await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), Object.assign(hostInfo('ok'), { encoder: 'bawaan Windows', caps: ['privacy', 'fetch', 'fs', 'clipimg', 'pastefiles'] }));
      const said = async (what, ch, m, want) => {
        await page.evaluate(([c, x]) => window.__pcs[0].dcs[c].push(x), [ch, m]);
        expect((await page.textContent('#toast')) === want, `${en ? 'en' : 'id'}, ${what}: ${await page.textContent('#toast')}`);
      };
      await said('file', 'file', { t: 'error', text: from }, isi('Gagal: ', 'Failed: ') + t);
      await said('file, tidak dikenal', 'file', { t: 'error', text: asing }, isi('Gagal: ', 'Failed: ') + asing);
      await said('unduhan', 'file', { t: 'dl-error', text: from }, isi('Gagal mengambil file: ', "Couldn't get the file: ") + t);
      await said('privasi', 'ctrl', { t: 'privacy', ok: false, on: false, err: from }, isi('Mode privasi tidak bisa dinyalakan: ', "Privacy mode can't be turned on: ") + t);
      expect((await page.textContent('#privErr')) === t, 'dialog privasi: ' + await page.textContent('#privErr'));
      await said('privasi, diakhiri di sana', 'ctrl', { t: 'privacy', ok: false, on: false, killed: true, err: from }, t);
      for (const [ch, m, id, en2] of [
        ['ctrl', { t: 'clipimg-err', id: 'uji', err: from }, 'Gambar tidak bisa ditempel di PC remote: ', "The image can't be pasted on the remote PC: "],
        ['file', { t: 'clipfiles-err', batch: 'uji', text: from }, 'File tidak bisa ditempel di PC remote: ', "The file can't be pasted on the remote PC: "],
      ]) {
        await page.evaluate(() => { S.pasteWait = { id: 'uji', timer: 0 }; });
        await said(m.t, ch, m, isi(id, en2) + t);
      }
      // statistik: nama encoder, dan kolom yang tetap rata 10 huruf
      await page.evaluate(() => {
        window.__pcs[0].getStats = async () => new Map([['v', { type: 'inbound-rtp', kind: 'video', bytesReceived: 1e6, framesPerSecond: 60, frameWidth: 1920, frameHeight: 1080, packetsLost: 1, framesDropped: 2 }]]);
        document.querySelector('#stats').hidden = false;
      });
      const line = (name, v) => name.padEnd(10) + v;
      const want = [line('encoder', isi('bawaan Windows', 'Windows built-in')), isi(line('hilang', '1 paket  drop 2 frame'), line('lost', '1 packet  frames dropped 2')), line(isi('jaringan', 'network'), isi('lancar', 'good'))];
      const stats = async () => (await page.textContent('#stats')).split('\n');
      await waitFor(page, async () => { const s = await stats(); return want.every((x) => s.includes(x)); }, 5000);
      const got = await stats();
      expect(want.every((x) => got.includes(x)), 'statistik: ' + JSON.stringify(got));
      // Transfer file: galat permintaan, nama tempat awal, dan folder biasa yang namanya sama
      await page.evaluate(() => __fakeRemote({ 'D:\\': null, 'D:\\Documents': null, 'D:\\Dokumen\\a.txt': 'a', 'D:\\Kerja sama\\b.txt': 'b' }));
      await page.evaluate(() => document.getElementById('bFile').click());
      const rows = (side) => page.$$eval(`#fm${side} .fm-row .fm-n`, (e) => e.map((x) => x.textContent).join());
      const root = isi('Dokumen', 'Documents');
      await waitFor(page, async () => (await rows('R')).includes(root) && (await rows('L')).includes(root));
      expect((await rows('R')) === root + ',D:' && (await rows('L')).startsWith(root), 'tempat awal: ' + await rows('L') + ' | ' + await rows('R'));
      await fmIdle(page);
      await page.evaluate(() => fmGo(FM.R, 'D:\\'));
      expect((await rows('R')) === 'Documents,Dokumen,Kerja sama', 'folder biasa ikut diterjemahkan: ' + await rows('R'));
      // folder pengguna Windows memakai namanya sendiri, juga bila namanya sama dengan sebuah tempat awal
      expect((await page.evaluate(() => { fmRender({ ...FM.R, path: '', roots: [{ name: 'Dokumen', path: 'C:\\Users\\Dokumen', kind: 'place' }, { name: 'Dokumen', path: 'E:\\Berkas\\', kind: 'place' }] }); return [...document.querySelectorAll('#fmR .fm-row .fm-n')].map((e) => e.textContent).join(); })) === 'Dokumen,' + root, 'folder pengguna berganti nama: ' + await rows('R'));
      const err = await page.evaluate(async (e) => { const p = fmReq({ t: 'ls', path: 'x' }); const id = [...FM.reqs.keys()].pop(); window.__pcs[0].dcs.file.push({ t: 'ls', id, err: e, last: true }); return p.catch((x) => x.message); }, from);
      expect(err === t, 'galat panel PC remote: ' + err);
      expect((await page.evaluate((e) => fsJSON({ ok: true, json: async () => ({ err: e }) }).catch((x) => x.message), from)) === t, 'galat API file lokal');
      expect((await page.evaluate(() => fmtSize(1536))) === isi('1,5 KB', '1.5 KB'), 'ukuran: ' + await page.evaluate(() => fmtSize(1536)));
      const date = await page.evaluate(() => fmtDate(new Date(2026, 4, 3, 15, 7).getTime()));
      expect(isi(/^03 Mei 2026,? (pukul )?15\.07$/, /^03 May 2026,? (at )?15:07$/).test(date), 'tanggal: ' + date);
    }
  },

  // Tanpa API file lokal (browser, atau token tidak ada): panel kiri hanya untuk memilih file; file yang diseret ke
  // panel kanan masuk ke folder PC remote yang sedang terbuka.
  async 'transfer: tanpa API lokal, file diseret ke panel PC remote'(ctx) {
    const st = baseState();
    const { page } = await openSession(ctx, st);
    await waitFor(page, () => sessionUp(page));
    await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), Object.assign(hostInfo('ok'), { caps: ['secure', 'fetch', 'fs'] }));
    await page.evaluate(() => { __fakeRemote({ 'D:\\Kerja\\lama.txt': 'x' }); localStorage.setItem('bd.fm.R.444555666', 'D:\\Kerja'); });
    await page.evaluate(() => document.getElementById('bFile').click());
    await waitFor(page, async () => (await page.textContent('#fmL .fm-list')).includes('Browser tidak bisa membuka folder'), 5000);
    expect((await page.textContent('#fmL .fm-list')).includes('Browser tidak bisa membuka folder') && await visible(page, '#fmL .fm-empty button'),
      'panel kiri tanpa API lokal: ' + await page.textContent('#fmL .fm-list'));
    expect(await page.$eval('#fmSend', (b) => b.disabled), 'Kirim harus mati tanpa API lokal');
    await waitFor(page, async () => (await page.$$eval('#fmR .fm-row .fm-n', (e) => e.map((x) => x.textContent))).includes('lama.txt'));
    await page.evaluate(() => {
      const dt = new DataTransfer();
      dt.items.add(new File(['halo dari PC ini'], 'catatan baru.txt', { type: 'text/plain' }));
      document.getElementById('fmR').dispatchEvent(new DragEvent('drop', { dataTransfer: dt, bubbles: true, cancelable: true }));
    });
    await waitFor(page, () => page.evaluate(() => window.__rfs.files.get('D:\\Kerja\\catatan baru.txt') === 'halo dari PC ini'), 8000);
    expect(await page.evaluate(() => window.__rfs.files.get('D:\\Kerja\\catatan baru.txt')) === 'halo dari PC ini', 'file yang diseret ke panel kanan tidak sampai di folder itu');
    expect(!(await page.evaluate(() => window.__pcs[0].dcs.file.log.some((m) => m.t === 'begin' && m.to !== 'dir'))), 'file harus ke folder yang dibuka di panel kanan');
  },

  // PC itu dilayani host SYSTEM (FarGrip-nya belum dibuka penggunanya) dan menolak file. Kalimatnya dari PC itu, tampil di
  // setiap jalan mengirim, dan tidak menyebut versi lama; antrean berhenti dan kiriman berikutnya bisa dicoba lagi. Host SYSTEM
  // versi lama masih menerima file, jadi pengontrol tidak boleh menolak sendiri.
  async 'transfer: host SYSTEM menolak file dengan pesan yang jelas'(ctx) {
    const st = baseState();
    fakeLocalFS(st, { 'C:\\Users\\a\\Dokumen\\catatan.txt': 'c'.repeat(100), 'C:\\Users\\a\\Dokumen\\Foto\\a.jpg': 'a' });
    const { page } = await openSession(ctx, st);
    await waitFor(page, () => sessionUp(page));
    await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), Object.assign(hostInfo('ok'), { caps: ['secure'], system: true }));
    await page.evaluate((text) => { __refuseFiles(text); localStorage.setItem('bd.fm.L', 'C:\\Users\\a\\Dokumen'); }, RECV_SYSTEM);
    const toast = () => page.textContent('#toast');
    const begins = () => page.evaluate(() => window.__pcs[0].dcs.file.log.filter((m) => m.t === 'begin'));
    // satu jalan mengirim: ditolak dengan kalimat PC itu, terlihat paling atas, dan tidak ada yang menggantung
    const refused = async (what, name, send) => {
      const n = (await begins()).length;
      await page.evaluate(() => { document.getElementById('toast').hidden = true; });
      await send();
      await waitFor(page, async () => (await visible(page, '#toast')) && (await toast()).includes(RECV_SYSTEM));
      expect((await toast()).startsWith(`Gagal kirim ${name}: ${RECV_SYSTEM}`), what + ': ' + await toast());
      expect(await page.evaluate(() => { const r = document.getElementById('toast').getBoundingClientRect(); return !!document.elementFromPoint(r.x + r.width / 2, r.y + r.height / 2).closest('#toast'); }), what + ': pesannya tertutup');
      expect(await page.evaluate(() => !fileQ.busy && !fileQ.queue.length && !FM.busy && !S.fileWait), what + ': antrean menggantung');
      expect((await begins()).length === n + 1, what + ': ' + ((await begins()).length - n) + ' kiriman, harusnya berhenti sesudah yang pertama');
    };
    const drop = (sel, names) => page.evaluate(([sel, names]) => {
      const dt = new DataTransfer(); for (const n of names) dt.items.add(new File(['isi'], n, { type: 'text/plain' }));
      const e = document.querySelector(sel), r = e.getBoundingClientRect();
      e.dispatchEvent(new DragEvent('drop', { dataTransfer: dt, clientX: r.x + r.width / 2, clientY: r.y + r.height / 2, bubbles: true, cancelable: true }));
    }, [sel, names]);
    // jendela Transfer file
    await page.evaluate(() => document.getElementById('bFile').click());
    await waitFor(page, async () => (await page.$$eval('#fmL .fm-row .fm-n', (e) => e.map((x) => x.textContent))).includes('catatan.txt'));
    const right = await page.textContent('#fmR .fm-list');
    expect(right.includes('belum dibuka oleh pengguna Windows-nya') && !/versi lama|Downloads/.test(right), 'panel kanan: ' + right);
    await page.click('#fmL .fm-row[data-i="1"]'); // catatan.txt
    await refused('tombol Kirim', 'catatan.txt', () => page.click('#fmSend'));
    await refused('seret ke panel kanan', 'a.txt', () => drop('#fmR', ['a.txt', 'b.txt', 'c.txt']));
    expect((await toast()).endsWith('(2 file lain dibatalkan)'), 'sisa antrean: ' + await toast());
    const n = (await begins()).length;
    await page.click('#fmL .fm-row[data-i="0"]'); // folder Foto
    await page.click('#fmSend');
    expect((await toast()).includes('folder belum bisa dikirim') && !(await toast()).includes('versi lama') && (await begins()).length === n, 'kirim folder: ' + await toast());
    await page.keyboard.press('Escape');
    // seret ke gambar, dan pilihan file
    await refused('seret ke gambar', 'd.txt', () => drop('#stage', ['d.txt', 'e.txt']));
    await refused('pilih file', 'f.txt', () => page.setInputFiles('#fileInput', { name: 'f.txt', mimeType: 'text/plain', buffer: Buffer.from('isi') }));
    // tempel: Ctrl+V biasa di sana, dengan sebab yang benar (tombol dan isi clipboard dalam satu langkah: halaman hanya
    // menunggu isi clipboard 150 ms)
    await page.evaluate(async () => { window.__png = await __makePNG(8, 8, 1); });
    for (const what of ['file', 'gambar']) {
      const n = (await begins()).length;
      await page.evaluate((what) => {
        window.__pcs[0].dcs.input.sent.length = 0;
        __key('keydown', 'ControlLeft'); __key('keydown', 'KeyV');
        if (what === 'file') __pasteFiles([['a.pdf', 'application/pdf', 10]]); else __paste(window.__png);
      }, what);
      // isi clipboard ditunggu dulu, baru Ctrl+V-nya dilepas dan sebabnya disebut (clip.js)
      const plain = () => page.evaluate(() => window.__pcs[0].dcs.input.sent.some((m) => m[1] === 'KeyV' && m[2] === 1) && !S.pasteWait);
      await waitFor(page, async () => (await toast()).includes(what + ' belum bisa ditempel') && await plain());
      expect((await toast()).includes(what + ' belum bisa ditempel') && !/versi lama|update/.test(await toast()), 'tempel ' + what + ': ' + await toast());
      expect((await begins()).length === n && await plain(), 'tempel ' + what + ': harus Ctrl+V biasa');
      await page.evaluate(() => { __key('keyup', 'KeyV'); __key('keyup', 'ControlLeft'); });
    }
    // host SYSTEM versi lama: file-nya diterima seperti dulu
    await page.evaluate(() => { __fakeFileHost(); window.__dir = 'C:\\Users\\Public\\Downloads\\FarGrip'; });
    await drop('#stage', ['g.txt']);
    await waitFor(page, async () => (await toast()).includes('Tersimpan di remote'));
    expect((await toast()).includes('Public\\Downloads\\FarGrip\\g.txt'), 'host SYSTEM versi lama: ' + await toast());
  },

  // Sama dari HP (browser, tanpa folder PC ini): Kirim dari HP.
  async 'transfer: host SYSTEM menolak file dari HP'(ctx) {
    const { page } = await openSession(phone(ctx), baseState());
    await page.evaluate(() => { connect('444555666', '', 'wss://hub.contoh.id'); });
    await waitFor(page, () => page.evaluate(() => S.connected), 8000);
    await page.evaluate((m) => window.__pcs[window.__pcs.length - 1].dcs.ctrl.push(m), Object.assign(hostInfo('ok'), { caps: ['secure'], system: true }));
    await page.evaluate((text) => __refuseFiles(text), RECV_SYSTEM);
    await page.click('#ccBtn'); await page.click('#bFile');
    await waitFor(page, async () => (await page.textContent('#fmR .fm-list')).includes('belum dibuka'));
    expect(!(await page.textContent('#fmR .fm-list')).includes('versi lama'), 'panel di HP: ' + await page.textContent('#fmR .fm-list'));
    const [fc] = await Promise.all([page.waitForEvent('filechooser'), page.click('#fmSend')]);
    await fc.setFiles({ name: 'foto.jpg', mimeType: 'image/jpeg', buffer: Buffer.from('dari HP') });
    await waitFor(page, async () => (await page.textContent('#toast')).includes(RECV_SYSTEM));
    expect((await page.textContent('#toast')) === `Gagal kirim foto.jpg: ${RECV_SYSTEM}` && await visible(page, '#toast'), 'pesan di HP: ' + await page.textContent('#toast'));
    expect(await page.evaluate(() => !fileQ.busy && !FM.busy), 'antrean di HP menggantung');
  },

  // Lencana mode privasi tidak menimpa tombol di bar, juga dengan label jalur terpanjang dan di jendela kecil
  async 'sesi: lencana mode privasi muat di bar'(ctx) {
    const { page } = await openSession(ctx, baseState());
    await waitFor(page, () => sessionUp(page));
    await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), hostInfo('ok'));
    await page.evaluate(() => { document.querySelector('#privGrid [data-id="black"]').click(); window.__pcs[0].dcs.ctrl.push({ t: 'privacy', ok: true, on: true, clicks: true, guard: true }); });
    for (const [label, app] of [['LAN · 3 ms', false], ['Relay · 1200 ms', false], ['Relay · 1200 ms', true]]) {
      for (const w of app ? [640, 700, 760, 820, 860, 861, 940, 1100] : [320, 360, 375, 390, 414, 480, 481, 600, 700]) {
        await page.setViewportSize({ width: w, height: 844 });
        const bad = await page.evaluate(([l, a]) => { document.querySelector('#badge').textContent = l; document.body.classList.toggle('app', a); }, [label, app]).then(() => barClash(page));
        expect(await visible(page, '#privBadge') && !bad.length, 'bar sesi lebar ' + w + ' (' + label + (app ? ', aplikasi' : '') + '): ' + bad.join(', '));
      }
    }
  },

  // HP: tombol Transfer file di panel tombol pojok, satu panel; sentuh folder = buka, sentuh file = pilih; ambil / kirim dari HP.
  // "Ambil file dari PC remote" (dialog di layar PC remote) hanya untuk PC.
  async 'transfer: di HP satu panel dengan sentuhan'(ctx) {
    const st = baseState();
    const { page } = await openSession(phone(ctx), st);
    await page.evaluate(() => { connect('444555666', '', 'wss://hub.contoh.id'); });
    await waitFor(page, () => page.evaluate(() => S.connected), 8000);
    await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), hostInfo('ok'));
    expect(await page.$eval('#bFetch', (b) => b.hidden), 'Ambil file dari PC remote harus tidak ada di HP');
    await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), Object.assign(hostInfo('ok'), { caps: ['privacy', 'secure', 'fetch', 'fs'] }));
    await page.evaluate(() => {
      __fakeRemote({ 'D:\\Kerja\\Arsip\\satu.txt': 'isi satu', 'D:\\Kerja\\Arsip\\dua.txt': 'isi dua' });
      localStorage.setItem('bd.fm.R.444555666', 'D:\\Kerja');
    });
    await page.click('#ccBtn');
    expect(await visible(page, '#bFile'), 'tombol Transfer file tidak ada di panel HP');
    await page.click('#bFile');
    expect(!(await visible(page, '#ccMenu')), 'panel tombol pojok masih terbuka di atas Transfer file');
    const names = () => page.$$eval('#fmR .fm-row .fm-n', (e) => e.map((x) => x.textContent));
    await waitFor(page, async () => (await names()).includes('Arsip'));
    expect(!(await visible(page, '#fmL')), 'panel PC ini harus tersembunyi di HP');
    await page.click('#fmR .fm-row');
    await waitFor(page, async () => (await names()).includes('satu.txt'));
    await page.click('#fmR .fm-row:nth-child(1)');
    await page.click('#fmR .fm-row:nth-child(2)');
    expect(await page.$$eval('#fmR .fm-row.sel', (e) => e.length) === 2, 'sentuhan harus bisa memilih beberapa file');
    if (process.env.BD_SHOT_HP) await page.screenshot({ path: process.env.BD_SHOT_HP + '-fm.png' });
    const dls = [];
    page.on('download', (d) => dls.push(d.suggestedFilename()));
    await page.click('#fmGet');
    await waitFor(page, async () => dls.length === 2, 8000);
    expect(dls.sort().join() === 'dua.txt,satu.txt', 'unduhan ke HP: ' + dls.join());
    await fmIdle(page);
    const [fc] = await Promise.all([page.waitForEvent('filechooser'), page.click('#fmSend')]);
    await fc.setFiles({ name: 'foto.txt', mimeType: 'text/plain', buffer: Buffer.from('dari HP') });
    const sampai = () => page.evaluate(() => window.__rfs.files.get('D:\\Kerja\\Arsip\\foto.txt') === 'dari HP');
    await waitFor(page, sampai, 8000);
    expect(await sampai(), 'file dari HP tidak sampai di folder yang terbuka');
    // yang tampil masih daftar drive: Kirim tetap bisa dan masuk ke Unduhan PC itu, Ambil menyebut alasannya
    await fmIdle(page);
    await page.evaluate(() => { window.__rfs.mkdirAll('C:\\Users\\r\\Downloads'); return fmGo(FM.R, ''); });
    expect(await page.textContent('#fmR .fm-info') === 'Yang dikirim masuk ke Unduhan', 'tujuan di HP: ' + await page.textContent('#fmR .fm-info'));
    expect(await fmDim(page, '#fmGet') && await fmPress(page, '#fmGet') === 'Buka dulu foldernya di PC remote, lalu pilih yang mau diambil', 'alasan di HP: ' + await page.textContent('#toast'));
    const [fc2] = await Promise.all([page.waitForEvent('filechooser'), page.click('#fmSend')]);
    await fc2.setFiles({ name: 'dua.txt', mimeType: 'text/plain', buffer: Buffer.from('lagi') });
    const masuk = () => page.evaluate(() => window.__rfs.files.get('C:\\Users\\r\\Downloads\\dua.txt') === 'lagi' && FM.R.path === 'C:\\Users\\r\\Downloads');
    await waitFor(page, masuk, 8000);
    expect(await masuk(), 'file dari HP tidak masuk ke Unduhan PC itu');
  },

  // Browser di komputer: Transfer file satu panel (tanpa sisi "PC ini" yang kosong), dan Ctrl+T dkk. lewat layar penuh
  // atau Tombol pintas, karena browser tidak meneruskannya ke halaman biasa.
  async 'browser: transfer satu panel dan tombol yang ditahan browser'(ctx) {
    const st = baseState();
    const pc = {
      open: (s, before, q) => ctx.open(s, async (pg) => {
        await before(pg);
        await pg.addInitScript(() => {
          Object.defineProperty(window, 'chrome', { value: {} }); // browser biasa, bukan aplikasi
          window.__lock = 0;
          Object.defineProperty(navigator, 'keyboard', { value: { lock: async () => { window.__lock += document.fullscreenElement ? 1 : 100; } } });
        });
      }, q),
    };
    const { page } = await openSession(pc, st);
    await page.evaluate(() => { connect('444555666', '', 'wss://hub.contoh.id'); });
    await waitFor(page, () => page.evaluate(() => S.connected), 8000);
    await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), Object.assign(hostInfo('ok'), { caps: ['secure', 'fetch', 'fs'] }));
    // langsung layar penuh dan seluruh keyboard diminta (lock tanpa daftar tombol)
    await waitFor(page, () => page.evaluate(() => window.__lock === 1));
    expect(await page.evaluate(() => window.__lock) === 1, 'seluruh tombol tidak diminta saat layar penuh');
    // keluar dari layar penuh: tidak dipaksa lagi, tombolnya ditawarkan
    await page.evaluate(() => document.exitFullscreen());
    await waitFor(page, () => page.evaluate(() => localStorage.getItem('bd.webfull') === '0'));
    await page.evaluate(() => webKeys());
    expect(await page.evaluate(() => !document.fullscreenElement) && /Win\+Shift\+S/.test(await page.textContent('#toast')), 'layar penuh dipaksa lagi atau tidak ditawarkan');
    await page.click('#toast button');
    await waitFor(page, () => page.evaluate(() => window.__lock === 2 && !localStorage.getItem('bd.webfull')));
    expect(await page.evaluate(() => window.__lock) === 2, 'tombol Layar penuh di pesan tidak jalan');
    // tombol masuk ke PC remote apa adanya
    const keys = async (f) => {
      await page.evaluate(() => { window.__k = []; if (!window.__sendIn) { window.__sendIn = sendIn; sendIn = (t, c, d) => { if (t === 'k') window.__k.push((d ? '+' : '-') + c); return window.__sendIn(t, c, d); }; } });
      await f();
      return page.evaluate(() => window.__k.join(' '));
    };
    let k = await keys(() => page.keyboard.press('Meta+Shift+KeyS'));
    expect(k === '+MetaLeft +ShiftLeft +KeyS -KeyS -ShiftLeft -MetaLeft', 'Win+Shift+S: ' + k);
    k = await keys(() => page.evaluate(() => document.getElementById('stage').dispatchEvent(new KeyboardEvent('keyup', { code: 'PrintScreen', key: 'PrintScreen', bubbles: true }))));
    expect(k === '+PrintScreen -PrintScreen', 'Print Screen: ' + k);
    // Kombinasi lain: modifier dari bilah + tombol keyboard, untuk jendela biasa
    await page.evaluate(() => document.getElementById('bCombo').click());
    k = await keys(async () => { await page.click('#modBar [data-mod="MetaLeft"]'); await page.click('#modBar [data-mod="ShiftLeft"]'); await page.keyboard.press('KeyS'); await page.keyboard.press('KeyA'); });
    expect(k === '+MetaLeft +ShiftLeft +KeyS -KeyS -MetaLeft -ShiftLeft +KeyA -KeyA', 'Kombinasi lain: ' + k);
    if (process.env.BD_SHOT_DIR) await page.screenshot({ path: path.join(process.env.BD_SHOT_DIR, 'browser-bilah.png') });
    await page.click('#modBar [data-key="Hide"]');
    await page.evaluate(() => toast('uji pesan'));
    expect(await page.evaluate(() => document.fullscreenElement.contains(document.getElementById('toast'))), 'pesan tidak terlihat saat layar penuh');
    const kirim = await page.evaluate(() => {
      const b = document.querySelector('[data-combo="ControlLeft,KeyT"]'); b.click();
      return [b.hidden, JSON.stringify(window.__pcs[0].dcs.ctrl.sent.filter((m) => m.t === 'combo').pop())];
    });
    expect(!kirim[0] && kirim[1] === '{"t":"combo","keys":["ControlLeft","KeyT"]}', 'Ctrl+T dari Tombol pintas: ' + kirim.join(' '));
    await page.evaluate(() => { __fakeRemote({ 'D:\\Kerja\\lama.txt': 'isi lama' }); localStorage.setItem('bd.fm.R.444555666', 'D:\\Kerja'); fmOpen(); });
    await waitFor(page, async () => (await page.$$eval('#fmR .fm-row .fm-n', (e) => e.map((x) => x.textContent))).includes('lama.txt'));
    expect(!(await visible(page, '#fmL')) && await visible(page, '#fmR'), 'panel PC ini yang kosong masih tampil di browser');
    if (process.env.BD_SHOT_DIR) await page.screenshot({ path: path.join(process.env.BD_SHOT_DIR, 'browser-transfer.png') });
    const [dl] = await Promise.all([page.waitForEvent('download'), page.dblclick('#fmR .fm-row')]);
    expect(dl.suggestedFilename() === 'lama.txt' && require('fs').readFileSync(await dl.path(), 'utf8') === 'isi lama', 'unduhan browser salah');
    await waitFor(page, () => page.evaluate(() => !FM.busy));
    const [fc] = await Promise.all([page.waitForEvent('filechooser'), page.click('#fmSend')]);
    await fc.setFiles({ name: 'baru.txt', mimeType: 'text/plain', buffer: Buffer.from('dari browser') });
    const sampai = () => page.evaluate(() => window.__rfs.files.get('D:\\Kerja\\baru.txt') === 'dari browser');
    await waitFor(page, sampai, 8000);
    expect(await sampai(), 'file dari browser tidak sampai di folder yang terbuka');
  },

  // Relay bawaan hub: kunci relay khusus sesi ini datang bersama offer dan dipakai sambungan; isian lain disaring.
  async 'relay: kunci relay dari hub dipakai sambungan'(ctx) {
    const st = baseState();
    const relay = { urls: ['turn:203.0.113.5:3478?transport=udp', 'turn:203.0.113.5:3478?transport=tcp'], username: '1767225600:c-uji', credential: 'kunci' };
    const { page } = await openSession(ctx, st, { host: { offer: { ice: [{ urls: ['http://jahat.contoh/'] }, relay] } } });
    await waitFor(page, () => sessionUp(page));
    const servers = await page.evaluate(() => window.__pcs[0].config.iceServers);
    expect(servers.some((s) => JSON.stringify(s) === JSON.stringify(relay)), 'relay dari hub tidak dipakai: ' + JSON.stringify(servers));
    expect(!JSON.stringify(servers).includes('jahat'), 'isian ICE yang bukan relay ikut dipakai: ' + JSON.stringify(servers));
  },

  // Paket LAN: bitrate Otomatis (LAN mulai 30 Mbps) atau pilihan 10–500 Mbps; label jalur mengikuti PC itu, yang
  // juga menentukan buffer dan bitrate (alamat .local pengontrol bisa membuat statistik sini salah tebak).
  async 'kualitas: Otomatis dan 10–500 Mbps, jalur LAN menurut PC itu'(ctx) {
    const st = baseState();
    const { page } = await openSession(ctx, st);
    await waitFor(page, () => sessionUp(page));
    const info = hostInfo('ok');
    info.settings = { ...info.settings, bitrate: 0 };
    await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), info);
    const chips = await page.$$eval('#qcBitrate .qchip', (bs) => bs.map((b) => [b.textContent, b.classList.contains('on')]));
    expect(await page.$eval('#qcModeBox', (b) => b.hidden), 'mode tampil untuk PC versi lama');
    const names = ['Otomatis', '10 Mbps', '15 Mbps', '20 Mbps', '30 Mbps', '50 Mbps', '80 Mbps', '100 Mbps'];
    expect(JSON.stringify(chips.map((c) => c[0])) === JSON.stringify(names), 'pilihan bitrate: ' + JSON.stringify(chips));
    expect(chips[0][1] && chips.filter((c) => c[1]).length === 1, 'Otomatis tidak terpilih: ' + JSON.stringify(chips));
    await page.$$eval('#qcBitrate .qchip', (bs) => bs.find((b) => b.textContent === '100 Mbps').click());
    const sent = await page.evaluate(() => window.__pcs[0].dcs.ctrl.sent);
    expect(sent.some((m) => m.t === 'settings' && m.settings.bitrate === 100000), 'pilihan 100 Mbps tidak dikirim: ' + JSON.stringify(sent));
    // statistik sini melihat pasangan host/prflx, PC itu menyatakan jalurnya LAN dengan batas Otomatis 30 Mbps
    await page.evaluate(() => {
      const pc = window.__pcs[0];
      pc.getStats = async () => new Map([
        ['v', { type: 'inbound-rtp', kind: 'video', bytesReceived: 5e6, framesPerSecond: 60, frameWidth: 1920, frameHeight: 1080 }],
        ['p', { type: 'candidate-pair', nominated: true, state: 'succeeded', currentRoundTripTime: 0.001, localCandidateId: 'l', remoteCandidateId: 'r' }],
        ['l', { type: 'local-candidate', candidateType: 'host' }],
        ['r', { type: 'remote-candidate', candidateType: 'prflx' }],
      ]);
      pc.dcs.ctrl.push({ t: 'net', kbps: 30000, max: 30000, lan: true });
      document.querySelector('#stats').hidden = false;
    });
    await waitFor(page, async () => /^LAN /.test(await page.textContent('#badge')));
    const badge = await page.textContent('#badge');
    expect(/^LAN /.test(badge), 'label jalur tidak mengikuti PC itu: ' + badge);
    const stats = await page.textContent('#stats');
    expect(/jaringan\s+lancar \(batas 30 Mbps, otomatis\)/.test(stats), 'batas otomatis tidak tampil: ' + stats);
    expect(!/padat/.test(await page.textContent('#toast')), 'jaringan lancar dikabarkan padat');
  },

  // HP mengabarkan dirinya ke PC itu sekali per sambungan, supaya bitrate Otomatis menghemat kuotanya; komputer tidak.
  async 'kualitas: HP dikabarkan ke PC itu, sekali per sambungan'(ctx) {
    for (const hp of [true, false]) {
      const { page } = await openSession(hp ? phone(ctx) : ctx, baseState());
      if (hp) await page.evaluate(() => { connect('444555666', '', 'wss://hub.contoh.id'); });
      await waitFor(page, () => page.evaluate(() => S.connected), 8000);
      const sent = (t) => page.evaluate((x) => window.__pcs[0].dcs.ctrl.sent.filter((m) => m.t === x), t);
      for (let i = 0; i < 2; i++) await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), hostInfo('ok')); // info datang lagi tiap setelannya diubah
      await waitFor(page, async () => (await sent('clipsync')).length === 1);
      expect(JSON.stringify(await sent('phone')) === (hp ? '[{"t":"phone"}]' : '[]'), (hp ? 'HP: ' : 'komputer: ') + JSON.stringify(await sent('phone')));
    }
  },

  // Di atas 100 Mbps hanya untuk PC yang menyatakan sanggup; bitrate lama di bawah 10 Mbps tetap terlihat sebagai pilihannya
  // sendiri. Encoder yang memakai lebih sedikit dari batasnya disebut sebabnya.
  async 'kualitas: bitrate sampai 500 Mbps, dan encoder yang tidak menerimanya'(ctx) {
    const { page } = await openSession(ctx, baseState());
    await waitFor(page, () => sessionUp(page));
    const push = (m) => page.evaluate((x) => window.__pcs[0].dcs.ctrl.push(x), m);
    const chips = () => page.$$eval('#qcBitrate .qchip', (bs) => bs.map((b) => b.textContent.replace(' Mbps', '') + (b.classList.contains('on') ? '*' : '')).join());
    const info = (bitrate, more) => { const m = hostInfo('ok'); m.settings = { ...m.settings, bitrate, mode: '' }; m.caps = [...m.caps, ...more]; return m; };
    await push(info(8000, []));
    expect((await chips()) === 'Otomatis,10,15,20,30,50,80,100,8*', 'PC versi lama di 8 Mbps: ' + await chips());
    await push(info(0, ['laju500']));
    expect((await chips()).startsWith('Otomatis*,10,15,20,30,50,80,100,150,200,300,500'), 'PC versi ini: ' + await chips());
    await page.$$eval('#qcBitrate .qchip', (bs) => bs.find((b) => b.textContent === '500 Mbps').click());
    const sent = await page.evaluate(() => window.__pcs[0].dcs.ctrl.sent);
    expect(sent.some((m) => m.t === 'settings' && m.settings.bitrate === 500000), 'pilihan 500 Mbps tidak dikirim');
    if (process.env.BD_SHOT_DIR) {
      await page.click('#ccBtn'); await page.hover('#qcBitrate', { force: true }).catch(() => {});
      await page.$eval('#qcBitrate', (e) => e.closest('.cm-item').classList.add('open'));
      await page.screenshot({ path: path.join(process.env.BD_SHOT_DIR, 'bitrate-500.png') });
    }
    await push(info(500000, ['laju500']));
    await push({ t: 'net', kbps: 500000, max: 500000, lan: true, near: true, path: 'lan', smooth: false });
    await page.evaluate(() => {
      window.__pcs[0].getStats = async () => new Map([['v', { type: 'inbound-rtp', kind: 'video', bytesReceived: 1e6, framesPerSecond: 60, frameWidth: 1920, frameHeight: 1080 }]]);
      document.querySelector('#stats').hidden = false;
    });
    const stats = () => page.textContent('#stats');
    await waitFor(page, async () => /batas 500 Mbps\)/.test(await stats()), 5000);
    expect(/batas 500 Mbps\)/.test(await stats()) && !/Encoder di PC itu/.test(await stats()), 'bitrate penuh: ' + await stats());
    await push({ t: 'src', fps: 60, want: 60, loss: 0, enc: 300000, encwhy: 'frame' });
    await waitFor(page, async () => /memakai 300 Mbps \(batas di FPS ini\)/.test(await stats()), 5000);
    expect(/memakai 300 Mbps \(batas di FPS ini\)/.test(await stats()), 'batas menurut FPS: ' + await stats());
    expect(!/Encoder di PC itu/.test(await page.textContent('#toast')), 'batas menurut FPS dikabarkan sebagai penolakan');
    for (let i = 0; i < 2; i++) await push({ t: 'src', fps: 60, want: 60, loss: 0, enc: 200000, encwhy: 'gpu' });
    expect(/tidak menerima bitrate setinggi itu.*200 Mbps/.test(await page.textContent('#toast')), 'penolakan encoder tidak dikabarkan: ' + await page.textContent('#toast'));
    await push({ t: 'src', fps: 60, want: 60, loss: 0, enc: 100000, encwhy: 'constructor' }); // sebab dari versi yang lebih baru
    await waitFor(page, async () => !/Encoder di PC itu/.test(await stats()), 5000);
    expect(!/Encoder di PC itu/.test(await stats()), 'sebab yang tidak dikenal ikut tampil: ' + await stats());
  },

  // Perangkat pengontrol yang tidak sanggup mendekode semua gambar: penggunanya diberi tahu sekali, dan PC itu dikabari.
  async 'kualitas: perangkat yang tidak sanggup menampilkan semua gambar'(ctx) {
    const { page } = await openSession(ctx, baseState());
    await waitFor(page, () => sessionUp(page));
    await page.evaluate((m) => {
      const pc = window.__pcs[0], s = { type: 'inbound-rtp', kind: 'video', bytesReceived: 0, framesReceived: 0, framesDecoded: 0, framesDropped: 0, totalDecodeTime: 0, framesPerSecond: 60, packetsReceived: 0, packetsLost: 0, nackCount: 0 };
      window.__shown = 60; // yang tampil dari 60 yang datang per detik
      pc.getStats = async () => { s.bytesReceived += 1e6; s.framesReceived += 60; s.framesDecoded += window.__shown; s.framesDropped += 60 - window.__shown; s.packetsReceived += 1000; s.packetsLost += window.__lost || 0; s.nackCount += window.__nack || 0; return new Map([['v', { ...s }]]); };
      pc.dcs.ctrl.push(m);
    }, hostInfo('ok'));
    const slow = () => page.evaluate(() => window.__pcs[0].dcs.ctrl.sent.filter((m) => m.t === 'slow').length);
    const said = async () => /tidak sanggup menampilkan semua gambar/.test(await page.textContent('#toast'));
    await page.waitForTimeout(7000);
    expect((await slow()) === 0 && !(await said()), 'gambar yang lancar dikabarkan tidak sanggup');
    await page.evaluate(() => { window.__shown = 40; });
    await waitFor(page, async () => (await slow()) > 0, 9000);
    expect((await slow()) === 1 && await said(), 'tidak dikabarkan: ' + await slow() + ' ' + await page.textContent('#toast'));
    await page.evaluate(() => { document.querySelector('#toast').textContent = ''; });
    await waitFor(page, async () => (await slow()) > 1, 9000);
    expect((await slow()) === 2 && !(await said()), 'diberi tahu dua kali, atau PC itu tidak dikabari lagi: ' + await slow());
    // jaringan yang kehilangan paket juga membuat gambar tidak tampil: itu bukan salah perangkatnya
    for (const [what, more] of [['paket hilang', { lost: 20 }], ['paket diminta ulang', { nack: 20 }], ['kehilangan menurut PC itu', { src: 30 }]]) {
      await page.evaluate((x) => { window.__lost = x.lost || 0; window.__nack = x.nack || 0; window.__pcs[0].dcs.ctrl.push({ t: 'src', fps: 60, want: 60, loss: x.src || 0 }); }, more);
      await page.waitForTimeout(1500); // detik yang sedang dihitung
      const was = await slow();
      await page.waitForTimeout(7000);
      expect((await slow()) === was, what + ' dianggap perangkat yang tidak sanggup');
    }
  },

  // Isian ujian jalur datang lewat aliran kiriman ulang, dan paket cadangan lewat alirannya sendiri. Chrome menghitung keduanya sebagai
  // yang diterima: baris bitrate hanya gambarnya
  async 'kualitas: bitrate di statistik tanpa isian ujian jalur dan paket cadangan'(ctx) {
    const { page } = await openSession(ctx, baseState());
    await waitFor(page, () => sessionUp(page));
    await page.evaluate((m) => {
      const pc = window.__pcs[0], from = performance.now();
      const at = (kbps) => (performance.now() - from) * kbps / 8; // byte sejak mulai
      pc.getStats = async () => new Map([['v', { type: 'inbound-rtp', kind: 'video', bytesReceived: at(13000), retransmittedBytesReceived: at(8000), fecBytesReceived: at(1000), framesPerSecond: 60, frameWidth: 1920, frameHeight: 1080 }]]);
      pc.dcs.ctrl.push(m);
      document.querySelector('#stats').hidden = false;
    }, hostInfo('ok'));
    const mbps = async () => +(/bitrate\s+([\d.]+) Mbps/.exec(await page.textContent('#stats')) || [])[1];
    await page.waitForTimeout(3500);
    expect(Math.abs((await mbps()) - 4) < 0.4, '13 Mbps yang 8 di antaranya isian dan 1 cadangan ditulis ' + await mbps());
  },

  // Mode Mulus / Tajam hanya untuk PC yang mengenalnya; statistik tidak menyebut jaringan lancar saat
  // paket suara banyak yang hilang, dan bitrate Mulus yang mulai rendah tidak dikabarkan sebagai jaringan padat.
  async 'kualitas: mode Mulus dan kabar paket hilang'(ctx) {
    const st = baseState();
    const { page } = await openSession(ctx, st);
    await waitFor(page, () => sessionUp(page));
    const info = hostInfo('ok');
    info.settings = { ...info.settings, bitrate: 0, mode: '' };
    await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), info);
    const chips = (id) => page.$$eval(id + ' .qchip', (bs) => bs.map((b) => b.textContent + (b.classList.contains('on') ? '*' : '')).join());
    expect((await chips('#qcMode')) === 'Otomatis*,Mulus,Tajam' && !(await page.$eval('#qcModeBox', (b) => b.hidden)), 'pilihan mode: ' + await chips('#qcMode'));
    expect((await chips('#qcBitrate')).startsWith('Otomatis*,10 Mbps,15 Mbps'), 'pilihan bitrate: ' + await chips('#qcBitrate'));
    await page.$$eval('#qcMode .qchip', (bs) => bs.find((b) => b.textContent === 'Mulus').click());
    const sent = await page.evaluate(() => window.__pcs[0].dcs.ctrl.sent);
    expect(sent.some((m) => m.t === 'settings' && m.settings.mode === 'smooth' && m.settings.bitrate === 0), 'mode tidak dikirim: ' + JSON.stringify(sent));
    await page.evaluate(() => {
      const pc = window.__pcs[0]; let n = 0;
      document.querySelector('#toast').hidden = true; document.querySelector('#toast').textContent = '';
      pc.getStats = async () => { n++; return new Map([
        ['v', { type: 'inbound-rtp', kind: 'video', bytesReceived: 1e5 * n, framesPerSecond: 30, frameWidth: 1920, frameHeight: 1080 }],
        ['a', { type: 'inbound-rtp', kind: 'audio', packetsLost: 10 * n, packetsReceived: 90 * n, totalSamplesReceived: 48000 * n, concealedSamples: 0, jitterBufferDelay: n, jitterBufferEmittedCount: 100 * n }],
      ]); };
      pc.dcs.ctrl.push({ t: 'net', kbps: 2000, max: 4000, lan: false, smooth: true });
      pc.dcs.ctrl.push({ t: 'src', fps: 14, want: 30, loss: 62, dup: true });
      document.querySelector('#stats').hidden = false;
    });
    await waitFor(page, async () => /paket hilang/.test(await page.textContent('#stats')), 9000);
    const stats = await page.textContent('#stats');
    // yang terpilih di PC itu masih Otomatis: perlakuannya disebut, bukan "mode Mulus"
    expect(/jaringan\s+paket hilang \d+%, perlakuan internet 2 Mbps \(batas 4 Mbps, otomatis\)/.test(stats) && !stats.includes('mode Mulus'), 'statistik: ' + stats);
    expect(stats.includes('PC remote mengirim 14 dari 30 fps, gambar hilang 6.2%, paket ganda'), 'angka PC remote: ' + stats);
    expect(!/padat/.test(await page.textContent('#toast')), 'mode Mulus dikabarkan sebagai jaringan padat');
    // jalurnya ternyata secepat LAN: mulai 8 Mbps lalu naik, bukan jaringan padat. Yang turun setelah itu memang padat.
    const net = async (kbps, want) => {
      await page.evaluate((k) => window.__pcs[0].dcs.ctrl.push({ t: 'net', kbps: k, max: 30000, lan: true, near: true, path: 'vpn', via: 'Tailscale', smooth: false }), kbps);
      await waitFor(page, async () => want.test(await page.textContent('#stats')), 9000);
      return /padat/.test(await page.textContent('#toast'));
    };
    expect(!(await net(8000, /, 8 Mbps dan naik bertahap \(batas 30 Mbps, otomatis\)/)), 'bitrate yang baru naik dikabarkan padat');
    expect(!(await net(10000, /, 10 Mbps dan naik bertahap \(batas 30 Mbps, otomatis\)/)), 'bitrate yang naik dikabarkan padat');
    // mode Tajam: batasnya naik dari 10 ke 30 Mbps, bitrate-nya masih 10
    await page.evaluate(() => window.__pcs[0].dcs.ctrl.push({ t: 'net', kbps: 10000, max: 10000, lan: false, near: false, path: 'vpn', via: 'Tailscale', smooth: false }));
    await waitFor(page, async () => /\(batas 10 Mbps, otomatis\)/.test(await page.textContent('#stats')), 9000);
    expect(!(await net(10000, /, 10 Mbps dan naik bertahap \(batas 30 Mbps, otomatis\)/)), 'batas yang dinaikkan dikabarkan padat');
    expect(await net(8000, /padat, dibatasi 8\.0 Mbps \(batas 30 Mbps, otomatis\)/), 'bitrate yang turun tidak dikabarkan');
  },

  // FPS yang berjalan bisa di bawah pilihan (relay, mode Mulus, penonton lain): chip yang terpilih dan statistik menyebutnya
  // beserta alasannya. Host lama tidak mengirim alasan.
  async 'kualitas: chip FPS menyebut FPS yang berjalan dan alasannya'(ctx) {
    const st = baseState();
    const { page } = await openSession(ctx, st);
    await waitFor(page, () => sessionUp(page));
    const info = (mode) => { const m = hostInfo('ok'); m.settings = { ...m.settings, bitrate: 0, fps: 120, mode }; return m; };
    const push = (m) => page.evaluate((x) => window.__pcs[0].dcs.ctrl.push(x), m);
    const fps = () => page.$$eval('#qcFps .qchip', (bs) => bs.map((b) => b.textContent + (b.classList.contains('on') ? '*' : '')).join());
    const stats = () => page.textContent('#stats');
    await push(info(''));
    expect((await fps()) === '30,60,90,120*,144', 'pilihan FPS: ' + await fps());
    await page.evaluate(() => {
      window.__pcs[0].getStats = async () => new Map([['v', { type: 'inbound-rtp', kind: 'video', bytesReceived: 1e6, framesPerSecond: 60, frameWidth: 1920, frameHeight: 1080 }]]);
      document.querySelector('#stats').hidden = false;
      document.querySelector('#qcFps .qchip.on').dataset.uji = '1'; // chip yang sama, bukan buatan baru: fokusnya tidak hilang
    });
    await push({ t: 'net', kbps: 2000, max: 4000, lan: false, near: false, path: 'p2p', smooth: true });
    for (const [m, chip, line] of [
      [{ fps: 118, want: 120 }, '120', 'mengirim 118 dari 120 fps, gambar'],
      [{ fps: 29, want: 30, why: 'relay' }, '120 · sekarang 30 (relay)', 'mengirim 29 dari 30 fps (relay), gambar'],
      [{ fps: 28, want: 30, why: 'shared' }, '120 · sekarang 30 (penonton lain)', 'mengirim 28 dari 30 fps (penonton lain), gambar'],
      [{ fps: 27, want: 30, why: 'mode' }, '120 · sekarang 30 (mode Mulus)', 'mengirim 27 dari 30 fps (mode Mulus), gambar'],
      [{ fps: 55, want: 60, why: 'cpu' }, '120 · sekarang 60 (PC remote)', 'mengirim 55 dari 60 fps (PC remote), gambar'], // PC itu tidak sanggup
      [{ fps: 55, want: 60, why: 'secure' }, '120 · sekarang 60 (layar kunci / UAC)', 'mengirim 55 dari 60 fps (layar kunci / UAC), gambar'],
      [{ fps: 54, want: 60, why: 'agent' }, '120 · sekarang 60 (FarGrip di sana belum dibuka)', 'mengirim 54 dari 60 fps (FarGrip di sana belum dibuka), gambar'],
      [{ fps: 26, want: 30, why: 'constructor' }, '120 · sekarang 30', 'mengirim 26 dari 30 fps, gambar'], // alasan yang tidak dikenal
      [{ fps: 25, want: 30 }, '120 · sekarang 30', 'mengirim 25 dari 30 fps, gambar'], // host lama
    ]) {
      await push({ t: 'src', loss: 0, dup: false, ...m });
      expect((await fps()) === `30,60,90,${chip}*,144`, `alasan "${m.why}": ` + await fps());
      await waitFor(page, async () => (await stats()).includes(line), 5000);
      expect((await stats()).includes(line), `statistik "${m.why}": ` + await stats());
    }
    expect(await page.$eval('#qcFps .qchip.on', (b) => b.dataset.uji === '1'), 'chip dibuat ulang, fokus keyboard hilang');
    // diklik: yang dikirim angkanya, dan catatannya pindah ke pilihan baru
    await page.$$eval('#qcFps .qchip', (bs) => bs.find((b) => b.textContent === '60').click());
    const sent = await page.evaluate(() => window.__pcs[0].dcs.ctrl.sent);
    expect(sent.some((m) => m.t === 'settings' && m.settings.fps === 60), 'pilihan 60 tidak dikirim: ' + JSON.stringify(sent));
    expect((await fps()) === '30,60 · sekarang 30*,90,120,144', 'setelah memilih 60: ' + await fps());
    // "mode Mulus" di baris jaringan hanya bila mode itu yang dipilih
    expect(/perlakuan internet 2 Mbps/.test(await stats()) && !(await stats()).includes('mode Mulus'), 'Otomatis: ' + await stats());
    await push(info('smooth'));
    await waitFor(page, async () => /, mode Mulus 2 Mbps/.test(await stats()), 5000);
    expect(/jaringan\s+lancar, mode Mulus 2 Mbps \(batas 4 Mbps, otomatis\)/.test(await stats()), 'Mulus: ' + await stats());
    // tersambung ulang: alasan dari sambungan sebelumnya tidak menempel sampai host mengabarkan FPS-nya lagi
    await push({ t: 'src', loss: 0, dup: false, fps: 27, want: 30, why: 'shared' });
    expect((await fps()).includes('sekarang 30 (penonton lain)'), 'sebelum putus: ' + await fps());
    await failPc(page);
    await waitFor(page, () => page.evaluate(() => window.__pcs.length === 2 && !!window.__pcs[1].dcs.ctrl), 12000);
    await page.evaluate((m) => window.__pcs[1].dcs.ctrl.push(m), info(''));
    expect((await fps()) === '30,60,90,120*,144', 'sesudah tersambung ulang: ' + await fps());
  },

  // PC itu tidak mendapat gambar dari perekam layarnya, atau layarnya mati: jendela sesi menyebut yang mana, sampai gambarnya
  // jalan lagi atau sesinya diganti. Host lama tidak mengirim "stall".
  async 'sesi: gambar yang tidak datang dari PC itu disebut sebabnya'(ctx) {
    const { page } = await openSession(ctx, baseState());
    await waitFor(page, () => sessionUp(page));
    const push = (m) => page.evaluate((x) => window.__pcs[0].dcs.ctrl.push(x), m);
    const src = (more) => push({ t: 'src', fps: 0, want: 60, loss: 0, dup: false, ...more });
    const note = async () => ((await visible(page, '#stallNote')) ? page.textContent('#stallNote') : '');
    await push(hostInfo('ok'));
    await src();
    expect(!(await note()), 'pemberitahuan tampil tanpa kabar: ' + await note());
    await src({ stall: 'constructor' }); // sebab dari versi yang lebih baru
    expect(!(await note()), 'sebab yang tidak dikenal ikut tampil: ' + await note());
    await push({ t: 'elev', on: true, app: 'Taskmgr', svc: 'none' });
    await src({ stall: 'capture' });
    expect(/Belum ada gambar baru dari PC itu/.test(await note()) && /beberapa kali mencoba merekam layarnya/.test(await note()), 'perekam macet: ' + await note());
    expect(!(await visible(page, '#elevNote')), 'dua pemberitahuan bertumpuk');
    if (process.env.BD_SHOT_DIR) await page.screenshot({ path: path.join(process.env.BD_SHOT_DIR, 'sesi-tanpa-gambar.png') });
    await src({ stall: 'dark' });
    expect(/Layar PC itu sedang mati/.test(await note()) && !/merekam/.test(await note()), 'layar mati: ' + await note());
    await src({ fps: 60 });
    expect(!(await note()) && await visible(page, '#elevNote'), 'pemberitahuan tidak hilang sesudah gambarnya jalan: ' + await note());
    await src({ stall: 'capture' });
    await failPc(page);
    await waitFor(page, async () => !(await note()));
    expect(!(await note()), 'pemberitahuan dari sambungan sebelumnya tertinggal: ' + await note());
  },

  async 'kunci: sesi langsung mengunci bila layar kunci PC itu terjangkau'(ctx) {
    const st = baseState();
    const { page } = await openSession(ctx, st);
    await waitFor(page, () => sessionUp(page));
    await page.evaluate((m) => window.__pcs[0].dcs.ctrl.push(m), hostInfo('ok'));
    const dialogs = [];
    page.on('dialog', (d) => { dialogs.push(d.message()); d.dismiss(); });
    await page.$eval('[data-power="lock"]', (b) => b.click());
    await waitFor(page, async () => (await page.evaluate(() => window.__pcs[0].dcs.ctrl.sent)).some((m) => m.t === 'power'));
    expect(!dialogs.length, 'peringatan muncul padahal layar kunci terjangkau: ' + JSON.stringify(dialogs));
    expect((await page.evaluate(() => window.__pcs[0].dcs.ctrl.sent)).some((m) => m.t === 'power' && m.action === 'lock'), 'tidak dikunci');
  },

  // Permintaan pemilik 31 Desember 2026: Tambah di Peluncur Cepat menampilkan aplikasi di PC itu untuk dicentang
  async 'peluncur cepat: memilih dari aplikasi di PC itu'(ctx) {
    const { page, names, say, add, ready } = await openApps(ctx);
    await page.evaluate(() => { window.__appsHold = new Promise((ok) => { window.__appsFree = ok; }); });
    await add();
    await waitFor(page, async () => (await page.evaluate(() => document.activeElement.id)) === 'qlFind');
    expect((await page.textContent('#qlModal h2')) === 'Pilih aplikasi untuk Peluncur Cepat' && await page.isDisabled('#qlGo') && (await say()) === 'Mengambil daftar aplikasi dari PC-KANTOR…', 'dialognya: ' + await say());
    await page.keyboard.type('exc'); await page.keyboard.press('Enter'); // selagi daftarnya dimuat: dipakai begitu daftarnya datang
    await page.evaluate(() => window.__appsFree());
    await ready();
    expect((await names()) === 'Excel' && await visible(page, '#qlModal'), 'diketik selagi dimuat: ' + await names());
    await page.fill('#qlFind', '');
    expect((await names()) === 'access,Excel,Google Chrome,Notepad' && (await page.textContent('#qlCount')) === '4 aplikasi bisa ditambahkan' && !(await say()), 'daftarnya: ' + await names() + ' / ' + await say());
    expect((await page.evaluate(() => window.__asked.join())) === 'apps', 'yang diminta: ' + await page.evaluate(() => window.__asked.join()));
    await waitFor(page, () => page.$$eval('#qlList img', (l) => l.length === 3 && l.every((x) => x.complete && x.naturalWidth === 48)));
    expect((await page.$$('#qlList .ql-ic svg')).length === 1, 'Excel tanpa ikon tidak memakai gambar pengganti');
    if (process.env.BD_SHOT_DIR) await page.screenshot({ path: path.join(process.env.BD_SHOT_DIR, 'pilih-aplikasi.png') });

    // mencari, dan Enter mencentang satu-satunya yang cocok tanpa menutup dialognya
    await page.fill('#qlFind', 'CHR');
    expect((await names()) === 'Google Chrome', 'mencari CHR: ' + await names());
    await page.press('#qlFind', 'Enter');
    expect(await visible(page, '#qlModal') && await page.isChecked('#qlList .ql-row:not([hidden]) input') && !(await page.isDisabled('#qlGo')), 'Enter di kolom cari');
    await page.keyboard.press('Control+A'); await page.keyboard.type('exc'); await page.keyboard.press('Enter'); // kursornya masih di kolom cari
    expect(await visible(page, '#qlModal') && (await names()) === 'Excel' && await page.isChecked('#qlList .ql-row:has-text("Excel") input'), 'mencari yang kedua sesudah Enter: ' + await names());
    await page.keyboard.press('Enter'); // Enter sekali lagi membatalkannya
    await page.fill('#qlFind', 'tidak ada ini');
    expect((await names()) === '' && (await say()) === 'Tidak ada aplikasi yang cocok dengan "tidak ada ini"', 'tanpa hasil: ' + await say());
    await page.press('#qlFind', 'Enter');
    await page.fill('#qlFind', '');
    await page.click('#qlList .ql-row:has-text("access")');
    await page.click('#qlList .ql-row:has-text("Notepad")'); await page.click('#qlList .ql-row:has-text("Notepad")'); // batal dipilih
    if (process.env.BD_SHOT_DIR) await page.screenshot({ path: path.join(process.env.BD_SHOT_DIR, 'aplikasi-dipilih.png') });
    await page.click('#qlGo');
    const tiles = () => page.$$eval('#quick .ql-item', (l) => l.map((x) => x.querySelector('.ql-nm').textContent + (x.querySelector('.ql-ic img') ? '*' : '')).join());
    expect(!(await visible(page, '#qlModal')) && (await tiles()) === 'access*,Google Chrome*', 'yang ditambahkan: ' + await tiles());
    const kept = await page.evaluate(() => JSON.parse(localStorage.getItem('bd.devices'))[0].quick.map((q) => Object.keys(q).join() + ' ' + q.target));
    expect(kept.length === 2 && kept.every((x) => x.startsWith('name,target,icon shell:AppsFolder')), 'yang disimpan: ' + JSON.stringify(kept));
    if (process.env.BD_SHOT_DIR) await page.screenshot({ path: path.join(process.env.BD_SHOT_DIR, 'peluncur-berikon.png') });

    // ubinnya membuka aplikasi itu, dan yang sudah ada tidak ditawarkan lagi
    await page.click('#quick .ql-item:has-text("Google Chrome") .ql-go');
    const open = (await posts(page)).filter((m) => m && m.cmd === 'openSession');
    expect(open.length === 1 && open[0].opts.launch === 'shell:AppsFolder\\Chrome', 'yang dibuka: ' + JSON.stringify(open));
    await add();
    await ready();
    expect((await names()) === 'Excel,Notepad' && await page.isDisabled('#qlGo') && (await page.inputValue('#qlFind')) === '', 'dibuka lagi: ' + await names());
    // daftar yang diperbarui selagi terbuka tidak membuang pilihannya
    await page.click('#qlList .ql-row:has-text("Excel")');
    await page.evaluate(async () => { window.__apps.push(['Word', 'shell:x', '']); });
    await waitFor(page, async () => (await page.evaluate(() => window.__asked.length)) === 2);
    await page.waitForTimeout(100);
    expect(await page.isChecked('#qlList .ql-row:has-text("Excel") input') && !(await page.isDisabled('#qlGo')), 'pilihannya hilang');

    // penyimpanan halaman ini hampir penuh: aplikasinya tetap ditambahkan, tanpa ikon
    await page.click('#qlModal [data-close]');
    await page.evaluate(() => { let n = 1 << 22; localStorage.setItem('penuh', ''); while (n > 64) { try { localStorage.setItem('penuh', localStorage.getItem('penuh') + 'x'.repeat(n)); } catch { n >>= 1; } } });
    await add(); await ready();
    await page.click('#qlList .ql-row:has-text("Notepad")'); await page.click('#qlGo');
    expect((await tiles()) === 'access,Google Chrome,Notepad' && (await page.evaluate(() => JSON.parse(localStorage.getItem('bd.devices'))[0].quick.length)) === 3, 'penyimpanan penuh: ' + await tiles());
    await page.evaluate(() => localStorage.removeItem('penuh'));
    await page.click('#quick .ql-item:has-text("Notepad") .x');
    await add(); await ready();

    // yang tidak ada di daftar: diketik sendiri
    await page.click('#qlOwn');
    expect(!(await visible(page, '#qlModal')) && await visible(page, '#qoModal'), 'formulir ketik sendiri');
    await page.fill('#qlName', 'Catatan'); await page.fill('#qlTarget', 'D:\\kerja');
    await page.click('#qoForm button[type=submit]');
    expect((await tiles()) === 'access,Google Chrome,Catatan', 'sesudah diketik sendiri: ' + await tiles());

    // muat di jendela kecil dan HP, tombolnya selalu terlihat, dan kontrasnya cukup
    await add(); await ready();
    for (const [w, h] of [[1200, 800], [640, 480], [390, 844], [320, 568]]) {
      await page.setViewportSize({ width: w, height: h });
      const bad = await page.evaluate(() => {
        const b = document.querySelector('.ql-box'), r = b.getBoundingClientRect(), g = document.querySelector('#qlGo').getBoundingClientRect(), l = document.querySelector('#qlList');
        return [r.left < 0 || r.right > innerWidth || r.top < 0 || r.bottom > innerHeight ? 'dialognya keluar' : '', b.scrollWidth > b.clientWidth || l.scrollWidth > l.clientWidth ? 'melebar' : '', Math.abs(l.querySelector('.ql-row').getBoundingClientRect().right - document.querySelector('#qlFind').getBoundingClientRect().right) > 1 ? 'barisnya tidak sejajar dengan kolom cari' : '',
          g.bottom > r.bottom || g.height < 32 ? 'tombolnya terpotong' : '', l.clientHeight < 56 ? 'daftarnya hanya ' + l.clientHeight + ' px' : ''].filter(Boolean).join(', ');
      });
      expect(!bad, w + ' x ' + h + ': ' + bad);
      if (process.env.BD_SHOT_DIR) await page.screenshot({ path: path.join(process.env.BD_SHOT_DIR, 'pilih-aplikasi-' + w + '.png') });
    }
    await page.setViewportSize({ width: 1200, height: 800 });
    await page.click('#qlList .ql-row:has-text("Excel")');
    for (const theme of ['light', 'dark']) {
      await page.evaluate((x) => { document.documentElement.dataset.theme = x; }, theme);
      const bad = await contrastIssues(page, '#qlModal', 4.5);
      expect(!bad.length, theme + ': ' + bad.join(', '));
      if (process.env.BD_SHOT_DIR) await page.screenshot({ path: path.join(process.env.BD_SHOT_DIR, 'pilih-aplikasi-' + theme + '.png') });
    }
  },

  // Yang tidak berhasil selalu menyebut sebabnya, dan mengetik sendiri tetap bisa
  async 'peluncur cepat: daftar aplikasi yang tidak datang'(ctx) {
    const { st, page, names, say, add, ready } = await openApps(ctx);
    const again = async () => { await page.click('#qlModal [data-close]'); await add(); };
    const deny = async (why, want) => {
      await page.evaluate((x) => { window.__appsDeny = x; }, why);
      if (await visible(page, '#qlModal')) await again(); else await add();
      await waitFor(page, async () => (await say()) === want);
      expect((await say()) === want && await visible(page, '#qlOwn') && await page.isDisabled('#qlGo'), why + ': ' + await say());
    };
    await deny('bad-action', 'FarGrip di PC itu masih versi lama. Perbarui di sana supaya aplikasinya bisa dipilih dari sini.');
    await deny('need-approval', 'PC itu selalu meminta izin orang di depannya, jadi daftar aplikasinya tidak bisa dibaca dari sini.');
    await deny('no-user', 'FarGrip belum dibuka di PC itu, atau belum ada yang login di sana, jadi daftar aplikasinya belum bisa dibaca. [Coba lagi]');
    // jawaban yang diubah di jalan tidak dipakai; "Coba lagi" memintanya lagi
    await page.evaluate(() => { window.__appsDeny = ''; window.__appsBreak = true; });
    await page.click('#qlSay button');
    await waitFor(page, async () => (await say()) === 'Daftar aplikasi dari PC-KANTOR tidak terbaca. [Coba lagi]');
    expect((await say()) === 'Daftar aplikasi dari PC-KANTOR tidak terbaca. [Coba lagi]' && (await names()) === '', 'jawaban rusak: ' + await say());
    await page.evaluate(() => { window.__appsBreak = false; window.__appsDeny = 'bad-password'; });

    // password tersimpannya sudah diganti di sana: diminta lagi, lalu daftarnya langsung datang
    await page.click('#qlSay button');
    await waitFor(page, async () => (await say()) === 'Password salah, coba lagi. [Masukkan password]');
    expect((await say()) === 'Password salah, coba lagi. [Masukkan password]', 'password lama: ' + await say());
    await page.evaluate(() => { window.__appsDeny = ''; });
    await again();
    await waitFor(page, async () => (await say()) === 'Masukkan password PC itu untuk melihat aplikasinya. [Masukkan password]');
    expect((await say()) === 'Masukkan password PC itu untuk melihat aplikasinya. [Masukkan password]', 'tanpa password: ' + await say());
    await page.click('#qlSay button');
    await waitFor(page, () => visible(page, '#pwModal'));
    expect(!(await visible(page, '#qlModal')) && (await page.textContent('#pwTitle')) === 'Aplikasi di PC-KANTOR' && (await page.textContent('#pwForm .primary')) === 'Lanjut', 'dialog password: ' + await page.textContent('#pwTitle'));
    await page.fill('#pwInput', 'rahasia-baru');
    await page.click('#pwForm .primary');
    await ready();
    expect(await visible(page, '#qlModal') && (await names()) === 'access,Excel,Google Chrome,Notepad', 'sesudah password: ' + await names());
    await page.click('#qlModal [data-close]');

    // PC yang mati: daftar yang tadi masih ada selama dasbornya terbuka, dan tidak ada yang diminta
    const n = await page.evaluate(() => window.__asked.length);
    st.peers = [];
    await waitFor(page, () => page.evaluate(() => S.peers.length === 0), 6000);
    await add();
    expect((await names()) === 'access,Excel,Google Chrome,Notepad', 'PC mati, daftar yang tadi: ' + await names());
    await page.reload(); await settled(page);
    await waitFor(page, () => visible(page, '#quick .ql-add'));
    await add();
    expect((await say()) === 'PC-KANTOR sedang offline, jadi daftar aplikasinya belum bisa diambil.', 'PC mati: ' + await say());
    expect((await page.evaluate(() => window.__asked.length)) === 0 && n === 6, 'PC yang mati tetap ditanya, atau yang tadi: ' + n);
  },

  async 'kunci: menu perangkat minta konfirmasi kedua bila PC itu tanpa layanan layar kunci'(ctx) {
    const st = baseState();
    st.acct = { loggedIn: true, email: 'gilang@contoh.id', hasKey: false }; // daftar butuh akun; tanpa kunci akun = jalur password
    st.storage = { 'bd.devices': JSON.stringify([{ id: '444555666', name: 'PC-KANTOR', last: 1, quick: [], pw: 'rahasia-kantor' }]), 'bd.sel': '444555666' };
    const { page } = await ctx.open(st, async (pg) => {
      // PC itu (lewat LAN): verifikasi dianggap lolos; "lock" ditolak karena layar kuncinya tak terjangkau
      await pg.addInitScript(() => {
        window.__power = [];
        const Real = window.WebSocket;
        window.WebSocket = class {
          constructor(url) {
            if (!String(url).includes('192.168.1.9')) return new Real(url);
            this.readyState = 0;
            setTimeout(() => { this.readyState = 1; this.onopen && this.onopen(); }, 5);
          }
          send(d) {
            const m = JSON.parse(d);
            if (m.t === 'connect') { this.action = m.action; window.__power.push(m.action); setTimeout(() => this.push({ t: 'pake', pake: 'p', conf: 'c' }), 5); }
            if (m.t === 'pake-ok') setTimeout(() => this.push(this.action === 'lock' ? { t: 'reject', reason: 'no-lockscreen' } : { t: 'done', reason: 'lock' }), 5);
          }
          close() { this.readyState = 3; }
          push(m) { this.onmessage && this.onmessage({ data: JSON.stringify(m) }); }
        };
      });
    });
    await page.evaluate(() => { window.authFinish = () => ({ conf: 'c' }); }); // bukti host tiruan dianggap sah
    await page.click('#devActions [data-act="more"]');
    await page.click('#toolsModal [data-pw="lock"]');
    await page.click('#cfGo'); // "Kunci layar PC-KANTOR?"
    await waitFor(page, async () => /Tetap kunci/.test(await page.textContent('#cfTitle')) && (await visible(page, '#cfModal')));
    expect(await visible(page, '#cfModal'), 'tidak ada konfirmasi kedua');
    const why = await page.textContent('#cfText'); // alasannya tidak ikut dikirim, jadi kedua keadaan layanan disebut
    expect(/belum aktif atau beda versi/.test(why) && /Remote Desktop/.test(why) && /mulai ulang FarGrip/.test(why) && /Pasang atau Perbarui layanan/.test(why), 'peringatannya tidak menjelaskan sebabnya: ' + why);
    await page.click('#cfGo'); // "Tetap kunci"
    await waitFor(page, async () => /dikunci/.test(await page.textContent('#toast')));
    expect(JSON.stringify(await page.evaluate(() => window.__power)) === '["lock","lock-anyway"]', 'urutan permintaan salah: ' + JSON.stringify(await page.evaluate(() => window.__power)));
    expect(/Layar PC-KANTOR dikunci/.test(await page.textContent('#toast')), 'hasil tidak ditampilkan: ' + (await page.textContent('#toast')));
  },

  // Belum masuk akun: tidak ada daftar (riwayat, favorit, PC di jaringan), password tersimpan tidak dipakai, dan sesi
  // tamu tidak meninggalkan jejak. Menyambung dengan ID + password tetap bisa.
  async 'tamu: tanpa daftar, tanpa password tersimpan, tanpa jejak'(ctx) {
    const st = baseState();
    st.acct = { loggedIn: false, email: '' };
    const lama = [{ id: '444555666', name: 'PC-KANTOR', last: 5, fav: true, quick: [], pw: 'rahasia-kantor' }, { id: '222333444', name: 'PC-GUDANG', last: 4, quick: [], own: 'lain@contoh.id' }];
    st.storage = { 'bd.devices': JSON.stringify(lama), 'bd.sel': '444555666', 'bd.recent': JSON.stringify([{ id: '999888777', name: 'JEJAK', t: 1 }]) };
    const { page } = await ctx.open(st);
    const teks = () => page.evaluate(() => document.querySelector('#shell').innerText);
    expect(await visible(page, '#vStart') && !(await visible(page, '#vDevice')), 'tamu harus mulai di Mulai Sesi');
    expect(!(await visible(page, '#stRecentBox')) && !/PC-KANTOR|PC-GUDANG/.test(await teks()), 'riwayat tampil di Mulai Sesi: ' + await teks());
    expect(!(await visible(page, '.nav-item[data-view="fav"]')), 'Favorit harus hilang untuk tamu');
    await page.click('.nav-item[data-view="all"]');
    expect(!/PC-KANTOR|PC-GUDANG|444 555 666/.test(await teks()) && await visible(page, '#allLogin'), 'daftar tampil untuk tamu: ' + await teks());
    await page.click('#allLogin');
    expect(await visible(page, '#authModal'), 'tombol Masuk tidak membuka dialog akun');
    await page.click('#authModal [data-close]');
    // ID + password tetap bisa; password yang diketik dipakai, bukan yang tersimpan
    await page.click('.nav-item[data-view="start"]');
    await page.fill('#stTarget', '444555666');
    await page.fill('#stPass', 'diketik');
    await page.click('#stForm .go');
    await page.waitForTimeout(200);
    const open = (await posts(page)).filter((m) => m && m.cmd === 'openSession');
    expect(open.length === 1 && open[0].password === 'diketik' && !open[0].acct, 'sambungan tamu: ' + JSON.stringify(open));
    await page.evaluate(() => window.shell.relay('connected', '444555666', ['444555666', 'PC-KANTOR']));
    await page.evaluate(() => window.shell.relay('connected', '777888999', ['777888999', 'PC-TAMU']));
    const simpan = await page.evaluate(() => localStorage.getItem('bd.devices'));
    expect(!/PC-TAMU|777888999|diketik/.test(simpan) && JSON.parse(simpan).length === 2, 'sesi tamu tersimpan: ' + simpan);
    expect(!/PC-KANTOR|PC-TAMU/.test(await teks()), 'daftar muncul setelah sesi tamu');
    expect(await page.evaluate(() => localStorage.getItem('bd.recent')) === null, 'riwayat lama app.js tertinggal');
  },

  // Halaman awal tidak bergantung pada jawaban layanan lokal mana yang datang lebih dulu. Dulu, bila keadaan akun terjawab
  // sebelum daftar PC di jaringan, dasbor menetap di halaman PC ini, jadi skenario yang langsung mengeklik kartu PC gagal
  // acak. Di sini daftar PC selalu dijawab belakangan: baru setelah halaman mengecek akunnya untuk kedua kali.
  async 'perangkat: halaman awal sama walau daftar PC di jaringan terjawab belakangan'(ctx) {
    const st = baseState();
    let acctDone;
    const acct = new Promise((ok) => { acctDone = ok; });
    st.routes = {
      '/api/local/account': (req, res, body, json) => { if (req.url.includes('check=1')) acctDone(); json(st.acct); },
      '/api/peers': async (req, res, body, json) => { await acct; json(st.peers); },
    };
    const { page } = await ctx.open(st);
    const view = (pg) => pg.evaluate(() => document.querySelector('#shell').dataset.view);
    await waitFor(page, () => visible(page, '#vDevice'));
    expect(await visible(page, '#vDevice') && !(await visible(page, '#vMe')) && (await page.textContent('#devName')) === 'PC-KANTOR', 'halaman awal: ' + await view(page));
    // daftarnya sama sekali tidak terbaca: dasbor tetap terbuka, tidak kosong
    const st2 = baseState();
    st2.routes = { '/api/peers': (req) => req.socket.destroy() };
    const b = await ctx.open(st2);
    await waitFor(b.page, () => visible(b.page, '#vMe'));
    expect(await visible(b.page, '#vMe'), 'dasbor kosong saat daftar PC di jaringan tidak terbaca: ' + await view(b.page));
    // permintaannya diterima tetapi tidak pernah dijawab. Di dua halaman terakhir jamnya berhenti, jadi batas waktu dasbor
    // tidak pernah lewat: tamu dan halaman yang diklik tidak boleh menunggu daftar itu sama sekali.
    const held = [];
    const hang = (over) => { const s = baseState(); s.routes = { '/api/peers': (req, res, body, json) => { held.push(() => json(s.peers)); } }; return Object.assign(s, over); };
    const still = async (pg) => { await pg.clock.install({ time: 0 }); await pg.clock.pauseAt(1000); };
    const st3 = hang();
    st3.local.sessions = 1;
    st3.local.live = [{ sid: 's1', from: 'HP-TEMAN', view: false, since: Date.now() - 5000 }];
    const [c, tamu, klik] = await Promise.all([ctx.open(st3), ctx.open(hang({ acct: { loggedIn: false, email: '' } }), still), ctx.open(hang(), still)]);
    expect(await visible(tamu.page, '#vStart'), 'halaman tamu menunggu daftar PC di jaringan: ' + await view(tamu.page));
    expect(!(await view(klik.page)), 'halaman awal dipilih sebelum daftar PC di jaringan dibaca: ' + await view(klik.page));
    await klik.page.click('.nav-item[data-view="start"]');
    expect(await visible(klik.page, '#vStart'), 'Mulai Sesi tidak terbuka selagi daftar PC di jaringan ditunggu: ' + await view(klik.page));
    await waitFor(c.page, () => visible(c.page, '#vLive'), 6000);
    expect(await visible(c.page, '#vLive'), 'sedang dikendalikan tidak terbuka saat daftar PC di jaringan tidak dijawab: ' + await view(c.page));
    st3.local.live = []; st3.local.sessions = 0;
    for (const jawab of held.splice(0)) jawab(); // jawaban yang menyusul tetap dipakai
    await c.page.click('.nav-item[data-view="all"]');
    await waitFor(c.page, () => visible(c.page, '#vDevice'), 6000);
    expect(await visible(c.page, '#vDevice') && (await c.page.textContent('#devName')) === 'PC-KANTOR', 'daftar PC di jaringan yang terjawab terlambat tidak dipakai: ' + await view(c.page));
    // layanan lokal lambat: keadaan akun baru terjawab setelah lebih dari 2 detik, lalu daftar PC. Batas waktunya dihitung
    // sejak dasbor mulai menunggu daftar itu, jadi daftar yang menyusul masih ditunggu
    let acctUp, peersUp;
    const acctGo = new Promise((ok) => { acctUp = ok; }), peersGo = new Promise((ok) => { peersUp = ok; });
    const st4 = baseState();
    st4.routes = {
      '/api/local/account': async (req, res, body, json) => { await acctGo; json(st4.acct); },
      '/api/peers': async (req, res, body, json) => { await peersGo; json(st4.peers); },
    };
    const d = await ctx.open(st4, still);
    await d.page.clock.runFor(2500);
    acctUp();
    await waitFor(d.page, async () => (await d.page.textContent('#acctName')) === 'gilang');
    expect(!(await view(d.page)), 'daftar PC di jaringan tidak ditunggu saat layanan lokal lambat: ' + await view(d.page));
    peersUp();
    await waitFor(d.page, () => visible(d.page, '#vDevice'));
    expect(await visible(d.page, '#vDevice'), 'halaman awal saat layanan lokal lambat: ' + await view(d.page));
  },

  // BUG-25: "PC ini" yang terbuka sendiri pindah sekali ke daftar PC begitu ada PC yang muncul, tetapi tidak sesudah
  // orangnya menyentuh sesuatu atau sesudah beberapa detik. Daftar akun dari kali terakhir dipakai sejak dasbor dibuka.
  async 'perangkat: halaman awal pindah ke PC yang baru muncul, tidak di bawah tangan orangnya'(ctx) {
    const view = (pg) => pg.evaluate(() => document.querySelector('#shell').dataset.view);
    const PC = [{ id: '777888999', name: 'PC-RUMAH', online: true, count: 0 }];
    const empty = () => { const st = baseState(); st.peers = []; return st; };
    const LAN = baseState().peers;
    const seen = (pg) => pg.addInitScript(() => { window.__views = []; document.addEventListener('DOMContentLoaded', () => new MutationObserver(() => { const v = document.querySelector('#shell').dataset.view; if (window.__views[window.__views.length - 1] !== v) window.__views.push(v); }).observe(document.querySelector('#shell'), { attributes: true, attributeFilter: ['data-view'] })); });
    for (const [what, fill, name] of [['jaringan', (st) => { st.peers = LAN; }, 'PC-KANTOR'], ['akun', (st) => { st.devices = PC; }, 'PC-RUMAH']]) {
      const st = empty(), { page } = await ctx.open(st);
      expect(await view(page) === 'me', what + ', awalnya: ' + await view(page));
      fill(st);
      await waitFor(page, async () => (await view(page)) === 'device', 8000);
      expect(await view(page) === 'device' && (await page.textContent('#devName')) === name, what + ', sesudah PC muncul: ' + await view(page));
      await page.click('.nav-item[data-view="me"]'); // hanya sekali
      await page.waitForTimeout(1200);
      expect(await view(page) === 'me', what + ': "PC ini" yang diklik ditinggalkan');
    }
    // disentuh, atau sudah lama terbuka
    for (const [what, act] of [['diklik', (pg) => pg.click('.nav-item[data-view="me"]')], ['digulir', async (pg) => { await pg.mouse.move(600, 400); await pg.mouse.wheel(0, 50); }], ['mengetik', (pg) => pg.keyboard.press('Tab')],
      ['ada dialog', (pg) => pg.evaluate(() => { document.querySelector('#helpModal').hidden = false; })], ['sudah 10 detik', (pg) => pg.clock.runFor(10500)]]) {
      const st = empty(), { page } = await ctx.open(st, (pg) => pg.clock.install());
      expect(await view(page) === 'me', what + ', awalnya: ' + await view(page));
      await act(page);
      st.peers = LAN; st.devices = PC;
      await advance(page, 6000);
      expect((await page.$$('#devList .dev-item')).length === 2 && await view(page) === 'me', what + ': pindah ke ' + await view(page));
    }
    // daftar dari kali terakhir, selagi hub belum menjawab
    const st = empty();
    st.storage = { 'bd.acctDevs': JSON.stringify({ email: 'gilang@contoh.id', devices: [{ id: '777888999', name: 'PC-RUMAH', last: 5, pub: '04aa' }] }) };
    st.routes = { '/api/local/account/devices': () => { /* tidak dijawab */ } };
    const { page } = await ctx.open(st, async (pg) => { await seen(pg); setTimeout(() => pg.waiting.clear(), 600); });
    expect((await page.evaluate(() => window.__views)).join() === 'device' && (await page.textContent('#devName')) === 'PC-RUMAH', 'daftar dari kali terakhir: ' + (await page.evaluate(() => window.__views)).join());
    // sesudah masuk akun, daftarnya ditunggu sebentar: tidak lewat "PC ini" dulu. Hub yang diam tidak menahannya terus
    for (const [answer, touch] of [[true, false], [false, false], [true, true], [false, true]]) { // touch: Mulai Sesi dipakai selagi menunggu
      const st2 = empty(), held = [];
      Object.assign(st2, { acct: { loggedIn: false, email: '' }, devices: PC });
      st2.routes = {
        '/api/local/account': (req, res, body, json) => { if (body && body.action === 'login') st2.acct = { loggedIn: true, email: body.email, hasKey: true }; return json(st2.acct); },
        '/api/local/account/devices': (req, res, body, json) => { held.push(() => json({ devices: st2.devices })); },
      };
      const { page: p } = await ctx.open(st2, seen);
      await p.click('#sideAcct');
      await p.fill('#authEmail', 'gilang@contoh.id'); await p.fill('#authPw', 'password-akun');
      await p.click('#authGo');
      await waitFor(p, () => held.length > 0);
      await p.waitForTimeout(300);
      expect((await p.textContent('#acctName')) === 'gilang' && (await p.evaluate(() => window.__views)).join() === 'start', 'selagi menunggu daftar akun: ' + (await p.evaluate(() => window.__views)).join());
      if (touch) await p.fill('#stTarget', '123 456 789').then(() => p.press('#stTarget', 'End'));
      if (answer) held.splice(0).forEach((f) => f());
      if (touch) {
        await p.waitForTimeout(2500);
        expect((await p.evaluate(() => window.__views)).join() === 'start' && await visible(p, '#vStart') && (await p.inputValue('#stTarget')) === '123 456 789', 'Mulai Sesi yang sedang dipakai ditinggalkan: ' + (await p.evaluate(() => window.__views)).join());
        await p.click('.nav-item[data-view="all"]');
        continue;
      }
      await waitFor(p, async () => (await view(p)) !== 'start', 4000);
      expect((await p.evaluate(() => window.__views)).join() === (answer ? 'start,device' : 'start,me'), 'sesudah masuk akun, hub ' + (answer ? 'menjawab: ' : 'diam: ') + (await p.evaluate(() => window.__views)).join());
    }
  },

  // Letak folder unduhan yang lama dicari (fileDirWait) tidak mematikan sakelar Pengaturan, dan tampil begitu ditemukan. Jawaban
  // Pengaturan yang lambat tetap dipakai, kecuali ada yang disimpan sementara itu.
  async 'pengaturan: folder yang lambat ditemukan dan jawaban yang terlambat'(ctx) {
    const st = baseState(), dir = st.settings.fileDir;
    let held = null;
    const { page } = await ctx.open(st, (pg) => pg.clock.install());
    Object.assign(st.settings, { fileDir: '', fileDirWait: true });
    await page.click('#mainMenuBtn'); await page.click('#mainMenu [data-go="set"]');
    await waitFor(page, async () => (await page.textContent('#setDirPath')) === 'Sedang dicari…');
    expect((await page.textContent('#setDirPath')) === 'Sedang dicari…' && !(await page.isDisabled('#setAllow')) && !(await visible(page, '#setDown')), 'selagi dicari: ' + await page.textContent('#setDirPath'));
    Object.assign(st.settings, { fileDir: dir, fileDirWait: false });
    await advance(page, 5000);
    await waitFor(page, async () => (await page.textContent('#setDirPath')) === dir);
    expect((await page.textContent('#setDirPath')) === dir, 'sesudah ditemukan: ' + await page.textContent('#setDirPath'));
    // terlambat 12 detik: sakelarnya tetap bisa dipakai, dan jawabannya masuk
    st.routes = { '/api/local/settings': (req, res, body, json) => {
      if (req.method === 'POST') { Object.assign(st.settings, { allowRemote: body.allowRemote }); return json(st.settings); }
      const was = { ...st.settings };
      held = () => json(was);
    } };
    const late = async () => { held = null; await page.click('.nav-item[data-view="me"]'); await page.click('#mainMenuBtn'); await page.click('#mainMenu [data-go="set"]'); await waitFor(page, () => !!held); for (let t = 0; t < 12; t++) await page.clock.runFor(1000); };
    st.settings.keepAwake = true;
    await late();
    expect(!(await page.isDisabled('#setAllow')), 'sakelar mati selagi jawabannya ditunggu');
    held();
    await waitFor(page, () => page.isChecked('#setAwake'));
    expect(await page.isChecked('#setAwake'), 'jawaban yang terlambat dibuang');
    // disimpan selagi jawaban yang lama masih di jalan: yang disimpan tidak kembali
    await late();
    await page.evaluate(() => document.querySelector('#setAllow').click());
    await waitFor(page, () => st.settings.allowRemote === false);
    await waitFor(page, async () => /menolak semua koneksi/.test(await page.textContent('#toast')));
    held();
    await page.waitForTimeout(200);
    expect(!(await page.isChecked('#setAllow')), 'jawaban lama menimpa yang baru disimpan');
  },

  // Layanan lokal menolak sambungan sebentar: kartu PC di jaringan yang sedang terbuka tidak ditinggalkan.
  async 'perangkat: layanan lokal menolak sebentar, kartu PC di jaringan tetap terbuka'(ctx) {
    const st = baseState();
    const { page } = await ctx.open(st, (pg) => pg.clock.install());
    const view = () => page.evaluate(() => document.querySelector('#shell').dataset.view);
    const now = async () => { await waitFor(page, () => visible(page, '#vDevice')); return (await view()) + ' ' + await page.textContent('#devName'); };
    expect(await now() === 'device PC-KANTOR', 'awalnya: ' + await now());
    let refused = 0;
    st.routes = { '/api/peers': (req) => { refused++; req.socket.destroy(); } };
    await advance(page, 6000, () => refused >= 1);
    await page.clock.runFor(1500);
    expect(refused >= 1 && await view() === 'device', 'sesudah ditolak ' + refused + ' kali: ' + await view());
    await advance(page, 15000); // ditolak terus: daftarnya memang tidak berlaku lagi
    expect(await page.evaluate(() => S.peers.length) === 0, 'daftar lama dipakai terus');
  },

  // BUG-26: permintaan keadaan akun diterima tetapi tidak pernah dijawab. Dasbor tetap terbuka, jawaban yang menyusul dipakai,
  // dan pemeriksa jendela aplikasi (pageProbe di app_windows.go) tidak menganggap dasbor yang masih kosong sehat.
  async 'akun: keadaan akun tidak dijawab, dasbor tetap terbuka'(ctx) {
    const probe = /const pageProbe = `([^`]+)`/.exec(goFile('app_windows.go'))[1];
    const view = (pg) => pg.evaluate(() => document.querySelector('#shell').dataset.view || '');
    const alive = async (pg, n, wait) => { await pg.evaluate(probe.replace('%d', wait).replace('%d', n)); return async () => ((await posts(pg)).find((m) => m.cmd === 'alive' && m.id === String(n)) || {}).on; };
    const open = async () => {
      const st = baseState(), held = [];
      st.routes = { '/api/local/account': (req, res, body, json) => { held.push(() => json(st.acct)); } };
      const { page } = await ctx.open(st, async (pg) => { await pg.clock.install({ time: 0 }); await pg.clock.pauseAt(1000); setTimeout(() => pg.waiting.clear(), 700); });
      return { page, held };
    };
    const a = await open();
    expect(await view(a.page) === '', 'digambar sebelum keadaan akun dibaca');
    const blank = await alive(a.page, 1, 0), later = await alive(a.page, 2, 3500);
    await waitFor(a.page, async () => (await blank()) !== undefined);
    expect(await blank() === false && await later() === undefined, 'dasbor kosong dianggap sehat');
    await a.page.clock.runFor(3100);
    await waitFor(a.page, () => visible(a.page, '#vStart'));
    expect(await visible(a.page, '#vStart') && await visible(a.page, '#stId'), 'dasbor kosong sesudah batas waktunya: ' + await view(a.page));
    await a.page.clock.runFor(300);
    await waitFor(a.page, async () => (await later()) !== undefined);
    expect(await later() === true, 'dasbor yang sudah digambar dianggap mati');
    a.held.splice(0).forEach((f) => f()); // jawaban yang menyusul
    await waitFor(a.page, () => visible(a.page, '#vDevice'));
    expect(await visible(a.page, '#vDevice') && (await a.page.textContent('#acctName')) === 'gilang', 'jawaban yang terlambat tidak dipakai: ' + await view(a.page));
    // halaman yang diklik terbuka sekarang juga, dan jawaban yang menyusul tidak menutupnya
    const b = await open();
    await b.page.click('.nav-item[data-view="start"]');
    expect(await visible(b.page, '#vStart'), 'Mulai Sesi tidak terbuka selagi keadaan akun ditunggu');
    await b.page.fill('#stTarget', '123 456 789');
    b.held.splice(0).forEach((f) => f());
    await waitFor(b.page, async () => (await b.page.textContent('#acctName')) === 'gilang');
    expect(await visible(b.page, '#vStart') && (await b.page.inputValue('#stTarget')) === '123 456 789', 'Mulai Sesi yang sedang diisi ditutup: ' + await view(b.page));
  },

  // BUG-27: daftar PC di jaringan yang tidak pernah dijawab, dan daftar PC akun yang menunggu hub yang diam, tidak menumpuk
  // sampai "Putuskan" ikut tertahan (jendela aplikasi hanya membuka enam koneksi sekaligus).
  async 'dasbor: pertanyaan yang tidak dijawab tidak menahan "Putuskan"'(ctx) {
    const st = baseState(), open = { peers: 0, devs: 0 }, most = { peers: 0, devs: 0 }, all = { peers: 0, devs: 0 };
    const hang = (k) => (req, res) => { all[k]++; most[k] = Math.max(most[k], ++open[k]); res.on('close', () => { open[k]--; }); };
    st.local.sessions = 1;
    st.local.live = [{ sid: 's1', from: 'HP-TEMAN', view: false, since: Date.now() - 5000 }];
    st.routes = { '/api/peers': hang('peers'), '/api/local/account/devices': hang('devs') };
    const { page } = await ctx.open(st, async (pg) => { await pg.clock.install(); setTimeout(() => pg.waiting.clear(), 700); });
    await page.clock.runFor(2500);
    await waitFor(page, () => visible(page, '#vLive'));
    for (let t = 0; t < 26; t++) { await page.clock.runFor(1000); await page.waitForTimeout(10); }
    const at = Date.now();
    await page.click('#liveList button');
    await waitFor(page, () => st.log.some((x) => x.url === '/api/local/kick'));
    expect(st.log.some((x) => x.url === '/api/local/kick' && x.body.sid === 's1') && Date.now() - at < 1500, '"Putuskan" tertahan; terbuka: ' + JSON.stringify(open));
    expect(most.peers <= 2 && most.devs <= 2, 'pertanyaan menumpuk: ' + JSON.stringify(most)); // server melihat yang dibatalkan sedikit terlambat
    expect(all.peers >= 3 && all.devs >= 2, 'yang tidak dijawab tidak pernah dibatalkan dan ditanyakan lagi: ' + JSON.stringify(all));
  },

  // Jawaban yang lebih lama dan datang belakangan tidak menimpa yang baru, dan daftar yang tidak kunjung dijawab tidak mengosongkannya.
  async 'dasbor: jawaban lama yang terlambat dibuang'(ctx) {
    const st = baseState(), held = [];
    let hold = false;
    st.routes = { '/api/local': (req, res, body, json) => { const was = { ...st.local }; if (hold) held.push(() => json(was)); else json(was); } };
    const { page } = await ctx.open(st, async (pg) => { await pg.clock.install({ time: 0 }); await pg.clock.pauseAt(1000); });
    hold = true;
    await page.evaluate(() => { window.__lama = loadLocal(); });
    await waitFor(page, () => held.length === 1);
    hold = false; st.local.password = 'pw-baru';
    await page.evaluate(() => loadLocal());
    held[0]();
    expect(await page.evaluate(async () => { await window.__lama; return S.local.password; }) === 'pw-baru', 'password lama kembali tampil');
    st.routes['/api/peers'] = () => { /* tidak dijawab */ };
    await page.evaluate(() => { window.__lama = loadPeers(); });
    await page.clock.runFor(8100);
    expect(await page.evaluate(async () => { await window.__lama; return S.peers.length; }) === 1, 'daftar PC di jaringan hilang karena tidak dijawab');
  },

  // BUG-28: di browser biasa tidak ada aplikasi yang menampung data diagnostik: sambungan yang gagal dan sesi yang selesai
  // tidak memanggil satu pun alamat layanan lokal.
  async 'browser: tidak memanggil layanan lokal, juga sesudah gagal dan sesudah sesi'(ctx) {
    const st = baseState(), asked = [];
    st.browser = true;
    const { page } = await openSession(phone(ctx), st, { host: { reply: false } });
    page.on('request', (q) => { if (/\/api\/(local|peers)/.test(q.url())) asked.push(q.url()); });
    const start = async (n) => { await page.fill('#fid', '444555666'); await page.click('#go'); await waitFor(page, () => page.evaluate((k) => window.__ws.length === k && window.__ws[k - 1].sent.length > 0, n)); };
    await start(1);
    await page.evaluate(() => window.__ws[0].push({ t: 'error', reason: 'offline' }));
    await waitFor(page, () => visible(page, '#status.err'));
    await start(2);
    await page.evaluate(() => window.__ws[1].push({ t: 'offer', sdp: 'v=0 offer-tiruan' }));
    await waitFor(page, () => sessionUp(page));
    await page.evaluate((m) => { window.__pcs[0].dcs.ctrl.push(m); S.q.t0 -= 60000; }, hostInfo('ok')); // sesi semenit: ada ringkasannya
    await page.evaluate(() => endSession('selesai'));
    await waitFor(page, () => visible(page, '#home'));
    await page.waitForTimeout(200);
    expect(!asked.length && !(st.tokless || []).length && !st.log.length, 'alamat layanan lokal dipanggil: ' + asked.concat(st.tokless || []).join(', '));
  },

  // Tab Perangkat punya satu tampilan: sama saat aplikasi dibuka, saat tabnya diklik, dan setelah kembali dari tab lain.
  async 'perangkat: satu tampilan dari mana pun dibuka'(ctx) {
    const st = baseState();
    const { page } = await ctx.open(st);
    const lihat = async () => ({ daftar: await visible(page, '#devList .dev-item'), detail: await visible(page, '#vDevice'), tabel: await visible(page, '#vAll') });
    const awal = JSON.stringify(await lihat());
    expect(awal === '{"daftar":true,"detail":true,"tabel":false}', 'tampilan awal: ' + awal);
    for (const dari of ['all', 'start', 'me', 'fav']) {
      await page.click(`.nav-item[data-view="${dari}"]`);
      await page.click('.nav-item[data-view="all"]');
      expect(JSON.stringify(await lihat()) === awal, 'dari tab ' + dari + ' tampilannya beda: ' + JSON.stringify(await lihat()));
    }
    await page.setViewportSize({ width: 640, height: 480 });
    expect(JSON.stringify(await lihat()) === awal, 'di jendela terkecil daftar hilang: ' + JSON.stringify(await lihat()));
  },

  // Riwayat terikat akun: akun lain di PC yang sama (bisa dibuat siapa saja) tidak melihat daftar dan password akun ini.
  async 'akun: riwayat dan password tersimpan terpisah per akun'(ctx) {
    const st = baseState();
    st.peers = [];
    st.acct = { loggedIn: true, email: 'Gilang@contoh.id', hasKey: false };
    st.storage = { 'bd.devices': JSON.stringify([{ id: '444555666', name: 'PC-KANTOR', last: 5, quick: [], pw: 'rahasia-kantor' }]) };
    st.routes = { '/api/local/account': (req, res, body, json) => {
      if (req.method === 'POST' && body && body.action === 'logout') st.acct = { loggedIn: false, email: '' };
      if (req.method === 'POST' && body && body.action === 'login') st.acct = { loggedIn: true, email: body.email, hasKey: false };
      return json(st.acct);
    } };
    const { page } = await ctx.open(st);
    const daftar = () => page.$$eval('#devList .dev-item .nm b', (e) => e.map((x) => x.textContent).join());
    const masuk = async (email) => {
      await page.click('#sideAcct');
      await page.fill('#authEmail', email); await page.fill('#authPw', 'password-akun');
      await page.click('#authGo');
      await waitFor(page, async () => !(await visible(page, '#authModal')));
    };
    const keluar = async () => { await page.click('#sideAcct'); await page.click('#acctLogout'); await waitFor(page, async () => /Masuk/.test(await page.textContent('#acctName'))); };
    await waitFor(page, async () => (await daftar()) === 'PC-KANTOR');
    expect((await daftar()) === 'PC-KANTOR', 'riwayat lama tidak ikut akun yang sudah masuk: ' + await daftar());
    await waitFor(page, () => page.evaluate(() => /pwEnc/.test(localStorage.getItem('bd.devices'))));
    await keluar();
    expect((await daftar()) === '', 'daftar tetap ada setelah keluar');
    await masuk('baru@contoh.id');
    expect((await daftar()) === '' && !/PC-KANTOR/.test(await page.evaluate(() => document.querySelector('#shell').innerText)), 'akun lain melihat riwayat akun ini');
    await page.evaluate(() => window.shell.relay('connected', '777888999', ['777888999', 'PC-BARU']));
    expect((await daftar()) === 'PC-BARU', 'riwayat akun baru: ' + await daftar());
    await keluar();
    await masuk('gilang@contoh.id');
    await waitFor(page, async () => (await daftar()) === 'PC-KANTOR');
    expect((await daftar()) === 'PC-KANTOR', 'riwayat tidak kembali: ' + await daftar());
    st.peers = baseState().peers; // PC itu menyala lagi di jaringan
    await page.click('.nav-item[data-view="all"]');
    await page.click('#devList .dev-item[title^="PC-KANTOR"]');
    await waitFor(page, () => page.evaluate(() => !document.querySelector('#preview').disabled), 6000);
    await page.click('#preview');
    await page.waitForTimeout(200);
    const open = (await posts(page)).filter((m) => m && m.cmd === 'openSession');
    expect(open.length === 1 && open[0].password === 'rahasia-kantor', 'password tersimpan tidak kembali: ' + JSON.stringify(open));
  },

  // Riwayat versi lama di PC yang belum masuk akun: akun pertama mendapat daftarnya, tapi tidak password tersimpannya.
  async 'akun: riwayat tanpa pemilik tidak menyerahkan password'(ctx) {
    const st = baseState();
    st.acct = { loggedIn: false, email: '' };
    st.storage = { 'bd.devices': JSON.stringify([{ id: '444555666', name: 'PC-KANTOR', last: 5, quick: [], pw: 'rahasia-kantor' }]) };
    st.routes = { '/api/local/account': (req, res, body, json) => {
      if (req.method === 'POST' && body && body.action === 'login') st.acct = { loggedIn: true, email: body.email, hasKey: false };
      return json(st.acct);
    } };
    const { page } = await ctx.open(st);
    await page.click('#sideAcct');
    await page.fill('#authEmail', 'siapa@contoh.id'); await page.fill('#authPw', 'password-akun');
    await page.click('#authGo');
    await waitFor(page, () => visible(page, '#vDevice'));
    await page.click('#preview');
    expect(await visible(page, '#pwModal'), 'password lama dipakai oleh akun baru');
    expect((await page.textContent('#pwTitle')).includes('PC-KANTOR'), 'dialog untuk PC lain');
    const simpan = await page.evaluate(() => localStorage.getItem('bd.devices'));
    expect(!/pwEnc|rahasia/.test(simpan), 'password lama masih tersimpan: ' + simpan);
  },

  // Layanan lokal belum siap saat dasbor dibuka: jendela tidak kosong, dan begitu siap daftar akun muncul sendiri.
  async 'akun: layanan lokal lambat, daftar tetap muncul'(ctx) {
    const st = baseState();
    let siap = false;
    st.routes = { '/api/local/account': (req, res, body, json) => (siap ? json(st.acct) : json({}, 503)) };
    const { page } = await ctx.open(st);
    expect(await visible(page, '#vStart'), 'jendela kosong saat layanan lokal belum siap');
    siap = true;
    await waitFor(page, () => visible(page, '#vDevice'), 5000);
    expect(await visible(page, '#vDevice'), 'daftar tidak muncul setelah layanan siap');
  },

  async 'mikrofon & kamera: suara sampai utuh, mati berarti hening dan dilepas, gambar menurut jalurnya'(ctx) {
    const L = await openLend(ctx, { tone: true }), { page } = L;
    expect(!(await L.sent('look')).length && await visible(page, '#lendSign') === false, 'PC remote ditanya sebelum panelnya dibuka');
    await L.open();
    await must(page, async () => /pilih mikrofon CABLE Output \(VB-Audio Virtual Cable\)\..*pilih kamera OBS Virtual Camera\./.test(await L.text()));
    expect(await L.lit() === '' && !(await L.sent('on')).length, 'perangkatnya menyala sebelum sakelarnya ditekan');
    await page.click('#lendMic');
    const got = await L.pieces(60, 'mikrofon');
    expect(got.every((p) => p.size === 962), 'ukuran potongan: ' + got.map((p) => p.size).join());
    expect(got.every((p, i) => !i || p.n === ((got[i - 1].n + 1) & 0xffff)), 'nomornya berlubang: ' + got.map((p) => p.n).join());
    const span = got[59].at - got[0].at;
    expect(span > 900 && span < 1600, '60 potongan 20 ms datang dalam ' + Math.round(span) + ' ms');
    // nada 1000 Hz tetap 1000 Hz pada 24 kHz: 40 potongan = 800 ms = ±800 gelombang
    const tone = (list) => { const v = list.slice(10, 50).flatMap((p) => p.v); let n = 0; for (let i = 1; i < v.length; i++) if (v[i - 1] < 0 && v[i] >= 0) n++; return { hz: n / (v.length / 24000), top: Math.max(...v) }; };
    expect(Math.abs(tone(got).hz - 1000) < 15 && tone(got).top > 3000, 'nadanya: ' + JSON.stringify(tone(got)));
    const on = await L.sent('on');
    expect(on.length === 1 && on[0].mic === true && on[0].cam === false && /^[0-9a-f]{32}$/.test(on[0].id), 'pesan on: ' + JSON.stringify({ ...on[0], sdp: '' }));
    const video = on[0].sdp.slice(on[0].sdp.indexOf('m=video'));
    expect(/a=sendonly/.test(video) && (video.match(/a=rtpmap:\d+ \S+/g) || []).every((x) => / VP8\//.test(x)) && !/video-orientation/.test(on[0].sdp) && !/m=audio/.test(on[0].sdp), 'penawarannya: ' + video);
    expect(await L.lit() === 'audio' && await visible(page, '#lendSign') && /Mikrofon perangkat ini dipinjamkan/.test(await page.getAttribute('#lendSign', 'aria-label')), 'tandanya di bar: ' + await page.getAttribute('#lendSign', 'aria-label'));
    // kamera menyusul tanpa sambungan baru
    await page.click('#lendCam');
    await L.picture('kamera');
    expect((await L.sent('on')).length === 1 && JSON.stringify((await L.sent('set')).map((m) => [m.mic, m.cam])) === '[[true,true]]', 'pesan set: ' + JSON.stringify(await L.sent('set')));
    expect(await page.evaluate(() => { const v = document.querySelector('#lendOwn'); return v.checkVisibility() && v.videoWidth > 0; }), 'gambar sendiri tidak tampil');
    // mati = hening, dan perangkatnya dilepas
    await page.click('#lendMic');
    await L.quiet('mikrofon dimatikan');
    expect(await L.lit() === 'video' && await L.toggled('#lendMic') === 'false', 'mikrofon masih terbuka: ' + await L.lit());
    await L.picture('kamera tetap jalan');
    const last = await page.evaluate(() => window.__lend.seen[window.__lend.seen.length - 1].n);
    await page.click('#lendMic');
    const more = await L.pieces(5, 'mikrofon lagi');
    expect(((more[0].n - last) & 0xffff) < 0x8000, 'nomornya mundur sesudah mikrofon dinyalakan lagi: ' + last + ' lalu ' + more[0].n);
    await page.click('#lendCam');
    await must(page, async () => (await L.lit()) === 'audio');
    expect(!(await page.evaluate(() => document.querySelector('#lendOwn').srcObject)), 'gambar sendiri tertinggal');
    await page.click('#lendMic');
    await must(page, async () => (await L.sent('off')).length === 1);
    expect(await L.lit() === '' && !(await visible(page, '#lendSign')) && (await L.sent('off'))[0].id === on[0].id, 'sesudah keduanya mati: ' + await L.lit());
    expect(!(await L.host(() => window.__lend.odd)).length, 'pesan yang tidak bisa dibaca PC itu: ' + await L.host(() => window.__lend.odd));
    // akhir sesi melepas semuanya, dengan pamit
    await page.click('#lendMic'); await L.pieces(3, 'sebelum sesi berakhir');
    await page.evaluate(() => endSession(''));
    await must(page, async () => (await L.lit()) === '' && (await L.sent('off')).length === 2);
  },

  async 'mikrofon & kamera: gambar dibatasi menurut jalur dan ukuran, suara yang tertahan dibuang'(ctx) {
    const L = await openLend(ctx, { tone: true, rate: true }), { page } = L; // rate: mickam-suara.js mengubah lajunya sendiri
    const net = (m) => page.evaluate((x) => window.__pcs[window.__pcs.length - 1].dcs.ctrl.push({ t: 'net', kbps: 2000, max: 2000, ...x }), m);
    const cap = () => page.evaluate(() => { const e = window.__lendPC.getSenders().find((s) => s.getParameters().encodings.length && s.track && s.track.kind === 'video').getParameters().encodings[0]; return [e.maxBitrate, e.maxFramerate, +e.scaleResolutionDownBy.toFixed(2)].join(); });
    await net({ path: 'lan', near: true });
    await page.evaluate(() => { // kamera HP yang dipegang tegak, lebih besar dari yang boleh dikirim
      const c = document.createElement('canvas'); c.width = 1080; c.height = 1920;
      const g = c.getContext('2d'); let n = 0; setInterval(() => { g.fillStyle = n++ % 2 ? '#a33' : '#3a3'; g.fillRect(0, 0, 1080, 1920); }, 40);
      const was = navigator.mediaDevices.getUserMedia;
      navigator.mediaDevices.getUserMedia = async (x) => { if (x.audio) return was(x); const s = c.captureStream(25); window.__tracks.push(...s.getTracks()); return s; };
    });
    await L.open(); await must(page, async () => !(await page.isDisabled('#lendCam')));
    await page.click('#lendCam');
    await L.picture('kamera tegak');
    await must(page, async () => (await cap()) === '2500000,30,2.67', 5000, 'batas di LAN');
    const size = () => page.evaluate(() => [window.__lend.video.videoWidth, window.__lend.video.videoHeight]);
    expect((await size())[1] <= 720 && Math.abs((await size())[0] / (await size())[1] - 1080 / 1920) < 0.02, 'ukuran yang tiba: ' + await size());
    await net({ path: 'relay', near: false }); await must(page, async () => (await cap()) === '500000,30,2.67', 5000, 'batas lewat relay');
    await net({ path: 'p2p', near: false }); await must(page, async () => (await cap()) === '1000000,30,2.67', 5000, 'batas lewat internet');

    await page.click('#lendMic');
    const got = await L.pieces(60, 'laju suara perangkat sendiri'), v = got.slice(10, 50).flatMap((p) => p.v);
    let waves = 0; for (let i = 1; i < v.length; i++) if (v[i - 1] < 0 && v[i] >= 0) waves++;
    expect(got.every((p, i) => !i || p.n === ((got[i - 1].n + 1) & 0xffff)) && Math.abs(waves / (v.length / 24000) - 1000) < 15, 'nada 1000 Hz tiba sebagai ' + waves / (v.length / 24000));
    // jaringan tersendat 600 ms: yang tiba sesudahnya suara yang baru, bukan yang tertahan
    await page.evaluate(() => { const d = Object.getOwnPropertyDescriptor(RTCDataChannel.prototype, 'bufferedAmount'); window.__clog = true; Object.defineProperty(RTCDataChannel.prototype, 'bufferedAmount', { configurable: true, get() { return window.__clog ? 9999 : d.get.call(this); } }); });
    await L.quiet('kanal penuh');
    const last = await page.evaluate(() => window.__lend.seen[window.__lend.seen.length - 1].n);
    await page.waitForTimeout(600);
    await page.evaluate(() => { window.__clog = false; });
    const after = await L.pieces(12, 'sesudah kanal kosong');
    expect(((after[0].n - last) & 0xffff) > 25, 'suara lama dikirim terlambat: nomor ' + last + ' lalu ' + after[0].n);
    expect(after.every((p, i) => !i || p.n === ((after[i - 1].n + 1) & 0xffff)), 'berlubang lagi: ' + after.map((p) => p.n).join());
  },

  async 'mikrofon & kamera: yang belum ada di PC remote, dan apa yang harus dilakukan di sana'(ctx) {
    const L = await openLend(ctx), { page } = L;
    const state = (m) => L.host((x) => { Object.assign(window.__lend.state, x); window.__lend.tell(); }, m);
    await L.host(() => { Object.assign(window.__lend.state, { mic: 'missing', cam: 'missing' }); });
    await L.open();
    await must(page, async () => /butuh kabel suara virtual VB-CABLE.*Buka halaman VB-CABLE Cara memasangnya.*butuh kamera virtual dari OBS Studio.*Buka halaman OBS Studio Cara memasangnya/.test(await L.text()));
    expect(await page.isDisabled('#lendMic') && await page.isDisabled('#lendCam'), 'sakelar yang tidak akan berhasil bisa ditekan');
    // langkah-langkahnya terlipat: panelnya muat di jendela biasa tanpa digulir
    const room = await page.evaluate(() => { const b = document.querySelector('#lend'); return [b.scrollHeight - b.clientHeight, b.offsetHeight]; });
    expect(room[0] <= 0 && room[1] < 560 && !(await visible(page, '#lendMicFix')) && !(await visible(page, '#lendCamAdd')), 'tinggi panel: ' + room);
    if (process.env.BD_SHOT_DIR) await page.screenshot({ path: path.join(process.env.BD_SHOT_DIR, 'mickam-kurang.png') });
    await page.click('#lendMicGet summary'); await page.click('#lendCamGet summary');
    expect(/Install Driver.*Mulai ulang PC remote kalau.*Kembali ke sini.*tidak perlu dibuka/.test(await L.text()), 'langkah-langkahnya: ' + await L.text());
    await page.click('#lendMicPage'); await page.click('#lendCamPage');
    expect(JSON.stringify(await page.evaluate(() => window.__pcs[0].dcs.ctrl.sent.filter((m) => m.t === 'launch').map((m) => m.target))) === '["https://vb-audio.com/Cable/","https://obsproject.com/download"]', 'halaman pembuatnya tidak dibuka di PC remote');
    // dipasang selagi panelnya terbuka: ketahuan sendiri
    await L.host(() => { window.__lend.state.mic = 'ready'; });
    await must(page, async () => !(await page.isDisabled('#lendMic')) && !(await visible(page, '#lendMicGet')), 9000, 'VB-CABLE yang baru dipasang tidak ketahuan');
    expect(/VB-CABLE sudah terpasang\. Sekarang nyalakan mikrofonnya\./.test(await L.text('#lendNote')) && /pilih mikrofon CABLE Output/.test(await L.text()) && await visible(page, '#lendCamGet'), 'sesudah VB-CABLE terpasang: ' + await L.text());
    for (const [m, text] of [[{ mic: 'speaker', self: true }, /menjadi speaker utama PC itu, jadi lawan bicaramu ikut mendengar suara PC itu, dan kamu mendengar suaramu sendiri/], [{ mic: 'speaker', self: false }, /jadi lawan bicaramu ikut mendengar suara PC itu\. Pilih speaker lain/],
      [{ mic: 'only', self: true }, /juga suara lawan bicaramu, ikut masuk ke mikrofon ini, dan kamu mendengar suaramu sendiri/], [{ mic: 'only', self: false }, /ikut masuk ke mikrofon ini\. Colokkan speaker/], [{ mic: 'failed' }, /Kabel suara virtual di PC remote tidak bisa dipakai/], [{ cam: 'busy' }, /Matikan Virtual Camera di sana dulu/], [{ cam: 'failed' }, /Kamera virtual di PC remote tidak bisa dipakai/]]) {
      await state(m);
      await must(page, async () => text.test(await L.text()), 3000, JSON.stringify(m));
      expect(await visible(page, '#lendMicFix') === (m.mic === 'speaker') && await page.isDisabled('#lendMic') === false, 'jalan ke setelan suara: ' + JSON.stringify(m));
    }
    await state({ mic: 'speaker' });
    await must(page, () => visible(page, '#lendMicFix'));
    if (process.env.BD_SHOT_DIR) await page.screenshot({ path: path.join(process.env.BD_SHOT_DIR, 'mickam-speaker.png') });
    await page.click('#lendMicFix');
    expect(await page.evaluate(() => window.__pcs[0].dcs.ctrl.sent.filter((m) => m.t === 'launch').pop().target) === 'ms-settings:sound', 'setelan suara PC remote tidak dibuka');
    await state({ mic: 'ready', cam: 'ready', use: 'other' });
    await must(page, async () => /Perangkat lain sedang meminjamkan/.test(await L.text()) && await page.isDisabled('#lendMic') && await page.isDisabled('#lendCam'));
    // perangkat lain mendahului sesaat sebelum sakelarnya ditekan
    await state({ use: '' });
    await L.host(() => { window.__lend.refuse = 'other'; });
    await must(page, async () => !(await page.isDisabled('#lendMic')));
    await page.click('#lendMic');
    await must(page, async () => (await L.sent('on')).length === 1 && /Perangkat lain sedang meminjamkan/.test(await L.text()) && (await L.toggled('#lendMic')) === 'false');
    expect(await L.lit() === '', 'mikrofon tetap terbuka sesudah ditolak PC remote');
    // berhenti dari sana selagi panelnya tertutup
    for (const [why, text] of [['failed', /tidak bisa memakai mikrofon/], ['ended', /berhenti memakai mikrofon/], ['view', /hanya mengizinkan melihat/]]) {
      await L.host(() => { window.__lend.refuse = ''; });
      if (!(await visible(page, '#lend'))) await L.open();
      await must(page, async () => !(await page.isDisabled('#lendMic')));
      await page.click('#lendMic'); await L.pieces(2, why);
      await page.click('#lendClose');
      expect(await visible(page, '#lendSign') && await L.lit() === 'audio', 'menutup panel mematikan mikrofonnya');
      await L.host((w) => { const l = window.__lend.cur(); l.pc.close(); window.__lend.say({ a: 'off', id: l.id, why: w }); }, why);
      await must(page, async () => text.test(await page.textContent('#toast')) && (await L.lit()) === '' && !(await visible(page, '#lendSign')), 4000, why);
    }
  },

  async 'mikrofon & kamera: kameranya dipasang di PC remote dari sini, ditolak, lalu berhasil'(ctx) {
    const L = await openLend(ctx), { page } = L;
    const state = (m) => L.host((x) => { Object.assign(window.__lend.state, x); window.__lend.tell(); }, m);
    await L.host(() => { Object.assign(window.__lend.state, { cam: 'missing', add: true }); });
    await L.open();
    await must(page, async () => await visible(page, '#lendCamAdd') && /FarGrip di sana membawanya/.test(await L.text()));
    expect(!(await visible(page, '#lendCamGet')) && await page.isDisabled('#lendCam') && !(await page.isDisabled('#lendMic')), 'panelnya masih menyuruh memasang OBS Studio: ' + await L.text());
    if (process.env.BD_SHOT_DIR) await page.screenshot({ path: path.join(process.env.BD_SHOT_DIR, 'mickam-pasang.png') });
    await page.click('#lendCamAdd');
    await state({ cam: 'adding' });
    await must(page, async () => (await L.sent('add')).length === 1 && /menanyakan izin Administrator\. Pilih Yes di layarnya\. Kalau .*berkedip di taskbar/.test(await L.text()) && !(await visible(page, '#lendCamAdd')) && await page.isDisabled('#lendCam'));
    await L.host(() => window.__lend.say({ a: 'added', why: 'denied' }));
    await state({ cam: 'missing' });
    await must(page, async () => /Izin Administrator di PC remote ditolak/.test(await L.text('#lendNote')) && await visible(page, '#lendCamAdd'));
    await page.click('#lendCamAdd');
    expect(!(await L.text('#lendNote')), 'keluhan lamanya tertinggal: ' + await L.text('#lendNote'));
    await L.host(() => window.__lend.say({ a: 'added', why: 'failed' }));
    await must(page, async () => /tidak bisa dipasang di PC remote/.test(await L.text('#lendNote')));
    await page.click('#lendCamAdd');
    await state({ cam: 'adding' });
    await must(page, async () => /menanyakan izin/.test(await L.text()));
    await state({ cam: 'ready' });
    await must(page, async () => /sudah terpasang\. Sekarang nyalakan kameranya\./.test(await L.text('#lendNote')) && !(await page.isDisabled('#lendCam')));
    await page.click('#lendCam');
    await L.picture('kamera yang baru dipasang');
  },

  async 'mikrofon & kamera: kabel yang dibisukan di PC remote disebutkan, juga selagi panelnya tertutup'(ctx) {
    const L = await openLend(ctx), { page } = L;
    const state = (m) => L.host((x) => { Object.assign(window.__lend.state, x); window.__lend.tell(); }, m);
    await L.open(); await must(page, async () => !(await page.isDisabled('#lendMic')));
    await page.click('#lendMic');
    await L.pieces(2, 'mikrofon');
    await state({ quiet: 'denied' });
    await must(page, async () => /melarang program memakai mikrofon, jadi suaramu tidak terdengar di sana\. Izinkan di Settings › Privacy & security › Microphone/.test(await L.text()));
    await page.click('#lendMicFix');
    expect(await page.evaluate(() => window.__pcs[0].dcs.ctrl.sent.filter((m) => m.t === 'launch').pop().target) === 'ms-settings:privacy-microphone', 'izin mikrofon PC remote tidak dibuka');
    await state({ quiet: 'muted' });
    await must(page, async () => /dibisukan di PC itu, jadi suaramu tidak terdengar di sana\. Nyalakan lagi suaranya di Settings › System › Sound di PC itu/.test(await L.text()) && await visible(page, '#lendMicFix'));
    await page.evaluate(() => document.querySelector('#secMute').click()); // FarGrip sendiri yang membisukannya
    await state({ quiet: 'muted' });
    await must(page, async () => /tidak terdengar di sana\. Matikan Bisukan PC remote di Pusat Kontrol/.test(await L.text()) && !(await visible(page, '#lendMicFix')));
    await page.evaluate(() => document.querySelector('#secMute').click());
    await state({ quiet: '' });
    await must(page, async () => !/dibisukan/.test(await L.text()) && !(await visible(page, '#lendMicFix')));
    await page.click('#lendClose');
    await state({ quiet: 'muted' });
    await must(page, async () => /suaramu tidak terdengar di sana/.test(await page.textContent('#toast')));
  },

  async 'mikrofon & kamera: sesi tidak diputus otomatis selama dipinjamkan'(ctx) {
    const L = await openLend(ctx, { storage: { 'bd.cc': '{"idle":5}' } }), { page } = L;
    await L.open(); await must(page, async () => !(await page.isDisabled('#lendMic')));
    await page.click('#lendMic');
    await L.pieces(2, 'mikrofon');
    const quietFor = (min) => page.evaluate((m) => { S.lastIn = Date.now() - m * 60000; idleCheck(); return S.connected; }, min);
    expect(await quietFor(30), 'sesinya diputus selagi orangnya bicara');
    await page.click('#lendMic');
    await must(page, async () => (await L.lit()) === '');
    expect(await quietFor(4) && !(await quietFor(6)), 'sesudah dimatikan, hitungan diamnya tidak jalan lagi');
  },

  async 'mikrofon & kamera: izin ditolak, tidak ada, tercabut, dibisukan, dan PC ini sedang dikendalikan'(ctx) {
    const L = await openLend(ctx), { page, st } = L;
    await L.open(); await must(page, async () => !(await page.isDisabled('#lendMic')));
    const fails = async (kind, name, text) => {
      await page.evaluate(([k, n]) => { window.__deny[k] = n; }, [kind, name]);
      const sw = kind === 'mic' ? '#lendMic' : '#lendCam';
      await page.click(sw);
      await must(page, async () => text.test(await L.text('#lendNote')) && (await L.toggled(sw)) === 'false', 4000, kind + ' ' + name);
      await page.evaluate((k) => { window.__deny[k] = ''; }, kind);
    };
    await fails('mic', 'NotFoundError', /^Tidak ada mikrofon di perangkat ini\.$/); await fails('cam', 'NotFoundError', /^Tidak ada kamera/);
    await fails('mic', 'NotAllowedError', /Settings › Privacy & security › Microphone/); await fails('cam', 'NotAllowedError', /› Camera di Windows/);
    await fails('mic', 'NotReadableError', /mungkin sedang dipakai program lain/); await fails('cam', 'NotReadableError', /mungkin sedang dipakai program lain/);
    st.local.sessions = 1;
    await fails('mic', 'NotAllowedError', /^PC ini sedang dikendalikan dari jauh, jadi mikrofon dan kameranya tidak bisa dipinjamkan\.$/);
    expect(!(await L.sent('on')).length, 'PC remote dikabari padahal tidak ada yang menyala');
    st.local.sessions = 0;
    await page.click('#lendMic'); await page.click('#lendCam');
    await L.pieces(3, 'mikrofon'); await L.picture('kamera');
    await must(page, async () => /Yang dipakai: \S+/.test(await L.text('#lendMicUse')) && /Yang dipakai: \S+/.test(await L.text('#lendCamUse')));
    // dibisukan perangkatnya sendiri (telepon masuk di HP): tidak hening tanpa penjelasan
    await page.evaluate(() => { const t = window.__tracks.filter((x) => x.kind === 'audio').pop(); Object.defineProperty(t, 'muted', { configurable: true, value: true }); t.dispatchEvent(new Event('mute')); });
    await must(page, async () => /Mikrofonnya sedang dibisukan oleh perangkat ini/.test(await L.text('#lendMicUse')));
    await L.quiet('mikrofon yang dibisukan');
    await page.evaluate(() => { const t = window.__tracks.filter((x) => x.kind === 'audio').pop(); delete t.muted; t.dispatchEvent(new Event('unmute')); });
    await L.pieces(3, 'sesudah tidak dibisukan');
    // memilih mikrofon lain; yang ditolak tidak mematikan yang sedang jalan
    await must(page, () => page.evaluate(() => document.querySelector('#lendMicDev').options.length > 2));
    const ids = await page.evaluate(() => [...document.querySelector('#lendMicDev').options].map((o) => [o.value, o.textContent]));
    expect(!(await page.evaluate(() => document.querySelector('#lendMicDev').checkVisibility())), 'pilihan perangkat tidak ringkas');
    await page.click('#lendMore summary');
    await page.selectOption('#lendMicDev', ids[2][0]);
    await must(page, async () => (await L.text('#lendMicUse')).includes(ids[2][1]));
    await L.pieces(3, 'mikrofon yang dipilih');
    expect(await L.lit() === 'audio,video' && await page.evaluate((x) => JSON.parse(localStorage.getItem('bd.lendDev')).mic === x, ids[2][0]), 'mikrofon lama masih terbuka, atau pilihannya tidak diingat: ' + await L.lit());
    st.local.sessions = 1;
    await page.evaluate(() => { window.__deny.mic = 'NotAllowedError'; });
    await page.selectOption('#lendMicDev', ids[1][0]);
    await must(page, async () => /sedang dikendalikan dari jauh/.test(await L.text('#lendNote')));
    await L.pieces(3, 'mikrofon yang sudah jalan'); // tetap dipinjamkan
    // yang dipilih tidak ada lagi: yang bawaan dibuka, dan panelnya menulis yang mana
    st.local.sessions = 0;
    await page.click('#lendMic'); await page.evaluate(() => { window.__deny.mic = ''; localStorage.setItem('bd.lendDev', JSON.stringify({ mic: 'sudah-dibuang' })); });
    await page.click('#lendMic');
    await must(page, async () => (await L.text('#lendMicUse')).includes('Yang dipakai: ' + 'Fake Default'));
    await L.pieces(3, 'mikrofon bawaan');
    // tercabut: berhenti dengan penjelasan, tidak diganti diam-diam
    await page.click('#lendClose');
    const asked = await page.evaluate(() => window.__asked.length);
    await page.evaluate(() => { const t = window.__tracks.filter((x) => x.kind === 'audio' && x.readyState === 'live').pop(); t.stop(); t.dispatchEvent(new Event('ended')); });
    await must(page, async () => /Mikrofonnya tercabut/.test(await page.textContent('#toast')) && (await L.sent('set')).some((m) => !m.mic && m.cam));
    expect(await page.evaluate(() => window.__asked.length) === asked && await L.lit() === 'video', 'mikrofon lain dibuka tanpa diminta');
    await L.picture('kamera tetap jalan');
  },

  async 'mikrofon & kamera: sesi putus, percobaan pertama gagal, lalu kembali sendiri'(ctx) {
    const L = await openLend(ctx), { page } = L;
    const pcs = () => page.evaluate(() => window.__pcs.length);
    const lose = async () => { // jaringannya putus, dan percobaan pertama tidak sampai ke mana-mana
      const n = await pcs(), w = await page.evaluate(() => { window.__dead = ['']; return window.__ws.length; });
      await failPc(page);
      await must(page, () => page.evaluate((x) => window.__ws.length > x, w), 8000);
      await page.waitForTimeout(300);
      return n;
    };
    const back = async (n) => { await page.evaluate(() => { window.__dead = []; }); await must(page, async () => (await pcs()) > n, 15000); await L.ready(); };
    await L.open(); await must(page, async () => !(await page.isDisabled('#lendMic')));
    await page.click('#lendMic'); await page.click('#lendCam');
    await L.pieces(3, 'awal'); await L.picture('awal');
    let n = await lose();
    expect(await visible(page, '#lend') && await L.lit() === 'audio,video' && await visible(page, '#lendSign') && await L.toggled('#lendMic') === 'true', 'peminjamannya berakhir di percobaan pertama yang gagal: ' + await L.lit());
    await back(n);
    await must(page, async () => (await L.sent('on')).length === 2);
    await L.pieces(3, 'sesudah kembali'); await L.picture('sesudah kembali');
    const on = await L.sent('on');
    expect(on[0].id !== on[1].id && on[1].mic && on[1].cam && !(await L.sent('off')).length, 'sambungan baru: ' + JSON.stringify(on.map((m) => [m.id, m.mic, m.cam])));
    // dimatikan selagi putus: PC itu dikabari begitu sesinya kembali, tanpa sambungan baru
    n = await lose();
    await page.click('#lendMic'); await page.click('#lendCam');
    expect(await L.lit() === '' && !(await visible(page, '#lendSign')), 'perangkatnya masih terbuka: ' + await L.lit());
    await back(n);
    await must(page, async () => (await L.sent('off')).length === 1);
    expect((await L.sent('off'))[0].id === on[1].id && (await L.sent('on')).length === 2, 'kabar sesudah kembali: ' + JSON.stringify(await L.sent('off')));
    // PC itu kembali tanpa kemampuan ini (FarGrip-nya belum dibuka lagi): berhenti dengan penjelasan
    await must(page, async () => !(await page.isDisabled('#lendMic')));
    await page.click('#lendMic'); await L.pieces(2, 'sebelum putus lagi');
    n = await lose();
    L.info.caps = ['secure'];
    await back(n);
    await must(page, async () => (await L.lit()) === '' && /tidak lagi menerima mikrofon/.test(await page.textContent('#toast')) && !(await visible(page, '#lend')));
  },

  async 'mikrofon & kamera: PC remote tidak menjawab, dicoba lagi lalu berhenti'(ctx) {
    const L = await openLend(ctx, { session: { clock: true } }), { page } = L;
    await L.host(() => { window.__lend.deaf = true; });
    await L.open(); await must(page, async () => !(await page.isDisabled('#lendMic')));
    await page.click('#lendMic');
    await must(page, async () => (await L.sent('on')).length === 1);
    for (let i = 2; i <= 4; i++) { await advance(page, 20000 + 1000 * i); await must(page, async () => (await L.sent('on')).length === i, 5000, 'percobaan ' + i); }
    expect(new Set((await L.sent('on')).map((m) => m.id)).size === 4 && await L.lit() === 'audio', 'nomor sambungannya dipakai lagi');
    await advance(page, 21000);
    await must(page, async () => /tidak bisa tersambung ke PC remote/.test(await L.text('#lendNote')) && (await L.lit()) === '' && (await L.sent('off')).length === 1);
    expect(await page.evaluate(() => S.connected), 'sesinya ikut berakhir');
  },

  async 'mikrofon & kamera: sambungan yang selalu langsung diputus dari sana tidak dicoba selamanya'(ctx) {
    const L = await openLend(ctx), { page } = L;
    await L.host(() => { window.__lend.fickle = true; });
    await L.open(); await must(page, async () => !(await page.isDisabled('#lendMic')));
    await page.click('#lendMic');
    await must(page, async () => /tidak bisa tersambung ke PC remote/.test(await L.text('#lendNote')) && (await L.lit()) === '', 25000);
    expect((await L.sent('on')).length === 4 && (await L.sent('off')).length === 1, 'dicoba ' + (await L.sent('on')).length + ' kali');
  },

  async 'mikrofon & kamera: PC versi lama, FarGrip belum dibuka di sana, hanya melihat, dan browser tanpa https'(ctx) {
    for (const [host, text] of [[{ caps: ['privacy', 'fs'] }, /versi lama, jadi mikrofon dan kamera belum bisa dipakai di sana/], [{ caps: ['secure'], system: true }, /belum dibuka oleh pengguna Windows-nya.*Masuk ke Windows/]]) {
      const { page, sent, open } = await openLend(ctx, { host });
      await open();
      expect(text.test(await page.textContent('#toast')) && !(await visible(page, '#lend')), 'penjelasan: ' + await page.textContent('#toast'));
      await page.evaluate(() => bdLend.down(false));
      expect(!(await sent('look')).length && !(await sent('off')).length && !(await page.evaluate(() => window.__asked.length)), 'PC versi lama dikirimi pesan yang tidak dikenalnya');
    }
    const v = await openLend(ctx, { host: { viewOnly: true } });
    await v.open();
    await must(v.page, async () => /hanya mengizinkan melihat, jadi mikrofon dan kamera tidak bisa dipinjamkan/.test(await v.text('#lendNote')));
    expect(await v.page.isDisabled('#lendMic') && await v.page.isDisabled('#lendCam'), 'sesi lihat saja bisa meminjamkan');
    // sesi yang menjadi lihat saja
    const w = await openLend(ctx);
    await w.open(); await must(w.page, async () => !(await w.page.isDisabled('#lendMic')));
    await w.page.click('#lendMic'); await w.pieces(2, 'sebelum lihat saja');
    await w.page.evaluate((i) => window.__pcs[0].dcs.ctrl.push({ ...i, viewOnly: true }), w.info);
    await must(w.page, async () => (await w.lit()) === '' && /hanya mengizinkan melihat/.test(await w.text('#lendNote')));

    const h = await openLend(phone(ctx), { http: true });
    await h.open();
    expect(/hanya memberi mikrofon dan kamera di alamat https/.test(await h.page.textContent('#toast')) && !(await visible(h.page, '#lend')) && !(await h.sent('look')).length, 'browser tanpa https: ' + await h.page.textContent('#toast'));
    const p = await openLend(phone(ctx));
    await p.open(); await must(p.page, async () => !(await p.page.isDisabled('#lendMic')));
    await p.page.evaluate(() => { window.__deny.mic = 'NotAllowedError'; });
    await p.page.click('#lendMic');
    await must(p.page, async () => /Izinkan lewat ikon di sebelah alamatnya/.test(await p.text('#lendNote')));
    await p.page.evaluate(() => { window.__deny.mic = ''; });
    await p.page.click('#lendMic'); await p.page.click('#lendCam');
    await p.pieces(3, 'HP'); await p.picture('HP');
    const r = await p.page.locator('#lend').boundingBox();
    expect(r.x >= 0 && r.x + r.width <= 390 && r.y >= 0 && r.y + r.height <= 844 && !(await visible(p.page, '#ccBtn')), 'panel di HP: ' + JSON.stringify(r));
    if (process.env.BD_SHOT_DIR) await p.page.screenshot({ path: path.join(process.env.BD_SHOT_DIR, 'mickam-hp.png') });
  },

  async 'mikrofon & kamera: keyboard, kontras, dan ukuran jendela'(ctx) {
    const L = await openLend(ctx), { page } = L;
    await L.open();
    expect(await page.evaluate(() => document.activeElement.id) === 'lend' && !(await visible(page, '#ccMenu')), 'panelnya tidak mendapat keyboard, atau menunya masih terbuka');
    await must(page, async () => !(await page.isDisabled('#lendMic')));
    const keys = () => page.evaluate(() => window.__pcs[0].dcs.input.sent.filter((m) => m[0] === 'k').length), n = await keys();
    await page.keyboard.press('Tab'); await page.keyboard.press('Tab');
    expect(await page.evaluate(() => document.activeElement.id) === 'lendMic', 'Tab tidak sampai ke sakelar mikrofon');
    await page.keyboard.press('Space');
    await must(page, async () => (await L.toggled('#lendMic')) === 'true' && (await L.lit()) === 'audio');
    await page.click('#lendCam'); await must(page, () => page.evaluate(() => document.querySelector('#lendOwn').videoWidth > 0));
    expect(await keys() === n, 'ketikan di panel sampai ke PC remote');
    for (const s of [{ width: 1200, height: 780 }, { width: 800, height: 520 }, { width: 427, height: 320 }]) { // 150% di layar kecil
      await page.setViewportSize(s);
      const r = await page.locator('#lend').boundingBox(), bar = await page.evaluate(() => { const e = document.querySelector('#bar'); return e.scrollWidth - e.clientWidth; });
      expect(r.x >= 0 && r.y >= 40 && r.x + r.width <= s.width && r.y + r.height <= s.height && bar <= 0, JSON.stringify([s, r, bar]));
      expect(await visible(page, '#lendSign'), 'tandanya hilang dari bar');
      if (process.env.BD_SHOT_DIR) await page.screenshot({ path: path.join(process.env.BD_SHOT_DIR, 'mickam-' + s.width + '.png') });
    }
    await page.setViewportSize({ width: 1200, height: 780 });
    const bad = (await contrastIssues(page, '#lend', 4.5)).concat(await contrastIssues(page, '#bar', 4.5));
    expect(!bad.length, 'kontras: ' + bad.join('; '));
    await page.locator('#lendMic').focus(); await page.keyboard.press('Escape');
    expect(!(await visible(page, '#lend')) && await page.evaluate(() => document.activeElement.id) === 'stage' && await L.lit() === 'audio,video', 'Esc tidak menutup panelnya saja');
    await page.keyboard.press('KeyA');
    expect(await keys() > n, 'sesudah panel tertutup ketikan tidak sampai ke PC remote');
    await page.click('#lendSign');
    expect(await visible(page, '#lend'), 'tanda di bar tidak membuka panelnya');
  },

  async 'sambung: dialog password PC lain tetap jalan'(ctx) {
    const st = baseState();
    st.acct = { loggedIn: true, email: 'gilang@contoh.id', hasKey: false }; // daftar butuh akun; tanpa kunci akun = jalur password
    const { page } = await ctx.open(st);
    await page.click('#preview');
    expect(await visible(page, '#pwModal'), 'dialog password PC tidak terbuka');
    await page.fill('#pwInput', 'rahasia-kantor');
    await page.click('#pwForm button[type=submit]');
    await page.waitForTimeout(200);
    const open = (await posts(page)).filter((m) => m && m.cmd === 'openSession');
    expect(open.length === 1 && open[0].id === '444555666' && open[0].password === 'rahasia-kantor', 'sambungan tidak dibuka dengan benar: ' + JSON.stringify(open));
  },
};

// Jalankan sekumpulan skenario (juga dipakai tests/ui/i18n.js); argumen pertama perintah = saringan nama
async function run(scenarios) {
  const filter = process.argv[2] || '';
  // perangkat tiruan untuk skenario Mikrofon & kamera; halaman lain tidak pernah memintanya
  const browser = await chromium.launch({ args: ['--use-fake-device-for-media-stream', '--use-fake-ui-for-media-stream'] });
  let failed = 0, ran = 0;
  for (const [name, fn] of Object.entries(scenarios)) {
    if (filter && !name.includes(filter)) continue;
    ran++;
    const apps = [];
    const ctx = {
      browser,
      open: async (state, before, query) => { const a = await openApp(browser, state, query || '?app=1', before); apps.push(a); return a; },
    };
    try {
      await fn(ctx);
      const errs = apps.flatMap((a) => a.errors);
      if (errs.length) throw new Error('galat JS di halaman: ' + errs.join(' | '));
      const tokless = apps.filter((a) => !a.state.noToken).flatMap((a) => a.state.tokless || []);
      if (tokless.length) throw new Error('permintaan API lokal tanpa token: ' + [...new Set(tokless)].join(', '));
      console.log('ok    ' + name);
    } catch (e) {
      failed++;
      console.log('GAGAL ' + name + '\n      ' + e.message);
    } finally {
      for (const a of apps) await a.close();
    }
  }
  await browser.close();
  if (!ran) { console.log('tidak ada skenario yang cocok dengan "' + filter + '"'); process.exit(1); }
  process.exit(failed ? 1 : 0);
}

module.exports = {
  run, WEB, baseState, openApp, openSession, openTouch, openGoogle, G_FLOW, G_TICKET, openLend, openWake, fakePrep, phone, mockService, fakeLocalFS, fakeFeedback, fakeAdminHub, pngOf,
  relays, posts, stored, privSent, hostInfo, sessionUp, dialing, inAcct, fmIdle, visible, waitFor, settled, reload, advance,
  watchToasts, contrastIssues, barClash, expect,
};
if (require.main === module) run(SCENARIOS);

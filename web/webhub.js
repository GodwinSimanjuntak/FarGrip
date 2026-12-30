'use strict';
// Situs hub di browser / HP: dasbor yang sama dengan aplikasi (shell.js), tanpa bagian yang hanya ada di PC Windows.
// Di aplikasi, dasbor bertanya ke layanan lokal (/api/local/..., account_windows.go). Di sini permintaan yang sama
// dijawab berkas ini: akun, daftar PC, wallpaper, dan Wake-on-LAN langsung ke hub (/api/account/...); sisanya "tidak ada".
//
// Password akun tidak pernah dikirim ke hub: hub hanya menerima "auth" (acctauth.js). Kunci perangkat, turunan lain
// dari password itu, tetap di browser ini. Token + kunci disimpan di sessionStorage, atau di localStorage bila
// "Tetap masuk di perangkat ini" dicentang.
// Halaman yang disajikan PC di LAN tidak punya akun: di sana tetap halaman ID + password (#home).
(function () {
  if (APP) return;
  const KEY = 'bd.webacct';
  const readKey = (s) => {
    try { const a = JSON.parse(s.getItem(KEY) || 'null'); return a && a.email && a.token && a.key ? a : null; } catch { return null; }
  };
  let acct = readKey(sessionStorage) || readKey(localStorage), started = false, renew = 0; // renew = permintaan yang memberi token baru (masuk, ganti password) sedang ditunggu
  const walls = {}; // id PC → alamat blob wallpaper-nya ('' = sedang dimuat, null = tidak ada)

  // alamatnya mengikuti keadaan: /login sebelum masuk, /app sesudahnya ("/" di hub = halaman depan, situs.go)
  const place = () => { if (/^\/(login|app)$/.test(location.pathname)) history.replaceState(null, '', (acct ? '/app' : '/login') + location.search + location.hash); };

  function store(a, keep) {
    sessionStorage.removeItem(KEY); localStorage.removeItem(KEY);
    for (const id of Object.keys(walls)) { if (walls[id]) URL.revokeObjectURL(walls[id]); delete walls[id]; }
    acct = a;
    if (a) (keep ? localStorage : sessionStorage).setItem(KEY, JSON.stringify(a));
    place();
  }
  const api = (path, body, token) => fetch('/api/account/' + path, {
    method: body ? 'POST' : 'GET', cache: 'no-store',
    headers: Object.assign({ 'Content-Type': 'application/json' }, token ? { Authorization: 'Bearer ' + token } : {}), // i18n-ok: header HTTP
    body: body ? JSON.stringify(body) : undefined,
  });
  const json = (v, status) => new Response(JSON.stringify(v), { status: status || 200, headers: { 'Content-Type': 'application/json' } });
  const state = () => ({ loggedIn: !!acct, email: acct ? acct.email : '', hasKey: !!acct });
  // token tidak berlaku lagi (password diganti di perangkat lain, kedaluwarsa); tok = token yang dipakai permintaan itu
  function expired(tok) {
    if (!acct || acct.token !== tok || renew) return; // password diganti di sini: hub menolak token lama sebelum yang baru sampai
    store(null);
    if (started) window.shell.webExpired();
  }

  async function account(b) {
    if (b.action === 'pakew') return { w: acct ? BDPake.w('acct', b.id, acct.key) : '' }; // w khusus ID itu
    if (b.action === 'logout') {
      const tok = acct && acct.token;
      store(null);
      if (tok) api('logout', {}, tok).catch(() => { /* keluar di perangkat ini tetap jalan */ });
      return state();
    }
    const email = String(b.email || (acct && acct.email) || '').trim().toLowerCase();
    const next = b.action === 'password' || b.action === 'forgot' ? b.new : b.password; // password setelah permintaan ini
    const body = {};
    if (b.action === 'login' || b.action === 'register') { body.email = email; body.password = await BDAcctAuth.auth(email, b.password); }
    else if (b.action === 'password') { body.password = await BDAcctAuth.auth(email, b.password); body.new = await BDAcctAuth.auth(email, b.new); }
    else if (b.action === 'forgot') { body.email = email; body.code = b.code || ''; if (b.code) body.new = await BDAcctAuth.auth(email, b.new); }
    else return { error: tr('Tidak tersedia di browser') };
    let r, j;
    renew++;
    try { r = await api(b.action, body, acct && acct.token); j = await r.json(); } catch { return { error: REASONS['no-hub'] }; } finally { renew--; }
    if (!r.ok) return { error: (j && j.error) || tr('Server menolak permintaan ({status})', { status: r.status }) };
    if (!j.token) return j; // kode lupa password terkirim
    const keep = b.action === 'password' ? !!readKey(localStorage) : $('#authKeep').checked;
    store({ email: j.email, token: j.token, key: await BDAcctAuth.device(j.email, next) }, keep);
    return state();
  }

  // data HP yang ikut laporan: aplikasi dan HP-nya, dari halaman mana, akun, dan ringkasan sesinya bila ada
  const SESS = { via: 'sesi jalur', rtt: 'sesi rtt', fps: 'sesi fps', kbps: 'sesi bitrate', enc: 'sesi encoder PC itu', ver: 'sesi versi PC itu', res: 'sesi resolusi' }; // i18n-ok: nama yang sama dengan diag_windows.go
  function phone(from, session) {
    const sys = { ...JSON.parse(DROID.sys()), asal: from || 'dasbor' }; // i18n-ok: isi laporan
    if (acct) sys.akun = acct.email;
    for (const [k, v] of Object.entries(session || {})) if (SESS[k] && v) sys[SESS[k]] = v;
    return sys;
  }
  async function feedback(b) {
    const out = { kind: b.kind, text: b.text, contact: b.contact, sys: phone(b.from, b.session), log: b.includeLog ? DROID.log() : '', images: b.images };
    const r = await fetch('/api/feedback', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(out) }).catch(() => null); // i18n-ok: header HTTP
    if (!r) return json({ error: REASONS['no-hub'] }, 502);
    return json(await r.json().catch(() => null), r.status);
  }

  window.BDWeb = {
    // pengganti layanan lokal; dipanggil localFetch (app.js)
    async fetch(url, opts) {
      const u = new URL(url, location.href), body = typeof opts.body === 'string' && opts.body ? JSON.parse(opts.body) : null;
      const tok = acct && acct.token;
      switch (u.pathname) {
        case '/api/local/account':
          if (body) return json(await account(body));
          if (tok && u.searchParams.has('check')) { const r = await api('me', null, tok).catch(() => null); if (r && r.status === 401) expired(tok); }
          return json(state());
        case '/api/local/account/devices': {
          if (!tok) return json({ devices: [] });
          const r = await api('devices', body, tok);
          if (r.status === 401) { expired(tok); return json({ devices: [] }); }
          return r;
        }
        case '/api/local/wol': { // browser tidak bisa mengirim sinyalnya sendiri: selalu lewat penjaga (wolhub.go)
          const r = body.check ? await api('wake?id=' + encodeURIComponent(body.id), null, tok) : await api('wake', { id: body.id }, tok);
          const j = await r.json();
          if (!r.ok) return json(j, r.status);
          if (!j.relayed) return json({ error: body.check ? tr('Tidak ada penjaga yang menyala di jaringan PC itu. Penjaga = PC FarGrip lain di akunmu dengan "Bantu menyalakan PC lain" aktif di Pengaturan › Umum, atau perangkat Linux yang dipasangkan di sana. Nyalakan satu dulu di jaringan PC itu.')
            : tr('Penjaganya tidak memastikan sudah mengirim sinyalnya, mungkin baru saja mati. Coba lagi sebentar lagi.') });
          return json({ net: j.net, relays: j.relays, guards: j.guards, relayed: j.relayed, here: false, local: 0 });
        }
        case '/api/local/feedback': // Lapor bug / saran, di aplikasi Android (di Windows lewat diag_windows.go)
          if (!DROID) break;
          return body ? feedback(body) : json({ sys: phone(u.searchParams.get('from'), JSON.parse(u.searchParams.get('s') || 'null')), log: DROID.log(), hub: location.origin, hubError: '' });
      }
      return json(null, 404);
    },
    // alamat gambar wallpaper PC akun: <img> tidak bisa membawa token, jadi diunduh dulu; done dipanggil saat siap
    wall(id, done) {
      if (id in walls || !acct) return id in walls ? walls[id] : '';
      walls[id] = '';
      const tok = acct.token;
      fetch('/api/account/wallpaper?id=' + encodeURIComponent(id), { headers: { Authorization: 'Bearer ' + tok } }) // i18n-ok: header HTTP
        .then((r) => (r.ok ? r.blob() : null))
        .then((b) => { if (acct && acct.token === tok) { walls[id] = b ? URL.createObjectURL(b) : null; done(); } })
        .catch(() => { delete walls[id]; });
      return '';
    },
  };

  function start() {
    if (started) return;
    started = true;
    WEB = true;
    document.body.classList.add('web');
    place();
    startShell();
  }
  // Tab yang dibiarkan terbuka memakai kode lama terus: muat ulang sendiri begitu hub menyajikan versi web lain, asal
  // tidak sedang menyambung, mengetik, atau membuka dialog. Sesi login tetap ada (sessionStorage).
  let built = '';
  async function fresh() {
    if (document.hidden) return;
    let v = '';
    try { v = (await (await fetch('/api/version', { cache: 'no-store' })).json()).web || ''; } catch { return; }
    if (!v || v === built) return;
    if (!built) { built = v; return; }
    const typing = [...document.querySelectorAll('input')].some((i) => i.offsetParent && i.type !== 'checkbox' && i.value);
    if (S.pc || S.connected || $('#go').disabled || typing || document.querySelector('.modal:not([hidden]):not(.page)')) return;
    location.reload();
  }
  fresh();
  setInterval(fresh, 30000);
  document.addEventListener('visibilitychange', fresh);

  const direct = rawID(location.hash.slice(1));
  if (!LANPAGE) start();
  // server tanpa akun (PC di LAN, hub lama): halaman ID + password seperti biasa
  api('me', null, acct && acct.token).then(async (r) => {
    const j = await r.json().catch(() => null);
    if (r.status === 401 || (r.ok && j && j.email)) return start();
    if (started && r.status === 404) {
      WEB = false; started = false;
      document.body.classList.remove('web');
      $('#authModal').hidden = true; $('#shell').hidden = true; $('#home').hidden = false;
      if (direct) $('#fpw').focus();
    }
  }).catch(() => { /* hub tidak terjangkau: galatnya muncul saat dipakai */ });
})();

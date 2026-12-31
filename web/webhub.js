'use strict';
// Situs hub di browser / HP: dasbor yang sama dengan aplikasi (shell.js), tanpa bagian yang hanya ada di PC Windows.
// Di aplikasi, dasbor bertanya ke layanan lokal (/api/local/..., account_windows.go). Di sini permintaan yang sama
// dijawab berkas ini: akun, daftar PC, wallpaper, dan Wake-on-LAN langsung ke hub (/api/account/...); sisanya "tidak ada".
//
// Password akun tidak pernah dikirim ke hub: hub hanya menerima "auth" (acctauth.js). Kunci perangkat, turunan lain
// dari password itu, tetap di browser ini. Token + kunci disimpan di sessionStorage, atau di localStorage bila
// "Tetap masuk di perangkat ini" dicentang.
// Halaman yang disajikan PC di LAN tidak punya akun: di sana tetap halaman ID + password (#home).
//
// Masuk lewat Google (google.go) tidak memberi kunci perangkat, karena kuncinya turunan password akun. PC lain dibuka dengan password PC
// itu, yang boleh diingat di browser ini selama akunnya masuk di sini (vault).
(function () {
  if (APP) return;
  const KEY = 'bd.webacct';
  const bare = (a) => !a.key && a.token.startsWith('g'); // didapat lewat Google saja (bareToken di google.go)
  const readKey = (s) => {
    try { const a = JSON.parse(s.getItem(KEY) || 'null'); return a && a.email && a.token && (a.key || bare(a)) ? a : null; } catch { return null; }
  };
  let acct = readKey(sessionStorage) || readKey(localStorage), started = false, renew = 0; // renew = permintaan yang memberi token baru (masuk, ganti password) sedang ditunggu
  const walls = {}; // id PC → alamat blob wallpaper-nya ('' = sedang dimuat, null = tidak ada)
  let ways = {}; // cara masuk akun ini menurut hub: google = tersambung ke Google, noPw = belum punya password akun
  let googleAt = null; // hub ini menerima masuk dengan Google (/api/version); null = belum diketahui

  // alamatnya mengikuti keadaan: /login sebelum masuk, /app sesudahnya ("/" di hub = halaman depan, situs.go)
  const place = () => { if (/^\/(login|app)$/.test(location.pathname)) history.replaceState(history.state, '', (acct ? '/app' : '/login') + location.search + location.hash); };
  window.addEventListener('popstate', () => { if (started) place(); }); // langkah sebelum masuk akun masih beralamat /login (welcome di shell.js)

  // akun tab ini tersimpan di localStorage ("Tetap masuk"); yang di sana bisa juga akun lain, dari tab lain
  const kept = () => { const a = readKey(localStorage); return !!(a && acct && a.token === acct.token); };
  function store(a, keep) {
    sessionStorage.removeItem(KEY); localStorage.removeItem(KEY);
    for (const id of Object.keys(walls)) { if (walls[id]) URL.revokeObjectURL(walls[id]); delete walls[id]; }
    if (!a) Overlay.forget();
    acct = a;
    ways = {};
    if (a) (keep ? localStorage : sessionStorage).setItem(KEY, JSON.stringify(a));
    place();
  }
  const api = (path, body, token) => fetch('/api/account/' + path, {
    method: body ? 'POST' : 'GET', cache: 'no-store',
    headers: Object.assign({ 'Content-Type': 'application/json' }, token ? { Authorization: 'Bearer ' + token } : {}), // i18n-ok: header HTTP
    body: body ? JSON.stringify(body) : undefined,
  });
  const json = (v, status) => new Response(JSON.stringify(v), { status: status || 200, headers: { 'Content-Type': 'application/json' } });
  const state = () => ({ loggedIn: !!acct, email: acct ? acct.email : '', hasKey: !!(acct && acct.key), ...(acct && bare(acct) ? { bare: true, google: true } : {}), ...ways, ...(acct && !kept() ? { brief: true } : {}) }); // brief = sampai tab ini ditutup
  const learn = (j) => { ways = { ...(j && j.google ? { google: true } : {}), ...(j && j.noPw ? { noPw: true } : {}) }; };
  // token tidak berlaku lagi (password diganti di perangkat lain, kedaluwarsa); tok = token yang dipakai permintaan itu
  function expired(tok) {
    if (!acct || acct.token !== tok || renew) return; // password diganti di sini: hub menolak token lama sebelum yang baru sampai
    const now = readKey(sessionStorage) ? null : readKey(localStorage);
    if (now && now.token !== tok) { // tab lain di browser ini sudah masuk lagi, atau memasukkan password akunnya: tab ini ikut, dan tidak menghapusnya
      acct = now; ways = {};
      if (started) window.shell.webAgain();
      return;
    }
    store(null);
    if (started) window.shell.webExpired();
  }

  // ---------- masuk dengan Google ----------
  // Rahasia permintaannya tinggal di tab ini (di aplikasi Android: di aplikasinya, yang bisa ditutup HP selagi browsernya di depan).
  // Browsernya kembali membawa tiket di belakang '#': hub hanya memberi token kepada yang memegang keduanya.
  const LEFT = 'bd.gleft'; // tab ini pernah berangkat ke Google dari situs ini (google.js)
  const TRIP = 'bd.google', TRIP_WAIT = 10 * 60000, TRIP_MAX = 30 * 60000; // googleWait dan googleLife di google.go
  const tripBox = DROID ? localStorage : sessionStorage;
  const GONE = tr('Permintaan masuk itu sudah dipakai atau kedaluwarsa. Mulai lagi dari tombol Google.');
  let landing = null; // jawaban hub sesudah browsernya kembali
  let runs = 0; // naik tiap kali permintaan dimulai atau ditinggalkan: jawaban hub yang terlambat dikenali darinya
  let trip = (() => { try { const t = JSON.parse(tripBox.getItem(TRIP) || 'null'); return t && t.flow && t.secret && Date.now() - t.at < TRIP_MAX ? t : null; } catch { return null; } })();
  function keepTrip(t) {
    trip = t;
    if (t && t.step !== 'done' && t.step !== 'fail') tripBox.setItem(TRIP, JSON.stringify(t)); else tripBox.removeItem(TRIP);
  }
  const dropTrip = () => { runs++; keepTrip(null); };
  const tripView = () => {
    if (!trip) return { step: '' };
    if (trip.step === 'wait' && Date.now() - trip.at > TRIP_MAX) keepTrip({ ...trip, step: 'fail', error: GONE });
    const { step, code, email, noPw, error, next } = trip;
    return step === 'done' ? { ...state(), step, fresh: trip.fresh } : { step, code, email, noPw, error, next };
  };
  async function tripStart(b) {
    dropTrip(); // yang sebelumnya diganti yang ini
    const run = runs;
    let r, j;
    try {
      r = await api('google/start', { app: DROID ? 'droid' : 'web', aim: b.aim || '', lang: bdLang.lang, name: DROID ? JSON.parse(DROID.sys()).hp : '' }, b.aim ? acct && acct.token : ''); // i18n-ok: kode
      j = await r.json();
    } catch { return { error: REASONS['no-hub'] }; }
    if (run !== runs) return tripView(); // dibatalkan, atau sudah masuk dengan cara lain, selagi hub ditanya
    if (!r.ok || !j.flow) return { error: (j && j.error) || tr('Server menolak permintaan ({status})', { status: r.status }) };
    const site = new URL(j.url).origin;
    if (!DROID && site !== location.origin) { location.href = site + '/login'; return { step: 'wait' }; } // alamat lama hub ini: Google hanya kembali ke alamat umumnya
    keepTrip({ flow: j.flow, secret: j.secret, code: DROID ? j.code : '', url: j.url, at: Date.now(), step: 'wait', create: !!b.create, next: b.next || '', keep: b.aim ? kept() : $('#authKeep').checked });
    if (DROID) DROID.browse(j.url); else { sessionStorage.setItem(LEFT, '1'); location.href = j.url; }
    return tripView();
  }
  // ticket = browsernya baru kembali; pw = password akun yang diketik untuk email yang sudah punya akun
  async function tripGo(pw) {
    const t = trip, had = t.step, body = { flow: t.flow, secret: t.secret, ticket: t.ticket, create: t.create ? '1' : '' };
    if (pw) body.password = await BDAcctAuth.auth(t.email, pw);
    let r, j = null;
    try { r = await api('google/finish', body); j = await r.json(); } catch { // halaman yang sedang ditutup tidak sampai ke bawah: permintaannya dilanjutkan sesudah dibuka lagi
      await new Promise((ok) => setTimeout(ok, 300));
      j = { error: REASONS['no-hub'] };
    }
    if (trip !== t) { // dibatalkan selagi ditunggu: tokennya tidak dipakai
      if (j && j.token) api('logout', {}, j.token).catch(() => { /* habis sendiri */ });
      return null;
    }
    if (r && r.ok && j.token) {
      store({ email: j.email, token: j.token, key: pw ? await BDAcctAuth.device(j.email, pw) : '' }, t.keep);
      learn({ google: true, noPw: j.noPw });
      keepTrip({ ...t, step: 'done', fresh: !!j.fresh });
    } else if (r && r.ok && j.step) keepTrip({ ...t, step: j.step, email: j.email, noPw: j.noPw });
    else {
      const error = (j && j.error) || tr('Server menolak permintaan ({status})', { status: r.status });
      if ((had === 'new' || had === 'link') && !(j && j.why)) return { error }; // masih bisa dicoba lagi
      keepTrip({ ...t, step: 'fail', error });
    }
    return null;
  }
  function land(flow, ticket) {
    if (!trip || (flow && flow !== trip.flow)) { if (!trip) trip = { step: 'fail', error: GONE }; return; }
    if (landing || trip.step === 'done') return; // tombol di browsernya ditekan dua kali
    $('#authKeep').checked = !!trip.keep; // formnya bisa tampil lagi, mis. sesudah dibatalkan di halaman Google
    keepTrip({ ...trip, ticket, step: 'busy' });
    landing = tripGo().finally(() => { landing = null; });
  }
  // aplikasi Android dibuka lagi dari browser: fargrip://google/<permintaan>/<tiket>. Yang ditutup HP selagi hub ditanya melanjutkannya.
  window.bdGoogle = () => {
    const [flow, ticket] = String(DROID.google() || '').split('/');
    if (ticket) land(flow, ticket); else if (trip && trip.step === 'busy' && !landing) land('', trip.ticket);
  };
  // password akun yang belum ada diganti bukti dari Google
  const proof = (step) => (trip && trip.step === step ? { flow: trip.flow, secret: trip.secret, ticket: trip.ticket } : null);

  async function google(b) {
    if (b.action === 'google') return tripStart(b);
    if (b.action === 'google-open' && DROID && trip && trip.step === 'wait') {
      if (Date.now() - trip.at > TRIP_WAIT) keepTrip({ ...trip, step: 'fail', error: GONE }); else DROID.browse(trip.url);
    }
    if (b.action === 'google-stop') dropTrip();
    if (b.action === 'google-state' && landing) await landing;
    if (b.action === 'google-go' && trip && (trip.step === 'new' || (trip.step === 'link' && b.password))) {
      if (b.create) trip.create = true;
      const bad = await tripGo(b.password);
      if (bad) return bad;
    }
    return tripView();
  }
  // password akun dimasukkan di perangkat yang masuk lewat Google (sejak itu perangkat ini memegang kuncinya), dan cut = Google diputus
  async function unlock(pw, cut) {
    const email = acct.email, auth = await BDAcctAuth.auth(email, pw), keep = kept(), old = acct.token;
    const bad = async (r, wrong) => ({ error: r.status === wrong ? tr('Password akun salah. Kalau lupa, pakai "Lupa password?" di bawah.') : ((await r.json().catch(() => null)) || {}).error || tr('Server menolak permintaan ({status})', { status: r.status }) });
    renew++;
    try {
      if (!acct.key) {
        const r = await api('login', { email, password: auth });
        if (!r.ok) return bad(r, 401);
        const j = await r.json();
        store({ email: j.email, token: j.token, key: await BDAcctAuth.device(email, pw), vk: acct.vk }, keep);
        learn({ google: true });
        api('logout', {}, old).catch(() => { /* yang lama habis sendiri */ });
      }
      if (cut) {
        const r = await api('google/cut', { password: auth }, acct.token);
        if (!r.ok) return bad(r, 403);
        learn(null);
      }
    } catch { return { error: REASONS['no-hub'] }; } finally { renew--; }
    return state();
  }

  // ---------- password PC yang diingat ----------
  // Pengganti DPAPI Windows (vault_windows.go): dienkripsi dengan kunci acak yang disimpan bersama akunnya, jadi tidak terbaca lagi begitu
  // akunnya keluar dari browser ini, masuknya berakhir, atau tab-nya ditutup bila "Tetap masuk" tidak dicentang.
  const hex = (b) => [...new Uint8Array(b)].map((x) => x.toString(16).padStart(2, '0')).join('');
  const unhex = (s) => Uint8Array.from(s.match(/../g) || [], (x) => parseInt(x, 16));
  async function vault({ action, items }) {
    const sub = globalThis.crypto && crypto.subtle, a = acct;
    if (!a || !sub || !Array.isArray(items)) return null;
    if (!a.vk) { // tab lain mungkin sudah membuatnya
      const same = [sessionStorage, localStorage].map(readKey).find((x) => x && x.token === a.token);
      if (same) a.vk = same.vk;
    }
    if (!a.vk) {
      if (action !== 'seal') return { items: items.map(() => '') };
      a.vk = hex(crypto.getRandomValues(new Uint8Array(32)));
      (kept() ? localStorage : sessionStorage).setItem(KEY, JSON.stringify(a));
    }
    const key = await sub.importKey('raw', unhex(a.vk), 'AES-GCM', false, ['encrypt', 'decrypt']); // i18n-ok: nama algoritma
    return { items: await Promise.all(items.map(async (x) => {
      if (action === 'seal') {
        const iv = crypto.getRandomValues(new Uint8Array(12));
        return hex(iv) + hex(await sub.encrypt({ name: 'AES-GCM', iv }, key, new TextEncoder().encode(x)));
      }
      try { return new TextDecoder().decode(await sub.decrypt({ name: 'AES-GCM', iv: unhex(x.slice(0, 24)) }, key, unhex(x.slice(24)))); } catch { return ''; } // dari kunci lain: dilupakan
    })) };
  }

  async function account(b) {
    if (b.action === 'pakew') return { w: acct && acct.key ? BDPake.w('acct', b.id, acct.key) : '' }; // w khusus ID itu
    if (/^google(-open|-state|-go|-stop)?$/.test(b.action)) return google(b);
    if (b.action === 'unlock' || b.action === 'google-cut') return acct ? unlock(b.password, b.action === 'google-cut') : { error: tr('Sesi berakhir, silakan masuk lagi') };
    if (b.action === 'logout') {
      const tok = acct && acct.token;
      store(null);
      if (tok) api('logout', {}, tok).catch(() => { /* keluar di perangkat ini tetap jalan */ });
      return state();
    }
    const email = String(b.email || (acct && acct.email) || '').trim().toLowerCase();
    const next = b.action === 'password' || b.action === 'forgot' ? b.new : b.password; // password setelah permintaan ini
    const body = {}, sure = !b.password && (b.action === 'password' || b.action === 'delete') && proof('sure');
    if (sure) { Object.assign(body, sure); if (b.new) body.new = await BDAcctAuth.auth(email, b.new); }
    else if (b.action === 'delete') body.password = await BDAcctAuth.auth(email, b.password);
    else if (b.action === 'login' || b.action === 'register') { body.email = email; body.password = await BDAcctAuth.auth(email, b.password); }
    else if (b.action === 'password') { body.password = await BDAcctAuth.auth(email, b.password); body.new = await BDAcctAuth.auth(email, b.new); }
    else if (b.action === 'forgot') {
      body.email = email;
      if (b.reset) body.reset = b.reset; else body.code = b.code || '';
      if (b.new) { body.new = await BDAcctAuth.auth(email, b.new); if (trip && trip.email === email) Object.assign(body, proof('link')); } // akun Google yang tadi mau disambungkan
    }
    else return { error: tr('Tidak tersedia di browser') };
    const check = b.action === 'forgot' && b.code && !b.new; // langkah kedua lupa password: hanya kodenya
    let r, j;
    renew++;
    try {
      r = await api(check ? 'forgot/check' : b.action, body, acct && acct.token);
      if (check && (r.status === 404 || r.status === 405)) return { later: true }; // hub sebelum 0.3.2: diperiksa bersama password barunya
      j = await r.json();
    } catch { return { error: REASONS['no-hub'] }; } finally { renew--; }
    if (!r.ok) return { error: (j && j.error) || tr('Server menolak permintaan ({status})', { status: r.status }), why: j && j.why };
    if (b.action === 'delete') { dropTrip(); store(null); return state(); }
    if (!j.token) return j; // kode lupa password terkirim, atau benar
    const keep = b.action === 'password' ? kept() : $('#authKeep').checked;
    const was = ways, vk = acct && acct.email === j.email ? acct.vk : undefined; // password baru: password PC yang diingat tetap terbaca
    store({ email: j.email, token: j.token, key: await BDAcctAuth.device(j.email, next), vk }, keep);
    learn(b.action === 'password' ? { google: was.google } : j);
    dropTrip();
    return j.cut ? { ...state(), cut: true } : state();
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
    landing: () => !!landing,
    // pengganti layanan lokal; dipanggil localFetch (app.js)
    async fetch(url, opts) {
      const u = new URL(url, location.href), body = typeof opts.body === 'string' && opts.body ? JSON.parse(opts.body) : null;
      const tok = acct && acct.token;
      switch (u.pathname) {
        case '/api/local/account':
          if (body) return json(await account(body));
          if (tok && u.searchParams.has('check')) {
            const r = await api('me', null, tok).catch(() => null);
            if (r && r.status === 401) expired(tok);
            else if (r && r.ok) { const j = await r.json().catch(() => null); if (j && acct && acct.token === tok) learn(j); }
          }
          if (u.searchParams.has('google')) { await version(); return json({ ...state(), ...(googleAt === null ? {} : { googleOn: googleAt && (!DROID || !!DROID.browse) }) }); }
          return json(state());
        case '/api/local/vault':
          return json(body && await vault(body));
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
          if (!j.relayed && ways.noPw) return json({ error: tr('Menyalakan PC dari jauh butuh password akun, dan akunmu belum punya. Buat di menu akun, lalu masukkan di semua PC.') });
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
    if (HP && !acct && !direct && !trip) Hello.open(); // sejak lukisan pertama; selebihnya diatur shell.js (welcome)
    startShell();
  }
  // Tab yang dibiarkan terbuka memakai kode lama terus: muat ulang sendiri begitu hub menyajikan versi web lain, asal
  // tidak sedang menyambung, mengetik, atau membuka dialog. Sesi login tetap ada (sessionStorage).
  let built = '';
  async function version() {
    try { const v = await (await fetch('/api/version', { cache: 'no-store' })).json(); googleAt = !!v.google; return v.web || ''; } catch { return ''; }
  }
  async function fresh() {
    if (document.hidden) return;
    const v = await version();
    if (!v || v === built) return;
    if (!built) { built = v; return; }
    const typing = [...document.querySelectorAll('input')].some((i) => i.offsetParent && i.type !== 'checkbox' && i.value);
    if (S.pc || S.connected || $('#go').disabled || typing || (window.shell && window.shell.midReset()) || document.querySelector('.modal:not([hidden]):not(.page)')) return;
    location.reload();
  }
  // Kembali dari halaman Google dengan tombol Kembali browser: halamannya hidup lagi apa adanya, dan permintaannya sudah ditinggalkan
  window.addEventListener('pageshow', (e) => { if (e.persisted && !DROID && trip && trip.step === 'wait') dropTrip(); });
  fresh();
  setInterval(fresh, 30000);
  document.addEventListener('visibilitychange', fresh);

  const back = /^#google=([0-9a-f]{64})$/.exec(location.hash), over = location.hash === '#google-habis'; // dari google.js
  if (location.hash.startsWith('#google')) history.replaceState(null, '', location.pathname + location.search); // tiketnya tidak tinggal di alamat
  if (over && !DROID) { const late = trip || !acct; keepTrip(late ? { ...trip, step: 'fail', error: GONE } : null); } // yang sudah masuk hanya mundur ke halaman Google
  else if (back && !DROID) land('', back[1]);
  else if (!DROID && trip && trip.ticket) land('', trip.ticket); // halamannya dimuat ulang di tengah jalan
  else if (!DROID) keepTrip(null); // ditinggalkan sebelum selesai
  else if (DROID.google) window.bdGoogle();
  const direct = rawID(location.hash.slice(1));
  if (!LANPAGE) start();
  // server tanpa akun (PC di LAN, hub lama): halaman ID + password seperti biasa
  api('me', null, acct && acct.token).then(async (r) => {
    const j = await r.json().catch(() => null);
    if (r.status === 401 || (r.ok && j && j.email)) return start();
    if (started && r.status === 404) {
      WEB = false; started = false;
      document.body.classList.remove('web');
      Hello.close(); $('#authModal').hidden = true; $('#shell').hidden = true; $('#home').hidden = false;
      if (direct) $('#fpw').focus();
    }
  }).catch(() => { /* hub tidak terjangkau: galatnya muncul saat dipakai */ });
})();

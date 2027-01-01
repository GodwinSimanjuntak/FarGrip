'use strict';
// FarGrip web client: signaling via WebSocket, video/audio/input via WebRTC.

const $ = (s) => document.querySelector(s);
const video = $('#video'), audio = $('#audio'), stage = $('#stage');
const APP = !!(window.chrome && window.chrome.webview);
// halaman dibuka dari alamat PC di LAN / Tailscale (bukan hub publik): kolom ID juga menerima alamat IP
const LANPAGE = /^(10\.|192\.168\.|172\.(1[6-9]|2\d|3[01])\.|100\.(6[4-9]|[7-9]\d|1[01]\d|12[0-7])\.|127\.|localhost$|\[)/.test(location.hostname);
// situs hub di browser: dasbor aplikasi (shell.js) dengan akun, dinyalakan webhub.js
let WEB = false;
if (APP) document.body.classList.add('app');
// HP / tablet: layar sentuh di browser. Transfer file satu panel, dan menu khusus PC disembunyikan
const HP = !APP && (!!window.FarGripAndroid || matchMedia('(pointer: coarse)').matches);
if (HP) document.body.classList.add('hp');
// Aplikasi Android (android/): halaman ini di WebView-nya, dan DROID jembatan ke HP itu (droid.js). HP-nya hanya mengendalikan.
const DROID = window.FarGripAndroid || null;
if (DROID) document.body.classList.add('droid');
if (!APP) document.body.classList.add('fm1'); // browser tidak bisa membuka folder PC ini: Transfer file satu panel
// jendela sesi (aplikasi): halaman ini hanya menampilkan satu sesi remote; dasbor ada di jendela utama
const SESSION = APP ? (new URLSearchParams(location.search).get('s') || '') : '';
if (SESSION) document.body.classList.add('session-win');
const post = (o) => { if (APP) window.chrome.webview.postMessage(JSON.stringify(o)); };
// Tema dasbor ke jendela Windows-nya (bingkai dan warna latar ikut; pilihannya diingat untuk pembukaan berikutnya).
// Jendela sesi selalu gelap, jadi hanya dasbor yang mengirim ini.
const postTheme = () => post({ cmd: 'theme', on: bdTheme.isDark(), text: bdTheme.pref() });
// Token API lokal (/api/local, /api/peers): hanya ada di jendela aplikasi ini, dipasang aplikasi sebelum skrip halaman
// jalan (app_windows.go). Tanpa token aplikasi menolak permintaannya: browser biasa di PC ini (mis. pengguna Windows
// lain yang membuka 127.0.0.1) diperlakukan seperti browser dari perangkat lain.
const BDT = typeof window.bdToken === 'string' ? window.bdToken : '';
const localHdr = (h) => Object.assign({ 'X-BD': '1', 'X-BD-Token': BDT }, h || {});
const localFetch = (url, opts = {}) => (WEB ? BDWeb.fetch(url, opts) : fetch(url, { ...opts, headers: localHdr(opts.headers) }));
// alamat gambar dari API lokal: <img> tidak bisa membawa header
const localURL = (u) => u + (u.includes('?') ? '&' : '?') + 'bdt=' + encodeURIComponent(BDT);

// alasan yang belum dikenal halaman ini (hub / PC versi lebih baru): kalimat, bukan kode mentah
const unknownReason = (r) => r ? tr('PC itu menolak sambungan (kode: {r}). Perbarui FarGrip di kedua perangkat.', { r }) : tr('Ditolak');
const REASONS = {
  'bad-password': tr('Password salah'),
  'pw-changed': tr('Password PC itu sudah diganti selagi sambungannya putus. Sambungkan lagi dengan password yang sekarang tampil di sana.'),
  'offline': tr('Periksa lagi ID-nya. Kalau sudah benar, PC itu sedang tidak online. Pastikan PC itu menyala, tersambung internet, dan FarGrip terbuka di sana.'),
  'rate-limit': tr('Terlalu banyak percobaan. Tunggu beberapa menit, paling lama satu jam.'),
  'host-offline': tr('PC itu terputus dari internet sebelum sesi tersambung. Coba lagi sebentar lagi.'),
  'internal': tr('PC itu gagal memulai sesi. Coba lagi; kalau terus terjadi, buka ulang FarGrip di PC itu.'),
  'no-video': tr('PC itu belum siap diremote: komponen video belum terpasang di sana. Buka FarGrip di PC itu dan pasang komponen videonya.'),
  'disabled': tr('PC itu sedang tidak menerima remote (dimatikan di Pengaturan PC tersebut)'),
  'not-yours': tr('PC itu tidak terdaftar di akun kamu, atau kamu belum masuk'),
  'acct-disabled': tr('PC itu tidak mengizinkan akses dari akun yang sama. Pakai password-nya.'),
  'id-taken': tr('ID itu sudah dipakai perangkat lain di server'),
  'full': tr('Server sedang penuh. Coba lagi nanti.'),
  'bad-action': tr('Perintah tidak dikenal oleh PC itu'),
  'denied': tr('Orang di PC itu menolak sambungan'),
  'no-answer': tr('Tidak ada yang menjawab di PC itu (permintaan sambungan kedaluwarsa)'),
  'need-approval': tr('PC itu hanya menerima sambungan yang disetujui langsung di sana, tapi sedang tidak ada yang bisa menyetujui'),
  'koneksi failed': tr('Sambungan ke PC itu terputus. Jaringan salah satu PC mungkin sedang bermasalah atau memblokir sambungan; coba lagi, atau pakai jaringan lain (mis. hotspot HP).'),
  'koneksi closed': tr('Sesi ditutup'),
  'answer tidak valid': tr('Perangkat ini tidak bisa menampilkan format video PC itu. Perbarui FarGrip di perangkat ini.'),
  'offer gagal': tr('PC itu gagal menyiapkan sesi. Coba lagi.'),
  'timeout menyambung': tr('Sambungan ke PC itu tidak terbentuk. Jaringan salah satu PC mungkin memblokirnya; coba lagi, atau pakai jaringan lain (mis. hotspot HP).'),
  'diputus dari PC ini': tr('Sesi diputus oleh orang di PC itu'),
  'diputus dari perangkat lain': tr('Sesi diambil alih perangkat lain'),
  'pc tidur': tr('PC itu masuk mode tidur, jadi sesi berakhir. Bangunkan PC itu dulu untuk menyambung lagi.'),
  'fargrip ditutup': tr('FarGrip di PC itu ditutup, jadi sesi berakhir.'),
  'pc dimatikan': tr('PC itu dimatikan, jadi sesi berakhir.'),
  'akses akun dicabut': tr('Sesi diputus: akses akun ke PC itu sudah dicabut (password akun diganti, atau PC itu keluar dari akun)'),
  'client keluar': tr('Sesi selesai'),
  'update-needed': tr('FarGrip di PC ini lebih baru dari PC itu, atau sebaliknya. Perbarui keduanya ke versi terbaru.'),
  'old-host': tr('PC itu masih memakai FarGrip versi lama. Perbarui FarGrip di sana dulu.'),
  'need-password': tr('PC itu tidak bisa disambungkan tanpa password. Isi password yang tampil di PC itu.'),
  'acct-none': tr('PC itu belum masuk akun yang sama, atau belum punya kunci akun (di PC itu: menu akun › Buat password akun baru). Pakai password-nya.'),
  'acct-bad': tr('Kunci akun di PC itu berbeda (password akun baru diganti?). Masuk ulang akun di PC itu, atau pakai password-nya.'),
  'acct-unverified': tr('Belum bisa dipastikan bahwa yang menjawab memang PC itu: FarGrip di sana versi lama, atau server FarGrip tidak bisa memastikannya. Pakai password-nya.'),
  'acct-other': tr('Sambungan dibatalkan: yang menjawab bukan PC itu, melainkan perangkat lain yang memakai ID-nya. Kalau ada perangkat yang pernah kamu keluarkan dari akun, ganti password akun sekarang.'),
  'acct-login': tr('Masuk ulang akun FarGrip di PC ini dulu supaya bisa tersambung tanpa password'),
  'acct-only': tr('PC itu hanya menerima perangkat yang masuk ke akun pemiliknya; ID + password tidak berlaku. Untuk menyambung, perangkat ini dan PC itu harus sama-sama masuk ke akun itu.'),
  'bad-request': tr('Permintaan tidak dikenali PC itu. Perbarui FarGrip di kedua PC.'),
  'no-user': tr('Belum ada yang login di PC itu, jadi terminal belum bisa dibuka. Sambungkan Remote untuk login dulu.'),
  'locked': tr('PC itu sedang terkunci, jadi terminal belum bisa dibuka. Sambungkan Remote, buka kuncinya, lalu coba lagi.'),
  'other-user': tr('Yang sedang masuk ke Windows di PC itu bukan pemilik FarGrip di sana, jadi PC itu belum bisa diremote. Coba lagi setelah orang itu keluar dari Windows.'),
  'tampered': tr('Sambungan dibatalkan: data sambungan diubah di tengah jalan. Jangan pakai server ini sampai jelas penyebabnya.'),
  'reverse': tr('PC itu sedang mengendalikan PC ini, jadi PC ini tidak bisa balik mengendalikannya. Tunggu sampai sesinya selesai.'),
  // kegagalan di sisi perangkat ini (bukan kode dari PC itu / hub)
  'no-hub': tr('Server FarGrip tidak bisa dihubungi. Periksa koneksi internet perangkat ini, lalu coba lagi.'),
  'no-peer': tr('PC itu tidak bisa dihubungi langsung. Pastikan PC itu menyala, FarGrip terbuka di sana, dan kedua PC di jaringan yang sama. Kalau tetap gagal, firewall di PC itu mungkin memblokir FarGrip.'),
  'no-reply': tr('PC itu tidak menjawab. Mungkin sedang mati, tertidur, atau internetnya putus.'),
  'lost': tr('Sambungan ke PC itu terputus'),
  'setup': tr('Sambungan gagal disiapkan di perangkat ini. Coba lagi.'),
};

const S = {
  seq: 0, rcEnd: 0, discAt: 0, aliveAt: 0, // nomor sambungan, dan waktu untuk menyambung ulang (retryConnect)
  ws: null, pc: null, ch: {}, ice: [], early: [], id: '', connected: false, info: null, settings: null,
  game: false, keys: new Set(), chain: Promise.resolve(), cursor: null, last: null,
  statsTimer: null, fileWait: null, hkUp: '',
  hold: null, pasteWait: null, // tombol yang menunggu isi clipboard, dan isi yang masih dikirim untuk ditempel (clip.js)
  local: null, peers: null, appFull: false, // peers null = daftar PC di jaringan belum dibaca
};

// Dipanggil dari sisi Go (aplikasi desktop).
window.bdApp = {
  fullscreen(on) { S.appFull = on; $('#bFull').classList.toggle('on', on); $('#session').classList.toggle('full', on); if (S.connected && !S.term) pcSet({ full: on }); },
  maxState(on) { document.querySelectorAll('.w-max').forEach((b) => { b.textContent = on ? '' : ''; b.title = on ? tr('Restore') : tr('Maximize'); b.setAttribute('aria-label', b.title); }); },
  onHide() { if (S.connected) endSession(''); },
  // jendela sesi ditutup (×, Alt+F4, taskbar): putus dengan rapi lalu tutup
  closing() { const had = !!S.pc, stay = privDrop(); cleanup(); hook('ended', '', '', stay); setTimeout(() => post({ cmd: 'destroy' }), had ? 200 : 0); },
};
// Tombol sistem (Win, Alt+Tab, ...) yang dicegat hook keyboard aplikasi.
window.bdHostKey = (code, down) => { if (S.connected && !FM.open && !S.term) sendKey(code, down); };

// ---------------- halaman awal ----------------
const fmtID = (v) => v.replace(/\D/g, '').slice(0, 12).replace(/(\d{3})(?=\d)/g, '$1 ');
const rawID = (v) => v.replace(/\D/g, '');
const isAddr = (v) => /[a-z.:]/i.test(v.trim()) && !/^[\d\s]+$/.test(v.trim());
const hostPort = (v) => (v.includes(':') && !v.includes(']') && v.split(':').length === 2 ? v : v + ':8780');

const hook = (name, ...a) => {
  if (SESSION) { // kabarkan ke dasbor lewat aplikasi
    if (name === 'thumb' || (name === 'status' && !a[1])) return;
    post({ cmd: 'relay', name, id: S.id, args: a });
    return;
  }
  if (WEB) { window.shell.web(name, S.id, a); return; } // satu tab: sesi berjalan di halaman yang sama dengan dasbor
  if (window.shell && window.shell[name]) window.shell[name](...a);
};
// dasbor (aplikasi): sambungan dibuka di jendela sesi baru
// situs hub: di tab yang sama
let addrAsk = 0; // alamat IP di Mulai Sesi yang terakhir ditanya: jawaban yang terlambat tidak membuka apa-apa lagi
function openSession(o) {
  addrAsk++;
  if (WEB) { S.opts = o.opts && Object.keys(o.opts).length ? o.opts : null; connect(o.id, o.password || '', o.base, !!o.acct); return; }
  post({ cmd: 'openSession', ...o });
}

function setStatus(t, err = false) {
  const el = $('#status');
  el.textContent = t || '';
  el.classList.toggle('err', !!err);
  // HP mendatar: tombol dan pesan bisa di bawah tepi layar; pesan galat digeser supaya terlihat
  if (err && t && !$('#home').hidden && el.scrollIntoView) el.scrollIntoView({ block: 'nearest' });
  hook('status', t, err, err && t ? reasonCode(t) : ''); // dasbor mengenali sebabnya dari kode, bukan dari kalimatnya
}

function loadRecent() {
  try { return JSON.parse(localStorage.getItem('bd.recent') || '[]'); } catch { return []; }
}

function saveRecent(id, name) {
  if (APP || WEB) return; // aplikasi: riwayat disimpan dasbor per akun (shell.js); tamu tidak meninggalkan riwayat
  const list = loadRecent().filter((r) => r.id !== id);
  list.unshift({ id, name: name || '', t: Date.now() });
  localStorage.setItem('bd.recent', JSON.stringify(list.slice(0, 6)));
}

// halaman browser: PC yang terakhir disambungkan; klik = isi ID lalu ketik password
function renderRecent() {
  const list = loadRecent();
  $('#recent').hidden = list.length === 0;
  const ul = $('#recentList');
  ul.innerHTML = '';
  for (const r of list) {
    const li = document.createElement('li');
    const b = document.createElement('button');
    b.type = 'button';
    b.title = tr('Sambungkan ke {name} (ID {id})', { name: r.name || fmtID(r.id), id: fmtID(r.id) });
    const a = document.createElement('span'); a.className = 'mono'; a.textContent = fmtID(r.id);
    const n = document.createElement('small'); n.textContent = r.name;
    b.append(a, n);
    b.onclick = () => { $('#fid').value = fmtID(r.id); setStatus(''); $('#fpw').focus(); };
    li.append(b);
    ul.append(li);
  }
}

// Pertanyaan ke layanan lokal, dengan batas waktu: yang lewat dibatalkan (AbortError), supaya koneksinya bebas lagi. Jendela
// aplikasi hanya membuka enam koneksi sekaligus ke sana, jadi enam yang tidak dijawab menahan perintah lain, mis. "Putuskan".
// Aplikasi menunggu server FarGrip paling lama 15 detik, jadi batas untuk yang bertanya ke sana lebih panjang.
const LOCAL_WAIT = 8000, HUB_WAIT = 20000;
async function localGet(url, ms = LOCAL_WAIT) {
  const ac = new AbortController(), t = setTimeout(() => ac.abort(), ms);
  try {
    const r = await localFetch(url, { cache: 'no-store', signal: ac.signal });
    return { ok: r.ok, body: await r.json().catch((e) => { if (ac.signal.aborted) throw e; return null; }) };
  } finally { clearTimeout(t); }
}
// Pertanyaan yang diulang terus. tick() = giliran berkala: dilewati selama masih ada yang belum dijawab. ask() = isinya baru saja
// berubah, jadi ditanyakan juga selagi yang lama terbuka; paling banyak dua sekaligus, selebihnya satu lagi sesudahnya.
// run(newest) tidak pernah gagal; newest() = belum ada jawaban atas pertanyaan yang lebih baru. Dipanggil saat jawabannya datang.
function repeated(run) {
  let open = [], next = null, asked = 0, got = 0;
  const go = () => {
    const nr = ++asked, p = run(() => { if (nr < got) return false; got = nr; return true; }).finally(() => { open = open.filter((x) => x !== p); });
    open.push(p);
    return p;
  };
  return {
    ask() { return open.length < 2 ? go() : (next = next || Promise.race(open).catch(() => { /* */ }).then(() => { next = null; return go(); })); },
    tick() { if (!open.length) go(); },
  };
}

// data PC ini dari aplikasi (dasbor & jendela sesi); browser tidak punya token API lokal, jadi tetap null
const localQ = repeated(async (newest) => {
  let info = null;
  try { info = (await localGet('/api/local')).body; } catch { /* */ }
  if (info && newest()) S.local = info;
});
const loadLocal = () => localQ.ask();

// jawaban aplikasi: pesan galatnya (dari Go, hub, atau PC lain) diterjemahkan saat tiba
const hostErr = (r) => { if (r && r.error) r.error = trHost(r.error); return r; };
function localPost(url, body) {
  return localFetch(url, { method: 'POST', headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body || {}) }).then((r) => r.json()).then(hostErr);
}

// PC lain di LAN / Tailscale menurut aplikasi (dasbor & jalur sambungan); browser: kosong
const PEERS_KEEP = 10000; // ms: daftar terakhir tetap dipakai selama ini bila layanan lokal menolak, mis. selagi sibuk
let peersAt = 0;
const peersQ = repeated(async (newest) => {
  let list = null;
  try {
    const r = await localGet('/api/peers');
    if (r.ok) list = r.body || [];
  } catch (e) { if (e.name === 'AbortError' && S.peers) return; } // tidak dijawab: daftar yang lama tetap dipakai
  if (!newest()) return;
  if (list) peersAt = Date.now();
  else if (S.peers && Date.now() - peersAt < PEERS_KEEP) return;
  S.peers = list || [];
});
const loadPeers = () => peersQ.ask();

// alamat (host:port) aplikasi di PC ini sendiri. URL hub ada juga di `urls`, tapi itu bukan PC ini
function ownAddr(hp) {
  const at = (u) => { try { return new URL(u).host; } catch { return ''; } };
  const me = at('http://' + hp), hub = at((S.local && S.local.hub) || '');
  return ['127.0.0.1', 'localhost', '[::1]'].some((h) => me === h + ':' + location.port)
    || ((S.local && S.local.urls) || []).some((u) => at(u) === me && me !== hub);
}

$('#fid').addEventListener('input', (e) => { if (!isAddr(e.target.value)) e.target.value = fmtID(e.target.value); });
$('#form').addEventListener('submit', async (e) => {
  e.preventDefault();
  const nr = ++addrAsk;
  const v = $('#fid').value.trim();
  const pw = $('#fpw').value;
  // pesan sendiri (bahasa Indonesia), bukan gelembung bawaan browser yang mengikuti bahasa HP
  if (!v) { $('#fid').focus(); return setStatus(tr('Isi ID perangkat dulu'), true); }
  if (!navigator.onLine) return setStatus(tr('Perangkat ini sedang tidak tersambung internet'), true);
  // di halaman hub publik, kolom ini hanya untuk ID (alamat IP hanya dari aplikasi atau halaman PC di jaringan)
  if (!APP && !LANPAGE && isAddr(v)) { $('#fid').focus(); return setStatus(tr('ID hanya angka, 9 digit, seperti yang tampil di PC itu'), true); }
  if (isAddr(v)) {
    // alamat IP / nama host: tanya ID-nya langsung ke PC itu
    const hp = hostPort(v);
    setStatus(tr('Menyambungkan…'));
    const ac = new AbortController(), t = setTimeout(() => ac.abort(), 8000); // firewall yang diam-diam membuang paketnya tidak pernah menjawab
    try {
      const r = await fetch('http://' + hp + '/api/id', { cache: 'no-store', signal: ac.signal });
      const info = await r.json();
      clearTimeout(t);
      if (nr !== addrAsk) return;
      if (!info || !info.id) throw new Error();
      // PC yang nakal bisa menjawab dengan ID PC ini; sesinya lalu tercatat sebagai sesi ke PC ini sendiri (postPeer)
      if (APP && !S.local) await loadLocal();
      if (APP && S.local && rawID(info.id) === rawID(S.local.id) && !ownAddr(hp)) return setStatus(tr('PC di {hp} memakai ID yang sama dengan PC ini, jadi tidak disambungkan. Periksa lagi alamatnya.', { hp }), true);
      if (window.shell) window.shell.formTarget(info.id);
      if (APP && !SESSION) return openSession({ id: info.id, password: pw, base: 'ws://' + hp, name: info.name || hp, acct: !pw && acctDev(info.id) });
      return connect(info.id, pw, 'ws://' + hp);
    } catch {
      clearTimeout(t);
      if (nr !== addrAsk) return;
      return setStatus(ac.signal.aborted ? REASONS['no-peer'] : tr('Tidak ada FarGrip di {hp}', { hp }), true);
    }
  }
  const id = rawID(v);
  if (id.length < 6) return setStatus(tr('ID tidak valid'), true);
  if (APP && !SESSION) return openSession({ id, password: pw, name: fmtID(id), acct: !pw && acctDev(id) });
  connect(id, pw);
});
// tanpa password ke PC milik akun yang sama (ID atau alamat IP yang ternyata PC akun): pakai kunci akun
const acctDev = (id) => !!(window.shell && window.shell.acctDev && window.shell.acctDev(id));

// jendela sesi: ambil data koneksi dari tiket sekali pakai lalu sambungkan
async function startSessionWindow() {
  $('#home').hidden = true; $('#shell').hidden = true;
  document.body.classList.remove('dash');
  $('#session').hidden = false;
  $('#waiting').hidden = false; $('#waiting').textContent = tr('Menyambungkan…');
  document.documentElement.classList.remove('sesi'); // yang sama sudah tampil sejak lukisan pertama (theme.js)
  post({ cmd: 'theme', on: true }); post({ cmd: 'caption', on: true });
  await loadLocal();
  let t = null;
  try { const r = await localFetch('/api/local/ticket?n=' + encodeURIComponent(SESSION), { cache: 'no-store' }); if (r.ok) t = await r.json(); } catch { /* */ }
  if (!t || !t.id) { post({ cmd: 'destroy' }); return; }
  const nm = t.name || fmtID(t.id);
  $('#hostName').textContent = nm; document.title = nm;
  post({ cmd: 'title', text: nm });
  S.opts = t.opts && Object.keys(t.opts).length ? t.opts : null;
  if (t.opts && t.opts.term) termInit(nm); // Terminal remote (term.js): tanpa layar
  connect(t.id, t.password || '', t.base || undefined, !!t.acct);
}

(function init() {
  if (SESSION) { startSessionWindow(); return; }
  const h = rawID(location.hash.slice(1));
  if (h) { $('#fid').value = fmtID(h); setTimeout(() => $('#fpw').focus(), 50); }
  if (!APP) document.body.classList.add('dash'); // halaman browser memakai tampilan dasbor aplikasi (terang / gelap ikut tema)
  $('#home').hidden = APP || !LANPAGE; // di hub yang dibuka dasbornya (webhub.js): halaman ini tidak sempat berkelebat dulu
  renderRecent();
  if (APP) { // browser tidak punya token API lokal: tidak ada data PC ini / PC di jaringan untuknya
    setInterval(() => { if (!S.connected) { localQ.tick(); peersQ.tick(); } }, 3000); // yang pertama ditanyakan shell.js
  }
})();

// PC yang sedang dikendalikan jendela ini, untuk aplikasi: selama sesi, PC itu tidak bisa balik mengendalikan PC
// ini (reverse.go). Selalu ID yang dituju, juga bila PC itu menyebut ID lain di `hid`: PC yang nakal bisa menyebut ID PC
// ini. Host lama yang tidak mengirim `hid` jadi sama saja.
const postPeer = () => post({ cmd: 'peer', id: rawID(S.id || '') });

// Rahasia "akun yang sama" untuk PC tujuan: w khusus ID itu dari aplikasi ('' = belum masuk akun / tanpa kunci akun).
// Kunci akunnya sendiri tidak pernah sampai ke halaman.
async function acctW(id) {
  try { return (await localPost('/api/local/account', { action: 'pakew', id })).w || ''; } catch { return ''; }
}

// Kunci identitas PC akun dari daftar mesin akun (hub; disimpan dasbor di localStorage, jadi tetap ada saat hub mati).
// '' = belum ada: host atau hub versi lama. Lihat pakeid.go.
function acctPub(id) {
  try { return JSON.parse(localStorage.getItem('bd.acctDevs')).devices.find((d) => d.id === id).pub || ''; } catch { return ''; }
}

// Alamat untuk sambungan mode akun ke PC yang identitasnya belum bisa diperiksa sendiri: selalu lewat hub, karena hub hanya
// menerima ID itu dari pemegang kuncinya. Di jaringan lokal, perangkat yang sudah dikeluarkan dari akun bisa mengaku
// memakai ID itu dan masih memegang kunci akun. '' = tanpa hub; a.detour = alamat langsungnya tidak dipakai.
// viaHub = lewat hub juga bila kunci identitasnya dikenal (askHub).
// Situs hub di browser selalu lewat hub itu sendiri.
function acctBase(base, a, id, viaHub) {
  if (WEB) return base;
  if (a.mode !== 'acct' || (a.pub && !viaHub) || !base || (S.local && S.local.id === id)) return base;
  const hub = S.local && S.local.hub ? S.local.hub.replace(/^http/, 'ws') : '';
  a.detour = base !== hub;
  return hub;
}

// Yang menjawab di alamat langsung tidak mengirim bukti identitas, padahal PC itu punya: bisa jadi itu perangkat lain, dan
// menawarkan password berarti menyuruh pemiliknya mengetik password PC itu ke sana. Tanya dulu PC yang di hub, sekali.
function askHub(a, err, base) {
  const hub = S.local && S.local.hub ? S.local.hub.replace(/^http/, 'ws') : '';
  return err === 'acct-unverified' && !a.detour && !!hub && base !== hub;
}

// PC yang ditemukan di jaringan tapi alamatnya tidak bisa dibuka (firewall, atau jaringan yang ditandai Public) masih bisa terjangkau
// lewat hub: alamat hub-nya, atau '' bila tidak ada jalan lain. Gambarnya tetap langsung di dalam jaringan itu bila bisa. Tidak
// untuk alamat yang diketik orangnya (typed).
function wayRound(base, id, typed) {
  const hub = APP && !typed && S.local && S.local.id !== id && S.local.hub ? S.local.hub.replace(/^http/, 'ws') : '';
  return base !== hub ? hub : '';
}

// Nama pengendali dari browser ("Brave di Windows"), untuk halaman "PC ini sedang dikendalikan" dan dialog persetujuan
// di PC tujuan. Browser tidak bisa membaca nama komputernya. Brave menyamar sebagai Chrome, kecuali di navigator.brave.
function browserName(nav = navigator) {
  const ua = nav.userAgent || '', pick = (list) => (list.find(([re]) => re.test(ua)) || [])[1] || '';
  const en = bdLang.lang === 'en', app = nav.brave ? 'Brave' : pick([[/; wv\)/, en ? 'App' : 'Aplikasi'], [/Edg(e|A|iOS)?\//, 'Edge'], [/OPR\/|OPT\//, 'Opera'], [/SamsungBrowser\//, 'Samsung Internet'], // i18n-ok: nama yang dikirim ke PC tujuan
    [/Vivaldi\//, 'Vivaldi'], [/Firefox\/|FxiOS\//, 'Firefox'], [/Chrome\/|CriOS\//, 'Chrome'], [/Safari\//, 'Safari']]) || 'Browser'; // i18n-ok: nama browser
  const ipad = /Macintosh/.test(ua) && nav.maxTouchPoints > 1; // iPad mengaku Mac
  const os = ipad ? 'iPad' : pick([[/iPhone/, 'iPhone'], [/iPad/, 'iPad'], [/Android/, 'Android'], [/Windows/, 'Windows'], [/CrOS/, 'ChromeOS'], [/Macintosh/, 'Mac'], [/Linux/, 'Linux']]); // i18n-ok: nama sistem operasi
  return os ? app + (en ? ' on ' : ' di ') + os : app; // i18n-ok: nama yang dikirim ke PC tujuan, dalam bahasa di sini
}

// Permintaan sambung v2 (lihat pake.go). Mode: 'acct' (akun yang sama), 'pw' (password PC itu),
// 'ask' (tanpa password; hanya untuk PC yang cukup minta persetujuan). Rahasia tidak pernah dikirim:
// yang lewat hub hanya titik kurva acak dan MAC.
async function authStart(id, password, acct, action) {
  const name = ((S.local && S.local.name) || (APP ? '' : browserName())).slice(0, 40);
  let mode = 'ask', w = '';
  if (acct) {
    w = await acctW(id);
    if (!w) return { err: 'acct-login' };
    mode = 'acct';
  } else if (password) mode = 'pw';
  const msg = { t: 'connect', id, v: 2, mode, name };
  const me = rawID((S.local && S.local.id) || '');
  if (me) msg.caller = me; // PC yang sedang kita kendalikan menolak permintaan ini (kendali balik)
  if (action) msg.action = action;
  let pk = null;
  if (mode !== 'ask') {
    pk = BDPake.client({ w, password, hostID: id, mode, action: action || '', name });
    msg.pake = pk.pake;
  }
  return { msg, pk, mode, pub: mode === 'acct' ? acctPub(id) : '' };
}

// Balasan 'pake' dari host: periksa bukti host, lalu kirim bukti kita. err = kode alasan: rahasia beda / balasan palsu,
// atau (mode akun) yang menjawab bukan PC yang dituju.
function authFinish(a, m) {
  const r = a && a.pk && a.pk.finish(m.pake, m.conf);
  if (!r) return { err: a && a.mode === 'acct' ? 'acct-bad' : 'bad-password' };
  if (a.pub && !m.idp) return { err: 'acct-unverified' };
  if (a.pub && !r.proved(a.pub, m.idp)) return { err: 'acct-other' };
  return r;
}

async function signalBase(id) {
  const wsProto = location.protocol === 'https:' ? 'wss://' : 'ws://';
  if (!APP) return wsProto + location.host;
  // akun maupun password memakai jalur yang sama: LAN / Tailscale langsung bila PC itu terlihat, selain itu hub
  if (S.local && S.local.id === id) return 'ws://' + location.host;
  await loadPeers();
  const p = S.peers.find((x) => x.id === id);
  if (p) return 'ws://' + p.addr;
  if (S.local && S.local.hub) return S.local.hub.replace(/^http/, 'ws');
  return null;
}

// ---------------- signaling ----------------
function wsSend(m) { if (S.ws && S.ws.readyState === 1) S.ws.send(JSON.stringify(m)); }

// viaHub = tanya PC yang di hub (askHub); 'blocked' = alamatnya di jaringan tidak bisa dibuka (wayRound)
async function connect(id, password, base, acct, viaHub) {
  const seq = ++S.seq; // sambungan yang lebih baru, atau cleanup, membatalkan yang ini
  S.opened = S.reached = false; S.round = '';
  S.way = S.cable ? null : findWay(); // yang lalu lewat jalan kabel dan tidak pernah tersambung: sekali ini tanpa itu
  S.cable = null;
  S.id = id; // supaya kabar galat ke dasbor menyebut mesin yang benar
  S.conn = { id, password, base, acct }; // untuk menyambung ulang otomatis bila koneksi putus
  $('#go').disabled = true;
  setStatus(tr('Menyambungkan…'));
  const typed = !!base;
  // selagi menyambung ulang, PC itu bisa sudah hilang dari daftar jaringan: alamat sesi yang putus masih dicoba
  base = base || await signalBase(id) || (S.reconnecting ? S.lastBase : '');
  if (seq !== S.seq) return;
  const auth = await authStart(id, password, acct, S.term ? 'term' : undefined);
  if (seq !== S.seq) return;
  if (auth.err) {
    $('#go').disabled = false;
    return S.reconnecting ? endSession(REASONS[auth.err]) : fail(REASONS[auth.err]);
  }
  const direct = base, blocked = viaHub === 'blocked';
  base = blocked ? wayRound(base, id, typed) || base : acctBase(base, auth, id, viaHub);
  S.blocked = blocked;
  const round = blocked ? '' : wayRound(base, id, typed);
  if (!base) {
    $('#go').disabled = false;
    if (direct) return fail(REASONS['acct-unverified']);
    return setStatus(tr('PC dengan ID ini tidak ditemukan. Pastikan FarGrip jalan di sana dan satu jaringan, atau ketik alamat IP-nya.'), true);
  }
  // ICE (STUN/TURN) dari hub yang dipakai menyambung; hub lokal hanya untuk sambungan lokal
  const remoteHub = !base.includes('://' + location.host);
  const iceURL = remoteHub ? base.replace(/^ws/, 'http') + '/api/ice' : '/api/ice';
  const had = S.reconnecting ? S.ice : []; // selagi menyambung ulang, yang tadi masih berguna bila hub-nya lambat
  S.ice = [];
  let silent = false;
  for (const u of remoteHub ? [iceURL, '/api/ice'] : [iceURL]) {
    // dibatasi 5 detik: hub yang tidak terjangkau jangan membuat tombol Sambung diam lama
    const ac = new AbortController(), t = setTimeout(() => ac.abort(), S.reconnecting ? 2000 : 5000);
    try { const r = await fetch(u, { cache: 'no-store', signal: ac.signal }); if (r.ok) { S.ice = await r.json() || []; break; } } catch { silent = ac.signal.aborted && u === iceURL; /* coba berikutnya */ } finally { clearTimeout(t); }
    if (seq !== S.seq) return;
    if (silent && round) return connect(id, password, undefined, acct, 'blocked'); // portnya diam: tidak perlu menunggu soketnya juga
  }
  if (seq !== S.seq) return;
  if (!S.ice.length) S.ice = had;
  const ws = new WebSocket(base + '/ws/client');
  attach(ws, id, auth, base);
  S.round = round;
  // batas waktu per tahap, supaya kegagalan cepat ketahuan dan pesannya tepat (dulu satu batas 90 detik)
  phase('open');
  ws.onopen = () => { if (S.ws === ws) S.opened = true; phase('reply'); wsSend(auth.msg); };
}

// attach: ws, dengan permintaan sambung auth, menjadi koneksi jendela ini ke hub atau langsung ke PC itu (base)
function attach(ws, id, auth, base) {
  // lewat hub (server) atau langsung ke PC itu (LAN / Tailscale / alamat IP): menentukan pesan galatnya
  const hubWS = S.local && S.local.hub ? S.local.hub.replace(/^http/, 'ws').replace(/\/+$/, '') : '';
  S.viaHub = APP ? (!!hubWS && base.startsWith(hubWS))
    : !/^(10\.|192\.168\.|172\.(1[6-9]|2\d|3[01])\.|100\.(6[4-9]|[7-9]\d|1[01]\d|12[0-7])\.|127\.|localhost$|\[)/.test(location.hostname); // halaman dari PC di LAN / Tailscale
  S.ws = ws; S.id = id; S.connected = false;
  S.chain = Promise.resolve(); // antrean baru: langkah sambungan lama yang tidak pernah selesai tidak menahan yang ini
  S.auth = auth; S.base = base; S.ke = null; S.proved = false; S.early = [];
  ws.onmessage = (ev) => {
    if (S.ws !== ws) return; // pesan sisa dari sambungan yang sudah ditutup
    const m = JSON.parse(ev.data);
    // sudah ada sambungan yang lebih baru: pesan yang tertahan di antrean lama tidak berlaku untuknya
    S.chain = S.chain.then(() => (S.ws && S.ws !== ws ? null : onSignal(m))).catch((e) => {
      console.error(e);
      if (S.ws === ws && !S.connected) fail(REASONS.setup);
    });
  };
  ws.onclose = () => { if (S.ws !== ws) return; if (S.connected) moved(); else fail(REASONS[S.viaHub ? 'no-hub' : 'no-peer']); };
}

// Tahap menyambung dan batas waktunya:
//   open  - membuka koneksi ke hub / PC itu
//   reply - menunggu jawaban PC itu (bukti verifikasi, permintaan persetujuan, atau offer)
//   ask   - orang di PC itu sedang ditanya (dialognya menunggu maks. 60 detik)
//   ice   - offer diterima; membuka jalur langsung (WebRTC)
const PHASES = {
  open: [10000, tr('Menghubungi server…'), () => REASONS[S.viaHub ? 'no-hub' : 'no-peer']],
  reply: [15000, tr('Menunggu jawaban PC itu…'), () => REASONS['no-reply']],
  ask: [70000, tr('Menunggu persetujuan di PC itu…'), () => REASONS['no-answer']],
  ice: [20000, tr('Membuka jalur gambar…'), () => REASONS['timeout menyambung']],
};
function phase(name) {
  const [max, text, why] = PHASES[name];
  const ms = name === 'open' && (S.round || S.blocked || S.reconnecting) ? 5000 // dua jalan dicoba: bersama-sama tidak lebih lama dari satu
    : name === 'ice' && S.cable ? WAY_WAIT : max;
  const ws = S.ws;
  clearTimeout(S.connTimer);
  S.connTimer = setTimeout(() => { if (S.ws === ws && !S.connected && !(name === 'ice' && plainRetry())) fail(why()); }, ms);
  const t = name === 'open' && !S.viaHub ? tr('Menghubungi PC itu…') : text;
  setStatus(t);
  if (SESSION && !S.reconnecting) $('#waiting').textContent = t;
  if (S.term) $('#termWait').textContent = t;
}

async function onSignal(m) {
  S.reached = S.reached || m.t === 'pake' || m.t === 'pending' || m.t === 'offer'; // PC itu sendiri yang menjawab, bukan hub
  switch (m.t) {
    case 'pake': { // bukti dari host; lolos = host tahu rahasia yang sama
      const r = authFinish(S.auth, m);
      if (r.err) {
        wsSend({ t: 'bye' });
        if (askHub(S.auth, r.err, S.base)) {
          const ws = S.ws, c = S.conn;
          clearTimeout(S.connTimer);
          S.ws = null; ws.close();
          return connect(c.id, c.password, c.base, c.acct, true);
        }
        return S.reconnecting ? endSession(refusedAgain(r.err)) : fail(REASONS[r.err]);
      }
      S.ke = r.key; S.proved = true;
      // menyambung ulang: PC itu perlu tahu bahwa kita pengontrol yang sesinya putus (sessafter.go)
      if (S.reconnecting) S.rcEnd = Math.max(S.rcEnd, Date.now() + 25000); // bukti ini mengulang penantian PC itu (backWait)
      // begitu juga percobaan kedua tanpa jalan kabel (plainRetry): PC itu menganggapnya sambungan yang sama, bukan sesi baru
      const back = S.reconnecting ? S.backKe : S.tryKe;
      S.tryKe = null;
      wsSend(back ? { t: 'pake-ok', conf: r.conf, mac: BDPake.backMac(back, r.conf) } : { t: 'pake-ok', conf: r.conf });
      phase('reply'); // berikutnya: offer, atau permintaan persetujuan
      return;
    }
    case 'offer':
      // offer harus berasal dari PC yang lolos verifikasi: MAC atas fingerprint DTLS-nya dicek
      if (S.auth && S.auth.mode !== 'ask' && !(S.ke && BDPake.sdpMacOK(S.ke, 'offer', m.sdp, m.mac))) {
        wsSend({ t: 'bye' });
        return fail(REASONS[S.proved ? 'tampered' : 'old-host']); // tanpa bukti sama sekali: host versi lama
      }
      phase('ice');
      return onOffer(m.sdp, m.ice);
    case 'ice':
      if (!m.candidate) return;
      if (S.pc) return addCand(S.pc, m.candidate);
      S.early.push(m.candidate); // host versi lama bisa mengirim alamatnya sebelum offer: dipakai onOffer
      return;
    case 'pending': // host menunggu persetujuan orang di depan PC itu
      phase('ask');
      return;
    case 'reject':
    case 'error':
      // host lama menjawab 'bad-password' tanpa pernah mengirim 'pake' (ia mencari password polos)
      if (m.reason === 'bad-password' && S.auth && !S.proved) m.reason = 'old-host';
      if (S.reconnecting && !RC_REASONS.has(m.reason)) return endSession(refusedAgain(m.reason));
      return fail(REASONS[m.reason] || unknownReason(m.reason));
    case 'bye':
      // hub kehilangan PC itu (internet PC itu ke hub sempat putus, atau akunnya baru masuk/keluar), tapi jalur
      // langsung masih hidup: sesi diteruskan. Kalau PC itu benar-benar mati, jalur langsung ikut putus dan
      // sambung ulang otomatis yang menangani.
      if (m.reason === 'host-offline' && S.connected) { console.info('hub: PC itu lepas dari hub; sesi langsung tetap jalan'); hint(); return; } // i18n-ok: catatan konsol
      return hostBye(m.reason);
  }
}

// PC itu menolak kita selagi menyambung ulang. Jawabannya tidak akan berubah, dan tiap percobaan dihitungnya sebagai password yang
// salah, jadi tidak diulang. Password yang tadi benar berarti sudah diganti: PC itu berhenti menunggu, atau orang di sana menggantinya.
const refusedAgain = (reason) => REASONS[reason === 'bad-password' ? 'pw-changed' : reason] || unknownReason(reason);

// Sesi diakhiri oleh PC itu (lewat hub, atau lewat kanal ctrl bila hub sedang putus).
function hostBye(reason) {
  // PC itu baru saja mendaftar lagi ke hub, mis. karena VPN-nya berganti, dan permintaan ini masih lewat koneksinya yang lama
  if (reason === 'host-offline' && S.ws && !S.connected && !S.reconnecting && !S.conn.again) {
    const c = S.conn, seq = S.seq;
    setTimeout(() => { if (S.seq === seq && S.conn === c) { connect(c.id, c.password, c.base, c.acct); S.conn.again = true; } }, 500);
    return;
  }
  if (reason === 'koneksi failed') return lostConnection(REASONS[reason]);
  if (S.reconnecting && !S.connected && (RC_REASONS.has(reason) || reason === 'timeout menyambung')) return retryConnect(REASONS[reason], reason === 'host-offline');
  return endSession(REASONS[reason] || tr('Sesi ditutup oleh PC itu'));
}

// relay bawaan hub dengan kunci khusus sesi ini; hub hanya mengirimnya bersama offer, setelah PC itu
// memverifikasi kita. Disaring: hanya turn:/turns:, paling banyak 2 server.
const relayICE = (list) => (Array.isArray(list) ? list : []).filter((s) => s && Array.isArray(s.urls)
  && s.urls.length > 0 && s.urls.length <= 4 && s.urls.every((u) => typeof u === 'string' && /^turns?:/.test(u))).slice(0, 2);

// Buffer audio: lewat internet sedikit disangga (80 ms) supaya suara tidak putus-putus saat paket datang tidak rata;
// di jalur yang mendapat perlakuan LAN dibiarkan sekecil mungkin. Video tetap tanpa buffer tambahan (lihat ontrack).
function audioBuffer() {
  const rx = S.audioRx;
  if (!rx || !('jitterBufferTarget' in rx)) return;
  try { rx.jitterBufferTarget = S.net && S.net.near ? 0 : 80; } catch { /* */ }
}

async function addCand(pc, c) { try { await pc.addIceCandidate(c); } catch { /* abaikan */ } }

// ---------- soket ke hub lewat aplikasi ----------
// Di Windows, Chromium menahan semua permintaannya dua detik sesudah alamat PC ini berganti, juga yang ke aplikasi sendiri: ia menunggu sebelum
// mencari proxy otomatis lagi. Selama itu gambar sebuah sesi berhenti. Aplikasinya tidak ikut menunggu (internal/host/hubdoor.go), dan
// jembatannya tidak memakai jaringan. AppSocket dipakai seperti WebSocket; bases = alamat hub, yang lebih dulu menjawab yang dipakai (base).
const bridged = new Map(); // yang menunggu kabar aplikasi, menurut nomornya
const bridge = (x) => { const id = Date.now().toString(36) + Math.random().toString(36).slice(2, 10); bridged.set(id, x); return id; };
class AppSocket {
  constructor(bases) {
    this.readyState = 0; this.base = ''; this.onopen = this.onmessage = this.onclose = null;
    this.id = bridge(this);
    post({ cmd: 'hub', id: this.id, args: bases });
  }
  send(text) { if (this.readyState === 1) post({ cmd: 'hubSend', id: this.id, text }); }
  close() { if (bridged.delete(this.id)) { this.readyState = 3; post({ cmd: 'hubClose', id: this.id }); } }
  heard(what, data) {
    if (what === 'open') { this.readyState = 1; this.base = data; if (this.onopen) this.onopen(); }
    else if (what === 'message') { if (this.onmessage) this.onmessage({ data }); }
    else if (what === 'close' && bridged.delete(this.id)) { this.readyState = 3; if (this.onclose) this.onclose(); }
  }
}
window.bdHub = (id, what, data) => { const x = bridged.get(id); if (x) x.heard(what, data); };
// askWay: pertanyaan ke jalan kabel (cableway.go), null = tidak ada. again = jaringannya berganti di tengah sesi: juga ditanyakan lewat
// jembatan, dan yang lebih dulu dijawab yang dipakai.
function askWay(keys, again) {
  const web = localFetch('/api/local/jalan', { signal: AbortSignal.timeout(WAY_ASK),
    ...(keys ? { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(keys) } : { cache: 'no-store' }) })
    .then((r) => (r.ok ? r.json() : Promise.reject(r.status)));
  const app = again && new Promise((ok, no) => {
    const id = bridge({ heard(_, data) { bridged.delete(id); ok(JSON.parse(data)); } });
    post({ cmd: 'way', id, args: keys });
    setTimeout(() => { if (bridged.delete(id)) no(); }, WAY_ASK);
  });
  return Promise.any(app ? [web, app] : [web]).catch(() => null);
}

// ---------- jalan kabel ----------
const WAY_ASK = 2500; // ms: aplikasinya menjawab dalam ±1,5 detik, juga bila kabelnya ditutup
// Semua lalu lintas PC ini lewat VPN (Proton VPN, ExpressVPN, …): Chromium hanya memakai jalan itu, jadi sesinya memutar lewat server VPN-nya.
// Aplikasi menyediakan relay kecil di PC ini sendiri yang keluar lewat kabel atau Wi-Fi-nya (cableway.go). null = tidak perlu, tidak bisa, atau
// bukan aplikasi. Dicari begitu mulai menyambung, supaya siap sebelum offer datang.
// Jawaban tanpa pintu tetapi dengan nama VPN: VPN itu menutup jalan kabelnya (S.wayShut, dipakai vpnNote).
async function findWay(again) {
  S.wayShut = '';
  if (!APP || WEB) return null;
  // Izin mikrofon atau kamera yang tersimpan membuat Chromium memakai tiap kartu jaringan sendiri: jalan langsungnya sudah ada tanpa ini,
  // dan soket yang terikat ke sebuah kartu tidak sampai ke 127.0.0.1. Aplikasi tidak pernah menyimpan izin itu (mediaperm_windows.go).
  if (S.mediaAll = await mediaAllowed()) return null;
  const w = await askWay(null, again);
  if (w && Array.isArray(w.ice)) return w;
  if (w && typeof w.vpn === 'string') S.wayShut = w.vpn;
  return null;
}
async function mediaAllowed() {
  try {
    const st = await Promise.all(['microphone', 'camera'].map((name) => navigator.permissions.query({ name })));
    return st.some((x) => x.state === 'granted');
  } catch { return false; }
}
// alamat IP server relay di daftar ICE
const relayHosts = (list) => list.flatMap((x) => x.urls).map((u) => (/^turns?:\[?([0-9a-f.:]+?)\]?:\d+(\?|$)/i.exec(u) || [])[1]).filter(Boolean);
// STUN di server relay hub itu sendiri, menurut alamat IP-nya: sesaat sesudah VPN berganti, nama server STUN yang biasa sering belum ditemukan
const stunOf = (list) => [...new Set(list.flatMap((x) => x.urls).map((u) => (/^turn:(\[?[0-9a-f.:]+?\]?:\d+)(\?|$)/i.exec(u) || [])[1]).filter(Boolean))].map((at) => ({ urls: ['stun:' + at] }));
// Kandidat relay dari pintu jalan kabel: 'host' (alamat kartunya), 'srflx' (alamat publik lewat kartu itu), 'any' (pintu yang ikut rute
// Windows), atau 'hub' (relay hub lewat kartu itu). '' = bukan dari pintunya. Chromium menyebut server asal tiap kandidat (url); tanpa itu
// alamatnya yang dilihat: operator bisa memberi alamat publik lain untuk tiap soket, jadi yang bukan alamat relay hub dianggap 'srflx'.
const DOORS = ['host', 'srflx', 'any', 'hub'];
function wayDoor(way, url, addr) {
  if (!way) return '';
  const i = url ? way.ice.findIndex((x) => x.urls[0] === url) : -1;
  if (url) return i < 0 ? '' : DOORS[i] || '';
  if (!addr || (way.hubs || []).includes(addr)) return '';
  return addr === way.lan ? 'host' : addr === way.any ? 'any' : 'srflx';
}
// Bagi PC yang diremote kandidat dari pintu-pintu itu alamat PC ini biasa, dan jalurnya memang langsung. Pintu yang mengikuti rute Windows tidak
// ditawarkan: pemeriksaan dari sini yang mengenalkannya. cand = RTCIceCandidate.
function wayCand(way, cand) {
  const c = cand.toJSON(), f = c.candidate.split(' ');
  const typ = f[7] === 'relay' ? wayDoor(way, cand.url, f[4]) : '';
  if (!typ || typ === 'hub') return c; // bukan relay, atau relay hub
  if (typ === 'any') return null;
  f[3] = String((typ === 'host' ? 126 : 100) * 2 ** 24 + f[3] % 2 ** 24);
  f[7] = typ;
  if (typ === 'host' && f[8] === 'raddr') f.splice(8, 4);
  return { ...c, candidate: f.join(' ') };
}
// Kandidat relay ditawarkan lagi dua kali selama jalan kabel dipakai. PC itu hanya memeriksa sebuah pasangan tujuh kali (±1,4 detik), dan
// tiap kandidat yang datang ikut memakai jatah itu. Dengan pintu-pintu ini Chromium punya lebih banyak pasangan untuk dicoba, jadi
// pemeriksaannya lewat relay, yang sekaligus membuka izin di relay, bisa baru terkirim sesudah PC itu menyerah. Kandidat yang sama dengan
// port asal lain dianggap PC itu kandidat baru, dengan jatah baru. Relay baru boleh dipakai sesudah 3,5 detik, jadi tidak ada yang dipercepat.
const RELAY_AGAIN = [1500, 3000];
function relayAgain(c, n) {
  const f = c.candidate.split(' '), i = f.indexOf('rport');
  if (i > 0) f[i + 1] = String((+f[i + 1] || 0) + n); else f.splice(8, 0, 'raddr', '0.0.0.0', 'rport', String(n));
  return { ...c, candidate: f.join(' ') };
}
// offer(c) mengirim kandidat pengontrol ke PC itu; live() = sambungannya masih yang ini dan belum tersambung
function offerCand(way, cand, offer, live) {
  const c = cand && wayCand(way, cand);
  if (!c) return;
  offer(c);
  if (way && c.candidate.split(' ')[7] === 'relay') RELAY_AGAIN.forEach((ms, i) => setTimeout(() => { if (live()) offer(relayAgain(c, i + 1)); }, ms));
}
// Jalan kabel tidak tersambung dalam WAY_WAIT (jalan langsung ±1,5 detik, relay ±4,5): sekali lagi di tempat tanpa jalan itu. Yang tersisa
// di sana: hub tanpa relay, IPv6, dan PC yang hanya terjangkau lewat VPN-nya. PC itu mengenali sambungan keduanya dari kunci yang pertama.
const WAY_WAIT = 8000;
function plainRetry() {
  if (!S.cable || S.connected || S.reconnecting || !S.conn) return false; // menyambung ulang: percobaan berikutnya (retryConnect) yang tanpa jalan itu
  const c = S.conn, w = S.ws, pc = S.pc;
  clearTimeout(S.connTimer); clearTimeout(S.discTimer);
  if (S.ke) S.tryKe = S.ke; else wsSend({ t: 'bye' }); // tanpa kunci (disetujui orang di sana) tidak ada yang bisa dibuktikan: sesi baru
  S.ws = null; S.pc = null; S.ch = {};
  if (pc) { pc.onconnectionstatechange = null; try { pc.close(); } catch { /* */ } }
  if (w) { try { w.close(); } catch { /* */ } }
  connect(c.id, c.password, c.base, c.acct); // S.cable masih terisi, jadi kali ini tanpa jalan itu
  return true;
}

// iceConf = server ICE dan aturan jalurnya: lewat jalan kabel (way) atau seperti biasa, ditambah relay hub untuk sesi ini. Relay hub yang dicapai
// sendiri lewat VPN tidak ikut bila yang lewat pintunya ada: lebih sedikit pasangan untuk dicoba, dan yang lewat VPN tidak bisa menang dari
// yang lewat kabel.
function iceConf(way, hub) {
  if (!way) return { iceServers: [...S.ice, ...hub] };
  return { iceServers: [...way.ice, ...(way.ice.length > DOORS.indexOf('hub') ? [] : hub)], iceTransportPolicy: 'relay' };
}

async function onOffer(sdp, relay) {
  const ws = S.ws, hub = relayICE(relay);
  let way = await S.way;
  if (way) way = await askWay({ id: way.id, hub }); // relay hub-nya juga lewat kabel
  if (way && !Array.isArray(way.ice)) way = null;
  if (S.ws !== ws) return;
  S.cable = way || null;
  if (way) { way.hubs = relayHosts(hub); phase('ice'); }
  const early = S.early.splice(0);
  const pc = new RTCPeerConnection(iceConf(way, hub));
  S.pc = pc;
  pc.ontrack = (e) => {
    if (e.track.kind === 'video') {
      try { e.receiver.playoutDelayHint = 0; } catch { /* */ }
      try { if ('jitterBufferTarget' in e.receiver) e.receiver.jitterBufferTarget = 0; } catch { /* */ }
      video.srcObject = new MediaStream([e.track]);
      video.play().catch(() => {});
      S.videoRx = e.receiver;
      Kilat.open(e.track);
    } else {
      S.audioRx = e.receiver;
      audioBuffer();
      audio.srcObject = new MediaStream([e.track]);
      audio.play().catch(() => toast(tr('Suara diblokir browser'), trc('suara', 'Nyalakan'), () => audio.play()));
    }
  };
  pc.ondatachannel = (e) => setupChannel(e.channel);
  pc.onicecandidate = (e) => offerCand(way, e.candidate, (c) => wsSend({ t: 'ice', candidate: c }), () => S.pc === pc && !S.connected);
  pc.onconnectionstatechange = () => {
    const st = pc.connectionState;
    clearTimeout(S.discTimer);
    if (S.pc !== pc) return;
    if (st === 'disconnected') S.discAt = S.discAt || Date.now(); else if (st === 'connected') S.discAt = 0;
    if (st === 'connected') onConnected();
    else if (watched()) { if (st === 'disconnected') toast(tr('Koneksi tidak stabil…')); } // pulse yang memulihkannya
    else if (st === 'failed' && plainRetry()) return;
    else if (st === 'failed') lostConnection(REASONS[S.connected ? 'koneksi failed' : 'timeout menyambung']);
    else if (st === 'disconnected') {
      toast(tr('Koneksi tidak stabil…'));
      S.discTimer = setTimeout(() => { if (S.pc === pc && pc.connectionState === 'disconnected') lostConnection(REASONS.lost); }, 10000);
    }
  };
  await pc.setRemoteDescription({ type: 'offer', sdp });
  const ans = await pc.createAnswer();
  await pc.setLocalDescription(ans);
  if (S.pc !== pc) return; // baru selesai sesudah sambungannya ditinggalkan
  const a = { t: 'answer', sdp: ans.sdp };
  if (S.ke) a.mac = BDPake.sdpMac(S.ke, 'answer', ans.sdp); // host memeriksa fingerprint kita dengan kunci yang sama
  wsSend(a);
  for (const c of early) await addCand(pc, c);
}

// Sesi yang sudah jalan lalu putus karena jaringan: coba sambung ulang sebelum menyerah.
//   - Percobaan yang dijawab PC itu: paling banyak RC_MAX.
//   - Yang tidak sampai ke sana, karena jaringan di sini, hubnya, atau jaringan PC itu sedang mati, tidak dihitung: diulang sampai RC_FOR
//     sesudah jaringannya putus. PC itu menunggu sampai ±59 detik sesudahnya (30 detik sampai sesinya dinyatakan putus, lalu backWait di
//     sessafter.go), jadi percobaan terakhir masih sempat sampai.
const RC_MAX = 3;
const RC_FOR = 55000, RC_PAUSE = 3000; // ms
// Kapan jaringannya putus: data terakhir yang diterima, atau ±6 detik sebelum browser menyebutnya "disconnected". Jendela yang
// diperkecil jarang memeriksa datanya, jadi catatannya hanya dipakai bila masuk akal.
function lostAt() {
  const now = Date.now(), at = S.discAt;
  if (watched()) return S.pulse.since || S.pulse.at;
  if (!at) return now;
  return S.aliveAt && S.aliveAt > at - 8000 ? Math.min(S.aliveAt, at) : at - 6000;
}
const RC_REASONS = new Set(['offline', 'host-offline', 'internal', 'rate-limit']); // layak dicoba lagi
// PC itu baru saja dimatikan dari jendela ini. FarGrip versi lama di sana tidak pamit, jadi sambungan yang putus sesudahnya berarti ia mati,
// dan tidak ada yang perlu disambung ulang.
const turnedOff = () => !!S.offAt && Date.now() - S.offAt < 120000;
function lostConnection(msg) {
  if (S.term && S.connected) return termLost(msg);
  if (turnedOff()) return endSession(REASONS['pc dimatikan']);
  if (S.reconnecting && !S.connected) return retryConnect(msg); // jalur langsung percobaan ini gagal: percobaan berikutnya
  if (!S.connected || !S.conn) return endSession(msg);
  comeBack();
  retryConnect(msg);
}
// yang diingat dari sesi yang putus, untuk percobaan menyambung ulang
function comeBack() {
  S.rc = 0;
  S.rcEnd = lostAt() + RC_FOR;
  S.backKe = S.ke; // kunci sesi yang putus
  S.lastBase = S.base;
}
// soon = PC itu baru saja terdaftar lagi di hub: tidak perlu menunggu
function retryConnect(msg, soon) {
  const missed = S.reconnecting && !S.reached, left = S.rcEnd - Date.now();
  if (missed ? left <= 0 : S.rc >= RC_MAX) { S.reconnecting = false; S.rc = 0; diagEvent({ t: 'fail', reason: reasonCode(msg), phase: 'putus' }); return endSession(msg); }
  if (!missed) S.rc++;
  cleanup(true);
  S.reconnecting = true; S.opened = S.reached = false;
  waitNote(missed ? tr('Koneksi putus dan belum bisa disambung lagi. Masih dicoba sampai ±{s} detik lagi…', { s: Math.max(5, Math.ceil(left / 5000) * 5) })
    : tr('Koneksi putus. Menyambung ulang ({n}/{max})…', { n: S.rc, max: RC_MAX }));
  clearTimeout(S.rcTimer);
  S.rcTimer = setTimeout(dialAgain, soon ? 300 : missed ? Math.min(RC_PAUSE, Math.max(left, 0)) : 1500 * S.rc);
}
// pesan di atas gambar terakhir selama sambungannya putus, dengan tombol untuk berhenti
function waitNote(text) {
  const w = $('#waiting'), stop = document.createElement('button');
  w.hidden = false;
  w.classList.add('over');
  w.textContent = text;
  stop.type = 'button'; stop.className = 'wait-stop'; stop.textContent = tr('Berhenti mencoba');
  stop.onclick = () => endSession('');
  w.append(stop);
}
function waitDone() { $('#waiting').hidden = true; $('#waiting').classList.remove('over'); }
function dialAgain() {
  if (!S.reconnecting || S.connected) return;
  clearTimeout(S.rcTimer); clearTimeout(S.connTimer);
  if (S.ws) { const w = S.ws; S.ws = null; try { w.close(); } catch { /* */ } }
  const c = S.conn;
  connect(c.id, c.password, c.base, c.acct);
}
// jaringan perangkat ini kembali: jangan menunggu jedanya, atau soket yang dibuka selagi jaringannya mati
window.addEventListener('online', () => { if (S.reconnecting && !S.opened) dialAgain(); });

// ---------------- jaringan berganti di tengah sesi ----------------
// VPN yang dimatikan, dinyalakan, atau pindah lokasi mematikan jalur langsungnya tanpa kabar, dan browser baru menyebutnya "disconnected" ±7
// detik kemudian. Jalurnya dianggap mati bila:
//   - tidak ada satu byte pun yang datang, juga bukan jawaban atas pertanyaan kecil dari sini (probe). Browser bisa tetap menyebutnya
//     "connected": PC itu masih menjawab pemeriksaannya dari alamat yang baru, sementara gambarnya dikirim ke alamat yang lama;
//   - yang dikirim dari sini tidak sampai, sementara gambarnya terus datang: VPN yang baru menyala hanya mengubah jalan keluarnya. PC itu
//     yang mengabarkannya ("deaf"), atau browser ("disconnected").
// PC itu lalu diketuk lewat hub, dan sesi yang lama dibiarkan. Bila ia menjawab padahal jalurnya masih mati, sesinya diteruskan di jalur yang
// baru (resume), atau untuk PC versi lama pindah ke sambungan yang baru (moveTo). Bila jalurnya hidup lagi, jaringannya hanya tersendat:
// ketukannya dibatalkan, dan tidak ada yang terlihat.
const PULSE = 250, PULSE_SOON = 100; // ms antarpemeriksaan, dan selama jawaban PC itu ditunggu
const ASK_MAX = 4; // pertanyaan selama satu diam
const ASK_AT = 400, ASK_WAIT = 450; // ms tanpa data sebelum PC itu ditanya, lalu paling sedikit selama ini jawabannya ditunggu
const HINT_FOR = 6000, HINT_ASK = 100, HINT_WAIT = 150, HINT_STILL = 250, ECHO_WAIT = 500, ECHO_EACH = 400; // ... bila ada tanda jaringannya berganti (hint)
const QUIET = 1500, QUIET_NOTE = 4000; // ms: PC versi lama, yang tidak menjawab pertanyaannya; dan sebelum orangnya diberi tahu
const BEATS = 10; // sesi yang belum pernah teratur mengirim data tidak bisa dinilai diam
const KNOCK_OPEN = 4000, KNOCK_REPLY = 8000; // ms menunggu hub terbuka, lalu jawaban PC itu
const KNOCK_MAX = 4; // per menit: ketukan yang dibatalkan dihitung PC itu sebagai password yang salah, dan sesudah lima ia menolak
const REFUSED_FOR = 15000; // ms: ketukannya ditolak, mis. passwordnya diganti selagi sesi ini jalan. Jalur yang lama masih boleh hidup lagi
const RESUME_WAIT = 8000, RESUME_MAX = 2; // ms sampai jalur barunya harus jalan, dan berapa kali boleh gagal sebelum sesinya dibuka ulang
const FIRST_CAND = 150; // ms: alamat pertama PC itu biasanya datang 10 sampai 40 ms sesudah offer-nya
// watched: sesi ini dipulihkan oleh pulse. Bukan yang disetujui tanpa password: menyambung ulang berarti bertanya lagi ke orang di sana.
const watched = () => S.connected && !!S.pulse && S.pulse.beats >= BEATS && S.auth.mode !== 'ask';

async function received(pc) {
  let n = 0, rtt = 0, pair = '';
  try {
    const r = await pc.getStats();
    r.forEach((s) => {
      if (s.type !== 'transport') return;
      n += s.bytesReceived || 0;
      const p = r.get(pair = s.selectedCandidatePairId);
      if (p && p.currentRoundTripTime) rtt = p.currentRoundTripTime * 1000;
    });
  } catch { /* */ }
  return { n, rtt, pair };
}
// yang dikirim dari sini tidak sampai ke PC itu. Kabar PC itu bisa baru tiba sesudah jalurnya hidup lagi, tepat sebelum pencabutannya
const unheard = (pc, p) => (p.deaf && Date.now() - p.deaf > 200) || pc.connectionState === 'disconnected' || pc.connectionState === 'failed';
// tanda dari luar bahwa jaringan salah satu ujungnya baru berganti: PC itu mendaftar lagi ke hub, koneksi kita ke hub putus, atau browsernya
// mengabarkan jaringan lain. Sesinya belum tentu ikut mati, jadi PC itu hanya ditanya lebih cepat. here = jaringan di sini yang berganti: gambarnya
// bisa masih datang lewat jalan yang lama sementara tidak satu pun yang dikirim dari sini sampai, jadi jawabannya sendiri yang ditunggu.
function hint(here) {
  const p = S.pulse;
  if (!p || !S.connected) return;
  p.hint = Date.now();
  if (here) {
    if (hostHas('jam')) {
      p.here = p.echoAt = p.hint; p.echo = performance.now(); p.probes = 0;
      S.hush = true; // sampai jawabannya datang
    }
    if (p.door && !p.door.ws) p.door.retry(); // soket yang sedang dibuka masih lewat jaringan yang lama
  }
  pulse();
}
const moved = () => hint(true);
window.addEventListener('online', moved);
window.bdMoved = moved; // aplikasi Windows: rute PC ini berganti (watchRoute)
// Kabar ini juga datang bila yang berganti hanya taksiran kecepatannya. Jenis jaringannya (Wi-Fi, seluler) hanya disebut di HP
if (navigator.connection && navigator.connection.addEventListener) {
  let type = navigator.connection.type;
  navigator.connection.addEventListener('change', () => { const was = type; type = navigator.connection.type; if (type !== was) moved(); });
}

// probe: pertanyaan yang selalu dijawab PC itu (host.clock). Diulang selama belum ada apa pun yang datang: satu paket yang hilang bukan jalur mati.
function probe() {
  const c = S.ch.ctrl;
  if (!c || c.readyState !== 'open' || !hostHas('jam')) return false;
  try { c.send(JSON.stringify({ t: 'jam', c: performance.now() })); } catch { return false; }
  return true;
}
// ask: ditanyakan lagi bila belum dijawab, tetapi tidak terus-menerus: lihat hush
function ask(p, now) {
  if (!hostHas('jam')) return false;
  if (p.probes < ASK_MAX && now - p.probed >= 1.5 * PULSE_SOON) { probe(); p.probed = now; p.probes++; }
  return true;
}
// mute: jaringan di sini berganti, dan pertanyaan sesudahnya tidak dijawab. Koneksi ke hub sering putus sedikit lebih dulu daripada jalurnya, jadi
// sesudah dijawab pun PC itu masih ditanya lagi tiap ECHO_EACH, sampai HINT_FOR sesudah tandanya.
function mute(p, now) {
  if (now - p.here > HINT_FOR) { p.echo = 0; return false; }
  if (!p.echo) {
    if (now - p.echoed < ECHO_EACH) return false;
    p.echo = performance.now(); p.echoAt = now; p.probes = 0;
  }
  return ask(p, now) && now - p.echoAt >= Math.max(ECHO_WAIT, 2 * p.rtt + 100);
}
// silent: jalurnya sudah diam terlalu lama (ms still)
function silent(p, now) {
  const still = now - p.at, soon = now - p.hint < HINT_FOR;
  if (still < (soon ? HINT_ASK : ASK_AT)) { p.asked = 0; return false; }
  if (soon && p.gap <= 1.5 * PULSE && still >= HINT_STILL) return true; // gambarnya tadi deras, dan berhenti persis saat jaringannya berganti
  if (!ask(p, now)) return still >= Math.max(QUIET, 2 * p.gap);
  p.asked = p.asked || now;
  return now - p.asked >= Math.max(soon ? HINT_WAIT : ASK_WAIT, 1.5 * p.rtt + 50) * (soon ? 1 : p.care);
}
async function pulse() {
  const pc = S.pc, p = S.pulse;
  if (!pc || !p || p.busy) return;
  p.busy = true;
  const { n: bytes, rtt, pair } = await received(pc);
  p.busy = false;
  if (S.pulse !== p) return;
  const now = Date.now(), slept = now - p.seen > 5000; // perangkat ini baru bangun: diamnya dihitung dari sekarang
  p.seen = now;
  if (rtt) p.rtt = rtt;
  if (bytes > p.bytes) {
    if (!p.since) p.gap = Math.max(p.gap * 0.95, Math.min(now - p.at, QUIET)); // jarak yang biasa: layar yang diam bisa hanya mengirim sedetik sekali
    p.bytes = bytes; p.at = S.aliveAt = now; p.beats++; p.asked = 0;
    if (!p.echo) p.probes = 0;
  } else if (slept) { p.at = Math.max(p.at, now - ASK_AT); p.asked = 0; }
  if (!watched()) return;
  if (p.again) { // jalur barunya dipakai begitu browser memilihnya: pasangan itu sudah terbukti dua arah. Yang lama bisa masih mengirim gambar
    if (!p.again.ready || !pair || pair === p.pair) { clearTimeout(p.soon); p.soon = setTimeout(pulse, PULSE_SOON); } else if (now === p.at) resumed(p.again);
  } else p.pair = pair;
  const dead = !!p.again || unheard(pc, p) || mute(p, now) || silent(p, now);
  if (!dead) {
    if (now === p.at && (!p.echo || now - p.echoAt < p.rtt + 150 && p.echoed > p.here)) { // datanya jalan, dan yang dikirim dari sini sampai
      if (p.since && p.knocked) p.care = Math.min(3, p.care * 1.5); // hanya tersendat, dan PC itu sudah terlanjur diketuk: lain kali lebih sabar
      p.since = p.knocked = 0; p.refused = '';
      if (S.hush) unhush();
      knockStop();
      if (p.note) { p.note = false; waitDone(); }
    } else if (p.asked || p.echo) { // jawabannya ditunggu. Yang terlambat, atau tepat sesudah tandanya: soket ke hub sudah dibuka, tanpa meminta apa pun
      if (now - p.hint < PULSE || now - (p.asked || p.echoAt) >= PULSE_SOON + p.rtt) { door(p); S.hush = S.hush || now > p.at; }
      clearTimeout(p.soon);
      p.soon = setTimeout(pulse, PULSE_SOON);
    }
    return;
  }
  if (turnedOff()) { endSession(REASONS['pc dimatikan']); return; }
  p.since = p.since || (unheard(pc, p) || p.echo ? now : p.at);
  S.hush = true;
  const gone = now - p.since;
  if (gone >= RC_FOR) { const why = REASONS['koneksi failed']; diagEvent({ t: 'fail', reason: reasonCode(why), phase: 'putus' }); endSession(why); return; }
  if (p.refused && gone >= REFUSED_FOR) { endSession(refusedAgain(p.refused)); return; }
  if (gone >= QUIET_NOTE && !p.note) { p.note = true; waitNote(tr('Koneksi putus. Menyambung ulang…')); }
  p.knocks = p.knocks.filter((t) => now - t < 60000);
  if (!S.knock && !p.again && !p.refused && p.knocks.length < KNOCK_MAX) knock(p);
}

// door = soket ke hub untuk ketukan berikutnya, dengan bukti kita yang sudah disiapkan. Membukanya butuh 2 sampai 4 kali bolak-balik, jadi
// dimulai selagi belum pasti. Paket pertamanya bisa hilang selagi jaringannya berganti, dan baru dikirim lagi 1 sampai 3 detik kemudian: yang
// belum terbuka dalam DOOR_TRIES ditutup dan dibuka lagi. Bersamaan tidak bisa: browser membuka WebSocket ke satu alamat satu per satu.
const DOOR_TRIES = [400, 700, 1200, 2000, 4000]; // ms
function door(p) {
  if (p.door && !p.door.gone) return p.door;
  const c = S.conn, d = p.door = { ws: null, base: '', gone: false, tries: 0, auth: authStart(c.id, c.password, c.acct) };
  d.open = new Promise((ok) => {
    d.ok = ok;
    const add = () => {
      if (d.gone || d.ws) return;
      const n = d.tries++, other = n % 2 ? wayRound(S.base, c.id, !!c.base) : ''; // alamatnya di jaringan bisa ikut mati
      const base = other || S.base, ws = d.now = new WebSocket(base + '/ws/client');
      // jaringan di sini tidak berganti: yang lambat hanya jauh
      const t = setTimeout(next, Math.max(DOOR_TRIES[Math.min(n, DOOR_TRIES.length - 1)], p.here && Date.now() - p.here < HINT_FOR ? 0 : 6 * p.rtt + 200));
      function next() { clearTimeout(t); if (d.now !== ws) return; ws.onopen = ws.onclose = null; try { ws.close(); } catch { /* */ } d.now = null; add(); }
      d.retry = next;
      ws.onopen = () => { clearTimeout(t); dropApp(d); d.ws = ws; d.base = base; ok(d); };
      ws.onclose = () => { clearTimeout(t); if (d.ws === ws) shutDoor(d); else if (d.now === ws) { d.now = null; setTimeout(add, 100); } }; // gagal seketika
    };
    add();
    if (APP && !WEB) { // keduanya dicoba: hub yang hanya terjangkau lewat proxy Windows tetap dibuka Chromium
      const app = d.app = new AppSocket([S.base, wayRound(S.base, c.id, !!c.base)].filter(Boolean));
      app.onopen = () => {
        const ws = d.now;
        d.now = null; d.ws = app; d.base = app.base;
        if (ws) { ws.onopen = ws.onclose = null; try { ws.close(); } catch { /* */ } }
        ok(d);
      };
      app.onclose = () => { d.app = null; if (d.ws === app) shutDoor(d); };
    }
  });
  return d;
}
function dropApp(d) { const a = d.app; d.app = null; if (a && a !== S.ws) { a.onclose = null; a.close(); } }
function shutDoor(d) {
  const ws = d.ws || d.now;
  dropApp(d);
  d.gone = true; d.now = null;
  if (ws && ws !== S.ws) { ws.onopen = ws.onclose = ws.onmessage = null; try { ws.close(); } catch { /* */ } }
  if (S.pulse && S.pulse.door === d) S.pulse.door = null;
  d.ok(null);
}
// hush: jalurnya mati. Kanal datanya hanya boleh menitipkan satu paket sampai yang terakhir dijawab, dan yang tidak dijawab diulang browser dengan
// jeda 0,4, 0,8, 1,6, lalu 3 detik: yang dititipkan sekarang bisa baru sampai beberapa detik sesudah gambarnya kembali. Karena itu klik dan
// ketikan disimpan di sini (S.quiet), dan gerak mouse tidak dikirim.
// unhush: jalurnya hidup lagi. Yang dikirim tepat sebelum jalurnya diketahui mati disalin lagi lewat kanal "move" (copyIn, yang dijalankan PC itu
// tepat sekali), lalu yang disimpan dikirim berurutan, masing-masing didahului posisi mouse saat itu, dan terakhir posisinya sekarang. Beberapa
// pertanyaan kecil sesudahnya membuat browser langsung mengulang yang hilang.
function unhush() {
  const mv = S.mv, c = S.ch.input, move = S.ch.move, kept = S.quiet.splice(0), lost = Date.now() - 300 - Math.max(0, Date.now() - S.pulse.since);
  S.hush = false;
  if (mv && c && c.readyState === 'open' && !S.viewOnly) {
    const fast = move && move.readyState === 'open', now = mv.wait;
    if (fast) {
      mv.copy = mv.log.filter((e) => e.t >= lost).slice(-24).map((e) => ({ n: e.n, a: e.a, at: e.at, left: COPIES }));
      copySend(mv);
    }
    mv.wait = null;
    for (const [at, a] of kept) {
      if (at) { c.send(JSON.stringify(at)); mv.last = at; }
      putIn(a);
    }
    if (now) {
      mv.wait = mv.last = now;
      if (fast) move.send(JSON.stringify([...now, mv.acts]));
      settleSoon(mv);
    }
  }
  for (let i = 0; i < 5; i++) setTimeout(probe, 15 * i);
}

async function knock(p) {
  const k = S.knock = { ws: null, timer: 0, n: 0 }, on = () => S.knock === k, d = k.door = door(p);
  // selesai: yang berikutnya dimulai pulse sesudah ms, bila datanya masih diam
  const again = (ms) => { if (on()) { knockStop(); S.knock = k; k.timer = setTimeout(() => { if (on()) S.knock = null; }, ms); } };
  k.timer = setTimeout(again, KNOCK_OPEN, 0);
  const open = await d.open;
  if (!on()) return;
  if (!open) return again(300);
  const ws = k.ws = d.ws;
  k.base = d.base; k.way = findWay(true); // VPN di sini sendiri bisa baru dinyalakan atau dimatikan: jalan kabelnya dicari lagi
  // satu permintaan; buktinya sekali pakai
  const ask = async (auth) => {
    auth = await auth;
    if (!on() || ws.readyState !== 1) return;
    if (auth.err) return again(5000);
    clearTimeout(k.timer);
    k.timer = setTimeout(again, KNOCK_REPLY, 0);
    k.auth = auth; p.knocked = k.at = Date.now();
    p.knocks.push(k.at);
    ws.send(JSON.stringify(auth.msg));
  };
  const fresh = () => authStart(S.conn.id, S.conn.password, S.conn.acct);
  ws.onclose = () => { if (k.ws === ws) again(300); };
  ws.onmessage = async (ev) => {
    const m = JSON.parse(ev.data);
    if (!on() || k.ws !== ws) return;
    if (m.t === 'pake') {
      const { n } = await received(S.pc); // bisa baru saja hidup lagi: pulse yang membatalkan ketukannya
      if (!on() || k.ws !== ws || (n > p.bytes && !p.echo && !unheard(S.pc, p))) return;
      p.knocks = p.knocks.filter((t) => t !== k.at); // dijawab dengan benar, jadi tidak dihitung salah
      if (hostHas('resume') && S.ke && p.failed < RESUME_MAX) resume(k, m); else moveTo(k, m);
    } else if (m.t === 'bye' || m.t === 'error' || m.t === 'reject') {
      if (!RC_REASONS.has(m.reason)) { p.refused = m.reason || 'bad-request'; knockStop(); return; }
      if (m.reason !== 'rate-limit') p.knocks = p.knocks.filter((t) => t !== k.at); // tidak sampai ke PC itu, jadi tidak dihitungnya
      if (m.reason === 'rate-limit' || ++k.n > 12) return again(RC_PAUSE); // hub menerima 20 permintaan semenit
      clearTimeout(k.timer);
      if (m.reason === 'host-offline') return ask(fresh()); // PC itu baru saja terdaftar lagi
      k.timer = setTimeout(() => ask(fresh()), Math.min(RC_PAUSE, 300 * 1.4 ** k.n)); // belum terdaftar lagi
    }
  };
  ask(d.auth);
}
function knockStop() {
  const k = S.knock;
  S.knock = null;
  if (k) clearTimeout(k.timer);
  const d = (k && k.door) || (S.pulse && S.pulse.door);
  if (d) shutDoor(d);
}

// resume meneruskan sesi ini lewat sambungan k, yang sudah dijawab PC itu dengan m. Yang diganti hanya jalurnya (resume_windows.go): gambarnya
// berlanjut di video yang sama, dan kanalnya tetap terbuka. PC itu boleh membuka sesi baru saja, mis. karena sesi ini sudah ditutupnya;
// itu dikenali dari sidik jari enkripsinya (onResume).
function resume(k, m) {
  const p = S.pulse, r = authFinish(k.auth, m);
  if (r.err) { p.refused = r.err; knockStop(); return; }
  S.knock = null; clearTimeout(k.timer);
  p.door = null; // soketnya sekarang milik sesi ini
  const ws = k.ws, a = p.again = { k, ke: r.key, old: S.ws, early: [], came: null, ready: false, chain: Promise.resolve() };
  S.ws = ws; S.auth = k.auth; S.base = k.base;
  ws.onopen = null;
  ws.onclose = () => { if (S.ws === ws) { if (p.again === a) giveUp(a); else moved(); } };
  ws.onmessage = (ev) => {
    if (S.ws !== ws) return;
    const n = JSON.parse(ev.data);
    if (n.t === 'ice' && p.again === a && !a.ready) { if (n.candidate) { a.early.push(n.candidate); if (a.came) a.came(); } return; }
    a.chain = a.chain.then(() => (S.ws !== ws ? null : S.pulse && S.pulse.again === a ? onResume(a, n) : onSignal(n))).catch((e) => { console.error(e); giveUp(a, true); });
  };
  a.timer = setTimeout(giveUp, RESUME_WAIT, a, true);
  wsSend({ t: 'pake-ok', conf: r.conf, mac: BDPake.backMac(S.ke, r.conf), resume: true });
}
const fingerprintOf = (sdp) => (/^a=fingerprint:(.+)$/m.exec(sdp || '') || [])[1];
async function onResume(a, m) {
  if (m.t === 'ice') { if (m.candidate) await addCand(S.pc, m.candidate); return; }
  if (m.t === 'pending') return;
  if (m.t !== 'offer') return giveUp(a, false, m.reason);
  if (!BDPake.sdpMacOK(a.ke, 'offer', m.sdp, m.mac)) { wsSend({ t: 'bye' }); return giveUp(a, true); }
  const pc = S.pc, hub = relayICE(m.ice);
  S.ke = a.ke; // bukti berikutnya memakai kunci ini
  if (a.old) { const w = a.old; a.old = null; w.onclose = null; try { w.close(); } catch { /* */ } } // baru sekarang: PC itu sudah melepas sambungan lamanya
  if (fingerprintOf(m.sdp) !== fingerprintOf(pc.remoteDescription && pc.remoteDescription.sdp)) return startOver(a, m);
  let way = await a.k.way;
  if (way) way = await askWay({ id: way.id, hub }, true);
  if (way && !Array.isArray(way.ice)) way = null;
  if (S.pulse.again !== a) return;
  if (way) way.hubs = relayHosts(hub);
  S.wayUp = way;
  const conf = iceConf(way, hub);
  if (!way) conf.iceServers.push(...stunOf(hub));
  pc.setConfiguration({ ...pc.getConfiguration(), iceTransportPolicy: 'all', ...conf });
  pc.onicecandidate = (e) => offerCand(way, e.candidate, (c) => wsSend({ t: 'ice', candidate: c }), () => S.pulse && S.pulse.again === a);
  await pc.setRemoteDescription({ type: 'offer', sdp: m.sdp });
  const answer = await pc.createAnswer();
  if (!S.pulse || S.pulse.again !== a) return;
  wsSend({ t: 'answer', sdp: answer.sdp, mac: BDPake.sdpMac(S.ke, 'answer', answer.sdp) });
  // Soket barunya dipasangkan Chromium dengan semua alamat PC itu yang dikenalnya, dan yang lama baru dilupakannya begitu alamat pertama untuk
  // jalur yang baru datang. Yang lama sudah mati, dan mencobanya satu per satu butuh setengah detik lebih: alamat baru itu ditunggu dulu
  if (!a.early.length) await new Promise((ok) => { a.came = ok; setTimeout(ok, FIRST_CAND); });
  for (const c of a.early.splice(0)) await addCand(pc, c);
  await pc.setLocalDescription(answer);
  a.ready = true;
  for (const c of a.early.splice(0)) await addCand(pc, c);
  const ice = pc.sctp && pc.sctp.transport && pc.sctp.transport.iceTransport;
  if (ice) ice.onselectedcandidatepairchange = () => pulse();
}
// resumed: datanya datang lagi lewat jalur yang baru
function resumed(a) {
  const p = S.pulse;
  clearTimeout(a.timer);
  p.again = null; p.failed = p.echo = p.here = p.deaf = p.asked = p.probes = p.knocked = p.hint = 0;
  bdLend.moved();
}
// giveUp: percobaan meneruskan ini gagal, dan pulse mengetuk lagi. tired = jalurnya tidak jadi walau PC itu menjawab: sesudah RESUME_MAX kali
// sesinya dibuka ulang (moveTo). why = PC itu atau hub yang menolaknya.
function giveUp(a, tired, why) {
  const p = S.pulse;
  if (!p || p.again !== a) return;
  clearTimeout(a.timer);
  p.again = null;
  if (tired) p.failed++;
  if (why && !RC_REASONS.has(why) && why !== 'timeout menyambung') p.refused = why;
  const w = S.ws;
  S.ws = a.old; // yang lama belum ditutup bila PC itu belum menjawab
  if (w) { w.onclose = w.onmessage = null; try { w.close(); } catch { /* */ } }
  pulse();
}
// startOver: PC itu tidak bisa meneruskan, dan membuka sesi baru di sambungan ini dengan offer m
function startOver(a, m) {
  const ws = S.ws, k = a.k;
  clearTimeout(a.timer); S.pulse.again = null;
  comeBack();
  S.ws = null; // tidak ikut ditutup
  cleanup(true);
  S.rc = 1;
  S.reconnecting = S.opened = S.reached = true; S.round = ''; S.blocked = false;
  waitNote(tr('Koneksi putus. Menyambung ulang…'));
  S.way = k.way; S.cable = null;
  attach(ws, S.conn.id, k.auth, k.base);
  S.ke = a.ke; S.proved = true; S.early = a.early;
  phase('ice');
  return onOffer(m.sdp, m.ice);
}

// moveTo memindahkan sesi ini ke sambungan k, yang sudah dijawab PC itu dengan m
function moveTo(k, m) {
  S.knock = null; clearTimeout(k.timer);
  S.pulse.door = null; // soketnya dipakai sambungan yang baru
  comeBack();
  cleanup(true);
  S.rc = 1;
  S.reconnecting = S.opened = true; S.round = ''; S.blocked = false;
  waitNote(tr('Koneksi putus. Menyambung ulang…'));
  S.way = k.way; S.cable = null;
  attach(k.ws, S.conn.id, k.auth, k.base);
  k.ws.onopen = null;
  k.ws.onmessage({ data: JSON.stringify(m) });
}

function fail(msg) {
  if (msg === REASONS['no-peer'] && S.round && !S.opened && !S.connected) { // sekali lagi, lewat hub
    const c = S.conn, w = S.ws;
    clearTimeout(S.connTimer);
    S.ws = null; if (w) { try { w.close(); } catch { /* */ } }
    connect(c.id, c.password, c.base, c.acct, 'blocked');
    return;
  }
  // hub juga tidak mengenal PC itu, atau tidak terjangkau: yang perlu dibetulkan tetap jalannya di jaringan
  if (S.blocked && !S.connected && (msg === REASONS.offline || msg === REASONS['no-hub'])) msg = REASONS['no-peer'];
  // PC itu terlihat di jaringan, tapi hub yang harus memastikannya tidak bisa (acctBase)
  if (!S.connected && S.auth && S.auth.detour && (msg === REASONS.offline || msg === REASONS['no-hub'])) msg = REASONS['acct-unverified'];
  if (S.reconnecting) { retryConnect(msg); return; }
  if (!S.connected && msg) diagEvent({ t: 'fail', reason: reasonCode(msg), phase: 'sambung', term: !!S.term });
  setStatus(msg, true);
  if (SESSION && !S.connected) { cleanup(); post({ cmd: 'destroy' }); return; } // galat sudah dikabarkan ke dasbor
  $('#go').disabled = false;
  if (!APP && msg === REASONS['need-password']) $('#fpw').focus();
  if (S.connected) endSession(msg); else cleanup();
}

// Pamit ke PC itu lewat hub dan lewat kanal langsung: hub bisa saja sedang putus, sementara sesinya sendiri jalan.
// again = jaringannya yang putus, dan jendela Remote sedang menyambung ulang: tanpa pamit lewat hub (hub mengabari bahwa kita putus),
// supaya PC itu menunggu kita dan tidak langsung mengganti password atau terkunci.
function sayBye(again) {
  if (!S.pc && !S.ws) return;
  if (!again) wsSend({ t: 'bye' });
  const c = S.ch.ctrl;
  if (c && c.readyState === 'open') { try { c.send(JSON.stringify(again ? { t: 'bye', again: true } : { t: 'bye' })); } catch { /* */ } }
}

// kode sebab dari pesan galat (REASONS); pesan lain tidak dikirim apa adanya
const reasonCode = (msg) => Object.keys(REASONS).find((k) => REASONS[k] === msg) || (msg ? 'lain' : '');
function diagEvent(ev) { if (window.bdFeedback) bdFeedback.diag(ev); }
const median = (a) => { if (!a.length) return 0; const b = [...a].sort((x, y) => x - y), m = b.length >> 1; return b.length % 2 ? b[m] : (b[m - 1] + b[m]) / 2; };
const mean = (a) => (a.length ? a.reduce((x, y) => x + y, 0) / a.length : 0);
// sessionDiag: ringkasan sesi yang baru selesai (hanya angka; tanpa ID / nama PC itu)
function sessionDiag() {
  const q = S.q;
  S.q = null;
  if (!q) return;
  const dur = (Date.now() - q.t0) / 1000;
  if (dur < 5) return;
  const ev = { t: 'session', dur: Math.round(dur), term: !!S.term, via: S.term ? 'terminal' : q.via || '?' };
  if (!S.term && q.fps.length) {
    Object.assign(ev, { rtt: Math.round(median(q.rtt)), fps: Math.round(mean(q.fps)), kbps: Math.round(mean(q.kbps)), res: q.res,
      enc: (S.info && S.info.encoder) || '' });
    if (q.lag.length) Object.assign(ev, { lag: Math.round(mean(q.lag)), fast: Kilat.on });
  }
  diagEvent(ev);
}
// snapshot kualitas sesi untuk laporan bug dari jendela sesi
function sessionSnap() {
  const q = S.q;
  if (!q) return null;
  const last = (a) => (a.length ? Math.round(a[a.length - 1]) : '');
  return { via: q.via, rtt: String(last(q.rtt)), fps: String(last(q.fps)), kbps: String(last(q.kbps)), res: q.res,
    enc: (S.info && S.info.encoder) || '', ver: (S.info && S.info.version) || '' };
}

function cleanup(again) {
  S.seq++;
  clearInterval(S.pulseTimer); knockStop();
  if (S.pulse && S.pulse.again) clearTimeout(S.pulse.again.timer);
  S.pulse = null;
  if (S.connected) { sessionDiag(); if (again) holdPicture(); }
  Kilat.close();
  if (!again) { dropPicture(); $('#waiting').classList.remove('over'); }
  S.q = null;
  S.wall = null;
  $('#modBar').hidden = true; modClear();
  clearInterval(S.statsTimer);
  clearTimeout(S.connTimer);
  clearTimeout(S.discTimer);
  fileQ.queue = [];
  DL.on = false; DL.parts = [];
  $('#secureNote').hidden = true;
  $('#elevNote').hidden = true;
  $('#awayNote').hidden = true;
  $('#stallNote').hidden = true;
  clearInterval(S.idleTimer);
  if (S.term) termCleanup();
  clipDown(again);
  releaseKeys();
  bdLend.down(again);
  sayBye(again);
  if (S.pc) { const pc = S.pc; setTimeout(() => { try { pc.close(); } catch { /* */ } }, 150); }
  if (S.ws) { const w = S.ws; S.ws = null; try { w.close(); } catch { /* */ } }
  S.pc = null; S.ch = {}; S.connected = false; S.game = false; S.last = null; S.net = null; S.src = null; S.slowFor = 0; S.audioRx = null; S.videoRx = null; S.lastA = null; S.lossAvg = 0;
  S.secure = false; S.clipInit = false;
  clearTimeout(S.privT); S.privBusy = '';
  clearTimeout(S.blockAsk); S.blockAsk = 0; S.block = false; renderBlock();
  if (!again) privForget();
  fmReset();
  if (document.pointerLockElement) document.exitPointerLock();
}

function endSession(msg) {
  post({ cmd: 'peer', id: '' }); // PC itu boleh menyambung ke sini lagi
  S.reconnecting = false; S.rc = S.offAt = 0; clearTimeout(S.rcTimer);
  const had = !!S.pc, stay = privDrop();
  cleanup();
  // jendela sesi: tutup (beri waktu pamit terkirim), dasbor yang memberi kabar
  if (SESSION) { hook('ended', msg, reasonCode(msg), stay); setTimeout(() => post({ cmd: 'destroy' }), had ? 200 : 0); return; }
  postTheme();
  post({ cmd: 'caption', on: APP }); // aplikasi: shell punya title bar HTML sendiri
  post({ cmd: 'capture', on: false });
  post({ cmd: 'title', text: '' });
  if (S.appFull) post({ cmd: 'fullscreen', on: false });
  if (document.fullscreenElement) document.exitFullscreen().catch(() => {});
  $('#session').hidden = true;
  if (APP || WEB) $('#shell').hidden = false; else $('#home').hidden = false;
  document.body.classList.add('dash');
  $('#go').disabled = false;
  $('#fpw').value = ''; // HP yang dipinjam orang lain tidak langsung bisa tersambung lagi
  document.title = 'FarGrip';
  S.viewOnly = false; S.hostViewOnly = false; S.opts = null; S.netWarned = false; S.slowSaid = false; S.vpnSaid = false; S.vpnFar = 0; S.encSaid = false; S.net = null; S.src = null;
  $('#bView').classList.remove('on');
  if (!WEB) setStatus(msg || '', !!msg); // situs hub: dasbor yang menampilkan alasannya (ended)
  renderRecent();
  hook('ended', msg, reasonCode(msg), stay);
}

function onConnected() {
  if (S.connected) return;
  S.connected = true; S.discAt = S.aliveAt = 0;
  S.wayUp = S.cable; S.cable = null;
  // ringkasan kualitas sesi untuk data diagnostik (dikirim saat sesi selesai, bila diizinkan)
  S.q = { t0: Date.now(), rtt: [], fps: [], kbps: [], lag: [], via: '', res: '' };
  if (S.term) return termConnected();
  if (S.reconnecting) { S.reconnecting = false; S.rc = 0; } else { pcWindow(); webKeys(); }
  $('#home').hidden = true;
  document.body.classList.remove('dash');
  if (APP || WEB) { $('#shell').hidden = true; post({ cmd: 'caption', on: true }); }
  $('#session').hidden = false;
  $('#waiting').hidden = false; $('#waiting').textContent = tr('Menunggu gambar…');
  setStatus('');
  stage.focus();
  postCapture(); // Pengaturan › Keyboard
  saveRecent(S.id, '');
  S.statsTimer = setInterval(updateStats, 1000);
  S.pulse = { bytes: 0, at: Date.now(), seen: Date.now(), since: 0, gap: 0, beats: 0, deaf: 0, note: false, refused: '', knocks: [],
    rtt: 0, asked: 0, probes: 0, probed: 0, hint: 0, here: 0, echo: 0, echoAt: 0, echoed: 0, care: 1, knocked: 0, door: null, again: null, failed: 0 };
  S.hush = false; S.quiet = [];
  S.pulseTimer = setInterval(pulse, PULSE);
  S.lastIn = Date.now();
  S.idleTimer = setInterval(idleCheck, 10000);
  if (!S.clipInit) { S.hostMute = false; S.priv = ''; S.privKeep = pcGet().keep || false; } // selain itu info PC itu sudah mengisinya (pcStart)
  renderSecurity(); renderPriv();
  $('#bSound').classList.toggle('on', !audio.muted);
}

// sambungan yang ditinggalkan mengirim satu gambar hitam terakhir: itu bukan gambarnya
video.addEventListener('playing', () => { if (S.reconnecting && !S.connected) return; waitDone(); dropPicture(); });

// Gambar terakhir tetap tampil selagi menyambung ulang, sampai gambar pertama sambungan yang baru. Tanpa ini layarnya hitam.
function holdPicture() {
  const c = document.createElement('canvas');
  c.width = video.videoWidth; c.height = video.videoHeight;
  if (!c.width || !c.height) return;
  c.getContext('2d').drawImage(video, 0, 0);
  c.toBlob((b) => { if (b && S.reconnecting) { dropPicture(); video.poster = URL.createObjectURL(b); } }, 'image/jpeg', 0.85);
}
function dropPicture() {
  if (!video.poster) return;
  URL.revokeObjectURL(video.poster);
  video.removeAttribute('poster');
}

// ---------------- data channel ----------------
function setupChannel(dc) {
  if (dc.label === 'term') return termChannel(dc);
  S.ch[dc.label] = dc;
  if (dc.label === 'input') S.mv = { kind: '', seq: 0, acts: 0, clips: 0, x: 0, y: 0, last: null, wait: null, timer: 0, copy: [], copyT: 0, log: [] }; // hitungan sendMove dan copyIn, dari nol untuk tiap sambungan
  if (dc.label === 'ctrl') {
    const opened = S.term ? termSize : applyHostOpts;
    dc.onmessage = (e) => onCtrl(JSON.parse(e.data));
    dc.onopen = opened;
    if (dc.readyState === 'open') opened();
  }
  if (dc.label === 'file') {
    dc.binaryType = 'arraybuffer';
    dc.onmessage = (e) => { if (typeof e.data !== 'string') onDownloadChunk(e.data); else onFileMsg(JSON.parse(e.data)); };
  }
}

function sendIn(...a) {
  S.lastIn = Date.now(); // dipakai "putus otomatis saat idle"
  if (S.viewOnly) return; // mode lihat: tidak mengirim input apa pun
  if (S.hold) { S.hold.push(a); return; } // Ctrl+V menunggu isi clipboard-nya (clip.js): yang sesudahnya ikut menunggu
  rawSend(); // gerakan yang masih menunggu gilirannya mendahului klik dan tombol
  const c = S.ch.input, mv = S.mv;
  if (!c || c.readyState !== 'open') return;
  if (S.hush) { // jalurnya mati: disimpan dengan posisi mouse saat itu, dan dikirim begitu jalurnya hidup (unhush)
    if (a[0] === 'k' && a[3] === 1) return; // ulangan tombol yang ditahan
    S.quiet.push([a[0] === 'm' ? null : mv.wait, a]); mv.wait = null;
    return;
  }
  putIn(a);
}
function putIn(a) {
  const c = S.ch.input, mv = S.mv;
  // Ulangan tombol yang ditahan (±30 kali per detik) dan isi clipboard tidak dihitung di acts: urutannya terhadap gerakan tidak
  // penting, dan satu yang hilang atau besar akan menahan semua gerakan sesudahnya.
  const clip = a[0] === 'c', again = a[0] === 'k' && a[3] === 1, fast = S.ch.move && S.ch.move.readyState === 'open';
  if (again && fast && hostHas('early')) { S.ch.move.send(JSON.stringify(['x', mv.acts + 1, mv.clips, a])); return; }
  if (a[0] === 'm') { if (mv.kind || fast) { moveKind('m'); a.push(++mv.seq); mv.wait = null; mv.last = a; } }
  else if (!clip && !again) settleMove();
  c.send(JSON.stringify(a));
  if (clip) { mv.clips++; mv.copy = []; }
  else if (a[0] !== 'm' && !again) { mv.acts++; if (fast) copyIn(mv, a); }
}

// Klik, roda, dan tombol disalin lewat kanal "move" juga, langsung lalu sesudah 20, 60, dan 100 ms: di kanal andal satu paket yang hilang
// menahan semuanya sampai kiriman ulangnya datang. PC itu menjalankan yang datang lebih dulu, tepat sekali (moveorder.go):
//   ["x", n, c, pesan, ...]   n = nomor pesan pertama yang dihitung di antaranya; c = banyaknya isi clipboard yang sudah dikirim
// Posisi mouse waktu itu ikut di depannya. Yang tertulis bersamaan, misalnya Ctrl dan C, satu paket.
const COPIES = 4;
function copyIn(mv, a) {
  if (JSON.stringify(a).length > 500) { mv.copy = []; return; } // teks panjang: cukup kanal andalnya
  if (!mv.copy.some((e) => e.left === COPIES)) queueMicrotask(() => copySend(mv));
  mv.copy.push({ n: mv.acts, a, at: mv.last, left: COPIES });
  mv.log.push({ n: mv.acts, a, at: mv.last, t: Date.now() });
  if (mv.log.length > 40) mv.log.splice(0, 16);
}
function copySend(mv) {
  const c = S.ch.move, q = mv.copy.splice(0).slice(-24);
  clearTimeout(mv.copyT);
  if (S.mv !== mv || S.viewOnly || !c || c.readyState !== 'open' || !q.length) return;
  const out = ['x', q[0].n, mv.clips], wait = q[q.length - 1].left === COPIES ? 20 : 40;
  let at = null;
  for (const e of q) { if (e.at !== at) out.push(at = e.at); out.push(e.a); e.left--; }
  c.send(JSON.stringify(out));
  mv.copy = q.filter((e) => e.left);
  if (mv.copy.length) mv.copyT = setTimeout(copySend, wait, mv);
}

// Gerak mouse lewat kanal "move", yang tidak mengirim ulang paket hilang: gerakan berikutnya tidak ikut menunggu. PC versi lama
// tidak membuka kanal itu, jadi gerakannya tetap lewat sendIn. Aturan urutannya, yang diterapkan PC itu, ada di moveorder.go:
//   ["m", x, y, seq, acts]   posisi 0..1
//   ["R", X, Y, seq, acts]   jumlah gerak relatif sejak sambungan ini mulai, jadi yang hilang ikut terbawa pesan berikutnya
// acts = banyaknya pesan yang sudah dikirim lewat "input" sebelum gerakan ini, tanpa posisi, ulangan tombol, dan isi clipboard.
const MOVE_SETTLE = 60; // ms tanpa gerakan: posisi terakhir dikirim sekali lagi lewat kanal andal
function sendMove(op, a, b) {
  const c = S.ch.move, inp = S.ch.input, mv = S.mv;
  if (S.viewOnly || !c || c.readyState !== 'open' || !inp || inp.readyState !== 'open') { sendIn(op, a, b); return; }
  S.lastIn = Date.now();
  if (S.hush && op === 'r') return; // kamera game tidak melompat sejauh gerakan yang dibuat tanpa gambar
  moveKind(op);
  if (op === 'r') { op = 'R'; a = mv.x += a; b = mv.y += b; }
  mv.wait = mv.last = [op, a, b, ++mv.seq];
  if (S.hush) return; // posisi terakhirnya menyusul (unhush)
  settleSoon(mv);
  c.send(JSON.stringify([...mv.wait, mv.acts]));
}
function settleSoon(mv) {
  clearTimeout(mv.timer);
  mv.timer = setTimeout(() => { if (S.mv === mv) settleMove(); }, MOVE_SETTLE);
}
// Gerakan terakhir yang belum pasti sampai, lewat kanal andal: sebelum klik, tombol, atau roda, dan begitu mouse berhenti.
function settleMove() {
  const c = S.ch.input, mv = S.mv;
  if (!mv.wait || S.viewOnly || !c || c.readyState !== 'open') return;
  c.send(JSON.stringify(mv.wait));
  mv.wait = null;
}
// Ganti jenis gerakan (posisi / relatif): pesan kosong ini membuat gerakan sesudahnya menunggu semua yang sebelumnya.
function moveKind(k) {
  if (S.mv.kind === k) return;
  S.mv.kind = k;
  sendIn('nop');
}

function sendCtrl(o) {
  if (S.viewOnly && (o.t === 'combo' || o.t === 'power' || o.t === 'hostmute' || o.t === 'launch' || ((o.t === 'privacy' || o.t === 'inputlock') && o.on))) {
    toast(S.hostViewOnly ? tr('PC itu hanya mengizinkan melihat') : tr('Tidak bisa saat mode lihat saja'));
    return;
  }
  const c = S.ch.ctrl;
  if (c && c.readyState === 'open') c.send(JSON.stringify(o));
}

// Wallpaper PC itu (JPEG kecil, dikirim per potongan saat sesi mulai) untuk gambar kartunya di dasbor, juga untuk PC
// yang disambung lewat ID + password. Hanya JPEG base64 yang diterima; disimpan per ID (localStorage bersama dasbor).
function onWall(m) {
  if (!APP || !S.id || typeof m.d !== 'string' || !Number.isInteger(m.i) || !Number.isInteger(m.n) || m.n < 1 || m.n > 8 || m.i < 0 || m.i >= m.n) return;
  if (!S.wall || S.wall.n !== m.n) S.wall = { n: m.n, parts: [] };
  S.wall.parts[m.i] = m.d;
  if (S.wall.parts.filter((x) => typeof x === 'string').length < m.n) return;
  const b64 = S.wall.parts.join('');
  S.wall = null;
  if (b64.length > 200000 || !/^\/9j\/[A-Za-z0-9+/]+=*$/.test(b64)) return;
  try { localStorage.setItem('bd.wall.' + S.id, 'data:image/jpeg;base64,' + b64); } catch { /* penyimpanan penuh: kartu tetap huruf awal */ }
}

// Keadaan layanan di PC itu, dipakai di beberapa kalimat di bawah (svc / info.lockscreen):
//   stale          aplikasi dan layanan di PC itu beda versi. Yang lama bisa yang mana saja: layanannya, atau FarGrip di sana
//                  yang belum dimulai ulang sesudah update.
//   other-session  layanannya hanya melayani yang tampil di layar PC itu, sedangkan FarGrip di sana dibuka lewat Remote
//                  Desktop, atau pengguna Windows-nya sedang diganti.

// Jendela Administrator (mis. Task Manager) di depan di PC itu: Windows menolak semua klik dan ketikan dari jauh selama
// jendela itu di depan. Dengan layanan layar kunci input lewat agen SYSTEM dan tetap jalan, jadi kabar ini hanya datang
// bila layanannya belum dipasang / tidak jalan / versi lain, atau hanya melayani sesi Windows lain; pesannya menyebut sebab dan
// jalan keluarnya.
const ELEV_APPS = { taskmgr: tr('Task Manager'), regedit: tr('Registry Editor'), mmc: tr('Konsol Windows'), cmd: tr('Command Prompt'), powershell: tr('PowerShell'), pwsh: tr('PowerShell') };
function onElev(m) {
  const note = $('#elevNote');
  if (!m.on) { note.hidden = true; return; }
  const app = ELEV_APPS[String(m.app || '').toLowerCase()] || m.app;
  $('#elevTitle').textContent = app ? tr('{app} di PC itu berjalan sebagai Administrator', { app }) : tr('Jendela di PC itu berjalan sebagai Administrator');
  $('#elevText').textContent = tr('Windows menolak klik dan ketikan dari jauh selama jendela ini di depan.') + ' ' + ({
    stopped: tr('Layanan FarGrip di PC itu terpasang tapi tidak berjalan: mulai ulang PC itu atau pasang ulang layanannya, supaya jendela Administrator juga bisa dikendalikan.'),
    'agent-down': tr('Layanan FarGrip di PC itu jalan, tapi agennya tidak menjawab. Kirim berkas agent.log dari PC itu: di C:\\ProgramData\\FarGrip, atau C:\\ProgramData\\BebasDesk.'),
    stale: tr('FarGrip dan layanannya di PC itu beda versi: mulai ulang FarGrip di sana, dan perbarui layanannya bila dasbornya masih memintanya.'),
    'other-session': tr('PC itu sedang dipakai lewat Remote Desktop, atau oleh pengguna Windows lain, jadi layanan FarGrip di sana tidak bisa membantu. Tutup atau minimize jendela ini langsung di sana, atau buka FarGrip di layar PC itu.'),
  }[m.svc] || tr('Tutup atau minimize jendela ini langsung di PC itu, lalu pasang layanan FarGrip sekali di sana (tombol Pasang pada pemberitahuan layanan di dasbornya) supaya jendela Administrator juga bisa dikendalikan.'));
  note.hidden = false;
}

// 15 menit tidak ada yang memakai mouse atau keyboard: PC itu tidak lagi menahan layarnya tetap menyala, sesinya tetap
// tersambung. Dikabari lagi (on: false) begitu dipakai.
function onAway(m) {
  $('#awayText').textContent = tr('Layarnya sekarang boleh mati dan terkunci menurut aturan Windows di sana. Sesi ini tetap tersambung.') + ' '
    + (S.viewOnly ? (HP ? tr('Untuk melanjutkan, matikan "Mode lihat saja" di Pusat Kontrol, lalu sentuh gambar PC itu.')
      : tr('Untuk melanjutkan, matikan "Mode lihat saja" di Pusat Kontrol, lalu gerakkan mouse di sini.'))
      : HP ? tr('Sentuh gambar PC itu untuk melanjutkan.') : tr('Gerakkan mouse di sini untuk melanjutkan.'));
  $('#awayNote').hidden = !m.on;
}

// PC itu mengabarkan kenapa tidak ada gambar baru ("stall" di pesan "src", datang tiap detik). Host lama tidak mengirimnya.
const STALL = {
  __proto__: null,
  dark: tr('Layar PC itu sedang mati. Gambarnya muncul lagi begitu layarnya menyala.'),
  capture: tr('FarGrip di PC itu sudah beberapa kali mencoba merekam layarnya, tetapi tidak mendapat gambar. Percobaannya terus diulang. Bila tidak pulih juga, mulai ulang PC itu.'),
};
function onStall(why) {
  const text = STALL[why] || '', note = $('#stallNote');
  if (text && $('#stallText').textContent !== text) $('#stallText').textContent = text; // tidak dibacakan ulang tiap detik
  if (note.hidden === !!text) note.hidden = !text;
}

function onCtrl(m) {
  if (S.term && termCtrl(m)) return;
  switch (m.t) {
    case 'bye': return hostBye(m.reason);
    case 'wall': return onWall(m);
    case 'mickam': return bdLend.msg(m);
    case 'jam': if (S.pulse && S.pulse.echo && m.c >= S.pulse.echo) { S.pulse.echo = 0; S.pulse.echoed = Date.now(); pulse(); } return Kilat.jam(m);
    case 'deaf': if (S.pulse) { S.pulse.deaf = m.on ? S.pulse.deaf || Date.now() : 0; pulse(); } return; // tidak satu pun yang dikirim dari sini sampai ke PC itu
    case 'privacy': return onPrivacy(m);
    case 'inputlock': return onBlock(m);
    case 'privmon': return onPrivMon(m);
    case 'privsetup': return onPrivSetup(m);
    case 'privpic': return onPrivPic(m);
    case 'secure':
      $('#secureText').textContent = {
        none: tr('Layanan FarGrip belum dipasang di PC itu, jadi layar ini tidak bisa ditampilkan. Selesaikan dulu langsung di PC itu, lalu pasang layanannya sekali di sana (tombol Pasang pada pemberitahuan layanan di dasbornya).'),
        stopped: tr('Layanan layar kunci di PC itu terpasang tapi tidak berjalan. Mulai ulang PC itu atau pasang ulang layanannya.'),
        'agent-down': tr('Layanan layar kunci di PC itu jalan, tapi agennya tidak menjawab. Kirim berkas agent.log dari PC itu: di C:\\ProgramData\\FarGrip, atau C:\\ProgramData\\BebasDesk.'),
        stale: tr('FarGrip dan layanannya di PC itu beda versi, jadi layar ini tidak bisa ditampilkan. Selesaikan dulu langsung di PC itu, lalu mulai ulang FarGrip di sana, dan perbarui layanannya bila dasbornya masih memintanya.'),
        'other-session': tr('PC itu sedang dipakai lewat Remote Desktop, atau oleh pengguna Windows lain, jadi layar ini tidak bisa ditampilkan. Selesaikan dulu langsung di sana.'),
      }[m.svc] || tr('FarGrip belum bisa menampilkan layar ini, jadi gambar berhenti. Masukkan PIN atau password langsung di PC itu.');
      $('#secureNote').hidden = !m.on || !!m.agent; // dengan layanan SYSTEM layarnya tetap tampil
      S.secure = !!(m.on && m.agent);
      applyCursor();
      return;
    case 'elev': return onElev(m);
    case 'away': return onAway(m);
    case 'info':
      S.info = m; S.settings = m.settings;
      $('#hostName').textContent = m.host;
      document.title = m.host + ' · FarGrip';
      post({ cmd: 'title', text: m.host });
      saveRecent(S.id, m.host);
      renderMenus();
      applyCursor();
      hook('connected', S.id, m.host);
      postPeer();
      if (m.viewOnly && !S.hostViewOnly) { // izin dari PC itu: hanya melihat
        S.hostViewOnly = true; releaseKeys(); S.viewOnly = true; $('#bView').classList.add('on');
        toast(tr('PC itu hanya mengizinkan melihat'), null, null, 6000);
      }
      if (m.system) $('#secureNote').hidden = true;
      if (ccGet().lockAfter && !lockReachable()) toast({
        stale: tr('"Kunci setelah sesi" menyala, padahal FarGrip dan layanannya di PC itu beda versi: setelah sesi ini PC itu tidak bisa dibuka lagi dari jauh.'),
        'other-session': tr('"Kunci setelah sesi" menyala, padahal PC itu sedang dipakai lewat Remote Desktop, atau oleh pengguna Windows lain: setelah sesi ini PC itu tidak bisa dibuka lagi dari jauh.'),
      }[m.lockscreen] || tr('"Kunci setelah sesi" menyala, padahal layanan layar kunci belum aktif di PC itu: setelah sesi ini PC itu tidak bisa dibuka lagi dari jauh.'), null, null, 9000);
      $('#bFetch').hidden = HP || !(m.caps || []).includes('fetch') || (m.caps || []).includes('fs'); // Transfer file menggantikannya
      stage.dataset.drop = (m.caps || []).includes('dropto') ? tr('Lepas di folder atau Desktop PC remote') : tr('Lepas file untuk dikirim ke remote');
      if (S.opts) { const o = S.opts; S.opts = null; applyOpts(o); }
      if (!S.clipInit) { // sekali per sambungan: info dikirim ulang tiap kali setelan gambar diubah
        S.clipInit = true;
        clipStart();
        if (HP) sendCtrl({ t: 'phone' }); // bitrate Otomatis menghemat kuotanya; PC versi lama mengabaikannya
        pcStart(m);
      }
      bdLend.info();
      break;
    case 'cursor':
      S.cursor = m;
      applyCursor();
      break;
    case 'net': { // host menyesuaikan bitrate dengan jalur (LAN/internet) dan kondisi jaringan
      // up = jalurnya baru saja terbukti secepat LAN: bitrate mulai rendah (atau batasnya yang dinaikkan) lalu naik, bukan
      // diturunkan karena padat
      const was = S.net;
      const up = !!was && !m.smooth && m.kbps < m.max && (was.smooth || m.max > was.max || (was.up && m.kbps >= was.kbps));
      // near = perlakuan LAN, path = jenis jalurnya, via = nama VPN atau kartunya; host lama hanya mengirim lan
      S.net = { kbps: m.kbps, max: m.max, lan: m.lan, near: typeof m.near === 'boolean' ? m.near : !!m.lan,
        path: pathOf(m.path, m.via), via: typeof m.via === 'string' ? m.via.slice(0, 60) : '',
        shut: typeof m.shut === 'string' ? m.shut.slice(0, 60) : '', smooth: !!m.smooth, up };
      audioBuffer();
      Kilat.path();
      bdLend.path();
      if (m.kbps < m.max && !m.smooth && !up && !S.netWarned) { // Mulus memang mulai rendah lalu naik: bukan tanda jaringan padat
        S.netWarned = true;
        toast(tr('Jaringan sedang padat, kualitas gambar diturunkan otomatis supaya tetap lancar'), null, null, 6000);
      }
      break;
    }
    case 'src': // frame yang benar-benar dikirim PC itu detik terakhir, dan paket yang hilang di jalan
      S.src = { fps: +m.fps || 0, want: +m.want || 0, loss: +m.loss || 0, dup: !!m.dup, why: FPS_WHY[m.why] || '', enc: +m.enc || 0, encWhy: ENC_WHY[m.encwhy] || '' };
      if (m.encwhy === 'gpu' && !S.encSaid) {
        S.encSaid = true;
        toast(tr('Encoder di PC itu tidak menerima bitrate setinggi itu. Yang dipakai {n} Mbps.', { n: S.src.enc / 1000 }), null, null, 8000);
      }
      noteFps();
      onStall(m.stall);
      break;
    case 'clip': case 'clipnew': case 'clip-err': case 'clipimg': case 'clipimg-ok': case 'clipimg-err': case 'clipimg-big':
    case 'cliptext': case 'cliptext-ok': case 'cliptext-err': case 'cliptext-big': return onClip(m);
  }
}

// ---------------- setelan per PC ----------------
// Pilihan orangnya di sesi ke satu PC, supaya sesi berikutnya ke PC itu dari perangkat ini dimulai dengan setelan yang sama:
//   set                pilihan gambar (PIC); fps, resolusi, dan lainnya di PC itu sendiri hanya bertahan sampai FarGrip di sana dimulai ulang
//   sound, stats, full suara PC itu diputar di sini, statistik tampil, dan jendelanya layar penuh (aplikasi)
//   mute               PC itu dibisukan
//   block              keyboard dan mouse PC itu diblokir
//   priv, keep, at     layar privasi yang menyala ('' = tidak ada), pilihan "Setelah sesi selesai" (setPrivAfter), dan kapan ia menyala
//                      menurut jam di sana
// Mode lihat saja dan mode game tidak diingat: sesi yang tiba-tiba tidak menerima klik terlihat seperti rusak.
const PIC = ['mode', 'bitrate', 'fps', 'maxWidth', 'monitor'];
// tamu di browser tidak meninggalkan apa pun di perangkat yang mungkin dipinjamnya: ingatannya berakhir bersama tab ini
const pcStore = () => (WEB && window.shell.isGuest() ? sessionStorage : localStorage);
const pcGet = () => { try { return JSON.parse(pcStore().getItem('bd.pc.' + S.id)) || {}; } catch { return {}; } };
const pcSet = (patch) => { try { pcStore().setItem('bd.pc.' + S.id, JSON.stringify({ ...pcGet(), ...patch })); } catch { /* penyimpanan penuh atau diblokir: tidak diingat */ } };
const picOf = (s) => Object.fromEntries(PIC.filter((k) => s[k] !== undefined).map((k) => [k, s[k]]));

// setPicture mengirim pilihan gambar orangnya. Yang diingat hanya yang ia ganti: sisanya bisa pilihan penonton lain.
function setPicture(pick) {
  const now = S.settings, mine = Object.fromEntries(Object.entries(pick).filter(([k, v]) => v !== now[k]));
  sendCtrl({ t: 'settings', settings: { ...now, ...pick } });
  if (!S.hostViewOnly) pcSet({ set: { ...picOf(now), ...pcGet().set, ...mine } });
}

// pcWindow: bagian yang tidak menunggu kabar PC itu, sekali di awal sesi
function pcWindow() {
  const c = pcGet();
  audio.muted = c.sound === false;
  showStats(!!c.stats);
  if (APP && c.full && !S.appFull) post({ cmd: 'fullscreen', on: true });
}

// pcStart: info pertama tiap sambungan, juga sesudah menyambung ulang (FarGrip di sana bisa baru dimulai ulang)
function pcStart(m) {
  const c = pcGet(), now = m.settings;
  if (!m.viewOnly && !m.viewers) { // gambarnya dipakai bersama: yang sudah melihat tidak diganggu
    const want = { ...now };
    for (const k of PIC) if (c.set && typeof c.set[k] === typeof now[k]) want[k] = c.set[k];
    if (!(m.monitors || [])[want.monitor]) want.monitor = now.monitor; // monitornya sudah dicabut
    if (!c.set) pcSet({ set: picOf(now) });
    else if (PIC.some((k) => want[k] !== now[k])) sendCtrl({ t: 'settings', settings: want });
  }
  if (c.mute && !S.viewOnly && hostHas('hostmute')) {
    S.hostMute = true;
    sendCtrl({ t: 'hostmute', on: true, restore: ccGet().restore });
    renderSecurity();
  }
  if (c.block && !S.viewOnly && !m.viewOnly) { if (hostHas('inputlock')) blockSend(true, 'again'); } // juga sesudah menyambung ulang: PC itu memegangnya 30 detik
  renderPriv();
  privStart(m, c);
}

function applyOpts(o) {
  if (o.bitrate || o.fps) sendCtrl({ t: 'settings', settings: { ...S.settings, bitrate: o.bitrate || S.settings.bitrate, fps: o.fps || S.settings.fps } });
  if (o.view) setViewOnly(true);
  if (o.game) setTimeout(() => setGame(true), 300);
  if (o.file) setTimeout(() => $('#fileInput').click(), 400);
  if (o.launch) sendCtrl({ t: 'launch', target: o.launch });
}

function setViewOnly(on) {
  if (!on && S.hostViewOnly) { toast(tr('PC itu hanya mengizinkan melihat')); return; }
  if (on) releaseKeys();
  S.viewOnly = on;
  $('#bView').classList.toggle('on', on);
  if (on) toastBusy(tr('Mode lihat: mouse & keyboard tidak dikirim'), null, null, 3500); else toastDone();
}

function copyText(t, quiet) {
  const ta = document.createElement('textarea');
  ta.value = t; document.body.append(ta); ta.select();
  try { document.execCommand('copy'); if (!quiet) toast(tr('Tersalin')); } catch { toast(tr('Gagal menyalin')); }
  ta.remove();
}

// Isi yang besar (gambar, teks panjang) lewat kanal ctrl per potongan, sebagai base64.
const CLIP_CHUNK = 32 * 1024;
function b64ToBytes(s) {
  const bin = atob(s), u = new Uint8Array(bin.length);
  for (let i = 0; i < bin.length; i++) u[i] = bin.charCodeAt(i);
  return u;
}
function bytesToB64(u) {
  let s = '';
  for (let i = 0; i < u.length; i += 0x8000) s += String.fromCharCode.apply(null, u.subarray(i, i + 0x8000));
  return btoa(s);
}

const newBatch = () => 'b' + Date.now().toString(36) + Math.random().toString(36).slice(2, 7);

// file dari DataTransfer (seret / tempel); folder dilewati dengan pemberitahuan (belum didukung)
function pickFiles(dt) {
  const { files, folders } = splitFiles(dt);
  noFolders(folders);
  return files;
}
function noFolders(list) {
  if (list.length) toast(tr('Folder belum bisa dikirim ({names}): buka foldernya lalu pilih file di dalamnya', { names: list.map((f) => f.name).join(', ') }), null, null, 7000);
}
function splitFiles(dt) {
  const files = [...(dt.files || [])], items = [...(dt.items || [])].filter((it) => it.kind === 'file');
  const folders = [];
  if (items.length === files.length) {
    items.forEach((it, i) => { const en = it.webkitGetAsEntry && it.webkitGetAsEntry(); if (en && en.isDirectory) folders.push(files[i]); });
  }
  return { files: files.filter((f) => !folders.includes(f)), folders };
}

// Kursor standar Windows cukup disebut namanya (cursor.go), lalu digambar sistem di sini: hanya itu yang bisa membalik warna di
// bawahnya dan berputar. Yang lain datang sebagai gambar. Isinya dari PC itu dan masuk ke CSS, jadi hanya bentuk ini yang diterima:
// alamat lain membuat browser di sini menghubungi siapa pun yang ditulisnya.
const CURSORS = new Set(['default', 'text', 'wait', 'crosshair', 'nwse-resize', 'nesw-resize', 'ew-resize', 'ns-resize', 'move', 'not-allowed', 'pointer', 'progress', 'help']);
function cursorCSS(c) {
  if (!c) return 'default';
  if (c.hidden) return 'none';
  if (CURSORS.has(c.css)) return c.css;
  const ok = typeof c.img === 'string' && /^data:image\/png;base64,[A-Za-z0-9+/]+=*$/.test(c.img) && Number.isInteger(c.hx) && Number.isInteger(c.hy);
  return ok ? `url(${c.img}) ${c.hx} ${c.hy}, default` : 'default';
}

function applyCursor() {
  padShape();
  if (!S.settings) return;
  if (S.settings.drawCursor || S.game) { stage.style.cursor = 'none'; return; }
  // layar kunci / UAC lewat agen: bentuk kursor PC itu tidak terbaca dan kursornya tidak digambar ke video, jadi
  // panah biasa di sini yang menunjukkan posisi (langsung mengikuti mouse, tanpa kursor kedua yang tertinggal)
  if (S.secure) { stage.style.cursor = 'default'; return; }
  stage.style.cursor = cursorCSS(S.cursor);
}

// ---------------- input ----------------
// Gambar yang diperbesar di layar sentuh (touch.js): s = berapa kali, x dan y = geserannya dari tengah layar, dalam px
const Z = { s: 1, x: 0, y: 0 };
// posisi 0..1 di gambar PC remote (bisa di luar 0..1 bila di pinggiran hitam)
function videoXY(e) {
  const vw = video.videoWidth, vh = video.videoHeight;
  if (!vw) return null;
  const r = stage.getBoundingClientRect();
  const sc = Math.min(r.width / vw, r.height / vh) * Z.s;
  const dw = vw * sc, dh = vh * sc;
  return [(e.clientX - r.left - Z.x - (r.width - dw) / 2) / dw, (e.clientY - r.top - Z.y - (r.height - dh) / 2) / dh];
}
function videoPos(e) {
  const p = videoXY(e);
  return p && [Math.min(1, Math.max(0, p[0])), Math.min(1, Math.max(0, p[1]))];
}
// fitur yang dikenal PC itu (pesan info), mis. 'clipimg', 'dropto', 'pastefiles'; tanpa pemberitahuan (lihat hostCan)
const hostHas = (c) => ((S.info && S.info.caps) || []).includes(c);
// Host SYSTEM (akses tanpa pengawasan) melayani PC itu selama FarGrip-nya belum dibuka penggunanya. Fitur file, mode privasi,
// dan bisukan tidak ada di sana, bukan karena versinya lama. Kiriman file tetap dicoba: PC itu sendiri yang menolaknya, dan
// versi lamanya masih menerima.
const sysHost = () => !!(S.info && S.info.system);
// sebab = kalimat utuh tentang yang belum bisa; jalan keluarnya selalu sama
const sysNote = (sebab) => sebab + ' ' + tr('Masuk ke Windows di PC itu, lalu buka FarGrip di sana.');

function closeMenus() { document.querySelectorAll('.drop.show').forEach((d) => d.classList.remove('show')); }

// Browser menyerahkan mousemove sekali per gambar layar ini, jadi di layar 60 Hz gerakannya baru dikirim ±8 ms kemudian. pointerrawupdate
// datang saat itu juga, tetapi hanya di halaman aman (aplikasi dan https); sesudah yang pertama, mousemove tidak dipakai lagi. Mouse
// game melapor sampai 8000 kali per detik: dikirim paling sering tiap rawGap, dan yang terakhir selalu menyusul. Di jalur dekat 1000 kali per
// detik, secepat mouse game yang biasa; lewat internet lebih jarang, karena tiap gerakan satu paket.
const rawGap = () => (S.net && S.net.near ? 1 : 4); // ms
const raw = { on: false, at: 0, timer: 0, wait: null };
function rawSend() {
  const e = raw.wait;
  clearTimeout(raw.timer); raw.timer = 0; raw.wait = null;
  if (!e) return;
  raw.at = performance.now();
  mouseMoved(e);
}
stage.addEventListener('pointerrawupdate', (e) => {
  if (e.pointerType !== 'mouse') return;
  raw.on = true;
  const w = raw.wait || { movementX: 0, movementY: 0 };
  raw.wait = { clientX: e.clientX, clientY: e.clientY, movementX: w.movementX + e.movementX, movementY: w.movementY + e.movementY };
  const left = raw.at + rawGap() - performance.now();
  if (left <= 0) rawSend(); else if (!raw.timer) raw.timer = setTimeout(rawSend, left);
});
stage.addEventListener('mousemove', (e) => { if (!raw.on) mouseMoved(e); });
function mouseMoved(e) {
  if (!S.connected) return;
  if (S.game) { if (document.pointerLockElement === stage) sendMove('r', e.movementX, e.movementY); return; }
  const p = videoPos(e);
  if (p) sendMove('m', +p[0].toFixed(5), +p[1].toFixed(5));
  // PC yang ditinggal dan layarnya mati belum mengirim gambar, jadi posisinya belum ada: gerakan kosong membangunkannya.
  // mousemove tanpa gerakan bukan orang.
  else if (!$('#awayNote').hidden && (e.movementX || e.movementY)) sendIn('r', 0, 0);
}
stage.addEventListener('mousedown', (e) => {
  if (!S.connected) return;
  e.preventDefault();
  closeMenus();
  stage.focus();
  if (S.game && document.pointerLockElement !== stage) { lockPointer(); return; }
  if (!S.game) { const p = videoPos(e); if (p) sendIn('m', p[0], p[1]); }
  sendIn('b', e.button, 1);
});
stage.addEventListener('mouseup', (e) => {
  if (!S.connected) return;
  e.preventDefault();
  sendIn('b', e.button, 0);
});
stage.addEventListener('contextmenu', (e) => e.preventDefault());
stage.addEventListener('auxclick', (e) => e.preventDefault());
stage.addEventListener('wheel', (e) => {
  if (!S.connected) return;
  e.preventDefault();
  const k = e.deltaMode === 1 ? 40 : e.deltaMode === 2 ? 800 : 1;
  const dy = Math.round(-e.deltaY * k * 1.2), dx = Math.round(e.deltaX * k * 1.2);
  if (dx || dy) sendIn('w', dx, dy);
}, { passive: false });

function isOurField(e) {
  const t = e.target;
  if (!$('#secModal').hidden || (t && t.closest && t.closest('#lend, #lendSign'))) return true; // jendela Keamanan, panel Mikrofon & kamera
  return t && (t.tagName === 'INPUT' || t.tagName === 'SELECT' || (t.tagName === 'TEXTAREA' && t.id !== 'kbd'));
}

function sendKey(code, down) {
  if (!code) return;
  const again = down && S.keys.has(code); // ditahan: ditandai dengan angka 1 di belakang, yang diabaikan PC versi lama
  if (down) S.keys.add(code); else S.keys.delete(code);
  if (again) sendIn('k', code, 1, 1); else sendIn('k', code, down ? 1 : 0);
}

function releaseKeys() {
  for (const k of S.keys) sendIn('k', k, 0);
  S.keys.clear();
}

// ---------------- tombol fungsi (Pengaturan › Keyboard) ----------------
// Dijalankan di PC ini dan tidak dikirim ke PC remote. Pilihan pengguna di localStorage 'bd.hotkeys':
// { aksi: 'Ctrl+Alt+KeyF' }, '' = tidak dipakai; aksi yang tidak ada di sana memakai bawaan.
const HOTKEYS = [
  { id: 'game', name: tr('Pakai mouse remote / lepas mouse'), def: 'Ctrl+Alt+Enter', run: () => $('#bGame').click() },
  { id: 'prevScr', name: tr('Pindah ke monitor sebelumnya'), def: 'Ctrl+Alt+ArrowLeft', run: () => stepScreen(-1) },
  { id: 'nextScr', name: tr('Pindah ke monitor berikutnya'), def: 'Ctrl+Alt+ArrowRight', run: () => stepScreen(1) },
  { id: 'full', name: tr('Layar penuh'), def: 'Ctrl+Alt+KeyF', run: () => $('#bFull').click() },
  { id: 'cc', name: tr('Tampilkan / sembunyikan Pusat Kontrol'), def: 'Ctrl+Alt+KeyG', run: () => $('#ccBtn').click() },
  { id: 'view', name: tr('Ganti mode lihat saja / kendalikan'), def: 'Alt+Shift+KeyV', run: () => $('#bView').click() },
  { id: 'sound', name: tr('Bisukan / nyalakan suara'), def: '', run: () => $('#bSound').click() },
  { id: 'file', name: tr('Buka Transfer file (folder PC ini & PC remote)'), def: '', run: () => fmOpen() },
  { id: 'fetch', name: tr('Ambil file dari PC remote'), def: '', run: () => (hostHas('fs') ? fmOpen() : requestDownload()) },
  { id: 'quit', name: tr('Putuskan sambungan'), def: '', run: () => $('#bQuit').click() },
  { id: 'stats', name: tr('Tampilkan / sembunyikan status jaringan'), def: '', run: () => $('#bStats').click() },
  { id: 'cad', name: tr('Kirim Ctrl+Alt+Delete ke PC remote'), def: 'Ctrl+Alt+End', run: () => sendCombo(['ControlLeft', 'AltLeft', 'Delete']) },
  { id: 'priv', name: tr('Nyalakan / matikan layar privasi'), def: '', run: () => (S.priv ? privSend(false) : privSend(true, privPick())) },
  { id: 'lock', name: tr('Kunci PC remote'), def: '', run: () => { if (lockOk()) sendCtrl({ t: 'power', action: 'lock' }); } },
  { id: 'kbdHP', name: tr('Buka keyboard layar'), def: '', run: () => $('#bKbd').click() },
  { id: 'boss', name: tr('Sembunyikan jendela sesi seketika (suara ikut bisu)'), def: '', run: () => { audio.muted = true; $('#bSound').classList.remove('on'); if (APP) post({ cmd: 'min' }); else if (document.fullscreenElement) document.exitFullscreen().catch(() => {}); } },
];
const HK_MODS = new Set(['ControlLeft', 'ControlRight', 'AltLeft', 'AltRight', 'ShiftLeft', 'ShiftRight', 'MetaLeft', 'MetaRight', 'CapsLock']);
const HK_NAMES = { ArrowLeft: '←', ArrowRight: '→', ArrowUp: '↑', ArrowDown: '↓', Backslash: '\\', Slash: '/', Minus: '-', Equal: '=',
  BracketLeft: '[', BracketRight: ']', Semicolon: ';', Quote: "'", Comma: ',', Period: '.', Backquote: '`', Escape: 'Esc',
  PageUp: 'PgUp', PageDown: 'PgDn', Delete: 'Del', Insert: 'Ins', Backspace: '⌫', MetaLeft: 'Win', Win: 'Win', PrintScreen: 'PrtSc' };
let hkCache = null;
// kombinasi dari event keyboard, mis. 'Ctrl+Alt+KeyF'; '' bila hanya modifier atau memakai tombol Win
function hkCombo(e) {
  if (!e.code || HK_MODS.has(e.code) || e.metaKey) return '';
  return [e.ctrlKey && 'Ctrl', e.altKey && 'Alt', e.shiftKey && 'Shift', e.code].filter(Boolean).join('+');
}
function hkMap() {
  if (hkCache) return hkCache;
  let u = {};
  try { u = JSON.parse(localStorage.getItem('bd.hotkeys') || '{}') || {}; } catch { /* */ }
  hkCache = {};
  for (const h of HOTKEYS) hkCache[h.id] = typeof u[h.id] === 'string' ? u[h.id] : h.def;
  return hkCache;
}
function hkSave(map) {
  const u = {};
  for (const h of HOTKEYS) if (map[h.id] !== h.def) u[h.id] = map[h.id];
  if (Object.keys(u).length) localStorage.setItem('bd.hotkeys', JSON.stringify(u)); else localStorage.removeItem('bd.hotkeys');
  hkCache = null;
}
function hkReset() { localStorage.removeItem('bd.hotkeys'); hkCache = null; }
// label tombol untuk ditampilkan: 'Ctrl+Alt+KeyF' → ['Ctrl', 'Alt', 'F']
function hkParts(combo) {
  return combo ? combo.split('+').map((p) => HK_NAMES[p] || p.replace(/^Key|^Digit/, '').replace(/^Numpad/, 'Num ')) : [];
}
window.addEventListener('storage', (e) => { if (e.key === 'bd.hotkeys') hkCache = null; });

// ---------------- tombol yang tetap di PC ini (Pengaturan › Keyboard) ----------------
// localStorage 'bd.localkeys': ['Alt+Tab', 'MetaLeft', 'Ctrl+Alt+KeyT', ...]. Kombinasi itu tidak dikirim ke
// PC remote; tombol sistem di daftar ini juga dilepas dari hook keyboard aplikasi, jadi jalan di PC ini.
function lkList() {
  try { const a = JSON.parse(localStorage.getItem('bd.localkeys') || '[]'); return Array.isArray(a) ? a.filter((x) => typeof x === 'string') : []; } catch { return []; }
}
function lkSave(a) { if (a.length) localStorage.setItem('bd.localkeys', JSON.stringify(a)); else localStorage.removeItem('bd.localkeys'); }
// kombinasi termasuk Win: 'Ctrl+Alt+Shift+Win+KeyD'; Win sendirian = 'MetaLeft'
function lkCombo(e) {
  if (!e.code) return '';
  if (e.code === 'MetaLeft' || e.code === 'MetaRight') return 'MetaLeft';
  if (HK_MODS.has(e.code)) return '';
  return [e.ctrlKey && 'Ctrl', e.altKey && 'Alt', e.shiftKey && 'Shift', e.metaKey && 'Win', e.code].filter(Boolean).join('+');
}
function lkHas(c) {
  if (!c) return false;
  const l = lkList();
  return l.includes(c) || l.includes(c.replace('Shift+', '')) || (c.includes('Win+') && l.includes('MetaLeft'));
}
function postCapture() { // selama jendela Keamanan terbuka, Win dan Alt+Tab untuk PC ini
  post({ cmd: 'capture', on: $('#secModal').hidden && localStorage.getItem('bd.syskeys') !== '0', text: lkList().join(',') });
}
window.addEventListener('storage', (e) => { if (e.key === 'bd.localkeys' && S.connected) postCapture(); });
function stepScreen(d) {
  const n = ((S.info && S.info.monitors) || []).length;
  if (n > 1) setPicture({ monitor: (S.settings.monitor + d + n) % n });
}
// true bila tombol ini tombol fungsi: dijalankan di sini (sekali per tekan) dan tidak diteruskan
function runHotkey(e) {
  const c = hkCombo(e);
  if (!c) return false;
  const map = hkMap(), h = HOTKEYS.find((x) => map[x.id] === c);
  if (!h) return false;
  e.preventDefault(); e.stopPropagation();
  S.hkUp = e.code;
  if (!e.repeat) { releaseKeys(); h.run(); }
  return true;
}

const fbOpen = () => !!(window.bdFeedback && bdFeedback.isOpen()); // dialog Lapor bug / saran (feedback.js)
window.addEventListener('keydown', (e) => {
  if (S.term || fbOpen()) return; // jendela terminal: tombol untuk xterm; dialog laporan: tombol untuk dialog
  if (FM.open) { if (e.key === 'Escape' && !e.repeat) { e.preventDefault(); fmClose(); } return; } // jendela Transfer file: tombol untuk PC ini
  if (!S.connected || isOurField(e)) return;
  if (e.target.id === 'kbd' && (!e.code || e.keyCode === 229)) return; // keyboard HP: lewat event input
  if (S.hkUp && e.code === S.hkUp) { // masih ditahan sejak tombol fungsi, atau Esc yang menutup jendela Keamanan
    if (e.repeat) { e.preventDefault(); return; }
    S.hkUp = ''; // ditekan lagi: lepasnya yang dulu terlewat
  }
  if (MODS.size && e.code && !HK_MODS.has(e.code)) { // Ctrl/Alt/Shift/Win dari bilah tombol + tombol keyboard sungguhan
    e.preventDefault(); S.hkUp = e.code;
    if (!e.repeat) modTap(e.code);
    return;
  }
  if (runHotkey(e)) return;
  if (lkHas(lkCombo(e))) { S.lkUp = e.code; return; } // dijalankan di PC ini, tidak dikirim
  if (isPasteKey(e)) {
    if (e.repeat && !S.keys.has(e.code)) { e.preventDefault(); return; } // ditahan, padahal di sana belum ditekan: isinya masih dikirim
    if (!e.repeat) { clipKey(e.code); return; } // tanpa preventDefault: browser lalu menyerahkan isi clipboard-nya (event paste)
  }
  if (e.ctrlKey && !e.altKey && COPY_KEYS.has(e.code)) CB.copied = performance.now();
  e.preventDefault();
  sendKey(e.code, true);
}, true);

window.addEventListener('keyup', (e) => {
  if (S.term || fbOpen() || FM.open || !S.connected || isOurField(e)) return;
  if (e.target.id === 'kbd' && (!e.code || e.keyCode === 229)) return;
  e.preventDefault();
  if (S.hkUp && e.code === S.hkUp) { S.hkUp = ''; return; } // tombol fungsi: lepasnya juga tidak dikirim
  if (S.lkUp && e.code === S.lkUp) { S.lkUp = ''; if (!S.keys.has(e.code)) return; }
  if (!APP && e.code === 'PrintScreen' && !S.keys.has(e.code)) { // Windows hanya memberi tahu browser saat tombol ini dilepas
    if (MODS.size) { modTap(e.code); return; }
    sendKey(e.code, true);
  }
  if (!S.keys.has(e.code) && PASTE_KEYS.has(e.code)) return; // belum ditekan di sana: menunggu isinya sampai
  sendKey(e.code, false);
}, true);

window.addEventListener('blur', releaseKeys);
document.addEventListener('visibilitychange', () => { if (document.hidden) releaseKeys(); });

// keyboard HP + bar modifier (Ctrl/Alt/Shift/Win menempel untuk satu tombol berikutnya)
const MODS = new Set();
function modTap(code) {
  for (const m of MODS) sendIn('k', m, 1);
  sendIn('k', code, 1); sendIn('k', code, 0);
  for (const m of MODS) sendIn('k', m, 0);
  modClear();
}
function modClear() { MODS.clear(); document.querySelectorAll('#modBar [data-mod]').forEach((b) => b.classList.remove('on')); }
function charCode(ch) {
  if (/^[a-z]$/i.test(ch)) return 'Key' + ch.toUpperCase();
  if (/^\d$/.test(ch)) return 'Digit' + ch;
  return { ' ': 'Space', '-': 'Minus', '=': 'Equal', '[': 'BracketLeft', ']': 'BracketRight', ';': 'Semicolon', "'": 'Quote', ',': 'Comma', '.': 'Period', '/': 'Slash', '\\': 'Backslash', '`': 'Backquote' }[ch] || '';
}
$('#kbd').addEventListener('focus', () => { kbdFresh(); if (S.connected && HP) $('#modBar').hidden = false; });
$('#kbd').addEventListener('blur', () => { setTimeout(() => { if (document.activeElement !== $('#kbd')) $('#modBar').hidden = true; }, 150); });
$('#modBar').addEventListener('pointerdown', (e) => e.preventDefault()); // keyboard HP tetap terbuka
document.querySelectorAll('#modBar [data-mod]').forEach((b) => {
  b.onclick = () => { const m = b.dataset.mod; if (MODS.has(m)) MODS.delete(m); else MODS.add(m); b.classList.toggle('on', MODS.has(m)); };
});
document.querySelectorAll('#modBar [data-key]').forEach((b) => {
  b.onclick = () => { if (b.dataset.key === 'Hide') { $('#kbd').blur(); modClear(); $('#modBar').hidden = true; return; } modTap(b.dataset.key); kbdFresh(); };
});
$('#bCombo').hidden = APP; // aplikasi meneruskan semua tombol sendiri
$('#bCombo').onclick = () => {
  closeMenus(); $('#modBar').hidden = false; stage.focus();
  toast(tr('Nyalakan Ctrl, Alt, Shift, atau Win di bilah bawah, lalu tekan tombol lainnya di keyboard'), null, null, 6000);
};
$('#bKbd').onclick = () => { closeMenus(); $('#kbd').focus(); };

// ---------------- Keamanan (Pusat Kontrol) ----------------
// Pilihan di localStorage 'bd.cc' berlaku untuk semua PC; yang diingat per PC ada di "setelan per PC".
const CC_DEF = { lockAfter: false, idle: 0, restore: true, privLast: '' };
const ccGet = () => { try { return { ...CC_DEF, ...JSON.parse(localStorage.getItem('bd.cc') || '{}') }; } catch { return { ...CC_DEF }; } };
const ccSet = (patch) => localStorage.setItem('bd.cc', JSON.stringify({ ...ccGet(), ...patch }));

function renderSecurity() {
  const c = ccGet();
  $('#secLock').checked = c.lockAfter;
  $('#secSound').checked = c.restore;
  $('#secMute').checked = !!S.hostMute;
  $('#secIdle').value = c.idle;
  renderBlock();
}
// dikirim ke host begitu kanal kendali terbuka
function applyHostOpts() { // sesudah menyambung ulang PC itu masih memegang pilihan sesi yang putus
  const on = ccGet().lockAfter;
  if (on || S.backKe) sendCtrl({ t: 'lockafter', on });
}

function idleCheck() {
  const m = ccGet().idle;
  if (bdLend.on()) S.lastIn = Date.now(); // sedang bicara atau terlihat di sana
  if (!m || !S.connected || Date.now() - (S.lastIn || 0) < m * 60000) return;
  endSession(m === 60 ? tr('Sesi diputus otomatis karena tidak ada aktivitas selama 1 jam') : tr('Sesi diputus otomatis karena tidak ada aktivitas selama {n} menit', { n: m }));
}

$('#secLock').onchange = (e) => {
  const on = e.target.checked;
  if (S.hostViewOnly) toast(tr('PC itu hanya mengizinkan melihat'));
  else if (!on || lockReachable() || confirm(lockWarn() + '\n\n' + tr('Tetap kunci PC itu setiap sesi selesai?'))) {
    ccSet({ lockAfter: on });
    sendCtrl({ t: 'lockafter', on });
  }
  renderSecurity(); // juga bila ditolak: pilihannya kembali
};
$('#secIdle').onchange = (e) => { ccSet({ idle: +e.target.value }); S.lastIn = Date.now(); };
$('#secMute').onchange = (e) => {
  if (S.viewOnly) toast(tr('Tidak bisa saat mode lihat saja'));
  else if (hostCan('hostmute')) {
    S.hostMute = e.target.checked;
    pcSet({ mute: S.hostMute });
    sendCtrl({ t: 'hostmute', on: S.hostMute, restore: ccGet().restore });
  }
  renderSecurity();
};
$('#secSound').onchange = (e) => {
  ccSet({ restore: e.target.checked });
  if (S.hostMute) sendCtrl({ t: 'hostmute', on: true, restore: e.target.checked });
};

// Keyboard dan mouse fisik PC itu diblokir, dan hanya yang dari sini yang jalan. S.block = yang berlaku di sana, S.blockAsk = jawabannya belum datang
// untuk pilihan S.blockWant. full = lewat layanan FarGrip di sana; tanpa itu jendela Administrator dan mouse di sebagian game tetap lolos.
function renderBlock() {
  $('#secBlock').checked = S.blockAsk ? S.blockWant : !!S.block;
  $('#lockBadge').hidden = !S.block;
  const note = $('#secBlockNote');
  note.hidden = !S.block;
  note.textContent = !S.block ? '' : S.blockFull ? tr('Orang di sana melepasnya dengan Ctrl+Alt+Del. Itu tertulis di layarnya.')
    : tr('FarGrip di sana jalan tanpa layanannya, jadi jendela Administrator dan mouse di sebagian game tetap bisa dipakai orang di sana. Ctrl+Alt+Shift+F12 melepasnya.');
}
// again = dipasang lagi sendiri di awal sambungan
function blockSend(on, again) {
  if (on && S.viewOnly) { renderBlock(); return toast(S.hostViewOnly ? tr('PC itu hanya mengizinkan melihat') : tr('Tidak bisa saat mode lihat saja')); }
  if (!hostCan('inputlock')) return renderBlock();
  S.blockWant = on;
  clearTimeout(S.blockAsk);
  S.blockAsk = setTimeout(() => {
    S.blockAsk = 0;
    renderBlock();
    if (!again) toast(tr('PC remote belum menjawab. Coba lagi sebentar lagi.'), null, null, 6000);
  }, 8000);
  sendCtrl({ t: 'inputlock', on, owner: privOwner() });
  renderBlock();
}
function onBlock(m) {
  clearTimeout(S.blockAsk); S.blockAsk = 0;
  S.block = !!m.on; S.blockFull = !!m.full;
  if (!m.err || m.killed) pcSet({ block: S.block }); // ditolak: sesi berikutnya boleh mencobanya lagi
  const why = trHost(m.err);
  if (m.killed) toast(why, m.again && tr('Blokir lagi'), () => blockSend(true), 12000);
  else if (m.err) toast(tr('Keyboard dan mouse PC itu tidak bisa diblokir: {why}', { why }), null, null, 9000);
  else if (m.held) toast(tr('Dilepas dari sini, tetapi perangkat lain masih memblokirnya.'), null, null, 7000);
  renderBlock();
}
$('#secBlock').onchange = (e) => blockSend(e.target.checked);
$('#lockBadge').onclick = () => blockSend(false);
renderSecurity();

// ---------------- overlay privasi ----------------
// Digambar PC itu sendiri, jadi tidak ada gambar yang dikirim: hanya nama pemandangannya (pemandangan.js di sini, pemandangan.go di sana)
// beserta tulisannya. Warnanya untuk FarGrip versi lama, yang belum mengenal pemandangan dan menampilkan tulisannya saja.
const PRIV = [
  { id: 'black', name: tr('Gelapkan layar'), bg: '#000000', fg: '#FFFFFF', title: '', sub: '', tip: tr('Semua monitor PC remote ditutup hitam. Monitornya tetap menyala, dan menu Start serta notifikasi Windows masih bisa terlihat di sana.') },
  { id: 'off', name: tr('Matikan layar'), bg: '#000000', fg: '#FFFFFF', title: '', sub: '', dark: true, // hitam, dan monitornya dimatikan
    tip: tr('Monitor PC remote sungguh dimatikan. Dari sini PC-nya tetap terlihat dan bisa dipakai. Layar laptop dan monitor DisplayPort perlu layar virtual, yang dipasang sekali dari sini.') },
  { id: 'akuarium', scene: 'akuarium', name: tr('Akuarium'), bg: '#0B3A5C', fg: '#FFFFFF', title: tr('Jangan diketuk kacanya.'), sub: tr('Ikannya lagi sibuk. PC ini juga.') },
  { id: 'hujan', scene: 'hujan', name: tr('Hujan malam'), bg: '#17193A', fg: '#FFFFFF', title: tr('Nunggu hujan reda.'), sub: tr('PC ini dipakai lagi sebentar lagi.') },
  { id: 'perapian', scene: 'perapian', name: tr('Perapian'), bg: '#2B1512', fg: '#FFE6BD', title: tr('Menghangatkan prosesor.'), sub: tr('Duduk saja dulu.') },
  { id: 'angkasa', scene: 'angkasa', name: tr('Luar angkasa'), bg: '#0A0918', fg: '#FFFFFF', title: tr('PC ini lagi di luar jangkauan.'), sub: tr('Perkiraan mendarat: sebentar lagi.') },
  { id: 'kucing', scene: 'kucing', name: tr('Kucing tidur'), bg: '#2A2850', fg: '#FFFFFF', title: tr('Sst, lagi tidur.'), sub: tr('Jangan dibangunkan, jangan diklik.') },
  { id: 'afk', scene: 'kopi', name: 'AFK', bg: '#2B1B12', fg: '#FFD9A0', title: tr('Lagi AFK, ngopi dulu.'), sub: tr('Sebentar lagi balik.') },
  { id: 'privacy', scene: 'aurora', name: tr('Aurora'), bg: '#0A2540', fg: '#8EE0FF', title: tr('Layar privasi aktif.'), sub: tr('PC ini sedang dipakai secara pribadi.') },
  { id: 'jam', scene: 'jam', name: tr('Jam'), bg: '#0D1B2E', fg: '#FFFFFF', title: '', sub: '' },
  { id: 'logo', scene: 'logo', name: tr('Logo memantul'), bg: '#050507', fg: '#FFFFFF', title: '', sub: '' },
  { id: 'accessed', scene: 'mata', name: tr('Sepasang mata'), bg: '#0B0F25', fg: '#FFFFFF', title: tr('PC ini sedang diakses dari jauh.'), sub: tr('Mohon jangan disentuh.') },
  { id: 'tv', scene: 'tv', name: tr('TV tanpa sinyal'), bg: '#141414', fg: '#FFFFFF', title: tr('TIDAK ADA SINYAL'), sub: tr('Coba pukul pelan sisi kirinya.') },
  { id: 'terminal', scene: 'terminal', name: tr('Terminal'), bg: '#031403', fg: '#33FF66', mono: true, title: '', sub: '[04:03:02] SYSTEM LOG: IDLE MONITORING ACTIVE.\n[04:03:05] ALERT: PERIPHERAL MOTION DETECTED.\n[04:03:10] WARNING: SUBJECT APPROACHING.\n[04:03:16] PROXIMITY CRITICAL. ENGAGING DEFENSIVE PROTOCOL.' },
  { id: 'bsod', scene: 'bsod', name: tr('Layar biru'), bg: '#0B67C2', fg: '#FFFFFF', title: tr(':( Terjadi masalah pada PC ini'), sub: tr('Kami sedang mengumpulkan informasi galat, lalu PC akan dimulai ulang.\n\n42% selesai') },
  { id: 'update', scene: 'update', name: tr('Pembaruan'), bg: '#0F6CC8', fg: '#FFFFFF', title: tr('Sedang mengerjakan pembaruan'), sub: tr('Selesai 30%. Jangan matikan komputer Anda.') },
  { id: 'white', name: tr('Putih'), bg: '#FFFFFF', fg: '#222222', title: '', sub: '' },
];
// privOf = preset id beserta ubahan orangnya (overlay.js): said = teksnya diganti, own = overlay buatan sendiri
function privOf(id) {
  const p = PRIV.find((x) => x.id === id), t = p && Overlay.text(id);
  return t ? { ...p, ...t, said: true } : p || Overlay.get(id);
}
const privEdits = (p) => !!p && !!(p.own || p.scene || p.id === 'white'); // yang bisa disesuaikan: "Gelapkan layar" dan "Matikan layar" sengaja tanpa tulisan
// preset yang dipakai tombol fungsinya: yang terakhir dipakai. Simpanan yang presetnya sudah tidak ada jatuh ke layar privasi biasa.
const privPick = () => (privOf(ccGet().privLast) || privOf('privacy')).id;
// untuk Pratinjau dan Sesuaikan: yang tampil di PC itu (atau baru diminta), dan bila tidak ada yang terakhir dipakai
const privAim = () => { const id = S.privBusy || S.priv || 'none'; return privOf(id === 'none' ? privPick() : id); };

// privFace = gambar preset p: kartu kecil, atau seperti di monitor w x h piksel, sama dengan yang tampil di PC itu (sceneGrid di pemandangan.go).
// fine = lebarnya mengikuti halaman: tiap titiknya dibesarkan utuh dulu, supaya goresan hurufnya tetap sama tebal sesudah dikecilkan lagi
function privFace(p, w, h, fine) {
  const big = !!w, own = p.own || !p.scene && !!(p.title + p.sub).trim(), c = document.createElement(p.scene || own ? 'canvas' : 'div');
  c.className = 'pf'; c.classList.toggle('fine', own || !!fine);
  if (big) c.textContent = [p.title, p.sub].join('\n'); else c.setAttribute('aria-hidden', 'true');
  if (own) {
    const k = big ? Math.min(1, 1920 / w) : 1;
    c.width = big ? w * k : 384; c.height = big ? h * k : 216;
    Overlay.show(c, p);
  }
  if (own || !p.scene) {
    c.style.background = p.bg;
    if (p.dark && !big) c.append(svgIcon('s-power'));
    return c;
  }
  const z = big ? Math.max(1, Math.floor(Math.min(w / 480, h / 270))) : 1, said = p.said ? Overlay.say(p) : p;
  const dots = fine ? document.createElement('canvas') : c;
  dots.width = big ? Math.ceil(w / z) : 192; dots.height = big ? Math.ceil(h / z) : 108; c.dot = z; c.dataset.scene = p.scene;
  if (fine) { c.width = dots.width * 3; c.height = dots.height * 3; }
  c.privDraw = (now, still) => {
    const at = new Date(), day = at.toLocaleDateString(bdLang.lang === 'en' ? 'en-GB' : 'id-ID', { weekday: 'long', day: 'numeric', month: 'long', year: 'numeric' });
    if (!c.t0) c.t0 = now - (big ? 0 : Pemandangan.STILL); // di kartu, yang berpersen langsung tampil sudah jalan setengahnya
    c.last = now;
    Pemandangan.paint(dots, p.scene, still ? Pemandangan.STILL : Math.round(now - c.t0), { title: said.title, sub: said.sub, marks: said.marks, day, now: [at.getHours(), at.getMinutes(), at.getSeconds()], mini: !big });
    if (fine) { const g = c.getContext('2d'); g.imageSmoothingEnabled = false; g.drawImage(dots, 0, 0, c.width, c.height); }
  };
  return c;
}

// Kartu dan pratinjaunya bergerak selama tampil, bergiliran dan paling banyak seperenam waktu halaman ini: gambar PC yang sedang diremote di
// belakangnya tidak ikut tersendat. Diam, kecuali jamnya, bila orangnya atau sistemnya meminta begitu.
const privCalm = matchMedia('(prefers-reduced-motion: reduce)');
let privRaf = 0, privClock = 0, privTurn = 0, privRest = 0;
function privMove() {
  cancelAnimationFrame(privRaf);
  clearTimeout(privClock);
  const big = $('#privPreview'), from = !big.hidden ? big : $('#secModal').hidden ? null : OV ? $('#ovView') : $('#privGrid');
  const list = from ? from.querySelectorAll('canvas[data-scene]') : [];
  if (!list.length) return;
  const still = privCalm.matches || !!ccGet().still, now = performance.now(), clocks = [...list].filter((c) => c.dataset.scene === 'jam');
  if ([...list].some((c) => c.still !== still)) list.forEach((c) => { c.still = still; c.privDraw(now, still); });
  else if (still) clocks.forEach((c) => c.privDraw(now, true));
  else if (now >= privRest) {
    for (let i = 0; i < list.length && performance.now() - now < 4; i++) {
      const c = list[privTurn++ % list.length];
      if (now - c.last >= (list.length > 1 ? 66 : 33)) c.privDraw(now); // pratinjaunya secepat di PC itu (sceneEvery)
    }
    privRest = now + 6 * (performance.now() - now);
  }
  if (!still) privRaf = requestAnimationFrame(privMove);
  else if (clocks.length) privClock = setTimeout(privMove, 1010 - Date.now() % 1000);
}

function privAfter() {
  if (!S.privKeep || !hostHas('privkeep')) return '';
  return S.privKeep === 'touch' && hostHas('privtouch') ? 'touch' : 'keep';
}

function renderPriv() {
  const cur = S.priv, mon = S.privMon;
  const pb = $('#privBadge');
  pb.hidden = !cur;
  const txt = cur === 'off' && mon && mon.off && mon.off === mon.n ? tr('Monitor PC remote dimatikan')
    : cur === 'black' || cur === 'off' ? tr('Layar PC remote digelapkan') : tr('Overlay privasi aktif');
  pb.querySelector('span').textContent = txt; pb.title = txt; // layar sempit: tinggal ikonnya
  const after = privAfter();
  $('#privAfter').value = after;
  $('#privAfterNote').textContent = after === 'keep' ? tr('Yang membukanya: "Tidak ada" di sesi berikutnya, pintasan darurat, atau PC itu dimulai ulang.')
    : after ? tr('Siapa pun yang mengetik atau mengklik di PC remote membukanya. Kalau PC-nya juga dikunci, yang muncul layar kunci Windows.') : '';
  $('#privStill').checked = !!ccGet().still;
  const g = $('#privGrid'), black = g.querySelector('[data-id="black"]');
  // sejak versi yang punya blokir input, layanan FarGrip di sana menaruh layar privasinya di atas menu Start juga
  if (black) black.title = hostHas('inputlock') && S.info && S.info.lockscreen === 'ok'
    ? tr('Semua monitor PC remote ditutup hitam, juga menu Start, notifikasi, dan panah mouse-nya. Monitornya tetap menyala.') : privOf('black').tip;
  if (!g.children.length) privCards();
  const sel = S.privBusy || cur || 'none'; // yang baru diklik langsung bertanda; jawaban PC itu yang menentukan
  g.querySelectorAll('.priv-card').forEach((b) => {
    b.classList.toggle('sel', b.dataset.id === sel);
    b.setAttribute('aria-selected', String(b.dataset.id === sel));
  });
  $('#privEdit').disabled = !privEdits(privAim());
  $('#privEdit').title = $('#privEdit').disabled ? tr('Pilih overlay-nya dulu') : '';
  if (OV) ovButtons();
}
// Kartunya: yang tanpa gambar, yang buatan sendiri, lalu yang bawaan. Disusun lagi sesudah orangnya mengubah overlay buatannya.
function privCards() {
  const g = $('#privGrid'), mine = Overlay.own().map((p) => ({ ...p, name: p.title.trim() || tr('Buatan sendiri') }));
  g.textContent = '';
  for (const p of [{ id: 'none', name: tr('Tidak ada') }, ...PRIV.slice(0, 2), ...(mine.length < Overlay.MAX ? [{ id: 'new', name: tr('Buat sendiri') }] : []), ...mine, ...PRIV.slice(2)]) {
    const b = document.createElement('button'), pic = document.createElement('span'), nm = document.createElement('span');
    b.type = 'button'; b.className = 'priv-card'; b.dataset.id = p.id; b.title = p.tip || (p.own ? p.name : ''); b.setAttribute('role', 'option');
    pic.className = 'pic'; pic.append(p.id === 'none' ? privSelf() : p.id === 'new' ? svgIcon('i-plus') : privFace(p)); nm.className = 'nm'; nm.textContent = p.name;
    b.append(pic, nm);
    b.onclick = () => { $('#privErr').textContent = ''; if (p.id === 'new') ovNew(); else privSend(p.id !== 'none', p.id); };
    g.append(b);
  }
}

// "Tidak ada": desktop PC itu apa adanya, dari gambar sesinya (privSnap)
function privSelf() {
  const d = document.createElement('div'), c = document.createElement('canvas');
  d.classList.add('pf', 'self'); c.width = 192; c.height = 108; c.setAttribute('aria-hidden', 'true');
  d.append(svgIcon('s-eye'), c);
  return d;
}
function privSnap() {
  const c = $('#privGrid .self canvas');
  if (c && video.videoWidth) c.getContext('2d').drawImage(video, 0, 0, c.width, c.height);
}
// sesi berakhir: jendela Keamanan tertutup, dan gambar desktop PC itu tidak tertinggal di sini
function privForget() {
  privPreview(false);
  secClose(); // bisa memasang gambar itu lagi, jadi dihapus sesudahnya
  const c = $('#privGrid .self canvas');
  if (c) c.getContext('2d').clearRect(0, 0, c.width, c.height);
}

// host lama dan host SYSTEM tidak punya semua fitur Keamanan: beri tahu sebabnya, jangan diam saja
// (cap -> [kalimat untuk host SYSTEM, kalimat untuk host versi lama])
const NO_CAP = {
  hostmute: [tr('FarGrip di PC itu belum dibuka oleh pengguna Windows-nya, jadi belum ada bisukan PC remote.'),
    tr('PC remote masih memakai FarGrip versi lama, jadi belum ada bisukan PC remote. Salin versi terbaru ke PC itu.')],
  privacy: [tr('FarGrip di PC itu belum dibuka oleh pengguna Windows-nya, jadi belum ada mode privasi.'),
    tr('PC remote masih memakai FarGrip versi lama, jadi belum ada mode privasi. Salin versi terbaru ke PC itu.')],
  privkeep: [tr('FarGrip di PC itu belum dibuka oleh pengguna Windows-nya, jadi belum ada mode privasi.'),
    tr('PC remote masih memakai FarGrip versi lama, jadi layar privasinya selalu terbuka lagi setelah sesi. Perbarui FarGrip di sana dulu.')],
  privtouch: [tr('FarGrip di PC itu belum dibuka oleh pengguna Windows-nya, jadi belum ada mode privasi.'),
    tr('PC remote masih memakai FarGrip versi lama, jadi layar privasinya belum bisa dibuka dengan menyentuh PC-nya. Perbarui FarGrip di sana dulu.')],
  inputlock: ['', tr('PC remote masih memakai FarGrip versi lama, jadi keyboard dan mouse-nya belum bisa diblokir. Perbarui FarGrip di sana dulu.')],
  mickam: [tr('FarGrip di PC itu belum dibuka oleh pengguna Windows-nya, jadi mikrofon dan kamera belum bisa dipakai di sana.'),
    tr('PC remote masih memakai FarGrip versi lama, jadi mikrofon dan kamera belum bisa dipakai di sana. Salin versi terbaru ke PC itu.')],
};
function hostCan(cap) {
  if (S.info && (S.info.caps || []).includes(cap)) return true;
  if (sysHost() && NO_CAP[cap][0]) toast(sysNote(NO_CAP[cap][0]), null, null, 9000);
  else toast(NO_CAP[cap][1], null, null, 6000);
  return false;
}
// S.privWant = preset yang diminta orangnya; bertahan saat menyambung ulang. S.priv = yang benar-benar tampil di PC itu.
// S.privTheirs = yang tampil di sana dipasang perangkat lain dan isinya lain dari yang di sini (teks overlay yang sama bisa diganti di tiap perangkat):
// isinya dibiarkan sampai orangnya memilih kartu atau "Pakai" di sini. S.privStale = overlay yang ubahannya belum dikirim.
// Kode acak ini mengenalkan jendela sesi ini ke PC itu setelah menyambung ulang; PC versi lama mengabaikannya.
const privOwner = () => S.privOwner || (S.privOwner = [...crypto.getRandomValues(new Uint8Array(16))].map((x) => x.toString(16).padStart(2, '0')).join(''));
function privPost(o) {
  const c = S.ch.ctrl;
  if (c && c.readyState === 'open') { try { c.send(JSON.stringify({ t: 'privacy', owner: privOwner(), ...o })); } catch { /* */ } }
}
// why = kenapa dikirim, bila bukan karena orangnya memilih preset:
//   again  dipasang lagi sendiri setelah menyambung ulang, juga selama mode lihat saja
//   last   menyala waktu PC itu terakhir ditinggal
//   kept   masih menyala dari sesi sebelumnya, dan sesi ini yang memegangnya sekarang
//   keep   hanya pilihan "Setelah sesi selesai" atau "Jangan putar animasi" yang berganti
//   edit   overlay yang sedang tampil diubah di sini (Sesuaikan)
//   fill   gambar overlay yang baru diminta sudah jadi: layarnya sudah ditutup lebih dulu dengan warna dan tulisannya
// spec.lang ('id' / 'en') = bahasa teksnya, supaya PC itu menulis petunjuk pintasannya dalam bahasa yang sama; host lama
// mengabaikannya
function privSend(on, id, why) {
  if (on && !why && S.viewOnly) return toast(S.hostViewOnly ? tr('PC itu hanya mengizinkan melihat') : tr('Tidak bisa saat mode lihat saja'));
  if (why && !hostHas('privacy')) { // mis. aplikasi di PC itu berhenti dan layanannya mengambil alih
    S.privWant = '';
    return toast(tr('Mode privasi tidak menyala lagi: tidak tersedia di sambungan yang baru. Layar PC itu bisa terlihat orang di sana.'), null, null, 9000);
  }
  if (on && !hostCan('privacy')) return;
  const own = hostHas('privown'), p = privOf(id) || (why && own ? { id, bg: '#000000', fg: '#FFFFFF', title: '', sub: '', far: true } : null); // far = overlay buatan sendiri di perangkat lain
  if (on && !p) return;
  if (!on || !why || why === 'last' || why === 'edit') S.privTheirs = false;
  S.privPending = S.privWant = on ? id : '';
  S.privBusy = on ? id : 'none';
  if (why !== 'fill') S.privWhy = why || '';
  if (why !== 'keep') S.privMon = null;
  clearTimeout(S.privT);
  const turn = ++privAsks, ch = S.ch.ctrl, same = on && (!!p.far || !!S.privTheirs), late = () => turn !== privAsks || ch !== S.ch.ctrl || S.privWant !== (on ? id : ''); // sudah diganti, dimatikan, atau sambungannya sudah lain
  const go = (art) => { // art = yang digambar di sini untuk overlay ini (Overlay.art)
    if (late()) return;
    S.privT = setTimeout(() => {
      S.privBusy = '';
      renderPriv();
      toast(tr('PC remote tidak menjawab perintah privasi. Pastikan FarGrip di sana versi terbaru.'), null, null, 6000);
    }, 5000);
    S.privArt = art;
    privKeep(art);
    if (!on) return privPost({ on: false });
    if (art || !wait) S.privStale = '';
    const ask = { on: true, spec: { bg: p.bg, fg: p.fg, title: p.title, sub: p.sub, mono: !!p.mono, scene: p.scene, still: (!!p.scene && !!ccGet().still) || undefined, dark: p.dark, lang: bdLang.lang, id: p.id, keep: !!S.privKeep, touch: privAfter() === 'touch' || undefined, whole: !!p.whole || undefined } };
    if (art) Object.assign(ask.spec, art[own ? 'spec' : 'old']);
    if (why && why !== 'edit') ask.again = true;
    if (same) ask.same = true;
    privPost(ask);
  };
  const art = on && !same ? Overlay.art(p) : null, wait = !!art && !!art.then;
  if (why === 'edit' && own && S.priv === id) { // berkasnya lebih dulu, supaya layar di sana langsung berganti ke yang sudah jadi
    Promise.resolve(art).then((a) => a && privShip(a).then(() => a)).then(go, () => go(null));
  } else if (wait && (why === 'again' || why === 'kept' || S.priv === id)) art.then(go, () => go(null)); // layarnya masih tertutup overlay itu juga
  else {
    go(wait ? null : art); // ditutup sekarang juga; gambarnya menyusul
    if (wait && own) art.then(() => { if (!late()) privSend(true, id, 'fill'); }, () => { /* tinggal warna dan tulisannya */ });
  }
  renderPriv();
}
let privAsks = 0;

// Berkas overlay yang diubah di sini dikirim terpisah dan berpotong-potong, satu per satu, selama masih dipakai overlay yang diminta (want). Yang sedang
// dikirim tidak dimulai lagi dari awal walau teksnya berganti terus. got: nama → false selagi dikirim, true sesudah PC itu mengaku menerimanya.
let privLine = { ch: null, want: new Map(), got: new Map(), end: Promise.resolve() };
function privKeep(art) {
  if (privLine.ch !== S.ch.ctrl) privLine = { ch: S.ch.ctrl, want: null, got: new Map(), end: Promise.resolve() };
  privLine.want = art ? art.files : new Map();
}
// need = yang disebut PC itu belum ada di sana; tanpa itu semua yang belum pernah dikirim
function privShip(art, need) {
  privKeep(art);
  const l = privLine, c = l.ch;
  for (const id of need || art.files.keys()) {
    const b = art.files.get(id), was = l.got.get(id);
    if (!b || was === false || was && !need) continue; // sedang dikirim, atau sudah sampai
    l.got.set(id, false);
    l.end = l.end.then(async () => {
      for (let i = 0, n = Math.ceil(b.length / CLIP_CHUNK); i < n; i++) {
        while (c.readyState === 'open' && c.bufferedAmount > 256 * 1024 && l.want.has(id)) await new Promise((r) => setTimeout(r, 10));
        if (c.readyState !== 'open' || !l.want.has(id)) return l.got.delete(id);
        c.send(JSON.stringify({ t: 'privpic', id, i, n, d: bytesToB64(b.subarray(i * CLIP_CHUNK, (i + 1) * CLIP_CHUNK)) }));
      }
    }).catch(() => l.got.delete(id)); // kanalnya tertutup di tengah jalan
  }
  return l.end;
}
function onPrivPic(m) {
  if (m.ok) privLine.got.set(m.id, true); else privLine.got.delete(m.id);
  if (!m.ok) toast(tr('Gambar overlay tidak bisa dipasang di PC remote: {why}', { why: trHost(m.err) || tr('PC itu tidak menyebut sebabnya') }), null, null, 7000);
}
// privStart: layar privasi di awal sambungan. m = info dari PC itu, c = yang diingat tentang PC itu.
function privStart(m, c) {
  if (S.privWant) return privSend(true, S.privWant, 'again'); // tersambung ulang: PC itu menahan layarnya tertutup 30 detik
  if (m.viewOnly) return;
  if (m.kept) { // dibiarkan menyala oleh sesi sebelumnya, bisa dari perangkat lain
    const p = privOf(m.kept), t = m.keptText || ['', ''];
    S.privKeep = m.keptTouch ? 'touch' : true;
    const mine = !S.viewOnly && (!!p || hostHas('privown')); // selain itu hanya melihat, atau presetnya belum dikenal di sini: tetap dipegang PC itu sendiri
    const say = p && p.said ? Overlay.say(p) : p;
    S.privTheirs = hostHas('privown') && !(p && p.own) && (!say || say.title !== t[0] || say.sub !== t[1]);
    if (!mine) S.priv = m.kept;
    renderPriv();
    return mine && privSend(true, m.kept, 'kept');
  }
  if (!c.priv || S.viewOnly) return;
  if (!privOf(c.priv)) { // overlay buatan sendiri yang sudah dihapus, atau hanya diingat tab yang lalu: layarnya tetap ditutup, dengan yang hitam
    if (!c.priv.startsWith('own-')) return;
    c = { ...c, priv: 'black' };
  }
  if ((m.privOff || 0) > (c.at || 0)) return pcSet({ priv: '' }); // sejak itu dimatikan dari perangkat lain
  if ((m.privStop || 0) > (c.at || 0)) { // atau dengan pintasan darurat di sana: jangan menyala lagi tanpa diminta
    pcSet({ priv: '' });
    return toast(tr('Orang di PC itu mematikan layar privasinya, jadi tidak dinyalakan lagi sendiri.'), trc('privasi', 'Nyalakan'), () => privSend(true, c.priv), 10000);
  }
  privSend(true, c.priv, 'last');
}
// Sesi diakhiri dengan sengaja: layar PC itu dibuka dulu, sebelum pamit. Tidak dipanggil saat menyambung ulang. Selain '' layarnya tetap
// menyala sesudah ini (privAfter).
function privDrop() {
  const on = !!(S.priv || S.privWant), stay = on ? privAfter() : '';
  if (on && !stay) privPost({ on: false, end: true });
  S.priv = S.privWant = '';
  return stay;
}
function onPrivacy(m) {
  clearTimeout(S.privT);
  S.privBusy = '';
  if (m.ok && m.on) {
    const old = S.privPending === 'off' && !m.dark; // FarGrip versi lama di PC itu hanya bisa menggelapkan
    S.priv = old ? 'black' : S.privPending;
    ccSet({ privLast: S.privPending });
    pcSet({ priv: S.privPending, keep: S.privKeep || false, at: m.at || 0 });
    const p = privOf(S.priv) || {}, art = S.privArt, mine = !old && !hostHas('privown') && (p.own ? p.pic || p.size || p.pos : art && (art.files.size || ['jam', 'logo'].includes(p.id))); // yang digambar di sini tidak sampai
    if (m.need && art) privShip(art, m.need);
    const odd = [ // yang berjalan seperti biasa cukup terlihat di lencananya
      !m.clicks ? tr('Selama overlay tampil, klik dan scroll dari sini belum sampai; keyboard tetap jalan.') // host versi lama: jendela overlay-nya menelannya
        : !m.guard && tr('Keyboard dan mouse di sana tidak diblokir.'),
      old && tr('Monitornya belum bisa dimatikan: FarGrip di sana versi lama. Perbarui dulu.'),
      mine && tr('Ubahanmu tidak tampil seutuhnya: FarGrip di sana versi lama. Perbarui dulu.'),
    ].filter(Boolean);
    if (odd.length && !S.privWhy) toast([S.priv === 'black' || S.priv === 'off' ? tr('Layar PC remote digelapkan.') : tr('Overlay privasi aktif di PC remote.'), ...odd].join(' '), null, null, 7000);
    if (S.priv === 'off' && S.privMon) privMonTell(); // hasilnya sampai lebih dulu
  } else if (m.ok) {
    S.priv = '';
    pcSet({ priv: '' });
    if (m.held) toast(tr('Mode privasi dimatikan untuk sesi ini. Pengontrol lain masih menyalakannya di PC itu.'), null, null, 7000);
  } else { // ditolak (m.on: preset sebelumnya masih tampil), atau berakhir di PC itu (killed)
    if (!m.on) S.priv = '';
    S.privWant = S.privPending = S.priv;
    pcSet({ priv: S.priv });
    const why = trHost(m.err) || tr('PC itu tidak menyebut sebabnya');
    $('#privErr').textContent = why;
    toast(m.killed ? why : tr('Mode privasi tidak bisa dinyalakan: {why}', { why }), null, null, 9000);
  }
  renderPriv();
}
// Hasil "Matikan layar", beberapa detik sesudah layarnya digelapkan: off dari n monitor PC itu sungguh mati. Dikirim lagi bila berubah.
// need = yang belum ada di PC itu supaya sisanya mati juga: 'pasang' layar virtualnya, 'layanan' FarGrip, atau 'kunci': Windows-nya terkunci.
function onPrivMon(m) {
  S.privMon = { n: m.n | 0, off: m.off | 0, need: m.need };
  if (S.priv !== 'off') return;
  renderPriv();
  privMonTell();
}
// Hanya bila diminta sekarang, dan masih ada yang menyala: selebihnya lencananya yang menyebut.
function privMonTell() {
  const { n, off, need } = S.privMon;
  if (S.privWhy || off && off === n) return;
  if (need === 'pasang') {
    return toast(tr('Monitor di PC itu baru digelapkan. Supaya sungguh mati, pasang layar virtual sekali di sana. Tidak perlu restart.'), tr('Pasang'), privSetup, 30000);
  }
  if (need === 'layanan') return toast(tr('Monitor di PC itu hanya digelapkan. Supaya sungguh mati, pasang dulu layanan FarGrip di sana: tombol Pasang pada pemberitahuan layanan di dasbornya.'), null, null, 12000);
  if (need === 'kunci') return toast(tr('Windows di PC itu sedang terkunci. Monitornya dimatikan begitu kuncinya dibuka.'), null, null, 9000);
  toast(off ? tr('{off} dari {n} monitor PC remote sudah mati. Sisanya tidak bisa dimatikan dari jauh, jadi hanya digelapkan.', { off, n })
    : tr('Monitor PC remote tidak bisa dimatikan dari jauh, jadi hanya digelapkan.'), null, null, 7000);
}
// Layar virtual: desktop PC itu pindah ke sana, dan monitor aslinya kehilangan sinyal lalu mati. Dipasang layanan FarGrip di PC itu, tanpa
// pertanyaan Windows; sesudahnya "Matikan layar" langsung dicoba lagi (privmon).
function privSetup() {
  if (S.viewOnly) return toast(S.hostViewOnly ? tr('PC itu hanya mengizinkan melihat') : tr('Tidak bisa saat mode lihat saja'));
  sendCtrl({ t: 'privsetup' });
  toastBusy(tr('Memasang layar virtual di PC remote…'), null, null, 180000);
}
function onPrivSetup(m) {
  if (m.ok) toastDone();
  else toast(tr('Layar virtual tidak bisa dipasang: {why}', { why: trHost(m.err) || tr('PC itu tidak menyebut sebabnya') }), null, null, 12000);
}
// "Setelah sesi selesai": '' layarnya terbuka lagi, 'keep' tetap menyala, 'touch' tetap menyala sampai ada yang mengetik atau mengklik di
// PC itu. S.privKeep = pilihannya untuk PC itu: false, true, atau 'touch'.
function setPrivAfter(v) {
  if (S.viewOnly) toast(S.hostViewOnly ? tr('PC itu hanya mengizinkan melihat') : tr('Tidak bisa saat mode lihat saja'));
  else if (v !== privAfter() && (!v || hostCan(v === 'touch' ? 'privtouch' : 'privkeep'))) {
    S.privKeep = v === 'touch' ? 'touch' : !!v;
    pcSet({ keep: S.privKeep });
    const id = S.privWant || S.priv; // juga yang belum dijawab PC itu
    if (id && (privOf(id) || hostHas('privown'))) privSend(true, id, S.privStale === id ? 'edit' : 'keep');
  }
  renderPriv(); // juga bila ditolak: pilihannya kembali
}
$('#privAfter').onchange = (e) => setPrivAfter(e.target.value);
$('#privStill').onchange = (e) => { // "Jangan putar animasi", untuk semua PC
  ccSet({ still: e.target.checked });
  privMove();
  const p = privOf(S.priv);
  if (p && p.scene && !S.viewOnly) privSend(true, S.priv, S.privStale === S.priv ? 'edit' : 'keep');
};
$('#bSec').onclick = () => {
  ccClose();
  releaseKeys(); // yang masih ditahan: lepasnya tidak lagi sampai ke PC itu
  $('#privErr').textContent = '';
  renderSecurity(); renderPriv();
  $('#secModal').hidden = false;
  postCapture();
  privSnap(); privMove();
  ($('#privGrid .sel') || $('#privGrid .priv-card')).focus();
};
function secClose() {
  if ($('#secModal').hidden) return;
  if (OV) ovClose();
  $('#secModal').hidden = true;
  if (S.connected) postCapture();
  stage.focus();
}
document.querySelectorAll('#secModal [data-close]').forEach((b) => { b.onclick = secClose; });
$('#secModal').addEventListener('mousedown', (e) => { if (e.target === $('#secModal')) secClose(); });
// pratinjau layar penuh 10 detik di layar ini (klik atau Esc menutup)
let privPrevT = 0;
function privPreview(show) {
  const v = $('#privPreview');
  clearTimeout(privPrevT);
  v.hidden = !show;
  if (!show) return privMove(); // kartu di dialognya jalan lagi
  const d = devicePixelRatio, c = privFace(OV || privAim() || privOf(privPick()), innerWidth * d, innerHeight * d);
  if (c.dot) { c.style.width = c.width * c.dot / d + 'px'; c.style.height = c.height * c.dot / d + 'px'; }
  v.replaceChildren(c);
  privMove();
  privPrevT = setTimeout(() => privPreview(false), 10000);
}
$('#privPrev').onclick = $('#ovFull').onclick = () => privPreview(true);
$('#privPreview').onclick = () => privPreview(false);

// ---------------- Sesuaikan (Keamanan) ----------------
// OV = overlay yang sedang diubah, null bila editornya tertutup. Tiap perubahan langsung tersimpan, dan langsung tampil di PC itu bila overlay ini
// yang sedang tampil di sana.
let OV = null, ovPush = 0;
$('#privEdit').onclick = () => ovOpen(privAim());
function ovNew() { // tersimpan begitu ada yang diubah atau dipakai
  ovOpen({ id: 'own-' + Date.now().toString(36) + Math.random().toString(36).slice(2, 6), own: true, title: '', sub: '', bg: '#14213D', fg: '#FFFFFF', size: '', pos: '' });
}
function ovOpen(p) {
  if (!privEdits(p)) return;
  OV = { ...p };
  $('#secMain').hidden = $('#secTitle').hidden = true;
  $('#ovEdit').hidden = $('#ovName').hidden = $('#ovBack').hidden = false;
  $('#ovName').textContent = p.own ? tr('Overlay buatanmu') : p.name;
  $('#ovTitleRow').hidden = p.scene === 'terminal'; // isinya hanya baris-baris yang diketik
  $('#ovSubName').textContent = p.scene === 'terminal' ? tr('Teks') : tr('Teks kecil');
  $('#ovSub').rows = p.scene === 'terminal' ? 6 : 2;
  $('#ovOwn').hidden = !p.own;
  $('#ovView').textContent = $('#ovErr').textContent = '';
  for (const [el, k] of OV_FIELDS) $(el).value = OV[k] || '';
  ovShow();
  $('#ovEdit').scrollTop = 0;
  if (!matchMedia('(pointer: coarse)').matches) (p.scene === 'terminal' ? $('#ovSub') : $('#ovTitle')).focus(); // di HP keyboard layarnya langsung menutupi pratinjaunya
}
const OV_FIELDS = [['#ovTitle', 'title'], ['#ovSub', 'sub'], ['#ovFit', 'whole'], ['#ovBg', 'bg'], ['#ovFg', 'fg'], ['#ovSize', 'size'], ['#ovPos', 'pos']];
for (const [el, k] of OV_FIELDS) $(el).addEventListener('input', (e) => ovSet({ [k]: e.target.value }));
function ovSet(patch) {
  Object.assign(OV, patch);
  if (OV.own) Overlay.put(OV);
  else {
    const p = PRIV.find((x) => x.id === OV.id);
    OV.said = OV.title !== p.title || OV.sub !== p.sub;
    Overlay.setText(OV.id, OV.said ? { title: OV.title, sub: OV.sub } : null);
  }
  ovShow();
  clearTimeout(ovPush);
  if (S.privWant !== OV.id || S.privTheirs) return;
  S.privStale = OV.id;
  ovPush = setTimeout(ovSend, 500, OV.id);
}
function ovSend(id) { // overlay id baru diubah; tidak menyalakannya lagi bila baru saja dimatikan (privWant), dan tidak mengganti yang dari perangkat lain
  clearTimeout(ovPush); ovPush = 0;
  if (S.connected && !S.viewOnly && S.privWant === id && !S.privTheirs) privSend(true, id, 'edit');
}
// pratinjaunya di monitor PC itu yang sedang dilihat, dengan gerak yang tidak mulai dari awal tiap kali satu huruf diketik
function ovShow() {
  const m = ((S.info && S.info.monitors) || [])[(S.settings && S.settings.monitor) || 0] || { W: 1920, H: 1080 };
  const v = $('#ovView'), was = v.firstChild, c = privFace(OV, m.W, m.H, true);
  c.t0 = was ? was.t0 : performance.now() - Pemandangan.STILL;
  v.classList.toggle('tall', m.H > m.W);
  v.replaceChildren(c);
  privMove();
  ovButtons();
}
const ovOn = () => (S.privBusy || S.priv) === OV.id && !S.privTheirs; // yang sedang diubah inilah yang tampil di PC itu
function ovButtons() {
  const on = ovOn();
  $('#ovReset').hidden = !OV.said;
  $('#ovPick').textContent = $('#ovPick').disabled ? tr('Menyiapkan…') : OV.pic ? tr('Ganti gambar') : tr('Pilih gambar');
  $('#ovPicDel').hidden = $('#ovFitRow').hidden = !OV.pic;
  $('#ovLive').textContent = on ? tr('Tampil di PC remote') : '';
  $('#ovUse').textContent = on || S.viewOnly ? tr('Selesai') : tr('Pakai');
  $('#ovDel').hidden = !OV.own || !Overlay.get(OV.id);
}
function ovClose() {
  const id = OV.id;
  if (ovPush) ovSend(id);
  OV = null;
  $('#ovEdit').hidden = $('#ovName').hidden = $('#ovBack').hidden = true;
  $('#secMain').hidden = $('#secTitle').hidden = false;
  privCards();
  renderPriv();
  privSnap(); privMove();
  ($(`#privGrid [data-id="${id}"]`) || $('#privGrid .sel') || $('#privGrid .priv-card')).focus();
}
$('#ovBack').onclick = ovClose;
$('#ovUse').onclick = () => {
  const p = OV, use = !ovOn() && !S.viewOnly;
  if (use && p.own) Overlay.put(p);
  ovClose();
  if (use) { $('#privErr').textContent = ''; privSend(true, p.id); }
};
$('#ovReset').onclick = () => {
  const { title, sub } = PRIV.find((x) => x.id === OV.id);
  $('#ovTitle').value = title; $('#ovSub').value = sub;
  ovSet({ title, sub });
};
$('#ovDel').onclick = () => {
  const { id } = OV, on = S.privWant === id;
  if (!confirm(tr('Hapus overlay ini?'))) return;
  clearTimeout(ovPush); ovPush = 0;
  OV.gone = true;
  Overlay.drop(id);
  ovClose();
  if (on && S.connected && !S.viewOnly) privSend(true, 'black'); // yang sedang tampil di sana diganti layar hitam, bukan dibuka
};
$('#ovPicDel').onclick = () => ovSet({ pic: undefined });
$('#ovPick').onclick = () => $('#ovFile').click();
$('#ovFile').onchange = async (e) => {
  const f = e.target.files[0], p = OV, b = $('#ovPick');
  e.target.value = '';
  if (!f || !p) return;
  $('#ovErr').textContent = '';
  b.disabled = true; ovButtons(); // foto besar dari HP butuh beberapa detik
  try {
    const pic = await Overlay.keepPic(await Overlay.shrink(f));
    if (OV && OV.id === p.id) ovSet({ pic });
    else if (!p.gone) { // editornya sudah ditutup, mungkin sudah dipakai juga
      Overlay.put({ ...(Overlay.get(p.id) || p), pic });
      if (!OV) { privCards(); renderPriv(); privMove(); }
      if (S.privWant === p.id) S.privStale = p.id;
      ovSend(p.id);
    }
  } catch { if (OV && OV.id === p.id) $('#ovErr').textContent = tr('Gambar ini tidak bisa dibuka. Coba JPG atau PNG.'); }
  b.disabled = false;
  if (OV) ovButtons();
};
document.addEventListener('keydown', (e) => {
  if (e.key !== 'Escape') return;
  if (!$('#privPreview').hidden) privPreview(false); // pratinjaunya dulu, lalu editornya, lalu jendelanya
  else if (OV) { S.hkUp = e.code; ovClose(); }
  else if (!$('#secModal').hidden) { S.hkUp = e.code; secClose(); } // lepasnya Esc tidak dikirim ke PC itu
});

// ---------------- mode game (pointer lock) ----------------
function lockPointer() {
  const p = stage.requestPointerLock({ unadjustedMovement: true });
  if (p && p.catch) p.catch(() => stage.requestPointerLock());
}

function setGame(on) {
  S.game = on;
  $('#bGame').classList.toggle('on', on);
  if (S.settings) {
    sendCtrl({ t: 'settings', settings: { ...S.settings, drawCursor: on } });
    S.settings.drawCursor = on;
  }
  applyCursor();
  if (on) lockPointer();
  else if (document.pointerLockElement) document.exitPointerLock();
  $('#lockHint').hidden = !on || document.pointerLockElement === stage;
}

$('#bGame').onclick = () => setGame(!S.game);
document.addEventListener('pointerlockchange', () => {
  $('#lockHint').hidden = !S.game || document.pointerLockElement === stage;
  if (document.pointerLockElement !== stage) releaseKeys();
});

// ---------------- toolbar ----------------
document.querySelectorAll('[data-menu]').forEach((b) => {
  b.addEventListener('click', (e) => {
    e.stopPropagation();
    const d = document.getElementById(b.dataset.menu);
    const show = !d.classList.contains('show');
    closeMenus();
    d.classList.toggle('show', show);
    $('#bar').classList.toggle('pin', show);
  });
});
document.querySelectorAll('.drop').forEach((d) => d.addEventListener('click', (e) => e.stopPropagation()));
document.addEventListener('click', () => { closeMenus(); $('#bar').classList.remove('pin'); });
// Pusat Kontrol: tombol di bar atas sesi membuka menu (submenu terbuka saat disorot)
function ccClose() { $('#ccMenu').hidden = true; $('#ccBtn').classList.remove('on'); $('#ccBtn').setAttribute('aria-expanded', 'false'); }
$('#ccBtn').addEventListener('click', (e) => {
  e.stopPropagation();
  const open = $('#ccMenu').hidden;
  if (open) renderQuality();
  $('#ccMenu').hidden = !open;
  $('#ccBtn').classList.toggle('on', open);
  $('#ccBtn').setAttribute('aria-expanded', String(open));
});
// menu tetap terbuka setelah item diklik; tutup lewat klik di luar, Esc, atau tombol Pusat Kontrol.
// Pengecualian: Putus, dan Mode game saat dinyalakan (mouse dikunci ke layar remote). Di HP panelnya menutupi gambar PC itu, jadi
// yang hasilnya terlihat di sana menutup panelnya juga.
$('#ccMenu').addEventListener('click', (e) => {
  e.stopPropagation();
  if (e.target.closest('#bQuit, #bLend') || (e.target.closest('#bGame') && S.game) || (HP && e.target.closest('[data-combo], [data-power], #bKeys, #bFile, #bCombo'))) ccClose();
});
document.addEventListener('click', ccClose);
// sentuh / klik baris yang punya submenu: buka-tutup submenunya (Safari di HP tidak memberi fokus ke tombol,
// jadi :focus-within saja tidak cukup); hanya satu submenu terbuka
$('#ccMenu').addEventListener('click', (e) => {
  const row = e.target.closest('.cm-item > .cm');
  if (!row || !(HP || matchMedia('(max-width: 700px), (max-height: 500px)').matches)) return;
  const item = row.parentElement, open = !item.classList.contains('open');
  $('#ccMenu').querySelectorAll('.cm-item.open').forEach((x) => { if (x === item || x.contains(item)) return; x.classList.remove('open'); x.firstElementChild.setAttribute('aria-expanded', 'false'); });
  item.classList.toggle('open', open);
  row.setAttribute('aria-expanded', String(open));
});
$('#ccMenu').querySelectorAll('.cm-item > .cm').forEach((r) => r.setAttribute('aria-expanded', 'false'));
// submenu yang sudah diklik tetap terbuka lewat :focus-within; saat kursor pindah ke item lain, lepas fokusnya
// supaya submenu sebelumnya menutup sendiri (fokus keyboard tidak terganggu karena hanya bereaksi pada mouse)
$('#ccMenu').addEventListener('mouseover', (e) => {
  const item = e.target.closest('.cm-item'), act = document.activeElement;
  if (act && act !== document.body && $('#ccMenu').contains(act) && !(item && item.contains(act))) act.blur();
});
// tombol jendela di bar sesi (title bar Windows disembunyikan selama sesi)
$('#wMin').onclick = () => post({ cmd: 'min' });
$('#wMax').onclick = () => post({ cmd: 'max' });
$('#wClose').onclick = () => post({ cmd: 'close' });
$('#bar').addEventListener('mousedown', (e) => {
  if (!APP || e.button !== 0 || e.target.closest('button, .cmenu, input, textarea')) return;
  post({ cmd: e.detail === 2 ? 'max' : 'drag' });
});
document.addEventListener('keydown', (e) => { if (e.key === 'Escape') ccClose(); });
$('#bSound').onclick = () => {
  audio.muted = !audio.muted;
  pcSet({ sound: !audio.muted });
  if (!audio.muted) audio.play().catch(() => {});
  $('#bSound').classList.toggle('on', !audio.muted);
};
$('#bNextScr').onclick = () => stepScreen(1);
// chip kualitas dibuat dari <select> tersembunyi; klik = langsung terapkan
function renderQuality() {
  $('#qcModeBox').hidden = typeof (S.settings || {}).mode !== 'string'; // PC versi lama: belum punya mode
  const fast = ((S.info || {}).caps || []).includes('laju500'); // selain itu PC-nya menerima paling tinggi 100 Mbps
  [['#qMode', '#qcMode'], ['#qBitrate', '#qcBitrate'], ['#qFps', '#qcFps'], ['#qRes', '#qcRes']].forEach(([sid, bid]) => {
    const sel = $(sid), box = $(bid);
    box.innerHTML = '';
    [...sel.options].forEach((o) => {
      if (sid === '#qBitrate' && +o.value > 100000 && !fast && o.value !== sel.value) return;
      const c = document.createElement('button');
      c.type = 'button';
      c.className = 'qchip' + (o.value === sel.value ? ' on' : '');
      c.textContent = o.textContent;
      if (o.title) c.title = o.title;
      c.onclick = () => { sel.value = o.value; applyQuality(); renderQuality(); };
      box.append(c);
    });
  });
  noteFps();
  noteHz();
}

// Layar PC itu tidak pernah menggambar lebih sering dari monitornya, jadi FPS di atasnya tidak menambah gambar baru.
function noteHz() {
  const m = (S.info && S.info.monitors || [])[S.settings ? S.settings.monitor : 0], hz = m && m.Hz, pick = +$('#qFps').value;
  $('#qcHz').hidden = !(hz > 0 && pick > hz + 1);
  if (!$('#qcHz').hidden) $('#qcHz').textContent = tr('Layar PC itu {hz} Hz, jadi paling banyak {hz} gambar baru per detik.', { hz });
}

// Alasan FPS yang berjalan di bawah pilihan ("why" di pesan "src"); host lama tidak mengirimnya. secure dan agent: layarnya
// ditangkap layanan FarGrip, yang paling tinggi 60 fps.
const FPS_WHY = { __proto__: null, relay: 'relay', mode: tr('mode Mulus'), shared: tr('penonton lain'), cpu: tr('PC remote'),
  secure: tr('layar kunci / UAC'), agent: tr('FarGrip di sana belum dibuka') };
// Kenapa encoder PC itu memakai bitrate di bawah batasnya ("encwhy" di pesan "src").
const ENC_WHY = { __proto__: null, gpu: tr('encodernya tidak menerima lebih'), frame: tr('batas di FPS ini'), secure: tr('layar kunci / UAC') };
// Chip FPS yang terpilih menyebut FPS yang berjalan bila di bawah pilihan, mis. "60 · sekarang 30 (relay)". Hanya teksnya
// yang diganti, supaya fokus keyboard di chip itu tidak hilang.
function noteFps() {
  const c = $('#qcFps .qchip.on'), pick = $('#qFps').value, n = S.src;
  if (!c) return;
  const text = n && n.want && n.want < +pick ? tr('{pick} · sekarang {want}', { pick, want: n.want }) + (n.why ? ` (${n.why})` : '') : pick;
  if (c.textContent !== text) c.textContent = text;
}

function renderMenus() {
  const s = S.settings, info = S.info;
  const box = $('#mScreen');
  box.innerHTML = '';
  (info.monitors || []).forEach((m, i) => {
    const b = document.createElement('button');
    b.textContent = tr('Layar {n}', { n: i + 1 }) + ` · ${m.W}×${m.H}` + (m.Primary ? ' · ' + tr('utama') : '');
    b.classList.toggle('on', i === s.monitor);
    b.onclick = () => { setPicture({ monitor: i }); closeMenus(); };
    box.append(b);
  });
  $('#qBitrate').value = String(s.bitrate);
  if ($('#qBitrate').value !== String(s.bitrate)) {
    const o = document.createElement('option'); o.value = s.bitrate; o.textContent = (s.bitrate / 1000) + ' Mbps';
    $('#qBitrate').append(o); $('#qBitrate').value = String(s.bitrate);
  }
  $('#qMode').value = s.mode || '';
  $('#qFps').value = String(s.fps);
  $('#qRes').value = String(s.maxWidth || 0);
  $('#scrLabel').textContent = tr('Layar {n}', { n: (s.monitor < (info.monitors || []).length ? s.monitor : 0) + 1 }); // monitor pilihannya bisa sedang tidak ada
  $('#bNextScr').hidden = (info.monitors || []).length < 2;
  renderQuality();
}

function applyQuality() {
  setPicture({ bitrate: +$('#qBitrate').value, fps: +$('#qFps').value, maxWidth: +$('#qRes').value,
    ...(typeof S.settings.mode === 'string' ? { mode: $('#qMode').value } : {}) });
}
$('#qApply').onclick = applyQuality;

// No. 21 & 22: layar kunci PC itu hanya terjangkau dari jauh lewat layanan layar kunci di sana (info.lockscreen).
const lockReachable = () => !S.info || !S.info.lockscreen || S.info.lockscreen === 'ok'; // host lama: tidak tahu
const LOCK_WARN = {
  none: tr('Layanan layar kunci belum aktif di PC itu, jadi setelah terkunci PC itu tidak bisa dibuka lagi dari jauh sampai ada orang yang membukanya di depan PC-nya. Supaya bisa, buka FarGrip di PC itu dan pasang layanannya sekali (tombol Pasang pada pemberitahuan layanan di dasbornya).'),
  stale: tr('FarGrip dan layanannya di PC itu beda versi, jadi setelah terkunci PC itu tidak bisa dibuka lagi dari jauh sampai ada orang yang membukanya di depan PC-nya. Supaya bisa, mulai ulang FarGrip di sana, dan perbarui layanannya bila dasbornya masih memintanya.'),
  'other-session': tr('PC itu sedang dipakai lewat Remote Desktop, atau oleh pengguna Windows lain, jadi setelah terkunci PC itu tidak bisa dibuka lagi dari FarGrip, hanya langsung di sana.'),
};
const lockWarn = () => LOCK_WARN[S.info.lockscreen] || LOCK_WARN.none;
function lockOk() { return lockReachable() || confirm(lockWarn() + '\n\n' + tr('Tetap kunci PC itu?')); }
function sendCombo(keys) {
  sendCtrl({ t: 'combo', keys });
  if (keys.includes('Delete') && keys.some((k) => k.startsWith('Control')) && keys.some((k) => k.startsWith('Alt')) && !lockReachable()) {
    toast(tr('Ctrl+Alt+Del hanya sampai bila layanan FarGrip di PC itu aktif dan versinya sama, dan PC itu tidak sedang dipakai lewat Remote Desktop'), null, null, 6000);
  }
}
document.querySelectorAll('[data-combo]').forEach((b) => {
  if (b.dataset.web !== undefined) b.hidden = APP; // aplikasi meneruskan tombol ini sendiri
  b.onclick = () => { sendCombo(b.dataset.combo.split(',')); closeMenus(); stage.focus(); };
});
document.querySelectorAll('[data-power]').forEach((b) => {
  b.onclick = () => {
    const a = b.dataset.power;
    if (a === 'lock' ? !lockOk() : !confirm(a === 'restart' ? tr('Restart PC remote?') : tr('Matikan PC remote?'))) return;
    sendCtrl({ t: 'power', action: a }); closeMenus();
    if (a === 'shutdown' && !S.viewOnly) S.offAt = Date.now();
  };
});

$('#bFull').onclick = async () => {
  if (APP) { post({ cmd: 'fullscreen', on: !S.appFull }); stage.focus(); return; }
  if (document.fullscreenElement) { document.exitFullscreen(); return; }
  localStorage.removeItem('bd.webfull');
  webFull();
};
// Browser: Alt+Tab, semua kombinasi Win, Ctrl+T/W/N, dan Esc tidak pernah sampai ke halaman biasa. Chrome, Edge, dan
// turunannya menyerahkan semuanya hanya saat layar penuh dengan keyboard.lock (tanpa daftar = seluruh tombol).
// Brave dengan Shields menyala (bawaan) mengosongkan navigator.keyboard: harus dimatikan pengguna untuk situs ini.
const KEYLOCK = !!(navigator.keyboard && navigator.keyboard.lock);
const BRAVE_BLOCKS = !APP && !HP && !KEYLOCK && !!navigator.brave;
async function webFull() {
  // seluruh halaman, bukan hanya #session: pesan dan dialog ada di luarnya dan tidak akan terlihat
  try { await document.documentElement.requestFullscreen(); } catch { return false; }
  try { await navigator.keyboard.lock(); } catch { /* Firefox / Safari: tombol browser tetap di browser */ }
  stage.focus();
  return true;
}
// Sesi dari browser langsung layar penuh supaya seluruh tombol masuk ke PC remote. Yang keluar dari layar penuh selagi
// tersambung tidak dipaksa lagi (bd.webfull = '0') sampai menekan Layar penuh sendiri. Browser menolak bila klik
// terakhir sudah lama (mis. menunggu persetujuan): tawarkan tombolnya.
async function webKeys() {
  if (APP || HP || S.term || S.viewOnly || document.fullscreenElement) return;
  if (BRAVE_BLOCKS) { toast(tr('Brave masih menahan Alt+Tab, Win, dan Ctrl+T. Klik ikon singa di bilah alamat, matikan Shields untuk situs ini, lalu sambungkan lagi'), null, null, 15000); return; }
  if (!KEYLOCK) { toast(tr('Browser ini menahan Alt+Tab, Win, dan Ctrl+T. Kirim lewat Pusat Kontrol › Tombol pintas, atau pakai Chrome / Edge'), null, null, 8000); return; }
  const full = localStorage.getItem('bd.webfull') !== '0' && await webFull();
  if (!S.connected) { // sesinya berakhir selagi layar penuh dibuka: alasannya jangan tertimpa
    if (document.fullscreenElement) document.exitFullscreen().catch(() => {});
    return;
  }
  if (full) { toast(tr('Seluruh tombol sekarang masuk ke PC remote. Tahan Esc untuk keluar dari layar penuh'), null, null, 6000); return; }
  toast(tr('Alt+Tab, Win+Shift+S, Ctrl+T, dan lainnya baru masuk ke PC remote saat layar penuh'), tr('Layar penuh'), () => $('#bFull').click(), 10000);
}
document.addEventListener('fullscreenchange', () => {
  if (!APP && !document.fullscreenElement && S.connected) localStorage.setItem('bd.webfull', '0');
  $('#bFull').classList.toggle('on', !!document.fullscreenElement);
  $('#session').classList.toggle('full', !!document.fullscreenElement);
});
$('#bQuit').onclick = () => endSession('');
function showStats(on) { $('#stats').hidden = !on; $('#bStats').classList.toggle('on', on); }
$('#bStats').onclick = () => { showStats($('#stats').hidden); pcSet({ stats: !$('#stats').hidden }); };
// Lapor bug / saran dari jendela sesi: ringkasan kualitas sesi ikut (tanpa ID / nama PC itu)
$('#bReport').hidden = !APP && !DROID;
$('#bReport').onclick = () => {
  ccClose();
  releaseKeys();
  bdFeedback.open({ from: S.term ? 'terminal' : 'sesi', session: sessionSnap() });
};

// ---------------- statistik ----------------
// baris "jaringan" di statistik: kondisi jaringan dan batas bitrate dari PC itu
function netText() {
  const n = S.net;
  if (!n) return tr('lancar');
  const mb = (k) => +(k / 1000).toFixed(1);
  const limit = ' (' + tr('batas {max} Mbps', { max: mb(n.max) }) + (S.settings && S.settings.bitrate === 0 ? ', ' + tr('otomatis') : '') + ')';
  const lost = S.lossAvg || 0; // rata-rata paket suara yang hilang (%)
  const bad = lost >= 3 ? tr('paket hilang {n}%', { n: lost.toFixed(0) }) : tr('lancar');
  // smooth = perlakuannya; "mode Mulus" hanya bila mode itu yang dipilih, bukan Otomatis lewat internet
  if (n.smooth) return `${bad}, ${S.settings && S.settings.mode === 'smooth' ? tr('mode Mulus') : tr('perlakuan internet')} ${mb(n.kbps)} Mbps` + limit;
  if (n.up) return `${bad}, ` + tr('{now} Mbps dan naik bertahap', { now: mb(n.kbps) }) + limit;
  return (n.kbps < n.max ? tr('padat, dibatasi {now} Mbps', { now: (n.kbps / 1000).toFixed(1) }) : bad) + limit;
}

// jenis jalur di pesan "net" -> label. Jaringan pribadi pemiliknya bukan VPN seperti Proton VPN atau ExpressVPN, jadi ditulis dengan namanya;
// PC itu mengirimnya sebagai "vpn" dengan nama itu (privateNets di pathclass.go)
const PATHS = { __proto__: null, lan: 'LAN', vpn: 'VPN', p2p: 'P2P', relay: 'Relay' };
const PRIVATE_NETS = ['Tailscale', 'ZeroTier', 'NetBird', 'Nebula', 'Hamachi', 'Radmin VPN']; // i18n-ok: nama produk
const pathOf = (path, via) => (path === 'vpn' && PRIVATE_NETS.includes(via) ? via : PATHS[path] || '');
// Label jalur sesi: menurut PC itu, yang tahu kartu jaringan mana yang dipakai; host lama tidak mengirimnya, jadi ditebak
// dari alamatnya. Relay selalu terlihat dari sini. r = hasil getStats, rtt dalam ms (null = belum terukur).
function pathLabel(r, pair, rtt) {
  if (!pair) return (S.net && S.net.path) || '?';
  const lc = r.get(pair.localCandidateId), rc = r.get(pair.remoteCandidateId);
  const door = lc && lc.candidateType === 'relay' ? wayDoor(S.wayUp, lc.url, lc.address || lc.ip) : '';
  const types = [lc && (door && door !== 'hub' ? 'srflx' : lc.candidateType), rc && rc.candidateType];
  if (types.includes('relay')) return 'Relay';
  if (S.net && S.net.path) return S.net.path;
  const addr = (rc && (rc.address || rc.ip)) || '';
  if (/^(100\.(6[4-9]|[7-9]\d|1[01]\d|12[0-7])\.|fd7a:115c:a1e0:)/i.test(addr)) return PRIVATE_NETS[0];
  if (S.net && typeof S.net.lan === 'boolean') return S.net.lan ? 'LAN' : 'P2P';
  // LAN = langsung ke alamat lokal dan RTT rendah. "host" saja tidak cukup: dua PC beda rumah bisa tersambung langsung
  // lewat IPv6 atau IP publik.
  const local = /^(10\.|127\.|169\.254\.|192\.168\.|172\.(1[6-9]|2\d|3[01])\.|f[cd][0-9a-f]{2}:|fe[89ab][0-9a-f]:)|\.local$/i.test(addr);
  return types.every((t) => t === 'host' || t === 'prflx') && local && (rtt == null || rtt < 15) ? 'LAN' : 'P2P';
}
// baris "jalur" di statistik, mis. "VPN (Proton VPN), perlakuan LAN": label dan kualitasnya dinilai terpisah
function pathText(path) {
  const n = S.net;
  if (!n || !n.path || path === 'Relay') return path;
  return path + (n.via && n.via !== path ? ` (${n.via})` : '') + (n.near === (path === 'LAN') ? '' : ', ' + (n.near ? tr('perlakuan LAN') : tr('perlakuan internet')));
}

// satu baris statistik: nama (kolom 10 huruf) lalu nilainya
const statLine = (name, value) => name.padEnd(10) + value;

const notPicture = (v) => (v.retransmittedBytesReceived || 0) + (v.fecBytesReceived || 0);
// Perangkat ini yang tidak sanggup: gambarnya datang, tetapi seperlimanya atau lebih tidak pernah tampil, beberapa detik
// berturut-turut. Penggunanya diberi tahu sekali per sesi, dan PC itu dikabari supaya bitrate Otomatis turun. Jendela yang tidak
// terlihat membuang gambar dengan sengaja, dan di jaringan yang kehilangan paket gambar yang utuh pun menunggu yang belum utuh, jadi
// keduanya tidak dinilai. got, shown, drop = gambar sejak detik sebelumnya; lossy = paketnya ada yang hilang.
const SLOW_FOR = 5;
function tooSlow(got, shown, drop, lossy) {
  const bad = got >= 10 && !document.hidden && !lossy && (shown < got * 0.8 || drop >= got * 0.2);
  S.slowFor = bad ? (S.slowFor || 0) + 1 : 0;
  if (S.slowFor < SLOW_FOR) return;
  S.slowFor = 0;
  sendCtrl({ t: 'slow' }); // PC versi lama mengabaikannya
  if (S.slowSaid) return;
  S.slowSaid = true;
  toast(tr('Perangkat ini tidak sanggup menampilkan semua gambar yang datang. Pilih bitrate, FPS, atau resolusi yang lebih rendah di Pusat Kontrol › Kualitas gambar.'), null, null, 12000);
}

// Sesinya memutar lewat VPN yang membawa semua lalu lintas, di PC itu atau di sini, dan jalan langsungnya tidak terbuka. Hanya orangnya yang
// bisa membukanya, jadi ia diberi tahu, sekali per sesi, sesudah beberapa detik berturut-turut terbukti jauh. "shut" datang dari PC itu
// (vpnGate.shutBy): VPN kantor yang hanya membawa jaringan kantornya tidak disebut. Tailscale pun memutar bila PC itu memakai VPN lain:
// paketnya ikut keluar lewat server VPN itu.
const VPN_FAR = 100, VPN_FOR = 5; // ms, detik
function vpnNote(path, rtt) {
  const there = S.net && S.net.shut && (path === PATHS.vpn || (PRIVATE_NETS.includes(path) && S.net.shut !== path)) ? S.net.shut : '', here = !there && path !== 'LAN' && S.wayShut;
  S.vpnFar = (there || here) && rtt != null && rtt >= VPN_FAR ? (S.vpnFar || 0) + 1 : 0;
  if (S.vpnFar < VPN_FOR || S.vpnSaid) return;
  S.vpnSaid = true;
  toast(here ? tr('Sesi ini memutar lewat {vpn} di perangkat ini, jadi lambat. Kalau VPN itu yang menutup jalan langsung, kecualikan FarGrip darinya (split tunneling).', { vpn: here })
    : tr('Sesi ini memutar lewat {vpn} di PC itu, jadi lambat. Kalau VPN itu yang menutup jalan langsung, kecualikan FarGrip darinya (split tunneling).', { vpn: there }), null, null, 15000);
}

async function updateStats() {
  if (!S.pc) return;
  const r = await S.pc.getStats();
  let v = null, pair = null, a = null;
  r.forEach((s) => {
    if (s.type === 'inbound-rtp' && s.kind === 'video') v = s;
    if (s.type === 'inbound-rtp' && s.kind === 'audio') a = s;
    if (s.type === 'candidate-pair' && s.nominated && s.state === 'succeeded') pair = s;
  });
  if (!v) return;
  const now = performance.now();
  const L = S.last || { t: now, bytes: v.bytesReceived, dec: v.totalDecodeTime || 0, fd: v.framesDecoded || 0,
    fr: v.framesReceived || 0, fx: v.framesDropped || 0, again: notPicture(v), pl: v.packetsLost || 0, nk: v.nackCount || 0, pr: v.packetsReceived || 0, jbd: v.jitterBufferDelay || 0, jbe: v.jitterBufferEmittedCount || 0 };
  if (v.bytesReceived > L.bytes) S.aliveAt = Date.now(); // lostAt
  const dt = (now - L.t) / 1000 || 1;
  // isian ujian jalur, kiriman ulang, dan paket cadangan dihitung Chrome sebagai yang diterima, tetapi itu bukan gambar
  const again = notPicture(v);
  const mbps = Math.max(0, (v.bytesReceived - L.bytes - (again - (L.again || 0))) * 8 / dt / 1e6);
  const dFrames = (v.framesDecoded || 0) - L.fd;
  const decMs = dFrames > 0 ? ((v.totalDecodeTime - L.dec) / dFrames * 1000) : 0;
  const gone = Math.max(0, (v.packetsLost || 0) - L.pl) + (v.nackCount || 0) - L.nk; // hilang, atau diminta ulang
  tooSlow((v.framesReceived || 0) - L.fr, dFrames, (v.framesDropped || 0) - L.fx, gone * 100 > (v.packetsReceived || 0) - L.pr || !!S.src && S.src.loss >= 10);
  const dE = (v.jitterBufferEmittedCount || 0) - L.jbe;
  const jbMs = dE > 0 ? ((v.jitterBufferDelay - L.jbd) / dE * 1000) : 0;
  S.last = { t: now, bytes: v.bytesReceived, dec: v.totalDecodeTime || 0, fd: v.framesDecoded || 0,
    fr: v.framesReceived || 0, fx: v.framesDropped || 0, again: notPicture(v), pl: v.packetsLost || 0, nk: v.nackCount || 0, pr: v.packetsReceived || 0, jbd: v.jitterBufferDelay || 0, jbe: v.jitterBufferEmittedCount || 0 };
  // audio: buffer dan bagian yang putus (sampel yang ditambal penerima karena paket telat/hilang)
  let audioLine = '';
  if (a) {
    const A = S.lastA || { jbd: a.jitterBufferDelay || 0, jbe: a.jitterBufferEmittedCount || 0, cs: a.concealedSamples || 0, ts: a.totalSamplesReceived || 0,
      pl: a.packetsLost || 0, pr: a.packetsReceived || 0 };
    const dA = (a.jitterBufferEmittedCount || 0) - A.jbe, dT = (a.totalSamplesReceived || 0) - A.ts;
    const aBuf = dA > 0 ? ((a.jitterBufferDelay - A.jbd) / dA * 1000) : 0;
    const cut = dT > 0 ? Math.max(0, ((a.concealedSamples || 0) - A.cs) / dT * 100) : 0;
    // paket audio yang hilang di jalan; dengan RED kebanyakan tertambal salinan di paket berikutnya, jadi "putus"
    // jauh lebih kecil dari "hilang"
    const dL = (a.packetsLost || 0) - A.pl, dR = (a.packetsReceived || 0) - A.pr;
    if (dL + dR > 0) S.lossAvg = (S.lossAvg || 0) * 0.8 + Math.max(0, dL / (dL + dR) * 100) * 0.2;
    const codec = a.codecId && r.get(a.codecId);
    S.lastA = { jbd: a.jitterBufferDelay || 0, jbe: a.jitterBufferEmittedCount || 0, cs: a.concealedSamples || 0, ts: a.totalSamplesReceived || 0,
      pl: a.packetsLost || 0, pr: a.packetsReceived || 0 };
    const vars = { buf: aBuf.toFixed(0), cut: cut.toFixed(1), loss: (dL + dR > 0 ? Math.max(0, dL / (dL + dR) * 100) : 0).toFixed(1) };
    audioLine = statLine(tr('audio'), a.packetsReceived !== undefined ? tr('buffer {buf} ms  putus {cut}%  hilang {loss}%', vars) : tr('buffer {buf} ms  putus {cut}%', vars)) +
      (codec && /red/i.test(codec.mimeType || '') ? '  RED' : '');
  }

  const lag = Kilat.second(dFrames);
  const rtt = pair && pair.currentRoundTripTime != null ? Math.round(pair.currentRoundTripTime * 1000) : null;
  const path = pathLabel(r, pair, rtt);
  vpnNote(path, rtt);
  if (S.q) {
    const q = S.q;
    if (q.fps.length >= 7200) { q.rtt.shift(); q.fps.shift(); q.kbps.shift(); }
    if (q.lag.length >= 7200) q.lag.shift(); // 2 jam terakhir
    if (rtt != null) q.rtt.push(rtt);
    q.fps.push(v.framesPerSecond || 0);
    q.kbps.push(Math.max(0, mbps * 1000));
    if (lag) q.lag.push(lag.avg);
    q.via = path === 'Relay' ? 'relay' : path;
    q.res = (v.frameWidth || '?') + '×' + (v.frameHeight || '?');
  }
  const badge = $('#badge');
  badge.textContent = rtt == null ? path.replace('?', '…') : `${path} · ${rtt} ms`; // jedanya menyusul begitu terukur
  badge.className = 'badge ' + (rtt == null ? '' : rtt < 40 ? 'good' : rtt < 100 ? 'mid' : 'bad');
  if (!$('#stats').hidden) {
    $('#stats').textContent = [
      `${v.frameWidth || '?'}×${v.frameHeight || '?'}  ${Math.round(v.framesPerSecond || 0)} fps`,
      statLine(tr('bitrate'), `${mbps.toFixed(1)} Mbps`),
      statLine(tr('jalur'), `${pathText(path)}  rtt ${rtt == null ? '?' : rtt} ms`),
      lag ? statLine(tr('jeda'), tr('{n} ms  (di PC itu {there}, sampai tampil {rest})  terlama {worst}', { n: lag.avg.toFixed(0), there: lag.there.toFixed(0), rest: Math.max(0, lag.avg - lag.there).toFixed(0), worst: lag.worst.toFixed(0) })) : '',
      statLine(tr('decode'), `${decMs.toFixed(1)} ms  (${v.decoderImplementation || '?'})`),
      statLine(tr('buffer'), `${jbMs.toFixed(0)} ms`),
      statLine(tr('hilang'), tr('{n} paket  drop {drop} frame', { n: v.packetsLost || 0, drop: v.framesDropped || 0 })),
      statLine(tr('encoder'), `${S.info ? trHost(S.info.encoder) : '?'}`),
      statLine(tr('jaringan'), netText()),
      S.src && S.src.encWhy ? tr('Encoder di PC itu memakai {n} Mbps ({why})', { n: S.src.enc / 1000, why: S.src.encWhy }) : '',
      S.src ? tr('PC remote mengirim {fps} dari {want} fps{why}, gambar hilang {loss}%', { fps: S.src.fps, want: S.src.want, why: S.src.why ? ` (${S.src.why})` : '', loss: (S.src.loss / 10).toFixed(1) })
        + (S.src.dup ? ', ' + tr('paket ganda') : '') : '',
      audioLine,
    ].filter(Boolean).join('\n');
  }
}

// ---------------- kirim file ----------------
const CHUNK = 16 * 1024;

// antrean kiriman: satu file pada satu waktu (host hanya menerima satu file per kanal)
const fileQ = { busy: false, queue: [], cancel: null };

// to (opsional): { to: 'drop', x, y } = ke folder File Explorer / Desktop PC itu di titik lepas (x, y 0..1 di gambar);
// { to: 'clip', id } = untuk ditempel (pasteFiles). Tanpa to: folder file kiriman PC itu.
function sendFiles(files, to) {
  if (!files.length) return;
  if (S.viewOnly) { toast(tr('Tidak bisa kirim file saat mode lihat saja')); return; }
  const batch = to ? { ...to, id: to.id || newBatch(), n: files.length, saved: [] } : null;
  fileQ.queue.push(...files.map((f) => ({ f, batch })));
  if (fileQ.busy) { toast(tr('{n} file masuk antrean', { n: files.length })); return; }
  runFileQueue();
}

async function runFileQueue() {
  fileQ.busy = true;
  while (fileQ.queue.length && S.connected) {
    const { f, batch, cb } = fileQ.queue.shift();
    try {
      const saved = await sendFile(f, batch);
      if (cb) cb(null, saved);
      if (batch && batch.saved.push(saved) === batch.n) finishBatch(batch);
    } catch (err) {
      const dropped = [{ batch, cb }, ...fileQ.queue], left = fileQ.queue.length;
      fileQ.queue = []; // host menolak / putus / dibatalkan: sisa antrean dibatalkan juga
      // tempel yang filenya ikut batal: Ctrl+V tidak ditekan
      if (S.pasteWait && dropped.some((q) => q.batch && q.batch.id === S.pasteWait.id)) { clearTimeout(S.pasteWait.timer); S.pasteWait = null; }
      dropped.forEach((q, k) => { if (q.cb) q.cb(k ? new Error(tr('dibatalkan')) : err); });
      if (cb) continue; // jendela Transfer file menampilkan ringkasannya sendiri
      toast(left ? tr('Gagal kirim {name}: {err} ({n} file lain dibatalkan)', { name: f.name, err: err.message, n: left }) : tr('Gagal kirim {name}: {err}', { name: f.name, err: err.message }), null, null, 9000);
    }
  }
  fileQ.busy = false;
}

// semua file satu kiriman sudah sampai
function finishBatch(b) {
  if (b.to === 'dir') return; // jendela Transfer file
  if (b.to === 'drop') {
    const p = b.saved[0].path || '', dir = p.replace(/[\\/][^\\/]*$/, '');
    toast(b.n === 1 ? tr('Tersimpan di remote: {path}', { path: p }) : tr('{n} file tersimpan di remote: {dir}', { n: b.n, dir }), null, null, 6000);
    return;
  }
  const dc = S.ch.file;
  if (!dc || dc.readyState !== 'open' || !S.pasteWait || S.pasteWait.id !== b.id) return;
  dc.send(JSON.stringify({ t: 'clipfiles', batch: b.id }));
  S.pasteWait.timer = setTimeout(() => pasteAck(b.id, tr('PC remote tidak menjawab, coba tempel lagi')), 15000);
}

function sendFile(f, batch) {
  return new Promise((resolve, reject) => {
    const dc = S.ch.file;
    if (!dc || dc.readyState !== 'open') return reject(new Error(tr('kanal file belum siap')));
    let done = false;
    const onClose = () => finish(new Error(tr('koneksi putus')));
    const finish = (err) => {
      if (done) return;
      done = true;
      S.fileWait = null; fileQ.cancel = null;
      dc.removeEventListener('close', onClose);
      if (err) reject(err); else resolve(saved);
    };
    dc.addEventListener('close', onClose);
    let saved = null;
    S.fileWait = { resolve: (m) => { saved = m; finish(); }, reject: (e) => finish(e), quiet: !!batch };
    fileQ.cancel = () => { try { dc.send(JSON.stringify({ t: 'abort' })); } catch { /* */ } finish(new Error(tr('dibatalkan'))); };
    dc.bufferedAmountLowThreshold = 1 << 20;
    dc.send(JSON.stringify(Object.assign({ t: 'begin', name: f.name, size: f.size },
      batch && { to: batch.to, batch: batch.id }, batch && batch.to === 'drop' && { x: +batch.x.toFixed(5), y: +batch.y.toFixed(5) },
      batch && batch.to === 'dir' && { dir: batch.dir, rel: batch.rel || f.name })));
    const drained = () => new Promise((r) => {
      const t = setInterval(() => { if (done || dc.readyState !== 'open' || dc.bufferedAmount <= 1 << 20) { clearInterval(t); r(); } }, 100);
      dc.addEventListener('bufferedamountlow', () => { clearInterval(t); r(); }, { once: true });
    });
    (async () => {
      let off = 0, lastPct = -1;
      try {
        while (off < f.size) {
          if (done) return; // ditolak host, dibatalkan, atau putus
          if (!S.connected || dc.readyState !== 'open') return finish(new Error(tr('koneksi putus')));
          if (dc.bufferedAmount > 8 << 20) { await drained(); continue; }
          const buf = await f.slice(off, off + CHUNK * 64).arrayBuffer();
          if (done) return;
          if (!buf.byteLength) throw new Error(tr('file berubah saat dikirim'));
          for (let i = 0; i < buf.byteLength; i += CHUNK) dc.send(buf.slice(i, i + CHUNK));
          off += buf.byteLength;
          const pct = Math.floor(off / f.size * 100);
          if (pct !== lastPct) {
            lastPct = pct;
            if (FM.busy && FM.cur) fmProg(off); // jendela Transfer file
            else toastBusy(tr('Mengirim {name}… {pct}%', { name: f.name, pct }), tr('Batal'), () => { if (fileQ.cancel) fileQ.cancel(); });
          }
        }
        if (!done) dc.send(JSON.stringify({ t: 'end' }));
      } catch (e) {
        // file yang tidak bisa dibaca (mis. folder, atau sudah dihapus / dipindah)
        const err = e && (e.name === 'NotFoundError' || e.name === 'NotReadableError') ? new Error(tr('file tidak bisa dibaca (folder belum bisa dikirim)')) : e;
        if (!done) { try { dc.send(JSON.stringify({ t: 'abort' })); } catch { /* */ } finish(err); }
      }
    })();
  });
}

function onFileMsg(m) {
  if (m.id) { // jendela Transfer file
    if (FM.reqs.has(m.id)) fmReqMsg(m);
    else if (FM.dl && m.id === FM.dl.id) fmDlMsg(m);
    else if (FM.drain === m.id && /^dl-(stop|end|error)$/.test(m.t)) FM.drain = null; // PC itu sudah berhenti mengirim
    return;
  }
  if (m.t === 'dl-begin' || m.t === 'dl-end' || m.t === 'dl-error' || m.t === 'dl-none') return onDownloadMsg(m);
  const w = S.fileWait;
  if (m.t === 'saved') { if (!w || !w.quiet) toast(tr('Tersimpan di remote: {path}', { path: m.path })); if (w) w.resolve(m); }
  else if (m.t === 'error') { if (w) w.reject(new Error(trHost(m.text))); else toast(tr('Gagal: {err}', { err: trHost(m.text) })); }
  else if (m.t === 'clipfiles-ok') pasteAck(m.batch);
  else if (m.t === 'clipfiles-err') pasteAck(m.batch, tr('File tidak bisa ditempel di PC remote: {err}', { err: trHost(m.text) || tr('gagal') }));
}

$('#bFile').onclick = () => fmOpen();
if (!APP) {
  $('#fmSend .fm-lab').textContent = tr('Kirim file…'); $('#fmSend').title = tr('Pilih file di komputer ini untuk dikirim ke folder yang terbuka');
  $('#fmGet .fm-lab').textContent = tr('Unduh'); $('#fmGet').title = tr('Unduh file yang dipilih ke komputer ini');
  $('#fm .fm-hint').textContent = tr('Klik dua kali file untuk mengunduhnya, atau seret file dari komputer ini ke sini untuk mengirim. Esc menutup.');
}
if (HP) {
  $('#bFetch').hidden = true; // dialognya muncul di layar PC remote: hanya masuk akal dari PC
  $('#fmSend .fm-lab').textContent = tr('Kirim dari HP'); $('#fmSend').title = tr('Pilih file di HP ini untuk dikirim ke folder yang terbuka');
  $('#fmGet .fm-lab').textContent = tr('Ambil ke HP'); $('#fmGet').title = tr('Unduh file yang dipilih ke HP ini');
}

// ---------------- ambil file dari PC remote ----------------
const DL = { on: false, name: '', size: 0, got: 0, parts: [], pct: -1 };

function requestDownload() {
  closeMenus();
  if (S.viewOnly) { toast(tr('Tidak bisa saat mode lihat saja')); return; }
  if (DL.on) { toast(tr('Masih mengunduh {name}', { name: DL.name })); return; }
  const dc = S.ch.file;
  if (!dc || dc.readyState !== 'open') { toast(tr('Kanal file belum siap')); return; }
  dc.send(JSON.stringify({ t: 'pick' }));
  toast(tr('Pilih file di layar PC remote (dialog "Buka" sudah terbuka di sana)'), null, null, 8000);
}

function cancelDownload() {
  const dc = S.ch.file;
  if (dc && dc.readyState === 'open') dc.send(JSON.stringify({ t: 'dl-abort' }));
  DL.on = false; DL.parts = [];
  toast(tr('Unduhan dibatalkan'));
}

function onDownloadMsg(m) {
  if (m.t === 'dl-none') { toast(tr('Tidak ada file yang dipilih')); return; }
  if (m.t === 'dl-error') { DL.on = false; DL.parts = []; toast(tr('Gagal mengambil file: {err}', { err: trHost(m.text) }), null, null, 6000); return; }
  if (m.t === 'dl-begin') {
    Object.assign(DL, { on: true, name: m.name || 'file', size: m.size || 0, got: 0, parts: [], pct: -1 });
    toast(m.push ? tr('PC remote mengirim {name}… {pct}%', { name: DL.name, pct: 0 }) : tr('Mengunduh {name}… {pct}%', { name: DL.name, pct: 0 }), tr('Batal'), cancelDownload, 60000);
    if (!DL.size) onDownloadMsg({ t: 'dl-end' });
    return;
  }
  if (m.t === 'dl-end' && DL.on) {
    DL.on = false;
    const blob = new Blob(DL.parts);
    DL.parts = [];
    const a = document.createElement('a');
    a.href = URL.createObjectURL(blob);
    a.download = DL.name;
    document.body.append(a); a.click(); a.remove();
    setTimeout(() => URL.revokeObjectURL(a.href), 60000);
    toast(tr('{name} terunduh ({mb} MB)', { name: DL.name, mb: (DL.got / 1048576).toFixed(1) }));
  }
}

function onDownloadChunk(buf) {
  if (FM.dl) { fmDlChunk(buf); return; }
  if (FM.drain) return; // sisa unduhan Transfer file yang dibatalkan
  if (!DL.on) return;
  DL.parts.push(buf);
  DL.got += buf.byteLength;
  const pct = DL.size ? Math.floor(DL.got / DL.size * 100) : 0;
  if (pct !== DL.pct) { DL.pct = pct; toast(tr('Mengunduh {name}… {pct}%', { name: DL.name, pct }), tr('Batal'), cancelDownload, 60000); }
}

$('#bFetch').onclick = requestDownload;
$('#fileInput').onchange = (e) => { const files = [...e.target.files]; e.target.value = ''; if (FM.open) fmUploadFiles(files); else sendFiles(files); };
let dragDepth = 0;
window.addEventListener('dragenter', (e) => { if (!S.connected) return; e.preventDefault(); dragDepth++; document.body.classList.add('dropzone'); });
window.addEventListener('dragleave', () => { if (--dragDepth <= 0) { dragDepth = 0; document.body.classList.remove('dropzone'); } });
window.addEventListener('dragover', (e) => { if (S.connected) e.preventDefault(); });
window.addEventListener('drop', (e) => {
  if (!S.connected) return;
  if (FM.open) { e.preventDefault(); dragDepth = 0; document.body.classList.remove('dropzone'); return; } // ditangani panelnya
  e.preventDefault(); dragDepth = 0; document.body.classList.remove('dropzone');
  const files = pickFiles(e.dataTransfer);
  if (!files.length) return;
  // dilepas di atas gambar PC remote: ke folder File Explorer / Desktop yang ada di titik itu
  const p = videoXY(e), onScreen = p && p[0] >= 0 && p[0] <= 1 && p[1] >= 0 && p[1] <= 1;
  sendFiles(files, onScreen && hostHas('dropto') ? { to: 'drop', x: p[0], y: p[1] } : null);
});

// ---------------- jendela Transfer file ----------------
// Kiri: folder PC ini lewat API file lokal aplikasi (fslocal.go; token hanya untuk jendela aplikasi ini). Kanan: folder
// PC remote lewat kanal file (ls / walk / get / mkdir, begin to:'dir'). Kirim → / ← Ambil, klik dua kali file, atau
// seret antarpanel; folder dikirim utuh. Di browser (tanpa API lokal) panel kiri hanya untuk memilih file, dan file
// yang diambil tersimpan sebagai unduhan browser. Nama dari PC lain selalu lewat textContent (tidak pernah HTML).
const FM = {
  open: false, busy: false, stop: false, local: false, seq: 0, reqs: new Map(), dl: null, drain: null, cur: null,
  // want = folder yang terakhir diminta (path = yang tampil), nr = nomor permintaan itu
  L: { side: 'L', path: '', parent: '', items: [], rows: [], roots: [], sel: new Set(), anchor: -1, focus: -1, msg: '', off: false, want: '', nr: 0 },
  R: { side: 'R', path: '', parent: '', items: [], rows: [], roots: [], sel: new Set(), anchor: -1, focus: -1, msg: '', off: false, want: '', nr: 0 },
};
const fmEl = (p) => $(p.side === 'L' ? '#fmL' : '#fmR');
const fmOther = (p) => (p === FM.L ? FM.R : FM.L);
// path Windows: folder + nama / path relatif ("Liburan/hari 1/a.jpg")
const fmJoin = (dir, rel) => dir.replace(/[\\/]+$/, '') + '\\' + rel.replace(/\//g, '\\');

function fmtSize(n) {
  if (n < 1024) return n + ' B';
  const u = ['KB', 'MB', 'GB', 'TB'];
  let i = -1;
  do { n /= 1024; i++; } while (n >= 1024 && i < u.length - 1);
  return n.toLocaleString(bdLang.locale, { maximumFractionDigits: n < 10 ? 1 : 0 }) + ' ' + u[i];
}
const fmtDate = (ms) => new Date(ms).toLocaleString(bdLang.locale, { day: '2-digit', month: 'short', year: 'numeric', hour: '2-digit', minute: '2-digit' });
function svgIcon(id) {
  const ns = 'http://www.w3.org/2000/svg', s = document.createElementNS(ns, 'svg'), u = document.createElementNS(ns, 'use');
  u.setAttribute('href', '#' + id); s.setAttribute('aria-hidden', 'true'); s.append(u);
  return s;
}
function txt(tag, cls, t) { const e = document.createElement(tag); e.className = cls; e.textContent = t; return e; }

// API file lokal (hanya di aplikasi)
const fsHdr = () => localHdr();
async function fsJSON(r) {
  if (!r.ok) throw new Error(tr('PC ini menolak ({kode})', { kode: r.status }));
  const j = await r.json();
  if (j && j.err) throw new Error(trHost(j.err));
  return j;
}
const fsGet = (q) => fetch('/api/local/fs/' + q, { headers: fsHdr() }).then(fsJSON);
const fsPost = (path, body) => fetch('/api/local/fs/' + path, { method: 'POST', headers: { ...fsHdr(), 'Content-Type': 'application/json' }, body: JSON.stringify(body) }).then(fsJSON);
const fsChunk = (id, blob) => fetch('/api/local/fs/chunk?id=' + encodeURIComponent(id), { method: 'POST', headers: fsHdr(), body: blob }).then(fsJSON);
async function fsRead(path, off, len) {
  const r = await fetch(`/api/local/fs/read?path=${encodeURIComponent(path)}&off=${off}&len=${len}`, { headers: fsHdr() });
  if (!r.ok) throw new Error(trHost((await r.text()).trim()) || tr('file tidak bisa dibaca'));
  return r.arrayBuffer();
}
// file PC ini untuk sendFile: dibaca sepotong-sepotong lewat API lokal
const localFile = (path, name, size) => ({ name, size, slice: (a, b) => ({ arrayBuffer: () => fsRead(path, a, Math.max(1, Math.min(b, size) - a)) }) });

async function fmLocalOK() {
  if (!APP || !BDT) return false;
  try { return !!(await fsGet('ls?path=')).roots; } catch { return false; }
}

// permintaan ke PC remote lewat kanal file; jawaban berhalaman (ls / walk) digabung
function fmReq(msg, ms = 20000) {
  const dc = S.ch.file;
  if (!dc || dc.readyState !== 'open') return Promise.reject(new Error(tr('koneksi putus')));
  const id = 'f' + (++FM.seq).toString(36);
  return new Promise((resolve, reject) => {
    const t = setTimeout(() => { FM.reqs.delete(id); reject(new Error(tr('PC remote tidak menjawab'))); }, ms);
    FM.reqs.set(id, { pages: [], resolve: (v) => { clearTimeout(t); resolve(v); }, reject: (e) => { clearTimeout(t); reject(e); } });
    dc.send(JSON.stringify({ ...msg, id }));
  });
}
function fmReqMsg(m) {
  const r = FM.reqs.get(m.id);
  if (m.err) { FM.reqs.delete(m.id); r.reject(new Error(trHost(m.err))); return; }
  if (m.t === 'mkdir') { FM.reqs.delete(m.id); r.resolve(m); return; }
  r.pages.push(m);
  if (!m.last) return;
  FM.reqs.delete(m.id);
  const out = Object.assign({}, m);
  if (m.t === 'ls') out.entries = r.pages.flatMap((x) => x.entries || []);
  else out.files = r.pages.flatMap((x) => x.files || []);
  r.resolve(out);
}

// Kotak path menulis folder yang tampil, yaitu tujuan kiriman: sesudah path yang diketik (typed) tidak bisa dibuka, dan begitu
// kotaknya ditinggalkan. Yang sedang diketik sementara itu dibiarkan.
function fmPathBack(p, typed) {
  const box = fmEl(p).querySelector('.fm-path');
  if (typed === undefined || box.value.trim() === typed) box.value = p.path;
}

// Folder yang lambat dibaca bisa baru datang sesudah folder berikutnya: hanya jawaban, atau galat, permintaan terakhir yang dipakai.
async function fmGo(p, path) {
  const nr = ++p.nr;
  p.want = path; p.loading = true; fmRender(p);
  try {
    const r = p.side === 'L' ? await fsGet('ls?path=' + encodeURIComponent(path)) : await fmReq({ t: 'ls', path });
    if (nr !== p.nr) return;
    p.path = r.path || ''; p.parent = r.parent || ''; p.items = r.entries || []; p.more = !!r.more; p.msg = '';
    if (r.roots) p.roots = r.roots;
    p.sel = new Set(); p.anchor = p.focus = -1;
    try { localStorage.setItem(p.side === 'L' ? 'bd.fm.L' : 'bd.fm.R.' + S.id, p.path); } catch { /* */ }
  } catch (e) {
    if (nr !== p.nr) return;
    fmPathBack(p, path);
    if (!path) p.msg = e.message; // daftar drive pun ditolak (mis. PC itu hanya mengizinkan melihat)
    else toast(p.side === 'L' ? tr('PC ini: {err}', { err: e.message }) : tr('PC remote: {err}', { err: e.message }), null, null, 5000);
    p.loading = false;
    if (path && !p.path && !p.roots.length) return fmGo(p, ''); // folder terakhir sudah tidak ada: mulai dari drive
  }
  p.loading = false; p.want = p.path;
  fmRender(p);
}

// folder pengguna Windows dikirim dengan nama foldernya sendiri: nama orang, bukan kata yang diterjemahkan
const ownName = (r) => String(r.path).split(/[\\/]/).filter(Boolean).pop() === r.name;
const fmPicked = (p) => [...p.sel].sort((a, b) => a - b).map((i) => p.rows[i]).filter((x) => x && !x.place);
// Panel tujuan yang masih menampilkan daftar drive dan folder umum: tujuannya yang disorot di daftar itu, atau Unduhan.
const fmAim = (p) => (p.path ? null : p.sel.size === 1 ? p.rows[[...p.sel][0]] : p.rows.find((r) => r.place.kind === 'place' && r.place.name === 'Unduhan'));
const fmDest = (p) => { const a = fmAim(p); return p.path || (a ? a.place.path : ''); };
// folder tujuan, sekalian dibuka di panelnya supaya hasilnya langsung terlihat di sana
function fmInto(p) { const to = fmDest(p); if (!p.path) fmGo(p, to); return to; }
function fmRender(p) {
  const el = fmEl(p), list = el.querySelector('.fm-list'), path = el.querySelector('.fm-path');
  if (document.activeElement !== path) path.value = p.path;
  path.placeholder = p.side === 'L' ? tr('PC ini') : tr('PC remote');
  el.querySelector('.fm-up').disabled = !p.path;
  el.querySelector('.fm-new').disabled = !p.path || p.loading;
  p.rows = p.path ? p.items : p.roots.map((r) => ({ name: r.kind === 'place' && !ownName(r) ? trHost(r.name) : r.name, dir: true, place: r }));
  list.textContent = '';
  if (p.msg || (p.loading && !p.rows.length) || !p.rows.length) {
    const d = txt('div', 'fm-empty', p.msg || (p.loading ? tr('Memuat…') : p.path ? tr('Folder kosong') : tr('Tidak ada drive')));
    if (p.side === 'L' && !FM.local) {
      const b = txt('button', '', tr('Pilih file…'));
      b.type = 'button'; b.onclick = () => $('#fileInput').click();
      d.append(document.createElement('br'), b);
    }
    list.append(d);
  }
  if (!p.msg) {
    const frag = document.createDocumentFragment();
    p.rows.forEach((it, i) => {
      const r = document.createElement('div');
      r.className = 'fm-row' + (it.dir ? ' dir' : '') + (p.sel.has(i) ? ' sel' : '');
      r.setAttribute('role', 'option'); r.setAttribute('aria-selected', p.sel.has(i) ? 'true' : 'false');
      r.dataset.i = i; r.draggable = !!p.path;
      r.append(svgIcon(it.place ? (it.place.kind === 'drive' ? 's-drive' : 's-folder') : it.dir ? 's-folder' : 's-doc'),
        txt('span', 'fm-n', it.name), txt('span', 'fm-s', it.dir ? '' : fmtSize(it.size || 0)),
        txt('span', 'fm-t', it.place ? it.place.path : it.mtime ? fmtDate(it.mtime) : ''));
      frag.append(r);
    });
    list.append(frag);
  }
  fmInfo(p);
}
function fmSelRender(p) {
  fmEl(p).querySelectorAll('.fm-row').forEach((r) => {
    const on = p.sel.has(+r.dataset.i);
    r.classList.toggle('sel', on); r.setAttribute('aria-selected', on ? 'true' : 'false');
  });
  fmInfo(p);
}
function fmInfo(p) {
  const sel = fmPicked(p), aim = fmAim(p);
  const bytes = sel.reduce((n, x) => n + (x.dir ? 0 : x.size || 0), 0);
  fmEl(p).querySelector('.fm-info').textContent = p.msg ? ''
    : aim ? (p.side === 'L' ? tr('Yang diambil masuk ke {name}', { name: aim.name }) : tr('Yang dikirim masuk ke {name}', { name: aim.name }))
    : !p.path ? tr('Pilih drive atau folder')
    : tr('{n} item', { n: p.rows.length + (p.more ? '+' : '') }) + (sel.length ? ' · ' + tr('{n} dipilih', { n: sel.length }) + (bytes ? ` (${fmtSize(bytes)})` : '') : '');
  // Tombol yang belum bisa dipakai redup, tapi tetap bisa ditekan dan menyebut alasannya. disabled = di sini memang tidak ada
  // sisinya, dan panelnya sendiri sudah menjelaskan.
  for (const [id, src, off] of [['#fmSend', FM.L, APP && !FM.local], ['#fmGet', FM.R, FM.R.off]]) {
    $(id).disabled = off;
    $(id).setAttribute('aria-disabled', off || fmWhy(src) ? 'true' : 'false');
  }
}
// Kenapa yang dipilih di panel src belum bisa dipindahkan ke seberang; '' = bisa. Satu aturan untuk tombol, klik dua kali, dan seret.
function fmWhy(src) {
  // browser tidak punya sisi PC ini (file dipilih lewat dialog, yang diambil menjadi unduhan), PC versi lama tidak punya sisi sana
  const up = src === FM.L, L = FM.local ? FM.L : null, R = FM.R.off ? null : FM.R, from = up ? L : R, to = up ? R : L;
  if (FM.busy) return tr('Masih ada transfer yang berjalan');
  if (to && to.loading) return tr('Folder tujuan masih dimuat. Coba lagi sebentar lagi.'); // belum pasti folder yang mana
  if (from && from.msg) return from.msg; // daftar drive-nya pun ditolak
  if (to && to.msg) return to.msg;
  if (from && !fmPicked(from).length) {
    if (!from.path) return up ? tr('Buka dulu foldernya di PC ini, lalu pilih yang mau dikirim') : tr('Buka dulu foldernya di PC remote, lalu pilih yang mau diambil');
    return up ? tr('Pilih dulu yang mau dikirim di PC ini') : tr('Pilih dulu yang mau diambil di PC remote');
  }
  if (to && !fmDest(to)) return up ? tr('Buka dulu folder tujuan di PC remote') : tr('Buka dulu folder tujuan di PC ini');
  return '';
}

function fmPick(p, i, e) {
  if (e.shiftKey && p.anchor >= 0) {
    if (!e.ctrlKey && !e.metaKey) p.sel = new Set();
    for (let k = Math.min(p.anchor, i); k <= Math.max(p.anchor, i); k++) p.sel.add(k);
  } else if (e.ctrlKey || e.metaKey) {
    if (p.sel.has(i)) p.sel.delete(i); else p.sel.add(i);
    p.anchor = i;
  } else { p.sel = new Set([i]); p.anchor = i; }
  p.focus = i;
  fmSelRender(p);
}
function fmActivate(p, i) {
  const it = p.rows[i];
  if (!it) return;
  if (it.place) { fmGo(p, it.place.path); return; }
  if (it.dir) { fmGo(p, fmJoin(p.path, it.name)); return; }
  p.sel = new Set([i]); p.anchor = p.focus = i; fmSelRender(p);
  fmTransfer(p); // klik dua kali file: pindahkan ke panel seberang
}
function fmListKey(p, e) {
  const n = p.rows.length;
  if (e.key === 'Enter') { e.preventDefault(); if (p.focus >= 0) fmActivate(p, p.focus); } else if (e.key === 'Backspace') {
    e.preventDefault(); if (p.path) fmGo(p, p.parent);
  } else if ((e.key === 'a' || e.key === 'A') && (e.ctrlKey || e.metaKey)) {
    e.preventDefault(); if (p.path) { p.sel = new Set(p.rows.map((_, i) => i)); fmSelRender(p); }
  } else if ((e.key === 'ArrowDown' || e.key === 'ArrowUp') && n) {
    e.preventDefault();
    const i = Math.max(0, Math.min(n - 1, p.focus + (e.key === 'ArrowDown' ? 1 : -1)));
    if (e.shiftKey && p.anchor >= 0) fmPick(p, i, { shiftKey: true }); else fmPick(p, i, {});
    const r = fmEl(p).querySelector(`.fm-row[data-i="${i}"]`);
    if (r) r.scrollIntoView({ block: 'nearest' });
  }
}

async function fmMkdir(p) {
  const dir = p.path;
  if (!dir) return;
  const name = (window.prompt(tr('Nama folder baru'), tr('Folder baru')) || '').trim();
  if (!name) return;
  try {
    if (p.side === 'L') await fsPost('mkdir', { dir, rel: name }); else await fmReq({ t: 'mkdir', dir, rel: name });
    if (p.want === dir) await fmGo(p, dir); // sudah pindah ke folder lain: jangan ditarik kembali ke sini
  } catch (e) { toast(tr('Folder baru gagal: {err}', { err: e.message }), null, null, 5000); }
}

// pindahkan yang dipilih di panel src ke folder panel seberang (folder dikirim utuh)
async function fmTransfer(src) {
  const dst = fmOther(src), up = src === FM.L;
  if ((up && !FM.local) || (!up && FM.R.off)) return;
  const why = fmWhy(src);
  if (why) { toast(why); return; }
  const from = src.path, picked = fmPicked(src); // selama disiapkan, kedua panel bisa berpindah folder
  if (up && dst.off) { // PC versi lama (atau host SYSTEM): ke folder file kiriman (Downloads\BebasDesk di versi lama), tanpa folder
    const files = picked.filter((x) => !x.dir);
    if (files.length < picked.length) toast(sysHost() ? sysNote(tr('FarGrip di PC itu belum dibuka oleh pengguna Windows-nya, jadi folder belum bisa dikirim.')) : tr('PC itu versi lama: folder belum bisa dikirim, hanya file'), null, null, 9000);
    sendFiles(files.map((x) => localFile(fmJoin(from, x.name), x.name, x.size || 0)));
    return;
  }
  const to = up || FM.local ? fmInto(dst) : '';
  FM.busy = true; fmInfo(src); fmQueue(tr('Menyiapkan…'), 0);
  const jobs = [];
  try {
    for (const it of picked) {
      const path = fmJoin(from, it.name);
      if (!it.dir) { jobs.push({ up, path, rel: it.name, size: it.size || 0, dir: to }); continue; }
      if (!up && !FM.local) throw new Error(tr('folder hanya bisa diambil di aplikasi FarGrip'));
      const w = up ? await fsGet('walk?path=' + encodeURIComponent(path)) : await fmReq({ t: 'walk', path }, 60000);
      for (const f of w.files || []) {
        jobs.push(f.dir ? { up, mkdir: true, rel: f.rel, dir: to } : { up, path: fmJoin(from, f.rel), rel: f.rel, size: f.size || 0, dir: to });
      }
      if (w.skipped) toast(tr('{n} folder di dalam {name} tidak bisa dibaca dan dilewati', { n: w.skipped, name: it.name }), null, null, 6000);
    }
  } catch (e) {
    FM.busy = false; fmQueue(null); fmInfo(src);
    toast(tr('Gagal menyiapkan: {err}', { err: e.message }), null, null, 6000);
    return;
  }
  FM.busy = false;
  await fmRun(jobs, dst);
}

// file dari Explorer / pilihan file browser → folder tujuan di panel PC remote
function fmUploadFiles(files) {
  if (!files.length) return;
  if (FM.busy) { toast(tr('Masih ada transfer yang berjalan')); return; }
  if (!FM.R.off && FM.R.loading) { toast(tr('Folder tujuan masih dimuat. Coba lagi sebentar lagi.')); return; }
  if (FM.R.off || !fmDest(FM.R)) { sendFiles(files); return; }
  const dir = fmInto(FM.R);
  fmRun(files.map((f) => ({ up: true, file: f, rel: f.name, size: f.size, dir })), FM.R);
}

async function fmRun(jobs, dst) {
  FM.busy = true; FM.stop = false;
  const total = jobs.reduce((n, j) => n + (j.size || 0), 0);
  let done = 0, files = 0;
  const fails = [];
  for (const j of jobs) {
    if (FM.stop || !S.connected) break;
    FM.cur = { name: j.rel, base: done, total };
    fmProg(0);
    try {
      if (j.mkdir) {
        if (j.up) await fmReq({ t: 'mkdir', dir: j.dir, rel: j.rel }); else await fsPost('mkdir', { dir: j.dir, rel: j.rel });
      } else if (j.up) { await fmUpload(j); files++; } else { await fmDownload(j); files++; }
    } catch (e) {
      if (FM.stop) break;
      fails.push(`${j.rel}: ${e.message}`);
    }
    done += j.size || 0;
  }
  const stopped = FM.stop;
  FM.busy = false; FM.cur = null; FM.stop = false;
  fmQueue(null);
  if (FM.open && dst.want) fmGo(dst, dst.want);
  fmInfo(FM.L);
  toast(stopped ? tr('Transfer dibatalkan') : fails.length ? tr('{n} file selesai, {gagal} gagal ({sebab})', { n: files, gagal: fails.length, sebab: fails[0] }) : tr('{n} file selesai', { n: files }),
    null, null, fails.length ? 8000 : 4000);
}

function fmUpload(j) {
  const f = j.file || localFile(j.path, j.rel.split('/').pop(), j.size);
  return new Promise((resolve, reject) => {
    fileQ.queue.push({ f, batch: { to: 'dir', dir: j.dir, rel: j.rel, id: newBatch(), n: 1, saved: [] }, cb: (err, saved) => (err ? reject(err) : resolve(saved)) });
    if (!fileQ.busy) runFileQueue();
  });
}

async function fmDownload(j) {
  if (!FM.local) { // browser: simpan sebagai unduhan browser
    if (j.size > 2 * 1024 ** 3) throw new Error(tr('lebih dari 2 GB, pakai aplikasi FarGrip'));
    const parts = [];
    await fmGet(j.path, (b) => { parts.push(b); });
    const a = document.createElement('a');
    a.href = URL.createObjectURL(new Blob(parts)); a.download = j.rel.split('/').pop();
    document.body.append(a); a.click(); a.remove();
    setTimeout(() => URL.revokeObjectURL(a.href), 60000);
    return;
  }
  const o = await fsPost('open', { dir: j.dir, rel: j.rel, size: j.size });
  let ok = false;
  try { await fmGet(j.path, (b) => fsChunk(o.id, b)); ok = true; } finally { await fsPost('close', { id: o.id, ok }).catch(() => {}); }
}

// ambil satu file PC remote; isinya diteruskan ke sink per ±1 MB, berurutan
async function fmGet(path, sink) {
  for (let i = 0; FM.drain && i < 800; i++) await new Promise((r) => setTimeout(r, 25)); // sisa unduhan yang dibatalkan
  FM.drain = null;
  return new Promise((resolve, reject) => {
    const dc = S.ch.file;
    if (!dc || dc.readyState !== 'open') { reject(new Error(tr('koneksi putus'))); return; }
    const d = { id: 'g' + (++FM.seq).toString(36), size: -1, got: 0, buf: [], bufN: 0, chain: Promise.resolve(), done: false };
    // drain: PC itu mungkin masih mengirim; minta berhenti dan buang sisanya sampai ia menjawab dl-stop
    const end = (err, drain = true) => {
      if (d.done) return;
      d.done = true; clearTimeout(d.timer);
      if (FM.dl === d) FM.dl = null;
      if (!err) { resolve(); return; }
      if (drain) {
        FM.drain = d.id;
        setTimeout(() => { if (FM.drain === d.id) FM.drain = null; }, 20000);
        try { dc.send(JSON.stringify({ t: 'dl-abort' })); } catch { /* */ }
      }
      reject(err);
    };
    d.fail = end;
    d.flush = () => {
      if (!d.bufN) return;
      const blob = new Blob(d.buf);
      d.buf = []; d.bufN = 0;
      d.chain = d.chain.then(() => (d.done ? null : sink(blob)));
      d.chain.catch(end);
    };
    d.finish = () => { d.flush(); d.chain.then(() => end(d.got === d.size ? null : new Error(tr('ukuran file tidak cocok'))), end); };
    d.timer = setTimeout(() => end(new Error(tr('PC remote tidak menjawab'))), 20000);
    FM.dl = d;
    dc.send(JSON.stringify({ t: 'get', id: d.id, path, big: FM.local }));
  });
}
function fmDlMsg(m) {
  const d = FM.dl;
  if (m.t === 'dl-begin') { clearTimeout(d.timer); d.size = m.size || 0; if (!d.size) d.finish(); } else if (m.t === 'dl-error') d.fail(new Error(trHost(m.text) || tr('gagal')), false); // PC itu sudah berhenti
  else if (m.t === 'dl-end') d.finish();
}
function fmDlChunk(buf) {
  const d = FM.dl;
  d.got += buf.byteLength; d.buf.push(buf); d.bufN += buf.byteLength;
  if (d.size >= 0 && d.got > d.size) { d.fail(new Error(tr('isi file melebihi ukurannya'))); return; }
  if (d.bufN >= 1 << 20) d.flush();
  fmProg(d.got);
}

// kemajuan transfer: bilah di jendela Transfer file, atau toast bila jendelanya ditutup
function fmProg(got) {
  const c = FM.cur;
  if (!c) return;
  const pct = c.total ? Math.min(100, Math.floor((c.base + got) / c.total * 100)) : 0;
  if (FM.open) fmQueue(`${c.name}… ${pct}%`, pct);
  else toast(tr('Transfer {name}… {pct}%', { name: c.name, pct }), tr('Batal'), fmCancel, 60000);
}
function fmQueue(text, pct) {
  $('#fmQueue').hidden = text === null;
  if (text === null) return;
  $('#fmQText').textContent = text;
  $('#fmQBar').style.transform = 'scaleX(' + pct / 100 + ')';
}
function fmCancel() {
  if (!FM.busy) return;
  FM.stop = true;
  if (FM.dl) FM.dl.fail(new Error(tr('dibatalkan')));
  if (fileQ.cancel) fileQ.cancel();
}

async function fmOpen() {
  closeMenus();
  if (!S.connected || FM.open) return;
  if (S.viewOnly) { toast(S.hostViewOnly ? tr('PC itu hanya mengizinkan melihat') : tr('Tidak bisa saat mode lihat saja')); return; }
  FM.open = true; $('#fm').hidden = false;
  releaseKeys();
  if (S.game) setGame(false);
  post({ cmd: 'capture', on: false }); // Win / Alt+Tab kembali untuk PC ini selama jendela ini terbuka
  $('#fmR .fm-title').textContent = (S.info && S.info.host) || tr('PC remote');
  FM.R.off = !hostHas('fs');
  if (FM.R.off) {
    FM.R.msg = sysHost() ? sysNote(tr('FarGrip di PC itu belum dibuka oleh pengguna Windows-nya, jadi foldernya belum bisa dibuka.'))
      : tr('PC itu masih memakai FarGrip versi lama, jadi foldernya belum bisa dibuka. File yang dikirim masuk ke Downloads\\BebasDesk di sana.');
  }
  $('#fmR').classList.toggle('off', FM.R.off);
  FM.local = FM.local || await fmLocalOK();
  FM.L.msg = FM.local ? FM.L.msg : tr('Browser tidak bisa membuka folder PC ini. Pilih file untuk dikirim ke folder PC remote yang sedang terbuka; file yang diambil tersimpan sebagai unduhan browser.');
  $('#fmL').classList.toggle('off', !FM.local);
  fmRender(FM.L); fmRender(FM.R);
  const list = $(FM.local ? '#fmL .fm-list' : '#fmR .fm-list');
  list.focus();
  const tasks = [];
  if (FM.local) tasks.push(fmGo(FM.L, FM.L.path || localStorage.getItem('bd.fm.L') || ''));
  if (!FM.R.off) tasks.push(fmGo(FM.R, FM.R.path || localStorage.getItem('bd.fm.R.' + S.id) || ''));
  await Promise.all(tasks);
}
function fmClose() {
  if (!FM.open) return;
  FM.open = false; $('#fm').hidden = true;
  if (S.connected) postCapture();
  stage.focus();
}
// sesi berakhir: permintaan yang menunggu dibatalkan, isi panel PC remote dilupakan
function fmReset() {
  fmClose();
  FM.stop = true;
  if (FM.dl) FM.dl.fail(new Error(tr('koneksi putus')));
  for (const r of FM.reqs.values()) r.reject(new Error(tr('koneksi putus')));
  FM.reqs.clear(); FM.drain = null;
  FM.R.nr++;
  Object.assign(FM.R, { loading: false, want: '', path: '', parent: '', items: [], rows: [], roots: [], sel: new Set(), anchor: -1, focus: -1, msg: '' });
}

for (const p of [FM.L, FM.R]) {
  const el = fmEl(p), list = el.querySelector('.fm-list');
  el.querySelector('.fm-up').onclick = () => fmGo(p, p.parent);
  el.querySelector('.fm-home').onclick = () => fmGo(p, '');
  el.querySelector('.fm-ref').onclick = () => fmGo(p, p.path);
  el.querySelector('.fm-new').onclick = () => fmMkdir(p);
  el.querySelector('.fm-path').onkeydown = (e) => { if (e.key === 'Enter') { e.preventDefault(); fmGo(p, e.target.value.trim()); } };
  // jendelanya yang ditinggalkan, mis. Alt+Tab untuk menyalin nama folder: kotaknya masih aktif, dan ketikannya tetap
  el.querySelector('.fm-path').onblur = (e) => { if (document.activeElement !== e.target) fmPathBack(p); };
  list.onclick = (e) => {
    const r = e.target.closest('.fm-row');
    if (r && HP) { // sentuh: folder langsung terbuka, file dipilih / batal dipilih
      const i = +r.dataset.i, it = p.rows[i];
      if (it && (it.place || it.dir)) fmActivate(p, i); else fmPick(p, i, { ctrlKey: true });
    } else if (r) fmPick(p, +r.dataset.i, e); else if (!e.ctrlKey && !e.metaKey) { p.sel = new Set(); fmSelRender(p); }
  };
  list.ondblclick = (e) => { if (HP) return; const r = e.target.closest('.fm-row'); if (r) fmActivate(p, +r.dataset.i); };
  list.onkeydown = (e) => fmListKey(p, e);
  list.ondragstart = (e) => {
    const r = e.target.closest('.fm-row');
    if (!r) return;
    const i = +r.dataset.i;
    if (!p.sel.has(i)) { p.sel = new Set([i]); p.anchor = p.focus = i; fmSelRender(p); }
    e.dataTransfer.setData('application/x-bd-fm', p.side);
    e.dataTransfer.effectAllowed = 'copy';
  };
  // di daftar drive dan folder umum, yang ditunjuk seretan ikut disorot: itulah tujuannya (fmAim)
  const aim = (t) => {
    if (p.path) return;
    const r = t && (t.closest ? t : t.parentElement).closest('.fm-row'), sel = r ? [+r.dataset.i] : []; // di Firefox yang ditunjuk bisa teksnya
    if (sel.join() !== [...p.sel].join()) { p.sel = new Set(sel); fmSelRender(p); }
  };
  el.ondragover = (e) => {
    const t = [...e.dataTransfer.types];
    if (t.includes('application/x-bd-fm') || (p.side === 'R' && t.includes('Files'))) { e.preventDefault(); e.stopPropagation(); el.classList.add('drop'); aim(e.target); }
  };
  el.ondragleave = (e) => { if (!el.contains(e.relatedTarget)) { el.classList.remove('drop'); aim(null); } };
  el.ondrop = (e) => {
    e.preventDefault(); e.stopPropagation();
    el.classList.remove('drop'); dragDepth = 0; document.body.classList.remove('dropzone');
    const from = e.dataTransfer.getData('application/x-bd-fm');
    aim(e.target);
    if (from) { if (from !== p.side) fmTransfer(from === 'L' ? FM.L : FM.R); return; }
    if (p.side === 'R' && e.dataTransfer.files.length) fmUploadFiles(pickFiles(e.dataTransfer));
  };
}
$('#fmSend').onclick = () => {
  if (APP) { fmTransfer(FM.L); return; }
  const why = fmWhy(FM.L);
  if (why) toast(why); else $('#fileInput').click();
};
$('#fmGet').onclick = () => fmTransfer(FM.R);
$('#fmClose').onclick = fmClose;
$('#fmCancel').onclick = fmCancel;

// ---------------- toast ----------------
let toastTimer = null, toastWork = false;
// Pemberitahuan di jendela sesi menutupi layar PC itu, jadi hanya untuk yang gagal, yang perlu diklik, dan pekerjaan yang lama. Yang
// berhasil dan sudah terlihat di gambarnya, di lencananya, atau di sakelarnya tidak diberitahukan.
function toast(text, action, fn, ms) {
  const t = $('#toast');
  toastWork = false;
  t.innerHTML = '';
  const span = document.createElement('span'); span.textContent = text; t.append(span);
  if (action) {
    const b = document.createElement('button'); b.textContent = action;
    b.onclick = () => { t.hidden = true; fn(); };
    t.append(b);
  }
  t.hidden = false;
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => { t.hidden = true; }, ms ?? (action ? 8000 : 3500));
}
// pekerjaan yang masih berjalan; toastDone menutupnya begitu selesai, kecuali sudah diganti pemberitahuan lain
function toastBusy(text, action, fn, ms = 60000) { toast(text, action, fn, ms); toastWork = true; }
function toastDone() { if (toastWork) $('#toast').hidden = true; }

$('#bView').onclick = () => { setViewOnly(!S.viewOnly); stage.focus(); };

// ---------------- halaman web: bahasa, papan ketik HP, lihat password, tautan unduh ----------------
if (!APP) {
  // Tombol bahasa: simpan pilihannya lalu muat ulang (bahasa satu dokumen tidak pernah berganti). ID yang sudah diketik
  // ikut lewat #ID di alamat, yang memang mengisi kolomnya saat halaman dibuka; password tidak ikut.
  document.querySelectorAll('#home [data-lang]').forEach((b) => {
    const cur = b.dataset.lang === bdLang.lang;
    b.setAttribute('aria-pressed', String(cur));
    b.onclick = () => {
      const kept = bdLang.set(b.dataset.lang);
      if (cur) return;
      if (!kept) return setStatus(tr('Pilihan bahasa tidak bisa disimpan di browser ini'), true);
      const v = $('#fid').value, id = isAddr(v) ? '' : rawID(v);
      history.replaceState(null, '', location.pathname + location.search + (id && '#' + id));
      location.reload();
    };
  });
  // ID hanya angka di hub publik (papan angka); halaman PC di jaringan juga menerima alamat IP (ada titik)
  $('#fid').inputMode = LANPAGE ? 'decimal' : 'numeric';
  // pendatang baru: installer dari folder rilis hub ini bila ada (bukan exe update), kalau tidak cukup petunjuknya
  const noLink = () => { $('#dlHint').textContent = tr('Pasang FarGrip di PC itu dulu. ID dan password tampil di jendela FarGrip di PC tersebut.'); $('#dlHint').hidden = false; };
  fetch('/dl/FarGrip-Setup.exe', { method: 'HEAD', cache: 'no-store' }).then((r) => {
    if (!r.ok) return noLink();
    $('#dlLink').href = '/dl/FarGrip-Setup.exe';
    $('#dlHint').hidden = false;
  }).catch(noLink);
}
$('#fpwShow').onclick = () => {
  const f = $('#fpw'), show = f.type === 'password';
  f.type = show ? 'text' : 'password';
  $('#fpwShow').setAttribute('aria-pressed', String(show));
  $('#fpwShow').setAttribute('aria-label', show ? tr('Sembunyikan password') : tr('Tampilkan password'));
  f.focus();
};
// halamannya benar-benar ditinggalkan: PC itu dikabari, supaya langsung mengganti password dan terkunci bila diatur begitu.
// persisted: browser menyimpan halamannya untuk tombol Maju / Kembali (Safari); yang tampil lagi nanti halaman awal, bukan sesi mati
window.addEventListener('pagehide', (e) => { if (e.persisted && !APP && (S.connected || S.reconnecting)) endSession(''); else sayBye(); });
// keluar halaman (gestur Kembali, tutup tab) saat sesi berjalan memutus sesi dan transfer: tanya dulu
window.addEventListener('beforeunload', (e) => {
  if (!APP && S.connected) { e.preventDefault(); e.returnValue = ''; }
});

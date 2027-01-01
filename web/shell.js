'use strict';
// Shell aplikasi desktop: navigasi di title bar, daftar perangkat, panel perangkat, PC ini, mulai sesi, semua/favorit.
// Memakai fungsi & state dari app.js (S, connect, loadLocal, loadPeers, toast, copyText, fmtID, localPost, post, ...).

// Di situs hub (WEB) dasbor yang sama dinyalakan webhub.js.

function startShell() {
  const $$ = (s) => [...document.querySelectorAll(s)];
  const LS = { dev: 'bd.devices', sel: 'bd.sel', acctDevs: 'bd.acctDevs' };
  const thumbKey = (id) => 'bd.thumb.' + id;
  const wallKey = (id) => 'bd.wall.' + id; // wallpaper PC itu dari sesi terakhir (app.js onWall)

  // ---------- penyimpanan perangkat ----------
  function load() {
    let list = [];
    try { list = JSON.parse(localStorage.getItem(LS.dev) || '[]'); } catch { /* */ }
    if (!list.length) { // pindahkan riwayat lama
      for (const r of loadRecent()) list.push({ id: r.id, name: r.name || '', last: r.t || 0, quick: [] });
      if (list.length) localStorage.setItem(LS.dev, JSON.stringify(list));
    }
    localStorage.removeItem('bd.recent'); // dasbor punya riwayat sendiri; sisa sesi tamu tidak boleh ikut masuk
    return list;
  }
  // Riwayat PC lain (beserta password tersimpan dan favorit) terikat akun FarGrip: store = semua isi, saved = milik
  // akun yang sedang masuk (x.own = email). Tamu (belum masuk akun) tidak melihat, memakai, atau menambah apa pun.
  const store = load();
  let saved = [], owner = '';
  const guest = () => !owner;
  const savedOf = (id) => saved.find((d) => d.id === id);
  function upsert(id, patch) {
    let d = savedOf(id);
    if (!d) {
      d = { id, name: '', last: 0, quick: [], own: owner };
      if (guest()) return Object.assign(d, patch); // tidak disimpan
      store.push(d); saved.push(d);
    }
    Object.assign(d, patch);
    persist();
    return d;
  }

  // Password PC lain yang diingat (No. 17). Di localStorage hanya ada pwEnc: password yang dienkripsi DPAPI Windows
  // lewat /api/local/vault, terikat akun Windows ini (berkas WebView yang disalin ke PC / akun lain tidak terbaca).
  // Password polosnya (pw) hanya ada di memori selama aplikasi terbuka; pwFor = password yang dienkripsi pwEnc.
  const writeSaved = () => localStorage.setItem(LS.dev, JSON.stringify(store, (k, v) => (k === 'pw' || k === 'pwFor' ? undefined : v)));
  function persist() {
    for (const x of store) if (x.pwEnc && x.pwFor !== undefined && x.pw !== x.pwFor) { delete x.pwEnc; delete x.pwFor; } // password berganti
    writeSaved();
    sealPending();
  }
  function forgetPw(x) { delete x.pw; delete x.pwEnc; delete x.pwFor; }
  const hasPw = (x) => !!(x.pw || x.pwEnc);
  const vault = async (action, items) => {
    try {
      const r = await localPost('/api/local/vault', { action, items });
      return r && Array.isArray(r.items) && r.items.length === items.length ? r.items : null;
    } catch { return null; }
  };
  let sealBusy = false, sealAgain = false;
  async function sealPending() {
    if (sealBusy) { sealAgain = true; return; }
    sealBusy = true;
    try {
      do {
        sealAgain = false;
        const todo = store.filter((x) => x.pw && x.pw !== x.pwFor);
        if (!todo.length) break;
        const pws = todo.map((x) => x.pw);
        const enc = await vault('seal', pws);
        if (!enc) break; // tidak tersimpan, tapi tetap diingat selama aplikasi ini terbuka
        todo.forEach((x, i) => { if (x.pw === pws[i] && typeof enc[i] === 'string') { x.pwEnc = enc[i]; x.pwFor = pws[i]; } });
        writeSaved();
      } while (sealAgain);
    } finally { sealBusy = false; }
  }
  async function unsealSaved() {
    if (store.some((x) => x.pw && !x.pwFor)) persist(); // simpanan versi lama berisi password polos: dienkripsi, yang polos dihapus
    const todo = saved.filter((x) => x.pwEnc && x.pwFor === undefined && x.pw === undefined);
    if (!todo.length) return;
    const blobs = todo.map((x) => x.pwEnc);
    const pws = await vault('open', blobs);
    if (!pws) return; // layanan lokal tidak menjawab: dicoba lagi saat aplikasi dibuka lagi
    todo.forEach((x, i) => {
      if (x.pwEnc !== blobs[i] || x.pw !== undefined) return; // berubah selagi menunggu
      if (typeof pws[i] === 'string' && pws[i]) { x.pw = pws[i]; x.pwFor = pws[i]; } else delete x.pwEnc; // tidak bisa dibuka (akun Windows lain): lupakan
    });
    writeSaved();
    render(true);
  }
  let unsealDone = false, unsealed = Promise.resolve();
  function unseal() {
    unsealDone = false;
    const job = unsealSaved().finally(() => { if (unsealed === job) unsealDone = true; });
    unsealed = job;
  }
  // akun masuk / keluar / berganti: tampilkan riwayat milik akun itu saja
  function setAcct(a) {
    const first = !st.acctKnown;
    st.acct = a || { loggedIn: false, email: '' };
    st.acctKnown = true;
    const now = st.acct.loggedIn ? String(st.acct.email || '').trim().toLowerCase() : '';
    if (now === owner && !first) return;
    if (!first) st.wake.clear();
    for (const x of store) if (x.pwEnc && x.pw !== undefined && x.pw === x.pwFor) { delete x.pw; delete x.pwFor; } // password akun lama tidak tinggal di memori
    owner = now;
    st.acctDevs = owner ? cachedDevs() : []; // dari kali terakhir, sampai hub menjawab
    st.guards = undefined; st.bare = [];
    st.devsWait = !!owner && !first && !st.acctDevs.length; // baru masuk akun: daftarnya ditunggu sebentar (render)
    if (!first) st.used = st.stay = false;
    if (owner) {
      // riwayat dari versi lama belum bertanda pemilik: jadi milik akun yang sudah masuk saat aplikasi diperbarui.
      // Kalau waktu itu belum ada akun, akun pertama yang masuk mendapat daftarnya tanpa password tersimpannya
      // (akun bisa dibuat siapa saja, jadi bukan bukti bahwa ia pemilik password itu).
      let claimed = false;
      for (const x of store) if (!x.own) { x.own = owner; claimed = true; if (!first) forgetPw(x); }
      if (claimed) writeSaved();
    }
    saved = owner ? store.filter((x) => x.own === owner) : [];
    // jawaban pertama yang terlambat tidak menutup Mulai Sesi yang sudah dipakai orangnya
    if (owner ? st.view === 'all' || (st.view === 'start' && !(first && st.used)) : st.view === 'device' || st.view === 'fav') st.view = ''; // buka halaman awal yang sesuai
    unseal();
  }

  const st = { sel: localStorage.getItem(LS.sel) || '', view: '', busy: false, pending: null, busyText: '', formBusy: false, lastKey: '', showPw: false, setTab: 'umum', cfg: null, pend: {}, formId: '', acct: { loggedIn: false, email: '' }, acctKnown: false, acctDevs: [], guards: undefined, hubOff: false, bare: [], bareKey: '', pair: null, hkRec: '', hkMsg: '', netKey: 'hub', liveSeen: new Set(), liveBack: '', wake: new Map(), signal: new Map(), wp: {}, prep: null, used: false, autoMe: 0, devsWait: false, cfgSaves: 0, cfgT: 0, stay: false, asks: [] };

  // Situs hub: PC tempat browser ini berjalan ada di daftar yang sama, dan meremotenya = layar di dalam layar. Browser
  // tidak bisa tahu nama komputernya, jadi untuk PC yang mungkin satu jaringan (near, dari hub) ditanyakan sekali.
  // bd.webpc = { self: ID PC ini, not: [ID yang sudah dijawab bukan] }, khusus browser ini.
  const webpc = (() => { try { const p = JSON.parse(localStorage.getItem('bd.webpc') || '{}'); return { self: String(p.self || ''), not: Array.isArray(p.not) ? p.not : [] }; } catch { return { self: '', not: [] }; } })();
  const onPC = !HP && /Windows/.test(navigator.userAgent); // FarGrip hanya bisa meremote PC Windows
  const isSelf = (d) => WEB && onPC && !!d && d.id === webpc.self;
  function markSelf(d, yes) {
    webpc.self = yes ? d.id : webpc.self === d.id ? '' : webpc.self;
    webpc.not = webpc.not.filter((x) => x !== d.id).concat(yes ? [] : [d.id]);
    localStorage.setItem('bd.webpc', JSON.stringify(webpc));
    render(true);
  }
  // true = jangan sambungkan (dulu); next dijalankan bila ternyata PC lain
  function selfStop(d, next) {
    if (!WEB || !onPC) return false;
    if (isSelf(d)) { toast(tr('Kamu sedang memakai {name}. Pilih PC lain untuk diremote', { name: label(d) }), null, null, 6000); return true; }
    const a = st.acctDevs.find((x) => x.id === d.id);
    if (webpc.self || !a || !a.near || webpc.not.includes(d.id)) return false;
    st.self = { d, next };
    $('#selfTitle').textContent = tr('Kamu sedang memakai {name}?', { name: label(d) });
    $('#selfText').textContent = tr('{name} ada di jaringan yang sama dengan browser ini. Kalau browser ini terbuka di {name}, menyambung berarti PC itu meremote dirinya sendiri.', { name: label(d) });
    openModal('#selfModal', '#selfYes');
    return true;
  }
  $('#selfYes').onclick = () => { const a = st.self; closeModal('#selfModal'); markSelf(a.d, true); toast(tr('{name} ditandai sebagai PC ini. Bisa diubah lewat menu ⋮', { name: label(a.d) }), null, null, 6000); };
  $('#selfNo').onclick = () => { const a = st.self; closeModal('#selfModal'); markSelf(a.d, false); a.next(); };

  // PC lain: tersimpan + yang ditemukan di jaringan. PC ini punya menunya sendiri.
  function devices() {
    if (guest()) return []; // belum masuk akun: tidak ada daftar, juga PC di jaringan
    const selfId = S.local && S.local.id;
    const peers = S.peers || [];
    const out = [];
    const seen = new Set([selfId]);
    for (const d of saved) {
      if (seen.has(d.id)) continue;
      const p = peers.find((x) => x.id === d.id);
      out.push({ ...d, name: d.alias || d.name || (p && p.name) || '', on: !!p, via: p && p.via });
      seen.add(d.id);
    }
    for (const p of peers) {
      if (seen.has(p.id)) continue;
      out.push({ id: p.id, name: p.name, on: true, via: p.via, quick: [] });
      seen.add(p.id);
    }
    // mesin milik akun yang sama (dari hub): online / jumlah sesi
    for (const a of st.acctDevs) {
      if (a.id === selfId) continue;
      const i = out.findIndex((x) => x.id === a.id);
      // out = keluar dari akun, tetapi masih tersambung ke hub: bisa disambung dengan password PC itu, tidak dengan kunci akun
      const gone = !a.online && !!a.out, up = !!a.online || gone;
      const info = { acct: true, count: a.count || 0, aOn: !!a.online, out: gone, keyOld: a.keyOld, noKey: !!a.noKey, wake: !!a.wake };
      if (i >= 0) {
        const x = out[i];
        out[i] = { ...x, ...info, on: x.on || up, via: x.via || (a.online ? 'akun' : undefined), last: Math.max(x.last || 0, (a.last || 0) * 1000), name: x.name || a.name }; // i18n-ok: kode, tulisannya di viaText
      } else {
        out.push({ id: a.id, name: a.name, on: up, via: a.online ? 'akun' : undefined, last: (a.last || 0) * 1000, quick: [], ...info }); // i18n-ok: kode, tulisannya di viaText
      }
    }
    return out.sort((a, b) => (isSelf(a) - isSelf(b)) || (b.on - a.on) || ((b.last || 0) - (a.last || 0)) || label(a).localeCompare(label(b)));
  }
  const label = (d) => d.alias || d.name || fmtID(d.id);
  function ago(t) {
    if (!t) return '';
    const m = Math.round((Date.now() - t) / 60000);
    if (m < 2) return tr('baru saja');
    if (m < 60) return tr('{n} menit lalu', { n: m });
    const h = Math.round(m / 60);
    if (h < 24) return tr('{n} jam lalu', { n: h });
    const d = Math.round(h / 24);
    return d === 1 ? tr('kemarin') : tr('{n} hari lalu', { n: d });
  }
  // tempat PC itu terlihat: LAN, nama VPN-nya (Tailscale, ZeroTier), atau akun; jalur sesinya sendiri ditulis di jendela sesi
  const viaText = (v) => (v === 'akun' ? tr('akun') : v || tr('jaringan'));
  const OUT = tr('Keluar dari akun');
  const where = (d) => d.out ? tr('keluar dari akun') : d.on ? viaText(d.via) : (d.last ? tr('terakhir {ago}', { ago: ago(d.last) }) : tr('offline'));

  // ---------- elemen ----------
  function el(tag, cls, text) {
    const e = document.createElement(tag);
    if (cls) e.className = cls;
    if (text != null) e.textContent = text;
    return e;
  }
  function svgUse(id, cls) {
    const ns = 'http://www.w3.org/2000/svg';
    const s = document.createElementNS(ns, 'svg');
    s.setAttribute('aria-hidden', 'true');
    if (cls) s.setAttribute('class', cls);
    const u = document.createElementNS(ns, 'use');
    u.setAttribute('href', '#' + id);
    s.append(u);
    return s;
  }

  // ---------- layar PC ----------
  // Tiap PC digambar sebagai layarnya: wallpaper mesin akun dari hub (juga saat offline), selain itu salinan yang dikirim
  // PC itu di sesi terakhir (cadangan juga bila hub gagal); tanpa keduanya ikon PC.
  function wallOf(d) {
    if (WEB) return [BDWeb.wall(d.id, () => render(true)), ''];
    if (S.local && d.id === S.local.id) return [localURL('/api/local/wallpaper'), ''];
    const wall = localStorage.getItem(wallKey(d.id)) || null;
    return [d.acct ? localURL('/api/local/account/wallpaper?id=' + d.id) : wall, wall];
  }
  // src, atau fallback bila src gagal dimuat. Gambar yang sama (termasuk yang gagal) tidak diminta ulang di setiap render.
  // data-none = sudah pasti PC itu tidak punya wallpaper (src null), bukan sekadar belum selesai dimuat (src '').
  const shotKey = new WeakMap();
  function setShot(img, [src, fallback]) {
    const key = JSON.stringify([src, fallback]);
    if (shotKey.get(img) === key) return;
    shotKey.set(img, key);
    const none = () => { img.removeAttribute('src'); img.setAttribute('data-none', ''); };
    img.onerror = () => { if (fallback && img.getAttribute('src') !== fallback) img.src = fallback; else none(); };
    img.removeAttribute('data-none');
    if (src || fallback) img.src = src || fallback;
    else if (src === null) none();
    else img.removeAttribute('src');
  }
  // <img> dipakai ulang per tempat (daftar kiri, Favorit, Koneksi terakhir), jadi tidak berkedip saat daftarnya dirender ulang
  const shots = new Map();
  function screenOf(d, place) {
    const k = place + d.id;
    let img = shots.get(k);
    if (!img) { img = el('img'); img.alt = ''; img.draggable = false; shots.set(k, img); }
    setShot(img, wallOf(d));
    const s = el('span', 'screen');
    s.append(svgUse('i-remote'), img);
    return s;
  }

  // ---------- daftar perangkat dan navigasi ----------
  function renderSide(list) {
    const items = [];
    for (const d of list) {
      const b = el('button', 'dev-item' + (d.out ? ' out' : d.on ? '' : ' off') + (st.view === 'device' && st.sel === d.id ? ' sel' : ''));
      b.type = 'button';
      b.title = label(d) + ', ' + where(d);
      const t = el('span', 'nm'), ket = d.out ? OUT : isSelf(d) ? tr('PC ini') : d.on ? '' : tr('Offline');
      t.append(el('b', '', label(d)));
      if (ket) t.append(el('small', '', ket));
      b.append(screenOf(d, 'side'), t);
      if (d.on && d.acct && d.count > 0) {
        const bd = el('span', 'live-badge', String(d.count));
        bd.title = trc('PC lain', '{n} perangkat sedang mengendalikan PC ini', { n: d.count });
        b.append(bd);
      }
      b.onclick = () => select(d.id);
      items.push(b);
    }
    $('#devList').replaceChildren(...items);
    $('#devCount').textContent = String(list.length);
    $$('.nav-item').forEach((n) => { const on = n.dataset.view === (st.view === 'device' ? 'all' : st.view); n.classList.toggle('sel', on); if (on) n.setAttribute('aria-current', 'page'); else n.removeAttribute('aria-current'); });
  }

  // status PC ini: dipakai halaman PC ini, dan Mulai Sesi
  function meStatus(L) {
    if (!L) return { cls: 'warn', txt: tr('Layanan lokal tidak menjawab'), short: tr('Tidak menjawab') };
    const f = L.ffmpeg || {};
    if (f.state === 'ok' && L.sessions > 0) return { cls: 'live', txt: tr('Sedang diremote, {n} sesi', { n: L.sessions }), short: tr('Sedang diremote') };
    if (f.state === 'downloading') return { cls: 'warn', txt: tr('Menyiapkan {pct}%', { pct: f.pct || 0 }), short: tr('Menyiapkan {pct}%', { pct: f.pct || 0 }) };
    if (f.state !== 'ok') return { cls: 'warn', txt: tr('Belum bisa diremote'), short: tr('Belum bisa diremote') };
    if (L.allowRemote === false) return { cls: 'warn', txt: tr('Remote dimatikan di Pengaturan'), short: tr('Remote dimatikan') };
    if (st.acctKnown && acctOnly() && !acctReady()) return { cls: 'warn', txt: tr('Tidak bisa diremote'), short: tr('Tidak bisa diremote') }; // sebabnya di renderVerifyNote
    return { cls: '', txt: tr('Siap diremote'), short: tr('Siap diremote') };
  }
  function setPill(sel, ms) {
    const p = $(sel);
    p.className = 'pill' + (ms.cls ? ' ' + ms.cls : '');
    p.lastChild.textContent = ms.txt;
  }
  function setEye(btn, shown) {
    btn.querySelector('use').setAttribute('href', shown ? '#i-eye' : '#i-eyeoff');
    btn.title = shown ? tr('Sembunyikan password') : tr('Tampilkan password');
    btn.setAttribute('aria-label', btn.title);
  }
  // Mata di ujung kanan kolom password yang diketik (.pwbox). Semua kolom password di form itu ikut tampil, supaya password baru dan ulangannya
  // bisa dibandingkan, dan tertutup lagi tiap kali formnya dibuka.
  function peek(form, on) {
    for (const eye of form.querySelectorAll('.eye')) {
      const i = eye.previousElementSibling, at = [i.selectionStart, i.selectionEnd];
      i.type = on ? 'text' : 'password';
      if (i === document.activeElement) i.setSelectionRange(...at); // sebagian browser memindahkan kursornya
      setEye(eye, on);
    }
  }
  $$('.eye').forEach((b) => {
    b.onmousedown = (e) => e.preventDefault(); // kolomnya tetap terfokus, dan papan ketik di HP tidak tertutup
    b.onclick = () => peek(b.closest('form'), b.previousElementSibling.type === 'password');
  });
  const dots = (pw) => '•'.repeat(Math.max(8, (pw || '').length));

  // ---------- satu perangkat ----------
  function renderDevice(d) {
    $('#devName').textContent = label(d);
    const pill = $('#devState');
    const live = d.on && !d.out && d.acct && d.count > 0;
    pill.className = 'pill' + (d.out ? ' warn' : live ? ' live' : d.on ? '' : ' off');
    const self = isSelf(d); // browser ini berjalan di PC itu
    pill.lastChild.textContent = self ? tr('PC ini') : d.out ? OUT : live ? tr('Sedang diremote') : d.on ? tr('Siap')
      : d.last ? tr('Offline, terakhir tersambung {ago}', { ago: ago(d.last) }) : tr('Offline');
    $('#devOut').hidden = !d.out;
    renderWake(d);
    const card = $('#devCard');
    card.classList.toggle('off', !d.on);
    const busy = st.busy && st.pending && st.pending.id === d.id;
    // PC mati yang disetel bisa dinyalakan dari jauh: tombol Sambungkan menjadi Nyalakan sampai PC itu menyala, dan Batal selagi ditunggu
    const wake = canWake(d), wait = wake && waking(d.id);
    const pv = $('#preview');
    pv.classList.toggle('busy', !!busy || !!wait);
    pv.setAttribute('aria-label', wake ? tr('Nyalakan {name}', { name: label(d) }) : tr('Sambungkan ke {name}', { name: label(d) }));
    $('#previewText').textContent = busy ? (st.busyText || tr('Menyambung…')) : self ? tr('Kamu sedang memakai PC ini') : wait ? tr('Menyalakan…') : wake ? trc('PC', 'Nyalakan') : tr('Sambungkan');
    $('#devActions [data-act="go"] span').textContent = self ? tr('Kamu sedang memakai PC ini') : wait ? tr('Batal') : wake ? trc('PC', 'Nyalakan') : tr('Sambungkan');
    $('#devActions [data-act="go"] use').setAttribute('href', wait ? '#i-x' : wake ? '#i-power' : '#i-remote');
    $('#devActions [data-act="go"]').dataset.cancel = wait ? d.id : ''; // yang diklik = yang tertulis, walau PC-nya baru saja menyala
    $('#devLive').hidden = !live;
    if (live) $('#devLiveSub').textContent = trc('PC lain', '{n} perangkat sedang mengendalikan PC ini', { n: d.count });
    $('#previewState').textContent = wait ? (wait.go ? tr('Sesi dibuka begitu PC itu menyala') : tr('Bisa disambungkan begitu PC itu menyala')) : d.out ? tr('Butuh password PC itu') : d.on ? tr('Siap disambungkan lewat {via}', { via: viaText(d.via) }) : tr('Offline');
    setShot($('#previewImg'), wallOf(d));
    // perangkat offline: Remote dan Terminal nonaktif (abu-abu), salin ID tetap bisa; yang pertama aktif bila PC-nya bisa dinyalakan
    $$('#devActions > button').forEach((b) => { if (b.dataset.act !== 'more' && b.dataset.act !== 'copy') b.disabled = st.busy || self || !(d.on || (wake && b.dataset.act === 'go')); });
    $('#preview').disabled = self || (!d.on && (!wake || !!wait));
    renderQuick(d);
  }

  function renderQuick(d) {
    const box = $('#quick');
    const items = (savedOf(d.id) || {}).quick || [];
    const key = d.id + JSON.stringify(items);
    if (box.dataset.k === key) return;
    box.dataset.k = key;
    box.innerHTML = '';
    box.classList.toggle('has', items.length > 0);
    const tile = (cls, icon, name) => {
      const b = el('button', cls); b.type = 'button';
      const ic = el('span', 'ql-ic'); ic.append(icon);
      b.append(ic, el('span', 'ql-nm', name));
      return b;
    };
    items.forEach((q, i) => {
      const it = el('div', 'ql-item'), b = tile('ql-go', appIcon(q.icon), q.name);
      b.title = tr('Sambungkan lalu buka {app}', { app: q.icon ? q.name : q.target });
      // keadaan PC-nya saat diklik, bukan saat ubin ini digambar: sesudah itu PC-nya bisa keluar dari akun atau masuk lagi
      b.onclick = () => connectDev(devices().find((x) => x.id === d.id) || d, { launch: q.target });
      const x = el('button', 'x'); x.type = 'button'; x.title = tr('Hapus'); x.setAttribute('aria-label', tr('Hapus {name}', { name: q.name })); x.append(svgUse('i-x'));
      x.onclick = () => { const s2 = savedOf(d.id); s2.quick.splice(i, 1); persist(); render(true); };
      it.append(b, x);
      box.append(it);
    });
    const add = tile('ql-add', svgUse('i-plus'), tr('Tambah'));
    add.title = tr('Tambah aplikasi yang langsung dibuka di PC itu setelah tersambung');
    add.onclick = () => openApps(devices().find((x) => x.id === d.id) || d);
    box.append(add);
  }
  function appIcon(src) {
    if (!/^data:image\/png;base64,/.test(src || '')) return svgUse('i-app');
    const im = el('img'); im.src = src; im.alt = ''; im.draggable = false;
    return im;
  }

  // ---------- memilih dari aplikasi di PC itu ----------
  // Daftarnya diminta dari PC itu sendiri lewat jalan perintah daya (apps.go), jadi sesinya tidak perlu dibuka. Jawabannya tersegel: hub
  // yang meneruskannya tidak bisa membacanya. Diingat hanya selama dasbor ini terbuka.
  const appLists = new Map(); // ID PC -> [{ name, target, icon }]
  const APPS_ERR = {
    'bad-action': tr('FarGrip di PC itu masih versi lama. Perbarui di sana supaya aplikasinya bisa dipilih dari sini.'),
    'no-user': tr('FarGrip belum dibuka di PC itu, atau belum ada yang login di sana, jadi daftar aplikasinya belum bisa dibaca.'),
    'need-approval': tr('PC itu selalu meminta izin orang di depannya, jadi daftar aplikasinya tidak bisa dibaca dari sini.'),
  };
  // isi PackApps (apps.go): panjang kepala, kepala JSON, lalu semua ikon berurutan
  function appsOf(b) {
    const n = 4 + new DataView(b.buffer, b.byteOffset).getUint32(0, true), rows = JSON.parse(new TextDecoder().decode(b.subarray(4, n))).apps;
    let at = n;
    const list = rows.map((r) => {
      const png = b.subarray(at, at += r.i || 0);
      return { name: String(r.n), target: String(r.t), icon: png.length ? 'data:image/png;base64,' + btoa(Array.from(png, (c) => String.fromCharCode(c)).join('')) : '' };
    });
    return list.sort((x, y) => x.name.localeCompare(y.name, bdLang.lang, { sensitivity: 'base' }));
  }
  function openApps(d) {
    st.apps = { id: d.id, pick: new Set() };
    $('#qlFind').value = '';
    $('#qlList').replaceChildren();
    listApps();
    openModal('#qlModal', HP ? '#qlModal [data-close]' : '#qlFind'); // di HP kolom cari yang terpilih membuka keyboard di atas daftarnya
    askApps(d);
  }
  // pw = password yang baru diketik untuk ini; tanpa itu dengan kunci akun atau password tersimpan
  async function askApps(d, pw, remember) {
    const a = st.apps, name = label(d), s = savedOf(d.id);
    if (!a || a.id !== d.id) return;
    const say = (text, btn, act) => { if (st.apps === a) { a.say = { text, btn, act }; listApps(); } };
    const needPw = (why) => say(why || tr('Masukkan password PC itu untuk melihat aplikasinya.'), tr('Masukkan password'), () => { closeModal('#qlModal'); askPassword(d, null, '', 'apps'); });
    if (!d.on) { say(tr('{name} sedang offline, jadi daftar aplikasinya belum bisa diambil.', { name })); return; }
    const acct = !pw && viaAcct(d);
    say(tr('Mengambil daftar aplikasi dari {name}…', { name }));
    if (!acct && !pw && s && hasPw(s)) { await unsealed; pw = s.pw; remember = true; }
    if (!acct && !pw) { needPw(); return; }
    const box = {}, r = await powerRequest(d.id, pw || '', 'apps', acct, undefined, box);
    if (r === 'done') {
      if (pw && remember) upsert(d.id, { pw, name: (savedOf(d.id) || {}).name || d.name });
      try { appLists.set(d.id, appsOf(await BDPake.unseal(box.key, 'bebasdesk-daftar-aplikasi', box.text))); say(''); return; } catch { /* rusak, atau halaman tanpa crypto.subtle */ }
      say(tr('Daftar aplikasi dari {name} tidak terbaca.', { name }), tr('Coba lagi'), () => askApps(d, pw, remember));
      return;
    }
    if (r === 'acct-other') { closeModal('#qlModal'); sayFail(d, r); return; }
    if (r === 'bad-password' && s && hasPw(s)) { forgetPw(s); persist(); }
    else if (acct && pwRetryMsg(r) && s && hasPw(s)) { await unsealed; if (s.pw) { askApps(d, s.pw, true); return; } } // kunci akunnya ditolak
    if (pwRetryMsg(r)) needPw(pwRetryMsg(r));
    else say(APPS_ERR[r] || POWER_ERR[r] || REASONS[r] || r, r === 'bad-action' || r === 'need-approval' ? '' : tr('Coba lagi'), () => askApps(d, pw, remember));
  }
  // menggambar daftarnya; yang sudah ada di Peluncur Cepat tidak ditawarkan lagi
  function listApps() {
    const a = st.apps, box = $('#qlList'), list = appLists.get(a.id), cari = $('#qlFind').value.trim();
    if (a.drawn !== list) {
      a.drawn = list;
      const have = new Set(((savedOf(a.id) || {}).quick || []).map((x) => x.target));
      box.replaceChildren(...list.filter((x) => !have.has(x.target)).map((x) => {
        const row = el('label', 'ql-row'), tick = el('input'), ic = el('span', 'ql-ic');
        ic.append(appIcon(x.icon));
        tick.type = 'checkbox'; tick.checked = a.pick.has(x.target); // daftar yang diperbarui tidak membuang pilihannya
        tick.onchange = () => { a.pick[tick.checked ? 'add' : 'delete'](x.target); $('#qlGo').disabled = !a.pick.size; };
        row.dataset.n = x.name.toLocaleLowerCase();
        row.append(ic, el('span', 'ql-nm', x.name), tick);
        return row;
      }));
    }
    const rows = [...box.children];
    for (const row of rows) row.hidden = !row.dataset.n.includes(cari.toLocaleLowerCase());
    const shown = rows.some((row) => !row.hidden);
    $('#qlCount').textContent = list ? tr('{n} aplikasi bisa ditambahkan', { n: rows.length }) : '';
    const say = !list ? a.say || {} : { text: !rows.length ? tr('Semua aplikasi di PC itu sudah ada di Peluncur Cepat.') : shown ? '' : tr('Tidak ada aplikasi yang cocok dengan "{cari}"', { cari }) };
    const note = $('#qlSay'), btn = note.querySelector('button');
    note.hidden = !say.text;
    note.querySelector('span').textContent = say.text || '';
    btn.hidden = !say.btn; btn.textContent = say.btn || ''; btn.onclick = say.act || null;
    box.hidden = !shown;
    $('#qlGo').disabled = !a.pick.size;
  }
  function addQuick(d, items) {
    const s = upsert(d.id, { name: (savedOf(d.id) || {}).name || d.name });
    s.quick = [...(s.quick || []), ...items.map(({ name, target, icon }) => ({ name, target, ...(icon ? { icon } : {}) }))];
    try { persist(); } catch { for (const q of s.quick) delete q.icon; persist(); } // penyimpanan halaman ini penuh: tanpa ikon
    render(true);
  }

  // ---------- PC ini ----------
  // Metode verifikasi "Hanya perangkat di akun saya": password PC ini tidak dipakai siapa pun
  const acctOnly = () => !!(S.local && S.local.verify === 'acct');
  const acctReady = () => !!(st.acct.loggedIn && st.acct.hasKey);
  const ACCT_ONLY_PW = tr('Password tidak dipakai: PC ini hanya menerima perangkat yang masuk ke akun kamu');
  function renderVerifyNote(sel) {
    const note = $(sel);
    const ready = acctReady();
    note.hidden = !acctOnly();
    note.classList.toggle('bad', acctOnly() && !ready);
    note.classList.toggle('info', acctOnly() && ready);
    note.textContent = !acctOnly() ? ''
      : ready ? tr('Hanya perangkat yang masuk ke akun kamu yang bisa meremote PC ini. ID + password ditolak, jadi password PC ini tidak dipakai.')
        : acctBare() ? tr('PC ini tidak bisa diremote: hanya perangkat di akun yang diizinkan, dan itu butuh password akun, sedangkan PC ini masuk lewat Google. Buat atau masukkan password akun di menu akun, atau ganti metode verifikasi di Pengaturan › Keamanan.')
        : tr('PC ini tidak bisa diremote: hanya perangkat di akun yang diizinkan, tapi PC ini belum masuk akun. Masuk akun, atau ganti metode verifikasi di Pengaturan › Keamanan.');
  }
  // Akses akun PC ini dicabut dari perangkat lain dan PC ini tetap di hub bawaan tanpa akun (hubNoAcct dari /api/local):
  // apa yang masih bisa, dan jalan keluarnya. Sama dengan baris di Pengaturan › Jaringan.
  const hubNoAcct = () => !!(S.local && S.local.hubNoAcct && !st.acct.loggedIn);
  function renderGone() {
    const L = S.local, on = hubNoAcct();
    $('#goneBanner').hidden = $('#setHubStay').hidden = !on;
    if (!on) return;
    // sebabnya menurut hub; hub versi lama tidak menyebutnya, jadi kalimatnya harus benar untuk keduanya
    $('#goneText').textContent = (L.acctGone === 'ended' ? tr('Akses akun PC ini dicabut dari perangkat lain, jadi PC ini sudah keluar dari akun.')
      : L.acctGone === 'expired' ? tr('Akses akun PC ini sudah habis masa berlakunya, biasanya karena PC ini lama tidak tersambung ke server FarGrip, jadi PC ini sudah keluar dari akun. Tidak ada yang mencabutnya, dan password akun tidak perlu diganti.')
        : tr('PC ini sudah keluar dari akun: aksesnya dicabut dari perangkat lain, atau habis masa berlakunya karena PC ini lama tidak tersambung ke server FarGrip.')) + ' '
      + (L.allowRemote === false ? tr('Tidak ada yang bisa meremote PC ini, karena remote dimatikan di Pengaturan.')
        : acctOnly() ? tr('Tidak ada yang bisa meremote PC ini, karena PC ini hanya menerima perangkat di akun.')
          : L.verify === 'ask' ? tr('PC ini tetap bisa diremote lewat internet dengan ID, setelah disetujui di PC ini.')
            : L.verify === 'pw+ask' ? tr('PC ini tetap bisa diremote lewat internet dengan ID + password, setelah disetujui di PC ini.')
              : tr('PC ini tetap bisa diremote lewat internet dengan ID + password.'));
  }
  // ID PC ini diganti karena config.json rusak tanpa cadangan (idChangedAt = waktunya). Yang sudah ditutup tidak tampil lagi
  // sampai ID-nya berganti sekali lagi.
  const ID_SEEN = 'bd.idChanged';
  const idChanged = () => Number(S.local && S.local.idChangedAt) || 0;
  function renderIdChanged() { $('#idBanner').hidden = !idChanged() || localStorage.getItem(ID_SEEN) === String(idChanged()); }
  $('#idBannerClose').onclick = () => { localStorage.setItem(ID_SEEN, String(idChanged())); renderIdChanged(); };
  function leaveHub() {
    $('#cfTitle').textContent = tr('Lepas PC ini dari hub?');
    $('#cfText').textContent = (S.local && S.local.sessions > 0 ? tr('PERHATIAN: PC ini sedang diremote. Yang meremote lewat internet tidak bisa menyambung lagi sesudah sesinya berakhir.') + ' ' : '')
      + tr('Sesudah ini PC ini hanya bisa diremote dari jaringan yang sama, dan hanya bisa menyambung ke PC di jaringan itu, sampai ada yang masuk akun di PC ini atau mengisi alamat hub di Pengaturan › Jaringan.');
    const b = $('#cfGo');
    b.textContent = tr('Lepas dari hub');
    b.classList.add('danger');
    st.confirm = async () => {
      const err = await saveSettings({ leaveHub: true });
      if (!err && S.local) { S.local.hubNoAcct = false; render(true); } // langsung ikut, tanpa menunggu muat ulang
      toast(err || tr('PC ini sudah lepas dari hub'));
    };
    openModal('#cfModal', '#cfModal [data-close]');
  }
  $('#goneLogin').onclick = () => openAuth('login');
  $('#goneLeave').onclick = $('#setHubLeave').onclick = leaveHub;
  function renderMe() {
    const L = S.local;
    setPill('#meState', meStatus(L));
    if (!L) return;
    $('#meName').textContent = L.name || tr('PC ini');
    $('#meId').textContent = fmtID(L.id);
    $('#meLive').hidden = !(L.sessions > 0);
    $('#meLiveSub').textContent = tr('{n} perangkat sedang mengendalikan PC ini', { n: L.sessions });
    $('#mePw').textContent = acctOnly() ? tr('Tidak dipakai') : st.showPw ? L.password : dots(L.password);
    setEye($('#pwToggle'), st.showPw);
    renderVerifyNote('#meVerifyNote');
    $('#meEnc').textContent = L.encoder || '—';
    const img = $('#meWall');
    if (!img.dataset.tried) { img.dataset.tried = '1'; img.onerror = () => img.removeAttribute('src'); img.src = localURL('/api/local/wallpaper?t=' + Date.now()); }
    if (document.activeElement !== $('#meAuto')) $('#meAuto').checked = !!L.autostart;
    renderNote(L.ffmpeg || {});
  }

  // ---------- mulai sesi ----------
  function renderStart() {
    const L = S.local;
    setPill('#stState', meStatus(L));
    if (L) {
      $('#stId').textContent = fmtID(L.id);
      $('#stPw').textContent = acctOnly() ? tr('Tidak dipakai') : st.showPw ? L.password : dots(L.password);
    }
    renderVerifyNote('#stVerifyNote');
    setEye($('#stPwToggle'), st.showPw);
    const list = devices();
    const rec = saved.filter((x) => x.last && !(L && x.id === L.id)).sort((a, b) => b.last - a.last).slice(0, 6);
    const box = $('#stRecent');
    box.innerHTML = '';
    for (const s of rec) {
      const d = list.find((x) => x.id === s.id) || { ...s, name: s.alias || s.name || '', on: false };
      const c = el('button', 'rc' + (d.on ? '' : ' off')); c.type = 'button';
      c.title = tr('Sambungkan ke {name} (ID {id})', { name: label(d), id: fmtID(d.id) });
      const nm = el('b', '', label(d));
      if (s.fav) nm.append(svgUse('i-star-f', 'ri-fav'));
      c.append(screenOf(d, 'start'), nm);
      if (!d.on) c.append(el('small', '', tr('Offline')));
      c.onclick = () => connectDev(d);
      box.append(c);
    }
    $('#stRecentBox').hidden = !rec.length;
  }

  function renderNote(f) {
    const note = $('#meNote');
    const key = JSON.stringify(f);
    if (note.dataset.k === key) return;
    note.dataset.k = key;
    note.innerHTML = '';
    note.className = 'note';
    note.hidden = f.state === 'ok';
    if (f.state === 'ok') return;
    if (f.state === 'downloading') {
      note.append(el('span', '', tr('Mengunduh komponen video… {pct}%', { pct: f.pct || 0 })));
      const bar = el('span', 'v-prog'); const i = el('i'); i.style.transform = 'scaleX(' + (f.pct || 0) / 100 + ')'; bar.append(i);
      note.append(bar);
      return;
    }
    if (f.state === 'error') note.classList.add('bad');
    note.append(el('span', '', f.state === 'error'
      ? tr('Gagal mengunduh komponen video ({err}). Coba lagi, atau taruh ffmpeg.exe di folder FarGrip.exe.', { err: trHost(f.err) })
      : tr('Komponen video (ffmpeg) belum ada, jadi PC ini belum bisa diremote.')));
    const b = el('button', '', f.state === 'error' ? tr('Coba lagi') : tr('Unduh (±110 MB)'));
    b.type = 'button';
    b.onclick = () => localPost('/api/local/ffmpeg').then(refresh);
    note.append(b);
  }

  // ---------- semua / favorit ----------
  function row(d, self) {
    const s = self ? {} : (savedOf(d.id) || {});
    const r = el('div', 'row-item' + (d.on ? '' : ' off'));
    const main = el('button', 'ri-main'); main.type = 'button';
    const nm = el('b', '', label(d));
    if (s.fav) nm.append(svgUse('i-star-f', 'ri-fav'));
    const sub = el('small');
    sub.append(el('span', 'code', fmtID(d.id)), el('span', '', self ? tr('PC ini') : where(d)));
    main.append(screenOf(d, 'all'), nm, sub);
    const open = self ? () => show('me') : () => select(d.id);
    main.onclick = (e) => { e.stopPropagation(); open(); };
    r.onclick = open;
    r.append(main);
    if (self) r.append(el('span', 'ri-act tag-off', ''));
    else if (!d.on && !canWake(d)) r.append(el('span', 'ri-act tag-off', tr('Offline')));
    else {
      const go = el('button', 'ri-act btn sm', d.on ? tr('Sambungkan') : trc('PC', 'Nyalakan')); go.type = 'button';
      go.setAttribute('aria-label', d.on ? tr('Sambungkan ke {name}', { name: label(d) }) : tr('Nyalakan {name}', { name: label(d) }));
      go.onclick = (e) => { e.stopPropagation(); if (canWake(d)) select(d.id); mainAct(d); };
      r.append(go);
    }
    const info = el('button', 'ri-ico'); info.type = 'button';
    info.title = tr('Detail perangkat');
    info.setAttribute('aria-label', tr('Detail {name}', { name: label(d) }));
    info.append(svgUse('i-info'));
    info.onclick = (e) => { e.stopPropagation(); if (self) show('me'); else openInfo(d); };
    r.append(info);
    return r;
  }

  function renderAll(list, fav) {
    $('#allTitle').textContent = fav ? tr('Perangkat Favorit') : tr('Semua Perangkat');
    const rows = fav ? list.filter((d) => (savedOf(d.id) || {}).fav) : list;
    const L = S.local, withMe = !fav && !!L && !guest();
    $('#allLogin').hidden = !guest();
    $('#vAll .add-dev').hidden = guest();
    const g = $('#allGrid');
    g.innerHTML = '';
    if (withMe) g.append(row({ id: L.id, name: L.name, on: true }, true));
    for (const d of rows) g.append(row(d));
    const n = rows.length + (withMe ? 1 : 0);
    $('#allCount').textContent = String(n);
    $('#allGrp').hidden = n === 0;
    $('#allEmpty').hidden = rows.length > 0;
    $('#allEmpty').textContent = guest()
      ? tr('Masuk akun untuk melihat daftar PC. Supaya PC lain muncul di sini dan bisa langsung disambung tanpa password, masuk dengan akun yang sama di PC itu juga. Tanpa akun, sambungkan lewat Mulai Sesi dengan ID dan password.')
      : fav
      ? tr('Belum ada favorit. Buka sebuah PC, klik ⋮ lalu "Jadikan favorit".')
      : WEB ? tr('Belum ada PC di akun ini. Pasang FarGrip di PC Windows kamu, lalu masuk dengan akun yang sama di sana.')
      : tr('Belum ada PC lain. PC yang menjalankan FarGrip di jaringan yang sama muncul di sini otomatis; PC lain bisa disambung lewat Mulai Sesi.');
  }

  // ---------- detail / ganti nama / hapus ----------
  function openInfo(d) {
    st.info = d;
    const s = savedOf(d.id) || {};
    $('#ifName').textContent = label(d);
    const box = $('#ifRows');
    box.innerHTML = '';
    const add = (k, v) => { const r = el('div', 'ib-row'); r.append(el('span', '', k), el('b', '', v)); box.append(r); };
    add(tr('ID'), fmtID(d.id));
    add(tr('Nama PC'), s.name || d.name || '—');
    add(tr('Status'), d.out ? OUT : d.on ? tr('Siap, lewat {via}', { via: viaText(d.via) }) : tr('Offline'));
    add(tr('Terakhir tersambung'), d.last ? ago(d.last) : tr('Belum pernah'));
    add(tr('Password'), !hasPw(s) ? tr('Tidak disimpan') : WEB ? tr('Tersimpan di perangkat ini') : tr('Tersimpan di PC ini (terenkripsi)'));
    $('#ifRemove').disabled = !savedOf(d.id) && !d.acct;
    openModal('#infoModal', '#ifRename');
  }
  function openRename(d) {
    st.rename = d;
    $('#rnInput').value = label(d).slice(0, 40);
    rnCount();
    openModal('#rnModal', '#rnInput');
    setTimeout(() => $('#rnInput').select(), 40);
  }
  function rnCount() { $('#rnCount').textContent = $('#rnInput').value.length + '/40'; }
  async function removeDev(d) {
    d = devices().find((x) => x.id === d.id) || d; // keadaannya bisa berganti selagi menunya terbuka
    const left = d.out || d.keyOld; // juga yang sedang mati: password akun sudah diganti sejak PC itu terakhir masuk akun
    if (d.acct) { // mesin akun: keluarkan dari akun di server (kalau tidak, muncul lagi dari daftar akun)
      // yang sudah keluar dari akun tidak kehilangan apa pun: langsung dihapus
      if (!left && !confirm([tr('{name} akan dikeluarkan dari akun FarGrip kamu, dan akun di PC itu ikut keluar. Kalau PC itu menerima ID + password, PC itu tetap bisa diremote dengan itu. Kalau hanya menerima perangkat di akun, PC itu tidak bisa diremote sampai ada yang masuk akun di sana. Lanjut?', { name: label(d) }), oldWarn(d.id)].filter(Boolean).join('\n\n'))) return;
      try {
        const r = await localPost('/api/local/account/devices', { id: d.id });
        if (r && r.error) throw new Error(r.error);
        if (r && r.loggedIn === false) throw new Error(tr('PC ini sudah tidak masuk akun'));
      } catch (e) { toast(tr('Gagal mengeluarkan dari akun: {err}', { err: e.message || e })); return; }
      st.acctDevs = st.acctDevs.filter((x) => x.id !== d.id);
    }
    const gone = savedOf(d.id);
    if (gone) store.splice(store.indexOf(gone), 1);
    saved = saved.filter((x) => x !== gone); persist();
    localStorage.removeItem(thumbKey(d.id));
    localStorage.removeItem(wallKey(d.id));
    localStorage.removeItem('bd.pc.' + d.id); // setelan sesinya (app.js pcSet)
    if (st.sel === d.id) st.sel = '';
    render(true);
    if (left) toast(tr('{name} sudah keluar dari akun, jadi cukup dihapus dari daftar', { name: label(d) })); // kunci akunnya tidak ada atau sudah tidak berlaku
    else if (d.noKey) toast(tr('{name} dikeluarkan dari akun. Password PC lain yang tersimpan di sana tidak ikut terhapus: kalau PC itu hilang, buat password baru di PC lainmu.', { name: label(d) }), null, null, 12000);
    else if (d.acct) { // kunci akunnya sama di semua PC dan baru berganti bersama password akun (acctkey.go)
      $('#rmTitle').textContent = tr('{name} dikeluarkan dari akun', { name: label(d) });
      $('#rmUnless').hidden = d.aOn || typeof d.keyOld === 'boolean'; // hub belum tahu kunci yang dipegang PC itu
      showOldWarn('#rmModal');
      rmGuards();
      openModal('#rmModal', '#rmGo');
    } else toast(tr('Dihapus dari daftar'));
  }
  // PC di akun dengan FarGrip versi lama lepas dari hub bawaan begitu akunnya dicabut (acctrevoke.go), jadi janji "ID +
  // password tetap bisa" tidak berlaku di sana. Tandanya: hub tidak punya kunci identitasnya (pub), jadi PC itu terakhir
  // mendaftar dengan versi lama, atau belum pernah mendaftar sejak hub diperbarui. Hub versi lama tidak punya kunci siapa pun.
  // id = hanya PC itu; '' = tidak ada yang perlu diperingatkan. Yang sudah keluar dari akun tidak terpengaruh lagi.
  const OLD_LOST = tr('PC dengan versi lama bisa tidak terjangkau lewat internet sesudah ini, walau menerima ID + password, sampai ada yang masuk akun lagi di sana. Pastikan FarGrip di sana sudah diperbarui dulu.');
  function oldWarn(id) {
    const list = st.acctDevs.filter((x) => (id ? x.id === id : !(S.local && x.id === S.local.id)) && !x.out && !x.keyOld);
    if (list.length && !st.acctDevs.some((x) => x.pub || typeof x.out === 'boolean')) return tr('Server FarGrip-mu masih versi lama, jadi versi FarGrip di PC lain tidak diketahui.') + ' ' + OLD_LOST;
    const all = devices(), old = list.filter((x) => !x.pub).map((x) => label(all.find((y) => y.id === x.id) || x));
    return old.length ? tr('Terakhir terlihat memakai FarGrip versi lama, atau belum terlihat sejak server diperbarui: {names}.', { names: listNames(old) }) + ' ' + OLD_LOST : '';
  }
  // blind = akunnya bukan yang sedang masuk di sini, jadi daftar PC-nya tidak diketahui
  function showOldWarn(sel, on = true, blind = false) {
    const p = $(sel + ' .old-pcs'), text = !on ? '' : blind ? OLD_LOST : oldWarn();
    p.hidden = !text; p.textContent = text;
  }
  // Kunci akun yang dipegang PC itu baru tidak berlaku sesudah password akunnya sungguh diganti, juga dari perangkat yang masuk lewat Google
  const newAcctPw = () => { if (acctOld()) openReset(); else openPw(st.acct.noPw ? 'first' : 'change'); };
  $('#rmGo').onclick = () => { closeModal('#rmModal'); newAcctPw(); };
  // Sebab sambungan gagal. Perangkat lain yang mengaku PC itu dijelaskan di dialog: toast hilang sebelum sempat dibaca, dan
  // ini satu-satunya tempat pemilik akun mengetahuinya.
  function sayFail(d, code, text) {
    if (code === 'acct-only' && st.acct.loggedIn && (acctBare() || d.noKey)) { // keduanya sudah masuk akun yang sama; yang kurang kuncinya
      toast(tr('{name} hanya menerima perangkat yang memegang password akun. Masukkan atau buat password itu di menu akun, di perangkat ini dan di PC itu.', { name: label(d) }), null, null, 10000);
      return;
    }
    if (code !== 'acct-other') { toast(text); return; }
    $('#imTitle').textContent = tr('Yang menjawab bukan {name}', { name: label(d) });
    openModal('#imModal', '#imGo');
  }
  $('#imGo').onclick = () => { closeModal('#imModal'); newAcctPw(); };

  // ---------- pengaturan ----------
  // nilai dari /api/local/settings; null = layanan lokal tidak menjawab
  // Jawaban yang lambat tetap dipakai. Selama itu yang tampil isi yang terakhir; tanpa itu halamannya menulis bahwa layanannya
  // tidak menjawab.
  const CFG_WAIT = 60000;
  const cfgQ = repeated(async (newest) => {
    const saves = st.cfgSaves;
    let cfg = null;
    try {
      const r = await localGet('/api/local/settings', CFG_WAIT);
      if (r.ok) cfg = r.body;
    } catch (e) { if (e.name === 'AbortError') return; }
    if (st.cfgSaves !== saves || !newest()) return; // ada yang disimpan sementara itu: jawaban simpannya lebih baru
    tookCfg(cfg);
  });
  const loadSettings = () => cfgQ.ask();
  function tookCfg(cfg) {
    st.cfg = cfg;
    // letak folder unduhannya masih dicari (lateDir di latedir.go): ditanyakan lagi selama halamannya terbuka
    if (cfg && cfg.fileDirWait && !st.cfgT) st.cfgT = setTimeout(() => { st.cfgT = 0; if (st.view === 'set') loadSettings(); }, 3000);
    render(true);
    renderDiag();
  }
  // simpan sebagian pengaturan; mengembalikan pesan galat ('' = berhasil)
  async function saveSettings(patch) {
    let r;
    try { r = await localPost('/api/local/settings', patch); } catch { r = { error: tr('Layanan lokal FarGrip tidak menjawab') }; }
    if (!r || r.error) { render(true); return (r && r.error) || tr('Gagal menyimpan'); }
    st.cfgSaves++;
    tookCfg(r);
    return '';
  }

  // ---------- data diagnostik & Lapor bug / saran (feedback.js) ----------
  // izin ditanya sekali (pemberitahuan di dasbor) sampai dijawab; setelah itu di Pengaturan › Umum
  function renderDiag() {
    const c = st.cfg;
    $('#diagBanner').hidden = !c || c.diag !== '' || typeof c.diag !== 'string';
  }
  async function setDiag(on) {
    const err = await saveSettings({ diag: on ? 'on' : 'off' });
    toast(err || (on ? tr('Terima kasih! Data diagnostik akan dikirim otomatis') : tr('Data diagnostik tidak dikirim')));
    return err;
  }
  // dialog "Data diagnostik": apa yang dikirim, dan yang sedang menunggu dikirim; ask = tombol Izinkan / Jangan
  async function openDiag(ask) {
    $('#diagAsk').hidden = !ask;
    $('#diagClose').hidden = !!ask;
    $('#diagQueue').hidden = true;
    $('#diagQueueText').textContent = tr('Memuat…');
    openModal('#diagModal', ask ? '#diagYes' : '#diagModal [data-close]');
    let d = null;
    try { const r = await localFetch('/api/local/diag', { cache: 'no-store' }); if (r.ok) d = await r.json(); } catch { /* */ }
    $('#diagHub').textContent = (d && d.hub) || (st.cfg && st.cfg.hub) || tr('hub FarGrip');
    const ev = (d && d.events) || [];
    $('#diagQueueText').textContent = ev.length ? tr('{n} data menunggu dikirim:', { n: ev.length }) : tr('Belum ada data yang menunggu dikirim.');
    $('#diagQueue').hidden = !ev.length;
    $('#diagQueue').textContent = ev.map((e) => JSON.stringify(e)).join('\n');
  }
  $('#diagBannerYes').onclick = () => setDiag(true);
  $('#keyBanner').hidden = !(WEB && BRAVE_BLOCKS);
  $('#keyBannerLater').onclick = () => { $('#keyBanner').hidden = true; };
  $('#diagBannerNo').onclick = () => setDiag(false);
  $('#diagBannerMore').onclick = () => openDiag(true);
  $('#diagYes').onclick = async () => { if (!(await setDiag(true))) closeModal('#diagModal'); };
  $('#diagNo').onclick = async () => { if (!(await setDiag(false))) closeModal('#diagModal'); };
  const openReport = () => bdFeedback.open({ from: 'dasbor' });
  const sysKeysOn = () => localStorage.getItem('bd.syskeys') !== '0';
  // TURN ditampilkan tanpa user|password
  function turnText(t) {
    if (!t) return tr('Tidak dipakai. Perantara saat koneksi langsung gagal (beda jaringan, NAT ketat).');
    const i = t.indexOf('|');
    return i < 0 ? t : tr('{addr}, dengan login', { addr: t.slice(0, i) });
  }

  function renderSet() {
    const L = S.local, c = st.cfg;
    $$('#vSet .tab').forEach((t) => {
      const on = t.dataset.tab === st.setTab;
      t.classList.toggle('on', on);
      t.setAttribute('aria-selected', String(on));
      t.tabIndex = on ? 0 : -1;
    });
    $$('#vSet [data-pane]').forEach((p) => { p.hidden = p.dataset.pane !== st.setTab; });
    $('#setRestart').hidden = !(c && c.restart);
    $('#setDown').hidden = !!(L && c);
    $('#setAuto').disabled = !L;
    if (L) {
      if (document.activeElement !== $('#setAuto')) $('#setAuto').checked = !!L.autostart;
      $('#setPw').textContent = st.showPw ? L.password : dots(L.password);
      $('#setPort').textContent = String(L.port || '—');
      const urls = L.urls || [], box = $('#setUrls'), k = urls.join('\n');
      if (box.dataset.k !== k) {
        box.dataset.k = k;
        box.innerHTML = '';
        for (const u of urls) {
          const r = el('div', 'set-row nest url');
          const b = el('button', 'btn sm', tr('Salin')); b.type = 'button';
          b.onclick = () => copyText(u);
          r.append(el('code', '', u), b);
          box.append(r);
        }
        if (!urls.length) box.append(el('div', 'set-row nest url', tr('Belum ada alamat jaringan.')));
      }
    }
    setEye($('#setPwToggle'), st.showPw);
    $$('#vSet [data-cfg]').forEach((x) => { x.disabled = !c; });
    $('#setDirPick').hidden = !APP; // dialog pilih folder hanya ada di aplikasi
    if (c) {
      $('#setAwake').checked = !!c.keepAwake;
      $('#setAwayLock').checked = c.awayLock !== false;
      $('#setClose').value = c.closeQuit ? 'quit' : 'hide';
      $('#setCloseDesc').textContent = c.closeQuit
        ? tr('Tombol × menutup FarGrip. PC ini tidak bisa diremote sampai dibuka lagi.')
        : tr('Tombol × menyembunyikan FarGrip ke tray. PC ini tetap bisa diremote.');
      $('#setDirPath').textContent = c.fileDir || (c.fileDirWait ? tr('Sedang dicari…') : '—');
      $('#setDirReset').hidden = !c.fileDirCustom;
      $('#setAllow').checked = c.allowRemote !== false;
      $('#setAcct').checked = c.allowAcct !== false;
      $('#setRotate').value = c.rotatePassword ? '1' : '0';
      $('#setVerify').value = c.verify || '';
      $('#setDelAcct').disabled = !st.acct.loggedIn;
      $('#setGoogleCard').hidden = !st.acct.google;
      $('#setGoogleDesc').textContent = st.acct.noPw ? tr('Tersambung. Sekarang ini satu-satunya cara masuk ke akunmu. Untuk memutusnya, buat password akun dulu di menu akun.')
        : tr('Tersambung. Kamu bisa masuk ke {email} dengan Google atau dengan password akun.', { email: st.acct.email });
      $('#setGoogleCut').hidden = !!st.acct.noPw;
      $('#setDelDesc').textContent = st.acct.loggedIn ? tr('Hapus akun {email} beserta daftar PC-nya dari server.', { email: st.acct.email }) : tr('Masuk akun dulu untuk menghapusnya.');
      $('#setFiles').checked = c.allowFiles !== false;
      $('#setLock').checked = !!c.lockOnDisconnect;
      $('#setPrivBlock').checked = c.privacyBlock !== false;
      $('#setHubVal').textContent = c.hub || (hubNoAcct() ? tr('Hub bawaan FarGrip, tanpa akun.') : st.acct.loggedIn && L && L.hub ? tr('Hub bawaan FarGrip, lewat akun kamu.') : tr('Tidak dipakai. Isi alamat hub di VPS supaya PC ini bisa diremote lewat internet.'));
      $('#setTurnVal').textContent = turnText(c.turn);
      $('#setProxyVal').textContent = c.proxy || tr('Tidak dipakai. Hub, akun, dan unduhan tersambung langsung.');
      $('#setWake').checked = !!c.wakeOnLan;
      $('#setWake').disabled = !st.acct.loggedIn;
      $('#setRelay').checked = c.wakeRelay !== false;
      $('#setRelay').disabled = !st.acct.loggedIn;
      $('#setRelayOld').hidden = !acctOld();
      $('#setRelayBare').hidden = !acctBare();
      renderGuards();
      renderPrepRow();
      $('#setAutoUpd').checked = !!c.autoUpdate;
      $('#setDiag').checked = c.diag === 'on';
      $('#setDrop').checked = !!c.dropZone;
      $('#setClip').checked = !!c.clipInvite;
      $('#setVer').textContent = tr('Versi sekarang: {v}.', { v: c.version || '—' });
    }
    const n = saved.filter(hasPw).length;
    $('#setSavedDesc').textContent = n
      ? tr('{n} PC lain menyimpan password di PC ini, jadi bisa disambung tanpa mengetik ulang.', { n })
      : tr('Belum ada password PC lain yang disimpan.');
    $('#setForget').disabled = !n;
    $('#setSysKeys').checked = sysKeysOn();
    themeUI();
    renderLocalKeys();
    renderHotkeys();
  }

  // layanan SYSTEM untuk layar kunci / UAC / login
  async function loadSvc() {
    let s = null;
    try { const r = await localGet('/api/local/service'); if (r.ok) s = r.body; } catch { /* */ }
    st.svc = s; renderSvc();
    return s;
  }
  // Layanan FarGrip (layar kunci, UAC, jendela Administrator, akses setelah restart) selalu dipakai,
  // tanpa setelan. Bila belum terpasang / tidak jalan / versi lain, dasbor menawarkan pasang sekali (izin Administrator).
  function renderSvc() {
    const s = st.svc, b = $('#svcBanner'), go = $('#svcBannerGo');
    let text = '', act = '';
    if (s && !st.svcBusy) {
      if (!s.installed) {
        text = tr('Pasang layanan FarGrip sekali di PC ini supaya layar kunci, UAC, jendela Administrator (mis. Task Manager), dan PC ini setelah restart bisa dikendalikan dari jauh.');
        act = tr('Pasang');
      } else if (s.stale) {
        text = tr('FarGrip dan layanannya di PC ini beda versi, jadi layar kunci, UAC, dan jendela Administrator belum bisa dikendalikan dari jauh. Mulai ulang FarGrip; kalau pemberitahuan ini masih ada, perbarui layanannya.');
        act = tr('Perbarui layanan');
      } else if (!s.running) {
        text = tr('Layanan FarGrip terpasang tapi tidak berjalan. Mulai ulang PC ini, atau pasang ulang layanannya.');
        act = tr('Pasang ulang');
      } else if (s.damaged) {
        text = tr('Berkas layanan FarGrip di PC ini rusak, mis. karena listrik mati, jadi pemilik dan password di dalamnya tidak terbaca. Selagi FarGrip tertutup, mis. setelah restart, PC ini tidak bisa diremote. Pasang ulang sekali supaya kamu tercatat sebagai pemiliknya.');
        act = tr('Pasang ulang');
      } else if (s.noOwner) {
        text = tr('Layanan FarGrip di PC ini belum punya pemilik, jadi password dan izin yang kamu ubah tidak sampai ke sana. Selagi FarGrip tertutup, mis. setelah restart, PC ini tidak bisa diremote, atau layar login-nya masih menerima password yang lama. Pasang ulang sekali supaya kamu tercatat sebagai pemiliknya.');
        act = tr('Pasang ulang');
      } else if (s.otherOwner) {
        text = tr('Layanan FarGrip di PC ini dipegang pengguna Windows lain: saat PC ini restart / belum login, ID, password, dan akun miliknya yang dipakai, bukan milikmu. Administrator PC ini bisa memindahkannya ke akunmu lewat Command Prompt (sebagai Administrator): {cmd}. Kalau FarGrip dipasang lewat installer, menghapusnya lalu memasangnya lagi selagi kamu yang masuk ke Windows juga bisa.', { cmd: s.ownerCmd });
      }
    }
    b.hidden = !text || (!!act && st.svcLater);
    $('#svcBannerText').textContent = text;
    go.hidden = !act;
    go.textContent = act || tr('Pasang');
    $('#svcBannerLater').hidden = !act;
  }
  // Pasang layanan: proses Administrator melaporkan tahapnya (mis. mengunduh ffmpeg ±100 MB), jadi selama
  // masih ada kemajuan halaman ini terus menunggu dan menampilkannya, alih-alih menyerah setelah ~40 detik.
  async function svcDo(action) {
    const was = (st.svc || {}).pid; // nomor proses layanannya sebelum diminta
    toast(tr('Menunggu izin Administrator di PC ini…'), null, null, 8000);
    let r;
    try { r = await localPost('/api/local/service', { action }); } catch { r = { error: tr('Layanan lokal tidak menjawab') }; }
    if (r.error) { toast(r.error); return; }
    let t0 = Date.now(), pid = was, prog = '', progAt = 0;
    for (;;) {
      await new Promise((x) => setTimeout(x, 1500));
      const s = await loadSvc();
      // pemilik yang belum tercatat baru ketahuan dari sinkron pertama ke proses yang baru, paling lama ±20 detik sesudah ia mulai
      if (s && s.pid !== pid) { pid = s.pid; t0 = Math.max(t0, Date.now() - 15000); }
      if (s && s.result) {
        if (s.result !== 'ok') toast(tr('Gagal: {err}', { err: trHost(s.result.replace(/^gagal: /, '')) }), null, null, 8000);
        else toast(action === 'install' ? tr('Layanan terpasang') : tr('Layanan dihapus'));
        return;
      }
      if (s && s.progress) {
        if (s.progress !== prog) { prog = s.progress; progAt = Date.now(); toast(trHost(prog), null, null, 60000); }
        if (Date.now() - progAt > 180000) { toast(tr('Pemasangan tidak bergerak lagi sejak: {tahap}', { tahap: trHost(prog) }), null, null, 8000); return; }
        continue;
      }
      if (Date.now() - t0 > 40000) { // kabarnya tidak pernah ada bila folder log layanan sedang ditahan program lain
        // proses layanan yang sama = tidak ada yang dipasang, walau tanda lainnya berganti
        if (s && (action === 'install' ? s.installed && s.running && !s.stale && !s.noOwner && !s.damaged && s.pid !== was : !s.installed)) toast(action === 'install' ? tr('Layanan terpasang') : tr('Layanan dihapus'));
        else toast(tr('Belum ada hasil. Tunggu beberapa menit; kalau pemberitahuan layanan di dasbor masih ada, coba lagi.'), null, null, 8000);
        return;
      }
    }
  }
  $('#svcBannerGo').onclick = () => {
    const s = st.svc || {};
    $('#cfTitle').textContent = s.installed ? tr('Pasang ulang layanan FarGrip?') : tr('Pasang layanan FarGrip?');
    const remoted = S.local && S.local.sessions > 0;
    $('#cfText').textContent = (remoted
      ? tr('PERHATIAN: PC ini sedang diremote. Jendela izin Administrator akan muncul di layar aman yang TIDAK terlihat dari jauh, jadi harus diklik langsung di PC ini. Kalau tidak ada orang di depan PC ini, batalkan.') + ' '
      : '') + tr('Layanan berjalan sebagai SYSTEM supaya FarGrip bisa mengendalikan layar kunci, UAC, dan jendela Administrator, dan PC ini tetap bisa diremote setelah restart. Salinan FarGrip dan ffmpeg ditaruh di Program Files. Windows akan meminta izin Administrator.');
    const b = $('#cfGo');
    b.textContent = s.installed ? tr('Pasang ulang') : tr('Pasang');
    b.classList.remove('danger');
    st.confirm = async () => {
      st.svcBusy = true; renderSvc();
      try { await svcDo('install'); } finally { st.svcBusy = false; loadSvc(); }
    };
    openModal('#cfModal', '#cfModal [data-close]');
  };
  $('#svcBannerLater').onclick = () => { st.svcLater = true; renderSvc(); };

  // daftar tombol fungsi (HOTKEYS dari app.js); st.hkRec = aksi yang sedang menunggu kombinasi baru
  // urutan daftar
  const HK_ROWS = ['game', 'prevScr', 'nextScr', 'full', 'cc', 'sound', 'boss', 'cad', 'priv', 'lock', 'file', 'fetch',
    'quit', 'stats', 'view', 'kbdHP'];
  function renderHotkeys() {
    const box = $('#hkList'), map = hkMap();
    if (!box.children.length) {
      for (const x of HK_ROWS) {
        const h = HOTKEYS.find((k) => k.id === x);
        if (!h) {
          const r = el('div', 'set-row nest');
          const n = el('span', 'key-name', x);
          n.append(el('span', 'soon', tr('Belum dibikin')));
          const b = el('button', 'ico');
          b.type = 'button'; b.disabled = true; b.setAttribute('aria-label', tr('Ubah tombol: {name}', { name: x }));
          b.innerHTML = '<svg><use href="#i-edit"/></svg>';
          r.append(n, el('span', 'keys'), b);
          box.append(r);
          continue;
        }
        const r = el('div', 'set-row nest');
        r.dataset.hk = h.id;
        const b = el('button', 'ico hk-edit');
        b.type = 'button'; b.title = tr('Ubah tombol'); b.setAttribute('aria-label', tr('Ubah tombol: {name}', { name: h.name }));
        b.innerHTML = '<svg><use href="#i-edit"/></svg>';
        b.onclick = () => { st.hkRec = st.hkRec === h.id ? '' : h.id; st.hkMsg = ''; renderHotkeys(); };
        r.append(el('span', 'key-name', h.name), el('span', 'keys'), b);
        box.append(r);
      }
    }
    for (const r of box.children) {
      const id = r.dataset.hk;
      if (!id) continue;
      const rec = st.hkRec === id, keys = r.querySelector('.keys');
      r.classList.toggle('rec', rec);
      r.querySelector('.hk-edit').classList.toggle('on', rec);
      r.querySelector('.hk-edit').setAttribute('aria-pressed', String(rec));
      keys.innerHTML = '';
      if (rec) keys.append(el('span', 'hk-hint', st.hkMsg || tr('Tekan kombinasi baru. Esc membatalkan, Backspace mengosongkan.')));
      else for (const k of hkParts(map[id])) keys.append(el('kbd', '', k));
    }
    $('#hkReset').disabled = !localStorage.getItem('bd.hotkeys');
  }
  function stopRec() { if (st.hkRec) { st.hkRec = ''; st.hkMsg = ''; renderHotkeys(); } }

  // tombol yang tetap di PC ini (lkList/lkCombo dari app.js)
  function renderLocalKeys() {
    const box = $('#lkList'), l = lkList();
    box.innerHTML = '';
    if (st.lkRec) {
      const r = el('div', 'set-row nest rec');
      r.append(el('span', 'key-name', tr('Tekan kombinasinya')), el('span', 'hk-hint', st.lkMsg || tr('Esc batal')));
      box.append(r);
    }
    if (!l.length && !st.lkRec) { const r = el('div', 'set-row nest'); r.append(el('span', 'key-name muted', tr('Belum ada tombol'))); box.append(r); }
    for (const c of l) {
      const r = el('div', 'set-row nest'), keys = el('span', 'keys');
      for (const k of hkParts(c)) keys.append(el('kbd', '', k));
      const b = el('button', 'ico');
      b.type = 'button'; b.title = tr('Hapus dari daftar'); b.setAttribute('aria-label', tr('Hapus {tombol}', { tombol: hkParts(c).join('+') }));
      b.innerHTML = '<svg><use href="#i-x"/></svg>';
      b.onclick = () => { lkSave(lkList().filter((x) => x !== c)); renderLocalKeys(); };
      r.append(el('span', 'key-name', ''), keys, b);
      box.append(r);
    }
  }
  function lkAdd(c) {
    const l = lkList();
    if (!c || l.includes(c)) { toast(tr('Sudah ada di daftar')); return; }
    l.push(c); lkSave(l); renderLocalKeys();
    toast(tr('{tombol} tetap di PC ini mulai sesi berikutnya', { tombol: hkParts(c).join('+') }));
  }

  // ---------- akun FarGrip ----------
  const ACCT_WAIT = 3000; // ms; sesudah ini dasbor terbuka walau keadaan akunnya belum terbaca. Jawaban yang menyusul tetap dipakai
  async function loadAcct(check) {
    const late = st.acctKnown || st.acctTried ? 0 : setTimeout(() => { if (!st.acctKnown) { st.acctTried = true; render(true); } }, ACCT_WAIT);
    try {
      const r = await localGet('/api/local/account' + (check ? '?check=1' : ''), check ? HUB_WAIT : LOCAL_WAIT);
      if (r.ok && r.body) setAcct(r.body); else throw new Error();
    } catch { // layanan lokal belum siap: dianggap tamu, lalu dicoba lagi
      if (!st.acctKnown) { st.acctTried = true; setTimeout(() => loadAcct().then(loadAcctDevs), 1500); }
    }
    clearTimeout(late);
    render(true);
  }
  // PC ini masuk sejak versi lama dan belum punya kunci akun. Di hub, akunnya masih bentuk lama: password yang benar pun
  // ditolak, juga untuk masuk ulang. Jalannya password baru lewat kode email, tanpa keluar dari akun dulu.
  function acctOld() { return !!st.acct.loggedIn && st.acct.hasKey === false && !st.acct.bare; }
  // Masuk lewat Google: kunci akunnya memang belum pernah ada di sini, sampai password akunnya dimasukkan (atau dibuat, noPw)
  function acctBare() { return !!st.acct.loggedIn && !st.acct.hasKey && !!st.acct.bare; }
  const acctNoKey = () => acctOld() || acctBare(); // tidak bisa membuka PC di akun tanpa password PC itu, dan tidak bisa ikut menyalakan PC
  function renderAcct() {
    const a = st.acct, on = !!a.loggedIn, old = acctOld();
    const name = on ? a.email.split('@')[0] : tr('Masuk / Daftar');
    $('#acctName').textContent = name;
    $('#acctSub').textContent = old ? tr('Buat password akun baru') : on ? a.email : tr('Akun FarGrip');
    $('#acctPwText').textContent = old ? tr('Buat password akun baru') : a.noPw ? tr('Buat password akun') : acctBare() ? tr('Masukkan password akun') : tr('Ganti password');
    $('#acctCut').hidden = !a.google || !!a.noPw;
    $('#acctDel').hidden = !a.google;
    $('#acctEmail').textContent = a.email || '—';
    const av = $('#acctAv');
    av.classList.toggle('on', on);
    av.innerHTML = on ? '' : '<svg><use href="#i-user"/></svg>';
    if (on) av.textContent = (a.email[0] || '?').toUpperCase();
    $('#acctChev').innerHTML = '<use href="#i-down"/>';
    $('#sideAcct').classList.toggle('warn', old);
    $('#sideAcct').title = old ? tr('Buat password akun baru supaya bisa tersambung tanpa password') : on ? tr('Akun saya, {email}', { email: a.email }) : tr('Masuk atau daftar akun FarGrip');
  }
  function authMode(m) {
    // Daftar dan Lupa password meminta password baru di kolom yang sama. Yang tadi diketik untuk masuk (mungkin baru saja
    // ditolak) tidak ikut: titik-titiknya menutupi tulisan "Password baru", jadi password lama mudah terpakai lagi. Kode
    // dari permintaan sebelumnya juga sudah tidak berlaku.
    if (m !== 'login' && m !== st.authMode) { $('#authPw').value = ''; $('#authPw2').value = ''; $('#authCode').value = ''; }
    if (m !== 'forgot') fgDrop();
    st.authMode = m;
    const reg = m === 'register', fg = m === 'forgot', F = st.fg, mail = fg && F.step === 'mail', code = fg && F.step === 'code', fresh = fg && F.step === 'new', old = mail && acctOld();
    const G = st.google || {}, wait = m === 'wait', make = m === 'new', link = m === 'link', trip = wait || make || link; // langkah Google (googleStep)
    $$('#authModal [data-auth]').forEach((t) => {
      t.classList.toggle('on', t.dataset.auth === m);
      t.setAttribute('aria-selected', String(t.dataset.auth === m));
    });
    $('#authModal .auth-tabs').hidden = WEB || !!st.acct.loggedIn || trip || code || fresh; // loggedIn: password baru dari akun yang sedang masuk (openReset)
    $('#authOther').hidden = !WEB || !(reg || m === 'login'); // di situs hub dan di HP bukan tab, cukup satu baris di bawah
    $('#authNoAcct').hidden = HP || !(reg || m === 'login');
    $('#authOtherText').textContent = reg ? tr('Sudah punya akun?') : tr('Belum punya akun?');
    $('#authOtherGo').textContent = reg ? tr('Masuk') : tr('Daftar');
    $('#authSub').hidden = WEB && m === 'login';
    $('#authTitle').textContent = wait ? (st.acct.loggedIn ? tr('Pastikan ini kamu') : tr('Masuk dengan Google')) : make ? tr('Buat akun FarGrip?') : link ? tr('Sambungkan Google') : old ? tr('Buat password akun baru') : mail ? tr('Lupa password') : code ? tr('Masukkan kode dari email') : fresh ? tr('Buat password baru') : reg ? tr('Buat akun FarGrip') : tr('Masuk ke FarGrip');
    $('#authSub').textContent = wait
      ? (G.code ? tr('Lanjutkan di browser yang baru terbuka. Sebelum menyetujui, pastikan kode di sana sama dengan ini:') : G.back ? tr('Menyelesaikan masuk dengan Google…') : tr('Membuka halaman Google…'))
      : make ? tr('Belum ada akun FarGrip untuk {email}. Akunnya dibuat tanpa password akun: PC lain dibuka dengan password PC itu, yang bisa diingat di perangkat ini.', { email: G.email })
      : link ? tr('{email} sudah punya akun FarGrip. Masukkan password akunnya sekali. Sesudah itu kamu bisa masuk dengan Google.', { email: G.email })
      : code ? (F.twice ? tr('Kode baru sudah dikirim ke {email}, kalau alamat itu terdaftar. Kode sebelumnya tidak berlaku lagi.', { email: F.email }) : tr('Kode 6 angka sudah dikirim ke {email}, kalau alamat itu terdaftar. Periksa juga folder Spam.', { email: F.email }))
      : fresh ? tr('Untuk akun {email}, minimal 12 karakter.', { email: F.email })
      : mail
      ? (old ? tr('Akun ini dibuat di FarGrip versi lama. Dengan password baru (yang belum pernah kamu pakai), PC di akun ini bisa saling tersambung tanpa password. Kode untuk membuatnya dikirim ke email ini.')
          : tr('Isi email akun kamu. Kode untuk mengganti password akan dikirim ke sana.'))
      : reg ? tr('Satu akun untuk semua PC kamu. Password minimal 12 karakter: password ini membuka semua PC di akun kamu.') : tr('Masuk dengan akun FarGrip kamu.');
    $('#authNote').hidden = !fresh;
    $('#authNote').textContent = tr('Setelah password diganti, PC lain di akun ini keluar dari akun.') + ' ' + OTHERS_HOW;
    showOldWarn('#authModal', fresh, !st.acct.loggedIn || $('#authEmail').value.trim().toLowerCase() !== String(st.acct.email).toLowerCase());
    $('#authGCode').hidden = !(wait && G.code);
    $('#authGCode').textContent = G.code || '';
    $('#authG').hidden = trip || fg || !st.googleOn;
    $('#authEmail').hidden = trip || code || fresh;
    $('#authKeepRow').hidden = trip || mail || code;
    $('#authPw').hidden = wait || make || mail || code;
    $('#authPwLab').textContent = fg ? tr('Password baru') : link ? tr('Password akun') : tr('Password');
    $('#authCode').hidden = !code;
    $('#authPw2').hidden = !(reg || fresh);
    $('#authRules').hidden = !((reg || make) && rulesApply());
    $('#authPw').autocomplete = reg || fg ? 'new-password' : 'current-password';
    $('#authGo').hidden = wait && !G.code; // situs hub: halamannya sedang pindah sendiri
    $('#authBack').hidden = trip ? !WEB : WEB ? !fg : !(code || fresh); // di sana juga tidak ada tab atau Batal untuk kembali
    $('#authGo').textContent = wait ? tr('Buka lagi di browser') : make ? tr('Buat akun') : link ? tr('Sambungkan') : mail ? tr('Kirim kode') : code ? tr('Lanjut') : fresh ? tr('Ganti password') : reg ? tr('Daftar') : tr('Masuk');
    $('#authForgot').hidden = m !== 'login' && !link;
    $('#authAgain').hidden = !code;
    if (code) againTick();
    $('#authErr').textContent = '';
    $('#authPwErr').hidden = true;
  }
  function openAuth(m) {
    googleStop(); // yang ditunggu di browser ditinggalkan
    st.fg = fgNew();
    googleSeen();
    authMode(m || 'login');
    $('#authPw').value = ''; $('#authPw2').value = ''; $('#authCode').value = '';
    showAuth('#authEmail');
  }

  // ---------- masuk dengan Google ----------
  // Yang menjalankannya layanan lokal (googleapp.go), atau webhub.js di browser. Di sini hanya langkahnya di layar:
  //   wait  orangnya di browser (aplikasi Windows dan Android), atau halaman ini sedang pindah ke Google (situs hub)
  //   new   belum ada akun FarGrip untuk akun Google itu
  //   link  emailnya sudah punya akun FarGrip: password akunnya sekali
  //   sure  pemilik akun yang sedang masuk sudah dipastikan: lanjut ke st.gNext ('first' = password pertama, 'delete' = hapus akun)
  // gRun naik tiap kali permintaan dimulai atau ditinggalkan, supaya jawaban yang terlambat tidak membuka dialognya lagi. st.gTrip = ada
  // permintaan yang dibatalkan bila dialognya ditinggalkan, juga selagi hub baru ditanya.
  let gTimer = 0, gRun = 0;
  const gDo = async (action, more) => { try { return await localPost('/api/local/account', { action, ...more }); } catch { return { error: tr('Layanan lokal FarGrip tidak menjawab') }; } };
  // tombolnya hanya ada di hub yang menerima Google; jawaban terakhir langsung dipakai, supaya formnya tidak bergeser
  function googleSeen() {
    st.googleOn = localStorage.getItem('bd.googleOn') === '1';
    localGet('/api/local/account?google=1', HUB_WAIT).then((r) => {
      const on = r.ok && r.body ? r.body.googleOn : undefined;
      if (typeof on !== 'boolean') { setTimeout(() => { if (!$('#authModal').hidden) googleSeen(); }, 5000); return; } // hub belum menjawab
      localStorage.setItem('bd.googleOn', on ? '1' : '0');
      if (on === st.googleOn) return;
      st.googleOn = on;
      $('#authG').hidden = !on || (st.authMode !== 'login' && st.authMode !== 'register');
    }).catch(() => { /* hub tidak terjangkau: seperti terakhir diketahui */ });
  }
  async function googleGo(more) {
    const run = ++gRun;
    st.gNext = (more && more.next) || '';
    st.gTrip = true;
    $('#authGoogle').disabled = true;
    const r = await gDo('google', { lang: bdLang.lang, ...more });
    $('#authGoogle').disabled = false;
    if (run !== gRun) return '';
    if (!r || r.error) { st.gTrip = false; return (r && r.error) || tr('Gagal'); }
    googleStep(r);
    return '';
  }
  function googleWatch(on) {
    clearInterval(gTimer);
    if (on) gTimer = setInterval(async () => { const r = await gDo('google-state'); if (gTimer && r && (r.step || !r.error)) googleStep(r); }, 1000); // galat tanpa step: layanannya sedang tidak menjawab
    else gTimer = 0;
  }
  // r = keadaannya sekarang, dari mana pun datangnya
  function googleStep(r) {
    const step = (r && r.step) || '', open = !$('#authModal').hidden, same = open && st.authMode === step;
    st.gTrip = ['wait', 'busy', 'new', 'link', 'sure'].includes(step);
    if (step === 'wait' || step === 'busy') { // layarnya tidak berubah selagi ditunggu
      st.google = r;
      if (!open || st.authMode !== 'wait') { authMode('wait'); if (!open) showAuth('#authGo'); }
      if (!gTimer) googleWatch(true);
      return;
    }
    googleWatch(false);
    if (step === 'done') { signedIn(r, r.fresh); return; }
    if (step === 'sure') {
      if (open) hideAuth();
      openPw(r.next || st.gNext || 'first', true);
      return;
    }
    if ((step === 'new' || step === 'link') && !same) {
      if (step === 'link' && r.noPw) { // akun itu dibuat dengan akun Google lain, jadi tidak ada password yang bisa diketik
        st.fg = fgNew(); authMode('forgot'); $('#authEmail').value = r.email;
        $('#authSub').textContent = tr('{email} sudah punya akun FarGrip yang memakai akun Google lain. Untuk memakainya di sini, buat password akun lewat kode yang dikirim ke email itu.', { email: r.email });
      } else { st.google = r; authMode(step); $('#authPw').value = ''; }
      const at = step === 'link' && !r.noPw ? '#authPw' : '#authGo';
      if (open) $(at).focus(); else showAuth(at);
      return;
    }
    if (same) return;
    if (step === 'fail' || (open && st.authMode === 'wait')) { // gagal, atau dibatalkan dari tempat lain
      if (st.acct.loggedIn) { if (open) hideAuth(); if (r.error) toast(r.error, null, null, 8000); return; }
      authMode('login');
      if (!open) showAuth('#authEmail');
      $('#authErr').textContent = r.error || '';
    }
  }
  function googleStop() {
    gRun++;
    googleWatch(false);
    if (st.gTrip) gDo('google-stop');
    st.gTrip = false;
  }
  // Situs hub: halaman penuh, bukan dialog di atas halaman lain. Di PC layar sambutannya menemani di kiri (sambut.js). Di HP papan ketiknya menunggu sampai kolomnya disentuh,
  // supaya tombol Google dan sisa formnya tidak langsung tertutup.
  function showAuth(focus) {
    if (WEB && !HP) Hello.open(); else Hello.close();
    openModal('#authModal', HP && focus === '#authEmail' ? '#authTitle' : focus);
    if (WEB) $('#authModal').classList.add('page');
  }
  function hideAuth() { $('#authModal').hidden = true; $('#authModal').classList.remove('page'); if (!HP) Hello.close(); st.authMode = 'login'; fgDrop(); } // tanpa membatalkan apa pun
  $('#authGoogle').onclick = async () => {
    const bad = await googleGo({ create: st.authMode === 'register' ? '1' : '' }); // di Daftar aturannya sudah tampil: tidak ditanya lagi
    if (bad) $('#authErr').textContent = bad;
  };
  $('#authBack').onclick = () => goBack() || stepBack();
  // masuk berhasil, lewat jalan mana pun
  function signedIn(r, fresh) {
    gRun++; st.gTrip = false; // permintaan Google yang masih berjalan sudah ditinggalkan layanannya sendiri
    setAcct(r);
    loadAcctDevs();
    uploadWallpaper(4);
    $('#authPw').value = ''; $('#authPw2').value = '';
    hideAuth();
    settle();
    render(true);
    toast(fresh ? tr('Akun dibuat. Kamu sudah masuk sebagai {email}', { email: r.email }) : tr('Masuk sebagai {email}', { email: r.email }));
  }

  $('#sideAcct').onclick = (e) => {
    e.stopPropagation();
    if (!st.acct.loggedIn) { openAuth('login'); return; }
    togglePop('#acctMenu');
    waysAgain();
  };
  // cara masuk akunnya bisa sudah berubah dari perangkat lain: password akun dibuat, atau Google diputus
  const waysAgain = () => (st.acct.google || acctBare() ? loadAcct(true) : null);
  $$('#authModal [data-auth]').forEach((t) => { t.onclick = () => { googleStop(); authMode(t.dataset.auth); $('#authEmail').focus(); }; });
  $('#authOtherGo').onclick = () => { googleStop(); authMode(st.authMode === 'register' ? 'login' : 'register'); $('#authModal').scrollTop = 0; $(HP ? '#authTitle' : '#authEmail').focus(); };
  $('#authForgot').onclick = () => {
    const mail = st.authMode === 'link' ? st.google.email : ''; // akun Google-nya ikut tersambung begitu password barunya dibuat
    st.fg = fgNew(); authMode('forgot'); forward();
    if (mail) $('#authEmail').value = mail;
    $('#authEmail').focus();
  };
  $('#authForm').addEventListener('submit', async (e) => {
    e.preventDefault();
    const reg = st.authMode === 'register', err = $('#authErr');
    const email = $('#authEmail').value.trim(), pw = $('#authPw').value;
    if (st.authMode === 'wait') { gDo('google-open'); return; }
    if (st.authMode === 'new' || st.authMode === 'link') {
      const link = st.authMode === 'link', b = $('#authGo');
      if (link && !pw) { err.textContent = tr('Isi password akunnya'); return; }
      b.disabled = true; err.textContent = '';
      const r = await gDo('google-go', link ? { password: pw } : { create: '1' });
      b.disabled = false;
      if (!r || r.error) { err.textContent = (r && r.error) || tr('Gagal'); return; }
      googleStep(r);
      return;
    }
    if (st.authMode === 'forgot') { forgotGo(email, pw); return; }
    if (!email || !pw) { err.textContent = tr('Isi email dan password'); return; }
    if (reg && pw.length < 12) { err.textContent = tr('Password minimal 12 karakter'); return; }
    if (reg && pairOff(true)) { $('#authPw2').focus(); return; }
    const go = $('#authGo');
    go.disabled = true; err.textContent = '';
    let r;
    try { r = await localPost('/api/local/account', { action: st.authMode, email, password: pw }); } catch { r = { error: tr('Layanan lokal FarGrip tidak menjawab') }; }
    go.disabled = false;
    if (!r || r.error) { err.textContent = (r && r.error) || tr('Gagal'); return; }
    signedIn(r, reg);
  });

  // ---------- lupa password ----------
  // Tiga langkah: email, kode dari email itu, lalu password barunya. Kodenya diperiksa hub begitu dimasukkan dan ditukar dengan tiket
  // (reset); hub sebelum 0.3.2 baru memeriksanya bersama password barunya. Semuanya hanya di memori halaman ini.
  const AGAIN = 30; // detik sebelum kodenya bisa diminta lagi: emailnya bisa terlambat, dan hub hanya mengirim beberapa kali sejam
  let againT = 0;
  st.fg = fgNew();
  const midReset = () => st.fg.step !== 'mail'; // kodenya sedang diambil dari email, atau password barunya dibuat: tidak hilang karena hal lain
  function fgNew() { return { step: 'mail', email: '', code: '', reset: '', checked: false, wrong: 0, sent: 0, twice: false, say: '' }; }
  function fgDrop() { st.fg = fgNew(); $('#authCode').value = ''; }
  function fgStep(step) {
    const F = st.fg;
    F.step = step;
    authMode('forgot');
    $('#authPw').value = $('#authPw2').value = '';
    $('#authCode').value = step === 'code' ? F.code : '';
    if (step === 'mail') { $('#authErr').textContent = F.say; F.say = ''; }
    $('#authModal').scrollTop = 0;
    $(step === 'code' ? '#authCode' : step === 'new' ? '#authPw' : HP ? '#authTitle' : '#authEmail').focus();
  }
  function againTick() {
    clearTimeout(againT);
    const b = $('#authAgain'), left = Math.ceil((st.fg.sent - Date.now()) / 1000) + AGAIN;
    if (b.hidden) return;
    b.disabled = left > 0;
    b.textContent = left > 0 ? tr('Kirim lagi ({n})', { n: left }) : tr('Kirim lagi');
    if (left > 0) againT = setTimeout(againTick, 1000);
  }
  async function forgotGo(typed, pw) {
    const F = st.fg, step = F.step, err = $('#authErr'), go = $('#authGo'), code = $('#authCode').value.trim();
    const email = step === 'mail' ? typed : F.email, more = { email };
    if (!email) { err.textContent = tr('Isi email akun kamu'); return; }
    if (step === 'code') {
      if (!/^\d{6}$/.test(code)) { err.textContent = tr('Kode terdiri dari 6 angka'); return; }
      if (F.checked && code === F.code) { fgStep('new'); forward(); return; } // mundur dari langkah terakhir, lalu maju lagi
      more.code = code;
    }
    if (step === 'new') {
      if (pw.length < 12) { err.textContent = tr('Password minimal 12 karakter'); return; }
      if (pairOff(true)) { $('#authPw2').focus(); return; }
      Object.assign(more, F.reset ? { reset: F.reset } : { code: F.code }, { new: pw });
    }
    go.disabled = true; err.textContent = '';
    const r = await gDo('forgot', more);
    go.disabled = false;
    if ((st.fg !== F || F.step !== step) && (step !== 'new' || !r || r.error)) return; // sementara itu ditinggalkan; password yang telanjur tersimpan tetap diterima
    if (!r || r.error) {
      const why = r && r.why, said = (r && r.error) || tr('Gagal');
      if (why === 'late') { // tiketnya habis: mulai dari email lagi
        Object.assign(F, { code: '', reset: '', checked: false, say: said });
        if (steps()) history.go(-2); else { stepBack(); stepBack(); }
        return;
      }
      if (why === 'code') F.wrong++;
      err.textContent = F.wrong >= 5 && why === 'code' ? tr('Sudah 5 kali salah, jadi kode itu tidak berlaku lagi. Pilih "Kirim lagi" untuk kode baru.') : said;
      return;
    }
    if (step !== 'new') {
      Object.assign(F, step === 'mail' ? { email, code: '', reset: '', checked: false, wrong: 0, sent: Date.now(), twice: false } : { code, reset: r.reset || '', checked: true });
      fgStep(step === 'mail' ? 'code' : 'new'); forward();
      return;
    }
    setAcct(r);
    const devs = loadAcctDevs();
    closeModal('#authModal'); settle(); render(true);
    await devs; // daftarnya menentukan isi pesannya; yang keluar dari akun baru memuatnya sekarang
    toast(tr('Password diganti. Kamu masuk sebagai {email}.', { email: r.email }) + (r.cut ? ' ' + tr('Google ikut terputus dari akun ini. Untuk menyambungkannya lagi, pilih "Lanjutkan dengan Google" waktu masuk.') : '') + ' ' + othersNow(), null, null, 10000);
    sayPairAgain();
  }
  $('#authAgain').onclick = async () => {
    const F = st.fg;
    $('#authAgain').disabled = true; $('#authErr').textContent = '';
    const r = await gDo('forgot', { email: F.email });
    if (st.fg !== F || F.step !== 'code') return;
    if (!r || r.error) { $('#authErr').textContent = (r && r.error) || tr('Gagal'); againTick(); return; }
    Object.assign(F, { code: '', reset: '', checked: false, wrong: 0, sent: Date.now(), twice: true });
    fgStep('code');
  };
  // Dua password yang tidak sama langsung disebut di bawah kolomnya: begitu ketikannya menyimpang, atau (done) begitu kolomnya ditinggalkan
  function pairOff(done) {
    const a = $('#authPw').value, b = $('#authPw2').value, off = a !== b && (done || !a.startsWith(b)), p = $('#authPwErr');
    if (p.hidden === off) { p.hidden = !off; p.textContent = off ? tr('Password dan ulangannya tidak sama') : ''; }
    return off;
  }
  for (const q of ['#authPw', '#authPw2']) {
    $(q).addEventListener('input', () => pairOff(false));
    // bukan "change": itu tidak datang lagi sesudah matanya diklik. Hanya menyebut, tidak menghapus: Enter dengan ulangan yang masih kosong
    // memindahkan fokus ke sana, dan sebabnya harus tetap tertulis
    $(q).addEventListener('blur', () => { if ($('#authPw2').value) pairOff(true); });
  }

  // Nasib PC lain sesudah password akun diganti atau akunnya dihapus (dipakai juga di authMode)
  const OTHERS_HOW = tr('Yang menerima ID + password tetap bisa diremote dengan itu; yang hanya menerima perangkat di akun tidak bisa diremote sampai ada yang masuk akun di PC itu.');
  // Sesudah password diganti: bagaimana PC lain tampil di daftar, dan cara menyambungnya. Hub versi lama tidak menandai PC
  // yang keluar dari akun (isian out tidak ada), jadi di sana PC itu tampil "Offline" dan tombolnya mati.
  function othersNow() {
    const others = st.acctDevs.filter((x) => !(S.local && x.id === S.local.id));
    if (!others.length) return tr('Perangkat lain perlu masuk lagi.');
    return others.some((x) => typeof x.out === 'boolean')
      ? tr('PC lain yang menyala tampil "{out}" di daftar sampai ada yang masuk akun lagi di sana. Selama itu, sambungkan dengan password PC-nya. Yang memakai FarGrip versi lama tampil "Offline" dan harus masuk akun lagi di sana dulu.', { out: OUT })
      : tr('PC lain bisa tampil "Offline" di daftar sampai ada yang masuk akun lagi di sana. Selama itu, sambungkan lewat Mulai Sesi dengan ID dan password PC-nya.');
  }
  // ganti password / hapus akun
  // sure = pemiliknya baru saja dipastikan lewat Google. Akun tanpa password akun memastikannya dulu, sebelum password pertamanya dibuat
  // ('first') atau akunnya dihapus. 'unlock' = password akun dimasukkan di perangkat yang masuk lewat Google; 'cut' = Google diputus.
  function openPw(mode, sure) {
    st.pwMode = mode;
    st.pwSure = !!sure;
    if (!sure) googleStop();
    const del = mode === 'delete', first = mode === 'first', one = mode === 'unlock' || mode === 'cut';
    const ask = !sure && (first || (del && !!st.acct.noPw)); // langkah pertama: ke Google
    $('#acpwTitle').textContent = del ? tr('Hapus akun FarGrip?') : first ? tr('Buat password akun') : mode === 'unlock' ? tr('Masukkan password akun') : mode === 'cut' ? tr('Putuskan Google?') : tr('Ganti password akun');
    $('#acpwSub').textContent = first ? tr('Dengan password akun, PC di akunmu bisa dibuka tanpa password PC, dan kamu tetap bisa masuk kalau Google tidak bisa dipakai. Password ini tidak pernah dikirim ke server.')
        + (ask ? ' ' + tr('Pastikan dulu ini kamu lewat Google.') : ' ' + tr('Perangkat lain tetap masuk. Masukkan password ini di sana juga, dari menu akun.'))
      : mode === 'unlock' ? tr('Perangkat ini masuk lewat Google. Dengan password akun, perangkat ini bisa membuka PC di akunmu tanpa password PC, selama di PC itu password akunnya juga sudah dimasukkan.')
      : mode === 'cut' ? tr('Sesudah ini akun {email} hanya bisa dimasuki dengan password akun. Perangkat yang masuk lewat Google dan belum memasukkan password akun ikut keluar.', { email: st.acct.email })
      : del
      ? tr('Akun {email} dan daftar PC-nya dihapus dari server. Tidak bisa dibatalkan. PC ini dan PC lain di akun ini keluar dari akun.', { email: st.acct.email }) + ' ' + OTHERS_HOW
        + (st.cfg && !st.cfg.hub ? ' ' + tr('PC ini juga lepas dari hub, jadi hanya bisa diremote dari jaringan yang sama.') : '') + (ask ? ' ' + tr('Pastikan dulu ini kamu lewat Google.') : '')
      : tr('Setelah password diganti, PC lain di akun ini keluar dari akun.') + ' ' + OTHERS_HOW;
    showOldWarn('#acpwModal', !first && !one);
    $('#acpwOld').hidden = ask || !!sure;
    $('#acpwOldLab').textContent = one ? tr('Password akun') : tr('Password akun sekarang');
    $('#acpwNew').hidden = $('#acpwNew2').hidden = del || one || ask;
    $('#acpwForgot').hidden = ask || !!sure;
    $('#acpwGo').hidden = ask; $('#acpwGoogle').hidden = !ask;
    $('#acpwGo').textContent = del ? tr('Hapus akun') : mode === 'unlock' ? tr('Masukkan') : mode === 'cut' ? tr('Putuskan Google') : tr('Simpan');
    $('#acpwGo').classList.toggle('danger', del || mode === 'cut');
    st.pwAsk = ask;
    $('#acpwOld').value = ''; $('#acpwNew').value = ''; $('#acpwNew2').value = ''; $('#acpwErr').textContent = '';
    openModal('#acpwModal', ask || (del && sure) ? '#acpwModal [data-close]' : sure ? '#acpwNew' : '#acpwOld');
  }
  $('#allLogin').onclick = () => openAuth('login');
  function changeAcctPw() { if (acctOld()) openReset(); else openPw(st.acct.noPw ? 'first' : acctBare() ? 'unlock' : 'change'); }
  $('#acctPwBtn').onclick = () => { closePops(); changeAcctPw(); };
  $('#setDelAcct').onclick = () => { if (st.acct.loggedIn) openPw('delete'); };
  $('#setGoogleCut').onclick = () => openPw('cut');
  $('#acctCut').onclick = () => { closePops(); openPw('cut'); };
  $('#acctDel').onclick = () => { closePops(); openPw('delete'); };
  // password baru lewat kode email untuk akun yang sedang masuk, tanpa keluar dulu: kalau server tidak bisa mengirim
  // email, PC ini tidak kehilangan akunnya
  function openReset() { openAuth('forgot'); forward(); $('#authEmail').value = st.acct.email; }
  $('#acpwForgot').onclick = () => { closeModal('#acpwModal'); openReset(); };
  $('#acpwGoogle').onclick = async () => { // ke Google dulu; googleStep membuka dialog ini lagi
    const mode = st.pwMode, err = $('#acpwErr');
    st.pwSure = false;
    $('#acpwGoogle').disabled = true; err.textContent = '';
    const bad = await googleGo({ aim: 'sure', next: mode });
    $('#acpwGoogle').disabled = false;
    if (bad) err.textContent = bad; else if (!st.pwSure && st.gTrip) $('#acpwModal').hidden = true; // pwSure: sudah dibuka lagi untuk langkah berikutnya
  };
  $('#acpwForm').addEventListener('submit', async (e) => {
    e.preventDefault();
    const mode = st.pwMode, del = mode === 'delete', one = mode === 'unlock' || mode === 'cut', err = $('#acpwErr');
    const old = $('#acpwOld').value, nw = $('#acpwNew').value, go = $('#acpwGo');
    if (st.pwAsk) return;
    if (!old && !st.pwSure) { err.textContent = one ? tr('Isi password akunnya') : tr('Isi password akun sekarang'); return; }
    if (!del && !one && nw.length < 12) { err.textContent = tr('Password baru minimal 12 karakter'); return; }
    if (!del && !one && nw !== $('#acpwNew2').value) { err.textContent = tr('Password baru dan ulangannya tidak sama'); return; }
    go.disabled = true; err.textContent = '';
    let r;
    try { r = await localPost('/api/local/account', { action: del ? 'delete' : mode === 'unlock' ? 'unlock' : mode === 'cut' ? 'google-cut' : 'password', password: old, new: nw }); } catch { r = { error: tr('Layanan lokal FarGrip tidak menjawab') }; }
    go.disabled = false;
    if (!r || r.error) {
      err.textContent = (r && r.error) || tr('Gagal');
      if (!st.pwSure) return;
      $('#acpwGoogle').hidden = false; // bukti dari Google bisa sudah kedaluwarsa: mengulanginya cukup dari sini
      await loadAcct(true);
      if (mode === 'first' && st.acct.loggedIn && !st.acct.noPw && !$('#acpwModal').hidden) { // sementara itu dibuat di perangkat lain
        openPw('unlock');
        err.textContent = tr('Password akun ini baru saja dibuat di perangkat lain. Masukkan password itu.');
      }
      return;
    }
    setAcct(r);
    if (del) st.acctDevs = [];
    $('#acpwOld').value = ''; $('#acpwNew').value = ''; $('#acpwNew2').value = '';
    closeModal('#acpwModal');
    render(true);
    if (mode === 'first') toast(tr('Password akun dibuat. Masukkan juga di perangkat lain, supaya semuanya saling terbuka tanpa password PC.'), null, null, 10000);
    else if (mode === 'unlock') toast(tr('Password akun dimasukkan. PC di akunmu yang juga memakainya bisa dibuka tanpa password PC.'), null, null, 8000);
    else if (mode === 'cut') toast(tr('Google sudah diputus dari akun ini'));
    else if (del) toast(tr('Akun dihapus'));
    else toast(tr('Password akun diganti.') + ' ' + othersNow(), null, null, 10000);
    if (st.cfg && !del) loadSettings(); // baris Google di Pengaturan
    if (del && WEB) welcome();
    if (mode === 'change') sayPairAgain();
  });
  $('#acctLogout').onclick = async () => {
    closePops();
    let out = null;
    try { out = await localPost('/api/local/account', { action: 'logout' }); } catch { /* */ }
    if (WEB && saved.some(hasPw)) { saved.forEach(forgetPw); persist(); } // password PC yang diingat di browser ini
    setAcct(out && !out.error ? out : null);
    st.acctDevs = [];
    render(true);
    if (WEB) welcome();
    if (!Hello.on) toast(tr('Kamu sudah keluar')); // di HP layar sambutannya sudah mengatakannya
  };

  // ---------- HP sebelum masuk akun ----------
  // Layar sambutan (sambut.js), lalu dari sana form masuk atau Mulai Sesi, dan kembali. Di komputer langsung formnya. Di browser HP tiap
  // langkah punya tempat di riwayat halaman ({ step: n }), jadi tombol Kembali-nya mundur satu langkah; di aplikasi Android tombol itu
  // lewat bdBack (droid.js).
  const TRAIL = WEB && HP && !DROID;
  let deep = 0; // langkah yang sedang tampil; 0 = layar sambutan atau dasbor
  const steps = () => (TRAIL && history.state && history.state.step) || 0;
  function forward() { if (TRAIL) history.pushState({ step: ++deep }, ''); }
  function settle() { deep = 0; if (steps()) history.go(-steps()); } // langkah yang sudah ditinggalkan tidak tinggal di riwayat
  function welcome() {
    if (!HP) { openAuth('login'); return; }
    closeModal('#authModal');
    settle();
    googleSeen(); // sudah diketahui waktu formnya dibuka, jadi tombolnya tidak menyusul tampil
    Hello.open();
  }
  // Satu langkah mundur: di dalam lupa password, lalu dari sana atau dari Google ke formnya, lalu ke layar sambutan. true = ada yang ditutup
  function stepBack() {
    const m = st.authMode;
    if (!$('#authModal').hidden && m === 'forgot' && st.fg.step !== 'mail') { fgStep(st.fg.step === 'new' ? 'code' : 'mail'); return true; }
    if (!$('#authModal').hidden && !['login', 'register'].includes(m)) { googleStop(); if (st.acct.loggedIn) hideAuth(); else authMode('login'); return true; }
    if (!guest() || Hello.on) return false;
    welcome();
    return true;
  }
  function goBack() { // panah di Mulai Sesi, "Kembali" di form, dan tombol Kembali Android
    if (!WEB || !HP) return false;
    if (!steps()) return stepBack();
    history.back();
    return true;
  }
  if (WEB && HP) {
    const go = (f) => () => { forward(); f(); };
    $('#helloIn').onclick = go(() => openAuth('login'));
    $('#helloUp').onclick = go(() => openAuth('register'));
    $('#helloId').onclick = go(() => { show('start'); $('#stTarget').focus(); });
    $('#tbBack').onclick = goBack;
    settle(); // dimuat ulang di tengah jalan
    window.addEventListener('popstate', () => {
      const at = steps();
      if (at > deep) history.go(deep - at); // tombol Maju: langkah itu sudah tidak ada
      while (deep > at) { deep--; if ($('#session').hidden) stepBack(); }
    });
  }

  // ---------- PC ini sedang dikendalikan (No. 2) ----------
  const liveSessions = () => (S.local && Array.isArray(S.local.live) ? S.local.live : []);
  // durasi sesi: m:ss atau j:mm:ss
  function liveDur(ms) {
    const t = Math.max(0, Math.floor(ms / 1000)), h = Math.floor(t / 3600), m = Math.floor(t / 60) % 60;
    return (h ? h + ':' + String(m).padStart(2, '0') : String(m)) + ':' + String(t % 60).padStart(2, '0');
  }
  function renderLive() {
    const live = liveSessions();
    $('#liveCount').textContent = tr('{n} perangkat', { n: live.length });
    const box = $('#liveList');
    box.innerHTML = '';
    for (const x of live) {
      // nama dari host: "NAMA (alamat)", atau nama saja, atau alamat saja
      const m = /^(.*) \(([^()]*)\)$/.exec(x.from || '');
      const name = (m ? m[1] : x.from) || tr('Tanpa nama'), addr = m ? m[2] : '';
      const at = new Date(x.since);
      const who = el('div', 'live-who');
      who.append(el('b', '', name), el('small', 'code', addr));
      const from = el('span', 'live-from', tr('mulai {jam}', { jam: String(at.getHours()).padStart(2, '0') + ':' + String(at.getMinutes()).padStart(2, '0') }));
      const time = el('span', 'live-time', liveDur(Date.now() - x.since));
      time.dataset.since = String(x.since);
      const kick = el('button', 'btn sm', tr('Putuskan'));
      kick.type = 'button';
      kick.onclick = async () => {
        kick.disabled = true;
        try { await localPost('/api/local/kick', { sid: x.sid }); toast(tr('{name} diputus', { name })); } catch { toast(tr('Gagal memutus {name}', { name })); }
        refresh();
      };
      const row = el('div', 'live-row');
      row.dataset.sid = x.sid;
      const acc = x.term ? tr('Terminal') : x.view ? tr('Hanya melihat') : tr('Kontrol penuh');
      row.append(who, el('span', 'live-acc ' + (x.view ? 'look' : 'full'), acc), from, time, kick);
      box.append(row);
    }
  }
  $('#liveKickAll').onclick = async () => {
    try { await localPost('/api/local/kick'); toast(tr('Semua sesi di PC ini diputus')); } catch { toast(tr('Gagal memutus sesi')); }
    refresh();
  };
  // durasi berjalan tanpa menggambar ulang halaman
  setInterval(() => { $$('#liveList [data-since]').forEach((t) => { t.textContent = liveDur(Date.now() - Number(t.dataset.since)); }); }, 1000);

  // ---------- render ----------
  const PEERS_WAIT = 2000; // ms, dihitung sejak halaman awal mulai menunggu daftar PC di jaringan (bukan sejak halaman dibuka)
  let peersT = 0, devsT = 0;
  // Halaman "PC ini" yang terbuka sendiri karena belum ada PC lain boleh pindah sekali ke daftar PC selama ini sejak terbuka: PC
  // di jaringan baru mengumumkan diri tiap 3 detik. Tidak begitu orangnya sudah menyentuh sesuatu, atau ada dialog yang terbuka.
  const AUTO_MOVE = 10000;
  for (const ev of ['pointerdown', 'keydown', 'wheel']) window.addEventListener(ev, () => { st.used = true; st.autoMe = 0; }, { capture: true, passive: true });
  function render(force) {
    if (S.connected) return;
    if (!st.acctKnown && !st.acctTried && !st.view) return; // keadaan akun belum dibaca: jangan sempat menampilkan halaman tamu
    // Daftar PC di jaringan belum dibaca: jangan sempat menampilkan PC ini padahal ada PC lain. Halaman awal hanya dipilih
    // sekali, dan jawaban layanan lokal tidak selalu datang berurutan. Hanya pilihan itu yang menunggu (paling lama
    // PEERS_WAIT): tamu tidak punya daftar, dan halaman yang diklik pengguna langsung terbuka.
    if (!st.view && !guest() && !S.peers) {
      // tidak kunjung dijawab: dasbor tetap terbuka. Jawaban yang menyusul tetap dipakai
      peersT = peersT || setTimeout(() => { if (!S.peers) { S.peers = []; render(true); } }, PEERS_WAIT);
      return;
    }
    const list = devices();
    if (!st.view && !guest() && st.devsWait && !list.length) { // baru masuk akun
      st.stay = true;
      devsT = devsT || setTimeout(() => { devsT = 0; st.devsWait = false; render(true); }, PEERS_WAIT);
      renderAcct();
      return;
    }
    if (!st.view) {
      // Mulai Sesi yang dipakai selagi daftar itu ditunggu tidak ditinggalkan
      const busy = st.stay && st.used && $('#shell').dataset.view === 'start';
      st.stay = false;
      st.view = guest() || busy ? 'start' : list.length ? 'device' : WEB ? 'all' : 'me';
      st.autoMe = st.view === 'me' ? Date.now() : 0;
    } else if (st.autoMe && list.length && st.view === 'me') {
      if (Date.now() - st.autoMe >= AUTO_MOVE) st.autoMe = 0;
      else if (!$$('.modal').some((m) => !m.hidden)) { st.autoMe = 0; st.view = 'device'; }
    }
    // No. 2: ada perangkat baru yang mulai mengendalikan -> halaman "sedang dikendalikan" terbuka sendiri;
    // semua sesi selesai -> kembali ke halaman sebelumnya
    const live = liveSessions();
    const fresh = live.some((x) => !st.liveSeen.has(x.sid));
    if (S.local) st.liveSeen = new Set(live.map((x) => x.sid));
    if (fresh && st.view !== 'live') { st.liveBack = st.view; st.view = 'live'; }
    if (!live.length && st.view === 'live') st.view = st.liveBack || 'me';
    // tab Perangkat = satu tampilan: daftar di kiri + detail. Halaman 'all' hanya untuk tamu dan daftar yang masih kosong
    if (st.view === 'all' && list.length) st.view = 'device';
    let d = list.find((x) => x.id === st.sel);
    if (st.view === 'device' && !d) { d = list[0]; if (d) st.sel = d.id; else st.view = guest() ? 'start' : WEB ? 'all' : 'me'; }
    const key = JSON.stringify([list.map((x) => [x.id, x.on, label(x), x.via, x.last, (savedOf(x.id) || {}).fav]), st.sel, st.view, st.busy, st.busyText, st.showPw,
      S.local && [S.local.ffmpeg, S.local.sessions, S.local.password, S.local.autostart, S.local.allowRemote, S.local.urls, S.local.verify, S.local.hubNoAcct, S.local.acctGone, S.local.hub, S.local.idChangedAt, S.local.unsaved], st.setTab, st.cfg, st.acct, st.acctDevs,
      live.map((x) => [x.sid, x.from, x.view, x.term])]);
    if (!force && key === st.lastKey) return;
    st.lastKey = key;
    $('#shell').dataset.view = st.view;
    $('#shell .nav-item[data-view="fav"]').hidden = $('#devCount').hidden = guest();
    $('#shell').classList.toggle('guest', Hello.on || (st.acctKnown && guest()));
    renderSide(list);
    renderAcct();
    renderGone();
    renderIdChanged();
    $('#saveBanner').hidden = !(S.local && S.local.unsaved);
    $('#navLive').hidden = !live.length;
    $('#liveNavCount').textContent = String(live.length);
    $('#vLive').hidden = st.view !== 'live';
    $('#vDevice').hidden = st.view !== 'device';
    $('#vMe').hidden = st.view !== 'me';
    $('#vStart').hidden = st.view !== 'start';
    $('#vAll').hidden = st.view !== 'all' && st.view !== 'fav';
    $('#vSet').hidden = st.view !== 'set';
    if (st.view === 'device') renderDevice(d);
    else if (st.view === 'me') renderMe();
    else if (st.view === 'start') renderStart();
    else if (st.view === 'set') renderSet();
    else if (st.view === 'live') renderLive();
    else renderAll(list, st.view === 'fav');
  }

  async function refresh() {
    await Promise.all([loadLocal(), loadPeers()]);
    render(true);
  }

  function select(id) {
    st.sel = id; st.view = 'device';
    localStorage.setItem(LS.sel, id);
    closePops();
    render(true);
    const it = $('#devList .dev-item.sel'); // deretan ke samping di jendela sempit / HP: PC yang dipilih terlihat utuh
    if (it) it.scrollIntoView({ block: 'nearest', inline: 'nearest' });
  }
  function show(view) {
    if (WEB) { closeModal('#authModal'); Hello.close(); if (!guest()) settle(); }
    st.view = view; st.used = true; st.autoMe = 0;
    if (view !== 'me' && view !== 'start' && view !== 'set') st.showPw = false;
    peek($('#stForm'), false);
    st.hkRec = ''; st.hkMsg = '';
    closePops();
    render(true);
    if (view === 'set') { st.bareKey = ''; loadSettings(); loadSvc(); waysAgain(); }
  }

  // ---------- koneksi ----------
  // Mesin akun yang sama: tanpa password lewat jalur apa pun (hub, LAN, Tailscale), karena host sendiri yang
  // memeriksa kunci akun. Butuh kunci perangkat (masuk setelah pembaruan keamanan). PC yang sudah keluar dari akun tidak
  // lagi memegang kunci itu: langsung password-nya. Begitu juga PC yang masuk lewat Google tanpa password akun (noKey).
  const viaAcct = (d) => !!(d.acct && !d.out && !d.noKey && st.acct.loggedIn && st.acct.hasKey);
  // galat sambung yang artinya "pakai password saja": dialog password dibuka lagi beserta alasannya
  function pwRetryMsg(code) {
    if (code === 'bad-password') return tr('Password salah, coba lagi.');
    return ['need-password', 'acct-none', 'acct-bad', 'acct-login', 'acct-unverified', 'acct-disabled'].includes(code) ? REASONS[code] : null;
  }
  // used = password yang baru dicoba. Sambungan tanpa password (kunci akun, atau minta izin) yang ditolak dicoba sekali lagi
  // dengan password tersimpan PC itu, baru sesudah itu password-nya ditanyakan.
  function retryWithPassword(d, opts, code, used) {
    const msg = pwRetryMsg(code), s = savedOf(d.id);
    if (!msg) return false;
    if (code === 'bad-password') { if (s && hasPw(s)) { forgetPw(s); persist(); } }
    else if (!used && s && hasPw(s)) {
      unsealed.then(() => { if (s.pw) go(d, s.pw, opts, true); else askPassword(d, opts, msg); });
      return true;
    }
    askPassword(d, opts, msg);
    return true;
  }
  function connectDev(d, extra) {
    if (st.busy || (WEB && st.formBusy) || selfStop(d, () => connectDev(d, extra))) return;
    if (canWake(d)) { wakeThen(d, extra || {}); return; } // mati, tapi bisa dibangunkan dulu
    const s = savedOf(d.id);
    const o = { ...(extra || {}) };
    if (viaAcct(d)) return go(d, '', o, false, true);
    if (s && !s.pw && s.pwEnc && !unsealDone) { unsealed.then(() => connectDev(d, extra)); return; } // baru dibuka: password tersimpan sedang didekripsi
    if (s && s.pw) return go(d, s.pw, o, true);
    askPassword(d, o);
  }

  // tiap sambungan dibuka di jendela sendiri, jadi beberapa mesin bisa dikendalikan sekaligus
  function go(d, pw, o, remember, acct, base) {
    st.pend[d.id] = { pw, remember, opts: o };
    delete (st.wake.get(d.id) || {}).go; // sudah disambungkan: jangan dibuka sekali lagi begitu PC itu tercatat menyala
    st.sel = d.id; st.view = 'device';
    if (WEB) { st.busy = true; st.pending = { id: d.id }; st.busyText = tr('Menyambungkan…'); }
    render(true);
    openSession({ id: d.id, password: pw, acct: !!acct, opts: o || {}, name: label(d), base });
    if (!WEB) toast(tr('Membuka jendela remote {name}…', { name: label(d) }));
  }

  // Di browser hanya bila password PC memang jalan satu-satunya, karena salah satunya masuk lewat Google (vault di webhub.js)
  const mayRemember = (d) => !guest() && (!WEB || acctBare() || !!d.noKey);
  function askPassword(d, o, err, power) {
    st.ask = { d, o, power };
    const P = power && powerOf(power), mustPw = !!(power || (o && o.term)); // perintah daya dan Terminal selalu butuh password
    $('#pwTitle').textContent = P ? P.title(label(d)) : tr('Sambungkan ke {name}', { name: label(d) });
    $('#pwSub').textContent = (P ? powerText(d, power === 'lock-anyway' ? 'lock' : power) + ' ' : '') + tr('Masukkan password yang tampil di PC itu (ID {id}).', { id: fmtID(d.id) })
      + (mustPw || err === REASONS['need-password'] ? '' : ' ' + tr('Password boleh kosong kalau PC itu cukup minta izin.'));
    $('#pwInput').required = mustPw;
    const btn = $('#pwForm .primary');
    btn.textContent = !P ? tr('Sambungkan') : power === 'lock-anyway' ? tr('Tetap kunci') : P.label;
    btn.classList.toggle('danger', !!(P && P.danger));
    $('#pwErr').textContent = err || '';
    $('#pwRemember').closest('.check').hidden = !mayRemember(d);
    if (WEB) $('#pwRemember').nextSibling.data = ' ' + (st.acct.brief ? tr('Ingat password selama tab ini terbuka') : tr('Ingat password di perangkat ini'));
    $('#pwInput').value = '';
    openModal('#pwModal', '#pwInput');
  }

  $('#pwForm').addEventListener('submit', (e) => {
    e.preventDefault();
    const a = st.ask; if (!a) return;
    st.ask = null; // satu dialog = satu tujuan; isian dialog lain tidak pernah dikirim ke PC ini
    const pw = $('#pwInput').value;
    $('#pwInput').value = '';
    closeModal('#pwModal');
    const remember = mayRemember(a.d) && $('#pwRemember').checked;
    if (a.power === 'apps') { openModal('#qlModal', '#qlModal [data-close]'); askApps(a.d, pw, remember); }
    else if (a.power) sendPower(a.d, pw, a.power, remember);
    else go(a.d, pw, a.o, remember && !!pw);
  });

  // ---------- aksi daya (tanpa membuka sesi video) ----------
  const POWER = {
    shutdown: {
      label: tr('Shutdown'), title: (name) => tr('Shutdown {name}', { name }), ask: (name) => tr('Shutdown {name}?', { name }), send: (name) => tr('Mengirim Shutdown ke {name}…', { name }),
      text: tr('PC itu akan mati dalam 5 detik; pekerjaan yang belum disimpan di sana bisa hilang.'), done: (name) => tr('{name} akan mati dalam 5 detik', { name }), danger: true,
    },
    restart: {
      label: tr('Restart'), title: (name) => tr('Restart {name}', { name }), ask: (name) => tr('Restart {name}?', { name }), send: (name) => tr('Mengirim Restart ke {name}…', { name }),
      text: tr('PC itu akan restart dalam 5 detik; pekerjaan yang belum disimpan di sana bisa hilang.'), done: (name) => tr('{name} akan restart dalam 5 detik', { name }), danger: true,
    },
    sleep: {
      label: tr('Sleep'), title: (name) => tr('Sleep {name}', { name }), ask: (name) => tr('Sleep {name}?', { name }), send: (name) => tr('Mengirim Sleep ke {name}…', { name }),
      text: tr('Setelah sleep, PC itu tidak bisa diremote sampai dibangunkan dari depan PC-nya.'), done: (name) => tr('{name} masuk mode sleep', { name }),
    },
    lock: {
      label: tr('Kunci layar'), title: (name) => tr('Kunci layar {name}', { name }), ask: (name) => tr('Kunci layar {name}?', { name }), send: (name) => tr('Mengirim Kunci layar ke {name}…', { name }),
      text: tr('Layar PC itu dikunci; untuk masuk lagi perlu password Windows-nya.'), done: (name) => tr('Layar {name} dikunci', { name }),
    },
  };
  const KICK = { // "Putuskan semua sesi": hanya untuk dialog password-nya
    label: tr('Putuskan semua sesi'), title: (name) => tr('Putuskan semua sesi di {name}', { name }), send: (name) => tr('Memutus semua sesi di {name}…', { name }),
    text: tr('Semua yang sedang meremote PC itu terputus.'), done: (name) => tr('Semua sesi di {name} diputus', { name }), danger: true,
  };
  const POWER_ERR = {
    'not-found': tr('PC tidak ditemukan. Pastikan FarGrip jalan di sana.'),
    'timeout': tr('PC itu tidak menjawab'),
    'no-server': tr('Tidak bisa menghubungi PC itu'),
    'old-version': tr('PC itu masih memakai FarGrip versi lama. Salin versi terbaru ke sana dulu.'),
    'bad-action': tr('Perintah ini belum dikenal PC itu'),
  };

  const APPS = { // password untuk daftar aplikasinya (askApps)
    label: tr('Lanjut'), title: (name) => tr('Aplikasi di {name}', { name }), text: tr('Password itu dipakai untuk melihat daftar aplikasinya.'),
  };

  const powerOf = (action) => (action === 'kick' ? KICK : action === 'apps' ? APPS : POWER[action === 'lock-anyway' ? 'lock' : action]);
  // Sleep: hanya PC yang tidak bisa dinyalakan dari jauh yang harus dibangunkan di depannya
  const powerText = (d, action) => (action === 'sleep' && d.wake
    ? tr('Setelah sleep, PC itu tidak bisa diremote sampai dinyalakan lagi. Dari jauh bisa dengan tombol Nyalakan, asal PC ini atau sebuah penjaga yang menyala ada di jaringan yang sama dengan PC itu.')
    : powerOf(action).text);

  function askPower(d, action) {
    const P = POWER[action], s = savedOf(d.id), acct = viaAcct(d);
    if (!acct && !(s && s.pw)) { askPassword(d, null, '', action); return; }
    $('#cfTitle').textContent = P.ask(label(d));
    $('#cfText').textContent = powerText(d, action);
    const b = $('#cfGo');
    b.textContent = P.label;
    b.classList.toggle('danger', !!P.danger);
    st.confirm = () => (acct ? sendPower(d, '', action, false, true) : sendPower(d, s.pw, action, true));
    openModal('#cfModal', '#cfModal [data-close]');
  }

  $('#cfForm').addEventListener('submit', (e) => {
    e.preventDefault();
    closeModal('#cfModal');
    const f = st.confirm; st.confirm = null;
    if (f) f();
  });

  // Perintah tanpa sesi video (daya / putuskan semua sesi): connect + action. Host memeriksa password atau
  // kunci akun lewat verifikasi v2 (authStart di app.js), lalu menjawab 'done'.
  // box = penampung jawaban yang berisi (aksi 'apps'): key = kunci sesi pembuktiannya, text = potongan-potongannya, masih tersegel.
  function powerRequest(id, password, action, acct, viaHub, box) {
    return new Promise((resolve) => {
      Promise.all([signalBase(id), authStart(id, password, acct, action)]).then(([base, a]) => {
        if (a.err) return resolve(a.err);
        if (!base) return resolve('not-found');
        const blocked = viaHub === 'blocked'; // seperti connect di app.js: alamatnya di jaringan tidak bisa dibuka
        base = blocked ? wayRound(base, id) || base : acctBase(base, a, id, viaHub);
        if (!base) return resolve('acct-unverified');
        const round = blocked ? '' : wayRound(base, id);
        let ws;
        try { ws = new WebSocket(base + '/ws/client'); } catch { return resolve('no-server'); }
        let fin = false, proved = false, opened = false;
        const end = (r) => { if (fin) return; fin = true; if (round && !opened && (r === 'no-server' || r === 'timeout')) { clearTimeout(t); try { ws.close(); } catch { /* */ } resolve(powerRequest(id, password, action, acct, 'blocked', box)); return; } if (a.detour && (r === 'offline' || r === 'no-server')) r = 'acct-unverified'; clearTimeout(t); try { ws.close(); } catch { /* */ } resolve(r); };
        let t = setTimeout(() => end('timeout'), round ? 5000 : 15000);
        const send = (m) => ws.send(JSON.stringify(m));
        const more = () => { clearTimeout(t); t = setTimeout(() => end('timeout'), box ? 25000 : 15000); };
        ws.onopen = () => { opened = true; more(); send(a.msg); };
        ws.onmessage = (ev) => {
          let m;
          try { m = JSON.parse(ev.data); } catch { return; }
          if (m.t === 'pake') {
            const r = authFinish(a, m);
            if (r.err) {
              send({ t: 'bye' });
              if (!askHub(a, r.err, base)) return end(r.err);
              fin = true; clearTimeout(t); ws.close();
              return resolve(powerRequest(id, password, action, acct, true, box));
            }
            proved = true;
            if (box) Object.assign(box, { key: r.key, text: '' });
            send({ t: 'pake-ok', conf: r.conf });
          } else if (m.t === 'pending' || m.t === 'done') {
            if (box && proved) box.text += m.sdp || '';
            if (box && proved && box.text.length > 4 << 20) end('internal'); // tidak wajar
            else if (m.t === 'done') end(proved ? 'done' : 'old-host');
            else more();
          } else if (m.t === 'reject' || m.t === 'error') end(m.reason === 'bad-password' && !proved ? 'old-host' : (m.reason || 'rejected'));
          else if (m.t === 'offer') { send({ t: 'bye' }); end('old-version'); } // host lama membuka sesi biasa
        };
        ws.onerror = () => end('no-server');
        ws.onclose = () => end('no-server');
      }, () => resolve('not-found'));
    });
  }

  async function sendPower(d, pw, action, remember, acct) {
    const P = powerOf(action);
    toast(P.send(label(d)));
    const r = await powerRequest(d.id, pw, action, acct);
    if (r === 'done') {
      if (remember) upsert(d.id, { pw, name: (savedOf(d.id) || {}).name || d.name });
      toast(P.done(label(d)));
      return;
    }
    if (r === 'no-lockscreen') { // No. 22: PC itu menolak dulu karena layar kuncinya tidak terjangkau dari jauh
      $('#cfTitle').textContent = tr('Tetap kunci {name}?', { name: label(d) });
      $('#cfText').textContent = tr('Layanan layar kunci di PC itu belum aktif atau beda versi dengan FarGrip di sana, atau PC itu sedang dipakai lewat Remote Desktop, jadi setelah dikunci PC itu tidak bisa dibuka lagi dari jauh sampai ada orang yang membukanya di depan PC-nya. Supaya bisa, mulai ulang FarGrip di PC itu, lalu klik tombol pada pemberitahuan layanan di dasbornya bila ada (Pasang atau Perbarui layanan).');
      const b = $('#cfGo');
      b.textContent = tr('Tetap kunci');
      b.classList.add('danger');
      st.confirm = () => sendPower(d, pw, 'lock-anyway', remember, acct);
      openModal('#cfModal', '#cfModal [data-close]');
      return;
    }
    const ask = pwRetryMsg(r);
    if (ask) {
      const s = savedOf(d.id);
      if (r === 'bad-password') { if (s && hasPw(s)) { forgetPw(s); persist(); } }
      else if (acct && s && hasPw(s)) { await unsealed; if (s.pw) { sendPower(d, s.pw, action, true); return; } }
      askPassword(d, null, ask, action);
      return;
    }
    sayFail(d, r, POWER_ERR[r] || REASONS[r] || r);
  }

  // ---------- mesin milik akun ----------
  // Kirim wallpaper PC ini (JPEG kecil) ke hub supaya tampil di kartu PC ini pada perangkat akun lain, juga saat offline.
  async function uploadWallpaper(tries) {
    if (!st.acct.loggedIn || st.wpBusy || WEB) return;
    st.wpBusy = true;
    try {
      const img = new Image();
      img.src = localURL('/api/local/wallpaper?t=' + Date.now());
      await img.decode();
      const w = 640, c = document.createElement('canvas');
      c.width = w; c.height = Math.round(img.naturalHeight * w / img.naturalWidth);
      c.getContext('2d').drawImage(img, 0, 0, c.width, c.height);
      const blob = await new Promise((r) => c.toBlob(r, 'image/jpeg', 0.72));
      const r = await localFetch('/api/local/account/wallpaper', { method: 'POST', body: blob });
      if (r.ok) { st.wpBusy = false; return; }
    } catch { /* tidak ada wallpaper / hub belum siap */ }
    st.wpBusy = false;
    if (tries > 1) setTimeout(() => uploadWallpaper(tries - 1), 6000); // hub baru mencatat mesin ini setelah mendaftar
  }
  // Daftar mesin akun disimpan juga di localStorage: saat hub tak terjangkau, mesin akun yang terlihat di LAN /
  // Tailscale tetap dikenali sebagai "akun yang sama" dan bisa disambung tanpa password.
  function cachedDevs() {
    try { const c = JSON.parse(localStorage.getItem(LS.acctDevs) || 'null'); return c && c.email === st.acct.email && c.devices ? c.devices.map((x) => ({ ...x, online: false, count: 0 })) : []; } catch { return []; }
  }
  // Berkala tiap 4 detik (tick), dan begitu hub mengabari perubahan atau akunnya berganti (loadAcctDevs)
  const devsQ = repeated(askAcctDevs);
  const loadAcctDevs = () => devsQ.ask();
  async function askAcctDevs(newest) {
    if (!st.acct.loggedIn) {
      if (st.acctDevs.length) { st.acctDevs = []; render(true); }
      localStorage.removeItem(LS.acctDevs);
      return;
    }
    // Jawaban tidak selalu datang berurutan: yang lebih lama dari yang terakhir dipakai dibuang. Daftar dari sebelum PC-nya
    // mati, yang datang selagi PC itu dibangunkan, tidak boleh dikira kabar bahwa ia sudah menyala.
    const who = st.acct.email;
    let next, guards, off = false;
    try {
      const r = await localGet('/api/local/account/devices', HUB_WAIT);
      if (!r.ok || !r.body) throw new Error();
      const out = r.body;
      if (st.acct.email !== who || !newest()) return; // atau akunnya sudah berganti selagi ditunggu
      // Hub menolak token PC ini (password akun diganti di PC lain, atau PC ini dihapus dari akun), jadi aplikasi sudah
      // keluar dari akun: dasbor ikut, tidak terus menampilkan akun yang sudah tidak masuk. Selama dialog akun menunggu
      // jawaban, penyebabnya bisa password baru yang sedang dibuat di sini: tunggu hasilnya.
      if (out.loggedIn === false) { if (!$('#authGo').disabled && !$('#acpwGo').disabled) await loadAcct(); return; }
      next = out.devices || [];
      guards = Array.isArray(out.guards) ? out.guards : null; // null = hub versi lama
      localStorage.setItem(LS.acctDevs, JSON.stringify({ email: st.acct.email, devices: next.map((x) => ({ id: x.id, name: x.name, last: x.last, pub: x.pub, noKey: x.noKey })) }));
    } catch {
      if (st.acct.email !== who || !newest()) return;
      const cached = st.acctDevs.length ? st.acctDevs : cachedDevs();
      next = cached.map((x) => ({ ...x, online: false, count: 0, out: x.out && false })); // hub tak terjangkau: online-nya dilihat dari LAN
      guards = st.guards && st.guards.map((x) => ({ ...x, online: false, kids: undefined }));
      off = true;
    }
    const waited = st.devsWait;
    st.devsWait = false;
    const key = (...a) => JSON.stringify(a.map((x) => (x === undefined ? 0 : x))); // belum dimuat bukan null
    if (key(next, guards, off) === key(st.acctDevs, st.guards, st.hubOff)) { if (waited) render(true); return; }
    st.acctDevs = next; st.guards = guards; st.hubOff = off;
    pairSeen();
    render(true);
  }
  // "Putuskan semua sesi": mesin akun lewat hub, PC ini lewat layanan lokal
  $('#devKick').onclick = async () => {
    const d = devices().find((x) => x.id === st.sel);
    if (!d) return;
    const s = savedOf(d.id), acct = viaAcct(d);
    let r = acct ? await powerRequest(d.id, '', 'kick', true) : await powerRequest(d.id, (s && s.pw) || '', 'kick', false);
    if (acct && pwRetryMsg(r) && s && hasPw(s)) { await unsealed; if (s.pw) r = await powerRequest(d.id, s.pw, 'kick', false); } // kunci akunnya ditolak
    if (!acct && pwRetryMsg(r) && (acctBare() || d.noKey)) { askPassword(d, null, pwRetryMsg(r), 'kick'); return; }
    sayFail(d, r, r === 'done' ? tr('Semua sesi di {name} diputus', { name: label(d) }) : (POWER_ERR[r] || REASONS[r] || r));
    loadAcctDevs();
  };
  $('#meKick').onclick = async () => {
    try { await localPost('/api/local/kick'); toast(tr('Semua sesi di PC ini diputus')); } catch { toast(tr('Gagal memutus sesi')); }
    refresh();
  };

  function setFormStatus(t, err) {
    const p = $('#stStatus');
    p.textContent = t || '';
    p.classList.toggle('err', !!err);
  }

  // Kode sebab dari sebuah kabar. Jendela sesi versi lama (masih terbuka saat aplikasi diperbarui) hanya mengirim kalimatnya.
  const whyCode = (t, code) => (typeof code === 'string' && code) || reasonCode(t);

  // dipanggil dari app.js
  window.shell = {
    // ID PC di alamat IP yang diketik di Mulai Sesi, begitu PC itu menyebutnya
    formTarget(id) { if (st.formBusy) st.formId = id; },
    acctDev(id) { const d = devices().find((x) => x.id === id); return !!(d && viaAcct(d)); },
    isGuest: guest,
    back: goBack,
    midReset,
    // kabar hub akun (lewat aplikasi): mesin akun masuk / keluar / dihapus / jumlah sesinya berubah. Daftarnya dimuat
    // ulang sekarang, tanpa menunggu cek berkala 4 detik (No. 4); kabar beruntun digabung.
    acctChanged() { clearTimeout(st.acctTimer); st.acctTimer = setTimeout(loadAcctDevs, 150); },
    status(t, err, code) {
      if (!t) return;
      if (st.formBusy) {
        setFormStatus(err ? t : tr('Menyambungkan…'), err); // tahap-tahap koneksi tidak ditampilkan, cukup satu kata
        if (err) { clearTimeout(st.formTimer); st.formBusy = false; st.formId = ''; $('#stForm .go').disabled = false; }
        return;
      }
      if (st.busy && !err) return; // teks tetap "Menyambungkan…" + putaran loading
      if (err) {
        const p = st.pending;
        st.busy = false; st.pending = null;
        render(true);
        const d = p && (devices().find((x) => x.id === p.id) || { id: p.id, name: '' });
        const why = whyCode(t, code);
        if (!(p && retryWithPassword(d, p.opts, why, p.pw)) && !S.connected) sayFail(d || { id: S.id }, why, t);
      }
    },
    connected(id, host) {
      const p = st.pending;
      const patch = { name: host, last: Date.now() };
      if (p && p.id === id && p.remember) patch.pw = p.pw;
      upsert(id, patch);
      st.busy = false; st.pending = null; st.formBusy = false;
      setFormStatus('');
      $('#stForm .go').disabled = false;
      $('#stPass').value = '';
      if (!S.local || id !== S.local.id) { st.sel = id; st.view = 'device'; localStorage.setItem(LS.sel, id); }
    },
    thumb() { /* tangkapan layar sesi tidak lagi dipakai */
    },
    // kabar dari jendela sesi (lewat aplikasi): tersambung, galat, selesai
    relay(name, id, args) {
      const a = Array.isArray(args) ? args : [];
      const formDone = (txt, err) => { clearTimeout(st.formTimer); st.formBusy = false; st.formId = ''; setFormStatus(txt, err); $('#stForm .go').disabled = false; };
      if (name === 'connected') {
        const [cid, host] = a, p = st.pend[cid];
        delete st.pend[cid];
        const patch = { name: host, last: Date.now() };
        if (p && p.remember) patch.pw = p.pw;
        upsert(cid, patch);
        if (st.formBusy && st.formId === cid) { formDone('', false); $('#stPass').value = ''; }
        render(true);
      } else if (name === 'status') {
        const [t, err, code] = a, why = whyCode(t, code);
        if (!err || !t) return;
        const d = devices().find((x) => x.id === id) || { id, name: '' };
        if (st.formBusy && st.formId === id) {
          const s = savedOf(id);
          formDone(t, true);
          if (st.formPw || !pwRetryMsg(why)) return;
          if (s && s.pw) { setFormStatus(''); go(d, s.pw, {}, true, false, st.formBase); } else $('#stPass').focus();
          return;
        }
        const p = st.pend[id];
        delete st.pend[id];
        if (!(p && retryWithPassword(d, p.opts, why, p.pw))) sayFail(d, why, label(d) + ': ' + t);
        render(true);
      } else if (name === 'ended') {
        const [msg, code, dark] = a; // dark = layar privasinya tetap menyala di sana; 'touch' = sampai disentuh (privAfter)
        // jendela sesi ditutup sebelum tersambung: form Mulai Sesi tidak boleh macet
        const d = devices().find((x) => x.id === id) || { id, name: '' }, s = savedOf(id);
        if (st.formBusy && st.formId === id) formDone(msg || '', !!msg);
        else if (code === 'pw-changed') { if (s && hasPw(s)) { forgetPw(s); persist(); } askPassword(d, {}, msg); }
        else if (msg) sayFail(devices().find((x) => x.id === id) || { id }, whyCode(msg, code), msg);
        else if (dark === 'touch') toast(tr('Layar privasi di {name} tetap menyala sampai ada yang mengetik atau mengklik di sana.', { name: label(d) }));
        else if (dark) toast(tr('Layar privasi di {name} tetap menyala. Untuk mematikannya, masuk lagi ke PC itu lalu pilih "Tidak ada".', { name: label(d) }));
        refresh();
      }
    },
    // situs hub: sesi berjalan di halaman ini juga, jadi kabarnya datang langsung dari app.js
    web(name, id, args) {
      if (name === 'status' && !(args[0] && args[1])) return; // tahap-tahap koneksi tidak ditampilkan
      if (name !== 'status' && name !== 'connected' && name !== 'ended') return;
      st.busy = false; st.pending = null;
      this.relay(name, st.formBusy ? st.formId : id, args);
    },
    webAgain() { loadAcct(true).then(loadAcctDevs); }, // akun tab ini diganti yang baru masuk di tab lain
    webExpired() {
      setAcct(null); render(true); openAuth('login'); forward();
      $('#authErr').textContent = tr('Sesi berakhir, silakan masuk lagi');
    },
    // dialog persetujuan sambungan masuk (dipanggil aplikasi); jawaban dikirim balik lewat postMessage
    // kind 'term' = permintaan Terminal: bisa menjalankan perintah apa pun, tanpa pilihan "Lihat saja"
    askApprove(id, from, kind) {
      st.asks.push({ id, from, term: kind === 'term', until: Date.now() + 60000 });
      if (st.approve) askLeft(); else nextAsk();
    },
    approveGone(id) {
      st.asks = st.asks.filter((a) => a.id !== id);
      if (st.approve && st.approve.id === id) nextAsk(); else askLeft();
    },
    ended(msg) {
      st.busy = false; st.pending = null; st.formBusy = false;
      $('#bView').classList.remove('on');
      if (msg) toast(msg);
      refresh();
    },
  };

  // ---------- event UI ----------
  function mainAct(d) { if (!canWake(d)) connectDev(d); else if (!waking(d.id)) wakeDev(d); } // yang tertulis di tombol utamanya
  $('#preview').onclick = () => {
    const d = devices().find((x) => x.id === st.sel);
    if (d) mainAct(d);
  };
  $$('#devActions [data-act]').forEach((b) => {
    b.onclick = (e) => {
      const d = devices().find((x) => x.id === st.sel);
      if (!d) return;
      const a = b.dataset.act;
      if (a === 'more') { e.stopPropagation(); closePops(); openModal('#toolsModal', '#toolsList button'); return; }
      if (a === 'terminal') connectDev(d, { term: true }); // Terminal remote: jendela terminal tanpa layar (term.js)
      else if (b.dataset.cancel === d.id) cancelWake(d); // tombolnya sedang "Batal"
      else mainAct(d);
    };
  });
  $$('#toolsModal [data-pw]').forEach((b) => {
    b.onclick = () => {
      closeModal('#toolsModal');
      const d = devices().find((x) => x.id === st.sel);
      if (!d) return;
      if (b.dataset.pw === 'go') connectDev(d);
      else if (b.dataset.pw === 'terminal') connectDev(d, { term: true });
      else askPower(d, b.dataset.pw);
    };
  });
  $$('[data-view]').forEach((b) => { b.onclick = () => show(b.dataset.view); });

  // menu ⋮ perangkat
  $('#devMenuBtn').onclick = (e) => {
    e.stopPropagation();
    const d = devices().find((x) => x.id === st.sel);
    if (!d) return;
    const m = $('#devMenu');
    m.innerHTML = '';
    const item = (icon, text, fn, cls) => {
      const b = el('button', cls || ''); b.type = 'button';
      b.append(svgUse(icon), el('span', '', text));
      b.onclick = () => { closePops(); fn(); };
      m.append(b);
    };
    const s = savedOf(d.id) || {};
    item('i-copy', tr('Salin ID'), () => copyText(d.id));
    item('i-star-o', s.fav ? tr('Hapus dari favorit') : tr('Jadikan favorit'), () => { upsert(d.id, { fav: !s.fav, name: s.name || d.name }); render(true); });
    item('i-edit', tr('Ganti nama'), () => openRename(d));
    item('i-info', tr('Detail perangkat'), () => openInfo(d));
    if (WEB && onPC) item('i-remote', isSelf(d) ? tr('Bukan PC yang saya pakai') : tr('Ini PC yang saya pakai'), () => markSelf(d, !isSelf(d)));
    if (hasPw(s)) item('i-lock', tr('Lupakan password tersimpan'), () => { forgetPw(s); persist(); toast(tr('Password dilupakan')); });
    if (canWake(d)) item('i-power', tr('Nyalakan, lalu sambungkan'), () => connectDev(d));
    if (savedOf(d.id)) {
      m.append(el('hr'));
      item('i-trash', tr('Hapus dari daftar'), () => removeDev(d), 'warn');
    }
    togglePop('#devMenu');
  };

  $('#rnInput').addEventListener('input', rnCount);
  $('#rnClear').onclick = () => { $('#rnInput').value = ''; rnCount(); $('#rnInput').focus(); };
  $('#ifRename').onclick = () => { const d = st.info; if (d) { closeModal('#infoModal'); openRename(d); } };
  $('#ifRemove').onclick = () => { const d = st.info; if (d) { closeModal('#infoModal'); removeDev(d); } };
  $('#allGrp').onclick = () => { const c = $('#allGrid').classList.toggle('collapsed'); $('#allGrp').classList.toggle('collapsed', c); $('#allGrp').setAttribute('aria-expanded', String(!c)); };

  $('#rnForm').addEventListener('submit', (e) => {
    e.preventDefault();
    const d = st.rename; if (!d) return;
    const s = savedOf(d.id) || {};
    upsert(d.id, { alias: $('#rnInput').value.trim(), name: s.name || d.name });
    closeModal('#rnModal');
    render(true);
  });

  // peluncur cepat
  const appsDev = () => st.apps && devices().find((x) => x.id === st.apps.id);
  $('#qlFind').oninput = () => listApps();
  $('#qlFind').onkeydown = (e) => { // Enter mencentang satu-satunya yang cocok, bukan menutup dialognya
    if (e.key !== 'Enter') return;
    e.preventDefault();
    const rows = $$('#qlList .ql-row').filter((x) => !x.hidden);
    if (rows.length === 1) rows[0].querySelector('input').click(); // bukan barisnya: itu memindahkan fokus ke kotaknya
  };
  $('#qlForm').addEventListener('submit', (e) => {
    e.preventDefault();
    const d = appsDev(), pick = st.apps && st.apps.pick;
    if (!d || !pick.size) return;
    closeModal('#qlModal');
    addQuick(d, appLists.get(d.id).filter((x) => pick.has(x.target)));
  });
  $('#qlOwn').onclick = () => { closeModal('#qlModal'); openModal('#qoModal', '#qlName'); };
  $('#qoForm').addEventListener('submit', (e) => {
    e.preventDefault();
    const d = appsDev();
    if (!d) return;
    closeModal('#qoModal');
    addQuick(d, [{ name: $('#qlName').value.trim(), target: $('#qlTarget').value.trim() }]);
    $('#qlName').value = ''; $('#qlTarget').value = '';
  });

  // PC ini
  function newPassword() { localPost('/api/local/newpass').then(() => { refresh(); toast(tr('Password baru dibuat')); }); }
  $$('[data-me]').forEach((b) => {
    b.onclick = () => {
      closePops();
      const a = b.dataset.me;
      if (!S.local && a !== 'quit') return;
      if (a === 'copyid') copyText(S.local.id);
      else if (a === 'copypw') { if (acctOnly()) toast(ACCT_ONLY_PW); else copyText(S.local.password); }
      else if (a === 'copyboth') copyText(acctOnly() ? 'ID: ' + fmtID(S.local.id) : 'ID: ' + fmtID(S.local.id) + '\nPassword: ' + S.local.password);
      else if (a === 'togglepw') { st.showPw = !st.showPw; render(true); }
      else if (a === 'newpw') newPassword();
      else if (a === 'quit') post({ cmd: 'quit' });
    };
  });
  $('#pwToggle').onclick = () => { st.showPw = !st.showPw; render(true); };
  $('#meAuto').onchange = (e) => localPost('/api/local/autostart', { on: e.target.checked }).then(refresh);
  document.addEventListener('visibilitychange', () => { if (document.hidden && st.showPw) { st.showPw = false; render(true); } });

  // mulai sesi: memakai logika form lama (termasuk alamat IP)
  $('#stTarget').addEventListener('input', (e) => {
    const v = e.target.value;
    if (/^[\d\s]+$/.test(v)) { const f = fmtID(v); if (f !== v) e.target.value = f; }
  });
  $('#stForm').addEventListener('submit', (e) => {
    e.preventDefault();
    if (st.busy || st.formBusy) return;
    const pc = isAddr($('#stTarget').value) ? '' : rawID($('#stTarget').value);
    if (pc && selfStop(devices().find((x) => x.id === pc) || { id: pc }, () => $('#stForm').requestSubmit())) return;
    $('#fid').value = $('#stTarget').value;
    $('#fpw').value = $('#stPass').value;
    // alamat IP: ID-nya baru diketahui sesudah PC itu menjawab (formTarget). Selama kosong, kabar jendela sesi lain bukan untuk form ini
    const to = $('#stTarget').value.trim();
    st.formBusy = true; st.formId = isAddr(to) ? '' : rawID(to);
    st.formPw = !!$('#stPass').value; st.formBase = isAddr(to) ? 'ws://' + hostPort(to) : undefined;
    clearTimeout(st.formTimer);
    st.formTimer = setTimeout(() => { // pengaman: tidak ada kabar sama sekali dari jendela sesi
      if (!st.formBusy) return;
      st.formBusy = false; st.formId = '';
      setFormStatus(tr('Tidak ada kabar dari jendela sesi. Coba lagi.'), true);
      $('#stForm .go').disabled = false;
    }, 120000);
    $('#stForm .go').disabled = true;
    setFormStatus(tr('Menyambungkan…'));
    $('#form').requestSubmit();
  });

  // pengaturan: tab + kontrol
  $$('#vSet .tab').forEach((t) => {
    t.onclick = () => { st.setTab = t.dataset.tab; stopRec(); render(true); };
    t.onkeydown = (e) => {
      if (e.key !== 'ArrowRight' && e.key !== 'ArrowLeft') return;
      const tabs = $$('#vSet .tab'), i = tabs.indexOf(t);
      const n = tabs[(i + (e.key === 'ArrowRight' ? 1 : tabs.length - 1)) % tabs.length];
      st.setTab = n.dataset.tab; stopRec(); render(true); n.focus();
    };
  });
  $('#setAuto').onchange = (e) => localPost('/api/local/autostart', { on: e.target.checked }).then(refresh, refresh);
  // sakelar yang langsung disimpan ke config.json
  const setSwitch = (sel, key, onTxt, offTxt) => {
    $(sel).onchange = async (e) => {
      const on = e.target.checked;
      const err = await saveSettings({ [key]: on });
      toast(err || (on ? onTxt : offTxt));
    };
  };
  setSwitch('#setAwake', 'keepAwake', tr('PC ini tidak akan tidur, juga di layar login dan setelah aplikasi ditutup selama layanan FarGrip terpasang'), tr('PC ini boleh tidur seperti biasa'));
  setSwitch('#setAwayLock', 'awayLock', tr('Layar PC ini boleh mati dan terkunci kalau sesinya ditinggal 15 menit'), tr('Layar PC ini dijaga menyala sampai sesi terakhir yang boleh mengendalikan berakhir, jadi PC ini bisa tidak terkunci sendiri'));
  setSwitch('#setAcct', 'allowAccountAccess', tr('Perangkat dengan akun yang sama bisa meremote PC ini tanpa password'), tr('Akses dari akun yang sama dimatikan. Perangkat akun lain perlu password'));
  setSwitch('#setAllow', 'allowRemote', tr('PC ini bisa diremote lagi'), tr('PC ini menolak semua koneksi remote baru'));
  setSwitch('#setFiles', 'allowFiles', tr('PC yang meremote bisa mengirim file ke PC ini'), tr('Kiriman file ke PC ini ditolak'));
  setSwitch('#setPrivBlock', 'privacyBlock', tr('Keyboard dan mouse PC ini sekarang boleh diblokir dari jauh'), tr('Keyboard dan mouse PC ini tidak bisa lagi diblokir dari jauh'));
  setSwitch('#setLock', 'lockOnDisconnect', tr('PC ini dikunci setelah sesi remote terakhir berakhir'), tr('Penguncian otomatis dimatikan'));
  // Tema: disimpan di penyimpanan halaman (bukan config PC), langsung berlaku di dasbor, dialog, dan jendela sesi yang terbuka
  function themeUI() {
    const pref = bdTheme.pref(), dark = bdTheme.isDark();
    $('#menuThemeText').textContent = dark ? tr('Mode terang') : tr('Mode gelap');
    $('#menuThemeIc').setAttribute('href', dark ? '#i-sun' : '#i-moon');
    $('#setTheme').value = pref;
    $('#setThemeDesc').textContent = (pref === 'system' ? (dark ? tr('Mengikuti tema aplikasi di Windows (sekarang gelap).') : tr('Mengikuti tema aplikasi di Windows (sekarang terang).'))
      : pref === 'dark' ? tr('Dasbor dan dialog selalu gelap.') : tr('Dasbor dan dialog selalu terang.')) + ' ' + tr('Jendela sesi remote selalu gelap.');
  }
  $('#setTheme').onchange = (e) => {
    bdTheme.set(e.target.value);
    toast(e.target.value === 'system' ? tr('Tema mengikuti Windows') : e.target.value === 'dark' ? tr('Mode gelap dipakai') : tr('Mode terang dipakai'));
  };
  // Bahasa: satu per halaman, jadi yang baru berlaku sesudah dasbor dimuat ulang. Tandanya (sekali pakai) berisi pilihannya
  // dan sesi yang sudah terlihat, supaya sesudah dimuat ulang yang terbuka Pengaturan lagi; juga PC yang sedang dibangunkan.
  const LANG_SWITCHED = 'bd.langSwitched';
  $('#setLang').value = bdLang.lang;
  $('#setLang').onchange = (e) => {
    const v = e.target.value;
    if (v === bdLang.lang) return;
    const no = (text) => { e.target.value = bdLang.lang; toast(text); };
    if (st.approve) { // memuat ulang menghilangkan pertanyaannya; dialognya bisa saja sudah tertutup tanpa dijawab
      no(tr('Jawab dulu permintaan sambungan yang sedang menunggu, lalu ganti bahasa.'));
      openModal('#apModal', '#apDeny');
      return;
    }
    if (!bdLang.set(v)) { no(tr('Pilihan bahasa tidak bisa disimpan di PC ini.')); return; }
    post({ cmd: 'lang', text: v });
    try { sessionStorage.setItem(LANG_SWITCHED, JSON.stringify({ lang: v, seen: [...st.liveSeen], wake: [...st.wake].filter(([, w]) => !w.on) })); } catch { /* */ }
    location.reload();
  };
  function afterSwitch() {
    let s = null;
    try { s = JSON.parse(sessionStorage.getItem(LANG_SWITCHED)); sessionStorage.removeItem(LANG_SWITCHED); } catch { /* */ }
    if (!s) return false;
    st.view = 'set';
    st.liveSeen = new Set(s.seen);
    st.wake = new Map(s.wake);
    if (s.lang !== bdLang.lang) bdLang.set(bdLang.lang); // tidak berhasil dimuat: pilihannya ikut kembali, sama dengan isi kotaknya
    toast(s.lang === bdLang.lang ? tr('Bahasa diganti') : tr('Bahasa Inggris tidak berhasil dimuat, jadi dasbor tetap berbahasa Indonesia. Coba lagi nanti.'));
    return true;
  }
  // baris yang baru dipakai: di tengah layar dan terfokus, sesudah isi Pengaturan ada
  function showLangRow() {
    if (st.view !== 'set') return;
    $('#setLang').focus({ preventScroll: true });
    $('#setLang').closest('.set-row').scrollIntoView({ block: 'center' });
  }
  $('#setClose').onchange = async (e) => {
    const err = await saveSettings({ closeQuit: e.target.value === 'quit' });
    toast(err || (e.target.value === 'quit' ? tr('Tombol × sekarang menutup FarGrip') : tr('Tombol × sekarang menyembunyikan ke tray')));
  };
  setSwitch('#setAutoUpd', 'autoUpdate', tr('Update akan dipasang otomatis saat PC ini tidak dipakai'), tr('Update otomatis dimatikan'));
  $('#setDiag').onchange = (e) => setDiag(e.target.checked);
  $('#setDiagView').onclick = () => openDiag(false);
  $('#setReport').onclick = openReport;
  setSwitch('#setDrop', 'dropZone', tr('Selama diremote, seret file ke jendela ini untuk mengirimnya'), tr('Area lepas file dimatikan'));
  setSwitch('#setClip', 'clipInvite', tr('ID dan password yang disalin akan dikenali'), tr('Deteksi undangan dimatikan'));
  $('#setWake').onchange = async (e) => {
    const on = e.target.checked, err = await saveSettings({ wakeOnLan: on });
    if (err || !on) toast(err || tr('PC ini tidak lagi bisa dinyalakan dari jauh'));
    else toast(tr('PC ini bisa dinyalakan dari PC lain di akunmu (bila kartu jaringannya mendukung)'), tr('Siapkan dan uji'), () => openPrep(), 9000);
  };
  setSwitch('#setRelay', 'wakeRelay', tr('PC ini membantu menyalakan PC lain di akunmu yang satu jaringan'), tr('PC ini tidak lagi meneruskan sinyal menyala'));
  $('#setWakeCheck').onclick = () => openPrep();
  $('#setVerify').onchange = async (e) => {
    const v = e.target.value;
    const err = await saveSettings({ verify: v });
    if (!err && S.local) { S.local.verify = v; render(true); } // kartu PC ini langsung ikut, tanpa menunggu muat ulang
    // minta izin hanya berlaku untuk ID + password (askThen di host_windows.go)
    const acct = st.acct.loggedIn && (st.cfg || {}).allowAcct !== false ? '. ' + tr('Perangkat di akunmu tetap masuk tanpa ditanya.') : '';
    toast(err || ({ '': tr('Sambungan masuk cukup memakai ID dan password'), 'pw+ask': tr('Setelah password benar, sambungan masuk harus disetujui di PC ini') + acct,
      ask: tr('Sambungan masuk tidak butuh password, tapi harus disetujui di PC ini') + acct,
      acct: tr('Hanya perangkat yang masuk ke akun kamu yang bisa meremote PC ini; ID + password ditolak') })[v]);
  };
  $('#setRotate').onchange = async (e) => {
    const on = e.target.value === '1';
    const err = await saveSettings({ rotatePassword: on });
    toast(err || (on ? tr('Password diganti otomatis setiap sesi remote selesai') : tr('Password tetap sampai kamu menggantinya')));
  };
  $('#setDirPick').onclick = () => post({ cmd: 'pickdir', text: (st.cfg && st.cfg.fileDir) || '' });
  window.bdPickedDir = async (p) => {
    if (!p) return;
    const err = await saveSettings({ fileDir: p });
    toast(err || tr('File yang diterima sekarang disimpan di folder itu'));
  };
  $('#setDirOpen').onclick = () => localPost('/api/local/openfiles').then((r) => { if (r && r.error) toast(r.error); }, () => toast(tr('Folder tidak bisa dibuka')));
  $('#setDirReset').onclick = async () => {
    const err = await saveSettings({ fileDir: '' });
    toast(err || tr('Kembali ke folder bawaan'));
  };
  $('#setForget').onclick = () => {
    const n = saved.filter(hasPw).length;
    $('#cfTitle').textContent = tr('Lupakan semua password tersimpan?');
    $('#cfText').textContent = tr('Password {n} PC lain dihapus dari PC ini. Saat menyambung lagi, password perlu diketik ulang.', { n });
    const b = $('#cfGo');
    b.textContent = tr('Lupakan');
    b.classList.add('danger');
    st.confirm = () => { for (const x of saved) forgetPw(x); persist(); render(true); toast(tr('Password tersimpan sudah dilupakan')); };
    openModal('#cfModal', '#cfModal [data-close]');
  };
  $('#setSysKeys').onchange = (e) => {
    localStorage.setItem('bd.syskeys', e.target.checked ? '1' : '0');
    toast(e.target.checked ? tr('Tombol sistem diteruskan ke PC remote') : tr('Tombol sistem tetap di PC ini'));
  };
  // tombol fungsi: rekam kombinasi baru
  $('#hkReset').onclick = () => { hkReset(); st.hkRec = ''; renderHotkeys(); toast(tr('Tombol fungsi kembali ke bawaan')); };
  $('#lkAdd').onchange = (e) => {
    const v = e.target.value; e.target.value = '';
    if (v === 'rec') { st.lkRec = true; st.lkMsg = ''; renderLocalKeys(); return; }
    lkAdd(v);
  };
  window.addEventListener('keydown', (e) => {
    if (!st.lkRec || S.connected) return;
    e.preventDefault(); e.stopPropagation();
    if (e.code === 'Escape' && !e.ctrlKey && !e.altKey && !e.shiftKey) { st.lkRec = false; renderLocalKeys(); return; }
    const c = lkCombo(e);
    if (!c) return;
    if (c !== 'MetaLeft' && !e.ctrlKey && !e.altKey && !e.metaKey && !/^F\d+$/.test(e.code)) { st.lkMsg = tr('Pakai Ctrl, Alt atau Win, mis. Ctrl+Alt+T'); renderLocalKeys(); return; }
    st.lkRec = false; lkAdd(c);
  }, true);
  document.addEventListener('mousedown', (e) => { if (st.lkRec && !e.target.closest('#lkList, #lkAdd')) { st.lkRec = false; renderLocalKeys(); } });
  window.addEventListener('keydown', (e) => {
    if (!st.hkRec || S.connected) return;
    e.preventDefault(); e.stopPropagation();
    const id = st.hkRec, plain = !e.ctrlKey && !e.altKey && !e.shiftKey && !e.metaKey;
    if (e.code === 'Escape' && plain) { stopRec(); return; }
    const map = { ...hkMap() };
    if ((e.code === 'Backspace' || e.code === 'Delete') && plain) {
      map[id] = ''; hkSave(map); stopRec(); toast(tr('Tombol dikosongkan')); return;
    }
    const c = hkCombo(e);
    if (!c) return; // baru modifier: tunggu tombol utamanya
    if (!e.ctrlKey && !e.altKey && !/^F\d+$/.test(e.code)) { st.hkMsg = tr('Pakai Ctrl atau Alt, mis. Ctrl+Alt+F'); renderHotkeys(); return; }
    const other = HOTKEYS.find((h) => h.id !== id && map[h.id] === c);
    if (other) map[other.id] = '';
    map[id] = c; hkSave(map); stopRec();
    toast(other ? tr('Disimpan. "{name}" sekarang tanpa tombol.', { name: other.name }) : tr('Tombol fungsi disimpan'));
  }, true);
  document.addEventListener('mousedown', (e) => { if (st.hkRec && !e.target.closest('[data-hk]')) stopRec(); });
  // hub / TURN
  function editNet(k) {
    const c = st.cfg || {};
    st.netKey = k;
    const T = {
      hub: [tr('Hub publik'), tr('Alamat hub FarGrip di VPS, supaya PC ini bisa diremote lewat internet.') + ' '
        + (hubNoAcct() ? tr('Selama kosong, PC ini tetap di hub bawaan FarGrip sampai kamu memilih "Lepas dari hub".')
          : st.acct.loggedIn && c.hub && S.local && S.local.hubDef ? tr('Alamat ini sama dengan hub bawaan FarGrip, jadi mengosongkannya tidak memutus PC ini.')
          : st.acct.loggedIn && c.hub ? tr('PERHATIAN: kalau dikosongkan, PC ini keluar dari akun dan hanya bisa diremote dari jaringan yang sama.')
            : st.acct.loggedIn && S.local && S.local.hub ? tr('Selama kosong, PC ini memakai hub bawaan FarGrip lewat akun kamu. Supaya tidak terdaftar di hub mana pun, keluar dari akun.')
              : tr('Kosongkan kalau cukup satu jaringan.')), 'https://desk.domainmu.com', tr('Alamat hub')],
      turn: [tr('TURN server'), tr('Perantara saat koneksi langsung gagal. Format turn:alamat:port|user|password. Kosongkan kalau tidak dipakai.'), 'turn:1.2.3.4:3478|user|pass', tr('Alamat TURN')],
      proxy: [tr('Proxy'), tr('Hub, akun, dan unduhan lewat proxy ini; jaringan lokal tetap langsung. Gambar sesi (WebRTC) tidak lewat proxy. Format http://alamat:port atau socks5://alamat:port. Kosongkan kalau tidak dipakai.'), 'socks5://127.0.0.1:1080', tr('Alamat proxy')],
    }[k];
    $('#netTitle').textContent = T[0];
    $('#netText').textContent = T[1];
    $('#netInput').value = c[k] || '';
    $('#netInput').placeholder = T[2];
    $('#netInput').setAttribute('aria-label', T[3]);
    $('#netErr').hidden = true;
    openModal('#netModal', '#netInput');
  }
  $('#setHubEdit').onclick = () => editNet('hub');
  $('#setTurnEdit').onclick = () => editNet('turn');
  $('#setProxyEdit').onclick = () => editNet('proxy');
  $('#netForm').addEventListener('submit', async (e) => {
    e.preventDefault();
    const err = await saveSettings({ [st.netKey]: $('#netInput').value });
    if (err) { $('#netErr').textContent = err; $('#netErr').hidden = false; $('#netInput').focus(); return; }
    closeModal('#netModal');
    toast(st.netKey === 'hub' ? !$('#netInput').value.trim() ? tr('Disimpan. Alamat hub dikosongkan.') : tr('Disimpan. PC ini langsung tersambung ke hub itu.') // tanpa mulai ulang (No. 4)
      : st.cfg.restart ? tr('Disimpan. Berlaku setelah FarGrip dimulai ulang.') : tr('Disimpan'));
  });
  $('#setRestartBtn').onclick = () => post({ cmd: 'restart' });

  // Bantuan / Tentang / Cek update
  $('#helpLog').onclick = () => localPost('/api/local/openlog').catch(() => toast(tr('Layanan lokal tidak menjawab')));
  $('#helpReport').onclick = () => { closeModal('#helpModal'); openReport(); };
  function openAbout() {
    const L = S.local || {}, box = $('#aboutRows');
    $('#aboutRules').hidden = !rulesApply();
    box.innerHTML = '';
    const row = (k, v) => { const r = el('div', 'ib-row'); r.append(el('span', '', k), el('b', '', v || '—')); box.append(r); };
    if (DROID) {
      row(tr('Versi'), DROID.version());
      row(tr('Hub'), location.host);
      openModal('#aboutModal', '#aboutModal [data-close]');
      return;
    }
    row(tr('Versi'), L.version === 'dev' ? tr('dev (build pengembangan)') : L.version);
    row(tr('ID PC ini'), L.id ? fmtID(L.id) : '');
    row(tr('Hub'), L.hub || tr('Hanya jaringan lokal'));
    row(tr('Encoder video'), L.encoder || tr('Belum ada (ffmpeg belum terpasang)'));
    openModal('#aboutModal', '#aboutModal [data-close]');
  }
  // Aturan layanan bawaan (/terms dan /privacy): hanya untuk yang memakai server itu. Server lain punya pengelola dan aturannya sendiri.
  const rulesApply = () => (APP ? !!(S.local && S.local.site && (!S.local.hub || S.local.hub === S.local.site))
    : /(^|\.)fargrip\.(com|premanhosting\.com)$/.test(location.hostname));
  for (const a of document.querySelectorAll('[data-rule]')) {
    a.onclick = (e) => {
      if (!APP) return;
      e.preventDefault();
      localPost('/api/local/site', { page: a.dataset.rule }).catch(() => toast(tr('Layanan lokal tidak menjawab')));
    };
  }
  // di jendela aplikasi, browser PC-nya yang membuka kode sumbernya; di web dan HP cukup tautannya
  $('#aboutSrc').onclick = (e) => {
    if (!APP) return;
    e.preventDefault();
    localPost('/api/local/opensource').catch(() => toast(tr('Layanan lokal tidak menjawab')));
  };
  // lisensi.txt (tools/licences): tiap bagian diawali judul dan jenis lisensinya di antara dua garis "="
  $('#aboutLic').onclick = async () => {
    const box = $('#licList');
    closeModal('#aboutModal');
    openModal('#licModal', '#licModal [data-close]');
    if (box.childElementCount) return;
    const all = await fetch('lisensi.txt').then((r) => (r.ok ? r.text() : ''), () => ''); // i18n-ok: nama berkas
    const p = all.replace(/\r/g, '').split(/^={20,}\n(.+) \[(.+)\]\n={20,}\n/m), rows = [];
    for (let i = 1; i < p.length; i += 3) {
      const d = el('details', 'lic'), s = el('summary');
      s.append(el('span', '', p[i]), el('small', '', p[i + 1]));
      d.append(s, el('pre', '', p[i + 2].trim()));
      rows.push(d);
    }
    if (rows.length) box.replaceChildren(...rows); else box.textContent = tr('Lisensinya belum bisa dibuka. Coba lagi sebentar lagi.');
  };
  async function updLoad(check) {
    let u = null;
    try { const r = await localGet('/api/local/update' + (check ? '?check=1' : ''), check ? HUB_WAIT : LOCAL_WAIT); if (r.ok) u = r.body; } catch { /* */ }
    return u;
  }
  function updRender(u) {
    updBanner(u);
    const t = $('#updText'), go = $('#updGo');
    $('#updErr').textContent = trHost((u && u.error) || '');
    go.hidden = true;
    if (!u) { t.textContent = tr('Layanan lokal tidak menjawab.'); return; }
    if (u.ready) { t.textContent = tr('Versi {v} sudah terpasang. Mulai ulang FarGrip untuk memakainya (sesi remote yang jalan akan terputus).', { v: u.latest }); go.textContent = tr('Mulai ulang sekarang'); go.hidden = false; go.dataset.act = 'restart'; return; }
    if (u.busy) { t.textContent = tr('Mengunduh versi {v}… {pct}%', { v: u.latest, pct: u.progress || 0 }); return; }
    if (u.dev) { t.textContent = tr('Ini build pengembangan (dev), jadi tidak dibandingkan dengan versi rilis.') + (u.latest ? ' ' + tr('Versi rilis terbaru di hub: {v}.', { v: u.latest }) : ''); return; }
    if (u.newer) {
      t.textContent = tr('Versi {v} tersedia (sekarang {kini}).', { v: u.latest, kini: u.current }) + ' ' + (u.installed
        ? tr('Layanan FarGrip yang mengunduh dan memasangnya, setelah tanda tangan rilisnya dicek.')
        : tr('Berkasnya diunduh dari hub dan dicek keasliannya sebelum dipasang.'));
      go.textContent = tr('Pasang update'); go.hidden = false; go.dataset.act = 'install'; return;
    }
    t.textContent = u.error ? tr('Versi sekarang: {v}.', { v: u.current }) : tr('FarGrip sudah versi terbaru ({v}).', { v: u.current });
  }
  async function openUpdate() {
    $('#updText').textContent = tr('Memeriksa…'); $('#updErr').textContent = ''; $('#updGo').hidden = true;
    openModal('#updModal', '#updModal [data-close]');
    updRender(await updLoad(true));
  }
  $('#updGo').onclick = async () => {
    const act = $('#updGo').dataset.act;
    if (act === 'restart') { await localPost('/api/local/update', { action: 'restart' }).catch(() => {}); return; }
    await localPost('/api/local/update', { action: 'install' }).catch(() => {});
    $('#updGo').hidden = true;
    for (let i = 0; i < 600 && !$('#updModal').hidden; i++) {
      const u = await updLoad(false);
      updRender(u);
      if (!u || !u.busy) break;
      await new Promise((x) => setTimeout(x, 1000));
    }
  };

  // ---- pemberitahuan "update tersedia": aplikasi mengecek hub di latar (2 menit setelah dibuka, lalu tiap 6 jam);
  // dasbor membaca hasilnya dan menawarkan pemasangan tanpa uninstall/install ulang ----
  const UPD_SKIP = 'bd.updSkip'; // versi yang dijawab "Nanti": tidak ditawarkan lagi sampai ada versi yang lebih baru
  let updFail = ''; // kabar gagal dari jawaban terakhir, apa adanya dari Go
  let updLater = ''; // kabar gagal yang dijawab "Nanti": tidak tampil lagi sampai kabarnya atau versi di hub berganti
  // Tombol "Update" bertitik merah di title bar: tampil selama ada versi baru (juga setelah banner dijawab "Nanti"),
  // saat memasang, dan saat tinggal mulai ulang; klik = dialog update. Menu "Cek update" ikut bertitik merah.
  function updButton(u) {
    const b = $('#tbUpd');
    const on = !!(u && !u.dev && (u.newer || u.busy || u.ready));
    b.hidden = !on;
    $('#menuUpdDot').hidden = !on;
    $('#menuUpdText').textContent = !on ? tr('Cek update') : u.ready ? tr('Mulai ulang untuk update') : tr('Update tersedia ({v})', { v: u.latest });
    if (!on) return;
    $('#tbUpdText').textContent = u.ready ? tr('Mulai ulang') : u.busy ? tr('Memasang {pct}%', { pct: u.progress || 0 }) : tr('Update');
    b.title = u.ready ? tr('Update {v} sudah terpasang: mulai ulang FarGrip untuk memakainya', { v: u.latest })
      : u.busy ? tr('Memasang update {v}', { v: u.latest }) : tr('FarGrip {v} tersedia (sekarang {kini})', { v: u.latest, kini: u.current });
    b.setAttribute('aria-label', b.title);
  }
  $('#tbUpd').onclick = () => openUpdate();
  function updBanner(u) {
    updButton(u);
    const b = $('#updBanner'), go = $('#updBannerGo');
    let text = '', act = '';
    // Update yang tidak berhasil, siapa pun yang memulainya: juga yang otomatis, dan yang baru ketahuan sesudah dimulai ulang.
    // newer = false: menurut hub versi ini sudah yang terbaru, jadi tidak ada lagi yang perlu diulang.
    const fail = updFail = (u && u.newer !== false && u.failed) || '';
    if (u && !u.dev) {
      if (u.ready) { text = tr('Update FarGrip {v} sudah terpasang. Mulai ulang untuk memakainya (sesi remote yang jalan akan terputus).', { v: u.latest }); act = 'restart'; }
      else if (u.busy) text = tr('Memasang update FarGrip {v}… {pct}%', { v: u.latest, pct: u.progress || 0 });
      else if (fail && fail + (u.latest || '') !== updLater) { text = trHost(fail); act = u.newer ? 'install' : 'check'; }
      else if (u.newer && localStorage.getItem(UPD_SKIP) !== u.latest) { text = tr('FarGrip {v} tersedia (sekarang {kini}).', { v: u.latest, kini: u.current }); act = 'install'; }
    }
    b.hidden = !text;
    $('#updBannerText').textContent = text;
    b.dataset.ver = (u && u.latest) || '';
    go.hidden = !act;
    go.dataset.act = act;
    go.textContent = act === 'restart' ? tr('Mulai ulang') : act === 'check' ? tr('Cek update') : fail ? tr('Coba lagi') : tr('Update sekarang');
    $('#updBannerLater').hidden = !act || act === 'restart';
  }
  async function updBannerRefresh() { updBanner(await updLoad(false)); }
  $('#updBannerGo').onclick = async () => {
    if ($('#updBannerGo').dataset.act === 'restart') { await localPost('/api/local/update', { action: 'restart' }).catch(() => {}); return; }
    if ($('#updBannerGo').dataset.act === 'check') { openUpdate(); return; }
    $('#updBannerGo').hidden = true; $('#updBannerLater').hidden = true;
    await localPost('/api/local/update', { action: 'install' }).catch(() => {});
    for (let i = 0; i < 900; i++) { // ikuti sampai selesai atau gagal (maks. 15 menit)
      const u = await updLoad(false);
      updBanner(u);
      if (!u || !u.busy) break;
      await new Promise((x) => setTimeout(x, 1000));
    }
  };
  $('#updBannerLater').onclick = () => {
    const v = $('#updBanner').dataset.ver;
    if (v) localStorage.setItem(UPD_SKIP, v); // kosong = hub belum dicek
    updLater = updFail + v;
    $('#updBanner').hidden = true;
  };

  // ---------- Wake-on-LAN: menyalakan PC akun yang sedang mati ----------
  // Sebelum mengirim, aplikasi memeriksa lewat siapa sinyalnya bisa sampai (wol.go, wolhub.go) dan mengatakannya di
  // dialog; sesudahnya kartu PC itu menampilkan hitungan, lalu "Menyala" atau daftar cek.
  const WAKE_MAX = 180000, WAKE_SHOW = 60000; // daftar cek setelah 3 menit; "Menyala" tampil 1 menit
  // Penjaga menerima satu perintah per 10 detik (wolhub.go). Yang ditolak karena itu (status 429) selama ini sesudah sinyal ke
  // PC yang sama tetap ditunggu: sinyalnya sudah dikirim. Dilebihkan sedikit untuk waktu tempuhnya.
  const WAKE_AGAIN = 15000;
  const wakePost = async (body) => {
    try {
      const res = await localFetch('/api/local/wol', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) });
      const r = hostErr(await res.json()) || { error: tr('Gagal') };
      if (r.error) r.often = res.status === 429;
      return r;
    } catch { return { error: tr('Layanan lokal tidak menjawab') }; }
  };
  // PC yang mati tetapi bisa dicoba dibangunkan; waking = percobaannya yang sedang berjalan ({ at, go }: go = pilihan sesi
  // yang dibuka begitu PC itu menyala)
  function canWake(d) { return !!d.wake && !d.on; }
  function waking(id) { const w = st.wake.get(id); return w && !w.on && !w.fail ? w : null; }
  const listNames = (n) => (n.length > 1 ? tr('{names} dan {last}', { names: n.slice(0, -1).join(', '), last: n[n.length - 1] }) : n[0] || '');
  function wakeNames(r) {
    const all = [...devices(), ...(r.guards || []), ...(st.guards || [])]; // yang bukan PC tidak ada di daftar perangkat
    const n = r.relays.map((id) => label(all.find((x) => x.id === id) || { id }));
    return n.length > 3 ? tr('{names}, dan {n} penjaga lain', { names: n.slice(0, 2).join(', '), n: n.length - 2 }) : listNames(n);
  }
  // penjaga yang dulu satu jaringan dengan PC itu, bila sekarang tidak ada yang cocok (oldMates di wolhub.go); null = tidak ada
  const wakeGuess = (r) => (r.guess && r.guess.length ? { relays: r.guess, guards: r.guards } : null);
  const BARE_WAKE = tr('Kamu masuk lewat Google, jadi PC lain di akunmu belum bisa membantu menyalakannya. Itu butuh password akun: buat atau masukkan di menu akun, di semua PC.');
  // r = hasil pemeriksaan. sure = pasti ada yang bisa mengirim di jaringan PC itu.
  function wakePlan(r) {
    const sure = r.here || r.net === 'same', guess = !sure && wakeGuess(r), via = wakeNames(guess || r);
    let text;
    if (r.here && r.net === 'same') text = tr('PC ini satu jaringan dengan PC itu, jadi sinyal menyala dikirim langsung dari sini, dan juga lewat {via}.', { via });
    else if (r.here) text = tr('PC ini satu jaringan dengan PC itu, jadi sinyal menyala dikirim langsung dari sini.');
    else if (r.net === 'same') text = tr('Sinyal menyala dikirim lewat {via}, yang sedang menyala di jaringan yang sama dengan PC itu.', { via });
    else if (guess) text = tr('Tidak ada penjaga menyala yang sekarang dikenali satu jaringan dengan PC itu, tapi dulu {via} satu jaringan dengannya. Mungkin routernya diganti selagi PC itu mati. Ini hanya dugaan: sinyal bisa dicoba lewat sana, dan berhasil hanya kalau masih satu jaringan.', { via })
      + (r.relays.length ? ' ' + tr('Sinyal juga dicoba lewat {via}, yang jaringannya belum diketahui.', { via: wakeNames(r) }) : '');
    else if (r.net === 'none') text = tr('Tidak ada penjaga yang menyala di jaringan PC itu, jadi sinyalnya hampir pasti tidak sampai. Penjaga = PC FarGrip lain di akunmu dengan "Bantu menyalakan PC lain" aktif di Pengaturan › Umum, atau perangkat Linux yang dipasangkan di sana. Nyalakan satu dulu di jaringan PC itu.');
    else if (r.net === 'old') text = tr('Server FarGrip-mu masih versi lama, jadi alamat kartu jaringan PC itu tidak bisa diperiksa dan PC ini tidak mengirim apa pun. Sinyal hanya bisa diteruskan PC lain di akunmu yang juga masih versi lama. Perbarui server dulu.');
    else text = tr('Belum diketahui siapa yang satu jaringan dengan PC itu.') + ' ' + (via
      ? tr('Sinyal dicoba lewat {via}; berhasil hanya kalau salah satunya ada di jaringan yang sama.', { via })
      : acctNoKey() ? tr('Sinyal hanya dikirim dari PC ini.') : tr('Tidak ada penjaga lain yang bisa membantu sekarang, jadi sinyal hanya dikirim dari PC ini.'));
    // tanpa kunci akun, PC lain tidak bisa memeriksa perintah bangun, jadi menolaknya walau sedang menyala
    if (!sure && r.net !== 'old' && acctOld()) text += ' ' + (via
      ? tr('Akunmu dari FarGrip versi lama, jadi PC lainnya di akunmu belum bisa membantu walau sedang menyala. Pilih "Buat password akun baru" di menu akun, lalu masuk lagi di semua PC.')
      : tr('Akunmu dari FarGrip versi lama, jadi PC lain di akunmu belum bisa membantu walau sedang menyala. Pilih "Buat password akun baru" di menu akun, lalu masuk lagi di semua PC.'));
    if (!sure && r.net !== 'old' && acctBare()) text += ' ' + BARE_WAKE;
    if (r.macs && r.macs.length) text += ' ' + (acctNoKey()
      ? tr('Alamat kartu jaringannya ({macs}) hanya menurut server dan belum bisa diperiksa PC ini. Lanjutkan hanya kalau kamu percaya server ini.', { macs: r.macs.join(', ') })
      : tr('Alamat kartu jaringannya ({macs}) hanya menurut server dan belum bisa diperiksa PC ini: PC itu memakai FarGrip versi lama, atau belum pernah online bersamaan dengan PC lain di akunmu sejak masuk akun. Lanjutkan hanya kalau kamu percaya server ini.', { macs: r.macs.join(', ') }));
    return { text, sure };
  }
  // go = pilihan sesi (seperti di connectDev) yang dibuka begitu PC itu menyala; kosong = hanya menyalakan
  async function wakeDev(d, go) {
    if (st.wakeAsk) return;
    st.wakeAsk = true;
    toast(tr('Memeriksa jaringan {name}…', { name: label(d) }));
    const r = await wakePost({ id: d.id, check: true });
    st.wakeAsk = false;
    if (r.error) { toast(r.error); return; }
    const p = wakePlan(r), b = $('#cfGo');
    if (p.sure && !(r.macs && r.macs.length)) { sendWake(d, r, go); return; } // tidak ada yang perlu ditanyakan: lewat siapa disebut sesudah terkirim
    if ($$('.modal').some((m) => !m.hidden)) { toast(tr('Tutup dialog yang terbuka, lalu coba nyalakan lagi')); return; } // jangan menimpa dialog lain
    $('#cfTitle').textContent = go ? tr('Nyalakan {name}, lalu sambungkan?', { name: label(d) }) : tr('Nyalakan {name}?', { name: label(d) });
    $('#cfText').textContent = p.text;
    b.textContent = !p.sure ? tr('Tetap coba') : trc('PC', 'Nyalakan');
    b.classList.remove('danger');
    st.confirm = () => sendWake(d, r, go);
    openModal('#cfModal', '#cfModal [data-close]');
    // tidak ada penjaga di sana: menambahkannya cukup satu klik dari sini (hub lama dan akun versi lama belum bisa)
    $('#cfAdd').hidden = p.sure || r.net === 'old' || (!!r.relays.length && !wakeGuess(r)) || !st.guards || acctNoKey();
  }
  $('#cfAdd').onclick = () => { closeModal('#cfModal'); st.confirm = null; showGuards(); openPair('guard'); };
  // PC mati yang disambungi: dibangunkan dulu. Bila sedang dibangunkan, sesinya ikut menunggu.
  function wakeThen(d, go) {
    const w = waking(d.id);
    if (!w) { wakeDev(d, go); return; }
    w.go = go;
    select(d.id);
  }
  function cancelWake(d) {
    const go = (st.wake.get(d.id) || {}).go;
    st.wake.delete(d.id);
    render(true);
    toast(go ? tr('Dibatalkan. {name} mungkin tetap menyala, tapi sesinya tidak dibuka.', { name: label(d) }) : tr('Dibatalkan. {name} mungkin tetap menyala.', { name: label(d) }));
  }
  // PC yang ditunggu sudah menyala: disambungkan seperti biasa. Dialog password tidak menimpa dialog yang sedang terbuka.
  function openAwake(d, go) {
    const s = savedOf(d.id) || {};
    if (viaAcct(d) || hasPw(s) || !$$('.modal').some((m) => !m.hidden)) connectDev(d, go);
    else sayAwake(d, go);
  }
  function sayAwake(d, go) {
    toast(tr('{name} sudah menyala', { name: label(d) }), tr('Sambungkan'), () => connectDev(devices().find((x) => x.id === d.id) || d, go), 20000);
  }
  // Ditunggu sejak sebelum dikirim: hub bisa baru menjawab sesudah 3 detik, dan PC-nya bisa sudah menyala atau tombol Batal
  // sudah ditekan sebelum itu.
  async function sendWake(d, seen, go) {
    const was = st.wake.get(d.id), first = st.signal.get(d.id);
    const w = { at: Date.now(), go: go || (waking(d.id) || {}).go };
    let done;
    const signal = { at: w.at, sent: new Promise((ok) => { done = ok; }) };
    const ours = () => st.wake.get(d.id) === w; // false = dibatalkan atau dicoba lagi sementara itu
    const fail = (text, ms) => {
      done(false);
      if (!ours() || w.on) return;
      if (was) st.wake.set(d.id, was); else st.wake.delete(d.id);
      render(true);
      toast(text, null, null, ms);
    };
    st.wake.set(d.id, w);
    if (go) select(d.id); else render(true);
    const again = first && w.at - first.at < WAKE_AGAIN;
    if (!again) st.signal.set(d.id, signal);
    const guess = !seen.here && seen.net !== 'same' && wakeGuess(seen);
    const r = await wakePost({ id: d.id, macs: seen.macs, old: seen.net === 'old', ...(guess ? { guess: true } : {}) });
    if (again && r.often && await first.sent) {
      done(false);
      w.at = first.at;
      if (ours() && !w.on) { render(true); toast(tr('Sinyal menyala ke {name} baru saja dikirim, jadi tidak dikirim lagi. PC itu ditunggu.', { name: label(d) }), null, null, 8000); }
      return;
    }
    if (again && !r.error) st.signal.set(d.id, signal);
    if (r.error) { fail(r.error); return; }
    // Penjaga yang memastikan disebut namanya; versi lama menuruti server tetapi tidak bisa memastikan, jadi hanya jumlahnya.
    const name = label(d), via = wakeNames(r), old = r.relayed - r.relays.length, silent = wakeNames(guess ? { relays: [...guess.relays, ...seen.relays], guards: seen.guards } : seen);
    const mute = r.local === 0, here = r.here && !mute; // mute = tidak satu paket pun keluar dari PC ini
    if (r.net === 'old' && !r.relayed) { fail(tr('Sinyal menyala tidak terkirim: server masih versi lama, dan tidak ada PC lain yang menyala di akunmu. Perbarui server dulu.'), 8000); return; }
    if (r.net !== 'old' && mute && !r.relayed) {
      fail(silent ? tr('Sinyal menyala tidak terkirim: jaringan atau firewall di PC ini menolaknya, dan {names} tidak memastikan sudah mengirimnya. Coba lagi sebentar lagi.', { names: silent })
        : tr('Sinyal menyala tidak terkirim: jaringan atau firewall di PC ini menolaknya, dan tidak ada PC lain yang bisa mengirimnya.'), 8000);
      return;
    }
    done(true);
    if (!ours() || w.on) return; // kabar yang lebih baru sudah tampil
    let text;
    if (r.net === 'old') text = tr('Server versi lama mengabari {n} PC lain, tapi hanya yang masih versi lama yang meneruskannya. PC ini tidak mengirim apa pun. Belum pasti {name} menyala.', { n: r.relayed, name });
    else if (guess && !(via && seen.relays.length)) text = via ? tr('Sinyal menyala dikirim ke {name} lewat {via}, yang dulu satu jaringan dengannya. Belum pasti sampai.', { name, via })
      : tr('{names} tidak memastikan sudah mengirim sinyalnya, mungkin baru saja mati. Coba lagi sebentar lagi.', { names: silent });
    else if (here) text = via ? tr('Sinyal menyala dikirim ke {name} langsung dari PC ini dan lewat {via}.', { name, via }) : tr('Sinyal menyala dikirim ke {name} langsung dari PC ini.', { name });
    else if (r.net === 'same' && via) text = tr('Sinyal menyala dikirim ke {name} lewat {via}.', { name, via });
    else if (r.net === 'same') text = silent ? tr('{names} tidak memastikan sudah mengirim sinyalnya, mungkin baru saja mati. Coba lagi sebentar lagi.', { names: silent })
      : tr('Penjaga di jaringan itu tidak memastikan sudah mengirim sinyalnya, mungkin baru saja mati. Coba lagi sebentar lagi.');
    else if (r.net === 'none') text = tr('Sinyal hanya dikirim dari PC ini. Tidak ada penjaga yang menyala di jaringan {name}, jadi kemungkinan besar tidak sampai.', { name });
    else {
      // lewat apa saja: PC ini (kecuali mute), PC yang disebut namanya (via), dan PC versi lama (n)
      const v = { via, n: old };
      if (!mute) text = via && old ? tr('Sinyal dikirim dari PC ini dan lewat {via} dan lewat {n} PC lain yang masih versi lama.', v) : via ? tr('Sinyal dikirim dari PC ini dan lewat {via}.', v)
        : old ? tr('Sinyal dikirim dari PC ini dan lewat {n} PC lain yang masih versi lama.', v) : tr('Sinyal dikirim dari PC ini.');
      else text = via && old ? tr('Sinyal dikirim lewat {via} dan lewat {n} PC lain yang masih versi lama.', v) : via ? tr('Sinyal dikirim lewat {via}.', v) : tr('Sinyal dikirim lewat {n} PC lain yang masih versi lama.', v);
      text += ' ' + tr('Belum pasti ada yang satu jaringan dengan {name}.', { name });
    }
    toast(text, null, null, 8000);
  }
  // bagian kartu PC: hitungan, "Menyala", atau daftar cek
  function renderWake(d) {
    const w = st.wake.get(d.id), pill = $('#devState');
    $('#devWake').hidden = !(w && w.fail);
    $('#devWakeOld').hidden = !acctOld();
    $('#devWakeBare').hidden = !acctBare();
    if (!w || w.fail) return;
    pill.className = 'pill' + (w.on ? '' : ' warn');
    pill.lastChild.textContent = w.on ? tr('Menyala') : tr('Menyalakan… {lama}', { lama: liveDur(Date.now() - w.at) });
  }
  function wakeTick() {
    if (!st.wake.size || S.connected) return;
    const list = devices(), now = Date.now(), ready = [];
    const blank = !st.acctKnown || (st.acct.loggedIn && st.guards === undefined); // sesudah dimuat ulang: daftarnya belum ada
    let redraw = false;
    for (const [id, w] of [...st.wake]) {
      const d = list.find((x) => x.id === id);
      if (blank && !(d && d.on)) continue; // atau baru daftar dari kali terakhir, yang belum tahu siapa yang menyala
      if (!d || (w.on && (!d.on || now - w.on > WAKE_SHOW))) { st.wake.delete(id); redraw = true; }
      else if (!w.on && d.on) {
        // sesudah 3 menit orangnya mungkin sudah pergi: sesinya ditawarkan, tidak dibuka sendiri
        if (w.go && (w.fail || now - w.at >= WAKE_MAX)) sayAwake(d, w.go); else if (w.go) ready.push([d, w.go]); else sayAwake(d, {});
        w.on = now; w.fail = false; redraw = true;
      }
      else if (!w.on && !w.fail && now - w.at >= WAKE_MAX) { w.fail = true; redraw = true; }
    }
    if (redraw) { render(true); for (const [d, go] of ready) openAwake(d, go); return; }
    const d = st.view === 'device' && list.find((x) => x.id === st.sel);
    if (d) renderWake(d);
  }
  setInterval(wakeTick, 1000);
  $('#devWakeRetry').onclick = () => { const d = devices().find((x) => x.id === st.sel); if (d) wakeDev(d, (st.wake.get(d.id) || {}).go); };
  $('#devWakeClose').onclick = () => { st.wake.delete(st.sel); render(true); };

  // ---------- HP dan penjaga yang bukan PC (bangun.go) ----------
  // Dipasangkan lewat tautan sekali pakai, yang hanya ada di dialognya: kode QR-nya dibuat di PC ini (qr.js), dan tautannya
  // tidak ditulis ke penyimpanan atau log mana pun.
  const GUARD_CMD = (link) => "fargrip-linux penjaga pasang '" + link + "'"; // i18n-ok: perintah untuk perangkat Linux (P2-PENJAGA)
  const kindText = (k) => (k === 'guard' ? tr('Perangkat Linux') : tr('HP atau browser'));
  const pcName = (x) => label(devices().find((y) => y.id === x.id) || x);
  // PC yang boleh dinyalakan tetapi kuncinya tidak dikenal penjaga g, jadi penjaga itu menolak perintahnya. Tiap PC
  // menandatangani dengan kunci pertamanya (wolkey.go). Kunci hanya diketahui selagi keduanya online, dan yang belum dikenal
  // PC ini sendiri belum ikut di tautan yang baru.
  function lacks(g) {
    if (!g.kids) return [];
    const me = st.acctDevs.find((x) => S.local && x.id === S.local.id);
    return st.acctDevs.filter((x) => x.wake && x.kids && x.kids[0] && !g.kids.includes(x.kids[0]) && !(me && me.kids && !me.kids.includes(x.kids[0])));
  }
  function guardSub(g) {
    if (g.again) return tr('{jenis}, harus dipasangkan ulang karena password akun sudah diganti', { jenis: kindText(g.kind) });
    if (g.online) return tr('{jenis}, menyala', { jenis: kindText(g.kind) });
    const v = { jenis: kindText(g.kind), ago: ago((g.last || 0) * 1000) };
    return g.kind === 'guard' ? tr('{jenis}, offline, terakhir dipakai {ago}', v) : tr('{jenis}, terakhir dipakai {ago}', v);
  }
  function renderGuards() {
    const on = !!st.acct.loggedIn, list = (on && st.guards) || [], bare = on ? st.bare.map(pcName) : [];
    $('#wkAdd').disabled = !on || !st.guards;
    const note = !on ? tr('Masuk akun dulu untuk memakai HP atau penjaga.')
      : st.hubOff ? tr('Daftar ini belum bisa dimuat dari server FarGrip, jadi mungkin sudah berubah.')
        : st.guards === null ? tr('Server FarGrip-mu masih versi lama. Perbarui server dulu untuk memakai HP atau penjaga.') : '';
    $('#wkNote').textContent = note;
    $('#wkNote').hidden = !note;
    $('#wkBare').textContent = bare.length ? tr('Tidak ada penjaga yang sedang menyala di jaringan: {names}. Selama itu, PC tersebut tidak bisa dinyalakan dari luar jaringannya.', { names: listNames(bare) }) : '';
    $('#wkBare').hidden = !bare.length;
    const rows = list.map((g) => { const miss = lacks(g).map(pcName); return { g, sub: guardSub(g), miss: miss.length ? tr('Belum bisa menyalakan {names}. Pasangkan ulang supaya bisa.', { names: listNames(miss) }) : '' }; });
    const box = $('#wkList'), key = JSON.stringify(rows.map((x) => [x.g.id, x.g.name, x.sub, x.miss]));
    if (box.dataset.k !== key) { // digambar ulang hanya bila berubah, supaya fokus di tombolnya tidak hilang
      box.dataset.k = key;
      box.innerHTML = '';
      for (const { g, sub, miss } of rows) {
        const r = el('div', 'set-row nest'), t = el('div', 'set-txt');
        r.dataset.guard = g.id;
        t.append(el('b', '', g.name), el('small', g.again ? 'warn' : '', sub));
        if (miss) t.append(el('small', 'warn', miss));
        r.append(t);
        if (g.again || miss) {
          const b = el('button', 'btn sm', tr('Pasangkan ulang')); b.type = 'button';
          b.setAttribute('aria-label', tr('Pasangkan ulang {name}', { name: g.name }));
          b.onclick = () => openPair(g.kind, g);
          r.append(b);
        }
        const x = el('button', 'ico'); x.type = 'button';
        x.title = tr('Keluarkan dari akun'); x.setAttribute('aria-label', tr('Keluarkan {name} dari akun', { name: g.name }));
        x.append(svgUse('i-trash'));
        x.onclick = () => dropGuard(g);
        r.append(x);
        box.append(r);
      }
    }
    if (st.setTab === 'umum') loadBare();
  }
  // PC di akun ini yang tidak punya penjaga menyala di jaringannya: ditanyakan ke hub per PC, hanya selama Pengaturan
  // terbuka dan hanya bila keadaannya berubah. Pemeriksaan tidak mengirim sinyal apa pun.
  async function loadBare() {
    const self = S.local && S.local.id, helps = !!st.cfg && st.cfg.wakeRelay !== false && !acctNoKey();
    const pcs = st.guards && !st.hubOff ? st.acctDevs.filter((x) => x.wake) : [];
    const key = JSON.stringify([owner, helps, pcs.map((x) => x.id), st.acctDevs.map((x) => [x.id, !!x.online]), (st.guards || []).map((g) => [g.id, g.online])]);
    if (key === st.bareKey) return;
    st.bareKey = key;
    const bare = [];
    for (const x of pcs) {
      const r = await wakePost({ id: x.id, check: true });
      if (st.bareKey !== key) return; // berubah selagi bertanya: yang baru sedang ditanyakan
      // here = PC ini satu jaringan dengannya: PC ini sendiri penjaganya, kecuali peran itu dimatikan
      if (r.net === 'none' && !(r.here && helps && x.id !== self)) bare.push({ id: x.id, name: x.name });
    }
    if (JSON.stringify(bare) !== JSON.stringify(st.bare)) { st.bare = bare; render(true); }
  }
  function showGuards() {
    st.setTab = 'umum';
    show('set');
    $('#wkRow').scrollIntoView({ block: 'center' });
  }
  function dropGuard(g) {
    $('#cfTitle').textContent = tr('Keluarkan {name} dari akun?', { name: g.name });
    $('#cfText').textContent = g.kind === 'guard' ? tr('Perangkat Linux itu langsung berhenti membantu menyalakan PC di akunmu. Untuk memakainya lagi, tambahkan sebagai yang baru.')
      : tr('HP atau browser itu langsung tidak bisa lagi menyalakan PC di akunmu. Untuk memakainya lagi, tambahkan sebagai yang baru.');
    const b = $('#cfGo');
    b.textContent = tr('Keluarkan');
    b.classList.add('danger');
    st.confirm = async () => {
      let r;
      try { r = await localPost('/api/local/account', { action: 'unpair', id: g.id }); } catch { r = { error: tr('Layanan lokal FarGrip tidak menjawab') }; }
      if (!r || r.error) { toast((r && r.error) || tr('Gagal')); return; }
      if (st.guards) st.guards = st.guards.filter((x) => x.id !== g.id);
      render(true);
      toast(tr('{name} dikeluarkan dari akun', { name: g.name }));
      loadAcctDevs();
    };
    openModal('#cfModal', '#cfModal [data-close]');
  }

  // Dialog memasangkan. st.pair = { kind, id, again, known, link, until, minutes, name }; id = baris yang dipasangkan ulang,
  // known = ID yang sudah ada sebelumnya. Hanya hidup selama dialognya terbuka (pairTick).
  function openPair(kind, g) {
    st.pair = { kind, id: g ? g.id : '', again: !!(g && g.again), known: (st.guards || []).map((x) => x.id), link: '' };
    $('#wkTitle').textContent = g ? tr('Pasangkan ulang {name}', { name: g.name }) : tr('Tambah HP atau penjaga');
    $('#wkKind').value = kind;
    $('#wkKind').disabled = !!g;
    $('#wkName').value = g ? g.name : '';
    $('#wkErr').textContent = '';
    renderPair();
    openModal('#wkModal', g ? '#wkGo' : '#wkName');
  }
  function renderPair() {
    const p = st.pair, on = !!p.link, guard = p.kind === 'guard';
    $('#wkKind').hidden = $('#wkName').hidden = on || !!p.over;
    $('#wkSub').hidden = !!p.over;
    $('#wkSub').textContent = on
      ? guard ? tr('Jalankan perintah ini di perangkat Linux itu. FarGrip untuk Linux harus sudah ada di sana.') + ' ' + tr('Di Docker, awali dengan "docker exec -i fargrip-penjaga".') : tr('Pindai kode ini dengan kamera HP, atau salin tautannya dan buka di browser yang dipasangkan.')
      : guard ? tr('Perangkat Linux yang selalu menyala di jaringan PC-mu, misalnya Raspberry Pi atau NAS, meneruskan sinyal menyala. Ia tidak bisa meremote. PC Windows tidak perlu ditambahkan: cukup masuk akun ini di FarGrip di sana.')
        : tr('HP atau browser itu bisa menyalakan PC di akunmu dari mana saja, tanpa aplikasi FarGrip. Ia tidak bisa meremote.');
    $('#wkName').placeholder = guard ? tr('mis. Raspberry Pi di rumah') : tr('mis. HP saya');
    const box = $('#wkQR'), qr = on && !guard && bdQR.path(p.link), ns = 'http://www.w3.org/2000/svg';
    box.hidden = !qr;
    box.innerHTML = '';
    if (qr) {
      const v = document.createElementNS(ns, 'svg'), d = document.createElementNS(ns, 'path');
      v.setAttribute('viewBox', '0 0 ' + qr.size + ' ' + qr.size);
      v.setAttribute('shape-rendering', 'crispEdges');
      d.setAttribute('d', qr.d);
      v.append(d);
      box.append(v);
    }
    $('#wkCmd').hidden = !on || !!qr; // tautan yang terlalu panjang untuk kode QR ditulis apa adanya
    $('#wkCmd').textContent = !on || qr ? '' : guard ? GUARD_CMD(p.link) : p.link;
    $('#wkOver').hidden = !p.over;
    $('#wkLeft').hidden = !on;
    if (on) pairLeft();
    $('#wkGo').hidden = on;
    $('#wkGo').textContent = p.over ? tr('Buat tautan baru') : tr('Buat tautan');
    $('#wkCopy').hidden = !on;
    $('#wkCopy').textContent = guard ? tr('Salin perintah') : tr('Salin tautan');
  }
  function pairLeft() {
    const p = st.pair;
    $('#wkLeft').textContent = tr('Hanya bisa dipakai sekali, selama {n} menit.', { n: p.minutes }) + ' ' + tr('Sisa waktu {lama}.', { lama: liveDur(p.until - Date.now()) });
  }
  function pairTick() {
    const p = st.pair;
    if (!p) return;
    if ($('#wkModal').hidden || !st.acct.loggedIn) { // ditutup, juga dengan Esc: tautannya tidak tinggal di halaman
      st.pair = null;
      $('#wkQR').innerHTML = ''; $('#wkCmd').textContent = '';
      closeModal('#wkModal');
    } else if (p.link && Date.now() >= p.until) { p.link = ''; p.over = true; renderPair(); $('#wkGo').focus(); } else if (p.link) pairLeft();
  }
  setInterval(pairTick, 1000);
  // perangkatnya sudah memakai tautannya: ia muncul di daftar, atau tidak lagi harus dipasangkan ulang
  function pairSeen() {
    const p = st.pair;
    if (!p || !p.link || !st.guards) return;
    const g = st.guards.find((x) => (!p.id ? !p.known.includes(x.id) && x.kind === p.kind && x.name === p.name
      : x.id === p.id && !x.again && (p.again || (x.kids && !lacks(x).length))));
    if (!g) return;
    closeModal('#wkModal');
    pairTick();
    toast(tr('{name} sudah dipasangkan', { name: g.name }));
  }
  $('#wkAdd').onclick = () => openPair('phone');
  $('#wkKind').onchange = (e) => { st.pair.kind = e.target.value; $('#wkErr').textContent = ''; renderPair(); };
  $('#wkForm').addEventListener('submit', async (e) => {
    e.preventDefault();
    const p = st.pair, name = $('#wkName').value.trim(), go = $('#wkGo'), err = $('#wkErr');
    if (!p || p.link || go.disabled) return;
    if (!name) { err.textContent = tr('Beri nama dulu, misalnya tempat atau pemiliknya'); $('#wkName').focus(); return; }
    go.disabled = $('#wkKind').disabled = true; err.textContent = '';
    let r;
    try { r = await localPost('/api/local/account', { action: 'pair', kind: p.kind, name, id: p.id }); } catch { r = { error: tr('Layanan lokal FarGrip tidak menjawab') }; }
    go.disabled = false;
    $('#wkKind').disabled = !!(st.pair && st.pair.id);
    if (st.pair !== p || $('#wkModal').hidden) return; // ditutup selagi menunggu
    if (!r || r.error || !r.link) { err.textContent = (r && r.error) || tr('Gagal'); return; }
    Object.assign(p, { link: r.link, kind: r.kind, name: r.name, minutes: r.minutes, until: Date.now() + r.minutes * 60000, over: false });
    $('#wkKind').value = p.kind; // jenis di jawabannya: tautan HP dan tautan penjaga tidak bisa saling dipakai
    renderPair();
    $('#wkCopy').focus();
  });
  $('#wkCopy').onclick = () => {
    const p = st.pair;
    if (!p || !p.link) return;
    copyText(p.kind === 'guard' ? GUARD_CMD(p.link) : p.link);
    $('#wkCopy').focus();
  };
  // Password akun baru mengakhiri semua kredensialnya, tetapi barisnya tetap ada di daftar
  function sayPairAgain() {
    if (!st.guards || !st.guards.length) return;
    $('#agText').textContent = tr('Password akun sudah diganti, jadi yang ini tidak bisa menyalakan PC lagi sampai dipasangkan ulang: {names}.', { names: listNames(st.guards.map((g) => g.name)) });
    openModal('#agModal', '#agGo');
  }
  $('#agGo').onclick = () => { closeModal('#agModal'); showGuards(); };
  // dialog sesudah sebuah PC dikeluarkan dari akun
  function rmGuards() {
    const n = (st.guards || []).map((g) => g.name);
    $('#rmGuards').hidden = !n.length;
    $('#rmGuards').textContent = n.length ? tr('PC itu juga bisa pernah memasangkan HP atau penjaga selagi masuk akun. Yang terdaftar sekarang: {names}. Masing-masing tetap bisa menyalakan PC di akunmu sampai dikeluarkan di Pengaturan › Umum, atau password akun diganti.', { names: listNames(n) }) : '';
  }

  // ---------- "Siapkan dan uji": PC ini supaya bisa dinyalakan dari jauh (wakeprep.go, waketest.go) ----------
  // st.prep = dialognya: { step, facts, undo, card, busy, done, guard, ask, run, last }; st.wp = hasil ujinya. Ujinya jalan
  // terus walau dialognya ditutup: hasilnya lalu datang sebagai pemberitahuan.
  const prepCard = (p) => p.facts && p.facts.cards.find((c) => c.id === p.card);
  const prepOpen = () => !!st.prep && !$('#wpModal').hidden;
  const sleepOnly = () => !!(st.wp.sleep && st.wp.sleep.ok && st.wp.off && !st.wp.off.ok);
  const wakeAsked = (l) => !!l && l.why === 'ask'; // uji Shut down yang menunggu jawaban: PC ini menyala sendiri atau tidak
  const prepErr = (text) => tr('Gagal: {err}', { err: text.split('; ').map((x) => trHost(x)).join('; ') }); // tiap sebab satu kalimat
  const viaCard = (r, good) => (r && r.via ? tr('{hasil} lewat {card}', { hasil: good, card: r.via }) : good); // kartu lain yang membangunkannya
  const remoted = () => !!(S.local && S.local.sessions > 0);
  async function prepGet(full) {
    let r = null;
    try { r = (await localGet('/api/local/wakeprep' + (full ? '' : '?notes=1'), full ? HUB_WAIT : LOCAL_WAIT)).body; } catch { /* */ }
    if (r && r.notes) { st.wp = r.notes; renderPrepRow(); }
    return r;
  }
  async function prepPost(body) {
    try { return (await localPost('/api/local/wakeprep', body)) || { error: tr('Gagal') }; } catch { return { error: tr('Layanan lokal tidak menjawab') }; }
  }
  function renderPrepRow() {
    const a = st.wp.sleep, asked = wakeAsked(st.wp.last), b = asked ? null : st.wp.off, box = $('#wpState');
    box.hidden = !a && !b && !asked && !(st.cfg && st.cfg.wakeOnLan);
    box.textContent = !a && !b && !asked ? tr('Belum diuji.') : tr('Hasil uji: {a}; {b}.', {
      a: !a ? tr('Sleep belum diuji') : a.ok ? viaCard(a, tr('bisa dari Sleep')) : tr('gagal dari Sleep'),
      b: asked ? tr('Shut down belum terbukti') : !b ? tr('Shut down belum diuji') : b.ok ? viaCard(b, tr('bisa dari Shut down')) : tr('gagal dari Shut down') }) + (!asked && sleepOnly() ? ' ' + tr('Pakai Sleep, bukan Shut down.') : '');
  }
  async function openPrep(step) {
    if ($$('.modal').some((m) => !m.hidden)) return;
    const p = st.prep = { step: step || 1, last: st.wp.last };
    renderPrep();
    openModal('#wpModal', '#wpModal [data-close]');
    await prepLoad(p);
    if (st.prep === p && p.step === 3) prepGuard(p);
  }
  async function prepLoad(p) {
    const r = await prepGet(true);
    if (st.prep !== p) return;
    p.facts = r && r.facts; p.undo = !!(r && r.undo); p.fail = !p.facts;
    if (p.facts && !prepCard(p)) p.card = (p.facts.cards.find((c) => c.wired && c.up) || p.facts.cards.find((c) => c.up) || p.facts.cards[0] || {}).id;
    if (st.wp.trial) { p.step = 3; p.run = true; prepWatch(); }
    else if (p.done || wakeAsked(p.last)) p.last = st.wp.last; // hasil dan pertanyaan untuk setelan yang sudah diganti tidak berlaku lagi
    renderPrep();
  }
  const PREP_TIPS = {
    wifi: tr('Lewat Wi-Fi, PC biasanya hanya bisa dibangunkan dari Sleep, dan hanya di sebagian laptop. Kabel LAN lebih baik. Tanpa kabel, pakai Sleep, bukan Shut down.'),
    cable: tr('Kabel LAN belum terpasang di kartu ini. Tanpa kabel, sinyalnya tidak sampai.'),
    nowake: tr('Menurut Windows, kartu ini tidak bisa membangunkan PC. Driver terbaru dari pembuat PC atau kartunya kadang menambahkannya.'),
    shutonly: tr('Windows tidak memberi kartu ini izin membangunkan PC dari Sleep, dan itu biasa di PC jenis ini. Untuk menyala dari Shut down izin itu tidak dipakai, jadi lanjut saja ke ujinya.'),
    magic: tr('Driver kartu ini tidak menyebut setelan sinyal menyala. Ujinya yang memastikan.'),
    fast: tr('Dengan Fast Startup, PC yang di-Shut down sering tidak bisa dinyalakan dari jauh. Sleep tidak terpengaruh.'),
    locked: tr('Di Device Manager, "Allow the computer to turn off this device to save power" untuk kartu ini tidak dicentang, jadi Windows juga tidak mengizinkannya membangunkan PC. Centang di Properties kartu itu, tab Power Management, lalu buka jendela ini lagi.'),
    standby: tr('Sleep di PC jenis ini (Modern Standby) tidak bisa diuji dari sini, jadi hanya Shut down yang bisa diuji.'),
    nosleep: tr('PC ini tidak punya Sleep, jadi hanya Shut down yang bisa diuji.'),
    'sleep-only': tr('PC ini bisa dibangunkan dari Sleep, tapi tidak dari Shut down. Pakai Sleep, bukan Shut down.'),
  };
  // satu setelan yang sungguh berubah, menurut laporan langkah Administrator
  function prepChange(c) {
    const on = c.to === 'on', v = { card: c.card };
    if (c.what === 'fast') return on ? tr('Fast Startup dinyalakan lagi.') : tr('Fast Startup dimatikan.');
    if (c.what === 'magic') return on ? tr('{card} bereaksi pada sinyal menyala.', v) : tr('{card} tidak lagi bereaksi pada sinyal menyala.', v);
    if (c.what === 'shut') return on ? tr('{card} tetap siaga sesudah PC ini di-Shut down.', v) : tr('{card} tidak lagi siaga sesudah PC ini di-Shut down.', v);
    if (c.what === 'any') return on ? tr('{card} juga membangunkan PC ini karena lalu lintas jaringan biasa.', v) : tr('{card} hanya membangunkan PC ini karena sinyal menyala, bukan lalu lintas jaringan biasa.', v);
    return on ? tr('{card} boleh membangunkan PC ini.', v) : tr('{card} tidak lagi boleh membangunkan PC ini.', v);
  }
  function prepVerdict(l) {
    const off = l.kind === 'off';
    if (l.state === 'ok') return off ? tr('Berhasil: sinyal dari penjaga menyalakan PC ini dari Shut down.') : tr('Berhasil: sinyal dari penjaga membangunkan PC ini dari Sleep.');
    if (l.state === 'fail') {
      return l.why === 'pressed' ? tr('Gagal: PC ini tidak menyala sendiri sesudah sinyalnya dikirim.') : l.why === 'timer' ? tr('Gagal: sinyalnya tidak membangunkan PC ini. Windows yang membangunkannya sesudah 3 menit.')
        : off ? tr('Gagal: sinyalnya tidak menyalakan PC ini. PC ini baru menyala lama sesudahnya.') : tr('Gagal: sinyalnya tidak membangunkan PC ini. PC ini baru bangun lama sesudahnya.');
    }
    if (l.why === 'slow') return tr('Belum terbukti: sinyalnya datang selagi PC ini belum selesai mati atau tidur. Coba lagi.');
    if (l.why === 'early') return tr('Belum terbukti: PC ini menyala lagi sebelum sinyalnya dikirim. Coba lagi tanpa menyentuh PC ini.');
    if (l.why === 'other') return tr('Belum terbukti: PC ini dibangunkan tombol, mouse, keyboard, atau jadwal Windows. Coba lagi tanpa menyentuh PC ini.');
    if (l.why === 'ask') return tr('Sesudah uji Shut down tanggal {date}, apakah PC ini benar-benar mati dulu, lalu menyala sendiri, tanpa ada yang menekan tombol dayanya?', { date: fmtDate((l.sent || l.at) * 1000) });
    if (l.why === 'unsure') return tr('Belum terbukti: Windows tidak mencatat apa yang membangunkan PC ini. Coba lagi tanpa menyentuh PC ini.');
    if (l.why === 'unlogged') return tr('Belum terbukti: tidak tercatat kapan PC ini mati dan menyala lagi. Coba lagi.');
    if (l.why === 'cut') return tr('Belum terbukti: FarGrip tertutup di tengah uji. Coba lagi.');
    return off ? tr('Belum terbukti: PC ini tidak jadi mati.') : tr('Belum terbukti: Windows tidak menidurkan PC ini.');
  }
  function guardText(g) {
    switch (g.why) {
      case '': return tr('Penjaga untuk ujinya: {via}.', { via: wakeNames(g) });
      case 'login': return tr('Masuk akun dulu untuk menguji.');
      case 'off': return st.cfg && st.cfg.wakeOnLan ? tr('Alamat kartu jaringan PC ini belum sampai di server. Tunggu sebentar, lalu cek lagi.') : tr('"Izinkan menyalakan PC ini dari jauh" masih mati. Nyalakan dulu untuk menguji.');
      case 'down': return tr('Kartu ini sedang tidak tersambung ke jaringan, jadi belum bisa diuji. Sambungkan dulu kabel atau Wi-Fi-nya, lalu cek lagi.');
      case 'hub': return tr('Server FarGrip-mu masih versi lama, jadi penjaga tidak bisa disuruh menunggu. Perbarui server dulu.');
      case 'none': return tr('Ujinya butuh penjaga di jaringan ini, dan tidak ada yang sedang menyala: PC lain di akunmu dengan "Bantu menyalakan PC lain" aktif, atau perangkat Linux yang dipasangkan.');
      case 'old': return tr('Penjaga di jaringan ini masih versi lama, jadi belum bisa disuruh menunggu. Perbarui FarGrip di sana dulu.');
      case 'unknown': return tr('Belum pasti ada penjaga yang menyala di jaringan ini, jadi ujinya belum bisa dilakukan. Biarkan PC ini dan penjaganya menyala bersamaan beberapa menit, atau perbarui FarGrip di sana, lalu cek lagi.');
      case 'key': return acctOld() ? tr('Akunmu dari FarGrip versi lama, jadi PC lain di akunmu belum bisa membantu walau sedang menyala. Pilih "Buat password akun baru" di menu akun, lalu masuk lagi di semua PC.')
        : acctBare() ? BARE_WAKE
        : tr('PC ini belum punya kunci untuk menandatangani perintahnya. Tunggu sekitar satu menit, lalu coba lagi.');
      default: return g.error || tr('Gagal');
    }
  }
  function prepButtons(go, next, link) {
    for (const [id, text] of [['#wpGo', go], ['#wpNext', next], ['#wpLink', link]]) { $(id).hidden = !text; $(id).textContent = text || ''; $(id).disabled = !!st.prep.busy; }
  }
  function renderPrep() {
    const p = st.prep, c = prepCard(p), ready = !!c;
    $('#wpTitle').textContent = [tr('Kartu jaringan'), tr('Periksa BIOS'), tr('Uji tidur dan bangun')][p.step - 1];
    $('#wpStep').textContent = tr('Langkah {n} dari 3', { n: p.step });
    $('#wpLoad').hidden = ready;
    $('#wpLoad').textContent = p.fail ? tr('Layanan lokal tidak menjawab') : p.facts ? tr('Tidak ada kartu jaringan fisik yang aktif, jadi PC ini belum bisa dinyalakan dari jauh.') : tr('Memeriksa PC ini…');
    $('#wpCard').hidden = !ready || p.step !== 1;
    $('#wpBios').hidden = !ready || p.step !== 2;
    $('#wpTest').hidden = !ready || p.step !== 3;
    if (!ready) prepButtons('', '', p.undo ? tr('Kembalikan setelan semula') : '');
    else if (p.step === 1) renderPrepCard(p, c);
    else if (p.step === 2) prepButtons(tr('Lanjut'), tr('Kembali'));
    else renderPrepTest(p);
  }
  function renderPrepCard(p, c) {
    const pick = $('#wpPick'), f = p.facts;
    pick.innerHTML = '';
    for (const x of f.cards) { const o = el('option', '', x.name + ' (' + x.dev + ')'); o.value = x.id; pick.append(o); }
    pick.value = c.id;
    pick.disabled = !!p.busy;
    const yes = (v, no, none) => (v === 'on' ? [tr('Ya'), 'ok'] : v === 'off' ? [no, 'warn'] : [none, '']);
    const box = $('#wpFacts');
    box.innerHTML = '';
    for (const [name, [val, cls]] of [
      [tr('Jenis'), !c.wired ? [tr('Wi-Fi'), 'warn'] : c.up ? [tr('Kabel'), 'ok'] : [tr('Kabel, belum terpasang'), 'warn']],
      [f.standby && c.wake === 'no' ? tr('Boleh membangunkan PC ini dari Sleep') : tr('Boleh membangunkan PC ini'), yes(c.wake, tr('Belum'), c.wake === 'no' ? tr('Tidak bisa') : tr('Tidak diketahui'))],
      [tr('Bereaksi pada sinyal menyala (magic packet)'), yes(c.magic, tr('Belum'), tr('Tidak diketahui'))],
      ...(c.shut ? [[tr('Tetap siaga sesudah Shut down'), yes(c.shut, tr('Belum'), '')]] : []),
      [tr('Fast Startup di Windows'), f.fast === 'on' ? [tr('Nyala'), 'warn'] : [tr('Mati'), 'ok']],
    ]) { const r = el('div'); r.append(el('dt', '', name), el('dd', cls, val)); box.append(r); }
    const tips = $('#wpTips');
    tips.innerHTML = '';
    for (const k of c.advice) if (PREP_TIPS[k]) tips.append(el('p', '', PREP_TIPS[k]));
    $('#wpFastRow').hidden = f.fast !== 'on';
    if (f.fast !== 'on') $('#wpFast').checked = false;
    $('#wpFast').disabled = !!p.busy;
    const fix = c.fix || $('#wpFast').checked;
    // yang memutus jaringan hanya kartu yang dimulai ulang, bukan Fast Startup
    $('#wpDrop').textContent = !c.fix && !p.undo ? '' : remoted()
      ? tr('PERHATIAN: PC ini sedang diremote. Sesinya bisa terputus selagi kartunya diatur, dan izin Administrator mungkin harus diklik langsung di PC ini. Kalau tidak ada orang di sana, jangan lanjutkan.')
      : tr('Jaringan PC ini bisa terputus sebentar selagi kartunya diatur. Windows meminta izin Administrator sekali.');
    const done = $('#wpDone');
    done.innerHTML = '';
    if (!p.busy && p.done && p.done.reboot) done.append(el('p', '', tr('Berlaku sesudah PC ini dimulai ulang:')));
    if (p.busy) done.append(el('p', '', tr('Menunggu izin Administrator dan hasilnya…')));
    else if (p.done) {
      for (const x of p.done.changed) done.append(el('p', '', prepChange(x)));
      if (!p.done.changed.length && !p.done.error) done.append(el('p', '', tr('Tidak ada yang berubah.')));
    }
    $('#wpErr').textContent = p.err || (p.done && p.done.error ? prepErr(p.done.error) : '');
    prepButtons(fix ? tr('Atur sekarang') : tr('Lanjut'), fix ? tr('Lanjut') : '', p.undo ? tr('Kembalikan setelan semula') : '');
  }
  function renderPrepTest(p) {
    const g = prepDown(p) ? { why: 'down' } : p.guard, ask = p.ask, run = !!p.run, l = p.last, off = ask === 'off', asked = !ask && !run && wakeAsked(l);
    const res = (sel, r, good) => {
      const when = r && new Date(r.at * 1000).toLocaleDateString(bdLang.locale, { day: 'numeric', month: 'short', year: 'numeric' });
      $(sel).textContent = !r ? tr('belum diuji') : r.ok ? good + ', ' + when : trc('uji', 'gagal') + ', ' + when;
      $(sel).className = !r ? '' : r.ok ? 'ok' : 'warn';
    };
    res('#wpSleepRes', st.wp.sleep, viaCard(st.wp.sleep, tr('bisa dari Sleep')));
    res('#wpOffRes', st.wp.off, viaCard(st.wp.off, tr('bisa dari Shut down')));
    if (!p.facts.sleep) $('#wpSleepRes').textContent = PREP_TIPS[p.facts.standby ? 'standby' : 'nosleep'];
    $('#wpSleepGo').hidden = !p.facts.sleep;
    $('#wpGuard').hidden = !!ask || run || asked;
    $('#wpGuard').textContent = !g ? tr('Mencari penjaga di jaringan ini…') : guardText(g);
    $('#wpRows').hidden = !!ask || asked;
    $('#wpSleepGo').disabled = run || !g || !!g.why || !p.facts.sleep;
    $('#wpOffGo').disabled = run || !g || !!g.why;
    $('#wpAsk').hidden = !ask;
    $('#wpAskNote').hidden = !ask;
    if (ask) {
      const via = wakeNames(g);
      $('#wpAsk').textContent = off
        ? tr('PC ini di-Shut down sekarang, seperti lewat Start › Shut down, dan {via} menyalakannya sekitar 1 menit kemudian. Simpan pekerjaanmu dulu: semua aplikasi ditutup. Hasilnya tampil saat FarGrip dibuka lagi di PC ini.', { via })
        : tr('PC ini tidur sekarang, dan {via} membangunkannya 30 detik kemudian. Simpan pekerjaanmu dulu, dan jangan sentuh PC ini selama 3 menit.', { via });
      $('#wpAskNote').textContent = (remoted() ? tr('PERHATIAN: PC ini sedang diremote, dan semua sesinya akan terputus.') + ' ' : '')
        + (off ? tr('Kalau gagal, PC ini tetap mati, jadi harus ada orang di sini. Kalau sesudah 5 menit PC ini masih mati, tekan tombol dayanya.')
          : p.facts.timer ? tr('Kalau gagal, Windows membangunkan PC ini sesudah 3 menit. Kalau itu juga tidak terjadi, tekan tombol dayanya.')
            : tr('Kalau gagal, PC ini tetap tidur: harus ada orang di sini untuk menekan tombol dayanya.'));
    }
    $('#wpVerdict').textContent = ask ? '' : run ? (st.wp.trial && st.wp.trial.kind === 'off' ? tr('PC ini sedang dimatikan…') : tr('Ujinya sedang berjalan. Hasilnya tampil di sini sesudah PC ini bangun.')) : l ? prepVerdict(l) : '';
    const hint = ask || run || asked ? '' : sleepOnly() ? PREP_TIPS['sleep-only'] : l && l.state === 'fail' ? tr('Periksa lagi setelan kartu dan daftar BIOS, lalu uji lagi.') : '';
    $('#wpHint').textContent = hint;
    $('#wpHint').hidden = !hint;
    $('#wpTestErr').textContent = p.err || '';
    if (run) prepButtons('', '');
    else if (asked) prepButtons(tr('Ya, menyala sendiri'), tr('Tidak'));
    else if (ask) prepButtons(tr('Mulai uji'), tr('Batal'));
    else prepButtons(!g || !g.why ? '' : g.why !== 'down' && prepOffNow(p) ? tr('Nyalakan izinnya') : tr('Cek lagi'), tr('Kembali'), g && g.why === 'none' && st.guards ? tr('Tambah penjaga') : '');
  }
  const prepDown = (p) => { const c = prepCard(p); return !!c && !c.up; }; // uji kartu ini akan lewat kartu lain
  const prepOffNow = (p) => !!p.guard && p.guard.why === 'off' && !(st.cfg && st.cfg.wakeOnLan);
  async function prepGuard(p) {
    p.guard = null; p.err = '';
    renderPrep();
    const g = await prepPost({ action: 'check', kind: 'off' });
    if (st.prep !== p) return;
    p.guard = g.relays ? g : { why: 'error', error: g.error, relays: [] };
    renderPrep();
  }
  function prepGo(p, step) {
    Object.assign(p, { step, err: '', ask: '', done: null });
    renderPrep();
    if (step === 3) prepGuard(p);
  }
  // langkah Administrator: satu pertanyaan Windows, lalu laporannya ditunggu
  async function prepApply(p, body) {
    Object.assign(p, { busy: true, err: '', done: null });
    renderPrep();
    const r = await prepPost(body);
    let step = null;
    for (const end = Date.now() + 90000; !r.error && !step && Date.now() < end;) {
      await new Promise((x) => setTimeout(x, 1000));
      step = ((await prepGet(false)) || {}).step;
    }
    p.busy = false;
    p.done = step;
    if (r.error || !step) p.err = r.error || tr('Belum ada hasil dari Windows. Coba lagi.');
    if (st.prep !== p) return;
    $('#wpFast').checked = false;
    await prepLoad(p);
    if (!prepOpen() && step) toast(step.error ? prepErr(step.error) : tr('Setelan kartu jaringan selesai diatur'));
  }
  async function prepTest(p) {
    const kind = p.ask;
    Object.assign(p, { busy: true, err: '' });
    renderPrep();
    const r = await prepPost({ action: 'test', kind, card: p.card, timer: kind === 'sleep' && !!p.facts.timer });
    if (r.why === 'timer') { // janji "Windows membangunkan PC ini" tidak bisa dipenuhi: tanyakan lagi tanpa janji itu
      p.facts.timer = p.busy = false;
      p.err = tr('Windows tidak bisa memasang pengatur waktu itu. Baca lagi pertanyaannya, lalu putuskan.');
      if (st.prep === p) renderPrep();
      return;
    }
    if (r.ok) st.wp = { ...st.wp, trial: { kind }, last: null };
    Object.assign(p, { busy: false, ask: '', run: !!r.ok, last: null });
    if (r.why) p.guard = r; else if (!r.ok) p.err = r.error || tr('Gagal');
    if (st.prep === p) renderPrep();
    if (r.ok) prepWatch();
  }
  // menunggu hasil uji: tampil di dialognya bila masih terbuka, selain itu sebagai pemberitahuan
  async function prepWatch() {
    if (st.wpWatch) return;
    st.wpWatch = true;
    for (let r = null; !r || !r.notes || r.notes.trial;) {
      await new Promise((x) => setTimeout(x, 2000));
      r = await prepGet(false);
    }
    st.wpWatch = false;
    prepResult();
  }
  function prepResult() {
    // aplikasi yang mulai di tray: hasilnya menunggu sampai jendelanya dibuka
    if (document.hidden) { document.addEventListener('visibilitychange', prepResult, { once: true }); return; }
    const l = st.wp.last, p = st.prep;
    if (p) p.run = false;
    if (l && !wakeAsked(l)) prepPost({ action: 'seen' });
    if (prepOpen()) {
      p.last = l;
      renderPrep();
      if (p.step === 3) prepGuard(p);
    } else if (wakeAsked(l) && !S.connected && !$$('.modal').some((m) => !m.hidden)) openPrep(3);
    else if (l) toast(prepVerdict(l), wakeAsked(l) ? tr('Jawab') : tr('Lihat'), () => openPrep(3), 20000);
  }
  async function prepAnswer(p, self) {
    Object.assign(p, { busy: true, err: '' });
    renderPrep();
    const r = await prepPost({ action: 'answer', self });
    p.busy = false;
    await prepGet(false);
    if (r.error) toast(r.error);
    prepResult();
  }
  $('#wpPick').onchange = (e) => { Object.assign(st.prep, { card: e.target.value, done: null, err: '' }); renderPrep(); };
  $('#wpFast').onchange = () => renderPrep();
  $('#wpSleepGo').onclick = () => { st.prep.ask = 'sleep'; st.prep.err = ''; renderPrep(); $('#wpNext').focus(); };
  $('#wpOffGo').onclick = () => { st.prep.ask = 'off'; st.prep.err = ''; renderPrep(); $('#wpNext').focus(); };
  $('#wpGo').onclick = async () => {
    const p = st.prep, c = prepCard(p), noFast = $('#wpFast').checked;
    if (p.step === 3 && !p.ask && wakeAsked(p.last)) prepAnswer(p, true);
    else if (p.step === 1 && (c.fix || noFast)) prepApply(p, { action: 'apply', card: c.id, noFast });
    else if (p.step < 3) prepGo(p, p.step + 1);
    else if (p.ask) prepTest(p);
    else if (prepDown(p)) { await prepLoad(p); if (st.prep === p) prepGuard(p); }
    else if (prepOffNow(p)) {
      p.err = await saveSettings({ wakeOnLan: true });
      if (!p.err) { p.guard = null; renderPrep(); await new Promise((x) => setTimeout(x, 3000)); } // PC ini mendaftar ulang ke hub dulu
      if (st.prep === p && !p.err) prepGuard(p); else if (st.prep === p) renderPrep();
    } else prepGuard(p);
  };
  $('#wpNext').onclick = () => {
    const p = st.prep;
    if (p.step === 3 && !p.ask && wakeAsked(p.last)) prepAnswer(p, false);
    else if (p.ask) { p.ask = ''; p.err = ''; renderPrep(); } else prepGo(p, p.step === 1 ? 2 : p.step - 1);
  };
  $('#wpLink').onclick = () => {
    if (st.prep.step === 3) { closeModal('#wpModal'); showGuards(); openPair('guard'); } else prepApply(st.prep, { action: 'undo' });
  };

  // kirim file dari PC ini ke perangkat yang sedang meremote
  async function pushFile(file) {
    toast(file ? tr('Mengirim {name}…', { name: file.name }) : tr('Pilih file di dialog yang terbuka…'), null, null, 8000);
    let r;
    try {
      const u = '/api/local/push?' + (file ? 'name=' + encodeURIComponent(file.name) : 'pick=1');
      const res = await localFetch(u, { method: 'POST', body: file || '' });
      r = hostErr(await res.json());
    } catch { r = { error: tr('Layanan lokal tidak menjawab') }; }
    if (r.error) { toast(r.error); return; }
    if (r.sent) toast(tr('{name} dikirim ke {n} perangkat', { name: r.name, n: r.sent }));
    else if (!file) toast(tr('Tidak ada file yang dipilih'));
    else toast(tr('Perangkat yang meremote masih menerima file lain. Coba lagi sebentar.'));
  }
  $$('.lb-push').forEach((b) => { b.onclick = () => pushFile(null); });
  const canDrop = () => !S.connected && S.local && S.local.sessions > 0 && S.local.dropZone;
  window.addEventListener('dragover', (e) => { if (!S.connected) { e.preventDefault(); e.dataTransfer.dropEffect = canDrop() ? 'copy' : 'none'; document.body.classList.toggle('dropzone', !!canDrop()); } });
  window.addEventListener('dragleave', (e) => { if (!S.connected && !e.relatedTarget) document.body.classList.remove('dropzone'); });
  window.addEventListener('drop', (e) => {
    if (S.connected) return;
    e.preventDefault(); // jangan biarkan WebView membuka berkasnya
    document.body.classList.remove('dropzone');
    if (!canDrop()) { if (S.local && S.local.sessions > 0) toast(tr('Nyalakan "Tampilkan area lepas file saat dikontrol" di Pengaturan dulu')); return; }
    for (const f of e.dataTransfer.files) pushFile(f);
  });

  // undangan di clipboard: dicek saat jendela ini dibuka / difokuskan
  async function checkInvite() {
    if (S.connected || !S.local || !S.local.clipInvite || document.hidden) return;
    let r = null;
    try { const x = await localFetch('/api/local/clipinvite', { cache: 'no-store' }); if (x.ok) r = await x.json(); } catch { /* */ }
    if (!r || !r.id || r.key === st.inviteKey) return;
    st.inviteKey = r.key;
    toast(tr('Undangan FarGrip di clipboard: {id}', { id: fmtID(r.id) }), tr('Isi Mulai Sesi'), () => {
      show('start');
      $('#stTarget').value = fmtID(r.id); $('#stPass').value = r.password || '';
      (r.password ? $('#stForm .go') : $('#stPass')).focus();
    }, 10000);
  }
  window.addEventListener('focus', () => setTimeout(checkInvite, 200));

  // menu ☰ di title bar
  $('#mainMenuBtn').onclick = (e) => { e.stopPropagation(); togglePop('#mainMenu'); };
  $$('#mainMenu [data-go]').forEach((b) => {
    b.onclick = () => {
      closePops();
      if (b.dataset.go === 'quit') post({ cmd: 'quit' });
      else if (b.dataset.go === 'help') openModal('#helpModal', '#helpModal [data-close]');
      else if (b.dataset.go === 'report') openReport();
      else if (b.dataset.go === 'about') openAbout();
      else if (b.dataset.go === 'update') openUpdate();
      else if (b.dataset.go === 'theme') bdTheme.set(bdTheme.isDark() ? 'light' : 'dark');
      else show(b.dataset.go);
    };
  });

  // ---------- pop & modal ----------
  function closePops() { $$('.pop.show').forEach((p) => p.classList.remove('show')); }
  function togglePop(sel) {
    const p = $(sel); const on = !p.classList.contains('show');
    closePops(); p.classList.toggle('show', on);
  }
  $$('.pop').forEach((p) => p.addEventListener('click', (e) => e.stopPropagation()));
  document.addEventListener('click', closePops);
  // Permintaan izin ditanyakan satu per satu. Yang baru menunggu giliran, tidak pernah mengganti yang sedang dibaca orangnya, dan
  // Izinkan baru bisa ditekan sedetik sesudah isinya tampil: kliknya bisa saja ditujukan ke yang tadi di sana (KAM-16).
  const ASK_HOLD = 1000;
  function nextAsk() {
    const a = st.approve = st.asks.shift() || null;
    if (!a) { closeModal('#apModal'); return; }
    const who = a.from || tr('Perangkat tak dikenal'), named = / \(.+\)$/.test(a.from); // "nama (alamat)": namanya diisi pemanggil sendiri
    $('#apTitle').textContent = a.term ? tr('Ada yang ingin membuka Terminal PC ini') : tr('Ada yang ingin meremote PC ini');
    $('#apText').textContent = (a.term
      ? tr('{who} ingin membuka Terminal (PowerShell) PC ini dari jauh. Ia bisa menjalankan perintah apa pun sebagai kamu.', { who })
      : tr('{who} ingin tersambung ke PC ini.', { who }))
      + ' ' + (named ? tr('Namanya ditulis perangkat itu sendiri, jadi izinkan hanya kalau kamu memang sedang menunggunya.') : tr('Izinkan hanya kalau kamu mengenalnya.'));
    $('#apView').hidden = a.term;
    const yes = [$('#apAllow'), $('#apView')];
    for (const b of yes) b.disabled = true;
    setTimeout(() => { if (st.approve === a) for (const b of yes) b.disabled = false; }, ASK_HOLD);
    openModal('#apModal', '#apDeny');
    $('#apDeny').focus();
    askLeft();
  }
  function askLeft() {
    const a = st.approve;
    clearTimeout(st.askTimer);
    if (!a) return;
    const left = Math.max(0, Math.round((a.until - Date.now()) / 1000)), n = st.asks.length;
    $('#apLeft').textContent = tr('Ditolak otomatis dalam {n} detik.', { n: left }) + (n ? ' ' + tr('Sesudah ini ada {n} permintaan lain.', { n }) : '');
    if (left > 0) st.askTimer = setTimeout(askLeft, 1000);
  }
  const answerApprove = (ans) => {
    const a = st.approve;
    if (a) post({ cmd: 'approve', id: a.id, text: ans });
    nextAsk();
  };
  $('#apAllow').onclick = () => answerApprove('allow');
  $('#apView').onclick = () => answerApprove('view');
  $('#apDeny').onclick = () => answerApprove('deny');
  // fokus ke kolom pertama, kecuali pengguna sudah mengetik di kolom lain dialog itu (jangan merebut fokus di tengah ketikan)
  function openModal(sel, focus) {
    if (sel === '#cfModal') $('#cfAdd').hidden = true; // hanya wakeDev yang menampilkannya
    peek($(sel), false);
    $(sel).hidden = false;
    setTimeout(() => { if (!$(sel).contains(document.activeElement)) $(focus).focus(); }, 30);
  }
  function closeModal(sel) {
    if (sel === '#authModal' || sel === '#acpwModal' && !$(sel).hidden) { googleStop(); st.pwSure = false; } // juga bukti dari Google yang tidak jadi dipakai
    if (sel === '#authModal') { fgDrop(); $('#authPw').value = $('#authPw2').value = ''; if (!HP) Hello.close(); } // tidak menunggu dibuka lagi
    $(sel).hidden = true; $(sel).classList.remove('page');
  }
  $$('.modal [data-close]').forEach((b) => { b.onclick = () => closeModal('#' + b.closest('.modal').id); });
  $$('.modal').forEach((m) => m.addEventListener('mousedown', (e) => { if (e.target === m && m.id !== 'fbModal' && m.id !== 'apModal' && !m.classList.contains('page') && !(m.id === 'authModal' && midReset())) closeModal('#' + m.id); }));
  document.addEventListener('keydown', (e) => {
    if (e.key !== 'Escape' || S.connected) return;
    if ($('.pop.show')) closePops(); // dulu menunya saja: di situs hub ia bisa terbuka di atas halaman login
    else if (!$('#apModal').hidden) answerApprove('deny');
    else $$('.modal').forEach((m) => closeModal('#' + m.id));
  });

  // ---------- mulai ----------
  $('#home').hidden = true;
  $('#shell').hidden = false;
  document.body.classList.add('dash');
  postTheme();
  // Aplikasi memakainya untuk teks jendela Windows-nya. Petunjuk Inggris yang kali ini gagal dimuat tidak dibalas "id":
  // aplikasi akan menyimpannya, dan pilihan bahasa di installer hilang untuk seterusnya.
  if (!bdLang.unmet) post({ cmd: 'lang', text: bdLang.lang });
  bdTheme.onChange(() => { if (!S.connected) postTheme(); themeUI(); });
  themeUI();
  post({ cmd: 'caption', on: true }); // title bar Windows diganti bar HTML (#titlebar)
  $$('#titlebar [data-win]').forEach((b) => { b.onclick = () => post({ cmd: b.dataset.win }); });
  $('#titlebar').addEventListener('mousedown', (e) => {
    if (e.button !== 0 || e.target.closest('button, .pop')) return;
    post({ cmd: e.detail === 2 ? 'max' : 'drag' });
  });
  const switched = afterSwitch();
  const local = refresh(), acct = loadAcct();
  acct.then(() => loadAcct(true)).then(() => { // dulu keadaan tersimpan (langsung), lalu diperiksa ke server
    loadAcctDevs(); uploadWallpaper(4); });
  if (WEB) {
    const id = rawID(location.hash.slice(1)); // tautan dengan ID
    loadAcct().then(() => {
      if (id) { show('start'); $('#stTarget').value = fmtID(id); $('#stPass').focus(); } else if (guest()) { welcome(); if (BDWeb.landing()) googleStep({ step: 'busy', back: true }); }
      return gDo('google-state'); // baru kembali dari Google
    }).then((r) => { if (r && r.step) googleStep(r); });
    if (!LANPAGE) { // alamat IP hanya bisa dari aplikasi atau halaman PC di jaringan
      $('#stForm .panel-head p').textContent = tr('Sambungkan ke PC lain memakai ID dan password yang tampil di PC itu. Password boleh kosong kalau PC itu cukup minta izin.');
      $('#stTarget').previousElementSibling.textContent = tr('ID PC tujuan');
    }
    $('#authById').onclick = () => { show('start'); $('#stTarget').focus(); };
    if (!DROID) {
      const mark = $('.tb-brand'), home = document.createElement('a'); // logonya ke halaman depan hub (situs.go)
      home.className = 'tb-brand'; home.href = '/'; home.append(...mark.childNodes); mark.replaceWith(home);
    }
    // Bahasa: di aplikasi ada di Pengaturan, yang tidak tampil di sini
    const lang = $('#menuLang'), other = bdLang.lang === 'en' ? 'id' : 'en';
    lang.lang = other;
    if (other === 'id') lang.lastElementChild.textContent = 'Bahasa Indonesia'; // i18n-ok: nama bahasanya sendiri
    lang.onclick = () => { if (bdLang.set(other)) location.reload(); else toast(tr('Pilihan bahasa tidak bisa disimpan di browser ini')); };
  }
  // tangkapan layar sesi dari versi lama tidak dipakai lagi: hapus
  Object.keys(localStorage).filter((k) => k.startsWith('bd.thumb.')).forEach((k) => localStorage.removeItem(k));
  // wallpaper baru dari jendela sesi: kartu PC itu langsung ikut
  window.addEventListener('storage', (e) => { if (e.key && e.key.startsWith('bd.wall.')) render(true); });
  setInterval(() => { if (!S.connected) render(false); }, 1000);
  setInterval(() => { if (!S.connected && !(WEB && document.hidden)) devsQ.tick(); }, 4000);
  updBannerRefresh();
  setInterval(updBannerRefresh, 5 * 60 * 1000);
  loadSvc();
  setInterval(() => { if (!st.svcBusy) loadSvc(); }, 60 * 1000);
  prepGet(false).then(() => { if (st.wp.trial) prepWatch(); else prepResult(); }); // hasil uji Shut down
  const cfg = loadSettings(); // pemberitahuan izin data diagnostik (renderDiag)
  if (switched) Promise.all([local, acct, cfg]).then(showLangRow);
}
if (APP && !SESSION) startShell(); // jendela sesi tidak memakai dasbor

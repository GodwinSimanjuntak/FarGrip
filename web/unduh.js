'use strict';
// /download: nama, versi, berkas, dan catatannya dibaca dari /dl/rilis.json tiap kali halaman dibuka. Selama hub belum
// punya berkas itu, versinya dari /api/version dan tombolnya ke installer yang selalu terbaru. Aplikasi Android terbit
// sendiri, dengan nomor versinya sendiri: /dl/android.json (android/build.sh). Hub tanpa berkas itu tidak menampilkannya.
(function () {
  const $ = (s) => document.querySelector(s), DL = location.origin + '/dl/', CADANGAN = DL + 'FarGrip-Setup.exe';
  const rapi = (v) => v.replace(/(\w)'(?=\w)/g, '$1\u2019'); // tanda petik seperti di halamannya (curly di halaman.go)
  const teks = (v) => (typeof v === 'string' ? v.trim() : ''), daftar = (v) => (Array.isArray(v) ? v : []);
  // isi rilis.json selalu dipasang sebagai teks biasa
  const el = (tag, kelas, ...anak) => { const e = document.createElement(tag); if (kelas) e.className = kelas; for (const a of anak) if (a) e.append(a); return e; };
  // Hub bisa dibuka lewat lebih dari satu alamat, sedangkan rilis.json menyebut satu saja. Jadi yang dipakai hanya nama berkasnya,
  // selalu dari /dl/ di alamat yang sedang dibuka: berkasnya sama, dan tautan ke tempat lain tidak mungkin keluar.
  const aman = (u) => { try { const m = /^\/dl\/([A-Za-z0-9][\w.-]*)$/.exec(new URL(teks(u)).pathname); return m ? DL + m[1] : ''; } catch { return ''; } };
  const ukuran = (n) => (Number.isFinite(n) && n > 0 ? new Intl.NumberFormat(bdLang.locale, { maximumFractionDigits: n < 1e7 ? 1 : 0 }).format(n / 1e6) + ' MB' : ''); // i18n-ok: satuan
  const tanggal = (s) => (/^\d{4}-\d\d-\d\d$/.test(teks(s)) && !isNaN(Date.parse(s)) ? new Intl.DateTimeFormat(bdLang.locale, { day: 'numeric', month: 'long', year: 'numeric', timeZone: 'UTC' }).format(new Date(s)) : '');
  const sha = (f) => { const h = teks(f.sha256).toLowerCase(); return /^[0-9a-f]{64}$/.test(h) ? h : ''; };
  const tautan = (f, tulisan, kelas) => { const a = el('a', kelas, tulisan); a.href = f.url; return a; };
  const poin = (n) => { const p = daftar(n && (n[bdLang.lang] || n.id || n.en)).map(teks).filter(Boolean); return p.length ? el('ul', '', ...p.map((x) => el('li', '', rapi(x)))) : null; };
  const lipat = (nama, ...isi) => el('details', '', el('summary', '', nama), el('div', 'folds__in', ...isi));
  const DI = document.documentElement.dataset.device, ANDROID = DI === 'android', IOS = DI === 'ios'; // perangkat pengunjung (situs.js): bagiannya di urutan pertama, dan tombolnya yang biru
  const versiTeks = (v, d) => [tr('Versi {v}', { v: teks(v) }), tanggal(d)].filter(Boolean).join(', ');

  async function ambil(url) {
    const batas = new AbortController(), jam = setTimeout(() => batas.abort(), 10000);
    try { const r = await fetch(url, { cache: 'no-store', signal: batas.signal }); if (!r.ok) throw new Error(String(r.status)); return await r.json(); } finally { clearTimeout(jam); }
  }
  async function baca() {
    try {
      const r = await ambil(DL + 'rilis.json'); // i18n-ok: nama berkas
      const files = daftar(r && r.files).filter((f) => f && aman(f.url)).map((f) => ({ ...f, url: aman(f.url) }));
      if (teks(r.version) && files.length) return { nama: teks(r.name), versi: r.version, tgl: r.date, files, notes: daftar(r.notes) };
    } catch { /* belum ada: cara di bawah */ }
    try {
      const v = await ambil('/api/version'), r = v && (v.app || v.latest), versi = teks(r && r.version);
      if (versi) return { nama: '', versi, tgl: '', files: [{ kind: 'windows-installer', url: CADANGAN }], notes: [] };
    } catch { /* hub tidak menjawab */ }
    return null;
  }
  async function bacaAndroid() {
    try {
      const a = await ambil(DL + 'android.json'), url = aman(DL + teks(a.file)); // i18n-ok: nama berkas
      return teks(a.version) && url ? { ...a, url } : null;
    } catch { return null; }
  }
  function android(a) {
    $('#udHp').hidden = !a;
    if (!a) return;
    const n = Number.isInteger(a.android) ? a.android : 8;
    $('#udApk').replaceChildren(...[
      tautan(a, tr('Unduh untuk Android'), ANDROID ? 'btn' : 'btn btn--quiet'), // i18n-ok: kelas CSS
      el('p', 'note', [versiTeks(a.version, a.date), ukuran(a.size)].filter(Boolean).join(', ')),
      el('p', 'small', a.beta ? tr('Masih versi uji coba, untuk Android {n} ke atas.', { n }) : tr('Untuk Android {n} ke atas.', { n })),
      sha(a) && el('p', 'small', tr('SHA-256 APK, untuk memastikan berkasnya asli'), el('code', 'sum', sha(a))),
    ].filter(Boolean));
  }
  async function muat() {
    const [k, a] = await Promise.all([baca(), bacaAndroid()]);
    android(a);
    if (!k) {
      const b = el('button', 'btn btn--quiet', tr('Coba lagi')); // i18n-ok: kelas CSS
      b.type = 'button'; b.onclick = muat;
      $('#udAtas').replaceChildren(el('p', 'note', rapi(tr('Unduhan sedang tidak tersedia, coba lagi sebentar.'))), el('p', 'note', b));
      return;
    }
    const cari = (kind) => k.files.find((f) => f.kind === kind), win = cari('windows-installer'), port = cari('windows-portable');
    if (k.nama) { $('#udJudul').textContent = tr('Unduh {nama}', { nama: k.nama }); document.title = document.title.replace('FarGrip', k.nama); }
    const atas = [];
    if (win) atas.push(tautan(win, tr('Unduh untuk Windows'), (a && ANDROID) || IOS ? 'btn btn--quiet' : 'btn')); // i18n-ok: kelas CSS
    atas.push(el('p', 'note', [versiTeks(k.versi, k.tgl), win && ukuran(win.size)].filter(Boolean).join(', ')));
    if (port) atas.push(el('p', 'small', tautan(port, tr('Unduh versi portable')), ' (' + [tr('satu berkas, tanpa dipasang'), ukuran(port.size)].filter(Boolean).join(', ') + ')'));
    if (win && sha(win)) atas.push(el('p', 'small', tr('SHA-256 installer, untuk memastikan berkasnya asli'), el('code', 'sum', sha(win))));
    $('#udAtas').replaceChildren(...atas);

    const bawah = [], lipatan = [], baru = poin(k.notes[0]);
    const LINUX = { 'linux-amd64': tr('x86-64, untuk PC dan server biasa'), 'linux-arm64': tr('ARM 64-bit, misalnya Raspberry Pi 4 dan 5'), 'linux-arm': tr('ARM 32-bit, misalnya Raspberry Pi lama dan router') };
    if (baru) bawah.push(el('div', 'news', el('h2', '', rapi(tr('Yang baru di versi {v}', { v: teks(k.versi) }))), baru));
    const linux = Object.keys(LINUX).map(cari).filter(Boolean);
    if (linux.length) lipatan.push(lipat(tr('Untuk Linux'), el('p', '', rapi(tr('Program untuk menjalankan hub sendiri dan untuk penjaga yang menyalakan PC. Bukan aplikasi untuk mengendalikan PC.'))),
      el('ul', '', ...linux.map((f) => el('li', '', tautan(f, LINUX[f.kind]), ukuran(f.size) && ' (' + ukuran(f.size) + ')', sha(f) && el('code', 'sum', sha(f)))))));
    const lama = k.notes.slice(1).filter((n) => n && teks(n.version) && poin(n));
    if (lama.length) lipatan.push(lipat(tr('Versi sebelumnya'), ...lama.flatMap((n) => [el('h3', '', versiTeks(n.version, n.date)), poin(n)])));
    if (lipatan.length) bawah.push(el('div', 'folds', ...lipatan));
    $('#udBawah').replaceChildren(...bawah);
    $('#udBawah').hidden = !bawah.length;
  }
  if (ANDROID) $('.gets').prepend($('#udHp'));
  if (IOS) { $('.gets').prepend($('#udIos')); $('#udIos .get__now').append(tautan({ url: '/login' }, tr('Buka di browser'), 'btn')); } // i18n-ok: alamat dan kelas CSS
  muat();
})();

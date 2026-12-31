// Bahasa antarmuka: 'id' (bahasa asli semua teks di kode) atau 'en', satu bahasa per dokumen. Dimuat di <head> sebelum skrip lain; bahasanya
// diputuskan di sini dan di i18n-dom.js, lalu tidak berubah selama dokumen itu hidup. Berganti bahasa = simpan
// pilihannya (bdLang.set), lalu muat ulang halaman.
//   tr('teks {nama}', { nama })   teks Indonesia di kode adalah kuncinya. Dalam bahasa Indonesia hasilnya teks itu juga
//   trc('konteks', 'teks', vars)  untuk kata yang punya dua arti; kunci di katalog: '[konteks] teks'
//   trHost(teks)                  teks jadi dari Go, hub, atau PC lain; yang tidak dikenal dikembalikan apa adanya
// Bahasa Inggris semua atau tidak sama sekali: dipakai hanya bila setiap katalog halaman ini (i18n-en-*.js) sampai.
// Kecuali halaman umum hub (halaman.go): isinya sudah jadi dalam satu bahasa, menurut alamatnya (data-isi). Di sana katalognya hanya
// untuk teks dari skripnya, dan pilihan bahasa yang tersimpan hanya memindahkan pembaca ke alamat Indonesianya.
// Tanpa pilihan: halaman aplikasi di hub (servePage di situs.go menandainya dengan data-utama="en") Inggris, aplikasi Android mengikuti
// bahasa HP-nya, dan halaman PC di LAN Inggris, atau Indonesia bila browsernya berbahasa Indonesia (fresh).
// Aturan pemakaian dijaga tests/i18n.test.js; rancangannya di rencana/desain/i18n.md.
(function () {
  const KEY = 'bd.lang', SKIP = 'bd.langSkip';
  // katalog per halaman: daftar tetap, tidak ada isi simpanan yang masuk ke alamat skrip. Halaman umum hub (halaman.go) menandai
  // dirinya di <html>, karena alamat "/" di hub halaman depan, sedangkan di aplikasi dan PC di LAN dasbornya.
  const CATALOGS = (document.documentElement.dataset || {}).katalog === 'situs' ? ['situs']
    : /^\/bangun(\.html)?$/.test(location.pathname) ? ['bangun', 'host'] : /^\/google(\.html)?$/.test(location.pathname) ? ['google', 'host'] : ['html', 'shell', 'app', 'misc', 'host'];
  const ATTRS = ['title', 'aria-label', 'placeholder', 'alt', 'data-drop'];
  const HOST_MAX = 1000, HOST_DEPTH = 6; // batas untuk teks yang dikendalikan PC lain
  const HOLE = /\{([A-Za-z_]\w*)\}/g;
  const root = document.documentElement;
  const valid = (v) => v === 'id' || v === 'en';
  const own = (o, k) => Object.prototype.hasOwnProperty.call(o, k);

  // pilihan yang tersimpan, lalu petunjuk aplikasi (bdLangInit di jendela aplikasi Windows, jembatan di aplikasi Android), lalu bahasa
  // utama dari hub, lalu fresh()
  let hinted = false; // yang meminta Inggris petunjuk aplikasi, bukan pilihan pengguna
  const saved = () => { try { return localStorage.getItem(KEY); } catch { return null; /* penyimpanan diblokir */ } };
  function wanted() {
    let v = saved();
    if (!valid(v) && location.pathname === '/google') v = new URLSearchParams(location.search).get('l'); // bahasa aplikasi yang membukanya
    if (!valid(v)) { v = window.FarGripAndroid ? window.FarGripAndroid.lang() : window.bdLangInit; hinted = v === 'en'; }
    if (!valid(v)) v = (root.dataset || {}).utama;
    if (!valid(v)) v = fresh();
    return v === 'en' && !skipped() ? 'en' : 'id';
  }
  // Kunjungan pertama ke halaman PC di LAN: bahasanya langsung disimpan, supaya tidak berubah lagi. Browser yang sudah menyimpan sesuatu
  // dari halaman ini memakainya sejak bawaannya masih Indonesia, dan itu tidak diganti.
  function fresh() {
    const v = /^(id|in)\b/i.test(navigator.language || '') ? 'id' : 'en';
    try {
      for (let i = 0; i < localStorage.length; i++) if (localStorage.key(i).startsWith('bd.')) return 'id';
      localStorage.setItem(KEY, v);
    } catch { /* penyimpanan diblokir: tiap kali menurut browsernya */ }
    return v;
  }
  // tanda sekali pakai dari stuck(): pemuatan ini langsung Indonesia, yang berikutnya mencoba Inggris lagi
  function skipped() {
    try { const on = sessionStorage.getItem(SKIP) === '1'; sessionStorage.removeItem(SKIP); return on; } catch { return false; }
  }
  const ready = valid((root.dataset || {}).isi) ? root.dataset.isi : ''; // bahasa halaman yang isinya sudah jadi
  const want = ready || wanted();
  const UI = new Map(), HOST = new Map(), PAT = [], missing = new Set(), loaded = new Set();
  let lang = ready || 'id', done = false;
  const expected = (l, name) => l === 'en' && want === 'en' && !done && CATALOGS.includes(name);

  // sekali jalan: nilai yang disisipkan tidak dipindai lagi, jadi nama PC atau file yang memuat "{x}" tampil apa adanya
  const fill = (s, vars) => s.replace(HOLE, (m, k) => (vars && own(vars, k) ? String(vars[k]) : m));
  function look(key, src, vars) {
    if (lang === 'id') return fill(src, vars);
    let v = UI.get(key);
    if (v === undefined) { missing.add(key); v = src; }
    if (Array.isArray(v)) v = v[Number(vars && vars.n) === 1 ? 0 : 1]; // [satu, banyak]
    return fill(v, vars);
  }
  const ctxKey = (ctx, src) => '[' + ctx + '] ' + src;

  function hostText(s, depth) {
    if (lang === 'id' || typeof s !== 'string' || !s || s.length > HOST_MAX) return s;
    if (HOST.has(s)) return HOST.get(s);
    for (const p of PAT) {
      const m = p.re.exec(s);
      if (!m) continue;
      const vars = {};
      p.names.forEach((n, i) => { vars[n] = n === 'rest' && depth < HOST_DEPTH ? hostText(m[i + 1], depth + 1) : m[i + 1]; });
      return fill(p.en, vars);
    }
    return s;
  }
  // pola = sepasang templat, bukan regex buatan tangan: bagian tetapnya di-escape, tiap {nama} jadi satu kelompok
  function pattern([id, en]) {
    const names = [...id.matchAll(HOLE)].map((m) => m[1]), fixed = id.split(HOLE).filter((_, i) => i % 2 === 0);
    if (!names.length || names.length > 2) throw new Error('pola i18n harus berisi 1 atau 2 {nama}: ' + id);
    const re = new RegExp('^' + fixed.map((x) => x.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')).join('([\\s\\S]*?)') + '$');
    return { re, names, en, size: fixed.join('').length };
  }

  // Jalan di semua teks yang tertulis di markup: visit(node, atribut, kunci, konteks), atribut kosong untuk node teks.
  // Yang dilewati: script, style, svg, isi translate="no", dan <option> tanpa value (teksnya adalah nilainya).
  function scan(top, visit) {
    const doc = top.ownerDocument || top;
    const skip = (e) => e.localName === 'script' || e.localName === 'style' || e.localName === 'svg' || e.getAttribute('translate') === 'no';
    const w = doc.createTreeWalker(top, 5 /* elemen + teks */, { acceptNode: (n) => (n.nodeType === 1 && skip(n) ? 2 /* beserta isinya */ : 1) });
    const flat = (v) => v.replace(/\s+/g, ' ').trim();
    for (let n = w.nextNode(); n; n = w.nextNode()) {
      if (n.nodeType === 1) {
        for (const a of ATTRS) { const key = flat(n.getAttribute(a) || ''); if (key) visit(n, a, key, n.getAttribute('data-tr-ctx') || ''); }
        continue;
      }
      const p = n.parentElement, key = flat(n.nodeValue);
      if (!key || (p && p.localName === 'option' && !p.hasAttribute('value'))) continue;
      visit(n, '', key, (p && p.getAttribute('data-tr-ctx')) || '');
    }
  }
  function translate(node, attr, key, ctx) {
    const en = (ctx && UI.get(ctxKey(ctx, key))) || UI.get(key);
    if (typeof en !== 'string' || en === key) return;
    if (attr) { node.setAttribute(attr, en); return; }
    const v = node.nodeValue;
    node.nodeValue = (/^\s/.test(v) ? ' ' : '') + en + (/\s$/.test(v) ? ' ' : '');
  }
  const show = () => root.classList.remove('i18n-wait');

  window.tr = (src, vars) => look(src, src, vars);
  window.trc = (ctx, src, vars) => look(ctxKey(ctx, src), src, vars);
  // PC dan hub versi lama menyebut aplikasinya dengan nama lama, yang tidak ada di katalog; path dan nama berkas dibiarkan
  const OLD_NAME = /(^|[^\\/\w])BebasDesk(?![\\/\w]|\.exe)/g; // nama lama; tanpa (?<!…), yang membuat Safari sebelum 16.4 menolak seluruh berkas
  window.trHost = (text) => {
    const s = hostText(text, 0);
    if (s !== text || lang === 'id' || typeof text !== 'string') return s;
    const now = text.replace(OLD_NAME, '$1FarGrip'), en = hostText(now, 0);
    return en === now ? text : en;
  };
  window.bdLang = {
    get lang() { return lang; },
    get unmet() { return hinted && lang !== 'en'; }, // petunjuk aplikasi Inggris, tetapi halaman ini tetap Indonesia
    get locale() { return lang === 'en' ? 'en-GB' : 'id-ID'; },
    // Simpan pilihan; hasilnya: tersimpan atau tidak. 'id' juga disimpan, supaya mengalahkan petunjuk aplikasi yang basi.
    set(v) {
      if (!valid(v)) return false;
      try { localStorage.setItem(KEY, v); return localStorage.getItem(KEY) === v; } catch { return false; }
    },
    // Dipanggil berkas katalog i18n-en-<name>.js dengan namanya sendiri: yang dihitung katalog mana yang sampai, bukan
    // berapa kali. Yang bukan milik halaman ini, atau datang terlambat (sesudah commit), tidak dipakai.
    add(l, name, table) {
      if (!expected(l, name)) return;
      for (const k of Object.keys(table)) UI.set(k, table[k]);
      loaded.add(name);
    },
    addHost(l, name, exact, patterns) {
      if (!expected(l, name)) return;
      const pats = patterns.map(pattern);
      for (const k of Object.keys(exact)) HOST.set(k, exact[k]);
      PAT.push(...pats);
      loaded.add(name);
    },
    // dipanggil sekali oleh i18n-dom.js: seluruh markup sudah ada, dan belum ada skrip lain yang menyentuhnya
    commit() {
      if (done) return;
      done = true;
      if (!ready && want === 'en' && CATALOGS.every((n) => loaded.has(n))) {
        lang = 'en';
        root.lang = 'en';
        PAT.sort((a, b) => b.size - a.size); // yang paling spesifik dicoba dulu
        scan(root, translate);
      }
      show();
    },
    scan,
    has: (src, ctx) => UI.has(ctx ? ctxKey(ctx, src) : src),
    missing, // teks yang dicari tapi belum punya versi Inggris (untuk tes)
  };

  if (ready === 'en' && saved() === 'id') { // pilihannya Indonesia: ke alamat Indonesianya, dan halaman ini tidak sempat tampil
    done = true; // commit tidak menampilkannya; hanya bila perpindahannya gagal halaman ini tampil juga
    root.classList.add('i18n-wait');
    setTimeout(show, 4000);
    location.replace('/id' + location.pathname + location.search + location.hash);
    return;
  }
  if (want !== 'en' || (ready && skipped())) return;
  // Isi halaman ditahan sampai katalognya sampai, supaya teks Indonesia tidak sempat tampil dulu. Bila i18n-dom.js tidak
  // pernah jalan, halaman tetap tampil, dalam bahasa Indonesia: sesudah DOMContentLoaded bahasa tidak bisa berganti lagi.
  if (!ready) root.classList.add('i18n-wait');
  document.addEventListener('DOMContentLoaded', () => { done = true; show(); });
  setTimeout(() => { if (done || document.body) show(); else stuck(); }, 4000);
  // Katalog yang tidak pernah dijawab menahan <head>, jadi belum ada halaman yang bisa ditampilkan: muat ulang sekali dalam
  // bahasa Indonesia. Tanpa tanda yang terbukti tersimpan tidak dimuat ulang, supaya tidak pernah berulang-ulang.
  function stuck() {
    try { sessionStorage.setItem(SKIP, '1'); if (sessionStorage.getItem(SKIP) !== '1') return; } catch { return; }
    location.reload();
  }
  // document.write: satu-satunya cara skrip di <head> menyisipkan skrip lain yang selesai sebelum isi halaman jalan
  if (document.readyState === 'loading') document.write(CATALOGS.map((n) => '<script src="i18n-en-' + n + '.js"></' + 'script>').join(''));
})();

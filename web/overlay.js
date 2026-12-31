'use strict';
// Overlay privasi yang diubah orangnya: teks di overlay bawaan, dan overlay buatan sendiri, yaitu gambar atau warna dengan teks. Berkas ini
// menyimpan dan menggambarnya; jendelanya ada di app.js. PC yang diremote menerima gambar jadi (gambar.go), jadi yang tampil di sana sama
// dengan pratinjaunya di sini: gambar latarnya, lapisan tulisannya, dan emoji di tulisan pemandangan.
const Overlay = (() => {
  // ---------- simpanan: { text: { preset: {title, sub} }, own: [{id, title, sub, bg, fg, size, pos, whole, pic}] } ----------
  // Di situs hanya diingat bila orangnya tetap masuk di browser ini, dan sampai ia keluar (forget). Selain itu perangkatnya mungkin dipinjam:
  // ingatannya berakhir bersama tab ini. Aplikasi Windows dan Android ada di perangkatnya sendiri.
  const KEY = 'bd.overlay', MAX = 12;
  const mine = () => !WEB || !!DROID || !!localStorage.getItem('bd.webacct');
  const box = () => (mine() ? localStorage : sessionStorage);
  let now = null, from = null;
  const read = () => {
    if (!now || from !== box()) {
      from = box(); now = null;
      try { now = JSON.parse(from.getItem(KEY)); } catch { /* rusak: mulai dari awal */ }
      now = { text: {}, own: [], ...now };
    }
    return now;
  };
  const write = () => { try { box().setItem(KEY, JSON.stringify(now)); } catch { /* penyimpanan penuh atau diblokir: hanya selama halaman ini terbuka */ } };
  window.addEventListener('storage', (e) => { if (e.key === KEY) now = null; });

  const own = () => read().own.map((o) => ({ ...o, own: true }));
  function put(o) {
    const { own: _, ...v } = o, l = read().own, i = l.findIndex((x) => x.id === v.id), was = i < 0 ? undefined : l[i].pic;
    if (i < 0) l.push(v); else l[i] = v;
    write();
    if (was && was !== v.pic) tidy();
  }
  function drop(id) { read().own = read().own.filter((x) => x.id !== id); write(); tidy(); }
  function setText(id, t) { if (t) read().text[id] = t; else delete read().text[id]; write(); }

  // gambarnya di IndexedDB, menurut nama isinya; yang tidak diingat hanya di memori halaman ini
  const mem = new Map(), shown = new Map();
  async function db(mode, f) {
    const d = await new Promise((ok, bad) => { const r = indexedDB.open('fargrip-overlay', 1); r.onupgradeneeded = () => r.result.createObjectStore('pic'); r.onsuccess = () => ok(r.result); r.onerror = () => bad(r.error); });
    try {
      return await new Promise((ok, bad) => { const t = d.transaction('pic', mode), q = f(t.objectStore('pic')); t.oncomplete = () => ok(q.result); t.onabort = () => bad(t.error); });
    } finally { d.close(); }
  }
  async function blobOf(name) {
    if (!mem.has(name)) { const b = await db('readonly', (s) => s.get(name)).catch(() => null); if (!b) return null; mem.set(name, b); }
    return mem.get(name);
  }
  async function keepPic(blob) {
    const name = nameOf(new Uint8Array(await blob.arrayBuffer()));
    mem.set(name, blob);
    if (mine()) await db('readwrite', (s) => s.put(blob, name)).catch(() => { /* penyimpanan penuh atau diblokir: hanya selama halaman ini terbuka */ });
    return name;
  }
  // yang tidak dipakai overlay mana pun lagi dihapus
  async function tidy() {
    const used = new Set(read().own.map((o) => o.pic));
    for (const k of mem.keys()) if (!used.has(k)) { mem.delete(k); shown.delete(k); }
    if (!mine()) return;
    try { for (const k of await db('readonly', (s) => s.getAllKeys())) if (!read().own.some((o) => o.pic === k)) await db('readwrite', (s) => s.delete(k)); } catch { /* tidak ada yang tersimpan */ }
  }

  // orangnya keluar dari akun di situs, atau masuknya berakhir: yang dibuatnya tidak tinggal di browser itu untuk pemakai berikutnya
  function forget() {
    if (DROID) return;
    for (const b of [localStorage, sessionStorage]) b.removeItem(KEY);
    now = null; mem.clear(); shown.clear(); made.clear();
    indexedDB.deleteDatabase('fargrip-overlay');
  }

  // nama berkas = sidik isinya: yang sudah dipegang PC itu tidak dikirim lagi
  function nameOf(b) {
    let x = 0xdeadbeef ^ b.length, y = 0x41c6ce57 ^ b.length;
    for (let i = 0; i < b.length; i++) { x = Math.imul(x ^ b[i], 2654435761); y = Math.imul(y ^ b[i], 1597334677); }
    x = Math.imul(x ^ x >>> 16, 2246822507) ^ Math.imul(y ^ y >>> 13, 3266489909); y = Math.imul(y ^ y >>> 16, 2246822507) ^ Math.imul(x ^ x >>> 13, 3266489909);
    return [x, y].map((v) => (v >>> 0).toString(16).padStart(8, '0')).join('');
  }

  // ---------- gambar ----------
  const page = (w, h) => { const c = document.createElement('canvas'); c.width = w; c.height = h; return c; };
  const open = (blob) => new Promise((ok, bad) => {
    const i = new Image(), url = URL.createObjectURL(blob);
    i.onload = () => { URL.revokeObjectURL(url); if (i.naturalWidth) ok(i); else bad(i); };
    i.onerror = () => { URL.revokeObjectURL(url); bad(i); };
    i.src = url;
  });
  // Pilihan orangnya, cukup kecil untuk dikirim: JPEG, atau PNG bila ada bagiannya yang tembus pandang. Digambar ulang di sini, jadi catatan di dalam
  // fotonya (mis. lokasinya) tidak ikut.
  async function shrink(file) {
    const img = await open(file);
    for (const [side, q] of [[1920, 0.86], [1600, 0.8], [1280, 0.72], [900, 0.6]]) {
      const k = Math.min(1, side / Math.max(img.naturalWidth, img.naturalHeight)), c = page(Math.max(1, Math.round(img.naturalWidth * k)), Math.max(1, Math.round(img.naturalHeight * k)));
      const g = c.getContext('2d', { willReadFrequently: true });
      g.imageSmoothingQuality = 'high';
      g.drawImage(img, 0, 0, c.width, c.height);
      const d = g.getImageData(0, 0, c.width, c.height).data;
      let clear = false;
      for (let i = 3; i < d.length && !clear; i += 4) clear = d[i] < 250;
      const b = await new Promise((ok) => c.toBlob(ok, clear ? 'image/png' : 'image/jpeg', q));
      if (b && b.size <= 1200 * 1024) return b;
    }
    throw img;
  }
  async function picture(name) {
    if (!name) return null;
    if (!shown.has(name)) { const b = await blobOf(name); if (!b) return null; shown.set(name, await open(b)); }
    return shown.get(name);
  }

  // Lapisan tulisannya, selalu 16:9 dan tampil utuh di monitor berbentuk apa pun. Hurufnya huruf FarGrip sendiri, jadi sama dari perangkat mana pun.
  const W = 1920, H = 1080, FACE = '"Hanken Grotesk", "Segoe UI Emoji", "Apple Color Emoji", "Noto Color Emoji", "Segoe UI", system-ui, sans-serif';
  const face = () => Promise.race([document.fonts.load('600 40px ' + FACE).catch(() => { /* memakai huruf berikutnya */ }), new Promise((ok) => setTimeout(ok, 1500))]);
  function wrap(g, text, room) {
    const out = [];
    for (const row of text.split('\n')) {
      let cur = '';
      for (const word of row.split(' ')) {
        const next = cur ? cur + ' ' + word : word;
        if (g.measureText(next).width <= room) { cur = next; continue; }
        if (cur) out.push(cur);
        cur = '';
        for (const c of parts(word)) { if (cur && g.measureText(cur + c).width > room) { out.push(cur); cur = ''; } cur += c; } // satu kata yang lebih lebar dari layarnya
      }
      out.push(cur);
    }
    return out;
  }
  const light = (hex) => { const v = parseInt(hex.slice(1), 16); return (v >> 16) * 3 + (v >> 8 & 255) * 6 + (v & 255) > 1275; };
  function words(g, p) {
    let rows = [], tall = 0;
    for (let k = { s: 0.7, l: 1.4 }[p.size] || 1; ; k *= 0.92) { // yang tidak muat dikecilkan
      rows = []; tall = 0;
      for (const [text, size, weight] of [[p.title, 84, 600], [p.sub, 38, 400]]) {
        if (!text.trim()) continue;
        const px = size * k;
        g.font = `${weight} ${px}px ${FACE}`;
        if (rows.length) tall += px * 0.5;
        let l = wrap(g, text, W * 0.84);
        for (let r = 0.8; l.length > 1 && r > 0.3; r -= 0.04) { // baris-barisnya dibuat hampir sama panjang, supaya tidak ada satu kata yang sendirian di bawah
          const next = wrap(g, text, W * r);
          if (next.length > l.length) break;
          l = next;
        }
        for (const x of l) { rows.push([x, g.font, tall + px]); tall += px * 1.28; }
      }
      if (tall <= H * 0.88 || k < 0.2) break;
    }
    const y = p.pos === 'top' ? H * 0.07 : p.pos === 'low' ? H * 0.93 - tall : (H - tall) / 2;
    g.textAlign = 'center';
    if (p.pic) { g.shadowColor = light(p.fg) ? 'rgba(0,0,0,.65)' : 'rgba(255,255,255,.65)'; g.shadowBlur = 14; g.shadowOffsetY = 2; }
    g.fillStyle = p.fg;
    for (const [l, font, at] of rows) { g.font = font; g.fillText(l, W / 2, y + at); }
  }
  // seluruh overlay p di kanvas c, seperti di monitor sebesar kanvas itu; gambarnya menyusul bila belum dibuka
  function show(c, p) {
    const draw = (img) => {
      const g = c.getContext('2d'), w = c.width, h = c.height;
      g.save();
      g.imageSmoothingQuality = 'high';
      g.fillStyle = p.bg; g.fillRect(0, 0, w, h);
      if (img) { const k = Math[p.whole ? 'min' : 'max'](w / img.naturalWidth, h / img.naturalHeight), a = img.naturalWidth * k, b = img.naturalHeight * k; g.drawImage(img, (w - a) / 2, (h - b) / 2, a, b); }
      const k = Math.min(w / W, h / H);
      g.translate((w - W * k) / 2, (h - H * k) / 2); g.scale(k, k);
      words(g, p);
      g.restore();
    };
    const turn = c.turn = {};
    draw(shown.get(p.pic));
    if (p.pic && !shown.has(p.pic) || !document.fonts.check('600 40px "Hanken Grotesk"')) {
      Promise.all([picture(p.pic).catch(() => null), face()]).then(([img]) => { if (c.turn === turn) draw(img); });
    }
  }

  // ---------- emoji di tulisan pemandangan ----------
  // Huruf pikselnya hanya kapital, angka, dan tanda baca (SCENE_DATA.font). Huruf beraksen ditulis tanpa aksennya, dan sisanya, mis. emoji, digambar di
  // sini dan ikut dikirim.
  const FONT = SCENE_DATA.font, MARKS = 12, MARK_LONG = 64; // markMax dan markLong di gambar.go
  const SAME = { '\u2018': "'", '\u2019': "'", '\u201c': '"', '\u201d': '"', '\u2013': '-', '\u2014': '-', '\u2026': '...', '\u2022': '*', '\u00a0': ' ', '\t': ' ' };
  const cut = window.Intl && Intl.Segmenter ? new Intl.Segmenter() : null;
  const parts = (s) => (cut ? [...cut.segment(s)].map((x) => x.segment) : [...s]);
  const known = (s) => s !== '' && [...s.toUpperCase()].every((c) => c === ' ' || c === '\n' || FONT[c]);
  function plain(text, marks, max) { // max = huruf paling banyak yang diterima PC itu (Valid di privacy.go)
    let out = '', n = 0;
    for (const c of parts(text)) {
      const a = SAME[c] || c, b = a.normalize('NFD').replace(/\p{M}+/gu, ''), k = known(a) ? a : known(b) ? b : '';
      const mark = !k && !/^[\p{C}\p{M}]*$/u.test(c) && new TextEncoder().encode(c).length <= MARK_LONG && (marks.has(c) || marks.size < MARKS);
      const add = mark ? c : k.toUpperCase().length === k.length ? k : k.toUpperCase();
      if ((n += [...add].length) > max) break;
      if (mark) marks.add(c);
      out += add;
    }
    return out;
  }
  const drawn = new Map();
  function mark(k) { // {k, px: 9, 18, dan 27 titik (R, G, B, A), flat: satu warna saja, jadi mengikuti warna tulisannya}
    if (drawn.has(k)) return drawn.get(k);
    const c = page(224, 224), g = c.getContext('2d');
    g.font = '96px ' + FACE;
    g.textAlign = 'center'; g.fillStyle = '#fff';
    g.fillText(k, 112, 144);
    const m = g.measureText(k), up = m.actualBoundingBoxAscent, down = m.actualBoundingBoxDescent, side = Math.min(224, Math.max(m.width, up + down, 100));
    const y = Math.max(0, Math.min(224 - side, (up + down > 60 ? 144 - (up - down) / 2 : 110) - side / 2));
    const px = [9, 18, 27].map((n) => {
      const t = page(n, n), q = t.getContext('2d');
      q.imageSmoothingQuality = 'high';
      q.drawImage(c, 112 - side / 2, y, side, side, 0, 0, n, n);
      return q.getImageData(0, 0, n, n).data;
    });
    const flat = px.every((d) => { for (let i = 0; i < d.length; i += 4) if (d[i + 3] && Math.min(d[i], d[i + 1], d[i + 2]) < 235) return false; return true; });
    if (flat) for (const d of px) for (let i = 0; i < d.length; i += 4) d[i] = d[i + 1] = d[i + 2] = 255;
    const out = { k, px, flat };
    drawn.set(k, out);
    return out;
  }
  // tulisan overlay p seperti yang digambar pemandangannya: {title, sub, marks}
  function say(p) {
    const marks = new Set(), title = plain(p.title, marks, 120), sub = plain(p.sub, marks, 400);
    return { title, sub, marks: [...marks].sort((a, b) => b.length - a.length).map(mark) }; // yang terpanjang lebih dulu: beberapa emoji adalah awal dari yang lain
  }

  // ---------- yang dikirim ----------
  // art: isian tambahan di permintaan untuk overlay p, dan berkas yang disebutnya (nama → isi). null = tidak ada, janji = sedang digambar. old = isian
  // untuk PC versi lama, yang tidak menerima gambar dan hurufnya terbatas.
  const made = new Map();
  function art(p) {
    if (p.scene) {
      if (!p.said) return null;
      const s = say(p), files = new Map();
      const bare = (t) => s.marks.reduce((a, m) => a.split(m.k).join(''), t).replace(/ {2,}/g, ' ').trim();
      const spec = { title: s.title, sub: s.sub }, old = { title: bare(s.title), sub: bare(s.sub) };
      if (s.marks.length) {
        const b = new Uint8Array(s.marks.length * 4536);
        s.marks.forEach((m, i) => { let at = i * 4536; for (const d of m.px) { b.set(d, at); at += d.length; } });
        spec.marks = s.marks.map((m) => m.k).join('\n'); spec.sheet = nameOf(b);
        files.set(spec.sheet, b);
      }
      return { spec, old, files };
    }
    if (!p.pic && !(p.title + p.sub).trim()) return null;
    const key = JSON.stringify([p.title, p.sub, p.fg, p.size, p.pos, p.pic]);
    if (!made.has(key)) {
      made.set(key, (async () => {
        const files = new Map(), spec = {};
        if ((p.title + p.sub).trim()) {
          const c = page(W, H);
          await face();
          words(c.getContext('2d'), p);
          const b = new Uint8Array(await (await new Promise((ok) => c.toBlob(ok))).arrayBuffer());
          files.set(spec.layer = nameOf(b), b);
        }
        const pic = p.pic && await blobOf(p.pic);
        if (pic) files.set(spec.pic = p.pic, new Uint8Array(await pic.arrayBuffer()));
        return { spec, old: {}, files };
      })());
      made.get(key).then((a) => made.set(key, a), () => made.delete(key));
      for (const k of made.keys()) if (made.size > 6) made.delete(k);
    }
    return made.get(key);
  }

  return { forget, MAX, own, get: (id) => own().find((o) => o.id === id), put, drop, text: (id) => read().text[id], setText, shrink, keepPic, picture, show, say, art };
})();

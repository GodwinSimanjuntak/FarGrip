'use strict';
// Enam film pendek di bagian fitur halaman depan; situs.js memuat berkas ini saat bagian itu mendekat. Tiap film disusun dari lapisan: potret
// Windows asli, menu FarGrip yang asli sebagai garis (tajam di ukuran apa pun), dan penunjuk. Letaknya dalam piksel panggung 820x656, dan
// gambar(t) selalu sama untuk t yang sama, jadi gambar diamnya dipotret dari sini juga. Akhir tiap film kembali ke awalnya.
window.bdFilm = (() => {
  const W = 820, H = 656, Z = 1.5, DIR = '/situs/gerak/'; // Z = perbesaran terbesar kameranya: lapisannya disusun sebesar itu lalu dikecilkan
  const px = (n) => (n * Z * 100 / W).toFixed(3) + 'cqw', luar = (n) => (n * 100 / W).toFixed(3) + 'cqw';
  const cl = (x, a = 0, b = 1) => Math.max(a, Math.min(b, x)), seg = (t, a, b) => cl((t - a) / (b - a)), lerp = (a, b, p) => a + (b - a) * p;
  const mj = (x) => x * x * x * (10 - 15 * x + 6 * x * x), halus = (t, a, b) => mj(seg(t, a, b)), cepat = (t, a, b) => 1 - (1 - seg(t, a, b)) ** 4;
  const pegas = (t, k = 13, z = .82) => { if (t <= 0) return 0; const w = k * Math.sqrt(1 - z * z); return 1 - Math.exp(-z * k * t) * (Math.cos(w * t) + z * k / w * Math.sin(w * t)); };
  const ada = (t, a, b, m = .12, k = .14) => Math.min(seg(t, a, a + m), 1 - seg(t, b - k, b)); // tampil dari a sampai b
  const pop = (t, a, n = .1) => 1 + n * Math.sin(Math.PI * seg(t, a, a + .28));

  const lapis = (p, [x, y, w, h], o = {}) => {
    const e = document.createElement(o.g ? 'img' : o.v ? 'video' : 'div'), s = e.style;
    if (o.g) { e.alt = ''; e.draggable = false; e.src = DIR + o.g; }
    if (o.v) { Object.assign(e, { muted: true, playsInline: true, preload: 'auto', src: DIR + o.v }); e.setAttribute('muted', ''); }
    if (o.k) e.className = 'reel__' + o.k; // i18n-ok: kelas CSS
    s.left = px(x); s.top = px(y); s.width = px(w); s.height = px(h);
    p.append(e); return e;
  };
  const atur = (e, o, x = 0, y = 0, s = 1, r = 0) => { e.style.opacity = cl(o); e.style.visibility = o < .004 ? 'hidden' : 'inherit'; e.style.transform = `translate(${px(x)},${px(y)}) scale(${s})` + (r ? ` rotate(${r}deg)` : ''); };
  const potong = (e, a, b, c, d) => { e.style.clipPath = `inset(${a * 100}% ${b * 100}% ${c * 100}% ${d * 100}%)`; };

  // kamera: [waktu, x, y, perbesaran]. Dua pegas kritis berurutan, jadi mulai dan berhentinya sama-sama lembut; dihitung sekali di depan
  const kamera = (dur, sasaran) => {
    const dt = 1 / 240, w = 8.4, s = sasaran[0].slice(1), v = [0, 0, 0], a = [...s], va = [0, 0, 0], out = []; s[2] = a[2] = Math.log(s[2]);
    for (let t = 0; t <= dur + dt; t += dt) {
      let g = sasaran[0]; for (const k of sasaran) if (t >= k[0]) g = k;
      for (let i = 0; i < 3; i++) {
        const m = i === 2 ? Math.log(g[3]) : g[i + 1];
        va[i] += (w * w * (m - a[i]) - 2 * w * va[i]) * dt; a[i] += va[i] * dt;
        v[i] += (w * w * (a[i] - s[i]) - 2 * w * v[i]) * dt; s[i] += v[i] * dt;
      }
      out.push([s[0], s[1], Math.exp(s[2])]);
    }
    return (t) => { const i = cl(t / dt, 0, out.length - 1.001), n = Math.floor(i); return out[n].map((x, j) => lerp(x, out[n + 1][j], i - n)); };
  };

  // penunjuk: jalan = [mulai, sampai, x, y, lengkung], klik = waktunya; ikut = letaknya selagi menyeret sesuatu
  const penunjuk = (p, awal, jalan, klik) => {
    const riak = [0, 1].map(() => lapis(p, [-18, -18, 36, 36], { k: 'ring' })), e = lapis(p, [0, 0, 22, 30], { g: 'penunjuk.svg', k: 'hand' });
    const di = (t) => {
      let q = awal;
      for (const [a, b, x, y, k = 0] of jalan) {
        if (t <= a) break;
        const u = halus(t, a, b), dx = x - q[0], dy = y - q[1], n = Math.sin(Math.PI * u) * k, r = [q[0] + dx * u - dy * n, q[1] + dy * u + dx * n];
        if (t < b) return r;
        q = [x, y];
      }
      return q;
    };
    return (t, z, o = 1, ikut) => {
      const [x, y] = ikut || di(t), kecil = Math.pow(z, -.4), turun = Math.max(0, ...klik.map((k) => 1 - Math.abs(t - k - .02) / .1));
      atur(e, o, x - 2, y - 2, kecil * (1 - .16 * cl(turun)));
      riak.forEach((r, j) => { const i = klik.findIndex((k, n) => n % 2 === j && t >= k && t < k + .5); if (i < 0) return atur(r, 0); const u = cepat(t, klik[i], klik[i] + .5), [a, b] = di(klik[i]); atur(r, .7 * (1 - u) * o, a, b, (.25 + .95 * u) * kecil); });
      return [x, y];
    };
  };

  // bar sesi dan Pusat Kontrol. buka(t, mulai, selesai) menggambar menunya; sub = [gambar, letak, baris yang membukanya]
  const pusat = (p, sub) => {
    const tombol = lapis(p, [515, 0, 153, 40], { g: 'bar-on.svg' }), sb = sub && lapis(p, sub[1], { k: 'menu' }), m = lapis(p, [380, 46, 280, 494], { k: 'menu' }), terang = [lapis(m, [6, 0, 268, 38], { k: 'row' })];
    lapis(m, [0, 0, 280, 494], { g: 'menu.svg' }); m.append(terang[0]);
    const bunyi = [0, 1].map((n) => lapis(m, [6, 158, 268, 38], { g: `suara-${n}.svg` })), centang = lapis(m, [247, 168.5, 17, 17], { g: 'centang.svg' });
    if (sub) { lapis(sb, [0, 0, sub[1][2], sub[1][3]], { g: sub[0] }); terang.push(lapis(sb, [6, 0, sub[1][2] - 12, 38], { k: 'row' })); }
    const di = (e, y, o) => { atur(e, o, 0, y); };
    return { m, sb, centang,
      buka(t, a, b, baris = [], anak = [], suara = 0) {
        const u = pegas(t - a), o = ada(t, a, b, .1, .12);
        atur(tombol, t >= a - .16 && t < b ? 1 : 0); atur(m, o, 0, (1 - u) * -12, lerp(.94, 1, u));
        const kini = baris.find((r) => t >= r[0] && t < r[1]); di(terang[0], kini ? kini[2] - 46 : 0, kini ? 1 : 0);
        const hidup = suara && t >= suara && t < b + .2; atur(bunyi[0], hidup ? 0 : 1); atur(bunyi[1], hidup ? 1 : 0); atur(centang, hidup ? seg(t, suara, suara + .06) : suara ? 0 : 1, 0, 0, hidup ? lerp(.3, 1, pegas(t - suara, 18, .5)) : 1);
        if (!suara) { atur(bunyi[0], 0); atur(bunyi[1], 1); }
        if (!sb) return;
        const v = pegas(t - sub[2]); atur(sb, ada(t, sub[2], b, .1, .12), (1 - v) * 16, 0, lerp(.96, 1, v));
        const satu = anak.find((r) => t >= r[0] && t < r[1]); di(terang[1], satu ? satu[2] - sub[1][1] : 0, satu ? 1 : 0);
      } };
  };
  const jendela = (p, r, g) => lapis(p, r, { g, k: 'win' });
  const tuts = (p, x, y, isi) => { const g = lapis(p, [x, y, 10, 40], { k: 'keys' }); for (const h of isi) { const e = document.createElement('kbd'); e.textContent = h; g.append(e); } return (t, a) => { const u = pegas(t - a, 16, .7), n = 1 - .09 * Math.sin(Math.PI * seg(t, a + .2, a + .4)); atur(g, ada(t, a, a + .95, .08, .16), 0, (1 - u) * 14, lerp(.8, 1, u) * n); }; };

  // jendela Chrome dengan YouTube, 808x707 yang dikecilkan jadi selebar w; videonya persis di kotak pemutarnya
  const youtube = (p, x, y, w, h = w * 707 / 808) => {
    const k = w / 808, e = lapis(p, [x, y, w, h], { k: 'win' }), isi = lapis(e, [0, 0, w, 707 * k], { g: 'yt-putar.webp' });
    return { e, k, isi, klip: (v) => lapis(e, [.5 * k, 143 * k, 792 * k, 451 * k], { v }), tautan: () => lapis(e, [108.5 * k, 37 * k, 645 * k, 106 * k], { g: 'yt-tautan.webp' }) };
  };
  const JENDELA = [91, 44, 638];

  // ---------------- 1. gambar yang mulus: video yang buram dan tersendat, sampai 500 Mbps dan 144 fps dipilih ----------------
  const mulus = (d) => {
    lapis(d, [0, 40, 820, 616], { g: 'meja.webp' }); lapis(d, [0, 608, 820, 48], { g: 'bilah-chrome.webp' }); youtube(d, ...JENDELA); const lunak = lapis(d, [0, 40, 820, 616], { g: 'lunak.webp' });
    const y = youtube(d, ...JENDELA); y.isi.remove(); y.e.style.boxShadow = 'none'; const tajam = y.klip('klip.mp4'), patah = y.klip('klip-lunak.mp4'); lapis(d, [0, 0, 820, 40], { g: 'bar.svg' });
    const c = pusat(d, ['mutu.svg', [20, 46, 356, 515.31], 1.7]), chip = (n, x, t, w) => lapis(c.sb, [x - 20, t - 46, w, 30], { g: n + '.svg' });
    const c10 = chip('c10', 92, 158.38, 73), c60 = chip('c60', 78, 409.13, 36), c500 = chip('c500', 123, 266.38, 81), c144 = chip('c144', 212, 409.13, 44);
    const K = [1.05, 2.5, 3.32, 4.12], tangan = penunjuk(d, [690, 520], [[.35, .98, 592, 22, -.12], [1.26, 1.62, 500, 72, .1], [1.86, 2.44, 166, 284, .1], [2.8, 3.24, 236, 426, -.12], [3.62, 4.08, 752, 470, .1], [7.2, 7.9, 690, 520]], K);
    return { dur: 8.6, video: [tajam, patah], kam: [[0, 410, 328, 1], [.8, 540, 170, 1.2], [1.55, 250, 215, 1.36], [2.75, 240, 350, 1.36], [3.6, 410, 328, 1], [4.4, 404, 330, 1.27], [7.0, 410, 328, 1]],
      gambar(t, z) {
        c.buka(t, K[0] + .02, K[3], [[1.46, K[3], 52]]);
        const a = t >= K[1], b = t >= K[2]; atur(c10, a ? 0 : 1); atur(c500, a ? 1 : 0, 0, 0, pop(t, K[1])); atur(c60, b ? 0 : 1); atur(c144, b ? 1 : 0, 0, 0, pop(t, K[2]));
        atur(lunak, 1 - halus(t, K[1] + .08, K[1] + .6) + halus(t, 7.95, 8.5)); atur(patah, 1 - halus(t, K[1] + .1, K[1] + .4) + halus(t, 8.05, 8.45)); tangan(t, z);
      } };
  };

  // ---------------- 2. suara dan clipboard: Sound menyala, lalu tautannya disalin dan ditempel di Chrome laptop ----------------
  const suara = (d) => {
    lapis(d, [0, 0, 820, 656], { g: 'laptop.webp' });
    const s = lapis(d, [0, 0, 820, 656], { k: 'session' }); lapis(s, [0, 40, 820, 616], { g: 'meja.webp' }); const y = youtube(s, ...JENDELA), v1 = y.klip('klip.mp4'), tautan = y.tautan();
    const alas = lapis(s, [0, 430, 820, 178], { k: 'shade' }), bar = lapis(s, [0, 458, 820, 150], { k: 'bars' }), batang = Array.from({ length: 41 }, (_, i) => lapis(bar, [i * 20 + 5, 150, 10, 160], { k: 'bar' })); lapis(s, [0, 608, 820, 48], { g: 'bilah-chrome.webp' }); lapis(s, [0, 0, 820, 40], { g: 'bar.svg' });
    const c = pusat(s), cincin = [0, 1, 2].map(() => lapis(c.m, [24 - 26, 177 - 26, 52, 52], { k: 'wave' }));
    const L = [322, 250, 476], q = L[2] / 809, t0 = lapis(d, [...L, 562.5 * q], { k: 'win' }); lapis(t0, [0, 0, L[2], 562.5 * q], { g: 'tab-baru.webp' }); const tempelan = lapis(t0, [108.5 * q, 37 * q, 645 * q, 190 * q], { g: 'tab-tempel.webp' }), y2 = youtube(t0, 0, 0, L[2], 562.5 * q), v2 = y2.klip('klip.mp4');
    const kartu = lapis(d, [0, 0, 308, 21], { g: 'tautan.webp', k: 'card' }), salin = tuts(d, 236, 150, ['Ctrl', 'C']), tempel = tuts(d, 520, 350, ['Ctrl', 'V']);
    const K = [.26, .98, 2.86, 6.02], tangan = penunjuk(d, [592, 24], [[.46, .92, 458, 226, .1], [2.2, 2.8, 262, 96, .1], [4.3, 5.1, 640, 420, -.1], [5.45, 5.95, 505, 310, .1], [6.2, 6.7, 700, 540, .1], [7.6, 8.4, 592, 24, .12]], K);
    return { dur: 8.6, video: [v1, v2], kam: [[0, 520, 190, 1.12], [.3, 500, 190, 1.22], [1.15, 410, 328, 1], [2.3, 330, 190, 1.4], [3.85, 410, 328, 1], [4.9, 560, 410, 1.2], [6.5, 555, 405, 1.24], [7.2, 410, 328, 1], [8.0, 520, 190, 1.12]],
      gambar(t, z) {
        c.buka(t, K[0] + .02, 2.06, [[.76, 2.06, 204]], [], K[1]);
        cincin.forEach((e, i) => { const u = seg(t, K[1] + i * .24, K[1] + i * .24 + 1.0); atur(e, u > 0 && u < 1 ? .75 * (1 - u) : 0, 0, 0, .3 + 1.5 * cepat(u, 0, 1)); });
        const ramai = Math.min(halus(t, K[1] + .1, K[1] + .6), 1 - halus(t, 2.35, 2.9)); atur(alas, ramai * .8);
        batang.forEach((e, i) => { const n = .5 + .5 * Math.sin(t * 9.4 + i * .9) * Math.sin(t * 5.1 - i * .47 + 1), g = .42 + .58 * Math.sin(Math.PI * (i + .5) / 41); atur(e, ramai > .002 ? 1 : 0, 0, -ramai * g * (18 + 126 * n)); });
        atur(tautan, t >= K[2] && t < 7.2 ? 1 : 0); salin(t, 3.12); const k = halus(t, 3.95, 4.8) * (1 - halus(t, 7.45, 8.25)), r = lerp(1, .7, k); atur(s, 1, 22 * k, 20 * k, r); s.style.borderRadius = px(8 * k); s.classList.toggle('is-small', k > .001);
        const m = pegas(t - 4.12, 11, .8), g = 1 - halus(t, 7.2, 7.6); atur(t0, seg(t, 4.12, 4.27) * g, 0, (1 - m) * 70 + (1 - g) * 50, lerp(.94, 1, m)); atur(tempelan, t >= 5.36 && t < K[3] + .12 ? 1 : 0); atur(y2.e, t >= K[3] + .12 ? 1 : 0); y2.e.style.boxShadow = 'none';
        const u = halus(t, 4.2, 5.06), b = Math.sin(Math.PI * u), k0 = y.k, ax = (JENDELA[0] + 171.5 * k0) * r + 22 * k, ay = (JENDELA[1] + 52.5 * k0) * r + 20 * k; atur(kartu, ada(t, 3.72, 5.42, .1, .1), lerp(ax, L[0] + 171.5 * q, u), lerp(ay, L[1] + 52.5 * q, u) - 46 * b, lerp(k0 * r, q, u) * (1 + .3 * b)); tempel(t, 5.1);
        tangan(t, z);
      } };
  };

  // ---------------- 3. transfer file: dua file dipilih, Get, lalu mendarat di laptop ----------------
  const berkas = (d) => {
    const F = .82, q = (r) => r.map((v) => v * F), l = (r, g, k) => lapis(d, q(r), { g, k }); // jendelanya 1000x800
    l([0, 40, 1000, 760], 'meja.webp'); lapis(d, [0, 0, 820, 656], { k: 'dim' }); l([0, 0, 1000, 40], 'f-bar.svg'); lapis(d, [0, 0, 820, 32.8], { k: 'dim' }); l([20, 40, 960, 720], 'f-dasar.svg', 'box');
    const kaki = [0, 1, 2].map((n) => l([558, 723.5, 422, 36.5], `f-kaki${n}.svg`)), kiri = [3, 5].map((n) => l([20, 723.5, 422, 36.5], `f-kiri${n}.svg`)), lama = l([20, 219, 422, 68], 'f-lama.svg'), get = l([454, 431, 92, 38], 'f-get.svg');
    const biru = [l([558, 287, 422, 34], 'f-lake.svg'), l([558, 321, 422, 34], 'f-morning.svg')], tiba = [0, 1].map(() => lapis(d, q([20, 0, 422, 34]), { k: 'glow' })), baru = [1, 2].map((n) => { const e = lapis(d, q([0, 0, 422, 34]), { k: 'file' }); lapis(e, q([0, 0, 422, 34]), { g: `f-baru${n}.svg` }); return e; });
    const antre = lapis(d, q([20, 699.75, 960, 60.25]), { k: 'queue' }); lapis(antre, q([0, 0, 960, 60.25]), { g: 'f-antre.svg' }); const maju = lapis(antre, q([577, 27.15, 276, 6]), { k: 'fill' }), teks = lapis(antre, q([20, 18, 400, 24]), { k: 'text' });
    const ctrl = tuts(d, 556, 300, ['Ctrl']), K = [.98, 1.72, 2.62], S = [2.72, 3.12], tangan = penunjuk(d, [430, 560], [[.35, .92, 566, 250, -.12], [1.2, 1.62, 584, 278, .1], [2.0, 2.54, 414, 370, .1], [2.95, 3.6, 330, 470, .1], [6.7, 7.4, 430, 560, .1]], K);
    return { dur: 7.8, kam: [[0, 410, 328, 1], [.45, 600, 260, 1.32], [1.85, 430, 330, 1.12], [2.7, 410, 328, 1], [4.3, 250, 230, 1.32], [6.2, 410, 328, 1]],
      gambar(t, z) {
        const hilang = 1 - halus(t, 6.35, 6.75), n = t < K[0] || hilang <= .5 ? 0 : t < K[1] ? 1 : 2; kaki.forEach((e, i) => atur(e, i === n ? 1 : 0)); biru.forEach((e, i) => atur(e, t >= K[i] ? hilang : 0)); atur(get, t >= K[0] ? hilang : 0, 0, 0, 1 - .07 * Math.sin(Math.PI * seg(t, K[2], K[2] + .22)));
        ctrl(t, 1.3); atur(lama, 1, 0, 68 * F * halus(t, 2.75, 3.25) * (1 - halus(t, 6.45, 6.95)));
        baru.forEach((e, i) => { const u = halus(t, S[i], S[i] + .95), b = Math.sin(Math.PI * u), y0 = 287 + 34 * i, y1 = 219 + 34 * i; atur(e, t >= S[i] ? hilang : 0, lerp(558, 20, u) * F, (lerp(y0, y1, u) - 70 * b) * F, 1 + .07 * b, -2.4 * b); e.style.setProperty('--lift', b.toFixed(3)); atur(tiba[i], .5 * (1 - seg(t, S[i] + .9, S[i] + 1.7)) * (t > S[i] + .9 ? 1 : 0), 0, y1 * F); });
        const p = halus(t, S[0], S[1] + .95), sudah = t >= S[1] + .95 && hilang > .5; atur(kiri[0], sudah ? 0 : 1); atur(kiri[1], sudah ? 1 : 0); const a = pegas(t - 2.66, 14, .9) * (1 - halus(t, 4.45, 4.75)); atur(antre, a > .01 ? 1 : 0, 0, (1 - a) * 52); maju.style.transform = `scaleX(${p.toFixed(4)})`; const isi = `${p < .5 ? 'Lake.png' : 'Morning.png'}… ${Math.round(100 * p)}%`; if (teks.textContent !== isi) teks.textContent = isi;
        tangan(t, z);
      } };
  };

  // ---------------- 4. mode game: mouse terkunci, kameranya ikut berputar ----------------
  const game = (d) => {
    const G = 1517, dunia = lapis(d, [410 - G / 2, 40, G, 616], { g: 'game.webp' }), kompas = lapis(d, [260, 62, 300, 26], { k: 'compass' }), pita = lapis(kompas, [150 - 360, 0, 720, 26], { g: 'kompas.svg' }), jarum = lapis(d, [409, 60, 2, 9], { k: 'needle' });
    const bidik = lapis(d, [399, 337, 22, 22], { g: 'bidik.svg' }); lapis(d, [0, 0, 820, 40], { g: 'bar.svg' });
    const c = pusat(d, ['kendali.svg', [119, 122, 257, 126], 1.62]), alas = lapis(d, [330, 556, 160, 72], { k: 'pad' }), mouse = lapis(alas, [64, 12, 32, 48], { g: 'mouse.svg' });
    const K = [1.0, 2.5], tangan = penunjuk(d, [300, 440], [[.3, .92, 592, 22, -.12], [1.22, 1.56, 500, 148, .1], [1.84, 2.42, 205, 186, .1], [2.52, 2.9, 410, 348, .06], [7.75, 8.4, 300, 440, .1]], K);
    const arah = (t) => -25 * (halus(t, 3.1, 4.3) - halus(t, 4.6, 6.1)) + 26 * (halus(t, 4.6, 6.1) - halus(t, 6.45, 7.6)); // derajat
    return { dur: 8.7, kam: [[0, 410, 328, 1], [.75, 540, 180, 1.2], [1.65, 330, 210, 1.3], [2.6, 410, 348, 1]],
      gambar(t, z) {
        const y = arah(t), kunci = Math.min(halus(t, 2.72, 3.0), 1 - halus(t, 7.6, 7.85)), naik = 5 * Math.sin(t * 1.7) * kunci; atur(dunia, 1, -y * Math.PI / 180 * 546, naik, 1.04); atur(pita, 1, -y * 4); for (const e of [kompas, jarum]) atur(e, kunci); atur(bidik, kunci, 0, 0, lerp(1.7, 1, kunci));
        c.buka(t, K[0] + .02, K[1] + .06, [[1.44, 3, 128]], [[2.24, 3, 166]]); const a = pegas(t - 2.85, 12, .85) * (1 - halus(t, 7.6, 7.95)); atur(alas, a > .01 ? cl(a) : 0, 0, (1 - a) * 40); atur(mouse, 1, y * 1.5, 0, 1, y * .28);
        tangan(t, z, t < 2.6 ? 1 : t < 7 ? 1 - seg(t, 2.72, 2.88) : seg(t, 7.7, 7.85));
      } };
  };

  // ---------------- 5. layar kunci dan izin Administrator: masuk ke Windows, menyalakan perlindungannya, dan menjawab "Yes" ----------------
  const kunci = (d) => {
    lapis(d, [0, 40, 820, 616], { g: 'meja.webp' }); lapis(d, [0, 608, 820, 48], { g: 'bilah-aman.webp' }); const w = jendela(d, [65, 52, 689, 534.5], 'aman-0.webp'), aman = lapis(d, [65, 52, 689, 534.5], { g: 'aman-1.webp' }), tekan = lapis(d, [266, 364, 120, 33], { k: 'press' });
    const gelap = lapis(d, [0, 40, 820, 616], { k: 'dim' }), izin = jendela(d, [181.5, 152, 457, 376], 'uac.webp'), ya = lapis(izin, [25, 318.5, 203, 32], { k: 'press' });
    const k = lapis(d, [0, 40, 820, 616], { k: 'lock' }), q = 616 / 1440; lapis(k, [0, 0, 820, 616], { g: 'kunci-1.webp' }); const kotak = [(980 - 321) * q, 799 * q, 600 * q, 80 * q], kosong = lapis(k, kotak, { g: 'kunci-kosong.webp' }), isi = lapis(k, kotak, { g: 'kunci-isi.webp' }), panah = lapis(k, [512, 346, 22, 25], { k: 'row' }), jam = lapis(k, [0, 0, 820, 616], { g: 'kunci-0.webp' }); lapis(d, [0, 0, 820, 40], { g: 'bar.svg' });
    const K = [.78, 3.02, 5.0, 6.42], ketik = Array.from({ length: 9 }, (_, i) => 1.5 + i * .13 + .03 * Math.sin(i * 2.1)), tangan = penunjuk(d, [560, 520], [[.25, .7, 470, 460, .1], [1.0, 1.4, 410, 440], [2.62, 2.96, 522, 400, -.1], [4.3, 4.92, 327, 382, .12], [5.75, 6.34, 308, 488, .1], [6.8, 7.4, 560, 520, .1]], K);
    return { dur: 10.2, kam: [[0, 410, 328, 1], [.95, 410, 380, 1.46], [3.1, 410, 328, 1], [4.2, 380, 340, 1.22], [5.2, 410, 335, 1.12], [6.7, 385, 330, 1.22], [8.8, 410, 328, 1]],
      gambar(t, z) {
        const naik = halus(t, K[0], K[0] + .5), n = ketik.filter((x) => t >= x).length, kunci2 = halus(t, 9.3, 9.85); atur(jam, t < 5 ? 1 - .3 * naik : 1, 0, t < 5 ? -620 * naik : -620 * (1 - kunci2));
        const buka = halus(t, 3.16, 3.7); atur(k, t < 5 ? 1 - buka : t > 9.2 ? 1 : 0, 0, 0, t < 5 ? 1 + .05 * buka : 1); k.classList.toggle('is-shade', t > 9.2); atur(kosong, n && t < 5 ? 1 : 0); atur(isi, n && t < 5 ? 1 : 0); potong(isi, 0, 1 - (28 + 17.4 * n) / 600, 0, 0); atur(panah, t > 2.86 && t < 5 ? 1 : 0);
        const u = pegas(t - 3.5, 11, .82), ada1 = seg(t, 3.5, 3.65), geser = (1 - u) * 60, s = lerp(.94, 1, u); atur(w, ada1, 0, geser, s); atur(aman, halus(t, 6.85, 7.1), 0, 0, 1); atur(tekan, ada(t, K[2] - .16, K[2] + .2, .06, .1));
        const v = pegas(t - 5.28, 17, .85) * (t < K[3] + .12 ? 1 : 0); atur(gelap, ada(t, 5.22, K[3] + .28, .12, .16)); atur(izin, t >= 5.28 && t < K[3] + .12 ? seg(t, 5.28, 5.36) : 0, 0, 0, lerp(.93, 1, v)); atur(ya, ada(t, 6.24, K[3] + .12, .06, .02)); tangan(t, z);
      } };
  };

  // ---------------- 6. terminal: potretnya dibuka huruf demi huruf, seperti diketik ----------------
  const terminal = (d) => {
    const layar = lapis(d, [0, 0, 820, 656], { k: 'shell' }), g = lapis(layar, [0, 0, 820, 656], { g: 'terminal.webp' }), kursor = lapis(layar, [0, 0, 9, 17], { k: 'caret' });
    const s = 820 / 1480, atas = (n) => (90 + 32 * n) * s, tepi = (n) => (21 + 16.33 * n) * s, tinggi = 36 * s;
    // baris, huruf awal, huruf akhir, mulai, lama; lalu baris hasilnya
    const TIK = [[0, 36, 61, .7, 1.35], [14, 36, 83, 3.3, 1.85]], HASIL = [[2.25, 1, 14, .055], [5.35, 15, 21, .05]];
    const huruf = (t, [, a, b, m, l]) => { const n = b - a; let k = 0; for (let i = 0; i < n; i++) if (t >= m + l * (i + .32 * Math.sin(i * 2.7)) / n) k++; return a + k; };
    return { dur: 8.8, kam: [[0, 330, 180, 1.4], [2.2, 300, 200, 1.3], [3.2, 400, 340, 1.22], [5.2, 410, 328, 1], [8.1, 330, 180, 1.4]],
      gambar(t) {
        let baris = 0, kolom = 36; if (t < 8.3) { kolom = huruf(t, TIK[0]); if (t >= HASIL[0][0]) { baris = Math.min(14, 1 + Math.floor((t - HASIL[0][0]) / HASIL[0][3])); kolom = baris === 14 ? huruf(t, TIK[1]) : 0; } if (t >= HASIL[1][0]) { baris = Math.min(21, 15 + Math.floor((t - HASIL[1][0]) / HASIL[1][3])); kolom = baris === 21 ? 36 : 0; } }
        const y = atas(baris), x = tepi(kolom), p = (a, b) => `${(a / 8.2).toFixed(3)}% ${(b / 6.56).toFixed(3)}%`; g.style.clipPath = `polygon(0 0,100% 0,${p(820, y)},${p(x, y)},${p(x, y + tinggi)},${p(0, y + tinggi)})`;
        const diam = !TIK.some(([, , , m, l]) => t >= m && t < m + l); atur(kursor, kolom && (!diam || t % 1.06 < .56) ? 1 : 0, x + 1, y);
      } };
  };

  const FILM = [mulus, suara, berkas, game, kunci, terminal];
  // film ke-n di dalam el: main(), henti(), ke(detik), dan utuh(detik) untuk gambar diamnya, tanpa kamera dan penunjuk
  return (el, n) => {
    const k = document.createElement('div'), d = document.createElement('div'); k.className = 'reel'; d.className = 'reel__world'; k.append(d); k.setAttribute('aria-hidden', 'true');
    const f = FILM[n](d), kam = kamera(f.dur, f.kam), video = f.video || []; let t = 0, lalu = 0, jalan = 0;
    const lihat = (x, y, z) => { const w = W / 2 / z, h = H / 2 / z; d.style.transform = `translate(${luar(W / 2 - cl(x, w, W - w) * z)},${luar(H / 2 - cl(y, h, H - h) * z)}) scale(${(z / Z).toFixed(5)})`; };
    // videonya berjalan sendiri selama filmnya berjalan, dan disamakan lagi bila melenceng
    const samakan = (longgar) => video.forEach((v) => { if (Math.abs(v.currentTime - t) > longgar) v.currentTime = t; });
    const ke = (s) => { t = ((s % f.dur) + f.dur) % f.dur; const [x, y, z] = kam(t); lihat(x, y, z); f.gambar(t, z); samakan(jalan ? .3 : .02); };
    const langkah = (kini) => { if (!jalan) return; const t0 = t; ke(t + Math.min(.1, (kini - lalu) / 1000)); if (t < t0) video.forEach((v) => { v.play().catch(() => {}); }); lalu = kini; jalan = requestAnimationFrame(langkah); };
    const sampai = (v) => new Promise((ok) => { if (v.readyState > 1) ok(); else { v.addEventListener('loadeddata', ok, { once: true }); setTimeout(ok, 6000); } }); // i18n-ok: nama peristiwa
    ke(0); el.append(k);
    return { el: k, dur: f.dur, ke, siap: Promise.all([...[...k.querySelectorAll('img')].map((i) => i.decode()), ...video.map(sampai)]),
      utuh(s) { ke(s); lihat(W / 2, H / 2, 1); k.classList.add('is-still'); },
      main() { if (jalan) return; lalu = performance.now(); jalan = requestAnimationFrame(langkah); video.forEach((v) => { v.play().catch(() => {}); }); },
      henti() { cancelAnimationFrame(jalan); jalan = 0; video.forEach((v) => v.pause()); } };
  };
})();

// Pemandangan piksel untuk overlay privasi. PC yang diremote menggambarnya sendiri di monitornya (pemandangan.go); berkas ini hanya untuk
// kartu dan pratinjau di sini. Keduanya menghitung gambar yang persis sama, piksel demi piksel, hanya dari nama, ukuran, dan waktunya:
// yang diubah di sini diubah juga di sana (TestScenesMatch membandingkannya). Semua hitungannya bilangan bulat 32 bit. Huruf dan gambar
// kecilnya ada di pemandangan-data.js, yang dibaca keduanya.
const Pemandangan = (() => {
  const D = SCENE_DATA, mul = Math.imul;
  const div = (a, b) => (a / b) | 0;
  const hash = (n) => { n = mul(n ^ 0x5bd1e995, 0x27d4eb2d); n ^= n >>> 15; n = mul(n, 0x85ebca6b); n ^= n >>> 13; return n >>> 0; };
  const rnd = (a, b, m) => hash((mul(a, 7919) + mul(b, 104729)) | 0) % m; // 0 sampai m-1, selalu sama untuk a dan b yang sama
  const sin = (a) => { // satu putaran 1024, hasilnya -256 sampai 256
    a &= 1023;
    const y = a & 511, p = mul(y, 512 - y) >> 8, v = p + ((((mul(p, p) >> 8) - p) * 58) >> 8);
    return a < 512 ? v : -v;
  };
  const mix = (a, b, k) => { // k dari 0 (a) sampai 256 (b)
    const j = 256 - k;
    return ((((a >> 16) * j + (b >> 16) * k) >> 8) << 16) | ((((a >> 8 & 255) * j + (b >> 8 & 255) * k) >> 8) << 8) | (((a & 255) * j + (b & 255) * k) >> 8);
  };
  const tri = (a, n) => { if (n <= 0) return 0; a %= 2 * n; return a < n ? a : 2 * n - a; }; // bolak-balik antara 0 dan n

  const SHADE = 0x05060c; // bayangan tulisannya
  class Seni {
    constructor(w, h, marks) { this.w = w; this.h = h; this.p = new Uint32Array(w * h); this.marks = marks; }
    px(x, y, c) { if (x >= 0 && y >= 0 && x < this.w && y < this.h) this.p[y * this.w + x] = c; }
    blend(x, y, c, k) { if (x >= 0 && y >= 0 && x < this.w && y < this.h) { const i = y * this.w + x; this.p[i] = mix(this.p[i], c, k); } }
    rect(x, y, w, h, c) {
      const x1 = Math.min(this.w, x + w), y1 = Math.min(this.h, y + h);
      x = Math.max(0, x); y = Math.max(0, y);
      for (; y < y1; y++) for (let i = x; i < x1; i++) this.p[y * this.w + i] = c;
    }
    shade(x, y, w, h, c, k) {
      const x1 = Math.min(this.w, x + w), y1 = Math.min(this.h, y + h);
      x = Math.max(0, x); y = Math.max(0, y);
      for (; y < y1; y++) for (let i = x; i < x1; i++) { const j = y * this.w + i; this.p[j] = mix(this.p[j], c, k); }
    }
    grad(y0, y1, a, b) { for (let y = y0; y < y1; y++) this.rect(0, y, this.w, 1, mix(a, b, div((y - y0) * 256, Math.max(1, y1 - y0 - 1)))); }
    disc(cx, cy, r, c) { this.oval(cx, cy, r, r, c); }
    oval(cx, cy, rx, ry, c) {
      if (rx < 1 || ry < 1) return;
      const n = rx * rx * ry * ry + rx * ry * Math.min(rx, ry);
      for (let y = -ry; y <= ry; y++) for (let x = -rx; x <= rx; x++) if (x * x * ry * ry + y * y * rx * rx <= n) this.px(cx + x, cy + y, c);
    }
    ring(cx, cy, r, c) {
      for (let y = -r; y <= r; y++) for (let x = -r; x <= r; x++) { const d = x * x + y * y - r * r; if (d < r && d >= -r) this.px(cx + x, cy + y, c); }
    }
    glow(cx, cy, r, c, k) { // paling terang di tengah
      for (let y = -r; y <= r; y++) for (let x = -r; x <= r; x++) { const d = x * x + y * y; if (d < r * r) this.blend(cx + x, cy + y, c, div(k * (r * r - d), r * r)); }
    }
    sprite(name, x, y, z, flip, swap) { // z = besarnya satu titik; swap = warna pengganti untuk satu huruf palet
      const s = D.sprites[name];
      for (let r = 0; r < s.rows.length; r++) {
        for (let q = 0; q < s.rows[r].length; q++) {
          const k = s.rows[r].charAt(q);
          if (k === '.') continue;
          this.rect(x + (flip ? s.rows[r].length - 1 - q : q) * z, y + r * z, z, z, swap && k === 'A' ? swap : s.pal[k]);
        }
      }
    }
    text(str, x, y, z, c) {
      for (let i = 0; i < str.length; i++) {
        const m = this.marks[str.charCodeAt(i) - 0x80], g = D.font[str.charAt(i)];
        if (m) this.mark(m, x + (i * 6 + 1) * z, y - z, z, c);
        if (g) for (let r = 0; r < 7; r++) for (let q = 0; q < 5; q++) if (g[r] >> (4 - q) & 1) this.rect(x + (i * 6 + q) * z, y + r * z, z, z, c);
      }
    }
    // satu emoji, 9z x 9z titik; warnanya sendiri, kecuali bayangannya dan yang hanya satu warna (flat)
    mark(m, x, y, z, c) {
      const p = m.px[z - 1], n = 9 * z;
      if (p) for (let i = 0; i < n * n; i++) { const a = p[i * 4 + 3]; if (a) this.blend(x + i % n, y + div(i, n), m.flat || c === SHADE ? c : p[i * 4] << 16 | p[i * 4 + 1] << 8 | p[i * 4 + 2], a + (a >> 7)); }
    }
    // tulisan berbayang di tengah kolom selebar room, dilipat per kata; mengembalikan batas bawahnya
    para(str, cx, y, room, z, c) {
      for (const l of lines(str, room, z)) {
        const x = cx - div(width(l, z), 2);
        this.text(l, x + z, y + z, z, SHADE);
        this.text(l, x, y, z, c);
        y += 10 * z;
      }
      return y;
    }
  }
  const width = (s, z) => Math.max(0, s.length * 6 - 1) * z;
  const widest = (rows, z) => Math.max(0, ...rows.map((l) => width(l, z)));
  // hurufnya hanya kapital, dan tiap emoji (marks) menempati dua huruf; yang tidak ada di sana jadi tanda tanya
  const plain = (s, marks) => {
    let out = '';
    for (let i = 0; i < s.length;) {
      const k = marks.findIndex((m) => s.startsWith(m.k, i)), one = k < 0 ? String.fromCodePoint(s.codePointAt(i)) : marks[k].k, ch = one.toUpperCase();
      i += one.length;
      out += k >= 0 ? String.fromCharCode(0x80 + k, 1) : ch === '\n' || D.font[ch] || ch === ' ' ? ch : ch === '…' ? '...' : '?';
    }
    return out;
  };
  function lines(str, room, z) {
    const out = [];
    for (const row of str.split('\n')) {
      let cur = '';
      for (const word of row.split(' ')) {
        if (cur !== '' && width(cur + ' ' + word, z) > room) { out.push(cur); cur = word; } else cur = cur === '' ? word : cur + ' ' + word;
      }
      out.push(cur);
    }
    return out;
  }
  // angka sebelum tanda % di s diganti n
  const percent = (s, n) => {
    const e = s.indexOf('%');
    let b = e;
    while (b > 0 && s.charAt(b - 1) >= '0' && s.charAt(b - 1) <= '9') b--;
    return e <= b ? s : s.slice(0, b) + n + s.slice(e);
  };
  const step = (t) => { const n = div(t, 9000); return Math.min(99, n + rnd(n, 5, 3)); }; // persen yang naik pelan

  // judul besar dan isinya di kolom selebar room yang tengahnya cx, mulai dari y
  function captionAt(s, o, cx, room, y, c, c2) {
    if (o.mini) return;
    const z = width(o.title, 3) <= room ? 3 : 2;
    if (o.title !== '') y = s.para(o.title, cx, y, room, z, c) + 4;
    if (o.sub !== '') s.para(o.sub, cx, y, room, width(o.sub, 2) <= room ? 2 : 1, c2);
  }
  const caption = (s, o, y, c, c2) => captionAt(s, o, div(s.w, 2), s.w - 32, y, c, c2);
  function stars(s, n, y1, t, seed) {
    for (let i = 0; i < n; i++) {
      const k = 90 + rnd(i, seed, 100) + (sin(div(t, 3 + rnd(i, seed + 4, 5)) + rnd(i, seed + 1, 1024)) >> 2);
      s.blend(rnd(i, seed + 2, s.w), rnd(i, seed + 3, y1), 0xffffff, Math.max(20, Math.min(256, k)));
    }
  }
  function skyline(s, base, seed, w0, w1, h0, h1, body, light, t) {
    for (let x = 0, i = 0; x < s.w; i++) {
      const w = w0 + rnd(seed, i * 3, w1 - w0 + 1), h = h0 + rnd(seed, i * 3 + 1, h1 - h0 + 1), top = base - h;
      s.rect(x, top, w - 1, h, body);
      if (rnd(seed, i * 3 + 2, 3) === 0) {
        s.rect(x + (w >> 1), top - 8, 1, 8, body);
        if ((t >> 9) + i & 1) s.px(x + (w >> 1), top - 9, 0xff4d4d);
      }
      for (let y = top + 4; y < base - 5; y += 6) {
        for (let q = 3; q < w - 4; q += 5) {
          const id = seed * 911 + i * 131 + y * 7 + q;
          if (rnd(id, 1, 100) < 40 !== rnd(id, div(t + rnd(id, 2, 5000), 5000), 100) < 5) s.rect(x + q, y, 2, 3, mix(light, body, rnd(id, 3, 3) * 50));
        }
      }
      x += w;
    }
  }
  // derau halus 0 sampai 255: petak 16 titik
  function noise(x, y) {
    const X = x >> 4, Y = y >> 4, fx = x & 15, fy = y & 15;
    const a = rnd(X, Y, 256) * (16 - fx) + rnd(X + 1, Y, 256) * fx, b = rnd(X, Y + 1, 256) * (16 - fx) + rnd(X + 1, Y + 1, 256) * fx;
    return (a * (16 - fy) + b * fy) >> 8;
  }

  // derau satu arah dengan belokan halus, untuk garis yang meliuk: 0 sampai 255, petak 256 titik
  function soft(x, y) {
    const X = x >> 8, f = x & 255, e = f * f * (768 - 2 * f) >> 16;
    return (rnd(X, y, 256) * (256 - e) + rnd(X + 1, y, 256) * e) >> 8;
  }
  const breathes = (t) => sin(div(t, 5) + (noise(div(t, 90), 17) >> 1)) > 0; // kucingnya: tidak sepenuhnya teratur

  // Tidak ada yang berputar sebagai rekaman: yang keluar dari layar kembali sebagai yang lain (nomornya ikut berapa kali ia sudah lewat), dan yang bergoyang
  // memakai beberapa irama yang tidak pernah bertemu, atau derau.
  const SCENES = {
    aurora(s, t, o) {
      const { w, h } = s, land = div(h * 80, 100);
      s.grad(0, h, 0x040817, 0x12304a);
      stars(s, div(w * h, 900), land, t, 10);
      for (let k = 0; k < 2; k++) {
        for (let x = 0; x < w; x++) {
          const y0 = div(h * (12 + k * 9), 100) + (sin(x * 3 + div(t, 14) + k * 400) * div(h, 14) >> 8) + (sin(x * 7 - div(t, 10) + k * 300) * div(h, 26) >> 8);
          const len = div(h * 34, 100) + ((noise(div(x, 2) + div(t, 110) + k * 700, div(t, 150) + k * 300) - 128) * div(h, 7) >> 7), k0 = 34 + (noise(div(x, 3) - div(t, 140) + k * 500, div(t, 130) + 900) * 116 >> 8);
          for (let i = 0; i < len; i++) s.blend(x, y0 + i, mix(k ? 0x35e0c8 : 0x4dffa6, k ? 0x4a55ff : 0x9a4dff, div(i * 256, len)), i < 5 ? div(k0 * i, 5) : div(k0 * (len - i), len));
        }
      }
      for (let k = 0; k < 2; k++) {
        for (let x = 0; x < w; x++) {
          const y = land + k * div(h, 14) - (noise(x * (k ? 1 : 2) + k * 777, k * 90) * div(h, k ? 11 : 6) >> 8);
          s.rect(x, y, 1, h - y, k ? 0x050a14 : 0x0a1626);
        }
      }
      const cx = div(w * 82, 100), cy = div(h * 88, 100);
      s.rect(cx, cy, 13, 8, 0x160f12); for (let i = 0; i < 5; i++) s.rect(cx - 2 + i, cy - 1 - i, 17 - 2 * i, 1, 0x241a20);
      s.rect(cx + 4, cy + 2, 4, 3, 0xffc861); s.glow(cx + 6, cy + 3, 16, 0xffc861, 60);
      caption(s, o, div(h * 40, 100), 0xeafff6, 0xb9e8dd);
    },
    hujan(s, t, o) {
      const { w, h } = s, g = div(h * 86, 100), storm = div(t, 11000), m = t % 11000 - rnd(storm, 44, 8000), lit = rnd(storm, 45, 4) > 0 && ((m >= 0 && m < 80) || (m > 170 && m < 270)) ? 110 : 0; // petirnya tidak pernah berjarak sama
      s.grad(0, g, mix(0x0a0f2c, 0xc4ceff, lit), mix(0x43305f, 0xc4ceff, lit));
      const mx = div(w * 90, 100), my = div(h * 15, 100), r = div(Math.min(w, h), 15);
      s.glow(mx, my, r * 3, 0xf3e6b8, 60); s.disc(mx, my, r, 0xf3e6b8); s.disc(mx - (r >> 1), my - (r >> 2), r >> 2, 0xd9c894); s.disc(mx + (r >> 2), my + (r >> 1), r >> 3, 0xd9c894);
      for (let i = 0; i < 9; i++) {
        const x = (rnd(i, 21, w) + div(t, 90 + rnd(i, 22, 60))) % (w + 120) - 60, y = div(h * (8 + rnd(i, 23, 18)), 100);
        for (let j = 0; j < 4; j++) s.oval(x + j * 13, y + (rnd(i, 24 + j, 5) - 2), 14, 5 + rnd(i, 30 + j, 3), mix(0x1b1a3d, 0xc4ceff, lit >> 1));
      }
      skyline(s, g, 1, 16, 28, div(h * 26, 100), div(h * 56, 100), 0x1d1c46, 0x7d76b8, t);
      skyline(s, g, 2, 28, 48, div(h * 14, 100), div(h * 38, 100), 0x0d0f28, 0xffc861, t);
      const cat = div(w * 13, 100), roof = div(h * 60, 100); // atap dengan kucing yang menunggu
      s.rect(cat - 30, roof, 74, g - roof, 0x080a1c); s.rect(cat - 33, roof - 3, 80, 3, 0x14173a);
      for (let y = roof + 8; y < g - 6; y += 12) for (let q = -20; q < 36; q += 14) if (rnd(y, q + 50, 3) > 0) s.rect(cat + q, y, 5, 6, 0xffc861);
      s.sprite(rnd(t >> 9, 46, 6) === 0 ? 'duduk2' : 'duduk', cat, roof - 3 - D.sprites.duduk.rows.length, 1, false, 0);
      for (let y = g; y < h; y++) { // jalan basah memantulkan kotanya
        const from = Math.max(0, g - 1 - (y - g) * 2), off = sin(y * 90 + div(t, 2)) * 3 >> 8;
        for (let x = 0; x < w; x++) s.p[y * w + x] = mix(s.p[from * w + Math.max(0, Math.min(w - 1, x + off))], 0x0a0c1d, 150);
      }
      for (let i = 0; i < div(w, 22); i++) { // riak
        const a = (t + rnd(i, 41, 900)) % 900, q = div(t + rnd(i, 41, 900), 900), x = rnd(i * 31 + q, 42, w), y = g + 3 + rnd(i * 31 + q, 43, Math.max(1, h - g - 5)), e = 1 + div(a, 130);
        if (a < 650) { s.blend(x - e, y, 0xb7c6ff, 110); s.blend(x + e, y, 0xb7c6ff, 110); s.blend(x, y - 1, 0xb7c6ff, 70); s.blend(x, y + 1, 0xb7c6ff, 70); }
      }
      for (let i = 0; i < div(w * h, 620); i++) {
        const u = rnd(i, 52, h + 40) + div(t * (26 + rnd(i, 51, 14)), 100), y = u % (h + 40) - 20, x = rnd(i * 5003 + div(u, h + 40), 53, w + 60) - div(y, 5); // tiap jatuh di tempat lain
        for (let j = 0; j < 5; j++) s.blend(x - (j >> 2), y + j, 0xa9bcff, 40 + rnd(i, 54, 70));
      }
      caption(s, o, div(h * 14, 100), 0xffffff, 0xd5dcff);
    },
    akuarium(s, t, o) {
      const { w, h } = s, sand = div(h * 85, 100);
      s.grad(0, h, 0x2aa3cf, 0x05263f);
      for (let k = 0; k < 6; k++) {
        const x0 = div(w * (k * 19 + 4), 100) + ((sin(div(t, 9) + k * 170) * 9 + sin(div(t, 23) + k * 310) * 7) >> 8);
        for (let y = 0; y < sand; y++) s.shade(x0 - div(y, 3), y, 12 + div(y, 7), 1, 0xffffff, Math.max(0, 26 - div(y * 26, sand)));
      }
      for (let x = 0; x < w; x++) {
        const y = sand + (sin(x * 9) * 3 >> 8) + (sin(x * 23) * 2 >> 8);
        s.rect(x, y, 1, h - y, 0xd3b06a);
        for (let i = 0; i < 3; i++) s.px(x, y + rnd(x, i, Math.max(1, h - y)), i ? 0xb8934f : 0xf0d596);
      }
      for (let i = 0; i < div(w, 60) + 2; i++) {
        const x = rnd(i, 61, w), r = 5 + rnd(i, 62, 6), c = [0xff6f91, 0xff9671, 0xc06cff][rnd(i, 63, 3)];
        for (let j = 0; j < 5; j++) s.disc(x + rnd(i * 7 + j, 64, r * 3) - r, sand + 4 - rnd(i * 7 + j, 65, r * 2), 3 + rnd(i * 7 + j, 66, 3), mix(c, 0x05263f, j * 26));
      }
      for (let i = 0; i < div(w, 17); i++) {
        const x = rnd(i, 71, w), n = div(h * (14 + rnd(i, 72, 34)), 100), c = rnd(i, 73, 2) ? 0x1f9d62 : 0x127a55;
        for (let j = 0; j < n; j++) {
          const dx = div((sin(div(t, 5) + j * 9 + x * 40) * 3 + sin(div(t, 13) + j * 5 + x * 17) * 2) * j, 256 * 45);
          s.rect(x + dx, sand + 5 - j, j * 3 < n * 2 ? 3 : 2, 1, j % 9 < 5 ? c : mix(c, 0xa6ff9e, 50));
        }
      }
      for (let i = 0; i < 26; i++) {
        const n = h + 30, u = div(t * (14 + rnd(i, 81, 16)), 1000) + rnd(i, 82, n), id = i * 5003 + div(u, n), y = n - u % n - 10, x = div(w * (12 + 38 * (i % 3)), 100) + rnd(id, 83, 26) - 6 + (sin(y * 12 + id * 99) * 3 >> 8), r = 1 + i % 3;
        s.blend(x - r, y, 0xdff6ff, 150); s.blend(x + r, y, 0xdff6ff, 150); s.blend(x, y - r, 0xffffff, 220); s.blend(x, y + r, 0xdff6ff, 120);
        if (r > 1) { s.blend(x - 1, y - r + 1, 0xffffff, 160); s.blend(x + 1, y - r + 1, 0xffffff, 90); s.blend(x - 1, y + r - 1, 0xdff6ff, 80); s.blend(x + 1, y + r - 1, 0xdff6ff, 80); }
      }
      for (let i = 0; i < 9; i++) {
        const n = w + 90, u = div(t * (12 + rnd(i, 92, 22)), 1000) + rnd(i, 93, n), id = i * 5003 + div(u, n), z = i % 4 === 3 ? 2 : 1, left = rnd(id, 91, 2) === 1, d = u % n - 45; // tiap lewat ikan lain
        const y = div(sand * (10 + rnd(id, 94, 70)), 100) + (sin(div(t, 4) + i * 130) * 5 >> 8);
        s.sprite((div(t, 180) + i) % 2 ? 'ikan2' : 'ikan', left ? w - d - 20 * z : d, y, z, left, [0xff8a2b, 0xffd23f, 0x4f8dff, 0xff5d8f][rnd(id, 95, 4)]);
      }
      const cx = 10 + tri(div(t, 60) + 40 + (sin(div(t, 31)) * 40 >> 8), w - 40);
      s.sprite(div(t, 160) % 2 ? 'kepiting2' : 'kepiting', cx, h - 14, 1, false, 0);
      caption(s, o, div(h * 26, 100), 0xffffff, 0xe0f6ff);
    },
    perapian(s, t, o) {
      const { w, h } = s, flick = 160 + ((noise(div(t, 6), 40) * 56 + noise(div(t, 19), 90) * 34) >> 8);
      s.rect(0, 0, w, h, 0x2b1512);
      for (let y = 0, r = 0; y < h; y += 11, r++) {
        for (let x = r & 1 ? -14 : 0, i = 0; x < w; x += 28, i++) s.rect(x + 1, y + 1, 26, 9, mix(0x57281f, 0x2b1512, rnd(r, i, 110)));
      }
      const fw = Math.min(div(w * 62, 100), h), fh = div(h * 50, 100), fx = div(w - fw, 2), fy = div(h * 88, 100) - fh;
      s.rect(fx - 16, fy - 14, fw + 32, fh + 14, 0x4a4246); s.rect(fx - 13, fy - 11, fw + 26, fh + 11, 0x5d5357); s.rect(fx - 26, fy - 24, fw + 52, 10, 0x7a4a2a); s.rect(fx - 26, fy - 24, fw + 52, 3, 0x9a6238);
      s.rect(fx, fy, fw, fh, 0x0d0706);
      for (let y = 0; y < fh; y += 2) { // api: derau yang naik, makin pudar ke atas dan ke tepi
        for (let x = 0; x < fw; x += 2) {
          const n = div(noise(x * 2, y * 2 + div(t, 5)) * 2 + noise(x * 5, y * 4 + div(t * 2, 5)), 3), off = Math.abs(x * 2 - fw), v = n + div(y * 330, fh) - 215 - div(off * off * 150, fw * fw);
          if (v > 0) s.rect(fx + x, fy + y, 2, 2, v > 150 ? 0xfff2b8 : v > 105 ? 0xffc53a : v > 60 ? 0xf5761f : v > 25 ? 0xc02e10 : 0x5a130b);
        }
      }
      const lx = fx + div(fw, 6), ly = fy + fh - 12, lw = div(fw * 2, 3);
      s.rect(lx, ly, lw, 9, 0x5b3320); s.rect(lx, ly, lw, 2, 0x83502f); s.oval(lx, ly + 4, 3, 4, 0xc08a55); s.oval(lx + lw, ly + 4, 3, 4, 0xc08a55);
      s.rect(lx + 14, ly - 7, lw - 28, 8, 0x4b2818); s.rect(lx + 14, ly - 7, lw - 28, 2, 0x73432a);
      for (let i = 0; i < 16; i++) {
        const u = t + rnd(i, 101, 2600), a = u % 2600, id = i * 5003 + div(u, 2600), x = fx + div(fw * (20 + rnd(id, 102, 60)), 100) + (sin(div(a, 3) + id * 70) * (3 + rnd(id, 103, 6)) >> 8);
        s.blend(x, fy + fh - 14 - div(a * fh * (60 + rnd(id, 104, 41)), 260000), 0xffd76a, Math.max(0, 256 - div(a, 11)));
      }
      s.rect(0, div(h * 88, 100), w, h, 0x3a2116); for (let x = 0; x < w; x += 37) s.rect(x, div(h * 88, 100), 1, h, 0x2a170f);
      s.glow(div(w, 2), fy + div(fh * 3, 4), div(Math.max(w, h) * 45, 100), 0xff8b2e, div(flick * 70, 256));
      const c = D.sprites.kucing, z = 2, by = div(h * 88, 100) + 14 - c.rows.length * z;
      s.sprite(breathes(t) ? 'kucing' : 'kucing2', fx + fw - 34, by, z, false, 0);
      caption(s, o, div(h * 5, 100), 0xffe6bd, 0xffc98a);
    },
    angkasa(s, t, o) {
      const { w, h } = s;
      s.grad(0, h, 0x05050f, 0x17102f);
      for (let y = 0; y < h; y += 2) {
        for (let x = 0; x < w; x += 2) {
          const n = noise(x * 2 + div(t, 160), y * 3 + 400) - 130;
          if (n > 0) s.shade(x, y, 2, 2, y * 2 + x > h + div(w, 2) ? 0x7b2ff7 : 0x1f6fff, div(n, 3));
        }
      }
      for (let k = 1; k < 4; k++) {
        for (let i = 0; i < div(w * h, 1500); i++) {
          const u = rnd(i, 110 + k, w) + div(t * k, 90), x = w - 1 - u % w, y = rnd(i * 5003 + div(u, w), 114 + k, h); // yang lewat tepi kiri kembali sebagai bintang lain
          s.blend(x, y, 0xffffff, 60 * k + (sin(div(t, 3 + i % 4) + i * 60) >> 3)); if (k === 3) s.blend(x + 1, y, 0xffffff, 80);
        }
      }
      const r = div(Math.min(w, h), 7), cx = div(w * 80, 100), cy = div(h * 24, 100);
      const ring = (front) => {
        for (let x = -r * 2; x <= r * 2; x++) {
          for (let y = -div(r, 2); y <= div(r, 2); y++) {
            const e = x * x + y * y * 16, a = r * r;
            if (e < a * 4 && e > div(a * 9, 4) && !(e > a * 3 && e < div(a * 13, 4)) && y >= 0 === front) s.px(cx + x, cy + y + div(x, 5), e > a * 3 ? 0xd9b98a : 0xf2dcb0);
          }
        }
      };
      ring(false);
      for (let y = -r; y <= r; y++) {
        for (let x = -r; x <= r; x++) {
          if (x * x + y * y > r * r) continue;
          const band = noise(x + div(t, 70) + 900, (y + r) * 9) >> 6, c = [0xc8663a, 0xe08a4f, 0xf0ad6d, 0xd57845][band];
          s.px(cx + x, cy + y, mix(c, 0x1a0b16, Math.max(0, Math.min(215, div((x + y) * 150, r) + 40))));
        }
      }
      ring(true);
      const q = div(t, 6500), a = t % 6500 - rnd(q, 124, 5000), sx = rnd(q, 121, w), sy = rnd(q, 122, h >> 1);
      if (a >= 0 && a < 700) for (let i = 0; i < 26; i++) s.blend(sx + div(a, 5) - i, sy + div(a, 11) - (i >> 1), 0xffffff, Math.max(0, 230 - i * 9));
      const n = w + 160, fly = div(t * 24, 1000), rx = fly % n - 80, ry = div(h * (66 + rnd(div(fly, n), 123, 15)), 100) + (sin(div(t, 7)) * 10 >> 8);
      for (let i = 0; i < 18; i++) s.rect(rx - 4 - i * 2, ry + 8 + (sin(i * 90 - div(t * 3, 2)) * 3 >> 8), 2, 6 - div(i, 4), i < 5 ? 0xfff2b8 : i < 10 ? 0xffa62b : 0xe0481c);
      s.sprite('roket', rx, ry, 2, false, 0);
      caption(s, o, div(h * 46, 100), 0xffffff, 0xcfc6ff);
    },
    kucing(s, t, o) {
      const { w, h } = s, floor = div(h * 74, 100);
      s.rect(0, 0, w, floor, 0x2a2850); for (let x = 0; x < w; x += 22) s.rect(x, 0, 9, floor, 0x2f2d5a);
      s.rect(0, floor, w, h, 0x4a3040); for (let y = floor, i = 0; y < h; y += 8, i++) s.rect(0, y, w, 1, 0x3b2533); s.rect(0, floor - 4, w, 4, 0x1d1b3a);
      const ww = Math.min(div(h * 40, 100), div(w * 26, 100)), wh = div(h * 42, 100), wx = div(w * 6, 100), wy = div(h * 13, 100);
      s.rect(wx - 5, wy - 5, ww + 10, wh + 10, 0x6b4a3a); s.rect(wx, wy, ww, wh, 0x0d1438);
      for (let i = 0; i < 26; i++) s.blend(wx + rnd(i, 131, ww), wy + rnd(i, 132, wh), 0xffffff, 100 + (sin(div(t, 3 + rnd(i, 139, 5)) + i * 90) >> 2));
      const mr = div(Math.min(ww, wh), 6);
      s.disc(wx + div(ww * 64, 100), wy + div(wh * 34, 100), mr, 0xfff0c0); s.disc(wx + div(ww * 64, 100) + div(mr * 3, 5), wy + div(wh * 34, 100) - div(mr, 4), mr - 1, 0x0d1438);
      s.rect(wx + (ww >> 1) - 1, wy, 3, wh, 0x6b4a3a); s.rect(wx, wy + (wh >> 1) - 1, ww, 3, 0x6b4a3a); s.rect(wx - 9, wy + wh + 5, ww + 18, 4, 0x82594a);
      const px = wx + ww - 16, py = wy + wh + 5; // tanaman di ambang jendela
      s.rect(px, py - 8, 11, 8, 0xc4623f); for (let i = 0; i < 9; i++) s.rect(px + 5 + div((i - 4) * 10, 8), py - 10 - (i % 3) * 5, 2, 6 + (i % 2) * 4, i & 1 ? 0x3fae6a : 0x2b8a52);
      const z = Math.max(2, div(Math.min(w, h * 2), 135)), c = D.sprites.kucing, cw = c.rows[0].length * z, cx = div(w * 60, 100) - (cw >> 1), base = div(h * 87, 100);
      s.oval(cx + (cw >> 1), base + z, (cw >> 1) + 9 * z, 8 * z, 0x8a2f55); s.oval(cx + (cw >> 1), base - z, (cw >> 1) + 7 * z, 6 * z, 0xd4567f); s.oval(cx + (cw >> 1), base - 2 * z, (cw >> 1) + 4 * z, 4 * z, 0xb8416a);
      s.sprite(breathes(t) ? 'kucing' : 'kucing2', cx, base - c.rows.length * z + z, z, false, 0);
      for (let i = 0; i < 3; i++) { // huruf Z: jalan tiap huruf lain, tapi naiknya hampir sama cepat, jadi tidak pernah bertumpuk
        const u = t + i * 1300, a = u % 3900, id = i * 5003 + div(u, 3900), k = Math.min(256, Math.min(a, 3900 - a) >> 1) * (150 + rnd(id, 135, 107)) >> 8;
        if (k < 30) continue;
        const n = 8 + div(a, 320 + rnd(id, 138, 120)), m = div(n * 3, 4) + 1, ink = mix(0x2a2850, 0xffffff, k); // tinggi dan lebarnya
        const x = cx + 4 * z + rnd(id, 133, 13) - 3 - (m >> 1) + div(a, 70 + rnd(id, 134, 50)) + (sin(div(a, 3) + id * 70) * (3 + rnd(id, 136, 5)) >> 8);
        const y = base - c.rows.length * z + 1 - n - div(a, 64 + rnd(id, 137, 4));
        s.rect(x, y, m, 2, ink); s.rect(x, y + n - 2, m, 2, ink);
        for (let j = 2; j < n - 2; j++) s.rect(x + div((m - 2) * (n - 3 - j), n - 5), y + j, 2, 1, ink);
      }
      captionAt(s, o, div(wx + ww + 14 + w, 2), w - wx - ww - 34, div(h * 15, 100), 0xffffff, 0xd8d3ff);
    },
    kopi(s, t, o) {
      const { w, h } = s, table = div(h * 78, 100), z = Math.max(2, div(h, 54)), m = D.sprites.cangkir, cx = div(w, 2) - div(m.rows[0].length * z, 2) + z * 2, cy = table + 3 * z - m.rows.length * z;
      s.grad(0, table, 0x3a2318, 0x6b3f28);
      for (let i = 0; i < 14; i++) { // cahaya lampu yang kabur di belakang
        const r = 6 + rnd(i, 141, 14);
        s.glow(rnd(i, 142, w), rnd(i, 143, table), r, [0xffc861, 0xff9a52, 0xffe3a6][i % 3], 60 + (sin(div(t, 6 + rnd(i, 146, 9)) + i * 170) * 24 >> 8));
      }
      s.rect(0, table, w, h, 0x4a2a1a); s.rect(0, table, w, 3, 0x8a5636); for (let i = 0; i < 9; i++) s.rect(rnd(i, 144, w), table + 8 + i * 6, 30 + rnd(i, 145, 50), 1, 0x3b2014);
      s.oval(cx + div(m.rows[0].length * z, 2) - 2 * z, table + 3 * z, m.rows[0].length * z * 5 >> 3, 3 * z, 0x2e180f);
      s.oval(cx + div(m.rows[0].length * z, 2) - 2 * z, table + 2 * z, m.rows[0].length * z * 9 >> 4, 2 * z, 0xf1e4d2);
      const top = cy + z, mid = cx + 9 * z;
      for (let k = 0; k < 3; k++) { // uap: derau yang naik, jadi bentuknya tidak pernah sama
        for (let i = 0; i < top; i++) {
          const a = Math.max(0, 110 - div(i * 110, Math.max(1, div(top * 9, 10)))), x = mid + (k - 1) * 5 * z + ((soft(i * 9 - div(t * 9, 40), 31 + k) - 128) * (1 + div(i, 4)) >> 7) + ((soft(i * 23 - div(t * 3, 5), 41 + k) - 128) * (1 + div(i, 14)) >> 7);
          s.shade(x, top - i, 2 + (i >> 4), 1, 0xfff4e6, Math.min(div(a * (140 + noise(i * 2 - div(t, 30) + k * 500, 700 + k * 50)), 256), i * 12));
        }
      }
      s.sprite('cangkir', cx, cy, z, false, 0);
      caption(s, o, div(h * 8, 100), 0xffe9c9, 0xffcf96);
    },
    logo(s, t, o) {
      const { w, h } = s, l = D.sprites.logo, z = Math.max(1, div(h, 74)), lw = l.rows[0].length * z, lh = l.rows.length * z, mx = w - lw, my = h - lh;
      s.rect(0, 0, w, h, 0x050507);
      caption(s, o, div(h * 40, 100), 0xffffff, 0xb8bdc7);
      const at = (u) => [tri(div(u * w, 9000), mx), tri(div(u * w, 11000) + 40, my)];
      const n = div(div(t * div(w, 4), 2250), Math.max(1, mx)) + div(div(t * div(w, 4), 2750) + 40, Math.max(1, my)), tint = [0x3b82ff, 0xff4d6d, 0x2ee6a6, 0xffc23d, 0xb56bff, 0xff7a3d, 0x35d6ff][n % 7];
      for (let i = 5; i > 0; i--) { const [x, y] = at(Math.max(0, t - i * 90)); s.shade(x, y, lw, lh, tint, 26 - i * 4); }
      const [x, y] = at(t);
      s.sprite('logo', x, y, z, false, tint);
    },
    jam(s, t, o) {
      const { w, h } = s, z = Math.max(1, div(Math.min(w, div(h * 16, 9)), 62)), cw = 7 * z, ch = 11 * z, gap = z, tw = 6 * cw + 5 * gap + 6 * z;
      let y = !o.mini && o.title + o.sub ? div(h * 20, 100) : div(h - ch, 2) - div(h, 24); // yang bertulisan: tempatnya di bawah
      s.grad(0, h, 0x0d1b2e, 0x26183f); stars(s, div(w * h, 1400), h, t, 150);
      const d = [div(o.now[0], 10), o.now[0] % 10, div(o.now[1], 10), o.now[1] % 10, div(o.now[2], 10), o.now[2] % 10];
      let x = div(w - tw, 2);
      for (let i = 0; i < 6; i++) {
        s.rect(x, y, cw, ch, 0x10131c); s.rect(x, y, cw, ch >> 1, 0x1b202d); s.rect(x, y + (ch >> 1), cw, Math.max(1, z >> 2), 0x05070b);
        s.text(String(d[i]), x + z, y + 2 * z, z, 0xf4f7ff);
        s.shade(x, y + (ch >> 1), cw, ch - (ch >> 1), 0x000000, 46);
        x += cw + gap;
        if (i === 1 || i === 3) { if (o.now[2] & 1) { s.rect(x + (z >> 1), y + 3 * z, z, z, 0x7fb4ff); s.rect(x + (z >> 1), y + 7 * z, z, z, 0x7fb4ff); } x += 3 * z; }
      }
      y += ch + 12;
      if (!o.mini && o.day) y = s.para(o.day, div(w, 2), y, w - 32, 2, 0xb9c8ea);
      caption(s, o, y + div(h, 20), 0xffffff, 0xb9c8ea);
    },
    mata(s, t, o) {
      const { w, h } = s, r = div(h, 7), cy = div(h * 38, 100), q = div(t, 1700), f = Math.min(256, t % 1700), b = t % 4300 - rnd(div(t, 4300), 164, 3900);
      s.grad(0, h, 0x0a0d20, 0x1b1236);
      const spot = (n) => { if (rnd(n, 163, 3) === 0) n--; return [rnd(n, 161, 201) - 100, rnd(n, 162, 141) - 70]; }, [ax, ay] = spot(q), [bx, by] = spot(q + 1); // kadang diam lebih lama
      const px = div((ax * (256 - f) + bx * f) * r, 256 * 170), py = div((ay * (256 - f) + by * f) * r, 256 * 170);
      const lid = b < 0 ? 0 : b < 90 ? div(b * 256, 90) : b < 150 ? 256 : b < 260 ? 256 - div((b - 150) * 256, 110) : 0;
      for (let k = -1; k < 2; k += 2) {
        const cx = div(w, 2) + k * div(r * 3, 2);
        s.glow(cx, cy, r * 2, 0x6f7dff, 36); s.oval(cx, cy, r, r + (r >> 2), 0xf6f7ff);
        s.disc(cx + px, cy + py, div(r * 9, 16), 0x3d6bff); s.disc(cx + px, cy + py, div(r * 5, 16), 0x080a16); s.disc(cx + px - (r >> 2), cy + py - (r >> 2), Math.max(1, r >> 3), 0xffffff);
        const e = div(((r + (r >> 2)) * 2 + 1) * lid, 256);
        for (let y = -r - (r >> 2); y < -r - (r >> 2) + e; y++) for (let x = -r; x <= r; x++) if (x * x * 25 + y * y * 16 <= r * r * 26) s.px(cx + x, cy + y, 0x2c2456);
        if (lid === 256) for (let x = -r; x <= r; x++) s.rect(cx + x, cy + div(r * r - x * x, Math.max(1, r * 3)), 1, 2, 0x5b4fb0); // tertutup: bulu matanya
        for (let x = -r; x <= r; x++) s.rect(cx + x, cy - r - (r >> 1) - (z3(x * k, r)) - 3, 1, 4, 0x5b4fb0);
      }
      caption(s, o, div(h * 66, 100), 0xffffff, 0xbfc4ff);
    },
    tv(s, t, o) {
      const { w, h } = s, bars = [0xc4c4c4, 0xc0bd2b, 0x2bbcc0, 0x2bbf3b, 0xb83bc0, 0xc03131, 0x3140c0], y1 = div(h * 68, 100), y2 = div(h * 76, 100);
      for (let i = 0; i < 7; i++) {
        const x = div(w * i, 7), x2 = div(w * (i + 1), 7);
        s.rect(x, 0, x2 - x, y1, bars[i]); s.rect(x, y1, x2 - x, y2 - y1, i % 2 ? 0x141414 : bars[6 - i]);
        s.rect(x, y2, x2 - x, h - y2, [0x10264a, 0xf0f0f0, 0x33205c, 0x141414, 0x0a0a0a, 0x1d1d1d, 0x141414][i]);
      }
      const pass = div(t, 24), roll = rnd(div(pass, h + 60), 151, 3) > 0 ? pass % (h + 60) - 30 : -99, f = div(t, 70);
      for (let y = 0; y < h; y++) {
        const d = Math.abs(y - roll), k = d < 26 ? 150 - d * 5 : 26, off = d < 26 ? rnd(y, f, 13) - 6 : 0;
        if (off) for (let x = 0, i = y * w; x < w; x++) s.p[i + x] = s.p[i + Math.max(0, Math.min(w - 1, off > 0 ? x + off : x))];
        for (let x = 0; x < w; x++) { const n = rnd(x + y * 1031, f, 256); s.blend(x, y, n * 0x10101, k); }
        if (y & 1) s.shade(0, y, w, 1, 0x000000, 50);
      }
      if (o.title !== '') {
        const z = o.mini ? 1 : width(o.title, 3) < w - 60 ? 3 : 2, rows = lines(o.title, w - 60, z), wide = widest(rows, z), bw = wide + 14 * z, bh = (7 + 10 * rows.length) * z;
        const x = tri(div(t, 45), w - bw), y = tri(div(t, 60) + 30, (o.mini || o.sub === '' ? h : h - 40) - bh);
        s.rect(x, y, bw, bh, 0x0a0a0a); s.rect(x, y, bw, z, 0xe9e9e9); s.rect(x, y + bh - z, bw, z, 0xe9e9e9);
        rows.forEach((l, i) => s.text(l, x + 7 * z + div(wide - width(l, z), 2), y + (5 + 10 * i) * z, z, 0xf4f4f4));
      }
      if (!o.mini && o.sub !== '') {
        const rows = lines(o.sub, w - 32, 1), u = widest(rows, 1) + 16, y0 = h - 14 - 10 * rows.length;
        s.rect(div(w - u, 2), y0 - 5, u, 7 + 10 * rows.length, 0x0a0a0a); s.para(o.sub, div(w, 2), y0, w - 32, 1, 0xf4f4f4);
      }
    },
    bsod(s, t, o) {
      const { w, h } = s, x = div(w * 12, 100), z = Math.max(1, div(h, 45)), room = div(w * 78, 100);
      s.rect(0, 0, w, h, 0x0b67c2);
      if (o.mini) { s.text(':(', x, div(h * 20, 100), 5, 0xffffff); s.rect(x, div(h * 66, 100), w - 2 * x, 3, 0x3f8fdd); s.rect(x, div(h * 66, 100), div((w - 2 * x) * step(t), 100), 3, 0xffffff); return; }
      let y = div(h * 16, 100);
      s.text(':(', x, y, z, 0xffffff); y += 9 * z;
      for (const l of lines(o.title.replace(/^:\( /, ''), room, 2)) { s.text(l, x, y, 2, 0xffffff); y += 20; }
      y += 6;
      for (const l of lines(percent(o.sub, step(t)), room, 1)) { s.text(l, x, y, 1, 0xe3f0ff); y += 11; }
      const q = Math.max(1, div(h, 135)), y0 = y + 8; // hanya hiasan, tidak berisi apa pun
      if (y0 + 25 * q > h - 8) return;
      s.rect(x, y0, 25 * q, 25 * q, 0xffffff);
      for (let r = 0; r < 21; r++) {
        for (let k = 0; k < 21; k++) {
          const e = Math.min(r, 20 - r), f = Math.min(k, 20 - k), eye = e < 8 && f < 8 && !(r > 12 && k > 12), a = e < 7 ? e : 7, b = f < 7 ? f : 7;
          const on = eye ? a < 7 && b < 7 && (a === 0 || a === 6 || b === 0 || b === 6 || (a > 1 && a < 5 && b > 1 && b < 5)) : rnd(r, k + 200, 2) === 1;
          if (on) s.rect(x + (k + 2) * q, y0 + (r + 2) * q, q, q, 0x0b67c2);
        }
      }
    },
    update(s, t, o) {
      const { w, h } = s, cx = div(w, 2), cy = div(h * (o.mini ? 46 : 34), 100), r = div(h, o.mini ? 7 : 11);
      s.grad(0, h, 0x0f6cc8, 0x0a4f9b);
      for (let i = 0; i < 6; i++) {
        const a = (t + 5200 - i * 170) % 2600, p = div(a * 1024 * 2, 2600) + (sin(div(a * 1024, 1300)) * 90 >> 8), big = Math.max(1, div(r, 7));
        s.disc(cx + (sin(p) * r >> 8), cy - (sin(p + 256) * r >> 8), big, mix(0xffffff, 0x0f6cc8, i * 22));
      }
      if (o.mini) { s.rect(cx - div(w, 5), div(h * 78, 100), div(w * 2, 5), 3, 0x4a93dd); s.rect(cx - div(w, 5), div(h * 78, 100), div(w * 2 * step(t), 500), 3, 0xffffff); return; }
      caption(s, { title: o.title, sub: percent(o.sub, step(t)), mini: false }, div(h * 54, 100), 0xffffff, 0xd8eaff);
    },
    terminal(s, t, o) {
      const { w, h } = s, loop = 26000, a = t % loop, way = 150 + rnd(div(t, loop), 171, 700), cr = div(Math.min(w, h), 5), cx = w - cr - div(w, 24), cy = cr + div(h, 12), ang = div(t, 3) & 1023;
      s.rect(0, 0, w, h, 0x031403);
      for (let k = 1; k < 4; k++) s.ring(cx, cy, div(cr * k, 3), 0x0f5f28);
      s.rect(cx - cr, cy, cr * 2, 1, 0x0c4a1f); s.rect(cx, cy - cr, 1, cr * 2, 0x0c4a1f);
      for (let k = 0; k < 90; k += 2) for (let i = 0; i < cr; i += 1) s.blend(cx + (sin(ang - k) * i >> 8), cy - (sin(ang - k + 256) * i >> 8), 0x33ff66, div(90 - k, 3));
      const far = Math.max(6, cr - 4 - div(a * cr, 21000)), blip = 200 - ((div(t, 3) & 255) * 200 >> 8); // yang mendekat ke tengah
      s.disc(cx + (sin(way) * far >> 8), cy - (sin(way + 256) * far >> 8), Math.max(1, div(cr, 18)), mix(0x031403, mix(0x0f5f28, 0xd8ffe0, blip), Math.min(256, Math.min(a, loop - a) >> 2)));
      const room = o.mini ? w - 12 : w - cr * 2 - div(w, 9), src = o.mini ? '> _' : o.sub;
      let left = div(a, 45), y = div(h, 12) - (a > loop - 1400 ? div((a - loop + 1400) * h, 1400) : 0); // bergulir ke atas sebelum mulai mengetik lagi
      for (const row of src.split('\n')) {
        const all = lines(row, room, 1);
        for (let i = 0; i < all.length && left > 0; i++) {
          const l = all[i].slice(0, left);
          s.text(l, div(w, 24) + (i ? 12 : 0), y, 1, 0x33ff66); left -= all[i].length + 1;
          if (left <= 0 && (t >> 8) & 1) s.rect(div(w, 24) + (i ? 12 : 0) + width(l, 1) + 2, y, 5, 7, 0x33ff66);
          y += 12;
        }
        left -= 14; y += 3;
      }
      const n = o.mini ? 14 : 22, bw = Math.max(2, div(div(w * 52, 100), n)), y0 = h - (o.mini ? 6 : 14);
      for (let i = 0; i < n; i++) { const v = div((noise(i * 20 + div(t, 26), 60) + 20) * div(h, 5), 256); for (let j = 0; j < v; j += 3) s.rect(div(w, 24) + i * bw, y0 - j, bw - 1, 2, j * 4 > v * 3 ? 0x33ff66 : 0x146b2d); }
      for (let y3 = 0; y3 < h; y3 += 2) s.shade(0, y3, w, 1, 0x000000, 60);
    },
  };
  const z3 = (x, r) => div((r - Math.abs(x)) * 5 + x * 3, Math.max(1, r)); // lengkung alis

  // draw = satu gambar: name, ukuran dalam titik, waktu dalam milidetik, dan isinya {title, sub, day, now: [jam, menit, detik], mini, marks}.
  // mini = untuk kartu kecil: tanpa tulisan yang tidak akan terbaca. marks = emoji di title dan sub (Overlay.say): [{k, px: tiga ukuran, flat}].
  function draw(name, w, h, t, o) {
    const marks = o.marks || [], s = new Seni(w, h, marks);
    SCENES[name](s, t % 86400000, { title: plain(o.title || '', marks), sub: plain(o.sub || '', marks), day: plain(o.day || '', []), now: o.now || [0, 0, 0], mini: !!o.mini });
    return s;
  }
  // paint menggambarnya di kanvas, satu titik tiap piksel kanvas itu
  function paint(canvas, name, t, o) {
    const w = canvas.width, h = canvas.height, s = draw(name, w, h, t, o);
    const g = canvas.getContext('2d'), im = g.createImageData(w, h), out = new Uint32Array(im.data.buffer);
    for (let i = 0; i < out.length; i++) { const c = s.p[i]; out[i] = 0xff000000 | (c & 255) << 16 | (c & 0xff00) | c >> 16; }
    g.putImageData(im, 0, 0);
  }
  // STILL = saat yang digambar bila animasinya tidak diputar; sceneStill di pemandangan.go sama
  return { names: Object.keys(SCENES), STILL: 412000, draw, paint };
})();
if (typeof module === 'object') module.exports = Pemandangan; // tes

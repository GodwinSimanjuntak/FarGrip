// Kode QR untuk tautan pemasangan HP (shell.js), dibuat di PC ini: tautannya tidak pernah pergi ke layanan lain.
// Hanya yang dipakai di sini: isi berupa byte (UTF-8), tingkat koreksi M, versi 1 sampai 15 (412 byte). ISO/IEC 18004.
'use strict';
const bdQR = (() => {
  // per versi (indeks 1–15), tingkat M: byte koreksi per blok, jumlah blok, dan seluruh byte (data + koreksi)
  const EC = [0, 10, 16, 26, 18, 24, 16, 18, 22, 22, 26, 30, 22, 22, 24, 24];
  const BLOCKS = [0, 1, 1, 1, 2, 2, 4, 4, 4, 5, 5, 5, 8, 9, 9, 10];
  const TOTAL = [0, 26, 44, 70, 100, 134, 172, 196, 242, 292, 346, 404, 466, 532, 581, 655];
  // pusat pola penyelaras selain 6
  const ALIGN = [[], [], [18], [22], [26], [30], [34], [22, 38], [24, 42], [26, 46], [28, 50], [30, 54], [32, 58], [34, 62], [26, 46, 66], [26, 48, 70]];
  const room = (v) => TOTAL[v] - EC[v] * BLOCKS[v]; // byte data
  const head = (v) => (v < 10 ? 2 : 3); // penanda jenis (4 bit) dan panjang (8 / 16 bit), dibulatkan ke atas

  // GF(256) dengan polinom 0x11D
  const EXP = [], LOG = [];
  for (let i = 0, x = 1; i < 255; i++) { EXP[i] = x; LOG[x] = i; x <<= 1; if (x > 255) x ^= 0x11D; }
  const mul = (a, b) => (a && b ? EXP[(LOG[a] + LOG[b]) % 255] : 0);
  function correction(data, n) { // sisa pembagian Reed-Solomon
    let gen = [1];
    for (let i = 0; i < n; i++) { const g = [...gen, 0]; gen.forEach((c, j) => { g[j + 1] ^= mul(c, EXP[i]); }); gen = g; }
    const rem = [...data, ...new Array(n).fill(0)];
    for (let i = 0; i < data.length; i++) { const f = rem[i]; if (f) for (let j = 0; j <= n; j++) rem[i + j] ^= mul(gen[j], f); }
    return rem.slice(data.length);
  }

  function codewords(bytes, v) {
    const bits = [], put = (x, n) => { for (let i = n - 1; i >= 0; i--) bits.push((x >> i) & 1); };
    put(4, 4); // isi berupa byte
    put(bytes.length, v < 10 ? 8 : 16);
    for (const b of bytes) put(b, 8);
    put(0, Math.min(4, room(v) * 8 - bits.length));
    while (bits.length % 8) bits.push(0);
    const data = [];
    for (let i = 0; i < bits.length; i += 8) data.push(parseInt(bits.slice(i, i + 8).join(''), 2));
    for (let pad = 0xEC; data.length < room(v); pad ^= 0xEC ^ 0x11) data.push(pad);
    // blok yang lebih panjang satu byte ada di belakang; hasilnya berselang-seling antarblok
    const n = BLOCKS[v], short = Math.floor(room(v) / n), longer = room(v) % n, parts = [];
    for (let i = 0, at = 0; i < n; i++) { const len = short + (i >= n - longer ? 1 : 0); parts.push(data.slice(at, at + len)); at += len; }
    const ec = parts.map((p) => correction(p, EC[v])), out = [];
    for (let i = 0; i <= short; i++) for (const p of parts) if (i < p.length) out.push(p[i]);
    for (let i = 0; i < EC[v]; i++) for (const p of ec) out.push(p[i]);
    return out;
  }

  const MASKS = [(y, x) => (y + x) % 2, (y) => y % 2, (y, x) => x % 3, (y, x) => (y + x) % 3, (y, x) => (Math.floor(y / 2) + Math.floor(x / 3)) % 2,
    (y, x) => ((y * x) % 2) + ((y * x) % 3), (y, x) => (((y * x) % 2) + ((y * x) % 3)) % 2, (y, x) => (((y + x) % 2) + ((y * x) % 3)) % 2];
  const remainder = (x, bits, poly, size) => { for (let i = bits - 1; i >= 0; i--) if ((x >> (i + size)) & 1) x ^= poly << i; return x; };

  function draw(words, v, mask) {
    const n = 17 + 4 * v, m = Array.from({ length: n }, () => new Array(n).fill(null)); // null = tempat data
    const box = (cy, cx, r, on) => { for (let y = -r; y <= r; y++) for (let x = -r; x <= r; x++) if (m[cy + y] && m[cy + y][cx + x] !== undefined) m[cy + y][cx + x] = on(Math.max(Math.abs(x), Math.abs(y))); };
    for (const [y, x] of [[3, 3], [3, n - 4], [n - 4, 3]]) box(y, x, 4, (d) => d !== 2 && d !== 4);
    for (let i = 8; i < n - 8; i++) m[6][i] = m[i][6] = i % 2 === 0;
    const at = [6, ...ALIGN[v]], last = at[at.length - 1];
    if (v > 1) for (const y of at) for (const x of at) if (!((y === 6 && (x === 6 || x === last)) || (x === 6 && y === last))) box(y, x, 2, (d) => d !== 1);
    // tingkat M (00) dan topengnya, dua salinan
    const f = ((mask << 10) | remainder(mask << 10, 5, 0x537, 10)) ^ 0x5412, bit = (x, i) => ((x >> i) & 1) === 1;
    for (let i = 0; i < 15; i++) {
      const y = i < 6 ? i : i < 8 ? i + 1 : n - 15 + i, x = i < 8 ? n - 1 - i : i === 8 ? 7 : 14 - i;
      m[y][8] = m[8][x] = bit(f, i);
    }
    m[n - 8][8] = true;
    if (v > 6) {
      const w = (v << 12) | remainder(v << 12, 6, 0x1F25, 12);
      for (let i = 0; i < 18; i++) { const a = Math.floor(i / 3), b = n - 11 + (i % 3); m[a][b] = m[b][a] = bit(w, i); }
    }
    let k = 0;
    for (let right = n - 1, up = true; right > 0; right -= 2, up = !up) {
      if (right === 6) right--; // kolom pola waktu dilewati
      for (let i = 0; i < n; i++) for (const x of [right, right - 1]) {
        const y = up ? n - 1 - i : i;
        if (m[y][x] === null) { m[y][x] = bit(words[k >> 3] || 0, 7 - (k & 7)) !== (MASKS[mask](y, x) === 0); k++; }
      }
    }
    return m;
  }
  function penalty(m) {
    const n = m.length;
    let p = 0, dark = 0;
    for (const line of [...m, ...m.map((_, x) => m.map((r) => r[x]))]) {
      const s = line.map((c) => (c ? 1 : 0)).join('');
      for (const run of s.match(/0{5,}|1{5,}/g) || []) p += run.length - 2;
      for (let i = 0; i + 11 <= n; i++) { const w = s.slice(i, i + 11); if (w === '10111010000' || w === '00001011101') p += 40; }
    }
    for (let y = 0; y < n; y++) for (let x = 0; x < n; x++) {
      if (m[y][x]) dark++;
      if (y && x && m[y][x] === m[y - 1][x] && m[y][x] === m[y][x - 1] && m[y][x] === m[y - 1][x - 1]) p += 3;
    }
    return p + 10 * Math.floor(Math.abs((dark * 20) / (n * n) - 10));
  }

  // baris-baris kotak (true = gelap), atau null bila isinya terlalu panjang
  function matrix(text) {
    const bytes = [...new TextEncoder().encode(text)];
    let v = 1;
    while (v < EC.length && bytes.length + head(v) > room(v)) v++;
    if (v === EC.length) return null;
    const words = codewords(bytes, v);
    return MASKS.map((_, i) => draw(words, v, i)).map((m) => [penalty(m), m]).reduce((a, b) => (b[0] < a[0] ? b : a))[1];
  }
  // jalur SVG untuk viewBox "0 0 size size", dengan tepi kosong 4 kotak yang diwajibkan pembacanya
  function path(text) {
    const m = matrix(text);
    return m && { size: m.length + 8, d: m.map((r, y) => r.map((on, x) => (on ? 'M' + (x + 4) + ' ' + (y + 4) + 'h1v1h-1z' : '')).join('')).join('') };
  }
  return { matrix, path };
})();
if (typeof module !== 'undefined') module.exports = bdQR;

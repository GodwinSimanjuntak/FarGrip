// Uji web/qr.js lawan vektor dari pembuat kode QR lain (python "qrcode" 8, tingkat M, isi byte, topeng otomatis). Kode
// yang sama sudah dibaca balik dengan jsQR saat vektornya dibuat.
// Jalankan: node tests/qr.test.js
'use strict';
const assert = require('node:assert');
const { createHash } = require('node:crypto');
const QR = require('../web/qr.js');

const rows = (text) => QR.matrix(text).map((r) => r.map((on) => (on ? '#' : '.')).join(''));

// tautan contoh, kotak demi kotak
const LINK = 'https://hub.contoh.id/bangun#0123456789abcdef0123456789abcdef';
const WANT = `
#######..#..#.#...##.#.#..#######
#.....#..#########....#...#.....#
#.###.#.#.##........##.##.#.###.#
#.###.#.##.##..#.##.#...#.#.###.#
#.###.#.##.##...##.#..##..#.###.#
#.....#.##..#..###....#...#.....#
#######.#.#.#.#.#.#.#.#.#.#######
........#.###..##..####..........
#.#####..#####.#.#....#.#.#####..
#..#.#.#....###..#####.#..##.####
#..####..#...###..#.##..#.#.#.#..
..###......#.#..#.#..#.#.#..#####
#...#.##.#.##.#..####..###..##...
#...#....#......#..#..##..##.####
.....####...#..#.##.#.#.####..##.
..#.##..####.####.#.##...####.#..
.##..####.##.###.#....#.##.###..#
.#.###.#...####.#########.##.####
#...####..#.#.###.#..#..#..##.#..
#.#.##.##.##.#.##..#######.####.#
.#.#..###.###.##.#.##...##..##...
###..#.#.#.#..#.#.##.###..##.##.#
#...#.#..##.##.##.#..##...#.####.
#....#.#.#.##.#.....##.##.....##.
#..#..#.###....###....#.######.##
........#..#.##.#.##.#..#...#.###
#######..########.#....##.#.#.#..
#.....#.#.##.##.#....#.##...####.
#.###.#.##..#.##.#.##...######...
#.###.#.##.#..#.####..####..#####
#.###.#.##.##.##.#..#.######.....
#.....#..##.###...##.##.....#.#..
#######.#.....##.#....###.##.#.#.
`.trim().split('\n');
assert.deepStrictEqual(rows(LINK), WANT, 'kode QR tautan contoh berubah');

// isi terpanjang tiap versi (byte): [panjang, awal SHA-256 dari baris-barisnya]
const FULL = [
  [14, 'e850cc233e01248d'], [26, '7618b71103db2e0d'], [42, 'acc17fb40fe0c73d'], [62, 'c68a50933f7cca75'], [84, 'a5e4d28d1bb1dfe9'],
  [106, 'e408e7627e5687cc'], [122, 'dbb4733ea6738b57'], [152, 'f3eee967af18516d'], [180, '6e445121b4d9065c'], [213, '55174f6c6ffdf8a4'],
  [251, '617554abddc1d8c4'], [287, '0333ebeb67f37398'], [331, '6be8ec2be6901e5c'], [362, 'e77eaa2bf094ad4b'], [412, '3ac52f423268b0a3'],
];
const text = Buffer.from('https://hub.contoh.id/é#' + '0123456789abcdef'.repeat(30));
FULL.forEach(([n, want], i) => {
  const r = rows(text.subarray(0, n).toString());
  assert.strictEqual(r.length, 21 + 4 * i, n + ' byte harus muat di versi ' + (i + 1));
  assert.strictEqual(createHash('sha256').update(r.join('\n')).digest('hex').slice(0, 16), want, 'versi ' + (i + 1));
});
assert.strictEqual(QR.matrix('x'.repeat(413)), null, 'isi yang terlalu panjang harus ditolak, bukan dipotong');

// jalur SVG = kotak yang sama, digeser tepi kosong 4 kotak
const p = QR.path(LINK), on = [...p.d.matchAll(/M(\d+) (\d+)h1v1h-1z/g)].map((m) => m[2] - 4 + ',' + (m[1] - 4));
assert.strictEqual(p.size, WANT.length + 8);
assert.deepStrictEqual(on, WANT.flatMap((r, y) => [...r].flatMap((c, x) => (c === '#' ? [y + ',' + x] : []))));
console.log('ok   kode QR: vektor tautan, versi 1 sampai 15, dan jalur SVG');

// Potongan suara mikrofon untuk mickam.js: mono 24 kHz, 480 sampel (20 ms), int16 little endian, didahului tempat nomor urutnya (2 byte).
// Berjalan di utas audio (AudioWorklet), jadi tidak ikut tersendat saat halamannya sibuk, tertutup, atau diminimize.
/* global registerProcessor, AudioWorkletProcessor, sampleRate */
const RATE = 24000, PIECE = 480, LOBES = 10;

class MickamSuara extends AudioWorkletProcessor {
  constructor() {
    super();
    this.step = sampleRate / RATE; // sampel masuk per sampel keluar
    this.half = this.step === 1 ? 0 : Math.ceil(LOBES * Math.max(1, this.step));
    this.cut = 0.94 / Math.max(1, this.step); // frekuensi di atas 12 kHz dibuang dulu, supaya tidak menjadi desis
    this.buf = new Float32Array(1 << 14);
    this.mask = this.buf.length - 1;
    this.have = 0; // sampel yang sudah masuk
    this.pos = 0; // letak sampel keluar berikutnya
    this.n = 0;
    this.piece = new DataView(new ArrayBuffer(2 + 2 * PIECE));
  }
  at() { // nilai suara di pos: rata-rata berbobot (sinc dengan jendela Hann) dari sampel di sekitarnya
    if (!this.half) return this.buf[this.pos & this.mask];
    const mid = Math.floor(this.pos);
    let sum = 0, all = 0;
    for (let i = mid - this.half + 1; i <= mid + this.half; i++) {
      const x = this.pos - i, a = Math.PI * x * this.cut;
      const w = (Math.abs(a) < 1e-6 ? 1 : Math.sin(a) / a) * (0.5 + 0.5 * Math.cos(Math.PI * x / this.half));
      sum += w * (i < 0 ? 0 : this.buf[i & this.mask]); all += w;
    }
    return sum / all;
  }
  process(inputs) {
    const ch = inputs[0], len = ch.length ? ch[0].length : 0;
    for (let i = 0; i < len; i++) {
      let v = 0;
      for (const c of ch) v += c[i];
      this.buf[this.have++ & this.mask] = v / ch.length;
    }
    for (; this.pos + this.half < this.have; this.pos += this.step) {
      this.piece.setInt16(2 + 2 * this.n, Math.max(-32768, Math.min(32767, Math.round(this.at() * 32767))), true);
      if (++this.n < PIECE) continue;
      this.port.postMessage(this.piece.buffer, [this.piece.buffer]);
      this.piece = new DataView(new ArrayBuffer(2 + 2 * PIECE));
      this.n = 0;
    }
    return true;
  }
}
registerProcessor('mickam-suara', MickamSuara);

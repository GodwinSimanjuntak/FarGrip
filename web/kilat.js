'use strict';
// Gambar sesi di jalur dekat, dengan jeda sependek mungkin, dan pengukur jedanya.
//
// <video> menunggu dua giliran sebelum gambarnya terlihat: giliran menggambar halaman, lalu giliran Windows menyusun layarnya. Di layar
// 60 Hz itu bisa 33 ms, lebih lama dari semua yang lain di jaringan yang sama. Di sini gambarnya diambil langsung begitu selesai dibuka
// (MediaStreamTrackProcessor) dan digambar ke kanvas "desynchronized", yang diserahkan ke Windows saat itu juga tanpa giliran pertama.
// Hanya di jalur dekat (S.net.near) dan di Chromium; <video> tetap jalan di belakangnya, dan tampil lagi begitu kanvasnya tidak bisa atau
// ternyata digambar CPU: di PC tanpa kartu grafis ia lebih lambat dari <video> dan menahan halamannya.
//
// Jedanya diukur dari layar PC itu selesai digambar sampai gambarnya diserahkan ke layar ini. PC itu mengirim jamnya tiap detik, dan cap waktu
// tiap gambar menunjukkan kapan ia tampil di sana (Session.clock di host_windows.go). Monitornya sendiri tidak ikut terukur.
//
// Memakai $, S, HP, stage, video, sendCtrl, hostHas dari app.js.
const Kilat = (() => {
  const canvas = $('#kilat');
  const able = !HP && 'MediaStreamTrackProcessor' in window && 'VideoFrame' in window && localStorage.getItem('bd.kilat') !== '0';
  const SAMPLES = 30; // jawaban jam yang diingat: yang bolak-baliknya tercepat paling tepat
  const COST = 2; // ms: kartu grafis menerima satu gambar jauh di bawah ini
  let ctx = null, track = null, reader = null, turn = 0, broken = false, dirty = true, drawn = 0, idle = 0, spent = 0, heavy = 0;
  let clock = [], map = null, lags = [], here = null;

  // ---------- kanvas ----------
  function context() {
    if (ctx) return ctx;
    const c = canvas.getContext('2d', { alpha: false, desynchronized: true });
    if (!c || !c.getContextAttributes || !c.getContextAttributes().desynchronized) return null; // tanpa itu tidak lebih cepat dari <video>
    return (ctx = c);
  }
  // Kanvasnya sebesar yang terlihat, jadi tidak diperkecil sekali lagi waktu layarnya disusun; paling besar sebesar gambarnya.
  function size(f) {
    const r = stage.getBoundingClientRect(), d = window.devicePixelRatio || 1, w = f.displayWidth, h = f.displayHeight;
    let k = Math.min(r.width * d / w, r.height * d / h);
    if (!(k > 0) || k > 0.98) k = 1;
    const cw = Math.max(1, Math.round(w * k)), ch = Math.max(1, Math.round(h * k));
    if (canvas.width !== cw || canvas.height !== ch) { canvas.width = cw; canvas.height = ch; }
    ctx.imageSmoothingQuality = 'medium';
    dirty = false;
  }
  function draw(f) {
    if (dirty || size.w !== f.displayWidth || size.h !== f.displayHeight) { size(f); size.w = f.displayWidth; size.h = f.displayHeight; }
    ctx.drawImage(f, 0, 0, canvas.width, canvas.height);
  }
  async function pump(r, my) {
    try {
      for (;;) {
        const { value: f, done } = await r.read();
        if (done || my !== turn) { if (f) f.close(); return; }
        const t = performance.now();
        try { draw(f); note(stampOf(f), performance.now()); } finally { f.close(); }
        spent += performance.now() - t;
        drawn++;
        if (canvas.hidden) { canvas.hidden = false; stage.classList.add('kilat'); }
      }
    } catch (e) {
      if (my !== turn) return;
      console.warn('kilat:', e); // i18n-ok: catatan konsol
      broken = true;
      stop();
    }
  }
  function start() {
    if (reader || !track || !context()) { if (!ctx) broken = true; return; }
    let p;
    try { p = new MediaStreamTrackProcessor({ track, maxBufferSize: 1 }); } catch (e) { broken = true; console.warn('kilat:', e); return; } // i18n-ok: catatan konsol
    reader = p.readable.getReader();
    drawn = idle = spent = heavy = 0;
    pump(reader, ++turn);
  }
  function stop() {
    turn++;
    if (reader) reader.cancel().catch(() => {});
    reader = null;
    canvas.hidden = true;
    stage.classList.remove('kilat');
  }
  canvas.addEventListener('contextlost', () => { ctx = null; broken = true; stop(); });
  new ResizeObserver(() => { dirty = true; }).observe(stage);

  // ---------- jeda ----------
  // Cap waktu RTP gambar ini. Chromium menyebutnya di gambarnya; yang belum, di sumber yang baru saja menyerahkannya.
  function stampOf(f) {
    try {
      const m = f.metadata && f.metadata();
      if (m && typeof m.rtpTimestamp === 'number') return m.rtpTimestamp;
    } catch { /* */ }
    try { return S.videoRx.getSynchronizationSources()[0].rtpTimestamp; } catch { return undefined; }
  }
  const offset = () => clock.reduce((a, b) => (b.trip < a.trip ? b : a)).off;
  function note(rtp, at) {
    if (rtp === undefined || !map || !clock.length) return;
    const lag = at + offset() - (map.at + ((rtp - map.rtp) | 0) / 90);
    if (lag > -5 && lag < 5000) lags.push(Math.max(0, lag));
  }
  function watch() { // selagi <video> yang tampil
    if (!video.requestVideoFrameCallback) return;
    const my = (watch.my = (watch.my || 0) + 1);
    const each = (now, m) => {
      if (my !== watch.my) return;
      if (canvas.hidden) note(m.rtpTimestamp, m.presentationTime);
      video.requestVideoFrameCallback(each);
    };
    video.requestVideoFrameCallback(each);
  }

  return {
    // sambungan baru, atau gambarnya berganti sumber
    open(t) { stop(); track = t; clock = []; map = null; lags = []; here = null; watch(); this.path(); },
    close() { stop(); track = null; clock = []; map = null; here = null; watch.my = (watch.my || 0) + 1; },
    // jalurnya dinilai lagi
    path() {
      const want = able && !broken && track && S.net && S.net.near;
      if (want && !reader) start(); else if (!want && reader) stop();
    },
    // tiap detik; shown = gambar yang dibuka detik terakhir
    second(shown) {
      if (hostHas('jam')) sendCtrl({ t: 'jam', c: performance.now() });
      if (reader) {
        idle = shown > 5 && !drawn ? idle + 1 : 0;
        heavy = drawn > 4 && spent / drawn > COST ? heavy + 1 : 0;
        if (idle >= 3 || heavy >= 2) { broken = true; stop(); } // gambarnya datang tetapi tidak sampai ke kanvas, atau kanvasnya lambat
      }
      drawn = spent = 0;
      lags.sort((a, b) => a - b);
      here = lags.length >= 5 && map ? { avg: lags.reduce((a, b) => a + b, 0) / lags.length, worst: lags[Math.floor(lags.length * 0.95)], there: map.grab + map.enc } : null;
      lags = [];
      return here;
    },
    jam(m) {
      const now = performance.now();
      if (typeof m.c !== 'number' || typeof m.h !== 'number' || now < m.c) return;
      const trip = now - m.c;
      clock.push({ trip, off: m.h + trip / 2 - now });
      if (clock.length > SAMPLES) clock.shift();
      map = typeof m.rtp === 'number' ? { rtp: m.rtp, at: m.at, grab: +m.grab || 0, enc: +m.enc || 0 } : null;
    },
    get on() { return !canvas.hidden; },
    get lag() { return here; },
  };
})();

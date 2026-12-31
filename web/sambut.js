'use strict';
// Layar sambutan sebelum masuk akun (#hello, situs hub dan aplikasi Android): "Remote mesin Anda" diam, baris keduanya bergeser bersama
// gambarnya. Di HP ia layar tersendiri dengan tombolnya; di PC ia menemani form masuk di kirinya. Kapan ia tampil dan ke mana tombolnya
// diatur shell.js (welcome, showAuth).
//
// Geserannya melingkar: sesudah yang ketiga datang yang pertama lagi, ke arah yang sama. Bergeser sendiri pelan-pelan sampai layarnya
// disentuh, dan tidak pernah bila HP-nya meminta gerak dikurangi.
const Hello = (function () {
  const STAY = 4500, GLIDE = 1100, SNAP = 320; // ms: diam di satu geseran, bergeser sendiri, menyusul jari yang dilepas
  const FLICK = 0.35; // px per ms: lebih cepat dari ini = pindah walau belum separuh layar
  const box = $('#hello'), show = $('#helloShow'), stage = show.querySelector('.hello-pics');
  const pics = [...stage.children], lines = [...show.querySelectorAll('.hello-lines > *')], dots = [...show.querySelectorAll('.hello-dots > *')];
  const N = pics.length, calm = matchMedia('(prefers-reduced-motion: reduce)');
  let at = 0; // yang sedang terlihat; pecahan selagi bergeser
  let touched = false, timer = 0, frame = 0, turn = 0, drag = null; // turn: tunggu yang sudah digantikan tidak bergeser lagi

  function draw() {
    for (let i = 0; i < N; i++) {
      const d = i - at - N * Math.round((i - at) / N), away = Math.abs(d) >= 1; // jaraknya di lingkaran: 0 = di tengah layar, 1 = sudah di kanan luar
      // gambar yang datang dari kanan menutupi yang pergi, yang bergeser lebih pelan di bawahnya
      pics[i].style.transform = `translateX(${(d < 0 ? d * 30 : d * 100).toFixed(2)}%)`;
      pics[i].style.zIndex = d < 0 ? 0 : 1;
      lines[i].style.transform = `translateX(${(d * 100).toFixed(2)}%)`;
      pics[i].style.visibility = lines[i].style.visibility = away ? 'hidden' : '';
      dots[i].style.setProperty('--on', Math.max(0, 1 - Math.abs(d)).toFixed(3));
    }
  }
  function stop() { turn++; clearTimeout(timer); cancelAnimationFrame(frame); }
  // bergeser ke to; ease = lengkung geraknya, 0..1 ke 0..1
  function glide(to, ms, ease) {
    stop();
    const from = at, t0 = performance.now();
    const step = (t) => {
      const k = ms ? Math.min(1, Math.max(0, (t - t0) / ms)) : 1;
      at = from + (to - from) * ease(k);
      if (k === 1) at = ((Math.round(to) % N) + N) % N;
      draw();
      if (k < 1) frame = requestAnimationFrame(step); else wait();
    };
    if (from === to || !ms) step(t0 + ms); else frame = requestAnimationFrame(step);
  }
  const soft = (k) => (k < 0.5 ? 4 * k ** 3 : 1 - (2 - 2 * k) ** 3 / 2), out = (k) => 1 - (1 - k) ** 3;
  // gambarnya sampai dan siap dilukis, supaya tidak datang kosong; yang gagal dimuat tidak menahan apa-apa
  const ready = (p) => { p.loading = 'eager'; return p.decode().catch(() => { /* tanpa gambar */ }); };
  function wait() {
    const mine = ++turn;
    clearTimeout(timer);
    if (touched || calm.matches || box.hidden || document.hidden) return;
    timer = setTimeout(async () => {
      await ready(pics[(Math.round(at) + 1) % N]);
      if (mine === turn && !touched) glide(at + 1, GLIDE, soft);
    }, STAY);
  }

  // jari: layarnya mengikuti, lalu ke geseran terdekat, atau yang berikutnya bila diusap cepat
  function drop() {
    if (!drag) return;
    const v = performance.now() - drag.t < 100 ? drag.v : 0; // berhenti dulu sebelum dilepas: bukan usapan
    drag = null;
    const to = Math.abs(v) < FLICK ? Math.round(at) : v < 0 ? Math.ceil(at) : Math.floor(at);
    glide(to, calm.matches ? 0 : SNAP, out);
  }
  show.addEventListener('pointerdown', (e) => {
    if (drag || !e.isPrimary) return;
    stop();
    drag = { id: e.pointerId, x: e.clientX, from: at, on: false, px: e.clientX, t: performance.now(), v: 0, down: [e.clientX, e.clientY] };
  });
  // Usapan ke samping dipegang di sini sepenuhnya. Kalau dibiarkan, Chromium mengiranya geseran halaman yang dilarang touch-action, lalu
  // membuang ketukan yang datang sampai ±0,7 detik sesudahnya: Masuk harus diketuk dua kali. Ke atas dan ke bawah tetap milik browser.
  show.addEventListener('touchmove', (e) => {
    const f = e.touches[0];
    if (drag && drag.on && e.cancelable && Math.abs(f.clientX - drag.down[0]) > Math.abs(f.clientY - drag.down[1])) e.preventDefault();
  }, { passive: false });
  show.addEventListener('pointermove', (e) => {
    if (!drag || e.pointerId !== drag.id) return;
    if (!drag.on) {
      if (Math.abs(e.clientX - drag.x) < 6) return;
      drag.on = true; drag.x = e.clientX; // dari sini, supaya tidak melompat 6 px
      show.setPointerCapture(e.pointerId);
    }
    const now = performance.now(), dt = now - drag.t;
    if (dt > 0) { drag.v = 0.6 * (e.clientX - drag.px) / dt + 0.4 * drag.v; drag.px = e.clientX; drag.t = now; }
    at = drag.from - (e.clientX - drag.x) / stage.clientWidth;
    draw();
  });
  show.addEventListener('mousedown', (e) => e.preventDefault()); // di PC kolom yang sedang diketik di sebelahnya tetap terpilih
  for (const n of ['pointerup', 'pointercancel']) show.addEventListener(n, (e) => { if (drag && e.pointerId === drag.id) drop(); });

  const hold = () => { if (!box.hidden) touched = true; };
  for (const n of ['pointerdown', 'keydown']) document.addEventListener(n, hold); // di mana pun di layarnya
  document.addEventListener('visibilitychange', wait);
  calm.addEventListener('change', wait);
  draw();

  return {
    get on() { return HP && !box.hidden; }, // layar tersendiri, bukan yang di samping form
    open() { box.hidden = touched = false; $('#shell').classList.add('guest'); pics.forEach(ready); wait(); },
    close() { if (box.hidden) return; box.hidden = true; drag = null; glide(Math.round(at), 0, out); },
  };
})();

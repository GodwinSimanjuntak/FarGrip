'use strict';
// Layar sentuh (HP dan tablet) di jendela sesi: jari menjadi mouse, gambarnya bisa diperbesar, dan keyboard HP.
//
//   Sentuh langsung (bawaan)   ketuk = klik di titik itu, geser = drag
//   Trackpad (bd.trackpad)     geser = kursornya yang bergerak, ketuk = klik di kursornya, ketuk dua jari = klik kanan
//   Di keduanya                tahan lalu lepas = klik kanan, tahan lalu geser = drag, dua jari = scroll, cubit = perbesar
//
// Gambar yang diperbesar digeser dengan satu jari; di mode trackpad ia mengikuti kursornya.
// Memakai S, Z, stage, video, videoXY, sendIn, sendMove, MODS, modTap, dan charCode dari app.js.
(function () {
  const HOLD = 550, AGAIN = 350; // ms: tahan; jarak dua ketukan yang masih klik ganda
  const SLOP = 8, SLOP_PAD = 4, NEAR = 28, OUT = 14; // px: mulai bergeser; ketukan kedua masih di tempat yang sama; di luar gambar
  // px: tepi gambar yang diperbesar bisa ditarik sejauh ini ke dalam layar. Tanpa itu sudut kanan atas PC itu, tempat tombol X jendelanya,
  // tidak pernah keluar dari bawah tombol pojok.
  const CLEAR = 64;
  const ses = $('#session'), cur = $('#padCur'), kbd = $('#kbd');
  const clamp = (v, a, b) => Math.min(b, Math.max(a, v));
  const PAD = { on: localStorage.getItem('bd.trackpad') === '1' };
  const C = { x: 0.5, y: 0.5 }; // klik terakhir, atau kursor mode trackpad: 0..1 di gambar PC itu

  // ---------- gambar yang diperbesar ----------
  function fit() { // gambarnya tanpa diperbesar: w x h px di layar W x H; k = px per piksel PC itu
    const r = stage.getBoundingClientRect(), vw = video.videoWidth, vh = video.videoHeight;
    if (!vw || !r.width || !r.height) return null;
    const k = Math.min(r.width / vw, r.height / vh);
    return { left: r.left, top: r.top, W: r.width, H: r.height, w: vw * k, h: vh * k, k };
  }
  const most = (f) => Math.max(4, 2 / f.k); // paling besar: satu piksel PC itu menjadi 2 px di sini
  function draw() {
    const f = fit();
    if (!f) return;
    Z.s = clamp(Z.s, 1, most(f));
    const typing = document.activeElement === kbd, more = Z.s > 1 && !typing ? CLEAR : 0; // selagi mengetik layarnya sudah sempit
    if (!typing) knobHome(f);
    const mx = Math.max(0, (f.w * Z.s - f.W) / 2) + more, my = Math.max(0, (f.h * Z.s - f.H) / 2) + more; // tepi gambar tidak masuk ke tengah layar
    Z.x = clamp(Z.x, -mx, mx); Z.y = clamp(Z.y, -my, my);
    video.style.transform = Z.s === 1 ? '' : `translate(${Z.x.toFixed(1)}px, ${Z.y.toFixed(1)}px) scale(${Z.s.toFixed(4)})`;
    padDraw(f);
  }
  function follow() { // titik C tetap terlihat, tidak menempel di tepi layar
    const f = fit();
    if (!f) return;
    const edge = document.activeElement === kbd ? 48 : CLEAR, mx = f.W / 2 - Math.min(edge, f.W / 5), my = f.H / 2 - Math.min(edge, f.H / 5);
    const cx = (C.x - 0.5) * f.w * Z.s, cy = (C.y - 0.5) * f.h * Z.s;
    Z.x = clamp(Z.x, -mx - cx, mx - cx); Z.y = clamp(Z.y, -my - cy, my - cy);
    draw();
  }
  let knobHome = () => {}; // tempat tombol pojok selama belum pernah digeser orangnya
  function whole() { Z.s = 1; Z.x = Z.y = 0; before = null; draw(); }

  // Keyboard HP mengambil separuh layar. Ukuran gambarnya tetap, tidak ikut mengecil, dan yang terlihat tempat klik terakhir.
  let before = null, was = null; // before = perbesaran sebelum keyboard-nya terbuka
  function resized() {
    const f = fit();
    if (!f) return;
    const typing = document.activeElement === kbd;
    if (was && was.W !== f.W) { Z.s = 1; Z.x = Z.y = 0; before = null; } // HP diputar: gambarnya utuh lagi
    else if (typing && was) {
      if (!before) before = { ...Z };
      Z.s = Math.max(1, Z.s * was.k / f.k);
    } else if (before) { Object.assign(Z, before); before = null; }
    was = { W: f.W, k: f.k };
    if (typing) follow(); else draw();
  }
  new ResizeObserver(resized).observe(stage);
  video.addEventListener('resize', () => { was = null; resized(); });

  // ---------- mode trackpad ----------
  let shape = '';
  // bentuk kursor PC itu (pesan "cursor"); yang bernama digambar panah atau tiang teks
  window.padShape = () => {
    const css = S.secure ? 'default' : cursorCSS(S.cursor), pic = css.startsWith('url(');
    const now = pic ? S.cursor.img : css === 'text' ? 'text' : css;
    if (now === shape) return;
    shape = now;
    cur.textContent = '';
    if (pic) {
      const im = document.createElement('img');
      im.src = S.cursor.img; im.alt = ''; cur.append(im);
      cur.style.margin = `${-S.cursor.hy}px 0 0 ${-S.cursor.hx}px`;
    } else {
      if (css === 'text') cur.innerHTML = '<svg><use href="#s-tiang"/></svg>'; else cur.innerHTML = '<svg><use href="#s-panah"/></svg>';
      cur.style.margin = css === 'text' ? '-12px 0 0 -12px' : '-2px 0 0 -3px';
    }
    draw();
  };
  function padDraw(f) {
    cur.hidden = !PAD.on || S.viewOnly || shape === 'none';
    cur.style.transform = `translate(${(f.W / 2 + Z.x + (C.x - 0.5) * f.w * Z.s).toFixed(1)}px, ${(f.H / 2 + Z.y + (C.y - 0.5) * f.h * Z.s).toFixed(1)}px)`;
  }
  function padMove(dx, dy, dt) {
    const f = fit();
    if (!f) return;
    const g = clamp(0.9 + Math.hypot(dx, dy) / Math.max(dt, 4) * 1.1, 0.9, 3); // pelan = teliti, cepat = jauh
    C.x = clamp(C.x + dx * g / (f.w * Z.s), 0, 1); C.y = clamp(C.y + dy * g / (f.h * Z.s), 0, 1);
    sendMove('m', +C.x.toFixed(5), +C.y.toFixed(5));
    follow();
  }
  function setPad(on) {
    PAD.on = on;
    if (on !== (localStorage.getItem('bd.trackpad') === '1')) localStorage.setItem('bd.trackpad', on ? '1' : '0');
    $('#bPad').classList.toggle('on', on); $('#bTouch').classList.toggle('on', !on);
    $('#bPad').setAttribute('aria-pressed', String(on)); $('#bTouch').setAttribute('aria-pressed', String(!on));
    padShape(); draw();
  }
  $('#bPad').onclick = $('#bTouch').onclick = (e) => {
    setPad(e.currentTarget.id === 'bPad');
    toast(PAD.on ? tr('Geser jari untuk menggerakkan kursornya. Ketuk = klik, ketuk dua jari = klik kanan, tahan lalu geser = drag.')
      : tr('Ketuk layar PC itu langsung di tempat yang mau diklik.'), null, null, 7000);
  };

  setPad(PAD.on);

  // ---------- jari ----------
  // act: '' belum jelas, 'drag', 'pan' (menggeser gambar), 'pad' (menggerakkan kursor), 'two' (dua jari), 'off' (sisa sentuhan ini diabaikan)
  const T = { pts: new Map(), id: null, x: 0, y: 0, lx: 0, ly: 0, t: 0, lt: 0, act: '', p: null, sent: false, held: false, timer: 0, two: null, from: null, frame: 0 };
  let last = { at: -1e9, x: 0, y: 0, p: null }; // ketukan terakhir
  function reset() { clearTimeout(T.timer); T.id = null; T.act = ''; T.p = null; T.sent = false; T.held = false; T.two = null; }
  const mid = () => { let x = 0, y = 0; for (const p of T.pts.values()) { x += p.x; y += p.y; } return { x: x / T.pts.size, y: y / T.pts.size }; };
  const gap = () => { const [a, b] = [...T.pts.values()]; return Math.hypot(a.x - b.x, a.y - b.y); };
  // titik di gambar PC itu yang disentuh; null = di luar gambarnya (pinggiran hitam), jadi tidak ada yang diklik di sana
  function spot(x, y) {
    const f = fit(), p = videoXY({ clientX: x, clientY: y });
    if (!f || !p) return null;
    if (Math.max(-p[0], p[0] - 1) * f.w * Z.s > OUT || Math.max(-p[1], p[1] - 1) * f.h * Z.s > OUT) return null;
    return p.map((v) => +clamp(v, 0, 1).toFixed(5));
  }
  function at(p) { [C.x, C.y] = p; T.sent = true; sendIn('m', p[0], p[1]); }
  function click(btn, p) {
    if (!p) return;
    if (!T.sent) at(p);
    sendIn('b', btn, 1); sendIn('b', btn, 0);
    kbdFresh();
  }

  stage.addEventListener('pointerdown', (e) => {
    if (e.pointerType === 'mouse' || !S.connected) return;
    e.preventDefault();
    try { stage.setPointerCapture(e.pointerId); } catch { /* */ }
    T.pts.set(e.pointerId, { x: e.clientX, y: e.clientY });
    if (T.pts.size > 1) { second(); return; }
    reset();
    T.id = e.pointerId; T.x = T.lx = e.clientX; T.y = T.ly = e.clientY; T.t = T.lt = e.timeStamp; T.from = [C.x, C.y];
    // PC yang ditinggal: sentuhan ini hanya membangunkannya, bukan klik di layar yang belum tentu terlihat
    if (!$('#awayNote').hidden) { T.act = 'off'; sendIn('r', 0, 0); return; }
    if (!$('#ccMenu').hidden) { T.act = 'off'; ccClose(); return; } // menutup panelnya, bukan mengeklik PC itu
    if (!PAD.on) {
      // Klik ganda: Windows hanya mengenalinya bila kedua kliknya nyaris di titik yang sama, lebih tepat daripada jari
      const again = e.timeStamp - last.at < AGAIN && Math.hypot(T.x - last.x, T.y - last.y) < NEAR;
      T.p = again ? last.p : spot(T.x, T.y);
      if (T.p && Z.s === 1) at(T.p);
    }
    T.timer = setTimeout(() => { T.held = true; if (navigator.vibrate) navigator.vibrate(25); }, HOLD);
  });
  function second() { // jari berikutnya: scroll atau cubit
    clearTimeout(T.timer);
    if (T.act === 'off') return;
    if (T.act === 'drag') sendIn('b', 0, 0);
    T.act = 'two';
    T.two = { gap: gap(), m: mid(), kind: '' };
  }
  stage.addEventListener('pointermove', (e) => {
    const q = T.pts.get(e.pointerId);
    if (e.pointerType === 'mouse' || !S.connected || !q) return;
    q.x = e.clientX; q.y = e.clientY;
    if (T.act === 'off') return;
    // kedua jari melapor sendiri-sendiri: dihitung sekali per gambar, sesudah keduanya pindah
    if (T.act === 'two') { if (!T.frame) T.frame = requestAnimationFrame(() => { T.frame = 0; both(); }); return; }
    if (e.pointerId !== T.id) return;
    if (!T.act) {
      if (Math.hypot(e.clientX - T.x, e.clientY - T.y) <= (PAD.on ? SLOP_PAD : SLOP)) return;
      clearTimeout(T.timer);
      T.act = T.held || !(PAD.on || Z.s > 1) ? 'drag' : PAD.on ? 'pad' : 'pan';
      T.lx = e.clientX; T.ly = e.clientY; T.lt = e.timeStamp;
      if (T.act !== 'drag') return;
      const p = PAD.on ? [C.x, C.y] : T.p;
      if (!p) { T.act = 'off'; return; }
      if (!T.sent) at(p);
      sendIn('b', 0, 1);
    }
    const dx = e.clientX - T.lx, dy = e.clientY - T.ly, dt = e.timeStamp - T.lt;
    T.lx = e.clientX; T.ly = e.clientY; T.lt = e.timeStamp;
    if (T.act === 'pan') { Z.x += dx; Z.y += dy; draw(); } else if (PAD.on) padMove(dx, dy, dt);
    else { const p = videoPos(e); if (p) { [C.x, C.y] = p; sendMove('m', +p[0].toFixed(5), +p[1].toFixed(5)); } }
  });
  function both() {
    const t = T.two;
    if (!t || T.pts.size < 2 || !S.connected) return;
    const g = gap(), m = mid(), go = Math.hypot(m.x - t.m.x, m.y - t.m.y), wide = Math.abs(g - t.gap);
    if (!t.kind) {
      if (wide > 20 && wide > go) { t.kind = 'zoom'; t.gap = g; t.m = m; return; }
      if (go <= 8) return;
      t.kind = 'scroll';
      if (!PAD.on && Z.s > 1) { const p = spot(m.x, m.y); if (p) at(p); } // roda mouse berlaku di tempat kursornya
    }
    if (t.kind === 'zoom') {
      const f = fit();
      if (!f) return;
      const cx = f.left + f.W / 2, cy = f.top + f.H / 2, s = clamp(Z.s * g / t.gap, 1, most(f)), k = s / Z.s;
      Z.x = m.x - cx - (t.m.x - cx - Z.x) * k; Z.y = m.y - cy - (t.m.y - cy - Z.y) * k; Z.s = s; // yang di bawah jari tetap di bawah jari
      t.gap = g; t.m = m;
      draw();
      return;
    }
    const dx = Math.round((m.x - t.m.x) * 3), dy = Math.round((m.y - t.m.y) * 3);
    if (Math.abs(dx) + Math.abs(dy) >= 6) { sendIn('w', -dx, dy); t.m = m; }
  }
  function up(e) {
    if (e.pointerType === 'mouse' || !T.pts.has(e.pointerId)) return;
    if (T.frame && T.act === 'two') { cancelAnimationFrame(T.frame); T.frame = 0; both(); }
    T.pts.delete(e.pointerId);
    if (T.pts.size) { if (T.two && T.pts.size > 1) { T.two.gap = gap(); T.two.m = mid(); } return; }
    const ok = S.connected && e.type === 'pointerup', quick = e.timeStamp - T.t < 300;
    if (T.act === 'drag') { if (S.connected) sendIn('b', 0, 0); }
    else if (T.act === 'two') {
      if (ok && PAD.on && !T.two.kind && quick) click(2, [C.x, C.y]);
      if (T.two.kind === 'zoom') { if (Z.s < 1.06) whole(); else zoomHint(); }
    } else if (ok) {
      // ketukan di trackpad yang sedikit tergelincir tetap ketukan, di tempat kursornya semula
      if (T.act === 'pad' && quick && Math.hypot(e.clientX - T.x, e.clientY - T.y) < 12) { T.act = ''; [C.x, C.y] = T.from; T.sent = false; }
      if (!T.act) {
        const p = PAD.on ? [C.x, C.y] : T.p;
        click(T.held ? 2 : 0, p);
        last = { at: T.held || !p ? -1e9 : e.timeStamp, x: T.x, y: T.y, p };
        draw();
      }
    }
    reset();
  }
  stage.addEventListener('pointerup', up);
  stage.addEventListener('pointercancel', up);
  function zoomHint() { // sekali saja, sesudah perbesaran yang pertama
    if (PAD.on || localStorage.getItem('bd.hintZoom')) return;
    localStorage.setItem('bd.hintZoom', '1');
    toast(tr('Geser satu jari untuk menggeser gambarnya. Untuk drag di PC itu, tahan dulu lalu geser.'), null, null, 7000);
  }

  // ---------- keyboard HP ----------
  // Keyboard HP menulis ke kolom tersembunyi ini, dan yang dikirim bedanya dari isi sebelumnya: kata yang sedang disusun, koreksi
  // otomatis, dan ketikan geser mengganti huruf yang sudah terkirim. Baris kosong di depannya ada untuk dihapus tombol hapus.
  const FILL = '\n'.repeat(40);
  let wrote = FILL;
  window.kbdFresh = () => {
    wrote = FILL;
    if (kbd.value === FILL) return;
    kbd.value = FILL;
    kbd.setSelectionRange(FILL.length, FILL.length);
  };
  kbd.addEventListener('input', (e) => {
    const now = kbd.value, old = wrote;
    let i = 0;
    while (i < now.length && now[i] === old[i]) i++;
    if (i && /[\uD800-\uDBFF]/.test(now[i - 1] || '')) i--; // jangan memotong satu emoji di tengah
    const del = [...old.slice(i)].length, add = now.slice(i), key = MODS.size && !del && add.length === 1 ? charCode(add) : '';
    wrote = now;
    if (key) { modTap(key); kbdFresh(); return; }
    for (let n = 0; n < del; n++) modTap('Backspace');
    add.split('\n').forEach((t, n) => { if (n) modTap('Enter'); if (t) sendIn('t', t); });
    if (add.includes('\n') || i < 8 || (now.length > 400 && !e.isComposing)) kbdFresh();
  });
  // Keyboard HP yang ditutup dengan tombol Kembali tidak memberi tahu kolomnya: halamannya yang menjadi tinggi lagi
  let tall = 0, low = false;
  kbd.addEventListener('focus', () => { tall = innerHeight; low = false; });
  window.addEventListener('resize', () => {
    if (document.activeElement !== kbd) return;
    if (innerHeight < tall - 100) low = true; else if (low) kbd.blur();
  });
  $('#kPaste').addEventListener('pointerdown', (e) => e.preventDefault()); // fokusnya tetap di kolom itu
  $('#bKeys').onclick = () => { ccClose(); kbd.focus(); };
  $('#kPaste').onclick = async () => {
    if (S.viewOnly) { toast(tr('Tidak bisa saat mode lihat saja')); return; }
    let t = '';
    try { t = await navigator.clipboard.readText(); } catch { toast(tr('Browser ini tidak mengizinkan isi clipboard dibaca')); return; }
    if (!t) { toast(tr('Belum ada teks di clipboard perangkat ini')); return; }
    if (clipGive(t)) { modClear(); MODS.add('ControlLeft'); modTap('KeyV'); }
    kbdFresh();
  };

  // ---------- tombol pojok dan panelnya ----------
  // HP tidak punya bar: isinya pindah ke panel yang dibuka #ccBtn (gayanya di style.css)
  if (HP) {
    $('#cpHead').append($('.sb-host'));
    $('#cpTiles').prepend($('#bQuit'));
    if (!DROID) $('#cpTiles').append($('#bFull')); // di aplikasi, sesinya selalu selayar penuh
    $('#cpTiles').append($('#bSound'), $('#bView'));
    $('#bKeys').after($('#bFile'));
    // Tombolnya bisa digeser di sepanjang tepi kanan. Sebelum pernah digeser: di sudut, dan bila gambarnya sendiri sampai ke sudut itu (tablet,
    // HP 16:9) di sepertiga atas, supaya tidak menutupi tombol X jendela PC itu.
    const knob = $('#ccBtn');
    let grab = null;
    const put = (v) => knob.style.setProperty('--turun', v), own = () => localStorage.getItem('bd.turun');
    knobHome = (f) => { if ((!grab || grab.to === null) && own() === null) put(Math.max(f.W - f.w, f.H - f.h) / 2 < 50 ? 0.3 : 0); };
    put(+own() || 0);
    knob.addEventListener('pointerdown', (e) => {
      grab = $('#ccMenu').hidden ? { y: e.clientY, top: knob.getBoundingClientRect().top, to: null } : null;
      try { knob.setPointerCapture(e.pointerId); } catch { /* */ }
    });
    knob.addEventListener('pointermove', (e) => {
      if (!grab || (grab.to === null && Math.abs(e.clientY - grab.y) < 10)) return;
      grab.to = clamp((grab.top + e.clientY - grab.y - 8) / (innerHeight - 64), 0, 1);
      put(grab.to);
    });
    // Tanpa ini Chromium menganggap usapan yang cepat masih meluncur sampai 2 detik, dan ketukan berikutnya hanya menghentikannya
    knob.addEventListener('touchmove', (e) => { if (e.cancelable) e.preventDefault(); }, { passive: false });
    knob.addEventListener('pointerup', () => { if (grab && grab.to !== null) localStorage.setItem('bd.turun', grab.to.toFixed(3)); });
    knob.addEventListener('pointercancel', () => { grab = null; });
    knob.addEventListener('click', (e) => { if (grab && grab.to !== null) e.stopImmediatePropagation(); }, true); // digeser, bukan ditekan
  }

  // tiap sesi mulai dengan gambar utuh
  new MutationObserver(() => {
    T.pts.clear(); reset(); was = null;
    if (ses.hidden) { Z.s = 1; Z.x = Z.y = 0; before = null; video.style.transform = ''; C.x = C.y = 0.5; } else { padShape(); resized(); }
  }).observe(ses, { attributes: true, attributeFilter: ['hidden'] });
})();

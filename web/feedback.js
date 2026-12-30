'use strict';
// Lapor bug / saran (dasbor dan jendela sesi) dan data diagnostik dari halaman: galat tampilan, sambungan gagal,
// ringkasan sesi. Laporan dikirim aplikasi ke hub FarGrip (diag_windows.go); data diagnostik hanya masuk antrean bila
// pengguna mengizinkannya (Pengaturan › Kirim data diagnostik), dan aplikasi yang menyaringnya lagi.
// Memakai fungsi app.js: APP, BDT, localFetch, localPost, copyText.
(function () {
  const $ = (s, r = document) => r.querySelector(s);
  const MAX_IMG = 3;
  const F = { open: false, from: 'dasbor', session: null, kind: 'bug', logTouched: false, imgs: [], preview: null, back: null, sending: false };
  const api = {
    open, close,
    isOpen: () => F.open && !$('#fbModal').hidden, // dasbor bisa menutup semua dialog sekaligus (Esc)
    diag,
    where: () => (SESSION ? (S.term ? 'terminal' : 'sesi') : 'dasbor'), // asal laporan / galat (S dari app.js)
  };
  window.bdFeedback = api;
  if (!(APP && BDT) && !DROID) return; // browser biasa: tidak ada aplikasi untuk mengirim laporan

  // ---------- data diagnostik dari halaman ----------
  function diag(ev) {
    if (!BDT) return; // browser biasa: tidak ada antrean, dan aplikasi menolak permintaan tanpa token
    localPost('/api/local/diag', { events: [ev] }).catch(() => {});
  }
  const fileOf = (u) => String(u || '').replace(/[?#].*$/, '').replace(/^.*[/\\]/, '');
  const seenErr = new Set();
  function jsErr(msg, src, line, col, stack) {
    const key = msg + '@' + fileOf(src) + ':' + line;
    if (seenErr.has(key) || seenErr.size >= 10) return; // sekali per galat, paling banyak 10 per halaman
    seenErr.add(key);
    diag({
      t: 'jserr', where: api.where(), msg: String(msg).slice(0, 300), src: fileOf(src), line: +line || 0, col: +col || 0,
      // alamat skrip diringkas jadi nama berkas (tanpa port / token di alamat)
      stack: String(stack || '').replace(/(?:https?|file):\/\/[^\s)]*?\/([^\s/)?#]+)(?:[?#][^\s):]*)?(?=[:)\s]|$)/g, '$1').slice(0, 2000),
    });
  }
  window.addEventListener('error', (e) => {
    if (e.message) jsErr(e.message, e.filename, e.lineno, e.colno, e.error && e.error.stack);
  });
  window.addEventListener('unhandledrejection', (e) => {
    const r = e.reason;
    const at = r && r.stack ? /([^\s/()]+\.js):(\d+):(\d+)/.exec(r.stack) : null;
    jsErr('Promise ditolak: ' + (r && r.message ? r.message : String(r)), at ? at[1] : '', at ? at[2] : 0, at ? at[3] : 0, r && r.stack);
  });

  // ---------- dialog ----------
  const box = () => $('#fbModal');
  function setKind(kind) {
    F.kind = kind;
    for (const b of box().querySelectorAll('[data-fbkind]')) b.setAttribute('aria-pressed', String(b.dataset.fbkind === kind));
    $('#fbText').placeholder = kind === 'bug'
      ? tr('Apa yang terjadi? Tulis juga langkah sebelum masalahnya muncul, dan di PC mana.')
      : tr('Apa yang ingin ditambah atau diubah di FarGrip?');
    if (!F.logTouched) $('#fbLog').checked = kind === 'bug'; // log berguna untuk bug, jarang untuk saran
    renderPreview();
  }
  function open(opts = {}) {
    F.from = opts.from || api.where();
    F.session = opts.session || null;
    F.back = document.activeElement;
    F.open = true;
    box().hidden = false;
    $('#fbForm').hidden = false;
    $('#fbDone').hidden = true;
    $('#fbErr').textContent = '';
    $('#fbPrev').hidden = true;
    $('#fbPrevBtn').setAttribute('aria-expanded', 'false');
    setKind(opts.kind || F.kind);
    renderImgs();
    setTimeout(() => $('#fbText').focus(), 30);
    loadPreview();
  }
  function close() {
    if (!F.open) return;
    F.open = false; // isian yang belum terkirim tetap ada saat dialog dibuka lagi
    box().hidden = true;
    if (F.back && F.back.isConnected && F.back.focus) F.back.focus();
  }
  async function loadPreview() {
    let p = null;
    try {
      const q = '?from=' + encodeURIComponent(F.from) + (F.session ? '&s=' + encodeURIComponent(JSON.stringify(F.session)) : '');
      const r = await localFetch('/api/local/feedback' + q, { cache: 'no-store' });
      p = r.ok ? await r.json() : null;
    } catch { p = null; }
    F.preview = p;
    const err = !p ? tr('Layanan lokal FarGrip tidak menjawab, jadi laporan belum bisa dikirim.') : trHost(p.hubError) || '';
    $('#fbGo').disabled = !!err;
    if (err) $('#fbErr').textContent = err;
    $('#fbHub').textContent = p && p.hub ? tr('Dikirim ke {hub}.', { hub: p.hub.replace(/^https?:\/\//, '') }) : '';
    renderPreview();
  }
  function renderPreview() {
    const box2 = $('#fbPrev'), p = F.preview;
    box2.textContent = '';
    if (!p) return;
    const dl = document.createElement('dl');
    dl.className = 'fb-kv';
    for (const k of Object.keys(p.sys || {}).sort()) {
      const dt = document.createElement('dt'), dd = document.createElement('dd');
      dt.textContent = k;
      dd.textContent = p.sys[k];
      dl.append(dt, dd);
    }
    box2.append(dl);
    if ($('#fbLog').checked) {
      const pre = document.createElement('pre');
      pre.className = 'fb-log';
      pre.textContent = p.log || tr('(log masih kosong)');
      box2.append(pre);
    } else {
      const n = document.createElement('p');
      n.textContent = tr('Log tidak disertakan.');
      box2.append(n);
    }
    if (F.imgs.length) {
      const n = document.createElement('p');
      n.textContent = tr('{n} gambar ikut terkirim.', { n: F.imgs.length });
      box2.append(n);
    }
  }
  function renderImgs() {
    const wrap = $('#fbImgs');
    wrap.textContent = '';
    F.imgs.forEach((img, i) => {
      const it = document.createElement('div');
      it.className = 'fb-img';
      const im = document.createElement('img');
      im.src = img.url;
      im.alt = tr('Gambar {n}', { n: i + 1 });
      im.draggable = false;
      const x = document.createElement('button');
      x.type = 'button';
      x.className = 'x';
      x.title = x.ariaLabel = tr('Hapus gambar {n}', { n: i + 1 });
      x.innerHTML = '<svg><use href="#i-x"/></svg>';
      x.onclick = () => { F.imgs.splice(i, 1); renderImgs(); };
      it.append(im, x);
      wrap.append(it);
    });
    if (F.imgs.length < MAX_IMG) {
      const add = document.createElement('button');
      add.type = 'button';
      add.className = 'fb-add';
      add.textContent = tr('+ Pilih gambar');
      add.onclick = () => $('#fbFile').click();
      wrap.append(add);
    }
    if (F.preview && !$('#fbPrev').hidden) renderPreview();
  }
  // gambar → JPEG (sisi terpanjang maks 1920 px, < 1,4 MB; hub menerima maks 1,5 MB)
  async function toJPEG(file) {
    const url = URL.createObjectURL(file);
    try {
      const img = await new Promise((ok, bad) => { const i = new Image(); i.onload = () => ok(i); i.onerror = bad; i.src = url; });
      for (const [side, q] of [[1920, 0.85], [1600, 0.8], [1280, 0.72], [1024, 0.62]]) {
        const k = Math.min(1, side / Math.max(img.naturalWidth, img.naturalHeight));
        const c = document.createElement('canvas');
        c.width = Math.max(1, Math.round(img.naturalWidth * k));
        c.height = Math.max(1, Math.round(img.naturalHeight * k));
        const g = c.getContext('2d');
        g.fillStyle = '#fff'; // PNG tembus pandang: latar putih, bukan hitam
        g.fillRect(0, 0, c.width, c.height);
        g.drawImage(img, 0, 0, c.width, c.height);
        const d = c.toDataURL('image/jpeg', q);
        const b64 = d.slice(d.indexOf(',') + 1);
        if (b64.length * 0.75 <= 1400 * 1024) return { b64, url: d };
      }
      throw new Error('terlalu besar'); // i18n-ok: tidak pernah tampil, addFiles memakai kalimatnya sendiri
    } finally {
      URL.revokeObjectURL(url);
    }
  }
  async function addFiles(files) {
    $('#fbErr').textContent = '';
    for (const f of files) {
      if (!/^image\//.test(f.type)) continue;
      if (F.imgs.length >= MAX_IMG) { $('#fbErr').textContent = tr('Maksimal 3 gambar.'); break; }
      try { F.imgs.push(await toJPEG(f)); } catch { $('#fbErr').textContent = tr('Gambar "{name}" tidak bisa dibaca.', { name: f.name }); }
    }
    renderImgs();
  }
  async function send() {
    if (F.sending) return;
    const text = $('#fbText').value.trim();
    if (text.length < 3) {
      $('#fbErr').textContent = F.kind === 'bug' ? tr('Ceritakan dulu masalahnya.') : tr('Tulis dulu sarannya.');
      $('#fbText').focus();
      return;
    }
    F.sending = true;
    const go = $('#fbGo');
    go.disabled = true;
    go.textContent = tr('Mengirim…');
    $('#fbErr').textContent = '';
    let r;
    try {
      r = await localPost('/api/local/feedback', {
        kind: F.kind, text, contact: $('#fbContact').value.trim(), from: F.from, includeLog: $('#fbLog').checked,
        images: F.imgs.map((i) => i.b64), session: F.session || undefined,
      });
    } catch { r = { error: tr('Layanan lokal FarGrip tidak menjawab.') }; }
    F.sending = false;
    go.disabled = false;
    go.textContent = tr('Kirim');
    if (!r || !r.ref) { $('#fbErr').textContent = (r && r.error) || tr('Laporan gagal dikirim.'); return; }
    $('#fbText').value = '';
    F.imgs = [];
    F.logTouched = false;
    renderImgs();
    $('#fbRef').textContent = r.ref;
    $('#fbForm').hidden = true;
    $('#fbDone').hidden = false;
    setTimeout(() => $('#fbDoneClose').focus(), 30);
  }

  const m = box();
  for (const b of m.querySelectorAll('[data-fbkind]')) b.onclick = () => setKind(b.dataset.fbkind);
  for (const b of m.querySelectorAll('[data-fbclose]')) b.addEventListener('click', close);
  $('#fbLog').onchange = () => { F.logTouched = true; renderPreview(); };
  $('#fbGo').onclick = send;
  $('#fbCopy').onclick = () => copyText($('#fbRef').textContent);
  $('#fbPrevBtn').onclick = () => {
    const p = $('#fbPrev'), show = p.hidden;
    p.hidden = !show;
    $('#fbPrevBtn').setAttribute('aria-expanded', String(show));
    if (show) renderPreview();
  };
  $('#fbFile').onchange = (e) => { addFiles([...e.target.files]); e.target.value = ''; };
  // tempel gambar (Win+Shift+S, Print Screen, "Salin gambar") di mana saja di dialog
  m.addEventListener('paste', (e) => {
    const files = [...((e.clipboardData && e.clipboardData.files) || [])].filter((f) => /^image\//.test(f.type));
    if (!files.length) return;
    e.preventDefault();
    addFiles(files);
  });
  const drop = $('#fbDrop');
  // seret file gambar ke dialog: bukan "kirim file ke PC" milik dasbor / jendela sesi
  m.addEventListener('dragover', (e) => { e.preventDefault(); e.stopPropagation(); e.dataTransfer.dropEffect = 'copy'; drop.classList.add('over'); });
  m.addEventListener('dragleave', (e) => { if (!m.contains(e.relatedTarget)) drop.classList.remove('over'); });
  m.addEventListener('drop', (e) => {
    e.preventDefault();
    e.stopPropagation();
    drop.classList.remove('over');
    addFiles([...(e.dataTransfer.files || [])]);
  });
  m.addEventListener('keydown', (e) => {
    if (e.key === 'Escape') { e.preventDefault(); close(); }
    else if (e.key === 'Enter' && (e.ctrlKey || e.metaKey) && !$('#fbForm').hidden) { e.preventDefault(); send(); }
    e.stopPropagation(); // tombol di dialog bukan untuk PC remote / pintasan dasbor
  });
  m.addEventListener('mousedown', (e) => { if (e.target === m && !$('#fbText').value.trim() && !F.imgs.length) close(); });
})();

'use strict';
// Terminal remote: jendela sesi tanpa layar. PowerShell PC itu (pseudo console di sana, term_windows.go) tampil lewat
// xterm.js. Ketikan dikirim apa adanya lewat kanal "term", keluarannya (VT, UTF-8) ditulis ke xterm, ukuran jendela
// dikirim lewat kanal ctrl ({t:'tsize'}). PowerShell selesai (exit) -> jendela tertutup sendiri; galat tetap terbaca.
// Skrip ini memakai fungsi dan status jendela sesi dari app.js (dimuat lebih dulu).

// ended: PowerShell sudah selesai (exit) -> jendela ditutup; failed: PowerShell gagal jalan -> jendela dibiarkan terbuka
const TERM = { x: null, fit: null, ready: null, pending: [], badgeTimer: null, ended: false, failed: false };

function termLoad(src) {
  return new Promise((ok, bad) => {
    const s = document.createElement('script');
    s.src = src; s.onload = ok; s.onerror = bad;
    document.head.appendChild(s);
  });
}

// Jendela ini menjadi jendela terminal (dipanggil sebelum menyambung). xterm hanya dimuat di sini.
function termInit(name) {
  S.term = true;
  document.body.classList.add('term-mode');
  $('#termWrap').hidden = false;
  $('#termWait').hidden = false;
  $('#termWait').textContent = tr('Membuka terminal…');
  const use = $('#bar .sb-tab use');
  if (use) use.setAttribute('href', '#i-term');
  $('#badge').textContent = tr('Terminal'); // diganti jalur + waktu bolak-balik setelah tersambung (termBadge)
  termTitle(name);
  const css = document.createElement('link');
  css.rel = 'stylesheet'; css.href = 'vendor/xterm/xterm.css';
  document.head.appendChild(css);
  TERM.ready = termLoad('vendor/xterm/xterm.js').then(() => termLoad('vendor/xterm/addon-fit.js')).then(termCreate)
    .catch(() => termNote(tr('Tampilan terminal gagal dimuat. Tutup jendela ini lalu coba lagi.'), true));
  return TERM.ready;
}

function termTitle(name) {
  const t = tr('{name} · Terminal', { name });
  document.title = t;
  post({ cmd: 'title', text: t });
}

function termCreate() {
  // warna "Campbell" bawaan Windows Terminal
  const x = new window.Terminal({
    cursorBlink: true, scrollback: 5000, fontSize: 14,
    fontFamily: '"Cascadia Mono", "Cascadia Code", Consolas, "Courier New", monospace',
    theme: {
      background: '#0C0C0C', foreground: '#CCCCCC', cursor: '#FFFFFF', selectionBackground: '#264F78',
      black: '#0C0C0C', red: '#C50F1F', green: '#13A10E', yellow: '#C19C00', blue: '#0037DA', magenta: '#881798',
      cyan: '#3A96DD', white: '#CCCCCC', brightBlack: '#767676', brightRed: '#E74856', brightGreen: '#16C60C',
      brightYellow: '#F9F1A5', brightBlue: '#3B78FF', brightMagenta: '#B4009E', brightCyan: '#61D6D6', brightWhite: '#F2F2F2',
    },
  });
  const FA = window.FitAddon && (window.FitAddon.FitAddon || window.FitAddon);
  if (FA) { TERM.fit = new FA(); x.loadAddon(TERM.fit); }
  x.open($('#termBox'));
  TERM.x = x;
  window.__term = x; // tes tampilan membaca isi terminal
  x.onData((d) => termSend(d));
  x.onBinary((d) => termSend(Uint8Array.from(d, (c) => c.charCodeAt(0))));
  x.attachCustomKeyEventHandler(termKey);
  x.onResize(termSize);
  termFit();
  if (window.ResizeObserver) new ResizeObserver(termFit).observe($('#termWrap'));
  $('#termBox').addEventListener('contextmenu', (e) => { e.preventDefault(); if (x.hasSelection()) termCopy(); else termPaste(); });
  for (const d of TERM.pending.splice(0)) x.write(d);
  x.focus();
}

function termFit() { try { if (TERM.fit) TERM.fit.fit(); } catch { /* jendela sedang disembunyikan */ } }

function termSend(d) {
  S.lastIn = Date.now();
  const c = S.ch.term;
  if (c && c.readyState === 'open') c.send(d);
}

function termSize() {
  const x = TERM.x, c = S.ch.ctrl;
  if (x && c && c.readyState === 'open') c.send(JSON.stringify({ t: 'tsize', cols: x.cols, rows: x.rows }));
}

// Sama dengan Windows Terminal: Ctrl+C menyalin bila ada teks terpilih (tanpa pilihan: ^C, menghentikan perintah),
// Ctrl+Shift+C selalu menyalin, Ctrl+V / Ctrl+Shift+V menempel. Klik kanan: salin pilihan, atau tempel.
function termKey(e) {
  if (e.type !== 'keydown' || !e.ctrlKey || e.altKey || e.metaKey) return true;
  const k = e.key.toLowerCase();
  if (k === 'c' && (e.shiftKey || TERM.x.hasSelection())) { e.preventDefault(); termCopy(); return false; }
  if (k === 'v') { e.preventDefault(); termPaste(); return false; }
  return true;
}

async function termCopy() {
  const t = TERM.x && TERM.x.getSelection();
  if (!t) return;
  try { await navigator.clipboard.writeText(t); } catch { /* izin clipboard ditolak */ }
  TERM.x.clearSelection();
}

async function termPaste() {
  let t = '';
  try { t = await navigator.clipboard.readText(); } catch { return; }
  if (t && TERM.x) TERM.x.paste(t);
}

// baris pemberitahuan di dalam terminal (abu-abu, atau merah untuk galat)
function termNote(text, err) {
  const line = '\r\n\x1b[' + (err ? '91' : '90') + 'm[' + text + ']\x1b[0m\r\n';
  if (TERM.x) TERM.x.write(line); else TERM.pending.push(line);
  if (err && !TERM.x) { $('#termWait').hidden = false; $('#termWait').textContent = text; } // xterm gagal dimuat
}

// kanal "term": keluaran PowerShell
function termChannel(dc) {
  S.ch.term = dc;
  dc.binaryType = 'arraybuffer';
  dc.onmessage = (e) => {
    const d = typeof e.data === 'string' ? e.data : new Uint8Array(e.data);
    if (TERM.x) TERM.x.write(d); else TERM.pending.push(d);
  };
  dc.onopen = termSize;
  if (dc.readyState === 'open') termSize();
}

// pesan ctrl dari PC itu untuk jendela terminal; false = biarkan app.js yang menangani (mis. bye)
function termCtrl(m) {
  switch (m.t) {
    case 'info':
      S.info = m;
      $('#hostName').textContent = m.host;
      termTitle(m.host);
      saveRecent(S.id, m.host);
      hook('connected', S.id, m.host);
      postPeer();
      return true;
    case 'texit':
      TERM.ended = true;
      if (m.err) { TERM.failed = true; termNote(trHost(m.err), true); return true; }
      termNote(m.code ? tr('PowerShell selesai (kode {code})', { code: m.code }) : tr('PowerShell selesai'));
      setTimeout(() => endSession(''), 800);
      return true;
    case 'bye': // PC itu menutup sesi: setelah exit tanpa pesan lagi, setelah galat jendela tetap terbuka supaya terbaca
      if (TERM.failed) { cleanup(); hook('ended', ''); return true; }
      if (TERM.ended) { endSession(''); return true; }
      return false;
  }
  return false;
}

function termConnected() {
  $('#home').hidden = true;
  document.body.classList.remove('dash');
  if (APP) { $('#shell').hidden = true; post({ cmd: 'caption', on: true }); }
  $('#session').hidden = false;
  $('#termWait').hidden = true;
  setStatus('');
  saveRecent(S.id, '');
  S.lastIn = Date.now();
  TERM.ready.then(() => { termFit(); termSize(); if (TERM.x) TERM.x.focus(); });
  clearInterval(TERM.badgeTimer);
  TERM.badgeTimer = setInterval(termBadge, 2000);
  termBadge();
}

// label sambungan di bar atas: jalur (LAN / VPN / P2P / Relay) dan waktu bolak-balik
async function termBadge() {
  const pc = S.pc;
  if (!pc) return;
  let r, pair = null;
  try { r = await pc.getStats(); } catch { return; }
  r.forEach((s) => { if (s.type === 'candidate-pair' && s.nominated && s.state === 'succeeded') pair = s; });
  if (!pair) return;
  const rtt = pair.currentRoundTripTime != null ? Math.round(pair.currentRoundTripTime * 1000) : null;
  $('#badge').textContent = tr('Terminal · {path}', { path: pathLabel(r, pair, rtt) + (rtt != null ? ' · ' + rtt + ' ms' : '') });
}

// sambungan putus: shell di PC itu ikut berhenti, jadi tidak disambung ulang diam-diam (sesi baru = shell baru)
function termLost(msg) {
  post({ cmd: 'peer', id: '' }); // jendela tetap terbuka, tapi PC itu tidak lagi dikendalikan dari sini
  if (TERM.failed) { cleanup(); return; }
  if (TERM.ended) return endSession('');
  TERM.ended = true;
  const why = (msg || tr('Sambungan ke PC itu terputus')).replace(/\.$/, ''); // sebagian sebab sudah diakhiri titik
  termNote(tr('{msg}. Tutup jendela ini, lalu buka Terminal lagi dari dasbor.', { msg: why }), true);
  clearInterval(TERM.badgeTimer);
  cleanup(true); // jaringannya yang putus: pamit biasa mengakhiri penantian PC itu atas jendela Remote yang sedang menyambung ulang
  hook('ended', '');
}

function termCleanup() { clearInterval(TERM.badgeTimer); }

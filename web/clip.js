'use strict';
// Clipboard di antara perangkat ini dan PC remote: teks, gambar, dan file. Yang berlaku yang terakhir disalin, di sisi mana pun itu.
// Memakai fungsi app.js: S, sendIn, sendKey, sendCtrl, sendCombo, sendFiles, toast, localFetch, hostHas, copyText, ...
//
// Dari PC itu: 'clipnew' datang begitu ada yang disalin di sana, lalu isinya menyusul bila bisa dipindahkan (teks, gambar) dan masuk ke
// clipboard perangkat ini. Ke PC itu: teks terkirim begitu jendela sesi dibuka lagi, jadi di sana bisa ditempel dengan cara apa pun;
// gambar, file, dan teks yang sangat panjang ikut waktu Ctrl+V. Isi dari sebelum sesi juga baru ikut waktu Ctrl+V: bisa berisi password.
// Ctrl+V hanya mengirim yang lebih baru dari milik PC itu. Tanpa itu, isi lama di sini menimpa file yang barusan disalin di sana, dan
// tabel dari Excel di sana kehilangan bentuknya.
//
// Aplikasi Windows dan Android tahu kapan clipboard-nya berganti, dari nomornya (NUMBERED). Halaman di browser tidak: isinya baru terlihat
// waktu Ctrl+V, dan hanya bisa berganti selagi jendelanya ditinggal.
const CLIP_MAX = 8 * 1024 * 1024; // gambar dan teks terbesar
const CLIP_ONE = 200 * 1024; // teks terbesar dalam satu pesan; di atasnya dipotong-potong
const CLIP_ONE_OLD = 255 * 1024; // PC sebelum 0.3.1 tidak mengenal potongannya: sampai batas satu pesan di browser
const CLIP_EVENT = 700; // ms menunggu browser menyerahkan isi clipboard sesudah Ctrl+V
const CLIP_HOLD = 1500; // ms paling lama tombolnya ditahan
const CLIP_NEWS = 400; // ms sesudah Ctrl+C di sana sampai kabarnya pasti sudah datang
const CLIP_RETRY = 1500, CLIP_TRIES = 3; // ms sampai teks yang dikirim sendiri dan ditolak dikirim lagi, dan berapa kali
const CLIP_MINE = 5000; // ms: yang disalin di PC itu sesaat sesudah orang ini memakainya adalah miliknya
const NUMBERED = APP || !!DROID;
const WINDOWS = APP || /Windows/.test(navigator.userAgent); // selain itu baris berakhir dengan \n saja
const clipNorm = (t) => t.replace(/\r\n/g, '\n');
const clipOn = () => S.connected && S.clipInit && !S.term;

const CB = { q: Promise.resolve(), holdT: 0, event: null, eat: 0, copied: -1e9 }; // copied = kapan Ctrl+C terakhir ditekan di PC itu
function clipReset() {
  Object.assign(CB, {
    seq: '', // nomor isi clipboard di sini yang terakhir dilihat
    kind: '', text: null, // jenisnya, dan teksnya bila teks
    turn: 0, // naik tiap ada yang baru di sini
    there: false, // yang terbaru ada di PC itu
    given: false, // PC itu memegang isi dari sini
    same: null, // teks yang dipegang keduanya
    seen: null, // browser: tanda isi yang terakhir ditempel
    away: true, // browser: jendelanya pernah ditinggal sejak itu, jadi isinya mungkin sudah lain
    told: false, mine: true, // PC itu sudah mengabarkan isi barunya, dan yang menyalinnya orang ini
    wait: null, // isi dari PC itu yang menunggu jendela ini dibuka lagi
    part: null, img: null, // potongan yang sedang datang, dan gambar terakhir dari PC itu
    auto: false, fails: 0, // teks terakhir terkirim sendiri karena jendelanya dibuka lagi, bukan karena Ctrl+V; berapa kali ditolak
  });
}
clipReset();
localStorage.removeItem('bd.clipsync'); // sakelarnya dihapus di 0.3.1

// Satu pekerjaan clipboard pada satu waktu, supaya yang berikutnya melihat hasil yang sebelumnya.
function clipRun(f) {
  const pc = S.pc;
  CB.q = CB.q.then(() => (S.pc === pc && clipOn() ? f() : null)).catch((e) => { console.warn('clipboard', e); });
  return CB.q;
}

// Setiap sambungan, begitu PC itu memperkenalkan diri. Menyambung ulang ke PC yang sama melanjutkan keadaannya.
function clipStart() {
  sendCtrl({ t: 'clipsync', on: true, new: true });
  if (NUMBERED && !CB.seq) clipRun(async () => { CB.seq = CB.seq || await clipNumber(); });
}
function clipDown(again) {
  S.hold = null; clearTimeout(CB.holdT);
  if (S.pasteWait) clearTimeout(S.pasteWait.timer);
  S.pasteWait = null; CB.event = null; CB.part = null;
  CB.given = false; // PC itu bisa saja dimulai ulang selagi putus
  if (!again) clipReset();
}

// ---------------- clipboard perangkat ini ----------------
// Jendela aplikasi memakai FarGrip di PC ini: halaman hanya boleh membuka clipboard selagi jendelanya aktif, padahal yang disalin di PC
// remote sering baru sampai sesudah orangnya pindah ke jendela lain.
async function clipAsk(query, opts) {
  try {
    const r = await localFetch('/api/local/clip?' + query, { cache: 'no-store', signal: AbortSignal.timeout(1000), ...opts });
    const m = await r.json(), known = Number.isInteger(m.seq);
    return { ...m, seq: known ? String(m.seq) : '', ok: r.ok && known };
  } catch { return { seq: '', ok: false }; }
}
const clipNumber = async () => (DROID ? DROID.clipAt() : (await clipAsk('peek=1')).seq);
// { seq, kind, text }; hanya { seq } bila nomornya masih have; null bila tidak terbaca
async function clipHere(have) {
  if (DROID) { // Android memberi tahu orangnya tiap kali isinya dibaca, jadi nomornya dulu; '' = bukan teks, atau aplikasinya tidak di depan
    const seq = DROID.clipAt();
    return !seq ? null : seq === have ? { seq } : { seq, kind: 'text', text: DROID.clip() };
  }
  const m = await clipAsk('have=' + have);
  return m.ok ? m : null;
}
async function clipFill(w, seq) {
  if (DROID) { DROID.setClip(w.text); return { ok: true, seq: DROID.clipAt() }; }
  return clipAsk(seq ? 'seq=' + seq : '', { method: 'POST', headers: { 'Content-Type': w.png ? 'image/png' : 'text/plain; charset=utf-8' }, body: w.png || w.text, signal: AbortSignal.timeout(5000) });
}
// yang baru terlihat di clipboard perangkat ini
function clipOurs(l) {
  const text = l.kind === 'text' && l.text ? clipNorm(l.text) : null;
  CB.seq = l.seq;
  if (text !== null && text === CB.same) return; // isinya sama: program lain di sini menuliskannya sekali lagi
  Object.assign(CB, { kind: l.kind || '', text, there: false, given: false, wait: null, turn: CB.turn + 1 });
}

window.addEventListener('blur', () => { CB.away = true; });
window.addEventListener('focus', () => { if (NUMBERED) clipRun(clipFocus); });
async function clipFocus() {
  const l = await clipHere(CB.seq);
  if (!l) return;
  if (l.seq === CB.seq) {
    const w = CB.wait;
    CB.wait = null;
    if (w) await clipPut(w, true);
    return;
  }
  const first = !CB.seq; // belum pernah terlihat: bisa saja dari sebelum sesi
  clipOurs(l);
  if (!first && !S.viewOnly && clipDue() && l.text && clipBytes(l.text) <= CLIP_ONE) { CB.auto = true; CB.fails = 0; clipText(l.text); }
}
// Clipboard PC itu sedang dikunci program lain, padahal orangnya tidak sedang menempel apa pun: dicoba lagi tanpa pesan. Yang tetap gagal
// ikut Ctrl+V berikutnya.
function clipRetry() {
  if (++CB.fails > CLIP_TRIES) return;
  const turn = CB.turn;
  setTimeout(() => clipRun(async () => {
    const l = await clipHere('');
    if (l && l.text && CB.auto && CB.turn === turn && l.seq === CB.seq && clipDue() && !S.viewOnly) clipText(l.text);
  }), CLIP_RETRY);
}

// ---------------- dari PC itu ----------------
function onClip(m) {
  if (m.t === 'clipnew') {
    if (m.gone) Object.assign(CB, { there: false, given: false, same: null, told: false }); // yang pernah dikirim dari sini sudah tidak ada di sana
    else { clipTheirs(); CB.told = true; }
  } else if (m.t === 'clip') clipCame({ text: m.text });
  else if (m.t === 'clip-err') {
    Object.assign(CB, { given: false, same: null });
    if (CB.auto) clipRetry();
    else toast(tr('Clipboard PC itu sedang dipakai program lain, coba tempel lagi'), null, null, 6000);
  } else if (m.t === 'cliptext-big') toast(tr('Teks yang disalin di PC itu terlalu panjang untuk disalin ke sini (maks 8 MB)'), null, null, 6000);
  else if (m.t === 'clipimg-big') toast(tr('Gambar di clipboard PC itu terlalu besar untuk disalin ke sini ({mb} MB, maks 8 MB)', { mb: (m.size / 1048576).toFixed(1) }), null, null, 6000);
  else if (m.t === 'clipimg' || m.t === 'cliptext') onClipPart(m);
  else pasteAck(m.id, m.t === 'clipimg-err' ? tr('Gambar tidak bisa ditempel di PC remote: {err}', { err: trHost(m.err) || tr('gagal') })
    : m.t === 'cliptext-err' ? tr('Teks tidak bisa ditempel di PC remote: {err}', { err: trHost(m.err) || tr('gagal') }) : '');
}
function clipTheirs() {
  const front = document.hasFocus();
  Object.assign(CB, { there: true, given: false, same: null, away: false, wait: null, mine: front || Date.now() - S.lastIn < CLIP_MINE });
  // Jendela ini sedang dipakai: apa pun yang sekarang ada di clipboard sini lebih lama dari itu, juga yang ditulis program lain tanpa
  // jendelanya sempat ditinggal.
  if (NUMBERED && front) clipRun(async () => {
    const seq = await clipNumber();
    if (CB.there && seq && seq !== CB.seq) Object.assign(CB, { seq, kind: '', text: null, turn: CB.turn + 1 });
  });
}
function onClipPart(m) {
  let a = CB.part;
  if (!a || a.id !== m.id || a.n !== m.n) {
    a = CB.part = { id: m.id, n: m.n, parts: new Array(m.n), got: 0 };
    if (!CB.told) clipTheirs(); // PC sebelum 0.3.1 tidak mengabarkannya lebih dulu
  }
  if (!(m.i >= 0 && m.i < a.n)) return;
  try {
    if (!a.parts[m.i]) a.got++;
    a.parts[m.i] = b64ToBytes(m.d);
  } catch { CB.part = null; return; }
  if (a.got < a.n) return;
  CB.part = null;
  const blob = new Blob(a.parts, { type: m.t === 'clipimg' ? 'image/png' : 'text/plain' });
  if (m.t === 'cliptext') { blob.text().then((text) => clipCame({ text })); return; }
  CB.img = { blob, print: null };
  imgPrint(blob).then((p) => { if (CB.img && CB.img.blob === blob) CB.img.print = p; }, () => {});
  clipCame({ png: blob });
}
// isi baru dari PC itu sudah lengkap
function clipCame(w) {
  if (!CB.told) clipTheirs();
  CB.told = false;
  if (!CB.there) return; // sesudah kabarnya, yang lebih baru sudah dikirim dari sini
  if (!w.png) {
    if (!WINDOWS) w.text = clipNorm(w.text);
    CB.same = clipNorm(w.text);
  }
  clipRun(() => clipPut(w));
}
// force = jendelanya baru dibuka lagi
async function clipPut(w, force) {
  const front = document.hasFocus(), text = w.png ? null : clipNorm(w.text);
  if (!CB.there) return; // sesudah itu ada yang lebih baru dari sini
  if (APP || (DROID && !w.png)) {
    if (!front && !force && !CB.mine) { CB.wait = w; return; } // orang lain yang menyalinnya: yang sedang dikerjakan di sini tidak ditimpa
    if (text !== null && CB.text === text && CB.seq === await clipNumber()) return; // sudah ada di sini. Ditulis ulang, format lainnya hilang.
    // gambar besar bisa datang terlambat: yang sudah disalin di sini sesudahnya tidak ditimpa
    const r = await clipFill(w, w.png && !front && !force ? CB.seq : '');
    if (r.ok) { Object.assign(CB, { seq: r.seq, kind: w.png ? 'image' : 'text', text }); return; }
  }
  const cb = front && window.isSecureContext && navigator.clipboard;
  try {
    if (cb && !w.png) { await cb.writeText(w.text); return; }
    if (cb && canClipImg()) { await cb.write([new ClipboardItem({ 'image/png': w.png })]); return; }
  } catch { /* ditolak browser */ }
  if (w.png) toast(tr('Clipboard PC remote berisi gambar'), tr('Salin'), () => copyImage(w.png));
  else toast(tr('Clipboard remote berubah'), tr('Salin'), () => copyText(w.text, true));
}

const canClipImg = () => window.isSecureContext && navigator.clipboard && navigator.clipboard.write && window.ClipboardItem;
function copyImage(blob) {
  if (canClipImg()) navigator.clipboard.write([new ClipboardItem({ 'image/png': blob })]).catch(() => saveImage(blob));
  else saveImage(blob);
}
// browser yang tidak mengizinkan menyalin gambar (mis. halaman http lewat LAN): simpan sebagai file
function saveImage(blob) {
  const a = document.createElement('a');
  a.href = URL.createObjectURL(blob);
  a.download = 'clipboard-remote-' + new Date().toISOString().slice(0, 19).replace(/[T:]/g, '-') + '.png';
  document.body.append(a); a.click(); a.remove();
  setTimeout(() => URL.revokeObjectURL(a.href), 60000);
  toast(tr('Browser ini tidak mengizinkan menyalin gambar, jadi gambarnya disimpan sebagai file'), null, null, 6000);
}

// ---------------- Ctrl+V ----------------
// Yang ditekan selagi isi yang lebih baru dicari ikut menunggu di S.hold, jadi urutannya di PC itu tetap sama: isinya, V, lalu sisanya.
const COPY_KEYS = new Set(['KeyC', 'KeyX', 'Insert']), PASTE_KEYS = new Set(['KeyV', 'Insert']); // i18n-ok: kode tombol; Ctrl+Insert menyalin, Shift+Insert menempel
const isPasteKey = (e) => (e.code === 'KeyV' && (e.ctrlKey || e.metaKey) && !e.altKey) || (e.code === 'Insert' && e.shiftKey && !e.ctrlKey && !e.altKey && !e.metaKey);
// masih ada yang harus dikirim dari sini? File selalu dikirim lagi: di PC itu hanya disimpan sebentar, dan isinya di sini bisa sudah diubah
const clipDue = () => !CB.there && !(CB.given && CB.kind !== 'files');

function clipKey(code) {
  CB.eat = performance.now() + CLIP_EVENT;
  if (S.hold || S.viewOnly || !clipOn()) { sendKey(code, true); return; } // S.hold: Ctrl+V sebelumnya belum selesai, jadi ikut antreannya
  const got = new Promise((ok) => {
    const f = (p) => { clearTimeout(t); if (CB.event === f) CB.event = null; ok(p); };
    const t = setTimeout(f, CLIP_EVENT, null);
    CB.event = f;
  });
  if (!NUMBERED && !CB.away && !clipDue()) { // tidak mungkin ada yang lebih baru di sini
    got.then((p) => { if (p) CB.seen = p.mark; });
    sendKey(code, true);
    return;
  }
  const h = S.hold = [];
  CB.holdT = setTimeout(clipLet, CLIP_HOLD, h);
  sendKey(code, true);
  clipRun(() => clipPaste(code, got, h)).then(() => clipLet(h));
}
// Lepaskan yang ditahan. skip = tombol tempelnya belum boleh ditekan: isinya masih dikirim, atau tidak bisa dikirim
function clipLet(h, skip) {
  if (S.hold !== h) return;
  S.hold = null; clearTimeout(CB.holdT);
  if (skip) S.keys.delete(skip);
  for (const a of h) if (!(skip && a[0] === 'k' && a[1] === skip)) sendIn(...a);
}

async function clipPaste(code, got, h) {
  CB.auto = false;
  // barusan disalin di sana: yang di sini belum tentu yang terbaru
  while (clipDue() && hostHas('cliptext') && performance.now() - CB.copied < CLIP_NEWS) await new Promise((r) => setTimeout(r, 15));
  const l = NUMBERED ? await clipHere(clipDue() ? '' : CB.seq) : null;
  if (l) {
    if (l.seq !== CB.seq) clipOurs(l); else if (l.kind) CB.kind = l.kind;
    if (!clipDue() || l.kind === 'other' || !l.kind) return;
    if (l.big) { clipLet(h, code); toast(tr('Teks terlalu panjang untuk ditempel ke PC remote (maks 8 MB)'), null, null, 6000); return; }
  }
  const p = l && l.kind === 'text' ? { text: l.text, files: [], folders: [] } : await got;
  if (!p) return;
  if (!l) {
    const was = CB.seen;
    CB.seen = p.mark; CB.away = false;
    if (p.text && clipNorm(p.text) === CB.same) return; // yang barusan datang dari sana
    if (p.mark === was && !clipDue()) return; // tidak berganti sejak itu
    Object.assign(CB, { kind: p.text ? 'text' : p.bitmap ? 'image' : 'files', there: false, given: false, turn: CB.turn + (p.mark !== was) });
  }
  if (p.text) { if (!clipText(p.text)) clipLet(h, code); return; }
  if (S.hold !== h || (!p.files.length && !p.folders.length)) return;
  if (S.pasteWait && S.pasteWait.files) { clipLet(h, code); toast(tr('Masih mengirim file untuk ditempel…')); return; }
  if (S.pasteWait && S.pasteWait.turn === CB.turn) { clipLet(h, code); return; } // gambar yang sama masih dikirim: tertempel begitu sampai
  // Ctrl+V di PC remote menyusul setelah isinya sampai di clipboard PC itu
  if (p.bitmap && hostHas('clipimg')) { clipLet(h, code); pasteImage(p.files[0]); return; }
  if (!p.bitmap && hostHas('pastefiles')) { clipLet(h, code); pasteFiles(p); return; }
  if (sysHost()) toast(sysNote(p.bitmap ? tr('FarGrip di PC itu belum dibuka oleh pengguna Windows-nya, jadi gambar belum bisa ditempel.')
    : tr('FarGrip di PC itu belum dibuka oleh pengguna Windows-nya, jadi file belum bisa ditempel.')), null, null, 9000);
  else toast(p.bitmap ? tr('PC itu belum bisa menerima gambar dari clipboard: update FarGrip di sana')
    : tr('PC itu belum bisa menerima file lewat Ctrl+V: update FarGrip di sana'), null, null, 6000);
}

window.addEventListener('paste', (e) => {
  if (S.term || !S.connected || (!CB.event && performance.now() > CB.eat)) return; // bukan dari Ctrl+V di atas, mis. Tempel di keyboard HP
  e.preventDefault();
  if (!CB.event) return;
  const d = e.clipboardData, text = (d && d.getData('text/plain')) || '';
  const all = (!text && d && [...(d.files || [])]) || [];
  // gambar di clipboard (screenshot, "Salin gambar") datang dari browser sebagai satu file image.png; selain itu
  // file yang di-Ctrl+C di File Explorer
  const bitmap = all.length === 1 && all[0].type === 'image/png' && all[0].name === 'image.png';
  const { files, folders } = bitmap || !all.length ? { files: all, folders: [] } : splitFiles(d);
  CB.event({ text, files, folders, bitmap, mark: text ? 't' + clipNorm(text) : all.map((f) => [f.name, f.size, bitmap ? 0 : f.lastModified].join('/')).join('|') });
});

// ---------------- ke PC itu ----------------
const clipBytes = (t) => new TextEncoder().encode(JSON.stringify(t)).length;
// Teks ke clipboard PC itu. true = terkirim, jadi Ctrl+V-nya boleh langsung menyusul di kanal yang sama; false = Ctrl+V ditekan begitu
// potongannya sampai, atau sebabnya sudah tampil.
function clipText(text) {
  const t = WINDOWS ? text : clipNorm(text).replace(/\n/g, '\r\n'), parts = hostHas('cliptext');
  if (clipBytes(t) <= (parts ? CLIP_ONE : CLIP_ONE_OLD)) {
    const h = S.hold; // mendahului tombol yang sedang ditahan
    S.hold = null; sendIn('c', t); S.hold = h;
    Object.assign(CB, { kind: 'text', there: false, given: true, same: clipNorm(t) });
    return true;
  }
  const all = new TextEncoder().encode(t);
  if (!parts) toast(tr('Teks sepanjang itu belum bisa diterima PC itu: update FarGrip di sana'), null, null, 6000);
  else if (all.length > CLIP_MAX) toast(tr('Teks terlalu panjang untuk ditempel ke PC remote (maks 8 MB)'), null, null, 6000);
  else if (!S.pasteWait || S.pasteWait.turn !== CB.turn) pasteParts('cliptext', all, pasteBegin({ same: clipNorm(t) }));
  return false;
}

// Tombol Tempel di HP: teks yang barusan dibaca dari clipboard HP itu. Hasilnya sama dengan clipText.
function clipGive(text) {
  if (DROID) clipOurs({ seq: DROID.clipAt(), kind: 'text', text });
  else Object.assign(CB, { seen: 't' + clipNorm(text), away: false, turn: CB.turn + 1 });
  return clipText(text);
}

function pasteBegin(o) {
  if (S.pasteWait) clearTimeout(S.pasteWait.timer);
  S.pasteWait = { id: 'v' + Date.now().toString(36) + Math.random().toString(36).slice(2, 6), timer: 0, turn: CB.turn, same: null, ...o };
  return S.pasteWait;
}
// Potongannya lewat kanal ctrl, sedikit demi sedikit, supaya klik dan ketikan tidak menunggu di belakangnya.
async function pasteParts(t, buf, p) {
  const n = Math.ceil(buf.length / CLIP_CHUNK), img = t === 'clipimg';
  if (buf.length > 512 * 1024) toastBusy(img ? tr('Mengirim gambar ke PC remote…') : tr('Mengirim teks ke PC remote…'));
  for (let i = 0; i < n; i++) {
    const c = S.ch.ctrl;
    while (c && c.readyState === 'open' && c.bufferedAmount > 256 * 1024 && S.pasteWait === p) await new Promise((r) => setTimeout(r, 10));
    if (S.pasteWait !== p || !c || c.readyState !== 'open') return; // dibatalkan, ditimpa tempel baru, atau putus
    c.send(JSON.stringify({ t, id: p.id, i, n, d: bytesToB64(buf.subarray(i * CLIP_CHUNK, (i + 1) * CLIP_CHUNK)) }));
  }
  p.timer = setTimeout(() => pasteAck(p.id, img ? tr('Gambar tidak sampai ke PC remote, coba tempel lagi') : tr('Teks tidak sampai ke PC remote, coba tempel lagi')), 20000);
}

async function pasteImage(file) {
  if (file.size > CLIP_MAX) { toast(tr('Gambar terlalu besar untuk ditempel ke PC remote (maks 8 MB)'), null, null, 6000); return; }
  const p = pasteBegin();
  // gambar yang barusan datang dari PC remote masih ada di clipboard PC itu: langsung tempel, tidak usah dikirim balik
  const fp = await imgPrint(file).catch(() => null);
  if (S.pasteWait !== p) return;
  if (fp && CB.img && samePrint(fp, CB.img.print)) { S.pasteWait = null; CB.there = true; pressPaste(); return; }
  let buf;
  try { buf = new Uint8Array(await file.arrayBuffer()); } catch { if (S.pasteWait === p) { S.pasteWait = null; toast(tr('Gambar di clipboard tidak bisa dibaca')); } return; }
  if (S.pasteWait === p) pasteParts('clipimg', buf, p);
}

// file yang di-Ctrl+C di PC ini: dikirim ke folder tempel PC itu, dimasukkan ke clipboard-nya sebagai daftar file,
// lalu Ctrl+V ditekan di sana, jadi file masuk ke folder / aplikasi yang sedang terbuka di PC remote
function pasteFiles({ files, folders }) {
  noFolders(folders);
  if (!files.length) return;
  const p = pasteBegin({ files: true, id: newBatch() });
  sendFiles(files, { to: 'clip', id: p.id });
}

// jawaban PC itu untuk tempel yang sedang menunggu: err kosong = isinya sudah di clipboard-nya, tekan Ctrl+V di sana
function pasteAck(id, err) {
  const p = S.pasteWait;
  if (!p || p.id !== id) return;
  clearTimeout(p.timer); S.pasteWait = null;
  if (err) { toast(err, null, null, 6000); return; }
  Object.assign(CB, { there: false, given: p.turn === CB.turn, same: p.same });
  toastDone();
  pressPaste();
}

// Ctrl+V di PC remote setelah isinya sampai: Ctrl yang masih ditahan cukup ditambah V, kalau sudah dilepas
// kirim kombinasi utuh
function pressPaste() {
  if (S.keys.has('ControlLeft') || S.keys.has('ControlRight')) { sendKey('KeyV', true); sendKey('KeyV', false); } else sendCombo(['ControlLeft', 'KeyV']);
}

// sidik gambar: ukuran + versi kecilnya, untuk mengenali gambar yang barusan datang dari PC remote
async function imgPrint(blob) {
  const bm = await createImageBitmap(blob);
  const c = document.createElement('canvas'); c.width = c.height = 32;
  const g = c.getContext('2d', { willReadFrequently: true });
  g.drawImage(bm, 0, 0, 32, 32);
  const p = { w: bm.width, h: bm.height, d: g.getImageData(0, 0, 32, 32).data };
  if (bm.close) bm.close();
  return p;
}
function samePrint(a, b) {
  if (!a || !b || a.w !== b.w || a.h !== b.h) return false;
  for (let i = 0; i < a.d.length; i++) if (Math.abs(a.d[i] - b.d[i]) > 4) return false;
  return true;
}

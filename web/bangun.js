// Halaman /bangun di hub: HP atau browser yang dipasangkan menyalakan PC dari mana saja (bangun.go). Halaman ini tidak pernah
// meminta password dan tidak bisa membuka sesi. Kredensialnya cookie yang tidak terbaca skrip ini; yang disimpannya di
// browser hanya pilihan bahasa dan tema, dan selama tab-nya terbuka PC mana yang sedang dibangunkan sejak kapan.
//
// Tautannya <hub>/bangun#<kode>. Kodenya langsung diganti di alamat dan di riwayat tab ini, lalu ditukarkan sekali. Catatan
// riwayat browser sendiri bisa tetap memuat alamat lengkapnya; itu di luar jangkauan halaman. Di tautan untuk penjaga, kodenya
// diikuti ".<paruh kunci>": yang seperti itu ditolak di sini, dan skrip ini tidak mengirim atau menyimpannya.
'use strict';
(() => {
  const WAKE_MAX = 180000, WAKE_SHOW = 60000; // sama dengan aplikasi: daftar cek setelah 3 menit; "sudah menyala" tampil 1 menit
  const POLL = 15000, POLL_WAKE = 4000, ANSWER = 15000;
  const ERR_SHOW = 10000; // galat menyalakan tampil paling sedikit selama ini; hub menerima perintah lagi sesudah 10 detik
  const KEEP = 'bd.bangun', KEEP_MAX = 3600000; // perintah yang lebih lama dari satu jam tidak dilanjutkan sesudah dimuat ulang
  const $ = (s) => document.querySelector(s);
  const el = (tag, cls, text) => { const e = document.createElement(tag); if (cls) e.className = cls; if (text) e.textContent = text; return e; };
  const st = { view: '', pcs: [], next: 0, retry: null };
  const rows = new Map(); // ID PC -> elemen barisnya
  const wakes = new Map(); // ID PC -> { text, at, on, fail, till }: at = perintahnya terkirim, on = PC-nya sudah menyala, till = galatnya boleh hilang

  // Perintah yang ditunggu tetap diingat bila halamannya dimuat ulang (ganti bahasa, atau tab yang dibuang HP).
  function keep() {
    const o = Object.fromEntries([...wakes].filter(([, w]) => w.at && !w.on).map(([id, w]) => [id, w.at]));
    try { if (Object.keys(o).length) sessionStorage.setItem(KEEP, JSON.stringify(o)); else sessionStorage.removeItem(KEEP); } catch { /* penyimpanan diblokir */ }
  }
  function recall() {
    try {
      const now = Date.now();
      for (const [id, at] of Object.entries(JSON.parse(sessionStorage.getItem(KEEP)) || {})) if (at <= now && now - at < KEEP_MAX) wakes.set(id, { at, text: '' });
    } catch { /* penyimpanan diblokir, atau isinya rusak */ }
  }

  // ---------- hub ----------
  // Selalu satu permintaan pada satu waktu: jawaban lama yang datang sesudah memasangkan atau melupakan membawa cookie lama.
  let turn = Promise.resolve(), busy = 0;
  function inTurn(f) {
    busy++;
    const p = turn.then(f).finally(() => { busy--; });
    turn = p.catch(() => {});
    return p;
  }
  // status 0 = hub tidak terjangkau. Mode fetch-nya harus bawaan: dengan 'same-origin' browser mengirim "Origin: null".
  async function api(name, body) {
    const stop = new AbortController(), timer = setTimeout(() => stop.abort(), ANSWER);
    try {
      const post = body && { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) };
      const r = await fetch('/api/bangun/' + name, { cache: 'no-store', signal: stop.signal, ...post });
      const v = await r.json().catch(() => null);
      if (r.ok && v) return { ...v, ok: true };
      return { status: r.status, why: v && v.why, error: v && v.error ? trHost(v.error) : tr('Jawaban hub tidak terbaca. Coba lagi sebentar lagi.') };
    } catch {
      return { status: 0, error: tr('Hub tidak bisa dihubungi. Periksa sambungan internet perangkat ini.') };
    } finally { clearTimeout(timer); }
  }

  // ---------- pemberitahuan dan tampilan ----------
  // from: 'net' = hub tidak terjangkau, 'list' = gagal melupakan; keduanya hilang begitu daftar terbaru sampai. 'link' = tautan
  // yang ditolak di halaman ini. label = tulisan di tombolnya.
  function say(text, kind = '', retry = null, from = '', label = tr('Coba lagi')) {
    st.retry = retry;
    st.from = from;
    $('#bnNote').hidden = !text;
    $('#bnNote').className = 'bn-note ' + kind;
    if ($('#bnNoteText').textContent !== text) $('#bnNoteText').textContent = text;
    $('#bnRetry').hidden = !retry;
    $('#bnRetry').textContent = label;
    $('#bnWait').hidden = !!st.view || !!text;
  }
  function show(view) {
    st.view = view;
    if (view) $('#bnWait').hidden = true;
    $('#bnPair').hidden = view !== 'pair';
    $('#bnList').hidden = view !== 'list';
    if (view === 'list') return;
    ask(false);
    st.pcs = [];
    wakes.clear();
    keep();
  }
  function ask(on) {
    $('#bnAsk').hidden = !on;
    $('#bnForget').hidden = on;
  }

  // ---------- memasangkan ----------
  // Isi tautan yang ditempel, atau yang di belakang '#'. bad = sebab ditolak di sini, tanpa menghubungi hub.
  function readLink(text) {
    const m = /^(?:.*?(https?:\/\/[^\s#]+))?#?([0-9a-f]{32})(\.[0-9a-f]\S*)?(?![0-9a-z])/is.exec(text.trim());
    if (!m) return { bad: tr('Tautan itu tidak lengkap, atau bukan tautan untuk HP. Salin lagi seluruh tautannya dari aplikasi FarGrip.') };
    if (m[3]) return { bad: tr('Tautan itu untuk penjaga, bukan untuk HP atau browser. Pakai di perangkat penjaganya; tautannya belum terpakai. Untuk di sini, buat tautan untuk HP di aplikasi FarGrip.') };
    let host = location.host;
    try { if (m[1]) host = new URL(m[1]).host; } catch { /* alamatnya rusak, kodenya tetap bisa dicoba di hub ini */ }
    if (host !== location.host) return { bad: tr('Tautan itu untuk hub lain ({host}), jadi tidak bisa dipakai di sini. Buka tautannya langsung di browser.', { host }) };
    return { code: m[2].toLowerCase() };
  }
  const noCookie = () => tr('Browser ini menolak cookie, jadi tidak bisa dipasangkan. Izinkan cookie untuk alamat ini, lalu buka tautannya lagi.');
  // Yang ditanya cookie percobaan: Chromium yang data situsnya diblokir di setelan tetap menyebut navigator.cookieEnabled = true.
  function cookiesOn() {
    try {
      document.cookie = 'bd_cek=1; path=/bangun; SameSite=Strict';
      const on = document.cookie.includes('bd_cek=1');
      document.cookie = 'bd_cek=; path=/bangun; max-age=0';
      return on;
    } catch { return false; }
  }
  let plain = true; // halamannya dibuka tanpa tautan
  const homeIcon = () => navigator.standalone === true || matchMedia('(display-mode: standalone)').matches;
  // yang di belakang '#' keluar dari alamat dan riwayat tab ini sebelum dipakai; true = ada tautan
  function takeHash() {
    const text = location.hash;
    if (location.href.includes('#')) history.replaceState(null, '', location.pathname + location.search);
    if (text.length < 2) return false;
    plain = false;
    usePairLink(text);
    return true;
  }
  function usePairLink(text) {
    const { code, bad } = readLink(text);
    if (code) return inTurn(() => pair(code));
    say(bad, 'bad', null, 'link');
    if (!st.view) inTurn(load);
  }
  async function pair(code) {
    if (!cookiesOn()) { say(noCookie(), 'bad'); show('pair'); return; } // kodenya tidak dihabiskan
    say(tr('Memasangkan…'));
    $('#bnPairGo').disabled = true;
    const r = await api('pasang', { code, kind: 'phone' });
    const now = await load();
    $('#bnPairGo').disabled = false;
    if (r.ok) {
      if (now.why === 'none') say(tr('Browser ini tidak menyimpan cookie, jadi belum dipasangkan, dan tautannya sudah terpakai. Izinkan cookie untuk alamat ini, lalu buat tautan baru.'), 'bad');
      else if (now.ok) say(tr('Sudah dipasangkan sebagai {name}.', { name: r.name }));
      else say(now.error, 'bad', () => inTurn(load), 'net');
      return;
    }
    const later = !r.status || r.status === 429 || r.status >= 500;
    say(r.error + (now.ok ? ' ' + tr('HP atau browser ini masih dipasangkan, jadi daftar di bawah tetap bisa dipakai.') : ''), 'bad', later ? () => inTurn(() => pair(code)) : null);
  }

  // ---------- daftar PC ----------
  // quiet = pemeriksaan ulang selagi cara memasangkan tampil: hub yang tidak terjangkau tidak perlu disebut
  async function load(quiet) {
    const r = await api('pc'), first = !st.view;
    if (r.ok) {
      st.pcs = r.pcs;
      $('#bnMe').textContent = tr('Dipasangkan sebagai {name}', { name: r.name });
      if (st.view !== 'list') show('list');
      if (st.from === 'net' || st.from === 'list') say('');
      settle();
      render();
    } else if (r.status === 401) ended(r, first);
    else if (quiet !== true && !(st.retry && st.from !== 'net') && !refused()) say(r.error, 'bad', () => inTurn(load), 'net'); // yang masih bisa diulang tidak ditimpa
    st.next = Date.now() + ([...wakes.values()].some((w) => w.at && !w.on && !w.fail) ? POLL_WAKE : POLL);
    return r;
  }
  // halaman ini dibuka dengan tautan yang ditolak: sebabnya tidak ditimpa oleh keadaan HP-nya sendiri
  const refused = () => !st.view && st.from === 'link';
  // Kredensialnya tidak ada atau sudah berakhir. Yang memang belum dipasangkan cukup melihat caranya.
  function ended(r, first) {
    const was = st.view, kept = refused();
    // Dibuka begitu saja, tanpa tautan dan tanpa HP yang dipasangkan: menyalakan PC adanya di daftar PC sesudah masuk akun. Ikon di Layar Utama
    // iPhone punya simpanan sendiri, jadi di sana cara memasangkannya tetap tampil.
    if (plain && first && r.why === 'none' && !homeIcon()) { location.replace('/login'); return; }
    if (was !== 'pair') show('pair');
    if (r.why === 'none' && (first || was === 'pair')) {
      if (!cookiesOn()) say(noCookie(), 'bad');
      else if (st.from === 'net') say('');
    } else if (was !== 'pair' && !kept) say(r.error, 'bad');
  }
  // sesudah daftar terbaru sampai: siapa yang sudah menyala, dan siapa yang belum juga setelah 3 menit
  function settle() {
    const now = Date.now();
    for (const [id, w] of [...wakes]) {
      const d = st.pcs.find((x) => x.id === id);
      if (!d || (w.on && !d.online) || (w.till && now >= w.till)) wakes.delete(id);
      else if (w.at && !w.on && d.online) Object.assign(w, { on: now, fail: false, text: tr('{name} sudah menyala', { name: d.name }) });
      else if (w.at && !w.on && now - w.at >= WAKE_MAX) w.fail = true;
      else if (!w.at && d.online) wakes.delete(id);
    }
    keep();
  }

  function ago(sec) {
    const m = Math.round((Date.now() / 1000 - sec) / 60);
    if (m < 2) return tr('baru saja');
    if (m < 60) return tr('{n} menit lalu', { n: m });
    const h = Math.round(m / 60);
    if (h < 24) return tr('{n} jam lalu', { n: h });
    const d = Math.round(h / 24);
    return d === 1 ? tr('kemarin') : tr('{n} hari lalu', { n: d });
  }
  const dur = (ms) => { const t = Math.max(0, Math.floor(ms / 1000)); return Math.floor(t / 60) + ':' + String(t % 60).padStart(2, '0'); };
  function viaNames(n) {
    if (n.length > 3) return tr('{names}, dan {n} penjaga lain', { names: n.slice(0, 2).join(', '), n: n.length - 2 });
    return n.length > 1 ? tr('{names} dan {last}', { names: n.slice(0, -1).join(', '), last: n[n.length - 1] }) : n[0] || '';
  }
  // HP tidak mengirim apa pun sendiri: tanpa penjaga yang dipilih hub tidak ada yang bisa dicoba
  const canTry = (d) => !d.online && !d.why && d.relays.length > 0;
  function plan(d) {
    const via = viaNames(d.relays);
    if (d.why === 'app') return tr('PC itu hanya bisa dinyalakan dari aplikasi FarGrip, sampai ia menyala dan masuk akun lagi dengan versi terbaru.');
    if (d.why) return tr('Penjaga yang sedang menyala belum bisa memeriksa perintah untuk PC itu. Pasangkan ulang penjaganya, atau coba nyalakan PC itu dari aplikasi FarGrip.');
    if (d.net === 'same' && via) return tr('Sinyal menyala dikirim lewat {via}, yang sedang menyala di jaringan yang sama dengan PC itu.', { via });
    if (d.net === 'none') return tr('Tidak ada penjaga yang menyala di jaringan PC itu, jadi belum bisa dinyalakan dari sini.');
    return tr('Belum diketahui siapa yang satu jaringan dengan PC itu.') + ' ' + (via
      ? tr('Sinyal dicoba lewat {via}; berhasil hanya kalau salah satunya ada di jaringan yang sama.', { via })
      : tr('Tidak ada penjaga yang menyala sekarang, jadi belum bisa dinyalakan dari sini.'));
  }

  function newRow(id) {
    const o = { li: el('li', 'bn-pc'), name: el('span', 'bn-name'), state: el('span', 'bn-state'), last: el('p', 'bn-last'), plan: el('p', 'bn-plan'),
      msg: el('p', 'bn-msg'), go: el('button', 'bn-btn'), check: el('div', 'bn-check'), again: el('button', 'bn-btn', tr('Coba lagi')) };
    const top = el('div', 'bn-top'), list = el('ul'), close = el('button', 'bn-btn', tr('Tutup'));
    o.name.translate = false;
    o.text = el('span');
    o.state.append(o.text);
    top.append(o.name, o.state);
    for (const t of [
      tr('Penjaga: satu PC FarGrip lain di akunmu menyala di jaringan yang sama, dengan "Bantu menyalakan PC lain" aktif di Pengaturan › Umum.'),
      tr('BIOS: Wake on LAN (atau Power On by PCI-E) menyala, ErP dan Deep Sleep mati.'),
      tr('Pengaturan kartu jaringan: Wake on Magic Packet menyala di Device Manager, dan PC-nya memakai kabel LAN.'),
      tr('Shut down atau Sleep: sebagian PC hanya bisa dibangunkan dari Sleep.'),
    ]) list.append(el('li', '', t));
    o.check.append(el('b', '', tr('PC ini belum menyala setelah 3 menit. Periksa:')), list, o.again, close);
    o.msg.setAttribute('role', 'status');
    o.msg.tabIndex = -1;
    for (const b of [o.go, o.again, close]) b.type = 'button';
    o.go.onclick = o.again.onclick = () => wake(id);
    close.onclick = () => { wakes.delete(id); keep(); render(); };
    o.li.append(top, o.last, o.plan, o.msg, o.go, o.check);
    return o;
  }
  const put = (e, text) => { if (e.textContent !== text) e.textContent = text; }; // yang sama tidak dibacakan ulang pembaca layar
  function renderState(d, o) {
    const w = wakes.get(d.id), waiting = w && w.at && !w.on && !w.fail;
    o.state.className = 'bn-state' + (waiting ? ' warn' : d.online ? '' : ' off');
    put(o.text, waiting ? tr('Membangunkan… {lama}', { lama: dur(Date.now() - w.at) }) : d.online ? tr('Menyala') : tr('Offline'));
    return waiting;
  }
  function render() {
    const box = $('#bnPcs');
    for (const [id, o] of [...rows]) if (!st.pcs.some((d) => d.id === id)) { o.li.remove(); rows.delete(id); }
    st.pcs.forEach((d, i) => {
      if (!rows.has(d.id)) rows.set(d.id, newRow(d.id));
      const o = rows.get(d.id), w = wakes.get(d.id), waiting = renderState(d, o), fail = !!(w && w.fail);
      put(o.name, d.name || d.id);
      o.last.hidden = d.online || !d.last;
      put(o.last, tr('terakhir tersambung {ago}', { ago: ago(d.last) }));
      o.plan.hidden = d.online || !!waiting;
      put(o.plan, plan(d));
      put(o.msg, w && !fail ? w.text : '');
      o.go.hidden = !canTry(d) || !!waiting || fail;
      const sure = d.net === 'same';
      o.go.classList.toggle('bn-go', sure);
      put(o.go, sure ? tr('Nyalakan') : tr('Tetap coba'));
      o.go.setAttribute('aria-label', o.go.textContent + ': ' + o.name.textContent);
      o.go.disabled = o.again.disabled = !!(w && w.sending);
      o.check.hidden = !fail;
      o.again.hidden = !canTry(d);
      if (box.children[i] !== o.li) box.insertBefore(o.li, box.children[i] || null);
    });
    $('#bnEmpty').hidden = st.pcs.length > 0;
    $('#bnGuard').hidden = !st.pcs.some((d) => !d.online && !d.why && !d.relays.length);
  }

  // ---------- menyalakan ----------
  function wake(id) {
    const d = st.pcs.find((x) => x.id === id), seen = viaNames(d.relays), o = rows.get(id);
    wakes.set(id, { sending: true, text: tr('Mengirim sinyal menyala…') });
    render();
    o.msg.focus({ preventScroll: true }); // tombolnya sebentar lagi hilang
    return inTurn(async () => {
      const r = await api('nyala', { id });
      if (r.status === 401) { ended(r); return; }
      const till = Date.now() + ERR_SHOW;
      if (!r.ok) wakes.set(id, { till, text: r.status ? r.error : tr('Perintahnya belum pasti sampai di hub. Coba lagi.') });
      else if (!r.relayed) {
        wakes.set(id, { till, text: seen ? tr('{names} tidak memastikan sudah mengirim sinyalnya, mungkin baru saja mati. Coba lagi sebentar lagi.', { names: seen })
          : tr('Sinyal menyala tidak terkirim, karena tidak ada penjaga yang bisa mengirimnya.') });
      } else wakes.set(id, { at: Date.now(), text: sentText(d.name || d.id, r) });
      keep();
      render();
      await load();
    });
  }
  // Yang memastikan disebut namanya; PC versi lama tidak bisa memastikan, jadi hanya jumlahnya (n).
  function sentText(name, r) {
    const via = viaNames(r.relays), n = r.relayed - r.relays.length;
    if (r.net === 'same' && via) return tr('Sinyal menyala dikirim ke {name} lewat {via}.', { name, via });
    return (via && n ? tr('Sinyal dikirim lewat {via} dan lewat {n} PC lain yang masih versi lama.', { via, n }) : via ? tr('Sinyal dikirim lewat {via}.', { via })
      : tr('Sinyal dikirim lewat {n} PC lain yang masih versi lama.', { n })) + ' ' + tr('Belum pasti ada yang satu jaringan dengan {name}.', { name });
  }

  // ---------- melupakan ----------
  async function forget() {
    $('#bnAskGo').disabled = true;
    const r = await api('lupa', {});
    $('#bnAskGo').disabled = false;
    if (r.ok) { show('pair'); say(tr('HP ini sudah dilupakan dan tidak bisa menyalakan PC lagi.')); }
    else if (r.status === 401) ended(r);
    else {
      ask(false);
      say(r.status ? tr('HP ini belum dilupakan. {sebab}', { sebab: r.error }) : tr('HP ini belum pasti dilupakan: hub tidak bisa dihubungi. Periksa sambungan internet perangkat ini.'),
        'bad', () => inTurn(forget), 'list', tr('Lupakan'));
      $('#bnRetry').focus();
      st.next = Date.now() + POLL;
    }
  }

  // ---------- isi tetap dan tombol ----------
  document.title = tr('Nyalakan PC') + ' · FarGrip';
  $('#bnTitle').textContent = tr('Nyalakan PC dari mana saja.');
  $('#bnSub').textContent = tr('Halaman ini hanya bisa menyalakan PC di akunmu, tidak bisa membukanya, dan tidak pernah meminta password.');
  $('#bnWait').textContent = tr('Memuat…');
  $('#bnPairHead').textContent = tr('Pasangkan HP atau browser ini');
  $('#bnSteps').append(
    el('li', '', tr('Di PC yang masuk akun, buka aplikasi FarGrip, lalu Pengaturan › Umum › HP dan penjaga › Tambah. Tautannya berlaku 10 menit dan hanya bisa dipakai sekali.')),
    el('li', '', tr('Pindai kode QR-nya dengan kamera HP, buka tautannya di browser ini, atau tempel tautannya di bawah.')));
  $('#bnLinkLabel').textContent = tr('Tautan dari aplikasi FarGrip');
  $('#bnPairGo').textContent = tr('Pasangkan');
  $('#bnIcon').textContent = tr('Membuka halaman ini dari ikon di Layar Utama iPhone? Ikon itu dipasangkan sendiri, terpisah dari Safari: buat tautan baru, salin, lalu tempel di atas.');
  $('#bnListHead').textContent = tr('PC di akunmu');
  $('#bnEmpty').textContent = tr('Belum ada PC yang bisa dinyalakan. Di PC tujuan, nyalakan "Izinkan menyalakan PC ini dari jauh" di Pengaturan › Umum selagi PC itu masuk akun.');
  $('#bnGuard').textContent = tr('Penjaga = PC FarGrip lain di akunmu yang sedang menyala di jaringan yang sama, dengan "Bantu menyalakan PC lain" aktif di Pengaturan › Umum, atau perangkat yang dipasangkan sebagai penjaga. Nyalakan satu dulu di sana.');
  $('#bnForget').textContent = tr('Lupakan HP ini');
  $('#bnAskText').textContent = tr('Lupakan HP ini? HP atau browser ini tidak bisa menyalakan PC lagi sampai dipasangkan ulang dengan tautan baru.');
  $('#bnAskGo').textContent = tr('Lupakan');
  $('#bnAskNo').textContent = tr('Batal');

  $('#bnRetry').onclick = () => { const f = st.retry; say(''); if (f) f(); };
  $('#bnForm').onsubmit = (e) => {
    e.preventDefault();
    const text = $('#bnLink').value;
    $('#bnLink').value = ''; // kodenya tidak tinggal di kolom yang bisa diingat browser
    usePairLink(text);
  };
  $('#bnForget').onclick = () => { ask(true); $('#bnAskNo').focus(); };
  $('#bnAskNo').onclick = () => { ask(false); $('#bnForget').focus(); };
  $('#bnAskGo').onclick = () => inTurn(forget);
  document.querySelectorAll('[data-lang]').forEach((b) => {
    const cur = b.dataset.lang === bdLang.lang;
    b.setAttribute('aria-pressed', String(cur));
    b.onclick = () => {
      const kept = bdLang.set(b.dataset.lang);
      if (cur) return;
      if (kept) location.reload(); else say(tr('Pilihan bahasa tidak bisa disimpan di browser ini'), 'bad');
    };
  });

  // ---------- jalan ----------
  const refresh = () => { if (!busy && !document.hidden) inTurn(() => load(st.view === 'pair')); };
  window.addEventListener('hashchange', takeHash); // tautan lain dibuka di tab yang sama: halamannya tidak dimuat ulang
  window.addEventListener('online', refresh);
  document.addEventListener('visibilitychange', refresh);
  setInterval(() => {
    const now = Date.now();
    for (const [id, w] of [...wakes]) if (w.on && now - w.on > WAKE_SHOW) { wakes.delete(id); render(); }
    for (const d of st.pcs) if (rows.has(d.id)) renderState(d, rows.get(d.id));
    if (st.view !== 'pair' && now >= st.next) refresh();
  }, 1000);
  recall();
  if (!takeHash()) inTurn(load);
})();

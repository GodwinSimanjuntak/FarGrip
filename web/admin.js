'use strict';
// Halaman admin hub (/admin): laporan bug / saran dan ringkasan data diagnostik dari aplikasi FarGrip.
// Masuk memakai akun hub yang terdaftar di -admin. Semua teks dari laporan dipasang sebagai teks (textContent), tidak
// pernah sebagai HTML: isinya ditulis siapa saja yang mengirim laporan.
(() => {
  const $ = (s, r = document) => r.querySelector(s);
  const $$ = (s, r = document) => [...r.querySelectorAll(s)];
  const el = (tag, cls, text) => {
    const e = document.createElement(tag);
    if (cls) e.className = cls;
    if (text != null) e.textContent = text;
    return e;
  };
  const TOK = 'bd.admin.tok'; // sessionStorage: hanya tab ini, hilang saat tab ditutup
  const st = { tok: '', email: '', reports: [], sel: '', filter: 'open', q: '', days: 7, diag: null, blobs: [], tab: 'laporan' };
  try { st.tok = sessionStorage.getItem(TOK) || ''; } catch { /* penyimpanan diblokir */ }

  // ---------- API ----------
  async function api(path, opts = {}) {
    const headers = {};
    if (st.tok) headers.Authorization = 'Bearer ' + st.tok;
    let body;
    if (opts.body !== undefined) {
      body = JSON.stringify(opts.body);
      headers['Content-Type'] = 'application/json';
    }
    const r = await fetch(path, { method: opts.method || (body ? 'POST' : 'GET'), headers, body, cache: 'no-store' });
    if (opts.raw) return r;
    let j = null;
    try { j = await r.json(); } catch { /* bukan JSON */ }
    if (!r.ok) {
      const err = new Error((j && j.error) || 'Hub menjawab ' + r.status);
      err.status = r.status;
      if (r.status === 401 && st.tok) signedOut('Sesi berakhir, silakan masuk lagi.');
      throw err;
    }
    return j;
  }

  // ---------- format ----------
  const nf = new Intl.NumberFormat('id-ID');
  const fmtN = (n) => nf.format(Math.round(n || 0));
  const fmtTime = (unix) => new Date(unix * 1000).toLocaleString('id-ID', { day: 'numeric', month: 'short', year: 'numeric', hour: '2-digit', minute: '2-digit' });
  function ago(unix) {
    const s = Math.max(0, Date.now() / 1000 - unix);
    if (s < 60) return 'baru saja';
    if (s < 3600) return Math.floor(s / 60) + ' menit lalu';
    if (s < 86400) return Math.floor(s / 3600) + ' jam lalu';
    if (s < 2 * 86400) return 'kemarin';
    if (s < 30 * 86400) return Math.floor(s / 86400) + ' hari lalu';
    return new Date(unix * 1000).toLocaleDateString('id-ID', { day: 'numeric', month: 'short', year: 'numeric' });
  }
  const dayLabel = (day, year) => new Date(day + 'T00:00:00Z').toLocaleDateString('id-ID', { day: 'numeric', month: 'short', timeZone: 'UTC', ...(year ? { year: 'numeric' } : {}) });
  function fmtDur(sec) {
    sec = Math.round(sec || 0);
    if (sec < 60) return sec + ' dtk';
    if (sec < 3600) return Math.round(sec / 60) + ' mnt';
    return (sec / 3600).toFixed(1).replace('.', ',') + ' jam';
  }
  const fmtKbps = (k) => (k >= 1000 ? (k / 1000).toFixed(1).replace('.', ',') + ' Mbps' : Math.round(k) + ' kbps');
  const KIND = { bug: 'Bug', saran: 'Saran' };
  const chip = (cls, text) => el('span', 'ad-chip ' + cls, text);

  // ---------- masuk / keluar ----------
  function show(view) {
    const signed = view !== 'login';
    $('#adLogin').hidden = signed;
    $('#adTabs').hidden = !signed;
    $('#adWho').hidden = !signed;
    $('#vLaporan').hidden = view !== 'laporan';
    $('#vDiagnostik').hidden = view !== 'diagnostik';
    $$('#adTabs .ad-tab').forEach((b) => b.classList.toggle('on', b.dataset.tab === view));
  }
  function signedOut(msg) {
    st.tok = '';
    try { sessionStorage.removeItem(TOK); } catch { /* */ }
    clearBlobs();
    show('login');
    $('#adLoginErr').textContent = msg || '';
    $('#adPw').value = '';
  }
  // seperti aplikasi (acctHub): password akun hanya lewat HTTPS, kecuali localhost dan Tailscale (100.64.0.0/10)
  function secureOrigin() {
    if (location.protocol === 'https:') return true;
    const h = location.hostname.replace(/^\[|\]$/g, '');
    if (h === 'localhost' || h === '::1' || /^127\./.test(h)) return true;
    const m = /^100\.(\d+)\.\d+\.\d+$/.exec(h);
    return !!m && +m[1] >= 64 && +m[1] <= 127;
  }
  async function start() {
    if (!secureOrigin()) {
      show('login');
      $('#adLoginErr').textContent = 'Halaman admin hanya bisa dibuka lewat HTTPS (atau Tailscale), supaya password akun tidak terkirim polos.';
      for (const e of $$('#adLoginForm input, #adLoginForm button')) e.disabled = true;
      return;
    }
    if (!st.tok) { show('login'); return; }
    try {
      const me = await api('/api/admin/me');
      st.email = me.email;
      $('#adWhoEmail').textContent = me.email;
      go(location.hash === '#diagnostik' ? 'diagnostik' : 'laporan');
    } catch (e) {
      if (e.status !== 401) signedOut(e.message);
    }
  }
  $('#adLoginForm').addEventListener('submit', async (ev) => {
    ev.preventDefault();
    const email = $('#adEmail').value.trim(), pw = $('#adPw').value;
    const err = $('#adLoginErr'), btn = $('#adLoginGo');
    if (!email || !pw) { err.textContent = 'Isi email dan password.'; return; }
    err.textContent = '';
    btn.disabled = true;
    btn.textContent = 'Memeriksa…';
    try {
      const auth = await BDAcctAuth.auth(email, pw);
      const r = await api('/api/account/login', { body: { email, password: auth } });
      st.tok = r.token;
      try {
        const me = await api('/api/admin/me');
        st.email = me.email;
      } catch (e) {
        // bukan admin: token yang baru dibuat langsung dicabut lagi
        await api('/api/account/logout', { method: 'POST' }).catch(() => {});
        st.tok = '';
        throw e;
      }
      try { sessionStorage.setItem(TOK, st.tok); } catch { /* */ }
      $('#adPw').value = '';
      $('#adWhoEmail').textContent = st.email;
      go(location.hash === '#diagnostik' ? 'diagnostik' : 'laporan');
    } catch (e) {
      err.textContent = e.message || 'Gagal masuk';
    } finally {
      btn.disabled = false;
      btn.textContent = 'Masuk';
    }
  });
  $('#adLogout').onclick = async () => {
    await api('/api/account/logout', { method: 'POST' }).catch(() => {});
    signedOut('');
  };
  function go(tab) {
    st.tab = tab;
    show(tab);
    history.replaceState(null, '', '#' + tab);
    if (tab === 'laporan') loadReports();
    else loadDiag();
  }
  $$('#adTabs .ad-tab').forEach((b) => { b.onclick = () => go(b.dataset.tab); });

  // ---------- laporan ----------
  function clearBlobs() {
    st.blobs.forEach((u) => URL.revokeObjectURL(u));
    st.blobs = [];
  }
  const matches = (r) => {
    if (st.filter === 'open' && r.done) return false;
    if ((st.filter === 'bug' || st.filter === 'saran') && r.kind !== st.filter) return false;
    const q = st.q.trim().toLowerCase();
    return !q || [r.ref, r.head, r.version].some((x) => (x || '').toLowerCase().includes(q));
  };
  async function loadReports() {
    try {
      st.reports = (await api('/api/admin/reports')) || [];
    } catch (e) {
      if (e.status !== 401) $('#adList').replaceChildren(el('p', 'ad-err', e.message));
      return;
    }
    renderList();
    if (st.sel && !st.reports.some((r) => r.ref === st.sel)) {
      st.sel = '';
      $('#adDetail').replaceChildren(el('p', 'ad-empty', 'Pilih laporan di sebelah kiri.'));
    }
  }
  function renderList() {
    const counts = { open: 0, bug: 0, saran: 0, all: st.reports.length };
    for (const r of st.reports) {
      if (!r.done) counts.open++;
      counts[r.kind] = (counts[r.kind] || 0) + 1;
    }
    $$('#adFilter button').forEach((b) => {
      b.classList.toggle('on', b.dataset.f === st.filter);
      b.querySelector('span').textContent = counts[b.dataset.f] ? fmtN(counts[b.dataset.f]) : '';
    });
    const badge = $('#adOpenCount');
    badge.hidden = !counts.open;
    badge.textContent = fmtN(counts.open);
    const box = $('#adList');
    box.textContent = '';
    const items = st.reports.filter(matches);
    if (!items.length) {
      box.append(el('p', 'ad-empty', st.reports.length ? 'Tidak ada laporan yang cocok.' : 'Belum ada laporan.'));
      return;
    }
    for (const r of items) {
      const b = el('button', 'ad-item' + (r.ref === st.sel ? ' sel' : '') + (r.done ? ' done' : ''));
      b.type = 'button';
      b.dataset.ref = r.ref;
      const top = el('div', 'ad-item-top');
      top.append(chip(r.kind, KIND[r.kind] || r.kind), el('span', 'ad-ref', r.ref), el('span', 'ad-time', ago(r.at)));
      const meta = el('div', 'ad-meta');
      if (r.version) meta.append(el('span', null, 'Versi ' + r.version));
      if (r.images) meta.append(el('span', null, r.images + ' gambar'));
      if (r.hasLog) meta.append(el('span', null, 'Ada log'));
      if (r.done) meta.append(el('span', null, 'Selesai'));
      b.append(top, el('div', 'ad-head', r.head || '(kosong)'), meta);
      b.onclick = () => openReport(r.ref);
      box.append(b);
    }
  }
  $$('#adFilter button').forEach((b) => { b.onclick = () => { st.filter = b.dataset.f; renderList(); }; });
  $('#adSearch').addEventListener('input', (e) => { st.q = e.target.value; renderList(); });
  $('#adReload').onclick = () => { loadReports(); if (st.sel) openReport(st.sel); };

  async function openReport(ref) {
    st.sel = ref;
    renderList();
    $('#adSplit').classList.add('reading');
    const d = $('#adDetail');
    d.classList.add('loading');
    let r;
    try {
      r = await api('/api/admin/report?ref=' + encodeURIComponent(ref));
    } catch (e) {
      d.classList.remove('loading');
      if (e.status !== 401) d.replaceChildren(el('p', 'ad-err', e.message));
      return;
    }
    if (st.sel !== ref) return; // sudah pindah ke laporan lain
    clearBlobs();
    d.classList.remove('loading');
    d.textContent = '';
    const head = el('div', 'ad-d-head');
    const back = el('button', 'btn sm ad-back', '← Semua laporan');
    back.type = 'button';
    back.onclick = () => { $('#adSplit').classList.remove('reading'); };
    head.append(back, chip(r.kind, KIND[r.kind] || r.kind), el('span', 'ad-ref', r.ref), el('span', 'ad-d-time', fmtTime(r.at)));
    if (r.done) head.append(chip('done', 'Selesai'));
    const acts = el('div', 'ad-d-acts');
    const doneBtn = el('button', 'btn sm', r.done ? 'Buka lagi' : 'Tandai selesai');
    doneBtn.type = 'button';
    doneBtn.onclick = async () => {
      doneBtn.disabled = true;
      try {
        await api('/api/admin/report', { body: { ref, done: !r.done } });
        await loadReports();
        openReport(ref);
      } catch (e) { if (e.status !== 401) alert(e.message); doneBtn.disabled = false; }
    };
    const delBtn = el('button', 'btn sm ad-danger', 'Hapus');
    delBtn.type = 'button';
    delBtn.onclick = async () => {
      if (!confirm('Hapus laporan ' + ref + ' beserta gambar dan log-nya? Tidak bisa dibatalkan.')) return;
      try {
        await api('/api/admin/report', { body: { ref, delete: true } });
        st.sel = '';
        clearBlobs();
        $('#adSplit').classList.remove('reading');
        d.replaceChildren(el('p', 'ad-empty', 'Laporan dihapus.'));
        loadReports();
      } catch (e) { if (e.status !== 401) alert(e.message); }
    };
    acts.append(doneBtn, delBtn);
    head.append(acts);
    d.append(head, el('div', 'ad-text', r.text));
    if (r.contact) {
      d.append(el('div', 'ad-sec', 'Kontak'));
      d.append(el('div', 'ad-text', r.contact));
    }
    if (r.images) {
      d.append(el('div', 'ad-sec', 'Gambar'));
      const imgs = el('div', 'ad-imgs');
      d.append(imgs);
      for (let n = 0; n < r.images; n++) {
        const a = el('a');
        a.target = '_blank';
        a.rel = 'noopener';
        const img = el('img');
        img.alt = 'Lampiran ' + (n + 1);
        img.draggable = false;
        a.append(img);
        imgs.append(a);
        api('/api/admin/report/img?ref=' + encodeURIComponent(ref) + '&n=' + n, { raw: true })
          .then((res) => (res.ok ? res.blob() : null))
          .then((blob) => {
            if (!blob || st.sel !== ref) return;
            const u = URL.createObjectURL(blob);
            st.blobs.push(u);
            img.src = u;
            a.href = u;
          }).catch(() => {});
      }
    }
    const sys = r.sys || {};
    const keys = Object.keys(sys).sort();
    if (keys.length) {
      d.append(el('div', 'ad-sec', 'Info sistem'));
      const dl = el('dl', 'ad-kv');
      for (const k of keys) dl.append(el('dt', null, k), el('dd', null, sys[k]));
      d.append(dl);
    }
    if (r.log) {
      d.append(el('div', 'ad-sec', 'Log aplikasi'));
      const det = el('details');
      det.append(el('summary', null, 'Tampilkan log (' + fmtN(Math.ceil(r.log.length / 1024)) + ' KB)'), el('pre', 'ad-log', r.log));
      const dlb = el('button', 'btn sm', 'Unduh log');
      dlb.type = 'button';
      dlb.onclick = () => {
        const u = URL.createObjectURL(new Blob([r.log], { type: 'text/plain;charset=utf-8' }));
        const a = el('a');
        a.href = u;
        a.download = ref + '.log';
        a.click();
        setTimeout(() => URL.revokeObjectURL(u), 5000);
      };
      const la = el('div', 'ad-log-acts');
      la.append(dlb);
      det.append(la);
      d.append(det);
    }
  }

  // ---------- diagnostik ----------
  $$('#adRange button').forEach((b) => {
    b.onclick = () => {
      st.days = +b.dataset.d;
      $$('#adRange button').forEach((x) => x.classList.toggle('on', x === b));
      loadDiag();
    };
  });
  async function loadDiag() {
    const root = $('#adDiag');
    root.classList.add('busy'); // data lama tetap tampil (lebih pudar) selama memuat
    $('#adDiagErr').textContent = '';
    try {
      st.diag = await api('/api/admin/diag?days=' + st.days);
      renderDiag();
    } catch (e) {
      if (e.status !== 401) $('#adDiagErr').textContent = e.message;
    } finally {
      root.classList.remove('busy');
    }
  }
  // sumbu Y: langkah bulat (1, 2, 5, 10, 20, 50, ...), paling banyak 5 selang, puncak sedekat mungkin di atas nilai terbesar
  function niceAxis(v) {
    if (v <= 0) return { max: 4, step: 1 };
    for (let p = 1; ; p *= 10) {
      for (const m of [1, 2, 5]) {
        const step = m * p, n = Math.ceil(v / step);
        if (n <= 5) return { max: Math.max(n, 2) * step, step };
      }
    }
  }
  const tip = $('#adTip');
  function showTip(target, lines) {
    tip.textContent = '';
    tip.append(el('strong', null, lines[0]));
    for (const l of lines.slice(1)) tip.append(el('div', null, l));
    tip.hidden = false;
    const r = target.getBoundingClientRect(), tw = tip.offsetWidth, th = tip.offsetHeight;
    let x = r.left + r.width / 2 - tw / 2, y = r.top - th - 8;
    x = Math.max(8, Math.min(x, innerWidth - tw - 8));
    if (y < 8) y = r.bottom + 8;
    tip.style.left = x + 'px';
    tip.style.top = y + 'px';
  }
  const hideTip = () => { tip.hidden = true; };
  function renderDaily(daily) {
    const box = $('#adDaily');
    box.textContent = '';
    const { max, step } = niceAxis(Math.max(0, ...daily.map((d) => d.installs)));
    const yax = el('div', 'ad-yax'), plot = el('div', 'ad-plot'), cols = el('div', 'ad-cols'), xax = el('div', 'ad-xax');
    for (let v = 0; v <= max; v += step) {
      const pct = (v / max) * 100;
      const lab = el('span', null, fmtN(v));
      lab.style.bottom = pct + '%';
      yax.append(lab);
      if (v > 0) {
        const g = el('div', 'ad-grid-line');
        g.style.bottom = pct + '%';
        plot.append(g);
      }
    }
    const every = daily.length <= 7 ? 1 : daily.length <= 31 ? 7 : 15;
    daily.forEach((d, i) => {
      const c = el('button', 'ad-col' + (d.installs ? '' : ' zero'));
      c.type = 'button';
      const label = dayLabel(d.day, true);
      c.setAttribute('aria-label', label + ': ' + fmtN(d.installs) + ' PC aktif');
      const bar = el('i');
      bar.style.height = (d.installs / max) * 100 + '%';
      c.append(bar);
      const lines = [fmtN(d.installs) + ' PC aktif', label, fmtN(d.crashes) + ' crash · ' + fmtN(d.fails) + ' gagal · ' + fmtN(d.sessions) + ' sesi'];
      c.addEventListener('pointerenter', () => showTip(c, lines));
      c.addEventListener('pointerleave', hideTip);
      c.addEventListener('focus', () => showTip(c, lines));
      c.addEventListener('blur', hideTip);
      cols.append(c);
      if (i % every === 0 || i === daily.length - 1) {
        if (i === daily.length - 1 && i % every !== 0 && i % every < every / 2) return; // terlalu dekat label sebelumnya
        const x = el('span', null, dayLabel(d.day));
        x.style.left = ((i + 0.5) / daily.length) * 100 + '%';
        xax.append(x);
      }
    });
    plot.append(cols);
    box.append(yax, plot, xax);
    const tb = $('#adDailyTable');
    tb.textContent = '';
    const hr = el('tr');
    ['Tanggal', 'PC aktif', 'Crash', 'Sambungan gagal', 'Sesi'].forEach((h) => hr.append(el('th', null, h)));
    tb.append(hr);
    for (const d of [...daily].reverse()) {
      const tr = el('tr');
      tr.append(el('td', null, dayLabel(d.day, true)), el('td', null, fmtN(d.installs)), el('td', null, fmtN(d.crashes)), el('td', null, fmtN(d.fails)), el('td', null, fmtN(d.sessions)));
      tb.append(tr);
    }
  }
  function renderMeters(box, rows, empty, name = (r) => r.k) {
    box.textContent = '';
    if (!rows.length) { box.append(el('p', 'ad-empty', empty)); return; }
    const m = el('div', 'ad-meters'), max = Math.max(...rows.map((r) => r.n));
    for (const r of rows.slice(0, 12)) {
      const bar = el('div', 'bar'), fill = el('i');
      fill.style.width = (r.n / max) * 100 + '%';
      bar.append(fill);
      const nm = el('span', 'nm', name(r));
      nm.title = name(r);
      m.append(nm, bar, el('span', 'n', fmtN(r.n)));
    }
    box.append(m);
  }
  function renderGroups(box, groups, empty) {
    box.textContent = '';
    if (!groups.length) { box.append(el('p', 'ad-empty', empty)); return; }
    const list = el('div', 'ad-groups');
    for (const g of groups) {
      const it = el('div', 'ad-group');
      const sig = el('div', 'ad-group-sig');
      sig.append(el('b', null, fmtN(g.n) + '×'), el('code', null, g.sig));
      const meta = el('div', 'ad-meta');
      meta.append(el('span', null, fmtN(g.installs) + ' PC'));
      if (g.versions && g.versions.length) meta.append(el('span', null, 'Versi ' + g.versions.join(', ')));
      if (g.where) meta.append(el('span', null, g.where));
      if (g.last) meta.append(el('span', null, 'Terakhir ' + ago(g.last)));
      it.append(sig, meta);
      if (g.example) {
        const det = el('details');
        det.append(el('summary', null, 'Contoh'), el('pre', 'ad-stack', g.example));
        it.append(det);
      }
      list.append(it);
    }
    box.append(list);
  }
  function renderDiag() {
    const s = st.diag;
    const sum = (k) => s.daily.reduce((a, d) => a + (d[k] || 0), 0);
    $('#tInstalls').textContent = fmtN(s.installs);
    $('#tCrashes').textContent = fmtN(sum('crashes'));
    $('#tFails').textContent = fmtN(sum('fails'));
    $('#tSessions').textContent = fmtN(sum('sessions'));
    renderDaily(s.daily);
    renderGroups($('#adCrashes'), s.crashes || [], 'Tidak ada crash.');
    renderGroups($('#adJs'), s.jsErrors || [], 'Tidak ada galat tampilan.');
    renderMeters($('#adFails'), s.fails || [], 'Tidak ada sambungan gagal.');
    renderMeters($('#adVersions'), s.versions || [], 'Belum ada data.', (r) => (r.k ? 'Versi ' + r.k : 'Versi ?'));
    const t = $('#adSessions');
    t.textContent = '';
    if (!(s.sessions || []).length) {
      const tr = el('tr'), td = el('td', 'ad-empty', 'Belum ada sesi.');
      td.colSpan = 6;
      tr.append(td);
      t.append(tr);
      return;
    }
    const hr = el('tr');
    ['Jalur', 'Sesi', 'Durasi', 'RTT', 'FPS', 'Bitrate'].forEach((h) => hr.append(el('th', null, h)));
    t.append(hr);
    for (const p of s.sessions) {
      const tr = el('tr');
      tr.append(el('td', null, p.via), el('td', null, fmtN(p.n)), el('td', null, fmtDur(p.durMed)), el('td', null, Math.round(p.rttMed) + ' ms'),
        el('td', null, Math.round(p.fpsMed) + ''), el('td', null, fmtKbps(p.kbpsMed)));
      t.append(tr);
    }
  }

  window.addEventListener('focus', () => { if (st.tok && st.tab === 'laporan' && !$('#vLaporan').hidden) loadReports(); });
  start();
})();

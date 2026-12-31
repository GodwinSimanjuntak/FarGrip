'use strict';
// FarGrip untuk Android (android/): halaman hub yang sama di WebView aplikasinya, hanya untuk mengendalikan. Yang tidak bisa dilakukan
// WebView sendiri dikerjakan jembatannya, DROID (window.FarGripAndroid, dari MainActivity.java). Di browser dan aplikasi Windows berkas
// ini tidak melakukan apa-apa.
(function () {
  if (!DROID) return;
  const ses = $('#session');

  // ---------- clipboard ----------
  // WebView menolak navigator.clipboard. Tanpa write(), gambar dari PC itu disimpan sebagai file (saveImage).
  Object.defineProperty(navigator, 'clipboard', {
    configurable: true,
    value: { writeText: async (t) => { DROID.setClip(String(t)); }, readText: async () => DROID.clip() },
  });

  // ---------- simpan file ----------
  // <a download> ke alamat blob: isinya diserahkan sepotong demi sepotong, lalu masuk ke folder Download HP ini
  const PIECE = 384 * 1024; // kelipatan 3: potongan base64-nya bisa disambung
  const b64 = (blob) => new Promise((ok, bad) => {
    const r = new FileReader();
    r.onload = () => ok(r.result.slice(r.result.indexOf(',') + 1));
    r.onerror = () => bad(r.error);
    r.readAsDataURL(blob);
  });
  async function save(url, name) {
    let id = '';
    if (!DROID.canSave() && !await new Promise((ok) => { window.droidMay = ok; DROID.askSave(); })) { // Android 9 ke bawah: izin penyimpanan
      toast(tr('{name} belum disimpan. Izinkan FarGrip memakai penyimpanan di Setelan HP › Aplikasi › FarGrip › Izin.', { name }), null, null, 8000);
      return;
    }
    try {
      const blob = await (await fetch(url)).blob();
      id = DROID.begin(name, blob.type || 'application/octet-stream');
      for (let at = 0; id && at < blob.size; at += PIECE) {
        if (!DROID.chunk(id, await b64(blob.slice(at, at + PIECE)))) { id = ''; break; }
      }
      if (!id || !DROID.end(id)) throw new Error('jembatan menolak'); // i18n-ok: tidak pernah tampil
      toast(tr('{name} tersimpan di folder Download', { name }), tr('Buka'), () => DROID.view(id), 8000);
    } catch {
      if (id) DROID.fail(id);
      toast(tr('{name} tidak bisa disimpan. Periksa ruang kosong di HP ini.', { name }), null, null, 8000);
    }
  }
  const mine = (a) => a && a.hasAttribute('download') && /^(blob|data):/.test(a.href);
  const plain = HTMLAnchorElement.prototype.click;
  HTMLAnchorElement.prototype.click = function () { if (mine(this)) save(this.href, this.download || 'fargrip'); else plain.call(this); }; // i18n-ok: nama file
  document.addEventListener('click', (e) => {
    const a = e.target.closest && e.target.closest('a[download]');
    if (mine(a)) { e.preventDefault(); save(a.href, a.download || 'fargrip'); } // i18n-ok: nama file
  }, true);

  // ---------- jendela HP ----------
  // Selama sesi: selayar penuh, mendatar seperti layar PC-nya (bisa dimatikan), dan layar HP-nya tidak mati
  const wide = () => localStorage.getItem('bd.landscape') !== '0';
  // Gambar PC-nya selalu H.264, dan WebView di sebagian HP dan emulator tidak bisa memutarnya: disebutkan, bukan layar hitam saja
  const plays = () => { try { return RTCRtpReceiver.getCapabilities('video').codecs.some((c) => /h264/i.test(c.mimeType)); } catch { return true; } }; // i18n-ok: nama codec
  let told = '';
  function sync() {
    const on = !ses.hidden, first = on && !told.startsWith('true'), name = on ? $('#hostName').textContent.replace(/^…$/, '') : '';
    if (told === on + name) return;
    told = on + name;
    DROID.session(on, name);
    if (on) DROID.landscape(wide());
    bars();
    if (first && !plays()) {
      console.warn('WebView tanpa H.264'); // i18n-ok: catatan untuk laporan
      toast(tr('Gambar PC itu tidak bisa tampil: Android System WebView di HP ini tidak bisa memutar video H.264.'), null, null, 20000);
    }
  }
  window.droidNote = () => { told = ''; sync(); };
  function bars() { // warna bar status dan navigasi HP
    const on = !ses.hidden;
    DROID.bars(getComputedStyle(on ? ses : $('#titlebar')).backgroundColor, on || bdTheme.isDark());
  }
  new MutationObserver(sync).observe(ses, { attributes: true, attributeFilter: ['hidden'] });
  new MutationObserver(sync).observe($('#hostName'), { childList: true, characterData: true, subtree: true });
  bdTheme.onChange(() => setTimeout(bars, 50)); // sesudah warnanya berganti
  bars();
  $('#bLand').classList.toggle('on', wide());
  $('#bLand').onclick = () => {
    localStorage.setItem('bd.landscape', wide() ? '0' : '1');
    DROID.landscape(wide());
    $('#bLand').classList.toggle('on', wide());
  };

  // Pindah ke aplikasi lain sebentar tidak memutus sesinya. Yang lupa dibuka lagi diputus, supaya PC itu tidak terus terbuka dan kuota
  // HP-nya tidak terpakai; kiriman file ditunggu sampai selesai.
  const AWAY = 3 * 60000;
  let gone = 0;
  const leave = () => {
    if (!document.hidden || !S.connected) return;
    if (fileQ.busy || FM.busy || DL.on) { gone = setTimeout(leave, 20000); return; }
    endSession(tr('Sesi diputus karena FarGrip tidak dibuka lagi selama 3 menit'));
  };
  document.addEventListener('visibilitychange', () => { clearTimeout(gone); if (document.hidden && S.connected) gone = setTimeout(leave, AWAY); });

  // ---------- tombol Kembali ----------
  // Menutup yang paling atas. Di sesi: dua kali untuk memutus, supaya gestur dari tepi layar tidak memutusnya tanpa sengaja.
  // true = sudah ditangani; false = aplikasinya ke latar belakang
  let asked = 0;
  window.bdBack = () => {
    const esc = (on) => on.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true })); // i18n-ok: nama tombol
    if (bdFeedback.isOpen()) { bdFeedback.close(); return true; }
    if (ses.hidden) {
      if (!document.querySelector('.pop.show, .modal:not([hidden]):not(.page)')) return window.shell.back(); // form masuk dan Mulai Sesi: ke layar sambutan
      esc(document);
      return true;
    }
    if (FM.open) { fmClose(); return true; }
    if (!$('#lend').hidden) { $('#lendClose').click(); return true; }
    if (!$('#privPreview').hidden || !$('#secModal').hidden || !$('#ccMenu').hidden) { esc(document); return true; }
    if (!$('#modBar').hidden) { $('#kbd').blur(); modClear(); $('#modBar').hidden = true; return true; }
    if (Date.now() - asked < 3000) { asked = 0; endSession(''); return true; }
    asked = Date.now();
    toast(tr('Tekan Kembali sekali lagi untuk memutus remote'), null, null, 3000);
    return true;
  };

  // ---------- versi ----------
  // Halamannya ikut di dalam aplikasi, jadi langsung terbuka. Begitu hub menyajikan yang lebih baru, dan yang itu juga mengenal aplikasi
  // ini, pembukaan berikutnya memakai milik hub ("?hub" = langsung ke hub). 2.0.x = nomor lama, sebelum 0.3.0 (release.go).
  const old = (v) => v[0] === 2 && v[1] === 0;
  const newer = (a, b) => { const [x, y] = [a, b].map((v) => String(v).split('.').map(Number)); if (old(x) !== old(y)) return old(y); for (let i = 0; i < 3; i++) if (x[i] !== y[i]) return x[i] > y[i]; return false; };
  (async () => {
    const v = (await (await fetch('/api/version', { cache: 'no-store' })).json()).hub;
    if (!/^\d+\.\d+\.\d+$/.test(v)) return;
    DROID.useHub(newer(v, DROID.web()) && (await fetch('/droid.js?hub', { method: 'HEAD', cache: 'no-store' })).ok); // i18n-ok: alamat
  })().catch(() => { /* tanpa internet: tetap yang sekarang */ });

  $('#authKeep').checked = true; // HP sendiri: tidak masuk ulang tiap kali dibuka
})();

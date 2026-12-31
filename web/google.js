// Halaman /google di hub: browser baru kembali dari halaman Google, untuk aplikasi FarGrip di Windows atau Android (google.go). Di sini
// orangnya melihat akun mana yang dipakai dan untuk perangkat mana, mencocokkan kodenya, lalu menyetujuinya. Baru sesudah itu tiketnya
// diserahkan ke aplikasi di perangkat yang sama: 127.0.0.1 di Windows, fargrip:// di Android.
//
// Alamatnya /google#<permintaan>.<tiket>. Tiketnya langsung keluar dari alamat dan riwayat tab ini, dan tanpa rahasia yang ada di
// aplikasinya ia tidak berguna. Kata lain di belakang '#' datang dari aplikasinya sesudah tiketnya diterima.
'use strict';
(() => {
  const KEEP = 'bd.gg'; // selama tab ini terbuka: halamannya dimuat ulang saat berganti bahasa
  const $ = (s) => document.querySelector(s);
  const put = (s, text) => { const e = $(s); e.textContent = text || ''; e.hidden = !text; };
  function say(title, sub) {
    document.title = title + ' · FarGrip';
    $('#ggTitle').textContent = title;
    $('#ggSub').textContent = sub || '';
  }
  // tombol: [tulisan, alamat]; yang kosong tidak tampil
  function buttons(go, other) {
    for (const [s, b] of [['#ggGo', go], ['#ggOther', other]]) { put(s, b && b[0]); if (b) $(s).href = b[1]; }
    $('#ggSlip').hidden = !go && !other;
  }
  const ENDS = {
    selesai: () => say(tr('Selesai'), tr('Kembali ke FarGrip. Halaman ini boleh ditutup.')),
    lanjut: () => say(tr('Satu langkah lagi'), tr('Kembali ke FarGrip untuk melanjutkan. Halaman ini boleh ditutup.')),
    gagal: () => say(tr('Belum berhasil'), tr('Kembali ke FarGrip: sebabnya tertulis di sana. Halaman ini boleh ditutup.')),
    habis: () => say(tr('Permintaan ini sudah berakhir'), tr('Sudah dipakai, atau terlalu lama ditinggalkan. Mulai lagi dari tombol Google di FarGrip.')),
  };
  function end(name) {
    sessionStorage.removeItem(KEEP);
    if (name === 'habis' && sessionStorage.getItem('bd.gleft')) { location.replace('/login#google-habis'); return; } // tab situs ini sendiri: formnya ada di sana (webhub.js)
    ENDS[name]();
    buttons();
  }

  async function open(flow, ticket) {
    say(tr('Memeriksa…'));
    let r, v;
    try {
      r = await fetch('/api/account/google/look', { method: 'POST', cache: 'no-store', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ flow, ticket }) }); // i18n-ok: header HTTP
      v = await r.json();
    } catch {
      say(tr('Hub tidak bisa dihubungi'), tr('Periksa sambungan internet perangkat ini, lalu muat ulang halaman ini.'));
      return;
    }
    if (!r.ok) { if (r.status === 429) say(tr('Tunggu sebentar'), trHost(v.error)); else end('habis'); return; }
    const again = '/google/' + flow;
    if (v.why) { // dibatalkan, atau Google tidak bisa memastikannya
      say(tr('Belum masuk'), trHost(v.error));
      buttons([tr('Coba lagi'), again], [tr('Kembali ke FarGrip'), v.back]);
      return;
    }
    say(v.sure ? tr('Pastikan ini kamu') : tr('Masuk ke FarGrip?'), v.sure ? tr('FarGrip di perangkat ini ingin mengubah akunmu.') : tr('FarGrip di perangkat ini akan masuk dengan akun Google ini.'));
    put('#ggMailLab', tr('Akun Google')); put('#ggMail', v.email);
    put('#ggNameLab', tr('Perangkat')); put('#ggName', v.name || (v.app === 'droid' ? 'Android' : 'Windows')); // i18n-ok: nama sistemnya
    put('#ggCodeLab', tr('Kode')); put('#ggCode', v.code);
    $('#ggFacts').hidden = false;
    put('#ggWarn', tr('Kodenya harus sama dengan yang tampil di FarGrip di depanmu. Kalau berbeda, atau kamu tidak sedang masuk ke FarGrip, tutup halaman ini.'));
    buttons([tr('Lanjutkan ke FarGrip'), v.back], [tr('Pakai akun Google lain'), again]);
    if (v.app === 'droid') $('#ggGo').onclick = () => { $('#ggSub').textContent = tr('Kalau FarGrip tidak terbuka sendiri, tekan tombolnya sekali lagi.'); };
  }

  document.querySelectorAll('[data-lang]').forEach((b) => {
    const cur = b.dataset.lang === bdLang.lang;
    b.setAttribute('aria-pressed', String(cur));
    b.onclick = () => { if (!cur && bdLang.set(b.dataset.lang)) location.reload(); };
  });

  const text = location.hash.slice(1), m = /^([0-9a-f]{32})\.([0-9a-f]{64})$/.exec(text);
  if (m) {
    history.replaceState(null, '', location.pathname + location.search);
    sessionStorage.setItem(KEEP, text);
    open(m[1], m[2]);
  } else if (Object.prototype.hasOwnProperty.call(ENDS, text)) end(text);
  else {
    const kept = (sessionStorage.getItem(KEEP) || '').split('.');
    if (kept[1]) open(kept[0], kept[1]); else end('habis');
  }
})();

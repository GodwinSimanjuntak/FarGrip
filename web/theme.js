// Tema tampilan dasbor, dialog, dan halaman browser: 'light' / 'dark' di localStorage "bd.theme"; kosong = ikuti
// perangkat (tema aplikasi Windows, atau tema HP / browser). Dimuat di <head>, sebelum halaman digambar, supaya
// dasbor gelap tidak sempat tampil putih dulu. Jendela sesi remote selalu gelap; yang ikut tema di sana hanya dialognya.
(function () {
  const KEY = 'bd.theme';
  const mq = window.matchMedia('(prefers-color-scheme: dark)');
  const subs = [];
  function pref() {
    let v = '';
    try { v = localStorage.getItem(KEY) || ''; } catch { /* penyimpanan diblokir: ikuti perangkat */ }
    return v === 'light' || v === 'dark' ? v : 'system';
  }
  function isDark() { const p = pref(); return p === 'dark' || (p === 'system' && mq.matches); }
  function apply() {
    const el = document.documentElement, dark = isDark(), next = dark ? 'dark' : 'light';
    if (el.dataset.theme && el.dataset.theme !== next) {
      // berganti saat halaman sudah tampil: semua warna pindah serentak. Tanpa ini tombol yang latarnya beranimasi
      // sempat bertulisan terang di atas latar yang masih terang. Dua frame: frame pertama menggambar warna baru.
      el.classList.add('theme-swap');
      requestAnimationFrame(() => requestAnimationFrame(() => el.classList.remove('theme-swap')));
    }
    el.dataset.theme = next;
    for (const f of subs) f(dark, pref());
  }
  window.bdTheme = {
    pref, isDark,
    // 'light' / 'dark' = pilihan tetap; nilai lain ('system') = ikuti perangkat
    set(v) {
      try { if (v === 'light' || v === 'dark') localStorage.setItem(KEY, v); else localStorage.removeItem(KEY); } catch { /* */ }
      apply();
    },
    onChange(f) { subs.push(f); }, // f(gelap, pilihan): dipanggil tiap tema dipasang ulang
  };
  // tema perangkat berubah, atau pilihan diubah dari jendela lain (dasbor <-> jendela sesi): langsung ikut
  if (mq.addEventListener) mq.addEventListener('change', apply); else if (mq.addListener) mq.addListener(apply);
  window.addEventListener('storage', (e) => { if (e.key === KEY || e.key === null) apply(); });
  apply();
  // Jendela sesi aplikasi Windows (?s=, app.js): sejak lukisan pertama tertulis "Menyambungkan…" (style.css), bukan halaman kosong atau halaman
  // lain selama skripnya dimuat
  if (window.chrome && window.chrome.webview && new URLSearchParams(location.search).get('s')) document.documentElement.classList.add('sesi');
})();

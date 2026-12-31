'use strict';
// Halaman umum situs hub (/, /download, /security, /help): pilihan bahasa, tombol Masuk yang mengenali akun yang masih
// masuk di browser ini, dan tombol unduh yang mengenali HP Android. Aplikasinya sendiri ada di /login (webhub.js).
(function () {
  const here = location.pathname.replace(/^\/id(?=\/)/, ''); // alamatnya tanpa bahasa: yang Indonesia ada di bawah /id/ (halaman.go)
  // tautan "alamat-hub/#123456789" membuka aplikasinya dengan ID itu, juga bila ditempel selagi halaman depan terbuka
  const byID = () => {
    const id = location.hash.slice(1).replace(/[\s-]/g, '');
    if (here !== '/' || !/^\d{6,12}$/.test(id)) return false;
    location.replace('/login#' + id);
    return true;
  };
  if (byID()) return;
  window.addEventListener('hashchange', byID);

  document.querySelectorAll('.bahasa [data-lang]').forEach((b) => {
    b.setAttribute('aria-pressed', String(b.dataset.lang === bdLang.lang));
    b.onclick = () => { if (b.dataset.lang !== bdLang.lang) { bdLang.set(b.dataset.lang); location.assign((b.dataset.lang === 'id' ? '/id' : '') + here); } };
  });
  // yang datang langsung ke halaman Indonesia dan belum pernah memilih bahasa mendapat aplikasinya dalam bahasa Indonesia juga
  try { if (bdLang.lang === 'id' && !localStorage.getItem('bd.lang')) bdLang.set('id'); } catch { /* penyimpanan diblokir */ }
  const has = (s) => { try { return !!JSON.parse(window[s].getItem('bd.webacct') || 'null'); } catch { return false; } };
  if (has('sessionStorage') || has('localStorage')) document.querySelectorAll('[data-masuk]').forEach((a) => { a.textContent = tr('Buka dasbor'); });
  // yang menjelaskan masuk dengan Google hanya tampil di hub yang menerimanya
  const google = document.querySelectorAll('[data-google]');
  if (google.length) fetch('/api/version', { cache: 'no-store' }).then((r) => r.json()).then((v) => { if (v.google) google.forEach((e) => { e.hidden = false; }); }, () => { /* hub tidak menjawab */ });
  // halaman depan di HP Android: /download menaruh aplikasi Android di atas, bila hub ini punya (unduh.js)
  const unduh = document.querySelector('[data-unduh]');
  if (unduh && /Android/.test(navigator.userAgent)) fetch('/dl/android.json', { method: 'HEAD', cache: 'no-store' }) // i18n-ok: alamat
    .then((r) => { if (r.ok) unduh.textContent = tr('Unduh untuk Android'); }, () => { /* hub tidak menjawab: tetap Windows */ });
})();

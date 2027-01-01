'use strict';
// Halaman umum situs hub (/, /download, /security, /help, /license, /privacy, /terms), juga yang Indonesia di bawah /id/. Aplikasinya
// sendiri ada di /login (webhub.js).
(function () {
  const here = location.pathname.replace(/^\/id(?=\/)/, ''); // alamatnya tanpa bahasa (halaman.go)
  // tautan "alamat-hub/#123456789" membuka aplikasinya dengan ID itu, juga bila ditempel selagi halaman depan terbuka
  const byID = () => {
    const id = location.hash.slice(1).replace(/[\s-]/g, '');
    if (here !== '/' || !/^\d{6,12}$/.test(id)) return false;
    location.replace('/login#' + id);
    return true;
  };
  if (byID()) return;
  document.documentElement.classList.add('js');
  addEventListener('hashchange', byID);

  // tombol terang/gelap, untuk aplikasinya di browser ini juga (theme.js). Pilihan yang sama dengan perangkatnya berarti ikut perangkat lagi
  const modes = document.querySelectorAll('[data-mode]'), sys = matchMedia('(prefers-color-scheme: dark)');
  const named = (dark) => modes.forEach((b) => { const t = dark ? tr('Tampilan terang') : tr('Tampilan gelap'), s = b.querySelector('span'); if (s) s.textContent = t; else { b.setAttribute('aria-label', t); b.title = t; } });
  modes.forEach((b) => { b.onclick = () => { const dark = !bdTheme.isDark(); bdTheme.set(dark === sys.matches ? 'system' : dark ? 'dark' : 'light'); }; }); // i18n-ok: nama tema
  bdTheme.onChange(named); named(bdTheme.isDark());

  // yang masih masuk di browser ini langsung ke dasbornya
  const has = (s) => { try { return !!JSON.parse(window[s].getItem('bd.webacct') || 'null'); } catch { return false; } };
  if (has('sessionStorage') || has('localStorage')) document.querySelectorAll('[data-signin]').forEach((a) => { a.textContent = tr('Dasbor'); });

  // tautan ke satu pertanyaan di /help (#turn-on) membukanya
  const asked = here !== '/' && location.hash.length > 1 && document.getElementById(location.hash.slice(1));
  if (asked && asked.tagName === 'DETAILS') { asked.open = true; asked.scrollIntoView(); }

  // yang menjelaskan masuk dengan Google hanya tampil di hub yang menerimanya
  const google = document.querySelectorAll('[data-google]');
  if (google.length) fetch('/api/version', { cache: 'no-store' }).then((r) => r.json()).then((v) => { if (v.google) google.forEach((e) => { e.hidden = false; }); }, () => { /* hub tidak menjawab */ });

  // Tombol pertama mengikuti perangkat pengunjung, dan /download menaruh perangkat itu di urutan pertama (unduh.js). Komputer selain Windows juga
  // mendapat tombol Windows: PC yang mau dibuka memang Windows. iPad memperkenalkan diri sebagai Mac, tetapi layarnya layar sentuh.
  const ua = navigator.userAgent, device = /Android/.test(ua) ? 'android' : /iPhone|iPad|iPod/.test(ua) || (/Macintosh/.test(ua) && navigator.maxTouchPoints > 1) ? 'ios' : 'windows';
  document.documentElement.dataset.device = device;
  const get = document.querySelector('[data-download]');
  if (get && device === 'ios') { // belum ada aplikasinya: yang jalan sekarang browsernya, dan "segera hadir" menempati tombol kedua
    const soon = document.createElement('span');
    soon.className = 'btn btn--soon'; // i18n-ok: kelas CSS
    soon.textContent = tr('Aplikasi iOS segera hadir');
    get.textContent = tr('Buka di browser'); get.href = '/login';
    get.nextElementSibling.replaceWith(soon);
  }
  if (get && device === 'android') fetch('/dl/android.json', { method: 'HEAD', cache: 'no-store' }) // i18n-ok: alamat
    .then((r) => { if (r.ok) get.textContent = tr('Unduh untuk Android'); }, () => { /* hub tidak menjawab: tetap Windows */ });

  // Di layar besar gambar pertamanya menjadi film pendek: membuka FarGrip, memilih PC, menyambung, memakainya, lalu kembali. Di HP, bagi yang
  // mengurangi gerakan atau menghemat data, dan bila filmnya tidak termuat, tetap gambarnya. Di luar layar ia berhenti, dan satu klik menahannya.
  const stage = document.querySelector('[data-film]'), hold = document.querySelector('[data-film-toggle]');
  const film = () => {
    if (!matchMedia('(min-width: 60rem) and (prefers-reduced-motion: no-preference)').matches || (navigator.connection || {}).saveData) return;
    const v = document.createElement('video'), s = { seen: true, held: false };
    Object.assign(v, { muted: true, loop: true, playsInline: true, preload: 'auto' });
    v.setAttribute('aria-hidden', 'true');
    for (const f of stage.dataset.film.split(' ')) { const o = document.createElement('source'); o.src = f; o.type = 'video/' + f.split('.').pop(); v.append(o); }
    const run = () => { if (s.seen && !s.held) v.play().catch(() => {}); else v.pause(); };
    v.addEventListener('playing', () => { v.classList.add('is-playing'); hold.hidden = false; }, { once: true });
    hold.addEventListener('click', () => { s.held = !s.held; hold.setAttribute('aria-label', s.held ? tr('Putar filmnya') : tr('Jeda filmnya')); run(); });
    hold.before(v);
    new IntersectionObserver(([e]) => { s.seen = e.isIntersecting; run(); }).observe(v);
  };
  if (stage) { if (document.readyState === 'complete') film(); else addEventListener('load', film); }

  // menu di HP tertutup dengan Escape dan dengan ketukan di sebelahnya
  const menu = document.querySelector('.top__menu');
  if (menu) {
    addEventListener('keydown', (e) => { if (e.key === 'Escape' && menu.open) { menu.open = false; menu.querySelector('summary').focus(); } });
    addEventListener('pointerdown', (e) => { if (menu.open && !menu.contains(e.target)) menu.open = false; });
  }

  // Fitur-fitur sesi berganti dengan guliran: bagiannya menempel di layar, dan tiap potong guliran menggeser ke fitur berikutnya, yang filmnya
  // (gerak.js) lalu berjalan. Bagi yang mengurangi gerakan atau menghemat data tetap gambar diamnya. Tanpa skrip ini yang pertama tampil.
  const reel = document.querySelector('[data-reel]');
  if (reel) {
    const pin = reel.firstElementChild, strip = reel.querySelector('.centre__strip'), box = reel.querySelector('.centre__in'), tabs = [...reel.querySelectorAll('[role="tab"]')], shows = [...strip.children], films = [];
    const calm = matchMedia('(prefers-reduced-motion: reduce)'), still = () => calm.matches || (navigator.connection || {}).saveData;
    let at = -1, start = 0, step = 0, near = false, seen = false, held = 0;
    const film = (i) => { // dibuat saat pertama kali diperlukan, dan hanya yang tampil yang dilukis
      if (!window.bdFilm || still() || i >= tabs.length) return null;
      if (!films[i]) { const f = films[i] = bdFilm(shows[i], i); f.siap.then(() => { f.el.classList.add('is-ready'); if (i === at) run(); }, () => { f.el.remove(); f.gagal = true; }); }
      return films[i];
    };
    const run = () => { const f = films[at]; if (f && seen && !still() && f.el.classList.contains('is-ready')) f.main(); };
    const pick = (i) => {
      if (i === at) return;
      const old = films[at]; at = i;
      tabs.forEach((t, n) => { t.setAttribute('aria-selected', String(n === i)); t.tabIndex = n === i ? 0 : -1; shows[n].setAttribute('aria-hidden', String(n !== i)); });
      strip.style.setProperty('--at', i);
      if (old) { old.henti(); setTimeout(() => { if (films[at] !== old) old.el.hidden = true; }, 700); }
      const f = near && film(i); if (f) { f.el.hidden = false; f.ke(0); run(); }
      setTimeout(() => { if (at === i && near) { const n = film(i + 1); if (n && at !== i + 1) n.el.hidden = true; } }, 650);
    };
    // Menempelnya di CSS (.centre__pin). Hanya bila gambarnya utuh di bawah bar, diukur dengan susunan gulirnya, yang di layar kecil jauh lebih pendek
    const measure = () => {
      reel.classList.add('is-scroll'); const h = pin.offsetHeight; reel.style.setProperty('--h', h + 'px');
      const top = parseFloat(getComputedStyle(pin).top), on = top + box.getBoundingClientRect().top - pin.getBoundingClientRect().top >= document.querySelector('.top').offsetHeight - 1;
      reel.classList.toggle('is-scroll', on);
      const r = reel.getBoundingClientRect(), s = getComputedStyle(reel); start = r.top + scrollY + parseFloat(s.paddingTop) - top; step = (r.height - parseFloat(s.paddingTop) - parseFloat(s.paddingBottom) - h) / tabs.length;
      follow();
    };
    const follow = () => {
      if (!reel.classList.contains('is-scroll')) { if (at < 0) pick(0); return; }
      const p = Math.max(0, Math.min(tabs.length - .001, (scrollY - start) / step)), i = held > performance.now() ? at : Math.floor(p);
      pick(i); tabs.forEach((t, n) => t.style.setProperty('--p', Math.max(0, Math.min(1, p - n)).toFixed(3)));
    };
    const go = (i, focus) => {
      if (reel.classList.contains('is-scroll')) { pick(i); held = performance.now() + (still() ? 60 : 900); scrollTo({ top: start + (i + .5) * step, behavior: still() ? 'auto' : 'smooth' }); } else pick(i); // i18n-ok: nilai gulir
      if (focus) tabs[i].focus({ preventScroll: true });
    };
    tabs.forEach((t, i) => {
      t.addEventListener('click', () => go(i));
      t.addEventListener('keydown', (e) => {
        const to = { ArrowDown: i + 1, ArrowRight: i + 1, ArrowUp: i - 1, ArrowLeft: i - 1, Home: 0, End: tabs.length - 1 }[e.key];
        if (to === undefined) return;
        e.preventDefault(); go((to + tabs.length) % tabs.length, true);
      });
    });
    for (const w of ['wheel', 'touchstart']) addEventListener(w, () => { held = 0; }, { passive: true }); // i18n-ok: nama peristiwa
    addEventListener('scroll', follow, { passive: true });
    new ResizeObserver(measure).observe(pin); addEventListener('resize', measure); addEventListener('load', measure); measure();
    new IntersectionObserver(([e]) => { seen = e.isIntersecting; if (seen) run(); else if (films[at]) films[at].henti(); }).observe(strip);
    new IntersectionObserver((es, io) => {
      if (!es.some((e) => e.isIntersecting)) return;
      io.disconnect(); near = true; reel.querySelectorAll('img').forEach((i) => { i.loading = 'eager'; });
      if (still()) return;
      const s = document.createElement('script'); s.src = '/gerak.js'; // i18n-ok: alamat
      s.onload = () => { const f = film(at); if (f) f.ke(0); }; document.head.append(s);
    }, { rootMargin: '900px 0px' }).observe(reel);
  }

  // Ajakan ke server Discord: kartu kecil di pojok, lima detik sesudah halamannya dilihat dan sekali tiap kunjungan. Yang menutupnya, atau ikut,
  // tidak melihatnya lagi di browser ini. Halamannya tidak tertutup dan fokusnya tidak berpindah. Tidak ada di Privasi dan Syarat, dan tidak
  // tampil bila browsernya tidak mau mengingat apa pun: di sana ia akan muncul terus.
  const invite = () => {
    try {
      if (localStorage.getItem('bd.discord') || sessionStorage.getItem('bd.discord')) return;
      sessionStorage.setItem('bd.discord', '1');
    } catch { return; }
    const make = (tag, attrs, ...inside) => { const e = document.createElement(tag); for (const k in attrs) e.setAttribute(k, attrs[k]); e.append(...inside); return e; };
    const join = make('a', { class: 'btn', href: '/discord', target: '_blank', rel: 'noopener' },
      make('img', { src: '/situs/discord.svg', width: 22, height: 22, alt: '' }), tr('Gabung ke Discord')); // i18n-ok: alamat
    const shut = make('button', { type: 'button', class: 'invite__close', 'aria-label': tr('Tutup') });
    const box = make('aside', { class: 'invite', 'aria-labelledby': 'inviteTitle' }, make('h2', { id: 'inviteTitle' }, tr('Punya pertanyaan atau ide?')), join, shut);
    const done = () => { try { localStorage.setItem('bd.discord', '1'); } catch { /* */ } removeEventListener('keydown', esc, true); box.remove(); };
    const esc = (e) => { if (e.key === 'Escape' && !(menu && menu.open)) done(); };
    join.onclick = shut.onclick = done;
    addEventListener('keydown', esc, true); // mendahului menu di HP: satu Escape menutup satu hal
    document.body.append(box);
  };
  const inviteSoon = () => { if (document.hidden) document.addEventListener('visibilitychange', inviteSoon, { once: true }); else setTimeout(invite, 5000); };
  if (!/^\/(privacy|terms)$/.test(here)) inviteSoon();

  // PC-nya menyala saat bagian itu terlihat, sekali saja
  const pc = document.querySelector('[data-wake]');
  if (pc) new IntersectionObserver((es, io) => { if (es.some((e) => e.isIntersecting)) { pc.classList.add('is-on'); io.disconnect(); } }, { threshold: 0.55 }).observe(pc);
})();

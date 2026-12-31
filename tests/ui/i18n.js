'use strict';
// Tes bahasa antarmuka di Chromium headless: bahasa Indonesia tidak tersentuh, bahasa Inggris semua atau tidak sama
// sekali, dan dasbor mengenali sebab gagalnya sambungan dari kode. Memakai server dan API tiruan smoke.js.
//
// Jalankan:  BD_I18N_STRICT=1 node tests/ui/i18n.js            (semua skenario, seperti di gerbang dan CI; tanpa
//                 BD_I18N_STRICT skenario "ketat" dilewati dan teks index.html tanpa versi Inggris hanya peringatan)
//            BD_I18N_STRICT=1 node tests/ui/i18n.js statis     (teks index.html saja)
//            BD_I18N_STRICT=1 node tests/ui/i18n.js ketat      (tur semua layar dalam bahasa Inggris: teks yang masih
//                 Indonesia, teks dari aplikasi dan PC lain, tombol yang terpotong, dan berganti bahasa)

const fs = require('fs');
const path = require('path');
const goFile = require('../go-file');
const { run, WEB, baseState, openSession, openLend, fakePrep, phone, fakeLocalFS, fakeFeedback, relays, posts, stored, hostInfo, sessionUp, fmIdle, visible, waitFor,
  settled, contrastIssues, expect, openGoogle, G_FLOW, G_TICKET, pngOf } = require('./smoke.js');
const { parseCatalog, technical } = require('../i18n.test.js');

const STRICT = process.env.BD_I18N_STRICT === '1';
const NAMES = ['html', 'shell', 'app', 'misc', 'host'], ALL = [...NAMES, 'google']; // ALL: juga untuk halaman /google di tur
const goText = (file, re) => { const m = new RegExp(re.source, 'i').exec(goFile(file)); expect(m, file + ': kalimatnya tidak ditemukan ' + re); return m[1]; }; // kalimat yang ditulis Go
const english = (st) => { st.storage = { ...st.storage, 'bd.lang': 'en' }; return st; };
const js = (body) => (req, res) => { res.writeHead(200, { 'Content-Type': 'text/javascript' }); res.end(body); };
const gone = (req, res) => { res.writeHead(404); res.end(); };
// katalog tiruan: { html: {...}, host: [{...}, [...]] }; yang tidak disebut disajikan kosong
function serve(st, cats) {
  st.routes = { ...st.routes };
  for (const n of ALL) {
    const c = cats[n];
    st.routes['/i18n-en-' + n + '.js'] = js(n === 'host' ? `bdLang.addHost('en', 'host', ${JSON.stringify((c || [{}])[0])}, ${JSON.stringify((c || [0, []])[1])});` : `bdLang.add('en', '${n}', ${JSON.stringify(c || {})});`);
  }
  return st;
}
// buka halaman sambil mencatat katalog yang diminta
async function open(ctx, st, query, before = async () => {}) {
  const asked = [];
  const { page } = await ctx.open(st, async (pg) => { pg.on('request', (r) => { const m = /\/i18n-en-(\w+)\.js/.exec(r.url()); if (m) asked.push(m[1]); }); await before(pg); }, query);
  return { page, asked };
}
const look = (page) => page.evaluate(() => ({ lang: bdLang.lang, html: document.documentElement.lang, wait: document.documentElement.className.includes('i18n-wait'), body: [...document.body.children].every((e) => getComputedStyle(e).visibility === 'visible') }));
const isLang = async (page, lang, what) => {
  const s = await look(page);
  expect(s.lang === lang && s.html === lang && !s.wait && s.body, what + ': ' + JSON.stringify(s));
};
const phonePage = (st) => { st.browser = true; st.viewport = { width: 390, height: 844 }; return st; };

// ---------- tur ----------
// Tur = membuka tiap layar yang dilihat pengguna, satu per satu: dasbor, Pengaturan, menu, dialog, halaman awal browser,
// jendela sesi, dan terminal. prep(st) menyiapkan bahasanya, stop(layar, page, sel) dipanggil di tiap perhentian (sel =
// yang harus terlihat di sana). Halaman hanya disentuh lewat id, atribut, ikon, dan nama contoh: tidak lewat teksnya.
const KANTOR = '444555666', DAPUR = '123123123', RUMAH = '777888999', GUDANG = '222333444';
const quiet = (st) => { st.settings.diag = 'on'; return st; }; // tanpa pemberitahuan izin data diagnostik
const tap = (page, sel) => page.evaluate((s) => { const e = document.querySelector(s); if (!e) throw new Error('tidak ada: ' + s); e.click(); }, sel);
const OWNER_CMD = '"C:\\Program Files\\FarGrip\\FarGrip.exe" service install -owner "PC-INI\\gilang"'; // perintah dari Go, bukan kalimat
const failPc = (page) => page.evaluate(() => { const pc = window.__pcs[window.__pcs.length - 1]; pc.connectionState = 'failed'; pc.onconnectionstatechange(); });
const pick = (page, name) => page.evaluate((n) => { const e = [...document.querySelectorAll('#devList .dev-item')].find((x) => x.querySelector('b').textContent === n); if (!e) throw new Error('tidak ada di daftar: ' + n); e.click(); }, name);
const shut = (page) => page.evaluate(() => { document.querySelectorAll('.modal').forEach((m) => { m.hidden = true; }); document.body.click(); });
const ctrl = (page, ...list) => page.evaluate((l) => { for (const m of l) window.__pcs[window.__pcs.length - 1].dcs.ctrl.push(m); }, list);

// Yang lewat sebentar ikut dicatat: toast, dialog bawaan browser (confirm, prompt), dan jam halaman yang bisa dimajukan.
async function watch(page) {
  page.heard = [];
  page.on('dialog', (d) => { page.heard.push(['dialog ' + d.type(), d.message().replace(/\s+/g, ' ')]); d.accept(d.type() === 'prompt' ? 'Kerja' : undefined).catch(() => {}); });
  await page.addInitScript(() => {
    window.__toasts = []; window.__skew = 0;
    const now = Date.now.bind(Date);
    Date.now = () => now() + window.__skew;
    document.addEventListener('DOMContentLoaded', () => {
      const t = document.getElementById('toast');
      if (t) new MutationObserver(() => { if (!t.hidden) window.__toasts.push([...t.children].map((e) => e.textContent)); }).observe(t, { childList: true });
    });
  });
}

async function tourDashboard(ctx, prep, stop) {
  const st = prep(quiet(baseState())), now = Date.now();
  const fb = fakeFeedback(st), wol = { net: 'none', relays: [], relayed: 0, here: false, local: 2 };
  const upd = { current: '1.0.0', latest: '1.1.0', newer: true, busy: false, ready: false, progress: 0, error: '', installed: true, dev: false };
  st.routes['/api/local/update'] = (req, res, body, json) => json(upd);
  st.routes['/api/local/wol'] = (req, res, body, json) => json(wol);
  st.routes['/api/local/account'] = (req, res, body, json) => json(body && body.action === 'pair' ? { link: 'https://hub.contoh.id/bangun#' + '0'.repeat(32), kind: body.kind, name: body.name, minutes: 10 } : st.acct);
  const wp = fakePrep(st);
  st.guards = [{ id: '100000000001', name: 'Raspberry Pi', kind: 'guard', online: true, last: now / 1000, again: false, kids: ['a'] }, { id: '100000000002', name: 'NAS', kind: 'guard', online: false, last: now / 1000 - 7200, again: false },
    { id: '100000000003', name: 'Arsip', kind: 'phone', online: false, last: now / 1000 - 7200, again: false }, { id: '100000000004', name: 'Kerja', kind: 'phone', online: false, last: now / 1000, again: true }];
  Object.assign(st.settings, { restart: true, fileDirCustom: true, turn: 'turn:1.2.3.4:3478|user|pass' });
  st.peers = [{ id: KANTOR, name: 'PC-KANTOR', addr: '192.168.1.9:8780', via: 'LAN', ago: 100 }, { id: DAPUR, name: 'PC-DAPUR', addr: '100.64.0.9:8780', via: 'Tailscale', ago: 100 }];
  st.devices = [{ id: KANTOR, name: 'PC-KANTOR', online: true, count: 2, last: now / 1000, wake: true, kids: ['b'] }, { id: RUMAH, name: 'PC-RUMAH', online: false, count: 0, last: now / 1000 - 26 * 3600, wake: true },
    { id: GUDANG, name: 'PC-GUDANG', online: false, out: true, count: 0, last: now / 1000 - 3 * 3600 }];
  st.storage = { ...st.storage, 'bd.sel': KANTOR, 'bd.localkeys': '["Alt+Tab"]',
    'bd.devices': JSON.stringify([{ id: KANTOR, name: 'PC-KANTOR', last: now, fav: true, pw: 'rahasia', quick: [{ name: 'Discord', target: 'notepad' }] }, { id: DAPUR, name: 'PC-DAPUR', last: now - 600000, quick: [] }]) };
  const { page } = await ctx.open(st, watch);
  const menu = async (go) => { await tap(page, '#mainMenu [data-go="' + go + '"]'); };
  await waitFor(page, async () => (await page.$$('#devList .dev-item')).length === 4 && await visible(page, '#devLive'));

  await stop('perangkat: online', page, '#devLive');
  await stop('pemberitahuan update', page, '#updBanner');
  await tap(page, '#devMenuBtn');
  await stop('menu perangkat', page, '#devMenu');
  await tap(page, '#devMenu button:has(use[href="#i-edit"])');
  await stop('dialog ganti nama', page, '#rnModal');
  await shut(page);
  await tap(page, '[data-act="more"]');
  await stop('dialog alat lainnya', page, '#toolsModal');
  for (const pw of ['lock', 'sleep', 'restart', 'shutdown']) {
    await tap(page, '#toolsModal [data-pw="' + pw + '"]');
    await stop('konfirmasi daya: ' + pw, page, '#cfModal');
    await shut(page);
  }
  await tap(page, '#quick .ql-add');
  await stop('dialog peluncur cepat', page, '#qlModal');
  await tap(page, '#qlOwn');
  await stop('peluncur cepat, ketik sendiri', page, '#qoModal');
  await shut(page);
  await tap(page, '#preview');
  await stop('menyambung', page, '#toast');
  await page.evaluate((id) => window.shell.relay('status', id, [REASONS['acct-other'], true, 'acct-other']), KANTOR);
  await stop('dialog yang menjawab bukan PC itu', page, '#imModal');
  await shut(page);

  await pick(page, 'PC-DAPUR');
  await tap(page, '#preview');
  await stop('dialog password', page, '#pwModal');
  await page.evaluate((id) => { document.querySelector('#pwForm [data-close]').click(); document.querySelector('#preview').click(); document.querySelector('#pwInput').value = 'salah'; document.querySelector('#pwForm').requestSubmit(); window.shell.relay('status', id, ['x', true, 'bad-password']); }, DAPUR);
  await stop('dialog password: salah', page, '#pwErr');
  await shut(page);
  await tap(page, '#toolsModal [data-pw="restart"]');
  await stop('dialog password untuk daya', page, '#pwModal');
  await shut(page);

  await pick(page, 'PC-GUDANG');
  await stop('perangkat: keluar dari akun', page, '#devOut');
  await pick(page, 'PC-RUMAH');
  await stop('perangkat: offline', page, '#devCard');
  await tap(page, '#devMenuBtn');
  await stop('menu perangkat offline', page, '#devMenu');
  await tap(page, '#devMenu button:has(use[href="#i-info"])');
  await stop('dialog detail perangkat', page, '#infoModal');
  await shut(page);
  await tap(page, '#devMenuBtn');
  await tap(page, '#devMenu button:has(use[href="#i-power"])');
  await stop('konfirmasi menyalakan PC', page, '#cfModal');
  await tap(page, '#cfGo');
  await waitFor(page, () => page.evaluate(() => document.querySelector('#devState').classList.contains('warn')));
  await stop('menyalakan PC: menunggu', page, '#devState.warn');
  await page.evaluate(() => { window.__skew += 181000; });
  await stop('menyalakan PC: daftar cek', page, '#devWake');
  await tap(page, '#devWakeClose');
  await tap(page, '#devActions [data-act="go"]');
  await stop('konfirmasi bangunkan dan sambung', page, '#cfAdd');
  await tap(page, '#cfGo');
  await waitFor(page, () => page.evaluate(() => document.querySelector('#preview').classList.contains('busy')));
  await stop('bangunkan dan sambung: menunggu', page, '#preview.busy');
  await tap(page, '#devActions [data-act="go"]');
  await stop('bangunkan dan sambung: dibatalkan', page, '#toast');

  await tap(page, '.nav-item[data-view="fav"]');
  await stop('favorit', page, '#vAll');
  await tap(page, '.nav-item[data-view="start"]');
  await stop('mulai sesi', page, '#vStart');
  await tap(page, '.nav-item[data-view="me"]');
  await stop('PC ini', page, '#vMe');
  await tap(page, '#sideAcct');
  await stop('menu akun', page, '#acctMenu');
  await tap(page, '#acctPwBtn');
  await tap(page, '#acpwGo');
  await stop('dialog ganti password akun', page, '#acpwErr');
  await page.evaluate(() => { for (const [k, v] of [['Old', 'password-lama-1'], ['New', 'password-baru-12'], ['New2', 'password-baru-12']]) document.querySelector('#acpw' + k).value = v; });
  await tap(page, '#acpwGo');
  await stop('HP dan penjaga yang harus dipasangkan ulang', page, '#agModal');
  await shut(page);
  await tap(page, '#mainMenuBtn');
  await stop('menu utama', page, '#mainMenu');

  await menu('set');
  for (const tab of ['umum', 'aman', 'kbd', 'net']) {
    await tap(page, '#vSet [data-tab="' + tab + '"]');
    await stop('pengaturan: ' + tab, page, '#vSet [data-pane="' + tab + '"]');
  }
  await tap(page, '#vSet [data-tab="umum"]');
  await waitFor(page, () => visible(page, '#wkBare'));
  await stop('pengaturan: HP dan penjaga', page, '#wkBare');
  // wizard "Siapkan dan uji": tiap saran, sebab tanpa penjaga, dan hasil uji
  await tap(page, '#setWakeCheck');
  await waitFor(page, () => visible(page, '#wpFacts'));
  await stop('siapkan bangun: kartu', page, '#wpFacts');
  await tap(page, '#wpGo');
  await waitFor(page, async () => wp.asked.length === 1);
  await stop('siapkan bangun: menunggu izin', page, '#wpDone');
  wp.finish([{ card: 'Ethernet', what: 'wake', from: 'off', to: 'on' }, { card: 'Ethernet', what: 'magic', from: 'off', to: 'on' }, { card: 'Ethernet', what: 'any', from: 'on', to: 'off' }]);
  await waitFor(page, () => page.evaluate(() => document.querySelectorAll('#wpDone p').length === 3));
  await stop('siapkan bangun: diatur', page, '#wpDone');
  st.local.sessions = 1;
  Object.assign(wp.facts.cards[0], { wired: true, up: false, wake: 'no', magic: '', advice: ['cable', 'nowake', 'magic', 'locked', 'standby', 'nosleep', 'sleep-only'] });
  await waitFor(page, () => page.evaluate(() => S.local.sessions === 1), 12000);
  await tap(page, '#wpLink');
  await waitFor(page, async () => wp.asked.length === 2);
  wp.finish([{ card: 'Ethernet', what: 'wake', from: 'on', to: 'off' }, { card: 'Ethernet', what: 'magic', from: 'on', to: 'off' }, { card: 'Ethernet', what: 'any', from: 'off', to: 'on' }, { what: 'fast', from: 'off', to: 'on' }],
    'mulai ulang kartu jaringan: kartunya belum kembali sesudah 15 detik; setelan semulanya: sudah dikembalikan; Wi-Fi: kartu jaringannya sedang tidak terpasang', true);
  await waitFor(page, () => visible(page, '#wpErr'));
  await stop('siapkan bangun: dikembalikan, saran lain', page, '#wpErr');
  await page.selectOption('#wpPick', wp.facts.cards[1].id);
  await stop('siapkan bangun: Wi-Fi', page, '#wpTips');
  await tap(page, '#wpGo');
  await stop('siapkan bangun: BIOS', page, '#wpBios');
  for (const why of ['login', 'off', 'hub', 'none', 'old', 'unknown', 'key', '']) {
    const was = wp.guard;
    wp.guard = why ? { why, relays: [] } : was.ok || { why: '', relays: ['100000000001'] };
    await page.evaluate(() => { document.querySelector(document.querySelector('#wpBios').hidden ? '#wpNext' : '#wpGo').click(); if (!document.querySelector('#wpBios').hidden) document.querySelector('#wpGo').click(); });
    await waitFor(page, () => page.evaluate((w) => { const g = document.querySelector('#wpGo'); return !document.querySelector('#wpTest').hidden && (w ? !g.hidden : !document.querySelector('#wpOffGo').disabled); }, why));
    await stop('siapkan bangun: penjaga ' + (why || 'ada'), page, '#wpGuard');
  }
  for (const [kind, state, why] of [['sleep', 'ok'], ['off', 'ok'], ['sleep', 'fail', 'timer'], ['sleep', 'fail', 'late'], ['off', 'fail', 'late'], ['off', '', 'slow'], ['sleep', '', 'early'], ['sleep', '', 'other'], ['sleep', '', 'cut'], ['sleep', '', 'unsure'], ['off', '', 'unlogged'], ['sleep', '', 'stayed'], ['off', '', 'stayed'], ['sleep', 'ok']]) {
    const go = kind === 'off' ? '#wpOffGo' : '#wpSleepGo', name = [kind, state, why].filter(Boolean).join(' ');
    await waitFor(page, () => page.isEnabled(go));
    await tap(page, go);
    if (!why) await stop('siapkan bangun: pertanyaan ' + kind, page, '#wpAsk');
    await tap(page, '#wpGo');
    await waitFor(page, async () => !!wp.notes.trial);
    if (!why) await stop('siapkan bangun: diuji ' + kind, page, '#wpVerdict');
    wp.result(kind, state, why);
    await waitFor(page, () => page.evaluate((x) => document.querySelector(x).disabled === false, go), 6000);
    await stop('siapkan bangun: hasil ' + name, page, '#wpVerdict');
  }
  await shut(page);
  st.local.sessions = 0;
  wp.notes.sleep.via = 'Wi-Fi';
  await tap(page, '#setWakeCheck');
  await waitFor(page, () => page.evaluate(() => /Wi-Fi/.test(document.querySelector('#wpState').textContent)));
  await shut(page);
  await stop('pengaturan: hasil uji bangun', page, '#wpState');
  wp.noTimer = true;
  await tap(page, '#setWakeCheck');
  await waitFor(page, () => visible(page, '#wpFacts'));
  await tap(page, '#wpGo');
  await tap(page, '#wpGo');
  await waitFor(page, () => page.isEnabled('#wpSleepGo'));
  await tap(page, '#wpSleepGo');
  await tap(page, '#wpGo');
  await waitFor(page, () => visible(page, '#wpTestErr'));
  await stop('siapkan bangun: tanpa pengatur waktu', page, '#wpTestErr');
  await tap(page, '#wpNext');
  await tap(page, '#wpOffGo');
  await tap(page, '#wpGo');
  await waitFor(page, async () => !!wp.notes.trial);
  wp.result('off', '', 'ask');
  await waitFor(page, () => page.evaluate(() => document.querySelector('#wpAsk').hidden && !document.querySelector('#wpGo').hidden), 6000);
  await stop('siapkan bangun: menyala sendiri?', page, '#wpVerdict');
  await tap(page, '#wpNext');
  await waitFor(page, () => visible(page, '#wpRows'));
  await stop('siapkan bangun: tombol dayanya ditekan', page, '#wpVerdict');
  await shut(page);

  for (const kind of ['phone', 'guard']) {
    await tap(page, '#wkAdd');
    await page.selectOption('#wkKind', kind);
    await page.fill('#wkName', '');
    await tap(page, '#wkGo');
    await stop('pasangkan ' + kind, page, '#wkErr');
    await page.fill('#wkName', 'Discord');
    await tap(page, '#wkGo');
    const out = kind === 'phone' ? '#wkQR' : '#wkCmd';
    await waitFor(page, () => visible(page, out));
    await stop('pasangkan ' + kind + ': tautannya', page, out);
    await page.evaluate(() => { window.__skew += 601000; });
    await waitFor(page, () => visible(page, '#wkOver'));
    await stop('pasangkan ' + kind + ': kedaluwarsa', page, '#wkOver');
    await shut(page);
    await page.waitForTimeout(1100); // dialognya dibersihkan
  }
  await tap(page, '[data-guard="100000000004"] .btn');
  await stop('pasangkan ulang', page, '#wkModal');
  await shut(page);
  for (const id of ['100000000002', '100000000003']) {
    await tap(page, '[data-guard="' + id + '"] .ico');
    await stop('konfirmasi keluarkan ' + id, page, '#cfModal');
    await shut(page);
  }
  await tap(page, '[data-guard="100000000003"] .ico');
  await tap(page, '#cfGo');
  await stop('HP dikeluarkan', page, '#toast');
  await tap(page, '#vSet [data-tab="kbd"]');
  await tap(page, '#hkList .hk-edit');
  await stop('pengaturan: merekam tombol', page, '#hkList .hk-hint');
  await page.selectOption('#lkAdd', 'rec');
  await stop('pengaturan: merekam tombol yang tetap di sini', page, '#lkList .hk-hint');
  await tap(page, '#vSet [data-tab="net"]');
  for (const k of ['Hub', 'Turn', 'Proxy']) {
    await tap(page, '#set' + k + 'Edit');
    await stop('dialog ' + k, page, '#netModal');
    await shut(page);
  }
  await tap(page, '#setDelAcct');
  await stop('dialog hapus akun', page, '#acpwModal');
  await shut(page);
  await tap(page, '#setForget');
  await stop('konfirmasi lupakan password', page, '#cfModal');
  await shut(page);
  await tap(page, '#setDiagView');
  await stop('dialog data diagnostik', page, '#diagModal');
  await shut(page);
  fb.queue = [{ t: 'crash', n: 1 }];
  await tap(page, '#diagBannerMore');
  await stop('dialog izin data diagnostik', page, '#diagAsk');
  await shut(page);

  await menu('help');
  await stop('dialog bantuan', page, '#helpModal');
  await shut(page);
  await menu('about');
  await stop('dialog tentang', page, '#aboutModal');
  await tap(page, '#aboutLic');
  await waitFor(page, async () => (await page.$$('#licList .lic')).length > 0);
  await stop('dialog lisensi', page, '#licModal');
  await shut(page);
  for (const [what, patch] of [['tersedia', {}], ['mengunduh', { busy: true, progress: 40 }], ['siap', { busy: false, ready: true }], ['sudah terbaru', { ready: false, newer: false }], ['build dev', { dev: true }]]) {
    Object.assign(upd, patch);
    await menu('update');
    await stop('dialog update: ' + what, page, '#updModal');
    await shut(page);
  }

  await menu('report');
  await tap(page, '#fbPrevBtn');
  await tap(page, '#fbGo');
  await stop('laporan: bug', page, '#fbErr');
  await tap(page, '[data-fbkind="saran"]');
  await tap(page, '#fbGo');
  await stop('laporan: saran', page, '#fbErr');
  await page.fill('#fbText', 'PC-KANTOR');
  await tap(page, '#fbGo');
  await waitFor(page, () => visible(page, '#fbDone'));
  await stop('laporan: terkirim', page, '#fbDone');
  await tap(page, '#fbDoneClose');

  await page.evaluate(() => window.shell.askApprove('uji-1', 'PC-KANTOR', ''));
  await stop('persetujuan: remote', page, '#apModal');
  await page.evaluate(() => { window.shell.approveGone('uji-1'); window.shell.askApprove('uji-2', '', 'term'); });
  await stop('persetujuan: terminal', page, '#apModal');
  await page.evaluate(() => window.shell.approveGone('uji-2'));

  // PC ini dikendalikan: halamannya terbuka sendiri
  st.local.sessions = 3;
  st.local.live = [{ sid: 's1', from: 'PC-KANTOR (36.86.1.2)', view: false, since: now - 65000 }, { sid: 's2', from: '', view: true, since: now }, { sid: 's3', from: 'PC-DAPUR', term: true, since: now }];
  await page.evaluate(() => loadLocal());
  await waitFor(page, () => visible(page, '#vLive'), 6000);
  await stop('PC ini sedang dikendalikan', page, '#vLive');
  await tap(page, '#liveList button');
  await tap(page, '.nav-item[data-view="me"]');
  await stop('PC ini: sedang diremote', page, '#meLive');

  // hub bawaan lewat akun, dan ID yang berganti
  st.settings.hub = '';
  st.local.idChangedAt = Math.floor(now / 1000);
  await page.evaluate(() => loadLocal());
  await menu('set');
  await waitFor(page, () => page.evaluate(() => !document.querySelector('#setHubVal').textContent.includes('hub.contoh.id')));
  await stop('pengaturan: hub bawaan lewat akun', page, '#vSet [data-pane="net"]');
  await tap(page, '#setHubEdit');
  await stop('dialog Hub: hub bawaan lewat akun', page, '#netModal');
  await shut(page);
  await stop('pemberitahuan ID berganti', page, '#idBanner');
  st.local.unsaved = true;
  await page.evaluate(() => loadLocal());
  await waitFor(page, () => visible(page, '#saveBanner'), 6000);
  await stop('pemberitahuan belum tersimpan', page, '#saveBanner');
  st.local.unsaved = false;

  // mengeluarkan PC dari akun. PC-RUMAH = FarGrip versi lama (tanpa pub); PC-GUDANG sudah keluar sendiri
  const remove = async (name) => {
    await pick(page, name);
    await tap(page, '#devMenuBtn');
    await tap(page, '#devMenu button:has(use[href="#i-info"])');
    await tap(page, '#ifRemove');
  };
  await remove('PC-GUDANG');
  await stop('PC yang sudah keluar dari akun dihapus', page, '#toast');
  await remove('PC-KANTOR');
  await waitFor(page, () => visible(page, '#rmModal'));
  await stop('dialog PC dikeluarkan dari akun', page, '#rmModal .old-pcs');
}

// Tamu, PC yang belum siap, dan akun tanpa PC lain
async function tourGuest(ctx, prep, stop) {
  const st = prep(baseState());
  fakeFeedback(st);
  Object.assign(st.settings, { diag: '', hub: '', verify: 'acct', closeQuit: true });
  Object.assign(st.local, { hubNoAcct: true, hub: '', encoder: '', urls: [], ffmpeg: { state: 'missing' } });
  st.acct = { loggedIn: false, email: '' };
  st.service = { installed: false, running: false, agent: false };
  st.routes['/api/local/account'] = (req, res, body, json) => json(body && body.action === 'forgot' ? (body.code ? { reset: 'x' } : { sent: true }) : st.acct);
  const { page } = await ctx.open(st, watch);
  const local = async (patch) => { Object.assign(st.local, patch); await page.evaluate(() => loadLocal()); };
  await waitFor(page, async () => await visible(page, '#goneBanner') && await visible(page, '#svcBanner') && await visible(page, '#diagBanner'));
  await stop('tamu: pemberitahuan', page, '#goneBanner');
  await tap(page, '#svcBannerGo');
  await stop('konfirmasi pasang layanan', page, '#cfModal');
  await shut(page);
  await tap(page, '#goneLeave');
  await stop('konfirmasi lepas dari hub', page, '#cfModal');
  await shut(page);
  await page.evaluate(() => { document.querySelector('#stTarget').value = '987654321'; document.querySelector('#stPass').value = 'x'; document.querySelector('#stForm').requestSubmit(); });
  await stop('tamu: menyambungkan', page, '#stStatus');
  await page.evaluate(() => window.shell.relay('status', '987654321', [REASONS.offline, true, 'offline']));
  await stop('tamu: sambungan gagal', page, '#stStatus');
  await tap(page, '.nav-item[data-view="all"]');
  await stop('tamu: daftar perangkat', page, '#allEmpty');
  await tap(page, '#sideAcct');
  await tap(page, '#authGo');
  await stop('akun: masuk', page, '#authErr');
  await tap(page, '[data-auth="register"]');
  await page.evaluate(() => { document.querySelector('#authEmail').value = 'gilang@contoh.id'; document.querySelector('#authPw').value = 'x'; });
  await tap(page, '#authGo');
  await stop('akun: daftar', page, '#authErr');
  await tap(page, '#authForgot');
  await stop('akun: lupa password', page, '#authModal');
  await tap(page, '#authGo');
  await waitFor(page, () => visible(page, '#authCode'));
  await tap(page, '#authGo');
  await stop('akun: kode dari email', page, '#authErr');
  await page.evaluate(() => { document.querySelector('#authCode').value = '123456'; document.querySelector('#authGo').click(); });
  await waitFor(page, () => visible(page, '#authPw2'));
  await page.evaluate(() => { document.querySelector('#authPw').value = 'kalimat-rahasia-baru'; document.querySelector('#authGo').click(); });
  await stop('akun: password baru dari kode', page, '#authPwErr');
  await shut(page);

  await local({ verify: 'acct' });
  await tap(page, '.nav-item[data-view="me"]');
  await stop('PC ini: hanya akun, tanpa komponen video', page, '#meVerifyNote');
  for (const ffmpeg of [{ state: 'downloading', pct: 40 }, { state: 'error', err: 'Realtek' }]) {
    await local({ ffmpeg });
    await tap(page, '.nav-item[data-view="me"]');
    await stop('PC ini: komponen video ' + ffmpeg.state, page, '#meNote');
  }
  await tap(page, '.nav-item[data-view="start"]');
  await stop('mulai sesi: hanya akun', page, '#stVerifyNote');
  const svc = { installed: true, running: true, agent: true };
  for (const [what, s] of [['berhenti', { ...svc, running: false }], ['versi lain', { ...svc, stale: true }], ['rusak', { ...svc, damaged: true }], ['tanpa pemilik', { ...svc, noOwner: true }], ['milik orang lain', { ...svc, otherOwner: true, ownerCmd: OWNER_CMD }]]) {
    st.service = s;
    await tap(page, '#mainMenu [data-go="set"]');
    await settled(page);
    await stop('layanan: ' + what, page, '#svcBanner');
  }
  for (const tab of ['umum', 'aman', 'net']) {
    await tap(page, '#vSet [data-tab="' + tab + '"]');
    await stop('tamu, pengaturan: ' + tab, page, '#vSet [data-pane="' + tab + '"]');
  }

  st.routes['/api/local/settings'] = (req, res, body, json) => json({}, 503);
  await tap(page, '#mainMenu [data-go="set"]');
  await stop('pengaturan: layanan lokal tidak menjawab', page, '#setDown');

  const own = prep(quiet(baseState()));
  own.peers = [];
  own.acct.hasKey = false; // akun dari versi lama
  own.guards = null; // hub versi lama
  const b = await ctx.open(own, watch);
  await tap(b.page, '.nav-item[data-view="all"]');
  await stop('daftar perangkat kosong', b.page, '#allEmpty');
  await tap(b.page, '.nav-item[data-view="fav"]');
  await stop('favorit kosong', b.page, '#allEmpty');
  await tap(b.page, '#sideAcct');
  await stop('menu akun versi lama', b.page, '#acctMenu');
  await tap(b.page, '#acctPwBtn');
  await stop('akun: buat password baru', b.page, '#authModal');
  await shut(b.page);
  await tap(b.page, '#mainMenu [data-go="set"]');
  await stop('pengaturan: akun versi lama', b.page, '#setRelayOld');
}

// Masuk dengan Google di aplikasi: tiap langkahnya, menu akun, dan dialog password akun sesudahnya
async function tourGoogle(ctx, prep, stop) {
  const st = prep(baseState()), mail = 'gilang@contoh.id', bare = { loggedIn: true, email: mail, hasKey: false, bare: true, google: true };
  let now = { step: '' };
  Object.assign(st, { acct: { loggedIn: false, email: '' } });
  Object.assign(st.local, { site: 'https://hub.contoh.id', hub: 'https://hub.contoh.id' });
  st.devices = [{ id: '444555666', name: 'PC-KANTOR', online: true, count: 0, last: 1, noKey: true }];
  st.routes = { ...st.routes };
  st.routes['/api/local/account'] = (req, res, body, json) => {
    if (req.method === 'GET') return json({ ...st.acct, googleOn: true });
    if (body.action === 'google') now = { step: body.aim ? 'sure' : 'wait', code: 'K7F-3QX' };
    if (body.action === 'google-stop') now = { step: '' };
    return json(/^google(-open|-state|-stop)?$/.test(body.action) ? now : st.acct);
  };
  const a = await ctx.open(st, watch), page = a.page;
  await tap(page, '#sideAcct');
  await stop('google: tombolnya', page, '#authGoogle');
  await tap(page, '#authGoogle');
  await stop('google: menunggu browser', page, '#authGCode');
  for (const [name, x, sel] of [['akun baru', { step: 'new', email: mail }, '#authRules'], ['akun yang sudah ada', { step: 'link', email: mail, noPw: false }, '#authPw'],
    ['akun Google lain', { step: 'link', email: mail, noPw: true }, '#authEmail'], ['gagal', { step: 'fail', error: goText('google.go', /googleOther:\s+\{403, "([^"]*)"/) }, '#authErr']]) {
    await page.evaluate(() => { document.querySelector('#authModal [data-close]').click(); document.querySelector('#sideAcct').click(); });
    await tap(page, '#authGoogle');
    await waitFor(page, () => visible(page, '#authGCode'));
    now = x;
    await waitFor(page, async () => !(await visible(page, '#authGCode')));
    await stop('google: ' + name, page, sel);
  }
  await shut(page);
  // sudah masuk lewat Google
  for (const noPw of [true, false]) {
    st.acct = { ...bare, ...(noPw ? { noPw } : {}) }; now = { step: '' };
    await page.reload(); await waitFor(page, () => page.evaluate(() => document.querySelectorAll('#devList .dev-item').length === 1));
    const what = noPw ? 'tanpa password akun' : 'password akun belum dimasukkan';
    await tap(page, '#sideAcct');
    await stop('google: menu akun, ' + what, page, '#acctMenu');
    await tap(page, '#acctPwBtn');
    await stop('google: password akun, ' + what, page, '#acpwModal');
    if (noPw) { await tap(page, '#acpwGoogle'); await waitFor(page, () => visible(page, '#acpwNew')); await stop('google: password akun yang pertama', page, '#acpwNew'); }
    await shut(page);
    await tap(page, '#mainMenu [data-go="set"]');
    await stop('google: pengaturan, ' + what, page, '#setGoogleDesc');
    await tap(page, '#setDelAcct');
    await stop('google: hapus akun, ' + what, page, '#acpwModal');
    await shut(page);
    if (!noPw) { await tap(page, '#setGoogleCut'); await stop('google: putuskan', page, '#acpwModal'); await shut(page); }
  }
}

// Situs hub di HP: layar sambutan, form masuk dengan tombol Google, kembali dari Google, password PC, dan halaman persetujuannya
async function tourGoogleWeb(ctx, prep, stop) {
  const small = { viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true };
  const inner = { ...ctx, open: (st, before, q) => { prep(st); Object.assign(st.pageOpts = st.pageOpts || {}, small); return ctx.open(st, async (pg) => { await watch(pg); await before(pg); }, q); } };
  const { page, H } = await openGoogle(inner, { step: 'link' });
  await stop('situs: sambutan', page, '#hello');
  await tap(page, '#helloUp');
  await stop('situs: daftar', page, '#authOther');
  await tap(page, '#authOtherGo');
  await stop('situs: masuk dengan Google', page, '#authGoogle');
  await tap(page, '#authGoogle');
  await waitFor(page, async () => (await visible(page, '#authBack').catch(() => false)) && await visible(page, '#authPw'), 8000);
  await stop('situs: sambungkan Google', page, '#authBack');
  H.step = ''; await page.reload();
  await waitFor(page, () => page.evaluate(() => document.querySelectorAll('#devList .dev-item').length === 1), 8000);
  await tap(page, '#sideAcct');
  await stop('situs: menu akun lewat Google', page, '#acctDel');
  await tap(page, '#devActions [data-act="go"]');
  await stop('situs: password PC diingat', page, '#pwRemember');
  const ask = async (look, hash, name, sel) => {
    const st = prep(baseState()); st.browser = true; st.pageOpts = { ...st.pageOpts, ...small };
    st.routes = { ...st.routes, '/google': (req, res) => { res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' }); res.end(fs.readFileSync(path.join(WEB, 'google.html'), 'utf8')); }, '/api/account/google/look': (req, res, b, json) => json(look) };
    const p = (await ctx.open(st, watch, 'google' + hash)).page;
    await stop('halaman Google: ' + name, p, sel);
  };
  const look = { app: 'app', name: 'PC-KANTOR', code: 'K7F-3QX', email: 'gilang@contoh.id', back: '/google/x/y', sure: false }, at = '#' + G_FLOW + '.' + G_TICKET;
  await ask(look, at, 'setuju', '#ggGo');
  await ask({ ...look, sure: true }, at, 'memastikan', '#ggGo');
  await ask({ ...look, why: 'denied', error: goText('google.go', /googleDenied:\s+\{400, "([^"]*)"/) }, at, 'dibatalkan', '#ggOther');
  for (const x of ['selesai', 'lanjut', 'gagal', 'habis']) await ask(look, '#' + x, x, '#ggTitle');
}

// Halaman awal browser di HP, dengan galatnya
async function tourStart(ctx, prep, stop) {
  const st = prep(baseState());
  st.storage = { ...st.storage, 'bd.recent': JSON.stringify([{ id: KANTOR, name: 'PC-KANTOR', t: Date.now() }]) };
  const bare = await ctx.open(phonePage(prep(baseState())), watch);
  await stop('halaman awal: hub tanpa installer', bare.page, '#dlHint');
  st.routes = { ...st.routes, '/dl/FarGrip-Setup.exe': (req, res) => { res.writeHead(200); res.end(); } };
  const { page } = await openSession(watched(phone(ctx)), st, { host: { reply: false } });
  await stop('halaman awal', page, '#dlLink');
  const send = (id, pw) => page.evaluate(([a, b]) => { document.querySelector('#fid').value = a; document.querySelector('#fpw').value = b; document.querySelector('#form').requestSubmit(); }, [id, pw]);
  await send('', '');
  await stop('halaman awal: tanpa ID', page, '#status');
  await send(KANTOR, '');
  await waitFor(page, () => page.evaluate(() => window.__ws.some((w) => w.readyState === 1)));
  await page.evaluate(() => window.__ws[0].push({ t: 'reject', reason: 'need-password' }));
  await stop('halaman awal: PC itu meminta password', page, '#status.err');
  await tap(page, '#fpwShow');
  await send(KANTOR, 'pw-pc-ini');
  await waitFor(page, () => page.evaluate(() => window.__ws.length > 1 && window.__ws[1].readyState === 1));
  await stop('halaman awal: menyambungkan', page, '#status');
  await page.evaluate(() => window.__ws[1].push({ t: 'error', reason: 'offline' }));
  await stop('halaman awal: sambungan gagal', page, '#status.err');
}
const watched = (ctx) => ({ open: (st, before, q) => ctx.open(st, async (pg) => { await watch(pg); if (before) await before(pg); }, q) });

// Jendela sesi: catatan, Pusat Kontrol beserta tiap submenu, statistik, layar privasi, dan Transfer file. hp = di browser HP
async function tourSession(ctx, prep, stop, hp) {
  const st = prep(baseState());
  fakeFeedback(st);
  if (!hp) fakeLocalFS(st, { 'C:\\': null, 'C:\\Users\\a\\Documents\\laporan.txt': 'L'.repeat(1500), 'C:\\Users\\a\\Documents\\Arsip': null });
  const { page } = await openSession(watched(hp ? phone(ctx) : ctx), st);
  if (hp) await page.evaluate((id) => { connect(id, '', 'wss://hub.contoh.id'); }, KANTOR);
  await waitFor(page, () => sessionUp(page), 8000);
  const info = { ...hostInfo('none'), caps: ['privacy', 'hostmute', 'lockafter', 'secure', 'fetch', 'fs'], monitors: [{ W: 1920, H: 1080, Primary: true }, { W: 1280, H: 1024 }] };
  info.settings = { ...info.settings, mode: '' };
  await ctrl(page, info);
  await stop('sesi', page, '#bar');
  await ctrl(page, { t: 'secure', on: true, agent: false, svc: 'none' });
  await stop('sesi: layar kunci di PC itu', page, '#secureNote');
  await ctrl(page, { t: 'secure', on: false }, { t: 'elev', on: true, app: 'Taskmgr', svc: 'stopped' }, { t: 'away', on: true });
  await stop('sesi: jendela Administrator, ditinggal', page, '#elevNote');
  await ctrl(page, { t: 'elev', on: false }, { t: 'away', on: false });
  for (const stall of ['dark', 'capture']) {
    await ctrl(page, { t: 'src', fps: 0, want: 60, stall });
    await stop('sesi: tidak ada gambar, ' + stall, page, '#stallNote');
  }
  await ctrl(page, { t: 'src', fps: 60, want: 60 });

  await page.evaluate(() => { document.querySelector('#lockHint').hidden = false; }); // mode game butuh kunci mouse sungguhan
  await stop('sesi: petunjuk mode game', page, '#lockHint');
  await page.evaluate(() => { document.querySelector('#lockHint').hidden = true; });
  if (hp) {
    await tap(page, '#ccBtn');
    await tap(page, '#bKeys');
    await stop('sesi: papan ketik HP', page, '#modBar');
    await page.evaluate(() => { document.querySelector('#kbd').blur(); document.querySelector('#modBar').hidden = true; });
  }

  await tap(page, '#ccBtn');
  await stop('Pusat Kontrol', page, '#ccMenu');
  const n = await page.$$eval('#ccMenu .cm-item > .cm', (l) => l.length);
  for (let i = 0; i < n; i++) {
    // jendela lebar: submenu terbuka selama ada fokus di dalamnya; layar kecil: dibuka dengan sentuhan
    const there = await page.evaluate(([k, touch]) => {
      const row = document.querySelectorAll('#ccMenu .cm-item > .cm')[k], path = [];
      if (touch && row.closest('.no-hp')) return false; // tidak ada di HP
      for (let e = row.parentElement; e && e.id !== 'ccMenu'; e = e.parentElement) if (e.classList.contains('cm-item')) path.unshift(e.firstElementChild);
      document.querySelectorAll('#ccMenu .cm-item.open').forEach((x) => x.classList.remove('open'));
      for (const e of path) if (touch) e.click(); else e.focus();
      return true;
    }, [i, hp]);
    if (there) await stop('Pusat Kontrol: submenu ' + (i + 1), page, '#ccMenu .cm-item:' + (hp ? 'is(.open)' : 'focus-within') + ' > .cm-sub');
  }
  for (const s of ['#bView', '#bFetch', '#bView', '[data-power="lock"]', '[data-power="restart"]', '[data-power="shutdown"]', '[data-combo^="ControlLeft,AltLeft"]']) await tap(page, s);
  await page.evaluate(() => {
    window.__pcs[0].getStats = async () => new Map([
      ['p', { type: 'candidate-pair', nominated: true, state: 'succeeded', currentRoundTripTime: 0.02, localCandidateId: 'l', remoteCandidateId: 'r' }],
      ['l', { type: 'local-candidate', candidateType: 'host' }], ['r', { type: 'remote-candidate', candidateType: 'prflx' }],
      ['v', { type: 'inbound-rtp', kind: 'video', bytesReceived: 9e6, framesDecoded: 90, frameWidth: 1920, frameHeight: 1080, framesPerSecond: 30, packetsLost: 1, framesDropped: 1, decoderImplementation: 'D3D11' }],
      ['a', { type: 'inbound-rtp', kind: 'audio', packetsLost: 0, packetsReceived: 100, totalSamplesReceived: 1000 }],
    ]);
  });
  await ctrl(page, { t: 'net', path: 'vpn', via: 'Tailscale', lan: false, near: true, kbps: 2000, max: 30000 });
  await tap(page, '#bStats');
  await waitFor(page, async () => (await page.textContent('#stats')).includes('\n'), 6000);
  await stop('sesi: statistik', page, '#stats');
  await tap(page, '#bStats');

  await tap(page, '#bSec');
  for (const s of ['#secMute', '#secLock']) await tap(page, s);
  for (const v of ['keep', 'touch', '']) { // keterangan tiap pilihannya
    await page.evaluate((x) => { const a = document.querySelector('#privAfter'); a.value = x; a.dispatchEvent(new Event('change', { bubbles: true })); }, v);
    await stop('jendela Keamanan ' + (v || 'biasa'), page, '#secModal');
  }
  await tap(page, '#privPrev');
  await stop('pratinjau layar privasi', page, '#privPreview');
  await tap(page, '#privPreview');
  await tap(page, '#privGrid [data-id="privacy"]');
  await ctrl(page, { t: 'privacy', ok: true, on: true, clicks: true, guard: true });
  if (hp) await tap(page, '#ccBtn'); // di HP lencananya di kepala panel
  await stop('sesi: layar privasi menyala', page, '#privBadge');
  if (hp) await tap(page, '#ccBtn');
  await tap(page, '#privEdit');
  await page.fill('#ovTitle', 'FarGrip'); // sama di kedua bahasa
  await stop('Sesuaikan: teks', page, '#secModal');
  await tap(page, '#ovBack');
  await tap(page, '#privGrid [data-id="new"]');
  await page.fill('#ovTitle', 'FarGrip');
  await page.setInputFiles('#ovFile', { name: 'a.png', mimeType: 'image/png', buffer: await pngOf(ctx.browser, 32, 18, '#1e5aa0') });
  await waitFor(page, () => page.$eval('#ovPicDel', (b) => !b.hidden));
  await stop('Sesuaikan: buatan sendiri', page, '#secModal');
  await tap(page, '#ovDel');
  await tap(page, '#privGrid [data-id="none"]');
  await ctrl(page, { t: 'privacy', ok: true, on: false });
  await tap(page, '#secModal [data-close]');

  await page.evaluate(() => { __fakeRemote({ 'D:\\': null, 'D:\\Kerja\\satu.txt': 'isi satu', 'D:\\Kerja\\Arsip': null }); });
  await tap(page, '#bFile');
  await waitFor(page, () => page.evaluate(() => FM.R.roots.length > 0));
  await fmIdle(page);
  await stop('Transfer file: drive', page, '#fm');
  await page.evaluate(() => Promise.all([FM.local ? fmGo(FM.L, 'C:\\Users\\a\\Documents') : 0, fmGo(FM.R, 'D:\\Kerja')]));
  await page.evaluate(() => { fmPick(FM.R, 1, {}); });
  await stop('Transfer file: folder', page, '#fm');
  await tap(page, '#fmR .fm-new');
  await waitFor(page, () => page.evaluate(() => FM.R.items.some((x) => x.name === 'Kerja'))); // folder barunya sudah jadi
  await fmIdle(page);
  await page.evaluate(() => fmGo(FM.R, 'D:\\Kerja\\Arsip'));
  await stop('Transfer file: folder kosong', page, '#fm .fm-empty');
  await page.evaluate(() => { fmClose(); FM.R.path = ''; });
  await ctrl(page, { ...info, caps: ['secure'], system: true });
  await tap(page, '#bFile');
  await stop('Transfer file: PC itu tanpa fitur ini', page, '#fm');
  await tap(page, '#fmClose');
  if (!hp) {
    await tap(page, '#bReport');
    await stop('laporan dari sesi', page, '#fbModal');
    await tap(page, '#fbForm [data-fbclose]');
  }
  await page.evaluate(() => { S.offAt = 0; }); // tur ini tadi menekan Shutdown: sambungan yang putus sesudahnya menutup jendelanya
  await failPc(page);
  await stop('sesi: menyambung ulang', page, '#waiting');
}

// Mikrofon & kamera: tiap keadaan di PC itu, dan tiap sebab mikrofon atau kamera di sini tidak bisa dipakai.
async function tourLend(ctx, prep, stop, hp) {
  const L = await openLend(watched(hp ? phone(ctx) : ctx), { st: prep(baseState()) }), { page } = L, at = (s) => 'mikrofon & kamera: ' + s;
  const state = (m) => L.host((x) => { Object.assign(window.__lend.state, x); window.__lend.tell(); }, m);
  await L.host(() => { Object.assign(window.__lend.state, { mic: 'missing', cam: 'missing' }); });
  await tap(page, '#bLend');
  await waitFor(page, () => visible(page, '#lendCamGet'));
  await stop(at('belum ada apa-apa'), page, '#lendMicGet');
  await page.evaluate(() => { document.querySelectorAll('#lend details').forEach((d) => { d.open = true; }); });
  await stop(at('cara memasang'), page, '#lendMicGet .lend-steps');
  await tap(page, '#lendMicPage');
  await page.evaluate(() => { document.querySelectorAll('#lend details').forEach((d) => { d.open = false; }); });
  for (const [name, m, sel] of [['kabelnya speaker, kamera bisa dipasang', { mic: 'speaker', cam: 'missing', add: true }, '#lendMicFix'], ['kabelnya speaker, suaranya terdengar sendiri', { self: true }, '#lendMicText'], ['sama, tanpa speaker lain', { mic: 'only' }, '#lendMicText'], ['kabelnya satu-satunya speaker, menunggu izin', { mic: 'only', cam: 'adding', self: false }, '#lendCamText'],
    ['kabelnya dibisukan', { mic: 'ready', quiet: 'muted' }, '#lendMicFix'], ['izin mikrofonnya mati', { quiet: 'denied' }, '#lendMicFix'], ['tidak bisa dipakai', { mic: 'failed', cam: 'failed', quiet: '' }, '#lendMicText'], ['kamera dipakai OBS', { mic: 'ready', cam: 'busy' }, '#lendCamText'], ['dipakai perangkat lain', { cam: 'ready', use: 'other' }, '#lendNote']]) {
    await state(m);
    await stop(at(name), page, sel);
    if (sel === '#lendMicFix') await tap(page, sel);
  }
  await state({ use: '' });
  for (const why of ['denied', 'failed']) { await L.host((w) => window.__lend.say({ a: 'added', why: w }), why); await stop(at('pemasangannya ' + why), page, '#lendNote'); }
  for (const e of ['NotFoundError', 'NotAllowedError', 'NotReadableError']) {
    for (const [kind, sw] of [['mic', '#lendMic'], ['cam', '#lendCam']]) {
      await page.evaluate(([k, n]) => { window.__deny[k] = n; }, [kind, e]);
      await tap(page, sw);
      await waitFor(page, () => page.evaluate((s) => document.querySelector(s).getAttribute('aria-checked') === 'false', sw));
      await stop(at(kind + ' ' + e), page, '#lendNote');
      await page.evaluate((k) => { window.__deny[k] = ''; }, kind);
    }
  }
  await tap(page, '#lendMic'); await tap(page, '#lendCam');
  await waitFor(page, () => page.evaluate(() => document.querySelector('#lendOwn').videoWidth > 0), 8000);
  await tap(page, '#lendMore summary');
  await stop(at('menyala'), page, '#lendCamUse');
  await page.evaluate(() => { for (const t of window.__tracks.filter((x) => x.readyState === 'live')) { Object.defineProperty(t, 'muted', { configurable: true, value: true }); t.dispatchEvent(new Event('mute')); } });
  await stop(at('dibisukan perangkatnya'), page, '#lendMicUse');
  await page.evaluate(() => { for (const t of window.__tracks.filter((x) => x.readyState === 'live')) { t.stop(); t.dispatchEvent(new Event('ended')); } });
  await stop(at('tercabut'), page, '#lendNote');
  for (const why of ['other', 'failed', 'ended', 'view']) {
    await L.host((w) => { window.__lend.refuse = w; }, why);
    await tap(page, '#lendMic');
    await waitFor(page, () => page.evaluate(() => document.querySelector('#lendMic').getAttribute('aria-checked') === 'false'));
    await stop(at('PC itu berhenti, ' + why), page, '#lendNote');
  }
}

async function tourTerminal(ctx, prep, stop) {
  const opts = { ticket: { id: KANTOR, password: '', name: 'PC-KANTOR', opts: { term: true } }, host: { channels: ['ctrl', 'term'] } };
  const wait = await openSession(watched(ctx), prep(baseState()), { ...opts, host: { ...opts.host, reply: false } });
  await stop('terminal: menyambungkan', wait.page, '#termWait');
  for (const end of ['texit', 'putus']) {
    const { page } = await openSession(watched(ctx), prep(baseState()), opts);
    await waitFor(page, () => page.evaluate(() => !!window.__term && S.connected), 8000);
    await ctrl(page, { t: 'info', host: 'PC-KANTOR', term: true });
    if (end === 'texit') await ctrl(page, { t: 'texit', code: 3 }); else await failPc(page);
    await waitFor(page, () => page.evaluate(() => { for (let i = 0; i < 9; i++) if (window.__term.buffer.active.getLine(i).translateToString(true)) return true; return false; }));
    await stop('terminal: ' + end, page, '#termWrap');
  }
}

const DESKTOP = { dasbor: tourDashboard, tamu: tourGuest, google: tourGoogle };
const PHONE = { 'halaman awal HP': tourStart, 'google di situs HP': tourGoogleWeb, 'sesi HP': (ctx, prep, stop) => tourSession(ctx, prep, stop, true), 'mikrofon & kamera HP': (ctx, prep, stop) => tourLend(ctx, prep, stop, true) };
const TOURS = { ...DESKTOP, ...PHONE, sesi: tourSession, 'mikrofon & kamera': tourLend, terminal: tourTerminal };

// Jalankan tur; see(layar, page) memeriksa tiap perhentian. Hasilnya nama semua perhentian.
async function tour(ctx, tours, prep, see) {
  const names = [];
  for (const go of Object.values(tours)) {
    // halaman tur yang sudah selesai ditutup, supaya tidak ikut berjalan di latar
    const opened = [], own = { ...ctx, open: async (...a) => { const x = await ctx.open(...a); opened.push(x); return x; } };
    await go(own, prep, async (name, page, sel) => {
      await waitFor(page, () => shows(page, sel));
      expect(await shows(page, sel), 'tur tidak sampai ke "' + name + '": ' + sel + ' tidak terlihat');
      await settled(page);
      names.push(name);
      await see(name, page);
    });
    for (const x of opened) await x.page.close();
  }
  return names;
}
const shows = (page, sel) => page.evaluate((s) => [...document.querySelectorAll(s)].some((e) => e.checkVisibility({ visibilityProperty: true }) && e.getClientRects().length > 0 && (e.textContent.trim() || e.offsetHeight > 0)), sel);

// ---------- yang terbaca di layar ----------
// Semua teks yang terlihat atau dibacakan pembaca layar: [tempat, teks]. Isi yang bukan teks antarmuka dilewati: data di
// pratinjau laporan, antrean diagnostik, dan keluaran terminal (baris pemberitahuan terminal dibaca dari isinya).
const readable = (page) => page.evaluate(() => {
  const out = [], ATTRS = ['title', 'aria-label', 'placeholder', 'alt', 'data-drop'];
  const root = document.documentElement, data = '[translate="no"], svg, script, style, .fb-kv, .fb-log, .xterm';
  const seen = (e) => e.checkVisibility({ visibilityProperty: true }) && e.getClientRects().length > 0 && !e.closest(data);
  const name = (e) => { const at = e.closest('[id]'); return (at ? '#' + at.id + (at === e ? '' : ' ') : '') + (at === e ? '' : e.localName); };
  const flat = (s) => s.replace(/\s+/g, ' ').trim();
  const add = (e, what, s) => { if (s && flat(s)) out.push([name(e) + what, flat(s)]); };
  const css = (e, side) => { const c = getComputedStyle(e, side).content; return /^"/.test(c) ? c.slice(1, -1) : ''; };
  const drawn = [];
  for (const e of document.body.querySelectorAll('*')) {
    if (!seen(e)) continue;
    for (const n of e.childNodes) if (n.nodeType === 3) add(e, '', n.nodeValue);
    for (const a of ATTRS) add(e, '[' + a + ']', e.getAttribute(a));
    if (e.localName === 'select') for (const o of e.options) if (o.hasAttribute('value')) { add(e, ' option', o.text); add(e, ' option[title]', o.title); }
    if (e.matches('textarea, input:not([type]), input[type=text], input[type=email]')) add(e, ' (isi)', e.value);
    for (const side of ['::before', '::after']) if (css(e, side)) drawn.push([e, side, css(e, side)]);
  }
  // teks dari CSS tidak bisa diberi tanda: yang tidak berubah saat bahasanya Indonesia belum punya aturan :lang(en)
  const lang = root.lang;
  root.lang = 'id';
  for (const [e, side, s] of drawn) if (css(e, side) === s) add(e, side, s);
  root.lang = lang;
  if (document.title) out.push(['judul halaman', document.title]);
  for (const m of window.__posts) if (m && m.cmd === 'title' && m.text) out.push(['judul jendela', m.text]);
  for (const t of window.__toasts.splice(0)) for (const s of t) out.push(['toast', flat(s)]);
  if (window.__term) {
    const b = window.__term.buffer.active;
    let line = '';
    for (let i = 0; i < b.length; i++) { const l = b.getLine(i); line = l.isWrapped ? line + l.translateToString(false) : l.translateToString(true); if (!(b.getLine(i + 1) || {}).isWrapped && line.trim()) out.push(['terminal', flat(line)]); }
  }
  return out;
});

// ---------- tanda ----------
// Katalog sungguhan dengan tiap potongan Inggrisnya di dalam ⟦ ⟧. Isian {nama} tetap di luar tanda, jadi kata Indonesia
// yang disisipkan ke dalam kalimat Inggris ikut ketahuan.
const mark = (s) => s.split(/(\{[A-Za-z_]\w*\})/).map((x, i) => (i % 2 || !/\p{L}/u.test(x) ? x : '⟦' + x + '⟧')).join('');
function catalogs(wrap = (s) => s) {
  const out = {}, both = (v) => (Array.isArray(v) ? v.map(wrap) : wrap(v));
  for (const n of ALL) {
    const c = parseCatalog(n, fs.readFileSync(path.join(WEB, 'i18n-en-' + n + '.js'), 'utf8'));
    expect(!c.problems.length, c.problems.join('; '));
    const table = (m) => Object.fromEntries([...m].map(([k, v]) => [k, both(v)]));
    out[n] = n === 'host' ? [table(c.host), c.patterns.map(([id, en]) => [id, wrap(en)])] : table(c.ui);
  }
  return out;
}
// Yang boleh berada di luar tanda: nama contoh di tes ini, alamat, versi, satuan, tombol, dan istilah teknis.
const FIXTURES = ['Raspberry Pi', 'Kartu Kabel Uji', 'Kartu Nirkabel Uji', 'Ethernet', 'Wi-Fi', 'NAS', 'PC-KANTOR', 'PC-DAPUR', 'PC-RUMAH', 'PC-GUDANG', 'PC-INI', 'gilang@contoh.id', 'gilang', 'pw-pc-ini', 'Discord', 'notepad', 'BD-20261218-K3F9QZ', 'Realtek',
  'laporan.txt', 'satu.txt', 'Kerja', 'Arsip', 'hub.contoh.id', 'desk.domainmu.com', 'h264_nvenc', 'D3D11',
  'CABLE Output (VB-Audio Virtual Cable)', 'OBS Virtual Camera', 'Fake Default Audio Input', 'Fake Audio Input 1', 'Fake Audio Input 2', 'fake_device_0'];
const TECH = ['FarGrip', 'Windows', 'PowerShell', 'Relay', 'LAN', 'P2P', 'VPN', 'Tailscale', 'ID', 'Mbps', 'fps', 'FPS', 'ms', 'px', 'KB', 'MB', 'GB', 'RED', 'WebView2', 'rtt', 'AFK',
  'Ctrl', 'Alt', 'Shift', 'Win', 'Esc', 'Enter', 'Tab', 'Del', 'Delete', 'End', 'Ins', 'PgUp', 'PgDn', 'PrtSc', 'Backspace', 'F\\d+'];
const ADDRESS = /\b\w+:\/\/[^\s"]+|\bturn:[^\s"]+|\b[A-Z]:(\\[^\s"]*)?|\b[\w.]+@[\w.]+/g;
const DATE = /\b\d{1,2} (Jan|Feb|Mar|Apr|May|June?|July?|Aug|Sept?|Oct|Nov|Dec) \d{4}\b/g; // tanggal en-GB
const TECHNICAL = new RegExp('(?<![\\p{L}\\d_])(' + TECH.join('|') + ')(?![\\p{L}\\d_])', 'gu');
// sisa teks sesudah semua yang bertanda dan yang boleh dibuang; '' = tidak ada kata yang tertinggal
function leftover(text) {
  if (technical(text)) return ''; // hiasan dan nama yang juga tidak lewat tr(), mis. isi preset privasi "Terminal"
  let s = text.replace(/⟦[^⟦⟧]*⟧/g, ' ').replace(OWNER_CMD, ' ').replace(ADDRESS, ' ').replace(DATE, ' ');
  for (const f of FIXTURES) s = s.split(f).join(' ');
  s = s.replace(TECHNICAL, ' ').replace(/\s+/g, ' ').trim();
  return /\p{L}{2}/u.test(s) ? s : '';
}

// ---------- tata letak ----------
// Tombol, tab, judul, dan pil yang terpotong, bertumpuk, atau keluar jendela: { jalur elemennya: [teks, sebab] }; sebab '' = utuh.
// Yang bisa dicapai dengan menggulir tidak dihitung terpotong.
const layout = (page) => page.evaluate(async () => {
  await document.fonts.ready;
  for (const a of document.getAnimations()) { const t = a.effect && a.effect.getComputedTiming(); if (t && t.endTime !== Infinity) a.finish(); }
  const out = {}, cs = (e) => getComputedStyle(e);
  const spot = (e) => { const p = []; for (; e && e !== document.body; e = e.parentElement) { if (e.id) { p.unshift('#' + e.id); break; } p.unshift(e.localName + ':nth-child(' + ([...e.parentElement.children].indexOf(e) + 1) + ')'); } return p.join(' > '); };
  const words = (e) => { // kotak yang memuat semua teks di dalam e
    let b = null;
    const w = document.createTreeWalker(e, NodeFilter.SHOW_TEXT);
    for (let n = w.nextNode(); n; n = w.nextNode()) {
      if (!n.nodeValue.trim() || !n.parentElement.checkVisibility({ visibilityProperty: true })) continue;
      const g = document.createRange(); g.selectNodeContents(n);
      for (const r of g.getClientRects()) b = b ? { l: Math.min(b.l, r.left), t: Math.min(b.t, r.top), r: Math.max(b.r, r.right), b: Math.max(b.b, r.bottom) } : { l: r.left, t: r.top, r: r.right, b: r.bottom };
    }
    return b;
  };
  const scrolls = (v) => v === 'auto' || v === 'scroll', hides = (v) => v === 'hidden' || v === 'clip';
  function why(e) {
    for (const d of [e, ...e.querySelectorAll('*')]) { // teks yang dipotong kotaknya sendiri, juga dengan "…"
      if (d.closest('svg') || !d.textContent.trim() || !d.checkVisibility()) continue;
      const s = cs(d);
      if ((hides(s.overflowX) && d.scrollWidth > d.clientWidth + 1) || (hides(s.overflowY) && d.scrollHeight > d.clientHeight + 2)) return 'teksnya terpotong';
    }
    const o = e.getBoundingClientRect(), t = words(e);
    if (t && !/^h\d$/.test(e.localName) && (t.l < o.left - 1 || t.r > o.right + 1 || t.t < o.top - 2 || t.b > o.bottom + 2)) return 'teksnya keluar dari kotaknya';
    let b = { l: Math.min(o.left, t ? t.l : o.left), t: Math.min(o.top, t ? t.t : o.top), r: Math.max(o.right, t ? t.r : o.right), b: Math.max(o.bottom, t ? t.b : o.bottom) };
    let pos = cs(e).position, x = true, y = true; // x, y: masih harus muat di arah itu
    for (let a = e.parentElement; a && a !== document.documentElement && pos !== 'fixed'; a = a.parentElement) {
      const s = cs(a);
      if (pos === 'absolute' && s.position === 'static') continue; // leluhur ini bukan wadahnya
      const r = a.getBoundingClientRect();
      if (a !== document.body) {
        if (scrolls(s.overflowX) && a.scrollWidth > a.clientWidth) x = false;
        else if (x && hides(s.overflowX) && (b.l < r.left - 1 || b.r > r.right + 1)) return 'terpotong ' + spot(a);
        if (scrolls(s.overflowY) && a.scrollHeight > a.clientHeight) y = false;
        else if (y && hides(s.overflowY) && (b.t < r.top - 1 || b.b > r.bottom + 1)) return 'terpotong ' + spot(a);
      }
      if (!x && !y) return '';
      pos = s.position;
    }
    const page = document.scrollingElement, down = page.scrollHeight > innerHeight + 1 && !hides(cs(document.body).overflowY) && !hides(cs(page).overflowY) && pos !== 'fixed';
    if (x && (b.l < -1 || b.r > innerWidth + 1)) return 'keluar jendela ke samping';
    if (y && !down && (b.t < -1 || b.b > innerHeight + 1)) return 'keluar jendela ke atas / bawah';
    return '';
  }
  const list = [...document.querySelectorAll('button, [role="tab"], h1, h2, h3, h5, .pill, .chip, .badge')]
    .filter((e) => e.checkVisibility({ visibilityProperty: true }) && e.getClientRects().length && !e.closest('#toast'));
  // bertumpuk: teksnya menimpa tombol lain di lapisan yang sama (menu dan dialog memang menutupi yang di bawahnya)
  const boxes = list.map((e) => { const b = e.getBoundingClientRect(); return { e, b: words(e) || { l: b.left, t: b.top, r: b.right, b: b.bottom }, on: e.closest('.modal, .pop, .cm-sub, .cmenu, .fm, .lend') }; });
  const over = (p) => { const q = boxes.find((x) => x.e !== p.e && x.on === p.on && !x.e.contains(p.e) && !p.e.contains(x.e) && Math.min(x.b.r, p.b.r) - Math.max(x.b.l, p.b.l) > 2 && Math.min(x.b.b, p.b.b) - Math.max(x.b.t, p.b.t) > 2); return q ? 'bertumpuk dengan ' + spot(q.e) : ''; };
  for (const p of boxes) out[spot(p.e)] = [(p.e.textContent.trim() || p.e.title).replace(/\s+/g, ' ').slice(0, 60), why(p.e) || over(p)];
  return out;
});
const SIZES = [{ width: 1200, height: 780 }, { width: 640, height: 440 }];

const SCENARIOS = {
  // Di jendela aplikasi bahasanya dari aplikasi (bdLangInit), apa pun bahasa perangkatnya; halaman PC di LAN mengikuti browsernya pada
  // kunjungan pertama. Tanpa Inggris tidak ada katalog yang diunduh.
  async 'bawaan: bahasa perangkat hanya untuk halaman PC di LAN'(ctx) {
    for (const [st, hint, locale, want] of [[baseState(), 'id', 'en-US', 'id'], [baseState(), 'en', 'id-ID', 'en'], [phonePage(baseState()), null, 'id-ID', 'id'], [phonePage(baseState()), null, 'en-US', 'en']]) {
      st.pageOpts = { locale };
      const { page, asked } = await open(ctx, st, undefined, async (pg) => { if (hint) await pg.addInitScript((h) => { window.bdLangInit = h; }, hint); });
      const what = JSON.stringify([hint, locale]);
      expect((await page.evaluate(() => navigator.language)) === locale, 'halaman uji berbahasa lain, ' + what);
      await isLang(page, want, 'halaman, ' + what);
      expect(!asked.length === (want === 'id'), 'katalog diminta, ' + what + ': ' + asked);
      expect((await page.textContent('#go')) === (want === 'id' ? 'Sambungkan' : 'Connect'), 'teks, ' + what + ': ' + await page.textContent('#go'));
    }
  },

  // Baris di Pengaturan dan dua tombol di halaman awal browser: bisa dipakai siapa saja, dan namanya dikenali dalam bahasa
  // mana pun. Tombolnya cukup dengan keyboard, dan terbaca di tema terang dan gelap.
  async 'bawaan: pilihan bahasa bisa dipakai'(ctx) {
    for (const st of [baseState(), english(baseState())]) {
      const { page } = await open(ctx, st);
      await tap(page, '#mainMenu [data-go="set"]');
      await waitFor(page, () => visible(page, '#setLang'));
      const row = await page.$eval('#setLang', (e) => ({ off: e.disabled, v: [...e.options].map((o) => o.value + '=' + o.text).join(), label: e.closest('.set-row').querySelector('b').textContent, aria: e.getAttribute('aria-label'), soon: !!e.closest('.set-row').querySelector('.soon') }));
      expect(!row.off && !row.soon && row.label === 'Bahasa / Language' && row.aria === row.label && row.v === 'id=Bahasa Indonesia,en=English', 'baris bahasa: ' + JSON.stringify(row));
    }
    const { page } = await open(ctx, phonePage(baseState()));
    expect(await visible(page, '#home .langpick'), 'tombol bahasa tidak tampil');
    for (const theme of ['light', 'dark']) {
      await page.emulateMedia({ colorScheme: theme });
      await waitFor(page, () => page.evaluate((t) => document.documentElement.dataset.theme === t, theme));
      const bad = await contrastIssues(page, '#home .langpick', 4.5);
      expect(!bad.length, 'kontras tombol bahasa, tema ' + theme + ': ' + bad.join(' | '));
    }
    const at = () => page.evaluate(() => document.activeElement.dataset.lang || '');
    await page.focus('#go');
    for (let i = 0; i < 12 && (await at()) !== 'en'; i++) await page.keyboard.press('Tab');
    expect((await at()) === 'en' && await page.evaluate(() => getComputedStyle(document.activeElement).outlineStyle !== 'none'), 'tombol English tidak terjangkau dengan Tab, atau fokusnya tidak terlihat');
    await Promise.all([page.waitForNavigation({ timeout: 5000 }), page.keyboard.press('Enter')]);
    await settled(page);
    await isLang(page, 'en', 'sesudah Enter di tombol English');
    expect((await page.textContent('#go')) === 'Connect', 'teks: ' + await page.textContent('#go'));
  },

  async 'inggris: dipasang sekaligus sebelum skrip lain'(ctx) {
    const st = serve(english(phonePage(baseState())), {
      html: { Sambungkan: 'Connect', 'ID perangkat': 'Device ID', 'Tampilkan password': 'Show password', 'Terakhir dipakai': 'Recent',
        'Bahasa Indonesia': 'SALAH', 30: 'SALAH' },
    });
    const { page, asked } = await open(ctx, st);
    expect(asked.join() === NAMES.join(), 'katalog yang diminta: ' + asked);
    await isLang(page, 'en', 'halaman');
    const t = await page.evaluate(() => ({
      go: document.querySelector('#go').textContent, label: document.querySelector('label:has(#fid)').firstChild.nodeValue, fid: !!document.querySelector('label > #fid'),
      show: document.querySelector('#fpwShow').getAttribute('aria-label'), h2: document.querySelector('#recent h2').textContent,
      pick: document.querySelector('.langpick [data-lang=id]').textContent, fps: document.querySelector('#qFps option').value,
      sub: document.querySelector('.sub').textContent, js: tr('Sambungkan'),
    }));
    expect(t.go === 'Connect' && t.js === 'Connect' && t.label === 'Device ID ' && t.fid && t.show === 'Show password' && t.h2 === 'Recent', 'terjemahan: ' + JSON.stringify(t));
    expect(t.pick === 'Bahasa Indonesia' && t.fps === '30' && /^Masukkan ID/.test(t.sub), 'yang harus dibiarkan ikut berubah: ' + JSON.stringify(t));
  },

  // Katalog 404, katalog rusak, atau i18n-dom.js tidak sampai: seluruh halaman Indonesia, dan terlihat
  async 'inggris: satu katalog hilang, halaman tetap Indonesia'(ctx) {
    const broken = [['i18n-en-host.js', gone], ['i18n-en-html.js', gone], ['i18n-en-misc.js', js("bdLang.add('en', 'app', {}); bdLang.add('en', 'app', {});")], ['i18n-dom.js', gone]];
    for (const [file, answer] of broken) {
      const st = serve(english(baseState()), { html: { Sambungkan: 'Connect', Pengaturan: 'Settings' } });
      st.routes['/' + file] = answer;
      const { page } = await open(ctx, st);
      await isLang(page, 'id', file);
      expect(await visible(page, '#shell'), file + ': dasbor tidak tampil');
      expect((await page.textContent('#go')) === 'Sambungkan' && (await page.evaluate(() => tr('Sambungkan'))) === 'Sambungkan', file + ': setengah Inggris');
    }
  },

  // i18n-dom.js tertahan: teks Indonesia tidak sempat tampil, tapi sesudah 4 detik halaman tidak dibiarkan kosong lagi
  async 'inggris: isi halaman ditahan, paling lama 4 detik'(ctx) {
    const st = serve(english(phonePage(baseState())), { html: { Sambungkan: 'Connect' } });
    let release;
    const held = new Promise((ok) => { release = ok; });
    st.routes['/i18n-dom.js'] = async (req, res) => { await held; js('bdLang.commit();')(req, res); };
    let pg;
    const opened = open(ctx, st, undefined, async (p) => { pg = p; });
    // keadaan #home selama i18n-dom.js belum sampai; null = #home atau CSS-nya belum ada
    const home = () => pg.evaluate(() => { const h = document.querySelector('#home'); return h && document.styleSheets.length > 1 ? getComputedStyle(h).visibility : null; }).catch(() => null);
    const wait = async (want, ms) => { for (let t = 0; t < ms && (await home()) !== want; t += 50) await new Promise((r) => setTimeout(r, 50)); return home(); };
    let first, later;
    try {
      while (!pg) await new Promise((r) => setTimeout(r, 10));
      for (let t = 0; t < 3000 && !(first = await home()); t += 20) await new Promise((r) => setTimeout(r, 20));
      later = await wait('visible', 8000);
    } finally { release(); }
    const { page } = await opened;
    expect(first === 'hidden', 'halaman tampil sebelum bahasanya dipasang: ' + first);
    expect(later === 'visible', 'halaman tetap kosong selama i18n-dom.js tidak dijawab');
    await isLang(page, 'en', 'sesudah i18n-dom.js sampai');
  },

  // Katalog yang tidak pernah dijawab menahan <head>: halaman dimuat ulang sekali, dalam bahasa Indonesia
  async 'inggris: katalog tidak pernah dijawab, halaman Indonesia tampil'(ctx) {
    const st = serve(english(baseState()), {});
    st.routes['/i18n-en-misc.js'] = () => {};
    let loads = 0;
    const { page, asked } = await open(ctx, st, undefined, async (pg) => { pg.on('request', (r) => { if (r.isNavigationRequest()) loads++; }); });
    await waitFor(page, () => visible(page, '#shell'), 8000);
    await isLang(page, 'id', 'halaman');
    expect(await visible(page, '#shell') && (await page.textContent('#go')) === 'Sambungkan', 'dasbor tidak tampil');
    await page.waitForTimeout(4300); // batas waktunya sekali lagi: tidak dimuat ulang terus
    expect(loads === 2 && asked.length === NAMES.length, 'dimuat ' + loads + ' kali, katalog diminta: ' + asked);
    expect((await page.evaluate(() => sessionStorage.length + localStorage.getItem('bd.lang'))) === '0en', 'tandanya tersisa, atau pilihannya hilang');
  },

  // Dasbor mengenali sebabnya dari kode; kalimat jendela sesi boleh berbahasa lain
  async 'kode: password salah membuka dialog password lagi'(ctx) {
    const wrong = await (async () => { const { page } = await open(ctx, baseState()); return page.evaluate(() => REASONS['bad-password']); })();
    for (const [what, args, ask] of [
      ['kode dengan kalimat lain', ['Wrong password', true, 'bad-password'], true],
      ['tanpa kode (jendela sesi versi lama)', [wrong, true], true],
      ['kode tidak dikenal', ['Something new', true, 'kode-baru'], false],
    ]) {
      const st = baseState();
      st.acct = { loggedIn: true, email: 'a@contoh.id', hasKey: false };
      st.storage = { 'bd.devices': JSON.stringify([{ id: '444555666', name: 'PC-KANTOR', last: 5, quick: [], pw: 'rahasia' }]) };
      const { page } = await open(ctx, st);
      const kept = async () => (await stored(page)).some((d) => d.id === '444555666' && (d.pw || d.pwEnc));
      await waitFor(page, kept);
      await page.click('#preview'); // password tersimpan: jendela sesi langsung dibuka
      expect(await kept() && !(await visible(page, '#pwModal')), what + ': password tersimpan tidak dipakai');
      await page.evaluate((a) => window.shell.relay('status', '444555666', a), args);
      expect((await visible(page, '#pwModal')) === ask, what + ': dialog password ' + (ask ? 'tidak terbuka' : 'terbuka'));
      if (ask) {
        expect((await page.textContent('#pwErr')) === 'Password salah, coba lagi.', what + ': ' + await page.textContent('#pwErr'));
        await waitFor(page, async () => !(await kept()));
        expect(!(await kept()), what + ': password yang salah masih tersimpan');
      } else expect((await page.textContent('#toast')).includes('Something new') && await kept(), what + ': ' + await page.textContent('#toast'));
    }
  },

  async 'kode: sebab lain memakai kalimat dasbor sendiri'(ctx) {
    const st = baseState();
    const { page } = await open(ctx, st);
    await page.click('#preview');
    await page.fill('#pwInput', 'uji');
    await page.click('#pwForm button[type=submit]');
    await page.evaluate(() => window.shell.relay('status', '444555666', ['Sign in again', true, 'acct-login']));
    expect(await visible(page, '#pwModal') && await page.evaluate(() => document.querySelector('#pwErr').textContent === REASONS['acct-login']), 'dialog password: ' + await page.textContent('#pwErr'));
    await page.click('#pwModal [data-close]');
    for (const name of ['status', 'ended']) { // PC lain yang mengaku PC itu: dialog, bukan toast
      await page.evaluate((n) => window.shell.relay(n, '444555666', n === 'status' ? ['Someone else', true, 'acct-other'] : ['Someone else', 'acct-other']), name);
      expect(await visible(page, '#imModal'), name + ': dialog tidak terbuka');
      await page.click('#imModal [data-close]');
    }
  },

  async 'kode: jendela sesi mengirim kodenya ke dasbor'(ctx) {
    const { page } = await openSession(ctx, baseState(), { host: { reply: false } });
    await waitFor(page, () => page.evaluate(() => window.__ws.some((w) => w.readyState === 1)));
    await page.evaluate(() => window.__ws[0].push({ t: 'error', reason: 'offline' }));
    const sent = async () => (await relays(page)).find((x) => x.name === 'status');
    await waitFor(page, sent);
    const s = await sent();
    expect(s && s.args[1] === true && s.args[2] === 'offline' && s.args[0] === await page.evaluate(() => REASONS.offline), 'kabar ke dasbor: ' + JSON.stringify(s));
    // sesi yang sudah jalan lalu diputus orang di PC itu: kabar "ended"
    const b = await openSession(ctx, baseState());
    await waitFor(b.page, () => sessionUp(b.page));
    await b.page.evaluate(() => window.__pcs[0].dcs.ctrl.push({ t: 'bye', reason: 'diputus dari PC ini' }));
    const ended = async () => (await relays(b.page)).find((x) => x.name === 'ended');
    await waitFor(b.page, ended);
    const e = await ended();
    expect(e && e.args[0] === await b.page.evaluate(() => REASONS['diputus dari PC ini']) && e.args[1] === 'diputus dari PC ini', 'kabar "ended": ' + JSON.stringify(e));
  },

  // Pesan galat dari Go: lewat localPost dan lewat pushFile (yang mengambil jawabannya sendiri)
  async 'teks dari aplikasi diterjemahkan saat tiba'(ctx) {
    for (const lang of ['id', 'en']) {
      const st = serve(baseState(), { host: [{ 'Folder tidak ada': 'No such folder' }, [['Gagal menyimpan: {rest}', 'Could not save: {rest}']]] });
      if (lang === 'en') english(st);
      for (const u of ['/api/local/feedback', '/api/local/push']) st.routes[u] = (req, res, body, json) => json({ error: 'Gagal menyimpan: Folder tidak ada' }, 400);
      const { page } = await open(ctx, st);
      const want = lang === 'en' ? 'Could not save: No such folder' : 'Gagal menyimpan: Folder tidak ada';
      const got = await page.evaluate(async () => (await localPost('/api/local/feedback')).error);
      expect(got === want, lang + ' localPost: ' + got);
      await page.evaluate(() => document.querySelector('.lb-push').onclick());
      await waitFor(page, async () => (await page.textContent('#toast')) === want);
      expect((await page.textContent('#toast')) === want, lang + ' pushFile: ' + await page.textContent('#toast'));
    }
  },

  // Bahasa diganti dari dasbor (dokumen lain ber-origin sama; di sini iframe): jendela sesi yang terbuka tidak berubah
  async 'jendela sesi: bahasanya tetap selama terbuka'(ctx) {
    const { page } = await openSession(ctx, baseState(), { host: { reply: false } });
    const text = () => page.evaluate(() => document.querySelector('#session').textContent);
    const before = await text();
    await page.evaluate(async () => {
      const f = document.createElement('iframe'); f.src = '/style.css'; f.hidden = true;
      const loaded = new Promise((r) => { f.onload = r; });
      document.body.append(f); await loaded;
      f.contentWindow.localStorage.setItem('bd.lang', 'en');
      f.remove();
    });
    await page.waitForTimeout(100);
    expect((await page.evaluate(() => localStorage.getItem('bd.lang'))) === 'en', 'pilihan tidak tersimpan');
    await isLang(page, 'id', 'jendela sesi');
    expect((await text()) === before, 'teks jendela sesi berubah');
  },

  // Tur dalam bahasa Indonesia: tiap perhentian terbuka, jadi pemeriksaan ketat di bawah tidak melewatkan layar
  async 'tur: semua layar bisa dibuka'(ctx) {
    const names = await tour(ctx, TOURS, (st) => st, async (name, page) => { expect((await readable(page)).length > 0, name + ': tidak ada teks yang terbaca'); });
    expect(new Set(names).size > 90, 'tur hanya ' + names.length + ' perhentian');
  },

  // Alat ukur skenario ketat, pada contoh yang jelas benar dan jelas salah
  async 'alat uji: teks tanpa tanda dan tombol terpotong ditemukan'(ctx) {
    expect(mark('Connect to {name} (ID {id})') === '⟦Connect to ⟧{name}⟦ (ID ⟧{id})' && mark('{n}%') === '{n}%', 'tanda: ' + mark('Connect to {name} (ID {id})'));
    for (const ok of ['⟦Connect to ⟧PC-KANTOR', 'PC-KANTOR · Tailscale', '1920×1080 · 60 fps', 'Ctrl+Alt+F12', 'C:\\Users\\a\\Pictures', 'https://hub.contoh.id', '12 ms', '06 Dec 2025, 13:46']) expect(!leftover(ok), 'dilaporkan padahal benar: ' + ok + ' -> ' + leftover(ok));
    for (const bad of ['Sambungkan', 'kemarin', '⟦Last connected ⟧kemarin', 'PC ini', 'Relay menunggu', '06 Des 2025, 13.46']) expect(leftover(bad), 'tidak dilaporkan: ' + bad);
    const { page } = await open(ctx, serve(english(phonePage(baseState())), {}), undefined, watch);
    await page.evaluate(() => {
      const d = document.createElement('div');
      d.id = 'uji';
      d.innerHTML = '<style>#uji button { width: 90px; height: 30px; padding: 0; border: 0; } #u1 { overflow: hidden; white-space: nowrap; text-overflow: ellipsis; } #u2 { white-space: nowrap; }'
        + ' #u3 { position: absolute; left: 340px; } #u4 { margin-left: -90px; } #u5 { height: 20px; overflow: hidden; } #u6 { height: 20px; overflow: auto; } .u8::before { content: "Mati"; } .u9::before { content: "Mati"; } .u9:lang(en)::before { content: "Off"; }</style>'
        + '<button id="u0">Pas</button><button id="u1">Teks yang terlalu panjang</button><button id="u2">Teks yang terlalu panjang</button><button id="u3">Luar</button><br><button id="uA">Kiri</button><button id="u4">Kanan</button>'
        + '<div id="u5"><br><button>Bawah</button></div><div id="u6"><br><button id="u7">Gulir</button></div><i class="u8"></i><i class="u9"></i>'
        + '<p hidden>Tersembunyi</p><p translate="no">Dilewati</p><img alt="Alt gambar"><select title="Judul pilihan"><option value="a">Satu pilihan</option></select>';
      document.querySelector('#home').append(d);
    });
    const seen = (await readable(page)).filter(([w]) => /^#u/.test(w)).map(([, t]) => t);
    for (const want of ['Pas', 'Alt gambar', 'Judul pilihan', 'Satu pilihan', 'Mati']) expect(seen.includes(want), 'tidak terbaca: ' + want + ' di ' + JSON.stringify(seen));
    expect(!seen.some((t) => /Tersembunyi|Dilewati|Off/.test(t)) && seen.filter((t) => t === 'Mati').length === 1, 'terbaca padahal tidak perlu: ' + JSON.stringify(seen));
    const cut = await layout(page), bad = Object.keys(cut).filter((k) => /#u/.test(k) && cut[k][1]).map((k) => k.slice(0, 3)).sort().join();
    expect(bad === '#u1,#u2,#u3,#u4,#u5,#uA', 'yang dianggap terpotong: ' + bad + ' ' + JSON.stringify(Object.entries(cut).filter(([k]) => /#u/.test(k))));
  },

  // Teks index.html tanpa versi Inggris, menurut penjelajah yang juga dipakai halamannya (bdLang.scan). Daftarnya baru
  // mengikat di mode ketat; entri yang teksnya sudah tidak ada di markup juga dilaporkan.
  async 'statis: tiap teks di index.html punya versi Inggris'(ctx) {
    const { page } = await open(ctx, baseState());
    const list = await page.evaluate(async () => {
      const doc = new DOMParser().parseFromString(await (await fetch('/index.html')).text(), 'text/html'), out = [];
      bdLang.scan(doc.documentElement, (n, attr, key, c) => { if (/\p{L}/u.test(key)) out.push([key, c]); });
      return out;
    });
    expect(list.length > 300, 'penjelajah hanya menemukan ' + list.length + ' teks');
    const { ui, problems } = parseCatalog('html', fs.readFileSync(path.join(WEB, 'i18n-en-html.js'), 'utf8'));
    expect(!problems.length, problems.join('; '));
    const keyOf = ([key, c]) => (c && ui.has('[' + c + '] ' + key) ? '[' + c + '] ' + key : key);
    const used = new Set(list.map(keyOf));
    const bad = [...used].filter((k) => typeof ui.get(k) !== 'string').map((k) => 'tanpa versi Inggris: ' + k)
      .concat([...ui.keys()].filter((k) => !used.has(k)).map((k) => 'tidak ada lagi di index.html: ' + k));
    if (STRICT) expect(!bad.length, bad.length + ' teks\n        ' + bad.join('\n        '));
    else if (bad.length) console.log('peringatan: ' + bad.length + ' teks index.html belum beres (daftarnya: BD_I18N_STRICT=1 node tests/ui/i18n.js statis)');
  },
};

// Skenario ketat: hanya dengan BD_I18N_STRICT=1, seperti di gerbang dan CI
const STRICT_SCENARIOS = {
  // Tur dengan katalog bertanda: tiap teks yang terbaca harus berada di dalam tanda, dan tidak ada kunci yang dicari
  // tapi belum ada di katalog.
  async 'ketat: tidak ada teks Indonesia di tur'(ctx) {
    const cats = catalogs(mark), bad = new Map();
    const say = (where, text) => { if (!bad.has(text)) bad.set(text, where); };
    await tour(ctx, TOURS, (st) => serve(english(st), cats), async (name, page) => {
      expect((await page.evaluate(() => bdLang.lang)) === 'en', name + ': halaman tidak berbahasa Inggris');
      for (const [where, text] of (await readable(page)).concat(page.heard.splice(0))) { const l = leftover(text); if (l) say(name + ' › ' + where, l === text ? text : text + '   (tersisa: ' + l + ')'); }
      for (const k of await page.evaluate(() => { const l = [...bdLang.missing]; bdLang.missing.clear(); return l; })) say(name + ' › tidak ada di katalog', k);
    });
    expect(!bad.size, bad.size + ' teks\n        ' + [...bad].map(([t, w]) => w + ': ' + t).join('\n        '));
  },

  // Kalimat yang dikirim Go, layanan, dan PC lain, diambil dari sumbernya; yang tidak dikenal tampil apa adanya
  async 'ketat: teks dari aplikasi dan PC lain berbahasa Inggris'(ctx) {
    const cats = catalogs(mark), bad = [], odd = 'Kalimat baru dari versi lain 7';
    const check = (what, text, raw) => { if (raw ? !text.includes(raw) || /⟦[^⟧]*Kalimat/.test(text) : !text.includes('⟦') || leftover(text)) bad.push(what + ': ' + text); };
    const st = serve(english(quiet(baseState())), cats);
    const wrong = goText('host_windows.go', /return "(Alamat hub harus[^"]*)"/);
    const texts = [wrong, odd], steps = [goText('svc_windows.go', /"(Mengunduh komponen video[^"%]*)/) + '40%'];
    st.service = { installed: false, running: false, agent: false };
    st.routes['/api/local/settings'] = (req, res, body, json) => json(req.method === 'POST' ? { error: texts.shift() } : st.settings);
    st.routes['/api/local/service'] = (req, res, body, json) => json(req.method === 'POST' ? { ok: true } : st.log.some((l) => l.url === '/api/local/service') ? { installed: false, progress: steps[0] } : st.service);
    const { page } = await ctx.open(st, watch);
    await tap(page, '#mainMenu [data-go="set"]');
    await settled(page);
    await tap(page, '#setHubEdit');
    for (const raw of ['', odd]) {
      await page.evaluate(() => { document.querySelector('#netErr').textContent = ''; document.querySelector('#netForm').requestSubmit(); });
      await waitFor(page, async () => !!(await page.textContent('#netErr')));
      check('pengaturan', await page.textContent('#netErr'), raw);
    }
    await shut(page);
    await tap(page, '#svcBannerGo');
    await tap(page, '#cfGo');
    await waitFor(page, async () => (await page.textContent('#toast')).includes('40%'), 5000);
    check('kemajuan pemasangan', await page.textContent('#toast'));

    const s2 = serve(english(baseState()), cats);
    fakeLocalFS(s2, { 'C:\\': null, 'C:\\Users\\a\\Documents\\laporan.txt': 'x', 'C:\\Users\\a\\Dokumen': null });
    const b = await openSession(watched(ctx), s2);
    await waitFor(b.page, () => sessionUp(b.page), 8000);
    await ctrl(b.page, { ...hostInfo('ok'), caps: ['privacy', 'secure', 'fs'] });
    await b.page.evaluate(() => { __fakeRemote({ 'D:\\': null, 'D:\\Kerja\\satu.txt': 'x' }); });
    const toast = () => b.page.textContent('#toast');
    for (const [err, raw] of [[goText('privacy.go', /privKilledText = "([^"]*)"/), ''], [odd, odd]]) {
      await tap(b.page, '#privGrid [data-id="black"]');
      await ctrl(b.page, { t: 'privacy', ok: false, on: false, err });
      check('layar privasi', await toast(), raw);
    }
    await tap(b.page, '#bFile');
    await waitFor(b.page, () => b.page.evaluate(() => FM.R.roots.length > 0 && FM.L.roots.length > 0));
    await fmIdle(b.page);
    const rows = (side) => b.page.$$eval('#fm' + side + ' .fm-row .fm-n', (l) => l.map((e) => e.textContent));
    check('folder umum di PC ini', (await rows('L'))[0]);
    check('folder umum di PC itu', (await rows('R'))[0]);
    await b.page.evaluate(() => fmGo(FM.L, 'C:\\Users\\a'));
    expect((await rows('L')).join() === 'Documents,Dokumen', 'folder sungguhan bernama "Dokumen" berganti nama: ' + await rows('L'));
    await b.page.evaluate(() => fmGo(FM.R, 'D:\\Kerja'));
    await b.page.evaluate(() => fmGo(FM.R, 'D:\\Kerja\\Arsip')); // tidak ada di sana: galat kanal file
    await waitFor(b.page, async () => !(await toast()).includes('D:') && /remote|⟦/.test(await toast()));
    check('kanal file', await toast());
    await b.page.evaluate((t) => window.__pcs[0].dcs.file.push({ t: 'error', text: t }), odd);
    check('kanal file, tidak dikenal', await toast(), odd);
    expect(!bad.length, bad.length + ' teks\n        ' + bad.join('\n        '));
  },

  // Tur yang sama dalam dua bahasa: yang terpotong atau keluar jendela hanya dalam bahasa Inggris dilaporkan
  async 'ketat: tombol, tab, dan judul muat dalam bahasa Inggris'(ctx) {
    const cats = catalogs(), at = async (page, tours) => {
      if (tours === PHONE) return { '390x844': await layout(page) };
      const all = {};
      for (const z of SIZES) { await page.setViewportSize(z); all[z.width + 'x' + z.height] = await layout(page); }
      await page.setViewportSize(SIZES[0]);
      return all;
    };
    const bad = new Map(); // tiap elemen sekali, dengan perhentian pertama yang memperlihatkannya
    for (const tours of [DESKTOP, PHONE]) {
      const id = {};
      await tour(ctx, tours, (st) => st, async (name, page) => { id[name] = await at(page, tours); });
      await tour(ctx, tours, (st) => serve(english(st), cats), async (name, page) => {
        for (const [size, now] of Object.entries(await at(page, tours))) {
          for (const [el, [text, why]] of Object.entries(now)) if (why && !((id[name][size][el] || [])[1])) { const k = size + ' ' + el; if (!bad.has(k)) bad.set(k, k + ' "' + text + '": ' + why + ' (' + name + ')'); }
        }
      });
    }
    expect(!bad.size, bad.size + ' elemen\n        ' + [...bad.values()].join('\n        '));
  },

  async 'ketat: berganti bahasa di Pengaturan dan kembali'(ctx) {
    const st = serve(quiet(baseState()), catalogs(mark));
    const { page } = await open(ctx, st);
    const texts = () => page.evaluate(() => [...document.querySelectorAll('.nav-item > span, #vSet .tab, #vSet .set-txt b:not([translate="no"])')].map((e) => e.textContent));
    const change = async (v) => {
      await Promise.all([page.waitForNavigation({ timeout: 5000 }).catch(() => { throw new Error('memilih ' + v + ' tidak memuat ulang dasbor'); }), page.selectOption('#setLang', v)]);
      await settled(page);
      await isLang(page, v, 'dasbor sesudah memilih ' + v);
      expect((await page.evaluate(() => localStorage.getItem('bd.lang'))) === v, 'pilihan ' + v + ' tidak tersimpan');
      expect((await posts(page)).some((m) => m && m.cmd === 'lang' && m.text === v), 'aplikasi tidak dikabari: ' + v);
      await waitFor(page, () => visible(page, '#vSet'));
      expect(await visible(page, '#vSet') && await visible(page, '#toast') && (await page.inputValue('#setLang')) === v, 'tidak kembali ke Pengaturan dengan pemberitahuan');
      const seen = () => page.$eval('#setLang', (e) => { const r = e.closest('.set-row').getBoundingClientRect(); return document.activeElement === e && r.top >= 0 && r.bottom <= innerHeight && r.height > 0; });
      await waitFor(page, seen);
      expect(await seen(), 'baris bahasa tidak terlihat sesudah berganti ke ' + v);
    };
    await tap(page, '#mainMenu [data-go="set"]');
    await settled(page);
    const before = await texts();
    await change('en');
    const now = (await texts()).filter((t) => !t.includes('⟦') || leftover(t));
    expect(!now.length, 'belum Inggris sesudah berganti: ' + now.join(' | '));
    await change('id');
    expect(JSON.stringify(await texts()) === JSON.stringify(before), 'teks Indonesia tidak kembali seperti semula: ' + JSON.stringify(await texts()));
  },

  async 'ketat: berganti bahasa di halaman awal dan kembali'(ctx) {
    const { page } = await open(ctx, serve(phonePage(baseState()), catalogs(mark)));
    const text = () => page.evaluate(() => document.querySelector('#home h1').textContent + ' | ' + document.querySelector('#go').textContent);
    const before = await text();
    await page.fill('#fid', KANTOR);
    for (const v of ['en', 'id']) {
      const box = await page.locator('#home [data-lang="' + v + '"]').boundingBox();
      expect(box && box.x >= 0 && box.x + box.width <= 390, 'tombol ' + v + ' keluar layar HP: ' + JSON.stringify(box));
      await Promise.all([page.waitForNavigation({ timeout: 5000 }).catch(() => { throw new Error('tombol ' + v + ' tidak memuat ulang halaman'); }), page.click('#home [data-lang="' + v + '"]')]);
      await settled(page);
      await isLang(page, v, 'halaman awal sesudah memilih ' + v);
      expect((await page.inputValue('#fid')) === '444 555 666', 'ID yang sudah diketik hilang: ' + await page.inputValue('#fid'));
      const on = await page.$$eval('#home [data-lang][aria-pressed="true"]', (l) => l.map((e) => e.dataset.lang).join());
      expect(on === v, 'yang ditandai aktif: ' + on);
      expect(!(await posts(page)).length, 'browser mengirim pesan ke aplikasi');
      if (v === 'en') expect((await text()).split(' | ').every((t) => t.includes('⟦') && !leftover(t)), 'belum Inggris sesudah berganti: ' + await text());
    }
    expect((await text()) === before, 'teks Indonesia tidak kembali: ' + await text());
  },

  // Jendela sesi Inggris selagi dasbor (dokumen lain ber-origin sama; di sini iframe) kembali ke Indonesia: juga teks yang
  // baru dibuat sesudahnya tetap Inggris
  async 'ketat: jendela sesi Inggris tetap Inggris'(ctx) {
    const { page } = await openSession(watched(ctx), serve(english(baseState()), catalogs(mark)));
    await waitFor(page, () => sessionUp(page), 8000);
    await ctrl(page, hostInfo('ok'));
    await page.evaluate(async () => {
      const f = document.createElement('iframe'); f.src = '/style.css'; f.hidden = true;
      const loaded = new Promise((r) => { f.onload = r; });
      document.body.append(f); await loaded;
      f.contentWindow.localStorage.setItem('bd.lang', 'id');
      f.remove();
    });
    await page.waitForTimeout(100);
    expect((await page.evaluate(() => localStorage.getItem('bd.lang'))) === 'id', 'pilihan tidak tersimpan');
    await tap(page, '#ccBtn');
    await page.evaluate(() => setViewOnly(true));
    await isLang(page, 'en', 'jendela sesi');
    const t = [await page.textContent('#toast'), await page.textContent('#bSec span')];
    expect(t.every((x) => x.includes('⟦') && !leftover(x)), 'teks jendela sesi berganti bahasa: ' + t.join(' | '));
  },
};

run(STRICT ? { ...SCENARIOS, ...STRICT_SCENARIOS } : SCENARIOS);

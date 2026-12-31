'use strict';
// Mikrofon & kamera dari ujung ke ujung: halaman sungguhan (web/) di Chromium ke kode Go sungguhan (lend*.go, virtcam.go), lewat WebRTC
// sungguhan. Yang tiruan hanya sesi layarnya, mikrofon dan kamera Chromium, dan kabel serta memori kamera di "PC remote"
// (TestLendBridge di lendbridge_test.go). smoke.js menguji halamannya dengan PC tiruan; di sini keduanya harus saling mengerti.
//
// Jalankan:  node tests/ui/mickam-go.js [saringan]
// Butuh Go, ffmpeg (atau FARGRIP_UJI_FFMPEG), dan paket npm "playwright" dengan Chromium. FARGRIP_UJI_PC = biner uji yang sudah jadi,
// mis. pembungkus yang menjalankan biner uji Windows di Wine.

const fs = require('fs');
const os = require('os');
const path = require('path');
const { spawn, spawnSync } = require('child_process');
const { chromium } = require('playwright');
const { baseState, openApp, openSession, hostInfo, sessionUp, visible, waitFor, expect } = require('./smoke.js');

const ROOT = path.join(__dirname, '..', '..');
const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'fargrip-mickam-'));

// Kamera tiruan Chromium membaca berkas ini: 640x480, kiri merah dan kanan biru (YUV seperti yuvRed dan yuvBlue di lendcam_test.go).
function cameraFile() {
  const w = 640, h = 480, file = path.join(dir, 'kamera.y4m');
  const plane = (pw, ph, l, r) => { const b = Buffer.alloc(pw * ph); for (let y = 0; y < ph; y++) { b.fill(l, y * pw, y * pw + pw / 2); b.fill(r, y * pw + pw / 2, (y + 1) * pw); } return b; };
  const frame = Buffer.concat([Buffer.from('FRAME\n'), plane(w, h, 81, 41), plane(w / 2, h / 2, 90, 240), plane(w / 2, h / 2, 240, 110)]);
  fs.writeFileSync(file, Buffer.concat([Buffer.from(`YUV4MPEG2 W${w} H${h} F30:1 Ip A1:1 C420jpeg\n`), ...Array(30).fill(frame)]));
  return file;
}

// "PC remote": tes Go yang melayani sampai stdin-nya ditutup.
async function startPC() {
  const bin = process.env.FARGRIP_UJI_PC || path.join(dir, process.platform === 'win32' ? 'uji.exe' : 'uji');
  if (!fs.existsSync(bin) && spawnSync('go', ['test', '-c', '-o', bin, './internal/host'], { cwd: ROOT, stdio: 'inherit' }).status !== 0) throw new Error('kode Go tidak terbangun');
  const p = spawn(bin, ['-test.run', '^TestLendBridge$', '-test.v', '-test.timeout', '10m'], { cwd: ROOT, env: { ...process.env, FARGRIP_UJI_JEMBATAN: '1' } });
  let out = '';
  const url = await new Promise((ok, no) => {
    const hear = (d) => { out += d; const m = /JEMBATAN (\S+)/.exec(out); if (m) ok(m[1]); };
    p.stdout.on('data', hear); p.stderr.on('data', hear);
    p.on('exit', () => no(new Error('PC remote tidak mulai:\n' + out.slice(-3000))));
  });
  return {
    url, output: () => out,
    look: async () => (await fetch(url + '/lihat')).json(),
    change: async (v) => { const r = await fetch(url + '/ubah', { method: 'POST', body: JSON.stringify(v) }); if (!r.ok) throw new Error(await r.text()); },
    stop: () => new Promise((ok) => { p.on('exit', ok); p.stdin.end(); setTimeout(() => p.kill(), 5000).unref(); }),
  };
}

const near = (a, b) => a.every((v, i) => Math.abs(v - b[i]) <= 12);
const RED = [81, 90, 240], BLUE = [41, 240, 110], NEUTRAL = [40, 128, 128];

// Sesi layar yang kanal ctrl-nya sungguh sampai ke PC remote. Mikrofonnya nada 1000 Hz, supaya yang terdengar di sana bisa diukur.
let sessions = 0;
async function openRemote(ctx, pc, { tone = true } = {}) {
  const st = baseState();
  const { page } = await openSession({ ...ctx, open: (s, before, q) => ctx.open(s, async (pg) => {
    await pg.addInitScript((useTone) => {
      window.__RealWS = window.WebSocket;
      if (!useTone) return;
      const md = navigator.mediaDevices, real = md.getUserMedia.bind(md);
      md.getUserMedia = async (c) => {
        if (!c.audio) return real(c);
        const a = new AudioContext(), o = a.createOscillator(), g = a.createGain(), d = a.createMediaStreamDestination();
        o.frequency.value = 1000; g.gain.value = 0.5; o.connect(g).connect(d); o.start();
        return d.stream;
      };
    }, tone);
    await before(pg);
  }, q) }, st);
  const R = {
    page, sid: '',
    ready: async () => { // sesinya tersambung (lagi): sambungkan kanal ctrl-nya, lalu PC itu memperkenalkan diri
      await until(() => sessionUp(page), 'sesi tersambung', 15000);
      const back = R.sid;
      R.sid = 'sesi-' + ++sessions;
      await page.evaluate(([url, info]) => new Promise((ok, no) => {
        const c = window.__pcs[window.__pcs.length - 1].dcs.ctrl, ws = new window.__RealWS(url);
        window.__link = ws; window.__log = window.__log || [];
        ws.onmessage = (e) => { const m = JSON.parse(e.data); window.__log.push(m); c.push(m); };
        ws.onerror = () => no(new Error('kanal ctrl ke PC remote tidak terbuka'));
        ws.onopen = () => { c.onsend = (d) => { if (typeof d === 'string') { if (JSON.parse(d).t === 'mickam') window.__log.push(JSON.parse(d)); ws.send(d); } }; c.push(info); ok(); };
      }), [`${pc.url.replace('http', 'ws')}/sesi?sid=${R.sid}&back=${back}`, { ...hostInfo('ok'), caps: ['secure', 'mickam'] }]);
    },
    open: async () => { await page.click('#ccBtn'); await page.click('#bLend'); await until(() => page.isEnabled('#lendMic'), 'panelnya siap'); },
    text: () => page.evaluate(() => document.querySelector('#lend').innerText.replace(/\s+/g, ' ')),
    count: (a) => page.evaluate((x) => window.__log.filter((m) => m.a === x).length, a),
  };
  await R.ready();
  return R;
}
async function until(cond, what, ms = 12000) {
  const end = Date.now() + ms;
  for (;;) {
    if (await cond()) return;
    if (Date.now() > end) throw new Error('tidak pernah tercapai: ' + what);
    await new Promise((ok) => setTimeout(ok, 50));
  }
}

const SCENARIOS = {
  // Paket cadangan (sendfec.go) harus dimengerti browsernya: 8% paketnya hilang acak, juga cadangannya, dan tidak ada kiriman ulang.
  async 'paket cadangan: gambar yang kehilangan paket tetap utuh tanpa kiriman ulang'(ctx, pc) {
    const watch = async (loss) => { // loss = kehilangan yang harus tertutup
      const page = await ctx.browser.newPage();
      try {
        const offer = await (await fetch(pc.url + '/cadangan')).json();
        const answer = await page.evaluate(async (o) => {
          const c = window.c = new RTCPeerConnection(), v = document.createElement('video');
          v.muted = true; v.autoplay = true; document.body.append(v);
          c.ontrack = (e) => { v.srcObject = new MediaStream([e.track]); v.play().catch(() => {}); };
          await c.setRemoteDescription(o);
          await c.setLocalDescription(await c.createAnswer());
          await new Promise((ok) => { c.onicecandidate = (e) => { if (!e.candidate) ok(); }; setTimeout(ok, 1000); }); // satu alamat pun sudah cukup
          return c.localDescription.toJSON();
        }, offer);
        const r = await fetch(pc.url + '/cadangan', { method: 'POST', body: JSON.stringify({ ...answer, loss }) });
        if (!r.ok) throw new Error(await r.text());
        const sent = await r.json();
        await new Promise((ok) => setTimeout(ok, 400));
        return { ...sent, ...await page.evaluate(async () => { let o = {}; (await window.c.getStats()).forEach((s) => { if (s.type === 'inbound-rtp' && s.kind === 'video') o = s; }); return { lost: o.packetsLost, spare: o.fecPacketsReceived, decoded: o.framesDecoded }; }) };
      } finally { await page.close(); }
    };
    const v = await watch(0.12);
    expect(v.dropped >= 80 && v.lost >= 80 && v.spare > 700, 'jaringan tiruannya: ' + JSON.stringify(v));
    expect(v.decoded >= v.pictures - 2, 'gambar yang utuh: ' + JSON.stringify(v));
    const w = await watch(0);
    expect(w.decoded < 10, 'tanpa cadangan pun utuh, jadi yang di atas tidak membuktikan apa-apa: ' + JSON.stringify(w));
  },

  async 'suara dan gambar sampai ke program di PC remote, lalu semuanya dilepas'(ctx, pc) {
    const R = await openRemote(ctx, pc), { page } = R;
    await R.open();
    await page.click('#lendMic');
    let v;
    await until(async () => { v = await pc.look(); return Math.abs(v.hz - 1000) < 5 && v.gaps === 0 && v.peak > 0.2; }, 'nada 1000 Hz di program rapat');
    await new Promise((ok) => setTimeout(ok, 2500));
    // detik mana pun yang utuh sudah cukup: di mesin yang sibuk pembuat nadanya sendiri bisa tersendat
    await until(async () => { v = await pc.look(); return Math.abs(v.hz - 1000) < 5 && v.gaps === 0 && Math.abs(v.peak - 0.5) < 0.1; }, 'nada yang utuh dan sama kerasnya', 6000);
    expect(v.depth < 130, 'suaranya tertahan ' + v.depth + ' ms di penyangga');
    await page.click('#lendCam');
    await until(async () => { v = await pc.look(); return near(v.left, RED) && near(v.right, BLUE); }, 'gambar kamera di program rapat');
    expect(JSON.stringify(v.log) === '["putar cable","kamera buka"]', 'di PC remote: ' + v.log);
    // kabelnya dibisukan di Windows: suaranya tetap diputar, jadi hanya panelnya yang bisa mengatakannya
    await pc.change({ still: 'mic' });
    await until(async () => /dibisukan di PC itu, jadi suaramu tidak terdengar/.test(await R.text()), 'kabel yang dibisukan disebutkan');
    await pc.change({ still: '' });
    await until(async () => !/dibisukan/.test(await R.text()), 'dan hilang sesudah bersuara lagi');
    // kamera dimatikan: programnya melihat gambar netral, suaranya jalan terus
    await page.click('#lendCam');
    await until(async () => near((await pc.look()).left, NEUTRAL), 'gambar netral sesudah kamera dimatikan');
    v = await pc.look();
    expect(v.peak > 0.2, 'suaranya ikut berhenti: ' + JSON.stringify(v));
    await until(async () => { v = await pc.look(); return Math.abs(v.hz - 1000) < 5; }, 'nadanya tetap utuh', 6000);
    await page.click('#lendCam');
    await until(async () => near((await pc.look()).right, BLUE), 'kamera menyala lagi');
    await page.click('#lendMic'); await page.click('#lendCam');
    await until(async () => { v = await pc.look(); return v.log.includes('berhenti cable') && v.log.includes('kamera tutup'); }, 'kabel dan kameranya dilepas');
    expect((await R.count('on')) === 1 && (await R.count('off')) === 1, 'sambungan yang dibuat: ' + await R.count('on'));
  },

  async 'sambungan putus dari sana, sesi putus, lalu kembali tanpa membuka ulang kabelnya'(ctx, pc) {
    const R = await openRemote(ctx, pc), { page } = R;
    await R.open();
    await page.click('#lendMic'); await page.click('#lendCam');
    const fine = async (what, ms) => { let v; await until(async () => { v = await pc.look(); return Math.abs(v.hz - 1000) < 5 && v.gaps === 0 && near(v.left, RED); }, what, ms); return v; };
    await fine('awal');
    const from = (await pc.look()).log.length;
    await pc.change({ cut: true });
    const start = Date.now();
    await until(async () => (await R.count('on')) === 2, 'halamannya menyambung lagi', 20000);
    const took = Date.now() - start;
    await fine('sesudah sambungannya diganti');
    expect(took < 4000, 'sambungan yang ditutup PC remote baru ketahuan sesudah ' + took + ' ms');
    // jaringannya putus: sesi layarnya juga
    await page.evaluate(() => { window.__link.close(); const p = window.__pcs[window.__pcs.length - 1]; p.connectionState = 'failed'; p.onconnectionstatechange(); });
    const n = await page.evaluate(() => window.__pcs.length);
    await until(() => page.evaluate((x) => window.__pcs.length > x, n), 'sesi layar yang baru', 20000);
    await R.ready();
    await fine('sesudah sesinya kembali');
    const log = (await pc.look()).log.slice(from);
    expect(!log.length, 'kabel atau kameranya sempat dilepas: ' + log);
    expect(!(await page.evaluate(() => document.querySelector('#lendNote').textContent)), 'panelnya mengeluh: ' + await R.text());
    // dua pengontrol: yang kedua diberi tahu, dan bisa begitu yang pertama selesai
    const S = await openRemote(ctx, pc);
    await S.page.click('#ccBtn'); await S.page.click('#bLend');
    await until(async () => /Perangkat lain sedang meminjamkan/.test(await S.text()) && S.page.isDisabled('#lendMic'), 'pengontrol kedua diberi tahu');
    await page.evaluate(() => endSession(''));
    await until(() => S.page.isEnabled('#lendMic'), 'pengontrol kedua boleh');
    await S.page.click('#lendMic');
    await until(async () => { const v = await pc.look(); return v.log.at(-1) === 'putar cable' && Math.abs(v.hz - 1000) < 5; }, 'suara pengontrol kedua');
    await S.page.evaluate(() => endSession(''));
    await until(async () => (await pc.look()).log.at(-1) === 'berhenti cable', 'dilepas di akhir sesi');
  },

  async 'kamera virtualnya dipasang dari panel, ditolak di sana, lalu berhasil'(ctx, pc) {
    await pc.change({ here: false });
    const R = await openRemote(ctx, pc), { page } = R;
    await R.open();
    await until(() => visible(page, '#lendCamAdd'), 'tombol pasangnya tampil');
    await page.click('#lendCamAdd');
    await until(async () => /menanyakan izin Administrator/.test(await R.text()), 'menunggu izin di PC remote');
    await pc.change({ add: 'denied' });
    await until(async () => /Izin Administrator di PC remote ditolak/.test(await R.text()), 'penolakannya sampai');
    await page.click('#lendCamAdd');
    await until(async () => /menanyakan izin Administrator/.test(await R.text()), 'ditanyakan lagi');
    await pc.change({ add: 'ok' });
    await until(() => page.isEnabled('#lendCam'), 'kameranya bisa dinyalakan');
    await page.click('#lendCam');
    await until(async () => near((await pc.look()).left, RED), 'gambar kamera di program rapat');
  },

  async 'PC tanpa speaker: suaranya diputar proses tersendiri, dan panelnya hanya mengeluh bila perlu'(ctx, pc) {
    await pc.change({ alone: true });
    const R = await openRemote(ctx, pc), { page } = R;
    await R.open();
    expect(/PC itu tidak punya speaker lain/.test(await R.text()) && !/suaramu sendiri/.test(await R.text()), 'panelnya: ' + await R.text());
    await page.click('#lendMic');
    await until(async () => { const v = await pc.look(); return Math.abs(v.hz - 1000) < 5 && v.gaps === 0; }, 'suara di program rapat');
    expect((await pc.look()).log.join() === 'putar cable tersendiri', 'di PC remote: ' + (await pc.look()).log);
    await pc.change({ leak: true });
    await until(async () => /dan kamu mendengar suaramu sendiri/.test(await R.text()), 'rekaman sesi yang tidak bisa melewatinya disebutkan');
    // speakernya dicolokkan: pemutarnya tidak perlu diganti, jadi suaranya tidak terputus
    await pc.change({ alone: false, leak: false });
    await until(async () => !/speaker lain/.test(await R.text()), 'peringatannya hilang');
    expect((await pc.look()).log.length === 1, 'pemutarnya diganti: ' + (await pc.look()).log);
  },

  async 'mikrofon sungguhan Chromium, dengan pembatal gema dan peredam deraunya'(ctx, pc) {
    const R = await openRemote(ctx, pc, { tone: false }), { page } = R; // bunyi bip dari perangkat tiruan Chromium
    await R.open();
    await page.click('#lendMic');
    let most = 0;
    await until(async () => { most = Math.max(most, (await pc.look()).peak); return most > 0.02; }, 'bunyi dari mikrofonnya terdengar di program rapat');
    expect(/Yang dipakai: \S+/.test(await R.text()), 'nama mikrofonnya: ' + await R.text());
    await page.click('#lendMic');
    await until(async () => (await pc.look()).log.at(-1) === 'berhenti cable', 'dilepas sesudah dimatikan');
  },
};

(async () => {
  const filter = process.argv[2] || '';
  let failed = 0, ran = 0, pc = null;
  const browser = await chromium.launch({ args: ['--use-fake-device-for-media-stream', '--use-fake-ui-for-media-stream', '--use-file-for-fake-video-capture=' + cameraFile()] });
  try {
    for (const [name, fn] of Object.entries(SCENARIOS)) {
      if (filter && !name.includes(filter)) continue;
      ran++;
      const apps = [];
      const ctx = { browser, open: async (state, before, query) => { const a = await openApp(browser, state, query, before); apps.push(a); return a; } };
      try {
        pc = await startPC();
        await fn(ctx, pc);
        const errs = apps.flatMap((a) => a.errors);
        if (errs.length) throw new Error('galat JS di halaman: ' + errs.join(' | '));
        console.log('ok    ' + name);
      } catch (e) {
        failed++;
        console.log('GAGAL ' + name + '\n      ' + e.message);
        if (pc) console.log('      PC remote: ' + JSON.stringify(await pc.look().catch(() => '')) + '\n' + pc.output().split('\n').slice(-15).map((l) => '      | ' + l).join('\n'));
      } finally {
        for (const a of apps) await a.close();
        if (pc) await pc.stop();
        pc = null;
      }
    }
  } finally {
    await browser.close();
    fs.rmSync(dir, { recursive: true, force: true, maxRetries: 5 }); // di Windows binernya bisa masih dipegang sebentar
  }
  if (!ran) console.log('tidak ada skenario yang cocok dengan "' + filter + '"');
  process.exit(failed || !ran ? 1 : 0);
})();

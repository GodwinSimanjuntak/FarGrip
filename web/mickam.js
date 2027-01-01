// Mikrofon & kamera (FIT-06): program di PC remote memakai mikrofon dan kamera perangkat ini. Panelnya #lend di jendela sesi, dibuka
// dari Pusat Kontrol. Butuh PC yang menyebut "mickam" di pesan info (hostCan).
// Kabarnya lewat kanal ctrl sesi: {t:'mickam', a, …}, dan setiap isinya teks, angka, atau true/false, tidak pernah objek.
//   ke PC itu:   look | on {id, mic, cam, sdp} | set {id, mic, cam} | ice {id, c} | off {id} | add
//   dari PC itu: state {mic, micname, cam, camname, use, add, quiet, self} | answer {id, sdp} | ice {id, c} | off {id, why} | added {why}
// Medianya lewat RTCPeerConnection sendiri, satu arah: suara di kanal data "mic" (potongannya dibuat mickam-suara.js), kamera VP8.
'use strict';
(function () {
  const PICK = 'bd.lendDev', JOIN = 20000, TRIES = 3, STEADY = 10000, LOOK = 5000; // ms
  const PIECE = 962, AHEAD = 2 * PIECE, KEEP = 3; // satu potongan suara; yang boleh menunggu di kanal, dan di sini (potongan)
  const PAGES = { mic: 'https://vb-audio.com/Cable/', cam: 'https://obsproject.com/download', sound: 'ms-settings:sound', privacy: 'ms-settings:privacy-microphone' }; // i18n-ok: alamat
  const secure = () => window.isSecureContext && !!(navigator.mediaDevices && navigator.mediaDevices.getUserMedia);
  // want = sakelarnya nyala; track = perangkatnya sungguh terbuka
  const dev = { mic: { want: false, track: null, busy: false, n: 0 }, cam: { want: false, track: null, busy: false, n: 0 } };
  const KINDS = ['mic', 'cam'];
  const el = { box: $('#lend'), note: $('#lendNote'), sign: $('#lendSign'), own: $('#lendOwn'), add: $('#lendCamAdd'), fix: $('#lendMicFix') };
  const row = {
    mic: { sw: $('#lendMic'), pick: $('#lendMicDev'), text: $('#lendMicText'), used: $('#lendMicUse'), get: $('#lendMicGet'), page: $('#lendMicPage'), sign: $('#lendSignMic'), kind: 'audioinput' },
    cam: { sw: $('#lendCam'), pick: $('#lendCamDev'), text: $('#lendCamText'), used: $('#lendCamUse'), get: $('#lendCamGet'), page: $('#lendCamPage'), sign: $('#lendSignCam'), kind: 'videoinput' },
  };
  let link = null, tries = 0, host = null, note = '', asked = 0, looker = 0, retry = 0, waiting = false; // waiting = sesinya putus, sedang disambung ulang
  let held = ''; // nomor sambungan yang masih dipegang PC itu, juga selagi sesinya putus
  let sound = null; // { ctx, node, src }

  const tell = (a, more) => sendCtrl({ t: 'mickam', a, ...more });
  const lit = (k) => !!dev[k].track;
  const lending = () => KINDS.some((k) => dev[k].want);
  const allowed = () => !!S.connected && !S.term && hostHas('mickam');

  // ---------- panel ----------
  const setText = (e, t) => { if (e.textContent !== t) e.textContent = t; e.hidden = !t; };
  // Suaranya sampai ke PC itu, tapi tidak ada program di sana yang mendengarnya.
  const quiet = () => (host.quiet === 'denied' ? tr('Windows di PC itu melarang program memakai mikrofon, jadi suaramu tidak terdengar di sana. Izinkan di Settings › Privacy & security › Microphone di PC itu.')
    : tr('Kabel suaranya sedang dibisukan di PC itu, jadi suaramu tidak terdengar di sana.') + ' '
      + (S.hostMute ? tr('Matikan Bisukan PC remote di Pusat Kontrol.') : tr('Nyalakan lagi suaranya di Settings › System › Sound di PC itu.')));
  // Setelan Windows di PC itu yang memperbaiki mikrofonnya; '' = tidak ada, atau bukan di sana.
  const fixes = () => (host.quiet === 'denied' ? 'privacy' : host.quiet ? (S.hostMute ? '' : 'sound') : host.mic === 'speaker' ? 'sound' : '');
  // Yang harus dilakukan di PC itu, atau yang belum ada di sana.
  function guide(k) {
    if (!host) return asked && Date.now() - asked > 6000 ? tr('PC remote belum menjawab.') : tr('Memeriksa PC remote…');
    if (k === 'cam') {
      switch (host.cam) {
        case 'ready': return tr('Di Zoom, Discord, atau program lain di PC remote, pilih kamera {name}.', { name: host.camname });
        case 'missing': return host.add ? tr('PC remote butuh kamera virtual. FarGrip di sana membawanya, dari OBS Studio (gratis).') : tr('PC remote butuh kamera virtual dari OBS Studio (gratis).');
        case 'adding': return tr('Windows di PC remote menanyakan izin Administrator. Pilih Yes di layarnya. Kalau pertanyaannya tidak muncul, klik dulu ikon yang berkedip di taskbar-nya.');
        case 'busy': return tr('Kamera virtual di PC remote sedang dipakai program lain, biasanya OBS Studio. Matikan Virtual Camera di sana dulu.');
      }
      return tr('Kamera virtual di PC remote tidak bisa dipakai. Mulai ulang PC itu, lalu coba lagi.');
    }
    const use = tr('Di Zoom, Discord, atau game di PC remote, pilih mikrofon {name}.', { name: host.micname });
    if (host.quiet) return use + ' ' + quiet();
    switch (host.mic) {
      case 'ready': return use;
      case 'speaker': return use + ' ' + (host.self ? tr('Kabel suaranya sedang menjadi speaker utama PC itu, jadi lawan bicaramu ikut mendengar suara PC itu, dan kamu mendengar suaramu sendiri. Pilih speaker lain di Settings › System › Sound di PC itu.')
        : tr('Kabel suaranya sedang menjadi speaker utama PC itu, jadi lawan bicaramu ikut mendengar suara PC itu. Pilih speaker lain di Settings › System › Sound di PC itu.'));
      case 'only': return use + ' ' + (host.self ? tr('PC itu tidak punya speaker lain, jadi semua suaranya, juga suara lawan bicaramu, ikut masuk ke mikrofon ini, dan kamu mendengar suaramu sendiri. Colokkan speaker atau headset di sana.')
        : tr('PC itu tidak punya speaker lain, jadi semua suaranya, juga suara lawan bicaramu, ikut masuk ke mikrofon ini. Colokkan speaker atau headset di sana.'));
      case 'missing': return tr('PC remote butuh kabel suara virtual VB-CABLE (gratis), buatan VB-Audio.');
    }
    return tr('Kabel suara virtual di PC remote tidak bisa dipakai. Mulai ulang PC itu, lalu coba lagi.');
  }
  // Perangkat yang sungguh dipakai: yang dipilih bisa sedang tidak ada, lalu browser membuka yang lain.
  function using(k) {
    const t = dev[k].track;
    if (!t) return '';
    if (t.muted) return k === 'mic' ? tr('Mikrofonnya sedang dibisukan oleh perangkat ini, mis. karena ada telepon masuk atau tombol bisu di headset. PC remote tidak mendengar apa-apa.') : tr('Kameranya sedang dihentikan oleh perangkat ini, mis. karena ada telepon masuk atau penutup kameranya.');
    return t.label ? tr('Yang dipakai: {name}', { name: t.label }) : '';
  }
  // Boleh dinyalakan sekarang? Mematikan selalu bisa.
  const usable = (k) => !!host && host.use !== 'other' && !S.hostViewOnly && (k === 'mic' ? host.mic !== 'missing' : !['missing', 'adding', 'busy'].includes(host.cam));
  const VIEW = () => tr('PC remote hanya mengizinkan melihat, jadi mikrofon dan kamera tidak bisa dipinjamkan.');
  const OTHER = () => tr('Perangkat lain sedang meminjamkan mikrofon atau kameranya ke PC remote.');
  function render() {
    const show = allowed() || waiting;
    if (!show) el.box.hidden = true;
    el.sign.hidden = !KINDS.some(lit);
    for (const k of KINDS) {
      const r = row[k], d = dev[k];
      r.sign.toggleAttribute('hidden', !lit(k));
      r.sw.setAttribute('aria-checked', String(d.want));
      r.sw.setAttribute('aria-busy', String(d.busy));
      r.sw.disabled = !d.want && (waiting || !usable(k));
      setText(r.used, using(k));
      setText(r.text, S.hostViewOnly ? '' : guide(k));
      r.get.hidden = S.hostViewOnly || !host || host[k] !== 'missing' || (k === 'cam' && host.add);
    }
    el.add.hidden = S.hostViewOnly || !host || !host.add || host.cam !== 'missing';
    el.fix.hidden = S.hostViewOnly || !host || !fixes();
    el.fix.textContent = host && fixes() === 'privacy' ? tr('Buka izin mikrofon PC remote') : tr('Buka setelan suara PC remote');
    const what = lit('mic') && lit('cam') ? tr('Mikrofon dan kamera perangkat ini dipinjamkan ke PC remote') : lit('mic') ? tr('Mikrofon perangkat ini dipinjamkan ke PC remote') : tr('Kamera perangkat ini dipinjamkan ke PC remote');
    el.sign.title = what; el.sign.setAttribute('aria-label', what);
    el.own.hidden = !lit('cam');
    setText(el.note, S.hostViewOnly ? VIEW() : [note, host && host.use === 'other' && note !== OTHER() ? OTHER() : ''].filter(Boolean).join(' '));
  }
  // sebab yang perlu diketahui sekarang: di panel, dan sebagai pemberitahuan bila panelnya tertutup
  function say(text) {
    note = text;
    render();
    if (text && el.box.hidden) toast(text, null, null, 9000);
  }
  function look() {
    if (!allowed() || S.hostViewOnly) return;
    asked = asked || Date.now();
    tell('look');
  }
  function open() {
    if (!waiting && !hostCan('mickam')) return; // PC versi lama, atau FarGrip-nya belum dibuka
    if (!secure()) { toast(tr('Browser hanya memberi mikrofon dan kamera di alamat https. Buka lewat alamat https server FarGrip-mu, atau pakai aplikasi FarGrip.'), null, null, 12000); return; }
    if (!el.box.hidden) { el.box.focus(); return; }
    note = ''; asked = 0;
    el.box.hidden = false;
    look();
    clearInterval(looker);
    looker = setInterval(() => { // yang belum ada bisa dipasang selagi panel ini terbuka
      if (!host || KINDS.some((k) => host[k] !== 'ready') || host.use === 'other') look();
      render();
    }, LOOK);
    render();
    listDevices();
    el.box.focus();
  }
  function close() {
    const mine = el.box.contains(document.activeElement);
    clearInterval(looker);
    el.box.hidden = true; note = '';
    if (mine) stage.focus();
  }

  // ---------- perangkat di sini ----------
  const picks = () => { try { return JSON.parse(localStorage.getItem(PICK)) || {}; } catch { return {}; } };
  // exact: dengan ideal Chromium tetap membuka mikrofon bawaan. Yang dipilih sedang tidak ada: yang bawaan, dan namanya tampil (using).
  function grab(k, id) {
    const by = id ? { deviceId: { exact: id } } : {};
    const got = navigator.mediaDevices.getUserMedia(k === 'mic'
      ? { audio: { ...by, echoCancellation: true, noiseSuppression: true, autoGainControl: true, channelCount: { ideal: 1 } } }
      : { video: { ...by, width: { ideal: 1280 }, height: { ideal: 720 }, frameRate: { ideal: 30, max: 30 } } })
      .then(async (s) => { S.mediaAll = await mediaAllowed(); return s.getTracks()[0]; });
    return id ? got.catch((e) => { if (e && ['OverconstrainedError', 'NotFoundError'].includes(e.name)) return grab(k, ''); throw e; }) : got; // i18n-ok: nama galat
  }
  // Kalimat untuk perangkat yang tidak bisa dibuka. Di aplikasi, penolakannya bisa datang dari Go (mediaMay): PC ini sedang dikendalikan.
  async function trouble(k, e) {
    const mic = k === 'mic';
    switch (e && e.name) {
      case 'NotFoundError': return mic ? tr('Tidak ada mikrofon di perangkat ini.') : tr('Tidak ada kamera di perangkat ini.');
      case 'NotAllowedError': case 'SecurityError':
        if (DROID) return mic ? tr('FarGrip belum boleh memakai mikrofon HP ini. Izinkan di Setelan HP › Aplikasi › FarGrip › Izin, lalu nyalakan lagi.') : tr('FarGrip belum boleh memakai kamera HP ini. Izinkan di Setelan HP › Aplikasi › FarGrip › Izin, lalu nyalakan lagi.');
        if (!APP) return mic ? tr('Browser tidak mengizinkan mikrofon untuk halaman ini. Izinkan lewat ikon di sebelah alamatnya, lalu nyalakan lagi.') : tr('Browser tidak mengizinkan kamera untuk halaman ini. Izinkan lewat ikon di sebelah alamatnya, lalu nyalakan lagi.');
        try { const me = (await localGet('/api/local')).body; if (me && me.sessions > 0) return tr('PC ini sedang dikendalikan dari jauh, jadi mikrofon dan kameranya tidak bisa dipinjamkan.'); } catch { /* sebab lain */ }
        return mic ? tr('Mikrofon tidak diizinkan. Periksa Settings › Privacy & security › Microphone di Windows, lalu nyalakan lagi.') : tr('Kamera tidak diizinkan. Periksa Settings › Privacy & security › Camera di Windows, lalu nyalakan lagi.');
    }
    return mic ? tr('Mikrofon tidak bisa dibuka, mungkin sedang dipakai program lain.') : tr('Kamera tidak bisa dibuka, mungkin sedang dipakai program lain.');
  }
  const stop = (t) => { if (t) { t.onended = t.onmute = t.onunmute = null; t.stop(); } };
  function release(k) { // perangkatnya dilepas sungguhan: lampunya mati
    const d = dev[k];
    d.n++; d.busy = false;
    stop(d.track);
    d.track = null;
    if (k === 'cam') { el.own.srcObject = null; if (link) link.camera(null); } else soundOff();
  }
  function use(k, t) {
    const d = dev[k];
    d.track = t;
    t.onended = () => { // tercabut: tidak diganti diam-diam dengan mikrofon atau kamera lain
      if (d.track !== t) return;
      off(k);
      say(k === 'mic' ? tr('Mikrofonnya tercabut, jadi berhenti dipinjamkan. Colokkan lagi atau pilih yang lain, lalu nyalakan.') : tr('Kameranya tercabut, jadi berhenti dipinjamkan. Colokkan lagi atau pilih yang lain, lalu nyalakan.'));
    };
    t.onmute = t.onunmute = () => { render(); if (d.track === t && t.muted && el.box.hidden) toast(using(k), null, null, 9000); };
    if (k === 'cam') { el.own.srcObject = new MediaStream([t]); el.own.play().catch(() => {}); if (link) link.camera(t); }
  }
  async function on(k) {
    const d = dev[k], n = ++d.n;
    d.want = d.busy = true; note = '';
    render();
    let t = null, why = '';
    if (k === 'mic') soundOn(); // selagi tekanannya masih berlaku: browser menahan suara tanpa itu
    try { t = await grab(k, picks()[k]); if (k === 'mic') await soundFrom(t); } catch (e) { why = await trouble(k, e); stop(t); t = null; }
    if (d.n !== n || !d.want || !(allowed() || waiting)) { stop(t); return; } // sementara itu dimatikan, atau sesinya berakhir
    d.busy = false;
    if (!t) { d.want = false; if (k === 'mic') soundOff(); say(why); return; }
    use(k, t);
    sync();
    render();
    listDevices();
  }
  function off(k) {
    dev[k].want = false;
    release(k);
    sync();
    render();
  }
  function flip(k) {
    if (dev[k].want) { note = ''; off(k); } else if (usable(k)) on(k);
  }
  async function choose(k, id) {
    try { localStorage.setItem(PICK, JSON.stringify({ ...picks(), [k]: id })); } catch { /* tidak diingat */ }
    const d = dev[k], was = d.track;
    if (!was) return;
    const n = ++d.n;
    note = '';
    let t = null, why = '';
    try { t = await grab(k, id); } catch (e) { // yang lama tetap jalan; HP hanya bisa membuka satu kamera, jadi di sana dilepas dulu
      why = await trouble(k, e);
      if (e && !['NotAllowedError', 'SecurityError', 'NotFoundError'].includes(e.name) && d.n === n) { // i18n-ok: nama galat
        release(k);
        on(k);
        return;
      }
    }
    if (d.n !== n || d.track !== was) { stop(t); return; }
    if (!t) { say(why); return; }
    if (k === 'mic') await soundFrom(t);
    if (d.n !== n || d.track !== was) { stop(t); return; }
    stop(was);
    use(k, t);
    render();
  }
  async function listDevices() {
    if (el.box.hidden) return;
    let all = [];
    try { all = await navigator.mediaDevices.enumerateDevices(); } catch { /* browser tanpa daftar */ }
    let named = true;
    const now = picks();
    for (const k of KINDS) {
      const s = row[k].pick, mine = all.filter((x) => x.kind === row[k].kind), list = mine.filter((x) => x.deviceId && x.deviceId !== 'default' && x.deviceId !== 'communications' && x.label);
      if (mine.length && !list.length) named = false;
      s.replaceChildren(new Option(tr('Bawaan perangkat ini'), ''), ...list.map((x) => new Option(x.label, x.deviceId)));
      s.value = list.some((x) => x.deviceId === now[k]) ? now[k] : '';
    }
    $('#lendDevHint').hidden = named;
  }

  // ---------- suara: potongan 20 ms ----------
  // rate 0 = laju perangkatnya sendiri; mickam-suara.js yang mengubahnya ke 24 kHz
  function newSound(rate) {
    const s = { ctx: rate ? new AudioContext({ sampleRate: rate, latencyHint: 'interactive' }) : new AudioContext(), node: null, src: null };
    const wake = () => { if (sound === s && s.ctx.state !== 'running') s.ctx.resume().catch(() => {}); };
    s.ready = s.ctx.audioWorklet.addModule('mickam-suara.js').then(() => {
      if (sound !== s) return;
      s.node = new AudioWorkletNode(s.ctx, 'mickam-suara', { numberOfInputs: 1, numberOfOutputs: 1, outputChannelCount: [1] });
      s.node.port.onmessage = (e) => { if (link) link.voice(e.data); };
      s.node.connect(s.ctx.destination); // keluarannya hening; tanpa tujuan, browser tidak menjalankannya
      s.ctx.onstatechange = wake; // HP menghentikannya, mis. saat ada telepon masuk
      wake();
    });
    s.ready.catch(() => {}); // galatnya diterima soundFrom
    return s;
  }
  function soundOn() { if (!sound) sound = newSound(24000); }
  async function soundFrom(track) {
    for (const own of [false, true]) {
      if (own) { soundOff(); sound = newSound(0); } else soundOn();
      const s = sound;
      await s.ready;
      if (sound !== s) return;
      let src;
      try { src = s.ctx.createMediaStreamSource(new MediaStream([track])); } catch (e) { if (own) throw e; continue; } // Firefox: laju suaranya harus sama dengan mikrofonnya
      if (s.src) s.src.disconnect();
      s.src = src;
      src.connect(s.node);
      return;
    }
  }
  function soundOff() {
    const s = sound;
    sound = null;
    if (!s) return;
    if (s.node) s.node.port.onmessage = null;
    s.ctx.onstatechange = null;
    s.ctx.close().catch(() => {});
  }

  // ---------- sambungan ke PC itu ----------
  // Satu sambungan = satu penawaran. Yang gagal ditutup dan diganti yang baru dengan nomor baru; PC itu menutup yang lama begitu nomor
  // barunya datang.
  // Gambar PC remote dan suara didahulukan, jadi kameranya dibatasi menurut jalur sesinya.
  const camKbps = () => (S.net && S.net.path === PATHS.relay ? 500 : S.net && S.net.near ? 2500 : 1000);
  function makeLink() {
    const id = [...crypto.getRandomValues(new Uint8Array(16))].map((x) => x.toString(16).padStart(2, '0')).join('');
    const conf = S.pc && S.pc.getConfiguration ? S.pc.getConfiguration() : {};
    // Sesinya lewat jalan kabel (app.js), tetapi izin mikrofon atau kameranya ternyata tersimpan: Chromium memakai tiap kartu sendiri, dan
    // dari soket seperti itu pintu-pintunya di 127.0.0.1 tidak terjangkau. Sambungan ini lalu seperti biasa, tanpa pintu itu.
    const plain = S.wayUp && S.mediaAll;
    const pc = new RTCPeerConnection(plain ? { iceServers: [...S.ice, ...(conf.iceServers || []).filter((x) => !/^turn:127\.0\.0\.1:/.test(x.urls[0]))] }
      : { iceServers: conf.iceServers || [], iceTransportPolicy: conf.iceTransportPolicy || 'all' });
    const dc = pc.createDataChannel('mic', { ordered: false, maxRetransmits: 0 });
    const tx = pc.addTransceiver('video', { direction: 'sendonly' });
    const early = [];
    let queue = [], seq = 0, sent = '', closed = false, timer = 0, up = 0, chain = Promise.resolve();
    const inTurn = (f) => { chain = chain.then(() => (closed ? null : f())).catch((e) => { console.error(e); redo(self); }); };
    const flags = () => ({ id, mic: lit('mic'), cam: lit('cam') });
    const flush = () => { while (queue.length && dc.readyState === 'open' && dc.bufferedAmount + PIECE <= AHEAD) dc.send(queue.shift()); };
    dc.bufferedAmountLowThreshold = PIECE;
    dc.onbufferedamountlow = flush;
    dc.onclose = () => redo(self); // PC itu menutupnya. connectionState baru mengatakannya belasan detik kemudian, dan selama itu tidak ada yang mendengar
    function limits() {
      const p = tx.sender.getParameters(), v = el.own;
      if (closed || !p.encodings || !p.encodings.length) return;
      Object.assign(p.encodings[0], { maxBitrate: camKbps() * 1000, maxFramerate: 30, scaleResolutionDownBy: Math.max(1, v.videoWidth / 1280 || 1, v.videoHeight / 720 || 1) });
      p.degradationPreference = 'balanced';
      tx.sender.setParameters(p).catch(() => {});
    }
    const self = {
      limits,
      is: (x) => x === id,
      steady: () => up > 0 && Date.now() - up > STEADY,
      voice(piece) { // 20 ms suara; nomornya naik juga untuk yang dibuang, jadi PC itu tahu ada yang hilang
        if (dc.readyState !== 'open' || !lit('mic') || dev.mic.track.muted) return;
        new DataView(piece).setUint16(0, seq, true);
        seq = (seq + 1) & 0xffff;
        queue.push(piece);
        if (queue.length > KEEP) queue.shift(); // jaringannya tersendat: suara lama dibuang, bukan dikirim terlambat
        flush();
      },
      camera(t) { inTurn(async () => { await tx.sender.replaceTrack(t); limits(); }); },
      flags() { // yang menyala berganti
        const f = flags(), now = JSON.stringify(f);
        if (!f.mic) queue = [];
        if (sent && sent !== now) { sent = now; tell('set', f); }
      },
      answer(sdp) {
        inTurn(async () => {
          if (pc.signalingState !== 'have-local-offer') return;
          await pc.setRemoteDescription({ type: 'answer', sdp });
          for (const c of early.splice(0)) await addCand(pc, c);
          limits();
        });
      },
      ice(c) { inTurn(() => { if (pc.remoteDescription) return addCand(pc, c); early.push(c); }); },
      close() {
        closed = true; queue = [];
        clearTimeout(timer);
        pc.onicecandidate = pc.onconnectionstatechange = dc.onbufferedamountlow = dc.onclose = null;
        pc.close();
      },
    };
    pc.onicecandidate = (e) => { if (e.candidate && e.candidate.candidate) offerCand(plain ? null : S.wayUp, e.candidate, (c) => tell('ice', { id, c: JSON.stringify(c) }), () => !closed && pc.connectionState !== 'connected'); };
    pc.onconnectionstatechange = () => {
      if (pc.connectionState === 'connected') { clearTimeout(timer); up = up || Date.now(); limits(); } else if (pc.connectionState === 'failed') redo(self);
    };
    timer = setTimeout(() => redo(self), JOIN);
    const vp8 = window.RTCRtpSender && RTCRtpSender.getCapabilities ? RTCRtpSender.getCapabilities('video').codecs.filter((c) => /^video\/vp8$/i.test(c.mimeType)) : [];
    if (vp8.length && tx.setCodecPreferences) tx.setCodecPreferences(vp8);
    inTurn(async () => {
      await tx.sender.replaceTrack(dev.cam.track);
      const offer = await pc.createOffer();
      if (closed) return;
      const f = flags();
      sent = JSON.stringify(f); held = id;
      // tanpa ekstensi arah gambar: gambar dari HP yang diputar sudah tegak saat dikirim. "on" mendahului kandidatnya.
      tell('on', { ...f, sdp: offer.sdp.replace(/^a=extmap:\d+(\/\w+)? urn:3gpp:video-orientation\r?\n/gm, '') });
      await pc.setLocalDescription(offer);
    });
    return self;
  }
  function unlink() { clearTimeout(retry); if (link) { link.close(); link = null; } }
  function letGo() { if (held) tell('off', { id: held }); held = ''; }
  function redo(l) { // sambungannya tidak jadi, atau putus sendiri selagi sesinya tetap jalan
    if (l !== link) return;
    if (l.steady()) tries = 0; // yang putus sesudah lama jalan dihitung dari awal
    unlink();
    if (tries++ < TRIES) { retry = setTimeout(sync, 1000 * tries); return; }
    letGo();
    halt();
    say(tr('Mikrofon dan kamera tidak bisa tersambung ke PC remote. Sesi remotenya tetap jalan.'));
  }
  function sync() { // samakan sambungannya dengan yang menyala
    if (waiting || !allowed()) return;
    if (!KINDS.some(lit)) { unlink(); letGo(); tries = 0; return; }
    if (link) link.flags(); else { clearTimeout(retry); link = makeLink(); }
  }
  function halt() { // semuanya mati di sini
    unlink();
    tries = 0; waiting = false; held = '';
    for (const k of KINDS) { dev[k].want = false; release(k); }
  }

  const WHY = {
    __proto__: null, other: OTHER(), view: VIEW(),
    failed: tr('PC remote tidak bisa memakai mikrofon atau kamera ini. Coba nyalakan lagi.'),
    ended: tr('PC remote berhenti memakai mikrofon dan kamera perangkat ini.'),
  };
  const str = (v) => (typeof v === 'string' ? v.slice(0, 200) : '');
  function msg(m) {
    switch (m.a) {
      case 'state': {
        const was = host || {};
        host = { mic: str(m.mic), micname: str(m.micname) || 'CABLE Output', cam: str(m.cam), camname: str(m.camname) || 'OBS Virtual Camera', use: str(m.use), add: m.add === true, quiet: str(m.quiet), self: m.self === true }; // i18n-ok: nama perangkat
        asked = 0;
        if (was.mic === 'missing' && usable('mic')) note = tr('VB-CABLE sudah terpasang. Sekarang nyalakan mikrofonnya.');
        else if (['missing', 'adding'].includes(was.cam) && usable('cam')) note = tr('Kamera virtualnya sudah terpasang. Sekarang nyalakan kameranya.');
        render();
        if (host.quiet && host.quiet !== was.quiet && lit('mic') && el.box.hidden) toast(quiet(), null, null, 9000);
        return;
      }
      case 'added': // kameranya tidak jadi dipasang
        say(m.why === 'denied' ? tr('Izin Administrator di PC remote ditolak, jadi kamera virtualnya belum dipasang.') : tr('Kamera virtualnya tidak bisa dipasang di PC remote. Mulai ulang PC itu, lalu coba lagi.'));
        return;
      case 'answer': if (link && link.is(m.id) && typeof m.sdp === 'string') link.answer(m.sdp); return;
      case 'ice':
        if (!link || !link.is(m.id) || typeof m.c !== 'string') return;
        try { link.ice(JSON.parse(m.c)); } catch { /* bukan kandidat */ }
        return;
      case 'off': // yang lama sudah diganti sambungan baru: tidak berlaku lagi
        if (!held || m.id !== held) return;
        halt();
        say(WHY[m.why] || WHY.ended);
        if (!el.box.hidden) look();
    }
  }

  $('#bLend').onclick = open;
  el.sign.onclick = () => { if (el.box.hidden) open(); else close(); };
  $('#lendClose').onclick = close;
  el.box.addEventListener('keydown', (e) => { if (e.key === 'Escape') { e.stopPropagation(); close(); } });
  const launch = (what, said) => { sendCtrl({ t: 'launch', target: PAGES[what] }); if (!S.viewOnly) toast(said); }; // mode lihat saja: sendCtrl yang menjelaskan
  for (const k of KINDS) {
    row[k].sw.onclick = () => flip(k);
    row[k].pick.onchange = () => choose(k, row[k].pick.value);
    row[k].page.onclick = () => launch(k, tr('Halamannya dibuka di PC remote'));
  }
  el.fix.onclick = () => launch(fixes() || 'sound', tr('Setelannya dibuka di PC remote'));
  el.add.onclick = () => { note = ''; tell('add'); render(); };
  el.own.addEventListener('resize', () => { if (link) link.limits(); }); // HP diputar, atau kameranya diganti
  if (navigator.mediaDevices && navigator.mediaDevices.addEventListener) navigator.mediaDevices.addEventListener('devicechange', listDevices);

  window.bdLend = {
    msg,
    on: () => KINDS.some(lit), // sedang dipinjamkan: orangnya ada di sini, walau tidak menyentuh apa pun
    path() { if (link) link.limits(); },
    // sesinya diteruskan di jalur yang baru. Sambungan ini masih di jalur yang lama, dan browser baru menyebutnya gagal belasan detik kemudian
    moved() { if (link) { unlink(); tries = 0; sync(); } },
    // pesan info: kemampuan PC itu diketahui, juga sesudah menyambung ulang
    info() {
      const back = waiting;
      waiting = false;
      if (allowed() && !S.hostViewOnly) {
        if (back) sync(); // yang dimatikan selagi putus dikabarkan sekarang (letGo)
        if (!el.box.hidden) look();
      } else {
        const lost = lending() || (back && !el.box.hidden);
        halt();
        if (lost) say(S.hostViewOnly ? VIEW() : tr('PC remote tidak lagi menerima mikrofon dan kamera dari perangkat ini.'));
      }
      render();
    },
    // sesinya berakhir. again = jaringannya putus dan sedang disambung ulang, juga tiap percobaan yang gagal: perangkatnya tetap
    // terbuka dan nomor sambungannya diingat, lalu dilanjutkan begitu sesinya kembali; panelnya juga tidak menutup
    down(again) {
      host = null; asked = 0; tries = 0;
      if (again) { waiting = true; unlink(); render(); return; }
      letGo();
      halt();
      close();
      render();
    },
  };
  render();
})();

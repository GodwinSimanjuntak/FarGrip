package main

// Mode privasi di sesi: permintaan pengontrol diteruskan ke privOwners (privacy.go), hasilnya dikabarkan balik.

import (
	"log"
	"time"
)

// setPrivacy menyalakan / mematikan mode privasi untuk pengontrol key. again = dipasang lagi oleh pengontrol, setelah
// menyambung ulang atau dari sesi sebelumnya, bukan diminta orangnya sekarang; hanya untuk log.
func (s *Session) setPrivacy(on bool, sp overlaySpec, key string, again bool) {
	h := s.h
	if s.gone.Load() {
		return
	}
	if !on {
		held := h.priv.off(key, s.sid)
		log.Printf("layar privasi: dimatikan oleh pengontrol (pengontrol lain masih memakainya: %s)", yaTidak(held))
		m := map[string]any{"t": "privacy", "ok": true, "on": false}
		if held {
			m["held"] = true
		}
		s.send(m)
		return
	}
	if sp.Off {
		log.Printf("overlay privasi: \"Matikan layar\" dari pengontrol versi lama diganti overlay hitam")
	}
	show := sp.norm()
	if again {
		show = h.priv.relight(show)
	}
	refuse := func(err error) {
		log.Printf("layar privasi: tidak dinyalakan: %v", err)
		s.send(privacyNo(err, !isPrivStop(err) && h.priv.has(s.sid)))
	}
	if !show.valid() {
		refuse(errPrivSpec)
		return
	}
	if privSelf(s.caller, h.selfID()) { // overlay-nya akan menutup jendela sesi yang memintanya
		refuse(errPrivSelf)
		return
	}
	h.priv.stops.restore(savedPrivStop())
	guard, lost, err := h.priv.acquire(key, s.sid, show)
	why := privLostText
	if isPrivStop(err) {
		why = privKilledText
	}
	h.privacyTell(lost, why)
	if err != nil {
		refuse(err)
		return
	}
	if s.gone.Load() { // ditutup selagi overlay dibuat: Close bisa sudah lewat sebelum pemiliknya dicatat
		h.priv.ended(s.sid, s.why)
		return
	}
	log.Printf("layar privasi: menyala (dipasang lagi oleh pengontrol: %s, keyboard dan mouse PC ini diblokir: %s, monitornya dimatikan: %s, tetap menyala setelah sesi: %s)",
		yaTidak(again), yaTidak(guard), yaTidak(show.Dark), yaTidak(show.Keep))
	m := privacyOn(sp, guard)
	m["at"] = time.Now().UnixMilli() // diingat pengontrol, lalu dibandingkannya dengan privStop dan privOff
	s.send(m)
}

// leavePrivacy: pengontrol key mengakhiri sesinya.
func (s *Session) leavePrivacy(key string) {
	held := s.h.priv.leave(key, s.sid)
	log.Printf("layar privasi: dilepas karena pengontrolnya selesai (masih menyala: %s)", yaTidak(held))
}

// privacyTyped: pengontrol mengetik pintasan darurat (Input.onShortcut). Layarnya ditutup di sini, tanpa sifat akhir. Selama
// jendelanya masih ada, true: F12 yang sampai ke Windows akan memicu hotkey-nya dan dihitung milik orang di depan PC.
func (h *Host) privacyTyped() bool {
	ovMu.Lock()
	open := ovCur != nil
	ovMu.Unlock()
	if !open || secureNow.Load() { // di layar kunci / UAC pintasannya tidak berlaku
		return false
	}
	if sids := h.priv.kill(0); sids != nil {
		log.Printf("layar privasi: dimatikan dengan pintasan yang diketik pengontrol")
		h.privacyTell(sids, privFarText)
	}
	return true
}

// privacyKilled: overlay dimatikan orang di depan PC (pintasan darurat); pengontrol yang menyalakannya diberi tahu.
// Dipanggil thread jendela atau thread hook: dicatat sekarang, supaya permintaan yang datang bersamaan sudah ditolak, sisanya
// di belakang.
func (h *Host) privacyKilled(gen uint64) {
	at := h.priv.stops.mark()
	go func() {
		defer guard("layar privasi")
		savePrivStop(at, time.Now()) // lebih dulu: pengontrol bisa memulai ulang FarGrip supaya catatannya hilang
		log.Printf("layar privasi: dimatikan dari PC ini, tidak bisa dinyalakan lagi selama %v, dan selama sesi yang sekarang terbuka belum berakhir", privStopFor)
		h.privacyTell(h.priv.kill(gen), privKilledText)
	}()
}

func (h *Host) privacyTell(sids []string, why string) { h.tellSids(sids, privacyEnded(why)) }

// monitorsTold (monSwitch.tell): hasil "Matikan layar" untuk pengontrol yang sedang menyalakan mode privasi.
func (h *Host) monitorsTold(r monReport) {
	h.tellSids(h.priv.sids(), privacyMon(r))
	if r.Virt && !h.virtWatched.Swap(true) {
		go h.watchVirt()
	}
}

const virtBlind = 20 * time.Second // selama ini tanpa satu gambar pun, layar virtualnya dianggap tidak bisa direkam di PC ini

// watchVirt berjaga selama desktopnya di layar virtual: bila gambarnya tidak sampai ke sesi, monitor aslinya dikembalikan.
func (h *Host) watchVirt() {
	defer h.virtWatched.Store(false)
	defer guard("layar virtual")
	for monitors.virt() {
		time.Sleep(2 * time.Second)
		h.mu.Lock()
		m := h.media
		h.mu.Unlock()
		if m != nil && m.blindFor() > virtBlind {
			log.Printf("layar virtual: perekamnya tidak mendapat gambar selama %v", virtBlind)
			monitors.blind()
			return
		}
	}
}

// setupVirt: pengontrol meminta layar virtualnya dipasang di PC ini. Dikerjakan agen SYSTEM, jadi Windows tidak bertanya apa pun.
func (s *Session) setupVirt() {
	defer guard("pasang layar virtual")
	f, err := agentOpen(agentHello{Role: "layar", Act: virtSetup}, agentUpWait)
	if err == nil {
		err = virtAnswer(f, 3*time.Minute)
		f.Close()
	}
	r := map[string]any{"t": "privsetup", "ok": err == nil}
	if err != nil {
		log.Printf("layar virtual: tidak terpasang: %v", err)
		r["err"] = err.Error()
	}
	s.send(r)
	if err == nil {
		monitors.again() // pemegang monitornya langsung memakainya
	}
}

func (h *Host) tellSids(sids []string, m map[string]any) {
	for _, sid := range sids {
		h.mu.Lock()
		s := h.sessions[sid]
		h.mu.Unlock()
		if s != nil {
			s.send(m)
		}
	}
}

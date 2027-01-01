package host

import (
	"log"
	"time"

	"fargrip/internal/agent"
	"fargrip/internal/common"
	"fargrip/internal/privacy"
)

// setPrivacy menyalakan / mematikan mode privasi untuk pengontrol key. again = dipasang lagi oleh pengontrol, setelah
// menyambung ulang atau dari sesi sebelumnya, bukan diminta orangnya sekarang; same = beserta itu isinya tetap yang sedang tampil (Relight).
func (s *Session) setPrivacy(on bool, sp privacy.OverlaySpec, key string, again, same bool) {
	h := s.H
	if s.gone.Load() {
		return
	}
	if !on {
		held := h.Priv.Off(key, s.Sid)
		log.Printf("layar privasi: dimatikan oleh pengontrol (pengontrol lain masih memakainya: %s)", common.YaTidak(held))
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
	show := sp.Norm()
	if again {
		show = h.Priv.Relight(show, same)
	}
	refuse := func(err error) {
		log.Printf("layar privasi: tidak dinyalakan: %v", err)
		s.send(privacy.PrivacyNo(err, !privacy.IsPrivStop(err) && h.Priv.Has(s.Sid)))
	}
	if !show.Valid() {
		refuse(privacy.ErrPrivSpec)
		return
	}
	if privacy.PrivSelf(s.caller, h.selfID()) { // overlay-nya akan menutup jendela sesi yang memintanya
		refuse(privacy.ErrPrivSelf)
		return
	}
	h.Priv.Stops.Restore(privacy.SavedPrivStop())
	guard, lost, err := h.Priv.Acquire(key, s.Sid, show)
	why := privacy.PrivLostText
	if privacy.IsPrivStop(err) {
		why = privacy.PrivKilledText
	}
	h.privacyTell(lost, why)
	if err != nil {
		refuse(err)
		return
	}
	if s.gone.Load() { // ditutup selagi overlay dibuat: Close bisa sudah lewat sebelum pemiliknya dicatat
		h.Priv.Ended(s.Sid, s.why)
		return
	}
	log.Printf("layar privasi: menyala (dipasang lagi oleh pengontrol: %s, keyboard dan mouse PC ini diblokir: %s, monitornya dimatikan: %s, tetap menyala setelah sesi: %s)",
		common.YaTidak(again), common.YaTidak(guard), common.YaTidak(show.Dark), common.YaTidak(show.Keep))
	m := privacy.PrivacyOn(sp, guard)
	m["at"] = time.Now().UnixMilli() // diingat pengontrol, lalu dibandingkannya dengan privStop dan privOff
	if need := show.Missing(); need != nil {
		m["need"] = need
	}
	s.send(m)
}

// privPic: satu potong gambar untuk overlay yang diubah pengontrolnya (privacy.Pics).
func (s *Session) privPic(id string, i, n int, d string) {
	p, done, err := s.picIn.Add(id, i, n, d)
	if err == nil {
		if !done {
			return
		}
		err = privacy.Pics.Put(id, p)
	}
	r := map[string]any{"t": "privpic", "id": id, "ok": err == nil}
	if err != nil {
		log.Printf("layar privasi: gambar dari pengontrol tidak dipakai: %v", err)
		r["err"] = err.Error()
	} else {
		s.H.Priv.Redraw(id)
	}
	s.send(r)
}

// leavePrivacy: pengontrol key mengakhiri sesinya.
func (s *Session) leavePrivacy(key string) {
	held := s.H.Priv.Leave(key, s.Sid)
	log.Printf("layar privasi: dilepas karena pengontrolnya selesai (masih menyala: %s)", common.YaTidak(held))
}

// privacyTyped: pengontrol mengetik pintasan darurat (Input.OnShortcut). Layarnya ditutup di sini, tanpa sifat akhir. Selama
// jendelanya masih ada, true: F12 yang sampai ke Windows akan memicu hotkey-nya dan dihitung milik orang di depan PC.
func (h *Host) privacyTyped() bool {
	privacy.OvMu.Lock()
	open := privacy.OvCur != nil
	privacy.OvMu.Unlock()
	if !open || agent.SecureNow.Load() { // di layar kunci / UAC pintasannya tidak berlaku
		return false
	}
	if sids := h.Priv.Kill(0); sids != nil {
		log.Printf("layar privasi: dimatikan dengan pintasan yang diketik pengontrol")
		h.privacyTell(sids, privacy.PrivFarText)
	}
	return true
}

// privacyKilled: overlay dimatikan orang di depan PC (pintasan darurat); pengontrol yang menyalakannya diberi tahu.
// Dipanggil thread jendela atau thread hook: dicatat sekarang, supaya permintaan yang datang bersamaan sudah ditolak, sisanya
// di belakang.
func (h *Host) privacyKilled(gen uint64) {
	at := h.Priv.Stops.Mark()
	go func() {
		defer common.Guard("layar privasi")
		privacy.SavePrivStop(at, time.Now()) // lebih dulu: pengontrol bisa memulai ulang FarGrip supaya catatannya hilang
		log.Printf("layar privasi: dimatikan dari PC ini, tidak bisa dinyalakan lagi selama %v, dan selama sesi yang sekarang terbuka belum berakhir", privacy.PrivStopFor)
		h.privacyTell(h.Priv.Kill(gen), privacy.PrivKilledText)
		h.Lock.Kill(lockByPerson)
	}()
}

func (h *Host) privacyTell(sids []string, why string) { h.tellSids(sids, privacy.PrivacyEnded(why)) }

// monitorsTold (MonSwitch.tell): hasil "Matikan layar" untuk pengontrol yang sedang menyalakan mode privasi.
func (h *Host) monitorsTold(r privacy.MonReport) {
	h.tellSids(h.Priv.Sids(), privacy.PrivacyMon(r))
	if r.Virt && !h.virtWatched.Swap(true) {
		go h.watchVirt()
	}
}

// watchVirt berjaga selama desktopnya di layar virtual: bila gambarnya tidak sampai ke sesi, monitor aslinya dikembalikan.
func (h *Host) watchVirt() {
	defer h.virtWatched.Store(false)
	defer common.Guard("layar virtual")
	for privacy.Monitors.Virt() {
		time.Sleep(2 * time.Second)
		h.Mu.Lock()
		m := h.media
		h.Mu.Unlock()
		if m != nil && m.BlindFor() > privacy.VirtBlind {
			log.Printf("layar virtual: perekamnya tidak mendapat gambar selama %v", privacy.VirtBlind)
			privacy.Monitors.Blind()
			return
		}
	}
}

// SetupVirt: pengontrol meminta layar virtualnya dipasang di PC ini. Dikerjakan agen SYSTEM, jadi Windows tidak bertanya apa pun.
func (s *Session) setupVirt() {
	defer common.Guard("pasang layar virtual")
	f, err := agent.AgentOpen(agent.AgentHello{Role: "layar", Act: privacy.VirtSetup}, agent.AgentUpWait)
	if err == nil {
		err = privacy.VirtAnswer(f, 3*time.Minute)
		f.Close()
	}
	r := map[string]any{"t": "privsetup", "ok": err == nil}
	if err != nil {
		log.Printf("layar virtual: tidak terpasang: %v", err)
		r["err"] = err.Error()
	}
	s.send(r)
	if err == nil {
		privacy.Monitors.Again() // pemegang monitornya langsung memakainya
	}
}

func (h *Host) tellSids(sids []string, m map[string]any) {
	for _, sid := range sids {
		h.Mu.Lock()
		s := h.Sessions[sid]
		h.Mu.Unlock()
		if s != nil {
			s.send(m)
		}
	}
}

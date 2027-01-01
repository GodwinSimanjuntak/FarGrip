package host

import (
	"log"
	"time"

	"fargrip/internal/common"
	"fargrip/internal/power"
	"fargrip/internal/wake"

	"github.com/pion/webrtc/v4"
)

// trackAwake: sesi baru ikut menjaga PC ini menyala sampai Session.Close.
func trackAwake(s *Session) {
	kind := power.AwakeFull
	switch {
	case s.Term != nil:
		kind = power.AwakeTerm
	case s.Input.ViewOnly.Load():
		kind = power.AwakeView
	}
	power.Awake.Open(s.Sid, kind, s.sayAway)
	if s.gone.Load() { // ditutup selagi dibuat: Close bisa sudah lewat sebelum dicatat
		power.Awake.Close(s.Sid)
	}
}

// sayAway mengabari pengontrol bahwa sesinya dianggap ditinggal, jadi layar PC ini boleh mati dan terkunci menurut
// aturan Windows, atau bahwa sesinya dipakai lagi. Pengontrol versi lama mengabaikannya.
func (s *Session) sayAway(on bool) {
	s.send(map[string]any{"t": "away", "on": on})
	if !on {
		// mulai lagi begitu layarnya sempat menyala
		time.AfterFunc(time.Second, s.Media.Revive)
	}
}

// watchPower mendengarkan kabar tidur / bangun dari Windows, dan mencatat jenis tidur PC ini.
func (h *Host) watchPower() {
	log.Printf("daya: Modern Standby %s", power.StandbyText(wake.PowerCaps()))
	w := h.suspendWatch()
	wake.BeforeScreenSleep = func() {
		w.SetAlone(false) // ini dan suspend juga dikerjakan w.event saat PC akan tidur
		w.Suspend()
		if !power.Awake.Rest(time.Second) {
			log.Printf("daya: permintaan supaya PC ini tetap menyala belum dilepas saat layarnya dimatikan")
		}
	}
	if _, err := power.OnSuspendResume(func(typ uint32) {
		wake.WakeTest.Load().Event(typ) // dulu: persiapan tidur di bawah bisa makan waktu
		w.Event(typ)
	}); err != nil {
		log.Printf("daya: kabar tidur / bangun tidak tersedia: %v", err)
	}
}

func (h *Host) suspendWatch() *power.SuspendWatch {
	return &power.SuspendWatch{
		Before: func() { power.BeforeSuspend() },
		Sessions: func() []common.Closer {
			var list []common.Closer
			h.Each(func(s *Session) { list = append(list, s) })
			return list
		},
		Connecting: h.connectingViaHub,
		Reconnect:  h.hubReconnect,
		Renew:      power.Awake.Renew,
		Alone: func(on bool) { // tanpa "Izinkan menyalakan PC ini dari jauh" tidak ada yang ditunggu
			h.Mu.Lock()
			on = on && h.Cfg.WakeLAN
			h.Mu.Unlock()
			power.Awake.SetAlone(on)
		},
		Wait:   power.SuspendWait,
		Settle: power.ResumeSettle,
	}
}

// connectingViaHub: ada permintaan yang sedang ditanyakan ke orang di PC ini, atau sesi yang belum tersambung dan masih bertukar
// pesan lewat koneksi hub yang sekarang. Sesi yang jalurnya sudah pernah jadi (juga yang sedang terputus) dan sesi lewat hub
// lokal tidak dihitung.
func (h *Host) connectingViaHub() bool {
	h.Mu.Lock()
	ws, found := h.HubWS.Load(), len(h.Asking) > 0
	h.Mu.Unlock()
	h.Each(func(s *Session) {
		if sig, _, _ := s.link(); s.gone.Load() || sig != ws {
			return
		}
		switch s.Pc.ConnectionState() {
		case webrtc.PeerConnectionStateNew, webrtc.PeerConnectionStateConnecting:
			found = true
		}
	})
	return found
}

package host

// Sesi yang diteruskan. VPN yang dinyalakan, dimatikan, atau pindah server di salah satu ujungnya mematikan jalurnya tanpa kabar. Pengontrolnya
// mengetuk lewat hub, membuktikan diri seperti biasa, dan dengan kunci sesi lamanya ia membuktikan sesi mana yang miliknya (access.SessAfter).
// Kalau ia meminta sesi itu diteruskan ("resume"), yang diganti hanya sambungan hub dan jalurnya: gambar, kanal, file, privasi, dan
// pilihannya tetap. Yang tidak bisa diteruskan dibuka lagi dari awal, seperti untuk pengontrol versi lama.

import (
	"log"
	"time"

	"fargrip/internal/access"
	"fargrip/internal/network"
	"fargrip/internal/proto"
	relaypkg "fargrip/internal/relay"

	"github.com/pion/webrtc/v4"
)

// link = sambungan hub yang dipakai sesi ini sekarang: koneksinya, nomornya di sana, dan kunci verifikasinya.
func (s *Session) link() (ws *proto.WsConn, sid string, ke []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sid = s.sigSid; sid == "" {
		sid = s.Sid
	}
	return s.Sig, sid, s.Ke
}

// holder = penahan jalur VPN yang sedang berlaku.
func (s *Session) holder() *network.VpnGate {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.gate
}

// alive: jalur langsung sesi ini hidup, atau baru saja diam dan masih bisa diteruskan (resume). Yang tidak kembali ditutup pion sendiri ("failed").
func (s *Session) alive() bool {
	st := s.Pc.ConnectionState()
	return st == webrtc.PeerConnectionStateConnected ||
		s.Term == nil && s.Up.Once.Load() && (st == webrtc.PeerConnectionStateDisconnected || st == webrtc.PeerConnectionStateConnecting)
}

// linked = sesi yang sedang memakai nomor sid di koneksi hub ws. Nomor lama sesi yang sudah diteruskan tidak dikenal lagi, jadi kabar hub bahwa
// sambungan lamanya putus tidak menyentuhnya.
func (h *Host) linked(ws *proto.WsConn, sid string) (found *Session) {
	h.Each(func(s *Session) {
		if sig, id, _ := s.link(); sig == ws && id == sid {
			found = s
		}
	})
	return found
}

// resume meneruskan sesi yang terbukti milik pemanggil m. false = sesi itu sudah tidak ada, atau tidak bisa diteruskan: buka yang baru.
func (h *Host) resume(ws *proto.WsConn, m proto.Msg, ke []byte) bool {
	h.Mu.Lock()
	s := h.Sessions[m.Cred.Back]
	h.Mu.Unlock()
	if s == nil || s.Pc.ConnectionState() == webrtc.PeerConnectionStateFailed || s.Pc.ConnectionState() == webrtc.PeerConnectionStateClosed {
		return false
	}
	s.mu.Lock()
	if s.closed || !s.Up.Once.Load() || s.Cred.Mode != m.Cred.Mode {
		s.mu.Unlock()
		return false
	}
	sig, sid, was := s.Sig, s.sigSid, s.Ke
	s.Sig, s.sigSid, s.Ke = ws, m.SID, ke
	s.remote, s.queued, s.asked = false, nil, time.Now()
	s.gate = s.gate.Again(network.FreshIfaces(), s.cable.Swap(false)) // jaringannya bisa berganti lagi sebelum jalur barunya dipilih
	gate := s.gate
	s.mu.Unlock()
	h.Ends().Renewed(s.Sid, ke)
	log.Printf("sesi %s: jalurnya putus, diteruskan lewat permintaan baru dari %s", s.Sid[:6], access.ConnName(m))
	conf := webrtc.Configuration{ICEServers: network.AgainICE(h.lastICE(), toPionICE(relaypkg.CleanRelayICE(m.ICE)))}
	if h.relayOnly {
		conf.ICETransportPolicy = webrtc.ICETransportPolicyRelay
	}
	if err := s.Pc.SetConfiguration(conf); err != nil {
		log.Printf("sesi %s: server jalurnya tetap yang lama: %v", s.Sid[:6], err)
	}
	if err := network.RestartOffer(s.Pc, s.bindGate(gate), s.near.Load(), s.offerTo()); err != nil {
		log.Printf("sesi %s: tidak bisa diteruskan: %v", s.Sid[:6], err)
		s.mu.Lock()
		s.Sig, s.sigSid, s.Ke = sig, sid, was // nomor yang baru dipakai sesi penggantinya
		s.mu.Unlock()
		return false
	}
	return true
}

const pathSettle = 2500 * time.Millisecond // laporan RTCP datang sedetik sekali

// onResumed: jalur sesi ini tersambung. Kalau itu jalur yang baru (resume), rateLoop langsung menilainya. true = gambar utuhnya sudah diminta
// sejak jalur pertama terbukti (nudge).
func (s *Session) onResumed() bool {
	s.mu.Lock()
	asked, keyed := s.asked, s.keyed
	s.asked, s.keyed = time.Time{}, false
	s.mu.Unlock()
	if asked.IsZero() {
		return false
	}
	log.Printf("sesi %s: diteruskan, jalur barunya dipilih %v sesudah diminta", s.Sid[:6], time.Since(asked).Round(time.Millisecond))
	s.fresh.Store(true)
	s.settled.Store(time.Now().Add(pathSettle).UnixNano())
	select {
	case s.look <- struct{}{}:
	default:
	}
	return keyed
}

// nudge: satu jalur sudah terbukti (VpnGate.Through), jadi gambarnya jalan lagi. Yang hilang selagi jalurnya mati tidak akan datang, dan sesudahnya
// pengontrolnya tidak bisa membaca apa pun sampai ada gambar yang utuh: dikirim sekarang, tidak menunggu jalurnya dipilih (0,2 detik, lewat relay
// sampai 5 detik). Pesan ke pengontrolnya baru diulang SCTP sampai sedetik lagi: beberapa pesan kecil membuatnya terlihat hilang sekarang juga,
// dan langsung dikirim lagi.
func (s *Session) nudge() {
	s.mu.Lock()
	asked := s.asked
	s.keyed = !asked.IsZero()
	s.mu.Unlock()
	if !asked.IsZero() {
		videoStream(s.ssrc).Skip()
		s.settled.Store(time.Now().Add(pathSettle).UnixNano())
		s.Media.RequestKeyframe(true)
		log.Printf("sesi %s: jalur pertama terbukti %v sesudah diminta", s.Sid[:6], time.Since(asked).Round(time.Millisecond))
	}
	for range 4 {
		time.Sleep(15 * time.Millisecond)
		s.send(map[string]any{"t": "deaf", "on": false})
	}
}

// lastICE = server ICE yang terakhir diketahui, tanpa menanyakan hub dulu: gambarnya sedang berhenti, dan jaringannya baru saja berganti.
func (h *Host) lastICE() []webrtc.ICEServer {
	h.Mu.Lock()
	defer h.Mu.Unlock()
	if h.boot.Turn == "" && h.hubICE != nil {
		return h.hubICE
	}
	return h.ice
}

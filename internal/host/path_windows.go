package host

import (
	"encoding/json"
	"log"
	"time"

	"fargrip/internal/common"
	"fargrip/internal/network"
	"fargrip/internal/proto"

	"github.com/pion/webrtc/v4"
)

// bindGate menyambungkan penahan kandidat VPN ke sesi ini dan sambungan hub-nya yang sekarang, sebelum ada kandidat, dan mencatat daftar kartu
// ke log, sekali per jalur.
func (s *Session) bindGate(g *network.VpnGate) *network.VpnGate {
	ws, sid, _ := s.link()
	g.Tag = "sesi " + s.Sid[:6]
	log.Printf("%s: jaringan: %s", g.Tag, network.IfaceTable(g.Ifs))
	g.Send = func(c webrtc.ICECandidateInit) {
		b, _ := json.Marshal(c)
		ws.Send(proto.Msg{T: "ice", SID: sid, Candidate: b})
	}
	g.Add = func(c webrtc.ICECandidateInit) { s.Pc.AddICECandidate(c) }
	g.Relay = func() time.Duration { return network.RelayRTT(s.Pc) }
	g.Done = func() bool {
		if s.gone.Load() {
			return true
		}
		if st := s.Pc.ICEConnectionState(); st != webrtc.ICEConnectionStateConnected && st != webrtc.ICEConnectionStateCompleted {
			return false
		}
		pair := s.icePair()
		return pair == nil || g.Direct(network.CardAddr(pair.Local))
	}
	g.Through = s.nudge
	return g
}

// netMsg = pesan "net" untuk pengontrol. "shut": VPN di PC ini menutup jalan langsungnya (VpnGate.ShutBy).
func (s *Session) netMsg(m map[string]any) map[string]any {
	m = s.path.NetMsg(m)
	if v := s.holder().ShutBy(s.path.Cls); v != "" {
		m["shut"] = v
	}
	return m
}

// icePair = pasangan ICE yang sedang dipakai; nil = belum ada.
func (s *Session) icePair() *webrtc.ICECandidatePair {
	sctp := s.Pc.SCTP()
	if sctp == nil || sctp.Transport() == nil {
		return nil
	}
	pair, err := sctp.Transport().ICETransport().GetSelectedCandidatePair()
	if err != nil {
		return nil
	}
	return pair
}

// readPath mencatat pasangan ICE yang sedang dipakai; true bila berganti.
func (s *Session) readPath() bool {
	pair := s.icePair()
	if pair == nil {
		return false
	}
	ifs := s.holder().Ifs
	s.cable.Store(network.LocalVPN(network.CardAddr(pair.Local), ifs) == "")
	return s.path.Set(network.LocalEnd(pair.Local, ifs), network.CandInfo{Typ: pair.Remote.Typ.String(), Addr: pair.Remote.Address}, network.NetIfaces, s.pathRTT())
}

// judgePath menilai ulang jalur, dipanggil rateLoop tiap detik. changed = jalur atau perlakuannya berganti (pengontrol
// perlu dikabari), treat = perlakuannya yang berganti (bitrate dan buffer ikut). lower seperti di PathJudge.observe.
func (s *Session) judgePath(now time.Time, loss float64, lower bool) (changed, treat bool) {
	was := s.path.Near()
	changed = s.readPath()
	changed = s.path.Observe(now, s.pathRTT(), loss, lower) || changed
	s.near.Store(s.path.Near())
	return changed, s.path.Near() != was
}

// termPathLoop menilai jalur sesi terminal tiap detik dan mengabarkannya ke jendela terminal, saat kanal ctrl terbuka dan
// tiap kali berubah. Sesi terminal tidak punya video, jadi hanya RTT yang dinilai.
func (s *Session) termPathLoop() {
	defer common.Guard("terminal jalur")
	t := time.NewTicker(time.Second)
	defer t.Stop()
	s.readPath()
	for changed := true; !s.gone.Load(); {
		if changed {
			log.Printf("terminal %s: %s", s.Sid[:6], &s.path)
			s.send(s.netMsg(map[string]any{}))
		}
		changed, _ = s.judgePath(<-t.C, 0, false)
	}
}

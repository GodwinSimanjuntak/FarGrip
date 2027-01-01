package network

// Jalur baru untuk sesi yang sudah jalan. VPN yang dinyalakan, dimatikan, atau pindah server mematikan jalur lamanya, dan yang perlu diganti hanya
// jalurnya: enkripsi, kanal, encoder, dan file yang sedang dikirim tetap. Dulu sesinya ditutup dan dibuka lagi dari nol: 3,5 sampai 8 detik
// tanpa gambar, hampir semuanya bukan karena VPN-nya (rencana/desain/jaringan-berganti.md).

import (
	"errors"
	"log"
	"net"
	"net/netip"
	"reflect"
	"strings"
	"time"
	"unsafe"

	"fargrip/internal/common"

	"github.com/pion/ice/v4"
	"github.com/pion/stun/v4"
	"github.com/pion/transport/v5"
	"github.com/pion/webrtc/v4"
)

// RestartOffer mencari jalur baru untuk koneksi yang sudah jalan (ICE restart) dan mengirim offer-nya. Jalur yang lama ditutup saat itu juga, jadi
// hanya untuk yang sudah mati. gate dari VpnGate.Again; near = jalur yang mati itu jaringan yang sama.
func RestartOffer(pc *webrtc.PeerConnection, gate *VpnGate, near bool, sendOffer func(sdp string)) error {
	start := time.Now()
	a, err := iceAgent(pc)
	if err == nil && !gate.custom && gate.state == holdOn {
		err = gate.bind(a)
	}
	if err != nil {
		log.Printf("%s: jalur barunya dicari dengan soket yang tidak terikat ke kartu: %v", gate.Tag, err)
	}
	gate.hurry = func() {
		if a == nil {
			return
		}
		passed := time.Since(start)
		gate.mu.Lock()
		gate.trip = passed
		gate.mu.Unlock()
		if err := gate.quicken(a, near, passed); err != nil {
			log.Printf("%s: jalur barunya dicari dengan jeda yang biasa: %v", gate.Tag, err)
			return
		}
		go gate.push(a)
	}
	return offer(pc, gate, &webrtc.OfferOptions{ICERestart: true}, sendOffer)
}

// Answering: jawaban pengontrolnya datang, dan sebentar lagi dipasang. Di jalur baru jedanya dihitung dari sini: jaringan pengontrolnya bisa baru
// siap beberapa detik sesudah offer, dan selama itu tidak ada yang bisa dicoba.
func (g *VpnGate) Answering(sdp string) {
	if g != nil {
		g.mark.answer(sdp)
	}
	if g != nil && g.hurry != nil {
		g.hurry()
	}
}

// bind: sesi yang dibuka tanpa kartu VPN memakai soket yang tidak terikat ke kartu mana pun, dan sesudah ada VPN semuanya akan lewat sana, juga bila
// kabelnya masih terbuka. Mulai sekarang tiap kartu punya soketnya sendiri, seperti sesi yang dibuka dengan kartu VPN (Settings). Hanya selagi
// tidak ada kandidat yang sedang dikumpulkan: yang mengumpulkannya membaca isi yang diganti di sini.
func (g *VpnGate) bind(a *ice.Agent) error {
	return a.UpdateOptions(func(a *ice.Agent) error {
		state, serr := inside[ice.GatheringState](a, "gatheringState")
		own, oerr := inside[transport.Net](a, "net")
		cards, cerr := inside[func(string) bool](a, "interfaceFilter")
		remote, rerr := inside[func(net.IP) bool](a, "remoteIPFilter")
		if err := errors.Join(serr, oerr, cerr, rerr); err != nil {
			return err
		}
		if *state != ice.GatheringStateComplete {
			return errors.New("kandidat yang lama masih dikumpulkan")
		}
		now := g.own()
		*own, *cards, *remote = cableFirst{*own, now}, everyCard, now.allowIP
		return nil
	})
}

// quickWaits = jeda sebelum jalur lewat alamat publik, dan yang mungkin memutar lewat relay, boleh dipilih, sejak jawabannya datang. Gambar dan
// kendalinya tidak menunggu ini: sebelum ada yang terpilih, kedua ujungnya sudah memakai jalur pertama yang terbukti (steer). Pilihannya berlaku
// sampai jaringannya berganti lagi, jadi jalan langsung dipilih begitu terbukti, dan yang memutar menunggu lama (againRelay). Chromium mencoba
// pasangannya satu per satu, 48 ms sekali. prflx = alamat yang baru dikenal dari kirimannya: relay pengontrol pun tampak seperti itu sampai
// kandidatnya sendiri tiba, dan pion mengira jalur itu lebih baik daripada yang langsung.
func (g *VpnGate) quickWaits(near bool) (srflx, prflx, relay time.Duration) {
	srflx, prflx, relay = 50*time.Millisecond, 1500*time.Millisecond, againRelay
	switch {
	case near: // nama .local pengontrolnya perlu diterjemahkan dulu
		srflx = 500 * time.Millisecond
	case g.open(): // VPN-nya tidak ditahan, tetapi kabelnya ternyata masih terbuka: jalan langsung lewat sana diberi waktu untuk menang
		srflx = time.Second
	}
	return srflx, prflx, relay
}

// open: PC ini memakai VPN untuk semua lalu lintasnya, dan kartu fisiknya tetap sampai ke internet: server STUN sudah menjawab lewat sana. Yang
// menutup kabelnya (Proton VPN) ketahuan dari tidak adanya jawaban itu: lewat kabel ia datang jauh lebih dulu daripada jawaban pengontrolnya.
func (g *VpnGate) open() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.route != "" && g.cable
}

const (
	pushEvery = 50 * time.Millisecond // jarak pemeriksaan selama jalur barunya dicari. Bawaan pion 200 ms, dan ia menunggunya tiga sampai empat kali
	pushHard  = 1500 * time.Millisecond
	pushFor   = againRelay + time.Second // sampai relay pun pasti sudah dipilih
)

// quicken memasang quickWaits dan pairTries. Pion hanya menerimanya saat koneksinya dibuat, jadi di sini ditulis langsung ke agen ICE-nya, di
// goroutine agen itu sendiri (UpdateOptions). Di versi pion yang menyimpannya di tempat lain semuanya tetap seperti biasa (TestQuicken). Pion
// menghitung jedanya sejak offer dibuat: passed = yang sudah lewat.
func (g *VpnGate) quicken(a *ice.Agent, near bool, passed time.Duration) error {
	srflx, prflx, relay := g.quickWaits(near)
	return a.UpdateOptions(func(a *ice.Agent) error {
		s, serr := inside[time.Duration](a, "srflxAcceptanceMinWait")
		p, perr := inside[time.Duration](a, "prflxAcceptanceMinWait")
		r, rerr := inside[time.Duration](a, "relayAcceptanceMinWait")
		n, nerr := inside[uint16](a, "maxBindingRequests")
		if err := errors.Join(serr, perr, rerr, nerr); err != nil { // hanya bila semuanya ada
			return err
		}
		*s, *p, *r, *n = passed+srflx, passed+prflx, passed+relay, pairTries
		return nil
	})
}

// push membuat pion memeriksa jalur-jalurnya tiap pushEvery selama pushHard, lalu seperti biasa. Ketukannya sama dengan yang dipakai pion sendiri
// saat ada kandidat baru. Begitu satu jalur terbukti, pengontrolnya disuruh memakainya (steer), dan Through dipanggil.
func (g *VpnGate) push(a *ice.Agent) {
	defer common.Guard("jalur baru")
	tick, err := inside[chan bool](a, "forceCandidateContact")
	if err != nil {
		return
	}
	proven, told, at := false, (*ice.CandidatePair)(nil), time.Time{}
	for start := time.Now(); time.Since(start) < pushFor; time.Sleep(pushEvery) {
		pair, err := a.GetSelectedCandidatePair()
		if err != nil {
			return
		}
		if pair == nil {
			if now, msg := steer(a); now != nil && (now != told || time.Since(at) > steerEvery) {
				now.Write(msg)
				told, at = now, time.Now()
			}
		}
		if !proven && (pair != nil || told != nil) {
			proven = true
			g.mu.Lock()
			g.proven = true
			g.mu.Unlock()
			if g.Through != nil {
				g.Through()
			}
		}
		if pair != nil {
			return
		}
		if c, err := a.GetRemoteCandidates(); err != nil || len(c) == 0 || time.Since(start) > pushHard {
			continue
		}
		select {
		case *tick <- true:
		default:
		}
	}
}

const steerEvery = 200 * time.Millisecond // tandanya diulang: satu paket bisa hilang

// steer: jalur yang dipakai PC ini sekarang, yang terbaik di antara yang terbukti, dan pesan yang menyuruh Chromium memakainya juga. Chromium baru
// mengirim lewat jalur baru sesudah disuruh, dan pion baru menyuruhnya saat memilih: sebelum itu gambarnya sudah jalan, tetapi mouse-nya belum.
// Pilihan pion sendiri tidak berubah; kalau nanti jatuh ke jalur lain, Chromium ikut pindah. Pesannya sama dengan yang dikirim pion saat itu.
func steer(a *ice.Agent) (best *ice.CandidatePair, msg []byte) {
	a.UpdateOptions(func(a *ice.Agent) error {
		pairs, perr := inside[[]*ice.CandidatePair](a, "checklist")
		local, lerr := inside[string](a, "localUfrag")
		remote, rerr := inside[string](a, "remoteUfrag")
		pwd, werr := inside[string](a, "remotePwd")
		tie, terr := inside[uint64](a, "tieBreaker")
		if err := errors.Join(perr, lerr, rerr, werr, terr); err != nil {
			return err
		}
		top := uint64(0)
		for _, p := range *pairs {
			state, err := inside[ice.CandidatePairState](p, "state")
			if err != nil {
				return err
			}
			l, r := uint64(p.Local.Priority()), uint64(p.Remote.Priority())
			if rank := min(l, r)<<32 + max(l, r); *state == ice.CandidatePairStateSucceeded && rank > top {
				best, top = p, rank
			}
		}
		if best == nil {
			return nil
		}
		m, err := stun.Build(stun.BindingRequest, stun.TransactionID, stun.NewUsername(*remote+":"+*local), ice.UseCandidate(), ice.AttrControlling(*tie),
			ice.PriorityAttr(best.Local.Priority()), stun.NewShortTermIntegrity(*pwd), stun.Fingerprint)
		if err != nil {
			best = nil
			return err
		}
		msg = m.Raw
		return nil
	})
	return best, msg
}

// inside = tempat field name di dalam agen ICE, atau isi pion lainnya.
func inside[T, In any](a *In, name string) (*T, error) {
	f := reflect.ValueOf(a).Elem().FieldByName(name)
	if !f.IsValid() || f.Type() != reflect.TypeFor[T]() {
		return nil, noAgent(name)
	}
	return (*T)(unsafe.Pointer(f.UnsafeAddr())), nil
}

// AgainICE = server ICE untuk jalur baru: relay khusus sesinya dari hub, TURN di last (daftar yang biasa), dan hanya sedikit STUN. Pion membuka satu
// soket per server STUN, dan tiap alamat publiknya menambah pasangan yang harus dicoba Chromium satu per satu. Yang dipakai server relay hub itu
// sendiri, menurut alamat IP-nya, dan satu dari daftar yang biasa sebagai cadangan: VPN yang berganti juga mengganti server DNS PC ini, dan
// sesaat sesudahnya nama server STUN sering tidak ditemukan. Tanpa alamat publik tidak ada jalan langsung.
func AgainICE(last, hub []webrtc.ICEServer) (out []webrtc.ICEServer) {
	seen := map[string]bool{}
	stun := func(u string, most int) {
		if !seen[u] && len(seen) < most {
			seen[u] = true
			out = append(out, webrtc.ICEServer{URLs: []string{u}})
		}
	}
	for _, s := range hub {
		for _, u := range s.URLs {
			at, _, _ := strings.Cut(strings.TrimPrefix(u, "turn:"), "?")
			if _, err := netip.ParseAddrPort(at); err == nil && strings.HasPrefix(u, "turn:") {
				stun("stun:"+at, 1)
			}
		}
	}
	for _, s := range last {
		relay := s
		relay.URLs = nil
		for _, u := range s.URLs {
			if strings.HasPrefix(u, "stun") {
				stun(u, 2)
			} else {
				relay.URLs = append(relay.URLs, u)
			}
		}
		if len(relay.URLs) > 0 {
			out = append(out, relay)
		}
	}
	return append(out, hub...)
}

type noAgent string

func (e noAgent) Error() string { return "agen ICE tidak ditemukan: " + string(e) }

func iceAgent(pc *webrtc.PeerConnection) (*ice.Agent, error) {
	if pc == nil || pc.SCTP() == nil || pc.SCTP().Transport() == nil || pc.SCTP().Transport().ICETransport() == nil {
		return nil, noAgent("koneksinya belum jadi")
	}
	v := reflect.ValueOf(pc.SCTP().Transport().ICETransport())
	for _, name := range []string{"gatherer", "agent"} {
		if v.Kind() != reflect.Pointer || v.IsNil() || v.Elem().Kind() != reflect.Struct {
			return nil, noAgent(name)
		}
		if v = v.Elem().FieldByName(name); !v.IsValid() {
			return nil, noAgent(name)
		}
	}
	if v.Type() != reflect.TypeFor[*ice.Agent]() || v.IsNil() {
		return nil, noAgent(v.Type().String())
	}
	return (*ice.Agent)(v.UnsafePointer()), nil
}

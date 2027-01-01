package network

import (
	"io"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"fargrip/internal/relay"
	"fargrip/internal/testkit"

	"github.com/pion/logging"
	"github.com/pion/transport/v5"
	"github.com/pion/transport/v5/vnet"
	"github.com/pion/turn/v5"
	"github.com/pion/webrtc/v4"
)

// vpnWorld = internet buatan, dengan PC yang diremote memakai VPN untuk semua lalu lintasnya. Sesi 27 Desember 2026 persis begini: gambarnya
// lewat server VPN di Jepang (181 ms), padahal jalan langsungnya 45 ms.
//
//	PC yang diremote ── kabel ── router rumah ─────── internet ── router pengontrol ── pengontrol
//	                 └─ VPN ──── server VPN, jauh ──────┘  └─ STUN dan relay
//
// Router dan server VPN hanya meneruskan paket dari alamat yang sudah dihubungi dari dalam.
type vpnWorld struct {
	home, vpn, peer *vnet.Net
	ice             []webrtc.ICEServer
	ifs             []NetIface
	drop            atomic.Pointer[func(from, to netip.AddrPort) bool] // paket di internet yang dibuang, menurut alamat publiknya
}

const (
	worldHub   = "198.51.100.1" // STUN dan relay
	worldHome  = "203.0.113.5"
	worldVPN   = "198.51.100.77"
	worldPeer  = "203.0.113.90"
	worldCable = "192.168.1.2"
	worldTun   = "10.211.1.41"
)

var worldMu sync.Mutex // vnet memberi nomor kartunya dari satu penghitung tanpa kunci

// looseNAT = router pengontrol menerima paket dari mana saja; farDelay = jarak ke server VPN, sekali jalan.
func newVPNWorld(t *testing.T, looseNAT bool, farDelay time.Duration) *vpnWorld {
	t.Helper()
	worldMu.Lock()
	defer worldMu.Unlock()
	quiet := &logging.DefaultLoggerFactory{Writer: io.Discard, DefaultLogLevel: logging.LogLevelDisabled, ScopeLevels: map[string]logging.LogLevel{}}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	router := func(cidr, public string, delay time.Duration, filter vnet.EndpointDependencyType) *vnet.Router {
		c := &vnet.RouterConfig{CIDR: cidr, MinDelay: delay, LoggerFactory: quiet}
		if public != "" {
			c.StaticIPs = []string{public}
			c.NATType = &vnet.NATType{MappingBehavior: vnet.EndpointIndependent, FilteringBehavior: filter}
		}
		r, err := vnet.NewRouter(c)
		must(err)
		return r
	}
	card := func(r *vnet.Router, ip string) *vnet.Net {
		n, err := vnet.NewNet(&vnet.NetConfig{StaticIPs: []string{ip}})
		must(err)
		must(r.AddNet(n))
		return n
	}
	const strict = vnet.EndpointAddrPortDependent
	peerNAT := strict
	if looseNAT {
		peerNAT = vnet.EndpointIndependent
	}
	wan := router("0.0.0.0/0", "", 2*time.Millisecond, 0)
	home, far, peer := router("192.168.1.0/24", worldHome, 8*time.Millisecond, strict), router("10.211.0.0/16", worldVPN, farDelay, strict),
		router("192.168.100.0/24", worldPeer, 8*time.Millisecond, peerNAT)
	w := &vpnWorld{home: card(home, worldCable), vpn: card(far, worldTun), peer: card(peer, "192.168.100.12")}
	hub := card(wan, worldHub)
	for _, r := range []*vnet.Router{home, far, peer} {
		must(wan.AddRouter(r))
	}
	wan.AddChunkFilter(func(c vnet.Chunk) bool { // di sini kedua ujungnya sudah alamat publik
		from, _ := netip.ParseAddrPort(c.SourceAddr().String())
		to, _ := netip.ParseAddrPort(c.DestinationAddr().String())
		f := w.drop.Load()
		return f == nil || !(*f)(from, to)
	})
	must(wan.Start())
	t.Cleanup(func() { wan.Stop() })

	conn, err := hub.ListenPacket("udp4", worldHub+":3478")
	must(err)
	const secret = "uji"
	srv, err := turn.NewServer(turn.ServerConfig{Realm: relay.RelayRealm, LoggerFactory: quiet,
		AuthHandler: turn.LongTermTURNRESTAuthHandler(secret, quiet.NewLogger("turn")),
		PacketConnConfigs: []turn.PacketConnConfig{{PacketConn: conn, RelayAddressGenerator: &turn.RelayAddressGeneratorStatic{
			RelayAddress: net.ParseIP(worldHub), Address: worldHub, Net: hub}}}})
	must(err)
	t.Cleanup(func() { srv.Close() })
	user, pass, err := turn.GenerateLongTermTURNRESTCredentials(secret, "uji", time.Hour)
	must(err)
	w.ice = []webrtc.ICEServer{{URLs: []string{"stun:" + worldHub + ":3478"}},
		{URLs: []string{"turn:" + worldHub + ":3478?transport=udp"}, Username: user, Credential: pass}}
	w.ifs = []NetIface{NewNetIface("Ethernet", "Realtek PCIe GbE Family Controller", 6, testkit.Pfx(worldCable+"/24")),
		NewNetIface("OpenVPN Connect DCO Adapter", "OpenVPN Data Channel Offload", 53, testkit.Pfx(worldTun+"/16"))}
	return w
}

// winNet = jaringan PC yang diremote, dengan aturan Windows: soket yang diikat ke alamat sebuah kartu keluar lewat kartu itu, dan yang tidak
// diikat mengikuti rute bawaan, yang diambil VPN.
type winNet struct {
	*vnet.Net // kartu rute bawaan
	w         *vpnWorld
}

func (n winNet) card(ip net.IP) *vnet.Net {
	if ip.Equal(net.ParseIP(worldCable)) {
		return n.w.home
	}
	return n.Net
}

func (n winNet) Interfaces() (out []*transport.Interface, err error) {
	for i, c := range n.w.ifs { // kartu VPN terdaftar lebih dulu
		it := transport.NewInterface(net.Interface{Index: len(n.w.ifs) - i, MTU: 1500, Name: c.Name, Flags: net.FlagUp | net.FlagMulticast})
		p := c.Prefixes[0]
		it.AddAddress(&net.IPNet{IP: p.Addr().AsSlice(), Mask: net.CIDRMask(p.Bits(), 32)})
		out = append([]*transport.Interface{it}, out...)
	}
	return out, nil
}

func (n winNet) ListenUDP(network string, a *net.UDPAddr) (transport.UDPConn, error) {
	return n.card(a.IP).ListenUDP(network, a)
}

func (n winNet) ListenPacket(network, addr string) (net.PacketConn, error) {
	ip, _, _ := net.SplitHostPort(addr)
	return n.card(net.ParseIP(ip)).ListenPacket(network, addr)
}

type worldPath struct {
	pair *webrtc.ICECandidatePair
	rtt  time.Duration
	took time.Duration // sejak answer
	sent []string      // kandidat yang sampai di pengontrol
}

// connect menyambungkan kedua sisi seperti sesi sungguhan: offer dan kandidat PC yang diremote lewat StartOffer dan penahannya, dan tiap pesan
// lewat hub butuh 30 ms. drop = paket yang dibuang, dengan waktunya sejak answer (0 = belum ada answer).
//
// Pengontrolnya pion juga, tetapi dibatasi seperti Chromium: satu soket untuk alamat lokal dan alamat publiknya. Soket keduanya, yang di pion
// hanya untuk alamat lokal, tidak sampai ke internet.
func (w *vpnWorld) connect(t *testing.T, drop func(from, to string, at time.Duration) bool) (p worldPath) {
	t.Helper()
	const signal = 30 * time.Millisecond
	mk := func(se webrtc.SettingEngine) *webrtc.PeerConnection {
		se.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
		se.SetICEMulticastDNSMode(1) // ice.MulticastDNSModeDisabled
		pc, err := webrtc.NewAPI(webrtc.WithSettingEngine(se)).NewPeerConnection(webrtc.Configuration{ICEServers: w.ice})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { pc.Close() })
		return pc
	}
	var cse webrtc.SettingEngine
	cse.SetNet(w.peer)
	client := mk(cse)

	var host *webrtc.PeerConnection
	var mu sync.Mutex
	var start time.Time
	since := func() time.Duration {
		mu.Lock()
		defer mu.Unlock()
		if start.IsZero() {
			return 0
		}
		return time.Since(start)
	}
	var known sync.Map // port publik pengontrol yang ditawarkannya
	f := func(from, to netip.AddrPort) bool {
		f, d := from.Addr().String(), to.Addr().String()
		if _, ok := known.Load(from.Port()); f == worldPeer && d != worldHub && !ok {
			return true
		}
		return drop != nil && drop(f, d, since())
	}
	w.drop.Store(&f)
	gate := NewVPNGate("uji", w.ifs, true,
		func(c webrtc.ICECandidateInit) {
			time.AfterFunc(signal, func() {
				mu.Lock()
				p.sent = append(p.sent, c.Candidate)
				mu.Unlock()
				client.AddICECandidate(c)
			})
		},
		func(c webrtc.ICECandidateInit) { host.AddICECandidate(c) }, nil)
	gate.base = func() (transport.Net, error) { return winNet{w.vpn, w}, nil }
	gate.Relay = func() time.Duration { return RelayRTT(host) }
	gate.warm = func(string, func() bool) {} // tidak ada yang dikirim ke jaringan mesin ini
	gate.decoy = func(string) int { return 0 }
	gate.defRoute = func() netip.Addr { return netip.MustParseAddr(worldTun) }
	selected := func() *webrtc.ICECandidatePair {
		pair, _ := host.SCTP().Transport().ICETransport().GetSelectedCandidatePair()
		return pair
	}
	gate.Done = func() bool { // seperti bindGate: pasangannya baru ditanyakan sesudah tersambung, kapan pun dipanggil
		if st := host.ICEConnectionState(); st != webrtc.ICEConnectionStateConnected && st != webrtc.ICEConnectionStateCompleted {
			return false
		}
		pair := selected()
		return pair != nil && LocalVPN(CardAddr(pair.Local), w.ifs) == ""
	}
	se, custom := gate.Settings()
	if !custom {
		t.Fatal("sesi ini harus memakai setelan ICE sendiri")
	}
	host = mk(se)
	up := make(chan struct{}, 4)
	host.OnICEConnectionStateChange(func(s webrtc.ICEConnectionState) {
		if s == webrtc.ICEConnectionStateConnected {
			up <- struct{}{}
		}
	})
	if _, err := host.CreateDataChannel("ctrl", nil); err != nil {
		t.Fatal(err)
	}

	answered, queue := false, []webrtc.ICECandidateInit(nil) // kandidat pengontrol menunggu answer-nya, seperti Session.queued
	client.OnICECandidate(func(c *webrtc.ICECandidate) {
		if c == nil {
			return
		}
		if c.Typ == webrtc.ICECandidateTypeSrflx {
			known.Store(c.Port, true)
		}
		time.AfterFunc(signal, func() {
			mu.Lock()
			if !answered {
				queue = append(queue, c.ToJSON())
				mu.Unlock()
				return
			}
			mu.Unlock()
			gate.RemoteCand(c.ToJSON())
		})
	})
	fail := make(chan error, 4)
	err := StartOffer(host, gate, func(sdp string) {
		time.Sleep(signal)
		if err := client.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: sdp}); err != nil {
			fail <- err
			return
		}
		a, err := client.CreateAnswer(nil)
		if err == nil {
			err = client.SetLocalDescription(a)
		}
		if err != nil {
			fail <- err
			return
		}
		time.AfterFunc(signal, func() {
			if err := host.SetRemoteDescription(a); err != nil {
				fail <- err
				return
			}
			mu.Lock()
			start, answered = time.Now(), true
			q := queue
			mu.Unlock()
			gate.Answered()
			for _, c := range q {
				gate.RemoteCand(c)
			}
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-up:
	case err := <-fail:
		t.Fatal(err)
	case <-time.After(15 * time.Second):
		t.Fatal("tidak tersambung")
	}
	took := since()
	time.Sleep(300 * time.Millisecond)
	st, _ := host.SCTP().Transport().ICETransport().GetSelectedCandidatePairStats()
	mu.Lock()
	defer mu.Unlock()
	return worldPath{pair: selected(), rtt: PairRTT(st), took: took, sent: slices.Clone(p.sent)}
}

// Semua lalu lintas PC yang diremote lewat VPN, atau PC itu memakai Tailscale dan ZeroTier: sesinya tetap lewat jalan langsung. Bila jalan
// langsungnya tertutup, yang dipakai adalah yang cepat di antara kartu VPN itu dan relay hub.
func TestFullTunnelVPNKeepsDirectPath(t *testing.T) {
	const direct = 110 * time.Millisecond // jalan langsungnya 36 ms dan lewat VPN 170 ms, ditambah mesin uji yang sedang sibuk
	at := func(ip string) func(from, to string, at time.Duration) bool {
		return func(f, to string, _ time.Duration) bool { return f == ip || to == ip }
	}
	noDirect := func(f, to string, _ time.Duration) bool {
		return f == worldHome && to == worldPeer || f == worldPeer && to == worldHome
	}
	zerotier := NewNetIface("ZeroTier One [8056c2e21c000001]", "ZeroTier Virtual Port", 6, testkit.Pfx(worldTun+"/16"))
	for name, c := range map[string]struct {
		looseNAT bool
		far      time.Duration // jarak ke server VPN, sekali jalan; 0 = 75 ms
		vpn      *NetIface     // nil = OpenVPN
		drop     func(from, to string, at time.Duration) bool
		card     string
		path     string // nama jalurnya di log
		early    time.Duration
		late     time.Duration
	}{
		"kabel dan VPN": {card: worldCable, path: "P2P", late: VpnHoldFor},
		// jaringan pribadi yang tidak membawa internet, seperti Tailscale dan ZeroTier biasa
		"jaringan pribadi tanpa internet": {vpn: &zerotier, drop: at(worldVPN), card: worldCable, path: "P2P", late: VpnHoldFor},
		// Router pengontrol menerima paket dari mana saja, dan paket pertama lewat kabel hilang: soket VPN yang belum ditawarkan pun akan menang
		"paket pertama hilang": {looseNAT: true, card: worldCable, path: "P2P", late: VpnHoldFor,
			drop: func(f, to string, at time.Duration) bool {
				return f == worldHome && to == worldPeer && at < 900*time.Millisecond
			}},
		// VPN yang menutup jalan lain (kill switch): relay hub pun hanya terjangkau lewat VPN. Itu ketahuan sesudah ShutWait, jadi tidak ditunggu
		// sampai VpnHoldFor, dan relay pun boleh dipakai lebih awal bila hanya itu yang ada
		"kabel ditutup VPN": {drop: at(worldHome), card: worldTun, path: "VPN (OpenVPN)", early: ShutWait, late: VpnHoldFor},
		"kabel ditutup VPN yang ketat": {drop: func(f, to string, d time.Duration) bool {
			return at(worldHome)(f, to, d) || f != worldHub && to != worldHub
		},
			card: worldTun, path: "Relay", early: ShutWait + vpnRelayWait - VpnHoldFor, late: vpnRelayWait},
		// jalan langsung tertutup, dan jaringan pribadinya hampir secepat relay: tidak perlu membebani hub
		"jaringan pribadi yang dekat": {vpn: &zerotier, far: 20 * time.Millisecond, drop: noDirect, card: worldTun, path: "ZeroTier",
			early: VpnHoldFor, late: vpnRelayWait},
		// begitu juga, tetapi jaringan pribadinya memutar lewat server yang jauh: 170 ms, padahal relay hub 43 ms
		"jaringan pribadi yang memutar": {vpn: &zerotier, drop: noDirect, card: worldCable, path: "Relay", early: vpnRelayWait, late: vpnRelayWait + time.Second},
		"hanya lewat relay": {drop: func(f, to string, _ time.Duration) bool { return f != worldHub && to != worldHub },
			card: worldCable, path: "Relay", early: vpnRelayWait, late: vpnRelayWait + time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if c.far == 0 {
				c.far = 75 * time.Millisecond
			}
			w := newVPNWorld(t, c.looseNAT, c.far)
			if c.vpn != nil {
				w.ifs[1] = *c.vpn
			}
			p := w.connect(t, c.drop)
			t.Logf("%s, rtt %v, tersambung %v sesudah answer", p.pair, p.rtt.Round(time.Millisecond), p.took.Round(time.Millisecond))
			if got := CardAddr(p.pair.Local); got != c.card {
				t.Errorf("sesi lewat kartu %s, harusnya %s", got, c.card)
			}
			if p.took < c.early || p.took > c.late {
				t.Errorf("tersambung %v sesudah answer, harusnya antara %v dan %v", p.took, c.early, c.late)
			}
			r := p.pair.Remote
			cls, via, _ := classifyPair(LocalEnd(p.pair.Local, w.ifs), CandInfo{r.Typ.String(), r.Address}, w.ifs)
			if cls != pathVPN {
				via = "" // nama kartu fisiknya hanya ada bila soket host yang menang
			}
			if got := pathName(cls, via); got != c.path {
				t.Errorf("jalurnya disebut %s, harusnya %s", got, c.path)
			}
			if c.path != "P2P" {
				return
			}
			if p.rtt > direct {
				t.Errorf("RTT %v, padahal jalan langsungnya 36 ms", p.rtt)
			}
			for _, s := range p.sent {
				if strings.Contains(s, worldVPN) || strings.Contains(s, worldTun) {
					t.Errorf("kandidat VPN ikut ditawarkan: %s", s)
				}
			}
		})
	}
}

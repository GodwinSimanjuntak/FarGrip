package network

import (
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"fargrip/internal/testkit"

	"github.com/pion/ice/v4"
	"github.com/pion/transport/v5"
	"github.com/pion/webrtc/v4"
)

// netNow = keadaan jaringan PC yang diremote.
type netNow struct {
	vpn  bool       // rute bawaannya lewat kartu VPN
	ifs  []NetIface // kartu yang menyala
	shut string     // alamat publik yang ditutup
}

// moveNet = jaringan PC itu, yang keadaannya bisa berganti di tengah sesi.
type moveNet struct {
	transport.Net
	w   *vpnWorld
	now *atomic.Pointer[netNow]
}

func (n moveNet) at() winNet {
	s, def := n.now.Load(), n.w.home
	if s.vpn {
		def = n.w.vpn
	}
	return winNet{def, &vpnWorld{home: n.w.home, vpn: n.w.vpn, ifs: s.ifs}}
}
func (n moveNet) Interfaces() ([]*transport.Interface, error) { return n.at().Interfaces() }
func (n moveNet) ListenUDP(network string, a *net.UDPAddr) (transport.UDPConn, error) {
	if a.IP.String() == worldTun {
		return n.w.vpn.ListenUDP(network, a)
	}
	return n.at().ListenUDP(network, a)
}
func (n moveNet) ListenPacket(network, addr string) (net.PacketConn, error) {
	if strings.HasPrefix(addr, worldTun+":") {
		return n.w.vpn.ListenPacket(network, addr)
	}
	return n.at().ListenPacket(network, addr)
}

// againRig = satu sesi yang jaringannya bisa berganti. Tiap pesan lewat hub butuh 30 ms.
type againRig struct {
	w            *vpnWorld
	now          atomic.Pointer[netNow]
	host, client *webrtc.PeerConnection
	gate         *VpnGate
	up           chan string // kartu PC itu, tiap kali tersambung
	state        atomic.Value
	mute         atomic.Bool // jawaban pengontrolnya tidak sampai
	gone         atomic.Bool // sesinya ditutup
	cable        bool        // jalur yang terakhir lewat kartu fisik, seperti Session.cable
	proven       atomic.Int32
	mu           sync.Mutex
	round        int
	wait         []webrtc.ICECandidateInit
	got          map[string][]string // yang sampai: "pc" di PC itu, "sana" di pengontrol
	here, there  *webrtc.DataChannel
}

func newAgainRig(t *testing.T, first netNow, gateIfs []NetIface, tune func(*webrtc.SettingEngine)) *againRig {
	t.Helper()
	r := &againRig{w: newVPNWorld(t, false, 40*time.Millisecond), up: make(chan string, 8), got: map[string][]string{}}
	r.move(first)
	drop := func(from, to netip.AddrPort) bool {
		s := r.now.Load().shut
		return s != "" && (from.Addr().String() == s || to.Addr().String() == s)
	}
	r.w.drop.Store(&drop)
	mk := func(se webrtc.SettingEngine) *webrtc.PeerConnection {
		se.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
		se.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
		pc, err := webrtc.NewAPI(webrtc.WithSettingEngine(se)).NewPeerConnection(webrtc.Configuration{ICEServers: r.w.ice})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { pc.Close() })
		return pc
	}
	var cse webrtc.SettingEngine
	cse.SetNet(r.w.peer)
	r.client = mk(cse)
	base := moveNet{r.w.home, r.w, &r.now}
	r.gate = NewVPNGate("uji", gateIfs, true, nil, nil, nil)
	r.gate.base = func() (transport.Net, error) { return base, nil }
	r.gate.warm, r.gate.decoy = func(string, func() bool) {}, func(string) int { return 0 }
	r.gate.defRoute = func() netip.Addr {
		if r.now.Load().vpn {
			return netip.MustParseAddr(worldTun)
		}
		return netip.MustParseAddr(worldCable)
	}
	se, custom := r.gate.Settings()
	if !custom {
		se.SetNet(base)
	}
	if tune != nil {
		tune(&se)
	}
	r.host = mk(se)
	t.Cleanup(func() { r.gone.Store(true) }) // sebelum koneksinya ditutup, seperti Session.gone
	r.host.OnConnectionStateChange(func(s webrtc.PeerConnectionState) {
		r.state.Store(s)
		if s == webrtc.PeerConnectionStateConnected {
			pair, _ := r.host.SCTP().Transport().ICETransport().GetSelectedCandidatePair()
			r.up <- CardAddr(pair.Local)
		}
	})
	r.client.OnICECandidate(func(c *webrtc.ICECandidate) {
		if c == nil {
			return
		}
		time.AfterFunc(30*time.Millisecond, func() {
			r.mu.Lock()
			if r.wait != nil {
				r.wait = append(r.wait, c.ToJSON())
				r.mu.Unlock()
				return
			}
			g := r.gate
			r.mu.Unlock()
			if !r.mute.Load() {
				g.RemoteCand(c.ToJSON())
			}
		})
	})
	keep := func(at string) func(webrtc.DataChannelMessage) {
		return func(m webrtc.DataChannelMessage) {
			r.mu.Lock()
			r.got[at] = append(r.got[at], string(m.Data))
			r.mu.Unlock()
		}
	}
	var err error
	if r.here, err = r.host.CreateDataChannel("ctrl", nil); err != nil {
		t.Fatal(err)
	}
	r.here.OnMessage(keep("pc"))
	r.client.OnDataChannel(func(d *webrtc.DataChannel) {
		r.mu.Lock()
		r.there = d
		r.mu.Unlock()
		d.OnMessage(keep("sana"))
	})
	return r
}

func (r *againRig) move(n netNow) { r.now.Store(&n) }

// dial mengirim offer g lewat start, dan menjawabnya dari pengontrol.
func (r *againRig) dial(t *testing.T, g *VpnGate, start func(*webrtc.PeerConnection, *VpnGate, func(string)) error) {
	t.Helper()
	r.mu.Lock()
	r.round++
	round := r.round
	r.gate, r.wait = g, []webrtc.ICECandidateInit{}
	r.mu.Unlock()
	g.Send = func(c webrtc.ICECandidateInit) {
		time.AfterFunc(30*time.Millisecond, func() { r.client.AddICECandidate(c) })
	}
	g.Add = func(c webrtc.ICECandidateInit) { r.host.AddICECandidate(c) }
	g.Done = func() bool {
		if r.gone.Load() {
			return true
		}
		if r.host.ICEConnectionState() != webrtc.ICEConnectionStateConnected {
			return false
		}
		pair, _ := r.host.SCTP().Transport().ICETransport().GetSelectedCandidatePair()
		return pair != nil && LocalVPN(CardAddr(pair.Local), g.Ifs) == ""
	}
	err := start(r.host, g, func(sdp string) {
		if r.mute.Load() {
			return
		}
		time.Sleep(30 * time.Millisecond)
		err := r.client.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: sdp})
		var a webrtc.SessionDescription
		if err == nil {
			a, err = r.client.CreateAnswer(nil)
		}
		if err == nil {
			err = r.client.SetLocalDescription(a)
		}
		if err != nil {
			t.Errorf("jawaban pengontrol: %v", err)
			return
		}
		time.AfterFunc(30*time.Millisecond, func() {
			r.mu.Lock()
			late := round != r.round
			r.mu.Unlock()
			if late {
				return
			}
			g.Answering("")
			if err := r.host.SetRemoteDescription(a); err != nil {
				t.Errorf("jawabannya ditolak: %v", err)
				return
			}
			g.Answered()
			r.mu.Lock()
			q := r.wait
			r.wait = nil
			r.mu.Unlock()
			for _, c := range q {
				g.RemoteCand(c)
			}
		})
	})
	if err != nil {
		t.Fatal(err)
	}
}

// want menunggu sesinya tersambung lewat kartu itu. Tanpa setelan ICE sendiri soketnya tidak terikat ke kartu, dan yang terlihat hanya alamat
// publiknya.
func (r *againRig) want(t *testing.T, what, card string, within time.Duration) {
	t.Helper()
	start := time.Now()
	select {
	case got := <-r.up:
		t.Logf("%s: tersambung %v lewat kartu %s", what, time.Since(start).Round(time.Millisecond), got)
		if got != card && got != map[string]string{worldCable: worldHome, worldTun: worldVPN}[card] {
			t.Errorf("%s: lewat kartu %s, harusnya %s", what, got, card)
		}
		r.cable = card == worldCable
	case <-time.After(within):
		t.Fatalf("%s: belum tersambung sesudah %v", what, within)
	}
}

// again mengganti jaringannya, lalu meneruskan sesinya di jalur yang baru.
func (r *againRig) again(t *testing.T, to netNow) {
	t.Helper()
	r.move(to)
	r.mu.Lock()
	g := r.gate.Again(to.ifs, r.cable)
	r.mu.Unlock()
	r.cable = false
	g.Through = func() { r.proven.Add(1) }
	r.dial(t, g, func(pc *webrtc.PeerConnection, g *VpnGate, send func(string)) error {
		return RestartOffer(pc, g, false, send)
	})
}

// VPN di PC yang diremote menyala, mati, atau berganti lagi sebelum jalur barunya jadi: sesinya diteruskan dengan enkripsi dan kanal yang sama,
// dan yang dikirim selama jalurnya mati sampai semuanya, sekali, berurutan.
func TestRestartOffer(t *testing.T) {
	cable := NewNetIface("Ethernet", "Realtek PCIe GbE Family Controller", 6, testkit.Pfx(worldCable+"/24"))
	vpn := NewNetIface("ProtonVPN", "WireGuard Tunnel", 53, testkit.Pfx(worldTun+"/16"))
	other := NewNetIface("Tailscale", "Tailscale Tunnel", 53, testkit.Pfx("100.100.1.2/32"))
	home, both := netNow{ifs: []NetIface{cable}}, []NetIface{cable, vpn}
	tunnel, loose := netNow{vpn: true, ifs: both, shut: worldHome}, netNow{vpn: true, ifs: both}
	side, sideOnly := netNow{ifs: both}, netNow{ifs: both, shut: worldHome} // VPN yang tidak membawa internet, seperti Tailscale
	type step struct {
		to    netNow
		card  string
		quick bool // jaringannya berganti lagi sebelum yang ini dijawab
	}
	for name, c := range map[string]struct {
		first netNow
		card  string
		ifs   []NetIface // kartu yang dikenal penahannya saat sesinya dibuka
		steps []step
	}{
		"VPN menyala lalu mati": {home, worldCable, home.ifs, []step{{tunnel, worldTun, false}, {home, worldCable, false}}},
		"VPN mati":              {tunnel, worldTun, both, []step{{home, worldCable, false}}},
		// sesinya sudah memakai setelan ICE sendiri karena kartu lain, dan kartu VPN yang ini baru muncul sesudahnya
		"kartu baru di tengah sesi": {home, worldCable, []NetIface{cable, other}, []step{{tunnel, worldTun, false}}},
		"berganti dua kali":         {home, worldCable, home.ifs, []step{{tunnel, worldTun, true}, {home, worldCable, false}}},
		"VPN menyala dua kali":      {home, worldCable, home.ifs, []step{{tunnel, worldTun, true}, {tunnel, worldTun, false}}},
		// VPN yang tidak menutup kabelnya: jalan langsungnya tetap yang dipilih, juga bila sesinya dibuka sebelum ada VPN
		"VPN menyala, kabelnya terbuka": {home, worldCable, home.ifs, []step{{loose, worldCable, false}, {loose, worldCable, false}}},
		// sesinya terpaksa lewat Tailscale yang memutar; begitu kabelnya terbuka, Tailscale tidak boleh menang hanya karena lebih dulu dicoba
		"Tailscale lalu kabel": {sideOnly, worldTun, both, []step{{side, worldCable, false}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newAgainRig(t, c.first, c.ifs, nil)
			r.dial(t, r.gate, StartOffer)
			r.want(t, "dibuka", c.card, 15*time.Second)
			testkit.WaitFor(t, "kanalnya terbuka", func() bool {
				r.mu.Lock()
				defer r.mu.Unlock()
				return r.there != nil && r.there.ReadyState() == webrtc.DataChannelStateOpen && r.here.ReadyState() == webrtc.DataChannelStateOpen
			})
			print := fingerprints(r.host.CurrentLocalDescription().SDP)
			sent, n := []string(nil), 0
			send := func(k int) {
				for range k {
					n++
					m := fmt.Sprint(n)
					sent = append(sent, m)
					if err := r.here.SendText(m); err != nil {
						t.Fatal(err)
					}
					if err := r.there.SendText(m); err != nil {
						t.Fatal(err)
					}
				}
			}
			send(3)
			for i, s := range c.steps {
				if s.quick {
					r.mute.Store(true)
				}
				r.again(t, s.to)
				send(3) // jalurnya sedang mati
				if s.quick {
					r.mute.Store(false)
					continue
				}
				r.want(t, fmt.Sprintf("pergantian %d", i+1), s.card, 8*time.Second)
				send(3)
			}
			done := len(slices.DeleteFunc(slices.Clone(c.steps), func(s step) bool { return s.quick }))
			testkit.WaitFor(t, "kabar bahwa ada jalur yang terbukti", func() bool { return int(r.proven.Load()) == done })
			arrived := func(at string) []string {
				r.mu.Lock()
				defer r.mu.Unlock()
				return slices.Clone(r.got[at])
			}
			for _, at := range []string{"pc", "sana"} {
				testkit.WaitFor(t, "semuanya sampai di "+at, func() bool { return len(arrived(at)) >= len(sent) })
				if got := arrived(at); !slices.Equal(got, sent) {
					t.Errorf("sampai di %s: %v, dikirim %v", at, got, sent)
				}
			}
			if now := fingerprints(r.host.CurrentLocalDescription().SDP); print == "" || now != print {
				t.Errorf("kunci enkripsinya berganti: %q menjadi %q", print, now)
			}
		})
	}
}

func fingerprints(sdp string) string {
	var out []string
	for _, l := range strings.Split(sdp, "\n") {
		if strings.HasPrefix(l, "a=fingerprint:") {
			out = append(out, strings.TrimSpace(l))
		}
	}
	return strings.Join(slices.Compact(out), " ")
}

// Pengontrol yang minta diteruskan lalu hilang: sesinya tidak tertinggal menunggu selamanya.
func TestRestartUnanswered(t *testing.T) {
	cable := NewNetIface("Ethernet", "Realtek PCIe GbE Family Controller", 6, testkit.Pfx(worldCable+"/24"))
	home := netNow{ifs: []NetIface{cable}}
	r := newAgainRig(t, home, home.ifs, func(se *webrtc.SettingEngine) {
		se.SetICETimeouts(700*time.Millisecond, 700*time.Millisecond, 200*time.Millisecond)
	})
	r.dial(t, r.gate, StartOffer)
	r.want(t, "dibuka", worldCable, 15*time.Second)
	time.Sleep(500 * time.Millisecond) // pion menghitung waktunya dari keadaan yang terakhir dilihatnya
	r.mute.Store(true)
	r.again(t, home)
	start := time.Now()
	for r.state.Load() != webrtc.PeerConnectionStateFailed {
		if time.Since(start) > 10*time.Second {
			t.Fatalf("keadaannya masih %v", r.state.Load())
		}
		time.Sleep(20 * time.Millisecond)
	}
	if took := time.Since(start); took < 1200*time.Millisecond {
		t.Errorf("sudah menyerah sesudah %v, padahal jawabannya masih boleh datang", took)
	}
}

// Jeda pion diganti langsung di agen ICE-nya: versi pion yang menyimpannya di tempat lain ketahuan di sini, bukan dari sesi yang lambat pulih.
func TestQuicken(t *testing.T) {
	pc, err := webrtc.NewAPI(webrtc.WithSettingEngine(testkit.NoNet())).NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	if _, err := iceAgent(nil); err == nil {
		t.Error("tanpa koneksi: harusnya galat")
	}
	if _, err := pc.CreateDataChannel("ctrl", nil); err != nil {
		t.Fatal(err)
	}
	o, err := pc.CreateOffer(nil)
	if err == nil {
		err = pc.SetLocalDescription(o)
	}
	if err != nil {
		t.Fatal(err)
	}
	a, err := iceAgent(pc)
	if err != nil {
		t.Fatal(err)
	}
	cable := NewNetIface("Ethernet", "Realtek PCIe GbE Family Controller", 6, testkit.Pfx(worldCable+"/24"))
	vpn := NewNetIface("ProtonVPN", "WireGuard Tunnel", 53, testkit.Pfx(worldTun+"/16"))
	gate := func(ifs []NetIface, route string) *VpnGate {
		g := newGateRig([]NetIface{cable}, true).VpnGate
		g.defRoute = func() netip.Addr { return netip.MustParseAddr(route) }
		return g.Again(ifs, true)
	}
	plain, side, took := gate([]NetIface{cable}, worldCable), gate([]NetIface{cable, vpn}, worldCable), gate([]NetIface{cable, vpn}, worldTun)
	for what, g := range map[string]*VpnGate{"tanpa VPN": plain, "VPN ditahan": side} {
		if s, _, r := g.quickWaits(false); s > 100*time.Millisecond || r <= againHold || r >= pushFor {
			t.Errorf("%s: jalan langsung sesudah %v, relay sesudah %v", what, s, r)
		}
	}
	if s, _, _ := took.quickWaits(false); s > 100*time.Millisecond {
		t.Errorf("VPN yang baru menyala dan menutup kabelnya baru dipilih sesudah %v", s)
	}
	took.Send = func(webrtc.ICECandidateInit) {}
	took.LocalCand("srflx", worldCable, candOf("srflx", worldHome)) // server STUN menjawab lewat kabelnya
	if s, _, _ := took.quickWaits(false); s < 500*time.Millisecond {
		t.Errorf("kabelnya terbuka, tetapi VPN-nya sudah dipilih sesudah %v", s)
	}
	for _, near := range []bool{false, true} {
		const passed = 3 * time.Second
		if err := plain.quicken(a, near, passed); err != nil {
			t.Fatal(err)
		}
		srflx, prflx, relay := plain.quickWaits(near)
		for name, want := range map[string]time.Duration{"srflxAcceptanceMinWait": srflx, "prflxAcceptanceMinWait": prflx, "relayAcceptanceMinWait": relay} {
			if got, err := inside[time.Duration](a, name); err != nil || *got != passed+want {
				t.Errorf("near %v: %s = %v, harusnya %v (%v)", near, name, *got, passed+want, err)
			}
		}
		if srflx >= relay {
			t.Errorf("near %v: jalan langsung tidak didahulukan", near)
		}
	}
	if n, err := inside[uint16](a, "maxBindingRequests"); err != nil || *n != pairTries {
		t.Errorf("percobaan per pasangan: %v %v", *n, err)
	}
	if c, err := inside[chan bool](a, "forceCandidateContact"); err != nil || *c == nil {
		t.Errorf("ketukan pemeriksaan: %v", err)
	}
	pairs, err := inside[[]*ice.CandidatePair](a, "checklist")
	if err != nil {
		t.Fatal(err)
	}
	if p, _ := steer(a); p != nil || len(*pairs) != 0 {
		t.Errorf("belum ada pasangan, tetapi pengontrolnya disuruh memakai %v", p)
	}
	if _, err := inside[ice.CandidatePairState](&ice.CandidatePair{}, "state"); err != nil {
		t.Error(err)
	}
	if _, err := inside[int](a, "maxBindingRequests"); err == nil {
		t.Error("jenis yang lain harusnya ditolak")
	}
	if _, err := inside[uint16](a, "tidakAda"); err == nil {
		t.Error("yang tidak ada harusnya ditolak")
	}
}

func TestAgainICE(t *testing.T) {
	list := func(in []webrtc.ICEServer) string {
		var out []string
		for _, s := range in {
			out = append(out, strings.Join(s.URLs, ",")+" "+s.Username)
		}
		return strings.Join(out, "; ")
	}
	hub := []webrtc.ICEServer{{URLs: []string{"turn:203.0.113.9:3478?transport=udp", "turn:203.0.113.9:3478?transport=tcp"}, Username: "u", Credential: "p"}}
	relay := "turn:203.0.113.9:3478?transport=udp,turn:203.0.113.9:3478?transport=tcp u"
	usual := []webrtc.ICEServer{{URLs: []string{"stun:stun.a:19302"}}, {URLs: []string{"stun:stun.b:3478"}}}
	for name, c := range map[string]struct {
		last, hub []webrtc.ICEServer
		want      string
	}{
		"relay hub dan daftar biasa": {usual, hub, "stun:203.0.113.9:3478 ; stun:stun.a:19302 ; " + relay},
		"server yang sama":           {append([]webrtc.ICEServer{{URLs: []string{"stun:203.0.113.9:3478"}}}, usual...), hub, "stun:203.0.113.9:3478 ; stun:stun.a:19302 ; " + relay},
		"tanpa relay hub":            {usual, nil, "stun:stun.a:19302 ; stun:stun.b:3478 "},
		"relay hub menurut nama":     {usual[:1], []webrtc.ICEServer{{URLs: []string{"turn:relay.contoh:3478"}, Username: "u"}}, "stun:stun.a:19302 ; turn:relay.contoh:3478 u"},
		"TURN sendiri dari Pengaturan": {[]webrtc.ICEServer{{URLs: []string{"stun:stun.a:19302", "turn:milik.sendiri:3478"}, Username: "saya"}}, hub,
			"stun:203.0.113.9:3478 ; stun:stun.a:19302 ; turn:milik.sendiri:3478 saya; " + relay},
	} {
		if got := list(AgainICE(c.last, c.hub)); got != c.want {
			t.Errorf("%s:\n  %s\nharusnya\n  %s", name, got, c.want)
		}
	}
	if got := list(usual); got != "stun:stun.a:19302 ; stun:stun.b:3478 " {
		t.Errorf("daftar yang biasa ikut berubah: %s", got)
	}
}

// Penahan untuk jalur baru: VPN ditahan seperti saat sesinya dibuka, kecuali yang baru saja mengambil alih semua lalu lintas PC ini, atau yang
// memang sudah dipakai jalur yang mati itu.
func TestGateAgain(t *testing.T) {
	cable := NewNetIface("Ethernet", "Realtek PCIe GbE Family Controller", 6, testkit.Pfx(worldCable+"/24"))
	vpn := NewNetIface("ProtonVPN", "WireGuard Tunnel", 53, testkit.Pfx(worldTun+"/16"))
	route := func(ip string) func() netip.Addr { return func() netip.Addr { return netip.MustParseAddr(ip) } }
	for name, c := range map[string]struct {
		was   string // rute bawaannya saat sesinya dibuka
		cable bool
		ifs   []NetIface
		route string
		state holdState
		free  bool // VPN-nya tidak ditahan
	}{
		"VPN baru mengambil alih":             {worldCable, true, []NetIface{cable, vpn}, worldTun, holdOn, true},
		"VPN yang sama, jalurnya lewat sana":  {worldTun, false, []NetIface{cable, vpn}, worldTun, holdOn, true},
		"VPN yang sama, jalurnya lewat kabel": {worldTun, true, []NetIface{cable, vpn}, worldTun, holdOn, false},
		"VPN hanya jaringan kantor":           {worldCable, false, []NetIface{cable, vpn}, worldCable, holdOn, false},
		"tidak ada kartu fisik lagi":          {worldCable, true, []NetIface{vpn}, worldTun, holdReleased, true},
	} {
		old := newGateRig([]NetIface{cable, vpn}, true).VpnGate
		old.defRoute = route(c.was)
		if _, custom := old.Settings(); !custom {
			t.Fatal("sesi ini harus memakai setelan sendiri")
		}
		waiting := make(chan bool, 1)
		go func() { waiting <- old.waitFree("VPN") }()
		old.defRoute = route(c.route)
		now := old.Again(c.ifs, c.cable)
		if now.state != c.state || now.Direct(worldTun) != c.free || !now.Direct(worldCable) {
			t.Errorf("%s: keadaan %v, VPN-nya bebas %v, kabelnya bebas %v", name, now.state, now.Direct(worldTun), now.Direct(worldCable))
		}
		if LocalVPN(worldTun, now.Ifs) == "" {
			t.Errorf("%s: kartu VPN-nya tidak disebut VPN lagi", name) // label jalur dan peringatannya memakai daftar ini
		}
		if old.now.Load() != now {
			t.Errorf("%s: agen ICE-nya masih memakai penahan yang lama", name)
		}
		select {
		case free := <-waiting:
			if free {
				t.Errorf("%s: soket untuk jalur yang lama tetap dibuka", name)
			}
		case <-time.After(2 * time.Second):
			t.Errorf("%s: yang menunggu di penahan lama tidak berhenti", name)
		}
	}
}

// Daftar kartunya dibaca saat ditanyakan, bukan disimpan sejak sesinya dibuka.
func TestFreshNet(t *testing.T) {
	old, err := (&freshNet{Net: testkit.NoNICs{}}).Interfaces()
	if err != nil || len(old) == 0 {
		t.Errorf("kartu mesin ini: %v %v", old, err)
	}
	se, custom := newGateRig(testIfaces()[:1], true).SessionSettings()
	if custom {
		t.Error("PC tanpa kartu VPN memakai saringan kartu")
	}
	pc, err := webrtc.NewAPI(webrtc.WithSettingEngine(se)).NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	if _, err := pc.CreateDataChannel("ctrl", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := pc.CreateOffer(nil); err != nil {
		t.Fatal(err)
	}
	a, err := iceAgent(pc)
	if err != nil {
		t.Fatal(err)
	}
	n, err := inside[transport.Net](a, "net")
	if err != nil {
		t.Fatal(err)
	}
	if m, ok := (*n).(markNet); !ok || m.m == nil {
		t.Errorf("soket sesi biasa tidak bertanda: %T", *n)
	} else if _, ok := m.Net.(*freshNet); !ok {
		t.Errorf("sesi biasa memakai daftar kartu yang disimpan: %T", m.Net)
	}
}

// Di jalur baru Chromium mencoba alamat PC ini satu per satu, jadi yang penting dikirim dulu: alamat di kabelnya, dan satu alamat publik dan satu
// relay per kartu. Sisanya menyusul, kecuali sudah ada jalur yang dipilih.
func TestSpareCands(t *testing.T) {
	cable := NewNetIface("Ethernet", "Realtek PCIe GbE Family Controller", 6, testkit.Pfx(worldCable+"/24"))
	vpn := NewNetIface("ProtonVPN", "WireGuard Tunnel", 53, testkit.Pfx(worldTun+"/16"))
	side := NewNetIface("Tailscale", "Tailscale Tunnel", 53, testkit.Pfx("100.100.1.2/32"))
	for _, done := range []bool{false, true} {
		old := newGateRig([]NetIface{cable, side}, true).VpnGate
		old.defRoute = func() netip.Addr { return netip.MustParseAddr(worldTun) }
		old.decoy = func(string) int { return 7 }
		old.Settings()
		var later []func()
		old.wait = func(d time.Duration, f func()) {
			if d != spareAfter {
				t.Errorf("ditunda %v", d)
			}
			later = append(later, f)
		}
		g := old.Again([]NetIface{cable, vpn, side}, true)
		var sent []string
		g.Send = func(c webrtc.ICECandidateInit) {
			sent = append(sent, ParseCand(c.Candidate).Addr)
			if low := strings.Fields(c.Candidate)[3] == "100"; low { // VPN yang tidak ditahan dan pancingan bukan yang rendah
				t.Errorf("prioritas terendah untuk %s", c.Candidate)
			}
		}
		g.Done = func() bool { return done }
		for _, c := range [][3]string{{"host", worldCable, worldCable}, {"host", worldTun, worldTun}, {"host", "100.100.1.2", "100.100.1.2"},
			{"srflx", "198.51.100.77", worldTun}, {"srflx", "198.51.100.78", worldTun}, {"relay", "198.51.100.1", worldTun}, {"relay", "198.51.100.2", worldTun}} {
			g.LocalCand(c[0], c[2], candOf(c[0], c[1]))
		}
		if got, want := strings.Join(sent, " "), worldCable+" 198.51.100.77 198.51.100.1"; got != want {
			t.Errorf("langsung dikirim: %s, harusnya %s", got, want)
		}
		sent = nil
		for _, f := range later {
			f()
		}
		want := "100.100.1.2 " + worldTun + " 198.51.100.78 198.51.100.2" // yang pertama pancingan untuk Tailscale
		if done {
			want = ""
		}
		slices.Sort(sent[:min(len(sent), 2)])
		wanted := strings.Fields(want)
		slices.Sort(wanted[:min(len(wanted), 2)])
		if !slices.Equal(sent, wanted) {
			t.Errorf("sudah ada jalur %v: menyusul %v, harusnya %v", done, sent, wanted)
		}
		// yang ditahan baru keluar sesudah dilepas, dengan prioritas terendah: Chromium tidak berhenti mencoba jalan langsung karenanya
		var freed []string
		g.Send = func(c webrtc.ICECandidateInit) {
			freed = append(freed, strings.Fields(c.Candidate)[3]+" "+ParseCand(c.Candidate).Addr)
		}
		g.release("tes")
		if !slices.Equal(freed, []string{"100 100.100.1.2"}) {
			t.Errorf("yang dilepas: %v", freed)
		}
	}
}

// Relay PC ini sendiri baru dibuka bila tanpa itu belum ada jalur yang terbukti.
func TestRelaySpare(t *testing.T) {
	ifs := []NetIface{NewNetIface("Ethernet", "Realtek PCIe GbE Family Controller", 6, testkit.Pfx(worldCable+"/24"))}
	for name, c := range map[string]struct {
		act  func(g *VpnGate)
		trip time.Duration
		want bool
		took time.Duration
	}{
		"jalurnya terbukti":              {func(g *VpnGate) { g.mu.Lock(); g.proven = true; g.mu.Unlock() }, 0, false, 250 * time.Millisecond},
		"belum ada yang terbukti":        {func(g *VpnGate) { g.Answered() }, 0, true, 500 * time.Millisecond},
		"belum ada, lewat server jauh":   {func(g *VpnGate) { g.trip = 250 * time.Millisecond; g.Answered() }, 0, true, time.Second},
		"jaringannya berganti lagi":      {func(g *VpnGate) { g.Again(ifs, false) }, 0, false, 0},
		"sesinya ditutup":                {func(g *VpnGate) { g.mu.Lock(); g.proven = false; g.mu.Unlock() }, 0, false, 0},
		"sesi yang baru dibuka":          {nil, 0, true, 0},
		"mode relay saja, di jalur baru": {nil, 0, true, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			first := newGateRig(ifs, name != "mode relay saja, di jalur baru").VpnGate
			first.own()
			g := first
			if name != "sesi yang baru dibuka" {
				g = first.Again(ifs, true)
			}
			var gone atomic.Bool
			g.Done = func() bool { return gone.Load() }
			g.wait = func(time.Duration, func()) {}
			start, got := time.Now(), make(chan bool, 1)
			go func() { got <- g.wantRelay() }()
			if c.took == 250*time.Millisecond {
				time.Sleep(c.took)
			}
			if c.act != nil {
				c.act(g)
			}
			gone.Store(name == "sesinya ditutup")
			select {
			case open := <-got:
				if took := time.Since(start); open != c.want || took < c.took || took > c.took+400*time.Millisecond {
					t.Errorf("relay dibuka %v sesudah %v, harusnya %v sesudah %v", open, took, c.want, c.took)
				}
			case <-time.After(5 * time.Second):
				t.Error("masih menunggu")
			}
		})
	}
}

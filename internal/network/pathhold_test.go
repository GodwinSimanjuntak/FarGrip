package network

import (
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"fargrip/internal/testkit"

	"github.com/pion/transport/v5"
	"github.com/pion/transport/v5/stdnet"
	"github.com/pion/webrtc/v4"
)

func candOf(typ, addr string) webrtc.ICECandidateInit {
	return webrtc.ICECandidateInit{Candidate: fmt.Sprintf("candidate:1 1 udp 2130706431 %s 50000 typ %s", addr, typ)}
}

// gateRig = penahan dengan jam palsu; out mencatat urutan kandidat yang diteruskan.
type gateRig struct {
	*VpnGate
	out   []string
	timer []func()
	after []time.Duration
	up    bool
}

func newGateRig(ifs []NetIface, hold bool) *gateRig {
	r := &gateRig{}
	note := func(dir string) func(webrtc.ICECandidateInit) {
		return func(c webrtc.ICECandidateInit) { r.out = append(r.out, dir+ParseCand(c.Candidate).Addr) }
	}
	r.VpnGate = NewVPNGate("uji", ifs, hold, note(">"), note("<"), func() bool { return r.up })
	r.wait = func(d time.Duration, f func()) { r.after, r.timer = append(r.after, d), append(r.timer, f) }
	r.defRoute = func() netip.Addr { return netip.Addr{} } // tes tidak bertanya ke jaringan mesinnya, dan tidak mengirim apa pun
	r.warm = func(string, func() bool) {}
	r.decoy = func(string) int { return 0 }
	return r
}

func (r *gateRig) local(typ, addr string) { r.LocalCand(typ, addr, candOf(typ, addr)) }

// public = kandidat beralamat publik (milik router, server VPN, atau relay) yang ditemukan lewat kartu card.
func (r *gateRig) public(typ webrtc.ICECandidateType, addr, card string) {
	r.LocalCand(typ.String(), CardAddr(&webrtc.ICECandidate{Typ: typ, Address: addr, RelatedAddress: card}), candOf(typ.String(), addr))
}

func (r *gateRig) want(t *testing.T, what string, want ...string) {
	t.Helper()
	if !slices.Equal(r.out, want) {
		t.Errorf("%s: diteruskan %v, harusnya %v", what, r.out, want)
	}
}

func TestVPNHold(t *testing.T) {
	feed := func(r *gateRig) {
		r.local("host", "192.168.1.5")
		r.local("host", "100.101.1.2")
		r.local("host", "10.147.17.5")
		r.local("srflx", "36.86.1.5")
		r.LocalDone()
		r.Answered()
		r.RemoteCand(candOf("host", "0f1e2d3c-uji.local"))
		r.RemoteCand(candOf("host", "100.90.1.2"))
		r.RemoteCand(candOf("host", "10.147.17.9"))
		r.RemoteCand(candOf("host", "192.168.1.9"))
		r.RemoteCand(candOf("relay", "100.90.1.3"))
	}
	direct := []string{">192.168.1.5", ">36.86.1.5", "<0f1e2d3c-uji.local", "<192.168.1.9"}

	// kabel tersambung dalam waktu tahan: kandidat VPN tidak pernah diteruskan, juga yang datang belakangan
	r := newGateRig(testIfaces(), true)
	feed(r)
	r.want(t, "selama ditahan", direct...)
	if !slices.Equal(r.after, []time.Duration{2 * time.Second, relayLater}) {
		t.Fatalf("waktu tahan: %v", r.after)
	}
	r.up = true
	r.timer[1]()
	r.timer[0]()
	r.local("host", "fd7a:115c:a1e0::2")
	r.RemoteCand(candOf("host", "fd7a:115c:a1e0::9"))
	r.want(t, "kabel menang", direct...)

	// tidak ada yang tersambung: dilepas sekali, dan yang datang belakangan langsung diteruskan
	r = newGateRig(testIfaces(), true)
	feed(r)
	r.timer[1]()
	r.timer[0]()
	r.release("lagi")
	r.local("host", "fd7a:115c:a1e0::2")
	r.want(t, "waktu habis", append(direct, ">100.101.1.2", ">10.147.17.5", "<100.90.1.2", "<10.147.17.9", "<100.90.1.3", ">fd7a:115c:a1e0::2")...)

	// PC tanpa kartu fisik, atau yang kartu fisiknya ternyata tidak menghasilkan kandidat: tidak menunggu
	r = newGateRig(testIfaces()[1:], true)
	r.local("host", "100.101.1.2")
	r.want(t, "tanpa kartu fisik", ">100.101.1.2")
	r = newGateRig(testIfaces(), true)
	r.local("host", "100.101.1.2")
	r.want(t, "sebelum pengumpulan selesai")
	r.LocalDone()
	r.want(t, "tanpa kandidat fisik", ">100.101.1.2")

	// mode relay saja: penahan tidak ikut campur
	r = newGateRig(testIfaces(), false)
	r.local("host", "100.101.1.2")
	r.want(t, "tidak menahan", ">100.101.1.2")

	// daftar kartu tidak terbaca: rentang Tailscale tetap ditahan
	r = newGateRig(nil, true)
	r.local("host", "192.168.1.5")
	r.local("host", "100.101.1.2")
	r.want(t, "tanpa daftar kartu", ">192.168.1.5")
}

// VPN yang membawa semua lalu lintas PC ini dan menutup kartu fisiknya: kandidat di kartunya dan relay pengontrol dipakai sejak itu ketahuan.
// Tailscale tetap ditahan, dan kabel yang masih terbuka tidak mengubah apa pun.
func TestVPNHoldShut(t *testing.T) {
	const srflx = webrtc.ICECandidateTypeSrflx
	rig := func() (*gateRig, *int) {
		r, sooner := newGateRig(testIfaces(), true), new(int)
		r.defRoute = func() netip.Addr { return netip.MustParseAddr("10.147.17.5") } // ZeroTier, dengan internet lewat sana
		if _, custom := r.SessionSettings(); !custom {
			t.Fatal("sesi ini harus memakai setelan ICE sendiri")
		}
		r.sooner = func() { *sooner++ }
		r.local("host", "192.168.1.5")
		r.local("host", "100.101.1.2")
		r.local("host", "10.147.17.5")
		return r, sooner
	}
	r, sooner := rig()
	r.Answered()
	r.RemoteCand(candOf("relay", "203.0.113.7"))
	r.want(t, "selama ditahan", ">192.168.1.5")
	if !slices.Equal(r.after, []time.Duration{ShutWait, VpnHoldFor, relayLater}) {
		t.Fatalf("waktu tahan: %v", r.after)
	}
	free := make(chan bool, 1)
	go func() { free <- r.waitFree("ZeroTier") }() // soketnya di kartu itu
	r.timer[0]()
	r.want(t, "ditutup", ">192.168.1.5", ">10.147.17.5", "<203.0.113.7")
	select {
	case ok := <-free:
		if !ok || !r.Direct("10.147.17.5") || r.Direct("100.101.1.2") || *sooner != 1 {
			t.Errorf("soket kartunya dibuka: %v, jalur langsung lewat ZeroTier %v dan Tailscale %v, relay dipercepat %d kali", ok, r.Direct("10.147.17.5"), r.Direct("100.101.1.2"), *sooner)
		}
	case <-time.After(5 * time.Second):
		t.Error("soket di kartu VPN itu masih menunggu")
	}
	r.public(srflx, "198.51.100.77", "10.147.17.5") // yang ditemukan sesudahnya langsung dikirim, begitu juga relay pengontrol yang terlambat
	r.RemoteCand(candOf("relay", "203.0.113.8"))
	r.timer[2]()
	r.want(t, "sesudah ditutup", ">192.168.1.5", ">10.147.17.5", "<203.0.113.7", ">198.51.100.77", "<203.0.113.8")
	r.timer[1]()
	r.want(t, "waktu habis", ">192.168.1.5", ">10.147.17.5", "<203.0.113.7", ">198.51.100.77", "<203.0.113.8", ">100.101.1.2")

	// Jalur baru: VPN itu sudah menyala di jalur sebelumnya, yang lewat kabel, jadi ditahan. Ternyata kabelnya sekarang ditutup.
	r, _ = rig()
	n := r.Again(testIfaces(), true)
	n.Send, n.Add, n.Done, r.out, r.after, r.timer = r.Send, r.Add, r.Done, nil, nil, nil
	r.VpnGate = n
	r.local("host", "192.168.1.5")
	r.local("host", "10.147.17.5")
	r.Answered()
	if !slices.Equal(r.after, []time.Duration{ShutWait, againHold}) {
		t.Fatalf("waktu tahan di jalur baru: %v", r.after)
	}
	r.timer[0]()
	r.want(t, "ditutup di jalur baru", ">192.168.1.5", ">10.147.17.5")
	// dan VPN yang baru menyala memang tidak ditahan: tidak ada yang perlu diperiksa
	r, _ = rig()
	n = r.Again(testIfaces(), false)
	n.Send, n.Add, n.Done, r.after = r.Send, r.Add, r.Done, nil
	r.VpnGate = n
	if r.Answered(); !slices.Equal(r.after, []time.Duration{againHold}) {
		t.Errorf("waktu tahan VPN yang baru menyala: %v", r.after)
	}

	r, sooner = rig()
	r.public(srflx, "36.86.1.5", "192.168.1.5") // server STUN menjawab lewat kabelnya
	r.Answered()
	r.timer[0]()
	if r.want(t, "kabelnya terbuka", ">192.168.1.5", ">36.86.1.5"); *sooner != 0 || r.Direct("10.147.17.5") {
		t.Error("kabelnya terbuka, tetapi VPN-nya tidak ditahan lagi")
	}
	r, sooner = rig()
	r.Answered()
	r.up = true
	r.timer[0]()
	if r.want(t, "sudah tersambung", ">192.168.1.5"); *sooner != 0 {
		t.Error("sudah tersambung, tetapi relay dipercepat")
	}
}

// Yang jarang berguna menyusul, supaya Chromium lebih dulu mencoba jalan langsungnya: alamat publik dan relay kedua PC ini lewat kartu yang sama,
// dan relay pengontrolnya. Di jalur baru gambarnya jalan lewat relay selama menunggu, jadi yang pertama langsung dipakai.
func TestVPNSpareLater(t *testing.T) {
	const srflx, relay = webrtc.ICECandidateTypeSrflx, webrtc.ICECandidateTypeRelay
	feed := func(r *gateRig) {
		r.local("host", "192.168.1.5")
		r.public(srflx, "36.86.1.5", "192.168.1.5")
		r.public(srflx, "36.86.1.5", "192.168.1.5")
		r.public(relay, "203.0.113.5", "192.168.1.5")
		r.public(relay, "203.0.113.5", "192.168.1.5")
		r.RemoteCand(candOf("srflx", "36.86.9.9"))
		r.RemoteCand(candOf("relay", "203.0.113.7"))
		r.RemoteCand(candOf("relay", "203.0.113.8"))
	}
	own := []string{">192.168.1.5", ">36.86.1.5", ">203.0.113.5", "<36.86.9.9"}
	for name, x := range map[string]struct {
		rig         *gateRig
		first, rest []string
	}{
		"sesi baru": {newGateRig(testIfaces(), true), own, []string{">36.86.1.5", ">203.0.113.5", "<203.0.113.7", "<203.0.113.8"}},
		"tanpa VPN": {newGateRig(testIfaces()[:1], true), own, []string{">36.86.1.5", ">203.0.113.5", "<203.0.113.7", "<203.0.113.8"}},
		"jalur baru": {func() *gateRig {
			r := newGateRig(testIfaces(), true)
			n := r.Again(testIfaces(), true)
			n.Send, n.Add, n.Done = r.Send, r.Add, r.Done
			r.VpnGate = n
			return r
		}(), append(slices.Clone(own), "<203.0.113.7"), []string{">36.86.1.5", ">203.0.113.5", "<203.0.113.8"}},
		"relay saja": {newGateRig(testIfaces(), false), append(slices.Clone(own), "<203.0.113.7", "<203.0.113.8"), []string{">36.86.1.5", ">203.0.113.5"}},
	} {
		feed(x.rig)
		x.rig.want(t, name, x.first...)
		for _, d := range x.rig.after {
			if d != spareAfter && d != relayLater {
				t.Errorf("%s: menunggu %v", name, x.rig.after)
			}
		}
		for _, f := range x.rig.timer {
			f()
		}
		x.rig.want(t, name+", sesudahnya", append(slices.Clone(x.first), x.rest...)...)
		x.rig.up, x.rig.out = true, nil
		feed(x.rig)
		n := len(x.rig.out)
		for _, f := range x.rig.timer {
			f()
		}
		if len(x.rig.out) != n {
			t.Errorf("%s: sudah tersambung, tetapi masih menyusul %v", name, x.rig.out[n:])
		}
	}
	for n, ifs := range [][]NetIface{testIfaces()[:1], testIfaces()} {
		se, custom := NewVPNGate("uji", ifs, true, nil, nil, nil).SessionSettings()
		if custom != (n == 1) {
			t.Errorf("%d kartu: setelan sendiri %v", len(ifs), custom)
		}
		pc, err := webrtc.NewAPI(webrtc.WithSettingEngine(se)).NewPeerConnection(webrtc.Configuration{})
		if err != nil {
			t.Fatal(err)
		}
		defer pc.Close()
		if _, err = pc.CreateDataChannel("x", nil); err != nil {
			t.Fatal(err)
		}
		if _, err = pc.CreateOffer(nil); err != nil {
			t.Fatal(err)
		}
		a, err := iceAgent(pc)
		if err != nil {
			t.Fatal(err)
		}
		if n, err := inside[uint16](a, "maxBindingRequests"); err != nil || *n != pairTries {
			t.Errorf("pasangan dianggap mati sesudah %d pemeriksaan (%v)", *n, err)
		}
	}
}

// VPN yang membawa semua lalu lintas PC ini: alamat publik dan relay yang ditemukan lewat kartunya ikut ditahan, yang lewat kabel tidak
// (BUG-84). Soketnya hanya boleh mencari alamat publiknya sampai dilepas.
func TestVPNHoldPublicAddress(t *testing.T) {
	const srflx, relay = webrtc.ICECandidateTypeSrflx, webrtc.ICECandidateTypeRelay
	r := newGateRig(testIfaces(), true)
	r.public(srflx, "36.86.1.5", "192.168.1.5")
	r.public(srflx, "36.86.1.6", "0.0.0.0") // soket yang tidak terikat ke kartu: tidak diketahui
	r.public(srflx, "198.51.100.77", "10.147.17.5")
	r.public(relay, "203.0.113.5", "192.168.1.5")
	r.public(relay, "203.0.113.6", "10.147.17.5")
	cable := []string{">36.86.1.5", ">36.86.1.6", ">203.0.113.5"}
	r.want(t, "selama ditahan", cable...)
	check, ask := append([]byte{0, 1, 0, 8}, make([]byte, 24)...), append([]byte{0, 1, 0, 0}, make([]byte, 16)...)
	out := &sentUDP{}
	vpn := quietUDP{out, r.VpnGate}
	for _, b := range [][]byte{check, ask, {0x80, 1, 2}} {
		if n, err := vpn.WriteTo(b, nil); n != len(b) || err != nil {
			t.Errorf("kiriman lewat kartu VPN: %d byte, %v", n, err)
		}
	}
	if !slices.Equal(out.sent, []int{len(ask), 3}) {
		t.Errorf("selama ditahan yang terkirim lewat kartu VPN: %v, harusnya pencarian alamat dan data saja", out.sent)
	}
	r.release("uji")
	r.want(t, "dilepas", append(cable, ">198.51.100.77", ">203.0.113.6")...)
	if vpn.WriteTo(check, nil); len(out.sent) != 3 {
		t.Error("kartu VPN masih diam sesudah dilepas")
	}
}

// Selama kandidat VPN ditahan, alamat lawan di dalam jaringan pribadi dipanaskan, sekali per alamat. Dan VPN yang membawa semua lalu lintas
// PC ini disebut ke pengontrol hanya selama kartu fisiknya tidak sampai ke internet.
func TestVPNHoldWarmAndShut(t *testing.T) {
	const srflx = webrtc.ICECandidateTypeSrflx
	r := newGateRig(testIfaces(), true)
	warmed := make(chan string, 8)
	r.warm = func(to string, on func() bool) {
		if on() {
			warmed <- to
		}
	}
	r.defRoute = func() netip.Addr { return netip.MustParseAddr("10.147.17.5") } // rute bawaannya lewat kartu ZeroTier
	r.RemoteCand(candOf("host", "100.90.1.9"))                                   // sebelum setelannya dipasang: sesi tanpa kartu VPN tidak memanaskan apa pun
	if _, custom := r.Settings(); !custom {
		t.Fatal("sesi ini harus memakai setelan ICE sendiri")
	}
	for _, c := range []webrtc.ICECandidateInit{candOf("host", "100.90.1.2"), candOf("host", "100.90.1.2"), candOf("host", "192.168.1.9"),
		{Candidate: "candidate:1 1 tcp 1518214911 100.90.1.3 9 typ host tcptype active"}, candOf("host", "fd7a:115c:a1e0::9"),
		candOf("host", "0f1e2d3c-uji.local")} {
		r.RemoteCand(c)
	}
	var got []string
	for len(got) < 2 {
		select {
		case a := <-warmed:
			got = append(got, a)
		case <-time.After(5 * time.Second):
			t.Fatalf("yang dipanaskan: %v, harusnya dua alamat", got)
		}
	}
	if slices.Sort(got); !slices.Equal(got, []string{"100.90.1.2:50000", "[fd7a:115c:a1e0::9]:50000"}) {
		t.Errorf("yang dipanaskan: %v", got)
	}
	select {
	case a := <-warmed:
		t.Errorf("%s dipanaskan juga", a)
	case <-time.After(100 * time.Millisecond):
	}

	// pancingan: sekali per sesi, bersama kandidat pertama, untuk tiap alamat kartu VPN yang soket pembuangnya terbuka
	r.decoy = func(ip string) int {
		return map[string]int{"100.101.1.2": 41000, "fd7a:115c:a1e0::2": 41001, "10.147.17.5": 0}[ip]
	}
	r.local("host", "192.168.1.5")
	r.local("host", "2001:db8:1::5")
	r.want(t, "pancingan", "<192.168.1.9", "<0f1e2d3c-uji.local", ">192.168.1.5", ">100.101.1.2", ">fd7a:115c:a1e0::2", ">2001:db8:1::5")
	like := candOf("host", "192.168.1.5")
	like.SDPMid = new(string)
	*like.SDPMid = "0"
	d, ok := decoyCand(like, "100.101.1.2", 41000)
	if !ok || d.Candidate != "candidate:41000 1 udp 2147483647 100.101.1.2 41000 typ host" || d.SDPMid == nil || *d.SDPMid != "0" {
		t.Errorf("pancingan: %+v", d)
	}
	if _, ok := decoyCand(like, "100.101.1.2", 0); ok {
		t.Error("pancingan tanpa soket")
	}
	if port := decoySocket("127.0.0.1"); port == 0 {
		t.Error("soket pancingan tidak terbuka")
	} else if c, err := net.Dial("udp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port))); err != nil {
		t.Error(err)
	} else {
		c.Write([]byte("x")) // dibuang tanpa jawaban
		c.Close()
	}

	if got := r.ShutBy(pathVPN); got != "ZeroTier" {
		t.Errorf("VPN yang menutup jalan langsung: %q", got)
	}
	if r.ShutBy(PathP2P) != "" || r.ShutBy(PathRelay) != "" || (*VpnGate)(nil).ShutBy(pathVPN) != "" {
		t.Error("disebut juga untuk jalur yang bukan lewat VPN, atau tanpa penahan")
	}
	r.public(srflx, "36.86.1.5", "192.168.1.5")
	if got := r.ShutBy(pathVPN); got != "" {
		t.Errorf("kartu fisiknya sampai ke internet, tetapi %q masih disebut menutupnya", got)
	}
	// VPN yang hanya membawa jaringannya sendiri: rute bawaannya tetap kartu fisik
	r = newGateRig(testIfaces(), true)
	r.defRoute = func() netip.Addr { return netip.MustParseAddr("192.168.1.5") }
	if r.Settings(); r.ShutBy(pathVPN) != "" {
		t.Error("VPN yang tidak membawa rute bawaan disebut menutup jalan langsung")
	}

	for line, want := range map[string]string{
		"candidate:1 1 udp 2130706431 100.90.1.2 50000 typ host":         "100.90.1.2:50000",
		"candidate:1 1 UDP 2130706431 fd7a:115c:a1e0::9 61000 typ host":  "[fd7a:115c:a1e0::9]:61000",
		"candidate:1 1 tcp 1518214911 100.90.1.3 9 typ host":             "",
		"candidate:1 1 udp 2130706431 0f1e2d3c-uji.local 50000 typ host": "",
		"candidate:1 1 udp 2130706431 100.90.1.2 0 typ host":             "",
		"candidate:1 1 udp 2130706431 100.90.1.2 99999 typ host":         "",
		"candidate:1 1 udp": "",
		"":                  "",
	} {
		if got := candUDP(line); got != want {
			t.Errorf("candUDP(%q) = %q, harusnya %q", line, got, want)
		}
	}
}

// Soket di kartu VPN baru dibuka saat kandidat VPN dilepas, dan tidak pernah bila jalur fisik yang menang atau sesinya berakhir.
func TestVPNHoldWaitFree(t *testing.T) {
	wait := func(r *gateRig) chan bool {
		got := make(chan bool, 1)
		go func() { got <- r.waitFree("Tailscale") }()
		return got
	}
	in := func(what string, got chan bool, want bool) {
		t.Helper()
		select {
		case v := <-got:
			if v != want {
				t.Errorf("%s: %v, harusnya %v", what, v, want)
			}
		case <-time.After(5 * time.Second):
			t.Errorf("%s: masih menunggu", what)
		}
	}
	r := newGateRig(testIfaces(), true)
	got := wait(r)
	select {
	case v := <-got:
		t.Fatalf("tidak menunggu selama ditahan: %v", v)
	case <-time.After(250 * time.Millisecond):
	}
	r.release("uji")
	in("dilepas", got, true)
	in("sesudah dilepas", wait(r), true)

	r = newGateRig(testIfaces(), true) // jalur fisik menang
	r.Answered()
	r.up = true
	r.timer[0]()
	in("jalur fisik menang", wait(r), false)

	r = newGateRig(testIfaces(), true) // sesinya berakhir, atau sudah tersambung lewat kabel, sebelum waktu tahannya habis
	r.up = true
	in("sesi berakhir", wait(r), false)

	in("tidak menahan", wait(newGateRig(testIfaces(), false)), true)
	in("tanpa kartu fisik", wait(newGateRig(testIfaces()[1:], true)), true)
}

// sentUDP mencatat besar tiap kiriman.
type sentUDP struct {
	transport.UDPConn
	sent []int
}

func (u *sentUDP) WriteTo(b []byte, _ net.Addr) (int, error) {
	u.sent = append(u.sent, len(b))
	return len(b), nil
}

// dialCount menghitung sambungan TCP yang diminta.
type dialCount struct {
	transport.Net
	n int
}

func (d *dialCount) DialTCP(string, *net.TCPAddr, *net.TCPAddr) (transport.TCPConn, error) {
	d.n++
	return nil, nil
}

// Relay TCP dibuka sekali per sambungan, bukan sekali per kartu.
func TestVPNHoldOneTCPRelay(t *testing.T) {
	d := &dialCount{}
	now := &gateNow{}
	now.Store(newGateRig(testIfaces(), true).VpnGate)
	n := cableFirst{d, now}
	hub, other := &net.TCPAddr{IP: net.IPv4(203, 0, 113, 5), Port: 3478}, &net.TCPAddr{IP: net.IPv4(203, 0, 113, 6), Port: 3478}
	for i, r := range []*net.TCPAddr{hub, hub, other, hub} {
		if _, err := n.DialTCP("tcp4", nil, r); (err != nil) != (i == 1 || i == 3) {
			t.Errorf("sambungan ke-%d ke %v: %v", i+1, r, err)
		}
	}
	if d.n != 2 {
		t.Errorf("%d sambungan dibuka, harusnya 2", d.n)
	}
}

// Nama .local yang ternyata alamat VPN pengontrol (exit node, WireGuard penuh) ditolak di dalam ICE selama ditahan, lalu
// dicoba lagi saat dilepas.
func TestVPNHoldAddress(t *testing.T) {
	ip := net.ParseIP
	cand := candOf("host", "0f1e2d3c-uji.local")
	r := newGateRig(testIfaces(), true)
	r.RemoteCand(cand)
	for a, want := range map[string]bool{"192.168.1.9": true, "100.90.1.2": false, "fd7a:115c:a1e0::9": false, "10.147.17.9": false,
		"fe80::9": true, "36.86.1.2": true, "192.168.7.9": true} {
		if got := r.allowIP(ip(a)); got != want {
			t.Errorf("selama ditahan, %s: diterima %v, harusnya %v", a, got, want)
		}
	}
	r.release("uji")
	r.want(t, "nama .local dicoba lagi", "<0f1e2d3c-uji.local", "<0f1e2d3c-uji.local")
	if !r.allowIP(ip("100.90.1.2")) {
		t.Error("alamat VPN masih ditolak setelah dilepas")
	}
	// tidak ada yang ditolak: tidak perlu diulang
	r = newGateRig(testIfaces(), true)
	r.RemoteCand(cand)
	r.release("uji")
	r.want(t, "nama .local tidak ditolak", "<0f1e2d3c-uji.local")

	// WireGuard dan VPN bawaan Windows memberi alamat /32, OpenVPN net30 /30 per PC: lawannya tidak kelihatan di jaringan kartu itu
	eth := testIfaces()[0]
	for _, tun := range []NetIface{
		NewNetIface("wg0", "WireGuard Tunnel", 53, testkit.Pfx("10.8.0.2/32")),
		NewNetIface("Kantor", "Kantor", 23, testkit.Pfx("10.8.0.2/32")),
		NewNetIface("OpenVPN", "TAP-Windows Adapter V9", 6, testkit.Pfx("10.8.0.2/30")),
	} {
		r = newGateRig([]NetIface{eth, tun}, true)
		r.local("host", "10.8.0.2")
		r.want(t, tun.Name+": kandidat PC ini")
		if r.allowIP(ip("10.8.0.10")) || !r.allowIP(ip("192.168.1.9")) || !r.allowIP(ip("2001:db8:2::9")) {
			t.Errorf("%s: alamat di balik terowongan salah dinilai", tun.Name)
		}
	}

	// saringan hanya dipasang di sesi yang memang menahan sesuatu
	for _, c := range []struct {
		ifs  []NetIface
		hold bool
		want bool
	}{{testIfaces(), true, true}, {testIfaces(), false, false}, {testIfaces()[1:], true, false}, {testIfaces()[:1], true, false}, {nil, true, true}} {
		if _, got := newGateRig(c.ifs, c.hold).Settings(); got != c.want {
			t.Errorf("%s, hold %v: saringan %v, harusnya %v", IfaceTable(c.ifs), c.hold, got, c.want)
		}
	}
}

// Kandidat PC ini menunggu offer: yang datang lebih dulu, termasuk kandidat VPN yang dilepas sebelum offer terkirim,
// dikirim sesudahnya dengan urutan yang sama. Yang datang kemudian langsung diteruskan.
func TestOfferFirstOrder(t *testing.T) {
	r := newGateRig(testIfaces(), true)
	first := &OfferFirst{Send: r.Send}
	r.Send = first.Cand
	r.local("host", "192.168.1.5")
	r.local("host", "100.101.1.2")
	r.local("srflx", "36.86.1.5")
	r.release("uji")
	r.want(t, "sebelum offer terkirim")
	first.OfferSent()
	held := []string{">192.168.1.5", ">36.86.1.5", ">100.101.1.2"}
	r.want(t, "setelah offer terkirim", held...)
	r.local("host", "10.147.17.5")
	r.want(t, "kandidat susulan", append(held, ">10.147.17.5")...)
}

// Pengiriman offer sengaja ditunda sampai pion selesai mengumpulkan kandidat: offer tetap pesan pertama, dan semua
// kandidatnya menyusul.
func TestStartOfferFirst(t *testing.T) {
	var se webrtc.SettingEngine
	se.SetIncludeLoopbackCandidate(true) // mesin tanpa kartu jaringan pun punya kandidat
	se.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
	pc, err := webrtc.NewAPI(webrtc.WithSettingEngine(se)).NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	if _, err := pc.CreateDataChannel("ctrl", nil); err != nil {
		t.Fatal(err)
	}
	gathered := webrtc.GatheringCompletePromise(pc)
	out := make(chan string, 256) // pesan ke pengontrol, menurut urutan kirimnya
	gate := NewVPNGate("uji", nil, false, func(c webrtc.ICECandidateInit) { out <- c.Candidate }, nil, nil)
	err = StartOffer(pc, gate, func(sdp string) {
		select {
		case <-gathered:
		case <-time.After(10 * time.Second):
			t.Error("kandidat tidak selesai terkumpul")
		}
		out <- "offer"
	})
	if err != nil {
		t.Fatal(err)
	}
	var msgs []string
	for len(out) > 0 {
		msgs = append(msgs, <-out)
	}
	if len(msgs) == 0 || msgs[0] != "offer" {
		t.Fatalf("pesan pertama bukan offer: %q", msgs)
	}
	all := strings.Count(pc.LocalDescription().SDP, " 1 udp ") // pion menulis tiap kandidat dua kali, untuk komponen 1 dan 2
	if all == 0 || len(msgs)-1 != all {
		t.Errorf("%d kandidat menyusul offer, harusnya %d: %q", len(msgs)-1, all, msgs)
	}
}

// gatherCands memasang deskripsi lokal (set) dan mengembalikan semua kandidatnya.
func gatherCands(t *testing.T, pc *webrtc.PeerConnection, set func() error) (out []*webrtc.ICECandidate) {
	t.Helper()
	done := make(chan struct{})
	pc.OnICECandidate(func(c *webrtc.ICECandidate) {
		if c == nil {
			close(done)
			return
		}
		out = append(out, c)
	})
	if err := set(); err != nil {
		t.Fatal(err)
	}
	<-done
	return out
}

// loopbackSource = alamat asal yang dilihat penerima dari soket di ip.
func loopbackSource(t *testing.T, ip string) string {
	t.Helper()
	var c [2]net.PacketConn
	for i := range c {
		var err error
		if c[i], err = net.ListenPacket("udp4", ip+":0"); err != nil {
			t.Fatal(err)
		}
		defer c[i].Close()
	}
	c[1].SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := c[0].WriteTo([]byte("uji"), c[1].LocalAddr()); err != nil {
		t.Fatal(err)
	}
	_, from, err := c[1].ReadFrom(make([]byte, 16))
	if err != nil {
		t.Fatal(err)
	}
	return from.(*net.UDPAddr).IP.String()
}

// Dua PC yang hanya bertemu lewat VPN, sementara relay hub juga tersedia: sesinya harus memakai VPN, bukan relay. Relay
// diterima pion 2 detik setelah answer, tepat saat kandidat VPN dilepas (vpnRelayWait). Kandidat kedua sisi saling
// dikirim lewat penahan sungguhan; soket kedua sisi ada di alamat VPN, relay di
// 127.0.0.1 tidak, dan kartu fisiknya tidak menghasilkan apa pun.
//
// Pengontrolnya menawarkan nama .local, dan nama itu diterjemahkan menjadi alamat VPN-nya: sesi tidak boleh tersambung
// lewat VPN selagi kandidatnya masih ditahan, walau kedua soketnya sudah bisa saling mengirim.
func TestVPNHoldBeatsRelay(t *testing.T) {
	if from := loopbackSource(t, "127.0.0.2"); from != "127.0.0.2" {
		t.Skipf("TIDAK DIUJI: paket dari 127.0.0.2 terlihat berasal dari %s di mesin ini (di Wine selalu begitu), jadi jalur VPN tiruan dan relay-nya tidak bisa dibedakan", from)
	}
	r := testRelay(t, true)
	var released atomic.Bool
	mk := func(tag, ip string, se webrtc.SettingEngine) *webrtc.PeerConnection {
		conn, err := net.ListenPacket("udp4", ip+":0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		se.SetIncludeLoopbackCandidate(true)
		se.SetICEUDPMux(webrtc.NewICEUDPMux(nil, conn))
		se.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
		c := r.Creds(tag) // lewat TCP: lewat UDP pion juga membuat kandidat srflx, yang di satu mesin = jalan pintas
		pc, err := webrtc.NewAPI(webrtc.WithSettingEngine(se)).NewPeerConnection(webrtc.Configuration{
			ICEServers: []webrtc.ICEServer{{URLs: c.URLs[1:], Username: c.Username, Credential: c.Credential}}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { pc.Close() })
		return pc
	}
	client := mk("c-uji", "127.0.0.3", webrtc.SettingEngine{})

	// kartu VPN, ditambah satu kartu fisik yang tidak pernah menghasilkan kandidat
	ifs := []NetIface{NewNetIface("Ethernet", "Kartu uji", 6, testkit.Pfx("2001:db8:1::5/64")),
		NewNetIface("ZeroTier One", "ZeroTier Virtual Port", 6, testkit.Pfx("127.0.0.2/31"))}
	const name = "0f1e2d3c-uji.local"
	var host *webrtc.PeerConnection
	gate := NewVPNGate("uji", ifs, true,
		func(c webrtc.ICECandidateInit) { client.AddICECandidate(c) },
		func(c webrtc.ICECandidateInit) { // mDNS uji: nama itu = alamat VPN pengontrol
			c.Candidate = strings.Replace(c.Candidate, name, "127.0.0.3", 1)
			host.AddICECandidate(c)
		},
		func() bool { return host.ICEConnectionState() == webrtc.ICEConnectionStateConnected })
	se, custom := gate.Settings()
	if !custom {
		t.Fatal("sesi ini harus memakai setelan ICE sendiri")
	}
	host = mk("h-uji", "127.0.0.2", se)
	wait := gate.wait
	gate.wait = func(d time.Duration, f func()) { wait(d, func() { released.Store(true); f() }) }

	up := make(chan bool, 1)
	host.OnICEConnectionStateChange(func(s webrtc.ICEConnectionState) {
		if s == webrtc.ICEConnectionStateConnected {
			up <- released.Load()
		}
	})
	if _, err := host.CreateDataChannel("ctrl", nil); err != nil {
		t.Fatal(err)
	}
	offer, err := host.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	hostCands := gatherCands(t, host, func() error { return host.SetLocalDescription(offer) })
	if err := client.SetRemoteDescription(offer); err != nil {
		t.Fatal(err)
	}
	answer, err := client.CreateAnswer(nil)
	if err != nil {
		t.Fatal(err)
	}
	clientCands := gatherCands(t, client, func() error { return client.SetLocalDescription(answer) })
	if err := host.SetRemoteDescription(answer); err != nil {
		t.Fatal(err)
	}
	gate.Answered()
	relays, named := 0, 0
	for _, c := range hostCands {
		if c.Typ == webrtc.ICECandidateTypeRelay {
			relays++
		}
		gate.LocalCand(c.Typ.String(), c.Address, c.ToJSON())
	}
	for _, c := range clientCands {
		ci := c.ToJSON()
		if c.Typ == webrtc.ICECandidateTypeHost {
			ci.Candidate = strings.Replace(ci.Candidate, "127.0.0.3", name, 1)
			named++
		}
		gate.RemoteCand(ci)
	}
	if named == 0 {
		t.Fatal("pengontrol uji tidak menghasilkan kandidat host")
	}
	if relays == 0 {
		t.Fatal("relay uji tidak menghasilkan kandidat")
	}
	select {
	case after := <-up:
		if !after {
			t.Fatal("tersambung lewat VPN selagi kandidatnya masih ditahan")
		}
	case <-time.After(15 * time.Second):
		t.Fatal("tidak tersambung setelah kandidat VPN dilepas")
	}
	pair, err := host.SCTP().Transport().ICETransport().GetSelectedCandidatePair()
	if err != nil || pair == nil {
		t.Fatal(err)
	}
	if got := pair.Local.Typ.String() + " " + pair.Remote.Typ.String(); strings.Contains(got, "relay") {
		t.Fatalf("PC yang hanya terjangkau lewat VPN jatuh ke relay hub: %s", got)
	}
}

// fakeIfaces = jaringan mesin ini dengan daftar kartu buatan.
type fakeIfaces struct {
	transport.Net
	list []*transport.Interface
}

func (n fakeIfaces) Interfaces() ([]*transport.Interface, error) { return n.list, nil }

// VPN PC ini menuju LAN yang sama (WireGuard ke kantor itu, subnet router Tailscale): soketnya di kartu VPN juga akan mencapai alamat LAN
// pengontrol. Soket itu tidak dibuka selama kabelnya tersambung, jadi kabelnya yang dipakai, walau kartu VPN terdaftar lebih dulu.
func TestVPNHoldCableFirst(t *testing.T) {
	if v := cableFirstVia(t); v != "" {
		t.Fatalf("sesi memakai kartu VPN (%s) padahal kabelnya tersambung", v)
	}
}

// cableFirstVia menyambungkan dua sisi lewat kartu VPN 127.0.0.2 dan kabel 127.0.0.3, dan mengembalikan kartu VPN yang
// dipakai; kosong = kabel.
func cableFirstVia(t *testing.T) string {
	std, err := stdnet.NewNet()
	if err != nil {
		t.Fatal(err)
	}
	fake := fakeIfaces{Net: std}
	for i, a := range []string{"127.0.0.2", "127.0.0.3"} {
		it := transport.NewInterface(net.Interface{Index: i + 1, MTU: 1500, Name: "uji" + a, Flags: net.FlagUp | net.FlagLoopback})
		it.AddAddress(&net.IPNet{IP: net.ParseIP(a), Mask: net.CIDRMask(32, 32)})
		fake.list = append(fake.list, it)
	}
	ifs := []NetIface{NewNetIface("wg0", "WireGuard Tunnel", 53, testkit.Pfx("127.0.0.2/32")), NewNetIface("Ethernet", "Kartu uji", 6, testkit.Pfx("127.0.0.3/32"), testkit.Pfx("2001:db8:1::5/64"))}
	var client, host *webrtc.PeerConnection
	gate := NewVPNGate("uji", ifs, true,
		func(c webrtc.ICECandidateInit) { client.AddICECandidate(c) },
		func(c webrtc.ICECandidateInit) { host.AddICECandidate(c) },
		func() bool { return true })
	gate.base = func() (transport.Net, error) { return fake, nil }
	mk := func(se webrtc.SettingEngine) *webrtc.PeerConnection {
		se.SetIncludeLoopbackCandidate(true)
		se.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
		pc, err := webrtc.NewAPI(webrtc.WithSettingEngine(se)).NewPeerConnection(webrtc.Configuration{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { pc.Close() })
		return pc
	}
	se, custom := gate.Settings()
	if !custom {
		t.Fatal("sesi ini harus memakai setelan ICE sendiri")
	}
	host = mk(se)
	conn, err := net.ListenPacket("udp4", "127.0.0.4:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	var cse webrtc.SettingEngine
	cse.SetICEUDPMux(webrtc.NewICEUDPMux(nil, conn))
	client = mk(cse)

	up := make(chan struct{}, 4)
	host.OnICEConnectionStateChange(func(s webrtc.ICEConnectionState) {
		if s == webrtc.ICEConnectionStateConnected {
			up <- struct{}{}
		}
	})
	if _, err := host.CreateDataChannel("ctrl", nil); err != nil {
		t.Fatal(err)
	}
	offer, err := host.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	hostCands := gatherCands(t, host, func() error { return host.SetLocalDescription(offer) })
	if len(hostCands) != 1 || hostCands[0].Address != "127.0.0.3" {
		t.Fatalf("kandidat PC ini: %v, harusnya kabel (127.0.0.3) saja: soket kartu VPN tidak dibuka selama kabelnya tersambung", hostCands)
	}
	if err := client.SetRemoteDescription(offer); err != nil {
		t.Fatal(err)
	}
	answer, err := client.CreateAnswer(nil)
	if err != nil {
		t.Fatal(err)
	}
	clientCands := gatherCands(t, client, func() error { return client.SetLocalDescription(answer) })
	if err := host.SetRemoteDescription(answer); err != nil {
		t.Fatal(err)
	}
	for _, c := range hostCands {
		gate.LocalCand(c.Typ.String(), c.Address, c.ToJSON())
	}
	for _, c := range clientCands {
		gate.RemoteCand(c.ToJSON())
	}
	select {
	case <-up:
	case <-time.After(15 * time.Second):
		t.Fatal("tidak tersambung")
	}
	pair, err := host.SCTP().Transport().ICETransport().GetSelectedCandidatePair()
	if err != nil || pair == nil {
		t.Fatal("pasangan terpilih tidak terbaca: ", err)
	}
	return LocalVPN(pair.Local.Address, ifs)
}

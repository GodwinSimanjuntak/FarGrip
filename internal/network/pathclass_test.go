package network

import (
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"

	"fargrip/internal/testkit"

	"github.com/pion/webrtc/v4"
)

// Kartu PC uji: kabel ke router, Tailscale, dan ZeroTier, seperti di PC pemilik.
func testIfaces() []NetIface {
	return []NetIface{
		NewNetIface("Ethernet", "Realtek PCIe GbE Family Controller", 6, testkit.Pfx("192.168.1.5/24"), testkit.Pfx("2001:db8:1::5/64"), testkit.Pfx("fe80::5/64")),
		NewNetIface("Tailscale", "Tailscale Tunnel", 53, testkit.Pfx("100.101.1.2/32"), testkit.Pfx("fd7a:115c:a1e0::2/128"), testkit.Pfx("fe80::7/64")),
		NewNetIface("ZeroTier One [8056c2e21c000001]", "ZeroTier Virtual Port", 6, testkit.Pfx("10.147.17.5/24")),
	}
}

// Alamat srflx milik router atau server VPN, jadi jalurnya dinilai dari kartu yang menemukannya. Yang lewat kabel tetap ditulis dengan
// alamat publiknya.
func TestLocalEnd(t *testing.T) {
	const host, srflx, relay = webrtc.ICECandidateTypeHost, webrtc.ICECandidateTypeSrflx, webrtc.ICECandidateTypeRelay
	for _, c := range []struct {
		typ              webrtc.ICECandidateType
		addr, base, want string
		cls              pathClass
		via              string
	}{
		{srflx, "36.80.1.2", "192.168.1.5", "36.80.1.2", PathP2P, ""},
		{srflx, "198.51.100.77", "10.147.17.5", "10.147.17.5", pathVPN, "ZeroTier"},
		{srflx, "36.80.1.2", "0.0.0.0", "36.80.1.2", PathP2P, ""},
		{srflx, "36.80.1.2", "", "36.80.1.2", PathP2P, ""},
		{host, "192.168.1.5", "", "192.168.1.5", PathP2P, "Ethernet"},
		{host, "100.101.1.2", "", "100.101.1.2", pathVPN, "Tailscale"},
		{relay, "203.0.113.5", "10.147.17.5", "10.147.17.5", PathRelay, ""},
	} {
		l := LocalEnd(&webrtc.ICECandidate{Typ: c.typ, Address: c.addr, RelatedAddress: c.base}, testIfaces())
		if l.Addr != c.want || l.Typ != c.typ.String() {
			t.Errorf("%v %s lewat %q: ditulis %v, harusnya %s", c.typ, c.addr, c.base, l, c.want)
		}
		if cls, via, _ := classifyPair(l, CandInfo{"srflx", "140.213.1.2"}, testIfaces()); cls != c.cls || via != c.via {
			t.Errorf("%v %s lewat %q: jalur %s (%s), harusnya %s (%s)", c.typ, c.addr, c.base, cls.Label(), via, c.cls.Label(), c.via)
		}
	}
}

func TestVPNRange(t *testing.T) {
	for a, want := range map[string]string{
		"100.64.0.1": "Tailscale", "100.127.255.254": "Tailscale", "fd7a:115c:a1e0::1": "Tailscale", "::ffff:100.100.1.1": "Tailscale",
		"100.63.255.255": "", "100.128.0.1": "", "fd00::1": "", "192.168.1.1": "", "10.147.17.5": "",
	} {
		if got := vpnRange(netip.MustParseAddr(a), testIfaces()); got != want {
			t.Errorf("vpnRange(%s) = %q, harusnya %q", a, got, want)
		}
	}
}

// Jaringan pribadi ditulis dengan namanya di log dan di layar, dan hanya VPN sungguhan yang disebut VPN. Kedua daftarnya harus sama.
func TestPrivateNetNames(t *testing.T) {
	for _, c := range []struct {
		cls       pathClass
		via, want string
	}{{pathVPN, "Tailscale", "Tailscale"}, {pathVPN, "ZeroTier", "ZeroTier"}, {pathVPN, "Proton VPN", "VPN (Proton VPN)"}, {pathVPN, "VPN", "VPN (VPN)"},
		{PathLAN, "Ethernet", "LAN (Ethernet)"}, {PathP2P, "", "P2P"}, {PathP2P, "Tailscale", "P2P (Tailscale)"}} {
		if got := pathName(c.cls, c.via); got != c.want {
			t.Errorf("%v lewat %q disebut %q, harusnya %q", c.cls, c.via, got, c.want)
		}
	}
	js, err := testkit.ReadRepo("web/app.js")
	if err != nil {
		t.Fatal(err)
	}
	if want := "const PRIVATE_NETS = ['" + strings.Join(privateNets, "', '") + "'];"; !strings.Contains(string(js), want) {
		t.Errorf("web/app.js tidak memuat daftar yang sama: %s", want)
	}
	for _, w := range vpnWords[:len(privateNets)] {
		if !slices.Contains(privateNets, w.name) {
			t.Errorf("%s ada di bagian jaringan pribadi, tetapi tidak di privateNets", w.name)
		}
	}
}

func TestVPNAdapter(t *testing.T) {
	for _, c := range []struct {
		name, desc string
		typ        uint32
		want       string
	}{
		{"Tailscale", "Tailscale Tunnel", 53, "Tailscale"},
		{"ZeroTier One [8056c2e21c000001]", "ZeroTier Virtual Port", 6, "ZeroTier"},
		{"wg0", "WireGuard Tunnel", 53, "WireGuard"},
		{"Ethernet 3", "TAP-Windows Adapter V9", 6, "OpenVPN"},
		{"NordLynx", "NordLynx Tunnel", 53, "NordVPN"},
		{"Ethernet 7", "TAP-NordVPN Windows Adapter V9", 6, "NordVPN"},
		{"ProtonVPN", "ProtonVPN Tunnel", 53, "Proton VPN"},
		{"ProtonVPN TUN", "WireGuard Tunnel", 53, "Proton VPN"},
		{"Local Area Connection", "ExpressVPN TUN Driver", 6, "ExpressVPN"},
		{"SurfsharkWireGuard", "WireGuard Tunnel", 53, "Surfshark"},
		{"CloudflareWARP", "Cloudflare WARP Interface Tunnel", 53, "Cloudflare WARP"},
		{"Ethernet 4", "Fortinet SSL VPN Virtual Ethernet Adapter", 6, "Fortinet"},
		{"Ethernet 5", "Cisco AnyConnect Secure Mobility Client Virtual Miniport Adapter", 6, "AnyConnect"},
		{"Ethernet 6", "PANGP Virtual Ethernet Adapter Secure", 6, "GlobalProtect"},
		{"Kantor", "SoftEther: VPN Client Adapter", 6, "VPN"},
		{"X", "Unknown", 131, "VPN"},
		{"X", "Unknown", 53, "VPN"},
		{"vEthernet (External)", "Hyper-V Virtual Ethernet Adapter", 6, ""},
		{"VMware Network Adapter VMnet8", "VMware Virtual Ethernet Adapter for VMnet8", 6, ""},
		{"Ethernet", "Realtek PCIe GbE Family Controller", 6, ""},
		{"Wi-Fi", "Intel(R) Wi-Fi 6 AX201 160MHz", 71, ""},
		{"Network Bridge", "Microsoft Network Adapter Multiplexor Driver", 53, ""},
	} {
		if got, _ := vpnAdapter(c.name, c.desc, c.typ, false); got != c.want {
			t.Errorf("vpnAdapter(%q, %q, %d) = %q, harusnya %q", c.name, c.desc, c.typ, got, c.want)
		}
	}
	if n := NewNetIface("Kabel 2", "Kartu tak dikenal", 53, testkit.Pfx("100.90.1.2/32")); n.VPN != "Tailscale" {
		t.Errorf("kartu Tailscale yang diganti namanya tidak dikenali dari alamatnya: %+v", n)
	}
	// VPN bawaan Windows = kartu PPP dengan nama buatan pengguna; dial-up PPPoE bukan VPN
	for a, want := range map[string]string{"10.20.0.7/32": "VPN", "36.86.1.2/32": ""} {
		if n := NewNetIface("Kantor", "Kantor", 23, testkit.Pfx(a)); n.VPN != want {
			t.Errorf("kartu PPP %s: %q, harusnya %q", a, n.VPN, want)
		}
	}
	want := "Ethernet 192.168.1.5/24 2001:db8:1::5/64 fe80::5/64 fisik; Tailscale 100.101.1.2/32"
	if got := IfaceTable(testIfaces()); !strings.HasPrefix(got, want) || !strings.HasSuffix(got, "10.147.17.5/24 jaringan pribadi (ZeroTier)") {
		t.Errorf("daftar kartu di log: %s", got)
	}
}

// Kartu yang mereknya tidak dikenal: jenis perangkatnya dan jenis koneksinya menurut Windows yang menentukan.
func TestUnknownCards(t *testing.T) {
	for _, c := range []struct {
		n    NetIface
		want string
	}{
		{NetIface{Name: "Ethernet 3", Desc: "Sophos TAP Adapter", IfType: 6}, "VPN"},
		{NetIface{Name: "Ethernet 3", Desc: "TAP-Win32 Adapter V9", IfType: 6}, "OpenVPN"},
		{NetIface{Name: "Ethernet 3", Desc: "Merek Baru TAP Virtual Adapter", IfType: 6}, "VPN"},
		{NetIface{Name: "Ethernet 3", Desc: "Citrix Virtual Adapter", IfType: 6}, "VPN"},
		{NetIface{Name: "Ethernet", Desc: "Citrix PV Network Adapter #0", IfType: 6}, ""}, // kartu LAN biasa di VM Citrix Hypervisor
		{NetIface{Name: "Ethernet 3", Desc: "Zscaler Network Adapter 1.0.2.0", IfType: 6}, "VPN"},
		{NetIface{Name: "Ethernet 3", Desc: "Kerio Virtual Network Adapter", IfType: 6}, "VPN"},
		{NetIface{Name: "Ethernet 3", Desc: "Merek Tak Dikenal", IfType: 6, Soft: true}, "VPN"},
		{NetIface{Name: "Ethernet", Desc: "Realtek PCIe GbE Family Controller", IfType: 6}, ""},
		// kartu buatan yang membawa alamat LAN asli
		{NetIface{Name: "vEthernet (Luar)", Desc: "Hyper-V Virtual Ethernet Adapter", IfType: 6, Soft: true}, ""},
		{NetIface{Name: "VMware Network Adapter VMnet8", Desc: "VMware Virtual Ethernet Adapter for VMnet8", IfType: 6, Soft: true}, ""},
		{NetIface{Name: "Network Bridge", Desc: "Microsoft Network Adapter Multiplexor Driver", IfType: 6, Soft: true}, ""},
		{NetIface{Name: "Network Bridge", Desc: "MAC Bridge Miniport", IfType: 6, Soft: true}, ""},
		{NetIface{Name: "Kantor", Desc: "Intel(R) Ethernet Connection I217-LM - VLAN : VLAN10", IfType: 6, Soft: true}, ""},
		{NetIface{Name: "Kantor", Desc: "TEAM : Tim #0", IfType: 6, Soft: true}, ""},
		{NetIface{Name: "Hotspot", Desc: "Microsoft Wi-Fi Direct Virtual Adapter", IfType: 71, Soft: true}, ""},
		{NetIface{Name: "Bluetooth", Desc: "Bluetooth Device (Personal Area Network)", IfType: 6, Soft: true}, ""},
		{NetIface{Name: "Rapat", Desc: "TeamViewer VPN Adapter", IfType: 6, Soft: true}, "VPN"},
		// alamat operator (CGNAT) bukan Tailscale
		{NetIface{Name: "Ethernet", Desc: "Realtek PCIe GbE Family Controller", IfType: 6, Prefixes: []netip.Prefix{testkit.Pfx("100.72.1.2/24")}}, ""},
		{NetIface{Name: "Wi-Fi", Desc: "Kartu Wi-Fi", IfType: 71, Prefixes: []netip.Prefix{testkit.Pfx("100.72.1.2/24")}}, ""},
		{NetIface{Name: "Cellular", Desc: "Modem LTE", IfType: 243, Prefixes: []netip.Prefix{testkit.Pfx("100.72.1.2/32")}}, ""},
		{NetIface{Name: "Rumah", Desc: "Rumah", IfType: 23, Prefixes: []netip.Prefix{testkit.Pfx("100.72.1.2/32")}}, ""},
		{NetIface{Name: "Rumah", Desc: "Rumah", IfType: 23, Dial: "pppoe", Prefixes: []netip.Prefix{testkit.Pfx("10.20.0.7/32")}}, ""},
		{NetIface{Name: "VPN lama", Desc: "VPN lama", IfType: 23, Dial: "pppoe", Prefixes: []netip.Prefix{testkit.Pfx("36.86.1.2/32")}}, ""},
		{NetIface{Name: "Kantor", Desc: "Kantor", IfType: 23, Dial: "vpn", Prefixes: []netip.Prefix{testkit.Pfx("100.72.1.2/32")}}, "VPN"},
		{NetIface{Name: "Kantor", Desc: "Kantor", IfType: 23, Dial: "vpn", Prefixes: []netip.Prefix{testkit.Pfx("36.86.1.2/32")}}, "VPN"},
		// Tailscale yang diganti namanya, juga yang hanya punya IPv6
		{NetIface{Name: "Rumah", Desc: "Terowongan", IfType: 53, Prefixes: []netip.Prefix{testkit.Pfx("100.90.1.2/32")}}, "Tailscale"},
		{NetIface{Name: "Rumah", Desc: "Terowongan", IfType: 53, Prefixes: []netip.Prefix{testkit.Pfx("fd7a:115c:a1e0::2/128")}}, "Tailscale"},
		{NetIface{Name: "wt0", Desc: "NetBird Tunnel", IfType: 53, Prefixes: []netip.Prefix{testkit.Pfx("100.90.1.2/16")}}, "NetBird"},
	} {
		if got := c.n.identify().VPN; got != c.want {
			t.Errorf("%+v: %q, harusnya %q", c.n, got, c.want)
		}
	}
	for inst, want := range map[string]bool{`ROOT\NET\0000`: true, `swd\wintun\{1}`: true, `PCI\VEN_8086&DEV_15BC\3&1`: false, `USB\VID_0BDA&PID_8153\1`: false, `VMBUS\{1}`: false, "": false} {
		if SoftInst(inst) != want {
			t.Errorf("%s: buatan perangkat lunak = %v", inst, !want)
		}
	}
}

// Alamat 100.64.0.0/10 lawan hanya berarti Tailscale bila PC ini sendiri ada di VPN seperti itu.
func TestCarrierPath(t *testing.T) {
	carrier := []NetIface{NewNetIface("Cellular", "Modem LTE", 243, testkit.Pfx("100.72.1.2/30"))}
	both := append(testIfaces(), carrier...)
	for _, c := range []struct {
		la, ra string
		ifs    []NetIface
		want   pathClass
	}{
		{"100.72.1.2", "100.90.1.2", carrier, PathP2P}, // dua pelanggan satu operator
		{"100.72.1.2", "36.86.1.2", carrier, PathP2P},  //
		{"100.72.1.2", "100.90.1.2", both, PathP2P},    // juga selagi Tailscale menyala
		{"100.101.1.2", "100.90.1.2", both, pathVPN},   //
		{"192.168.1.5", "100.90.1.2", both, pathVPN},   // subnet router
		{"100.90.0.5", "100.90.1.2", []NetIface{NewNetIface("wt0", "NetBird Tunnel", 53, testkit.Pfx("100.90.0.5/16"))}, pathVPN}, // VPN lain di rentang itu
	} {
		if cls, via, _ := classifyPair(CandInfo{"host", c.la}, CandInfo{"prflx", c.ra}, c.ifs); cls != c.want {
			t.Errorf("%s ↔ %s: %s via %q, harusnya %s", c.la, c.ra, cls, via, c.want)
		}
	}
	if remoteVPN("100.90.1.2", carrier) != "" || viaTunnel("100.90.1.2", carrier) || remoteVPN("100.72.1.1", both) != "" {
		t.Error("alamat operator ditahan seperti alamat VPN")
	}
	if remoteVPN("100.90.1.2", both) != "Tailscale" {
		t.Error("alamat Tailscale tidak dikenali")
	}
}

func TestClassifyPair(t *testing.T) {
	ifs := testIfaces()
	for _, c := range []struct {
		lt, la, rt, ra string
		want           pathClass
		via            string
		onLink         bool
	}{
		{"host", "192.168.1.5", "prflx", "192.168.1.9", PathLAN, "Ethernet", true},              // mDNS diblokir
		{"host", "192.168.1.5", "host", "0f1e2d3c-uji.local", PathLAN, "Ethernet", true},        // mDNS terjawab (dulu P2P)
		{"host", "fe80::5", "prflx", "fe80::9%12", PathLAN, "Ethernet", true},                   //
		{"host", "2001:db8:1::5", "host", "2001:db8:1::9", PathLAN, "Ethernet", true},           // IPv6 global di router yang sama (dulu P2P)
		{"host", "2001:db8:1::5", "host", "2001:db8:2::9", PathP2P, "Ethernet", false},          // IPv6 global beda rumah
		{"host", "192.168.1.5", "prflx", "192.168.7.9", PathLAN, "Ethernet", false},             // di balik router lain
		{"host", "192.168.1.5", "host", "8.8.8.8", PathP2P, "Ethernet", false},                  //
		{"host", "192.168.1.5", "srflx", "36.86.1.2", PathP2P, "Ethernet", false},               //
		{"srflx", "36.86.1.5", "prflx", "192.168.1.9", PathP2P, "", false},                      //
		{"host", "100.101.1.2", "prflx", "100.90.1.2", pathVPN, "Tailscale", false},             //
		{"host", "fd7a:115c:a1e0::2", "host", "fd7a:115c:a1e0::9", pathVPN, "Tailscale", false}, // dulu LAN
		{"host", "10.147.17.5", "prflx", "10.147.17.9", pathVPN, "ZeroTier", false},             // dulu LAN, juga beda kota
		{"host", "10.147.17.5", "host", "0f1e2d3c-uji.local", pathVPN, "ZeroTier", false},       // mDNS lewat ZeroTier
		{"host", "192.168.1.5", "prflx", "100.90.1.2", pathVPN, "Tailscale", false},             // subnet router
		{"relay", "203.0.113.5", "host", "192.168.1.9", PathRelay, "", false},                   //
		{"host", "192.168.1.5", "relay", "203.0.113.5", PathRelay, "", false},                   //
		{"host", "", "host", "", PathP2P, "", false},                                            //
	} {
		cls, via, on := classifyPair(CandInfo{c.lt, c.la}, CandInfo{c.rt, c.ra}, ifs)
		if cls != c.want || (via != c.via && !strings.HasPrefix(via, c.via+" ")) || on != c.onLink {
			t.Errorf("%s %s ↔ %s %s: %s via %q onLink=%v, harusnya %s via %q onLink=%v", c.lt, c.la, c.rt, c.ra, cls, via, on, c.want, c.via, c.onLink)
		}
	}
	// daftar kartu tidak terbaca: rentang dan alamat saja, seperti versi lama
	if cls, _, on := classifyPair(CandInfo{"host", "192.168.1.5"}, CandInfo{"prflx", "192.168.1.9"}, nil); cls != PathLAN || !on {
		t.Errorf("tanpa daftar kartu: %s %v", cls, on)
	}
	if cls, _, _ := classifyPair(CandInfo{"host", "100.101.1.2"}, CandInfo{"prflx", "100.90.1.2"}, nil); cls != pathVPN {
		t.Errorf("tanpa daftar kartu, Tailscale: %s", cls)
	}
}

// Jalur lewat relay, di sisi mana pun, membatasi bitrate mode Otomatis di relayCeil (FlowLevels). Jalur lain, dan yang belum diketahui, tidak.
func TestPathRelay(t *testing.T) {
	var p PathState
	if p.Relay() {
		t.Error("jalur yang belum diketahui dianggap relay")
	}
	for _, x := range []struct {
		l, r CandInfo
		want bool
	}{
		{CandInfo{"relay", "203.0.113.5"}, CandInfo{"host", "192.168.1.9"}, true},
		{CandInfo{"host", "192.168.1.5"}, CandInfo{"prflx", "192.168.1.9"}, false},
		{CandInfo{"host", "192.168.1.5"}, CandInfo{"relay", "203.0.113.5"}, true},
		{CandInfo{"host", "192.168.1.5"}, CandInfo{"srflx", "36.86.1.2"}, false},
	} {
		if p.Set(x.l, x.r, testIfaces, 0); p.Relay() != x.want {
			t.Errorf("%v ↔ %v: relay %v, harusnya %v", x.l, x.r, p.Relay(), x.want)
		}
	}
}

func TestParseCand(t *testing.T) {
	for line, want := range map[string]CandInfo{
		"candidate:1 1 udp 2130706431 100.90.1.2 50000 typ host":                                  {"host", "100.90.1.2"},
		"candidate:1 1 udp 2130706431 fd7a:115c:a1e0::9 50000 typ host generation 0":              {"host", "fd7a:115c:a1e0::9"},
		"candidate:1 1 udp 2113937151 0f1e2d3c-uji.local 50000 typ host":                          {"host", "0f1e2d3c-uji.local"},
		"candidate:1 1 udp 1677729535 36.86.1.2 50000 typ srflx raddr 0.0.0.0 rport 0 network-id": {"srflx", "36.86.1.2"},
		"candidate:1 1 udp": {}, "": {}, "a b c d e f g h": {},
	} {
		if got := ParseCand(line); got != want {
			t.Errorf("parseCand(%q) = %+v", line, got)
		}
	}
}

// judgeRun menjalankan PathState tiap detik dan mengembalikan detik ke berapa saja perlakuannya berganti.
func judgeRun(p *PathState, start time.Time, from, to int, rtt time.Duration, loss float64) (at []int) {
	for i := from; i < to; i++ {
		if p.Observe(start.Add(time.Duration(i)*time.Second), rtt, loss, false) {
			at = append(at, i)
		}
	}
	return at
}

func TestPathJudge(t *testing.T) {
	const ms = time.Millisecond
	start := time.Unix(1000, 0)
	state := func(lt, la, rt, ra string, rtt time.Duration) *PathState {
		p := &PathState{}
		p.Set(CandInfo{lt, la}, CandInfo{rt, ra}, testIfaces, rtt)
		return p
	}
	lan := func() *PathState { return state("host", "192.168.1.5", "prflx", "192.168.1.9", 1*ms) }
	ts := func(rtt time.Duration) *PathState { return state("host", "100.101.1.2", "prflx", "100.90.1.2", rtt) }

	if p := lan(); !p.Near() || len(judgeRun(p, start, 0, 60, 1*ms, 0)) != 0 || !p.Near() {
		t.Error("LAN 1 ms harus mendapat perlakuan LAN sejak awal tanpa perubahan")
	}
	if p := ts(1 * ms); p.Near() {
		t.Error("VPN: perlakuan LAN sebelum ada bukti")
	} else if at := judgeRun(p, start, 0, 60, 1*ms, 0); len(at) != 1 || at[0] != 3 || p.class() != pathVPN {
		t.Errorf("Tailscale langsung 1 ms: berganti di detik %v (label %s), harusnya sekali di detik 3 dengan label VPN", at, p.class().Label())
	}
	if p := ts(35 * ms); len(judgeRun(p, start, 0, 60, 35*ms, 0)) != 0 || p.Near() {
		t.Error("Tailscale lewat DERP 35 ms tidak boleh mendapat perlakuan LAN")
	}
	// DERP dulu, lalu langsung: RTT yang turun belakangan ikut dinilai (dulu sekali saja saat tersambung)
	p := ts(40 * ms)
	judgeRun(p, start, 0, 8, 40*ms, 0)
	if at := judgeRun(p, start, 8, 60, 1*ms, 0); len(at) != 1 || at[0] < 11 || at[0] > 14 {
		t.Errorf("RTT turun di detik 8: berganti di %v, harusnya sekali sekitar detik 13", at)
	}
	// lonjakan sesaat tidak mengubah apa pun; RTT tinggi yang bertahan menghentikannya sekali, setelah 10 detik
	p = lan()
	judgeRun(p, start, 0, 10, 1*ms, 0)
	if at := judgeRun(p, start, 10, 11, 60*ms, 0); len(at) != 0 {
		t.Error("satu lonjakan RTT menghentikan perlakuan LAN")
	}
	judgeRun(p, start, 11, 20, 1*ms, 0)
	if at := judgeRun(p, start, 20, 60, 30*ms, 0); len(at) != 1 || at[0] < 30 || at[0] > 34 {
		t.Errorf("RTT 30 ms sejak detik 20: berganti di %v, harusnya sekali setelah 10 detik", at)
	}
	if p.class() != PathLAN {
		t.Error("label LAN di jaringan yang sama tidak bergantung pada perlakuannya")
	}
	// di antara kedua batas tidak ada yang berubah
	p = lan()
	if at := judgeRun(p, start, 0, 60, 20*ms, 0.02); len(at) != 0 || !p.Near() {
		t.Errorf("RTT 20 ms dan hilang 2%% menghentikan perlakuan LAN: %v", at)
	}
	// paket hilang: berhenti setelah 10 detik, dan tidak bolak-balik tiap beberapa detik setelahnya
	p = lan()
	if at := judgeRun(p, start, 0, 12, 1*ms, 0.04); len(at) != 1 || at[0] != 10 {
		t.Errorf("hilang 4%%: berganti di %v, harusnya detik 10", at)
	}
	if at := judgeRun(p, start, 12, 200, 1*ms, 0); len(at) != 1 || at[0] != 72 {
		t.Errorf("setelah bersih lagi: berganti di %v, harusnya detik 72", at)
	}
	// RTT 40 ms selagi bitrate masih bisa diturunkan: bitrate dulu, 10 detiknya baru dihitung setelah itu
	p = lan()
	for i := 0; i < 30; i++ {
		if p.Observe(start.Add(time.Duration(i)*time.Second), 40*ms, 0, true) || !p.CtlFull(0, true) {
			t.Fatalf("detik %d: perlakuan berhenti sebelum bitrate diturunkan, atau rateCtl tidak diberi tahu", i)
		}
	}
	if at := judgeRun(p, start, 30, 60, 40*ms, 0); len(at) != 1 || at[0] != 40 || p.CtlFull(0, true) {
		t.Errorf("RTT tetap 40 ms setelah bitrate terendah: berganti di %v, harusnya detik 40", at)
	}
	// kembali setelah satu menit bersih; yang langsung gagal lagi menunggu 10 menit
	if at := judgeRun(p, start, 60, 130, 1*ms, 0); len(at) != 1 || at[0] < 120 || at[0] > 124 {
		t.Errorf("bersih sejak detik 60: berganti di %v, harusnya sekitar detik 122", at)
	}
	if at := judgeRun(p, start, 130, 144, 40*ms, 0); len(at) != 1 {
		t.Errorf("gagal lagi: berganti di %v", at)
	}
	if at := judgeRun(p, start, 144, 900, 1*ms, 0); len(at) != 1 || at[0] < 735 || at[0] > 750 {
		t.Errorf("setelah langsung gagal lagi: berganti di %v, harusnya sekitar detik 742", at)
	}
	// belum ada ukuran sama sekali: perlakuan awal berlaku
	for _, p := range []*PathState{state("host", "192.168.1.5", "host", "uji.local", 0), ts(0)} {
		was := p.Near()
		if at := judgeRun(p, start, 0, 30, 0, 0); len(at) != 0 || p.Near() != was || was != (p.Cls == PathLAN) {
			t.Errorf("%s tanpa ukuran RTT: %v near=%v", p.Cls.Label(), at, p.Near())
		}
	}
	// alamat privat di balik router lain: LAN hanya bila secepat LAN
	p = state("host", "192.168.1.5", "prflx", "192.168.7.9", 47*ms)
	if judgeRun(p, start, 0, 30, 47*ms, 0); p.Near() || p.class() != PathP2P {
		t.Errorf("kantor lain lewat VPN router 47 ms: %s", p)
	}
	if judgeRun(p, start, 30, 60, 2*ms, 0); !p.Near() || p.class() != PathLAN {
		t.Errorf("VLAN lain 2 ms: %s", p)
	}
	// relay tidak pernah mendapat perlakuan LAN, juga saat pasangannya berganti dari LAN
	p = lan()
	if !p.Set(CandInfo{"relay", "203.0.113.5"}, p.R, testIfaces, 1*ms) || p.Near() || len(judgeRun(p, start, 0, 30, 1*ms, 0)) != 0 {
		t.Errorf("relay 1 ms: %s", p)
	}
	// pasangan berganti di tengah sesi: label ikut, perlakuan yang berlaku diteruskan sampai ukuran barunya bicara
	p = lan()
	if p.Set(p.L, p.R, testIfaces, 1*ms) || !p.Set(CandInfo{"host", "100.101.1.2"}, CandInfo{"prflx", "100.90.1.2"}, testIfaces, 1*ms) ||
		p.class() != pathVPN || !p.Near() {
		t.Errorf("LAN lalu Tailscale: %s", p)
	}
}

func TestPathText(t *testing.T) {
	p := &PathState{}
	p.Set(CandInfo{"host", "100.101.1.2"}, CandInfo{"prflx", "100.90.1.2"}, testIfaces, time.Millisecond)
	judgeRun(p, time.Unix(1000, 0), 0, 5, time.Millisecond, 0)
	if want := "jalur Tailscale, perlakuan LAN: host 100.101.1.2 ↔ prflx 100.90.1.2, rtt 1ms"; p.String() != want {
		t.Errorf("baris log %q, harusnya %q", p, want)
	}
	m := p.NetMsg(map[string]any{"kbps": 30000})
	if m["t"] != "net" || m["kbps"] != 30000 || m["path"] != "vpn" || m["via"] != "Tailscale" || m["near"] != true || m["lan"] != true {
		t.Errorf("pesan net: %v", m)
	}
}

func TestPathLoss(t *testing.T) {
	if PathLoss(0.2, true, false) != 0 || PathLoss(0, false, true) < nearMaxLoss || PathLoss(0.05, false, true) != 0.05 || PathLoss(0.02, false, false) != 0.02 {
		t.Error("paket hilang untuk penilaian jalur salah")
	}
}

// Satu rombongan paket yang hilang tetap terbaca di hitungan 5 detik. Di jalur dekat yang bukan jaringan yang sama, itu tidak
// diteruskan ke RateCtl sesudah lewat; RTT yang tinggi dan kehilangan yang masih berlangsung diteruskan.
func TestCtlFull(t *testing.T) {
	vpn, _, lan := nearPaths()
	at := time.Unix(1000, 0)
	for _, p := range []*PathState{vpn, lan} {
		p.Observe(at, time.Millisecond, 0.05, true)
		if got, want := p.CtlFull(0, true), p == lan; got != want {
			t.Errorf("%s, rombongannya sudah lewat: %v, harusnya %v", p, got, want)
		}
		if !p.CtlFull(0.04, true) || p.CtlFull(0.04, false) {
			t.Errorf("%s, kehilangan yang masih berlangsung tidak diteruskan", p)
		}
		for i := 1; i <= 5; i++ {
			p.Observe(at.Add(time.Duration(i)*time.Second), 60*time.Millisecond, 0, true)
		}
		if !p.CtlFull(0, true) {
			t.Errorf("%s, RTT 60 ms tidak diteruskan", p)
		}
	}
}

// Patokan RTT diambil saat tersambung, dan dari awal lagi bila pasangan alamatnya berganti. Dengan perlakuan LAN hasilnya tidak
// dipakai (PathJudge punya batasnya sendiri), tetapi patokannya tetap diukur.
func TestQueueLoss(t *testing.T) {
	const ms = time.Millisecond
	p := &PathState{}
	p.Set(CandInfo{"srflx", "36.80.1.1"}, CandInfo{"srflx", "36.80.1.2"}, testIfaces, 30*ms)
	c := newRateCtl(AutoNetKbps, false, time.Unix(0, 0))
	last := func(rtt time.Duration, sent int) (full bool) {
		for i := 0; i < 3; i++ {
			_, full = p.QueueLoss(c, rtt, sent, 0)
		}
		return
	}
	if got := last(300*ms, 10000); !got {
		t.Errorf("antrean sejak detik pertama: %v", got)
	}
	if last(300*ms, 900) {
		t.Error("mengetik: kirimannya sudah di bawah batas bawah, tetapi antreannya disalahkan pada sesi ini")
	}
	p.Set(CandInfo{"relay", "203.0.113.5"}, CandInfo{"srflx", "36.80.1.2"}, testIfaces, 300*ms)
	if got := last(300*ms, 10000); got || p.queue.base != 300*ms {
		t.Errorf("pasangan alamat berganti: %v, patokan %v", got, p.queue.base)
	}
	vpn, _, _ := nearPaths()
	p = vpn
	if got := last(300*ms, 10000); got || p.queue.base != ms {
		t.Errorf("perlakuan LAN: %v, patokan %v", got, p.queue.base)
	}
}

// Perlakuan yang berganti: jalur yang memburuk tidak membuat bitrate melonjak, dan pilihan pengguna tidak diulang dari awal.
func TestRepath(t *testing.T) {
	now := time.Unix(0, 0)
	far := newRateCtl(AutoNetKbps, false, now)
	was := newRateCtl(AutoLANKbps, true, now)
	was.Cur = LanMinKbps
	if c := was.Repath(far); c != far || c.Cur != LanMinKbps {
		t.Errorf("LAN yang memburuk: %d kbps", c.Cur)
	}
	slow := NewSmoothCtl(SmoothKbps, now)
	slow.ceil, slow.ceilUntil, slow.ceilFor = 12000, now.Add(time.Minute), 2*rateCeilFor
	if c := slow.Repath(newRateCtl(AutoLANKbps, true, now)); c.Cur != LanMinKbps || c.Max != AutoLANKbps || c.Smooth ||
		c.ceil != 12000 || c.ceilUntil != slow.ceilUntil || c.ceilFor != slow.ceilFor {
		t.Errorf("VPN yang ternyata secepat LAN: %+v", c)
	}
	keep := NewSmoothCtl(SmoothKbps, now)
	keep.Cur = 3125
	if c := keep.Repath(NewSmoothCtl(SmoothKbps, now)); c != keep {
		t.Error("mode Mulus pilihan pengguna dimulai lagi dari awal")
	}
}

func TestDiscoveryVia(t *testing.T) {
	d := NewDiscovery("111222333", "PC-UJI", 8780)
	d.Ifaces = testIfaces
	for ip, want := range map[string]string{"192.168.1.9": "LAN", "100.90.1.2": "Tailscale", "10.147.17.9": "ZeroTier", "10.0.0.9": "LAN"} {
		if got := d.viaOf(net.ParseIP(ip)); got != want {
			t.Errorf("pengumuman dari %s ditulis %q, harusnya %q", ip, got, want)
		}
	}
	d.Ifaces = nil
	if got := d.viaOf(net.ParseIP("100.90.1.2")); got != "Tailscale" {
		t.Errorf("tanpa daftar kartu: %q", got)
	}
}

// PC yang terlihat lewat dua VPN tidak berganti-ganti tulisan, LAN tetap menang, dan urutan daftarnya tetap.
func TestDiscoveryTwoVPN(t *testing.T) {
	d := NewDiscovery("111222333", "PC-UJI", 8780)
	see := func(id, name, via string) { d.put(&Peer{ID: id, Name: name, Via: via}) }
	via := func(id string) string {
		if p := d.Lookup(id); p != nil {
			return p.Via
		}
		return ""
	}
	see("1", "B", "ZeroTier")
	if see("1", "B", "Tailscale"); via("1") != "ZeroTier" {
		t.Errorf("lewat dua VPN: berganti menjadi %s", via("1"))
	}
	if see("1", "B", "LAN"); via("1") != "LAN" {
		t.Errorf("LAN tidak menggantikan VPN: %s", via("1"))
	}
	if see("1", "B", "ZeroTier"); via("1") != "LAN" {
		t.Errorf("VPN menggantikan LAN: %s", via("1"))
	}
	d.peers["1"].Seen = time.Now().Add(-16 * time.Second)
	if see("1", "B", "Tailscale"); via("1") != "Tailscale" {
		t.Errorf("LAN yang sudah lama tidak terlihat: %s", via("1"))
	}
	see("2", "C", "ZeroTier")
	see("3", "A", "Tailscale")
	see("4", "D", "LAN")
	for i := 0; i < 50; i++ {
		got := ""
		for _, p := range d.List() {
			got += p.Name
		}
		if got != "DABC" {
			t.Fatalf("urutan daftar %s, harusnya DABC", got)
		}
	}
}

// Nama .local dipilih pengontrol, dan pion menerima byte apa pun di dalamnya selain spasi: nama itu tidak boleh membuat
// baris log palsu atau perintah terminal di fargrip.log.
func TestPathLogNoControlChars(t *testing.T) {
	const evil = "x\r\n2026/12/22\t10:00:00\u2028\u2029\u202epassword\x1b[2J\u009b31m\x00\x7f.local"
	p := &PathState{}
	p.Set(CandInfo{"host", "192.168.1.5"}, CandInfo{"host", evil}, testIfaces, time.Millisecond)
	const want = "jalur LAN (Ethernet), perlakuan LAN: host 192.168.1.5 ↔ host x2026/12/2210:00:00password[2J31m.local, rtt 1ms"
	if got := p.String(); got != want {
		t.Errorf("baris log %q, harusnya %q", got, want)
	}
	if m := fmt.Sprint(p.NetMsg(map[string]any{})); strings.ContainsFunc(m, unicode.IsControl) || strings.Contains(m, ".local") {
		t.Errorf("statistik untuk pengontrol: %q", m)
	}
	// nama kartu datang dari Windows atau perangkat lunak VPN
	if got := IfaceTable([]NetIface{{Name: "Kartu\n\x1b[1mpalsu"}}); strings.ContainsFunc(got, unicode.IsControl) {
		t.Errorf("daftar kartu: %q", got)
	}
}

// Jawaban yang datang dalam satu langkah jam Windows terukur 0: tetap ukuran, dan jalurnya mendapat perlakuan LAN.
func TestPairRTT(t *testing.T) {
	for _, c := range []struct {
		sec  float64
		resp uint64
		want time.Duration
	}{{0, 0, 0}, {0, 3, time.Microsecond}, {0.0005, 3, 500 * time.Microsecond}, {0.047, 1, 47 * time.Millisecond}} {
		if got := PairRTT(webrtc.ICECandidatePairStats{CurrentRoundTripTime: c.sec, ResponsesReceived: c.resp}); got != c.want {
			t.Errorf("RTT %v dtk dari %d jawaban: %v, harusnya %v", c.sec, c.resp, got, c.want)
		}
	}
	var p PathState
	p.Set(CandInfo{"host", "100.101.1.2"}, CandInfo{"host", "100.90.1.2"}, testIfaces, 0)
	rtt := PairRTT(webrtc.ICECandidatePairStats{ResponsesReceived: 1})
	if at := judgeRun(&p, time.Now(), 0, 30, rtt, 0); len(at) != 1 || !p.Near() {
		t.Errorf("jalur langsung yang RTT-nya terukur 0: berganti di %v, %s", at, &p)
	}
}

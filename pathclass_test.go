package main

import (
	"fmt"
	"net"
	"net/netip"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/pion/webrtc/v4"
)

func pfx(s string) netip.Prefix { return netip.MustParsePrefix(s) }

// Kartu PC uji: kabel ke router, Tailscale, dan ZeroTier, seperti di PC pemilik.
func testIfaces() []netIface {
	return []netIface{
		newNetIface("Ethernet", "Realtek PCIe GbE Family Controller", 6, pfx("192.168.1.5/24"), pfx("2001:db8:1::5/64"), pfx("fe80::5/64")),
		newNetIface("Tailscale", "Tailscale Tunnel", 53, pfx("100.101.1.2/32"), pfx("fd7a:115c:a1e0::2/128"), pfx("fe80::7/64")),
		newNetIface("ZeroTier One [8056c2e21c000001]", "ZeroTier Virtual Port", 6, pfx("10.147.17.5/24")),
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
		{srflx, "36.80.1.2", "192.168.1.5", "36.80.1.2", pathP2P, ""},
		{srflx, "198.51.100.77", "10.147.17.5", "10.147.17.5", pathVPN, "ZeroTier"},
		{srflx, "36.80.1.2", "0.0.0.0", "36.80.1.2", pathP2P, ""},
		{srflx, "36.80.1.2", "", "36.80.1.2", pathP2P, ""},
		{host, "192.168.1.5", "", "192.168.1.5", pathP2P, "Ethernet"},
		{host, "100.101.1.2", "", "100.101.1.2", pathVPN, "Tailscale"},
		{relay, "203.0.113.5", "10.147.17.5", "10.147.17.5", pathRelay, ""},
	} {
		l := localEnd(&webrtc.ICECandidate{Typ: c.typ, Address: c.addr, RelatedAddress: c.base}, testIfaces())
		if l.Addr != c.want || l.Typ != c.typ.String() {
			t.Errorf("%v %s lewat %q: ditulis %v, harusnya %s", c.typ, c.addr, c.base, l, c.want)
		}
		if cls, via, _ := classifyPair(l, candInfo{"srflx", "140.213.1.2"}, testIfaces()); cls != c.cls || via != c.via {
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
		{pathLAN, "Ethernet", "LAN (Ethernet)"}, {pathP2P, "", "P2P"}, {pathP2P, "Tailscale", "P2P (Tailscale)"}} {
		if got := pathName(c.cls, c.via); got != c.want {
			t.Errorf("%v lewat %q disebut %q, harusnya %q", c.cls, c.via, got, c.want)
		}
	}
	js, err := os.ReadFile("web/app.js")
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
	if n := newNetIface("Kabel 2", "Kartu tak dikenal", 53, pfx("100.90.1.2/32")); n.VPN != "Tailscale" {
		t.Errorf("kartu Tailscale yang diganti namanya tidak dikenali dari alamatnya: %+v", n)
	}
	// VPN bawaan Windows = kartu PPP dengan nama buatan pengguna; dial-up PPPoE bukan VPN
	for a, want := range map[string]string{"10.20.0.7/32": "VPN", "36.86.1.2/32": ""} {
		if n := newNetIface("Kantor", "Kantor", 23, pfx(a)); n.VPN != want {
			t.Errorf("kartu PPP %s: %q, harusnya %q", a, n.VPN, want)
		}
	}
	want := "Ethernet 192.168.1.5/24 2001:db8:1::5/64 fe80::5/64 fisik; Tailscale 100.101.1.2/32"
	if got := ifaceTable(testIfaces()); !strings.HasPrefix(got, want) || !strings.HasSuffix(got, "10.147.17.5/24 jaringan pribadi (ZeroTier)") {
		t.Errorf("daftar kartu di log: %s", got)
	}
}

// Kartu yang mereknya tidak dikenal: jenis perangkatnya dan jenis koneksinya menurut Windows yang menentukan.
func TestUnknownCards(t *testing.T) {
	for _, c := range []struct {
		n    netIface
		want string
	}{
		{netIface{Name: "Ethernet 3", Desc: "Sophos TAP Adapter", IfType: 6}, "VPN"},
		{netIface{Name: "Ethernet 3", Desc: "TAP-Win32 Adapter V9", IfType: 6}, "OpenVPN"},
		{netIface{Name: "Ethernet 3", Desc: "Merek Baru TAP Virtual Adapter", IfType: 6}, "VPN"},
		{netIface{Name: "Ethernet 3", Desc: "Citrix Virtual Adapter", IfType: 6}, "VPN"},
		{netIface{Name: "Ethernet", Desc: "Citrix PV Network Adapter #0", IfType: 6}, ""}, // kartu LAN biasa di VM Citrix Hypervisor
		{netIface{Name: "Ethernet 3", Desc: "Zscaler Network Adapter 1.0.2.0", IfType: 6}, "VPN"},
		{netIface{Name: "Ethernet 3", Desc: "Kerio Virtual Network Adapter", IfType: 6}, "VPN"},
		{netIface{Name: "Ethernet 3", Desc: "Merek Tak Dikenal", IfType: 6, Soft: true}, "VPN"},
		{netIface{Name: "Ethernet", Desc: "Realtek PCIe GbE Family Controller", IfType: 6}, ""},
		// kartu buatan yang membawa alamat LAN asli
		{netIface{Name: "vEthernet (Luar)", Desc: "Hyper-V Virtual Ethernet Adapter", IfType: 6, Soft: true}, ""},
		{netIface{Name: "VMware Network Adapter VMnet8", Desc: "VMware Virtual Ethernet Adapter for VMnet8", IfType: 6, Soft: true}, ""},
		{netIface{Name: "Network Bridge", Desc: "Microsoft Network Adapter Multiplexor Driver", IfType: 6, Soft: true}, ""},
		{netIface{Name: "Network Bridge", Desc: "MAC Bridge Miniport", IfType: 6, Soft: true}, ""},
		{netIface{Name: "Kantor", Desc: "Intel(R) Ethernet Connection I217-LM - VLAN : VLAN10", IfType: 6, Soft: true}, ""},
		{netIface{Name: "Kantor", Desc: "TEAM : Tim #0", IfType: 6, Soft: true}, ""},
		{netIface{Name: "Hotspot", Desc: "Microsoft Wi-Fi Direct Virtual Adapter", IfType: 71, Soft: true}, ""},
		{netIface{Name: "Bluetooth", Desc: "Bluetooth Device (Personal Area Network)", IfType: 6, Soft: true}, ""},
		{netIface{Name: "Rapat", Desc: "TeamViewer VPN Adapter", IfType: 6, Soft: true}, "VPN"},
		// alamat operator (CGNAT) bukan Tailscale
		{netIface{Name: "Ethernet", Desc: "Realtek PCIe GbE Family Controller", IfType: 6, Prefixes: []netip.Prefix{pfx("100.72.1.2/24")}}, ""},
		{netIface{Name: "Wi-Fi", Desc: "Kartu Wi-Fi", IfType: 71, Prefixes: []netip.Prefix{pfx("100.72.1.2/24")}}, ""},
		{netIface{Name: "Cellular", Desc: "Modem LTE", IfType: 243, Prefixes: []netip.Prefix{pfx("100.72.1.2/32")}}, ""},
		{netIface{Name: "Rumah", Desc: "Rumah", IfType: 23, Prefixes: []netip.Prefix{pfx("100.72.1.2/32")}}, ""},
		{netIface{Name: "Rumah", Desc: "Rumah", IfType: 23, Dial: "pppoe", Prefixes: []netip.Prefix{pfx("10.20.0.7/32")}}, ""},
		{netIface{Name: "VPN lama", Desc: "VPN lama", IfType: 23, Dial: "pppoe", Prefixes: []netip.Prefix{pfx("36.86.1.2/32")}}, ""},
		{netIface{Name: "Kantor", Desc: "Kantor", IfType: 23, Dial: "vpn", Prefixes: []netip.Prefix{pfx("100.72.1.2/32")}}, "VPN"},
		{netIface{Name: "Kantor", Desc: "Kantor", IfType: 23, Dial: "vpn", Prefixes: []netip.Prefix{pfx("36.86.1.2/32")}}, "VPN"},
		// Tailscale yang diganti namanya, juga yang hanya punya IPv6
		{netIface{Name: "Rumah", Desc: "Terowongan", IfType: 53, Prefixes: []netip.Prefix{pfx("100.90.1.2/32")}}, "Tailscale"},
		{netIface{Name: "Rumah", Desc: "Terowongan", IfType: 53, Prefixes: []netip.Prefix{pfx("fd7a:115c:a1e0::2/128")}}, "Tailscale"},
		{netIface{Name: "wt0", Desc: "NetBird Tunnel", IfType: 53, Prefixes: []netip.Prefix{pfx("100.90.1.2/16")}}, "NetBird"},
	} {
		if got := c.n.identify().VPN; got != c.want {
			t.Errorf("%+v: %q, harusnya %q", c.n, got, c.want)
		}
	}
	for inst, want := range map[string]bool{`ROOT\NET\0000`: true, `swd\wintun\{1}`: true, `PCI\VEN_8086&DEV_15BC\3&1`: false, `USB\VID_0BDA&PID_8153\1`: false, `VMBUS\{1}`: false, "": false} {
		if softInst(inst) != want {
			t.Errorf("%s: buatan perangkat lunak = %v", inst, !want)
		}
	}
}

// Alamat 100.64.0.0/10 lawan hanya berarti Tailscale bila PC ini sendiri ada di VPN seperti itu.
func TestCarrierPath(t *testing.T) {
	carrier := []netIface{newNetIface("Cellular", "Modem LTE", 243, pfx("100.72.1.2/30"))}
	both := append(testIfaces(), carrier...)
	for _, c := range []struct {
		la, ra string
		ifs    []netIface
		want   pathClass
	}{
		{"100.72.1.2", "100.90.1.2", carrier, pathP2P}, // dua pelanggan satu operator
		{"100.72.1.2", "36.86.1.2", carrier, pathP2P},  //
		{"100.72.1.2", "100.90.1.2", both, pathP2P},    // juga selagi Tailscale menyala
		{"100.101.1.2", "100.90.1.2", both, pathVPN},   //
		{"192.168.1.5", "100.90.1.2", both, pathVPN},   // subnet router
		{"100.90.0.5", "100.90.1.2", []netIface{newNetIface("wt0", "NetBird Tunnel", 53, pfx("100.90.0.5/16"))}, pathVPN}, // VPN lain di rentang itu
	} {
		if cls, via, _ := classifyPair(candInfo{"host", c.la}, candInfo{"prflx", c.ra}, c.ifs); cls != c.want {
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
		{"host", "192.168.1.5", "prflx", "192.168.1.9", pathLAN, "Ethernet", true},              // mDNS diblokir
		{"host", "192.168.1.5", "host", "0f1e2d3c-uji.local", pathLAN, "Ethernet", true},        // mDNS terjawab (dulu P2P)
		{"host", "fe80::5", "prflx", "fe80::9%12", pathLAN, "Ethernet", true},                   //
		{"host", "2001:db8:1::5", "host", "2001:db8:1::9", pathLAN, "Ethernet", true},           // IPv6 global di router yang sama (dulu P2P)
		{"host", "2001:db8:1::5", "host", "2001:db8:2::9", pathP2P, "Ethernet", false},          // IPv6 global beda rumah
		{"host", "192.168.1.5", "prflx", "192.168.7.9", pathLAN, "Ethernet", false},             // di balik router lain
		{"host", "192.168.1.5", "host", "8.8.8.8", pathP2P, "Ethernet", false},                  //
		{"host", "192.168.1.5", "srflx", "36.86.1.2", pathP2P, "Ethernet", false},               //
		{"srflx", "36.86.1.5", "prflx", "192.168.1.9", pathP2P, "", false},                      //
		{"host", "100.101.1.2", "prflx", "100.90.1.2", pathVPN, "Tailscale", false},             //
		{"host", "fd7a:115c:a1e0::2", "host", "fd7a:115c:a1e0::9", pathVPN, "Tailscale", false}, // dulu LAN
		{"host", "10.147.17.5", "prflx", "10.147.17.9", pathVPN, "ZeroTier", false},             // dulu LAN, juga beda kota
		{"host", "10.147.17.5", "host", "0f1e2d3c-uji.local", pathVPN, "ZeroTier", false},       // mDNS lewat ZeroTier
		{"host", "192.168.1.5", "prflx", "100.90.1.2", pathVPN, "Tailscale", false},             // subnet router
		{"relay", "203.0.113.5", "host", "192.168.1.9", pathRelay, "", false},                   //
		{"host", "192.168.1.5", "relay", "203.0.113.5", pathRelay, "", false},                   //
		{"host", "", "host", "", pathP2P, "", false},                                            //
	} {
		cls, via, on := classifyPair(candInfo{c.lt, c.la}, candInfo{c.rt, c.ra}, ifs)
		if cls != c.want || (via != c.via && !strings.HasPrefix(via, c.via+" ")) || on != c.onLink {
			t.Errorf("%s %s ↔ %s %s: %s via %q onLink=%v, harusnya %s via %q onLink=%v", c.lt, c.la, c.rt, c.ra, cls, via, on, c.want, c.via, c.onLink)
		}
	}
	// daftar kartu tidak terbaca: rentang dan alamat saja, seperti versi lama
	if cls, _, on := classifyPair(candInfo{"host", "192.168.1.5"}, candInfo{"prflx", "192.168.1.9"}, nil); cls != pathLAN || !on {
		t.Errorf("tanpa daftar kartu: %s %v", cls, on)
	}
	if cls, _, _ := classifyPair(candInfo{"host", "100.101.1.2"}, candInfo{"prflx", "100.90.1.2"}, nil); cls != pathVPN {
		t.Errorf("tanpa daftar kartu, Tailscale: %s", cls)
	}
}

// Jalur lewat relay, di sisi mana pun, membatasi bitrate mode Otomatis di relayCeil (flowLevels). Jalur lain, dan yang belum diketahui, tidak.
func TestPathRelay(t *testing.T) {
	var p pathState
	if p.relay() {
		t.Error("jalur yang belum diketahui dianggap relay")
	}
	for _, x := range []struct {
		l, r candInfo
		want bool
	}{
		{candInfo{"relay", "203.0.113.5"}, candInfo{"host", "192.168.1.9"}, true},
		{candInfo{"host", "192.168.1.5"}, candInfo{"prflx", "192.168.1.9"}, false},
		{candInfo{"host", "192.168.1.5"}, candInfo{"relay", "203.0.113.5"}, true},
		{candInfo{"host", "192.168.1.5"}, candInfo{"srflx", "36.86.1.2"}, false},
	} {
		if p.set(x.l, x.r, testIfaces, 0); p.relay() != x.want {
			t.Errorf("%v ↔ %v: relay %v, harusnya %v", x.l, x.r, p.relay(), x.want)
		}
	}
}

func TestParseCand(t *testing.T) {
	for line, want := range map[string]candInfo{
		"candidate:1 1 udp 2130706431 100.90.1.2 50000 typ host":                                  {"host", "100.90.1.2"},
		"candidate:1 1 udp 2130706431 fd7a:115c:a1e0::9 50000 typ host generation 0":              {"host", "fd7a:115c:a1e0::9"},
		"candidate:1 1 udp 2113937151 0f1e2d3c-uji.local 50000 typ host":                          {"host", "0f1e2d3c-uji.local"},
		"candidate:1 1 udp 1677729535 36.86.1.2 50000 typ srflx raddr 0.0.0.0 rport 0 network-id": {"srflx", "36.86.1.2"},
		"candidate:1 1 udp": {}, "": {}, "a b c d e f g h": {},
	} {
		if got := parseCand(line); got != want {
			t.Errorf("parseCand(%q) = %+v", line, got)
		}
	}
}

// judgeRun menjalankan pathState tiap detik dan mengembalikan detik ke berapa saja perlakuannya berganti.
func judgeRun(p *pathState, start time.Time, from, to int, rtt time.Duration, loss float64) (at []int) {
	for i := from; i < to; i++ {
		if p.observe(start.Add(time.Duration(i)*time.Second), rtt, loss, false) {
			at = append(at, i)
		}
	}
	return at
}

func TestPathJudge(t *testing.T) {
	const ms = time.Millisecond
	start := time.Unix(1000, 0)
	state := func(lt, la, rt, ra string, rtt time.Duration) *pathState {
		p := &pathState{}
		p.set(candInfo{lt, la}, candInfo{rt, ra}, testIfaces, rtt)
		return p
	}
	lan := func() *pathState { return state("host", "192.168.1.5", "prflx", "192.168.1.9", 1*ms) }
	ts := func(rtt time.Duration) *pathState { return state("host", "100.101.1.2", "prflx", "100.90.1.2", rtt) }

	if p := lan(); !p.near() || len(judgeRun(p, start, 0, 60, 1*ms, 0)) != 0 || !p.near() {
		t.Error("LAN 1 ms harus mendapat perlakuan LAN sejak awal tanpa perubahan")
	}
	if p := ts(1 * ms); p.near() {
		t.Error("VPN: perlakuan LAN sebelum ada bukti")
	} else if at := judgeRun(p, start, 0, 60, 1*ms, 0); len(at) != 1 || at[0] != 3 || p.class() != pathVPN {
		t.Errorf("Tailscale langsung 1 ms: berganti di detik %v (label %s), harusnya sekali di detik 3 dengan label VPN", at, p.class().Label())
	}
	if p := ts(35 * ms); len(judgeRun(p, start, 0, 60, 35*ms, 0)) != 0 || p.near() {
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
	if p.class() != pathLAN {
		t.Error("label LAN di jaringan yang sama tidak bergantung pada perlakuannya")
	}
	// di antara kedua batas tidak ada yang berubah
	p = lan()
	if at := judgeRun(p, start, 0, 60, 20*ms, 0.02); len(at) != 0 || !p.near() {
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
		if p.observe(start.Add(time.Duration(i)*time.Second), 40*ms, 0, true) || !p.ctlFull(0, true) {
			t.Fatalf("detik %d: perlakuan berhenti sebelum bitrate diturunkan, atau rateCtl tidak diberi tahu", i)
		}
	}
	if at := judgeRun(p, start, 30, 60, 40*ms, 0); len(at) != 1 || at[0] != 40 || p.ctlFull(0, true) {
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
	for _, p := range []*pathState{state("host", "192.168.1.5", "host", "uji.local", 0), ts(0)} {
		was := p.near()
		if at := judgeRun(p, start, 0, 30, 0, 0); len(at) != 0 || p.near() != was || was != (p.cls == pathLAN) {
			t.Errorf("%s tanpa ukuran RTT: %v near=%v", p.cls.Label(), at, p.near())
		}
	}
	// alamat privat di balik router lain: LAN hanya bila secepat LAN
	p = state("host", "192.168.1.5", "prflx", "192.168.7.9", 47*ms)
	if judgeRun(p, start, 0, 30, 47*ms, 0); p.near() || p.class() != pathP2P {
		t.Errorf("kantor lain lewat VPN router 47 ms: %s", p)
	}
	if judgeRun(p, start, 30, 60, 2*ms, 0); !p.near() || p.class() != pathLAN {
		t.Errorf("VLAN lain 2 ms: %s", p)
	}
	// relay tidak pernah mendapat perlakuan LAN, juga saat pasangannya berganti dari LAN
	p = lan()
	if !p.set(candInfo{"relay", "203.0.113.5"}, p.r, testIfaces, 1*ms) || p.near() || len(judgeRun(p, start, 0, 30, 1*ms, 0)) != 0 {
		t.Errorf("relay 1 ms: %s", p)
	}
	// pasangan berganti di tengah sesi: label ikut, perlakuan yang berlaku diteruskan sampai ukuran barunya bicara
	p = lan()
	if p.set(p.l, p.r, testIfaces, 1*ms) || !p.set(candInfo{"host", "100.101.1.2"}, candInfo{"prflx", "100.90.1.2"}, testIfaces, 1*ms) ||
		p.class() != pathVPN || !p.near() {
		t.Errorf("LAN lalu Tailscale: %s", p)
	}
}

func TestPathText(t *testing.T) {
	p := &pathState{}
	p.set(candInfo{"host", "100.101.1.2"}, candInfo{"prflx", "100.90.1.2"}, testIfaces, time.Millisecond)
	judgeRun(p, time.Unix(1000, 0), 0, 5, time.Millisecond, 0)
	if want := "jalur Tailscale, perlakuan LAN: host 100.101.1.2 ↔ prflx 100.90.1.2, rtt 1ms"; p.String() != want {
		t.Errorf("baris log %q, harusnya %q", p, want)
	}
	m := p.netMsg(map[string]any{"kbps": 30000})
	if m["t"] != "net" || m["kbps"] != 30000 || m["path"] != "vpn" || m["via"] != "Tailscale" || m["near"] != true || m["lan"] != true {
		t.Errorf("pesan net: %v", m)
	}
}

func TestPathLoss(t *testing.T) {
	if pathLoss(0.2, true, false) != 0 || pathLoss(0, false, true) < nearMaxLoss || pathLoss(0.05, false, true) != 0.05 || pathLoss(0.02, false, false) != 0.02 {
		t.Error("paket hilang untuk penilaian jalur salah")
	}
}

// Satu rombongan paket yang hilang tetap terbaca di hitungan 5 detik. Di jalur dekat yang bukan jaringan yang sama, itu tidak
// diteruskan ke rateCtl sesudah lewat; RTT yang tinggi dan kehilangan yang masih berlangsung diteruskan.
func TestCtlFull(t *testing.T) {
	vpn, _, lan := nearPaths()
	at := time.Unix(1000, 0)
	for _, p := range []*pathState{vpn, lan} {
		p.observe(at, time.Millisecond, 0.05, true)
		if got, want := p.ctlFull(0, true), p == lan; got != want {
			t.Errorf("%s, rombongannya sudah lewat: %v, harusnya %v", p, got, want)
		}
		if !p.ctlFull(0.04, true) || p.ctlFull(0.04, false) {
			t.Errorf("%s, kehilangan yang masih berlangsung tidak diteruskan", p)
		}
		for i := 1; i <= 5; i++ {
			p.observe(at.Add(time.Duration(i)*time.Second), 60*time.Millisecond, 0, true)
		}
		if !p.ctlFull(0, true) {
			t.Errorf("%s, RTT 60 ms tidak diteruskan", p)
		}
	}
}

// Patokan RTT diambil saat tersambung, dan dari awal lagi bila pasangan alamatnya berganti. Dengan perlakuan LAN hasilnya tidak
// dipakai (pathJudge punya batasnya sendiri), tetapi patokannya tetap diukur.
func TestQueueLoss(t *testing.T) {
	const ms = time.Millisecond
	p := &pathState{}
	p.set(candInfo{"srflx", "36.80.1.1"}, candInfo{"srflx", "36.80.1.2"}, testIfaces, 30*ms)
	c := newRateCtl(autoNetKbps, false, time.Unix(0, 0))
	last := func(rtt time.Duration, sent int) (full bool) {
		for i := 0; i < 3; i++ {
			_, full = p.queueLoss(c, rtt, sent, 0)
		}
		return
	}
	if got := last(300*ms, 10000); !got {
		t.Errorf("antrean sejak detik pertama: %v", got)
	}
	if last(300*ms, 900) {
		t.Error("mengetik: kirimannya sudah di bawah batas bawah, tetapi antreannya disalahkan pada sesi ini")
	}
	p.set(candInfo{"relay", "203.0.113.5"}, candInfo{"srflx", "36.80.1.2"}, testIfaces, 300*ms)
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
	far := newRateCtl(autoNetKbps, false, now)
	was := newRateCtl(autoLANKbps, true, now)
	was.cur = lanMinKbps
	if c := was.repath(far); c != far || c.cur != lanMinKbps {
		t.Errorf("LAN yang memburuk: %d kbps", c.cur)
	}
	slow := newSmoothCtl(smoothKbps, now)
	slow.ceil, slow.ceilUntil, slow.ceilFor = 12000, now.Add(time.Minute), 2*rateCeilFor
	if c := slow.repath(newRateCtl(autoLANKbps, true, now)); c.cur != lanMinKbps || c.max != autoLANKbps || c.smooth ||
		c.ceil != 12000 || c.ceilUntil != slow.ceilUntil || c.ceilFor != slow.ceilFor {
		t.Errorf("VPN yang ternyata secepat LAN: %+v", c)
	}
	keep := newSmoothCtl(smoothKbps, now)
	keep.cur = 3125
	if c := keep.repath(newSmoothCtl(smoothKbps, now)); c != keep {
		t.Error("mode Mulus pilihan pengguna dimulai lagi dari awal")
	}
}

func TestDiscoveryVia(t *testing.T) {
	d := NewDiscovery("111222333", "PC-UJI", 8780)
	d.ifaces = testIfaces
	for ip, want := range map[string]string{"192.168.1.9": "LAN", "100.90.1.2": "Tailscale", "10.147.17.9": "ZeroTier", "10.0.0.9": "LAN"} {
		if got := d.viaOf(net.ParseIP(ip)); got != want {
			t.Errorf("pengumuman dari %s ditulis %q, harusnya %q", ip, got, want)
		}
	}
	d.ifaces = nil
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
	p := &pathState{}
	p.set(candInfo{"host", "192.168.1.5"}, candInfo{"host", evil}, testIfaces, time.Millisecond)
	const want = "jalur LAN (Ethernet), perlakuan LAN: host 192.168.1.5 ↔ host x2026/12/2210:00:00password[2J31m.local, rtt 1ms"
	if got := p.String(); got != want {
		t.Errorf("baris log %q, harusnya %q", got, want)
	}
	if m := fmt.Sprint(p.netMsg(map[string]any{})); strings.ContainsFunc(m, unicode.IsControl) || strings.Contains(m, ".local") {
		t.Errorf("statistik untuk pengontrol: %q", m)
	}
	// nama kartu datang dari Windows atau perangkat lunak VPN
	if got := ifaceTable([]netIface{{Name: "Kartu\n\x1b[1mpalsu"}}); strings.ContainsFunc(got, unicode.IsControl) {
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
		if got := pairRTT(webrtc.ICECandidatePairStats{CurrentRoundTripTime: c.sec, ResponsesReceived: c.resp}); got != c.want {
			t.Errorf("RTT %v dtk dari %d jawaban: %v, harusnya %v", c.sec, c.resp, got, c.want)
		}
	}
	var p pathState
	p.set(candInfo{"host", "100.101.1.2"}, candInfo{"host", "100.90.1.2"}, testIfaces, 0)
	rtt := pairRTT(webrtc.ICECandidatePairStats{ResponsesReceived: 1})
	if at := judgeRun(&p, time.Now(), 0, 30, rtt, 0); len(at) != 1 || !p.near() {
		t.Errorf("jalur langsung yang RTT-nya terukur 0: berganti di %v, %s", at, &p)
	}
}

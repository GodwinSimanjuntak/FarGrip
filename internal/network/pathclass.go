package network

// Jalur sebuah sesi dinilai dari kartu jaringan yang benar-benar dipakainya, bukan dari rentang alamatnya saja, dan
// label jalur (LAN, VPN, P2P, Relay) terpisah dari perlakuan kualitasnya (No. 5 di rencana/KEPUTUSAN.md):
//   - label: jujur soal jalurnya. Dua PC di router yang sama tetap "LAN" walau Tailscale / ZeroTier menyala, karena
//     kandidat VPN ditahan dulu (pathhold.go) sehingga kabelnya yang menang. Tailscale dan ZeroTier sendiri bukan VPN: jalur lewat
//     jaringan pribadi itu ditulis dengan namanya (privateNets). Di kode, "VPN" berarti kedua-duanya;
//   - perlakuan LAN (tanpa buffer, bitrate penuh): jalur langsung apa pun yang RTT-nya rendah dan paketnya
//     tidak hilang, juga Tailscale langsung 1 ms. Dinilai ulang tiap detik (PathJudge).

import (
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"time"

	"fargrip/internal/common"

	"github.com/pion/webrtc/v4"
)

// NetIface = satu kartu jaringan yang menyala. VPN = nama produk VPN-nya; "" = kartu fisik (Ethernet, Wi-Fi) atau
// kartu lain yang tidak dikenali sebagai VPN.
type NetIface struct {
	Name, Desc string
	IfType     uint32         // IANA ifType: 6 Ethernet, 71 Wi-Fi, 53 virtual buatan pembuatnya, 131 terowongan
	Prefixes   []netip.Prefix // alamat kartu ini beserta panjang prefiks jaringannya
	VPN        string
	Soft       bool   // Windows mengenalnya sebagai perangkat buatan perangkat lunak (SoftInst)
	Mbps       int    // kecepatan sambungannya menurut Windows; 0 = tidak diketahui
	Dial       string // kartu PPP: jenis koneksinya menurut Windows, "vpn", "pppoe", "modem", …; "" = tidak diketahui
}

var (
	// tailscaleULA hanya dipakai Tailscale.
	tailscaleULA = netip.MustParsePrefix("fd7a:115c:a1e0::/48")
	// sharedRange dipakai Tailscale, tetapi juga operator internet untuk pelanggannya (CGNAT, RFC 6598).
	sharedRange = netip.MustParsePrefix("100.64.0.0/10")
)

// vpnRange: nama VPN pemilik rentang alamat ini, "" bila bukan rentang VPN. sharedRange hanya milik VPN bila PC ini punya
// kartu VPN dengan alamat di rentang itu, dan alamatnya tidak di jaringan kartu fisik (operator). Tanpa daftar kartu hanya
// alamatnya yang bisa dinilai.
func vpnRange(a netip.Addr, ifs []NetIface) (name string) {
	a = a.Unmap().WithZone("")
	switch {
	case tailscaleULA.Contains(a), sharedRange.Contains(a) && len(ifs) == 0:
		return "Tailscale"
	case !sharedRange.Contains(a):
		return ""
	}
	for i := range ifs {
		n := &ifs[i]
		if n.VPN == "" && n.onLink(a) {
			return ""
		}
		if n.VPN != "" && name == "" && slices.ContainsFunc(n.Prefixes, func(p netip.Prefix) bool { return sharedRange.Contains(p.Addr()) }) {
			name = n.VPN
		}
	}
	return name
}

// vpnWords: kata di nama atau deskripsi kartu -> nama yang ditampilkan. Yang lebih khusus lebih dulu.
var vpnWords = []struct{ word, name string }{
	// jaringan pribadi (privateNets)
	{"tailscale", "Tailscale"}, {"zerotier", "ZeroTier"}, {"netbird", "NetBird"}, {"nebula", "Nebula"}, {"hamachi", "Hamachi"}, {"radmin", "Radmin VPN"},
	// VPN langganan. Kartunya sering memakai OpenVPN, WireGuard, atau Wintun dengan nama mereknya di depan
	{"protonvpn", "Proton VPN"}, {"proton vpn", "Proton VPN"}, {"expressvpn", "ExpressVPN"}, {"nordvpn", "NordVPN"}, {"nordlynx", "NordVPN"},
	{"surfshark", "Surfshark"}, {"cyberghost", "CyberGhost"}, {"private internet access", "PIA"}, {"wgpia", "PIA"}, {"mullvad", "Mullvad"},
	{"windscribe", "Windscribe"}, {"hotspot shield", "Hotspot Shield"}, {"tunnelbear", "TunnelBear"}, {"cloudflare", "Cloudflare WARP"},
	// VPN kantor
	{"fortinet", "Fortinet"}, {"forticlient", "Fortinet"},
	{"anyconnect", "AnyConnect"}, {"cisco secure client", "AnyConnect"}, {"globalprotect", "GlobalProtect"}, {"pangp", "GlobalProtect"},
	{"juniper", "VPN"}, {"pulse secure", "VPN"}, {"sonicwall", "VPN"}, {"softether", "VPN"}, {"check point", "VPN"}, {"sophos", "VPN"},
	{"citrix virtual", "VPN"}, {"zscaler", "VPN"}, {"kerio", "VPN"},
	// alat umum
	{"wireguard", "WireGuard"}, {"wintun", "WireGuard"},
	{"openvpn", "OpenVPN"}, {"ovpn-dco", "OpenVPN"}, {"tap-windows", "OpenVPN"}, {"tap-win32", "OpenVPN"}, {"vpn", "VPN"},
}

// privateNets: yang menggabungkan perangkat ke jaringan pribadi pemiliknya. Bukan VPN seperti Proton VPN atau ExpressVPN, yang membawa semua
// lalu lintas lewat servernya, jadi jalurnya ditulis dengan namanya sendiri (No. 42 di rencana/KEPUTUSAN.md). Penahanannya sama: kabel dulu.
// web/app.js punya daftar yang sama (PRIVATE_NETS).
var privateNets = []string{"Tailscale", "ZeroTier", "NetBird", "Nebula", "Hamachi", "Radmin VPN"}

// pathName = nama jalur di log: "Tailscale", "VPN (Proton VPN)", "P2P (Ethernet)".
func pathName(cls pathClass, via string) string {
	switch {
	case cls == pathVPN && slices.Contains(privateNets, via):
		return via
	case via != "":
		return cls.Label() + " (" + via + ")"
	}
	return cls.Label()
}

// tapRe: kartu "TAP" merek apa pun, mis. "Sophos TAP Adapter".
var tapRe = regexp.MustCompile(`\btap\b.*\badapter\b`)

var (
	// lanCards: kartu buatan perangkat lunak yang bukan VPN. Switch eksternal Hyper-V justru membawa alamat LAN yang asli.
	// Begitu juga bridge dan gabungan kartu (NIC teaming) Windows, "Microsoft Network Adapter Multiplexor Driver".
	lanCards = []string{"hyper-v", "vethernet", "virtualbox", "vmware", "multiplexor"}
	// softLAN: begitu juga, tetapi katanya terlalu umum untuk mengalahkan nama VPN: VLAN dan gabungan kartu dari pembuat
	// kartunya, bridge lama, tethering Bluetooth, dan kartu loopback serta debug Windows.
	softLAN = []string{"bridge", "vlan", "team", "basp", "bluetooth", "loopback", "kernel debug"}
)

func hasWord(s string, words []string) bool {
	return slices.ContainsFunc(words, func(w string) bool { return strings.Contains(s, w) })
}

// SoftInst: perangkat buatan perangkat lunak, menurut ID perangkatnya. Kartu sungguhan selalu ada di bus (PCI, USB, …), juga
// kartu di dalam mesin virtual.
func SoftInst(inst string) bool {
	inst = strings.ToUpper(inst)
	return strings.HasPrefix(inst, `ROOT\`) || strings.HasPrefix(inst, `SWD\`)
}

// vpnAdapter: nama VPN menurut nama, deskripsi, dan jenis kartu; "" = bukan VPN. byType = hanya dari jenisnya: mereknya tidak
// diketahui.
func vpnAdapter(name, desc string, ifType uint32, soft bool) (vpn string, byType bool) {
	s := strings.ToLower(name + "\n" + desc)
	if hasWord(s, lanCards) {
		return "", false
	}
	for _, w := range vpnWords {
		if strings.Contains(s, w.word) {
			return w.name, false
		}
	}
	switch {
	case ifType == 131 || ifType == 53, // IF_TYPE_TUNNEL, IF_TYPE_PROP_VIRTUAL (Wintun)
		tapRe.MatchString(s), ifType == 6 && soft && !hasWord(s, softLAN):
		return "VPN", true
	}
	return "", false
}

func NewNetIface(name, desc string, ifType uint32, prefixes ...netip.Prefix) NetIface {
	return NetIface{Name: name, Desc: desc, IfType: ifType, Prefixes: prefixes}.identify()
}

// identify mengisi VPN dari nama dan jenis kartunya, lalu dari alamatnya:
//   - kartu Tailscale yang diganti namanya: terowongan dengan alamat tunggal di sharedRange. Kartu Ethernet, Wi-Fi, seluler,
//     dan PPP dengan alamat di rentang itu mendapatnya dari operator;
//   - VPN bawaan Windows (L2TP, PPTP, SSTP, IKEv2) dan dial-up PPPoE sama-sama kartu PPP, dengan nama dan deskripsi = nama
//     koneksi buatan pengguna. Windows yang tahu bedanya (Dial). Bila tidak diketahui, alamat privat dianggap VPN: alamat
//     PPPoE biasanya publik atau milik operator.
func (n NetIface) identify() NetIface {
	const ppp = 23 // IF_TYPE_PPP
	if n.IfType == ppp && n.Dial != "" && n.Dial != "vpn" {
		n.VPN = ""
		return n
	}
	vpn, byType := vpnAdapter(n.Name, n.Desc, n.IfType, n.Soft)
	for _, p := range n.Prefixes {
		a := p.Addr().Unmap()
		switch {
		case tailscaleULA.Contains(a) && (vpn == "" || byType), byType && sharedRange.Contains(a) && p.IsSingleIP():
			vpn, byType = "Tailscale", false
		case vpn == "" && n.IfType == ppp && (n.Dial == "vpn" || a.IsPrivate()):
			vpn = "VPN"
		}
	}
	n.VPN = vpn
	return n
}

func (n NetIface) String() string {
	var ps []string
	for _, p := range n.Prefixes {
		ps = append(ps, p.String())
	}
	kind := "fisik"
	if slices.Contains(privateNets, n.VPN) {
		kind = "jaringan pribadi (" + n.VPN + ")"
	} else if n.VPN != "" {
		kind = "VPN (" + n.VPN + ")"
	}
	return n.Name + " " + strings.Join(ps, " ") + " " + kind
}

// IfaceTable = daftar kartu untuk satu baris log.
func IfaceTable(ifs []NetIface) string {
	if len(ifs) == 0 {
		return "daftar kartu tidak terbaca"
	}
	var out []string
	for _, n := range ifs {
		out = append(out, n.String())
	}
	return common.LogText(strings.Join(out, "; "))
}

func parseAddr(s string) netip.Addr {
	a, _ := netip.ParseAddr(s)
	return a.Unmap().WithZone("")
}

// ifaceFor = kartu yang memiliki alamat ini (alamat kartu itu sendiri), nil bila tidak ada.
func ifaceFor(a netip.Addr, ifs []NetIface) *NetIface {
	for i := range ifs {
		for _, p := range ifs[i].Prefixes {
			if a.IsValid() && p.Addr() == a {
				return &ifs[i]
			}
		}
	}
	return nil
}

// onLink: alamat ini berada di jaringan yang sama dengan kartu n.
func (n *NetIface) onLink(a netip.Addr) bool {
	for _, p := range n.Prefixes {
		if p.Bits() > 0 && p.Contains(a) {
			return true
		}
	}
	return false
}

// LocalVPN: alamat PC ini ada di kartu VPN mana; "" = kartu fisik atau tidak dikenal.
func LocalVPN(addr string, ifs []NetIface) string {
	a := parseAddr(addr)
	if n := ifaceFor(a, ifs); n != nil {
		return n.VPN
	}
	return vpnRange(a, ifs)
}

// remoteVPN: alamat PC lain hanya terjangkau lewat VPN mana: rentangnya milik VPN, atau alamat itu ada di jaringan kartu
// VPN PC ini (ZeroTier memakai alamat privat biasa) dan tidak di jaringan kartu fisik mana pun.
func remoteVPN(addr string, ifs []NetIface) string {
	a := parseAddr(addr)
	if name := vpnRange(a, ifs); name != "" {
		return name
	}
	if !a.IsValid() || a.IsLinkLocalUnicast() {
		return "" // nama .local, atau fe80:: yang ada di semua kartu
	}
	name := ""
	for i := range ifs {
		if ifs[i].onLink(a) {
			if ifs[i].VPN == "" {
				return ""
			}
			name = ifs[i].VPN
		}
	}
	return name
}

// viaTunnel: alamat PC lain yang ditahan selama kabel dicoba (pathhold.go): yang dikenali remoteVPN, dan alamat privat yang
// tidak ada di jaringan kartu fisik mana pun bila PC ini punya terowongan tanpa prefiks jaringan (WireGuard atau PPP
// dengan /32, OpenVPN net30 dengan /30 per PC: lawannya di dalam VPN tidak kelihatan dari prefiksnya). Akibatnya PC di
// VLAN lain menunggu sampai kandidat dilepas, hanya pada PC yang terowongannya seperti itu.
func viaTunnel(addr string, ifs []NetIface) bool {
	if remoteVPN(addr, ifs) != "" {
		return true
	}
	a := parseAddr(addr)
	if !a.IsPrivate() {
		return false
	}
	tunnel := false
	for i := range ifs {
		if ifs[i].VPN == "" && ifs[i].onLink(a) {
			return false
		}
		for _, p := range ifs[i].Prefixes {
			tunnel = tunnel || (ifs[i].VPN != "" && p.Addr().BitLen()-p.Bits() <= 2 && p.Addr().Is4() == a.Is4() && vpnRange(p.Addr(), ifs) == "")
		}
	}
	return tunnel
}

// hasPhysical: ada kartu selain VPN yang punya alamat jaringan. Daftar yang tidak terbaca dianggap ada.
func hasPhysical(ifs []NetIface) bool {
	for _, n := range ifs {
		for _, p := range n.Prefixes {
			if n.VPN == "" && !p.Addr().IsLinkLocalUnicast() && !p.Addr().IsLoopback() {
				return true
			}
		}
	}
	return len(ifs) == 0
}

func hasVPN(ifs []NetIface) bool {
	return slices.ContainsFunc(ifs, func(n NetIface) bool { return n.VPN != "" })
}

// ---------- jalur yang terpilih ----------

type pathClass uint8

const (
	pathUnknown pathClass = iota
	PathLAN
	pathVPN
	PathP2P
	PathRelay
)

// String = nilai "path" di pesan "net" ke pengontrol.
func (c pathClass) String() string { return [...]string{"", "lan", "vpn", "p2p", "relay"}[c] }

// Label = nama jalur di layar dan log.
func (c pathClass) Label() string { return [...]string{"?", "LAN", "VPN", "P2P", "Relay"}[c] }

// CandInfo = satu ujung pasangan ICE yang terpilih: jenis kandidat (host, prflx, srflx, relay) dan alamatnya.
type CandInfo struct{ Typ, Addr string }

// CardAddr = alamat kartu PC ini yang dipakai kandidatnya. Alamat srflx dan relay ada di luar PC ini (router, server VPN, relay hub), dan
// kartunya tertulis sebagai alamat asalnya.
func CardAddr(c *webrtc.ICECandidate) string {
	if a := parseAddr(c.RelatedAddress); c.Typ != webrtc.ICECandidateTypeHost && a.IsValid() && !a.IsUnspecified() {
		return c.RelatedAddress
	}
	return c.Address
}

// LocalEnd = ujung PC ini. Yang lewat kartu VPN ditulis dengan alamat kartunya: alamat publiknya milik server VPN, dan jalurnya akan disebut P2P.
func LocalEnd(c *webrtc.ICECandidate, ifs []NetIface) CandInfo {
	if a := CardAddr(c); LocalVPN(a, ifs) != "" {
		return CandInfo{c.Typ.String(), a}
	}
	return CandInfo{c.Typ.String(), c.Address}
}

// classifyPair menilai jalur dari pasangan yang terpilih; l = sisi PC ini. via = nama VPN, atau nama kartu fisiknya.
// onLink = lawannya di jaringan kartu itu juga; LAN tanpa onLink = alamat privat di balik router lain (VLAN, VPN
// antar-kantor), yang baru disebut LAN bila RTT-nya juga rendah (PathState.class).
//
// Alamat .local pengontrol yang berhasil diterjemahkan tetap ditulis sebagai nama oleh pion. Nama itu hanya terjawab di
// jaringan yang sama (mDNS tidak melewati router), jadi lewat kartu fisik itu berarti LAN. Bila mDNS diblokir, alamat
// aslinya baru dikenal sebagai "prflx".
func classifyPair(l, r CandInfo, ifs []NetIface) (cls pathClass, via string, onLink bool) {
	if l.Typ == "relay" || r.Typ == "relay" {
		return PathRelay, "", false
	}
	la, ra := parseAddr(l.Addr), parseAddr(r.Addr)
	n := ifaceFor(la, ifs)
	if v := LocalVPN(l.Addr, ifs); v != "" {
		return pathVPN, v, false
	}
	// mis. subnet router Tailscale: kartu PC ini biasa, lawannya di dalam VPN. Kartu yang alamatnya sendiri dari operator
	// bertemu pelanggan lain operator itu.
	if v := vpnRange(ra, ifs); v != "" && !(n != nil && sharedRange.Contains(la) && sharedRange.Contains(ra)) {
		return pathVPN, v, false
	}
	if n != nil {
		via = n.Name
	}
	direct := func(t string) bool { return t == "host" || t == "prflx" }
	if !direct(l.Typ) || !direct(r.Typ) {
		return PathP2P, via, false
	}
	switch {
	case strings.HasSuffix(strings.ToLower(r.Addr), ".local"), ra.IsLinkLocalUnicast(), ra.IsLoopback(), n != nil && n.onLink(ra):
		return PathLAN, via, true
	case la.IsPrivate() && ra.IsPrivate():
		return PathLAN, via, len(ifs) == 0 // daftar kartu tidak terbaca: alamat saja yang bisa dinilai
	}
	return PathP2P, via, false
}

// ParseCand membaca jenis dan alamat dari baris "candidate:… 1 udp <prioritas> <alamat> <port> typ <jenis> …".
func ParseCand(line string) (c CandInfo) {
	f := strings.Fields(line)
	if len(f) < 8 || f[6] != "typ" {
		return CandInfo{}
	}
	return CandInfo{Typ: f[7], Addr: f[4]}
}

// ---------- perlakuan kualitas ----------

const (
	nearMaxLoss = 0.01            // perlakuan LAN dimulai di bawah lanMaxRTT dan paket hilang di bawah ini ...
	nearEnter   = 3 * time.Second // ... yang bertahan selama ini
	farMinRTT   = 25 * time.Millisecond
	farMinLoss  = 0.03
	queueRTT    = 100 * time.Millisecond // antrean buatan sesi ini di jalur yang tidak muat 8 Mbps tumbuh melewati ini dalam 1-2 detik
	nearLeave   = 10 * time.Second       // RTT atau paket hilang di atas batas itu selama ini = perlakuan LAN berhenti

	// Setelah berhenti jangan cepat kembali: kiriman mode Mulus yang kecil membuat jalur yang sempit terlihat bersih lagi.
	// Jedanya berlipat tiap kali gagal, dan mulai dari awal setelah perlakuan LAN bertahan selama nearAgainMax.
	nearAgain    = time.Minute
	nearAgainMax = 10 * time.Minute
)

// PairRTT = RTT terakhir sebuah pasangan ICE; 0 = belum terukur. Jam Go di Windows maju per langkah (sekitar 0,5 ms), jadi
// jawaban yang datang dalam satu langkah terukur 0: itu jalur yang sangat cepat, bukan yang belum terukur.
func PairRTT(st webrtc.ICECandidatePairStats) time.Duration {
	rtt := time.Duration(st.CurrentRoundTripTime * float64(time.Second))
	if rtt <= 0 && st.ResponsesReceived > 0 {
		return time.Microsecond
	}
	return rtt
}

// PathJudge memutuskan perlakuan LAN dari median RTT dan paket hilang, dengan jeda supaya encoder tidak bolak-balik
// direstart.
type PathJudge struct {
	Near               bool
	rtts               []time.Duration // 5 ukuran terakhir
	bad, slow          bool            // perlakuan LAN berlaku, tapi RTT atau paket hilang (slow: RTT) sedang di atas batas
	Full               bool            // RTT setinggi queueRTT, atau paket hilang: jalurnya penuh, bukan sekadar ramai oleh lalu lintas lain
	goodSince, farFrom time.Time
	nearFrom, until    time.Time     // perlakuan LAN dimulai, dan paling cepat boleh dimulai lagi
	wait               time.Duration // jeda sesudah berhenti terakhir kali; 0 = belum pernah berhenti
}

// clockTick = langkah jam Windows bila tidak ada program yang meminta yang lebih halus.
const clockTick = 15625 * time.Microsecond

// typicalRTT = median. Jam yang maju per clockTick membaca RTT 8 ms sebagai 0 atau 15,6 ms bergantian, jadi mediannya bisa dua kali
// lipat; di sana dipakai rata-ratanya, yang tetap benar (BUG-76).
func typicalRTT(rtts []time.Duration) time.Duration {
	var sum time.Duration
	steps, stepped := true, false
	for _, r := range rtts {
		off := (r + clockTick/2) % clockTick
		steps = steps && off >= clockTick/2-time.Millisecond && off <= clockTick/2+time.Millisecond
		stepped = stepped || r > clockTick/2
		sum += r
	}
	if steps && stepped {
		return sum / time.Duration(len(rtts))
	}
	s := slices.Sorted(slices.Values(rtts))
	return s[len(s)/2]
}

// observe dipanggil tiap detik. rtt 0 = belum terukur; loss = fraksi paket yang hilang beberapa detik terakhir. lower =
// bitrate sesi ini masih bisa diturunkan: antreannya mungkin buatan sesi ini sendiri, jadi itu dicoba dulu (RateCtl), dan
// waktu berhenti baru dihitung setelahnya.
func (j *PathJudge) observe(now time.Time, rtt time.Duration, loss float64, direct, lower bool) (near, changed bool) {
	was := j.Near
	if !direct {
		*j = PathJudge{}
		return false, was
	}
	if rtt > 0 {
		j.rtts = append(j.rtts, rtt)
		j.rtts = j.rtts[max(0, len(j.rtts)-5):]
	}
	if len(j.rtts) == 0 {
		return j.Near, false
	}
	med := typicalRTT(j.rtts)
	if j.Near {
		j.goodSince = time.Time{}
		j.slow = med > farMinRTT
		j.bad = j.slow || loss > farMinLoss
		j.Full = med > queueRTT || loss > farMinLoss
		if !j.bad || lower {
			j.farFrom = time.Time{}
		} else if j.farFrom.IsZero() {
			j.farFrom = now
		} else if now.Sub(j.farFrom) >= nearLeave {
			switch lasted := now.Sub(j.nearFrom); {
			case j.nearFrom.IsZero() || lasted >= nearAgainMax: // berlaku sejak tersambung, atau sudah lama
				j.wait = nearAgain
			case lasted < nearAgain: // langsung gagal lagi, padahal dimulai dari bitrate terendahnya
				j.wait = nearAgainMax
			default:
				j.wait = min(max(j.wait*2, nearAgain), nearAgainMax)
			}
			j.Near, j.bad, j.slow, j.Full, j.farFrom, j.until = false, false, false, false, time.Time{}, now.Add(j.wait)
		}
		return j.Near, j.Near != was
	}
	need := nearEnter
	if j.wait > 0 {
		need = nearAgain
	}
	if med >= lanMaxRTT || loss >= nearMaxLoss {
		j.goodSince = time.Time{}
	} else if j.goodSince.IsZero() {
		j.goodSince = now
	} else if now.Sub(j.goodSince) >= need && !now.Before(j.until) {
		j.Near, j.goodSince, j.nearFrom = true, time.Time{}, now
	}
	return j.Near, j.Near != was
}

// PathState = jalur satu sesi sekarang.
type PathState struct {
	L, R   CandInfo
	Cls    pathClass
	via    string
	OnLink bool
	Judge  PathJudge
	queue  rttGuard
	rtt    time.Duration
	Room   int  // bitrate yang wajar untuk kartu PC ini (kbps); 0 = tidak diketahui
	Card   int  // kecepatan kartu itu (kbps); 0 = tidak diketahui
	Wifi   bool // kartu itu Wi-Fi
	// reports: pengontrolnya melaporkan nasib tiap paket, jadi FlowCtl bisa dipakai
	Reports bool
}

// Lan: bitrate-nya memakai perlakuan LAN. Jalur dekat yang bukan jaringan yang sama (serat di kota yang sama, VPN) bisa sesempit
// kontrak internetnya, dan jarak tiba paketnya hanya menunjukkan kabelnya: di mode Otomatis FlowCtl yang mengujinya, mulai dari
// 4 Mbps. Gambarnya tetap ditampilkan tanpa buffer (near).
func (p *PathState) Lan(mode string) bool { return LanRate(mode, p.Near(), !p.SameNet(), p.Reports) }

func LanRate(mode string, near, apart, able bool) bool {
	return near && !(apart && able && mode == ModeAuto)
}

// Set mencatat pasangan yang terpilih; true bila pasangannya berganti. Jalur LAN di jaringan yang sama langsung mendapat
// perlakuan LAN sebelum terukur; jalur lain menunggu bukti dari PathJudge. Pasangan yang berganti di tengah sesi memakai
// ukuran baru, dan perlakuan yang sedang berlaku diteruskan sampai ukuran itu bicara. RTT saat itu, sebelum gambar memenuhi
// jalurnya, menjadi patokan rttGuard.
func (p *PathState) Set(l, r CandInfo, ifs func() []NetIface, rtt time.Duration) bool {
	if p.Cls != pathUnknown && l == p.L && r == p.R {
		return false
	}
	p.L, p.R, p.rtt = l, r, rtt
	cards := ifs()
	p.Cls, p.via, p.OnLink = classifyPair(l, r, cards)
	n := ifaceFor(parseAddr(l.Addr), cards)
	p.Room, p.Card, p.Wifi = n.room(), 0, false
	if n != nil {
		p.Card, p.Wifi = n.Mbps*1000, n.IfType == 71
	}
	near := p.Judge.Near || (p.Cls == PathLAN && p.OnLink && rtt <= farMinRTT)
	p.Judge = PathJudge{Near: near && p.Cls != PathRelay}
	p.queue = rttGuard{base: rtt}
	return true
}

// Observe menilai ulang perlakuannya, dipanggil tiap detik; true bila berubah.
func (p *PathState) Observe(now time.Time, rtt time.Duration, loss float64, lower bool) bool {
	p.rtt = rtt
	_, changed := p.Judge.observe(now, rtt, loss, p.Cls != PathRelay && p.Cls != pathUnknown, lower)
	return changed
}

// CtlFull: selama perlakuan LAN, RTT atau paket hilang di atas batasnya dijawab dulu dengan bitrate yang lebih rendah (full di
// RateCtl.observe). lower seperti di PathJudge.observe. Batas paket hilangnya dihitung dari beberapa detik terakhir: di jalur
// dekat yang bukan jaringan yang sama, satu rombongan paket yang hilang tidak dihitung lagi sesudah lewat.
func (p *PathState) CtlFull(loss float64, lower bool) bool {
	return p.Judge.Near && p.Judge.bad && lower && (p.SameNet() || p.Judge.slow || loss >= farMinLoss)
}

// QueueLoss = paket hilang untuk RateCtl di luar perlakuan LAN, dan full: RTT yang jauh di atas patokannya berarti jalurnya mulai
// penuh, sebelum ada paket yang hilang. Dipanggil tiap detik, juga selama perlakuan LAN, supaya patokannya tetap diukur.
func (p *PathState) QueueLoss(c *RateCtl, rtt time.Duration, sent int, loss float64) (out float64, full bool) {
	out, full, moved := p.queue.observe(rtt, sent, loss)
	if p.Near() && !c.Smooth {
		return loss, false
	}
	if moved {
		c.pathMoved()
	}
	if !c.Smooth && sent <= c.Floor() { // menurunkan batasnya tidak mengurangi kiriman apa pun
		full = false
	}
	return out, full
}

func (p *PathState) Near() bool { return p.Judge.Near }

// SameNet: kedua PC di jaringan yang sama. Hanya di sana bitrate perlakuan LAN punya batas bawah LanMinKbps; jalur langsung
// lain yang sama dekatnya bisa saja sempit (upload internet).
func (p *PathState) SameNet() bool { return p.Cls == PathLAN && p.OnLink }

// Relay: jalurnya sudah diketahui dan lewat relay.
func (p *PathState) Relay() bool { return p.Cls == PathRelay }

// class = jalur untuk label. Alamat privat di balik router lain hanya disebut LAN selama secepat LAN.
func (p *PathState) class() pathClass {
	if p.Cls == PathLAN && !p.OnLink && !p.Near() {
		return PathP2P
	}
	return p.Cls
}

// String = satu baris log: jalur, kartu, perlakuan, dan kedua alamat. Nama .local dipilih pengontrol, dan pion hanya
// melarang spasi di dalamnya, jadi seluruh barisnya disaring LogText.
func (p *PathState) String() string {
	treat := "internet"
	if p.Near() {
		treat = "LAN"
	}
	return common.LogText(fmt.Sprintf("jalur %s, perlakuan %s: %s %s ↔ %s %s, rtt %v", pathName(p.class(), p.via), treat,
		p.L.Typ, p.L.Addr, p.R.Typ, p.R.Addr, p.rtt.Round(100*time.Microsecond)))
}

// NetMsg melengkapi pesan "net" untuk pengontrol. "lan" dibaca pengontrol lama: label LAN/P2P dan buffer suaranya.
func (p *PathState) NetMsg(m map[string]any) map[string]any {
	m["t"], m["lan"], m["near"], m["path"], m["via"] = "net", p.Near(), p.Near(), p.class().String(), p.via
	return m
}

// PathLoss = paket hilang untuk PathJudge. Layar diam: paketnya terlalu sedikit untuk dinilai. Selama mode Mulus
// mengirim setiap paket dua kali, kehilangan yang sebenarnya tertutup salinannya, jadi jalur itu tidak dianggap bersih.
func PathLoss(loss float64, idle, doubled bool) float64 {
	switch {
	case idle:
		return 0
	case doubled:
		return max(loss, nearMaxLoss)
	}
	return loss
}

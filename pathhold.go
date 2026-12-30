package main

// Kabel dulu, VPN cadangan. ICE memakai pasangan yang paling dulu berhasil dan tidak tahu mana kabel dan mana VPN, jadi
// kandidat di kartu VPN ditahan sebentar. Bila pasangan lewat kartu fisik tersambung dalam waktu itu, kandidat VPN tidak
// pernah dikirim. Bila tidak (PC itu hanya terjangkau lewat VPN), kandidatnya dilepas dan sesi tersambung lewat VPN.
//
// Menahan pengiriman saja tidak cukup. Bila lalu lintas pengontrol lewat VPN (exit node Tailscale, WireGuard penuh),
// browsernya hanya menawarkan nama .local, dan nama itu bisa diterjemahkan pion menjadi alamat VPN-nya. Karena itu alamat
// VPN juga ditolak di dalam ICE (allowIP) selama kandidatnya ditahan.
//
// Bila semua lalu lintas PC ini sendiri yang lewat VPN, alamat publik yang ditemukan lewat rute bawaan adalah alamat server VPN-nya, dan
// sesinya memutar lewat sana walau jalan langsungnya jauh lebih cepat (BUG-84). Karena itu alamat publik dicari lewat tiap kartu
// (settings), dan yang ditemukan lewat kartu VPN ikut ditahan. Soket di kartu VPN baru dibuka saat kandidatnya dilepas (waitFree): router
// pengontrol yang longgar menerima paketnya walau alamatnya belum pernah dikirim, dan pasangan yang sudah dicoba pion selama ditahan
// keburu dinyatakan gagal sebelum dilepas.
//
// Soket PC ini di kartu VPN tetap ikut mencoba alamat LAN pengontrol, dan berhasil bila VPN itu menuju LAN yang sama
// (WireGuard ke kantor itu, subnet router Tailscale). Prioritas kedua pasangannya sama, dan pion memakai yang lebih dulu
// dibuat, jadi kartu fisik didahulukan di daftar kartunya (cableFirst).

import (
	"cmp"
	"errors"
	"log"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pion/transport/v5"
	"github.com/pion/transport/v5/stdnet"
	"github.com/pion/webrtc/v4"
)

const (
	// vpnHoldFor dihitung sejak answer diterima. Lebih lama dari jeda 1 detik pion untuk kandidat prflx: alamat LAN
	// pengontrol yang mDNS-nya diblokir baru dikenal sebagai prflx.
	vpnHoldFor = 2 * time.Second
	// vpnRelayWait: pion mulai menerima relay 2 detik setelah answer, tepat saat kandidat VPN baru dilepas. Tanpa jeda
	// tambahan, PC yang hanya terjangkau lewat VPN selalu jatuh ke relay hub.
	vpnRelayWait = vpnHoldFor + 1500*time.Millisecond

	// vpnWaitMax: selama ini paling lama soket kartu VPN menunggu dilepas (waitFree). Sesinya sendiri berakhir jauh sebelum itu.
	vpnWaitMax = 2 * time.Minute

	vpnHeldMax = 64 // kandidat lawan yang diingat per sesi

	// Kabel tidak tersambung, dan relay hub sudah berhasil dicoba: jalur lewat kartu VPN hanya dipakai bila tidak jauh lebih lambat.
	// Tailscale dan ZeroTier yang tidak menemukan jalan langsung memutar lewat server mereka, sering ratusan ms.
	relayFaster = 40 * time.Millisecond // relay harus lebih cepat sebanyak ini ...
	// ... dan VPN-nya paling sedikit satu setengah kali relay. Sesudah relayGrace relay ternyata tidak juga dipakai: VPN diterima.
	relayGrace = vpnRelayWait + 1500*time.Millisecond
	relayEvery = 150 * time.Millisecond // jarak pengukuran relay selama itu

	warmEvery = 350 * time.Millisecond // jarak paket pemanas (warmTunnel) selama kandidatnya ditahan
	warmMax   = 8                      // alamat yang dipanaskan per sesi
)

type holdState uint8

const (
	holdOn       holdState = iota // kandidat VPN ditahan
	holdReleased                  // dilepas, dan yang datang kemudian langsung diteruskan
	holdDropped                   // jalur fisik menang: kandidat VPN dibuang
)

// vpnGate menahan kandidat VPN satu sesi.
type vpnGate struct {
	tag  string // awalan log
	ifs  []netIface
	send func(webrtc.ICECandidateInit) // kirim kandidat PC ini ke pengontrol
	add  func(webrtc.ICECandidateInit) // pakai kandidat pengontrol
	done func() bool                   // sesi sudah tersambung lewat kartu selain VPN, atau sudah berakhir
	wait func(time.Duration, func())   // time.AfterFunc; tes memakai jam palsu
	base func() (transport.Net, error) // jaringan mesin ini; tes memakai kartu palsu

	mu            sync.Mutex
	state         holdState
	physical      bool // kandidat kartu fisik sudah dikirim
	local, remote []webrtc.ICECandidateInit
	names         []webrtc.ICECandidateInit // kandidat .local yang sudah diteruskan selama ditahan
	refused       bool                      // ada alamat yang ditolak allowIP
	dialed        map[string]bool           // relay TCP yang sudah dibuka (cableFirst.DialTCP)
	custom        bool                      // sesi ini memakai setelan ICE sendiri (settings): ada kartu VPN yang ditahan
	cable         bool                      // kartu fisik PC ini sampai ke internet: ada alamat publik atau relay yang ditemukan lewat kartu itu
	route         string                    // nama VPN yang membawa rute bawaan PC ini; "" = bukan VPN
	warmed        map[string]bool           // alamat lawan di dalam jaringan pribadi yang sudah dipanaskan (warm)
	defRoute      func() netip.Addr         // alamat PC ini di rute bawaan; tes menggantinya
	warm          func(to string, on func() bool)
	decoy         func(ip string) int // soket pancingan di kartu VPN itu (decoySocket): portnya, 0 = tidak ada
	baited        bool                // pancingannya sudah dikirim
	waiting       int                 // soket kartu VPN yang menunggu dilepas (waitFree)
	said          bool                // "kandidat VPN ditahan" sudah dicatat di log
	freed         chan struct{}       // ditutup saat kandidat VPN dilepas atau dibuang

	relay    func() time.Duration // RTT tercepat lewat relay, 0 = belum ada yang berhasil; nil = tidak dibandingkan
	relayRTT time.Duration        // hasil relay terakhir, diukur watchRelay
	began    time.Time            // answer diterima
	sent     map[stunID]time.Time // pemeriksaan jalur yang dikirim lewat kartu VPN, selama masih dinilai
	fine     bool                 // jalur lewat kartu VPN diterima, atau waktu menilainya habis
	slow     bool                 // sudah dicatat di log bahwa relay lebih cepat
}

// stunID = nomor satu pemeriksaan jalur (STUN), sama di permintaan dan jawabannya.
type stunID [12]byte

// newVPNGate: hold = false (mode relay saja) atau PC tanpa kartu fisik = tidak ada yang ditahan.
func newVPNGate(tag string, ifs []netIface, hold bool, send, add func(webrtc.ICECandidateInit), done func() bool) *vpnGate {
	g := &vpnGate{tag: tag, ifs: ifs, send: send, add: add, done: done,
		wait: func(d time.Duration, f func()) { time.AfterFunc(d, f) },
		base: func() (transport.Net, error) { return stdnet.NewNet() }, defRoute: routeAddr, warm: warmTunnel, decoy: decoySocket}
	g.freed = make(chan struct{})
	if !hold || !hasPhysical(ifs) {
		g.state = holdReleased
		close(g.freed)
	}
	return g
}

// localCand: kandidat baru PC ini. typ seperti di candInfo, card = alamat kartunya (cardAddr).
func (g *vpnGate) localCand(typ, card string, c webrtc.ICECandidateInit) {
	via := localVPN(card, g.ifs)
	g.mu.Lock()
	baits := g.baitsLocked()
	held := via != "" && g.state != holdReleased
	if held && g.state == holdOn {
		g.heldLocked(via)
		g.local = append(g.local, c)
	}
	if !held {
		g.physical = g.physical || (typ == "host" && via == "")
		g.cable = g.cable || (typ != "host" && via == "")
	}
	g.mu.Unlock()
	if !held {
		g.send(c)
	}
	for _, ip := range baits {
		if d, ok := decoyCand(c, ip, g.decoy(ip)); ok {
			g.send(d)
		}
	}
}

// heldLocked mencatat sekali di log bahwa ada yang ditahan. Dipanggil dengan g.mu.
func (g *vpnGate) heldLocked(via string) {
	if !g.said {
		g.said = true
		log.Printf("%s: kandidat VPN ditahan (%s)", g.tag, via)
	}
}

// baitsLocked = alamat kartu VPN PC ini yang perlu dipancing, sekali per sesi, bersama kandidat pertama. Dipanggil dengan g.mu.
func (g *vpnGate) baitsLocked() (ips []string) {
	if g.baited || !g.custom || g.state != holdOn {
		return nil
	}
	g.baited = true
	for _, n := range g.ifs {
		for _, p := range n.Prefixes {
			if a := p.Addr(); n.VPN != "" && !a.IsLinkLocalUnicast() && len(ips) < warmMax {
				ips = append(ips, a.String())
			}
		}
	}
	return ips
}

// waitFree menunda pembukaan soket di kartu VPN sampai kandidat VPN dilepas. false = tidak akan dipakai: jalur fisik yang menang, atau sesinya
// berakhir.
func (g *vpnGate) waitFree(via string) bool {
	g.mu.Lock()
	if g.state == holdOn {
		g.heldLocked(via)
		g.waiting++
	}
	g.mu.Unlock()
	t := time.NewTicker(100 * time.Millisecond)
	defer t.Stop()
	for limit := time.Now().Add(vpnWaitMax); ; {
		g.mu.Lock()
		st := g.state
		g.mu.Unlock()
		switch {
		case st == holdReleased:
			return true
		case st == holdDropped, g.done != nil && g.done(), time.Now().After(limit):
			return false
		}
		select {
		case <-g.freed:
		case <-t.C:
		}
	}
}

// localDone: semua kandidat PC ini sudah terkumpul. Tanpa satu pun kandidat kartu fisik tidak ada yang perlu ditunggu.
func (g *vpnGate) localDone() {
	g.mu.Lock()
	physical := g.physical
	g.mu.Unlock()
	if !physical {
		g.release("tidak ada jalur fisik")
	}
}

// remoteCand: kandidat pengontrol. Alamat VPN-nya ikut ditahan: pion akan mencobanya dari kartu VPN PC ini. Nama .local
// diteruskan dan diingat: bila ternyata alamat VPN, allowIP menolaknya, dan release mencobanya lagi.
func (g *vpnGate) remoteCand(c webrtc.ICECandidateInit) {
	p := parseCand(c.Candidate)
	g.mu.Lock()
	switch {
	case g.state == holdOn && viaTunnel(p.Addr, g.ifs): // jenis apa pun: allowIP akan menolaknya
		if len(g.remote) < vpnHeldMax {
			g.remote = append(g.remote, c)
		}
		to := candUDP(c.Candidate)
		warm := g.custom && to != "" && !g.warmed[to] && len(g.warmed) < warmMax
		if warm {
			if g.warmed == nil {
				g.warmed = map[string]bool{}
			}
			g.warmed[to] = true
		}
		g.mu.Unlock()
		if warm {
			go g.warm(to, func() bool {
				g.mu.Lock()
				defer g.mu.Unlock()
				return g.state == holdOn
			})
		}
		return
	case g.state == holdOn && strings.HasSuffix(strings.ToLower(p.Addr), ".local") && len(g.names) < vpnHeldMax:
		g.names = append(g.names, c)
	case g.state == holdDropped && p.Typ == "host" && remoteVPN(p.Addr, g.ifs) != "":
		g.mu.Unlock()
		return
	}
	g.mu.Unlock()
	g.add(c)
}

// allowIP = saringan alamat lawan di dalam ICE. Pion memanggilnya setelah nama .local diterjemahkan, dan untuk alamat yang
// baru dikenal dari paket yang datang (prflx).
func (g *vpnGate) allowIP(ip net.IP) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.state != holdOn || !viaTunnel(ip.String(), g.ifs) {
		return true
	}
	g.refused = true
	return false
}

// answered: answer diterima, waktu tahan mulai berjalan.
func (g *vpnGate) answered() {
	g.mu.Lock()
	g.began = time.Now()
	watch := g.relay != nil && g.custom && g.state != holdDropped
	g.mu.Unlock()
	if watch {
		go g.watchRelay()
	}
	g.wait(vpnHoldFor, func() {
		if !g.done() {
			g.release("waktu habis")
			return
		}
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.state == holdOn {
			g.state, g.local, g.remote, g.names = holdDropped, nil, nil, nil
			close(g.freed)
		}
	})
}

func (g *vpnGate) release(why string) {
	g.mu.Lock()
	if g.state != holdOn {
		g.mu.Unlock()
		return
	}
	local, remote, own := g.local, g.remote, len(g.local)+g.waiting // soket yang menunggu menyusul sebagai kandidat baru
	if g.refused {
		remote = append(remote, g.names...)
	}
	g.state, g.local, g.remote, g.names = holdReleased, nil, nil, nil
	close(g.freed)
	g.mu.Unlock()
	if own+len(remote) > 0 {
		log.Printf("%s: kandidat VPN dilepas (%s): %d dari PC ini, %d dari pengontrol", g.tag, why, own, len(remote))
	}
	for _, c := range local {
		g.send(c)
	}
	for _, c := range remote {
		g.add(c)
	}
}

// offerFirst menahan kandidat PC ini sampai offer-nya terkirim. Pion mulai mengumpulkan kandidat begitu deskripsi lokal
// dipasang, jadi kandidat pertama (biasanya kabel atau Wi-Fi) bisa mendahului offer, dan pengontrol versi lama membuangnya.
type offerFirst struct {
	send func(webrtc.ICECandidateInit)

	mu   sync.Mutex // dipegang selama mengirim, supaya kandidat baru tidak menyalip yang ditahan
	sent bool
	held []webrtc.ICECandidateInit
}

func (o *offerFirst) cand(c webrtc.ICECandidateInit) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.sent {
		o.held = append(o.held, c)
		return
	}
	o.send(c)
}

// offerSent: offer sudah terkirim. Yang ditahan dikirim berurutan, dan yang datang kemudian langsung diteruskan.
func (o *offerFirst) offerSent() {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, c := range o.held {
		o.send(c)
	}
	o.sent, o.held = true, nil
}

// startOffer membuat offer, mengirimnya lewat sendOffer, lalu mengirim kandidat PC ini lewat gate. Offer selalu yang
// pertama terkirim.
func startOffer(pc *webrtc.PeerConnection, gate *vpnGate, sendOffer func(sdp string)) error {
	first := &offerFirst{send: gate.send}
	gate.send = first.cand
	pc.OnICECandidate(func(c *webrtc.ICECandidate) {
		if c == nil {
			gate.localDone()
			return
		}
		gate.localCand(c.Typ.String(), cardAddr(c), c.ToJSON())
	})
	offer, err := pc.CreateOffer(nil)
	if err == nil {
		err = pc.SetLocalDescription(offer)
	}
	if err != nil {
		return err
	}
	sendOffer(offer.SDP)
	first.offerSent()
	return nil
}

// settings = setelan ICE untuk sesi ini; custom = false: tidak ada yang perlu disaring, setelan biasa cukup.
func (g *vpnGate) settings() (se webrtc.SettingEngine, custom bool) {
	if g.state != holdOn || (len(g.ifs) > 0 && !hasVPN(g.ifs)) {
		return se, false
	}
	g.custom, g.route = true, localVPN(g.defRoute().String(), g.ifs)
	se.SetRelayAcceptanceMinWait(vpnRelayWait)
	se.SetRemoteIPFilter(g.allowIP)
	// Dengan saringan kartu, pion mencari alamat publik dan relay lewat satu soket per kartu. Tanpa saringan soketnya tidak terikat ke kartu
	// mana pun, dan Windows mengirimnya lewat rute bawaan: VPN-nya.
	se.SetInterfaceFilter(func(string) bool { return true })
	if n, err := g.base(); err != nil {
		log.Printf("jaringan: urutan kartu tidak diatur: %v", err)
	} else {
		se.SetNet(cableFirst{n, g})
	}
	return se, true
}

// cableFirst = jaringan mesin ini dengan kartu VPN di akhir daftar, urutan lainnya tetap, dan soket kartu VPN yang diam selama ditahan.
type cableFirst struct {
	transport.Net
	gate *vpnGate
}

func (n cableFirst) Interfaces() ([]*transport.Interface, error) {
	list, err := n.Net.Interfaces()
	list = slices.Clone(list)
	slices.SortStableFunc(list, func(a, b *transport.Interface) int { return cmp.Compare(n.rank(a), n.rank(b)) })
	return list, err
}

func (n cableFirst) rank(it *transport.Interface) int {
	addrs, _ := it.Addrs()
	for _, a := range addrs {
		if p, ok := a.(*net.IPNet); ok && localVPN(p.IP.String(), n.gate.ifs) != "" {
			return 1
		}
	}
	return 0
}

var errVPNHeld = errors.New("kartu VPN tidak dipakai sesi ini")

// ListenUDP: soket di kartu VPN baru dibuka saat kandidat VPN dilepas. Kartu fisik lebih dulu di daftarnya (Interfaces), jadi alamatnya sudah
// terkumpul semua sebelum yang ini menunggu.
func (n cableFirst) ListenUDP(network string, a *net.UDPAddr) (transport.UDPConn, error) {
	via := ""
	if a != nil {
		via = localVPN(a.IP.String(), n.gate.ifs)
	}
	if via == "" {
		return n.Net.ListenUDP(network, a)
	}
	if !n.gate.waitFree(via) {
		return nil, errVPNHeld
	}
	c, err := n.Net.ListenUDP(network, a)
	if err != nil {
		return c, err
	}
	return quietUDP{c, n.gate}, nil
}

var errRelayTwice = errors.New("relay TCP ini sudah dibuka")

// DialTCP: relay lewat TCP tidak diikat ke kartu, tetapi dengan saringan kartu pion membukanya sekali per alamat kartu. Semuanya lewat jalan
// yang sama, dan masing-masing memakai jatah relay di hub (relayPerUser): satu cukup.
func (n cableFirst) DialTCP(network string, l, r *net.TCPAddr) (transport.TCPConn, error) {
	n.gate.mu.Lock()
	twice := n.gate.dialed[r.String()]
	if n.gate.dialed == nil {
		n.gate.dialed = map[string]bool{}
	}
	n.gate.dialed[r.String()] = true
	n.gate.mu.Unlock()
	if twice {
		return nil, errRelayTwice
	}
	return n.Net.DialTCP(network, l, r)
}

// quietUDP = soket di kartu VPN. Jawaban yang jauh lebih lambat daripada relay hub dibuang (tooSlow): tanpa jawaban, pion tidak pernah memilih
// jalur itu. Selama kandidat VPN belum dilepas soketnya tidak memeriksa jalur; itu hanya terjadi bila soketnya datang dari luar (ICEUDPMux),
// karena yang dibuka di sini menunggu dilepas dulu.
type quietUDP struct {
	transport.UDPConn
	gate *vpnGate
}

func (c quietUDP) WriteTo(b []byte, to net.Addr) (int, error) {
	if iceCheck(b) && !c.gate.asking(b) {
		return len(b), nil
	}
	return c.UDPConn.WriteTo(b, to)
}

func (c quietUDP) ReadFrom(b []byte) (int, net.Addr, error) {
	for {
		n, from, err := c.UDPConn.ReadFrom(b)
		if err == nil && n >= 20 && b[0] == 1 && b[1] == 1 && c.gate.tooSlow(b) {
			continue
		}
		return n, from, err
	}
}

// iceCheck: permintaan Binding STUN yang membawa atribut (nama pengguna sesinya). Pencarian alamat publik tidak membawa apa pun.
func iceCheck(b []byte) bool { return len(b) > 20 && b[0] == 0 && b[1] == 1 }

// shutBy: sesinya lewat kartu VPN (cls), semua lalu lintas PC ini memang lewat VPN itu, dan kartu fisiknya tidak sampai ke internet: nama
// VPN-nya. Pengontrol memberi tahu orangnya (vpnNote di web/app.js). VPN kantor yang hanya membawa jaringan kantornya tidak termasuk.
func (g *vpnGate) shutBy(cls pathClass) string {
	if g == nil || cls != pathVPN {
		return ""
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.cable {
		return ""
	}
	return g.route
}

// candUDP = "alamat:port" kandidat UDP beralamat IP; "" = selain itu (nama .local, TCP).
func candUDP(line string) string {
	f := strings.Fields(line)
	if len(f) < 8 || !strings.EqualFold(f[2], "udp") {
		return ""
	}
	a, err := netip.ParseAddr(f[4])
	p, perr := strconv.ParseUint(f[5], 10, 16)
	if err != nil || perr != nil || p == 0 {
		return ""
	}
	return netip.AddrPortFrom(a, uint16(p)).String()
}

// Pancingan: alamat kartu VPN PC ini dengan port sebuah soket pembuang, dikirim ke pengontrol bersama kandidat pertama. Pengontrol mencobanya dan
// tidak pernah dijawab, tetapi kirimannya membuat jaringan pribadi itu (Tailscale, ZeroTier) mulai mencari jalan langsungnya, dua detik
// sebelum kandidat aslinya dilepas. Pengontrol versi mana pun melakukannya tanpa tahu. like = kandidat yang sedang dikirim.
func decoyCand(like webrtc.ICECandidateInit, ip string, port int) (webrtc.ICECandidateInit, bool) {
	if port == 0 {
		return like, false
	}
	p := strconv.Itoa(port)
	// Prioritas tertinggi: pengontrol mencobanya lebih dulu, jadi jaringan itu punya waktu paling panjang. Tidak pernah dijawab, jadi tidak
	// pernah terpilih. Nomornya (foundation) sama dengan portnya: dari situ pancingan dikenali.
	like.Candidate = "candidate:" + p + " 1 udp 2147483647 " + ip + " " + p + " typ host"
	return like, true
}

// decoySocket membuka soket di alamat kartu itu yang membuang apa pun yang datang, sampai kandidat aslinya pasti sudah dilepas. Tanpa soket,
// Windows menjawab tiap kiriman dengan "port tertutup".
func decoySocket(ip string) int {
	conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.ParseIP(ip)})
	if err != nil {
		return 0
	}
	go func() {
		defer guard("pancingan jalur")
		defer conn.Close()
		conn.SetReadDeadline(time.Now().Add(relayGrace))
		for b := make([]byte, 256); ; {
			if _, _, err := conn.ReadFrom(b); err != nil {
				return
			}
		}
	}()
	return conn.LocalAddr().(*net.UDPAddr).Port
}

// warmTunnel mengirim beberapa paket kecil ke alamat PC lain di dalam jaringan pribadi (Tailscale, ZeroTier) selama kandidatnya ditahan (on).
// Jaringan seperti itu baru mencari jalan langsungnya saat ada kiriman. Tanpa ini pemeriksaan pertama sesudah dilepas masih memutar lewat
// servernya, dan tooSlow memilih relay hub untuk seluruh sesi padahal jalan langsungnya terbuka sedetik kemudian. Paketnya indikasi STUN:
// tidak dijawab, dan penerimanya tidak berubah.
func warmTunnel(to string, on func() bool) {
	defer guard("pemanas jalur")
	c, err := net.Dial("udp", to)
	if err != nil {
		return
	}
	defer c.Close()
	for i := 0; i < int(vpnHoldFor/warmEvery)+1 && on(); i++ {
		c.Write(warmPacket())
		time.Sleep(warmEvery)
	}
}

// judging: jawaban lewat kartu VPN masih dibandingkan dengan relay. Dipanggil dengan g.mu.
func (g *vpnGate) judging() bool {
	if g.relay == nil || g.fine {
		return false
	}
	if time.Since(g.began) >= relayGrace {
		g.fine, g.sent = true, nil
		return false
	}
	return true
}

// watchRelay mengukur relay selama jawaban lewat kartu VPN masih dinilai. Di goroutine sendiri: soket yang membaca jawaban itu milik pion,
// dan dari sana pion tidak boleh ditanya (saat koneksinya gagal, pion menunggu pembaca itu selesai).
func (g *vpnGate) watchRelay() {
	defer guard("ukur relay")
	for {
		time.Sleep(relayEvery)
		g.mu.Lock()
		on := g.judging() && g.state != holdDropped
		g.mu.Unlock()
		if !on || (g.done != nil && g.done()) {
			return
		}
		if rtt := g.relay(); rtt > 0 {
			g.mu.Lock()
			g.relayRTT = rtt
			g.mu.Unlock()
		}
	}
}

// asking: pemeriksaan jalur b boleh dikirim lewat kartu VPN: kandidatnya sudah dilepas.
func (g *vpnGate) asking(b []byte) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.state != holdReleased {
		return false
	}
	if g.judging() {
		if g.sent == nil {
			g.sent = map[stunID]time.Time{}
		}
		g.sent[stunID(b[8:20])] = time.Now()
	}
	return true
}

// tooSlow: b menjawab pemeriksaan lewat kartu VPN, dan relay hub sudah terbukti jauh lebih cepat. Satu jawaban yang cukup cepat berarti
// jalur itu diterima seterusnya.
func (g *vpnGate) tooSlow(b []byte) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	at, known := g.sent[stunID(b[8:20])]
	if !known || !g.judging() {
		return false
	}
	delete(g.sent, stunID(b[8:20]))
	rtt, relay := time.Since(at), g.relayRTT
	if relay <= 0 || rtt < relay+relayFaster || rtt < relay*3/2 {
		g.fine, g.sent = true, nil
		return false
	}
	if !g.slow {
		g.slow = true
		log.Printf("%s: lewat kartu VPN %v, lewat relay %v: relay yang dipakai", g.tag, rtt.Round(time.Millisecond), relay.Round(time.Millisecond))
	}
	return true
}

// relayRTT = RTT tercepat di antara pasangan pc yang lewat relay dan sudah berhasil; 0 = belum ada.
func relayRTT(pc *webrtc.PeerConnection) (best time.Duration) {
	if pc == nil {
		return 0
	}
	all := pc.GetStats()
	relay := func(id string) bool {
		c, ok := all[id].(webrtc.ICECandidateStats)
		return ok && c.CandidateType == webrtc.ICECandidateTypeRelay
	}
	for _, s := range all {
		p, ok := s.(webrtc.ICECandidatePairStats)
		if !ok || p.State != webrtc.StatsICECandidatePairStateSucceeded || !relay(p.LocalCandidateID) && !relay(p.RemoteCandidateID) {
			continue
		}
		if rtt := pairRTT(p); rtt > 0 && (best == 0 || rtt < best) {
			best = rtt
		}
	}
	return best
}

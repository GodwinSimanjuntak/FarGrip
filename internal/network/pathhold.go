package network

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
	"sync/atomic"
	"time"

	"fargrip/internal/common"

	"github.com/pion/ice/v4"
	"github.com/pion/transport/v5"
	"github.com/pion/transport/v5/stdnet"
	"github.com/pion/webrtc/v4"
)

const (
	// VpnHoldFor dihitung sejak answer diterima. Lebih lama dari jeda 1 detik pion untuk kandidat prflx: alamat LAN
	// pengontrol yang mDNS-nya diblokir baru dikenal sebagai prflx.
	VpnHoldFor = 2 * time.Second
	// vpnRelayWait: pion mulai menerima relay 2 detik setelah answer, tepat saat kandidat VPN baru dilepas. Tanpa jeda
	// tambahan, PC yang hanya terjangkau lewat VPN selalu jatuh ke relay hub.
	vpnRelayWait = VpnHoldFor + 1500*time.Millisecond

	// vpnWaitMax: selama ini paling lama soket kartu VPN menunggu dilepas (waitFree). Sesinya sendiri berakhir jauh sebelum itu.
	vpnWaitMax = 2 * time.Minute

	vpnHeldMax = 64 // kandidat lawan yang diingat per sesi

	// Kabel tidak tersambung, dan relay hub sudah berhasil dicoba: jalur lewat kartu VPN hanya dipakai bila tidak jauh lebih lambat.
	// Tailscale dan ZeroTier yang tidak menemukan jalan langsung memutar lewat server mereka, sering ratusan ms.
	relayFaster = 40 * time.Millisecond // relay harus lebih cepat sebanyak ini ...
	// ... dan VPN-nya paling sedikit satu setengah kali relay. Sesudah relayGrace relay ternyata tidak juga dipakai: VPN diterima.
	relayGrace = vpnRelayWait + 1500*time.Millisecond
	relayEvery = 150 * time.Millisecond // jarak pengukuran relay selama itu

	// Yang sama untuk jalur baru sesi yang sudah jalan (Again). Gambar dan kendalinya sudah jalan lewat relay selama menunggu, sedangkan jalan
	// langsungnya butuh lebih lama untuk terbukti: kalau jalur yang mati itu Tailscale atau LAN, Chromium baru mencoba yang lain 2,5 detik sesudah
	// datanya berhenti, dan begitu Tailscale-nya ikut dicoba, yang berprioritas lebih rendah tidak dicobanya lagi.
	againHold  = 4 * time.Second
	againRelay = againHold + 1500*time.Millisecond
	againGrace = againRelay + 1500*time.Millisecond

	warmEvery = 350 * time.Millisecond // jarak paket pemanas (warmTunnel) selama kandidatnya ditahan
	warmMax   = 8                      // alamat yang dipanaskan per sesi
)

type holdState uint8

const (
	holdOn       holdState = iota // kandidat VPN ditahan
	holdReleased                  // dilepas, dan yang datang kemudian langsung diteruskan
	holdDropped                   // jalur fisik menang: kandidat VPN dibuang
)

// VpnGate menahan kandidat VPN satu sesi.
type VpnGate struct {
	Tag  string // awalan log
	Ifs  []NetIface
	Send func(webrtc.ICECandidateInit) // kirim kandidat PC ini ke pengontrol
	Add  func(webrtc.ICECandidateInit) // pakai kandidat pengontrol
	Done func() bool                   // sesi sudah tersambung lewat kartu selain VPN, atau sudah berakhir
	wait func(time.Duration, func())   // time.AfterFunc; tes memakai jam palsu
	base func() (transport.Net, error) // jaringan mesin ini; tes memakai kartu palsu

	mu       sync.Mutex
	state    holdState
	Physical bool // kandidat kartu fisik sudah dikirim
	local    []heldCand
	remote   []webrtc.ICECandidateInit
	names    []webrtc.ICECandidateInit // kandidat .local yang sudah diteruskan selama ditahan
	refused  bool                      // ada alamat yang ditolak allowIP
	dialed   map[string]bool           // relay TCP yang sudah dibuka (cableFirst.DialTCP)
	custom   bool                      // sesi ini memakai setelan ICE sendiri (settings): ada kartu VPN yang ditahan
	cable    bool                      // kartu fisik PC ini sampai ke internet: ada alamat publik atau relay yang ditemukan lewat kartu itu
	route    string                    // nama VPN yang membawa rute bawaan PC ini; "" = bukan VPN
	warmed   map[string]bool           // alamat lawan di dalam jaringan pribadi yang sudah dipanaskan (warm)
	defRoute func() netip.Addr         // alamat PC ini di rute bawaan; tes menggantinya
	warm     func(to string, on func() bool)
	decoy    func(ip string) int // soket pancingan di kartu VPN itu (decoySocket): portnya, 0 = tidak ada
	baited   bool                // pancingannya sudah dikirim
	waiting  int                 // soket kartu VPN yang menunggu dilepas (waitFree)
	said     bool                // "kandidat VPN ditahan" sudah dicatat di log
	freed    chan struct{}       // ditutup saat kandidat VPN dilepas atau dibuang
	shutBy   string              // VPN yang menutup kartu fisiknya: kartunya tidak ditahan lagi (shut)

	Relay    func() time.Duration // RTT tercepat lewat relay, 0 = belum ada yang berhasil; nil = tidak dibandingkan
	relayRTT time.Duration        // hasil relay terakhir, diukur watchRelay
	began    time.Time            // answer diterima
	sent     map[stunID]time.Time // pemeriksaan jalur yang dikirim lewat kartu VPN, selama masih dinilai
	fine     bool                 // jalur lewat kartu VPN diterima, atau waktu menilainya habis
	slow     bool                 // sudah dicatat di log bahwa relay lebih cepat

	late  []NetIface // daftar kartu untuk memutuskan apa yang ditahan: Ifs, dan di jalur baru VPN yang tidak perlu ditahan tampak seperti kartu biasa (Again)
	plain bool       // mode relay saja: tidak pernah menahan apa pun
	now   *gateNow   // penahan yang sedang berlaku untuk PeerConnection ini; nil = tanpa setelan sendiri

	offered map[string]bool // jenis dan kartu kandidat PC ini yang sudah dikirim (spare)
	relays  int             // alamat relay pengontrol yang sudah datang
	pending []func()        // ... dan yang menyusul (relayLater)
	sooner  func()          // relay boleh dipilih lebih awal: pion di jalur pertama (shut)
	mark    *checkMark      // prioritasnya di mata pengontrol; nil = aslinya

	// Hanya untuk jalur baru (Again):
	again   bool
	proven  bool          // ada jalur yang terbukti
	trip    time.Duration // offer sampai jawabannya datang: dua kali bolak-balik lewat hub
	Through func()        // dipanggil sekali saat itu. Yang dipakai selanjutnya bisa baru dipilih beberapa saat kemudian
	hurry   func()        // memendekkan jeda pion begitu jawabannya datang (Answering)
}

// gateNow = penahan yang sedang berlaku untuk satu PeerConnection. Setelan ICE-nya dipasang sekali, sedangkan tiap jalur baru (Again)
// memakai penahan baru dengan kartu jaringan yang ada saat itu.
type gateNow struct{ atomic.Pointer[VpnGate] }

// stunID = nomor satu pemeriksaan jalur (STUN), sama di permintaan dan jawabannya.
type stunID [12]byte

// NewVPNGate: hold = false (mode relay saja) atau PC tanpa kartu fisik = tidak ada yang ditahan.
func NewVPNGate(tag string, ifs []NetIface, hold bool, send, add func(webrtc.ICECandidateInit), done func() bool) *VpnGate {
	g := &VpnGate{Tag: tag, Ifs: ifs, late: ifs, plain: !hold, Send: send, Add: add, Done: done,
		wait: func(d time.Duration, f func()) { time.AfterFunc(d, f) },
		base: newFreshNet, defRoute: routeAddr, warm: warmTunnel, decoy: decoySocket}
	g.freed = make(chan struct{})
	if !hold || !hasPhysical(ifs) {
		g.state = holdReleased
		close(g.freed)
	}
	return g
}

// Again = penahan untuk jalur baru sesi yang sama (RestartOffer): kartu jaringan PC ini bisa sudah berganti. cable = jalur yang mati itu lewat
// kartu selain VPN. Kandidat VPN ditahan seperti saat sesinya dibuka, dan gambarnya tidak menunggu itu: sebelum ada jalur yang dipilih, kedua
// ujungnya sudah memakai yang pertama terbukti, termasuk relay hub.
//
// Yang tidak ditahan: VPN yang sekarang membawa semua lalu lintas PC ini, bila ia baru menyala atau memang sudah dipakai jalur yang mati itu.
// Kartu fisiknya lalu hampir pasti ditutup olehnya (Proton VPN).
//
// Send, Add, Done, Relay, dan Through diisi lagi pemanggilnya. Yang masih menunggu di penahan lama berhenti.
func (g *VpnGate) Again(ifs []NetIface, cable bool) *VpnGate {
	n := NewVPNGate(g.Tag, ifs, !g.plain, nil, nil, nil)
	n.again = true
	n.wait, n.base, n.defRoute, n.warm, n.decoy = g.wait, g.base, g.defRoute, g.warm, g.decoy
	g.mu.Lock()
	n.custom, n.now, n.mark = g.custom, g.now, g.mark
	if g.state == holdOn {
		g.state, g.local, g.remote, g.names = holdDropped, nil, nil, nil
		close(g.freed)
	}
	g.mu.Unlock()
	if n.route = LocalVPN(n.defRoute().String(), ifs); n.route != "" && (n.route != g.route || !cable) {
		n.late = passing(ifs, n.route)
	}
	if n.custom {
		n.now.Store(n)
	}
	if n.mark != nil {
		n.mark.pwd.Store(nil) // sampai jawabannya datang
		n.mark.prio.Add(markStep)
	}
	return n
}

// passing = daftar kartu ifs, dengan kartu VPN via tampak seperti kartu biasa.
func passing(ifs []NetIface, via string) []NetIface {
	ifs = slices.Clone(ifs)
	for i := range ifs {
		if ifs[i].VPN == via {
			ifs[i].VPN = ""
		}
	}
	return ifs
}

// Direct: kartu ini bukan VPN yang ditahan, jadi sesi yang tersambung lewat sana tidak perlu mencoba yang ditahan.
func (g *VpnGate) Direct(card string) bool { return g.heldBy(card) == "" }

// heldBy = VPN yang kartunya beralamat card dan masih perlu ditahan; "" = bukan.
func (g *VpnGate) heldBy(card string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return LocalVPN(card, g.late)
}

// heldCand = satu kandidat PC ini yang ditahan. via = VPN kartunya.
type heldCand struct {
	typ, via string
	c        webrtc.ICECandidateInit
}

// LocalCand: kandidat baru PC ini. typ seperti di CandInfo, card = alamat kartunya (CardAddr).
func (g *VpnGate) LocalCand(typ, card string, c webrtc.ICECandidateInit) {
	g.mu.Lock()
	via, own := LocalVPN(card, g.late), LocalVPN(card, g.Ifs) == ""
	baits := g.baitsLocked()
	held := via != "" && g.state != holdReleased
	if held && g.state == holdOn {
		g.heldLocked(via)
		g.local = append(g.local, heldCand{typ, via, c})
	}
	if !held {
		g.Physical = g.Physical || (typ == "host" && via == "")
		g.cable = g.cable || (typ != "host" && own)
	}
	spare := !held && g.spare(typ, card, own)
	g.mu.Unlock()
	c = g.mark.rank(typ, via, c)
	if !held {
		g.sendOr(spare, c)
	}
	for _, ip := range baits {
		if d, ok := decoyCand(c, ip, g.decoy(ip)); ok {
			g.sendOr(g.again, d)
		}
	}
}

// spareAfter: Chromium mencoba alamat PC ini satu per satu, 48 ms sekali, masing-masing dari soketnya sendiri dan dari tiap relay-nya, dan relay
// lebih dulu karena dari sana PC ini sudah mengetuk. Dengan Tailscale di PC ini ada sembilan alamat, dan jalan langsungnya baru dicoba sesudah
// 1,4 detik. Yang jarang berguna menyusul selama ini kemudian, kalau belum ada jalur yang dipilih.
const spareAfter = 700 * time.Millisecond

// spare: kandidat ini jarang berguna selama ada yang lain: alamat publik dan relay kedua lewat kartu yang sama, dan di jalur baru, selagi
// gambarnya berhenti, alamat di dalam VPN. Dipanggil dengan g.mu.
func (g *VpnGate) spare(typ, card string, own bool) bool {
	id := typ + " " + card
	twice := g.offered[id]
	if g.offered == nil {
		g.offered = map[string]bool{}
	}
	g.offered[id] = true
	return twice && typ != "host" || g.again && typ == "host" && !own
}

func (g *VpnGate) sendOr(later bool, c webrtc.ICECandidateInit) {
	if !later {
		g.Send(c)
		return
	}
	g.wait(spareAfter, func() {
		if !g.Done() {
			g.Send(c)
		}
	})
}

// heldLocked mencatat sekali di log bahwa ada yang ditahan. Dipanggil dengan g.mu.
func (g *VpnGate) heldLocked(via string) {
	if !g.said {
		g.said = true
		log.Printf("%s: kandidat VPN ditahan (%s)", g.Tag, via)
	}
}

// baitsLocked = alamat kartu VPN PC ini yang perlu dipancing, sekali per sesi, bersama kandidat pertama. Dipanggil dengan g.mu.
func (g *VpnGate) baitsLocked() (ips []string) {
	if g.baited || !g.custom || g.state != holdOn {
		return nil
	}
	g.baited = true
	for _, n := range g.late {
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
func (g *VpnGate) waitFree(via string) bool {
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
		st, through := g.state, g.shutBy == via
		g.mu.Unlock()
		switch {
		case st == holdReleased, through:
			return true
		case st == holdDropped, g.Done != nil && g.Done(), time.Now().After(limit):
			return false
		}
		select {
		case <-g.freed:
		case <-t.C:
		}
	}
}

// LocalDone: semua kandidat PC ini sudah terkumpul. Tanpa satu pun kandidat kartu fisik tidak ada yang perlu ditunggu.
func (g *VpnGate) LocalDone() {
	g.mu.Lock()
	physical := g.Physical
	g.mu.Unlock()
	if !physical {
		g.release("tidak ada jalur fisik")
	}
}

// RemoteCand: kandidat pengontrol. Relay-nya menyusul sesudah relayLater: PC ini mengetuk tiap alamat itu dari semua soketnya, dan Chromium menjawab
// semuanya satu per satu sebelum mencoba jalan langsungnya. Tidak ada yang lebih lambat karenanya, sebab relay baru boleh dipilih jauh sesudah
// itu. Di jalur baru gambarnya jalan lewat relay selama menunggu, jadi yang pertama langsung dipakai, dan hanya yang berikutnya menyusul.
func (g *VpnGate) RemoteCand(c webrtc.ICECandidateInit) {
	p := ParseCand(c.Candidate)
	if p.Typ == "relay" && !g.plain {
		g.mu.Lock()
		g.relays++
		later := !g.again || g.relays > 1
		if later = later && g.shutBy == ""; later {
			g.pending = append(g.pending, func() { g.remoteCand(c, p) })
		}
		g.mu.Unlock()
		if later {
			g.wait(relayLater, g.relaysNow)
			return
		}
	}
	g.remoteCand(c, p)
}

// relaysNow memakai relay pengontrol yang menyusul, kalau belum ada jalur yang dipilih.
func (g *VpnGate) relaysNow() {
	g.mu.Lock()
	list := g.pending
	g.pending = nil
	g.mu.Unlock()
	if g.Done() {
		return
	}
	for _, add := range list {
		add()
	}
}

// relayLater: lebih pendek dari sedetik. Chromium sendiri juga mengetuk lewat relay-nya, dan sampai kandidatnya tiba pion mengira itu alamat biasa
// (prflx), yang sesudah sedetik boleh dipilih.
const relayLater = 700 * time.Millisecond

// remoteCand: alamat VPN pengontrol ikut ditahan: pion akan mencobanya dari kartu VPN PC ini. Nama .local diteruskan dan diingat: bila ternyata
// alamat VPN, allowIP menolaknya, dan release mencobanya lagi.
func (g *VpnGate) remoteCand(c webrtc.ICECandidateInit, p CandInfo) {
	g.mu.Lock()
	switch {
	case g.state == holdOn && viaTunnel(p.Addr, g.late): // jenis apa pun: allowIP akan menolaknya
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
	case g.state == holdDropped && p.Typ == "host" && remoteVPN(p.Addr, g.late) != "":
		g.mu.Unlock()
		return
	}
	g.mu.Unlock()
	g.Add(c)
}

// allowIP = saringan alamat lawan di dalam ICE. Pion memanggilnya setelah nama .local diterjemahkan, dan untuk alamat yang
// baru dikenal dari paket yang datang (prflx).
func (g *VpnGate) allowIP(ip net.IP) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.state != holdOn || !viaTunnel(ip.String(), g.late) {
		return true
	}
	g.refused = true
	return false
}

// Answered: answer diterima, waktu tahan mulai berjalan.
func (g *VpnGate) Answered() {
	g.mu.Lock()
	g.began = time.Now()
	watch := g.Relay != nil && g.custom && g.state != holdDropped && hasVPN(g.late)
	full := g.route != "" && slices.ContainsFunc(g.late, func(n NetIface) bool { return n.VPN == g.route })
	g.mu.Unlock()
	if watch {
		go g.watchRelay()
	}
	hold := VpnHoldFor
	if g.again {
		hold = againHold
	}
	if full { // di jalur baru pun: VPN yang diganti beberapa kali berturut-turut bisa dikira sudah menyala sejak tadi (Again)
		g.wait(ShutWait, g.shut)
	}
	g.wait(hold, func() {
		if !g.Done() {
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

// ShutWait: selama ini sejak jawabannya datang, server STUN dan relay masih ditunggu menjawab lewat kartu fisik PC ini. Ditanyanya sudah sejak
// offer-nya dikirim, dua kali bolak-balik lewat hub lebih dulu.
const ShutWait = 300 * time.Millisecond

// shut: VPN yang membawa semua lalu lintas PC ini ternyata menutup kartu fisiknya (Proton VPN), karena tidak satu pun server menjawab lewat sana.
// Menahan kandidat di kartu VPN itu lebih lama tidak ada gunanya, begitu juga menunggu jalan langsung lewat kabel sebelum memakai relay. VPN lain
// (Tailscale) tetap ditahan: kalau memutar lewat servernya sendiri, ia tidak boleh mendahului relay.
func (g *VpnGate) shut() {
	g.mu.Lock()
	if g.state != holdOn || g.cable || g.Done != nil && g.Done() {
		g.mu.Unlock()
		return
	}
	g.shutBy, g.late = g.route, passing(g.late, g.route)
	var now []heldCand
	g.local = slices.DeleteFunc(g.local, func(h heldCand) bool {
		if h.via == g.shutBy {
			now = append(now, h)
		}
		return h.via == g.shutBy
	})
	sooner := g.sooner
	g.mu.Unlock()
	log.Printf("%s: %s menutup kartu fisik PC ini, jadi jalurnya lewat VPN itu atau relay", g.Tag, g.shutBy)
	for _, h := range now {
		g.Send(g.mark.rank(h.typ, "", h.c))
	}
	g.relaysNow()
	if sooner != nil {
		sooner()
	}
}

func (g *VpnGate) release(why string) {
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
		log.Printf("%s: kandidat VPN dilepas (%s): %d dari PC ini, %d dari pengontrol", g.Tag, why, own, len(remote))
	}
	for _, h := range local {
		g.Send(g.mark.rank(h.typ, h.via, h.c))
	}
	for _, c := range remote {
		g.Add(c)
	}
}

// OfferFirst menahan kandidat PC ini sampai offer-nya terkirim. Pion mulai mengumpulkan kandidat begitu deskripsi lokal
// dipasang, jadi kandidat pertama (biasanya kabel atau Wi-Fi) bisa mendahului offer, dan pengontrol versi lama membuangnya.
type OfferFirst struct {
	Send func(webrtc.ICECandidateInit)

	mu   sync.Mutex // dipegang selama mengirim, supaya kandidat baru tidak menyalip yang ditahan
	sent bool
	held []webrtc.ICECandidateInit
}

func (o *OfferFirst) Cand(c webrtc.ICECandidateInit) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.sent {
		o.held = append(o.held, c)
		return
	}
	o.Send(c)
}

// OfferSent: offer sudah terkirim. Yang ditahan dikirim berurutan, dan yang datang kemudian langsung diteruskan.
func (o *OfferFirst) OfferSent() {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, c := range o.held {
		o.Send(c)
	}
	o.sent, o.held = true, nil
}

// StartOffer membuat offer, mengirimnya lewat sendOffer, lalu mengirim kandidat PC ini lewat gate. Offer selalu yang
// pertama terkirim.
func StartOffer(pc *webrtc.PeerConnection, gate *VpnGate, sendOffer func(sdp string)) error {
	return offer(pc, gate, nil, sendOffer)
}

func offer(pc *webrtc.PeerConnection, gate *VpnGate, how *webrtc.OfferOptions, sendOffer func(sdp string)) error {
	first := &OfferFirst{Send: gate.Send}
	gate.Send = first.Cand
	pc.OnICECandidate(func(c *webrtc.ICECandidate) {
		if c == nil {
			gate.LocalDone()
			return
		}
		gate.LocalCand(c.Typ.String(), CardAddr(c), c.ToJSON())
	})
	offer, err := pc.CreateOffer(how)
	// Offer sebelumnya bisa belum dijawab: jaringannya berganti lagi selagi jalur barunya dicari. Pion tidak bisa mencabutnya, dan yang ini sama
	// saja kecuali jalurnya, yang sudah diganti CreateOffer: jawabannya berlaku untuk keduanya.
	if err == nil && (how == nil || pc.SignalingState() == webrtc.SignalingStateStable) {
		err = pc.SetLocalDescription(offer)
	}
	if err != nil {
		return err
	}
	if how == nil {
		gate.mu.Lock()
		gate.sooner = func() { relaySooner(pc, gate.Tag) }
		gate.mu.Unlock()
	}
	sendOffer(offer.SDP)
	first.OfferSent()
	return nil
}

// relaySooner: relay boleh dipilih 1,5 detik sesudah kartu fisiknya ternyata ditutup, bukan 1,5 detik sesudah VpnHoldFor. Ditulis langsung ke agen
// ICE pion, seperti quicken.
func relaySooner(pc *webrtc.PeerConnection, tag string) {
	a, err := iceAgent(pc)
	if err == nil {
		err = a.UpdateOptions(func(a *ice.Agent) error {
			r, err := inside[time.Duration](a, "relayAcceptanceMinWait")
			if err == nil {
				*r = min(*r, ShutWait+vpnRelayWait-VpnHoldFor)
			}
			return err
		})
	}
	if err != nil {
		log.Printf("%s: relay dipilih dengan jeda yang biasa: %v", tag, err)
	}
}

// pairTries = pemeriksaan per pasangan sebelum dianggap mati. Bawaan pion 7, 200 ms sekali: habis dalam 1,4 detik, dan yang sudah dianggap mati tidak
// pernah dicoba lagi. Router pengontrol baru menerima pemeriksaannya sesudah Chromium sendiri mencoba pasangan itu, dan gilirannya bisa baru tiba
// sesudah itu (spareAfter): jalan langsungnya ada, tetapi sesinya menetap di relay atau Tailscale.
const pairTries = 100

// SessionSettings = setelan ICE untuk sesi yang jalurnya bisa diperbarui (Again): alamat dan pemeriksaannya memakai prioritasnya sendiri.
// custom seperti Settings.
func (g *VpnGate) SessionSettings() (se webrtc.SettingEngine, custom bool) {
	g.mark = &checkMark{}
	g.mark.prio.Store(markFirst)
	if se, custom = g.Settings(); !custom {
		se = plainSettings(g.mark)
	}
	return se, custom
}

// Settings = setelan ICE untuk sesi ini; custom = false: tidak ada yang perlu disaring, setelan biasa cukup.
func (g *VpnGate) Settings() (se webrtc.SettingEngine, custom bool) {
	if g.state != holdOn || (len(g.Ifs) > 0 && !hasVPN(g.Ifs)) {
		return se, false
	}
	g.route = LocalVPN(g.defRoute().String(), g.Ifs)
	now := g.own()
	se.SetRelayAcceptanceMinWait(vpnRelayWait)
	se.SetICEMaxBindingRequests(pairTries)
	se.SetRemoteIPFilter(now.allowIP)
	se.SetInterfaceFilter(everyCard)
	if n, err := g.base(); err != nil {
		log.Printf("jaringan: urutan kartu tidak diatur: %v", err)
	} else {
		se.SetNet(cableFirst{n, now})
	}
	return se, true
}

// everyCard: dengan saringan kartu, pion mencari alamat publik dan relay lewat satu soket per kartu. Tanpa saringan soketnya tidak terikat ke
// kartu mana pun, dan Windows mengirimnya lewat rute bawaan: VPN-nya.
func everyCard(string) bool { return true }

// own: mulai sekarang agen ICE sesi ini mengikuti penahannya.
func (g *VpnGate) own() *gateNow {
	g.custom, g.now = true, &gateNow{}
	g.now.Store(g)
	return g.now
}

func (n *gateNow) allowIP(ip net.IP) bool { return n.Load().allowIP(ip) }

// freshNet = jaringan mesin ini dengan daftar kartu yang ada saat ditanyakan. Bawaan pion menyimpannya sejak sesinya dibuka, padahal jalur baru
// (RestartOffer) justru dicari karena kartunya berganti: tanpa ini alamat di kartu yang baru menyala tidak pernah dicoba.
type freshNet struct {
	transport.Net
	mu   sync.Mutex
	at   time.Time
	list []*transport.Interface
}

func newFreshNet() (transport.Net, error) {
	n, err := stdnet.NewNet()
	if err != nil {
		return nil, err
	}
	return &freshNet{Net: n}, nil
}

// Interfaces: tiap kali mencari jalur, pion menanyakannya tiga atau empat kali hampir bersamaan. Dibaca sekali saja.
func (n *freshNet) Interfaces() ([]*transport.Interface, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if time.Since(n.at) > 300*time.Millisecond {
		now, err := stdnet.NewNet()
		if err != nil {
			return n.Net.Interfaces()
		}
		if n.list, err = now.Interfaces(); err != nil {
			return nil, err
		}
		n.at = time.Now()
	}
	return slices.Clone(n.list), nil
}

// plainSettings = setelan ICE untuk sesi yang tidak menahan apa pun (Settings: custom = false).
func plainSettings(m *checkMark) (se webrtc.SettingEngine) {
	se.SetICEMaxBindingRequests(pairTries)
	if n, err := newFreshNet(); err != nil {
		log.Printf("jaringan: daftar kartu sesi tidak ikut berganti: %v", err)
	} else {
		se.SetNet(markNet{n, m})
	}
	return se
}

// cableFirst = jaringan mesin ini dengan kartu VPN di akhir daftar, yang ditahan paling belakang, urutan lainnya tetap, dan soket kartu VPN yang
// diam selama ditahan.
type cableFirst struct {
	transport.Net
	now *gateNow
}

func (n cableFirst) Interfaces() ([]*transport.Interface, error) {
	list, err := n.Net.Interfaces()
	list = slices.Clone(list)
	slices.SortStableFunc(list, func(a, b *transport.Interface) int { return cmp.Compare(n.rank(a), n.rank(b)) })
	return list, err
}

func (n cableFirst) rank(it *transport.Interface) int {
	addrs, _ := it.Addrs()
	gate := n.now.Load()
	for _, a := range addrs {
		if p, ok := a.(*net.IPNet); ok && LocalVPN(p.IP.String(), gate.Ifs) != "" {
			if gate.Direct(p.IP.String()) {
				return 1
			}
			return 2
		}
	}
	return 0
}

var errVPNHeld = errors.New("kartu VPN tidak dipakai sesi ini")

// ListenUDP: soket di kartu VPN baru dibuka saat kandidat VPN dilepas. Kartu fisik lebih dulu di daftarnya (Interfaces), jadi alamatnya sudah
// terkumpul semua sebelum yang ini menunggu.
func (n cableFirst) ListenUDP(network string, a *net.UDPAddr) (transport.UDPConn, error) {
	via, gate := "", n.now.Load()
	if a != nil {
		via = gate.heldBy(a.IP.String())
	}
	if via != "" {
		if !gate.waitFree(via) {
			return nil, errVPNHeld
		}
		via = gate.heldBy(a.IP.String()) // bisa tidak ditahan lagi (shut)
	}
	c, err := n.Net.ListenUDP(network, a)
	if err != nil {
		return c, err
	}
	if via == "" {
		return marked(c, a, gate.mark, 0), nil
	}
	return quietUDP{marked(c, a, gate.mark, markVPN), gate}, nil
}

var errRelaySpare = errors.New("relay PC ini tidak dibutuhkan")

// relayAfter: di jalur baru relay PC ini sendiri baru dibuka bila selama ini sesudah jawabannya datang belum ada jalur yang terbukti. Relay
// pengontrolnya biasanya sudah cukup, dan pion menghentikan semua pemeriksaannya tiap kali relay di sini meminta izin untuk satu alamat: satu
// kali bolak-balik ke hub, lima sampai sepuluh kali berturut-turut. Lewat server VPN yang jauh semuanya lebih lama terbukti.
func relayAfter(trip time.Duration) time.Duration {
	return min(max(4*trip, 500*time.Millisecond), 1500*time.Millisecond)
}

// wantRelay menunggu sampai jelas bahwa relay PC ini dibutuhkan. false = tidak.
func (g *VpnGate) wantRelay() bool {
	for limit := time.Now().Add(vpnWaitMax); g.again && !g.plain; time.Sleep(20 * time.Millisecond) {
		g.mu.Lock()
		proven, began, after := g.proven, g.began, relayAfter(g.trip)
		g.mu.Unlock()
		switch {
		case proven, g.now != nil && g.now.Load() != g, g.Done != nil && g.Done(), time.Now().After(limit):
			return false
		case !began.IsZero() && time.Since(began) > after:
			return true
		}
	}
	return true
}

// ListenPacket: pion memakainya hanya untuk relay lewat UDP.
func (n cableFirst) ListenPacket(network, addr string) (net.PacketConn, error) {
	if !n.now.Load().wantRelay() {
		return nil, errRelaySpare
	}
	return n.Net.ListenPacket(network, addr)
}

var errRelayTwice = errors.New("relay TCP ini sudah dibuka")

// DialTCP: relay lewat TCP tidak diikat ke kartu, tetapi dengan saringan kartu pion membukanya sekali per alamat kartu. Semuanya lewat jalan
// yang sama, dan masing-masing memakai jatah relay di hub (relayPerUser): satu cukup.
func (n cableFirst) DialTCP(network string, l, r *net.TCPAddr) (transport.TCPConn, error) {
	gate := n.now.Load()
	if !gate.wantRelay() {
		return nil, errRelaySpare
	}
	gate.mu.Lock()
	twice := gate.dialed[r.String()]
	if gate.dialed == nil {
		gate.dialed = map[string]bool{}
	}
	gate.dialed[r.String()] = true
	gate.mu.Unlock()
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
	gate *VpnGate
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

// ShutBy: sesinya lewat kartu VPN (cls), semua lalu lintas PC ini memang lewat VPN itu, dan kartu fisiknya tidak sampai ke internet: nama
// VPN-nya. Pengontrol memberi tahu orangnya (vpnNote di web/app.js). VPN kantor yang hanya membawa jaringan kantornya tidak termasuk.
func (g *VpnGate) ShutBy(cls pathClass) string {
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
		defer common.Guard("pancingan jalur")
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
	defer common.Guard("pemanas jalur")
	c, err := net.Dial("udp", to)
	if err != nil {
		return
	}
	defer c.Close()
	for i := 0; i < int(VpnHoldFor/warmEvery)+1 && on(); i++ {
		c.Write(warmPacket())
		time.Sleep(warmEvery)
	}
}

// judging: jawaban lewat kartu VPN masih dibandingkan dengan relay. Dipanggil dengan g.mu.
func (g *VpnGate) judging() bool {
	if g.Relay == nil || g.fine {
		return false
	}
	grace := relayGrace
	if g.again {
		grace = againGrace
	}
	if time.Since(g.began) >= grace {
		g.fine, g.sent = true, nil
		return false
	}
	return true
}

// watchRelay mengukur relay selama jawaban lewat kartu VPN masih dinilai. Di goroutine sendiri: soket yang membaca jawaban itu milik pion,
// dan dari sana pion tidak boleh ditanya (saat koneksinya gagal, pion menunggu pembaca itu selesai).
func (g *VpnGate) watchRelay() {
	defer common.Guard("ukur relay")
	for {
		time.Sleep(relayEvery)
		g.mu.Lock()
		on := g.judging() && g.state != holdDropped
		g.mu.Unlock()
		if !on || (g.Done != nil && g.Done()) {
			return
		}
		if rtt := g.Relay(); rtt > 0 {
			g.mu.Lock()
			g.relayRTT = rtt
			g.mu.Unlock()
		}
	}
}

// asking: pemeriksaan jalur b boleh dikirim lewat kartu VPN: kandidatnya sudah dilepas.
func (g *VpnGate) asking(b []byte) bool {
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
func (g *VpnGate) tooSlow(b []byte) bool {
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
		log.Printf("%s: lewat kartu VPN %v, lewat relay %v: relay yang dipakai", g.Tag, rtt.Round(time.Millisecond), relay.Round(time.Millisecond))
	}
	return true
}

// RelayRTT = RTT tercepat di antara pasangan pc yang lewat relay dan sudah berhasil; 0 = belum ada.
func RelayRTT(pc *webrtc.PeerConnection) (best time.Duration) {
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
		if rtt := PairRTT(p); rtt > 0 && (best == 0 || rtt < best) {
			best = rtt
		}
	}
	return best
}

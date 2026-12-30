package relay

// Relay TURN bawaan hub (opsi -relay, mode server): perantara bila dua PC tidak bisa tersambung langsung
// (NAT ketat, sebagian jaringan seluler/kantor). Isi sesi tetap terenkripsi DTLS dari ujung ke ujung; relay
// hanya meneruskan paket.
//
// Orang asing bisa mendaftarkan PC karangan lalu menyambung ke dirinya sendiri, jadi mendapat kunci relay saja tidak boleh
// berarti apa-apa (KAM-15):
//   - kuncinya tidak dibagikan lewat /api/ice. Hub menyelipkannya ke pesan sambung: ke host yang menerima
//     permintaan ("connect") dan ke pengontrol setelah host memverifikasinya ("offer"). Tiap kunci khusus satu
//     sisi satu sesi, hanya berlaku selagi sesi itu ada di hub atau relaynya masih dipakai, dan paling lama 24 jam;
//   - yang diteruskan hanya sambungan WebRTC: ke tujuan yang belum menjawab dengan pesan ICE bertanda tangan hanya pesan ICE, paling
//     banyak relayKnocks per tujuan dan relayKnockHz per detik per alamat pengirim, jadi relay tidak bisa dipakai membanjiri orang
//     lain atau sebagai proxy UDP;
//   - lalu lintas dibatasi per sesi, per alamat, dan seluruhnya; begitu juga alokasi dan sambungan TCP ke relay;
//   - relay tidak meneruskan ke alamat privat/lokal (jaringan dalam VPS), ke IP VPS sendiri hanya ke port
//     relay (dua sisi yang sama-sama lewat relay), dan alokasi TCP (RFC 6062, tidak dipakai WebRTC) ditolak.

import (
	"cmp"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"fargrip/internal/proto"

	"github.com/pion/logging"
	"github.com/pion/turn/v5"
)

const (
	RelayRealm    = "bebasdesk"
	relayCredLife = 24 * time.Hour
	relayPerUser  = 18 // alokasi aktif per kunci: browser memakai dua (UDP, TCP) per kartu jaringan untuk tiap sambungan; lihat TestRelayRoomForLending
	relayPerIP    = 64 // alokasi aktif per alamat IP sumber (mis. satu kantor di balik satu IP publik)

	RelayMbps     = 300 // lalu lintas seluruh relay (-relay-mbps), satu sesi, dan satu alamat; dua arah dijumlahkan
	relaySessMbps = 50
	relayAddrMbps = 100

	relayKnocks  = 600  // paket ICE ke satu tujuan yang belum menjawab: pemeriksaan ICE selama ±30 detik
	relayKnockHz = 100  // begitu juga dari satu alamat ke semua tujuannya, per detik, juga sesudah alokasinya diganti,
	relayKnockUp = 3000 // dengan cadangan sebanyak ini
	relayPeers   = 64   // tujuan yang diingat per alokasi
	relayBusy    = 16   // alokasi per alamat selama tiga perempat port relay sudah terpakai

	relayTCP      = 2000 // sambungan TCP ke relay, seluruhnya dan per alamat
	relayTCPPerIP = 64
)

var (
	relayIdle     = 12 * time.Minute // sambungan TCP yang diam selama ini ditutup; alokasi yang hidup diperbarui tiap beberapa menit
	relayTCPEmpty = 30 * time.Second // yang belum juga membuka relay
)

var errRelayTCP = errors.New("alokasi TCP tidak didukung")

// RelayConfig = pengaturan relay dari flag hub.
type RelayConfig struct {
	Listen string // mis. ":3478" (UDP dan TCP)
	IP     string // IP publik yang diumumkan; kosong = dicari di kartu jaringan
	Ports  string // rentang port relay UDP, mis. "50000-50999"
	Mbps   int    // lalu lintas seluruh relay; 0 = RelayMbps

	Alive     func(sid string) bool // lihat RelayServer
	AllowPeer func(net.IP) bool     // nil = RelayPeerOK; uji melonggarkannya untuk alamat loopback
}

type RelayServer struct {
	srv              *turn.Server
	urls             []string
	secret           string // acak tiap hub mulai, dan tidak pernah sama dengan rahasia coturn, yang kuncinya terbuka di /api/ice
	Ip               net.IP
	minPort, maxPort int
	allowPeer        func(net.IP) bool
	check            turn.AuthHandler      // tanda tangan dan umur kuncinya
	alive            func(sid string) bool // sesi ini masih ada di hub; nil = tidak diperiksa (uji)

	mu      sync.Mutex
	perUser map[string]int // alokasi aktif per kunci
	perIP   map[string]int // alokasi aktif per alamat IP sumber
	conns   map[int]*relayConn
	total   relayBucket
	sess    map[string]*relayBucket // per sesi dan per alamat; tetap ada sampai terisi lagi, jadi melepas relaynya tidak mengembalikan jatah
	addrs   map[string]*relayBucket
	knocks  map[string]*relayBucket // paket ICE ke tujuan yang belum menjawab, per alamat
	tidied  time.Time
	tcp     int
	tcpIP   map[string]int
	tcpUsed map[string]bool // alamat TCP (IP dan port) yang sudah membuka relay
}

// StartRelay menjalankan server TURN di c.Listen (UDP dan TCP).
func StartRelay(c RelayConfig) (*RelayServer, error) {
	lo, hi, err := parseRelayPorts(c.Ports)
	if err != nil {
		return nil, err
	}
	var ip net.IP
	if c.IP != "" {
		if ip = net.ParseIP(strings.TrimSpace(c.IP)).To4(); ip == nil {
			return nil, fmt.Errorf("-relay-ip %q bukan alamat IPv4", c.IP)
		}
	} else if ip = publicIPv4(); ip == nil {
		return nil, errors.New("IP publik VPS tidak ditemukan di kartu jaringan (VPS di balik NAT?); isi -relay-ip dengan IP publiknya")
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	r := &RelayServer{secret: hex.EncodeToString(b), Ip: ip, minPort: lo, maxPort: hi, allowPeer: c.AllowPeer, alive: c.Alive,
		perUser: map[string]int{}, perIP: map[string]int{}, conns: map[int]*relayConn{}, sess: map[string]*relayBucket{},
		addrs: map[string]*relayBucket{}, knocks: map[string]*relayBucket{}, tcpIP: map[string]int{}, tcpUsed: map[string]bool{},
		total: newRelayBucket(cmp.Or(c.Mbps, RelayMbps))}
	if r.allowPeer == nil {
		r.allowPeer = RelayPeerOK
	}
	udp, err := net.ListenPacket("udp4", c.Listen)
	if err != nil {
		return nil, err
	}
	tcp, err := net.Listen("tcp4", c.Listen)
	if err != nil {
		udp.Close()
		return nil, err
	}
	gen := &relayGen{r: r, RelayAddressGeneratorPortRange: &turn.RelayAddressGeneratorPortRange{
		RelayAddress: ip, Address: "0.0.0.0", MinPort: uint16(lo), MaxPort: uint16(hi)}}
	quiet := logging.NewDefaultLeveledLoggerForScope("turn", logging.LogLevelDisabled, io.Discard)
	r.check = turn.LongTermTURNRESTAuthHandler(r.secret, quiet) // kunci salah/kedaluwarsa: ditolak tanpa mengotori log
	r.srv, err = turn.NewServer(turn.ServerConfig{
		Realm:        RelayRealm,
		AuthHandler:  r.auth,
		QuotaHandler: r.quota,
		EventHandler: turn.EventHandler{OnAllocationCreated: r.created, OnAllocationDeleted: r.deleted, OnPermissionCreated: r.permitted},
		LoggerFactory: &logging.DefaultLoggerFactory{Writer: log.Writer(), DefaultLogLevel: logging.LogLevelError,
			ScopeLevels: map[string]logging.LogLevel{}},
		PacketConnConfigs: []turn.PacketConnConfig{{PacketConn: udp, RelayAddressGenerator: gen, PermissionHandler: r.permit}},
		ListenerConfigs:   []turn.ListenerConfig{{Listener: &relayListener{tcp, r}, RelayAddressGenerator: gen, PermissionHandler: r.permit}},
	})
	if err != nil {
		udp.Close()
		tcp.Close()
		return nil, err
	}
	r.urls = []string{
		fmt.Sprintf("turn:%s:%d?transport=udp", ip, udp.LocalAddr().(*net.UDPAddr).Port),
		fmt.Sprintf("turn:%s:%d?transport=tcp", ip, tcp.Addr().(*net.TCPAddr).Port),
	}
	return r, nil
}

func (r *RelayServer) Close() error { return r.srv.Close() }

// Creds = kunci sementara (format TURN REST API) untuk satu sisi satu sesi; tag tanpa ":".
func (r *RelayServer) Creds(tag string) proto.ICEServer {
	user, pass, _ := turn.GenerateLongTermTURNRESTCredentials(r.secret, tag, relayCredLife)
	return proto.ICEServer{URLs: append([]string(nil), r.urls...), Username: user, Credential: pass}
}

// auth: kuncinya sah, dan sesinya masih ada di hub atau relaynya sedang dipakai. Yang kedua untuk sesi yang jalan terus selagi
// sambungan ke hub-nya terputus: alokasinya masih harus diperbarui.
func (r *RelayServer) auth(ra *turn.RequestAttributes) (string, []byte, bool) {
	tag, key, ok := r.check(ra)
	if !ok || r.alive == nil {
		return tag, key, ok
	}
	sid := relaySID(tag)
	r.mu.Lock()
	used := r.sess[sid] != nil && r.sess[sid].n > 0
	r.mu.Unlock()
	return tag, key, used || r.alive(sid)
}

// relaySID = ID sesi hub dari tag kunci ("h-" sisi host, "c-" sisi pengontrol).
func relaySID(tag string) string {
	_, sid, _ := strings.Cut(tag, "-")
	return sid
}

func (r *RelayServer) permit(_ net.Addr, peer net.IP) bool { return r.allowPeer(peer) }

// peerAddrOK: tujuan paket relay. Ke IP VPS sendiri hanya ke port relay lain (dua sisi sama-sama lewat relay),
// bukan ke layanan lain di VPS (SSH, hub, DNS).
func (r *RelayServer) peerAddrOK(ip net.IP, port int) bool {
	if !r.allowPeer(ip) {
		return false
	}
	return !ip.Equal(r.Ip) || (port >= r.minPort && port <= r.maxPort)
}

func (r *RelayServer) quota(user, _ string, src net.Addr) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	most := relayPerIP
	if len(r.conns) >= (r.maxPort-r.minPort+1)*3/4 { // hampir habis: beberapa alamat tidak boleh menahan sisanya
		most = relayBusy
	}
	return r.perUser[user] < relayPerUser && r.perIP[addrIP(src)] < most
}

func (r *RelayServer) created(src, _ net.Addr, _, user, _ string, relay net.Addr, _ int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	sid, ip := relaySID(user), addrIP(src)
	r.perUser[user]++
	r.perIP[ip]++
	r.tidy(time.Now())
	r.sess[sid] = r.sess[sid].hold(newRelayBucket(relaySessMbps))
	r.addrs[ip] = r.addrs[ip].hold(newRelayBucket(relayAddrMbps))
	r.knocks[ip] = r.knocks[ip].hold(relayBucket{rate: relayKnockHz, most: relayKnockUp, left: relayKnockUp, at: time.Now()})
	if a, ok := relay.(*net.UDPAddr); ok && r.conns[a.Port] != nil {
		r.conns[a.Port].share, r.conns[a.Port].knock = [2]*relayBucket{r.sess[sid], r.addrs[ip]}, r.knocks[ip]
	}
	if a, ok := src.(*net.TCPAddr); ok {
		r.tcpUsed[a.String()] = true
	}
}

// permitted: pemilik port relay mengizinkan peer mengirim ke sana. Browser meminta izin itu begitu mengenal alamatnya, tetapi baru
// memeriksanya sendiri belakangan; pemeriksaan dari sisi sana yang datang lebih dulu tidak boleh hilang, karena FarGrip di PC itu
// menyerah sesudah delapan kali.
func (r *RelayServer) permitted(_, _ net.Addr, _, _, _ string, relay net.Addr, peer net.IP) {
	a, ok := relay.(*net.UDPAddr)
	ip, valid := netip.AddrFromSlice(peer)
	if !ok || !valid {
		return
	}
	r.mu.Lock()
	c := r.conns[a.Port]
	r.mu.Unlock()
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.ips) < relayPeers {
		c.ips[ip.Unmap()] = true
	}
}

// tidy membuang batas yang tidak dipakai lagi dan sudah terisi penuh, paling sering sekali semenit (r.mu dipegang).
func (r *RelayServer) tidy(now time.Time) {
	if now.Sub(r.tidied) < time.Minute {
		return
	}
	r.tidied = now
	for _, m := range []map[string]*relayBucket{r.sess, r.addrs, r.knocks} {
		for k, b := range m {
			if b.n <= 0 && b.fill(now) >= b.most {
				delete(m, k)
			}
		}
	}
}

func (r *RelayServer) deleted(src, _ net.Addr, _, user, _ string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	sid, ip := relaySID(user), addrIP(src)
	Decr(r.perUser, user)
	Decr(r.perIP, ip)
	for _, b := range []*relayBucket{r.sess[sid], r.addrs[ip], r.knocks[ip]} {
		if b != nil {
			b.n--
		}
	}
	if a, ok := src.(*net.TCPAddr); ok {
		delete(r.tcpUsed, a.String())
	}
	r.tidy(time.Now())
}

// relayBucket membatasi lalu lintas: rate byte per detik, dengan cadangan satu detik. Dengan seperempat detik kiriman file lewat
// relay hanya mencapai ±15 dari 50 Mbps, karena mundur terlalu jauh tiap kali ada yang dibuang; dengan satu detik 48.
type relayBucket struct {
	rate, most, left float64
	at               time.Time
	n                int // alokasi yang memakainya
}

func newRelayBucket(mbps int) relayBucket {
	rate := float64(mbps) * 1e6 / 8
	return relayBucket{rate: rate, most: rate, left: rate, at: time.Now()}
}

// hold = b, atau fresh bila belum ada, dengan satu pemakai lagi.
func (b *relayBucket) hold(fresh relayBucket) *relayBucket {
	if b == nil {
		b = &fresh
	}
	b.n++
	return b
}

func (b *relayBucket) fill(now time.Time) float64 {
	b.left = min(b.left+b.rate*now.Sub(b.at).Seconds(), b.most)
	b.at = now
	return b.left
}

// take: paket n byte boleh lewat menurut semua batasnya. Yang tidak boleh dibuang, seperti di jaringan yang penuh: pengirimnya
// menurunkan kecepatannya sendiri. knock = ke tujuan yang belum menjawab.
func (r *RelayServer) take(c *relayConn, n int, knock bool) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	now, all := time.Now(), [3]*relayBucket{&r.total, c.share[0], c.share[1]}
	for _, b := range all {
		if b == nil || b.fill(now) < float64(n) { // nil = alokasinya belum tercatat
			return false
		}
	}
	if knock {
		if c.knock.fill(now) < 1 {
			return false
		}
		c.knock.left--
	}
	for _, b := range all {
		b.left -= float64(n)
	}
	return true
}

// relayListener membatasi sambungan TCP ke relay.
type relayListener struct {
	net.Listener
	r *RelayServer
}

func (l *relayListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if errors.Is(err, net.ErrClosed) {
			return nil, err
		}
		if err != nil { // mis. kehabisan berkas: pustakanya berhenti menerima sambungan TCP untuk seterusnya bila ini diteruskan
			time.Sleep(100 * time.Millisecond)
			continue
		}
		ip, r := addrIP(c.RemoteAddr()), l.r
		r.mu.Lock()
		ok := r.tcp < relayTCP && r.tcpIP[ip] < relayTCPPerIP
		if ok {
			r.tcp++
			r.tcpIP[ip]++
		}
		r.mu.Unlock()
		if !ok {
			c.Close()
			continue
		}
		return &relayTCPConn{c, r, time.Now(), sync.OnceFunc(func() {
			r.mu.Lock()
			r.tcp--
			Decr(r.tcpIP, ip)
			r.mu.Unlock()
		})}, nil
	}
}

type relayTCPConn struct {
	net.Conn
	r    *RelayServer
	at   time.Time
	gone func()
}

func (c *relayTCPConn) Read(p []byte) (int, error) {
	until := time.Now().Add(relayIdle)
	c.r.mu.Lock()
	if !c.r.tcpUsed[c.RemoteAddr().String()] { // belum membuka relay: tidak boleh menahan tempat orang lain
		until = c.at.Add(relayTCPEmpty)
	}
	c.r.mu.Unlock()
	c.SetReadDeadline(until)
	return c.Conn.Read(p)
}

func (c *relayTCPConn) Close() error {
	c.gone()
	return c.Conn.Close()
}

func Decr(m map[string]int, k string) {
	if m[k] <= 1 {
		delete(m, k)
	} else {
		m[k]--
	}
}

func addrIP(a net.Addr) string {
	switch v := a.(type) {
	case *net.UDPAddr:
		return v.IP.String()
	case *net.TCPAddr:
		return v.IP.String()
	}
	host, _, _ := net.SplitHostPort(a.String())
	return host
}

// relayGen = alamat relay dari rentang port, dengan saringan tujuan; alokasi TCP ditolak.
type relayGen struct {
	*turn.RelayAddressGeneratorPortRange
	r *RelayServer
}

func (g *relayGen) AllocatePacketConn(c turn.AllocateListenerConfig) (net.PacketConn, net.Addr, error) {
	if c.RequestedPort != 0 && (c.RequestedPort < g.r.minPort || c.RequestedPort > g.r.maxPort) {
		return nil, nil, errors.New("port di luar rentang relay")
	}
	pc, addr, err := g.RelayAddressGeneratorPortRange.AllocatePacketConn(c)
	if err != nil {
		return nil, nil, err
	}
	rc := &relayConn{PacketConn: pc, r: g.r, peers: map[netip.AddrPort]*relayPeer{}, ips: map[netip.Addr]bool{}}
	if a, ok := addr.(*net.UDPAddr); ok {
		rc.port = a.Port
		g.r.mu.Lock()
		g.r.conns[a.Port] = rc
		g.r.mu.Unlock()
	}
	return rc, addr, nil
}

func (g *relayGen) AllocateListener(turn.AllocateListenerConfig) (net.Listener, net.Addr, error) {
	return nil, nil, errRelayTCP
}

func (g *relayGen) AllocateConn(turn.AllocateConnConfig) (net.Conn, error) { return nil, errRelayTCP }

// relayConn = port relay satu alokasi. Paket ke tujuan yang tidak boleh dibuang (lapisan kedua di belakang PermissionHandler,
// yang hanya melihat IP, bukan port), begitu juga yang bukan sambungan WebRTC.
type relayConn struct {
	net.PacketConn
	r     *RelayServer
	port  int
	share [2]*relayBucket // batas sesi dan alamat pemiliknya (r.mu)
	knock *relayBucket

	mu    sync.Mutex
	peers map[netip.AddrPort]*relayPeer
	ips   map[netip.Addr]bool // alamat yang diizinkan pemilik port ini mengirim ke sini (permitted)
}

// relayPeer = satu tujuan. ok = ia pernah mengirim pesan ICE bertanda tangan ke port ini, jadi ia memang sisi lain sebuah sambungan.
type relayPeer struct {
	ok     bool
	knocks int
}

// peer mengembalikan catatan untuk addr; nil = tujuannya sudah terlalu banyak, atau paket masuk dari alamat yang tidak diizinkan
// pemilik port ini: orang luar tidak boleh bisa memenuhi catatannya. Port-nya boleh lain, karena NAT di sisi sana bisa menggantinya
// (c.mu dipegang).
func (c *relayConn) peer(addr *net.UDPAddr, out bool) *relayPeer {
	k := addr.AddrPort()
	k = netip.AddrPortFrom(k.Addr().Unmap(), k.Port())
	p := c.peers[k]
	if p == nil && (out || c.ips[k.Addr()]) && len(c.peers) < relayPeers {
		p = &relayPeer{}
		c.peers[k] = p
	}
	return p
}

// may: paket p boleh lewat ke (out) atau dari addr. Sebelum tujuannya menjawab hanya pesan ICE, dan jumlahnya terbatas (knock).
func (c *relayConn) may(p []byte, addr *net.UDPAddr, out bool) (ok, knock bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	to := c.peer(addr, out)
	switch {
	case to == nil:
		return false, false
	case to.ok:
		return stunPacket(p) || mediaPacket(p), false
	case !iceMessage(p):
		return false, false
	case !out:
		to.ok = true
		return true, false
	}
	to.knocks++
	return to.knocks <= relayKnocks, true
}

func (c *relayConn) WriteTo(p []byte, addr net.Addr) (int, error) {
	if u, ok := addr.(*net.UDPAddr); ok && c.r.peerAddrOK(u.IP, u.Port) {
		if ok, knock := c.may(p, u, true); ok && c.r.take(c, len(p), knock) {
			return c.PacketConn.WriteTo(p, addr)
		}
	}
	return len(p), nil
}

func (c *relayConn) ReadFrom(p []byte) (int, net.Addr, error) {
	for {
		n, addr, err := c.PacketConn.ReadFrom(p)
		if err != nil {
			return n, addr, err
		}
		if u, ok := addr.(*net.UDPAddr); ok {
			// dari relay ini sendiri (dua sisi sama-sama lewat relay): sudah dihitung saat dikirim
			if ok, _ := c.may(p[:n], u, false); ok && (u.IP.Equal(c.r.Ip) || c.r.take(c, n, false)) {
				return n, addr, nil
			}
		}
	}
}

func (c *relayConn) Close() error {
	c.r.mu.Lock()
	if c.r.conns[c.port] == c {
		delete(c.r.conns, c.port)
	}
	c.r.mu.Unlock()
	return c.PacketConn.Close()
}

// Jenis paket di sambungan WebRTC menurut byte pertamanya (RFC 7983): STUN (ICE), lalu DTLS dan RTP/RTCP.
func stunPacket(p []byte) bool {
	return len(p) >= 20 && p[0] < 4 && binary.BigEndian.Uint32(p[4:]) == 0x2112A442
}

func mediaPacket(p []byte) bool {
	return len(p) > 0 && (p[0] >= 20 && p[0] < 64 || p[0] >= 128 && p[0] < 192)
}

// iceMessage: pesan STUN dengan MESSAGE-INTEGRITY, seperti semua permintaan dan jawaban ICE. Server STUN umum menjawab tanpa itu,
// jadi jawabannya tidak membuka jalan ke sana.
func iceMessage(p []byte) bool {
	if !stunPacket(p) {
		return false
	}
	for p = p[20:]; len(p) >= 4; {
		if binary.BigEndian.Uint16(p) == 0x0008 {
			return true
		}
		n := 4 + (int(binary.BigEndian.Uint16(p[2:]))+3)&^3
		if n > len(p) {
			return false
		}
		p = p[n:]
	}
	return false
}

// relayDenied = tujuan yang tidak pernah diteruskan relay: jaringan privat/lokal, CGNAT (Tailscale), loopback,
// link-local (termasuk metadata cloud 169.254.169.254), multicast, dan alamat cadangan/dokumentasi (tidak ada di
// internet, tapi ada lingkungan yang memakainya di jaringan dalam).
var relayDenied = func() []*net.IPNet {
	var out []*net.IPNet
	for _, c := range []string{"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16",
		"172.16.0.0/12", "192.0.0.0/24", "192.0.2.0/24", "192.168.0.0/16", "198.18.0.0/15", "198.51.100.0/24",
		"203.0.113.0/24", "224.0.0.0/3"} {
		_, n, _ := net.ParseCIDR(c)
		out = append(out, n)
	}
	return out
}()

// RelayPeerOK: relay hanya meneruskan ke alamat IPv4 publik.
func RelayPeerOK(ip net.IP) bool {
	ip4 := ip.To4()
	if ip4 == nil {
		return false
	}
	for _, n := range relayDenied {
		if n.Contains(ip4) {
			return false
		}
	}
	return true
}

// publicIPv4 = IPv4 publik pertama di kartu jaringan (VPS biasa). Di balik NAT (mis. AWS, GCP) tidak ada: isi -relay-ip.
func publicIPv4() net.IP {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && RelayPeerOK(n.IP) {
			return n.IP.To4()
		}
	}
	return nil
}

func parseRelayPorts(s string) (int, int, error) {
	a, b, ok := strings.Cut(strings.TrimSpace(s), "-")
	lo, e1 := strconv.Atoi(strings.TrimSpace(a))
	hi, e2 := strconv.Atoi(strings.TrimSpace(b))
	if !ok || e1 != nil || e2 != nil || lo < 1024 || hi > 65535 || lo > hi {
		return 0, 0, fmt.Errorf("-relay-ports %q: tulis seperti 50000-50999 (antara 1024 dan 65535)", s)
	}
	return lo, hi, nil
}

// CleanRelayICE menyaring server relay yang dikirim hub sebelum dipakai: hanya turn:/turns:, paling banyak 2.
func CleanRelayICE(in []proto.ICEServer) []proto.ICEServer {
	var out []proto.ICEServer
	for _, s := range in {
		if len(out) == 2 {
			break
		}
		ok := len(s.URLs) > 0 && len(s.URLs) <= 4 && len(s.Username) < 256 && len(s.Credential) < 256
		for _, u := range s.URLs {
			ok = ok && len(u) < 200 && (strings.HasPrefix(u, "turn:") || strings.HasPrefix(u, "turns:"))
		}
		if ok {
			out = append(out, s)
		}
	}
	return out
}

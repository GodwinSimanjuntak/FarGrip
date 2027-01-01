package network

// Jalan kabel untuk PC pengontrol yang semua lalu lintasnya lewat VPN (Proton VPN, ExpressVPN, exit node Tailscale).
//
// Jendela sesi adalah Chromium, dan Chromium hanya memakai soket yang tidak terikat ke kartu mana pun selama halamannya tidak punya izin
// mikrofon, jadi semua paketnya mengikuti rute bawaan: server VPN-nya. Karena itu aplikasi menyediakan relay TURN kecil di 127.0.0.1 yang soket
// keluarnya terikat ke kartu fisik. Bagi Chromium itu relay; bagi PC yang diremote alamatnya alamat PC ini biasa (sideCand di web/app.js),
// dan jalurnya langsung.
//
// Dipakai hanya bila rute bawaannya memang milik VPN dan kartu fisiknya sungguh sampai ke internet. VPN yang menutup jalan lain (kill
// switch) menggagalkan pemeriksaan itu, dan sesinya lewat VPN seperti biasa.

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"fargrip/internal/common"
	"fargrip/internal/proto"
	"fargrip/internal/relay"

	"github.com/pion/logging"
	"github.com/pion/turn/v5"
)

const (
	cableRealm  = "fargrip-kabel"
	cableWait   = 700 * time.Millisecond  // sepanjang ini alamat publik lewat kabel ditunggu
	cableSoon   = 450 * time.Millisecond  // ... atau sepanjang ini, selagi gambar sebuah sesi berhenti menunggunya (Ask)
	cableFresh  = 10 * time.Second        // selama ini pemeriksaan yang sudah dimulai saat rutenya berganti (Moved) masih berlaku
	cableAgain  = 200 * time.Millisecond  // jarak permintaan ulangnya
	cableQuiet  = 1500 * time.Millisecond // doorAny diam selama ini, supaya alamat yang ditawarkan sempat menang (seperti VpnHoldFor)
	cableHub    = 1500 * time.Millisecond // sepanjang ini relay hub ditunggu lewat kartu itu
	cableBuffer = 4 << 20                 // gambar yang besar datang serombongan
)

// cableDoor = satu pintu relay: Chromium memakai satu soket untuk semuanya, dan TURN hanya mengizinkan satu relay per soket dan pintu.
type cableDoor uint8

const (
	doorLAN cableDoor = iota // mengumumkan alamat kartunya, untuk PC di jaringan yang sama
	doorWAN                  // mengumumkan alamat publiknya lewat kartu itu
	doorAny                  // ikut rute Windows, hanya ke alamat di dalam jaringan pribadi atau VPN (tunnelConn)
	doorHub                  // relay hub, dicapai lewat kartu itu
	doors
)

var (
	errNoCable  = errors.New("tidak ada kartu fisik yang sampai ke internet")
	errCableTCP = errors.New("hanya UDP")
)

// cableServers: server STUN untuk mencari alamat publik kartu fisik; sama dengan yang dipakai sesi (ParseICE di hub.go).
var cableServers = []string{"stun.l.google.com:19302", "stun.cloudflare.com:3478"}

// cableWay = yang diberikan ke jendela sesi. Halaman mengenali pintu sebuah kandidat dari alamatnya.
type cableWay struct {
	ID  string            `json:"id"`  // nomor jalan ini, juga nama pengguna pintu-pintunya
	ICE []proto.ICEServer `json:"ice"` // satu per pintu; doorHub hanya bila kunci relaynya sudah diberikan
	LAN string            `json:"lan"` // alamat kartu fisiknya (doorLAN)
	WAN string            `json:"wan"` // alamat publiknya lewat kartu itu (doorWAN)
	Any string            `json:"any"` // alamat PC ini di rute bawaan (doorAny)
	VPN string            `json:"vpn"` // nama VPN yang dilewati
}

// cableState = satu jalan: tiap sambungan punya sendiri, supaya dua jendela sesi yang menyambung bersamaan tidak saling menimpa.
type cableState struct {
	way  cableWay
	card netip.Addr
	stun []net.Addr
	hub  proto.ICEServer // relay hub sesi itu
}

// cableKeep = jalan yang diingat. Yang lebih lama masih berjalan, tetapi tidak bisa membuka pintu baru (mis. Mikrofon & kamera): sambungan
// itu lalu lewat relay hub saja.
const cableKeep = 32

// cableway dimulai saat pertama kali dibutuhkan dan hidup selama aplikasinya.
type cableway struct {
	ifaces  func() []NetIface
	route   func() netip.Addr // alamat PC ini di rute bawaan
	servers func(context.Context) []net.Addr
	peerOK  func(net.IP) bool // tujuan yang diteruskan relay hub; tes melonggarkannya untuk alamat loopback

	mu     sync.Mutex
	srv    *turn.Server
	urls   []string // satu per pintu
	secret []byte   // kunci tiap jalan diturunkan dari sini, jadi pintunya tidak perlu mengingat jalan yang sudah lama
	ways   map[string]*cableState
	order  []string   // nomor jalan, yang paling lama lebih dulu
	stun   []net.Addr // server STUN yang terakhir ditemukan
	look   *cableLook // pemeriksaan terakhir yang dimulai Moved
}

// cableLook = pemeriksaan kartu fisik di satu rute: kartu yang sampai ke internet (kosong = tidak ada), alamat publiknya, dan server STUN-nya.
type cableLook struct {
	any          netip.Addr // alamat PC ini di rute bawaan waktu itu
	at           time.Time
	done         chan struct{}
	card, public netip.Addr
	stun         []net.Addr
}

func NewCableway(ifaces func() []NetIface) *cableway {
	return &cableway{ifaces: ifaces, route: routeAddr, servers: stunAddrs, peerOK: relay.RelayPeerOK}
}

// routeAddr: Windows memilih kartunya saat soket disambungkan; tidak ada paket yang dikirim.
func routeAddr() netip.Addr {
	c, err := net.Dial("udp4", "1.1.1.1:53")
	if err != nil {
		return netip.Addr{}
	}
	defer c.Close()
	a, _ := netip.ParseAddrPort(c.LocalAddr().String())
	return a.Addr()
}

func stunAddrs(ctx context.Context) (out []net.Addr) {
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, s := range cableServers {
		host, port, _ := net.SplitHostPort(s)
		wg.Go(func() {
			ips, _ := net.DefaultResolver.LookupNetIP(ctx, "ip4", host)
			n, _ := net.LookupPort("udp", port)
			mu.Lock()
			defer mu.Unlock()
			if len(ips) > 0 {
				out = append(out, net.UDPAddrFromAddrPort(netip.AddrPortFrom(ips[0].Unmap(), uint16(n))))
			}
		})
	}
	wg.Wait()
	return out
}

// open: jalan kabel untuk satu sambungan, nil = tidak perlu. Tanpa pintu (ICE kosong) = VPN-nya menutup jalan itu. hurry = jaringannya berganti
// di tengah sesi, dan gambarnya berhenti sampai ini dijawab.
func (c *cableway) open(hurry bool) *cableWay {
	ifs, any := c.ifaces(), c.route()
	via := LocalVPN(any.String(), ifs)
	if via == "" {
		if len(c.stunKnown()) == 0 {
			go c.stunNow() // VPN-nya bisa dinyalakan di tengah sesi: alamatnya sudah ada sebelum DNS-nya ikut berganti
		}
		return nil
	}
	var l *cableLook
	if hurry {
		c.mu.Lock()
		if l = c.look; l != nil && (l.any != any || time.Since(l.at) > cableFresh) {
			l = nil
		}
		c.mu.Unlock()
	}
	if l != nil {
		<-l.done
	} else {
		wait := cableWait
		if hurry {
			wait = cableSoon
		}
		l = &cableLook{}
		l.card, l.public, l.stun = c.cable(ifs, wait, hurry)
	}
	if !l.card.IsValid() {
		log.Printf("jalan kabel: %v, sesinya ikut %s", errNoCable, pathName(pathVPN, via))
		return &cableWay{VPN: via}
	}
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return nil
	}
	st := &cableState{way: cableWay{ID: hex.EncodeToString(b), LAN: l.card.String(), WAN: l.public.String(), Any: any.String(), VPN: via}, card: l.card, stun: l.stun}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.start(); err != nil {
		log.Printf("jalan kabel: %v", err)
		return nil
	}
	if c.ways == nil {
		c.ways = map[string]*cableState{}
	}
	c.ways[st.way.ID] = st
	if c.order = append(c.order, st.way.ID); len(c.order) > cableKeep {
		delete(c.ways, c.order[0])
		c.order = c.order[1:]
	}
	log.Printf("jalan kabel: semua lalu lintas PC ini lewat %s, sesinya memakai kartu %s", pathName(pathVPN, via), l.card)
	return c.doors(st, doorHub)
}

// Moved: rute bawaan PC ini berganti selagi ada sesi. Bila sekarang milik VPN, kartu fisiknya langsung diperiksa: sebentar lagi halamannya
// menanyakannya (Ask), dan gambarnya berhenti sampai itu dijawab.
func (c *cableway) Moved() {
	ifs, any := c.ifaces(), c.route()
	if LocalVPN(any.String(), ifs) == "" {
		return
	}
	l := &cableLook{any: any, at: time.Now(), done: make(chan struct{})}
	defer close(l.done)
	c.mu.Lock()
	c.look = l
	c.mu.Unlock()
	l.card, l.public, l.stun = c.cable(ifs, cableSoon, true)
}

// doors = jalan st dengan n pintu pertamanya. Dipanggil dengan c.mu.
func (c *cableway) doors(st *cableState, n cableDoor) *cableWay {
	way := st.way
	for _, u := range c.urls[:n] {
		way.ICE = append(way.ICE, proto.ICEServer{URLs: []string{u}, Username: way.ID, Credential: c.pass(way.ID)})
	}
	return &way
}

// pass = kunci jalan id.
func (c *cableway) pass(id string) string {
	m := hmac.New(sha256.New, c.secret)
	m.Write([]byte(id))
	return hex.EncodeToString(m.Sum(nil)[:16])
}

// relay menambahkan pintu relay hub dengan kunci sesi itu ke jalan id.
func (c *cableway) relay(id string, hub []proto.ICEServer) *cableWay {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.ways[id]
	if st == nil {
		return nil
	}
	n := doorHub
	for _, s := range relay.CleanRelayICE(hub) {
		for _, u := range s.URLs {
			at, _, udp := strings.Cut(strings.TrimPrefix(u, "turn:"), "?transport=udp")
			if udp && strings.HasPrefix(u, "turn:") && c.hubAddrOK(at) {
				st.hub, n = proto.ICEServer{URLs: []string{at}, Username: s.Username, Credential: s.Credential}, doors
			}
		}
	}
	return c.doors(st, n)
}

// hubAddrOK: alamat relay itu datang dari hub, dan aplikasi ini sendiri yang akan mengirim ke sana lewat kartu fisiknya. Jadi hanya alamat IP
// di internet, dan bukan port layanan lain (browser pun menolak port di bawah 1024 untuk TURN).
func (c *cableway) hubAddrOK(at string) bool {
	a, err := netip.ParseAddrPort(at)
	return err == nil && a.Port() >= 1024 && c.peerOK(a.Addr().AsSlice())
}

// cable: kartu fisik yang sampai ke internet, alamat publiknya, dan server STUN yang menjawabnya. Server yang terakhir ditemukan langsung
// dicoba selagi DNS ditanya lagi: DNS-nya lewat VPN yang bisa jauh, dan sesaat sesudah VPN-nya berganti sering belum menjawab, sementara
// gambar sebuah sesi bisa sedang berhenti menunggu ini (hurry). Saat itu jawaban DNS-nya tidak ditunggu: server yang tadi menjawab dan sekarang
// diam berarti VPN-nya menutup kartu itu, bukan pindah alamat.
func (c *cableway) cable(ifs []NetIface, wait time.Duration, hurry bool) (card, public netip.Addr, stun []net.Addr) {
	find := func(stun []net.Addr) bool {
		ctx, cancel := context.WithTimeout(context.Background(), wait)
		defer cancel()
		card, public = findCable(ctx, ifs, stun)
		return card.IsValid()
	}
	known, fresh := c.stunKnown(), make(chan []net.Addr, 1)
	go func() { fresh <- c.stunNow() }()
	if len(known) > 0 && (find(known) || hurry) {
		return card, public, known
	}
	now := <-fresh
	if slices.ContainsFunc(now, func(a net.Addr) bool {
		return !slices.ContainsFunc(known, func(b net.Addr) bool { return a.String() == b.String() })
	}) {
		find(now)
	}
	return card, public, now
}

func (c *cableway) stunKnown() []net.Addr {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stun
}

// stunNow menanyakan alamat server STUN ke DNS. Tidak dijawab: yang terakhir ditemukan.
func (c *cableway) stunNow() []net.Addr {
	ctx, cancel := context.WithTimeout(context.Background(), cableWait)
	defer cancel()
	now := c.servers(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(now) > 0 {
		c.stun = now
	}
	return c.stun
}

// findCable: kartu fisik pertama yang dijawab server STUN, dan alamat publiknya.
func findCable(ctx context.Context, ifs []NetIface, stun []net.Addr) (card, public netip.Addr) {
	type found struct{ card, public netip.Addr }
	got, tried := make(chan found, 8), 0
	for _, n := range ifs {
		for _, p := range n.Prefixes {
			if a := p.Addr(); n.VPN == "" && a.Is4() && !a.IsLinkLocalUnicast() && tried < cap(got) {
				tried++
				go func() {
					conn, err := listenCard(a)
					if err != nil {
						got <- found{}
						return
					}
					defer conn.Close()
					public, _ := publicAddr(ctx, conn, stun)
					got <- found{a, public.Addr()}
				}()
			}
		}
	}
	for ; tried > 0; tried-- {
		if f := <-got; f.public.IsValid() {
			return f.card, f.public
		}
	}
	return netip.Addr{}, netip.Addr{}
}

// start menjalankan relaynya bila belum. Dipanggil dengan c.mu.
func (c *cableway) start() error {
	if c.srv != nil {
		return nil
	}
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return err
	}
	c.secret = secret
	conf := turn.ServerConfig{Realm: cableRealm, LoggerFactory: quietPion,
		// kuncinya hanya bisa dibuat di sini, jadi nama pengguna mana pun yang lolos memang jalan yang pernah dibuka
		AuthHandler: func(a *turn.RequestAttributes) (string, []byte, bool) {
			return a.Username, turn.GenerateAuthKey(a.Username, cableRealm, c.pass(a.Username)), true
		}}
	fail := func(err error) error {
		for _, p := range conf.PacketConnConfigs {
			p.PacketConn.Close()
		}
		return err
	}
	var urls []string
	for d := range doors {
		conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			return fail(err)
		}
		conn.SetReadBuffer(cableBuffer)
		conn.SetWriteBuffer(cableBuffer)
		conf.PacketConnConfigs = append(conf.PacketConnConfigs, turn.PacketConnConfig{PacketConn: conn, RelayAddressGenerator: cableGen{c, d}})
		urls = append(urls, "turn:"+conn.LocalAddr().String()+"?transport=udp")
	}
	srv, err := turn.NewServer(conf)
	if err != nil {
		return fail(err)
	}
	c.srv, c.urls = srv, urls
	return nil
}

var quietPion = &logging.DefaultLoggerFactory{Writer: io.Discard, DefaultLogLevel: logging.LogLevelDisabled, ScopeLevels: map[string]logging.LogLevel{}}

// wayKeys = kunci relay hub untuk sebuah jalan.
type wayKeys struct {
	ID  string            `json:"id"`
	Hub []proto.ICEServer `json:"hub"`
}

// ServeHTTP: GET mencari jalannya, saat jendela sesi mulai menyambung. POST memberi kunci relay hub begitu sesinya diterima.
func (c *cableway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		common.WriteJSON(w, c.open(false))
		return
	}
	var in wayKeys
	if json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&in) != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	common.WriteJSON(w, c.relay(in.ID, in.Hub))
}

// Ask = jawaban yang sama untuk jendela sesi yang jaringannya baru berganti, lewat jembatan WebView2: Chromium sedang menahan semua
// permintaannya (internal/host/hubdoor.go). keys kosong atau null mencari jalannya, selain itu kunci relay hub-nya.
func (c *cableway) Ask(keys json.RawMessage) any {
	var in *wayKeys
	if len(keys) > 0 && json.Unmarshal(keys, &in) != nil {
		return nil
	}
	if in == nil {
		return c.open(true)
	}
	return c.relay(in.ID, in.Hub)
}

func (c *cableway) close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.srv != nil {
		c.srv.Close()
		c.srv = nil
	}
}

// cableGen membuka soket keluar sebuah pintu.
type cableGen struct {
	c    *cableway
	door cableDoor
}

func (g cableGen) Validate() error { return nil }

func (g cableGen) AllocatePacketConn(conf turn.AllocateListenerConfig) (net.PacketConn, net.Addr, error) {
	g.c.mu.Lock()
	st := g.c.ways[conf.UserID]
	if st == nil {
		g.c.mu.Unlock()
		return nil, nil, errNoCable
	}
	way, card, stun, hub := st.way, st.card, st.stun, st.hub
	g.c.mu.Unlock()
	if g.door == doorAny {
		conn, err := listenCard(netip.IPv4Unspecified())
		if err != nil {
			return nil, nil, err
		}
		at := net.ParseIP(way.Any)
		return tunnelConn{conn, g.c.ifaces(), time.Now().Add(cableQuiet)}, &net.UDPAddr{IP: at, Port: conn.LocalAddr().(*net.UDPAddr).Port}, nil
	}
	conn, err := listenCard(card)
	if err != nil {
		return nil, nil, err
	}
	switch g.door {
	case doorWAN:
		ctx, cancel := context.WithTimeout(context.Background(), cableWait)
		defer cancel()
		a, err := publicAddr(ctx, conn, stun)
		if err != nil {
			conn.Close()
			return nil, nil, err
		}
		return conn, net.UDPAddrFromAddrPort(a), nil
	case doorHub:
		h, err := relayVia(conn, hub, g.c.peerOK)
		if err != nil {
			conn.Close()
			return nil, nil, err
		}
		return h, h.LocalAddr(), nil
	}
	return conn, conn.LocalAddr(), nil
}

func (g cableGen) AllocateListener(turn.AllocateListenerConfig) (net.Listener, net.Addr, error) {
	return nil, nil, errCableTCP
}

func (g cableGen) AllocateConn(turn.AllocateConnConfig) (net.Conn, error) { return nil, errCableTCP }

// tunnelConn = soket yang ikut rute Windows. Hanya untuk PC yang alamatnya ada di dalam jaringan pribadi atau VPN (Tailscale, ZeroTier, VPN
// kantor): kiriman ke alamat internet dibuang. Ke sana kabelnya sudah terbukti sampai, dan lewat VPN pasangan ini bisa menang dari jalan
// langsung yang sedikit lebih lambat tersambung, karena pemeriksaannya datang dengan prioritas lebih tinggi daripada alamat yang ditawarkan.
type tunnelConn struct {
	*net.UDPConn
	ifs  []NetIface
	from time.Time // sebelum ini semuanya dibuang
}

func (c tunnelConn) WriteTo(b []byte, to net.Addr) (int, error) {
	u, ok := to.(*net.UDPAddr)
	if !ok || !insideTunnel(u.IP.String(), c.ifs) {
		return len(b), nil
	}
	if time.Now().Before(c.from) {
		// Selama masih diam, pemeriksaan jalurnya diganti indikasi STUN: tidak dijawab dan tidak membuat pasangan, tetapi jaringan pribadi itu
		// sudah mulai mencari jalan langsungnya (pancingan di pathhold.go).
		if iceCheck(b) {
			c.UDPConn.WriteTo(warmPacket(), to)
		}
		return len(b), nil
	}
	return c.UDPConn.WriteTo(b, to)
}

// warmPacket = indikasi Binding STUN tanpa atribut.
func warmPacket() []byte {
	b := make([]byte, 20)
	b[1] = 0x11
	binary.BigEndian.PutUint32(b[4:], stunCookie)
	rand.Read(b[8:])
	return b
}

// insideTunnel: alamat PC lain yang bukan alamat internet biasa: privat, milik operator atau Tailscale (100.64.0.0/10), lokal, atau di
// jaringan salah satu kartu VPN PC ini (Hamachi dan Radmin memakai rentang alamat publik).
func insideTunnel(addr string, ifs []NetIface) bool {
	a := parseAddr(addr)
	if !a.IsValid() {
		return false
	}
	return a.IsPrivate() || a.IsLinkLocalUnicast() || a.IsLoopback() || sharedRange.Contains(a) || remoteVPN(addr, ifs) != ""
}

// hubConn = alokasi di relay hub, dicapai lewat soket yang terikat ke kartu.
type hubConn struct {
	net.PacketConn
	client *turn.Client
	card   net.PacketConn
	peerOK func(net.IP) bool
}

// relayVia meminta alokasinya, paling lama cableHub: pintunya melayani satu permintaan pada satu waktu, jadi hub yang tidak menjawab lewat
// kartu itu tidak boleh menahannya.
func relayVia(card net.PacketConn, hub proto.ICEServer, peerOK func(net.IP) bool) (*hubConn, error) {
	if len(hub.URLs) == 0 {
		return nil, errNoCable
	}
	cl, err := turn.NewClient(&turn.ClientConfig{TURNServerAddr: hub.URLs[0], Conn: card, Username: hub.Username, Password: hub.Credential,
		LoggerFactory: quietPion})
	if err != nil {
		return nil, err
	}
	type made struct {
		conn net.PacketConn
		err  error
	}
	done := make(chan made, 1)
	go func() {
		defer common.Guard("relay lewat kabel")
		err := cl.Listen()
		var conn net.PacketConn
		if err == nil {
			conn, err = cl.Allocate()
		}
		done <- made{conn, err}
	}()
	select {
	case m := <-done:
		if m.err != nil {
			cl.Close()
			return nil, m.err
		}
		return &hubConn{m.conn, cl, card, peerOK}, nil
	case <-time.After(cableHub):
		go func() { // pemanggil menutup soketnya, jadi permintaannya segera gagal; yang terlanjur berhasil dilepas lagi
			if m := <-done; m.err == nil {
				m.conn.Close()
			}
			cl.Close()
		}()
		return nil, errNoCable
	}
}

// WriteTo: hub menolak tujuan di jaringan pribadi (RelayPeerOK), dan klien TURN menanyakannya lagi ke hub untuk tiap kiriman. Pemeriksaan jalur
// ke alamat seperti itu dibuang di sini, supaya tidak menahan kiriman lain di pintu yang sama.
func (h *hubConn) WriteTo(b []byte, to net.Addr) (int, error) {
	if u, ok := to.(*net.UDPAddr); !ok || !h.peerOK(u.IP) {
		return len(b), nil
	}
	return h.PacketConn.WriteTo(b, to)
}

func (h *hubConn) Close() error {
	err := h.PacketConn.Close()
	h.client.Close()
	h.card.Close()
	return err
}

// listenCard: soket yang terikat ke alamat sebuah kartu. Windows mengirimnya lewat kartu itu, juga selama VPN menjadi rute bawaan.
func listenCard(card netip.Addr) (*net.UDPConn, error) {
	c, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(netip.AddrPortFrom(card, 0)))
	if err != nil {
		return nil, err
	}
	c.SetReadBuffer(cableBuffer)
	c.SetWriteBuffer(cableBuffer)
	return c, nil
}

const stunCookie = 0x2112A442

// publicAddr bertanya ke semua server STUN lewat conn, dan mengembalikan jawaban pertama. Sesudahnya conn bisa dipakai untuk hal lain.
func publicAddr(ctx context.Context, conn *net.UDPConn, servers []net.Addr) (netip.AddrPort, error) {
	defer conn.SetReadDeadline(time.Time{})
	if len(servers) == 0 {
		return netip.AddrPort{}, errNoCable
	}
	req := make([]byte, 20) // permintaan Binding tanpa atribut
	req[1] = 1
	binary.BigEndian.PutUint32(req[4:], stunCookie)
	if _, err := rand.Read(req[8:]); err != nil {
		return netip.AddrPort{}, err
	}
	buf := make([]byte, 1500)
	for ctx.Err() == nil {
		now := time.Now()
		next := now.Add(cableAgain)
		if end, ok := ctx.Deadline(); ok && end.Before(next) {
			if next = end; !end.After(now) {
				break
			}
		}
		for _, s := range servers {
			conn.WriteTo(req, s)
		}
		conn.SetReadDeadline(next)
		for {
			n, _, err := conn.ReadFrom(buf)
			if err != nil {
				break
			}
			if a, ok := mappedAddr(buf[:n], req[8:]); ok {
				return a, nil
			}
		}
	}
	return netip.AddrPort{}, errNoCable
}

// mappedAddr membaca XOR-MAPPED-ADDRESS (IPv4) dari jawaban atas permintaan bernomor id.
func mappedAddr(b, id []byte) (netip.AddrPort, bool) {
	if len(b) < 20 || b[0] != 1 || b[1] != 1 || string(b[8:20]) != string(id) {
		return netip.AddrPort{}, false
	}
	for a := b[20:]; len(a) >= 4; {
		typ, n := binary.BigEndian.Uint16(a), int(binary.BigEndian.Uint16(a[2:]))
		if len(a) < 4+n {
			break
		}
		if v := a[4 : 4+n]; typ == 0x0020 && n == 8 && v[1] == 1 {
			port := binary.BigEndian.Uint16(v[2:]) ^ (stunCookie >> 16)
			var ip [4]byte
			binary.BigEndian.PutUint32(ip[:], binary.BigEndian.Uint32(v[4:])^stunCookie)
			return netip.AddrPortFrom(netip.AddrFrom4(ip), port), true
		}
		a = a[min(len(a), 4+(n+3)&^3):]
	}
	return netip.AddrPort{}, false
}

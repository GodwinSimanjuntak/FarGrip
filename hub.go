package main

// Hub signaling: mempertemukan host dan client.
// Hub hanya meneruskan SDP/ICE; video & input berjalan P2P (WebRTC) langsung antar perangkat.

import (
	"cmp"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

//go:embed web
var webFS embed.FS

// webBuild = sidik jari isi folder web, diumumkan di /api/version: halaman situs hub yang masih terbuka memuat ulang
// dirinya bila berbeda (webhub.js).
var webBuild = sync.OnceValue(func() string {
	sum := sha256.New()
	fs.WalkDir(webFS, "web", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := webFS.ReadFile(p)
		fmt.Fprintf(sum, "%s %d\n", p, len(b))
		sum.Write(b)
		return err
	})
	return hex.EncodeToString(sum.Sum(nil))[:16]
})

type ICEServer struct {
	URLs       []string `json:"urls"`
	Username   string   `json:"username,omitempty"`
	Credential string   `json:"credential,omitempty"`
}

// Msg adalah pesan signaling antara hub, host dan client.
type Msg struct {
	T         string          `json:"t"`
	ID        string          `json:"id,omitempty"`
	SID       string          `json:"sid,omitempty"`
	Key       string          `json:"key,omitempty"`
	Name      string          `json:"name,omitempty"`
	SDP       string          `json:"sdp,omitempty"`
	Candidate json.RawMessage `json:"candidate,omitempty"`
	Reason    string          `json:"reason,omitempty"`
	Action    string          `json:"action,omitempty"` // connect tanpa sesi: lock/sleep/restart/shutdown/kick
	Token     string          `json:"token,omitempty"`  // token akun: host (register) atau client (connect)
	Acct      bool            `json:"acct,omitempty"`   // hub -> host: pemanggil membawa token akun yang sama (aksi kunci-bangun)
	Count     int             `json:"count,omitempty"`  // host -> hub (status): jumlah sesi
	Macs      []string        `json:"macs,omitempty"`   // host -> hub (register): MAC untuk Wake-on-LAN; hub -> host (wol)

	// Wake-on-LAN (wol.go); peer lama mengabaikannya
	Nets []string `json:"nets,omitempty"` // host -> hub (register): tanda jaringan PC ini, satu per kunci bangunnya
	Net  string   `json:"net,omitempty"`  // hub -> host (wol): tanda jaringan PC tujuan
	Sig  string   `json:"sig,omitempty"`  // tanda tangan PC tujuan atas daftar MAC-nya (register dan wol)
	By   string   `json:"by,omitempty"`   // hub -> host (wol): tanda tangan PC pengirim, di samping Sig
	Wol  string   `json:"wol,omitempty"`  // host -> hub (register): peran penjaga, "relay" / "off"; "guard" = bukan PC (bangun.go)
	// jeda dalam detik. host -> hub (register): yang terlama yang dikenal penjaga ini; hub -> host (wol): tunggu selama ini
	// sebelum mengirim, dan By-nya mencakup jeda ini
	Delay int `json:"delay,omitempty"`

	// verifikasi v2 (pake.go): hub hanya meneruskan, tidak bisa membaca atau memalsukan
	V    int    `json:"v,omitempty"`    // versi protokol sambung (2 = PAKE)
	Mode string `json:"mode,omitempty"` // "pw" | "acct" | "ask"
	Pake string `json:"pake,omitempty"` // titik SPAKE2 (client: pA, host: pB)
	Conf string `json:"conf,omitempty"` // MAC konfirmasi (host: cB, client: cA)
	Mac  string `json:"mac,omitempty"`  // HMAC fingerprint DTLS pada offer / answer
	Pub  string `json:"pub,omitempty"`  // host -> hub (register): kunci identitas PC ini (pakeid.go)
	Idp  string `json:"idp,omitempty"`  // host -> client (pake, mode akun): bukti memegang kunci identitas itu
	From string `json:"from,omitempty"` // hub -> host: alamat client menurut hub (untuk pembatas percobaan)
	// client -> hub -> host: ID FarGrip PC pemanggil, disebut pemanggil sendiri. Host menolak kendali balik dari
	// PC yang sedang dikendalikannya (reverse.go).
	Caller string `json:"caller,omitempty"`

	// relay bawaan hub (relay.go) dengan kunci khusus sesi ini: hub -> host ("connect") dan hub -> client
	// ("offer", hanya setelah host memverifikasi client)
	ICE []ICEServer `json:"ice,omitempty"`

	cred sessCred // hanya di dalam host: diisi authGate untuk pemanggil yang lolos, tidak pernah dari jaringan
}

// macRe = alamat MAC dalam format aa:bb:cc:dd:ee:ff.
var macRe = regexp.MustCompile(`^[0-9a-f]{2}(:[0-9a-f]{2}){5}$`)

// cleanMacs menyaring daftar MAC dari pihak luar: maksimal 4, format baku, tanpa duplikat.
func cleanMacs(in []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, m := range in {
		m = strings.ToLower(strings.TrimSpace(m))
		if macRe.MatchString(m) && !seen[m] && len(out) < 4 {
			seen[m] = true
			out = append(out, m)
		}
	}
	return out
}

type wsConn struct {
	c     *websocket.Conn
	mu    sync.Mutex
	gone  atomic.Bool  // sudah ditutup di sini
	pongs atomic.Int64 // jawaban ping yang sudah datang (hubwatch.go)
}

func newWS(c *websocket.Conn) *wsConn {
	w := &wsConn{c: c}
	c.SetReadLimit(1 << 20)
	c.SetReadDeadline(time.Now().Add(75 * time.Second))
	c.SetPongHandler(func(string) error {
		w.pongs.Add(1)
		return c.SetReadDeadline(time.Now().Add(75 * time.Second))
	})
	go func() {
		t := time.NewTicker(25 * time.Second)
		defer t.Stop()
		for range t.C {
			w.mu.Lock()
			err := c.WriteControl(websocket.PingMessage, nil, time.Now().Add(10*time.Second))
			w.mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	return w
}

func (w *wsConn) send(m any) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.c.SetWriteDeadline(time.Now().Add(10 * time.Second))
	return w.c.WriteJSON(m)
}

func (w *wsConn) close() { w.gone.Store(true); w.c.Close() }

type hubHost struct {
	id    string
	ws    *wsConn
	acct  string // email pemilik, bila host mendaftar dengan token akun yang sah
	tok   string // hash token itu
	count int    // jumlah sesi berjalan (dilaporkan host)
	ip    string // alamat publiknya, untuk sameNet

	nets   []string  // tanda jaringannya, satu per kunci bangun (wolhub.go)
	wol    string    // peran penjaga; kunci token akunnya = tok di atas
	wokeAt time.Time // perintah bangun terakhir lewat host ini (h.mu)

	delay   int       // jeda terlama yang dikenalnya; 0 = versi yang belum mengenal jeda
	laterAt time.Time // seperti wokeAt, untuk perintah berjeda
	guard   string    // nama penjaga yang bukan PC (hanya di Hub.guards); kosong = PC
}

// sameNet = dua alamat publik ini mungkin satu jaringan: /24 (IPv4; operator seluler membagi satu pelanggan ke beberapa
// alamat berdekatan) atau /64 (IPv6). Beda jenis alamat tidak bisa dibandingkan, jadi dianggap mungkin.
func sameNet(a, b string) bool {
	x, y := net.ParseIP(a), net.ParseIP(b)
	if x == nil || y == nil {
		return false
	}
	x4, y4 := x.To4(), y.To4()
	switch {
	case (x4 == nil) != (y4 == nil):
		return true
	case x4 != nil:
		return x4.Mask(net.CIDRMask(24, 32)).Equal(y4.Mask(net.CIDRMask(24, 32)))
	}
	return x.Mask(net.CIDRMask(64, 128)).Equal(y.Mask(net.CIDRMask(64, 128)))
}

type hubSession struct {
	sid    string
	host   *hubHost
	client *wsConn
	passed func() // PC-nya menerima kunci akun penelepon ini; nil = tidak dihitung (serveClient)
}

type Hub struct {
	mu        sync.Mutex
	hosts     map[string]*hubHost
	guards    map[string]*hubHost // penjaga yang bukan PC (bangun.go); terpisah, jadi tidak pernah bisa disambungi
	sessions  map[string]*hubSession
	keys      *hostKeyStore // kepemilikan ID host (dipersist di mode server)
	ice       []ICEServer
	limiter   *addrLimiter   // percobaan connect per IP client
	regLim    *addrLimiter   // pendaftaran host per IP
	claimLim  *addrLimiter   // klaim ID baru per IP per hari
	claimDay  *dayQuota      // klaim ID baru sehari, dari semua orang
	conns     map[string]int // soket WebSocket terbuka per IP (h.mu)
	proxyWarn sync.Once      // peringatan -trust-proxy dicetak sekali
	// trustProxy: percayai X-Forwarded-For dari proxy di depan hub ini, dan dengan trustCF juga CF-Connecting-IP
	trustProxy, trustCF bool
	// turnSecret: rahasia bersama coturn (use-auth-secret); TURN tanpa user/pass diberi kredensial sementara
	turnSecret string
	// relay: relay TURN bawaan (mode server, -relay); nil = tidak ada
	relay *relayServer
	// release: versi aplikasi terbaru untuk /api/version (nil = tidak diumumkan)
	release *releaseInfo
	// dist: folder rilis (-dist): /dl/<berkas> dan latest.txt; dipakai bila release (-latest) kosong
	dist    *distStore
	accts   *accountStore // hanya di mode server (VPS)
	acctLim *acctLimits
	reports *reportStore // laporan bug / saran & data diagnostik (mode server, reports.go)
	up      websocket.Upgrader
	mux     *http.ServeMux
	wakes   map[string]*wakeAsk // perintah bangun yang menunggu jawaban penjaga (h.mu; wolhub.go)
	// renewEvery: jeda pemeriksaan umur token host yang tersambung (0 = tokenRenewEvery); hanya tes yang mengisinya
	renewEvery time.Duration
	// local dipanggil untuk /api/local (info perangkat ini, hanya dari localhost).
	local func() any
	// ident dipakai /api/id (ID + nama, boleh dilihat perangkat lain di jaringan).
	ident func() any
	// own: ini hub di dalam aplikasi, dan hanya PC ini sendiri yang mendaftar di sini. Halaman selain FarGrip juga tidak
	// dilayani (originOK). nil = hub umum (mode server).
	own func(id, key string) bool
}

func NewHub(ice []ICEServer) *Hub {
	h := &Hub{
		hosts:    map[string]*hubHost{},
		guards:   map[string]*hubHost{},
		sessions: map[string]*hubSession{},
		keys:     newHostKeys(),
		ice:      ice,
		limiter:  limitAddrs(20, 80, time.Minute),
		regLim:   limitAddrs(30, 120, time.Minute),
		claimLim: limitAddrs(20, 200, 24*time.Hour),
		claimDay: &dayQuota{max: 20_000},
		conns:    map[string]int{},
		wakes:    map[string]*wakeAsk{},
	}
	h.up = websocket.Upgrader{ReadBufferSize: 8192, WriteBufferSize: 8192, CheckOrigin: h.originOK}
	h.mux = h.buildMux()
	return h
}

// Handle menambah endpoint khusus aplikasi (mis. /api/peers).
func (h *Hub) Handle(pattern string, f http.HandlerFunc) { h.mux.HandleFunc(pattern, f) }

// localToken = rahasia acak proses ini untuk API lokal (/api/local, /api/local/..., /api/peers). Hanya jendela
// aplikasi ini yang menerimanya (skrip awal WebView2 di app_windows.go). 127.0.0.1 bisa dibuka program dan pengguna
// Windows lain di PC yang sama (mis. tamu yang mengetik 127.0.0.1:8780/api/local di browser dulu langsung melihat
// password PC ini), tapi mereka tidak tahu token ini.
var localToken = randHex(16)

// localTokenOK: permintaan membawa token API lokal, di header X-BD-Token (fetch) atau ?bdt= (gambar <img>).
func localTokenOK(r *http.Request) bool {
	t := r.Header.Get("X-BD-Token")
	if t == "" {
		t = r.URL.Query().Get("bdt")
	}
	return t != "" && localToken != "" && subtle.ConstantTimeCompare([]byte(t), []byte(localToken)) == 1
}

// LocalOnly membatasi endpoint ke aplikasi di PC ini: alamat loopback, Host header loopback (anti DNS rebinding),
// token API lokal milik proses ini, dan untuk POST header X-BD (memaksa preflight CORS lintas situs).
func LocalOnly(f http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if hh, _, err := net.SplitHostPort(host); err == nil {
			host = hh
		}
		if !isLoopback(r) || (host != "127.0.0.1" && host != "localhost" && host != "::1" && host != "[::1]") ||
			(r.Method != http.MethodGet && r.Header.Get("X-BD") != "1") || !localTokenOK(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		f(w, r)
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(v)
}

var idRe = regexp.MustCompile(`^[0-9]{6,12}$`)

func randHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// proxyFlag = -trust-proxy: tanpa nilai atau "xff" = X-Forwarded-For; "cf" = juga CF-Connecting-IP, hanya bila proxy di depan hub
// ini tidak bisa dicapai selain lewat Cloudflare. Tanpa itu header Cloudflare tidak dipercaya: nginx dan Caddy meneruskan apa pun yang
// ditulis pemanggil di sana, jadi siapa pun bisa berganti alamat di tiap percobaan (KAM-21).
type proxyFlag struct{ on, cf bool }

func (p *proxyFlag) IsBoolFlag() bool { return true }

func (p *proxyFlag) String() string {
	switch {
	case p == nil || !p.on:
		return "false"
	case p.cf:
		return "cf"
	}
	return "xff"
}

func (p *proxyFlag) Set(v string) error {
	on, err := strconv.ParseBool(v)
	switch {
	case err == nil:
		*p = proxyFlag{on: on}
	case v == "xff":
		*p = proxyFlag{on: true}
	case v == "cf":
		*p = proxyFlag{on: true, cf: true}
	default:
		return errors.New(`tulis -trust-proxy (X-Forwarded-For) atau -trust-proxy=cf (di belakang Cloudflare)`)
	}
	return nil
}

// clientIP = alamat pemanggil. Header proxy hanya dipercaya bila hub dijalankan dengan -trust-proxy
// DAN permintaan memang datang dari proxy itu (loopback / jaringan privat); kalau tidak, siapa pun bisa
// memalsukan IP lewat header dan lolos dari pembatas percobaan.
func (h *Hub) clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if !h.trustProxy {
		if r.Header.Get("X-Forwarded-For") != "" || r.Header.Get("CF-Connecting-IP") != "" {
			h.proxyWarn.Do(func() {
				log.Printf("[hub] PERINGATAN: permintaan datang lewat proxy (X-Forwarded-For / CF-Connecting-IP) tetapi -trust-proxy mati. " +
					"Semua pengguna terlihat satu alamat dan saling berbagi batas percobaan; jalankan dengan -trust-proxy")
			})
		}
		return host
	}
	if ip := net.ParseIP(host); ip == nil || !(ip.IsLoopback() || ip.IsPrivate()) {
		return host
	}
	if v := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); h.trustCF && net.ParseIP(v) != nil {
		return v
	}
	// entri paling kanan di baris terakhir = yang ditambahkan proxy kita sendiri; sisanya bisa ditulis pemanggil
	if v := r.Header.Values("X-Forwarded-For"); len(v) > 0 {
		parts := strings.Split(v[len(v)-1], ",")
		if last := strings.TrimSpace(parts[len(parts)-1]); net.ParseIP(last) != nil {
			return last
		}
	}
	return host
}

// ownHost: alamat yang diketik di browser untuk membuka hub di dalam aplikasi: alamat IP, atau nama yang hanya ada di jaringan
// sendiri. Nama domain umum ditolak: pemilik domain itu bisa mengarahkannya ke PC ini, lalu halamannya dianggap halaman PC ini.
func ownHost(hostport string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	host = strings.ToLower(strings.Trim(strings.TrimSuffix(host, "."), "[]"))
	if !strings.Contains(host, ".") || net.ParseIP(host) != nil { // tanpa titik: localhost, nama PC, IPv6
		return true
	}
	for _, s := range []string{".local", ".lan", ".home", ".home.arpa", ".internal", ".localdomain", ".ts.net"} {
		if strings.HasSuffix(host, s) {
			return true
		}
	}
	return false
}

// originOK: halaman yang mengirim permintaan ini boleh bicara dengan hub ini. Hub umum terbuka: tidak ada hak apa pun yang melekat
// di browser pengunjungnya (tanpa cookie), dan jendela aplikasi memanggilnya dari 127.0.0.1. Hub di dalam aplikasi hanya untuk
// jendela aplikasi, juga milik PC lain, dan halaman PC ini sendiri. Tanpa itu situs mana pun yang dibuka di jaringan yang sama bisa
// membaca ID PC ini, menebak password-nya, dan memunculkan dialog izinnya (KAM-18).
func (h *Hub) originOK(r *http.Request) bool {
	o := r.Header.Get("Origin")
	if h.own == nil || o == "" { // tanpa Origin = bukan browser, atau halaman hub ini sendiri
		return true
	}
	u, err := url.Parse(o)
	if err != nil || u.Host == "" {
		return false
	}
	return u.Host == r.Host && ownHost(r.Host) || fromApp(r)
}

// fromApp: permintaan ini dari halaman di 127.0.0.1, yaitu jendela aplikasi di salah satu PC. Halaman situs lain tidak bisa
// mengaku begitu, jadi nama domain yang diketik orang di aplikasinya tetap jalan.
func fromApp(r *http.Request) bool {
	u, err := url.Parse(r.Header.Get("Origin"))
	if err != nil || u.Host == "" {
		return false
	}
	ip := net.ParseIP(u.Hostname())
	return u.Hostname() == "localhost" || ip != nil && ip.IsLoopback()
}

// cors membolehkan halaman di alamat lain membaca jawaban ini, menurut originOK.
func (h *Hub) cors(w http.ResponseWriter, r *http.Request) {
	if h.own == nil {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		return
	}
	w.Header().Add("Vary", "Origin")
	if o := r.Header.Get("Origin"); o != "" && h.originOK(r) {
		w.Header().Set("Access-Control-Allow-Origin", o)
	}
}

func isLoopback(r *http.Request) bool {
	h, _, _ := net.SplitHostPort(r.RemoteAddr)
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback() && r.Header.Get("X-Forwarded-For") == ""
}

func (h *Hub) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h.own != nil && !ownHost(r.Host) && !fromApp(r) {
			http.Error(w, "Buka FarGrip di PC ini lewat alamat IP-nya, bukan lewat nama domain.\n"+
				"Open FarGrip on this PC by its IP address, not by a domain name.", http.StatusForbidden)
			return
		}
		h.mux.ServeHTTP(w, r)
	})
}

func (h *Hub) buildMux() *http.ServeMux {
	mux := http.NewServeMux()
	sub, _ := fs.Sub(webFS, "web")
	files := http.FileServer(http.FS(sub))
	mux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if to := pageAddr[r.URL.Path]; to != "" { // halaman dengan CSP sendiri: hanya lewat alamatnya
			http.Redirect(w, r, to, http.StatusFound)
			return
		}
		w.Header().Set("Cache-Control", "no-cache")
		// halaman tempat password diketik: tidak boleh dibingkai situs lain, dan tipe berkas tidak ditebak browser
		w.Header().Set("Content-Security-Policy", appCSP)
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		files.ServeHTTP(w, r)
	}))
	mux.HandleFunc("/api/ice", func(w http.ResponseWriter, r *http.Request) {
		h.cors(w, r)
		writeJSON(w, h.iceServers())
	})
	mux.HandleFunc("/api/version", func(w http.ResponseWriter, r *http.Request) {
		h.cors(w, r)
		latest := h.release
		if latest == nil && h.dist != nil {
			latest = h.dist.latest()
		}
		writeJSON(w, map[string]any{"hub": version, "latest": latest, "web": webBuild()})
	})
	mux.HandleFunc("/dl/", func(w http.ResponseWriter, r *http.Request) {
		if h.dist == nil {
			http.NotFound(w, r)
			return
		}
		h.dist.serve(w, r)
	})
	mux.HandleFunc("/api/id", func(w http.ResponseWriter, r *http.Request) {
		h.cors(w, r)
		if h.ident == nil {
			writeJSON(w, nil)
			return
		}
		writeJSON(w, h.ident())
	})
	mux.HandleFunc("/api/local", func(w http.ResponseWriter, r *http.Request) {
		if h.local == nil || !isLoopback(r) {
			writeJSON(w, nil)
			return
		}
		LocalOnly(func(w http.ResponseWriter, r *http.Request) { writeJSON(w, h.local()) })(w, r)
	})
	mux.HandleFunc("/source", serveSource)
	mux.HandleFunc("/ws/host", h.serveHost)
	mux.HandleFunc("/ws/client", h.serveClient)
	return mux
}

// hubFull = jawaban hub yang jatah ID barunya hari ini sudah habis.
const hubFull = "full"

const (
	maxConnsPerIP    = 64               // soket terbuka per IP (kantor di balik satu NAT tetap muat)
	firstMsgTimeout  = 10 * time.Second // soket yang tidak mengirim apa pun selama ini ditutup
	hostConfirmAfter = 10 * time.Minute // host yang bertahan online selama ini: klaim ID-nya dikonfirmasi
)

// limitKey = kunci pembatas untuk sebuah alamat: IPv6 dihitung per /64 (satu sambungan rumah memegang 2^64
// alamat, jadi berganti alamat tidak boleh berarti jatah baru); IPv4 per alamat.
func limitKey(addr string) string {
	bare, _, _ := strings.Cut(strings.TrimSpace(addr), "%") // fe80::1%eth0: tanpa nama kartu jaringannya
	ip := net.ParseIP(bare)
	if ip == nil {
		return addr
	}
	if ip.To4() != nil {
		return ip.String()
	}
	return ip.Mask(net.CIDRMask(64, 128)).String() + "/64"
}

// wideKey = kunci yang lebih lebar: satu pelanggan bisa memegang satu /48, yaitu 65.536 /64. "" = IPv4, cukup limitKey.
func wideKey(addr string) string {
	bare, _, _ := strings.Cut(strings.TrimSpace(addr), "%")
	ip := net.ParseIP(bare)
	if ip == nil || ip.To4() != nil {
		return ""
	}
	return ip.Mask(net.CIDRMask(48, 128)).String() + "/48"
}

// openConn mencatat satu soket dari addr; false bila alamat itu, atau /48-nya, sudah memegang terlalu banyak soket.
func (h *Hub) openConn(addr string) bool {
	near, wide := limitKey(addr), wideKey(addr)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.conns[near] >= maxConnsPerIP || wide != "" && h.conns[wide] >= 4*maxConnsPerIP {
		return false
	}
	h.conns[near]++
	if wide != "" {
		h.conns[wide]++
	}
	return true
}

func (h *Hub) closeConn(addr string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	decr(h.conns, limitKey(addr))
	if wide := wideKey(addr); wide != "" {
		decr(h.conns, wide)
	}
}

func (h *Hub) serveHost(w http.ResponseWriter, r *http.Request) {
	defer guard("hub host")
	ip := h.clientIP(r)
	c, err := h.up.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	ws := newWS(c)
	defer ws.close()
	if !h.openConn(ip) {
		ws.send(Msg{T: "error", Reason: "rate-limit"})
		return
	}
	defer h.closeConn(ip)

	var reg Msg
	c.SetReadDeadline(time.Now().Add(firstMsgTimeout))
	if err := c.ReadJSON(&reg); err != nil || reg.T != "register" {
		return
	}
	c.SetReadDeadline(time.Now().Add(75 * time.Second))
	if reg.Wol == wolGuard {
		h.serveGuard(ws, ip, reg)
		return
	}
	if !idRe.MatchString(reg.ID) || len(reg.Key) < 16 || len(reg.Key) > 256 {
		ws.send(Msg{T: "error", Reason: "bad-register"})
		return
	}
	if h.own != nil && !h.own(reg.ID, reg.Key) {
		ws.send(Msg{T: "error", Reason: "bad-register"})
		return
	}
	if !h.regLim.allow(ip) {
		ws.send(Msg{T: "error", Reason: "rate-limit"})
		return
	}
	if !h.keys.owned(reg.ID) {
		if !h.claimLim.allow(ip) {
			ws.send(Msg{T: "error", Reason: "rate-limit"})
			return
		}
		// jatah semua orang habis: hanya PC yang masuk akun yang masih bisa mendapat ID baru hari ini
		if !h.claimDay.take(1, time.Now()) && (h.accts == nil || h.accts.who(reg.Token) == "") {
			h.claimLim.undo(ip) // PC-nya mencoba lagi terus: jatah alamatnya masih utuh begitu jatah bersamanya terbuka lagi
			ws.send(Msg{T: "error", Reason: hubFull})
			return
		}
	}
	if ok, full := h.keys.claim(reg.ID, reg.Key); !ok {
		reason := "id-taken"
		if full {
			reason = hubFull
		}
		ws.send(Msg{T: "error", Reason: reason})
		return
	}
	// akun dicek di luar h.mu: touchDevice menulis berkas dan tidak boleh menahan seluruh hub
	acct, prev, tokHash := "", "", ""
	if h.accts != nil {
		if email := h.accts.who(reg.Token); email != "" {
			tokHash = tokenKey(reg.Token)
			defer h.accts.hostOnline(tokHash, reg.ID)()
			old, ok := h.accts.touchDevice(email, reg.ID, reg.Name, reg.Token, cleanMacs(reg.Macs))
			if acct, prev = email, old; !ok {
				log.Printf("[hub] host %s tidak masuk daftar akunnya: sudah %d PC di sana", reg.ID, h.accts.maxDevs)
				acct = ""
			}
			h.acctLim.known.add(email, limitKey(ip))
			h.accts.setWake(email, reg.ID, append(cleanNets(reg.Nets), "")[0], reg.Sig, reg.Token)
			h.accts.setPub(email, reg.ID, cleanPub(reg.Pub))
		} else if reg.Token == "" {
			h.accts.signedOut(reg.ID)
		}
	}
	hh := &hubHost{id: reg.ID, ws: ws, acct: acct, ip: ip, wol: reg.Wol, tok: tokHash, nets: cleanNets(reg.Nets), delay: reg.Delay}
	h.mu.Lock()
	old := h.hosts[reg.ID]
	h.hosts[reg.ID] = hh
	h.mu.Unlock()
	// Dicek setelah host tercatat: token yang dicabut sebelum ini terlihat di sini, yang dicabut sesudahnya dikabari
	// dropAcctHosts.
	revoked := h.accts != nil && reg.Token != "" && h.accts.who(reg.Token) == ""
	if revoked {
		h.mu.Lock()
		hh.acct, acct = "", ""
		h.mu.Unlock()
	}
	if old != nil {
		old.ws.close()
	}
	h.noteMates(hh)
	log.Printf("[hub] host %s online (akun: %v)", reg.ID, acct != "") // tanpa alamat IP-nya: catatan itu tidak dibutuhkan hub
	ws.send(Msg{T: "registered", ID: reg.ID})
	if revoked { // host baru menghapus kunci akunnya (acctrevoke.go); host lama mengabaikan pesan ini
		log.Printf("[hub] host %s memakai token akun yang tidak berlaku", reg.ID)
		ws.send(Msg{T: acctRevoked, Reason: h.accts.whyGone(reg.Token)})
	}
	confirmT := time.AfterFunc(hostConfirmAfter, func() {
		h.mu.Lock()
		still := h.hosts[reg.ID] == hh
		h.mu.Unlock()
		if still {
			h.keys.confirm(reg.ID)
		}
	})
	defer confirmT.Stop()
	if acct != "" { // PC akun lain langsung melihat mesin ini (baru masuk akun, kembali online, atau pindah akun)
		if prev != "" {
			log.Printf("[hub] mesin %s pindah ke akun lain", reg.ID)
		}
		h.notifyAcct(ws, acct, prev)
	}

	defer func() {
		h.mu.Lock()
		if h.hosts[reg.ID] == hh {
			delete(h.hosts, reg.ID)
		}
		var dead []*hubSession
		for sid, s := range h.sessions {
			if s.host == hh {
				dead = append(dead, s)
				delete(h.sessions, sid)
			}
		}
		acct := hh.acct
		gone := h.hosts[reg.ID] == nil // bukan digantikan koneksi baru mesin yang sama
		h.mu.Unlock()
		for _, s := range dead {
			s.client.send(Msg{T: "bye", Reason: "host-offline"})
		}
		if acct != "" {
			h.accts.seenDevice(acct, reg.ID)
			if gone {
				h.notifyAcct(nil, acct) // mesin ini offline
			}
		}
		log.Printf("[hub] host %s offline", reg.ID)
	}()

	for {
		var in Msg
		if err := c.ReadJSON(&in); err != nil {
			return
		}
		if in.T == "status" { // host melaporkan jumlah sesi yang sedang berjalan
			n := max(0, min(in.Count, 99))
			h.mu.Lock()
			changed, acct := hh.count != n, hh.acct
			hh.count = n
			h.mu.Unlock()
			if changed && acct != "" {
				h.notifyAcct(ws, acct) // tanda "sedang dikendalikan" di kartu mesin ini
			}
			continue
		}
		if in.T == "wol" { // penjaga memastikan, atau menolak, perintah bangun
			h.wakeAnswer(hh.id, in.SID, in.Reason)
			continue
		}
		h.mu.Lock()
		s := h.sessions[in.SID]
		if s != nil && s.host == hh && (in.T == "reject" || in.T == "bye" || in.T == "done") {
			delete(h.sessions, in.SID)
		}
		h.mu.Unlock()
		if s == nil || s.host != hh {
			continue
		}
		if s.passed != nil && (in.T == "offer" || in.T == "pending" || in.T == "done") { // baru dikirim sesudah kuncinya terbukti
			s.passed()
			s.passed = nil
		}
		switch in.T {
		case "offer", "ice", "reject", "bye", "done", "pending", "pake":
			var ice []ICEServer
			if in.T == "offer" { // host hanya mengirim offer setelah client lolos verifikasi
				ice = h.relayICE("c-" + s.sid)
			}
			s.client.send(Msg{T: in.T, SDP: in.SDP, Candidate: in.Candidate, Reason: in.Reason,
				Pake: in.Pake, Conf: in.Conf, Mac: in.Mac, Idp: in.Idp, ICE: ice})
		}
	}
}

func (h *Hub) serveClient(w http.ResponseWriter, r *http.Request) {
	defer guard("hub client")
	ip := h.clientIP(r)
	c, err := h.up.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	ws := newWS(c)
	defer ws.close()
	if !h.openConn(ip) {
		ws.send(Msg{T: "error", Reason: "rate-limit"})
		return
	}
	defer h.closeConn(ip)
	c.SetReadLimit(clientMsgMax)
	c.SetReadDeadline(time.Now().Add(firstMsgTimeout)) // soket yang diam ditutup; pesan pertama mengembalikan 75 detik

	var cur *hubSession
	// reason "" = pengontrol pamit; "client-lost" = koneksinya ke hub putus begitu saja. Host meneruskan sesi
	// yang jalur langsungnya masih hidup bila hanya "client-lost" (gangguan sesaat ke hub tidak memutus sesi).
	endCur := func(reason string) {
		if cur == nil {
			return
		}
		h.mu.Lock()
		_, alive := h.sessions[cur.sid]
		delete(h.sessions, cur.sid)
		h.mu.Unlock()
		if alive {
			cur.host.ws.send(Msg{T: "bye", SID: cur.sid, Reason: reason})
		}
		cur = nil
	}
	defer endCur("client-lost")

	n := 0 // pesan sejak permintaan sambung terakhir
	for {
		var in Msg
		if err := c.ReadJSON(&in); err != nil {
			return
		}
		c.SetReadDeadline(time.Now().Add(75 * time.Second))
		if n++; n > clientMsgs || !in.fits() {
			endCur("")
			ws.send(Msg{T: "error", Reason: "bad-request"})
			return
		}
		switch in.T {
		case "connect":
			endCur("")
			n = 0
			if !h.limiter.allow(ip) {
				ws.send(Msg{T: "error", Reason: "rate-limit"})
				continue
			}
			id, email := strings.ReplaceAll(in.ID, " ", ""), ""
			if in.Action == wakeKeyAction && h.accts != nil { // sebelum h.mu: berkas akun yang sedang disimpan tidak menahan seluruh hub
				email = h.accts.who(in.Token)
			}
			h.mu.Lock()
			hh := h.hosts[id]
			if hh == nil {
				h.mu.Unlock()
				ws.send(Msg{T: "error", Reason: "offline"})
				continue
			}
			if in.V < pakeVersion { // aplikasi sebelum 15 Desember 2026: password-nya lewat hub apa adanya, dan host sekarang menolaknya
				h.mu.Unlock()
				ws.send(Msg{T: "reject", Reason: "update-needed"})
				continue
			}
			// rahasia tidak lewat hub; host sendiri yang memverifikasi (PAKE). Nama ikut diverifikasi host, jadi diteruskan
			// apa adanya; alamat client dicatat terpisah untuk pembatas percobaan.
			own := email != "" && email == hh.acct
			s := &hubSession{sid: randHex(12), host: hh, client: ws}
			// Kunci akun diturunkan dari password akun dan sama di semua PC akun itu, jadi tebakan orang asing dihitung bersama di sini; PC-nya
			// masing-masing hanya melihat tebakannya sendiri.
			if to, src := hh.acct, limitKey(ip); in.Mode == "acct" && to != "" && !h.acctLim.known.has(to, src) {
				undo, ok := h.acctLim.pcs.take(to, src, false)
				if !ok {
					h.mu.Unlock()
					ws.send(Msg{T: "error", Reason: "rate-limit"})
					continue
				}
				s.passed = func() {
					undo()
					h.acctLim.known.add(to, src)
				}
			}
			h.sessions[s.sid] = s
			h.mu.Unlock()
			cur = s
			hh.ws.send(Msg{T: "connect", SID: s.sid, V: in.V, Mode: in.Mode, Pake: in.Pake, Name: in.Name, From: ip,
				Action: in.Action, Acct: own, Caller: normID(in.Caller), ICE: h.relayICE("h-" + s.sid)})
		case "answer", "ice", "pake-ok":
			if cur != nil {
				cur.host.ws.send(Msg{T: in.T, SID: cur.sid, SDP: in.SDP, Candidate: in.Candidate, Conf: in.Conf, Mac: in.Mac})
			}
		case "bye":
			endCur("")
		}
	}
}

const (
	clientMsgMax = 128 << 10 // satu pesan pengontrol; host memutus sambungannya ke hub bila pesannya lewat 1 MiB
	clientMsgs   = 500       // pesan per permintaan sambung: jawaban, bukti, dan puluhan kandidat jaringan
)

// fits: isi pesan pengontrol tidak lebih besar daripada yang pernah dikirim FarGrip. Yang diteruskan ke host belum diverifikasi siapa
// pun, jadi yang kebesaran berhenti di sini (KAM-25).
func (m *Msg) fits() bool {
	for _, f := range []struct{ n, max int }{{len(m.ID), 32}, {len(m.Name), 256}, {len(m.Mode), 8}, {len(m.Action), 32}, {len(m.Token), 256},
		{len(m.Caller), 32}, {len(m.Pake), 256}, {len(m.Conf), 128}, {len(m.Mac), 128}, {len(m.SDP), 64 << 10}, {len(m.Candidate), 4 << 10}} {
		if f.n > f.max {
			return false
		}
	}
	return true
}

// rateLimiter: paling banyak n kejadian per jangka waktu per, untuk tiap kunci.
type rateLimiter struct {
	mu   sync.Mutex
	hits map[string][]time.Time
	n    int
	per  time.Duration
	max  int       // kunci yang diingat; 0 = limiterKeys
	full time.Time // terakhir kali tidak ada yang bisa dibuang
}

const limiterKeys = 50_000

func (l *rateLimiter) allow(k string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if _, known := l.hits[k]; !known && len(l.hits) >= cmp.Or(l.max, limiterKeys) && !l.room(now) {
		return false
	}
	var keep []time.Time
	for _, t := range l.hits[k] {
		if now.Sub(t) < l.per {
			keep = append(keep, t)
		}
	}
	if len(keep) >= l.n {
		l.hits[k] = keep
		return false
	}
	l.hits[k] = append(keep, now)
	return true
}

// free: k belum menghabiskan jatahnya. Tidak mencatat apa pun.
func (l *rateLimiter) free(k string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now, n := time.Now(), 0
	for _, t := range l.hits[k] {
		if now.Sub(t) < l.per {
			n++
		}
	}
	return n < l.n
}

// forget menghapus semua hitungan untuk k; undo hanya yang terakhir.
func (l *rateLimiter) forget(k string) {
	l.mu.Lock()
	delete(l.hits, k)
	l.mu.Unlock()
}

func (l *rateLimiter) undo(k string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if ts := l.hits[k]; len(ts) > 1 {
		l.hits[k] = ts[:len(ts)-1]
	} else {
		delete(l.hits, k)
	}
}

// room: tabelnya penuh. Yang waktunya sudah lewat dibuang, lalu sepersepuluh yang paling lama diam: yang baru tidak boleh ditolak
// hanya karena seseorang memenuhi tabelnya (KAM-10). Yang jatahnya sudah habis tidak pernah dibuang, supaya memenuhi tabel tidak
// menjadi cara mendapat jatah baru.
func (l *rateLimiter) room(now time.Time) bool {
	if now.Sub(l.full) < time.Second {
		return false
	}
	type key struct {
		k  string
		at time.Time
	}
	var idle []key
	for k, ts := range l.hits {
		if len(ts) == 0 || now.Sub(ts[len(ts)-1]) >= l.per {
			delete(l.hits, k)
		} else if len(ts) < l.n {
			idle = append(idle, key{k, ts[len(ts)-1]})
		}
	}
	most := cmp.Or(l.max, limiterKeys)
	if len(l.hits) >= most*9/10 {
		slices.SortFunc(idle, func(a, b key) int { return a.at.Compare(b.at) })
		for _, x := range idle[:min(len(idle), max(1, most/10))] {
			delete(l.hits, x.k)
		}
	}
	if len(l.hits) < most {
		return true
	}
	l.full = now
	return false
}

// addrLimiter membatasi per alamat: IPv4 sendiri-sendiri dan IPv6 per /64 (limitKey), lalu IPv6 juga per /48, karena satu pelanggan
// bisa memegang ke-65.536 /64 di dalamnya.
type addrLimiter struct{ near, wide *rateLimiter }

func limitAddrs(near, wide int, per time.Duration) *addrLimiter {
	return &addrLimiter{near: &rateLimiter{hits: map[string][]time.Time{}, n: near, per: per}, wide: &rateLimiter{hits: map[string][]time.Time{}, n: wide, per: per}}
}

func (l *addrLimiter) allow(addr string) bool {
	wide := wideKey(addr)
	// /48 yang jatahnya habis tidak dicatat per /64: catatan yang habis tidak pernah dibuang, jadi satu orang bisa memenuhi tabelnya
	if wide != "" && !l.wide.free(wide) || !l.near.allow(limitKey(addr)) {
		return false
	}
	return wide == "" || l.wide.allow(wide)
}

// undo membatalkan catatan terakhir untuk addr.
func (l *addrLimiter) undo(addr string) {
	l.near.undo(limitKey(addr))
	if wide := wideKey(addr); wide != "" {
		l.wide.undo(wide)
	}
}

// dayQuota = jatah sehari (UTC) untuk seluruh hub.
type dayQuota struct {
	mu        sync.Mutex
	day       string
	used, max int64
}

func (q *dayQuota) take(n int64, now time.Time) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if d := now.UTC().Format("2006-01-02"); d != q.day {
		q.day, q.used = d, 0
	}
	if q.used+n > q.max {
		return false
	}
	q.used += n
	return true
}

// parseICE membaca flag -turn "turn:host:3478|user|pass" (boleh dipisah koma untuk lebih dari satu).
func parseICE(turn string) []ICEServer {
	ice := []ICEServer{{URLs: []string{"stun:stun.l.google.com:19302", "stun:stun.cloudflare.com:3478"}}}
	for _, t := range strings.Split(turn, ",") {
		t = strings.TrimSpace(t)
		if t == "" {
			continue
		}
		p := strings.SplitN(t, "|", 3)
		s := ICEServer{URLs: []string{p[0]}}
		if len(p) == 3 {
			s.Username, s.Credential = p[1], p[2]
		}
		ice = append(ice, s)
	}
	return ice
}

// iceServers = daftar ICE untuk client/host. TURN yang ditulis tanpa user|pass diberi kredensial sementara
// (format TURN REST API coturn: use-auth-secret) bila hub punya -turn-secret, supaya kredensial TURN
// tidak tetap dan tidak bisa dipakai orang lain selamanya.
func (h *Hub) iceServers() []ICEServer {
	out := make([]ICEServer, 0, len(h.ice))
	for _, s := range h.ice {
		if h.turnSecret != "" && s.Username == "" && len(s.URLs) > 0 &&
			(strings.HasPrefix(s.URLs[0], "turn:") || strings.HasPrefix(s.URLs[0], "turns:")) {
			s.Username, s.Credential = turnCreds(h.turnSecret, time.Now().Add(12*time.Hour))
		}
		out = append(out, s)
	}
	return out
}

// sessionAlive: sesi ini masih dipegang kedua sisinya di hub. Tanpa itu kunci relaynya tidak bisa membuka relay baru.
func (h *Hub) sessionAlive(sid string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.sessions[sid] != nil
}

// relayICE = relay bawaan dengan kunci sementara untuk satu sisi satu sesi (nil bila hub tanpa relay).
func (h *Hub) relayICE(tag string) []ICEServer {
	if h.relay == nil {
		return nil
	}
	return []ICEServer{h.relay.creds(tag)}
}

// turnCreds: username = "<unix kedaluwarsa>:bebasdesk", credential = base64(HMAC-SHA1(secret, username)).
func turnCreds(secret string, exp time.Time) (string, string) {
	user := fmt.Sprintf("%d:bebasdesk", exp.Unix())
	m := hmac.New(sha1.New, []byte(secret))
	m.Write([]byte(user))
	return user, base64.StdEncoding.EncodeToString(m.Sum(nil))
}

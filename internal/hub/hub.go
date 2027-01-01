package hub

// Hub signaling: mempertemukan host dan client.
// Hub hanya meneruskan SDP/ICE; video & input berjalan P2P (WebRTC) langsung antar perangkat.

import (
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"fargrip/internal/access"
	"fargrip/internal/common"
	"fargrip/internal/proto"
	"fargrip/internal/relay"
	"fargrip/internal/release"
	"fargrip/internal/wake"
	"fargrip/web"

	"github.com/gorilla/websocket"
)

// webBuild = sidik jari isi folder web, diumumkan di /api/version: halaman situs hub yang masih terbuka memuat ulang
// dirinya bila berbeda (webhub.js).
var webBuild = sync.OnceValue(func() string {
	sum := sha256.New()
	fs.WalkDir(web.FS, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := web.FS.ReadFile(p)
		fmt.Fprintf(sum, "%s %d\n", p, len(b))
		sum.Write(b)
		return err
	})
	return hex.EncodeToString(sum.Sum(nil))[:16]
})

type hubHost struct {
	id    string
	ws    *proto.WsConn
	acct  string // email pemilik, bila host mendaftar dengan token akun yang sah
	tok   string // hash token itu
	count int    // jumlah sesi berjalan (dilaporkan host)
	ip    string // alamat publiknya, untuk sameNet

	nets   []string  // tanda jaringannya, satu per kunci bangun (wolhub.go)
	wol    string    // peran penjaga; kunci token akunnya = tok di atas
	WokeAt time.Time // perintah bangun terakhir lewat host ini (h.mu)

	delay   int       // jeda terlama yang dikenalnya; 0 = versi yang belum mengenal jeda
	laterAt time.Time // seperti WokeAt, untuk perintah berjeda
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
	client *proto.WsConn
	passed func() // PC-nya menerima kunci akun penelepon ini; nil = tidak dihitung (serveClient)
}

type Hub struct {
	Mu        sync.Mutex
	Hosts     map[string]*hubHost
	guards    map[string]*hubHost // penjaga yang bukan PC (bangun.go); terpisah, jadi tidak pernah bisa disambungi
	sessions  map[string]*hubSession
	Keys      *hostKeyStore // kepemilikan ID host (dipersist di mode server)
	ice       []proto.ICEServer
	limiter   *addrLimiter   // percobaan connect per IP client
	RegLim    *addrLimiter   // pendaftaran host per IP
	ClaimLim  *addrLimiter   // klaim ID baru per IP per hari
	claimDay  *dayQuota      // klaim ID baru sehari, dari semua orang
	conns     map[string]int // soket WebSocket terbuka per IP (h.mu)
	proxyWarn sync.Once      // peringatan -trust-proxy dicetak sekali
	// TrustProxy: percayai X-Forwarded-For dari proxy di depan hub ini, dan dengan TrustCF juga CF-Connecting-IP
	TrustProxy, TrustCF bool
	// TurnSecret: rahasia bersama coturn (use-auth-secret); TURN tanpa user/pass diberi kredensial sementara
	TurnSecret string
	// relay: relay TURN bawaan (mode server, -relay); nil = tidak ada
	Relay *relay.RelayServer
	// release: versi aplikasi terbaru untuk /api/version (nil = tidak diumumkan)
	Release *release.ReleaseInfo
	// dist: folder rilis (-dist): /dl/<berkas> dan latest.txt; dipakai bila release (-latest) kosong
	Dist *DistStore
	// Site: alamat umum hub ini, mis. "https://desk.domainmu.com" (SiteName), untuk mesin pencari dan pratinjau tautan; kosong = tidak
	// diketahui, dan halamannya tidak ditawarkan ke sana (halaman.go)
	Site    string
	Accts   *AccountStore // hanya di mode server (VPS)
	Google  *googleHub    // masuk dengan Google (google.go); nil = mati
	acctLim *acctLimits
	Reports *reportStore // laporan bug / saran & data diagnostik (mode server, reports.go)
	up      websocket.Upgrader
	mux     *http.ServeMux
	wakes   map[string]*wakeAsk // perintah bangun yang menunggu jawaban penjaga (h.mu; wolhub.go)
	// RenewEvery: jeda pemeriksaan umur token host yang tersambung (0 = tokenRenewEvery); hanya tes yang mengisinya
	RenewEvery time.Duration
	// local dipanggil untuk /api/local (info perangkat ini, hanya dari localhost).
	Local func() any
	// ident dipakai /api/id (ID + nama, boleh dilihat perangkat lain di jaringan).
	Ident func() any
	// own: ini hub di dalam aplikasi, dan hanya PC ini sendiri yang mendaftar di sini. Halaman selain FarGrip juga tidak
	// dilayani (originOK). nil = hub umum (mode server).
	Own func(id, key string) bool
}

func NewHub(ice []proto.ICEServer) *Hub {
	h := &Hub{
		Hosts:    map[string]*hubHost{},
		guards:   map[string]*hubHost{},
		sessions: map[string]*hubSession{},
		Keys:     newHostKeys(),
		ice:      ice,
		limiter:  limitAddrs(20, 80, time.Minute),
		RegLim:   limitAddrs(30, 120, time.Minute),
		ClaimLim: limitAddrs(20, 200, 24*time.Hour),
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

// LocalToken = rahasia acak proses ini untuk API lokal (/api/local, /api/local/..., /api/peers). Hanya jendela
// aplikasi ini yang menerimanya (skrip awal WebView2 di app_windows.go). 127.0.0.1 bisa dibuka program dan pengguna
// Windows lain di PC yang sama (mis. tamu yang mengetik 127.0.0.1:8780/api/local di browser dulu langsung melihat
// password PC ini), tapi mereka tidak tahu token ini.
var LocalToken = common.RandHex(16)

// localTokenOK: permintaan membawa token API lokal, di header X-BD-Token (fetch) atau ?bdt= (gambar <img>).
func localTokenOK(r *http.Request) bool {
	t := r.Header.Get("X-BD-Token")
	if t == "" {
		t = r.URL.Query().Get("bdt")
	}
	return t != "" && LocalToken != "" && subtle.ConstantTimeCompare([]byte(t), []byte(LocalToken)) == 1
}

// LocalOnly membatasi endpoint ke aplikasi di PC ini: alamat loopback, Host header loopback (anti DNS rebinding),
// token API lokal milik proses ini, dan untuk POST header X-BD (memaksa preflight CORS lintas situs).
func LocalOnly(f http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if hh, _, err := net.SplitHostPort(host); err == nil {
			host = hh
		}
		if !common.IsLoopback(r) || (host != "127.0.0.1" && host != "localhost" && host != "::1" && host != "[::1]") ||
			(r.Method != http.MethodGet && r.Header.Get("X-BD") != "1") || !localTokenOK(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		f(w, r)
	}
}

// ProxyFlag = -trust-proxy: tanpa nilai atau "xff" = X-Forwarded-For; "cf" = juga CF-Connecting-IP, hanya bila proxy di depan hub
// ini tidak bisa dicapai selain lewat Cloudflare. Tanpa itu header Cloudflare tidak dipercaya: nginx dan Caddy meneruskan apa pun yang
// ditulis pemanggil di sana, jadi siapa pun bisa berganti alamat di tiap percobaan (KAM-21).
type ProxyFlag struct{ On, Cf bool }

func (p *ProxyFlag) IsBoolFlag() bool { return true }

func (p *ProxyFlag) String() string {
	switch {
	case p == nil || !p.On:
		return "false"
	case p.Cf:
		return "cf"
	}
	return "xff"
}

func (p *ProxyFlag) Set(v string) error {
	on, err := strconv.ParseBool(v)
	switch {
	case err == nil:
		*p = ProxyFlag{On: on}
	case v == "xff":
		*p = ProxyFlag{On: true}
	case v == "cf":
		*p = ProxyFlag{On: true, Cf: true}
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
	if !h.TrustProxy {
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
	if v := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); h.TrustCF && net.ParseIP(v) != nil {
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
	if h.Own == nil || o == "" { // tanpa Origin = bukan browser, atau halaman hub ini sendiri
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
	if h.Own == nil {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		return
	}
	w.Header().Add("Vary", "Origin")
	if o := r.Header.Get("Origin"); o != "" && h.originOK(r) {
		w.Header().Set("Access-Control-Allow-Origin", o)
	}
}

func (h *Hub) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h.Own != nil && !ownHost(r.Host) && !fromApp(r) {
			http.Error(w, "Buka FarGrip di PC ini lewat alamat IP-nya, bukan lewat nama domain.\n"+
				"Open FarGrip on this PC by its IP address, not by a domain name.", http.StatusForbidden)
			return
		}
		h.mux.ServeHTTP(w, r)
	})
}

func (h *Hub) buildMux() *http.ServeMux {
	mux := http.NewServeMux()
	sub, _ := fs.Sub(web.FS, ".")
	files := http.FileServer(http.FS(sub))
	mux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if to := pageAddr[r.URL.Path]; to != "" { // halaman dengan CSP sendiri: hanya lewat alamatnya
			http.Redirect(w, r, to, http.StatusFound)
			return
		}
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("ETag", `"`+webBuild()+`"`) // kunjungan berikutnya cukup bertanya: tanpa versi baru jawabannya 304
		// halaman tempat password diketik: tidak boleh dibingkai situs lain, dan tipe berkas tidak ditebak browser
		w.Header().Set("Content-Security-Policy", appCSP)
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		files.ServeHTTP(w, r)
	}))
	mux.HandleFunc("/api/ice", func(w http.ResponseWriter, r *http.Request) {
		h.cors(w, r)
		common.WriteJSON(w, h.iceServers())
	})
	mux.HandleFunc("/api/version", func(w http.ResponseWriter, r *http.Request) {
		h.cors(w, r)
		latest, app := h.Release, h.Release // latest dibaca aplikasi bernomor 2.0.x, app oleh yang sesudahnya
		if app == nil && h.Dist != nil {
			latest, app = h.Dist.forOldApps(), h.Dist.latest()
		}
		out := map[string]any{"hub": common.Version, "latest": latest, "app": app, "web": webBuild()}
		if h.Google != nil {
			out["google"] = h.Google.Site // tombolnya hanya tampil di hub yang menyebutnya
		}
		common.WriteJSON(w, out)
	})
	mux.HandleFunc("/dl/", func(w http.ResponseWriter, r *http.Request) {
		if h.Dist == nil {
			http.NotFound(w, r)
			return
		}
		h.Dist.serve(w, r)
	})
	mux.HandleFunc("/api/id", func(w http.ResponseWriter, r *http.Request) {
		h.cors(w, r)
		if h.Ident == nil {
			common.WriteJSON(w, nil)
			return
		}
		common.WriteJSON(w, h.Ident())
	})
	mux.HandleFunc("/api/local", func(w http.ResponseWriter, r *http.Request) {
		if h.Local == nil || !common.IsLoopback(r) {
			common.WriteJSON(w, nil)
			return
		}
		LocalOnly(func(w http.ResponseWriter, r *http.Request) { common.WriteJSON(w, h.Local()) })(w, r)
	})
	mux.HandleFunc("/source", common.ServeSource)
	mux.HandleFunc("/discord", common.ServeDiscord)
	mux.HandleFunc("/ws/host", h.serveHost)
	mux.HandleFunc("/ws/client", h.serveClient)
	return mux
}

// HubFull = jawaban hub yang jatah ID barunya hari ini sudah habis.
const HubFull = "full"

const (
	maxConnsPerIP    = 64               // soket terbuka per IP (kantor di balik satu NAT tetap muat)
	firstMsgTimeout  = 10 * time.Second // soket yang tidak mengirim apa pun selama ini ditutup
	hostConfirmAfter = 10 * time.Minute // host yang bertahan online selama ini: klaim ID-nya dikonfirmasi
)

// wideKey = kunci yang lebih lebar: satu pelanggan bisa memegang satu /48, yaitu 65.536 /64. "" = IPv4, cukup LimitKey.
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
	near, wide := access.LimitKey(addr), wideKey(addr)
	h.Mu.Lock()
	defer h.Mu.Unlock()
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
	h.Mu.Lock()
	defer h.Mu.Unlock()
	relay.Decr(h.conns, access.LimitKey(addr))
	if wide := wideKey(addr); wide != "" {
		relay.Decr(h.conns, wide)
	}
}

func (h *Hub) serveHost(w http.ResponseWriter, r *http.Request) {
	defer common.Guard("hub host")
	ip := h.clientIP(r)
	c, err := h.up.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	ws := proto.NewWS(c)
	defer ws.Close()
	if !h.openConn(ip) {
		ws.Send(proto.Msg{T: "error", Reason: "rate-limit"})
		return
	}
	defer h.closeConn(ip)

	var reg proto.Msg
	c.SetReadDeadline(time.Now().Add(firstMsgTimeout))
	if err := c.ReadJSON(&reg); err != nil || reg.T != "register" {
		return
	}
	c.SetReadDeadline(time.Now().Add(75 * time.Second))
	if reg.Wol == proto.WolGuard {
		h.serveGuard(ws, ip, reg)
		return
	}
	if !common.IdRe.MatchString(reg.ID) || len(reg.Key) < 16 || len(reg.Key) > 256 {
		ws.Send(proto.Msg{T: "error", Reason: "bad-register"})
		return
	}
	if h.Own != nil && !h.Own(reg.ID, reg.Key) {
		ws.Send(proto.Msg{T: "error", Reason: "bad-register"})
		return
	}
	if !h.RegLim.allow(ip) {
		ws.Send(proto.Msg{T: "error", Reason: "rate-limit"})
		return
	}
	if !h.Keys.owned(reg.ID) {
		if !h.ClaimLim.allow(ip) {
			ws.Send(proto.Msg{T: "error", Reason: "rate-limit"})
			return
		}
		// jatah semua orang habis: hanya PC yang masuk akun yang masih bisa mendapat ID baru hari ini
		if !h.claimDay.take(1, time.Now()) && (h.Accts == nil || h.Accts.Who(reg.Token) == "") {
			h.ClaimLim.undo(ip) // PC-nya mencoba lagi terus: jatah alamatnya masih utuh begitu jatah bersamanya terbuka lagi
			ws.Send(proto.Msg{T: "error", Reason: HubFull})
			return
		}
	}
	if ok, full := h.Keys.claim(reg.ID, reg.Key); !ok {
		reason := "id-taken"
		if full {
			reason = HubFull
		}
		ws.Send(proto.Msg{T: "error", Reason: reason})
		return
	}
	// akun dicek di luar h.mu: TouchDevice menulis berkas dan tidak boleh menahan seluruh hub
	acct, prev, tokHash := "", "", ""
	if h.Accts != nil {
		if email := h.Accts.Who(reg.Token); email != "" {
			tokHash = proto.TokenKey(reg.Token)
			defer h.Accts.hostOnline(tokHash, reg.ID)()
			old, ok := h.Accts.TouchDevice(email, reg.ID, reg.Name, reg.Token, proto.CleanMacs(reg.Macs))
			if acct, prev = email, old; !ok {
				log.Printf("[hub] host %s tidak masuk daftar akunnya: sudah %d PC di sana", reg.ID, h.Accts.maxDevs)
				acct = ""
			}
			h.acctLim.known.add(email, access.LimitKey(ip))
			h.Accts.setWake(email, reg.ID, append(cleanNets(reg.Nets), "")[0], reg.Sig, reg.Token)
			h.Accts.setPub(email, reg.ID, proto.CleanPub(reg.Pub))
		} else if reg.Token == "" {
			h.Accts.signedOut(reg.ID)
		}
	}
	hh := &hubHost{id: reg.ID, ws: ws, acct: acct, ip: ip, wol: reg.Wol, tok: tokHash, nets: cleanNets(reg.Nets), delay: reg.Delay}
	h.Mu.Lock()
	old := h.Hosts[reg.ID]
	h.Hosts[reg.ID] = hh
	h.Mu.Unlock()
	// Dicek setelah host tercatat: token yang dicabut sebelum ini terlihat di sini, yang dicabut sesudahnya dikabari
	// dropAcctHosts.
	revoked := h.Accts != nil && reg.Token != "" && h.Accts.Who(reg.Token) == ""
	if revoked {
		h.Mu.Lock()
		hh.acct, acct = "", ""
		h.Mu.Unlock()
	}
	if old != nil {
		old.ws.Close()
	}
	h.noteMates(hh)
	log.Printf("[hub] host %s online (akun: %v)", reg.ID, acct != "") // tanpa alamat IP-nya: catatan itu tidak dibutuhkan hub
	ws.Send(proto.Msg{T: "registered", ID: reg.ID})
	if revoked { // host baru menghapus kunci akunnya (acctrevoke.go); host lama mengabaikan pesan ini
		log.Printf("[hub] host %s memakai token akun yang tidak berlaku", reg.ID)
		ws.Send(proto.Msg{T: proto.AcctRevoked, Reason: h.Accts.whyGone(reg.Token)})
	}
	confirmT := time.AfterFunc(hostConfirmAfter, func() {
		h.Mu.Lock()
		still := h.Hosts[reg.ID] == hh
		h.Mu.Unlock()
		if still {
			h.Keys.confirm(reg.ID)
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
		h.Mu.Lock()
		if h.Hosts[reg.ID] == hh {
			delete(h.Hosts, reg.ID)
		}
		var dead []*hubSession
		for sid, s := range h.sessions {
			if s.host == hh {
				dead = append(dead, s)
				delete(h.sessions, sid)
			}
		}
		acct := hh.acct
		gone := h.Hosts[reg.ID] == nil // bukan digantikan koneksi baru mesin yang sama
		h.Mu.Unlock()
		for _, s := range dead {
			s.client.Send(proto.Msg{T: "bye", Reason: "host-offline"})
		}
		if acct != "" {
			h.Accts.seenDevice(acct, reg.ID)
			if gone {
				h.notifyAcct(nil, acct) // mesin ini offline
			}
		}
		log.Printf("[hub] host %s offline", reg.ID)
	}()

	for {
		var in proto.Msg
		if err := c.ReadJSON(&in); err != nil {
			return
		}
		if in.T == "status" { // host melaporkan jumlah sesi yang sedang berjalan
			n := max(0, min(in.Count, 99))
			h.Mu.Lock()
			changed, acct := hh.count != n, hh.acct
			hh.count = n
			h.Mu.Unlock()
			if changed && acct != "" {
				h.notifyAcct(ws, acct) // tanda "sedang dikendalikan" di kartu mesin ini
			}
			continue
		}
		if in.T == "wol" { // penjaga memastikan, atau menolak, perintah bangun
			h.wakeAnswer(hh.id, in.SID, in.Reason)
			continue
		}
		h.Mu.Lock()
		s := h.sessions[in.SID]
		if s != nil && s.host == hh && (in.T == "reject" || in.T == "bye" || in.T == "done") {
			delete(h.sessions, in.SID)
		}
		h.Mu.Unlock()
		if s == nil || s.host != hh {
			continue
		}
		if s.passed != nil && (in.T == "offer" || in.T == "pending" || in.T == "done") { // baru dikirim sesudah kuncinya terbukti
			s.passed()
			s.passed = nil
		}
		switch in.T {
		case "offer", "ice", "reject", "bye", "done", "pending", "pake":
			var ice []proto.ICEServer
			if in.T == "offer" { // host hanya mengirim offer setelah client lolos verifikasi
				ice = h.relayICE("c-" + s.sid)
			}
			s.client.Send(proto.Msg{T: in.T, SDP: in.SDP, Candidate: in.Candidate, Reason: in.Reason,
				Pake: in.Pake, Conf: in.Conf, Mac: in.Mac, Idp: in.Idp, ICE: ice})
		}
	}
}

func (h *Hub) serveClient(w http.ResponseWriter, r *http.Request) {
	defer common.Guard("hub client")
	ip := h.clientIP(r)
	c, err := h.up.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	ws := proto.NewWS(c)
	defer ws.Close()
	if !h.openConn(ip) {
		ws.Send(proto.Msg{T: "error", Reason: "rate-limit"})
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
		h.Mu.Lock()
		_, alive := h.sessions[cur.sid]
		delete(h.sessions, cur.sid)
		h.Mu.Unlock()
		if alive {
			cur.host.ws.Send(proto.Msg{T: "bye", SID: cur.sid, Reason: reason})
		}
		cur = nil
	}
	defer endCur("client-lost")

	n := 0 // pesan sejak permintaan sambung terakhir
	for {
		var in proto.Msg
		if err := c.ReadJSON(&in); err != nil {
			return
		}
		c.SetReadDeadline(time.Now().Add(75 * time.Second))
		if n++; n > clientMsgs || !in.Fits() {
			endCur("")
			ws.Send(proto.Msg{T: "error", Reason: "bad-request"})
			return
		}
		switch in.T {
		case "connect":
			endCur("")
			n = 0
			if !h.limiter.allow(ip) {
				ws.Send(proto.Msg{T: "error", Reason: "rate-limit"})
				continue
			}
			id, email := strings.ReplaceAll(in.ID, " ", ""), ""
			if in.Action == wake.WakeKeyAction && h.Accts != nil { // sebelum h.mu: berkas akun yang sedang disimpan tidak menahan seluruh hub
				email = h.Accts.Who(in.Token)
			}
			h.Mu.Lock()
			hh := h.Hosts[id]
			if hh == nil {
				h.Mu.Unlock()
				ws.Send(proto.Msg{T: "error", Reason: "offline"})
				continue
			}
			if in.V < proto.PakeVersion { // aplikasi sebelum 15 Desember 2026: password-nya lewat hub apa adanya, dan host sekarang menolaknya
				h.Mu.Unlock()
				ws.Send(proto.Msg{T: "reject", Reason: "update-needed"})
				continue
			}
			// rahasia tidak lewat hub; host sendiri yang memverifikasi (PAKE). Nama ikut diverifikasi host, jadi diteruskan
			// apa adanya; alamat client dicatat terpisah untuk pembatas percobaan.
			own := email != "" && email == hh.acct
			s := &hubSession{sid: common.RandHex(12), host: hh, client: ws}
			// Kunci akun diturunkan dari password akun dan sama di semua PC akun itu, jadi tebakan orang asing dihitung bersama di sini; PC-nya
			// masing-masing hanya melihat tebakannya sendiri.
			if to, src := hh.acct, access.LimitKey(ip); in.Mode == "acct" && to != "" && !h.acctLim.known.has(to, src) {
				undo, ok := h.acctLim.pcs.take(to, src, false)
				if !ok {
					h.Mu.Unlock()
					ws.Send(proto.Msg{T: "error", Reason: "rate-limit"})
					continue
				}
				s.passed = func() {
					undo()
					h.acctLim.known.add(to, src)
				}
			}
			h.sessions[s.sid] = s
			h.Mu.Unlock()
			cur = s
			hh.ws.Send(proto.Msg{T: "connect", SID: s.sid, V: in.V, Mode: in.Mode, Pake: in.Pake, Name: in.Name, From: ip,
				Action: in.Action, Acct: own, Caller: common.NormID(in.Caller), ICE: h.relayICE("h-" + s.sid)})
		case "answer", "ice", "pake-ok":
			if cur != nil {
				cur.host.ws.Send(proto.Msg{T: in.T, SID: cur.sid, SDP: in.SDP, Candidate: in.Candidate, Conf: in.Conf, Mac: in.Mac, Resume: in.Resume})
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

// addrLimiter membatasi per alamat: IPv4 sendiri-sendiri dan IPv6 per /64 (LimitKey), lalu IPv6 juga per /48, karena satu pelanggan
// bisa memegang ke-65.536 /64 di dalamnya.
type addrLimiter struct{ Near, wide *access.RateLimiter }

func limitAddrs(near, wide int, per time.Duration) *addrLimiter {
	return &addrLimiter{Near: &access.RateLimiter{Hits: map[string][]time.Time{}, N: near, Per: per}, wide: &access.RateLimiter{Hits: map[string][]time.Time{}, N: wide, Per: per}}
}

func (l *addrLimiter) allow(addr string) bool {
	wide := wideKey(addr)
	// /48 yang jatahnya habis tidak dicatat per /64: catatan yang habis tidak pernah dibuang, jadi satu orang bisa memenuhi tabelnya
	if wide != "" && !l.wide.Free(wide) || !l.Near.Allow(access.LimitKey(addr)) {
		return false
	}
	return wide == "" || l.wide.Allow(wide)
}

// undo membatalkan catatan terakhir untuk addr.
func (l *addrLimiter) undo(addr string) {
	l.Near.Undo(access.LimitKey(addr))
	if wide := wideKey(addr); wide != "" {
		l.wide.Undo(wide)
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

// ParseICE membaca flag -turn "turn:host:3478|user|pass" (boleh dipisah koma untuk lebih dari satu).
func ParseICE(turn string) []proto.ICEServer {
	ice := []proto.ICEServer{{URLs: []string{"stun:stun.l.google.com:19302", "stun:stun.cloudflare.com:3478"}}}
	for _, t := range strings.Split(turn, ",") {
		t = strings.TrimSpace(t)
		if t == "" {
			continue
		}
		p := strings.SplitN(t, "|", 3)
		s := proto.ICEServer{URLs: []string{p[0]}}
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
func (h *Hub) iceServers() []proto.ICEServer {
	out := make([]proto.ICEServer, 0, len(h.ice))
	for _, s := range h.ice {
		if h.TurnSecret != "" && s.Username == "" && len(s.URLs) > 0 &&
			(strings.HasPrefix(s.URLs[0], "turn:") || strings.HasPrefix(s.URLs[0], "turns:")) {
			s.Username, s.Credential = turnCreds(h.TurnSecret, time.Now().Add(12*time.Hour))
		}
		out = append(out, s)
	}
	return out
}

// SessionAlive: sesi ini masih dipegang kedua sisinya di hub. Tanpa itu kunci relaynya tidak bisa membuka relay baru.
func (h *Hub) SessionAlive(sid string) bool {
	h.Mu.Lock()
	defer h.Mu.Unlock()
	return h.sessions[sid] != nil
}

// relayICE = relay bawaan dengan kunci sementara untuk satu sisi satu sesi (nil bila hub tanpa relay).
func (h *Hub) relayICE(tag string) []proto.ICEServer {
	if h.Relay == nil {
		return nil
	}
	return []proto.ICEServer{h.Relay.Creds(tag)}
}

// turnCreds: username = "<unix kedaluwarsa>:bebasdesk", credential = base64(HMAC-SHA1(secret, username)).
func turnCreds(secret string, exp time.Time) (string, string) {
	user := fmt.Sprintf("%d:bebasdesk", exp.Unix())
	m := hmac.New(sha1.New, []byte(secret))
	m.Write([]byte(user))
	return user, base64.StdEncoding.EncodeToString(m.Sum(nil))
}

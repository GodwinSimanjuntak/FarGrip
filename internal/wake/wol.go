package wake

// Wake-on-LAN: tanda jaringan, tanda tangan perintah bangun, aturan terima di penjaga, dan permintaan dari aplikasi.
// Pemilihan penjaga di hub ada di wolhub.go; kartu jaringan dan pengiriman paketnya di
// wol_windows.go / extras_windows.go, dan penjaga di Linux di penjaga.go.
//
// Paket ajaib tidak bisa menyeberang internet, jadi harus dikirim PC yang menyala di jaringan PC tujuan ("penjaga").
// Hub yang mencocokkan jaringannya, tapi hub tidak dipercaya:
//   - tanda jaringan = HMAC dengan kunci bangun (acak, wolkey.go), jadi hub hanya bisa membandingkan, tidak membaca MAC
//     router atau subnet;
//   - PC tujuan menandatangani daftar MAC-nya sendiri dengan kunci bangunnya saat mendaftar. Hub menyimpan dan
//     meneruskannya. Penjaga hanya menurut bila tanda tangan PC tujuan atau tanda tangan PC pengirimnya cocok: hub tidak
//     bisa membangunkan MAC karangannya.

import (
	"bytes"
	"crypto/ed25519"
	"encoding/hex"
	"log"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"fargrip/internal/common"
	"fargrip/internal/proto"
)

const (
	wolMaxMacs = 4
	WolEvery   = 10 * time.Second // paling sering satu perintah bangun per penjaga
	WolSignFor = 15 * time.Minute // umur tanda tangan yang dibuat pengirim (jam kedua PC boleh selisih sedikit)

	WolMaxDelay = 60 // jeda terlama (detik) antara perintah bangun dan pengirimannya
	WolWaitMax  = 4  // perintah berjeda yang boleh menunggu bersamaan di satu penjaga
)

// peran host sebagai penjaga, disebut saat mendaftar (Msg.Wol); kosong = versi lama yang menuruti hub apa adanya
const (
	WolRelay = "relay" // penjaga; hanya menjalankan perintah bertanda tangan
	WolOff   = "off"   // peran penjaga dimatikan, atau akunnya bentuk lama (tanpa kunci akun, jadi tanpa kunci bangun)
)

// ---------------- tanda jaringan ----------------

// HomeNet = satu alamat IPv4 PC ini beserta gateway bawaannya.
type HomeNet struct {
	Wired, virtual bool
	metric         uint32
	Ip, Gw         net.IP
	Bits           int // panjang prefiks subnet
}

func (n HomeNet) subnet() *net.IPNet {
	m := net.CIDRMask(n.Bits, 32)
	return &net.IPNet{IP: n.Ip.To4().Mask(m), Mask: m}
}

func (n HomeNet) usable() bool {
	return n.Ip.To4() != nil && n.Gw.To4() != nil && n.Bits > 0 && n.Bits <= 32 && !n.Gw.IsUnspecified() && n.subnet().Contains(n.Gw)
}

// pickHomeNet memilih jaringan rumah PC ini: kartu fisik lebih dulu, lalu kabel, lalu metrik terkecil. Kartu virtual
// (mis. sakelar Hyper-V di atas kartu fisik) hanya dipakai bila kartu fisiknya tidak memegang alamat.
func pickHomeNet(list []HomeNet) (best HomeNet, ok bool) {
	rank := func(n HomeNet) [3]uint32 {
		r := [3]uint32{0, 0, n.metric}
		if n.virtual {
			r[0] = 1
		}
		if !n.Wired {
			r[1] = 1
		}
		return r
	}
	for _, n := range list {
		if !n.usable() {
			continue
		}
		if a, b := rank(n), rank(best); !ok || slices.Compare(a[:], b[:]) < 0 {
			best, ok = n, true
		}
	}
	return best, ok
}

// HomeID = jaringan n dengan MAC gateway gw, bahan tanda jaringan; tidak pernah keluar dari PC ini. "" bila tidak dikenal.
func HomeID(n HomeNet, gw net.HardwareAddr) string {
	if !n.usable() || len(gw) != 6 || slices.Equal(gw, make(net.HardwareAddr, 6)) {
		return ""
	}
	return gw.String() + " " + n.subnet().String()
}

// InNet membandingkan tanda jaringan net dengan daftar tanda sebuah PC (satu per kunci): "same", "other", atau "" bila tidak
// bisa dibandingkan (PC itu tidak memegang kuncinya, atau salah satu jaringannya tidak dikenal).
func InNet(net string, list []string) string {
	kid, tag, _ := strings.Cut(net, ".")
	out := ""
	for _, x := range list {
		k, t, _ := strings.Cut(x, ".")
		switch {
		case tag == "" || k != kid || t == "":
		case t == tag:
			return "same"
		default:
			out = "other"
		}
	}
	return out
}

// ---------------- tanda tangan perintah bangun ----------------

var (
	WolSigRe = regexp.MustCompile(`^[0-9a-f]{16}\.[0-9]{1,12}\.[0-9a-f]{128}$`)
	NetTagRe = regexp.MustCompile(`^[0-9a-f]{16}\.([0-9a-f]{32})?$`)
)

// Verify: "" bila sig sah untuk id, net, dan macs; selain itu alasannya.
func (r WakeRing) Verify(id, net string, macs []string, sig string, now time.Time) string {
	return r.verifyLater(id, net, macs, 0, sig, now)
}

func (r WakeRing) verifyLater(id, net string, macs []string, delay int, sig string, now time.Time) string {
	if !WolSigRe.MatchString(sig) {
		return "tanpa tanda tangan (hub atau PC tujuannya versi lama)"
	}
	p := strings.Split(sig, ".")
	k, ok := r.find(p[0])
	if !ok {
		return "ditandatangani dengan kunci yang belum dikenal PC ini"
	}
	raw, _ := hex.DecodeString(p[2])
	if !ed25519.Verify(k.Pub, proto.WolLaterText(id, net, macs, delay, p[1]), raw) {
		return "tanda tangan tidak cocok"
	}
	if exp, _ := strconv.ParseInt(p[1], 10, 64); exp != 0 && now.Unix() > exp {
		return "tanda tangan sudah kedaluwarsa (periksa jam kedua PC)"
	}
	return ""
}

// WolRegister mengisi bagian Wake-on-LAN pesan pendaftaran host yang masuk akun.
func WolRegister(m *proto.Msg, c WolConf, macs []string) {
	m.Macs, m.Nets, m.Wol, m.Delay = macs, c.Tags(), WolRelay, WolMaxDelay
	if c.Off {
		m.Wol = WolOff
	}
	if len(c.Ring) > 0 && len(macs) > 0 {
		m.Sig = c.Ring[0].Sign(m.ID, m.Nets[0], macs, time.Time{})
	}
}

// ---------------- penjaga ----------------

// MagicPacket = paket ajaib untuk satu MAC dari CleanMacs: 6 byte 0xFF, lalu MAC itu 16 kali.
func MagicPacket(mac string) []byte {
	hw, _ := net.ParseMAC(mac)
	return append(bytes.Repeat([]byte{0xFF}, 6), bytes.Repeat(hw, 16)...)
}

// WolConf = keadaan PC ini saat perintah bangun datang. Home = jaringannya saat mendaftar (HomeID).
type WolConf struct {
	Token, Home string
	Also        []string // jaringan lain perangkat ini (HomeID); hanya untuk penjaga yang bukan PC
	Ring        WakeRing
	Off         bool // "Bantu menyalakan PC lain" dimatikan, atau PC ini tidak punya kunci akun
}

// Tags = tanda semua jaringan perangkat ini dengan tiap kunci; yang pertama dengan kunci yang dipakai menandatangani.
func (c WolConf) Tags() []string {
	out := c.Ring.Tags(c.Home)
	for _, home := range c.Also {
		out = append(out, c.Ring.Tags(home)...)
	}
	return out
}

// WolGate = aturan terima perintah bangun dari hub: satu perintah per WolEvery dan satu pengirim pada satu waktu. Perintah
// berjeda baru memesan tempat pengirim sesudah jedanya lewat, jadi selama menunggu tidak menghalangi perintah lain.
type WolGate struct {
	Mu      sync.Mutex
	Last    time.Time
	Busy    bool
	waiting int // perintah berjeda yang sedang menunggu
	Logged  time.Time
	Sleep   func(time.Duration) // nil = time.Sleep; hanya tes yang mengisinya
}

// claim memesan tempat pengirim; false = sedang dipakai, atau perintah terakhir belum WolEvery yang lalu.
func (g *WolGate) claim(now time.Time) bool {
	g.Mu.Lock()
	defer g.Mu.Unlock()
	if g.Busy || (!g.Last.IsZero() && now.Sub(g.Last) < WolEvery) {
		return false
	}
	g.Busy, g.Last = true, now
	return true
}

// hold menunggu jeda d yang sudah diterima check, lalu tempat pengirimnya. false = tempatnya tidak pernah kosong.
func (g *WolGate) hold(d time.Duration) bool {
	sleep := g.Sleep
	if sleep == nil {
		sleep = time.Sleep
	}
	defer func() {
		g.Mu.Lock()
		g.waiting--
		g.Mu.Unlock()
	}()
	sleep(d)
	for i := 0; i < 120; i++ {
		if g.claim(time.Now()) {
			return true
		}
		sleep(WolEvery / 20)
	}
	return false
}

// Check: "" bila perintah m boleh dijalankan sekarang (tempat pengirimnya, atau tempat menunggunya, sudah dipesan), selain
// itu alasannya.
func (g *WolGate) Check(c WolConf, m proto.Msg, now time.Time) string {
	switch {
	case c.Token == "":
		return "PC ini tidak masuk akun"
	case c.Off:
		return "PC ini bukan penjaga (dimatikan di Pengaturan, atau akunnya bentuk lama)"
	case len(m.Macs) == 0 || len(m.Macs) > wolMaxMacs || !slices.Equal(proto.CleanMacs(m.Macs), m.Macs):
		return "daftar MAC tidak sah"
	case m.Delay < 0 || m.Delay > WolMaxDelay:
		return "jeda tidak sah"
	}
	if m.Delay > 0 { // PC tujuan tidak pernah menandatangani jeda: hanya tanda tangan pengirimnya, yang mencakup jedanya
		if why := c.Ring.verifyLater(m.ID, m.Net, m.Macs, m.Delay, m.By, now); why != "" {
			return why
		}
	} else if why := c.Ring.Verify(m.ID, m.Net, m.Macs, m.Sig, now); why != "" && c.Ring.Verify(m.ID, m.Net, m.Macs, m.By, now) != "" {
		return why // tanda tangan PC tujuan, atau tanda tangan pengirimnya: satu yang dikenal PC ini cukup
	}
	if InNet(m.Net, c.Tags()) == "other" {
		return "PC itu ada di jaringan lain"
	}
	if m.Delay > 0 {
		g.Mu.Lock()
		defer g.Mu.Unlock()
		if g.waiting >= WolWaitMax {
			return "terlalu banyak perintah yang masih menunggu"
		}
		g.waiting++
		return ""
	}
	if !g.claim(now) {
		return "terlalu sering"
	}
	return ""
}

// Handle menjalankan perintah bangun m bila sah, dan mengabari hub: "same" (terkirim di jaringan PC itu), "sent" (terkirim,
// jaringannya tidak bisa dibandingkan), atau "no". Perintah berjeda dijawab begitu diterima: hub tidak menunggu selama
// jedanya. Penolakan dicatat paling sering sekali per WolEvery, supaya hub tidak bisa memenuhi log.
func (g *WolGate) Handle(c WolConf, m proto.Msg, now time.Time, send func([]string) int, answer func(string)) bool {
	if why := g.Check(c, m, now); why != "" {
		g.Mu.Lock()
		quiet := !g.Logged.IsZero() && now.Sub(g.Logged) < WolEvery
		if !quiet {
			g.Logged = now
		}
		g.Mu.Unlock()
		if !quiet {
			log.Printf("perintah bangun dari hub ditolak: %s", why)
		}
		answer("no")
		return false
	}
	done := "sent"
	if InNet(m.Net, c.Tags()) == "same" {
		done = "same"
	}
	go func() {
		defer common.Guard("penjaga wake-on-lan")
		if m.Delay > 0 {
			log.Printf("wake-on-lan: sinyal menyala untuk %s dikirim %d detik lagi", common.FormatID(m.ID), m.Delay)
			answer(done)
			if !g.hold(time.Duration(m.Delay) * time.Second) {
				log.Printf("wake-on-lan: sinyal menyala untuk %s batal: pengirim lain tidak kunjung selesai", common.FormatID(m.ID))
				return
			}
		}
		defer func() {
			g.Mu.Lock()
			g.Busy = false
			g.Mu.Unlock()
		}()
		n := send(m.Macs)
		log.Printf("wake-on-lan: meneruskan sinyal menyala untuk %s (%d paket)", common.FormatID(m.ID), n)
		switch {
		case m.Delay > 0: // sudah dijawab
		case n == 0:
			answer("no")
		default:
			answer(done)
		}
	}()
	return true
}

// ---------------- permintaan dari aplikasi ----------------

// WakeIn = permintaan halaman aplikasi ke /api/local/wol. Check = hanya periksa jalannya, jangan kirim. Old dan Macs
// mengulang peringatan yang sudah disetujui pengguna (WakeRep.Net "old", WakeRep.Macs). Delay = detik penjaga menunggu
// sebelum mengirim (0–WolMaxDelay); PC ini sendiri lalu tidak mengirim apa pun. Pada pemeriksaan berjeda, Net "same" tanpa
// Relays berarti penjaga di jaringan itu ada, tetapi masih versi yang belum mengenal jeda.
type WakeIn struct {
	ID    string
	Check bool
	Old   bool
	Macs  []string
	Delay int
	Guess bool // kirim lewat penjaga di WakeRep.Guess
}

// WakeRep = jawaban ke halaman aplikasi.
type WakeRep struct {
	Net     string            `json:"net"`              // "same" | "none" | "unknown" (wolhub.go) | "old" = hub versi lama
	Relays  []string          `json:"relays"`           // ID penjaga; sesudah mengirim hanya yang memastikan sudah mengirim
	Guards  []proto.RelayName `json:"guards,omitempty"` // nama penjaga di Relays yang bukan PC: mereka tidak ada di daftar PC
	Relayed int               `json:"relayed"`          // jumlahnya, ditambah versi lama yang menuruti hub tetapi tidak bisa memastikan
	Here    bool              `json:"here"`             // PC ini sendiri satu jaringan dengan PC tujuan
	Macs    []string          `json:"macs,omitempty"`   // hanya bila tanda tangan PC tujuan tidak bisa diperiksa: diminta persetujuan
	Local   int               `json:"local"`            // paket yang dikirim langsung dari PC ini
	// Guess = penjaga yang menyala dan dulu satu jaringan dengan PC tujuan, bila sekarang tidak ada yang tandanya cocok. Hanya
	// pada pemeriksaan, dan hanya bila PC ini bisa menandatangani: penjaganya memeriksa tanda tangan PC ini.
	Guess []string `json:"guess,omitempty"`
	all   []string // alamat kartu jaringan PC tujuan menurut hub
}

// WakeHub = jawaban /api/account/wake.
type WakeHub struct {
	Net     string            `json:"net"`
	Relays  []string          `json:"relays"`
	Guards  []proto.RelayName `json:"guards,omitempty"`
	Relayed int               `json:"relayed"`
	Delay   int               `json:"delay,omitempty"` // jeda yang diminta; hub yang belum mengenalnya tidak menyebutnya
	Macs    []string          `json:"macs"`
	Tag     string            `json:"tag"`
	Sig     string            `json:"sig"`
	Guess   []string          `json:"guess,omitempty"` // oldMates di wolhub.go; namanya ikut di Guards
	Error   string            `json:"error"`
}

// WakeApp menyalakan PC akun lain dari PC ini: langsung (bila satu jaringan) dan lewat penjaga yang dipilih hub.
type WakeApp struct {
	Hub  func() (addr, msg string)
	Conf WolConf
	Send func([]string) int
	Reg  bool // PC ini sendiri terdaftar di hub, jadi hub lama ikut menghitungnya sebagai penjaga
}

// wakeNet: hanya nilai yang dikenal yang sampai ke halaman dan log; nilai lain dari hub berarti jaringannya tidak diketahui.
// here = perbandingan PC ini sendiri (InNet). Hub tidak menghitung PC ini, jadi "tidak ada di jaringan itu" hanya benar bila
// PC ini juga pasti di jaringan lain: PC yang baru dipasang bisa saja serumah dengan PC tujuan tanpa mengenal kuncinya.
func wakeNet(s, here string) string {
	if s == "same" || (s == "none" && here != "") {
		return s
	}
	return "unknown"
}

func (a WakeApp) Serve(in WakeIn) (int, any) {
	fail := func(code int, msg string) (int, any) { return code, map[string]string{"error": msg} }
	refused := func(code int, msg string) (int, any) {
		if msg == "" {
			msg = "Server menolak permintaan (" + http.StatusText(code) + ")"
		}
		return fail(code, msg)
	}
	if !common.IdRe.MatchString(in.ID) {
		return fail(400, "ID tidak valid")
	}
	if in.Delay < 0 || in.Delay > WolMaxDelay {
		return fail(400, "Jeda tidak valid")
	}
	if a.Conf.Token == "" {
		return fail(401, "Masuk akun dulu untuk menyalakan PC dari jauh")
	}
	hub, msg := a.Hub()
	if msg != "" {
		return fail(400, msg)
	}
	// Pemeriksaan memakai GET: hub versi lama menjawab 405 dan tidak mengirim apa pun.
	path := "wake?id=" + in.ID
	if in.Delay > 0 {
		path += "&delay=" + strconv.Itoa(in.Delay)
	}
	var info WakeHub
	code, err := proto.AcctDo(http.MethodGet, hub, path, nil, a.Conf.Token, &info)
	old := code == http.StatusMethodNotAllowed
	switch {
	case err != nil:
		return fail(502, "Server FarGrip tidak bisa dihubungi")
	case !old && code != http.StatusOK:
		return refused(code, info.Error)
	case info.Tag != "" && !NetTagRe.MatchString(info.Tag): // ikut ditandatangani di bawah
		return fail(502, "Jawaban server tidak sah, jadi tidak ada sinyal yang dikirim")
	case in.Delay > 0 && (old || info.Delay != in.Delay): // hub itu akan menyuruh penjaga mengirim saat ini juga
		return fail(http.StatusConflict, "Server FarGrip-mu masih versi lama, jadi penjaga tidak bisa disuruh menunggu. Perbarui server dulu.")
	}
	macs, here := proto.CleanMacs(info.Macs), InNet(info.Tag, a.Conf.Ring.Tags(a.Conf.Home))
	rep := WakeRep{Net: wakeNet(info.Net, here), Relays: info.Relays, Guards: info.Guards, Relayed: info.Relayed, all: macs}
	if old {
		rep = WakeRep{Net: "old"}
	} else {
		rep.Here = here == "same"
		if a.Conf.Ring.Verify(in.ID, info.Tag, macs, info.Sig, time.Now()) != "" {
			rep.Macs = macs
		}
	}
	if rep.Relays == nil {
		rep.Relays = []string{}
	}
	if len(a.Conf.Ring) > 0 && !old && in.Delay == 0 {
		rep.Guess = info.Guess
	}
	if in.Check {
		return http.StatusOK, rep
	}
	if old != in.Old || !slices.Equal(rep.Macs, proto.CleanMacs(in.Macs)) || (in.Guess && len(rep.Guess) == 0) { // beda dengan yang disetujui pengguna
		return fail(http.StatusConflict, "Keadaan PC itu baru saja berubah. Coba nyalakan lagi.")
	}
	if in.Delay > 0 && len(a.Conf.Ring) == 0 {
		return fail(http.StatusConflict, "PC ini belum punya kunci untuk menandatangani perintahnya. Tunggu sekitar satu menit, lalu coba lagi.")
	}
	rep.Guess = nil
	body := map[string]any{"id": in.ID}
	if !old {
		if len(a.Conf.Ring) > 0 { // tanda tangan PC tujuan cocok, atau sudah disetujui di dialog: PC ini ikut menjamin MAC-nya
			tag := info.Tag
			if in.Guess { // penjaganya sekarang di jaringan bertanda lain, dan menolak perintah untuk jaringan lain
				tag, body["guess"] = "", true
			}
			body["sig"] = a.Conf.Ring[0].SignLater(in.ID, tag, macs, in.Delay, time.Now().Add(WolSignFor))
		}
		if in.Delay > 0 {
			body["delay"] = in.Delay
		} else {
			rep.Local = a.Send(macs)
		}
	}
	var out WakeHub
	code, err = proto.AcctDo(http.MethodPost, hub, "wake", body, a.Conf.Token, &out)
	switch {
	case err == nil && code == http.StatusOK:
		rep.Relayed = out.Relayed
		if old && a.Reg { // hub lama mengirim ke semua PC akun selain PC tujuan, juga ke PC ini
			rep.Relayed = max(0, out.Relayed-1)
		}
		if !old { // hub lama: PC ini tidak mengirim apa pun, karena MAC dari hub itu tidak pernah dilihat pemiliknya
			rep.Net, rep.Relays, rep.Guards = wakeNet(out.Net, here), append([]string{}, out.Relays...), out.Guards
		}
	case rep.Here && rep.Local > 0: // sudah terkirim langsung di jaringan yang sama
		rep.Relayed, rep.Relays, rep.Guards = 0, []string{}, nil
	case err != nil:
		return fail(502, "Server FarGrip tidak bisa dihubungi")
	default:
		return refused(code, out.Error)
	}
	log.Printf("wake-on-lan %s: jaringan %s, lokal %d paket, lewat %d PC lain", common.FormatID(in.ID), rep.Net, rep.Local, rep.Relayed)
	return http.StatusOK, rep
}

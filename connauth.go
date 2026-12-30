package main

// authGate = pemeriksa permintaan sambung di host. Dipisah dari host_windows.go (tanpa ketergantungan
// Windows) supaya alurnya bisa diuji otomatis di mana saja, termasuk lewat hub sungguhan (connauth_test.go).
//
// Hub mana pun (hub publik, atau hub lokal PC ini untuk LAN / Tailscale / IP langsung) hanya perantara:
// rahasia tidak pernah lewat hub. "acct:true" dari hub (pemanggil membawa token akun PC ini) bukan bukti apa pun; ia hanya
// membuka PAKE untuk permintaan kunci bangun di PC yang menolak akses akun atau akses remote. Pemanggil dibuktikan lewat
// PAKE:
//   - mode "pw":   password PC ini;
//   - mode "acct": kunci perangkat akun yang sama (hanya ada di PC yang masuk ke akun itu);
//   - mode "ask":  tanpa rahasia, hanya bila PC ini memakai verifikasi "cukup disetujui" dan bukan aksi daya.
//
// Verifikasi "acct" (Hanya perangkat di akun saya): HANYA mode "acct" yang diterima. ID + password (juga password
// yang bocor / dilihat orang) dan "minta izin" ditolak, termasuk aksi daya dan ambil alih.

import (
	"log"
	"strings"
	"sync"
	"time"
	"unicode"
)

// sender = koneksi signaling ke hub (wsConn); antarmuka supaya bisa dipalsukan di uji.
type sender interface{ send(m any) error }

// authConf = bagian config yang dibaca saat permintaan masuk.
type authConf struct {
	ID, Password, AcctKey, Verify string
	IDKey                         string // kunci ID host (Config.Key), untuk membuktikan identitas PC ini (pakeid.go)
	NoRemote, NoAcct              bool
}

type authGate struct {
	conf func() authConf
	pass func(ws sender, m Msg, ke []byte) // pemanggil lolos; ke = kunci sesi PAKE (nil untuk mode "ask")
	ttl  time.Duration                     // batas waktu menunggu konfirmasi client
	// controlling: PC dengan ID ini sedang dikendalikan dari PC ini (bawaan outgoing.has, reverse.go: hanya aplikasi
	// yang mengisinya; host SYSTEM / CLI tidak punya jendela sesi). nil = tidak diperiksa.
	controlling func(id string) bool

	after *sessAfter // siapa yang boleh memakai password sekali pakai selama sesinya putus sebentar; nil = tidak diperiksa

	mu    sync.Mutex
	fails map[string][]time.Time // percobaan semenit terakhir per sumber (alamat client menurut hub; IPv6 per /64)
	// guess = percobaan sejam terakhir yang belum terbukti benar, per mode. Kunci akun diturunkan dari password yang dipilih
	// pengguna, dan password PC bisa diganti menjadi yang mudah, jadi penebak yang berganti alamat tetap dibatasi di sini.
	guess map[string]*guessLog
	pakes map[string]*pakeWait // verifikasi yang menunggu konfirmasi client, per SID
}

const maxPakes = 64

// pakeWait = verifikasi PAKE yang sudah dijawab host dan menunggu konfirmasi (pake-ok) dari client.
type pakeWait struct {
	ws     sender
	m      Msg // permintaan connect asli
	ph     *pakeHost
	src    string    // sumber untuk pembatas percobaan
	secret string    // rahasia yang dipakai verifikasi ini
	once   bool      // saat permintaannya datang, rahasia itu hanya berlaku untuk pengontrol yang sesinya baru putus
	failAt time.Time // catatan "gagal" sementara untuk percobaan password; dihapus bila konfirmasi lolos
	timer  *time.Timer
}

func newAuthGate(conf func() authConf, pass func(sender, Msg, []byte)) *authGate {
	return &authGate{conf: conf, pass: pass, ttl: 10 * time.Second, controlling: outgoing.has,
		fails: map[string][]time.Time{}, pakes: map[string]*pakeWait{},
		guess: map[string]*guessLog{"pw": newGuessLog(20, 120), "acct": newGuessLog(10, acctFailsPerHour)}}
}

// logText membuang karakter kontrol (baris baru, tab, ESC, juga C1), pemisah baris dan paragraf Unicode (U+2028, U+2029),
// dan pengatur arah tulisan (misalnya U+202E) dari teks yang bisa diisi pihak lain, supaya teks itu tidak bisa memalsukan
// baris log atau mengirim perintah ke terminal yang menampilkannya.
func logText(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.In(r, unicode.Zl, unicode.Zp, unicode.Bidi_Control) {
			return -1
		}
		return r
	}, s)
}

// connName = nama pemanggil untuk log dan dialog persetujuan: nama PC yang dikirim client + alamatnya.
func connName(m Msg) string {
	n := logText(strings.TrimSpace(m.Name))
	if r := []rune(n); len(r) > 40 {
		n = string(r[:40])
	}
	switch {
	case n == "":
		return m.From
	case m.From == "":
		return n
	}
	return n + " (" + m.From + ")"
}

// acctFailsPerHour = batas percobaan mode akun yang salah per PC per jam, dari semua sumber yang belum dikenal. Lewat batas ini
// mereka menunggu (guessLog); password PC tetap berlaku.
const acctFailsPerHour = 30

// wakeAskFails = batas yang sama untuk permintaan kunci bangun ke PC yang menolak akses akun atau akses remote, karena PC itu
// tidak menjawab tebakan kunci akun lewat jalan lain. Yang memegang kunci akun tidak pernah salah.
const wakeAskFails = 5

func reject(ws sender, sid, reason string) { ws.send(Msg{T: "reject", SID: sid, Reason: reason}) }

// passOn meneruskan pemanggil yang sudah terverifikasi (mode "ask": sebelum orang di PC ini ditanya), kecuali PC
// pemanggil sedang dikendalikan dari PC ini: kendali balik ditolak (reverse.go).
func (g *authGate) passOn(ws sender, m Msg, ke []byte) {
	if g.controlling != nil && g.controlling(m.Caller) {
		log.Printf("sambungan dari %s ditolak: PC itu sedang dikendalikan dari PC ini", connName(m))
		reject(ws, m.SID, "reverse")
		return
	}
	g.pass(ws, m, ke)
}

// connect = pesan "connect" dari client.
func (g *authGate) connect(ws sender, m Msg) {
	if m.V < pakeVersion {
		log.Printf("sambungan dari %s ditolak: aplikasi pengendalinya versi lama", connName(m))
		reject(ws, m.SID, "update-needed")
		return
	}
	held := g.after.hold() // dibaca sebelum passwordnya, yang bisa diganti di antaranya
	c := g.conf()
	// Permintaan kunci bangun (wolkey.go) tidak memberi kendali atas PC ini, jadi dijawab juga saat akses remote atau akses
	// akun dimatikan, tetapi hanya bila hub menyebut pemanggilnya masuk akun yang sama. Kunci akunnya tetap harus dibuktikan.
	wake := m.Mode == "acct" && m.Action == wakeKeyAction && m.Acct
	if c.NoRemote && !wake {
		log.Printf("koneksi dari %s ditolak: remote dimatikan di Pengaturan", connName(m))
		reject(ws, m.SID, "disabled")
		return
	}
	if c.Verify == "acct" && m.Mode != "acct" {
		log.Printf("sambungan dari %s ditolak: PC ini hanya menerima perangkat di akun yang sama", connName(m))
		reject(ws, m.SID, "acct-only")
		return
	}
	var secret string
	switch m.Mode {
	case "ask":
		if c.Verify != "ask" || m.Action != "" {
			reject(ws, m.SID, "need-password")
			return
		}
		m.cred = newSessCred(m.Mode, "")
		g.passOn(ws, m, nil)
		return
	case "acct":
		if c.NoAcct && !wake {
			log.Printf("sambungan akun dari %s ditolak: akses akun dimatikan di Pengaturan", connName(m))
			reject(ws, m.SID, "acct-disabled")
			return
		}
		if c.AcctKey == "" {
			reject(ws, m.SID, "acct-none") // PC ini tidak masuk akun, atau belum punya kunci akun (perlu password akun baru)
			return
		}
		secret = c.AcctKey
	case "pw":
		secret = c.Password
	default:
		reject(ws, m.SID, "bad-request")
		return
	}
	src := limitKey(m.From)
	if src == "" {
		src = "?"
	}
	g.mu.Lock()
	mine, total := g.failCountLocked(src)
	// Satu percobaan PAKE = satu tebakan rahasia, baik password PC maupun password akun (kunci perangkat akun
	// diturunkan dari password akun, jadi bisa ditebak). Per sumber: 5 percobaan / menit. Bila semua sumber
	// bersama sudah 60 / menit (penebak dari banyak alamat), sumber yang menit ini sudah pernah salah ditolak,
	// tapi sumber bersih (mis. pemilik dengan password benar) tetap boleh mencoba.
	blocked := mine >= 5 || (total >= 60 && mine >= 1)
	pend := 0
	for _, w := range g.pakes {
		if w.src == src {
			pend++
		}
	}
	busy, paused := pend >= 2, false
	now := time.Now()
	if !blocked && !busy {
		// dicatat gagal dulu, dihapus bila konfirmasi lolos; yang tidak pernah dijawab tetap terhitung
		paused = wake && (c.NoAcct || c.NoRemote) && g.guess[m.Mode].count(now) >= wakeAskFails || !g.guess[m.Mode].allow(src, secret, now)
	}
	if !blocked && !busy && !paused {
		g.fails[src] = append(g.fails[src], now)
		if len(g.pakes) >= maxPakes {
			g.evictLocked(now)
		}
	}
	g.mu.Unlock()
	if paused {
		log.Printf("sambungan dari %s ditolak: terlalu banyak percobaan yang salah sejam terakhir", connName(m))
	}
	if blocked || busy || paused {
		reject(ws, m.SID, "rate-limit")
		return
	}
	ph := pakeRespond(c.ID, m.Mode, m.Action, m.Name, pakeW(m.Mode, c.ID, secret), m.Pake, nil)
	m.cred = newSessCred(m.Mode, c.AcctKey)
	pw := &pakeWait{ws: ws, m: m, ph: ph, src: src, secret: secret, once: m.Mode == "pw" && held != "" && held == secret, failAt: now}
	g.mu.Lock()
	if old := g.pakes[m.SID]; old != nil {
		old.timer.Stop()
	}
	g.pakes[m.SID] = pw
	pw.timer = time.AfterFunc(g.ttl, func() { g.drop(ws, m.SID) })
	g.mu.Unlock()
	idp := ""
	if m.Mode == "acct" {
		idp = ph.identity(c.IDKey, pakeW(m.Mode, c.ID, secret), m.Pake)
	}
	ws.send(Msg{T: "pake", SID: m.SID, Pake: ph.pB, Conf: ph.cB, Idp: idp})
}

// drop membuang verifikasi yang tidak selesai (client pergi / waktu habis); catatan gagalnya tetap.
func (g *authGate) drop(ws sender, sid string) {
	g.mu.Lock()
	pw := g.pakes[sid]
	if pw != nil && pw.ws == ws {
		pw.timer.Stop()
		delete(g.pakes, sid)
	} else {
		pw = nil
	}
	g.mu.Unlock()
	if pw != nil {
		// penebak cukup memeriksa bukti host di mesinnya sendiri tanpa pernah menjawab: tetap dicatat
		log.Printf("verifikasi dari %s tidak diselesaikan (dihitung sebagai percobaan gagal)", connName(pw.m))
	}
}

// confirm = pesan "pake-ok" dari client. Lolos = client terbukti tahu rahasia yang sama dengan PC ini.
func (g *authGate) confirm(ws sender, in Msg) {
	g.mu.Lock()
	pw := g.pakes[in.SID]
	if pw == nil || pw.ws != ws {
		g.mu.Unlock()
		return
	}
	pw.timer.Stop()
	delete(g.pakes, in.SID)
	ok := pw.ph.confirm(in.Conf)
	if ok { // percobaan ini ternyata benar: hapus catatan gagalnya
		list := g.fails[pw.src]
		for i, t := range list {
			if t.Equal(pw.failAt) {
				g.fails[pw.src] = append(list[:i:i], list[i+1:]...)
				break
			}
		}
		g.guess[pw.m.Mode].passed(pw.src, pw.secret, time.Now())
	}
	g.mu.Unlock()
	m := pw.m
	if !ok {
		if m.Mode == "acct" {
			log.Printf("sambungan akun dari %s ditolak: kunci akun tidak cocok", connName(m))
			reject(ws, m.SID, "acct-bad")
		} else {
			log.Printf("password salah dari %s", connName(m))
			reject(ws, m.SID, "bad-password")
		}
		return
	}
	if m.Action == "" {
		if why := g.after.kickedWhy(in.Conf, in.Mac); why != "" {
			log.Printf("sambungan ulang dari %s ditolak: %s", connName(m), why)
			reject(ws, m.SID, why)
			return
		}
		m.cred.back = g.after.proved(in.Conf, in.Mac)
	}
	if held := g.after.hold(); m.Mode == "pw" && m.cred.back == "" && (pw.once || held != "" && held == pw.secret) {
		log.Printf("sambungan dari %s ditolak: password itu sedang diganti, dan selama sesi yang putus ditunggu hanya berlaku untuk pengontrolnya", connName(m))
		reject(ws, m.SID, "bad-password")
		return
	}
	if m.Mode == "acct" { // kunci akun dicabut atau diganti selagi verifikasi ini berjalan
		if key := g.conf().AcctKey; m.cred.acctGone(key) {
			log.Printf("sambungan akun dari %s ditolak: akses akunnya baru saja dicabut", connName(m))
			reason := "acct-bad"
			if key == "" {
				reason = "acct-none"
			}
			reject(ws, m.SID, reason)
			return
		}
	}
	g.passOn(ws, m, pw.ph.keys.ke)
}

// failCountLocked = jumlah percobaan (password / akun) semenit terakhir dari sumber ini dan dari semua sumber (g.mu dipegang).
func (g *authGate) failCountLocked(from string) (mine, total int) {
	now := time.Now()
	for k, list := range g.fails {
		var keep []time.Time
		for _, t := range list {
			if now.Sub(t) < time.Minute {
				keep = append(keep, t)
			}
		}
		if len(keep) == 0 {
			delete(g.fails, k)
			continue
		}
		g.fails[k] = keep
		total += len(keep)
	}
	return len(g.fails[from]), total
}

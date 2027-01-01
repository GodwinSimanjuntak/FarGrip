package access

// Yang dikerjakan sesudah sesi terakhir di PC ini berakhir: password baru ("Ganti password: Setiap sesi selesai") dan mengunci
// Windows ("Kunci PC ini setelah sesi berakhir", atau "Kunci setelah sesi" dari pengontrol). Aturannya di sini, tanpa Win32, supaya
// bisa dites di Linux; pelaksanaannya Host.lockAfter dan Host.renewPw (host_windows.go).
//
//   - Sesi yang diakhiri dengan sengaja, oleh pengontrol, orang di PC ini, atau akses yang dicabut: keduanya saat itu juga, sebelum
//     hub dikabari (sessEnd).
//   - Sesi yang putus karena jaringan: keduanya menunggu BackWait, dan batal bila pengontrol yang sama kembali. Dulu passwordnya
//     sudah diganti dan PC-nya sudah terkunci sebelum pengontrol sempat menyambung ulang. Sesi yang putus dan tidak bisa kembali
//     sendiri (Terminal, atau yang disetujui tanpa password) tidak mengakhiri penantian sesi lain.
//
// Selama menunggu, password yang akan diganti hanya diterima dari pengontrol yang sesinya putus. Ia membuktikannya dengan kunci
// sesi lamanya (BackMAC), jadi alamatnya boleh berganti. Buktinya ikut di isian mac pesan "pake-ok", yang diteruskan juga oleh hub
// versi lama; pengontrol versi lama tidak mengirimnya, dan sesudah sesinya putus sambungannya dianggap sambungan orang lain.

import (
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"fargrip/internal/common"
	"fargrip/internal/proto"

	"github.com/pion/webrtc/v4"
)

// BackWait = lama menunggu pengontrol menyambung ulang sendiri. Selama jaringannya mati ia mencoba terus sampai 55 detik sesudah
// putus (RC_FOR di web/app.js); di sini sesinya baru dinyatakan putus 30 detik sesudahnya, jadi ditunggu sampai ±59 detik dan
// percobaan terakhirnya masih terkejar. Percobaan yang sampai ke PC ini, paling banyak tiga, mengulang hitungannya. Sedikit di bawah PrivGrace: PC-nya terkunci sebelum layar privasi dibuka.
// Hitungan layar privasi tidak ikut diulang; bila habis lebih dulu, PC-nya dikunci saat itu (LockNow).
const BackWait = PrivGrace - time.Second

// backKeys = kunci sesi lama yang masih diterima sebagai bukti: sesi yang putus dan tiap percobaan sesudahnya (RC_MAX di web/app.js).
const backKeys = 4

// Alasan Close untuk sesi yang berakhir karena jaringan, selain "koneksi failed" dari WebRTC.

// afterSess = satu sesi yang terbuka, atau yang putus dan pengontrolnya ditunggu.
type afterSess struct {
	ref  any      // sesinya sendiri (*Session)
	who  string   // sama untuk semua sambungan satu pengontrol yang menyambung ulang: SID sesi pertamanya
	keys [][]byte // kunci sesi yang membuktikan pengontrol ini; kosong = tidak bisa dibuktikan
	lock bool     // ditunggu atau dicoba: sesi ini minta PC dikunci sesudahnya
	wait uint64   // 0 = terbuka; selain itu nomor penantiannya
	try  bool     // terbuka, tetapi baru percobaan sambung ulang: jalurnya belum tersambung
}

func (e *afterSess) addKey(ke []byte) {
	e.keys = append(e.keys[:len(e.keys):len(e.keys)], ke)
	e.keys = e.keys[max(0, len(e.keys)-backKeys):]
}

type SessAfter struct {
	live  func() int            // jumlah sesi yang terbuka
	pass  func() string         // password yang akan diganti sesudah sesi terakhir; "" = tidak diganti
	Lock  func(asked bool) bool // mengunci PC bila asked (sesinya minta) atau pengaturan PC ini memintanya; true = dikunci
	renew func(was string)      // password baru. was != "" = hanya bila password-nya masih yang itu
	After func(time.Duration, func())

	Mu     sync.Mutex // dipegang juga selama live, pass, lock, dan renew: pemanggil tidak boleh memegang Host.mu
	own    map[string]*afterSess
	owed   bool   // sesi yang sudah selesai minta PC dikunci sesudah sesi terakhir
	locked bool   // selama penantian ini PC-nya sudah dikunci (LockNow)
	was    string // password saat sesi terakhir putus
	n      uint64
	kicked []afterKick
}

// afterKick = pengontrol yang sesinya diakhiri dengan sengaja di sini. Kabarnya bisa tidak sampai bila jaringannya sedang putus, dan
// ia lalu menyambung ulang sendiri: sampai until ia ditolak dengan alasannya, sekalipun password-nya masih berlaku.
type afterKick struct {
	keys  [][]byte
	why   string
	until time.Time
}

// kickWait lebih lama daripada pengontrol mencoba sendiri. Sambungan yang dibuka orangnya tidak membawa bukti, jadi tidak ditolak.
const kickWait = 90 * time.Second

func NewSessAfter(live func() int, pass func() string, lock func(bool) bool, renew func(string)) *SessAfter {
	return &SessAfter{live: live, pass: pass, Lock: lock, renew: renew, own: map[string]*afterSess{},
		After: func(d time.Duration, f func()) { time.AfterFunc(d, f) }}
}

// Opened mencatat sesi baru; enter memasukkannya ke daftar sesi. back = SID sesi yang terbukti milik pengontrol yang sama (proved).
// lock = sesi lamanya yang putus minta PC dikunci sesudahnya, old = sambungan lamanya yang belum diketahui putus; pemanggil
// menutupnya. Pengontrol lain yang datang selagi password dan kuncinya ditunggu: keduanya dikerjakan dulu.
func (a *SessAfter) Opened(sid, back string, ref any, ke []byte, enter func()) (lock bool, old []any) {
	a.Mu.Lock()
	defer a.Mu.Unlock()
	e := &afterSess{ref: ref, who: sid}
	if p := a.own[back]; p != nil {
		e.who, e.keys, e.try = p.who, p.keys, true
		for k, o := range a.own {
			if o.who != p.who {
				continue
			}
			if delete(a.own, k); o.wait == 0 {
				old = append(old, o.ref)
			}
			lock = lock || o.lock
		}
		e.lock = lock
	} else {
		if a.dueLocked() {
			a.settleLocked(a.was)
		}
		a.locked = false
	}
	if len(ke) > 0 {
		e.addKey(ke)
	}
	a.own[sid] = e
	enter()
	return lock, old
}

// Whose = pengenal pengontrol sesi sid; sama untuk sesinya yang lain bila ia menyambung ulang.
func (a *SessAfter) Whose(sid string) string {
	a.Mu.Lock()
	defer a.Mu.Unlock()
	if e := a.own[sid]; e != nil {
		return e.who
	}
	return sid
}

// Renewed: sesi sid diteruskan lewat permintaan sambung baru, yang kunci verifikasinya ke. Bukti berikutnya memakai kunci itu; yang lama masih
// berlaku bila jawabannya tidak sampai ke pengontrolnya.
func (a *SessAfter) Renewed(sid string, ke []byte) {
	a.Mu.Lock()
	defer a.Mu.Unlock()
	if e := a.own[sid]; e != nil && len(ke) > 0 {
		e.addKey(ke)
	}
}

// Asks: sambungan lama sesi sid, yang baru diketahui putus, minta PC dikunci sesudahnya.
func (a *SessAfter) Asks(sid string) {
	a.Mu.Lock()
	defer a.Mu.Unlock()
	if e := a.own[sid]; e != nil {
		e.lock = true
	}
}

// Connected: jalur sesi sid tersambung, jadi pengontrolnya benar-benar kembali.
func (a *SessAfter) Connected(sid string) {
	a.Mu.Lock()
	defer a.Mu.Unlock()
	if e := a.own[sid]; e != nil && e.try {
		e.try, a.locked = false, false
	}
}

// Closed: sesi sid berakhir; leave mengeluarkannya dari daftar sesi dan mengembalikan jumlah yang tersisa. lost = putus karena
// jaringan (MayReturn), may = pengontrolnya lalu mungkin menyambung ulang sendiri, lock = sesi ini minta PC dikunci sesudahnya.
func (a *SessAfter) Closed(sid string, lost, may, lock bool, leave func() (left int)) {
	a.Mu.Lock()
	defer a.Mu.Unlock()
	left := leave()
	if lost {
		a.was = a.pass()
	}
	if e := a.own[sid]; lost && may && e != nil && len(e.keys) > 0 {
		e.lock, e.try = lock, false
		a.waitLocked(sid, e)
		return
	}
	delete(a.own, sid)
	a.owed = a.owed || lock
	if left > 0 || lost && a.waitingLocked() { // gangguan yang sama memutus sesi lain, dan pengontrolnya masih ditunggu
		return
	}
	a.settleLocked("")
}

func (a *SessAfter) waitLocked(sid string, e *afterSess) {
	a.n++
	n := a.n
	e.wait = n
	a.After(BackWait, func() {
		defer common.Guard("sesudah sesi")
		a.end(func(k string, o *afterSess) bool { return k == sid && o.wait == n })
	})
}

// Drop berhenti menunggu sesi yang dipilih which, mis. karena aksesnya dicabut. nil = semuanya, juga percobaan yang belum tersambung:
// program ini akan berhenti, atau PC-nya tidur. true = password baru dan kunci PC dikerjakan sekarang.
func (a *SessAfter) Drop(which func(ref any) bool) bool {
	if which != nil {
		return a.end(func(_ string, e *afterSess) bool { return which(e.ref) })
	}
	a.Mu.Lock()
	defer a.Mu.Unlock()
	due := a.dueLocked()
	if due {
		a.settleLocked(a.was)
	}
	return due
}

func (a *SessAfter) end(which func(sid string, e *afterSess) bool) bool {
	a.Mu.Lock()
	defer a.Mu.Unlock()
	due := a.dueLocked()
	for sid, e := range a.own {
		if e.wait != 0 && which(sid, e) {
			a.owed = a.owed || e.lock
			delete(a.own, sid)
		}
	}
	if !due || a.dueLocked() {
		return false
	}
	a.settleLocked(a.was)
	return true
}

// dueLocked: password dan kunci menunggu pengontrol yang putus, dan tidak ada sesi yang terbuka selain percobaan sambung ulang yang
// belum tersambung.
func (a *SessAfter) dueLocked() bool {
	try := 0
	for _, e := range a.own {
		if e.wait == 0 && e.try {
			try++
		}
	}
	return (try > 0 || a.waitingLocked()) && a.live() == try
}

func (a *SessAfter) waitingLocked() bool {
	for _, e := range a.own {
		if e.wait != 0 {
			return true
		}
	}
	return false
}

// askedLocked: sesi yang sudah berakhir, juga yang masih ditunggu atau dicoba, minta PC dikunci.
func (a *SessAfter) askedLocked() bool {
	for _, e := range a.own {
		if (e.wait != 0 || e.try) && e.lock {
			return true
		}
	}
	return a.owed
}

// settleLocked mengunci PC lebih dulu: menyimpan password bisa menunggu berkasnya.
func (a *SessAfter) settleLocked(was string) {
	if !a.locked {
		a.Lock(a.askedLocked())
	}
	for sid, e := range a.own {
		if e.wait != 0 {
			delete(a.own, sid)
		}
		e.try = false // percobaan yang masih berjalan menjadi sesi biasa
	}
	a.owed, a.locked = false, false
	a.renew(was)
}

// LockNow dipanggil saat layar privasi akan dibuka karena waktunya habis (PrivOwners.expire): kunci PC yang masih menunggu
// dikerjakan dulu, supaya desktopnya tidak terlihat, juga selagi sebuah percobaan sambung ulang belum tersambung. Pengontrol yang
// putus tetap ditunggu, dan passwordnya belum diganti. true = PC-nya baru saja dikunci.
func (a *SessAfter) LockNow() bool {
	a.Mu.Lock()
	defer a.Mu.Unlock()
	if a.locked || !a.dueLocked() {
		return false
	}
	a.locked = a.Lock(a.askedLocked())
	return a.locked
}

// Hold = password yang sekarang hanya berlaku untuk pengontrol yang sesinya putus; "" = tidak ada.
func (a *SessAfter) Hold() string {
	if a == nil {
		return ""
	}
	a.Mu.Lock()
	defer a.Mu.Unlock()
	if a.dueLocked() && a.pass() == a.was { // yang sudah diganti orang di PC ini berlaku untuk siapa pun
		return a.was
	}
	return ""
}

// Proved = SID sesi milik pemanggil yang mengirim bukti mac di verifikasi dengan konfirmasi conf; "" = bukan pengontrol sesi mana pun.
// Yang sedang ditunggu mendapat waktu lagi untuk membuka jalurnya.
func (a *SessAfter) Proved(conf, mac string) string {
	if a == nil || mac == "" {
		return ""
	}
	a.Mu.Lock()
	defer a.Mu.Unlock()
	for sid, e := range a.own {
		for _, ke := range e.keys {
			if proto.BackMACOK(ke, conf, mac) {
				if e.wait != 0 {
					a.waitLocked(sid, e)
				}
				return sid
			}
		}
	}
	return ""
}

// Kick mencatat pengontrol sesi yang dipilih which, yang terbuka maupun yang ditunggu, sebagai yang sengaja diputus karena why.
func (a *SessAfter) Kick(which func(ref any) bool, why string) {
	a.Mu.Lock()
	defer a.Mu.Unlock()
	now := time.Now()
	a.kicked = slices.DeleteFunc(a.kicked, func(k afterKick) bool { return now.After(k.until) })
	for _, e := range a.own {
		if len(e.keys) > 0 && which(e.ref) {
			a.kicked = append(a.kicked, afterKick{keys: e.keys, why: why, until: now.Add(kickWait)})
		}
	}
}

// kickedWhy = alasan pemanggil dengan bukti mac ini (lihat proved) sengaja diputus; "" = tidak.
func (a *SessAfter) kickedWhy(conf, mac string) string {
	if a == nil || mac == "" {
		return ""
	}
	a.Mu.Lock()
	defer a.Mu.Unlock()
	for _, k := range a.kicked {
		if time.Now().Before(k.until) && slices.ContainsFunc(k.keys, func(ke []byte) bool { return proto.BackMACOK(ke, conf, mac) }) {
			return k.why
		}
	}
	return ""
}

// ConnectWait = batas menyambung sesi baru.
const ConnectWait = 30 * time.Second

// SessUp mengingat apakah sesi pernah tersambung.
type SessUp struct{ Once atomic.Bool }

// Limit menjalankan end bila sesinya belum pernah tersambung sesudah wait. Yang pernah tersambung dan saat itu kebetulan
// "disconnected" dibiarkan: WebRTC sendiri yang memulihkannya, atau menyatakannya "failed".
func (u *SessUp) Limit(wait time.Duration, state func() webrtc.PeerConnectionState, end func()) {
	time.AfterFunc(wait, func() {
		if !u.Once.Load() && state() != webrtc.PeerConnectionStateConnected {
			end()
		}
	})
}

// PrivGrace = lama layar privasi bertahan setelah pengontrolnya terputus, menunggu ia menyambung ulang.
const PrivGrace = 30 * time.Second

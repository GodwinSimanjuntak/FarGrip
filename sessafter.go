package main

// Yang dikerjakan sesudah sesi terakhir di PC ini berakhir: password baru ("Ganti password: Setiap sesi selesai") dan mengunci
// Windows ("Kunci PC ini setelah sesi berakhir", atau "Kunci setelah sesi" dari pengontrol). Aturannya di sini, tanpa Win32, supaya
// bisa dites di Linux; pelaksanaannya Host.lockAfter dan Host.renewPw (host_windows.go).
//
//   - Sesi yang diakhiri dengan sengaja, oleh pengontrol, orang di PC ini, atau akses yang dicabut: keduanya saat itu juga, sebelum
//     hub dikabari (sessEnd).
//   - Sesi yang putus karena jaringan: keduanya menunggu backWait, dan batal bila pengontrol yang sama kembali. Dulu passwordnya
//     sudah diganti dan PC-nya sudah terkunci sebelum pengontrol sempat menyambung ulang. Sesi yang putus dan tidak bisa kembali
//     sendiri (Terminal, atau yang disetujui tanpa password) tidak mengakhiri penantian sesi lain.
//
// Selama menunggu, password yang akan diganti hanya diterima dari pengontrol yang sesinya putus. Ia membuktikannya dengan kunci
// sesi lamanya (backMAC), jadi alamatnya boleh berganti. Buktinya ikut di isian mac pesan "pake-ok", yang diteruskan juga oleh hub
// versi lama; pengontrol versi lama tidak mengirimnya, dan sesudah sesinya putus sambungannya dianggap sambungan orang lain.

import (
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/webrtc/v4"
)

// backWait = lama menunggu pengontrol menyambung ulang sendiri. Selama jaringannya mati ia mencoba terus sampai 55 detik sesudah
// putus (RC_FOR di web/app.js); di sini sesinya baru dinyatakan putus 30 detik sesudahnya, jadi ditunggu sampai ±59 detik dan
// percobaan terakhirnya masih terkejar. Percobaan yang sampai ke PC ini, paling banyak tiga, mengulang hitungannya. Sedikit di bawah privGrace: PC-nya terkunci sebelum layar privasi dibuka.
// Hitungan layar privasi tidak ikut diulang; bila habis lebih dulu, PC-nya dikunci saat itu (lockNow).
const backWait = privGrace - time.Second

// backKeys = kunci sesi lama yang masih diterima sebagai bukti: sesi yang putus dan tiap percobaan sesudahnya (RC_MAX di web/app.js).
const backKeys = 4

// Alasan Close untuk sesi yang berakhir karena jaringan, selain "koneksi failed" dari WebRTC.
const (
	byeLost  = "koneksi pengontrol ke hub putus"
	byeAgain = "koneksi diganti sambungan ulang"
)

// mayReturn: sesi yang berakhir dengan alasan ini putus karena jaringan, jadi pengontrolnya mungkin menyambung ulang sendiri.
// "koneksi closed" tidak termasuk: pengontrolnya menutup koneksinya dengan rapi, mis. halamannya ditinggalkan.
func mayReturn(reason string) bool {
	switch reason {
	case "koneksi failed", "timeout menyambung", byeLost, byeAgain:
		return true
	}
	return false
}

// afterSess = satu sesi yang terbuka, atau yang putus dan pengontrolnya ditunggu.
type afterSess struct {
	ref  any      // sesinya sendiri (*Session)
	who  string   // sama untuk semua sambungan satu pengontrol yang menyambung ulang: SID sesi pertamanya
	keys [][]byte // kunci sesi yang membuktikan pengontrol ini; kosong = tidak bisa dibuktikan
	lock bool     // ditunggu atau dicoba: sesi ini minta PC dikunci sesudahnya
	wait uint64   // 0 = terbuka; selain itu nomor penantiannya
	try  bool     // terbuka, tetapi baru percobaan sambung ulang: jalurnya belum tersambung
}

type sessAfter struct {
	live  func() int            // jumlah sesi yang terbuka
	pass  func() string         // password yang akan diganti sesudah sesi terakhir; "" = tidak diganti
	lock  func(asked bool) bool // mengunci PC bila asked (sesinya minta) atau pengaturan PC ini memintanya; true = dikunci
	renew func(was string)      // password baru. was != "" = hanya bila password-nya masih yang itu
	after func(time.Duration, func())

	mu     sync.Mutex // dipegang juga selama live, pass, lock, dan renew: pemanggil tidak boleh memegang Host.mu
	own    map[string]*afterSess
	owed   bool   // sesi yang sudah selesai minta PC dikunci sesudah sesi terakhir
	locked bool   // selama penantian ini PC-nya sudah dikunci (lockNow)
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

func newSessAfter(live func() int, pass func() string, lock func(bool) bool, renew func(string)) *sessAfter {
	return &sessAfter{live: live, pass: pass, lock: lock, renew: renew, own: map[string]*afterSess{},
		after: func(d time.Duration, f func()) { time.AfterFunc(d, f) }}
}

// opened mencatat sesi baru; enter memasukkannya ke daftar sesi. back = SID sesi yang terbukti milik pengontrol yang sama (proved).
// lock = sesi lamanya yang putus minta PC dikunci sesudahnya, old = sambungan lamanya yang belum diketahui putus; pemanggil
// menutupnya. Pengontrol lain yang datang selagi password dan kuncinya ditunggu: keduanya dikerjakan dulu.
func (a *sessAfter) opened(sid, back string, ref any, ke []byte, enter func()) (lock bool, old []any) {
	a.mu.Lock()
	defer a.mu.Unlock()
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
		e.keys = append(e.keys[:len(e.keys):len(e.keys)], ke)
		e.keys = e.keys[max(0, len(e.keys)-backKeys):]
	}
	a.own[sid] = e
	enter()
	return lock, old
}

// whose = pengenal pengontrol sesi sid; sama untuk sesinya yang lain bila ia menyambung ulang.
func (a *sessAfter) whose(sid string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e := a.own[sid]; e != nil {
		return e.who
	}
	return sid
}

// asks: sambungan lama sesi sid, yang baru diketahui putus, minta PC dikunci sesudahnya.
func (a *sessAfter) asks(sid string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e := a.own[sid]; e != nil {
		e.lock = true
	}
}

// connected: jalur sesi sid tersambung, jadi pengontrolnya benar-benar kembali.
func (a *sessAfter) connected(sid string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e := a.own[sid]; e != nil && e.try {
		e.try, a.locked = false, false
	}
}

// closed: sesi sid berakhir; leave mengeluarkannya dari daftar sesi dan mengembalikan jumlah yang tersisa. lost = putus karena
// jaringan (mayReturn), may = pengontrolnya lalu mungkin menyambung ulang sendiri, lock = sesi ini minta PC dikunci sesudahnya.
func (a *sessAfter) closed(sid string, lost, may, lock bool, leave func() (left int)) {
	a.mu.Lock()
	defer a.mu.Unlock()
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

func (a *sessAfter) waitLocked(sid string, e *afterSess) {
	a.n++
	n := a.n
	e.wait = n
	a.after(backWait, func() {
		defer guard("sesudah sesi")
		a.end(func(k string, o *afterSess) bool { return k == sid && o.wait == n })
	})
}

// drop berhenti menunggu sesi yang dipilih which, mis. karena aksesnya dicabut. nil = semuanya, juga percobaan yang belum tersambung:
// program ini akan berhenti, atau PC-nya tidur. true = password baru dan kunci PC dikerjakan sekarang.
func (a *sessAfter) drop(which func(ref any) bool) bool {
	if which != nil {
		return a.end(func(_ string, e *afterSess) bool { return which(e.ref) })
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	due := a.dueLocked()
	if due {
		a.settleLocked(a.was)
	}
	return due
}

func (a *sessAfter) end(which func(sid string, e *afterSess) bool) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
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
func (a *sessAfter) dueLocked() bool {
	try := 0
	for _, e := range a.own {
		if e.wait == 0 && e.try {
			try++
		}
	}
	return (try > 0 || a.waitingLocked()) && a.live() == try
}

func (a *sessAfter) waitingLocked() bool {
	for _, e := range a.own {
		if e.wait != 0 {
			return true
		}
	}
	return false
}

// askedLocked: sesi yang sudah berakhir, juga yang masih ditunggu atau dicoba, minta PC dikunci.
func (a *sessAfter) askedLocked() bool {
	for _, e := range a.own {
		if (e.wait != 0 || e.try) && e.lock {
			return true
		}
	}
	return a.owed
}

// settleLocked mengunci PC lebih dulu: menyimpan password bisa menunggu berkasnya.
func (a *sessAfter) settleLocked(was string) {
	if !a.locked {
		a.lock(a.askedLocked())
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

// lockNow dipanggil saat layar privasi akan dibuka karena waktunya habis (privOwners.expire): kunci PC yang masih menunggu
// dikerjakan dulu, supaya desktopnya tidak terlihat, juga selagi sebuah percobaan sambung ulang belum tersambung. Pengontrol yang
// putus tetap ditunggu, dan passwordnya belum diganti. true = PC-nya baru saja dikunci.
func (a *sessAfter) lockNow() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.locked || !a.dueLocked() {
		return false
	}
	a.locked = a.lock(a.askedLocked())
	return a.locked
}

// hold = password yang sekarang hanya berlaku untuk pengontrol yang sesinya putus; "" = tidak ada.
func (a *sessAfter) hold() string {
	if a == nil {
		return ""
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.dueLocked() && a.pass() == a.was { // yang sudah diganti orang di PC ini berlaku untuk siapa pun
		return a.was
	}
	return ""
}

// proved = SID sesi milik pemanggil yang mengirim bukti mac di verifikasi dengan konfirmasi conf; "" = bukan pengontrol sesi mana pun.
// Yang sedang ditunggu mendapat waktu lagi untuk membuka jalurnya.
func (a *sessAfter) proved(conf, mac string) string {
	if a == nil || mac == "" {
		return ""
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for sid, e := range a.own {
		for _, ke := range e.keys {
			if backMACOK(ke, conf, mac) {
				if e.wait != 0 {
					a.waitLocked(sid, e)
				}
				return sid
			}
		}
	}
	return ""
}

// kick mencatat pengontrol sesi yang dipilih which, yang terbuka maupun yang ditunggu, sebagai yang sengaja diputus karena why.
func (a *sessAfter) kick(which func(ref any) bool, why string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	a.kicked = slices.DeleteFunc(a.kicked, func(k afterKick) bool { return now.After(k.until) })
	for _, e := range a.own {
		if len(e.keys) > 0 && which(e.ref) {
			a.kicked = append(a.kicked, afterKick{keys: e.keys, why: why, until: now.Add(kickWait)})
		}
	}
}

// kickedWhy = alasan pemanggil dengan bukti mac ini (lihat proved) sengaja diputus; "" = tidak.
func (a *sessAfter) kickedWhy(conf, mac string) string {
	if a == nil || mac == "" {
		return ""
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, k := range a.kicked {
		if time.Now().Before(k.until) && slices.ContainsFunc(k.keys, func(ke []byte) bool { return backMACOK(ke, conf, mac) }) {
			return k.why
		}
	}
	return ""
}

// connectWait = batas menyambung sesi baru.
const connectWait = 30 * time.Second

// sessUp mengingat apakah sesi pernah tersambung.
type sessUp struct{ once atomic.Bool }

// limit menjalankan end bila sesinya belum pernah tersambung sesudah wait. Yang pernah tersambung dan saat itu kebetulan
// "disconnected" dibiarkan: WebRTC sendiri yang memulihkannya, atau menyatakannya "failed".
func (u *sessUp) limit(wait time.Duration, state func() webrtc.PeerConnectionState, end func()) {
	time.AfterFunc(wait, func() {
		if !u.once.Load() && state() != webrtc.PeerConnectionStateConnected {
			end()
		}
	})
}

package access

import (
	"cmp"
	"crypto/sha256"
	"maps"
	"slices"
	"sync"
	"time"
)

// guessLog = percobaan yang salah untuk satu rahasia PC ini (password PC, atau kunci akun), satu jam terakhir (KAM-11, KAM-13).
// Rahasianya bisa ditebak, jadi jumlah tebakannya dibatasi dari berapa pun alamat. Yang pernah lolos dengan rahasia itu punya jatah
// bersama sendiri: orang asing yang menghabiskan jatahnya tidak bisa mengunci pemiliknya.
type guessLog struct {
	perSrc, perPC int
	secret        [32]byte // hash rahasianya; yang lolos dengan yang lama tidak dikenal lagi sesudah diganti
	tries         []guessTry
	known         knownSrc
	since         time.Time // yang dihitung untuk perPC: sejak jeda terakhir
	until         time.Time // jeda: sampai saat ini hanya sumber yang dikenal yang boleh mencoba
	pause         time.Duration
}

type guessTry struct {
	src   string
	at    time.Time
	known bool
}

const (
	// Yang salah per jam dari satu sumber yang dikenal, dan dari semuanya. Sambungan yang putus di tengah verifikasi juga dihitung, dan di
	// jaringan yang jelek aplikasi mencoba empat kali semenit.
	guessKnown    = 240
	guessKnownAll = 480
	guessPauseMin = 5 * time.Minute // jeda pertama; tiap kali habis lagi dua kali lipat, sampai guessPauseMax
	guessPauseMax = time.Hour
	guessKnownMax = 64 // sumber yang diingat, dan selama apa
	guessKnownTTL = 30 * 24 * time.Hour
)

func newGuessLog(perSrc, perPC int) *guessLog {
	return &guessLog{perSrc: perSrc, perPC: perPC, known: knownSrc{}}
}

func (l *guessLog) lastHour(now time.Time) {
	l.tries = slices.DeleteFunc(l.tries, func(t guessTry) bool { return now.Sub(t.at) >= time.Hour })
}

// allow mencatat satu percobaan menebak secret dari src, dan mengembalikan false bila ia harus menunggu. Yang ternyata benar dihapus
// lagi (passed).
func (l *guessLog) allow(src, secret string, now time.Time) bool {
	if h := sha256.Sum256([]byte(secret)); h != l.secret {
		l.secret, l.known = h, knownSrc{}
	}
	l.lastHour(now)
	known := l.known.has(src, now)
	mine, all := 0, 0
	for _, t := range l.tries {
		if t.src == src {
			mine++
		}
		if t.known == known && (known || t.at.After(l.since)) {
			all++
		}
	}
	switch {
	case known:
		if mine >= guessKnown || all >= guessKnownAll {
			return false
		}
	case mine >= l.perSrc || now.Before(l.until):
		return false
	case all >= l.perPC:
		if now.Sub(l.until) > 2*guessPauseMax { // sudah lama tenang
			l.pause = 0
		}
		l.pause = min(max(2*l.pause, guessPauseMin), guessPauseMax)
		l.until, l.since = now.Add(l.pause), now
		return false
	}
	l.tries = append(l.tries, guessTry{src, now, known})
	return true
}

// passed: src terbukti memegang secret, jadi yang gagal dari sana sebelumnya bukan tebakan.
func (l *guessLog) passed(src, secret string, now time.Time) {
	if sha256.Sum256([]byte(secret)) != l.secret { // diganti selagi diperiksa
		return
	}
	l.tries = slices.DeleteFunc(l.tries, func(t guessTry) bool { return t.src == src })
	l.known.add(src, now)
}

// count = percobaan salah sejam terakhir, dari semua sumber.
func (l *guessLog) count(now time.Time) int {
	l.lastHour(now)
	return len(l.tries)
}

// knownSrc = sumber yang pernah lolos verifikasi. Hanya di memori: sesudah FarGrip dimulai ulang, sambungan pertama yang berhasil
// mengisinya lagi.
type knownSrc map[string]time.Time

func (k knownSrc) has(src string, now time.Time) bool {
	t, ok := k[src]
	return ok && now.Sub(t) < guessKnownTTL
}

func (k knownSrc) add(src string, now time.Time) {
	k[src] = now
	for len(k) > guessKnownMax {
		old := ""
		for s, t := range k {
			if old == "" || t.Before(k[old]) {
				old = s
			}
		}
		delete(k, old)
	}
}

// evictLocked memberi tempat di antrean verifikasi yang penuh. Yang dibuang yang tertua dari sumber yang paling banyak memegangnya,
// dan yang dikenal paling akhir; dulu semua orang ditolak, jadi 32 alamat cukup untuk menutup PC ini bagi pemiliknya. Percobaan yang
// dibuang tetap dihitung salah (g.mu dipegang).
func (g *AuthGate) evictLocked(now time.Time) {
	held := map[string]int{}
	for _, w := range g.pakes {
		held[w.src]++
	}
	rank := func(w *pakeWait) int {
		if l := g.guess[w.m.Mode]; l != nil && l.known.has(w.src, now) {
			return -1
		}
		return held[w.src]
	}
	worst := ""
	for sid, w := range g.pakes {
		if o := g.pakes[worst]; o == nil || cmp.Or(cmp.Compare(rank(o), rank(w)), w.failAt.Compare(o.failAt)) < 0 {
			worst = sid
		}
	}
	if w := g.pakes[worst]; w != nil {
		w.timer.Stop()
		delete(g.pakes, worst)
	}
}

// AskGate = permintaan izin yang boleh memunculkan dialog. Mode "ask" tidak punya rahasia yang bisa salah, jadi tanpa batas orang asing
// bisa memunculkan dialog terus sampai ada yang menekan Izinkan (KAM-34).
type AskGate struct {
	src  *RateLimiter // dari satu sumber
	all  *RateLimiter // dari semua yang belum pernah diizinkan
	good knownSrc
}

func NewAskGate() *AskGate {
	return &AskGate{src: &RateLimiter{Hits: map[string][]time.Time{}, N: 3, Per: 10 * time.Minute},
		all: &RateLimiter{Hits: map[string][]time.Time{}, N: 10, Per: 10 * time.Minute}, good: knownSrc{}}
}

func (a *AskGate) Allow(src string) bool {
	return a.src.Allow(src) && (a.good.has(src, time.Now()) || a.all.Allow(""))
}

// Answered mencatat jawaban orang di PC ini.
func (a *AskGate) Answered(src, ans string) {
	if ans == "allow" || ans == "view" {
		a.good.add(src, time.Now())
		a.src.Forget(src)
	}
}

// SidLog = ID sesi yang sudah dipakai sesi di sini selama sidKeep terakhir; hub membuatnya acak, jadi yang datang dua kali tidak wajar.
// Hanya diisi pemanggil yang sudah terbukti atau disetujui, jadi orang asing tidak bisa memenuhinya.
type SidLog struct {
	mu sync.Mutex
	at map[string]time.Time
}

const sidKeep = 15 * time.Minute // lebih lama daripada pertanyaan izinnya; sesi yang masih jalan diperiksa sendiri

func (l *SidLog) Fresh(sid string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	maps.DeleteFunc(l.at, func(_ string, t time.Time) bool { return now.Sub(t) > sidKeep })
	if _, dup := l.at[sid]; dup {
		return false
	}
	if l.at == nil {
		l.at = map[string]time.Time{}
	}
	l.at[sid] = now
	return true
}

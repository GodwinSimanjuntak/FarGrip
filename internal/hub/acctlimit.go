package hub

// Pembatas akun di hub. Tiga hal yang dijaga:
//   - password akun ditebak pelan-pelan saja, dari berapa pun alamat;
//   - orang asing yang menebak tidak bisa mengunci pemiliknya: alamat yang pernah berhasil masuk ke akun itu, atau PC akun itu
//     tersambung dari sana, tidak ikut menunggu (KAM-42);
//   - menghitung hash password, yang sengaja dibuat berat, tidak menghabiskan CPU hub (KAM-31).

import (
	"context"
	"strings"
	"sync"
	"time"

	"fargrip/internal/access"
	"fargrip/internal/common"
	"fargrip/internal/relay"
)

type acctLimits struct {
	ip     *addrLimiter        // semua permintaan akun
	join   *addrLimiter        // akun baru
	google *addrLimiter        // langkah masuk dengan Google; sekali masuk 5 sampai 6 permintaan, dan tidak ada yang bisa ditebak di sana (googleTries)
	left   *addrLimiter        // pesan keluar yang tertunda; sendiri, supaya yang diulang tiap menit tidak menghabiskan jatah masuk akun
	login  guessLimit          // password akun
	mails  guessLimit          // email kode lupa password
	codes  guessLimit          // kode lupa password yang dicoba
	pcs    guessLimit          // sambungan ke PC akun itu dengan kunci akun, untuk semua PC-nya bersama (KAM-11)
	asked  *access.RateLimiter // akun yang kodenya diminta selama kode itu masih berlaku
	mine   *access.RateLimiter // ganti password dan hapus akun: hanya yang sudah masuk yang sampai ke sini
	walls  *access.RateLimiter // unggahan wallpaper satu PC
	known  knownAddrs
	hash   hashGate
}

func newAcctLimits() *acctLimits {
	per := func(n int, d time.Duration) *access.RateLimiter {
		return &access.RateLimiter{Hits: map[string][]time.Time{}, N: n, Per: d}
	}
	return &acctLimits{
		ip: limitAddrs(10, 40, time.Minute), google: limitAddrs(60, 240, time.Minute), join: limitAddrs(10, 40, time.Hour), left: limitAddrs(10, 40, time.Minute),
		login: guessLimit{one: per(8, 15*time.Minute), all: per(30, time.Hour), known: per(60, time.Hour)},
		mails: guessLimit{one: per(4, time.Hour), all: per(8, time.Hour), known: per(8, time.Hour)},
		codes: guessLimit{one: per(10, 24*time.Hour), all: per(20, 24*time.Hour), known: per(20, 24*time.Hour)},
		// Kurang dari jatah tiap PC (AcctFailsPerHour), supaya orang asing tidak menghabiskannya bagi pemiliknya yang belum dikenal PC itu. Yang
		// dikenal akunnya tidak dihitung di sini; PC-nya sendiri membatasinya.
		pcs:   guessLimit{one: per(10, time.Hour), all: per(20, time.Hour)},
		asked: per(1, 15*time.Minute), mine: per(8, 15*time.Minute), walls: per(20, time.Hour),
		known: knownAddrs{m: map[string]map[string]time.Time{}},
		hash:  hashGate{any: make(chan struct{}, 1), known: make(chan struct{}, 1), src: map[string]int{}},
	}
}

// guessLimit = percobaan untuk satu akun: dari satu alamat, dari semua alamat yang belum dikenal akun itu, dan dari semua yang
// dikenalnya. Dua yang terakhir dipisah supaya orang asing yang menghabiskan jatahnya tidak menghabiskan jatah pemiliknya.
type guessLimit struct{ one, all, known *access.RateLimiter }

// take mencatat satu percobaan untuk akun email dari src; undo membatalkannya, untuk yang ternyata benar atau tidak jadi diperiksa.
func (g *guessLimit) take(email, src string, known bool) (undo func(), ok bool) {
	k, all := email+" "+src, g.all
	if known {
		all = g.known
	}
	if !g.one.Allow(k) {
		return nil, false
	}
	if !all.Allow(email) {
		g.one.Undo(k)
		return nil, false
	}
	return func() { g.one.Undo(k); all.Undo(email) }, true
}

// forget: src terbukti memegang akun email, jadi yang salah dari sana sebelumnya tidak dihitung lagi.
func (g *guessLimit) forget(email, src string) { g.one.Forget(email + " " + src) }

const (
	knownPer  = 32 // alamat yang diingat per akun
	knownKeep = 60 * 24 * time.Hour
)

// knownAddrs = alamat yang terbukti memegang akun: berhasil masuk, atau PC akun itu tersambung dari sana. Hanya di memori; PC yang
// tersambung lagi sesudah hub dimulai ulang mengisinya kembali.
type knownAddrs struct {
	mu sync.Mutex
	m  map[string]map[string]time.Time
}

func (k *knownAddrs) add(email, src string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	at := k.m[email]
	if at == nil {
		at = map[string]time.Time{}
		k.m[email] = at
	}
	at[src] = time.Now()
	for len(at) > knownPer {
		old := ""
		for s, t := range at {
			if old == "" || t.Before(at[old]) {
				old = s
			}
		}
		delete(at, old)
	}
}

func (k *knownAddrs) has(email, src string) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	t, ok := k.m[email][src]
	return ok && time.Since(t) < knownKeep
}

func (k *knownAddrs) drop(email string) {
	k.mu.Lock()
	delete(k.m, email)
	k.mu.Unlock()
}

const (
	hashQueue  = 64
	hashPerSrc = 2 // yang menunggu dari satu alamat
	hashWait   = 10 * time.Second
)

// hashGate: satu hitungan pada satu waktu untuk semua orang, dan satu tempat lagi hanya untuk alamat yang dikenal akunnya, supaya
// pemiliknya tetap bisa masuk selagi hub dibanjiri. Sesudah dipakai, tempatnya istirahat selama hitungannya tadi: masing-masing
// paling banyak separuh core.
type hashGate struct {
	any, known chan struct{}
	mu         sync.Mutex
	waiting    int
	src        map[string]int
}

func (g *hashGate) enter(ctx context.Context, src string, known bool) (leave func(), ok bool) {
	g.mu.Lock()
	if g.src[src] >= hashPerSrc || g.waiting >= hashQueue && !known {
		g.mu.Unlock()
		return nil, false
	}
	g.waiting++
	g.src[src]++
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		g.waiting--
		relay.Decr(g.src, src)
		g.mu.Unlock()
	}()
	var mine chan struct{} // nil = tidak pernah terpilih
	if known {
		mine = g.known
	}
	t := time.NewTimer(hashWait)
	defer t.Stop()
	var slot chan struct{}
	select {
	case mine <- struct{}{}:
		slot = mine
	case g.any <- struct{}{}:
		slot = g.any
	case <-t.C:
		return nil, false
	case <-ctx.Done():
		return nil, false
	}
	at := time.Now()
	return sync.OnceFunc(func() { time.AfterFunc(time.Since(at), func() { <-slot }) }), true
}

// cleanEmail = alamat email untuk akun, huruf kecil. Yang memuat karakter kontrol ditolak: alamatnya ditulis di log (KAM-52).
func cleanEmail(s string) (string, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	return s, len(s) <= 254 && emailRe.MatchString(s) && common.LogText(s) == s
}

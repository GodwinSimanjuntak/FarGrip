package access

import (
	"cmp"
	"net"
	"slices"
	"strings"
	"sync"
	"time"
)

// LimitKey = kunci pembatas untuk sebuah alamat: IPv6 dihitung per /64 (satu sambungan rumah memegang 2^64
// alamat, jadi berganti alamat tidak boleh berarti jatah baru); IPv4 per alamat.
func LimitKey(addr string) string {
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

// RateLimiter: paling banyak n kejadian per jangka waktu per, untuk tiap kunci.
type RateLimiter struct {
	mu   sync.Mutex
	Hits map[string][]time.Time
	N    int
	Per  time.Duration
	Max  int       // kunci yang diingat; 0 = LimiterKeys
	full time.Time // terakhir kali tidak ada yang bisa dibuang
}

const LimiterKeys = 50_000

func (l *RateLimiter) Allow(k string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if _, known := l.Hits[k]; !known && len(l.Hits) >= cmp.Or(l.Max, LimiterKeys) && !l.room(now) {
		return false
	}
	var keep []time.Time
	for _, t := range l.Hits[k] {
		if now.Sub(t) < l.Per {
			keep = append(keep, t)
		}
	}
	if len(keep) >= l.N {
		l.Hits[k] = keep
		return false
	}
	l.Hits[k] = append(keep, now)
	return true
}

// Free: k belum menghabiskan jatahnya. Tidak mencatat apa pun.
func (l *RateLimiter) Free(k string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now, n := time.Now(), 0
	for _, t := range l.Hits[k] {
		if now.Sub(t) < l.Per {
			n++
		}
	}
	return n < l.N
}

// Forget menghapus semua hitungan untuk k; undo hanya yang terakhir.
func (l *RateLimiter) Forget(k string) {
	l.mu.Lock()
	delete(l.Hits, k)
	l.mu.Unlock()
}

func (l *RateLimiter) Undo(k string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if ts := l.Hits[k]; len(ts) > 1 {
		l.Hits[k] = ts[:len(ts)-1]
	} else {
		delete(l.Hits, k)
	}
}

// room: tabelnya penuh. Yang waktunya sudah lewat dibuang, lalu sepersepuluh yang paling lama diam: yang baru tidak boleh ditolak
// hanya karena seseorang memenuhi tabelnya (KAM-10). Yang jatahnya sudah habis tidak pernah dibuang, supaya memenuhi tabel tidak
// menjadi cara mendapat jatah baru.
func (l *RateLimiter) room(now time.Time) bool {
	if now.Sub(l.full) < time.Second {
		return false
	}
	type key struct {
		k  string
		at time.Time
	}
	var idle []key
	for k, ts := range l.Hits {
		if len(ts) == 0 || now.Sub(ts[len(ts)-1]) >= l.Per {
			delete(l.Hits, k)
		} else if len(ts) < l.N {
			idle = append(idle, key{k, ts[len(ts)-1]})
		}
	}
	most := cmp.Or(l.Max, LimiterKeys)
	if len(l.Hits) >= most*9/10 {
		slices.SortFunc(idle, func(a, b key) int { return a.at.Compare(b.at) })
		for _, x := range idle[:min(len(idle), max(1, most/10))] {
			delete(l.Hits, x.k)
		}
	}
	if len(l.Hits) < most {
		return true
	}
	l.full = now
	return false
}

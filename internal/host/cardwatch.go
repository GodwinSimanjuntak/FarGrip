package host

// Kartu jaringan yang menyala berubah sesudah PC ini mendaftar ke hub, mis. kabelnya baru dicolokkan: hub harus tahu, karena
// kartu itulah yang dibangunkan bila PC ini mati (wol.go).

import (
	"slices"
	"sync"
	"time"
)

const (
	cardLook   = 5 * time.Second  // seberapa sering daftarnya dilihat
	cardSettle = 10 * time.Second // daftar yang baru harus tetap selama ini
	cardMost   = 10 * time.Minute // paling lama, untuk kartu yang hidup-mati terus: jedanya berlipat tiap kali mendaftar ulang
	cardCalm   = 30 * time.Minute // sesudah selama ini tanpa mendaftar ulang, jedanya mulai dari awal lagi
)

type cardWatch struct {
	mu    sync.Mutex
	told  []string // kartu yang menyala saat pendaftaran terakhir
	cur   []string // daftar lain yang sedang ditunggu tetap
	since time.Time
	need  time.Duration
	last  time.Time // kapan terakhir mendaftar ulang karena ini
}

// register: PC ini mendaftar ke hub dengan cards.
func (w *cardWatch) register(cards []string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.told, w.cur = slices.Sorted(slices.Values(cards)), nil
}

// due: daftar kartu berubah sejak pendaftaran terakhir dan sudah tetap. Tanpa satu pun kartu tidak ada yang dilaporkan: PC ini
// sedang tidak punya jaringan, dan kartu yang terakhir dikenal hub tetap yang terbaik untuk membangunkannya.
func (w *cardWatch) due(now time.Time, cards []string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	cards = slices.Sorted(slices.Values(cards))
	switch {
	case len(cards) == 0 || slices.Equal(cards, w.told):
		w.cur = nil
		return false
	case !slices.Equal(cards, w.cur):
		w.cur, w.since = cards, now
		return false
	}
	if w.need == 0 || now.Sub(w.last) > cardCalm {
		w.need = cardSettle
	}
	return now.Sub(w.since) >= w.need
}

// again: PC ini mendaftar ulang sekarang karena due.
func (w *cardWatch) again(now time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.cur, w.last, w.need = nil, now, min(2*w.need, cardMost)
}

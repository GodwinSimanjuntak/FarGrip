package main

import (
	"sync"
	"time"
)

// dirWait = paling lama halaman Pengaturan menunggu letak folder unduhan.
const dirWait = 2 * time.Second

// lateDir mencari letak sebuah folder tanpa menahan pemanggilnya terlalu lama: folder Downloads yang dipindahkan ke jaringan
// yang mati bisa lama tidak menjawab. Yang belum selesai diteruskan di latar, satu pencarian pada satu waktu.
type lateDir struct {
	mu   sync.Mutex
	done chan struct{} // pencarian yang sedang jalan; nil = tidak ada
	at   time.Time     // kapan pencarian itu mulai
	path string        // hasil yang terakhir
}

// get = letaknya menurut find, ditunggu paling lama wait sejak pencariannya mulai. ok=false: belum selesai; path lalu hasil
// yang terakhir, atau "" bila belum pernah ada.
func (l *lateDir) get(find func() string, wait time.Duration) (path string, ok bool) {
	l.mu.Lock()
	if l.done == nil {
		done := make(chan struct{})
		l.done, l.at = done, time.Now()
		go func() {
			p := find()
			l.mu.Lock()
			l.path, l.done = p, nil
			l.mu.Unlock()
			close(done)
		}()
	}
	done, left := l.done, time.Until(l.at.Add(wait))
	l.mu.Unlock()
	if left > 0 {
		select {
		case <-done:
			ok = true
		case <-time.After(left):
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.path, ok
}

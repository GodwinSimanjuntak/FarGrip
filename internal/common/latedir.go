package common

import (
	"sync"
	"time"
)

// DirWait = paling lama halaman Pengaturan menunggu letak folder unduhan.
const DirWait = 2 * time.Second

// LateDir mencari letak sebuah folder tanpa menahan pemanggilnya terlalu lama: folder Downloads yang dipindahkan ke jaringan
// yang mati bisa lama tidak menjawab. Yang belum selesai diteruskan di latar, satu pencarian pada satu waktu.
type LateDir struct {
	Mu   sync.Mutex
	Done chan struct{} // pencarian yang sedang jalan; nil = tidak ada
	at   time.Time     // kapan pencarian itu mulai
	Path string        // hasil yang terakhir
}

// Get = letaknya menurut find, ditunggu paling lama wait sejak pencariannya mulai. ok=false: belum selesai; path lalu hasil
// yang terakhir, atau "" bila belum pernah ada.
func (l *LateDir) Get(find func() string, wait time.Duration) (path string, ok bool) {
	l.Mu.Lock()
	if l.Done == nil {
		done := make(chan struct{})
		l.Done, l.at = done, time.Now()
		go func() {
			p := find()
			l.Mu.Lock()
			l.Path, l.Done = p, nil
			l.Mu.Unlock()
			close(done)
		}()
	}
	done, left := l.Done, time.Until(l.at.Add(wait))
	l.Mu.Unlock()
	if left > 0 {
		select {
		case <-done:
			ok = true
		case <-time.After(left):
		}
	}
	l.Mu.Lock()
	defer l.Mu.Unlock()
	return l.Path, ok
}

package common

import (
	"sync"
	"time"
)

type Closer interface {
	Close(reason string, notify bool)
}

// CloseAll menutup semua sesi di list bersamaan (satu yang macet tidak menahan yang lain); done tertutup setelah semuanya.
func CloseAll(list []Closer, reason string) (done <-chan struct{}) {
	var wg sync.WaitGroup
	for _, s := range list {
		wg.Go(func() {
			defer Guard("tutup sesi")
			s.Close(reason, true)
		})
	}
	all := make(chan struct{})
	go func() { wg.Wait(); close(all) }()
	return all
}

// WaitClosed menunggu done, mis. dari CloseAll, paling lama wait: kabar lewat hub masih keluar di koneksi hub yang sekarang, tapi hub yang
// macet tidak menahan pemanggilnya.
func WaitClosed(done <-chan struct{}, wait time.Duration) {
	select {
	case <-done:
	case <-time.After(wait):
	}
}

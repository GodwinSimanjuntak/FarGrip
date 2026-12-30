package common

import (
	"sync/atomic"
	"testing"
	"time"
)

// Folder yang tidak menjawab menahan halaman Pengaturan paling lama sebentar, dan hanya sekali. Hasilnya dipakai begitu ada.
func TestLateDir(t *testing.T) {
	const wait = 150 * time.Millisecond
	var asked atomic.Int32
	answer, found := make(chan struct{}), make(chan struct{}, 1)
	l := &LateDir{}
	slow := func() string { asked.Add(1); <-answer; defer func() { found <- struct{}{} }(); return `X:\unduhan` }
	start := time.Now()
	if p, ok := l.Get(slow, wait); p != "" || ok || time.Since(start) > 5*time.Second {
		t.Fatalf("folder yang tidak menjawab: %q, %v, sesudah %v", p, ok, time.Since(start))
	}
	start = time.Now()
	if _, ok := l.Get(slow, wait); ok || time.Since(start) > wait || asked.Load() != 1 {
		t.Fatalf("yang kedua menunggu lagi %v, dicari %d kali", time.Since(start), asked.Load())
	}
	close(answer)
	<-found
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if p, ok := l.Get(func() string { return `X:\unduhan` }, wait); ok && p == `X:\unduhan` {
			break
		} else if time.Now().After(end) {
			t.Fatalf("hasil yang menyusul tidak dipakai: %q, %v", p, ok)
		}
	}
	// pernah diketahui, lalu jaringannya mati: yang terakhir tetap disebut
	hang := make(chan struct{})
	defer close(hang)
	if p, ok := l.Get(func() string { <-hang; return "" }, wait); p != `X:\unduhan` || ok {
		t.Fatalf("sesudah jaringannya mati: %q, %v", p, ok)
	}
}

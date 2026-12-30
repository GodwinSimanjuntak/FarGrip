package host

import (
	"strings"
	"sync"
	"testing"
	"time"

	"fargrip/internal/common"
	"fargrip/internal/power"
	"fargrip/internal/testkit"
)

// Mengakhiri sesi tidak menunggu disk: koneksinya ditutup dulu, lalu tombol yang ditahan dilepas dan sesinya keluar dari
// daftar. Hub yang macet hanya menahan akhir Close, bukan langkah-langkah itu.
func TestSessEndOrder(t *testing.T) {
	if byeFlush >= power.SuspendFlush { // PC keburu tidur sebelum koneksinya ditutup
		t.Errorf("koneksi ditutup setelah %v, padahal sebelum tidur hanya ditunggu %v", byeFlush, power.SuspendFlush)
	}
	for _, hub := range []bool{true, false} { // false = pengontrolnya sendiri yang pergi
		var mu sync.Mutex
		var order []string
		step := func(s string) func() { return func() { mu.Lock(); order = append(order, s); mu.Unlock() } }
		disk, net, dumped, rested := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
		e := sessEnd{hangUp: step("putus"), release: step("lepas tombol"), leave: step("keluar dari daftar"),
			discard: func() { <-disk; close(dumped) }, rest: func() { step("sisanya")(); close(rested) }}
		if hub {
			e.tellHub = func() { <-net }
		}
		done := testkit.Background(e.run)
		testkit.Soon(t, rested, "langkahnya tertahan disk atau hub")
		if hub {
			select {
			case <-done:
				t.Error("kabar lewat hub tidak ditunggu")
			case <-time.After(50 * time.Millisecond):
			}
			close(net)
		}
		testkit.Soon(t, done, "Close menunggu disk")
		if got := strings.Join(order, ", "); got != "putus, lepas tombol, keluar dari daftar, sisanya" {
			t.Errorf("urutannya: %s", got)
		}
		close(disk)
		testkit.Soon(t, dumped, "file yang belum selesai tidak dibuang sesudah disk-nya jalan lagi")
	}
}

// Beberapa sesi ditutup bersamaan: yang macet tidak menahan yang lain, dan pemanggilnya hanya menunggu sebentar.
func TestCloseAllTogether(t *testing.T) {
	stuck := make(chan struct{})
	bad := &testkit.FakeSleeper{OnDone: func(string, bool) { <-stuck }}
	list := []common.Closer{bad}
	var ok []*testkit.FakeSleeper
	for range 5 {
		s := &testkit.FakeSleeper{}
		ok, list = append(ok, s), append(list, s)
	}
	done := common.CloseAll(list, "uji")
	testkit.Soon(t, testkit.Background(func() { common.WaitClosed(done, 20*time.Millisecond) }), "pemanggilnya ditahan sesi yang macet")
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		n := 0
		for _, s := range ok {
			if s.Reasons() == "uji" {
				n++
			}
		}
		if n == len(ok) {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("hanya %d dari %d sesi lain yang ditutup", n, len(ok))
		}
	}
	close(stuck)
	common.WaitClosed(done, 10*time.Second)
	if bad.Reasons() != "uji" {
		t.Error("sesi yang macet tidak ditunggu sampai selesai")
	}
}

package host

import (
	"testing"
	"time"

	"fargrip/internal/testkit"
)

// Penerima pesan hub menunggu sesi yang ditutup, tetapi paling lama closeWait bila satu langkahnya macet.
func TestCloseSoon(t *testing.T) {
	quick := &testkit.FakeSleeper{}
	closeSoon(quick, "client keluar", false)
	if quick.Reasons() != "client keluar" {
		t.Error("penutupan yang biasa tidak ditunggu")
	}
	free := make(chan struct{})
	defer close(free)
	start := time.Now()
	testkit.Soon(t, testkit.Background(func() { closeSoon(&testkit.FakeSleeper{OnDone: func(string, bool) { <-free }}, "client keluar", false) }), "tertahan sesi yang macet")
	if d := time.Since(start); d < closeWait || d > closeWait+3*time.Second {
		t.Errorf("menunggu %v, harusnya %v", d, closeWait)
	}
}

// Sesi yang ditutup di titik mana pun selama satu tombol diproses tidak meninggalkan tombol yang tertekan.
func TestTakeInputReleasesLateKey(t *testing.T) {
	for _, when := range []string{"sebelumnya", "sebelum tombolnya ditekan", "sesudah tombolnya ditekan", "sesudahnya"} {
		gone, held := false, false
		release := func() { held = false }
		end := func(now string) {
			if now == when { // urutan Session.Close: tandanya dulu, lalu semua tombol dilepas
				gone = true
				release()
			}
		}
		end("sebelumnya")
		takeInput(func() bool { return gone }, func() {
			end("sebelum tombolnya ditekan")
			held = true
			end("sesudah tombolnya ditekan")
		}, release)
		if !gone && !held {
			t.Errorf("%s: tombol yang masih ditahan pengontrol ikut dilepas", when)
		}
		end("sesudahnya")
		if held {
			t.Errorf("sesi ditutup %s: tombolnya tetap tertekan", when)
		}
	}
}

// Sesi yang ditutup sebelum dihitung tidak dihitung lagi, dan yang ditutup sesudahnya dikurangi tepat sekali.
func TestViewerCountedOnce(t *testing.T) {
	users := 0
	add, remove := func() { users++ }, func() { users-- }
	var early, normal, term Viewer
	early.end(remove)
	if early.start(add) || users != 0 {
		t.Errorf("sesi yang sudah ditutup dihitung sebagai penonton: %d", users)
	}
	if !normal.start(add) || users != 1 {
		t.Errorf("penonton: %d, harusnya 1", users)
	}
	normal.end(remove)
	normal.end(remove)
	term.end(remove) // Terminal tidak pernah dihitung
	if users != 0 {
		t.Errorf("sesudah semuanya selesai: %d penonton", users)
	}
	// ditutup selagi perekamnya sedang dinyalakan: pengurangannya menyusul
	var race Viewer
	in, free := make(chan struct{}), make(chan struct{})
	started := testkit.Background(func() { race.start(func() { close(in); <-free; add() }) })
	<-in
	ended := testkit.Background(func() { race.end(remove) })
	close(free)
	testkit.Soon(t, started, "tidak dihitung")
	testkit.Soon(t, ended, "tidak dikurangi")
	if users != 0 {
		t.Errorf("ditutup selagi dihitung: %d penonton", users)
	}
}

// Pelepasan tombol yang macet tidak menunda kunci PC dan password baru (leave) sampai sesudah penerima pesan hub jalan lagi.
func TestSessEndStuckRelease(t *testing.T) {
	if releaseWait >= closeWait {
		t.Fatalf("pelepasan tombol ditunggu %v, penerima pesan hub hanya %v", releaseWait, closeWait)
	}
	free, released, left, nop := make(chan struct{}), make(chan struct{}), make(chan struct{}), func() {}
	e := sessEnd{hangUp: nop, rest: nop, release: func() { <-free; close(released) }, leave: func() { close(left) }}
	start := time.Now()
	done := testkit.Background(e.run)
	select {
	case <-left:
		if d := time.Since(start); d < releaseWait {
			t.Errorf("tombolnya hanya ditunggu %v", d)
		}
	case <-time.After(closeWait):
		t.Error("kunci PC dan password baru menunggu pelepasan tombol")
	}
	close(free)
	testkit.Soon(t, released, "pelepasannya tidak dilanjutkan")
	testkit.Soon(t, done, "tidak selesai")
}

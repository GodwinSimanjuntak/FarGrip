package host

import (
	"context"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"fargrip/internal/testkit"
)

// Selama ada sesi yang jalan, percobaan menyambung ke hub bertumpuk: yang macet tidak menahan yang berikutnya, yang pertama berhasil yang
// dipakai, dan yang menyusul ditutup.
func TestRace(t *testing.T) {
	type try struct {
		after time.Duration
		err   error
	}
	bad := errors.New("gagal")
	gaps := []time.Duration{0, 60 * time.Millisecond, 60 * time.Millisecond}
	for name, c := range map[string]struct {
		tries  []try
		win    int // -1 = semuanya gagal
		ran    int32
		within time.Duration
		drop   []int // berhasil juga, tetapi terlambat
	}{
		"langsung berhasil":            {[]try{{0, nil}}, 0, 1, 50 * time.Millisecond, nil},
		"yang pertama macet":           {[]try{{2 * time.Second, nil}, {20 * time.Millisecond, nil}}, 1, 2, 250 * time.Millisecond, []int{0}},
		"yang pertama gagal seketika":  {[]try{{0, bad}, {10 * time.Millisecond, nil}}, 1, 2, 250 * time.Millisecond, nil},
		"semuanya gagal":               {[]try{{0, bad}, {0, bad}, {0, bad}}, -1, 3, 400 * time.Millisecond, nil},
		"semuanya lambat, satu datang": {[]try{{300 * time.Millisecond, nil}, {2 * time.Second, bad}, {2 * time.Second, nil}}, 0, 3, 500 * time.Millisecond, []int{2}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var ran atomic.Int32
			var mu sync.Mutex
			var dropped []int
			start := time.Now()
			got, err := race(context.Background(), gaps, func(_ context.Context, n int) (int, error) { // tidak melihat ctx: dial yang macet bisa begitu
				ran.Add(1)
				time.Sleep(c.tries[n].after)
				return n, c.tries[n].err
			}, func(n int) { mu.Lock(); dropped = append(dropped, n); mu.Unlock() })
			if took := time.Since(start); took > c.within {
				t.Errorf("selesai sesudah %v, harusnya paling lama %v", took, c.within)
			}
			if c.win < 0 && !errors.Is(err, bad) || c.win >= 0 && (err != nil || got != c.win) {
				t.Errorf("hasilnya %d, %v; harusnya %d", got, err, c.win)
			}
			if ran.Load() != c.ran {
				t.Errorf("dicoba %d kali, harusnya %d", ran.Load(), c.ran)
			}
			if c.drop != nil {
				testkit.WaitFor(t, "yang menyusul ditutup", func() bool {
					mu.Lock()
					defer mu.Unlock()
					return len(dropped) == len(c.drop) && dropped[0] == c.drop[0]
				})
			}
		})
	}
	t.Run("dibatalkan", func(t *testing.T) {
		ctx, stop := context.WithCancel(context.Background())
		time.AfterFunc(50*time.Millisecond, stop)
		start := time.Now()
		_, err := race(ctx, gaps, func(ctx context.Context, _ int) (int, error) { <-ctx.Done(); return 0, ctx.Err() }, func(int) {})
		if !errors.Is(err, context.Canceled) || time.Since(start) > time.Second {
			t.Errorf("sesudah %v: %v", time.Since(start), err)
		}
	})
}

// Server DNS PC ini ikut berganti bersama VPN-nya, dan selama itu nama hub-nya tidak ditemukan: alamat yang terakhir berhasil dipakai lagi.
func TestAddrBook(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	at := ln.Addr().String()
	var b addrBook
	dial := func(addr string, known bool) error {
		ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		c, err := b.dial(ctx, "tcp", addr, known)
		if err == nil {
			c.Close()
		}
		return err
	}
	const gone = "hub.invalid:443" // .invalid tidak pernah ada (RFC 2606)
	if dial(gone, true) == nil {
		t.Fatal("alamat yang belum pernah berhasil")
	}
	if err := dial(at, true); err != nil || b.last[at] != at {
		t.Fatalf("yang berhasil tidak diingat: %v %v", b.last, err)
	}
	b.last[gone] = at
	if err := dial(gone, true); err != nil {
		t.Errorf("alamat yang diingat tidak dipakai: %v", err)
	}
	if dial(gone, false) == nil {
		t.Error("percobaan dengan namanya memakai alamat yang diingat") // server hub-nya bisa baru pindah alamat
	}
}

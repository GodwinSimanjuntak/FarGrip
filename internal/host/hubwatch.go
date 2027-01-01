package host

// PC ini tetap bisa disambung lewat hub walau jaringannya berganti. VPN yang dinyalakan, dimatikan, atau pindah lokasi mematikan koneksi ke
// hub tanpa kabar: kedua ujungnya baru tahu sesudah 75 detik (NewWS), dan selama itu hub meneruskan permintaan sambung ke koneksi yang sudah
// mati. Di sini koneksinya ditanya (ping) begitu jalannya ke hub berganti, atau jalur sebuah sesi terputus, dan selain itu tiap HubAsk.
// Yang tidak dijawab ditutup, dan PC ini langsung mendaftar lagi.
//
// Selama ada sesi yang jalan, gambarnya berhenti sampai PC ini terdaftar lagi: pengontrolnya menyambung lewat sana. Karena itu ia tidak
// menunggu apa pun di antara percobaannya, dan percobaan berikutnya dimulai sebelum yang macet menyerah (race).

import (
	"context"
	"net"
	"sync"
	"time"
)

// Variabel hanya untuk tes.

// anywhere = alamat contoh (RFC 5737) untuk menanyakan jalan ke internet.
const anywhere = "192.0.2.1:9"

// routeTo = alamat PC ini yang sekarang dipakai untuk menuju addr; "" = tidak ada jalan ke sana. Tidak ada yang dikirim.
func routeTo(addr string) string {
	c, err := net.Dial("udp", addr)
	if err != nil {
		return ""
	}
	defer c.Close()
	host, _, _ := net.SplitHostPort(c.LocalAddr().String())
	return host
}

const (
	hubLost  = 30 * time.Second       // selama ini sesudah koneksinya putus, PC dengan sesi yang jalan menyambung lagi secepatnya
	hubAgain = 100 * time.Millisecond // jeda sebelum mengulang yang gagal seketika, mis. kartunya belum punya alamat
)

// hubTries = jeda antarpercobaan selama itu. Paket pertama yang hilang selagi VPN-nya berganti baru dikirim Windows lagi 1 sampai 3 detik
// kemudian; percobaan baru sudah tersambung sebelum itu.
var hubTries = []time.Duration{0, 250 * time.Millisecond, 250 * time.Millisecond, 300 * time.Millisecond, 400 * time.Millisecond,
	600 * time.Millisecond, time.Second, 1500 * time.Millisecond, 2 * time.Second}

// race memulai dial sekali per jeda di gaps, tanpa menunggu yang sebelumnya, dan mengembalikan yang pertama berhasil. Yang menyusul diberikan ke
// drop. Semuanya gagal: galat yang terakhir.
func race[T any](ctx context.Context, gaps []time.Duration, dial func(ctx context.Context, n int) (T, error), drop func(T)) (T, error) {
	type result struct {
		v   T
		err error
	}
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan result)
	next := time.NewTimer(0)
	defer next.Stop()
	started, ended := 0, 0
	var last error
	// yang masih berjalan saat race kembali dibuang begitu selesai
	defer func() {
		if left := started - ended; left > 0 {
			go func() {
				for range left {
					if r := <-done; r.err == nil {
						drop(r.v)
					}
				}
			}()
		}
	}()
	for started < len(gaps) || ended < started {
		select {
		case <-next.C:
			n := started
			go func() {
				v, err := dial(ctx, n)
				done <- result{v, err}
			}()
			if started++; started < len(gaps) {
				next.Reset(gaps[started])
			}
		case r := <-done:
			if ended++; r.err == nil {
				return r.v, nil
			}
			last = r.err
		case <-ctx.Done():
			var zero T
			return zero, ctx.Err()
		}
	}
	var zero T
	return zero, last
}

// addrBook mengingat alamat IP yang terakhir berhasil untuk tiap "nama:port". VPN yang berganti juga mengganti server DNS PC ini, dan selama itu
// namanya sering tidak ditemukan.
type addrBook struct {
	mu   sync.Mutex
	last map[string]string
}

// dial membuka TCP ke addr. known = pakai alamat yang diingat, bila ada.
func (b *addrBook) dial(ctx context.Context, network, addr string, known bool) (net.Conn, error) {
	to := addr
	if known {
		b.mu.Lock()
		if ip := b.last[addr]; ip != "" {
			to = ip
		}
		b.mu.Unlock()
	}
	c, err := (&net.Dialer{}).DialContext(ctx, network, to)
	if err == nil {
		b.mu.Lock()
		if b.last == nil {
			b.last = map[string]string{}
		}
		b.last[addr] = c.RemoteAddr().String()
		b.mu.Unlock()
	}
	return c, err
}

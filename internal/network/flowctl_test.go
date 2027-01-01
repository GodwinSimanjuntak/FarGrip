package network

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
	"math/rand"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/transport/v5/packetio"
)

const simMs = time.Millisecond

func ramai(on, period, kbps, quiet float64) func(float64) float64 {
	return func(s float64) float64 {
		if s-float64(int(s/period))*period < on {
			return kbps
		}
		return quiet
	}
}

var video = constant(1e6) // sebanyak yang diizinkan batasnya

// torn = detik yang gambarnya tidak utuh walau sudah dikirim ulang; lagged = detik dengan antrean lebih dari 200 ms.
func (r *flowRes) torn(from int) (n int) {
	for s := from; s < len(r.limits); s++ {
		if r.sent[s] > 3000 && r.got[s]*100 < r.sent[s]*95 {
			n++
		}
	}
	return
}

func (r *flowRes) lagged(from int) (n int) {
	for s := from; s < len(r.limits); s++ {
		if r.lag[s] > 200 {
			n++
		}
	}
	return
}

// since = detik pertama sesudah from yang batasnya sudah k atau lebih, dan tetap begitu sampai akhir; -1 = tidak pernah.
func (r *flowRes) since(from, k int) int {
	at := -1
	for s := from; s < len(r.limits); s++ {
		if r.limits[s] < k {
			at = -1
		} else if at < 0 {
			at = s
		}
	}
	return at
}

func TestFlowLevels(t *testing.T) {
	hd := PictureKbps(1920, 1080, 0, 60)
	for _, x := range []struct {
		chosen, top int
		relay       bool
		start, ceil int
	}{{0, hd, false, 4000, hd}, {0, 0, false, 4000, 4000}, {0, hd, true, 2000, 4000}, {20000, hd, false, 4000, 20000}, {1000, hd, false, 1000, 1000}, {2000, hd, true, 2000, 2000}} {
		if s, c := FlowLevels(x.chosen, x.top, x.relay); s != x.start || c != x.ceil {
			t.Errorf("%+v: %d sampai %d", x, s, c)
		}
	}
	if !FlowFor(ModeAuto, false, true) || FlowFor(ModeAuto, true, true) || FlowFor(ModeAuto, false, false) || FlowFor(ModeSharp, false, true) || FlowFor(ModeSmooth, false, true) {
		t.Error("flowCtl dipakai di luar mode Otomatis lewat internet, atau tidak dipakai di sana")
	}
	// batas atasnya menurut gambar yang benar-benar dikirim, dan encoder CPU tidak dibebani sebanyak encoder kartu grafis
	set := VideoSettings{FPS: 60}
	for _, x := range []struct {
		name string
		p    SessPath
		s    VideoSettings
		want int
	}{
		{"1080p60", SessPath{W: 1920, H: 1080}, set, NetTopKbps},
		{"1080p30", SessPath{W: 1920, H: 1080}, VideoSettings{FPS: 30}, 27993},
		{"4K60", SessPath{W: 3840, H: 2160}, set, NetTopKbps},
		{"8K120", SessPath{W: 7680, H: 4320}, VideoSettings{FPS: 120}, NetTopKbps},
		{"4K60 diperkecil ke 1280", SessPath{W: 3840, H: 2160}, VideoSettings{FPS: 60, MaxWidth: 1280}, 24883},
		{"1080p60, libx264", SessPath{W: 1920, H: 1080, Cpu: true}, set, 13996},
		{"1440p60, libx264: seperempat dari yang berguna untuk gambarnya, bukan dari batas internet", SessPath{W: 2560, H: 1440, Cpu: true}, set, 24883},
		{"1080p60, PC-nya tidak sanggup", SessPath{W: 1920, H: 1080, Cpu: true, Heavy: true}, set, 0},
		{"ukurannya tidak diketahui", SessPath{}, set, 0},
		{"1080p60 ke HP", SessPath{W: 1920, H: 1080, Phone: true}, set, PhoneKbps},
		{"720p30 ke HP, libx264", SessPath{W: 1280, H: 720, Phone: true, Cpu: true}, VideoSettings{FPS: 30}, 3110},
		{"LAN, 4K60", SessPath{Near: true, Able: true, W: 3840, H: 2160}, set, 223948},
		{"LAN, 720p30", SessPath{Near: true, Able: true, W: 1280, H: 720}, VideoSettings{FPS: 30}, AutoLANKbps},
		{"LAN, 4K60, libx264", SessPath{Near: true, Able: true, W: 3840, H: 2160, Cpu: true}, set, AutoLANKbps},
		{"host SYSTEM lewat internet", SessPath{W: 1920, H: 1080, Cpu: true, Agent: true}, set, 0},
		{"host SYSTEM lewat LAN", SessPath{Near: true, Able: true, W: 1920, H: 1080, Cpu: true, Agent: true}, set, AutoLANKbps},
		{"LAN, 4K60 ke HP", SessPath{Near: true, Able: true, W: 3840, H: 2160, Phone: true}, set, AutoLANKbps},
		{"dekat, tetapi bukan jaringan yang sama", SessPath{Near: true, Apart: true, Able: true, W: 1920, H: 1080, Cpu: true}, set, 13996},
		{"... mode Tajam", SessPath{Near: true, Apart: true, Able: true, W: 1920, H: 1080}, VideoSettings{FPS: 60, Mode: ModeSharp}, 55987},
	} {
		if got := x.p.Top(x.s); got != x.want {
			t.Errorf("%s: %d kbps, harusnya %d", x.name, got, x.want)
		}
	}
}

// Jalur yang tetap, 2 menit: yang lega mencapai 12 Mbps dalam ±15 detik dan batas atas gambarnya dalam sedikit pergantian, yang
// sempit tenang tepat di bawah lebarnya.
func TestFlowSteady(t *testing.T) {
	office := ramai(2, 5, 1e6, 0)
	for _, x := range []struct {
		kbps      float64
		want      func(float64) float64
		relay     bool
		by        int // detik
		at        int // batasnya paling sedikit segini mulai detik itu
		low, high int // batas di akhir
		restarts  int
		frozen    float64
		lag, fps  int // detik dengan antrean 0,2 detik lebih sesudah detik ke-20; 0 = 60 fps
	}{
		{100000, video, false, 20, 12000, NetTopKbps, NetTopKbps, 2, 0.5, 0, 0},
		{100000, office, false, 20, 12000, NetTopKbps, NetTopKbps, 2, 0.5, 0, 0},
		{50000, video, false, 20, 12000, NetTopKbps, NetTopKbps, 2, 1, 0, 0},
		{20000, video, false, 20, 12000, 15000, 18800, 3, 1, 0, 0},
		{20000, office, false, 20, 12000, 15000, 18800, 3, 1, 0, 0},
		{10000, video, false, 20, 7500, 7500, 9400, 2, 1, 0, 0},
		{5500, video, false, 1, 4000, 4000, 5170, 2, 1, 0, 0},
		{30000, video, true, 20, 4000, 4000, 4000, 1, 0.5, 0, 0},
		{3000, video, false, 25, 2300, 2300, 2820, 3, 2.5, 0, 0},
		{1000, video, false, 5, 600, 600, 950, 3, 4, 0, 0},
		{50000, video, false, 20, 12000, NetTopKbps, NetTopKbps, 2, 1, 0, 120},
		{4000, video, false, 25, 3000, 3000, 3760, 3, 2.5, 0, 120},
		{2000, video, false, 25, 1400, 1400, 1880, 3, 3, 0, 0},
	} {
		for _, queue := range []time.Duration{60 * simMs, 1000 * simMs} {
			t.Run(fmt.Sprintf("%.0f kbps %v relay %v ramai %v, %d fps", x.kbps, queue, x.relay, x.want(3) > 0, x.fps), func(t *testing.T) {
				t.Parallel()
				r := flowNet{secs: 180, kbps: constant(x.kbps), queue: queue, want: x.want, relay: x.relay, fps: x.fps}.run()
				frozen, _ := r.view.frozen()
				if at := r.since(0, x.at); at < 0 || at > x.by || r.last < x.low || r.last > x.high || r.restarts > x.restarts || frozen > x.frozen || r.lagged(20) > x.lag {
					t.Errorf("%d kbps sejak detik %d (paling lambat %d), akhirnya %d (harusnya %d sampai %d), restart %d, turun %v, naik %v, beku %.1f detik, antrean panjang %d detik",
						x.at, at, x.by, r.last, x.low, x.high, r.restarts, r.cuts, r.raises, frozen, r.lagged(20))
				}
			})
		}
	}
}

// Yang menahan Otomatis di 30 Mbps lewat internet hanya NetTopKbps: tanpa itu jalur yang lega terbukti memuat seluruh yang berguna untuk
// 1080p60.
func TestFlowNetTop(t *testing.T) {
	hd := PictureKbps(1920, 1080, 0, 60)
	if r := (flowNet{secs: 120, kbps: constant(100000), queue: 60 * simMs, want: video, top: hd}).run(); r.last != hd || r.restarts > 3 || len(r.cuts) > 0 {
		t.Errorf("akhirnya %d (harusnya %d), restart %d, turun %v", r.last, hd, r.restarts, r.cuts)
	}
}

// Pembatas penyedia yang meloloskan semburan: jatahnya terisi lagi di sela-sela kerja kantor, jadi yang lolos selagi menggulir
// belum tentu muat. Gambarnya tidak membeku karenanya, dan batasnya dekat dengan lebar jalurnya. 10 atau 20 menit.
func TestFlowBursts(t *testing.T) {
	office := func(seed int64) func(float64) float64 { // menggulir 0,3 sampai 4 detik, jeda sampai 6 detik
		rng, v := rand.New(rand.NewSource(seed)), make([]bool, 12100)
		for i := 0; i < len(v); {
			on, off := 3+rng.Intn(38), 3+rng.Intn(58)
			for k := i; k < min(len(v), i+on); k++ {
				v[k] = true
			}
			i += on + off
		}
		return func(s float64) float64 {
			if v[min(len(v)-1, int(s*10))] {
				return 1e6
			}
			return 0
		}
	}
	for _, x := range []struct {
		kbps, secs float64
		frozen     float64
		low        int
	}{{3000, 1.5, 4.5, 2300}, {5000, 0.5, 2, 3850}, {5000, 1.5, 2, 3850}, {5000, 3, 2, 3850}, {8000, 1.5, 2, 5500}, {20000, 1, 2, 13000}, {20000, 3, 2, 13000}} {
		for i, want := range []func(float64) float64{video, office(7)} {
			t.Run(fmt.Sprintf("%.0f kbps, jatah %.1f detik, %s", x.kbps, x.secs, []string{"video", "kantor"}[i]), func(t *testing.T) {
				t.Parallel()
				secs := 1200
				if x.kbps > 8000 {
					secs = 600
				}
				r := flowNet{secs: secs, kbps: constant(x.kbps), burst: x.kbps * 1000 * x.secs, queue: 50 * simMs, want: want, seed: 3}.run()
				sum := 0
				for _, k := range r.limits {
					sum += k
				}
				if frozen, long := r.view.frozen(); frozen > x.frozen || sum/len(r.limits) < x.low || r.restarts > 5 {
					t.Errorf("beku %.1f detik (paling lama %.1f; paling banyak %.1f), rata-rata %d kbps (paling sedikit %d), restart %d, turun %v, naik %v",
						frozen, long, x.frozen, sum/len(r.limits), x.low, r.restarts, r.cuts, r.raises)
				}
			})
		}
	}
}

// Jalur yang pernah mengalahkan rancangan sebelumnya. back = batasnya kembali ke low paling lambat sekian detik sesudah
// gangguannya selesai (detik after).
func TestFlowTraces(t *testing.T) {
	between := func(a, b, in, out float64) func(float64) float64 {
		return func(s float64) float64 {
			if s >= a && s < b {
				return in
			}
			return out
		}
	}
	saw := func(s, period, top float64) float64 { // unduhan yang mengisi antrean, mundur, dan mengisi lagi
		return min(s/2, 0.6+0.4*(s/period-float64(int(s/period)))) * top
	}
	delay := func(f func(float64) float64) func(float64) time.Duration {
		return func(s float64) time.Duration { return time.Duration((15 + f(s)) * float64(simMs)) }
	}
	for _, x := range []struct {
		name        string
		n           flowNet
		after       int
		low, back   int
		cuts, start int // paling banyak batasnya turun, dan encoder direstart
		torn        int
		frozen      float64 // detik
	}{
		{"gulir setengah detik sesudah jalurnya sempat 1,5 Mbps", flowNet{secs: 300, kbps: between(60, 75, 1500, 50000), queue: 300 * simMs, want: ramai(0.5, 1.5, 1e6, 0)}, 75, 8000, 100, 1, 7, 8, 3},
		{"pembaca sesudah jalurnya sempat 2 Mbps", flowNet{secs: 300, kbps: between(10, 20, 2000, 50000), queue: 300 * simMs, want: func(s float64) float64 {
			if s < 25 {
				return 1e6
			}
			return ramai(0.25, 30, 6400, 0)(s)
		}}, 20, 4000, 85, 1, 5, 5, 3},
		{"layar diam selagi jalurnya menyempit 50 ke 2 Mbps", flowNet{secs: 200, kbps: between(60, 1e9, 2000, 50000), queue: 300 * simMs, want: between(50, 80, 0, 1e6)}, 90, 1200, 10, 2, 6, 9, 4},
		{"gulir pendek di jalur yang menyempit 20 ke 3 Mbps", flowNet{secs: 300, kbps: between(60, 1e9, 3000, 20000), queue: 300 * simMs, want: ramai(1.2, 4, 1e6, 0)}, 90, 1800, 10, 2, 6, 5, 4},
		{"tersedak sekejap tiap menit", flowNet{secs: 600, kbps: constant(30000), queue: 300 * simMs, want: video, loss: func(s float64) float64 {
			return between(30, 30.5, 1, 0)(s - float64(int(s/60))*60)
		}}, 15, 8000, 0, 1, 6, 3, 8.5},
		{"animasi kecil, hilang 1,5%", flowNet{secs: 600, kbps: constant(30000), queue: 300 * simMs, want: constant(400), loss: constant(0.015)}, 0, 4000, 0, 0, 0, 0, 0.5},
		{"perangkat lain menyinkronkan 30 detik tiap menit, video", flowNet{secs: 600, kbps: constant(30000), queue: 300 * simMs, want: video, other: func(s float64) float64 {
			if s -= float64(int(s/60)) * 60; s < 30 {
				return saw(s, 6, 1)
			}
			return 0
		}}, 0, 4000, 0, 5, 14, 2, 80}, // yang memberi tempat pada cadangan (FecCtl) tanpa jeda
		{"... mengetik lalu menggulir", flowNet{secs: 600, kbps: constant(30000), queue: 300 * simMs, want: ramai(5, 25, 1e6, 400), other: func(s float64) float64 {
			if s -= float64(int(s/60)) * 60; s < 30 {
				return saw(s, 6, 1)
			}
			return 0
		}}, 0, 4000, 0, 3, 9, 2, 70},
		{"unduhan 10 menit di 20 Mbps, antrean setengah detik", flowNet{secs: 1000, kbps: constant(20000), queue: 500 * simMs, want: video, other: func(s float64) float64 {
			if s -= 60; s > 0 && s < 600 {
				return saw(s, 10, 1)
			}
			return 0
		}}, 660, 8000, 125, 5, 26, 2, 420},
		{"jalurnya berpindah-pindah, +100 ms tiap setengah menit", flowNet{secs: 300, kbps: constant(50000), queue: 300 * simMs, want: video, delay: delay(ramai(30, 60, 100, 0))}, 100, 8000, 0, 1, 5, 2, 1},
		{"RTT naik 90 ms selamanya, isi layar 1,5 Mbps", flowNet{secs: 300, kbps: constant(50000), queue: 300 * simMs, want: constant(1500), delay: delay(between(60, 1e9, 90, 0))}, 0, 4000, 0, 0, 0, 2, 0.5},
		{"hilang acak 12%", flowNet{secs: 500, kbps: constant(30000), queue: 300 * simMs, want: video, loss: between(60, 240, 0.12, 0)}, 240, 8000, 5, 3, 8, 2, 4},
		{"hilang acak 16%", flowNet{secs: 500, kbps: constant(30000), queue: 300 * simMs, want: video, loss: between(60, 240, 0.16, 0)}, 240, 8000, 10, 4, 12, 3, 11}, // satu di antaranya memberi tempat pada cadangan (FecCtl), tanpa jeda
		{"hilang acak 25%", flowNet{secs: 800, kbps: constant(30000), queue: 300 * simMs, want: video, loss: between(60, 240, 0.25, 0)}, 240, 8000, 25, 6, 14, 5, 26},
		{"goyang 8 ms", flowNet{secs: 200, kbps: constant(50000), queue: 300 * simMs, want: video, jitter: 8 * simMs}, 0, 8000, 40, 0, 2, 2, 0.5},
		{"goyang 18 ms", flowNet{secs: 200, kbps: constant(50000), queue: 300 * simMs, want: video, jitter: 18 * simMs}, 0, 4000, 0, 0, 3, 2, 0.5},
		{"separuh laporannya hilang", flowNet{secs: 200, kbps: constant(30000), queue: 300 * simMs, want: video, noRep: 0.5}, 0, 8000, 40, 0, 2, 0, 1},
		{"jalur 1,5 Mbps, 16 potongan per frame", flowNet{secs: 300, kbps: constant(1500), queue: 300 * simMs, want: video, parts: 16}, 90, 600, 0, 2, 5, 12, 4},
		// antreannya terlalu pendek untuk kelihatan: hanya kehilangan selama ujian yang membuktikan bahwa naiknya tidak muat
		{"5,5 Mbps, antrean hanya 15 ms", flowNet{secs: 300, kbps: constant(5500), queue: 15 * simMs, want: video}, 0, 4000, 0, 0, 1, 0, 1.5},
		{"7,5 Mbps, antrean hanya 18 ms", flowNet{secs: 300, kbps: constant(7500), queue: 18 * simMs, want: video}, 0, 4000, 5, 1, 3, 1, 1.5},
		{"jatah sembur 16 Mbit lalu 5 Mbps", flowNet{secs: 600, kbps: constant(5000), burst: 16e6, queue: 300 * simMs, want: video}, 0, 4000, 0, 1, 3, 3, 5},
		// jam kedua PC bergeser 90 ms selama layarnya diam: itu bukan antrean
		{"layar diam 15 menit, lalu video", flowNet{secs: 1100, kbps: constant(30000), queue: 300 * simMs, want: between(60, 960, 0, 1e6), delay: delay(func(s float64) float64 { return s / 10 })}, 15, 8000, 0, 0, 2, 1, 1},
		// pembatas dengan jatah sembur 1,5 detik: yang lolos dalam ujian pendek belum tentu muat, dan gambarnya tidak boleh ikut hilang
		{"jatah sembur 1,5 detik di 4 Mbps", flowNet{secs: 1200, kbps: constant(4000), burst: 6e6, queue: 50 * simMs, want: video, seed: 11}, 90, 2700, 60, 2, 4, 6, 1.5},
		{"jatah sembur 1,5 detik di 6 Mbps", flowNet{secs: 1200, kbps: constant(6000), burst: 9e6, queue: 50 * simMs, want: video}, 0, 4000, 0, 1, 3, 1, 1.5},
		{"2 Mbps, menggulir 4 detik tiap 3 menit", flowNet{secs: 1800, kbps: constant(2000), queue: 300 * simMs, want: ramai(4, 180, 1e6, 0)}, 0, 600, 0, 6, 15, 14, 3.5},
	} {
		t.Run(x.name, func(t *testing.T) {
			t.Parallel()
			r := x.n.run()
			at := r.since(x.after, x.low)
			frozen, long := r.view.frozen()
			if at < 0 || at > x.after+x.back || len(r.cuts) > x.cuts || r.restarts > x.start || r.torn(0) > x.torn || frozen > x.frozen || long > 3 {
				t.Errorf("sejak detik %d di %d kbps atau lebih (harusnya paling lambat %d), turun %v, naik %v, restart %d (paling banyak %d), tidak utuh %d detik (paling banyak %d), beku %.1f detik (paling banyak %.1f), terlama %.1f",
					at, x.low, x.after+x.back, r.cuts, r.raises, r.restarts, x.start, r.torn(0), x.torn, frozen, x.frozen, long)
			}
		})
	}
}

// Lebar jalur yang berkali-kali terukur sama diingat: dalam 20 menit hanya diuji beberapa kali, juga di bawah 4 Mbps (BUG-79). Kalau
// jalurnya berganti, langsung diuji lagi.
func TestFlowRemembersLine(t *testing.T) {
	for _, kbps := range []float64{2500, 5000} {
		var from []float64
		n := flowNet{secs: 1200, kbps: constant(kbps), burst: kbps * 1500, queue: 50 * simMs, want: ramai(2, 5, 1e6, 0)}
		r := n.run()
		was := 0
		for s, b := range r.fills {
			if b > 20000 && was <= 20000 {
				from = append(from, float64(s))
			}
			was = b
		}
		if len(from) < 2 || len(from) > 5 {
			t.Errorf("%.0f kbps: diuji di detik %v, harusnya 2 sampai 5 kali", kbps, from)
		}
	}
	x := newWireTest()
	c := NewFlowCtl(x.w, 0, 56000, false, 0)
	for _, rate := range []float64{5000, 4900, 5000} {
		c.learn(quizDone{leak: true, rate: rate, pkts: 200})
	}
	if c.learn(quizDone{leak: true, rate: 5100, pkts: 200}); c.Width != 5100 || c.AskAt-x.now < 9*time.Minute {
		t.Errorf("terukur sama empat kali: lebar %.0f, diuji lagi sesudah %v", c.Width, c.AskAt-x.now)
	}
	if c.Forget(); c.Width != 0 || c.AskAt > x.now {
		t.Errorf("jalurnya berganti: lebar %.0f masih diingat, diuji lagi sesudah %v", c.Width, c.AskAt-x.now)
	}
}

// Jalurnya menyempit tepat sesudah bitrate naik: kenaikannya ditarik begitu dua laporan buruk datang, bukan sesudah bukti sebanyak
// penurunan biasa. Sepuluh saat yang berbeda; tanpa itu gambarnya tidak utuh dua kali selama ini.
func TestFlowTrial(t *testing.T) {
	first := flowNet{secs: 40, queue: 50 * simMs, want: video, kbps: constant(30000)}.run()
	if len(first.raises) == 0 {
		t.Fatalf("di jalur yang lega naik di detik %v", first.raises)
	}
	up, torn := float64(first.raises[0])+1.5, 0
	for d := 0; d < 10; d++ {
		at := up + float64(d)*0.2
		r := flowNet{secs: 40, queue: 50 * simMs, want: video, seed: int64(d), kbps: func(s float64) float64 {
			if s < at {
				return 30000
			}
			return 5000
		}}.run()
		if len(r.raises) == 0 || len(r.cuts) == 0 {
			t.Fatalf("menyempit di detik %.1f: naik %v, turun %v", at, r.raises, r.cuts)
		}
		torn += r.torn(0)
	}
	if torn < 1 || torn > 20 {
		t.Errorf("tidak utuh %d detik dalam sepuluh kali, paling banyak 20", torn)
	}
}

// Pengontrol yang berbohong tidak melewati batas atas, tidak memaksa encoder direstart terus, dan tidak merusak apa pun.
func TestFlowLiars(t *testing.T) {
	rng := rand.New(rand.NewSource(5))
	for _, x := range []struct {
		name     string
		lie      func(float64, uint16) uint16
		restarts int // dalam 5 menit mana pun
	}{
		{"semuanya hilang", func(float64, uint16) uint16 { return rtcp.TypeTCCPacketNotReceived }, 2},
		{"semuanya sampai", func(_ float64, st uint16) uint16 {
			if st == rtcp.TypeTCCPacketNotReceived {
				return rtcp.TypeTCCPacketReceivedSmallDelta
			}
			return st
		}, 6},
		{"acak", func(float64, uint16) uint16 { return uint16(rng.Intn(4)) }, 12},
		{"hilang sebentar tiap menit", func(s float64, st uint16) uint16 {
			if s > 12 && int(s)%60 < 8 {
				return rtcp.TypeTCCPacketNotReceived
			}
			return st
		}, 15},
	} {
		r := flowNet{secs: 600, kbps: constant(30000), queue: 300 * simMs, want: video, lie: x.lie}.run()
		all, worst := append(slices.Clone(r.cuts), r.raises...), 0
		slices.Sort(all)
		for i := range all {
			n := 0
			for _, s := range all[i:] {
				if s < all[i]+300 {
					n++
				}
			}
			worst = max(worst, n)
		}
		if slices.Max(r.limits) > r.ctl.Ceil || slices.Min(r.limits) < flowFloor || worst > x.restarts {
			t.Errorf("%s: batas %d sampai %d, %d kali berganti dalam 5 menit (turun %v naik %v)", x.name, slices.Min(r.limits), slices.Max(r.limits), worst, r.cuts, r.raises)
		}
	}
}

// Dua ratus jalur buatan: gangguan apa pun di menit pertama, sesudah itu jalurnya tetap. Batasnya kembali dalam ±2 menit, juga
// bila layarnya jarang bergerak, dan kiriman di kawat tetap di dalam jatahnya. Dua boleh terlambat: dari 900 benih 2 sampai 2,5% terlambat
// dengan cara mengirim mana pun, dan yang mana berganti tiap kali cara mengirimnya berubah sedikit.
func TestFlowGenerated(t *testing.T) {
	var mu sync.Mutex
	var late []string
	t.Run("jalur", func(t *testing.T) {
		flowGenerated(t, func(s string) { mu.Lock(); defer mu.Unlock(); late = append(late, s) })
	})
	if len(late) > 2 {
		t.Errorf("%d dari 200 terlambat pulih:\n%s", len(late), strings.Join(late, "\n"))
	}
}

func flowGenerated(t *testing.T, late func(string)) {
	const calm = 60
	for shard := 0; shard < 8; shard++ {
		t.Run(fmt.Sprint(shard), func(t *testing.T) {
			t.Parallel()
			for seed := int64(shard + 1); seed <= 200; seed += 8 {
				n, link, name := flowRandom(seed)
				if seed%4 != 1 { // seperempatnya sampai batas atas 1080p60
					n.top = 14000
				}
				r := n.run()
				share := 0.55
				if link < FlowStart { // di jalur sempit dengan antrean pendek, awal tiap guliran saja sudah meluap
					share = 0.45
				}
				need := int(share * min(link, float64(r.ctl.Ceil), 12000))
				if n.rare { // sekali-sekali satu halaman: cukup kembali ke awalnya
					need = min(need, FlowStart)
				}
				at := r.since(calm, need)
				if at < 0 || at > calm+140 {
					late(fmt.Sprintf("benih %d (%s): batasnya baru kembali ke %d kbps di detik %d; turun %v naik %v", seed, name, need, at, r.cuts, r.raises))
				}
				if slices.Max(r.limits) > r.ctl.Ceil || slices.Min(r.limits) < flowFloor || r.restarts > 25 {
					t.Errorf("benih %d (%s): batas %d sampai %d, restart %d", seed, name, slices.Min(r.limits), slices.Max(r.limits), r.restarts)
				}
				for s := 1; s < n.secs; s++ {
					lim, spare := max(r.limits[s], r.limits[s-1]), r.spare[s]*8/1000
					if (r.wire[s]-r.fills[s])*8/1000-spare > lim*3+600 || spare > lim*5/2 { // cadangannya: tempat dua kali batasnya, dan simpanan setengah detik
						t.Errorf("benih %d (%s): detik %d %d kbps di kawat, %d di antaranya cadangan, dengan batas %d", seed, name, s, r.wire[s]*8/1000, spare, lim)
					}
				}
			}
		})
	}
}

func flowRandom(seed int64) (n flowNet, link float64, desc string) {
	rng := rand.New(rand.NewSource(seed))
	pick := func(v ...float64) float64 { return v[rng.Intn(len(v))] }
	link = pick(1300, 2000, 3000, 4500, 6000, 9000, 15000, 30000, 50000)
	rtt := time.Duration(pick(5, 15, 30, 75)) * simMs
	n = flowNet{secs: 200, queue: time.Duration(pick(50, 100, 300, 1000)) * simMs, jitter: time.Duration(pick(0, 0, 3, 8)) * simMs,
		seed: seed, fps: int(pick(60, 60, 120)), noRep: pick(0, 0, 0.25)}
	switch rng.Intn(4) {
	case 0:
		n.want, desc = video, "video"
	case 1:
		n.want, desc = ramai(0.4+rng.Float64(), 1.5+rng.Float64()*2, 1e6, 0), "gulir"
	case 2: // kerja kantor
		v := make([]float64, 200)
		for i := 0; i < len(v); {
			k := pick(0, 0, 300, 800, 1e6, 1e6)
			for m := 1 + rng.Intn(5); m > 0 && i < len(v); m-- {
				v[i] = k
				i++
			}
		}
		n.want, desc = func(s float64) float64 { return v[min(len(v)-1, int(s))] }, "kantor"
	default:
		n.want, n.rare, desc = ramai(0.25, 12+rng.Float64()*15, 6400, 0), true, "halaman"
	}
	desc += fmt.Sprintf(" %.0f kbps, antrean %v", link, n.queue)
	type span struct{ from, to, x float64 }
	at := func(v []span, s float64) (x float64) {
		for _, e := range v {
			if s >= e.from && s < e.to {
				x = max(x, e.x)
			}
		}
		return
	}
	var dip, loss, far, other []span
	for k := 1 + rng.Intn(4); k > 0; k-- {
		a := rng.Float64() * 45
		e := span{a, min(60, a+pick(0.3, 1, 5, 15)), 0}
		switch rng.Intn(5) {
		case 0:
			e.x = pick(0.02, 0.1, 0.3)
			dip = append(dip, e)
			desc += fmt.Sprintf(", x%.2f di %.0f-%.0f", e.x, e.from, e.to)
		case 1:
			e.x = pick(0.05, 0.2, 0.4, 1)
			loss = append(loss, e)
			desc += fmt.Sprintf(", hilang %.0f%% di %.0f-%.0f", e.x*100, e.from, e.to)
		case 2:
			e.x, e.to = pick(40, 120), 1e9
			far = append(far, e)
			desc += fmt.Sprintf(", +%.0f ms sejak %.0f", e.x, e.from)
		default:
			e.x = pick(0.5, 0.9)
			other = append(other, e)
			desc += fmt.Sprintf(", unduhan di %.0f-%.0f", e.from, e.to)
		}
	}
	n.kbps = func(s float64) float64 {
		if x := at(dip, s); x > 0 {
			return max(100, link*x)
		}
		return link
	}
	n.loss = func(s float64) float64 { return at(loss, s) }
	n.delay = func(s float64) time.Duration { return rtt + time.Duration(at(far, s))*simMs }
	n.other = func(s float64) float64 { return at(other, s) }
	return
}

// Mode Otomatis lewat internet tidak lagi dipotong 4 Mbps. Mode Mulus tetap.
func TestSharedSettingsFlow(t *testing.T) {
	type m = map[string]bool
	for _, x := range []struct {
		mode string
		want int
	}{{ModeAuto, 7100}, {ModeSmooth, SmoothKbps}, {ModeSharp, 7100}} {
		e := SharedSettings(VideoSettings{FPS: 60, Mode: x.mode}, m{"a": false}, map[string]int{"a": 7100}, 0)
		if e.BitrateKbps != x.want || e.LongTail != (x.mode == ModeAuto) {
			t.Errorf("%q: %+v, harusnya %d kbps", x.mode, e, x.want)
		}
	}
	// Encodernya ikut naik di atas angka tetap lama (10 Mbps lewat internet, 30 lewat LAN), dan penonton yang paling sempit menentukan
	for _, x := range []struct {
		name string
		mode string
		lan  m
		caps map[string]int
		want int
	}{
		{"internet, sudah naik", ModeAuto, m{"a": false}, map[string]int{"a": 50000}, 50000},
		{"LAN, sudah naik", ModeAuto, m{"a": true}, map[string]int{"a": 195000}, 195000},
		{"LAN yang sudah naik dan internet", ModeAuto, m{"a": true, "b": false}, map[string]int{"a": 195000, "b": 50000}, 50000},
		{"... penonton internetnya baru datang", ModeAuto, m{"a": true, "b": false}, map[string]int{"a": 195000, "b": 4000}, 4000},
		{"Tajam, LAN yang sudah naik", ModeSharp, m{"a": true}, map[string]int{"a": 195000}, 195000},
		{"Tajam, internet", ModeSharp, m{"a": false}, map[string]int{"a": 50000}, AutoNetKbps},
	} {
		if e := SharedSettings(VideoSettings{FPS: 60, Mode: x.mode}, x.lan, x.caps, 0); e.BitrateKbps != x.want {
			t.Errorf("%s: encodernya %d kbps, harusnya %d", x.name, e.BitrateKbps, x.want)
		}
	}
	for _, x := range []struct{ kbps, fps, tail int }{{4000, 60, 60}, {8000, 60, 30}, {1000, 60, 240}, {600, 120, 480}, {10000, 120, 48}} {
		if got := TailFrames(VideoSettings{BitrateKbps: x.kbps, FPS: x.fps, LongTail: true}); got != x.tail {
			t.Errorf("ekor penajam %d kbps %d fps: %d frame, harusnya %d", x.kbps, x.fps, got, x.tail)
		}
	}
}

// Pengontrol tanpa aliran kiriman ulang tidak bisa diuji: batasnya tetap di awalnya, dan sesudah turun kembali ke sana.
func TestFlowNoPadding(t *testing.T) {
	r := flowNet{secs: 200, queue: 300 * simMs, want: video, noRTX: true, kbps: func(s float64) float64 {
		if s < 30 {
			return 2000
		}
		return 50000
	}}.run()
	if at := r.since(30, FlowStart); slices.Max(r.limits) != FlowStart || slices.Min(r.limits) >= 2000 || at < 0 || at > 130 {
		t.Errorf("batas %d sampai %d, kembali di detik %d", slices.Min(r.limits), slices.Max(r.limits), at)
	}
	// awalnya hanya sebentar dicurigai: sendatan sekejap yang datang belakangan tidak menurunkannya, walau belum pernah diuji
	r = flowNet{secs: 60, kbps: constant(50000), queue: 300 * simMs, want: ramai(2, 5, 1e6, 0), noRTX: true, loss: func(s float64) float64 {
		if s >= 40 && s < 40.6 {
			return 0.35
		}
		return 0
	}}.run()
	if len(r.cuts) > 0 {
		t.Errorf("sendatan sekejap di detik 40: turun %v", r.cuts)
	}
}

// HP: bitrate dan ujiannya bersama-sama tidak pernah lebih dari 10 Mbps, jadi yang
// terbukti paling tinggi ±6,6 Mbps, dalam satu kenaikan.
func TestFlowPhone(t *testing.T) {
	for _, x := range []struct {
		name       string
		kbps       float64
		burst      float64
		want       func(float64) float64
		low, high  int
		by, starts int
	}{
		{"lega, video", 50000, 0, video, 6000, 6700, 20, 1},
		{"lega, kerja kantor", 50000, 0, ramai(2, 5, 1e6, 0), 6000, 6700, 20, 1},
		{"8 Mbps dengan jatah sembur 3 detik", 8000, 24e6, video, 5500, 7600, 120, 3},
	} {
		r := flowNet{secs: 400, kbps: constant(x.kbps), burst: x.burst, queue: 100 * simMs, want: x.want, top: PhoneKbps, pad: PhoneKbps}.run()
		if at := r.since(0, x.low); at < 0 || at > x.by || r.last > x.high || r.restarts > x.starts {
			t.Errorf("%s: %d kbps sejak detik %d, akhirnya %d, restart %d, naik %v, turun %v", x.name, x.low, at, r.last, r.restarts, r.raises, r.cuts)
		}
		for s := range r.fills {
			if k := r.wire[s] * 8 / 1000; r.fills[s] > 50000 && k > PhoneKbps*11/10 {
				t.Errorf("%s: detik %d %d kbps di kawat selama ujian", x.name, s, k)
			}
		}
	}
}

// Router yang antreannya pendek, layar yang bergerak lalu diam bergantian: gambar pertama tiap gerakan besar. Di 4 Mbps gambarnya tidak patah
// sama sekali. Di bitrate yang naik sendiri jarang, walau gambarnya berkali lipat lebih besar: gambar pertamanya dibatasi (VbvKbit), dan
// tidak ada yang dilepas lebih cepat dari jalurnya. Sebelum keduanya 195 dan 209 kali dalam 5 menit. Di Wi-Fi yang bergerombol
// hitungannya berganti menurut benihnya: 66 sampai 127.
func TestFlowHitches(t *testing.T) {
	for _, x := range []struct {
		top, most int
		clump     time.Duration
	}{{4000, 0, 0}, {4000, 8, 4 * simMs}, {0, 40, 0}, {0, 150, 4 * simMs}} {
		var mu sync.Mutex
		var wg sync.WaitGroup
		all, list := 0, []string{}
		for _, kbps := range []float64{20000, 50000} {
			for _, queue := range []int{5, 10, 20} {
				wg.Add(1)
				go func() {
					defer wg.Done()
					n := flowNet{secs: 300, kbps: constant(kbps), queue: time.Duration(queue) * simMs, want: ramai(1.2, 2.2, 1e6, 0), vbv: true, clump: x.clump, top: x.top}
					k := n.run().hitches(n)
					mu.Lock()
					defer mu.Unlock()
					all, list = all+k, append(list, fmt.Sprintf("%.0f Mbps %d ms: %d", kbps/1000, queue, k))
				}()
			}
		}
		if wg.Wait(); all > x.most {
			slices.Sort(list)
			t.Errorf("batas atas %d kbps, Wi-Fi %v: patah %d kali, paling banyak %d; %s", x.top, x.clump, all, x.most, strings.Join(list, ", "))
		}
		t.Logf("batas atas %d kbps, Wi-Fi %v: patah %d kali; %s", x.top, x.clump, all, strings.Join(list, ", "))
	}
}

// Jalur yang jauh, ke pengontrol yang tidak menerima paket cadangan (old): tiap paket yang hilang terlihat, jadi dengan sedikit kehilangan
// batasnya tetap di awalnya dan gambarnya setenang di sana. Dengan cadangan, dan tanpa kehilangan, ia naik seperti jalur lain. 5 menit video,
// dan 2,5 dengan cadangan. Yang dihitung beku: gambar yang terlambat 150 ms lebih lama daripada
// gambar biasa. Di 120 ms gambar yang ditolong kiriman ulang tiba 134 ms terlambat (dulu 137) dan gambar biasa 1 ms (dulu 8, sebelum
// peakMeter), jadi beberapa melewatinya walau semuanya tiba lebih cepat.
func TestFlowFar(t *testing.T) {
	for _, x := range []struct {
		rtt    int // ms
		loss   float64
		old    bool
		most   int // batas rata-rata
		last   int // paling sedikit di akhir
		starts int
		frozen float64
	}{
		{160, 0, false, NetTopKbps, NetTopKbps, 3, 0.5}, {220, 0, false, NetTopKbps, NetTopKbps, 3, 0.5},
		{160, 0.0005, true, 5000, 4000, 3, 14}, {220, 0.0005, true, 5500, 4000, 4, 19}, {160, 0.001, true, 4300, 4000, 2, 23}, {220, 0.001, true, 4300, 4000, 2, 31},
		{100, 0.001, true, NetTopKbps, NetTopKbps, 3, 0.5}, {120, 0.001, true, 4300, 4000, 2, 1.5},
		{160, 0.0005, false, NetTopKbps, NetTopKbps, 3, 2}, {220, 0.0005, false, NetTopKbps, NetTopKbps, 3, 3}, {220, 0.001, false, NetTopKbps, NetTopKbps, 3, 3},
		{160, 0.03, false, NetTopKbps, 24000, 12, 3}, {220, 0.12, false, NetTopKbps, 12000, 14, 4},
	} {
		t.Run(fmt.Sprintf("%d ms, hilang %.2f%%, tanpa cadangan %v", x.rtt, x.loss*100, x.old), func(t *testing.T) {
			t.Parallel()
			secs := 300
			if !x.old && x.loss > 0 {
				secs = 150
			}
			r := flowNet{secs: secs, kbps: constant(100000), queue: 200 * simMs, want: video, noFEC: x.old, loss: constant(x.loss), delay: func(float64) time.Duration { return time.Duration(x.rtt) * simMs / 2 }}.run()
			sum := 0
			for _, k := range r.limits {
				sum += k
			}
			if frozen, long := r.view.frozen(); sum/len(r.limits) > x.most || r.last < x.last || r.restarts > x.starts || frozen > x.frozen || long > 0.5 {
				t.Errorf("rata-rata %d kbps (paling banyak %d), akhirnya %d, restart %d, beku %.1f detik (paling banyak %.1f; terlama %.1f), naik %v, turun %v", sum/len(r.limits), x.most, r.last, r.restarts, frozen, x.frozen, long, r.raises, r.cuts)
			} else {
				t.Logf("rata-rata %d kbps, akhirnya %d, restart %d, beku %.1f detik", sum/len(r.limits), r.last, r.restarts, frozen)
			}
		})
	}
}

// Selama yang hilang acak ditutup cadangannya, batas yang menghitung kiriman ulang tidak berlaku, juga di jalur yang jauh. Begitu cadangannya
// berhenti, berlaku lagi.
func TestFlowMended(t *testing.T) {
	x := newWireTest()
	f := NewFlowCtl(x.w, 0, 30000, false, 0)
	f.loss0, f.few, f.of, x.w.near = 0.12, 100, 1000, [2]time.Duration{farTrip, farTrip}
	if f.lossy() != f.Start || f.distant() != f.Start {
		t.Errorf("tanpa cadangan: %d dan %d kbps, harusnya %d", f.lossy(), f.distant(), f.Start)
	}
	c := FecCtl{On: 1, log: []PktFate{{1000, 120, 60}}}
	if c.Excuse(f); f.lossy() != math.MaxInt || f.distant() != math.MaxInt {
		t.Errorf("dengan cadangan: %d dan %d kbps", f.lossy(), f.distant())
	}
	if x.now += fecExcuse; f.lossy() != f.Start || f.distant() != f.Start {
		t.Errorf("cadangannya sudah berhenti: %d dan %d kbps, harusnya %d", f.lossy(), f.distant(), f.Start)
	}

	// yang tadinya hilang tidak menurunkan gambarnya begitu jalurnya bersih dan cadangannya berhenti
	n := flowNet{secs: 130, kbps: constant(100000), queue: 200 * simMs, want: video, jitter: simMs, delay: func(float64) time.Duration { return 80 * simMs }, loss: func(s float64) float64 {
		return map[bool]float64{true: 0.02}[s < 70]
	}}
	if r := n.run(); len(r.cuts) > 0 || r.last != NetTopKbps {
		t.Errorf("jauh, lalu bersih: turun di detik %v, akhirnya %d kbps", r.cuts, r.last)
	}
}

// Yang dianggap wajar selama ujian: yang biasa hilang, dan selama ditutup cadangannya lebih banyak, menurut yang lebih besar dari dua ukuran.
// Lebar yang terbaca diluruskan sebanyak itu.
func TestFlowAsk(t *testing.T) {
	x := newWireTest()
	f := NewFlowCtl(x.w, 0, 30000, false, 0)
	x.send(20, 1100)
	x.now += time.Second
	near := func(a, b float64) bool { return math.Abs(a-b) < 1e-9 }
	for name, u := range map[string]struct {
		mended              bool
		loss0, ok, loss, by float64
	}{
		"tanpa cadangan":           {false, 0.05, 0.2, 0.05, 1},
		"dengan cadangan":          {true, 0.05, 0.2, askLuck * 0.2, (1 - askLuck*0.2) / 0.8},
		"yang barusan lebih besar": {true, 0.1, 0.05, askLuck * 0.1, (1 - askLuck*0.1) / 0.9},
		"paling banyak separuhnya": {true, 0.1, 0.4, askLuck * 0.4, 0.5 / 0.6},
	} {
		f.loss0, f.lossOK, f.mendTil, x.w.quiz = u.loss0, u.ok, 0, nil
		if u.mended {
			f.mendTil = x.now + time.Second
		}
		if !f.ask(quiz{total: 4500, most: 18000, hold: time.Second}) || !near(x.w.quiz.loss, u.loss) || !near(f.skew, u.by) {
			t.Errorf("%s: yang wajar %.3f, harusnya %.3f; diluruskan %.3f, harusnya %.3f", name, x.w.quiz.loss, u.loss, f.skew, u.by)
		}
		f.loss0 = 0.3
		if f.ask(quiz{total: 4500, most: 18000, hold: time.Second}) || !near(f.skew, u.by) {
			t.Errorf("%s: ujian kedua selagi yang pertama berjalan: diluruskan %.3f, harusnya tetap %.3f", name, f.skew, u.by)
		}
	}
}

// Di jalur yang kehilangan banyak secara acak ujiannya tidak terbaca penuh karena kebetulan, dan lebarnya terbaca benar walau laporannya juga
// hilang di jalan. Sebelum ask dan wide sepertiga ujian pertama di 20% gagal, dan jalur 30 Mbps terbaca sampai 41.
func TestFlowLossyWidth(t *testing.T) {
	for _, x := range []struct {
		kbps, loss float64
		secs       int
	}{{10000, 0.2, 22}, {100000, 0.2, 22}, {30000, 0.12, 60}, {10000, 0.06, 30}} {
		t.Run(fmt.Sprintf("%.0f Mbps, hilang %.0f%%", x.kbps/1000, x.loss*100), func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var wg sync.WaitGroup
			var all []float64
			for seed := range int64(16) {
				wg.Go(func() {
					n := flowNet{secs: x.secs, seed: seed + 100, kbps: constant(x.kbps), queue: 150 * simMs, delay: func(float64) time.Duration { return 25 * simMs }, jitter: 3 * simMs, loss: constant(x.loss), noRep: x.loss, want: constant(40000), vbv: true}
					n.log = func(s string) {
						if _, s, ok := strings.Cut(s, " selebar "); ok {
							width := 0.0
							fmt.Sscan(s, &width)
							mu.Lock()
							defer mu.Unlock()
							all = append(all, math.Round(width/x.kbps*100)/100)
						}
					}
					n.run()
				})
			}
			wg.Wait()
			slices.Sort(all)
			if t.Logf("terbaca %v kali lebar yang sebenarnya", all); len(all) > 0 && (all[0] < 0.75 || all[len(all)-1] > 1.2) {
				t.Errorf("terbaca %.2f sampai %.2f kali lebar yang sebenarnya", all[0], all[len(all)-1])
			}
		})
	}
}

// Ujian di jalur 30 Mbps, dikirimi 37,5: laporan yang hilang di ujung-ujungnya tidak mengubah lebar yang terbaca. Seperempat kirimannya paket
// cadangan, yang tidak pernah dilaporkan.
func TestQuizWide(t *testing.T) {
	const cells, sent = 12, 93750
	type part [2]float64                             // yang dilaporkan dari satu selang
	for name, told := range map[string]map[int]part{ // nomor selang dari belakang; yang dinilai empat selang terakhir
		"lengkap":                    {},
		"dua yang terakhir":          {1: {}, 2: {}},
		"separuh yang terakhir":      {1: {0, 0.5}},
		"yang pertama":               {4: {}},
		"separuh pertama":            {4: {0.5, 1}},
		"di tengah":                  {2: {}},
		"dari awal selang pertama":   {4: {0, 0.1}, 3: {}},
		"sampai ujung selang akhir":  {2: {}, 1: {0.9, 1}},
		"tinggal dua yang di tengah": {4: {}, 1: {}},
		"tinggal satu setengah":      {4: {}, 3: {0.5, 1}, 1: {}},
	} {
		q := &quiz{fail: 2, loss: 0.1, stopAt: cells * quizCell}
		for i := range cells {
			p, ok := told[cells-i]
			if !ok {
				p = part{0, 1}
			}
			c := quizSum{sent: sent, known: int((p[1] - p[0]) * sent * 3 / 4), n: int((p[1] - p[0]) * 60)}
			c.got, c.lost = c.known*9/10, c.n/10
			at := func(x float64) time.Duration { return time.Duration((float64(i) + x) * 25 * float64(simMs)) } // tiap selang butuh 25 ms di jalurnya
			c.first, c.latest = at(p[0]), at(p[1])
			q.cells = append(q.cells, c)
		}
		if got := q.wide() / 30000; got < 0.95 || got > 1.05 {
			t.Errorf("%s: terbaca %.2f kali lebar yang sebenarnya (result: %.2f)", name, got, q.result().rate/30000)
		}
	}
}

// Yang tidak lagi diingat untuk dikirim ulang tidak tertolong: ingatannya cukup untuk seluruh waktu browser memintanya, di batas atas 1080p60.
func TestResendMemory(t *testing.T) {
	if secs := float64(ResendMemory) * 1200 * 8 / 1000 / float64(PictureKbps(1920, 1080, 0, 60)); secs < 2 || ResendMemory > wireRing/2 {
		t.Errorf("%d paket = %.1f detik", ResendMemory, secs)
	}
}

// Jalur yang lebarnya berganti-ganti (laptop di data seluler): sesudah dua kali turun dari atas 4 Mbps tidak diuji lagi sampai yang lama
// lewat 10 menit, jadi encodernya tidak terus dimulai ulang. Bitrate yang dipilih lebih rendah bukan bukti tentang jalurnya.
func TestFlowFell(t *testing.T) {
	r := flowNet{secs: 1200, queue: 300 * simMs, want: video, kbps: func(s float64) float64 {
		if int(s)/60%2 == 0 {
			return 25000
		}
		return 6000
	}}.run()
	if n := len(r.raises); n < 2 || n > 8 || r.restarts > 12 {
		t.Errorf("20 menit di jalur 25 dan 6 Mbps bergantian: naik %v, turun %v, restart %d", r.raises, r.cuts, r.restarts)
	}
	x := newWireTest()
	c := NewFlowCtl(x.w, 0, 30000, false, 0)
	for _, k := range []int{10000, 8000, 6000} {
		c.Limit = 30000
		if c.Levels(k, 30000, false); c.Limit != k || c.fell != [2]time.Duration{} {
			t.Errorf("%d kbps dipilih: batas %d, dianggap turun %v", k, c.Limit, c.fell)
		}
	}
}

// Penonton yang tidak sanggup menampilkan semuanya: separuhnya, dan lama tidak naik lagi. Yang rendah tidak disalahkan.
func TestFlowWeak(t *testing.T) {
	x := newWireTest()
	c := NewFlowCtl(x.w, 0, 56000, false, 0)
	if c.Weak() || c.Limit != FlowStart {
		t.Errorf("4 Mbps diturunkan ke %d", c.Limit)
	}
	if c.Limit = 12000; !c.Weak() || c.Limit != 6000 {
		t.Errorf("12 Mbps menjadi %d", c.Limit)
	}
	c.Limit = 56000
	if !c.Weak() || c.Limit != 28000 || c.AskAt-x.now < 9*time.Minute {
		t.Errorf("56 Mbps menjadi %d, diuji lagi sesudah %v", c.Limit, c.AskAt-x.now)
	}
}

// Satu frame, sebesar apa pun bitrate-nya, muat di penyangga paket browser (frameMaxKbit). Bitrate kecil tetap seperti dulu, dan di atas
// 4 Mbps frame pertama tiap gerakan tidak lebih besar daripada dengan perlakuan LAN: selama ia dikirim semuanya menunggu.
func TestFlowFrameSize(t *testing.T) {
	for _, x := range []struct{ kbps, fps, want int }{{2000, 60, 266}, {4000, 60, 533}, {12000, 60, 533}, {30000, 60, 1000}, {30000, 120, 1000}, {30000, 30, 2000},
		{56000, 60, 1866}, {224000, 60, 7466}, {500000, 60, frameMaxKbit}} {
		if got := VbvKbit(x.kbps, x.fps, true); got != x.want {
			t.Errorf("%d kbps %d fps: %d kbit, harusnya %d", x.kbps, x.fps, got, x.want)
		}
	}
}

// ---------- wire ----------

type wireTimer struct {
	at time.Duration
	f  func()
}

type wireTest struct {
	w     *wire
	p     *pacer
	now   time.Duration
	sent  []rtp.Packet
	at    []time.Duration
	timer []wireTimer
	out   wireOut
	seq   uint16
}

func newWireTest() *wireTest {
	x := &wireTest{now: time.Hour}
	x.w = &wire{key: noKey, Now: func() time.Duration { return x.now }, later: func(d time.Duration, f func()) { x.timer = append(x.timer, wireTimer{x.now + d, f}) }}
	x.p = &pacer{now: x.w.Now, later: x.w.later}
	x.p.room = sync.NewCond(&x.p.Mu)
	x.out = wireOut{ssrc: 7, id: 5, rtx: 8, pt: 113, next: interceptor.RTPWriterFunc(func(h *rtp.Header, p []byte, _ interceptor.Attributes) (int, error) {
		x.sent, x.at = append(x.sent, rtp.Packet{Header: h.Clone(), Payload: slices.Clone(p)}), append(x.at, x.now)
		return len(p), nil
	})}
	x.w.Start(true)
	x.w.Budget(1000000, 1000, false, true)
	return x
}

// run menjalankan waktu sampai d kemudian.
func (x *wireTest) run(d time.Duration) {
	end := x.now + d
	for {
		k := -1
		for i, t := range x.timer {
			if t.at <= end && (k < 0 || t.at < x.timer[k].at) {
				k = i
			}
		}
		if k < 0 {
			break
		}
		t := x.timer[k]
		x.timer = slices.Delete(x.timer, k, k+1)
		x.now = max(x.now, t.at)
		t.f()
	}
	x.now = end
}

func (x *wireTest) picture(p []byte) {
	x.p.write(&rtp.Header{Version: 2, SSRC: 7, SequenceNumber: x.seq}, p, interceptor.RTPWriterFunc(func(h *rtp.Header, p []byte, _ interceptor.Attributes) (int, error) {
		return x.w.write(h, p, true, x.out)
	}))
	x.seq++
}

// send mengirim n paket gambar, satu tiap milidetik.
func (x *wireTest) send(n, size int) {
	for i := 0; i < n; i++ {
		x.picture(make([]byte, size))
		x.now += time.Millisecond
	}
}

// again meminta paket gambar bernomor seq dikirim ulang.
func (x *wireTest) again(seq uint16, size int) {
	x.w.write(&rtp.Header{Version: 2, SSRC: 8, SequenceNumber: 40000}, append(binary.BigEndian.AppendUint16(nil, seq), make([]byte, size)...), false, x.out)
}

func (x *wireTest) on(ssrc uint32) (n int) {
	for _, p := range x.sent {
		if p.SSRC == ssrc {
			n++
		}
	}
	return
}

// report = laporan untuk paket bernomor from, satu keadaan per paket; yang sampai berjarak gap.
func report(from uint16, ref uint32, gap time.Duration, got ...bool) *rtcp.TransportLayerCC {
	p := &rtcp.TransportLayerCC{BaseSequenceNumber: from, PacketStatusCount: uint16(len(got)), ReferenceTime: ref}
	for _, g := range got {
		st := uint16(rtcp.TypeTCCPacketNotReceived)
		if g {
			st = rtcp.TypeTCCPacketReceivedSmallDelta
			p.RecvDeltas = append(p.RecvDeltas, &rtcp.RecvDelta{Type: st, Delta: gap.Microseconds()})
		}
		p.PacketChunks = append(p.PacketChunks, &rtcp.RunLengthChunk{PacketStatusSymbol: st, RunLength: 1})
	}
	return p
}

func TestWireMeter(t *testing.T) {
	x := newWireTest()
	x.w.seq = 65533 // nomornya berputar di tengah
	x.send(10, 1000)
	for i, h := range x.sent {
		var e rtp.TransportCCExtension
		if err := e.Unmarshal(h.GetExtension(5)); err != nil || e.TransportSequence != uint16(65534+i) {
			t.Fatalf("paket %d bernomor %d (%v)", i, e.TransportSequence, err)
		}
	}
	x.w.Feedback(report(65534, 1<<24-1, simMs, true, true, false, true))
	x.w.Feedback(report(2, 0, simMs, true, false, true, true, true, true)) // waktu acuannya berputar juga: +64 ms
	x.w.Feedback(report(2, 0, simMs, false, true, true, true, true, true)) // laporan kedua: yang sampai tidak menjadi hilang, yang hilang bisa menyusul
	x.now += 4 * time.Second
	s := x.w.take()
	if len(s) != 1 || s[0].pkts != 10 || s[0].known != 10 || s[0].once != 10 || s[0].lost != 1 || s[0].enc != 10000 {
		t.Fatalf("satu selang: %+v", s)
	}
	if want := s[0].knownB / 10 * 9; s[0].gotB != want || s[0].own != s[0].wire || s[0].own <= s[0].enc {
		t.Errorf("byte yang sampai %d, harusnya %d: %+v", s[0].gotB, want, s[0])
	}
	if want := (1<<24-1)*64*simMs + simMs - x.w.ring[65534%wireRing].at; (s[0].transit - want).Abs() > 10*simMs { // yang sesudah putaran bukan jauh lebih cepat
		t.Errorf("waktu tempuh %v, harusnya %v", s[0].transit, want)
	}
	if x.w.take() != nil {
		t.Error("selang yang sama diserahkan dua kali")
	}
	// laporan sampah, dan tentang paket yang tidak pernah dikirim
	for i := 0; i < 1000; i++ {
		x.w.Feedback(&rtcp.TransportLayerCC{BaseSequenceNumber: uint16(i * 77), PacketStatusCount: 65535, ReferenceTime: uint32(i),
			PacketChunks: []rtcp.PacketStatusChunk{&rtcp.RunLengthChunk{PacketStatusSymbol: 1, RunLength: 8191}, &rtcp.StatusVectorChunk{SymbolList: []uint16{1, 2, 3, 0}}}})
	}
	x.w.Stop()
	n := len(x.sent)
	x.w.Feedback(report(1, 1, simMs, true))
	if x.send(1, 100); len(x.sent) != n+1 || x.sent[n].GetExtension(5) != nil {
		t.Error("sesudah dimatikan paketnya harus lewat tanpa nomor")
	}
}

// Jalur yang mati di tengah sesi: yang hilang bersamanya tidak dihitung siapa pun, walau laporannya baru datang lewat jalur yang baru.
func TestWireSkip(t *testing.T) {
	x := newWireTest()
	lost := make([]bool, 300)
	x.send(300, 1000)
	x.w.torn, x.w.tears = true, []time.Duration{x.now, x.now}
	x.w.skip()
	x.now += 2 * wireSlot
	x.send(100, 1000)
	x.w.Feedback(report(1, 1, simMs, append(lost, slices.Repeat([]bool{true}, 100)...)...))
	x.now += 4 * time.Second
	s, own := x.w.take(), 0
	for _, s := range s {
		if own += s.known; s.lost != 0 {
			t.Errorf("yang hilang bersama jalur yang lama dihitung: %+v", s)
		}
	}
	if own != 100 {
		t.Errorf("%d paket di jalur yang baru dihitung, harusnya 100", own)
	}
	if x.p.Learn(x.w); x.p.Fate().Lost != 0 || x.p.Fate().Sent == 0 || x.p.Peak.part != 0 {
		t.Errorf("pacer: %+v, %.2f", x.p.Fate(), x.p.Peak.part)
	}
	if x.w.Broken() || x.w.tearing() {
		t.Error("kerusakan gambar di jalur yang lama masih diingat")
	}
	x.w.Stop()
	x.w.skip()
	(*StreamCtl)(nil).Skip()
}

// Kiriman ulang dan salinan tidak melebihi jatahnya, berapa pun yang diminta pengontrolnya, dan yang sudah digantikan keyframe
// tidak dikirim lagi, juga sesudah nomornya berputar.
func TestWireBudgets(t *testing.T) {
	x := newWireTest()
	x.w.Budget(4000, 1000, false, false)
	for i := 0; i < 10000; i++ { // 10 detik, 8 Mbps
		x.again(1, 1000)
		x.now += time.Millisecond
	}
	if kbps := x.on(8) * 1050 * 8 / 1000 / 10; kbps > 1300 || kbps < 800 {
		t.Errorf("kiriman ulang %d kbps, jatahnya 1000", kbps)
	}
	if !x.w.Broken() || x.w.Broken() {
		t.Error("paket yang terus ditolak tidak membuat keyframe diminta, sekali")
	}
	if x.w.tearing() {
		t.Error("satu kejadian sudah dianggap berkali-kali")
	}
	for i := 0; i < 1000; i++ { // baru mulai diminta: masih bisa tertolong
		x.again(2, 1000)
		x.now += time.Millisecond / 2
	}
	if x.w.Broken() {
		t.Error("paket yang baru setengah detik diminta sudah dianggap tidak tertolong")
	}
	x.now += 10 * time.Second
	for i := 0; i < 1000; i++ {
		x.again(3, 1000)
		x.now += time.Millisecond
	}
	if x.w.Broken(); !x.w.tearing() || x.w.tearing() {
		t.Error("dua kejadian yang berdekatan tidak dilaporkan ke pengatur bitrate, sekali")
	}
	x = newWireTest()
	x.w.Budget(1000000, 1000, true, true)
	x.send(10000, 100) // layar diam yang mulai bergerak sebelum tick berikutnya
	if x.run(dupGap + time.Millisecond); len(x.sent) <= 10000 || (len(x.sent)-10000)*150*8/1000/10 > stillKbps*12/10 {
		t.Errorf("%d salinan dalam 10 detik di layar diam", len(x.sent)-10000)
	}
	x = newWireTest()
	x.send(100, 1000)
	x.picture(append([]byte{0x67}, make([]byte, 500)...)) // nomor 100
	x.now += time.Minute
	for _, y := range []struct {
		seq  uint16
		want int
	}{{99, 0}, {100, 1}} {
		n := x.on(8)
		if x.again(y.seq, 100); min(1, x.on(8)-n) != y.want {
			t.Errorf("paket %d dikirim ulang %d kali, keyframe mulai di 100", y.seq, x.on(8)-n)
		}
	}
	x.send(40000, 10) // keyframe itu sekarang lebih dari setengah putaran nomor yang lalu
	n := x.on(8)
	if x.again(x.seq-5, 100); x.on(8) == n {
		t.Error("lama sesudah keyframe, paket yang baru saja hilang dianggap lebih lama daripada keyframe itu")
	}
}

// Lewat internet paket satu frame disebar menurut urutannya, tidak lebih lama dari paceMost, dan yang kecil langsung keluar.
func TestWireSpread(t *testing.T) {
	x := newWireTest()
	x.p.Set(NetPace(4000))
	for i := 0; i < 8; i++ { // satu frame rata-rata di 4 Mbps, 60 fps
		x.picture(make([]byte, 1000))
	}
	if x.run(0); len(x.sent) != 1 {
		t.Errorf("%d paket keluar sekaligus", len(x.sent))
	}
	x.run(time.Second / 60)
	if last := x.at[len(x.at)-1] - x.at[0]; x.on(7) != 8 || last < 5*simMs || last > 12*simMs {
		t.Errorf("%d paket tersebar selama %v", x.on(7), last)
	}
	x.now += time.Second
	n, from := x.on(7), x.now
	for i := 0; i < 400; i++ { // keyframe yang besar sekali
		x.picture(make([]byte, 1000))
	}
	x.run(paceMost + 2*simMs)
	if x.on(7) != n+400 {
		t.Errorf("sesudah %v baru %d dari 400 paket yang keluar", x.now-from, x.on(7)-n)
	}
	was := uint16(0)
	for i, p := range x.sent {
		if p.SSRC == 7 && i > 0 && p.SequenceNumber != was+1 {
			t.Fatalf("paket %d keluar sesudah %d", p.SequenceNumber, was)
		}
		if p.SSRC == 7 {
			was = p.SequenceNumber
		}
	}
	x.picture(make([]byte, 1000))
	x.picture(make([]byte, 1000))
	x.p.Set(Pace{}) // yang masih menunggu tetap mendahului yang berikutnya
	if x.picture(make([]byte, 1000)); x.on(7) >= n+403 {
		t.Error("paket yang tidak lagi disebar mendahului antreannya")
	}
	if x.run(paceMost); x.on(7) != n+403 || x.sent[len(x.sent)-1].SequenceNumber != x.seq-1 {
		t.Errorf("%d paket keluar sesudah penyebarannya dimatikan, harusnya 3", x.on(7)-n-400)
	}
}

// Sesudah gerakan berhenti paket terakhirnya dikirim dua kali lagi lewat aliran kiriman ulang; selama gambarnya jalan tidak.
func TestWireTail(t *testing.T) {
	x := newWireTest()
	for i := 0; i < 60; i++ {
		x.picture(make([]byte, 300))
		x.run(time.Second / 60)
	}
	if x.on(8) != 0 {
		t.Errorf("%d kali dikirim lagi selama gambarnya jalan", x.on(8))
	}
	x.run(time.Second)
	if x.on(8) != tailMost {
		t.Fatalf("paket terakhir dikirim lagi %d kali", x.on(8))
	}
	if p := x.sent[len(x.sent)-1]; binary.BigEndian.Uint16(p.Payload) != x.seq-1 || p.PayloadType != 113 || p.GetExtension(5) == nil || len(p.Payload) != 302 {
		t.Errorf("isinya bukan paket terakhir: %+v", p.Header)
	}
}

// Ujian: isiannya melengkapi gambar sampai jumlah yang diminta, bernomor RTP tanpa lompatan bersama kiriman ulang, dan berhenti
// begitu laporannya menunjukkan jalurnya penuh. Lebarnya terukur juga bila sebagian hilang secara acak.
func TestWireQuiz(t *testing.T) {
	for _, y := range []struct {
		name       string
		width      float64 // kbps; 0 = lebih dari cukup
		queue      bool    // yang tidak muat mengantre, bukan hilang
		loss       float64
		usual      float64
		ok, leak   bool
		rate, near float64
	}{
		{"lega", 0, false, 0, 0, true, false, 18000, 0.03},
		{"lega, hilang acak 10%", 0, false, 0.1, 0.1, true, false, 18000, 0.05},
		{"pembatas 5 Mbps", 5000, false, 0, 0, false, true, 5000, 0.1},
		{"pembatas 5 Mbps, hilang acak 10%", 5000, false, 0.1, 0.1, false, true, 5000, 0.12},
		{"antrean 8 Mbps", 8000, true, 0, 0, false, false, 8000, 0.1},
	} {
		x, rng := newWireTest(), rand.New(rand.NewSource(1))
		x.send(20, 1100)
		x.now += time.Second
		if !x.w.ask(quiz{total: 4500, most: 18000, hold: 3 * time.Second, base: 1000*64*simMs - x.now, loss: y.usual, quiet: true}) {
			t.Fatal("ujian tidak bisa dimulai")
		}
		epoch, free, left := x.now, x.now, 0.0
		var pend []bool
		var arrive []time.Duration
		done, from := len(x.sent), len(x.sent)
		var d quizDone
		ready := false
		for i := 0; i < 1000 && !ready; i++ {
			x.run(5 * simMs)
			for ; done < len(x.sent); done++ {
				bits := float64(len(x.sent[done].Payload)+x.sent[done].Header.MarshalSize()+wireHeader) * 8
				got := rng.Float64() >= y.loss
				at := x.at[done]
				if y.width > 0 {
					if left = min(left+(at-free).Seconds()*y.width*1000, 120000); y.queue {
						free = max(free, at) + time.Duration(bits/y.width*1e6)
						at = free
					} else if free = at; left < bits {
						got = false
					} else {
						left -= bits
					}
				}
				pend, arrive = append(pend, got), append(arrive, at)
			}
			if i%12 == 11 && len(pend) > 0 { // laporan tiap 60 ms
				p := &rtcp.TransportLayerCC{BaseSequenceNumber: uint16(x.w.seq) - uint16(len(pend)) + 1, PacketStatusCount: uint16(len(pend)), ReferenceTime: 1000}
				was := epoch
				for k, g := range pend {
					st := uint16(rtcp.TypeTCCPacketNotReceived)
					if g {
						st = rtcp.TypeTCCPacketReceivedLargeDelta
						p.RecvDeltas = append(p.RecvDeltas, &rtcp.RecvDelta{Type: st, Delta: (arrive[k] - was).Microseconds()})
						was = arrive[k]
					}
					p.PacketChunks = append(p.PacketChunks, &rtcp.RunLengthChunk{PacketStatusSymbol: st, RunLength: 1})
				}
				x.w.Feedback(p)
				pend, arrive = nil, nil
			}
			d, ready, _ = x.w.answer()
		}
		if !ready || d.ok != y.ok || d.leak != y.leak || d.rate < y.rate*(1-y.near) || d.rate > y.rate*(1+y.near) {
			t.Errorf("%s: selesai %v, %+v; harusnya muat %v, hilang %v, %.0f kbps", y.name, ready, d, y.ok, y.leak, y.rate)
		}
		for i := from + 1; i < len(x.sent); i++ {
			if x.sent[i].SequenceNumber != x.sent[i-1].SequenceNumber+1 {
				t.Fatalf("%s: nomor aliran kiriman ulang melompat dari %d ke %d", y.name, x.sent[i-1].SequenceNumber, x.sent[i].SequenceNumber)
			}
		}
		n := len(x.sent)
		if x.run(100 * simMs); len(x.sent) != n {
			t.Errorf("%s: %d isian lagi sesudah selesai", y.name, len(x.sent)-n)
		}
		last := x.sent[n-1].SequenceNumber
		if x.again(x.seq-1, 100); x.sent[n].SequenceNumber != last+1 {
			t.Errorf("%s: kiriman ulang bernomor %d sesudah isian %d", y.name, x.sent[n].SequenceNumber, last)
		}
	}
	x := newWireTest()
	if x.send(20, 100); x.w.ask(quiz{total: 1000, most: 2000, hold: time.Second}) {
		t.Error("ujian dimulai tanpa paket yang cukup besar untuk isian")
	}
	x.out.rtx = 0
	if x.send(20, 1100); x.w.canAsk() || x.w.ask(quiz{total: 1000, most: 2000, hold: time.Second}) {
		t.Error("ujian dimulai padahal pengontrolnya tidak punya aliran kiriman ulang")
	}
}

func TestWireSilent(t *testing.T) {
	x := newWireTest()
	if x.send(200, 100); x.w.Silent() {
		t.Error("baru 0,2 detik sudah dianggap diam")
	}
	x.now += wireLate
	if !x.w.Silent() {
		t.Error("pengontrol yang tidak pernah melapor tidak ketahuan")
	}
	x.w.Feedback(report(uint16(x.w.seq), 1, simMs, true))
	if x.w.Silent() {
		t.Error("sesudah satu laporan masih dianggap diam")
	}
}

// Lewat interceptor yang sebenarnya: paket gambar diberi nomor hanya selama FlowCtl dipakai, kiriman ulang selalu dinomori wire,
// dan laporannya boleh datang bersamaan, juga yang dialamatkan ke aliran kiriman ulang.
func TestWireInterceptor(t *testing.T) {
	sc := &StreamCtl{Wire: NewWire(), Pace: NewPacer()}
	it, _ := DupFactory{Stream: func(uint32) *StreamCtl { return sc }}.NewInterceptor("")
	var mu sync.Mutex
	var last rtp.Header
	w := it.BindLocalStream(&interceptor.StreamInfo{SSRC: 7, SSRCRetransmission: 8, PayloadTypeRetransmission: 113, RTPHeaderExtensions: []interceptor.RTPHeaderExtension{{URI: TransportCCURI, ID: 5}}},
		interceptor.RTPWriterFunc(func(h *rtp.Header, p []byte, _ interceptor.Attributes) (int, error) {
			mu.Lock()
			defer mu.Unlock()
			last = h.Clone()
			return len(p), nil
		}))
	see := func() *rtp.Header {
		mu.Lock()
		defer mu.Unlock()
		h := last.Clone()
		return &h
	}
	if w.Write(&rtp.Header{SSRC: 7}, make([]byte, 100), nil); see().GetExtension(5) != nil {
		t.Error("paket diberi nomor di luar mode Otomatis lewat internet")
	}
	for i := uint16(0); i < 3; i++ {
		if w.Write(&rtp.Header{SSRC: 8, SequenceNumber: 500 + i}, make([]byte, 100), nil); see().SequenceNumber != i {
			t.Errorf("kiriman ulang bernomor %d, harusnya %d", see().SequenceNumber, i)
		}
	}
	c := NewFlowCtl(sc.Wire, 0, 56000, false, 0)
	sc.Flow.Store(true)
	RtxWires.Store(uint32(8), sc.Wire)
	defer RtxWires.Delete(uint32(8))
	video, resend := ReportBuffer(packetio.RTCPBufferPacket, 7), ReportBuffer(packetio.RTCPBufferPacket, 8)
	done := make(chan bool)
	go func() {
		for i := 0; i < 500; i++ {
			sc.Wire.Feedback(report(uint16(i), uint32(i/60), simMs, true, true))
		}
		close(done)
	}()
	for i := 0; i < 500; i++ {
		w.Write(&rtp.Header{SSRC: 7, SequenceNumber: uint16(i + 1)}, make([]byte, 100), nil)
		if i%50 == 0 {
			c.Tick(false)
		}
	}
	<-done
	sc.Wire.Start(true)
	w.Write(&rtp.Header{SSRC: 7, SequenceNumber: 501}, make([]byte, 100), nil)
	if see().GetExtension(5) == nil {
		t.Error("paket tidak diberi nomor")
	}
	p := report(uint16(sc.Wire.seq), 1, simMs, true)
	p.Header = rtcp.Header{Count: rtcp.FormatTCC, Type: rtcp.TypeTransportSpecificFeedback, Length: uint16(p.MarshalSize()/4 - 1), Padding: p.MarshalSize() != int(p.Len())}
	raw, err := p.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if video.Write(raw); sc.Wire.heard {
		t.Error("laporan untuk aliran gambar dibaca dua kali: itu sudah lewat readRTCP")
	}
	if resend.Write(raw); !sc.Wire.heard {
		t.Error("laporan yang dialamatkan ke aliran kiriman ulang tidak dibaca")
	}
	got := make([]byte, 1500)
	if n, err := resend.Read(got); err != nil || !bytes.Equal(got[:n], raw) {
		t.Errorf("penyangganya tidak meneruskan laporannya: %d byte, %v", n, err)
	}
}

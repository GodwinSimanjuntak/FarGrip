package network

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// Naiknya sekali saja, dan yang sempit tidak dirugikan karenanya: dibandingkan dengan naik bertahap di jaringan yang sama.
func TestFlowSprint(t *testing.T) {
	for _, x := range []struct {
		kbps  float64
		queue time.Duration
		burst float64 // detik jatah sembur; 0 = tidak dibatasi penyedia
		wide  bool    // muat 30 Mbps
	}{{50000, 150 * simMs, 0, true}, {100000, 15 * simMs, 0, true}, {300000, 150 * simMs, 0, true}, {50000, 50 * simMs, 1.5, true},
		{5000, 15 * simMs, 0, false}, {5000, 50 * simMs, 1.5, false}, {10000, 150 * simMs, 0, false}, {10000, 50 * simMs, 1.5, false}, {20000, 15 * simMs, 0, false}, {20000, 50 * simMs, 3, false}} {
		t.Run(fmt.Sprintf("%.0f kbps, antrean %v, jatah %.1f detik", x.kbps, x.queue, x.burst), func(t *testing.T) {
			t.Parallel()
			n := flowNet{secs: 180, kbps: constant(x.kbps), queue: x.queue, burst: x.burst * x.kbps * 1000, want: ramai(4, 5, 1e6, 0), vbv: true}
			r := n.run()
			n.steps = true
			old := n.run()
			if x.wide {
				if r.since(0, 28000) > 11 || r.restarts != 1 || r.hitches(n) > 1 || old.restarts != 2 || old.since(0, 28000) < 30 {
					t.Errorf("28 Mbps di detik %d sesudah %d pergantian, patah %d kali; bertahap di detik %d sesudah %d", r.since(0, 28000), r.restarts, r.hitches(n), old.since(0, 28000), old.restarts)
				}
				return
			}
			frozen, long := r.view.frozen()
			was, _ := old.view.frozen()
			if frozen > was+0.3 || long > 1 || r.hitches(n) > old.hitches(n)+4 || r.last < old.last*8/10 {
				t.Errorf("beku %.1f detik (terlama %.1f), patah %d kali, akhirnya %d kbps; bertahap %.1f, %d, dan %d", frozen, long, r.hitches(n), r.last, was, old.hitches(n), old.last)
			}
		})
	}
}

// Mulai dari yang terakhir kali muat: tajam sejak gambar pertama tanpa satu pergantian pun. Bila jaringannya hari ini lebih sempit, ditarik
// kembali dalam beberapa detik.
func TestFlowResume(t *testing.T) {
	n := flowNet{secs: 120, kbps: constant(100000), queue: 60 * simMs, want: ramai(4, 5, 1e6, 0), vbv: true, known: 30000}
	if r := n.run(); r.restarts != 0 || r.hitches(n) != 0 || r.limits[0] != 30000 || r.last != 30000 {
		t.Errorf("muat: %d pergantian, patah %d kali, mulai dari %d dan akhirnya %d kbps", r.restarts, r.hitches(n), r.limits[0], r.last)
	}
	for _, kbps := range []float64{10000, 20000} {
		n.kbps = constant(kbps)
		r := n.run()
		frozen, long := r.view.frozen()
		if r.limits[6] > int(kbps) || frozen > 3 || long > 2 || r.last < int(kbps)*6/10 {
			t.Errorf("sekarang hanya %.0f kbps: di detik keenam %d, beku %.1f detik (terlama %.1f), akhirnya %d", kbps, r.limits[6], frozen, long, r.last)
		}
	}
	c := NewFlowCtl(NewWire(), 0, 8000, false, 0)
	if c.Resume(30000); c.Limit != 8000 || !c.loose {
		t.Errorf("melewati batas atasnya sekarang, atau bukan percobaan: %d, %v", c.Limit, c.loose)
	}
	if c.Resume(3000); c.Limit != 8000 {
		t.Errorf("yang diingat lebih rendah, tetapi dipakai: %d", c.Limit)
	}
}

// Yang diingat hanya batas yang bertahan, per jalur, dan tidak selamanya.
func TestFlowMemory(t *testing.T) {
	x := newWireTest()
	c := NewFlowCtl(x.w, 0, 30000, false, 0)
	c.set(20000)
	var m FlowMemory
	now := time.Unix(1000, 0)
	if m.Keep("a", c, now); m.Last("a", now) != 0 {
		t.Error("batas yang baru saja dipasang sudah diingat")
	}
	x.now += KnownAfter
	c.points = 2
	if m.Keep("a", c, now); m.Last("a", now) != 0 {
		t.Error("batas yang sedang bermasalah diingat")
	}
	c.points = 0
	m.Keep("a", c, now)
	m.Keep("", c, now)
	if m.Last("a", now) != 20000 || m.Last("b", now) != 0 || m.Last("", now) != 0 {
		t.Errorf("a %d, b %d, tanpa jalur %d", m.Last("a", now), m.Last("b", now), m.Last("", now))
	}
	if m.Last("a", now.Add(knownFor-time.Second)) != 20000 || m.Last("a", now.Add(knownFor)) != 0 {
		t.Error("tidak dilupakan sesudah seminggu")
	}
	for i := range knownMost {
		m.Keep(fmt.Sprint(i), c, now.Add(time.Duration(i+1)*time.Second))
	}
	if len(m.at) != knownMost || m.Last("a", now) != 0 || m.Last("0", now) == 0 {
		t.Errorf("%d jalur diingat, yang paling lama %d", len(m.at), m.Last("a", now))
	}

	// yang hilang di jalur itu diingat tersendiri, setengah jam, dan tidak menghapus batasnya
	m = FlowMemory{}
	m.Keep("a", c, now)
	if m.Hurt("a", 0, now); m.at["a"].hurt != (time.Time{}) {
		t.Error("jalur yang bersih dicatat")
	}
	m.Hurt("a", 0.12, now)
	m.Hurt("", 0.12, now)
	if m.Hurts("a", now) != 0.12 || m.Hurts("b", now) != 0 || m.Hurts("", now) != 0 || m.Last("a", now) != 20000 {
		t.Errorf("hilang di a %.2f, b %.2f, tanpa jalur %.2f; batas a %d", m.Hurts("a", now), m.Hurts("b", now), m.Hurts("", now), m.Last("a", now))
	}
	if m.Hurts("a", now.Add(fecRecall-time.Second)) != 0.12 || m.Hurts("a", now.Add(fecRecall)) != 0 {
		t.Error("tidak dilupakan sesudah setengah jam")
	}
	if m.Keep("a", c, now); m.Hurts("a", now) != 0.12 {
		t.Error("batasnya menghapus yang hilang")
	}
	if m.Hurt("a", 0, now); m.Hurts("a", now) != 0 {
		t.Error("sudah bersih, tetapi masih diingat")
	}
	for i := range knownMost { // "a" paling lama tidak diganti batasnya, tetapi barusan kehilangan
		m.Keep(fmt.Sprint(i), c, now.Add(time.Duration(i+1)*time.Second))
		m.Hurt("a", 0.1, now.Add(time.Hour))
	}
	if later := now.Add(time.Hour); len(m.at) != knownMost || m.Hurts("a", later) != 0.1 || m.Last("0", later) != 0 {
		t.Errorf("%d jalur diingat, yang barusan dipakai %.1f", len(m.at), m.Hurts("a", later))
	}

	for _, y := range []struct {
		p    PathState
		want string
	}{
		{PathState{Cls: PathP2P, L: CandInfo{"srflx", "203.0.113.5"}, R: CandInfo{"prflx", "198.51.100.7"}}, "203.0.113.5 198.51.100.7"},
		{PathState{Cls: PathRelay, L: CandInfo{"relay", "203.0.113.5"}, R: CandInfo{"srflx", "198.51.100.7"}}, ""},
		{PathState{Cls: PathLAN, L: CandInfo{"host", "192.168.1.2"}, R: CandInfo{"host", "a1b2.local"}}, ""},
		{PathState{}, ""},
	} {
		if got := y.p.Known(); got != y.want {
			t.Errorf("%+v: %q, harusnya %q", y.p, got, y.want)
		}
	}
}

// VPN-nya berganti di tengah sesi: semuanya hilang selama satu dua detik, dan jalur yang baru lebih jauh. Yang hilang itu tidak bercerita tentang
// jalur yang baru, jadi gambarnya tetap setajam tadi. Kalau yang baru memang sempit, turunnya tetap cepat.
func TestFlowMoved(t *testing.T) {
	far := func(s float64) time.Duration {
		if s < 20 {
			return 20 * simMs
		}
		return 110 * simMs
	}
	for _, x := range []struct {
		down   float64
		before int // yang diingat tentang jalur yang baru; 0 = belum pernah
		limit  float64
	}{{0.6, 0, 1e5}, {1.5, 0, 1e5}, {3, 0, 1e5}, {1.5, 20000, 1e5}, {1.5, 0, 2000}} {
		for _, want := range []float64{2000, 3800, 9000} {
			t.Run(fmt.Sprintf("mati %.1f detik, lalu %.0f kbps, gambarnya %.0f", x.down, x.limit, want), func(t *testing.T) {
				t.Parallel()
				n := flowNet{secs: 60, queue: 100 * simMs, want: constant(want), vbv: true, delay: far, dead: 20, deadFor: x.down, known: x.before, kbps: func(s float64) float64 {
					if s < 20 {
						return 1e5
					}
					return x.limit
				}}
				var log []string
				n.log = func(s string) { log = append(log, s) }
				r := n.run()
				low := slices.Min(r.limits[20:40])
				if x.limit < want*1.1 {
					if r.limits[32] > int(x.limit) {
						t.Errorf("jalurnya sempit, tetapi batasnya masih %d kbps\n%s", r.limits[32], strings.Join(log, "\n"))
					}
				} else if was := min(r.limits[19], 4000); low < was {
					t.Errorf("batasnya jatuh dari %d ke %d kbps\n%s", was, low, strings.Join(log, "\n"))
				}
			})
		}
	}
}

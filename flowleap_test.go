package main

import (
	"fmt"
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
	c := newFlowCtl(newWire(), 0, 8000, false, 0)
	if c.resume(30000); c.limit != 8000 || !c.loose {
		t.Errorf("melewati batas atasnya sekarang, atau bukan percobaan: %d, %v", c.limit, c.loose)
	}
	if c.resume(3000); c.limit != 8000 {
		t.Errorf("yang diingat lebih rendah, tetapi dipakai: %d", c.limit)
	}
}

// Yang diingat hanya batas yang bertahan, per jalur, dan tidak selamanya.
func TestFlowMemory(t *testing.T) {
	x := newWireTest()
	c := newFlowCtl(x.w, 0, 30000, false, 0)
	c.set(20000)
	var m flowMemory
	now := time.Unix(1000, 0)
	if m.keep("a", c, now); m.last("a", now) != 0 {
		t.Error("batas yang baru saja dipasang sudah diingat")
	}
	x.now += knownAfter
	c.points = 2
	if m.keep("a", c, now); m.last("a", now) != 0 {
		t.Error("batas yang sedang bermasalah diingat")
	}
	c.points = 0
	m.keep("a", c, now)
	m.keep("", c, now)
	if m.last("a", now) != 20000 || m.last("b", now) != 0 || m.last("", now) != 0 {
		t.Errorf("a %d, b %d, tanpa jalur %d", m.last("a", now), m.last("b", now), m.last("", now))
	}
	if m.last("a", now.Add(knownFor-time.Second)) != 20000 || m.last("a", now.Add(knownFor)) != 0 {
		t.Error("tidak dilupakan sesudah seminggu")
	}
	for i := range knownMost {
		m.keep(fmt.Sprint(i), c, now.Add(time.Duration(i+1)*time.Second))
	}
	if len(m.at) != knownMost || m.last("a", now) != 0 || m.last("0", now) == 0 {
		t.Errorf("%d jalur diingat, yang paling lama %d", len(m.at), m.last("a", now))
	}

	// yang hilang di jalur itu diingat tersendiri, setengah jam, dan tidak menghapus batasnya
	m = flowMemory{}
	m.keep("a", c, now)
	if m.hurt("a", 0, now); m.at["a"].hurt != (time.Time{}) {
		t.Error("jalur yang bersih dicatat")
	}
	m.hurt("a", 0.12, now)
	m.hurt("", 0.12, now)
	if m.hurts("a", now) != 0.12 || m.hurts("b", now) != 0 || m.hurts("", now) != 0 || m.last("a", now) != 20000 {
		t.Errorf("hilang di a %.2f, b %.2f, tanpa jalur %.2f; batas a %d", m.hurts("a", now), m.hurts("b", now), m.hurts("", now), m.last("a", now))
	}
	if m.hurts("a", now.Add(fecRecall-time.Second)) != 0.12 || m.hurts("a", now.Add(fecRecall)) != 0 {
		t.Error("tidak dilupakan sesudah setengah jam")
	}
	if m.keep("a", c, now); m.hurts("a", now) != 0.12 {
		t.Error("batasnya menghapus yang hilang")
	}
	if m.hurt("a", 0, now); m.hurts("a", now) != 0 {
		t.Error("sudah bersih, tetapi masih diingat")
	}
	for i := range knownMost { // "a" paling lama tidak diganti batasnya, tetapi barusan kehilangan
		m.keep(fmt.Sprint(i), c, now.Add(time.Duration(i+1)*time.Second))
		m.hurt("a", 0.1, now.Add(time.Hour))
	}
	if later := now.Add(time.Hour); len(m.at) != knownMost || m.hurts("a", later) != 0.1 || m.last("0", later) != 0 {
		t.Errorf("%d jalur diingat, yang barusan dipakai %.1f", len(m.at), m.hurts("a", later))
	}

	for _, y := range []struct {
		p    pathState
		want string
	}{
		{pathState{cls: pathP2P, l: candInfo{"srflx", "203.0.113.5"}, r: candInfo{"prflx", "198.51.100.7"}}, "203.0.113.5 198.51.100.7"},
		{pathState{cls: pathRelay, l: candInfo{"relay", "203.0.113.5"}, r: candInfo{"srflx", "198.51.100.7"}}, ""},
		{pathState{cls: pathLAN, l: candInfo{"host", "192.168.1.2"}, r: candInfo{"host", "a1b2.local"}}, ""},
		{pathState{}, ""},
	} {
		if got := y.p.known(); got != y.want {
			t.Errorf("%+v: %q, harusnya %q", y.p, got, y.want)
		}
	}
}

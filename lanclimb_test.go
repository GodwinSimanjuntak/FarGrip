package main

import (
	"math/rand"
	"testing"
	"time"
)

// lanSim = satu sesi Otomatis dengan perlakuan LAN: jalur selebar line dengan antrean buffer, dan kartu PC ini.
type lanSim struct {
	line   int // kbps
	buffer time.Duration
	rtt    time.Duration
	card   int  // Mbps kartu jaringan PC ini; 0 = tidak diketahui
	wifi   bool // kartu itu Wi-Fi
	noise  int  // goyangan pengukurannya (persen); 0 = seperti kabel
	top    int
	lumps  bool              // Wi-Fi: gambar kecil tiba sekaligus, jadi jalurnya terbaca sangat lebar
	deaf   bool              // pengontrolnya tidak melaporkan waktu tiba
	want   func(sec int) int // kbps yang diminta isi layar; nil = selalu sebanyak batasnya
	widen  func(sec int) int // lebar jalur menurut waktu
	random float64           // paket hilang acak
}

type lanResult struct {
	last, peak, starts, bad, worst int // batas terakhir dan tertinggi, encoder dimulai ulang, detik dengan paket hilang >= 5%, dan terlama berturut-turut
	at                             int // detik saat batas tertinggi tercapai
}

func (k lanSim) run(secs int) (r lanResult) {
	p := &pathState{}
	p.set(candInfo{"host", "192.168.1.5"}, candInfo{"prflx", "192.168.1.9"}, testIfaces, k.rtt)
	now := time.Unix(1000, 0)
	c := pathCtl(0, modeAuto, p, now)
	var l lanClimb
	rng, queue, row := rand.New(rand.NewSource(1)), 0.0, 0
	for i := 0; i < secs; i++ {
		now = now.Add(time.Second)
		line := k.line
		if k.widen != nil {
			line = k.widen(i)
		}
		sent := c.cur
		if k.want != nil {
			sent = min(sent, k.want(i))
		}
		queue = max(0, queue+float64(sent-line))
		drop := max(0, queue-float64(line)*k.buffer.Seconds())
		queue -= drop
		loss := drop/float64(max(1, sent)) + k.random
		rtt := k.rtt + time.Duration(queue/float64(line)*float64(time.Second))
		if loss >= rateLossBad {
			r.bad++
			row++
		} else {
			row = 0
		}
		r.worst = max(r.worst, row)
		card := &netIface{Mbps: k.card, IfType: 6}
		if k.wifi {
			card.IfType = 71
		}
		in := climbIn{sent: sent, loss: loss, top: k.top, card: k.card * 1000, wifi: k.wifi}
		if card.room() > 0 {
			in.top = min(in.top, max(card.room(), autoLANKbps))
		}
		if !k.deaf && sent*125 >= trainMin {
			if in.line = line * (100 - rng.Intn(max(6, k.noise))) / 100; k.lumps && sent < 60000 {
				in.line = trainWide
			}
		}
		out, full := p.queueLoss(c, rtt, sent, loss)
		lower := c.canLower(sent, p.judge.full)
		if p.observe(now, rtt, loss, lower) {
			c = c.repath(pathCtl(0, modeAuto, p, now))
			l = lanClimb{}
			r.starts++
		}
		was := c.cur
		if in.full = full || p.ctlFull(out, lower); p.near() && l.tick(now, c, in) != "" {
			r.starts++
		} else if _, changed := c.observe(now, 0, sent, out, in.full); changed {
			r.starts++
			if was > autoLANKbps && c.cur < was {
				l.lowered(now, c)
			}
		}
		if c.cur > r.peak {
			r.peak, r.at = c.cur, i
		}
	}
	r.last = c.cur
	return r
}

// Otomatis lewat LAN: jaringan yang lebar dipakai dalam satu dua langkah, dan yang sempit tidak pernah terganggu.
func TestLANClimb(t *testing.T) {
	const ms = time.Millisecond
	fhd, uhd := pictureKbps(1920, 1080, 0, 60), pictureKbps(3840, 2160, 0, 60)
	for _, x := range []struct {
		name        string
		sim         lanSim
		last        int // batas akhir
		starts, bad int // paling banyak
	}{
		{"gigabit, 1080p60", lanSim{line: 940000, card: 1000, top: fhd}, 55000, 1, 0},
		{"gigabit, 1440p60", lanSim{line: 940000, card: 1000, top: pictureKbps(2560, 1440, 0, 60)}, 95000, 2, 0},
		{"gigabit, 4K60", lanSim{line: 940000, card: 1000, top: uhd}, 220000, 2, 0},
		{"2,5 gigabit, 4K120", lanSim{line: 2350000, card: 2500, top: pictureKbps(3840, 2160, 0, 120)}, 445000, 2, 0},
		{"10 gigabit yang dilepas secepat pengirimnya", lanSim{line: 1900000, card: 10000, noise: 15, top: pictureKbps(3840, 2160, 0, 120)}, 440000, 2, 0},
		{"gigabit, kartunya tidak diketahui", lanSim{line: 940000, top: uhd}, 220000, 2, 0},
		{"gigabit yang pengukurannya goyah", lanSim{line: 940000, card: 1000, noise: 45, top: uhd}, 55000, 1, 0},
		{"PC gigabit, pengontrol di switch 100 Mbit", lanSim{line: 94000, card: 1000, top: uhd}, 30000, 0, 0},
		{"kartu 100 Mbit", lanSim{line: 94000, card: 100, top: uhd}, 30000, 0, 0},
		{"Wi-Fi 700 Mbps di sisi pengontrol", lanSim{line: 700000, rtt: 3 * ms, noise: 40, card: 1000, top: uhd}, 55000, 1, 0},
		{"Wi-Fi 300 Mbps yang tibanya berombongan", lanSim{line: 300000, rtt: 3 * ms, lumps: true, card: 1000, top: uhd}, 55000, 1, 0},
		{"PC ini lewat Wi-Fi, terbaca secepat kabel", lanSim{line: 940000, rtt: 3 * ms, card: 1200, wifi: true, top: uhd}, 55000, 1, 0},
		{"Wi-Fi 90 Mbps yang tibanya berombongan", lanSim{line: 90000, rtt: 3 * ms, lumps: true, card: 1000, top: uhd}, 55000, 1, 0},
		{"pengontrol lama, tanpa laporan", lanSim{line: 940000, card: 1000, deaf: true, top: uhd}, 30000, 0, 0},
		{"kerja kantor: gambarnya kecil", lanSim{line: 940000, card: 1000, top: uhd, want: func(int) int { return 6000 }}, 30000, 0, 0},
		{"video sebentar-sebentar", lanSim{line: 940000, card: 1000, top: fhd, want: func(s int) int { return map[bool]int{true: 500000, false: 100}[s%60 < 10] }}, 55000, 1, 0},
		{"paket hilang acak 2%", lanSim{line: 940000, card: 1000, top: uhd, random: 0.02}, 30000, 0, 0},
	} {
		x.sim.buffer, x.sim.rtt = 20*ms, max(x.sim.rtt, ms)
		r := x.sim.run(600)
		if r.last < x.last*9/10 || r.last > x.last*12/10 || r.starts > x.starts || r.bad > x.bad {
			t.Errorf("%s: %+v, harusnya berakhir di ±%d dengan paling banyak %d kali mulai ulang dan %d detik buruk", x.name, r, x.last, x.starts, x.bad)
		}
		if r.last > autoLANKbps && x.sim.want == nil && r.at > 40 {
			t.Errorf("%s: baru tercapai di detik %d", x.name, r.at)
		}
	}
}

// Langkah yang tidak muat ditarik kembali dalam ±2 detik ke tingkat yang tadi lancar, dan makin jarang dicoba lagi.
func TestLANClimbTakenBack(t *testing.T) {
	const ms = time.Millisecond
	k := lanSim{line: 40000, buffer: 20 * ms, rtt: 3 * ms, lumps: true, top: 220000}
	short, long := k.run(120), k.run(3600)
	if short.worst > 3 || short.last != autoLANKbps {
		t.Errorf("langkah pertama yang gagal: %+v", short)
	}
	if long.worst > 3 || long.bad > 20 || long.last < autoLANKbps {
		t.Errorf("satu jam di Wi-Fi yang sempit: %+v", long)
	}
	// jalur yang menyempit di tengah jalan (pindah ke switch lain, Wi-Fi menjauh): turun ke yang sampai, bukan 30% tiap 6 detik
	k = lanSim{buffer: 20 * ms, rtt: ms, card: 1000, top: 220000, widen: func(s int) int { return map[bool]int{true: 940000, false: 94000}[s < 100] }}
	if r := k.run(130); r.peak < 170000 || r.worst > 4 || r.last > 94000 {
		t.Errorf("gigabit menjadi 100 Mbit: %+v", r)
	}
	// lalu lebar lagi: kembali dalam beberapa menit
	k.widen = func(s int) int { return map[bool]int{true: 94000, false: 940000}[s >= 100 && s < 160] }
	if r := k.run(500); r.last < 170000 || r.starts > 10 {
		t.Errorf("menyempit satu menit lalu pulih: %+v", r)
	}
}

// 300 Mbps dipilih sendiri lewat switch 100 Mbit: dalam beberapa detik turun ke yang muat.
func TestPickedFlood(t *testing.T) {
	for _, x := range []struct{ pick, line, secs int }{{300000, 94000, 3}, {500000, 94000, 3}, {500000, 300000, 5}, {100000, 94000, 9}} {
		now := time.Unix(1000, 0)
		p := &pathState{cls: pathLAN, onLink: true, judge: pathJudge{near: true}}
		c := pathCtl(x.pick, modeAuto, p, now)
		at := 0
		for i := 1; i <= 60; i++ {
			now = now.Add(time.Second)
			loss := max(0, 1-float64(x.line)/float64(c.cur))
			if _, changed := c.observe(now, 0, c.cur, loss, false); changed && c.cur <= x.line && at == 0 {
				at = i
			}
		}
		if at == 0 && x.pick > x.line*105/100 || at > x.secs {
			t.Errorf("%d kbps di jalur %d: muat di detik %d, harusnya paling lama %d", x.pick, x.line, at, x.secs)
		}
	}
}

func TestAutoTop(t *testing.T) {
	for _, x := range []struct{ w, h, maxW, fps, want int }{
		{1920, 1080, 0, 60, 55987}, {2560, 1440, 0, 60, 99532}, {3840, 2160, 0, 60, 223948}, {3840, 2160, 0, 120, 447897},
		{3840, 2160, 1920, 60, 55987}, {1920, 1080, 2560, 60, 55987}, {1280, 720, 0, 30, autoLANKbps}, {7680, 4320, 0, 144, pickTopKbps},
	} {
		if got := (sessPath{near: true, w: x.w, h: x.h}).top(VideoSettings{MaxWidth: x.maxW, FPS: x.fps}); got != x.want {
			t.Errorf("%dx%d, lebar %d, %d fps: %d, harusnya %d", x.w, x.h, x.maxW, x.fps, got, x.want)
		}
	}
	for _, x := range []struct {
		n    *netIface
		want int
	}{
		{nil, 0}, {&netIface{}, 0}, {&netIface{Mbps: 1000, IfType: 6}, 250000}, {&netIface{Mbps: 100, IfType: 6}, 25000},
		{&netIface{Mbps: 866, IfType: 71}, 108250}, {&netIface{Mbps: 100000, IfType: 53, VPN: "Tailscale"}, 0},
	} {
		if got := x.n.room(); got != x.want {
			t.Errorf("%+v: %d, harusnya %d", x.n, got, x.want)
		}
	}
}

// Tidak ada gambar yang lebih besar dari yang bisa disimpan penerimanya, di bitrate dan fps mana pun.
func TestFrameFits(t *testing.T) {
	const packet = 1160 * 8 / 1000.0 // kbit isi satu paket
	for _, kbps := range []int{1000, 10000, 100000, 300000, pickTopKbps} {
		for _, fps := range []int{10, 24, 30, 60, 90, 120, 144, 240} {
			for _, mode := range []string{modeSharp, modeSmooth} {
				e := sharedSettings(VideoSettings{BitrateKbps: kbps, FPS: fps, Mode: mode}, map[string]bool{"a": true}, map[string]int{"a": kbps}, 0)
				vbv := vbvKbit(e.BitrateKbps, e.FPS, e.Mode == modeSmooth)
				if n := float64(vbv) / packet; n > 1350 || vbv < e.BitrateKbps/e.FPS {
					t.Errorf("%d kbps, %d fps, mode %q: gambar sampai %.0f paket, rata-rata %d kbit", kbps, fps, mode, n, e.BitrateKbps/e.FPS)
				}
			}
		}
	}
}

// Encoder yang menolak satu bitrate mendapat tingkat di bawahnya, sampai batas versi lama; kegagalan lain tidak disalahkan padanya.
func TestEncoderRefuses(t *testing.T) {
	const no = "[enc:h264_nvenc @ 0] Error while opening encoder - maybe incorrect parameters such as bit_rate, rate, width or height."
	kbps, refused, steps := pickTopKbps, 0, []int(nil)
	for tooFast(kbps, no, 0) {
		refused = kbps
		kbps = underRefused(pickTopKbps, refused)
		steps = append(steps, kbps)
	}
	if want := []int{300000, 200000, 150000, 100000}; len(steps) != 4 || steps[0] != want[0] || steps[1] != want[1] || steps[2] != want[2] || steps[3] != want[3] {
		t.Errorf("tingkat yang dicoba: %v, harusnya %v", steps, want)
	}
	if tooFast(300000, "AcquireNextFrame failed: 887a0026", 5) || tooFast(300000, "", 1) || !tooFast(300000, "", 2) || tooFast(100000, no, 9) {
		t.Error("sebab gagalnya salah dinilai")
	}
	if got := underRefused(225000, 300000); got != 225000 {
		t.Errorf("di bawah yang ditolak ikut diturunkan: %d", got)
	}
	if got := underRefused(225000, 200000); got != 150000 {
		t.Errorf("225 Mbps bila 200 ditolak: %d", got)
	}
	for _, x := range []struct {
		asked, fps, refused, used int
		why                       string
	}{
		{500000, 60, 0, 500000, ""}, {500000, 30, 0, 300000, "frame"}, {500000, 60, 300000, 200000, "gpu"}, {500000, 60, 0, 100000, "secure"}, {50000, 60, 300000, 50000, ""},
	} {
		if kbps, why := encoderCut(x.asked, x.fps, x.refused, x.used); why != x.why || kbps != x.used {
			t.Errorf("%+v: %d %q", x, kbps, why)
		}
	}
}

// Naik lagi segera sesudah rateCtl sendiri menaikkan batasnya berarti dua sendatan berturut-turut.
func TestLANClimbAfterRateCtl(t *testing.T) {
	now := time.Unix(1000, 0)
	c := newRateCtl(autoLANKbps, true, now)
	c.cur = 24000
	var l lanClimb
	in := climbIn{line: 920000, card: 1000000, top: 220000}
	step := func() bool {
		now = now.Add(time.Second)
		in.sent = c.cur
		return l.tick(now, c, in) != ""
	}
	for i := 0; i < 20; i++ {
		if step() {
			t.Fatal("naik selagi rateCtl masih menahan batasnya")
		}
	}
	c.prev, c.cur, c.probeAt, c.lastChange = c.cur, autoLANKbps, now, now
	for i := 1; i <= 30; i++ {
		if step() {
			if i < 10 {
				t.Errorf("naik %d detik sesudah rateCtl", i)
			}
			return
		}
	}
	t.Error("tidak naik lagi")
}

// Gambarnya mengecil: batasnya ikut turun ke yang berguna, tetapi tidak di bawah awalnya, dan yang sudah di bawahnya tetap.
func TestGoalDown(t *testing.T) {
	for _, x := range []struct{ cur, goal, want int }{{220000, 55987, 55987}, {100000, 12000, autoLANKbps}, {55000, 55987, 55000}, {9000, 12000, 9000}} {
		c := newRateCtl(autoLANKbps, true, time.Unix(1000, 0))
		c.cur, c.max = x.cur, max(x.cur, autoLANKbps)
		if was := c.cur; c.goalDown(x.goal) != (x.want != was) || c.cur != x.want || c.max < c.cur || c.max > max(x.want, autoLANKbps) {
			t.Errorf("%d kbps dengan tujuan %d: %d (batas atas %d), harusnya %d", x.cur, x.goal, c.cur, c.max, x.want)
		}
	}
}

// Encoder yang juga tidak bisa dibuka di batas versi lama tidak menolak bitrate-nya: driver yang dimulai ulang tidak boleh menahan
// PC itu di 100 Mbps.
func TestNotTheBitrate(t *testing.T) {
	for _, x := range []struct {
		kbps, refused int
		why           string
		want          bool
	}{
		{100000, 150000, openFailed, true}, {100000, 150000, "", true}, {100000, 0, openFailed, false}, {200000, 300000, openFailed, false},
		{100000, 150000, "AcquireNextFrame failed: 887a0026", false},
	} {
		if got := notTheBitrate(x.kbps, x.refused, x.why); got != x.want {
			t.Errorf("%+v: %v", x, got)
		}
	}
}

// Otomatis di jalur dekat yang bukan jaringan yang sama (serat di kota yang sama, VPN): flowCtl yang mengujinya. Mode lain, dan
// pengontrol yang tidak melaporkan nasib paketnya, tetap memakai perlakuan LAN.
func TestLANRate(t *testing.T) {
	now := time.Unix(1000, 0)
	for _, x := range []struct {
		name string
		p    pathState
		mode string
		lan  bool
		cur  int
	}{
		{"jaringan yang sama", pathState{cls: pathLAN, onLink: true, judge: pathJudge{near: true}, reports: true}, modeAuto, true, autoLANKbps},
		{"serat di kota yang sama", pathState{cls: pathP2P, judge: pathJudge{near: true}, reports: true}, modeAuto, false, smoothStartKbps},
		{"... Tajam", pathState{cls: pathP2P, judge: pathJudge{near: true}, reports: true}, modeSharp, true, autoLANKbps},
		{"... tanpa laporan", pathState{cls: pathP2P, judge: pathJudge{near: true}}, modeAuto, true, autoLANKbps},
		{"jauh", pathState{cls: pathP2P, reports: true}, modeAuto, false, smoothStartKbps},
	} {
		if lan, c := x.p.lan(x.mode), pathCtl(0, x.mode, &x.p, now); lan != x.lan || c.cur != x.cur || c.smooth == lan {
			t.Errorf("%s: perlakuan LAN %v, mulai %d", x.name, lan, c.cur)
		}
	}
}

// Jalur yang menyempit dengan antrean yang panjang: ketahuan dari waktu tempuhnya sebelum ada paket yang hilang, dan turunnya langsung ke
// yang muat. Tanpa itu baru sesudah antreannya meluap. Goyangan Wi-Fi yang biasa tidak dianggap antrean.
func TestLANJam(t *testing.T) {
	for _, x := range []struct {
		name  string
		line  float64 // Mbps sesudah detik 20
		queue time.Duration
		noise time.Duration
		by    int           // detik sesudah menyempit; 0 = tidak boleh turun
		step  time.Duration // waktu tempuhnya melompat sebanyak ini, lalu tetap
		off   int           // ... pada gambar ke-sekian di detik 20
	}{
		{"30 ke 20 Mbps, antrean 1,5 detik", 20, 1500 * time.Millisecond, 3 * time.Millisecond, 3, 0, 0},
		{"30 ke 12 Mbps, antrean 0,3 detik", 12, 300 * time.Millisecond, 3 * time.Millisecond, 4, 0, 0},
		{"tetap lega, waktu tempuhnya bergoyang 60 ms", 200, time.Second, 60 * time.Millisecond, 0, 0, 0},
		{"tetap lega, waktu tempuhnya melompat 60 ms", 200, time.Second, 3 * time.Millisecond, 0, 60 * time.Millisecond, 0},
		// (di dua persepuluh detik terakhir ia belum bisa dibedakan dari antrean, dan boleh menurunkan sekali)
		{"... di sepertiga detik", 200, time.Second, 3 * time.Millisecond, 0, 60 * time.Millisecond, 20},
		{"... di tengah detik", 200, time.Second, 3 * time.Millisecond, 0, 60 * time.Millisecond, 30},
	} {
		rng, w := rand.New(rand.NewSource(1)), newWire()
		now := time.Duration(0)
		w.now = func() time.Duration { return now }
		p := &pathState{cls: pathLAN, onLink: true, judge: pathJudge{near: true}, reports: true}
		c := pathCtl(0, modeAuto, p, time.Unix(1000, 0))
		free, at, lost, worst := time.Duration(0), 0, 0, 0
		for s := 0; s < 60; s++ {
			line, n, drop := 200.0, 0, 0
			if s >= 20 {
				line = x.line
			}
			for f := 0; f < 60; f++ {
				now = time.Duration(s)*time.Second + time.Duration(f)*time.Second/60
				far := time.Duration(0)
				if s*60+f >= 20*60+x.off {
					far = x.step
				}
				for left := c.cur * 125 / 60; left > 0; left -= 1200 {
					n++
					if free = max(free, now); free-now > x.queue {
						drop++
						continue
					}
					free += time.Duration(1200 * 8 / line * 1000)
					w.jam.add(now, far+free-now+time.Duration(rng.Int63n(int64(x.noise))), 1200)
				}
			}
			loss := float64(drop) / float64(n)
			if lost += drop; loss >= rateLossBad {
				worst++
			}
			c.jam = w.jammed(loss)
			c.observe(time.Unix(1001+int64(s), 0), 0, c.cur, loss, false)
			if at == 0 && s >= 20 && float64(c.cur) <= x.line*1000 {
				at = s - 19
			}
		}
		switch {
		case x.by == 0 && c.cur != autoLANKbps:
			t.Errorf("%s: turun ke %d", x.name, c.cur)
		case x.by > 0 && (at == 0 || at > x.by || worst > 2):
			t.Errorf("%s: muat sesudah %d detik (paling lama %d), %d detik dengan paket hilang", x.name, at, x.by, worst)
		}
	}
}

// Gambar yang mengecil segera sesudah sebuah langkah: satu detik kehilangan paket tidak boleh menarik batasnya ke tingkat sebelum
// langkah itu, yang kini lebih tinggi.
func TestLANClimbNeverBackUp(t *testing.T) {
	now := time.Unix(1000, 0)
	c := newRateCtl(autoLANKbps, true, now)
	var l lanClimb
	in := climbIn{line: 920000, card: 1000000, top: 220000}
	for i := 0; c.cur < 200000; i++ {
		if i > 60 {
			t.Fatalf("langkah kedua tidak pernah datang: %d kbps", c.cur)
		}
		now = now.Add(time.Second)
		in.sent = c.cur
		l.tick(now, c, in)
	}
	now = now.Add(3 * time.Second)
	c.goalDown(12000)
	in.sent, in.top = c.cur, 12000
	l.tick(now, c, in)
	now = now.Add(time.Second)
	in.loss = 0.1
	if why := l.tick(now, c, in); why != "" || c.cur != autoLANKbps {
		t.Errorf("sedetik kehilangan paket: %q, %d kbps, harusnya tetap %d", why, c.cur, autoLANKbps)
	}
}

// Detik ramai dihitung lagi dari awal begitu batasnya berganti, siapa pun yang menggantinya.
func TestLANClimbCountsAgain(t *testing.T) {
	now := time.Unix(1000, 0)
	c := newRateCtl(autoLANKbps, true, now)
	var l lanClimb
	in := climbIn{line: 920000, card: 1000000, top: 220000}
	step := func() bool {
		now = now.Add(time.Second)
		in.sent = c.cur
		return l.tick(now, c, in) != ""
	}
	for i := 1; i < climbRamai; i++ {
		if step() {
			t.Fatalf("naik sesudah %d detik ramai", i)
		}
	}
	c.cur, c.max = 50000, 50000
	for i := 1; i <= climbRamai; i++ {
		if step() != (i == climbRamai) {
			t.Fatalf("detik ke-%d di batas yang baru: %d kbps, harusnya naik di detik ke-%d", i, c.cur, climbRamai)
		}
	}
}

// Kabel: kelima pengukurannya cukup lebar, sepakat satu sama lain, dan mungkin untuk kartunya. Yang ditolak karena pengukurannya
// ditulis di log sekali.
func TestLANClimbCable(t *testing.T) {
	for _, x := range []struct {
		name  string
		lines []int // Mbps
		card  int
		wifi  bool
		want  bool
	}{
		{"gigabit", []int{885, 935, 910, 900, 920}, 1000, false, true},
		{"satu terlalu sempit", []int{885, 935, 840, 900, 920}, 1000, false, false},
		{"cukup lebar, tetapi tidak sepakat", []int{860, 1150, 900, 1100, 870}, 1000, false, false},
		{"tidak sepakat di kartu 2,5 gigabit", []int{900, 2300, 1400, 2200, 1000}, 2500, false, false},
		{"lebih cepat dari kartunya", []int{1300, 1350, 1300, 1400, 1300}, 1000, false, false},
		{"kartunya tidak diketahui", []int{1300, 1350, 1300, 1400, 1300}, 0, false, false},
		{"tiba sekaligus", []int{10000, 10000, 10000, 10000, 10000}, 10000, false, false},
		{"baru empat", []int{900, 900, 900, 900}, 1000, false, false},
		{"kartu PC ini Wi-Fi", []int{900, 900, 900, 900, 900}, 1200, true, false},
	} {
		var l lanClimb
		for _, m := range x.lines {
			l.lines = append(l.lines, m*1000)
		}
		if got := l.cable(climbIn{card: x.card * 1000, wifi: x.wifi}); got != x.want {
			t.Errorf("%s %v: kabel %v, harusnya %v", x.name, x.lines, got, x.want)
		}
	}
	for _, x := range []struct {
		name string
		in   climbIn
		want string
	}{
		{"kabel yang terbaca 780", climbIn{line: 780000, card: 1000000, top: 220000}, "Otomatis tetap 55 Mbps: jalurnya terbaca [780 780 780 780 780] Mbps, bukan kabel yang tetap di atas 850"},
		{"kabel", climbIn{line: 900000, card: 1000000, top: 220000}, ""},
		{"gambarnya cukup 55", climbIn{line: 780000, card: 1000000, top: 55987}, ""},
		{"kartu PC ini Wi-Fi", climbIn{line: 780000, card: 1200000, wifi: true, top: 150000}, ""},
	} {
		now := time.Unix(1000, 0)
		c := newRateCtl(autoLANKbps, true, now)
		var l lanClimb
		var notes []string
		for i := 0; i < 60; i++ {
			now = now.Add(time.Second)
			x.in.sent = c.cur
			if l.tick(now, c, x.in); l.note != "" {
				notes, l.note = append(notes, l.note), ""
			}
		}
		if x.want == "" && len(notes) > 0 || x.want != "" && (len(notes) != 1 || notes[0] != x.want) {
			t.Errorf("%s: kabar %q, harusnya %q sekali", x.name, notes, x.want)
		}
	}
}

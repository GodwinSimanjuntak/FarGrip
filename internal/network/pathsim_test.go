package network

import (
	"math/rand"
	"testing"
	"time"
)

// simLink = satu jalur dengan leher botol: antrean di depannya menaikkan RTT, dan yang tidak muat hilang.
type simLink struct {
	rtt    time.Duration
	kbps   int
	buffer time.Duration

	mode  string                      // mode gambar; "" = Otomatis
	extra func(sec int) time.Duration // RTT tambahan yang bukan antrean sesi ini
	tick  time.Duration               // langkah jam PC itu; RTT terbaca kelipatannya
	stun  bool                        // RTT diukur tiap 2 detik, seperti pion; selain itu tiap detik
	want  func(sec int) int           // kbps yang diminta isi layar; nil = selalu sebanyak batasnya
}

type simResult struct {
	flips, restarts int // perlakuan berganti; encoder direstart (perlakuan atau bitrate)
	bad, bad1       int // detik dengan paket hilang >= 5%, dan yang di menit pertama
	to10            int // detik ke berapa bitrate mencapai 10 Mbps; 0 = tidak pernah
	near            int // detik dengan perlakuan LAN
	last            int // bitrate terakhir (kbps)
	lag             int // detik dengan antrean lebih dari 150 ms
	held            int // terlama berturut-turut di bawah 70% batas atasnya (detik)
	low             int // batas terendah sesudah detik 60
}

// simSession menjalankan penilai jalur dan pengatur bitrate bersama-sama, dengan urutan yang sama seperti rateLoop
// (host_windows.go), selama layar terus bergerak. lan = kabel / Wi-Fi di router yang sama, selain itu Tailscale langsung.
func simSession(k simLink, lan bool, secs int) (r simResult) {
	p := &PathState{}
	if lan {
		p.Set(CandInfo{"host", "192.168.1.5"}, CandInfo{"prflx", "192.168.1.9"}, testIfaces, k.rtt)
	} else {
		p.Set(CandInfo{"host", "100.101.1.2"}, CandInfo{"prflx", "100.90.1.2"}, testIfaces, k.rtt)
	}
	now := time.Unix(1000, 0)
	mk := func() *RateCtl { return PathCtl(0, k.mode, p, now) }
	ctl := mk()
	rng, seen, held := rand.New(rand.NewSource(1)), k.rtt, 0
	var win LossWindow
	var dly DelayCtl
	var dup DupCtl
	var queue float64 // kbit
	seq, lost := uint32(1), int32(0)
	for i := 0; i < secs; i++ {
		now = now.Add(time.Second)
		sent := ctl.Cur
		if k.want != nil {
			sent = min(sent, k.want(i))
		}
		wire := sent
		if ctl.Smooth && dup.On {
			wire *= 2
		}
		room := float64(k.kbps) * k.buffer.Seconds()
		queue = max(0, queue+float64(wire-k.kbps))
		drop := max(0, queue-room)
		queue -= drop
		wait := time.Duration(queue / float64(k.kbps) * float64(time.Second))
		if wait > 150*time.Millisecond {
			r.lag++
		}
		if !k.stun || i%2 == 0 {
			seen = k.rtt + wait
			if k.extra != nil {
				seen += k.extra(i)
			}
			if k.tick > 0 {
				seen = max((seen + time.Duration(rng.Int63n(int64(k.tick)))).Truncate(k.tick), time.Microsecond)
			}
		}
		rtt := seen
		frac := drop / float64(wire)
		pkts := wire * 1000 / 8 / 1200
		seq, lost = seq+uint32(pkts), lost+int32(frac*float64(pkts))
		if frac >= 0.05 {
			r.bad++
			if i < 60 {
				r.bad1++
			}
		}

		loss := frac
		smooth := win.Observe(now, seq, lost)
		if ctl.Smooth {
			loss = smooth
			dup.Observe(now, smooth, rtt, ctl.Cur)
			if dup.On && loss < DupFull {
				loss = 0.03
			}
			dly.Observe(now, loss, rtt)
		}
		loss, full := p.QueueLoss(ctl, rtt, sent, loss)
		lower := ctl.CanLower(sent, p.Judge.Full)
		if p.Observe(now, rtt, PathLoss(smooth, false, ctl.Smooth && dup.On), lower) {
			ctl = ctl.Repath(mk())
			win = LossWindow{}
			if !ctl.Smooth {
				dup, dly = DupCtl{}, DelayCtl{}
			}
			r.flips++
			r.restarts++
		}
		if _, changed := ctl.Observe(now, 0, sent, loss, full || p.CtlFull(loss, lower)); changed {
			r.restarts++
		}
		if p.Near() {
			r.near++
		}
		if i > 60 && (r.low == 0 || ctl.Cur < r.low) {
			r.low = ctl.Cur
		}
		if held++; ctl.Cur >= ctl.Max*7/10 {
			held = 0
		}
		r.held = max(r.held, held)
		if ctl.Cur >= 10000 && r.to10 == 0 {
			r.to10 = i
		}
	}
	r.last = ctl.Cur
	return r
}

// RTT dan paket hilang yang naik karena sesi ini sendiri mengisi jalurnya dijawab dengan bitrate, bukan dengan bolak-balik
// antara perlakuan LAN dan mode Mulus (tiap pergantian = encoder direstart untuk semua penonton).
func TestPathSim(t *testing.T) {
	const ms = time.Millisecond
	for _, c := range []struct {
		lan                  bool
		kbps                 int
		flips, restarts, bad int // paling banyak, dalam 10 menit
	}{
		{true, 100000, 0, 0, 0},
		{true, 26000, 0, 10, 20},
		{true, 23000, 0, 10, 20},
		{true, 15000, 0, 15, 40},
		{true, 9000, 0, 10, 35},
		{false, 100000, 1, 8, 0}, // Tailscale langsung: naik bertahap sampai batas atas LAN
		{false, 26000, 1, 16, 20},
		{false, 15000, 1, 12, 15},
		{false, 9000, 1, 14, 25},
		{false, 6000, 1, 18, 4}, // LanMinKbps tidak muat: percobaannya langsung dibatalkan, lalu naik bertahap dari bawah
		{true, 6000, 3, 15, 50},
	} {
		for _, buffer := range []time.Duration{60 * ms, 200 * ms} {
			r := simSession(simLink{rtt: 6 * ms, kbps: c.kbps, buffer: buffer}, c.lan, 600)
			if r.flips > c.flips || r.restarts > c.restarts || r.bad > c.bad {
				t.Errorf("LAN %v, %d kbps, antrean %v: %+v, paling banyak %+v", c.lan, c.kbps, buffer, r, c)
			}
			if c.kbps >= 9000 && r.near < 590 {
				t.Errorf("LAN %v, %d kbps, antrean %v: perlakuan LAN hanya %d detik", c.lan, c.kbps, buffer, r.near)
			}
			if c.kbps == 100000 && r.last != AutoLANKbps {
				t.Errorf("LAN %v, jalur lega: %d kbps", c.lan, r.last)
			}
		}
	}
	// Tailscale langsung ke PC yang dekat: upload yang sempit hanya kehilangan paket selama percobaannya, dan yang lega tidak
	// menjadi lebih lambat karenanya
	for _, buffer := range []time.Duration{60 * ms, 200 * ms, 2000 * ms} {
		if r := simSession(simLink{rtt: 9 * ms, kbps: 5000, buffer: buffer}, false, 600); r.bad1 > 2 || r.bad > 8 || r.flips > 1 || r.restarts > 17 || r.last < 3500 {
			t.Errorf("5 Mbps, 9 ms, antrean %v: %+v", buffer, r)
		}
		if r := simSession(simLink{rtt: 9 * ms, kbps: 100000, buffer: buffer}, false, 600); r.to10 == 0 || r.to10 > 24 || r.bad > 0 || r.last != AutoLANKbps {
			t.Errorf("jalur lega, 9 ms, antrean %v: %+v", buffer, r)
		}
	}
}

// Lewat internet: RTT yang naik karena jalurnya menjadi lebih jauh, goyang, atau dibaca dengan jam yang kasar tidak menahan
// bitrate; antrean buatan sesi ini sendiri dijawab sebelum banyak paket hilang. 10 menit, RTT diukur tiap 2 detik.
func TestPathSimRTT(t *testing.T) {
	const ms = time.Millisecond
	from := func(at, extra int) func(int) time.Duration {
		return func(i int) time.Duration {
			if i < at {
				return 0
			}
			return time.Duration(extra) * ms
		}
	}
	jitter := func(mean float64, spikes bool, more func(int) time.Duration) func(int) time.Duration {
		rng, v, left := rand.New(rand.NewSource(7)), make([]time.Duration, 600), 0
		for i := range v {
			ex := rng.ExpFloat64() * mean
			if spikes && left == 0 && rng.Float64() < 0.02 { // satu sampai tiga detik, 75 sampai 225 ms
				left = 1 + rng.Intn(3)
			}
			if left > 0 {
				left--
				ex += 75 + 150*rng.Float64()
			}
			v[i] = time.Duration(ex * float64(ms))
		}
		return func(i int) time.Duration { return v[i] + more(i) }
	}
	none := from(0, 0)
	other := func(i int) time.Duration { // orang lain mengunduh selama 5 menit: antreannya tumbuh dalam 6 detik
		if i < 120 || i >= 420 {
			return 0
		}
		return time.Duration(min(200, (i-119)*33)) * ms
	}
	for _, c := range []struct {
		name           string
		k              simLink
		last           int // paling sedikit, bitrate di akhir
		held, lag, bad int // paling banyak
	}{
		{"jalur memanjang 20 ke 150 ms, Otomatis", simLink{extra: from(120, 130)}, 3900, 40, 0, 0},
		{"jalur memanjang 20 ke 150 ms, Tajam", simLink{extra: from(120, 130), mode: ModeSharp}, 10000, 30, 0, 0},
		{"jalur memanjang sedikit sejak awal, Otomatis", simLink{extra: from(10, 35)}, 3900, 110, 0, 0},
		{"jalur memanjang dan goyang, Otomatis", simLink{extra: jitter(25, false, from(120, 150))}, 3900, 110, 0, 0},
		{"jalur memanjang dan goyang, Tajam", simLink{extra: jitter(25, false, from(120, 150)), mode: ModeSharp}, 9000, 110, 0, 0},
		{"orang lain mengunduh, Otomatis", simLink{extra: other}, 3900, 60, 0, 0},
		{"orang lain mengunduh, Tajam", simLink{extra: other, mode: ModeSharp}, 9000, 60, 0, 0},
		{"goyang, Otomatis", simLink{extra: jitter(20, false, none)}, 3900, 60, 0, 0},
		{"goyang, Tajam", simLink{extra: jitter(20, false, none), mode: ModeSharp}, 10000, 0, 0, 0},
		{"goyang dengan lonjakan, Otomatis", simLink{extra: jitter(15, true, none)}, 3900, 60, 0, 0},
		{"goyang dengan lonjakan, Tajam", simLink{extra: jitter(15, true, none), mode: ModeSharp}, 10000, 0, 0, 0},

		// antrean sendiri: Tajam yang tidak muat, dengan antrean pendek dan panjang, dan Otomatis yang tidak muat
		{"9,8 Mbps, antrean 1 detik, Tajam", simLink{kbps: 9800, buffer: 1000 * ms, mode: ModeSharp}, 8000, 0, 30, 0},
		{"5 Mbps, antrean 0,3 detik, Tajam", simLink{kbps: 5000, buffer: 300 * ms, mode: ModeSharp}, 3000, 600, 60, 25},
		{"5 Mbps, antrean 3 detik, Tajam", simLink{kbps: 5000, buffer: 3000 * ms, mode: ModeSharp}, 3000, 600, 80, 10},
		{"2,5 Mbps, antrean 3 detik, Otomatis", simLink{kbps: 2500, buffer: 3000 * ms}, 1500, 600, 60, 0},
	} {
		c.k.rtt, c.k.stun = 20*ms, true
		if c.k.kbps == 0 {
			c.k.kbps, c.k.buffer = 50000, 300*ms
		}
		if r := simSession(c.k, false, 600); r.last < c.last || r.held > c.held || r.lag > c.lag || r.bad > c.bad {
			t.Errorf("%s: %+v; harusnya berakhir di %d kbps atau lebih, tertahan paling lama %d detik, antrean %d detik, hilang %d detik",
				c.name, r, c.last, c.held, c.lag, c.bad)
		}
	}
	// satu jam video di jalur yang benar-benar sempit dengan antrean panjang: ujiannya makin jarang, dan sisa antrean dari ujian
	// yang gagal tidak mengulang jedanya dari awal
	for kbps, most := range map[int]int{2600: 32, 3500: 40} {
		if r := simSession(simLink{rtt: 25 * ms, kbps: kbps, buffer: 1000 * ms, mode: ModeAuto, stun: true}, false, 3600); r.restarts > most {
			t.Errorf("Otomatis, %d kbps, 1 jam: %+v; encoder direstart paling banyak %d kali", kbps, r, most)
		}
	}
	// kerja kantor di mode Tajam: RTT yang dinaikkan orang lain, sebentar atau berulang, atau jalur yang memanjang, tidak pernah
	// menurunkannya di bawah 7 Mbps dan tidak menahannya sesudah lewat
	for _, c := range []struct {
		name  string
		extra func(int) time.Duration
	}{
		{"orang lain menambah 200 ms selama 20 detik", func(i int) time.Duration { return from(120, 200)(i) - from(140, 200)(i) }},
		{"unduhan 40 detik tiap 4 menit", func(i int) time.Duration {
			if i %= 240; i > 100 && i < 140 {
				return time.Duration(min(200, (i-100)*50)) * ms
			}
			return 0
		}},
		{"seluler, 15% ukuran 50 sampai 300 ms lebih tinggi", func(i int) time.Duration {
			if rng := rand.New(rand.NewSource(int64(i / 2))); rng.Float64() < 0.15 {
				return time.Duration(50+rng.Intn(250)) * ms
			}
			return 0
		}},
		{"bergantian 130 ms lebih jauh tiap menit", func(i int) time.Duration { return time.Duration(i/60%2*130) * ms }},
	} {
		rng := rand.New(rand.NewSource(3))
		work := make([]int, 600)
		for i := range work {
			work[i] = []int{60, 500, 700, 900, 2500, 6000, 20000}[rng.Intn(7)]
		}
		k := simLink{rtt: 20 * ms, kbps: 50000, buffer: 300 * ms, mode: ModeSharp, stun: true, extra: c.extra, want: func(i int) int { return work[i] }}
		if r := simSession(k, false, 600); r.low < 7000 || r.held > 0 || r.last < 9000 {
			t.Errorf("Tajam, kerja kantor, %s: %+v", c.name, r)
		}
	}
	// jam yang maju per 15,6 ms: satu jalur terbaca bergantian di dua angka
	for _, rtt := range []int{3, 8, 12, 20, 30} {
		k := simLink{rtt: time.Duration(rtt) * ms, kbps: 50000, buffer: 300 * ms, tick: 15625 * time.Microsecond, stun: true}
		if r := simSession(k, false, 600); r.last < SmoothKbps*95/100 || r.held > 110 {
			t.Errorf("RTT %d ms dengan jam 15,6 ms: %+v", rtt, r)
		}
	}
}

// Jalur dekat yang bagus dengan gangguan pendek (0,3 sampai 1 detik, 5 sampai 40% hilang) sesekali, selagi layarnya dipakai
// bekerja atau memutar video: begitu 8 Mbps mulai membawa lalu lintas, tidak satu gangguan pun menurunkannya ke bawah 8 Mbps.
func TestNearBursts(t *testing.T) {
	const secs, slots = 900, 5 // laporan penerima datang ±5 kali per detik; "hilang terakhir" = seperlima detik terakhir
	for seed := int64(1); seed <= 300; seed++ {
		rng := rand.New(rand.NewSource(seed))
		lost := make([]float64, secs*slots)
		for at := 40 + rng.ExpFloat64()*60; at < secs-2; at += 2 + rng.ExpFloat64()*60 {
			rate, end := 0.05+rng.Float64()*0.35, at+0.3+rng.Float64()*0.7
			for k := int(at * slots); k < int(end*slots); k++ {
				lost[k] = rate
			}
		}
		video := []int{0, 0, 2500, 3500, 6000, 12000, 100000}[rng.Intn(7)] // 0 = kerja kantor
		p, now := &PathState{}, time.Unix(1000, 0)
		p.Set(CandInfo{"host", "100.101.1.2"}, CandInfo{"prflx", "100.90.1.2"}, testIfaces, 8*time.Millisecond)
		ctl := PathCtl(0, ModeAuto, p, now)
		var win LossWindow
		seq, gone := uint32(1), 0.0
		for i := 0; i < secs; i++ {
			now = now.Add(time.Second)
			want := video
			if want == 0 {
				want = []int{40, 60, 400, 900, 6000, 20000}[rng.Intn(6)]
			}
			sent := min(ctl.Cur, want)
			pkts := float64(sent*1000/8/1200) / slots
			loss := 0.0
			for k := 0; k < slots; k++ {
				loss = lost[i*slots+k]
				gone += pkts * loss
			}
			seq += uint32(pkts * slots)
			smooth := win.Observe(now, seq, int32(gone))
			if ctl.Smooth {
				loss = smooth
			}
			lower := ctl.CanLower(sent, p.Judge.Full)
			if p.Observe(now, 8*time.Millisecond, PathLoss(smooth, sent < RateIdleKbps, false), lower) {
				ctl, win = ctl.Repath(PathCtl(0, ModeAuto, p, now)), LossWindow{}
			}
			was := ctl.Cur
			ctl.Observe(now, 0, sent, loss, p.CtlFull(loss, lower))
			if i > 10 && ctl.Cur < LanMinKbps {
				t.Errorf("benih %d (layar %d kbps): %d menjadi %d kbps di detik %d", seed, video, was, ctl.Cur, i)
				break
			}
		}
	}
}

package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/rtp"
)

// jalankan rateCtl detik demi detik dengan kondisi tetap; kembalikan batas terakhir dan jumlah perubahan
func runRate(c *rateCtl, start time.Time, secs int, remb func(cur int) int, sent func(cur int) int, loss float64) (time.Time, int) {
	t, changes := start, 0
	for i := 0; i < secs; i++ {
		t = t.Add(time.Second)
		if _, ch := c.observe(t, remb(c.cur), sent(c.cur), loss, false); ch {
			changes++
		}
	}
	return t, changes
}

func TestRateCtlStaticScreenNeverDrops(t *testing.T) {
	c := newRateCtl(10000, false, time.Unix(0, 0))
	// layar diam: encoder hanya mengirim 300 kbps, REMB penerima juga rendah (mengikuti yang diterima)
	_, ch := runRate(c, time.Unix(0, 0), 120, func(int) int { return 450 }, func(int) int { return 300 }, 0)
	if ch != 0 || c.cur != 10000 {
		t.Fatalf("layar diam dianggap jaringan buruk: cur=%d perubahan=%d", c.cur, ch)
	}
}

// Layar diam: frame nyaris kosong, paketnya kecil dan sedikit, jadi beberapa paket hilang terbaca belasan persen. Itu
// bukan jaringan padat, jadi bitrate tidak boleh turun; begitu layar ramai lagi, paket hilang kembali dihitung.
func TestRateCtlIdleLossIgnored(t *testing.T) {
	c := newRateCtl(10000, false, time.Unix(0, 0))
	now, ch := runRate(c, time.Unix(0, 0), 60, func(int) int { return 0 }, func(int) int { return 40 }, 0.2)
	if ch != 0 || c.cur != 10000 {
		t.Fatalf("paket hilang saat layar diam menurunkan bitrate: cur=%d perubahan=%d", c.cur, ch)
	}
	if _, ch := runRate(c, now, 10, func(int) int { return 0 }, func(cur int) int { return cur }, 0.2); ch == 0 || c.cur >= 10000 {
		t.Fatalf("paket hilang saat layar ramai diabaikan: cur=%d", c.cur)
	}
}

func TestRateCtlDropsOnSustainedLossThenRecovers(t *testing.T) {
	start := time.Unix(0, 0)
	c := newRateCtl(10000, false, start)
	// satu detik buruk saja tidak cukup
	if _, ch := c.observe(start.Add(7*time.Second), 0, 9000, 0.2, false); ch {
		t.Fatal("turun karena satu detik buruk")
	}
	// jalur 4 Mbps: di atas itu paket hilang 15%
	link := 4000
	now := start.Add(7 * time.Second)
	var changes, over []int // per detik: perubahan, dan detik saat batas di atas kapasitas
	for i := 0; i < 600; i++ {
		now = now.Add(time.Second)
		loss := 0.0
		if c.cur > link {
			loss = 0.15
			over = append(over, i)
		}
		if _, ch := c.observe(now, 0, c.cur, loss, false); ch {
			changes = append(changes, i)
		}
	}
	if c.cur > link || c.cur < link*7/10 {
		t.Fatalf("tidak mengendap tepat di bawah kapasitas jalur: cur=%d", c.cur)
	}
	if len(over) > 60 { // <= 10% waktu dalam keadaan padat
		t.Fatalf("terlalu lama di atas kapasitas: %d detik", len(over))
	}
	if len(changes) > 14 { // tiap perubahan = restart encoder ~0,4 detik
		t.Fatalf("terlalu sering berubah dalam 10 menit: %d kali %v", len(changes), changes)
	}
	low := c.cur
	// jalur membaik: naik bertahap, maksimal sekali tiap rateUpGap, tidak melewati pilihan pengguna
	link = 100000
	_, ch := runRate(c, now, 400, func(int) int { return 0 }, func(cur int) int { return cur }, 0)
	if c.cur != 10000 || ch < 2 || ch > 400/20 {
		t.Fatalf("pemulihan: dari %d ke %d dengan %d perubahan", low, c.cur, ch)
	}
}

func TestRateCtlUsesReceiverEstimate(t *testing.T) {
	start := time.Unix(0, 0)
	c := newRateCtl(10000, false, start)
	// penerima memperkirakan 9 Mbps, lalu mendeteksi antrean dan turun ke 3 Mbps padahal dikirim 8 Mbps
	// (tanpa loss): dianggap padat
	now, _ := runRate(c, start.Add(5*time.Second), 3, func(int) int { return 9000 }, func(int) int { return 8000 }, 0)
	runRate(c, now, 5, func(int) int { return 3000 }, func(int) int { return 8000 }, 0)
	if c.cur > 3000*85/100+1 || c.cur < rateMinKbps {
		t.Fatalf("estimasi penerima diabaikan: cur=%d", c.cur)
	}
}

func TestRateCtlIgnoresLaggingEstimate(t *testing.T) {
	// Layar diam lalu ramai: REMB masih rendah (mengikuti data sewaktu diam) dan naik ~8%/detik seperti di
	// Chrome, padahal jalurnya lega (tanpa paket hilang). Itu bukan jaringan padat; bitrate tidak boleh turun.
	for _, lan := range []bool{false, true} {
		start := time.Unix(0, 0)
		max := bitrateFor(0, lan)
		c := newRateCtl(max, lan, start)
		remb := 600.0
		_, ch := runRate(c, start, 120, func(int) int { remb *= 1.08; return int(remb) }, func(cur int) int { return cur }, 0)
		if ch != 0 || c.cur != max {
			t.Fatalf("lan=%v: estimasi yang belum menyusul dianggap padat: cur=%d perubahan=%d", lan, c.cur, ch)
		}
	}
}

// chromeTrace = perkiraan penerima (REMB) dan kiriman per detik (kbps), n detik berturut-turut.
type chromeTrace []struct{ n, remb, sent int }

// Direkam dari Chrome yang menerima video lewat jalur tiruan, detik demi detik, tanpa satu paket pun yang hilang; detik yang
// angkanya sama digabung.
var chromeFalseDrops = map[string]struct {
	mode  string // perlakuan
	trace chromeTrace
}{
	"Tajam, diam lalu scroll, jalur 20 Mbps": {"tajam", chromeTrace{{14, 15153, 9999}, {1, 15153, 3871}, {14, 15153, 60}, {1, 342, 6356},
		{1, 369, 9999}, {1, 399, 9999}, {1, 432, 9999}, {1, 467, 9999}, {1, 505, 9999}, {1, 546, 9999}, {1, 590, 9999}, {1, 638, 9999},
		{1, 690, 9999}, {1, 746, 9999}, {1, 806, 9999}, {1, 872, 9999}, {1, 942, 9999}}},
	"Tajam, mengetik lalu scroll, jalur 20 Mbps": {"tajam", chromeTrace{{14, 15043, 9999}, {1, 15043, 4086}, {24, 15043, 399}, {1, 763, 6486},
		{1, 825, 9999}, {1, 892, 9999}, {1, 964, 9999}, {1, 1043, 9999}, {1, 1126, 9999}, {1, 1218, 9999}, {1, 1317, 9999}, {1, 1423, 9999},
		{1, 1539, 9999}, {1, 1664, 9999}, {1, 1800, 9999}, {1, 1946, 9999}, {1, 2104, 9999}, {1, 2238, 9999}}},
	"Tajam, tersendat selagi diam lalu ramai": {"tajam", chromeTrace{{12, 15067, 9999}, {1, 15067, 3871}, {7, 15067, 60}, {1, 40, 61}, {3, 41, 60},
		{1, 43, 6356}, {1, 46, 9999}, {1, 50, 9999}, {1, 54, 9999}, {1, 58, 9999}, {1, 63, 9999}, {1, 68, 9999}, {1, 73, 9999}, {1, 79, 9999},
		{1, 86, 10166}, {1, 93, 9666}, {1, 101, 10166}, {1, 109, 9999}}},
	"LAN, tersendat selagi diam lalu ramai": {"lan", chromeTrace{{12, 45341, 30000}, {1, 45341, 11538}, {7, 45341, 60}, {1, 40, 61}, {2, 40, 60},
		{1, 41, 60}, {1, 43, 19023}, {1, 46, 30000}, {1, 50, 30000}, {1, 54, 30000}, {1, 58, 30000}, {1, 63, 30000}, {1, 69, 30000},
		{1, 73, 29500}, {1, 79, 30500}, {1, 86, 30000}, {1, 93, 30000}, {1, 101, 30000}, {1, 108, 30000}}},
	"LAN, diam lalu scroll yang tersendat": {"lan", chromeTrace{{12, 45657, 30000}, {1, 45657, 11538}, {9, 45657, 60}, {1, 900, 19023},
		{1, 977, 30500}, {1, 1056, 30000}, {1, 1144, 30000}, {1, 1220, 30000}, {1, 1322, 30000}, {1, 1431, 30000}, {1, 1552, 30000},
		{1, 1678, 30000}, {1, 1815, 30000}, {1, 1935, 30000}, {1, 2093, 30000}, {1, 2266, 30000}, {1, 2454, 30000}}},
	// perkiraannya sudah rendah lalu jatuh lagi, selagi layar terus berganti antara diam, mengetik, dan scroll
	"Tajam, scroll berjeda, jatuh dua kali": {"tajam", chromeTrace{{14, 15038, 9999}, {7, 15038, 60}, {1, 617, 4035}, {1, 649, 1053}, {1, 661, 5029},
		{1, 706, 60}, {1, 741, 5029}, {1, 777, 60}, {1, 842, 5029}, {1, 870, 2047}, {1, 943, 3042}, {1, 757, 4034}, {1, 807, 9999}, {1, 872, 9999}}},
	"Tajam, mengetik, scroll, diam, scroll": {"tajam", chromeTrace{{14, 3486, 556}, {1, 346, 8342}, {1, 364, 60}, {1, 364, 61}, {1, 388, 7514},
		{1, 414, 632}, {1, 441, 5119}}},
	// naik beberapa detik lalu mendatar jauh di bawah yang dikirim; angkanya disusun menurut satu sesi langsung, bukan rekaman utuh
	"Tajam, naik lalu mendatar, jalur 15 Mbps": {"tajam", chromeTrace{{14, 15052, 9999}, {7, 15052, 60}, {1, 2869, 6500}, {1, 2960, 9999},
		{1, 3040, 9999}, {1, 3090, 9999}, {5, 3107, 9999}}},
	"LAN, mengetik di PC sibuk": {"lan", chromeTrace{{14, 6433, 355}, {1, 294, 355}, {1, 239, 354}, {1, 254, 297}, {1, 269, 355}, {1, 282, 295},
		{1, 197, 296}, {1, 201, 356}, {1, 218, 354}}},
	"Mulus, mengetik lalu scroll, jalur 7 Mbps": {"mulus", chromeTrace{{14, 6052, 3999}, {1, 6052, 1786}, {14, 6052, 399}, {1, 556, 2686},
		{1, 601, 3999}, {1, 650, 3999}, {1, 703, 3999}, {1, 760, 3999}, {1, 821, 3999}, {1, 888, 3999}, {1, 960, 3999}, {1, 1038, 3999},
		{1, 1122, 3999}, {1, 1213, 3999}, {1, 1312, 3999}, {1, 1397, 3999}, {1, 1510, 3999}}},
	"Mulus, tersendat selagi diam lalu ramai": {"mulus", chromeTrace{{12, 6066, 3999}, {1, 6066, 1571}, {7, 6066, 60}, {1, 40, 61}, {3, 40, 60},
		{1, 42, 2556}, {1, 46, 3999}, {1, 49, 3999}, {1, 53, 3999}, {1, 58, 3999}, {1, 62, 3999}, {1, 67, 3999}, {1, 73, 4066}, {1, 79, 3933},
		{1, 84, 3999}, {1, 91, 3999}, {1, 98, 3999}, {1, 107, 3999}}},
}

// chromeCtl = pengatur yang sudah berjalan di batas atasnya.
func chromeCtl(mode string, now time.Time) *rateCtl {
	switch mode {
	case "lan":
		return newRateCtl(autoLANKbps, true, now)
	case "mulus":
		c := newSmoothCtl(smoothKbps, now)
		c.cur = smoothKbps
		return c
	}
	return newRateCtl(autoNetKbps, false, now)
}

// Jaringan bersih, layar diam atau mengetik, lalu ramai: perkiraan penerima yang jatuh di sana tidak menurunkan bitrate.
func TestRateCtlIdleDropIgnored(t *testing.T) {
	for name, x := range chromeFalseDrops {
		now := time.Unix(0, 0)
		c := chromeCtl(x.mode, now)
		sec := 0
		for _, s := range x.trace {
			for i := 0; i < s.n; i++ {
				sec++
				if kbps, ch := c.observe(now.Add(time.Duration(sec)*time.Second), s.remb, s.sent, 0, false); ch {
					t.Errorf("%s: turun ke %d kbps di detik %d", name, kbps, sec)
				}
			}
		}
	}
}

// Jaringan yang benar-benar menyempit selagi layar ramai (rekaman Chrome juga, paket hilangnya sengaja tidak diberikan):
// perkiraannya sendiri sudah cukup, dua detik setelah jatuh, dan bitrate barunya muat di jalur yang baru.
func TestRateCtlNarrowedPath(t *testing.T) {
	for _, x := range []struct {
		mode       string
		remb, sent int
		fall       []int
		link       int
	}{
		{"tajam", 15067, 9999, []int{5350, 2888, 2876, 2888, 2903}, 4000},
		{"lan", 45110, 30000, []int{16314, 9701, 9701, 9686, 9692}, 12000},
		{"mulus", 6024, 3999, []int{2537, 1471, 1388, 1390, 1503}, 2000},
	} {
		now := time.Unix(0, 0)
		c := chromeCtl(x.mode, now)
		now, _ = runRate(c, now, 25, func(int) int { return x.remb }, func(int) int { return x.sent }, 0)
		at := -1
		for i, remb := range x.fall {
			now = now.Add(time.Second)
			if _, ch := c.observe(now, remb, x.sent, 0, false); ch && at < 0 {
				at = i
			}
		}
		if at != 2 || c.cur > x.link {
			t.Errorf("%s menyempit ke %d kbps: turun di detik %d ke %d kbps, harusnya di detik 2 dan muat", x.mode, x.link, at, c.cur)
		}
	}
}

// Jaringan yang menyempit selagi layar diam: perkiraan penerima jatuh sekali saat layar ramai lagi, lalu tertahan di bawah. Itu
// dijawab di detik ketiga dengan nilai perkiraannya, dengan paket yang hilang maupun tanpa (antrean panjang), bukan berangsur
// 30% tiap 6 detik. Tiga urutan pertama direkam dari Chrome.
func TestRateCtlNarrowedWhileIdle(t *testing.T) {
	for _, x := range []struct {
		name, mode string
		from       int
		remb       []int
		loss       []float64
		want       int
	}{
		{"20 ke 4 Mbps, antrean 0,3 detik", "tajam", 15038, []int{890, 890, 920}, []float64{0.75, 0.93, 0.92}, rateMinKbps},
		{"20 ke 4 Mbps, perkiraannya sempat naik", "tajam", 15038, []int{889, 889, 904}, []float64{0.76, 0.93, 0.92}, rateMinKbps},
		{"20 ke 8 Mbps, antrean 2 detik", "tajam", 15038, []int{1458, 1458, 1458}, []float64{0, 0, 0}, rateMinKbps},
		{"LAN ke 12 Mbps", "lan", 45110, []int{2700, 2727, 2754}, []float64{0.6, 0.6, 0.6}, lanMinKbps},
		{"Mulus ke 2 Mbps", "mulus", 6024, []int{400, 404, 408}, []float64{0.5, 0.5, 0.5}, smoothMinKbps},
	} {
		now := time.Unix(0, 0)
		c := chromeCtl(x.mode, now)
		full := c.cur
		now, _ = runRate(c, now, 20, func(int) int { return x.from }, func(int) int { return full }, 0)
		now, _ = runRate(c, now, 8, func(int) int { return x.from }, func(int) int { return 60 }, 0)
		for i, remb := range x.remb {
			now = now.Add(time.Second)
			if _, ch := c.observe(now, remb, full, x.loss[i], false); ch != (i == 2) {
				t.Errorf("%s: detik %d berganti %v ke %d kbps", x.name, i+1, ch, c.cur)
			}
		}
		if c.cur != x.want {
			t.Errorf("%s: %d kbps setelah 3 detik, harusnya %d", x.name, c.cur, x.want)
		}
	}
}

func TestRateCtlLANFloor(t *testing.T) {
	start := time.Unix(0, 0)
	always := func(cur int) int { return cur }
	none := func(int) int { return 0 }
	// LAN yang buruk (mis. Wi-Fi lemah): paket hilang terus berapa pun bitrate-nya
	lan := newRateCtl(autoLANKbps, true, start)
	runRate(lan, start, 300, none, always, 0.2)
	if lan.cur != lanMinKbps {
		t.Fatalf("lewat LAN turun ke %d kbps, harusnya berhenti di %d", lan.cur, lanMinKbps)
	}
	// lewat internet boleh lebih rendah
	inet := newRateCtl(autoNetKbps, false, start)
	runRate(inet, start, 300, none, always, 0.2)
	if inet.cur != rateMinKbps {
		t.Fatalf("lewat internet berhenti di %d kbps, harusnya %d", inet.cur, rateMinKbps)
	}
	// batas atas di bawah lantai LAN (mis. host akses tanpa pengawasan, 6 Mbps): tetap di situ
	low := newRateCtl(6000, true, start)
	runRate(low, start, 300, none, always, 0.2)
	if low.cur != 6000 {
		t.Fatalf("batas 6 Mbps lewat LAN berubah ke %d", low.cur)
	}
}

// uji jalur dekat: Tailscale langsung dengan dan tanpa perlakuan LAN, dan PC di jaringan yang sama
func nearPaths() (vpn, far, lan *pathState) {
	path := func(near bool, l, r string) *pathState {
		p := &pathState{}
		p.set(candInfo{"host", l}, candInfo{"prflx", r}, testIfaces, time.Millisecond)
		p.judge.near = near
		return p
	}
	return path(true, "100.101.1.2", "100.90.1.2"), path(false, "100.101.1.2", "100.90.1.2"), path(true, "192.168.1.5", "192.168.1.9")
}

func noREMB(int) int       { return 0 }
func fullRate(cur int) int { return cur }
func sending(kbps int) func(int) int {
	return func(cur int) int { return min(cur, kbps) }
}

// Perlakuan LAN di jalur langsung yang dekat tapi bukan jaringan yang sama: 8 Mbps hanya percobaan, dan yang langsung gagal
// dibatalkan dalam 2 detik.
func TestNearTrial(t *testing.T) {
	start := time.Unix(1000, 0)
	vpn, far, lan := nearPaths()

	// layar diam semenit dulu tidak membuktikan apa pun
	c := pathCtl(0, modeAuto, far, start).repath(pathCtl(0, modeAuto, vpn, start))
	if c.cur != lanMinKbps || c.max != autoLANKbps || c.smooth {
		t.Fatalf("dekat: mulai dari %+v", c)
	}
	now, _ := runRate(c, start, 60, noREMB, sending(60), 0)
	if now, _ = runRate(c, now, 2, noREMB, fullRate, 0.3); c.cur != smoothStartKbps {
		t.Fatalf("percobaan yang gagal: %d kbps setelah 2 detik, harusnya %d", c.cur, smoothStartKbps)
	}
	// tidak dicoba lagi selama 5 menit, juga bila perlakuannya hilang lalu didapat lagi, dan walau sesudahnya ada penurunan
	// biasa yang lebih pendek ingatannya
	failed := now
	now, _ = runRate(c, now, 45, noREMB, fullRate, 0)
	now, _ = runRate(c, now, 20, noREMB, fullRate, 0.3)
	again := func(at time.Time) int {
		return c.repath(pathCtl(0, modeAuto, far, at)).repath(pathCtl(0, modeAuto, vpn, at)).cur
	}
	if k := again(failed.Add(trialAgain - time.Second)); k >= lanMinKbps {
		t.Errorf("dicoba lagi terlalu cepat: %d kbps", k)
	}
	if k := again(now.Add(rateCeilMax)); k != lanMinKbps {
		t.Errorf("tidak pernah dicoba lagi: %d kbps", k)
	}

	// ternyata di jaringan yang sama: batas bawah 8 Mbps berlaku lagi
	if c = c.repath(pathCtl(0, modeAuto, lan, now)); c.cur != lanMinKbps || c.floor() != lanMinKbps || c.trial != 0 {
		t.Errorf("pindah ke jaringan yang sama: %+v", c)
	}
	// ... dan sebaliknya bitrate-nya tidak berubah, hanya batas bawahnya
	c = pathCtl(0, modeAuto, lan, start)
	if c = c.repath(pathCtl(0, modeAuto, vpn, start)); c.cur != autoLANKbps || c.floor() != rateMinKbps {
		t.Errorf("pindah dari jaringan yang sama: %+v", c)
	}

	// diganti dari menu: mulai dari pilihan itu, tetapi bila langsung kehilangan paket kembali ke yang terbukti
	old := pathCtl(0, modeSmooth, vpn, start)
	c = old.repick(pathCtl(20000, modeSharp, vpn, start))
	if c.cur != 20000 {
		t.Fatalf("pilihan 20 Mbps: mulai dari %d", c.cur)
	}
	if runRate(c, start, 2, noREMB, fullRate, 0.3); c.cur != smoothStartKbps {
		t.Errorf("pilihan 20 Mbps yang tidak muat: %d kbps setelah 2 detik", c.cur)
	}
	if c = old.repick(pathCtl(0, modeSharp, lan, start)); c.trial != 0 || c.cur != autoLANKbps {
		t.Errorf("di jaringan yang sama pilihan menu bukan percobaan: %+v", c)
	}
	// ... juga bila 8 Mbps yang ditinggalkannya sendiri belum terbukti
	c = pathCtl(0, modeAuto, far, start).repath(pathCtl(0, modeAuto, vpn, start))
	c = c.repick(pathCtl(20000, modeAuto, vpn, start))
	if runRate(c, start, 2, noREMB, fullRate, 0.3); c.cur != smoothStartKbps {
		t.Errorf("dua percobaan berturut-turut yang tidak muat: %d kbps, harusnya kembali ke %d", c.cur, smoothStartKbps)
	}
}

// Percobaan yang sudah membawa lalu lintas: satu gangguan pendek, berapa pun kiriman layarnya, tidak menurunkan bitrate. Yang
// tetap padat dijawab: ke yang terbukti, atau sampai batas bawah biasa.
func TestNearTrialCarried(t *testing.T) {
	start := time.Unix(1000, 0)
	vpn, far, _ := nearPaths()
	begin := func() *rateCtl { return pathCtl(0, modeAuto, far, start).repath(pathCtl(0, modeAuto, vpn, start)) }

	for _, x := range []struct {
		clean, kbps int
		loss        float64
	}{{1800, 6000, 0.10}, {1800, 3000, 0.10}, {300, 400, 0.06}, {600, 12000, 0.17}, {trialNew, 3500, 0.17}} {
		c := begin()
		now, _ := runRate(c, start, x.clean, noREMB, sending(x.kbps), 0)
		was := c.cur
		if runRate(c, now, 2, noREMB, sending(x.kbps), x.loss); c.cur != was || was < lanMinKbps {
			t.Errorf("%d kbps bersih %d detik, lalu dua pengukuran hilang %.0f%%: %d menjadi %d kbps", x.kbps, x.clean, x.loss*100, was, c.cur)
		}
	}

	// video 3 Mbps bersih, lalu layar penuh yang tidak muat: kembali ke 3 Mbps yang terbukti, bukan ke awal
	c := begin()
	now, _ := runRate(c, start, 60, noREMB, sending(3000), 0)
	if runRate(c, now, 3, noREMB, fullRate, 0.4); c.cur != 3000 {
		t.Errorf("tidak muat di atas yang terbukti: %d kbps setelah 3 detik, harusnya 3000", c.cur)
	}

	// kenaikan di atas 8 Mbps yang gagal dilepas setingkat demi setingkat: 8 Mbps sendiri belum tentu salah
	c = begin()
	if now, _ = runRate(c, start, 300, noREMB, sending(6500), 0); c.cur != 12500 {
		t.Fatalf("video 6,5 Mbps selama 5 menit: %d kbps", c.cur)
	}
	for _, want := range []int{10000, lanMinKbps, 6500} {
		if now, _ = runRate(c, now, 3, noREMB, fullRate, 0.3); c.cur != want {
			t.Errorf("kenaikan yang gagal: %d kbps, harusnya %d", c.cur, want)
		}
	}

	// 8 Mbps yang terbukti baru dilepas bila tetap padat 6 detik, lalu boleh turun sampai batas bawah biasa
	c = begin()
	now, _ = runRate(c, start, trialSecs, noREMB, fullRate, 0)
	if now, _ = runRate(c, now, 6, noREMB, fullRate, 0.3); c.cur != lanMinKbps {
		t.Errorf("8 Mbps yang terbukti dilepas terlalu cepat: %d kbps", c.cur)
	}
	if now, _ = runRate(c, now, 1, noREMB, fullRate, 0.3); c.cur != lanMinKbps*7/10 {
		t.Errorf("tetap padat 6 detik: %d kbps, harusnya %d", c.cur, lanMinKbps*7/10)
	}
	if runRate(c, now, 60, noREMB, fullRate, 0.3); c.cur != rateMinKbps {
		t.Errorf("batas bawah di jalur dekat: %d kbps, harusnya %d", c.cur, rateMinKbps)
	}
}

// RTT yang naik di jalur dekat. Percobaan yang baru dibatalkan hanya oleh antrean buatan sesi ini sendiri, yang tumbuh jauh di
// atas 100 ms; naik sedikit selama beberapa detik (Wi-Fi yang ramai, orang lain menonton video) bukan alasan, karena sekali
// dibatalkan gambarnya bisa tertahan rendah bermenit-menit. RTT yang tetap tinggi berarti jalurnya tidak lagi dekat: perlakuannya
// berhenti sesudah 10 detik, dan bitrate-nya tidak dijatuhkan.
func TestNearTrialRTT(t *testing.T) {
	start := time.Unix(1000, 0)
	for _, x := range []struct {
		name       string
		clean      int // detik bersih sebelumnya
		rtt        time.Duration
		secs       int // RTT setinggi itu selama ini, lalu kembali 5 ms
		kbps       int
		stopsAfter int // detik perlakuan LAN berhenti; 0 = tidak
	}{
		{"percobaan baru, antrean sendiri", 0, 300 * time.Millisecond, 14, smoothStartKbps, 0},
		{"percobaan baru, RTT naik sebentar", 0, 60 * time.Millisecond, 4, lanMinKbps, 0},
		{"percobaan baru, RTT tetap naik", 0, 60 * time.Millisecond, 20, lanMinKbps, 11},
		{"sudah membawa lalu lintas, RTT tetap naik", 60, 60 * time.Millisecond, 20, lanMinKbps, 11},
	} {
		vpn, far, _ := nearPaths()
		c := pathCtl(0, modeAuto, far, start).repath(pathCtl(0, modeAuto, vpn, start))
		now, _ := runRate(c, start, x.clean, noREMB, sending(6000), 0)
		c.cur, c.lastChange = lanMinKbps, now // tanpa kenaikan sesudahnya
		c.rearm()
		stopped := 0
		for i := 1; i <= 20 && stopped == 0 && c.cur >= lanMinKbps; i++ {
			now = now.Add(time.Second)
			rtt := 5 * time.Millisecond
			if i <= x.secs {
				rtt = x.rtt
			}
			sent := min(c.cur, 7000)
			lower := c.canLower(sent, vpn.judge.full)
			if vpn.observe(now, rtt, 0, lower) {
				stopped = i
			}
			c.observe(now, 0, sent, 0, vpn.ctlFull(0, lower))
		}
		if c.cur < min(x.kbps, lanMinKbps) || x.kbps < lanMinKbps && c.cur != x.kbps || stopped != x.stopsAfter {
			t.Errorf("%s: %d kbps (harusnya %d), perlakuan berhenti di detik %d (harusnya %d)", x.name, c.cur, x.kbps, stopped, x.stopsAfter)
		}
	}
}

// Batas yang ditinggalkan perlakuan internet membuat percobaan 8 Mbps ditunda, tetapi bukan bukti bahwa jalurnya sempit: yang
// menandainya sempit hanya percobaan yang gagal.
func TestNearAfterInternetCeiling(t *testing.T) {
	start := time.Unix(1000, 0)
	vpn, far, _ := nearPaths()
	c := pathCtl(0, modeAuto, far, start)
	now, _ := runRate(c, start, 5, noREMB, fullRate, 0)
	now, _ = runRate(c, now, 10, noREMB, fullRate, 0.2)
	if c.ceil == 0 {
		t.Fatal("perlakuan internet tidak meninggalkan batas")
	}
	was := c.cur
	c = c.repath(pathCtl(0, modeAuto, vpn, now))
	if c.cur >= lanMinKbps || c.cur < was || c.narrow {
		t.Errorf("sesudah pindah ke perlakuan LAN: %d kbps (tadinya %d), dianggap sempit %v", c.cur, was, c.narrow)
	}
}

func TestBitrateChoice(t *testing.T) {
	if bitrateFor(0, true) != autoLANKbps || bitrateFor(0, false) != autoNetKbps || bitrateFor(50000, true) != 50000 || bitrateFor(50000, false) != 50000 {
		t.Fatal("bitrateFor salah")
	}
	for k, want := range map[int]bool{0: true, 1000: true, 2000: true, 8000: true, 30000: true, 100000: true, 500000: true, 999: false, 500001: false, -1: false} {
		if validBitrate(k) != want {
			t.Errorf("validBitrate(%d) = %v", k, !want)
		}
	}
	type m = map[string]bool
	type c = map[string]int
	cases := []struct {
		chosen int
		lan    m
		caps   c
		want   int
	}{
		{0, nil, nil, autoNetKbps},                      // baru tersambung, jalur belum diketahui
		{0, m{"a": true}, nil, autoLANKbps},             // satu penonton lewat LAN
		{0, m{"a": true}, c{"a": 220000}, 220000},       // sudah naik, juga selagi penonton kedua masih menyambung
		{0, m{"a": true, "b": false}, nil, autoNetKbps}, // satu lewat internet: encoder bersama ikut yang kecil
		{0, m{"a": true}, c{"a": 12000}, 12000},         // LAN padat
		{50000, m{"a": true, "b": false}, nil, 50000},   // pilihan pengguna berlaku di semua jalur
		{50000, m{"a": true}, c{"a": 20000}, 20000},     // ... kecuali dibatasi kondisi jaringan
		{8000, m{"a": true}, c{"a": 0}, 8000},           // batas 0 = tidak ada
	}
	for _, x := range cases {
		if got := encoderKbps(x.chosen, x.lan, x.caps); got != x.want {
			t.Errorf("encoderKbps(%d, %v, %v) = %d, harusnya %d", x.chosen, x.lan, x.caps, got, x.want)
		}
	}
}

func TestRTPExtensions(t *testing.T) {
	st := map[uint32]*streamCtl{8: {}, 9: {}}
	st[8].setDelay(0, playoutNetDelay)
	f := rtpExtFactory{stream: func(s uint32) *streamCtl { return st[s] }}
	it, _ := f.NewInterceptor("")
	var got []*rtp.Header
	sink := interceptor.RTPWriterFunc(func(h *rtp.Header, _ []byte, _ interceptor.Attributes) (int, error) {
		c := h.Clone()
		got = append(got, &c)
		return 0, nil
	})
	exts := []interceptor.RTPHeaderExtension{{URI: playoutDelayURI, ID: 3}, {URI: absSendTimeURI, ID: 4}}
	for _, ssrc := range []uint32{7, 8} {
		w := it.BindLocalStream(&interceptor.StreamInfo{SSRC: ssrc, MimeType: "video/H264", RTPHeaderExtensions: exts}, sink)
		w.Write(&rtp.Header{SSRC: ssrc}, nil, nil)
	}
	if len(got) != 2 {
		t.Fatal("paket tidak diteruskan")
	}
	for i, want := range []uint16{0, playoutNetDelay} {
		var pd rtp.PlayoutDelayExtension
		if err := pd.Unmarshal(got[i].GetExtension(3)); err != nil || pd.MinDelay != 0 || pd.MaxDelay != want {
			t.Fatalf("playout-delay paket %d: %+v %v", i, pd, err)
		}
		if len(got[i].GetExtension(4)) != 3 {
			t.Fatalf("abs-send-time paket %d tidak ada", i)
		}
	}
	// audio tidak disentuh
	w := it.BindLocalStream(&interceptor.StreamInfo{SSRC: 9, MimeType: "audio/opus", RTPHeaderExtensions: exts}, sink)
	w.Write(&rtp.Header{SSRC: 9}, nil, nil)
	if got[2].GetExtension(3) != nil {
		t.Fatal("ekstensi video ditempel ke audio")
	}
}

// FPS encoder bersama = pilihan pengguna, lewat jalur apa pun; hanya mode Mulus yang menurunkannya ke 30, dan di mode Otomatis PC yang tidak
// sanggup.
func TestSharedFPS(t *testing.T) {
	for _, x := range []struct {
		name, mode   string
		chosen, want int
		why          string
		pc           int // batas dari PC itu sendiri
	}{
		{"Otomatis", modeAuto, 60, 60, "", 0},
		{"Otomatis", modeAuto, 120, 120, "", 0},
		{"Mulus", modeSmooth, 60, 30, "mode", 0},
		{"Mulus, pilihan di bawah 30", modeSmooth, 24, 24, "", 0},
		{"Tajam", modeSharp, 144, 144, "", 0},
		{"PC sanggup 90 dari 120", modeAuto, 120, 90, "cpu", 90},
		{"PC lambat", modeAuto, 60, 30, "cpu", 30},
		{"PC lambat, mode Tajam", modeSharp, 60, 60, "", 30},
		{"PC lambat, mode Mulus", modeSmooth, 60, 30, "mode", 30},
	} {
		if got := sharedFPS(x.mode, x.chosen, x.pc); got != x.want {
			t.Errorf("%s (pilihan %d): %d fps, harusnya %d", x.name, x.chosen, got, x.want)
		}
		if got := fpsWhy(x.mode, x.chosen, x.pc); got != x.why {
			t.Errorf("%s (pilihan %d): alasan %q, harusnya %q", x.name, x.chosen, got, x.why)
		}
	}
}

// Penonton datang dan pergi di mode Otomatis: FPS-nya tetap pilihan pengguna, juga selama ada yang lewat relay, batas bitrate perlakuan
// internet tidak berubah, dan encoder direstart hanya bila yang dipakainya memang berubah.
func TestSharedSettings(t *testing.T) {
	for _, fps := range []int{60, 120} {
		lan, caps := map[string]bool{}, map[string]int{}
		pick := VideoSettings{FPS: fps, MaxWidth: 1920}
		run := sharedSettings(pick, lan, caps, 0)
		step := func(name string, wantFPS, wantKbps int, mode string, restart bool) {
			t.Helper()
			e := sharedSettings(pick, lan, caps, 0)
			if e.FPS != wantFPS || e.BitrateKbps != wantKbps || e.Mode != mode || e.MaxWidth != 1920 {
				t.Errorf("pilihan %d, %s: %+v, harusnya %d fps, %d kbps, perlakuan %q", fps, name, e, wantFPS, wantKbps, mode)
			}
			if got := (videoSource{}).stale(run, e); got != restart {
				t.Errorf("pilihan %d, %s: restart %v, harusnya %v", fps, name, got, restart)
			}
			run = e
		}
		step("jalur belum diketahui", fps, smoothKbps, modeSmooth, false)
		lan["a"], caps["a"] = false, smoothStartKbps
		step("a langsung", fps, smoothStartKbps, modeSmooth, true)
		caps["a"] = 2500
		step("jaringan a bersih, bitrate naik", fps, 2500, modeSmooth, true)
		caps["a"] = smoothMinKbps
		step("jaringan a padat, bitrate turun", fps, smoothMinKbps, modeSmooth, true)
		step("tidak ada yang berubah", fps, smoothMinKbps, modeSmooth, false)
		step("b masuk, jalurnya belum diketahui", fps, smoothMinKbps, modeSmooth, false)
		lan["b"], caps["b"] = false, relayStart
		step("b lewat relay", fps, smoothMinKbps, modeSmooth, false)
		delete(lan, "b")
		delete(caps, "b")
		step("b keluar", fps, smoothMinKbps, modeSmooth, false)
		lan["a"], caps["a"] = true, autoLANKbps
		step("a secepat LAN", fps, autoLANKbps, modeSharp, true)
	}
}

// Sifat encoder di perlakuan Mulus tetap sama dalam detik di FPS berapa pun: penajam sepertiga detik dan satu frame per detik
// saat layar diam. Ukuran VBV-nya juga tidak mengecil saat FPS naik; mode Tajam tidak berubah.
func TestSmoothEncoderPerFPS(t *testing.T) {
	for fps, tail := range map[int]int{30: 10, 60: 20, 90: 30, 120: 40, 144: 48} {
		f := idleFilter(fps, tailFrames(VideoSettings{FPS: fps, BitrateKbps: smoothStartKbps}))
		for _, want := range []string{fmt.Sprintf("negate=enable='eq(n,0)',tmix=frames=%d[", tail), fmt.Sprintf("mpdecimate=max=%d:", fps-1), "crop=iw:ih-56:0:0"} {
			if !strings.Contains(f, want) {
				t.Errorf("%d fps: saringan tidak memuat %q: %s", fps, want, f)
			}
		}
		if got := vbvKbit(smoothStartKbps, fps, true); got != 266 {
			t.Errorf("%d fps: VBV perlakuan Mulus %d kbit, harusnya 266", fps, got)
		}
	}
	for spares, want := range map[int]int{0: 533, 25: 426, 100: 266, 900: 83} { // paling kecil 1,25 frame
		if got := (VideoSettings{BitrateKbps: 4000, FPS: 60, Mode: modeSmooth, Spares: spares}).vbv(); got != want {
			t.Errorf("VBV dengan cadangan %d%%: %d kbit, harusnya %d", spares, got, want)
		}
	}
	if a, b := vbvKbit(9000, 30, false), vbvKbit(9000, 120, false); a != 600 || b != 300 {
		t.Errorf("VBV mode Tajam berubah: %d, %d", a, b)
	}
}

// Perlakuan: Otomatis = Mulus lewat internet, Tajam lewat LAN; encoder bersama ikut Mulus bila ada satu penonton internet.
func TestSmoothMode(t *testing.T) {
	type m = map[string]bool
	for _, x := range []struct {
		mode string
		lan  m
		want bool
	}{
		{modeAuto, m{"a": false}, true}, {modeAuto, m{"a": true}, false}, {modeAuto, m{"a": true, "b": false}, true},
		{modeAuto, nil, true}, {modeSmooth, m{"a": true}, true},
		{modeSharp, m{"a": false}, false}, {modeSharp, nil, false},
	} {
		if got := smoothShared(x.mode, x.lan); got != x.want {
			t.Errorf("smoothShared(%q, %v) = %v", x.mode, x.lan, got)
		}
	}
	if sessionMax(0, false, true) != smoothKbps || sessionMax(8000, false, true) != 8000 || sessionMax(0, true, false) != autoLANKbps {
		t.Fatal("sessionMax salah")
	}
	if validMode("x") || !validMode("") || !validMode(modeSmooth) || !validMode(modeSharp) {
		t.Fatal("validMode salah")
	}
}

// Jaringan yang kehilangan 6% paket berapa pun bitrate-nya: turun sekali ke lantai, lalu tenang (tiap perubahan =
// restart encoder). Jaringan bersih: naik bertahap sampai batasnya.
func TestSmoothCtl(t *testing.T) {
	start := time.Unix(0, 0)
	full := func(cur int) int { return cur }
	none := func(int) int { return 0 }
	c := newSmoothCtl(smoothKbps, start)
	if c.cur != smoothStartKbps {
		t.Fatalf("mulai dari %d", c.cur)
	}
	if _, ch := runRate(c, start, 600, none, full, 0.06); c.cur != smoothMinKbps || ch != 1 {
		t.Fatalf("paket hilang acak: %d kbps dengan %d perubahan", c.cur, ch)
	}
	c = newSmoothCtl(smoothKbps, start)
	if _, ch := runRate(c, start, 300, none, full, 0.004); c.cur < smoothKbps*95/100 || ch > 6 {
		t.Fatalf("jaringan bersih: %d kbps dengan %d perubahan", c.cur, ch)
	}
	if c := newSmoothCtl(1000, start); c.cur != 1000 || c.floor() != 1000 {
		t.Fatalf("pilihan 1 Mbps: cur %d lantai %d", c.cur, c.floor())
	}
}

// Paket hilang dihitung dari selisih kumulatif beberapa detik: laporan yang goyang dan terkoreksi tidak mengganggu.
func TestLossWindow(t *testing.T) {
	var l lossWindow
	now := time.Unix(50, 0)
	if l.observe(now, 0, 0) != 0 {
		t.Fatal("belum ada laporan harus 0")
	}
	var f float64
	for i := 1; i <= 20; i++ {
		late := int32(0)
		if i%2 == 1 {
			late = 10 // belum datang saat laporan ini dibuat
		}
		f = l.observe(now.Add(time.Duration(i)*time.Second), uint32(5000+i*200), int32(i*12)+late)
	}
	if f < 0.045 || f > 0.075 {
		t.Fatalf("6%% hilang terbaca %.3f", f)
	}
	for i := 21; i <= 30; i++ { // bersih, dengan salinan: kumulatifnya boleh turun sedikit
		f = l.observe(now.Add(time.Duration(i)*time.Second), uint32(5000+i*200), 238)
	}
	if f != 0 || len(l.at) > 8 {
		t.Fatalf("setelah bersih %.3f, %d laporan disimpan", f, len(l.at))
	}
}

func TestDelayCtl(t *testing.T) {
	var d delayCtl
	now := time.Unix(0, 0)
	if mn, mx := d.observe(now, 0, 50*time.Millisecond); mn != delayBase || mx < playoutNetDelay {
		t.Fatalf("jalur bersih: %d..%d", mn, mx)
	}
	mn, mx := d.observe(now.Add(time.Second), 0.05, 50*time.Millisecond) // 50*1,5+30 = 105 ms
	if mn != 10 || mx <= mn {
		t.Fatalf("paket hilang, RTT 50 ms: %d..%d", mn, mx)
	}
	if mn, _ := d.observe(now.Add(2*time.Second), 0.05, 900*time.Millisecond); mn != delayMax {
		t.Fatalf("RTT besar: %d", mn)
	}
	var d2 delayCtl
	d2.observe(now, 0.05, 50*time.Millisecond)
	for i := 1; i < 19; i++ {
		if mn, _ := d2.observe(now.Add(time.Duration(i)*time.Second), 0, 50*time.Millisecond); mn != 10 {
			t.Fatalf("buffer mengecil terlalu cepat di detik %d: %d", i, mn)
		}
	}
	if mn, _ := d2.observe(now.Add(25*time.Second), 0, 50*time.Millisecond); mn != delayBase {
		t.Fatalf("buffer tidak mengecil setelah bersih: %d", mn)
	}
}

// Paket ganda: menyala bila paket terus hilang, mati (dan lama tidak dicoba) bila ternyata jalurnya penuh, dan dicoba
// dimatikan sesekali untuk melihat apakah jalurnya sudah bersih.
func TestDupCtl(t *testing.T) {
	start := time.Unix(1000, 0)
	run := func(c *dupCtl, from, n int, loss func(on bool) float64) (onSecs, flips int) {
		for i := from; i < from+n; i++ {
			was := c.on
			c.observe(start.Add(time.Duration(i)*time.Second), loss(c.on), 50*time.Millisecond, smoothMinKbps)
			if c.on {
				onSecs++
			}
			if c.on != was {
				flips++
			}
		}
		return
	}
	var c dupCtl
	if on, _ := run(&c, 0, 300, func(bool) float64 { return 0.01 }); on != 0 {
		t.Fatal("menyala di jalur bersih")
	}
	c = dupCtl{}
	if on, fl := run(&c, 0, 600, func(on bool) float64 { // hilang acak 6%: dengan salinan tinggal 0,4%
		if on {
			return 0.004
		}
		return 0.06
	}); on < 560 || fl > 8 {
		t.Fatalf("hilang acak: menyala %d dari 600 detik, %d kali berganti", on, fl)
	}
	c = dupCtl{}
	if on, _ := run(&c, 0, 290, func(on bool) float64 { // jalur penuh: salinan membuatnya lebih parah
		if on {
			return 0.3
		}
		return 0.05
	}); on > 5 {
		t.Fatalf("jalur penuh: salinan menyala %d detik", on)
	}
	c = dupCtl{}
	for i := 0; i < 20; i++ { // antrean menumpuk (RTT melonjak) walau paket belum hilang
		rtt := 50 * time.Millisecond
		if c.on {
			rtt = 400 * time.Millisecond
		}
		c.observe(start.Add(time.Duration(i)*time.Second), map[bool]float64{true: 0, false: 0.05}[c.on], rtt, smoothMinKbps)
	}
	if c.on || c.notUntil.IsZero() {
		t.Fatal("salinan tetap menyala walau antrean menumpuk")
	}
	c = dupCtl{}
	for i := 0; i < 20; i++ {
		if c.observe(start.Add(time.Duration(i)*time.Second), 0.1, 50*time.Millisecond, smoothKbps) {
			t.Fatal("bitrate masih bisa turun, salinan belum boleh menyala")
		}
	}
}

// Salinan persis sama dengan aslinya (nomor urut, ekstensi, isi), hanya untuk aliran utama dan hanya saat menyala.
func TestDupSender(t *testing.T) {
	sc := &streamCtl{}
	it, _ := dupFactory{stream: func(s uint32) *streamCtl { return sc }}.NewInterceptor("")
	type pkt struct {
		h rtp.Header
		p string
	}
	got := make(chan pkt, 20)
	w := it.BindLocalStream(&interceptor.StreamInfo{SSRC: 7}, interceptor.RTPWriterFunc(func(h *rtp.Header, p []byte, _ interceptor.Attributes) (int, error) {
		got <- pkt{h.Clone(), string(p)}
		return 0, nil
	}))
	buf := []byte("satu")
	w.Write(&rtp.Header{SSRC: 7, SequenceNumber: 1}, buf, nil)
	sc.dup.Store(true)
	h := &rtp.Header{SSRC: 7, SequenceNumber: 2}
	h.SetExtension(3, []byte{1, 2, 3})
	copy(buf, "dua!")
	w.Write(h, buf, nil)
	copy(buf, "xxxx") // penyangga dipakai ulang pengirim
	h.SequenceNumber = 99
	w.Write(&rtp.Header{SSRC: 8, SequenceNumber: 3}, []byte("ulang"), nil) // RTX
	var all []pkt
	for len(all) < 4 {
		select {
		case p := <-got:
			all = append(all, p)
		case <-time.After(10 * time.Second):
			t.Fatalf("paket yang keluar baru %+v", all)
		}
	}
	time.Sleep(dupGap * 2) // salinan yang tidak semestinya
	select {
	case p := <-got:
		t.Fatalf("paket kelima: %+v", p)
	default:
	}
	if len(all) != 4 || all[0].p != "satu" || all[2].p != "ulang" {
		t.Fatalf("paket yang keluar: %+v", all)
	}
	if d := all[3]; d.h.SequenceNumber != 2 || d.p != "dua!" || string(d.h.GetExtension(3)) != "\x01\x02\x03" {
		t.Fatalf("salinan berbeda dari aslinya: %+v", d)
	}
}

func TestRTTGuard(t *testing.T) {
	// feed memberi n detik RTT dan kiriman yang sama; mengembalikan hasil detik terakhir, dan pernah tidaknya moved
	feed := func(g *rttGuard, n, rtt, sent int, loss float64) (out float64, full, moved bool) {
		for i := 0; i < n; i++ {
			var m bool
			out, full, m = g.observe(time.Duration(rtt)*time.Millisecond, sent, loss)
			moved = moved || m
		}
		return out, full, moved
	}
	const ms = time.Millisecond
	var g rttGuard
	for _, x := range []struct {
		name         string
		n, rtt, sent int
		loss, want   float64
		full         bool
	}{
		{"belum terukur", 1, 0, 2000, 0, 0, false},
		{"patokan", 5, 50, 2000, 0, 0, false},
		{"jitter", 30, 80, 2000, 0.01, 0.01, false},
		{"satu ukuran yang tinggi", 2, 300, 2000, 0, 0, false},
		{"kembali", 2, 52, 2000, 0, 0, false},
		{"naik dan bertahan", 7, 90, 2000, 0, 0, false},
		{"... menahan kenaikan", 1, 90, 2000, 0, 0.03, false},
		{"... tidak menutupi paket yang hilang", 1, 90, 2000, 0.05, 0.05, false},
		{"kembali lagi", 1, 52, 2000, 0, 0, false},
		{"melonjak", 2, 300, 2000, 0, 0, false},
		{"... dan bertahan", 1, 300, 2000, 0, 0.03, true},
	} {
		if got, full, moved := feed(&g, x.n, x.rtt, x.sent, x.loss); got != x.want || full != x.full || moved {
			t.Errorf("%s: %v penuh %v (jalur dianggap berpindah %v), harusnya %v penuh %v", x.name, got, full, moved, x.want, x.full)
		}
	}

	// jalur yang memanjang: bitrate diturunkan sekali, RTT-nya tetap di tempat, jadi itulah patokan yang baru
	g = rttGuard{}
	feed(&g, 30, 20, 4000, 0)
	feed(&g, 4, 150, 4000, 0)
	if got, full, moved := feed(&g, 6, 150, 2800, 0); !moved || full || got != 0 || g.base != 150*ms {
		t.Errorf("jalur memanjang: %v, berpindah %v, patokan %v", got, moved, g.base)
	}
	// ... dan kembali pendek
	if feed(&g, 1, 25, 2800, 0); g.base != 20*ms || g.prior != 0 {
		t.Errorf("jalur kembali pendek: patokan %v, yang lama %v", g.base, g.prior)
	}

	// antrean sendiri: tumbuh, lalu diam karena kirimannya pas selebar jalurnya. Itu bukan patokan baru.
	g = rttGuard{}
	feed(&g, 30, 20, 4000, 0)
	for rtt := 50; rtt <= 400; rtt += 50 {
		feed(&g, 1, rtt, 4000, 0)
	}
	if _, full, moved := feed(&g, 12, 400, 2800, 0); moved || !full || g.base != 20*ms {
		t.Errorf("antrean yang diam di tempat: penuh %v, berpindah %v, patokan %v", full, moved, g.base)
	}
	// ... dan selagi surut, penurunan yang barusan sedang bekerja: tidak dituduh penuh lagi
	for rtt := 350; rtt >= 150; rtt -= 50 {
		if out, full, _ := feed(&g, 1, rtt, 2000, 0); full && rtt < 350 || out < 0.03 {
			t.Errorf("antrean surut ke %d ms: penuh %v, kenaikan ditahan %v", rtt, full, out >= 0.03)
		}
	}
	if _, _, moved := feed(&g, 1, 25, 2000, 0); moved {
		t.Error("antrean yang surut karena kirimannya berkurang dianggap milik orang lain")
	}

	// antrean orang lain: tidak ikut turun waktu kirimannya berkurang, lalu pergi sendiri
	g = rttGuard{}
	feed(&g, 30, 20, 4000, 0)
	for rtt := 50; rtt <= 250; rtt += 50 {
		feed(&g, 1, rtt, 4000, 0)
	}
	if feed(&g, rttOthers+1, 250, 2800, 0); g.base != 20*ms {
		t.Errorf("antrean orang lain langsung menjadi patokan: %v", g.base)
	}
	if _, _, moved := feed(&g, 1, 25, 2800, 0); !moved {
		t.Error("antrean orang lain yang pergi sendiri tetap disalahkan pada sesi ini")
	}

	// antrean kecil yang berdiri bermenit-menit: sesudah semenit boleh diuji, dan begitu kiriman yang lebih besar menumbuhkannya,
	// atau paketnya hilang, patokan yang lama berlaku lagi
	for _, x := range []struct {
		name string
		rtt  int
		loss float64
	}{{"tumbuh", 300, 0}, {"paket hilang", 100, 0.1}} {
		g = rttGuard{}
		feed(&g, 30, 20, 2000, 0)
		if _, _, moved := feed(&g, rttForget, 100, 2000, 0); !moved || g.prior != 20*ms {
			t.Errorf("tertahan semenit: berpindah %v, patokan lama %v", moved, g.prior)
		}
		if feed(&g, 3, x.rtt, 2500, x.loss); g.base != 20*ms {
			t.Errorf("antrean sendiri (%s) menjadi patokan: %v", x.name, g.base)
		}
	}
	// ... dan kiriman yang lebih besar tanpa RTT ikut naik mengesahkannya
	g = rttGuard{}
	feed(&g, 30, 20, 2000, 0)
	feed(&g, rttForget, 100, 2000, 0)
	if feed(&g, rttSettled, 105, 2500, 0); g.base != 100*ms || g.prior != 0 {
		t.Errorf("jalur yang terbukti lebih jauh: patokan %v, yang lama %v", g.base, g.prior)
	}
}

// Dugaan padat dari RTT saja (full): bitrate turun, tetapi bukan ke perkiraan penerima yang baru jatuh lalu naik lagi, dan
// batasnya dilepas bila ternyata bukan antrean sesi ini. Yang dibuat oleh paket yang hilang tetap diingat, juga yang persis 5%.
func TestRTTGuess(t *testing.T) {
	for _, x := range []struct {
		loss      float64
		full      bool
		cur, ceil int
	}{{0, true, 7000, 0}, {rateLossBad, false, 2000, 10000}, {0.1, true, 2000, 10000}} {
		now := time.Unix(0, 0)
		c := newRateCtl(autoNetKbps, false, now)
		now, _ = runRate(c, now, 30, func(int) int { return 15000 }, fullRate, 0)
		for i, remb := 0, 760; i < 3; i, remb = i+1, remb*108/100 {
			now = now.Add(time.Second)
			c.observe(now, remb, c.cur, x.loss, x.full)
		}
		if c.cur != x.cur {
			t.Errorf("hilang %v, penuh %v: %d kbps, harusnya %d", x.loss, x.full, c.cur, x.cur)
		}
		if c.pathMoved(); c.ceil != x.ceil {
			t.Errorf("hilang %v, penuh %v: batas %d sesudah ternyata bukan antrean sesi ini, harusnya %d", x.loss, x.full, c.ceil, x.ceil)
		}
	}
}

// Mode Tajam lewat internet: RTT yang naik selagi mengetik, atau yang terus tinggi tanpa paket hilang, menurunkan bitrate satu
// langkah dari batasnya, dan begitu ternyata bukan antrean sesi ini bitrate-nya langsung kembali. Paket yang hilang tetap dijawab
// sampai batas bawah.
func TestSharpGuess(t *testing.T) {
	start := time.Unix(0, 0)
	c := newRateCtl(autoNetKbps, false, start)
	now := start
	run := func(secs, sent int, loss float64, full bool) {
		for i := 0; i < secs; i++ {
			now = now.Add(time.Second)
			c.observe(now, 0, min(sent, c.cur), loss, full)
		}
	}
	run(30, 700, 0, false)
	if run(60, 2500, 0, true); c.cur != 7000 {
		t.Fatalf("RTT tinggi selama semenit tanpa paket hilang: %d kbps, harusnya 7000", c.cur)
	}
	c.pathMoved()
	if run(1, 700, 0, false); c.cur != autoNetKbps {
		t.Errorf("ternyata bukan antrean sesi ini: %d kbps, harusnya langsung %d", c.cur, autoNetKbps)
	}
	run(10, 700, 0, false)
	run(4, 9000, 0, true)
	if run(60, 1<<20, 0.2, true); c.cur != rateMinKbps {
		t.Errorf("paketnya benar-benar hilang: %d kbps, harusnya sampai %d", c.cur, rateMinKbps)
	}
}

// Layar diam sebelum video: sedikit paket hilang di sana tidak boleh melarang salinan begitu videonya jalan.
func TestDupCtlIdle(t *testing.T) {
	now := time.Unix(1000, 0)
	var c dupCtl
	for i := 0; i < 300; i++ {
		now = now.Add(time.Second)
		c.idle(now)
	}
	if c.on || !c.notUntil.IsZero() {
		t.Fatal("layar diam mengubah keputusan salinan")
	}
	for i := 0; i < 5; i++ {
		now = now.Add(time.Second)
		c.observe(now, 0.06, 50*time.Millisecond, smoothMinKbps)
	}
	if !c.on {
		t.Fatal("salinan tidak menyala setelah video jalan")
	}
	for i := 0; i < 600; i++ {
		now = now.Add(time.Second)
		c.idle(now)
	}
	if c.observe(now, 0.004, 50*time.Millisecond, smoothMinKbps); !c.on {
		t.Fatal("waktu layar diam ikut dihitung ke dupHold")
	}
}

// Perkiraan browser yang turun tidak menurunkan bitrate di atas 30 Mbps dengan perlakuan LAN; sampai 30 Mbps tetap berlaku.
func TestRateCtlFastIgnoresREMB(t *testing.T) {
	for _, x := range []struct {
		cur  int
		drop bool
	}{{200000, false}, {55000, false}, {30000, true}} {
		now := time.Unix(1000, 0)
		c := newRateCtl(x.cur, true, now)
		remb, dropped := x.cur, false
		for i := 0; i < 30; i++ {
			now = now.Add(time.Second)
			if remb = remb * 9 / 10; i < 5 {
				remb = x.cur
			}
			_, changed := c.observe(now, remb, c.cur, 0, false)
			dropped = dropped || changed
		}
		if dropped != x.drop {
			t.Errorf("%d kbps, perkiraan yang terus turun: diturunkan %v, harusnya %v", x.cur, dropped, x.drop)
		}
	}
}

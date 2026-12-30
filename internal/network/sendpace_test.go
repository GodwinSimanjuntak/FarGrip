package network

import (
	"math/rand"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/rtp"
)

// paceSim = pacer dengan jam sendiri: tidur memajukan jamnya, paling sedikit sebesar tick (jam Windows yang kasar).
type paceSim struct {
	mu   sync.Mutex
	now  time.Duration
	tick time.Duration
	seqs []uint16
	at   []time.Duration
	done chan struct{}
	want int
}

func (s *paceSim) Write(h *rtp.Header, p []byte, _ interceptor.Attributes) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seqs, s.at = append(s.seqs, h.SequenceNumber), append(s.at, s.now)
	if len(s.seqs) == s.want {
		close(s.done)
	}
	return len(p), nil
}

func (s *paceSim) send(t *testing.T, kbps, packets int) (span time.Duration, burst int) {
	t.Helper()
	p := NewPacer()
	p.now = func() time.Duration { s.mu.Lock(); defer s.mu.Unlock(); return s.now }
	queued := make(chan struct{}) // jamnya baru jalan sesudah semua paketnya mengantre
	p.later = func(d time.Duration, f func()) {
		go func() {
			if d > 0 {
				<-queued
				s.mu.Lock()
				s.now += max(d, s.tick)
				s.mu.Unlock()
			}
			f()
		}()
	}
	if p.Set(LanPace(kbps)); kbps == 0 {
		p.Set(Pace{})
	}
	defer p.Stop()
	s.seqs, s.at, s.done, s.want = nil, nil, make(chan struct{}), packets
	h := &rtp.Header{SSRC: 7}
	for i := 0; i < packets; i++ {
		h.SequenceNumber = uint16(i) // kepala yang sama dipakai ulang pengirimnya
		p.write(h, make([]byte, 1160), s)
	}
	close(queued)
	select {
	case <-s.done:
	case <-time.After(10 * time.Second):
		t.Fatalf("%d dari %d paket yang keluar", len(s.seqs), packets)
	}
	n := 0
	for i, q := range s.seqs {
		if q != uint16(i) {
			t.Fatalf("paket ke-%d bernomor %d", i, q)
		}
		if n++; i > 0 && s.at[i] != s.at[i-1] {
			n = 1
		}
		burst = max(burst, n)
	}
	return s.at[packets-1] - s.at[0], burst
}

// Gambar di bitrate biasa tidak ditunda; yang besar disebar, tetapi selesai sebelum gambar berikutnya, juga bila tidurnya kelamaan.
func TestPacer(t *testing.T) {
	const ms = time.Millisecond
	frame := func(kbps int) int { return kbps * 125 / 60 / 1160 }
	for _, x := range []struct {
		name          string
		kbps, packets int
		tick          time.Duration
		from, to      time.Duration
		burst         int
	}{
		{"30 Mbps", 30000, frame(30000), 0, 0, 0, 60},
		{"100 Mbps", 100000, frame(100000), 0, ms / 2, 2 * ms, 80},
		{"225 Mbps: seperempat jarak antargambar", 225000, frame(225000), 0, 2 * ms, 4200 * time.Microsecond, 80},
		{"500 Mbps", 500000, frame(500000), 0, 8 * ms, 12 * ms, 80},
		{"500 Mbps, tidur paling sedikit 2 ms", 500000, frame(500000), 2 * ms, 8 * ms, 15 * ms, 250},
		{"500 Mbps, gambar terbesar", 500000, 1293, 0, 13 * ms, 17 * ms, 80},
		{"tidak diratakan", 0, 900, 0, 0, 0, 900},
	} {
		s := &paceSim{tick: x.tick}
		if span, burst := s.send(t, x.kbps, x.packets); span < x.from || span > x.to || burst > x.burst {
			t.Errorf("%s: %d paket selama %v, serombongan %d; harusnya %v sampai %v, paling banyak %d", x.name, x.packets, span, burst, x.from, x.to, x.burst)
		}
	}
}

// Sesi yang berakhir tidak menahan penulisnya, walau antreannya penuh dan soketnya macet.
func TestPacerStop(t *testing.T) {
	p, stuck := NewPacer(), make(chan struct{})
	defer close(stuck)
	p.Set(LanPace(500000))
	next := interceptor.RTPWriterFunc(func(*rtp.Header, []byte, interceptor.Attributes) (int, error) { <-stuck; return 0, nil })
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < paceQueue+10; i++ {
			p.write(&rtp.Header{SequenceNumber: uint16(i)}, nil, next)
		}
	}()
	select {
	case <-done:
		t.Fatal("antreannya tidak berbatas")
	case <-time.After(300 * time.Millisecond):
	}
	p.Stop()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("penulis tetap menunggu sesudah sesinya berakhir")
	}
}

// Sesi yang berakhir selagi paketnya masih menunggu di pacer: alirannya sudah tidak terdaftar, dan paket yang terlanjur menunggu tetap
// dikirim tanpa menjatuhkan programnya.
func TestSessionEndsWhilePacing(t *testing.T) {
	sc := &StreamCtl{Wire: NewWire(), Pace: NewPacer()}
	var streams sync.Map
	streams.Store(uint32(7), sc)
	stream := func(ssrc uint32) *StreamCtl {
		if v, ok := streams.Load(ssrc); ok {
			return v.(*StreamCtl)
		}
		return nil
	}
	asleep, wake := make(chan struct{}), make(chan struct{})
	var first sync.Once
	var clock atomic.Int64 // hanya maju selagi pacer tidur, jadi rombongan pertamanya selalu sama besar
	sc.Pace.now = func() time.Duration { return time.Duration(clock.Load()) }
	sc.Pace.later = func(d time.Duration, f func()) {
		go func() {
			if d > 0 {
				first.Do(func() { close(asleep) })
				<-wake
				clock.Add(int64(d))
			}
			f()
		}()
	}
	sc.Wire.Start(false)
	sc.Flow.Store(true)
	sc.Pace.Set(LanPace(500000))
	var out atomic.Int32
	it, _ := DupFactory{Stream: stream}.NewInterceptor("")
	w := it.BindLocalStream(&interceptor.StreamInfo{SSRC: 7, RTPHeaderExtensions: []interceptor.RTPHeaderExtension{{URI: TransportCCURI, ID: 5}}},
		interceptor.RTPWriterFunc(func(_ *rtp.Header, p []byte, _ interceptor.Attributes) (int, error) { out.Add(1); return len(p), nil }))
	for i := 1; i <= 900; i++ {
		w.Write(&rtp.Header{SSRC: 7, SequenceNumber: uint16(i)}, make([]byte, 1160), nil)
	}
	<-asleep // masih ada yang menunggu
	was := out.Load()
	streams.Delete(uint32(7))
	close(wake)
	for end := time.Now().Add(10 * time.Second); out.Load() < 900 && time.Now().Before(end); time.Sleep(time.Millisecond) {
	}
	sc.Pace.Stop()
	if was >= 100 || out.Load() != 900 {
		t.Errorf("%d paket keluar sebelum sesinya berakhir, %d sesudahnya; harusnya semua 900", was, out.Load()-was)
	}
}

// Lewat interceptor yang sebenarnya, dengan perlakuan LAN: gambarnya diberi nomor dan diratakan, kiriman ulang mendahului antrean dan
// dijatah, juga tanpa RTX dan di luar mode Otomatis (BUG-75).
func TestResendBudget(t *testing.T) {
	sc := &StreamCtl{Wire: NewWire()}
	var now time.Duration
	sc.Wire.Now = func() time.Duration { return now }
	it, _ := DupFactory{Stream: func(uint32) *StreamCtl { return sc }}.NewInterceptor("")
	got := map[uint32]int{}
	w := it.BindLocalStream(&interceptor.StreamInfo{SSRC: 7}, interceptor.RTPWriterFunc(func(h *rtp.Header, p []byte, _ interceptor.Attributes) (int, error) {
		got[h.SSRC]++
		return len(p), nil
	}))
	const size = 1100
	resend := func(ssrc uint32, seq uint16, n int) int {
		was := got[ssrc]
		for i := 0; i < n; i++ {
			w.Write(&rtp.Header{SSRC: ssrc, SequenceNumber: seq}, make([]byte, size), nil)
		}
		return got[ssrc] - was
	}
	now = time.Minute
	if n := resend(8, 1, 500); n != 500 {
		t.Errorf("jatahnya belum dipasang, tetapi hanya %d dari 500 yang keluar", n)
	}
	sc.Wire.Budget(10000, 10000/resendShare, false, false)
	if n := resend(8, 1, 3000); n < 500 || n > 560 { // 2 detik x 2,5 Mbps
		t.Errorf("mode Tajam 10 Mbps: %d kiriman ulang sekaligus, harusnya ±545", n)
	}
	now += time.Second
	if n := resend(8, 1, 3000); n < 250 || n > 280 {
		t.Errorf("sedetik kemudian: %d kiriman ulang, harusnya ±272", n)
	}
	now += time.Minute
	w.Write(&rtp.Header{SSRC: 7, SequenceNumber: 65535}, make([]byte, size), nil)
	w.Write(&rtp.Header{SSRC: 7, SequenceNumber: 0}, make([]byte, size), nil) // nomornya berputar: tetap gambar baru
	if n := resend(7, 65535, 3000); n < 500 || n > 560 {
		t.Errorf("tanpa RTX: %d kiriman ulang, harusnya ±545", n)
	}
	if n := resend(7, 1, 1); n != 1 {
		t.Error("gambar baru ikut dijatah")
	}
}

// Lebar jalur dari jarak tiba paket yang beruntun; yang dikirim berjauhan, hilang, atau terlalu sedikit tidak dihitung.
func TestTrainMeter(t *testing.T) {
	const us = time.Microsecond
	run := func(frames, packets int, gap, spread time.Duration, lost int) int {
		var m trainMeter
		seq := int64(0)
		for f := 0; f < frames; f++ {
			at := time.Duration(f) * 16 * time.Millisecond
			in := at
			for i := 0; i < packets; i++ {
				seq++
				if in += spread; lost > 0 && i%lost == 0 {
					continue
				}
				m.add(seq, at+time.Duration(i)*gap, (in / (250 * us) * (250 * us)), 1200) // laporan Chrome per 0,25 ms
			}
		}
		return m.read()
	}
	for _, x := range []struct {
		name     string
		got      int
		from, to int
	}{
		{"switch 100 Mbit", run(60, 50, 10*us, 102*us, 0), 85000, 105000},
		{"100 Mbit dengan paket hilang", run(60, 50, 10*us, 102*us, 10), 85000, 110000},
		{"gigabit", run(60, 50, 8*us, 10*us, 0), 800000, 1300000},
		{"tiba sekaligus", run(60, 50, 8*us, 0, 0), trainWide, trainWide},
		{"dikirim berjauhan", run(60, 50, 400*us, 400*us, 0), 0, 0},
		{"gambarnya kecil dan sedikit", run(5, 5, 8*us, 100*us, 0), 0, 0},
	} {
		if x.got < x.from || x.got > x.to {
			t.Errorf("%s: %d kbps, harusnya %d sampai %d", x.name, x.got, x.from, x.to)
		}
	}
}

// RTT yang dibaca jam 15,6 ms (BUG-76): rata-ratanya yang benar, bukan mediannya. Jam yang halus tetap memakai median.
func TestTypicalRTT(t *testing.T) {
	const ms, tick = time.Millisecond, clockTick
	for _, x := range []struct {
		name string
		in   []time.Duration
		want time.Duration
	}{
		{"8 ms di jam yang kasar", []time.Duration{tick, 0, tick, tick, 0}, 3 * tick / 5},
		{"jawaban dalam satu langkah", []time.Duration{time.Microsecond, time.Microsecond, time.Microsecond}, time.Microsecond},
		{"satu lonjakan di jam yang halus", []time.Duration{2 * ms, 3 * ms, 90 * ms, 2 * ms, 3 * ms}, 3 * ms},
		{"jauh di jam yang kasar", []time.Duration{2 * tick, 2 * tick, 3 * tick, 2 * tick, 2 * tick}, 11 * tick / 5},
		{"kebetulan satu yang pas", []time.Duration{tick, 14 * ms, 13 * ms, 40 * ms, 14 * ms}, 14 * ms},
	} {
		if got := typicalRTT(x.in); got != x.want {
			t.Errorf("%s: %v, harusnya %v", x.name, got, x.want)
		}
	}
	// Wi-Fi 9 ms: perlakuan LAN dimulai juga bila jamnya kasar
	var j PathJudge
	now, near := time.Unix(1000, 0), false
	for i := 0; i < 60; i++ {
		now = now.Add(time.Second)
		rtt := time.Microsecond
		if i*9%16 < 9 {
			rtt = tick
		}
		near, _ = j.observe(now, rtt, 0, true, false)
	}
	if !near {
		t.Error("jalur 9 ms di jam 15,6 ms tidak pernah mendapat perlakuan LAN")
	}
}

// Tiap paket gambar lewat satu pacer, sekali saja, di mode apa pun, dan yang dicatat adalah saat ia benar-benar keluar.
func TestPacerOnce(t *testing.T) {
	for _, x := range []struct {
		name string
		p    Pace
		wire bool
		span time.Duration // paling sedikit
	}{
		{"internet, Otomatis 4 Mbps", NetPace(4000), true, 6 * time.Millisecond},
		{"internet, Mulus 2 Mbps", NetPace(2000), false, 12 * time.Millisecond},
		{"serat di kota yang sama, 4 Mbps", NearPace(4000), true, 3 * time.Millisecond},
		{"LAN 500 Mbps", LanPace(500000), true, 0},
		{"LAN 30 Mbps", LanPace(30000), true, 0},
	} {
		y := newWireTest()
		sc := &StreamCtl{Wire: y.w, Pace: y.p}
		sc.Flow.Store(x.wire)
		y.p.Set(x.p)
		it, _ := DupFactory{Stream: func(uint32) *StreamCtl { return sc }}.NewInterceptor("")
		w := it.BindLocalStream(&interceptor.StreamInfo{SSRC: 7, RTPHeaderExtensions: []interceptor.RTPHeaderExtension{{URI: TransportCCURI, ID: 5}}}, y.out.next)
		for i := 0; i < 8; i++ {
			w.Write(&rtp.Header{Version: 2, SSRC: 7, SequenceNumber: uint16(i + 1)}, make([]byte, 1000), nil)
		}
		if y.run(40 * time.Millisecond); y.on(7) != 8 || y.at[7]-y.at[0] < x.span || y.at[7]-y.at[0] > 34*time.Millisecond {
			t.Errorf("%s: %d paket selama %v", x.name, y.on(7), y.at[len(y.at)-1]-y.at[0])
			continue
		}
		for i := int64(1); x.wire && i <= 8; i++ {
			if k := y.w.ring[i]; k.seq != i || k.at != y.at[i-1] {
				t.Errorf("%s: paket %d dicatat pada %v, keluar pada %v", x.name, i, k.at, y.at[i-1])
			}
		}
	}
}

// Berapa lama paket terakhir sebuah gambar yang ramai ditunda: di jalur dekat separuh dari lewat internet, dan tidak lebih cepat dari
// perlakuan LAN. Jatah kiriman ulang di jaringan yang sama dua kali yang di luar.
func TestPaceShares(t *testing.T) {
	for _, kbps := range []int{4000, 30000, 100000} {
		if n, f := NetPace(kbps), NearPace(kbps); f.Rate != 2*n.Rate || n.Rate != float64(kbps)*2*125 {
			t.Errorf("%d kbps: internet %.0f, dekat %.0f byte per detik", kbps, n.Rate, f.Rate)
		}
	}
	if NearPace(500000).Rate != LanPace(500000).Rate {
		t.Error("jalur dekat dilepas lebih cepat daripada LAN")
	}
	if ResendSpare(80000, true) != 40000 || ResendSpare(80000, false) != 20000 {
		t.Errorf("kiriman ulang: %d dan %d", ResendSpare(80000, true), ResendSpare(80000, false))
	}
}

// Gambar terbesar di 4 Mbps (66 KB) butuh 66 ms di laju biasa. Semuanya dipercepat merata supaya habis dalam paceMost: ujung yang dilepas
// sekaligus tidak muat di router yang antreannya pendek.
func TestPacerEven(t *testing.T) {
	x := newWireTest()
	x.p.Set(NetPace(4000))
	for range 56 {
		x.picture(make([]byte, 1160))
	}
	x.run(paceMost + 2*simMs)
	most := 0
	for i, from := range x.at {
		n := 0
		for _, at := range x.at[i:] {
			if at < from+3*simMs {
				n++
			}
		}
		most = max(most, n)
	}
	if x.on(7) != 56 || most > 9 {
		t.Errorf("%d dari 56 paket keluar dalam %v, paling banyak %d dalam 3 ms", x.on(7), paceMost, most)
	}
}

// Yang sudah menunggu paceLate dilepas secepat rush: gambar biasa tidak berubah, ekor gambar yang besar menyusul.
func TestPacerRush(t *testing.T) {
	took := func(packets int, rush float64) time.Duration {
		x := newWireTest()
		p := NetPace(4000)
		p.rush = rush * p.Rate
		x.p.Set(p)
		for range packets {
			x.picture(make([]byte, 1160))
		}
		from := x.now
		x.run(time.Second)
		return x.at[packets-1] - from
	}
	if a, b := took(8, 0), took(8, 4); a != b || a > paceLate {
		t.Errorf("gambar biasa: %v, dengan rush %v", a, b)
	}
	if a, b := took(30, 0), took(30, 4); a < 30*simMs || b > 18*simMs || b < 14*simMs {
		t.Errorf("gambar yang besar: %v, dengan rush %v", a, b)
	}
	if a, b := took(30, 0), took(30, 0.5); a != b {
		t.Errorf("rush yang lebih pelan: %v, tadinya %v", b, a)
	}
}

// Ujung tiap gambar dicatat untuk peakMeter.spread, paling banyak missEnds yang belum dinilai.
func TestPacerEnds(t *testing.T) {
	x := newWireTest()
	x.p.Set(NetPace(4000))
	for i := range 2 * missEnds {
		for k := range 2 {
			x.p.write(&rtp.Header{SSRC: 7, SequenceNumber: uint16(2*i + k), Marker: k == 1}, make([]byte, 100), x.out.next)
		}
		x.run(16 * simMs)
	}
	if n := len(x.p.Peak.ends); n != missEnds+1 || x.p.Peak.ends[n-1] < x.at[len(x.at)-1] {
		t.Errorf("%d ujung, yang terakhir %v, paketnya keluar %v", n, x.p.Peak.ends[n-1], x.at[len(x.at)-1])
	}
}

// peakTest = gambar yang lewat pacer dan wire yang sebenarnya, dan laporannya dari jalur yang meneruskan satu paket tiap gap.
type peakTest struct {
	*wireTest
	log  []string
	from uint16 // paket pertama gambar berikutnya
	ref  uint32 // waktu acuan laporannya, satuannya 64 ms: segitu juga jarak gambarnya
}

func newPeakTest() *peakTest {
	x := &peakTest{wireTest: newWireTest(), from: 1, ref: 1000}
	x.out.rtx = 0 // paket terakhirnya tidak diulang
	x.p.Set(NetPace(4000))
	return x
}

// show mengirim gambar 10 paket selama secs detik, dan sebanyak lost paket terakhirnya hilang.
func (x *peakTest) show(secs float64, gap time.Duration, lost int) { x.queue(secs, gap, 0, lost) }

// queue: semua paketnya mengantre selama wait.
func (x *peakTest) queue(secs float64, gap, wait time.Duration, lost int) {
	for end := x.now + time.Duration(secs*float64(time.Second)); x.now < end; x.ref++ {
		got, n := make([]bool, 10), len(x.at)
		for i := range got {
			got[i] = i < len(got)-lost
			x.picture(make([]byte, 1000))
		}
		x.run(50 * simMs)
		r, out := report(x.from, x.ref, 0, got...), x.at[n:]
		was, in := out[0], out[0]+wait
		for i, d := range r.RecvDeltas {
			if i > 0 {
				in = max(in+gap, out[i]+wait)
			}
			d.Delta, was = (in - was).Microseconds(), in
		}
		x.w.Feedback(r)
		if note := x.p.Learn(x.w); note != "" {
			x.log = append(x.log, note)
		}
		x.from += uint16(len(got))
		x.run(14 * simMs)
	}
}

// Lewat internet paketnya dilepas secepat jalurnya terukur, tidak lebih, juga bila itu di bawah yang biasa, dan lebih pelan begitu
// ternyata tidak muat.
func TestPeakMeter(t *testing.T) {
	const quick, wide = 100 * time.Microsecond, 1050 * 8 / 0.1 / 8000 // satu paket 1050 byte tiap 0,1 ms = 84 Mbps
	x := newPeakTest()
	check := func(what string, want float64) {
		t.Helper()
		if got := x.p.P.Rate / NetPace(4000).Rate; got < want*0.95 || got > want*1.05 {
			t.Errorf("%s: dilepas %.1f kali secepat biasanya, harusnya %.1f", what, got, want)
		}
	}
	x.show(0.3, quick, 0)
	if check("baru satu pengukuran", 1); len(x.p.Peak.Reads) != 1 {
		t.Errorf("sudah %d pengukuran", len(x.p.Peak.Reads))
	}
	x.show(1, quick, 0)
	check("jalurnya 84 Mbps", wide)
	x.show(0.2, 0, 0)
	if check("satu pengukuran meleset: semuanya tiba sekaligus", wide); slices.Max(x.p.Peak.Reads) != trainWide {
		t.Errorf("tidak meleset: %.0f", x.p.Peak.Reads)
	}

	x.queue(0.5, quick, 25*simMs, 0)
	check("antreannya sudah berisi", 1)
	x.show(3, quick, 0)
	check("antreannya kosong lagi", wide)
	x.show(100, quick, 0)
	x.queue(40, quick, 25*simMs, 0)
	check("antreannya berisi 40 detik", 1)
	x.queue(110, quick, 25*simMs, 0)
	check("lebih dari dua menit: jalurnya memang sejauh itu", wide)
	n := 10 * time.Minute / (64 * simMs)
	x.now, x.ref = x.now+n*64*simMs, x.ref+uint32(n)
	x.queue(1, quick, 50*simMs, 0)
	check("lama diam, kedua jamnya bergeser", wide)
	x.show(3, quick, 0)

	x.show(1, quick, 2)
	check("dua paket di ujung tiap gambar hilang", wide)
	x.w.quiz = &quiz{done: true}
	x.show(0.3, quick, 8)
	check("yang hilang selama ujian karena isiannya", wide)
	x.w.quiz = nil
	x.show(1, quick, 0)
	x.show(0.06, quick, 3)
	check("tiga paket berturut-turut hilang", wide/2)
	x.show(0.06, quick, 8)
	check("masih kejadian yang sama", wide/2)
	x.show(1, quick, 0)
	x.show(0.06, quick, 8)
	check("hilang lagi", wide/4)
	x.show(50, quick, 0)
	check("belum semenit", wide/4)
	x.show(12, quick, 0)
	check("semenit tenang", wide/4*peakMore)
	x.show(600, quick, 0)
	check("sepuluh menit tenang", wide)
	if want := []string{"terukur 84 Mbps", "sekarang 50%-nya", "sekarang 25%-nya"}; len(x.log) != len(want) || !strings.Contains(x.log[0], want[0]) || !strings.HasSuffix(x.log[1], want[1]) || !strings.HasSuffix(x.log[2], want[2]) {
		t.Errorf("yang dicatat di log %q, harusnya %q", x.log, want)
	}

	x.show(1, 1200*time.Microsecond, 0)
	check("sedikit lebih sempit dari yang biasa: secepat jalurnya", 7.0/8)
	x.show(1, 2*simMs, 0)
	check("hampir sesempit batasnya: jangan sampai tidak ketahuan penuh", leastShare/netShare)
	x.show(1, 2*simMs, 8)
	x.show(1, quick, 0)
	check("yang hilang selagi disebar bukan karena kecepatannya", wide)

	x.p.Recall()
	x.show(0.06, quick, 3)
	check("di jalur yang hilang acak tiga berturut-turut pun kebetulan", wide)

	was := x.p.Fate()
	x.p.Forget()
	if check("jalurnya berganti", 1); x.p.Random() || x.p.Fate() != was || was.Lost == 0 {
		t.Errorf("jalurnya berganti: acak %v, nasib paketnya %+v, tadinya %+v", x.p.Random(), x.p.Fate(), was)
	}
	x.show(1, 0, 0)
	check("tiba sekaligus: secepat kabel gigabit", paceFast/8000)
	x.now += peakStale + time.Second
	if x.p.Set(NetPace(4000)); x.p.P.grow {
		t.Error("tidak lagi diukur (mode Tajam dan Mulus), tetapi paketnya masih keluar berombongan")
	}
	check("tidak lagi diukur", 1)
	x.p.Set(LanPace(4000))
	x.p.Learn(x.w)
	if x.p.P != LanPace(4000) {
		t.Errorf("perlakuan LAN: %+v", x.p.P)
	}
	x.p.Set(NetPace(4000))
	x.picture(make([]byte, 1000))
	x.run(simMs)
	x.w.Stop()
	x.p.Learn(x.w) // masih ada paket yang belum dilaporkan, dan catatannya sudah dibuang
	var none *pacer
	none.Learn(x.w)
	none.Forget()

	for kbps, want := range map[int]int{1000: 1, 4000: 3, 10000: 3} { // belum terukur: di jalur sempit rombongannya sendiri sudah mengantre
		x := newPeakTest()
		x.p.Set(NetPace(kbps))
		x.p.Learn(x.w)
		for range 20 {
			x.picture(make([]byte, 1000))
		}
		if x.run(0); len(x.sent) != want {
			t.Errorf("%d kbps: %d paket keluar beruntun, harusnya %d", kbps, len(x.sent), want)
		}
	}
}

// Di jalur yang lebar gambarnya tidak disebar lagi, sejak detik kedua dan di bitrate mana pun. Tanpa peakMeter gambar rata-rata lengkap
// 8,4 ms sesudah dikirim (di luar waktu tempuhnya), selebar apa pun jalurnya, dan browser menambah penyangganya karena itu.
func TestPeakPrompt(t *testing.T) {
	for _, x := range []struct {
		kbps       float64
		half, most time.Duration // separuh gambar, dan 9 dari 10
	}{{300000, 1500 * time.Microsecond, 3 * simMs}, {100000, 3 * simMs, 7 * simMs}, {50000, 6 * simMs, 13 * simMs}} {
		r := flowNet{secs: 40, kbps: constant(x.kbps), queue: 60 * simMs, want: ramai(1.2, 2.2, 1e6, 0), steps: true}.run()
		var took []time.Duration
		for _, f := range r.view.fr {
			if f.done > 0 && !f.key && f.at > r.view.begin+2*time.Second {
				took = append(took, f.done-f.at-15*simMs)
			}
		}
		slices.Sort(took)
		if n := len(took); n < 1000 || took[n/2] > x.half || took[n*9/10] > x.most {
			t.Errorf("%.0f Mbps: dari %d gambar separuhnya lengkap dalam %v (paling lama %v), 9 dari 10 dalam %v (paling lama %v)", x.kbps/1000, n, took[n/2], x.half, took[n*9/10], x.most)
		}
	}
}

// Paket cadangan antre di belakang gambarnya, tidak pernah menahan penulisnya, dan yang tidak muat dibuang.
func TestPacerExtra(t *testing.T) {
	x := newWireTest()
	var got []uint16
	next := interceptor.RTPWriterFunc(func(h *rtp.Header, _ []byte, _ interceptor.Attributes) (int, error) {
		got = append(got, h.SequenceNumber)
		return 0, nil
	})
	x.p.Set(NetPace(4000))
	for i := range 20 {
		x.p.write(&rtp.Header{SequenceNumber: uint16(i)}, make([]byte, 1000), next)
	}
	x.p.extra(&rtp.Header{SequenceNumber: 100}, make([]byte, 1000), next)
	if len(got) > 0 {
		t.Error("cadangannya mendahului gambarnya")
	}
	if x.run(time.Second); len(got) != 21 || got[20] != 100 {
		t.Errorf("yang keluar: %v", got)
	}
	for range 2 * paceQueue { // penulis gambar akan menunggu di sini
		x.p.extra(&rtp.Header{}, nil, next)
	}
	if n := len(x.p.q) - x.p.head; n != paceQueue-paceSpare {
		t.Errorf("%d cadangan yang antre, harusnya paling banyak %d", n, paceQueue-paceSpare)
	}
	x.p.Stop()
	was := len(got)
	x.p.extra(&rtp.Header{}, nil, next)
	if x.run(time.Second); len(got) != was {
		t.Error("sesinya sudah berakhir, cadangannya tetap dikirim")
	}
	(*pacer)(nil).extra(&rtp.Header{SequenceNumber: 7}, nil, next)
	if got[len(got)-1] != 7 || (*pacer)(nil).Random() || (*pacer)(nil).Fate() != (PktFate{}) {
		t.Error("tanpa pacer")
	}
}

// Hilang acak dikenali dalam beberapa detik, sesedikit apa pun, dan yang tumpah dari antrean router tidak pernah dikira acak: di sana
// cadangan hanya menambah yang tumpah.
func TestLossPattern(t *testing.T) {
	const pics = 60 // tiap detik
	acak := func(p float64) func(*rand.Rand, int, int, int) bool {
		return func(r *rand.Rand, _, _, _ int) bool { return r.Float64() < p }
	}
	for name, x := range map[string]struct {
		lose func(r *rand.Rand, pic, k, n int) bool // paket ke-k dari n di gambar ke-pic
		size int
		by   int // paling lambat detik ini terbukti; 0 = tidak pernah
	}{
		"0,5%":                               {acak(0.005), 8, 25},
		"0,5%, gambarnya besar":              {acak(0.005), 40, 10},
		"3%":                                 {acak(0.03), 8, 6},
		"12%":                                {acak(0.12), 8, 4},
		"30%":                                {acak(0.3), 30, 6},
		"berombongan di mana saja (Wi-Fi)":   {func(r *rand.Rand, pic, k, _ int) bool { return (pic*8+k+pic*pic%97)%410 < 6 }, 8, 60},
		"ujungnya selalu tumpah":             {func(_ *rand.Rand, _, k, n int) bool { return k >= n-3 }, 12, 0},
		"ujungnya kadang tumpah satu":        {func(r *rand.Rand, pic, k, n int) bool { return pic%7 == 0 && k == n-1 }, 8, 0},
		"antreannya penuh sejak paket kedua": {func(r *rand.Rand, _, k, _ int) bool { return k > 0 && r.Float64() < 0.4 }, 8, 0},
		"jalurnya putus-putus":               {func(_ *rand.Rand, pic, k, _ int) bool { return (pic*8+k)%4800 > 3843 }, 8, 0},
	} {
		for seed := range int64(20) {
			var m peakMeter
			rng, by := rand.New(rand.NewSource(seed)), 0
			for pic := range 60 * pics {
				at := time.Second + time.Duration(pic)*time.Second/pics
				for k := range x.size {
					m.spread(at+time.Duration(k)*50*time.Microsecond, x.lose(rng, pic, k, x.size))
				}
				if m.random && by == 0 {
					by = pic/pics + 1
				}
			}
			if x.by == 0 && by > 0 || x.by > 0 && (by == 0 || by > x.by) || x.by > 0 && !m.random {
				t.Errorf("%s, benih %d: terbukti di detik %d (paling lambat %d), di akhir %v", name, seed, by, x.by, m.random)
				break
			}
		}
	}

	// jalur 30 Mbps yang hampir penuh: di antara dua gambar hanya 2 ms, tetapi ujung gambarnya diketahui
	for name, x := range map[string]struct {
		lose func(r *rand.Rand, pic, k, n int) bool
		wide float64
		ends bool
		want bool
	}{
		"acak 0,2%":                           {acak(0.002), 30000, true, true},
		"acak 0,2%, ujungnya tidak diketahui": {acak(0.002), 30000, false, false},
		"acak 0,2%, lebarnya belum terukur":   {acak(0.002), 0, true, false},
		"acak 0,2%, jalurnya sempit":          {acak(0.002), 5000, true, false},
		"ujungnya kadang tumpah satu":         {func(r *rand.Rand, pic, k, n int) bool { return pic%7 == 0 && k == n-1 }, 30000, true, false},
	} {
		m := peakMeter{Reads: []float64{x.wide, x.wide, x.wide}}
		if x.wide == 0 {
			m.Reads = nil
		}
		rng := rand.New(rand.NewSource(1))
		for pic := range 60 * pics {
			at := time.Second + time.Duration(pic)*time.Second/pics
			for k := range 36 {
				m.spread(at+time.Duration(k)*400*time.Microsecond, x.lose(rng, pic, k, 36))
			}
			if x.ends {
				m.ends = append(m.ends, at+35*400*time.Microsecond)
			}
		}
		if m.random != x.want {
			t.Errorf("jalur yang hampir penuh, %s: terbukti acak %v", name, m.random)
		}
	}

	// berganti menjadi jalur yang penuh, atau lama bersih: dinilai dari awal
	for name, lose := range map[string]func(k int) bool{"lalu penuh": func(k int) bool { return k > 5 }, "lalu bersih": func(int) bool { return false }} {
		var m peakMeter
		rng := rand.New(rand.NewSource(1))
		at := time.Second
		send := func(pics int, lose func(int) bool) {
			for range pics {
				at += 10 * time.Millisecond
				for k := range 8 {
					m.spread(at, lose(k))
				}
			}
		}
		send(1000, func(int) bool { return rng.Float64() < 0.05 })
		was := m.random
		if send(missOver/8+1000, lose); !was || m.random {
			t.Errorf("acak %s: semula %v, sekarang %v", name, was, m.random)
		}
	}

	// gambar yang kehilangan dihitung sekali, dan jalur yang putus juga sekali
	var m peakMeter
	for i, lost := range []bool{false, false, true, false, true, false, true, true, true, false, false, false} { // enam gambar, dua paket sebuah
		m.spread(time.Second+time.Duration(i/2)*10*time.Millisecond, lost)
	}
	if m.fate != (PktFate{12, 5, 3}) {
		t.Errorf("nasib paketnya: %+v", m.fate)
	}
}

// Antreannya dianggap penuh menurut yang terpanjang belakangan ini: di jalur yang waktu tempuhnya naik turun yang hilang tetap dinilai.
func TestQueueBrim(t *testing.T) {
	const ms = time.Millisecond
	var m peakMeter
	for i, x := range []struct {
		transit    time.Duration
		some, full bool
	}{{50 * ms, false, false}, {60 * ms, false, false}, {80 * ms, true, true}, {150 * ms, true, true}, {110 * ms, true, false}, {125 * ms, true, true}, {55 * ms, false, false}} {
		if some, full := m.queued(time.Minute+time.Duration(i)*time.Second, x.transit); some != x.some || full != x.full {
			t.Errorf("%d, %v: %v dan %v", i, x.transit, some, full)
		}
	}
	m.queued(121*time.Second, 50*ms) // semenit berikutnya: yang terpanjang masih yang tadi
	if some, full := m.queued(122*time.Second, 90*ms); !some || full {
		t.Errorf("yang terpanjang semenit yang lalu: %v dan %v", some, full)
	}
	m.queued(182*time.Second, 50*ms)
	m.queued(243*time.Second, 50*ms)
	if some, full := m.queued(244*time.Second, 90*ms); !some || !full {
		t.Errorf("yang terpanjang sudah lama lewat: %v dan %v", some, full)
	}
}

// Yang hilang selama jalurnya diuji, atau selama antreannya penuh, bukan bukti. Di luar itu bukti.
func TestLossEvidence(t *testing.T) {
	for name, set := range map[string]func(*peakMeter, time.Duration){
		"biasa":            func(*peakMeter, time.Duration) {},
		"sedang diuji":     func(m *peakMeter, at time.Duration) { m.asked = at + time.Hour },
		"antreannya penuh": func(m *peakMeter, at time.Duration) { m.brim = at + time.Hour },
	} {
		x := newWireTest()
		var m peakMeter
		m.learn(x.w, false)
		set(&m, x.now)
		rng := rand.New(rand.NewSource(2))
		for i := range 600 {
			got := make([]bool, 8)
			for k := range got {
				x.w.write(&rtp.Header{SSRC: 7, SequenceNumber: uint16(i*8 + k)}, make([]byte, 1000), true, x.out)
				got[k] = rng.Float64() > 0.1
			}
			x.now += 16 * time.Millisecond
			x.w.Feedback(report(uint16(x.w.seq-7), uint32(i/4), simMs, got...))
			m.learn(x.w, false)
		}
		if name == "biasa" != m.random || name == "biasa" != (m.fate.Lost > 0) {
			t.Errorf("%s: terbukti acak %v, %+v", name, m.random, m.fate)
		}
	}
}

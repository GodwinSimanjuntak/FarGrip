package network

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
	bit "math/bits"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/rtp"
)

// spareTest menampung yang keluar dari satu fecSender: gambarnya (nomor 7) dan cadangannya (nomor 9), dan mengembalikan yang hilang seperti
// penerima FlexFEC-03 di Chrome: cadangan yang tinggal kurang satu mengembalikannya seutuhnya, berulang sampai tidak ada lagi.
type spareTest struct {
	f     *fecSender
	w     interceptor.RTPWriter
	now   time.Duration
	drop  func(ssrc uint32) bool // yang hilang di jalan
	sent  map[uint16][]byte      // paket gambar seutuhnya
	here  map[uint16][]byte      // yang sampai, atau dikembalikan
	spare []rtp.Packet           // yang belum terpakai
	made  int
	bytes int
}

func newSpareTest(loss float64, kbps int) *spareTest {
	x := &spareTest{f: newFecSender(7, 9, FecPT), now: time.Minute, sent: map[uint16][]byte{}, here: map[uint16][]byte{}}
	x.f.now = func() time.Duration { return x.now }
	x.f.Set(loss, kbps)
	x.w = x.f.writer(interceptor.RTPWriterFunc(func(h *rtp.Header, p []byte, _ interceptor.Attributes) (int, error) {
		k := rtp.Packet{Header: h.Clone(), Payload: slices.Clone(p)}
		lost := x.drop != nil && x.drop(h.SSRC)
		if h.SSRC == 9 {
			x.made++
			if x.bytes += k.MarshalSize() + wireHeader; !lost {
				x.spare = append(x.spare, k)
			}
			return len(p), nil
		}
		raw, _ := k.Marshal()
		if x.sent[h.SequenceNumber] = raw; !lost {
			x.here[h.SequenceNumber] = raw
		}
		return len(p), nil
	}))
	return x
}

// picture mengirim satu gambar dari n paket mulai nomor seq; tiap paket berbeda ukuran, isi, dan kepalanya.
func (x *spareTest) picture(rng *rand.Rand, seq uint16, n int) uint16 {
	for i := range n {
		h := rtp.Header{Version: 2, SSRC: 7, PayloadType: 102, SequenceNumber: seq, Timestamp: 1000 * uint32(seq), Marker: i == n-1}
		h.SetExtension(5, []byte{byte(seq >> 8), byte(seq)})
		p := make([]byte, 40+rng.Intn(1150))
		rng.Read(p)
		x.w.Write(&h, p, nil)
		clear(p) // isinya boleh dipakai lagi oleh penulisnya
		seq++
	}
	return seq
}

func (x *spareTest) recover() {
	x.spare = x.spare[max(0, len(x.spare)-48):] // Chrome mengingat sebanyak ini
	for again := true; again; {
		again = false
		x.spare = slices.DeleteFunc(x.spare, func(s rtp.Packet) bool {
			p, gone := s.Payload, []uint16{}
			head := 20
			if p[18]&0x80 == 0 {
				head = 24
			}
			sum, size, top := slices.Clone(p[head:]), binary.BigEndian.Uint16(p[2:]), slices.Clone(p[:8])
			for _, q := range protects(p, int64(binary.BigEndian.Uint16(p[16:]))) {
				raw := x.here[uint16(q)]
				if raw == nil {
					gone = append(gone, uint16(q))
					continue
				}
				for i := range top {
					top[i] ^= raw[i]
				}
				size ^= uint16(len(raw) - 12)
				for i, b := range raw[12:] {
					sum[i] ^= b
				}
			}
			if len(gone) != 1 {
				return len(gone) == 0
			}
			raw := make([]byte, 12, 12+size)
			raw[0], raw[1] = top[0]&0x3f|0x80, top[1]
			binary.BigEndian.PutUint16(raw[2:], gone[0])
			copy(raw[4:], top[4:])
			binary.BigEndian.PutUint32(raw[8:], 7)
			x.here[gone[0]], again = append(raw, sum[:size]...), true
			return true
		})
	}
}

// whole: n paket sebelum seq semuanya ada, dan yang dikembalikan sama byte demi byte.
func (x *spareTest) whole(t *testing.T, seq uint16, n int) bool {
	t.Helper()
	for i := range n {
		q := seq - uint16(i) - 1
		if x.here[q] == nil {
			return false
		}
		if !bytes.Equal(x.here[q], x.sent[q]) {
			t.Fatalf("paket %d dikembalikan dengan isi yang salah", q)
		}
	}
	return true
}

// Satu paket yang hilang selalu kembali saat itu juga. Yang hilang acak, juga cadangannya, hampir selalu, dan sisanya kembali bersama gambar
// berikutnya, sebelum kiriman ulangnya sempat datang.
func TestSpareRecovers(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewSource(3))
	for _, n := range []int{1, 2, 9, 21, fecGroup, fecGroup + 1, 3*fecGroup - 5} {
		seq := uint16(65400) // nomornya berputar di tengahnya
		x := newSpareTest(0.01, 1e6)
		for k := range min(n, 60) {
			at := -k - 1
			x.drop = func(ssrc uint32) bool {
				if ssrc == 7 {
					at++
				}
				return ssrc == 7 && at == 0
			}
			seq = x.picture(rng, seq, n)
			if x.recover(); !x.whole(t, seq, n) {
				t.Fatalf("%d paket: yang ke-%d tidak kembali", n, k)
			}
			x.now += time.Second / 60
		}
	}
	for _, u := range []struct {
		n               int
		loss, now, next float64 // gambar yang belum utuh begitu cadangannya tiba, dan sesudah gambar berikutnya
	}{{2, 0.06, 0.01, 0.002}, {7, 0.03, 0.01, 0.001}, {7, 0.12, 0.01, 0.002}, {16, 0.03, 0.007, 0.001}, {17, 0.2, 0.012, 0.001}, {22, 0.12, 0.01, 0.0005}, {30, 0.03, 0.01, 0.001}, {30, 0.12, 0.02, 0.0005}, {45, 0.01, 0.01, 0.002}, {45, 0.2, 0.04, 0.001}} {
		t.Run(fmt.Sprintf("%d paket, %.0f%%", u.n, u.loss*100), func(t *testing.T) {
			t.Parallel()
			rng := rand.New(rand.NewSource(3))
			x := newSpareTest(u.loss, 1e6)
			x.drop = func(uint32) bool { return rng.Float64() < u.loss }
			seq, late, lost, was := uint16(1), 0, 0, true
			const many = 4000
			for i := range many {
				first := seq
				seq = x.picture(rng, seq, u.n)
				x.recover()
				if !was && !x.whole(t, first, u.n) {
					lost++
					for q := first - uint16(u.n); q != first; q++ { // kiriman ulangnya datang
						x.here[q] = x.sent[q]
					}
					x.recover()
				}
				if was = x.whole(t, seq, u.n); !was {
					late++
				}
				if x.now += time.Second / 60; i%50 == 0 {
					for q := range x.sent {
						if d := seq - q; d > 400 && d < 32768 {
							delete(x.sent, q)
							delete(x.here, q)
						}
					}
				}
			}
			if a, b := float64(late)/many, float64(lost)/many; a > u.now || b > u.next {
				t.Errorf("%d paket, %.0f%% hilang: %.2f%% gambar menunggu gambar berikutnya, %.2f%% kiriman ulang (paling banyak %.1f%% dan %.1f%%)", u.n, u.loss*100, a*100, b*100, u.now*100, u.next*100)
			} else {
				t.Logf("%d paket, %.0f%% hilang: %.2f%% dan %.2f%%, %d cadangan", u.n, u.loss*100, a*100, b*100, x.made)
			}
		})
	}
}

// Tiap paket dijaga dan isinya rata. Dua paket yang dijaga persis sama tidak tertolong bila keduanya hilang: itu hampir tidak ada, juga bila
// susunan dengan jumlah yang biasa sudah habis (5 cadangan: 10 susunan untuk 16 paket). Yang lama masing-masing dijaga satu atau dua.
func TestShield(t *testing.T) {
	for _, u := range []struct {
		n, old, m int
		same      int // paket yang kembar, dalam 100 susunan
	}{{1, 0, 2, 0}, {4, 40, 3, 0}, {6, 14, 3, 5}, {16, 30, 5, 0}, {16, 30, 9, 0}, {13, 33, 4, 30}} {
		same := 0
		for seed := range uint32(100) {
			of := shield(u.n, u.old, u.m, seed)
			seen, low, high := map[uint64]bool{}, u.n, 0
			for i := range u.old + u.n {
				set := uint64(0)
				for k, s := range of {
					set |= s >> i & 1 << k
				}
				if i < u.old {
					if n := bit.OnesCount64(set); n != 1+min(1, u.m/8) {
						t.Fatalf("%+v: paket lama dijaga %d cadangan", u, n)
					}
					continue
				}
				if set == 0 {
					t.Fatalf("%+v: paket ke-%d tidak dijaga", u, i-u.old)
				}
				if seen[set] {
					same++
				}
				seen[set] = true
			}
			for _, s := range of {
				n := bit.OnesCount64(s >> u.old)
				low, high = min(low, n), max(high, n)
			}
			if u.n > 1 && high-low > 3 {
				t.Fatalf("%+v: isinya %d sampai %d paket", u, low, high)
			}
		}
		if t.Logf("%+v: %d kembar", u, same); same > u.same {
			t.Errorf("%+v: %d paket kembar", u, same)
		}
	}
}

// Kiriman ulang dan salinan tidak ikut dihitung, paket yang tidak pernah lewat sini tidak dianggap ada, dan gambar yang sudah lama lewat
// tidak ikut dijaga: cadangan untuk satu ketikan tidak menjadi sebesar gambar yang lalu.
func TestSpareIgnoresRepeats(t *testing.T) {
	x := newSpareTest(0.01, 1e6)
	send := func(seq uint16, ssrc uint32, marker bool) {
		x.w.Write(&rtp.Header{Version: 2, SSRC: ssrc, SequenceNumber: seq, Marker: marker}, []byte{byte(seq), 1, 2}, nil)
	}
	covers := func() (of []int64) {
		for _, s := range x.spare {
			of = append(of, protects(s.Payload, 17)...)
		}
		x.spare = nil
		slices.Sort(of)
		return slices.Compact(of)
	}
	for _, q := range []uint16{10, 11, 11, 10, 12} {
		send(q, 7, q == 12)
	}
	made := len(x.spare)
	send(12, 7, true)
	send(13, 8, true) // aliran kiriman ulang
	if got := covers(); x.made != made || fmt.Sprint(got) != "[10 11 12]" {
		t.Fatalf("%d cadangan lalu %d, menjaga %v", made, x.made, got)
	}
	x.now += time.Second / 60
	if send(13, 7, true); fmt.Sprint(covers()) != "[10 11 12 13]" {
		t.Fatal("gambar tepat sebelumnya tidak ikut dijaga")
	}
	x.now += fecBack
	if send(14, 7, true); fmt.Sprint(covers()) != "[14]" {
		t.Fatal("gambar yang sudah lama masih dijaga")
	}
	send(16, 7, false)
	send(17, 7, true)
	if got := covers(); fmt.Sprint(got) != "[16 17]" {
		t.Fatalf("sesudah nomor yang melompat: %v", got)
	}
	x.f.Set(0, 0)
	if x.picture(rand.New(rand.NewSource(4)), 18, 30) != 48 || len(x.spare) != 0 {
		t.Fatal("dimatikan, tetapi tetap mengirim cadangan")
	}
}

// Gambar dan cadangannya bersama-sama tidak melebihi tempatnya. Kalau gambarnya sendiri sudah memenuhinya, cadangannya tinggal sepersepuluh.
func TestSpareBudget(t *testing.T) {
	rng := rand.New(rand.NewSource(5))
	for _, x := range []struct{ kbps, least, most int }{{8000, 3000, 4500}, {4000, 1000, 1600}, {2000, 150, 260}} {
		s := newSpareTest(0.12, x.kbps)
		seq, own, used := uint16(1), 0, 0
		for i := range 660 { // 11 detik, yang pertama memakai simpanannya
			if i == 60 {
				own, used = 0, s.bytes
			}
			was := seq
			seq = s.picture(rng, seq, 8)
			for q := was; q != seq; q++ {
				own += len(s.sent[q]) + wireHeader
			}
			s.now += time.Second / 60
		}
		own, used = own*8/10000, (s.bytes-used)*8/10000
		if used < x.least || used > x.most || own+used > max(x.kbps*102/100, own+260) {
			t.Errorf("tempat %d kbps: gambarnya %d, cadangannya %d (harusnya %d sampai %d)", x.kbps, own, used, x.least, x.most)
		}
	}
}

// fecDay menjalankan FecCtl sedetik demi sedetik: tiap detik ramai 1000 paket, part di antaranya hilang.
type fecDay struct {
	c     FecCtl
	in    FecIn
	ok    bool
	most  uint32 // yang hilang tersebar paling banyak di sekian gambar tiap detik
	video float64
	swaps int // bitrate gambarnya berganti
}

func newFecDay() *fecDay {
	d := &fecDay{ok: true, most: 60, video: 4000, in: FecIn{Sure: true, Room: fecRoom{used: 4000, plus: 5000, most: 5000}, Fps: 60}}
	d.run(10, 0)
	return d
}

func (d *fecDay) run(secs int, part float64) (loss float64, kbps int, hold bool) {
	for range secs {
		if d.in.Idle = part < 0; !d.in.Idle {
			n := uint32(1000*part + 0.5)
			d.in.Fate.Sent, d.in.Fate.Lost, d.in.Fate.hits = d.in.Fate.Sent+1000, d.in.Fate.Lost+n, d.in.Fate.hits+min(n, d.most)
		}
		was := d.c.Video(10000)
		d.in.Video = min(d.video, 4000*float64(was)/10000)
		if loss, kbps, hold = d.c.Observe(d.ok, d.in); d.c.Video(10000) != was {
			d.swaps++
		}
	}
	return
}

func TestFecCtl(t *testing.T) {
	d := newFecDay()
	if l, k, h := d.run(1, 0); l != 0 || k != 0 || h || d.c.Video(4000) != 4000 {
		t.Errorf("tidak ada yang hilang: menutup %.3f dengan %d kbps, ditahan %v", l, k, h)
	}
	d.most = 1
	d.run(1, 0.2)
	if l, _, h := d.run(3, 0); l != 0 || h {
		t.Errorf("sekali serombongan: menutup %.3f, ditahan %v", l, h)
	}
	d = newFecDay()
	if l, _, h := d.run(3, 0.003); l < 0.003 || h {
		t.Errorf("sedikit tetapi terus: menutup %.3f, ditahan %v", l, h)
	}

	d = newFecDay()
	if f := d.in.Fate; d.c.Due(PktFate{f.Sent + 60, f.Lost + 9, f.hits + fecHits - 1}, true) || d.c.Due(PktFate{f.Sent + 60, f.Lost + 9, f.hits + fecHits}, false) ||
		!d.c.Due(PktFate{f.Sent + 60, f.Lost + 9, f.hits + fecHits}, true) {
		t.Error("mulai hilang di tengah detik")
	}
	if l, k, h := d.run(1, 0.12); l < 0.05 || h || k != 5000 {
		t.Errorf("tersebar di banyak gambar, sedetik: menutup %.3f dalam %d kbps, ditahan %v", l, k, h)
	}
	if l, _, _ := d.run(2, 0.12); l < 0.115 {
		t.Errorf("sesudah tiga detik: menutup %.3f", l)
	}
	d.run(2, 0.12)
	if v := d.c.Video(4000); v > 2600 || v < 1800 || d.c.Load(4000) < 4900 || d.c.Load(4000) > 5010 {
		t.Errorf("jalurnya belum terbukti lebih lebar: gambarnya %d kbps, bersama cadangannya %d", v, d.c.Load(4000))
	}
	was := d.swaps
	if d.run(60, 0.12); d.swaps != was {
		t.Errorf("kehilangannya tetap, bitrate gambarnya berganti %d kali", d.swaps-was)
	}
	if l, _, h := d.run(200, -1); l < 0.115 || h {
		t.Errorf("layar diam tidak membuktikan apa-apa: menutup %.3f", l)
	}
	d.in.Room.most = 9000 // terbukti lebih lebar
	if d.run(fecRaise<<(d.c.lean-1)-2, 0.12); d.swaps != was {
		t.Error("bitrate gambarnya langsung berganti lagi")
	}
	if d.run(3, 0.12); d.swaps != was+1 || d.c.Video(4000) != 4000 {
		t.Errorf("ada tempat: gambarnya %d kbps, berganti %d kali", d.c.Video(4000), d.swaps-was)
	}
	if l, _, _ := d.run(20, 0.01); l < 0.01 || l > 0.03 {
		t.Errorf("sudah membaik: menutup %.3f", l)
	}
	if l, _, _ := d.run(12, 0); l != fecLeast {
		t.Errorf("gangguannya sudah lewat: menutup %.3f", l)
	}
	d.in.Sure = false // lama bersih, menurut peakMeter
	if l, k, _ := d.run(1, 0); l != 0 || k != 0 || d.c.Load(4000) != 4000 || d.c.Loss != 0 {
		t.Errorf("lama bersih: menutup %.3f dengan %d kbps, yang diingat %.3f", l, k, d.c.Loss)
	}

	d = newFecDay()
	d.video = 1500 // isi layarnya ringan: cadangannya muat di sampingnya, jadi encoder-nya tidak diganggu
	for range 100 {
		d.run(1, 0)
	}
	if d.run(30, 0.12); d.swaps != 0 {
		t.Errorf("isi layarnya ringan: bitrate gambarnya berganti %d kali", d.swaps)
	}
	d.video = 4000
	if d.run(2, 0.12); d.swaps != 1 {
		t.Errorf("isi layarnya menjadi berat: bitrate gambarnya berganti %d kali", d.swaps)
	}

	d = newFecDay()
	d.run(20, 0.02)
	was, d.most = d.swaps, 1
	if d.run(1, 0.5); d.swaps != was {
		t.Error("gangguan sekejap mengganti bitrate gambarnya")
	}
	d = newFecDay()
	d.run(20, 0.02)
	if l, _, _ := d.run(1, 0.8); l > 0.03 {
		t.Errorf("jalurnya hampir putus sedetik: menutup %.3f", l)
	}
	d = newFecDay()
	d.in.Room = fecRoom{used: 4000, plus: 4000, most: 4000}
	if l, k, _ := d.run(20, 0.007); l == 0 || k != 4000 || d.swaps != 0 {
		t.Errorf("sedikit yang hilang: menutup %.3f dalam %d kbps, bitrate gambarnya berganti %d kali", l, k, d.swaps)
	}

	d = newFecDay()
	d.in.Room = fecRoom{used: 4000, plus: 4000, most: 4000, known: true} // memenuhi jalur yang terukur: cadangannya tidak muat di sampingnya
	d.most = 3
	if d.run(20, 0.007); d.swaps != 1 || d.c.Video(4000) > 3400 || d.c.Load(4000) != 4000 {
		t.Errorf("sedikit yang hilang di jalur yang penuh: gambarnya %d kbps, bersama cadangannya %d, berganti %d kali", d.c.Video(4000), d.c.Load(4000), d.swaps)
	}

	// batasnya naik: encoder-nya memang diganti, jadi gambarnya langsung sebanyak yang muat
	d = newFecDay()
	d.in.Room.limit = 4000
	d.run(20, 0.12)
	was, d.in.Room = d.swaps, fecRoom{used: 8000, plus: 16000, most: 16000, limit: 8000}
	if d.run(1, 0.12); d.swaps != was+1 || d.c.Video(8000) < 7000 {
		t.Errorf("batasnya naik: gambarnya %d dari 8000 kbps, berganti %d kali", d.c.Video(8000), d.swaps-was)
	}
	if d.c.Extra < 50 || d.c.Extra > 75 {
		t.Errorf("cadangan gambar yang besar %d%%", d.c.Extra)
	}
	d.in.Sure = false
	if d.run(1, 0); d.c.Extra != 0 {
		t.Errorf("tanpa cadangan: %d%%", d.c.Extra)
	}

	for name, change := range map[string]func(*fecDay){
		"browser yang tidak mengenalnya":           func(d *fecDay) { d.ok = false },
		"yang hilang karena antreannya yang penuh": func(d *fecDay) { d.in.Sure = false },
	} {
		d = newFecDay()
		change(d)
		if l, k, h := d.run(20, 0.03); l != 0 || k != 0 || !h || d.c.Video(4000) != 4000 || d.c.Load(4000) != 4000 {
			t.Errorf("%s: menutup %.3f dengan %d kbps, ditahan %v", name, l, k, h)
		}
		if _, _, h := d.run(fecHold+fecSpan, 0); h {
			t.Errorf("%s: tetap ditahan sesudah bersih", name)
		}
	}

	// tambahannya membuat jalurnya penuh: tetap ditutup, tetapi tempatnya dari gambarnya
	d = newFecDay()
	d.in.Room.most = 8000
	d.run(2*fecTrial, 0.02)
	l, k, _ := d.run(5, 0.09)
	if v := d.c.Video(4000); l < 0.08 || k != 4000 || v > 2900 {
		t.Errorf("menutup %.3f dalam %d kbps, gambarnya %d", l, k, v)
	}
	if d.run(fecBar/2, 0.02); d.c.bar == 0 {
		t.Error("terlalu cepat dicoba lagi")
	}
	if d.run(fecBar, 0.02); d.c.bar != 0 {
		t.Error("tidak pernah dicoba lagi")
	}
	// yang hilang tetap sebanyak itu tanpa tambahannya: jalurnya sendiri yang memburuk
	d = newFecDay()
	d.in.Room.most = 8000
	d.run(2*fecTrial, 0.02)
	if _, k, _ = d.run(5, 0.09); k != 4000 {
		t.Errorf("belum dipastikan, tempatnya %d kbps", k)
	}
	if _, k, _ = d.run(fecTrial+1, 0.09); k != 8000 {
		t.Errorf("jalurnya sendiri yang memburuk, tempatnya %d kbps", k)
	}

	// gangguan yang datang dan pergi: gambarnya makin lama menunggu sebelum diberi tempat lagi, dan sesudah lama bersih dari awal lagi
	d = newFecDay()
	back := func() (secs int) {
		d.in.Room.most = 5000
		d.run(4, 0.12)
		for d.in.Room.most = 9000; d.c.Video(4000) != 4000 && secs < 500; secs++ {
			d.run(1, 0.12)
		}
		return
	}
	if a, b, c := back(), back(), back(); a > 2*fecRaise || b < 2*fecRaise || c < 4*fecRaise {
		t.Errorf("kembali sesudah %d, %d, lalu %d detik", a, b, c)
	}
	for range 6 {
		d.in.Sure = false
		d.run(2, 0)
		d.in.Sure = true
		d.run(2, 0.005)
	}
	if a := back(); a > 2*fecRaise {
		t.Errorf("sesudah lama bersih: kembali sesudah %d detik", a)
	}
}

// Yang terbukti acak dimaafkan FlowCtl, selama cadangannya dikirim dan tidak ikut membuat yang hilang.
func TestFecExcuse(t *testing.T) {
	x := newWireTest()
	f := NewFlowCtl(x.w, 0, 30000, false, 0)
	c := FecCtl{On: 1, log: []PktFate{{1000, 100, 60}}}
	if c.Excuse(f); f.lossOK != 0.1 || f.lossTil != x.now+fecExcuse || f.dripTil != x.now+fecExcuse {
		t.Errorf("dimaafkan %.2f sampai %v, tidak dicoba lebih rendah sampai %v", f.lossOK, f.lossTil-x.now, f.dripTil-x.now)
	}
	x.now += time.Second
	c.log = []PktFate{{1000, 50, 30}}
	if c.Excuse(f); f.lossOK != 0.1 || f.lossTil != x.now+fecExcuse-time.Second {
		t.Errorf("sedetik lebih sedikit yang hilang: dimaafkan %.2f sampai %v", f.lossOK, f.lossTil-x.now)
	}
	c.log = []PktFate{{1000, 200, 60}}
	if c.Excuse(f); f.lossOK != 0.2 {
		t.Errorf("lebih banyak yang hilang: dimaafkan %.2f", f.lossOK)
	}
	for name, c := range map[string]FecCtl{"cadangannya tidak dikirim": {log: c.log}, "cadangannya menambah yang hilang": {On: 9, bar: 5, log: c.log}} {
		f := NewFlowCtl(x.w, 0, 30000, false, 0)
		if c.Excuse(f); f.lossTil != 0 || f.dripTil != 0 {
			t.Errorf("%s: dimaafkan %.2f", name, f.lossOK)
		}
	}
	// batas awalnya bukan percobaan lagi, yang di atasnya masih
	for limit, loose := range map[int]bool{4000: false, 12000: true} {
		if f.Limit, f.loose = limit, true; true {
			c.Excuse(f)
		}
		if f.loose != loose {
			t.Errorf("%d kbps masih percobaan: %v", limit, f.loose)
		}
	}
	// yang turun sebelum terbukti dikembalikan saat itu juga; yang turun karena antreannya, atau kehilangan yang jauh lebih banyak, tidak
	for name, y := range map[string]struct {
		undo flowUndo
		c    FecCtl
		back bool
	}{
		"hilang acak":                          {flowUndo{limit: 4000, loss: 0.2, known: flowKnown{Width: 9000}}, FecCtl{On: 1, Loss: 0.12}, true},
		"antreannya penuh":                     {flowUndo{limit: 4000, loss: 0.2, queue: true}, FecCtl{On: 1, Loss: 0.12}, false},
		"jauh lebih banyak dari yang biasa":    {flowUndo{limit: 4000, loss: 0.4}, FecCtl{On: 1, Loss: 0.12}, false},
		"belum terbukti":                       {flowUndo{limit: 4000, loss: 0.2}, FecCtl{Loss: 0.12}, false},
		"cadangannya sendiri yang menambahnya": {flowUndo{limit: 4000, loss: 0.2}, FecCtl{On: 9, bar: 3, Loss: 0.12}, false},
	} {
		f.Limit, f.Width, f.Undo = 2000, 0, &y.undo
		if got := y.c.Pardon(f); got != y.back || got != (f.Limit == 4000) || got != (f.Undo == nil) || got != (f.Width == 9000) && name == "hilang acak" {
			t.Errorf("%s: dikembalikan %v, batasnya %d, lebarnya %.0f", name, got, f.Limit, f.Width)
		}
	}
	if f.Undo = nil; c.Pardon(f) {
		t.Error("tidak ada yang turun, tetapi dikembalikan")
	}
	// batas yang turun diukur dari gambar yang sudah memberi tempat: dinyatakan lagi untuk seluruhnya, tetapi tetap turun
	for _, y := range []struct {
		to    int
		share float64
		want  int
	}{{1500, 0.5, 3000}, {1500, 1, 1500}, {2500, 0.5, 3600}, {700, 0.9, 777}} {
		f.Limit = 4000
		f.set(y.to)
		if f.cutAt = f.changed; true {
			f.Whole(4000, y.share)
		}
		if f.Limit != y.want {
			t.Errorf("4000 turun ke %d dengan bagian %.1f: %d, harusnya %d", y.to, y.share, f.Limit, y.want)
		}
	}
	if f.set(5000); f.Limit != 5000 {
		t.Fatal(f.Limit)
	}
	f.cutAt = 0
	if f.Whole(8000, 0.5); f.Limit != 5000 {
		t.Errorf("diturunkan sebab lain, tetapi diubah menjadi %d", f.Limit)
	}
}

// Gambar yang memenuhi bagiannya terhitung tertahan batasnya, seperti yang memenuhi seluruhnya tanpa cadangan, dan tidak dua kali.
func TestFlowHungry(t *testing.T) {
	for _, y := range []struct {
		kbps   int
		share  float64
		hunger bool
		run    bool
	}{{1900, 0.5, true, true}, {1900, 1, false, false}, {1200, 0.5, false, true}, {600, 0.5, false, false}, {3900, 0.9, false, false}} {
		x := newWireTest()
		f := NewFlowCtl(x.w, 0, 30000, false, 0)
		x.now += time.Second
		for range 10 {
			x.now += wireSlot
			f.Hungry(y.share)
			for range 10 {
				x.w.write(&rtp.Header{SSRC: 7}, make([]byte, y.kbps*125/100), true, x.out)
			}
		}
		if y.hunger != (f.hunger >= 8) || y.run != (f.run >= 8*wireSlot) || !y.hunger && f.hunger > 0 || !y.run && f.run > 0 {
			t.Errorf("%d dari 4000 kbps, bagiannya %.1f: tertahan %d kali, ramai %v", y.kbps, y.share, f.hunger, f.run)
		}
	}
}

// Selagi jalurnya diuji cadangannya ikut terhitung: kalau tidak, jalur 8 Mbps terbaca lebih sempit sebanyak cadangannya.
func TestSpareInQuiz(t *testing.T) {
	x := newWireTest()
	x.w.beside(1000) // tidak sedang diuji
	(*wire)(nil).beside(1000)
	q := &quiz{from: x.now, total: 8000}
	x.w.quiz = q
	x.w.beside(1000)
	if x.now += quizCell; q.cells[0].sent != 1000 || q.owe != -1000 {
		t.Errorf("tercatat %d byte, isiannya berkurang %.0f", q.cells[0].sent, -q.owe)
	}
	if x.w.beside(1e6); q.cells[1].sent != 1e6 || q.owe != -q.total*125/4 {
		t.Errorf("yang besar: tercatat %d, isiannya berkurang %.0f", q.cells[1].sent, -q.owe)
	}
	q.done = true
	if x.w.beside(1000); q.cells[1].sent != 1e6 {
		t.Error("ujiannya sudah selesai, tetapi masih dicatat")
	}
	// lewat pacer, dan hanya cadangannya
	x.w.quiz = &quiz{from: x.now, total: 8000}
	sc := &StreamCtl{Wire: x.w, Pace: x.p}
	s := newSpareTest(0.1, 1e6)
	s.f.stream = func(uint32) *StreamCtl { return sc }
	s.picture(rand.New(rand.NewSource(1)), 1, 8)
	x.p.pump()
	if s.made == 0 || x.w.quiz.cells[0].sent != s.bytes {
		t.Errorf("%d cadangan, %d byte, tercatat %d", s.made, s.bytes, x.w.quiz.cells[0].sent)
	}
}

// Tempat untuk gambar dan cadangannya: paling banyak sebanyak yang terbukti terbawa.
func TestFecRoom(t *testing.T) {
	for name, x := range map[string]struct {
		change     func(c *FlowCtl)
		plus, most float64 // dibanding gambarnya
	}{ // dua yang terakhir lebarnya terukur
		"baru mulai":       {func(*FlowCtl) {}, fecPlus, fecDouble},
		"di bawah awalnya": {func(c *FlowCtl) { c.Limit = 1000 }, fecPlus, fecDouble},
		"sudah naik":       {func(c *FlowCtl) { c.Limit = 12000 }, fecPlus, fecAsked},
		"antreannya berisi": {func(c *FlowCtl) {
			c.recent = []time.Duration{time.Millisecond, 60 * time.Millisecond, 70 * time.Millisecond}
		}, 1, 1},
		"selebar langganannya":      {func(c *FlowCtl) { c.Limit, c.Width = 17000, 20000 }, 1, 1},
		"langganannya jauh di atas": {func(c *FlowCtl) { c.Limit, c.Width = 9400, 40000 }, fecPlus, 3.4},
	} {
		c := NewFlowCtl(newWireTest().w, 0, 30000, false, 0)
		x.change(c)
		near := func(a, b float64) bool { return a > b-0.01 && a < b+0.01 }
		if r := c.Room(); !near(r.used*c.Ratio/float64(c.Limit), 1) || !near(r.plus/r.used, x.plus) || !near(r.most/r.used, x.most) {
			t.Errorf("%s: %+v, harusnya %.2f, lalu %.2f kali", name, r, x.plus, x.most)
		} else if r.known != strings.Contains(name, "langganannya") || r.limit != c.Limit {
			t.Errorf("%s: %+v, batasnya %d", name, r, c.Limit)
		}
	}
}

// Gambar dilepas paling pelan secepat jalur yang terukur ujian. Belum terukur: selama cadangannya dikirim, dan tidak menambah yang hilang,
// ekor gambar yang besar dipercepat.
func TestFecPace(t *testing.T) {
	usual := NetPace(8000)
	rate := usual.Rate / 125 // kbps
	for name, x := range map[string]struct {
		c           FecCtl
		width       float64
		least, rush float64 // kbps
	}{
		"tanpa cadangan":           {FecCtl{}, 0, usual.least / 125, 0},
		"belum terukur":            {FecCtl{On: 1}, 0, usual.least / 125, rate},
		"menambah yang hilang":     {FecCtl{On: 1, bar: 9}, 0, usual.least / 125, 0},
		"terukur":                  {FecCtl{On: 1}, 12000, 12000, 0},
		"terukur, tanpa cadangan":  {FecCtl{}, 12000, 12000, 0},
		"lebih lebar dari lajunya": {FecCtl{}, 50000, rate, 0},
		"lebih sempit":             {FecCtl{}, 3000, usual.least / 125, 0},
	} {
		f := NewFlowCtl(newWireTest().w, 0, 30000, false, 0)
		f.Width = x.width
		if p := x.c.Pace(usual, f); p.Rate != usual.Rate || math.Abs(p.least/125-x.least) > 1 || math.Abs(p.rush/125-x.rush) > 1 {
			t.Errorf("%s: %+v, harusnya paling pelan %.0f dan ekornya %.0f kbps", name, p, x.least, x.rush)
		}
	}
}

// spares = byte paket cadangan seluruhnya.
func (r *flowRes) spares() (sum int) {
	for _, b := range r.spare {
		sum += b
	}
	return
}

// telat = berapa lama sesudah dibuat 95% gambarnya tampil (ms), sesudah sepuluh detik pertama.
func (r *flowRes) telat() float64 {
	var late []float64
	last := time.Duration(0)
	for _, f := range r.view.fr {
		if f.done > 0 {
			if last = max(last, f.done); f.at > r.view.begin+10*time.Second {
				late = append(late, float64((last-f.at)/time.Millisecond))
			}
		}
	}
	slices.Sort(late)
	return late[len(late)*95/100]
}

// Di jaringan yang kehilangan paket gambarnya tidak tersendat dan tidak terlambat, seburuk apa pun; di yang bersih atau sempit tidak ada yang
// dikirim percuma.
func TestFlowSpare(t *testing.T) {
	video, full := constant(20000), constant(40000)
	far := func(d time.Duration) func(float64) time.Duration { return func(float64) time.Duration { return d } }
	for name, x := range map[string]struct {
		flowNet
		most  int     // sendatan dalam dua menit
		telat float64 // ms
		least int     // kbps gambarnya di menit yang kedua
	}{
		"0,5% di jalur 30 ms":         {flowNet{loss: constant(0.005)}, 25, 50, 19000},
		"0,5% di jalur 80 ms":         {flowNet{loss: constant(0.005), delay: far(40 * time.Millisecond)}, 25, 75, 19000},
		"0,5%, memenuhi 10 Mbps":      {flowNet{loss: constant(0.005), want: full, kbps: constant(10000), delay: far(25 * time.Millisecond), jitter: 3 * time.Millisecond}, 25, 65, 6000},
		"0,1%, memenuhi 30 Mbps":      {flowNet{loss: constant(0.001), want: full, kbps: constant(30000), delay: far(25 * time.Millisecond), jitter: 3 * time.Millisecond}, 40, 70, 17000},
		"jarang":                      {flowNet{loss: constant(0.0005)}, 40, 50, 19000},
		"3%, 30 Mbps":                 {flowNet{loss: constant(0.03), kbps: constant(30000), delay: far(25 * time.Millisecond), jitter: 3 * time.Millisecond}, 25, 65, 15000},
		"6%, 10 Mbps":                 {flowNet{loss: constant(0.06), kbps: constant(10000), delay: far(25 * time.Millisecond), jitter: 3 * time.Millisecond}, 25, 65, 4200},
		"12%, 10 Mbps":                {flowNet{loss: constant(0.12), kbps: constant(10000), delay: far(25 * time.Millisecond), jitter: 3 * time.Millisecond}, 25, 65, 3200},
		"12%, 30 Mbps":                {flowNet{loss: constant(0.12), kbps: constant(30000), delay: far(25 * time.Millisecond), jitter: 3 * time.Millisecond}, 25, 65, 10000},
		"20%, 100 Mbps, jauh":         {flowNet{loss: constant(0.2), delay: far(80 * time.Millisecond), jitter: 3 * time.Millisecond}, 40, 120, 9000},
		"12%, gambarnya sepi":         {flowNet{loss: constant(0.12), want: constant(2000), delay: far(25 * time.Millisecond)}, 25, 65, 1900},
		"12%, menggulir dan berhenti": {flowNet{loss: constant(0.12), want: ramai(1, 2, 20000, 300), kbps: constant(30000), delay: far(25 * time.Millisecond), jitter: 3 * time.Millisecond}, 25, 65, 3500},
		"menjadi 9% di tengah":        {flowNet{loss: func(s float64) float64 { return map[bool]float64{true: 0.09}[s > 40] }, kbps: constant(30000), delay: far(25 * time.Millisecond)}, 60, 65, 11000},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := x.flowNet
			if n.secs, n.queue, n.vbv = 120, 100*time.Millisecond, true; n.kbps == nil {
				n.kbps = constant(100000)
			}
			if n.want == nil {
				n.want = video
			}
			r := n.run()
			kbps := 0
			for _, b := range r.sent[60:120] {
				kbps += b * 8 / 60000
			}
			if h := r.hitches(n); h > x.most || r.telat() > x.telat || r.held > 25 || kbps < x.least {
				n.noFEC = true
				old := n.run()
				t.Errorf("tersendat %d kali (paling banyak %d), 95%% tampil dalam %.0f ms (%.0f), ditahan %d detik, gambarnya %d kbps (%d); tanpa cadangan %d kali, %.0f ms, %d detik",
					h, x.most, r.telat(), x.telat, r.held, kbps, x.least, old.hitches(n), old.telat(), old.held)
			} else {
				t.Logf("tersendat %d kali, %.0f ms, ditahan %d detik, gambarnya %d kbps, akhirnya %d, %d kbps cadangan, %d kali berganti", h, r.telat(), r.held, kbps, r.last, r.spares()*8/120000, r.restarts)
			}
		})
	}
	for name, n := range map[string]flowNet{
		"bersih":         {kbps: constant(100000), queue: 100 * time.Millisecond, want: video},
		"antrean pendek": {kbps: constant(50000), queue: 8 * time.Millisecond, want: video},
		"langganan 5":    {kbps: constant(5000), queue: 50 * time.Millisecond, want: constant(40000)},
		"langganan 20":   {kbps: constant(20000), queue: 100 * time.Millisecond, want: constant(40000)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n.secs = 120
			r := n.run()
			n.noFEC = true
			if old := n.run(); r.spares() > 200000 || r.hitches(n) > old.hitches(n) {
				t.Errorf("%d byte cadangan, tersendat %d kali; tanpa itu %d", r.spares(), r.hitches(n), old.hitches(n))
			}
		})
	}
}

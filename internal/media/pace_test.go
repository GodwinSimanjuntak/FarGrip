package media

import (
	"bytes"
	"math/rand"
	"strings"
	"testing"
	"time"

	"github.com/pion/rtp/codecs"
)

// paceRun menjalankan paceCtl selama secs detik di PC yang sanggup can(detik) fps, dan mengembalikan jumlah detik di bawah
// pilihan dan jumlah pergantian.
func paceRun(c *paceCtl, secs, pick int, can func(int) float64) (low, changes int) {
	now := time.Unix(1000, 0)
	for i := 0; i < secs; i++ {
		want := pick
		if c.limit > 0 {
			want = c.limit
		}
		if c.observe(now.Add(time.Duration(i)*time.Second), min(can(i), float64(want)), want) {
			changes++
		}
		if c.limit > 0 {
			low++
		}
	}
	return
}

func TestPaceCtl(t *testing.T) {
	always := func(fps float64) func(int) float64 { return func(int) float64 { return fps } }
	for _, x := range []struct {
		can   float64
		pick  int
		limit int // sesudah 10 detik; 0 = pilihan pengguna
	}{{25, 60, 30}, {45, 60, 30}, {50, 60, 0}, {60, 60, 0}, {85, 120, 90}, {76, 120, 60}, {110, 144, 120}, {110, 120, 0}, {20, 30, 0}, {0, 60, 0}} {
		var c paceCtl
		if paceRun(&c, 10, x.pick, always(x.can)); c.limit != x.limit {
			t.Errorf("sanggup %.0f dari %d fps: batas %d, harusnya %d", x.can, x.pick, c.limit, x.limit)
		}
	}
	// yang selalu lambat tetap di 30 dengan sedikit percobaan; yang hanya sesekali sibuk kehilangan kira-kira selama sibuknya
	var c paceCtl
	if low, ch := paceRun(&c, 3600, 60, always(25)); low < 3500 || ch > 25 {
		t.Errorf("selalu lambat, 1 jam: %d detik di 30 fps, %d pergantian", low, ch)
	}
	for _, x := range []struct{ busy, every int }{{6, 120}, {10, 180}, {15, 300}, {15, 600}} {
		var c paceCtl
		low, _ := paceRun(&c, 3600, 60, func(i int) float64 {
			if i%x.every < x.busy {
				return 25
			}
			return 60
		})
		if limit := 3600 / x.every * (x.busy + 20); low > limit {
			t.Errorf("sibuk %d detik tiap %d: %d detik di 30 fps dalam sejam, paling banyak %d", x.busy, x.every, low, limit)
		}
	}
	// tersendat dua detik, atau lambat hanya selama menggulir, bukan alasan
	c = paceCtl{}
	if low, _ := paceRun(&c, 600, 60, func(i int) float64 { return []float64{25, 25, 60, 60, 60, 60, 60, 60}[i%8] }); low != 0 {
		t.Errorf("tersendat dua detik tiap delapan: %d detik di bawah pilihan", low)
	}
}

func TestGrabCount(t *testing.T) {
	var g grabCount
	at := time.Hour
	feed := func(n int, gap time.Duration) {
		for i := 0; i < n; i++ {
			at += gap
			g.add(at)
		}
	}
	feed(61, time.Second/60)
	if r := g.rate(time.Second); r < 59 || r > 61 {
		t.Errorf("60 fps terbaca %.1f", r)
	}
	feed(1, 3*time.Second) // tangkapannya sempat berhenti: jeda itu bukan lambat
	feed(30, time.Second/30)
	if r := g.rate(time.Second); r < 29 || r > 31 {
		t.Errorf("30 fps sesudah jeda terbaca %.1f", r)
	}
	if feed(5, time.Second/30); g.rate(time.Second) != 0 {
		t.Error("seperenam detik dianggap cukup untuk menilai")
	}
	if g.rate(time.Second) != 0 {
		t.Error("tidak ada frame, tetapi terukur")
	}
}

func TestGrabLines(t *testing.T) {
	n, rest := 0, &bytes.Buffer{}
	g := &grabLines{rest: rest, frame: func() { n++ }}
	in := "frame:0    pts:0       pts_time:0\nbdgrab=1\n[ddagrab] AcquireNextFrame gagal\nframe:1    pts:1       pts_time:0.0166667\nbdgrab=1\ngalat lain\n"
	for len(in) > 0 { // potongan pipa tidak mengikuti baris
		k := min(7, len(in))
		g.Write([]byte(in[:k]))
		in = in[k:]
	}
	if n != 2 || rest.String() != "[ddagrab] AcquireNextFrame gagal\ngalat lain\n" {
		t.Errorf("%d frame, sisanya %q", n, rest)
	}
	g.Write(bytes.Repeat([]byte("x"), 10000))
	if len(g.part) > 4096 {
		t.Errorf("baris tanpa akhir menumpuk %d byte", len(g.part))
	}
}

func TestKeyGate(t *testing.T) {
	var k KeyGate
	now, n := time.Unix(1000, 0), 0
	for i := 0; i < 600; i++ {
		if k.Allow(now.Add(time.Duration(i) * time.Second)) {
			n++
		}
	}
	if n < 30 || n > 34 { // tiga sekaligus, lalu satu tiap 20 detik
		t.Errorf("%d keyframe dalam 10 menit bagi yang memintanya tiap detik", n)
	}
	if k = (KeyGate{}); !k.Allow(now) || !k.Allow(now) || !k.Allow(now) || k.Allow(now) {
		t.Error("tiga permintaan pertama harus lolos, yang keempat tidak")
	}
}

// Potongan kecil digabung, isinya tidak berubah, dan yang besar tetap dipecah.
func TestPackPayloader(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	nal := func(typ byte, size int) []byte {
		b := make([]byte, size)
		for i := range b {
			b[i] = byte(1 + rng.Intn(255)) // tanpa nol: tidak ada kode awal palsu
		}
		b[0] = 0x60 | typ
		return b
	}
	frame := func(nals ...[]byte) (b []byte) {
		for _, n := range nals {
			b = append(append(b, 0, 0, 0, 1), n...)
		}
		return
	}
	small := make([][]byte, 16)
	for i := range small {
		small[i] = nal(1, 20+i)
	}
	// paket gabungan sepenting potongannya yang terpenting (NRI)
	low := nal(1, 20)
	low[0] = 1
	for _, f := range [][]byte{frame(low, small[0], low), frame(low, low)} {
		want := byte(0x78)
		if bytes.Equal(f, frame(low, low)) {
			want = 24
		}
		if out := (&packPayloader{}).Payload(1188, f); len(out) != 1 || out[0][0] != want {
			t.Errorf("kepala paket gabungan %x, harusnya %x", out[0][0], want)
		}
	}
	for _, x := range []struct {
		name  string
		frame []byte
		most  int // paket
	}{
		{"layar diam, 16 potongan", frame(small...), 1},
		{"keyframe", frame(nal(7, 30), nal(8, 6), nal(5, 3000), nal(5, 200), nal(5, 300)), 5},
		{"campuran", frame(nal(1, 500), nal(1, 600), nal(1, 700), nal(1, 5000), nal(1, 40), nal(1, 40)), 8},
	} {
		p, de := &packPayloader{}, &codecs.H264Packet{}
		var got []byte
		out := p.Payload(1188, x.frame)
		for _, b := range out {
			if len(b) > 1188 {
				t.Errorf("%s: paket %d byte", x.name, len(b))
			}
			b, err := de.Unmarshal(b)
			if err != nil {
				t.Fatalf("%s: %v", x.name, err)
			}
			got = append(got, b...)
		}
		if !bytes.Equal(got, x.frame) || len(out) > x.most {
			t.Errorf("%s: %d paket (paling banyak %d), isinya sama %v", x.name, len(out), x.most, bytes.Equal(got, x.frame))
		}
	}
	if len((&packPayloader{}).Payload(1188, nil)) != 0 {
		t.Error("frame kosong menghasilkan paket")
	}
	if !strings.Contains(grabFilter, grabKey) {
		t.Error("saringan dan pembacanya memakai kunci yang berbeda")
	}
}

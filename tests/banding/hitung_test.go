package main

import (
	"math"
	"math/rand/v2"
	"strings"
	"testing"
)

// layarUji menggambar halaman uji seperti uji.html ke gambar layar penuh, dengan halamannya di kotak k, terangnya disempitkan dan diberi
// derau seperti video yang dikompres.
func layarUji(w, h int, k kotak, b [6]byte, derau int) []byte {
	px := make([]byte, w*h*4)
	isi := func(x0, y0, x1, y1 float64, r, g, bl int) {
		for y := int(y0); y < int(y1); y++ {
			for x := int(x0); x < int(x1); x++ {
				p := px[(int(k.Y0)+y)*w*4+(int(k.X0)+x)*4:]
				for i, v := range []int{bl, g, r} {
					p[i] = byte(min(255, max(0, 16+v*219/255+rand.IntN(2*derau+1)-derau)))
				}
			}
		}
	}
	W, H := float64(k.X1-k.X0), float64(k.Y1-k.Y0)
	isi(0, 0, W, H, 246, 247, 249)
	dx, dy, x0, y0 := W*lebar/kolom, H*tinggi/baris, W*kiri, H*atas
	isi(x0-dx/4, y0-dy/4, x0+W*lebar+dx/4, y0+H*tinggi+dy/4, 0, 0, 0)
	for i := range kolom * baris {
		if b[i>>3]>>(i&7)&1 == 1 {
			x, y := x0+float64(i%kolom)*dx, y0+float64(i/kolom)*dy
			isi(x, y, x+dx, y+dy, 255, 255, 255)
		}
	}
	s := H * 0.035
	for _, c := range [][2]float64{{0, 0}, {W - s, 0}, {0, H - s}, {W - s, H - s}} {
		isi(c[0], c[1], c[0]+s, c[1]+s, 0, 208, 0)
	}
	return px
}

func kodeUji(nomor, jam int, kanan bool, klik int, gerak bool) (b [6]byte) {
	b = [6]byte{byte(nomor), byte(nomor>>8) | byte(jam&15)<<4, byte(jam >> 4), byte(jam >> 12), byte(jam>>20) | byte(btoi(kanan))<<2 | byte(klik)<<3 | byte(btoi(gerak))<<7}
	b[5] = crc8(b[:5])
	return b
}

// Halamannya ditemukan dan terbaca di layar yang penuh, yang bertepi hitam, dan yang kecil, juga dari gambar yang berderau.
func TestBaca(t *testing.T) {
	mau := gambar{Nomor: 3021, Jam: 2_345_678, Kanan: true, Klik: 11, Gerak: true}
	for _, u := range []struct {
		w, h int
		k    kotak
	}{{1920, 1080, kotak{0, 0, 1920, 1080}}, {1920, 1200, kotak{0, 60, 1920, 1140}}, {1366, 768, kotak{171, 0, 1195, 768}}, {800, 600, kotak{100, 90, 740, 450}}} {
		px := layarUji(u.w, u.h, u.k, kodeUji(mau.Nomor, mau.Jam, mau.Kanan, mau.Klik, mau.Gerak), 24)
		k, ok := cariHalaman(px, u.w*4, u.w, u.h)
		if !ok {
			t.Errorf("%dx%d: halamannya tidak ditemukan, %+v", u.w, u.h, k)
			continue
		}
		if d := max(abs(k.X0-u.k.X0), abs(k.Y0-u.k.Y0), abs(k.X1-u.k.X1), abs(k.Y1-u.k.Y1)); d > 6 {
			t.Errorf("%dx%d: letaknya %+v, harusnya %+v", u.w, u.h, k, u.k)
		}
		q := k.kode()
		g, ok := baca(terang(px[int(q.Y0)*u.w*4+int(q.X0)*4:], u.w*4, q))
		if g.T = 0; !ok || g != mau {
			t.Errorf("%dx%d: terbaca %+v (%v), harusnya %+v", u.w, u.h, g, ok, mau)
		}
	}
	rusak := kodeUji(5, 9, false, 0, false)
	rusak[2] ^= 4
	px := layarUji(800, 600, kotak{0, 0, 800, 600}, rusak, 0)
	q := kotak{0, 0, 800, 600}.kode()
	if g, ok := baca(terang(px[int(q.Y0)*800*4+int(q.X0)*4:], 800*4, q)); ok || g.Nomor != -1 {
		t.Errorf("kode yang rusak terbaca sebagai %+v", g)
	}
	if _, ok := cariHalaman(make([]byte, 800*600*4), 800*4, 800, 600); ok {
		t.Error("halaman ditemukan di layar kosong")
	}
}

func abs(v int32) int32 { return max(v, -v) }

func dekat(a, b, t float64) bool { return math.Abs(a-b) <= t }

// Aliran 60 gambar per detik yang rata, lalu yang sama dengan satu macet dan sebagian gambar hilang; jam halamannya melewati nol.
func TestHitung(t *testing.T) {
	semua := func(gambar) bool { return true }
	var rata, patah []gambar
	jam0 := jamPenuh - 3000
	for i := range 600 { // 10 detik
		jam := float64(i) * 1000 / 60
		g := gambar{T: int64((jam + 40) * 1000), Nomor: (4000 + i) % nomorPenuh, Jam: (jam0 + int(jam)) % jamPenuh}
		rata = append(rata, g, gambar{T: g.T + 5000, Nomor: g.Nomor, Jam: g.Jam}, gambar{T: g.T + 6000, Nomor: -1})
		if i >= 300 && i < 330 { // setengah detik tertahan, lalu datang sekaligus
			g.T = int64((330*1000.0/60 + 40 + float64(i-300)) * 1000)
		} else if i%4 == 1 {
			continue
		}
		patah = append(patah, g)
	}
	n := hitung(rata, nil, semua)
	if !dekat(n.FPS, 60, 0.3) || !dekat(n.Sumber, 60, 0.3) || !dekat(n.Jeda95, 16.7, 0.5) || n.Macet != 0 || n.Goyang > 1.1 || n.Telat95 > 1.1 || !dekat(n.Rusak, 33.3, 0.1) {
		t.Errorf("aliran yang rata dinilai %+v", n)
	}
	n = hitung(patah, nil, semua)
	if !dekat(n.FPS, 46, 1.5) || !dekat(n.Sumber, 60, 0.3) || !dekat(n.JedaMax, 517, 20) || n.Macet != 6 || n.Telat95 < 100 {
		t.Errorf("aliran yang patah dinilai %+v", n)
	}

	in := []masukan{{T: 1_000_000, Balo: 1_080_000}, {T: 2_000_000, Balo: 2_100_000}, {T: 3_000_000, Klik: true, Balo: 3_060_000}, {T: 4_000_000}}
	if n = hitung(rata, in, semua); n.Geser50 != 80 || n.Geser95 != 100 || n.Klik50 != 60 || n.Hilang != 1 {
		t.Errorf("mouse dinilai %+v", n)
	}
	for i := range rata { // separuh kedua menggulir: masing-masing dinilai sendiri
		rata[i].Gerak = rata[i].Nomor >= 0 && i >= len(rata)/2
	}
	diam, gerak := hitung(rata, in, func(g gambar) bool { return !g.Gerak }), hitung(rata, in, func(g gambar) bool { return g.Gerak })
	if !dekat(diam.FPS, 60, 0.5) || !dekat(gerak.FPS, 60, 0.5) || diam.Hilang+gerak.Hilang != 1 {
		t.Errorf("dipisah: %+v dan %+v", diam, gerak)
	}
}

func TestTabel(t *testing.T) {
	hs := []hasil{{Aplikasi: "Aplikasi lain", Gerak: nilai{FPS: 59}}, {Aplikasi: "FarGrip", Gerak: nilai{FPS: 40}}, {Aplikasi: "FarGrip", Gerak: nilai{FPS: 50}}, {Aplikasi: "FarGrip", Gerak: nilai{FPS: 44}}}
	s := tabel(hs)
	for _, mau := range []string{"FarGrip (3x)", "Aplikasi lain (1x)", "0.0 / 44.0", "0.0 / 59.0"} {
		if !strings.Contains(s, mau) {
			t.Errorf("tabelnya tanpa %q:\n%s", mau, s)
		}
	}
}

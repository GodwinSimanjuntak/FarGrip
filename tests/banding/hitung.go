// Alat banding: dua aplikasi remote desktop, mis. FarGrip dan aplikasi lain, diukur dengan ukuran yang sama dari gambar yang sungguh tampil di
// layar pengontrol. Halaman ujinya (uji.html) dibuka di PC yang diremote. Pemakaian: lihat main_windows.go.
package main

import (
	"fmt"
	"math"
	"slices"
	"strings"
)

// Letak kotak-kotaknya di halaman uji, sebagai bagian dari lebar dan tingginya.
const (
	kolom, baris  = 16, 3
	kiri, atas    = 0.10, 0.62
	lebar, tinggi = 0.80, 0.24
	jamPenuh      = 1 << 22 // ms; jam halamannya mulai lagi dari nol
	nomorPenuh    = 1 << 12
)

// gambar = satu gambar sesi yang tampil di layar pengontrol.
type gambar struct {
	T     int64 // µs sejak pengukurannya mulai, saat Windows menampilkannya
	Nomor int   // nomor gambarnya di halaman uji, -1 = tidak terbaca
	Jam   int   // jam halaman uji saat gambarnya dibuat, ms
	Kanan bool  // mouse-nya di separuh kanan halaman
	Klik  int   // klik yang sudah sampai, 0 sampai 15
	Gerak bool  // halamannya sedang menggulir
}

func crc8(b []byte) (r byte) {
	for _, x := range b {
		r ^= x
		for range 8 {
			if r&128 != 0 {
				r = r<<1 ^ 7
			} else {
				r <<= 1
			}
		}
	}
	return r
}

// baca menerjemahkan terang ke-48 kotaknya. false = bukan kode halaman uji, atau rusak.
func baca(terang [kolom * baris]float64) (g gambar, ok bool) {
	lo, hi := slices.Min(terang[:]), slices.Max(terang[:])
	if hi-lo < 60 {
		return gambar{Nomor: -1}, false
	}
	var b [6]byte
	for i, v := range terang {
		if v > (lo+hi)/2 {
			b[i>>3] |= 1 << (i & 7)
		}
	}
	if crc8(b[:5]) != b[5] {
		return gambar{Nomor: -1}, false
	}
	return gambar{Nomor: int(b[0]) | int(b[1]&15)<<8, Jam: int(b[1]>>4) | int(b[2])<<4 | int(b[3])<<12 | int(b[4]&3)<<20,
		Kanan: b[4]>>2&1 == 1, Klik: int(b[4] >> 3 & 15), Gerak: b[4]>>7 == 1}, true
}

// kotak = sebagian layar, dalam piksel.
type kotak struct{ X0, Y0, X1, Y1 int32 }

func (k kotak) String() string { return fmt.Sprintf("%dx%d", k.X1-k.X0, k.Y1-k.Y0) }

// cariHalaman mencari keempat kotak hijau di gambar layar penuh.
func cariHalaman(px []byte, jarak, w, h int) (k kotak, ok bool) {
	hijau := func(x, y int) bool {
		if x < 0 || y < 0 || x >= w || y >= h {
			return false
		}
		p := px[y*jarak+x*4:]
		return p[1] > 130 && int(p[1])-int(max(p[0], p[2])) > 70
	}
	k = kotak{int32(w), int32(h), -1, -1}
	for y := 0; y < h; y += 2 {
		for x := 0; x < w; x += 2 {
			if hijau(x, y) && hijau(x+4, y) && hijau(x-4, y) {
				k = kotak{min(k.X0, int32(x)-4), min(k.Y0, int32(y)), max(k.X1, int32(x)+5), max(k.Y1, int32(y)+1)}
			}
		}
	}
	d := int(k.Y1-k.Y0) / 60 // setengah kotak sudut
	if k.X1-k.X0 < 300 || k.Y1-k.Y0 < 200 {
		return k, false
	}
	x0, y0, x1, y1 := int(k.X0), int(k.Y0), int(k.X1), int(k.Y1)
	return k, hijau(x0+d, y0+d) && hijau(x1-d, y0+d) && hijau(x0+d, y1-d) && hijau(x1-d, y1-d)
}

// kode = letak kotak hitam putihnya di layar, dan pembacanya.
func (k kotak) kode() kotak {
	w, h := float64(k.X1-k.X0), float64(k.Y1-k.Y0)
	return kotak{k.X0 + int32(w*kiri), k.Y0 + int32(h*atas), k.X0 + int32(w*(kiri+lebar)), k.Y0 + int32(h*(atas+tinggi))}
}

func terang(px []byte, jarak int, k kotak) (v [kolom * baris]float64) {
	w, h := float64(k.X1-k.X0), float64(k.Y1-k.Y0)
	for i := range v {
		x, y := int(w*(float64(i%kolom)+0.5)/kolom), int(h*(float64(i/kolom)+0.5)/baris)
		s, n := 0, 0
		for dy := -4; dy <= 4; dy += 2 {
			for dx := -4; dx <= 4; dx += 2 {
				p := px[(y+dy)*jarak+(x+dx)*4:]
				s, n = s+int(p[0])+int(p[1])*2+int(p[2]), n+4
			}
		}
		v[i] = float64(s) / float64(n)
	}
	return v
}

// masukan = satu gerakan atau klik mouse yang dikirim alat ini.
type masukan struct {
	T    int64 // µs, saat dikirim
	Klik bool
	Balo int64 // µs, saat gambar yang menunjukkannya tampil; 0 = tidak pernah
}

// nilai = hasil satu pengukuran untuk satu keadaan halaman.
type nilai struct {
	FPS     float64 `json:"fps"`     // gambar baru per detik di layar pengontrol
	Sumber  float64 `json:"sumber"`  // gambar per detik yang dibuat halamannya
	Jeda50  float64 `json:"jeda50"`  // ms antara dua gambar baru
	Jeda95  float64 `json:"jeda95"`  //
	Jeda99  float64 `json:"jeda99"`  //
	JedaMax float64 `json:"jedaMax"` //
	Macet   int     `json:"macet"`   // jeda di atas 100 ms, per menit
	Goyang  float64 `json:"goyang"`  // ms; P95 selisih jarak tampil dengan jarak aslinya: gerakan yang tidak rata
	Telat50 float64 `json:"telat50"` // ms di belakang gambar tercepat pengukuran itu
	Telat95 float64 `json:"telat95"` //
	Rusak   float64 `json:"rusak"`   // persen gambar yang kodenya tidak terbaca
	Geser50 float64 `json:"geser50"` // ms dari mouse bergerak sampai gambarnya tampil
	Geser95 float64 `json:"geser95"` //
	Klik50  float64 `json:"klik50"`  // ms dari klik sampai gambarnya tampil
	Klik95  float64 `json:"klik95"`  //
	Hilang  int     `json:"hilang"`  // gerakan dan klik yang gambarnya tidak pernah tampil
}

func persentil(v []float64, p float64) float64 {
	if len(v) == 0 {
		return 0
	}
	s := slices.Sorted(slices.Values(v))
	return s[min(len(s)-1, int(math.Ceil(p/100*float64(len(s))))-1+btoi(p == 0))]
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// selisih a-b pada jam yang berputar tiap penuh
func selisih(a, b, penuh int) int {
	d := (a - b) % penuh
	if d < -penuh/2 {
		d += penuh
	} else if d >= penuh/2 {
		d -= penuh
	}
	return d
}

// hitung menilai gambar yang keadaannya cocok dengan pakai.
func hitung(gs []gambar, in []masukan, pakai func(gambar) bool) (n nilai) {
	var jeda, goyang, telat []float64
	var lama *gambar
	rusak, semua, baru, langkah, jam := 0, 0, 0, 0, 0 // jam = jam halamannya tanpa berputar kembali ke nol
	var waktu, asli float64
	for i := range gs {
		g := &gs[i]
		if semua++; g.Nomor < 0 {
			rusak++
			continue
		}
		if lama != nil && g.Nomor == lama.Nomor && g.Jam == lama.Jam {
			continue // gambar yang sama, digambar ulang bersama jendela lain
		}
		maju := 0
		if lama != nil {
			maju = selisih(g.Jam, lama.Jam, jamPenuh)
		}
		jam += maju
		if lama != nil && pakai(*g) && pakai(*lama) {
			dt, dj := float64(g.T-lama.T)/1000, float64(maju)
			if dj < 4000 { // bukan jeda yang melompati keadaan halaman yang lain
				baru++
				langkah += selisih(g.Nomor, lama.Nomor, nomorPenuh)
				waktu, asli = waktu+dt, asli+dj
				jeda, goyang = append(jeda, dt), append(goyang, math.Abs(dt-dj))
				if dt > 100 {
					n.Macet++
				}
			}
		}
		if pakai(*g) {
			telat = append(telat, float64(g.T)/1000-float64(jam))
		}
		lama = g
	}
	if waktu > 0 {
		n.FPS = float64(baru) / waktu * 1000
		n.Macet = int(math.Round(float64(n.Macet) / waktu * 60000))
	}
	if asli > 0 {
		n.Sumber = float64(langkah) / asli * 1000
	}
	if len(telat) > 0 {
		cepat := slices.Min(telat)
		for i := range telat {
			telat[i] -= cepat
		}
	}
	n.Jeda50, n.Jeda95, n.Jeda99, n.JedaMax = persentil(jeda, 50), persentil(jeda, 95), persentil(jeda, 99), persentil(jeda, 100)
	n.Goyang, n.Telat50, n.Telat95 = persentil(goyang, 95), persentil(telat, 50), persentil(telat, 95)
	if semua > 0 {
		n.Rusak = float64(rusak) / float64(semua) * 100
	}
	var geser, klik []float64
	for _, m := range in {
		if !pakai(keadaan(gs, m.T)) {
			continue
		}
		switch ms := float64(m.Balo-m.T) / 1000; {
		case m.Balo == 0:
			n.Hilang++
		case m.Klik:
			klik = append(klik, ms)
		default:
			geser = append(geser, ms)
		}
	}
	n.Geser50, n.Geser95, n.Klik50, n.Klik95 = persentil(geser, 50), persentil(geser, 95), persentil(klik, 50), persentil(klik, 95)
	return n
}

// keadaan = gambar yang terbaca terakhir sebelum t
func keadaan(gs []gambar, t int64) (g gambar) {
	for i := range gs {
		if gs[i].T > t {
			break
		}
		if gs[i].Nomor >= 0 {
			g = gs[i]
		}
	}
	return g
}

// tabel menjejerkan hasil beberapa pengukuran: nilai tengah tiap aplikasi.
func tabel(hs []hasil) string {
	var nama []string
	for _, h := range hs {
		if !slices.Contains(nama, h.Aplikasi) {
			nama = append(nama, h.Aplikasi)
		}
	}
	slices.Sort(nama)
	var b strings.Builder
	fmt.Fprintf(&b, "| %-42s |", "nilai tengah (halaman diam / menggulir)")
	for _, a := range nama {
		n := 0
		for _, h := range hs {
			n += btoi(h.Aplikasi == a)
		}
		fmt.Fprintf(&b, " %-20s |", fmt.Sprintf("%s (%dx)", a, n))
	}
	b.WriteString("\n|" + strings.Repeat("-", 44) + "|" + strings.Repeat(strings.Repeat("-", 22)+"|", len(nama)) + "\n")
	tulis := func(judul string, ambil func(nilai) float64, bentuk string) {
		fmt.Fprintf(&b, "| %-42s |", judul)
		for _, a := range nama {
			var diam, gerak []float64
			for _, h := range hs {
				if h.Aplikasi == a {
					diam, gerak = append(diam, ambil(h.Diam)), append(gerak, ambil(h.Gerak))
				}
			}
			fmt.Fprintf(&b, " %-20s |", fmt.Sprintf(bentuk+" / "+bentuk, persentil(diam, 50), persentil(gerak, 50)))
		}
		b.WriteString("\n")
	}
	tulis("gambar per detik di layarmu", func(n nilai) float64 { return n.FPS }, "%.1f")
	tulis("gambar per detik di halaman ujinya", func(n nilai) float64 { return n.Sumber }, "%.1f")
	tulis("jeda antar gambar, 95% (ms)", func(n nilai) float64 { return n.Jeda95 }, "%.0f")
	tulis("jeda antar gambar, 99% (ms)", func(n nilai) float64 { return n.Jeda99 }, "%.0f")
	tulis("jeda terpanjang (ms)", func(n nilai) float64 { return n.JedaMax }, "%.0f")
	tulis("macet di atas 100 ms, per menit", func(n nilai) float64 { return float64(n.Macet) }, "%.0f")
	tulis("gerakan tidak rata, 95% (ms)", func(n nilai) float64 { return n.Goyang }, "%.0f")
	tulis("tertinggal dari gambar tercepat, 50% (ms)", func(n nilai) float64 { return n.Telat50 }, "%.0f")
	tulis("tertinggal dari gambar tercepat, 95% (ms)", func(n nilai) float64 { return n.Telat95 }, "%.0f")
	tulis("mouse sampai gambar, 50% (ms)", func(n nilai) float64 { return n.Geser50 }, "%.0f")
	tulis("mouse sampai gambar, 95% (ms)", func(n nilai) float64 { return n.Geser95 }, "%.0f")
	tulis("klik sampai gambar, 50% (ms)", func(n nilai) float64 { return n.Klik50 }, "%.0f")
	tulis("klik sampai gambar, 95% (ms)", func(n nilai) float64 { return n.Klik95 }, "%.0f")
	tulis("gerakan dan klik tanpa jawaban", func(n nilai) float64 { return float64(n.Hilang) }, "%.0f")
	tulis("gambar yang rusak (%)", func(n nilai) float64 { return n.Rusak }, "%.1f")
	return b.String()
}

// kartu = kiriman satu kartu jaringan selama pengukuran; menunjukkan lewat mana sesinya jalan.
type kartu struct {
	Nama  string  `json:"nama"`
	Turun float64 `json:"turun"` // Mbps
	Naik  float64 `json:"naik"`
}

// hasil = isi satu berkas pengukuran.
type hasil struct {
	Aplikasi string      `json:"aplikasi"` // nama exe jendela sesinya, atau -nama
	Mulai    string      `json:"mulai"`
	Detik    float64     `json:"detik"`
	Layar    string      `json:"layar"`   // ukuran dan Hz layar pengontrol
	Halaman  string      `json:"halaman"` // ukuran halaman uji di layar itu
	CPU      float64     `json:"cpu"`     // persen, seluruh PC pengontrol
	Kartu    []kartu     `json:"kartu"`
	Ping     [3]float64  `json:"ping"` // ms tengah, ms P95, persen hilang; -1 = tidak diukur
	Diam     nilai       `json:"diam"`
	Gerak    nilai       `json:"gerak"`
	Catatan  []string    `json:"catatan,omitempty"`
	Gambar   [][4]int64  `json:"gambar"`   // T µs, nomor, jam ms, kanan | gerak<<1 | klik<<2
	Masukan  [][3]int64  `json:"masukan"`  // T µs, klik 0/1, tampil µs
	PingRTT  [][2]string `json:"pingRTT"`  // detik ke-, ms atau "hilang"
	PerDetik []string    `json:"perDetik"` // Mbps turun kartu yang paling ramai, tiap detik
}

func (h hasil) kalimat() string {
	k := []string{}
	for _, c := range h.Kartu {
		k = append(k, fmt.Sprintf("%s turun %.1f naik %.2f Mbps", c.Nama, c.Turun, c.Naik))
	}
	ping := "tidak diukur"
	if h.Ping[0] >= 0 {
		ping = fmt.Sprintf("tengah %.0f ms, 95%% %.0f ms, hilang %.1f%%", h.Ping[0], h.Ping[1], h.Ping[2])
	}
	s := fmt.Sprintf("%s %s: layar %s, halaman uji %s, CPU %.0f%%, ping %s, jaringan: %s", h.Mulai, h.Aplikasi, h.Layar, h.Halaman, h.CPU, ping, strings.Join(k, "; "))
	for _, c := range h.Catatan {
		s += "\n  CATATAN: " + c
	}
	return s
}

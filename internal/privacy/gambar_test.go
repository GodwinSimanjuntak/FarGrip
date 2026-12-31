package privacy

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"fargrip/internal/testkit"
)

func fileID(n int) string { return strings.Repeat(string(rune('a'+n)), 20) }

func pngOf(t *testing.T, w, h int, at func(x, y int) color.NRGBA) []byte {
	t.Helper()
	m := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			m.SetNRGBA(x, y, at(x, y))
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, m); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func putPic(t *testing.T, n int, p []byte) string {
	t.Helper()
	if err := Pics.Put(fileID(n), p); err != nil {
		t.Fatal(err)
	}
	return fileID(n)
}

// framed menyusun gambarnya sekarang juga.
func framed(s OverlaySpec, w, h int) (p []uint32, said bool) {
	frames.build(s, []image.Point{{X: w, Y: h}}, func() bool { return true })
	p, said, _ = frames.get(s, w, h)
	return p, said
}

func oldPics(t *testing.T) {
	was := Pics
	Pics = &picStore{}
	t.Cleanup(func() { Pics = was; frames.drop() })
}

var (
	red  = color.NRGBA{255, 0, 0, 255}
	blue = color.NRGBA{0, 0, 255, 255}
)

// Yang diterima dari pengontrol hanya gambar biasa berukuran wajar, dan memorinya terbatas: yang lama tidak dipakai dibuang lebih dulu.
func TestPicStore(t *testing.T) {
	oldPics(t)
	solid := func(int, int) color.NRGBA { return red }
	ok := pngOf(t, 4, 4, solid)
	var jpg bytes.Buffer
	jpeg.Encode(&jpg, image.NewRGBA(image.Rect(0, 0, 8, 8)), nil)
	for name, c := range map[string]struct {
		id string
		p  []byte
		ok bool
	}{
		"PNG":                 {fileID(0), ok, true},
		"JPEG":                {fileID(0), jpg.Bytes(), true},
		"emoji":               {fileID(0), make([]byte, 2*markBytes), true},
		"kosong":              {fileID(0), nil, false},
		"bukan gambar":        {fileID(0), []byte("MZ bukan gambar"), false},
		"terlalu lebar":       {fileID(0), pngOf(t, picSide+1, 1, solid), false},
		"berkas besar":        {fileID(0), make([]byte, PicMax+1), false},
		"emoji lebih dari 12": {fileID(0), make([]byte, (markMax+1)*markBytes), false},
		"nama aneh":           {"../x", ok, false},
	} {
		if err := Pics.Put(c.id, c.p); (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
	big := append(slices.Clone(ok), make([]byte, PicMax-len(ok))...) // sisa di belakang PNG tidak dibaca
	for n := range 6 {
		putPic(t, n, big)
		if n == 3 {
			Pics.get(fileID(0)) // baru saja dipakai: yang dibuang berikutnya yang lain
		}
	}
	sp := OverlaySpec{Pic: fileID(0), Layer: fileID(5), Sheet: fileID(1)}
	if got := sp.Missing(); len(got) != 1 || got[0] != fileID(1) {
		t.Errorf("yang tidak ada: %v", got)
	}
}

// Gambarnya memenuhi monitor berbentuk apa pun, di tengah, atau tampil utuh di atas warna latarnya. Lapisan tulisannya selalu utuh.
func TestOwnFrame(t *testing.T) {
	oldPics(t)
	// kiri merah, kanan biru, dengan garis hijau di tepi atas
	pic := pngOf(t, 160, 90, func(x, y int) color.NRGBA {
		if y < 9 {
			return color.NRGBA{0, 255, 0, 255}
		}
		if x < 80 {
			return red
		}
		return blue
	})
	// tulisan: kotak putih di tengah, sisanya tembus pandang; separuh tembus pandang di bawahnya
	layer := pngOf(t, 160, 90, func(x, y int) color.NRGBA {
		switch {
		case x > 70 && x < 90 && y > 40 && y < 50:
			return color.NRGBA{255, 255, 255, 255}
		case x > 70 && x < 90 && y > 60 && y < 80:
			return color.NRGBA{255, 255, 255, 128}
		}
		return color.NRGBA{}
	})
	sp := OverlaySpec{BG: "#102030", FG: "#FFFFFF", Title: "x"}
	if p, _ := framed(sp, 100, 100); p != nil {
		t.Error("overlay biasa dianggap bergambar")
	}
	sp.Pic, sp.Layer = fileID(0), fileID(1)
	if p, _ := framed(sp, 100, 100); p != nil || len(sp.Missing()) != 2 {
		t.Errorf("berkasnya belum sampai, tapi digambar (%v)", sp.Missing())
	}
	putPic(t, 0, pic)
	if p, said := framed(sp, 100, 100); p == nil || said {
		t.Errorf("gambarnya sudah sampai: %v; tulisannya sudah termasuk: %v", p != nil, said)
	}
	putPic(t, 1, layer)
	near := func(got, want uint32) bool {
		for s := 0; s < 24; s += 8 {
			if d := int(got>>s&255) - int(want>>s&255); d < -6 || d > 6 {
				return false
			}
		}
		return true
	}
	type dot struct {
		x, y int // perseribu lebar dan tinggi
		want uint32
	}
	for _, c := range []struct {
		name  string
		w, h  int
		whole bool
		dots  []dot
	}{
		{"16:9", 1920, 1080, false, []dot{{100, 500, 0xFF0000}, {900, 500, 0x0000FF}, {500, 40, 0x00FF00}, {500, 500, 0xFFFFFF}, {460, 800, 0xFF8080}, {540, 800, 0x8080FF}}},
		{"4:3, tepi kiri kanannya terpotong", 1024, 768, false, []dot{{5, 500, 0xFF0000}, {995, 500, 0x0000FF}, {500, 40, 0x00FF00}, {500, 500, 0xFFFFFF}}},
		{"tegak", 1080, 1920, false, []dot{{100, 150, 0xFF0000}, {900, 900, 0x0000FF}, {500, 500, 0xFFFFFF}}},
		{"sangat lebar, atas bawahnya terpotong", 2560, 720, false, []dot{{100, 40, 0xFF0000}, {900, 990, 0x0000FF}, {500, 500, 0xFFFFFF}}},
		{"utuh di layar tegak", 1080, 1920, true, []dot{{500, 100, 0x102030}, {500, 900, 0x102030}, {100, 500, 0xFF0000}, {900, 500, 0x0000FF}, {500, 500, 0xFFFFFF}}},
		{"lebih kecil dari gambarnya", 40, 30, false, []dot{{100, 500, 0xFF0000}, {900, 500, 0x0000FF}, {500, 500, 0xFFFFFF}}},
	} {
		sp.Whole = c.whole
		p, said := framed(sp, c.w, c.h)
		if len(p) != c.w*c.h || !said {
			t.Fatalf("%s: %d titik, tulisannya termasuk: %v", c.name, len(p), said)
		}
		for _, d := range c.dots {
			if got := p[c.h*d.y/1000*c.w+c.w*d.x/1000]; !near(got, d.want) {
				t.Errorf("%s: di %d,%d perseribu #%06X, harusnya #%06X", c.name, d.x, d.y, got, d.want)
			}
		}
	}
	a, _ := framed(sp, 40, 30)
	if b, _ := framed(sp, 40, 30); &a[0] != &b[0] {
		t.Error("disusun lagi untuk ukuran yang sama")
	}
	sp.BG = "#FFFFFF"
	framed(sp, 40, 30)
	if frames.shown(sp); len(frames.sets) != 1 {
		t.Errorf("gambar jadi dari isi yang lama masih dipegang: %d", len(frames.sets))
	}
	// lapisan yang rusak di tengahnya: tulisannya digambar Windows, bukan hilang
	sp.Layer = putPic(t, 2, layer[:len(layer)*2/3])
	if p, said := framed(sp, 40, 30); p == nil || said {
		t.Errorf("lapisan yang rusak: gambarnya %v, tulisannya dianggap termasuk %v", p != nil, said)
	}
}

// Thread jendelanya hanya memakai get, shown, dan drop. Ketiganya tidak pernah menunggu penyusunan yang sedang berjalan: kalau menunggu, pintasan darurat
// dan pelepasan keyboard-nya ikut tertahan.
func TestFramesNeverWait(t *testing.T) {
	oldPics(t)
	old := OverlaySpec{BG: "#000000", FG: "#FFFFFF", Pic: putPic(t, 0, pngOf(t, 8, 8, func(int, int) color.NRGBA { return red }))}
	next := old
	next.Pic = putPic(t, 1, pngOf(t, 8, 8, func(int, int) color.NRGBA { return blue }))
	framed(old, 64, 36)
	began, finish, built := make(chan bool), make(chan bool), make(chan bool)
	go func() {
		first := true
		frames.build(next, []image.Point{{X: 64, Y: 36}}, func() bool {
			if first {
				first = false
				began <- true
				<-finish
			}
			return true
		})
		close(built)
	}()
	<-began
	done := make(chan bool)
	go func() {
		defer close(done)
		if p, _, late := frames.get(old, 64, 36); p == nil || late {
			t.Error("yang sedang tampil hilang selagi yang baru disusun")
		}
		if p, _, late := frames.get(next, 64, 36); p != nil || !late {
			t.Errorf("yang belum jadi: %v, terlambat %v", p != nil, late)
		}
		frames.shown(old)
		frames.drop() // layarnya dibuka di tengah penyusunan
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("menunggu penyusunan yang sedang berjalan")
	}
	close(finish)
	<-built
	if len(frames.sets) != 0 {
		t.Error("gambar yang selesai sesudah layarnya dibuka tetap dipegang")
	}
	// yang tidak diperlukan lagi tidak disusun
	if frames.build(next, []image.Point{{X: 64, Y: 36}}, func() bool { return false }) || len(frames.sets) != 0 {
		t.Error("disusun padahal sudah diganti")
	}
}

// JPEG bertahap ditolak: yang dibuat khusus bisa butuh berjam-jam untuk dibuka. Yang biasa diterima, juga bila catatannya kebetulan memuat tanda itu.
func TestSlowJPEG(t *testing.T) {
	var b bytes.Buffer
	jpeg.Encode(&b, image.NewRGBA(image.Rect(0, 0, 64, 64)), nil)
	ok := b.Bytes()
	sof, sos := bytes.Index(ok, []byte{0xFF, 0xC0}), bytes.Index(ok, []byte{0xFF, 0xDA})
	slow := slices.Clone(ok)
	slow[sof+1] = 0xC2
	note := slices.Concat(ok[:2], []byte{0xFF, 0xE1, 0, 12, 'E', 'x', 'i', 'f', 0xFF, 0xC2, 0xFF, 0xDA, 0xFF, 0xDA}, ok[2:])
	many := slices.Clone(ok[:len(ok)-2])
	for range 5 {
		many = append(many, ok[sos:len(ok)-2]...)
	}
	for name, c := range map[string]struct {
		p  []byte
		ok bool
	}{"biasa": {ok, true}, "bertahap": {slow, false}, "berlapis banyak": {append(many, 0xFF, 0xD9), false}, "bercatatan": {note, true}, "terpotong sebelum isinya": {ok[:sos], false}} {
		if _, err := picSize(c.p); (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Garis tipis di gambar yang diperkecil jauh tidak hilang, dan warnanya tidak berubah terang.
func TestPlaceShrinks(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 1600, 900))
	for y := range 900 {
		for x := range 1600 {
			c := color.RGBA{0, 0, 0, 255}
			if x%8 == 0 { // seperdelapannya putih
				c = color.RGBA{255, 255, 255, 255}
			}
			src.SetRGBA(x, y, c)
		}
	}
	p := compose(100, 56, 0x123456, src, nil, false)
	for i, c := range p {
		if g := c & 255; g < 20 || g > 44 { // rata-ratanya 32
			t.Fatalf("titik %d = #%06X", i, c)
		}
	}
}

// Emoji yang gambarnya belum sampai atau rusak: tempatnya kosong, tulisannya tetap terbaca.
func TestMarksWithoutPicture(t *testing.T) {
	oldPics(t)
	sp := OverlaySpec{Marks: "😴\n🔥", Sheet: fileID(0)}
	m := marksOf(sp)
	if len(m) != 2 || m[1].K != "🔥" || m[0].px[0] != nil {
		t.Fatalf("belum sampai: %+v", m)
	}
	if got := scPlain("a😴b é", m); got != "A\x80\x01B ?" {
		t.Errorf("tulisannya %q", got)
	}
	drawScene(make([]uint32, 480*270), "kucing", 480, 270, 0, sceneText{Title: "Tidur 😴", Marks: m})
	putPic(t, 0, bytes.Repeat([]byte{255}, 2*markBytes))
	if m = marksOf(sp); len(m[0].px[2]) != 27*27 || !m[0].flat || m[1].px[0][80] != 0xFFFFFFFF {
		t.Errorf("sesudah sampai: %d titik, satu warna %v", len(m[0].px[2]), m[0].flat)
	}
	putPic(t, 0, make([]byte, markBytes)) // hanya satu, padahal ada dua emoji
	sp.Marks += "\n漢"
	if m = marksOf(sp); len(m) != 3 || m[0].px[0] != nil {
		t.Errorf("berkas yang ukurannya salah dipakai: %+v", len(m))
	}
}

// Gambar yang baru sampai hanya menggambar ulang layar yang menyebutnya, dan tidak pernah membukanya lagi.
func TestPrivRedraw(t *testing.T) {
	p, f := newTestOwners(t)
	p.Redraw(fileID(0))
	take(t, p, testkit.KeyA, "s1", OverlaySpec{BG: "#000000", FG: "#FFFFFF", Pic: fileID(0)})
	p.Redraw(fileID(1))
	f.saw(t, "buka")
	p.Redraw(fileID(0))
	f.saw(t, "buka gambar ulang")
	p.Kill(1)
	p.Redraw(fileID(0))
	f.saw(t, "buka gambar ulang")
}

// Yang mengambil alih layar yang sedang tampil, atau hanya mengganti sifatnya, tidak mengganti isinya: di perangkatnya teks overlay itu bisa lain.
func TestPrivRelightSame(t *testing.T) {
	p, _ := newTestOwners(t)
	mine := OverlaySpec{BG: "#0A2540", FG: "#8EE0FF", Title: "Punya saya", ID: "privacy", Scene: "aurora", Keep: true}
	theirs := OverlaySpec{BG: "#0A2540", FG: "#8EE0FF", Title: "Bawaan", ID: "privacy", Scene: "aurora", Still: true}
	if got := p.Relight(theirs, true); got != theirs {
		t.Errorf("belum ada yang tampil: %+v", got)
	}
	take(t, p, testkit.KeyA, "s1", mine)
	want := mine
	want.Keep, want.Still = false, true
	if got := p.Relight(theirs, true); got != want {
		t.Errorf("menjadi %+v", got)
	}
	if got := p.Relight(theirs, false); got != theirs {
		t.Errorf("isi yang sengaja diganti: %+v", got)
	}
	other := theirs
	other.ID = "afk"
	if got := p.Relight(other, true); got != other {
		t.Errorf("overlay lain: %+v", got)
	}
}

// FarGrip yang memulai ulang dirinya menyerahkan juga gambarnya, dan tidak meninggalkannya di PC ini.
func TestPrivHandOverPictures(t *testing.T) {
	oldPics(t)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("AppData", t.TempDir())
	t.Setenv(privEnv, "")
	os.MkdirAll(strings.TrimSuffix(privHandPath(), "privacy-overlay"), 0o700)
	p, _ := newTestOwners(t)
	sp := OverlaySpec{BG: "#000000", FG: "#FFFFFF", ID: "own-1", Pic: fileID(0), Layer: fileID(1), Keep: true}
	putPic(t, 0, pngOf(t, 4, 4, func(int, int) color.NRGBA { return red }))
	putPic(t, 2, pngOf(t, 4, 4, func(int, int) color.NRGBA { return blue })) // tidak sedang dipakai
	take(t, p, testkit.KeyA, "s1", sp)
	env := p.HandOver()
	if len(env) != 1 || len(env[0]) > 1000 {
		t.Fatalf("lingkungannya: %q", env)
	}
	Pics = &picStore{}
	next, f := newTestOwners(t)
	k, v, _ := strings.Cut(env[0], "=")
	t.Setenv(k, v)
	next.TakeOver()
	f.saw(t, "buka")
	if Pics.get(fileID(0)) == nil || Pics.get(fileID(2)) != nil {
		t.Error("gambarnya tidak ikut, atau yang tidak dipakai ikut")
	}
	if _, err := os.Stat(privHandPath()); !os.IsNotExist(err) {
		t.Errorf("berkas serahannya tertinggal: %v", err)
	}
	// serahan yang tidak pernah diambil dibuang waktu FarGrip dimulai lagi
	os.WriteFile(privHandPath(), []byte("{}"), 0o600)
	t.Setenv(k, "")
	next.TakeOver()
	if _, err := os.Stat(privHandPath()); !os.IsNotExist(err) {
		t.Errorf("sisa serahan lama tertinggal: %v", err)
	}
}

func BenchmarkCompose(b *testing.B) {
	pic, layer := image.NewRGBA(image.Rect(0, 0, 1920, 1080)), image.NewRGBA(image.Rect(0, 0, 1920, 1080))
	for i := range pic.Pix {
		pic.Pix[i] = 255
	}
	for _, at := range []image.Point{{1920, 1080}, {3840, 2160}} {
		b.Run(at.String(), func(b *testing.B) {
			for range b.N {
				compose(at.X, at.Y, 0, pic, layer, false)
			}
		})
	}
}

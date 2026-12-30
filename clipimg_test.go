package main

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
	"math/rand"
	"testing"
)

// dib membuat isi CF_DIB uji: w x h, bpp 24/32, bottomUp, bitfields (header lama + 3 masker setelahnya).
func dib(w, h, bpp int, bottomUp, bitfields bool, px func(x, y int) color.NRGBA) []byte {
	le := binary.LittleEndian
	hdr := make([]byte, 40)
	le.PutUint32(hdr[0:], 40)
	le.PutUint32(hdr[4:], uint32(w))
	hh := int32(h)
	if !bottomUp {
		hh = -hh
	}
	le.PutUint32(hdr[8:], uint32(hh))
	le.PutUint16(hdr[12:], 1)
	le.PutUint16(hdr[14:], uint16(bpp))
	out := hdr
	if bitfields {
		le.PutUint32(hdr[16:], 3)
		m := make([]byte, 12)
		le.PutUint32(m[0:], 0x00FF0000)
		le.PutUint32(m[4:], 0x0000FF00)
		le.PutUint32(m[8:], 0x000000FF)
		out = append(out, m...)
	}
	stride := ((w*bpp + 31) / 32) * 4
	pix := make([]byte, stride*h)
	for y := 0; y < h; y++ {
		row := y
		if bottomUp {
			row = h - 1 - y
		}
		for x := 0; x < w; x++ {
			c := px(x, y)
			if bpp == 24 {
				copy(pix[row*stride+x*3:], []byte{c.B, c.G, c.R})
			} else {
				copy(pix[row*stride+x*4:], []byte{c.B, c.G, c.R, c.A})
			}
		}
	}
	return append(out, pix...)
}

func decodePNG(t *testing.T, p []byte) image.Image {
	t.Helper()
	img, err := png.Decode(bytes.NewReader(p))
	if err != nil {
		t.Fatal(err)
	}
	return img
}

func TestDIBToPNG(t *testing.T) {
	pat := func(x, y int) color.NRGBA { return color.NRGBA{uint8(x * 40), uint8(y * 50), uint8(x + y), 255} }
	for _, c := range []struct {
		bpp        int
		up, fields bool
	}{{24, true, false}, {24, false, false}, {32, true, false}, {32, true, true}, {32, false, true}} {
		// lebar 5 piksel: 24-bit butuh padding baris
		p, err := dibToPNG(dib(5, 3, c.bpp, c.up, c.fields, func(x, y int) color.NRGBA { v := pat(x, y); v.A = 0; return v }))
		if err != nil {
			t.Fatalf("%+v: %v", c, err)
		}
		img := decodePNG(t, p)
		if b := img.Bounds(); b.Dx() != 5 || b.Dy() != 3 {
			t.Fatalf("%+v: ukuran %v", c, b)
		}
		for y := 0; y < 3; y++ {
			for x := 0; x < 5; x++ {
				got := color.NRGBAModel.Convert(img.At(x, y)).(color.NRGBA)
				if got != pat(x, y) { // alfa nol semua di DIB 32-bit = tidak dipakai, jadi buram (255)
					t.Fatalf("%+v: piksel (%d,%d) = %v, harusnya %v", c, x, y, got, pat(x, y))
				}
			}
		}
	}
	// alfa yang dipakai sungguhan dipertahankan
	p, err := dibToPNG(dib(2, 2, 32, true, false, func(x, y int) color.NRGBA { return color.NRGBA{10, 20, 30, uint8(100 + x)} }))
	if err != nil {
		t.Fatal(err)
	}
	if got := color.NRGBAModel.Convert(decodePNG(t, p).At(1, 0)).(color.NRGBA); got.A != 101 {
		t.Fatalf("alfa hilang: %v", got)
	}
	// yang tidak didukung / rusak ditolak, tidak panik
	good := dib(4, 4, 32, true, false, pat)
	bad16 := append([]byte(nil), good...)
	binary.LittleEndian.PutUint16(bad16[14:], 16)
	for name, b := range map[string][]byte{"kosong": nil, "pendek": good[:30], "16-bit": bad16, "data kurang": good[:len(good)-5]} {
		if _, err := dibToPNG(b); err == nil {
			t.Errorf("%s diterima", name)
		}
	}
}

func TestPNGToDIBRoundTrip(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 7, 4))
	for y := 0; y < 4; y++ {
		for x := 0; x < 7; x++ {
			img.SetNRGBA(x, y, color.NRGBA{uint8(x * 30), uint8(y * 60), 200, uint8(255 - x)})
		}
	}
	var buf bytes.Buffer
	png.Encode(&buf, img)
	d, err := pngToDIB(buf.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if len(d) != 40+7*4*4 || int32(binary.LittleEndian.Uint32(d[8:])) != 4 {
		t.Fatalf("header DIB: panjang %d", len(d))
	}
	back, err := dibToPNG(d)
	if err != nil {
		t.Fatal(err)
	}
	got := decodePNG(t, back)
	for y := 0; y < 4; y++ {
		for x := 0; x < 7; x++ {
			if c := color.NRGBAModel.Convert(got.At(x, y)).(color.NRGBA); c != img.NRGBAAt(x, y) {
				t.Fatalf("(%d,%d) = %v, harusnya %v", x, y, c, img.NRGBAAt(x, y))
			}
		}
	}
	if _, err := pngToDIB([]byte("bukan png")); err == nil {
		t.Fatal("bukan PNG diterima")
	}
}

func TestClipChunksAssemble(t *testing.T) {
	data := make([]byte, 3*clipChunk+123)
	rand.New(rand.NewSource(1)).Read(data)
	msgs := clipChunks("g1", data)
	if len(msgs) != 4 {
		t.Fatalf("%d potongan", len(msgs))
	}
	var a clipAssembler
	// urutan acak tetap tersusun benar
	for k, i := range []int{2, 0, 3, 1} {
		m := msgs[i]
		out, done, err := a.add(m["id"].(string), m["i"].(int), m["n"].(int), m["d"].(string))
		if err != nil {
			t.Fatal(err)
		}
		if done != (k == 3) {
			t.Fatalf("selesai terlalu cepat/lambat di potongan ke-%d", k)
		}
		if done && !bytes.Equal(out, data) {
			t.Fatal("isi gambar berubah")
		}
	}
	// gambar baru (id lain) membuang sisa yang belum lengkap
	m0 := clipChunks("g2", data)
	a.add("g2", 0, 4, m0[0]["d"].(string))
	if _, done, _ := a.add("g3", 1, 4, m0[1]["d"].(string)); done {
		t.Fatal("potongan gambar berbeda digabung")
	}
	// isian tidak wajar ditolak
	for name, f := range map[string]func() error{
		"n besar":   func() error { _, _, err := a.add("x", 0, clipImgMax/clipChunk+2, "AA=="); return err },
		"i di luar": func() error { _, _, err := a.add("x", 5, 4, "AA=="); return err },
		"bukan b64": func() error { _, _, err := a.add("x", 0, 4, "%%%"); return err },
		"tanpa id":  func() error { _, _, err := a.add("", 0, 1, "AA=="); return err },
	} {
		if f() == nil {
			t.Errorf("%s diterima", name)
		}
	}
}

// pngOf = PNG abu-abu polos w x h (kecil walau gambarnya raksasa).
func pngOf(t *testing.T, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: png.BestSpeed}).Encode(&buf, image.NewGray(image.Rect(0, 0, w, h))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// PNG dari pengontrol dicek ukurannya sebelum dibuka: PNG kecil bisa berisi gambar raksasa yang menghabiskan memori.
func TestPNGToDIBLimits(t *testing.T) {
	if _, err := pngToDIB(pngOf(t, 64, 32)); err != nil {
		t.Fatalf("gambar biasa ditolak: %v", err)
	}
	for name, p := range map[string][]byte{
		"terlalu lebar":         pngOf(t, clipImgMaxPx+1, 1),
		"terlalu banyak piksel": pngOf(t, 8000, 4500),
	} {
		if len(p) > clipImgMax {
			t.Fatalf("%s: PNG uji %d byte, harusnya kecil", name, len(p))
		}
		if _, err := pngToDIB(p); err == nil {
			t.Errorf("%s diterima", name)
		}
	}
}

// CF_DIBV5 BI_BITFIELDS: masker alfa 0 berarti byte keempat bukan alfa (isinya sembarang), gambar tidak tembus pandang.
func TestDIBV5AlphaMask(t *testing.T) {
	for _, c := range []struct {
		mask uint32
		want uint8
	}{{0, 255}, {0xFF000000, 77}} {
		le := binary.LittleEndian
		b := make([]byte, 124+2*2*4)
		le.PutUint32(b[0:], 124)
		le.PutUint32(b[4:], 2)
		le.PutUint32(b[8:], 2)
		le.PutUint16(b[12:], 1)
		le.PutUint16(b[14:], 32)
		le.PutUint32(b[16:], 3)
		le.PutUint32(b[40:], 0x00FF0000)
		le.PutUint32(b[44:], 0x0000FF00)
		le.PutUint32(b[48:], 0x000000FF)
		le.PutUint32(b[52:], c.mask)
		for i := 124; i < len(b); i += 4 {
			copy(b[i:], []byte{30, 20, 10, 77})
		}
		p, err := dibToPNG(b)
		if err != nil {
			t.Fatal(err)
		}
		if got := color.NRGBAModel.Convert(decodePNG(t, p).At(1, 1)).(color.NRGBA); got != (color.NRGBA{10, 20, 30, c.want}) {
			t.Errorf("masker alfa %#x: %v", c.mask, got)
		}
	}
}

// Isi clipboard Windows dibulatkan ke ukuran blok memori: sisa setelah IEND dibuang.
func TestTrimPNG(t *testing.T) {
	p := pngOf(t, 3, 3)
	if got := trimPNG(append(append([]byte(nil), p...), 0, 0, 0, 0, 0, 0, 0)); !bytes.Equal(got, p) {
		t.Fatalf("sisa memori tidak dibuang: %d byte, harusnya %d", len(got), len(p))
	}
	if got := trimPNG(p); !bytes.Equal(got, p) {
		t.Fatal("PNG utuh ikut terpotong")
	}
}

//go:build windows

package main

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"runtime"
	"testing"
)

func clipFormat(t *testing.T, f uintptr) []byte {
	t.Helper()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := cbOpen(); err != nil {
		t.Fatal(err)
	}
	defer procCbClose.Call()
	return cbBytes(f)
}

func testPNG(w, h int, base uint8) (*image.NRGBA, []byte) {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetNRGBA(x, y, color.NRGBA{uint8(x * 40), uint8(y * 60), base, 255})
		}
	}
	var buf bytes.Buffer
	png.Encode(&buf, img)
	return img, buf.Bytes()
}

// Clipboard Windows sungguhan: gambar dari pengontrol (per potongan) masuk sebagai PNG dan CF_DIB, terbaca lagi
// utuh, dan nomor clipboard-nya dicatat supaya tidak dikirim balik ke penonton. Sesi "lihat saja" ditolak.
// Catatan: tes ini menimpa isi clipboard PC yang menjalankannya.
func TestClipboardImageWindows(t *testing.T) {
	img, p := testPNG(6, 4, 90)
	h := &Host{}
	s := &Session{h: h, input: NewInput(nil, nil)}
	for _, m := range clipChunks("t1", p) {
		s.onClipImage(m["id"].(string), m["i"].(int), m["n"].(int), m["d"].(string))
	}
	if r, _, _ := procClipSeq.Call(); h.clipSeq.Load() != uint32(r) {
		t.Fatal("nomor clipboard tidak dicatat: gambar dari pengontrol akan dikirim balik ke penonton")
	}
	got, err := readClipboardImage()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, p) {
		t.Fatalf("format PNG di clipboard berbeda: %d byte, harusnya %d", len(got), len(p))
	}
	// aplikasi yang hanya mengerti CF_DIB (mis. Paint) mendapat gambar yang sama
	q, err := dibToPNG(clipFormat(t, cfDIB))
	if err != nil {
		t.Fatal(err)
	}
	back := decodePNG(t, q)
	for y := 0; y < 4; y++ {
		for x := 0; x < 6; x++ {
			if c := color.NRGBAModel.Convert(back.At(x, y)).(color.NRGBA); c != img.NRGBAAt(x, y) {
				t.Fatalf("CF_DIB (%d,%d) = %v, harusnya %v", x, y, c, img.NRGBAAt(x, y))
			}
		}
	}
	// "lihat saja": clipboard PC ini tidak boleh diubah
	_, p2 := testPNG(3, 3, 200)
	s.input.viewOnly.Store(true)
	for _, m := range clipChunks("t2", p2) {
		s.onClipImage(m["id"].(string), m["i"].(int), m["n"].(int), m["d"].(string))
	}
	if got, err := readClipboardImage(); err != nil || !bytes.Equal(got, p) {
		t.Fatal("sesi lihat saja mengubah clipboard PC ini")
	}
	// teks biasa bukan gambar
	h.setClipboard("teks biasa")
	if _, err := readClipboardImage(); err != errClipboardNoImage {
		t.Fatalf("teks dibaca sebagai gambar: %v", err)
	}
}

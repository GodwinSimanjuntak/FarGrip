package main

// Gambar kecil wallpaper PC ini untuk kartu PC ini di dasbor pengendali. Dikirim host lewat kanal ctrl saat sesi
// mulai (host_windows.go sendWallpaper), jadi kartu PC yang disambung lewat ID + password juga memakai wallpaper-nya,
// bukan hanya mesin akun yang sama (yang wallpaper-nya diunggah ke hub).

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	_ "image/gif" // format wallpaper yang bisa dibaca
	"image/jpeg"
	_ "image/png"
	"os"
)

// wallMaxPixels = batas ukuran wallpaper yang mau didekode (berkas rusak / raksasa tidak menghabiskan memori).
const wallMaxPixels = 80_000_000

// wallThumb = wallpaper (berkas JPEG / PNG / GIF) diperkecil ke lebar paling besar maxW (rasio tetap, tidak pernah
// diperbesar) dan dikodekan JPEG, paling besar maxBytes: kualitas lalu lebarnya diturunkan bila perlu.
func wallThumb(path string, maxW, maxBytes int) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	cfg, _, err := image.DecodeConfig(f)
	if err != nil {
		return nil, err
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width*cfg.Height > wallMaxPixels {
		return nil, errors.New("ukuran wallpaper tidak wajar")
	}
	if _, err := f.Seek(0, 0); err != nil {
		return nil, err
	}
	src, _, err := image.Decode(f)
	if err != nil {
		return nil, err
	}
	for w, q := maxW, 72; w >= 160; {
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, shrink(src, w), &jpeg.Options{Quality: q}); err != nil {
			return nil, err
		}
		if buf.Len() <= maxBytes {
			return buf.Bytes(), nil
		}
		if q > 50 {
			q -= 11
		} else {
			w, q = w*3/4, 72
		}
	}
	return nil, errors.New("wallpaper terlalu besar")
}

// shrink memperkecil gambar ke lebar w (rata-rata kotak, tinggi mengikuti rasio); gambar yang lebih kecil dari w
// tidak diperbesar.
func shrink(src image.Image, w int) *image.RGBA {
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	w = min(w, sw)
	h := max(1, sh*w/sw)
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		y0 := b.Min.Y + y*sh/h
		y1 := b.Min.Y + max((y+1)*sh/h, y*sh/h+1)
		for x := 0; x < w; x++ {
			x0 := b.Min.X + x*sw/w
			x1 := b.Min.X + max((x+1)*sw/w, x*sw/w+1)
			var r, g, bl, n uint64
			for yy := y0; yy < y1; yy++ {
				for xx := x0; xx < x1; xx++ {
					cr, cg, cb, _ := src.At(xx, yy).RGBA()
					r, g, bl, n = r+uint64(cr), g+uint64(cg), bl+uint64(cb), n+1
				}
			}
			dst.SetRGBA(x, y, color.RGBA{uint8(r / n >> 8), uint8(g / n >> 8), uint8(bl / n >> 8), 255})
		}
	}
	return dst
}

// wallChunks memotong base64 gambar menjadi bagian-bagian kecil: satu pesan data channel paling besar ±64 KB.
func wallChunks(b64 string, size int) []string {
	var out []string
	for len(b64) > size {
		out = append(out, b64[:size])
		b64 = b64[size:]
	}
	return append(out, b64)
}

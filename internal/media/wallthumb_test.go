package media

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// gambar uji: kiri merah, kanan biru, dengan derau halus (supaya JPEG-nya tidak terlalu kecil)
func testWallPNG(t *testing.T, w, h int) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := color.RGBA{200, 30, 30, 255}
			if x >= w/2 {
				c = color.RGBA{30, 40, 200, 255}
			}
			n := uint8((x*7 + y*13) % 23)
			c.R, c.G, c.B = c.R-n, c.G+n, c.B-n
			img.SetRGBA(x, y, c)
		}
	}
	p := filepath.Join(t.TempDir(), "wall.png")
	f, _ := os.Create(p)
	png.Encode(f, img)
	f.Close()
	return p
}

func TestWallThumb(t *testing.T) {
	p := testWallPNG(t, 1920, 1080)
	b, err := WallThumb(p, 800, 120_000)
	if err != nil {
		t.Fatal(err)
	}
	img, err := jpeg.Decode(bytes.NewReader(b))
	if err != nil {
		t.Fatalf("bukan JPEG: %v", err)
	}
	if r := img.Bounds(); r.Dx() != 800 || r.Dy() != 450 {
		t.Fatalf("ukuran %v, harusnya 800×450 (rasio tetap)", r)
	}
	// warna rata-rata tetap: kiri merah, kanan biru
	if r, _, bl, _ := img.At(100, 225).RGBA(); r>>8 < 150 || bl>>8 > 80 {
		t.Errorf("kiri bukan merah: %d %d", r>>8, bl>>8)
	}
	if r, _, bl, _ := img.At(700, 225).RGBA(); bl>>8 < 150 || r>>8 > 80 {
		t.Errorf("kanan bukan biru: %d %d", r>>8, bl>>8)
	}
	// batas ukuran kecil: kualitas / lebar diturunkan sampai muat
	small, err := WallThumb(p, 800, 9_000)
	if err != nil || len(small) > 9_000 {
		t.Fatalf("batas 9 KB: %d byte, %v", len(small), err)
	}
	// gambar kecil tidak diperbesar
	tiny := testWallPNG(t, 320, 200)
	if b, err := WallThumb(tiny, 800, 120_000); err != nil {
		t.Fatal(err)
	} else if img, _ := jpeg.Decode(bytes.NewReader(b)); img.Bounds().Dx() != 320 {
		t.Fatalf("gambar kecil diperbesar ke %d", img.Bounds().Dx())
	}
}

func TestWallThumbRejects(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "rusak.jpg")
	os.WriteFile(bad, []byte("bukan gambar"), 0o644)
	if _, err := WallThumb(bad, 800, 120_000); err == nil {
		t.Error("berkas rusak diterima")
	}
	if _, err := WallThumb(filepath.Join(dir, "tidak-ada.png"), 800, 120_000); err == nil {
		t.Error("berkas yang tidak ada diterima")
	}
	// PNG yang mengaku 20000×20000 piksel: ditolak dari header, tanpa mendekode (dan tanpa memakan memori)
	var b bytes.Buffer
	b.WriteString("\x89PNG\r\n\x1a\n")
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:], 20000)
	binary.BigEndian.PutUint32(ihdr[4:], 20000)
	ihdr[8], ihdr[9] = 8, 2 // 8 bit, RGB
	binary.Write(&b, binary.BigEndian, uint32(len(ihdr)))
	chunk := append([]byte("IHDR"), ihdr...)
	b.Write(chunk)
	binary.Write(&b, binary.BigEndian, crc32.ChecksumIEEE(chunk))
	huge := filepath.Join(dir, "raksasa.png")
	os.WriteFile(huge, b.Bytes(), 0o644)
	if _, err := WallThumb(huge, 800, 120_000); err == nil || !strings.Contains(err.Error(), "tidak wajar") {
		t.Errorf("wallpaper raksasa: %v", err)
	}
}

func TestWallChunks(t *testing.T) {
	s := strings.Repeat("abcdefghij", 10_001) // 100.010 karakter
	parts := WallChunks(s, 48_000)
	if len(parts) != 3 || len(parts[0]) != 48_000 || len(parts[2]) != 4_010 || strings.Join(parts, "") != s {
		t.Fatalf("potongan: %d bagian", len(parts))
	}
	if p := WallChunks("pendek", 48_000); len(p) != 1 || p[0] != "pendek" {
		t.Fatalf("pesan pendek: %v", p)
	}
}

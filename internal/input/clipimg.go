package input

// Gambar di clipboard (mis. Win+Shift+S, Print Screen) disalin antar PC, dua arah. Gambar dikirim sebagai PNG,
// dipotong-potong lewat kanal ctrl: {t:"clipimg", id, i, n, d:<base64>}. Di Windows, clipboard gambar dibaca dari
// format "PNG" (Snipping Tool) atau CF_DIB/CF_DIBV5 (Print Screen, aplikasi lain), dan ditulis sebagai keduanya.

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/png"
)

const (
	ClipImgMax   = 8 << 20  // PNG terbesar yang dikirim/diterima
	clipChunk    = 32 << 10 // isi tiap pesan sebelum base64 (pesan ±44 KB, jauh di bawah batas kanal data)
	clipImgMaxPx = 16384    // sisi gambar terbesar
	clipImgMaxMP = 34 << 20 // jumlah piksel terbesar (±35 MP: layar 8K atau tiga monitor 4K berjajar)
)

var errDIB = errors.New("format gambar clipboard tidak didukung")

// DibToPNG mengubah isi CF_DIB / CF_DIBV5 (BITMAPINFOHEADER atau V4/V5, piksel 24/32-bit, BI_RGB atau BI_BITFIELDS
// dengan masker standar) menjadi PNG.
func DibToPNG(b []byte) ([]byte, error) {
	if len(b) < 40 {
		return nil, errDIB
	}
	le := binary.LittleEndian
	hs := int(le.Uint32(b[0:]))
	w := int(int32(le.Uint32(b[4:])))
	h := int(int32(le.Uint32(b[8:])))
	bpp := int(le.Uint16(b[14:]))
	comp := le.Uint32(b[16:])
	clrUsed := int(le.Uint32(b[32:]))
	ah := h
	if ah < 0 {
		ah = -ah
	}
	if hs < 40 || hs > len(b) || w <= 0 || w > clipImgMaxPx || ah == 0 || ah > clipImgMaxPx || w*ah > clipImgMaxMP ||
		(bpp != 24 && bpp != 32) || (comp != 0 && comp != 3) || clrUsed < 0 || clrUsed > 256 {
		return nil, errDIB
	}
	off := hs
	if comp == 3 { // BI_BITFIELDS: hanya masker BGR standar; header lama menaruh maskernya setelah header
		if hs == 40 {
			off += 12
		}
		if len(b) < 52 || le.Uint32(b[40:]) != 0x00FF0000 || le.Uint32(b[44:]) != 0x0000FF00 || le.Uint32(b[48:]) != 0x000000FF {
			return nil, errDIB
		}
	}
	// header V4/V5 dengan masker alfa 0 = piksel tidak punya alfa
	noAlpha := bpp == 24 || (comp == 3 && hs >= 56 && le.Uint32(b[52:]) == 0)
	off += clrUsed * 4 // tabel warna opsional (tidak dipakai untuk 24/32-bit)
	stride := ((w*bpp + 31) / 32) * 4
	if off+stride*ah > len(b) {
		return nil, errDIB
	}
	img := image.NewNRGBA(image.Rect(0, 0, w, ah))
	alpha := false
	for y := 0; y < ah; y++ {
		src := y
		if h > 0 { // baris dari bawah ke atas
			src = ah - 1 - y
		}
		row := b[off+src*stride:]
		dst := img.Pix[y*img.Stride:]
		for x := 0; x < w; x++ {
			if bpp == 24 {
				dst[x*4], dst[x*4+1], dst[x*4+2], dst[x*4+3] = row[x*3+2], row[x*3+1], row[x*3], 255
			} else {
				dst[x*4], dst[x*4+1], dst[x*4+2], dst[x*4+3] = row[x*4+2], row[x*4+1], row[x*4], row[x*4+3]
				alpha = alpha || row[x*4+3] != 0
				if noAlpha {
					dst[x*4+3] = 255
				}
			}
		}
	}
	if !noAlpha && !alpha { // kanal alfa nol semua = tidak dipakai (umum di CF_DIB): gambar tidak tembus pandang
		for i := 3; i < len(img.Pix); i += 4 {
			img.Pix[i] = 255
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// pngToDIB mengubah PNG menjadi isi CF_DIB: BITMAPINFOHEADER, 32-bit BI_RGB, baris dari bawah ke atas.
func pngToDIB(p []byte) ([]byte, error) {
	// ukuran dicek sebelum dibuka: PNG kecil bisa berisi gambar raksasa (warna polos termampat sangat kecil)
	cfg, err := png.DecodeConfig(bytes.NewReader(p))
	if err != nil {
		return nil, err
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > clipImgMaxPx || cfg.Height > clipImgMaxPx || cfg.Width*cfg.Height > clipImgMaxMP {
		return nil, errDIB
	}
	img, err := png.Decode(bytes.NewReader(p))
	if err != nil {
		return nil, err
	}
	r := img.Bounds()
	w, h := r.Dx(), r.Dy()
	if w != cfg.Width || h != cfg.Height {
		return nil, errDIB
	}
	out := make([]byte, 40+w*h*4)
	le := binary.LittleEndian
	le.PutUint32(out[0:], 40)
	le.PutUint32(out[4:], uint32(w))
	le.PutUint32(out[8:], uint32(h))
	le.PutUint16(out[12:], 1)
	le.PutUint16(out[14:], 32)
	le.PutUint32(out[20:], uint32(w*h*4))
	nrgba, fast := img.(*image.NRGBA)
	for y := 0; y < h; y++ {
		dst := out[40+(h-1-y)*w*4:]
		for x := 0; x < w; x++ {
			var c color.NRGBA
			if fast {
				i := nrgba.PixOffset(r.Min.X+x, r.Min.Y+y)
				c = color.NRGBA{nrgba.Pix[i], nrgba.Pix[i+1], nrgba.Pix[i+2], nrgba.Pix[i+3]}
			} else {
				c = color.NRGBAModel.Convert(img.At(r.Min.X+x, r.Min.Y+y)).(color.NRGBA)
			}
			dst[x*4], dst[x*4+1], dst[x*4+2], dst[x*4+3] = c.B, c.G, c.R, c.A
		}
	}
	return out, nil
}

// trimPNG membuang sisa memori setelah potongan IEND (isi clipboard Windows dibulatkan ke ukuran blok).
func trimPNG(b []byte) []byte {
	if i := bytes.LastIndex(b, []byte("IEND")); i >= 0 && i+8 <= len(b) {
		return b[:i+8]
	}
	return b
}

// ClipChunks memotong PNG menjadi pesan kanal ctrl.
func ClipChunks(id string, p []byte) []map[string]any {
	n := (len(p) + clipChunk - 1) / clipChunk
	out := make([]map[string]any, 0, n)
	for i := 0; i < n; i++ {
		end := min(len(p), (i+1)*clipChunk)
		out = append(out, map[string]any{"t": "clipimg", "id": id, "i": i, "n": n,
			"d": base64.StdEncoding.EncodeToString(p[i*clipChunk : end])})
	}
	return out
}

// ClipAssembler menyusun kembali potongan gambar clipboard dari satu pengirim. Potongan dari gambar lain (id baru)
// membuang yang belum lengkap.
type ClipAssembler struct {
	id    string
	parts [][]byte
	got   int
	size  int
}

// Add menerima satu potongan; done = true dan png berisi gambar utuh bila semua potongan sudah datang.
func (a *ClipAssembler) Add(id string, i, n int, d string) (png []byte, done bool, err error) {
	if id == "" || n <= 0 || n > ClipImgMax/clipChunk+1 || i < 0 || i >= n {
		return nil, false, errors.New("potongan gambar tidak valid")
	}
	if id != a.id || len(a.parts) != n {
		a.id, a.parts, a.got, a.size = id, make([][]byte, n), 0, 0
	}
	part, err := base64.StdEncoding.DecodeString(d)
	if err != nil || len(part) == 0 || len(part) > clipChunk {
		a.id = ""
		return nil, false, errors.New("potongan gambar rusak")
	}
	if a.parts[i] == nil {
		a.got++
	} else {
		a.size -= len(a.parts[i]) // potongan yang sama datang lagi: hitung ulang
	}
	a.size += len(part)
	a.parts[i] = part
	if a.size > ClipImgMax {
		a.id = ""
		return nil, false, errors.New("gambar clipboard terlalu besar")
	}
	if a.got < n {
		return nil, false, nil
	}
	out := bytes.Join(a.parts, nil)
	a.id, a.parts = "", nil
	return out, true, nil
}

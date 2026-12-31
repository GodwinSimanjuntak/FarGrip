package privacy

// Overlay yang diubah pengontrolnya (web/overlay.js): gambar latar dan lapisan tulisan untuk overlay buatan sendiri, dan gambar tiap emoji di
// tulisan pemandangan. Pengontrol yang menggambarnya, jadi yang tampil di sini sama dengan pratinjaunya di sana. Isinya datang terpisah dari
// permintaannya, berpotong-potong (pesan "privpic"), dan disebut dengan namanya. Hanya di memori: di PC ini tidak ada yang tersimpan, kecuali
// sesaat waktu FarGrip memulai ulang dirinya (HandOver).

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"image"
	"image/draw"
	"image/jpeg"
	"image/png"
	"log"
	"slices"
	"strings"
	"sync"
)

const (
	PicMax  = 2 << 20 // satu berkas
	picsMax = 8 << 20 // semuanya; yang paling lama tidak dipakai dibuang lebih dulu
	picSide = 2560    // sisi terpanjang gambarnya
)

var errPic = errors.New("gambarnya tidak bisa dibaca di PC itu")

// picStore = berkas dari pengontrol, menurut namanya.
type picStore struct {
	mu   sync.Mutex
	data map[string][]byte
	used []string // yang terakhir dipakai di ujung
}

// Pics = milik proses ini.
var Pics = &picStore{}

// Put menyimpan berkas id. Yang bukan gambar, terlalu besar, atau bernama aneh ditolak.
func (s *picStore) Put(id string, p []byte) error {
	if !privKeyRe.MatchString(id) || len(p) == 0 || len(p) > PicMax {
		return errPic
	}
	if len(p)%markBytes != 0 || len(p) > markMax*markBytes { // selain itu gambar emoji: titik mentah, tidak dibuka apa pun
		if _, err := picSize(p); err != nil {
			return err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.data == nil {
		s.data = map[string][]byte{}
	}
	s.data[id] = p
	s.touch(id)
	size := 0
	for _, b := range s.data {
		size += len(b)
	}
	for size > picsMax && len(s.used) > 1 {
		size -= len(s.data[s.used[0]])
		delete(s.data, s.used[0])
		s.used = s.used[1:]
	}
	return nil
}

func (s *picStore) touch(id string) {
	s.used = append(slices.DeleteFunc(s.used, func(x string) bool { return x == id }), id)
}

func (s *picStore) get(id string) []byte {
	if id == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.data[id]
	if p != nil {
		s.touch(id)
	}
	return p
}

// files = nama berkas yang disebut isinya.
func (s OverlaySpec) files() (ids []string) {
	for _, id := range []string{s.Pic, s.Layer, s.Sheet} {
		if id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

// Missing = berkas yang disebut isinya tapi belum ada di sini; pengontrolnya lalu mengirimnya. Selama itu yang tampil warna dan tulisannya:
// layarnya sudah tertutup.
func (s OverlaySpec) Missing() (ids []string) {
	for _, id := range s.files() {
		if Pics.get(id) == nil {
			ids = append(ids, id)
		}
	}
	return ids
}

// picSize membaca ukurannya tanpa membuka gambarnya: berkas kecil bisa berisi gambar raksasa.
func picSize(p []byte) (image.Config, error) {
	read := jpeg.DecodeConfig
	if bytes.HasPrefix(p, []byte("\x89PNG")) {
		read = png.DecodeConfig
	}
	c, err := read(bytes.NewReader(p))
	if err != nil || c.Width < 1 || c.Height < 1 || c.Width > picSide || c.Height > picSide || !quickPic(p) {
		return c, errPic
	}
	return c, nil
}

// quickPic: JPEG-nya bukan yang bertahap. Yang bertahap boleh berisi ratusan ribu lapisan, dan membukanya lalu bisa berjam-jam; browser tidak pernah
// membuatnya dari kanvas.
func quickPic(p []byte) bool {
	if bytes.HasPrefix(p, []byte("\x89PNG")) {
		return true
	}
	scans := 0
	for i := 2; i+4 <= len(p); {
		m := p[i+1]
		switch {
		case p[i] != 0xFF || m == 0xFF: // isi gambarnya, atau pengisi
			i++
		case m == 0 || m >= 0xD0 && m <= 0xD7: // masih isi gambarnya
			i += 2
		case m == 0xD9: // selesai
			return scans > 0
		case m == 0xC2 || m == 0xC6 || m == 0xCA || m == 0xCE:
			return false
		default:
			if m == 0xDA {
				scans++
			}
			i += 2 + (int(p[i+2])<<8 | int(p[i+3]))
		}
		if scans > 4 { // satu tiap warna sudah cukup
			return false
		}
	}
	return scans > 0
}

func openPic(p []byte) *image.RGBA {
	if p == nil {
		return nil
	}
	if _, err := picSize(p); err != nil {
		return nil
	}
	read := jpeg.Decode
	if bytes.HasPrefix(p, []byte("\x89PNG")) {
		read = png.Decode
	}
	img, err := read(bytes.NewReader(p))
	if err != nil {
		log.Printf("layar privasi: gambarnya tidak bisa dibuka: %v", err)
		return nil
	}
	out := image.NewRGBA(image.Rect(0, 0, img.Bounds().Dx(), img.Bounds().Dy()))
	draw.Draw(out, out.Rect, img, img.Bounds().Min, draw.Src)
	return out
}

// ownFrames = gambar jadi dari overlay buatan sendiri, satu untuk tiap ukuran monitor. Membuka dan menyusunnya bisa ratusan milidetik, jadi dikerjakan di
// belakang (build). Thread jendelanya hanya mengambil yang sudah jadi (get) dan tidak pernah menunggu: pintasan darurat selalu langsung dikerjakan.
type ownFrames struct {
	work sync.Mutex // satu penyusunan pada satu waktu

	mu   sync.Mutex // hanya sebentar
	sets []frameSet // yang terbaru di ujung: yang sedang tampil, lalu yang sedang disiapkan
	life int        // naik begitu layarnya dibuka: yang selesai disusun sesudah itu tidak disimpan
}

type frameSet struct {
	key  string
	said bool // tulisannya sudah termasuk
	m    map[image.Point][]uint32
}

var frames ownFrames

func (s OverlaySpec) framed() bool { return s.Pic != "" || s.Layer != "" }

// frameKey: isi yang sama menghasilkan gambar yang sama; "" = belum satu pun berkasnya sampai.
func (s OverlaySpec) frameKey() string {
	pic, layer := Pics.get(s.Pic) != nil, Pics.get(s.Layer) != nil
	if !pic && !layer {
		return ""
	}
	return strings.Join([]string{s.BG, s.Pic, s.Layer, yes(s.Whole), yes(pic), yes(layer)}, " ")
}

// get = isi layar w x h yang sudah jadi; said = tulisannya sudah termasuk. late = berkasnya ada, gambarnya belum disusun.
func (f *ownFrames) get(s OverlaySpec, w, h int) (p []uint32, said, late bool) {
	key := s.frameKey()
	if key == "" || w < 1 || h < 1 {
		return nil, false, false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, x := range f.sets {
		if p = x.m[image.Pt(w, h)]; p != nil && x.key == key {
			return p, x.said, false
		}
	}
	return nil, false, true
}

// build menyusun yang belum ada, selama s masih diperlukan (wanted); made = ada yang baru. Tidak dipanggil thread jendelanya, dan tidak selagi
// PrivOwners.mu dipegang.
func (f *ownFrames) build(s OverlaySpec, sizes []image.Point, wanted func() bool) (made bool) {
	f.work.Lock()
	defer f.work.Unlock()
	f.mu.Lock()
	life := f.life
	f.mu.Unlock()
	key := s.frameKey()
	var pic, layer *image.RGBA
	for _, at := range sizes {
		if _, _, late := f.get(s, at.X, at.Y); !late || !wanted() {
			continue
		}
		if !made {
			made, pic, layer = true, openPic(Pics.get(s.Pic)), openPic(Pics.get(s.Layer))
		}
		p := compose(at.X, at.Y, rgbOf(s.BG), pic, layer, s.Whole)
		f.mu.Lock()
		if f.life == life {
			f.keep(key, layer != nil, at, p)
		}
		f.mu.Unlock()
	}
	return made
}

func (f *ownFrames) keep(key string, said bool, at image.Point, p []uint32) {
	i := slices.IndexFunc(f.sets, func(x frameSet) bool { return x.key == key })
	if i < 0 {
		f.sets = append(f.sets, frameSet{key, said, map[image.Point][]uint32{}})
		if len(f.sets) > 3 {
			f.sets = f.sets[1:]
		}
		i = len(f.sets) - 1
	}
	f.sets[i].m[at] = p
}

// shown: s yang sekarang tampil; yang lebih lama dilepas.
func (f *ownFrames) shown(s OverlaySpec) {
	key := s.frameKey()
	f.mu.Lock()
	defer f.mu.Unlock()
	if i := slices.IndexFunc(f.sets, func(x frameSet) bool { return x.key == key }); i > 0 {
		f.sets = slices.Clone(f.sets[i:])
	}
}

func (f *ownFrames) drop() {
	f.mu.Lock()
	f.sets, f.life = nil, f.life+1
	f.mu.Unlock()
}

func yes(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

// rgbOf: "#RRGGBB" -> 0x00RRGGBB
func rgbOf(hex string) uint32 {
	c := uint32(colorref(hex))
	return c&0xFF<<16 | c&0xFF00 | c>>16
}

// colorref: "#RRGGBB" -> 0x00BBGGRR
func colorref(hex string) uintptr {
	var v uint32
	for _, c := range hex[1:] {
		v <<= 4
		switch {
		case c >= '0' && c <= '9':
			v |= uint32(c - '0')
		case c >= 'a' && c <= 'f':
			v |= uint32(c-'a') + 10
		default:
			v |= uint32(c-'A') + 10
		}
	}
	return uintptr((v&0xFF)<<16 | (v & 0xFF00) | (v >> 16 & 0xFF))
}

// compose menyusun layar w x h: warna bg, lalu gambarnya, lalu lapisan tulisannya. Gambarnya memenuhi layar, dan yang lebih terpotong; whole = seluruh
// gambarnya tampil. Lapisan tulisannya selalu tampil seluruhnya, jadi tulisannya tidak terpotong di monitor berbentuk apa pun.
func compose(w, h int, bg uint32, pic, layer *image.RGBA, whole bool) []uint32 {
	p := make([]uint32, w*h)
	for i := range p {
		p[i] = bg
	}
	if pic != nil {
		place(p, w, h, pic, whole)
	}
	if layer != nil {
		place(p, w, h, layer, true)
	}
	return p
}

// place menaruh src di tengah layar w x h, diperbesar atau diperkecil dengan bentuk yang tetap.
func place(p []uint32, w, h int, src *image.RGBA, whole bool) {
	sw, sh := src.Rect.Dx(), src.Rect.Dy()
	k := max(float64(w)/float64(sw), float64(h)/float64(sh))
	if whole {
		k = min(float64(w)/float64(sw), float64(h)/float64(sh))
	}
	dw, dh := float64(sw)*k, float64(sh)*k
	x0, y0 := (float64(w)-dw)/2, (float64(h)-dh)/2
	for k < 0.5 && src.Rect.Dx() > 1 && src.Rect.Dy() > 1 { // diperkecil jauh: dirata-rata dulu, supaya garis tipis tidak hilang
		src, k = half(src), k*2
	}
	sw, sh = src.Rect.Dx(), src.Rect.Dy()
	type step struct{ a, b, k int } // dua titik asalnya, dan bagian yang kedua (0 sampai 256)
	steps := func(n, from, to int, at, size float64) []step {
		out := make([]step, to-from)
		for i := range out {
			f := (float64(from+i)+0.5-at)*float64(n)/size - 0.5
			f = min(max(f, 0), float64(n-1))
			out[i] = step{int(f), min(int(f)+1, n-1), int((f - float64(int(f))) * 256)}
		}
		return out
	}
	l, r := max(0, int(x0+0.5)), min(w, int(x0+dw+0.5))
	t, b := max(0, int(y0+0.5)), min(h, int(y0+dh+0.5))
	if l >= r || t >= b {
		return
	}
	xs, ys := steps(sw, l, r, x0, dw), steps(sh, t, b, y0, dh)
	for y, sy := range ys {
		up, down := src.Pix[sy.a*src.Stride:], src.Pix[sy.b*src.Stride:]
		row := p[(t+y)*w+l:]
		for x, sx := range xs {
			i, j := sx.a*4, sx.b*4
			if up[i+3]|up[j+3]|down[i+3]|down[j+3] == 0 {
				continue // tembus pandang: sebagian besar lapisan tulisannya
			}
			var c [4]int
			for q := range c {
				top := int(up[i+q])*(256-sx.k) + int(up[j+q])*sx.k
				low := int(down[i+q])*(256-sx.k) + int(down[j+q])*sx.k
				c[q] = (top*(256-sy.k) + low*sy.k) >> 16
			}
			a, d := 255-c[3], row[x] // warnanya sudah dikalikan bagian yang tidak tembus pandang (image.RGBA)
			mix := func(v, under int) uint32 { return uint32(min(255, v+(under*a+127)/255)) }
			row[x] = mix(c[0], int(d>>16&255))<<16 | mix(c[1], int(d>>8&255))<<8 | mix(c[2], int(d&255))
		}
	}
}

// half = gambar setengah ukuran: tiap titiknya rata-rata empat titik asalnya.
func half(src *image.RGBA) *image.RGBA {
	w, h := src.Rect.Dx()/2, src.Rect.Dy()/2
	out := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		up, down, row := src.Pix[2*y*src.Stride:], src.Pix[(2*y+1)*src.Stride:], out.Pix[y*out.Stride:]
		for x := range w * 4 {
			i := x/4*8 + x%4
			row[x] = uint8((int(up[i]) + int(up[i+4]) + int(down[i]) + int(down[i+4]) + 2) / 4)
		}
	}
	return out
}

// Emoji dan huruf lain yang tidak ada di huruf pikselnya digambar pengontrol, di tiga ukuran, untuk tulisan sebesar 1, 2, dan 3 titik. Di tulisannya satu
// emoji menempati dua huruf.
const (
	markMax   = 12                        // jenis emoji dalam satu overlay
	markBytes = (9*9 + 18*18 + 27*27) * 4 // R, G, B, A tiap titik
	markAt    = 0x80                      // huruf pertama di tulisan yang sudah disiapkan (scPlain)
	markRest  = "\x01"                    // huruf keduanya
	markLong  = 64                        // byte paling banyak untuk satu emoji: beberapa tersusun dari banyak bagian
)

// sceneMark = satu emoji: K tulisannya, px gambarnya di tiap ukuran (0xAARRGGBB; nil = belum sampai). flat = satu warna saja, jadi mengikuti warna
// tulisannya.
type sceneMark struct {
	K    string
	px   [3][]uint32
	flat bool
}

// markList = isi OverlaySpec.Marks: satu emoji tiap baris, yang terpanjang lebih dulu.
func markList(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

func validMarks(s string) bool {
	l := markList(s)
	return len(l) <= markMax && !slices.ContainsFunc(l, func(k string) bool { return k == "" || len(k) > markLong })
}

// marksOf = emoji di isi s; pemandangannya digambar belasan kali sedetik, jadi yang terakhir disimpan.
func marksOf(s OverlaySpec) []sceneMark {
	if s.Marks == "" {
		return nil
	}
	key := s.Marks + "\n" + s.Sheet + yes(Pics.get(s.Sheet) != nil)
	marked.Lock()
	defer marked.Unlock()
	if marked.key != key {
		marked.key, marked.list = key, readMarks(s.Marks, s.Sheet)
	}
	return marked.list
}

var marked struct {
	sync.Mutex
	key  string
	list []sceneMark
}

// readMarks membaca gambar semua emojinya dari satu berkas.
func readMarks(list, sheet string) []sceneMark {
	keys := markList(list)
	if len(keys) == 0 {
		return nil
	}
	out, b := make([]sceneMark, len(keys)), Pics.get(sheet)
	for i, k := range keys {
		if out[i].K = k; len(b) != len(keys)*markBytes {
			continue
		}
		p := b[i*markBytes : (i+1)*markBytes]
		out[i].flat = true
		for z := range out[i].px {
			n := 81 * (z + 1) * (z + 1)
			out[i].px[z] = make([]uint32, n)
			for q := range n {
				c := binary.BigEndian.Uint32(p[q*4:]) // R, G, B, A
				out[i].px[z][q] = c>>8 | c<<24
				out[i].flat = out[i].flat && (c&255 == 0 || c>>8 == 0xFFFFFF)
			}
			p = p[n*4:]
		}
	}
	return out
}

// Berkas yang sedang dipakai diserahkan ke proses berikutnya bersama isi layarnya (HandOver).
func (s OverlaySpec) pack() []byte {
	m := map[string][]byte{}
	for _, id := range s.files() {
		if p := Pics.get(id); p != nil {
			m[id] = p
		}
	}
	if len(m) == 0 {
		return nil
	}
	b, _ := json.Marshal(m)
	return b
}

func unpackPics(b []byte) {
	var m map[string][]byte
	if json.Unmarshal(b, &m) != nil {
		return
	}
	for id, p := range m {
		if err := Pics.Put(id, p); err != nil {
			log.Printf("layar privasi: gambar dari FarGrip sebelumnya tidak dipakai: %v", err)
		}
	}
}

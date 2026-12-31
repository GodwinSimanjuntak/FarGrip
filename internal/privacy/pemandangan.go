package privacy

// Pemandangan piksel untuk layar privasi: hujan malam, akuarium, perapian, dan lainnya. Pengontrol hanya menyebut namanya; gambarnya
// dihitung di PC ini dari nama, ukuran, dan waktunya. web/pemandangan.js menggambar yang persis sama, piksel demi piksel, untuk kartu dan
// pratinjaunya di pengontrol: yang diubah di sini diubah juga di sana (TestScenesMatch membandingkannya). Huruf dan gambar kecilnya ada
// di web/pemandangan-data.js, yang dibaca keduanya. Yang memasangnya di layar: overlay_windows.go.

import (
	"encoding/json"
	"fmt"
	"log"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"fargrip/web"
)

type sceneSprite struct {
	Pal  map[string]uint32 `json:"pal"`
	Rows []string          `json:"rows"`
}

var sceneData = sync.OnceValue(func() (d struct {
	Font    map[string][]int       `json:"font"`
	Sprites map[string]sceneSprite `json:"sprites"`
}) {
	b, err := web.FS.ReadFile("pemandangan-data.js")
	if err == nil {
		_, s, _ := strings.Cut(string(b), "const SCENE_DATA = ")
		s, _, _ = strings.Cut(s, "\n};")
		err = json.Unmarshal([]byte(s+"\n}"), &d)
	}
	if err != nil { // hanya bila berkasnya salah ditulis; tes menjaganya
		log.Printf("layar privasi: gambar pemandangannya tidak terbaca: %v", err)
	}
	return d
})

// sceneText = isi satu gambar. Mini = untuk kartu kecil, tanpa tulisan yang tidak akan terbaca.
type sceneText struct {
	Title, Sub, Day string
	Now             [3]int // jam, menit, detik
	Mini            bool
	Marks           []sceneMark // emoji di Title dan Sub
}

type seni struct {
	w, h  int
	p     []uint32 // 0x00RRGGBB, baris demi baris
	marks []sceneMark
}

func scHash(n int32) uint32 {
	x := (uint32(n) ^ 0x5bd1e995) * 0x27d4eb2d
	x = (x ^ x>>15) * 0x85ebca6b
	return x ^ x>>13
}

// scRnd = 0 sampai m-1, selalu sama untuk a dan b yang sama.
func scRnd(a, b, m int) int { return int(scHash(int32(a)*7919+int32(b)*104729) % uint32(max(1, m))) }

// scSin: satu putaran 1024, hasilnya -256 sampai 256.
func scSin(a int) int {
	a &= 1023
	y := a & 511
	p := y * (512 - y) >> 8
	v := p + ((p*p>>8 - p) * 58 >> 8)
	if a < 512 {
		return v
	}
	return -v
}

// scMix: k dari 0 (a) sampai 256 (b).
func scMix(a, b uint32, k int) uint32 {
	q := uint32(k)
	j := 256 - q
	return (a>>16*j+b>>16*q)>>8<<16 | (a>>8&255*j+b>>8&255*q)>>8<<8 | (a&255*j+b&255*q)>>8
}

// scTri: bolak-balik antara 0 dan n.
func scTri(a, n int) int {
	if n <= 0 {
		return 0
	}
	if a %= 2 * n; a < n {
		return a
	}
	return 2*n - a
}

func scAbs(x int) int { return max(x, -x) }

func (s *seni) px(x, y int, c uint32) {
	if x >= 0 && y >= 0 && x < s.w && y < s.h {
		s.p[y*s.w+x] = c
	}
}

func (s *seni) blend(x, y int, c uint32, k int) {
	if x >= 0 && y >= 0 && x < s.w && y < s.h {
		i := y*s.w + x
		s.p[i] = scMix(s.p[i], c, k)
	}
}

func (s *seni) rect(x, y, w, h int, c uint32) {
	x1, y1 := min(s.w, x+w), min(s.h, y+h)
	x = max(0, x)
	for y = max(0, y); y < y1 && x < x1; y++ {
		row := s.p[y*s.w+x : y*s.w+x1]
		for i := range row {
			row[i] = c
		}
	}
}

func (s *seni) shade(x, y, w, h int, c uint32, k int) {
	x1, y1 := min(s.w, x+w), min(s.h, y+h)
	x = max(0, x)
	for y = max(0, y); y < y1 && x < x1; y++ {
		row := s.p[y*s.w+x : y*s.w+x1]
		for i := range row {
			row[i] = scMix(row[i], c, k)
		}
	}
}

func (s *seni) grad(y0, y1 int, a, b uint32) {
	for y := y0; y < y1; y++ {
		s.rect(0, y, s.w, 1, scMix(a, b, (y-y0)*256/max(1, y1-y0-1)))
	}
}

func (s *seni) disc(cx, cy, r int, c uint32) { s.oval(cx, cy, r, r, c) }

func (s *seni) oval(cx, cy, rx, ry int, c uint32) {
	if rx < 1 || ry < 1 {
		return
	}
	n := rx*rx*ry*ry + rx*ry*min(rx, ry)
	for y := -ry; y <= ry; y++ {
		for x := -rx; x <= rx; x++ {
			if x*x*ry*ry+y*y*rx*rx <= n {
				s.px(cx+x, cy+y, c)
			}
		}
	}
}

func (s *seni) ring(cx, cy, r int, c uint32) {
	for y := -r; y <= r; y++ {
		for x := -r; x <= r; x++ {
			if d := x*x + y*y - r*r; d < r && d >= -r {
				s.px(cx+x, cy+y, c)
			}
		}
	}
}

// glow: paling terang di tengah.
func (s *seni) glow(cx, cy, r int, c uint32, k int) {
	for y := -r; y <= r; y++ {
		for x := -r; x <= r; x++ {
			if d := x*x + y*y; d < r*r {
				s.blend(cx+x, cy+y, c, k*(r*r-d)/(r*r))
			}
		}
	}
}

// sprite: z = besarnya satu titik; swap = pengganti warna "A", 0 = warna aslinya.
func (s *seni) sprite(name string, x, y, z int, flip bool, swap uint32) {
	sp := sceneData().Sprites[name]
	for r, row := range sp.Rows {
		for q := range len(row) {
			k := row[q : q+1]
			if k == "." {
				continue
			}
			c, at := sp.Pal[k], q
			if swap != 0 && k == "A" {
				c = swap
			}
			if flip {
				at = len(row) - 1 - q
			}
			s.rect(x+at*z, y+r*z, z, z, c)
		}
	}
}

func spriteSize(name string) (w, h int) {
	rows := sceneData().Sprites[name].Rows
	if len(rows) == 0 {
		return 0, 0
	}
	return len(rows[0]), len(rows)
}

const scShade = 0x05060c // bayangan tulisannya

func (s *seni) text(str string, x, y, z int, c uint32) {
	font := sceneData().Font
	for i := range len(str) {
		if k := int(str[i]) - markAt; k >= 0 && k < len(s.marks) {
			s.mark(s.marks[k], x+(i*6+1)*z, y-z, z, c)
			continue
		}
		for r, bits := range font[str[i:i+1]] {
			for q := range 5 {
				if bits>>(4-q)&1 != 0 {
					s.rect(x+(i*6+q)*z, y+r*z, z, z, c)
				}
			}
		}
	}
}

// mark: satu emoji, 9z x 9z titik; warnanya sendiri, kecuali bayangannya dan yang hanya satu warna.
func (s *seni) mark(m sceneMark, x, y, z int, c uint32) {
	if z > len(m.px) {
		return
	}
	for i, p := range m.px[z-1] {
		if a := int(p >> 24); a > 0 {
			s.blend(x+i%(9*z), y+i/(9*z), scIf(m.flat || c == scShade, c, p&0xFFFFFF), a+a>>7)
		}
	}
}

// para: tulisan berbayang di tengah kolom selebar room, dilipat per kata; mengembalikan batas bawahnya.
func (s *seni) para(str string, cx, y, room, z int, c uint32) int {
	for _, l := range scLines(str, room, z) {
		x := cx - scWidth(l, z)/2
		s.text(l, x+z, y+z, z, scShade)
		s.text(l, x, y, z, c)
		y += 10 * z
	}
	return y
}

func scWidth(s string, z int) int { return max(0, len(s)*6-1) * z }

// scPlain: hurufnya hanya kapital, dan tiap emoji menjadi dua byte (markAt, markRest); yang tidak ada di sana jadi tanda tanya.
func scPlain(s string, marks []sceneMark) string {
	font := sceneData().Font
	var b strings.Builder
	skip := 0
next:
	for i, r := range s {
		if i < skip {
			continue
		}
		for k, m := range marks {
			if strings.HasPrefix(s[i:], m.K) {
				b.WriteByte(byte(markAt + k))
				b.WriteString(markRest)
				skip = i + len(m.K)
				continue next
			}
		}
		switch r = unicode.ToUpper(r); {
		case r == '\n' || r == ' ' || font[string(r)] != nil:
			b.WriteRune(r)
		case r == '…':
			b.WriteString("...")
		default:
			b.WriteByte('?')
		}
	}
	return b.String()
}

func scLines(str string, room, z int) (out []string) {
	for _, row := range strings.Split(str, "\n") {
		cur := ""
		for _, word := range strings.Split(row, " ") {
			switch {
			case cur == "":
				cur = word
			case scWidth(cur+" "+word, z) > room:
				out = append(out, cur)
				cur = word
			default:
				cur += " " + word
			}
		}
		out = append(out, cur)
	}
	return out
}

func scWidest(rows []string, z int) (w int) {
	for _, l := range rows {
		w = max(w, scWidth(l, z))
	}
	return w
}

// scPercent mengganti angka sebelum tanda % di s dengan n.
func scPercent(s string, n int) string {
	e := strings.IndexByte(s, '%')
	b := e
	for b > 0 && s[b-1] >= '0' && s[b-1] <= '9' {
		b--
	}
	if e <= b {
		return s
	}
	return s[:b] + strconv.Itoa(n) + s[e:]
}

// scStep = persen yang naik pelan.
func scStep(t int) int { return min(99, t/9000+scRnd(t/9000, 5, 3)) }

// captionAt: judul besar dan isinya di kolom selebar room yang tengahnya cx, mulai dari y.
func (s *seni) captionAt(o sceneText, cx, room, y int, c, c2 uint32) {
	if o.Mini {
		return
	}
	if o.Title != "" {
		z := 2
		if scWidth(o.Title, 3) <= room {
			z = 3
		}
		y = s.para(o.Title, cx, y, room, z, c) + 4
	}
	if o.Sub != "" {
		z := 1
		if scWidth(o.Sub, 2) <= room {
			z = 2
		}
		s.para(o.Sub, cx, y, room, z, c2)
	}
}

func (s *seni) caption(o sceneText, y int, c, c2 uint32) { s.captionAt(o, s.w/2, s.w-32, y, c, c2) }

func (s *seni) stars(n, y1, t, seed int) {
	for i := range n {
		k := 90 + scRnd(i, seed, 100) + scSin(t/(3+scRnd(i, seed+4, 5))+scRnd(i, seed+1, 1024))>>2
		s.blend(scRnd(i, seed+2, s.w), scRnd(i, seed+3, y1), 0xffffff, max(20, min(256, k)))
	}
}

func (s *seni) skyline(base, seed, w0, w1, h0, h1 int, body, light uint32, t int) {
	for x, i := 0, 0; x < s.w; i++ {
		w, h := w0+scRnd(seed, i*3, w1-w0+1), h0+scRnd(seed, i*3+1, h1-h0+1)
		top := base - h
		s.rect(x, top, w-1, h, body)
		if scRnd(seed, i*3+2, 3) == 0 {
			s.rect(x+w>>1, top-8, 1, 8, body)
			if (t>>9+i)&1 != 0 {
				s.px(x+w>>1, top-9, 0xff4d4d)
			}
		}
		for y := top + 4; y < base-5; y += 6 {
			for q := 3; q < w-4; q += 5 {
				id := seed*911 + i*131 + y*7 + q
				if (scRnd(id, 1, 100) < 40) != (scRnd(id, (t+scRnd(id, 2, 5000))/5000, 100) < 5) {
					s.rect(x+q, y, 2, 3, scMix(light, body, scRnd(id, 3, 3)*50))
				}
			}
		}
		x += w
	}
}

// scNoise = derau halus 0 sampai 255: petak 16 titik.
func scNoise(x, y int) int {
	X, Y, fx, fy := x>>4, y>>4, x&15, y&15
	a := scRnd(X, Y, 256)*(16-fx) + scRnd(X+1, Y, 256)*fx
	b := scRnd(X, Y+1, 256)*(16-fx) + scRnd(X+1, Y+1, 256)*fx
	return (a*(16-fy) + b*fy) >> 8
}

// scIf = a bila ok, selain itu b.
func scIf[T any](ok bool, a, b T) T {
	if ok {
		return a
	}
	return b
}

// scSoft = derau satu arah dengan belokan halus, untuk garis yang meliuk: 0 sampai 255, petak 256 titik.
func scSoft(x, y int) int {
	X, f := x>>8, x&255
	e := f * f * (768 - 2*f) >> 16
	return (scRnd(X, y, 256)*(256-e) + scRnd(X+1, y, 256)*e) >> 8
}

// scBreathes: napas kucingnya, tidak sepenuhnya teratur.
func scBreathes(t int) bool { return scSin(t/5+scNoise(t/90, 17)>>1) > 0 }

// Tidak ada yang berputar sebagai rekaman: yang keluar dari layar kembali sebagai yang lain (nomornya ikut berapa kali ia sudah lewat), dan yang bergoyang
// memakai beberapa irama yang tidak pernah bertemu, atau derau.
var scenes = map[string]func(s *seni, t int, o sceneText){
	"aurora": func(s *seni, t int, o sceneText) {
		w, h := s.w, s.h
		land := h * 80 / 100
		s.grad(0, h, 0x040817, 0x12304a)
		s.stars(w*h/900, land, t, 10)
		for k := range 2 {
			top, bottom := scIf(k == 1, uint32(0x35e0c8), 0x4dffa6), scIf(k == 1, uint32(0x4a55ff), 0x9a4dff)
			for x := range w {
				y0 := h*(12+k*9)/100 + scSin(x*3+t/14+k*400)*(h/14)>>8 + scSin(x*7-t/10+k*300)*(h/26)>>8
				n := h*34/100 + (scNoise(x/2+t/110+k*700, t/150+k*300)-128)*(h/7)>>7
				k0 := 34 + scNoise(x/3-t/140+k*500, t/130+900)*116>>8
				for i := range n {
					s.blend(x, y0+i, scMix(top, bottom, i*256/n), scIf(i < 5, k0*i/5, k0*(n-i)/n))
				}
			}
		}
		for k := range 2 {
			for x := range w {
				y := land + k*(h/14) - scNoise(x*(2-k)+k*777, k*90)*(h/scIf(k == 1, 11, 6))>>8
				s.rect(x, y, 1, h-y, scIf(k == 1, uint32(0x050a14), 0x0a1626))
			}
		}
		cx, cy := w*82/100, h*88/100
		s.rect(cx, cy, 13, 8, 0x160f12)
		for i := range 5 {
			s.rect(cx-2+i, cy-1-i, 17-2*i, 1, 0x241a20)
		}
		s.rect(cx+4, cy+2, 4, 3, 0xffc861)
		s.glow(cx+6, cy+3, 16, 0xffc861, 60)
		s.caption(o, h*40/100, 0xeafff6, 0xb9e8dd)
	},
	"hujan": func(s *seni, t int, o sceneText) {
		w, h := s.w, s.h
		g, storm := h*86/100, t/11000
		m, lit := t%11000-scRnd(storm, 44, 8000), 0 // petirnya tidak pernah berjarak sama
		if scRnd(storm, 45, 4) > 0 && (m >= 0 && m < 80 || m > 170 && m < 270) {
			lit = 110
		}
		s.grad(0, g, scMix(0x0a0f2c, 0xc4ceff, lit), scMix(0x43305f, 0xc4ceff, lit))
		mx, my, r := w*90/100, h*15/100, min(w, h)/15
		s.glow(mx, my, r*3, 0xf3e6b8, 60)
		s.disc(mx, my, r, 0xf3e6b8)
		s.disc(mx-r>>1, my-r>>2, r>>2, 0xd9c894)
		s.disc(mx+r>>2, my+r>>1, r>>3, 0xd9c894)
		for i := range 9 { // awan
			x, y := (scRnd(i, 21, w)+t/(90+scRnd(i, 22, 60)))%(w+120)-60, h*(8+scRnd(i, 23, 18))/100
			for j := range 4 {
				s.oval(x+j*13, y+scRnd(i, 24+j, 5)-2, 14, 5+scRnd(i, 30+j, 3), scMix(0x1b1a3d, 0xc4ceff, lit>>1))
			}
		}
		s.skyline(g, 1, 16, 28, h*26/100, h*56/100, 0x1d1c46, 0x7d76b8, t)
		s.skyline(g, 2, 28, 48, h*14/100, h*38/100, 0x0d0f28, 0xffc861, t)
		cat, roof := w*13/100, h*60/100 // atap dengan kucing yang menunggu
		s.rect(cat-30, roof, 74, g-roof, 0x080a1c)
		s.rect(cat-33, roof-3, 80, 3, 0x14173a)
		for y := roof + 8; y < g-6; y += 12 {
			for q := -20; q < 36; q += 14 {
				if scRnd(y, q+50, 3) > 0 {
					s.rect(cat+q, y, 5, 6, 0xffc861)
				}
			}
		}
		_, ch := spriteSize("duduk")
		s.sprite(scIf(scRnd(t>>9, 46, 6) == 0, "duduk2", "duduk"), cat, roof-3-ch, 1, false, 0)
		for y := g; y < h; y++ { // jalan basah memantulkan kotanya
			from, off := max(0, g-1-(y-g)*2), scSin(y*90+t/2)*3>>8
			for x := range w {
				s.p[y*w+x] = scMix(s.p[from*w+max(0, min(w-1, x+off))], 0x0a0c1d, 150)
			}
		}
		for i := range w / 22 { // riak
			a, q := (t+scRnd(i, 41, 900))%900, (t+scRnd(i, 41, 900))/900
			x, y, e := scRnd(i*31+q, 42, w), g+3+scRnd(i*31+q, 43, max(1, h-g-5)), 1+a/130
			if a < 650 {
				s.blend(x-e, y, 0xb7c6ff, 110)
				s.blend(x+e, y, 0xb7c6ff, 110)
				s.blend(x, y-1, 0xb7c6ff, 70)
				s.blend(x, y+1, 0xb7c6ff, 70)
			}
		}
		for i := range w * h / 620 {
			u := scRnd(i, 52, h+40) + t*(26+scRnd(i, 51, 14))/100
			y := u%(h+40) - 20
			x := scRnd(i*5003+u/(h+40), 53, w+60) - y/5 // tiap jatuh di tempat lain
			for j := range 5 {
				s.blend(x-j>>2, y+j, 0xa9bcff, 40+scRnd(i, 54, 70))
			}
		}
		s.caption(o, h*14/100, 0xffffff, 0xd5dcff)
	},
	"akuarium": func(s *seni, t int, o sceneText) {
		w, h := s.w, s.h
		sand := h * 85 / 100
		s.grad(0, h, 0x2aa3cf, 0x05263f)
		for k := range 6 { // cahaya dari permukaan
			x0 := w*(k*19+4)/100 + (scSin(t/9+k*170)*9+scSin(t/23+k*310)*7)>>8
			for y := range sand {
				s.shade(x0-y/3, y, 12+y/7, 1, 0xffffff, max(0, 26-y*26/sand))
			}
		}
		for x := range w {
			y := sand + scSin(x*9)*3>>8 + scSin(x*23)*2>>8
			s.rect(x, y, 1, h-y, 0xd3b06a)
			for i := range 3 {
				s.px(x, y+scRnd(x, i, max(1, h-y)), scIf(i > 0, uint32(0xb8934f), 0xf0d596))
			}
		}
		for i := range w/60 + 2 { // karang
			x, r, c := scRnd(i, 61, w), 5+scRnd(i, 62, 6), [3]uint32{0xff6f91, 0xff9671, 0xc06cff}[scRnd(i, 63, 3)]
			for j := range 5 {
				s.disc(x+scRnd(i*7+j, 64, r*3)-r, sand+4-scRnd(i*7+j, 65, r*2), 3+scRnd(i*7+j, 66, 3), scMix(c, 0x05263f, j*26))
			}
		}
		for i := range w / 17 { // rumput laut
			x, n, c := scRnd(i, 71, w), h*(14+scRnd(i, 72, 34))/100, scIf(scRnd(i, 73, 2) != 0, uint32(0x1f9d62), 0x127a55)
			for j := range n {
				dx := (scSin(t/5+j*9+x*40)*3 + scSin(t/13+j*5+x*17)*2) * j / (256 * 45)
				s.rect(x+dx, sand+5-j, scIf(j*3 < n*2, 3, 2), 1, scIf(j%9 < 5, c, scMix(c, 0xa6ff9e, 50)))
			}
		}
		for i := range 26 { // gelembung
			n := h + 30
			u := t*(14+scRnd(i, 81, 16))/1000 + scRnd(i, 82, n)
			id, y := i*5003+u/n, n-u%n-10
			x, r := w*(12+38*(i%3))/100+scRnd(id, 83, 26)-6+scSin(y*12+id*99)*3>>8, 1+i%3
			s.blend(x-r, y, 0xdff6ff, 150)
			s.blend(x+r, y, 0xdff6ff, 150)
			s.blend(x, y-r, 0xffffff, 220)
			s.blend(x, y+r, 0xdff6ff, 120)
			if r > 1 {
				s.blend(x-1, y-r+1, 0xffffff, 160)
				s.blend(x+1, y-r+1, 0xffffff, 90)
				s.blend(x-1, y+r-1, 0xdff6ff, 80)
				s.blend(x+1, y+r-1, 0xdff6ff, 80)
			}
		}
		for i := range 9 {
			n := w + 90
			u := t*(12+scRnd(i, 92, 22))/1000 + scRnd(i, 93, n)
			id := i*5003 + u/n // tiap lewat ikan lain
			z, left, d := scIf(i%4 == 3, 2, 1), scRnd(id, 91, 2) == 1, u%n-45
			y := sand*(10+scRnd(id, 94, 70))/100 + scSin(t/4+i*130)*5>>8
			s.sprite(scIf((t/180+i)%2 != 0, "ikan2", "ikan"), scIf(left, w-d-20*z, d), y, z, left, [4]uint32{0xff8a2b, 0xffd23f, 0x4f8dff, 0xff5d8f}[scRnd(id, 95, 4)])
		}
		s.sprite(scIf(t/160%2 != 0, "kepiting2", "kepiting"), 10+scTri(t/60+40+scSin(t/31)*40>>8, w-40), h-14, 1, false, 0)
		s.caption(o, h*26/100, 0xffffff, 0xe0f6ff)
	},
	"perapian": func(s *seni, t int, o sceneText) {
		w, h := s.w, s.h
		flick := 160 + (scNoise(t/6, 40)*56+scNoise(t/19, 90)*34)>>8
		s.rect(0, 0, w, h, 0x2b1512)
		for y, r := 0, 0; y < h; y, r = y+11, r+1 {
			for x, i := scIf(r&1 != 0, -14, 0), 0; x < w; x, i = x+28, i+1 {
				s.rect(x+1, y+1, 26, 9, scMix(0x57281f, 0x2b1512, scRnd(r, i, 110)))
			}
		}
		fw, fh := min(w*62/100, h), h*50/100
		fx, fy, floor := (w-fw)/2, h*88/100-fh, h*88/100
		s.rect(fx-16, fy-14, fw+32, fh+14, 0x4a4246)
		s.rect(fx-13, fy-11, fw+26, fh+11, 0x5d5357)
		s.rect(fx-26, fy-24, fw+52, 10, 0x7a4a2a)
		s.rect(fx-26, fy-24, fw+52, 3, 0x9a6238)
		s.rect(fx, fy, fw, fh, 0x0d0706)
		for y := 0; y < fh; y += 2 { // api: derau yang naik, makin pudar ke atas dan ke tepi
			for x := 0; x < fw; x += 2 {
				n, off := (scNoise(x*2, y*2+t/5)*2+scNoise(x*5, y*4+t*2/5))/3, scAbs(x*2-fw)
				v := n + y*330/fh - 215 - off*off*150/(fw*fw)
				switch {
				case v > 150:
					s.rect(fx+x, fy+y, 2, 2, 0xfff2b8)
				case v > 105:
					s.rect(fx+x, fy+y, 2, 2, 0xffc53a)
				case v > 60:
					s.rect(fx+x, fy+y, 2, 2, 0xf5761f)
				case v > 25:
					s.rect(fx+x, fy+y, 2, 2, 0xc02e10)
				case v > 0:
					s.rect(fx+x, fy+y, 2, 2, 0x5a130b)
				}
			}
		}
		lx, ly, lw := fx+fw/6, fy+fh-12, fw*2/3
		s.rect(lx, ly, lw, 9, 0x5b3320)
		s.rect(lx, ly, lw, 2, 0x83502f)
		s.oval(lx, ly+4, 3, 4, 0xc08a55)
		s.oval(lx+lw, ly+4, 3, 4, 0xc08a55)
		s.rect(lx+14, ly-7, lw-28, 8, 0x4b2818)
		s.rect(lx+14, ly-7, lw-28, 2, 0x73432a)
		for i := range 16 { // percikan
			u := t + scRnd(i, 101, 2600)
			a, id := u%2600, i*5003+u/2600
			x := fx + fw*(20+scRnd(id, 102, 60))/100 + scSin(a/3+id*70)*(3+scRnd(id, 103, 6))>>8
			s.blend(x, fy+fh-14-a*fh*(60+scRnd(id, 104, 41))/260000, 0xffd76a, max(0, 256-a/11))
		}
		s.rect(0, floor, w, h, 0x3a2116)
		for x := 0; x < w; x += 37 {
			s.rect(x, floor, 1, h, 0x2a170f)
		}
		s.glow(w/2, fy+fh*3/4, max(w, h)*45/100, 0xff8b2e, flick*70/256)
		_, ch := spriteSize("kucing")
		s.sprite(scIf(scBreathes(t), "kucing", "kucing2"), fx+fw-34, floor+14-ch*2, 2, false, 0)
		s.caption(o, h*5/100, 0xffe6bd, 0xffc98a)
	},
	"angkasa": func(s *seni, t int, o sceneText) {
		w, h := s.w, s.h
		s.grad(0, h, 0x05050f, 0x17102f)
		for y := 0; y < h; y += 2 {
			for x := 0; x < w; x += 2 {
				if n := scNoise(x*2+t/160, y*3+400) - 130; n > 0 {
					s.shade(x, y, 2, 2, scIf(y*2+x > h+w/2, uint32(0x7b2ff7), 0x1f6fff), n/3)
				}
			}
		}
		for k := 1; k < 4; k++ {
			for i := range w * h / 1500 {
				u := scRnd(i, 110+k, w) + t*k/90
				x, y := w-1-u%w, scRnd(i*5003+u/w, 114+k, h) // yang lewat tepi kiri kembali sebagai bintang lain
				s.blend(x, y, 0xffffff, 60*k+scSin(t/(3+i%4)+i*60)>>3)
				if k == 3 {
					s.blend(x+1, y, 0xffffff, 80)
				}
			}
		}
		r, cx, cy := min(w, h)/7, w*80/100, h*24/100
		ring := func(front bool) {
			for x := -r * 2; x <= r*2; x++ {
				for y := -(r / 2); y <= r/2; y++ {
					e, a := x*x+y*y*16, r*r
					if e < a*4 && e > a*9/4 && !(e > a*3 && e < a*13/4) && (y >= 0) == front {
						s.px(cx+x, cy+y+x/5, scIf(e > a*3, uint32(0xd9b98a), 0xf2dcb0))
					}
				}
			}
		}
		ring(false)
		for y := -r; y <= r; y++ {
			for x := -r; x <= r; x++ {
				if x*x+y*y > r*r {
					continue
				}
				c := [4]uint32{0xc8663a, 0xe08a4f, 0xf0ad6d, 0xd57845}[scNoise(x+t/70+900, (y+r)*9)>>6]
				s.px(cx+x, cy+y, scMix(c, 0x1a0b16, max(0, min(215, (x+y)*150/max(1, r)+40))))
			}
		}
		ring(true)
		if q := t / 6500; t%6500 >= scRnd(q, 124, 5000) && t%6500 < scRnd(q, 124, 5000)+700 { // bintang jatuh
			a := t%6500 - scRnd(q, 124, 5000)
			sx, sy := scRnd(q, 121, w), scRnd(q, 122, h>>1)
			for i := range 26 {
				s.blend(sx+a/5-i, sy+a/11-i>>1, 0xffffff, max(0, 230-i*9))
			}
		}
		fly := t * 24 / 1000
		rx, ry := fly%(w+160)-80, h*(66+scRnd(fly/(w+160), 123, 15))/100+scSin(t/7)*10>>8
		for i := range 18 {
			s.rect(rx-4-i*2, ry+8+scSin(i*90-t*3/2)*3>>8, 2, 6-i/4, scIf(i < 5, uint32(0xfff2b8), scIf(i < 10, uint32(0xffa62b), 0xe0481c)))
		}
		s.sprite("roket", rx, ry, 2, false, 0)
		s.caption(o, h*46/100, 0xffffff, 0xcfc6ff)
	},
	"kucing": func(s *seni, t int, o sceneText) {
		w, h := s.w, s.h
		floor := h * 74 / 100
		s.rect(0, 0, w, floor, 0x2a2850)
		for x := 0; x < w; x += 22 {
			s.rect(x, 0, 9, floor, 0x2f2d5a)
		}
		s.rect(0, floor, w, h, 0x4a3040)
		for y := floor; y < h; y += 8 {
			s.rect(0, y, w, 1, 0x3b2533)
		}
		s.rect(0, floor-4, w, 4, 0x1d1b3a)
		ww, wh, wx, wy := min(h*40/100, w*26/100), h*42/100, w*6/100, h*13/100
		s.rect(wx-5, wy-5, ww+10, wh+10, 0x6b4a3a)
		s.rect(wx, wy, ww, wh, 0x0d1438)
		for i := range 26 {
			s.blend(wx+scRnd(i, 131, ww), wy+scRnd(i, 132, wh), 0xffffff, 100+scSin(t/(3+scRnd(i, 139, 5))+i*90)>>2)
		}
		mr := min(ww, wh) / 6
		s.disc(wx+ww*64/100, wy+wh*34/100, mr, 0xfff0c0)
		s.disc(wx+ww*64/100+mr*3/5, wy+wh*34/100-mr/4, mr-1, 0x0d1438)
		s.rect(wx+ww>>1-1, wy, 3, wh, 0x6b4a3a)
		s.rect(wx, wy+wh>>1-1, ww, 3, 0x6b4a3a)
		s.rect(wx-9, wy+wh+5, ww+18, 4, 0x82594a)
		px, py := wx+ww-16, wy+wh+5 // tanaman di ambang jendela
		s.rect(px, py-8, 11, 8, 0xc4623f)
		for i := range 9 {
			s.rect(px+5+(i-4)*10/8, py-10-i%3*5, 2, 6+i%2*4, scIf(i&1 != 0, uint32(0x3fae6a), 0x2b8a52))
		}
		z := max(2, min(w, h*2)/135)
		sw, sh := spriteSize("kucing")
		cw := sw * z
		cx, base := w*60/100-cw>>1, h*87/100
		mid := cx + cw>>1
		s.oval(mid, base+z, cw>>1+9*z, 8*z, 0x8a2f55)
		s.oval(mid, base-z, cw>>1+7*z, 6*z, 0xd4567f)
		s.oval(mid, base-2*z, cw>>1+4*z, 4*z, 0xb8416a)
		s.sprite(scIf(scBreathes(t), "kucing", "kucing2"), cx, base-sh*z+z, z, false, 0)
		for i := range 3 { // huruf Z: jalan tiap huruf lain, tapi naiknya hampir sama cepat, jadi tidak pernah bertumpuk
			u := t + i*1300
			a, id := u%3900, i*5003+u/3900
			k := min(256, min(a, 3900-a)>>1) * (150 + scRnd(id, 135, 107)) >> 8
			if k < 30 {
				continue
			}
			n := 8 + a/(320+scRnd(id, 138, 120)) // tinggi dan lebarnya
			m, ink := n*3/4+1, scMix(0x2a2850, 0xffffff, k)
			x := cx + 4*z + scRnd(id, 133, 13) - 3 - m>>1 + a/(70+scRnd(id, 134, 50)) + scSin(a/3+id*70)*(3+scRnd(id, 136, 5))>>8
			y := base - sh*z + 1 - n - a/(64+scRnd(id, 137, 4))
			s.rect(x, y, m, 2, ink)
			s.rect(x, y+n-2, m, 2, ink)
			for j := 2; j < n-2; j++ {
				s.rect(x+(m-2)*(n-3-j)/(n-5), y+j, 2, 1, ink)
			}
		}
		s.captionAt(o, (wx+ww+14+w)/2, w-wx-ww-34, h*15/100, 0xffffff, 0xd8d3ff)
	},
	"kopi": func(s *seni, t int, o sceneText) {
		w, h := s.w, s.h
		sw, sh := spriteSize("cangkir")
		table, z := h*78/100, max(2, h/54)
		cx, cy := w/2-sw*z/2+z*2, table+3*z-sh*z
		s.grad(0, table, 0x3a2318, 0x6b3f28)
		for i := range 14 { // cahaya lampu yang kabur di belakang
			r := 6 + scRnd(i, 141, 14)
			s.glow(scRnd(i, 142, w), scRnd(i, 143, table), r, [3]uint32{0xffc861, 0xff9a52, 0xffe3a6}[i%3], 60+scSin(t/(6+scRnd(i, 146, 9))+i*170)*24>>8)
		}
		s.rect(0, table, w, h, 0x4a2a1a)
		s.rect(0, table, w, 3, 0x8a5636)
		for i := range 9 {
			s.rect(scRnd(i, 144, w), table+8+i*6, 30+scRnd(i, 145, 50), 1, 0x3b2014)
		}
		s.oval(cx+sw*z/2-2*z, table+3*z, sw*z*5>>3, 3*z, 0x2e180f)
		s.oval(cx+sw*z/2-2*z, table+2*z, sw*z*9>>4, 2*z, 0xf1e4d2)
		top, mid := cy+z, cx+9*z
		for k := range 3 { // uap: derau yang naik, jadi bentuknya tidak pernah sama
			for i := range top {
				a := max(0, 110-i*110/max(1, top*9/10))
				x := mid + (k-1)*5*z + (scSoft(i*9-t*9/40, 31+k)-128)*(1+i/4)>>7 + (scSoft(i*23-t*3/5, 41+k)-128)*(1+i/14)>>7
				s.shade(x, top-i, 2+i>>4, 1, 0xfff4e6, min(a*(140+scNoise(i*2-t/30+k*500, 700+k*50))/256, i*12))
			}
		}
		s.sprite("cangkir", cx, cy, z, false, 0)
		s.caption(o, h*8/100, 0xffe9c9, 0xffcf96)
	},
	"logo": func(s *seni, t int, o sceneText) {
		w, h := s.w, s.h
		sw, sh := spriteSize("logo")
		z := max(1, h/74)
		lw, lh := sw*z, sh*z
		mx, my := w-lw, h-lh
		s.rect(0, 0, w, h, 0x050507)
		s.caption(o, h*40/100, 0xffffff, 0xb8bdc7)
		at := func(u int) (int, int) { return scTri(u*w/9000, mx), scTri(u*w/11000+40, my) }
		n := t*(w/4)/2250/max(1, mx) + (t*(w/4)/2750+40)/max(1, my)
		tint := [7]uint32{0x3b82ff, 0xff4d6d, 0x2ee6a6, 0xffc23d, 0xb56bff, 0xff7a3d, 0x35d6ff}[n%7]
		for i := 5; i > 0; i-- {
			x, y := at(max(0, t-i*90))
			s.shade(x, y, lw, lh, tint, 26-i*4)
		}
		x, y := at(t)
		s.sprite("logo", x, y, z, false, tint)
	},
	"jam": func(s *seni, t int, o sceneText) {
		w, h := s.w, s.h
		z := max(1, min(w, h*16/9)/62)
		cw, ch, gap := 7*z, 11*z, z
		tw, y := 6*cw+5*gap+6*z, (h-ch)/2-h/24
		if !o.Mini && o.Title+o.Sub != "" { // tempat untuk tulisannya di bawah
			y = h * 20 / 100
		}
		s.grad(0, h, 0x0d1b2e, 0x26183f)
		s.stars(w*h/1400, h, t, 150)
		x := (w - tw) / 2
		for i, d := range [6]int{o.Now[0] / 10, o.Now[0] % 10, o.Now[1] / 10, o.Now[1] % 10, o.Now[2] / 10, o.Now[2] % 10} {
			s.rect(x, y, cw, ch, 0x10131c)
			s.rect(x, y, cw, ch>>1, 0x1b202d)
			s.rect(x, y+ch>>1, cw, max(1, z>>2), 0x05070b)
			s.text(strconv.Itoa(d), x+z, y+2*z, z, 0xf4f7ff)
			s.shade(x, y+ch>>1, cw, ch-ch>>1, 0x000000, 46)
			x += cw + gap
			if i == 1 || i == 3 {
				if o.Now[2]&1 != 0 {
					s.rect(x+z>>1, y+3*z, z, z, 0x7fb4ff)
					s.rect(x+z>>1, y+7*z, z, z, 0x7fb4ff)
				}
				x += 3 * z
			}
		}
		if y += ch + 12; !o.Mini && o.Day != "" {
			y = s.para(o.Day, w/2, y, w-32, 2, 0xb9c8ea)
		}
		s.caption(o, y+h/20, 0xffffff, 0xb9c8ea)
	},
	"mata": func(s *seni, t int, o sceneText) {
		w, h := s.w, s.h
		r, cy, q, f, b := h/7, h*38/100, t/1700, min(256, t%1700), t%4300-scRnd(t/4300, 164, 3900)
		s.grad(0, h, 0x0a0d20, 0x1b1236)
		spot := func(n int) (int, int) {
			if scRnd(n, 163, 3) == 0 { // kadang diam lebih lama
				n--
			}
			return scRnd(n, 161, 201) - 100, scRnd(n, 162, 141) - 70
		}
		ax, ay := spot(q)
		bx, by := spot(q + 1)
		px, py, lid := (ax*(256-f)+bx*f)*r/(256*170), (ay*(256-f)+by*f)*r/(256*170), 0
		switch { // kedipan
		case b < 0:
		case b < 90:
			lid = b * 256 / 90
		case b < 150:
			lid = 256
		case b < 260:
			lid = 256 - (b-150)*256/110
		}
		for k := -1; k < 2; k += 2 {
			cx := w/2 + k*(r*3/2)
			s.glow(cx, cy, r*2, 0x6f7dff, 36)
			s.oval(cx, cy, r, r+r>>2, 0xf6f7ff)
			s.disc(cx+px, cy+py, r*9/16, 0x3d6bff)
			s.disc(cx+px, cy+py, r*5/16, 0x080a16)
			s.disc(cx+px-r>>2, cy+py-r>>2, max(1, r>>3), 0xffffff)
			e := ((r+r>>2)*2 + 1) * lid / 256
			for y := -r - r>>2; y < -r-r>>2+e; y++ {
				for x := -r; x <= r; x++ {
					if x*x*25+y*y*16 <= r*r*26 {
						s.px(cx+x, cy+y, 0x2c2456)
					}
				}
			}
			if lid == 256 { // tertutup: bulu matanya
				for x := -r; x <= r; x++ {
					s.rect(cx+x, cy+(r*r-x*x)/max(1, r*3), 1, 2, 0x5b4fb0)
				}
			}
			for x := -r; x <= r; x++ { // alis
				s.rect(cx+x, cy-r-r>>1-((r-scAbs(x*k))*5+x*k*3)/max(1, r)-3, 1, 4, 0x5b4fb0)
			}
		}
		s.caption(o, h*66/100, 0xffffff, 0xbfc4ff)
	},
	"tv": func(s *seni, t int, o sceneText) {
		w, h := s.w, s.h
		bars := [7]uint32{0xc4c4c4, 0xc0bd2b, 0x2bbcc0, 0x2bbf3b, 0xb83bc0, 0xc03131, 0x3140c0}
		y1, y2 := h*68/100, h*76/100
		for i := range 7 {
			x, x2 := w*i/7, w*(i+1)/7
			s.rect(x, 0, x2-x, y1, bars[i])
			s.rect(x, y1, x2-x, y2-y1, scIf(i%2 != 0, 0x141414, bars[6-i]))
			s.rect(x, y2, x2-x, h-y2, [7]uint32{0x10264a, 0xf0f0f0, 0x33205c, 0x141414, 0x0a0a0a, 0x1d1d1d, 0x141414}[i])
		}
		pass, f := t/24, t/70
		roll := scIf(scRnd(pass/(h+60), 151, 3) > 0, pass%(h+60)-30, -99)
		for y := range h {
			d, k, off := scAbs(y-roll), 26, 0
			if d < 26 {
				k, off = 150-d*5, scRnd(y, f, 13)-6
			}
			if row := s.p[y*w : (y+1)*w]; off > 0 {
				for x := range row {
					row[x] = row[min(w-1, x+off)]
				}
			}
			for x := range w {
				s.blend(x, y, uint32(scRnd(x+y*1031, f, 256))*0x10101, k)
			}
			if y&1 != 0 {
				s.shade(0, y, w, 1, 0x000000, 50)
			}
		}
		if o.Title != "" {
			z := scIf(o.Mini, 1, scIf(scWidth(o.Title, 3) < w-60, 3, 2))
			rows := scLines(o.Title, w-60, z)
			wide := scWidest(rows, z)
			bw, bh := wide+14*z, (7+10*len(rows))*z
			x, y := scTri(t/45, w-bw), scTri(t/60+30, scIf(o.Mini || o.Sub == "", h, h-40)-bh)
			s.rect(x, y, bw, bh, 0x0a0a0a)
			s.rect(x, y, bw, z, 0xe9e9e9)
			s.rect(x, y+bh-z, bw, z, 0xe9e9e9)
			for i, l := range rows {
				s.text(l, x+7*z+(wide-scWidth(l, z))/2, y+(5+10*i)*z, z, 0xf4f4f4)
			}
		}
		if !o.Mini && o.Sub != "" {
			rows := scLines(o.Sub, w-32, 1)
			u, y0 := scWidest(rows, 1)+16, h-14-10*len(rows)
			s.rect((w-u)/2, y0-5, u, 7+10*len(rows), 0x0a0a0a)
			s.para(o.Sub, w/2, y0, w-32, 1, 0xf4f4f4)
		}
	},
	"bsod": func(s *seni, t int, o sceneText) {
		w, h := s.w, s.h
		x, z, room := w*12/100, max(1, h/45), w*78/100
		s.rect(0, 0, w, h, 0x0b67c2)
		if o.Mini {
			s.text(":(", x, h*20/100, 5, 0xffffff)
			s.rect(x, h*66/100, w-2*x, 3, 0x3f8fdd)
			s.rect(x, h*66/100, (w-2*x)*scStep(t)/100, 3, 0xffffff)
			return
		}
		y := h * 16 / 100
		s.text(":(", x, y, z, 0xffffff)
		y += 9 * z
		for _, l := range scLines(strings.TrimPrefix(o.Title, ":( "), room, 2) {
			s.text(l, x, y, 2, 0xffffff)
			y += 20
		}
		y += 6
		for _, l := range scLines(scPercent(o.Sub, scStep(t)), room, 1) {
			s.text(l, x, y, 1, 0xe3f0ff)
			y += 11
		}
		q, y0 := max(1, h/135), y+8 // kotak kodenya hanya hiasan, tidak berisi apa pun
		if y0+25*q > h-8 {
			return
		}
		s.rect(x, y0, 25*q, 25*q, 0xffffff)
		for r := range 21 {
			for k := range 21 {
				e, f := min(r, 20-r), min(k, 20-k)
				a, b := min(e, 7), min(f, 7)
				on := scRnd(r, k+200, 2) == 1
				if e < 8 && f < 8 && !(r > 12 && k > 12) {
					on = a < 7 && b < 7 && (a == 0 || a == 6 || b == 0 || b == 6 || a > 1 && a < 5 && b > 1 && b < 5)
				}
				if on {
					s.rect(x+(k+2)*q, y0+(r+2)*q, q, q, 0x0b67c2)
				}
			}
		}
	},
	"update": func(s *seni, t int, o sceneText) {
		w, h := s.w, s.h
		cx, cy, r := w/2, h*scIf(o.Mini, 46, 34)/100, h/scIf(o.Mini, 7, 11)
		s.grad(0, h, 0x0f6cc8, 0x0a4f9b)
		for i := range 6 {
			a := (t + 5200 - i*170) % 2600
			p := a*1024*2/2600 + scSin(a*1024/1300)*90>>8
			s.disc(cx+scSin(p)*r>>8, cy-scSin(p+256)*r>>8, max(1, r/7), scMix(0xffffff, 0x0f6cc8, i*22))
		}
		if o.Mini {
			s.rect(cx-w/5, h*78/100, w*2/5, 3, 0x4a93dd)
			s.rect(cx-w/5, h*78/100, w*2*scStep(t)/500, 3, 0xffffff)
			return
		}
		o.Sub = scPercent(o.Sub, scStep(t))
		s.caption(o, h*54/100, 0xffffff, 0xd8eaff)
	},
	"terminal": func(s *seni, t int, o sceneText) {
		w, h := s.w, s.h
		const green = 0x33ff66
		const loop = 26000
		a, cr, ang, way := t%loop, min(w, h)/5, t/3&1023, 150+scRnd(t/loop, 171, 700)
		cx, cy, edge := w-cr-w/24, cr+h/12, w/24
		s.rect(0, 0, w, h, 0x031403)
		for k := 1; k < 4; k++ { // radar
			s.ring(cx, cy, cr*k/3, 0x0f5f28)
		}
		s.rect(cx-cr, cy, cr*2, 1, 0x0c4a1f)
		s.rect(cx, cy-cr, 1, cr*2, 0x0c4a1f)
		for k := 0; k < 90; k += 2 {
			for i := range cr {
				s.blend(cx+scSin(ang-k)*i>>8, cy-scSin(ang-k+256)*i>>8, green, (90-k)/3)
			}
		}
		far, blip := max(6, cr-4-a*cr/21000), 200-(t/3&255)*200>>8 // yang mendekat ke tengah
		s.disc(cx+scSin(way)*far>>8, cy-scSin(way+256)*far>>8, max(1, cr/18), scMix(0x031403, scMix(0x0f5f28, 0xd8ffe0, blip), min(256, min(a, loop-a)>>2)))
		left, y, room, src := a/45, h/12, scIf(o.Mini, w-12, w-cr*2-w/9), scIf(o.Mini, "> _", o.Sub)
		if a > loop-1400 { // bergulir ke atas sebelum mulai mengetik lagi
			y -= (a - loop + 1400) * h / 1400
		}
		for _, row := range strings.Split(src, "\n") {
			for i, all := range scLines(row, room, 1) {
				if left <= 0 {
					break
				}
				l, x := all[:min(left, len(all))], edge+scIf(i > 0, 12, 0)
				s.text(l, x, y, 1, green)
				if left -= len(all) + 1; left <= 0 && t>>8&1 != 0 {
					s.rect(x+scWidth(l, 1)+2, y, 5, 7, green)
				}
				y += 12
			}
			left -= 14
			y += 3
		}
		n := scIf(o.Mini, 14, 22)
		bw, y0 := max(2, w*52/100/n), h-scIf(o.Mini, 6, 14)
		for i := range n {
			v := (scNoise(i*20+t/26, 60) + 20) * (h / 5) / 256
			for j := 0; j < v; j += 3 {
				s.rect(edge+i*bw, y0-j, bw-1, 2, scIf(j*4 > v*3, uint32(green), 0x146b2d))
			}
		}
		for y := 0; y < h; y += 2 {
			s.shade(0, y, w, 1, 0x000000, 60)
		}
	},
}

const (
	sceneLoop  = 24 * 60 * 60 * 1000   // milidetik; sesudah itu gambarnya mulai dari awal lagi
	sceneEvery = 33 * time.Millisecond // 30 gambar sedetik
)

// sceneStill = saat yang digambar bila animasinya tidak diputar: di situ semua pemandangan utuh (roketnya di layar, matanya terbuka).
// Pemandangan.STILL di web/pemandangan.js sama.
const sceneStill = 412 * time.Second

// next = jeda sampai gambar berikutnya pada now, bila yang barusan butuh took; 0 = gambarnya diam. Jamnya tetap berganti tiap detik.
func (s OverlaySpec) next(now time.Time, took time.Duration) time.Duration {
	switch {
	case !s.Still:
		return sceneNext(took)
	case s.Scene == "jam":
		return time.Second - time.Duration(now.Nanosecond()) + 10*time.Millisecond
	}
	return 0
}

// sceneNext = jeda sampai gambar berikutnya bila yang barusan butuh took. Menggambarnya tidak pernah memakai lebih dari seperenam satu
// inti: di PC yang lambat atau bermonitor banyak geraknya yang jadi lebih patah, bukan PC-nya yang tersendat.
func sceneNext(took time.Duration) time.Duration { return max(sceneEvery-took, 5*took) }

// drawScene menggambar satu gambar pemandangan name ke p, w x h titik, pada t milidetik. false = namanya tidak dikenal.
func drawScene(p []uint32, name string, w, h, t int, o sceneText) bool {
	f := scenes[name]
	if f == nil || w < 1 || h < 1 || len(p) < w*h {
		return false
	}
	s := &seni{w: w, h: h, p: p[:w*h], marks: o.Marks}
	clear(s.p)
	o.Title, o.Sub, o.Day = scPlain(o.Title, o.Marks), scPlain(o.Sub, o.Marks), scPlain(o.Day, nil)
	f(s, t%sceneLoop, o)
	return true
}

// sceneGrid = berapa piksel layar satu titik, dan ukuran gambarnya, untuk monitor w x h: sekitar 480 x 270 titik.
func sceneGrid(w, h int) (z, gw, gh int) {
	z = max(1, min(w/480, h/270))
	return z, (w + z - 1) / z, (h + z - 1) / z
}

// sceneDay = hari dan tanggal untuk pemandangan jam.
func sceneDay(t time.Time, en bool) string {
	if en {
		return t.Format("Monday, 2 January 2006")
	}
	day := [...]string{"Minggu", "Senin", "Selasa", "Rabu", "Kamis", "Jumat", "Sabtu"}[t.Weekday()]
	month := [...]string{"Januari", "Februari", "Maret", "April", "Mei", "Juni", "Juli", "Agustus", "September", "Oktober", "November", "Desember"}[t.Month()-1]
	return fmt.Sprintf("%s, %d %s %d", day, t.Day(), month, t.Year())
}

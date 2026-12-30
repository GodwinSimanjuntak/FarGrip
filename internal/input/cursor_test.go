package input

import (
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"
	"time"
)

// dots membaca '#' sebagai titik yang menyala.
func dots(rows ...string) (b bits) {
	b.w, b.h = len(rows[0]), len(rows)
	for _, r := range rows {
		for _, c := range r {
			v := byte(0)
			if c == '#' {
				v = 255
			}
			b.px = append(b.px, v, v, v, 0)
		}
	}
	return b
}

// inks menulis gambarnya: H/P = hitam/putih penuh, h/p = tepi hitam/putih, W = warna lain, titik = tembus.
func inks(img *image.NRGBA) (rows []string) {
	for y := range img.Rect.Dy() {
		r := ""
		for x := range img.Rect.Dx() {
			switch c := img.NRGBAAt(x, y); c {
			case color.NRGBA{A: 255}:
				r += "H"
			case color.NRGBA{255, 255, 255, 255}:
				r += "P"
			case color.NRGBA{A: 200}:
				r += "h"
			case color.NRGBA{255, 255, 255, 200}:
				r += "p"
			case color.NRGBA{}:
				r += "."
			default:
				r += "W"
			}
		}
		rows = append(rows, r)
	}
	return rows
}

func TestCursorImage(t *testing.T) {
	green := dots("....", "....")
	for i := range 8 {
		green.px[4*i+1] = 99
	}
	alpha := dots("....", "....")
	copy(alpha.px, []byte{1, 2, 3, 4})
	for _, c := range []struct {
		what        string
		mask, col   bits
		dark, light []string // di layar terang, dan di layar gelap
		inv         int
	}{
		{"tanda + yang membalik warna", dots("#####", "#####", "#####", "#####", "#####", ".....", "..#..", ".###.", "..#..", "....."), bits{},
			[]string{"..p..", ".pHp.", "pHHHp", ".pHp.", "..p.."}, []string{"..h..", ".hPh.", "hPPPh", ".hPh.", "..h.."}, 5},
		{"hitam dan putih biasa tidak ikut berganti", dots("..##", "..##", "#...", "#..."), bits{}, []string{"PH..", "PH.."}, []string{"PH..", "PH.."}, 0},
		{"berwarna, sebagian membalik", dots("..##", "..##"), bits{4, 2, append(append([]byte{}, green.px[:12]...), append(dots("#").px, append(green.px[:8], 0, 0, 0, 0, 0, 0, 0, 0)...)...)},
			[]string{"WWHH", "WWpp"}, []string{"WWPP", "WWhh"}, 2},
		{"32 bit: mask-nya tidak berlaku", dots("####", "####"), alpha, []string{"W...", "...."}, []string{"W...", "...."}, 0},
	} {
		for light, want := range map[bool][]string{false: c.dark, true: c.light} {
			img, inv := cursorImage(c.mask, c.col, light)
			if got := inks(img); strings.Join(got, "\n") != strings.Join(want, "\n") || len(inv) != c.inv {
				t.Errorf("%s (layar gelap %v), %d titik membalik warna:\n%s\nseharusnya %d:\n%s", c.what, light, len(inv), strings.Join(got, "\n"), c.inv, strings.Join(want, "\n"))
			}
		}
	}
}

func TestCursorPNG(t *testing.T) {
	img, _ := cursorImage(dots("#", "#"), bits{}, false)
	s, err := cursorPNG(img)
	raw, ok := strings.CutPrefix(s, "data:image/png;base64,")
	if err != nil || !ok {
		t.Fatalf("%q %v", s, err)
	}
	if back, err := png.Decode(base64.NewDecoder(base64.StdEncoding, strings.NewReader(raw))); err != nil || back.Bounds() != img.Rect {
		t.Errorf("%v %v", back, err)
	}
}

func TestDarkAt(t *testing.T) {
	grey := func(v byte) bits { return bits{2, 1, []byte{v, v, v, 0, 255, 255, 255, 0}} }
	here := []image.Point{{}, {X: -1}, {Y: 1}} // yang di luar gambar tidak dihitung
	for _, c := range []struct {
		v         byte
		was, want bool
	}{{0, false, true}, {111, false, true}, {128, false, false}, {128, true, true}, {143, true, true}, {145, true, false}, {255, true, false}} {
		if got := darkAt(grey(c.v), here, c.was); got != c.want {
			t.Errorf("abu-abu %d, tadinya gelap %v: %v", c.v, c.was, got)
		}
	}
	if !darkAt(grey(255), nil, true) || darkAt(grey(0), nil, false) {
		t.Error("tanpa titik yang terbaca jawabannya seharusnya tetap")
	}
	if blue := (bits{1, 1, []byte{255, 0, 0, 0}}); !darkAt(blue, here, false) {
		t.Error("biru tua dianggap terang")
	}
}

// Kursor dikabarkan sekali tiap berganti. Yang membalik warna ikut berganti saat layar di bawahnya menjadi gelap atau terang, dan hanya
// untuk itu layarnya dibaca.
func TestCursorWatch(t *testing.T) {
	const arrow, cross = 5, 7
	hc, readable, dark, looks := uintptr(0), true, false, 0
	w := &cursorWatch{
		read: func() (uintptr, image.Point, bool) { return hc, image.Pt(10, 20), readable },
		draw: func(hc uintptr) *CursorShape {
			switch hc {
			case 0:
				return &CursorShape{T: "cursor", Hidden: true}
			case cross:
				return &CursorShape{T: "cursor", Img: "hitam", light: "putih", inv: []image.Point{{X: 1, Y: 2}}}
			}
			return &CursorShape{T: "cursor", CSS: "default", Img: "panah"}
		},
		under: func(at image.Point, pts []image.Point, was bool) bool {
			if looks++; at != image.Pt(10, 20) || len(pts) != 1 || pts[0] != image.Pt(1, 2) {
				t.Errorf("yang dibaca %v %v", at, pts)
			}
			return dark
		},
	}
	now := time.Unix(0, 0)
	step := func(what, want string) {
		t.Helper()
		got := ""
		if s := w.Poll(now); s != nil {
			b, _ := json.Marshal(s)
			got = string(b)
		}
		if got != want {
			t.Errorf("%s: %s\nseharusnya %s", what, got, want)
		}
		now = now.Add(30 * time.Millisecond)
	}
	black, white := `{"t":"cursor","img":"hitam","hx":0,"hy":0}`, `{"t":"cursor","img":"putih","hx":0,"hy":0}`
	step("belum pernah tampil: pengontrol tetap memakai panahnya", "")
	hc = arrow
	step("panah", `{"t":"cursor","css":"default","img":"panah","hx":0,"hy":0}`)
	step("masih sama", "")
	hc, dark = cross, true
	step("tanda + di layar gelap langsung putih", white)
	dark = false
	for range 2 {
		step("terangnya diperiksa tiap 100 ms saja", "")
	}
	now = now.Add(cursorLook)
	step("layarnya menjadi terang", black)
	now = now.Add(cursorLook)
	step("dan tetap", "")
	hc, readable = arrow, false
	step("tidak terbaca, mis. layar aman", "")
	readable = true
	step("panah lagi", `{"t":"cursor","css":"default","img":"panah","hx":0,"hy":0}`)
	seen := looks
	for range 9 {
		step("kursor yang tidak membalik warna", "")
	}
	if looks != seen {
		t.Errorf("layarnya dibaca %d kali tanpa perlu", looks-seen)
	}
	hc = 0
	step("disembunyikan programnya", `{"t":"cursor","hidden":true,"hx":0,"hy":0}`)
}

package input

// Kursor PC ini untuk pengontrol (applyCursor di web/app.js). Tanpa Win32 supaya bisa dites di mana saja; cursor_windows.go yang
// membacanya dari Windows.
//
// Kursor Windows bisa membalik warna di bawahnya: kursor teks (I) dan tanda + tampak putih di layar gelap dan hitam di layar terang.
// Gambar PNG tidak bisa begitu, dan hanya satu gambar diam, jadi lingkaran "memuat" tidak berputar. Karena itu:
//   - kursor standar cukup disebut namanya (CursorCSS), lalu digambar sistem pengontrolnya sendiri: membalik warna, berputar, dan
//     seukuran kursor lain di sana;
//   - kursor buatan aplikasi yang membalik warna digambar hitam bertepi putih, atau putih bertepi hitam selama layar di bawahnya gelap.

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/color"
	"image/png"
	"time"
)

// CursorCSS = kursor standar Windows (IDC_*) dan nama CSS-nya. Chromium, juga WebView2, menggambar nama itu dengan kursor Windows yang
// sama (TestCursorNamesInBrowser). Halamannya hanya menerima nama yang ia kenal (CURSORS).
var CursorCSS = map[uintptr]string{
	32512: "default",     // IDC_ARROW
	32513: "text",        // IDC_IBEAM
	32514: "wait",        // IDC_WAIT
	32515: "crosshair",   // IDC_CROSS
	32642: "nwse-resize", // IDC_SIZENWSE
	32643: "nesw-resize", // IDC_SIZENESW
	32644: "ew-resize",   // IDC_SIZEWE
	32645: "ns-resize",   // IDC_SIZENS
	32646: "move",        // IDC_SIZEALL
	32648: "not-allowed", // IDC_NO
	32649: "pointer",     // IDC_HAND
	32650: "progress",    // IDC_APPSTARTING
	32651: "help",        // IDC_HELP
}

// CursorShape = pesan "cursor". Kursor standar membawa CSS, dan gambarnya tetap ikut untuk pengontrol versi lama.
type CursorShape struct {
	T      string `json:"t"`
	Hidden bool   `json:"hidden,omitempty"`
	ID     string `json:"id,omitempty"`
	CSS    string `json:"css,omitempty"`
	Img    string `json:"img,omitempty"`
	HX     int    `json:"hx"`
	HY     int    `json:"hy"`

	light string        // gambarnya untuk layar yang gelap; "" = tidak membalik warna
	inv   []image.Point // titik yang membalik warna, dihitung dari titik tunjuknya
}

// bits = titik-titik sebuah bitmap: BGRA, baris teratas lebih dulu.
type bits struct {
	w, h int
	px   []byte
}

// cursorImage menggambar kursor dari kedua bitmap-nya; col kosong = kursor monokrom, yang mask-nya berisi AND lalu XOR di bawahnya. inv =
// titik yang membalik warna: hitam bertepi putih, atau sebaliknya bila light.
func cursorImage(mask, col bits, light bool) (img *image.NRGBA, inv []image.Point) {
	w, h := mask.w, mask.h/2
	if col.px != nil {
		w, h = col.w, col.h
	}
	core, edge := color.NRGBA{A: 255}, color.NRGBA{255, 255, 255, 200}
	if light {
		core, edge = color.NRGBA{255, 255, 255, 255}, color.NRGBA{A: 200}
	}
	set := func(x, y int) bool { return x < mask.w && y < mask.h && mask.px[(y*mask.w+x)*4] != 0 }
	alpha := false // kursor 32 bit: mask-nya tidak berlaku
	for i := 3; i < len(col.px); i += 4 {
		alpha = alpha || col.px[i] != 0
	}
	img = image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			var c color.NRGBA
			and, xor := set(x, y), false
			if col.px == nil {
				if xor = set(x, y+h); xor {
					c = color.NRGBA{255, 255, 255, 0}
				}
			} else {
				i := (y*w + x) * 4
				c = color.NRGBA{col.px[i+2], col.px[i+1], col.px[i], col.px[i+3]}
				xor = c.R|c.G|c.B != 0
			}
			switch {
			case alpha:
			case !and:
				c.A = 255
			case xor:
				c = core
				inv = append(inv, image.Pt(x, y))
			default:
				c = color.NRGBA{}
			}
			img.SetNRGBA(x, y, c)
		}
	}
	for _, p := range inv {
		for _, d := range []image.Point{{X: 1}, {X: -1}, {Y: 1}, {Y: -1}} {
			if q := p.Add(d); q.In(img.Rect) && img.NRGBAAt(q.X, q.Y).A == 0 {
				img.SetNRGBA(q.X, q.Y, edge)
			}
		}
	}
	return img, inv
}

func cursorPNG(img image.Image) (string, error) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return "", err
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes()), nil
}

// darkAt: gambar px di titik-titik at rata-rata lebih gelap dari abu-abu tengah. was = jawaban sebelumnya, supaya di sekitar tengah
// kursornya tidak berganti-ganti.
func darkAt(px bits, at []image.Point, was bool) bool {
	sum, n := 0, 0
	for _, p := range at {
		if p.X >= 0 && p.Y >= 0 && p.X < px.w && p.Y < px.h {
			i := (p.Y*px.w + p.X) * 4
			sum += (114*int(px.px[i]) + 587*int(px.px[i+1]) + 299*int(px.px[i+2])) / 1000
			n++
		}
	}
	switch {
	case n == 0:
		return was
	case was:
		return sum/n < 144
	}
	return sum/n < 112
}

const cursorLook = 100 * time.Millisecond // terangnya layar di bawah kursor yang membalik warna diperiksa sesering ini

// cursorWatch menentukan kapan kabar kursor dikirim, dan warna mana yang dipakai.
type cursorWatch struct {
	read  func() (hc uintptr, at image.Point, ok bool) // kursor sekarang; hc 0 = tersembunyi
	draw  func(hc uintptr) *CursorShape
	under func(at image.Point, pts []image.Point, was bool) (dark bool)

	last  uintptr
	shape *CursorShape
	dark  bool
	next  time.Time
}

// Poll = pesan yang perlu dikirim sekarang, atau nil.
func (w *cursorWatch) Poll(now time.Time) *CursorShape {
	hc, at, ok := w.read()
	if !ok {
		return nil
	}
	send := hc != w.last
	if send {
		w.last, w.shape = hc, w.draw(hc)
	}
	switch {
	case w.shape == nil: // belum pernah tampil, mis. PC tanpa mouse: pengontrol tetap memakai panahnya sendiri
		return nil
	case w.shape.light == "":
		w.dark = false
	case send || !now.Before(w.next):
		w.next = now.Add(cursorLook)
		if dark := w.under(at, w.shape.inv, w.dark); dark != w.dark {
			w.dark, send = dark, true
		}
	}
	if !send {
		return nil
	}
	s := *w.shape
	if w.dark {
		s.Img = s.light
	}
	return &s
}

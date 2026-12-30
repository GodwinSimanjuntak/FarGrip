//go:build windows

package input

// Kursor PC ini dibaca dari Windows dan dikirim ke pengontrol, yang memakainya sebagai kursornya sendiri (cursor.go). Hasilnya terasa
// tanpa delay karena digambar di sisi pengontrol.

import (
	"cmp"
	"fmt"
	"image"
	"runtime"
	"sync"
	"unsafe"

	"fargrip/internal/winapi"
)

type cursorInfo struct {
	Size   uint32
	Flags  uint32
	Cursor uintptr
	Pos    winapi.Point
}

type iconInfo struct {
	FIcon    int32
	XHotspot uint32
	YHotspot uint32
	HbmMask  uintptr
	HbmColor uintptr
}

type bitmap struct {
	Type       int32
	Width      int32
	Height     int32
	WidthBytes int32
	Planes     uint16
	BitsPixel  uint16
	Bits       uintptr
}

type bitmapInfoHeader struct {
	Size          uint32
	Width         int32
	Height        int32
	Planes        uint16
	BitCount      uint16
	Compression   uint32
	SizeImage     uint32
	XPelsPerMeter int32
	YPelsPerMeter int32
	ClrUsed       uint32
	ClrImportant  uint32
}

// CurrentCursor = pegangan kursor saat ini (0 = tersembunyi) dan letaknya. ok false = tidak terbaca, mis. di layar aman.
func CurrentCursor() (hc uintptr, at image.Point, ok bool) {
	ci := cursorInfo{Size: uint32(unsafe.Sizeof(cursorInfo{}))}
	if r, _, _ := winapi.ProcGetCursorInfo.Call(uintptr(unsafe.Pointer(&ci))); r == 0 {
		return 0, at, false
	}
	if ci.Flags&1 != 0 {
		hc = ci.Cursor
	}
	return hc, image.Pt(int(ci.Pos.X), int(ci.Pos.Y)), true
}

// StandardCursors = pegangan tiap kursor standar dan nama CSS-nya. Pegangannya sama di semua program di sesi Windows ini, dan tetap sama
// bila temanya diganti.
var StandardCursors = sync.OnceValue(func() map[uintptr]string {
	m := map[uintptr]string{}
	for id, css := range CursorCSS {
		if h, _, _ := winapi.ProcLoadCursor.Call(0, id); h != 0 {
			m[h] = css
		}
	}
	return m
})

func bitmapBits(hdc, hbm uintptr) (w, h int, px []byte, ok bool) {
	var bm bitmap
	if r, _, _ := winapi.ProcGetObject.Call(hbm, unsafe.Sizeof(bm), uintptr(unsafe.Pointer(&bm))); r == 0 {
		return
	}
	w, h = int(bm.Width), int(bm.Height)
	if w <= 0 || h <= 0 || w > 256 || h > 512 {
		return
	}
	bi := bitmapInfoHeader{Size: 40, Width: int32(w), Height: -int32(h), Planes: 1, BitCount: 32}
	px = make([]byte, w*h*4)
	r, _, _ := winapi.ProcGetDIBits.Call(hdc, hbm, 0, uintptr(h), uintptr(unsafe.Pointer(&px[0])),
		uintptr(unsafe.Pointer(&bi)), 0)
	return w, h, px, r != 0
}

// cursorBits membaca titik-titik kursor ii; col kosong bila kursornya monokrom. DC layar harus dikembalikan dari thread yang
// meminjamnya, jadi goroutine ini tidak boleh pindah thread selama itu, dan DC-nya dipinjam sesingkat mungkin.
func cursorBits(ii *iconInfo) (mask, col bits, err error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	hdc := GetDC()
	defer ReleaseDC(hdc)
	var ok bool
	if mask.w, mask.h, mask.px, ok = bitmapBits(hdc, ii.HbmMask); !ok {
		return mask, col, fmt.Errorf("mask gagal dibaca")
	}
	if ii.HbmColor != 0 {
		if col.w, col.h, col.px, ok = bitmapBits(hdc, ii.HbmColor); !ok {
			return mask, col, fmt.Errorf("warna gagal dibaca")
		}
	}
	return mask, col, nil
}

// Meminjam dan mengembalikan DC layar. Var karena tes memeriksa thread dan hasilnya.
var (
	GetDC     = func() uintptr { r, _, _ := winapi.ProcGetDC.Call(0); return r }
	ReleaseDC = func(hdc uintptr) bool { r, _, _ := winapi.ProcReleaseDC.Call(0, hdc); return r != 0 }
)

// RenderCursor menggambar kursor hc apa adanya.
func RenderCursor(hc uintptr) (*CursorShape, error) {
	var ii iconInfo
	if r, _, _ := winapi.ProcGetIconInfo.Call(hc, uintptr(unsafe.Pointer(&ii))); r == 0 {
		return nil, fmt.Errorf("GetIconInfo gagal")
	}
	defer func() {
		if ii.HbmMask != 0 {
			winapi.ProcDeleteObject.Call(ii.HbmMask)
		}
		if ii.HbmColor != 0 {
			winapi.ProcDeleteObject.Call(ii.HbmColor)
		}
	}()
	mask, col, err := cursorBits(&ii)
	if err != nil {
		return nil, err
	}
	s := &CursorShape{T: "cursor", ID: fmt.Sprintf("%x", hc), HX: int(ii.XHotspot), HY: int(ii.YHotspot)}
	img, inv := cursorImage(mask, col, false)
	if s.Img, err = cursorPNG(img); err != nil || len(inv) == 0 {
		return s, err
	}
	img, _ = cursorImage(mask, col, true)
	for _, p := range inv {
		s.inv = append(s.inv, p.Sub(image.Pt(s.HX, s.HY)))
	}
	s.light, err = cursorPNG(img)
	return s, err
}

// cursorShape = pesan untuk kursor hc.
func cursorShape(hc uintptr) *CursorShape {
	if hc == 0 {
		return &CursorShape{T: "cursor", Hidden: true}
	}
	css := StandardCursors()[hc]
	s, err := RenderCursor(hc)
	if err != nil { // panah biasa, daripada kursor sebelumnya yang tertinggal di pengontrol
		return &CursorShape{T: "cursor", ID: fmt.Sprintf("%x", hc), CSS: cmp.Or(css, "default")}
	}
	if css != "" {
		s.CSS, s.light, s.inv = css, "", nil
	}
	return s
}

// darkUnder: layar di bawah titik-titik pts, dihitung dari at, gelap (darkAt). Kursornya sendiri tidak ikut terbaca.
func darkUnder(at image.Point, pts []image.Point, was bool) bool {
	var r image.Rectangle
	for _, p := range pts {
		r = r.Union(image.Rectangle{Min: p, Max: p.Add(image.Pt(1, 1))})
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	hdc := GetDC()
	defer ReleaseDC(hdc)
	mem, _, _ := winapi.ProcCreateCompatibleDC.Call(hdc)
	if mem == 0 {
		return was
	}
	defer winapi.ProcDeleteDC.Call(mem)
	bmp, _, _ := winapi.ProcCreateCompatibleBitmap.Call(hdc, uintptr(r.Dx()), uintptr(r.Dy()))
	if bmp == 0 {
		return was
	}
	defer winapi.ProcDeleteObject.Call(bmp)
	old, _, _ := winapi.ProcSelectObject.Call(mem, bmp)
	copied, _, _ := winapi.ProcBitBlt.Call(mem, 0, 0, uintptr(r.Dx()), uintptr(r.Dy()), hdc, uintptr(at.X+r.Min.X), uintptr(at.Y+r.Min.Y), 0x00CC0020) // SRCCOPY
	winapi.ProcSelectObject.Call(mem, old)
	var px bits
	var ok bool
	if px.w, px.h, px.px, ok = bitmapBits(hdc, bmp); copied == 0 || !ok {
		return was
	}
	in := make([]image.Point, len(pts))
	for i, p := range pts {
		in[i] = p.Sub(r.Min)
	}
	return darkAt(px, in, was)
}

func NewCursorWatch() *cursorWatch {
	return &cursorWatch{read: CurrentCursor, draw: cursorShape, under: darkUnder}
}

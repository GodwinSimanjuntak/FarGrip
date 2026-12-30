package input

import (
	"image"
	"runtime"
	"strings"
	"testing"
	"time"
	"unsafe"

	"fargrip/internal/winapi"
)

// Kursor standar disebut namanya, dan gambarnya tetap ikut untuk pengontrol versi lama.
func TestStandardCursors(t *testing.T) {
	if len(StandardCursors()) == 0 {
		t.Skip("mesin ini tidak punya kursor")
	}
	for id, css := range CursorCSS {
		h, _, _ := winapi.ProcLoadCursor.Call(0, id)
		if h == 0 {
			t.Logf("%d (%s) tidak ada di mesin ini", id, css)
			continue
		}
		s := cursorShape(h)
		if s.CSS != css || !strings.HasPrefix(s.Img, "data:image/png;base64,") || s.light != "" || s.inv != nil {
			t.Errorf("%d: %q, gambarnya %d huruf; seharusnya %q", id, s.CSS, len(s.Img), css)
		}
	}
	if s := cursorShape(0xbad); s.CSS != "default" || s.Img != "" { // daripada kursor sebelumnya yang tertinggal
		t.Errorf("kursor yang tidak terbaca: %+v", s)
	}
}

// Kursor buatan aplikasi yang membalik warna mengikuti terang gelapnya layar yang sungguh ada di bawahnya.
func TestCursorOverScreen(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	and, xor := make([]byte, 128), make([]byte, 128)
	for i := range and {
		and[i] = 0xff
	}
	for i := range 32 { // tanda + selebar 32 titik, titik tunjuknya di tengah
		xor[16*4+i/8] |= 0x80 >> (i % 8)
		xor[i*4+2] |= 0x80
	}
	hc, _, err := winapi.User32.NewProc("CreateCursor").Call(0, 16, 16, 32, 32, uintptr(unsafe.Pointer(&and[0])), uintptr(unsafe.Pointer(&xor[0])))
	if hc == 0 {
		t.Skipf("kursor uji tidak bisa dibuat: %v", err)
	}
	defer winapi.User32.NewProc("DestroyCursor").Call(hc)
	s := cursorShape(hc)
	if s.CSS != "" || s.HX != 16 || s.HY != 16 || len(s.inv) != 63 || s.light == "" || s.light == s.Img {
		t.Fatalf("tanda + dibaca sebagai %q di %d,%d dengan %d titik yang membalik warna", s.CSS, s.HX, s.HY, len(s.inv))
	}
	for _, c := range []struct {
		style uintptr
		dark  bool
	}{{0x4, true}, {0x6, false}} { // SS_BLACKRECT, SS_WHITERECT
		h, _, err := winapi.ProcCreateWindowEx.Call(0x08000088 /* di atas, tanpa fokus, tanpa taskbar */, uintptr(unsafe.Pointer(winapi.Utf16("STATIC"))), 0, 0x90000000|c.style, 40, 40, 200, 200, 0, 0, 0, 0)
		if h == 0 {
			t.Skipf("jendela uji tidak bisa dibuat (mesin tanpa desktop): %v", err)
		}
		winapi.ProcUpdateWindow.Call(h)
		got, start := !c.dark, time.Now()
		for got != c.dark && time.Since(start) < 3*time.Second { // sampai Windows menggambarnya ke layar
			time.Sleep(20 * time.Millisecond)
			got = darkUnder(image.Pt(140, 140), s.inv, !c.dark)
		}
		if got != c.dark {
			t.Errorf("jendela gelap %v terbaca gelap %v", c.dark, got)
		}
		at, n := time.Now(), 0
		for ; time.Since(at) < 300*time.Millisecond; n++ {
			darkUnder(image.Pt(140, 140), s.inv, false)
		}
		t.Logf("gelap %v: sekali membaca layar %.1f ms", c.dark, 300/float64(n))
		winapi.ProcDestroyWindow.Call(h)
	}
}

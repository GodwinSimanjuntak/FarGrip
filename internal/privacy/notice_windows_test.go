package privacy

import (
	"strings"
	"testing"
	"time"
	"unsafe"

	"fargrip/internal/testkit"
	"fargrip/internal/transfer"
	"fargrip/internal/winapi"

	"golang.org/x/sys/windows"
)

func noticeWindow() uintptr {
	h, _, _ := transfer.ProcFdFindWindowEx.Call(0, 0, uintptr(unsafe.Pointer(winapi.Utf16(ntClass))), 0)
	return h
}

// Tulisan "diblokir dari jauh": tampil di atas, tembus klik, tidak ikut ke gambar yang dikirim, tidak bisa ditutup program lain, dan hilang
// begitu tidak diminta lagi.
func TestNotice(t *testing.T) {
	visible := func(h uintptr) bool { r, _, _ := winapi.ProcIsWindowVisible.Call(h); return r != 0 }
	defer SetNotice("")
	for range 3 {
		SetNotice("Keyboard dan mouse PC ini diblokir dari jauh.")
		for end := time.Now().Add(3 * time.Second); !visible(noticeWindow()); time.Sleep(20 * time.Millisecond) {
			if time.Now().After(end) {
				t.Skip("jendelanya tidak tampil di mesin ini (tanpa desktop interaktif, atau terkunci)")
			}
		}
		h := noticeWindow()
		style, _, _ := winapi.ProcGetWindowLongPtr.Call(h, ^uintptr(19)) // GWL_EXSTYLE
		if want := uintptr(ovExStyle); style&want != want {
			t.Errorf("gayanya %#x, harusnya memuat %#x", style, want)
		}
		var aff uint32
		if r, _, _ := OvAffinOf.Call(h, uintptr(unsafe.Pointer(&aff))); windows.RtlGetVersion().BuildNumber >= minExcludeBuild && (r == 0 || aff != WdaExcludeFromCapture) {
			t.Errorf("tangkapan layarnya %#x", aff)
		}
		size := func() (r OvRect) { OvRectOf.Call(h, uintptr(unsafe.Pointer(&r))); return r }
		short := size()
		if short.T < 0 || short.T > 60 || short.R-short.L < 200 || short.B-short.T < 20 {
			t.Errorf("tempatnya %+v", short)
		}
		winapi.ProcPostMessage.Call(h, 0x0010, 0, 0) // WM_CLOSE dari luar
		SetNotice(strings.Repeat("panjang ", 60))
		testkit.WaitUntil("tulisannya berganti", t, func() bool { r := size(); return r.B-r.T > short.B-short.T })
		if noticeWindow() != h {
			t.Error("jendelanya ditutup program lain, atau dibuat ulang")
		}
		SetNotice("")
		testkit.WaitUntil("tulisannya hilang", t, func() bool { return noticeWindow() == 0 })
	}
}

// Ditahan dengan hook: hanya satu, layar privasi meminjamnya, dan sesudah itu kembali.
func TestHoldByHook(t *testing.T) {
	stop, err := HoldByHook(func() {})
	if err != nil {
		t.Skipf("hook input tidak bisa dipasang di mesin ini: %v", err)
	}
	if _, err := HoldByHook(func() {}); err == nil {
		t.Error("dua sekaligus")
	}
	defer func() { // yang masih mengawasi sesudahnya jangan dipakai tes lain
		if g, ok := PgKeep.Take(); ok {
			g.Stop()
		}
	}()
	mine := func() bool {
		h := hookHolder.Load()
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.g != nil && PgCur.Load() == h.g
	}
	if !mine() {
		t.Error("tidak menahan apa pun")
	}
	for range 2 {
		g, err := StartInputGuard(false, func() {})
		if err != nil {
			t.Fatalf("layar privasi tidak bisa meminjamnya: %v", err)
		}
		if mine() {
			t.Error("dipegang keduanya")
		}
		g.linger(func() {})
		testkit.WaitUntil("kembali ditahan", t, mine)
	}
	stop()
	if hookHolder.Load() != nil {
		t.Error("masih menahan")
	}
	again, err := HoldByHook(func() {})
	if err != nil {
		t.Fatalf("tidak bisa diminta lagi: %v", err)
	}
	again()
}

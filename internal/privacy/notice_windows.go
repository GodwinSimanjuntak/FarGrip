package privacy

// Tulisan kecil di atas layar PC ini selama keyboard dan mouse-nya diblokir dari jauh: orang di depannya tahu PC-nya tidak rusak, dan bagaimana
// memakainya lagi. Tampil terus, bukan hanya waktu disentuh: selama ditahan Windows tidak memberi tahu siapa pun bahwa mouse-nya digerakkan.
// Tembus klik dan tidak ikut ke gambar yang dikirim. Selama layar privasi tampil ia sembunyi: layar hitam tidak boleh bertulisan.

import (
	"log"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"

	"fargrip/internal/agent"
	"fargrip/internal/config"
	"fargrip/internal/winapi"
)

var (
	ntRound  = OvGdi32.NewProc("CreateRoundRectRgn")
	ntRegion = winapi.OvUser32.NewProc("SetWindowRgn")
	ntGetDC  = winapi.OvUser32.NewProc("GetDC")
	ntDropDC = winapi.OvUser32.NewProc("ReleaseDC")

	ntOnce sync.Once
	ntErr  error

	nt struct {
		mu   sync.Mutex
		text string
		hwnd uintptr // 0 = belum atau tidak lagi ada
		up   bool    // thread-nya jalan
	}
	ntLaid struct { // hanya disentuh thread jendelanya
		text string
		w, h int32
		dpi  uintptr
	}
)

const (
	ntClass = "FarGripNotice"
	ntSync  = 0x8001 // WM_APP+1: tulisannya berganti
	ntAlpha = 236
)

// SetNotice menampilkan text, atau dengan "" menghapusnya.
func SetNotice(text string) {
	nt.mu.Lock()
	nt.text = text
	hwnd := nt.hwnd
	if text != "" && !nt.up {
		nt.up = true
		go ntRun()
	}
	nt.mu.Unlock()
	if hwnd != 0 {
		winapi.ProcPostMessage.Call(hwnd, ntSync, 0, 0)
	}
}

func ntRun() {
	winapi.LockThread() // tidak pernah dilepas: jendelanya milik thread ini
	for {
		if err := ntCreate(); err != nil {
			log.Printf("tulisan \"diblokir dari jauh\" tidak bisa ditampilkan: %v", err)
			nt.mu.Lock()
			nt.up = false
			nt.mu.Unlock()
			return
		}
		var m winapi.WinMsg
		for {
			r, _, _ := winapi.ProcGetMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
			if int32(r) <= 0 {
				break
			}
			winapi.ProcTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
			winapi.ProcDispatchMessage.Call(uintptr(unsafe.Pointer(&m)))
		}
		nt.mu.Lock()
		nt.hwnd = 0
		again := nt.text != "" // diminta lagi selagi yang tadi ditutup
		nt.up = again
		nt.mu.Unlock()
		if !again {
			return
		}
	}
}

func ntCreate() error {
	ntOnce.Do(func() {
		wc := winapi.WndClassEx{Size: uint32(unsafe.Sizeof(winapi.WndClassEx{})), WndProc: syscall.NewCallback(ntProc), ClassName: winapi.Utf16(ntClass)}
		if r, _, e := winapi.ProcRegisterClassEx.Call(uintptr(unsafe.Pointer(&wc))); r == 0 {
			ntErr = e
		}
	})
	if ntErr != nil {
		return ntErr
	}
	hwnd, _, e := winapi.ProcCreateWindowEx.Call(ovExStyle, uintptr(unsafe.Pointer(winapi.Utf16(ntClass))), 0, 0x80000000 /* WS_POPUP */, 0, 0, 10, 10, 0, 0, 0, 0)
	if hwnd == 0 {
		return e
	}
	ovLayered.Call(hwnd, 0, ntAlpha, 0x2) // LWA_ALPHA
	if windows.RtlGetVersion().BuildNumber >= minExcludeBuild {
		OvAffin.Call(hwnd, WdaExcludeFromCapture) // di Windows yang lebih lama ikut terlihat di sesi
	}
	ntLaid.text = ""
	nt.mu.Lock()
	nt.hwnd = hwnd
	nt.mu.Unlock()
	ovTimer.Call(hwnd, ovWatch, 250, 0)
	ntShow(hwnd)
	return nil
}

func ntProc(hwnd, msg, wp, lp uintptr) uintptr {
	switch msg {
	case 0x000F: // WM_PAINT
		var ps ovPaint
		hdc, _, _ := ovBegin.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
		if hdc != 0 {
			ntPaint(hdc, hwnd)
		}
		ovEnd.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
		return 0
	case 0x0014: // WM_ERASEBKGND
		return 1
	case 0x0021: // WM_MOUSEACTIVATE
		return 3 // MA_NOACTIVATE
	case 0x0010: // WM_CLOSE: program lain tidak bisa menutupnya
		return 0
	case 0x0113, 0x007E, ntSync: // WM_TIMER, WM_DISPLAYCHANGE
		ntShow(hwnd)
		return 0
	case 0x0002: // WM_DESTROY
		winapi.ProcPostQuitMessage.Call(0)
		return 0
	}
	r, _, _ := winapi.ProcDefWindowProc.Call(hwnd, msg, wp, lp)
	return r
}

// ntShow menaruh jendelanya di tengah atas monitor utama, menyembunyikannya selama tidak boleh terlihat, atau menutupnya.
func ntShow(hwnd uintptr) {
	nt.mu.Lock()
	text := nt.text
	nt.mu.Unlock()
	if text == "" {
		winapi.ProcDestroyWindow.Call(hwnd)
		return
	}
	OvMu.Lock()
	covered := OvCur != nil
	OvMu.Unlock()
	if covered || config.SessionLocked(agent.OwnSession()) {
		winapi.ProcShowWindow.Call(hwnd, 0) // SW_HIDE
		return
	}
	dpi := uintptr(96)
	if winapi.ProcGetDpiForSystem.Find() == nil {
		dpi, _, _ = winapi.ProcGetDpiForSystem.Call()
	}
	sw := int32(winapi.SysMetric(0)) // SM_CXSCREEN: monitor utama, yang selalu mulai di 0,0
	if ntLaid.text != text || ntLaid.dpi != dpi || ntLaid.w > sw {
		px := func(n int32) int32 { return n * int32(dpi) / 96 }
		size := OvRect{R: max(px(200), min(px(900), sw-px(80)))}
		ntDraw(0, hwnd, text, dpi, &size, 0x0400) // DT_CALCRECT
		ntLaid.text, ntLaid.dpi, ntLaid.w, ntLaid.h = text, dpi, size.R-size.L+px(36), size.B-size.T+px(16)
		rgn, _, _ := ntRound.Call(0, 0, uintptr(ntLaid.w+1), uintptr(ntLaid.h+1), uintptr(px(18)), uintptr(px(18)))
		ntRegion.Call(hwnd, rgn, 1)
		ovInvalid.Call(hwnd, 0, 1)
	}
	winapi.ProcSetWindowPos.Call(hwnd, ^uintptr(0), uintptr((sw-ntLaid.w)/2), uintptr(8*int32(dpi)/96), uintptr(ntLaid.w), uintptr(ntLaid.h), 0x0010|0x0040) // HWND_TOPMOST, NOACTIVATE|SHOWWINDOW
}

func ntPaint(hdc, hwnd uintptr) {
	rc := OvRect{R: ntLaid.w, B: ntLaid.h}
	brush, _, _ := ovStock.Call(18) // DC_BRUSH
	ovDcBrush.Call(hdc, colorref("#14181F"))
	ovFill.Call(hdc, uintptr(unsafe.Pointer(&rc)), brush)
	rc.T += 8 * int32(ntLaid.dpi) / 96
	ntDraw(hdc, hwnd, ntLaid.text, ntLaid.dpi, &rc, 0)
}

// ntDraw menulis text di rc, atau dengan DT_CALCRECT hanya mengukurnya. hdc = 0: diambil dari jendelanya.
func ntDraw(hdc, hwnd uintptr, text string, dpi uintptr, rc *OvRect, more uintptr) {
	if hdc == 0 {
		if hdc, _, _ = ntGetDC.Call(hwnd); hdc == 0 {
			return
		}
		defer ntDropDC.Call(hwnd, hdc)
	}
	f, _, _ := ovFont.Call(uintptr(^(15*int(dpi)/96)+1), 0, 0, 0, 600, 0, 0, 0, 1, 0, 0, 5 /* CLEARTYPE */, 0, uintptr(unsafe.Pointer(winapi.Utf16("Segoe UI"))))
	if f != 0 {
		old, _, _ := OvSelect.Call(hdc, f)
		defer func() { OvSelect.Call(hdc, old); OvDelete.Call(f) }()
	}
	ovBkMode.Call(hdc, 1) // TRANSPARENT
	ovTextClr.Call(hdc, colorref("#FFFFFF"))
	ovDrawTxt.Call(hdc, uintptr(unsafe.Pointer(winapi.Utf16(text))), ^uintptr(0), uintptr(unsafe.Pointer(rc)), 0x0001|0x0010|0x0800|more) // DT_CENTER|DT_WORDBREAK|DT_NOPREFIX
}

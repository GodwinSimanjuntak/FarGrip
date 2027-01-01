package privacy

// Jendela mode privasi: satu jendela di atas semua monitor PC ini, dikecualikan dari tangkapan layar
// (WDA_EXCLUDEFROMCAPTURE) dan tembus klik, sehingga orang di depan PC melihat overlay sedangkan yang meremote tetap
// melihat dan mengendalikan desktop asli. Pada "Matikan layar" monitornya ikut dimatikan selama jendela ini tampil (monoff.go).
// Gagal tertutup: kalau Windows tidak bisa mengecualikan jendela dari tangkapan, overlay TIDAK ditampilkan.
// Siapa yang menyalakan dan kapan ditutup: PrivOwners di privacy.go.

import (
	"fmt"
	"image"
	"log"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"fargrip/internal/agent"
	"fargrip/internal/common"
	"fargrip/internal/config"
	"fargrip/internal/transfer"
	"fargrip/internal/winapi"

	"golang.org/x/sys/windows"
)

var (
	OvGdi32    = windows.NewLazySystemDLL("gdi32.dll")
	ovBegin    = winapi.OvUser32.NewProc("BeginPaint")
	ovEnd      = winapi.OvUser32.NewProc("EndPaint")
	ovFill     = winapi.OvUser32.NewProc("FillRect")
	ovDrawTxt  = winapi.OvUser32.NewProc("DrawTextW")
	ovClient   = winapi.OvUser32.NewProc("GetClientRect")
	OvAffin    = winapi.OvUser32.NewProc("SetWindowDisplayAffinity")
	OvAffinOf  = winapi.OvUser32.NewProc("GetWindowDisplayAffinity")
	ovLayered  = winapi.OvUser32.NewProc("SetLayeredWindowAttributes")
	OvRectOf   = winapi.OvUser32.NewProc("GetWindowRect")
	OvNear     = winapi.OvUser32.NewProc("GetWindow")
	ovTimer    = winapi.OvUser32.NewProc("SetTimer")
	ovTimerOff = winapi.OvUser32.NewProc("KillTimer")
	ovCursor   = winapi.OvUser32.NewProc("SetCursor")
	ovPlace    = winapi.OvUser32.NewProc("SetCursorPos")
	OvHotkey   = winapi.OvUser32.NewProc("RegisterHotKey")
	ovInvalid  = winapi.OvUser32.NewProc("InvalidateRect")
	ovSession  = windows.NewLazySystemDLL("wtsapi32.dll").NewProc("WTSRegisterSessionNotification")

	ovMsgAllow = winapi.OvUser32.NewProc("ChangeWindowMessageFilterEx")
	ovStock    = OvGdi32.NewProc("GetStockObject")
	ovDcBrush  = OvGdi32.NewProc("SetDCBrushColor")
	ovFont     = OvGdi32.NewProc("CreateFontW")
	OvSelect   = OvGdi32.NewProc("SelectObject")
	OvDelete   = OvGdi32.NewProc("DeleteObject")
	ovTextClr  = OvGdi32.NewProc("SetTextColor")
	ovBkMode   = OvGdi32.NewProc("SetBkMode")
	ovSaveDC   = OvGdi32.NewProc("SaveDC")
	ovUndoDC   = OvGdi32.NewProc("RestoreDC")
	ovClip     = OvGdi32.NewProc("IntersectClipRect")
	ovStretch  = OvGdi32.NewProc("StretchDIBits")
	ovScale    = OvGdi32.NewProc("SetStretchBltMode")

	ovFontLog, ovSceneLog sync.Once // yang tidak bisa digambar dicatat sekali: layarnya digambar berkali-kali
)

type OvRect struct{ L, T, R, B int32 }
type ovPaint struct {
	HDC     uintptr
	Erase   int32
	Paint   OvRect
	Restore int32
	IncUpd  int32
	Rsv     [32]byte
}

type OverlayWin struct {
	Gen     uint64
	Hwnd    uintptr
	Spec    OverlaySpec // dijaga OvMu
	next    OverlaySpec // dijaga OvMu: yang terakhir diminta; tampil begitu gambarnya jadi (ovFresh)
	Closing atomic.Bool // ditutup host ini, bukan pintasan darurat
	Guarded atomic.Bool // input fisik diblokir, kecuali selama Windows terkunci
	locked  atomic.Bool // Windows terkunci, lihat syncGuard
	killed  atomic.Bool // pintasan darurat sudah dikabarkan, lihat kill
	rest    atomic.Bool // tidak ada lagi sesi di baliknya, lihat WinScreen.left
	shot    atomic.Bool // panah mouse-nya sedang diambil perekam, lihat PointerInPicture
	yield   atomic.Bool // orang di PC ini sudah melepas tahanan HoldAll: tidak diminta lagi selama jendela ini
	done    chan struct{}
	gone    chan struct{} // jendelanya sudah tidak ada: lapisan di atasnya (holdCover) ditutup

	// hanya disentuh thread jendela
	Hotkey bool
	guard  *inputGuard
	scene  string    // pemandangan yang sedang tampil; "" = warna dan tulisan saja
	since  time.Time // sejak kapan
	pix    []uint32
	strong bool // HoldAll sedang diminta
	blind  bool // panah mouse-nya disembunyikan, lihat syncPointer
	mag    bool // MagInitialize sudah dipanggil
}

// HoldAll meminta layanan FarGrip menahan keyboard dan mouse PC ini (input.Holder), atau melepasnya. Dipakai selama jendela Administrator ada
// di depan: di sana hook penjaga input tidak dipanggil, jadi orang di depan PC bisa mengetik buta ke jendela itu. nil = tidak bisa.
// Selama itu pintasan daruratnya Ctrl+Alt+Del: sesudahnya tahanannya lepas, dan Ctrl+Alt+Shift+F12 dikenali lagi seperti biasa.
var (
	HoldAll func(on bool)
	HeldAll atomic.Bool // sedang ditahan
)

// HoldAllGone: orang di PC ini melepas tahanannya dengan Ctrl+Alt+Del.
func HoldAllGone() {
	OvMu.Lock()
	defer OvMu.Unlock()
	if OvCur != nil {
		OvCur.yield.Store(true)
	}
}

func (w *OverlayWin) syncHold() {
	f := HoldAll
	if f == nil {
		return
	}
	OvMu.Lock()
	touch := w.Spec.Keep && w.Spec.Touch
	OvMu.Unlock()
	want := false
	if w.Guarded.Load() && !w.locked.Load() && !w.yield.Load() && !(touch && w.rest.Load()) { // yang dibuka dengan menyentuh PC-nya harus bisa disentuh
		_, want = agent.ForegroundBlocked()
	}
	if want != w.strong {
		w.strong = want
		f(want)
	}
}

var (
	OvMu     sync.Mutex
	OvCur    *OverlayWin
	ovGen    uint64 // hanya disentuh show, yang dipanggil berurutan oleh PrivOwners
	ovOnce   sync.Once
	ovClsErr error
)

const (
	ovClass = "FarGripPrivacyOverlay"
	// TOPMOST | TOOLWINDOW | NOACTIVATE, lalu LAYERED | TRANSPARENT: klik, scroll, dan WindowFromPoint menembusnya
	ovExStyle = 0x00000008 | 0x00000080 | 0x08000000 | 0x00080000 | 0x00000020

	OvMsgSpec  = 0x8001 // WM_APP+1: isi overlay berganti
	OvMsgKill  = 0x8002 // WM_APP+2: pintasan darurat, dilihat penjaga input atau FarGrip lain di PC ini (killOthers); jangan diganti
	ovMsgGuard = 0x8003 // WM_APP+3: setelan blokir input berganti
	ovMsgRest  = 0x8004 // WM_APP+4: rest berganti
	OvThrough  = 0x20   // WS_EX_TRANSPARENT: tembus klik

	ovWatch = 1 // WM_TIMER: jendelanya masih menutup semua monitor dan masih paling atas?
	ovTick  = 2 // WM_TIMER: gambar berikutnya dari pemandangan yang bergerak
)

func ovWndProc(hwnd, msg, wp, lp uintptr) uintptr {
	OvMu.Lock()
	w := OvCur
	OvMu.Unlock()
	if w == nil || w.Hwnd != hwnd { // belum / tidak lagi dipakai
		w = nil
	}
	switch msg {
	case 0x000F: // WM_PAINT
		var ps ovPaint
		hdc, _, _ := ovBegin.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
		if w != nil && hdc != 0 {
			w.paint(hdc)
		}
		ovEnd.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
		return 0
	case 0x0014: // WM_ERASEBKGND
		return 1
	case 0x0010: // WM_CLOSE: hanya dari hide; program lain tidak bisa menutupnya
		if w != nil && !w.Closing.Load() {
			return 0
		}
	case 0x0113: // WM_TIMER
		switch {
		case w == nil:
		case wp == ovTick:
			ovInvalid.Call(hwnd, 0, 0)
		default:
			w.fit()
			raiseWindow(hwnd)
			w.syncHold()
			w.syncPointer(false)
		}
		return 0
	case 0x007E: // WM_DISPLAYCHANGE: monitor ditambah / dilepas, resolusi berganti
		if w != nil {
			w.fit()
			ovInvalid.Call(hwnd, 0, 1)
			Monitors.Again() // monitornya bisa bangun oleh sinyal yang berganti
		}
		return 0
	case OvMsgSpec:
		ovInvalid.Call(hwnd, 0, 1)
		return 0
	case ovMsgGuard:
		if w != nil {
			w.syncGuard()
		}
		return 0
	case ovMsgRest:
		if w != nil {
			w.syncRest()
		}
		return 0
	case 0x02B1: // WM_WTSSESSION_CHANGE
		if w != nil && (wp == 7 || wp == 8) { // WTS_SESSION_LOCK, WTS_SESSION_UNLOCK
			w.locked.Store(wp == 7)
			w.syncGuard()
			w.syncPointer(false)
		}
		return 0
	case 0x0021: // WM_MOUSEACTIVATE
		return 3 // MA_NOACTIVATE
	case 0x0020: // WM_SETCURSOR: hanya selama rest, karena selain itu jendelanya tembus klik
		ovCursor.Call(0)
		return 1
	case 0x0246, 0x0201, 0x0204, 0x0207, 0x020B, 0x020A, 0x020E: // WM_POINTERDOWN, dan mouseTouch: yang tidak lewat hook, mis. layar sentuh
		overlayTouched()
		return 0
	case 0x0312, OvMsgKill: // WM_HOTKEY
		if w != nil {
			w.kill() // juga bila host ini sedang menutupnya: pengontrol bisa menyalakannya lagi sesaat kemudian
			lockBeforeOpen()
		}
		winapi.ProcDestroyWindow.Call(hwnd)
		return 0
	case 0x0002: // WM_DESTROY
		winapi.ProcPostQuitMessage.Call(0)
		return 0
	}
	r, _, _ := winapi.ProcDefWindowProc.Call(hwnd, msg, wp, lp)
	return r
}

func VirtualScreen() OvRect {
	x, y := int32(winapi.SysMetric(76)), int32(winapi.SysMetric(77)) // SM_XVIRTUALSCREEN, SM_YVIRTUALSCREEN
	return OvRect{x, y, x + int32(winapi.SysMetric(78)), y + int32(winapi.SysMetric(79))}
}

// fit menyesuaikan jendela dengan monitor yang ada sekarang.
func (w *OverlayWin) fit() {
	var now OvRect
	OvRectOf.Call(w.Hwnd, uintptr(unsafe.Pointer(&now)))
	want := VirtualScreen()
	if now == want || want.R <= want.L || want.B <= want.T { // kosong: semua monitor sedang dilepas
		return
	}
	winapi.ProcSetWindowPos.Call(w.Hwnd, ^uintptr(0), uintptr(want.L), uintptr(want.T), uintptr(want.R-want.L), uintptr(want.B-want.T), 0x0010) // HWND_TOPMOST, NOACTIVATE
	ovInvalid.Call(w.Hwnd, 0, 1)
}

// raiseWindow mengembalikan jendela top ke paling atas bila ada jendela lain yang tampil di atasnya (menu, jendela always-on-top).
// Menu Start dan notifikasi Windows berada di lapisan yang hanya bisa dilampaui agen (cover_windows.go).
func raiseWindow(top uintptr) {
	h := top
	for range 64 { // sebanyak itu jendela tersembunyi di atasnya: dinaikkan saja, tanpa mencari yang tampil
		if h, _, _ = OvNear.Call(h, 3); h == 0 { // GW_HWNDPREV: jendela tepat di atasnya
			return
		}
		if v, _, _ := winapi.ProcIsWindowVisible.Call(h); v != 0 && classOf(h) != cvClass {
			break
		}
	}
	winapi.ProcSetWindowPos.Call(top, ^uintptr(0), 0, 0, 0, 0, 0x0001|0x0002|0x0010) // HWND_TOPMOST, NOSIZE|NOMOVE|NOACTIVATE
}

// syncGuard memasang penjaga input, atau mengganti caranya menurut Pengaturan. Bila blokir input dimatikan, penjaga tetap
// mengawasi pintasan darurat: hotkey Windows sendiri tidak cukup, karena Ctrl, Alt, dan Shift yang ditahan orang di depan
// PC bisa "dilepas" dengan input suntikan dari pengontrol.
//
// Selama Windows terkunci tidak ada yang ditelan: tirai layar kuncinya ada di desktop yang sama, jadi orang di depan PC tidak akan pernah
// sampai ke kolom password-nya. Yang dilihatnya di sana hanya layar kunci.
func (w *OverlayWin) syncGuard() {
	off := PrivNoGuard.Load()
	watch := off || w.locked.Load()
	if w.guard != nil {
		w.guard.St.Watch.Store(watch)
	} else {
		hwnd := w.Hwnd
		g, err := StartInputGuard(watch, func() {
			w.kill() // dicatat sekarang: pesan di bawah ini hilang bila pengontrol baru saja menutup jendelanya
			winapi.ProcPostMessage.Call(hwnd, OvMsgKill, 0, 0)
		})
		if err != nil {
			log.Printf("layar privasi: penjaga keyboard dan mouse PC ini tidak bisa dipasang: %v", err)
		}
		w.guard = g
	}
	w.Guarded.Store(w.guard != nil && !off)
}

// Left: semua sesinya sudah selesai dan layarnya tetap menyala. Klik dan sentuhan berhenti di jendelanya, tidak lagi menembus ke desktop
// yang tertutup, dan panah mouse-nya hilang.
func (WinScreen) Left(on bool) {
	OvMu.Lock()
	w := OvCur
	OvMu.Unlock()
	if w != nil && w.rest.Swap(on) != on {
		winapi.ProcPostMessage.Call(w.Hwnd, ovMsgRest, 0, 0)
	}
}

func (w *OverlayWin) syncRest() {
	const exStyle = ^uintptr(19) // GWL_EXSTYLE (-20)
	style, _, _ := winapi.ProcGetWindowLongPtr.Call(w.Hwnd, exStyle)
	step := int32(1)
	if w.rest.Load() {
		style &^= OvThrough
	} else {
		style |= OvThrough
		step = -1
	}
	winapi.ProcSetWindowLongPtr.Call(w.Hwnd, exStyle, style)
	winapi.ProcSetWindowPos.Call(w.Hwnd, 0, 0, 0, 0, 0, 0x0001|0x0002|0x0004|0x0010|0x0020) // NOSIZE|NOMOVE|NOZORDER|NOACTIVATE|FRAMECHANGED
	var at winapi.Point                                                                     // panahnya baru berganti waktu mouse-nya sungguh berpindah
	if r, _, _ := winapi.ProcGetCursorPos.Call(uintptr(unsafe.Pointer(&at))); r != 0 {
		ovPlace.Call(uintptr(at.X+step), uintptr(at.Y))
	}
}

// OnOverlayTouched dipanggil saat orang di PC ini mengetik atau mengklik selagi layar privasi tampil (PrivOwners.touched). Berjalan di thread
// hook atau thread jendela, jadi harus langsung kembali.
var OnOverlayTouched func()

func overlayTouched() {
	if f := OnOverlayTouched; f != nil {
		f()
	}
}

// paint menggambar isi overlay, dan meminta gambar berikutnya bila isinya bergerak (next).
func (w *OverlayWin) paint(hdc uintptr) {
	OvMu.Lock()
	sp := w.Spec
	OvMu.Unlock()
	begin := time.Now()
	if sp.live() {
		if w.scene != sp.Scene {
			w.scene, w.since = sp.Scene, begin
		}
		at := begin.Sub(w.since)
		if sp.Still {
			at = sceneStill
		}
		if w.pix = ovScene(hdc, w.Hwnd, sp, at, begin, w.pix); w.pix != nil {
			if next := sp.next(time.Now(), time.Since(begin)); next > 0 {
				ovTimer.Call(w.Hwnd, ovTick, uintptr(next.Milliseconds()), 0)
			} else {
				ovTimerOff.Call(w.Hwnd, ovTick)
			}
			return
		}
	}
	ovTimerOff.Call(w.Hwnd, ovTick)
	w.scene, w.pix = "", nil
	ovDraw(hdc, w.Hwnd, sp)
}

type ovBitmap struct { // BITMAPINFOHEADER
	Size          uint32
	W, H          int32
	Planes, Bits  uint16
	Comp, ImgSize uint32
	Xppm, Yppm    int32
	Used, Needed  uint32
}

// ovScene menggambar pemandangan sp di tiap monitor, sekitar 480 x 270 titik yang dibesarkan tanpa dihaluskan. pix = penampung gambar
// sebelumnya; yang dikembalikan dipakai lagi. nil = Windows menolaknya, dan isinya digambar diam saja.
func ovScene(hdc, hwnd uintptr, sp OverlaySpec, since time.Duration, now time.Time, pix []uint32) []uint32 {
	var at OvRect
	OvRectOf.Call(hwnd, uintptr(unsafe.Pointer(&at)))
	o := sceneText{Title: sp.Title, Sub: sp.Sub, Day: sceneDay(now, bool(sp.EN)), Now: [3]int{now.Hour(), now.Minute(), now.Second()}, Marks: marksOf(sp)}
	for _, m := range winapi.ListMonitors() {
		if m.W < 1 || m.H < 1 {
			continue
		}
		z, gw, gh := sceneGrid(int(m.W), int(m.H))
		if len(pix) < gw*gh {
			pix = make([]uint32, gw*gh)
		}
		drawScene(pix, sp.Scene, gw, gh, int(since.Milliseconds()), o)
		x, y := m.X-at.L, m.Y-at.T
		if !ovBlit(hdc, OvRect{x, y, x + m.W, y + m.H}, pix, gw, gh, z) {
			return nil
		}
	}
	return pix
}

// ovBlit menaruh gambar p (w x h titik) di rc, tiap titik z x z piksel, mulai dari pojok kiri atasnya.
func ovBlit(hdc uintptr, rc OvRect, p []uint32, w, h, z int) bool {
	bmp := ovBitmap{Size: uint32(unsafe.Sizeof(ovBitmap{})), W: int32(w), H: -int32(h), Planes: 1, Bits: 32} // tinggi minus: baris atas lebih dulu
	saved, _, _ := ovSaveDC.Call(hdc)
	ovClip.Call(hdc, uintptr(rc.L), uintptr(rc.T), uintptr(rc.R), uintptr(rc.B)) // titik terakhirnya bisa melewati tepi monitor
	ovScale.Call(hdc, 3)                                                         // COLORONCOLOR
	r, _, err := ovStretch.Call(hdc, uintptr(rc.L), uintptr(rc.T), uintptr(w*z), uintptr(h*z), 0, 0, uintptr(w), uintptr(h),
		uintptr(unsafe.Pointer(&p[0])), uintptr(unsafe.Pointer(&bmp)), 0, 0x00CC0020) // DIB_RGB_COLORS, SRCCOPY
	ovUndoDC.Call(hdc, saved)
	if int32(r) <= 0 {
		ovSceneLog.Do(func() {
			log.Printf("layar privasi: gambarnya ditolak Windows (%v), diganti warna dan tulisannya saja", err)
		})
		return false
	}
	return true
}

// ovSizes = ukuran tiap monitor.
func ovSizes() (list []image.Point) {
	for _, m := range winapi.ListMonitors() {
		list = append(list, image.Pt(int(m.W), int(m.H)))
	}
	return list
}

// ovFresh menyusun gambar sp di belakang, lalu menampilkannya bila sp masih yang terakhir diminta. always = digambar ulang walau tidak ada yang disusun.
func ovFresh(sp OverlaySpec, always bool) {
	defer common.Guard("layar privasi")
	wanted := func() bool {
		OvMu.Lock()
		defer OvMu.Unlock()
		return OvCur != nil && OvCur.next == sp
	}
	made := frames.build(sp, ovSizes(), wanted)
	OvMu.Lock()
	w := OvCur
	show := w != nil && w.next == sp && (made || always || w.Spec != sp)
	if show {
		w.Spec = sp
	}
	OvMu.Unlock()
	if show {
		winapi.ProcPostMessage.Call(w.Hwnd, OvMsgSpec, 0, 0)
	}
}

// ovDraw menggambar isi overlay yang diam di tiap monitor, supaya teksnya tidak terpotong di perbatasan dua monitor.
func ovDraw(hdc, hwnd uintptr, sp OverlaySpec) {
	var win, at OvRect
	ovClient.Call(hwnd, uintptr(unsafe.Pointer(&win)))
	OvRectOf.Call(hwnd, uintptr(unsafe.Pointer(&at)))
	fill := func(rc OvRect) {
		br, _, _ := ovStock.Call(18) // DC_BRUSH: selalu ada, juga bila objek GDI proses ini habis; tidak dihapus
		ovDcBrush.Call(hdc, colorref(sp.BG))
		ovFill.Call(hdc, uintptr(unsafe.Pointer(&rc)), br)
	}
	own, late := sp.framed(), false
	if !own {
		fill(win)
		if sp.plain() {
			return
		}
	}
	for _, m := range winapi.ListMonitors() {
		x, y := m.X-at.L, m.Y-at.T
		rc := OvRect{x, y, x + m.W, y + m.H}
		if own {
			p, said, wait := frames.get(sp, int(m.W), int(m.H))
			late = late || wait
			drawn := p != nil && ovBlit(hdc, rc, p, int(m.W), int(m.H), 1)
			if drawn && said {
				continue
			}
			if !drawn { // berkasnya masih di jalan, atau gambarnya belum disusun: warna dan tulisannya dulu
				fill(rc)
			}
		}
		ovDrawText(hdc, rc, sp)
	}
	if late {
		go ovFresh(sp, false)
	} else if own {
		frames.shown(sp)
	}
}

func ovDrawText(hdc uintptr, rc OvRect, sp OverlaySpec) {
	H := int(rc.B - rc.T)
	S := min(H, int(rc.R-rc.L)*9/16) // ukuran huruf: di monitor tegak / 5:4 judulnya tidak terlipat menimpa isinya
	face := "Segoe UI"
	if sp.Mono {
		face = "Consolas"
	}
	var old uintptr
	var made []uintptr
	font := func(px int, weight int) {
		f, _, err := ovFont.Call(uintptr(^px+1), 0, 0, 0, uintptr(weight), 0, 0, 0, 1, 0, 0, 5 /* CLEARTYPE */, 0, uintptr(unsafe.Pointer(winapi.Utf16(face))))
		if f != 0 {
			made = append(made, f)
		} else {
			ovFontLog.Do(func() {
				log.Printf("layar privasi: huruf %s %d px tidak bisa dibuat (%v), dipakai huruf bawaan Windows", face, px, err)
			})
			if f, _, _ = ovStock.Call(13); f == 0 { // SYSTEM_FONT, tidak dihapus
				return
			}
		}
		if prev, _, _ := OvSelect.Call(hdc, f); old == 0 {
			old = prev
		}
	}
	ovBkMode.Call(hdc, 1) // TRANSPARENT
	ovTextClr.Call(hdc, colorref(sp.FG))
	flags := uintptr(0x0010 | 0x0800) // DT_WORDBREAK | DT_NOPREFIX
	pad := int32(rc.R-rc.L) / 8
	box := OvRect{rc.L + pad, rc.T + int32(H)/5, rc.R - pad, rc.B - int32(H)/10}
	if !sp.Mono {
		flags |= 0x0001 // DT_CENTER
	}
	font(max(24, S/13), 600)
	titleB := rc.T
	if sp.Title != "" {
		tb := box
		tb.T = rc.T + int32(H)*36/100
		size := tb
		if r, _, _ := ovDrawTxt.Call(hdc, uintptr(unsafe.Pointer(winapi.Utf16(sp.Title))), ^uintptr(0), uintptr(unsafe.Pointer(&size)), flags|0x0400); r != 0 { // DT_CALCRECT
			titleB = size.B
		}
		ovDrawTxt.Call(hdc, uintptr(unsafe.Pointer(winapi.Utf16(sp.Title))), ^uintptr(0), uintptr(unsafe.Pointer(&tb)), flags)
	}
	font(max(14, S/32), 400)
	sb := box
	sb.T = privBodyTop(rc.T, rc.B, titleB, box.B, sp.Mono && sp.Title == "")
	if sp.Mono {
		sb.L = rc.L + pad/2
	}
	if sp.Sub != "" && sb.T < sb.B {
		ovDrawTxt.Call(hdc, uintptr(unsafe.Pointer(winapi.Utf16(sp.Sub))), ^uintptr(0), uintptr(unsafe.Pointer(&sb)), flags)
	}
	if old != 0 {
		OvSelect.Call(hdc, old)
	}
	for _, f := range made {
		OvDelete.Call(f)
	}
}

// OnOverlayKilled dipanggil saat jendela privasi gen tertutup bukan oleh host ini: orang di depan PC memakai pintasan
// darurat (yang diketik pengontrol lewat host ini tidak sampai ke Windows, lihat SentKeys). Berjalan di thread jendela atau
// thread hook, jadi harus langsung kembali.
var OnOverlayKilled func(gen uint64)

func (w *OverlayWin) kill() {
	if w.killed.Swap(true) {
		return
	}
	if f := OnOverlayKilled; f != nil {
		f(w.Gen)
	}
	killOthers(w.Hwnd)
}

// killOthers mengabari jendela privasi FarGrip lain di PC ini (aplikasi dan FarGrip.exe host bisa berjalan bersamaan) bahwa
// pintasan daruratnya ditekan. Tanpa berkas dan tanpa jam: yang terkena hanya layar yang sedang tampil. Jendela yang menerimanya
// mengabari balik sekali, dan itu tidak berpengaruh lagi.
func killOthers(mine uintptr) {
	// Dikumpulkan dulu: jendela yang sudah dikabari bisa hilang di tengah pencarian. Dicari dua kali: layar privasi saling
	// menaikkan diri, dan yang naik melewati titik pencarian tidak ditemukan pada kali pertama.
	list := map[uintptr]bool{}
	for range 2 {
		for h := uintptr(0); ; {
			h, _, _ = transfer.ProcFdFindWindowEx.Call(0, h, uintptr(unsafe.Pointer(winapi.Utf16(ovClass))), 0)
			if h == 0 {
				break
			}
			if h != mine {
				list[h] = true
			}
		}
	}
	for h := range list {
		winapi.ProcPostMessage.Call(h, OvMsgKill, 0, 0)
	}
}

// BeforeOverlayOpen dijalankan sebelum pintasan darurat membuka layarnya (Host.lockFirst): "Kunci setelah sesi" yang masih menunggu
// pengontrol yang putus dikerjakan dulu, supaya desktopnya tidak terlihat.
var BeforeOverlayOpen func()

const ovLockWait = time.Second // orang di depan PC selalu bisa membuka layarnya, juga bila penguncian itu macet

func lockBeforeOpen() {
	f := BeforeOverlayOpen
	if f == nil {
		return
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer common.Guard("kunci sebelum layar privasi dibuka")
		f()
	}()
	select {
	case <-done:
	case <-time.After(ovLockWait):
		log.Printf("layar privasi: PC belum terkunci dalam %v, layarnya tetap dibuka", ovLockWait)
	}
}

// WinScreen = jendela privasi yang sebenarnya. show dan hide dipanggil berurutan oleh PrivOwners.
type WinScreen struct{}

func (s WinScreen) Show(sp OverlaySpec) (gen uint64, guard bool, err error) {
	if gen, guard, err = s.cover(sp); err == nil {
		Monitors.set(sp.Dark)
	}
	return gen, guard, err
}

// Redraw: gambar yang disebut isinya baru sampai.
func (WinScreen) Redraw(sp OverlaySpec) { go ovFresh(sp, true) }

// cover memasang jendelanya, atau mengganti isinya.
func (WinScreen) cover(sp OverlaySpec) (gen uint64, guard bool, err error) {
	if !sp.Valid() {
		return 0, false, ErrPrivSpec
	}
	later := slices.ContainsFunc(ovSizes(), func(at image.Point) bool { _, _, late := frames.get(sp, at.X, at.Y); return late })
	OvMu.Lock()
	w := OvCur
	if w != nil {
		if w.next = sp; !later { // selain itu yang lama tetap menutupi layarnya sampai gambar barunya jadi
			w.Spec = sp
		}
	}
	OvMu.Unlock()
	if w != nil {
		if !w.Closing.Load() {
			// jendela yang sama digambar ulang: desktop tidak pernah terlihat di antara dua preset
			if r, _, _ := winapi.ProcPostMessage.Call(w.Hwnd, OvMsgSpec, 0, 0); r != 0 {
				if later {
					go ovFresh(sp, false)
				}
				return w.Gen, w.Guarded.Load(), nil
			}
		}
		w.Wait() // baru saja ditutup dengan pintasan darurat, atau penutupannya tadi macet
		if w.killed.Load() {
			return 0, false, errPrivStopped
		}
	}
	ovGen++
	w = &OverlayWin{Gen: ovGen, Spec: sp, next: sp, done: make(chan struct{}), gone: make(chan struct{})} // gambarnya menyusul (ovDraw): layarnya ditutup dulu
	res := make(chan error, 1)
	go w.run(res)
	if err := <-res; err != nil {
		return 0, false, err
	}
	return w.Gen, w.Guarded.Load(), nil
}

// Hide menutup overlay yang sedang tampil dan menunggu sampai benar-benar hilang.
func (WinScreen) Hide() {
	OvMu.Lock()
	w := OvCur
	OvMu.Unlock()
	if w != nil {
		w.Closing.Store(true)
		winapi.ProcPostMessage.Call(w.Hwnd, 0x0010, 0, 0) // WM_CLOSE -> DefWindowProc -> DestroyWindow
		w.Wait()
	}
}

func (w *OverlayWin) Wait() {
	select {
	case <-w.done:
	case <-time.After(2 * time.Second):
		log.Printf("layar privasi: jendelanya tidak tertutup dalam 2 detik")
	}
}

// PrivGuardChanged memberlakukan setelan blokir input pada layar privasi yang sedang tampil.
func PrivGuardChanged() {
	OvMu.Lock()
	w := OvCur
	OvMu.Unlock()
	if w != nil {
		winapi.ProcPostMessage.Call(w.Hwnd, ovMsgGuard, 0, 0)
	}
}

func (w *OverlayWin) run(res chan error) {
	winapi.LockThread() // tidak pernah dilepas: bila goroutine ini berakhir, Windows menutup sisa jendela dan hotkey-nya
	defer close(w.done)
	if err := w.create(); err != nil {
		w.forget()
		if w.guard != nil {
			w.guard.Stop()
		}
		if w.Hwnd != 0 {
			winapi.ProcDestroyWindow.Call(w.Hwnd)
		}
		res <- err
		return
	}
	res <- nil
	go holdCover(w.Hwnd, w.gone)
	go w.watchPointer()
	var m winapi.WinMsg
	for {
		r, _, _ := winapi.ProcGetMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			break
		}
		winapi.ProcTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		winapi.ProcDispatchMessage.Call(uintptr(unsafe.Pointer(&m)))
	}
	close(w.gone)
	w.syncPointer(true)
	Monitors.set(false)
	if !w.Closing.Load() {
		w.kill()
	}
	if w.strong {
		HoldAll(false)
	}
	if w.guard != nil { // sebelum forget: jendela berikutnya baru dibuat setelah penjaganya bisa dipakai lagi
		if w.killed.Load() {
			w.guard.Stop()
		} else {
			w.guard.linger(w.kill)
		}
	}
	frames.drop()
	w.forget()
}

func (w *OverlayWin) forget() {
	OvMu.Lock()
	if OvCur == w {
		OvCur = nil
	}
	OvMu.Unlock()
}

// newOverlayWindow membuat jendela berkelas ovClass yang menutup semua monitor, belum tampil.
func newOverlayWindow() (uintptr, error) {
	ovOnce.Do(func() {
		wc := winapi.WndClassEx{Size: uint32(unsafe.Sizeof(winapi.WndClassEx{})), WndProc: syscall.NewCallback(ovWndProc), ClassName: winapi.Utf16(ovClass)}
		if r, _, e := winapi.ProcRegisterClassEx.Call(uintptr(unsafe.Pointer(&wc))); r == 0 {
			ovClsErr = e
		}
	})
	if ovClsErr != nil {
		return 0, ovClsErr
	}
	vs := VirtualScreen()
	hwnd, _, e := winapi.ProcCreateWindowEx.Call(ovExStyle, uintptr(unsafe.Pointer(winapi.Utf16(ovClass))), 0, 0x80000000, /* WS_POPUP */
		uintptr(vs.L), uintptr(vs.T), uintptr(vs.R-vs.L), uintptr(vs.B-vs.T), 0, 0, 0, 0)
	if hwnd == 0 {
		return 0, e
	}
	// FarGrip lain di PC ini bisa berjalan dengan hak yang berbeda; tanpa ini Windows membuang kabarnya
	if r, _, e := ovMsgAllow.Call(hwnd, OvMsgKill, 1, 0); r == 0 { // MSGFLT_ALLOW
		log.Printf("layar privasi: kabar dari FarGrip lain bisa tertahan: %v", e)
	}
	return hwnd, nil
}

// create membuat jendelanya dan baru menampilkannya setelah pasti: tidak ikut tertangkap, dan bisa dimatikan dari PC ini.
func (w *OverlayWin) create() error {
	build := windows.RtlGetVersion().BuildNumber
	if err := PrivCaptureErr(build, true, WdaExcludeFromCapture); err != nil { // Windows terlalu lama
		return err
	}
	hwnd, err := newOverlayWindow()
	if err != nil {
		return fmt.Errorf("jendelanya tidak bisa dibuat: %w", err)
	}
	OvMu.Lock()
	w.Hwnd = hwnd
	OvCur = w
	OvMu.Unlock()
	if r, _, e := ovLayered.Call(hwnd, 0, 255, 0x2); r == 0 { // LWA_ALPHA, tidak tembus pandang
		return fmt.Errorf("jendelanya tidak bisa dibuat: %w", e)
	}
	set, _, _ := OvAffin.Call(hwnd, WdaExcludeFromCapture)
	var affinity uint32
	OvAffinOf.Call(hwnd, uintptr(unsafe.Pointer(&affinity)))
	if err := PrivCaptureErr(build, set != 0, affinity); err != nil {
		return err
	}
	hk, _, _ := OvHotkey.Call(hwnd, 1, 0x4000|0x0001|0x0002|0x0004, 0x7B) // Ctrl+Alt+Shift+F12, tanpa pengulangan
	w.Hotkey = hk != 0
	ovSession.Call(hwnd, 0) // NOTIFY_FOR_THIS_SESSION; dilepas Windows bersama jendelanya
	w.locked.Store(config.SessionLocked(agent.OwnSession()))
	w.syncGuard()
	if err := privEscapeErr(w.Hotkey, w.guard != nil); err != nil {
		return err
	}
	ovTimer.Call(hwnd, ovWatch, 250, 0)
	winapi.ProcShowWindow.Call(hwnd, 4)                                               // SW_SHOWNOACTIVATE
	winapi.ProcSetWindowPos.Call(hwnd, ^uintptr(0), 0, 0, 0, 0, 0x0001|0x0002|0x0010) // HWND_TOPMOST, NOSIZE|NOMOVE|NOACTIVATE
	ovInvalid.Call(hwnd, 0, 1)
	winapi.ProcUpdateWindow.Call(hwnd) // digambar sekarang, sebelum pengontrol diberi tahu
	w.syncPointer(false)
	return nil
}

// InputHeld: keyboard dan mouse fisik PC ini sungguh ditelan sekarang. Tidak bila pemblokirannya dimatikan atau tidak terpasang, dan tidak
// selama jendela Administrator ada di depan: di sana hook program biasa tidak dipanggil (privguard_windows.go), kecuali layanan FarGrip yang
// menahannya (HoldAll).
func InputHeld() bool {
	OvMu.Lock()
	w := OvCur
	OvMu.Unlock()
	if w == nil || !w.Guarded.Load() || w.locked.Load() {
		return false
	}
	_, free := agent.ForegroundBlocked()
	return !free || HeldAll.Load()
}

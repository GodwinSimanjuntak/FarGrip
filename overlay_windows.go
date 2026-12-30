package main

// Jendela mode privasi: satu jendela di atas semua monitor PC ini, dikecualikan dari tangkapan layar
// (WDA_EXCLUDEFROMCAPTURE) dan tembus klik, sehingga orang di depan PC melihat overlay sedangkan yang meremote tetap
// melihat dan mengendalikan desktop asli. Pada "Matikan layar" monitornya ikut dimatikan selama jendela ini tampil (monoff.go).
// Gagal tertutup: kalau Windows tidak bisa mengecualikan jendela dari tangkapan, overlay TIDAK ditampilkan.
// Siapa yang menyalakan dan kapan ditutup: privOwners di privacy.go.

import (
	"fmt"
	"log"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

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

var (
	ovUser32   = windows.NewLazySystemDLL("user32.dll")
	ovGdi32    = windows.NewLazySystemDLL("gdi32.dll")
	ovBegin    = ovUser32.NewProc("BeginPaint")
	ovEnd      = ovUser32.NewProc("EndPaint")
	ovFill     = ovUser32.NewProc("FillRect")
	ovDrawTxt  = ovUser32.NewProc("DrawTextW")
	ovClient   = ovUser32.NewProc("GetClientRect")
	ovAffin    = ovUser32.NewProc("SetWindowDisplayAffinity")
	ovAffinOf  = ovUser32.NewProc("GetWindowDisplayAffinity")
	ovLayered  = ovUser32.NewProc("SetLayeredWindowAttributes")
	ovRectOf   = ovUser32.NewProc("GetWindowRect")
	ovNear     = ovUser32.NewProc("GetWindow")
	ovTimer    = ovUser32.NewProc("SetTimer")
	ovTimerOff = ovUser32.NewProc("KillTimer")
	ovCursor   = ovUser32.NewProc("SetCursor")
	ovPlace    = ovUser32.NewProc("SetCursorPos")
	ovHotkey   = ovUser32.NewProc("RegisterHotKey")
	ovInvalid  = ovUser32.NewProc("InvalidateRect")
	ovMouse    = ovUser32.NewProc("mouse_event")
	ovMsgAllow = ovUser32.NewProc("ChangeWindowMessageFilterEx")
	ovStock    = ovGdi32.NewProc("GetStockObject")
	ovDcBrush  = ovGdi32.NewProc("SetDCBrushColor")
	ovFont     = ovGdi32.NewProc("CreateFontW")
	ovSelect   = ovGdi32.NewProc("SelectObject")
	ovDelete   = ovGdi32.NewProc("DeleteObject")
	ovTextClr  = ovGdi32.NewProc("SetTextColor")
	ovBkMode   = ovGdi32.NewProc("SetBkMode")
	ovSaveDC   = ovGdi32.NewProc("SaveDC")
	ovUndoDC   = ovGdi32.NewProc("RestoreDC")
	ovClip     = ovGdi32.NewProc("IntersectClipRect")
	ovStretch  = ovGdi32.NewProc("StretchDIBits")
	ovScale    = ovGdi32.NewProc("SetStretchBltMode")

	ovFontLog, ovSceneLog sync.Once // yang tidak bisa digambar dicatat sekali: layarnya digambar berkali-kali
)

type ovRect struct{ L, T, R, B int32 }
type ovPaint struct {
	HDC     uintptr
	Erase   int32
	Paint   ovRect
	Restore int32
	IncUpd  int32
	Rsv     [32]byte
}

type overlayWin struct {
	gen     uint64
	hwnd    uintptr
	spec    overlaySpec // dijaga ovMu
	closing atomic.Bool // ditutup host ini, bukan pintasan darurat
	guarded atomic.Bool // input fisik sedang diblokir
	killed  atomic.Bool // pintasan darurat sudah dikabarkan, lihat kill
	rest    atomic.Bool // tidak ada lagi sesi di baliknya, lihat winScreen.left
	done    chan struct{}

	// hanya disentuh thread jendela
	hotkey bool
	guard  *inputGuard
	scene  string    // pemandangan yang sedang tampil; "" = warna dan tulisan saja
	since  time.Time // sejak kapan
	pix    []uint32
}

var (
	ovMu     sync.Mutex
	ovCur    *overlayWin
	ovGen    uint64 // hanya disentuh show, yang dipanggil berurutan oleh privOwners
	ovOnce   sync.Once
	ovClsErr error
)

const (
	ovClass = "FarGripPrivacyOverlay"
	// TOPMOST | TOOLWINDOW | NOACTIVATE, lalu LAYERED | TRANSPARENT: klik, scroll, dan WindowFromPoint menembusnya
	ovExStyle = 0x00000008 | 0x00000080 | 0x08000000 | 0x00080000 | 0x00000020

	ovMsgSpec  = 0x8001 // WM_APP+1: isi overlay berganti
	ovMsgKill  = 0x8002 // WM_APP+2: pintasan darurat, dilihat penjaga input atau FarGrip lain di PC ini (killOthers); jangan diganti
	ovMsgGuard = 0x8003 // WM_APP+3: setelan blokir input berganti
	ovMsgRest  = 0x8004 // WM_APP+4: rest berganti
	ovThrough  = 0x20   // WS_EX_TRANSPARENT: tembus klik

	ovWatch = 1 // WM_TIMER: jendelanya masih menutup semua monitor dan masih paling atas?
	ovTick  = 2 // WM_TIMER: gambar berikutnya dari pemandangan yang bergerak
)

func ovWndProc(hwnd, msg, wp, lp uintptr) uintptr {
	ovMu.Lock()
	w := ovCur
	ovMu.Unlock()
	if w == nil || w.hwnd != hwnd { // belum / tidak lagi dipakai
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
		if w != nil && !w.closing.Load() {
			return 0
		}
	case 0x0113: // WM_TIMER
		switch {
		case w == nil:
		case wp == ovTick:
			ovInvalid.Call(hwnd, 0, 0)
		default:
			w.fit()
			w.raise()
		}
		return 0
	case 0x007E: // WM_DISPLAYCHANGE: monitor ditambah / dilepas, resolusi berganti
		if w != nil {
			w.fit()
			ovInvalid.Call(hwnd, 0, 1)
			monitors.again() // monitornya bisa bangun oleh sinyal yang berganti
		}
		return 0
	case ovMsgSpec:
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
	case 0x0021: // WM_MOUSEACTIVATE
		return 3 // MA_NOACTIVATE
	case 0x0020: // WM_SETCURSOR: hanya selama rest, karena selain itu jendelanya tembus klik
		ovCursor.Call(0)
		return 1
	case 0x0246, 0x0201, 0x0204, 0x0207, 0x020B, 0x020A, 0x020E: // WM_POINTERDOWN, dan mouseTouch: yang tidak lewat hook, mis. layar sentuh
		overlayTouched()
		return 0
	case 0x0312, ovMsgKill: // WM_HOTKEY
		if w != nil {
			w.kill() // juga bila host ini sedang menutupnya: pengontrol bisa menyalakannya lagi sesaat kemudian
			lockBeforeOpen()
		}
		procDestroyWindow.Call(hwnd)
		return 0
	case 0x0002: // WM_DESTROY
		procPostQuitMessage.Call(0)
		return 0
	}
	r, _, _ := procDefWindowProc.Call(hwnd, msg, wp, lp)
	return r
}

func virtualScreen() ovRect {
	x, y := int32(sysMetric(76)), int32(sysMetric(77)) // SM_XVIRTUALSCREEN, SM_YVIRTUALSCREEN
	return ovRect{x, y, x + int32(sysMetric(78)), y + int32(sysMetric(79))}
}

// fit menyesuaikan jendela dengan monitor yang ada sekarang.
func (w *overlayWin) fit() {
	var now ovRect
	ovRectOf.Call(w.hwnd, uintptr(unsafe.Pointer(&now)))
	want := virtualScreen()
	if now == want || want.R <= want.L || want.B <= want.T { // kosong: semua monitor sedang dilepas
		return
	}
	procSetWindowPos.Call(w.hwnd, ^uintptr(0), uintptr(want.L), uintptr(want.T), uintptr(want.R-want.L), uintptr(want.B-want.T), 0x0010) // HWND_TOPMOST, NOACTIVATE
	ovInvalid.Call(w.hwnd, 0, 1)
}

// raise mengembalikan overlay ke paling atas bila ada jendela lain yang tampil di atasnya (menu, jendela always-on-top).
// Menu Start dan notifikasi Windows berada di lapisan yang tidak bisa dilampaui.
func (w *overlayWin) raise() {
	h := w.hwnd
	for range 64 { // sebanyak itu jendela tersembunyi di atasnya: dinaikkan saja, tanpa mencari yang tampil
		if h, _, _ = ovNear.Call(h, 3); h == 0 { // GW_HWNDPREV: jendela tepat di atasnya
			return
		}
		if v, _, _ := procIsWindowVisible.Call(h); v != 0 {
			break
		}
	}
	procSetWindowPos.Call(w.hwnd, ^uintptr(0), 0, 0, 0, 0, 0x0001|0x0002|0x0010) // HWND_TOPMOST, NOSIZE|NOMOVE|NOACTIVATE
}

// syncGuard memasang penjaga input, atau mengganti caranya menurut Pengaturan. Bila blokir input dimatikan, penjaga tetap
// mengawasi pintasan darurat: hotkey Windows sendiri tidak cukup, karena Ctrl, Alt, dan Shift yang ditahan orang di depan
// PC bisa "dilepas" dengan input suntikan dari pengontrol.
func (w *overlayWin) syncGuard() {
	watch := privNoGuard.Load()
	if w.guard != nil {
		w.guard.st.watch.Store(watch)
	} else {
		hwnd := w.hwnd
		g, err := startInputGuard(watch, func() {
			w.kill() // dicatat sekarang: pesan di bawah ini hilang bila pengontrol baru saja menutup jendelanya
			procPostMessage.Call(hwnd, ovMsgKill, 0, 0)
		})
		if err != nil {
			log.Printf("layar privasi: penjaga keyboard dan mouse PC ini tidak bisa dipasang: %v", err)
		}
		w.guard = g
	}
	w.guarded.Store(w.guard != nil && !watch)
}

// left: semua sesinya sudah selesai dan layarnya tetap menyala. Klik dan sentuhan berhenti di jendelanya, tidak lagi menembus ke desktop
// yang tertutup, dan panah mouse-nya hilang.
func (winScreen) left(on bool) {
	ovMu.Lock()
	w := ovCur
	ovMu.Unlock()
	if w != nil && w.rest.Swap(on) != on {
		procPostMessage.Call(w.hwnd, ovMsgRest, 0, 0)
	}
}

func (w *overlayWin) syncRest() {
	const exStyle = ^uintptr(19) // GWL_EXSTYLE (-20)
	style, _, _ := procGetWindowLongPtr.Call(w.hwnd, exStyle)
	step := int32(1)
	if w.rest.Load() {
		style &^= ovThrough
	} else {
		style |= ovThrough
		step = -1
	}
	procSetWindowLongPtr.Call(w.hwnd, exStyle, style)
	procSetWindowPos.Call(w.hwnd, 0, 0, 0, 0, 0, 0x0001|0x0002|0x0004|0x0010|0x0020) // NOSIZE|NOMOVE|NOZORDER|NOACTIVATE|FRAMECHANGED
	var at point                                                                     // panahnya baru berganti waktu mouse-nya sungguh berpindah
	if r, _, _ := procGetCursorPos.Call(uintptr(unsafe.Pointer(&at))); r != 0 {
		ovPlace.Call(uintptr(at.X+step), uintptr(at.Y))
	}
}

// onOverlayTouched dipanggil saat orang di PC ini mengetik atau mengklik selagi layar privasi tampil (privOwners.touched). Berjalan di thread
// hook atau thread jendela, jadi harus langsung kembali.
var onOverlayTouched func()

func overlayTouched() {
	if f := onOverlayTouched; f != nil {
		f()
	}
}

// paint menggambar isi overlay, dan meminta gambar berikutnya bila isinya bergerak (next).
func (w *overlayWin) paint(hdc uintptr) {
	ovMu.Lock()
	sp := w.spec
	ovMu.Unlock()
	begin := time.Now()
	if sp.live() {
		if w.scene != sp.Scene {
			w.scene, w.since = sp.Scene, begin
		}
		at := begin.Sub(w.since)
		if sp.Still {
			at = sceneStill
		}
		if w.pix = ovScene(hdc, w.hwnd, sp, at, begin, w.pix); w.pix != nil {
			if next := sp.next(time.Now(), time.Since(begin)); next > 0 {
				ovTimer.Call(w.hwnd, ovTick, uintptr(next.Milliseconds()), 0)
			} else {
				ovTimerOff.Call(w.hwnd, ovTick)
			}
			return
		}
	}
	ovTimerOff.Call(w.hwnd, ovTick)
	w.scene, w.pix = "", nil
	ovDraw(hdc, w.hwnd, sp)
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
func ovScene(hdc, hwnd uintptr, sp overlaySpec, since time.Duration, now time.Time, pix []uint32) []uint32 {
	var at ovRect
	ovRectOf.Call(hwnd, uintptr(unsafe.Pointer(&at)))
	o := sceneText{Title: sp.Title, Sub: sp.Sub, Day: sceneDay(now, bool(sp.EN)), Now: [3]int{now.Hour(), now.Minute(), now.Second()}}
	for _, m := range listMonitors() {
		if m.W < 1 || m.H < 1 {
			continue
		}
		z, gw, gh := sceneGrid(int(m.W), int(m.H))
		if len(pix) < gw*gh {
			pix = make([]uint32, gw*gh)
		}
		drawScene(pix, sp.Scene, gw, gh, int(since.Milliseconds()), o)
		bmp := ovBitmap{Size: uint32(unsafe.Sizeof(ovBitmap{})), W: int32(gw), H: -int32(gh), Planes: 1, Bits: 32} // tinggi minus: baris atas lebih dulu
		x, y := m.X-at.L, m.Y-at.T
		saved, _, _ := ovSaveDC.Call(hdc)
		ovClip.Call(hdc, uintptr(x), uintptr(y), uintptr(x+m.W), uintptr(y+m.H)) // titik terakhirnya bisa melewati tepi monitor
		ovScale.Call(hdc, 3)                                                     // COLORONCOLOR
		r, _, err := ovStretch.Call(hdc, uintptr(x), uintptr(y), uintptr(gw*z), uintptr(gh*z), 0, 0, uintptr(gw), uintptr(gh),
			uintptr(unsafe.Pointer(&pix[0])), uintptr(unsafe.Pointer(&bmp)), 0, 0x00CC0020) // DIB_RGB_COLORS, SRCCOPY
		ovUndoDC.Call(hdc, saved)
		if int32(r) <= 0 {
			ovSceneLog.Do(func() { log.Printf("layar privasi: pemandangannya tidak bisa digambar (%v), diganti yang diam", err) })
			return nil
		}
	}
	return pix
}

// ovDraw menggambar isi overlay yang diam di tiap monitor, supaya teksnya tidak terpotong di perbatasan dua monitor.
func ovDraw(hdc, hwnd uintptr, sp overlaySpec) {
	var rc, at ovRect
	ovClient.Call(hwnd, uintptr(unsafe.Pointer(&rc)))
	ovRectOf.Call(hwnd, uintptr(unsafe.Pointer(&at)))
	br, _, _ := ovStock.Call(18) // DC_BRUSH: selalu ada, juga bila objek GDI proses ini habis; tidak dihapus
	ovDcBrush.Call(hdc, colorref(sp.BG))
	ovFill.Call(hdc, uintptr(unsafe.Pointer(&rc)), br)
	if sp.plain() {
		return
	}
	for _, m := range listMonitors() {
		x, y := m.X-at.L, m.Y-at.T
		ovDrawText(hdc, ovRect{x, y, x + m.W, y + m.H}, sp)
	}
}

func ovDrawText(hdc uintptr, rc ovRect, sp overlaySpec) {
	H := int(rc.B - rc.T)
	S := min(H, int(rc.R-rc.L)*9/16) // ukuran huruf: di monitor tegak / 5:4 judulnya tidak terlipat menimpa isinya
	face := "Segoe UI"
	if sp.Mono {
		face = "Consolas"
	}
	var old uintptr
	var made []uintptr
	font := func(px int, weight int) {
		f, _, err := ovFont.Call(uintptr(^px+1), 0, 0, 0, uintptr(weight), 0, 0, 0, 1, 0, 0, 5 /* CLEARTYPE */, 0, uintptr(unsafe.Pointer(utf16(face))))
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
		if prev, _, _ := ovSelect.Call(hdc, f); old == 0 {
			old = prev
		}
	}
	ovBkMode.Call(hdc, 1) // TRANSPARENT
	ovTextClr.Call(hdc, colorref(sp.FG))
	flags := uintptr(0x0010 | 0x0800) // DT_WORDBREAK | DT_NOPREFIX
	pad := int32(rc.R-rc.L) / 8
	box := ovRect{rc.L + pad, rc.T + int32(H)/5, rc.R - pad, rc.B - int32(H)/10}
	if !sp.Mono {
		flags |= 0x0001 // DT_CENTER
	}
	font(max(24, S/13), 600)
	titleB := rc.T
	if sp.Title != "" {
		tb := box
		tb.T = rc.T + int32(H)*36/100
		size := tb
		if r, _, _ := ovDrawTxt.Call(hdc, uintptr(unsafe.Pointer(utf16(sp.Title))), ^uintptr(0), uintptr(unsafe.Pointer(&size)), flags|0x0400); r != 0 { // DT_CALCRECT
			titleB = size.B
		}
		ovDrawTxt.Call(hdc, uintptr(unsafe.Pointer(utf16(sp.Title))), ^uintptr(0), uintptr(unsafe.Pointer(&tb)), flags)
	}
	font(max(14, S/32), 400)
	sb := box
	sb.T = privBodyTop(rc.T, rc.B, titleB, box.B, sp.Mono && sp.Title == "")
	if sp.Mono {
		sb.L = rc.L + pad/2
	}
	if sp.Sub != "" && sb.T < sb.B {
		ovDrawTxt.Call(hdc, uintptr(unsafe.Pointer(utf16(sp.Sub))), ^uintptr(0), uintptr(unsafe.Pointer(&sb)), flags)
	}
	if old != 0 {
		ovSelect.Call(hdc, old)
	}
	for _, f := range made {
		ovDelete.Call(f)
	}
}

// onOverlayKilled dipanggil saat jendela privasi gen tertutup bukan oleh host ini: orang di depan PC memakai pintasan
// darurat (yang diketik pengontrol lewat host ini tidak sampai ke Windows, lihat sentKeys). Berjalan di thread jendela atau
// thread hook, jadi harus langsung kembali.
var onOverlayKilled func(gen uint64)

func (w *overlayWin) kill() {
	if w.killed.Swap(true) {
		return
	}
	if f := onOverlayKilled; f != nil {
		f(w.gen)
	}
	killOthers(w.hwnd)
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
			h, _, _ = procFdFindWindowEx.Call(0, h, uintptr(unsafe.Pointer(utf16(ovClass))), 0)
			if h == 0 {
				break
			}
			if h != mine {
				list[h] = true
			}
		}
	}
	for h := range list {
		procPostMessage.Call(h, ovMsgKill, 0, 0)
	}
}

// beforeOverlayOpen dijalankan sebelum pintasan darurat membuka layarnya (Host.lockFirst): "Kunci setelah sesi" yang masih menunggu
// pengontrol yang putus dikerjakan dulu, supaya desktopnya tidak terlihat.
var beforeOverlayOpen func()

const ovLockWait = time.Second // orang di depan PC selalu bisa membuka layarnya, juga bila penguncian itu macet

func lockBeforeOpen() {
	f := beforeOverlayOpen
	if f == nil {
		return
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer guard("kunci sebelum layar privasi dibuka")
		f()
	}()
	select {
	case <-done:
	case <-time.After(ovLockWait):
		log.Printf("layar privasi: PC belum terkunci dalam %v, layarnya tetap dibuka", ovLockWait)
	}
}

// winScreen = jendela privasi yang sebenarnya. show dan hide dipanggil berurutan oleh privOwners.
type winScreen struct{}

func (s winScreen) show(sp overlaySpec) (gen uint64, guard bool, err error) {
	if gen, guard, err = s.cover(sp); err == nil {
		monitors.set(sp.Dark)
	}
	return gen, guard, err
}

// cover memasang jendelanya, atau mengganti isinya.
func (winScreen) cover(sp overlaySpec) (gen uint64, guard bool, err error) {
	if !sp.valid() {
		return 0, false, errPrivSpec
	}
	ovMu.Lock()
	w := ovCur
	if w != nil {
		w.spec = sp
	}
	ovMu.Unlock()
	if w != nil {
		if !w.closing.Load() {
			// jendela yang sama digambar ulang: desktop tidak pernah terlihat di antara dua preset
			if r, _, _ := procPostMessage.Call(w.hwnd, ovMsgSpec, 0, 0); r != 0 {
				return w.gen, w.guarded.Load(), nil
			}
		}
		w.wait() // baru saja ditutup dengan pintasan darurat, atau penutupannya tadi macet
		if w.killed.Load() {
			return 0, false, errPrivStopped
		}
	}
	ovGen++
	w = &overlayWin{gen: ovGen, spec: sp, done: make(chan struct{})}
	res := make(chan error, 1)
	go w.run(res)
	if err := <-res; err != nil {
		return 0, false, err
	}
	return w.gen, w.guarded.Load(), nil
}

// hide menutup overlay yang sedang tampil dan menunggu sampai benar-benar hilang.
func (winScreen) hide() {
	ovMu.Lock()
	w := ovCur
	ovMu.Unlock()
	if w != nil {
		w.closing.Store(true)
		procPostMessage.Call(w.hwnd, 0x0010, 0, 0) // WM_CLOSE -> DefWindowProc -> DestroyWindow
		w.wait()
	}
}

func (w *overlayWin) wait() {
	select {
	case <-w.done:
	case <-time.After(2 * time.Second):
		log.Printf("layar privasi: jendelanya tidak tertutup dalam 2 detik")
	}
}

// privGuardChanged memberlakukan setelan blokir input pada layar privasi yang sedang tampil.
func privGuardChanged() {
	ovMu.Lock()
	w := ovCur
	ovMu.Unlock()
	if w != nil {
		procPostMessage.Call(w.hwnd, ovMsgGuard, 0, 0)
	}
}

func (w *overlayWin) run(res chan error) {
	lockThread() // tidak pernah dilepas: bila goroutine ini berakhir, Windows menutup sisa jendela dan hotkey-nya
	defer close(w.done)
	if err := w.create(); err != nil {
		w.forget()
		if w.guard != nil {
			w.guard.stop()
		}
		if w.hwnd != 0 {
			procDestroyWindow.Call(w.hwnd)
		}
		res <- err
		return
	}
	res <- nil
	var m winMsg
	for {
		r, _, _ := procGetMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			break
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		procDispatchMessage.Call(uintptr(unsafe.Pointer(&m)))
	}
	monitors.set(false)
	if !w.closing.Load() {
		w.kill()
	}
	if w.guard != nil { // sebelum forget: jendela berikutnya baru dibuat setelah penjaganya bisa dipakai lagi
		if w.killed.Load() {
			w.guard.stop()
		} else {
			w.guard.linger(w.kill)
		}
	}
	w.forget()
}

func (w *overlayWin) forget() {
	ovMu.Lock()
	if ovCur == w {
		ovCur = nil
	}
	ovMu.Unlock()
}

// newOverlayWindow membuat jendela berkelas ovClass yang menutup semua monitor, belum tampil.
func newOverlayWindow() (uintptr, error) {
	ovOnce.Do(func() {
		wc := wndClassEx{Size: uint32(unsafe.Sizeof(wndClassEx{})), WndProc: syscall.NewCallback(ovWndProc), ClassName: utf16(ovClass)}
		if r, _, e := procRegisterClassEx.Call(uintptr(unsafe.Pointer(&wc))); r == 0 {
			ovClsErr = e
		}
	})
	if ovClsErr != nil {
		return 0, ovClsErr
	}
	vs := virtualScreen()
	hwnd, _, e := procCreateWindowEx.Call(ovExStyle, uintptr(unsafe.Pointer(utf16(ovClass))), 0, 0x80000000, /* WS_POPUP */
		uintptr(vs.L), uintptr(vs.T), uintptr(vs.R-vs.L), uintptr(vs.B-vs.T), 0, 0, 0, 0)
	if hwnd == 0 {
		return 0, e
	}
	// FarGrip lain di PC ini bisa berjalan dengan hak yang berbeda; tanpa ini Windows membuang kabarnya
	if r, _, e := ovMsgAllow.Call(hwnd, ovMsgKill, 1, 0); r == 0 { // MSGFLT_ALLOW
		log.Printf("layar privasi: kabar dari FarGrip lain bisa tertahan: %v", e)
	}
	return hwnd, nil
}

// create membuat jendelanya dan baru menampilkannya setelah pasti: tidak ikut tertangkap, dan bisa dimatikan dari PC ini.
func (w *overlayWin) create() error {
	build := windows.RtlGetVersion().BuildNumber
	if err := privCaptureErr(build, true, wdaExcludeFromCapture); err != nil { // Windows terlalu lama
		return err
	}
	hwnd, err := newOverlayWindow()
	if err != nil {
		return fmt.Errorf("jendelanya tidak bisa dibuat: %w", err)
	}
	ovMu.Lock()
	w.hwnd = hwnd
	ovCur = w
	ovMu.Unlock()
	if r, _, e := ovLayered.Call(hwnd, 0, 255, 0x2); r == 0 { // LWA_ALPHA, tidak tembus pandang
		return fmt.Errorf("jendelanya tidak bisa dibuat: %w", e)
	}
	set, _, _ := ovAffin.Call(hwnd, wdaExcludeFromCapture)
	var affinity uint32
	ovAffinOf.Call(hwnd, uintptr(unsafe.Pointer(&affinity)))
	if err := privCaptureErr(build, set != 0, affinity); err != nil {
		return err
	}
	hk, _, _ := ovHotkey.Call(hwnd, 1, 0x4000|0x0001|0x0002|0x0004, 0x7B) // Ctrl+Alt+Shift+F12, tanpa pengulangan
	w.hotkey = hk != 0
	w.syncGuard()
	if err := privEscapeErr(w.hotkey, w.guard != nil); err != nil {
		return err
	}
	ovTimer.Call(hwnd, ovWatch, 250, 0)
	procShowWindow.Call(hwnd, 4)                                               // SW_SHOWNOACTIVATE
	procSetWindowPos.Call(hwnd, ^uintptr(0), 0, 0, 0, 0, 0x0001|0x0002|0x0010) // HWND_TOPMOST, NOSIZE|NOMOVE|NOACTIVATE
	ovInvalid.Call(hwnd, 0, 1)
	procUpdateWindow.Call(hwnd) // digambar sekarang, sebelum pengontrol diberi tahu
	return nil
}

// inputHeld: keyboard dan mouse fisik PC ini sungguh ditelan sekarang. Tidak bila pemblokirannya dimatikan atau tidak terpasang, dan tidak
// selama jendela Administrator ada di depan: di sana hook program biasa tidak dipanggil (privguard_windows.go).
func inputHeld() bool {
	ovMu.Lock()
	w := ovCur
	ovMu.Unlock()
	if w == nil || !w.guarded.Load() {
		return false
	}
	_, free := foregroundBlocked()
	return !free
}

func lockThread() { runtime.LockOSThread() }

func sysMetric(i int) int {
	r, _, _ := procGetSystemMetrics.Call(uintptr(i))
	return int(int32(r))
}

// monitorPower menyalakan (-1) atau mematikan (2) semua monitor. Perintahnya diberikan ke jendela sendiri, bukan disiarkan: tiap
// jendela yang menerima siarannya menjalankannya sendiri, dan yang sedang macet baru sesudah ia jalan lagi, di depan orang yang
// sudah memakai PC-nya. Var karena tes mencatatnya.
var monitorPower = func(v uintptr) {
	runtime.LockOSThread() // jendela hanya bisa dihapus oleh thread pembuatnya
	defer runtime.UnlockOSThread()
	const scMonitorPower = 0xF170 // SC_MONITORPOWER
	hwnd, _, err := procCreateWindowEx.Call(0x00000080 /* TOOLWINDOW */, uintptr(unsafe.Pointer(utf16("STATIC"))), 0, 0x80000000 /* WS_POPUP */, 0, 0, 0, 0, 0, 0, 0, 0)
	if hwnd == 0 {
		log.Printf("daya: monitor tidak bisa disuruh nyala / mati: %v", err)
		return
	}
	defer procDestroyWindow.Call(hwnd)
	procDefWindowProc.Call(hwnd, 0x0112, scMonitorPower, v) // WM_SYSCOMMAND
}

// wakeDisplay membangunkan monitor yang mati karena hemat daya saat sesi remote dimulai, supaya tangkapan layar tidak
// kosong.
func wakeDisplay() {
	monitorPower(^uintptr(0))        // nyala. 2 (mati) hanya untuk perintah Sleep (screenSleep): lihat norm di privacy.go
	ovMouse.Call(0x0001, 1, 0, 0, 0) // gerakkan mouse 1 piksel lalu kembalikan
	ovMouse.Call(0x0001, ^uintptr(0), 0, 0, 0)
}

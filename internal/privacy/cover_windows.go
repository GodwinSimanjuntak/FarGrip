package privacy

// Lapisan di atas layar privasi. Menu Start, taskbar yang terbuka bersamanya, pratinjau jendelanya, notifikasi, dan Alt+Tab digambar Windows di
// lapisan yang tidak bisa dilampaui jendela biasa, juga yang "selalu di atas", jadi semuanya tampil di atas layar privasi. Jendela milik
// proses ber-UIAccess ada di lapisan yang lebih tinggi lagi. Token seperti itu hanya bisa dibuat SYSTEM, dan layanan FarGrip memberikannya ke
// agennya (runInSession). Jadi selama layar privasi tampil agen memasang satu jendela lagi di sana, yang isinya cermin langsung jendela
// aplikasinya (thumbnail DWM): gambarnya tetap dibuat aplikasi, dan tidak ada yang dikirim ke mana pun.
//
// Tanpa layanan layar privasinya tetap tampil, tetapi jendela-jendela tadi bisa muncul di atasnya. Selama Windows terkunci lapisannya
// disembunyikan, supaya layar kuncinya terlihat. Aplikasi yang mati atau macet tidak meninggalkannya: di baliknya orang di depan PC tidak
// bisa melihat apa pun, juga Task Manager.

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"fargrip/internal/agent"
	"fargrip/internal/common"
	"fargrip/internal/config"
	"fargrip/internal/install"
	"fargrip/internal/winapi"

	"golang.org/x/sys/windows"
)

const (
	cvClass = "FarGripCover"
	cvEnd   = 0x8001 // WM_APP+1: pemintanya pergi

	coverBeat  = 2 * time.Second  // selang aplikasi mengabari bahwa ia masih hidup
	coverDeaf  = 10 * time.Second // tanpa kabar selama ini aplikasinya dianggap macet
	coverAgain = time.Second      // jeda sebelum diminta lagi, mis. agennya dimulai ulang
	coverNever = time.Minute      // jeda sesudah ditolak
)

var (
	cvDwm    = windows.NewLazySystemDLL("dwmapi.dll")
	cvThumb  = cvDwm.NewProc("DwmRegisterThumbnail")
	cvThumbA = cvDwm.NewProc("DwmUpdateThumbnailProperties")
	cvThumbX = cvDwm.NewProc("DwmUnregisterThumbnail")
	cvIs     = winapi.OvUser32.NewProc("IsWindow")
	cvOwner  = winapi.OvUser32.NewProc("GetWindowThreadProcessId")
	cvClsOf  = winapi.OvUser32.NewProc("GetClassNameW")

	cvOnce   sync.Once
	cvClsErr error
	covers   sync.Map // hwnd → *coverWin

	errCoverSource = errors.New("bukan jendela layar privasi peminta itu")
	errCoverAccess = errors.New("agen ini tidak punya UIAccess")
)

func classOf(hwnd uintptr) string {
	var b [64]uint16
	cvClsOf.Call(hwnd, uintptr(unsafe.Pointer(&b[0])), uintptr(len(b)))
	return windows.UTF16ToString(b[:])
}

// uiAccess: token proses ini boleh memakai lapisan di atas menu Start. Var karena tes tidak punya token seperti itu.
var uiAccess = func() bool {
	var on, n uint32
	err := windows.GetTokenInformation(windows.GetCurrentProcessToken(), windows.TokenUIAccess, (*byte)(unsafe.Pointer(&on)), 4, &n)
	return err == nil && on != 0
}

// ---------- agen ----------

type coverWin struct {
	src  uintptr
	beat atomic.Int64 // unix nano: kabar terakhir dari aplikasinya
	over atomic.Bool
	done chan struct{}

	// hanya disentuh thread jendela
	hwnd  uintptr
	thumb uintptr
	at    OvRect
	shown bool
}

// AgentCover melayani peran "cover": jendelanya ada selama pipanya, dan hanya untuk layar privasi proses pid di ujung sana.
func AgentCover(br *bufio.Reader, f io.Writer, h agent.AgentHello, pid uint32) {
	c, err := openCover(uintptr(h.Win), pid)
	if err != nil {
		log.Printf("lapisan di atas layar privasi: %v", err)
		io.WriteString(f, err.Error()+"\n")
		return
	}
	defer c.close()
	io.WriteString(f, "ok\n")
	for {
		if _, err := br.ReadSlice('\n'); err != nil || c.over.Load() {
			return
		}
		c.beat.Store(time.Now().UnixNano())
	}
}

func openCover(src uintptr, pid uint32) (*coverWin, error) {
	var owner uint32
	if src != 0 {
		cvOwner.Call(src, uintptr(unsafe.Pointer(&owner)))
	}
	switch {
	case owner == 0 || owner != pid || classOf(src) != ovClass:
		return nil, errCoverSource
	case !uiAccess():
		return nil, errCoverAccess
	}
	c := &coverWin{src: src, done: make(chan struct{})}
	c.beat.Store(time.Now().UnixNano())
	res := make(chan error, 1)
	go c.run(res)
	if err := <-res; err != nil {
		return nil, err
	}
	return c, nil
}

func (c *coverWin) close() {
	c.over.Store(true)
	winapi.ProcPostMessage.Call(c.hwnd, cvEnd, 0, 0)
	select {
	case <-c.done:
	case <-time.After(2 * time.Second):
		log.Printf("lapisan di atas layar privasi tidak tertutup dalam 2 detik")
	}
}

func (c *coverWin) run(res chan error) {
	winapi.LockThread() // tidak pernah dilepas: bila goroutine ini berakhir, Windows menutup sisa jendelanya
	defer close(c.done)
	defer c.over.Store(true)
	err := c.create()
	if err != nil && c.hwnd != 0 {
		winapi.ProcDestroyWindow.Call(c.hwnd)
	}
	res <- err
	if err != nil {
		return
	}
	defer covers.Delete(c.hwnd)
	var m winapi.WinMsg
	for {
		r, _, _ := winapi.ProcGetMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			break
		}
		winapi.ProcTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		winapi.ProcDispatchMessage.Call(uintptr(unsafe.Pointer(&m)))
	}
	cvThumbX.Call(c.thumb)
}

// create membuat jendelanya dan menampilkannya hanya bila pasti tidak ikut tertangkap: kalau ikut, pengontrolnya tidak melihat apa-apa.
func (c *coverWin) create() error {
	cvOnce.Do(func() {
		wc := winapi.WndClassEx{Size: uint32(unsafe.Sizeof(winapi.WndClassEx{})), WndProc: syscall.NewCallback(coverProc), ClassName: winapi.Utf16(cvClass)}
		if r, _, e := winapi.ProcRegisterClassEx.Call(uintptr(unsafe.Pointer(&wc))); r == 0 {
			cvClsErr = e
		}
	})
	if cvClsErr != nil {
		return cvClsErr
	}
	hwnd, _, e := winapi.ProcCreateWindowEx.Call(ovExStyle, uintptr(unsafe.Pointer(winapi.Utf16(cvClass))), 0, 0x80000000 /* WS_POPUP */, 0, 0, 1, 1, 0, 0, 0, 0)
	if hwnd == 0 {
		return e
	}
	c.hwnd = hwnd
	if r, _, e := ovLayered.Call(hwnd, 0, 255, 0x2); r == 0 { // LWA_ALPHA, tidak tembus pandang
		return e
	}
	set, _, _ := OvAffin.Call(hwnd, WdaExcludeFromCapture)
	var affinity uint32
	OvAffinOf.Call(hwnd, uintptr(unsafe.Pointer(&affinity)))
	if err := PrivCaptureErr(windows.RtlGetVersion().BuildNumber, set != 0, affinity); err != nil {
		return err
	}
	if r, _, _ := cvThumb.Call(hwnd, c.src, uintptr(unsafe.Pointer(&c.thumb))); r != 0 {
		return fmt.Errorf("DwmRegisterThumbnail: %#x", r)
	}
	covers.Store(hwnd, c)
	ovTimer.Call(hwnd, ovWatch, 250, 0)
	c.sync()
	return nil
}

func coverProc(hwnd, msg, wp, lp uintptr) uintptr {
	v, _ := covers.Load(hwnd)
	c, _ := v.(*coverWin)
	switch msg {
	case 0x000F: // WM_PAINT: hitam di balik cerminnya
		var ps ovPaint
		hdc, _, _ := ovBegin.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
		if hdc != 0 {
			black, _, _ := ovStock.Call(4) // BLACK_BRUSH
			ovFill.Call(hdc, uintptr(unsafe.Pointer(&ps.Paint)), black)
		}
		ovEnd.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
		return 0
	case 0x0014: // WM_ERASEBKGND
		return 1
	case 0x0021: // WM_MOUSEACTIVATE
		return 3 // MA_NOACTIVATE
	case 0x0010: // WM_CLOSE: program lain tidak bisa menutupnya
		return 0
	case 0x0113, 0x007E, cvEnd: // WM_TIMER, WM_DISPLAYCHANGE
		if c != nil {
			c.sync()
		}
		return 0
	case 0x0002: // WM_DESTROY
		winapi.ProcPostQuitMessage.Call(0)
		return 0
	}
	r, _, _ := winapi.ProcDefWindowProc.Call(hwnd, msg, wp, lp)
	return r
}

// sync menyamakan jendelanya dengan jendela aslinya, atau menutupnya.
func (c *coverWin) sync() {
	deaf := time.Since(time.Unix(0, c.beat.Load())) > coverDeaf
	if r, _, _ := cvIs.Call(c.src); r == 0 || deaf || c.over.Load() {
		if deaf {
			log.Printf("lapisan di atas layar privasi ditutup: aplikasinya tidak menjawab")
		}
		c.over.Store(true)
		winapi.ProcDestroyWindow.Call(c.hwnd)
		return
	}
	var at OvRect
	OvRectOf.Call(c.src, uintptr(unsafe.Pointer(&at)))
	if at != c.at {
		c.at = at
		w, h := at.R-at.L, at.B-at.T
		winapi.ProcSetWindowPos.Call(c.hwnd, 0, uintptr(at.L), uintptr(at.T), uintptr(w), uintptr(h), 0x0004|0x0010) // NOZORDER|NOACTIVATE
		p := thumbProps(w, h)
		cvThumbA.Call(c.thumb, uintptr(unsafe.Pointer(&p[0])))
	}
	v, _, _ := winapi.ProcIsWindowVisible.Call(c.src)
	show := v != 0 && !config.SessionLocked(agent.OwnSession())
	if show != c.shown {
		c.shown = show
		winapi.ProcShowWindow.Call(c.hwnd, map[bool]uintptr{true: 4, false: 0}[show]) // SW_SHOWNOACTIVATE, SW_HIDE
		if show {
			winapi.ProcSetWindowPos.Call(c.hwnd, ^uintptr(0), 0, 0, 0, 0, 0x0001|0x0002|0x0010) // HWND_TOPMOST, NOSIZE|NOMOVE|NOACTIVATE
		}
	}
	if show {
		raiseWindow(c.hwnd)
	}
}

// thumbProps = DWM_THUMBNAIL_PROPERTIES, yang di dwmapi.h dipadatkan (pack 1): seluruh jendela sumbernya mengisi w x h.
func thumbProps(w, h int32) (p [45]byte) {
	put := func(at int, v uint32) {
		*(*[4]byte)(p[at:]) = [4]byte{byte(v), byte(v >> 8), byte(v >> 16), byte(v >> 24)}
	}
	put(0, 0x1|0x4|0x8) // DWM_TNP_RECTDESTINATION | OPACITY | VISIBLE
	put(12, uint32(w))  // rcDestination: 0, 0, w, h
	put(16, uint32(h))
	p[36] = 255 // opacity
	put(37, 1)  // fVisible
	return p
}

// ---------- aplikasi ----------

// holdCover meminta lapisannya dari agen selama jendela hwnd tampil, sampai gone ditutup.
func holdCover(hwnd uintptr, gone <-chan struct{}) {
	defer common.Guard("lapisan di atas layar privasi")
	for {
		wait := coverAgain
		if agent.AgentUsable() {
			if err := coverOnce(hwnd, gone); err != nil {
				common.LogRare("layar privasi tanpa lapisan di atas menu Start: %v", err)
				if errors.Is(err, errCoverRefused) {
					wait = coverNever
				}
			}
		}
		select {
		case <-gone:
			return
		case <-time.After(wait):
		}
	}
}

var errCoverRefused = errors.New("ditolak")

func coverOnce(hwnd uintptr, gone <-chan struct{}) error {
	f, err := agent.AgentOpen(agent.AgentHello{Role: "cover", Win: uint64(hwnd)}, install.AgentBusyWait)
	if err != nil {
		return err
	}
	defer f.Close()
	f.SetReadDeadline(time.Now().Add(5 * time.Second))
	br := bufio.NewReader(f)
	line, err := br.ReadString('\n')
	if err != nil {
		return err
	}
	if line = strings.TrimSpace(line); line != "ok" {
		return fmt.Errorf("%w: %s", errCoverRefused, line)
	}
	f.SetReadDeadline(time.Time{})
	lost := make(chan error, 1)
	go func() { _, err := br.ReadByte(); lost <- err }() // agennya tidak mengirim apa-apa lagi: selesai begitu ia pergi
	t := time.NewTicker(coverBeat)
	defer t.Stop()
	for {
		select {
		case <-gone:
			return nil
		case err := <-lost:
			return err
		case <-t.C:
			f.SetWriteDeadline(time.Now().Add(time.Second))
			if _, err := f.Write([]byte("\n")); err != nil {
				return err
			}
		}
	}
}

// ---------- panah mouse ----------

var (
	magDll  = windows.NewLazySystemDLL("magnification.dll")
	magInit = magDll.NewProc("MagInitialize")
	magEnd  = magDll.NewProc("MagUninitialize")
	magShow = magDll.NewProc("MagShowSystemCursor")
)

// PointerInPicture: panahnya sedang diambil perekam dari layar PC ini (mode game). Selama disembunyikan Windows tidak memberitahukannya ke
// perekam mana pun, jadi pengontrolnya juga tidak akan melihatnya. nil = tidak pernah.
var PointerInPicture func() bool

// watchPointer menanyakannya di luar thread jendela: jawabannya bisa menunggu, dan pintasan darurat tidak boleh ikut menunggu.
func (w *OverlayWin) watchPointer() {
	defer common.Guard("panah mouse di layar privasi")
	for f := PointerInPicture; f != nil; {
		w.shot.Store(f())
		select {
		case <-w.gone:
			return
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// syncPointer menyembunyikan panah mouse di layar PC ini selama layar privasi tampil. Yang meremote tidak terpengaruh: bentuk dan tempatnya
// tetap dilaporkan GetCursorInfo. Di layar kunci, UAC, dan layar Ctrl+Alt+Del panahnya tampil lagi, karena di sana orang di depan PC
// memakainya. Kalau proses ini mati mendadak, Windows mengembalikannya sendiri.
func (w *OverlayWin) syncPointer(over bool) {
	hide := !over && !w.locked.Load() && !agent.OnSecureDesktop() && !w.shot.Load()
	if hide == w.blind || magShow.Find() != nil {
		return
	}
	if !w.mag {
		if r, _, e := magInit.Call(); r == 0 {
			common.LogRare("layar privasi: panah mouse tidak bisa disembunyikan: %v", e)
			return
		}
		w.mag = true
	}
	magShow.Call(map[bool]uintptr{true: 0, false: 1}[hide])
	if w.blind = hide; over {
		magEnd.Call()
	}
}

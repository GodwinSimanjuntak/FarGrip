package privacy

import (
	"bufio"
	"io"
	"os"
	"strings"
	"testing"
	"time"
	"unsafe"

	"fargrip/internal/agent"
	"fargrip/internal/testkit"
	"fargrip/internal/transfer"
	"fargrip/internal/winapi"

	"golang.org/x/sys/windows"
)

func coverWindow() uintptr {
	h, _, _ := transfer.ProcFdFindWindowEx.Call(0, 0, uintptr(unsafe.Pointer(winapi.Utf16(cvClass))), 0)
	return h
}

// Lapisan di atas layar privasi, dari sisi agen: hanya untuk layar privasi proses di ujung pipanya, sebesar jendela aslinya, tembus klik, tidak
// ikut ke gambar yang dikirim, dan hilang bersama pipanya, jendela aslinya, atau bila aplikasinya tidak terdengar lagi.
func TestCover(t *testing.T) {
	access := uiAccess
	uiAccess = func() bool { return true } // tanpa itu lapisannya sama dengan jendela biasa; selebihnya sama
	defer func() { uiAccess = access }()
	if _, _, err := (WinScreen{}).Show(OverlaySpec{BG: "#000000", FG: "#FFFFFF"}); err != nil {
		t.Skipf("layar privasi tidak bisa tampil di mesin ini: %v", err)
	}
	defer WinScreen{}.Hide()
	OvMu.Lock()
	src := OvCur.Hwnd
	OvMu.Unlock()
	me := uint32(os.Getpid())
	ask := func(win uintptr, pid uint32) (reply string, in io.WriteCloser, done chan struct{}) {
		rd, in := io.Pipe()
		out, say := io.Pipe()
		done = make(chan struct{})
		go func() {
			defer close(done)
			AgentCover(bufio.NewReader(rd), say, agent.AgentHello{Role: "cover", Win: uint64(win)}, pid)
		}()
		reply, _ = bufio.NewReader(out).ReadString('\n')
		return strings.TrimSpace(reply), in, done
	}
	gone := func(why string, done chan struct{}) {
		t.Helper()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: tidak berakhir", why)
		}
		if coverWindow() != 0 {
			t.Errorf("%s: lapisannya masih ada", why)
		}
	}
	tray, _, _ := transfer.ProcFdFindWindowEx.Call(0, 0, uintptr(unsafe.Pointer(winapi.Utf16("Shell_TrayWnd"))), 0)
	for what, c := range map[string]struct {
		win uintptr
		pid uint32
	}{"proses lain": {src, me + 1}, "tanpa jendela": {0, me}, "jendela lain": {tray, me}} {
		if got, _, done := ask(c.win, c.pid); got != errCoverSource.Error() {
			t.Errorf("%s: %q", what, got)
		} else {
			gone(what, done)
		}
	}

	got, in, done := ask(src, me)
	if got != "ok" {
		t.Fatalf("ditolak: %q", got)
	}
	h := coverWindow()
	var a, b OvRect
	OvRectOf.Call(src, uintptr(unsafe.Pointer(&a)))
	OvRectOf.Call(h, uintptr(unsafe.Pointer(&b)))
	style, _, _ := winapi.ProcGetWindowLongPtr.Call(h, ^uintptr(19)) // GWL_EXSTYLE
	var aff uint32
	OvAffinOf.Call(h, uintptr(unsafe.Pointer(&aff)))
	if vis, _, _ := winapi.ProcIsWindowVisible.Call(h); a != b || vis == 0 || style&OvThrough == 0 || aff != WdaExcludeFromCapture {
		t.Errorf("tempatnya %v, aslinya %v, tampil %d, gaya %#x, tangkapan %#x", b, a, vis, style, aff)
	}
	winapi.ProcPostMessage.Call(h, 0x0010, 0, 0) // WM_CLOSE dari luar
	for range 3 {
		in.Write([]byte("\n"))
		time.Sleep(200 * time.Millisecond)
	}
	if coverWindow() != h {
		t.Error("ditutup program lain")
	}
	in.Close()
	gone("aplikasinya pergi", done)

	_, in, done = ask(src, me)
	v, _ := covers.Load(coverWindow())
	v.(*coverWin).beat.Store(time.Now().Add(-coverDeaf).UnixNano())
	testkit.WaitUntil("aplikasinya macet", t, func() bool { return coverWindow() == 0 })
	in.Write([]byte("\n")) // hidup lagi: pipanya ditutup, supaya ia memintanya lagi
	gone("aplikasinya macet", done)

	_, in, done = ask(src, me)
	WinScreen{}.Hide()
	testkit.WaitUntil("layar privasinya ditutup", t, func() bool { return coverWindow() == 0 })
	in.Close()
	gone("layar privasinya ditutup", done)
}

func TestThumbProps(t *testing.T) {
	p := thumbProps(1920, 1080)
	if *(*uint32)(unsafe.Pointer(&p[0])) != 0xD || *(*int32)(unsafe.Pointer(&p[12])) != 1920 || *(*int32)(unsafe.Pointer(&p[16])) != 1080 || p[36] != 255 || p[37] != 1 {
		t.Errorf("isinya % x", p)
	}
}

// Panah mouse disembunyikan dan kembali lagi; yang meremote tetap menerima bentuk dan tempatnya.
func TestPointerHidden(t *testing.T) {
	type cursorInfo struct {
		size, flags uint32
		cursor      windows.Handle
		x, y        int32
	}
	seen := func() uint32 {
		c := cursorInfo{}
		c.size = uint32(unsafe.Sizeof(c))
		winapi.OvUser32.NewProc("GetCursorInfo").Call(uintptr(unsafe.Pointer(&c)))
		return c.flags
	}
	before := seen()
	winapi.LockThread()
	w := &OverlayWin{}
	w.syncPointer(false)
	if !w.blind {
		t.Skip("panahnya tidak bisa disembunyikan di mesin ini (desktop lain di depan, atau tanpa desktop interaktif)")
	}
	if got := seen(); got != before {
		t.Errorf("GetCursorInfo %d, sebelumnya %d", got, before)
	}
	w.shot.Store(true) // mode game
	if w.syncPointer(false); w.blind {
		t.Error("tetap tersembunyi di mode game")
	}
	w.shot.Store(false)
	w.syncPointer(false)
	if w.syncPointer(true); w.blind {
		t.Error("tetap tersembunyi sesudah layarnya ditutup")
	}
}

package input

import (
	"runtime"
	"sync"
	"time"
	"unsafe"

	"fargrip/internal/winapi"
)

// Clipboard dibuka atas nama sebuah jendela yang tidak terlihat. Tanpa jendela (0) ia hanya setengah terkunci: Windows menyamakan semua
// yang membukanya tanpa jendela, jadi program lain yang juga begitu merebutnya di tengah jalan, dan SetClipboardData gagal sesudah isi
// lamanya dikosongkan. Jendelanya punya putaran pesan sendiri: program yang mengosongkan clipboard sesudahnya mengabari jendela itu dan
// menunggu jawabannya.

var (
	clipWinOnce sync.Once
	clipWin     uintptr
	clipOpen    sync.Mutex // dipegang selama clipboard terbuka: jendelanya sama untuk semua thread di proses ini
)

func clipWindow() uintptr {
	clipWinOnce.Do(func() {
		made := make(chan uintptr)
		go func() {
			runtime.LockOSThread()
			const messageOnly = ^uintptr(2) // HWND_MESSAGE
			h, _, _ := winapi.ProcCreateWindowEx.Call(0, uintptr(unsafe.Pointer(winapi.Utf16("STATIC"))), 0, 0, 0, 0, 0, 0, messageOnly, 0, 0, 0)
			made <- h
			if h == 0 {
				return
			}
			var m winapi.WinMsg
			for {
				if r, _, _ := winapi.ProcGetMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0); int32(r) <= 0 {
					return
				}
				winapi.ProcDispatchMessage.Call(uintptr(unsafe.Pointer(&m)))
			}
		}()
		clipWin = <-made
	})
	return clipWin
}

// CbOpen membuka clipboard untuk thread ini, yang harus dikunci pemanggilnya (runtime.LockOSThread) sampai CbClose. Program lain bisa
// sedang memegangnya, jadi dicoba sampai satu detik.
func CbOpen() error {
	w := clipWindow()
	clipOpen.Lock()
	for end := time.Now().Add(time.Second); ; time.Sleep(10 * time.Millisecond) {
		if r, _, _ := procCbOpen.Call(w); r != 0 {
			return nil
		}
		if time.Now().After(end) {
			clipOpen.Unlock()
			return ErrClipboardBusy
		}
	}
}

// CbClose menutup clipboard yang dibuka CbOpen.
func CbClose() {
	procCbClose.Call()
	clipOpen.Unlock()
}

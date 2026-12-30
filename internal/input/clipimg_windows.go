//go:build windows

package input

// Clipboard gambar Windows: baca format "PNG" (Snipping Tool / Win+Shift+S) atau CF_DIBV5/CF_DIB (Print Screen,
// aplikasi lain), tulis sebagai CF_DIB + "PNG". Lihat clipimg.go.

import (
	"bytes"
	"errors"
	"runtime"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	CfDIB        = 8
	cfDIBV5      = 17
	gmemMoveable = 0x0002
)

var (
	CbUser32            = windows.NewLazySystemDLL("user32.dll")
	cbKernel32          = windows.NewLazySystemDLL("kernel32.dll")
	procCbOpen          = CbUser32.NewProc("OpenClipboard")
	ProcCbClose         = CbUser32.NewProc("CloseClipboard")
	ProcCbEmpty         = CbUser32.NewProc("EmptyClipboard")
	ProcCbGet           = CbUser32.NewProc("GetClipboardData")
	procCbSet           = CbUser32.NewProc("SetClipboardData")
	procCbAvail         = CbUser32.NewProc("IsClipboardFormatAvailable")
	procCbRegister      = CbUser32.NewProc("RegisterClipboardFormatW")
	procCbGlobalAlloc   = cbKernel32.NewProc("GlobalAlloc")
	procCbGlobalFree    = cbKernel32.NewProc("GlobalFree")
	procCbGlobalLock    = cbKernel32.NewProc("GlobalLock")
	procCbGlobalUnlock  = cbKernel32.NewProc("GlobalUnlock")
	procCbGlobalSize    = cbKernel32.NewProc("GlobalSize")
	errClipboardBusy    = errors.New("clipboard sedang dipakai aplikasi lain")
	ErrClipboardNoImage = errors.New("tidak ada gambar di clipboard")
)

// CbRegister = nomor format clipboard bernama (mis. "PNG", "Preferred DropEffect").
func CbRegister(name string) uintptr {
	p, _ := windows.UTF16PtrFromString(name)
	id, _, _ := procCbRegister.Call(uintptr(unsafe.Pointer(p)))
	return id
}

func cbFormatPNG() uintptr { return CbRegister("PNG") }

func cbAvail(f uintptr) bool {
	r, _, _ := procCbAvail.Call(f)
	return f != 0 && r != 0
}

// CbOpen: clipboard bisa sedang dipegang aplikasi lain sebentar, jadi dicoba beberapa kali.
func CbOpen() error {
	for i := 0; i < 10; i++ {
		if r, _, _ := procCbOpen.Call(0); r != 0 {
			return nil
		}
		time.Sleep(20 * time.Millisecond)
	}
	return errClipboardBusy
}

// CbBytes = salinan isi satu format clipboard (clipboard harus sudah dibuka).
func CbBytes(f uintptr) []byte {
	h, _, _ := ProcCbGet.Call(f)
	if h == 0 {
		return nil
	}
	size, _, _ := procCbGlobalSize.Call(h)
	p, _, _ := procCbGlobalLock.Call(h)
	if p == 0 || size == 0 || size > 512<<20 {
		if p != 0 {
			procCbGlobalUnlock.Call(h)
		}
		return nil
	}
	out := append([]byte(nil), unsafe.Slice((*byte)(unsafe.Pointer(p)), int(size))...)
	procCbGlobalUnlock.Call(h)
	return out
}

// ReadClipboardImage = gambar di clipboard sebagai PNG; ErrClipboardNoImage bila tidak ada.
func ReadClipboardImage() ([]byte, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	fPNG := cbFormatPNG()
	hasPNG, hasDIB := cbAvail(fPNG), cbAvail(cfDIBV5) || cbAvail(CfDIB)
	if !hasPNG && !hasDIB {
		return nil, ErrClipboardNoImage
	}
	if err := CbOpen(); err != nil {
		return nil, err
	}
	defer ProcCbClose.Call()
	if hasPNG {
		if b := trimPNG(CbBytes(fPNG)); len(b) > 8 && bytes.HasPrefix(b, []byte("\x89PNG")) {
			return b, nil
		}
	}
	err := ErrClipboardNoImage
	for _, f := range []uintptr{cfDIBV5, CfDIB} {
		if b := CbBytes(f); b != nil {
			var p []byte
			if p, err = DibToPNG(b); err == nil {
				return p, nil
			}
		}
	}
	return nil, err
}

// WriteClipboardImage mengisi clipboard dengan gambar PNG: CF_DIB untuk semua aplikasi, "PNG" untuk yang
// mengerti transparansi.
func WriteClipboardImage(p []byte) error {
	d, err := pngToDIB(p)
	if err != nil {
		return err
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := CbOpen(); err != nil {
		return err
	}
	defer ProcCbClose.Call()
	if r, _, _ := ProcCbEmpty.Call(); r == 0 {
		return errors.New("clipboard tidak bisa dikosongkan")
	}
	if err := CbSet(CfDIB, d); err != nil {
		return err
	}
	if f := cbFormatPNG(); f != 0 {
		CbSet(f, p)
	}
	return nil
}

func CbSet(f uintptr, data []byte) error {
	h, _, _ := procCbGlobalAlloc.Call(gmemMoveable, uintptr(len(data)))
	if h == 0 {
		return errors.New("memori clipboard tidak cukup")
	}
	p, _, _ := procCbGlobalLock.Call(h)
	if p == 0 {
		procCbGlobalFree.Call(h)
		return errors.New("memori clipboard tidak bisa dikunci")
	}
	copy(unsafe.Slice((*byte)(unsafe.Pointer(p)), len(data)), data)
	procCbGlobalUnlock.Call(h)
	if r, _, _ := procCbSet.Call(f, h); r == 0 {
		procCbGlobalFree.Call(h)
		return errors.New("clipboard tidak bisa diisi")
	}
	return nil // memorinya sekarang milik sistem
}

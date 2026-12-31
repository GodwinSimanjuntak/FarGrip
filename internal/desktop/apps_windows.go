package desktop

import (
	"fmt"
	"runtime"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"fargrip/internal/winapi"

	"golang.org/x/sys/windows"
)

const (
	appIconSide = 48              // cukup tajam untuk 32 px di layar 150%
	appIconTime = 8 * time.Second // lewat dari itu sisanya dikirim tanpa ikon: pengontrol sedang menunggu
)

var (
	bhidEnumItems      = comGUID("{94F60519-2850-4924-AA5A-D15E84868039}")
	iidEnumShellItems  = comGUID("{70629033-E363-4A28-A567-0DB78006E6D7}")
	iidShellItem       = comGUID("{43826D1E-E718-42EE-BC55-A1E261C37BFE}")
	iidShellItem2      = comGUID("{7E9FB0D3-919F-4307-AB2E-9B1860310C93}")
	iidShellItemImages = comGUID("{BCC18B79-BA16-442F-80C4-8A59C30C463B}")
	// System.Link.TargetParsingPath: berkas yang ditunjuk pintasannya
	pkeyLinkTarget = struct {
		windows.GUID
		pid uint32
	}{comGUID("{B9B4B3FC-2B51-4A42-B5D8-324146AFCF25}"), 2}

	appsMu sync.Mutex // satu pembacaan dalam satu waktu
)

func comGUID(s string) windows.GUID {
	g, err := windows.GUIDFromString(s)
	if err != nil {
		panic(err)
	}
	return g
}

// comString mengambil teks yang dialokasikan Windows; kosong bila panggilannya gagal.
func comString(call func(p uintptr) uintptr) string {
	var ps *uint16
	if call(uintptr(unsafe.Pointer(&ps))) != 0 || ps == nil {
		return ""
	}
	defer winapi.ProcCoTaskMemFree.Call(uintptr(unsafe.Pointer(ps)))
	return windows.UTF16PtrToString(ps)
}

// Apps membaca "Semua aplikasi" di menu Start pengguna ini, juga yang dari Store, di thread COM sendiri.
func Apps() (list []App, err error) {
	appsMu.Lock()
	defer appsMu.Unlock()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if hr, _, _ := winapi.ProcCoInitializeEx.Call(0, 2); int32(hr) < 0 {
		return nil, fmt.Errorf("COM: %#x", uint32(hr))
	}
	defer winapi.ProcCoUninitialize.Call()
	var folder, items uintptr
	if hr, _, _ := winapi.ProcSHCreateItemFromPath.Call(uintptr(unsafe.Pointer(winapi.Utf16("shell:AppsFolder"))), 0, uintptr(unsafe.Pointer(&iidShellItem)), uintptr(unsafe.Pointer(&folder))); hr != 0 || folder == 0 {
		return nil, fmt.Errorf("folder aplikasi: %#x", uint32(hr))
	}
	defer winapi.ComCall(folder, 2)                                                                                                                                                       // Release
	if hr := winapi.ComCall(folder, 3, 0, uintptr(unsafe.Pointer(&bhidEnumItems)), uintptr(unsafe.Pointer(&iidEnumShellItems)), uintptr(unsafe.Pointer(&items))); hr != 0 || items == 0 { // BindToHandler
		return nil, fmt.Errorf("isi folder aplikasi: %#x", uint32(hr))
	}
	defer winapi.ComCall(items, 2)
	for end := time.Now().Add(appIconTime); len(list) < maxApps; {
		var it uintptr
		var n uint32
		if winapi.ComCall(items, 3, 1, uintptr(unsafe.Pointer(&it)), uintptr(unsafe.Pointer(&n))) != 0 || n == 0 || it == 0 { // Next
			break
		}
		if a, ok := appOf(it, time.Now().Before(end)); ok {
			list = append(list, a)
		}
		winapi.ComCall(it, 2)
	}
	return list, nil
}

func appOf(it uintptr, icon bool) (a App, ok bool) {
	a.Name = comString(func(p uintptr) uintptr { return winapi.ComCall(it, 5, 0, p) }) // GetDisplayName(SIGDN_NORMALDISPLAY)
	id := comString(func(p uintptr) uintptr { return winapi.ComCall(it, 5, 0x80018001, p) })
	if id == "" {
		return a, false
	}
	a.Target = AppsFolder + id
	var it2 uintptr
	file := ""
	if winapi.ComCall(it, 0, uintptr(unsafe.Pointer(&iidShellItem2)), uintptr(unsafe.Pointer(&it2))) == 0 && it2 != 0 {
		file = comString(func(p uintptr) uintptr { return winapi.ComCall(it2, 17, uintptr(unsafe.Pointer(&pkeyLinkTarget)), p) }) // GetString
		winapi.ComCall(it2, 2)
	}
	if !appLike(a.Name, a.Target, file) {
		return a, false
	}
	if icon {
		a.Icon = appIcon(it)
	}
	return a, true
}

// appIcon = ikon sebuah isi folder, tanpa bingkai atau tanda panah pintasan.
func appIcon(it uintptr) []byte {
	var img, bmp uintptr
	if winapi.ComCall(it, 0, uintptr(unsafe.Pointer(&iidShellItemImages)), uintptr(unsafe.Pointer(&img))) != 0 || img == 0 {
		return nil
	}
	defer winapi.ComCall(img, 2)
	const iconOnly = 4                                                                                                 // SIIGBF_ICONONLY
	if winapi.ComCall(img, 3, appIconSide|appIconSide<<32, iconOnly, uintptr(unsafe.Pointer(&bmp))) != 0 || bmp == 0 { // GetImage; SIZE dikirim sebagai satu nilai 64 bit
		return nil
	}
	defer winapi.ProcDeleteObject.Call(bmp)
	var bm struct {
		Type, Width, Height, WidthBytes int32
		Planes, BitsPixel               uint16
		Bits                            uintptr
	}
	if r, _, _ := winapi.ProcGetObject.Call(bmp, unsafe.Sizeof(bm), uintptr(unsafe.Pointer(&bm))); r == 0 || bm.Width <= 0 || bm.Height <= 0 || bm.Width > 256 || bm.Height > 256 {
		return nil
	}
	head := struct {
		Size                         uint32
		Width, Height                int32
		Planes, BitCount             uint16
		Compression, SizeImage       uint32
		XPelsPerMeter, YPelsPerMeter int32
		ClrUsed, ClrImportant        uint32
	}{Size: 40, Width: bm.Width, Height: -bm.Height, Planes: 1, BitCount: 32} // tinggi negatif = baris teratas dulu
	px := make([]byte, int(bm.Width)*int(bm.Height)*4)
	dc, _, _ := winapi.ProcGetDC.Call(0)
	if dc == 0 {
		return nil
	}
	defer winapi.ProcReleaseDC.Call(0, dc)
	if r, _, _ := winapi.ProcGetDIBits.Call(dc, bmp, 0, uintptr(bm.Height), uintptr(unsafe.Pointer(&px[0])), uintptr(unsafe.Pointer(&head)), 0); r == 0 {
		return nil
	}
	return iconPNG(px, int(bm.Width), int(bm.Height))
}

// OpenApp membuka target dari Apps, di thread COM sendiri: folder aplikasi milik shell, jadi pembukanya memakai COM.
func OpenApp(target string) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if hr, _, _ := winapi.ProcCoInitializeEx.Call(0, 2|4); int32(hr) >= 0 { // tanpa DDE
		defer winapi.ProcCoUninitialize.Call()
	}
	file, err := syscall.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	return windows.ShellExecute(0, winapi.Utf16("open"), file, nil, nil, windows.SW_SHOWNORMAL)
}

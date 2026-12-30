//go:build windows

package transfer

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"time"
	"unsafe"

	"fargrip/internal/common"
	"fargrip/internal/input"
	"fargrip/internal/winapi"

	"github.com/go-ole/go-ole"
	"github.com/go-ole/go-ole/oleutil"
	"golang.org/x/sys/windows"
)

const CfHDROP = 15

var (
	procFdWindowFromPoint = input.CbUser32.NewProc("WindowFromPoint")
	procFdGetAncestor     = input.CbUser32.NewProc("GetAncestor")
	procFdGetClassName    = input.CbUser32.NewProc("GetClassNameW")
	ProcFdFindWindowEx    = input.CbUser32.NewProc("FindWindowExW")

	iidServiceProvider = ole.NewGUID("{6D5140C1-7436-11CE-8034-00AA006009FA}")
	iidShellBrowser    = ole.NewGUID("{000214E2-0000-0000-C000-000000000046}")
)

// PasteRoot = folder sementara file yang ditempel dari PC pengontrol (lihat filedest.go).
func PasteRoot() string { return filepath.Join(os.TempDir(), common.AppName+"-tempel") }

// WriteClipboardFiles mengisi clipboard dengan daftar file, sama seperti Ctrl+C di File Explorer (efek salin:
// file sementara tetap ada, bisa ditempel berkali-kali).
func WriteClipboardFiles(paths []string) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := input.CbOpen(); err != nil {
		return err
	}
	defer input.ProcCbClose.Call()
	if r, _, _ := input.ProcCbEmpty.Call(); r == 0 {
		return errors.New("clipboard tidak bisa dikosongkan")
	}
	if err := input.CbSet(CfHDROP, dropFilesData(paths)); err != nil {
		return err
	}
	if f := input.CbRegister("Preferred DropEffect"); f != 0 {
		input.CbSet(f, []byte{1, 0, 0, 0}) // DROPEFFECT_COPY
	}
	return nil
}

func className(h uintptr) string {
	buf := make([]uint16, 256)
	n, _, _ := procFdGetClassName.Call(h, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	return windows.UTF16ToString(buf[:n])
}

func findChild(parent uintptr, class string) uintptr {
	c, _ := windows.UTF16PtrFromString(class)
	h, _, _ := ProcFdFindWindowEx.Call(parent, 0, uintptr(unsafe.Pointer(c)), 0)
	return h
}

// WindowAt = jendela teratas (root) di titik layar (x, y), piksel fisik.
func WindowAt(x, y int32) uintptr {
	// POINT (8 byte) dikirim sebagai satu nilai 64-bit di x64 (build Windows FarGrip hanya amd64)
	h, _, _ := procFdWindowFromPoint.Call(uintptr(uint64(uint32(x)) | uint64(uint32(y))<<32))
	if h == 0 {
		return 0
	}
	root, _, _ := procFdGetAncestor.Call(h, 2) // GA_ROOT
	return root
}

// FolderAtPoint = folder tujuan file yang dilepas di titik (x, y) layar: folder yang terbuka di jendela File
// Explorer di titik itu (tab yang aktif), atau Desktop. "" bila di sana jendela lain atau folder virtual.
func FolderAtPoint(x, y int32) (string, error) {
	root := WindowAt(x, y)
	if root == 0 {
		return "", nil
	}
	var p string
	switch className(root) {
	case "Progman":
		p, _ = windows.KnownFolderPath(windows.FOLDERID_Desktop, 0)
	case "WorkerW": // ikon desktop pindah ke WorkerW saat wallpaper slideshow / animasi
		if findChild(root, "SHELLDLL_DefView") != 0 {
			p, _ = windows.KnownFolderPath(windows.FOLDERID_Desktop, 0)
		}
	case "CabinetWClass":
		var err error
		if p, err = explorerFolder(root); err != nil {
			return "", err
		}
	}
	if !RealFolder(p) {
		return "", nil
	}
	return p, nil
}

// explorerFolder = folder yang sedang dibuka di jendela File Explorer root (di Windows 11: tab yang aktif), lewat
// Shell.Application. Dijalankan di thread COM tersendiri dengan batas waktu, jadi Explorer yang macet tidak menahan
// sesi.
func explorerFolder(root uintptr) (string, error) {
	type result struct {
		path string
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		// thread ini tidak dilepas: dibuang setelah goroutine selesai, jadi status COM-nya tidak terbawa ke kode lain
		runtime.LockOSThread()
		defer func() {
			if r := recover(); r != nil {
				ch <- result{err: errors.New("membaca folder File Explorer gagal")}
			}
		}()
		p, err := explorerFolderCOM(root)
		ch <- result{p, err}
	}()
	select {
	case r := <-ch:
		return r.path, r.err
	case <-time.After(3 * time.Second):
		return "", errors.New("File Explorer tidak menjawab")
	}
}

func explorerFolderCOM(root uintptr) (string, error) {
	err := ole.CoInitializeEx(0, ole.COINIT_APARTMENTTHREADED)
	var oe *ole.OleError
	if err == nil || (errors.As(err, &oe) && oe.Code() == 1) { // S_OK / S_FALSE (sudah diinisialisasi)
		defer ole.CoUninitialize()
	}
	unk, err := oleutil.CreateObject("Shell.Application")
	if err != nil {
		return "", err
	}
	defer unk.Release()
	shell, err := unk.QueryInterface(ole.IID_IDispatch)
	if err != nil {
		return "", err
	}
	defer shell.Release()
	wv, err := oleutil.CallMethod(shell, "Windows")
	if err != nil {
		return "", err
	}
	wins := wv.ToIDispatch()
	if wins == nil {
		return "", errors.New("daftar jendela Explorer kosong")
	}
	defer wins.Release()
	cv, err := oleutil.GetProperty(wins, "Count")
	if err != nil {
		return "", err
	}
	// item (tab) milik jendela itu; Windows 11: satu jendela bisa berisi beberapa tab
	var tabs []*ole.IDispatch
	defer func() {
		for _, it := range tabs {
			it.Release()
		}
	}()
	for i := 0; i < int(cv.Val); i++ {
		iv, err := oleutil.CallMethod(wins, "Item", i)
		if err != nil {
			continue
		}
		item := iv.ToIDispatch()
		if item == nil {
			continue
		}
		if hv, err := oleutil.GetProperty(item, "HWND"); err != nil || uint32(hv.Val) != uint32(root) {
			item.Release()
			continue
		}
		tabs = append(tabs, item)
	}
	if len(tabs) == 1 {
		return explorerItemPath(tabs[0]), nil
	}
	// beberapa tab: yang sedang tampil = anak ShellTabWindowClass pertama; tidak cocok = jangan menebak
	if active := findChild(root, "ShellTabWindowClass"); active != 0 {
		for _, it := range tabs {
			if shellTab(it) == active {
				return explorerItemPath(it), nil
			}
		}
	}
	return "", nil
}

// explorerItemPath = folder yang dibuka satu item Shell.Application.Windows() (Document.Folder.Self.Path).
func explorerItemPath(item *ole.IDispatch) string {
	obj := item
	for _, prop := range []string{"Document", "Folder", "Self"} {
		v, err := oleutil.GetProperty(obj, prop)
		if err != nil {
			if obj != item {
				obj.Release()
			}
			return ""
		}
		next := v.ToIDispatch()
		if obj != item {
			obj.Release()
		}
		if next == nil {
			return ""
		}
		obj = next
	}
	defer obj.Release()
	pv, err := oleutil.GetProperty(obj, "Path")
	if err != nil {
		return ""
	}
	defer pv.Clear()
	return pv.ToString()
}

// shellTab = jendela tab milik item (IServiceProvider → IShellBrowser → IOleWindow::GetWindow).
func shellTab(item *ole.IDispatch) uintptr {
	sp, err := item.QueryInterface(iidServiceProvider)
	if err != nil {
		return 0
	}
	defer sp.Release()
	var sb *ole.IUnknown
	if hr := winapi.ComCall(uintptr(unsafe.Pointer(sp)), 3, uintptr(unsafe.Pointer(iidShellBrowser)), uintptr(unsafe.Pointer(iidShellBrowser)),
		uintptr(unsafe.Pointer(&sb))); hr != 0 || sb == nil { // IServiceProvider::QueryService
		return 0
	}
	defer sb.Release()
	var h uintptr
	if hr := winapi.ComCall(uintptr(unsafe.Pointer(sb)), 3, uintptr(unsafe.Pointer(&h))); hr != 0 { // IOleWindow::GetWindow
		return 0
	}
	return h
}

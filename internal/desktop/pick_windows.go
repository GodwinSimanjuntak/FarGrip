package desktop

import (
	"log"
	"runtime"
	"unsafe"

	"fargrip/internal/common"
	"fargrip/internal/winapi"

	"golang.org/x/sys/windows"
)

// PickFileForRemote membuka dialog "Buka file" di desktop PC ini (dilihat & dipilih oleh orang yang meremote).
// Berjalan di thread COM sendiri; "" bila dibatalkan.
func PickFileForRemote() string {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	winapi.ProcCoInitializeEx.Call(0, 2)
	defer winapi.ProcCoUninitialize.Call()
	return ShellPick(0, false, common.Lt("Pilih file untuk dikirim ke perangkat yang meremote", "Choose a file to send to the device controlling this PC"), "")
}

// ShellPick = dialog IFileOpenDialog untuk folder (folder=true) atau satu file.
func ShellPick(owner uintptr, folder bool, title, start string) string {
	clsid, _ := windows.GUIDFromString("{DC1C5A9C-E88A-4DDE-A5A1-60F82A20AEF7}")   // FileOpenDialog
	iid, _ := windows.GUIDFromString("{D57C7288-D4AD-4768-BE02-9D969532D960}")     // IFileOpenDialog
	iidItem, _ := windows.GUIDFromString("{43826D1E-E718-42EE-BC55-A1E261C37BFE}") // IShellItem
	var dlg uintptr
	if hr, _, _ := winapi.ProcCoCreateInstance.Call(uintptr(unsafe.Pointer(&clsid)), 0, 1, uintptr(unsafe.Pointer(&iid)), uintptr(unsafe.Pointer(&dlg))); hr != 0 || dlg == 0 {
		log.Printf("dialog berkas: %#x", hr)
		return ""
	}
	defer winapi.ComCall(dlg, 2) // Release
	var opts uint32
	winapi.ComCall(dlg, 10, uintptr(unsafe.Pointer(&opts))) // GetOptions
	opts |= 0x40 | 0x800                                    // FORCEFILESYSTEM|PATHMUSTEXIST
	if folder {
		opts |= 0x20 // PICKFOLDERS
	} else {
		opts |= 0x1000 // FILEMUSTEXIST
	}
	winapi.ComCall(dlg, 9, uintptr(opts))                                 // SetOptions
	winapi.ComCall(dlg, 17, uintptr(unsafe.Pointer(winapi.Utf16(title)))) // SetTitle
	if start != "" {
		var it uintptr
		if hr, _, _ := winapi.ProcSHCreateItemFromPath.Call(uintptr(unsafe.Pointer(winapi.Utf16(start))), 0, uintptr(unsafe.Pointer(&iidItem)), uintptr(unsafe.Pointer(&it))); hr == 0 && it != 0 {
			winapi.ComCall(dlg, 12, it) // SetFolder
			winapi.ComCall(it, 2)
		}
	}
	if hr := winapi.ComCall(dlg, 3, owner); hr != 0 { // Show; 0x800704C7 = dibatalkan
		return ""
	}
	var it uintptr
	if winapi.ComCall(dlg, 20, uintptr(unsafe.Pointer(&it))) != 0 || it == 0 { // GetResult
		return ""
	}
	defer winapi.ComCall(it, 2)
	var ps *uint16
	if winapi.ComCall(it, 5, 0x80058000, uintptr(unsafe.Pointer(&ps))) != 0 || ps == nil { // GetDisplayName(SIGDN_FILESYSPATH)
		return ""
	}
	defer winapi.ProcCoTaskMemFree.Call(uintptr(unsafe.Pointer(ps)))
	return windows.UTF16PtrToString(ps)
}

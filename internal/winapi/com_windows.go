package winapi

import (
	"syscall"
	"unsafe"
)

var (
	ole32                    = syscall.NewLazyDLL("ole32.dll")
	ProcCoInitializeEx       = ole32.NewProc("CoInitializeEx")
	ProcCoCreateInstance     = ole32.NewProc("CoCreateInstance")
	ProcCoTaskMemFree        = ole32.NewProc("CoTaskMemFree")
	ProcCoUninitialize       = ole32.NewProc("CoUninitialize")
	ProcSHCreateItemFromPath = syscall.NewLazyDLL("shell32.dll").NewProc("SHCreateItemFromParsingName")
)

// ComCall memanggil metode ke-idx dari vtable objek COM. Dengan penanda di bawah, variabel yang alamatnya dikirim sebagai uintptr
// tetap hidup dan tidak dipindahkan Go selama panggilan: Windows menulis jawabannya ke sana.
//
//go:uintptrescapes
func ComCall(obj uintptr, idx int, args ...uintptr) uintptr {
	vtbl := *(*uintptr)(unsafe.Pointer(obj))
	fn := *(*uintptr)(unsafe.Pointer(vtbl + uintptr(idx)*unsafe.Sizeof(uintptr(0))))
	r, _, _ := syscall.SyscallN(fn, append([]uintptr{obj}, args...)...)
	return r
}

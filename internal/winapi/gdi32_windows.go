package winapi

import (
	"syscall"
)

var (
	Gdi32                      = syscall.NewLazyDLL("gdi32.dll")
	ProcGetObject              = Gdi32.NewProc("GetObjectW")
	ProcGetDIBits              = Gdi32.NewProc("GetDIBits")
	ProcDeleteObject           = Gdi32.NewProc("DeleteObject")
	ProcCreateCompatibleDC     = Gdi32.NewProc("CreateCompatibleDC")
	ProcCreateCompatibleBitmap = Gdi32.NewProc("CreateCompatibleBitmap")
	ProcSelectObject           = Gdi32.NewProc("SelectObject")
	ProcBitBlt                 = Gdi32.NewProc("BitBlt")
	ProcDeleteDC               = Gdi32.NewProc("DeleteDC")
)

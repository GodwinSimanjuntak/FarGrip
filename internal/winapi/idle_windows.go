package winapi

import (
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// IdleFor = lama PC ini tidak disentuh (keyboard / mouse lokal); negatif = tidak diketahui.
func IdleFor() time.Duration {
	var li struct{ Size, Time uint32 }
	li.Size = 8
	if r, _, _ := procGetLastInputInfo.Call(uintptr(unsafe.Pointer(&li))); r == 0 {
		return -1
	}
	now, _, _ := procGetTickCount.Call()
	return time.Duration(uint32(now)-li.Time) * time.Millisecond
}

var procGetLastInputInfo = windows.NewLazySystemDLL("user32.dll").NewProc("GetLastInputInfo")

var procGetTickCount = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetTickCount")

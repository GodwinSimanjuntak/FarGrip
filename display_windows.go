package main

// Kabar dari Windows apakah layar PC ini menyala. Selama mati, ffmpeg yang baru dimulai menunggu gambar pertamanya, dan itu bukan
// tanda macet (encwatch.go).

import (
	"log"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	screenLit            screenLight
	procPowerRegSetting  = powrprof.NewProc("PowerSettingRegisterNotification")
	guidConsoleDisplay   = windows.GUID{Data1: 0x6fe69556, Data2: 0x704a, Data3: 0x47a0, Data4: [8]byte{0x8f, 0x24, 0xc2, 0x8d, 0x93, 0x6f, 0xda, 0x47}}
	screenLitSubscribers suspendParams // dipegang Windows selama proses ini jalan
)

// watchScreenLit mendaftar sekali. Windows langsung mengirim keadaan yang sekarang. Bila tidak bisa, layarnya dianggap menyala.
var watchScreenLit = sync.OnceFunc(func() {
	if err := procPowerRegSetting.Find(); err != nil {
		log.Printf("layar: kabar mati / menyala tidak tersedia: %v", err)
		return
	}
	screenLitSubscribers.callback = syscall.NewCallback(func(_ uintptr, _ uint32, setting *powerSetting) uintptr {
		if setting != nil && setting.guid == guidConsoleDisplay && setting.size >= 4 {
			screenLit.set(setting.data, time.Now())
			if setting.data == 1 {
				monitors.again() // sinyal yang kembali membangunkan monitor yang dimatikan "Matikan layar"
			}
		}
		return 0
	})
	var handle uintptr
	const deviceNotifyCallback = 2
	if r, _, _ := procPowerRegSetting.Call(uintptr(unsafe.Pointer(&guidConsoleDisplay)), deviceNotifyCallback,
		uintptr(unsafe.Pointer(&screenLitSubscribers)), uintptr(unsafe.Pointer(&handle))); r != 0 {
		log.Printf("layar: kabar mati / menyala tidak tersedia: %v", syscall.Errno(r))
	}
})

// powerSetting = POWERBROADCAST_SETTING dengan nilai DWORD.
type powerSetting struct {
	guid windows.GUID
	size uint32
	data uint32
}

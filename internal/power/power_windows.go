package power

// Daya di Windows: menjaga PC / layar tetap menyala selama sesi (awake.go), dan kabar tidur / bangun (suspend.go).

import (
	"fmt"
	"runtime"
	"syscall"
	"time"
	"unsafe"

	"fargrip/internal/common"
	"fargrip/internal/winapi"

	"golang.org/x/sys/windows"
)

var (
	procSetThreadExecState = windows.NewLazySystemDLL("kernel32.dll").NewProc("SetThreadExecutionState")

	procPowerRegSuspend   = winapi.Powrprof.NewProc("PowerRegisterSuspendResumeNotification")
	procPowerUnregSuspend = winapi.Powrprof.NewProc("PowerUnregisterSuspendResumeNotification")

	Awake = newAwakeState()
)

// KeepAwakeLoop memegang satu thread OS, karena status SetThreadExecutionState melekat pada thread pemanggil. Bila
// proses ini berakhir (keluar, crash, atau dihentikan layanan), Windows mencabut permintaannya sendiri.
func KeepAwakeLoop() {
	runtime.LockOSThread()
	Awake.idle, Awake.wake = winapi.IdleFor, WakeScreen
	t := time.NewTicker(awakePulseEvery)
	defer t.Stop()
	Awake.run(t.C, func(f uint32) error {
		if r, _, err := procSetThreadExecState.Call(uintptr(f)); r == 0 {
			return fmt.Errorf("SetThreadExecutionState: %w", err)
		}
		return nil
	})
}

// WakeScreen membangunkan layar yang mati karena hemat daya: saat sesi dimulai (awake.wakes), dan saat pengontrol kembali.
func WakeScreen() { Awake.waking(winapi.WakeDisplay) }

// OnSuspendResume mendaftarkan f untuk kabar PBT_*. Tidak butuh jendela, jadi berlaku juga untuk host tanpa jendela dan
// host SYSTEM. f dipanggil di thread milik Windows; PC tidur setelah f selesai (atau setelah ±2 detik).
func OnSuspendResume(f func(typ uint32)) (stop func() error, err error) {
	if err := procPowerRegSuspend.Find(); err != nil { // sebelum Windows 8
		return nil, err
	}
	p := &winapi.SuspendParams{Callback: syscall.NewCallback(func(_ uintptr, typ uint32, _ uintptr) uintptr {
		defer common.Guard("kabar daya")
		f(typ)
		return 0
	})}
	var handle uintptr
	const deviceNotifyCallback = 2
	if r, _, _ := procPowerRegSuspend.Call(deviceNotifyCallback, uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(&handle))); r != 0 {
		return nil, fmt.Errorf("PowerRegisterSuspendResumeNotification: %w", syscall.Errno(r))
	}
	return func() error {
		defer runtime.KeepAlive(p)
		if r, _, _ := procPowerUnregSuspend.Call(handle); r != 0 {
			return syscall.Errno(r)
		}
		return nil
	}, nil
}

var (
	wevtapi       = windows.NewLazySystemDLL("wevtapi.dll")
	procEvtQuery  = wevtapi.NewProc("EvtQuery")
	procEvtNext   = wevtapi.NewProc("EvtNext")
	procEvtRender = wevtapi.NewProc("EvtRender")
	procEvtClose  = wevtapi.NewProc("EvtClose")
)

// offLogWait = paling lama menunggu log Windows: program ini hanya diberi beberapa detik lagi.
const offLogWait = 700 * time.Millisecond

// WindowsRestarts: Windows sedang dimulai ulang, bukan dimatikan (restartLogged). Dibaca langsung, tanpa wevtutil: Windows yang sedang
// berakhir tidak menjalankan program baru. Var karena tes menentukannya sendiri.
var WindowsRestarts = func() bool {
	got := make(chan bool, 1)
	go func() {
		defer common.Guard("log Windows")
		got <- restartLogged(LastOffEvent())
	}()
	select {
	case yes := <-got:
		return yes
	case <-time.After(offLogWait):
		return false
	}
}

// LastOffEvent = XML peristiwa terakhir menurut offLogQuery; nil = tidak ada.
func LastOffEvent() []byte {
	const channel, newestFirst, asXML = 0x1, 0x200, 1
	q, _, _ := procEvtQuery.Call(0, uintptr(unsafe.Pointer(winapi.Utf16("System"))), uintptr(unsafe.Pointer(winapi.Utf16(offLogQuery))), channel|newestFirst)
	if q == 0 {
		return nil
	}
	defer procEvtClose.Call(q)
	var ev uintptr
	var n uint32
	if r, _, _ := procEvtNext.Call(q, 1, uintptr(unsafe.Pointer(&ev)), uintptr(offLogWait.Milliseconds()), 0, uintptr(unsafe.Pointer(&n))); r == 0 || n == 0 {
		return nil
	}
	defer procEvtClose.Call(ev)
	buf := make([]uint16, 32<<10)
	var used, props uint32
	if r, _, _ := procEvtRender.Call(0, ev, asXML, uintptr(len(buf)*2), uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&used)), uintptr(unsafe.Pointer(&props))); r == 0 {
		return nil
	}
	return []byte(windows.UTF16ToString(buf))
}

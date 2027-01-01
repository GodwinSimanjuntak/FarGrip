package winapi

import (
	"log"
	"runtime"
	"sort"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

type Monitor struct {
	X, Y, W, H int32
	Primary    bool
	Name       string
	Hz         int // seberapa sering monitornya digambar ulang; 0 = tidak diketahui
}

type MonitorInfoEx struct {
	Size    uint32
	Monitor Rect
	Work    Rect
	Flags   uint32
	Device  [32]uint16
}

var monEnumCB = syscall.NewCallback(func(h, hdc, r, lp uintptr) uintptr {
	var mi MonitorInfoEx
	mi.Size = uint32(unsafe.Sizeof(mi))
	ProcGetMonitorInfo.Call(h, uintptr(unsafe.Pointer(&mi)))
	monCache = append(monCache, Monitor{
		Hz: monitorHz(&mi.Device[0]),
		X:  mi.Monitor.L, Y: mi.Monitor.T,
		W: mi.Monitor.R - mi.Monitor.L, H: mi.Monitor.B - mi.Monitor.T,
		Primary: mi.Flags&1 != 0, Name: syscall.UTF16ToString(mi.Device[:]),
	})
	return 1
})

// monitorHz = dmDisplayFrequency mode yang sedang dipakai layar bernama name.
func monitorHz(name *uint16) int {
	var mode [55]uint32         // DEVMODEW, 220 byte
	mode[17] = 220              // dmSize di byte 68, dmDriverExtra (2 byte berikutnya) = 0
	const current = ^uintptr(0) // ENUM_CURRENT_SETTINGS
	if r, _, _ := procEnumMode.Call(uintptr(unsafe.Pointer(name)), current, uintptr(unsafe.Pointer(&mode[0]))); r == 0 {
		return 0
	}
	if hz := mode[46]; hz > 1 && hz < 1000 { // 0 dan 1 = bawaan perangkatnya
		return int(hz)
	}
	return 0
}

var procEnumMode = User32.NewProc("EnumDisplaySettingsW")

var (
	monMu      sync.Mutex
	monCache   []Monitor
	MonListMu  sync.Mutex
	MonListVal []Monitor
	MonListGen int
)

// ListMonitors: urutan diasumsikan sama dengan output DXGI (ddagrab output_idx).
func ListMonitors() []Monitor {
	monMu.Lock()
	defer monMu.Unlock()
	monCache = nil
	ProcEnumDisplayMons.Call(0, 0, monEnumCB, 0)
	out := append([]Monitor(nil), monCache...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Primary && !out[j].Primary })
	return out
}

// ListMonitorsCached dipakai di jalur mouse (sering), di-refresh tiap ~200 panggilan.
func ListMonitorsCached() []Monitor {
	MonListMu.Lock()
	defer MonListMu.Unlock()
	if MonListGen < 0 { // ditahan tes
		return MonListVal
	}
	if MonListVal == nil || MonListGen%200 == 0 {
		MonListVal = ListMonitors()
	}
	MonListGen++
	return MonListVal
}

// ForgetMonitors: susunan monitornya berubah, jadi panggilan berikutnya membacanya lagi.
func ForgetMonitors() {
	MonListMu.Lock()
	defer MonListMu.Unlock()
	if MonListGen >= 0 {
		MonListGen = 0
	}
}

// MonitorPower menyalakan (-1) atau mematikan (2) semua monitor. Perintahnya diberikan ke jendela sendiri, bukan disiarkan: tiap
// jendela yang menerima siarannya menjalankannya sendiri, dan yang sedang macet baru sesudah ia jalan lagi, di depan orang yang
// sudah memakai PC-nya. Var karena tes mencatatnya.
var MonitorPower = func(v uintptr) {
	runtime.LockOSThread() // jendela hanya bisa dihapus oleh thread pembuatnya
	defer runtime.UnlockOSThread()
	const scMonitorPower = 0xF170 // SC_MONITORPOWER
	hwnd, _, err := ProcCreateWindowEx.Call(0x00000080 /* TOOLWINDOW */, uintptr(unsafe.Pointer(Utf16("STATIC"))), 0, 0x80000000 /* WS_POPUP */, 0, 0, 0, 0, 0, 0, 0, 0)
	if hwnd == 0 {
		log.Printf("daya: monitor tidak bisa disuruh nyala / mati: %v", err)
		return
	}
	defer ProcDestroyWindow.Call(hwnd)
	ProcDefWindowProc.Call(hwnd, 0x0112, scMonitorPower, v) // WM_SYSCOMMAND
}

// WakeDisplay membangunkan monitor yang mati karena hemat daya saat sesi remote dimulai, supaya tangkapan layar tidak
// kosong.
func WakeDisplay() {
	MonitorPower(^uintptr(0))        // nyala. 2 (mati) hanya untuk perintah Sleep (screenSleep): lihat norm di privacy.go
	ovMouse.Call(0x0001, 1, 0, 0, 0) // gerakkan mouse 1 piksel lalu kembalikan
	ovMouse.Call(0x0001, ^uintptr(0), 0, 0, 0)
}

var (
	ovMouse  = OvUser32.NewProc("mouse_event")
	OvUser32 = windows.NewLazySystemDLL("user32.dll")
)

package agent

// Deteksi "desktop aman" (layar kunci, UAC, layar login). Di sana Windows hanya mengizinkan program SYSTEM
// menangkap layar dan mengetik. Bila layanan FarGripHelper terpasang, video & input dialihkan ke agen SYSTEM;
// kalau tidak, gambar berhenti di bingkai terakhir dan host memberi tahu client.

import (
	"sync/atomic"
	"unsafe"

	"fargrip/internal/config"
	"fargrip/internal/install"

	"golang.org/x/sys/windows"
)

var (
	SecUser32      = windows.NewLazySystemDLL("user32.dll")
	ProcOpenInDesk = SecUser32.NewProc("OpenInputDesktop")
	ProcCloseDesk  = SecUser32.NewProc("CloseDesktop")
	ProcGetUObjInf = SecUser32.NewProc("GetUserObjectInformationW")
	SecureNow      atomic.Bool
)

// OnSecureDesktop: true bila desktop input saat ini bukan "Default".
func OnSecureDesktop() bool {
	h, _, _ := ProcOpenInDesk.Call(0, 0, 0x0001) // DESKTOP_READOBJECTS
	if h == 0 {
		return true // akses ditolak = desktop Winlogon (kunci / UAC / login)
	}
	defer ProcCloseDesk.Call(h)
	var name [64]uint16
	var need uint32
	if r, _, _ := ProcGetUObjInf.Call(h, 2 /* UOI_NAME */, uintptr(unsafe.Pointer(&name[0])), uintptr(len(name)*2), uintptr(unsafe.Pointer(&need))); r == 0 {
		return false
	}
	return windows.UTF16ToString(name[:]) != "Default"
}

// SecureMsg: kabar layar aman untuk client, termasuk keadaan layanan SYSTEM supaya pesannya tepat. agent = layarnya
// tampil lewat agen (AgentUsable); kalau tidak, client menjelaskan sebabnya.
func SecureMsg(on, agent bool) map[string]any {
	return map[string]any{"t": "secure", "on": on, "agent": agent, "svc": SecureState(agent)}
}

// SecureState = bisakah layar kunci / UAC PC ini dilihat dan diketik dari jauh: "ok", atau sebabnya tidak bisa
// (ServiceTrouble).
func SecureState(agent bool) string {
	inst, run := config.SvcState()
	return install.ServiceTrouble(inst, run, agent, OnConsole(), OtherService)
}

// OtherService: layanan di PC ini bukan versi ini: exe-nya beda, atau sudah sama tapi layanannya belum memakainya.
func OtherService() bool { return install.ServiceStale() || install.UpdOutcome.ServiceOld() }

// LockScreenState = SecureState untuk peringatan "Kunci layar" (No. 22). Host SYSTEM (akses tanpa pengawasan)
// selalu bisa, karena videonya memang diambil agen.
func LockScreenState() string {
	if config.SystemMode {
		return "ok"
	}
	return SecureState(AgentUsable())
}

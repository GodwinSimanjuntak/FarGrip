package main

// Daya di Windows: menjaga PC / layar tetap menyala selama sesi (awake.go), dan kabar tidur / bangun (suspend.go).

import (
	"fmt"
	"log"
	"runtime"
	"syscall"
	"time"
	"unsafe"

	"github.com/pion/webrtc/v4"
	"golang.org/x/sys/windows"
)

var (
	procSetThreadExecState = windows.NewLazySystemDLL("kernel32.dll").NewProc("SetThreadExecutionState")
	powrprof               = windows.NewLazySystemDLL("powrprof.dll")
	procPowerRegSuspend    = powrprof.NewProc("PowerRegisterSuspendResumeNotification")
	procPowerUnregSuspend  = powrprof.NewProc("PowerUnregisterSuspendResumeNotification")

	awake = newAwakeState()
)

// keepAwakeLoop memegang satu thread OS, karena status SetThreadExecutionState melekat pada thread pemanggil. Bila
// proses ini berakhir (keluar, crash, atau dihentikan layanan), Windows mencabut permintaannya sendiri.
func keepAwakeLoop() {
	runtime.LockOSThread()
	awake.idle, awake.wake = idleFor, wakeScreen
	t := time.NewTicker(awakePulseEvery)
	defer t.Stop()
	awake.run(t.C, func(f uint32) error {
		if r, _, err := procSetThreadExecState.Call(uintptr(f)); r == 0 {
			return fmt.Errorf("SetThreadExecutionState: %w", err)
		}
		return nil
	})
}

// trackAwake: sesi baru ikut menjaga PC ini menyala sampai Session.Close.
func trackAwake(s *Session) {
	kind := awakeFull
	switch {
	case s.term != nil:
		kind = awakeTerm
	case s.input.viewOnly.Load():
		kind = awakeView
	}
	awake.open(s.sid, kind, s.sayAway)
	if s.gone.Load() { // ditutup selagi dibuat: Close bisa sudah lewat sebelum dicatat
		awake.close(s.sid)
	}
}

// wakeScreen membangunkan layar yang mati karena hemat daya: saat sesi dimulai (awake.wakes), dan saat pengontrol kembali.
func wakeScreen() { awake.waking(wakeDisplay) }

// sayAway mengabari pengontrol bahwa sesinya dianggap ditinggal, jadi layar PC ini boleh mati dan terkunci menurut
// aturan Windows, atau bahwa sesinya dipakai lagi. Pengontrol versi lama mengabaikannya.
func (s *Session) sayAway(on bool) {
	s.send(map[string]any{"t": "away", "on": on})
	if !on {
		// mulai lagi begitu layarnya sempat menyala
		time.AfterFunc(time.Second, s.media.Revive)
	}
}

// watchPower mendengarkan kabar tidur / bangun dari Windows, dan mencatat jenis tidur PC ini.
func (h *Host) watchPower() {
	log.Printf("daya: Modern Standby %s", standbyText(powerCaps()))
	w := h.suspendWatch()
	beforeScreenSleep = func() {
		w.setAlone(false) // ini dan suspend juga dikerjakan w.event saat PC akan tidur
		w.suspend()
		if !awake.rest(time.Second) {
			log.Printf("daya: permintaan supaya PC ini tetap menyala belum dilepas saat layarnya dimatikan")
		}
	}
	if _, err := onSuspendResume(func(typ uint32) {
		wakeTest.Load().event(typ) // dulu: persiapan tidur di bawah bisa makan waktu
		w.event(typ)
	}); err != nil {
		log.Printf("daya: kabar tidur / bangun tidak tersedia: %v", err)
	}
}

func (h *Host) suspendWatch() *suspendWatch {
	return &suspendWatch{
		before: func() { beforeSuspend() },
		sessions: func() []closer {
			var list []closer
			h.each(func(s *Session) { list = append(list, s) })
			return list
		},
		connecting: h.connectingViaHub,
		reconnect:  h.hubReconnect,
		renew:      awake.renew,
		alone: func(on bool) { // tanpa "Izinkan menyalakan PC ini dari jauh" tidak ada yang ditunggu
			h.mu.Lock()
			on = on && h.cfg.WakeLAN
			h.mu.Unlock()
			awake.setAlone(on)
		},
		wait:   suspendWait,
		settle: resumeSettle,
	}
}

// connectingViaHub: ada permintaan yang sedang ditanyakan ke orang di PC ini, atau sesi yang belum tersambung dan masih bertukar
// pesan lewat koneksi hub yang sekarang. Sesi yang jalurnya sudah pernah jadi (juga yang sedang terputus) dan sesi lewat hub
// lokal tidak dihitung.
func (h *Host) connectingViaHub() bool {
	h.mu.Lock()
	ws, found := h.hubWS.Load(), len(h.asking) > 0
	h.mu.Unlock()
	h.each(func(s *Session) {
		if s.gone.Load() || s.sig != ws {
			return
		}
		switch s.pc.ConnectionState() {
		case webrtc.PeerConnectionStateNew, webrtc.PeerConnectionStateConnecting:
			found = true
		}
	})
	return found
}

// suspendParams = DEVICE_NOTIFY_SUBSCRIBE_PARAMETERS.
type suspendParams struct{ callback, context uintptr }

// onSuspendResume mendaftarkan f untuk kabar PBT_*. Tidak butuh jendela, jadi berlaku juga untuk host tanpa jendela dan
// host SYSTEM. f dipanggil di thread milik Windows; PC tidur setelah f selesai (atau setelah ±2 detik).
func onSuspendResume(f func(typ uint32)) (stop func() error, err error) {
	if err := procPowerRegSuspend.Find(); err != nil { // sebelum Windows 8
		return nil, err
	}
	p := &suspendParams{callback: syscall.NewCallback(func(_ uintptr, typ uint32, _ uintptr) uintptr {
		defer guard("kabar daya")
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

// windowsRestarts: Windows sedang dimulai ulang, bukan dimatikan (restartLogged). Dibaca langsung, tanpa wevtutil: Windows yang sedang
// berakhir tidak menjalankan program baru. Var karena tes menentukannya sendiri.
var windowsRestarts = func() bool {
	got := make(chan bool, 1)
	go func() {
		defer guard("log Windows")
		got <- restartLogged(lastOffEvent())
	}()
	select {
	case yes := <-got:
		return yes
	case <-time.After(offLogWait):
		return false
	}
}

// lastOffEvent = XML peristiwa terakhir menurut offLogQuery; nil = tidak ada.
func lastOffEvent() []byte {
	const channel, newestFirst, asXML = 0x1, 0x200, 1
	q, _, _ := procEvtQuery.Call(0, uintptr(unsafe.Pointer(utf16("System"))), uintptr(unsafe.Pointer(utf16(offLogQuery))), channel|newestFirst)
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

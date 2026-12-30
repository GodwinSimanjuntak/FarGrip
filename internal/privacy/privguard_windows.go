package privacy

// Hook tingkat rendah untuk privguard.go: menelan keyboard dan mouse fisik PC ini selama mode privasi.
//
// Batas Windows: hook program biasa tidak dipanggil selama jendela Administrator ada di depan, di layar kunci / UAC, dan
// untuk layar sentuh. Ctrl+Alt+Del ditangani Windows sendiri dan tidak pernah lewat sini.

import (
	"errors"
	"log"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"fargrip/internal/winapi"

	"golang.org/x/sys/windows"
)

var (
	pgUser32     = windows.NewLazySystemDLL("user32.dll")
	pgUnhook     = pgUser32.NewProc("UnhookWindowsHookEx")
	pgPostThread = pgUser32.NewProc("PostThreadMessageW")

	// PrivNoGuard = "Blokir keyboard dan mouse PC ini saat mode privasi" dimatikan di Pengaturan
	PrivNoGuard atomic.Bool
)

type msLLHook struct {
	Pt                     winapi.Point
	MouseData, Flags, Time uint32
	ExtraInfo              uintptr
}

// inputGuard = satu pasang hook dengan thread dan antrean pesannya sendiri. Callback-nya menahan input seluruh PC selama
// berjalan, jadi hanya mencatat dan kembali.
type inputGuard struct {
	St     *guardState // hanya disentuh thread hook, kecuali st.watch
	OnKill atomic.Pointer[func()]
	tid    uint32
	done   chan struct{}
}

var (
	PgCur  atomic.Pointer[inputGuard]
	pgOnce sync.Once
	pgKbd  uintptr
	pgMs   uintptr
	PgKeep = guardKeep[*inputGuard]{after: func(d time.Duration, f func()) { time.AfterFunc(d, f) }}
)

func pgCallbacks() {
	next := func(nCode, wp, lp uintptr) uintptr {
		r, _, _ := winapi.ProcCallNextHookEx.Call(0, nCode, wp, lp)
		return r
	}
	pgKbd = syscall.NewCallback(func(nCode, wp, lp uintptr) uintptr {
		if g := PgCur.Load(); g != nil && int32(nCode) == 0 {
			k := (*winapi.KbdLLHook)(unsafe.Pointer(lp))
			down, injected := wp == 0x100 || wp == 0x104, k.Flags&0x10 != 0 // WM_(SYS)KEYDOWN, LLKHF_INJECTED
			block, kill := g.St.key(k.VkCode, down, injected)
			if kill {
				(*g.OnKill.Load())()
			}
			if down && !injected {
				overlayTouched()
			}
			if block {
				return 1
			}
		}
		return next(nCode, wp, lp)
	})
	pgMs = syscall.NewCallback(func(nCode, wp, lp uintptr) uintptr {
		if g := PgCur.Load(); g != nil && int32(nCode) == 0 {
			m := (*msLLHook)(unsafe.Pointer(lp))
			injected := m.Flags&0x1 != 0 // LLMHF_INJECTED
			if !injected && mouseTouch(uint32(wp)) {
				overlayTouched()
			}
			if g.St.mouse(uint32(wp), m.MouseData, injected) {
				return 1
			}
		}
		return next(nCode, wp, lp)
	})
}

// StartInputGuard memasang hook, atau memakai lagi penjaga layar privasi sebelumnya (linger); OnKill dipanggil di thread
// hook dan harus langsung kembali. watch: lihat guardState.
func StartInputGuard(watch bool, onKill func()) (*inputGuard, error) {
	if g, ok := PgKeep.Take(); ok {
		select {
		case <-g.done: // thread-nya sudah berakhir sendiri
		default:
			g.OnKill.Store(&onKill)
			g.St.Watch.Store(watch)
			return g, nil
		}
	}
	pgOnce.Do(pgCallbacks)
	g := &inputGuard{St: newGuardState(), done: make(chan struct{})}
	g.OnKill.Store(&onKill)
	g.St.Watch.Store(watch)
	res := make(chan error, 1)
	go g.run(res)
	if err := <-res; err != nil {
		return nil, err
	}
	return g, nil
}

func (g *inputGuard) run(res chan<- error) {
	runtime.LockOSThread() // tidak pernah dilepas: thread-nya ikut berakhir, dan Windows mencabut sisa hook-nya
	defer close(g.done)
	if !PgCur.CompareAndSwap(nil, g) {
		res <- errors.New("penjaga input sudah berjalan")
		return
	}
	defer PgCur.CompareAndSwap(g, nil)
	g.tid = windows.GetCurrentThreadId()
	mod, _, _ := winapi.ProcGetModuleHandle.Call(0)
	hk, _, err := winapi.ProcSetWindowsHookEx.Call(13, pgKbd, mod, 0) // WH_KEYBOARD_LL
	if hk == 0 {
		res <- err
		return
	}
	defer pgUnhook.Call(hk)
	hm, _, err := winapi.ProcSetWindowsHookEx.Call(14, pgMs, mod, 0) // WH_MOUSE_LL
	if hm == 0 {
		res <- err
		return
	}
	defer pgUnhook.Call(hm)
	// Setelah hook terpasang: callback baru dijalankan di GetMessage di bawah, jadi tidak ada tombol yang terlewat
	g.St.hold(func(vk uint32) bool { r, _, _ := winapi.ProcGetAsyncKeyState.Call(uintptr(vk)); return r&0x8000 != 0 })
	res <- nil
	var m winapi.WinMsg
	for {
		r, _, _ := winapi.ProcGetMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			return
		}
	}
}

// linger: layar privasinya ditutup. Tidak ada lagi yang ditelan, tapi tombol dan pintasan darurat masih diawasi selama
// guardLinger; setelah itu hook-nya lepas.
func (g *inputGuard) linger(onKill func()) {
	g.St.Watch.Store(true)
	g.OnKill.Store(&onKill)
	PgKeep.put(g, g.Stop)
}

// Stop melepas hook dan menunggu sampai benar-benar lepas.
func (g *inputGuard) Stop() {
	for end := time.Now().Add(time.Second); time.Now().Before(end); { // diulang: antrean pesan thread bisa belum siap
		pgPostThread.Call(uintptr(g.tid), 0x0012, 0, 0) // WM_QUIT
		select {
		case <-g.done:
			return
		case <-time.After(50 * time.Millisecond):
		}
	}
	PgCur.CompareAndSwap(g, nil) // hook-nya masih terpasang, tapi tidak menelan apa pun lagi
	log.Printf("layar privasi: hook input tidak lepas dalam 1 detik")
}

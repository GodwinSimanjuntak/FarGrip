package privacy

import (
	"runtime"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"fargrip/internal/agent"
	"fargrip/internal/config"
	"fargrip/internal/input"
	"fargrip/internal/testkit"
	"fargrip/internal/winapi"

	"golang.org/x/sys/windows"
)

// Hook sungguhan: input yang disuntikkan (seperti dari pengontrol) sampai ke Windows, dan hook-nya lepas setiap kali
// dihentikan. Input fisik tidak bisa dibuat dari tes; keputusannya diuji di privguard_test.go.
func TestPrivacyInputGuard(t *testing.T) {
	inject := func() bool { // tekan-lepas F15 (tidak dipakai program apa pun) lewat SendInput
		const f15 = 0x7E
		down := func() bool { r, _, _ := winapi.ProcGetAsyncKeyState.Call(f15); return r&0x8000 != 0 }
		input.SendKey(f15, 0, 0)
		defer input.SendKey(f15, 0, 0x0002) // KEYEVENTF_KEYUP
		for end := time.Now().Add(2 * time.Second); !down(); time.Sleep(5 * time.Millisecond) {
			if time.Now().After(end) {
				return false
			}
		}
		return true
	}
	works := inject()
	if !works {
		t.Log("input suntikan tidak diperiksa: SendInput tidak berlaku di mesin ini (tanpa desktop interaktif)")
	}
	if works { // tombol yang sudah ditahan saat penjaga dipasang dicatat, supaya pelepasannya nanti diteruskan
		const f15 = 0x7E
		input.SendKey(f15, 0, 0)
		defer input.SendKey(f15, 0, 0x0002)
		testkit.WaitUntil("F15 tertekan", t, func() bool { r, _, _ := winapi.ProcGetAsyncKeyState.Call(f15); return r&0x8000 != 0 })
		g, err := StartInputGuard(false, func() {})
		if err != nil {
			t.Skipf("hook input tidak bisa dipasang di mesin ini: %v", err)
		}
		g.Stop()
		input.SendKey(f15, 0, 0x0002)
		if !g.St.held[f15] {
			t.Error("tombol yang sudah ditahan sebelum mode privasi tidak dicatat")
		}
	}
	killed := make(chan struct{}, 8)
	for i := range 10 {
		g, err := StartInputGuard(false, func() { killed <- struct{}{} })
		if err != nil {
			t.Skipf("hook input tidak bisa dipasang di mesin ini: %v", err)
		}
		if i == 0 && works && !inject() {
			t.Error("input suntikan ditelan selama mode privasi")
		}
		if _, err := StartInputGuard(false, func() {}); err == nil {
			t.Fatal("dua penjaga input terpasang sekaligus")
		}
		start := time.Now()
		g.Stop()
		if d := time.Since(start); d > time.Second || PgCur.Load() != nil {
			t.Fatalf("putaran %d: hook tidak lepas (%v)", i, d)
		}
	}
	if len(killed) != 0 {
		t.Error("pintasan darurat terpicu tanpa ditekan")
	}
}

// Program lain memasang hook keyboard-nya selagi mode privasi menyala dan menelan semuanya, seperti browser layar penuh yang mengunci
// keyboard. Penjaganya kembali ke depan, jadi pintasan darurat tetap sampai kepadanya.
func TestGuardStaysFirst(t *testing.T) {
	const f15 = 0x7E
	up := func() { input.SendKey(f15, 0, 0x0002) }
	pressed := func() bool { r, _, _ := winapi.ProcGetAsyncKeyState.Call(f15); return r&0x8000 != 0 }
	input.SendKey(f15, 0, 0)
	defer up()
	for end := time.Now().Add(2 * time.Second); !pressed(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Skip("SendInput tidak berlaku di mesin ini (tanpa desktop interaktif)")
		}
	}
	g, err := StartInputGuard(false, func() {}) // F15 dicatat sebagai tertahan sejak sebelumnya
	if err != nil {
		t.Skipf("hook input tidak bisa dipasang di mesin ini: %v", err)
	}
	type other struct {
		tid uint32
		err error
	}
	ready, gone := make(chan other), make(chan struct{})
	go func() {
		runtime.LockOSThread()
		defer close(gone)
		swallow := syscall.NewCallback(func(_, _, _ uintptr) uintptr { return 1 })
		h, _, err := winapi.ProcSetWindowsHookEx.Call(13, swallow, 0, 0)
		if h == 0 {
			ready <- other{err: err}
			return
		}
		defer pgUnhook.Call(h)
		ready <- other{tid: windows.GetCurrentThreadId()}
		var m winapi.WinMsg
		for {
			if r, _, _ := winapi.ProcGetMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0); int32(r) <= 0 {
				return
			}
		}
	}()
	o := <-ready
	if o.err != nil {
		g.Stop()
		t.Skipf("hook kedua tidak bisa dipasang: %v", o.err)
	}
	time.Sleep(guardAgain*time.Millisecond + 500*time.Millisecond)
	up() // yang lebih dulu menerimanya mencatat F15 dilepas; hook yang lain menelannya
	time.Sleep(200 * time.Millisecond)
	g.Stop()
	for range 20 {
		pgPostThread.Call(uintptr(o.tid), 0x0012, 0, 0) // WM_QUIT
		select {
		case <-gone:
		case <-time.After(50 * time.Millisecond):
			continue
		}
		break
	}
	if g.St.held[f15] {
		t.Error("hook yang dipasang program lain sesudahnya menelan tombol sebelum sampai ke penjaga")
	}
}

// Selama Windows terkunci, keyboard dan mouse fisik sampai ke layar kuncinya; sesudah dibuka, keduanya diblokir lagi.
func TestLockScreenGetsInput(t *testing.T) {
	_, guard, err := WinScreen{}.Show(OverlaySpec{BG: "#000000", FG: "#FFFFFF"})
	if err != nil {
		t.Skipf("layar privasi tidak bisa ditampilkan di mesin ini: %v", err)
	}
	defer WinScreen{}.Hide()
	g := PgCur.Load()
	if !guard || g == nil {
		t.Skip("hook input tidak bisa dipasang di mesin ini")
	}
	if g.St.Watch.Load() != config.SessionLocked(agent.OwnSession()) {
		t.Error("keadaan kuncinya waktu layar privasi dinyalakan tidak dipakai")
	}
	OvMu.Lock()
	w := OvCur
	OvMu.Unlock()
	for i, event := range []uintptr{7, 8, 7, 8} { // WTS_SESSION_LOCK, WTS_SESSION_UNLOCK
		locked := event == 7
		winapi.ProcPostMessage.Call(w.Hwnd, 0x02B1, event, 0) // WM_WTSSESSION_CHANGE
		testkit.WaitUntil("kabar dari Windows dipakai", t, func() bool { return g.St.Watch.Load() == locked })
		if !w.Guarded.Load() || locked && InputHeld() {
			t.Errorf("putaran %d: terpasang %v, input ditelan %v", i, w.Guarded.Load(), InputHeld())
		}
	}
}

package main

import (
	"bufio"
	"fmt"
	"io"
	"log"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/pion/webrtc/v4"
	"golang.org/x/sys/windows"
)

// watchMonitorPower mencatat perintah daya monitor (SC_MONITORPOWER) yang disiarkan ke semua jendela PC ini: 2 = mati,
// -1 = nyala; sync menunggu sampai semua yang disiarkan sebelumnya tercatat. Jendela pencatatnya tidak tampil, dan perintahnya
// tidak diteruskan ke Windows. Mesin tanpa desktop dilewati.
func watchMonitorPower(t *testing.T) (cast <-chan int, sync func()) {
	t.Helper()
	cmds, probed := make(chan int, 64), make(chan struct{}, 1)
	probe, _, _ := ovUser32.NewProc("RegisterWindowMessageW").Call(uintptr(unsafe.Pointer(utf16("FarGripUjiSiaran"))))
	proc := syscall.NewCallback(func(hwnd, msg, wp, lp uintptr) uintptr {
		switch {
		case msg == 0x0112 && wp&0xFFF0 == 0xF170: // WM_SYSCOMMAND, SC_MONITORPOWER
			select {
			case cmds <- int(int32(lp)):
			default:
			}
			return 0
		case msg == probe && probe != 0:
			select {
			case probed <- struct{}{}:
			default:
			}
			return 0
		case msg == 0x0002: // WM_DESTROY
			procPostQuitMessage.Call(0)
			return 0
		}
		r, _, _ := procDefWindowProc.Call(hwnd, msg, wp, lp)
		return r
	})
	made := make(chan uintptr, 1)
	go func() {
		runtime.LockOSThread()
		cls := utf16(fmt.Sprintf("FarGripUjiMonitor%d", time.Now().UnixNano()))
		wc := wndClassEx{Size: uint32(unsafe.Sizeof(wndClassEx{})), WndProc: proc, ClassName: cls}
		procRegisterClassEx.Call(uintptr(unsafe.Pointer(&wc)))
		hwnd, _, _ := procCreateWindowEx.Call(0, uintptr(unsafe.Pointer(cls)), 0, 0x80000000 /* WS_POPUP */, 0, 0, 1, 1, 0, 0, 0, 0)
		made <- hwnd
		var m winMsg
		for hwnd != 0 {
			if r, _, _ := procGetMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0); int32(r) <= 0 {
				return
			}
			procDispatchMessage.Call(uintptr(unsafe.Pointer(&m)))
		}
	}()
	hwnd := <-made
	if hwnd == 0 {
		t.Skip("jendela uji tidak bisa dibuat (mesin tanpa desktop)")
	}
	t.Cleanup(func() { procPostMessage.Call(hwnd, 0x0010, 0, 0) }) // WM_CLOSE
	procPostMessage.Call(0xFFFF, probe, 0, 0)                      // HWND_BROADCAST
	select {
	case <-probed:
	case <-time.After(5 * time.Second):
		t.Skip("siaran pesan antarjendela tidak sampai (mesin tanpa desktop)")
	}
	return cmds, func() {
		procPostMessage.Call(hwnd, probe, 0, 0)
		<-probed
	}
}

// "Matikan layar" dari pengontrol versi lama tidak lagi menyuruh monitor PC ini mati, sekali maupun berulang tiap detik
// (di PC dengan Modern Standby itu memulai standby dan sesinya putus). Membangunkan monitor di awal sesi tetap jalan.
func TestPrivacyOffNeverPowersMonitorOff(t *testing.T) {
	cast, sync := watchMonitorPower(t)
	asked := make(chan int, 64)
	real := monitorPower
	defer func() { monitorPower = real }()
	monitorPower = func(v uintptr) { asked <- int(int32(v)); real(v) }
	onlyWake := func(when string) {
		t.Helper()
		wakeDisplay()
		if v := <-asked; v != -1 || len(asked) != 0 {
			t.Fatalf("%s: monitor disuruh mati (SC_MONITORPOWER %d)", when, v)
		}
		// disiarkan, tiap jendela menjalankannya sendiri, dan yang macet baru sesudah ia jalan lagi
		if sync(); len(cast) != 0 {
			t.Fatalf("%s: perintahnya disiarkan ke jendela lain: %d", when, <-cast)
		}
	}
	s := &Session{h: privTestHost(t), sid: "uji", input: NewInput(nil, nil)}
	s.onCtrl([]byte(oldPrivacyOff))
	onlyWake("begitu diminta")
	time.Sleep(1200 * time.Millisecond) // pengulangnya dulu tiap 1 detik
	onlyWake("sedetik kemudian")
}

// privTestHost = host dengan jendela privasi sungguhan, tanpa memblokir input mesin uji.
func privTestHost(t *testing.T) *Host {
	t.Setenv("AppData", t.TempDir()) // pintasan darurat menyimpan config
	privNoGuard.Store(true)
	h := &Host{cfg: &Config{}, sessions: map[string]*Session{}, priv: newPrivOwners(winScreen{})}
	onOverlayKilled = h.privacyKilled
	t.Cleanup(func() {
		h.priv.clear()
		if g, ok := pgKeep.take(); ok {
			g.stop()
		}
		onOverlayKilled = nil
		privNoGuard.Store(false)
	})
	return h
}

// overlayProcess menjalankan program uji ini sekali lagi sebagai "FarGrip lain" dengan jendela privasinya sendiri. said = baris
// yang ditulisnya: "tampil", lalu "pintasan" bila ia menganggap pintasan daruratnya ditekan, "kunci" sebelum layarnya dibuka, dan
// "terbuka".
func overlayProcess(t *testing.T) (said <-chan string) {
	t.Helper()
	c := exec.Command(os.Args[0], "-test.run=^TestOverlayProcess$")
	c.Env = append(os.Environ(), "BD_UJI_OVERLAY=1")
	out, err := c.StdoutPipe()
	if err == nil {
		err = c.Start()
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Process.Kill(); c.Wait() })
	lines := make(chan string, 16)
	go func() {
		defer close(lines)
		for sc := bufio.NewScanner(out); sc.Scan(); {
			if l, ok := strings.CutPrefix(sc.Text(), "overlay: "); ok {
				lines <- l
			}
		}
	}()
	return lines
}

func nextLine(t *testing.T, said <-chan string, want string) {
	t.Helper()
	select {
	case l := <-said:
		if l == "tanpa desktop" {
			t.Skip("jendela uji tidak bisa dibuat (mesin tanpa desktop)")
		}
		if l != want {
			t.Fatalf("proses lain: %q, harusnya %q", l, want)
		}
	case <-time.After(20 * time.Second):
		t.Fatalf("proses lain tidak pernah sampai ke %q", want)
	}
}

func TestOverlayProcess(t *testing.T) {
	if os.Getenv("BD_UJI_OVERLAY") == "" {
		t.Skip("hanya dijalankan tes lain (overlayProcess)")
	}
	runtime.LockOSThread()
	hwnd, err := newOverlayWindow()
	if err != nil {
		fmt.Println("overlay: tanpa desktop")
		return
	}
	onOverlayKilled = func(uint64) { fmt.Println("overlay: pintasan") }
	beforeOverlayOpen = func() { fmt.Println("overlay: kunci") }
	ovMu.Lock()
	ovCur = &overlayWin{gen: 1, hwnd: hwnd}
	ovMu.Unlock()
	fmt.Println("overlay: tampil")
	var m winMsg
	for {
		if r, _, _ := procGetMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0); int32(r) <= 0 {
			break
		}
		procDispatchMessage.Call(uintptr(unsafe.Pointer(&m)))
	}
	fmt.Println("overlay: terbuka")
}

// Satu tekanan pintasan darurat membuka layar privasi semua FarGrip di PC ini, juga yang ketiga, tanpa berkas atau jam. Di
// masing-masing, kunci yang masih menunggu dikerjakan sebelum desktopnya terlihat.
func TestPrivacyShortcutOpensEveryProcess(t *testing.T) {
	a, b := overlayProcess(t), overlayProcess(t)
	nextLine(t, a, "tampil")
	nextLine(t, b, "tampil")
	w := &overlayWin{gen: 1} // jendela host ini baru saja hilang; penjaganya masih melihat pintasannya (linger)
	w.kill()
	for _, said := range []<-chan string{a, b} {
		nextLine(t, said, "pintasan")
		nextLine(t, said, "kunci")
		nextLine(t, said, "terbuka")
	}
}

// Penguncian yang macet tidak menahan layarnya: orang di depan PC selalu bisa membukanya.
func TestPrivacyStuckLockStillOpens(t *testing.T) {
	defer func() { beforeOverlayOpen = nil }()
	stuck := make(chan struct{})
	defer close(stuck)
	beforeOverlayOpen = func() { <-stuck }
	start := time.Now()
	lockBeforeOpen()
	if d := time.Since(start); d < ovLockWait || d > ovLockWait+3*time.Second {
		t.Errorf("menunggu %v", d)
	}
}

func shownOverlay() *overlayWin {
	ovMu.Lock()
	defer ovMu.Unlock()
	return ovCur
}

func waitUntil(what string, t *testing.T, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("tidak terjadi dalam 10 detik: %s", what)
		}
	}
}

// needOverlay melewati tes bila mesin ini tidak bisa menampilkan jendela privasi, diperiksa dengan jendela biasa supaya
// kesalahan di overlay_windows.go sendiri tetap menggagalkan tes.
func needOverlay(t *testing.T) {
	t.Helper()
	hwnd, _, err := procCreateWindowEx.Call(0, uintptr(unsafe.Pointer(utf16("STATIC"))), 0, 0x80000000 /* WS_POPUP */, 0, 0, 1, 1, 0, 0, 0, 0)
	if hwnd == 0 {
		t.Skipf("jendela uji tidak bisa dibuat (mesin tanpa desktop): %v", err)
	}
	defer procDestroyWindow.Call(hwnd)
	set, _, _ := ovAffin.Call(hwnd, wdaExcludeFromCapture)
	var affinity uint32
	ovAffinOf.Call(hwnd, uintptr(unsafe.Pointer(&affinity)))
	if err := privCaptureErr(windows.RtlGetVersion().BuildNumber, set != 0, affinity); err != nil {
		t.Skipf("Windows di mesin ini tidak mengecualikan jendela dari tangkapan (affinity %#x)", affinity)
	}
}

// showTestOverlay menampilkan sp lewat h, atau melewati tes bila mesin ini tidak bisa menampilkannya.
func showTestOverlay(t *testing.T, h *Host, sp overlaySpec) *overlayWin {
	t.Helper()
	runtime.LockOSThread() // jendela percobaannya milik thread ini
	needOverlay(t)
	runtime.UnlockOSThread()
	if _, _, err := h.priv.acquire("uji", "uji", sp); err != nil {
		t.Fatalf("overlay tidak bisa dipasang: %v", err)
	}
	w := shownOverlay()
	if w == nil {
		t.Fatal("overlay dilaporkan tampil, tapi jendelanya tidak ada")
	}
	return w
}

// Sebagai gantinya layar PC ini ditutup overlay hitam biasa, yang hilang lagi saat pengontrol memilih "Tidak ada".
func TestPrivacyOffShowsBlackOverlay(t *testing.T) {
	black := overlaySpec{BG: "#000000", FG: "#FFFFFF"}
	h := privTestHost(t)
	showTestOverlay(t, h, black)
	h.priv.clear()
	s := &Session{h: h, sid: "sesi", input: NewInput(nil, nil)}
	s.onCtrl([]byte(oldPrivacyOff))
	if w := shownOverlay(); w == nil || w.hwnd == 0 || w.spec != black || !h.priv.has("sesi") {
		t.Fatalf("overlay hitam tidak terpasang: %+v, pemilik %v", w, h.priv.has("sesi"))
	}
	s.onCtrl([]byte(`{"t":"privacy","on":false}`))
	waitUntil("overlay hilang", t, func() bool { return shownOverlay() == nil })
	if h.priv.active() {
		t.Fatal("masih dianggap menyala")
	}
}

// Jendela privasi: tembus klik, paling atas, tidak mengambil fokus, dikecualikan dari tangkapan, menutup semua monitor.
func TestPrivacyWindowStyles(t *testing.T) {
	h := privTestHost(t)
	w := showTestOverlay(t, h, overlaySpec{BG: "#000000", FG: "#FFFFFF"})
	style, _, _ := procGetWindowLongPtr.Call(w.hwnd, ^uintptr(19)) // GWL_EXSTYLE (-20)
	for name, bit := range map[string]uintptr{"TOPMOST": 0x8, "TRANSPARENT": 0x20, "TOOLWINDOW": 0x80, "LAYERED": 0x80000, "NOACTIVATE": 0x8000000} {
		if style&bit == 0 {
			t.Errorf("gaya jendela tanpa WS_EX_%s: %#x", name, style)
		}
	}
	var affinity uint32
	ovAffinOf.Call(w.hwnd, uintptr(unsafe.Pointer(&affinity)))
	if affinity != wdaExcludeFromCapture {
		t.Errorf("jendela ikut tertangkap: affinity %#x", affinity)
	}
	var r ovRect
	ovRectOf.Call(w.hwnd, uintptr(unsafe.Pointer(&r)))
	if want := virtualScreen(); r != want {
		t.Errorf("jendela %+v, semua monitor %+v", r, want)
	}
	// klik di tengah layar mengenai desktop, bukan overlay
	if at := windowAt((r.L+r.R)/2, (r.T+r.B)/2); at == w.hwnd {
		t.Error("overlay menangkap klik di titik tengahnya")
	}
	// ukurannya berubah (resolusi / monitor berganti): kembali menutup semua monitor
	procSetWindowPos.Call(w.hwnd, 0, uintptr(r.L), uintptr(r.T), 10, 10, 0x0010|0x0004) // NOACTIVATE|NOZORDER
	waitUntil("overlay menutup semua monitor lagi", t, func() bool {
		var now ovRect
		ovRectOf.Call(w.hwnd, uintptr(unsafe.Pointer(&now)))
		return now == virtualScreen()
	})
}

// Jendela always-on-top yang dibuka selama mode privasi tertutup lagi, juga bila di antaranya ada banyak jendela
// tersembunyi (mis. tooltip program lain).
func TestPrivacyStaysAboveManyWindows(t *testing.T) {
	h := privTestHost(t)
	w := showTestOverlay(t, h, overlaySpec{BG: "#000000", FG: "#FFFFFF"})
	runtime.LockOSThread() // jendela milik thread yang membuatnya
	defer runtime.UnlockOSThread()
	var made []uintptr
	defer func() {
		for _, hwnd := range made {
			procDestroyWindow.Call(hwnd)
		}
	}()
	mk := func(style uintptr) uintptr {
		hwnd, _, err := procCreateWindowEx.Call(0x8|0x80|0x8000000 /* TOPMOST|TOOLWINDOW|NOACTIVATE */, uintptr(unsafe.Pointer(utf16("STATIC"))), 0, 0x80000000|style, 0, 0, 1, 1, 0, 0, 0, 0)
		if hwnd == 0 {
			t.Fatal(err)
		}
		made = append(made, hwnd)
		return hwnd
	}
	for range 80 {
		mk(0)
	}
	top := mk(0x10000000) // WS_VISIBLE
	waitUntil("overlay kembali di atas jendela always-on-top", t, func() bool {
		for a, _, _ := ovNear.Call(top, 3); a != 0; a, _, _ = ovNear.Call(a, 3) { // GW_HWNDPREV
			if a == w.hwnd {
				return true
			}
		}
		return false
	})
}

// closingScreen menutup sesi yang memintanya selagi jendelanya dibuat.
type closingScreen struct {
	fakeScreen
	close func()
}

func (c *closingScreen) show(sp overlaySpec) (uint64, bool, error) {
	c.close()
	return c.fakeScreen.show(sp)
}

// Sesi yang diakhiri selagi overlay-nya masih dibuat: overlay hanya ditahan bila alasannya membolehkan sambung ulang.
func TestPrivacySessionClosedWhileShowing(t *testing.T) {
	t.Setenv("AppData", t.TempDir()) // setPrivacy membaca config
	for reason, wait := range map[string]bool{"diputus dari PC ini": false, byeSuspend: false, "koneksi failed": true} {
		for i := range 10 { // urutan pelepasan dari Close dan dari setPrivacy tidak tentu
			pc, err := webrtc.NewPeerConnection(webrtc.Configuration{})
			if err != nil {
				t.Fatal(err)
			}
			scr := &closingScreen{}
			h := &Host{cfg: &Config{}, sessions: map[string]*Session{}, priv: newPrivOwners(scr)}
			h.priv.after = func(time.Duration, func()) {}
			s := &Session{h: h, sid: "sesi-tutup", pc: pc, input: NewInput(nil, nil)}
			scr.close = func() { s.Close(reason, false) }
			s.onCtrl([]byte(`{"t":"privacy","on":true,"spec":{"bg":"#000000","fg":"#FFFFFF"}}`))
			if h.priv.active() != wait {
				t.Fatalf("%s (putaran %d): layar privasi masih ada %v, harusnya %v", reason, i, !wait, wait)
			}
		}
	}
}

// Setelan "Blokir keyboard dan mouse saat mode privasi": menyala bila config belum menyebutnya, dan pilihan di Pengaturan
// langsung berlaku serta tersimpan.
func TestPrivacyBlockSetting(t *testing.T) {
	t.Setenv("AppData", t.TempDir())
	defer privNoGuard.Store(privNoGuard.Load())
	old := &Config{ID: testHostID, Password: "sandi-uji", Key: strings.Repeat("k", 32)}
	old.save()
	h := &Host{cfg: loadConfig()}
	if h.settingsInfo()["privacyBlock"] != true {
		t.Fatal("config lama: blokir input tidak menyala secara bawaan")
	}
	for _, block := range []bool{false, true} {
		r := httptest.NewRequest("POST", "/api/local/settings", strings.NewReader(fmt.Sprintf(`{"privacyBlock":%v}`, block)))
		if msg := h.applySettings(r); msg != "" {
			t.Fatal(msg)
		}
		if privNoGuard.Load() == block || loadConfig().PrivInput == block || h.settingsInfo()["privacyBlock"] != block {
			t.Errorf("privacyBlock %v: privNoGuard %v, tersimpan %v, Pengaturan %v", block, privNoGuard.Load(), loadConfig().PrivInput, h.settingsInfo()["privacyBlock"])
		}
	}
}

func waitKilled(t *testing.T, h *Host) {
	t.Helper()
	waitUntil("pintasan darurat melepas pemiliknya, jendelanya, dan penjaga input", t, func() bool {
		return !h.priv.active() && shownOverlay() == nil && pgCur.Load() == nil
	})
}

// afterStop memajukan jam host lewat masa tolak pintasan darurat dan mencatat sesi baru sid.
func afterStop(h *Host, sid string) {
	st := h.priv.stops
	st.mu.Lock()
	st.now = func() time.Time { return time.Now().Add(privStopFor + time.Minute) }
	st.mu.Unlock()
	h.priv.opened(sid)
}

// Ganti preset memakai jendela yang sama; program lain tidak bisa menutupnya; pintasan darurat menutupnya, melepas semua
// pemilik, dan langsung berlaku untuk permintaan berikutnya; setelah masa tolaknya lewat, sesi baru bisa menyalakannya.
func TestPrivacyWindowLife(t *testing.T) {
	h := privTestHost(t)
	first := showTestOverlay(t, h, overlaySpec{BG: "#000000", FG: "#FFFFFF"})
	blue := overlaySpec{BG: "#0A2540", FG: "#8EE0FF", Title: "uji", Sub: "uji"}
	if w := showTestOverlay(t, h, blue); w != first || w.spec != blue {
		t.Fatalf("preset baru membuka jendela baru: %+v", w)
	}
	procSendMessage := ovUser32.NewProc("SendMessageW")
	procSendMessage.Call(first.hwnd, 0x0010, 0, 0) // WM_CLOSE dari program lain
	if shownOverlay() != first {
		t.Fatal("overlay bisa ditutup program lain")
	}
	procPostMessage.Call(first.hwnd, ovMsgKill, 0, 0)
	waitKilled(t, h)
	if _, _, err := h.priv.acquire("uji", "uji", blue); !isPrivStop(err) || shownOverlay() != nil || pgCur.Load() != nil {
		t.Fatalf("menyala lagi setelah pintasan darurat: %v", err)
	}
	afterStop(h, "uji")
	if w := showTestOverlay(t, h, blue); w.gen == first.gen {
		t.Error("jendela baru memakai nomor jendela lama")
	}
}

// Penjaga input ikut menyala bersama layar privasi secara bawaan, dan setelan di PC ini mencabut / memasangnya lagi
// selama layarnya tertutup.
func TestPrivacyGuardFollowsSetting(t *testing.T) {
	h := privTestHost(t)
	showTestOverlay(t, h, testBlack)
	h.priv.clear()
	g, err := startInputGuard(false, func() {})
	if err != nil {
		t.Skipf("hook input tidak bisa dipasang di mesin ini: %v", err)
	}
	g.stop()
	privNoGuard.Store(false)
	s := &Session{h: h, sid: "sesi", input: NewInput(nil, nil)}
	s.onCtrl([]byte(`{"t":"privacy","on":true,"spec":{"bg":"#000000","fg":"#FFFFFF"}}`))
	w := shownOverlay()
	if w == nil || !w.guarded.Load() || pgCur.Load() == nil {
		t.Fatalf("keyboard dan mouse fisik tidak diblokir: %+v", w)
	}
	privNoGuard.Store(true)
	privGuardChanged()
	waitUntil("blokir dicabut", t, func() bool { return !w.guarded.Load() })
	if g := pgCur.Load(); g == nil || !g.st.watch.Load() {
		t.Errorf("setelannya dimatikan: penjaga harus tetap mengawasi pintasan darurat tanpa menelan input (%+v)", g)
	}
	privNoGuard.Store(false)
	privGuardChanged()
	waitUntil("blokir dipasang lagi", t, func() bool { return w.guarded.Load() })
	s.onCtrl([]byte(`{"t":"privacy","on":false}`))
	waitUntil("tidak ada lagi yang ditelan", t, func() bool { g := pgCur.Load(); return g == nil || g.st.watch.Load() })
}

// Dimatikan dan dinyalakan lagi oleh pengontrol: penjaganya tetap yang sama, jadi catatan tombol yang sedang ditahan tidak
// hilang, dan pintasan darurat yang selesai ditekan di antara dua layar tetap bersifat akhir.
func TestPrivacyGuardSurvivesToggle(t *testing.T) {
	h := privTestHost(t)
	showTestOverlay(t, h, testBlack)
	g := pgCur.Load()
	if g == nil {
		t.Skip("hook input tidak bisa dipasang di mesin ini")
	}
	privNoGuard.Store(false)
	s := &Session{h: h, sid: "sesi", input: NewInput(nil, nil)}
	h.priv.opened("sesi")
	h.priv.clear()
	for range 5 {
		s.onCtrl([]byte(`{"t":"privacy","on":true,"spec":{"bg":"#000000","fg":"#FFFFFF"}}`))
		if shownOverlay() == nil || pgCur.Load() != g || g.st.watch.Load() {
			t.Fatalf("jendela %+v, penjaga %p (harusnya %p)", shownOverlay(), pgCur.Load(), g)
		}
		s.onCtrl([]byte(`{"t":"privacy","on":false}`))
		if shownOverlay() != nil || pgCur.Load() != g || !g.st.watch.Load() {
			t.Fatalf("setelah dimatikan: jendela %+v, penjaga %p (harusnya %p)", shownOverlay(), pgCur.Load(), g)
		}
	}
	(*g.onKill.Load())() // pintasannya dikenali hook; jendelanya sudah tidak ada
	s.onCtrl([]byte(`{"t":"privacy","on":true,"spec":{"bg":"#000000","fg":"#FFFFFF"}}`))
	if shownOverlay() != nil || h.priv.active() {
		t.Fatal("menyala lagi setelah pintasan darurat")
	}
	waitUntil("waktunya tersimpan", t, func() bool { return savedPrivStop() != 0 })
}

// Pintasan darurat yang dicatat host lain di PC ini (config yang sama) berlaku untuk permintaan berikutnya di host ini.
func TestPrivacyStoppedByOtherHost(t *testing.T) {
	t.Setenv("AppData", t.TempDir())
	scr := &fakeScreen{}
	h := &Host{cfg: &Config{}, sessions: map[string]*Session{}, priv: newPrivOwners(scr)}
	s := &Session{h: h, sid: "sesi", input: NewInput(nil, nil)}
	h.priv.opened("sesi")
	const on = `{"t":"privacy","on":true,"spec":{"bg":"#000000","fg":"#FFFFFF"}}`
	s.onCtrl([]byte(on))
	if !scr.open {
		t.Fatal("tidak menyala sebelum pintasannya ditekan")
	}
	s.onCtrl([]byte(`{"t":"privacy","on":false}`))
	other := &Host{cfg: &Config{}, sessions: map[string]*Session{}, priv: newPrivOwners(&fakeScreen{})}
	other.privacyKilled(1)
	waitUntil("host lain menyimpan waktunya", t, func() bool { return savedPrivStop() != 0 })
	// pengontrol mengganti setelan lewat sesinya: host ini menulis config-nya dari memori, yang belum tahu pintasan itu
	if msg := h.applySettings(httptest.NewRequest("POST", "/api/local/settings", strings.NewReader(`{"privacyBlock":true}`))); msg != "" {
		t.Fatal(msg)
	}
	if savedPrivStop() == 0 {
		t.Fatal("waktunya hilang setelah host ini menyimpan config-nya")
	}
	s.onCtrl([]byte(on))
	if scr.open || h.priv.active() {
		t.Fatal("menyala lagi setelah pintasan darurat di host lain")
	}
}

// Pintasan yang sudah dikenali tetap berlaku bila pesannya ke jendela hilang (pengontrol baru saja menutup jendelanya).
func TestPrivacyKillRecordedByHook(t *testing.T) {
	h := privTestHost(t)
	w := showTestOverlay(t, h, testBlack)
	g := pgCur.Load()
	if g == nil {
		t.Skip("hook input tidak bisa dipasang di mesin ini")
	}
	w.closing.Store(true)                      // seperti hide
	procPostMessage.Call(w.hwnd, 0x0012, 0, 0) // WM_QUIT: thread jendelanya tidak membaca pesan berikutnya lagi
	(*g.onKill.Load())()
	if err := h.priv.stops.refuse("lain"); !isPrivStop(err) {
		t.Fatalf("belum dicatat saat hook-nya kembali: %v", err)
	}
	waitUntil("pemiliknya dilepas", t, func() bool { return !h.priv.active() })
}

var shortcutKeys = map[uint16]string{vkLCtrl: "ControlLeft", vkLAlt: "AltLeft", vkLShift: "ShiftLeft"}

// modsDown: Ctrl, Alt, dan Shift kiri semuanya sedang ditahan (atau dilepas) menurut Windows.
func modsDown(want bool) bool {
	for vk := range shortcutKeys {
		if r, _, _ := procGetAsyncKeyState.Call(uintptr(vk)); (r&0x8000 != 0) != want {
			return false
		}
	}
	return true
}

// localMods menahan Ctrl+Alt+Shift sebagai orang di depan PC: tidak lewat sesi mana pun. Diulang seperti tombol yang
// ditahan: suntikan pertama suatu thread bisa hilang.
func localMods(t *testing.T) {
	t.Helper()
	waitUntil("pengubah orang di depan PC", t, func() bool {
		for vk := range shortcutKeys {
			sendKey(vk, 0, 0)
		}
		return modsDown(true)
	})
}

// Pintasan yang sama yang diketik pengontrol menutup layarnya saat itu juga, tanpa sampai ke Windows, dan tidak bersifat
// akhir. F12 yang diulang selama ditahan juga tidak memicu hotkey layar yang sedang ditutup.
func TestPrivacyShortcutTypedFromAfar(t *testing.T) {
	h := privTestHost(t)
	defer privSent.clear()
	for what, typed := range map[string]func(in *Input){
		"diketik": func(in *Input) {
			for _, code := range []string{"ControlLeft", "AltLeft", "ShiftLeft", "F12"} {
				in.Handle(keyMsg(code, true))
			}
		},
		"kombinasi": func(in *Input) { in.Combo([]string{"ControlLeft", "AltLeft", "ShiftLeft", "F12"}) },
	} {
		privSent.clear()
		showTestOverlay(t, h, testBlack)
		sent := ""
		in := NewInput(&Media{}, nil)
		in.viaAgent = func(d []byte) bool { sent += string(d); return true }
		in.onShortcut = h.privacyTyped
		secureNow.Store(true)
		if h.privacyTyped() || shownOverlay() == nil {
			t.Fatalf("%s: pintasannya berlaku di layar kunci / UAC", what)
		}
		secureNow.Store(false)
		typed(in)
		if shownOverlay() != nil || h.priv.active() || strings.Contains(sent, string(keyMsg("F12", true))) {
			t.Fatalf("%s: layarnya masih ada %v, dikirim %s", what, shownOverlay() != nil, sent)
		}
		if h.privacyTyped() {
			t.Fatalf("%s: F12 tetap ditahan setelah layarnya ditutup", what)
		}
	}
	if _, _, err := h.priv.acquire("uji", "uji", testBlack); err != nil || savedPrivStop() != 0 {
		t.Fatalf("pintasan dari jauh dianggap ditekan orang di depan PC: %v", err)
	}
}

// agentAttack = pengontrol yang mengetik lewat agen SYSTEM sungguhan (agentInput, di proses ini) selagi layar privasi
// menyala, dan sudah menahan Ctrl+Alt+Shift. send mengirim lewat sesinya; pesannya menunggu di antrean agen sampai flush.
// blind(true): penjaga input tidak dipanggil, seperti selama jendela Administrator ada di depan.
func agentAttack(t *testing.T) (h *Host, send func(msgs ...string), flush func(), blind func(bool)) {
	t.Helper()
	h = privTestHost(t)
	w := showTestOverlay(t, h, testBlack)
	g := pgCur.Load()
	if !w.hotkey || g == nil {
		t.Skip("hotkey atau hook input tidak bisa dipasang di mesin ini")
	}
	rd, wr := io.Pipe()
	done := make(chan struct{})
	go func() { defer close(done); agentInput(bufio.NewReader(rd), agentHello{Role: "input"}) }()
	t.Cleanup(func() {
		wr.Close() // agen melepas semua tombol yang ditekannya
		<-done
		for vk := range shortcutKeys {
			sendKey(vk, 0, kUp)
		}
		sendKey(vkF12, 0, kUp)
		privSent.clear()
	})
	var queue []string
	in := NewInput(&Media{}, nil)
	in.viaAgent = func(d []byte) bool { queue = append(queue, string(d)); return true }
	in.onShortcut = h.privacyTyped
	send = func(msgs ...string) {
		for _, m := range msgs {
			in.Handle([]byte(m))
		}
	}
	flush = func() {
		for _, line := range queue {
			io.WriteString(wr, line+"\n")
		}
		queue = nil
	}
	blind = func(on bool) {
		if on {
			pgCur.Store(nil)
		} else {
			pgCur.Store(g)
		}
	}
	for i := 0; !modsDown(true); i++ { // diulang: suntikan pertama suatu thread bisa hilang
		if i == 50 {
			t.Skip("SendInput tidak berlaku di mesin ini (tanpa desktop interaktif)")
		}
		for _, code := range shortcutKeys {
			send(string(keyMsg(code, true)))
		}
		flush()
		time.Sleep(20 * time.Millisecond)
	}
	return h, send, flush, blind
}

// localShortcut menekan F12 dengan Ctrl+Alt+Shift seperti orang di depan PC, dan memeriksa bahwa pintasannya bersifat akhir.
func localShortcut(t *testing.T, h *Host) {
	t.Helper()
	localMods(t)
	waitUntil("hotkey-nya terpicu", t, func() bool { sendKey(vkF12, 0, 0); return shownOverlay() == nil })
	wantFinal(t, h)
}

func wantFinal(t *testing.T, h *Host) {
	t.Helper()
	waitKilled(t, h)
	waitUntil("waktunya tersimpan", t, func() bool { return savedPrivStop() != 0 })
	if _, _, err := h.priv.acquire("uji", "uji", testBlack); !isPrivStop(err) {
		t.Fatalf("pintasan orang di depan PC dianggap diketik pengontrol: %v", err)
	}
}

// F12 saja dari jauh tidak menutup layarnya, dan pintasan orang di depan PC sesudahnya, yang tidak terlihat penjaga,
// bersifat akhir.
func TestPrivacyHotkeyAfterInjectedF12(t *testing.T) {
	h, send, flush, blind := agentAttack(t)
	for _, code := range shortcutKeys {
		send(string(keyMsg(code, false)))
	}
	for range 3 {
		send(`["k","F12",1]`, `["k","F12",0]`)
	}
	flush()
	waitUntil("dilepas pengontrol", t, func() bool { return modsDown(false) })
	if shownOverlay() == nil {
		t.Fatal("F12 saja menutup layarnya")
	}
	blind(true)
	localShortcut(t, h)
}

// Pengontrol melepas pengubahnya tanpa terlihat penjaga dan orang di depan PC menekannya. F12 pengontrol masih menunggu di
// antrean agen selagi host sudah mencatat seluruh pintasannya: hotkey yang dipicunya memakai pengubah orang itu.
func TestPrivacyHotkeyWithLocalModifiers(t *testing.T) {
	h, send, flush, blind := agentAttack(t)
	blind(true)
	for _, code := range shortcutKeys {
		send(string(keyMsg(code, false)))
	}
	flush()
	waitUntil("dilepas pengontrol", t, func() bool { return modsDown(false) })
	localMods(t)
	blind(false)
	for _, code := range []string{"F12", "MetaLeft", "ControlLeft", "AltLeft", "ShiftLeft", "F12"} {
		send(string(keyMsg(code, true)))
	}
	flush()
	wantFinal(t, h)
}

// Agen membuang tekanan yang dicatat host (baris terlalu panjang, atau antreannya penuh): menurut catatan pengubahnya
// ditahan, padahal tidak. F12 pengontrol lalu menutup layarnya saat itu juga, seperti "Tidak ada"; ia tidak menunggu sampai
// orang di depan PC menahan pengubahnya, dan pintasan orang itu tetap bersifat akhir.
func TestPrivacyHotkeyAfterLostPresses(t *testing.T) {
	h, send, flush, blind := agentAttack(t)
	blind(true)
	for _, code := range shortcutKeys {
		send(string(keyMsg(code, false)), `["k","`+code+`",1,"`+strings.Repeat("x", 65536)+`"]`)
	}
	flush()
	waitUntil("dilepas pengontrol", t, func() bool { return modsDown(false) })
	blind(false)
	send(`["k","F12",1]`, `["k","F12",0]`)
	flush()
	if shownOverlay() != nil || savedPrivStop() != 0 {
		t.Fatalf("layarnya masih ada %v, dicatat akhir %v", shownOverlay() != nil, savedPrivStop() != 0)
	}
	showTestOverlay(t, h, testBlack)
	localShortcut(t, h)
}

// Hotkey-nya dipakai program lain dan blokir input dimatikan: penjaga hanya mengawasi, dan pengontrol tidak diberi tahu
// bahwa input diblokir.
func TestPrivacyGuardWatchesWithoutHotkey(t *testing.T) {
	h := privTestHost(t)
	showTestOverlay(t, h, testBlack)
	h.priv.clear()
	waitUntil("overlay percobaan melepas hotkey-nya", t, func() bool { return shownOverlay() == nil })
	runtime.LockOSThread() // hotkey milik thread yang mendaftarkannya
	defer runtime.UnlockOSThread()
	if r, _, err := ovHotkey.Call(0, 7, 0x4000|0x0001|0x0002|0x0004, 0x7B); r == 0 {
		t.Skipf("pintasannya sudah dipakai program lain di mesin ini: %v", err)
	}
	defer ovUser32.NewProc("UnregisterHotKey").Call(0, 7)
	blocked, _, err := h.priv.acquire("uji", "uji", testBlack)
	if err != nil {
		t.Fatal(err)
	}
	if g := pgCur.Load(); g == nil || !g.st.watch.Load() || blocked {
		t.Fatalf("penjaga %+v, dilaporkan memblokir %v", g, blocked)
	}
}

// Kode pemilik dan tanda sambung ulang sampai ke daftar pemilik lewat pesan pengontrol yang sebenarnya.
func TestPrivacyOwnerThroughSession(t *testing.T) {
	h := privTestHost(t)
	showTestOverlay(t, h, testBlack)
	h.priv.clear()
	on := func(sid, more string) *Session {
		s := &Session{h: h, sid: sid, input: NewInput(nil, nil)}
		s.onCtrl([]byte(`{"t":"privacy","on":true,"spec":{"bg":"#000000","fg":"#FFFFFF"},"owner":"` + keyA + `"` + more + `}`))
		return s
	}
	on("s1", "")
	w := shownOverlay()
	on("s2", `,"again":true`)
	if h.priv.ended("s1", "diputus dari PC ini"); shownOverlay() != w || h.priv.has("s1") || !h.priv.has("s2") {
		t.Fatal("sesi kedua dari pengontrol yang sama tidak mengambil alih kepemilikan")
	}
	procPostMessage.Call(w.hwnd, ovMsgKill, 0, 0)
	waitKilled(t, h)
	if on("s3", `,"again":true`); shownOverlay() != nil {
		t.Fatal("sambung ulang menyalakan lagi layar yang dimatikan orang di depan PC")
	}
	if on("s3", ""); shownOverlay() != nil {
		t.Fatal("permintaan tanpa tanda sambung ulang menyalakannya lagi")
	}
	afterStop(h, "s4")
	if on("s4", ""); shownOverlay() == nil {
		t.Fatal("sesi baru setelah masa tolaknya lewat ditolak")
	}
}

// Pengontrol yang mengulang permintaannya terus-menerus tidak pernah menang dari pintasan darurat.
func TestPrivacyKillBeatsRepeatedRequests(t *testing.T) {
	h := privTestHost(t)
	w := showTestOverlay(t, h, testBlack)
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		s := &Session{h: h, sid: "uji", input: NewInput(nil, nil)}
		for {
			select {
			case <-stop:
				return
			default:
				s.onCtrl([]byte(`{"t":"privacy","on":true,"spec":{"bg":"#000000","fg":"#FFFFFF"},"owner":"` + keyB + `"}`))
			}
		}
	}()
	time.Sleep(50 * time.Millisecond)
	procPostMessage.Call(w.hwnd, ovMsgKill, 0, 0)
	waitUntil("pintasan darurat berlaku", t, func() bool { return !h.priv.active() })
	time.Sleep(300 * time.Millisecond)
	close(stop)
	<-done
	if now := shownOverlay(); now != nil || h.priv.active() || pgCur.Load() != nil {
		t.Fatalf("menyala lagi: jendela %+v, aktif %v", now, h.priv.active())
	}
}

// PC lain yang menyebut ID PC ini sebagai ID-nya tidak membuat mode privasi di sini ditolak; hanya sesi dari PC ini
// sendiri yang ditolak.
func TestPrivacySelfFromCaller(t *testing.T) {
	setVar(t, &configPathOverride, filepath.Join(t.TempDir(), "config.json")) // pintasan darurat yang pernah ditekan di PC ini tidak ikut
	outgoing.set(t, testHostID)
	t.Cleanup(func() { outgoing.set(t, "") })
	for caller, want := range map[string]bool{"": true, "555666777": true, testHostID: false} {
		h := &Host{cfg: &Config{ID: testHostID}, sessions: map[string]*Session{}, priv: newPrivOwners(&fakeScreen{})}
		s := &Session{h: h, sid: "sesi", caller: caller, input: NewInput(nil, nil)}
		s.onCtrl([]byte(`{"t":"privacy","on":true,"spec":{"bg":"#000000","fg":"#FFFFFF"}}`))
		if h.priv.has("sesi") != want {
			t.Errorf("pemanggil %q: menyala %v, harusnya %v", caller, !want, want)
		}
	}
}

// needGDI memanggil p dan menghentikan tes dengan nama panggilannya bila gagal: mesin yang kehabisan objek tidak boleh
// terlihat seperti tata letak yang salah. Tanpa penanda di bawah, variabel yang alamatnya dikirim tetap di stack goroutine,
// yang bisa dipindahkan sebelum Windows memakainya.
//
//go:uintptrescapes
func needGDI(t *testing.T, p *windows.LazyProc, a ...uintptr) uintptr {
	t.Helper()
	r, _, err := p.Call(a...)
	if r == 0 {
		t.Fatalf("%s gagal: %v (%s)", p.Name, err, guiCount())
	}
	return r
}

// drawingDC = DC dengan DIB 32 bit W x H milik tes ini; pix = memorinya (0x00RRGGBB, baris teratas lebih dulu), jadi
// kedalaman warna layar dan jendela lain tidak ikut menentukan. Goroutine-nya tetap di satu thread sampai tes selesai:
// GDI menunda perintah gambar dalam antrean per thread, dan GdiFlush, yang wajib dipanggil sebelum pix dibaca, hanya
// menjalankan antrean thread pemanggilnya.
func drawingDC(t *testing.T, W, H int) (dc uintptr, pix []uint32) {
	t.Helper()
	runtime.LockOSThread()
	t.Cleanup(runtime.UnlockOSThread)
	probe, _, err := procCreateWindowEx.Call(0, uintptr(unsafe.Pointer(utf16("STATIC"))), 0, 0x80000000 /* WS_POPUP */, 0, 0, 1, 1, 0, 0, 0, 0)
	if probe == 0 && guiObjects(1) < 1000 { // bukan karena objek USER proses ini habis
		t.Skipf("jendela uji tidak bisa dibuat (mesin tanpa desktop): %v", err)
	}
	procDestroyWindow.Call(probe)
	info := struct {
		Size                     uint32
		W, H                     int32
		Planes, Bits             uint16
		Compression, SizeImage   uint32
		XPerMeter, YPerMeter     int32
		ColorsUsed, ColorsNeeded uint32
	}{Size: 40, W: int32(W), H: -int32(H), Planes: 1, Bits: 32} // H negatif: baris teratas lebih dulu
	dc = needGDI(t, ovGdi32.NewProc("CreateCompatibleDC"), 0)
	t.Cleanup(func() { ovGdi32.NewProc("DeleteDC").Call(dc) })
	var bits unsafe.Pointer
	bmp := needGDI(t, ovGdi32.NewProc("CreateDIBSection"), dc, uintptr(unsafe.Pointer(&info)), 0, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if bits == nil {
		t.Fatalf("CreateDIBSection berhasil menurut Windows, tapi tidak memberi alamat memorinya (%s)", guiCount())
	}
	was := needGDI(t, ovSelect, dc, bmp)
	t.Cleanup(func() { ovSelect.Call(dc, was); ovDelete.Call(bmp) })
	return dc, unsafe.Slice((*uint32)(bits), W*H)
}

// overlayInk menyiapkan monitor tiruan W x H; hasilnya mencatat titik teks yang tergambar di baris top sampai bottom.
func overlayInk(t *testing.T, W, H int) func(sp overlaySpec, top, bottom int) inkArea {
	t.Helper()
	dc, pix := drawingDC(t, W, H)
	flush, brush := ovGdi32.NewProc("GdiFlush"), ovGdi32.NewProc("CreateSolidBrush")
	return func(sp overlaySpec, top, bottom int) inkArea {
		t.Helper()
		bg := uint32(colorref(sp.BG))
		bg = bg&0xFF<<16 | bg&0xFF00 | bg>>16 // di memori DIB: 0x00RRGGBB
		rc := ovRect{0, 0, int32(W), int32(H)}
		br := needGDI(t, brush, colorref(sp.BG))
		needGDI(t, ovFill, dc, uintptr(unsafe.Pointer(&rc)), br)
		flush.Call()
		ovDelete.Call(br)
		if k := scanInk(pix, W, bg, 0, H); k.n != 0 {
			t.Fatalf("FillRect berhasil menurut Windows, tapi latar %s belum rata: %v", sp.BG, k)
		}
		ovDrawText(dc, rc, sp)
		flush.Call()
		return scanInk(pix, W, bg, top, bottom)
	}
}

// scanInk mencatat titik gambar selebar W di baris top sampai bottom yang warnanya bukan bg. Bila tidak ada, ia mencari di
// seluruh gambar, supaya pesan kegagalan membedakan teks di tempat lain dari teks yang tidak tergambar.
func scanInk(pix []uint32, W int, bg uint32, top, bottom int) (k inkArea) {
	H := len(pix) / W
	k.box = ovRect{int32(W), int32(H), 0, 0}
	seen := map[uint32]bool{}
	for y := top; y < bottom; y++ {
		for x, c := range pix[y*W : (y+1)*W] {
			if c &= 0xFFFFFF; c == bg {
				continue
			}
			k.n++
			k.box = ovRect{min(k.box.L, int32(x)), min(k.box.T, int32(y)), max(k.box.R, int32(x)+1), max(k.box.B, int32(y)+1)}
			if len(seen) < 5 && !seen[c] {
				seen[c] = true
				k.some = append(k.some, fmt.Sprintf("(%d,%d) #%06X", x, y, c))
			}
		}
	}
	if k.n == 0 && (top > 0 || bottom < H) {
		if all := scanInk(pix, W, bg, 0, H); all.n != 0 {
			k.elsewhere = fmt.Sprintf("tidak ada titik selain latar di baris %d sampai %d, tapi di seluruh gambar ada %v", top, bottom, all)
		}
	}
	return k
}

// inkArea = titik yang warnanya berbeda dari latar: jumlahnya, kotak yang memuat semuanya, dan contoh lima warna pertama.
// elsewhere = isi seluruh gambar bila hanya baris yang diperiksa yang kosong.
type inkArea struct {
	n         int
	box       ovRect
	some      []string
	elsewhere string
}

func (k inkArea) String() string {
	if k.elsewhere != "" {
		return k.elsewhere
	}
	if k.n == 0 {
		return "seluruh gambar berwarna latar; " + guiCount()
	}
	return fmt.Sprintf("%d titik di kotak (%d,%d)-(%d,%d), mis. %s; %s", k.n, k.box.L, k.box.T, k.box.R, k.box.B, strings.Join(k.some, ", "), guiCount())
}

// guiObjects = jumlah objek GDI (0) atau USER (1) milik proses ini.
func guiObjects(kind uintptr) int {
	r, _, _ := ovUser32.NewProc("GetGuiResources").Call(uintptr(windows.CurrentProcess()), kind)
	return int(r)
}

func guiCount() string {
	return fmt.Sprintf("objek GDI proses ini %d, USER %d", guiObjects(0), guiObjects(1))
}

// Di monitor yang tidak selebar 16:9, judul preset tidak menimpa isinya, yang mulai di 52% tinggi monitor.
func TestPrivacyTitleClearOfBody(t *testing.T) {
	for _, m := range [][2]int{{1280, 1024}, {1080, 1920}} {
		H := m[1]
		inked := overlayInk(t, m[0], H)
		for _, title := range []string{"PC ini sedang diakses dari jauh.", "Sedang mengerjakan pembaruan"} { // preset terpanjang di web/app.js
			sp := overlaySpec{BG: "#0B0F25", FG: "#FFFFFF", Title: title}
			if k := inked(sp, H/5, H*52/100); k.n == 0 {
				t.Errorf("%dx%d: judul %q tidak tergambar: %v", m[0], H, title, k)
			}
			if k := inked(sp, H*52/100, H*2/3); k.n != 0 {
				t.Errorf("%dx%d: judul %q masuk ke tempat isi: %v", m[0], H, title, k)
			}
		}
	}
}

// Judul dan isi benar-benar tergambar, dan selain itu tidak ada tulisan lain.
func TestPrivacyTextDrawn(t *testing.T) {
	const W, H = 800, 600
	inked := overlayInk(t, W, H)
	const end = H * 9 / 10
	if k := inked(overlaySpec{BG: "#000000", FG: "#FFFFFF"}, 0, H); k.n != 0 {
		t.Errorf("tanpa judul dan isi ada tulisannya: %v", k)
	}
	// teks yang ada di baris lain tidak dilaporkan sebagai gambar kosong
	if k := inked(overlaySpec{BG: "#000000", FG: "#FFFFFF", Title: "Judul"}, 0, H/5); k.n != 0 || !strings.Contains(k.String(), " titik di kotak (") {
		t.Errorf("pesan untuk baris kosong tidak menyebut tempat teksnya: %v", k)
	}
	if k := inked(overlaySpec{BG: "#0A2540", FG: "#8EE0FF", Title: "Judul"}, H/5, end); k.n == 0 {
		t.Errorf("judul tidak tergambar: %v", k)
	}
	for _, mono := range []bool{false, true} {
		if k := inked(overlaySpec{BG: "#0A2540", FG: "#8EE0FF", Sub: "Isi", Mono: mono}, H/20, end); k.n == 0 {
			t.Errorf("isi tidak tergambar (mono %v): %v", mono, k)
		}
	}
}

// Judul kiriman pengontrol boleh sampai 120 huruf: isinya mulai di bawah judul yang banyak barisnya, bukan menimpanya.
func TestPrivacyLongTitlePushesBody(t *testing.T) {
	for _, m := range [][3]int{{1280, 1024, 4}, {1080, 1920, 8}, {1920, 1080, 4}} { // lebar, tinggi, baris judul
		H := m[1]
		inked := overlayInk(t, m[0], H)
		// tanpa ganti baris di akhir: DT_CALCRECT di Windows (tidak di Wine) menghitungnya sebagai satu baris kosong lagi
		sp := overlaySpec{BG: "#0B0F25", FG: "#FFFFFF", Title: strings.TrimSpace(strings.Repeat("Mohon tunggu\n", m[2]))}
		title := inked(sp, H/5, H*9/10)
		end := int(title.box.B)
		if title.n == 0 || end <= H*52/100 {
			t.Fatalf("%dx%d: judul uji kurang panjang: %v", m[0], H, title)
		}
		sp.Sub = "Isi"
		if k := inked(sp, H/5, end); k.n != title.n {
			t.Errorf("%dx%d: isi menimpa judul: %v; judul saja: %v", m[0], H, k, title)
		}
		if k := inked(sp, end, H*9/10); k.n == 0 {
			t.Errorf("%dx%d: isi di bawah judul tidak tergambar: %v", m[0], H, k)
		}
		// gaya Terminal, isi yang panjang: juga di bawah judulnya
		sp = overlaySpec{BG: "#0B0F25", FG: "#FFFFFF", Mono: true, Title: "Judul"}
		title = inked(sp, 0, H*9/10)
		sp.Sub = strings.TrimSpace(strings.Repeat("baris isi\n", 14))
		if k := inked(sp, 0, int(title.box.B)); title.n == 0 || k.n != title.n {
			t.Errorf("%dx%d: isi gaya Terminal menimpa judul: %v; judul saja: %v", m[0], H, k, title)
		}
		if k := inked(sp, int(title.box.B), H*9/10); k.n == 0 {
			t.Errorf("%dx%d: isi gaya Terminal tidak tergambar: %v", m[0], H, k)
		}
	}
}

// Huruf yang tidak bisa dibuat (mis. objek GDI habis) diganti huruf bawaan Windows: semua teks tetap tergambar, DC kembali
// memakai huruf semula, dan log mencatatnya sekali saja.
func TestPrivacyDrawsWithoutFonts(t *testing.T) {
	const W, H = 800, 600
	inked := overlayInk(t, W, H)
	real := ovFont
	ovFont = ovGdi32.NewProc("GetStockObject") // tinggi huruf negatif bukan nomor objek bawaan: hasilnya selalu 0
	ovFontLog = sync.Once{}
	var logged lockedBuffer // goroutine dari tes sebelumnya bisa ikut mencatat
	old := log.Writer()
	log.SetOutput(&logged)
	defer func() { ovFont, ovFontLog = real, sync.Once{}; log.SetOutput(old) }()
	title := overlaySpec{BG: "#000000", FG: "#FFFFFF", Title: "Judul"}
	body := overlaySpec{BG: "#000000", FG: "#FFFFFF", Sub: "Isi"}
	if k := inked(title, H/5, H*52/100); k.n == 0 {
		t.Errorf("judul tidak tergambar: %v", k)
	}
	if k := inked(body, H*52/100, H); k.n == 0 {
		t.Errorf("isi tidak tergambar: %v", k)
	}
	if n := strings.Count(logged.String(), "tidak bisa dibuat"); n != 1 {
		t.Errorf("dicatat %d kali, harusnya sekali: %q", n, logged.String())
	}

	dc, pix := drawingDC(t, W, H)
	current := func() uintptr { r, _, _ := ovGdi32.NewProc("GetCurrentObject").Call(dc, 6); return r } // OBJ_FONT
	// hanya isinya, di latar hitam
	plainFont := func() inkArea {
		clear(pix)
		ovDrawText(dc, ovRect{0, 0, W, H}, body)
		ovGdi32.NewProc("GdiFlush").Call()
		return scanInk(pix, W, 0, 0, H)
	}
	stock := plainFont() // DC baru: huruf bawaan Windows
	mine := needGDI(t, real, 120, 0, 0, 0, 400, 0, 0, 0, 1, 0, 0, 0, 0, uintptr(unsafe.Pointer(utf16("Arial"))))
	was := needGDI(t, ovSelect, dc, mine)
	defer func() { ovSelect.Call(dc, was); ovDelete.Call(mine) }()
	// huruf besar yang masih terpilih (mis. huruf judul) tidak ikut dipakai: hanya ujung atas hurufnya yang akan terlihat
	if k := plainFont(); stock.n == 0 || k.n != stock.n || k.box != stock.box {
		t.Errorf("isinya tidak memakai huruf bawaan Windows: %v; harusnya %v", k, stock)
	}
	for name, proc := range map[string]*windows.LazyProc{"tanpa huruf": ovFont, "biasa": real} {
		ovFont = proc
		if ovDrawText(dc, ovRect{0, 0, W, H}, title); current() != mine {
			t.Errorf("%s: DC tidak kembali memakai huruf semula", name)
		}
	}

	// ovDraw meratakan latarnya di seluruh jendela sebelum teksnya
	vs := virtualScreen()
	hwnd := needGDI(t, ovUser32.NewProc("CreateWindowExW"), 0, uintptr(unsafe.Pointer(utf16("STATIC"))), 0, 0x80000000 /* WS_POPUP */, uintptr(vs.L), uintptr(vs.T), 64, 64, 0, 0, 0, 0)
	defer procDestroyWindow.Call(hwnd)
	ovDraw(dc, hwnd, overlaySpec{BG: "#0A2540", FG: "#8EE0FF"})
	ovGdi32.NewProc("GdiFlush").Call()
	if c := pix[0] & 0xFFFFFF; c != 0x0A2540 {
		t.Errorf("latar #0A2540 digambar #%06X (%s)", c, guiCount())
	}
}

// Pemandangannya tampil utuh di tiap monitor: tiap titik gambar menjadi kotak z x z piksel, dari pojok kiri atas monitornya.
func TestSceneOnScreen(t *testing.T) {
	vs := virtualScreen()
	W, H := int(vs.R-vs.L), int(vs.B-vs.T)
	dc, pix := drawingDC(t, W, H)
	for i := range pix {
		pix[i] = 0x123456
	}
	hwnd := needGDI(t, ovUser32.NewProc("CreateWindowExW"), 0, uintptr(unsafe.Pointer(utf16("STATIC"))), 0, 0x80000000 /* WS_POPUP */, uintptr(vs.L), uintptr(vs.T), 64, 64, 0, 0, 0, 0)
	defer procDestroyWindow.Call(hwnd)
	sp := overlaySpec{BG: "#000000", FG: "#FFFFFF", Title: "This PC is out of range.", Sub: "Estimated landing: soon.", Scene: "angkasa", EN: true}
	const at = 4321 * time.Millisecond
	begin := time.Now()
	buf := ovScene(dc, hwnd, sp, at, begin, nil)
	if buf == nil {
		t.Fatalf("Windows menolak gambarnya (%s)", guiCount())
	}
	t.Logf("menggambarnya di layar %dx%d butuh %v", W, H, time.Since(begin))
	if again := ovScene(dc, hwnd, sp, at, begin, buf); &again[0] != &buf[0] {
		t.Error("penampung gambarnya dibuat lagi")
	}
	ovGdi32.NewProc("GdiFlush").Call()
	for _, m := range listMonitors() {
		z, gw, gh := sceneGrid(int(m.W), int(m.H))
		want := make([]uint32, gw*gh)
		drawScene(want, sp.Scene, gw, gh, int(at.Milliseconds()), sceneText{Title: sp.Title, Sub: sp.Sub})
		bad := 0
		for y := range int(m.H) {
			row := pix[(int(m.Y-vs.T)+y)*W+int(m.X-vs.L):]
			for x := range int(m.W) {
				if row[x]&0xFFFFFF != want[y/z*gw+x/z] {
					if bad++; bad == 1 {
						t.Errorf("monitor %+v: titik %d,%d = #%06X, harusnya #%06X", m, x, y, row[x]&0xFFFFFF, want[y/z*gw+x/z])
					}
				}
			}
		}
		if bad > 0 {
			t.Errorf("monitor %+v: %d titik salah", m, bad)
		}
	}
}

// Pemandangan bergerak sendiri selama tampil, dan berhenti begitu diganti layar hitam; jendelanya tetap tidak ikut tertangkap.
func TestSceneMoves(t *testing.T) {
	h := privTestHost(t)
	w := showTestOverlay(t, h, overlaySpec{BG: "#000000", FG: "#FFFFFF", Scene: "hujan"})
	vs := virtualScreen()
	W, H := int(vs.R-vs.L), int(vs.B-vs.T)
	dc, pix := drawingDC(t, W, H)
	getDC, releaseDC, blit := ovUser32.NewProc("GetDC"), ovUser32.NewProc("ReleaseDC"), ovGdi32.NewProc("BitBlt")
	look := func() []uint32 {
		src, _, _ := getDC.Call(w.hwnd)
		defer releaseDC.Call(w.hwnd, src)
		blit.Call(dc, 0, 0, uintptr(W), uintptr(H), src, 0, 0, 0x00CC0020)
		ovGdi32.NewProc("GdiFlush").Call()
		return slices.Clone(pix)
	}
	black := func(p []uint32) bool { return !slices.ContainsFunc(p, func(c uint32) bool { return c&0xFFFFFF != 0 }) }
	first := look()
	if black(first) {
		t.Skip("isi jendela berlapis tidak bisa dibaca di mesin ini")
	}
	waitUntil("gambarnya bergerak", t, func() bool { return !slices.Equal(look(), first) })
	var affinity uint32
	ovAffinOf.Call(w.hwnd, uintptr(unsafe.Pointer(&affinity)))
	if affinity != wdaExcludeFromCapture {
		t.Errorf("jendelanya ikut tertangkap: affinity %#x", affinity)
	}
	if _, _, err := h.priv.acquire("uji", "uji", overlaySpec{BG: "#000000", FG: "#FFFFFF"}); err != nil {
		t.Fatal(err)
	}
	waitUntil("layarnya hitam", t, func() bool { return black(look()) })
	for range 10 {
		if time.Sleep(50 * time.Millisecond); !black(look()) {
			t.Fatal("pemandangannya masih digambar sesudah diganti layar hitam")
		}
	}
}

// "Gelapkan layar" dan "Matikan layar" sungguh hitam: tidak ada satu titik pun yang digambar di atasnya.
func TestBlackOverlayIsBlack(t *testing.T) {
	const W, H = 640, 360
	dc, pix := drawingDC(t, W, H)
	vs := virtualScreen()
	hwnd := needGDI(t, ovUser32.NewProc("CreateWindowExW"), 0, uintptr(unsafe.Pointer(utf16("STATIC"))), 0, 0x80000000 /* WS_POPUP */, uintptr(vs.L), uintptr(vs.T), W, H, 0, 0, 0, 0)
	defer procDestroyWindow.Call(hwnd)
	ink := func(sp overlaySpec) (n int) {
		for i := range pix {
			pix[i] = 0x123456
		}
		ovDraw(dc, hwnd, sp)
		ovGdi32.NewProc("GdiFlush").Call()
		for _, p := range pix {
			if p&0xFFFFFF != 0 {
				n++
			}
		}
		return n
	}
	for _, sp := range []overlaySpec{{BG: "#000000", FG: "#FFFFFF"}, {BG: "#000000", FG: "#FFFFFF", Dark: true, EN: true}, {BG: "#000000", FG: "#FFFFFF", Mono: true}} {
		if n := ink(sp); n != 0 {
			t.Errorf("%+v: %d titik tidak hitam (%s)", sp, n, guiCount())
		}
	}
	if ink(overlaySpec{BG: "#000000", FG: "#FFFFFF", Title: "Lagi AFK, ngopi dulu."}) == 0 {
		t.Errorf("preset yang bertulisan kosong (%s)", guiCount())
	}
}

// Monitornya mati selama "Matikan layar" tampil, dan disuruh menyala lagi begitu layarnya dibuka, dengan cara apa pun: pengontrol
// memilih "Tidak ada" atau preset lain, sesinya berakhir, atau orang di depan PC menekan pintasan daruratnya.
func TestDarkFollowsOverlay(t *testing.T) {
	m, w := newSwitch(t)
	setVar(t, &monitors, m)
	h := privTestHost(t)
	dark := overlaySpec{BG: "#000000", FG: "#FFFFFF", Dark: true}
	want := ""
	add := func(s string) string { want = strings.TrimSpace(want + " " + s); return want }
	for name, end := range map[string]func(){
		"Tidak ada":         func() { h.priv.off("uji", "uji") },
		"Gelapkan layar":    func() { h.priv.acquire("uji", "uji", overlaySpec{BG: "#000000", FG: "#FFFFFF"}) },
		"sesinya berakhir":  func() { h.priv.ended("uji", "diputus dari PC ini") },
		"diketik dari jauh": func() { h.priv.kill(0) },
	} {
		ov := showTestOverlay(t, h, dark)
		w.idle(m, name+": dimatikan", add("mati"))
		send := ovUser32.NewProc("SendMessageW")
		send.Call(ov.hwnd, 0x007E, 0, 0) // WM_DISPLAYCHANGE
		w.idle(m, name+": layarnya berubah", add("ubah"))
		end()
		w.idle(m, name+": dinyalakan", add("nyala"))
		h.priv.clear()
	}
	onOverlayKilled = nil // pintasan darurat di bawah tidak dicatat
	ov := showTestOverlay(t, h, dark)
	w.idle(m, "pintasan darurat: dimatikan", add("mati"))
	procPostMessage.Call(ov.hwnd, ovMsgKill, 0, 0)
	w.idle(m, "pintasan darurat: dinyalakan", add("nyala"))
	h.priv.clear()
	showTestOverlay(t, h, overlaySpec{BG: "#000000", FG: "#FFFFFF"})
	h.priv.clear()
	w.idle(m, "Gelapkan layar tidak menyentuh monitornya", want)
}

// "Tetap menyala setelah sesi": jendelanya tidak pernah ditutup sesudah sesinya berakhir, dan monitornya tetap mati. Sesi berikutnya dikabari dan
// bisa membukanya, dan FarGrip yang dimulai ulang memasang layar yang sama lagi.
func TestPrivacyKeepsWindow(t *testing.T) {
	m, w := newSwitch(t)
	setVar(t, &monitors, m)
	h := privTestHost(t)
	showTestOverlay(t, h, testBlack)
	h.priv.clear()
	var said []map[string]any
	session := func(sid string) *Session {
		return &Session{h: h, sid: sid, media: &Media{}, input: NewInput(&Media{}, nil), sendFn: func(v any) { said = append(said, v.(map[string]any)) }}
	}
	const on = `{"t":"privacy","on":true,"spec":{"bg":"#000000","fg":"#FFFFFF","title":"","sub":"","mono":false,"dark":true,"lang":"en","id":"off","keep":true}}`
	session("s1").onCtrl([]byte(on))
	ov := shownOverlay()
	if r := said[len(said)-1]; ov == nil || r["ok"] != true || time.Since(time.UnixMilli(r["at"].(int64))) > time.Minute {
		t.Fatalf("tidak menyala: %v", r)
	}
	w.idle(m, "dimatikan", "mati")
	h.priv.ended("s1", "client keluar")
	session("s2").onCtrl([]byte(`{"t":"privacy","on":false,"end":true}`)) // sesi yang tidak menyalakannya selesai
	h.priv.ended("s2", "client keluar")
	time.Sleep(300 * time.Millisecond)
	if shownOverlay() != ov {
		t.Fatal("jendelanya ditutup bersama sesinya")
	}
	w.idle(m, "sesudah sesinya", "mati")
	next := session("s3")
	if next.sendInfo(); said[len(said)-1]["kept"] != "off" {
		t.Fatalf("sesi berikutnya tidak dikabari: %v", said[len(said)-1])
	}
	next.onCtrl([]byte(on))
	if shownOverlay() != ov {
		t.Fatal("jendelanya diganti, desktopnya sempat terlihat")
	}
	next.sendInfo()
	if _, left := said[len(said)-1]["kept"]; left {
		t.Error("masih dianggap tertinggal selagi sesi ini memegangnya")
	}
	env := h.priv.handOver()
	next.onCtrl([]byte(`{"t":"privacy","on":false}`))
	if shownOverlay() != nil || h.priv.active() {
		t.Fatal("tidak bisa dimatikan sesi berikutnya")
	}
	w.idle(m, "dimatikan dari sesi berikutnya", "mati nyala")

	k, v, _ := strings.Cut(strings.Join(env, ""), "=")
	t.Setenv(k, v)
	h.priv = newPrivOwners(winScreen{}) // proses yang baru
	h.priv.takeOver()
	if ov := shownOverlay(); ov == nil || !ov.spec.Dark || !bool(ov.spec.EN) || !h.priv.active() {
		t.Fatal("tidak dipasang lagi sesudah FarGrip dimulai ulang")
	}
	w.idle(m, "sesudah dimulai ulang", "mati nyala mati")
	h.priv.clear()
	w.idle(m, "ditutup", "mati nyala mati nyala")
}

// Sesudah semua sesinya selesai jendela yang tetap menyala berhenti tembus klik, dan klik atau sentuhan di sana membuka layarnya bila
// pengontrolnya memilih begitu. PC-nya dikunci lebih dulu bila diminta. Sesi berikutnya bekerja menembusnya lagi.
func TestPrivacyTouchWindow(t *testing.T) {
	h := privTestHost(t)
	onOverlayTouched = h.priv.touched
	t.Cleanup(func() { onOverlayTouched = nil })
	h.priv.safe = func() bool { return true } // privTestHost tidak memblokir input mesin uji
	var order []string // hanya disentuh pemegang h.priv.mu, dan sesudah jendelanya hilang
	h.priv.lock = func() {
		if shownOverlay() == nil {
			order = append(order, "terlambat")
		}
		order = append(order, "kunci")
	}
	sp := overlaySpec{BG: "#000000", FG: "#FFFFFF", Scene: "akuarium", Keep: true, Touch: true}
	w := showTestOverlay(t, h, sp)
	through := func() bool {
		style, _, _ := procGetWindowLongPtr.Call(w.hwnd, ^uintptr(19)) // GWL_EXSTYLE (-20)
		if style&0x08080088 != 0x08080088 {
			t.Errorf("gaya jendelanya ikut berubah: %#x", style)
		}
		return style&ovThrough != 0
	}
	vs := virtualScreen()
	x, y := (vs.L+vs.R)/2, (vs.T+vs.B)/2
	if !through() || windowAt(x, y) == w.hwnd {
		t.Fatal("tidak tembus klik selama sesinya")
	}
	if !h.priv.holdLock() {
		t.Fatal("dikunci selagi layarnya tetap menyala")
	}
	h.priv.ended("uji", "client keluar")
	waitUntil("klik berhenti di jendelanya", t, func() bool { return !through() && windowAt(x, y) == w.hwnd })
	h.priv.opened("berikutnya")
	waitUntil("tembus klik lagi untuk sesi berikutnya", t, func() bool { return through() && windowAt(x, y) != w.hwnd })
	h.priv.ended("berikutnya", "client keluar")
	waitUntil("klik berhenti lagi", t, func() bool { return !through() })
	procPostMessage.Call(w.hwnd, 0x0200, 0, 0) // WM_MOUSEMOVE: gerak saja
	time.Sleep(300 * time.Millisecond)
	if shownOverlay() != w || len(order) != 0 {
		t.Fatalf("dibuka oleh gerak mouse: %v", order)
	}
	procPostMessage.Call(w.hwnd, 0x0201, 0, 0) // WM_LBUTTONDOWN
	waitUntil("layarnya terbuka", t, func() bool { return shownOverlay() == nil && !h.priv.active() })
	if strings.Join(order, " ") != "kunci" {
		t.Errorf("urutannya %v, harusnya dikunci sebelum jendelanya hilang", order)
	}
	// yang tetap menyala seterusnya: kliknya berhenti di sana, tanpa membukanya
	sp.Touch = false
	w = showTestOverlay(t, h, sp)
	h.priv.ended("uji", "client keluar")
	waitUntil("klik berhenti di jendelanya", t, func() bool { return !through() })
	procPostMessage.Call(w.hwnd, 0x0201, 0, 0)
	time.Sleep(300 * time.Millisecond)
	if shownOverlay() != w {
		t.Fatal("dibuka padahal harus tetap menyala")
	}
}

// Penonton lain dihitung menurut pengontrolnya: sambungan lama pengontrol yang sama, sesi yang belum tersambung, dan Terminal tidak termasuk.
func TestViewersBut(t *testing.T) {
	h := &Host{cfg: &Config{}, sessions: map[string]*Session{}}
	add := func(sid, back string, up bool) *Session {
		s := &Session{h: h, sid: sid}
		s.up.once.Store(up)
		h.ends().opened(sid, back, s, nil, func() { h.sessions[sid] = s })
		return s
	}
	a := add("a", "", true)
	again := add("a2", "a", true) // pengontrol yang sama, menyambung ulang
	h.sessions["a"] = a
	add("b", "", false)
	if x, y := h.viewersBut(a), h.viewersBut(again); y != 0 {
		t.Errorf("tanpa penonton lain: %d dan %d", x, y)
	}
	c := add("c", "", true)
	term := add("t", "", true)
	term.term = &termSess{}
	if n, m := h.viewersBut(again), h.viewersBut(c); n != 1 || m < 1 {
		t.Errorf("dua pengontrol: %d dan %d", n, m)
	}
}

// Layar privasi yang dibuka, digambar ulang, dan ditutup berkali-kali tidak menghabiskan objek GDI dan USER proses ini
// (batas Windows 10.000), baik ditutup pengontrol maupun dengan pintasan darurat, yang juga melepas hook-nya.
func TestPrivacyWindowLeaksNoObjects(t *testing.T) {
	h := privTestHost(t)
	sp := overlaySpec{BG: "#0B0F25", FG: "#FFFFFF", Title: "PC ini sedang diakses dari jauh.", Sub: "Mohon jangan disentuh."}
	showTestOverlay(t, h, sp)
	h.priv.clear()
	onOverlayKilled = nil // pintasan darurat di bawah tidak dicatat
	scr := winScreen{}
	t.Cleanup(scr.hide) // bila berhenti di tengah: jendela ini tidak punya pemilik yang menutupnya
	open := func() *overlayWin {
		t.Helper()
		if _, _, err := scr.show(sp); err != nil {
			t.Fatalf("overlay tidak bisa dipasang: %v (%s)", err, guiCount())
		}
		return shownOverlay()
	}
	cycles := func(n int, close func(w *overlayWin)) {
		t.Helper()
		for i := range n {
			w := open()
			if w == nil {
				t.Fatalf("putaran %d: overlay tidak ada (%s)", i, guiCount())
			}
			if close(w); shownOverlay() != nil {
				t.Fatalf("putaran %d: overlay tidak tertutup (%s)", i, guiCount())
			}
		}
	}
	hide := func(*overlayWin) { scr.hide() }
	kill := func(w *overlayWin) { procPostMessage.Call(w.hwnd, ovMsgKill, 0, 0); w.wait() }
	send, updateRect := ovUser32.NewProc("SendMessageW"), ovUser32.NewProc("GetUpdateRect")
	repaints := func(n int) {
		t.Helper()
		w := open()
		for range n {
			send.Call(w.hwnd, ovMsgSpec, 0, 0) // seperti ganti preset
			procUpdateWindow.Call(w.hwnd)
			waitUntil("overlay digambar ulang", t, func() bool { r, _, _ := updateRect.Call(w.hwnd, 0, 0); return r == 0 })
		}
		scr.hide()
	}
	const slack = 20 // jauh di bawah satu objek per putaran
	steady := func(what string, n int, run func(n int)) {
		t.Helper()
		run(10) // yang dibuat Windows sekali per proses (huruf, tema) tidak ikut dihitung
		time.Sleep(100 * time.Millisecond)
		gdi, user := guiObjects(0), guiObjects(1)
		if gdi == 0 && user == 0 {
			t.Fatal("GetGuiResources tidak melaporkan objek apa pun")
		}
		run(n)
		var g, u int
		for end := time.Now().Add(3 * time.Second); ; time.Sleep(20 * time.Millisecond) { // thread jendela terakhir bisa belum selesai berakhir
			if g, u = guiObjects(0), guiObjects(1); g <= gdi+slack && u <= user+slack {
				break
			}
			if time.Now().After(end) {
				t.Errorf("%s %d kali: objek GDI %d menjadi %d, USER %d menjadi %d", what, n, gdi, g, user, u)
				return
			}
		}
		t.Logf("%s %d kali: objek GDI %d menjadi %d, USER %d menjadi %d", what, n, gdi, g, user, u)
	}
	steady("buka tutup", 300, func(n int) { cycles(n, hide) })
	steady("pintasan darurat", 50, func(n int) { cycles(n, kill) })
	steady("gambar ulang", 300, repaints)
}

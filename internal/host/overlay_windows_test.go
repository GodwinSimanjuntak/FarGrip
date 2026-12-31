package host

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"fargrip/internal/access"
	"fargrip/internal/agent"
	"fargrip/internal/config"
	"fargrip/internal/input"
	"fargrip/internal/media"
	"fargrip/internal/power"
	"fargrip/internal/privacy"
	"fargrip/internal/service"
	"fargrip/internal/testkit"
	"fargrip/internal/transfer"
	"fargrip/internal/winapi"

	"github.com/pion/webrtc/v4"
	"golang.org/x/sys/windows"
)

// watchMonitorPower mencatat perintah daya monitor (SC_MONITORPOWER) yang disiarkan ke semua jendela PC ini: 2 = mati,
// -1 = nyala; sync menunggu sampai semua yang disiarkan sebelumnya tercatat. Jendela pencatatnya tidak tampil, dan perintahnya
// tidak diteruskan ke Windows. Mesin tanpa desktop dilewati.
func watchMonitorPower(t *testing.T) (cast <-chan int, sync func()) {
	t.Helper()
	cmds, probed := make(chan int, 64), make(chan struct{}, 1)
	probe, _, _ := winapi.OvUser32.NewProc("RegisterWindowMessageW").Call(uintptr(unsafe.Pointer(winapi.Utf16("FarGripUjiSiaran"))))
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
			winapi.ProcPostQuitMessage.Call(0)
			return 0
		}
		r, _, _ := winapi.ProcDefWindowProc.Call(hwnd, msg, wp, lp)
		return r
	})
	made := make(chan uintptr, 1)
	go func() {
		runtime.LockOSThread()
		cls := winapi.Utf16(fmt.Sprintf("FarGripUjiMonitor%d", time.Now().UnixNano()))
		wc := winapi.WndClassEx{Size: uint32(unsafe.Sizeof(winapi.WndClassEx{})), WndProc: proc, ClassName: cls}
		winapi.ProcRegisterClassEx.Call(uintptr(unsafe.Pointer(&wc)))
		hwnd, _, _ := winapi.ProcCreateWindowEx.Call(0, uintptr(unsafe.Pointer(cls)), 0, 0x80000000 /* WS_POPUP */, 0, 0, 1, 1, 0, 0, 0, 0)
		made <- hwnd
		var m winapi.WinMsg
		for hwnd != 0 {
			if r, _, _ := winapi.ProcGetMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0); int32(r) <= 0 {
				return
			}
			winapi.ProcDispatchMessage.Call(uintptr(unsafe.Pointer(&m)))
		}
	}()
	hwnd := <-made
	if hwnd == 0 {
		t.Skip("jendela uji tidak bisa dibuat (mesin tanpa desktop)")
	}
	t.Cleanup(func() { winapi.ProcPostMessage.Call(hwnd, 0x0010, 0, 0) }) // WM_CLOSE
	winapi.ProcPostMessage.Call(0xFFFF, probe, 0, 0)                      // HWND_BROADCAST
	select {
	case <-probed:
	case <-time.After(5 * time.Second):
		t.Skip("siaran pesan antarjendela tidak sampai (mesin tanpa desktop)")
	}
	return cmds, func() {
		winapi.ProcPostMessage.Call(hwnd, probe, 0, 0)
		<-probed
	}
}

// "Matikan layar" dari pengontrol versi lama tidak lagi menyuruh monitor PC ini mati, sekali maupun berulang tiap detik
// (di PC dengan Modern Standby itu memulai standby dan sesinya putus). Membangunkan monitor di awal sesi tetap jalan.
func TestPrivacyOffNeverPowersMonitorOff(t *testing.T) {
	cast, sync := watchMonitorPower(t)
	asked := make(chan int, 64)
	real := winapi.MonitorPower
	defer func() { winapi.MonitorPower = real }()
	winapi.MonitorPower = func(v uintptr) { asked <- int(int32(v)); real(v) }
	onlyWake := func(when string) {
		t.Helper()
		winapi.WakeDisplay()
		if v := <-asked; v != -1 || len(asked) != 0 {
			t.Fatalf("%s: monitor disuruh mati (SC_MONITORPOWER %d)", when, v)
		}
		// disiarkan, tiap jendela menjalankannya sendiri, dan yang macet baru sesudah ia jalan lagi
		if sync(); len(cast) != 0 {
			t.Fatalf("%s: perintahnya disiarkan ke jendela lain: %d", when, <-cast)
		}
	}
	s := &Session{H: privTestHost(t), Sid: "uji", Input: input.NewInput(nil, nil)}
	s.OnCtrl([]byte(testkit.OldPrivacyOff))
	onlyWake("begitu diminta")
	time.Sleep(1200 * time.Millisecond) // pengulangnya dulu tiap 1 detik
	onlyWake("sedetik kemudian")
}

// privTestHost = host dengan jendela privasi sungguhan, tanpa memblokir input mesin uji.
func privTestHost(t *testing.T) *Host {
	t.Setenv("AppData", t.TempDir()) // pintasan darurat menyimpan config
	privacy.PrivNoGuard.Store(true)
	h := &Host{Cfg: &config.Config{}, Sessions: map[string]*Session{}, Priv: privacy.NewPrivOwners(privacy.WinScreen{})}
	privacy.OnOverlayKilled = h.privacyKilled
	t.Cleanup(func() {
		h.Priv.Clear()
		if g, ok := privacy.PgKeep.Take(); ok {
			g.Stop()
		}
		privacy.OnOverlayKilled = nil
		privacy.PrivNoGuard.Store(false)
	})
	return h
}

func shownOverlay() *privacy.OverlayWin {
	privacy.OvMu.Lock()
	defer privacy.OvMu.Unlock()
	return privacy.OvCur
}

// needOverlay melewati tes bila mesin ini tidak bisa menampilkan jendela privasi, diperiksa dengan jendela biasa supaya
// kesalahan di overlay_windows.go sendiri tetap menggagalkan tes.
func needOverlay(t *testing.T) {
	t.Helper()
	hwnd, _, err := winapi.ProcCreateWindowEx.Call(0, uintptr(unsafe.Pointer(winapi.Utf16("STATIC"))), 0, 0x80000000 /* WS_POPUP */, 0, 0, 1, 1, 0, 0, 0, 0)
	if hwnd == 0 {
		t.Skipf("jendela uji tidak bisa dibuat (mesin tanpa desktop): %v", err)
	}
	defer winapi.ProcDestroyWindow.Call(hwnd)
	set, _, _ := privacy.OvAffin.Call(hwnd, privacy.WdaExcludeFromCapture)
	var affinity uint32
	privacy.OvAffinOf.Call(hwnd, uintptr(unsafe.Pointer(&affinity)))
	if err := privacy.PrivCaptureErr(windows.RtlGetVersion().BuildNumber, set != 0, affinity); err != nil {
		t.Skipf("Windows di mesin ini tidak mengecualikan jendela dari tangkapan (affinity %#x)", affinity)
	}
}

// showTestOverlay menampilkan sp lewat h, atau melewati tes bila mesin ini tidak bisa menampilkannya.
func showTestOverlay(t *testing.T, h *Host, sp privacy.OverlaySpec) *privacy.OverlayWin {
	t.Helper()
	runtime.LockOSThread() // jendela percobaannya milik thread ini
	needOverlay(t)
	runtime.UnlockOSThread()
	if _, _, err := h.Priv.Acquire("uji", "uji", sp); err != nil {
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
	black := privacy.OverlaySpec{BG: "#000000", FG: "#FFFFFF"}
	h := privTestHost(t)
	showTestOverlay(t, h, black)
	h.Priv.Clear()
	s := &Session{H: h, Sid: "sesi", Input: input.NewInput(nil, nil)}
	s.OnCtrl([]byte(testkit.OldPrivacyOff))
	if w := shownOverlay(); w == nil || w.Hwnd == 0 || w.Spec != black || !h.Priv.Has("sesi") {
		t.Fatalf("overlay hitam tidak terpasang: %+v, pemilik %v", w, h.Priv.Has("sesi"))
	}
	s.OnCtrl([]byte(`{"t":"privacy","on":false}`))
	testkit.WaitUntil("overlay hilang", t, func() bool { return shownOverlay() == nil })
	if h.Priv.Active() {
		t.Fatal("masih dianggap menyala")
	}
}

// Jendela privasi: tembus klik, paling atas, tidak mengambil fokus, dikecualikan dari tangkapan, menutup semua monitor.
func TestPrivacyWindowStyles(t *testing.T) {
	h := privTestHost(t)
	w := showTestOverlay(t, h, privacy.OverlaySpec{BG: "#000000", FG: "#FFFFFF"})
	style, _, _ := winapi.ProcGetWindowLongPtr.Call(w.Hwnd, ^uintptr(19)) // GWL_EXSTYLE (-20)
	for name, bit := range map[string]uintptr{"TOPMOST": 0x8, "TRANSPARENT": 0x20, "TOOLWINDOW": 0x80, "LAYERED": 0x80000, "NOACTIVATE": 0x8000000} {
		if style&bit == 0 {
			t.Errorf("gaya jendela tanpa WS_EX_%s: %#x", name, style)
		}
	}
	var affinity uint32
	privacy.OvAffinOf.Call(w.Hwnd, uintptr(unsafe.Pointer(&affinity)))
	if affinity != privacy.WdaExcludeFromCapture {
		t.Errorf("jendela ikut tertangkap: affinity %#x", affinity)
	}
	var r privacy.OvRect
	privacy.OvRectOf.Call(w.Hwnd, uintptr(unsafe.Pointer(&r)))
	if want := privacy.VirtualScreen(); r != want {
		t.Errorf("jendela %+v, semua monitor %+v", r, want)
	}
	// klik di tengah layar mengenai desktop, bukan overlay
	if at := transfer.WindowAt((r.L+r.R)/2, (r.T+r.B)/2); at == w.Hwnd {
		t.Error("overlay menangkap klik di titik tengahnya")
	}
	// ukurannya berubah (resolusi / monitor berganti): kembali menutup semua monitor
	winapi.ProcSetWindowPos.Call(w.Hwnd, 0, uintptr(r.L), uintptr(r.T), 10, 10, 0x0010|0x0004) // NOACTIVATE|NOZORDER
	testkit.WaitUntil("overlay menutup semua monitor lagi", t, func() bool {
		var now privacy.OvRect
		privacy.OvRectOf.Call(w.Hwnd, uintptr(unsafe.Pointer(&now)))
		return now == privacy.VirtualScreen()
	})
}

// Jendela always-on-top yang dibuka selama mode privasi tertutup lagi, juga bila di antaranya ada banyak jendela
// tersembunyi (mis. tooltip program lain).
func TestPrivacyStaysAboveManyWindows(t *testing.T) {
	h := privTestHost(t)
	w := showTestOverlay(t, h, privacy.OverlaySpec{BG: "#000000", FG: "#FFFFFF"})
	runtime.LockOSThread() // jendela milik thread yang membuatnya
	defer runtime.UnlockOSThread()
	var made []uintptr
	defer func() {
		for _, hwnd := range made {
			winapi.ProcDestroyWindow.Call(hwnd)
		}
	}()
	mk := func(style uintptr) uintptr {
		hwnd, _, err := winapi.ProcCreateWindowEx.Call(0x8|0x80|0x8000000 /* TOPMOST|TOOLWINDOW|NOACTIVATE */, uintptr(unsafe.Pointer(winapi.Utf16("STATIC"))), 0, 0x80000000|style, 0, 0, 1, 1, 0, 0, 0, 0)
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
	testkit.WaitUntil("overlay kembali di atas jendela always-on-top", t, func() bool {
		for a, _, _ := privacy.OvNear.Call(top, 3); a != 0; a, _, _ = privacy.OvNear.Call(a, 3) { // GW_HWNDPREV
			if a == w.Hwnd {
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

func (c *closingScreen) Show(sp privacy.OverlaySpec) (uint64, bool, error) {
	c.close()
	return c.fakeScreen.Show(sp)
}

// Sesi yang diakhiri selagi overlay-nya masih dibuat: overlay hanya ditahan bila alasannya membolehkan sambung ulang.
func TestPrivacySessionClosedWhileShowing(t *testing.T) {
	t.Setenv("AppData", t.TempDir()) // setPrivacy membaca config
	for reason, wait := range map[string]bool{"diputus dari PC ini": false, power.ByeSuspend: false, "koneksi failed": true} {
		for i := range 10 { // urutan pelepasan dari Close dan dari setPrivacy tidak tentu
			pc, err := webrtc.NewPeerConnection(webrtc.Configuration{})
			if err != nil {
				t.Fatal(err)
			}
			scr := &closingScreen{}
			h := &Host{Cfg: &config.Config{}, Sessions: map[string]*Session{}, Priv: privacy.NewPrivOwners(scr)}
			h.Priv.After = func(time.Duration, func()) {}
			s := &Session{H: h, Sid: "sesi-tutup", Pc: pc, Input: input.NewInput(nil, nil)}
			scr.close = func() { s.Close(reason, false) }
			s.OnCtrl([]byte(`{"t":"privacy","on":true,"spec":{"bg":"#000000","fg":"#FFFFFF"}}`))
			if h.Priv.Active() != wait {
				t.Fatalf("%s (putaran %d): layar privasi masih ada %v, harusnya %v", reason, i, !wait, wait)
			}
		}
	}
}

// Setelan "Blokir keyboard dan mouse saat mode privasi": menyala bila config belum menyebutnya, dan pilihan di Pengaturan
// langsung berlaku serta tersimpan.
func TestPrivacyBlockSetting(t *testing.T) {
	t.Setenv("AppData", t.TempDir())
	defer privacy.PrivNoGuard.Store(privacy.PrivNoGuard.Load())
	old := &config.Config{ID: testkit.HostIDForTest, Password: "sandi-uji", Key: strings.Repeat("k", 32)}
	saveConfig(old)
	h := &Host{Cfg: config.LoadConfig()}
	if h.settingsInfo()["privacyBlock"] != true {
		t.Fatal("config lama: blokir input tidak menyala secara bawaan")
	}
	for _, block := range []bool{false, true} {
		r := httptest.NewRequest("POST", "/api/local/settings", strings.NewReader(fmt.Sprintf(`{"privacyBlock":%v}`, block)))
		if msg := h.applySettings(r); msg != "" {
			t.Fatal(msg)
		}
		if privacy.PrivNoGuard.Load() == block || config.LoadConfig().PrivInput == block || h.settingsInfo()["privacyBlock"] != block {
			t.Errorf("privacyBlock %v: privNoGuard %v, tersimpan %v, Pengaturan %v", block, privacy.PrivNoGuard.Load(), config.LoadConfig().PrivInput, h.settingsInfo()["privacyBlock"])
		}
	}
}

func waitKilled(t *testing.T, h *Host) {
	t.Helper()
	testkit.WaitUntil("pintasan darurat melepas pemiliknya, jendelanya, dan penjaga input", t, func() bool {
		return !h.Priv.Active() && shownOverlay() == nil && privacy.PgCur.Load() == nil
	})
}

// afterStop memajukan jam host lewat masa tolak pintasan darurat dan mencatat sesi baru sid.
func afterStop(h *Host, sid string) {
	st := h.Priv.Stops
	st.Mu.Lock()
	st.Now = func() time.Time { return time.Now().Add(privacy.PrivStopFor + time.Minute) }
	st.Mu.Unlock()
	h.Priv.Opened(sid)
}

// Ganti preset memakai jendela yang sama; program lain tidak bisa menutupnya; pintasan darurat menutupnya, melepas semua
// pemilik, dan langsung berlaku untuk permintaan berikutnya; setelah masa tolaknya lewat, sesi baru bisa menyalakannya.
func TestPrivacyWindowLife(t *testing.T) {
	h := privTestHost(t)
	first := showTestOverlay(t, h, privacy.OverlaySpec{BG: "#000000", FG: "#FFFFFF"})
	blue := privacy.OverlaySpec{BG: "#0A2540", FG: "#8EE0FF", Title: "uji", Sub: "uji"}
	if w := showTestOverlay(t, h, blue); w != first || w.Spec != blue {
		t.Fatalf("preset baru membuka jendela baru: %+v", w)
	}
	procSendMessage := winapi.OvUser32.NewProc("SendMessageW")
	procSendMessage.Call(first.Hwnd, 0x0010, 0, 0) // WM_CLOSE dari program lain
	if shownOverlay() != first {
		t.Fatal("overlay bisa ditutup program lain")
	}
	winapi.ProcPostMessage.Call(first.Hwnd, privacy.OvMsgKill, 0, 0)
	waitKilled(t, h)
	if _, _, err := h.Priv.Acquire("uji", "uji", blue); !privacy.IsPrivStop(err) || shownOverlay() != nil || privacy.PgCur.Load() != nil {
		t.Fatalf("menyala lagi setelah pintasan darurat: %v", err)
	}
	afterStop(h, "uji")
	if w := showTestOverlay(t, h, blue); w.Gen == first.Gen {
		t.Error("jendela baru memakai nomor jendela lama")
	}
}

// Penjaga input ikut menyala bersama layar privasi secara bawaan, dan setelan di PC ini mencabut / memasangnya lagi
// selama layarnya tertutup.
func TestPrivacyGuardFollowsSetting(t *testing.T) {
	h := privTestHost(t)
	showTestOverlay(t, h, testBlack)
	h.Priv.Clear()
	g, err := privacy.StartInputGuard(false, func() {})
	if err != nil {
		t.Skipf("hook input tidak bisa dipasang di mesin ini: %v", err)
	}
	g.Stop()
	privacy.PrivNoGuard.Store(false)
	s := &Session{H: h, Sid: "sesi", Input: input.NewInput(nil, nil)}
	s.OnCtrl([]byte(`{"t":"privacy","on":true,"spec":{"bg":"#000000","fg":"#FFFFFF"}}`))
	w := shownOverlay()
	if w == nil || !w.Guarded.Load() || privacy.PgCur.Load() == nil {
		t.Fatalf("keyboard dan mouse fisik tidak diblokir: %+v", w)
	}
	privacy.PrivNoGuard.Store(true)
	privacy.PrivGuardChanged()
	testkit.WaitUntil("blokir dicabut", t, func() bool { return !w.Guarded.Load() })
	if g := privacy.PgCur.Load(); g == nil || !g.St.Watch.Load() {
		t.Errorf("setelannya dimatikan: penjaga harus tetap mengawasi pintasan darurat tanpa menelan input (%+v)", g)
	}
	privacy.PrivNoGuard.Store(false)
	privacy.PrivGuardChanged()
	testkit.WaitUntil("blokir dipasang lagi", t, func() bool { return w.Guarded.Load() })
	s.OnCtrl([]byte(`{"t":"privacy","on":false}`))
	testkit.WaitUntil("tidak ada lagi yang ditelan", t, func() bool { g := privacy.PgCur.Load(); return g == nil || g.St.Watch.Load() })
}

// Dimatikan dan dinyalakan lagi oleh pengontrol: penjaganya tetap yang sama, jadi catatan tombol yang sedang ditahan tidak
// hilang, dan pintasan darurat yang selesai ditekan di antara dua layar tetap bersifat akhir.
func TestPrivacyGuardSurvivesToggle(t *testing.T) {
	h := privTestHost(t)
	showTestOverlay(t, h, testBlack)
	g := privacy.PgCur.Load()
	if g == nil {
		t.Skip("hook input tidak bisa dipasang di mesin ini")
	}
	privacy.PrivNoGuard.Store(false)
	s := &Session{H: h, Sid: "sesi", Input: input.NewInput(nil, nil)}
	h.Priv.Opened("sesi")
	h.Priv.Clear()
	for range 5 {
		s.OnCtrl([]byte(`{"t":"privacy","on":true,"spec":{"bg":"#000000","fg":"#FFFFFF"}}`))
		if shownOverlay() == nil || privacy.PgCur.Load() != g || g.St.Watch.Load() {
			t.Fatalf("jendela %+v, penjaga %p (harusnya %p)", shownOverlay(), privacy.PgCur.Load(), g)
		}
		s.OnCtrl([]byte(`{"t":"privacy","on":false}`))
		if shownOverlay() != nil || privacy.PgCur.Load() != g || !g.St.Watch.Load() {
			t.Fatalf("setelah dimatikan: jendela %+v, penjaga %p (harusnya %p)", shownOverlay(), privacy.PgCur.Load(), g)
		}
	}
	(*g.OnKill.Load())() // pintasannya dikenali hook; jendelanya sudah tidak ada
	s.OnCtrl([]byte(`{"t":"privacy","on":true,"spec":{"bg":"#000000","fg":"#FFFFFF"}}`))
	if shownOverlay() != nil || h.Priv.Active() {
		t.Fatal("menyala lagi setelah pintasan darurat")
	}
	testkit.WaitUntil("waktunya tersimpan", t, func() bool { return privacy.SavedPrivStop() != 0 })
}

// Pintasan darurat yang dicatat host lain di PC ini (config yang sama) berlaku untuk permintaan berikutnya di host ini.
func TestPrivacyStoppedByOtherHost(t *testing.T) {
	t.Setenv("AppData", t.TempDir())
	scr := &fakeScreen{}
	h := &Host{Cfg: &config.Config{}, Sessions: map[string]*Session{}, Priv: privacy.NewPrivOwners(scr)}
	s := &Session{H: h, Sid: "sesi", Input: input.NewInput(nil, nil)}
	h.Priv.Opened("sesi")
	const on = `{"t":"privacy","on":true,"spec":{"bg":"#000000","fg":"#FFFFFF"}}`
	s.OnCtrl([]byte(on))
	if !scr.open {
		t.Fatal("tidak menyala sebelum pintasannya ditekan")
	}
	s.OnCtrl([]byte(`{"t":"privacy","on":false}`))
	other := &Host{Cfg: &config.Config{}, Sessions: map[string]*Session{}, Priv: privacy.NewPrivOwners(&fakeScreen{})}
	other.privacyKilled(1)
	testkit.WaitUntil("host lain menyimpan waktunya", t, func() bool { return privacy.SavedPrivStop() != 0 })
	// pengontrol mengganti setelan lewat sesinya: host ini menulis config-nya dari memori, yang belum tahu pintasan itu
	if msg := h.applySettings(httptest.NewRequest("POST", "/api/local/settings", strings.NewReader(`{"privacyBlock":true}`))); msg != "" {
		t.Fatal(msg)
	}
	if privacy.SavedPrivStop() == 0 {
		t.Fatal("waktunya hilang setelah host ini menyimpan config-nya")
	}
	s.OnCtrl([]byte(on))
	if scr.open || h.Priv.Active() {
		t.Fatal("menyala lagi setelah pintasan darurat di host lain")
	}
}

// Pintasan yang sudah dikenali tetap berlaku bila pesannya ke jendela hilang (pengontrol baru saja menutup jendelanya).
func TestPrivacyKillRecordedByHook(t *testing.T) {
	h := privTestHost(t)
	w := showTestOverlay(t, h, testBlack)
	g := privacy.PgCur.Load()
	if g == nil {
		t.Skip("hook input tidak bisa dipasang di mesin ini")
	}
	w.Closing.Store(true)                             // seperti hide
	winapi.ProcPostMessage.Call(w.Hwnd, 0x0012, 0, 0) // WM_QUIT: thread jendelanya tidak membaca pesan berikutnya lagi
	(*g.OnKill.Load())()
	if err := h.Priv.Stops.Refuse("lain"); !privacy.IsPrivStop(err) {
		t.Fatalf("belum dicatat saat hook-nya kembali: %v", err)
	}
	testkit.WaitUntil("pemiliknya dilepas", t, func() bool { return !h.Priv.Active() })
}

var shortcutKeys = map[uint16]string{privacy.VkLCtrl: "ControlLeft", privacy.VkLAlt: "AltLeft", privacy.VkLShift: "ShiftLeft"}

// modsDown: Ctrl, Alt, dan Shift kiri semuanya sedang ditahan (atau dilepas) menurut Windows.
func modsDown(want bool) bool {
	for vk := range shortcutKeys {
		if r, _, _ := winapi.ProcGetAsyncKeyState.Call(uintptr(vk)); (r&0x8000 != 0) != want {
			return false
		}
	}
	return true
}

// localMods menahan Ctrl+Alt+Shift sebagai orang di depan PC: tidak lewat sesi mana pun. Diulang seperti tombol yang
// ditahan: suntikan pertama suatu thread bisa hilang.
func localMods(t *testing.T) {
	t.Helper()
	testkit.WaitUntil("pengubah orang di depan PC", t, func() bool {
		for vk := range shortcutKeys {
			input.SendKey(vk, 0, 0)
		}
		return modsDown(true)
	})
}

// Pintasan yang sama yang diketik pengontrol menutup layarnya saat itu juga, tanpa sampai ke Windows, dan tidak bersifat
// akhir. F12 yang diulang selama ditahan juga tidak memicu hotkey layar yang sedang ditutup.
func TestPrivacyShortcutTypedFromAfar(t *testing.T) {
	h := privTestHost(t)
	defer input.PrivSent.Clear()
	for what, typed := range map[string]func(in *input.Input){
		"diketik": func(in *input.Input) {
			for _, code := range []string{"ControlLeft", "AltLeft", "ShiftLeft", "F12"} {
				in.Handle(input.KeyMsg(code, true))
			}
		},
		"kombinasi": func(in *input.Input) { in.Combo([]string{"ControlLeft", "AltLeft", "ShiftLeft", "F12"}) },
	} {
		input.PrivSent.Clear()
		showTestOverlay(t, h, testBlack)
		sent := ""
		in := input.NewInput(&media.Media{}, nil)
		in.ViaAgent = func(d []byte) bool { sent += string(d); return true }
		in.OnShortcut = h.privacyTyped
		agent.SecureNow.Store(true)
		if h.privacyTyped() || shownOverlay() == nil {
			t.Fatalf("%s: pintasannya berlaku di layar kunci / UAC", what)
		}
		agent.SecureNow.Store(false)
		typed(in)
		if shownOverlay() != nil || h.Priv.Active() || strings.Contains(sent, string(input.KeyMsg("F12", true))) {
			t.Fatalf("%s: layarnya masih ada %v, dikirim %s", what, shownOverlay() != nil, sent)
		}
		if h.privacyTyped() {
			t.Fatalf("%s: F12 tetap ditahan setelah layarnya ditutup", what)
		}
	}
	if _, _, err := h.Priv.Acquire("uji", "uji", testBlack); err != nil || privacy.SavedPrivStop() != 0 {
		t.Fatalf("pintasan dari jauh dianggap ditekan orang di depan PC: %v", err)
	}
}

// agentAttack = pengontrol yang mengetik lewat agen SYSTEM sungguhan (AgentInput, di proses ini) selagi layar privasi
// menyala, dan sudah menahan Ctrl+Alt+Shift. send mengirim lewat sesinya; pesannya menunggu di antrean agen sampai flush.
// blind(true): penjaga input tidak dipanggil, seperti selama jendela Administrator ada di depan.
func agentAttack(t *testing.T) (h *Host, send func(msgs ...string), flush func(), blind func(bool)) {
	t.Helper()
	h = privTestHost(t)
	w := showTestOverlay(t, h, testBlack)
	g := privacy.PgCur.Load()
	if !w.Hotkey || g == nil {
		t.Skip("hotkey atau hook input tidak bisa dipasang di mesin ini")
	}
	rd, wr := io.Pipe()
	done := make(chan struct{})
	go func() { defer close(done); service.AgentInput(bufio.NewReader(rd), agent.AgentHello{Role: "input"}) }()
	t.Cleanup(func() {
		wr.Close() // agen melepas semua tombol yang ditekannya
		<-done
		for vk := range shortcutKeys {
			input.SendKey(vk, 0, input.KUp)
		}
		input.SendKey(privacy.VkF12, 0, input.KUp)
		input.PrivSent.Clear()
	})
	var queue []string
	in := input.NewInput(&media.Media{}, nil)
	in.ViaAgent = func(d []byte) bool { queue = append(queue, string(d)); return true }
	in.OnShortcut = h.privacyTyped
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
			privacy.PgCur.Store(nil)
		} else {
			privacy.PgCur.Store(g)
		}
	}
	for i := 0; !modsDown(true); i++ { // diulang: suntikan pertama suatu thread bisa hilang
		if i == 50 {
			t.Skip("SendInput tidak berlaku di mesin ini (tanpa desktop interaktif)")
		}
		for _, code := range shortcutKeys {
			send(string(input.KeyMsg(code, true)))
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
	testkit.WaitUntil("hotkey-nya terpicu", t, func() bool { input.SendKey(privacy.VkF12, 0, 0); return shownOverlay() == nil })
	wantFinal(t, h)
}

func wantFinal(t *testing.T, h *Host) {
	t.Helper()
	waitKilled(t, h)
	testkit.WaitUntil("waktunya tersimpan", t, func() bool { return privacy.SavedPrivStop() != 0 })
	if _, _, err := h.Priv.Acquire("uji", "uji", testBlack); !privacy.IsPrivStop(err) {
		t.Fatalf("pintasan orang di depan PC dianggap diketik pengontrol: %v", err)
	}
}

// F12 saja dari jauh tidak menutup layarnya, dan pintasan orang di depan PC sesudahnya, yang tidak terlihat penjaga,
// bersifat akhir.
func TestPrivacyHotkeyAfterInjectedF12(t *testing.T) {
	h, send, flush, blind := agentAttack(t)
	for _, code := range shortcutKeys {
		send(string(input.KeyMsg(code, false)))
	}
	for range 3 {
		send(`["k","F12",1]`, `["k","F12",0]`)
	}
	flush()
	testkit.WaitUntil("dilepas pengontrol", t, func() bool { return modsDown(false) })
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
		send(string(input.KeyMsg(code, false)))
	}
	flush()
	testkit.WaitUntil("dilepas pengontrol", t, func() bool { return modsDown(false) })
	localMods(t)
	blind(false)
	for _, code := range []string{"F12", "MetaLeft", "ControlLeft", "AltLeft", "ShiftLeft", "F12"} {
		send(string(input.KeyMsg(code, true)))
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
		send(string(input.KeyMsg(code, false)), `["k","`+code+`",1,"`+strings.Repeat("x", 65536)+`"]`)
	}
	flush()
	testkit.WaitUntil("dilepas pengontrol", t, func() bool { return modsDown(false) })
	blind(false)
	send(`["k","F12",1]`, `["k","F12",0]`)
	flush()
	if shownOverlay() != nil || privacy.SavedPrivStop() != 0 {
		t.Fatalf("layarnya masih ada %v, dicatat akhir %v", shownOverlay() != nil, privacy.SavedPrivStop() != 0)
	}
	showTestOverlay(t, h, testBlack)
	localShortcut(t, h)
}

// Hotkey-nya dipakai program lain dan blokir input dimatikan: penjaga hanya mengawasi, dan pengontrol tidak diberi tahu
// bahwa input diblokir.
func TestPrivacyGuardWatchesWithoutHotkey(t *testing.T) {
	h := privTestHost(t)
	showTestOverlay(t, h, testBlack)
	h.Priv.Clear()
	testkit.WaitUntil("overlay percobaan melepas hotkey-nya", t, func() bool { return shownOverlay() == nil })
	runtime.LockOSThread() // hotkey milik thread yang mendaftarkannya
	defer runtime.UnlockOSThread()
	if r, _, err := privacy.OvHotkey.Call(0, 7, 0x4000|0x0001|0x0002|0x0004, 0x7B); r == 0 {
		t.Skipf("pintasannya sudah dipakai program lain di mesin ini: %v", err)
	}
	defer winapi.OvUser32.NewProc("UnregisterHotKey").Call(0, 7)
	blocked, _, err := h.Priv.Acquire("uji", "uji", testBlack)
	if err != nil {
		t.Fatal(err)
	}
	if g := privacy.PgCur.Load(); g == nil || !g.St.Watch.Load() || blocked {
		t.Fatalf("penjaga %+v, dilaporkan memblokir %v", g, blocked)
	}
}

// Kode pemilik dan tanda sambung ulang sampai ke daftar pemilik lewat pesan pengontrol yang sebenarnya.
func TestPrivacyOwnerThroughSession(t *testing.T) {
	h := privTestHost(t)
	showTestOverlay(t, h, testBlack)
	h.Priv.Clear()
	on := func(sid, more string) *Session {
		s := &Session{H: h, Sid: sid, Input: input.NewInput(nil, nil)}
		s.OnCtrl([]byte(`{"t":"privacy","on":true,"spec":{"bg":"#000000","fg":"#FFFFFF"},"owner":"` + testkit.KeyA + `"` + more + `}`))
		return s
	}
	on("s1", "")
	w := shownOverlay()
	on("s2", `,"again":true`)
	if h.Priv.Ended("s1", "diputus dari PC ini"); shownOverlay() != w || h.Priv.Has("s1") || !h.Priv.Has("s2") {
		t.Fatal("sesi kedua dari pengontrol yang sama tidak mengambil alih kepemilikan")
	}
	winapi.ProcPostMessage.Call(w.Hwnd, privacy.OvMsgKill, 0, 0)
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
		s := &Session{H: h, Sid: "uji", Input: input.NewInput(nil, nil)}
		for {
			select {
			case <-stop:
				return
			default:
				s.OnCtrl([]byte(`{"t":"privacy","on":true,"spec":{"bg":"#000000","fg":"#FFFFFF"},"owner":"` + testkit.KeyB + `"}`))
			}
		}
	}()
	time.Sleep(50 * time.Millisecond)
	winapi.ProcPostMessage.Call(w.Hwnd, privacy.OvMsgKill, 0, 0)
	testkit.WaitUntil("pintasan darurat berlaku", t, func() bool { return !h.Priv.Active() })
	time.Sleep(300 * time.Millisecond)
	close(stop)
	<-done
	if now := shownOverlay(); now != nil || h.Priv.Active() || privacy.PgCur.Load() != nil {
		t.Fatalf("menyala lagi: jendela %+v, aktif %v", now, h.Priv.Active())
	}
}

// PC lain yang menyebut ID PC ini sebagai ID-nya tidak membuat mode privasi di sini ditolak; hanya sesi dari PC ini
// sendiri yang ditolak.
func TestPrivacySelfFromCaller(t *testing.T) {
	testkit.SetVar(t, &config.ConfigPathOverride, filepath.Join(t.TempDir(), "config.json")) // pintasan darurat yang pernah ditekan di PC ini tidak ikut
	access.Outgoing.Set(t, testkit.HostIDForTest)
	t.Cleanup(func() { access.Outgoing.Set(t, "") })
	for caller, want := range map[string]bool{"": true, "555666777": true, testkit.HostIDForTest: false} {
		h := &Host{Cfg: &config.Config{ID: testkit.HostIDForTest}, Sessions: map[string]*Session{}, Priv: privacy.NewPrivOwners(&fakeScreen{})}
		s := &Session{H: h, Sid: "sesi", caller: caller, Input: input.NewInput(nil, nil)}
		s.OnCtrl([]byte(`{"t":"privacy","on":true,"spec":{"bg":"#000000","fg":"#FFFFFF"}}`))
		if h.Priv.Has("sesi") != want {
			t.Errorf("pemanggil %q: menyala %v, harusnya %v", caller, !want, want)
		}
	}
}

// Pemandangan bergerak sendiri selama tampil, dan berhenti begitu diganti layar hitam; jendelanya tetap tidak ikut tertangkap.
func TestSceneMoves(t *testing.T) {
	h := privTestHost(t)
	w := showTestOverlay(t, h, privacy.OverlaySpec{BG: "#000000", FG: "#FFFFFF", Scene: "hujan"})
	vs := privacy.VirtualScreen()
	W, H := int(vs.R-vs.L), int(vs.B-vs.T)
	dc, pix := drawingDC(t, W, H)
	getDC, releaseDC, blit := winapi.OvUser32.NewProc("GetDC"), winapi.OvUser32.NewProc("ReleaseDC"), privacy.OvGdi32.NewProc("BitBlt")
	look := func() []uint32 {
		src, _, _ := getDC.Call(w.Hwnd)
		defer releaseDC.Call(w.Hwnd, src)
		blit.Call(dc, 0, 0, uintptr(W), uintptr(H), src, 0, 0, 0x00CC0020)
		privacy.OvGdi32.NewProc("GdiFlush").Call()
		return slices.Clone(pix)
	}
	black := func(p []uint32) bool { return !slices.ContainsFunc(p, func(c uint32) bool { return c&0xFFFFFF != 0 }) }
	first := look()
	if black(first) {
		t.Skip("isi jendela berlapis tidak bisa dibaca di mesin ini")
	}
	testkit.WaitUntil("gambarnya bergerak", t, func() bool { return !slices.Equal(look(), first) })
	var affinity uint32
	privacy.OvAffinOf.Call(w.Hwnd, uintptr(unsafe.Pointer(&affinity)))
	if affinity != privacy.WdaExcludeFromCapture {
		t.Errorf("jendelanya ikut tertangkap: affinity %#x", affinity)
	}
	if _, _, err := h.Priv.Acquire("uji", "uji", privacy.OverlaySpec{BG: "#000000", FG: "#FFFFFF"}); err != nil {
		t.Fatal(err)
	}
	testkit.WaitUntil("layarnya hitam", t, func() bool { return black(look()) })
	for range 10 {
		if time.Sleep(50 * time.Millisecond); !black(look()) {
			t.Fatal("pemandangannya masih digambar sesudah diganti layar hitam")
		}
	}
}

// Gambar overlay buatan sendiri datang sesudah layarnya tertutup: PC ini menyebut yang belum dipegangnya, dan menampilkannya di jendela yang sama
// begitu lengkap. Yang bukan gambar ditolak, dan layarnya tetap tertutup.
func TestOwnPictureArrives(t *testing.T) {
	h := privTestHost(t)
	showTestOverlay(t, h, testBlack)
	h.Priv.Clear()
	var said []map[string]any
	s := &Session{H: h, Sid: "s1", Media: &media.Media{}, Input: input.NewInput(&media.Media{}, nil), sendFn: func(v any) { said = append(said, v.(map[string]any)) }}
	m := image.NewRGBA(image.Rect(0, 0, 640, 400))
	for i := range m.Pix {
		m.Pix[i] = []byte{30, 160, 90, 255}[i%4]
	}
	var b bytes.Buffer
	png.Encode(&b, m)
	pic := append(b.Bytes(), make([]byte, 70<<10)...) // tiga potong; sisa di belakangnya tidak dibaca
	const id = "0123456789abcdef"
	send := func(id string, p []byte) {
		const one = 32 << 10
		n := (len(p) + one - 1) / one
		for i := range n {
			msg, _ := json.Marshal(map[string]any{"t": "privpic", "id": id, "i": i, "n": n, "d": base64.StdEncoding.EncodeToString(p[i*one : min(len(p), (i+1)*one)])})
			s.OnCtrl(msg)
		}
	}
	s.OnCtrl([]byte(`{"t":"privacy","on":true,"spec":{"bg":"#112233","fg":"#FFFFFF","title":"","sub":"","id":"own-1","pic":"` + id + `"}}`))
	ov := shownOverlay()
	r := said[len(said)-1]
	if need, _ := r["need"].([]string); ov == nil || r["ok"] != true || len(need) != 1 || need[0] != id {
		t.Fatalf("jawabannya: %v", r)
	}
	getDC, releaseDC, getPixel := winapi.OvUser32.NewProc("GetDC"), winapi.OvUser32.NewProc("ReleaseDC"), privacy.OvGdi32.NewProc("GetPixel")
	colour := func() uintptr { // 0x00BBGGRR
		dc, _, _ := getDC.Call(ov.Hwnd)
		defer releaseDC.Call(ov.Hwnd, dc)
		c, _, _ := getPixel.Call(dc, 200, 200)
		return c
	}
	readable := colour() == 0x332211
	if !readable {
		t.Logf("isi jendela berlapis tidak bisa dibaca di mesin ini (#%06X)", colour())
	}
	send(id, pic)
	if r := said[len(said)-1]; r["t"] != "privpic" || r["ok"] != true || r["id"] != id {
		t.Fatalf("sesudah gambarnya sampai: %v", r)
	}
	if readable {
		testkit.WaitUntil("gambarnya tampil", t, func() bool { return colour() == 0x5AA01E })
	}
	send("fedcba9876543210", []byte("bukan gambar"))
	if r := said[len(said)-1]; r["ok"] != false || r["err"] == "" {
		t.Errorf("yang bukan gambar: %v", r)
	}
	if shownOverlay() != ov {
		t.Error("jendelanya diganti atau tertutup")
	}
	// diminta lagi: sudah dipegang
	s.OnCtrl([]byte(`{"t":"privacy","on":true,"spec":{"bg":"#112233","fg":"#FFFFFF","title":"","sub":"","id":"own-1","pic":"` + id + `"}}`))
	if r := said[len(said)-1]; r["ok"] != true || r["need"] != nil {
		t.Errorf("diminta lagi: %v", r)
	}
	// yang hanya boleh melihat tidak bisa mengirim apa pun
	n := len(said)
	s.Input.ViewOnly.Store(true)
	send("aaaaaaaaaaaaaaaa", pic)
	if len(said) != n {
		t.Errorf("penonton: %v", said[n:])
	}
}

// Monitornya mati selama "Matikan layar" tampil, dan disuruh menyala lagi begitu layarnya dibuka, dengan cara apa pun: pengontrol
// memilih "Tidak ada" atau preset lain, sesinya berakhir, atau orang di depan PC menekan pintasan daruratnya.
func TestDarkFollowsOverlay(t *testing.T) {
	m, w := newSwitch(t)
	testkit.SetVar(t, &privacy.Monitors, m)
	h := privTestHost(t)
	dark := privacy.OverlaySpec{BG: "#000000", FG: "#FFFFFF", Dark: true}
	want := ""
	add := func(s string) string { want = strings.TrimSpace(want + " " + s); return want }
	for name, end := range map[string]func(){
		"Tidak ada":         func() { h.Priv.Off("uji", "uji") },
		"Gelapkan layar":    func() { h.Priv.Acquire("uji", "uji", privacy.OverlaySpec{BG: "#000000", FG: "#FFFFFF"}) },
		"sesinya berakhir":  func() { h.Priv.Ended("uji", "diputus dari PC ini") },
		"diketik dari jauh": func() { h.Priv.Kill(0) },
	} {
		ov := showTestOverlay(t, h, dark)
		w.idle(m, name+": dimatikan", add("mati"))
		send := winapi.OvUser32.NewProc("SendMessageW")
		send.Call(ov.Hwnd, 0x007E, 0, 0) // WM_DISPLAYCHANGE
		w.idle(m, name+": layarnya berubah", add("ubah"))
		end()
		w.idle(m, name+": dinyalakan", add("nyala"))
		h.Priv.Clear()
	}
	privacy.OnOverlayKilled = nil // pintasan darurat di bawah tidak dicatat
	ov := showTestOverlay(t, h, dark)
	w.idle(m, "pintasan darurat: dimatikan", add("mati"))
	winapi.ProcPostMessage.Call(ov.Hwnd, privacy.OvMsgKill, 0, 0)
	w.idle(m, "pintasan darurat: dinyalakan", add("nyala"))
	h.Priv.Clear()
	showTestOverlay(t, h, privacy.OverlaySpec{BG: "#000000", FG: "#FFFFFF"})
	h.Priv.Clear()
	w.idle(m, "Gelapkan layar tidak menyentuh monitornya", want)
}

// "Tetap menyala setelah sesi": jendelanya tidak pernah ditutup sesudah sesinya berakhir, dan monitornya tetap mati. Sesi berikutnya dikabari dan
// bisa membukanya, dan FarGrip yang dimulai ulang memasang layar yang sama lagi.
func TestPrivacyKeepsWindow(t *testing.T) {
	m, w := newSwitch(t)
	testkit.SetVar(t, &privacy.Monitors, m)
	h := privTestHost(t)
	showTestOverlay(t, h, testBlack)
	h.Priv.Clear()
	var said []map[string]any
	session := func(sid string) *Session {
		return &Session{H: h, Sid: sid, Media: &media.Media{}, Input: input.NewInput(&media.Media{}, nil), sendFn: func(v any) { said = append(said, v.(map[string]any)) }}
	}
	const on = `{"t":"privacy","on":true,"spec":{"bg":"#000000","fg":"#FFFFFF","title":"","sub":"","mono":false,"dark":true,"lang":"en","id":"off","keep":true}}`
	session("s1").OnCtrl([]byte(on))
	ov := shownOverlay()
	if r := said[len(said)-1]; ov == nil || r["ok"] != true || time.Since(time.UnixMilli(r["at"].(int64))) > time.Minute {
		t.Fatalf("tidak menyala: %v", r)
	}
	w.idle(m, "dimatikan", "mati")
	h.Priv.Ended("s1", "client keluar")
	session("s2").OnCtrl([]byte(`{"t":"privacy","on":false,"end":true}`)) // sesi yang tidak menyalakannya selesai
	h.Priv.Ended("s2", "client keluar")
	time.Sleep(300 * time.Millisecond)
	if shownOverlay() != ov {
		t.Fatal("jendelanya ditutup bersama sesinya")
	}
	w.idle(m, "sesudah sesinya", "mati")
	next := session("s3")
	if next.sendInfo(); said[len(said)-1]["kept"] != "off" {
		t.Fatalf("sesi berikutnya tidak dikabari: %v", said[len(said)-1])
	}
	next.OnCtrl([]byte(on))
	if shownOverlay() != ov {
		t.Fatal("jendelanya diganti, desktopnya sempat terlihat")
	}
	next.sendInfo()
	if _, left := said[len(said)-1]["kept"]; left {
		t.Error("masih dianggap tertinggal selagi sesi ini memegangnya")
	}
	env := h.Priv.HandOver()
	next.OnCtrl([]byte(`{"t":"privacy","on":false}`))
	if shownOverlay() != nil || h.Priv.Active() {
		t.Fatal("tidak bisa dimatikan sesi berikutnya")
	}
	w.idle(m, "dimatikan dari sesi berikutnya", "mati nyala")

	k, v, _ := strings.Cut(strings.Join(env, ""), "=")
	t.Setenv(k, v)
	h.Priv = privacy.NewPrivOwners(privacy.WinScreen{}) // proses yang baru
	h.Priv.TakeOver()
	if ov := shownOverlay(); ov == nil || !ov.Spec.Dark || !bool(ov.Spec.EN) || !h.Priv.Active() {
		t.Fatal("tidak dipasang lagi sesudah FarGrip dimulai ulang")
	}
	w.idle(m, "sesudah dimulai ulang", "mati nyala mati")
	h.Priv.Clear()
	w.idle(m, "ditutup", "mati nyala mati nyala")
}

// Sesudah semua sesinya selesai jendela yang tetap menyala berhenti tembus klik, dan klik atau sentuhan di sana membuka layarnya bila
// pengontrolnya memilih begitu. PC-nya dikunci lebih dulu bila diminta. Sesi berikutnya bekerja menembusnya lagi.
func TestPrivacyTouchWindow(t *testing.T) {
	h := privTestHost(t)
	privacy.OnOverlayTouched = h.Priv.Touched
	t.Cleanup(func() { privacy.OnOverlayTouched = nil })
	h.Priv.Safe = func() bool { return true } // privTestHost tidak memblokir input mesin uji
	var order []string                        // hanya disentuh pemegang h.priv.mu, dan sesudah jendelanya hilang
	h.Priv.Lock = func() {
		if shownOverlay() == nil {
			order = append(order, "terlambat")
		}
		order = append(order, "kunci")
	}
	sp := privacy.OverlaySpec{BG: "#000000", FG: "#FFFFFF", Scene: "akuarium", Keep: true, Touch: true}
	w := showTestOverlay(t, h, sp)
	through := func() bool {
		style, _, _ := winapi.ProcGetWindowLongPtr.Call(w.Hwnd, ^uintptr(19)) // GWL_EXSTYLE (-20)
		if style&0x08080088 != 0x08080088 {
			t.Errorf("gaya jendelanya ikut berubah: %#x", style)
		}
		return style&privacy.OvThrough != 0
	}
	vs := privacy.VirtualScreen()
	x, y := (vs.L+vs.R)/2, (vs.T+vs.B)/2
	if !through() || transfer.WindowAt(x, y) == w.Hwnd {
		t.Fatal("tidak tembus klik selama sesinya")
	}
	if !h.Priv.HoldLock() {
		t.Fatal("dikunci selagi layarnya tetap menyala")
	}
	h.Priv.Ended("uji", "client keluar")
	testkit.WaitUntil("klik berhenti di jendelanya", t, func() bool { return !through() && transfer.WindowAt(x, y) == w.Hwnd })
	h.Priv.Opened("berikutnya")
	testkit.WaitUntil("tembus klik lagi untuk sesi berikutnya", t, func() bool { return through() && transfer.WindowAt(x, y) != w.Hwnd })
	h.Priv.Ended("berikutnya", "client keluar")
	testkit.WaitUntil("klik berhenti lagi", t, func() bool { return !through() })
	winapi.ProcPostMessage.Call(w.Hwnd, 0x0200, 0, 0) // WM_MOUSEMOVE: gerak saja
	time.Sleep(300 * time.Millisecond)
	if shownOverlay() != w || len(order) != 0 {
		t.Fatalf("dibuka oleh gerak mouse: %v", order)
	}
	winapi.ProcPostMessage.Call(w.Hwnd, 0x0201, 0, 0) // WM_LBUTTONDOWN
	testkit.WaitUntil("layarnya terbuka", t, func() bool { return shownOverlay() == nil && !h.Priv.Active() })
	if strings.Join(order, " ") != "kunci" {
		t.Errorf("urutannya %v, harusnya dikunci sebelum jendelanya hilang", order)
	}
	// yang tetap menyala seterusnya: kliknya berhenti di sana, tanpa membukanya
	sp.Touch = false
	w = showTestOverlay(t, h, sp)
	h.Priv.Ended("uji", "client keluar")
	testkit.WaitUntil("klik berhenti di jendelanya", t, func() bool { return !through() })
	winapi.ProcPostMessage.Call(w.Hwnd, 0x0201, 0, 0)
	time.Sleep(300 * time.Millisecond)
	if shownOverlay() != w {
		t.Fatal("dibuka padahal harus tetap menyala")
	}
}

// Penonton lain dihitung menurut pengontrolnya: sambungan lama pengontrol yang sama, sesi yang belum tersambung, dan Terminal tidak termasuk.
func TestViewersBut(t *testing.T) {
	h := &Host{Cfg: &config.Config{}, Sessions: map[string]*Session{}}
	add := func(sid, back string, up bool) *Session {
		s := &Session{H: h, Sid: sid}
		s.Up.Once.Store(up)
		h.Ends().Opened(sid, back, s, nil, func() { h.Sessions[sid] = s })
		return s
	}
	a := add("a", "", true)
	again := add("a2", "a", true) // pengontrol yang sama, menyambung ulang
	h.Sessions["a"] = a
	add("b", "", false)
	if x, y := h.viewersBut(a), h.viewersBut(again); y != 0 {
		t.Errorf("tanpa penonton lain: %d dan %d", x, y)
	}
	c := add("c", "", true)
	term := add("t", "", true)
	term.Term = &TermSess{}
	if n, m := h.viewersBut(again), h.viewersBut(c); n != 1 || m < 1 {
		t.Errorf("dua pengontrol: %d dan %d", n, m)
	}
}

// Layar privasi yang dibuka, digambar ulang, dan ditutup berkali-kali tidak menghabiskan objek GDI dan USER proses ini
// (batas Windows 10.000), baik ditutup pengontrol maupun dengan pintasan darurat, yang juga melepas hook-nya.
func TestPrivacyWindowLeaksNoObjects(t *testing.T) {
	h := privTestHost(t)
	sp := privacy.OverlaySpec{BG: "#0B0F25", FG: "#FFFFFF", Title: "PC ini sedang diakses dari jauh.", Sub: "Mohon jangan disentuh."}
	showTestOverlay(t, h, sp)
	h.Priv.Clear()
	privacy.OnOverlayKilled = nil // pintasan darurat di bawah tidak dicatat
	scr := privacy.WinScreen{}
	t.Cleanup(scr.Hide) // bila berhenti di tengah: jendela ini tidak punya pemilik yang menutupnya
	open := func() *privacy.OverlayWin {
		t.Helper()
		if _, _, err := scr.Show(sp); err != nil {
			t.Fatalf("overlay tidak bisa dipasang: %v (%s)", err, guiCount())
		}
		return shownOverlay()
	}
	cycles := func(n int, close func(w *privacy.OverlayWin)) {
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
	hide := func(*privacy.OverlayWin) { scr.Hide() }
	kill := func(w *privacy.OverlayWin) { winapi.ProcPostMessage.Call(w.Hwnd, privacy.OvMsgKill, 0, 0); w.Wait() }
	send, updateRect := winapi.OvUser32.NewProc("SendMessageW"), winapi.OvUser32.NewProc("GetUpdateRect")
	repaints := func(n int) {
		t.Helper()
		w := open()
		for range n {
			send.Call(w.Hwnd, privacy.OvMsgSpec, 0, 0) // seperti ganti preset
			winapi.ProcUpdateWindow.Call(w.Hwnd)
			testkit.WaitUntil("overlay digambar ulang", t, func() bool { r, _, _ := updateRect.Call(w.Hwnd, 0, 0); return r == 0 })
		}
		scr.Hide()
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

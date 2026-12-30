package app

// Panggilan Windows yang terikat thread atau menulis ke variabel Go: bentuk kursor, objek COM, dan ikon tray.

import (
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"fargrip/assets"
	"fargrip/internal/config"
	"fargrip/internal/host"
	"fargrip/internal/input"
	"fargrip/internal/power"
	"fargrip/internal/testkit"
	"fargrip/internal/wake"
	"fargrip/internal/winapi"

	"fyne.io/systray"
	"golang.org/x/sys/windows"
)

// busyCPU membuat semua prosesor sibuk, supaya Go sering memindahkan goroutine ke thread lain.
func busyCPU(t *testing.T) {
	var stop atomic.Bool
	t.Cleanup(func() { stop.Store(true) })
	for range runtime.GOMAXPROCS(0) {
		go func() {
			for !stop.Load() {
				runtime.Gosched()
			}
		}()
	}
}

// DC layar dikembalikan dari thread yang meminjamnya, dan tidak ada objek GDI yang menumpuk.
func TestCursorReturnsDC(t *testing.T) {
	var shapes []uintptr
	for _, id := range []uintptr{32512, 32513, 32649, 32644} { // panah, teks, tautan, tepi jendela
		if h, _, _ := winapi.User32.NewProc("LoadCursorW").Call(0, id); h != 0 {
			shapes = append(shapes, h)
		}
	}
	if len(shapes) == 0 {
		t.Skip("mesin ini tidak punya kursor")
	}
	if _, err := input.RenderCursor(shapes[0]); err != nil {
		t.Skipf("kursor tidak terbaca di mesin ini: %v", err)
	}
	get, release := input.GetDC, input.ReleaseDC
	defer func() { input.GetDC, input.ReleaseDC = get, release }()
	var thread uint32
	moved, refused := 0, 0
	input.GetDC = func() uintptr {
		thread = windows.GetCurrentThreadId()
		h := get()
		runtime.Gosched() // kesempatan pindah thread
		return h
	}
	input.ReleaseDC = func(hdc uintptr) bool {
		if windows.GetCurrentThreadId() != thread {
			moved++
		}
		ok := release(hdc)
		if !ok {
			refused++
		}
		return ok
	}
	count := func() uintptr {
		r, _, _ := winapi.User32.NewProc("GetGuiResources").Call(uintptr(windows.CurrentProcess()), 0)
		return r
	}
	busyCPU(t)
	before := count()
	for i := range 400 {
		if _, err := input.RenderCursor(shapes[i%len(shapes)]); err != nil {
			t.Fatal(err)
		}
	}
	if after := count(); moved != 0 || refused != 0 || after > before+20 {
		t.Errorf("dikembalikan dari thread lain %d kali, ditolak %d kali, objek GDI %d menjadi %d", moved, refused, before, after)
	}
}

// fakeCOM = objek COM tiruan dengan satu metode; variabel paket, jadi alamatnya tetap.
var fakeCOM struct {
	obj  uintptr
	vtbl [1]uintptr
}

// Jawaban yang ditulis objek COM ke variabel pemanggil tidak pernah hilang, sedalam apa pun tumpukannya.
func TestComCallKeepsAnswer(t *testing.T) {
	write := syscall.NewCallback(func(_, out, v uintptr) uintptr {
		*(*uintptr)(unsafe.Pointer(out)) = v
		return 0
	})
	fakeCOM.vtbl[0] = write
	fakeCOM.obj = uintptr(unsafe.Pointer(&fakeCOM.vtbl))
	var lost atomic.Int32
	var wg sync.WaitGroup
	for i := range 3000 {
		wg.Add(1)
		go func() { // goroutine baru: tumpukannya kecil, dan bertambah di titik yang berbeda-beda
			defer wg.Done()
			if atDepth(i%600, uintptr(unsafe.Pointer(&fakeCOM.obj)), uintptr(i)+1) != uintptr(i)+1 {
				lost.Add(1)
			}
		}()
		if i%50 == 49 {
			wg.Wait()
		}
	}
	wg.Wait()
	if n := lost.Load(); n != 0 {
		t.Errorf("%d dari 3000 jawaban hilang", n)
	}
}

//go:noinline
func atDepth(n int, obj, v uintptr) uintptr {
	if n > 0 {
		return atDepth(n-1, obj, v)
	}
	var out uintptr
	winapi.ComCall(obj, 0, uintptr(unsafe.Pointer(&out)), v)
	return out
}

// Pustaka ikon tray membuang ikonnya pada WM_ENDSESSION, juga bila shutdown-nya dibatalkan. Aplikasi yang tetap jalan memasangnya
// lagi.
func TestTrayIconComesBack(t *testing.T) {
	ready := make(chan struct{})
	go func() {
		runtime.LockOSThread()
		systray.Run(func() { systray.SetIcon(assets.Icon); close(ready) }, nil)
	}()
	select {
	case <-ready:
	case <-time.After(10 * time.Second):
		t.Skip("ikon tray tidak bisa dipasang di mesin ini")
	}
	hwnd := ownWindow("SystrayClass")
	if hwnd == 0 {
		t.Fatal("jendela ikon tray tidak ditemukan")
	}
	nid := struct {
		Size      uint32
		Wnd       uintptr
		ID, Flags uint32
		Rest      [960]byte
	}{Wnd: hwnd, ID: 100}
	nid.Size = 976         // NOTIFYICONDATAW
	there := func() bool { // NIM_MODIFY tanpa perubahan: hanya berhasil bila ikonnya ada
		r, _, _ := windows.NewLazySystemDLL("shell32.dll").NewProc("Shell_NotifyIconW").Call(1, uintptr(unsafe.Pointer(&nid)))
		return r != 0
	}
	if !there() {
		t.Skip("mesin ini tidak punya taskbar")
	}
	winapi.User32.NewProc("SendMessageW").Call(hwnd, wmEndSession, 0, 0)
	if there() {
		t.Fatal("pustakanya tidak lagi membuang ikonnya: trayBack tidak perlu lagi")
	}
	a := &App{wins: map[uintptr]*Win{}}
	a.quitting = true
	a.trayBack()
	time.Sleep(200 * time.Millisecond)
	if there() {
		t.Fatal("dipasang lagi walau aplikasinya sedang keluar")
	}
	a.quitting = false
	a.trayBack()
	testkit.WaitUntil("ikon tray kembali", t, there)
	// dari kabar shutdown yang dibatalkan sampai ikonnya kembali
	a.main = &Win{a: a, hwnd: 1}
	a.wins[1] = a.main
	old := theApp
	theApp = a
	defer func() { theApp = old }()
	winapi.User32.NewProc("SendMessageW").Call(hwnd, wmEndSession, 0, 0)
	appWndProc(1, wmEndSession, 0, 0)
	testkit.WaitUntil("ikon tray kembali sesudah shutdown dibatalkan", t, func() bool { a.drain(); return there() })
}

// Windows menjawab pertanyaan tentang keadaan tidurnya, di mesin apa pun, dan jawabannya ikut di info sistem laporan.
func TestPowerCapsRead(t *testing.T) {
	p, err := wake.PowerCaps()
	t.Logf("%+v, Modern Standby %s", p, power.StandbyText(p, err))
	if err != nil {
		t.Error(err)
	}
	if got := (&host.Host{Cfg: &config.Config{}}).FeedbackSys("dasbor", nil)["modern standby"]; got != power.StandbyText(p, err) {
		t.Errorf("info sistem laporan: %q", got)
	}
}

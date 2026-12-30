package app

import (
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"testing"
	"time"
	"unsafe"

	"fargrip/internal/host"
	"fargrip/internal/input"
	"fargrip/internal/privacy"
	"fargrip/internal/winapi"
)

// Nama yang dikirim memang menjadi kursor Windows yang sama di WebView2, jadi yang tampil di pengontrol membalik warna dan berputar seperti
// aslinya. Memindahkan mouse, jadi hanya di CI.
func TestCursorNamesInBrowser(t *testing.T) {
	if os.Getenv("CI") == "" {
		t.Skip("memindahkan mouse PC ini")
	}
	dir, err := os.MkdirTemp("", "fargrip-kursor")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir) // proses WebView2 bisa masih memegangnya sebentar
	t.Setenv("LOCALAPPDATA", dir)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<!doctype html><body style="margin:0;height:100vh;background:#fff">`))
	}))
	defer srv.Close()
	a := &App{r: &host.Running{Host: &host.Host{Sessions: map[string]*host.Session{}, Priv: privacy.NewPrivOwners(nil)}}, swallowed: map[uint32]string{}, wins: map[uintptr]*Win{}, tickets: map[string][]byte{}}
	was := theApp
	defer func() { theApp = was }()
	type result struct{ skip, want, got string }
	results := make(chan result, len(input.CursorCSS)+1)
	go func() {
		defer close(results)
		runtime.LockOSThread()               // tidak dilepas: thread-nya ikut berakhir bersama jendelanya
		winapi.ProcCoInitializeEx.Call(0, 2) // STA, syarat WebView2
		theApp = a
		w, err := a.newWin(false, srv.URL, "Uji", true)
		if err != nil {
			results <- result{skip: "WebView2 tidak bisa dibuka di mesin ini: " + err.Error()}
			return
		}
		a.main = w
		setPos, foreground := winapi.User32.NewProc("SetCursorPos"), winapi.User32.NewProc("SetForegroundWindow")
		foreground.Call(w.hwnd)
		var r winapi.Rect
		winapi.User32.NewProc("GetWindowRect").Call(w.hwnd, uintptr(unsafe.Pointer(&r)))
		x, y := (r.L+r.R)/2, (r.T+r.B)/2
		pump := func(d time.Duration, done func() bool) bool {
			var m winapi.WinMsg
			for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
				for {
					if got, _, _ := winapi.User32.NewProc("PeekMessageW").Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0, 1); got == 0 {
						break
					}
					winapi.ProcTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
					winapi.ProcDispatchMessage.Call(uintptr(unsafe.Pointer(&m)))
				}
				if done() {
					return true
				}
			}
			return false
		}
		n := int32(0)
		shows := func(css string, d time.Duration) (got string) {
			w.web.Eval(`document.body.style.cursor='` + css + `'`)
			pump(d, func() bool {
				n++
				setPos.Call(uintptr(x+n%7), uintptr(y)) // browser memilih kursornya saat mouse bergerak
				hc, _, ok := input.CurrentCursor()
				if got = input.StandardCursors()[hc]; !ok || hc == 0 {
					got = "tidak tampil"
				}
				return got == css
			})
			return got
		}
		if got := shows("text", 20*time.Second); got != "text" { // halamannya dimuat dulu
			results <- result{skip: "kursor di jendela uji: " + got}
			return
		}
		for _, css := range input.CursorCSS {
			results <- result{want: css, got: shows(css, 5*time.Second)}
		}
		winapi.ProcDestroyWindow.Call(w.hwnd)
	}()
	n := 0
	for r := range results {
		if r.skip != "" {
			t.Skip(r.skip)
		}
		if n++; r.got != r.want {
			t.Errorf("%s tampil sebagai kursor %q", r.want, r.got)
		}
	}
	t.Logf("%d nama tampil sebagai kursor Windows yang sama", n)
}

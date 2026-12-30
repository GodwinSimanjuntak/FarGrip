package main

import (
	"image"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"
	"unsafe"
)

// Kursor standar disebut namanya, dan gambarnya tetap ikut untuk pengontrol versi lama.
func TestStandardCursors(t *testing.T) {
	if len(standardCursors()) == 0 {
		t.Skip("mesin ini tidak punya kursor")
	}
	for id, css := range cursorCSS {
		h, _, _ := procLoadCursor.Call(0, id)
		if h == 0 {
			t.Logf("%d (%s) tidak ada di mesin ini", id, css)
			continue
		}
		s := cursorShape(h)
		if s.CSS != css || !strings.HasPrefix(s.Img, "data:image/png;base64,") || s.light != "" || s.inv != nil {
			t.Errorf("%d: %q, gambarnya %d huruf; seharusnya %q", id, s.CSS, len(s.Img), css)
		}
	}
	if s := cursorShape(0xbad); s.CSS != "default" || s.Img != "" { // daripada kursor sebelumnya yang tertinggal
		t.Errorf("kursor yang tidak terbaca: %+v", s)
	}
}

// Kursor buatan aplikasi yang membalik warna mengikuti terang gelapnya layar yang sungguh ada di bawahnya.
func TestCursorOverScreen(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	and, xor := make([]byte, 128), make([]byte, 128)
	for i := range and {
		and[i] = 0xff
	}
	for i := range 32 { // tanda + selebar 32 titik, titik tunjuknya di tengah
		xor[16*4+i/8] |= 0x80 >> (i % 8)
		xor[i*4+2] |= 0x80
	}
	hc, _, err := user32.NewProc("CreateCursor").Call(0, 16, 16, 32, 32, uintptr(unsafe.Pointer(&and[0])), uintptr(unsafe.Pointer(&xor[0])))
	if hc == 0 {
		t.Skipf("kursor uji tidak bisa dibuat: %v", err)
	}
	defer user32.NewProc("DestroyCursor").Call(hc)
	s := cursorShape(hc)
	if s.CSS != "" || s.HX != 16 || s.HY != 16 || len(s.inv) != 63 || s.light == "" || s.light == s.Img {
		t.Fatalf("tanda + dibaca sebagai %q di %d,%d dengan %d titik yang membalik warna", s.CSS, s.HX, s.HY, len(s.inv))
	}
	for _, c := range []struct {
		style uintptr
		dark  bool
	}{{0x4, true}, {0x6, false}} { // SS_BLACKRECT, SS_WHITERECT
		h, _, err := procCreateWindowEx.Call(0x08000088 /* di atas, tanpa fokus, tanpa taskbar */, uintptr(unsafe.Pointer(utf16("STATIC"))), 0, 0x90000000|c.style, 40, 40, 200, 200, 0, 0, 0, 0)
		if h == 0 {
			t.Skipf("jendela uji tidak bisa dibuat (mesin tanpa desktop): %v", err)
		}
		procUpdateWindow.Call(h)
		got, start := !c.dark, time.Now()
		for got != c.dark && time.Since(start) < 3*time.Second { // sampai Windows menggambarnya ke layar
			time.Sleep(20 * time.Millisecond)
			got = darkUnder(image.Pt(140, 140), s.inv, !c.dark)
		}
		if got != c.dark {
			t.Errorf("jendela gelap %v terbaca gelap %v", c.dark, got)
		}
		at, n := time.Now(), 0
		for ; time.Since(at) < 300*time.Millisecond; n++ {
			darkUnder(image.Pt(140, 140), s.inv, false)
		}
		t.Logf("gelap %v: sekali membaca layar %.1f ms", c.dark, 300/float64(n))
		procDestroyWindow.Call(h)
	}
}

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
	a := &App{r: &Running{Host: &Host{sessions: map[string]*Session{}, priv: newPrivOwners(nil)}}, swallowed: map[uint32]string{}, wins: map[uintptr]*Win{}, tickets: map[string][]byte{}}
	was := theApp
	defer func() { theApp = was }()
	type result struct{ skip, want, got string }
	results := make(chan result, len(cursorCSS)+1)
	go func() {
		defer close(results)
		runtime.LockOSThread()        // tidak dilepas: thread-nya ikut berakhir bersama jendelanya
		procCoInitializeEx.Call(0, 2) // STA, syarat WebView2
		theApp = a
		w, err := a.newWin(false, srv.URL, "Uji", true)
		if err != nil {
			results <- result{skip: "WebView2 tidak bisa dibuka di mesin ini: " + err.Error()}
			return
		}
		a.main = w
		setPos, foreground := user32.NewProc("SetCursorPos"), user32.NewProc("SetForegroundWindow")
		foreground.Call(w.hwnd)
		var r rect
		user32.NewProc("GetWindowRect").Call(w.hwnd, uintptr(unsafe.Pointer(&r)))
		x, y := (r.L+r.R)/2, (r.T+r.B)/2
		pump := func(d time.Duration, done func() bool) bool {
			var m winMsg
			for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
				for {
					if got, _, _ := user32.NewProc("PeekMessageW").Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0, 1); got == 0 {
						break
					}
					procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
					procDispatchMessage.Call(uintptr(unsafe.Pointer(&m)))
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
				hc, _, ok := currentCursor()
				if got = standardCursors()[hc]; !ok || hc == 0 {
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
		for _, css := range cursorCSS {
			results <- result{want: css, got: shows(css, 5*time.Second)}
		}
		procDestroyWindow.Call(w.hwnd)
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

package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"runtime"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/jchv/go-webview2/pkg/edge"

	"fargrip/internal/host"
	"fargrip/internal/privacy"
	"fargrip/internal/winapi"
)

// embedIn menulis nomor jendela ke kolom pertama edge.Chromium
func TestChromiumHwnd(t *testing.T) {
	if f := reflect.TypeOf((*edge.Chromium)(nil)).Elem().Field(0); f.Name != "hwnd" || f.Type.Kind() != reflect.Uintptr || f.Offset != 0 {
		t.Fatalf("kolom pertamanya sekarang %s %s", f.Name, f.Type)
	}
}

// Semua jendela memakai lingkungan jendela pertama. Lingkungan yang sudah tidak bisa dipakai diganti yang baru.
func TestWindowsShareWebView(t *testing.T) {
	dir, err := os.MkdirTemp("", "uji-webview-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	t.Setenv("LOCALAPPDATA", dir)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `<!doctype html><script>window.chrome.webview.postMessage(JSON.stringify({cmd:'uji',text:typeof window.external.invoke}))</script>`)
	}))
	defer srv.Close()
	a := &App{r: &host.Running{Host: &host.Host{Sessions: map[string]*host.Session{}, Priv: privacy.NewPrivOwners(nil)}}, swallowed: map[uint32]string{}, wins: map[uintptr]*Win{}, tickets: map[string][]byte{}}
	was, over := theApp, make(chan string, 1)
	defer func() { theApp = was }()
	go func() {
		runtime.LockOSThread()
		winapi.ProcCoInitializeEx.Call(0, 2)
		theApp = a
		open := func(session bool) (*Win, string) {
			w, err := a.newWin(session, srv.URL, "Uji", false)
			if err != nil {
				return nil, "WebView2 tidak bisa dibuka di mesin ini: " + err.Error()
			}
			if a.main == nil {
				a.main = w
			}
			answer := ""
			w.web.MessageCallback = func(raw string) {
				var m struct{ Cmd, Text string }
				if json.Unmarshal([]byte(raw), &m) == nil && m.Cmd == "uji" {
					answer = m.Text
				}
			}
			var m winapi.WinMsg
			for answer == "" {
				if r, _, _ := winapi.ProcGetMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0); int32(r) <= 0 {
					return nil, "loop pesannya berhenti"
				}
				winapi.ProcTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
				winapi.ProcDispatchMessage.Call(uintptr(unsafe.Pointer(&m)))
			}
			if answer != "function" {
				return nil, "halamannya menjawab " + answer
			}
			return w, ""
		}
		first, why := open(false)
		if why != "" {
			over <- why
			return
		}
		for i := 0; i < 2; i++ {
			w, why := open(true)
			if why == "" && w.web.Environment() != first.web.Environment() {
				why = "jendela sesi membuat lingkungannya sendiri"
			}
			if why != "" {
				over <- why
				return
			}
		}
		// seperti yang dijawab WebView2 untuk versi yang sudah dihapus: jendelanya gagal, lewat callback
		type com struct{ vtbl *[8]uintptr }
		one := syscall.NewCallback(func(uintptr) uintptr { return 1 })
		gone := &com{&[8]uintptr{one, one, one, syscall.NewCallback(func(_, _, done uintptr) uintptr {
			syscall.SyscallN((*(**com)(unsafe.Pointer(&done))).vtbl[3], done, 0x8007139F, 0) // ERROR_INVALID_STATE
			return 0
		})}}
		a.webEnv = (*edge.ICoreWebView2Environment)(unsafe.Pointer(gone))
		w, why := open(true)
		if why == "" && (a.webEnv != w.web.Environment() || unsafe.Pointer(a.webEnv) == unsafe.Pointer(gone)) {
			why = "lingkungan yang mati tetap dipakai"
		}
		over <- why
	}()
	select {
	case why := <-over:
		if why != "" {
			t.Fatal(why)
		}
	case <-time.After(60 * time.Second):
		t.Fatal("tidak selesai")
	}
}

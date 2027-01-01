package app

import (
	"log"
	"time"
	"unsafe"

	"github.com/jchv/go-webview2/pkg/edge"

	"fargrip/internal/winapi"
)

// Semua jendela aplikasi ini memakai satu lingkungan WebView2, yang dibuat jendela pertama. Windows memperbarui WebView2 sendiri selagi
// aplikasinya jalan. Lingkungan yang dibuat sesudah itu memakai versi barunya, dan WebView2 menolak jendelanya selama jendela lain dengan
// folder data yang sama masih memakai versi lama: jendela sesi tidak bisa dibuka sampai aplikasinya dibuka ulang.

const (
	webWait  = 20 * time.Second // paling lama menunggu satu jendela WebView2 siap
	webAgain = 8 * time.Second  // selama ini jendela pertama dicoba lagi
)

var (
	procPeekMessage = winapi.User32.NewProc("PeekMessageW")
	procMsgWait     = winapi.User32.NewProc("MsgWaitForMultipleObjects")
)

// openWeb menyalakan WebView2 di jendela w. fresh membuat objeknya: yang gagal dimulai tidak bisa dipakai lagi.
func (a *App) openWeb(w *Win, fresh func() *edge.Chromium) error {
	w.web = fresh()
	if a.webEnv != nil {
		if err := startWeb(func(h uintptr) bool { return embedIn(w.web, a.webEnv, h) }, w.hwnd); err == nil {
			return nil
		}
		a.webEnv, w.web = nil, fresh() // proses WebView2-nya sudah mati dan versinya sudah dihapus
	}
	err := startWeb(w.web.Embed, w.hwnd)
	// FarGrip yang baru ditutup (tombol "Mulai ulang", update) meninggalkan proses WebView2-nya sebentar, dan versinya bisa sudah lama
	for end := time.Now().Add(webAgain); err != nil && !w.session && time.Now().Before(end); {
		time.Sleep(500 * time.Millisecond)
		w.web = fresh()
		if err = startWeb(w.web.Embed, w.hwnd); err == nil {
			log.Printf("WebView2 jalan sesudah dicoba lagi")
		}
	}
	if err == nil {
		a.webEnv = w.web.Environment()
	}
	return err
}

// embedIn = web.Embed(hwnd) di lingkungan env yang sudah ada. go-webview2 selalu membuat lingkungannya sendiri, dan hanya di sana nomor
// jendelanya diisi: kolom pertama edge.Chromium (dijaga TestChromiumHwnd).
func embedIn(web *edge.Chromium, env *edge.ICoreWebView2Environment, hwnd uintptr) bool {
	*(*uintptr)(unsafe.Pointer(web)) = hwnd
	web.EnvironmentCompleted(0, env) // meminta jendelanya; jawabannya datang lewat antrean pesan
	var m winapi.WinMsg
	for end := time.Now().Add(webWait); web.GetController() == nil; {
		left := time.Until(end)
		if left <= 0 {
			log.Printf("WebView2 tidak menjawab selama %v", webWait)
			return false
		}
		procMsgWait.Call(0, 0, 0, uintptr(left.Milliseconds()+1), 0x04FF) // QS_ALLINPUT
		for web.GetController() == nil {
			if r, _, _ := procPeekMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0, 1); r == 0 { // PM_REMOVE
				break
			}
			if m.Message == 0x0012 { // WM_QUIT: untuk loop utama
				winapi.ProcPostQuitMessage.Call(m.WParam)
				return false
			}
			winapi.ProcTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
			winapi.ProcDispatchMessage.Call(uintptr(unsafe.Pointer(&m)))
		}
	}
	web.Init("window.external={invoke:s=>window.chrome.webview.postMessage(s)}") // seperti di Embed
	return true
}

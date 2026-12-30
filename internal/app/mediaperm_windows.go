package app

// Izin mikrofon dan kamera per jendela WebView2. go-webview2 mengizinkan semua yang diminta halaman (SetGlobalPermission); di sini
// mikrofon dan kamera diputuskan lagi menurut mediaMay.

import (
	"log"
	"sync"
	"sync/atomic"
	"syscall"
	"unsafe"

	"fargrip/internal/winapi"

	"github.com/jchv/go-webview2/pkg/edge"
	"golang.org/x/sys/windows"
)

// mediaGuard = ICoreWebView2PermissionRequestedEventHandler milik satu jendela. Keputusannya ditulis sesudah semua penangan lain
// selesai (deferral), jadi selalu yang terakhir, dan tidak pernah disimpan di profil: tiap permintaan ditanyakan lagi ke sini.
type mediaGuard struct {
	vtbl *[4]uintptr
	w    atomic.Pointer[Win] // nil = jendelanya sudah ditutup: ditolak
	run  func(func())        // App.dispatch
}

var (
	mediaVtbl [4]uintptr
	mediaOnce sync.Once
	// semua penangan yang pernah dipasang: WebView2 masih memegang alamatnya sesudah jendelanya ditutup (hanya thread jendela)
	mediaGuards   []*mediaGuard
	iidMediaArgs3 = windows.GUID{Data1: 0xe61670bc, Data2: 0x3dce, Data3: 0x4177, Data4: [8]byte{0x86, 0xd2, 0xc6, 0x29, 0xae, 0x3c, 0xb6, 0xac}}
)

func newMediaGuard(w *Win, run func(func())) *mediaGuard {
	mediaOnce.Do(func() {
		mediaVtbl = [4]uintptr{
			syscall.NewCallback(func(this, _, out uintptr) uintptr { *(*uintptr)(unsafe.Pointer(out)) = this; return 0 }),
			syscall.NewCallback(func(uintptr) uintptr { return 1 }), // hidup selama prosesnya (mediaGuards)
			syscall.NewCallback(func(uintptr) uintptr { return 1 }),
			syscall.NewCallback(func(this, _, args uintptr) uintptr {
				(*mediaGuard)(unsafe.Pointer(this)).asked(args)
				return 0
			}),
		}
	})
	g := &mediaGuard{vtbl: &mediaVtbl, run: run}
	g.w.Store(w)
	mediaGuards = append(mediaGuards, g)
	return g
}

func (g *mediaGuard) may() bool {
	w := g.w.Load()
	return w != nil && mediaMay(w.session, w.a.r.Host.SessionCount())
}

func (g *mediaGuard) asked(args uintptr) {
	var kind uint32
	if winapi.ComCall(args, 4, uintptr(unsafe.Pointer(&kind))) != 0 || kind != 1 && kind != 2 { // mikrofon, kamera; selain itu urusan go-webview2
		return
	}
	set := func() {
		ok := g.may()
		var a3 uintptr
		if winapi.ComCall(args, 0, uintptr(unsafe.Pointer(&iidMediaArgs3)), uintptr(unsafe.Pointer(&a3))) == 0 && a3 != 0 {
			ok = winapi.ComCall(a3, 12, 0) == 0 && ok // put_SavesInProfile(FALSE)
			winapi.ComCall(a3, 2)
		} else { // WebView2 lama: izinnya tersimpan, dan permintaan berikutnya, juga dari dasbor, tidak ditanyakan lagi
			ok = false
		}
		state := uintptr(2) // Deny
		if ok {
			state = 1
		}
		winapi.ComCall(args, 7, state) // put_State
	}
	set()
	var def uintptr
	if winapi.ComCall(args, 8, uintptr(unsafe.Pointer(&def))) != 0 || def == 0 { // GetDeferral
		return
	}
	winapi.ComCall(args, 1)
	g.run(func() {
		set()
		winapi.ComCall(def, 3) // Complete
		winapi.ComCall(def, 2)
		winapi.ComCall(args, 2)
	})
}

// guardMedia memasang penjaganya di jendela ini, sebelum halamannya dimuat. Bila tidak bisa, semua permintaan jendela ini ditolak,
// juga clipboard-nya.
func (w *Win) guardMedia() {
	if ctl := w.web.GetController(); ctl != nil {
		var wv uintptr
		if winapi.ComCall(uintptr(unsafe.Pointer(ctl)), 25, uintptr(unsafe.Pointer(&wv))) == 0 && wv != 0 { // get_CoreWebView2
			defer winapi.ComCall(wv, 2)
			g := newMediaGuard(w, w.a.dispatch)
			var token int64
			if winapi.ComCall(wv, 23, uintptr(unsafe.Pointer(g)), uintptr(unsafe.Pointer(&token))) == 0 { // add_PermissionRequested
				w.media = g
				return
			}
		}
	}
	log.Printf("izin mikrofon dan kamera tidak bisa dijaga: semua permintaan jendela ini ditolak")
	w.web.SetGlobalPermission(edge.CoreWebView2PermissionStateDeny)
}

package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"fargrip/internal/host"
	"fargrip/internal/lend"
	"fargrip/internal/privacy"
	"fargrip/internal/testkit"
	"fargrip/internal/winapi"

	"golang.org/x/sys/windows"
)

// fakePermArgs = argumen PermissionRequested tiruan (COM): memeriksa yang akhirnya diterima WebView2.
type fakePermArgs struct {
	vtbl  *[13]uintptr
	kind  uint32
	old   bool // WebView2 tanpa ICoreWebView2PermissionRequestedEventArgs3
	state uintptr
	saved bool
	done  int // deferral selesai
	final uintptr
}

var (
	fakePermVtbl [13]uintptr
	fakeDefVtbl  [4]uintptr
	fakePermNow  *fakePermArgs // satu permintaan pada satu waktu
	fakeDef      = struct{ vtbl *[4]uintptr }{&fakeDefVtbl}
)

func newFakePermArgs(kind uint32, old bool) *fakePermArgs {
	if fakePermVtbl[0] == 0 {
		one := syscall.NewCallback(func(uintptr) uintptr { return 1 })
		fakeDefVtbl = [4]uintptr{0, one, one, syscall.NewCallback(func(uintptr) uintptr { fakePermNow.done++; fakePermNow.final = fakePermNow.state; return 0 })}
		fakePermVtbl = [13]uintptr{
			0: syscall.NewCallback(func(this, iid, out uintptr) uintptr {
				if fakePermNow.old || *(*windows.GUID)(unsafe.Pointer(iid)) != iidMediaArgs3 {
					return 0x80004002
				}
				*(*uintptr)(unsafe.Pointer(out)) = this
				return 0
			}), 1: one, 2: one,
			4: syscall.NewCallback(func(_, out uintptr) uintptr { *(*uint32)(unsafe.Pointer(out)) = fakePermNow.kind; return 0 }),
			7: syscall.NewCallback(func(_, v uintptr) uintptr { fakePermNow.state = v; return 0 }),
			8: syscall.NewCallback(func(_, out uintptr) uintptr {
				*(*uintptr)(unsafe.Pointer(out)) = uintptr(unsafe.Pointer(&fakeDef))
				return 0
			}),
			12: syscall.NewCallback(func(_, v uintptr) uintptr { fakePermNow.saved = v != 0; return 0 }),
		}
	}
	return &fakePermArgs{vtbl: &fakePermVtbl, kind: kind, old: old, saved: true}
}

func TestMediaPermissionPerWindow(t *testing.T) {
	const allow, deny, mic, cam, clipboard = 1, 2, 1, 2, 6
	h := &host.Host{Sessions: map[string]*host.Session{}}
	a := &App{r: &host.Running{Host: h}}
	for _, c := range []struct {
		what    string
		session bool
		kind    uint32
		old     bool
		before  func(g *mediaGuard) // sebelum permintaannya
		between func(g *mediaGuard) // sesudah penangan ini, sebelum deferral-nya selesai
		want    uintptr
	}{
		{what: "mikrofon di jendela sesi", session: true, kind: mic, want: allow},
		{what: "kamera di jendela sesi", session: true, kind: cam, want: allow},
		{what: "mikrofon di dasbor", kind: mic, want: deny},
		{what: "kamera di dasbor", kind: cam, want: deny},
		{what: "PC ini sedang dikendalikan", session: true, kind: mic, before: func(*mediaGuard) { h.Sessions["s"] = &host.Session{} }, want: deny},
		{what: "sedang dibuka Terminal-nya", session: true, kind: cam, before: func(*mediaGuard) { h.Sessions["s"] = &host.Session{Term: &host.TermSess{}} }, want: deny},
		{what: "mulai dikendalikan sesaat sebelum dijawab", session: true, kind: mic, between: func(*mediaGuard) { h.Sessions["s"] = &host.Session{} }, want: deny},
		{what: "jendelanya sudah ditutup", session: true, kind: mic, between: func(g *mediaGuard) { g.w.Store(nil) }, want: deny},
		{what: "WebView2 lama, izinnya akan tersimpan", session: true, kind: mic, old: true, want: deny},
	} {
		clear(h.Sessions)
		var late []func()
		g := newMediaGuard(&Win{a: a, session: c.session}, func(f func()) { late = append(late, f) })
		f := newFakePermArgs(c.kind, c.old)
		fakePermNow = f
		if c.before != nil {
			c.before(g)
		}
		winapi.ComCall(uintptr(unsafe.Pointer(g)), 3, 0, uintptr(unsafe.Pointer(f))) // Invoke
		if c.between != nil {
			c.between(g)
		}
		f.state = allow // go-webview2 mengizinkan semuanya, juga bila penangannya jalan belakangan
		for _, x := range late {
			x()
		}
		if f.done != 1 || f.final != c.want || !c.old && f.saved {
			t.Errorf("%s: izin %d, seharusnya %d (deferral %d kali, disimpan di profil: %v)", c.what, f.final, c.want, f.done, f.saved)
		}
	}
	clear(h.Sessions)
	g := newMediaGuard(&Win{a: a}, func(f func()) { t.Error("izin clipboard ikut ditunda") })
	f := newFakePermArgs(clipboard, false)
	fakePermNow = f
	winapi.ComCall(uintptr(unsafe.Pointer(g)), 3, 0, uintptr(unsafe.Pointer(f)))
	if f.state != 0 {
		t.Error("izin clipboard ikut diputuskan di sini")
	}
}

// Dengan WebView2 sungguhan, dan kamera virtual OBS yang asli sebagai kamera PC ini: hanya jendela sesi yang mendapatnya, dan izinnya tidak
// tertinggal untuk dasbor. Yang tampil di sana gambar kita: program rapat berbasis Chromium di PC yang diremote membukanya dengan cara
// yang sama.
func TestMediaInWebView(t *testing.T) {
	testOBSCam(t)
	cam, err := lend.OpenCam()
	if err != nil {
		t.Fatal(err)
	}
	defer cam.Close()
	red := solid(lend.CamW, lend.CamH, byte(testkit.YuvRed[0]))
	for i := lend.CamW * lend.CamH; i < len(red.Data); i += 2 {
		red.Data[i], red.Data[i+1] = byte(testkit.YuvRed[1]), byte(testkit.YuvRed[2])
	}
	quit, fed := make(chan struct{}), make(chan struct{})
	go func() { // seperti pengontrol yang kameranya terus menyala: tanpa gambar baru kameranya menjadi netral
		defer close(fed)
		for {
			cam.Put(red)
			select {
			case <-quit:
				return
			case <-time.After(100 * time.Millisecond):
			}
		}
	}()
	defer func() { close(quit); <-fed }()
	dir, err := os.MkdirTemp("", "fargrip-mickam")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir) // proses WebView2 bisa masih memegangnya sebentar
	t.Setenv("LOCALAPPDATA", dir)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `<!doctype html><script>navigator.mediaDevices.getUserMedia({video:true}).then(async s=>{
const t=s.getTracks()[0],r=new MediaStreamTrackProcessor({track:t}).readable.getReader(),c=new OffscreenCanvas(8,8).getContext('2d');let p='kosong';
for(const end=Date.now()+8000;Date.now()<end&&p!=='merah';){const f=(await r.read()).value;if(!f)break;c.drawImage(f,0,0,8,8);f.close();
p=c.getImageData(4,4,1,1).data.slice(0,3).join();const [R,G,B]=p.split(',');if(R>200&&G<60&&B<60)p='merah'}
const list=async()=>(await navigator.mediaDevices.enumerateDevices()).filter(d=>d.kind==='videoinput').map(d=>d.label||'tanpa nama').join();
const a=await list();t.stop();return t.label+' '+p+', daftarnya: '+a+', sesudah dimatikan: '+await list()},e=>e.name).then(r=>window.chrome.webview.postMessage(JSON.stringify({cmd:'uji',text:r})))</script>`)
	}))
	defer srv.Close()
	h := &host.Host{Sessions: map[string]*host.Session{}, Priv: privacy.NewPrivOwners(nil)}
	a := &App{r: &host.Running{Host: h}, swallowed: map[uint32]string{}, wins: map[uintptr]*Win{}, tickets: map[string][]byte{}}
	type step struct {
		what       string
		session    bool
		controlled bool
		want       string
	}
	steps := []step{{"dasbor", false, false, "NotAllowedError"}, {"jendela sesi", true, false, lend.CamName + " merah, daftarnya: " + lend.CamName + ", sesudah dimatikan: " + lend.CamName},
		{"jendela sesi selagi PC ini dikendalikan", true, true, "NotAllowedError"}, {"dasbor sesudah jendela sesi pernah diizinkan", false, false, "NotAllowedError"}}
	got, over := make(chan [2]string, len(steps)), make(chan string, 1)
	was := theApp
	go func() {
		runtime.LockOSThread()               // tidak dilepas: thread-nya ikut berakhir bersama jendelanya
		winapi.ProcCoInitializeEx.Call(0, 2) // STA, syarat WebView2; di aplikasi go-webview2 melakukannya di thread utama
		theApp = a
		for _, s := range steps {
			clear(h.Sessions)
			if s.controlled {
				h.Sessions["s"] = &host.Session{}
			}
			w, err := a.newWin(s.session, srv.URL, "Uji", false)
			if err != nil {
				over <- "WebView2 tidak bisa dibuka di mesin ini: " + err.Error()
				return
			}
			if a.main == nil {
				a.main = w // tujuan dispatch; pesan ke jendela ini tidak menutup aplikasinya, karena loop-nya di bawah
			}
			answer := ""
			w.web.MessageCallback = func(raw string) {
				var m struct{ Cmd, Text string }
				if json.Unmarshal([]byte(raw), &m) == nil && m.Cmd == "uji" {
					answer = m.Text
				}
			}
			if w.media == nil {
				answer = "penjaga izinnya tidak terpasang"
			}
			var m winapi.WinMsg
			for answer == "" {
				if r, _, _ := winapi.ProcGetMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0); int32(r) <= 0 {
					answer = "loop pesannya berhenti"
					break
				}
				winapi.ProcTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
				winapi.ProcDispatchMessage.Call(uintptr(unsafe.Pointer(&m)))
			}
			got <- [2]string{s.what, answer}
		}
		over <- ""
	}()
	defer func() { theApp = was }()
	for i := 0; ; i++ {
		select {
		case r := <-got:
			if r[1] != steps[i].want {
				t.Errorf("%s: getUserMedia menghasilkan %q, seharusnya %q", r[0], r[1], steps[i].want)
			}
		case why := <-over:
			if why != "" {
				t.Fatal(why)
			}
			if len(got) == 0 {
				return
			}
		case <-time.After(60 * time.Second):
			t.Skip("WebView2 di mesin ini tidak menjawab")
		}
	}
}

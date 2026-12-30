package app

import (
	"fmt"
	"os"
	"runtime"
	"testing"

	"fargrip/internal/config"
	"fargrip/internal/host"
	"fargrip/internal/power"
	"fargrip/internal/proto"
	"fargrip/internal/testkit"

	"github.com/pion/webrtc/v4"
)

// Aplikasi keluar: kiriman dan unduhan yang belum selesai dibuang, dan tidak ada file baru. Windows dimatikan: sama, dan sesi ke PC ini
// diakhiri. Pemasang program lain meminta aplikasinya ditutup: yang belum selesai juga dibuang, tapi sesinya bisa tetap hidup, jadi
// pengirimnya diberi tahu dan file berikutnya dilayani. Jendela sesi, yang ditutup atau yang mendapat pesan Windows yang sama, tidak
// membuang apa pun.
func TestFileRecvQuit(t *testing.T) {
	testkit.StayDir(t)
	srv, _, _ := revokeHub(t)
	hub := proto.NewWS(testkit.HubDial(t, testkit.WsBase(srv.URL)+"/ws/client"))
	testkit.SetVar(t, &power.WindowsRestarts, func() bool { return false })
	const closeApp = 1 // ENDSESSION_CLOSEAPP
	for name, c := range map[string]struct {
		hwnd, msg, wp, lp uintptr
		gone, told        bool // yang belum selesai dibuang; pengirimnya diberi tahu
		takes, saves      bool // kiriman berikutnya ke PC ini, dan unduhan berikutnya dari sini, dilayani
	}{
		"aplikasi keluar":                          {mainWin, wmDestroy, 0, 0, true, false, false, false},
		"Windows dimatikan":                        {mainWin, wmEndSession, 1, 0, true, false, false, true},
		"Windows meminta ditutup":                  {mainWin, wmEndSession, 1, closeApp, true, true, true, true},
		"Windows meminta ditutup, di jendela sesi": {sessionWin, wmEndSession, 1, closeApp, false, false, true, true},
		"Windows batal dimatikan":                  {mainWin, wmEndSession, 0, 0, false, false, true, true},
		"jendela sesi ditutup":                     {sessionWin, wmDestroy, 0, 0, false, false, true, true},
	} {
		t.Run(name, func(t *testing.T) {
			dir, next := t.TempDir(), t.TempDir()
			f, x := newFakeFileRecv(), newFsLocalT(t)
			f.H.Fs = x.fl
			f.H.Cfg, f.H.Sessions = &config.Config{}, map[string]*host.Session{}
			for sid, file := range map[string]*host.FileRecv{"sesi-layar": f.FileRecv, "sesi-terminal": nil} {
				pc, err := webrtc.NewPeerConnection(webrtc.Configuration{})
				if err != nil {
					t.Fatal(err)
				}
				f.H.Sessions[sid] = &host.Session{H: f.H, Sid: sid, Sig: hub, Pc: pc, Input: f.In, File: file}
			}
			defer f.H.AbortFiles(host.QuitWait)
			open := func(dir string) map[string]any {
				return x.json("POST", "/api/local/fs/open", map[string]any{"dir": dir, "rel": "unduhan.bin", "size": 4})
			}
			finish := func(o map[string]any) map[string]any {
				x.do("POST", fmt.Sprint("/api/local/fs/chunk?id=", o["id"]), []byte("isi!"), nil)
				return x.json("POST", "/api/local/fs/close", map[string]any{"id": o["id"], "ok": true})
			}
			saved := func(a []map[string]any) bool { return len(a) == 1 && a[0]["t"] == "saved" }

			f.ask(testkit.Begin("kiriman.bin", 4, "to", "dir", "dir", dir), "is")
			o := open(dir)
			if ents, _ := os.ReadDir(dir); len(ents) != 2 {
				t.Fatalf("file ujinya tidak dibuka: %v, %v", ents, o)
			}
			a := f.during(func() { appClose(f.H, false, c.hwnd, c.msg, c.wp, c.lp) })
			if ents, _ := os.ReadDir(dir); (len(ents) == 0) != c.gone {
				t.Errorf("yang belum selesai: %v", ents)
			}
			if told := len(a) == 1 && a[0]["t"] == "error"; told != c.told || !told && len(a) != 0 {
				t.Errorf("pengirimnya diberi tahu %v", a)
			}
			// sisa file yang dibuang tidak dijawab lagi: jawabannya akan dianggap untuk file berikutnya
			if a := f.ask("i!", testkit.EndMsg); saved(a) == c.gone || c.gone && len(a) != 0 {
				t.Errorf("sisa kirimannya dijawab %v", a)
			}
			if r := finish(o); (r["path"] != nil) == c.gone {
				t.Errorf("sisa unduhannya dijawab %v", r)
			}
			if a := f.ask(testkit.Begin("kiriman.bin", 4, "to", "dir", "dir", next), "isi!", testkit.EndMsg); saved(a) != c.takes || !c.takes && len(a) != 0 {
				t.Errorf("kiriman berikutnya dijawab %v", a)
			}
			if r := finish(open(next)); (r["path"] != nil) != c.saves {
				t.Errorf("unduhan berikutnya dijawab %v", r)
			}
			want := 0
			for _, on := range []bool{c.takes, c.saves} {
				if on {
					want++
				}
			}
			if ents, _ := os.ReadDir(next); len(ents) != want {
				t.Errorf("file berikutnya: %v", ents)
			}
		})
	}
}

const mainWin, sessionWin = 1, 2 // nomor kedua jendela di appClose

// appClose menyampaikan satu pesan Windows ke jendela hwnd milik aplikasi yang memakai host h; restart = aplikasinya akan dimulai ulang.
func appClose(h *host.Host, restart bool, hwnd, msg, wp uintptr, lp ...uintptr) {
	was, w := theApp, &Win{}
	theApp = &App{r: &host.Running{Host: h}, main: w, restart: restart, wins: map[uintptr]*Win{mainWin: w, sessionWin: {session: true}}}
	defer func() { theApp = was }()
	<-testkit.Background(func() {
		runtime.LockOSThread() // WM_QUIT yang diminta wmDestroy hilang bersama thread ini
		appWndProc(hwnd, msg, wp, append(lp, 0)[0])
	})
}

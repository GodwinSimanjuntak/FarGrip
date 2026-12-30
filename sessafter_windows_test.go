//go:build windows

package main

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"golang.org/x/sys/windows"
)

// afterHost = host dengan "password baru setiap sesi selesai" menyala, tersambung ke hub uji. Kunci PC hanya dicatat di kanal.
func afterHost(t *testing.T) (*Host, *wsConn, chan bool) {
	t.Helper()
	stayDir(t)
	(&Config{ID: testHostID, Password: pwOnce, Key: strings.Repeat("k", 32), RotatePw: true}).save()
	h := cfgHost(t, "app")
	srv, _, _ := revokeHub(t)
	hub := newWS(hubDial(t, wsBase(srv.URL)+"/ws/client"))
	h.hubWS.Store(hub)
	locks := make(chan bool, 4)
	h.ends().lock = func(asked bool) bool { locks <- asked; return true }
	return h, hub, locks
}

// afterOpen membuka sesi layar yang pernah tersambung lewat pintu masuk yang sebenarnya (addSession).
func afterOpen(t *testing.T, h *Host, sid, back string) *Session {
	t.Helper()
	cred := newSessCred("pw", "")
	cred.back = back
	s := endSess(t, h, endMedia(1), sid, cred)
	h.mu.Lock()
	delete(h.sessions, sid)
	h.mu.Unlock()
	s.ke = []byte("ke-" + sid)
	s.up.once.Store(true)
	if !h.addSession(s) {
		t.Fatal("sesinya ditolak")
	}
	return s
}

func wantAfter(t *testing.T, h *Host, locks chan bool, when, was string, ends int) {
	t.Helper()
	if n, pw := len(locks), h.authConf().Password; n != ends || (pw != was) != (ends > 0) {
		t.Fatalf("%s: dikerjakan %d kali, password %q (tadinya %q)", when, n, pw, was)
	}
}

// Jaringan putus dengan kedua pengaturan menyala: password dan layar PC tetap sampai pengontrolnya kembali, juga bila hanya
// sambungan lamanya yang ditinggalkan. Sesudah diakhiri dengan sengaja, keduanya dikerjakan walau hub-nya macet.
func TestReconnectKeepsPasswordAndScreen(t *testing.T) {
	h, hub, locks := afterHost(t)
	a := afterOpen(t, h, "sesi-a", "")
	a.lockAfter = true
	a.Close("koneksi failed", true)
	wantAfter(t, h, locks, "putus", pwOnce, 0)
	b := afterOpen(t, h, "sesi-b", "sesi-a")
	if !b.lockAfter {
		t.Error("permintaan kunci dari pengontrolnya hilang")
	}
	b.onCtrl([]byte(`{"t":"bye","again":true}`))
	wantAfter(t, h, locks, "pengontrol sedang menyambung ulang", pwOnce, 0)
	c := afterOpen(t, h, "sesi-c", "sesi-b")
	d := afterOpen(t, h, "sesi-d", "sesi-c") // putusnya sesi-c belum diketahui di sini
	waitFor(t, "sambungan lamanya ditutup", c.gone.Load)
	waitFor(t, "hanya satu sesi yang tersisa", func() bool { return h.sessionCount() == 1 })
	wantAfter(t, h, locks, "tersambung lagi", pwOnce, 0)

	hub.mu.Lock() // hub-nya macet
	start := time.Now()
	done := background(func() { d.Close("diputus dari PC ini", true) })
	waitFor(t, "password diganti dan PC dikunci", func() bool { return len(locks) == 1 && h.authConf().Password != pwOnce })
	t.Logf("dikerjakan %v sesudah diputus, hub macet", time.Since(start).Round(time.Millisecond))
	select {
	case <-done:
		t.Error("hub-nya tidak macet, jadi tes ini tidak membuktikan apa-apa")
	default:
	}
	hub.mu.Unlock()
	soon(t, done, "Close tidak pernah selesai")
	if lock := <-locks; !lock {
		t.Error("PC tidak dikunci menurut permintaan pengontrolnya")
	}
}

// Yang masih menunggu dikerjakan begitu aplikasi keluar, semua sesi diputus, atau PC akan tidur. Terminal dan sesi yang belum
// pernah tersambung tidak ditunggu.
func TestWaitingEndsNow(t *testing.T) {
	for name, end := range map[string]func(h *Host){
		"aplikasi keluar":   func(h *Host) { h.abortFiles(quitWait) },
		"Windows dimatikan": func(h *Host) { h.interruptFiles(quitWait) },
		"semua diputus":     func(h *Host) { h.closeSessions("diputus dari PC ini", func(*Session) bool { return true }) },
	} {
		t.Run(name, func(t *testing.T) {
			h, _, locks := afterHost(t)
			afterOpen(t, h, "sesi-a", "").Close("koneksi failed", true)
			wantAfter(t, h, locks, "putus", pwOnce, 0)
			end(h)
			wantAfter(t, h, locks, name, pwOnce, 1)
		})
	}
	for name, change := range map[string]func(s *Session){
		"terminal":                func(s *Session) { s.term, s.view.on = &termSess{s: s}, false },
		"belum pernah tersambung": func(s *Session) { s.up.once.Store(false) },
	} {
		t.Run(name, func(t *testing.T) {
			h, _, locks := afterHost(t)
			s := afterOpen(t, h, "sesi-a", "")
			change(s)
			s.Close("koneksi failed", true)
			wantAfter(t, h, locks, name, pwOnce, 1)
		})
	}
}

// Jendela Remote dan Terminal ke PC yang sama, jaringannya putus: yang mana pun yang ditutup belakangan, jendela Remote-nya
// ditunggu. Terminal yang ditutup orangnya mengakhiri penantian itu.
func TestTerminalSharesOutage(t *testing.T) {
	for name, c := range map[string]struct {
		first bool // Terminal ditutup lebih dulu
		bye   string
		ends  int
	}{
		"terminal belakangan": {false, `{"t":"bye","again":true}`, 0},
		"terminal lebih dulu": {true, `{"t":"bye","again":true}`, 0},
		"terminal ditutup":    {false, `{"t":"bye"}`, 1},
	} {
		t.Run(name, func(t *testing.T) {
			h, _, locks := afterHost(t)
			r, x := afterOpen(t, h, "sesi-r", ""), afterOpen(t, h, "sesi-t", "")
			x.term, x.view.on = &termSess{s: x}, false
			if c.first {
				x.term.onCtrl([]byte(c.bye))
			}
			r.Close("koneksi failed", true)
			if !c.first {
				x.term.onCtrl([]byte(c.bye))
			}
			wantAfter(t, h, locks, name, pwOnce, c.ends)
		})
	}
}

// Hub mengabari bahwa pengontrolnya putus begitu saja ("client-lost"): sesi yang jalurnya juga tidak hidup berakhir, tetapi
// pengontrolnya ditunggu. Pamit yang biasa mengganti passwordnya saat itu juga.
func TestClientLostWaits(t *testing.T) {
	for reason, ends := range map[string]int{"client-lost": 0, "": 1} {
		h, _, locks := afterHost(t)
		h.hubWS.Store(nil)
		say := make(chan struct{})
		srv := newFakeHub(t, func(w http.ResponseWriter, r *http.Request) {
			c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer c.Close()
			<-say
			c.WriteJSON(Msg{T: "bye", SID: "sesi-a", Reason: reason})
			for c.ReadJSON(&Msg{}) == nil {
			}
		})
		go h.runHubOnce(wsBase(srv.URL), true)
		waitFor(t, "terhubung ke hub", func() bool { return h.hubWS.Load() != nil })
		s := afterOpen(t, h, "sesi-a", "")
		close(say)
		waitFor(t, "sesinya ditutup", func() bool { return h.sessionCount() == 0 })
		h.ends().hold() // menunggu Close selesai mencatatnya
		wantAfter(t, h, locks, fmt.Sprintf("kabar hub %q", reason), pwOnce, ends)
		s.sig.close()
	}
}

// Layanan meminta host SYSTEM berhenti sebelum menghentikannya paksa, dan tidak menunggu yang tidak menjawab.
func TestSysHostStopRequest(t *testing.T) {
	setVar(t, &sysHostStopEvent, `Local\fargrip-uji-`+randHex(4)) // bukan milik layanan di PC ini
	start := time.Now()
	askSysHostStop(windows.CurrentProcess(), true) // tidak ada host SYSTEM yang mendengarkan
	if d := time.Since(start); d > sysHostStopWait/2 {
		t.Errorf("menunggu %v tanpa host SYSTEM", d)
	}
	for _, ending := range []bool{true, false} { // sesudah Windows batal berakhir, permintaan biasa tidak lagi menyebutnya
		asked := make(chan struct{})
		onSysHostStop(func(got bool) {
			if got != ending {
				t.Errorf("Windows sedang berakhir: %v, yang sampai %v", ending, got)
			}
			close(asked)
		})
		ended := background(func() { askSysHostStop(windows.CurrentProcess(), ending) }) // proses tes ini tidak berhenti
		soon(t, asked, "permintaannya tidak sampai")
		soon(t, ended, fmt.Sprintf("layanan menunggu lebih dari %v", sysHostStopWait))
	}
}

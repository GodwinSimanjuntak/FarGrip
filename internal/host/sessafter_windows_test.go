//go:build windows

package host

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"fargrip/internal/proto"
	"fargrip/internal/testkit"

	"github.com/gorilla/websocket"
)

// Jaringan putus dengan kedua pengaturan menyala: password dan layar PC tetap sampai pengontrolnya kembali, juga bila hanya
// sambungan lamanya yang ditinggalkan. Sesudah diakhiri dengan sengaja, keduanya dikerjakan walau hub-nya macet.
func TestReconnectKeepsPasswordAndScreen(t *testing.T) {
	h, hub, locks := afterHost(t)
	a := afterOpen(t, h, "sesi-a", "")
	a.lockAfter = true
	a.Close("koneksi failed", true)
	wantAfter(t, h, locks, "putus", testkit.PwOnce, 0)
	b := afterOpen(t, h, "sesi-b", "sesi-a")
	if !b.lockAfter {
		t.Error("permintaan kunci dari pengontrolnya hilang")
	}
	b.OnCtrl([]byte(`{"t":"bye","again":true}`))
	wantAfter(t, h, locks, "pengontrol sedang menyambung ulang", testkit.PwOnce, 0)
	c := afterOpen(t, h, "sesi-c", "sesi-b")
	d := afterOpen(t, h, "sesi-d", "sesi-c") // putusnya sesi-c belum diketahui di sini
	testkit.WaitFor(t, "sambungan lamanya ditutup", c.gone.Load)
	testkit.WaitFor(t, "hanya satu sesi yang tersisa", func() bool { return h.SessionCount() == 1 })
	wantAfter(t, h, locks, "tersambung lagi", testkit.PwOnce, 0)

	hub.Mu.Lock() // hub-nya macet
	start := time.Now()
	done := testkit.Background(func() { d.Close("diputus dari PC ini", true) })
	testkit.WaitFor(t, "password diganti dan PC dikunci", func() bool { return len(locks) == 1 && h.AuthConf().Password != testkit.PwOnce })
	t.Logf("dikerjakan %v sesudah diputus, hub macet", time.Since(start).Round(time.Millisecond))
	select {
	case <-done:
		t.Error("hub-nya tidak macet, jadi tes ini tidak membuktikan apa-apa")
	default:
	}
	hub.Mu.Unlock()
	testkit.Soon(t, done, "Close tidak pernah selesai")
	if lock := <-locks; !lock {
		t.Error("PC tidak dikunci menurut permintaan pengontrolnya")
	}
}

// Yang masih menunggu dikerjakan begitu aplikasi keluar, semua sesi diputus, atau PC akan tidur. Terminal dan sesi yang belum
// pernah tersambung tidak ditunggu.
func TestWaitingEndsNow(t *testing.T) {
	for name, end := range map[string]func(h *Host){
		"aplikasi keluar":   func(h *Host) { h.AbortFiles(QuitWait) },
		"Windows dimatikan": func(h *Host) { h.InterruptFiles(QuitWait) },
		"semua diputus":     func(h *Host) { h.closeSessions("diputus dari PC ini", func(*Session) bool { return true }) },
	} {
		t.Run(name, func(t *testing.T) {
			h, _, locks := afterHost(t)
			afterOpen(t, h, "sesi-a", "").Close("koneksi failed", true)
			wantAfter(t, h, locks, "putus", testkit.PwOnce, 0)
			end(h)
			wantAfter(t, h, locks, name, testkit.PwOnce, 1)
		})
	}
	for name, change := range map[string]func(s *Session){
		"terminal":                func(s *Session) { s.Term, s.View.On = &TermSess{S: s}, false },
		"belum pernah tersambung": func(s *Session) { s.Up.Once.Store(false) },
	} {
		t.Run(name, func(t *testing.T) {
			h, _, locks := afterHost(t)
			s := afterOpen(t, h, "sesi-a", "")
			change(s)
			s.Close("koneksi failed", true)
			wantAfter(t, h, locks, name, testkit.PwOnce, 1)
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
			x.Term, x.View.On = &TermSess{S: x}, false
			if c.first {
				x.Term.onCtrl([]byte(c.bye))
			}
			r.Close("koneksi failed", true)
			if !c.first {
				x.Term.onCtrl([]byte(c.bye))
			}
			wantAfter(t, h, locks, name, testkit.PwOnce, c.ends)
		})
	}
}

// Hub mengabari bahwa pengontrolnya putus begitu saja ("client-lost"): sesi yang jalurnya juga tidak hidup berakhir, tetapi
// pengontrolnya ditunggu. Pamit yang biasa mengganti passwordnya saat itu juga.
func TestClientLostWaits(t *testing.T) {
	for reason, ends := range map[string]int{"client-lost": 0, "": 1} {
		h, _, locks := afterHost(t)
		h.HubWS.Store(nil)
		say := make(chan struct{})
		srv := testkit.NewFakeHub(t, func(w http.ResponseWriter, r *http.Request) {
			c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer c.Close()
			<-say
			c.WriteJSON(proto.Msg{T: "bye", SID: "sesi-a", Reason: reason})
			for c.ReadJSON(&proto.Msg{}) == nil {
			}
		})
		go h.runHubOnce(testkit.WsBase(srv.URL), true, false)
		testkit.WaitFor(t, "terhubung ke hub", func() bool { return h.HubWS.Load() != nil })
		s := afterOpen(t, h, "sesi-a", "")
		close(say)
		testkit.WaitFor(t, "sesinya ditutup", func() bool { return h.SessionCount() == 0 })
		h.Ends().Hold() // menunggu Close selesai mencatatnya
		wantAfter(t, h, locks, fmt.Sprintf("kabar hub %q", reason), testkit.PwOnce, ends)
		s.Sig.Close()
	}
}

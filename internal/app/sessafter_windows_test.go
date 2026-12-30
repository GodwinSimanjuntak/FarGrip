package app

import (
	"strings"
	"testing"

	"fargrip/internal/config"
	"fargrip/internal/host"
	"fargrip/internal/proto"
	"fargrip/internal/testkit"
)

// afterHost = host dengan "password baru setiap sesi selesai" menyala, tersambung ke hub uji. Kunci PC hanya dicatat di kanal.
func afterHost(t *testing.T) (*host.Host, *proto.WsConn, chan bool) {
	t.Helper()
	testkit.StayDir(t)
	saveConfig(&config.Config{ID: testkit.HostIDForTest, Password: testkit.PwOnce, Key: strings.Repeat("k", 32), RotatePw: true})
	h := cfgHost(t, "app")
	srv, _, _ := revokeHub(t)
	hub := proto.NewWS(testkit.HubDial(t, testkit.WsBase(srv.URL)+"/ws/client"))
	h.HubWS.Store(hub)
	locks := make(chan bool, 4)
	h.Ends().Lock = func(asked bool) bool { locks <- asked; return true }
	return h, hub, locks
}

// afterOpen membuka sesi layar yang pernah tersambung lewat pintu masuk yang sebenarnya (AddSession).
func afterOpen(t *testing.T, h *host.Host, sid, back string) *host.Session {
	t.Helper()
	cred := proto.NewSessCred("pw", "")
	cred.Back = back
	s := endSess(t, h, endMedia(1), sid, cred)
	h.Mu.Lock()
	delete(h.Sessions, sid)
	h.Mu.Unlock()
	s.Ke = []byte("ke-" + sid)
	s.Up.Once.Store(true)
	if !h.AddSession(s) {
		t.Fatal("sesinya ditolak")
	}
	return s
}

func wantAfter(t *testing.T, h *host.Host, locks chan bool, when, was string, ends int) {
	t.Helper()
	if n, pw := len(locks), h.AuthConf().Password; n != ends || (pw != was) != (ends > 0) {
		t.Fatalf("%s: dikerjakan %d kali, password %q (tadinya %q)", when, n, pw, was)
	}
}

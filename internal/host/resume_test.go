package host

import (
	"encoding/hex"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"fargrip/internal/access"
	"fargrip/internal/hub"
	"fargrip/internal/proto"
	"fargrip/internal/testkit"

	"github.com/gorilla/websocket"
)

// Meneruskan sesi lewat hub yang sebenarnya: permintaannya sampai ke PC itu hanya bersama bukti sesi lamanya, tiap kali diteruskan kuncinya
// berganti, dan yang tidak punya bukti dibukakan sesi biasa.
func TestResumeThroughHub(t *testing.T) {
	srv := httptest.NewServer(hub.NewHub(nil).Handler())
	defer srv.Close()
	base := "ws" + strings.TrimPrefix(srv.URL, "http")
	var mu sync.Mutex
	p := newAfterPC()
	p.fixed = true // password tetap
	g := access.NewAuthGate(func() access.AuthConf { return access.AuthConf{ID: testkit.HostIDForTest, Password: testkit.PwOnce} },
		func(ws access.Sender, m proto.Msg, ke []byte) { // seperti afterAuth
			mu.Lock()
			defer mu.Unlock()
			if m.Resume {
				p.Renewed(m.Cred.Back, ke)
				ws.Send(proto.Msg{T: "done", SID: m.SID, Reason: "diteruskan " + m.Cred.Back})
				return
			}
			p.open(m.SID, m.Cred.Back, string(ke))
			ws.Send(proto.Msg{T: "done", SID: m.SID, Reason: "dibuka " + m.SID})
		})
	g.After = p.SessAfter
	hc, _, err := websocket.DefaultDialer.Dial(base+"/ws/host", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer hc.Close()
	pc := proto.NewWS(hc)
	pc.Send(proto.Msg{T: "register", ID: testkit.HostIDForTest, Key: strings.Repeat("k", 32)})
	hubExpect(t, hc, "registered")
	go func() {
		for {
			var m proto.Msg
			if hc.ReadJSON(&m) != nil {
				return
			}
			switch m.T {
			case "connect":
				g.Connect(pc, m)
			case "pake-ok":
				g.Confirm(pc, m)
			}
		}
	}()
	dial := func(back []byte, resume bool) (string, []byte) {
		t.Helper()
		c, _, err := websocket.DefaultDialer.Dial(base+"/ws/client", nil)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		cl := proto.NewPakeClient(testkit.HostIDForTest, "pw", "", "", proto.PakeW("pw", testkit.HostIDForTest, testkit.PwOnce), nil)
		c.WriteJSON(proto.Msg{T: "connect", ID: testkit.HostIDForTest, V: 2, Mode: "pw", Pake: hex.EncodeToString(cl.PA)})
		m := hubExpect(t, c, "pake")
		keys, ok := cl.Finish(m.Pake, m.Conf)
		if !ok {
			t.Fatal("verifikasi gagal")
		}
		out := proto.Msg{T: "pake-ok", Conf: hex.EncodeToString(keys.CA), Resume: resume}
		if back != nil {
			out.Mac = proto.BackMAC(back, out.Conf)
		}
		c.WriteJSON(out)
		c.SetReadDeadline(time.Now().Add(5 * time.Second))
		if err := c.ReadJSON(&m); err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(m.Reason), keys.Ke
	}
	first, ke := dial(nil, false)
	sid, ok := strings.CutPrefix(first, "dibuka ")
	if !ok {
		t.Fatalf("sesi pertama: %q", first)
	}
	if r, _ := dial(nil, true); !strings.HasPrefix(r, "dibuka ") {
		t.Errorf("minta diteruskan tanpa bukti: %q", r)
	}
	if r, _ := dial([]byte("kunci karangan"), true); !strings.HasPrefix(r, "dibuka ") {
		t.Errorf("minta diteruskan dengan bukti palsu: %q", r)
	}
	keys := [][]byte{ke}
	for i := range 3 {
		r, next := dial(keys[len(keys)-1], true)
		if r != "diteruskan "+sid {
			t.Fatalf("pergantian %d: %q, harusnya sesi %s", i+1, r, sid)
		}
		keys = append(keys, next)
	}
	// jawaban PC itu tidak sampai ke pengontrolnya: ia masih memegang kunci yang sebelumnya
	if r, _ := dial(keys[len(keys)-2], true); r != "diteruskan "+sid {
		t.Errorf("dengan kunci sebelumnya: %q", r)
	}
	if r, _ := dial(keys[len(keys)-1], false); !strings.HasPrefix(r, "dibuka ") {
		t.Errorf("pengontrol versi lama, yang tidak memintanya: %q", r)
	}
}

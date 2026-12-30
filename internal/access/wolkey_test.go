package access

import (
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"fargrip/internal/config"
	"fargrip/internal/proto"
	"fargrip/internal/testkit"
	"fargrip/internal/wake"

	"github.com/gorilla/websocket"
)

// PC yang menolak akses akun atau akses remote menjawab paling banyak 5 percobaan salah per jam, dari semua alamat bersama.
func TestWakeAskLimit(t *testing.T) {
	try := func(g *AuthGate, i int, key string) string {
		ws, sid := &fakeWS{}, fmt.Sprint("s", i)
		pc := proto.NewPakeClient(testkit.HostIDForTest, "acct", wake.WakeKeyAction, "X", proto.PakeW("acct", testkit.HostIDForTest, key), nil)
		g.Connect(ws, proto.Msg{T: "connect", SID: sid, V: 2, Mode: "acct", Action: wake.WakeKeyAction, Acct: true, Name: "X", From: fmt.Sprintf("10.0.%d.1", i), Pake: hex.EncodeToString(pc.PA)})
		m := ws.last()
		if m.T == "reject" {
			return m.Reason
		}
		k, ok := pc.Finish(m.Pake, m.Conf)
		if !ok {
			g.Drop(ws, sid)
			return "salah"
		}
		g.Confirm(ws, proto.Msg{T: "pake-ok", SID: sid, Conf: hex.EncodeToString(k.CA)})
		return ""
	}
	for name, x := range map[string]struct {
		c    AuthConf
		want string
	}{
		"akses akun mati":   {AuthConf{ID: testkit.HostIDForTest, AcctKey: testkit.SimKey, NoAcct: true}, "rate-limit"},
		"akses remote mati": {AuthConf{ID: testkit.HostIDForTest, AcctKey: testkit.SimKey, NoRemote: true}, "rate-limit"},
		"keduanya menyala":  {AuthConf{ID: testkit.HostIDForTest, AcctKey: testkit.SimKey}, ""},
	} {
		g, got := testGate(x.c)
		for i := range 20 { // yang benar tidak memakan jatah
			if r := try(g, i, testkit.SimKey); r != "" {
				t.Fatalf("%s: permintaan sah ke-%d: %q", name, i, r)
			}
		}
		for i := range 5 {
			if r := try(g, 30+i, "tebakan"); r != "salah" {
				t.Fatalf("%s: tebakan ke-%d: %q", name, i, r)
			}
		}
		if r := try(g, 40, testkit.SimKey); r != x.want || len(*got) != 20+map[string]int{"": 1}[x.want] {
			t.Errorf("%s: sesudah 5 tebakan: %q, mau %q", name, r, x.want)
		}
	}
}

// wakeVia menjalankan satu serah terima lewat hub yang boleh mengubah pesan: up = dari yang meminta, down = dari yang diminta.
// host = keadaan PC yang diminta; berubah selagi berjalan.
func wakeVia(t *testing.T, host *AuthConf, up func(*proto.Msg), down func(proto.Msg) []proto.Msg) (string, error) {
	t.Helper()
	g := NewAuthGate(func() AuthConf { return *host }, func(ws Sender, m proto.Msg, ke []byte) {
		ws.Send(wake.WakeKeyReply(m, ke, host.AcctKey, testkit.WolKey))
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		ws := &sendFunc{func(m proto.Msg) {
			for _, x := range down(m) {
				c.WriteJSON(x)
			}
		}}
		for {
			var m proto.Msg
			if c.ReadJSON(&m) != nil {
				return
			}
			m.SID, m.Acct = "s1", true // seperti hub versi ini
			up(&m)
			if m.T == "connect" {
				g.Connect(ws, m)
			} else {
				g.Confirm(ws, m)
			}
		}
	}))
	defer srv.Close()
	return wake.AskWakeKeys(websocket.DefaultDialer, srv.URL, testkit.HostIDForTest, proto.AcctSess{Email: "", Token: "tok", Key: testkit.SimKey}, "X")
}

type sendFunc struct{ f func(proto.Msg) }

func (s *sendFunc) Send(m any) error { s.f(m.(proto.Msg)); return nil }

// Hub yang mengubah aksi, PC, atau jawabannya, mengulang jawaban lama, atau menjawab sebelum bukti kunci akun; juga
// password akun yang berganti di tengah jalan.
func TestWakeKeyHandoverTampered(t *testing.T) {
	same := func(m proto.Msg) []proto.Msg { return []proto.Msg{m} }
	nop := func(*proto.Msg) {}
	on := func(typ string, f func(m proto.Msg) []proto.Msg) func(proto.Msg) []proto.Msg {
		return func(m proto.Msg) []proto.Msg {
			if m.T == typ {
				return f(m)
			}
			return []proto.Msg{m}
		}
	}
	full := AuthConf{ID: testkit.HostIDForTest, Password: "pw", AcctKey: testkit.SimKey, NoAcct: true, NoRemote: true}
	var earlier proto.Msg // jawaban sah dari serah terima sebelumnya
	host := full
	if keys, err := wakeVia(t, &host, nop, on("done", func(m proto.Msg) []proto.Msg { earlier = m; return []proto.Msg{m} })); err != nil || keys != testkit.WolKey {
		t.Fatalf("tanpa gangguan: %q, %v", keys, err)
	}
	forged := proto.Msg{T: "done", SDP: earlier.SDP}
	g := wake.WakeSealer(nil) // hub tidak punya kunci sesinya, jadi menebak yang kosong
	n := make([]byte, g.NonceSize())
	forged.SDP = hex.EncodeToString(g.Seal(n, n, []byte(strings.Repeat("ee", 32)), nil))
	open := full
	open.NoAcct, open.NoRemote = false, false
	other := full
	other.ID = "200000009" // PC lain di akun yang sama
	bad := wake.ErrWakeProof.Error()
	for _, c := range []struct {
		name string
		host AuthConf
		up   func(*proto.Msg)
		down func(proto.Msg) []proto.Msg
		want string
	}{
		{"hub lama tanpa tanda, akses mati", full, func(m *proto.Msg) { m.Acct = false }, same, "disabled"},
		{"aksi diganti", open, func(m *proto.Msg) { m.Action = "shutdown" }, same, bad},
		{"aksi dilepas", open, func(m *proto.Msg) { m.Action = "" }, same, bad},
		{"PC lain yang menjawab", other, nop, same, bad},
		{"nama diganti", full, func(m *proto.Msg) { m.Name = "Y" }, same, bad},
		{"jawaban diubah", full, nop, on("done", func(m proto.Msg) []proto.Msg {
			m.SDP = m.SDP[:len(m.SDP)-1] + map[bool]string{true: "1", false: "0"}[strings.HasSuffix(m.SDP, "0")]
			return []proto.Msg{m}
		}), bad},
		{"jawaban dipotong", full, nop, on("done", func(m proto.Msg) []proto.Msg { m.SDP = m.SDP[:8]; return []proto.Msg{m} }), bad},
		{"jawaban lama diulang", full, nop, on("done", func(proto.Msg) []proto.Msg { return []proto.Msg{earlier} }), bad},
		{"jawaban lama sebelum bukti", full, nop, on("pake", func(m proto.Msg) []proto.Msg { return []proto.Msg{earlier, m} }), bad},
		{"jawaban karangan sebelum bukti", full, nop, on("pake", func(m proto.Msg) []proto.Msg { return []proto.Msg{forged, m} }), bad},
		{"PC itu keluar dari hub", full, nop, on("pake", func(proto.Msg) []proto.Msg { return []proto.Msg{{T: "bye", Reason: "host-offline"}} }), "host-offline"},
	} {
		host = c.host
		start := time.Now()
		keys, err := wakeVia(t, &host, c.up, c.down)
		if err == nil || err.Error() != c.want || keys != "" || errors.Is(err, wake.ErrWakeProof) != (c.want == bad) || time.Since(start) > 5*time.Second {
			t.Errorf("%s: %q, %v, mau %q", c.name, keys, err, c.want)
		}
	}

	// password akun berganti di PC yang diminta: sebelum bukti pemanggil diperiksa, atau sesudahnya
	for now, want := range map[string]string{"": "acct-none", "kunci-baru": "acct-bad"} {
		host = full
		change := func(m *proto.Msg) {
			if m.T == "pake-ok" {
				host.AcctKey = now
			}
		}
		if keys, err := wakeVia(t, &host, change, same); err == nil || err.Error() != want || keys != "" {
			t.Errorf("password akun berganti di tengah jalan: %q, %v", keys, err)
		}
	}
	m := proto.Msg{T: "connect", SID: "s1", Mode: "acct", Action: wake.WakeKeyAction, Cred: proto.NewSessCred("acct", testkit.SimKey)}
	if r := wake.WakeKeyReply(m, []byte("ke"), "kunci-baru", testkit.WolKey); r.T != "reject" || r.SDP != "" {
		t.Errorf("kunci akun baru: %+v", r)
	}
	// dan di PC yang meminta: kunci yang didapat dengan kunci akun lama tidak disimpan
	c := config.Config{AcctKey: "kunci-baru"}
	if c.LearnWakeKeys(testkit.SimKey, testkit.WolKey) || c.WakeKeys != "" || !c.LearnWakeKeys("kunci-baru", testkit.WolKey) || c.WakeKeys != testkit.WolKey || c.LearnWakeKeys("kunci-baru", testkit.WolKey) {
		t.Errorf("menyimpan kunci bangun: %+v", c)
	}
}

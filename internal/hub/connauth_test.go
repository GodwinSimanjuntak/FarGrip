package hub

import (
	"net/http/httptest"
	"os/exec"
	"strings"
	"sync"
	"testing"

	"fargrip/internal/access"
	"fargrip/internal/proto"
	"fargrip/internal/testkit"

	"github.com/gorilla/websocket"
)

// fakeHost mendaftar ke hub lalu menjawab seperti host_windows.go: PAKE, offer ber-MAC, cek MAC answer.
// Bila MAC answer cocok, host mengirim "done" (tanda lolos untuk uji). seen (opsional) menerima salinan setiap
// pesan "connect" dari hub.
func fakeHost(t *testing.T, base string, c access.AuthConf, seen ...chan<- proto.Msg) {
	t.Helper()
	conn, _, err := websocket.DefaultDialer.Dial(base+"/ws/host", nil)
	if err != nil {
		t.Fatal(err)
	}
	ws := proto.NewWS(conn)
	t.Cleanup(ws.Close)
	ws.Send(proto.Msg{T: "register", ID: c.ID, Key: strings.Repeat("k", 32), Name: "HOST-UJI"})
	var reg proto.Msg
	if conn.ReadJSON(&reg); reg.T != "registered" {
		t.Fatalf("daftar ke hub: %+v", reg)
	}
	var mu sync.Mutex
	keys := map[string][]byte{}
	g := access.NewAuthGate(func() access.AuthConf { return c }, func(s access.Sender, m proto.Msg, ke []byte) {
		mu.Lock()
		keys[m.SID] = ke
		mu.Unlock()
		sdp := "v=0\r\na=fingerprint:sha-256 AA:BB:CC:DD:EE:FF:00:11:22:33:44:55:66:77:88:99:AA:BB:CC:DD:EE:FF:00:11:22:33:44:55:66:77:88:99\r\n"
		s.Send(proto.Msg{T: "offer", SID: m.SID, SDP: sdp, Mac: proto.SdpMAC(ke, "offer", sdp)})
	})
	go func() {
		for {
			var m proto.Msg
			if err := conn.ReadJSON(&m); err != nil {
				return
			}
			switch m.T {
			case "connect":
				for _, ch := range seen {
					ch <- m
				}
				g.Connect(ws, m)
			case "pake-ok":
				g.Confirm(ws, m)
			case "bye":
				g.Drop(ws, m.SID)
			case "answer":
				mu.Lock()
				ke := keys[m.SID]
				mu.Unlock()
				if proto.SdpMACOK(ke, "answer", m.SDP, m.Mac) {
					ws.Send(proto.Msg{T: "done", SID: m.SID})
				} else {
					ws.Send(proto.Msg{T: "reject", SID: m.SID, Reason: "tampered"})
				}
			}
		}
	}()
}

func TestAuthThroughHub(t *testing.T) {
	testkit.InRepo(t)
	_, key := acctSecretsFast("pemilik@contoh.id", "password-akun")
	srv := httptest.NewServer(NewHub(nil).Handler())
	defer srv.Close()
	base := "ws" + strings.TrimPrefix(srv.URL, "http")
	fakeHost(t, base, access.AuthConf{ID: testkit.HostIDForTest, Password: "rahasia1", AcctKey: key})

	for _, tc := range []struct{ mode, secret, want string }{
		{"pw", "rahasia1", "ok"},
		{"pw", "salah", "wrong"},
		{"acct", key, "ok"},
		{"acct", strings.Repeat("1", 64), "wrong"},
	} {
		if got := goClient(t, base, tc.mode, tc.secret); got != tc.want {
			t.Errorf("Go %s/%s: %s, mau %s", tc.mode, tc.secret[:4], got, tc.want)
		}
	}

	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node tidak ada: uji client JavaScript dilewati")
	}
	for _, tc := range []struct{ mode, secret, want string }{
		{"pw", "rahasia1", "ok"},
		{"pw", "salah", "bad-password"},
		{"acct", proto.PakeWHex("acct", testkit.HostIDForTest, key), "ok"},
		{"acct", proto.PakeWHex("acct", testkit.HostIDForTest, strings.Repeat("2", 64)), "acct-bad"},
	} {
		out, _ := exec.Command(node, "tests/e2e-client.js", base, testkit.HostIDForTest, tc.secret, tc.mode).CombinedOutput()
		if got := strings.TrimSpace(string(out)); got != tc.want {
			t.Errorf("JS %s: %q, mau %q", tc.mode, got, tc.want)
		}
	}
}

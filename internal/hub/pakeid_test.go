package hub

import (
	"encoding/hex"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"

	"fargrip/internal/access"
	"fargrip/internal/proto"
	"fargrip/internal/testkit"
)

// Lewat hub dan AuthGate sungguhan: PC yang dituju diterima, perangkat lain dengan kunci akun dan ID yang sama ditolak
// pengendali. Pengendali lama (tanpa kunci identitas) tetap tersambung, dan mode password tidak membawa bukti ini.
func TestResponderMustBeDialledPC(t *testing.T) {
	testkit.InRepo(t)
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node tidak ada: pengendali sungguhan (web/pake.js) tidak bisa dijalankan")
	}
	_, key := acctSecretsFast("pemilik@contoh.id", "password-akun")
	w, victim := proto.PakeWHex("acct", testkit.HostIDForTest, key), proto.HostPub("kunci-id-pc-korban")
	for _, tc := range []struct{ name, idKey, pub, want string }{
		{"PC yang dituju", "kunci-id-pc-korban", victim, "ok"},
		{"perangkat lain", "kunci-id-perangkat-lama", victim, "acct-other"},
		{"pengendali lama", "kunci-id-pc-korban", "", "ok"},
	} {
		srv := httptest.NewServer(NewHub(nil).Handler())
		defer srv.Close()
		base := testkit.WsBase(srv.URL)
		fakeHost(t, base, access.AuthConf{ID: testkit.HostIDForTest, Password: "rahasia1", AcctKey: key, IDKey: tc.idKey})
		out, _ := exec.Command(node, "tests/e2e-client.js", base, testkit.HostIDForTest, w, "acct", tc.pub).CombinedOutput()
		if got := strings.TrimSpace(string(out)); got != tc.want {
			t.Errorf("%s: %q, mau %q", tc.name, got, tc.want)
		}
	}
	g, _ := testGate(access.AuthConf{ID: testkit.HostIDForTest, Password: "rahasia1", IDKey: "kunci-id-pc-korban"})
	ws := &fakeWS{}
	c := proto.NewPakeClient(testkit.HostIDForTest, "pw", "", "X", proto.PakeW("pw", testkit.HostIDForTest, "rahasia1"), nil)
	g.Connect(ws, proto.Msg{T: "connect", SID: "s1", V: 2, Mode: "pw", Name: "X", Pake: hex.EncodeToString(c.PA)})
	if m := ws.last(); m.T != "pake" || m.Idp != "" {
		t.Fatalf("mode password: %+v", m)
	}
}

// Hub membagikan kunci identitas yang didaftarkan PC itu sendiri. PC yang kembali ke versi lama (tanpa kunci) tidak lagi
// punya kunci di daftar, supaya pengendali menyambung lewat hub dan tidak menolaknya.
func TestHubListsHostIdentity(t *testing.T) {
	srv, hub, _ := revokeHub(t)
	tok, _ := hub.Accts.Register("a@contoh.id", "password-kuat")
	pub := proto.HostPub("kunci-id")
	for _, tc := range []struct{ sent, want string }{{pub, pub}, {"", ""}, {strings.ToUpper(pub), pub}, {"04" + strings.Repeat("0", 128), ""}, {"bukan hex", ""}} {
		c := testkit.HubDial(t, testkit.WsBase(srv.URL)+"/ws/host")
		c.WriteJSON(proto.Msg{T: "register", ID: "111111111", Key: strings.Repeat("k", 32), Name: "PC", Token: tok, Pub: tc.sent})
		hubExpect(t, c, "registered")
		_, out := hubPost(t, srv.URL, "devices", tok, map[string]string{"id": "999999999"}) // ID yang tidak ada: daftarnya tetap
		d := out["devices"].([]any)[0].(map[string]any)
		if got, _ := d["pub"].(string); got != tc.want {
			t.Errorf("didaftarkan %.12q: di daftar %.12q, mau %.12q", tc.sent, got, tc.want)
		}
	}
}

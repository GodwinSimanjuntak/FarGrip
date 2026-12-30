package main

import (
	"encoding/hex"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
)

// Bukti identitas PC (KAM-03, temuan X-bd288743b9): kunci akun yang sama tidak cukup untuk mengaku sebagai PC lain.
func TestHostIdentityProof(t *testing.T) {
	const victim, other = "kunci-id-pc-korban", "kunci-id-perangkat-lama"
	w := pakeW("acct", testHostID, "kunci-akun")
	try := func(key string) (*pakeClient, pakeKeys, string) {
		c := newPakeClient(testHostID, "acct", "", "X", w, nil)
		pA := hex.EncodeToString(c.pA)
		h := pakeRespond(testHostID, "acct", "", "X", w, pA, nil)
		keys, ok := c.finish(h.pB, h.cB)
		if !ok {
			t.Fatal("PAKE dengan kunci akun yang sama harus lolos")
		}
		return c, keys, h.identity(key, w, pA)
	}
	c, keys, idp := try(victim)
	if !c.proved(keys, hostPub(victim), idp) {
		t.Fatal("PC yang dituju ditolak")
	}
	c2, keys2, idp2 := try(other) // perangkat yang sudah dikeluarkan: kunci akun dan ID sama, kunci ID-nya lain
	if c2.proved(keys2, hostPub(victim), idp2) {
		t.Fatal("perangkat lain diterima sebagai PC yang dituju")
	}
	if c2.proved(keys2, hostPub(victim), idp) {
		t.Fatal("bukti dari sambungan lain diterima")
	}
	for _, bad := range []string{"", "zz", idp[:60]} {
		if c.proved(keys, hostPub(victim), bad) || c.proved(keys, bad, idp) {
			t.Fatalf("bukti atau kunci rusak diterima: %q", bad)
		}
	}
	// titik client yang rusak dijawab dengan bentuk yang sama
	if h := pakeRespond(testHostID, "acct", "", "X", w, "04", nil); len(h.identity(victim, w, "04")) != len(idp) {
		t.Fatal("bentuk balasan untuk pA rusak berbeda")
	}
}

// Lewat hub dan authGate sungguhan: PC yang dituju diterima, perangkat lain dengan kunci akun dan ID yang sama ditolak
// pengendali. Pengendali lama (tanpa kunci identitas) tetap tersambung, dan mode password tidak membawa bukti ini.
func TestResponderMustBeDialledPC(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node tidak ada: pengendali sungguhan (web/pake.js) tidak bisa dijalankan")
	}
	_, key := acctSecretsFast("pemilik@contoh.id", "password-akun")
	w, victim := pakeWHex("acct", testHostID, key), hostPub("kunci-id-pc-korban")
	for _, tc := range []struct{ name, idKey, pub, want string }{
		{"PC yang dituju", "kunci-id-pc-korban", victim, "ok"},
		{"perangkat lain", "kunci-id-perangkat-lama", victim, "acct-other"},
		{"pengendali lama", "kunci-id-pc-korban", "", "ok"},
	} {
		srv := httptest.NewServer(NewHub(nil).Handler())
		defer srv.Close()
		base := wsBase(srv.URL)
		fakeHost(t, base, authConf{ID: testHostID, Password: "rahasia1", AcctKey: key, IDKey: tc.idKey})
		out, _ := exec.Command(node, "tests/e2e-client.js", base, testHostID, w, "acct", tc.pub).CombinedOutput()
		if got := strings.TrimSpace(string(out)); got != tc.want {
			t.Errorf("%s: %q, mau %q", tc.name, got, tc.want)
		}
	}
	g, _ := testGate(authConf{ID: testHostID, Password: "rahasia1", IDKey: "kunci-id-pc-korban"})
	ws := &fakeWS{}
	c := newPakeClient(testHostID, "pw", "", "X", pakeW("pw", testHostID, "rahasia1"), nil)
	g.connect(ws, Msg{T: "connect", SID: "s1", V: 2, Mode: "pw", Name: "X", Pake: hex.EncodeToString(c.pA)})
	if m := ws.last(); m.T != "pake" || m.Idp != "" {
		t.Fatalf("mode password: %+v", m)
	}
}

// Hub membagikan kunci identitas yang didaftarkan PC itu sendiri. PC yang kembali ke versi lama (tanpa kunci) tidak lagi
// punya kunci di daftar, supaya pengendali menyambung lewat hub dan tidak menolaknya.
func TestHubListsHostIdentity(t *testing.T) {
	srv, hub, _ := revokeHub(t)
	tok, _ := hub.accts.register("a@contoh.id", "password-kuat")
	pub := hostPub("kunci-id")
	for _, tc := range []struct{ sent, want string }{{pub, pub}, {"", ""}, {strings.ToUpper(pub), pub}, {"04" + strings.Repeat("0", 128), ""}, {"bukan hex", ""}} {
		c := hubDial(t, wsBase(srv.URL)+"/ws/host")
		c.WriteJSON(Msg{T: "register", ID: "111111111", Key: strings.Repeat("k", 32), Name: "PC", Token: tok, Pub: tc.sent})
		hubExpect(t, c, "registered")
		_, out := hubPost(t, srv.URL, "devices", tok, map[string]string{"id": "999999999"}) // ID yang tidak ada: daftarnya tetap
		d := out["devices"].([]any)[0].(map[string]any)
		if got, _ := d["pub"].(string); got != tc.want {
			t.Errorf("didaftarkan %.12q: di daftar %.12q, mau %.12q", tc.sent, got, tc.want)
		}
	}
}

package main

import (
	"encoding/hex"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestNormID(t *testing.T) {
	for in, want := range map[string]string{
		"111222333":         "111222333",
		"111 222 333":       "111222333",
		"111-222-333":       "111222333",
		"1234567890123456":  "1234567890123456",
		"":                  "",
		"12345":             "",                 // terlalu pendek
		"12345678901234567": "",                 // terlalu panjang
		"192.168.1.9":       "",                 // alamat LAN, bukan ID
		"111222333x":        "",                 // isian asal
		"<b>111222333</b>":  "",                 // isian asal
		"111\n222\n333":     "",                 // baris baru bukan pemisah
		"١٢٣٤٥٦٧٨٩":         "",                 // angka non-ASCII
		" 111222333 ":       "111222333",        // spasi di tepi
		"999 888 777 666":   "999888777666",     // ID 12 digit
		"0000000000":        "0000000000",       // nol di depan tetap
		"123456":            "123456",           // batas bawah
		"1234 5678 9012 34": "12345678901234",   // pengelompokan lain
		"--111222333--":     "111222333",        // tanda hubung di tepi
		"1112223334445556":  "1112223334445556", // batas atas
		"11122233344455566": "",                 // lewat batas atas
		"111222333\x00":     "",                 // byte nol
	} {
		if got := normID(in); got != want {
			t.Errorf("normID(%q) = %q, mau %q", in, got, want)
		}
	}
}

// Satu PC bisa dikendalikan dari dua jendela sekaligus: menutup satu tidak melepas yang lain. Isian yang bukan ID
// (alamat LAN) melepas jendela itu.
func TestPeerSet(t *testing.T) {
	var p peerSet
	a, b := new(int), new(int)
	if p.has("111222333") {
		t.Fatal("daftar kosong")
	}
	p.set(a, "111 222 333")
	p.set(b, "111222333")
	if !p.has("111222333") || !p.has("111 222 333") {
		t.Fatal("PC yang dikendalikan tidak tercatat")
	}
	if p.has("444555666") || p.has("") {
		t.Fatal("PC lain / ID kosong ikut tercatat")
	}
	p.set(a, "")
	if !p.has("111222333") {
		t.Fatal("jendela kedua masih mengendalikan, tapi sudah dilepas")
	}
	p.set(b, "192.168.1.9")
	if p.has("111222333") {
		t.Fatal("jendela yang tidak lagi mengendalikan tetap tercatat")
	}
}

// gateTryAs = gateTry yang menyebut ID PC pemanggil.
func gateTryAs(g *authGate, ws *fakeWS, sid, mode, secret, caller string) string {
	pc := newPakeClient(testHostID, mode, "", "LAPTOP", pakeW(mode, testHostID, secret), nil)
	g.connect(ws, Msg{T: "connect", SID: sid, V: 2, Mode: mode, Pake: hex.EncodeToString(pc.pA), Name: "LAPTOP", From: "10.0.0.2", Caller: caller})
	m := ws.last()
	if m.T == "reject" {
		return m.Reason
	}
	keys, ok := pc.finish(m.Pake, m.Conf)
	if !ok {
		g.drop(ws, sid)
		return "wrong"
	}
	n := len(ws.out)
	g.confirm(ws, Msg{T: "pake-ok", SID: sid, Conf: hex.EncodeToString(keys.cA)})
	if len(ws.out) > n && ws.last().T == "reject" {
		return ws.last().Reason
	}
	return ""
}

// Kendali balik: PC yang sedang dikendalikan dari PC ini ditolak, juga untuk perintah daya / ambil alih (lewat
// jalur yang sama). Penolakannya baru setelah rahasia terbukti, jadi penebak password tidak tahu ada sesi; di mode
// "ask" sebelum orang di PC ini ditanya. PC lain dan pengontrol lama (tanpa caller) tetap masuk.
func TestGateRejectsReverseControl(t *testing.T) {
	g, got := testGate(authConf{ID: testHostID, Password: "rahasia1"})
	g.controlling = func(id string) bool { return normID(id) == "555666777" }
	ws := &fakeWS{}
	if r := gateTryAs(g, ws, "r1", "pw", "rahasia1", "555666777"); r != "reverse" || len(*got) != 0 {
		t.Fatalf("PC yang sedang dikendalikan dari sini masuk: %q, lolos %d", r, len(*got))
	}
	if r := gateTryAs(g, ws, "r2", "pw", "salah", "555666777"); r != "wrong" {
		t.Fatalf("penebak password diberi tahu ada sesi: %q", r)
	}
	if r := gateTryAs(g, ws, "r3", "pw", "rahasia1", "111222333"); r != "" || len(*got) != 1 {
		t.Fatalf("PC lain ditolak: %q", r)
	}
	if r := gateTryAs(g, ws, "r4", "pw", "rahasia1", ""); r != "" || len(*got) != 2 {
		t.Fatalf("pengontrol lama (tanpa caller) ditolak: %q", r)
	}

	ask, asked := testGate(authConf{ID: testHostID, Password: "rahasia1", Verify: "ask"})
	ask.controlling = g.controlling
	ask.connect(ws, Msg{T: "connect", SID: "q1", V: 2, Mode: "ask", From: "10.0.0.2", Caller: "555 666 777"})
	if r := ws.last(); r.T != "reject" || r.Reason != "reverse" || len(*asked) != 0 {
		t.Fatalf("mode ask: orang di PC ini ditanya padahal pemanggilnya sedang dikendalikan dari sini: %+v", r)
	}

	// bawaan gerbang: sesi keluar aplikasi (outgoing)
	def, _ := testGate(authConf{ID: testHostID, Password: "rahasia1"})
	outgoing.set(t, "555666777")
	t.Cleanup(func() { outgoing.set(t, "") })
	if r := gateTryAs(def, ws, "d1", "pw", "rahasia1", "555666777"); r != "reverse" {
		t.Fatalf("gerbang bawaan tidak memeriksa sesi keluar aplikasi: %q", r)
	}
	outgoing.set(t, "")
	if r := gateTryAs(def, ws, "d2", "pw", "rahasia1", "555666777"); r != "" {
		t.Fatalf("sesi sudah selesai, PC itu tetap ditolak: %q", r)
	}
}

// Lewat hub: ID pemanggil diteruskan ke host (isian yang bukan ID dibuang), dan host menolak kendali balik.
func TestReverseThroughHub(t *testing.T) {
	srv := httptest.NewServer(NewHub(nil).Handler())
	defer srv.Close()
	base := "ws" + strings.TrimPrefix(srv.URL, "http")
	seen := make(chan Msg, 8)
	fakeHost(t, base, authConf{ID: testHostID, Password: "rahasia1"}, seen)
	outgoing.set(t, "555666777")
	t.Cleanup(func() { outgoing.set(t, "") })

	caller := func() string {
		select {
		case m := <-seen:
			return m.Caller
		case <-time.After(5 * time.Second):
			return "(host tidak menerima connect)"
		}
	}
	if r := goClientAs(t, base, "pw", "rahasia1", "555 666 777"); r != "reverse" {
		t.Fatalf("kendali balik lewat hub: %q", r)
	}
	if c := caller(); c != "555666777" {
		t.Fatalf("hub meneruskan caller %q", c)
	}
	if r := goClientAs(t, base, "pw", "rahasia1", "555666777<script>"); r != "ok" {
		t.Fatalf("caller asal: %q", r)
	}
	if c := caller(); c != "" {
		t.Fatalf("hub meneruskan isian yang bukan ID: %q", c)
	}
	if r := goClientAs(t, base, "pw", "rahasia1", "111222333"); r != "ok" {
		t.Fatalf("PC lain lewat hub: %q", r)
	}
	if c := caller(); c != "111222333" {
		t.Fatalf("hub meneruskan caller %q", c)
	}
}

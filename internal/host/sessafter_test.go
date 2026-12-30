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
	"fargrip/internal/privacy"
	"fargrip/internal/proto"
	"fargrip/internal/testkit"

	"github.com/gorilla/websocket"
)

// Hitungan layar privasi tidak ikut diulang percobaan yang sampai ke PC ini. Kalau habis selagi kunci PC masih menunggu, PC-nya
// dikunci sebelum layarnya dibuka, sekali saja, dan pengontrolnya tetap bisa kembali.
func TestPrivacyOpensAfterLock(t *testing.T) {
	for _, c := range []struct{ try, back bool }{{false, true}, {false, false}, {true, true}, {true, false}} { // try = sebuah percobaan sedang menyambung
		p, scr := newAfterPC(), &fakeScreen{}
		priv := privacy.NewPrivOwners(scr)
		var lapse []func()
		priv.After = func(_ time.Duration, f func()) { lapse = append(lapse, f) }
		locksAtOpen := -1
		priv.Open = func() { p.LockNow(); locksAtOpen = p.locks; p.LockNow() }
		p.open("a", "", "ke-a")
		if _, _, err := priv.Acquire(privacy.PrivOldKey+"a", "a", privacy.OverlaySpec{BG: "#000000", FG: "#FFFFFF"}); err != nil {
			t.Fatal(err)
		}
		priv.Ended("a", "koneksi failed")
		p.end("a", "koneksi failed", false)
		p.Proved("cA", proto.BackMAC([]byte("ke-a"), "cA")) // percobaan yang sampai: hanya kunci PC yang menunggu lebih lama
		p.lapse(0)
		last := "a"
		if c.try {
			last = "a1"
			p.open(last, "a", "ke-a1")
		}
		lapse[0]()
		if locksAtOpen != 1 || p.locks != 1 || p.pw != testkit.PwOnce || priv.Active() {
			t.Fatalf("saat layar privasi dibuka: dikunci %d kali, sesudahnya %d, password %q, masih menutup %v", locksAtOpen, p.locks, p.pw, priv.Active())
		}
		if c.try {
			p.end(last, proto.ByeLost, false)
		}
		if c.back {
			p.open("a2", last, "ke-a2")
			p.Connected("a2")
			if p.LockNow() {
				t.Error("dikunci selagi pengontrolnya sudah kembali")
			}
			p.end("a2", "client keluar", false)
			if p.locks != 2 {
				t.Errorf("sesi berikutnya: dikunci %d kali", p.locks)
			}
			continue
		}
		p.lapse(len(p.timer) - 1)
		p.want(t, "tidak kembali sesudah PC-nya dikunci", 1)
	}
	p := newAfterPC()
	p.open("b", "", "ke-b")
	if p.LockNow() {
		t.Error("dikunci selagi ada sesi")
	}
}

// Dari permintaan sambung sampai sesinya selesai, lewat hub yang tidak tahu apa-apa soal ini: yang lain ditolak dengan password
// itu selama ditunggu, juga bila verifikasinya sudah dimulai; pengontrolnya sendiri kembali, dan password itu tetap berlaku.
func TestReconnectThroughHub(t *testing.T) {
	srv := httptest.NewServer(hub.NewHub(nil).Handler())
	defer srv.Close()
	base := "ws" + strings.TrimPrefix(srv.URL, "http")
	var mu sync.Mutex
	p := newAfterPC()
	last := ""
	g := access.NewAuthGate(func() access.AuthConf {
		mu.Lock()
		defer mu.Unlock()
		return access.AuthConf{ID: testkit.HostIDForTest, Password: p.pw}
	}, func(ws access.Sender, m proto.Msg, ke []byte) {
		mu.Lock()
		defer mu.Unlock()
		p.open(m.SID, m.Cred.Back, string(ke))
		last = m.SID
		ws.Send(proto.Msg{T: "done", SID: m.SID, Reason: m.Cred.Back})
	})
	g.After = p.SessAfter
	hc, _, err := websocket.DefaultDialer.Dial(base+"/ws/host", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer hc.Close()
	host := proto.NewWS(hc)
	host.Send(proto.Msg{T: "register", ID: testkit.HostIDForTest, Key: strings.Repeat("k", 32)})
	hubExpect(t, hc, "registered")
	go func() {
		for {
			var m proto.Msg
			if hc.ReadJSON(&m) != nil {
				return
			}
			switch m.T {
			case "connect":
				g.Connect(host, m)
			case "pake-ok":
				g.Confirm(host, m)
			}
		}
	}()
	// dial menyambung dengan password sekali pakai; back = kunci sesi yang putus, mid = dijalankan sebelum konfirmasinya dikirim
	dial := func(back []byte, mid func()) (string, []byte) {
		c, _, err := websocket.DefaultDialer.Dial(base+"/ws/client", nil)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		pc := proto.NewPakeClient(testkit.HostIDForTest, "pw", "", "", proto.PakeW("pw", testkit.HostIDForTest, testkit.PwOnce), nil)
		c.WriteJSON(proto.Msg{T: "connect", ID: testkit.HostIDForTest, V: 2, Mode: "pw", Pake: hex.EncodeToString(pc.PA)})
		m := hubExpect(t, c, "pake")
		keys, ok := pc.Finish(m.Pake, m.Conf)
		if !ok {
			return "password lain", nil
		}
		if mid != nil {
			mid()
		}
		out := proto.Msg{T: "pake-ok", Conf: hex.EncodeToString(keys.CA)}
		if back != nil {
			out.Mac = proto.BackMAC(back, out.Conf)
		}
		c.WriteJSON(out)
		c.SetReadDeadline(time.Now().Add(5 * time.Second))
		if err := c.ReadJSON(&m); err != nil {
			t.Fatal(err)
		}
		return m.T + " " + m.Reason, keys.Ke
	}
	end := func(reason string) { mu.Lock(); defer mu.Unlock(); p.end(last, reason, false) }

	r, ke := dial(nil, nil)
	if r != "done " {
		t.Fatalf("sesi pertama: %q", r)
	}
	first := last
	if r, _ := dial(nil, func() { end("koneksi failed") }); r != "reject bad-password" {
		t.Errorf("orang lain, verifikasinya dimulai sebelum sesinya putus: %q", r)
	}
	if r, _ := dial(nil, nil); r != "reject bad-password" {
		t.Errorf("orang lain dengan password yang sama: %q", r)
	}
	if r, _ := dial([]byte("kunci sesi karangan"), nil); r != "reject bad-password" {
		t.Errorf("orang lain dengan bukti palsu: %q", r)
	}
	if r, ke = dial(ke, nil); r != "done "+first {
		t.Fatalf("pengontrolnya sendiri: %q, mau sesi %s", r, first)
	}
	end("koneksi failed")
	if r, _ := dial(nil, func() { mu.Lock(); defer mu.Unlock(); p.lapse(len(p.timer) - 1) }); r != "reject bad-password" {
		t.Errorf("orang lain, passwordnya diganti di tengah verifikasi: %q", r)
	}
	p.want(t, "tidak kembali", 1)
	if r, _ := dial(ke, nil); r != "password lain" {
		t.Errorf("password lama sesudah diganti: %q", r)
	}
	p.Mu.Lock()
	p.fixed = true // password tetap: siapa pun yang tahu boleh menyambung, juga selama ditunggu
	p.pw = testkit.PwOnce
	p.Mu.Unlock()
	if r, _ = dial(nil, nil); r != "done " {
		t.Fatalf("password tetap: %q", r)
	}
	end("koneksi failed")
	if r, _ = dial(nil, nil); r != "done " {
		t.Errorf("password tetap, orang lain selagi ditunggu: %q", r)
	}
}

// Hub yang berhenti membaca: password baru dan kunci PC (bagian dari leave) sudah selesai sebelum kabar ke hub mulai dikirim.
func TestSessEndBeforeStuckHub(t *testing.T) {
	p := newAfterPC()
	p.open("a", "", "ke-a")
	stuck, sent := make(chan struct{}), make(chan struct{})
	nop := func() {}
	e := sessEnd{hangUp: nop, release: nop, rest: nop,
		leave: func() { time.Sleep(20 * time.Millisecond); p.end("a", "diputus dari PC ini", false) },
		tellHub: func() {
			if p.locks != 1 {
				t.Error("hub dikabari sebelum password diganti dan PC dikunci")
			}
			close(sent)
			<-stuck
		}}
	done := testkit.Background(e.run)
	testkit.Soon(t, sent, "hub tidak dikabari")
	p.want(t, "hub macet", 1)
	close(stuck)
	testkit.Soon(t, done, "tidak selesai")
}

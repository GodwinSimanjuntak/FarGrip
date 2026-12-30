package main

import (
	"encoding/hex"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/pion/webrtc/v4"
)

const pwOnce = "sekali-pakai"

// afterPC = PC tiruan dengan "password baru setiap sesi selesai" dan "kunci setelah sesi" menyala. Waktu tunggunya habis lewat
// lapse, tanpa jam.
type afterPC struct {
	*sessAfter
	sess  []string
	pw    string
	fixed bool // password tidak diganti sesudah sesi
	locks int
	asked int // kunci yang diminta pengontrol
	timer []func()
}

func newAfterPC() *afterPC {
	p := &afterPC{pw: pwOnce}
	p.sessAfter = newSessAfter(func() int { return len(p.sess) }, func() string {
		if p.fixed {
			return ""
		}
		return p.pw
	}, func(asked bool) bool {
		p.locks++
		if asked {
			p.asked++
		}
		return true
	}, func(was string) {
		if !p.fixed && (was == "" || was == p.pw) {
			p.pw = "baru-" + p.pw
		}
	})
	p.after = func(d time.Duration, f func()) {
		if d != backWait {
			panic(d)
		}
		p.timer = append(p.timer, f)
	}
	return p
}

func (p *afterPC) open(sid, back string, ke string) (lock bool, old []any) {
	return p.opened(sid, back, sid, []byte(ke), func() { p.sess = append(p.sess, sid) })
}

func (p *afterPC) end(sid, reason string, lock bool) { p.endAs(sid, reason, true, lock) }

// endAs = end; may = false untuk sesi yang tidak menyambung ulang sendiri (Terminal).
func (p *afterPC) endAs(sid, reason string, may, lock bool) {
	p.closed(sid, mayReturn(reason), may, lock, func() int {
		p.sess = slices.DeleteFunc(p.sess, func(s string) bool { return s == sid })
		return len(p.sess)
	})
}

func (p *afterPC) lapse(i int) { p.timer[i]() }

// want: berapa kali password dan kunci dikerjakan sejauh ini.
func (p *afterPC) want(t *testing.T, when string, n int) {
	t.Helper()
	pw := strings.Repeat("baru-", n) + pwOnce
	if p.locks != n || p.pw != pw {
		t.Fatalf("%s: dikunci %d kali, password %q; harusnya %d kali, %q", when, p.locks, p.pw, n, pw)
	}
}

func TestAfterPurposefulEnd(t *testing.T) {
	for _, reason := range []string{"client keluar", "koneksi closed", "diputus dari PC ini", "diputus dari perangkat lain", "akses akun dicabut", byeSuspend} {
		p := newAfterPC()
		p.open("a", "", "ke-a")
		p.open("b", "", "ke-b")
		p.end("a", reason, true)
		p.want(t, reason+", masih ada sesi lain", 0)
		p.end("b", reason, false)
		p.want(t, reason, 1)
		if p.asked != 1 {
			t.Errorf("%s: permintaan kunci dari sesi yang lebih dulu selesai hilang", reason)
		}
	}
	// pengontrol lain yang sedang putus tidak menundanya
	p := newAfterPC()
	p.open("a", "", "ke-a")
	p.open("b", "", "ke-b")
	p.end("a", "koneksi failed", false)
	p.end("b", "client keluar", false)
	p.want(t, "sesi terakhir diakhiri dengan sengaja", 1)
	p.lapse(0)
	p.want(t, "waktu tunggu yang tersisa", 1)
}

func TestAfterNetworkLoss(t *testing.T) {
	for _, reason := range []string{"koneksi failed", "timeout menyambung", byeLost, byeAgain} {
		p := newAfterPC()
		p.open("a", "", "ke-a")
		p.end("a", reason, true)
		p.want(t, reason+", masih ditunggu", 0)
		if p.hold() != pwOnce {
			t.Errorf("%s: password sekali pakai terbuka untuk siapa pun", reason)
		}
		if lock, old := p.open("a2", "a", "ke-a2"); !lock || len(old) != 0 {
			t.Errorf("%s: permintaan kunci tidak ikut ke sambungan ulangnya: %v %v", reason, lock, old)
		}
		p.connected("a2")
		if p.hold() != "" {
			t.Errorf("%s: password masih ditahan sesudah pengontrolnya kembali", reason)
		}
		p.lapse(0)
		p.want(t, reason+", sudah kembali", 0)
		p.end("a2", reason, false)
		p.lapse(1)
		p.want(t, reason+", tidak kembali", 1)
		if p.asked != 0 {
			t.Errorf("%s: dikunci menurut permintaan yang sudah dicabut", reason)
		}
	}
	// sesi tanpa kunci sesi (minta izin) tidak bisa membuktikan diri, jadi tidak ditunggu
	p := newAfterPC()
	p.open("q", "", "")
	p.end("q", "koneksi failed", false)
	p.want(t, "sesi yang disetujui tanpa password", 1)
}

// Satu gangguan jaringan memutus jendela Remote dan sesi lain yang tidak bisa kembali sendiri (Terminal, atau yang disetujui tanpa
// password): yang mana pun yang ditutup belakangan, jendela Remote-nya tetap ditunggu dan permintaan kunci keduanya tidak hilang.
func TestAfterSharedOutage(t *testing.T) {
	for _, c := range []struct {
		name, ke string
		may      bool
	}{{"terminal", "ke-t", false}, {"minta izin", "", true}} {
		for _, last := range []bool{true, false} {
			when := c.name + map[bool]string{true: " belakangan", false: " lebih dulu"}[last]
			outage := func() *afterPC {
				p := newAfterPC()
				p.open("r", "", "ke-r")
				p.open("t", "", c.ke)
				if last {
					p.end("r", "koneksi failed", false)
				}
				p.endAs("t", byeLost, c.may, true)
				if !last {
					p.end("r", "koneksi failed", false)
				}
				p.want(t, when, 0)
				if p.hold() != pwOnce {
					t.Errorf("%s: password sekali pakai terbuka untuk siapa pun", when)
				}
				return p
			}
			p := outage()
			if s := p.proved("cA", backMAC([]byte("ke-r"), "cA")); s != "r" {
				t.Fatalf("%s: hak kembali jendela Remote hilang: %q", when, s)
			}
			p.open("r2", "r", "ke-r2")
			p.end("r2", "client keluar", false)
			p.want(t, when+", kembali lalu selesai", 1)
			q := outage()
			q.lapse(0)
			q.want(t, when+", tidak kembali", 1)
			if p.asked != 1 || q.asked != 1 {
				t.Errorf("%s: permintaan kunci hilang: %d %d", when, p.asked, q.asked)
			}
		}
	}
	// tanpa siapa pun yang ditunggu, Terminal yang putus tetap mengakhirinya saat itu juga
	p := newAfterPC()
	p.open("t", "", "ke-t")
	p.endAs("t", "koneksi failed", false, false)
	p.want(t, "hanya terminal", 1)
}

// Hitungan layar privasi tidak ikut diulang percobaan yang sampai ke PC ini. Kalau habis selagi kunci PC masih menunggu, PC-nya
// dikunci sebelum layarnya dibuka, sekali saja, dan pengontrolnya tetap bisa kembali.
func TestPrivacyOpensAfterLock(t *testing.T) {
	for _, c := range []struct{ try, back bool }{{false, true}, {false, false}, {true, true}, {true, false}} { // try = sebuah percobaan sedang menyambung
		p, scr := newAfterPC(), &fakeScreen{}
		priv := newPrivOwners(scr)
		var lapse []func()
		priv.after = func(_ time.Duration, f func()) { lapse = append(lapse, f) }
		locksAtOpen := -1
		priv.open = func() { p.lockNow(); locksAtOpen = p.locks; p.lockNow() }
		p.open("a", "", "ke-a")
		if _, _, err := priv.acquire(privOldKey+"a", "a", overlaySpec{BG: "#000000", FG: "#FFFFFF"}); err != nil {
			t.Fatal(err)
		}
		priv.ended("a", "koneksi failed")
		p.end("a", "koneksi failed", false)
		p.proved("cA", backMAC([]byte("ke-a"), "cA")) // percobaan yang sampai: hanya kunci PC yang menunggu lebih lama
		p.lapse(0)
		last := "a"
		if c.try {
			last = "a1"
			p.open(last, "a", "ke-a1")
		}
		lapse[0]()
		if locksAtOpen != 1 || p.locks != 1 || p.pw != pwOnce || priv.active() {
			t.Fatalf("saat layar privasi dibuka: dikunci %d kali, sesudahnya %d, password %q, masih menutup %v", locksAtOpen, p.locks, p.pw, priv.active())
		}
		if c.try {
			p.end(last, byeLost, false)
		}
		if c.back {
			p.open("a2", last, "ke-a2")
			p.connected("a2")
			if p.lockNow() {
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
	if p.lockNow() {
		t.Error("dikunci selagi ada sesi")
	}
}

// Pengontrol lain yang datang selagi menunggu: password dan kunci dikerjakan sebelum sesinya dibuka, seperti dulu.
func TestAfterSomebodyElse(t *testing.T) {
	p := newAfterPC()
	p.open("a", "", "ke-a")
	p.end("a", "koneksi failed", false)
	p.opened("lain", "", "lain", []byte("ke-lain"), func() {
		if p.locks != 1 {
			t.Error("sesi orang lain dibuka sebelum PC dikunci")
		}
		p.sess = append(p.sess, "lain")
	})
	p.want(t, "pengontrol lain", 1)
	if s := p.proved("cA", backMAC([]byte("ke-a"), "cA")); s != "" {
		t.Errorf("bukti dari sesi yang sudah selesai diterima: %q", s)
	}
	// password yang dibuat orang di PC ini selagi menunggu tidak diganti lagi, dan berlaku untuk siapa pun
	p = newAfterPC()
	p.open("a", "", "ke-a")
	p.end("a", "koneksi failed", false)
	p.pw = "dari-orang-di-PC"
	if p.hold() != "" {
		t.Error("password yang baru dibuat ikut ditahan")
	}
	p.lapse(0)
	if p.pw != "dari-orang-di-PC" || p.locks != 1 {
		t.Errorf("password jadi %q, dikunci %d kali", p.pw, p.locks)
	}
}

// Percobaan sambung ulang yang gagal di tengah jalan tidak menghabiskan haknya: percobaan berikutnya membawa kunci sesi yang putus.
// Bukti yang sampai mengulang waktu tunggunya, dan sambungan lama yang belum diketahui putus diserahkan untuk ditutup.
func TestAfterRetries(t *testing.T) {
	p := newAfterPC()
	p.open("a", "", "ke-a")
	prove := func(ke string) string { return p.proved("cA", backMAC([]byte(ke), "cA")) }
	if s := prove("ke-a"); s != "a" {
		t.Fatalf("bukti untuk sesi yang masih tercatat: %q", s)
	}
	if _, old := p.open("a1", "a", "ke-a1"); len(old) != 1 || old[0] != "a" {
		t.Fatalf("sambungan lama yang harus ditutup: %v", old)
	}
	p.end("a", byeAgain, false)
	for i, sid := range []string{"a1", "a2", "a3"} {
		p.end(sid, byeLost, true)
		if s := prove("ke-a"); s != sid {
			t.Fatalf("percobaan %d: bukti dengan kunci sesi yang putus menunjuk %q", i+1, s)
		}
		p.lapse(len(p.timer) - 2)
		p.want(t, "waktu tunggu sebelum buktinya sampai", 0)
		next := []string{"a2", "a3", "a4"}[i]
		if lock, _ := p.open(next, sid, "ke-"+next); !lock {
			t.Fatalf("percobaan %d: permintaan kunci hilang", i+1)
		}
	}
	for _, bad := range []string{"", "ke-lain", "ke-a"} { // empat sambungan yang terakhir
		if s := prove(bad); s != "" {
			t.Errorf("bukti dengan kunci %q diterima: %q", bad, s)
		}
	}
	if s := p.proved("cA-lain", backMAC([]byte("ke-a4"), "cA")); s != "" {
		t.Errorf("bukti untuk verifikasi lain diterima: %q", s)
	}
	p.end("a4", "client keluar", false)
	p.want(t, "selesai", 1)
}

// Selama percobaan sambung ulang belum tersambung, PC-nya belum dipakai siapa pun: password sekali pakainya tetap tertutup untuk
// orang lain, dan aplikasi yang ditutup saat itu tetap mengganti password dan mengunci PC.
func TestAfterWhileTrying(t *testing.T) {
	try := func() *afterPC {
		p := newAfterPC()
		p.open("a", "", "ke-a")
		p.end("a", "koneksi failed", true)
		p.open("a1", "a", "ke-a1")
		if p.hold() != pwOnce {
			t.Error("password sekali pakai terbuka selagi pengontrolnya menyambung")
		}
		return p
	}
	p := try()
	p.connected("a1")
	if p.hold() != "" || p.drop(nil) {
		t.Error("sudah tersambung, tetapi masih dianggap ditunggu")
	}
	p.want(t, "tersambung", 0)
	p = try()
	if !p.drop(nil) || p.asked != 1 {
		t.Error("aplikasi ditutup selagi pengontrolnya menyambung: tidak dikerjakan")
	}
	p.want(t, "aplikasi ditutup", 1)
	p = try()
	p.open("lain", "", "ke-lain")
	p.want(t, "pengontrol lain masuk", 1)
}

// Sesi yang sengaja diakhiri di PC ini selagi jaringan pengontrolnya mati: kabarnya tidak sampai, tetapi sambung ulangnya ditolak
// dengan alasannya. Yang dibuka lagi oleh orangnya, tanpa bukti, diterima.
func TestKickedControllerDoesNotReturn(t *testing.T) {
	for _, waiting := range []bool{false, true} {
		p := newAfterPC()
		p.fixed = true
		p.open("a", "", "ke-a")
		p.open("b", "", "ke-b")
		if waiting {
			p.end("a", "koneksi failed", false)
		}
		mine := func(ref any) bool { return ref == "a" }
		p.kick(mine, "diputus dari PC ini")
		if waiting {
			p.drop(mine)
		} else {
			p.end("a", "diputus dari PC ini", false)
		}
		g, got := testGate(authConf{ID: testHostID, Password: pwOnce})
		g.after = p.sessAfter
		ws := &fakeWS{}
		dial := func(sid, ke string) string {
			pc := newPakeClient(testHostID, "pw", "", "", pakeW("pw", testHostID, pwOnce), nil)
			g.connect(ws, Msg{T: "connect", SID: sid, V: 2, Mode: "pw", Pake: hex.EncodeToString(pc.pA), From: "10.0.0.2"})
			keys, ok := pc.finish(ws.last().Pake, ws.last().Conf)
			if !ok {
				t.Fatal("verifikasi gagal")
			}
			in := Msg{SID: sid, Conf: hex.EncodeToString(keys.cA)}
			if ke != "" {
				in.Mac = backMAC([]byte(ke), in.Conf)
			}
			n := len(*got)
			if g.confirm(ws, in); len(*got) > n {
				return "diterima"
			}
			return ws.last().Reason
		}
		if r := dial("s1", "ke-a"); r != "diputus dari PC ini" {
			t.Errorf("sedang ditunggu %v: sambung ulang yang diputus: %q", waiting, r)
		}
		if r := dial("s2", ""); r != "diterima" {
			t.Errorf("dibuka lagi oleh orangnya: %q", r)
		}
		if r := dial("s3", "ke-b"); r != "diterima" {
			t.Errorf("pengontrol lain: %q", r)
		}
	}
}

// Aplikasi ditutup, PC dimatikan atau tidur, atau aksesnya dicabut selagi menunggu: dikerjakan saat itu juga, sekali.
func TestAfterDrop(t *testing.T) {
	p := newAfterPC()
	if p.drop(nil) {
		t.Error("tanpa sesi: ada yang dikerjakan")
	}
	p.open("a", "", "ke-a")
	if p.drop(nil) {
		t.Error("sesi yang masih terbuka: ada yang dikerjakan")
	}
	p.end("a", "koneksi failed", true)
	if p.drop(func(ref any) bool { return ref == "lain" }) {
		t.Error("yang dicabut akses sesi lain")
	}
	p.want(t, "akses lain dicabut", 0)
	if !p.drop(func(ref any) bool { return ref == "a" }) || p.drop(nil) {
		t.Error("tidak dikerjakan tepat sekali")
	}
	p.lapse(0)
	p.want(t, "dicabut", 1)
	if p.asked != 1 {
		t.Error("permintaan kunci dari pengontrol hilang")
	}
}

// Dari permintaan sambung sampai sesinya selesai, lewat hub yang tidak tahu apa-apa soal ini: yang lain ditolak dengan password
// itu selama ditunggu, juga bila verifikasinya sudah dimulai; pengontrolnya sendiri kembali, dan password itu tetap berlaku.
func TestReconnectThroughHub(t *testing.T) {
	srv := httptest.NewServer(NewHub(nil).Handler())
	defer srv.Close()
	base := "ws" + strings.TrimPrefix(srv.URL, "http")
	var mu sync.Mutex
	p := newAfterPC()
	last := ""
	g := newAuthGate(func() authConf {
		mu.Lock()
		defer mu.Unlock()
		return authConf{ID: testHostID, Password: p.pw}
	}, func(ws sender, m Msg, ke []byte) {
		mu.Lock()
		defer mu.Unlock()
		p.open(m.SID, m.cred.back, string(ke))
		last = m.SID
		ws.send(Msg{T: "done", SID: m.SID, Reason: m.cred.back})
	})
	g.after = p.sessAfter
	hc, _, err := websocket.DefaultDialer.Dial(base+"/ws/host", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer hc.Close()
	host := newWS(hc)
	host.send(Msg{T: "register", ID: testHostID, Key: strings.Repeat("k", 32)})
	hubExpect(t, hc, "registered")
	go func() {
		for {
			var m Msg
			if hc.ReadJSON(&m) != nil {
				return
			}
			switch m.T {
			case "connect":
				g.connect(host, m)
			case "pake-ok":
				g.confirm(host, m)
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
		pc := newPakeClient(testHostID, "pw", "", "", pakeW("pw", testHostID, pwOnce), nil)
		c.WriteJSON(Msg{T: "connect", ID: testHostID, V: 2, Mode: "pw", Pake: hex.EncodeToString(pc.pA)})
		m := hubExpect(t, c, "pake")
		keys, ok := pc.finish(m.Pake, m.Conf)
		if !ok {
			return "password lain", nil
		}
		if mid != nil {
			mid()
		}
		out := Msg{T: "pake-ok", Conf: hex.EncodeToString(keys.cA)}
		if back != nil {
			out.Mac = backMAC(back, out.Conf)
		}
		c.WriteJSON(out)
		c.SetReadDeadline(time.Now().Add(5 * time.Second))
		if err := c.ReadJSON(&m); err != nil {
			t.Fatal(err)
		}
		return m.T + " " + m.Reason, keys.ke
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
	p.mu.Lock()
	p.fixed = true // password tetap: siapa pun yang tahu boleh menyambung, juga selama ditunggu
	p.pw = pwOnce
	p.mu.Unlock()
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
	done := background(e.run)
	soon(t, sent, "hub tidak dikabari")
	p.want(t, "hub macet", 1)
	close(stuck)
	soon(t, done, "tidak selesai")
}

// Batas waktu menyambung hanya untuk sesi yang belum pernah tersambung; yang tersendat sesaat dibiarkan pulih.
func TestSessUpLimit(t *testing.T) {
	for _, c := range []struct {
		was   bool
		state webrtc.PeerConnectionState
		ended bool
	}{
		{false, webrtc.PeerConnectionStateConnecting, true},
		{false, webrtc.PeerConnectionStateConnected, false},
		{true, webrtc.PeerConnectionStateDisconnected, false},
		{true, webrtc.PeerConnectionStateConnected, false},
	} {
		var u sessUp
		u.once.Store(c.was)
		var ended atomic.Bool
		asked := make(chan struct{})
		var once sync.Once
		u.limit(time.Millisecond, func() webrtc.PeerConnectionState { once.Do(func() { close(asked) }); return c.state }, func() { ended.Store(true) })
		if !c.was {
			soon(t, asked, "batas waktunya tidak pernah diperiksa")
		}
		time.Sleep(30 * time.Millisecond)
		if ended.Load() != c.ended {
			t.Errorf("pernah tersambung %v, sekarang %s: ditutup %v", c.was, c.state, ended.Load())
		}
	}
}

// Penjaga: gerbang verifikasi di host yang sebenarnya memakai penantian yang sama dengan Session.Close, sebelum hub mana pun
// disambungkan.
func TestAfterWiring(t *testing.T) {
	b, err := os.ReadFile("host_windows.go")
	if err != nil {
		t.Fatal(err)
	}
	src := strings.ReplaceAll(string(b), "\r\n", "\n")
	at := -1
	for _, want := range []string{"\th.gate = newAuthGate(", "\th.gate.after = h.ends()\n", "\th.priv.open = h.lockFirst\n", "\t\th.ends().drop(nil) // ", "\tgo h.runLocalHub(", "\ts.up.limit(connectWait, "} {
		i := strings.Index(src, want)
		if i <= at || strings.Count(src, want) != 1 {
			t.Errorf("host_windows.go: %q tidak ada tepat sekali, atau urutannya salah", strings.TrimSpace(want))
		}
		at = i
	}
}

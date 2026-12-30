package access

import (
	"encoding/hex"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"fargrip/internal/power"
	"fargrip/internal/proto"
	"fargrip/internal/testkit"

	"github.com/pion/webrtc/v4"
)

// afterPC = PC tiruan dengan "password baru setiap sesi selesai" dan "kunci setelah sesi" menyala. Waktu tunggunya habis lewat
// lapse, tanpa jam.
type afterPC struct {
	*SessAfter
	sess  []string
	pw    string
	fixed bool // password tidak diganti sesudah sesi
	locks int
	asked int // kunci yang diminta pengontrol
	timer []func()
}

func newAfterPC() *afterPC {
	p := &afterPC{pw: testkit.PwOnce}
	p.SessAfter = NewSessAfter(func() int { return len(p.sess) }, func() string {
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
	p.After = func(d time.Duration, f func()) {
		if d != BackWait {
			panic(d)
		}
		p.timer = append(p.timer, f)
	}
	return p
}

func (p *afterPC) open(sid, back string, ke string) (lock bool, old []any) {
	return p.Opened(sid, back, sid, []byte(ke), func() { p.sess = append(p.sess, sid) })
}

func (p *afterPC) end(sid, reason string, lock bool) { p.endAs(sid, reason, true, lock) }

// endAs = end; may = false untuk sesi yang tidak menyambung ulang sendiri (Terminal).
func (p *afterPC) endAs(sid, reason string, may, lock bool) {
	p.Closed(sid, proto.MayReturn(reason), may, lock, func() int {
		p.sess = slices.DeleteFunc(p.sess, func(s string) bool { return s == sid })
		return len(p.sess)
	})
}

func (p *afterPC) lapse(i int) { p.timer[i]() }

// want: berapa kali password dan kunci dikerjakan sejauh ini.
func (p *afterPC) want(t *testing.T, when string, n int) {
	t.Helper()
	pw := strings.Repeat("baru-", n) + testkit.PwOnce
	if p.locks != n || p.pw != pw {
		t.Fatalf("%s: dikunci %d kali, password %q; harusnya %d kali, %q", when, p.locks, p.pw, n, pw)
	}
}

func TestAfterPurposefulEnd(t *testing.T) {
	for _, reason := range []string{"client keluar", "koneksi closed", "diputus dari PC ini", "diputus dari perangkat lain", "akses akun dicabut", power.ByeSuspend} {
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
	for _, reason := range []string{"koneksi failed", "timeout menyambung", proto.ByeLost, proto.ByeAgain} {
		p := newAfterPC()
		p.open("a", "", "ke-a")
		p.end("a", reason, true)
		p.want(t, reason+", masih ditunggu", 0)
		if p.Hold() != testkit.PwOnce {
			t.Errorf("%s: password sekali pakai terbuka untuk siapa pun", reason)
		}
		if lock, old := p.open("a2", "a", "ke-a2"); !lock || len(old) != 0 {
			t.Errorf("%s: permintaan kunci tidak ikut ke sambungan ulangnya: %v %v", reason, lock, old)
		}
		p.Connected("a2")
		if p.Hold() != "" {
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
				p.endAs("t", proto.ByeLost, c.may, true)
				if !last {
					p.end("r", "koneksi failed", false)
				}
				p.want(t, when, 0)
				if p.Hold() != testkit.PwOnce {
					t.Errorf("%s: password sekali pakai terbuka untuk siapa pun", when)
				}
				return p
			}
			p := outage()
			if s := p.Proved("cA", proto.BackMAC([]byte("ke-r"), "cA")); s != "r" {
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

// Pengontrol lain yang datang selagi menunggu: password dan kunci dikerjakan sebelum sesinya dibuka, seperti dulu.
func TestAfterSomebodyElse(t *testing.T) {
	p := newAfterPC()
	p.open("a", "", "ke-a")
	p.end("a", "koneksi failed", false)
	p.Opened("lain", "", "lain", []byte("ke-lain"), func() {
		if p.locks != 1 {
			t.Error("sesi orang lain dibuka sebelum PC dikunci")
		}
		p.sess = append(p.sess, "lain")
	})
	p.want(t, "pengontrol lain", 1)
	if s := p.Proved("cA", proto.BackMAC([]byte("ke-a"), "cA")); s != "" {
		t.Errorf("bukti dari sesi yang sudah selesai diterima: %q", s)
	}
	// password yang dibuat orang di PC ini selagi menunggu tidak diganti lagi, dan berlaku untuk siapa pun
	p = newAfterPC()
	p.open("a", "", "ke-a")
	p.end("a", "koneksi failed", false)
	p.pw = "dari-orang-di-PC"
	if p.Hold() != "" {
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
	prove := func(ke string) string { return p.Proved("cA", proto.BackMAC([]byte(ke), "cA")) }
	if s := prove("ke-a"); s != "a" {
		t.Fatalf("bukti untuk sesi yang masih tercatat: %q", s)
	}
	if _, old := p.open("a1", "a", "ke-a1"); len(old) != 1 || old[0] != "a" {
		t.Fatalf("sambungan lama yang harus ditutup: %v", old)
	}
	p.end("a", proto.ByeAgain, false)
	for i, sid := range []string{"a1", "a2", "a3"} {
		p.end(sid, proto.ByeLost, true)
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
	if s := p.Proved("cA-lain", proto.BackMAC([]byte("ke-a4"), "cA")); s != "" {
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
		if p.Hold() != testkit.PwOnce {
			t.Error("password sekali pakai terbuka selagi pengontrolnya menyambung")
		}
		return p
	}
	p := try()
	p.Connected("a1")
	if p.Hold() != "" || p.Drop(nil) {
		t.Error("sudah tersambung, tetapi masih dianggap ditunggu")
	}
	p.want(t, "tersambung", 0)
	p = try()
	if !p.Drop(nil) || p.asked != 1 {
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
		p.Kick(mine, "diputus dari PC ini")
		if waiting {
			p.Drop(mine)
		} else {
			p.end("a", "diputus dari PC ini", false)
		}
		g, got := testGate(AuthConf{ID: testkit.HostIDForTest, Password: testkit.PwOnce})
		g.After = p.SessAfter
		ws := &fakeWS{}
		dial := func(sid, ke string) string {
			pc := proto.NewPakeClient(testkit.HostIDForTest, "pw", "", "", proto.PakeW("pw", testkit.HostIDForTest, testkit.PwOnce), nil)
			g.Connect(ws, proto.Msg{T: "connect", SID: sid, V: 2, Mode: "pw", Pake: hex.EncodeToString(pc.PA), From: "10.0.0.2"})
			keys, ok := pc.Finish(ws.last().Pake, ws.last().Conf)
			if !ok {
				t.Fatal("verifikasi gagal")
			}
			in := proto.Msg{SID: sid, Conf: hex.EncodeToString(keys.CA)}
			if ke != "" {
				in.Mac = proto.BackMAC([]byte(ke), in.Conf)
			}
			n := len(*got)
			if g.Confirm(ws, in); len(*got) > n {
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
	if p.Drop(nil) {
		t.Error("tanpa sesi: ada yang dikerjakan")
	}
	p.open("a", "", "ke-a")
	if p.Drop(nil) {
		t.Error("sesi yang masih terbuka: ada yang dikerjakan")
	}
	p.end("a", "koneksi failed", true)
	if p.Drop(func(ref any) bool { return ref == "lain" }) {
		t.Error("yang dicabut akses sesi lain")
	}
	p.want(t, "akses lain dicabut", 0)
	if !p.Drop(func(ref any) bool { return ref == "a" }) || p.Drop(nil) {
		t.Error("tidak dikerjakan tepat sekali")
	}
	p.lapse(0)
	p.want(t, "dicabut", 1)
	if p.asked != 1 {
		t.Error("permintaan kunci dari pengontrol hilang")
	}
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
		var u SessUp
		u.Once.Store(c.was)
		var ended atomic.Bool
		asked := make(chan struct{})
		var once sync.Once
		u.Limit(time.Millisecond, func() webrtc.PeerConnectionState { once.Do(func() { close(asked) }); return c.state }, func() { ended.Store(true) })
		if !c.was {
			testkit.Soon(t, asked, "batas waktunya tidak pernah diperiksa")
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
	b, err := testkit.ReadRepo("host_windows.go")
	if err != nil {
		t.Fatal(err)
	}
	src := strings.ReplaceAll(string(b), "\r\n", "\n")
	at := -1
	for _, want := range []string{"\th.Gate = access.NewAuthGate(", "\th.Gate.After = h.Ends()\n", "\th.Priv.Open = h.lockFirst\n", "\t\th.Ends().Drop(nil) // ", "\tgo h.runLocalHub(", "\ts.Up.Limit(access.ConnectWait, "} {
		i := strings.Index(src, want)
		if i <= at || strings.Count(src, want) != 1 {
			t.Errorf("host_windows.go: %q tidak ada tepat sekali, atau urutannya salah", strings.TrimSpace(want))
		}
		at = i
	}
}

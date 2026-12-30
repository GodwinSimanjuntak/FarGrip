package power

import (
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"fargrip/internal/common"
	"fargrip/internal/hub"
	"fargrip/internal/proto"
	"fargrip/internal/testkit"
	"fargrip/internal/winapi"
)

// Sebelum tidur: kait dijalankan dulu, lalu semua sesi ditutup dengan kabar, dan event baru kembali setelah selesai
// (PC tidur begitu event kembali).
func TestSuspendEndsSessions(t *testing.T) {
	var mu sync.Mutex
	var order []string
	note := func(s string) { mu.Lock(); order = append(order, s); mu.Unlock() }
	mk := func() *testkit.FakeSleeper {
		return &testkit.FakeSleeper{OnDone: func(reason string, notify bool) {
			if !notify {
				t.Error("pengontrol tidak dikabari")
			}
			note("tutup")
		}}
	}
	a, b := mk(), mk()
	w := &SuspendWatch{Before: func() { note("kait") }, Sessions: func() []common.Closer { return []common.Closer{a, b} },
		Reconnect: func() { t.Error("mendaftar ulang sebelum bangun") }, Wait: SuspendWait}
	w.Event(winapi.PbtSuspend)
	if got := strings.Join(order, ","); got != "kait,tutup,tutup" {
		t.Fatalf("urutan sebelum tidur: %s", got)
	}
	if a.Reasons() != "pc tidur" || b.Reasons() != "pc tidur" {
		t.Fatalf("alasan: %q, %q", a.Reasons(), b.Reasons())
	}
}

// Sesi atau kait yang macet / panic tidak menahan PC tidur, dan tidak menahan sesi lain ditutup.
func TestSuspendIsBounded(t *testing.T) {
	stuck := make(chan struct{})
	defer close(stuck)
	bad := &testkit.FakeSleeper{OnDone: func(string, bool) { <-stuck }}
	boom := &testkit.FakeSleeper{OnDone: func(string, bool) { panic("uji") }}
	for name, hook := range map[string]func(){"macet": func() { <-stuck }, "panic": func() { panic("uji") }} {
		ok := &testkit.FakeSleeper{}
		w := &SuspendWatch{Before: hook, Sessions: func() []common.Closer { return []common.Closer{bad, boom, ok} }, Wait: 300 * time.Millisecond}
		start := time.Now()
		w.Event(winapi.PbtSuspend)
		if d := time.Since(start); d > 1500*time.Millisecond {
			t.Errorf("kait %s: menahan tidur %v", name, d)
		}
		for end := time.Now().Add(2 * time.Second); ok.Reasons() == "" && time.Now().Before(end); {
			time.Sleep(5 * time.Millisecond)
		}
		if ok.Reasons() != "pc tidur" {
			t.Errorf("kait %s: sesi lain tidak ditutup", name)
		}
	}
	if SuspendWait+100*time.Millisecond > 2*time.Second || SuspendHookWait+SuspendFlush >= SuspendWait {
		t.Error("batas waktu melebihi yang diberikan Windows")
	}
}

// Setelah bangun: mendaftar ulang ke hub sekali. Kabar kedua (PbtResumeSuspend) datang saat PC disentuh, bisa lama
// setelah pengontrol menyambung lagi; sesi baru itu tidak boleh ditutup dan koneksi hub-nya tidak boleh diputus.
func TestResumeOnce(t *testing.T) {
	var mu sync.Mutex
	var live []common.Closer
	again := make(chan struct{}, 5)
	w := &SuspendWatch{Before: func() {}, Wait: SuspendWait, Reconnect: func() { again <- struct{}{} }, Renew: func() {},
		Connecting: func() bool { return false },
		Sessions:   func() []common.Closer { mu.Lock(); defer mu.Unlock(); return append([]common.Closer(nil), live...) }}
	set := func(s ...common.Closer) { mu.Lock(); live = s; mu.Unlock() }
	reconnected := func(step string, want bool) {
		t.Helper()
		d := 3 * time.Second
		if !want {
			d = 200 * time.Millisecond
		}
		select {
		case <-again:
			if !want {
				t.Fatalf("%s: koneksi hub diputus", step)
			}
		case <-time.After(d):
			if want {
				t.Fatalf("%s: tidak mendaftar ulang", step)
			}
		}
	}

	// sesi yang belum selesai ditutup saat PC tidur: penutupannya ditunggu dulu, baru koneksi hub diganti. Sesi yang
	// dibuka setelah kabar tidur (host masih jalan di Modern Standby) tidak ikut ditutup.
	frozen := make(chan struct{})
	left, fresh := &testkit.FakeSleeper{OnDone: func(string, bool) { <-frozen }}, &testkit.FakeSleeper{}
	w.Wait = 50 * time.Millisecond
	set(left)
	w.Event(winapi.PbtSuspend)
	set(left, fresh)
	w.Event(winapi.PbtResumeAutomatic)
	reconnected("sesi lama belum selesai ditutup", false)
	close(frozen)
	reconnected("bangun", true)
	if fresh.Reasons() != "" {
		t.Fatal("sesi yang dibuka setelah kabar tidur ikut ditutup saat bangun")
	}
	if left.Reasons() != "pc tidur" {
		t.Fatalf("sesi sisa: %q", left.Reasons())
	}
	set(fresh)
	w.Event(winapi.PbtResumeSuspend)
	reconnected("disentuh setelah bangun", false)
	if fresh.Reasons() != "" {
		t.Fatal("sesi baru ditutup oleh kabar bangun yang kedua")
	}
	// bangun tanpa kabar tidur (tidur darurat): daftar ulang, sesi dibiarkan
	w.Event(winapi.PbtResumeAutomatic)
	reconnected("bangun tanpa kabar tidur", true)
	if fresh.Reasons() != "" {
		t.Fatal("sesi ditutup padahal kabar tidurnya tidak pernah ada")
	}
	w.Event(winapi.PbtSuspend)
	w.Event(winapi.PbtResumeSuspend) // hanya kabar kedua yang sampai: tetap mendaftar ulang
	reconnected("bangun lewat kabar kedua saja", true)
}

// Sesi yang masih menyambung saat PC bangun (di Modern Standby sesi itulah yang membangunkannya) memakai koneksi hub yang
// sekarang: koneksi itu baru diganti setelah sesi itu diberi waktu, dan tidak diganti bila PC keburu tidur lagi.
func TestResumeSparesConnectingSession(t *testing.T) {
	again := make(chan time.Time, 5)
	renewed := 0 // permintaan daya dipasang ulang tiap kabar bangun, tanpa menunggu pendaftaran ke hub
	w := &SuspendWatch{Before: func() {}, Wait: SuspendWait, Settle: 400 * time.Millisecond,
		Sessions: func() []common.Closer { return nil }, Connecting: func() bool { return true },
		Reconnect: func() { again <- time.Now() }, Renew: func() { renewed++ }}
	start := time.Now()
	w.Event(winapi.PbtSuspend)
	w.Event(winapi.PbtResumeAutomatic)
	select {
	case at := <-again:
		if d := at.Sub(start); d < w.Settle {
			t.Fatalf("koneksi hub diputus %v setelah bangun, sesi masih menyambung", d)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("tidak pernah mendaftar ulang")
	}
	if w.Event(winapi.PbtResumeSuspend); renewed != 2 {
		t.Errorf("permintaan daya dipasang ulang %d kali dalam dua kabar bangun", renewed)
	}
	w.Event(winapi.PbtSuspend)
	w.Event(winapi.PbtResumeAutomatic)
	time.Sleep(50 * time.Millisecond)
	w.Event(winapi.PbtSuspend)
	select {
	case <-again:
		t.Fatal("mendaftar ulang padahal PC sudah tidur lagi")
	case <-time.After(w.Settle + 200*time.Millisecond):
	}
	if ResumeSettle < 3*time.Second || ResumeSettle > 10*time.Second {
		t.Errorf("resumeSettle %v", ResumeSettle)
	}
}

// Protokol: alasan "pc tidur" sampai ke pengontrol lewat hub apa adanya, dan setelah bangun PC itu langsung terdaftar
// lagi dan bisa disambung, walau hub belum tahu koneksi lamanya mati.
func TestHubSuspendReason(t *testing.T) {
	srv := httptest.NewServer(hub.NewHub(nil).Handler())
	defer srv.Close()
	base := "ws" + strings.TrimPrefix(srv.URL, "http")
	reg := proto.Msg{T: "register", ID: testkit.HostIDForTest, Key: strings.Repeat("k", 32), Name: "HOST-UJI"}
	host := testkit.HubDial(t, base+"/ws/host")
	host.WriteJSON(reg)
	hubExpect(t, host, "registered")
	connect := proto.Msg{T: "connect", ID: testkit.HostIDForTest, V: 2, Mode: "ask", Name: "UJI"}
	c1 := testkit.HubDial(t, base+"/ws/client")
	c1.WriteJSON(connect)
	sid := hubExpect(t, host, "connect").SID

	back := make(chan string, 1)
	w := &SuspendWatch{Before: func() {}, Wait: SuspendWait, Renew: func() {}, Connecting: func() bool { return false },
		Sessions: func() []common.Closer {
			return []common.Closer{&testkit.FakeSleeper{OnDone: func(reason string, _ bool) { host.WriteJSON(proto.Msg{T: "bye", SID: sid, Reason: reason}) }}}
		},
		Reconnect: func() { // koneksi lama sengaja dibiarkan terbuka
			h2 := testkit.HubDial(t, base+"/ws/host")
			h2.WriteJSON(reg)
			hubExpect(t, h2, "registered")
			c2 := testkit.HubDial(t, base+"/ws/client")
			c2.WriteJSON(connect)
			back <- hubExpect(t, h2, "connect").SID
		}}
	w.Event(winapi.PbtSuspend)
	if b := hubExpect(t, c1, "bye"); b.Reason != "pc tidur" {
		t.Fatalf("alasan yang sampai: %+v", b)
	}
	w.Sessions = func() []common.Closer { return nil }
	w.Event(winapi.PbtResumeAutomatic)
	select {
	case s := <-back:
		if s == "" || s == sid {
			t.Fatalf("sambungan setelah bangun: %q", s)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("PC itu tidak bisa disambung lagi setelah bangun")
	}

	// pengontrol mengenal alasan itu dan tidak menganggapnya layak dicoba lagi
	js, err := testkit.ReadRepo("web/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for reason, text := range map[string]string{ByeSuspend: "PC itu masuk mode tidur", proto.ByeQuit: "FarGrip di PC itu ditutup", proto.ByeOff: "PC itu dimatikan"} {
		if !regexp.MustCompile(`'` + reason + `': tr\('` + text).Match(js) {
			t.Errorf("web/app.js tidak mengenal alasan %q", reason)
		}
		if m := regexp.MustCompile(`RC_REASONS = new Set\(.*`).Find(js); m == nil || strings.Contains(string(m), reason) {
			t.Errorf("RC_REASONS: %s", m)
		}
	}
}

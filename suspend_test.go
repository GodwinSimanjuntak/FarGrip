package main

import (
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// sesi tiruan: mencatat alasan penutupan
type fakeSleeper struct {
	mu     sync.Mutex
	closed []string
	onDone func(reason string, notify bool)
}

func (f *fakeSleeper) Close(reason string, notify bool) {
	if f.onDone != nil {
		f.onDone(reason, notify)
	}
	f.mu.Lock()
	f.closed = append(f.closed, reason)
	f.mu.Unlock()
}

func (f *fakeSleeper) reasons() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.closed, ",")
}

// Sebelum tidur: kait dijalankan dulu, lalu semua sesi ditutup dengan kabar, dan event baru kembali setelah selesai
// (PC tidur begitu event kembali).
func TestSuspendEndsSessions(t *testing.T) {
	var mu sync.Mutex
	var order []string
	note := func(s string) { mu.Lock(); order = append(order, s); mu.Unlock() }
	mk := func() *fakeSleeper {
		return &fakeSleeper{onDone: func(reason string, notify bool) {
			if !notify {
				t.Error("pengontrol tidak dikabari")
			}
			note("tutup")
		}}
	}
	a, b := mk(), mk()
	w := &suspendWatch{before: func() { note("kait") }, sessions: func() []closer { return []closer{a, b} },
		reconnect: func() { t.Error("mendaftar ulang sebelum bangun") }, wait: suspendWait}
	w.event(pbtSuspend)
	if got := strings.Join(order, ","); got != "kait,tutup,tutup" {
		t.Fatalf("urutan sebelum tidur: %s", got)
	}
	if a.reasons() != "pc tidur" || b.reasons() != "pc tidur" {
		t.Fatalf("alasan: %q, %q", a.reasons(), b.reasons())
	}
}

// Sesi atau kait yang macet / panic tidak menahan PC tidur, dan tidak menahan sesi lain ditutup.
func TestSuspendIsBounded(t *testing.T) {
	stuck := make(chan struct{})
	defer close(stuck)
	bad := &fakeSleeper{onDone: func(string, bool) { <-stuck }}
	boom := &fakeSleeper{onDone: func(string, bool) { panic("uji") }}
	for name, hook := range map[string]func(){"macet": func() { <-stuck }, "panic": func() { panic("uji") }} {
		ok := &fakeSleeper{}
		w := &suspendWatch{before: hook, sessions: func() []closer { return []closer{bad, boom, ok} }, wait: 300 * time.Millisecond}
		start := time.Now()
		w.event(pbtSuspend)
		if d := time.Since(start); d > 1500*time.Millisecond {
			t.Errorf("kait %s: menahan tidur %v", name, d)
		}
		for end := time.Now().Add(2 * time.Second); ok.reasons() == "" && time.Now().Before(end); {
			time.Sleep(5 * time.Millisecond)
		}
		if ok.reasons() != "pc tidur" {
			t.Errorf("kait %s: sesi lain tidak ditutup", name)
		}
	}
	if suspendWait+100*time.Millisecond > 2*time.Second || suspendHookWait+suspendFlush >= suspendWait {
		t.Error("batas waktu melebihi yang diberikan Windows")
	}
}

// Setelah bangun: mendaftar ulang ke hub sekali. Kabar kedua (pbtResumeSuspend) datang saat PC disentuh, bisa lama
// setelah pengontrol menyambung lagi; sesi baru itu tidak boleh ditutup dan koneksi hub-nya tidak boleh diputus.
func TestResumeOnce(t *testing.T) {
	var mu sync.Mutex
	var live []closer
	again := make(chan struct{}, 5)
	w := &suspendWatch{before: func() {}, wait: suspendWait, reconnect: func() { again <- struct{}{} }, renew: func() {},
		connecting: func() bool { return false },
		sessions:   func() []closer { mu.Lock(); defer mu.Unlock(); return append([]closer(nil), live...) }}
	set := func(s ...closer) { mu.Lock(); live = s; mu.Unlock() }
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
	left, fresh := &fakeSleeper{onDone: func(string, bool) { <-frozen }}, &fakeSleeper{}
	w.wait = 50 * time.Millisecond
	set(left)
	w.event(pbtSuspend)
	set(left, fresh)
	w.event(pbtResumeAutomatic)
	reconnected("sesi lama belum selesai ditutup", false)
	close(frozen)
	reconnected("bangun", true)
	if fresh.reasons() != "" {
		t.Fatal("sesi yang dibuka setelah kabar tidur ikut ditutup saat bangun")
	}
	if left.reasons() != "pc tidur" {
		t.Fatalf("sesi sisa: %q", left.reasons())
	}
	set(fresh)
	w.event(pbtResumeSuspend)
	reconnected("disentuh setelah bangun", false)
	if fresh.reasons() != "" {
		t.Fatal("sesi baru ditutup oleh kabar bangun yang kedua")
	}
	// bangun tanpa kabar tidur (tidur darurat): daftar ulang, sesi dibiarkan
	w.event(pbtResumeAutomatic)
	reconnected("bangun tanpa kabar tidur", true)
	if fresh.reasons() != "" {
		t.Fatal("sesi ditutup padahal kabar tidurnya tidak pernah ada")
	}
	w.event(pbtSuspend)
	w.event(pbtResumeSuspend) // hanya kabar kedua yang sampai: tetap mendaftar ulang
	reconnected("bangun lewat kabar kedua saja", true)
}

// Sesi yang masih menyambung saat PC bangun (di Modern Standby sesi itulah yang membangunkannya) memakai koneksi hub yang
// sekarang: koneksi itu baru diganti setelah sesi itu diberi waktu, dan tidak diganti bila PC keburu tidur lagi.
func TestResumeSparesConnectingSession(t *testing.T) {
	again := make(chan time.Time, 5)
	renewed := 0 // permintaan daya dipasang ulang tiap kabar bangun, tanpa menunggu pendaftaran ke hub
	w := &suspendWatch{before: func() {}, wait: suspendWait, settle: 400 * time.Millisecond,
		sessions: func() []closer { return nil }, connecting: func() bool { return true },
		reconnect: func() { again <- time.Now() }, renew: func() { renewed++ }}
	start := time.Now()
	w.event(pbtSuspend)
	w.event(pbtResumeAutomatic)
	select {
	case at := <-again:
		if d := at.Sub(start); d < w.settle {
			t.Fatalf("koneksi hub diputus %v setelah bangun, sesi masih menyambung", d)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("tidak pernah mendaftar ulang")
	}
	if w.event(pbtResumeSuspend); renewed != 2 {
		t.Errorf("permintaan daya dipasang ulang %d kali dalam dua kabar bangun", renewed)
	}
	w.event(pbtSuspend)
	w.event(pbtResumeAutomatic)
	time.Sleep(50 * time.Millisecond)
	w.event(pbtSuspend)
	select {
	case <-again:
		t.Fatal("mendaftar ulang padahal PC sudah tidur lagi")
	case <-time.After(w.settle + 200*time.Millisecond):
	}
	if resumeSettle < 3*time.Second || resumeSettle > 10*time.Second {
		t.Errorf("resumeSettle %v", resumeSettle)
	}
}

// Protokol: alasan "pc tidur" sampai ke pengontrol lewat hub apa adanya, dan setelah bangun PC itu langsung terdaftar
// lagi dan bisa disambung, walau hub belum tahu koneksi lamanya mati.
func TestHubSuspendReason(t *testing.T) {
	srv := httptest.NewServer(NewHub(nil).Handler())
	defer srv.Close()
	base := "ws" + strings.TrimPrefix(srv.URL, "http")
	reg := Msg{T: "register", ID: testHostID, Key: strings.Repeat("k", 32), Name: "HOST-UJI"}
	host := hubDial(t, base+"/ws/host")
	host.WriteJSON(reg)
	hubExpect(t, host, "registered")
	connect := Msg{T: "connect", ID: testHostID, V: 2, Mode: "ask", Name: "UJI"}
	c1 := hubDial(t, base+"/ws/client")
	c1.WriteJSON(connect)
	sid := hubExpect(t, host, "connect").SID

	back := make(chan string, 1)
	w := &suspendWatch{before: func() {}, wait: suspendWait, renew: func() {}, connecting: func() bool { return false },
		sessions: func() []closer {
			return []closer{&fakeSleeper{onDone: func(reason string, _ bool) { host.WriteJSON(Msg{T: "bye", SID: sid, Reason: reason}) }}}
		},
		reconnect: func() { // koneksi lama sengaja dibiarkan terbuka
			h2 := hubDial(t, base+"/ws/host")
			h2.WriteJSON(reg)
			hubExpect(t, h2, "registered")
			c2 := hubDial(t, base+"/ws/client")
			c2.WriteJSON(connect)
			back <- hubExpect(t, h2, "connect").SID
		}}
	w.event(pbtSuspend)
	if b := hubExpect(t, c1, "bye"); b.Reason != "pc tidur" {
		t.Fatalf("alasan yang sampai: %+v", b)
	}
	w.sessions = func() []closer { return nil }
	w.event(pbtResumeAutomatic)
	select {
	case s := <-back:
		if s == "" || s == sid {
			t.Fatalf("sambungan setelah bangun: %q", s)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("PC itu tidak bisa disambung lagi setelah bangun")
	}

	// pengontrol mengenal alasan itu dan tidak menganggapnya layak dicoba lagi
	js, err := os.ReadFile("web/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for reason, text := range map[string]string{byeSuspend: "PC itu masuk mode tidur", byeQuit: "FarGrip di PC itu ditutup", byeOff: "PC itu dimatikan"} {
		if !regexp.MustCompile(`'` + reason + `': tr\('` + text).Match(js) {
			t.Errorf("web/app.js tidak mengenal alasan %q", reason)
		}
		if m := regexp.MustCompile(`RC_REASONS = new Set\(.*`).Find(js); m == nil || strings.Contains(string(m), reason) {
			t.Errorf("RC_REASONS: %s", m)
		}
	}
}

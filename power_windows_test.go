package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/pion/webrtc/v4"
)

// Windows menerima permintaan daya yang disusun execState: tiap panggilan mengembalikan keadaan thread sebelumnya.
func TestApplyExecState(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	call := func(f uint32) uint32 { r, _, _ := procSetThreadExecState.Call(uintptr(f)); return uint32(r) }
	call(esContinuous)
	defer call(esContinuous)
	prev := esContinuous
	for _, f := range []uint32{execState(false, 1, 0), execState(false, 2, 1), execState(true, 0, 0), execState(false, 0, 0)} {
		if got := call(f); got&^esContinuous != prev&^esContinuous || got == 0 {
			t.Fatalf("sebelum %#x: keadaan thread %#x, seharusnya %#x", f, got, prev)
		}
		prev = f
	}
}

func TestSuspendNotifyRegister(t *testing.T) {
	stop, err := onSuspendResume(func(uint32) {})
	if err != nil {
		t.Fatal(err)
	}
	if err := stop(); err != nil {
		t.Fatalf("berhenti mendengarkan: %v", err)
	}
}

// Session.Close melepas permintaan daya, dan kabar tidur Windows menutup sesi dengan alasan yang sampai ke pengontrol.
func TestSessionHoldsAwakeUntilSuspend(t *testing.T) {
	up := websocket.Upgrader{}
	done := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(done)
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		ws := newWS(c)
		h := &Host{cfg: &Config{ID: testHostID}, sessions: map[string]*Session{}}
		for _, x := range []struct { // berurutan: sesi terminal dan sesi lihat saja tidak menahan layar
			sid  string
			term *termSess
			view bool
			want uint32
		}{
			{"sesi-terminal", &termSess{}, true, esContinuous | esSystemRequired},
			{"sesi-lihat", nil, true, esContinuous | esSystemRequired},
			{"sesi-layar", nil, false, esContinuous | esSystemRequired | esDisplayRequired},
		} {
			pc, err := webrtc.NewPeerConnection(webrtc.Configuration{})
			if err != nil {
				t.Error(err)
				return
			}
			s := &Session{h: h, sig: ws, sid: x.sid, pc: pc, term: x.term, input: NewInput(nil, nil)}
			s.input.viewOnly.Store(x.view)
			h.sessions[x.sid] = s
			trackAwake(s)
			if x.want&esDisplayRequired != 0 && awake.live[x.sid].away == nil {
				t.Error("sesi layar tidak bisa dikabari bahwa ia ditinggal")
			}
			if state, _ := awake.want(); state != x.want {
				t.Errorf("setelah %s dibuka: %#x, seharusnya %#x", x.sid, state, x.want)
			}
		}
		hook := beforeSuspend
		defer func() { beforeSuspend = hook }()
		var hooked atomic.Bool
		beforeSuspend = func() { hooked.Store(true) }
		h.suspendWatch().event(pbtSuspend)
		if !hooked.Load() {
			t.Error("beforeSuspend tidak dijalankan sebelum tidur")
		}
		if state, _ := awake.want(); state != esContinuous || h.sessionCount() != 0 {
			t.Errorf("setelah tidur: %#x, %d sesi", state, h.sessionCount())
		}
	}))
	defer srv.Close()
	c := hubDial(t, "ws"+strings.TrimPrefix(srv.URL, "http"))
	for range 3 {
		if b := hubExpect(t, c, "bye"); b.Reason != "pc tidur" {
			t.Errorf("kabar ke pengontrol: %+v", b)
		}
	}
	<-done
}

// Sesi yang sudah ditutup selagi dibuat tidak meninggalkan permintaan daya.
func TestTrackAwakeClosedSession(t *testing.T) {
	s := &Session{sid: "sesi-tutup", input: NewInput(nil, nil)}
	s.gone.Store(true)
	trackAwake(s)
	if state, _ := awake.want(); state != esContinuous {
		t.Fatalf("permintaan tertinggal: %#x", state)
	}
}

// Input sesi yang boleh mengendalikan dihitung sebagai pemakaian lewat semua jalurnya (agen, layar aman, kombinasi
// tombol); isi clipboard dan sesi lihat saja tidak.
func TestInputCountsAsUse(t *testing.T) {
	uses := 0
	in := NewInput(nil, func(string) {})
	in.virt = true
	in.onUse = func() { uses++ }
	in.viaAgent = func([]byte) bool { return true }
	step := func(name string, want int, f func()) {
		t.Helper()
		uses = 0
		if f(); uses != want {
			t.Errorf("%s: %d pemakaian, seharusnya %d", name, uses, want)
		}
	}
	step("posisi pertama", 0, func() { in.Handle([]byte(`["m",0.4,0.5]`)) })
	step("gerakan mouse", 1, func() { in.Handle([]byte(`["m",0.5,0.5]`)) })
	step("posisi yang sama", 0, func() { in.Handle([]byte(`["m",0.5,0.5]`)) })
	step("clipboard", 0, func() { in.Handle([]byte(`["c","teks"]`)) })
	step("kombinasi tombol", 1, func() { in.Combo([]string{"MetaLeft"}) })
	in.fwd = func([]byte) bool { return true }
	step("layar aman / host SYSTEM", 1, func() { in.Handle([]byte(`["k","KeyA",1]`)) })
	in.viewOnly.Store(true)
	step("lihat saja", 0, func() { in.Handle([]byte(`["k","KeyA",1]`)); in.Combo([]string{"MetaLeft"}) })
}

// Posisi pertama tidak sampai ke Windows, yang akan mencatatnya sebagai orang di depan PC; klik sesudahnya tetap jatuh di
// posisi itu. Berlaku juga di host SYSTEM / layar aman (fwd).
func TestInputHoldsUnusedPosition(t *testing.T) {
	for _, secure := range []bool{false, true} {
		var sent []string
		rec := func(d []byte) bool { sent = append(sent, string(d)); return true }
		in := NewInput(nil, nil)
		in.virt = true
		in.onUse = func() {}
		in.viaAgent = rec
		want := `["M",32767,16383] ["b",0,1]`
		if secure {
			in.fwd, want = rec, `["m",0.5,0.25] ["b",0,1]`
		}
		in.Handle([]byte(`["m",0.5,0.25]`))
		if len(sent) != 0 {
			t.Errorf("fwd %v: posisi pertama disuntikkan: %v", secure, sent)
		}
		in.Handle([]byte(`["b",0,1]`))
		if got := strings.Join(sent, " "); got != want {
			t.Errorf("fwd %v: disuntikkan %s, seharusnya %s", secure, got, want)
		}
	}
}

// Membangunkan layar menggerakkan mouse lewat Windows; catatan "terakhir disentuh" Windows ikut berubah, tapi itu bukan
// orang di depan PC.
func TestWakeIsNotLocalUse(t *testing.T) {
	a := newAwakeState()
	a.idle = idleFor
	start := time.Now()
	a.waking(wakeDisplay)
	time.Sleep(100 * time.Millisecond)
	if idleFor() > time.Since(start)+wakeSlack {
		t.Skip("gerakan mouse buatan tidak tercatat di mesin ini (tanpa desktop)")
	}
	a.local()
	if a.used.After(start.Add(-wakeSlack)) {
		t.Errorf("gerakan mouse buatan dihitung sebagai orang di depan PC: %v setelah mulai", a.used.Sub(start))
	}
}

// Pengaturan "sesi ditinggal" langsung berlaku, tersimpan, dan terbaca lagi. Config lama: menyala.
func TestAwayLockSetting(t *testing.T) {
	t.Setenv("AppData", t.TempDir())
	defer awake.setHold(false)
	old := &Config{ID: testHostID, Password: "sandi-uji", Key: strings.Repeat("k", 32)}
	old.save()
	h := &Host{cfg: loadConfig()}
	if h.cfg.HoldScreen || h.settingsInfo()["awayLock"] != true {
		t.Fatal("config lama: layar tidak boleh mati dan terkunci secara bawaan")
	}
	for _, on := range []bool{false, true} {
		r := httptest.NewRequest("POST", "/api/local/settings", strings.NewReader(fmt.Sprintf(`{"awayLock":%v}`, on)))
		if msg := h.applySettings(r); msg != "" {
			t.Fatal(msg)
		}
		awake.mu.Lock()
		hold := awake.hold
		awake.mu.Unlock()
		if hold == on || loadConfig().HoldScreen == on || h.settingsInfo()["awayLock"] != on {
			t.Errorf("awayLock %v: hold %v, tersimpan %v, Pengaturan %v", on, hold, loadConfig().HoldScreen, h.settingsInfo()["awayLock"])
		}
	}
}

// Setelah layar menyala lagi encoder dimulai sekarang juga, walau percobaan yang gagal baru saja, dan jeda cobanya dihitung
// dari awal. Dua sesi yang kembali bersamaan memulainya sekali.
func TestMediaRevive(t *testing.T) {
	m := &Media{ffmpeg: filepath.Join(t.TempDir(), "tidak-ada.exe"), encoder: "libx264", users: 2, fails: 9, startedAt: time.Now()}
	defer func() { m.mu.Lock(); m.users = 0; m.stopLocked(); m.mu.Unlock() }()
	gen := m.gen.Load()
	m.RequestKeyframe(false)
	if m.gen.Load() != gen {
		t.Fatal("RequestKeyframe memulai encoder yang baru saja dimulai")
	}
	m.Revive()
	m.mu.Lock()
	fails := m.fails // start ke berkas yang tidak ada gagal sekali
	m.mu.Unlock()
	if m.gen.Load() == gen || fails != 1 {
		t.Errorf("encoder tidak dimulai lagi dari awal: gen %d -> %d, gagal %d", gen, m.gen.Load(), fails)
	}
	gen = m.gen.Load()
	if m.Revive(); m.gen.Load() != gen {
		t.Error("sesi kedua yang kembali memulai encoder sekali lagi")
	}
}

// Pengaturan "sesi ditinggal" dan "Jaga PC tetap menyala" sampai ke host SYSTEM: aplikasi -> host.json -> config yang dibaca
// host itu.
func TestAwakeSettingsReachSystemHost(t *testing.T) {
	for _, want := range []Config{{}, {HoldScreen: true}, {KeepAwake: true}} {
		b, err := json.Marshal(syncedFrom(&want))
		if err != nil {
			t.Fatal(err)
		}
		var c Config
		if err := json.Unmarshal(b, &c); err != nil || c.HoldScreen != want.HoldScreen || c.KeepAwake != want.KeepAwake {
			t.Errorf("HoldScreen %v, KeepAwake %v dibaca host SYSTEM sebagai %v, %v (%v)", want.HoldScreen, want.KeepAwake, c.HoldScreen, c.KeepAwake, err)
		}
	}
}

// Hanya sesi yang belum tersambung lewat koneksi hub yang sekarang yang menunda pendaftaran ulang setelah bangun.
func TestConnectingViaHub(t *testing.T) {
	pc, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	ws := &wsConn{}
	h := &Host{sessions: map[string]*Session{}}
	h.hubWS.Store(ws)
	check := func(step string, want bool) {
		t.Helper()
		if got := h.suspendWatch().connecting(); got != want {
			t.Errorf("%s: %v", step, got)
		}
	}
	if got := h.suspendWatch().settle; got != resumeSettle {
		t.Errorf("jeda bagi sesi yang sedang menyambung: %v, seharusnya %v", got, resumeSettle)
	}
	check("tanpa sesi", false)
	s := &Session{h: h, sig: ws, sid: "sesi-baru", pc: pc}
	h.sessions[s.sid] = s
	check("sesi sedang menyambung", true)
	s.sig = &wsConn{}
	check("sesi lewat hub lain", false)
	s.sig = ws
	s.gone.Store(true)
	check("sesi sedang ditutup", false)
	s.gone.Store(false)
	pc.Close()
	check("jalur sudah tidak menyambung", false)
	h.asking = map[string]bool{"tamu": true}
	check("tamu menunggu persetujuan", true)
}

// Bangun dari tidur lewat jalur aslinya. Tanpa alamat hub (PC tanpa akun) permintaan sambung ulang harus habis dipakai;
// kalau tidak, runHubLoop berputar tanpa jeda. Dengan hub, PC itu langsung mendaftar lagi.
func TestWakeReregisters(t *testing.T) {
	up := websocket.Upgrader{}
	regs := make(chan string, 5)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		for {
			var m Msg
			if c.ReadJSON(&m) != nil {
				return
			}
			if m.T == "register" {
				regs <- m.ID
				c.WriteJSON(Msg{T: "registered", ID: m.ID})
			}
		}
	}))
	defer srv.Close()
	h := &Host{cfg: &Config{ID: testHostID, Key: strings.Repeat("k", 32)}, sessions: map[string]*Session{}}
	setHub := func(u string) { h.mu.Lock(); h.cfg.Hub = u; h.mu.Unlock() }
	defer setHub("")
	w := h.suspendWatch()
	asked := make(chan struct{}, 1)
	again := w.reconnect
	w.reconnect = func() { again(); asked <- struct{}{} }
	wake := func() {
		t.Helper()
		w.event(pbtSuspend)
		w.event(pbtResumeAutomatic)
		select {
		case <-asked:
		case <-time.After(3 * time.Second):
			t.Fatal("bangun tidak meminta sambung ulang")
		}
	}
	registered := func(step string) {
		t.Helper()
		select {
		case <-regs:
		case <-time.After(10 * time.Second):
			t.Fatalf("%s: tidak mendaftar ke hub", step)
		}
	}

	go h.runHubLoop()
	wake()
	awake.mu.Lock()
	due := awake.due
	awake.mu.Unlock()
	if !due {
		t.Error("bangun tidak memasang ulang permintaan daya")
	}
	for end := time.Now().Add(3 * time.Second); h.hubNow.Load(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("tanpa hub: permintaan sambung ulang tidak pernah habis, runHubLoop berputar tanpa jeda")
		}
	}
	setHub(srv.URL)
	registered("hub baru diisi")
	for end := time.Now().Add(3 * time.Second); h.hubWS.Load() == nil && time.Now().Before(end); {
		time.Sleep(10 * time.Millisecond)
	}
	wake()
	registered("setelah bangun")
}

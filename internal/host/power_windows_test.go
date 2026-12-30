package host

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"fargrip/internal/config"
	"fargrip/internal/input"
	"fargrip/internal/power"
	"fargrip/internal/proto"
	"fargrip/internal/testkit"
	"fargrip/internal/winapi"

	"github.com/gorilla/websocket"
	"github.com/pion/webrtc/v4"
)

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
		ws := proto.NewWS(c)
		h := &Host{Cfg: &config.Config{ID: testkit.HostIDForTest}, Sessions: map[string]*Session{}}
		for _, x := range []struct { // berurutan: sesi terminal dan sesi lihat saja tidak menahan layar
			sid  string
			term *TermSess
			view bool
			want uint32
		}{
			{"sesi-terminal", &TermSess{}, true, power.EsContinuous | power.EsSystemRequired},
			{"sesi-lihat", nil, true, power.EsContinuous | power.EsSystemRequired},
			{"sesi-layar", nil, false, power.EsContinuous | power.EsSystemRequired | power.EsDisplayRequired},
		} {
			pc, err := webrtc.NewPeerConnection(webrtc.Configuration{})
			if err != nil {
				t.Error(err)
				return
			}
			s := &Session{H: h, Sig: ws, Sid: x.sid, Pc: pc, Term: x.term, Input: input.NewInput(nil, nil)}
			s.Input.ViewOnly.Store(x.view)
			h.Sessions[x.sid] = s
			trackAwake(s)
			if x.want&power.EsDisplayRequired != 0 && power.Awake.Live[x.sid].Away == nil {
				t.Error("sesi layar tidak bisa dikabari bahwa ia ditinggal")
			}
			if state, _ := power.Awake.Want(); state != x.want {
				t.Errorf("setelah %s dibuka: %#x, seharusnya %#x", x.sid, state, x.want)
			}
		}
		hook := power.BeforeSuspend
		defer func() { power.BeforeSuspend = hook }()
		var hooked atomic.Bool
		power.BeforeSuspend = func() { hooked.Store(true) }
		h.suspendWatch().Event(winapi.PbtSuspend)
		if !hooked.Load() {
			t.Error("beforeSuspend tidak dijalankan sebelum tidur")
		}
		if state, _ := power.Awake.Want(); state != power.EsContinuous || h.SessionCount() != 0 {
			t.Errorf("setelah tidur: %#x, %d sesi", state, h.SessionCount())
		}
	}))
	defer srv.Close()
	c := testkit.HubDial(t, "ws"+strings.TrimPrefix(srv.URL, "http"))
	for range 3 {
		if b := hubExpect(t, c, "bye"); b.Reason != "pc tidur" {
			t.Errorf("kabar ke pengontrol: %+v", b)
		}
	}
	<-done
}

// Sesi yang sudah ditutup selagi dibuat tidak meninggalkan permintaan daya.
func TestTrackAwakeClosedSession(t *testing.T) {
	s := &Session{Sid: "sesi-tutup", Input: input.NewInput(nil, nil)}
	s.gone.Store(true)
	trackAwake(s)
	if state, _ := power.Awake.Want(); state != power.EsContinuous {
		t.Fatalf("permintaan tertinggal: %#x", state)
	}
}

// Pengaturan "sesi ditinggal" langsung berlaku, tersimpan, dan terbaca lagi. Config lama: menyala.
func TestAwayLockSetting(t *testing.T) {
	t.Setenv("AppData", t.TempDir())
	defer power.Awake.SetHold(false)
	old := &config.Config{ID: testkit.HostIDForTest, Password: "sandi-uji", Key: strings.Repeat("k", 32)}
	saveConfig(old)
	h := &Host{Cfg: config.LoadConfig()}
	if h.Cfg.HoldScreen || h.settingsInfo()["awayLock"] != true {
		t.Fatal("config lama: layar tidak boleh mati dan terkunci secara bawaan")
	}
	for _, on := range []bool{false, true} {
		r := httptest.NewRequest("POST", "/api/local/settings", strings.NewReader(fmt.Sprintf(`{"awayLock":%v}`, on)))
		if msg := h.applySettings(r); msg != "" {
			t.Fatal(msg)
		}
		power.Awake.Mu.Lock()
		hold := power.Awake.Hold
		power.Awake.Mu.Unlock()
		if hold == on || config.LoadConfig().HoldScreen == on || h.settingsInfo()["awayLock"] != on {
			t.Errorf("awayLock %v: hold %v, tersimpan %v, Pengaturan %v", on, hold, config.LoadConfig().HoldScreen, h.settingsInfo()["awayLock"])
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
	ws := &proto.WsConn{}
	h := &Host{Sessions: map[string]*Session{}}
	h.HubWS.Store(ws)
	check := func(step string, want bool) {
		t.Helper()
		if got := h.suspendWatch().Connecting(); got != want {
			t.Errorf("%s: %v", step, got)
		}
	}
	if got := h.suspendWatch().Settle; got != power.ResumeSettle {
		t.Errorf("jeda bagi sesi yang sedang menyambung: %v, seharusnya %v", got, power.ResumeSettle)
	}
	check("tanpa sesi", false)
	s := &Session{H: h, Sig: ws, Sid: "sesi-baru", Pc: pc}
	h.Sessions[s.Sid] = s
	check("sesi sedang menyambung", true)
	s.Sig = &proto.WsConn{}
	check("sesi lewat hub lain", false)
	s.Sig = ws
	s.gone.Store(true)
	check("sesi sedang ditutup", false)
	s.gone.Store(false)
	pc.Close()
	check("jalur sudah tidak menyambung", false)
	h.Asking = map[string]bool{"tamu": true}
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
			var m proto.Msg
			if c.ReadJSON(&m) != nil {
				return
			}
			if m.T == "register" {
				regs <- m.ID
				c.WriteJSON(proto.Msg{T: "registered", ID: m.ID})
			}
		}
	}))
	defer srv.Close()
	h := &Host{Cfg: &config.Config{ID: testkit.HostIDForTest, Key: strings.Repeat("k", 32)}, Sessions: map[string]*Session{}}
	setHub := func(u string) { h.Mu.Lock(); h.Cfg.Hub = u; h.Mu.Unlock() }
	defer setHub("")
	w := h.suspendWatch()
	asked := make(chan struct{}, 1)
	again := w.Reconnect
	w.Reconnect = func() { again(); asked <- struct{}{} }
	wake := func() {
		t.Helper()
		w.Event(winapi.PbtSuspend)
		w.Event(winapi.PbtResumeAutomatic)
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
	power.Awake.Mu.Lock()
	due := power.Awake.Due
	power.Awake.Mu.Unlock()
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
	for end := time.Now().Add(3 * time.Second); h.HubWS.Load() == nil && time.Now().Before(end); {
		time.Sleep(10 * time.Millisecond)
	}
	wake()
	registered("setelah bangun")
}

//go:build windows

package main

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/pion/webrtc/v4"
	"golang.org/x/sys/windows"
)

// revokeWinHost = Host seperti yang dibuat startHost, sebatas yang dipakai sambungan ke hub, akun, dan sesinya. mode = nama
// yang diberikan ke hostFlags: "app" (aplikasi) atau "host" (tanpa jendela, juga host SYSTEM).
func revokeWinHost(t *testing.T, cfg *Config, mode string) *Host {
	t.Helper()
	api, err := newAPI(webrtc.SettingEngine{})
	if err != nil {
		t.Fatal(err)
	}
	h := &Host{cfg: cfg, api: api, sessions: map[string]*Session{}, asking: map[string]bool{}, acctNow: make(chan struct{}, 1),
		headless: hostFlags(mode, nil).Headless}
	h.gate = newAuthGate(func() authConf {
		h.mu.Lock()
		defer h.mu.Unlock()
		return authConf{ID: h.cfg.ID, Password: h.cfg.Password, AcctKey: h.cfg.AcctKey}
	}, func(ws sender, m Msg, ke []byte) { ws.send(Msg{T: "done", SID: m.SID}) })
	return h
}

// runHubLoopFor menjalankan h.runHubLoop selama tes ini; sesudahnya loop itu diam tanpa hub, dan tidak lagi mengikuti config.json
// (watchApp jalan terus, dan berkas itu milik tes berikutnya).
func runHubLoopFor(t *testing.T, h *Host) {
	go h.runHubLoop()
	t.Cleanup(func() {
		h.mu.Lock()
		h.cfg.Hub, h.cfg.AcctToken, h.cfg.StayHub = "", "", false
		h.disk = configDisk{}
		h.mu.Unlock()
		h.hubReconnect()
	})
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("menunggu: %s", what)
		}
	}
}

// openSession membuka sesi (action "" = layar, "term" = terminal) seperti untuk pemanggil yang lolos verifikasi.
func openSession(t *testing.T, h *Host, sid, action string, cred sessCred) {
	t.Helper()
	if _, err := net.Interfaces(); err != nil {
		t.Skipf("sesi WebRTC tidak bisa dibuat, adapter jaringan tidak terbaca di sini: %v", err)
	}
	h.afterAuth(h.hubWS.Load(), Msg{T: "connect", SID: sid, Action: action, Mode: cred.mode, Name: "UJI", cred: cred}, make([]byte, 32))
	if h.session(sid) == nil {
		t.Fatalf("%s tidak terbuka", sid)
	}
	t.Cleanup(func() {
		if s := h.session(sid); s != nil {
			s.Close("tes selesai", false)
		}
	})
}

func (h *Host) session(sid string) *Session {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.sessions[sid]
}

func setDefaultHub(t *testing.T, u string) {
	old := defaultHub
	defaultHub = u
	t.Cleanup(func() { defaultHub = old })
}

// Host SYSTEM (akses tanpa pengawasan) lawan hub sungguhan: begitu password akun diganti di PC lain, kunci akunnya hilang
// dari memori dan host.json, sesi yang masuk dengan kunci itu diputus, dan sambungan dengan kunci lama ditolak.
func TestSystemHostDropsRevokedAccount(t *testing.T) {
	if !isElevated() {
		t.Skip("host.json hanya bisa dibuka SYSTEM dan Administrators")
	}
	pf, err := os.MkdirTemp("", "bd-sys")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(pf) })
	t.Setenv("ProgramFiles", pf)
	os.MkdirAll(installDir(), 0o755)
	systemMode, configPathOverride = true, hostJSONPath()
	t.Cleanup(func() { systemMode, configPathOverride = false, "" })

	srv, hub, _ := revokeHub(t)
	setDefaultHub(t, srv.URL) // host.json tanpa alamat hub: memakai hub bawaan
	auth, key := acctSecrets(acctMail, acctPwOld)
	newAuth, _ := acctSecrets(acctMail, acctPwNew)
	mine, _ := hub.accts.register(acctMail, auth)
	tok, _, _ := hub.accts.login(acctMail, auth)
	saved := syncedConfig{ID: testHostID, Password: "rahasia1", Key: strings.Repeat("k", 32), AcctEmail: acctMail, AcctToken: tok,
		AcctKey: key, WakeKeys: wolKey, Unattended: true, Verify: "acct", Owner: "S-1-5-21-1-2-3-1001"}
	if err := writeHostJSON(saved); err != nil {
		t.Fatal(err)
	}
	if _, err := readHostJSON(); err != nil {
		t.Fatalf("host.json: %v", err)
	}

	cfg, owner, err := waitHostJSON() // seperti startHost
	if err != nil {
		t.Fatal(err)
	}
	h := revokeWinHost(t, cfg, "host")
	h.owner = owner
	fakeConsole(t, nil)(consoleUser{SID: saved.Owner}) // pemiliknya sedang masuk ke Windows, aplikasinya tertutup
	if h.media, err = NewAgentMedia(); err != nil {
		t.Fatal(err)
	}
	runHubLoopFor(t, h)
	try := func(mode, secret string) string { return goClient(t, wsBase(srv.URL), mode, secret) }
	waitFor(t, "sambungan dengan kunci yang masih berlaku", func() bool { return try("acct", key) == "ok" })

	// satu sesi lewat akun, satu lewat password PC
	openSession(t, h, "sesi-akun", "", newSessCred("acct", key))
	openSession(t, h, "sesi-password", "", newSessCred("pw", ""))
	// program lain sedang membuka host.json tanpa mengizinkannya diganti
	lock, err := windows.CreateFile(utf16(hostJSONPath()), windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if c, out := hubPost(t, srv.URL, "password", mine, map[string]string{"password": auth, "new": newAuth}); c != 200 {
		t.Fatalf("ganti password: %d %v", c, out)
	}
	waitFor(t, "kunci lama ditolak", func() bool { return try("acct", key) == "acct-none" })
	if r := try("pw", "rahasia1"); r != "ok" { // tanpa akun pun host SYSTEM tetap terdaftar di hub bawaan
		t.Fatalf("password PC setelah akunnya dicabut: %q", r)
	}
	waitFor(t, "sesi akun diputus", func() bool { return h.sessionCount() == 1 })
	if h.session("sesi-password") == nil {
		t.Fatal("sesi lewat password PC ikut diputus")
	}
	if s, err := readHostJSON(); err != nil || *s != saved {
		t.Fatalf("host.json yang sedang dipakai program lain: %+v, %v", s, err)
	}
	windows.CloseHandle(lock)
	waitFor(t, "akun terhapus dari host.json", func() bool { s, err := readHostJSON(); return err == nil && s.AcctToken == "" })
	saved.AcctEmail, saved.AcctToken, saved.AcctKey, saved.WakeKeys, saved.StayHub = "", "", "", "", true
	if s, err := readHostJSON(); err != nil || *s != saved || len(h.wolConf("").Ring) != 0 {
		t.Fatalf("host.json setelah akunnya dicabut: %+v, %v, %d kunci bangun di memori", s, err, len(h.wolConf("").Ring))
	}
	if cfg, _, err := waitHostJSON(); err != nil || cfg.activeHub(defaultHub) != srv.URL { // host SYSTEM dimulai ulang
		t.Fatalf("host SYSTEM yang dimulai ulang: %+v, %v", cfg, err)
	}

	// kunci dicabut selagi sesinya sedang dibuat
	pc, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	late := &Session{h: h, sid: "sesi-telat", sig: h.hubWS.Load(), pc: pc, cred: newSessCred("acct", key), input: NewInput(nil, nil)}
	if h.addSession(late) || h.sessionCount() != 1 {
		t.Fatal("sesi yang dibuat dengan kunci yang baru dicabut tetap jalan")
	}

	// aplikasi pemilik sudah menyinkronkan akun yang baru: kabar untuk token lama tidak menghapusnya
	saved.AcctEmail, saved.AcctToken, saved.AcctKey = acctMail, "tok-baru", "kunci-baru"
	if err := writeHostJSON(saved); err != nil {
		t.Fatal(err)
	}
	if err := dropHostJSONAcct(tok); err != nil {
		t.Fatal(err)
	}
	if s, err := readHostJSON(); err != nil || *s != saved {
		t.Fatalf("akun yang baru disinkronkan ikut terhapus: %+v, %v", s, err)
	}
}

// Host dengan config.json: akunnya hilang juga dari berkasnya. Aplikasi dan "FarGrip.exe host" tetap di hub bawaan tanpa
// akun, juga setelah dimulai ulang.
func TestUserHostDropsRevokedAccount(t *testing.T) {
	srv, _, _ := revokeHub(t)
	setDefaultHub(t, srv.URL)
	for _, mode := range []string{"app", "host"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("APPDATA", t.TempDir())
			h := revokeWinHost(t, &Config{ID: testHostID, Password: "rahasia1", Key: strings.Repeat("k", 32), AcctEmail: acctMail,
				AcctToken: "tok", AcctKey: "kunci", WakeKeys: wolKey}, mode)
			h.cfg.save()
			h.acctRevoked("tok-lain", h.effHub(), "")
			if c := loadConfig(); c.AcctToken != "tok" || c.AcctKey != "kunci" {
				t.Fatalf("kabar untuk token lain: %+v", c)
			}
			h.acctRevoked("tok", h.effHub(), "")
			want := Config{ID: testHostID, Password: "rahasia1", Key: strings.Repeat("k", 32), StayHub: true}
			if !reflect.DeepEqual(*h.cfg, want) || h.effHub() != srv.URL {
				t.Fatalf("setelah akunnya dicabut: memori %+v, hub %q", h.cfg, h.effHub())
			}
			waitFor(t, "akun terhapus dari config.json", func() bool { _, c, err := readConfig(); return err == nil && reflect.DeepEqual(c, want) })
			runHubLoopFor(t, h)
			waitFor(t, "permintaan sambung ulang selesai dilayani", func() bool { return !h.hubNow.Load() })
			waitFor(t, "sambungan dengan password PC", func() bool { return goClient(t, wsBase(srv.URL), "pw", "rahasia1") == "ok" })
			for _, next := range []string{"app", "host"} { // config.json yang sama, dimulai ulang
				if u := revokeWinHost(t, loadConfig(), next).effHub(); u != srv.URL {
					t.Errorf("%s yang dimulai ulang: hub %q", next, u)
				}
			}
		})
	}
}

// Akun yang sementara itu diganti aplikasi di PC yang sama dipakai "FarGrip.exe host", dan tidak ditimpa di config.json.
func TestHeadlessHostTakesNewerAccount(t *testing.T) {
	t.Setenv("APPDATA", t.TempDir())
	setDefaultHub(t, "https://hub.contoh.id")
	h := revokeWinHost(t, &Config{ID: testHostID, Password: "rahasia1", Key: strings.Repeat("k", 32), AcctEmail: acctMail,
		AcctToken: "tok-lama", AcctKey: "kunci-lama", WakeKeys: wolKey}, "host")
	app := *h.cfg
	app.Password, app.AcctToken, app.AcctKey, app.WakeKeys = "rahasia2", "tok-baru", "kunci-baru", wolKeyAlien
	app.save()
	h.acctRevoked("tok-lama", h.effHub(), "")
	waitFor(t, "akun baru dipakai", func() bool { return h.acct().get() == acctSess{acctMail, "tok-baru", "kunci-baru"} })
	if c := loadConfig(); !reflect.DeepEqual(*c, app) {
		t.Fatalf("config.json tertimpa: %+v", c)
	}
	if r := h.wolConf("").Ring; len(r) != 1 || r[0].kid != wolAlien[0].kid {
		t.Fatalf("bukan kunci bangun dari config.json yang dipakai: %d kunci", len(r))
	}
}

// Setelah akunnya dicabut, "FarGrip.exe host" menyinkronkan isi config.json ke layanan, bukan pengaturan di memorinya
// dari saat ia dimulai: password PC yang sudah diganti di aplikasi tidak boleh hidup lagi di host SYSTEM.
func TestHeadlessHostSyncsFileNotMemory(t *testing.T) {
	t.Setenv("APPDATA", t.TempDir())
	h := revokeWinHost(t, &Config{ID: testHostID, Password: "pw-lama", Key: strings.Repeat("k", 32), Hub: "https://hub.contoh.id",
		AcctEmail: acctMail, AcctToken: "tok", AcctKey: "kunci"}, "host")
	app := *h.cfg
	app.Password, app.Verify = "pw-baru", "pw+ask"
	app.save()
	sent := make(chan Config, 1) // sinkron langsung setelah berkasnya dibersihkan
	onConfigSaved = func(c *Config) { sent <- *c }
	t.Cleanup(func() { onConfigSaved = nil })
	h.acctRevoked("tok", h.effHub(), "")
	app.AcctEmail, app.AcctToken, app.AcctKey = "", "", ""
	select {
	case c := <-sent:
		if !reflect.DeepEqual(c, app) {
			t.Fatalf("sinkron langsung: %+v", c)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("tidak disinkronkan setelah akunnya dicabut")
	}
	if c, err := h.syncConfig(); err != nil || !reflect.DeepEqual(c, app) {
		t.Fatalf("sinkron berkala: %+v, %v", c, err)
	}
	os.WriteFile(configPath(), []byte(`{"id":"1112`), 0o600) // sedang ditulis aplikasi
	if c, err := h.syncConfig(); err == nil {
		t.Fatalf("config.json yang rusak disinkronkan: %+v", c)
	}
	h.headless = false // aplikasi: pengaturan di memorinya yang berlaku
	if c, err := h.syncConfig(); err != nil || c.Password != "pw-lama" {
		t.Fatalf("aplikasi: %+v, %v", c, err)
	}
}

// hostWS melayani satu koneksi /ws/host di hub palsu: menunggu pendaftaran, menjawab dengan say, lalu diam sampai putus.
func hostWS(w http.ResponseWriter, r *http.Request, say ...Msg) {
	c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer c.Close()
	var reg Msg
	if c.ReadJSON(&reg) != nil {
		return
	}
	for _, m := range say {
		c.WriteJSON(m)
	}
	for {
		if _, _, err := c.ReadMessage(); err != nil {
			return
		}
	}
}

// Kabar hub saja sudah cukup: akunnya hilang walau /api/account/me masih menjawab token itu berlaku.
func TestHostObeysRevokeSignal(t *testing.T) {
	for _, mode := range []string{"app", "host"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("APPDATA", t.TempDir())
			srv := newFakeHub(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/ws/host" {
					hostWS(w, r, Msg{T: "registered", ID: testHostID}, Msg{T: acctRevoked})
					return
				}
				hubSays(200, `{}`)(w, r)
			})
			h := revokeWinHost(t, &Config{ID: testHostID, Password: "rahasia1", Key: strings.Repeat("k", 32), Hub: srv.URL,
				AcctEmail: acctMail, AcctToken: "tok", AcctKey: "kunci"}, mode)
			h.cfg.save()
			runHubLoopFor(t, h)
			waitFor(t, "akun terhapus", func() bool { return h.acct().get() == acctSess{} })
			waitFor(t, "akun terhapus dari config.json", func() bool { _, c, err := readConfig(); return err == nil && c.AcctToken == "" && c.AcctKey == "" })
		})
	}
}

// Keluar di PC ini selagi sambungan ke hub bawaan masih dibuat: aplikasi tidak boleh tertinggal terdaftar di hub itu.
func TestAppLeavesDefaultHubWhenSignedOutWhileDialing(t *testing.T) {
	t.Setenv("APPDATA", t.TempDir())
	told, left := make(chan struct{}), make(chan struct{}, 10)
	var h *Host
	signOut := sync.OnceFunc(func() { h.acct().set(acctSess{}); close(told) })
	srv := newFakeHub(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ws/host" {
			hubSays(200, `{}`)(w, r)
			return
		}
		go signOut()
		select {
		case <-told:
		case <-time.After(10 * time.Second): // tes sudah gagal: jangan menahan penutupan hub uji
			return
		}
		hostWS(w, r, Msg{T: "registered", ID: testHostID})
		left <- struct{}{}
	})
	setDefaultHub(t, srv.URL)
	h = revokeWinHost(t, &Config{ID: testHostID, Password: "rahasia1", Key: strings.Repeat("k", 32), AcctEmail: acctMail,
		AcctToken: "tok", AcctKey: "kunci"}, "app")
	h.cfg.save()
	runHubLoopFor(t, h)
	select {
	case <-left:
	case <-time.After(5 * time.Second):
		t.Fatalf("aplikasi tanpa akun tetap terdaftar di hub bawaan (effHub %q)", h.effHub())
	}
	waitFor(t, "tanpa hub", func() bool { return h.hubWS.Load() == nil && h.effHub() == "" })
}

// Hub lama tidak mengabari apa pun: token yang dicabut hanya ketahuan dari pemeriksaan host sendiri saat tersambung ulang.
// Sesi terminal yang masuk dengan kunci akun ikut diputus.
func TestHostChecksTokenWithOldHub(t *testing.T) {
	t.Setenv("APPDATA", t.TempDir())
	var revoked atomic.Bool
	conns := make(chan *websocket.Conn, 10)
	srv := newFakeHub(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/ws/host":
			c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer c.Close()
			c.WriteJSON(Msg{T: "registered", ID: testHostID})
			conns <- c
			for {
				if _, _, err := c.ReadMessage(); err != nil {
					return
				}
			}
		case r.URL.Path == "/api/account/me" && revoked.Load():
			hubSays(401, `{"error":"x"}`)(w, r)
		default:
			hubSays(200, `{}`)(w, r)
		}
	})
	h := revokeWinHost(t, &Config{ID: testHostID, Password: "rahasia1", Key: strings.Repeat("k", 32), Hub: srv.URL,
		AcctEmail: acctMail, AcctToken: "tok", AcctKey: "kunci"}, "host")
	h.cfg.save()
	runHubLoopFor(t, h)
	first := <-conns
	// pemeriksaan pertama (watch) dan pemeriksaan saat terdaftar sudah lewat sebelum tokennya dicabut
	checks := 0
	waitFor(t, "pemeriksaan token saat terdaftar", func() bool {
		for _, q := range srv.take() {
			if q.path == "/api/account/me" {
				checks++
			}
		}
		return checks >= 2 && h.hubWS.Load() != nil
	})
	openSession(t, h, "terminal-akun", "term", newSessCred("acct", "kunci"))
	openSession(t, h, "terminal-password", "term", newSessCred("pw", ""))
	revoked.Store(true)
	first.Close()
	waitFor(t, "akun terhapus", func() bool { return h.acct().get() == acctSess{} })
	waitFor(t, "terminal akun diputus", func() bool { return h.session("terminal-akun") == nil })
	if h.session("terminal-password") == nil {
		t.Fatal("terminal lewat password PC ikut diputus")
	}
	waitFor(t, "akun terhapus dari config.json", func() bool { _, c, err := readConfig(); return err == nil && c.AcctToken == "" && c.AcctKey == "" })
}

// PC yang membuat password baru dikabari hub bahwa token lamanya dicabut sebelum token barunya sampai; aplikasinya tidak
// boleh terlihat keluar dari akun. Logikanya diuji di TestRevokeDuringOwnPasswordChange; di sini sambungannya di Host.
func TestAppKeepsAccountDuringOwnPasswordChange(t *testing.T) {
	t.Setenv("APPDATA", t.TempDir())
	var h *Host
	dropped := make(chan struct{})
	srv := newFakeHub(t, func(w http.ResponseWriter, r *http.Request) {
		go func() { h.acctRevoked("tok-lama", h.effHub(), ""); close(dropped) }()
		select {
		case <-dropped:
			t.Error("kabar hub tidak menunggu token baru")
		case <-time.After(200 * time.Millisecond):
		}
		hubSays(200, `{"email":"`+acctMail+`","token":"tok-baru"}`)(w, r)
	})
	h = revokeWinHost(t, &Config{ID: testHostID, Password: "rahasia1", Key: strings.Repeat("k", 32), Hub: srv.URL,
		AcctEmail: acctMail, AcctToken: "tok-lama", AcctKey: "kunci-lama"}, "app")
	body, _ := json.Marshal(map[string]string{"action": "password", "password": acctPwOld, "new": acctPwNew})
	w := httptest.NewRecorder()
	h.serveAccount(w, httptest.NewRequest("POST", "/api/local/account", strings.NewReader(string(body))))
	<-dropped
	_, newKey := acctSecrets(acctMail, acctPwNew)
	if s := h.acct().get(); w.Code != 200 || s != (acctSess{acctMail, "tok-baru", newKey}) {
		t.Fatalf("%d %s, akun %+v", w.Code, w.Body, s)
	}
}

// Kunci identitas yang didaftarkan host ini ke hub cocok dengan yang dibuktikannya saat dihubungi lewat akun (KAM-03);
// kalau tidak, semua sambungan akun ke PC ini ditolak pengendali.
func TestHostRegistersItsIdentity(t *testing.T) {
	srv, hub, _ := revokeHub(t)
	tok, _ := hub.accts.register(acctMail, strings.Repeat("a", 64))
	h := revokeWinHost(t, &Config{ID: testHostID, Password: "rahasia1", Key: strings.Repeat("k", 32), Hub: srv.URL, AcctEmail: acctMail,
		AcctToken: tok, AcctKey: "kunci"}, "app")
	runHubLoopFor(t, h)
	waitFor(t, "host terdaftar di akun", func() bool { return hub.accts.owns(acctMail, testHostID) })
	want := hostPub(h.authConf().IDKey)
	waitFor(t, "kunci identitas host di hub", func() bool { return hub.accts.devices(acctMail)[0].Pub == want })
}

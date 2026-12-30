//go:build windows

package host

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

	"fargrip/internal/account"
	"fargrip/internal/common"
	"fargrip/internal/config"
	"fargrip/internal/input"
	"fargrip/internal/media"
	"fargrip/internal/proto"
	"fargrip/internal/testkit"
	"fargrip/internal/winapi"

	"github.com/gorilla/websocket"
	"github.com/pion/webrtc/v4"
	"golang.org/x/sys/windows"
)

// runHubLoopFor menjalankan h.runHubLoop selama tes ini; sesudahnya loop itu diam tanpa hub, dan tidak lagi mengikuti config.json
// (watchApp jalan terus, dan berkas itu milik tes berikutnya).
func runHubLoopFor(t *testing.T, h *Host) {
	go h.runHubLoop()
	t.Cleanup(func() {
		h.Mu.Lock()
		h.Cfg.Hub, h.Cfg.AcctToken, h.Cfg.StayHub = "", "", false
		h.Disk = config.ConfigDisk{}
		h.Mu.Unlock()
		h.hubReconnect()
	})
}

// openSession membuka sesi (action "" = layar, "term" = terminal) seperti untuk pemanggil yang lolos verifikasi.
func openSession(t *testing.T, h *Host, sid, action string, cred proto.SessCred) {
	t.Helper()
	if _, err := net.Interfaces(); err != nil {
		t.Skipf("sesi WebRTC tidak bisa dibuat, adapter jaringan tidak terbaca di sini: %v", err)
	}
	h.afterAuth(h.HubWS.Load(), proto.Msg{T: "connect", SID: sid, Action: action, Mode: cred.Mode, Name: "UJI", Cred: cred}, make([]byte, 32))
	if sessionOf(h, sid) == nil {
		t.Fatalf("%s tidak terbuka", sid)
	}
	t.Cleanup(func() {
		if s := sessionOf(h, sid); s != nil {
			s.Close("tes selesai", false)
		}
	})
}

func sessionOf(h *Host, sid string) *Session {
	h.Mu.Lock()
	defer h.Mu.Unlock()
	return h.Sessions[sid]
}

func setDefaultHub(t *testing.T, u string) {
	old := common.DefaultHub
	common.DefaultHub = u
	t.Cleanup(func() { common.DefaultHub = old })
}

// Host SYSTEM (akses tanpa pengawasan) lawan hub sungguhan: begitu password akun diganti di PC lain, kunci akunnya hilang
// dari memori dan host.json, sesi yang masuk dengan kunci itu diputus, dan sambungan dengan kunci lama ditolak.
func TestSystemHostDropsRevokedAccount(t *testing.T) {
	if !winapi.IsElevated() {
		t.Skip("host.json hanya bisa dibuka SYSTEM dan Administrators")
	}
	pf, err := os.MkdirTemp("", "bd-sys")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(pf) })
	t.Setenv("ProgramFiles", pf)
	os.MkdirAll(config.InstallDir(), 0o755)
	config.SystemMode, config.ConfigPathOverride = true, config.HostJSONPath()
	t.Cleanup(func() { config.SystemMode, config.ConfigPathOverride = false, "" })

	srv, hub, _ := revokeHub(t)
	setDefaultHub(t, srv.URL) // host.json tanpa alamat hub: memakai hub bawaan
	auth, key := proto.AcctSecrets(testkit.AcctMail, testkit.AcctPwOld)
	newAuth, _ := proto.AcctSecrets(testkit.AcctMail, testkit.AcctPwNew)
	mine, _ := hub.Accts.Register(testkit.AcctMail, auth)
	tok, _, _ := hub.Accts.Login(testkit.AcctMail, auth)
	saved := config.SyncedConfig{ID: testkit.HostIDForTest, Password: "rahasia1", Key: strings.Repeat("k", 32), AcctEmail: testkit.AcctMail, AcctToken: tok,
		AcctKey: key, WakeKeys: testkit.WolKey, Unattended: true, Verify: "acct", Owner: "S-1-5-21-1-2-3-1001"}
	if err := writeHostJSON(saved); err != nil {
		t.Fatal(err)
	}
	if _, err := config.ReadHostJSON(); err != nil {
		t.Fatalf("host.json: %v", err)
	}

	cfg, owner, err := config.WaitHostJSON() // seperti StartHost
	if err != nil {
		t.Fatal(err)
	}
	h := revokeWinHost(t, cfg, "host")
	h.owner = owner
	fakeConsole(t, nil)(config.ConsoleUser{SID: saved.Owner}) // pemiliknya sedang masuk ke Windows, aplikasinya tertutup
	if h.media, err = media.NewAgentMedia(); err != nil {
		t.Fatal(err)
	}
	runHubLoopFor(t, h)
	try := func(mode, secret string) string { return goClient(t, testkit.WsBase(srv.URL), mode, secret) }
	testkit.WaitFor(t, "sambungan dengan kunci yang masih berlaku", func() bool { return try("acct", key) == "ok" })

	// satu sesi lewat akun, satu lewat password PC
	openSession(t, h, "sesi-akun", "", proto.NewSessCred("acct", key))
	openSession(t, h, "sesi-password", "", proto.NewSessCred("pw", ""))
	// program lain sedang membuka host.json tanpa mengizinkannya diganti
	lock, err := windows.CreateFile(winapi.Utf16(config.HostJSONPath()), windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if c, out := hubPost(t, srv.URL, "password", mine, map[string]string{"password": auth, "new": newAuth}); c != 200 {
		t.Fatalf("ganti password: %d %v", c, out)
	}
	testkit.WaitFor(t, "kunci lama ditolak", func() bool { return try("acct", key) == "acct-none" })
	if r := try("pw", "rahasia1"); r != "ok" { // tanpa akun pun host SYSTEM tetap terdaftar di hub bawaan
		t.Fatalf("password PC setelah akunnya dicabut: %q", r)
	}
	testkit.WaitFor(t, "sesi akun diputus", func() bool { return h.SessionCount() == 1 })
	if sessionOf(h, "sesi-password") == nil {
		t.Fatal("sesi lewat password PC ikut diputus")
	}
	if s, err := config.ReadHostJSON(); err != nil || *s != saved {
		t.Fatalf("host.json yang sedang dipakai program lain: %+v, %v", s, err)
	}
	windows.CloseHandle(lock)
	testkit.WaitFor(t, "akun terhapus dari host.json", func() bool { s, err := config.ReadHostJSON(); return err == nil && s.AcctToken == "" })
	saved.AcctEmail, saved.AcctToken, saved.AcctKey, saved.WakeKeys, saved.StayHub = "", "", "", "", true
	if s, err := config.ReadHostJSON(); err != nil || *s != saved || len(h.wolConf("").Ring) != 0 {
		t.Fatalf("host.json setelah akunnya dicabut: %+v, %v, %d kunci bangun di memori", s, err, len(h.wolConf("").Ring))
	}
	if cfg, _, err := config.WaitHostJSON(); err != nil || cfg.ActiveHub(common.DefaultHub) != srv.URL { // host SYSTEM dimulai ulang
		t.Fatalf("host SYSTEM yang dimulai ulang: %+v, %v", cfg, err)
	}

	// kunci dicabut selagi sesinya sedang dibuat
	pc, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	late := &Session{H: h, Sid: "sesi-telat", Sig: h.HubWS.Load(), Pc: pc, Cred: proto.NewSessCred("acct", key), Input: input.NewInput(nil, nil)}
	if h.AddSession(late) || h.SessionCount() != 1 {
		t.Fatal("sesi yang dibuat dengan kunci yang baru dicabut tetap jalan")
	}

	// aplikasi pemilik sudah menyinkronkan akun yang baru: kabar untuk token lama tidak menghapusnya
	saved.AcctEmail, saved.AcctToken, saved.AcctKey = testkit.AcctMail, "tok-baru", "kunci-baru"
	if err := writeHostJSON(saved); err != nil {
		t.Fatal(err)
	}
	if err := config.DropHostJSONAcct(tok); err != nil {
		t.Fatal(err)
	}
	if s, err := config.ReadHostJSON(); err != nil || *s != saved {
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
			h := revokeWinHost(t, &config.Config{ID: testkit.HostIDForTest, Password: "rahasia1", Key: strings.Repeat("k", 32), AcctEmail: testkit.AcctMail,
				AcctToken: "tok", AcctKey: "kunci", WakeKeys: testkit.WolKey}, mode)
			saveConfig(h.Cfg)
			h.acctRevoked("tok-lain", h.effHub(), "")
			if c := config.LoadConfig(); c.AcctToken != "tok" || c.AcctKey != "kunci" {
				t.Fatalf("kabar untuk token lain: %+v", c)
			}
			h.acctRevoked("tok", h.effHub(), "")
			want := config.Config{ID: testkit.HostIDForTest, Password: "rahasia1", Key: strings.Repeat("k", 32), StayHub: true}
			if !reflect.DeepEqual(*h.Cfg, want) || h.effHub() != srv.URL {
				t.Fatalf("setelah akunnya dicabut: memori %+v, hub %q", h.Cfg, h.effHub())
			}
			testkit.WaitFor(t, "akun terhapus dari config.json", func() bool { _, c, err := account.ReadConfig(); return err == nil && reflect.DeepEqual(c, want) })
			runHubLoopFor(t, h)
			testkit.WaitFor(t, "permintaan sambung ulang selesai dilayani", func() bool { return !h.hubNow.Load() })
			testkit.WaitFor(t, "sambungan dengan password PC", func() bool { return goClient(t, testkit.WsBase(srv.URL), "pw", "rahasia1") == "ok" })
			for _, next := range []string{"app", "host"} { // config.json yang sama, dimulai ulang
				if u := revokeWinHost(t, config.LoadConfig(), next).effHub(); u != srv.URL {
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
	h := revokeWinHost(t, &config.Config{ID: testkit.HostIDForTest, Password: "rahasia1", Key: strings.Repeat("k", 32), AcctEmail: testkit.AcctMail,
		AcctToken: "tok-lama", AcctKey: "kunci-lama", WakeKeys: testkit.WolKey}, "host")
	app := *h.Cfg
	app.Password, app.AcctToken, app.AcctKey, app.WakeKeys = "rahasia2", "tok-baru", "kunci-baru", testkit.WolKeyAlien
	saveConfig(&app)
	h.acctRevoked("tok-lama", h.effHub(), "")
	testkit.WaitFor(t, "akun baru dipakai", func() bool {
		return h.acct().Get() == proto.AcctSess{Email: testkit.AcctMail, Token: "tok-baru", Key: "kunci-baru"}
	})
	if c := config.LoadConfig(); !reflect.DeepEqual(*c, app) {
		t.Fatalf("config.json tertimpa: %+v", c)
	}
	if r := h.wolConf("").Ring; len(r) != 1 || r[0].Kid != wolAlien[0].Kid {
		t.Fatalf("bukan kunci bangun dari config.json yang dipakai: %d kunci", len(r))
	}
}

// Setelah akunnya dicabut, "FarGrip.exe host" menyinkronkan isi config.json ke layanan, bukan pengaturan di memorinya
// dari saat ia dimulai: password PC yang sudah diganti di aplikasi tidak boleh hidup lagi di host SYSTEM.
func TestHeadlessHostSyncsFileNotMemory(t *testing.T) {
	t.Setenv("APPDATA", t.TempDir())
	h := revokeWinHost(t, &config.Config{ID: testkit.HostIDForTest, Password: "pw-lama", Key: strings.Repeat("k", 32), Hub: "https://hub.contoh.id",
		AcctEmail: testkit.AcctMail, AcctToken: "tok", AcctKey: "kunci"}, "host")
	app := *h.Cfg
	app.Password, app.Verify = "pw-baru", "pw+ask"
	saveConfig(&app)
	sent := make(chan config.Config, 1) // sinkron langsung setelah berkasnya dibersihkan
	config.OnConfigSaved = func(c *config.Config) { sent <- *c }
	t.Cleanup(func() { config.OnConfigSaved = nil })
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
	os.WriteFile(config.ConfigPath(), []byte(`{"id":"1112`), 0o600) // sedang ditulis aplikasi
	if c, err := h.syncConfig(); err == nil {
		t.Fatalf("config.json yang rusak disinkronkan: %+v", c)
	}
	h.Headless = false // aplikasi: pengaturan di memorinya yang berlaku
	if c, err := h.syncConfig(); err != nil || c.Password != "pw-lama" {
		t.Fatalf("aplikasi: %+v, %v", c, err)
	}
}

// hostWS melayani satu koneksi /ws/host di hub palsu: menunggu pendaftaran, menjawab dengan say, lalu diam sampai putus.
func hostWS(w http.ResponseWriter, r *http.Request, say ...proto.Msg) {
	c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer c.Close()
	var reg proto.Msg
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
			srv := testkit.NewFakeHub(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/ws/host" {
					hostWS(w, r, proto.Msg{T: "registered", ID: testkit.HostIDForTest}, proto.Msg{T: proto.AcctRevoked})
					return
				}
				testkit.HubSays(200, `{}`)(w, r)
			})
			h := revokeWinHost(t, &config.Config{ID: testkit.HostIDForTest, Password: "rahasia1", Key: strings.Repeat("k", 32), Hub: srv.URL,
				AcctEmail: testkit.AcctMail, AcctToken: "tok", AcctKey: "kunci"}, mode)
			saveConfig(h.Cfg)
			runHubLoopFor(t, h)
			testkit.WaitFor(t, "akun terhapus", func() bool { return h.acct().Get() == proto.AcctSess{} })
			testkit.WaitFor(t, "akun terhapus dari config.json", func() bool {
				_, c, err := account.ReadConfig()
				return err == nil && c.AcctToken == "" && c.AcctKey == ""
			})
		})
	}
}

// Keluar di PC ini selagi sambungan ke hub bawaan masih dibuat: aplikasi tidak boleh tertinggal terdaftar di hub itu.
func TestAppLeavesDefaultHubWhenSignedOutWhileDialing(t *testing.T) {
	t.Setenv("APPDATA", t.TempDir())
	told, left := make(chan struct{}), make(chan struct{}, 10)
	var h *Host
	signOut := sync.OnceFunc(func() { h.acct().Set(proto.AcctSess{}); close(told) })
	srv := testkit.NewFakeHub(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ws/host" {
			testkit.HubSays(200, `{}`)(w, r)
			return
		}
		go signOut()
		select {
		case <-told:
		case <-time.After(10 * time.Second): // tes sudah gagal: jangan menahan penutupan hub uji
			return
		}
		hostWS(w, r, proto.Msg{T: "registered", ID: testkit.HostIDForTest})
		left <- struct{}{}
	})
	setDefaultHub(t, srv.URL)
	h = revokeWinHost(t, &config.Config{ID: testkit.HostIDForTest, Password: "rahasia1", Key: strings.Repeat("k", 32), AcctEmail: testkit.AcctMail,
		AcctToken: "tok", AcctKey: "kunci"}, "app")
	saveConfig(h.Cfg)
	runHubLoopFor(t, h)
	select {
	case <-left:
	case <-time.After(5 * time.Second):
		t.Fatalf("aplikasi tanpa akun tetap terdaftar di hub bawaan (effHub %q)", h.effHub())
	}
	testkit.WaitFor(t, "tanpa hub", func() bool { return h.HubWS.Load() == nil && h.effHub() == "" })
}

// Hub lama tidak mengabari apa pun: token yang dicabut hanya ketahuan dari pemeriksaan host sendiri saat tersambung ulang.
// Sesi terminal yang masuk dengan kunci akun ikut diputus.
func TestHostChecksTokenWithOldHub(t *testing.T) {
	t.Setenv("APPDATA", t.TempDir())
	var revoked atomic.Bool
	conns := make(chan *websocket.Conn, 10)
	srv := testkit.NewFakeHub(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/ws/host":
			c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer c.Close()
			c.WriteJSON(proto.Msg{T: "registered", ID: testkit.HostIDForTest})
			conns <- c
			for {
				if _, _, err := c.ReadMessage(); err != nil {
					return
				}
			}
		case r.URL.Path == "/api/account/me" && revoked.Load():
			testkit.HubSays(401, `{"error":"x"}`)(w, r)
		default:
			testkit.HubSays(200, `{}`)(w, r)
		}
	})
	h := revokeWinHost(t, &config.Config{ID: testkit.HostIDForTest, Password: "rahasia1", Key: strings.Repeat("k", 32), Hub: srv.URL,
		AcctEmail: testkit.AcctMail, AcctToken: "tok", AcctKey: "kunci"}, "host")
	saveConfig(h.Cfg)
	runHubLoopFor(t, h)
	first := <-conns
	// pemeriksaan pertama (watch) dan pemeriksaan saat terdaftar sudah lewat sebelum tokennya dicabut
	checks := 0
	testkit.WaitFor(t, "pemeriksaan token saat terdaftar", func() bool {
		for _, q := range srv.Take() {
			if q.Path == "/api/account/me" {
				checks++
			}
		}
		return checks >= 2 && h.HubWS.Load() != nil
	})
	openSession(t, h, "terminal-akun", "term", proto.NewSessCred("acct", "kunci"))
	openSession(t, h, "terminal-password", "term", proto.NewSessCred("pw", ""))
	revoked.Store(true)
	first.Close()
	testkit.WaitFor(t, "akun terhapus", func() bool { return h.acct().Get() == proto.AcctSess{} })
	testkit.WaitFor(t, "terminal akun diputus", func() bool { return sessionOf(h, "terminal-akun") == nil })
	if sessionOf(h, "terminal-password") == nil {
		t.Fatal("terminal lewat password PC ikut diputus")
	}
	testkit.WaitFor(t, "akun terhapus dari config.json", func() bool {
		_, c, err := account.ReadConfig()
		return err == nil && c.AcctToken == "" && c.AcctKey == ""
	})
}

// PC yang membuat password baru dikabari hub bahwa token lamanya dicabut sebelum token barunya sampai; aplikasinya tidak
// boleh terlihat keluar dari akun. Logikanya diuji di TestRevokeDuringOwnPasswordChange; di sini sambungannya di Host.
func TestAppKeepsAccountDuringOwnPasswordChange(t *testing.T) {
	t.Setenv("APPDATA", t.TempDir())
	var h *Host
	dropped := make(chan struct{})
	srv := testkit.NewFakeHub(t, func(w http.ResponseWriter, r *http.Request) {
		go func() { h.acctRevoked("tok-lama", h.effHub(), ""); close(dropped) }()
		select {
		case <-dropped:
			t.Error("kabar hub tidak menunggu token baru")
		case <-time.After(200 * time.Millisecond):
		}
		testkit.HubSays(200, `{"email":"`+testkit.AcctMail+`","token":"tok-baru"}`)(w, r)
	})
	h = revokeWinHost(t, &config.Config{ID: testkit.HostIDForTest, Password: "rahasia1", Key: strings.Repeat("k", 32), Hub: srv.URL,
		AcctEmail: testkit.AcctMail, AcctToken: "tok-lama", AcctKey: "kunci-lama"}, "app")
	body, _ := json.Marshal(map[string]string{"action": "password", "password": testkit.AcctPwOld, "new": testkit.AcctPwNew})
	w := httptest.NewRecorder()
	h.serveAccount(w, httptest.NewRequest("POST", "/api/local/account", strings.NewReader(string(body))))
	<-dropped
	_, newKey := proto.AcctSecrets(testkit.AcctMail, testkit.AcctPwNew)
	if s := h.acct().Get(); w.Code != 200 || s != (proto.AcctSess{Email: testkit.AcctMail, Token: "tok-baru", Key: newKey}) {
		t.Fatalf("%d %s, akun %+v", w.Code, w.Body, s)
	}
}

// Kunci identitas yang didaftarkan host ini ke hub cocok dengan yang dibuktikannya saat dihubungi lewat akun (KAM-03);
// kalau tidak, semua sambungan akun ke PC ini ditolak pengendali.
func TestHostRegistersItsIdentity(t *testing.T) {
	srv, hub, _ := revokeHub(t)
	tok, _ := hub.Accts.Register(testkit.AcctMail, strings.Repeat("a", 64))
	h := revokeWinHost(t, &config.Config{ID: testkit.HostIDForTest, Password: "rahasia1", Key: strings.Repeat("k", 32), Hub: srv.URL, AcctEmail: testkit.AcctMail,
		AcctToken: tok, AcctKey: "kunci"}, "app")
	runHubLoopFor(t, h)
	testkit.WaitFor(t, "host terdaftar di akun", func() bool { return hub.Accts.Owns(testkit.AcctMail, testkit.HostIDForTest) })
	want := proto.HostPub(h.AuthConf().IDKey)
	testkit.WaitFor(t, "kunci identitas host di hub", func() bool { return hub.Accts.Devices(testkit.AcctMail)[0].Pub == want })
}

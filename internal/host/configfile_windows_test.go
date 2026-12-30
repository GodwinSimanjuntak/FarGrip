//go:build windows

package host

import (
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"fargrip/internal/agent"
	"fargrip/internal/common"
	"fargrip/internal/config"
	"fargrip/internal/input"
	"fargrip/internal/power"
	"fargrip/internal/privacy"
	"fargrip/internal/proto"
	"fargrip/internal/testkit"

	"github.com/pion/webrtc/v4"
)

// Yang disimpan aplikasi tidak dibatalkan "FarGrip.exe host" yang sudah jalan saat host itu membuang pesan keluar yang sudah
// sampai (editLeft) dan mengganti password sesudah sesi terakhir (Session.Close); host itu lalu memakainya juga.
func TestHeadlessHostKeepsAppSettings(t *testing.T) {
	testkit.StayDir(t)
	defer privacy.PrivNoGuard.Store(privacy.PrivNoGuard.Load())
	left := proto.NewLeft("https://hub.contoh.id", "tok-lalu", 5)
	saveConfig(&config.Config{ID: testkit.HostIDForTest, Password: "pw-awal", Key: strings.Repeat("k", 32), RotatePw: true, AcctLeft: []proto.AcctLeft{left}})
	app, host := cfgHost(t, "app"), cfgHost(t, "host")

	app.acct().Set(proto.AcctSess{Email: testkit.AcctMail, Token: "tok", Key: "kunci"})
	r := httptest.NewRequest("POST", "/api/local/settings", strings.NewReader(`{"verify":"acct","allowFiles":false,"closeQuit":true}`))
	if msg := app.applySettings(r); msg != "" {
		t.Fatal(msg)
	}
	app.Mu.Lock()
	app.Cfg.Password = "pw-aplikasi" // "/api/local/newpass"
	app.saveCfg()
	want := *app.Cfg
	app.Mu.Unlock()

	sent := make(chan config.Config, 4)
	config.OnConfigSaved = func(c *config.Config) { sent <- *c }
	t.Cleanup(func() { config.OnConfigSaved = nil })
	check := func(when string) {
		t.Helper()
		if got := config.LoadConfig(); !reflect.DeepEqual(*got, want) || !reflect.DeepEqual(*host.Cfg, want) {
			t.Fatalf("%s: berkas %+v, memori %+v, harusnya %+v", when, *got, *host.Cfg, want)
		}
		if s := <-sent; !reflect.DeepEqual(s, want) {
			t.Fatalf("%s: disinkronkan %+v", when, s)
		}
	}
	pc, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	s := &Session{H: host, Sid: "sesi-terakhir", Pc: pc, Input: input.NewInput(nil, nil)}
	host.AddSession(s)
	s.Close("selesai", false)
	if a := host.AuthConf(); a.AcctKey != "kunci" || a.Verify != "acct" || !host.noFiles.Load() {
		t.Fatalf("host tanpa jendela memakai %+v", a)
	}
	if want.Password = host.Cfg.Password; want.Password == "pw-aplikasi" || want.Password == "pw-awal" {
		t.Fatalf("password tidak diganti: %q", want.Password)
	}
	check("password baru sesudah sesi")

	// aplikasi menyimpan lagi, supaya pesan keluarnya juga diuji dengan memori host yang lama
	app.Mu.Lock()
	app.Cfg.Password = "pw-aplikasi-2"
	app.saveCfg()
	want = *app.Cfg
	app.Mu.Unlock()
	<-sent
	host.editLeft(func(list []proto.AcctLeft) []proto.AcctLeft { return proto.DropLeft(list, left) })
	want.AcctLeft = nil
	check("pesan keluar sampai")
	if a := host.AuthConf(); a.Password != "pw-aplikasi-2" || a.AcctKey != "kunci" || a.Verify != "acct" || !host.noFiles.Load() {
		t.Fatalf("host tanpa jendela memakai %+v", a)
	}

	want.HoldScreen = true
	if msg := app.applySettings(httptest.NewRequest("POST", "/api/local/settings", strings.NewReader(`{"awayLock":false}`))); msg != "" {
		t.Fatal(msg)
	}
	t.Cleanup(func() { power.Awake.SetHold(false) })
	if got := config.LoadConfig(); !reflect.DeepEqual(*got, want) || app.Cfg.Password != want.Password {
		t.Fatalf("aplikasi menyimpan lagi: berkas %+v, memori %+v", *got, *app.Cfg)
	}
}

// config.json yang ditahan program lain tanpa berbagi (mis. antivirus): identitasnya tetap, dan perubahan disimpan begitu dilepas.
func TestHeadlessHostHeldConfig(t *testing.T) {
	fastConfig(t)
	testkit.StayDir(t)
	want := fullConfig()
	saveConfig(&want)
	release := testkit.MustHold(t, config.ConfigPath(), holdAlone)
	h := cfgHost(t, "app")
	if !reflect.DeepEqual(*h.Cfg, want) {
		release()
		t.Fatalf("selagi ditahan: %+v", h.Cfg)
	}
	h.saveSoon = make(chan struct{}, 1)
	h.Mu.Lock()
	h.Cfg.Password = "rahasia2"
	start := time.Now()
	h.saveCfg()
	took, pending := time.Since(start), h.Disk.Pending()
	h.Mu.Unlock()
	if !pending || len(h.saveSoon) != 1 || took > time.Second {
		t.Errorf("selagi berkasnya ditahan: tertunda %v, diteruskan %d, h.mu dipegang %v", pending, len(h.saveSoon), took)
	}
	if h.flushCfg() {
		t.Error("dianggap tersimpan selagi berkasnya ditahan")
	}
	release()
	h.finishEnds() // aplikasi keluar sebelum percobaan berikutnya
	want.Password = "rahasia2"
	if got := config.LoadConfig(); !reflect.DeepEqual(*got, want) || h.Disk.Pending() {
		t.Fatalf("sesudah keluar: %+v", got)
	}

	os.Remove(config.ConfigSide(config.ConfigBackup))
	release = testkit.MustHold(t, config.ConfigPath(), holdAlone)
	got := make(chan *config.Config, 1)
	go func() { got <- config.LoadConfig() }()
	select {
	case c := <-got:
		t.Errorf("tanpa cadangan, selagi ditahan: %+v", c)
		release()
		return
	case <-time.After(time.Second):
	}
	release()
	if c := <-got; !reflect.DeepEqual(*c, want) {
		t.Fatalf("sesudah dilepas: %+v", c)
	}
}

// Selama aplikasi dengan config.json yang sama jalan, host tanpa jendela melepas hub publik, dan kembali sesudah aplikasi itu berhenti.
func TestHeadlessHostLeavesHubToApp(t *testing.T) {
	testkit.StayDir(t)
	srv, _, _ := revokeHub(t)
	c := config.Config{ID: testkit.HostIDForTest, Password: "rahasia1", Key: strings.Repeat("k", 32), Hub: srv.URL}
	saveConfig(&c)
	h := revokeWinHost(t, &c, "host")
	runHubLoopFor(t, h)
	testkit.WaitFor(t, "terdaftar", func() bool { return h.HubWS.Load() != nil })
	if !config.HoldAppLock(5 * time.Second) {
		t.Fatal("kuncinya tidak bisa dipegang")
	}
	release := sync.OnceFunc(config.AppLock)
	t.Cleanup(release)
	testkit.WaitFor(t, "melepas hub", func() bool { return h.appHere.Load() && h.HubWS.Load() == nil })
	time.Sleep(500 * time.Millisecond)
	if h.HubWS.Load() != nil {
		t.Fatal("mendaftar lagi selagi aplikasinya jalan")
	}
	release()
	testkit.WaitFor(t, "mendaftar lagi", func() bool { return h.HubWS.Load() != nil })
}

// "FarGrip.exe host -hub X" selagi aplikasinya terbuka tanpa alamat hub: host itu menyerahkan hub ke aplikasi, jadi aplikasi harus
// mengambil alamat itu dari berkasnya dan mendaftar. Penolakan dari alamat yang bukan miliknya lagi diabaikan.
func TestAppTakesHubFromHeadlessHost(t *testing.T) {
	testkit.StayDir(t)
	srv, hub, _ := revokeHub(t)
	saveConfig(&config.Config{ID: testkit.HostIDForTest, Password: "rahasia1", Key: strings.Repeat("k", 32)})
	app, host := cfgHost(t, "app"), cfgHost(t, "host")
	runHubLoopFor(t, app)
	host.Mu.Lock()
	host.Cfg.SetHub(srv.URL, common.DefaultHub) // StartHost
	host.saveCfg()
	host.Mu.Unlock()
	var memo agent.SyncMemo
	app.syncOnce(&memo) // syncLoop
	testkit.WaitFor(t, "aplikasi terdaftar", func() bool { return app.HubWS.Load() != nil })

	tok, _ := hub.Accts.Register(testkit.AcctMail, strings.Repeat("a", 64))
	app.acct().Set(proto.AcctSess{Email: testkit.AcctMail, Token: tok, Key: "kunci"})
	app.acctRevoked(tok, wsHubURL("https://lama.contoh.id"), "")
	if app.acct().Get().Token != tok {
		t.Fatal("keluar dari akun karena penolakan hub yang lama")
	}
	app.acctRevoked(tok, wsHubURL(srv.URL), "")
	if app.acct().Get().Token != "" || app.Disk.Revoked != tok {
		t.Fatal("penolakan hub yang sekarang diabaikan")
	}
}

// Password, metode verifikasi, izin, hub, dan akun yang diganti di aplikasi dipakai "FarGrip.exe host" yang sedang jalan tanpa ia
// sendiri menyimpan apa pun; berkas yang sedang ditulis dilewati.
func TestHeadlessHostFollowsApp(t *testing.T) {
	testkit.StayDir(t)
	defer privacy.PrivNoGuard.Store(privacy.PrivNoGuard.Load())
	srv, hub, _ := revokeHub(t)
	saveConfig(&config.Config{ID: testkit.HostIDForTest, Password: "pw-lama", Key: strings.Repeat("k", 32)})
	app, host := cfgHost(t, "app"), cfgHost(t, "host")
	runHubLoopFor(t, host)
	r := httptest.NewRequest("POST", "/api/local/settings", strings.NewReader(`{"verify":"pw+ask","hub":"`+srv.URL+`"}`))
	if msg := app.applySettings(r); msg != "" {
		t.Fatal(msg)
	}
	app.Mu.Lock()
	app.Cfg.Password = "pw-baru" // "/api/local/newpass"
	app.saveCfg()
	app.Mu.Unlock()
	testkit.WaitFor(t, "password baru lewat hub yang baru", func() bool { return goClient(t, testkit.WsBase(srv.URL), "pw", "pw-baru") == "ok" })
	if r := goClient(t, testkit.WsBase(srv.URL), "pw", "pw-lama"); r == "ok" {
		t.Error("password lama masih diterima")
	}
	if a := host.AuthConf(); a.Verify != "pw+ask" || a.NoRemote {
		t.Errorf("host tanpa jendela memakai %+v", a)
	}

	tok, _ := hub.Accts.Register(testkit.AcctMail, strings.Repeat("a", 64))
	app.acct().Set(proto.AcctSess{Email: testkit.AcctMail, Token: tok, Key: "kunci"})
	if msg := app.applySettings(httptest.NewRequest("POST", "/api/local/settings", strings.NewReader(`{"allowRemote":false}`))); msg != "" {
		t.Fatal(msg)
	}
	testkit.WaitFor(t, "akun dan izin", func() bool { return host.acct().Get().Token == tok && host.AuthConf().NoRemote })
	testkit.WaitFor(t, "terdaftar dengan akunnya", func() bool { return hub.Accts.Owns(testkit.AcctMail, testkit.HostIDForTest) })

	whole, err := os.ReadFile(config.ConfigPath())
	if err != nil {
		t.Fatal(err)
	}
	want := *app.Cfg
	testkit.WaitFor(t, "berkas separuh", func() bool { return os.WriteFile(config.ConfigPath(), whole[:len(whole)/2], 0o600) == nil })
	if _, err := host.syncConfig(); err == nil {
		t.Error("berkas yang belum utuh dipakai")
	}
	host.Mu.Lock()
	defer host.Mu.Unlock()
	if !reflect.DeepEqual(*host.Cfg, want) {
		t.Errorf("sesudah berkas yang belum utuh: %+v, harusnya %+v", *host.Cfg, want)
	}
}

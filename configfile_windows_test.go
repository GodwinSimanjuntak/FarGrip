//go:build windows

package main

import (
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"
)

// cfgHost = Host yang membuka config.json seperti startHost. mode = "app" atau "host" (tanpa jendela).
func cfgHost(t *testing.T, mode string) *Host {
	t.Helper()
	c := loadConfig()
	if c == nil {
		t.Fatal("config.json tidak terbaca")
	}
	h := revokeWinHost(t, c, mode)
	h.disk, h.priv = openedConfig(c), newPrivOwners(winScreen{})
	h.rotatePw.Store(c.RotatePw)
	return h
}

// Yang disimpan aplikasi tidak dibatalkan "FarGrip.exe host" yang sudah jalan saat host itu membuang pesan keluar yang sudah
// sampai (editLeft) dan mengganti password sesudah sesi terakhir (Session.Close); host itu lalu memakainya juga.
func TestHeadlessHostKeepsAppSettings(t *testing.T) {
	stayDir(t)
	defer privNoGuard.Store(privNoGuard.Load())
	left := newLeft("https://hub.contoh.id", "tok-lalu", 5)
	(&Config{ID: testHostID, Password: "pw-awal", Key: strings.Repeat("k", 32), RotatePw: true, AcctLeft: []acctLeft{left}}).save()
	app, host := cfgHost(t, "app"), cfgHost(t, "host")

	app.acct().set(acctSess{acctMail, "tok", "kunci"})
	r := httptest.NewRequest("POST", "/api/local/settings", strings.NewReader(`{"verify":"acct","allowFiles":false,"closeQuit":true}`))
	if msg := app.applySettings(r); msg != "" {
		t.Fatal(msg)
	}
	app.mu.Lock()
	app.cfg.Password = "pw-aplikasi" // "/api/local/newpass"
	app.saveCfg()
	want := *app.cfg
	app.mu.Unlock()

	sent := make(chan Config, 4)
	onConfigSaved = func(c *Config) { sent <- *c }
	t.Cleanup(func() { onConfigSaved = nil })
	check := func(when string) {
		t.Helper()
		if got := loadConfig(); !reflect.DeepEqual(*got, want) || !reflect.DeepEqual(*host.cfg, want) {
			t.Fatalf("%s: berkas %+v, memori %+v, harusnya %+v", when, *got, *host.cfg, want)
		}
		if s := <-sent; !reflect.DeepEqual(s, want) {
			t.Fatalf("%s: disinkronkan %+v", when, s)
		}
	}
	pc, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	s := &Session{h: host, sid: "sesi-terakhir", pc: pc, input: NewInput(nil, nil)}
	host.addSession(s)
	s.Close("selesai", false)
	if a := host.authConf(); a.AcctKey != "kunci" || a.Verify != "acct" || !host.noFiles.Load() {
		t.Fatalf("host tanpa jendela memakai %+v", a)
	}
	if want.Password = host.cfg.Password; want.Password == "pw-aplikasi" || want.Password == "pw-awal" {
		t.Fatalf("password tidak diganti: %q", want.Password)
	}
	check("password baru sesudah sesi")

	// aplikasi menyimpan lagi, supaya pesan keluarnya juga diuji dengan memori host yang lama
	app.mu.Lock()
	app.cfg.Password = "pw-aplikasi-2"
	app.saveCfg()
	want = *app.cfg
	app.mu.Unlock()
	<-sent
	host.editLeft(func(list []acctLeft) []acctLeft { return dropLeft(list, left) })
	want.AcctLeft = nil
	check("pesan keluar sampai")
	if a := host.authConf(); a.Password != "pw-aplikasi-2" || a.AcctKey != "kunci" || a.Verify != "acct" || !host.noFiles.Load() {
		t.Fatalf("host tanpa jendela memakai %+v", a)
	}

	want.HoldScreen = true
	if msg := app.applySettings(httptest.NewRequest("POST", "/api/local/settings", strings.NewReader(`{"awayLock":false}`))); msg != "" {
		t.Fatal(msg)
	}
	t.Cleanup(func() { awake.setHold(false) })
	if got := loadConfig(); !reflect.DeepEqual(*got, want) || app.cfg.Password != want.Password {
		t.Fatalf("aplikasi menyimpan lagi: berkas %+v, memori %+v", *got, *app.cfg)
	}
}

// config.json yang ditahan program lain tanpa berbagi (mis. antivirus): identitasnya tetap, dan perubahan disimpan begitu dilepas.
func TestHeadlessHostHeldConfig(t *testing.T) {
	fastConfig(t)
	stayDir(t)
	want := fullConfig()
	want.save()
	release := mustHold(t, configPath(), holdAlone)
	h := cfgHost(t, "app")
	if !reflect.DeepEqual(*h.cfg, want) {
		release()
		t.Fatalf("selagi ditahan: %+v", h.cfg)
	}
	h.saveSoon = make(chan struct{}, 1)
	h.mu.Lock()
	h.cfg.Password = "rahasia2"
	start := time.Now()
	h.saveCfg()
	took, pending := time.Since(start), h.disk.pending()
	h.mu.Unlock()
	if !pending || len(h.saveSoon) != 1 || took > time.Second {
		t.Errorf("selagi berkasnya ditahan: tertunda %v, diteruskan %d, h.mu dipegang %v", pending, len(h.saveSoon), took)
	}
	if h.flushCfg() {
		t.Error("dianggap tersimpan selagi berkasnya ditahan")
	}
	release()
	h.finishEnds() // aplikasi keluar sebelum percobaan berikutnya
	want.Password = "rahasia2"
	if got := loadConfig(); !reflect.DeepEqual(*got, want) || h.disk.pending() {
		t.Fatalf("sesudah keluar: %+v", got)
	}

	os.Remove(configSide(configBackup))
	release = mustHold(t, configPath(), holdAlone)
	got := make(chan *Config, 1)
	go func() { got <- loadConfig() }()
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
	stayDir(t)
	srv, _, _ := revokeHub(t)
	c := Config{ID: testHostID, Password: "rahasia1", Key: strings.Repeat("k", 32), Hub: srv.URL}
	c.save()
	h := revokeWinHost(t, &c, "host")
	runHubLoopFor(t, h)
	waitFor(t, "terdaftar", func() bool { return h.hubWS.Load() != nil })
	if !holdAppLock(5 * time.Second) {
		t.Fatal("kuncinya tidak bisa dipegang")
	}
	release := sync.OnceFunc(appLock)
	t.Cleanup(release)
	waitFor(t, "melepas hub", func() bool { return h.appHere.Load() && h.hubWS.Load() == nil })
	time.Sleep(500 * time.Millisecond)
	if h.hubWS.Load() != nil {
		t.Fatal("mendaftar lagi selagi aplikasinya jalan")
	}
	release()
	waitFor(t, "mendaftar lagi", func() bool { return h.hubWS.Load() != nil })
}

// "FarGrip.exe host -hub X" selagi aplikasinya terbuka tanpa alamat hub: host itu menyerahkan hub ke aplikasi, jadi aplikasi harus
// mengambil alamat itu dari berkasnya dan mendaftar. Penolakan dari alamat yang bukan miliknya lagi diabaikan.
func TestAppTakesHubFromHeadlessHost(t *testing.T) {
	stayDir(t)
	srv, hub, _ := revokeHub(t)
	(&Config{ID: testHostID, Password: "rahasia1", Key: strings.Repeat("k", 32)}).save()
	app, host := cfgHost(t, "app"), cfgHost(t, "host")
	runHubLoopFor(t, app)
	host.mu.Lock()
	host.cfg.setHub(srv.URL, defaultHub) // startHost
	host.saveCfg()
	host.mu.Unlock()
	var memo syncMemo
	app.syncOnce(&memo) // syncLoop
	waitFor(t, "aplikasi terdaftar", func() bool { return app.hubWS.Load() != nil })

	tok, _ := hub.accts.register(acctMail, strings.Repeat("a", 64))
	app.acct().set(acctSess{acctMail, tok, "kunci"})
	app.acctRevoked(tok, wsHubURL("https://lama.contoh.id"), "")
	if app.acct().get().Token != tok {
		t.Fatal("keluar dari akun karena penolakan hub yang lama")
	}
	app.acctRevoked(tok, wsHubURL(srv.URL), "")
	if app.acct().get().Token != "" || app.disk.revoked != tok {
		t.Fatal("penolakan hub yang sekarang diabaikan")
	}
}

// Password, metode verifikasi, izin, hub, dan akun yang diganti di aplikasi dipakai "FarGrip.exe host" yang sedang jalan tanpa ia
// sendiri menyimpan apa pun; berkas yang sedang ditulis dilewati.
func TestHeadlessHostFollowsApp(t *testing.T) {
	stayDir(t)
	defer privNoGuard.Store(privNoGuard.Load())
	srv, hub, _ := revokeHub(t)
	(&Config{ID: testHostID, Password: "pw-lama", Key: strings.Repeat("k", 32)}).save()
	app, host := cfgHost(t, "app"), cfgHost(t, "host")
	runHubLoopFor(t, host)
	r := httptest.NewRequest("POST", "/api/local/settings", strings.NewReader(`{"verify":"pw+ask","hub":"`+srv.URL+`"}`))
	if msg := app.applySettings(r); msg != "" {
		t.Fatal(msg)
	}
	app.mu.Lock()
	app.cfg.Password = "pw-baru" // "/api/local/newpass"
	app.saveCfg()
	app.mu.Unlock()
	waitFor(t, "password baru lewat hub yang baru", func() bool { return goClient(t, wsBase(srv.URL), "pw", "pw-baru") == "ok" })
	if r := goClient(t, wsBase(srv.URL), "pw", "pw-lama"); r == "ok" {
		t.Error("password lama masih diterima")
	}
	if a := host.authConf(); a.Verify != "pw+ask" || a.NoRemote {
		t.Errorf("host tanpa jendela memakai %+v", a)
	}

	tok, _ := hub.accts.register(acctMail, strings.Repeat("a", 64))
	app.acct().set(acctSess{acctMail, tok, "kunci"})
	if msg := app.applySettings(httptest.NewRequest("POST", "/api/local/settings", strings.NewReader(`{"allowRemote":false}`))); msg != "" {
		t.Fatal(msg)
	}
	waitFor(t, "akun dan izin", func() bool { return host.acct().get().Token == tok && host.authConf().NoRemote })
	waitFor(t, "terdaftar dengan akunnya", func() bool { return hub.accts.owns(acctMail, testHostID) })

	whole, err := os.ReadFile(configPath())
	if err != nil {
		t.Fatal(err)
	}
	want := *app.cfg
	waitFor(t, "berkas separuh", func() bool { return os.WriteFile(configPath(), whole[:len(whole)/2], 0o600) == nil })
	if _, err := host.syncConfig(); err == nil {
		t.Error("berkas yang belum utuh dipakai")
	}
	host.mu.Lock()
	defer host.mu.Unlock()
	if !reflect.DeepEqual(*host.cfg, want) {
		t.Errorf("sesudah berkas yang belum utuh: %+v, harusnya %+v", *host.cfg, want)
	}
}

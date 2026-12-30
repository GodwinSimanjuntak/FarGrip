//go:build windows

package main

import (
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

const staySID = "S-1-5-21-1-2-3-1001"

// stayPC = PC uji dengan config.json c dan layanan terpasang; tiap simpanan aplikasi disinkronkan lewat agen, seperti di
// startHost. synced menerima satu isi tiap sinkron selesai.
func stayPC(t *testing.T, c Config) (synced chan bool) {
	t.Helper()
	synced = make(chan bool, 10)
	t.Setenv("APPDATA", t.TempDir()) // config.json uji, bukan milik pengguna Windows ini
	hostFolder(t)
	first := syncedFrom(&c)
	first.Owner = staySID // pemiliknya dicatat saat layanan dipasang
	if err := writeHostJSON(first); err != nil {
		t.Fatal(err)
	}
	c.save()
	onConfigSaved = func(c *Config) {
		// host.json yang sedang dibaca tes ini tidak bisa diganti: diulang, seperti syncLoop
		for end := time.Now().Add(10 * time.Second); syncAs(staySID, syncedFrom(c)) != "ok" && time.Now().Before(end); {
			time.Sleep(20 * time.Millisecond)
		}
		synced <- true
	}
	t.Cleanup(func() { onConfigSaved = nil })
	return synced
}

// asSystem menjalankan f sebagai host SYSTEM: pengaturannya dari host.json, dan config.json tidak disentuh.
func asSystem(t *testing.T, name string, f func(t *testing.T)) {
	t.Run(name, func(t *testing.T) {
		systemMode, configPathOverride = true, hostJSONPath()
		t.Cleanup(func() { systemMode, configPathOverride = false, "" })
		f(t)
	})
}

// stayCfg = pengaturan yang dipakai host yang baru mulai: config.json, atau host.json untuk host SYSTEM (seperti startHost).
func stayCfg(t *testing.T) *Config {
	t.Helper()
	if !systemMode {
		return loadConfig()
	}
	cfg, _, err := waitHostJSON()
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func hostJSONStays() bool {
	s, err := readHostJSON()
	return err == nil && s.StayHub && s.AcctToken == ""
}

// Akses akun dicabut dari perangkat lain selagi aplikasi jalan, lewat hub bawaan sungguhan: ID + password PC itu tetap
// diterima selagi aplikasinya jalan, sesudah ditutup (host SYSTEM dengan host.json yang disinkronkan), dan sesudah
// aplikasinya dibuka lagi. Dulu PC itu lepas dari hub sampai ada yang masuk akun di sana.
func TestRevokedPCStaysReachable(t *testing.T) {
	kinds := remoteRevokes()
	kinds["ganti password, hanya jawaban 401"] = kinds["ganti password"]
	for name, revoke := range kinds {
		t.Run(name, func(t *testing.T) {
			srv, hub, _ := revokeHub(t)
			setDefaultHub(t, srv.URL)
			auth, key := acctSecrets(acctMail, acctPwOld)
			mine, _ := hub.accts.register(acctMail, auth)
			tok, _, _ := hub.accts.login(acctMail, auth)
			stayPC(t, Config{ID: testHostID, Password: "rahasia1", Key: strings.Repeat("k", 32), AcctEmail: acctMail, AcctToken: tok, AcctKey: key, WakeKeys: wolKey})
			reachable := func(t *testing.T, mode string) {
				h := revokeWinHost(t, stayCfg(t), mode)
				runHubLoopFor(t, h)
				waitFor(t, "tersambung ke hub", func() bool { return h.hubWS.Load() != nil })
				waitFor(t, "sambungan dengan ID + password", func() bool { return goClient(t, wsBase(srv.URL), "pw", "rahasia1") == "ok" })
				if r := goClient(t, wsBase(srv.URL), "acct", key); r != "acct-none" {
					t.Errorf("kunci akun yang dicabut: %q", r)
				}
			}
			t.Run("aplikasi jalan", func(t *testing.T) {
				h := revokeWinHost(t, loadConfig(), "app")
				if strings.HasSuffix(name, "401") { // belum tersambung ke hub: yang memberi tahu hanya pemeriksaannya sendiri
					revoke(t, srv, mine)
					h.acct().verify()
					runHubLoopFor(t, h)
				} else {
					runHubLoopFor(t, h)
					waitFor(t, "sambungan lewat akun", func() bool { return goClient(t, wsBase(srv.URL), "acct", key) == "ok" })
					revoke(t, srv, mine)
				}
				waitFor(t, "akun terhapus", func() bool { return h.acct().get() == acctSess{} })
				waitFor(t, "sambungan dengan ID + password", func() bool { return goClient(t, wsBase(srv.URL), "pw", "rahasia1") == "ok" })
				if v := h.localInfo(&Running{}); v["hubNoAcct"] != true || v["hub"] != srv.URL {
					t.Errorf("dasbor: hub %v, tanpa akun %v", v["hub"], v["hubNoAcct"])
				}
				waitFor(t, "host.json ikut", hostJSONStays)
			})
			asSystem(t, "aplikasi ditutup", func(t *testing.T) { reachable(t, "host") })
			t.Run("dibuka lagi", func(t *testing.T) { reachable(t, "app") })
		})
	}
}

// Host SYSTEM yang lebih dulu tahu, lalu aplikasi dibuka dengan config.json yang masih berisi akun lama: sinkron pertamanya
// membawa akun itu kembali ke host.json, dan sesudah aplikasi tahu keduanya sama lagi.
func TestStayHubAgreesWhoeverLearnsFirst(t *testing.T) {
	setDefaultHub(t, "https://hub.contoh.id")
	old := Config{ID: testHostID, Password: "rahasia1", Key: strings.Repeat("k", 32), AcctEmail: acctMail, AcctToken: "tok", AcctKey: "kunci"}
	stayPC(t, old)
	asSystem(t, "host SYSTEM", func(t *testing.T) { h := revokeWinHost(t, stayCfg(t), "host"); h.acctRevoked("tok", h.effHub(), "") })
	waitFor(t, "host SYSTEM menyimpan keadaannya", hostJSONStays) // host.json ditulis di latar (forgetHostJSONAcct)
	h := revokeWinHost(t, loadConfig(), "app")
	if r := syncAs(staySID, syncedFrom(h.cfg)); r != "ok" {
		t.Fatal(r)
	}
	h.acctRevoked("tok", h.effHub(), "")
	waitFor(t, "host.json sama dengan aplikasi", hostJSONStays)
	if c := loadConfig(); !c.onHubNoAcct(defaultHub) {
		t.Fatalf("config.json: %+v", c)
	}
	// berkas dari build uji yang memakai kunci yang sama: tetap berlaku
	var c Config
	if err := json.Unmarshal([]byte(`{"id":"111222333","headlessStaysOnHub":true}`), &c); err != nil || !c.onHubNoAcct(defaultHub) {
		t.Fatalf("berkas dari build uji: %+v, %v", c, err)
	}
}

// Yang mengakhiri keadaan itu, di config.json dan host.json: masuk atau keluar akun, "Lepas dari hub", dan alamat hub yang
// diketik. Menyimpan pengaturan lain tidak.
func TestStayHubEnds(t *testing.T) {
	const def = "https://hub.contoh.id"
	setDefaultHub(t, def)
	save := func(body string) func(*testing.T, *Host) {
		return func(t *testing.T, h *Host) {
			if msg := h.applySettings(httptest.NewRequest("POST", "/api/local/settings", strings.NewReader(body))); msg != "" {
				t.Fatal(msg)
			}
		}
	}
	for _, tc := range []struct {
		name string
		do   func(t *testing.T, h *Host)
		hub  string // sesudahnya
		stay bool
	}{
		{"pengaturan lain", save(`{"clipInvite":true}`), def, true},
		{"alamat hub tetap kosong", save(`{"hub":""}`), def, true},
		{"lepas dari hub", save(`{"leaveHub":true}`), "", false},
		{"alamat hub diketik", save(`{"hub":"https://lain.contoh.id"}`), "https://lain.contoh.id", false},
		{"masuk", func(t *testing.T, h *Host) { h.acct().set(acctSess{acctMail, "tok", "kunci"}) }, def, false},
		{"keluar", func(t *testing.T, h *Host) { h.acct().set(acctSess{}) }, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synced := stayPC(t, Config{ID: testHostID, Password: "rahasia1", Key: strings.Repeat("k", 32), StayHub: true})
			h := revokeWinHost(t, loadConfig(), "app")
			tc.do(t, h)
			if hub := h.effHub(); hub != tc.hub || h.cfg.StayHub != tc.stay || h.hubNow.Load() == tc.stay {
				t.Errorf("aplikasi di %q, %v, daftar ulang %v", hub, h.cfg.StayHub, h.hubNow.Load())
			}
			if c := loadConfig(); !reflect.DeepEqual(c, h.cfg) {
				t.Errorf("config.json: %+v", c)
			}
			want := syncedFrom(h.cfg)
			want.Owner = staySID
			<-synced
			if s, err := readHostJSON(); err != nil || *s != want {
				t.Errorf("host.json: %+v, %v", s, err)
			}
			asSystem(t, "host SYSTEM", func(t *testing.T) {
				if hub := revokeWinHost(t, stayCfg(t), "host").effHub(); hub != tc.hub {
					t.Errorf("host SYSTEM di %q", hub)
				}
			})
		})
	}
}

// Alamat hub sendiri dikosongkan di Pengaturan selagi masuk akun di sana: tokennya masih berlaku di hub itu, dan ID + password
// PC ini tidak menjadi berlaku lewat hub bawaan yang menolaknya, juga tidak lewat host SYSTEM.
func TestStayHubNotWhenHubEmptied(t *testing.T) {
	own, ownHub, _ := revokeHub(t)
	builtin, _, _ := revokeHub(t)
	setDefaultHub(t, builtin.URL)
	tok, _ := ownHub.accts.register(acctMail, strings.Repeat("a", 64))
	synced := stayPC(t, Config{ID: testHostID, Password: "rahasia1", Key: strings.Repeat("k", 32), Hub: own.URL, AcctEmail: acctMail, AcctToken: tok, AcctKey: "kunci"})
	h := revokeWinHost(t, loadConfig(), "app")
	runHubLoopFor(t, h)
	waitFor(t, "sambungan lewat hub sendiri", func() bool { return goClient(t, wsBase(own.URL), "pw", "rahasia1") == "ok" })
	if msg := h.applySettings(httptest.NewRequest("POST", "/api/local/settings", strings.NewReader(`{"hub":""}`))); msg != "" {
		t.Fatal(msg)
	}
	waitFor(t, "akun terhapus", func() bool { return h.acct().get() == acctSess{} })
	waitFor(t, "lepas dari hub", func() bool { return h.hubWS.Load() == nil && h.effHub() == "" })
	if r := goClient(t, wsBase(builtin.URL), "pw", "rahasia1"); r != "offline" {
		t.Errorf("ID + password lewat hub bawaan: %q", r)
	}
	if ownHub.accts.who(tok) == "" {
		t.Error("token di hub sendiri ikut dicabut")
	}
	<-synced // alamat hub, lalu akunnya
	<-synced
	if s, err := readHostJSON(); err != nil || s.AcctToken != "" || s.StayHub {
		t.Errorf("host.json: %+v, %v", s, err)
	}

	// aplikasi ditutup sebelum hub bawaan menolaknya: host SYSTEM yang menemukannya
	c := Config{ID: testHostID, Password: "rahasia1", Key: strings.Repeat("k", 32), Hub: own.URL, AcctEmail: acctMail, AcctToken: tok, AcctKey: "kunci"}
	c.setHub("", defaultHub)
	if r := syncAs(staySID, syncedFrom(&c)); r != "ok" {
		t.Fatal(r)
	}
	asSystem(t, "host SYSTEM", func(t *testing.T) {
		h := revokeWinHost(t, stayCfg(t), "host")
		h.acct().verify()
		waitFor(t, "akun terhapus dari host.json", func() bool { // ditulis di latar (forgetHostJSONAcct)
			s, err := readHostJSON()
			return err == nil && s.AcctToken == ""
		})
		if s, err := readHostJSON(); err != nil || s.AcctToken != "" || s.StayHub || h.effHub() != "" {
			t.Errorf("host.json %+v, %v, hub %q", s, err, h.effHub())
		}
	})
}

// Keluar di aplikasi selagi "FarGrip.exe host" jalan di PC yang sama: host itu dikabari hub bahwa tokennya dicabut, tetapi
// config.json menunjukkan bahwa orangnya sendiri yang keluar, jadi host itu juga lepas dari hub bawaan.
func TestHeadlessHostFollowsSignOut(t *testing.T) {
	setDefaultHub(t, "https://hub.contoh.id")
	synced := stayPC(t, Config{ID: testHostID, Password: "rahasia1", Key: strings.Repeat("k", 32), AcctEmail: acctMail, AcctToken: "tok", AcctKey: "kunci"})
	h := revokeWinHost(t, stayCfg(t), "host")
	revokeWinHost(t, loadConfig(), "app").acct().set(acctSess{})
	<-synced
	h.acctRevoked("tok", h.effHub(), "")
	waitFor(t, "lepas dari hub bawaan", func() bool { return h.effHub() == "" })
}

package main

// PC yang akunnya dicabut dari perangkat lain tetap terdaftar di hub bawaan tanpa akun (BUG-14): lewat hub sungguhan, dengan
// akun, pilihan hub, dan berkas yang sama dengan aplikasi (Config, acctLocal, authGate). Lapisan Windows-nya di
// acctstay_windows_test.go.

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// cfgApp = aplikasi di atas c, seperti Host.acct di account_windows.go: akunnya disimpan di config.json, hub-nya hub bawaan
// def bila Pengaturan kosong. saves = berapa kali disimpan.
func cfgApp(c *Config, def string) (p *fakeApp, saves *int) {
	p, saves = newFakeApp(def, acctSess{}), new(int)
	p.gone = c.stayOnHub
	p.edit = func(f func(*acctSess) bool) {
		p.mu.Lock()
		defer p.mu.Unlock()
		if _, _, changed := c.editAcct(f); changed {
			c.save()
			*saves++
		}
	}
	return p, saves
}

// stayDir mengarahkan config.json ke folder uji.
func stayDir(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir) // os.UserConfigDir di Linux
	t.Setenv("APPDATA", dir)         // di Windows
}

// remoteRevokes = cara akses akun PC testHostID dicabut dari perangkat lain (token mine), lewat hub sungguhan.
func remoteRevokes() map[string]func(t *testing.T, srv *fakeHub, mine string) {
	post := func(path string, body map[string]string) func(*testing.T, *fakeHub, string) {
		return func(t *testing.T, srv *fakeHub, mine string) {
			t.Helper()
			if c, out := hubPost(t, srv.URL, path, mine, body); c != http.StatusOK {
				t.Fatalf("%s: %d %v", path, c, out)
			}
		}
	}
	auth, _ := acctSecrets(acctMail, acctPwOld)
	newAuth, _ := acctSecrets(acctMail, acctPwNew)
	return map[string]func(*testing.T, *fakeHub, string){
		"ganti password": post("password", map[string]string{"password": auth, "new": newAuth}),
		"hapus akun":     post("delete", map[string]string{"password": auth}),
		"hapus PC":       post("devices", map[string]string{"id": testHostID}),
	}
}

func TestRevokedPCStaysOnHub(t *testing.T) {
	for name, revoke := range remoteRevokes() {
		for _, oldHub := range []bool{false, true} { // hub lama: kabar "acct-revoked" tidak pernah sampai, hanya jawaban 401
			if oldHub {
				name += ", hub lama"
			}
			t.Run(name, func(t *testing.T) {
				stayDir(t)
				srv, hub, _ := revokeHub(t)
				auth, key := acctSecrets(acctMail, acctPwOld)
				mine, _ := hub.accts.register(acctMail, auth)
				tok, _, _ := hub.accts.login(acctMail, auth)
				c := &Config{ID: testHostID, Password: "rahasia1", Key: strings.Repeat("k", 32), AcctEmail: acctMail, AcctToken: tok, AcctKey: key, WakeKeys: wolKey}
				c.save()
				p, _ := cfgApp(c, srv.URL)

				// serve mendaftarkan PC dengan pengaturan c di hub pilihannya, dan melayani yang menyambung ke sana
				serve := func(c *Config) (revoked chan string, stop func()) {
					t.Helper()
					at := c.activeHub(srv.URL)
					if at == "" {
						t.Fatal("PC ini tidak terdaftar di hub mana pun")
					}
					ac := authConf{ID: c.ID, Password: c.Password, AcctKey: c.AcctKey, Verify: c.Verify}
					g := newAuthGate(func() authConf { return ac }, func(s sender, m Msg, ke []byte) { s.send(Msg{T: "done", SID: m.SID}) })
					conn := hubDial(t, wsBase(at)+"/ws/host")
					ws, tok := newWS(conn), c.AcctToken
					ws.send(Msg{T: "register", ID: c.ID, Key: c.Key, Name: "PC-UJI", Token: tok})
					up := make(chan struct{})
					revoked = make(chan string, 1)
					go func() {
						for {
							var m Msg
							if conn.ReadJSON(&m) != nil {
								return
							}
							switch m.T {
							case "registered":
								close(up)
							case acctRevoked:
								revoked <- tok
							case "connect":
								g.connect(ws, m)
							case "pake-ok":
								g.confirm(ws, m)
							}
						}
					}()
					select {
					case <-up:
					case <-time.After(5 * time.Second):
						t.Fatal("tidak terdaftar")
					}
					return revoked, ws.close
				}

				told, stop := serve(c)
				revoke(t, srv, mine)
				if oldHub {
					p.verify()
				} else {
					select {
					case tok := <-told:
						p.drop(tok, "", "")
					case <-time.After(5 * time.Second):
						t.Fatal("hub tidak mengabari")
					}
				}
				stop()
				if c.AcctToken != "" || c.AcctKey != "" || c.WakeKeys != "" {
					t.Fatalf("akunnya tidak terhapus: %+v", c)
				}
				for when, c := range map[string]*Config{"selagi jalan": c, "dimulai ulang": loadConfig()} {
					if !c.onHubNoAcct(srv.URL) {
						t.Errorf("%s: dasbor tidak diberi tahu", when)
					}
					_, stop := serve(c)
					if r := goClient(t, wsBase(srv.URL), "pw", "rahasia1"); r != "ok" {
						t.Errorf("%s: ID + password: %q", when, r)
					}
					if r := goClient(t, wsBase(srv.URL), "acct", key); r != "acct-none" {
						t.Errorf("%s: kunci akun yang dicabut: %q", when, r)
					}
					stop()
					only := *c
					only.Verify = "acct"
					_, stop = serve(&only)
					if r := goClient(t, wsBase(srv.URL), "pw", "rahasia1"); r != "acct-only" {
						t.Errorf("%s: PC yang hanya menerima perangkat di akun: %q", when, r)
					}
					stop()
				}
			})
		}
	}
}

// Keluar di PC ini melepasnya dari hub bawaan, walau pemeriksaan tokennya sendiri dijawab 401 sebelum Keluar selesai. Jawaban
// itu juga tidak menambah simpanan: tiap simpanan disinkronkan sendiri ke layanan, dan yang antara bisa tertinggal di sana.
func TestLogoutLeavesHub(t *testing.T) {
	stayDir(t)
	c := &Config{ID: testHostID, Password: "rahasia1", Key: strings.Repeat("k", 32), AcctEmail: acctMail, AcctToken: "tok", AcctKey: "kunci"}
	var p *fakeApp
	dropped := make(chan struct{})
	srv := newFakeHub(t, func(w http.ResponseWriter, r *http.Request) {
		go func() { p.drop("tok", "", ""); close(dropped) }()
		select {
		case <-dropped:
		case <-time.After(200 * time.Millisecond):
		}
		hubSays(200, `{"ok":true}`)(w, r)
	})
	p, saves := cfgApp(c, srv.URL)
	if code, out := p.post(map[string]string{"action": "logout"}); code != 200 || out["loggedIn"] != false {
		t.Fatalf("keluar: %d %v", code, out)
	}
	<-dropped
	if c.StayHub || c.activeHub(srv.URL) != "" || loadConfig().StayHub || *saves != 1 {
		t.Fatalf("sesudah Keluar masih di %q, disimpan %d kali", c.activeHub(srv.URL), *saves)
	}
}

// Masuk akun lagi mengakhiri keadaan itu; membaca akunnya saja tidak.
func TestSignInEndsStayHub(t *testing.T) {
	stayDir(t)
	const def = "https://hub.contoh.id"
	c := &Config{ID: testHostID, Password: "rahasia1", Key: strings.Repeat("k", 32), AcctEmail: acctMail, AcctToken: "tok", AcctKey: "kunci"}
	p, _ := cfgApp(c, def)
	p.drop("tok-lain", "", "")
	if c.StayHub || c.AcctToken != "tok" {
		t.Fatalf("kabar untuk token lain: %+v", c)
	}
	p.drop("tok", "", "")
	if p.get() != (acctSess{}) || !c.onHubNoAcct(def) {
		t.Fatalf("setelah dicabut: %+v", c)
	}
	p.set(acctSess{acctMail, "tok-2", "kunci-2"})
	if c.StayHub || loadConfig().StayHub || c.activeHub(def) != def {
		t.Fatalf("setelah masuk lagi: %+v", c)
	}
	// alamat hub dari Pengaturan tetap yang berlaku, dan tidak ada yang perlu ditandai
	c.Hub = "https://lain.contoh.id"
	p.drop("tok-2", "", "")
	if c.StayHub || c.activeHub(def) != c.Hub || c.onHubNoAcct(def) {
		t.Fatalf("dengan alamat hub sendiri: %+v", c)
	}
}

// Alamat hub yang dikosongkan di PC ini bukan pencabutan: hub bawaan menolak akun dari hub lain karena tidak mengenalnya, dan
// PC itu tidak boleh menjadi terjangkau lewat hub bawaan. Akun yang memang dari hub bawaan tetap membawanya ke sana.
func TestStayHubOnlyForItsOwnAccounts(t *testing.T) {
	stayDir(t)
	own, ownHub, _ := revokeHub(t)
	builtin, _, _ := revokeHub(t)
	const other = "https://lain.contoh.id"
	tok, _ := ownHub.accts.register(acctMail, strings.Repeat("a", 64))
	for _, tc := range []struct {
		name string
		from string   // alamat hub di Pengaturan saat masuk akun
		then []string // alamat yang diisi sesudahnya
		stay bool
	}{
		{"hub sendiri dikosongkan", own.URL, []string{""}, false},
		{"hub sendiri, alamat lain, lalu dikosongkan", own.URL, []string{other, ""}, false},
		{"alamat hub bawaan dikosongkan", builtin.URL, []string{""}, true},
		{"alamat salah ketik dikosongkan lagi", "", []string{other, ""}, true},
		{"tidak pernah diubah", "", nil, true},
	} {
		signedIn := func() *Config {
			c := &Config{ID: testHostID, Password: "rahasia1", Key: strings.Repeat("k", 32), Hub: tc.from, AcctEmail: acctMail, AcctToken: tok, AcctKey: "kunci"}
			for _, hub := range tc.then {
				c.setHub(hub, builtin.URL)
			}
			c.save()
			return loadConfig() // asalnya bertahan sesudah aplikasi dibuka lagi
		}
		c := signedIn()
		p, _ := cfgApp(c, builtin.URL)
		p.verify()
		if c.AcctToken != "" || c.StayHub != tc.stay || c.AcctHub != "" {
			t.Errorf("%s: aplikasi: %+v", tc.name, c)
		}
		signedIn()
		if _, _, stay, err := dropConfigAcct(tok, loadConfig().Hub, ""); err != nil || stay != tc.stay || loadConfig().StayHub != tc.stay {
			t.Errorf("%s: host tanpa jendela: tetap %v, %v", tc.name, stay, err)
		}
		// masuk lagi: akun baru ini dari hub bawaan, jadi pencabutannya berlaku seperti biasa
		c = signedIn()
		p, _ = cfgApp(c, builtin.URL)
		p.set(acctSess{acctMail, "tok-baru", "kunci-baru"})
		p.drop("tok-baru", "", "")
		if !c.StayHub {
			t.Errorf("%s: masuk lagi lalu dicabut: %+v", tc.name, c)
		}
	}
	if ownHub.accts.who(tok) == "" {
		t.Error("token di hub sendiri ikut dicabut")
	}
}

// Keluar yang ditekan selagi password baru dari PC ini masih dibuat meninggalkan token yang baru, bukan yang sudah dicabut.
func TestLogoutDuringOwnPasswordChange(t *testing.T) {
	srv, hub, _ := revokeHub(t)
	auth, key := acctSecrets(acctMail, acctPwOld)
	tok, _ := hub.accts.register(acctMail, auth)
	var p *fakeApp
	out := make(chan map[string]any, 1)
	slow := newFakeHub(t, func(w http.ResponseWriter, r *http.Request) {
		srv.Config.Handler.ServeHTTP(w, r)
		if strings.HasSuffix(r.URL.Path, "/password") {
			go func() { _, o := p.post(map[string]string{"action": "logout"}); out <- o }()
			time.Sleep(200 * time.Millisecond) // Keluar sudah menunggu gilirannya
		}
	})
	p = newFakeApp(slow.URL, acctSess{acctMail, tok, key})
	if code, o := p.post(map[string]string{"action": "password", "password": acctPwOld, "new": acctPwNew}); code != 200 {
		t.Fatalf("ganti password: %d %v", code, o)
	}
	if o := <-out; o["loggedIn"] != false || p.get() != (acctSess{}) {
		t.Fatalf("keluar: %v, akun %+v", o, p.get())
	}
	hub.accts.mu.Lock()
	defer hub.accts.mu.Unlock()
	if n := len(hub.accts.Tokens); n != 0 {
		t.Fatalf("%d token masih berlaku di hub", n)
	}
}

// Jawaban hub lama yang tiba sesudah alamat hubnya diganti tidak mengeluarkan PC ini dari akun; penolakan hub yang sekarang ya.
func TestLateRefusalFromOldHub(t *testing.T) {
	stayDir(t)
	c := &Config{ID: testHostID, Password: "rahasia1", Key: strings.Repeat("k", 32), AcctEmail: acctMail, AcctToken: "tok", AcctKey: "kunci"}
	var p *fakeApp
	change := false
	old := newFakeHub(t, func(w http.ResponseWriter, r *http.Request) {
		if change {
			p.mu.Lock()
			c.Hub = "https://baru.contoh.id"
			p.mu.Unlock()
		}
		hubSays(401, `{"error":"x"}`)(w, r)
	})
	c.Hub = old.URL
	p, _ = cfgApp(c, "")
	p.hub = func() (string, string) { return old.URL, "" }
	p.at = func(hub string) bool { return hub == c.Hub }
	change = true
	p.verify()
	if c.AcctToken != "tok" {
		t.Fatal("keluar dari akun karena jawaban hub yang lama")
	}
	change, c.Hub = false, old.URL
	p.verify()
	if c.AcctToken != "" {
		t.Fatal("penolakan hub yang sekarang diabaikan")
	}
}

// Akses akun yang habis karena PC-nya 91 hari mati tidak ditulis sebagai dicabut dari perangkat lain (BUG-54), lewat kabar
// hub maupun jawaban atas pertanyaan PC itu sendiri. Password yang diganti dan PC yang dikeluarkan tetap disebut begitu, dan hub
// versi lama tidak menyebut sebabnya.
func TestExpiredIsNotRevoked(t *testing.T) {
	auth, _ := acctSecrets(acctMail, acctPwOld)
	newAuth, _ := acctSecrets(acctMail, acctPwNew)
	purge := func(st *accountStore) { // permintaan lain membuat hub menyimpan berkasnya: token yang habis dibuang
		st.mu.Lock()
		defer st.mu.Unlock()
		st.save()
	}
	for name, tc := range map[string]struct {
		do       func(st *accountStore)
		off      time.Duration
		oldHub   bool
		ws, want string
	}{
		"habis":                         {off: 91 * day, ws: acctExpired, want: acctExpired},
		"habis, sudah dibuang dari hub": {do: purge, off: 91 * day, ws: acctExpired, want: acctExpired},
		"password diganti":              {do: func(st *accountStore) { st.setPassword(acctMail, newAuth) }, ws: acctEnded, want: acctEnded},
		"password diganti, lalu habis":  {do: func(st *accountStore) { st.setPassword(acctMail, newAuth) }, off: 91 * day, ws: acctEnded, want: acctEnded},
		"habis sebelum hub mencatat kuncinya": {do: func(st *accountStore) {
			st.mu.Lock()
			st.Devs[acctMail][0].Key = ""
			st.mu.Unlock()
			purge(st)
		}, off: 91 * day},
		"dikeluarkan selagi mati": {do: func(st *accountStore) { st.removeDevice(acctMail, testHostID, "") }},
		"hub versi lama":          {off: 91 * day, oldHub: true, ws: acctExpired},
	} {
		for _, asks := range []bool{false, true} { // PC itu bertanya sendiri, bukan dikabari
			srv, st, add := tokHub(t, time.Hour)
			stayDir(t)
			tok, e := st.register(acctMail, auth)
			if e != nil {
				t.Fatal(e)
			}
			st.touchDevice(acctMail, testHostID, "PC", tok, nil)
			url := srv.URL
			if tc.oldHub {
				url = newFakeHub(t, func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(http.StatusUnauthorized)
					w.Write([]byte(`{"error":"Sesi berakhir, silakan masuk lagi"}`))
				}).URL
			}
			c := &Config{ID: testHostID, AcctEmail: acctMail, AcctToken: tok, AcctKey: "kunci"}
			p, _ := cfgApp(c, url)
			if tc.off > 0 {
				add(tc.off)
			}
			if tc.do != nil {
				tc.do(st)
			}
			if asks {
				p.verify()
			} else {
				m := regHost(t, srv, testHostID, tok).expect(t, acctRevoked)
				if m.Reason != tc.ws {
					t.Errorf("%s: hub mengabari %q, seharusnya %q", name, m.Reason, tc.ws)
				}
				if tc.oldHub {
					m.Reason = ""
				}
				p.drop(tok, "", m.Reason)
			}
			if f := loadConfig(); c.AcctToken != "" || !c.StayHub || c.AcctGone != tc.want || f.AcctGone != tc.want {
				t.Errorf("%s (bertanya sendiri %v): %+v, di berkas %q, seharusnya %q", name, asks, c, f.AcctGone, tc.want)
			}
			p.set(acctSess{acctMail, "tok-baru", "kunci"}) // masuk lagi
			if c.AcctGone != "" {
				t.Errorf("%s: sebabnya tertinggal sesudah masuk lagi", name)
			}
		}
	}
}

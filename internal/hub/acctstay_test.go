package hub

// PC yang akunnya dicabut dari perangkat lain tetap terdaftar di hub bawaan tanpa akun (BUG-14): lewat hub sungguhan, dengan
// akun, pilihan hub, dan berkas yang sama dengan aplikasi (Config, AcctLocal, AuthGate). Lapisan Windows-nya di
// acctstay_windows_test.go.

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"fargrip/internal/access"
	"fargrip/internal/account"
	"fargrip/internal/config"
	"fargrip/internal/proto"
	"fargrip/internal/testkit"
)

// cfgApp = aplikasi di atas c, seperti Host.acct di account_windows.go: akunnya disimpan di config.json, hub-nya hub bawaan
// def bila Pengaturan kosong. saves = berapa kali disimpan.
func cfgApp(c *config.Config, def string) (p *fakeApp, saves *int) {
	p, saves = newFakeApp(def, proto.AcctSess{}), new(int)
	p.Gone = c.StayOnHub
	p.Edit = func(f func(*proto.AcctSess) bool) {
		p.mu.Lock()
		defer p.mu.Unlock()
		if _, _, changed := c.EditAcct(f); changed {
			saveConfig(c)
			*saves++
		}
	}
	return p, saves
}

// remoteRevokes = cara akses akun PC HostIDForTest dicabut dari perangkat lain (token mine), lewat hub sungguhan.
func remoteRevokes() map[string]func(t *testing.T, srv *testkit.FakeHub, mine string) {
	post := func(path string, body map[string]string) func(*testing.T, *testkit.FakeHub, string) {
		return func(t *testing.T, srv *testkit.FakeHub, mine string) {
			t.Helper()
			if c, out := hubPost(t, srv.URL, path, mine, body); c != http.StatusOK {
				t.Fatalf("%s: %d %v", path, c, out)
			}
		}
	}
	auth, _ := proto.AcctSecrets(testkit.AcctMail, testkit.AcctPwOld)
	newAuth, _ := proto.AcctSecrets(testkit.AcctMail, testkit.AcctPwNew)
	return map[string]func(*testing.T, *testkit.FakeHub, string){
		"ganti password": post("password", map[string]string{"password": auth, "new": newAuth}),
		"hapus akun":     post("delete", map[string]string{"password": auth}),
		"hapus PC":       post("devices", map[string]string{"id": testkit.HostIDForTest}),
	}
}

func TestRevokedPCStaysOnHub(t *testing.T) {
	for name, revoke := range remoteRevokes() {
		for _, oldHub := range []bool{false, true} { // hub lama: kabar "acct-revoked" tidak pernah sampai, hanya jawaban 401
			if oldHub {
				name += ", hub lama"
			}
			t.Run(name, func(t *testing.T) {
				testkit.StayDir(t)
				srv, hub, _ := revokeHub(t)
				auth, key := proto.AcctSecrets(testkit.AcctMail, testkit.AcctPwOld)
				mine, _ := hub.Accts.Register(testkit.AcctMail, auth)
				tok, _, _ := hub.Accts.Login(testkit.AcctMail, auth)
				c := &config.Config{ID: testkit.HostIDForTest, Password: "rahasia1", Key: strings.Repeat("k", 32), AcctEmail: testkit.AcctMail, AcctToken: tok, AcctKey: key, WakeKeys: testkit.WolKey}
				saveConfig(c)
				p, _ := cfgApp(c, srv.URL)

				// serve mendaftarkan PC dengan pengaturan c di hub pilihannya, dan melayani yang menyambung ke sana
				serve := func(c *config.Config) (revoked chan string, stop func()) {
					t.Helper()
					at := c.ActiveHub(srv.URL)
					if at == "" {
						t.Fatal("PC ini tidak terdaftar di hub mana pun")
					}
					ac := access.AuthConf{ID: c.ID, Password: c.Password, AcctKey: c.AcctKey, Verify: c.Verify}
					g := access.NewAuthGate(func() access.AuthConf { return ac }, func(s access.Sender, m proto.Msg, ke []byte) { s.Send(proto.Msg{T: "done", SID: m.SID}) })
					conn := testkit.HubDial(t, testkit.WsBase(at)+"/ws/host")
					ws, tok := proto.NewWS(conn), c.AcctToken
					ws.Send(proto.Msg{T: "register", ID: c.ID, Key: c.Key, Name: "PC-UJI", Token: tok})
					up := make(chan struct{})
					revoked = make(chan string, 1)
					go func() {
						for {
							var m proto.Msg
							if conn.ReadJSON(&m) != nil {
								return
							}
							switch m.T {
							case "registered":
								close(up)
							case proto.AcctRevoked:
								revoked <- tok
							case "connect":
								g.Connect(ws, m)
							case "pake-ok":
								g.Confirm(ws, m)
							}
						}
					}()
					select {
					case <-up:
					case <-time.After(5 * time.Second):
						t.Fatal("tidak terdaftar")
					}
					return revoked, ws.Close
				}

				told, stop := serve(c)
				revoke(t, srv, mine)
				if oldHub {
					p.Verify()
				} else {
					select {
					case tok := <-told:
						p.Drop(tok, "", "")
					case <-time.After(5 * time.Second):
						t.Fatal("hub tidak mengabari")
					}
				}
				stop()
				if c.AcctToken != "" || c.AcctKey != "" || c.WakeKeys != "" {
					t.Fatalf("akunnya tidak terhapus: %+v", c)
				}
				for when, c := range map[string]*config.Config{"selagi jalan": c, "dimulai ulang": config.LoadConfig()} {
					if !c.OnHubNoAcct(srv.URL) {
						t.Errorf("%s: dasbor tidak diberi tahu", when)
					}
					_, stop := serve(c)
					if r := goClient(t, testkit.WsBase(srv.URL), "pw", "rahasia1"); r != "ok" {
						t.Errorf("%s: ID + password: %q", when, r)
					}
					if r := goClient(t, testkit.WsBase(srv.URL), "acct", key); r != "acct-none" {
						t.Errorf("%s: kunci akun yang dicabut: %q", when, r)
					}
					stop()
					only := *c
					only.Verify = "acct"
					_, stop = serve(&only)
					if r := goClient(t, testkit.WsBase(srv.URL), "pw", "rahasia1"); r != "acct-only" {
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
	testkit.StayDir(t)
	c := &config.Config{ID: testkit.HostIDForTest, Password: "rahasia1", Key: strings.Repeat("k", 32), AcctEmail: testkit.AcctMail, AcctToken: "tok", AcctKey: "kunci"}
	var p *fakeApp
	dropped := make(chan struct{})
	srv := testkit.NewFakeHub(t, func(w http.ResponseWriter, r *http.Request) {
		go func() { p.Drop("tok", "", ""); close(dropped) }()
		select {
		case <-dropped:
		case <-time.After(200 * time.Millisecond):
		}
		testkit.HubSays(200, `{"ok":true}`)(w, r)
	})
	p, saves := cfgApp(c, srv.URL)
	if code, out := p.post(map[string]string{"action": "logout"}); code != 200 || out["loggedIn"] != false {
		t.Fatalf("keluar: %d %v", code, out)
	}
	<-dropped
	if c.StayHub || c.ActiveHub(srv.URL) != "" || config.LoadConfig().StayHub || *saves != 1 {
		t.Fatalf("sesudah Keluar masih di %q, disimpan %d kali", c.ActiveHub(srv.URL), *saves)
	}
}

// Masuk akun lagi mengakhiri keadaan itu; membaca akunnya saja tidak.
func TestSignInEndsStayHub(t *testing.T) {
	testkit.StayDir(t)
	const def = "https://hub.contoh.id"
	c := &config.Config{ID: testkit.HostIDForTest, Password: "rahasia1", Key: strings.Repeat("k", 32), AcctEmail: testkit.AcctMail, AcctToken: "tok", AcctKey: "kunci"}
	p, _ := cfgApp(c, def)
	p.Drop("tok-lain", "", "")
	if c.StayHub || c.AcctToken != "tok" {
		t.Fatalf("kabar untuk token lain: %+v", c)
	}
	p.Drop("tok", "", "")
	if p.Get() != (proto.AcctSess{}) || !c.OnHubNoAcct(def) {
		t.Fatalf("setelah dicabut: %+v", c)
	}
	p.Set(proto.AcctSess{Email: testkit.AcctMail, Token: "tok-2", Key: "kunci-2"})
	if c.StayHub || config.LoadConfig().StayHub || c.ActiveHub(def) != def {
		t.Fatalf("setelah masuk lagi: %+v", c)
	}
	// alamat hub dari Pengaturan tetap yang berlaku, dan tidak ada yang perlu ditandai
	c.Hub = "https://lain.contoh.id"
	p.Drop("tok-2", "", "")
	if c.StayHub || c.ActiveHub(def) != c.Hub || c.OnHubNoAcct(def) {
		t.Fatalf("dengan alamat hub sendiri: %+v", c)
	}
}

// Alamat hub yang dikosongkan di PC ini bukan pencabutan: hub bawaan menolak akun dari hub lain karena tidak mengenalnya, dan
// PC itu tidak boleh menjadi terjangkau lewat hub bawaan. Akun yang memang dari hub bawaan tetap membawanya ke sana.
func TestStayHubOnlyForItsOwnAccounts(t *testing.T) {
	testkit.StayDir(t)
	own, ownHub, _ := revokeHub(t)
	builtin, _, _ := revokeHub(t)
	const other = "https://lain.contoh.id"
	tok, _ := ownHub.Accts.Register(testkit.AcctMail, strings.Repeat("a", 64))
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
		signedIn := func() *config.Config {
			c := &config.Config{ID: testkit.HostIDForTest, Password: "rahasia1", Key: strings.Repeat("k", 32), Hub: tc.from, AcctEmail: testkit.AcctMail, AcctToken: tok, AcctKey: "kunci"}
			for _, hub := range tc.then {
				c.SetHub(hub, builtin.URL)
			}
			saveConfig(c)
			return config.LoadConfig() // asalnya bertahan sesudah aplikasi dibuka lagi
		}
		c := signedIn()
		p, _ := cfgApp(c, builtin.URL)
		p.Verify()
		if c.AcctToken != "" || c.StayHub != tc.stay || c.AcctHub != "" {
			t.Errorf("%s: aplikasi: %+v", tc.name, c)
		}
		signedIn()
		if _, _, stay, err := account.DropConfigAcct(tok, config.LoadConfig().Hub, ""); err != nil || stay != tc.stay || config.LoadConfig().StayHub != tc.stay {
			t.Errorf("%s: host tanpa jendela: tetap %v, %v", tc.name, stay, err)
		}
		// masuk lagi: akun baru ini dari hub bawaan, jadi pencabutannya berlaku seperti biasa
		c = signedIn()
		p, _ = cfgApp(c, builtin.URL)
		p.Set(proto.AcctSess{Email: testkit.AcctMail, Token: "tok-baru", Key: "kunci-baru"})
		p.Drop("tok-baru", "", "")
		if !c.StayHub {
			t.Errorf("%s: masuk lagi lalu dicabut: %+v", tc.name, c)
		}
	}
	if ownHub.Accts.Who(tok) == "" {
		t.Error("token di hub sendiri ikut dicabut")
	}
}

// Keluar yang ditekan selagi password baru dari PC ini masih dibuat meninggalkan token yang baru, bukan yang sudah dicabut.
func TestLogoutDuringOwnPasswordChange(t *testing.T) {
	srv, hub, _ := revokeHub(t)
	auth, key := proto.AcctSecrets(testkit.AcctMail, testkit.AcctPwOld)
	tok, _ := hub.Accts.Register(testkit.AcctMail, auth)
	var p *fakeApp
	out := make(chan map[string]any, 1)
	slow := testkit.NewFakeHub(t, func(w http.ResponseWriter, r *http.Request) {
		srv.Config.Handler.ServeHTTP(w, r)
		if strings.HasSuffix(r.URL.Path, "/password") {
			go func() { _, o := p.post(map[string]string{"action": "logout"}); out <- o }()
			time.Sleep(200 * time.Millisecond) // Keluar sudah menunggu gilirannya
		}
	})
	p = newFakeApp(slow.URL, proto.AcctSess{Email: testkit.AcctMail, Token: tok, Key: key})
	if code, o := p.post(map[string]string{"action": "password", "password": testkit.AcctPwOld, "new": testkit.AcctPwNew}); code != 200 {
		t.Fatalf("ganti password: %d %v", code, o)
	}
	if o := <-out; o["loggedIn"] != false || p.Get() != (proto.AcctSess{}) {
		t.Fatalf("keluar: %v, akun %+v", o, p.Get())
	}
	hub.Accts.Mu.Lock()
	defer hub.Accts.Mu.Unlock()
	if n := len(hub.Accts.Tokens); n != 0 {
		t.Fatalf("%d token masih berlaku di hub", n)
	}
}

// Jawaban hub lama yang tiba sesudah alamat hubnya diganti tidak mengeluarkan PC ini dari akun; penolakan hub yang sekarang ya.
func TestLateRefusalFromOldHub(t *testing.T) {
	testkit.StayDir(t)
	c := &config.Config{ID: testkit.HostIDForTest, Password: "rahasia1", Key: strings.Repeat("k", 32), AcctEmail: testkit.AcctMail, AcctToken: "tok", AcctKey: "kunci"}
	var p *fakeApp
	change := false
	old := testkit.NewFakeHub(t, func(w http.ResponseWriter, r *http.Request) {
		if change {
			p.mu.Lock()
			c.Hub = "https://baru.contoh.id"
			p.mu.Unlock()
		}
		testkit.HubSays(401, `{"error":"x"}`)(w, r)
	})
	c.Hub = old.URL
	p, _ = cfgApp(c, "")
	p.Hub = func() (string, string) { return old.URL, "" }
	p.At = func(hub string) bool { return hub == c.Hub }
	change = true
	p.Verify()
	if c.AcctToken != "tok" {
		t.Fatal("keluar dari akun karena jawaban hub yang lama")
	}
	change, c.Hub = false, old.URL
	p.Verify()
	if c.AcctToken != "" {
		t.Fatal("penolakan hub yang sekarang diabaikan")
	}
}

// Akses akun yang habis karena PC-nya 91 hari mati tidak ditulis sebagai dicabut dari perangkat lain (BUG-54), lewat kabar
// hub maupun jawaban atas pertanyaan PC itu sendiri. Password yang diganti dan PC yang dikeluarkan tetap disebut begitu, dan hub
// versi lama tidak menyebut sebabnya.
func TestExpiredIsNotRevoked(t *testing.T) {
	auth, _ := proto.AcctSecrets(testkit.AcctMail, testkit.AcctPwOld)
	newAuth, _ := proto.AcctSecrets(testkit.AcctMail, testkit.AcctPwNew)
	purge := func(st *AccountStore) { // permintaan lain membuat hub menyimpan berkasnya: token yang habis dibuang
		st.Mu.Lock()
		defer st.Mu.Unlock()
		st.save()
	}
	for name, tc := range map[string]struct {
		do       func(st *AccountStore)
		off      time.Duration
		oldHub   bool
		ws, want string
	}{
		"habis":                         {off: 91 * testkit.Day, ws: proto.AcctExpired, want: proto.AcctExpired},
		"habis, sudah dibuang dari hub": {do: purge, off: 91 * testkit.Day, ws: proto.AcctExpired, want: proto.AcctExpired},
		"password diganti":              {do: func(st *AccountStore) { st.setPassword(testkit.AcctMail, newAuth) }, ws: proto.AcctEnded, want: proto.AcctEnded},
		"password diganti, lalu habis":  {do: func(st *AccountStore) { st.setPassword(testkit.AcctMail, newAuth) }, off: 91 * testkit.Day, ws: proto.AcctEnded, want: proto.AcctEnded},
		"habis sebelum hub mencatat kuncinya": {do: func(st *AccountStore) {
			st.Mu.Lock()
			st.Devs[testkit.AcctMail][0].Key = ""
			st.Mu.Unlock()
			purge(st)
		}, off: 91 * testkit.Day},
		"dikeluarkan selagi mati": {do: func(st *AccountStore) { st.removeDevice(testkit.AcctMail, testkit.HostIDForTest, "") }},
		"hub versi lama":          {off: 91 * testkit.Day, oldHub: true, ws: proto.AcctExpired},
	} {
		for _, asks := range []bool{false, true} { // PC itu bertanya sendiri, bukan dikabari
			srv, st, add := tokHub(t, time.Hour)
			testkit.StayDir(t)
			tok, e := st.Register(testkit.AcctMail, auth)
			if e != nil {
				t.Fatal(e)
			}
			st.TouchDevice(testkit.AcctMail, testkit.HostIDForTest, "PC", tok, nil)
			url := srv.URL
			if tc.oldHub {
				url = testkit.NewFakeHub(t, func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(http.StatusUnauthorized)
					w.Write([]byte(`{"error":"Sesi berakhir, silakan masuk lagi"}`))
				}).URL
			}
			c := &config.Config{ID: testkit.HostIDForTest, AcctEmail: testkit.AcctMail, AcctToken: tok, AcctKey: "kunci"}
			p, _ := cfgApp(c, url)
			if tc.off > 0 {
				add(tc.off)
			}
			if tc.do != nil {
				tc.do(st)
			}
			if asks {
				p.Verify()
			} else {
				m := regHost(t, srv, testkit.HostIDForTest, tok).expect(t, proto.AcctRevoked)
				if m.Reason != tc.ws {
					t.Errorf("%s: hub mengabari %q, seharusnya %q", name, m.Reason, tc.ws)
				}
				if tc.oldHub {
					m.Reason = ""
				}
				p.Drop(tok, "", m.Reason)
			}
			if f := config.LoadConfig(); c.AcctToken != "" || !c.StayHub || c.AcctGone != tc.want || f.AcctGone != tc.want {
				t.Errorf("%s (bertanya sendiri %v): %+v, di berkas %q, seharusnya %q", name, asks, c, f.AcctGone, tc.want)
			}
			p.Set(proto.AcctSess{Email: testkit.AcctMail, Token: "tok-baru", Key: "kunci"}) // masuk lagi
			if c.AcctGone != "" {
				t.Errorf("%s: sebabnya tertinggal sesudah masuk lagi", name)
			}
		}
	}
}

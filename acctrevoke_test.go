package main

// Pencabutan akses akun sampai ke host yang tidak punya dasbor (KAM-04): lewat hub sungguhan, dengan host uji yang
// memakai logika yang sama dengan host Windows (acctLocal, authGate). Lapisan Windows-nya di acctrevoke_windows_test.go.

import (
	"encoding/hex"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// revokeHub = hub sungguhan dengan akun dan email; code = kode dari email terakhir.
func revokeHub(t *testing.T) (srv *fakeHub, hub *Hub, code func() string) {
	t.Helper()
	// hub masih menulis berkas akun saat koneksi uji ditutup di akhir tes: folder dibersihkan sendiri (t.TempDir gagal)
	dir, err := os.MkdirTemp("", "bd-cabut")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { time.Sleep(50 * time.Millisecond); os.RemoveAll(dir) })
	mail, msgs := fakeSMTP(t)
	hub = NewHub(nil)
	if err := hub.EnableAccounts(filepath.Join(dir, "acc.json"), mail); err != nil {
		t.Fatal(err)
	}
	code = func() string {
		_, rest, _ := strings.Cut(<-msgs, "akun FarGrip Anda: ")
		return rest[:min(6, len(rest))]
	}
	return newFakeHub(t, hub.Handler().ServeHTTP), hub, code
}

func wsBase(u string) string { return "ws" + strings.TrimPrefix(u, "http") }

// regHost mendaftarkan satu host uji; kunci hostnya diturunkan dari id.
func regHost(t *testing.T, srv *fakeHub, id, tok string) inbox {
	t.Helper()
	c := hubDial(t, wsBase(srv.URL)+"/ws/host")
	c.WriteJSON(Msg{T: "register", ID: id, Key: strings.Repeat(id, 4), Name: "PC-" + id[:3], Token: tok})
	in := hubInbox(c)
	in.expect(t, "registered")
	return in
}

// Token yang tidak berlaku saat mendaftar dijawab terus terang; tanpa token, dengan token yang sah, dan di hub tanpa akun
// tidak ada kabar apa pun.
func TestHubTellsHostWithBadToken(t *testing.T) {
	srv, hub, _ := revokeHub(t)
	tok, _ := hub.accts.register("a@contoh.id", "password-kuat")
	good, none := regHost(t, srv, "111111111", tok), regHost(t, srv, "222222222", "")
	regHost(t, srv, "333333333", strings.Repeat("0", 64)).expect(t, acctRevoked)
	plain := newFakeHub(t, NewHub(nil).Handler().ServeHTTP)
	other := regHost(t, plain, "444444444", tok)
	good.none(t, acctRevoked, 200*time.Millisecond)
	none.none(t, acctRevoked, 50*time.Millisecond)
	other.none(t, acctRevoked, 50*time.Millisecond)

	hub.accts.logout(tok)
	regHost(t, srv, "111111111", tok).expect(t, acctRevoked)
}

// Setiap jalan yang mencabut token langsung mengabari host yang sedang tersambung, dan hanya host itu.
func TestHubTellsConnectedHostsOnRevoke(t *testing.T) {
	const mail, pw = "a@contoh.id", "password-kuat"
	for name, revoke := range map[string]func(t *testing.T, srv *fakeHub, tok string, code func() string){
		"ganti password": func(t *testing.T, srv *fakeHub, tok string, _ func() string) {
			if c, out := hubPost(t, srv.URL, "password", tok, map[string]string{"password": pw, "new": "password-lebih-kuat"}); c != 200 {
				t.Fatalf("%d %v", c, out)
			}
		},
		"lupa password": func(t *testing.T, srv *fakeHub, _ string, code func() string) {
			hubPost(t, srv.URL, "forgot", "", map[string]string{"email": mail})
			if c, out := hubPost(t, srv.URL, "forgot", "", map[string]string{"email": mail, "code": code(), "new": "password-lebih-kuat"}); c != 200 {
				t.Fatalf("%d %v", c, out)
			}
		},
		"hapus akun": func(t *testing.T, srv *fakeHub, tok string, _ func() string) {
			if c, out := hubPost(t, srv.URL, "delete", tok, map[string]string{"password": pw}); c != 200 {
				t.Fatalf("%d %v", c, out)
			}
		},
		"hapus mesin": func(t *testing.T, srv *fakeHub, tok string, _ func() string) {
			if c, out := hubPost(t, srv.URL, "devices", tok, map[string]string{"id": "222222222"}); c != 200 {
				t.Fatalf("%d %v", c, out)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			srv, hub, code := revokeHub(t)
			tok1, _ := hub.accts.register(mail, pw)
			tok2, _, _ := hub.accts.login(mail, pw)
			tokB, _ := hub.accts.register("b@contoh.id", pw)
			one, two, b := regHost(t, srv, "111111111", tok1), regHost(t, srv, "222222222", tok2), regHost(t, srv, "333333333", tokB)
			revoke(t, srv, tok1, code)
			two.expect(t, acctRevoked)
			if name == "hapus mesin" {
				one.none(t, acctRevoked, 200*time.Millisecond)
			} else {
				one.expect(t, acctRevoked)
			}
			b.none(t, acctRevoked, 100*time.Millisecond)
		})
	}
}

// revokeHost = host tanpa dasbor: mendaftar ulang ke hub tiap putus, dan verifikasinya memakai kunci akun yang tersimpan
// saat itu. deaf = hub lama: kabar "acct-revoked" tidak pernah sampai.
func revokeHost(t *testing.T, srv *fakeHub, sess acctSess, deaf bool) *fakeApp {
	t.Helper()
	p := newFakeApp(srv.URL, sess)
	now := make(chan struct{}, 1)
	g := newAuthGate(func() authConf {
		return authConf{ID: testHostID, Password: "rahasia1", AcctKey: p.get().Key}
	}, func(s sender, m Msg, ke []byte) { s.send(Msg{T: "done", SID: m.SID}) })
	var mu sync.Mutex
	var cur *websocket.Conn
	stop, first := false, make(chan struct{})
	once := sync.OnceFunc(func() { close(first) })
	run := func() bool {
		conn, _, err := websocket.DefaultDialer.Dial(wsBase(srv.URL)+"/ws/host", nil)
		if err != nil {
			return false
		}
		ws := newWS(conn)
		defer ws.close()
		mu.Lock()
		cur = conn
		end := stop
		mu.Unlock()
		if end {
			return false
		}
		tok := p.get().Token
		ws.send(Msg{T: "register", ID: testHostID, Key: strings.Repeat("k", 32), Name: "HOST-UJI", Token: tok})
		for {
			var m Msg
			if conn.ReadJSON(&m) != nil {
				return true
			}
			switch m.T {
			case "registered":
				select {
				case now <- struct{}{}:
				default:
				}
				once()
			case acctRevoked:
				if !deaf {
					p.drop(tok, "", "")
				}
			case "connect":
				g.connect(ws, m)
			case "pake-ok":
				g.confirm(ws, m)
			}
		}
	}
	done := make(chan struct{}, 2)
	go func() {
		for run() {
			time.Sleep(20 * time.Millisecond)
		}
		done <- struct{}{}
	}()
	go func() {
		if deaf {
			p.watch(now, time.Hour) // hanya pemeriksaan saat tersambung ulang yang boleh menolong
		} else {
			for range now {
			}
		}
		done <- struct{}{}
	}()
	t.Cleanup(func() {
		mu.Lock()
		stop = true
		if cur != nil {
			cur.Close()
		}
		mu.Unlock()
		<-done
		close(now)
		<-done
	})
	<-first
	return p
}

// Setelah password akun diganti di PC lain, host tanpa dasbor menolak kunci lama: karena kabar hub, atau di hub lama
// karena host memeriksa tokennya sendiri. Password PC-nya tetap berlaku.
func TestHeadlessHostRefusesRevokedKey(t *testing.T) {
	for name, deaf := range map[string]bool{"kabar hub": false, "hub lama": true} {
		t.Run(name, func(t *testing.T) {
			srv, hub, _ := revokeHub(t)
			auth, key := acctSecrets(acctMail, acctPwOld)
			newAuth, _ := acctSecrets(acctMail, acctPwNew)
			mine, _ := hub.accts.register(acctMail, auth)
			tok, _, _ := hub.accts.login(acctMail, auth)
			host := revokeHost(t, srv, acctSess{acctMail, tok, key}, deaf)
			if r := goClient(t, wsBase(srv.URL), "acct", key); r != "ok" {
				t.Fatalf("kunci akun yang masih berlaku: %q", r)
			}
			if c, out := hubPost(t, srv.URL, "password", mine, map[string]string{"password": auth, "new": newAuth}); c != 200 {
				t.Fatalf("ganti password: %d %v", c, out)
			}
			r := ""
			for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
				// percobaan yang jatuh tepat saat host diputus hub tidak boleh menghabiskan seluruh waktunya
				if r = goClientFor(t, wsBase(srv.URL), "acct", key, "", 2*time.Second); r == "acct-none" {
					break
				}
			}
			if s := host.get(); r != "acct-none" || s != (acctSess{}) {
				t.Fatalf("kunci lama setelah ganti password: %q, akun tersimpan %+v", r, s)
			}
			if r := goClient(t, wsBase(srv.URL), "pw", "rahasia1"); r != "ok" {
				t.Fatalf("password PC: %q", r)
			}
		})
	}
}

// "FarGrip.exe host" memakai config.json yang sama dengan aplikasi: yang dihapus hanya akun yang dicabut, tanpa menimpa
// pengaturan atau akun yang sementara itu disimpan aplikasi.
func TestDropConfigAcct(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir) // os.UserConfigDir di Linux
	t.Setenv("APPDATA", dir)         // di Windows
	const def, mine = "https://hub.contoh.id", "https://lain.contoh.id"
	if s, hub, stay := forgetConfigAcct("tok", mine, "", 0); s != (acctSess{}) || hub != mine || stay {
		t.Fatalf("tanpa config.json: %+v %q %v", s, hub, stay)
	}
	if _, err := os.Stat(configPath()); !os.IsNotExist(err) {
		t.Fatalf("config.json tidak boleh dibuat: %v", err)
	}
	base := Config{ID: "111222333", Password: "pw-baru", Key: strings.Repeat("k", 32), Verify: "acct"}
	for _, tc := range []struct {
		name     string
		tok, hub string // di berkas
		wantTok  string // di berkas sesudahnya
		stay     bool
		at       string // hub tempat PC ini mendaftar sesudahnya, dengan atau tanpa jendela
	}{
		{"dicabut", "tok", "", "", true, def},
		{"dicabut, hub sendiri", "tok", mine, "", false, mine},
		{"dicabut, hub sendiri = hub bawaan", "tok", def, "", false, def},
		{"akun baru di hub bawaan", "tok-2", "", "tok-2", false, def},
		{"akun baru di hub lain", "tok-2", mine, "tok-2", false, mine},
		{"sudah keluar", "", "", "", false, ""},
		// dari versi 37830b0, atau diketik pengguna: tetap dihormati, dan tidak diubah
		{"sudah keluar, alamat bawaan di berkas", "", def, "", false, def},
	} {
		c := base
		c.Hub = tc.hub
		if tc.tok != "" {
			c.AcctEmail, c.AcctToken, c.AcctKey, c.WakeKeys = acctMail, tc.tok, "kunci", wolKey
		}
		c.save()
		s, hub, stay, err := dropConfigAcct("tok", tc.hub, "")
		want := c
		if tc.wantTok == "" {
			want.AcctEmail, want.AcctToken, want.AcctKey, want.WakeKeys = "", "", "", ""
		}
		want.StayHub = tc.stay
		got := *loadConfig()
		if err != nil || !reflect.DeepEqual(got, want) || hub != tc.hub || stay != tc.stay || s != (acctSess{want.AcctEmail, want.AcctToken, want.AcctKey}) {
			t.Errorf("%s: berkas %+v, akun %+v, hub %q, tetap %v, %v", tc.name, got, s, hub, stay, err)
		}
		if h := got.activeHub(def); h != tc.at || got.onHubNoAcct(def) != tc.stay || got.onHubNoAcct("") {
			t.Errorf("%s: PC ini di %q, tanpa akun %v", tc.name, h, got.onHubNoAcct(def))
		}
	}
}

// Penolakan hub lain tidak menghapus akun: aplikasi sudah mengganti alamat hub selagi host tanpa jendela masih di alamat lama.
func TestDropConfigAcctOtherHub(t *testing.T) {
	stayDir(t)
	c := Config{ID: "111222333", Password: "pw", Key: strings.Repeat("k", 32), Hub: "https://hub.contoh.id", AcctEmail: acctMail, AcctToken: "tok", AcctKey: "kunci"}
	c.save()
	if s, hub, _, err := dropConfigAcct("tok", "https://salah.contoh.id", ""); err != nil || hub != c.Hub || s != c.acct() || !reflect.DeepEqual(*loadConfig(), c) {
		t.Fatalf("akun %+v, hub %q, %v, berkas %+v", s, hub, err, loadConfig())
	}
	if _, _, _, err := dropConfigAcct("tok", c.Hub+"/", ""); err != nil || loadConfig().AcctToken != "" {
		t.Fatalf("ditolak hubnya sendiri: %v, %+v", err, loadConfig())
	}
}

// config.json yang sedang ditulis aplikasi (isinya baru separuh) tidak disentuh, dan akunnya tetap dihapus begitu berkasnya
// utuh lagi. Berkasnya diganti sekaligus, tidak ditulis di tempat: dua program yang menulis bersamaan dulu merusaknya.
func TestForgetConfigAcctRetries(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("APPDATA", dir)
	c := Config{ID: "111222333", Password: "pw-baru", Key: strings.Repeat("k", 32), Hub: "https://hub.contoh.id",
		AcctEmail: acctMail, AcctToken: "tok", AcctKey: "kunci"}
	c.save()
	whole, err := os.ReadFile(configPath())
	if err != nil {
		t.Fatal(err)
	}
	half := whole[:len(whole)/2]
	os.WriteFile(configPath(), half, 0o600)
	if _, _, _, err := dropConfigAcct("tok", c.Hub, ""); err == nil {
		t.Fatal("berkas separuh dianggap selesai")
	}
	done := make(chan acctSess, 1)
	go func() { s, _, _ := forgetConfigAcct("tok", c.Hub, "", 10*time.Millisecond); done <- s }()
	select {
	case <-done:
		t.Fatal("berhenti mencoba selagi berkasnya belum terbaca")
	case <-time.After(100 * time.Millisecond):
	}
	if b, _ := os.ReadFile(configPath()); string(b) != string(half) {
		t.Fatalf("berkas separuh ditulis ulang: %q", b)
	}
	// berkas utuh dipasang sekaligus; other tetap menunjuk ke berkas yang sama
	other := filepath.Join(dir, "lain.json")
	os.WriteFile(other, whole, 0o600)
	next := filepath.Join(dir, "utuh.json")
	if err := os.Link(other, next); err != nil {
		t.Skipf("hard link tidak didukung di sini: %v", err)
	}
	for err := os.Rename(next, configPath()); err != nil; err = os.Rename(next, configPath()) {
		time.Sleep(time.Millisecond) // Windows: sedang dibaca forgetConfigAcct
	}
	select {
	case s := <-done:
		c.AcctEmail, c.AcctToken, c.AcctKey = "", "", ""
		if got := *loadConfig(); s != (acctSess{}) || !reflect.DeepEqual(got, c) {
			t.Fatalf("akun %+v, berkas %+v", s, got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("akun yang dicabut tidak dihapus setelah berkasnya utuh")
	}
	if b, _ := os.ReadFile(other); string(b) != string(whole) {
		t.Fatalf("config.json ditulis di tempat: %q", b)
	}
	if left, _ := filepath.Glob(configPath() + ".*"); len(left) != 0 {
		t.Fatalf("berkas sementara tertinggal: %v", left)
	}
}

// Pemeriksaan berkala menemukan token yang dicabut walau koneksi ke hub tidak pernah putus. Galat hub atau jaringan
// tidak mengeluarkan PC ini dari akun.
func TestAcctWatchPeriodic(t *testing.T) {
	var mu sync.Mutex
	code, asked := 500, make(chan struct{}, 100)
	hub := newFakeHub(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		c := code
		mu.Unlock()
		hubSays(c, `{"error":"x"}`)(w, r)
		select {
		case asked <- struct{}{}:
		default: // cukup yang pertama; penuh tidak boleh menahan jawaban hub
		}
	})
	p := newFakeApp(hub.URL, acctSess{acctMail, "tok", "kunci"})
	now, done := make(chan struct{}), make(chan struct{})
	go func() { p.watch(now, 10*time.Millisecond); close(done) }()
	for range 2 { // pemeriksaan kedua: yang pertama sudah selesai dinilai
		select {
		case <-asked:
		case <-time.After(5 * time.Second):
			t.Fatal("host tidak memeriksa tokennya ke hub")
		}
	}
	if s := p.get(); s.Token != "tok" || s.Key != "kunci" {
		t.Fatalf("galat hub mengeluarkan akun: %+v", s)
	}
	mu.Lock()
	code = 401
	mu.Unlock()
	for end := time.Now().Add(5 * time.Second); p.get().Token != "" && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
	}
	close(now)
	<-done
	if s := p.get(); s != (acctSess{}) {
		t.Fatalf("token yang ditolak masih tersimpan: %+v", s)
	}
	if acctCheckEvery+acctClient.Timeout > time.Minute {
		t.Fatalf("kunci lama bisa diterima lebih dari 1 menit: tiap %v + %v", acctCheckEvery, acctClient.Timeout)
	}
}

// PC yang membuat password baru ikut dikabari hub bahwa token lamanya dicabut, sebelum token barunya sampai. PC itu
// tidak boleh keluar dari akunnya, sebentar pun.
func TestRevokeDuringOwnPasswordChange(t *testing.T) {
	_, newKey := acctSecrets(acctMail, acctPwNew)
	for action, body := range map[string]map[string]string{
		"password": {"action": "password", "password": acctPwOld, "new": acctPwNew},
		"forgot":   {"action": "forgot", "email": acctMail, "code": "123456", "new": acctPwNew},
	} {
		t.Run(action, func(t *testing.T) {
			var p *fakeApp
			dropped := make(chan struct{})
			hub := newFakeHub(t, func(w http.ResponseWriter, r *http.Request) {
				go func() { p.drop("tok-lama", "", ""); close(dropped) }()
				select {
				case <-dropped:
					t.Error("kabar hub tidak menunggu token baru")
				case <-time.After(100 * time.Millisecond):
				}
				hubSays(200, `{"email":"`+acctMail+`","token":"tok-baru"}`)(w, r)
			})
			p = newFakeApp(hub.URL, acctSess{acctMail, "tok-lama", "kunci-lama"})
			if code, out := p.post(body); code != 200 || out["loggedIn"] != true {
				t.Fatalf("%d %v", code, out)
			}
			<-dropped
			if s := p.get(); s != (acctSess{acctMail, "tok-baru", newKey}) {
				t.Fatalf("akun setelah password baru: %+v", s)
			}
		})
	}
}

// Verifikasi yang dimulai dengan kunci lama tidak bisa diselesaikan setelah kunci itu dicabut atau diganti.
func TestGateAcctKeyRevokedMidway(t *testing.T) {
	const old = "kunci-lama"
	for now, want := range map[string]string{old: "", "": "acct-none", "kunci-baru": "acct-bad"} {
		key := old
		var got []Msg
		g := newAuthGate(func() authConf { return authConf{ID: testHostID, Password: "rahasia1", AcctKey: key} },
			func(_ sender, m Msg, _ []byte) { got = append(got, m) })
		ws := &fakeWS{}
		pc := newPakeClient(testHostID, "acct", "", "X", pakeW("acct", testHostID, old), nil)
		g.connect(ws, Msg{T: "connect", SID: "s1", V: 2, Mode: "acct", Name: "X", Pake: hex.EncodeToString(pc.pA)})
		keys, ok := pc.finish(ws.last().Pake, ws.last().Conf)
		if !ok {
			t.Fatalf("bukti host: %+v", ws.last())
		}
		key = now
		g.confirm(ws, Msg{T: "pake-ok", SID: "s1", Conf: hex.EncodeToString(keys.cA)})
		if want == "" {
			if len(got) != 1 || got[0].cred.acctGone(old) || !got[0].cred.acctGone("") || !got[0].cred.acctGone("kunci-baru") {
				t.Fatalf("kunci tetap: %+v", got)
			}
		} else if r := ws.last(); r.T != "reject" || r.Reason != want || len(got) != 0 {
			t.Fatalf("kunci sekarang %q: %+v, lolos %d", now, r, len(got))
		}
	}
	// sesi yang masuk dengan password PC atau persetujuan tidak bergantung pada akun
	if newSessCred("pw", old).acctGone("") || newSessCred("ask", "").acctGone("") {
		t.Fatal("sesi tanpa kunci akun ikut dianggap dicabut")
	}
}

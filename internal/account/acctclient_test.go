package account

// Akun di sisi aplikasi (acctclient.go) lawan hub palsu yang mencatat semua yang diterimanya, dan lawan hub sungguhan:
// password asli dan kunci perangkat tidak pernah keluar dari PC, dan akun versi lama tetap punya jalan pindah.

import (
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"net/textproto"
	"net/url"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	hubpkg "fargrip/internal/hub"
	"fargrip/internal/proto"
	"fargrip/internal/testkit"
)

// Tanda baca dan huruf di luar ASCII: bentuk asli, JSON, dan URL-nya berbeda, jadi masing-masing benar-benar diperiksa.

// fakeApp = aplikasi seperti yang dipanggil halamannya; akunnya tersimpan di memori (di Windows: config.json).
type fakeApp struct {
	AcctLocal
	mu   sync.Mutex
	sess proto.AcctSess
}

func newFakeApp(hub string, sess proto.AcctSess) *fakeApp {
	p := &fakeApp{sess: sess}
	p.AcctLocal = AcctLocal{
		NewPw: &sync.Mutex{},
		Pc:    testkit.AcctPC,
		Hub:   func() (string, string) { return hub, "" },
		Edit: func(f func(*proto.AcctSess) bool) {
			p.mu.Lock()
			defer p.mu.Unlock()
			if s := p.sess; f(&s) {
				p.sess = s
			}
		},
	}
	return p
}

func (p *fakeApp) post(body map[string]string) (int, map[string]any) {
	return testkit.PageCall(p.Serve, "POST", "/api/local/account", body)
}

// check = cek berkala dasbor: apakah token masih berlaku di hub.
func (p *fakeApp) check() (int, map[string]any) {
	return testkit.PageCall(p.Serve, "GET", "/api/local/account?check=1", nil)
}

// devs = daftar mesin akun untuk dasbor (GET, tiap 4 detik), atau menghapus satu mesin dari akun (POST).
func (p *fakeApp) devs(method string, body map[string]string) (int, map[string]any) {
	return testkit.PageCall(p.Devices, method, "/api/local/account/devices", body)
}

func TestLeakedFindsEncodings(t *testing.T) {
	for name, s := range map[string]string{
		"asli": "x" + testkit.AcctPwOld + "y", "url": "/a?p=" + url.QueryEscape(testkit.AcctPwOld), "hex": hex.EncodeToString([]byte("ab" + testkit.AcctPwOld)),
		"basic":  base64.StdEncoding.EncodeToString([]byte(testkit.AcctMail + ":" + testkit.AcctPwOld + "z")),
		"basic1": base64.URLEncoding.EncodeToString([]byte("a" + testkit.AcctPwOld)), "basic2": base64.StdEncoding.EncodeToString([]byte("ab" + testkit.AcctPwOld + "cd")),
	} {
		if testkit.Leaked(s, testkit.AcctPwNew, testkit.AcctPwOld) == "" {
			t.Errorf("%s: tidak ketahuan", name)
		}
		if e := testkit.Leaked(s, testkit.AcctPwNew); e != "" {
			t.Errorf("%s: password lain dikira bocor: %s", name, e)
		}
	}
}

// Hub yang menolak dulu mendapat password asli: masuk yang dijawab 401 diulang dengan password asli, begitu juga ganti
// password dan hapus akun yang dijawab 403 bila PC itu belum punya kunci akun. Sekarang setiap permintaan persis berisi
// nilai turunan, dan penolakan apa pun tidak memicu percobaan kedua.
func TestAcctRawPasswordNeverSent(t *testing.T) {
	oldAuth, oldKey := proto.AcctSecrets(testkit.AcctMail, testkit.AcctPwOld)
	newAuth, newKey := proto.AcctSecrets(testkit.AcctMail, testkit.AcctPwNew)
	answers := map[string]http.HandlerFunc{
		"401":             testkit.HubSays(401, `{"error":"Email atau password salah"}`),
		"403":             testkit.HubSays(403, `{"error":"Password lama salah"}`),
		"403 tanpa JSON":  testkit.HubSays(403, `<h1>Forbidden</h1>`),
		"500":             testkit.HubSays(500, ""),
		"200 tanpa token": testkit.HubSays(200, `{}`),
		"307": func(w http.ResponseWriter, r *http.Request) { // isi permintaan dikirim ulang ke alamat pilihan hub
			if r.URL.Path == "/lain" {
				w.WriteHeader(401)
				return
			}
			http.Redirect(w, r, "/lain", http.StatusTemporaryRedirect)
		},
	}
	noKey, withKey := proto.AcctSess{Email: testkit.AcctMail, Token: "tok-uji", Key: ""}, proto.AcctSess{Email: testkit.AcctMail, Token: "tok-uji", Key: oldKey}
	for _, c := range []struct {
		name, action, code string
		sess               proto.AcctSess
		want               map[string]string // satu-satunya isi yang boleh diterima hub
	}{
		{"masuk", "login", "", proto.AcctSess{}, map[string]string{"email": testkit.AcctMail, "password": oldAuth, "id": testkit.AcctPC}},
		{"daftar", "register", "", proto.AcctSess{}, map[string]string{"email": testkit.AcctMail, "password": oldAuth, "id": testkit.AcctPC}},
		{"ganti password", "password", "", withKey, map[string]string{"password": oldAuth, "new": newAuth, "id": testkit.AcctPC}},
		{"ganti password, PC tanpa kunci akun", "password", "", noKey, map[string]string{"password": oldAuth, "new": newAuth, "id": testkit.AcctPC}},
		{"hapus akun", "delete", "", withKey, map[string]string{"password": oldAuth}},
		{"hapus akun, PC tanpa kunci akun", "delete", "", noKey, map[string]string{"password": oldAuth}},
		{"minta kode lupa password", "forgot", "", proto.AcctSess{}, map[string]string{"email": testkit.AcctMail}},
		{"lupa password", "forgot", "123456", proto.AcctSess{}, map[string]string{"email": testkit.AcctMail, "code": "123456", "new": newAuth, "id": testkit.AcctPC}},
	} {
		for ans, answer := range answers {
			t.Run(c.name+"/"+ans, func(t *testing.T) {
				t.Parallel()
				hub := testkit.NewFakeHub(t, answer)
				app := newFakeApp(hub.URL, c.sess)
				// halaman mengisi semua kolom: yang tidak perlu untuk aksi itu juga tidak boleh diteruskan
				app.post(map[string]string{"action": c.action, "email": testkit.AcctMail, "password": testkit.AcctPwOld, "new": testkit.AcctPwNew, "code": c.code})
				reqs := hub.Take()
				if want := map[bool]int{false: 1, true: 2}[ans == "307"]; len(reqs) != want {
					t.Errorf("%d permintaan ke hub, harusnya %d", len(reqs), want)
				}
				for _, q := range reqs {
					if e := testkit.Leaked(q.Raw, testkit.AcctPwOld, testkit.AcctPwNew, oldKey, newKey); e != "" {
						t.Errorf("%s memuat %s", q.Path, e)
					}
					if !reflect.DeepEqual(q.Body, c.want) {
						t.Errorf("%s berisi %v, yang boleh hanya %v", q.Path, q.Body, c.want)
					}
				}
			})
		}
	}
}

// 401 saat masuk selalu "Email atau password salah" dengan kalimat yang sama, apa pun kata hub: halaman tidak pernah tahu
// apakah email itu terdaftar atau akunnya dari versi lama. Begitu juga password sekarang yang ditolak.
func TestAcctRejectedMessage(t *testing.T) {
	for _, said := range []string{`{"error":"Email atau password salah"}`, `{"error":"Akun versi lama"}`, `{"error":"Email tidak terdaftar"}`, ""} {
		app := newFakeApp(testkit.NewFakeHub(t, testkit.HubSays(401, said)).URL, proto.AcctSess{})
		code, out := app.post(map[string]string{"action": "login", "email": testkit.AcctMail, "password": testkit.AcctPwOld})
		if code != 401 || out["error"] != AcctBadLogin || app.sess != (proto.AcctSess{}) {
			t.Errorf("hub bilang %q: %d %v, tersimpan %+v", said, code, out, app.sess)
		}
	}
	if !strings.HasPrefix(AcctBadLogin, "Email atau password salah.") || !strings.Contains(AcctBadLogin, "Lupa password") {
		t.Errorf("pesan masuk: %s", AcctBadLogin)
	}
	for _, action := range []string{"password", "delete"} {
		sess := proto.AcctSess{Email: testkit.AcctMail, Token: "tok-uji", Key: ""}
		app := newFakeApp(testkit.NewFakeHub(t, testkit.HubSays(403, `{"error":"Password salah"}`)).URL, sess)
		code, out := app.post(map[string]string{"action": action, "password": testkit.AcctPwOld, "new": testkit.AcctPwNew})
		if code != 403 || out["error"] != AcctBadPw || app.sess != sess {
			t.Errorf("%s: %d %v, tersimpan %+v", action, code, out, app.sess)
		}
	}
	// 403 dari proxy di depan hub (tanpa JSON hub) bukan berarti password salah; 404 = hub lama tanpa fitur itu
	app := newFakeApp(testkit.NewFakeHub(t, testkit.HubSays(403, "<h1>Forbidden</h1>")).URL, proto.AcctSess{Email: testkit.AcctMail, Token: "tok-uji", Key: ""})
	if _, out := app.post(map[string]string{"action": "delete", "password": testkit.AcctPwOld}); out["error"] != "Server menolak permintaan (Forbidden)" {
		t.Errorf("403 dari proxy: %v", out)
	}
	app = newFakeApp(testkit.NewFakeHub(t, http.NotFound).URL, proto.AcctSess{})
	for action, want := range map[string]string{"login": "belum mendukung akun", "forgot": "belum mendukung lupa password"} {
		if code, out := app.post(map[string]string{"action": action, "email": testkit.AcctMail, "password": testkit.AcctPwOld}); code != 404 || !strings.Contains(fmt.Sprint(out["error"]), want) {
			t.Errorf("%s di hub lama: %d %v", action, code, out)
		}
	}
}

// fakeSMTP menerima email dari hub (mail.go); isi tiap email masuk ke msgs.
func fakeSMTP(t *testing.T) (*hubpkg.Mailer, chan string) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	msgs := make(chan string, 8)
	serve := func(nc net.Conn) {
		c := textproto.NewConn(nc)
		defer c.Close()
		c.PrintfLine("220 uji")
		for {
			line, err := c.ReadLine()
			if err != nil {
				return
			}
			switch verb, _, _ := strings.Cut(strings.ToUpper(line), " "); verb {
			case "DATA":
				c.PrintfLine("354 lanjut")
				b, _ := c.ReadDotBytes()
				msgs <- string(b)
				c.PrintfLine("250 ok")
			case "QUIT":
				c.PrintfLine("221 selesai")
				return
			default:
				c.PrintfLine("250 ok")
			}
		}
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go serve(c)
		}
	}()
	m, err := hubpkg.ParseMailer(ln.Addr().String() + "|||FarGrip <noreply@contoh.id>")
	if err != nil {
		t.Fatal(err)
	}
	return m, msgs
}

// realHub = hub sungguhan dengan akun dan email, di belakang pencatat permintaan.
func realHub(t *testing.T) (*testkit.FakeHub, *hubpkg.AccountStore, func() string) {
	mail, msgs := fakeSMTP(t)
	hub := hubpkg.NewHub(nil)
	if err := hub.EnableAccounts(filepath.Join(t.TempDir(), "acc.json"), mail); err != nil {
		t.Fatal(err)
	}
	code := func() string { // kode dari email terakhir, yang menyusul jawaban hub
		t.Helper()
		select {
		case m := <-msgs:
			id := regexp.MustCompile(`akun FarGrip Anda: (\d{6})\b`).FindStringSubmatchIndex(m)
			en := regexp.MustCompile(`FarGrip account password: (\d{6})\b`).FindStringSubmatchIndex(m)
			if id != nil && en != nil && en[0] < id[0] && m[id[2]:id[3]] == m[en[2]:en[3]] && regexp.MustCompile(`(?m)^Subject: FarGrip password code / .*password FarGrip`).MatchString(m) {
				return m[id[2]:id[3]] // bahasa Inggris dulu, lalu Indonesia, dengan kode yang sama
			}
			t.Fatalf("email tanpa kode, atau tidak dalam kedua bahasa: %s", m)
		case <-time.After(5 * time.Second):
			t.Fatal("hub tidak mengirim email")
		}
		return ""
	}
	return testkit.NewFakeHub(t, hub.Handler().ServeHTTP), hub.Accts, code
}

// hubPost = permintaan akun langsung ke hub, seperti aplikasi versi lama.
func hubPost(t *testing.T, hub, path, token string, body map[string]string) (int, map[string]any) {
	t.Helper()
	var out map[string]any
	code, err := proto.AcctDo("POST", hub, path, body, token, &out)
	if err != nil {
		t.Fatal(err)
	}
	return code, out
}

// Akun yang dibuat aplikasi versi lama (hub menyimpan hash password aslinya): ditolak persis seperti password salah, juga
// di PC yang masih masuk sejak versi lama, lalu lupa password memindahkannya ke bentuk turunan dan sejak itu semuanya
// seperti akun biasa.
func TestAcctOldAccountMovesThroughReset(t *testing.T) {
	t.Parallel()
	hub, st, mailCode := realHub(t)
	code, out := hubPost(t, hub.URL, "register", "", map[string]string{"email": testkit.AcctMail, "password": testkit.AcctPwOld})
	oldTok, _ := out["token"].(string)
	if code != 200 || oldTok == "" {
		t.Fatalf("daftar versi lama: %d %v", code, out)
	}
	if auth, _ := proto.AcctSecrets(testkit.AcctMail, testkit.AcctPwOld); !st.CheckPw(testkit.AcctMail, testkit.AcctPwOld) || st.CheckPw(testkit.AcctMail, auth) {
		t.Fatal("akun uji harus tersimpan dalam bentuk lama")
	}
	hub.Take() // yang di atas dari aplikasi lama; mulai sini semuanya dari aplikasi sekarang
	login := func(p *fakeApp, email, pw string) (int, map[string]any) {
		return p.post(map[string]string{"action": "login", "email": email, "password": pw})
	}

	// PC yang belum masuk: akun lama, dan email yang tidak terdaftar, dijawab sama
	fresh := newFakeApp(hub.URL, proto.AcctSess{})
	code, out = login(fresh, testkit.AcctMail, testkit.AcctPwOld)
	if code != 401 || out["error"] != AcctBadLogin {
		t.Fatalf("masuk ke akun lama: %d %v", code, out)
	}
	if c, o := login(fresh, "tidak.ada@contoh.id", testkit.AcctPwOld); c != code || !reflect.DeepEqual(o, out) {
		t.Fatalf("email yang tidak terdaftar dijawab lain: %d %v", c, o)
	}
	// PC yang masih masuk sejak versi lama (tanpa kunci akun): password yang benar pun ditolak, tapi ia tetap masuk
	pc := newFakeApp(hub.URL, proto.AcctSess{Email: testkit.AcctMail, Token: oldTok, Key: ""})
	for _, action := range []string{"password", "delete"} {
		if code, out = pc.post(map[string]string{"action": action, "password": testkit.AcctPwOld, "new": testkit.AcctPwNew}); code != 403 || out["error"] != AcctBadPw {
			t.Fatalf("%s akun lama: %d %v", action, code, out)
		}
	}
	if _, out = pc.check(); out["loggedIn"] != true || out["hasKey"] != false {
		t.Fatalf("setelah ditolak: %v", out)
	}
	// lupa password dari PC itu, tanpa keluar dari akun dulu
	if code, out = pc.post(map[string]string{"action": "forgot", "email": testkit.AcctMail}); code != 200 || out["sent"] != true || pc.sess.Token != oldTok {
		t.Fatalf("minta kode: %d %v", code, out)
	}
	code, out = pc.post(map[string]string{"action": "forgot", "email": " Pemilik@Contoh.ID ", "code": mailCode(), "new": testkit.AcctPwNew})
	newAuth, newKey := proto.AcctSecrets(testkit.AcctMail, testkit.AcctPwNew)
	if code != 200 || out["loggedIn"] != true || out["hasKey"] != true || pc.sess.Email != testkit.AcctMail || pc.sess.Key != newKey {
		t.Fatalf("password baru: %d %v, tersimpan %+v", code, out, pc.sess)
	}
	if !st.CheckPw(testkit.AcctMail, newAuth) || st.CheckPw(testkit.AcctMail, testkit.AcctPwNew) || st.CheckPw(testkit.AcctMail, testkit.AcctPwOld) {
		t.Fatal("setelah lupa password, hub harus menyimpan bentuk turunan saja")
	}
	if st.Who(oldTok) != "" {
		t.Fatal("token dari versi lama masih berlaku")
	}
	if code, out = login(fresh, testkit.AcctMail, testkit.AcctPwNew); code != 200 || fresh.sess.Key != newKey {
		t.Fatalf("PC lain masuk dengan password baru: %d %v", code, out)
	}
	if code, _ = login(newFakeApp(hub.URL, proto.AcctSess{}), testkit.AcctMail, testkit.AcctPwOld); code != 401 {
		t.Fatalf("password lama masih diterima: %d", code)
	}
	for _, q := range hub.Take() {
		if e := testkit.Leaked(q.Raw, testkit.AcctPwOld, testkit.AcctPwNew, newKey); e != "" {
			t.Errorf("%s memuat %s", q.Path, e)
		}
	}
}

// Password baru dibuat di PC yang masih masuk (menu akun) selagi dasbornya bertanya ke hub dengan token lama. Hub sudah
// mencabut token itu dan menjawab 401, tetapi jawabannya baru sampai setelah sesi barunya tersimpan. Dulu jawaban itu
// menghapus sesi yang baru, jadi PC yang baru saja membuat password baru keluar lagi dari akunnya.
func TestAcctLateRefusalKeepsNewSession(t *testing.T) {
	t.Parallel()
	_, newKey := proto.AcctSecrets(testkit.AcctMail, testkit.AcctPwNew)
	type reply struct {
		code int
		out  map[string]any
	}
	for _, c := range []struct {
		name, path string
		ask        func(*fakeApp) (int, map[string]any)
		want       any // yang dilihat halaman: status akun, atau ID mesin di daftarnya
	}{
		{"status akun", "/api/account/me", (*fakeApp).check, map[string]any{"loggedIn": true, "email": testkit.AcctMail, "hasKey": true}},
		{"daftar mesin", "/api/account/devices", func(p *fakeApp) (int, map[string]any) { return p.devs("GET", nil) }, []any{"111222333", "444555666"}},
		{"hapus mesin", "/api/account/devices", func(p *fakeApp) (int, map[string]any) {
			return p.devs("POST", map[string]string{"id": "444555666"})
		}, []any{"111222333"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			hub, st, mailCode := realHub(t)
			// seperti aplikasi versi lama
			_, out := hubPost(t, hub.URL, "register", "", map[string]string{"email": testkit.AcctMail, "password": testkit.AcctPwOld})
			oldTok, _ := out["token"].(string)
			st.TouchDevice(testkit.AcctMail, "111222333", "PC-INI", oldTok, nil)
			st.TouchDevice(testkit.AcctMail, "444555666", "PC-LAIN", oldTok, nil)
			asked, released := make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(released) })
			defer release() // juga saat tes gagal di tengah jalan: hub palsu menunggu permintaannya selesai sebelum ditutup
			slow := testkit.NewFakeHub(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == c.path && hubpkg.Bearer(r) == oldTok {
					close(asked)
					<-released
				}
				hub.Config.Handler.ServeHTTP(w, r)
			})
			pc := newFakeApp(slow.URL, proto.AcctSess{Email: testkit.AcctMail, Token: oldTok, Key: ""})
			got := make(chan reply, 1)
			go func() { code, out := c.ask(pc); got <- reply{code, out} }()
			select {
			case <-asked:
			case r := <-got:
				t.Fatalf("dijawab tanpa bertanya ke hub: %+v", r)
			}
			pc.post(map[string]string{"action": "forgot", "email": testkit.AcctMail})
			code, out := pc.post(map[string]string{"action": "forgot", "email": testkit.AcctMail, "code": mailCode(), "new": testkit.AcctPwNew})
			release()
			if code != 200 || out["loggedIn"] != true || st.Who(oldTok) != "" {
				t.Fatalf("password baru: %d %v, token lama milik %q", code, out, st.Who(oldTok))
			}
			r := <-got
			if s := pc.Get(); s.Email != testkit.AcctMail || s.Key != newKey || st.Who(s.Token) != testkit.AcctMail {
				t.Fatalf("sesi baru hilang karena penolakan token lama: tersimpan %+v, halaman mendapat %+v", s, r)
			}
			seen := any(r.out)
			if devs, ok := r.out["devices"].([]any); ok {
				ids := []any{}
				for _, d := range devs {
					ids = append(ids, d.(map[string]any)["id"])
				}
				seen = ids
			}
			if r.code != 200 || !reflect.DeepEqual(seen, c.want) {
				t.Fatalf("halaman mendapat %d %v, harusnya %v", r.code, r.out, c.want)
			}
		})
	}
}

// Alur akun biasa di hub sungguhan: daftar, tiga PC dengan kunci yang sama, ganti password (PC lain ikut keluar), hapus akun.
func TestAcctClientWithHub(t *testing.T) {
	t.Parallel()
	hub, _, _ := realHub(t)
	_, oldKey := proto.AcctSecrets(testkit.AcctMail, testkit.AcctPwOld)
	_, newKey := proto.AcctSecrets(testkit.AcctMail, testkit.AcctPwNew)
	a, b, c := newFakeApp(hub.URL, proto.AcctSess{}), newFakeApp(hub.URL, proto.AcctSess{}), newFakeApp(hub.URL, proto.AcctSess{})
	page := func(p *fakeApp, want int, body map[string]string) map[string]any {
		t.Helper()
		code, out := p.post(body)
		if code != want {
			t.Fatalf("%s: %d %v, harusnya %d", body["action"], code, out, want)
		}
		return out
	}
	out := page(a, 200, map[string]string{"action": "register", "email": " Pemilik@Contoh.ID", "password": testkit.AcctPwOld})
	if !reflect.DeepEqual(out, map[string]any{"loggedIn": true, "email": testkit.AcctMail, "hasKey": true}) || a.sess.Key != oldKey {
		t.Fatalf("setelah daftar: %v, tersimpan %+v", out, a.sess)
	}
	page(b, 200, map[string]string{"action": "login", "email": testkit.AcctMail, "password": testkit.AcctPwOld})
	page(c, 200, map[string]string{"action": "login", "email": testkit.AcctMail, "password": testkit.AcctPwOld})
	if b.sess.Key != a.sess.Key || b.sess.Token == a.sess.Token {
		t.Fatal("dua PC satu akun: kunci harus sama, token sendiri-sendiri")
	}
	wa, wb := page(a, 200, map[string]string{"action": "pakew", "id": "111 222 333"})["w"], page(b, 200, map[string]string{"action": "pakew", "id": "111222333"})["w"]
	if wa == "" || wa != wb || wa != proto.PakeWHex("acct", "111222333", oldKey) {
		t.Fatalf("bukti akun yang sama: %v lawan %v", wa, wb)
	}
	was := a.sess
	if page(a, 403, map[string]string{"action": "password", "password": testkit.AcctPwNew, "new": testkit.AcctPwNew}); a.sess != was {
		t.Fatal("password sekarang yang salah mengubah akun tersimpan")
	}
	page(a, 200, map[string]string{"action": "password", "password": testkit.AcctPwOld, "new": testkit.AcctPwNew})
	if a.sess.Token == was.Token || a.sess.Key != newKey || a.sess.Email != testkit.AcctMail {
		t.Fatalf("setelah ganti password: %+v", a.sess)
	}
	if _, out := a.check(); out["loggedIn"] != true {
		t.Fatal("PC yang mengganti password ikut keluar")
	}
	if _, out := b.check(); out["loggedIn"] != false || b.sess != (proto.AcctSess{}) {
		t.Fatalf("PC lain harus keluar setelah password diganti: %+v", b.sess)
	}
	// yang dasbornya sedang terbuka mengetahuinya dari cek daftar mesin; sesudah itu ia tidak bertanya ke hub lagi
	gone := map[string]any{"devices": []any{}, "loggedIn": false}
	if _, out := c.devs("GET", nil); !reflect.DeepEqual(out, gone) || c.sess != (proto.AcctSess{}) {
		t.Fatalf("daftar mesin dengan token yang dicabut: %v, tersimpan %+v", out, c.sess)
	}
	hub.Take()
	if _, out := c.devs("GET", nil); !reflect.DeepEqual(out, gone) || len(hub.Take()) != 0 {
		t.Fatalf("daftar mesin tanpa akun: %v", out)
	}
	if code, out := a.devs("GET", nil); code != 200 || !reflect.DeepEqual(out, map[string]any{"devices": []any{}, "guards": []any{}}) {
		t.Fatalf("daftar mesin akun yang masih masuk: %d %v", code, out)
	}
	// proses hub mati di belakang proxy-nya: galat, bukan daftar kosong, supaya halaman tetap memakai daftar terakhirnya
	dead := testkit.NewFakeHub(t, testkit.HubSays(http.StatusBadGateway, "<html>502</html>"))
	if code, out := newFakeApp(dead.URL, a.sess).devs("GET", nil); code != 502 || out["error"] == nil || out["devices"] != nil {
		t.Fatalf("daftar mesin saat proxy hub menjawab 502: %d %v", code, out)
	}
	// hub menolak menghapus sebuah mesin: halaman tidak boleh mengira mesinnya sudah keluar dari akun
	if code, out := a.devs("POST", map[string]string{"id": "bukan ID"}); code != 502 || out["error"] == nil {
		t.Fatalf("mesin yang gagal dihapus: %d %v", code, out)
	}
	page(b, 401, map[string]string{"action": "password", "password": testkit.AcctPwNew, "new": testkit.AcctPwOld}) // belum masuk akun
	page(b, 200, map[string]string{"action": "login", "email": testkit.AcctMail, "password": testkit.AcctPwNew})
	page(b, 200, map[string]string{"action": "logout"})
	if b.sess != (proto.AcctSess{}) || page(b, 200, map[string]string{"action": "pakew", "id": "111222333"})["w"] != "" {
		t.Fatalf("setelah keluar: %+v", b.sess)
	}
	page(a, 200, map[string]string{"action": "delete", "password": testkit.AcctPwNew})
	if a.sess != (proto.AcctSess{}) {
		t.Fatalf("setelah hapus akun: %+v", a.sess)
	}
	page(a, 401, map[string]string{"action": "login", "email": testkit.AcctMail, "password": testkit.AcctPwNew})
	page(a, 400, map[string]string{"action": "register", "email": testkit.AcctMail, "password": "pendek"})
	page(a, 400, map[string]string{"action": "tidak-ada"})

	// hub mati: tetap masuk, dan tiap jenis aksi memberi tahu bahwa server tidak terjangkau
	hub.Close()
	a.sess = proto.AcctSess{Email: testkit.AcctMail, Token: "tok-uji", Key: newKey}
	if _, out := a.check(); out["loggedIn"] != true {
		t.Fatal("hub tak terjangkau membuat PC ini keluar dari akun")
	}
	if code, out := a.devs("GET", nil); code != 502 || out["error"] == nil || a.sess.Token == "" {
		t.Fatalf("daftar mesin saat hub mati: %d %v, tersimpan %+v", code, out, a.sess)
	}
	for _, action := range []string{"login", "password", "forgot"} {
		if out := page(a, 502, map[string]string{"action": action, "email": testkit.AcctMail, "password": testkit.AcctPwNew, "new": testkit.AcctPwOld}); out["error"] != acctNoHub {
			t.Errorf("%s saat hub mati: %v", action, out)
		}
	}
}

// Lupa password bertahap: kodenya diperiksa dulu, lalu password barunya dikirim dengan tiketnya, tanpa kode itu lagi. Hub sebelum 0.3.2
// belum mengenal pemeriksaannya dan menerima kodenya bersama password barunya, seperti dulu.
func TestAcctResetSteps(t *testing.T) {
	t.Parallel()
	newAuth, newKey := proto.AcctSecrets(testkit.AcctMail, testkit.AcctPwNew)
	for name, old := range map[string]bool{"hub ini": false, "hub sebelum 0.3.2": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			hub, st, mailCode := realHub(t)
			hubPost(t, hub.URL, "register", "", map[string]string{"email": testkit.AcctMail, "password": testkit.AcctPwOld})
			front := testkit.NewFakeHub(t, func(w http.ResponseWriter, r *http.Request) {
				if old && r.URL.Path == "/api/account/forgot/check" {
					http.NotFound(w, r)
					return
				}
				hub.Config.Handler.ServeHTTP(w, r)
			})
			pc := newFakeApp(front.URL, proto.AcctSess{})
			forgot := func(kv ...string) (int, map[string]any) {
				return pc.post(testkit.With(map[string]string{"action": "forgot", "email": testkit.AcctMail}, kv...))
			}
			if code, out := forgot(); code != 200 || out["sent"] != true {
				t.Fatalf("minta kode: %d %v", code, out)
			}
			mail := mailCode()
			last := []string{"code", mail}
			if old {
				if code, out := forgot("code", mail); code != 200 || !reflect.DeepEqual(out, map[string]any{"later": true}) {
					t.Fatalf("hub yang belum bisa memeriksanya: %d %v", code, out)
				}
				if code, out := forgot("code", "000000", "new", testkit.AcctPwNew); code != 400 || !strings.Contains(fmt.Sprint(out["error"]), "Kode salah") {
					t.Fatalf("kode salah di akhir: %d %v", code, out)
				}
			} else {
				if code, out := forgot("code", "000000"); code != 400 || out["why"] != "code" || !strings.Contains(fmt.Sprint(out["error"]), "Kode salah") {
					t.Fatalf("kode salah: %d %v", code, out)
				}
				code, out := forgot("code", mail)
				pass, _ := out["reset"].(string)
				if code != 200 || pass == "" || pc.sess != (proto.AcctSess{}) {
					t.Fatalf("kode benar: %d %v, tersimpan %+v", code, out, pc.sess)
				}
				if code, out := forgot("reset", "bukan-tiketnya", "new", testkit.AcctPwNew); code != 410 || out["why"] != "late" {
					t.Fatalf("tiket karangan: %d %v", code, out)
				}
				last = []string{"reset", pass}
			}
			if code, out := forgot(append(last, "new", "pendek")...); code != 400 || out["error"] == nil {
				t.Fatalf("password pendek: %d %v", code, out)
			}
			front.Take()
			code, out := forgot(append(last, "new", testkit.AcctPwNew)...)
			if code != 200 || out["loggedIn"] != true || out["hasKey"] != true || pc.sess.Key != newKey || !st.CheckPw(testkit.AcctMail, newAuth) {
				t.Fatalf("password baru: %d %v, tersimpan %+v", code, out, pc.sess)
			}
			want := map[string]string{"email": testkit.AcctMail, last[0]: last[1], "new": newAuth, "id": testkit.AcctPC}
			if reqs := front.Take(); len(reqs) != 1 || !reflect.DeepEqual(reqs[0].Body, want) || testkit.Leaked(reqs[0].Raw, testkit.AcctPwNew, newKey) != "" {
				t.Errorf("yang dikirim: %+v, yang boleh hanya %v", reqs, want)
			}
		})
	}
}

// Hub sekarang tetap melayani aplikasi lama: yang mengirim password asli di semua permintaan, dan yang mengirim nilai
// turunan tetapi memindahkan akun lama sendiri setelah 401.
func TestHubServesOldApps(t *testing.T) {
	t.Parallel()
	hub, st, mailCode := realHub(t)
	post := func(want int, path, token string, body map[string]string) string {
		t.Helper()
		code, out := hubPost(t, hub.URL, path, token, body)
		if code != want {
			t.Fatalf("%s: %d %v, harusnya %d", path, code, out, want)
		}
		tok, _ := out["token"].(string)
		return tok
	}
	// sebelum commit 94b4bc7 (15 Des 2026)
	post(200, "register", "", map[string]string{"email": testkit.AcctMail, "password": testkit.AcctPwOld})
	tok := post(200, "login", "", map[string]string{"email": testkit.AcctMail, "password": testkit.AcctPwOld})
	tok = post(200, "password", tok, map[string]string{"password": testkit.AcctPwOld, "new": testkit.AcctPwNew})
	post(200, "me", tok, nil)
	post(200, "forgot", "", map[string]string{"email": testkit.AcctMail, "code": "", "new": ""})
	tok = post(200, "forgot", "", map[string]string{"email": testkit.AcctMail, "code": mailCode(), "new": testkit.AcctPwOld})
	post(200, "delete", tok, map[string]string{"password": testkit.AcctPwOld, "new": ""})
	// versi sesudahnya, dengan akun yang dibuat versi pertama
	const mail2 = "kedua@contoh.id"
	auth, _ := proto.AcctSecrets(mail2, testkit.AcctPwOld)
	post(200, "register", "", map[string]string{"email": mail2, "password": testkit.AcctPwOld})
	post(401, "login", "", map[string]string{"email": mail2, "password": auth})
	tok = post(200, "login", "", map[string]string{"email": mail2, "password": testkit.AcctPwOld})
	post(200, "password", tok, map[string]string{"password": testkit.AcctPwOld, "new": auth})
	if !st.CheckPw(mail2, auth) || st.CheckPw(mail2, testkit.AcctPwOld) {
		t.Fatal("pemindahan akun oleh aplikasi lama tidak jalan")
	}
	tok = post(200, "login", "", map[string]string{"email": mail2, "password": auth})
	post(200, "delete", tok, map[string]string{"password": auth, "new": ""})
}

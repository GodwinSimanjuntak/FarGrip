package main

// Akun di sisi aplikasi (acctclient.go) lawan hub palsu yang mencatat semua yang diterimanya, dan lawan hub sungguhan:
// password asli dan kunci perangkat tidak pernah keluar dari PC, dan akun versi lama tetap punya jalan pindah.

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/textproto"
	"net/url"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	utf16pkg "unicode/utf16" // di Windows paket ini sudah punya fungsi bernama utf16
)

// Tanda baca dan huruf di luar ASCII: bentuk asli, JSON, dan URL-nya berbeda, jadi masing-masing benar-benar diperiksa.
const (
	acctMail  = "pemilik@contoh.id"
	acctPC    = "111222333"
	acctPwOld = `Rahasia "lama" & <ñ>/+% 2026`
	acctPwNew = `Rahasia 'baru' & <é>\+% 2027`
)

type hubReq struct {
	path string
	raw  string            // baris permintaan, header, dan isi seperti yang diterima hub
	body map[string]string // isi JSON-nya, tanpa kolom kosong
}

// fakeHub mencatat setiap permintaan, lalu menyerahkannya ke answer.
type fakeHub struct {
	*httptest.Server
	mu   sync.Mutex
	reqs []hubReq
}

func newFakeHub(t *testing.T, answer http.HandlerFunc) *fakeHub {
	f := &fakeHub{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := httputil.DumpRequest(r, true)
		q := hubReq{path: r.URL.Path, raw: string(raw)}
		if _, body, ok := strings.Cut(q.raw, "\r\n\r\n"); ok && body != "" {
			if err := json.Unmarshal([]byte(body), &q.body); err != nil {
				t.Errorf("isi permintaan %s bukan JSON berisi teks: %v", q.path, err)
			}
			maps.DeleteFunc(q.body, func(_, v string) bool { return v == "" })
		}
		f.mu.Lock()
		f.reqs = append(f.reqs, q)
		n := len(f.reqs)
		f.mu.Unlock()
		r.RemoteAddr = fmt.Sprintf("198.51.100.%d:5000", n%250+1) // batas percobaan per IP hub bukan yang diuji di sini
		answer(w, r)
	}))
	t.Cleanup(f.Close)
	return f
}

// take = permintaan yang masuk sejak take terakhir.
func (f *fakeHub) take() []hubReq {
	f.mu.Lock()
	defer f.mu.Unlock()
	q := f.reqs
	f.reqs = nil
	return q
}

func hubSays(code int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(code)
		w.Write([]byte(body))
	}
}

// fakeApp = aplikasi seperti yang dipanggil halamannya; akunnya tersimpan di memori (di Windows: config.json).
type fakeApp struct {
	acctLocal
	mu   sync.Mutex
	sess acctSess
}

func newFakeApp(hub string, sess acctSess) *fakeApp {
	p := &fakeApp{sess: sess}
	p.acctLocal = acctLocal{
		newPw: &sync.Mutex{},
		pc:    acctPC,
		hub:   func() (string, string) { return hub, "" },
		edit: func(f func(*acctSess) bool) {
			p.mu.Lock()
			defer p.mu.Unlock()
			if s := p.sess; f(&s) {
				p.sess = s
			}
		},
	}
	return p
}

func pageCall(h http.HandlerFunc, method, target string, body map[string]string) (int, map[string]any) {
	b, _ := json.Marshal(body)
	w := httptest.NewRecorder()
	h(w, httptest.NewRequest(method, target, strings.NewReader(string(b))))
	var out map[string]any
	json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func (p *fakeApp) post(body map[string]string) (int, map[string]any) {
	return pageCall(p.serve, "POST", "/api/local/account", body)
}

// check = cek berkala dasbor: apakah token masih berlaku di hub.
func (p *fakeApp) check() (int, map[string]any) {
	return pageCall(p.serve, "GET", "/api/local/account?check=1", nil)
}

// devs = daftar mesin akun untuk dasbor (GET, tiap 4 detik), atau menghapus satu mesin dari akun (POST).
func (p *fakeApp) devs(method string, body map[string]string) (int, map[string]any) {
	return pageCall(p.devices, method, "/api/local/account/devices", body)
}

// leaked = nama bentuk (asli atau tersandi) salah satu rahasia yang ada di dalam s; "" = tidak ada.
func leaked(s string, secrets ...string) string {
	s = strings.ToLower(s)
	for i, secret := range secrets {
		rev := []rune(secret)
		slices.Reverse(rev)
		js, _ := json.Marshal(secret)
		var wide []byte
		for _, u := range utf16pkg.Encode([]rune(secret)) {
			wide = append(wide, byte(u), byte(u>>8))
		}
		forms := map[string]string{
			"asli": secret, "terbalik": string(rev), "JSON": string(js[1 : len(js)-1]), "UTF-16": string(wide),
			"URL": url.QueryEscape(secret), "path URL": url.PathEscape(secret), "HTML": html.EscapeString(secret),
			"hex": hex.EncodeToString([]byte(secret)),
		}
		for off := 0; off < 3; off++ { // base64 di posisi mana pun dalam teks yang lebih panjang
			for name, enc := range map[string]*base64.Encoding{"base64": base64.RawStdEncoding, "base64 URL": base64.RawURLEncoding} {
				e := enc.EncodeToString(append(make([]byte, off), secret...))
				forms[fmt.Sprintf("%s +%d", name, off)] = e[off+min(off, 1) : len(e)-1]
			}
		}
		for name, form := range forms {
			if strings.Contains(s, strings.ToLower(form)) {
				return fmt.Sprintf("rahasia ke-%d (%s)", i+1, name)
			}
		}
	}
	return ""
}

func TestLeakedFindsEncodings(t *testing.T) {
	for name, s := range map[string]string{
		"asli": "x" + acctPwOld + "y", "url": "/a?p=" + url.QueryEscape(acctPwOld), "hex": hex.EncodeToString([]byte("ab" + acctPwOld)),
		"basic":  base64.StdEncoding.EncodeToString([]byte(acctMail + ":" + acctPwOld + "z")),
		"basic1": base64.URLEncoding.EncodeToString([]byte("a" + acctPwOld)), "basic2": base64.StdEncoding.EncodeToString([]byte("ab" + acctPwOld + "cd")),
	} {
		if leaked(s, acctPwNew, acctPwOld) == "" {
			t.Errorf("%s: tidak ketahuan", name)
		}
		if e := leaked(s, acctPwNew); e != "" {
			t.Errorf("%s: password lain dikira bocor: %s", name, e)
		}
	}
}

// Hub yang menolak dulu mendapat password asli: masuk yang dijawab 401 diulang dengan password asli, begitu juga ganti
// password dan hapus akun yang dijawab 403 bila PC itu belum punya kunci akun. Sekarang setiap permintaan persis berisi
// nilai turunan, dan penolakan apa pun tidak memicu percobaan kedua.
func TestAcctRawPasswordNeverSent(t *testing.T) {
	oldAuth, oldKey := acctSecrets(acctMail, acctPwOld)
	newAuth, newKey := acctSecrets(acctMail, acctPwNew)
	answers := map[string]http.HandlerFunc{
		"401":             hubSays(401, `{"error":"Email atau password salah"}`),
		"403":             hubSays(403, `{"error":"Password lama salah"}`),
		"403 tanpa JSON":  hubSays(403, `<h1>Forbidden</h1>`),
		"500":             hubSays(500, ""),
		"200 tanpa token": hubSays(200, `{}`),
		"307": func(w http.ResponseWriter, r *http.Request) { // isi permintaan dikirim ulang ke alamat pilihan hub
			if r.URL.Path == "/lain" {
				w.WriteHeader(401)
				return
			}
			http.Redirect(w, r, "/lain", http.StatusTemporaryRedirect)
		},
	}
	noKey, withKey := acctSess{acctMail, "tok-uji", ""}, acctSess{acctMail, "tok-uji", oldKey}
	for _, c := range []struct {
		name, action, code string
		sess               acctSess
		want               map[string]string // satu-satunya isi yang boleh diterima hub
	}{
		{"masuk", "login", "", acctSess{}, map[string]string{"email": acctMail, "password": oldAuth, "id": acctPC}},
		{"daftar", "register", "", acctSess{}, map[string]string{"email": acctMail, "password": oldAuth, "id": acctPC}},
		{"ganti password", "password", "", withKey, map[string]string{"password": oldAuth, "new": newAuth, "id": acctPC}},
		{"ganti password, PC tanpa kunci akun", "password", "", noKey, map[string]string{"password": oldAuth, "new": newAuth, "id": acctPC}},
		{"hapus akun", "delete", "", withKey, map[string]string{"password": oldAuth}},
		{"hapus akun, PC tanpa kunci akun", "delete", "", noKey, map[string]string{"password": oldAuth}},
		{"minta kode lupa password", "forgot", "", acctSess{}, map[string]string{"email": acctMail}},
		{"lupa password", "forgot", "123456", acctSess{}, map[string]string{"email": acctMail, "code": "123456", "new": newAuth, "id": acctPC}},
	} {
		for ans, answer := range answers {
			t.Run(c.name+"/"+ans, func(t *testing.T) {
				t.Parallel()
				hub := newFakeHub(t, answer)
				app := newFakeApp(hub.URL, c.sess)
				// halaman mengisi semua kolom: yang tidak perlu untuk aksi itu juga tidak boleh diteruskan
				app.post(map[string]string{"action": c.action, "email": acctMail, "password": acctPwOld, "new": acctPwNew, "code": c.code})
				reqs := hub.take()
				if want := map[bool]int{false: 1, true: 2}[ans == "307"]; len(reqs) != want {
					t.Errorf("%d permintaan ke hub, harusnya %d", len(reqs), want)
				}
				for _, q := range reqs {
					if e := leaked(q.raw, acctPwOld, acctPwNew, oldKey, newKey); e != "" {
						t.Errorf("%s memuat %s", q.path, e)
					}
					if !reflect.DeepEqual(q.body, c.want) {
						t.Errorf("%s berisi %v, yang boleh hanya %v", q.path, q.body, c.want)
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
		app := newFakeApp(newFakeHub(t, hubSays(401, said)).URL, acctSess{})
		code, out := app.post(map[string]string{"action": "login", "email": acctMail, "password": acctPwOld})
		if code != 401 || out["error"] != acctBadLogin || app.sess != (acctSess{}) {
			t.Errorf("hub bilang %q: %d %v, tersimpan %+v", said, code, out, app.sess)
		}
	}
	if !strings.HasPrefix(acctBadLogin, "Email atau password salah.") || !strings.Contains(acctBadLogin, "Lupa password") {
		t.Errorf("pesan masuk: %s", acctBadLogin)
	}
	for _, action := range []string{"password", "delete"} {
		sess := acctSess{acctMail, "tok-uji", ""}
		app := newFakeApp(newFakeHub(t, hubSays(403, `{"error":"Password salah"}`)).URL, sess)
		code, out := app.post(map[string]string{"action": action, "password": acctPwOld, "new": acctPwNew})
		if code != 403 || out["error"] != acctBadPw || app.sess != sess {
			t.Errorf("%s: %d %v, tersimpan %+v", action, code, out, app.sess)
		}
	}
	// 403 dari proxy di depan hub (tanpa JSON hub) bukan berarti password salah; 404 = hub lama tanpa fitur itu
	app := newFakeApp(newFakeHub(t, hubSays(403, "<h1>Forbidden</h1>")).URL, acctSess{acctMail, "tok-uji", ""})
	if _, out := app.post(map[string]string{"action": "delete", "password": acctPwOld}); out["error"] != "Server menolak permintaan (Forbidden)" {
		t.Errorf("403 dari proxy: %v", out)
	}
	app = newFakeApp(newFakeHub(t, http.NotFound).URL, acctSess{})
	for action, want := range map[string]string{"login": "belum mendukung akun", "forgot": "belum mendukung lupa password"} {
		if code, out := app.post(map[string]string{"action": action, "email": acctMail, "password": acctPwOld}); code != 404 || !strings.Contains(fmt.Sprint(out["error"]), want) {
			t.Errorf("%s di hub lama: %d %v", action, code, out)
		}
	}
}

// fakeSMTP menerima email dari hub (mail.go); isi tiap email masuk ke msgs.
func fakeSMTP(t *testing.T) (*mailer, chan string) {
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
	m, err := parseMailer(ln.Addr().String() + "|||FarGrip <noreply@contoh.id>")
	if err != nil {
		t.Fatal(err)
	}
	return m, msgs
}

// realHub = hub sungguhan dengan akun dan email, di belakang pencatat permintaan.
func realHub(t *testing.T) (*fakeHub, *accountStore, func() string) {
	mail, msgs := fakeSMTP(t)
	hub := NewHub(nil)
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
	return newFakeHub(t, hub.Handler().ServeHTTP), hub.accts, code
}

// hubPost = permintaan akun langsung ke hub, seperti aplikasi versi lama.
func hubPost(t *testing.T, hub, path, token string, body map[string]string) (int, map[string]any) {
	t.Helper()
	var out map[string]any
	code, err := acctDo("POST", hub, path, body, token, &out)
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
	code, out := hubPost(t, hub.URL, "register", "", map[string]string{"email": acctMail, "password": acctPwOld})
	oldTok, _ := out["token"].(string)
	if code != 200 || oldTok == "" {
		t.Fatalf("daftar versi lama: %d %v", code, out)
	}
	if auth, _ := acctSecrets(acctMail, acctPwOld); !st.checkPw(acctMail, acctPwOld) || st.checkPw(acctMail, auth) {
		t.Fatal("akun uji harus tersimpan dalam bentuk lama")
	}
	hub.take() // yang di atas dari aplikasi lama; mulai sini semuanya dari aplikasi sekarang
	login := func(p *fakeApp, email, pw string) (int, map[string]any) {
		return p.post(map[string]string{"action": "login", "email": email, "password": pw})
	}

	// PC yang belum masuk: akun lama, dan email yang tidak terdaftar, dijawab sama
	fresh := newFakeApp(hub.URL, acctSess{})
	code, out = login(fresh, acctMail, acctPwOld)
	if code != 401 || out["error"] != acctBadLogin {
		t.Fatalf("masuk ke akun lama: %d %v", code, out)
	}
	if c, o := login(fresh, "tidak.ada@contoh.id", acctPwOld); c != code || !reflect.DeepEqual(o, out) {
		t.Fatalf("email yang tidak terdaftar dijawab lain: %d %v", c, o)
	}
	// PC yang masih masuk sejak versi lama (tanpa kunci akun): password yang benar pun ditolak, tapi ia tetap masuk
	pc := newFakeApp(hub.URL, acctSess{acctMail, oldTok, ""})
	for _, action := range []string{"password", "delete"} {
		if code, out = pc.post(map[string]string{"action": action, "password": acctPwOld, "new": acctPwNew}); code != 403 || out["error"] != acctBadPw {
			t.Fatalf("%s akun lama: %d %v", action, code, out)
		}
	}
	if _, out = pc.check(); out["loggedIn"] != true || out["hasKey"] != false {
		t.Fatalf("setelah ditolak: %v", out)
	}
	// lupa password dari PC itu, tanpa keluar dari akun dulu
	if code, out = pc.post(map[string]string{"action": "forgot", "email": acctMail}); code != 200 || out["sent"] != true || pc.sess.Token != oldTok {
		t.Fatalf("minta kode: %d %v", code, out)
	}
	code, out = pc.post(map[string]string{"action": "forgot", "email": " Pemilik@Contoh.ID ", "code": mailCode(), "new": acctPwNew})
	newAuth, newKey := acctSecrets(acctMail, acctPwNew)
	if code != 200 || out["loggedIn"] != true || out["hasKey"] != true || pc.sess.Email != acctMail || pc.sess.Key != newKey {
		t.Fatalf("password baru: %d %v, tersimpan %+v", code, out, pc.sess)
	}
	if !st.checkPw(acctMail, newAuth) || st.checkPw(acctMail, acctPwNew) || st.checkPw(acctMail, acctPwOld) {
		t.Fatal("setelah lupa password, hub harus menyimpan bentuk turunan saja")
	}
	if st.who(oldTok) != "" {
		t.Fatal("token dari versi lama masih berlaku")
	}
	if code, out = login(fresh, acctMail, acctPwNew); code != 200 || fresh.sess.Key != newKey {
		t.Fatalf("PC lain masuk dengan password baru: %d %v", code, out)
	}
	if code, _ = login(newFakeApp(hub.URL, acctSess{}), acctMail, acctPwOld); code != 401 {
		t.Fatalf("password lama masih diterima: %d", code)
	}
	for _, q := range hub.take() {
		if e := leaked(q.raw, acctPwOld, acctPwNew, newKey); e != "" {
			t.Errorf("%s memuat %s", q.path, e)
		}
	}
}

// Password baru dibuat di PC yang masih masuk (menu akun) selagi dasbornya bertanya ke hub dengan token lama. Hub sudah
// mencabut token itu dan menjawab 401, tetapi jawabannya baru sampai setelah sesi barunya tersimpan. Dulu jawaban itu
// menghapus sesi yang baru, jadi PC yang baru saja membuat password baru keluar lagi dari akunnya.
func TestAcctLateRefusalKeepsNewSession(t *testing.T) {
	t.Parallel()
	_, newKey := acctSecrets(acctMail, acctPwNew)
	type reply struct {
		code int
		out  map[string]any
	}
	for _, c := range []struct {
		name, path string
		ask        func(*fakeApp) (int, map[string]any)
		want       any // yang dilihat halaman: status akun, atau ID mesin di daftarnya
	}{
		{"status akun", "/api/account/me", (*fakeApp).check, map[string]any{"loggedIn": true, "email": acctMail, "hasKey": true}},
		{"daftar mesin", "/api/account/devices", func(p *fakeApp) (int, map[string]any) { return p.devs("GET", nil) }, []any{"111222333", "444555666"}},
		{"hapus mesin", "/api/account/devices", func(p *fakeApp) (int, map[string]any) {
			return p.devs("POST", map[string]string{"id": "444555666"})
		}, []any{"111222333"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			hub, st, mailCode := realHub(t)
			// seperti aplikasi versi lama
			_, out := hubPost(t, hub.URL, "register", "", map[string]string{"email": acctMail, "password": acctPwOld})
			oldTok, _ := out["token"].(string)
			st.touchDevice(acctMail, "111222333", "PC-INI", oldTok, nil)
			st.touchDevice(acctMail, "444555666", "PC-LAIN", oldTok, nil)
			asked, released := make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(released) })
			defer release() // juga saat tes gagal di tengah jalan: hub palsu menunggu permintaannya selesai sebelum ditutup
			slow := newFakeHub(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == c.path && bearer(r) == oldTok {
					close(asked)
					<-released
				}
				hub.Config.Handler.ServeHTTP(w, r)
			})
			pc := newFakeApp(slow.URL, acctSess{acctMail, oldTok, ""})
			got := make(chan reply, 1)
			go func() { code, out := c.ask(pc); got <- reply{code, out} }()
			select {
			case <-asked:
			case r := <-got:
				t.Fatalf("dijawab tanpa bertanya ke hub: %+v", r)
			}
			pc.post(map[string]string{"action": "forgot", "email": acctMail})
			code, out := pc.post(map[string]string{"action": "forgot", "email": acctMail, "code": mailCode(), "new": acctPwNew})
			release()
			if code != 200 || out["loggedIn"] != true || st.who(oldTok) != "" {
				t.Fatalf("password baru: %d %v, token lama milik %q", code, out, st.who(oldTok))
			}
			r := <-got
			if s := pc.get(); s.Email != acctMail || s.Key != newKey || st.who(s.Token) != acctMail {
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
	_, oldKey := acctSecrets(acctMail, acctPwOld)
	_, newKey := acctSecrets(acctMail, acctPwNew)
	a, b, c := newFakeApp(hub.URL, acctSess{}), newFakeApp(hub.URL, acctSess{}), newFakeApp(hub.URL, acctSess{})
	page := func(p *fakeApp, want int, body map[string]string) map[string]any {
		t.Helper()
		code, out := p.post(body)
		if code != want {
			t.Fatalf("%s: %d %v, harusnya %d", body["action"], code, out, want)
		}
		return out
	}
	out := page(a, 200, map[string]string{"action": "register", "email": " Pemilik@Contoh.ID", "password": acctPwOld})
	if !reflect.DeepEqual(out, map[string]any{"loggedIn": true, "email": acctMail, "hasKey": true}) || a.sess.Key != oldKey {
		t.Fatalf("setelah daftar: %v, tersimpan %+v", out, a.sess)
	}
	page(b, 200, map[string]string{"action": "login", "email": acctMail, "password": acctPwOld})
	page(c, 200, map[string]string{"action": "login", "email": acctMail, "password": acctPwOld})
	if b.sess.Key != a.sess.Key || b.sess.Token == a.sess.Token {
		t.Fatal("dua PC satu akun: kunci harus sama, token sendiri-sendiri")
	}
	wa, wb := page(a, 200, map[string]string{"action": "pakew", "id": "111 222 333"})["w"], page(b, 200, map[string]string{"action": "pakew", "id": "111222333"})["w"]
	if wa == "" || wa != wb || wa != pakeWHex("acct", "111222333", oldKey) {
		t.Fatalf("bukti akun yang sama: %v lawan %v", wa, wb)
	}
	was := a.sess
	if page(a, 403, map[string]string{"action": "password", "password": acctPwNew, "new": acctPwNew}); a.sess != was {
		t.Fatal("password sekarang yang salah mengubah akun tersimpan")
	}
	page(a, 200, map[string]string{"action": "password", "password": acctPwOld, "new": acctPwNew})
	if a.sess.Token == was.Token || a.sess.Key != newKey || a.sess.Email != acctMail {
		t.Fatalf("setelah ganti password: %+v", a.sess)
	}
	if _, out := a.check(); out["loggedIn"] != true {
		t.Fatal("PC yang mengganti password ikut keluar")
	}
	if _, out := b.check(); out["loggedIn"] != false || b.sess != (acctSess{}) {
		t.Fatalf("PC lain harus keluar setelah password diganti: %+v", b.sess)
	}
	// yang dasbornya sedang terbuka mengetahuinya dari cek daftar mesin; sesudah itu ia tidak bertanya ke hub lagi
	gone := map[string]any{"devices": []any{}, "loggedIn": false}
	if _, out := c.devs("GET", nil); !reflect.DeepEqual(out, gone) || c.sess != (acctSess{}) {
		t.Fatalf("daftar mesin dengan token yang dicabut: %v, tersimpan %+v", out, c.sess)
	}
	hub.take()
	if _, out := c.devs("GET", nil); !reflect.DeepEqual(out, gone) || len(hub.take()) != 0 {
		t.Fatalf("daftar mesin tanpa akun: %v", out)
	}
	if code, out := a.devs("GET", nil); code != 200 || !reflect.DeepEqual(out, map[string]any{"devices": []any{}, "guards": []any{}}) {
		t.Fatalf("daftar mesin akun yang masih masuk: %d %v", code, out)
	}
	// proses hub mati di belakang proxy-nya: galat, bukan daftar kosong, supaya halaman tetap memakai daftar terakhirnya
	dead := newFakeHub(t, hubSays(http.StatusBadGateway, "<html>502</html>"))
	if code, out := newFakeApp(dead.URL, a.sess).devs("GET", nil); code != 502 || out["error"] == nil || out["devices"] != nil {
		t.Fatalf("daftar mesin saat proxy hub menjawab 502: %d %v", code, out)
	}
	// hub menolak menghapus sebuah mesin: halaman tidak boleh mengira mesinnya sudah keluar dari akun
	if code, out := a.devs("POST", map[string]string{"id": "bukan ID"}); code != 502 || out["error"] == nil {
		t.Fatalf("mesin yang gagal dihapus: %d %v", code, out)
	}
	page(b, 401, map[string]string{"action": "password", "password": acctPwNew, "new": acctPwOld}) // belum masuk akun
	page(b, 200, map[string]string{"action": "login", "email": acctMail, "password": acctPwNew})
	page(b, 200, map[string]string{"action": "logout"})
	if b.sess != (acctSess{}) || page(b, 200, map[string]string{"action": "pakew", "id": "111222333"})["w"] != "" {
		t.Fatalf("setelah keluar: %+v", b.sess)
	}
	page(a, 200, map[string]string{"action": "delete", "password": acctPwNew})
	if a.sess != (acctSess{}) {
		t.Fatalf("setelah hapus akun: %+v", a.sess)
	}
	page(a, 401, map[string]string{"action": "login", "email": acctMail, "password": acctPwNew})
	page(a, 400, map[string]string{"action": "register", "email": acctMail, "password": "pendek"})
	page(a, 400, map[string]string{"action": "tidak-ada"})

	// hub mati: tetap masuk, dan tiap jenis aksi memberi tahu bahwa server tidak terjangkau
	hub.Close()
	a.sess = acctSess{acctMail, "tok-uji", newKey}
	if _, out := a.check(); out["loggedIn"] != true {
		t.Fatal("hub tak terjangkau membuat PC ini keluar dari akun")
	}
	if code, out := a.devs("GET", nil); code != 502 || out["error"] == nil || a.sess.Token == "" {
		t.Fatalf("daftar mesin saat hub mati: %d %v, tersimpan %+v", code, out, a.sess)
	}
	for _, action := range []string{"login", "password", "forgot"} {
		if out := page(a, 502, map[string]string{"action": action, "email": acctMail, "password": acctPwNew, "new": acctPwOld}); out["error"] != acctNoHub {
			t.Errorf("%s saat hub mati: %v", action, out)
		}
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
	post(200, "register", "", map[string]string{"email": acctMail, "password": acctPwOld})
	tok := post(200, "login", "", map[string]string{"email": acctMail, "password": acctPwOld})
	tok = post(200, "password", tok, map[string]string{"password": acctPwOld, "new": acctPwNew})
	post(200, "me", tok, nil)
	post(200, "forgot", "", map[string]string{"email": acctMail, "code": "", "new": ""})
	tok = post(200, "forgot", "", map[string]string{"email": acctMail, "code": mailCode(), "new": acctPwOld})
	post(200, "delete", tok, map[string]string{"password": acctPwOld, "new": ""})
	// versi sesudahnya, dengan akun yang dibuat versi pertama
	const mail2 = "kedua@contoh.id"
	auth, _ := acctSecrets(mail2, acctPwOld)
	post(200, "register", "", map[string]string{"email": mail2, "password": acctPwOld})
	post(401, "login", "", map[string]string{"email": mail2, "password": auth})
	tok = post(200, "login", "", map[string]string{"email": mail2, "password": acctPwOld})
	post(200, "password", tok, map[string]string{"password": acctPwOld, "new": auth})
	if !st.checkPw(mail2, auth) || st.checkPw(mail2, acctPwOld) {
		t.Fatal("pemindahan akun oleh aplikasi lama tidak jalan")
	}
	tok = post(200, "login", "", map[string]string{"email": mail2, "password": auth})
	post(200, "delete", tok, map[string]string{"password": auth, "new": ""})
}

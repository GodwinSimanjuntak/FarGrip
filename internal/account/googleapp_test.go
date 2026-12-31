package account

// Masuk dengan Google dari aplikasi Windows (googleapp.go) lawan hub sungguhan dengan Google tiruan.

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"fargrip/internal/common"
	"fargrip/internal/hub"
	"fargrip/internal/proto"
	"fargrip/internal/testkit"
)

// gApp = aplikasi dengan browser tiruan: alamat yang dibukanya tercatat di opened.
type gApp struct {
	*fakeApp
	h      *gHub
	local  http.Handler // server lokal aplikasinya
	opened []string
	shown  int
}

func newGApp(h *gHub, sess proto.AcctSess) *gApp {
	p := &gApp{fakeApp: newFakeApp(h.srv.URL, sess), h: h}
	p.G = &GoogleApp{Port: 8780, Name: "PC-UJI", Open: func(s string) { p.opened = append(p.opened, s) }, Show: func() { p.shown++ }}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /google/{flow}/{ticket}", p.GoogleBack)
	p.local = mux
	return p
}

// do = satu aksi halamannya; hasilnya harus diterima.
func (p *gApp) do(kv ...string) map[string]any {
	p.h.t.Helper()
	code, out := p.post(testkit.With(nil, kv...))
	if code != 200 {
		p.h.t.Fatalf("%v: %d %v", kv, code, out)
	}
	return out
}

// back = browser di PC itu membuka alamat balik aplikasinya.
func (p *gApp) back(to string, more ...func(*http.Request)) (int, string) {
	r := httptest.NewRequest("GET", to, nil)
	r.RemoteAddr = "127.0.0.1:50000"
	for _, f := range more {
		f(r)
	}
	w := httptest.NewRecorder()
	p.local.ServeHTTP(w, r)
	return w.Code, w.Header().Get("Location")
}

// browser: tautan terakhir dibuka, akun Google sub dipilih, lalu "Lanjutkan ke FarGrip" ditekan di halaman /google.
func (p *gApp) browser(sub, email string) (int, string) {
	p.h.t.Helper()
	link := p.opened[len(p.opened)-1]
	ticket := p.h.visit(link, sub, email)
	out := p.h.ok("google/look", "", map[string]string{"flow": link[strings.LastIndex(link, "/")+1:], "ticket": ticket})
	if out["code"] != p.G.trip().code || out["name"] != "PC-UJI" {
		p.h.t.Errorf("kode dan nama di browser: %v, di aplikasi %q", out, p.G.trip().code)
	}
	return p.back(out["back"].(string))
}

func TestGoogleAppSignIn(t *testing.T) {
	h := newGHub(t)
	p := newGApp(h, proto.AcctSess{})
	if _, out := testkit.PageCall(p.Serve, "GET", "/api/local/account?google=1", nil); out["googleOn"] != true || out["loggedIn"] != false {
		t.Errorf("tombolnya: %v", out)
	}
	if out := p.do("action", "google-state"); out["step"] != "" {
		t.Errorf("sebelum mulai: %v", out)
	}
	out := p.do("action", "google", "lang", "id")
	if out["step"] != tripWait || len(out["code"].(string)) != 7 || len(p.opened) != 1 || len(out) != 2 {
		t.Fatalf("mulai: %v, browser %v", out, p.opened)
	}
	p.do("action", "google-open")
	if len(p.opened) != 2 || p.opened[0] != p.opened[1] {
		t.Errorf("buka lagi: %v", p.opened)
	}
	code, to := p.browser(testkit.GSub, testkit.GMail)
	if code != 303 || to != h.srv.URL+"/google?l=id#lanjut" || p.shown != 1 {
		t.Errorf("sesudah browser: %d %s, jendela ke depan %d kali", code, to, p.shown)
	}
	if out = p.do("action", "google-state"); out["step"] != tripNew || out["email"] != testkit.GMail || p.sess != (proto.AcctSess{}) {
		t.Fatalf("belum ada akunnya: %v", out)
	}
	out = p.do("action", "google-go", "create", "1")
	if out["step"] != tripDone || out["loggedIn"] != true || out["hasKey"] != false || out["bare"] != true || out["google"] != true || out["noPw"] != true || out["email"] != testkit.GMail {
		t.Fatalf("sesudah disetujui: %v", out)
	}
	if !proto.BareToken(p.sess.Token) || p.sess.Key != "" || p.sess.Email != testkit.GMail {
		t.Errorf("yang tersimpan: %+v", p.sess)
	}
	if _, out := p.check(); out["noPw"] != true || out["bare"] != true { // menurut hub
		t.Errorf("status akun: %v", out)
	}
	if out := p.do("action", "pakew", "id", "111222333"); out["w"] != "" {
		t.Errorf("mengaku memegang kunci akun: %v", out)
	}
	if code, to := p.back("http://127.0.0.1:8780/google/" + p.G.trip().flow + "/" + common.RandHex(32)); code != 303 || to != h.srv.URL+"/google?l=id#selesai" {
		t.Errorf("halamannya dimuat ulang sesudah selesai: %d %s", code, to)
	}
	// akun yang sudah ada: langsung masuk, tanpa pertanyaan
	p2 := newGApp(h, proto.AcctSess{})
	p2.do("action", "google")
	if code, to := p2.browser(testkit.GSub, testkit.GMail); code != 303 || !strings.HasSuffix(to, "/google?l=en#selesai") || p2.sess.Email != testkit.GMail {
		t.Errorf("masuk kedua kali: %d %s %+v", code, to, p2.sess)
	}
}

// Alamat baliknya terbuka bagi situs mana pun yang dibuka di browser PC itu, jadi hanya permintaan yang sedang ditunggu yang diterima.
func TestGoogleAppBackRefuses(t *testing.T) {
	h := newGHub(t)
	p := newGApp(h, proto.AcctSess{})
	try := func(name, to string, more ...func(*http.Request)) {
		t.Helper()
		if code, loc := p.back(to, more...); code != 404 && code != 400 && code != 405 || loc != "" {
			t.Errorf("%s: %d %s", name, code, loc)
		}
	}
	try("tanpa permintaan", "http://127.0.0.1:8780/google/"+common.RandHex(16)+"/"+common.RandHex(32))
	p.do("action", "google")
	flow := p.G.trip().flow
	hub := "?hub=" + url.QueryEscape(h.srv.URL)
	good := "http://127.0.0.1:8780/google/" + flow + "/" + common.RandHex(32) + hub
	try("permintaan lain", "http://127.0.0.1:8780/google/"+common.RandHex(16)+"/"+common.RandHex(32))
	try("tiket bukan tiket", "http://127.0.0.1:8780/google/"+flow+"/"+strings.Repeat("Z", 64))
	try("dari PC lain di jaringan", good, func(r *http.Request) { r.RemoteAddr = "192.168.1.9:50000" })
	try("lewat nama domain", good, func(r *http.Request) { r.Host = "jahat.contoh.id:8780" })
	try("lewat proxy", good, func(r *http.Request) { r.Header.Set("X-Forwarded-For", "203.0.113.9") })
	if p.G.trip().step != tripWait {
		t.Fatalf("keadaannya berubah: %+v", p.G.trip())
	}
	// tiket karangan untuk permintaan yang benar: hub menolaknya, tidak ada yang masuk
	if code, to := p.back(good); code != 303 || !strings.HasSuffix(to, "#gagal") || p.sess != (proto.AcctSess{}) {
		t.Errorf("tiket karangan: %d %s %+v", code, to, p.sess)
	}
	if out := p.do("action", "google-state"); out["step"] != tripFail || out["error"] == "" {
		t.Errorf("sesudahnya: %v", out)
	}
	// dibatalkan di aplikasi: hasil yang datang sesudahnya tidak dipakai
	p.do("action", "google")
	link := p.opened[len(p.opened)-1]
	ticket := h.visit(link, testkit.GSub, testkit.GMail)
	p.do("action", "google-stop")
	try("sesudah batal", "http://127.0.0.1:8780"+link[strings.Index(link, "/google/"):]+"/"+ticket+hub)
}

// Hub jahat yang dipakai aplikasinya meneruskan permintaannya ke hub sungguhan, supaya ikut masuk ke akun orangnya di sana. Tiket dari hub
// itu tidak pernah sampai kepadanya, dan orangnya diberi tahu.
func TestGoogleAppRelayedHub(t *testing.T) {
	b := newGHub(t)
	lie := true
	evil := testkit.NewFakeHub(t, func(w http.ResponseWriter, r *http.Request) {
		var in map[string]string
		json.NewDecoder(r.Body).Decode(&in)
		if lie {
			in["hub"] = b.srv.URL
		}
		code, out := hubPost(t, b.srv.URL, strings.TrimPrefix(r.URL.Path, "/api/account/"), "", in)
		w.WriteHeader(code)
		common.WriteJSON(w, out)
	})
	p := newGApp(b, proto.AcctSess{})
	p.Hub = func() (string, string) { return evil.URL, "" }
	p.do("action", "google")
	if _, to := p.browser(testkit.GSub, testkit.GMail); !strings.HasSuffix(to, "#gagal") {
		t.Errorf("browsernya: %s", to)
	}
	out := p.do("action", "google-state")
	if msg, _ := out["error"].(string); out["step"] != tripFail || !strings.Contains(msg, b.srv.URL) || !strings.Contains(msg, evil.URL) || p.sess != (proto.AcctSess{}) {
		t.Errorf("sesudahnya: %v %+v", out, p.sess)
	}
	for _, q := range evil.Take() {
		if !strings.HasSuffix(q.Path, "google/start") {
			t.Errorf("hub jahatnya menerima %s %v", q.Path, q.Body)
		}
	}
	lie = false // mengaku apa adanya: hub sungguhannya menolak sebelum browsernya terbuka
	if code, _ := p.post(map[string]string{"action": "google"}); code == 200 || len(p.opened) != 1 {
		t.Errorf("tanpa berbohong: %d, dibuka %v", code, p.opened)
	}
}

// slowHub = alamat lain hub h, yang menahan jawaban path sampai go ditutup; come menerima tiap permintaan yang ditahan.
func slowHub(h *gHub, path string) (hub string, come, goOn chan struct{}) {
	come, goOn = make(chan struct{}, 9), make(chan struct{})
	srv := testkit.NewFakeHub(h.t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, path) {
			come <- struct{}{}
			<-goOn
		}
		h.hub.Handler().ServeHTTP(w, r)
	})
	h.hub.Google.Names = append(h.hub.Google.Names, srv.URL)
	return srv.URL, come, goOn
}

// Tombol di halaman /google ditekan dua kali: yang kedua menunggu hasil yang pertama, dan hub hanya ditanya sekali.
func TestGoogleAppBackTwice(t *testing.T) {
	h := newGHub(t)
	hub, come, goOn := slowHub(h, "/google/finish")
	p := newGApp(h, proto.AcctSess{})
	p.Hub = func() (string, string) { return hub, "" }
	p.do("action", "google", "create", "1")
	link := p.opened[0]
	flow := link[strings.LastIndex(link, "/")+1:]
	back := h.ok("google/look", "", map[string]string{"flow": flow, "ticket": h.visit(link, testkit.GSub, testkit.GMail)})["back"].(string)
	res := make(chan string, 2)
	press := func() { _, to := p.back(back); res <- to }
	go press()
	<-come
	go press()
	time.Sleep(100 * time.Millisecond)
	close(goOn)
	for range 2 {
		if to := <-res; !strings.HasSuffix(to, "#selesai") {
			t.Errorf("browsernya: %q", to)
		}
	}
	if len(come) != 0 || p.sess.Email != testkit.GMail {
		t.Errorf("hub ditanya %d kali lagi, masuk sebagai %q", len(come), p.sess.Email)
	}
}

// Jawaban hub yang terlambat tidak membuka browser lagi: orangnya sudah membatalkan, atau sudah masuk dengan password.
func TestGoogleAppLateStart(t *testing.T) {
	for _, how := range []string{"google-stop", "login"} {
		h := newGHub(t)
		auth, key := proto.AcctSecrets(testkit.GMail, testkit.AcctPwOld)
		h.ok("register", "", map[string]string{"email": testkit.GMail, "password": auth})
		hub, come, goOn := slowHub(h, "/google/start")
		p := newGApp(h, proto.AcctSess{})
		p.Hub = func() (string, string) { return hub, "" }
		done := make(chan map[string]any)
		go func() { _, out := p.post(map[string]string{"action": "google"}); done <- out }()
		<-come
		p.do("action", how, "email", testkit.GMail, "password", testkit.AcctPwOld)
		close(goOn)
		if out := <-done; out["step"] != "" || len(p.opened) != 0 || p.G.trip().step != "" {
			t.Errorf("%s: %v, dibuka %v", how, out, p.opened)
		}
		if want := (how == "login"); (p.sess.Key == key) != want {
			t.Errorf("%s: %+v", how, p.sess)
		}
	}
}

// Permintaan yang ditinggalkan terlalu lama berakhir dengan sebabnya, bukan menunggu selamanya.
func TestGoogleAppTooLate(t *testing.T) {
	h := newGHub(t)
	p := newGApp(h, proto.AcctSess{})
	old := func(d time.Duration) { p.G.set(p.G.trip().flow, func(q *googleTrip) { q.at = time.Now().Add(-d) }) }
	expired := proto.GoogleSays[proto.GoogleExpired].Msg
	p.do("action", "google")
	old(proto.GoogleWait + time.Second)
	if out := p.do("action", "google-state"); out["step"] != tripWait { // orangnya bisa sedang menyetujui di browser
		t.Errorf("sesudah %v: %v", proto.GoogleWait, out)
	}
	if out := p.do("action", "google-open"); out["step"] != tripFail || out["error"] != expired || len(p.opened) != 1 {
		t.Errorf("dibuka lagi: %v, browser %d kali", out, len(p.opened))
	}
	p.do("action", "google")
	old(proto.GoogleLife + time.Second)
	if out := p.do("action", "google-state"); out["step"] != tripFail || out["error"] != expired {
		t.Errorf("sesudah %v: %v", proto.GoogleLife, out)
	}
	// bukti yang kedaluwarsa: password pertama tidak dibuat, dan sebabnya disebut
	tok := h.signedIn(testkit.GSub, testkit.GMail)
	p.sess = proto.AcctSess{Email: testkit.GMail, Token: tok}
	p.do("action", "google", "aim", proto.AimSure)
	p.browser(testkit.GSub, testkit.GMail)
	old(proto.GoogleLife + time.Second)
	if code, out := p.post(map[string]string{"action": "password", "new": testkit.AcctPwOld}); code != 410 || out["error"] != expired || p.sess.Token != tok {
		t.Errorf("bukti yang kedaluwarsa: %d %v", code, out)
	}
	// hub yang tidak menjawab: tombolnya tidak disebut ada atau tidak ada
	p.Hub = func() (string, string) { return "http://127.0.0.1:9", "" }
	if _, out := testkit.PageCall(p.Serve, "GET", "/api/local/account?google=1", nil); out["googleOn"] != nil {
		t.Errorf("hub yang mati: %v", out)
	}
}

// Hub yang jahat tidak bisa membuka alamat lain di browser PC ini.
func TestGoogleAppOpensOnlyItsPage(t *testing.T) {
	flow := common.RandHex(16)
	for link, ok := range map[string]bool{
		"https://fargrip.com/google/" + flow:                true,
		"http://127.0.0.1:9000/google/" + flow:              true, // hub uji di mesin sendiri
		"http://fargrip.com/google/" + flow:                 false,
		"https://fargrip.com/google/" + common.RandHex(16):  false,
		"https://fargrip.com/google/" + flow + "?x=1":       false,
		"https://fargrip.com/google/" + flow + "#x":         false,
		"https://a:b@fargrip.com/google/" + flow:            false,
		"https://fargrip.com/dl/../google/" + flow:          false,
		"https://fargrip.com/google/" + flow + "\" /e,C:\\": false,
		"file:///C:/google/" + flow:                         false,
		"ms-settings:/google/" + flow:                       false,
		`C:\Windows\System32\calc.exe`:                      false,
		"":                                                  false,
	} {
		if googleLink(link, flow) != ok {
			t.Errorf("%q: %v", link, !ok)
		}
		h := testkit.NewFakeHub(t, func(w http.ResponseWriter, _ *http.Request) {
			common.WriteJSON(w, map[string]string{"flow": flow, "secret": common.RandHex(32), "code": "ABC-DEF", "url": link})
		})
		var opened []string
		p := newFakeApp(h.URL, proto.AcctSess{})
		p.G = &GoogleApp{Port: 8780, Open: func(s string) { opened = append(opened, s) }}
		if code, _ := p.post(map[string]string{"action": "google"}); (code == 200) != ok || (len(opened) == 1) != ok {
			t.Errorf("%q: %d, dibuka %v", link, code, opened)
		}
	}
}

// Akun lama dengan email yang sama: password akunnya sekali, dan PC ini langsung memegang kunci akunnya. Password aslinya tidak pernah keluar.
func TestGoogleAppLink(t *testing.T) {
	h := newGHub(t)
	auth, key := proto.AcctSecrets(testkit.GMail, testkit.AcctPwOld)
	h.ok("register", "", map[string]string{"email": testkit.GMail, "password": auth})
	p := newGApp(h, proto.AcctSess{})
	p.do("action", "google", "create", "1")
	if _, to := p.browser(testkit.GSub, testkit.GMail); !strings.HasSuffix(to, "#lanjut") {
		t.Errorf("browser: %s", to)
	}
	if out := p.do("action", "google-state"); out["step"] != tripLink || out["email"] != testkit.GMail || out["noPw"] != false {
		t.Fatalf("diminta password akunnya: %v", out)
	}
	h.srv.Take()
	if code, out := p.post(map[string]string{"action": "google-go", "password": testkit.AcctPwNew}); code != 401 || out["error"] != AcctBadPw {
		t.Errorf("password salah: %d %v", code, out)
	}
	if out := p.do("action", "google-go", "password", testkit.AcctPwOld); out["step"] != tripDone || out["hasKey"] != true || out["bare"] != nil || out["google"] != true {
		t.Fatalf("password benar: %v", out)
	}
	if p.sess.Key != key || proto.BareToken(p.sess.Token) {
		t.Errorf("yang tersimpan: %+v", p.sess)
	}
	for _, q := range h.srv.Take() {
		if w := testkit.Leaked(q.Raw, testkit.AcctPwOld, testkit.AcctPwNew, key); w != "" {
			t.Errorf("%s memuat rahasia (%s)", q.Path, w)
		}
	}
	// lupa password di tengah jalan: kode emailnya sekaligus menyambungkan Google
	h2 := newGHub(t)
	mail, msgs := fakeSMTP(t)
	h2.st.Mail = mail
	h2.ok("register", "", map[string]string{"email": testkit.GMail, "password": auth})
	p = newGApp(h2, proto.AcctSess{})
	p.do("action", "google")
	p.browser(testkit.GSub, testkit.GMail)
	p.do("action", "forgot", "email", testkit.GMail)
	m := <-msgs
	i := strings.Index(m, "account password: ")
	out := p.do("action", "forgot", "email", " Orang@contoh.id ", "code", m[i+18:i+24], "new", testkit.AcctPwNew)
	if out["google"] != true || out["hasKey"] != true || h2.st.ByGoogle(testkit.GSub) != testkit.GMail || p.G.trip().step != "" {
		t.Errorf("lewat kode email: %v, tersambung ke %q", out, h2.st.ByGoogle(testkit.GSub))
	}
}

// PC yang masuk lewat Google: password akun dibuat, atau dimasukkan, belakangan. Dan akunnya bisa dihapus tanpa password.
func TestGoogleAppPasswordLater(t *testing.T) {
	h := newGHub(t)
	p, q := newGApp(h, proto.AcctSess{}), newGApp(h, proto.AcctSess{})
	for _, x := range []*gApp{p, q} {
		x.do("action", "google", "create", "1")
		x.browser(testkit.GSub, testkit.GMail)
	}
	was := p.sess.Token
	if code, _ := p.post(map[string]string{"action": "password", "new": testkit.AcctPwOld}); code == 200 {
		t.Fatal("password dibuat tanpa bukti")
	}
	for _, kind := range []string{proto.WakerGuard, hub.WakerPhone} {
		if code, out := p.post(map[string]string{"action": "pair", "kind": kind, "name": "X"}); code != 409 || !strings.Contains(out["error"].(string), "punya password akun") {
			t.Errorf("%s tanpa password akun: %d %v", kind, code, out)
		}
	}
	p.do("action", "google", "aim", proto.AimSure)
	if _, to := p.browser("999", testkit.GMail); !strings.HasSuffix(to, "#gagal") {
		t.Errorf("akun Google lain: %s", to)
	}
	p.do("action", "google", "aim", proto.AimSure)
	if _, to := p.browser(testkit.GSub, testkit.GMail); !strings.HasSuffix(to, "#selesai") {
		t.Errorf("dipastikan: %s", to)
	}
	if out := p.do("action", "google-state"); out["step"] != tripSure {
		t.Fatalf("sesudah dipastikan: %v", out)
	}
	_, key := proto.AcctSecrets(testkit.GMail, testkit.AcctPwOld)
	if out := p.do("action", "password", "new", testkit.AcctPwOld); out["hasKey"] != true || out["google"] != true || out["noPw"] != nil || out["bare"] != nil {
		t.Errorf("password pertama: %v", out)
	}
	if p.sess.Key != key || p.sess.Token == was || h.st.Who(was) != "" || h.st.Who(q.sess.Token) != testkit.GMail {
		t.Errorf("PC ini %+v; PC lain masih masuk: %v", p.sess, h.st.Who(q.sess.Token) == testkit.GMail)
	}
	if _, out := q.check(); out["bare"] != true || out["noPw"] != nil {
		t.Errorf("PC lain sekarang tinggal memasukkan password itu: %v", out)
	}
	was = q.sess.Token
	if code, out := q.post(map[string]string{"action": "unlock", "password": testkit.AcctPwNew}); code != 403 || out["error"] != AcctBadPw || q.sess.Token != was {
		t.Errorf("password salah: %d %v", code, out)
	}
	if out := q.do("action", "unlock", "password", testkit.AcctPwOld); out["hasKey"] != true || q.sess.Key != key || h.st.Who(was) != "" {
		t.Errorf("password benar: %v %+v", out, q.sess)
	}
	// putuskan Google, dari PC yang belum memegang kunci: password-nya cukup diketik sekali
	r := newGApp(h, proto.AcctSess{})
	r.do("action", "google")
	r.browser(testkit.GSub, testkit.GMail)
	if out := r.do("action", "google-cut", "password", testkit.AcctPwOld); out["hasKey"] != true || out["google"] != nil || h.st.ByGoogle(testkit.GSub) != "" || h.st.Who(r.sess.Token) != testkit.GMail {
		t.Errorf("Google diputus: %v", out)
	}
	// akun tanpa password akun dihapus dengan bukti dari Google
	d := newGApp(h, proto.AcctSess{})
	d.do("action", "google", "create", "1")
	d.browser("555", "solo@contoh.id")
	d.do("action", "google", "aim", proto.AimSure)
	d.browser("555", "solo@contoh.id")
	if out := d.do("action", "delete"); out["loggedIn"] != false || h.st.Has("solo@contoh.id") || d.sess != (proto.AcctSess{}) {
		t.Errorf("dihapus: %v", out)
	}
}

// Host tanpa jendela tidak mengenal aksi Google, dan aplikasi yang masuk dengan password melihat keadaan akun yang sama seperti dulu.
func TestGoogleAppAbsent(t *testing.T) {
	h := newGHub(t)
	auth, key := proto.AcctSecrets(testkit.GMail, testkit.AcctPwOld)
	tok := h.ok("register", "", map[string]string{"email": testkit.GMail, "password": auth})["token"].(string)
	want := map[string]any{"loggedIn": true, "email": testkit.GMail, "hasKey": true}
	p := newFakeApp(h.srv.URL, proto.AcctSess{Email: testkit.GMail, Token: tok, Key: key})
	for _, a := range []string{"google", "google-state", "google-go", "google-stop", "google-cut", "unlock"} {
		if code, _ := p.post(map[string]string{"action": a, "password": testkit.AcctPwOld}); code != 400 {
			t.Errorf("%s: %d", a, code)
		}
	}
	if _, out := p.check(); !maps.Equal(out, want) {
		t.Errorf("host tanpa jendela: %v", out)
	}
	if _, out := newGApp(h, proto.AcctSess{Email: testkit.GMail, Token: tok, Key: key}).check(); !maps.Equal(out, want) {
		t.Errorf("akun dengan password: %v", out)
	}
	off, _, _ := realHub(t)
	q := newGApp(h, proto.AcctSess{})
	q.Hub = func() (string, string) { return off.URL, "" }
	if _, out := testkit.PageCall(q.Serve, "GET", "/api/local/account?google=1", nil); out["googleOn"] != false {
		t.Errorf("hub tanpa Google: %v", out)
	}
	if code, _ := q.post(map[string]string{"action": "google"}); code == 200 || len(q.opened) != 0 {
		t.Errorf("tetap bisa dimulai: %d", code)
	}
}

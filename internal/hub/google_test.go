package hub

// Masuk dengan Google di hub (google.go) lawan Google tiruan, yang memeriksa rahasia klien, alamat balik, dan PKCE seperti yang asli.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fargrip/internal/common"
	"fargrip/internal/proto"
	"fargrip/internal/testkit"
)

// gHub = hub sungguhan dengan akun, email, dan Google tiruan.
type gHub struct {
	t    *testing.T
	srv  *testkit.FakeHub
	hub  *Hub
	st   *AccountStore
	g    *testkit.FakeGoogle
	code func() string // kode dari email terakhir
}

func newGHub(t *testing.T) *gHub {
	mail, _ := fakeSMTP(t)
	h := &gHub{t: t, g: testkit.NewFakeGoogle(t), hub: NewHub(nil)}
	if err := h.hub.EnableAccounts(filepath.Join(t.TempDir(), "acc.json"), mail); err != nil {
		t.Fatal(err)
	}
	h.st = h.hub.Accts
	h.srv = testkit.NewFakeHub(t, h.hub.Handler().ServeHTTP)
	if err := h.hub.EnableGoogle(testkit.GClient, testkit.GSecret, h.srv.URL); err != nil {
		t.Fatal(err)
	}
	h.hub.Google.Auth, h.hub.Google.Token = h.g.URL+"/auth", h.g.URL+"/token"
	return h
}

func (h *gHub) post(path, tok string, body map[string]string) (int, map[string]any) {
	h.t.Helper()
	return hubPost(h.t, h.srv.URL, path, tok, body)
}

func (h *gHub) ok(path, tok string, body map[string]string) map[string]any {
	h.t.Helper()
	code, out := h.post(path, tok, body)
	if code != 200 {
		h.t.Fatalf("%s %v: %d %v", path, body, code, out)
	}
	return out
}

// get = satu kunjungan browser, tanpa mengikuti pengalihannya.
func (h *gHub) get(to string) (int, string) {
	h.t.Helper()
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	r, err := c.Get(to)
	if err != nil {
		h.t.Fatal(err)
	}
	r.Body.Close()
	return r.StatusCode, r.Header.Get("Location")
}

// ask = tombolnya ditekan; hasilnya isi yang dikirim peminta sesudah itu (flow dan secret), dan alamat yang dibuka browser.
func (h *gHub) ask(app, tok string, more map[string]string) (map[string]string, string) {
	h.t.Helper()
	body := map[string]string{"app": app, "name": "PC-UJI", "port": "8780", "lang": "id", "hub": h.srv.URL}
	maps.Copy(body, more)
	out := h.ok("google/start", tok, body)
	return map[string]string{"flow": out["flow"].(string), "secret": out["secret"].(string), "id": testkit.AcctPC}, out["url"].(string)
}

// toGoogle: browser membuka tautannya, dan sampai di halaman Google dengan permintaan ini.
func (h *gHub) toGoogle(link string) url.Values {
	h.t.Helper()
	code, to := h.get(link)
	if code != 303 || !strings.HasPrefix(to, h.g.URL+"/auth?") {
		h.t.Fatalf("%s: %d %s", link, code, to)
	}
	u, _ := url.Parse(to)
	return u.Query()
}

// pick: orangnya memilih akun Google sub; hasilnya alamat balik yang dibuka browsernya.
func (h *gHub) pick(q url.Values, sub, email string) string {
	h.g.Mu.Lock()
	defer h.g.Mu.Unlock()
	h.g.N++
	code := fmt.Sprintf("kode-%d", h.g.N)
	q.Set("x-sub", sub)
	q.Set("x-email", email)
	h.g.Codes[code] = q
	return q.Get("redirect_uri") + "?" + url.Values{"state": {q.Get("state")}, "code": {code}}.Encode()
}

// visit = seluruh perjalanan browser; hasilnya tiket di alamat terakhirnya.
func (h *gHub) visit(link, sub, email string) string {
	h.t.Helper()
	return h.ticket(h.pick(h.toGoogle(link), sub, email))
}

func (h *gHub) ticket(back string) string {
	h.t.Helper()
	code, to := h.get(back)
	i := strings.LastIndexAny(to, ".=")
	if code != 303 || i < 0 || !proto.TicketRe.MatchString(to[i+1:]) {
		h.t.Fatalf("sesudah Google: %d %s", code, to)
	}
	return to[i+1:]
}

// signedIn = masuk lengkap di perangkat baru dengan akun Google sub.
func (h *gHub) signedIn(sub, email string) string {
	h.t.Helper()
	in, link := h.ask(AskWeb, "", nil)
	return h.ok("google/finish", "", testkit.With(in, "ticket", h.visit(link, sub, email), "create", "1"))["token"].(string)
}

// Akun baru: ditanyakan dulu, lalu dibuat tanpa password akun. Tidak ada password yang cocok dengannya, dan perangkatnya tidak dianggap
// memegang kunci akun.
func TestGoogleNewAccount(t *testing.T) {
	h := newGHub(t)
	in, link := h.ask(AskWeb, "", nil)
	q := h.toGoogle(link)
	for k, want := range map[string]string{"client_id": testkit.GClient, "response_type": "code", "scope": "openid email", "prompt": "select_account", "hl": "id",
		"redirect_uri": h.srv.URL + "/api/account/google/callback"} {
		if q.Get(k) != want {
			t.Errorf("permintaan ke Google: %s = %q, seharusnya %q", k, q.Get(k), want)
		}
	}
	in["ticket"] = h.ticket(h.pick(q, testkit.GSub, "Orang@Contoh.ID"))
	if out := h.ok("google/finish", "", in); out["step"] != "new" || out["email"] != testkit.GMail || out["token"] != nil || h.st.Has(testkit.GMail) {
		t.Fatalf("sebelum disetujui: %v", out)
	}
	out := h.ok("google/finish", "", testkit.With(in, "create", "1"))
	tok, _ := out["token"].(string)
	if !proto.BareToken(tok) || out["email"] != testkit.GMail || out["noPw"] != true || h.st.Who(tok) != testkit.GMail {
		t.Fatalf("akun baru: %v", out)
	}
	if code, out := h.post("google/finish", "", testkit.With(in, "create", "1")); code != 410 || out["why"] != proto.GoogleExpired {
		t.Errorf("tiket yang sudah dipakai: %d %v", code, out)
	}
	if out := h.ok("google/finish", "", func() map[string]string { // masuk lagi: tanpa pertanyaan
		in, link := h.ask(AskWeb, "", nil)
		return testkit.With(in, "ticket", h.visit(link, testkit.GSub, testkit.GMail))
	}()); out["email"] != testkit.GMail || out["token"] == nil || out["fresh"] != nil {
		t.Errorf("masuk kedua kali: %v", out)
	}
	for _, pw := range []string{"", "password-kuat-sekali", strings.Repeat("a", 64)} {
		if code, _ := h.post("login", "", map[string]string{"email": testkit.GMail, "password": pw}); code != 401 {
			t.Errorf("masuk dengan password %q: %d", pw, code)
		}
	}
	if code, _ := h.post("register", "", map[string]string{"email": testkit.GMail, "password": strings.Repeat("a", 64)}); code != 409 {
		t.Errorf("emailnya bisa didaftarkan lagi: %d", code)
	}
	h.st.TouchDevice(testkit.GMail, testkit.AcctPC, "PC-UJI", tok, nil)
	if d := h.st.Devices(testkit.GMail)[0]; !d.NoKey || d.Key != "" || d.Ended {
		t.Errorf("perangkatnya dianggap memegang kunci akun: %+v", d)
	}
	var me struct {
		Email        string
		Google, NoPw bool
	}
	if code, err := proto.AcctDo("GET", h.srv.URL, "me", nil, tok, &me); code != 200 || err != nil || me.Email != testkit.GMail || !me.Google || !me.NoPw {
		t.Errorf("status akunnya: %d %v %+v", code, err, me)
	}
}

// Akun yang sudah ada dengan email yang sama: hanya password akunnya yang menyambungkannya. Sesudah itu yang dikenali nomor akun Google,
// juga bila emailnya di Google berganti.
func TestGoogleLinkNeedsPassword(t *testing.T) {
	h := newGHub(t)
	auth, _ := proto.AcctSecrets(testkit.GMail, testkit.AcctPwOld)
	h.ok("register", "", map[string]string{"email": testkit.GMail, "password": auth})
	in, link := h.ask(proto.AskApp, "", nil)
	in["ticket"] = h.visit(link, testkit.GSub, testkit.GMail)
	for range 2 {
		for _, more := range []string{"", "1"} { // juga bila "buat akun baru" dipilih
			if out := h.ok("google/finish", "", testkit.With(in, "create", more)); out["step"] != "link" || out["email"] != testkit.GMail || out["token"] != nil || out["noPw"] != false {
				t.Fatalf("tanpa password akun: %v", out)
			}
		}
		if code, out := h.post("google/finish", "", testkit.With(in, "password", "bukan-password-nya")); code != 401 || out["token"] != nil {
			t.Fatalf("password salah: %d %v", code, out)
		}
	}
	if h.st.ByGoogle(testkit.GSub) != "" {
		t.Fatal("tersambung tanpa bukti")
	}
	out := h.ok("google/finish", "", testkit.With(in, "password", auth))
	tok, _ := out["token"].(string)
	if proto.BareToken(tok) || h.st.Who(tok) != testkit.GMail || h.st.ByGoogle(testkit.GSub) != testkit.GMail {
		t.Fatalf("password benar: %v", out)
	}
	h.st.TouchDevice(testkit.GMail, testkit.AcctPC, "PC-UJI", tok, nil)
	if d := h.st.Devices(testkit.GMail)[0]; d.NoKey || d.Key != keyNow {
		t.Errorf("perangkat yang memasukkan password akun: %+v", d)
	}
	bare := h.signedIn(testkit.GSub, "baru@contoh.id")
	if h.st.Who(bare) != testkit.GMail || h.st.Has("baru@contoh.id") {
		t.Errorf("email Google berganti: masuk sebagai %q", h.st.Who(bare))
	}
	// akun Google lain yang mendapat email itu tidak ikut masuk
	in, link = h.ask(AskWeb, "", nil)
	if out := h.ok("google/finish", "", testkit.With(in, "ticket", h.visit(link, "999", testkit.GMail))); out["step"] != "link" {
		t.Errorf("akun Google lain dengan email yang sama: %v", out)
	}
	if code, _ := h.post("login", "", map[string]string{"email": testkit.GMail, "password": auth}); code != 200 {
		t.Errorf("password akunnya tidak berlaku lagi: %d", code)
	}
}

// Tautan jebakan, dua arah. Yang mengirim tautan permintaannya sendiri tidak pernah mendapat tiketnya, dan yang membuka tautan hasil
// masuk orang lain tidak punya rahasianya.
func TestGoogleTrapLinks(t *testing.T) {
	for _, app := range []string{AskWeb, proto.AskApp, askDroid} {
		h := newGHub(t)
		evil, link := h.ask(app, "", nil)
		try := func(why string, in map[string]string) {
			t.Helper()
			if code, out := h.post("google/finish", "", testkit.With(in, "create", "1")); code != 410 || out["token"] != nil || out["email"] != nil {
				t.Errorf("%s, %s: %d %v", app, why, code, out)
			}
		}
		try("sebelum korban masuk", evil)
		ticket := h.visit(link, testkit.GSub, testkit.GMail) // korban membuka tautannya dan masuk
		try("peminta tanpa tiket", evil)
		try("peminta dengan tiket karangan", testkit.With(evil, "ticket", common.RandHex(32)))
		try("tiket tanpa rahasia peminta", map[string]string{"flow": evil["flow"], "ticket": ticket})
		try("tiket dengan rahasia permintaan lain", func() map[string]string {
			mine, _ := h.ask(app, "", nil)
			return map[string]string{"flow": evil["flow"], "secret": mine["secret"], "ticket": ticket}
		}())
		try("tiket untuk permintaan lain", func() map[string]string { mine, _ := h.ask(app, "", nil); return testkit.With(mine, "ticket", ticket) }())
		if h.st.Has(testkit.GMail) {
			t.Errorf("%s: akunnya dibuat tanpa diselesaikan", app)
		}
	}
	// halaman /google hanya menjawab yang memegang tiketnya, dan kembalinya hanya ke perangkat itu sendiri
	h := newGHub(t)
	for app, want := range map[string][2]string{proto.AskApp: {"http://127.0.0.1:8780/google/", "?hub=" + url.QueryEscape(h.srv.URL)}, askDroid: {"fargrip://google/", ""}} {
		in, link := h.ask(app, "", map[string]string{"name": "  PC\u202e\n JEBAKAN  "})
		ticket := h.visit(link, testkit.GSub, testkit.GMail)
		out := h.ok("google/look", "", map[string]string{"flow": in["flow"], "ticket": ticket})
		if out["back"] != want[0]+in["flow"]+"/"+ticket+want[1] || out["email"] != testkit.GMail || out["name"] != "PC JEBAKAN" || len(out["code"].(string)) != 7 {
			t.Errorf("%s: %v", app, out)
		}
		if code, out := h.post("google/look", "", map[string]string{"flow": in["flow"], "ticket": in["secret"]}); code != 410 || out["email"] != nil {
			t.Errorf("%s tanpa tiket: %d %v", app, code, out)
		}
	}
	for _, port := range []string{"", "0", "65536", "80/@contoh.id", "-1"} {
		if code, _ := h.post("google/start", "", map[string]string{"app": proto.AskApp, "hub": h.srv.URL, "port": port}); code != 400 {
			t.Errorf("port %q diterima: %d", port, code)
		}
	}
	if code, _ := h.post("google/start", "", map[string]string{"app": "lain"}); code != 400 {
		t.Errorf("peminta yang tidak dikenal: %d", code)
	}
}

// Aplikasi menyebut alamat hub yang dipakainya, dan alamat itu kembali bersama tiketnya. Yang diterima hanya alamat hub ini menurut setelannya.
func TestGoogleHubNames(t *testing.T) {
	g, err := newGoogleHub(testkit.GClient, testkit.GSecret, "https://Desk.contoh.id:443/, https://lama.contoh.id  https://desk.contoh.id:8443")
	if err != nil {
		t.Fatal(err)
	}
	if g.Site != "https://desk.contoh.id" {
		t.Errorf("alamat umumnya: %s", g.Site)
	}
	for s, want := range map[string]string{
		"https://desk.contoh.id": "https://desk.contoh.id", "https://DESK.contoh.id/": "https://desk.contoh.id", "https://lama.contoh.id:443": "https://lama.contoh.id",
		"https://desk.contoh.id:8443": "https://desk.contoh.id:8443", "https://desk.contoh.id:444": "", "http://desk.contoh.id": "", "https://jahat.contoh.id": "",
		"https://desk.contoh.id.jahat.id": "", "https://desk.contoh.id@jahat.contoh.id": "", "desk.contoh.id": "", "": "",
	} {
		if got := g.known(s); got != want {
			t.Errorf("%q dikenal sebagai %q, seharusnya %q", s, got, want)
		}
	}
	h := newGHub(t)
	for _, hub := range []string{"", "https://jahat.contoh.id"} {
		code, out := h.post("google/start", "", map[string]string{"app": proto.AskApp, "port": "8780", "hub": hub})
		if msg, _ := out["error"].(string); code != 409 || !strings.Contains(msg, h.srv.URL) || out["flow"] != nil {
			t.Errorf("aplikasi yang memakai hub %q: %d %v", hub, code, out)
		}
	}
	h.hub.Google.Names = append(h.hub.Google.Names, "https://lama.contoh.id")
	in, link := h.ask(proto.AskApp, "", map[string]string{"hub": "https://lama.contoh.id"})
	out := h.ok("google/look", "", map[string]string{"flow": in["flow"], "ticket": h.visit(link, testkit.GSub, testkit.GMail)})
	if back, _ := out["back"].(string); !strings.HasSuffix(back, "?hub=https%3A%2F%2Flama.contoh.id") || !strings.HasPrefix(link, h.srv.URL+"/google/") {
		t.Errorf("lewat alamat lama: dibuka %s, kembali ke %s", link, back)
	}
}

// Satu alamat tidak bisa menghalangi orang lain masuk: yang dibuka browser ikut dibatasi, permintaannya tidak bisa hidup selamanya, dan
// saat penuh yang dibuang milik alamat yang paling banyak menunggu.
func TestGoogleFlood(t *testing.T) {
	h := newGHub(t)
	open := func(addr, path string) int {
		r := httptest.NewRequest("GET", path, nil)
		r.RemoteAddr = addr + ":5000"
		w := httptest.NewRecorder()
		h.hub.Handler().ServeHTTP(w, r)
		return w.Code
	}
	for i, path := range []string{"/google/" + common.RandHex(16), GoogleBack + "?state=" + common.RandHex(48) + "&error=x"} {
		addr, n := fmt.Sprint("203.0.113.", i+10), 0
		for ; n < 500 && open(addr, path) == 303; n++ {
		}
		if n < 40 || n > 80 || open(addr, path) != 429 || open("203.0.113.99", path) != 303 {
			t.Errorf("%s: %d kali dari satu alamat", path, n)
		}
	}

	g, now := h.hub.Google, time.Now()
	g.Now = func() time.Time { return now }
	flow, _, _ := g.start(googleAsk{app: AskWeb})
	trip := func() bool {
		u, _ := url.Parse(g.leave(flow))
		_, ok := g.landed(u.Query().Get("state"))
		return ok && g.settle(flow, googleWho{}, proto.GoogleDenied) != ""
	}
	for i := range 3 { // dibatalkan di Google, berkali-kali
		if !trip() {
			t.Fatalf("kali ke-%d ditolak", i+1)
		}
		now = now.Add(9 * time.Minute)
	}
	if now = now.Add(4 * time.Minute); trip() {
		t.Error("permintaannya masih berlaku sesudah setengah jam")
	}
	flow, _, _ = g.start(googleAsk{app: AskWeb})
	n := 0
	for ; n < 100 && trip(); n++ {
	}
	if n != googleTries {
		t.Errorf("berangkat ke Google %d kali untuk satu permintaan", n)
	}

	g.asks = map[string]*googleAsk{}
	mine, _, _ := g.start(googleAsk{src: "orang lain"})
	for i := range googleMax + 50 {
		g.start(googleAsk{src: fmt.Sprint("banjir ", i%3)})
	}
	if len(g.asks) != googleMax || g.live(mine) == nil {
		t.Errorf("penuh: %d permintaan, milik orang lain masih ada: %v", len(g.asks), g.live(mine) != nil)
	}
}

// Hub versi lama yang sempat dijalankan lagi menulis ulang berkas akunnya tanpa mengenal Google. Pemilik akun yang hanya punya Google
// tetap bisa masuk sesudahnya, dan yang sudah punya password tidak terpengaruh.
func TestGoogleAfterOlderHub(t *testing.T) {
	h := newGHub(t)
	h.signedIn(testkit.GSub, testkit.GMail)
	older := func() *AccountStore {
		t.Helper()
		b, err := os.ReadFile(h.st.Path)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		json.Unmarshal(b, &m)
		users, _ := m["users"].(map[string]any)
		for _, u := range users {
			delete(u.(map[string]any), "google")
			delete(u.(map[string]any), "noPw")
		}
		if b, _ = json.Marshal(m); len(users) != 1 || bytes.Contains(b, []byte(`"noPw"`)) {
			t.Fatalf("berkas akunnya: %s", b)
		}
		p := filepath.Join(t.TempDir(), "acc.json")
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		st, err := openAccounts(p)
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	st := older()
	if google, noPw := st.ways(testkit.GMail); st.ByGoogle(testkit.GSub) != testkit.GMail || !google || !noPw || st.CheckPw(testkit.GMail, "") || st.CheckPw(testkit.GMail, testkit.GSub) {
		t.Errorf("sesudah hub lama: tersambung ke %q, google %v, tanpa password %v", st.ByGoogle(testkit.GSub), google, noPw)
	}
	auth, _ := proto.AcctSecrets(testkit.GMail, testkit.AcctPwOld)
	if _, e := h.st.firstPassword(testkit.GMail, auth, ""); e != nil {
		t.Fatal(e)
	}
	if st = older(); st.ByGoogle(testkit.GSub) != "" || !st.CheckPw(testkit.GMail, auth) {
		t.Errorf("yang sudah punya password: tersambung ke %q, password berlaku %v", st.ByGoogle(testkit.GSub), st.CheckPw(testkit.GMail, auth))
	}
}

// Batas per alamat: beberapa kali masuk berturut-turut tidak terhalang, banjir permintaan iya, dan menebak password akun lewat jalan ini
// memakai jatah yang sama dengan jalan masuk biasa.
func TestGoogleLimits(t *testing.T) {
	h := newGHub(t)
	from := func(addr, path string, body map[string]string) (int, map[string]any) {
		b, _ := json.Marshal(body)
		r := httptest.NewRequest("POST", "/api/account/"+path, bytes.NewReader(b))
		r.RemoteAddr = addr + ":5000"
		w := httptest.NewRecorder()
		h.hub.Handler().ServeHTTP(w, r)
		var out map[string]any
		json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}
	n := 0
	for ; n < 200; n++ {
		if code, _ := from("203.0.113.5", "google/start", map[string]string{"app": AskWeb}); code == 429 {
			break
		}
	}
	if n < 40 || n > 80 {
		t.Errorf("%d permintaan dari satu alamat dalam semenit", n)
	}
	auth, _ := proto.AcctSecrets(testkit.GMail, testkit.AcctPwOld)
	h.ok("register", "", map[string]string{"email": testkit.GMail, "password": auth})
	in, link := h.ask(AskWeb, "", nil)
	in["ticket"] = h.visit(link, testkit.GSub, testkit.GMail)
	wrong := 0
	for ; wrong < 50; wrong++ {
		if code, _ := from("203.0.113.6", "google/finish", testkit.With(in, "password", fmt.Sprint("tebakan-", wrong))); code == 429 {
			break
		}
	}
	if wrong > 8 {
		t.Errorf("%d tebakan password akun lewat jalan Google", wrong)
	}
	if code, _ := from("203.0.113.6", "login", map[string]string{"email": testkit.GMail, "password": auth}); code != 429 {
		t.Errorf("jatah tebakannya terpisah dari jalan masuk biasa: %d", code)
	}
}

// Terlalu banyak tebakan, terlalu lama, dan terlalu banyak permintaan.
func TestGoogleAskEnds(t *testing.T) {
	h := newGHub(t)
	in, link := h.ask(AskWeb, "", nil)
	good := testkit.With(in, "ticket", h.visit(link, testkit.GSub, testkit.GMail))
	for range googleTries {
		h.post("google/finish", "", testkit.With(in, "ticket", common.RandHex(32)))
	}
	if code, _ := h.post("google/finish", "", good); code != 410 {
		t.Errorf("masih berlaku sesudah %d tebakan: %d", googleTries, code)
	}
	g, add := h.hub.Google, time.Duration(0)
	g.Now = func() time.Time { return time.Now().Add(add) }
	_, link = h.ask(AskWeb, "", nil)
	q := h.toGoogle(link)
	add += proto.GoogleWait
	if code, to := h.get(link); code != 303 || to != "/google#habis" {
		t.Errorf("tautan yang sudah habis: %d %s", code, to)
	}
	if _, to := h.get(h.pick(q, testkit.GSub, testkit.GMail)); to != "/google#habis" {
		t.Errorf("kembali sesudah habis: %s", to)
	}
	in, link = h.ask(AskWeb, "", nil)
	add += proto.GoogleWait - time.Second
	good = testkit.With(in, "ticket", h.visitLate(link))
	add += proto.GoogleKnown - time.Second // sesudah kembali masih ada waktu untuk mengetik password
	if out := h.ok("google/finish", "", good); out["step"] != "new" {
		t.Errorf("sebelum habis: %v", out)
	}
	add += time.Second
	if code, _ := h.post("google/finish", "", testkit.With(good, "create", "1")); code != 410 || h.st.Has(testkit.GMail) {
		t.Errorf("sesudah habis: %d", code)
	}
	first, _, _ := g.start(googleAsk{app: AskWeb})
	add += time.Second
	for range googleMax {
		g.start(googleAsk{app: AskWeb})
	}
	if len(g.asks) != googleMax || g.asks[first] != nil {
		t.Errorf("%d permintaan ditunggu, yang tertua masih ada: %v", len(g.asks), g.asks[first] != nil)
	}
}

// visitLate: seperti visit, untuk jam hub yang sudah digeser tes (tokennya dibuat menurut jam itu).
func (h *gHub) visitLate(link string) string {
	h.g.Edit = func(c map[string]any) { c["exp"] = h.hub.Google.Now().Add(time.Hour).Unix() }
	defer func() { h.g.Edit = nil }()
	return h.visit(link, testkit.GSub, testkit.GMail)
}

// Isi token identitas diperiksa satu per satu.
func TestGoogleClaims(t *testing.T) {
	h := newGHub(t)
	for name, c := range map[string]struct {
		edit func(map[string]any)
		why  string // kosong = diterima
	}{
		"benar":                      {func(map[string]any) {}, ""},
		"iss tanpa https":            {func(c map[string]any) { c["iss"] = "accounts.google.com" }, ""},
		"email_verified teks":        {func(c map[string]any) { c["email_verified"] = "true" }, ""},
		"tanpa azp":                  {func(c map[string]any) { delete(c, "azp") }, ""},
		"iss lain":                   {func(c map[string]any) { c["iss"] = "https://accounts.google.com.contoh.id" }, proto.GoogleFailed},
		"aud lain":                   {func(c map[string]any) { c["aud"] = "lain.apps.googleusercontent.com" }, proto.GoogleFailed},
		"aud daftar":                 {func(c map[string]any) { c["aud"] = []string{testkit.GClient, "lain"} }, proto.GoogleFailed},
		"azp lain":                   {func(c map[string]any) { c["azp"] = "lain.apps.googleusercontent.com" }, proto.GoogleFailed},
		"nonce lain":                 {func(c map[string]any) { c["nonce"] = common.RandHex(32) }, proto.GoogleFailed},
		"tanpa nonce":                {func(c map[string]any) { delete(c, "nonce") }, proto.GoogleFailed},
		"habis":                      {func(c map[string]any) { c["exp"] = time.Now().Add(-time.Second).Unix() }, proto.GoogleFailed},
		"tanpa exp":                  {func(c map[string]any) { delete(c, "exp") }, proto.GoogleFailed},
		"tanpa sub":                  {func(c map[string]any) { delete(c, "sub") }, proto.GoogleFailed},
		"sub panjang":                {func(c map[string]any) { c["sub"] = strings.Repeat("1", 256) }, proto.GoogleFailed},
		"email belum diverifikasi":   {func(c map[string]any) { c["email_verified"] = false }, proto.GoogleUnsure},
		"email_verified tidak ada":   {func(c map[string]any) { delete(c, "email_verified") }, proto.GoogleUnsure},
		"email_verified teks lain":   {func(c map[string]any) { c["email_verified"] = "ya" }, proto.GoogleUnsure},
		"email dengan karakter aneh": {func(c map[string]any) { c["email"] = "a\n@contoh.id" }, proto.GoogleUnsure},
		"tanpa email":                {func(c map[string]any) { delete(c, "email") }, proto.GoogleUnsure},
	} {
		h.g.Edit = c.edit
		in, link := h.ask(AskWeb, "", nil)
		code, out := h.post("google/finish", "", testkit.With(in, "ticket", h.visit(link, testkit.GSub, testkit.GMail)))
		if c.why == "" && (code != 200 || out["step"] != "new") || c.why != "" && (out["why"] != c.why || code == 200 || out["email"] != nil) {
			t.Errorf("%s: %d %v", name, code, out)
		}
	}
	h.g.Edit, h.g.Down = nil, true
	in, link := h.ask(AskWeb, "", nil)
	if code, out := h.post("google/finish", "", testkit.With(in, "ticket", h.visit(link, testkit.GSub, testkit.GMail))); code != 502 || out["why"] != proto.GoogleFailed {
		t.Errorf("Google tidak menjawab: %d %v", code, out)
	}
}

// Alamat baliknya: state sekali pakai dan milik permintaan itu, dan yang dibatalkan bisa diulang dari tautan yang sama.
func TestGoogleCallback(t *testing.T) {
	h := newGHub(t)
	in, link := h.ask(proto.AskApp, "", nil)
	q := h.toGoogle(link)
	back := q.Get("redirect_uri")
	for _, bad := range []string{"", "x", common.RandHex(48), in["flow"], in["flow"] + common.RandHex(32), strings.Repeat("0", 96)} {
		if code, to := h.get(back + "?" + url.Values{"state": {bad}, "code": {"kode"}}.Encode()); code != 303 || to != "/google#habis" {
			t.Errorf("state %q: %d %s", bad, code, to)
		}
	}
	denied := back + "?" + url.Values{"state": {q.Get("state")}, "error": {"access_denied"}}.Encode()
	ticket := h.ticket(denied)
	if out := h.ok("google/look", "", map[string]string{"flow": in["flow"], "ticket": ticket}); out["why"] != proto.GoogleDenied || out["email"] != "" {
		t.Errorf("dibatalkan: %v", out)
	}
	if _, to := h.get(denied); to != "/google#habis" {
		t.Errorf("state dipakai dua kali: %s", to)
	}
	q2 := h.toGoogle(link) // Coba lagi
	if q2.Get("state") == q.Get("state") || q2.Get("nonce") == q.Get("nonce") || q2.Get("code_challenge") == q.Get("code_challenge") {
		t.Error("percobaan kedua memakai nilai yang sama")
	}
	_, to := h.get(h.pick(q2, testkit.GSub, testkit.GMail))
	if !strings.HasPrefix(to, "/google?l=id#"+in["flow"]+".") {
		t.Errorf("kembali ke halaman perantara: %s", to)
	}
	if code, _ := h.post("google/finish", "", testkit.With(in, "ticket", ticket)); code != 410 {
		t.Errorf("tiket lama masih berlaku: %d", code)
	}
	if out := h.ok("google/finish", "", testkit.With(in, "ticket", to[strings.LastIndex(to, ".")+1:])); out["step"] != "new" {
		t.Errorf("percobaan kedua: %v", out)
	}
	_, web := h.ask(AskWeb, "", nil)
	if _, to := h.get(h.pick(h.toGoogle(web), testkit.GSub, testkit.GMail)); !strings.HasPrefix(to, "/login#google=") {
		t.Errorf("halaman hub kembali ke %s", to)
	}
	if code, to := h.get(h.srv.URL + "/google/" + common.RandHex(16)); code != 303 || to != "/google#habis" {
		t.Errorf("permintaan yang tidak ada: %d %s", code, to)
	}
}

// Akun tanpa password akun: yang biasanya meminta password meminta bukti dari Google. Token curian saja tidak cukup untuk membuat
// password, menghapus akun, atau memutus Google.
func TestGoogleOnlyAccountProof(t *testing.T) {
	h := newGHub(t)
	mine, other := h.signedIn(testkit.GSub, testkit.GMail), h.signedIn(testkit.GSub, testkit.GMail)
	h.st.TouchDevice(testkit.GMail, "222222222", "PC-LAIN", other, nil)
	auth, _ := proto.AcctSecrets(testkit.GMail, testkit.AcctPwNew)
	for _, path := range []string{"password", "delete", "google/cut"} {
		for _, body := range []map[string]string{{"new": auth}, {"new": auth, "password": auth}, {"new": auth, "flow": common.RandHex(16), "secret": common.RandHex(32), "ticket": common.RandHex(32)}} {
			if code, _ := h.post(path, mine, body); code == 200 {
				t.Fatalf("%s dengan token saja: %v", path, body)
			}
		}
		h.hub.acctLim.mine.Forget(testkit.GMail)
	}
	sure := func(tok, sub string) map[string]string {
		in, link := h.ask(proto.AskApp, tok, map[string]string{"aim": proto.AimSure})
		if q := h.toGoogle(link); q.Get("login_hint") != h.st.Who(tok) {
			t.Errorf("Google tidak diberi tahu akunnya: %v", q)
		}
		return testkit.With(in, "ticket", h.visit(link, sub, testkit.GMail))
	}
	if code, _ := h.post("google/start", "", map[string]string{"app": AskWeb, "aim": proto.AimSure}); code != 401 {
		t.Errorf("memastikan tanpa masuk akun: %d", code)
	}
	if code, out := h.post("google/finish", "", sure(mine, "999")); code != 403 || out["why"] != proto.GoogleOther {
		t.Errorf("akun Google lain: %d %v", code, out)
	}
	if code, out := h.post("password", mine, testkit.With(sure(mine, "999"), "new", auth)); code != 403 {
		t.Errorf("password dengan akun Google lain: %d %v", code, out)
	}
	// bukti masuk biasa, atau bukti untuk akun lain, tidak berlaku di sini
	in, link := h.ask(AskWeb, "", nil)
	if code, _ := h.post("delete", mine, testkit.With(in, "ticket", h.visit(link, testkit.GSub, testkit.GMail))); code == 200 {
		t.Fatal("permintaan masuk biasa bisa menghapus akun")
	}
	intruder := h.signedIn("999", "lain@contoh.id")
	if code, _ := h.post("delete", mine, sure(intruder, "999")); code == 200 {
		t.Fatal("bukti untuk akun lain bisa menghapus akun ini")
	}
	proof := sure(mine, testkit.GSub)
	if out := h.ok("google/finish", "", proof); out["step"] != "sure" || out["token"] != nil || out["email"] != nil {
		t.Errorf("sudah dipastikan: %v", out)
	}
	if code, _ := h.post("password", mine, testkit.With(proof, "new", "pendek")); code != 400 {
		t.Errorf("password terlalu pendek: %d", code)
	}
	out := h.ok("password", mine, testkit.With(proof, "new", auth))
	tok, _ := out["token"].(string)
	if proto.BareToken(tok) || h.st.Who(tok) != testkit.GMail || h.st.Who(mine) != "" {
		t.Errorf("password pertama: %v, token lamanya masih berlaku: %v", out, h.st.Who(mine) != "")
	}
	if h.st.Who(other) != testkit.GMail {
		t.Error("perangkat lain ikut keluar, padahal belum ada kunci yang berganti")
	}
	if code, _ := h.post("password", tok, testkit.With(proof, "new", auth)); code == 200 {
		t.Error("buktinya bisa dipakai dua kali")
	}
	if google, noPw := h.st.ways(testkit.GMail); !google || noPw {
		t.Errorf("sesudah punya password: Google %v, tanpa password %v", google, noPw)
	}
	h.ok("login", "", map[string]string{"email": testkit.GMail, "password": auth})
	// sekarang Google bisa diputus dengan password itu; yang masuk hanya lewat Google ikut keluar
	if code, _ := h.post("google/cut", tok, map[string]string{"password": "salah"}); code != 403 {
		t.Errorf("memutus dengan password salah: %d", code)
	}
	h.ok("google/cut", tok, map[string]string{"password": auth})
	if h.st.ByGoogle(testkit.GSub) != "" || h.st.Who(other) != "" || h.st.Who(tok) != testkit.GMail {
		t.Errorf("sesudah diputus: masih tersambung %q, perangkat lewat Google %q, yang memakai password %q", h.st.ByGoogle(testkit.GSub), h.st.Who(other), h.st.Who(tok))
	}
	if why := h.st.whyGone(other); why != proto.AcctEnded {
		t.Errorf("sebab perangkat itu keluar: %q", why)
	}
	// akun Google yang sama masih bisa menghapus akunnya sendiri selama tersambung
	solo := h.signedIn("555", "solo@contoh.id")
	in, link = h.ask(AskWeb, solo, map[string]string{"aim": proto.AimSure})
	h.ok("delete", solo, testkit.With(in, "ticket", h.visit(link, "555", "solo@contoh.id")))
	if h.st.Has("solo@contoh.id") || h.st.Who(solo) != "" {
		t.Error("akunnya masih ada")
	}
}

// Kode lupa password membuktikan pemegang email itu sekarang: akun Google yang lama terputus, kecuali yang baru saja dipastikan bersama
// kode itu.
func TestGoogleReset(t *testing.T) {
	t.Run("sekaligus", func(t *testing.T) { googleReset(t, false) }) // aplikasi sebelum 0.3.2
	t.Run("bertahap", func(t *testing.T) { googleReset(t, true) })
}

func googleReset(t *testing.T, steps bool) {
	h := newGHub(t)
	mail, msgs := fakeSMTP(t)
	h.st.Mail = mail
	auth, _ := proto.AcctSecrets(testkit.GMail, testkit.AcctPwNew)
	reset := func(in map[string]string) map[string]any {
		t.Helper()
		h.ok("forgot", "", map[string]string{"email": testkit.GMail})
		m := <-msgs
		i := strings.Index(m, "account password: ")
		in = testkit.With(in, "email", testkit.GMail, "code", m[i+18:i+24])
		if steps {
			in["reset"] = h.ok("forgot/check", "", in)["reset"].(string)
		}
		return h.ok("forgot", "", testkit.With(in, "new", auth))
	}
	old := h.signedIn(testkit.GSub, testkit.GMail)
	out := reset(map[string]string{"id": testkit.AcctPC})
	if out["cut"] != true || out["google"] != nil || h.st.ByGoogle(testkit.GSub) != "" || h.st.Who(old) != "" {
		t.Errorf("reset biasa: %v, masih tersambung ke %q", out, h.st.ByGoogle(testkit.GSub))
	}
	if _, noPw := h.st.ways(testkit.GMail); noPw {
		t.Error("masih dianggap tanpa password")
	}
	in, link := h.ask(AskWeb, "", nil)
	in["ticket"] = h.visit(link, "777", testkit.GMail) // akun Google lain dengan email itu
	if out = h.ok("google/finish", "", in); out["step"] != "link" {
		t.Fatalf("sebelum reset: %v", out)
	}
	if code, _ := h.post("forgot", "", testkit.With(in, "email", testkit.GMail, "code", "000000", "new", auth)); code != 400 {
		t.Errorf("kode salah: %d", code)
	}
	if out = reset(in); out["google"] != true || out["cut"] != nil || h.st.ByGoogle("777") != testkit.GMail {
		t.Errorf("reset dengan bukti dari Google: %v, tersambung ke %q", out, h.st.ByGoogle("777"))
	}
	// bukti untuk email lain tidak menyambungkan apa pun
	in, link = h.ask(AskWeb, "", nil)
	in["ticket"] = h.visit(link, "888", "lain@contoh.id")
	if out = reset(in); out["cut"] != true || h.st.ByGoogle("888") != "" {
		t.Errorf("reset dengan akun Google beremail lain: %v", out)
	}
}

// Alamat pengelola hub (-admin): yang membuat akunnya menjadi admin, jadi tidak bisa lewat Google juga.
func TestGoogleAdminAddress(t *testing.T) {
	h := newGHub(t)
	h.st.keep = func(email string) bool { return email == testkit.GMail }
	in, link := h.ask(AskWeb, "", nil)
	if code, out := h.post("google/finish", "", testkit.With(in, "ticket", h.visit(link, testkit.GSub, testkit.GMail), "create", "1")); code != 403 || out["token"] != nil || h.st.Has(testkit.GMail) {
		t.Errorf("akun pengelola dibuat lewat Google: %d %v", code, out)
	}
}

// Alamatnya dari setelan, bukan dari header Host; hub tanpa kunci Google, dan akun tanpa Google, dijawab seperti sebelum ada Google.
func TestGoogleSettings(t *testing.T) {
	h := newGHub(t)
	req := httptest.NewRequest("POST", "http://jahat.contoh.id/api/account/google/start", strings.NewReader(`{"app":"web"}`))
	req.Header.Set("X-Forwarded-Host", "jahat.contoh.id")
	w := httptest.NewRecorder()
	h.hub.Handler().ServeHTTP(w, req)
	var out struct{ URL string }
	json.Unmarshal(w.Body.Bytes(), &out)
	if !strings.HasPrefix(out.URL, h.srv.URL+"/google/") {
		t.Errorf("alamatnya mengikuti header Host: %s", w.Body)
	}
	if q := h.toGoogle(out.URL); q.Get("redirect_uri") != h.srv.URL+GoogleBack {
		t.Errorf("alamat balik: %s", q.Get("redirect_uri"))
	}
	version := func(hub *Hub) string {
		w := httptest.NewRecorder()
		hub.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/api/version", nil))
		return w.Body.String()
	}
	if s := version(h.hub); !strings.Contains(s, `"google":"`+h.srv.URL+`"`) {
		t.Errorf("hub tidak menyebutnya: %s", s)
	}
	for _, bad := range [][3]string{{"", testkit.GSecret, "https://contoh.id"}, {testkit.GClient, "", "https://contoh.id"}, {testkit.GClient, testkit.GSecret, ""}, {testkit.GClient, testkit.GSecret, "http://contoh.id"},
		{testkit.GClient, testkit.GSecret, "https://contoh.id http://lama.contoh.id"}, {testkit.GClient, testkit.GSecret, "https://contoh.id/hub"}, {testkit.GClient, testkit.GSecret, "contoh.id"}, {testkit.GClient, testkit.GSecret, "https://a@contoh.id"}} {
		if hub := NewHub(nil); hub.EnableGoogle(bad[0], bad[1], bad[2]) == nil || hub.Google != nil {
			t.Errorf("setelan diterima: %q", bad)
		}
	}
	hub, st, _ := realHub(t)
	auth, _ := proto.AcctSecrets(testkit.AcctMail, testkit.AcctPwOld)
	_, reg := hubPost(t, hub.URL, "register", "", map[string]string{"email": testkit.AcctMail, "password": auth})
	tok := reg["token"].(string)
	for _, path := range []string{"google/start", "google/finish", "google/look", "google/cut"} {
		if code, _ := hubPost(t, hub.URL, path, tok, map[string]string{"app": AskWeb}); code != 404 {
			t.Errorf("%s di hub tanpa Google: %d", path, code)
		}
	}
	var me map[string]any
	proto.AcctDo("GET", hub.URL, "me", nil, tok, &me)
	if len(me) != 1 || me["email"] != testkit.AcctMail {
		t.Errorf("status akun tanpa Google: %v", me)
	}
	st.Mu.Lock()
	b, _ := json.Marshal(st)
	st.Mu.Unlock()
	for _, k := range []string{"google", "noPw", "noKey"} {
		if bytes.Contains(b, []byte(k)) {
			t.Errorf("berkas akun tanpa Google memuat %q", k)
		}
	}
	resp, err := http.Get(hub.URL + "/api/version")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var v map[string]any
	json.NewDecoder(resp.Body).Decode(&v)
	if _, ok := v["google"]; ok || v["hub"] == nil {
		t.Errorf("hub tanpa Google menyebutnya: %v", v)
	}
}

// Log hub disimpan lebih lama daripada akunnya: tidak ada email, nomor akun, kode, atau rahasia di sana.
func TestGoogleLogsNothing(t *testing.T) {
	common.RareLog.Mu.Lock()
	clear(common.RareLog.At) // tes lain sudah mencatat kegagalan yang sama
	common.RareLog.Mu.Unlock()
	var buf bytes.Buffer
	log.SetOutput(&buf)
	defer log.SetOutput(log.Default().Writer())
	h := newGHub(t)
	in, link := h.ask(AskWeb, "", nil)
	back := h.pick(h.toGoogle(link), testkit.GSub, testkit.GMail)
	ticket := h.ticket(back)
	out := h.ok("google/finish", "", testkit.With(in, "ticket", ticket, "create", "1"))
	h.g.Down = true
	_, link = h.ask(AskWeb, "", nil)
	h.visit(link, testkit.GSub, testkit.GMail)
	h.g.Down, h.g.Edit = false, func(c map[string]any) { c["aud"] = "lain" }
	_, link = h.ask(AskWeb, "", nil)
	h.visit(link, testkit.GSub, testkit.GMail)
	u, _ := url.Parse(back)
	if w := testkit.Leaked(buf.String(), testkit.GSecret, testkit.GMail, testkit.GSub, u.Query().Get("code"), ticket, in["secret"], out["token"].(string)); w != "" {
		t.Errorf("log memuat rahasia (%s): %s", w, buf.String())
	}
	if !strings.Contains(buf.String(), "google:") {
		t.Errorf("kegagalannya tidak dicatat: %s", buf.String())
	}
}

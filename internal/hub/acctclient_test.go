package hub

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"fargrip/internal/common"
	"fargrip/internal/config"
	"fargrip/internal/proto"
	"fargrip/internal/testkit"
	"fargrip/internal/wake"
)

// Alamat yang sama dibatasi, dan nilai yang salah tidak membuat hub menulis berkas akun. Jatah masuk akun tidak ikut
// berkurang, dan keluar akun dengan tokennya sendiri tidak dibatasi: aplikasi lama tidak mengulangnya.
func TestLeftIsLimited(t *testing.T) {
	h := newWolHub(t)
	const mail = "a@contoh.id"
	tok := h.token(mail)
	bad := proto.NewLeft(h.url, tok, time.Now().Unix())
	bad.Out = proto.LogoutSecret("lain")
	if h.Accts.Who(tok) != mail {
		t.Fatal("token uji")
	}
	os.Remove(h.Accts.Path)
	for i := 1; i <= 10; i++ {
		if code, out := hubPost(t, h.url, "logout", "", map[string]string{"tok": bad.Tok, "out": bad.Out}); code != 200 || out["left"] != nil {
			t.Fatalf("percobaan ke-%d: %d %v", i, code, out)
		}
	}
	if _, err := os.Stat(h.Accts.Path); !os.IsNotExist(err) {
		t.Fatalf("nilai yang salah membuat hub menulis berkas akun: %v", err)
	}
	good := proto.NewLeft(h.url, tok, time.Now().Unix())
	if code, _ := hubPost(t, h.url, "logout", "", map[string]string{"tok": good.Tok, "out": good.Out}); code != 429 {
		t.Fatalf("percobaan ke-11: %d", code)
	}
	if good.Send() || h.Accts.Who(tok) != mail {
		t.Fatal("pesan yang ditolak karena batas dianggap sampai")
	}
	if code, _ := hubPost(t, h.url, "login", "", map[string]string{"email": mail, "password": "salah"}); code != 401 {
		t.Fatalf("masuk akun dari alamat itu: %d", code)
	}
	if hubPost(t, h.url, "logout", tok, nil); h.Accts.Who(tok) != "" {
		t.Fatal("keluar akun dengan tokennya sendiri ikut dibatasi")
	}
}

// Dua bentuk lama di config.json, hanya di build uji: yang berisi token diubah lalu sampai, juga ke hub yang tidak pernah
// melihat tokennya lagi sesudah diperbarui; yang hanya berisi hash token dibuang.
func TestEarlierLeftIsConverted(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("APPDATA", dir)
	h := newWolHub(t)
	const mail = "a@contoh.id"
	write := func(left string) {
		t.Helper()
		os.MkdirAll(filepath.Dir(config.ConfigPath()), 0o700)
		raw := fmt.Sprintf(`{"id":"111222333","password":"pw","key":"%s","accountLeft":[%s]}`, strings.Repeat("k", 32), left)
		if err := os.WriteFile(config.ConfigPath(), []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	at := time.Now().Add(-time.Hour).Unix()
	for _, restarted := range []bool{false, true} {
		tok := h.token(mail)
		if !restarted {
			h.Accts.Mu.Lock()
			x := h.Accts.Tokens[proto.TokenKey(tok)]
			x.Out = "" // dari hub versi lama
			h.Accts.Tokens[proto.TokenKey(tok)] = x
			h.Accts.Mu.Unlock()
		}
		write(fmt.Sprintf(`{"hub":"%s","accountToken":"%s","at":%d}`, h.url, tok, at))
		c := config.LoadConfig()
		if b, _ := os.ReadFile(config.ConfigPath()); strings.Contains(string(b), tok) || strings.Contains(string(b), "accountToken") {
			t.Fatalf("tokennya masih di config.json: %s", b)
		}
		if restarted { // aplikasi ditutup sebelum pesannya sampai
			c = config.LoadConfig()
			if len(c.AcctLeft) != 1 || c.AcctLeft[0] != proto.NewLeft(h.url, tok, at) {
				t.Fatalf("sesudah dimulai ulang: %+v", c.AcctLeft)
			}
		}
		if len(c.AcctLeft) != 1 || c.AcctLeft[0].Retry(time.Now()) == "" || h.Accts.Who(tok) != "" {
			t.Fatalf("dimulai ulang %v: pesan bentuk lama tidak sampai: %d pesan", restarted, len(c.AcctLeft))
		}
	}
	now, _ := json.Marshal(proto.NewLeft(h.url, "tok", at))
	write(fmt.Sprintf(`{"hub":"%s","tok":"%s","at":%d},%s`, h.url, proto.TokenKey("tok"), at, now))
	if c := config.LoadConfig(); len(c.AcctLeft) != 1 || c.AcctLeft[0] != proto.NewLeft(h.url, "tok", at) || !slices.Equal(config.LoadConfig().AcctLeft, c.AcctLeft) {
		t.Fatalf("bentuk yang hanya berisi hash token: %+v", c.AcctLeft)
	}
}

// Tautan dari aplikasi: alamat hub, lalu kode di belakang '#'. Hanya tautan penjaga yang memuat paruh pemeriksa kunci
// bangun; benihnya tidak pernah ada di tautan mana pun, dan hub tidak pernah menerima paruhnya.
func TestAppPairLink(t *testing.T) {
	h := newBangunHub(t)
	tok := h.token(wakerMail)
	app := newFakeApp(h.url, proto.AcctSess{Email: wakerMail, Token: tok, Key: testkit.SimKey})
	keys := ""
	app.Wake = func(got string) string {
		if got != tok {
			t.Errorf("kunci diminta untuk token lain")
		}
		return keys
	}
	pair := func(kind string) (int, map[string]any) {
		return app.post(map[string]string{"action": "pair", "kind": kind, "name": "Ruang  tamu"})
	}
	if code, out := pair(proto.WakerGuard); code != 409 || out["error"] == nil {
		t.Fatalf("penjaga tanpa kunci bangun: %d %v", code, out)
	}
	keys = testkit.WolKey + " " + testkit.WolKeyAlien
	for kind, halves := range map[string]int{wakerPhone: 0, proto.WakerGuard: 2} {
		code, out := pair(kind)
		link, _ := out["link"].(string)
		rest, ok := strings.CutPrefix(link, h.url+"/bangun#")
		if code != 200 || !ok || out["minutes"] != 10.0 || out["name"] != "Ruang tamu" || strings.Contains(link, testkit.WolKey) || strings.Contains(link, testkit.WolKeyAlien) {
			t.Fatalf("%s: %d %v", kind, code, out)
		}
		once, half, _ := strings.Cut(rest, ".")
		if ring := wake.OpenHalves(half); len(ring) != halves || (halves > 0 && !slices.Equal(ring.Tags(testHome(1)), wake.OpenRing(keys).Tags(testHome(1)))) {
			t.Fatalf("%s: %d paruh kunci", kind, len(ring))
		}
		if code, _, _ := h.do("POST", "/api/bangun/pasang", jar{origin: h.url}, map[string]string{"code": once, "kind": kind}); code != 200 {
			t.Fatalf("%s: kode dari tautan ditolak: %d", kind, code)
		}
	}
	h.Accts.Mu.Lock()
	seen := h.seen.String()
	h.Accts.Mu.Unlock()
	for _, k := range wake.OpenRing(keys) {
		if strings.Contains(seen, k.Half()) || strings.Contains(seen, k.Half()[64:]) {
			t.Fatal("paruh kunci sampai ke hub")
		}
	}
	_, out := app.devs("GET", nil)
	guards := out["guards"].([]any)
	if len(guards) != 2 {
		t.Fatalf("daftar: %v", out)
	}
	id := guards[0].(map[string]any)["id"].(string)
	if code, _ := app.post(map[string]string{"action": "unpair", "id": id}); code != 200 || len(h.rows(tok)) != 1 {
		t.Fatalf("mengeluarkan: %d", code)
	}

	// hub versi lama: tidak ada jalannya, dan daftarnya tidak menyebut guards
	was := newFakeApp(testkit.NewFakeHub(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/account/devices" {
			http.NotFound(w, r)
			return
		}
		common.WriteJSON(w, map[string]any{"devices": []any{}})
	}).URL, proto.AcctSess{Email: wakerMail, Token: tok, Key: testkit.SimKey})
	was.Wake = app.Wake
	for _, action := range []string{"pair", "unpair"} {
		if code, out := was.post(map[string]string{"action": action, "kind": proto.WakerGuard, "name": "x", "id": id}); code != 404 || !strings.Contains(fmt.Sprint(out["error"]), "Perbarui server") {
			t.Fatalf("%s di hub lama: %d %v", action, code, out)
		}
	}
	if _, out := was.devs("GET", nil); out["guards"] != nil {
		t.Fatalf("daftar dari hub lama: %v", out)
	}
}

// Hub yang berbohong tidak bisa menyelipkan kuncinya sendiri, atau tanda kutip, ke tautan lewat kodenya.
func TestPairLinkRejectsForgedCode(t *testing.T) {
	good := strings.Repeat("0a", 16)
	code := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in acctIn
		json.NewDecoder(r.Body).Decode(&in)
		common.WriteJSON(w, wake.PairRep{Code: code, Kind: in.Kind, Name: in.Name, Minutes: 10})
	}))
	defer srv.Close()
	app := newFakeApp(srv.URL, proto.AcctSess{Email: wakerMail, Token: "tok", Key: testkit.SimKey})
	app.Wake = func(string) string { return testkit.WolKey }
	for _, kind := range []string{wakerPhone, proto.WakerGuard} {
		for _, x := range []string{good, "", good + "." + wolAlien[0].Half(), good[2:] + "'; ", good + "\n", strings.ToUpper(good)} {
			code = x
			want := 502
			if x == good {
				want = 200
			}
			if got, out := app.post(map[string]string{"action": "pair", "kind": kind, "name": "x"}); got != want || (out["link"] != nil) != (x == good) {
				t.Errorf("%s, kode %.40q: %d %v", kind, x, got, out)
			}
		}
	}
}

// Hub bawaan tidak pernah melihat PC tanpa akun, jadi pesan keluar yang tidak sampai disimpan aplikasi dan diulang.
func TestLogoutRetriedUntilHubAnswers(t *testing.T) {
	h := newWolHub(t)
	const mail = "a@contoh.id"
	tok := h.token(mail)
	_, off := h.host(testkit.WolTarget, tok, testkit.WolKey, testHome(1), testkit.WolMacs, false)
	off()
	var answer http.HandlerFunc // yang menjawab di alamat hub sekarang
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { answer(w, r) }))
	defer srv.Close()
	var left []proto.AcctLeft
	app := newFakeApp(srv.URL, proto.AcctSess{Email: mail, Token: tok, Key: testkit.WolKey})
	app.Late = func(l proto.AcctLeft) { left = proto.AddLeft(left, l) }
	// Akun dan pesan keluarnya tersimpan bersama: tidak ada simpanan antara yang masih berisi akun (acctclient.go).
	saves, edit := 0, app.Edit
	app.Edit = func(f func(*proto.AcctSess) bool) {
		edit(func(s *proto.AcctSess) bool {
			before := len(left)
			changed := f(s)
			if changed {
				saves++
			}
			if changed && (*s != proto.AcctSess{} || len(left) != before+1) {
				t.Errorf("simpanan ke-%d: masih berakun %v, %d pesan keluar", saves, *s != proto.AcctSess{}, len(left)-before)
			}
			return changed
		})
	}

	answer = testkit.HubSays(502, "Bad Gateway")
	if code, out := app.post(map[string]string{"action": "logout"}); code != 200 || out["loggedIn"] != false {
		t.Fatalf("keluar lokal harus tetap jalan: %d %v", code, out)
	}
	if saves != 1 || len(left) != 1 || left[0].Hub != srv.URL || left[0].Tok != proto.TokenKey(tok) || left[0].Out != proto.LogoutSecret(tok) || time.Since(time.Unix(left[0].At, 0)) > time.Minute {
		t.Fatalf("pesan keluar yang tidak sampai: %d disimpan, %d kali simpan", len(left), saves)
	}
	answer = testkit.HubSays(200, "<html>Masuk ke Wi-Fi</html>")
	if left[0].Send() || h.Accts.Who(tok) != mail {
		t.Fatal("halaman lain di alamat hub dianggap jawaban hub")
	}
	// 404 dari proxy selagi hub mati; 405 dari hub sesudah pengalihan 301 mengubah POST menjadi GET
	moved := func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, h.url+r.URL.Path, http.StatusMovedPermanently)
	}
	for name, a := range map[string]http.HandlerFunc{"404": testkit.HubSays(404, "404 page not found"), "301": moved} {
		if answer = a; left[0].Retry(time.Now()) != "" || h.Accts.Who(tok) != mail {
			t.Fatalf("%s: pesan keluar dianggap sampai", name)
		}
	}
	// hub yang tidak pernah kembali: pesannya dibuang sesudah tokennya pasti kedaluwarsa, tidak lebih awal
	if at := time.Unix(left[0].At, 0); left[0].Retry(at.Add(proto.TokenTTL-time.Hour)) != "" || left[0].Retry(at.Add(proto.TokenTTL+time.Hour)) == "" {
		t.Fatal("pesan keluar dibuang pada waktu yang salah")
	}
	// hub versi lama menjawab {ok:true} tanpa mencabut apa pun: diulang terus
	answer = testkit.HubSays(200, `{"ok":true}`)
	if left[0].Retry(time.Now()) != "" {
		t.Fatal("{ok:true} dari hub versi lama dianggap selesai")
	}
	// yang tersimpan bukan token, dan tidak bisa dipakai sebagai token
	b, _ := json.Marshal(left)
	if code, _ := hubPost(t, h.url, "me", left[0].Tok, nil); strings.Contains(string(b), tok) || code != 401 || h.Accts.Who(left[0].Tok) != "" {
		t.Fatalf("hash yang tersimpan dipakai sebagai token: %d, %s", code, b)
	}
	h.Accts.Logout(left[0].Tok) // juga bukan sebagai token yang keluar
	if h.Accts.Who(tok) != mail {
		t.Fatal("hash dianggap token saat keluar")
	}
	answer = h.Handler().ServeHTTP
	if left[0].Retry(time.Now()) == "" || h.Accts.Who(tok) != "" {
		t.Fatal("pesan keluar yang diulang tidak mencabut token")
	}
	if d := h.dev(mail, testkit.WolTarget); len(d.Macs) != 0 || d.Net != "" || d.Sig != "" {
		t.Fatalf("MAC masih ada di akun: %+v", d)
	}
	if left = proto.DropLeft(left, left[0]); len(left) != 0 {
		t.Fatal("pesan yang sudah sampai masih disimpan")
	}
	// yang langsung sampai tidak disimpan
	app = newFakeApp(srv.URL, proto.AcctSess{Email: mail, Token: h.token(mail), Key: testkit.WolKey})
	app.Late = func(proto.AcctLeft) { t.Error("pesan keluar yang sampai ikut disimpan") }
	app.post(map[string]string{"action": "logout"})
}

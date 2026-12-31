//go:build windows

package host

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"fargrip/internal/account"
	"fargrip/internal/config"
	"fargrip/internal/hub"
	"fargrip/internal/proto"
	"fargrip/internal/testkit"
)

// Lapisan Windows dari akun: /api/local/account dan daftar mesinnya memakai hub dari Pengaturan dan menyimpan hasilnya
// di config.json. Alur dan isi permintaannya sendiri diuji di acctclient_test.go.
func TestServeAccountConfig(t *testing.T) {
	t.Setenv("APPDATA", t.TempDir()) // config.json uji, bukan milik pengguna Windows ini
	_, key := proto.AcctSecrets(testkit.AcctMail, testkit.AcctPwOld)
	// config dari versi lama: sudah masuk akun, belum punya kunci akun
	h := &Host{Cfg: &config.Config{ID: "111222333", Password: "pw-pc", Key: strings.Repeat("k", 32), AcctEmail: testkit.AcctMail, AcctToken: "tok-lama"}}
	call := func(hub *testkit.FakeHub, method string, body map[string]string) (int, map[string]any) {
		t.Helper()
		h.Cfg.Hub = hub.URL
		code, out := testkit.PageCall(h.serveAccount, method, "/api/local/account", body)
		for _, q := range hub.Take() {
			if e := testkit.Leaked(q.Raw, testkit.AcctPwOld, testkit.AcctPwNew, key); e != "" {
				t.Errorf("%s memuat %s", q.Path, e)
			}
		}
		return code, out
	}
	refuse := testkit.NewFakeHub(t, testkit.HubSays(403, `{"error":"Password lama salah"}`))
	if _, out := call(refuse, "GET", nil); out["loggedIn"] != true || out["hasKey"] != false || out["email"] != testkit.AcctMail {
		t.Fatalf("status akun dari config lama: %v", out)
	}
	for _, action := range []string{"password", "delete"} {
		if code, out := call(refuse, "POST", map[string]string{"action": action, "password": testkit.AcctPwOld, "new": testkit.AcctPwNew}); code != 403 || out["error"] != account.AcctBadPw {
			t.Fatalf("%s ditolak: %d %v", action, code, out)
		}
	}
	login := map[string]string{"action": "login", "email": testkit.AcctMail, "password": testkit.AcctPwOld}
	if code, out := call(testkit.NewFakeHub(t, testkit.HubSays(401, `{"error":"Email atau password salah"}`)), "POST", login); code != 401 || out["error"] != account.AcctBadLogin {
		t.Fatalf("masuk ditolak: %d %v", code, out)
	}
	if h.Cfg.AcctToken != "tok-lama" || h.Cfg.AcctKey != "" {
		t.Fatalf("penolakan mengubah akun tersimpan: %+v", h.Cfg)
	}
	// tanpa kunci akun, masuk ulang pun ditolak (di atas): Pengaturan tidak boleh menyarankannya
	onlyAcct := httptest.NewRequest("POST", "/api/local/settings", strings.NewReader(`{"verify":"acct"}`))
	if msg := h.applySettings(onlyAcct); !strings.Contains(msg, "buat atau masukkan password akun") || strings.Contains(msg, "masuk ulang") {
		t.Fatalf("mode hanya-akun di PC tanpa kunci akun: %q", msg)
	}

	if code, out := call(testkit.NewFakeHub(t, testkit.HubSays(200, `{"email":"`+testkit.AcctMail+`","token":"tok-baru"}`)), "POST", login); code != 200 || out["hasKey"] != true {
		t.Fatalf("masuk: %d %v", code, out)
	}
	if c := config.LoadConfig(); c.AcctEmail != testkit.AcctMail || c.AcctToken != "tok-baru" || c.AcctKey != key || c.ID != "111222333" {
		t.Fatalf("config.json setelah masuk: %+v", c)
	}
	if code, out := call(testkit.NewFakeHub(t, testkit.HubSays(200, `{"ok":true}`)), "POST", map[string]string{"action": "logout"}); code != 200 || out["loggedIn"] != false {
		t.Fatalf("keluar: %d %v", code, out)
	}
	if c := config.LoadConfig(); c.AcctEmail != "" || c.AcctToken != "" || c.AcctKey != "" || c.ID != "111222333" {
		t.Fatalf("config.json setelah keluar: %+v", c)
	}

	// PC ini mendapat token baru selagi pertanyaan dasbor dengan token lama masih di jalan: jawaban 401 untuk token
	// lama itu tidak mengeluarkannya dari akun. Token yang tersimpan sendiri ditolak: keluar.
	devices := func() (int, map[string]any) {
		return testkit.PageCall(h.serveAcctDevices, "GET", "/api/local/account/devices", nil)
	}
	h.Cfg.Hub = testkit.NewFakeHub(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/account/login":
			testkit.HubSays(200, `{"email":"`+testkit.AcctMail+`","token":"tok-baru"}`)(w, r)
		case hub.Bearer(r) == "tok-lama":
			testkit.PageCall(h.serveAccount, "POST", "/api/local/account", login)
			testkit.HubSays(401, `{"error":"Sesi berakhir, silakan masuk lagi"}`)(w, r)
		default:
			testkit.HubSays(200, `{"devices":[{"id":"111222333"}]}`)(w, r)
		}
	}).URL
	for name, ask := range map[string]func() (int, map[string]any){
		"status": func() (int, map[string]any) {
			return testkit.PageCall(h.serveAccount, "GET", "/api/local/account?check=1", nil)
		},
		"daftar mesin": devices,
	} {
		h.acctEdit(func(s *proto.AcctSess) bool {
			*s = proto.AcctSess{Email: testkit.AcctMail, Token: "tok-lama", Key: ""}
			return true
		})
		code, out := ask()
		if c := config.LoadConfig(); code != 200 || c.AcctEmail != testkit.AcctMail || c.AcctToken != "tok-baru" || c.AcctKey != key {
			t.Fatalf("%s: token lama ditolak setelah masuk lagi: %d %v, config.json %+v", name, code, out, c)
		}
	}
	h.Cfg.Hub = testkit.NewFakeHub(t, testkit.HubSays(401, `{"error":"Sesi berakhir, silakan masuk lagi"}`)).URL
	if code, out := devices(); code != 200 || out["loggedIn"] != false {
		t.Fatalf("daftar mesin dengan token yang dicabut: %d %v", code, out)
	}
	if c := config.LoadConfig(); c.AcctEmail != "" || c.AcctToken != "" || c.AcctKey != "" || c.ID != "111222333" {
		t.Fatalf("config.json setelah tokennya dicabut: %+v", c)
	}

	// nilai masuk pun tidak boleh lewat http polos: ditolak sebelum ada permintaan ke hub
	h.Cfg.Hub = "http://hub.contoh.id"
	if code, out := testkit.PageCall(h.serveAccount, "POST", "/api/local/account", login); code != 400 || !strings.Contains(out["error"].(string), "HTTPS") {
		t.Fatalf("hub http: %d %v", code, out)
	}
}

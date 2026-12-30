//go:build windows

package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Lapisan Windows dari akun: /api/local/account dan daftar mesinnya memakai hub dari Pengaturan dan menyimpan hasilnya
// di config.json. Alur dan isi permintaannya sendiri diuji di acctclient_test.go.
func TestServeAccountConfig(t *testing.T) {
	t.Setenv("APPDATA", t.TempDir()) // config.json uji, bukan milik pengguna Windows ini
	_, key := acctSecrets(acctMail, acctPwOld)
	// config dari versi lama: sudah masuk akun, belum punya kunci akun
	h := &Host{cfg: &Config{ID: "111222333", Password: "pw-pc", Key: strings.Repeat("k", 32), AcctEmail: acctMail, AcctToken: "tok-lama"}}
	call := func(hub *fakeHub, method string, body map[string]string) (int, map[string]any) {
		t.Helper()
		h.cfg.Hub = hub.URL
		code, out := pageCall(h.serveAccount, method, "/api/local/account", body)
		for _, q := range hub.take() {
			if e := leaked(q.raw, acctPwOld, acctPwNew, key); e != "" {
				t.Errorf("%s memuat %s", q.path, e)
			}
		}
		return code, out
	}
	refuse := newFakeHub(t, hubSays(403, `{"error":"Password lama salah"}`))
	if _, out := call(refuse, "GET", nil); out["loggedIn"] != true || out["hasKey"] != false || out["email"] != acctMail {
		t.Fatalf("status akun dari config lama: %v", out)
	}
	for _, action := range []string{"password", "delete"} {
		if code, out := call(refuse, "POST", map[string]string{"action": action, "password": acctPwOld, "new": acctPwNew}); code != 403 || out["error"] != acctBadPw {
			t.Fatalf("%s ditolak: %d %v", action, code, out)
		}
	}
	login := map[string]string{"action": "login", "email": acctMail, "password": acctPwOld}
	if code, out := call(newFakeHub(t, hubSays(401, `{"error":"Email atau password salah"}`)), "POST", login); code != 401 || out["error"] != acctBadLogin {
		t.Fatalf("masuk ditolak: %d %v", code, out)
	}
	if h.cfg.AcctToken != "tok-lama" || h.cfg.AcctKey != "" {
		t.Fatalf("penolakan mengubah akun tersimpan: %+v", h.cfg)
	}
	// tanpa kunci akun, masuk ulang pun ditolak (di atas): Pengaturan tidak boleh menyarankannya
	onlyAcct := httptest.NewRequest("POST", "/api/local/settings", strings.NewReader(`{"verify":"acct"}`))
	if msg := h.applySettings(onlyAcct); !strings.Contains(msg, "password akun baru") || strings.Contains(msg, "masuk ulang") {
		t.Fatalf("mode hanya-akun di PC tanpa kunci akun: %q", msg)
	}

	if code, out := call(newFakeHub(t, hubSays(200, `{"email":"`+acctMail+`","token":"tok-baru"}`)), "POST", login); code != 200 || out["hasKey"] != true {
		t.Fatalf("masuk: %d %v", code, out)
	}
	if c := loadConfig(); c.AcctEmail != acctMail || c.AcctToken != "tok-baru" || c.AcctKey != key || c.ID != "111222333" {
		t.Fatalf("config.json setelah masuk: %+v", c)
	}
	if code, out := call(newFakeHub(t, hubSays(200, `{"ok":true}`)), "POST", map[string]string{"action": "logout"}); code != 200 || out["loggedIn"] != false {
		t.Fatalf("keluar: %d %v", code, out)
	}
	if c := loadConfig(); c.AcctEmail != "" || c.AcctToken != "" || c.AcctKey != "" || c.ID != "111222333" {
		t.Fatalf("config.json setelah keluar: %+v", c)
	}

	// PC ini mendapat token baru selagi pertanyaan dasbor dengan token lama masih di jalan: jawaban 401 untuk token
	// lama itu tidak mengeluarkannya dari akun. Token yang tersimpan sendiri ditolak: keluar.
	devices := func() (int, map[string]any) {
		return pageCall(h.serveAcctDevices, "GET", "/api/local/account/devices", nil)
	}
	h.cfg.Hub = newFakeHub(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/account/login":
			hubSays(200, `{"email":"`+acctMail+`","token":"tok-baru"}`)(w, r)
		case bearer(r) == "tok-lama":
			pageCall(h.serveAccount, "POST", "/api/local/account", login)
			hubSays(401, `{"error":"Sesi berakhir, silakan masuk lagi"}`)(w, r)
		default:
			hubSays(200, `{"devices":[{"id":"111222333"}]}`)(w, r)
		}
	}).URL
	for name, ask := range map[string]func() (int, map[string]any){
		"status": func() (int, map[string]any) {
			return pageCall(h.serveAccount, "GET", "/api/local/account?check=1", nil)
		},
		"daftar mesin": devices,
	} {
		h.acctEdit(func(s *acctSess) bool { *s = acctSess{acctMail, "tok-lama", ""}; return true })
		code, out := ask()
		if c := loadConfig(); code != 200 || c.AcctEmail != acctMail || c.AcctToken != "tok-baru" || c.AcctKey != key {
			t.Fatalf("%s: token lama ditolak setelah masuk lagi: %d %v, config.json %+v", name, code, out, c)
		}
	}
	h.cfg.Hub = newFakeHub(t, hubSays(401, `{"error":"Sesi berakhir, silakan masuk lagi"}`)).URL
	if code, out := devices(); code != 200 || out["loggedIn"] != false {
		t.Fatalf("daftar mesin dengan token yang dicabut: %d %v", code, out)
	}
	if c := loadConfig(); c.AcctEmail != "" || c.AcctToken != "" || c.AcctKey != "" || c.ID != "111222333" {
		t.Fatalf("config.json setelah tokennya dicabut: %+v", c)
	}

	// nilai masuk pun tidak boleh lewat http polos: ditolak sebelum ada permintaan ke hub
	h.cfg.Hub = "http://hub.contoh.id"
	if code, out := pageCall(h.serveAccount, "POST", "/api/local/account", login); code != 400 || !strings.Contains(out["error"].(string), "HTTPS") {
		t.Fatalf("hub http: %d %v", code, out)
	}
}

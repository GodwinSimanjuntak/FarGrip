package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// Tes pesan keluar akun yang tertunda (acctleft.go): yang bisa mencabut hanya rahasia keluarnya, bukan isi berkas akun hub.

// acctFileStrings = semua teks di berkas akun hub, nama isian dan nilainya: semua yang didapat pembaca berkas atau cadangannya.
func acctFileStrings(t *testing.T, path string) (all []string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var walk func(v any)
	walk = func(v any) {
		switch v := v.(type) {
		case string:
			all = append(all, v)
		case []any:
			for _, x := range v {
				walk(x)
			}
		case map[string]any:
			for k, x := range v {
				all = append(all, k)
				walk(x)
			}
		}
	}
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	walk(v)
	return all
}

func TestAccountsFileSignsNobodyOut(t *testing.T) {
	srv, st, _ := tokHub(t, time.Hour)
	const mail = "a@contoh.id"
	tok, _ := st.register(mail, "password-kuat")
	regHost(t, srv, "111111111", tok)
	vals := acctFileStrings(t, st.path)
	if !slices.Contains(vals, tokenKey(tok)) || !slices.Contains(vals, tokenKey(logoutSecret(tok))) || slices.Contains(vals, logoutSecret(tok)) {
		t.Fatalf("berkas akun harus berisi hash token dan hash rahasia keluarnya, bukan rahasianya: %q", vals)
	}
	for _, v := range vals {
		for _, body := range []map[string]string{{"left": v}, {"tok": tokenKey(tok), "out": v}, {"tok": tokenKey(tok), "out": ""}, {"tok": v}} {
			code, out := hubPost(t, srv.URL, "logout", "", body)
			if st.who(tok) != mail {
				t.Fatalf("%v dari berkas akun mengeluarkan PC dari akunnya", body)
			}
			if code != 200 || out["left"] != nil {
				t.Fatalf("%v: hub mengaku mencabut: %d %v", body, code, out)
			}
		}
	}
}

func TestLeftSecretOnlySignsOut(t *testing.T) {
	srv, st, _ := tokHub(t, time.Hour)
	const mail = "a@contoh.id"
	tok, _ := st.register(mail, "password-kuat")
	regHost(t, srv, "111111111", tok)
	l := newLeft(srv.URL, tok, time.Now().Unix())
	if b, _ := json.Marshal(l); strings.Contains(string(b), tok) {
		t.Fatalf("tokennya ikut disimpan: %s", b)
	}
	for _, v := range []string{l.Out, l.Tok} { // yang tersimpan di aplikasi bukan token di alamat mana pun
		for _, path := range []string{"me", "devices", "wallpaper?id=111111111", "password", "delete", "wake"} {
			if code, out := hubPost(t, srv.URL, path, v, map[string]string{"id": "111111111", "password": "password-kuat", "new": "password-lain-1"}); code != 401 {
				t.Errorf("%s: %d %v", path, code, out)
			}
		}
		req, _ := http.NewRequest("GET", srv.URL+"/api/admin/reports", nil)
		req.Header.Set("Authorization", "Bearer "+v)
		if resp, err := http.DefaultClient.Do(req); err != nil || resp.StatusCode != 401 {
			t.Errorf("/api/admin: %v %v", resp, err)
		}
		hubPost(t, srv.URL, "logout", v, nil)
		c, _, err := websocket.DefaultDialer.Dial(wsBase(srv.URL)+"/ws/host", nil)
		if err != nil {
			t.Fatal(err)
		}
		c.WriteJSON(Msg{T: "register", ID: "222222222", Key: strings.Repeat("k", 32), Token: v})
		var m Msg
		for m.T != acctRevoked {
			c.SetReadDeadline(time.Now().Add(5 * time.Second))
			if err := c.ReadJSON(&m); err != nil {
				t.Fatalf("mendaftar dengan rahasia keluar: %+v, %v", m, err)
			}
		}
		c.Close()
	}
	if st.who(tok) != mail || st.owns(mail, "222222222") {
		t.Fatal("rahasia keluar dipakai sebagai token")
	}
	if !l.send() || st.who(tok) != "" {
		t.Fatal("rahasia keluar tidak mencabut tokennya")
	}
	if !l.send() {
		t.Fatal("token yang sudah dicabut: pesannya diulang terus")
	}
}

// Berkas akun dari hub sebelum versi ini tidak punya hash rahasia keluar. Sekali tokennya dipakai, pesan keluarnya berlaku,
// juga sesudah hub dimulai ulang. Sebelum itu hub tidak mengaku mencabutnya.
func TestTodaysAccountFileLearnsLeftSecret(t *testing.T) {
	const mail = "a@contoh.id"
	path := filepath.Join(t.TempDir(), "acc.json")
	exp := time.Now().Add(80 * day).Unix()
	os.WriteFile(path, []byte(fmt.Sprintf(`{"users":{"%[1]s":{"email":"%[1]s"}},"tokens":{"%[2]s":{"email":"%[1]s","exp":%[4]d},
		"%[3]s":{"email":"%[1]s","exp":%[4]d}},"devices":{},"tokensOwned":true}`, mail, tokenKey("dipakai"), tokenKey("diam"), exp)), 0o600)
	open := func() (*fakeHub, *accountStore) {
		hub := NewHub(nil)
		if err := hub.EnableAccounts(path, nil); err != nil {
			t.Fatal(err)
		}
		return newFakeHub(t, hub.Handler().ServeHTTP), hub.accts
	}
	srv, st := open()
	if newLeft(srv.URL, "dipakai", 0).send() || st.who("dipakai") != mail {
		t.Fatal("hub mengaku mencabut token yang rahasia keluarnya belum dikenalnya")
	}
	if code, _ := hubPost(t, srv.URL, "me", "dipakai", nil); code != 200 {
		t.Fatalf("token dari berkas lama: %d", code)
	}
	srv, st = open()
	if newLeft(srv.URL, "diam", 0).send() || !newLeft(srv.URL, "dipakai", 0).send() {
		t.Fatal("hanya token yang sudah dipakai yang bisa dicabut lewat rahasia keluarnya")
	}
	if st.who("dipakai") != "" || st.who("diam") != mail || st.Tokens[tokenKey("diam")].Exp != exp {
		t.Fatalf("token di berkas: %+v", st.Tokens)
	}
}

// Alamat yang sama dibatasi, dan nilai yang salah tidak membuat hub menulis berkas akun. Jatah masuk akun tidak ikut
// berkurang, dan keluar akun dengan tokennya sendiri tidak dibatasi: aplikasi lama tidak mengulangnya.
func TestLeftIsLimited(t *testing.T) {
	h := newWolHub(t)
	const mail = "a@contoh.id"
	tok := h.token(mail)
	bad := newLeft(h.url, tok, time.Now().Unix())
	bad.Out = logoutSecret("lain")
	if h.accts.who(tok) != mail {
		t.Fatal("token uji")
	}
	os.Remove(h.accts.path)
	for i := 1; i <= 10; i++ {
		if code, out := hubPost(t, h.url, "logout", "", map[string]string{"tok": bad.Tok, "out": bad.Out}); code != 200 || out["left"] != nil {
			t.Fatalf("percobaan ke-%d: %d %v", i, code, out)
		}
	}
	if _, err := os.Stat(h.accts.path); !os.IsNotExist(err) {
		t.Fatalf("nilai yang salah membuat hub menulis berkas akun: %v", err)
	}
	good := newLeft(h.url, tok, time.Now().Unix())
	if code, _ := hubPost(t, h.url, "logout", "", map[string]string{"tok": good.Tok, "out": good.Out}); code != 429 {
		t.Fatalf("percobaan ke-11: %d", code)
	}
	if good.send() || h.accts.who(tok) != mail {
		t.Fatal("pesan yang ditolak karena batas dianggap sampai")
	}
	if code, _ := hubPost(t, h.url, "login", "", map[string]string{"email": mail, "password": "salah"}); code != 401 {
		t.Fatalf("masuk akun dari alamat itu: %d", code)
	}
	if hubPost(t, h.url, "logout", tok, nil); h.accts.who(tok) != "" {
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
		os.MkdirAll(filepath.Dir(configPath()), 0o700)
		raw := fmt.Sprintf(`{"id":"111222333","password":"pw","key":"%s","accountLeft":[%s]}`, strings.Repeat("k", 32), left)
		if err := os.WriteFile(configPath(), []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	at := time.Now().Add(-time.Hour).Unix()
	for _, restarted := range []bool{false, true} {
		tok := h.token(mail)
		if !restarted {
			h.accts.mu.Lock()
			x := h.accts.Tokens[tokenKey(tok)]
			x.Out = "" // dari hub versi lama
			h.accts.Tokens[tokenKey(tok)] = x
			h.accts.mu.Unlock()
		}
		write(fmt.Sprintf(`{"hub":"%s","accountToken":"%s","at":%d}`, h.url, tok, at))
		c := loadConfig()
		if b, _ := os.ReadFile(configPath()); strings.Contains(string(b), tok) || strings.Contains(string(b), "accountToken") {
			t.Fatalf("tokennya masih di config.json: %s", b)
		}
		if restarted { // aplikasi ditutup sebelum pesannya sampai
			c = loadConfig()
			if len(c.AcctLeft) != 1 || c.AcctLeft[0] != newLeft(h.url, tok, at) {
				t.Fatalf("sesudah dimulai ulang: %+v", c.AcctLeft)
			}
		}
		if len(c.AcctLeft) != 1 || c.AcctLeft[0].retry(time.Now()) == "" || h.accts.who(tok) != "" {
			t.Fatalf("dimulai ulang %v: pesan bentuk lama tidak sampai: %d pesan", restarted, len(c.AcctLeft))
		}
	}
	now, _ := json.Marshal(newLeft(h.url, "tok", at))
	write(fmt.Sprintf(`{"hub":"%s","tok":"%s","at":%d},%s`, h.url, tokenKey("tok"), at, now))
	if c := loadConfig(); len(c.AcctLeft) != 1 || c.AcctLeft[0] != newLeft(h.url, "tok", at) || !slices.Equal(loadConfig().AcctLeft, c.AcctLeft) {
		t.Fatalf("bentuk yang hanya berisi hash token: %+v", c.AcctLeft)
	}
}

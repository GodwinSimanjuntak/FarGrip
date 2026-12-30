package account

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

	"fargrip/internal/hub"
	"fargrip/internal/proto"
	"fargrip/internal/testkit"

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
	tok, _ := st.Register(mail, "password-kuat")
	regHost(t, srv, "111111111", tok)
	vals := acctFileStrings(t, st.Path)
	if !slices.Contains(vals, proto.TokenKey(tok)) || !slices.Contains(vals, proto.TokenKey(proto.LogoutSecret(tok))) || slices.Contains(vals, proto.LogoutSecret(tok)) {
		t.Fatalf("berkas akun harus berisi hash token dan hash rahasia keluarnya, bukan rahasianya: %q", vals)
	}
	for _, v := range vals {
		for _, body := range []map[string]string{{"left": v}, {"tok": proto.TokenKey(tok), "out": v}, {"tok": proto.TokenKey(tok), "out": ""}, {"tok": v}} {
			code, out := hubPost(t, srv.URL, "logout", "", body)
			if st.Who(tok) != mail {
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
	tok, _ := st.Register(mail, "password-kuat")
	regHost(t, srv, "111111111", tok)
	l := proto.NewLeft(srv.URL, tok, time.Now().Unix())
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
		c, _, err := websocket.DefaultDialer.Dial(testkit.WsBase(srv.URL)+"/ws/host", nil)
		if err != nil {
			t.Fatal(err)
		}
		c.WriteJSON(proto.Msg{T: "register", ID: "222222222", Key: strings.Repeat("k", 32), Token: v})
		var m proto.Msg
		for m.T != proto.AcctRevoked {
			c.SetReadDeadline(time.Now().Add(5 * time.Second))
			if err := c.ReadJSON(&m); err != nil {
				t.Fatalf("mendaftar dengan rahasia keluar: %+v, %v", m, err)
			}
		}
		c.Close()
	}
	if st.Who(tok) != mail || st.Owns(mail, "222222222") {
		t.Fatal("rahasia keluar dipakai sebagai token")
	}
	if !l.Send() || st.Who(tok) != "" {
		t.Fatal("rahasia keluar tidak mencabut tokennya")
	}
	if !l.Send() {
		t.Fatal("token yang sudah dicabut: pesannya diulang terus")
	}
}

// Berkas akun dari hub sebelum versi ini tidak punya hash rahasia keluar. Sekali tokennya dipakai, pesan keluarnya berlaku,
// juga sesudah hub dimulai ulang. Sebelum itu hub tidak mengaku mencabutnya.
func TestTodaysAccountFileLearnsLeftSecret(t *testing.T) {
	const mail = "a@contoh.id"
	path := filepath.Join(t.TempDir(), "acc.json")
	exp := time.Now().Add(80 * testkit.Day).Unix()
	os.WriteFile(path, []byte(fmt.Sprintf(`{"users":{"%[1]s":{"email":"%[1]s"}},"tokens":{"%[2]s":{"email":"%[1]s","exp":%[4]d},
		"%[3]s":{"email":"%[1]s","exp":%[4]d}},"devices":{},"tokensOwned":true}`, mail, proto.TokenKey("dipakai"), proto.TokenKey("diam"), exp)), 0o600)
	open := func() (*testkit.FakeHub, *hub.AccountStore) {
		hub := hub.NewHub(nil)
		if err := hub.EnableAccounts(path, nil); err != nil {
			t.Fatal(err)
		}
		return testkit.NewFakeHub(t, hub.Handler().ServeHTTP), hub.Accts
	}
	srv, st := open()
	if proto.NewLeft(srv.URL, "dipakai", 0).Send() || st.Who("dipakai") != mail {
		t.Fatal("hub mengaku mencabut token yang rahasia keluarnya belum dikenalnya")
	}
	if code, _ := hubPost(t, srv.URL, "me", "dipakai", nil); code != 200 {
		t.Fatalf("token dari berkas lama: %d", code)
	}
	srv, st = open()
	if proto.NewLeft(srv.URL, "diam", 0).Send() || !proto.NewLeft(srv.URL, "dipakai", 0).Send() {
		t.Fatal("hanya token yang sudah dipakai yang bisa dicabut lewat rahasia keluarnya")
	}
	if st.Who("dipakai") != "" || st.Who("diam") != mail || st.Tokens[proto.TokenKey("diam")].Exp != exp {
		t.Fatalf("token di berkas: %+v", st.Tokens)
	}
}

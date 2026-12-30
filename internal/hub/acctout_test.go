package hub

// PC yang keluar dari akun tetapi masih tersambung ke hub tanpa akun ditandai di daftar PC pemiliknya (BUG-37).

import (
	"net/http"
	"testing"
	"time"

	"fargrip/internal/proto"
	"fargrip/internal/testkit"
)

func TestDevicesMarkSignedOutPC(t *testing.T) {
	const self, away, off, theirs, stranger = "111111111", "222222222", "333333333", "444444444", "555555555"
	srv, hub, _ := revokeHub(t)
	auth, _ := proto.AcctSecrets(testkit.AcctMail, testkit.AcctPwOld)
	newAuth, _ := proto.AcctSecrets(testkit.AcctMail, testkit.AcctPwNew)
	mine, err := hub.Accts.Register(testkit.AcctMail, auth)
	if err != nil {
		t.Fatal(err)
	}
	login := func() string {
		t.Helper()
		tok, _, err := hub.Accts.Login(testkit.AcctMail, auth)
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}
	other, err := hub.Accts.Register("lain@contoh.id", auth)
	if err != nil {
		t.Fatal(err)
	}
	// list = daftar PC akun itu seperti yang diterima aplikasi: ID -> isian mentahnya
	list := func(tok string) map[string]map[string]any {
		t.Helper()
		var out struct{ Devices []map[string]any }
		if code, err := proto.AcctDo(http.MethodGet, srv.URL, "devices", nil, tok, &out); err != nil || code != http.StatusOK {
			t.Fatalf("daftar PC: %d %v", code, err)
		}
		m := map[string]map[string]any{}
		for _, d := range out.Devices {
			m[d["id"].(string)] = d
		}
		return m
	}
	// want menunggu tanda sebuah PC; online = isian yang dibaca aplikasi lama
	want := func(when, id string, online, out bool) {
		t.Helper()
		var d map[string]any
		for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			if d = list(mine)[id]; d != nil && d["online"] == online && (d["out"] == true) == out {
				return
			}
		}
		t.Fatalf("%s: %s = %v, seharusnya online %v, out %v", when, id, d, online, out)
	}

	regHost(t, srv, self, mine)
	in := regHost(t, srv, away, login())
	regHost(t, srv, theirs, other)
	regHost(t, srv, stranger, "")
	gone := testkit.HubDial(t, testkit.WsBase(srv.URL)+"/ws/host")
	gone.WriteJSON(proto.Msg{T: "register", ID: off, Key: off + off, Name: "PC-MATI", Token: login()})
	hubExpect(t, gone, "registered")
	gone.Close()
	want("masuk akun", away, true, false)
	want("dimatikan", off, false, false)

	if c, out := hubPost(t, srv.URL, "password", mine, map[string]string{"password": auth, "new": newAuth}); c != http.StatusOK {
		t.Fatalf("ganti password: %d %v", c, out)
	} else if tok, _ := out["token"].(string); tok != "" {
		mine = tok
	}
	in.expect(t, proto.AcctRevoked)
	regHost(t, srv, self, mine)
	back := testkit.HubDial(t, testkit.WsBase(srv.URL)+"/ws/host") // seperti aplikasinya: mendaftar lagi, sekarang tanpa akun
	back.WriteJSON(proto.Msg{T: "register", ID: away, Key: away + away + away + away, Name: "PC-222"})
	hubExpect(t, back, "registered")
	want("terdaftar lagi tanpa akun", away, false, true)
	want("PC pemilik", self, true, false)
	want("PC yang mati", off, false, false)
	if m := list(mine); len(m) != 3 {
		t.Fatalf("PC akun lain atau tanpa akun masuk daftar ini: %v", m)
	}
	if m := list(other); len(m) != 1 || m[theirs]["online"] != true || m[theirs]["out"] == true {
		t.Fatalf("daftar akun lain: %v", m)
	}
	// ID yang masih tercatat di sini padahal sekarang terdaftar dengan akun lain tidak ditandai
	hub.Accts.Mu.Lock()
	hub.Accts.Devs[testkit.AcctMail] = append(hub.Accts.Devs[testkit.AcctMail], AcctDev{ID: theirs, Name: "PC-PINDAH"})
	hub.Accts.Mu.Unlock()
	want("terdaftar dengan akun lain", theirs, false, false)

	back.Close()
	want("dimatikan sesudah keluar dari akun", away, false, false)
	tok, _, err := hub.Accts.Login(testkit.AcctMail, newAuth)
	if err != nil {
		t.Fatal(err)
	}
	regHost(t, srv, away, tok)
	want("masuk akun lagi", away, true, false)
	for id, d := range list(mine) { // juga false tetap dikirim: tanpa isian itu aplikasi mengira hub ini versi lama
		if _, ok := d["out"].(bool); !ok {
			t.Errorf("%s tanpa isian out: %v", id, d)
		}
	}
}

// PC yang mati saat password akun diganti memegang kunci akun yang tidak berlaku lagi (keyOld), sampai ia masuk akun lagi
// (BUG-65). PC yang belum terlihat sejak hub diperbarui tidak diketahui: isiannya tidak dikirim.
func TestDevicesKnowReplacedKey(t *testing.T) {
	const self, off, later, unseen = "111111111", "222222222", "333333333", "444444444"
	srv, hub, _ := revokeHub(t)
	auth, _ := proto.AcctSecrets(testkit.AcctMail, testkit.AcctPwOld)
	newAuth, _ := proto.AcctSecrets(testkit.AcctMail, testkit.AcctPwNew)
	mine, e := hub.Accts.Register(testkit.AcctMail, auth)
	if e != nil {
		t.Fatal(e)
	}
	for _, id := range []string{self, off, later} {
		tok := mine
		if id != self {
			if tok, _, e = hub.Accts.Login(testkit.AcctMail, auth); e != nil {
				t.Fatal(e)
			}
		}
		hub.Accts.TouchDevice(testkit.AcctMail, id, "PC", tok, nil)
	}
	hub.Accts.Mu.Lock()
	hub.Accts.Devs[testkit.AcctMail] = append(hub.Accts.Devs[testkit.AcctMail], AcctDev{ID: unseen, Name: "PC"}) // berkas hub versi lama
	hub.Accts.Mu.Unlock()
	check := func(when, tok string, want map[string]any) {
		t.Helper()
		var out struct{ Devices []map[string]any }
		if code, err := proto.AcctDo(http.MethodGet, srv.URL, "devices", nil, tok, &out); err != nil || code != http.StatusOK || len(out.Devices) != len(want) {
			t.Fatalf("%s: daftar PC: %d %v %v", when, code, err, out.Devices)
		}
		for _, d := range out.Devices {
			if id := d["id"].(string); d["keyOld"] != want[id] {
				t.Errorf("%s: %s keyOld %v, seharusnya %v", when, id, d["keyOld"], want[id])
			}
		}
	}
	check("sebelum diganti", mine, map[string]any{self: false, off: false, later: false, unseen: nil})
	code, out := hubPost(t, srv.URL, "password", mine, map[string]string{"password": auth, "new": newAuth, "id": self})
	mine, _ = out["token"].(string)
	if code != http.StatusOK || mine == "" {
		t.Fatalf("ganti password: %d %v", code, out)
	}
	check("sesudah diganti", mine, map[string]any{self: false, off: true, later: true, unseen: nil}) // unseen: kuncinya mungkin dari password yang lebih lama
	if code, out := hubPost(t, srv.URL, "login", "", map[string]string{"email": testkit.AcctMail, "password": newAuth, "id": later}); code != http.StatusOK {
		t.Fatalf("masuk lagi: %d %v", code, out)
	}
	tok, _, e := hub.Accts.Login(testkit.AcctMail, newAuth) // aplikasi versi lama tidak menyebut ID-nya: diketahui saat mendaftar
	if e != nil {
		t.Fatal(e)
	}
	hub.Accts.TouchDevice(testkit.AcctMail, unseen, "PC", tok, nil)
	check("masuk akun lagi", mine, map[string]any{self: false, off: true, later: false, unseen: false})
	again, err := openAccounts(hub.Accts.Path) // hub dimulai ulang
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range again.Devices(testkit.AcctMail) {
		if (d.Key == keyOld) != (d.ID == off) {
			t.Errorf("sesudah hub dimulai ulang: %s %q", d.ID, d.Key)
		}
	}
}

// Kunci akun diturunkan dari password, jadi password yang sama, atau yang pernah dipakai, menghidupkan lagi kunci di PC yang
// mati. Hub hanya menyebut kunci itu sudah lama bila itu pasti; kalau tidak, pemilik PC yang hilang mengira sudah aman.
func TestReusedPasswordNotOldKey(t *testing.T) {
	_, hub, _ := revokeHub(t)
	first, _ := proto.AcctSecrets(testkit.AcctMail, testkit.AcctPwOld)
	second, _ := proto.AcctSecrets(testkit.AcctMail, testkit.AcctPwNew)
	tok, e := hub.Accts.Register(testkit.AcctMail, first)
	if e != nil {
		t.Fatal(e)
	}
	hub.Accts.TouchDevice(testkit.AcctMail, "222222222", "PC", tok, nil)
	for _, x := range []struct{ name, pw, want string }{
		{"password yang sama", first, keyNow},
		{"password baru", second, keyOld},
		{"password baru itu sekali lagi", second, ""},
		{"kembali ke yang pertama", first, ""},
		{"diganti sekali lagi", second, ""},
	} {
		if _, e := hub.Accts.setPassword(testkit.AcctMail, x.pw); e != nil {
			t.Fatalf("%s: %v", x.name, e)
		}
		if got := hub.Accts.Devices(testkit.AcctMail)[0].Key; got != x.want {
			t.Errorf("%s: kunci di PC yang mati tercatat %q, seharusnya %q", x.name, got, x.want)
		}
	}
}

// Akun lama menyimpan password yang diketik; kunci akunnya sudah diturunkan dari password itu juga. Pindah ke bentuk turunan
// karena itu tidak mengganti kunci di PC yang sedang mati, dan hub tidak boleh menyebutnya sudah lama.
func TestMovedAccountNotOldKey(t *testing.T) {
	_, hub, _ := revokeHub(t)
	auth, _ := proto.AcctSecrets(testkit.AcctMail, testkit.AcctPwOld)
	newAuth, _ := proto.AcctSecrets(testkit.AcctMail, testkit.AcctPwNew)
	tok, e := hub.Accts.Register(testkit.AcctMail, testkit.AcctPwOld)
	if e != nil {
		t.Fatal(e)
	}
	hub.Accts.TouchDevice(testkit.AcctMail, "222222222", "PC", tok, nil)
	key := func() string { return hub.Accts.Devices(testkit.AcctMail)[0].Key }
	if _, e := hub.Accts.setPassword(testkit.AcctMail, auth); e != nil || key() != "" {
		t.Fatalf("pindah ke bentuk turunan: %v, kunci %q, seharusnya belum diketahui", e, key())
	}
	tok, _, e = hub.Accts.Login(testkit.AcctMail, auth)
	if e != nil {
		t.Fatal(e)
	}
	hub.Accts.TouchDevice(testkit.AcctMail, "222222222", "PC", tok, nil)
	if _, e := hub.Accts.setPassword(testkit.AcctMail, newAuth); e != nil || key() != keyOld {
		t.Fatalf("diganti sungguhan sesudahnya: %v, kunci %q, seharusnya %q", e, key(), keyOld)
	}
}

// Masuk akun yang bersamaan dengan ganti password tidak lolos dengan password yang sudah diganti.
func TestLoginDuringPasswordChange(t *testing.T) {
	_, hub, _ := revokeHub(t)
	first, _ := proto.AcctSecrets(testkit.AcctMail, testkit.AcctPwOld)
	second, _ := proto.AcctSecrets(testkit.AcctMail, testkit.AcctPwNew)
	if _, e := hub.Accts.Register(testkit.AcctMail, first); e != nil {
		t.Fatal(e)
	}
	for i := range 6 {
		oldPw, newPw := first, second
		if i%2 == 1 {
			oldPw, newPw = second, first
		}
		got := make(chan string, 1)
		go func() { tok, _, _ := hub.Accts.Login(testkit.AcctMail, oldPw); got <- tok }()
		if _, e := hub.Accts.setPassword(testkit.AcctMail, newPw); e != nil {
			t.Fatal(e)
		}
		if tok := <-got; tok != "" && hub.Accts.Who(tok) != "" {
			t.Fatalf("putaran %d: masuk dengan password lama masih berlaku sesudah password diganti", i)
		}
	}
}

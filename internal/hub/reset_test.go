package hub

import (
	"fmt"
	"os"
	"reflect"
	"regexp"
	"testing"
	"time"

	"fargrip/internal/proto"
)

// resetHub = hub dengan satu akun di belakang proxy; code meminta kode lupa password dari alamat from, lalu mengambilnya dari emailnya.
func resetHub(t *testing.T, mail string) (h *Hub, base string, code func(from string) string) {
	t.Helper()
	h, base = proxiedHub(t)
	h.acctLim.ip = limitAddrs(1000, 1000, time.Minute)
	ml, box := fakeSMTP(t)
	h.Accts.Mail = ml
	if _, e := h.Accts.Register(mail, "password-kuat"); e != nil {
		t.Fatal(e.Msg)
	}
	return h, base, func(from string) string {
		t.Helper()
		if c, out := acctFrom(t, base, "forgot", from, "", map[string]string{"email": mail}); c != 200 || out["error"] != "" {
			t.Fatalf("minta kode: %d %v", c, out)
		}
		select {
		case body := <-box:
			for _, want := range []string{`Enter this code in FarGrip first`, `Masukkan dulu kode ini di FarGrip`} { // urutannya sama dengan di aplikasinya
				if !regexp.MustCompile(want).MatchString(body) {
					t.Errorf("emailnya tidak menyebut %q: %s", want, body)
				}
			}
			return regexp.MustCompile(`password: (\d{6})\b`).FindStringSubmatch(body)[1]
		case <-time.After(5 * time.Second):
			t.Fatal("emailnya tidak terkirim")
			return ""
		}
	}
}

// Kode dari email diperiksa sendiri, dan ditukar dengan tiket: hanya tiket itu yang menyimpan password barunya, satu kali, sebentar, dan
// untuk akun itu saja.
func TestResetInSteps(t *testing.T) {
	const mail, other, home = "a@contoh.id", "b@contoh.id", "36.86.1.2"
	type m = map[string]string
	h, base, ask := resetHub(t, mail)
	st, now := h.Accts, time.Now()
	st.Now = func() time.Time { return now }
	st.Register(other, "password-kuat")
	post := func(want int, why, path string, in m) m {
		t.Helper()
		c, out := acctFrom(t, base, path, home, "", in)
		if c != want || out["why"] != why {
			t.Fatalf("%s %v: %d %v, harusnya %d %q", path, in, c, out, want, why)
		}
		return out
	}
	ticket := func() string {
		t.Helper()
		pass := post(200, "", "forgot/check", m{"email": " A@Contoh.id ", "code": " " + ask(home) + " "})["reset"]
		if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(pass) {
			t.Fatalf("tiketnya %q", pass)
		}
		return pass
	}

	code := ask(home)
	if out := post(400, "code", "forgot/check", m{"email": mail, "code": "abcdef"}); out["error"] != badCode.Msg || out["reset"] != "" {
		t.Errorf("kode salah: %v", out)
	}
	pass := post(200, "", "forgot/check", m{"email": mail, "code": code})["reset"]
	if !st.CheckPw(mail, "password-kuat") {
		t.Fatal("memeriksa kodenya sudah mengubah password")
	}
	// kodenya habis, di kedua jalan
	post(400, "code", "forgot/check", m{"email": mail, "code": code})
	post(400, "", "forgot", m{"email": mail, "code": code, "new": "password-lebih-kuat"})
	// tiketnya hanya untuk akun itu, dan yang lain tidak menghabiskannya
	for _, in := range []m{{"email": other, "reset": pass}, {"email": mail, "reset": pass[1:] + "0"}, {"email": mail, "reset": "x", "code": code}} {
		in["new"] = "password-lebih-kuat"
		post(410, "late", "forgot", in)
	}
	post(400, "", "forgot", m{"email": mail, "reset": pass, "new": "pendek"}) // ditolak aturannya: masih bisa diperbaiki
	out := post(200, "", "forgot", m{"email": mail, "reset": pass, "new": "password-lebih-kuat"})
	if st.Who(out["token"]) != mail || !st.CheckPw(mail, "password-lebih-kuat") || !st.CheckPw(other, "password-kuat") {
		t.Fatalf("password baru: %v", out)
	}
	post(410, "late", "forgot", m{"email": mail, "reset": pass, "new": "password-lain-lagi"})

	// orang lain yang meminta kode selagi pemiliknya membuat password baru tidak memutusnya; kodenya sendiri tetap kode baru
	h.acctLim.mails = newAcctLimits().mails
	pass = ticket()
	fresh := ask("140.213.9.9")
	post(200, "", "forgot", m{"email": mail, "reset": pass, "new": "password-ketiga-ini"})
	post(400, "code", "forgot/check", m{"email": mail, "code": fresh}) // password baru membatalkan yang masih terbuka
	// berumur pendek, dan tidak lebih panjang karena diperiksa
	pass = ticket()
	now = now.Add(resetFor + time.Second)
	post(410, "late", "forgot", m{"email": mail, "reset": pass, "new": "password-keempat-ini"})
	if !st.CheckPw(mail, "password-ketiga-ini") {
		t.Error("tiket yang sudah lewat tetap mengganti password")
	}
}

// Dua permintaan dengan tiket yang sama: hanya satu yang jadi. Yang gagal disimpan boleh diulang dengan tiket itu.
func TestResetTicketOnce(t *testing.T) {
	const mail = "a@contoh.id"
	h, _, ask := resetHub(t, mail)
	st := h.Accts
	pass, e := st.openReset(mail, ask("36.86.1.2"))
	if e != nil {
		t.Fatal(e.Msg)
	}
	put, ok := st.takeReset(mail, pass)
	if _, again := st.takeReset(mail, pass); !ok || again {
		t.Fatalf("diambil %v, lalu sekali lagi %v", ok, again)
	}
	unblock := blockSave(t, st)
	if _, e := st.resetPw(mail, "password-lebih-kuat", ""); e == nil || e.Code != 500 {
		t.Fatalf("berkasnya tidak bisa ditulis: %v", e)
	}
	put()
	unblock()
	if _, ok = st.takeReset(mail, pass); !ok {
		t.Fatal("tiketnya hangus walau password barunya gagal disimpan")
	}
	if _, e := st.resetPw(mail, "password-lebih-kuat", ""); e != nil || !st.CheckPw(mail, "password-lebih-kuat") {
		t.Fatalf("diulang: %v", e)
	}
	if len(st.Resets) != 0 {
		t.Errorf("yang tersisa: %+v", st.Resets)
	}
}

// Langkah barunya bukan jalan menebak kode: lima kali untuk tiap kode, dan jatah sehari, dihitung bersama dengan jalan yang lama. Alamat
// yang tidak punya akun dijawab sama persis di tiap langkah, dan tidak ada yang menulis berkas akun: itu terlihat dari lamanya jawaban.
func TestResetGuessesAreShared(t *testing.T) {
	const mail, none, home = "a@contoh.id", "tidak-ada@contoh.id", "36.86.1.2"
	type m = map[string]string
	ways := []func(string) (string, m){
		func(code string) (string, m) { return "forgot/check", m{"code": code} },
		func(code string) (string, m) { return "forgot", m{"code": code, "new": "password-tebakan"} },
	}
	t.Run("lima kali", func(t *testing.T) {
		h, base, ask := resetHub(t, mail)
		code := ask(home)
		for i := range 5 {
			path, in := ways[i%2]("abcdef")
			in["email"] = mail
			if c, _ := acctFrom(t, base, path, home, "", in); c != 400 {
				t.Fatalf("tebakan %d: %d", i, c)
			}
		}
		for _, way := range ways {
			path, in := way(code)
			in["email"] = mail
			if c, out := acctFrom(t, base, path, home, "", in); c != 400 || out["error"] != badCode.Msg || !h.Accts.CheckPw(mail, "password-kuat") {
				t.Errorf("%s sesudah lima kali salah: %d %v", path, c, out)
			}
		}
	})
	h, base, ask := resetHub(t, mail)
	ask("140.213.9.9")
	if c, _ := acctFrom(t, base, "forgot", "140.213.9.9", "", m{"email": none}); c != 200 {
		t.Fatalf("minta kode untuk alamat tanpa akun: %d", c)
	}
	was, err := os.Stat(h.Accts.Path)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string][]string{}
	for _, who := range []string{mail, none} {
		tried := 0
		for i := range 60 {
			path, in := ways[i%2]("abcdef")
			in["email"] = who
			c, out := acctFrom(t, base, path, fmt.Sprintf("140.213.%d.9", i), "", in)
			if c == 400 {
				tried++
			}
			seen[who] = append(seen[who], fmt.Sprint(path, c, out))
		}
		if tried != 20 {
			t.Errorf("%s: %d kode diperiksa, batasnya 20 sehari untuk kedua jalan bersama", who, tried)
		}
		for _, in := range []m{{"reset": "abc", "new": "password-tebakan"}, {"code": ""}} {
			in["email"] = who
			c, out := acctFrom(t, base, "forgot", "140.213.77.9", "", in)
			seen[who] = append(seen[who], fmt.Sprint(c, out))
		}
	}
	if !reflect.DeepEqual(seen[mail], seen[none]) {
		t.Errorf("alamat tanpa akun dijawab lain:\n%v\n%v", seen[mail], seen[none])
	}
	if now, err := os.Stat(h.Accts.Path); err != nil || !now.ModTime().Equal(was.ModTime()) {
		t.Errorf("berkas akun ditulis selagi kodenya diminta dan ditebak: %v", err)
	}
	// belum ada yang meminta kode: tidak ada yang dihitung, juga di langkah yang baru
	for i := range 30 {
		if c, _ := acctFrom(t, base, "forgot/check", home, "", m{"email": "c@contoh.id", "code": "abcdef"}); c != 400 {
			t.Fatalf("tebakan %d tanpa kode yang diminta: %d", i, c)
		}
	}
}

// Pengelola hub yang akunnya belum ada membuatnya dengan kode dari log, juga lewat langkah yang baru.
func TestResetStepsForAdmin(t *testing.T) {
	const mail = "bos@contoh.id"
	h, _, _ := resetHub(t, "a@contoh.id")
	st := h.Accts
	st.keep = func(email string) bool { return email == mail }
	st.Mu.Lock()
	st.Resets[mail] = acctReset{Code: "123456", Exp: st.Now().Add(time.Minute).Unix()}
	st.Mu.Unlock()
	pass, e := st.openReset(mail, "123456")
	if e != nil || st.Has(mail) {
		t.Fatalf("memeriksa kode pengelola: %v", e)
	}
	if _, ok := st.takeReset(mail, pass); !ok {
		t.Fatal("tiketnya ditolak")
	}
	tok, e := st.resetPw(mail, "password-kuat", "")
	if e != nil || st.Who(tok) != mail || proto.BareToken(tok) {
		t.Fatalf("akun pengelola: %v", e)
	}
}

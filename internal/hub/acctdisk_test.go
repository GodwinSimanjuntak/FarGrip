package hub

// Berkas akun hub yang tidak bisa ditulis, misalnya karena disknya penuh (BUG-17): password baru gagal tanpa akibat apa pun,
// dan yang berubah di memori selama itu sampai ke berkas dengan sendirinya begitu bisa ditulis lagi.

import (
	"bytes"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"fargrip/internal/proto"
	"fargrip/internal/testkit"
	"fargrip/internal/wake"
)

// blockSave membuat berkas akun st tidak bisa ditulis sampai fungsi hasilnya dipanggil: di tempat berkas sementaranya ada
// folder. Penyimpanan yang gagal diulang tiap 5 ms.
func blockSave(t *testing.T, st *AccountStore) (open func()) {
	t.Helper()
	st.Mu.Lock()
	defer st.Mu.Unlock()
	st.retry = 5 * time.Millisecond
	if err := os.Mkdir(st.Path+".tmp", 0o700); err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	open = func() { once.Do(func() { os.Remove(st.Path + ".tmp") }) }
	t.Cleanup(func() { // jangan tinggalkan pengulangan yang membuat lagi folder tes yang sudah dihapus
		open()
		waitSaved(t, st)
	})
	return open
}

// waitSaved menunggu penyimpanan ulang selesai, tanpa menyimpan apa pun sendiri.
func waitSaved(t *testing.T, st *AccountStore) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		st.Mu.Lock()
		done := !st.unsaved && !st.retrying
		st.Mu.Unlock()
		if done {
			return
		}
		if time.Now().After(end) {
			t.Error("berkas akun tidak pernah tersimpan lagi dengan sendirinya")
			return
		}
	}
}

// memory = isi memori hub dalam bentuk berkas akunnya.
func memory(t *testing.T, st *AccountStore) string {
	t.Helper()
	st.Mu.Lock()
	defer st.Mu.Unlock()
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func fileText(t *testing.T, st *AccountStore) string {
	t.Helper()
	b, err := os.ReadFile(st.Path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestFailedSaveKeepsAccount(t *testing.T) {
	const pw, newPw = "password-kuat-sekali", "password-lebih-kuat"
	const id1, id2 = "111111111", "222222222"
	for _, how := range []string{"ganti password", "lupa password"} {
		t.Run(how, func(t *testing.T) {
			h := newBangunHub(t)
			st := h.Accts
			tok1, e := st.Register(wakerMail, pw)
			if e != nil {
				t.Fatal(e.Msg)
			}
			tok2, _, _ := st.Login(wakerMail, pw)
			one, _ := h.host(id1, tok1, testkit.WolKey, testHome(1), []string{"aa:bb:cc:dd:ee:01"}, false)
			two, _ := h.host(id2, tok2, testkit.WolKey, testHome(1), []string{"aa:bb:cc:dd:ee:02"}, false)
			hp, cred := h.phone(tok1, "HP"), h.guardCred(tok1, "Raspberry", "")
			conf := wake.WolConf{Ring: wolRing, Home: testHome(1)}
			guard := h.dial(wake.GuardRegister(cred, conf))
			guard.expect(t, "registered")
			if h.why(hp) != "200" {
				t.Fatal("HP tidak bisa dipakai sebelum diuji")
			}
			st.Mu.Lock()
			st.Resets[wakerMail] = acctReset{Hash: st.codeHash(wakerMail, "123456"), Exp: st.Now().Add(15 * time.Minute).Unix()}
			st.save()
			signed := st.Devs[wakerMail][0].Net != "" && st.Devs[wakerMail][0].Sig != ""
			st.Mu.Unlock()
			if !signed {
				t.Fatal("PC uji tidak punya tanda jaringan dan tanda tangan")
			}
			path, body := "/api/account/password", map[string]string{"password": pw, "new": newPw}
			if how == "lupa password" {
				path, body = "/api/account/forgot", map[string]string{"email": wakerMail, "code": "123456", "new": newPw}
			}

			unblock := blockSave(t, st)
			mem, file := memory(t, st), fileText(t, st)
			for range 2 { // yang gagal bisa diulang
				code, out, _ := h.do("POST", path, jar{bearer: tok1}, body)
				if code != 500 || out["error"] != "Server gagal menyimpan password" || out["token"] != nil {
					t.Fatalf("saat berkasnya tidak bisa ditulis: %d %v", code, out)
				}
			}
			if now := memory(t, st); now != mem {
				t.Errorf("isi memori berubah walau password baru gagal disimpan:\n%s\nsemula:\n%s", now, mem)
			}
			if fileText(t, st) != file {
				t.Error("berkas akun berubah")
			}
			for name, in := range map[string]inbox{"PC pertama": one, "PC kedua": two, "penjaga": guard} {
				t.Run(name, func(t *testing.T) { in.none(t, proto.AcctRevoked, 100*time.Millisecond) })
			}
			for _, tok := range []string{tok1, tok2} {
				if st.Who(tok) == "" {
					t.Error("token PC tidak berlaku lagi")
				}
			}
			h.Mu.Lock()
			if len(h.guards) != 1 || h.Hosts[id1] == nil || h.Hosts[id1].acct != wakerMail || h.Hosts[id2] == nil || h.Hosts[id2].acct != wakerMail {
				t.Error("PC atau penjaga diputus")
			}
			h.Mu.Unlock()
			if why := h.why(hp); why != "200" {
				t.Errorf("HP ditolak: %s", why)
			}
			if !st.CheckPw(wakerMail, pw) || st.CheckPw(wakerMail, newPw) {
				t.Error("yang berlaku bukan lagi password lama")
			}

			// bisa ditulis lagi: berkasnya sama dengan memori, dan permintaan yang sama kini berhasil, dengan kode yang sama
			unblock()
			waitSaved(t, st)
			if fileText(t, st) != memory(t, st) {
				t.Error("berkas akun tidak sama dengan memori sesudah bisa ditulis lagi")
			}
			code, out, _ := h.do("POST", path, jar{bearer: tok1}, body)
			if code != 200 {
				t.Fatalf("sesudah bisa ditulis lagi: %d %v", code, out)
			}
			one.expect(t, proto.AcctRevoked)
			two.expect(t, proto.AcctRevoked)
			if m := guard.expect(t, proto.AcctRevoked); m.Reason != proto.WakerAgain || h.why(hp) != proto.WakerAgain {
				t.Errorf("penjaga %+v, HP %s", m, h.why(hp))
			}
			again, err := openAccounts(st.Path)
			if err != nil {
				t.Fatal(err)
			}
			if !again.CheckPw(wakerMail, newPw) || again.Who(out["token"].(string)) != wakerMail || again.Who(tok1) != "" || again.Who(tok2) != "" || len(again.Resets) != 0 {
				t.Error("password baru tidak ada di berkas akun")
			}
		})
	}
}

// Yang tidak dibatalkan saat berkasnya gagal ditulis (PC dikeluarkan, percobaan kode yang salah) tetap berlaku di memori, dan
// sampai ke berkas dengan sendirinya. Akun yang gagal dibuat tidak ikut.
// Masuk akun yang gagal disimpan tidak mengeluarkan PC lain: di batas maxTokens, token terlama dibuang untuk yang baru.
func TestFailedLoginKeepsOldest(t *testing.T) {
	const mail, pw = "a@contoh.id", "password-kuat-sekali"
	st, err := openAccounts(filepath.Join(t.TempDir(), "akun.json"))
	if err != nil {
		t.Fatal(err)
	}
	first, e := st.Register(mail, pw)
	if e != nil {
		t.Fatal(e.Msg)
	}
	st.Mu.Lock()
	for len(st.Tokens) < maxTokens {
		st.Issue(mail)
	}
	k := st.Tokens[proto.TokenKey(first)]
	k.Exp-- // yang ini paling cepat habis, jadi yang pertama dibuang
	st.Tokens[proto.TokenKey(first)] = k
	st.Mu.Unlock()
	open := blockSave(t, st)
	before := memory(t, st)
	if tok, _, e := st.Login(mail, pw); e == nil || e.Code != 500 || tok != "" {
		t.Fatalf("masuk selagi berkasnya tidak bisa ditulis: %q %+v", tok, e)
	}
	if memory(t, st) != before || st.Who(first) != mail {
		t.Error("masuk yang gagal mengubah akun di memori")
	}
	open()
	waitSaved(t, st)
	if _, _, e := st.Login(mail, pw); e != nil || st.Who(first) != "" {
		t.Errorf("sesudah bisa ditulis: %+v, token terlama masih berlaku: %v", e, st.Who(first) != "")
	}
}

func TestFailedSaveIsRetried(t *testing.T) {
	const mail, pw, id = "a@contoh.id", "password-kuat-sekali", "222222222"
	srv, hub, code := revokeHub(t)
	st := hub.Accts
	tok1, _ := st.Register(mail, pw)
	tok2, _, _ := st.Login(mail, pw)
	one, two := regHost(t, srv, "111111111", tok1), regHost(t, srv, id, tok2)
	unblock := blockSave(t, st)
	file := fileText(t, st)

	if c, out := hubPost(t, srv.URL, "register", "", map[string]string{"email": "b@contoh.id", "password": pw}); c != 500 || out["error"] != "Server gagal menyimpan akun" {
		t.Fatalf("daftar: %d %v", c, out)
	}
	if c, out := hubPost(t, srv.URL, "devices", tok1, map[string]string{"id": id}); c != 200 || len(out["devices"].([]any)) != 1 {
		t.Fatalf("mengeluarkan PC: %d %v", c, out)
	}
	two.expect(t, proto.AcctRevoked)
	one.none(t, proto.AcctRevoked, 50*time.Millisecond)
	if st.Who(tok2) != "" || st.Who(tok1) != mail {
		t.Fatal("yang dicabut harus token PC yang dikeluarkan saja")
	}
	if c, out := hubPost(t, srv.URL, "forgot", "", map[string]string{"email": mail}); c != 200 {
		t.Fatalf("minta kode: %d %v", c, out)
	}
	sent := code()
	if c, _ := hubPost(t, srv.URL, "forgot", "", map[string]string{"email": mail, "code": "x", "new": pw}); c != 400 {
		t.Fatalf("kode salah: %d", c)
	}
	if fileText(t, st) != file {
		t.Fatal("berkas akun berubah selagi tidak bisa ditulis")
	}

	unblock()
	waitSaved(t, st)
	again, err := openAccounts(st.Path) // hub dimulai ulang
	if err != nil {
		t.Fatal(err)
	}
	if len(again.Users) != 1 || !again.CheckPw(mail, pw) || again.Who(tok1) != mail || again.Who(tok2) != "" || again.Owns(mail, id) || again.Resets[mail].Tries != 1 {
		t.Fatalf("sesudah hub dimulai ulang: %s", memory(t, again))
	}
	// berkasnya saja tidak cukup untuk memeriksa kodenya (codeHash), jadi hub yang dimulai ulang membatalkannya
	if _, e := again.finishReset(mail, sent, "password-lebih-kuat"); e == nil {
		t.Fatal("kode dari email bisa dihitung dari berkas akun")
	}
	if _, e := st.finishReset(mail, sent, "password-lebih-kuat"); e != nil {
		t.Fatalf("kode dari email: %s", e.Msg)
	}
}

// logBuf menampung log hub selama tes.
type logBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func (l *logBuf) count(s string) int { return strings.Count(l.String(), s) }

func TestFailedSaveIsLogged(t *testing.T) {
	st, err := openAccounts(t.TempDir() + "/acc.json")
	if err != nil {
		t.Fatal(err)
	}
	var out logBuf
	log.SetOutput(&out)
	defer log.SetOutput(os.Stderr)
	unblock := blockSave(t, st)
	const line = "gagal menyimpan berkas akun"
	// Hub dari tes sebelumnya bisa baru menutup koneksinya sekarang, sesudah foldernya dihapus: barisnya bukan urusan tes ini.
	log.Printf("akun: %s, dicoba lagi sendiri sampai berhasil: open /tmp/lain/acc.json.tmp: no such file or directory", line)
	failed := func() int { return strings.Count(out.String(), "berhasil: open "+st.Path) }
	for range 3 {
		if _, e := st.Register("a@contoh.id", "password-kuat-sekali"); e == nil {
			t.Fatal("daftar berhasil")
		}
	}
	time.Sleep(50 * time.Millisecond) // beberapa kali diulang
	if n := failed(); n != 1 {
		t.Fatalf("%d baris di log dalam semenit pertama, harus 1", n)
	}
	st.Mu.Lock()
	st.logged = st.logged.Add(-time.Minute)
	st.Mu.Unlock()
	for end := time.Now().Add(3 * time.Second); failed() != 2; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("%d baris di log sesudah semenit, harus 2", failed())
		}
	}
	unblock()
	waitSaved(t, st)
	for end := time.Now().Add(3 * time.Second); out.count("berkas akun tersimpan lagi") == 0 && time.Now().Before(end); { // ditulis sesudah berkasnya tersimpan
		time.Sleep(5 * time.Millisecond)
	}
	if failed() != 2 || out.count("berkas akun tersimpan lagi") != 1 {
		t.Fatalf("log sesudah berkasnya tersimpan lagi tidak benar:\n%s", out.String())
	}
}

// Disk penuh sungguhan lewat /dev/full: berkas lama utuh, dan berkas sementaranya tidak tertinggal.
func TestFullDiskKeepsOldFile(t *testing.T) {
	st, err := openAccounts(t.TempDir() + "/acc.json")
	if err != nil {
		t.Fatal(err)
	}
	login(st, "a@contoh.id")
	if f, err := os.OpenFile("/dev/full", os.O_WRONLY, 0); err != nil {
		t.Skip("tidak ada /dev/full di sistem ini")
	} else {
		f.Close()
	}
	file := fileText(t, st)
	if err := os.Symlink("/dev/full", st.Path+".tmp"); err != nil {
		t.Fatal(err)
	}
	st.Mu.Lock()
	st.Issue("a@contoh.id")
	err = st.write()
	st.Mu.Unlock()
	if !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("menulis ke disk penuh: %v", err)
	}
	if _, err := os.Lstat(st.Path + ".tmp"); !os.IsNotExist(err) || fileText(t, st) != file {
		t.Fatalf("berkas lama berubah, atau berkas sementaranya tertinggal: %v", err)
	}
}

// Salinan untuk password baru tidak berbagi tabel atau daftar PC dengan aslinya; tabel yang ditambahkan nanti ikut diperiksa.
func TestAcctDataClone(t *testing.T) {
	d := acctData{Users: map[string]*AcctUser{"a": {}}, Tokens: map[string]acctToken{"a": {}}, Devs: map[string][]AcctDev{"a": {{ID: "1"}}},
		Resets: map[string]acctReset{"a": {}}, Wakers: map[string]waker{"a": {}}, Owned: true}
	c := d.clone()
	if !reflect.DeepEqual(c, d) {
		t.Fatalf("salinannya lain: %+v", c)
	}
	dv, cv := reflect.ValueOf(d), reflect.ValueOf(c)
	for i := range dv.NumField() {
		if f := dv.Field(i); f.Kind() == reflect.Map && (f.Len() == 0 || f.Pointer() == cv.Field(i).Pointer()) {
			t.Errorf("tabel %s kosong di tes ini atau dipakai bersama", dv.Type().Field(i).Name)
		}
	}
	if c.Devs["a"][0].ID = "2"; d.Devs["a"][0].ID != "1" {
		t.Error("daftar PC dipakai bersama")
	}
}

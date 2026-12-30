package hub

// Umur, jumlah, dan pemilik token akun (KAM-03) di hub sungguhan, dengan jam yang dimajukan tes.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"fargrip/internal/proto"
	"fargrip/internal/testkit"
)

// tokHub = hub sungguhan dengan akun; add memajukan jamnya. every = jeda pemeriksaan umur token.
func tokHub(t *testing.T, every time.Duration) (srv *testkit.FakeHub, st *AccountStore, add func(time.Duration)) {
	t.Helper()
	dir, err := os.MkdirTemp("", "bd-token") // lihat revokeHub: hub masih menulis saat koneksi uji ditutup
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { time.Sleep(50 * time.Millisecond); os.RemoveAll(dir) })
	hub := NewHub(nil)
	hub.RenewEvery = every
	hub.RegLim.Near.N, hub.ClaimLim.Near.N = 1000, 1000
	if err := hub.EnableAccounts(filepath.Join(dir, "acc.json"), nil); err != nil {
		t.Fatal(err)
	}
	if err := hub.EnableReports(filepath.Join(dir, "laporan"), []string{"a@contoh.id"}); err != nil { // halaman /admin
		t.Fatal(err)
	}
	st = hub.Accts
	return testkit.NewFakeHub(t, hub.Handler().ServeHTTP), st, moveClock(st)
}

func moveClock(st *AccountStore) func(time.Duration) {
	var off atomic.Int64
	st.Mu.Lock()
	st.Now = func() time.Time { return time.Now().Add(time.Duration(off.Load())) }
	st.Mu.Unlock()
	return func(d time.Duration) { off.Add(int64(d)) }
}

// login = masuk akun tanpa menghitung hash password (lambat); token yang dibuat sama dengan st.login.
func login(st *AccountStore, email string) string {
	st.Mu.Lock()
	defer st.Mu.Unlock()
	tok := st.Issue(email)
	st.save()
	return tok
}

// me = pemeriksaan token seperti yang dilakukan host tiap 45 detik.
func me(t *testing.T, srv *testkit.FakeHub, tok string) int {
	t.Helper()
	var out map[string]any
	code, err := proto.AcctDo("GET", srv.URL, "me", nil, tok, &out)
	if err != nil {
		t.Fatal(err)
	}
	return code
}

func TestConnectedPCKeepsAccount(t *testing.T) {
	srv, st, add := tokHub(t, 2*time.Millisecond)
	tok, _ := st.Register("a@contoh.id", "password-kuat")
	regHost(t, srv, "111111111", tok)
	in := regHost(t, srv, "111111111", tok) // tersambung ulang selagi koneksi lamanya belum putus; sesudah itu satu koneksi
	left := func() time.Duration {
		st.Mu.Lock()
		defer st.Mu.Unlock()
		return time.Unix(st.Tokens[proto.TokenKey(tok)].Exp, 0).Sub(st.Now())
	}
	for d := 1; d <= 100; d++ {
		add(testkit.Day)
		for end := time.Now().Add(3 * time.Second); left() < tokenRenewBelow-time.Minute; time.Sleep(time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("hari %d: sisa umur token %v, tidak diperpanjang", d, left())
			}
		}
		if c := me(t, srv, tok); c != 200 {
			t.Fatalf("hari %d: token ditolak (%d)", d, c)
		}
	}
	in.none(t, proto.AcctRevoked, 100*time.Millisecond)
}

func TestRegisteringPCKeepsAccount(t *testing.T) {
	srv, st, add := tokHub(t, time.Hour)
	tok, _ := st.Register("a@contoh.id", "password-kuat")
	for d := 0; d <= 200; d += 5 {
		in := regHost(t, srv, "111111111", tok)
		if c := me(t, srv, tok); c != 200 {
			t.Fatalf("hari %d: token ditolak (%d)", d, c)
		}
		if d == 200 {
			in.none(t, proto.AcctRevoked, 100*time.Millisecond)
		}
		add(5 * testkit.Day)
	}
}

// Token yang tidak dipakai PC mana pun habis 90 hari sejak masuk, juga bila ditanyakan tiap hari.
func TestTokenWithoutPCEnds(t *testing.T) {
	srv, st, add := tokHub(t, 2*time.Millisecond)
	tok, _ := st.Register("a@contoh.id", "password-kuat")
	for d := 1; d <= 91; d++ {
		add(testkit.Day)
		if c := me(t, srv, tok); (c == 200) != (d < 90) && d != 90 {
			t.Fatalf("hari %d: %d", d, c)
		}
	}
	regHost(t, srv, "111111111", tok).expect(t, proto.AcctRevoked) // mendaftar tidak menghidupkannya lagi
	if c := me(t, srv, tok); c != 401 {
		t.Fatalf("token habis hidup lagi: %d", c)
	}
}

// ID baru boleh didaftarkan siapa saja, jadi ID karangan yang memakai token curian tidak memperpanjangnya, baik dengan
// mendaftar berulang maupun dengan tetap tersambung. PC pemilik token itu tetap bisa, walau ID karangan itu ikut tercatat.
func TestStolenTokenEnds(t *testing.T) {
	for _, back := range []bool{false, true} {
		srv, st, add := tokHub(t, 2*time.Millisecond)
		tok, _ := st.Register("a@contoh.id", "password-kuat")
		st.TouchDevice("a@contoh.id", "111111111", "PC", tok, nil)
		for d := 0; d <= 80; d += 40 {
			regHost(t, srv, "987654321", tok)
			time.Sleep(20 * time.Millisecond) // renewLoop sempat memeriksa koneksi yang tetap terbuka ini
			if back {
				st.TouchDevice("a@contoh.id", "111111111", "PC", tok, nil)
			}
			if c := me(t, srv, tok); c != 200 {
				t.Fatalf("hari %d: %d", d, c)
			}
			add(40 * testkit.Day)
		}
		if c := me(t, srv, tok); (c == 200) != back { // hari 120
			t.Fatalf("PC pemiliknya masih dipakai: %v, token: %d", back, c)
		}
	}
}

// Token yang tidak dibuat untuk sebuah PC tidak menjadi milik ID karangan yang mendaftar dengannya: habis pada waktunya
// semula walau ID itu tetap tersambung, tidak ikut selamat saat perangkat lain dihapus, dan tidak diadopsi saat hub dimulai
// ulang. PC sungguhan di akun yang sama tetap diperpanjang.
func TestMadeUpPCDoesNotOwnToken(t *testing.T) {
	const mail, fake, real = "a@contoh.id", "987654321", "111111111"
	admin := func(t *testing.T, srv *testkit.FakeHub, tok string) {
		req, _ := http.NewRequest("GET", srv.URL+"/api/admin/me", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if resp.Body.Close(); resp.StatusCode != 200 {
			t.Fatalf("halaman admin: %d", resp.StatusCode)
		}
	}
	for name, before := range map[string]func(t *testing.T, srv *testkit.FakeHub, st *AccountStore, add func(time.Duration), tok string){
		"halaman admin": func(t *testing.T, srv *testkit.FakeHub, _ *AccountStore, _ func(time.Duration), tok string) {
			admin(t, srv, tok)
		},
		"tidak pernah mendaftar": func(_ *testing.T, _ *testkit.FakeHub, _ *AccountStore, add func(time.Duration), _ string) {
			add(tokenClaim)
		},
		"catatan hub lama": func(_ *testing.T, _ *testkit.FakeHub, st *AccountStore, _ func(time.Duration), tok string) {
			st.Mu.Lock()
			st.Tokens[proto.TokenKey(tok)] = acctToken{Email: mail, Exp: st.Tokens[proto.TokenKey(tok)].Exp}
			st.Mu.Unlock()
		},
	} {
		t.Run(name, func(t *testing.T) {
			srv, st, add := tokHub(t, 2*time.Millisecond)
			pcTok, _ := st.Register(mail, "password-kuat")
			pc := regHost(t, srv, real, pcTok)
			admin(t, srv, pcTok) // token yang sudah milik PC tetap miliknya
			st.Mu.Lock()
			if x := st.Tokens[proto.TokenKey(pcTok)]; x.PC != real {
				t.Errorf("token PC dipakai di halaman admin, pemiliknya kini %q", x.PC)
			}
			st.Mu.Unlock()
			tok := login(st, mail)
			get := func(s *AccountStore) acctToken {
				s.Mu.Lock()
				defer s.Mu.Unlock()
				return s.Tokens[proto.TokenKey(tok)]
			}
			exp := get(st).Exp
			before(t, srv, st, add, tok)
			for d := 0; d < 80; d += 40 { // sisa 90, 50, lalu 10 hari
				regHost(t, srv, fake, tok)
				time.Sleep(20 * time.Millisecond) // renewLoop sempat memeriksa koneksi yang tetap terbuka ini
				if x := get(st); x.PC != "" || x.Exp != exp {
					t.Fatalf("hari %d: token diadopsi atau diperpanjang: %+v, semula habis %d", d, x, exp)
				}
				add(40 * testkit.Day)
			}
			time.Sleep(20 * time.Millisecond)
			// hub dimulai ulang selagi ID karangan itu tercatat memakainya
			if again, err := openAccounts(st.Path); err != nil || get(again).PC != "" || get(again).Exp != exp {
				t.Fatalf("sesudah hub dimulai ulang: %+v, %v", get(again), err)
			}
			// perangkat lain dihapus: token ini tidak dianggap dipegang sebuah PC
			other := login(st, mail)
			st.TouchDevice(mail, "222222222", "PC", other, nil)
			st.Mu.Lock()
			kept := st.Tokens[proto.TokenKey(tok)]
			st.Mu.Unlock()
			st.removeDevice(mail, "222222222", pcTok)
			if me(t, srv, tok) != 401 || me(t, srv, pcTok) != 200 {
				t.Fatal("token tak terpakai selamat dari penghapusan perangkat, atau PC sungguhan ikut keluar")
			}
			st.Mu.Lock()
			st.Tokens[proto.TokenKey(tok)] = kept // dikembalikan untuk melihat kapan ia habis
			st.Mu.Unlock()
			add(11 * testkit.Day)
			if me(t, srv, tok) != 401 {
				t.Fatal("token hidup melewati waktunya semula")
			}
			time.Sleep(20 * time.Millisecond)
			if me(t, srv, pcTok) != 200 {
				t.Fatal("PC sungguhan keluar dari akun")
			}
			pc.none(t, proto.AcctRevoked, 50*time.Millisecond)
		})
	}
}

// Aplikasi menyebut PC-nya saat masuk akun, daftar, dan membuat password baru, jadi token itu milik PC itu walau hub baru
// menerima pendaftarannya lama sesudahnya (mis. ditunda batas ID baru per alamat). ID lain tidak bisa mendahuluinya, dan ID
// yang tidak sah diabaikan.
func TestTokenNamesItsPC(t *testing.T) {
	const late, other = "222222222", "987654321"
	auth, _ := proto.AcctSecrets(testkit.AcctMail, testkit.AcctPwOld)
	next, _ := proto.AcctSecrets(testkit.AcctMail, testkit.AcctPwNew)
	for path, body := range map[string]map[string]string{
		"register": {"password": auth}, "login": {"password": auth}, "password": {"password": auth, "new": next}, "forgot": {"code": "123456", "new": next},
	} {
		t.Run(path, func(t *testing.T) {
			srv, st, add := tokHub(t, 2*time.Millisecond)
			mine := ""
			if path != "register" {
				mine, _ = st.Register(testkit.AcctMail, auth)
			}
			st.Mu.Lock()
			st.Resets[testkit.AcctMail] = acctReset{Hash: st.codeHash(testkit.AcctMail, "123456"), Exp: st.Now().Add(time.Minute).Unix()}
			st.Mu.Unlock()
			body["email"], body["id"] = testkit.AcctMail, late
			_, out := hubPost(t, srv.URL, path, mine, body)
			tok, _ := out["token"].(string)
			regHost(t, srv, other, tok)
			st.Mu.Lock()
			if x := st.Tokens[proto.TokenKey(tok)]; x.PC != late {
				t.Errorf("pemilik token %q", x.PC)
			}
			st.Mu.Unlock()
			add(testkit.Day)
			in := regHost(t, srv, late, tok)
			gone := login(st, testkit.AcctMail)
			st.TouchDevice(testkit.AcctMail, "333333333", "PC", gone, nil)
			st.removeDevice(testkit.AcctMail, "333333333", login(st, testkit.AcctMail))
			for d := 0; d < 200; d += 40 {
				if c := me(t, srv, tok); c != 200 {
					t.Fatalf("hari %d: %d", d, c)
				}
				add(40 * testkit.Day)
				regHost(t, srv, late, tok)
			}
			in.none(t, proto.AcctRevoked, 50*time.Millisecond)
		})
	}
	_, st, _ := tokHub(t, time.Hour)
	st.Register(testkit.AcctMail, auth)
	tok := login(st, testkit.AcctMail)
	st.forPC(tok, "bukan-id")
	if x := st.Tokens[proto.TokenKey(tok)]; x.PC != "" || x.Claim == 0 {
		t.Fatalf("ID tidak sah: %+v", x)
	}
}

// Berkas akun hari ini: PC yang tercatat memakai tokennya tetap masuk berbulan-bulan, baik dari hub yang belum mencatat
// pemilik maupun yang sudah ("pc"). Token yang tidak tercatat di PC mana pun (halaman /admin) tidak mendapat pemilik.
func TestTokensOfTodaysFileKeepTheirPC(t *testing.T) {
	const mail, id, id2 = "a@contoh.id", "111111111", "222222222"
	path := filepath.Join(t.TempDir(), "acc.json")
	exp := time.Now().Add(85 * testkit.Day).Unix()
	os.WriteFile(path, []byte(fmt.Sprintf(`{"users":{},"tokens":{"%[1]s":{"email":"%[4]s","exp":%[5]d},
		"%[2]s":{"email":"%[4]s","exp":%[5]d,"pc":"%[7]s"},"%[3]s":{"email":"%[4]s","exp":%[5]d}},
		"devices":{"%[4]s":[{"id":"%[6]s","name":"PC","last":5,"tok":"%[1]s"},
		{"id":"%[7]s","name":"PC","last":5,"tok":"%[2]s","toks":["%[2]s"]}]}}`,
		proto.TokenKey("lama"), proto.TokenKey("baru"), proto.TokenKey("admin"), mail, exp, id, id2)), 0o600)
	st, err := openAccounts(path)
	if err != nil {
		t.Fatal(err)
	}
	add := moveClock(st)
	for d := 0; d < 200; d += 40 {
		st.TouchDevice(mail, id, "PC", "lama", nil)
		st.TouchDevice(mail, id2, "PC", "baru", nil)
		st.TouchDevice(mail, "987654321", "X", "admin", nil)
		if st.Who("lama") != mail || st.Who("baru") != mail || (st.Who("admin") == mail) != (d <= 80) {
			t.Fatalf("hari %d: %+v", d, st.Tokens)
		}
		now := st.Now
		if st, err = openAccounts(path); err != nil { // hub dimulai ulang tiap kali
			t.Fatal(err)
		}
		st.Now = now
		add(40 * testkit.Day)
	}
}

func TestManyLoginsSignNobodyOut(t *testing.T) {
	srv, st, add := tokHub(t, time.Hour)
	first, _ := st.Register("a@contoh.id", "password-kuat") // = masuk ke-1
	toks := []string{first}
	pc := regHost(t, srv, "111111111", first)
	for n := 2; n <= 40; n++ {
		add(time.Minute)
		if n != 11 && n != 40 {
			toks = append(toks, login(st, "a@contoh.id"))
			continue
		}
		tok, _, e := st.Login("a@contoh.id", "password-kuat")
		if e != nil {
			t.Fatal(e.Msg)
		}
		toks = append(toks, tok)
		for i, x := range toks {
			if me(t, srv, x) != 200 {
				t.Fatalf("masuk ke-%d mengeluarkan masuk ke-%d", n, i+1)
			}
		}
	}
	pc.none(t, proto.AcctRevoked, 100*time.Millisecond)
}

// Di atas batas, yang dibuang lebih dulu token yang tidak dipakai PC mana pun, walau token PC lebih cepat habis.
func TestTokenLimitDropsUnusedFirst(t *testing.T) {
	const mail = "a@contoh.id"
	srv, st, add := tokHub(t, time.Hour)
	st.maxDevs = 2 * maxTokens                      // yang dites di sini tokennya, bukan jumlah PC-nya
	online, _ := st.Register(mail, "password-kuat") // paling cepat habis, tapi PC-nya tersambung
	regHost(t, srv, "111111111", online)
	add(time.Minute)
	offline := login(st, mail)
	add(time.Minute)
	st.TouchDevice(mail, "222222222", "PC", offline, nil)
	var unused []string
	for len(unused) < maxTokens-2 {
		add(time.Minute)
		unused = append(unused, login(st, mail))
	}
	alive := func(tok string) bool { return st.Who(tok) != "" }
	for _, x := range append([]string{online, offline}, unused...) {
		if !alive(x) {
			t.Fatal("token hilang sebelum batas terlewati")
		}
	}
	add(time.Minute)
	last := login(st, mail) // token ke-65
	if alive(unused[0]) || !alive(unused[1]) || !alive(online) || !alive(offline) || !alive(last) {
		t.Fatalf("yang dibuang bukan token tak terpakai yang paling cepat habis: tak terpakai %v %v, tersambung %v, offline %v, baru %v",
			alive(unused[0]), alive(unused[1]), alive(online), alive(offline), alive(last))
	}
	// baru dipakai mendaftar lama sesudah dibuat, mis. oleh ID karangan: tetap dihitung tak terpakai
	add(tokenClaim)
	for i, x := range append(unused[1:], last) {
		st.TouchDevice(mail, fmt.Sprintf("3%08d", i), "PC", x, nil)
	}
	add(time.Minute)
	st.TouchDevice(mail, "333333333", "PC", login(st, mail), nil)
	if alive(unused[1]) || !alive(unused[2]) || !alive(online) || !alive(offline) {
		t.Fatalf("token ID karangan: %v %v, tersambung %v, offline %v", alive(unused[1]), alive(unused[2]), alive(online), alive(offline))
	}
	// semua token kini dipegang mesin: yang offline lebih dulu; yang tersambung dan yang baru dibuat tetap
	var held []string
	for i := range maxTokens - 3 {
		add(time.Minute)
		held = append(held, login(st, mail))
		st.TouchDevice(mail, fmt.Sprintf("4%08d", i), "PC", held[i], nil)
	}
	if !alive(offline) || !alive(online) {
		t.Fatalf("token PC dibuang selagi masih ada yang tak terpakai: offline %v, tersambung %v", alive(offline), alive(online))
	}
	last = login(st, mail)
	if alive(offline) || !alive(online) || !alive(last) || !alive(held[0]) {
		t.Fatalf("semua terpakai: offline %v, tersambung %v, baru %v", alive(offline), alive(online), alive(last))
	}
}

// Menghapus mesin mencabut semua token yang pernah dipakainya mendaftar, bukan hanya yang terakhir, dan langsung mengakhiri
// pendaftarannya. Token itu tidak bisa memasukkannya lagi, dan tidak hidup lagi karena mendaftar.
func TestRemoveDeviceRevokesAllItsTokens(t *testing.T) {
	const mail, id, id2, other = "a@contoh.id", "222222222", "333333333", "111111111"
	srv, st, add := tokHub(t, time.Hour)
	mine, _ := st.Register(mail, "password-kuat")
	keep := regHost(t, srv, other, mine)
	toks := []string{login(st, mail), login(st, mail), login(st, mail)}
	var in inbox
	for _, x := range toks {
		in = regHost(t, srv, id, x)
	}
	second := regHost(t, srv, id2, toks[0]) // ID lain yang didaftarkan dengan token mesin itu
	add(40 * testkit.Day)                   // sisa 50 hari: pendaftaran akan memperpanjang token yang masih berlaku
	code, out := hubPost(t, srv.URL, "devices", mine, map[string]string{"id": id})
	if code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	in.expect(t, proto.AcctRevoked)
	second.expect(t, proto.AcctRevoked)
	for i, x := range toks {
		if c := me(t, srv, x); c != 401 {
			t.Errorf("token ke-%d mesin yang dihapus masih berlaku: %d", i+1, c)
		}
		regHost(t, srv, id, x).expect(t, proto.AcctRevoked)
		if c := me(t, srv, x); c != 401 {
			t.Errorf("token ke-%d hidup lagi setelah mendaftar: %d", i+1, c)
		}
	}
	st.TouchDevice(mail, id, "PC", toks[0], nil) // dicabut di antara pemeriksaan token dan pencatatan mesin
	if st.Owns(mail, id) || !st.Owns(mail, other) || me(t, srv, mine) != 200 {
		t.Error("mesin yang dihapus tercatat lagi, atau mesin lain ikut keluar")
	}
	keep.none(t, proto.AcctRevoked, 100*time.Millisecond)
}

// Cara lain mencabut token: pendaftaran sesudahnya tidak menghidupkannya, walau sudah waktunya diperpanjang.
func TestRevokedTokenStaysRevoked(t *testing.T) {
	const mail, pw = "a@contoh.id", "password-kuat"
	for name, revoke := range map[string]func(st *AccountStore, tok string){
		"ganti password": func(st *AccountStore, _ string) { st.setPassword(mail, "password-lebih-kuat") },
		"hapus akun":     func(st *AccountStore, _ string) { st.deleteAccount(mail) },
		"keluar":         func(st *AccountStore, tok string) { st.Logout(tok) },
		"pindah akun": func(st *AccountStore, tok string) {
			b, _ := st.Register("b@contoh.id", pw)
			st.TouchDevice(mail, "111111111", "PC", login(st, mail), nil)
			st.TouchDevice("b@contoh.id", "111111111", "PC", b, nil)
		},
	} {
		t.Run(name, func(t *testing.T) {
			srv, st, add := tokHub(t, 2*time.Millisecond)
			tok, _ := st.Register(mail, pw)
			regHost(t, srv, "111111111", tok)
			add(40 * testkit.Day)
			revoke(st, tok)
			regHost(t, srv, "111111111", tok).expect(t, proto.AcctRevoked)
			time.Sleep(20 * time.Millisecond)
			if c := me(t, srv, tok); c != 401 {
				t.Fatalf("token yang dicabut: %d", c)
			}
		})
	}
}

// Berkas akun dari hub versi sebelumnya: dibuka apa adanya, dan mesin yang hanya punya "tok" tetap tertangani.
func TestOldAccountFile(t *testing.T) {
	const mail, id = "a@contoh.id", "111111111"
	path := filepath.Join(t.TempDir(), "acc.json")
	exp := time.Now().Add(80 * testkit.Day).Unix()
	old := fmt.Sprintf(`{"users":{"%s":{"email":"%s","salt":"00","hash":"00","iter":1,"created":1}},
		"tokens":{"%s":{"email":"%s","exp":%d},"%s":{"email":"%s","exp":%d}},
		"devices":{"%s":[{"id":"%s","name":"PC","last":5,"tok":"%s","macs":["aa:bb:cc:dd:ee:ff"]}]}}`,
		mail, mail, proto.TokenKey("lama"), mail, exp, proto.TokenKey("lain"), mail, exp, mail, id, proto.TokenKey("lama"))
	os.WriteFile(path, []byte(old), 0o600)
	st, err := openAccounts(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Who("lama") != mail || st.Who("lain") != mail || st.Tokens[proto.TokenKey("lama")].Exp != exp {
		t.Fatalf("token lama: %+v", st.Tokens)
	}
	if d := st.Devices(mail); len(d) != 1 || d[0].Last != 5 || len(d[0].Macs) != 1 || len(d[0].held()) != 1 {
		t.Fatalf("mesin lama: %+v", d)
	}
	baru := login(st, mail)
	st.TouchDevice(mail, id, "PC", baru, nil)
	if st.Tokens[proto.TokenKey("lama")].PC != id {
		t.Fatalf("pemilik token lama: %+v", st.Tokens)
	}
	b, _ := os.ReadFile(path)
	var f struct{ Devices map[string][]AcctDev }
	if json.Unmarshal(b, &f); strings.Join(f.Devices[mail][0].Toks, " ") != proto.TokenKey("lama")+" "+proto.TokenKey(baru) {
		t.Fatalf("token dari data lama tidak ikut tercatat: %s", b)
	}
	// Hub lama hanya mencatat token terakhir tiap mesin: "lain" bisa jadi token lain mesin itu, jadi ikut dicabut. Token
	// peminta dan token mesin lain tetap.
	minta, sisa := login(st, mail), login(st, mail)
	st.TouchDevice(mail, "222222222", "PC-LAIN", sisa, nil)
	st.removeDevice(mail, id, minta)
	if st.Who("lama") != "" || st.Who(baru) != "" || st.Who("lain") != "" {
		t.Fatal("token mesin yang dihapus masih berlaku")
	}
	if st.Who(minta) != mail || st.Who(sisa) != mail {
		t.Fatal("peminta atau mesin lain ikut keluar")
	}
}

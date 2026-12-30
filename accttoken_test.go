package main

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
)

const day = 24 * time.Hour

// tokHub = hub sungguhan dengan akun; add memajukan jamnya. every = jeda pemeriksaan umur token.
func tokHub(t *testing.T, every time.Duration) (srv *fakeHub, st *accountStore, add func(time.Duration)) {
	t.Helper()
	dir, err := os.MkdirTemp("", "bd-token") // lihat revokeHub: hub masih menulis saat koneksi uji ditutup
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { time.Sleep(50 * time.Millisecond); os.RemoveAll(dir) })
	hub := NewHub(nil)
	hub.renewEvery = every
	hub.regLim.near.n, hub.claimLim.near.n = 1000, 1000
	if err := hub.EnableAccounts(filepath.Join(dir, "acc.json"), nil); err != nil {
		t.Fatal(err)
	}
	if err := hub.EnableReports(filepath.Join(dir, "laporan"), []string{"a@contoh.id"}); err != nil { // halaman /admin
		t.Fatal(err)
	}
	st = hub.accts
	return newFakeHub(t, hub.Handler().ServeHTTP), st, moveClock(st)
}

func moveClock(st *accountStore) func(time.Duration) {
	var off atomic.Int64
	st.mu.Lock()
	st.now = func() time.Time { return time.Now().Add(time.Duration(off.Load())) }
	st.mu.Unlock()
	return func(d time.Duration) { off.Add(int64(d)) }
}

// login = masuk akun tanpa menghitung hash password (lambat); token yang dibuat sama dengan st.login.
func login(st *accountStore, email string) string {
	st.mu.Lock()
	defer st.mu.Unlock()
	tok := st.issue(email)
	st.save()
	return tok
}

// me = pemeriksaan token seperti yang dilakukan host tiap 45 detik.
func me(t *testing.T, srv *fakeHub, tok string) int {
	t.Helper()
	var out map[string]any
	code, err := acctDo("GET", srv.URL, "me", nil, tok, &out)
	if err != nil {
		t.Fatal(err)
	}
	return code
}

func TestConnectedPCKeepsAccount(t *testing.T) {
	srv, st, add := tokHub(t, 2*time.Millisecond)
	tok, _ := st.register("a@contoh.id", "password-kuat")
	regHost(t, srv, "111111111", tok)
	in := regHost(t, srv, "111111111", tok) // tersambung ulang selagi koneksi lamanya belum putus; sesudah itu satu koneksi
	left := func() time.Duration {
		st.mu.Lock()
		defer st.mu.Unlock()
		return time.Unix(st.Tokens[tokenKey(tok)].Exp, 0).Sub(st.now())
	}
	for d := 1; d <= 100; d++ {
		add(day)
		for end := time.Now().Add(3 * time.Second); left() < tokenRenewBelow-time.Minute; time.Sleep(time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("hari %d: sisa umur token %v, tidak diperpanjang", d, left())
			}
		}
		if c := me(t, srv, tok); c != 200 {
			t.Fatalf("hari %d: token ditolak (%d)", d, c)
		}
	}
	in.none(t, acctRevoked, 100*time.Millisecond)
}

func TestRegisteringPCKeepsAccount(t *testing.T) {
	srv, st, add := tokHub(t, time.Hour)
	tok, _ := st.register("a@contoh.id", "password-kuat")
	for d := 0; d <= 200; d += 5 {
		in := regHost(t, srv, "111111111", tok)
		if c := me(t, srv, tok); c != 200 {
			t.Fatalf("hari %d: token ditolak (%d)", d, c)
		}
		if d == 200 {
			in.none(t, acctRevoked, 100*time.Millisecond)
		}
		add(5 * day)
	}
}

// Token yang tidak dipakai PC mana pun habis 90 hari sejak masuk, juga bila ditanyakan tiap hari.
func TestTokenWithoutPCEnds(t *testing.T) {
	srv, st, add := tokHub(t, 2*time.Millisecond)
	tok, _ := st.register("a@contoh.id", "password-kuat")
	for d := 1; d <= 91; d++ {
		add(day)
		if c := me(t, srv, tok); (c == 200) != (d < 90) && d != 90 {
			t.Fatalf("hari %d: %d", d, c)
		}
	}
	regHost(t, srv, "111111111", tok).expect(t, acctRevoked) // mendaftar tidak menghidupkannya lagi
	if c := me(t, srv, tok); c != 401 {
		t.Fatalf("token habis hidup lagi: %d", c)
	}
}

// ID baru boleh didaftarkan siapa saja, jadi ID karangan yang memakai token curian tidak memperpanjangnya, baik dengan
// mendaftar berulang maupun dengan tetap tersambung. PC pemilik token itu tetap bisa, walau ID karangan itu ikut tercatat.
func TestStolenTokenEnds(t *testing.T) {
	for _, back := range []bool{false, true} {
		srv, st, add := tokHub(t, 2*time.Millisecond)
		tok, _ := st.register("a@contoh.id", "password-kuat")
		st.touchDevice("a@contoh.id", "111111111", "PC", tok, nil)
		for d := 0; d <= 80; d += 40 {
			regHost(t, srv, "987654321", tok)
			time.Sleep(20 * time.Millisecond) // renewLoop sempat memeriksa koneksi yang tetap terbuka ini
			if back {
				st.touchDevice("a@contoh.id", "111111111", "PC", tok, nil)
			}
			if c := me(t, srv, tok); c != 200 {
				t.Fatalf("hari %d: %d", d, c)
			}
			add(40 * day)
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
	admin := func(t *testing.T, srv *fakeHub, tok string) {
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
	for name, before := range map[string]func(t *testing.T, srv *fakeHub, st *accountStore, add func(time.Duration), tok string){
		"halaman admin": func(t *testing.T, srv *fakeHub, _ *accountStore, _ func(time.Duration), tok string) {
			admin(t, srv, tok)
		},
		"tidak pernah mendaftar": func(_ *testing.T, _ *fakeHub, _ *accountStore, add func(time.Duration), _ string) { add(tokenClaim) },
		"catatan hub lama": func(_ *testing.T, _ *fakeHub, st *accountStore, _ func(time.Duration), tok string) {
			st.mu.Lock()
			st.Tokens[tokenKey(tok)] = acctToken{Email: mail, Exp: st.Tokens[tokenKey(tok)].Exp}
			st.mu.Unlock()
		},
	} {
		t.Run(name, func(t *testing.T) {
			srv, st, add := tokHub(t, 2*time.Millisecond)
			pcTok, _ := st.register(mail, "password-kuat")
			pc := regHost(t, srv, real, pcTok)
			admin(t, srv, pcTok) // token yang sudah milik PC tetap miliknya
			st.mu.Lock()
			if x := st.Tokens[tokenKey(pcTok)]; x.PC != real {
				t.Errorf("token PC dipakai di halaman admin, pemiliknya kini %q", x.PC)
			}
			st.mu.Unlock()
			tok := login(st, mail)
			get := func(s *accountStore) acctToken { s.mu.Lock(); defer s.mu.Unlock(); return s.Tokens[tokenKey(tok)] }
			exp := get(st).Exp
			before(t, srv, st, add, tok)
			for d := 0; d < 80; d += 40 { // sisa 90, 50, lalu 10 hari
				regHost(t, srv, fake, tok)
				time.Sleep(20 * time.Millisecond) // renewLoop sempat memeriksa koneksi yang tetap terbuka ini
				if x := get(st); x.PC != "" || x.Exp != exp {
					t.Fatalf("hari %d: token diadopsi atau diperpanjang: %+v, semula habis %d", d, x, exp)
				}
				add(40 * day)
			}
			time.Sleep(20 * time.Millisecond)
			// hub dimulai ulang selagi ID karangan itu tercatat memakainya
			if again, err := openAccounts(st.path); err != nil || get(again).PC != "" || get(again).Exp != exp {
				t.Fatalf("sesudah hub dimulai ulang: %+v, %v", get(again), err)
			}
			// perangkat lain dihapus: token ini tidak dianggap dipegang sebuah PC
			other := login(st, mail)
			st.touchDevice(mail, "222222222", "PC", other, nil)
			st.mu.Lock()
			kept := st.Tokens[tokenKey(tok)]
			st.mu.Unlock()
			st.removeDevice(mail, "222222222", pcTok)
			if me(t, srv, tok) != 401 || me(t, srv, pcTok) != 200 {
				t.Fatal("token tak terpakai selamat dari penghapusan perangkat, atau PC sungguhan ikut keluar")
			}
			st.mu.Lock()
			st.Tokens[tokenKey(tok)] = kept // dikembalikan untuk melihat kapan ia habis
			st.mu.Unlock()
			add(11 * day)
			if me(t, srv, tok) != 401 {
				t.Fatal("token hidup melewati waktunya semula")
			}
			time.Sleep(20 * time.Millisecond)
			if me(t, srv, pcTok) != 200 {
				t.Fatal("PC sungguhan keluar dari akun")
			}
			pc.none(t, acctRevoked, 50*time.Millisecond)
		})
	}
}

// Aplikasi menyebut PC-nya saat masuk akun, daftar, dan membuat password baru, jadi token itu milik PC itu walau hub baru
// menerima pendaftarannya lama sesudahnya (mis. ditunda batas ID baru per alamat). ID lain tidak bisa mendahuluinya, dan ID
// yang tidak sah diabaikan.
func TestTokenNamesItsPC(t *testing.T) {
	const late, other = "222222222", "987654321"
	auth, _ := acctSecrets(acctMail, acctPwOld)
	next, _ := acctSecrets(acctMail, acctPwNew)
	for path, body := range map[string]map[string]string{
		"register": {"password": auth}, "login": {"password": auth}, "password": {"password": auth, "new": next}, "forgot": {"code": "123456", "new": next},
	} {
		t.Run(path, func(t *testing.T) {
			srv, st, add := tokHub(t, 2*time.Millisecond)
			mine := ""
			if path != "register" {
				mine, _ = st.register(acctMail, auth)
			}
			st.mu.Lock()
			st.Resets[acctMail] = acctReset{Hash: st.codeHash(acctMail, "123456"), Exp: st.now().Add(time.Minute).Unix()}
			st.mu.Unlock()
			body["email"], body["id"] = acctMail, late
			_, out := hubPost(t, srv.URL, path, mine, body)
			tok, _ := out["token"].(string)
			regHost(t, srv, other, tok)
			st.mu.Lock()
			if x := st.Tokens[tokenKey(tok)]; x.PC != late {
				t.Errorf("pemilik token %q", x.PC)
			}
			st.mu.Unlock()
			add(day)
			in := regHost(t, srv, late, tok)
			gone := login(st, acctMail)
			st.touchDevice(acctMail, "333333333", "PC", gone, nil)
			st.removeDevice(acctMail, "333333333", login(st, acctMail))
			for d := 0; d < 200; d += 40 {
				if c := me(t, srv, tok); c != 200 {
					t.Fatalf("hari %d: %d", d, c)
				}
				add(40 * day)
				regHost(t, srv, late, tok)
			}
			in.none(t, acctRevoked, 50*time.Millisecond)
		})
	}
	_, st, _ := tokHub(t, time.Hour)
	st.register(acctMail, auth)
	tok := login(st, acctMail)
	st.forPC(tok, "bukan-id")
	if x := st.Tokens[tokenKey(tok)]; x.PC != "" || x.Claim == 0 {
		t.Fatalf("ID tidak sah: %+v", x)
	}
}

// Berkas akun hari ini: PC yang tercatat memakai tokennya tetap masuk berbulan-bulan, baik dari hub yang belum mencatat
// pemilik maupun yang sudah ("pc"). Token yang tidak tercatat di PC mana pun (halaman /admin) tidak mendapat pemilik.
func TestTokensOfTodaysFileKeepTheirPC(t *testing.T) {
	const mail, id, id2 = "a@contoh.id", "111111111", "222222222"
	path := filepath.Join(t.TempDir(), "acc.json")
	exp := time.Now().Add(85 * day).Unix()
	os.WriteFile(path, []byte(fmt.Sprintf(`{"users":{},"tokens":{"%[1]s":{"email":"%[4]s","exp":%[5]d},
		"%[2]s":{"email":"%[4]s","exp":%[5]d,"pc":"%[7]s"},"%[3]s":{"email":"%[4]s","exp":%[5]d}},
		"devices":{"%[4]s":[{"id":"%[6]s","name":"PC","last":5,"tok":"%[1]s"},
		{"id":"%[7]s","name":"PC","last":5,"tok":"%[2]s","toks":["%[2]s"]}]}}`,
		tokenKey("lama"), tokenKey("baru"), tokenKey("admin"), mail, exp, id, id2)), 0o600)
	st, err := openAccounts(path)
	if err != nil {
		t.Fatal(err)
	}
	add := moveClock(st)
	for d := 0; d < 200; d += 40 {
		st.touchDevice(mail, id, "PC", "lama", nil)
		st.touchDevice(mail, id2, "PC", "baru", nil)
		st.touchDevice(mail, "987654321", "X", "admin", nil)
		if st.who("lama") != mail || st.who("baru") != mail || (st.who("admin") == mail) != (d <= 80) {
			t.Fatalf("hari %d: %+v", d, st.Tokens)
		}
		now := st.now
		if st, err = openAccounts(path); err != nil { // hub dimulai ulang tiap kali
			t.Fatal(err)
		}
		st.now = now
		add(40 * day)
	}
}

func TestManyLoginsSignNobodyOut(t *testing.T) {
	srv, st, add := tokHub(t, time.Hour)
	first, _ := st.register("a@contoh.id", "password-kuat") // = masuk ke-1
	toks := []string{first}
	pc := regHost(t, srv, "111111111", first)
	for n := 2; n <= 40; n++ {
		add(time.Minute)
		if n != 11 && n != 40 {
			toks = append(toks, login(st, "a@contoh.id"))
			continue
		}
		tok, _, e := st.login("a@contoh.id", "password-kuat")
		if e != nil {
			t.Fatal(e.msg)
		}
		toks = append(toks, tok)
		for i, x := range toks {
			if me(t, srv, x) != 200 {
				t.Fatalf("masuk ke-%d mengeluarkan masuk ke-%d", n, i+1)
			}
		}
	}
	pc.none(t, acctRevoked, 100*time.Millisecond)
}

// Di atas batas, yang dibuang lebih dulu token yang tidak dipakai PC mana pun, walau token PC lebih cepat habis.
func TestTokenLimitDropsUnusedFirst(t *testing.T) {
	const mail = "a@contoh.id"
	srv, st, add := tokHub(t, time.Hour)
	st.maxDevs = 2 * maxTokens                      // yang dites di sini tokennya, bukan jumlah PC-nya
	online, _ := st.register(mail, "password-kuat") // paling cepat habis, tapi PC-nya tersambung
	regHost(t, srv, "111111111", online)
	add(time.Minute)
	offline := login(st, mail)
	add(time.Minute)
	st.touchDevice(mail, "222222222", "PC", offline, nil)
	var unused []string
	for len(unused) < maxTokens-2 {
		add(time.Minute)
		unused = append(unused, login(st, mail))
	}
	alive := func(tok string) bool { return st.who(tok) != "" }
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
		st.touchDevice(mail, fmt.Sprintf("3%08d", i), "PC", x, nil)
	}
	add(time.Minute)
	st.touchDevice(mail, "333333333", "PC", login(st, mail), nil)
	if alive(unused[1]) || !alive(unused[2]) || !alive(online) || !alive(offline) {
		t.Fatalf("token ID karangan: %v %v, tersambung %v, offline %v", alive(unused[1]), alive(unused[2]), alive(online), alive(offline))
	}
	// semua token kini dipegang mesin: yang offline lebih dulu; yang tersambung dan yang baru dibuat tetap
	var held []string
	for i := range maxTokens - 3 {
		add(time.Minute)
		held = append(held, login(st, mail))
		st.touchDevice(mail, fmt.Sprintf("4%08d", i), "PC", held[i], nil)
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
	mine, _ := st.register(mail, "password-kuat")
	keep := regHost(t, srv, other, mine)
	toks := []string{login(st, mail), login(st, mail), login(st, mail)}
	var in inbox
	for _, x := range toks {
		in = regHost(t, srv, id, x)
	}
	second := regHost(t, srv, id2, toks[0]) // ID lain yang didaftarkan dengan token mesin itu
	add(40 * day)                           // sisa 50 hari: pendaftaran akan memperpanjang token yang masih berlaku
	code, out := hubPost(t, srv.URL, "devices", mine, map[string]string{"id": id})
	if code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	in.expect(t, acctRevoked)
	second.expect(t, acctRevoked)
	for i, x := range toks {
		if c := me(t, srv, x); c != 401 {
			t.Errorf("token ke-%d mesin yang dihapus masih berlaku: %d", i+1, c)
		}
		regHost(t, srv, id, x).expect(t, acctRevoked)
		if c := me(t, srv, x); c != 401 {
			t.Errorf("token ke-%d hidup lagi setelah mendaftar: %d", i+1, c)
		}
	}
	st.touchDevice(mail, id, "PC", toks[0], nil) // dicabut di antara pemeriksaan token dan pencatatan mesin
	if st.owns(mail, id) || !st.owns(mail, other) || me(t, srv, mine) != 200 {
		t.Error("mesin yang dihapus tercatat lagi, atau mesin lain ikut keluar")
	}
	keep.none(t, acctRevoked, 100*time.Millisecond)
}

// Cara lain mencabut token: pendaftaran sesudahnya tidak menghidupkannya, walau sudah waktunya diperpanjang.
func TestRevokedTokenStaysRevoked(t *testing.T) {
	const mail, pw = "a@contoh.id", "password-kuat"
	for name, revoke := range map[string]func(st *accountStore, tok string){
		"ganti password": func(st *accountStore, _ string) { st.setPassword(mail, "password-lebih-kuat") },
		"hapus akun":     func(st *accountStore, _ string) { st.deleteAccount(mail) },
		"keluar":         func(st *accountStore, tok string) { st.logout(tok) },
		"pindah akun": func(st *accountStore, tok string) {
			b, _ := st.register("b@contoh.id", pw)
			st.touchDevice(mail, "111111111", "PC", login(st, mail), nil)
			st.touchDevice("b@contoh.id", "111111111", "PC", b, nil)
		},
	} {
		t.Run(name, func(t *testing.T) {
			srv, st, add := tokHub(t, 2*time.Millisecond)
			tok, _ := st.register(mail, pw)
			regHost(t, srv, "111111111", tok)
			add(40 * day)
			revoke(st, tok)
			regHost(t, srv, "111111111", tok).expect(t, acctRevoked)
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
	exp := time.Now().Add(80 * day).Unix()
	old := fmt.Sprintf(`{"users":{"%s":{"email":"%s","salt":"00","hash":"00","iter":1,"created":1}},
		"tokens":{"%s":{"email":"%s","exp":%d},"%s":{"email":"%s","exp":%d}},
		"devices":{"%s":[{"id":"%s","name":"PC","last":5,"tok":"%s","macs":["aa:bb:cc:dd:ee:ff"]}]}}`,
		mail, mail, tokenKey("lama"), mail, exp, tokenKey("lain"), mail, exp, mail, id, tokenKey("lama"))
	os.WriteFile(path, []byte(old), 0o600)
	st, err := openAccounts(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.who("lama") != mail || st.who("lain") != mail || st.Tokens[tokenKey("lama")].Exp != exp {
		t.Fatalf("token lama: %+v", st.Tokens)
	}
	if d := st.devices(mail); len(d) != 1 || d[0].Last != 5 || len(d[0].Macs) != 1 || len(d[0].held()) != 1 {
		t.Fatalf("mesin lama: %+v", d)
	}
	baru := login(st, mail)
	st.touchDevice(mail, id, "PC", baru, nil)
	if st.Tokens[tokenKey("lama")].PC != id {
		t.Fatalf("pemilik token lama: %+v", st.Tokens)
	}
	b, _ := os.ReadFile(path)
	var f struct{ Devices map[string][]acctDev }
	if json.Unmarshal(b, &f); strings.Join(f.Devices[mail][0].Toks, " ") != tokenKey("lama")+" "+tokenKey(baru) {
		t.Fatalf("token dari data lama tidak ikut tercatat: %s", b)
	}
	// Hub lama hanya mencatat token terakhir tiap mesin: "lain" bisa jadi token lain mesin itu, jadi ikut dicabut. Token
	// peminta dan token mesin lain tetap.
	minta, sisa := login(st, mail), login(st, mail)
	st.touchDevice(mail, "222222222", "PC-LAIN", sisa, nil)
	st.removeDevice(mail, id, minta)
	if st.who("lama") != "" || st.who(baru) != "" || st.who("lain") != "" {
		t.Fatal("token mesin yang dihapus masih berlaku")
	}
	if st.who(minta) != mail || st.who(sisa) != mail {
		t.Fatal("peminta atau mesin lain ikut keluar")
	}
}

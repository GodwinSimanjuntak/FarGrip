package hub

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"fargrip/internal/common"
	"fargrip/internal/proto"
	"fargrip/internal/testkit"
	"fargrip/internal/wake"
)

// ---------------- hub ----------------

// BUG-10: perintah bangun hanya dikirim ke PC yang online di jaringan PC tujuan, dan jawabannya menyebut bila tidak ada.
func TestWakeRelaysByNetwork(t *testing.T) {
	h := newWolHub(t)
	const mail = "a@contoh.id"
	home, office := testHome(1), testHome(2)
	_, off := h.host(testkit.WolTarget, h.token(mail), testkit.WolKey, home, testkit.WolMacs, false)
	off()
	me := h.token(mail)
	mine, _ := h.host("111222333", me, testkit.WolKey, office, nil, false) // peminta, di luar rumah
	guard1, guardOff := h.host("200000001", h.token(mail), testkit.WolKey, home, nil, false)
	away, _ := h.host("200000002", h.token(mail), testkit.WolKey, office, nil, false)
	noRole, _ := h.host("200000003", h.token(mail), testkit.WolKey, home, nil, true)
	oldPC, oldOff := h.host("200000004", h.token(mail), "", "", nil, false)
	other, _ := h.host("200000005", h.token("b@contoh.id"), testkit.WolKey, home, nil, false)
	quiet := func(list ...inbox) {
		t.Helper()
		for _, in := range list {
			in.none(t, "wol", 60*time.Millisecond)
		}
	}

	// pemeriksaan tidak mengirim apa pun
	code, r := h.wake("GET", me, testkit.WolTarget, "")
	if code != 200 || r.Net != "same" || !slices.Equal(r.Relays, []string{"200000001"}) || r.Tag != testTag(1) {
		t.Fatalf("pemeriksaan: %d %+v", code, r)
	}
	quiet(guard1)
	// aplikasi versi lama hanya mengirim {id}: penjaga di rumah mendapat perintah yang lolos pemeriksaannya
	code, r = h.wake("POST", me, testkit.WolTarget, "")
	if code != 200 || r.Net != "same" || r.Relayed != 1 || !reflect.DeepEqual(r.Macs, testkit.WolMacs) {
		t.Fatalf("lewat penjaga di rumah: %d %+v", code, r)
	}
	m := guard1.expect(t, "wol")
	if why := new(wake.WolGate).Check(wake.WolConf{Token: "tok", Ring: wolRing, Home: home}, m, time.Now()); why != "" {
		t.Fatalf("penjaga menolak perintah dari hub: %s (%+v)", why, m)
	}
	quiet(mine, away, noRole, oldPC, other)
	// penjaga yang sama baru dipakai lagi setelah jedanya lewat, dan aplikasi diberi tahu
	if code, r = h.wake("POST", me, testkit.WolTarget, ""); code != 429 || !strings.Contains(r.Error, "Coba lagi") {
		t.Fatalf("dua kali beruntun: %d %+v", code, r)
	}
	// penjaga di rumah mati; masih ada PC versi lama yang jaringannya tidak diketahui
	guardOff()
	if code, r = h.wake("POST", me, testkit.WolTarget, ""); code != 200 || r.Net != "unknown" || len(r.Relays) != 0 || r.Relayed != 1 {
		t.Fatalf("hanya PC versi lama: %d %+v", code, r)
	}
	if m = oldPC.expect(t, "wol"); !reflect.DeepEqual(m.Macs, testkit.WolMacs) {
		t.Fatalf("PC versi lama: %+v", m)
	}
	quiet(mine, away, noRole, other)
	// tidak ada siapa pun di jaringan itu selain PC peminta sendiri: ia mengirim paketnya langsung, bukan sebagai penjaga
	oldOff()
	self := h.token(mail)
	selfPC, selfOff := h.host("200000006", self, testkit.WolKey, home, nil, false)
	if code, r = h.wake("POST", self, testkit.WolTarget, ""); code != 200 || r.Net != "none" || len(r.Relays) != 0 {
		t.Fatalf("PC peminta terhitung sebagai penjaga: %d %+v", code, r)
	}
	quiet(selfPC)
	selfOff()
	if code, r = h.wake("POST", me, testkit.WolTarget, ""); code != 200 || r.Net != "none" || r.Relayed != 0 || len(r.Relays) != 0 {
		t.Fatalf("tanpa penjaga: %d %+v", code, r)
	}
	quiet(mine, away, noRole, other)
	if code, _ = h.wake("GET", h.token("b@contoh.id"), testkit.WolTarget, ""); code != 404 {
		t.Fatalf("akun lain memeriksa PC ini: %d", code)
	}
}

// PC tujuan versi lama (tanpa tanda jaringan): seperti dulu semua PC akun yang online dicoba, dan jaringannya disebut
// tidak dikenal. Penjaga versi sekarang hanya dihitung bila perintahnya bertanda tangan.
func TestWakeUnknownNetwork(t *testing.T) {
	h := newWolHub(t)
	const mail = "a@contoh.id"
	_, off := h.host(testkit.WolTarget, h.token(mail), "", "", testkit.WolMacs, false)
	off()
	me := h.token(mail)
	newPC, _ := h.host("200000001", h.token(mail), testkit.WolKey, testHome(1), nil, false)
	oldPC, _ := h.host("200000002", h.token(mail), "", "", nil, false)

	if code, r := h.wake("POST", me, testkit.WolTarget, ""); code != 200 || r.Net != "unknown" || len(r.Relays) != 0 || r.Relayed != 1 {
		t.Fatalf("tanpa tanda tangan: %d %+v", code, r)
	}
	oldPC.expect(t, "wol")
	newPC.none(t, "wol", 60*time.Millisecond)
	h.rested()
	sig := wolRing[0].Sign(testkit.WolTarget, "", testkit.WolMacs, time.Now().Add(time.Minute))
	if code, r := h.wake("POST", me, testkit.WolTarget, sig); code != 200 || r.Net != "unknown" || r.Relayed != 2 {
		t.Fatalf("bertanda tangan pengirim: %d %+v", code, r)
	}
	oldPC.expect(t, "wol")
	m := newPC.expect(t, "wol")
	if why := new(wake.WolGate).Check(wake.WolConf{Token: "tok", Ring: wolRing, Home: testHome(1)}, m, time.Now()); why != "" {
		t.Fatalf("penjaga menolak perintah bertanda tangan pengirim: %s", why)
	}
}

// X-1bfe65153a: PC yang keluar dari akun tidak meninggalkan MAC dan tanda jaringannya di akun itu, juga bila pesan
// keluarnya tidak pernah sampai ke hub.
func TestLogoutForgetsWake(t *testing.T) {
	h := newWolHub(t)
	const mail = "a@contoh.id"
	empty := func(when string) {
		t.Helper()
		d := h.dev(mail, testkit.WolTarget)
		if d.ID == "" || len(d.Macs) != 0 || d.Net != "" || d.Sig != "" {
			t.Fatalf("%s: %+v", when, d)
		}
		b, _ := os.ReadFile(h.Accts.Path)
		if strings.Contains(string(b), testkit.WolMacs[0]) {
			t.Fatalf("%s: MAC masih ada di berkas akun", when)
		}
	}
	tok, keep := h.token(mail), h.token(mail)
	h.host("200000001", keep, testkit.WolKey, testHome(1), []string{"02:00:00:00:00:77"}, false)
	_, off := h.host(testkit.WolTarget, tok, testkit.WolKey, testHome(1), testkit.WolMacs, false)
	if d := h.dev(mail, testkit.WolTarget); !reflect.DeepEqual(d.Macs, testkit.WolMacs) || d.Net != testTag(1) || d.Sig == "" {
		t.Fatalf("sesudah mendaftar: %+v", d)
	}
	off()
	if d := h.dev(mail, testkit.WolTarget); d.Net != testTag(1) {
		t.Fatalf("tanda jaringan terakhir harus tetap ada saat PC mati: %+v", d)
	}
	hubPost(t, h.url, "logout", tok, nil)
	empty("sesudah keluar akun")
	if d := h.dev(mail, "200000001"); len(d.Macs) != 1 || d.Net == "" {
		t.Fatalf("PC lain ikut terhapus: %+v", d)
	}
	if code, _ := h.wake("POST", keep, testkit.WolTarget, ""); code != 404 {
		t.Fatalf("PC yang sudah keluar masih bisa dibangunkan: %d", code)
	}

	// hub tidak terjangkau saat keluar: PC itu lalu mendaftar tanpa akun
	_, off = h.host(testkit.WolTarget, h.token(mail), testkit.WolKey, testHome(1), testkit.WolMacs, false)
	off()
	h.host(testkit.WolTarget, "", "", "", nil, false)
	empty("mendaftar tanpa akun")

	// keluar akun selagi pendaftaran PC itu masih berjalan di hub
	for _, first := range []bool{true, false} {
		tok = h.token(mail)
		if first {
			h.Accts.Logout(tok)
		}
		h.Accts.TouchDevice(mail, testkit.WolTarget, "PC-444", tok, testkit.WolMacs)
		h.Accts.Logout(tok)
		h.Accts.setWake(mail, testkit.WolTarget, testTag(1), wolRing[0].Sign(testkit.WolTarget, testTag(1), testkit.WolMacs, time.Time{}), tok)
		empty("keluar selagi mendaftar")
	}

	// password akun berganti: tanda lama dibuat dengan kunci lama, jadi tidak pernah cocok lagi. MAC-nya tetap ada.
	if _, e := h.Accts.setPassword(mail, "password-kuat-baru"); e != nil {
		t.Fatal(e.Msg)
	}
	if d := h.dev(mail, "200000001"); len(d.Macs) != 1 || d.Net != "" || d.Sig != "" {
		t.Fatalf("sesudah password baru: %+v", d)
	}
}

// ---------------- aplikasi ----------------

// Aplikasi memeriksa dulu tanpa mengirim, dan melaporkan apa yang terjadi. MAC yang tidak ditandatangani PC tujuan
// hanya dipakai bila MAC itulah yang disetujui pengguna.
func TestWakeAppAgainstHub(t *testing.T) {
	h := newWolHub(t)
	const mail = "a@contoh.id"
	home := testHome(1)
	_, off := h.host(testkit.WolTarget, h.token(mail), testkit.WolKey, home, testkit.WolMacs, false)
	off()
	guardPC, _ := h.host("200000001", h.token(mail), testkit.WolKey, home, nil, false)
	sent := &testkit.WolSent{}
	app := wake.WakeApp{Hub: func() (string, string) { return h.url, "" }, Conf: wake.WolConf{Token: h.token(mail), Ring: wolRing, Home: testHome(2)}, Send: sent.Send}
	rep := func(in wake.WakeIn) wake.WakeRep {
		t.Helper()
		code, out := app.Serve(in)
		r, ok := out.(wake.WakeRep)
		if code != 200 || !ok {
			t.Fatalf("%+v: %d %v", in, code, out)
		}
		return r
	}
	if r := rep(wake.WakeIn{ID: testkit.WolTarget, Check: true}); r.Net != "same" || r.Here || len(r.Macs) != 0 || !slices.Equal(r.Relays, []string{"200000001"}) {
		t.Fatalf("pemeriksaan: %+v", r)
	}
	guardPC.none(t, "wol", 60*time.Millisecond)
	if len(sent.Macs) != 0 {
		t.Fatal("pemeriksaan ikut mengirim paket")
	}
	if r := rep(wake.WakeIn{ID: testkit.WolTarget}); r.Net != "same" || r.Relayed != 1 || r.Local != len(testkit.WolMacs) {
		t.Fatalf("kirim: %+v", r)
	}
	// tanda tangan PC tujuan cocok, jadi tidak ada yang ditanyakan; PC ini tetap ikut menandatangani
	if m := guardPC.expect(t, "wol"); wolRing.Verify(m.ID, m.Net, m.Macs, m.By, time.Now()) != "" {
		t.Fatalf("aplikasi tidak menandatangani yang dikirimnya: %+v", m)
	}
	// PC ini sendiri satu jaringan: penjaganya baru saja dipakai (429), tapi paket langsungnya sudah terkirim
	app.Conf.Home = home
	if r := rep(wake.WakeIn{ID: testkit.WolTarget}); !r.Here || r.Relayed != 0 || r.Local == 0 {
		t.Fatalf("satu jaringan: %+v", r)
	}

	// hub mengarang MAC: aplikasi tidak mengirim apa pun sebelum pengguna menyetujui MAC itu
	h.rested()
	fake := []string{"02:00:00:00:00:99"}
	h.Accts.Mu.Lock()
	h.Accts.Devs[mail][0].Macs = fake
	h.Accts.Mu.Unlock()
	n := len(sent.Macs)
	if r := rep(wake.WakeIn{ID: testkit.WolTarget, Check: true}); !reflect.DeepEqual(r.Macs, fake) {
		t.Fatalf("MAC tanpa tanda tangan tidak dilaporkan: %+v", r)
	}
	if code, _ := app.Serve(wake.WakeIn{ID: testkit.WolTarget}); code != 409 || len(sent.Macs) != n {
		t.Fatalf("MAC karangan dikirim tanpa persetujuan: %d %v", code, sent.Macs)
	}
	guardPC.none(t, "wol", 60*time.Millisecond)
	if r := rep(wake.WakeIn{ID: testkit.WolTarget, Macs: fake}); r.Relayed != 1 {
		t.Fatalf("sesudah disetujui: %+v", r)
	}
	if why := new(wake.WolGate).Check(wake.WolConf{Token: "tok", Ring: wolRing, Home: home}, guardPC.expect(t, "wol"), time.Now()); why != "" {
		t.Fatalf("penjaga menolak perintah yang disetujui: %s", why)
	}

	if code, _ := (wake.WakeApp{Hub: app.Hub, Send: sent.Send}).Serve(wake.WakeIn{ID: testkit.WolTarget}); code != 401 {
		t.Fatalf("tanpa akun: %d", code)
	}
	if code, out := app.Serve(wake.WakeIn{ID: "200000001", Check: true}); code != 404 || !strings.Contains(out.(map[string]string)["error"], "belum mengizinkan") {
		t.Fatalf("PC tanpa izin: %d %v", code, out)
	}
}

// Hub yang jahat menyelipkan MAC karangannya ke tanda jaringan, supaya tanda tangan untuk MAC yang disetujui pengguna
// juga cocok dengan daftar MAC lain. Aplikasi menolak menandatanganinya, dan penjaga menolak perintahnya.
func TestWakeSignatureCannotBeReread(t *testing.T) {
	const realMac, fake = "02:00:00:00:00:01", "02:00:00:00:00:98,02:00:00:00:00:99"
	tag, sig := "\n"+fake+",", ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			var in acctIn
			json.NewDecoder(r.Body).Decode(&in)
			sig = in.Sig
		}
		common.WriteJSON(w, wake.WakeHub{Net: "aneh\n", Macs: []string{realMac}, Tag: tag})
	}))
	defer srv.Close()
	sent := &testkit.WolSent{}
	app := wake.WakeApp{Hub: func() (string, string) { return srv.URL, "" }, Conf: wake.WolConf{Token: "tok", Ring: wolRing, Home: testHome(1)}, Send: sent.Send}
	for _, in := range []wake.WakeIn{{ID: testkit.WolTarget, Check: true}, {ID: testkit.WolTarget, Macs: []string{realMac}}} {
		if code, out := app.Serve(in); code != 502 {
			t.Errorf("tanda jaringan karangan diterima: %d %+v", code, out)
		}
	}
	if sig != "" || len(sent.Macs) != 0 {
		t.Error("aplikasi menandatangani atau mengirim")
	}
	// tanda tangan yang sempat dibuat aplikasi tanpa pemeriksaan itu tetap tidak berguna di penjaga
	sig = wolRing[0].Sign(testkit.WolTarget, tag, []string{realMac}, time.Now().Add(time.Minute))
	m := proto.Msg{T: "wol", ID: testkit.WolTarget, Macs: append(strings.Split(fake, ","), "\n"+realMac), Sig: sig}
	if why := wolRing.Verify(m.ID, m.Net, m.Macs, m.Sig, time.Now()); why == "" {
		t.Fatal("tanda tangan bisa dibaca ulang sebagai daftar MAC lain")
	}
	if why := new(wake.WolGate).Check(wake.WolConf{Token: "tok", Ring: wolRing}, m, time.Now()); why == "" {
		t.Error("penjaga menerima MAC karangan hub")
	}
	// nilai net yang tidak dikenal tidak diteruskan ke halaman dan log
	tag = ""
	if code, out := app.Serve(wake.WakeIn{ID: testkit.WolTarget, Check: true}); code != 200 || out.(wake.WakeRep).Net != "unknown" {
		t.Errorf("net yang tidak dikenal: %d %+v", code, out)
	}
}

// BUG-55: ganti password mengeluarkan semua PC lain dari akun. Yang sedang menyala lalu mendaftar tanpa akun, dan tetap bisa
// dinyalakan dari jauh, sama seperti yang waktu itu mati. Yang keluar sendiri, dikeluarkan, atau akunnya dihapus tidak.
func TestPasswordChangeKeepsWake(t *testing.T) {
	const mail, on, off = "a@contoh.id", "200000001", "200000002"
	h := newWolHub(t)
	for _, id := range []string{on, off} {
		_, stop := h.host(id, h.token(mail), testkit.WolKey, testHome(1), testkit.WolMacs, false)
		stop()
	}
	tok, e := h.Accts.setPassword(mail, "password-kuat-baru")
	if e != nil {
		t.Fatal(e.Msg)
	}
	_, stop := h.host(on, "", "", "", nil, false) // akunnya dicabut selagi menyala: mendaftar lagi tanpa akun
	stop()
	guard, _ := h.host("200000003", tok, testkit.WolKey, testHome(1), nil, false) // yang sudah masuk akun lagi
	me := h.token(mail)
	for _, id := range []string{on, off} {
		h.rested()
		sig := wolRing[0].Sign(id, "", testkit.WolMacs, time.Now().Add(time.Minute)) // tanda tangan PC itu sendiri sudah tidak berlaku
		if code, r := h.wake("POST", me, id, sig); code != 200 || !slices.Equal(r.Relays, []string{"200000003"}) || !reflect.DeepEqual(r.Macs, testkit.WolMacs) {
			t.Fatalf("%s sesudah ganti password: %d %+v", id, code, r)
		}
		if m := guard.expect(t, "wol"); new(wake.WolGate).Check(wake.WolConf{Token: "tok", Ring: wolRing, Home: testHome(1)}, m, time.Now()) != "" {
			t.Fatalf("penjaga menolak: %+v", m)
		}
	}
	// ganti password selagi pendaftarannya masih berjalan
	h.Accts.TouchDevice(mail, on, "PC", me, testkit.WolMacs)
	if _, e = h.Accts.setPassword(mail, "password-kuat-lain"); e != nil {
		t.Fatal(e.Msg)
	}
	h.Accts.setWake(mail, on, testTag(1), "", me)
	if d := h.dev(mail, on); len(d.Macs) == 0 {
		t.Fatal("alamatnya hilang bila password diganti selagi PC itu mendaftar")
	}
	// masuk akun lagi, lalu keluar sendiri di sana
	_, stop = h.host(on, h.token(mail), testkit.WolKey, testHome(1), testkit.WolMacs, false)
	stop()
	_, stop = h.host(on, "", "", "", nil, false)
	stop()
	if d := h.dev(mail, on); len(d.Macs) != 0 {
		t.Fatalf("PC yang keluar sendiri meninggalkan alamatnya: %+v", d)
	}
	// password diganti di tempat lain selagi PC itu tidak tersambung, lalu orang di sana menekan Keluar: pesan keluarnya baru sampai
	// sesudah tokennya tidak ada. PC lain, dan PC yang sudah masuk lagi, tidak ikut.
	gone, again, live := h.token(mail), h.token(mail), h.token(mail)
	for id, x := range map[string]string{on: gone, "200000004": again, "200000005": live} {
		_, stop = h.host(id, x, testkit.WolKey, testHome(1), testkit.WolMacs, false)
		stop()
	}
	if tok, e = h.Accts.setPassword(mail, "password-kuat-ketiga"); e != nil {
		t.Fatal(e.Msg)
	}
	_, stop = h.host("200000004", tok, testkit.WolKey, testHome(1), testkit.WolMacs, false)
	stop()
	for _, x := range []string{gone, again} {
		if !proto.NewLeft(h.url, x, time.Now().Unix()).Send() {
			t.Fatal("pesan keluar tidak diterima")
		}
	}
	h.Accts.Logout(live) // tersambung lagi, dan Keluar ditekan sebelum aplikasinya tahu tokennya sudah berakhir
	_, stop = h.host(on, "", "", "", nil, false)
	stop()
	for _, id := range []string{on, "200000005"} {
		if d := h.dev(mail, id); len(d.Macs) != 0 || d.Ended {
			t.Fatalf("%s keluar sesudah password diganti dan meninggalkan alamatnya: %+v", id, d)
		}
	}
	if a, b := h.dev(mail, off), h.dev(mail, "200000004"); len(a.Macs) == 0 || len(b.Macs) == 0 {
		t.Fatalf("alamat PC lain ikut hilang: %+v %+v", a, b)
	}
	// pindah akun
	_, stop = h.host(off, h.token("b@contoh.id"), testkit.WolKey, testHome(1), nil, false)
	stop()
	if d := h.dev(mail, off); d.ID != "" {
		t.Fatalf("PC yang pindah akun: %+v", d)
	}
}

// BUG-69: router diganti selagi PC tujuan mati, jadi tanda jaringannya tidak cocok lagi dengan penjaga mana pun. Hub menyebut
// penjaga akun itu yang dulu satu jaringan, dan aplikasi mengirim lewat sana hanya bila diminta.
func TestWakeAfterRouterReplaced(t *testing.T) {
	const mail, pi = "a@contoh.id", "penjaga"
	h := newBangunHub(t)
	home, after, office := testHome(1), testHome(9), testHome(2)
	tok := h.token(mail)
	h.host("200000001", h.token(mail), testkit.WolKey, home, nil, false) // penjaga di rumah, sudah menyala sebelum PC tujuan
	_, off := h.host(testkit.WolTarget, h.token(mail), testkit.WolKey, home, testkit.WolMacs, false)
	off()
	cred := h.guardCred(tok, pi, "") // penjaga yang bukan PC, dipasang selagi PC tujuan mati
	conf := wake.WolConf{Ring: wolRing, Home: home}
	h.dial(wake.GuardRegister(cred, conf)).expect(t, "registered")
	h.host("200000002", h.token(mail), testkit.WolKey, office, nil, false)        // tidak pernah di rumah
	h.host("200000003", h.token("b@contoh.id"), testkit.WolKey, home, nil, false) // akun lain di rumah yang sama
	sent := &testkit.WolSent{}
	app := wake.WakeApp{Hub: func() (string, string) { return h.url, "" }, Conf: wake.WolConf{Token: tok, Ring: wolRing, Home: office}, Send: sent.Send}
	ask := func(in wake.WakeIn) wake.WakeRep {
		t.Helper()
		in.ID = testkit.WolTarget
		code, out := app.Serve(in)
		if code != 200 {
			t.Fatalf("%+v: %d %v", in, code, out)
		}
		return out.(wake.WakeRep)
	}
	if r := ask(wake.WakeIn{Check: true}); r.Net != "same" || len(r.Guess) != 0 {
		t.Fatalf("sebelum routernya diganti: %+v", r)
	}
	if code, _ := app.Serve(wake.WakeIn{ID: testkit.WolTarget, Guess: true}); code != 409 {
		t.Fatalf("dugaan yang tidak ada: %d", code)
	}

	pc, _ := h.host("200000001", h.token(mail), testkit.WolKey, after, nil, false) // jaringannya sekarang bertanda lain
	conf.Home = after
	box := h.dial(wake.GuardRegister(cred, conf))
	id := box.expect(t, "registered").ID
	r := ask(wake.WakeIn{Check: true})
	if slices.Sort(r.Guess); r.Net != "none" || len(r.Relays) != 0 || len(r.Macs) != 0 || !slices.Equal(r.Guess, slices.Sorted(slices.Values([]string{"200000001", id}))) || !slices.Equal(r.Guards, []proto.RelayName{{ID: id, Name: pi}}) {
		t.Fatalf("sesudah routernya diganti: %+v", r)
	}
	if r = ask(wake.WakeIn{}); r.Net != "none" || r.Relayed != 0 {
		t.Fatalf("tanpa diminta: %+v", r)
	}
	pc.none(t, "wol", 60*time.Millisecond)
	if r = ask(wake.WakeIn{Guess: true}); len(r.Relays) != 2 || len(r.Guess) != 0 {
		t.Fatalf("lewat dugaan: %+v", r)
	}
	for name, in := range map[string]inbox{"PC": pc, "penjaga": box} {
		m := in.expect(t, "wol")
		if why := new(wake.WolGate).Check(wake.WolConf{Token: "tok", Ring: wolRing, Home: after}, m, time.Now()); why != "" || !reflect.DeepEqual(m.Macs, testkit.WolMacs) {
			t.Fatalf("%s menolak perintahnya: %s (%+v)", name, why, m)
		}
	}
	// ada PC lain yang jaringannya tidak bisa dibandingkan: keduanya dicoba, dan yang dulu satu jaringan tetap disebut sendiri
	h.rested()
	h.Mu.Lock()
	h.guards[id].WokeAt = time.Time{}
	h.Mu.Unlock()
	blind, blindOff := h.host("200000004", h.token(mail), testkit.WolKey, "", nil, false)
	r = ask(wake.WakeIn{Check: true})
	if slices.Sort(r.Guess); r.Net != "unknown" || !slices.Equal(r.Relays, []string{"200000004"}) || !slices.Equal(r.Guess, slices.Sorted(slices.Values([]string{"200000001", id}))) {
		t.Fatalf("dengan PC yang jaringannya tidak dikenal: %+v", r)
	}
	if r = ask(wake.WakeIn{Guess: true}); len(r.Relays) != 3 {
		t.Fatalf("lewat dugaan dan yang tidak dikenal: %+v", r)
	}
	for name, x := range map[string]struct {
		in   inbox
		home string
	}{"PC": {pc, after}, "penjaga": {box, after}, "tidak dikenal": {blind, ""}} {
		if why := new(wake.WolGate).Check(wake.WolConf{Token: "tok", Ring: wolRing, Home: x.home}, x.in.expect(t, "wol"), time.Now()); why != "" {
			t.Fatalf("%s menolak perintahnya: %s", name, why)
		}
	}
	blindOff()
	// tanpa kunci bangun, PC ini tidak bisa menandatangani, jadi tidak menawarkannya
	bare := app
	bare.Conf.Ring = nil
	if _, out := bare.Serve(wake.WakeIn{ID: testkit.WolTarget, Check: true}); len(out.(wake.WakeRep).Guess) != 0 {
		t.Fatalf("tanpa kunci: %+v", out)
	}
	if code, _ := h.wake("POST", h.token("b@contoh.id"), testkit.WolTarget, ""); code != 404 {
		t.Fatalf("akun lain: %d", code)
	}
	// PC tujuan menyala sekali di jaringan yang baru: tidak ada lagi yang ditebak
	_, off = h.host(testkit.WolTarget, h.token(mail), testkit.WolKey, after, testkit.WolMacs, false)
	off()
	if r = ask(wake.WakeIn{Check: true}); r.Net != "same" || len(r.Guess) != 0 {
		t.Fatalf("sesudah PC itu menyala lagi: %+v", r)
	}
}

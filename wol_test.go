package main

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const wolTarget = "444555666"

var (
	wolKey      = strings.Repeat("ab", 32) // kunci bangun uji
	wolRing     = openRing(wolKey)
	wolKeyAlien = strings.Repeat("cd", 32)
	wolAlien    = openRing(wolKeyAlien)
)

var wolMacs = []string{"02:00:00:00:00:01", "02:00:00:00:00:02"}

func testNet(ip, gw string, bits int) homeNet {
	return homeNet{wired: true, ip: net.ParseIP(ip), gw: net.ParseIP(gw), bits: bits}
}

// testHome = jaringan di belakang router tiruan; testTag = tandanya dengan kunci uji.
func testHome(gwLast byte) string {
	return homeID(testNet("192.0.2.10", "192.0.2.1", 24), net.HardwareAddr{2, 0, 0, 0, 1, gwLast})
}

func testTag(gwLast byte) string { return wolRing[0].tag(testHome(gwLast)) }

// Tanda jaringan: sama untuk semua PC akun itu di belakang router yang sama, beda untuk router, subnet, atau akun lain,
// dan tidak memuat MAC router maupun alamatnya.
func TestNetTag(t *testing.T) {
	gw := net.HardwareAddr{2, 0, 0, 0, 1, 1}
	base := wolRing[0].tag(homeID(testNet("192.0.2.10", "192.0.2.1", 24), gw))
	if !netTagRe.MatchString(base) || strings.HasSuffix(base, ".") {
		t.Fatalf("bentuk tanda: %q", base)
	}
	if got := wolRing[0].tag(homeID(testNet("192.0.2.77", "192.0.2.1", 24), gw)); got != base {
		t.Fatal("PC lain di jaringan yang sama mendapat tanda lain")
	}
	for name, got := range map[string]string{
		"router lain": wolRing[0].tag(homeID(testNet("192.0.2.10", "192.0.2.1", 24), net.HardwareAddr{2, 0, 0, 0, 1, 2})),
		"subnet lain": wolRing[0].tag(homeID(testNet("192.0.2.10", "192.0.2.1", 25), gw)),
		"kunci lain":  wolAlien[0].tag(homeID(testNet("192.0.2.10", "192.0.2.1", 24), gw)),
	} {
		if got == base || strings.HasSuffix(got, ".") {
			t.Errorf("%s: tanda %q sama atau kosong", name, got)
		}
	}
	for name, got := range map[string]string{
		"router tidak menjawab":  homeID(testNet("192.0.2.10", "192.0.2.1", 24), nil),
		"gateway di luar subnet": homeID(testNet("192.0.2.10", "198.51.100.1", 24), gw),
	} {
		if got != "" || wolRing[0].tag(got) != wolRing[0].kid+"." {
			t.Errorf("%s: %q, harusnya kosong", name, got)
		}
	}
}

func TestPickHomeNet(t *testing.T) {
	mk := func(last string, wired, virtual bool, metric uint32) homeNet {
		n := testNet("192.0.2."+last, "192.0.2.1", 24)
		n.wired, n.virtual, n.metric = wired, virtual, metric
		return n
	}
	noGw := homeNet{wired: true, ip: net.ParseIP("198.51.100.2"), gw: net.ParseIP("::1"), bits: 24}
	got, ok := pickHomeNet([]homeNet{noGw, mk("9", true, true, 1), mk("20", false, false, 5), mk("31", true, false, 50), mk("30", true, false, 25)})
	if !ok || got.ip.String() != "192.0.2.30" {
		t.Fatalf("harusnya kartu kabel fisik dengan metrik terkecil: %+v", got)
	}
	if got, ok = pickHomeNet([]homeNet{mk("9", true, true, 1), noGw}); !ok || !got.virtual {
		t.Fatalf("hanya kartu virtual yang memegang alamat: %+v %v", got, ok)
	}
	if _, ok = pickHomeNet([]homeNet{noGw}); ok {
		t.Fatal("tanpa gateway IPv4 tidak ada jaringan rumah")
	}
}

// Penjaga hanya menjalankan perintah bangun bila masuk akun, perannya menyala, MAC-nya paling banyak 4, dan tanda
// tangannya dibuat dengan kunci akun untuk PC, jaringan, dan MAC itu (KAM-44).
func TestWolGateConditions(t *testing.T) {
	now := time.Now()
	tag := testTag(1)
	conf := wolConf{Token: "tok", Ring: wolRing, Home: testHome(1)}
	signed := func(tag string, macs []string, exp time.Time) Msg {
		return Msg{T: "wol", ID: wolTarget, Macs: macs, Net: tag, Sig: wolRing[0].sign(wolTarget, tag, macs, exp)}
	}
	good := signed(tag, wolMacs, time.Time{})
	five := []string{"02:00:00:00:00:01", "02:00:00:00:00:02", "02:00:00:00:00:03", "02:00:00:00:00:04", "02:00:00:00:00:05"}
	edit := func(m Msg, f func(*Msg)) Msg { f(&m); return m }
	with := func(f func(*wolConf)) wolConf { c := conf; f(&c); return c }
	for _, c := range []struct {
		name string
		conf wolConf
		m    Msg
		ok   bool
	}{
		{"sah", conf, good, true},
		{"sah, 4 MAC", conf, signed(tag, five[:4], time.Time{}), true},
		{"sah, tanda tangan pengirim yang masih berlaku", conf, signed("", wolMacs, now.Add(time.Minute)), true},
		{"jaringan penjaga tidak dikenal", with(func(c *wolConf) { c.Home = "" }), good, true},
		{"tidak masuk akun", with(func(c *wolConf) { c.Token = "" }), good, false},
		{"peran penjaga mati", with(func(c *wolConf) { c.Off = true }), good, false},
		{"tanpa kunci bangun", with(func(c *wolConf) { c.Ring = nil }), good, false},
		{"kunci lain", with(func(c *wolConf) { c.Ring = wolAlien }), good, false},
		{"kunci PC tujuan belum dikenal, tanda tangan pengirim dikenal", with(func(c *wolConf) { c.Ring = wolAlien }), edit(good, func(m *Msg) { m.By = wolAlien[0].sign(wolTarget, tag, wolMacs, now.Add(time.Minute)) }), true},
		{"tanda tangan pengirim untuk MAC lain", with(func(c *wolConf) { c.Ring = wolAlien }), edit(good, func(m *Msg) {
			m.By = wolAlien[0].sign(wolTarget, tag, []string{"02:00:00:00:00:99"}, now.Add(time.Minute))
		}), false},
		{"jaringan lain", with(func(c *wolConf) { c.Home = testHome(2) }), good, false},
		{"hub lama: tanpa tanda tangan", conf, Msg{T: "wol", Macs: wolMacs}, false},
		{"MAC karangan hub", conf, edit(good, func(m *Msg) { m.Macs = []string{"02:00:00:00:00:99"} }), false},
		{"MAC tambahan", conf, edit(good, func(m *Msg) { m.Macs = append(slices.Clone(m.Macs), "02:00:00:00:00:99") }), false},
		{"PC lain", conf, edit(good, func(m *Msg) { m.ID = "777888999" }), false},
		{"tanda jaringan dilepas", conf, edit(good, func(m *Msg) { m.Net = "" }), false},
		{"MAC dengan baris baru", conf, signed(tag, []string{"\n02:00:00:00:00:01"}, time.Time{}), false},
		{"5 MAC", conf, signed(tag, five, time.Time{}), false},
		{"tanpa MAC", conf, signed(tag, nil, time.Time{}), false},
		{"tanda tangan pengirim kedaluwarsa", conf, signed(tag, wolMacs, now.Add(-time.Minute)), false},
		{"kedaluwarsa dijadikan selamanya", conf, edit(signed(tag, wolMacs, now.Add(-time.Minute)), func(m *Msg) { p := strings.Split(m.Sig, "."); p[1] = "0"; m.Sig = strings.Join(p, ".") }), false},
	} {
		if why := new(wolGate).check(c.conf, c.m, now); (why == "") != c.ok {
			t.Errorf("%s: %q, harusnya boleh = %v", c.name, why, c.ok)
		}
	}
}

// Satu perintah per 10 detik, dan tidak pernah dua pengirim sekaligus walau yang pertama lama.
func TestWolGateRateAndOneSender(t *testing.T) {
	conf := wolConf{Token: "tok", Ring: wolRing}
	m := Msg{T: "wol", ID: wolTarget, Macs: wolMacs, Sig: wolRing[0].sign(wolTarget, "", wolMacs, time.Time{})}
	bad := m
	bad.Sig = ""
	g, now := &wolGate{}, time.Now()
	started, finish := make(chan []string, 9), make(chan bool)
	send := func(macs []string) int { started <- macs; <-finish; return 1 }
	try := func(m Msg, after time.Duration) bool { return g.handle(conf, m, now.Add(after), send, func(string) {}) }

	if try(bad, 0) || !try(m, 0) { // yang ditolak tidak memakan jatah
		t.Fatal("perintah pertama yang sah harus jalan")
	}
	if got := <-started; !reflect.DeepEqual(got, wolMacs) {
		t.Fatalf("MAC yang dikirimi: %v", got)
	}
	if try(m, time.Minute) {
		t.Fatal("pengirim kedua jalan selagi yang pertama belum selesai")
	}
	finish <- true
	for i := 0; ; i++ { // tunggu pengirim pertama melepas tempatnya
		g.mu.Lock()
		busy := g.busy
		g.mu.Unlock()
		if !busy {
			break
		}
		if i > 300 {
			t.Fatal("pengirim pertama tidak pernah selesai")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if try(m, 9*time.Second) {
		t.Fatal("perintah kedua sebelum 10 detik harus ditolak")
	}
	if !try(m, 10*time.Second) {
		t.Fatal("perintah setelah 10 detik harus jalan")
	}
	<-started
	finish <- true
	if len(started) != 0 {
		t.Fatal("ada pengirim lebih")
	}
}

// Yang dikabarkan penjaga ke hub: "same" hanya bila jaringannya pasti sama, "no" bila tidak satu paket pun keluar.
func TestWolGateAnswers(t *testing.T) {
	m := Msg{T: "wol", ID: wolTarget, Macs: wolMacs, Net: testTag(1), Sig: wolRing[0].sign(wolTarget, testTag(1), wolMacs, time.Time{})}
	for name, x := range map[string]struct {
		ring wakeRing
		home string
		n    int
		want string
	}{
		"jaringan yang sama":           {wolRing, testHome(1), 2, "same"},
		"jaringan tidak dikenal":       {wolRing, "", 2, "sent"},
		"tidak ada paket yang keluar":  {wolRing, testHome(1), 0, "no"},
		"ditolak: jaringan lain":       {wolRing, testHome(2), 2, "no"},
		"ditolak: kunci belum dikenal": {wolAlien, testHome(1), 2, "no"},
	} {
		got := make(chan string, 1)
		new(wolGate).handle(wolConf{Token: "tok", Ring: x.ring, Home: x.home}, m, time.Now(), func([]string) int { return x.n }, func(s string) { got <- s })
		if s := <-got; s != x.want {
			t.Errorf("%s: %q, mau %q", name, s, x.want)
		}
	}
}

// ---------------- hub ----------------

type wolHub struct {
	*Hub
	t   *testing.T
	url string
}

func newWolHub(t *testing.T) *wolHub {
	t.Helper()
	dir, err := os.MkdirTemp("", "bd-wol") // hub masih menulis berkas akun saat koneksi uji ditutup di akhir tes
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { time.Sleep(50 * time.Millisecond); os.RemoveAll(dir) })
	hub := NewHub(nil)
	if err := hub.EnableAccounts(filepath.Join(dir, "acc.json"), nil); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(hub.Handler())
	t.Cleanup(srv.Close)
	return &wolHub{hub, t, srv.URL}
}

func (h *wolHub) token(email string) string {
	h.accts.mu.Lock()
	defer h.accts.mu.Unlock()
	if h.accts.Users[email] == nil {
		h.accts.Users[email] = &acctUser{Email: email}
	}
	return h.accts.issue(email)
}

// host mendaftarkan PC versi sekarang (key terisi) atau versi 15–21 Desember (key kosong: tanpa field baru).
func (h *wolHub) host(id, tok, key, home string, macs []string, relayOff bool) (inbox, func()) {
	h.t.Helper()
	m := Msg{T: "register", ID: id, Key: strings.Repeat("k", 20) + id, Name: "PC-" + id[:3], Token: tok, Macs: macs}
	if key != "" {
		wolRegister(&m, wolConf{Ring: openRing(key), Home: home, Off: relayOff}, macs)
	}
	c := hubDial(h.t, "ws"+strings.TrimPrefix(h.url, "http")+"/ws/host")
	if err := c.WriteJSON(m); err != nil {
		h.t.Fatal(err)
	}
	raw, in := hubInbox(c), make(inbox, 32)
	go func() { // penjaga versi sekarang memastikan perintah bangun
		defer close(in)
		for m := range raw {
			if m.T == "wol" && key != "" {
				c.WriteJSON(Msg{T: "wol", SID: m.SID, Reason: "sent"})
			}
			in <- m
		}
	}()
	in.expect(h.t, "registered")
	return in, func() {
		h.t.Helper()
		c.Close()
		for i := 0; ; i++ {
			h.mu.Lock()
			gone := h.hosts[id] == nil
			h.mu.Unlock()
			if gone {
				return
			}
			if i > 300 {
				h.t.Fatal("host tidak pernah offline di hub")
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}

func (h *wolHub) wake(method, tok, id, sig string) (int, wakeHub) {
	h.t.Helper()
	var out wakeHub
	path, body := "wake?id="+id, any(nil)
	if method == http.MethodPost {
		path, body = "wake", map[string]string{"id": id}
		if sig != "" {
			body = map[string]string{"id": id, "sig": sig}
		}
	}
	code, err := acctDo(method, h.url, path, body, tok, &out)
	if err != nil {
		h.t.Fatal(err)
	}
	slices.Sort(out.Relays)
	return code, out
}

// rested: jeda antarperintah per penjaga dianggap sudah lewat.
func (h *wolHub) rested() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, hh := range h.hosts {
		hh.wokeAt = time.Time{}
	}
}

func (h *wolHub) dev(email, id string) acctDev {
	for _, d := range h.accts.devices(email) {
		if d.ID == id {
			return d
		}
	}
	return acctDev{}
}

// BUG-10: perintah bangun hanya dikirim ke PC yang online di jaringan PC tujuan, dan jawabannya menyebut bila tidak ada.
func TestWakeRelaysByNetwork(t *testing.T) {
	h := newWolHub(t)
	const mail = "a@contoh.id"
	home, office := testHome(1), testHome(2)
	_, off := h.host(wolTarget, h.token(mail), wolKey, home, wolMacs, false)
	off()
	me := h.token(mail)
	mine, _ := h.host("111222333", me, wolKey, office, nil, false) // peminta, di luar rumah
	guard1, guardOff := h.host("200000001", h.token(mail), wolKey, home, nil, false)
	away, _ := h.host("200000002", h.token(mail), wolKey, office, nil, false)
	noRole, _ := h.host("200000003", h.token(mail), wolKey, home, nil, true)
	oldPC, oldOff := h.host("200000004", h.token(mail), "", "", nil, false)
	other, _ := h.host("200000005", h.token("b@contoh.id"), wolKey, home, nil, false)
	quiet := func(list ...inbox) {
		t.Helper()
		for _, in := range list {
			in.none(t, "wol", 60*time.Millisecond)
		}
	}

	// pemeriksaan tidak mengirim apa pun
	code, r := h.wake("GET", me, wolTarget, "")
	if code != 200 || r.Net != "same" || !slices.Equal(r.Relays, []string{"200000001"}) || r.Tag != testTag(1) {
		t.Fatalf("pemeriksaan: %d %+v", code, r)
	}
	quiet(guard1)
	// aplikasi versi lama hanya mengirim {id}: penjaga di rumah mendapat perintah yang lolos pemeriksaannya
	code, r = h.wake("POST", me, wolTarget, "")
	if code != 200 || r.Net != "same" || r.Relayed != 1 || !reflect.DeepEqual(r.Macs, wolMacs) {
		t.Fatalf("lewat penjaga di rumah: %d %+v", code, r)
	}
	m := guard1.expect(t, "wol")
	if why := new(wolGate).check(wolConf{Token: "tok", Ring: wolRing, Home: home}, m, time.Now()); why != "" {
		t.Fatalf("penjaga menolak perintah dari hub: %s (%+v)", why, m)
	}
	quiet(mine, away, noRole, oldPC, other)
	// penjaga yang sama baru dipakai lagi setelah jedanya lewat, dan aplikasi diberi tahu
	if code, r = h.wake("POST", me, wolTarget, ""); code != 429 || !strings.Contains(r.Error, "Coba lagi") {
		t.Fatalf("dua kali beruntun: %d %+v", code, r)
	}
	// penjaga di rumah mati; masih ada PC versi lama yang jaringannya tidak diketahui
	guardOff()
	if code, r = h.wake("POST", me, wolTarget, ""); code != 200 || r.Net != "unknown" || len(r.Relays) != 0 || r.Relayed != 1 {
		t.Fatalf("hanya PC versi lama: %d %+v", code, r)
	}
	if m = oldPC.expect(t, "wol"); !reflect.DeepEqual(m.Macs, wolMacs) {
		t.Fatalf("PC versi lama: %+v", m)
	}
	quiet(mine, away, noRole, other)
	// tidak ada siapa pun di jaringan itu selain PC peminta sendiri: ia mengirim paketnya langsung, bukan sebagai penjaga
	oldOff()
	self := h.token(mail)
	selfPC, selfOff := h.host("200000006", self, wolKey, home, nil, false)
	if code, r = h.wake("POST", self, wolTarget, ""); code != 200 || r.Net != "none" || len(r.Relays) != 0 {
		t.Fatalf("PC peminta terhitung sebagai penjaga: %d %+v", code, r)
	}
	quiet(selfPC)
	selfOff()
	if code, r = h.wake("POST", me, wolTarget, ""); code != 200 || r.Net != "none" || r.Relayed != 0 || len(r.Relays) != 0 {
		t.Fatalf("tanpa penjaga: %d %+v", code, r)
	}
	quiet(mine, away, noRole, other)
	if code, _ = h.wake("GET", h.token("b@contoh.id"), wolTarget, ""); code != 404 {
		t.Fatalf("akun lain memeriksa PC ini: %d", code)
	}
}

// PC tujuan versi lama (tanpa tanda jaringan): seperti dulu semua PC akun yang online dicoba, dan jaringannya disebut
// tidak dikenal. Penjaga versi sekarang hanya dihitung bila perintahnya bertanda tangan.
func TestWakeUnknownNetwork(t *testing.T) {
	h := newWolHub(t)
	const mail = "a@contoh.id"
	_, off := h.host(wolTarget, h.token(mail), "", "", wolMacs, false)
	off()
	me := h.token(mail)
	newPC, _ := h.host("200000001", h.token(mail), wolKey, testHome(1), nil, false)
	oldPC, _ := h.host("200000002", h.token(mail), "", "", nil, false)

	if code, r := h.wake("POST", me, wolTarget, ""); code != 200 || r.Net != "unknown" || len(r.Relays) != 0 || r.Relayed != 1 {
		t.Fatalf("tanpa tanda tangan: %d %+v", code, r)
	}
	oldPC.expect(t, "wol")
	newPC.none(t, "wol", 60*time.Millisecond)
	h.rested()
	sig := wolRing[0].sign(wolTarget, "", wolMacs, time.Now().Add(time.Minute))
	if code, r := h.wake("POST", me, wolTarget, sig); code != 200 || r.Net != "unknown" || r.Relayed != 2 {
		t.Fatalf("bertanda tangan pengirim: %d %+v", code, r)
	}
	oldPC.expect(t, "wol")
	m := newPC.expect(t, "wol")
	if why := new(wolGate).check(wolConf{Token: "tok", Ring: wolRing, Home: testHome(1)}, m, time.Now()); why != "" {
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
		d := h.dev(mail, wolTarget)
		if d.ID == "" || len(d.Macs) != 0 || d.Net != "" || d.Sig != "" {
			t.Fatalf("%s: %+v", when, d)
		}
		b, _ := os.ReadFile(h.accts.path)
		if strings.Contains(string(b), wolMacs[0]) {
			t.Fatalf("%s: MAC masih ada di berkas akun", when)
		}
	}
	tok, keep := h.token(mail), h.token(mail)
	h.host("200000001", keep, wolKey, testHome(1), []string{"02:00:00:00:00:77"}, false)
	_, off := h.host(wolTarget, tok, wolKey, testHome(1), wolMacs, false)
	if d := h.dev(mail, wolTarget); !reflect.DeepEqual(d.Macs, wolMacs) || d.Net != testTag(1) || d.Sig == "" {
		t.Fatalf("sesudah mendaftar: %+v", d)
	}
	off()
	if d := h.dev(mail, wolTarget); d.Net != testTag(1) {
		t.Fatalf("tanda jaringan terakhir harus tetap ada saat PC mati: %+v", d)
	}
	hubPost(t, h.url, "logout", tok, nil)
	empty("sesudah keluar akun")
	if d := h.dev(mail, "200000001"); len(d.Macs) != 1 || d.Net == "" {
		t.Fatalf("PC lain ikut terhapus: %+v", d)
	}
	if code, _ := h.wake("POST", keep, wolTarget, ""); code != 404 {
		t.Fatalf("PC yang sudah keluar masih bisa dibangunkan: %d", code)
	}

	// hub tidak terjangkau saat keluar: PC itu lalu mendaftar tanpa akun
	_, off = h.host(wolTarget, h.token(mail), wolKey, testHome(1), wolMacs, false)
	off()
	h.host(wolTarget, "", "", "", nil, false)
	empty("mendaftar tanpa akun")

	// keluar akun selagi pendaftaran PC itu masih berjalan di hub
	for _, first := range []bool{true, false} {
		tok = h.token(mail)
		if first {
			h.accts.logout(tok)
		}
		h.accts.touchDevice(mail, wolTarget, "PC-444", tok, wolMacs)
		h.accts.logout(tok)
		h.accts.setWake(mail, wolTarget, testTag(1), wolRing[0].sign(wolTarget, testTag(1), wolMacs, time.Time{}), tok)
		empty("keluar selagi mendaftar")
	}

	// password akun berganti: tanda lama dibuat dengan kunci lama, jadi tidak pernah cocok lagi. MAC-nya tetap ada.
	if _, e := h.accts.setPassword(mail, "password-kuat-baru"); e != nil {
		t.Fatal(e.msg)
	}
	if d := h.dev(mail, "200000001"); len(d.Macs) != 1 || d.Net != "" || d.Sig != "" {
		t.Fatalf("sesudah password baru: %+v", d)
	}
}

// Hub bawaan tidak pernah melihat PC tanpa akun, jadi pesan keluar yang tidak sampai disimpan aplikasi dan diulang.
func TestLogoutRetriedUntilHubAnswers(t *testing.T) {
	h := newWolHub(t)
	const mail = "a@contoh.id"
	tok := h.token(mail)
	_, off := h.host(wolTarget, tok, wolKey, testHome(1), wolMacs, false)
	off()
	var answer http.HandlerFunc // yang menjawab di alamat hub sekarang
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { answer(w, r) }))
	defer srv.Close()
	var left []acctLeft
	app := newFakeApp(srv.URL, acctSess{mail, tok, wolKey})
	app.late = func(l acctLeft) { left = addLeft(left, l) }
	// Akun dan pesan keluarnya tersimpan bersama: tidak ada simpanan antara yang masih berisi akun (acctclient.go).
	saves, edit := 0, app.edit
	app.edit = func(f func(*acctSess) bool) {
		edit(func(s *acctSess) bool {
			before := len(left)
			changed := f(s)
			if changed {
				saves++
			}
			if changed && (*s != acctSess{} || len(left) != before+1) {
				t.Errorf("simpanan ke-%d: masih berakun %v, %d pesan keluar", saves, *s != acctSess{}, len(left)-before)
			}
			return changed
		})
	}

	answer = hubSays(502, "Bad Gateway")
	if code, out := app.post(map[string]string{"action": "logout"}); code != 200 || out["loggedIn"] != false {
		t.Fatalf("keluar lokal harus tetap jalan: %d %v", code, out)
	}
	if saves != 1 || len(left) != 1 || left[0].Hub != srv.URL || left[0].Tok != tokenKey(tok) || left[0].Out != logoutSecret(tok) || time.Since(time.Unix(left[0].At, 0)) > time.Minute {
		t.Fatalf("pesan keluar yang tidak sampai: %d disimpan, %d kali simpan", len(left), saves)
	}
	answer = hubSays(200, "<html>Masuk ke Wi-Fi</html>")
	if left[0].send() || h.accts.who(tok) != mail {
		t.Fatal("halaman lain di alamat hub dianggap jawaban hub")
	}
	// 404 dari proxy selagi hub mati; 405 dari hub sesudah pengalihan 301 mengubah POST menjadi GET
	moved := func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, h.url+r.URL.Path, http.StatusMovedPermanently)
	}
	for name, a := range map[string]http.HandlerFunc{"404": hubSays(404, "404 page not found"), "301": moved} {
		if answer = a; left[0].retry(time.Now()) != "" || h.accts.who(tok) != mail {
			t.Fatalf("%s: pesan keluar dianggap sampai", name)
		}
	}
	// hub yang tidak pernah kembali: pesannya dibuang sesudah tokennya pasti kedaluwarsa, tidak lebih awal
	if at := time.Unix(left[0].At, 0); left[0].retry(at.Add(tokenTTL-time.Hour)) != "" || left[0].retry(at.Add(tokenTTL+time.Hour)) == "" {
		t.Fatal("pesan keluar dibuang pada waktu yang salah")
	}
	// hub versi lama menjawab {ok:true} tanpa mencabut apa pun: diulang terus
	answer = hubSays(200, `{"ok":true}`)
	if left[0].retry(time.Now()) != "" {
		t.Fatal("{ok:true} dari hub versi lama dianggap selesai")
	}
	// yang tersimpan bukan token, dan tidak bisa dipakai sebagai token
	b, _ := json.Marshal(left)
	if code, _ := hubPost(t, h.url, "me", left[0].Tok, nil); strings.Contains(string(b), tok) || code != 401 || h.accts.who(left[0].Tok) != "" {
		t.Fatalf("hash yang tersimpan dipakai sebagai token: %d, %s", code, b)
	}
	h.accts.logout(left[0].Tok) // juga bukan sebagai token yang keluar
	if h.accts.who(tok) != mail {
		t.Fatal("hash dianggap token saat keluar")
	}
	answer = h.Handler().ServeHTTP
	if left[0].retry(time.Now()) == "" || h.accts.who(tok) != "" {
		t.Fatal("pesan keluar yang diulang tidak mencabut token")
	}
	if d := h.dev(mail, wolTarget); len(d.Macs) != 0 || d.Net != "" || d.Sig != "" {
		t.Fatalf("MAC masih ada di akun: %+v", d)
	}
	if left = dropLeft(left, left[0]); len(left) != 0 {
		t.Fatal("pesan yang sudah sampai masih disimpan")
	}
	// yang langsung sampai tidak disimpan
	app = newFakeApp(srv.URL, acctSess{mail, h.token(mail), wolKey})
	app.late = func(acctLeft) { t.Error("pesan keluar yang sampai ikut disimpan") }
	app.post(map[string]string{"action": "logout"})
}

// ---------------- aplikasi ----------------

type wolSent struct {
	mu   sync.Mutex
	macs [][]string
}

func (s *wolSent) send(m []string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.macs = append(s.macs, slices.Clone(m))
	return len(m)
}

// Aplikasi memeriksa dulu tanpa mengirim, dan melaporkan apa yang terjadi. MAC yang tidak ditandatangani PC tujuan
// hanya dipakai bila MAC itulah yang disetujui pengguna.
func TestWakeAppAgainstHub(t *testing.T) {
	h := newWolHub(t)
	const mail = "a@contoh.id"
	home := testHome(1)
	_, off := h.host(wolTarget, h.token(mail), wolKey, home, wolMacs, false)
	off()
	guardPC, _ := h.host("200000001", h.token(mail), wolKey, home, nil, false)
	sent := &wolSent{}
	app := wakeApp{hub: func() (string, string) { return h.url, "" }, conf: wolConf{Token: h.token(mail), Ring: wolRing, Home: testHome(2)}, send: sent.send}
	rep := func(in wakeIn) wakeRep {
		t.Helper()
		code, out := app.serve(in)
		r, ok := out.(wakeRep)
		if code != 200 || !ok {
			t.Fatalf("%+v: %d %v", in, code, out)
		}
		return r
	}
	if r := rep(wakeIn{ID: wolTarget, Check: true}); r.Net != "same" || r.Here || len(r.Macs) != 0 || !slices.Equal(r.Relays, []string{"200000001"}) {
		t.Fatalf("pemeriksaan: %+v", r)
	}
	guardPC.none(t, "wol", 60*time.Millisecond)
	if len(sent.macs) != 0 {
		t.Fatal("pemeriksaan ikut mengirim paket")
	}
	if r := rep(wakeIn{ID: wolTarget}); r.Net != "same" || r.Relayed != 1 || r.Local != len(wolMacs) {
		t.Fatalf("kirim: %+v", r)
	}
	// tanda tangan PC tujuan cocok, jadi tidak ada yang ditanyakan; PC ini tetap ikut menandatangani
	if m := guardPC.expect(t, "wol"); wolRing.verify(m.ID, m.Net, m.Macs, m.By, time.Now()) != "" {
		t.Fatalf("aplikasi tidak menandatangani yang dikirimnya: %+v", m)
	}
	// PC ini sendiri satu jaringan: penjaganya baru saja dipakai (429), tapi paket langsungnya sudah terkirim
	app.conf.Home = home
	if r := rep(wakeIn{ID: wolTarget}); !r.Here || r.Relayed != 0 || r.Local == 0 {
		t.Fatalf("satu jaringan: %+v", r)
	}

	// hub mengarang MAC: aplikasi tidak mengirim apa pun sebelum pengguna menyetujui MAC itu
	h.rested()
	fake := []string{"02:00:00:00:00:99"}
	h.accts.mu.Lock()
	h.accts.Devs[mail][0].Macs = fake
	h.accts.mu.Unlock()
	n := len(sent.macs)
	if r := rep(wakeIn{ID: wolTarget, Check: true}); !reflect.DeepEqual(r.Macs, fake) {
		t.Fatalf("MAC tanpa tanda tangan tidak dilaporkan: %+v", r)
	}
	if code, _ := app.serve(wakeIn{ID: wolTarget}); code != 409 || len(sent.macs) != n {
		t.Fatalf("MAC karangan dikirim tanpa persetujuan: %d %v", code, sent.macs)
	}
	guardPC.none(t, "wol", 60*time.Millisecond)
	if r := rep(wakeIn{ID: wolTarget, Macs: fake}); r.Relayed != 1 {
		t.Fatalf("sesudah disetujui: %+v", r)
	}
	if why := new(wolGate).check(wolConf{Token: "tok", Ring: wolRing, Home: home}, guardPC.expect(t, "wol"), time.Now()); why != "" {
		t.Fatalf("penjaga menolak perintah yang disetujui: %s", why)
	}

	if code, _ := (wakeApp{hub: app.hub, send: sent.send}).serve(wakeIn{ID: wolTarget}); code != 401 {
		t.Fatalf("tanpa akun: %d", code)
	}
	if code, out := app.serve(wakeIn{ID: "200000001", Check: true}); code != 404 || !strings.Contains(out.(map[string]string)["error"], "belum mengizinkan") {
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
		writeJSON(w, wakeHub{Net: "aneh\n", Macs: []string{realMac}, Tag: tag})
	}))
	defer srv.Close()
	sent := &wolSent{}
	app := wakeApp{hub: func() (string, string) { return srv.URL, "" }, conf: wolConf{Token: "tok", Ring: wolRing, Home: testHome(1)}, send: sent.send}
	for _, in := range []wakeIn{{ID: wolTarget, Check: true}, {ID: wolTarget, Macs: []string{realMac}}} {
		if code, out := app.serve(in); code != 502 {
			t.Errorf("tanda jaringan karangan diterima: %d %+v", code, out)
		}
	}
	if sig != "" || len(sent.macs) != 0 {
		t.Error("aplikasi menandatangani atau mengirim")
	}
	// tanda tangan yang sempat dibuat aplikasi tanpa pemeriksaan itu tetap tidak berguna di penjaga
	sig = wolRing[0].sign(wolTarget, tag, []string{realMac}, time.Now().Add(time.Minute))
	m := Msg{T: "wol", ID: wolTarget, Macs: append(strings.Split(fake, ","), "\n"+realMac), Sig: sig}
	if why := wolRing.verify(m.ID, m.Net, m.Macs, m.Sig, time.Now()); why == "" {
		t.Fatal("tanda tangan bisa dibaca ulang sebagai daftar MAC lain")
	}
	if why := new(wolGate).check(wolConf{Token: "tok", Ring: wolRing}, m, time.Now()); why == "" {
		t.Error("penjaga menerima MAC karangan hub")
	}
	// nilai net yang tidak dikenal tidak diteruskan ke halaman dan log
	tag = ""
	if code, out := app.serve(wakeIn{ID: wolTarget, Check: true}); code != 200 || out.(wakeRep).Net != "unknown" {
		t.Errorf("net yang tidak dikenal: %d %+v", code, out)
	}
}

// Hub versi 15–21 Desember menolak GET (405) dan langsung mengirim saat POST: pemeriksaan tidak mengirim apa pun, dan
// pengguna diberi tahu servernya versi lama sebelum MAC dari hub itu dipakai.
func TestWakeAppOldHub(t *testing.T) {
	posts, hosts := 0, 3 // hosts = PC akun yang online di hub itu selain PC tujuan, termasuk PC ini bila terdaftar
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(405)
			writeJSON(w, map[string]string{"error": "Metode tidak didukung"})
			return
		}
		var in map[string]any
		json.NewDecoder(r.Body).Decode(&in)
		if in["id"] != wolTarget {
			t.Errorf("isi POST: %v", in)
		}
		posts++
		writeJSON(w, map[string]any{"relayed": hosts, "macs": wolMacs})
	}))
	defer srv.Close()
	sent := &wolSent{}
	app := wakeApp{hub: func() (string, string) { return srv.URL, "" }, conf: wolConf{Token: "tok", Ring: wolRing, Home: testHome(1)}, send: sent.send, reg: true}
	if code, out := app.serve(wakeIn{ID: wolTarget, Check: true}); code != 200 || out.(wakeRep).Net != "old" || posts != 0 {
		t.Fatalf("pemeriksaan: %d %+v, %d POST", code, out, posts)
	}
	if code, _ := app.serve(wakeIn{ID: wolTarget}); code != 409 || posts != 0 || len(sent.macs) != 0 {
		t.Fatalf("tanpa peringatan yang disetujui: %d, %d POST", code, posts)
	}
	if code, out := app.serve(wakeIn{ID: wolTarget, Old: true}); code != 200 || out.(wakeRep).Relayed != 2 || out.(wakeRep).Local != 0 || len(sent.macs) != 0 || posts != 1 {
		t.Fatalf("kirim: %d %+v", code, out)
	}
	// PC ini tidak disebut sebagai "PC lain", juga saat hanya PC ini yang online
	for _, x := range []struct {
		hosts int
		reg   bool
		want  int
	}{{1, true, 0}, {0, true, 0}, {1, false, 1}} {
		hosts, app.reg = x.hosts, x.reg
		if _, out := app.serve(wakeIn{ID: wolTarget, Old: true}); out.(wakeRep).Relayed != x.want {
			t.Errorf("%+v: %+v", x, out)
		}
	}
}

// Setelan lama dimuat apa adanya: peran penjaga menyala (seperti dulu, saat semua PC menuruti hub), dan bisa dimatikan.
func TestWolRelayDefaultOn(t *testing.T) {
	var c Config
	if err := json.Unmarshal([]byte(`{"id":"111222333","wakeOnLan":true}`), &c); err != nil || c.NoWolRelay || !c.WakeLAN {
		t.Fatalf("setelan lama: %+v %v", c, err)
	}
	for _, x := range []struct {
		key string
		off bool
		wol string
	}{{wolKey, false, wolRelay}, {wolKey, true, wolOff}, {"", false, wolRelay}} {
		m := Msg{ID: wolTarget}
		wolRegister(&m, wolConf{Ring: openRing(x.key), Off: x.off}, wolMacs)
		if m.Wol != x.wol || (m.Sig != "") != (x.key != "") {
			t.Errorf("%+v: %+v", x, m)
		}
	}
}

// BUG-55: ganti password mengeluarkan semua PC lain dari akun. Yang sedang menyala lalu mendaftar tanpa akun, dan tetap bisa
// dinyalakan dari jauh, sama seperti yang waktu itu mati. Yang keluar sendiri, dikeluarkan, atau akunnya dihapus tidak.
func TestPasswordChangeKeepsWake(t *testing.T) {
	const mail, on, off = "a@contoh.id", "200000001", "200000002"
	h := newWolHub(t)
	for _, id := range []string{on, off} {
		_, stop := h.host(id, h.token(mail), wolKey, testHome(1), wolMacs, false)
		stop()
	}
	tok, e := h.accts.setPassword(mail, "password-kuat-baru")
	if e != nil {
		t.Fatal(e.msg)
	}
	_, stop := h.host(on, "", "", "", nil, false) // akunnya dicabut selagi menyala: mendaftar lagi tanpa akun
	stop()
	guard, _ := h.host("200000003", tok, wolKey, testHome(1), nil, false) // yang sudah masuk akun lagi
	me := h.token(mail)
	for _, id := range []string{on, off} {
		h.rested()
		sig := wolRing[0].sign(id, "", wolMacs, time.Now().Add(time.Minute)) // tanda tangan PC itu sendiri sudah tidak berlaku
		if code, r := h.wake("POST", me, id, sig); code != 200 || !slices.Equal(r.Relays, []string{"200000003"}) || !reflect.DeepEqual(r.Macs, wolMacs) {
			t.Fatalf("%s sesudah ganti password: %d %+v", id, code, r)
		}
		if m := guard.expect(t, "wol"); new(wolGate).check(wolConf{Token: "tok", Ring: wolRing, Home: testHome(1)}, m, time.Now()) != "" {
			t.Fatalf("penjaga menolak: %+v", m)
		}
	}
	// ganti password selagi pendaftarannya masih berjalan
	h.accts.touchDevice(mail, on, "PC", me, wolMacs)
	if _, e = h.accts.setPassword(mail, "password-kuat-lain"); e != nil {
		t.Fatal(e.msg)
	}
	h.accts.setWake(mail, on, testTag(1), "", me)
	if d := h.dev(mail, on); len(d.Macs) == 0 {
		t.Fatal("alamatnya hilang bila password diganti selagi PC itu mendaftar")
	}
	// masuk akun lagi, lalu keluar sendiri di sana
	_, stop = h.host(on, h.token(mail), wolKey, testHome(1), wolMacs, false)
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
		_, stop = h.host(id, x, wolKey, testHome(1), wolMacs, false)
		stop()
	}
	if tok, e = h.accts.setPassword(mail, "password-kuat-ketiga"); e != nil {
		t.Fatal(e.msg)
	}
	_, stop = h.host("200000004", tok, wolKey, testHome(1), wolMacs, false)
	stop()
	for _, x := range []string{gone, again} {
		if !newLeft(h.url, x, time.Now().Unix()).send() {
			t.Fatal("pesan keluar tidak diterima")
		}
	}
	h.accts.logout(live) // tersambung lagi, dan Keluar ditekan sebelum aplikasinya tahu tokennya sudah berakhir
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
	_, stop = h.host(off, h.token("b@contoh.id"), wolKey, testHome(1), nil, false)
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
	h.host("200000001", h.token(mail), wolKey, home, nil, false) // penjaga di rumah, sudah menyala sebelum PC tujuan
	_, off := h.host(wolTarget, h.token(mail), wolKey, home, wolMacs, false)
	off()
	cred := h.guardCred(tok, pi, "") // penjaga yang bukan PC, dipasang selagi PC tujuan mati
	conf := wolConf{Ring: wolRing, Home: home}
	h.dial(guardRegister(cred, conf)).expect(t, "registered")
	h.host("200000002", h.token(mail), wolKey, office, nil, false)        // tidak pernah di rumah
	h.host("200000003", h.token("b@contoh.id"), wolKey, home, nil, false) // akun lain di rumah yang sama
	sent := &wolSent{}
	app := wakeApp{hub: func() (string, string) { return h.url, "" }, conf: wolConf{Token: tok, Ring: wolRing, Home: office}, send: sent.send}
	ask := func(in wakeIn) wakeRep {
		t.Helper()
		in.ID = wolTarget
		code, out := app.serve(in)
		if code != 200 {
			t.Fatalf("%+v: %d %v", in, code, out)
		}
		return out.(wakeRep)
	}
	if r := ask(wakeIn{Check: true}); r.Net != "same" || len(r.Guess) != 0 {
		t.Fatalf("sebelum routernya diganti: %+v", r)
	}
	if code, _ := app.serve(wakeIn{ID: wolTarget, Guess: true}); code != 409 {
		t.Fatalf("dugaan yang tidak ada: %d", code)
	}

	pc, _ := h.host("200000001", h.token(mail), wolKey, after, nil, false) // jaringannya sekarang bertanda lain
	conf.Home = after
	box := h.dial(guardRegister(cred, conf))
	id := box.expect(t, "registered").ID
	r := ask(wakeIn{Check: true})
	if slices.Sort(r.Guess); r.Net != "none" || len(r.Relays) != 0 || len(r.Macs) != 0 || !slices.Equal(r.Guess, slices.Sorted(slices.Values([]string{"200000001", id}))) || !slices.Equal(r.Guards, []relayName{{id, pi}}) {
		t.Fatalf("sesudah routernya diganti: %+v", r)
	}
	if r = ask(wakeIn{}); r.Net != "none" || r.Relayed != 0 {
		t.Fatalf("tanpa diminta: %+v", r)
	}
	pc.none(t, "wol", 60*time.Millisecond)
	if r = ask(wakeIn{Guess: true}); len(r.Relays) != 2 || len(r.Guess) != 0 {
		t.Fatalf("lewat dugaan: %+v", r)
	}
	for name, in := range map[string]inbox{"PC": pc, "penjaga": box} {
		m := in.expect(t, "wol")
		if why := new(wolGate).check(wolConf{Token: "tok", Ring: wolRing, Home: after}, m, time.Now()); why != "" || !reflect.DeepEqual(m.Macs, wolMacs) {
			t.Fatalf("%s menolak perintahnya: %s (%+v)", name, why, m)
		}
	}
	// ada PC lain yang jaringannya tidak bisa dibandingkan: keduanya dicoba, dan yang dulu satu jaringan tetap disebut sendiri
	h.rested()
	h.mu.Lock()
	h.guards[id].wokeAt = time.Time{}
	h.mu.Unlock()
	blind, blindOff := h.host("200000004", h.token(mail), wolKey, "", nil, false)
	r = ask(wakeIn{Check: true})
	if slices.Sort(r.Guess); r.Net != "unknown" || !slices.Equal(r.Relays, []string{"200000004"}) || !slices.Equal(r.Guess, slices.Sorted(slices.Values([]string{"200000001", id}))) {
		t.Fatalf("dengan PC yang jaringannya tidak dikenal: %+v", r)
	}
	if r = ask(wakeIn{Guess: true}); len(r.Relays) != 3 {
		t.Fatalf("lewat dugaan dan yang tidak dikenal: %+v", r)
	}
	for name, x := range map[string]struct {
		in   inbox
		home string
	}{"PC": {pc, after}, "penjaga": {box, after}, "tidak dikenal": {blind, ""}} {
		if why := new(wolGate).check(wolConf{Token: "tok", Ring: wolRing, Home: x.home}, x.in.expect(t, "wol"), time.Now()); why != "" {
			t.Fatalf("%s menolak perintahnya: %s", name, why)
		}
	}
	blindOff()
	// tanpa kunci bangun, PC ini tidak bisa menandatangani, jadi tidak menawarkannya
	bare := app
	bare.conf.Ring = nil
	if _, out := bare.serve(wakeIn{ID: wolTarget, Check: true}); len(out.(wakeRep).Guess) != 0 {
		t.Fatalf("tanpa kunci: %+v", out)
	}
	if code, _ := h.wake("POST", h.token("b@contoh.id"), wolTarget, ""); code != 404 {
		t.Fatalf("akun lain: %d", code)
	}
	// PC tujuan menyala sekali di jaringan yang baru: tidak ada lagi yang ditebak
	_, off = h.host(wolTarget, h.token(mail), wolKey, after, wolMacs, false)
	off()
	if r = ask(wakeIn{Check: true}); r.Net != "same" || len(r.Guess) != 0 {
		t.Fatalf("sesudah PC itu menyala lagi: %+v", r)
	}
}

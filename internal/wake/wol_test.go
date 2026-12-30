package wake

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"fargrip/internal/common"
	"fargrip/internal/config"
	"fargrip/internal/proto"
	"fargrip/internal/testkit"
)

var (
	wolRing  = OpenRing(testkit.WolKey)
	wolAlien = OpenRing(testkit.WolKeyAlien)
)

func testNet(ip, gw string, bits int) HomeNet {
	return HomeNet{Wired: true, Ip: net.ParseIP(ip), Gw: net.ParseIP(gw), Bits: bits}
}

// testHome = jaringan di belakang router tiruan; testTag = tandanya dengan kunci uji.
func testHome(gwLast byte) string {
	return HomeID(testNet("192.0.2.10", "192.0.2.1", 24), net.HardwareAddr{2, 0, 0, 0, 1, gwLast})
}

func testTag(gwLast byte) string { return wolRing[0].Tag(testHome(gwLast)) }

// Tanda jaringan: sama untuk semua PC akun itu di belakang router yang sama, beda untuk router, subnet, atau akun lain,
// dan tidak memuat MAC router maupun alamatnya.
func TestNetTag(t *testing.T) {
	gw := net.HardwareAddr{2, 0, 0, 0, 1, 1}
	base := wolRing[0].Tag(HomeID(testNet("192.0.2.10", "192.0.2.1", 24), gw))
	if !NetTagRe.MatchString(base) || strings.HasSuffix(base, ".") {
		t.Fatalf("bentuk tanda: %q", base)
	}
	if got := wolRing[0].Tag(HomeID(testNet("192.0.2.77", "192.0.2.1", 24), gw)); got != base {
		t.Fatal("PC lain di jaringan yang sama mendapat tanda lain")
	}
	for name, got := range map[string]string{
		"router lain": wolRing[0].Tag(HomeID(testNet("192.0.2.10", "192.0.2.1", 24), net.HardwareAddr{2, 0, 0, 0, 1, 2})),
		"subnet lain": wolRing[0].Tag(HomeID(testNet("192.0.2.10", "192.0.2.1", 25), gw)),
		"kunci lain":  wolAlien[0].Tag(HomeID(testNet("192.0.2.10", "192.0.2.1", 24), gw)),
	} {
		if got == base || strings.HasSuffix(got, ".") {
			t.Errorf("%s: tanda %q sama atau kosong", name, got)
		}
	}
	for name, got := range map[string]string{
		"router tidak menjawab":  HomeID(testNet("192.0.2.10", "192.0.2.1", 24), nil),
		"gateway di luar subnet": HomeID(testNet("192.0.2.10", "198.51.100.1", 24), gw),
	} {
		if got != "" || wolRing[0].Tag(got) != wolRing[0].Kid+"." {
			t.Errorf("%s: %q, harusnya kosong", name, got)
		}
	}
}

func TestPickHomeNet(t *testing.T) {
	mk := func(last string, wired, virtual bool, metric uint32) HomeNet {
		n := testNet("192.0.2."+last, "192.0.2.1", 24)
		n.Wired, n.virtual, n.metric = wired, virtual, metric
		return n
	}
	noGw := HomeNet{Wired: true, Ip: net.ParseIP("198.51.100.2"), Gw: net.ParseIP("::1"), Bits: 24}
	got, ok := pickHomeNet([]HomeNet{noGw, mk("9", true, true, 1), mk("20", false, false, 5), mk("31", true, false, 50), mk("30", true, false, 25)})
	if !ok || got.Ip.String() != "192.0.2.30" {
		t.Fatalf("harusnya kartu kabel fisik dengan metrik terkecil: %+v", got)
	}
	if got, ok = pickHomeNet([]HomeNet{mk("9", true, true, 1), noGw}); !ok || !got.virtual {
		t.Fatalf("hanya kartu virtual yang memegang alamat: %+v %v", got, ok)
	}
	if _, ok = pickHomeNet([]HomeNet{noGw}); ok {
		t.Fatal("tanpa gateway IPv4 tidak ada jaringan rumah")
	}
}

// Penjaga hanya menjalankan perintah bangun bila masuk akun, perannya menyala, MAC-nya paling banyak 4, dan tanda
// tangannya dibuat dengan kunci akun untuk PC, jaringan, dan MAC itu (KAM-44).
func TestWolGateConditions(t *testing.T) {
	now := time.Now()
	tag := testTag(1)
	conf := WolConf{Token: "tok", Ring: wolRing, Home: testHome(1)}
	signed := func(tag string, macs []string, exp time.Time) proto.Msg {
		return proto.Msg{T: "wol", ID: testkit.WolTarget, Macs: macs, Net: tag, Sig: wolRing[0].Sign(testkit.WolTarget, tag, macs, exp)}
	}
	good := signed(tag, testkit.WolMacs, time.Time{})
	five := []string{"02:00:00:00:00:01", "02:00:00:00:00:02", "02:00:00:00:00:03", "02:00:00:00:00:04", "02:00:00:00:00:05"}
	edit := func(m proto.Msg, f func(*proto.Msg)) proto.Msg { f(&m); return m }
	with := func(f func(*WolConf)) WolConf { c := conf; f(&c); return c }
	for _, c := range []struct {
		name string
		conf WolConf
		m    proto.Msg
		ok   bool
	}{
		{"sah", conf, good, true},
		{"sah, 4 MAC", conf, signed(tag, five[:4], time.Time{}), true},
		{"sah, tanda tangan pengirim yang masih berlaku", conf, signed("", testkit.WolMacs, now.Add(time.Minute)), true},
		{"jaringan penjaga tidak dikenal", with(func(c *WolConf) { c.Home = "" }), good, true},
		{"tidak masuk akun", with(func(c *WolConf) { c.Token = "" }), good, false},
		{"peran penjaga mati", with(func(c *WolConf) { c.Off = true }), good, false},
		{"tanpa kunci bangun", with(func(c *WolConf) { c.Ring = nil }), good, false},
		{"kunci lain", with(func(c *WolConf) { c.Ring = wolAlien }), good, false},
		{"kunci PC tujuan belum dikenal, tanda tangan pengirim dikenal", with(func(c *WolConf) { c.Ring = wolAlien }), edit(good, func(m *proto.Msg) {
			m.By = wolAlien[0].Sign(testkit.WolTarget, tag, testkit.WolMacs, now.Add(time.Minute))
		}), true},
		{"tanda tangan pengirim untuk MAC lain", with(func(c *WolConf) { c.Ring = wolAlien }), edit(good, func(m *proto.Msg) {
			m.By = wolAlien[0].Sign(testkit.WolTarget, tag, []string{"02:00:00:00:00:99"}, now.Add(time.Minute))
		}), false},
		{"jaringan lain", with(func(c *WolConf) { c.Home = testHome(2) }), good, false},
		{"hub lama: tanpa tanda tangan", conf, proto.Msg{T: "wol", Macs: testkit.WolMacs}, false},
		{"MAC karangan hub", conf, edit(good, func(m *proto.Msg) { m.Macs = []string{"02:00:00:00:00:99"} }), false},
		{"MAC tambahan", conf, edit(good, func(m *proto.Msg) { m.Macs = append(slices.Clone(m.Macs), "02:00:00:00:00:99") }), false},
		{"PC lain", conf, edit(good, func(m *proto.Msg) { m.ID = "777888999" }), false},
		{"tanda jaringan dilepas", conf, edit(good, func(m *proto.Msg) { m.Net = "" }), false},
		{"MAC dengan baris baru", conf, signed(tag, []string{"\n02:00:00:00:00:01"}, time.Time{}), false},
		{"5 MAC", conf, signed(tag, five, time.Time{}), false},
		{"tanpa MAC", conf, signed(tag, nil, time.Time{}), false},
		{"tanda tangan pengirim kedaluwarsa", conf, signed(tag, testkit.WolMacs, now.Add(-time.Minute)), false},
		{"kedaluwarsa dijadikan selamanya", conf, edit(signed(tag, testkit.WolMacs, now.Add(-time.Minute)), func(m *proto.Msg) { p := strings.Split(m.Sig, "."); p[1] = "0"; m.Sig = strings.Join(p, ".") }), false},
	} {
		if why := new(WolGate).Check(c.conf, c.m, now); (why == "") != c.ok {
			t.Errorf("%s: %q, harusnya boleh = %v", c.name, why, c.ok)
		}
	}
}

// Satu perintah per 10 detik, dan tidak pernah dua pengirim sekaligus walau yang pertama lama.
func TestWolGateRateAndOneSender(t *testing.T) {
	conf := WolConf{Token: "tok", Ring: wolRing}
	m := proto.Msg{T: "wol", ID: testkit.WolTarget, Macs: testkit.WolMacs, Sig: wolRing[0].Sign(testkit.WolTarget, "", testkit.WolMacs, time.Time{})}
	bad := m
	bad.Sig = ""
	g, now := &WolGate{}, time.Now()
	started, finish := make(chan []string, 9), make(chan bool)
	send := func(macs []string) int { started <- macs; <-finish; return 1 }
	try := func(m proto.Msg, after time.Duration) bool {
		return g.Handle(conf, m, now.Add(after), send, func(string) {})
	}

	if try(bad, 0) || !try(m, 0) { // yang ditolak tidak memakan jatah
		t.Fatal("perintah pertama yang sah harus jalan")
	}
	if got := <-started; !reflect.DeepEqual(got, testkit.WolMacs) {
		t.Fatalf("MAC yang dikirimi: %v", got)
	}
	if try(m, time.Minute) {
		t.Fatal("pengirim kedua jalan selagi yang pertama belum selesai")
	}
	finish <- true
	for i := 0; ; i++ { // tunggu pengirim pertama melepas tempatnya
		g.Mu.Lock()
		busy := g.Busy
		g.Mu.Unlock()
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
	m := proto.Msg{T: "wol", ID: testkit.WolTarget, Macs: testkit.WolMacs, Net: testTag(1), Sig: wolRing[0].Sign(testkit.WolTarget, testTag(1), testkit.WolMacs, time.Time{})}
	for name, x := range map[string]struct {
		ring WakeRing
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
		new(WolGate).Handle(WolConf{Token: "tok", Ring: x.ring, Home: x.home}, m, time.Now(), func([]string) int { return x.n }, func(s string) { got <- s })
		if s := <-got; s != x.want {
			t.Errorf("%s: %q, mau %q", name, s, x.want)
		}
	}
}

// Hub versi 15–21 Desember menolak GET (405) dan langsung mengirim saat POST: pemeriksaan tidak mengirim apa pun, dan
// pengguna diberi tahu servernya versi lama sebelum MAC dari hub itu dipakai.
func TestWakeAppOldHub(t *testing.T) {
	posts, hosts := 0, 3 // hosts = PC akun yang online di hub itu selain PC tujuan, termasuk PC ini bila terdaftar
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(405)
			common.WriteJSON(w, map[string]string{"error": "Metode tidak didukung"})
			return
		}
		var in map[string]any
		json.NewDecoder(r.Body).Decode(&in)
		if in["id"] != testkit.WolTarget {
			t.Errorf("isi POST: %v", in)
		}
		posts++
		common.WriteJSON(w, map[string]any{"relayed": hosts, "macs": testkit.WolMacs})
	}))
	defer srv.Close()
	sent := &testkit.WolSent{}
	app := WakeApp{Hub: func() (string, string) { return srv.URL, "" }, Conf: WolConf{Token: "tok", Ring: wolRing, Home: testHome(1)}, Send: sent.Send, Reg: true}
	if code, out := app.Serve(WakeIn{ID: testkit.WolTarget, Check: true}); code != 200 || out.(WakeRep).Net != "old" || posts != 0 {
		t.Fatalf("pemeriksaan: %d %+v, %d POST", code, out, posts)
	}
	if code, _ := app.Serve(WakeIn{ID: testkit.WolTarget}); code != 409 || posts != 0 || len(sent.Macs) != 0 {
		t.Fatalf("tanpa peringatan yang disetujui: %d, %d POST", code, posts)
	}
	if code, out := app.Serve(WakeIn{ID: testkit.WolTarget, Old: true}); code != 200 || out.(WakeRep).Relayed != 2 || out.(WakeRep).Local != 0 || len(sent.Macs) != 0 || posts != 1 {
		t.Fatalf("kirim: %d %+v", code, out)
	}
	// PC ini tidak disebut sebagai "PC lain", juga saat hanya PC ini yang online
	for _, x := range []struct {
		hosts int
		reg   bool
		want  int
	}{{1, true, 0}, {0, true, 0}, {1, false, 1}} {
		hosts, app.Reg = x.hosts, x.reg
		if _, out := app.Serve(WakeIn{ID: testkit.WolTarget, Old: true}); out.(WakeRep).Relayed != x.want {
			t.Errorf("%+v: %+v", x, out)
		}
	}
}

// Setelan lama dimuat apa adanya: peran penjaga menyala (seperti dulu, saat semua PC menuruti hub), dan bisa dimatikan.
func TestWolRelayDefaultOn(t *testing.T) {
	var c config.Config
	if err := json.Unmarshal([]byte(`{"id":"111222333","wakeOnLan":true}`), &c); err != nil || c.NoWolRelay || !c.WakeLAN {
		t.Fatalf("setelan lama: %+v %v", c, err)
	}
	for _, x := range []struct {
		key string
		off bool
		wol string
	}{{testkit.WolKey, false, WolRelay}, {testkit.WolKey, true, WolOff}, {"", false, WolRelay}} {
		m := proto.Msg{ID: testkit.WolTarget}
		WolRegister(&m, WolConf{Ring: OpenRing(x.key), Off: x.off}, testkit.WolMacs)
		if m.Wol != x.wol || (m.Sig != "") != (x.key != "") {
			t.Errorf("%+v: %+v", x, m)
		}
	}
}

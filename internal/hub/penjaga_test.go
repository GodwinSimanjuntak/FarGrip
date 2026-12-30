//go:build linux

package hub

// Penjaga di Linux (penjaga.go): tanda jaringan dari berkas kernel, memasangkan, dan perintah bangun dari hub sungguhan sampai
// paketnya dibaca dari soket UDP.

import (
	"bytes"
	"context"
	"encoding/binary"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"fargrip/internal/common"
	"fargrip/internal/helper"
	"fargrip/internal/proto"
	"fargrip/internal/testkit"
	"fargrip/internal/wake"

	"github.com/gorilla/websocket"
)

func nicOf(name, mac string, cidrs ...string) helper.GuardNIC {
	n := helper.GuardNIC{Name: name, Broadcast: true}
	n.Mac, _ = net.ParseMAC(mac)
	for _, c := range cidrs {
		ip, x, err := net.ParseCIDR(c)
		if err != nil {
			panic(err)
		}
		n.Addrs = append(n.Addrs, net.IPNet{IP: ip, Mask: x.Mask})
	}
	return n
}

// Raspberry Pi: kabel dan Wi-Fi di router yang sama, dan satu jaringan Docker.
const (
	piRoute = `Iface	Destination	Gateway 	Flags	RefCnt	Use	Metric	Mask		MTU	Window	IRTT
wlan0	00000000	0101A8C0	0003	0	0	600	00000000	0	0	0
eth0	00000000	0101A8C0	0003	0	0	100	00000000	0	0	0
docker0	000011AC	00000000	0001	0	0	0	0000FFFF	0	0	0
eth0	0001A8C0	00000000	0001	0	0	100	00FFFFFF	0	0	0
wlan0	0001A8C0	00000000	0001	0	0	600	00FFFFFF	0	0	0
`
	piARP = `IP address       HW type     Flags       HW address            Mask     Device
192.168.1.1      0x1         0x2         02:00:00:00:0a:01     *        eth0
192.168.1.23     0x1         0x2         02:00:00:00:0b:17     *        eth0
192.168.1.1      0x1         0x0         00:00:00:00:00:00     *        wlan0
`
	// OpenWrt: internet di wan, rumah di br-lan, VPN di wg0 (tanpa MAC)
	wrtRoute = `Iface	Destination	Gateway 	Flags	RefCnt	Use	Metric	Mask		MTU	Window	IRTT
wan	00000000	0100000A	0003	0	0	0	00000000	0	0	0
wan	0000000A	00000000	0001	0	0	0	00FFFFFF	0	0	0
br-lan	0001A8C0	00000000	0001	0	0	0	00FFFFFF	0	0	0
wg0	0009090A	00000000	0001	0	0	0	00FFFFFF	0	0	0
`
	wrtARP = `IP address       HW type     Flags       HW address            Mask     Device
10.0.0.1         0x1         0x2         02:00:00:00:0c:01     *        wan
192.168.1.50     0x1         0x2         02:00:00:00:0b:32     *        br-lan
`
)

// Jaringan yang dihitung penjaga sama dengan yang dihitung PC di sana, juga bila penjaganya router itu sendiri.
func TestGuardHomes(t *testing.T) {
	if binary.NativeEndian.Uint16([]byte{1, 0}) != 1 {
		t.Skip("contoh /proc/net/route-nya dari mesin little-endian")
	}
	pc := wake.HomeID(testNet("192.168.1.50", "192.168.1.1", 24), net.HardwareAddr{2, 0, 0, 0, 0x0a, 1}) // seperti HomeNow di Windows
	pi := []helper.GuardNIC{nicOf("eth0", "02:00:00:00:0d:01", "192.168.1.9/24"), nicOf("wlan0", "02:00:00:00:0d:02", "192.168.1.10/24"),
		nicOf("docker0", "02:42:00:00:00:01", "172.17.0.1/16")}
	homes, wait := helper.GuardHomes(pi, piRoute, piARP)
	if want := []string{pc, "02:00:00:00:0d:01 192.168.1.0/24", "02:00:00:00:0d:02 192.168.1.0/24", "02:42:00:00:00:01 172.17.0.0/16"}; !slices.Equal(homes, want) {
		t.Errorf("Raspberry Pi: %q, harusnya %q", homes, want)
	}
	if len(wait) != 1 || wait[0].Dev != "wlan0" || wait[0].Ip.String() != "192.168.1.1" {
		t.Errorf("gateway yang belum dikenal: %+v", wait)
	}

	// router dengan MAC br-lan 0a:01: PC di belakangnya menghitung pc
	wrt := []helper.GuardNIC{nicOf("eth0", "02:00:00:00:0a:00"), nicOf("br-lan", "02:00:00:00:0a:01", "192.168.1.1/24"),
		nicOf("wan", "02:00:00:00:0a:02", "10.0.0.7/24"), nicOf("wg0", "", "10.9.9.1/24"), nicOf("publik", "02:00:00:00:0a:03", "203.0.113.5/24")}
	homes, wait = helper.GuardHomes(wrt, wrtRoute, wrtARP)
	if want := []string{"02:00:00:00:0c:01 10.0.0.0/24", pc, "02:00:00:00:0a:02 10.0.0.0/24"}; !slices.Equal(homes, want) || len(wait) != 0 {
		t.Errorf("OpenWrt: %q (%v), harusnya %q", homes, wait, want)
	}
	if tag := wolRing[0].Tag(pc); wake.InNet(tag, wake.WolConf{Home: homes[0], Also: homes[1:], Ring: wake.OpenHalves(wolRing[0].Half())}.Tags()) != "same" {
		t.Error("tanda router tidak sama dengan tanda PC di belakangnya")
	}
	if homes, _ = helper.GuardHomes(nil, "", ""); len(homes) != 0 {
		t.Errorf("tanpa kartu jaringan: %q", homes)
	}
}

// Gateway bawaan di depan, lalu menurut metriknya: yang di belakang bisa terbuang di hub (guardTagMax).
func TestRouteGatewaysOrder(t *testing.T) {
	if binary.NativeEndian.Uint16([]byte{1, 0}) != 1 {
		t.Skip("contoh /proc/net/route-nya dari mesin little-endian")
	}
	const f = "\t0003\t0\t0\t"
	var got []string
	for _, g := range helper.RouteGateways("lan\t0000000A\t0201A8C0" + f + "0\t000000FF\n" +
		"wlan0\t00000000\t0102A8C0" + f + "600\t00000000\neth0\t00000000\t0101A8C0" + f + "100\t00000000\n") {
		got = append(got, g.Ip.String())
	}
	if want := []string{"192.168.1.1", "192.168.2.1", "192.168.1.2"}; !slices.Equal(got, want) {
		t.Errorf("urutan gateway: %q, harusnya %q", got, want)
	}
}

// Paket berangkat dari alamat kartunya masing-masing; itu yang memilih kartunya untuk 255.255.255.255.
func TestSendHopsFromEachAddress(t *testing.T) {
	udp, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer udp.Close()
	to := udp.LocalAddr().String()
	if n := helper.SendHops(testkit.WolMacs[:1], []helper.MagicHop{{From: net.IPv4(127, 0, 0, 2), To: to}, {From: net.IPv4(127, 0, 0, 3), To: to}}); n != 2 {
		t.Fatalf("%d paket terkirim, harusnya 2", n)
	}
	udp.SetReadDeadline(time.Now().Add(3 * time.Second))
	for _, want := range []string{"127.0.0.2", "127.0.0.3"} {
		_, from, err := udp.ReadFromUDP(make([]byte, 2000))
		if err != nil || from.IP.String() != want {
			t.Errorf("paket dari %v (%v), harusnya dari %s", from, err, want)
		}
	}
}

func TestGuardHops(t *testing.T) {
	got := helper.GuardHops([]helper.GuardNIC{nicOf("eth0", "02:00:00:00:0d:01", "192.168.1.9/24", "10.1.2.3/20"), {Name: "wg0", Addrs: nicOf("", "", "10.9.9.1/24").Addrs}})
	var s []string
	for _, h := range got {
		s = append(s, h.From.String()+">"+h.To)
	}
	if want := []string{"192.168.1.9>255.255.255.255:9", "192.168.1.9>192.168.1.255:9", "10.1.2.3>255.255.255.255:9", "10.1.2.3>10.1.15.255:9"}; !slices.Equal(s, want) {
		t.Errorf("tujuan paket: %q, harusnya %q", s, want)
	}
}

// ---------------- penjaga uji ----------------

type testGuard struct {
	*helper.Penjaga
	udp  *net.UDPConn
	home atomic.Value // []string
}

// newTestGuard = penjaga seperti di Linux, tetapi jaringannya tiruan dan paketnya dikirim ke soket UDP tes.
func newTestGuard(t *testing.T, homes ...string) *testGuard {
	t.Helper()
	udp, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { udp.Close() })
	g := &testGuard{udp: udp}
	g.home.Store(homes)
	hops := []helper.MagicHop{{From: net.IPv4(127, 0, 0, 1), To: udp.LocalAddr().String()}}
	g.Penjaga = &helper.Penjaga{Path: filepath.Join(t.TempDir(), "FarGrip", "penjaga.json"), Every: 20 * time.Millisecond, Unit: 10 * time.Millisecond,
		Homes: func() []string { return g.home.Load().([]string) }, Send: func(m []string) int { return helper.SendHops(m, hops) }}
	return g
}

func (g *testGuard) start(t *testing.T) {
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); g.Run(ctx) }()
	t.Cleanup(func() { stop(); <-done })
}

// packets membaca paket yang datang dalam d; hasilnya MAC yang dibangunkan.
func (g *testGuard) packets(t *testing.T, n int, d time.Duration) (macs []string) {
	t.Helper()
	g.udp.SetReadDeadline(time.Now().Add(d))
	for b := make([]byte, 2000); len(macs) < n; {
		k, err := g.udp.Read(b)
		if err != nil {
			break
		}
		if k != 102 || !bytes.Equal(b[:6], bytes.Repeat([]byte{0xFF}, 6)) || !bytes.Equal(b[6:102], bytes.Repeat(b[6:12], 16)) {
			t.Fatalf("bukan paket ajaib: %x", b[:k])
		}
		macs = append(macs, net.HardwareAddr(b[6:12]).String())
	}
	return macs
}

func (h *bangunHub) guardLink(tok, name, id string) string {
	return wake.PairLink(h.url, wake.PairRep{Code: h.code(tok, proto.WakerGuard, name, id), Kind: proto.WakerGuard}, append(slices.Clone(wolAlien), wolRing...))
}

func captureLog(t *testing.T) *testkit.LockedBuffer {
	var b testkit.LockedBuffer
	log.SetOutput(&b)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return &b
}

// ---------------- hub sungguhan ----------------

// Dipasangkan dengan tautan dari aplikasi, lalu membangunkan PC di jaringannya: langsung, dan sesudah jeda yang ditandatangani.
func TestPenjagaWakesPC(t *testing.T) {
	h := newBangunHub(t)
	tok := h.token(wakerMail)
	_, off := h.host(testkit.WolTarget, h.token(wakerMail), testkit.WolKey, testHome(2), testkit.WolMacs, false)
	off()
	g := newTestGuard(t, testHome(1))
	link := h.guardLink(tok, "Raspberry", "")
	if _, err := helper.PairGuard(g.Path, link); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(g.Path)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("berkas penjaga: %v %v", st, err)
	}
	if b, _ := os.ReadFile(g.Path); !strings.Contains(string(b), wolRing[0].Half()) || strings.Contains(string(b), testkit.WolKey) {
		t.Fatal("yang disimpan harus paruh pemeriksanya, bukan kuncinya")
	}
	if strings.Contains(h.seen.String(), wolRing[0].Half()[:32]) {
		t.Fatal("paruh kunci sampai ke hub")
	}
	if _, err := helper.PairGuard(g.Path, link); err == nil || !strings.Contains(err.Error(), "sudah dipakai") {
		t.Fatalf("tautan dipakai dua kali: %v", err)
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(g.Path), ".penjaga-*")); len(left) != 0 {
		t.Fatalf("berkas sementara tertinggal: %v", left)
	}

	g.start(t)
	h.until("penjaga online", func() bool { return h.rows(tok)["Raspberry"].Online })
	if _, r := h.wake("GET", tok, testkit.WolTarget, ""); r.Net == "same" {
		t.Fatalf("penjaga masih di jaringan lain: %+v", r)
	}
	g.home.Store([]string{testHome(1), testHome(2)}) // jaringannya bertambah: mendaftar lagi sendiri
	h.until("tanda baru sampai ke hub", func() bool {
		_, r := h.wake("GET", tok, testkit.WolTarget, "")
		return r.Net == "same" && len(r.Guards) == 1 && r.Guards[0].Name == "Raspberry"
	})
	if code, r := h.wake("POST", tok, testkit.WolTarget, ""); code != 200 || r.Net != "same" || r.Relayed != 1 {
		t.Fatalf("nyalakan: %d %+v", code, r)
	}
	if got := g.packets(t, 2, 3*time.Second); !slices.Equal(got, testkit.WolMacs) {
		t.Fatalf("paket untuk %v, harusnya %v", got, testkit.WolMacs)
	}

	// dengan jeda: dijawab langsung, dikirim sesudahnya
	h.rested()
	g.Gate.Mu.Lock()
	g.Gate.Last = time.Time{}
	g.Gate.Mu.Unlock()
	start := time.Now()
	sig := wolRing[0].SignLater(testkit.WolTarget, testTag(2), testkit.WolMacs, 1, start.Add(wake.WolSignFor))
	var out wake.WakeHub
	if code, err := proto.AcctDo("POST", h.url, "wake", map[string]any{"id": testkit.WolTarget, "sig": sig, "delay": 1}, tok, &out); err != nil || code != 200 || out.Relayed != 1 {
		t.Fatalf("dengan jeda: %d %v %+v", code, err, out)
	}
	if got := g.packets(t, 2, 4*time.Second); !slices.Equal(got, testkit.WolMacs) || time.Since(start) < time.Second {
		t.Fatalf("dengan jeda: paket untuk %v sesudah %v", got, time.Since(start))
	}
}

// Dikeluarkan, atau password akun diganti: penjaga mencatat sebabnya dan caranya, berhenti bertanya ke hub, dan jalan lagi
// sendiri sesudah dipasangkan ulang.
func TestPenjagaStopsWhenEnded(t *testing.T) {
	h := newBangunHub(t)
	tok := h.token(wakerMail)
	var dials atomic.Int32
	next := h.Handler()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ws/host" {
			dials.Add(1)
		}
		next.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	pair := func(g *testGuard, id string) {
		t.Helper()
		if _, err := helper.PairGuard(g.Path, strings.Replace(h.guardLink(tok, "Raspberry", id), h.url, srv.URL, 1)); err != nil {
			t.Fatal(err)
		}
		h.until("penjaga online", func() bool { return h.rows(tok)["Raspberry"].Online })
	}
	buf := captureLog(t)
	g := newTestGuard(t, testHome(1))
	g.start(t) // sebelum dipasangkan: menunggu
	h.until("menunggu dipasangkan", func() bool { return strings.Contains(buf.String(), "belum dipasangkan. Buat tautannya") })
	pair(g, "")

	for _, how := range []struct {
		end func(id string)
		say string
	}{
		{func(id string) {
			h.Accts.Mu.Lock()
			h.Accts.staleWakers(wakerMail)
			h.Accts.Mu.Unlock()
			h.dropGuards(wakerMail, "")
		}, "password akun FarGrip sudah diganti"},
		{func(id string) {
			h.do("POST", "/api/account/unpair", jar{bearer: tok}, map[string]string{"id": id})
		}, "sudah dikeluarkan dari akun"},
	} {
		id := h.rows(tok)["Raspberry"].ID
		how.end(id)
		h.until(how.say, func() bool {
			return strings.Contains(buf.String(), "berhenti menjaga: ") && strings.Contains(buf.String(), how.say)
		})
		if !strings.Contains(buf.String(), "lalu jalankan: "+helper.GuardPairCmd) {
			t.Fatalf("log tidak menyebut caranya: %s", buf.String())
		}
		n := dials.Load()
		time.Sleep(300 * time.Millisecond) // 30 kali jeda sambung ulang terpendek
		if dials.Load() != n {
			t.Fatalf("%s: masih bertanya ke hub", how.say)
		}
		if h.rows(tok)["Raspberry"].ID == "" {
			id = ""
		}
		pair(g, id)
	}

	// dipasangkan ulang selagi tersambung: kredensial lamanya diakhiri hub, dan itu bukan alasan untuk berhenti
	before := strings.Count(buf.String(), "berhenti menjaga")
	old, _ := helper.ReadGuardFile(g.Path)
	pair(g, old.ID)
	h.until("kredensial baru dipakai", func() bool {
		return strings.Count(buf.String(), "terhubung ke ") >= 4 && h.rows(tok)["Raspberry"].Online
	})
	if strings.Count(buf.String(), "berhenti menjaga") != before {
		t.Fatalf("berhenti walau baru dipasangkan ulang: %s", buf.String())
	}
}

// ---------------- hub tiruan ----------------

// Hub yang mengirim perintah sebelum "registered", lalu perintah yang tidak boleh dituruti dan pesan milik PC.
func TestPenjagaObeysOnlyTheRules(t *testing.T) {
	good := proto.Msg{T: "wol", SID: "sah", ID: testkit.WolTarget, Macs: testkit.WolMacs, Net: testTag(1)}
	good.Sig = wolRing[0].Sign(good.ID, good.Net, good.Macs, time.Time{})
	alter := func(sid string, f func(*proto.Msg)) proto.Msg {
		m := good
		m.SID = sid
		f(&m)
		return m
	}
	many := append(slices.Clone(testkit.WolMacs), "02:00:00:00:00:03", "02:00:00:00:00:04", "02:00:00:00:00:05")
	list := []proto.Msg{
		alter("palsu", func(m *proto.Msg) { m.Macs = []string{"02:00:00:00:00:99"} }),
		alter("tanpa", func(m *proto.Msg) { m.Sig = "" }),
		alter("banyak", func(m *proto.Msg) { m.Macs = many; m.Sig = wolRing[0].Sign(m.ID, m.Net, many, time.Time{}) }),
		alter("lain", func(m *proto.Msg) { m.Net = testTag(9); m.Sig = wolRing[0].Sign(m.ID, m.Net, m.Macs, time.Time{}) }),
		alter("jeda", func(m *proto.Msg) { m.Delay = 5 }), // jedanya tidak ditandatangani
		{T: "connect", SID: "sesi", ID: testkit.WolTarget, V: proto.PakeVersion, Mode: "ask"},
		{T: "acct-devs"},
		good,
		alter("cepat", func(*proto.Msg) {}),
	}
	var mu sync.Mutex
	got, reg := map[string]string{}, proto.Msg{}
	up := websocket.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		var m proto.Msg
		c.ReadJSON(&m)
		mu.Lock()
		reg = m
		mu.Unlock()
		for _, x := range list {
			c.WriteJSON(x)
		}
		c.WriteJSON(proto.Msg{T: "registered", ID: "123123123123", Name: "Uji", Wol: proto.WolGuard})
		for {
			var a proto.Msg
			if c.ReadJSON(&a) != nil {
				return
			}
			mu.Lock()
			got[a.SID] = a.T + " " + a.Reason
			mu.Unlock()
		}
	}))
	defer srv.Close()
	g := newTestGuard(t, testHome(1))
	os.MkdirAll(filepath.Dir(g.Path), 0o700)
	os.WriteFile(g.Path, []byte(`{"hub":"`+srv.URL+`","cred":"123123123123.x","keys":"`+wolRing[0].Half()+`"}`), 0o600)
	g.start(t)
	if m := g.packets(t, 3, 500*time.Millisecond); !slices.Equal(m, testkit.WolMacs) {
		t.Errorf("paket untuk %v, harusnya hanya %v", m, testkit.WolMacs)
	}
	mu.Lock()
	defer mu.Unlock()
	want := map[string]string{"palsu": "wol no", "tanpa": "wol no", "banyak": "wol no", "lain": "wol no", "jeda": "wol no", "sah": "wol same", "cepat": "wol no"}
	for sid, w := range want {
		if got[sid] != w {
			t.Errorf("perintah %q dijawab %q, harusnya %q", sid, got[sid], w)
		}
	}
	if len(got) != len(want) {
		t.Errorf("jawaban lain: %v", got)
	}
	if reg.Wol != proto.WolGuard || reg.Delay != wake.WolMaxDelay || reg.Token != "123123123123.x" || !slices.Equal(reg.Nets, []string{testTag(1)}) || reg.ID != "" || reg.Key != "" {
		t.Errorf("pendaftaran: %+v", reg)
	}
}

// Tautan yang salah ditolak sebelum kodenya habis.
func TestGuardLinkRejected(t *testing.T) {
	code, half := strings.Repeat("0a", 16), wolRing[0].Half()
	for link, want := range map[string]string{
		"https://hub.contoh/bangun#" + code:                                "untuk HP",
		"https://hub.contoh/bangun#" + code + "." + half + "." + half[:90]: "terpotong",
		"https://hub.contoh/bangun#" + code[:20]:                           "bukan tautan",
		"https://hub.contoh/bangun":                                        "bukan tautan",
		"https://hub.contoh/" + code + "." + half:                          "bukan tautan",
		"http://hub.contoh/bangun#" + code + "." + half:                    "https://",
		"ftp://hub.contoh/bangun#" + code + "." + half:                     "bukan tautan",
		"": "bukan tautan",
		" 'https://hub.contoh/bebas/bangun#" + code + "." + half + "'\r\n":             "",
		"http://127.0.0.1:8780/bangun#" + code + "." + half + "." + wolAlien[0].Half(): "",
	} {
		hub, c, keys, err := helper.ParseGuardLink(link)
		if want == "" {
			if err != nil || c != code || !strings.HasPrefix(keys, half) || strings.HasSuffix(hub, "/") || strings.Contains(hub, "bangun") {
				t.Errorf("%q: %q %q %v", link, hub, c, err)
			}
		} else if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, harusnya menyebut %q", link, err, want)
		}
	}
	dir := t.TempDir()
	if _, err := helper.PairGuard(filepath.Join(dir, "penjaga.json"), "https://hub.contoh/bangun#"+code); err == nil {
		t.Error("tautan HP diterima")
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Errorf("berkas dibuat untuk tautan yang ditolak: %v", left)
	}
}

// Penjaga yang sedang tersambung memakai pasangan baru tanpa menunggu hub mengakhiri yang lama.
func TestPenjagaSeesNewFile(t *testing.T) {
	h := newBangunHub(t)
	tok := h.token(wakerMail)
	g := newTestGuard(t, testHome(1))
	g.start(t)
	for _, name := range []string{"Pertama", "Kedua"} { // dua baris berbeda: kredensial "Pertama" tetap berlaku
		if _, err := helper.PairGuard(g.Path, h.guardLink(tok, name, "")); err != nil {
			t.Fatal(err)
		}
		h.until(name+" online", func() bool { return h.rows(tok)[name].Online })
	}
	h.until("yang lama dilepas", func() bool { return !h.rows(tok)["Pertama"].Online })
	if h.rows(tok)["Pertama"].Again {
		t.Fatal("kredensial lama ikut diakhiri, jadi tes ini tidak menguji berkasnya")
	}
}

// Satu perintah pasang untuk semua sistem: di OpenWrt data root ada di tempat yang dibaca layanannya.
func TestGuardPath(t *testing.T) {
	wrt := filepath.Join(t.TempDir(), "openwrt_release")
	os.WriteFile(wrt, nil, 0o644)
	for _, c := range []struct {
		xdg, release string
		root         bool
		want         string
	}{
		{"", wrt, true, "/etc/fargrip/penjaga.json"},
		{"/etc", wrt, true, "/etc/fargrip/penjaga.json"},  // pemasangan lama
		{"/etc", wrt, false, "/etc/fargrip/penjaga.json"}, // layanannya, sebagai nobody
		{"/data", wrt, true, "/data/fargrip/penjaga.json"},
		{"", wrt, false, "/rumah/.config/fargrip/penjaga.json"},
		{"", wrt + ".tidak-ada", true, "/rumah/.config/fargrip/penjaga.json"},
	} {
		t.Setenv("HOME", "/rumah")
		t.Setenv("XDG_CONFIG_HOME", c.xdg)
		if got, err := helper.GuardPath(c.release, c.root); err != nil || got != c.want {
			t.Errorf("%+v: %q %v", c, got, err)
		}
	}
	t.Setenv("HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	if got, err := helper.GuardPath(wrt, true); err != nil || got != "/etc/fargrip/penjaga.json" {
		t.Errorf("tanpa HOME: %q %v", got, err)
	}
	if _, err := helper.GuardPath(wrt, false); err == nil {
		t.Error("tanpa HOME dan bukan root: harus gagal")
	}
}

// Penjaga yang dipasangkan sebelum namanya berganti tetap memakai pasangannya, tanpa dipasangkan ulang, dan pemasangan ulangnya
// sampai ke layanan yang sedang jalan.
func TestGuardOldPairing(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	at := func() string {
		p, err := helper.GuardPath("/tidak-ada", false)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	fresh, old := filepath.Join(dir, "fargrip", "penjaga.json"), filepath.Join(dir, common.OldAppName, "penjaga.json")
	if at() != fresh {
		t.Errorf("tanpa pasangan: %s", at())
	}
	testkit.Tree(t, dir, map[string]string{common.OldAppName + "/penjaga.json": "{}"})
	if at() != old {
		t.Errorf("pasangan lama tidak dipakai: %s", at())
	}
	testkit.Tree(t, dir, map[string]string{"fargrip/penjaga.json": "{}"})
	if at() != fresh {
		t.Errorf("pasangan yang baru dikalahkan yang lama: %s", at())
	}
}

// Root memasangkan ulang di folder milik pengguna layanan: berkas barunya milik pengguna itu juga.
func TestPairAsRootKeepsOwner(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("hanya root yang bisa memberikan berkas ke pengguna lain")
	}
	h := newBangunHub(t)
	g := newTestGuard(t)
	dir := filepath.Dir(g.Path)
	os.MkdirAll(dir, 0o700)
	if err := os.Chown(dir, 65534, 65533); err != nil {
		t.Skipf("chown tidak diizinkan di mesin ini: %v", err)
	}
	if _, err := helper.PairGuard(g.Path, h.guardLink(h.token(wakerMail), "Router", "")); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(g.Path)
	if err != nil {
		t.Fatal(err)
	}
	if s := st.Sys().(*syscall.Stat_t); s.Uid != 65534 || s.Gid != 65533 || st.Mode().Perm() != 0o600 {
		t.Errorf("berkas milik %d:%d dengan izin %v", s.Uid, s.Gid, st.Mode())
	}
}

// Perintah di aplikasi, README, Dockerfile, dan log harus sama, dan panduannya tidak boleh kehilangan langkah yang pernah kurang.
func TestGuardGuides(t *testing.T) {
	testkit.InRepo(t)
	read := func(name string) string {
		b, err := testkit.ReadRepo(name)
		if err != nil {
			t.Fatal(err)
		}
		return strings.ReplaceAll(string(b), "\r\n", "\n")
	}
	readme, docker := read("README.md"), read("Dockerfile")
	prefix := "docker exec -i fargrip-penjaga "
	for _, c := range []struct{ name, text, want string }{
		{"aplikasi", read("web/shell.js"), `(link) => "` + helper.GuardPairAsk + ` '" + link + "'"`},
		{"README", readme, "\n" + helper.GuardPairCmd + "\n"},
		{"README, Docker", readme, "\n" + prefix + helper.GuardPairCmd + "\n"},
		{"README, OpenWrt", readme, "sebagai root:\n```\n" + helper.GuardPairCmd + "\n```\n"},
		{"README, firmware baru", readme, "\n/etc/rc.d/S99fargrip-penjaga\n"},
		{"README, sertifikat", readme, "pasang paket `ca-bundle`, lalu mulai ulang layanannya"},
		{"README, skrip init", readme, "\nSTART=99\n"},
		{"log di Docker", docker, `ENV BD_PENJAGA_AWALAN="` + prefix + `"`},
		{"Docker tanpa buildx", docker, "FROM --platform=${BUILDPLATFORM:-linux/amd64} "},
	} {
		if _, plans := os.Stat("rencana"); plans != nil && strings.HasPrefix(c.name, "README") {
			continue // README di salinan publik lain isinya (sumber.sh)
		}
		if !strings.Contains(c.text, c.want) {
			t.Errorf("%s: tidak ada %q", c.name, c.want)
		}
	}
}

// Berkas baru yang tidak bisa dibaca penjaga bukan berarti ia dikeluarkan: log tidak boleh menyuruh membuat tautan baru, dan
// begitu berkasnya terbaca ia jalan lagi.
func TestPenjagaUnreadableFile(t *testing.T) {
	h := newBangunHub(t)
	tok := h.token(wakerMail)
	buf := captureLog(t)
	g := newTestGuard(t, testHome(1))
	if _, err := helper.PairGuard(g.Path, h.guardLink(tok, "Router", "")); err != nil {
		t.Fatal(err)
	}
	g.start(t)
	h.until("penjaga online", func() bool { return h.rows(tok)["Router"].Online })
	other := filepath.Join(t.TempDir(), "penjaga.json")
	os.Remove(g.Path)
	os.Mkdir(g.Path, 0o700) // tidak bisa dibaca, juga oleh root
	if _, err := helper.PairGuard(other, h.guardLink(tok, "Router", h.rows(tok)["Router"].ID)); err != nil {
		t.Fatal(err)
	}
	h.until("masalah berkasnya dicatat", func() bool { return strings.Contains(buf.String(), "data penjaga tidak bisa dibaca") })
	if strings.Contains(buf.String(), "berhenti menjaga") {
		t.Fatalf("mengaku dikeluarkan: %s", buf.String())
	}
	os.Remove(g.Path)
	if err := os.Rename(other, g.Path); err != nil {
		t.Fatal(err)
	}
	h.until("online lagi", func() bool { return h.rows(tok)["Router"].Online })
}

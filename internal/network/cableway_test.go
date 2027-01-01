package network

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"fargrip/internal/proto"
	"fargrip/internal/relay"
	"fargrip/internal/testkit"

	"github.com/pion/turn/v5"
	"github.com/pion/webrtc/v4"
)

// stunStub menjawab pencarian alamat publik dengan alamat asal paketnya; asked menghitung yang datang.
func stunStub(t *testing.T, answer bool) (addr net.Addr, asked *atomic.Int32) {
	t.Helper()
	c, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	asked = &atomic.Int32{}
	go func() {
		b := make([]byte, 1500)
		for {
			n, from, err := c.ReadFrom(b)
			if err != nil {
				return
			}
			if asked.Add(1); n != 20 || !answer {
				continue
			}
			u := from.(*net.UDPAddr)
			out := append([]byte{1, 1, 0, 20}, b[4:20]...)
			out = append(out, 0x80, 0x22, 0, 3, 'u', 'j', 'i', 0) // SOFTWARE, dengan pengisi
			v := binary.BigEndian.AppendUint16([]byte{0, 0x20, 0, 8, 0, 1}, uint16(u.Port)^(stunCookie>>16))
			c.WriteTo(binary.BigEndian.AppendUint32(append(out, v...), binary.BigEndian.Uint32(u.IP.To4())^stunCookie), from)
		}
	}()
	return c.LocalAddr(), asked
}

// testCableway: kartu fisik 127.0.0.2, dan VPN 127.0.0.9 yang membawa semua lalu lintas bila full.
func testCableway(t *testing.T, full, internet bool) (*cableway, *atomic.Int32) {
	t.Helper()
	stun, asked := stunStub(t, internet)
	c := NewCableway(func() []NetIface {
		return []NetIface{NewNetIface("ProtonVPN", "ProtonVPN Tunnel", 53, testkit.Pfx("127.0.0.9/32")),
			NewNetIface("Ethernet", "Realtek PCIe GbE Family Controller", 6, testkit.Pfx("127.0.0.2/32"), testkit.Pfx("fe80::2/64")),
			NewNetIface("Tailscale", "Tailscale Tunnel", 53, testkit.Pfx("100.101.1.2/32"))}
	})
	c.route = func() netip.Addr {
		if full {
			return netip.MustParseAddr("127.0.0.9")
		}
		return netip.MustParseAddr("127.0.0.2")
	}
	c.servers = func(context.Context) []net.Addr { return []net.Addr{stun} }
	c.peerOK = func(ip net.IP) bool { return ip.IsLoopback() || relay.RelayPeerOK(ip) } // relay uji ada di 127.0.0.1
	t.Cleanup(c.close)
	return c, asked
}

func cableCall(t *testing.T, c *cableway, method string, body any) *cableWay {
	t.Helper()
	b, _ := json.Marshal(body)
	w := httptest.NewRecorder()
	c.ServeHTTP(w, httptest.NewRequest(method, "/api/local/jalan", bytes.NewReader(b)))
	var out *cableWay
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &out) != nil {
		t.Fatalf("%s: %d %s", method, w.Code, w.Body)
	}
	return out
}

// Jalan kabel hanya ada bila rute bawaannya milik VPN dan kartu fisiknya sampai ke internet.
func TestCablewayOnlyWhenNeeded(t *testing.T) {
	if from := loopbackSource(t, "127.0.0.2"); from != "127.0.0.2" {
		t.Skipf("TIDAK DIUJI: paket dari 127.0.0.2 terlihat berasal dari %s di mesin ini", from)
	}
	c, asked := testCableway(t, false, true)
	if w := cableCall(t, c, "GET", nil); w != nil || asked.Load() != 0 {
		t.Errorf("tanpa VPN penuh: %+v, %d pertanyaan STUN", w, asked.Load())
	}
	type post struct {
		ID  string            `json:"id"`
		Hub []proto.ICEServer `json:"hub"`
	}
	if w := cableCall(t, c, "POST", post{}); w != nil {
		t.Errorf("tanpa VPN penuh, kunci relay: %+v", w)
	}
	testkit.WaitFor(t, "server STUN dicari selagi VPN-nya belum ada", func() bool { return len(c.stunKnown()) == 1 })
	c, _ = testCableway(t, true, false)
	start := time.Now()
	if w := cableCall(t, c, "GET", nil); w == nil || w.ICE != nil || w.ID != "" || w.VPN != "Proton VPN" || time.Since(start) > 3*cableWait {
		t.Errorf("kabel ditutup VPN: %+v sesudah %v", w, time.Since(start))
	}
	c, _ = testCableway(t, true, true)
	w := cableCall(t, c, "GET", nil)
	if w == nil || w.ID == "" || w.LAN != "127.0.0.2" || w.WAN != "127.0.0.2" || w.Any != "127.0.0.9" || w.VPN != "Proton VPN" || len(w.ICE) != int(doorHub) {
		t.Fatalf("VPN penuh: %+v", w)
	}
	hub := []proto.ICEServer{{URLs: []string{"turn:36.86.1.2:3478?transport=udp", "turn:36.86.1.2:3478?transport=tcp"}, Username: "u", Credential: "p"}}
	if got := cableCall(t, c, "POST", post{w.ID, hub}); got == nil || len(got.ICE) != int(doors) || c.ways[w.ID].hub.URLs[0] != "36.86.1.2:3478" {
		t.Errorf("dengan relay hub: %+v", got)
	}
	if got := cableCall(t, c, "POST", post{w.ID, []proto.ICEServer{{URLs: []string{"stun:36.86.1.2:3478"}}}}); got == nil || len(got.ICE) != int(doorHub) {
		t.Errorf("tanpa relay hub: %+v", got)
	}
	// hub tidak bisa menyuruh aplikasi mengirim ke jaringan lokal atau ke port layanan lain
	for _, bad := range []string{"turn:192.168.1.1:3478?transport=udp", "turn:36.86.1.2:53?transport=udp", "turn:relay.contoh.id:3478?transport=udp",
		"turns:36.86.1.2:3478?transport=udp", "turn:36.86.1.2:3478?transport=tcp", "turn:[2001:db8::1]:3478?transport=udp", "turn:203.0.113.1:3478?transport=udp"} {
		if got := cableCall(t, c, "POST", post{w.ID, []proto.ICEServer{{URLs: []string{bad}, Username: "u", Credential: "p"}}}); got == nil || len(got.ICE) != int(doorHub) {
			t.Errorf("relay hub di %s diterima: %+v", bad, got)
		}
	}
	if got := cableCall(t, c, "POST", post{"bukan-jalan", hub}); got != nil {
		t.Errorf("jalan yang tidak dikenal: %+v", got)
	}
	// tiap sambungan punya jalan dan kuncinya sendiri, dan yang paling lama dilupakan
	other := cableCall(t, c, "GET", nil)
	if other.ID == w.ID || other.ICE[0].Credential == w.ICE[0].Credential || other.ICE[0].URLs[0] != w.ICE[0].URLs[0] {
		t.Errorf("jalan kedua sama dengan yang pertama: %+v", other)
	}
	for range cableKeep {
		cableCall(t, c, "GET", nil)
	}
	if got := cableCall(t, c, "POST", post{w.ID, hub}); got != nil || len(c.ways) != cableKeep {
		t.Errorf("jalan lama masih diingat: %+v, %d jalan", got, len(c.ways))
	}
	live := c.stunKnown()
	c.servers = func(ctx context.Context) []net.Addr { <-ctx.Done(); return nil } // DNS lewat VPN-nya tidak menjawab: alamat yang tadi langsung dipakai
	start = time.Now()
	if w = cableCall(t, c, "GET", nil); w == nil || w.LAN != "127.0.0.2" || time.Since(start) > cableWait*2/3 {
		t.Errorf("DNS tidak menjawab: %+v sesudah %v", w, time.Since(start))
	}
	// server STUN-nya pindah alamat sejak terakhir ditemukan
	c.mu.Lock()
	c.stun = []net.Addr{&net.UDPAddr{IP: net.IPv4(127, 0, 0, 77), Port: 9}}
	c.mu.Unlock()
	c.servers = func(context.Context) []net.Addr { return live }
	if w = cableCall(t, c, "GET", nil); w == nil || w.LAN != "127.0.0.2" {
		t.Errorf("server STUN pindah alamat: %+v", w)
	}
}

// Jaringannya berganti di tengah sesi, dan gambarnya berhenti sampai ini dijawab: lewat jembatan aplikasinya (Ask), dengan pemeriksaan yang sudah
// dimulai begitu rutenya berganti (Moved).
func TestCablewayHurry(t *testing.T) {
	if from := loopbackSource(t, "127.0.0.2"); from != "127.0.0.2" {
		t.Skipf("TIDAK DIUJI: paket dari 127.0.0.2 terlihat berasal dari %s di mesin ini", from)
	}
	ask := func(c *cableway, keys string) (w *cableWay, took time.Duration) {
		start := time.Now()
		w, _ = c.Ask(json.RawMessage(keys)).(*cableWay)
		return w, time.Since(start)
	}
	c, _ := testCableway(t, false, true)
	c.Moved()
	if w, _ := ask(c, "null"); w != nil || c.look != nil {
		t.Errorf("VPN-nya mati: %+v", w)
	}

	// VPN-nya menutup kabelnya: server STUN yang tadi menjawab sekarang diam, dan DNS-nya tidak ditunggu
	c, asked := testCableway(t, true, false)
	c.stun = c.servers(t.Context())
	c.servers = func(ctx context.Context) []net.Addr { <-ctx.Done(); return nil }
	if w, took := ask(c, ""); w == nil || w.ICE != nil || w.VPN != "Proton VPN" || took > cableSoon+150*time.Millisecond {
		t.Errorf("kabel ditutup: %+v sesudah %v", w, took)
	}
	done, before := make(chan struct{}), asked.Load()
	go func() { c.Moved(); close(done) }()
	testkit.WaitFor(t, "kartunya diperiksa begitu rutenya berganti", func() bool { return asked.Load() > before })
	time.Sleep(cableSoon / 2)
	if w, took := ask(c, "null"); w == nil || w.ICE != nil || took > cableSoon*3/4 {
		t.Errorf("pemeriksaan yang sedang jalan tidak dipakai: %+v sesudah %v", w, took)
	}
	<-done
	if n := asked.Load(); n-before > 3 {
		t.Errorf("diperiksa dua kali: %d pertanyaan", n-before)
	}
	// rutenya sudah berganti lagi: yang tadi tidak berlaku
	c.route = func() netip.Addr { return netip.MustParseAddr("100.101.1.2") }
	before = asked.Load()
	if w, _ := ask(c, "null"); w == nil || asked.Load() == before {
		t.Errorf("rute yang lain memakai hasil yang lama: %+v", w)
	}

	c, _ = testCableway(t, true, true)
	c.Moved()
	w, _ := ask(c, "null")
	if w == nil || w.LAN != "127.0.0.2" || len(w.ICE) != int(doorHub) {
		t.Fatalf("kabelnya terbuka: %+v", w)
	}
	if got, _ := ask(c, `{"id":"`+w.ID+`","hub":[{"urls":["turn:36.86.1.2:3478?transport=udp"],"username":"u","credential":"p"}]}`); got == nil || got.ID != w.ID || len(got.ICE) != int(doors) {
		t.Errorf("dengan relay hub: %+v", got)
	}
	if got, _ := ask(c, "[1]"); got != nil {
		t.Errorf("pertanyaan yang rusak dijawab: %+v", got)
	}
}

// Sesi sungguhan lewat pintu-pintu itu: pengontrolnya hanya boleh memakai relay (seperti iceTransportPolicy di web/app.js), dan PC yang
// diremote melihatnya sebagai alamat biasa.
func TestCablewaySession(t *testing.T) {
	if from := loopbackSource(t, "127.0.0.2"); from != "127.0.0.2" {
		t.Skipf("TIDAK DIUJI: paket dari 127.0.0.2 terlihat berasal dari %s di mesin ini", from)
	}
	c, _ := testCableway(t, true, true)
	way := c.open(false)
	if way == nil {
		t.Fatal("jalan kabel tidak ditemukan")
	}
	mk := func(conf webrtc.Configuration, ip string) *webrtc.PeerConnection {
		var se webrtc.SettingEngine
		se.SetIncludeLoopbackCandidate(true)
		se.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
		if ip != "" {
			conn, err := net.ListenPacket("udp4", ip+":0")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { conn.Close() })
			se.SetICEUDPMux(webrtc.NewICEUDPMux(nil, conn))
		}
		pc, err := webrtc.NewAPI(webrtc.WithSettingEngine(se)).NewPeerConnection(conf)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { pc.Close() })
		return pc
	}
	var ice []webrtc.ICEServer
	for _, s := range way.ICE {
		ice = append(ice, webrtc.ICEServer{URLs: s.URLs, Username: s.Username, Credential: s.Credential})
	}
	host := mk(webrtc.Configuration{}, "127.0.0.3")
	client := mk(webrtc.Configuration{ICEServers: ice, ICETransportPolicy: webrtc.ICETransportPolicyRelay}, "")
	got := make(chan string, 1)
	dc, err := host.CreateDataChannel("ctrl", nil)
	if err != nil {
		t.Fatal(err)
	}
	dc.OnOpen(func() { dc.SendText("halo") })
	client.OnDataChannel(func(d *webrtc.DataChannel) { d.OnMessage(func(m webrtc.DataChannelMessage) { got <- string(m.Data) }) })
	offer, err := host.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	hostCands := gatherCands(t, host, func() error { return host.SetLocalDescription(offer) })
	if err := client.SetRemoteDescription(offer); err != nil {
		t.Fatal(err)
	}
	answer, err := client.CreateAnswer(nil)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]int{}
	clientCands := gatherCands(t, client, func() error { return client.SetLocalDescription(answer) })
	if err := host.SetRemoteDescription(answer); err != nil {
		t.Fatal(err)
	}
	for _, cand := range hostCands {
		client.AddICECandidate(cand.ToJSON())
	}
	for _, cand := range clientCands {
		seen[cand.Typ.String()+" "+cand.Address]++
		if ci := cand.ToJSON(); cand.Address != way.Any { // seperti wayCand di web/app.js
			ci.Candidate = strings.Replace(ci.Candidate, "typ relay", "typ srflx", 1)
			host.AddICECandidate(ci)
		}
	}
	if seen["relay 127.0.0.2"] != 2 || seen["relay 127.0.0.9"] != 1 || len(seen) != 2 {
		t.Fatalf("kandidat pengontrol: %v, harusnya dua di kartu fisik dan satu di rute bawaan", seen)
	}
	select {
	case m := <-got:
		if m != "halo" {
			t.Errorf("sampai sebagai %q", m)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("tidak tersambung lewat jalan kabel")
	}
	pair, err := host.SCTP().Transport().ICETransport().GetSelectedCandidatePair()
	if err != nil || pair == nil || pair.Remote.Address != way.LAN {
		t.Errorf("jalurnya %v (%v), harusnya ke kartu fisik pengontrol", pair, err)
	}
}

// Pintu yang mengikuti rute Windows diam dulu, dan kunci yang salah ditolak.
func TestCablewayDoors(t *testing.T) {
	if from := loopbackSource(t, "127.0.0.2"); from != "127.0.0.2" {
		t.Skipf("TIDAK DIUJI: paket dari 127.0.0.2 terlihat berasal dari %s di mesin ini", from)
	}
	c, _ := testCableway(t, true, true)
	r := testRelay(t, true)
	hub := r.Creds("c-uji")
	first := c.open(false)
	if first == nil || first.ID == "" {
		t.Fatal("jalan kabel tidak ditemukan")
	}
	way := c.relay(first.ID, []proto.ICEServer{hub})
	// jalan lain yang tidak diberi kunci relay hub: pintu hub-nya tertutup, dan itu tidak mengganggu yang pertama
	if bare := c.open(false); bare == nil {
		t.Fatal("jalan kedua tidak ditemukan")
	} else if _, err := dialDoor(t, way.ICE[doorHub].URLs[0], bare.ID, bare.ICE[0].Credential); err == nil {
		t.Error("pintu relay hub terbuka untuk jalan yang tidak punya kuncinya")
	}
	dial := func(d cableDoor, pass string) (net.PacketConn, error) {
		return dialDoor(t, way.ICE[d].URLs[0], way.ICE[d].Username, pass)
	}
	if _, err := dial(doorLAN, "salah"); err == nil {
		t.Error("kunci yang salah diterima")
	}
	target, err := net.ListenPacket("udp4", "127.0.0.3:0")
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	for d, want := range map[cableDoor]string{doorLAN: "127.0.0.2", doorWAN: "127.0.0.2", doorHub: "127.0.0.1", doorAny: "127.0.0.9"} {
		start := time.Now()
		conn, err := dial(d, way.ICE[d].Credential)
		if err != nil {
			t.Fatalf("pintu %d: %v", d, err)
		}
		if ip := conn.LocalAddr().(*net.UDPAddr).IP.String(); ip != want {
			t.Errorf("pintu %d mengumumkan %s, harusnya %s", d, ip, want)
		}
		buf, check := make([]byte, 64), testkit.IcePacket(true) // pemeriksaan ICE: relay hub tidak meneruskan yang lain ke tujuan yang belum menjawab
		check[19] = byte(d)
		for { // izin relay dibuat sambil jalan, dan doorAny diam dulu: dikirim berulang
			conn.WriteTo(check, target.LocalAddr())
			target.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
			if n, from, err := target.ReadFrom(buf); err == nil && n == len(check) && buf[19] == byte(d) {
				if took := time.Since(start); (took >= cableQuiet) != (d == doorAny) {
					t.Errorf("pintu %d: paket pertama keluar sesudah %v", d, took)
				}
				if d == doorLAN && from.(*net.UDPAddr).IP.String() != "127.0.0.2" {
					t.Errorf("keluar dari %s, bukan dari kartu fisiknya", from)
				}
				break
			}
			if time.Since(start) > 10*time.Second {
				t.Fatalf("pintu %d: tidak ada paket yang keluar", d)
			}
		}
		conn.Close()
	}
}

// Pintu yang ikut rute Windows hanya membawa kiriman ke dalam jaringan pribadi atau VPN, tidak pernah ke alamat internet.
func TestTunnelConnDestinations(t *testing.T) {
	ifs := []NetIface{NewNetIface("Ethernet", "Realtek PCIe GbE Family Controller", 6, testkit.Pfx("192.168.1.5/24")),
		NewNetIface("Tailscale", "Tailscale Tunnel", 53, testkit.Pfx("100.101.1.2/32")),
		NewNetIface("Hamachi", "LogMeIn Hamachi Virtual Ethernet Adapter", 6, testkit.Pfx("25.10.1.2/8"))}
	for a, want := range map[string]bool{"100.90.1.2": true, "10.8.0.6": true, "192.168.1.9": true, "172.16.5.4": true, "25.99.1.1": true,
		"fd7a:115c:a1e0::9": true, "169.254.3.4": true, "127.0.0.3": true,
		"36.86.1.2": false, "8.8.8.8": false, "26.1.2.3": false, "2001:db8::1": false, "": false, "bukan-alamat.local": false} {
		if got := insideTunnel(a, ifs); got != want {
			t.Errorf("%q: di dalam jaringan pribadi %v, harusnya %v", a, got, want)
		}
	}
	out, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	in, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	c := tunnelConn{out, ifs, time.Now().Add(time.Hour)}
	// selama masih diam: data dibuang, dan pemeriksaan jalur diganti indikasi STUN yang hanya membangunkan jaringannya
	check := append([]byte{0, 1, 0, 8}, make([]byte, 24)...)
	for _, b := range [][]byte{[]byte("dini"), check} {
		if n, err := c.WriteTo(b, in.LocalAddr()); n != len(b) || err != nil {
			t.Errorf("kiriman selama masih diam: %d, %v", n, err)
		}
	}
	in.SetReadDeadline(time.Now().Add(5 * time.Second))
	warm := make([]byte, 64)
	if n, _, err := in.ReadFrom(warm); err != nil || n != 20 || warm[0] != 0 || warm[1] != 0x11 {
		t.Errorf("selama masih diam yang keluar: % x, %v", warm[:n], err)
	}
	c.from = time.Time{}
	// alamat internet: dibuang tanpa galat, dan tidak ada yang keluar (TEST-NET-3 tidak pernah dijawab, jadi dilihat dari soketnya sendiri)
	if n, err := c.WriteTo([]byte("x"), &net.UDPAddr{IP: net.IPv4(203, 0, 113, 9), Port: 9}); n != 1 || err != nil {
		t.Errorf("kiriman ke alamat internet: %d, %v", n, err)
	}
	if n, err := c.WriteTo([]byte("ya"), in.LocalAddr()); n != 2 || err != nil {
		t.Fatalf("kiriman ke alamat lokal: %d, %v", n, err)
	}
	in.SetReadDeadline(time.Now().Add(5 * time.Second))
	buf := make([]byte, 8)
	if n, _, err := in.ReadFrom(buf); err != nil || string(buf[:n]) != "ya" {
		t.Errorf("kiriman ke alamat lokal tidak sampai: %q, %v", buf[:n], err)
	}
}

// sentPC mencatat tujuan tiap kiriman.
type sentPC struct {
	net.PacketConn
	to []string
}

func (p *sentPC) WriteTo(b []byte, to net.Addr) (int, error) {
	p.to = append(p.to, to.String())
	return len(b), nil
}

// Lewat pintu relay hub, kiriman ke alamat yang ditolak hub dibuang di sini, tanpa bertanya ke hub. Dan hub yang tidak menjawab lewat kartu
// itu tidak menahan pintunya lebih lama dari cableHub.
func TestHubDoorStaysResponsive(t *testing.T) {
	rec := &sentPC{}
	h := &hubConn{PacketConn: rec, peerOK: relay.RelayPeerOK}
	for _, a := range []string{"192.168.1.9:5000", "100.90.1.2:5000", "36.86.1.2:5000", "10.8.0.6:5000", "140.213.1.2:6000", "127.0.0.1:7"} {
		if n, err := h.WriteTo([]byte("x"), net.UDPAddrFromAddrPort(netip.MustParseAddrPort(a))); n != 1 || err != nil {
			t.Errorf("kiriman ke %s: %d, %v", a, n, err)
		}
	}
	if want := []string{"36.86.1.2:5000", "140.213.1.2:6000"}; !slices.Equal(rec.to, want) {
		t.Errorf("yang diteruskan ke hub: %v, harusnya %v", rec.to, want)
	}

	silent, err := net.ListenPacket("udp4", "127.0.0.1:0") // menerima, tidak pernah menjawab
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	card, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	got, err := relayVia(card, proto.ICEServer{URLs: []string{silent.LocalAddr().String()}, Username: "u", Credential: "p"}, relay.RelayPeerOK)
	card.Close() // seperti pemanggilnya
	if took := time.Since(start); got != nil || err == nil || took < cableHub || took > cableHub+time.Second {
		t.Errorf("relay yang diam: %v, %v, sesudah %v", got, err, took)
	}
}

// dialDoor meminta satu relay di pintu url.
func dialDoor(t *testing.T, url, user, pass string) (net.PacketConn, error) {
	t.Helper()
	conn, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	at := strings.TrimSuffix(strings.TrimPrefix(url, "turn:"), "?transport=udp")
	cl, err := turn.NewClient(&turn.ClientConfig{TURNServerAddr: at, Conn: conn, Username: user, Password: pass, LoggerFactory: quietPion})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cl.Close(); conn.Close() })
	if err := cl.Listen(); err != nil {
		t.Fatal(err)
	}
	return cl.Allocate()
}

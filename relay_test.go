package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/pion/turn/v5"
	"github.com/pion/webrtc/v4"
)

// testRelay = relay bawaan di 127.0.0.1. loopback = izinkan tujuan loopback (dua peer uji di mesin ini);
// tanpa itu aturan tujuan sama dengan di VPS.
func testRelay(t *testing.T, loopback bool) *relayServer {
	return testRelayAt(t, "127.0.0.1", loopback)
}

// testRelayAt: ip = alamat relay yang diumumkan ke client.
func testRelayAt(t *testing.T, ip string, loopback bool) *relayServer {
	t.Helper()
	c := relayConfig{Listen: "127.0.0.1:0", IP: ip, Ports: "51000-51999"}
	if loopback {
		c.allowPeer = func(ip net.IP) bool { return ip.IsLoopback() || relayPeerOK(ip) }
	}
	r, err := startRelay(c)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	return r
}

// relayAddr = alamat server relay uji dari URL-nya; relay uji selalu mendengar di 127.0.0.1, apa pun IP yang
// diumumkannya.
func relayAddr(u string) string {
	s, _, _ := strings.Cut(strings.TrimPrefix(u, "turn:"), "?")
	_, port, _ := net.SplitHostPort(s)
	return net.JoinHostPort("127.0.0.1", port)
}

// relayAllocate meminta satu alokasi lewat UDP dengan kunci user/pass.
func relayAllocate(t *testing.T, r *relayServer, user, pass string) (net.PacketConn, error) {
	t.Helper()
	conn, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := relayAddr(r.urls[0])
	c, err := turn.NewClient(&turn.ClientConfig{STUNServerAddr: addr, TURNServerAddr: addr, Conn: conn,
		Username: user, Password: pass, Realm: relayRealm})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close(); conn.Close() })
	if err := c.Listen(); err != nil {
		t.Fatal(err)
	}
	return c.Allocate()
}

func TestRelayPeerRules(t *testing.T) {
	for ip, want := range map[string]bool{
		"1.1.1.1": true, "8.8.8.8": true, "36.86.1.2": true,
		"192.0.2.2": false, "198.51.100.9": false, "203.0.113.7": false, // dokumentasi (TEST-NET)
		"10.1.2.3": false, "172.20.0.1": false, "192.168.1.9": false, "127.0.0.1": false, "100.101.102.103": false,
		"169.254.169.254": false, "224.0.0.251": false, "255.255.255.255": false, "0.0.0.0": false, "2001:db8::1": false,
	} {
		if relayPeerOK(net.ParseIP(ip)) != want {
			t.Errorf("relayPeerOK(%s) = %v", ip, !want)
		}
	}
	r := &relayServer{ip: net.ParseIP("36.86.1.5").To4(), minPort: 50000, maxPort: 50999, allowPeer: relayPeerOK}
	for _, c := range []struct {
		ip   string
		port int
		want bool
	}{
		{"36.86.1.5", 50010, true}, // relay lain di VPS ini (dua sisi sama-sama lewat relay)
		{"36.86.1.5", 22, false},   // SSH VPS sendiri
		{"36.86.1.5", 8780, false}, // hub
		{"1.1.1.1", 22, true},      // PC lain di internet: port berapa pun
		{"10.0.0.1", 50010, false},
	} {
		if got := r.peerAddrOK(net.ParseIP(c.ip), c.port); got != c.want {
			t.Errorf("peerAddrOK(%s:%d) = %v", c.ip, c.port, got)
		}
	}
	for s, ok := range map[string]bool{"50000-50999": true, " 49152 - 65535 ": true, "50000": false, "80-90": false,
		"60000-50000": false, "50000-70000": false, "a-b": false} {
		if _, _, err := parseRelayPorts(s); (err == nil) != ok {
			t.Errorf("parseRelayPorts(%q): %v", s, err)
		}
	}
}

func TestCleanRelayICE(t *testing.T) {
	in := []ICEServer{
		{URLs: []string{"http://jahat.contoh"}},
		{URLs: []string{"turn:203.0.113.5:3478?transport=udp", "turn:203.0.113.5:3478?transport=tcp"}, Username: "1:c", Credential: "k"},
		{URLs: []string{"stun:stun.contoh:3478"}},
		{URLs: []string{"turns:relay.contoh:443"}},
		{URLs: []string{"turn:x:1"}},
		{},
	}
	out := cleanRelayICE(in)
	if len(out) != 2 || out[0].Username != "1:c" || out[1].URLs[0] != "turns:relay.contoh:443" {
		t.Fatalf("hasil saringan: %+v", out)
	}
}

func TestRelayCredentialsQuotaAndDestinations(t *testing.T) {
	r := testRelay(t, false)
	good := r.creds("c-uji")
	if _, err := relayAllocate(t, r, good.Username, "kunci-salah"); err == nil {
		t.Fatal("kunci salah diterima")
	}
	old, oldPw, _ := turn.GenerateLongTermTURNRESTCredentials(r.secret, "c-lama", -time.Minute)
	if _, err := relayAllocate(t, r, old, oldPw); err == nil {
		t.Fatal("kunci kedaluwarsa diterima")
	}
	other, otherPw, _ := turn.GenerateLongTermTURNRESTCredentials("rahasia-hub-lain", "c-uji", time.Hour)
	if _, err := relayAllocate(t, r, other, otherPw); err == nil {
		t.Fatal("kunci dari rahasia lain diterima")
	}
	if _, err := relayAllocate(t, r, good.Username, good.Credential); err != nil {
		t.Fatalf("kunci benar ditolak: %v", err)
	}
	// kuota per kunci: satu sudah dipakai di atas
	for i := 1; i < relayPerUser; i++ {
		if _, err := relayAllocate(t, r, good.Username, good.Credential); err != nil {
			t.Fatalf("alokasi ke-%d ditolak: %v", i+1, err)
		}
	}
	if _, err := relayAllocate(t, r, good.Username, good.Credential); err == nil {
		t.Fatalf("kuota %d alokasi per kunci tidak berlaku", relayPerUser)
	}
	host := r.creds("h-uji")
	if _, err := relayAllocate(t, r, host.Username, host.Credential); err != nil {
		t.Fatalf("kunci sesi lain ikut terkena kuota: %v", err)
	}
}

// Pengontrol dengan tiga kartu jaringan yang meminjamkan mikrofon dan kameranya: sesi layarnya, sambungan pinjamannya, dan pengganti
// sambungan itu selagi yang lama belum dilepas. Semuanya memakai kunci sesi yang sama.
func TestRelayRoomForLending(t *testing.T) {
	r := testRelay(t, false)
	c := r.creds("c-uji")
	const cards, transports, connections = 3, 2, 3
	for i := range cards * transports * connections {
		if _, err := relayAllocate(t, r, c.Username, c.Credential); err != nil {
			t.Fatalf("alokasi ke-%d ditolak: %v", i+1, err)
		}
	}
}

// icePacket = pesan ICE; signed = dengan MESSAGE-INTEGRITY, seperti dari browser dan FarGrip. Yang tidak: jawaban server STUN umum.
func icePacket(signed bool) []byte {
	p := []byte{0, 1, 0, 0, 0x21, 0x12, 0xA4, 0x42, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12}
	p = append(p, 0x80, 0x22, 0, 3, 'u', 'j', 'i', 0) // SOFTWARE, panjangnya bukan kelipatan 4
	if signed {
		p = append(append(p, 0, 8, 0, 20), make([]byte, 20)...)
	}
	p[3] = byte(len(p) - 20)
	return p
}

var dtlsPacket = []byte{22, 254, 253, 0, 0, 'i', 's', 'i'}

// relayPair = satu alokasi dan satu tujuan di loopback. to dan from mengirim p beberapa kali dan mengembalikan apakah ada yang sampai.
func relayPair(t *testing.T, r *relayServer) (to, from func(p []byte) bool) {
	t.Helper()
	c := r.creds("c-uji")
	relay, err := relayAllocate(t, r, c.Username, c.Credential)
	if err != nil {
		t.Fatal(err)
	}
	peer, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { peer.Close() })
	try := func(a, b net.PacketConn, dst net.Addr) func([]byte) bool {
		return func(p []byte) bool {
			got := make(chan bool, 1)
			go func() {
				buf := make([]byte, 256)
				b.SetReadDeadline(time.Now().Add(400 * time.Millisecond))
				for {
					n, _, err := b.ReadFrom(buf)
					if err != nil || bytes.Equal(buf[:n], p) {
						got <- err == nil
						return
					}
				}
			}()
			for range 8 { // izin relay dibuat sambil jalan, dan paket pertama bisa mendahuluinya
				a.WriteTo(p, dst)
				time.Sleep(20 * time.Millisecond)
			}
			return <-got
		}
	}
	// alamat relay diumumkan sebagai 127.0.0.2 (testRelayAt), tetapi port-nya mendengar di semua alamat mesin ini
	_, port, _ := net.SplitHostPort(relay.LocalAddr().String())
	n, _ := strconv.Atoi(port)
	return try(relay, peer, peer.LocalAddr()), try(peer, relay, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: n})
}

// Relay tidak meneruskan ke jaringan dalam VPS (di sini: loopback 127.0.0.1; relay mengumumkan 127.0.0.2 supaya
// aturan "IP VPS sendiri hanya port relay" tidak ikut menahan). Kontrol: relay yang mengizinkan loopback memang
// meneruskan paket yang sama, jadi uji ini bisa melihat paket yang lolos.
func TestRelayDestinations(t *testing.T) {
	for _, allow := range []bool{true, false} {
		to, _ := relayPair(t, testRelayAt(t, "127.0.0.2", allow))
		if got := to(icePacket(true)); got != allow {
			t.Errorf("tujuan loopback diizinkan=%v: paket sampai=%v", allow, got)
		}
	}
}

// Relay bukan proxy UDP: hanya sambungan WebRTC yang lewat, dan isinya baru sesudah tujuannya menjawab dengan pesan ICE yang
// bertanda tangan.
func TestRelayOnlyWebRTC(t *testing.T) {
	to, from := relayPair(t, testRelayAt(t, "127.0.0.2", true))
	for name, p := range map[string][]byte{"bukan WebRTC": []byte("tembus?"), "DTLS": dtlsPacket, "STUN tanpa tanda tangan": icePacket(false)} {
		if to(p) {
			t.Errorf("%s sampai ke tujuan yang belum menjawab", name)
		}
		if from(p) {
			t.Errorf("%s dari tujuan yang belum menjawab diteruskan", name)
		}
	}
	if to(dtlsPacket) {
		t.Error("jawaban STUN tanpa tanda tangan membuka jalan")
	}
	if !to(icePacket(true)) || !from(icePacket(true)) {
		t.Fatal("pesan ICE tidak diteruskan")
	}
	if !to(dtlsPacket) || !from(dtlsPacket) || !to(icePacket(false)) {
		t.Error("isi sesi ditahan sesudah tujuannya menjawab")
	}
	if to([]byte("tembus?")) || from([]byte("tembus?")) {
		t.Error("yang bukan WebRTC lewat sesudah tujuannya menjawab")
	}
}

// Yang tidak pernah menjawab tidak bisa dibanjiri, dan satu alokasi tidak bisa mengetuk alamat sebanyak-banyaknya.
func TestRelayKnocks(t *testing.T) {
	fresh := func() *relayConn {
		return &relayConn{peers: map[netip.AddrPort]*relayPeer{}, ips: map[netip.Addr]bool{}}
	}
	at := func(i int) *net.UDPAddr { return &net.UDPAddr{IP: net.IPv4(36, 86, 1, byte(i)), Port: 9} }
	may := func(c *relayConn, p []byte, a *net.UDPAddr, out bool) bool { ok, _ := c.may(p, a, out); return ok }
	c := fresh()
	for i := range relayPeers * 2 { // orang luar yang mengirimi port relay tidak memenuhi catatannya
		if may(c, icePacket(true), &net.UDPAddr{IP: net.IPv4(140, 213, 9, 9), Port: 1000 + i}, false) || len(c.peers) > 0 {
			t.Fatal("paket dari alamat yang tidak diizinkan diterima")
		}
	}
	n := 0
	for range relayKnocks * 2 {
		if may(c, icePacket(true), at(1), true) {
			n++
		}
	}
	if n != relayKnocks {
		t.Errorf("%d paket ke yang tidak menjawab, batasnya %d", n, relayKnocks)
	}
	if !may(c, icePacket(true), at(1), false) || !may(c, dtlsPacket, at(1), true) {
		t.Error("tujuan yang menjawab belakangan tetap ditahan")
	}
	for i := range relayPeers * 2 {
		if ok := may(c, icePacket(true), at(2+i), true); ok != (i < relayPeers-1) {
			t.Fatalf("tujuan ke-%d: %v", i+2, ok)
		}
	}
	if !may(c, dtlsPacket, &net.UDPAddr{IP: net.IPv4(36, 86, 1, 1).To4(), Port: 9}, true) {
		t.Error("alamat yang sama dalam bentuk 4 byte dianggap tujuan lain")
	}
	// NAT di sisi sana memakai port lain daripada yang disebut kandidatnya
	c = fresh()
	c.ips[netip.MustParseAddr("36.86.1.1")] = true
	nat := &net.UDPAddr{IP: at(1).IP, Port: 40000}
	if may(c, dtlsPacket, nat, false) || !may(c, icePacket(true), nat, false) || !may(c, dtlsPacket, nat, true) {
		t.Error("port yang diganti NAT tidak dikenali")
	}
}

// Pemeriksaan dari sisi sana yang datang sebelum pemilik port relay mengirim apa pun tidak hilang: browser meminta izinnya dulu dan
// baru memeriksanya belakangan, sedangkan PC di sana menyerah sesudah delapan kali.
func TestRelayEarlyCheckFromPeer(t *testing.T) {
	r := testRelayAt(t, "127.0.0.2", true)
	k := r.creds("c-uji")
	conn, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	addr := relayAddr(r.urls[0])
	c, err := turn.NewClient(&turn.ClientConfig{STUNServerAddr: addr, TURNServerAddr: addr, Conn: conn, Username: k.Username, Password: k.Credential, Realm: relayRealm})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.Listen()
	relay, err := c.Allocate()
	if err != nil {
		t.Fatal(err)
	}
	peer, _ := net.ListenPacket("udp4", "127.0.0.1:0")
	defer peer.Close()
	_, port, _ := net.SplitHostPort(relay.LocalAddr().String())
	n, _ := strconv.Atoi(port)
	check := func() bool {
		peer.WriteTo(icePacket(true), &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: n})
		relay.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
		_, _, err := relay.ReadFrom(make([]byte, 100))
		return err == nil
	}
	if check() {
		t.Fatal("alamat yang belum diizinkan bisa mengirim")
	}
	if err := c.CreatePermission(peer.LocalAddr()); err != nil {
		t.Fatal(err)
	}
	if !check() {
		t.Error("pemeriksaan pertama dari sisi sana hilang")
	}
}

// Melepas relaynya lalu membukanya lagi tidak mengembalikan jatah yang sudah dipakai.
func TestRelayLimitsOutliveAllocations(t *testing.T) {
	r := testRelay(t, false)
	src := &net.UDPAddr{IP: net.IPv4(36, 86, 1, 2)}
	open := func(port int) *relayConn {
		c := &relayConn{r: r, port: port}
		r.mu.Lock()
		r.conns[port] = c
		r.mu.Unlock()
		r.created(src, nil, "", "c-uji", "", &net.UDPAddr{Port: port}, 0)
		return c
	}
	n, bytes := 0, 0
	for round := range 5 {
		c := open(round + 1)
		for range relayKnockUp {
			if r.take(c, 100, true) {
				n++
			}
		}
		for r.take(c, 1200, false) {
			bytes += 1200
		}
		r.deleted(src, nil, "", "c-uji", "")
	}
	if n > relayKnockUp+relayKnockHz {
		t.Errorf("%d paket ke tujuan yang tidak menjawab dalam lima alokasi, batasnya %d", n, relayKnockUp)
	}
	if most := relaySessMbps * 1e6 / 8; float64(bytes) > most*1.3 {
		t.Errorf("%d byte dalam lima alokasi, cadangan satu sesi %.0f", bytes, most)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.tidied = (time.Time{}); r.sess["uji"] == nil || r.sess["uji"].n != 0 {
		t.Fatal("batas sesi yang baru dilepas hilang")
	}
	r.tidy(time.Now().Add(2 * time.Minute))
	if left := len(r.sess) + len(r.addrs) + len(r.knocks); left != 0 {
		t.Errorf("%d batas yang sudah terisi lagi tertinggal", left)
	}
}

// Port relay hampir habis: satu alamat tidak bisa menahan sisanya.
func TestRelayPortsNearlyGone(t *testing.T) {
	r := testRelay(t, false)
	src := &net.UDPAddr{IP: net.IPv4(36, 86, 1, 2)}
	r.perIP["36.86.1.2"] = relayBusy
	if !r.quota("c-uji", "", src) {
		t.Fatal("ditolak selagi port-nya masih banyak")
	}
	for i := range 750 {
		r.conns[i] = &relayConn{}
	}
	if r.quota("c-uji", "", src) || !r.quota("c-uji", "", &net.UDPAddr{IP: net.IPv4(36, 86, 1, 3)}) {
		t.Error("port yang hampir habis tidak dibagi")
	}
}

// Kunci relay tanpa sesi di hub tidak bisa membuka relay, kecuali sesi itu masih memakainya.
func TestRelayKeyNeedsSession(t *testing.T) {
	var live atomic.Bool
	r, err := startRelay(relayConfig{Listen: "127.0.0.1:0", IP: "127.0.0.1", Ports: "51000-51999",
		alive: func(sid string) bool { return sid == "uji" && live.Load() }})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	h, c := r.creds("h-uji"), r.creds("c-uji")
	if _, err := relayAllocate(t, r, h.Username, h.Credential); err == nil {
		t.Fatal("kunci tanpa sesi diterima")
	}
	live.Store(true)
	a, err := relayAllocate(t, r, h.Username, h.Credential)
	if err != nil {
		t.Fatalf("kunci sesi yang hidup ditolak: %v", err)
	}
	other := r.creds("h-lain")
	if _, err := relayAllocate(t, r, other.Username, other.Credential); err == nil {
		t.Fatal("kunci sesi lain ikut diterima")
	}
	live.Store(false) // sambungan ke hub putus selagi sesinya jalan lewat relay
	b, err := relayAllocate(t, r, c.Username, c.Credential)
	if err != nil {
		t.Fatalf("sisi lain sesi yang masih memakai relay ditolak: %v", err)
	}
	a.Close()
	b.Close()
	for i := 0; ; i++ {
		r.mu.Lock()
		left := len(r.conns) + len(r.perUser) + len(r.perIP)
		r.mu.Unlock()
		if left == 0 {
			break
		}
		if i > 100 {
			t.Fatalf("catatan alokasi yang sudah ditutup tertinggal: %d", left)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := relayAllocate(t, r, c.Username, c.Credential); err == nil {
		t.Fatal("kunci sesi yang sudah selesai diterima")
	}
}

func TestRelayBandwidth(t *testing.T) {
	r := testRelay(t, false)
	at := func(port int, user string, ip net.IP) *relayConn {
		c := &relayConn{r: r, port: port}
		r.conns[port] = c
		if r.take(c, 100, false) {
			t.Fatal("alokasi yang belum tercatat meneruskan paket")
		}
		r.created(&net.UDPAddr{IP: ip}, nil, "", user, "", &net.UDPAddr{Port: port}, 0)
		return c
	}
	// Mbps yang lewat bila c memaksa mengirim sebanyak-banyaknya selama satu detik di jam tiruan, sesudah cadangannya habis
	force := func(conns ...*relayConn) float64 {
		back := func(d time.Duration) {
			r.mu.Lock()
			defer r.mu.Unlock()
			for _, b := range append(append(slices.Collect(maps.Values(r.sess)), slices.Collect(maps.Values(r.addrs))...), &r.total) {
				b.at = b.at.Add(-d)
			}
		}
		sent := func() (n int) {
			for more := true; more; {
				more = false
				for _, c := range conns {
					if r.take(c, 1200, false) {
						n, more = n+1200, true
					}
				}
			}
			return n
		}
		sent()
		n := 0
		for range 100 {
			back(10 * time.Millisecond)
			n += sent()
		}
		return float64(n) * 8 / 1e6
	}
	near := func(what string, got, want float64) {
		t.Helper()
		if got < want*0.9 || got > want*1.15 { // jam sungguhan ikut berjalan sedikit
			t.Errorf("%s: %.0f Mbps, harusnya sekitar %.0f", what, got, want)
		}
	}
	a := net.IPv4(36, 86, 1, 2)
	h1, c1, h2, h3 := at(1, "h-1", a), at(2, "c-1", net.IPv4(36, 86, 1, 3)), at(3, "h-2", a), at(4, "h-3", a)
	near("satu sesi, dua sisinya bersama", force(h1, c1), relaySessMbps)
	near("tiga sesi dari satu alamat", force(h1, h2, h3), relayAddrMbps)
	var many []*relayConn
	for i := range 10 {
		many = append(many, at(10+i, fmt.Sprintf("h-1%d", i), net.IPv4(36, 86, 2, byte(i))))
	}
	near("semuanya", force(many...), relayMbps)
}

func TestRelayTCPLimit(t *testing.T) {
	was := relayTCPEmpty
	relayTCPEmpty = 700 * time.Millisecond // tidak satu pun membuka relay
	t.Cleanup(func() { relayTCPEmpty = was })
	r := testRelay(t, false)
	_, port, _ := net.SplitHostPort(strings.TrimSuffix(strings.TrimPrefix(r.urls[1], "turn:"), "?transport=tcp"))
	open := func() (net.Conn, bool) {
		c, err := net.Dial("tcp", "127.0.0.1:"+port)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		c.SetReadDeadline(time.Now().Add(150 * time.Millisecond))
		_, err = c.Read(make([]byte, 1))
		var ne net.Error
		return c, errors.As(err, &ne) && ne.Timeout() // ditutup relay = EOF
	}
	var wg sync.WaitGroup
	var in atomic.Int32
	for range relayTCPPerIP + 10 {
		wg.Go(func() {
			if _, ok := open(); ok {
				in.Add(1)
			}
		})
	}
	wg.Wait()
	if n := in.Load(); n != relayTCPPerIP {
		t.Errorf("%d sambungan TCP dari satu alamat, batasnya %d", n, relayTCPPerIP)
	}
	time.Sleep(900 * time.Millisecond) // ditutup, dan tempatnya kembali
	if _, ok := open(); !ok {
		t.Error("tempat sambungan yang tidak membuka relay tidak kembali")
	}
	// yang membuka relay lewat TCP tidak ikut ditutup
	k := r.creds("c-uji")
	conn, err := net.Dial("tcp", "127.0.0.1:"+port)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	c, err := turn.NewClient(&turn.ClientConfig{STUNServerAddr: "127.0.0.1:" + port, TURNServerAddr: "127.0.0.1:" + port, Conn: turn.NewSTUNConn(conn),
		Username: k.Username, Password: k.Credential, Realm: relayRealm})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.Listen()
	if _, err := c.Allocate(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(900 * time.Millisecond)
	if err := c.CreatePermission(&net.UDPAddr{IP: net.IPv4(36, 86, 1, 2), Port: 9}); err != nil {
		t.Errorf("sambungan TCP yang sedang dipakai ditutup: %v", err)
	}
}

// Sesi WebRTC sungguhan yang hanya boleh lewat relay: satu sisi ke relay lewat UDP, sisi lain lewat TCP.
func TestRelaySessionRelayOnly(t *testing.T) {
	r := testRelay(t, true)
	mk := func(tag string, url int) *webrtc.PeerConnection {
		c := r.creds(tag)
		pc, err := webrtc.NewPeerConnection(webrtc.Configuration{
			ICEServers:         []webrtc.ICEServer{{URLs: []string{c.URLs[url]}, Username: c.Username, Credential: c.Credential}},
			ICETransportPolicy: webrtc.ICETransportPolicyRelay,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { pc.Close() })
		return pc
	}
	host, client := mk("h-uji", 0), mk("c-uji", 1)
	got := make(chan string, 1)
	client.OnDataChannel(func(d *webrtc.DataChannel) {
		d.OnMessage(func(m webrtc.DataChannelMessage) { got <- string(m.Data) })
	})
	dc, err := host.CreateDataChannel("ctrl", nil)
	if err != nil {
		t.Fatal(err)
	}
	dc.OnOpen(func() { dc.SendText("lewat relay") })
	// tanpa trickle: tunggu semua kandidat (hanya relay) terkumpul
	offer, err := host.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	done := webrtc.GatheringCompletePromise(host)
	host.SetLocalDescription(offer)
	<-done
	if sdp := host.LocalDescription().SDP; !strings.Contains(sdp, "typ relay") || strings.Contains(sdp, "typ host") {
		t.Fatalf("offer tidak hanya berisi kandidat relay:\n%s", sdp)
	}
	if err := client.SetRemoteDescription(*host.LocalDescription()); err != nil {
		t.Fatal(err)
	}
	answer, err := client.CreateAnswer(nil)
	if err != nil {
		t.Fatal(err)
	}
	done = webrtc.GatheringCompletePromise(client)
	client.SetLocalDescription(answer)
	<-done
	if err := host.SetRemoteDescription(*client.LocalDescription()); err != nil {
		t.Fatal(err)
	}
	select {
	case m := <-got:
		if m != "lewat relay" {
			t.Fatalf("pesan: %q", m)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("tidak tersambung lewat relay")
	}
	pair, err := host.SCTP().Transport().ICETransport().GetSelectedCandidatePair()
	if err != nil || pair == nil || pair.Local.Typ != webrtc.ICECandidateTypeRelay {
		t.Fatalf("jalur terpilih bukan relay: %v %v", pair, err)
	}
	r.mu.Lock()
	h, c := r.perUser["h-uji"], r.perUser["c-uji"]
	r.mu.Unlock()
	if h < 1 || c < 1 {
		t.Fatalf("alokasi tercatat: host %d, pengontrol %d", h, c)
	}
}

// relayClient = pengontrol uji (PAKE mode pw) yang mengumpulkan semua pesan dari hub sampai selesai.
func relayClient(t *testing.T, base, secret string) []Msg {
	t.Helper()
	conn, _, err := websocket.DefaultDialer.Dial(base+"/ws/client", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	pc := newPakeClient(testHostID, "pw", "", "GO-UJI", pakeW("pw", testHostID, secret), nil)
	conn.WriteJSON(Msg{T: "connect", ID: testHostID, V: 2, Mode: "pw", Name: "GO-UJI", Pake: hex.EncodeToString(pc.pA)})
	var keys pakeKeys
	var got []Msg
	for {
		var m Msg
		if conn.ReadJSON(&m) != nil {
			return got
		}
		got = append(got, m)
		switch m.T {
		case "pake":
			k, ok := pc.finish(m.Pake, m.Conf)
			if !ok { // password salah: pengontrol pamit tanpa konfirmasi
				conn.WriteJSON(Msg{T: "bye"})
				return got
			}
			keys = k
			conn.WriteJSON(Msg{T: "pake-ok", Conf: hex.EncodeToString(k.cA)})
		case "offer":
			sdp := "v=0\r\na=fingerprint:sha-256 01:02\r\n"
			conn.WriteJSON(Msg{T: "answer", SDP: sdp, Mac: sdpMAC(keys.ke, "answer", sdp)})
		case "done", "reject", "error":
			return got
		}
	}
}

// Kunci relay hanya untuk host yang dimintai sambungan dan pengontrol yang sudah lolos verifikasi; tidak lewat
// /api/ice yang bisa diambil siapa saja.
func TestHubRelayCredsOnlyAfterVerify(t *testing.T) {
	hub := NewHub(parseICE(""))
	hub.relay = testRelay(t, false)
	srv := httptest.NewServer(hub.Handler())
	defer srv.Close()
	base := "ws" + strings.TrimPrefix(srv.URL, "http")
	seen := make(chan Msg, 4)
	fakeHost(t, base, authConf{ID: testHostID, Password: "rahasia1"}, seen)

	for _, tc := range []struct {
		secret string
		ok     bool
	}{{"salah", false}, {"rahasia1", true}} {
		msgs := relayClient(t, base, tc.secret)
		var conn Msg
		select {
		case conn = <-seen:
		case <-time.After(3 * time.Second):
			t.Fatal("host tidak menerima connect")
		}
		if len(conn.ICE) != 1 || !strings.HasSuffix(conn.ICE[0].Username, ":h-"+conn.SID) || len(conn.ICE[0].URLs) != 2 {
			t.Errorf("%s: host tidak mendapat kunci relay sesi ini: %+v", tc.secret, conn.ICE)
		}
		var offer *Msg
		for i, m := range msgs {
			if m.T == "offer" {
				offer = &msgs[i]
			} else if len(m.ICE) > 0 {
				t.Errorf("%s: kunci relay ikut pesan %q", tc.secret, m.T)
			}
		}
		switch {
		case tc.ok && (offer == nil || len(offer.ICE) != 1 || !strings.HasSuffix(offer.ICE[0].Username, ":c-"+conn.SID)):
			t.Errorf("pengontrol yang lolos tidak mendapat kunci relay sesi ini: %+v", offer)
		case !tc.ok && offer != nil:
			t.Errorf("pengontrol yang gagal verifikasi mendapat offer: %+v", offer)
		}
	}

	resp, err := http.Get(srv.URL + "/api/ice")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var list []ICEServer
	json.NewDecoder(resp.Body).Decode(&list)
	for _, s := range list {
		if s.Username != "" || strings.Contains(strings.Join(s.URLs, " "), "turn:127.0.0.1") {
			t.Fatalf("/api/ice membagikan relay bawaan: %+v", list)
		}
	}
}

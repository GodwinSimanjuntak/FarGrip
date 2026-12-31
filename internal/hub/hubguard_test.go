package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"fargrip/internal/access"
	"fargrip/internal/proto"
	"fargrip/internal/testkit"

	"github.com/gorilla/websocket"
)

// Orang asing yang membanjiri hub: yang jatahnya habis tetap habis, dan yang baru datang tidak ikut ditolak.

func TestLimiterFull(t *testing.T) {
	l := &access.RateLimiter{Hits: map[string][]time.Time{}, N: 2, Per: time.Minute, Max: 100}
	for range 2 {
		l.Allow("penebak")
	}
	for i := range 1000 {
		if !l.Allow(fmt.Sprint("alamat ", i)) {
			t.Fatalf("alamat baru ke-%d ditolak karena tabelnya penuh", i)
		}
	}
	if l.Allow("penebak") {
		t.Error("memenuhi tabel mengembalikan jatah yang sudah habis")
	}
	if len(l.Hits) > 100 {
		t.Errorf("%d kunci diingat, batasnya 100", len(l.Hits))
	}
	for i := range 200 { // semuanya sampai habis: tidak ada yang bisa dibuang
		l.Allow(fmt.Sprint("habis ", i))
		l.Allow(fmt.Sprint("habis ", i))
	}
	if len(l.Hits) > 100 || l.Allow("penebak") {
		t.Errorf("tabel yang isinya habis semua: %d kunci", len(l.Hits))
	}
}

func TestAddrLimiterNet(t *testing.T) {
	l := limitAddrs(2, 5, time.Minute)
	n := 0
	for i := range 50 { // satu pelanggan yang memegang /48
		if l.allow(fmt.Sprintf("2001:db8:1:%x::1", i)) {
			n++
		}
	}
	if n != 5 {
		t.Errorf("%d percobaan dari satu /48, batasnya 5", n)
	}
	if !l.allow("2001:db8:2::1") || !l.allow("2001:db8:2::2") || l.allow("2001:db8:2::3") {
		t.Error("satu /64 bukan satu alamat")
	}
	if got := len(l.Near.Hits); got > 6 { // lima dari /48 pertama dan satu dari yang kedua
		t.Errorf("%d /64 dicatat: yang ditolak karena /48-nya habis ikut memenuhi tabelnya", got)
	}
	l.undo("2001:db8:2::1")
	if !l.allow("2001:db8:2::1") {
		t.Error("percobaan yang dibatalkan tetap dihitung")
	}
	if access.LimitKey("fe80::1%eth0") != access.LimitKey("fe80::2%wlan0") {
		t.Error("alamat yang menyebut kartu jaringannya lolos dari batas per /64")
	}
	for i := range 20 {
		if !l.allow(fmt.Sprintf("36.86.1.%d", i)) {
			t.Error("alamat IPv4 yang berdekatan berbagi jatah")
		}
	}
}

// Jatah ID baru hari ini habis, dan PC yang ditolak mencoba lagi terus: jatah alamatnya masih utuh begitu jatah bersamanya terbuka lagi.
func TestFullHubKeepsAddressQuota(t *testing.T) {
	hub, base := proxiedHub(t) // semuanya dari 127.0.0.1
	hub.claimDay.max = 0
	hub.RegLim = limitAddrs(1000, 1000, time.Minute)
	try := func() string {
		c := testkit.HubDial(t, testkit.WsBase(base)+"/ws/host")
		defer c.Close()
		c.WriteJSON(proto.Msg{T: "register", ID: "222222222", Key: strings.Repeat("k", 32)})
		var m proto.Msg
		c.SetReadDeadline(time.Now().Add(3 * time.Second))
		c.ReadJSON(&m)
		return m.T + m.Reason
	}
	for range 30 {
		if got := try(); got != "error"+HubFull {
			t.Fatalf("selagi penuh: %s", got)
		}
	}
	hub.claimDay.max = 100
	if got := try(); got != "registered" {
		t.Errorf("sesudah jatahnya terbuka lagi: %s", got)
	}
}

// Hub di dalam aplikasi hanya melayani halaman FarGrip: jendela aplikasi, dan halaman PC itu lewat alamat IP-nya (KAM-18).
func TestOwnHubOrigins(t *testing.T) {
	h := NewHub(nil)
	h.Own = func(id, key string) bool { return id == testkit.HostIDForTest && key == strings.Repeat("k", 32) }
	h.Ident = func() any { return map[string]string{"id": testkit.HostIDForTest} }
	srv := httptest.NewServer(h.Handler())
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")
	for _, x := range []struct {
		name, host, origin string
		open, read         bool // soketnya terbuka; halaman itu boleh membaca /api/id
	}{
		{"bukan browser", addr, "", true, true},
		{"jendela aplikasi di PC ini atau PC lain", addr, "http://127.0.0.1:9999", true, true},
		{"halaman PC ini lewat IP", "192.168.1.9:8780", "http://192.168.1.9:8780", true, true},
		{"lewat IPv6", "[fd00::9]:8780", "http://[fd00::9]:8780", true, true},
		{"lewat nama PC", "pc-kantor:8780", "http://pc-kantor:8780", true, true},
		{"lewat nama Tailscale", "pc.ekor.ts.net:8780", "http://pc.ekor.ts.net:8780", true, true},
		{"situs lain", addr, "https://jahat.contoh", false, false},
		{"halaman PC lain", addr, "http://192.168.1.10:8780", false, false},
		{"nama yang mirip", addr, "http://127.0.0.1.jahat.contoh", false, false},
		{"asal kosong (iframe terkurung)", addr, "null", false, false},
		{"domain yang diarahkan ke PC ini", "jahat.contoh:8780", "http://jahat.contoh:8780", false, false},
		{"domain itu tanpa Origin", "jahat.contoh:8780", "", false, false},
		{"nama domain yang diketik di aplikasi", "rumah.contoh.id:8780", "http://127.0.0.1:9999", true, true},
	} {
		hdr := http.Header{"Host": {x.host}}
		if x.origin != "" {
			hdr.Set("Origin", x.origin)
		}
		c, _, err := websocket.DefaultDialer.Dial("ws://"+addr+"/ws/client", hdr)
		if c != nil {
			c.Close()
		}
		if (err == nil) != x.open {
			t.Errorf("%s: soket terbuka %v", x.name, err == nil)
		}
		r, _ := http.NewRequest("GET", srv.URL+"/api/id", nil)
		r.Host = x.host
		r.Header = hdr.Clone()
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if read := resp.StatusCode == 200 && (x.origin == "" || resp.Header.Get("Access-Control-Allow-Origin") == x.origin); read != x.read {
			t.Errorf("%s: /api/id %d, terbaca %v (%q)", x.name, resp.StatusCode, read, resp.Header.Get("Access-Control-Allow-Origin"))
		}
	}

	// hanya PC ini sendiri yang mendaftar di hub-nya (KAM-50)
	for key, want := range map[string]string{strings.Repeat("x", 32): "error", strings.Repeat("k", 32): "registered"} {
		c := testkit.HubDial(t, testkit.WsBase(srv.URL)+"/ws/host")
		c.WriteJSON(proto.Msg{T: "register", ID: testkit.HostIDForTest, Key: key})
		hubExpect(t, c, want)
	}

	// hub umum tetap terbuka: jendela aplikasi memanggilnya dari 127.0.0.1, dan tidak ada yang melekat di browser pengunjungnya
	open := httptest.NewServer(NewHub(nil).Handler())
	defer open.Close()
	c, _, err := websocket.DefaultDialer.Dial(testkit.WsBase(open.URL)+"/ws/client", http.Header{"Origin": {"https://situs.contoh"}})
	if err != nil {
		t.Fatalf("hub umum menolak halaman lain: %v", err)
	}
	c.Close()
}

// Pesan pengontrol yang belum diverifikasi siapa pun tidak boleh memutus PC tujuannya dari hub (KAM-25).
func TestClientMessageLimits(t *testing.T) {
	srv := httptest.NewServer(NewHub(nil).Handler())
	defer srv.Close()
	host := testkit.HubDial(t, testkit.WsBase(srv.URL)+"/ws/host")
	host.WriteJSON(proto.Msg{T: "register", ID: testkit.HostIDForTest, Key: strings.Repeat("k", 32)})
	hubExpect(t, host, "registered")
	connect := proto.Msg{T: "connect", ID: testkit.HostIDForTest, V: proto.PakeVersion, Mode: "pw", Pake: strings.Repeat("a", 130)}
	for name, send := range map[string]func(c *websocket.Conn){
		"nama": func(c *websocket.Conn) { m := connect; m.Name = strings.Repeat("n", 300); c.WriteJSON(m) },
		"pake": func(c *websocket.Conn) { m := connect; m.Pake = strings.Repeat("a", 300); c.WriteJSON(m) },
		"kandidat": func(c *websocket.Conn) {
			c.WriteJSON(connect)
			c.WriteJSON(proto.Msg{T: "ice", Candidate: json.RawMessage(`"` + strings.Repeat("c", 5<<10) + `"`)})
		},
		"sdp": func(c *websocket.Conn) {
			c.WriteJSON(connect)
			c.WriteJSON(proto.Msg{T: "answer", SDP: strings.Repeat("s", 70<<10)})
		},
		"raksasa": func(c *websocket.Conn) {
			c.WriteJSON(connect)
			c.WriteJSON(proto.Msg{T: "answer", SDP: strings.Repeat("s", 900<<10)})
		},
		"terlalu banyak": func(c *websocket.Conn) {
			c.WriteJSON(connect)
			for range clientMsgs + 10 {
				c.WriteJSON(proto.Msg{T: "ice", Candidate: json.RawMessage(`{"candidate":""}`)})
			}
		},
	} {
		c := testkit.HubDial(t, testkit.WsBase(srv.URL)+"/ws/client")
		send(c)
		c.SetReadDeadline(time.Now().Add(3 * time.Second))
		var err error
		for err == nil {
			_, _, err = c.ReadMessage()
		}
		if ne, ok := err.(interface{ Timeout() bool }); ok && ne.Timeout() {
			t.Errorf("%s: sambungannya tidak ditutup", name)
		}
	}
	// yang wajar tetap sampai, dan host-nya masih tersambung sesudah semua itu
	c := testkit.HubDial(t, testkit.WsBase(srv.URL)+"/ws/client")
	connect.Name = "PC-UJI"
	c.WriteJSON(connect)
	sdp := strings.Repeat("a=candidate:1 1 udp 1 192.168.1.9 5000 typ host\r\n", 1000)
	c.WriteJSON(proto.Msg{T: "answer", SDP: sdp})
	host.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		var m proto.Msg
		if err := host.ReadJSON(&m); err != nil {
			t.Fatalf("host terputus dari hub: %v", err)
		}
		if len(m.Name) > 256 || len(m.Pake) > 256 || len(m.Candidate) > 4<<10 || len(m.SDP) > 64<<10 {
			t.Fatalf("pesan kebesaran sampai ke host: %s", m.T)
		}
		if m.T == "answer" && m.SDP == sdp {
			break
		}
	}
}

// Aplikasi sebelum 15 Desember 2026 mengirim password-nya apa adanya. Hub menjawabnya sendiri, dan host tidak menerima apa pun.
func TestHubRejectsOldClient(t *testing.T) {
	srv := httptest.NewServer(NewHub(nil).Handler())
	defer srv.Close()
	host := testkit.HubDial(t, testkit.WsBase(srv.URL)+"/ws/host")
	host.WriteJSON(proto.Msg{T: "register", ID: testkit.HostIDForTest, Key: strings.Repeat("k", 32)})
	hubExpect(t, host, "registered")
	c := testkit.HubDial(t, testkit.WsBase(srv.URL)+"/ws/client")
	c.WriteJSON(map[string]any{"t": "connect", "id": testkit.HostIDForTest, "password": "rahasia1"})
	if m := hubExpect(t, c, "reject"); m.Reason != "update-needed" {
		t.Errorf("jawaban: %+v", m)
	}
	host.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	if _, b, err := host.ReadMessage(); err == nil {
		t.Errorf("host menerima %s", b)
	}
}

// Jatah ID baru seluruh hub habis oleh orang lain: PC yang masuk akun tetap bisa mendaftar, dan PC lama tidak terpengaruh (KAM-24).
func TestClaimDay(t *testing.T) {
	srv, hub, _ := revokeHub(t)
	tok, _ := hub.Accts.Register("a@contoh.id", "password-kuat")
	hub.claimDay.max = 1
	try := func(id, tok string) string {
		c := testkit.HubDial(t, testkit.WsBase(srv.URL)+"/ws/host")
		defer c.Close()
		c.WriteJSON(proto.Msg{T: "register", ID: id, Key: strings.Repeat(id, 4), Token: tok})
		var m proto.Msg
		c.SetReadDeadline(time.Now().Add(3 * time.Second))
		c.ReadJSON(&m)
		return m.T + m.Reason
	}
	for _, x := range []struct{ id, tok, want string }{
		{"111111111", "", "registered"}, {"222222222", "", "errorfull"}, {"111111111", "", "registered"}, {"333333333", tok, "registered"},
	} {
		if got := try(x.id, x.tok); got != x.want {
			t.Errorf("%s: %s, harusnya %s", x.id, got, x.want)
		}
	}
	// klaim yang tidak pernah dikonfirmasi: sesudah sehari dihitung klaim baru lagi, dan hilang sendiri
	k := hub.Keys
	k.mu.Lock()
	old := k.Hosts["111111111"]
	old.Last -= int64((newKeyTTL + time.Hour) / time.Second)
	k.Hosts["111111111"] = old
	k.mu.Unlock()
	if k.owned("111111111") {
		t.Error("klaim yang lewat waktunya masih dianggap dimiliki")
	}
	k.prune(time.Now())
	if _, ok := k.Hosts["111111111"]; ok || len(k.Hosts) != 1 {
		t.Errorf("sesudah dibersihkan: %v", k.Hosts)
	}
}

// acctFrom memanggil /api/account/<path> seolah-olah dari alamat from.
func acctFrom(t *testing.T, base, path, from, tok string, body any) (int, map[string]string) {
	t.Helper()
	b, _ := json.Marshal(body)
	r, _ := http.NewRequest("POST", base+"/api/account/"+path, strings.NewReader(string(b)))
	r.Header.Set("X-Forwarded-For", from)
	if tok != "" {
		r.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]string
	raw, _ := io.ReadAll(resp.Body)
	json.Unmarshal(raw, &out)
	return resp.StatusCode, out
}

// proxiedHub = hub dengan akun di belakang proxy, jadi alamat pemanggilnya bisa ditentukan tes (acctFrom).
func proxiedHub(t *testing.T) (*Hub, string) {
	t.Helper()
	dir, err := os.MkdirTemp("", "bd-tamu") // lihat revokeHub: hub masih menulis saat koneksi uji ditutup
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { time.Sleep(50 * time.Millisecond); os.RemoveAll(dir) })
	h := NewHub(nil)
	h.TrustProxy = true
	if err := h.EnableAccounts(filepath.Join(dir, "acc.json"), nil); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h.Handler())
	t.Cleanup(srv.Close)
	return h, srv.URL
}

// Orang asing menebak dari banyak alamat: tebakannya berhenti, tetapi pemilik akunnya tidak ikut terkunci (KAM-42).
func TestStrangersCannotLockOutOwner(t *testing.T) {
	hub, base := proxiedHub(t)
	hub.acctLim.login.all.N = 6 // cukup untuk melihatnya; aslinya 30 per jam
	const mail, pw, home, cafe = "a@contoh.id", "password-kuat", "36.86.1.2", "36.86.1.5"
	type m = map[string]string
	code, out := acctFrom(t, base, "register", home, "", m{"email": mail, "password": pw})
	if code != 200 {
		t.Fatalf("daftar: %d %v", code, out)
	}
	n := 0
	for i := range 12 {
		if code, _ := acctFrom(t, base, "login", fmt.Sprintf("140.213.9.%d", i), "", m{"email": mail, "password": "tebakan-salah"}); code == 401 {
			n++
		} else if code != 429 {
			t.Fatalf("tebakan ke-%d: %d", i, code)
		}
	}
	if n != 6 {
		t.Errorf("%d tebakan diperiksa dari alamat yang belum dikenal, batasnya 6", n)
	}
	if code, _ := acctFrom(t, base, "login", cafe, "", m{"email": mail, "password": pw}); code != 429 {
		t.Errorf("alamat yang belum dikenal tidak ikut menunggu: %d", code)
	}
	code, out = acctFrom(t, base, "login", home, "", m{"email": mail, "password": pw})
	if code != 200 {
		t.Fatalf("pemiliknya terkunci: %d %v", code, out)
	}
	hub.acctLim.known.add(mail, "36.86.9.9") // orang yang dulu diberi password-nya
	if code, _ := acctFrom(t, base, "password", cafe, out["token"], m{"password": pw, "new": "password-lain-lagi"}); code != 200 {
		t.Errorf("yang sudah masuk tidak bisa mengganti password: %d", code)
	}
	if !hub.acctLim.known.has(mail, cafe) || hub.acctLim.known.has(mail, "36.86.9.9") {
		t.Error("sesudah password diganti, yang dikenal bukan hanya alamat yang menggantinya")
	}
	hub.acctLim.known.add(mail, home)
	// satu alamat, juga yang dikenal, tidak bisa menebak terus
	n = 0
	for range 12 {
		if code, _ := acctFrom(t, base, "login", home, "", m{"email": mail, "password": "tebakan-salah"}); code == 401 {
			n++
		}
	}
	if n > 8 {
		t.Errorf("%d tebakan dari satu alamat", n)
	}
	// PC akun itu yang tersambung dari sebuah alamat membuat alamat itu dikenal, juga sesudah hub dimulai ulang
	hub.acctLim.known = knownAddrs{m: map[string]map[string]time.Time{}}
	h := http.Header{"X-Forwarded-For": {cafe}}
	c, _, err := websocket.DefaultDialer.Dial(testkit.WsBase(base)+"/ws/host", h)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.WriteJSON(proto.Msg{T: "register", ID: "111111111", Key: strings.Repeat("k", 32), Token: login(hub.Accts, mail)})
	hubExpect(t, c, "registered")
	if code, _ := acctFrom(t, base, "login", cafe, "", m{"email": mail, "password": "password-lain-lagi"}); code != 200 {
		t.Errorf("alamat PC-nya sendiri tidak dikenal: %d", code)
	}
}

// Hash password dihitung satu per satu, dengan istirahat; alamat yang dikenal punya tempat sendiri (KAM-31).
func TestHashGate(t *testing.T) {
	g := newAcctLimits()
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	leave, ok := g.hash.enter(ctx, "asing", false)
	if !ok {
		t.Fatal("tempat pertama ditolak")
	}
	if _, ok := g.hash.enter(ctx, "asing", false); ok {
		t.Error("dua hitungan orang asing jalan bersama")
	}
	mine, ok := g.hash.enter(context.Background(), "rumah", true)
	if !ok {
		t.Fatal("alamat yang dikenal menunggu orang asing")
	}
	mine()
	leave() // sesudah ±200 ms: istirahat selama itu juga
	at := time.Now()
	leave, ok = g.hash.enter(context.Background(), "asing", false)
	if rest := time.Since(at); !ok || rest < 100*time.Millisecond || rest > 5*time.Second {
		t.Errorf("istirahatnya %v", rest)
	}
	leave()
	leave() // dua kali: tidak melepas tempat orang lain
	if len(g.hash.src) != 0 || g.hash.waiting != 0 {
		t.Errorf("antreannya tidak kosong lagi: %v, %d", g.hash.src, g.hash.waiting)
	}
	g.hash.waiting = hashQueue
	if _, ok := g.hash.enter(context.Background(), "asing", false); ok {
		t.Error("antrean penuh tetap menerima orang asing")
	}
	g.hash.waiting, g.hash.src["banjir"] = 0, hashPerSrc
	if _, ok := g.hash.enter(context.Background(), "banjir", true); ok {
		t.Error("satu alamat memenuhi antreannya")
	}
}

// Hub yang sedang sibuk bukan password yang salah: pemiliknya tidak ikut terkunci karenanya.
func TestBusyIsNotWrong(t *testing.T) {
	hub, base := proxiedHub(t)
	const mail, pw, home = "a@contoh.id", "password-kuat", "36.86.1.2"
	in := map[string]string{"email": mail, "password": pw, "new": "password-lain-lagi"}
	code, out := acctFrom(t, base, "register", home, "", in)
	if code != 200 {
		t.Fatalf("daftar: %d %v", code, out)
	}
	hub.acctLim.ip = limitAddrs(1000, 1000, time.Minute)
	busy := func(n int) {
		hub.acctLim.hash.mu.Lock()
		hub.acctLim.hash.src[home] = n
		hub.acctLim.hash.mu.Unlock()
	}
	busy(hashPerSrc)
	for range 20 {
		for _, path := range []string{"login", "password", "delete"} {
			if code, _ := acctFrom(t, base, path, home, out["token"], in); code != 503 {
				t.Fatalf("%s selagi sibuk: %d", path, code)
			}
		}
	}
	busy(0)
	if code, _ := acctFrom(t, base, "login", home, "", in); code != 200 {
		t.Errorf("sesudah sibuknya lewat, masuk akun: %d", code)
	}
	if code, _ := acctFrom(t, base, "password", home, out["token"], in); code != 200 {
		t.Errorf("sesudah sibuknya lewat, ganti password: %d", code)
	}
}

// Kode lupa password yang diisi asal oleh orang asing tidak menutup jalan pemiliknya (KAM-42).
func TestJunkCodesDontBlockReset(t *testing.T) {
	hub, base := proxiedHub(t)
	hub.acctLim.ip = limitAddrs(1000, 1000, time.Minute)
	ml, box := fakeSMTP(t)
	hub.Accts.Mail = ml
	const mail, home, cafe = "a@contoh.id", "36.86.1.2", "36.86.1.5"
	type m = map[string]string
	if c, out := acctFrom(t, base, "register", home, "", m{"email": mail, "password": "password-kuat"}); c != 200 {
		t.Fatalf("daftar: %d %v", c, out)
	}
	junk := func(who string) (tried int) {
		for i := range 60 {
			if c, _ := acctFrom(t, base, "forgot", fmt.Sprintf("140.213.%d.9", i), "", m{"email": who, "code": "abcdef", "new": "password-tebakan"}); c == 400 {
				tried++
			}
		}
		return tried
	}
	// belum ada yang meminta kode: tidak ada yang bisa ditebak, dan pemiliknya tetap bisa dari alamat mana pun
	if n := junk(mail); n != 60 {
		t.Errorf("kode asal dihitung sebelum ada yang memintanya: %d", n)
	}
	ask := func(from string) string {
		if c, out := acctFrom(t, base, "forgot", from, "", m{"email": mail}); c != 200 {
			t.Fatalf("minta kode dari %s: %d %v", from, c, out)
		}
		select {
		case body := <-box:
			return regexp.MustCompile(`password: (\d{6})\b`).FindStringSubmatch(body)[1]
		case <-time.After(5 * time.Second):
			t.Fatal("emailnya tidak terkirim")
			return ""
		}
	}
	reset := func(from string) int {
		c, _ := acctFrom(t, base, "forgot", from, "", m{"email": mail, "code": ask(from), "new": "password-lebih-kuat"})
		return c
	}
	if c := reset(cafe); c != 200 {
		t.Errorf("kode yang benar dari alamat baru: %d", c)
	}
	// ada kode yang berlaku: tebakannya dibatasi, dan alamat yang dikenal akunnya tidak ikut
	ask("140.213.9.9")
	if n := junk(mail); n != 20 {
		t.Errorf("%d kode dari orang asing diperiksa, batasnya 20 sehari", n)
	}
	if c := reset(cafe); c != 200 { // dikenal sejak password terakhir dibuat dari sana
		t.Errorf("pemiliknya tidak bisa mengganti password: %d", c)
	}
	// alamat yang tidak punya akun dijawab sama: tidak bisa dipakai mencari siapa yang terdaftar
	if c, _ := acctFrom(t, base, "forgot", "140.213.9.9", "", m{"email": "tidak-ada@contoh.id"}); c != 200 || len(box) != 0 {
		t.Errorf("alamat tanpa akun: %d, %d email", c, len(box))
	}
	if n := junk("tidak-ada@contoh.id"); n != 20 {
		t.Errorf("alamat tanpa akun: %d kode dijawab, yang punya akun 20", n)
	}
}

// Kunci akun sama di semua PC akun itu, jadi tebakan orang asing dihitung bersama di hub, berapa pun PC-nya (KAM-11).
func TestAcctGuessesCountAcrossPCs(t *testing.T) {
	hub, base := proxiedHub(t)
	hub.limiter = limitAddrs(1000, 1000, time.Minute)
	tok, _ := hub.Accts.Register("a@contoh.id", "password-kuat")
	dial := func(path, from string) *websocket.Conn {
		c, _, err := websocket.DefaultDialer.Dial(testkit.WsBase(base)+path, http.Header{"X-Forwarded-For": {from}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		return c
	}
	var good atomic.Bool
	ids := []string{"111111111", "222222222", "333333333", "444444444"}
	for _, id := range ids {
		c := dial("/ws/host", "36.86.1.2")
		c.WriteJSON(proto.Msg{T: "register", ID: id, Key: strings.Repeat(id, 4), Token: tok})
		hubExpect(t, c, "registered")
		go func() { // PC-nya: kunci akunnya salah, kecuali good
			for {
				var m proto.Msg
				if c.ReadJSON(&m) != nil {
					return
				}
				if m.T == "connect" && good.Load() {
					c.WriteJSON(proto.Msg{T: "offer", SID: m.SID, SDP: "x"})
				} else if m.T == "connect" {
					c.WriteJSON(proto.Msg{T: "reject", SID: m.SID, Reason: "acct-bad"})
				}
			}
		}()
	}
	try := func(c *websocket.Conn, id, mode string) string {
		c.WriteJSON(proto.Msg{T: "connect", ID: id, V: proto.PakeVersion, Mode: mode, Pake: strings.Repeat("a", 130)})
		c.SetReadDeadline(time.Now().Add(5 * time.Second))
		var m proto.Msg
		if err := c.ReadJSON(&m); err != nil {
			t.Fatal(err)
		}
		return m.T + " " + m.Reason
	}
	tried := 0
	for i := range 8 {
		c, here := dial("/ws/client", fmt.Sprintf("140.213.9.%d", i)), 0
		for j := range 15 {
			switch got := try(c, ids[j%len(ids)], "acct"); got {
			case "reject acct-bad":
				here++
			case "error rate-limit":
			default:
				t.Fatalf("jawaban: %s", got)
			}
		}
		if here > 10 {
			t.Errorf("%d tebakan dari satu alamat, batasnya 10", here)
		}
		tried += here
	}
	if tried != 20 || tried >= access.AcctFailsPerHour {
		t.Errorf("%d tebakan ke empat PC satu akun, batasnya 20 sejam", tried)
	}
	if got := try(dial("/ws/client", "140.213.9.1"), ids[0], "pw"); got != "reject acct-bad" { // password PC bukan kunci akun
		t.Errorf("mode password ikut tertahan: %s", got)
	}
	// alamat PC akun itu sendiri tidak ikut menunggu
	if got := try(dial("/ws/client", "36.86.1.2"), ids[1], "acct"); got != "reject acct-bad" {
		t.Errorf("pemiliknya tertahan: %s", got)
	}
	// yang diterima PC-nya dikenal sejak itu
	hub.acctLim.pcs.all.Forget("a@contoh.id")
	good.Store(true)
	if got := try(dial("/ws/client", "36.86.1.7"), ids[2], "acct"); got != "offer " {
		t.Fatalf("kunci yang benar: %s", got)
	}
	if !hub.acctLim.known.has("a@contoh.id", "36.86.1.7") || !hub.acctLim.pcs.all.Free("a@contoh.id") || len(hub.acctLim.pcs.all.Hits) != 0 {
		t.Error("percobaan yang benar tetap dihitung sebagai tebakan")
	}
}

// Yang mendaftarkan alamat pengelola menjadi admin hub: hanya bisa dengan kode yang ditulis di log hub, dari alamat mana pun, dan
// akunnya tidak bisa dihapus lalu direbut (KAM-19).
func TestAdminAddressCannotBeTaken(t *testing.T) {
	h := NewHub(nil)
	dir := t.TempDir()
	if err := h.EnableAccounts(filepath.Join(dir, "acc.json"), nil); err != nil {
		t.Fatal(err)
	}
	if err := h.EnableReports(filepath.Join(dir, "laporan"), []string{"Bos@Contoh.id"}); err != nil {
		t.Fatal(err)
	}
	h.TrustProxy = true
	srv := httptest.NewServer(h.Handler())
	defer srv.Close()
	in := map[string]string{"email": "BOS@contoh.id", "password": "password-kuat"}
	for _, from := range []string{"36.86.1.2", "192.168.1.9", "127.0.0.1"} { // proxy yang tidak menyebut alamat pemanggil membuat semua orang terlihat lokal
		if code, _ := acctFrom(t, srv.URL, "register", from, "", in); code != 403 || h.Accts.Has("bos@contoh.id") {
			t.Fatalf("alamat pengelola didaftarkan dari %s: %d", from, code)
		}
	}
	lg := &syncLog{}
	log.SetOutput(lg)
	defer log.SetOutput(os.Stderr)
	if code, out := acctFrom(t, srv.URL, "forgot", "36.86.1.2", "", in); code != 200 {
		t.Fatalf("minta kode: %d %v", code, out)
	}
	if code, _ := acctFrom(t, srv.URL, "forgot", "36.86.1.2", "", map[string]string{"email": "lain@contoh.id"}); code != 501 {
		t.Errorf("hub tanpa email mengaku mengirim kode ke akun lain: %d", code)
	}
	in["new"] = in["password"]
	in["code"] = "abcdef"
	if code, _ := acctFrom(t, srv.URL, "forgot", "36.86.1.2", "", in); code != 400 || h.Accts.Has("bos@contoh.id") {
		t.Fatalf("kode karangan: %d", code)
	}
	in["code"] = regexp.MustCompile(`menit: (\d{6})`).FindStringSubmatch(lg.String())[1]
	code, out := acctFrom(t, srv.URL, "forgot", "36.86.1.2", "", in)
	if code != 200 || out["token"] == "" || !h.Accts.Has("bos@contoh.id") {
		t.Fatalf("pengelola dengan kode dari log: %d %v", code, out)
	}
	if code, _ := acctFrom(t, srv.URL, "login", "36.86.1.9", "", in); code != 200 {
		t.Errorf("pengelola masuk dengan password barunya: %d", code)
	}
	if code, _ := acctFrom(t, srv.URL, "register", "36.86.1.2", "", in); code != 409 {
		t.Errorf("yang sudah terdaftar: %d", code)
	}
	if code, _ := acctFrom(t, srv.URL, "delete", "36.86.1.2", out["token"], in); code != 403 || !h.Accts.Has("bos@contoh.id") {
		t.Errorf("akun pengelola terhapus: %d", code)
	}
	if code, _ := acctFrom(t, srv.URL, "register", "36.86.1.2", "", map[string]string{"email": "a\x1b[2J@contoh.id", "password": "password-kuat"}); code != 400 {
		t.Errorf("alamat dengan kode terminal: %d", code)
	}
}

// Berapa pun orang yang membanjir, yang datang sesudah mereka tetap kebagian (KAM-49).
func TestDayShare(t *testing.T) {
	q, now := &dayShare{max: 100 << 20, each: 25 << 20}, time.Now()
	flood := func(addr string) (n int64) {
		for q.take(addr, 10_000, now) {
			n += 10_000
		}
		return n
	}
	for i := range 20 {
		if n := flood(fmt.Sprintf("140.213.9.%d", i)); n > 25<<20 {
			t.Fatalf("%d byte dari satu alamat", n)
		}
	}
	if !q.take("36.86.1.2", 50_000, now) {
		t.Error("sesudah 20 alamat membanjir, laporan 50 KB ditolak")
	}
	if a, b := q.take("2001:db8:1:1::1", 40_000, now), q.take("2001:db8:1:2::1", 40_000, now); !a || b {
		t.Errorf("satu /48 bukan satu alamat: %v %v", a, b)
	}
	if !q.take("140.213.9.0", 25<<20, now.Add(24*time.Hour)) {
		t.Error("jatahnya tidak kembali keesokan harinya")
	}
}

func TestAccountsTidy(t *testing.T) {
	st, err := openAccounts(filepath.Join(t.TempDir(), "acc.json"))
	if err != nil {
		t.Fatal(err)
	}
	var shift atomic.Int64
	st.Now = func() time.Time { return time.Now().Add(time.Duration(shift.Load())) }
	st.keep = func(email string) bool { return email == "bos@contoh.id" }
	for _, x := range []string{"kosong@contoh.id", "punya-pc@contoh.id", "bos@contoh.id"} {
		if _, e := st.Register(x, "password-kuat"); e != nil {
			t.Fatal(e.Msg)
		}
	}
	st.TouchDevice("punya-pc@contoh.id", "111111111", "PC", login(st, "punya-pc@contoh.id"), nil)
	at := func(d time.Duration) string {
		shift.Store(int64(d))
		st.Mu.Lock()
		defer st.Mu.Unlock()
		st.tidy()
		var out []string
		for _, x := range []string{"kosong@contoh.id", "punya-pc@contoh.id", "bos@contoh.id"} {
			if st.Users[x] != nil {
				out = append(out, fmt.Sprint(x[:3], len(st.Devs[x])))
			}
		}
		return strings.Join(out, " ")
	}
	if got := at(proto.TokenTTL - time.Hour); got != "kos0 pun1 bos0" {
		t.Errorf("sebelum 90 hari: %s", got)
	}
	if got := at(proto.TokenTTL + time.Hour); got != "pun1 bos0" {
		t.Errorf("sesudah 90 hari tanpa ada yang masuk: %s", got)
	}
	if got := at(devKeep + time.Hour); got != "bos0" {
		t.Errorf("PC yang 400 hari tidak terlihat: %s", got)
	}
	// tabel penuh: yang tertua tanpa PC memberi tempat, dan yang dijaga tidak
	shift.Store(0)
	st.Mu.Lock()
	st.Users = map[string]*AcctUser{"bos@contoh.id": {Created: 1}, "tua@contoh.id": {Created: 2}, "muda@contoh.id": {Created: 3}, "pc@contoh.id": {Created: 1}}
	st.Devs = map[string][]AcctDev{"pc@contoh.id": {{ID: "1"}}}
	a, b, c := st.makeRoom(), st.makeRoom(), st.makeRoom()
	left := len(st.Users)
	st.Mu.Unlock()
	if !a || !b || c || left != 2 || st.Has("tua@contoh.id") || st.Has("muda@contoh.id") {
		t.Errorf("memberi tempat: %v %v %v, tersisa %d", a, b, c, left)
	}
}

func TestDeviceAndWallpaperLimits(t *testing.T) {
	srv, hub, _ := revokeHub(t)
	st := hub.Accts
	tok, _ := st.Register("a@contoh.id", "password-kuat")
	st.maxDevs = 2
	regHost(t, srv, "111111111", tok)
	regHost(t, srv, "222222222", tok)
	regHost(t, srv, "333333333", tok) // tersambung, tetapi tidak masuk daftar akunnya
	regHost(t, srv, "111111111", tok)
	if got := len(st.Devices("a@contoh.id")); got != 2 || st.Owns("a@contoh.id", "333333333") {
		t.Errorf("%d PC di akun itu", got)
	}
	// akun yang penuh memberi tahu saat masuk, dan tokennya tidak tertinggal
	for id, want := range map[string]int{"333333333": 409, "111111111": 200, "": 200} {
		st.Mu.Lock()
		was := len(st.Tokens)
		st.Mu.Unlock()
		code, _ := hubPost(t, srv.URL, "login", "", map[string]string{"email": "a@contoh.id", "password": "password-kuat", "id": id})
		st.Mu.Lock()
		added := len(st.Tokens) - was
		st.Mu.Unlock()
		if code != want || (added == 1) != (want == 200) {
			t.Errorf("masuk dari PC %q: %d, token bertambah %d", id, code, added)
		}
	}
	other, _ := st.Register("b@contoh.id", "password-kuat")
	jpg := []byte{0xFF, 0xD8, 1, 2, 3}
	if e := st.putWall("a@contoh.id", "111111111", jpg); e != nil {
		t.Fatalf("wallpaper PC sendiri: %s", e.Msg)
	}
	regHost(t, srv, "111111111", other) // PC-nya pindah akun selagi unggahan dari akun lama berjalan
	if e := st.putWall("a@contoh.id", "111111111", jpg); e == nil || e.Code != 403 {
		t.Errorf("wallpaper dari akun lama: %+v", e)
	}
	if _, err := os.Stat(st.wallpaperFile("111111111")); err == nil {
		t.Error("gambar akun lama tampil di akun barunya")
	}
	st.Mu.Lock()
	st.walls, st.wallsAt = maxWalls-2, time.Now()
	st.Mu.Unlock()
	if e := st.putWall("b@contoh.id", "111111111", jpg); e == nil || e.Code != 507 {
		t.Errorf("tempat gambar habis: %+v", e)
	}
}

// Data diagnostik dan laporan bisa dikirim siapa saja, jadi ukurannya dibatasi per alamat, per hari, dan seluruhnya (KAM-23, KAM-49).
func TestAnonymousStorageLimits(t *testing.T) {
	h, srv, _, _ := reportHub(t, "admin@contoh.id")
	st := h.Reports
	h.TrustProxy = true
	send := func(path, from string, body any) int {
		b, _ := json.Marshal(body)
		r, _ := http.NewRequest("POST", srv.URL+path, strings.NewReader(string(b)))
		r.Header.Set("X-Forwarded-For", from)
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	diag := map[string]any{"install": strings.Repeat("a", 32), "version": "2.0.9", "events": []map[string]any{{"t": "fail", "reason": strings.Repeat("x", 1000)}}}
	st.dgBytes.each = 3000
	codes := []int{}
	for range 4 {
		codes = append(codes, send("/api/diag", "36.86.1.2", diag))
	}
	if fmt.Sprint(codes) != "[200 200 429 429]" || send("/api/diag", "36.86.1.5", diag) != 200 {
		t.Errorf("data dari satu alamat: %v", codes)
	}
	st.dgDay = 4000
	if send("/api/diag", "36.86.1.6", diag) != 507 {
		t.Error("data sehari melewati batasnya")
	}
	// hari-hari tertua dibuang sampai seluruhnya muat
	dir, today := filepath.Join(st.dir, "diag"), time.Now().UTC()
	for i := 1; i <= 9; i++ {
		os.WriteFile(filepath.Join(dir, today.AddDate(0, 0, -i).Format("2006-01-02")+".jsonl"), make([]byte, 1000), 0o600)
	}
	st.dgTotal = 8000
	st.mu.Lock()
	st.pruneDiagLocked(today)
	st.mu.Unlock()
	ents, _ := os.ReadDir(dir)
	if len(ents) != 5 || ents[0].Name() != today.AddDate(0, 0, -4).Format("2006-01-02")+".jsonl" {
		t.Errorf("tersisa %d hari, dari %s", len(ents), ents[0].Name())
	}

	fb := map[string]any{"kind": "bug", "text": strings.Repeat("rusak ", 100)}
	st.fbBytes.each = 1000
	if a, b, c := send("/api/feedback", "36.86.1.2", fb), send("/api/feedback", "36.86.1.2", fb), send("/api/feedback", "36.86.1.5", fb); a != 200 || b != 429 || c != 200 {
		t.Errorf("laporan dari satu alamat: %d %d, alamat lain %d", a, b, c)
	}
	st.fbCount.each = 1
	if code := send("/api/feedback", "36.86.1.6", map[string]any{"kind": "bug", "text": ""}); code != 400 {
		t.Errorf("laporan kosong: %d", code)
	}
	if a, b := send("/api/feedback", "36.86.1.6", map[string]any{"kind": "bug", "text": "rusak"}), send("/api/feedback", "36.86.1.6", map[string]any{"kind": "bug", "text": "rusak"}); a != 200 || b != 429 {
		t.Errorf("yang ditolak memakan jatah, atau jumlahnya tidak dibatasi: %d %d", a, b)
	}

	// ringkasannya tidak tumbuh mengikuti isi yang dikarang pengirimnya
	m := map[string]*groupAcc{}
	for i := range dgGroups * 3 {
		addGroup(m, fmt.Sprint("karangan ", i), "x", fmt.Sprint(i), "", "", 1)
	}
	if len(m) != dgGroups+1 || m[dgOther].g.N != dgGroups*2 || len(m[dgOther].versions) != dgGroups+1 {
		t.Errorf("%d kelompok, sisanya %+v", len(m), m[dgOther])
	}
}

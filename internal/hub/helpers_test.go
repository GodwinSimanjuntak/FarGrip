package hub

import (
	"encoding/hex"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"fargrip/internal/access"
	"fargrip/internal/account"
	"fargrip/internal/config"
	"fargrip/internal/proto"
	"fargrip/internal/relay"
	"fargrip/internal/testkit"
	"fargrip/internal/wake"
	"fargrip/web"

	"github.com/gorilla/websocket"
)

// Helpers that also stand in other folders, because they need what is inside them. Change both.

// from internal/account/acctclient_test.go

// fakeApp = aplikasi seperti yang dipanggil halamannya; akunnya tersimpan di memori (di Windows: config.json).
type fakeApp struct {
	account.AcctLocal
	mu   sync.Mutex
	sess proto.AcctSess
}

func newFakeApp(hub string, sess proto.AcctSess) *fakeApp {
	p := &fakeApp{sess: sess}
	p.AcctLocal = account.AcctLocal{
		NewPw: &sync.Mutex{},
		Pc:    testkit.AcctPC,
		Hub:   func() (string, string) { return hub, "" },
		Edit: func(f func(*proto.AcctSess) bool) {
			p.mu.Lock()
			defer p.mu.Unlock()
			if s := p.sess; f(&s) {
				p.sess = s
			}
		},
	}
	return p
}

func (p *fakeApp) post(body map[string]string) (int, map[string]any) {
	return testkit.PageCall(p.Serve, "POST", "/api/local/account", body)
}

// check = cek berkala dasbor: apakah token masih berlaku di hub.
func (p *fakeApp) check() (int, map[string]any) {
	return testkit.PageCall(p.Serve, "GET", "/api/local/account?check=1", nil)
}

// devs = daftar mesin akun untuk dasbor (GET, tiap 4 detik), atau menghapus satu mesin dari akun (POST).
func (p *fakeApp) devs(method string, body map[string]string) (int, map[string]any) {
	return testkit.PageCall(p.Devices, method, "/api/local/account/devices", body)
}

// fakeSMTP menerima email dari hub (mail.go); isi tiap email masuk ke msgs.
func fakeSMTP(t *testing.T) (*Mailer, chan string) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	msgs := make(chan string, 8)
	serve := func(nc net.Conn) {
		c := textproto.NewConn(nc)
		defer c.Close()
		c.PrintfLine("220 uji")
		for {
			line, err := c.ReadLine()
			if err != nil {
				return
			}
			switch verb, _, _ := strings.Cut(strings.ToUpper(line), " "); verb {
			case "DATA":
				c.PrintfLine("354 lanjut")
				b, _ := c.ReadDotBytes()
				msgs <- string(b)
				c.PrintfLine("250 ok")
			case "QUIT":
				c.PrintfLine("221 selesai")
				return
			default:
				c.PrintfLine("250 ok")
			}
		}
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go serve(c)
		}
	}()
	m, err := ParseMailer(ln.Addr().String() + "|||FarGrip <noreply@contoh.id>")
	if err != nil {
		t.Fatal(err)
	}
	return m, msgs
}

// realHub = hub sungguhan dengan akun dan email, di belakang pencatat permintaan.
func realHub(t *testing.T) (*testkit.FakeHub, *AccountStore, func() string) {
	mail, msgs := fakeSMTP(t)
	hub := NewHub(nil)
	if err := hub.EnableAccounts(filepath.Join(t.TempDir(), "acc.json"), mail); err != nil {
		t.Fatal(err)
	}
	code := func() string { // kode dari email terakhir, yang menyusul jawaban hub
		t.Helper()
		select {
		case m := <-msgs:
			id := regexp.MustCompile(`akun FarGrip Anda: (\d{6})\b`).FindStringSubmatchIndex(m)
			en := regexp.MustCompile(`FarGrip account password: (\d{6})\b`).FindStringSubmatchIndex(m)
			if id != nil && en != nil && en[0] < id[0] && m[id[2]:id[3]] == m[en[2]:en[3]] && regexp.MustCompile(`(?m)^Subject: FarGrip password code / .*password FarGrip`).MatchString(m) {
				return m[id[2]:id[3]] // bahasa Inggris dulu, lalu Indonesia, dengan kode yang sama
			}
			t.Fatalf("email tanpa kode, atau tidak dalam kedua bahasa: %s", m)
		case <-time.After(5 * time.Second):
			t.Fatal("hub tidak mengirim email")
		}
		return ""
	}
	return testkit.NewFakeHub(t, hub.Handler().ServeHTTP), hub.Accts, code
}

// hubPost = permintaan akun langsung ke hub, seperti aplikasi versi lama.
func hubPost(t *testing.T, hub, path, token string, body map[string]string) (int, map[string]any) {
	t.Helper()
	var out map[string]any
	code, err := proto.AcctDo("POST", hub, path, body, token, &out)
	if err != nil {
		t.Fatal(err)
	}
	return code, out
}

// from internal/account/acctrevoke_test.go

// revokeHub = hub sungguhan dengan akun dan email; code = kode dari email terakhir.
func revokeHub(t *testing.T) (srv *testkit.FakeHub, hub *Hub, code func() string) {
	t.Helper()
	// hub masih menulis berkas akun saat koneksi uji ditutup di akhir tes: folder dibersihkan sendiri (t.TempDir gagal)
	dir, err := os.MkdirTemp("", "bd-cabut")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { time.Sleep(50 * time.Millisecond); os.RemoveAll(dir) })
	mail, msgs := fakeSMTP(t)
	hub = NewHub(nil)
	if err := hub.EnableAccounts(filepath.Join(dir, "acc.json"), mail); err != nil {
		t.Fatal(err)
	}
	code = func() string {
		_, rest, _ := strings.Cut(<-msgs, "akun FarGrip Anda: ")
		return rest[:min(6, len(rest))]
	}
	return testkit.NewFakeHub(t, hub.Handler().ServeHTTP), hub, code
}

// regHost mendaftarkan satu host uji; kunci hostnya diturunkan dari id.
func regHost(t *testing.T, srv *testkit.FakeHub, id, tok string) inbox {
	t.Helper()
	c := testkit.HubDial(t, testkit.WsBase(srv.URL)+"/ws/host")
	c.WriteJSON(proto.Msg{T: "register", ID: id, Key: strings.Repeat(id, 4), Name: "PC-" + id[:3], Token: tok})
	in := hubInbox(c)
	in.expect(t, "registered")
	return in
}

// from internal/config/configfile_test.go

// save menulis c utuh ke config.json uji. Program sungguhan menyimpan lewat ConfigDisk miliknya.
func saveConfig(c *config.Config) { new(config.ConfigDisk).Save(c) }

// from internal/access/connauth_test.go

type fakeWS struct {
	mu  sync.Mutex
	out []proto.Msg
}

func (f *fakeWS) Send(m any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.out = append(f.out, m.(proto.Msg))
	return nil
}

func (f *fakeWS) last() proto.Msg {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.out) == 0 {
		return proto.Msg{}
	}
	return f.out[len(f.out)-1]
}

type passed struct {
	m  proto.Msg
	ke []byte
}

func testGate(c access.AuthConf) (*access.AuthGate, *[]passed) {
	var mu sync.Mutex
	var got []passed
	g := access.NewAuthGate(func() access.AuthConf { return c }, func(_ access.Sender, m proto.Msg, ke []byte) {
		mu.Lock()
		got = append(got, passed{m, ke})
		mu.Unlock()
	})
	return g, &got
}

// acctSecretsFast = AcctSecrets dengan iterasi kecil, khusus uji (bentuk keluarannya sama).
func acctSecretsFast(email, pw string) (string, string) {
	a := proto.PakeWHex("uji-auth", email, pw)
	d := proto.PakeWHex("uji-dev", email, pw)
	return a, d
}

// from internal/account/connauth_test.go

func goClient(t *testing.T, base, mode, secret string) string {
	t.Helper()
	return goClientAs(t, base, mode, secret, "")
}

// goClientAs = goClient yang menyebut ID PC-nya sendiri (caller).
func goClientAs(t *testing.T, base, mode, secret, caller string) string {
	t.Helper()
	return goClientFor(t, base, mode, secret, caller, 5*time.Second)
}

// goClientFor = goClientAs yang menunggu paling lama limit.
func goClientFor(t *testing.T, base, mode, secret, caller string, limit time.Duration) string {
	t.Helper()
	conn, _, err := websocket.DefaultDialer.Dial(base+"/ws/client", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetReadDeadline(time.Now().Add(limit))
	pc := proto.NewPakeClient(testkit.HostIDForTest, mode, "", "GO-UJI", proto.PakeW(mode, testkit.HostIDForTest, secret), nil)
	conn.WriteJSON(proto.Msg{T: "connect", ID: testkit.HostIDForTest, V: 2, Mode: mode, Name: "GO-UJI", Pake: hex.EncodeToString(pc.PA), Caller: caller})
	var keys proto.PakeKeys
	for {
		var m proto.Msg
		if err := conn.ReadJSON(&m); err != nil {
			return "putus: " + err.Error()
		}
		switch m.T {
		case "pake":
			k, ok := pc.Finish(m.Pake, m.Conf)
			if !ok {
				return "wrong"
			}
			keys = k
			conn.WriteJSON(proto.Msg{T: "pake-ok", Conf: hex.EncodeToString(k.CA)})
		case "offer":
			if !proto.SdpMACOK(keys.Ke, "offer", m.SDP, m.Mac) {
				return "tampered"
			}
			sdp := "v=0\r\na=fingerprint:sha-256 01:02\r\n"
			conn.WriteJSON(proto.Msg{T: "answer", SDP: sdp, Mac: proto.SdpMAC(keys.Ke, "answer", sdp)})
		case "done":
			return "ok"
		case "reject", "error":
			return m.Reason
		case "bye": // koneksi host ke hub putus di tengah percobaan ini: tidak akan ada jawaban lagi
			return "bye: " + m.Reason
		}
	}
}

// from internal/transfer/fslocal_test.go

// useLocalToken memasang token API lokal (hub.go) selama satu tes.
func useLocalToken(t *testing.T, tok string) {
	old := LocalToken
	LocalToken = tok
	t.Cleanup(func() { LocalToken = old })
}

// from internal/relay/relay_test.go

// testRelay = relay bawaan di 127.0.0.1. loopback = izinkan tujuan loopback (dua peer uji di mesin ini);
// tanpa itu aturan tujuan sama dengan di VPS.
func testRelay(t *testing.T, loopback bool) *relay.RelayServer {
	return testRelayAt(t, "127.0.0.1", loopback)
}

// testRelayAt: ip = alamat relay yang diumumkan ke client.
func testRelayAt(t *testing.T, ip string, loopback bool) *relay.RelayServer {
	t.Helper()
	c := relay.RelayConfig{Listen: "127.0.0.1:0", IP: ip, Ports: "51000-51999"}
	if loopback {
		c.AllowPeer = func(ip net.IP) bool { return ip.IsLoopback() || relay.RelayPeerOK(ip) }
	}
	r, err := relay.StartRelay(c)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	return r
}

// from web/web_test.go

// readWeb = isi berkas web dengan akhir baris LF: di Windows git memberinya CRLF.
func readWeb(t *testing.T, name string) string {
	t.Helper()
	b, err := fs.ReadFile(web.FS, name)
	if err != nil {
		t.Fatalf("baca %s: %v", name, err)
	}
	return strings.ReplaceAll(string(b), "\r\n", "\n")
}

// from internal/wake/wol_test.go

var (
	wolRing  = wake.OpenRing(testkit.WolKey)
	wolAlien = wake.OpenRing(testkit.WolKeyAlien)
)

func testNet(ip, gw string, bits int) wake.HomeNet {
	return wake.HomeNet{Wired: true, Ip: net.ParseIP(ip), Gw: net.ParseIP(gw), Bits: bits}
}

// testHome = jaringan di belakang router tiruan; testTag = tandanya dengan kunci uji.
func testHome(gwLast byte) string {
	return wake.HomeID(testNet("192.0.2.10", "192.0.2.1", 24), net.HardwareAddr{2, 0, 0, 0, 1, gwLast})
}

func testTag(gwLast byte) string { return wolRing[0].Tag(testHome(gwLast)) }

// from internal/host/wol_test.go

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
	h.Accts.Mu.Lock()
	defer h.Accts.Mu.Unlock()
	if h.Accts.Users[email] == nil {
		h.Accts.Users[email] = &AcctUser{Email: email}
	}
	return h.Accts.Issue(email)
}

// host mendaftarkan PC versi sekarang (key terisi) atau versi 15–21 Desember (key kosong: tanpa field baru).
func (h *wolHub) host(id, tok, key, home string, macs []string, relayOff bool) (inbox, func()) {
	h.t.Helper()
	m := proto.Msg{T: "register", ID: id, Key: strings.Repeat("k", 20) + id, Name: "PC-" + id[:3], Token: tok, Macs: macs}
	if key != "" {
		wake.WolRegister(&m, wake.WolConf{Ring: wake.OpenRing(key), Home: home, Off: relayOff}, macs)
	}
	c := testkit.HubDial(h.t, "ws"+strings.TrimPrefix(h.url, "http")+"/ws/host")
	if err := c.WriteJSON(m); err != nil {
		h.t.Fatal(err)
	}
	raw, in := hubInbox(c), make(inbox, 32)
	go func() { // penjaga versi sekarang memastikan perintah bangun
		defer close(in)
		for m := range raw {
			if m.T == "wol" && key != "" {
				c.WriteJSON(proto.Msg{T: "wol", SID: m.SID, Reason: "sent"})
			}
			in <- m
		}
	}()
	in.expect(h.t, "registered")
	return in, func() {
		h.t.Helper()
		c.Close()
		for i := 0; ; i++ {
			h.Mu.Lock()
			gone := h.Hosts[id] == nil
			h.Mu.Unlock()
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

func (h *wolHub) wake(method, tok, id, sig string) (int, wake.WakeHub) {
	h.t.Helper()
	var out wake.WakeHub
	path, body := "wake?id="+id, any(nil)
	if method == http.MethodPost {
		path, body = "wake", map[string]string{"id": id}
		if sig != "" {
			body = map[string]string{"id": id, "sig": sig}
		}
	}
	code, err := proto.AcctDo(method, h.url, path, body, tok, &out)
	if err != nil {
		h.t.Fatal(err)
	}
	slices.Sort(out.Relays)
	return code, out
}

// rested: jeda antarperintah per penjaga dianggap sudah lewat.
func (h *wolHub) rested() {
	h.Mu.Lock()
	defer h.Mu.Unlock()
	for _, hh := range h.Hosts {
		hh.WokeAt = time.Time{}
	}
}

func (h *wolHub) dev(email, id string) AcctDev {
	for _, d := range h.Accts.Devices(email) {
		if d.ID == id {
			return d
		}
	}
	return AcctDev{}
}

// from internal/host/wolkey_test.go

// simPC = host seperti di host_windows.go (daftar, gerbang sambungan, penjaga, kunci bangun), tanpa Windows.
type simPC struct {
	t        *testing.T
	hub      string
	gw       byte // router tiruan; 0 = jaringannya tidak dikenal
	macs     []string
	noAcct   bool
	noRemote bool
	headless bool
	mute     bool // menerima perintah bangun tetapi tidak menjawab (PC yang baru saja mati)

	mu     sync.Mutex
	cfg    config.Config
	ws     *proto.WsConn
	stop   bool
	reg    proto.Msg // pendaftaran terakhir
	conns  int       // permintaan sambung yang sampai
	gave   int       // kunci bangun yang diserahkan
	sent   [][]string
	keeper *wake.WakeKeeper
	gate   *access.AuthGate
	relay  wake.WolGate
}

func (p *simPC) conf() wake.WolConf {
	p.mu.Lock()
	defer p.mu.Unlock()
	home := ""
	if p.gw != 0 {
		home = testHome(p.gw)
	}
	return wake.WolConf{Token: p.cfg.AcctToken, Ring: wake.OpenRing(p.cfg.WakeKeys), Home: home, Off: p.cfg.AcctKey == ""}
}

func (p *simPC) start() {
	p.gate = access.NewAuthGate(func() access.AuthConf {
		p.mu.Lock()
		defer p.mu.Unlock()
		return access.AuthConf{ID: p.cfg.ID, Password: "pw-" + p.cfg.ID, AcctKey: p.cfg.AcctKey, NoAcct: p.noAcct, NoRemote: p.noRemote}
	}, func(ws access.Sender, m proto.Msg, ke []byte) {
		p.mu.Lock()
		r := wake.WakeKeyReply(m, ke, p.cfg.AcctKey, p.cfg.WakeKeys)
		if r.T == "done" {
			p.gave++
		}
		p.mu.Unlock()
		ws.Send(r)
	})
	p.keeper = &wake.WakeKeeper{Id: p.cfg.ID, Name: "PC-" + p.cfg.ID, Dial: websocket.DefaultDialer, Hub: func() (string, string) { return p.hub, "" },
		Headless: p.headless, Unit: 10 * time.Millisecond, Poke: make(chan struct{}, 1),
		State: func() (proto.AcctSess, string) {
			p.mu.Lock()
			defer p.mu.Unlock()
			return proto.AcctSess{Email: p.cfg.AcctEmail, Token: p.cfg.AcctToken, Key: p.cfg.AcctKey}, p.cfg.WakeKeys
		},
		Add: func(acctKey, keys string) {
			p.mu.Lock()
			changed, ws := p.cfg.LearnWakeKeys(acctKey, keys), p.ws
			p.mu.Unlock()
			if changed && ws != nil {
				ws.Close()
			}
		}}
	go func() {
		for p.connect() {
		}
	}()
	go p.keeper.Run()
}

// connect = satu koneksi ke hub; false = selesai.
func (p *simPC) connect() bool {
	c, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(p.hub, "http")+"/ws/host", nil)
	if err != nil {
		return false
	}
	ws := proto.NewWS(c)
	defer ws.Close()
	cf := p.conf()
	reg := proto.Msg{T: "register", ID: p.cfg.ID, Key: strings.Repeat("k", 20) + p.cfg.ID, Name: "PC-" + p.cfg.ID[:3], Token: cf.Token}
	wake.WolRegister(&reg, cf, p.macs)
	p.mu.Lock()
	p.ws, p.reg = ws, reg
	stop := p.stop
	p.mu.Unlock()
	if stop {
		return false
	}
	ws.Send(reg)
	for {
		var m proto.Msg
		if c.ReadJSON(&m) != nil {
			p.mu.Lock()
			defer p.mu.Unlock()
			return !p.stop
		}
		switch m.T {
		case "registered", "acct-devs":
			p.keeper.See()
		case "connect":
			p.mu.Lock()
			p.conns++
			p.mu.Unlock()
			p.gate.Connect(ws, m)
		case "pake-ok":
			p.gate.Confirm(ws, m)
		case "bye":
			p.gate.Drop(ws, m.SID)
		case "wol":
			if p.mute {
				continue
			}
			p.relay.Handle(p.conf(), m, time.Now(), func(macs []string) int {
				p.mu.Lock()
				defer p.mu.Unlock()
				p.sent = append(p.sent, macs)
				return len(macs)
			}, func(what string) { ws.Send(proto.Msg{T: "wol", SID: m.SID, Reason: what}) })
		}
	}
}

// off mematikan PC itu dan menunggu hub mengetahuinya.
func (p *simPC) off(h *wolHub) {
	p.mu.Lock()
	p.stop = true
	p.cfg.AcctToken = "" // penjaga kuncinya ikut diam
	ws := p.ws
	p.mu.Unlock()
	if ws != nil {
		ws.Close()
	}
	h.until(p.cfg.ID+" offline", func() bool { h.Mu.Lock(); defer h.Mu.Unlock(); return h.Hosts[p.cfg.ID] == nil })
}

func (p *simPC) ring() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return strings.Fields(p.cfg.WakeKeys)
}

func (p *simPC) count(n *int) int { p.mu.Lock(); defer p.mu.Unlock(); return *n }

func (p *simPC) sends() int { p.mu.Lock(); defer p.mu.Unlock(); return len(p.sent) }

// pc menyalakan sebuah PC di akun a@contoh.id.
func (h *wolHub) pc(id string, gw byte, macs []string, f func(*simPC)) *simPC {
	p := &simPC{t: h.t, hub: h.url, gw: gw, macs: macs, cfg: config.Config{ID: id, AcctEmail: "a@contoh.id", AcctKey: testkit.SimKey}}
	if f != nil {
		f(p)
	}
	if p.cfg.AcctToken == "" {
		p.cfg.AcctToken = h.token("a@contoh.id")
	}
	h.t.Cleanup(func() { p.off(h) })
	p.start()
	return p
}

func (h *wolHub) until(what string, f func() bool) {
	h.t.Helper()
	for end := time.Now().Add(8 * time.Second); !f(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			h.t.Fatal("tidak pernah: ", what)
		}
	}
}

func (h *wolHub) app(p *simPC, sent *testkit.WolSent) wake.WakeApp {
	return wake.WakeApp{Hub: func() (string, string) { return h.url, "" }, Conf: p.conf(), Send: sent.Send}
}

func (p *simPC) reg0() proto.Msg { p.mu.Lock(); defer p.mu.Unlock(); return p.reg }

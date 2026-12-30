package main

// Kunci bangun: serah terimanya antar-PC lewat hub dan gerbang sungguhan (waktunya dipersingkat 100 kali), yang harus
// ditolak, dan bahwa tidak ada yang keluar dari PC bergantung pada kunci akun.

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

const simKey = "kunci-akun-uji"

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
	cfg    Config
	ws     *wsConn
	stop   bool
	reg    Msg // pendaftaran terakhir
	conns  int // permintaan sambung yang sampai
	gave   int // kunci bangun yang diserahkan
	sent   [][]string
	keeper *wakeKeeper
	gate   *authGate
	relay  wolGate
}

func (p *simPC) conf() wolConf {
	p.mu.Lock()
	defer p.mu.Unlock()
	home := ""
	if p.gw != 0 {
		home = testHome(p.gw)
	}
	return wolConf{Token: p.cfg.AcctToken, Ring: openRing(p.cfg.WakeKeys), Home: home, Off: p.cfg.AcctKey == ""}
}

func (p *simPC) start() {
	p.gate = newAuthGate(func() authConf {
		p.mu.Lock()
		defer p.mu.Unlock()
		return authConf{ID: p.cfg.ID, Password: "pw-" + p.cfg.ID, AcctKey: p.cfg.AcctKey, NoAcct: p.noAcct, NoRemote: p.noRemote}
	}, func(ws sender, m Msg, ke []byte) {
		p.mu.Lock()
		r := wakeKeyReply(m, ke, p.cfg.AcctKey, p.cfg.WakeKeys)
		if r.T == "done" {
			p.gave++
		}
		p.mu.Unlock()
		ws.send(r)
	})
	p.keeper = &wakeKeeper{id: p.cfg.ID, name: "PC-" + p.cfg.ID, dial: websocket.DefaultDialer, hub: func() (string, string) { return p.hub, "" },
		headless: p.headless, unit: 10 * time.Millisecond, poke: make(chan struct{}, 1),
		state: func() (acctSess, string) {
			p.mu.Lock()
			defer p.mu.Unlock()
			return acctSess{p.cfg.AcctEmail, p.cfg.AcctToken, p.cfg.AcctKey}, p.cfg.WakeKeys
		},
		add: func(acctKey, keys string) {
			p.mu.Lock()
			changed, ws := p.cfg.learnWakeKeys(acctKey, keys), p.ws
			p.mu.Unlock()
			if changed && ws != nil {
				ws.close()
			}
		}}
	go func() {
		for p.connect() {
		}
	}()
	go p.keeper.run()
}

// connect = satu koneksi ke hub; false = selesai.
func (p *simPC) connect() bool {
	c, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(p.hub, "http")+"/ws/host", nil)
	if err != nil {
		return false
	}
	ws := newWS(c)
	defer ws.close()
	cf := p.conf()
	reg := Msg{T: "register", ID: p.cfg.ID, Key: strings.Repeat("k", 20) + p.cfg.ID, Name: "PC-" + p.cfg.ID[:3], Token: cf.Token}
	wolRegister(&reg, cf, p.macs)
	p.mu.Lock()
	p.ws, p.reg = ws, reg
	stop := p.stop
	p.mu.Unlock()
	if stop {
		return false
	}
	ws.send(reg)
	for {
		var m Msg
		if c.ReadJSON(&m) != nil {
			p.mu.Lock()
			defer p.mu.Unlock()
			return !p.stop
		}
		switch m.T {
		case "registered", "acct-devs":
			p.keeper.see()
		case "connect":
			p.mu.Lock()
			p.conns++
			p.mu.Unlock()
			p.gate.connect(ws, m)
		case "pake-ok":
			p.gate.confirm(ws, m)
		case "bye":
			p.gate.drop(ws, m.SID)
		case "wol":
			if p.mute {
				continue
			}
			p.relay.handle(p.conf(), m, time.Now(), func(macs []string) int {
				p.mu.Lock()
				defer p.mu.Unlock()
				p.sent = append(p.sent, macs)
				return len(macs)
			}, func(what string) { ws.send(Msg{T: "wol", SID: m.SID, Reason: what}) })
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
		ws.close()
	}
	h.until(p.cfg.ID+" offline", func() bool { h.mu.Lock(); defer h.mu.Unlock(); return h.hosts[p.cfg.ID] == nil })
}

func (p *simPC) ring() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return strings.Fields(p.cfg.WakeKeys)
}

func (p *simPC) count(n *int) int { p.mu.Lock(); defer p.mu.Unlock(); return *n }
func (p *simPC) sends() int       { p.mu.Lock(); defer p.mu.Unlock(); return len(p.sent) }

// newSimHub = hub sungguhan; batas percobaan per alamat dilonggarkan, karena semua PC tiruan memakai alamat yang sama.
func newSimHub(t *testing.T) *wolHub {
	h := newWolHub(t)
	h.limiter.near.n, h.regLim.near.n, h.claimLim.near.n = 1000, 1000, 1000
	return h
}

// pc menyalakan sebuah PC di akun a@contoh.id.
func (h *wolHub) pc(id string, gw byte, macs []string, f func(*simPC)) *simPC {
	p := &simPC{t: h.t, hub: h.url, gw: gw, macs: macs, cfg: Config{ID: id, AcctEmail: "a@contoh.id", AcctKey: simKey}}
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

// know: PC a bisa memeriksa yang ditandatangani b.
func know(a, b *simPC) bool {
	ka, kb := a.ring(), b.ring()
	return len(kb) > 0 && slices.Contains(ka, kb[0])
}

func (h *wolHub) app(p *simPC, sent *wolSent) wakeApp {
	return wakeApp{hub: func() (string, string) { return h.url, "" }, conf: p.conf(), send: sent.send}
}

func withKeys(keys string) func(*simPC) { return func(p *simPC) { p.cfg.WakeKeys = keys } }

// PC-PC satu akun mendapat kunci bangun yang sama walau akses akun dan akses remote dimatikan di semuanya, dan PC yang mati
// dibangunkan lewat penjaga yang tidak pernah bertemu dengannya: penjaga itu mendapat kuncinya dari PC ketiga.
func TestWakeKeysShared(t *testing.T) {
	h := newSimHub(t)
	off := func(p *simPC) { p.noAcct, p.noRemote = true, true }
	target := h.pc(wolTarget, 1, wolMacs, off)
	laptop := h.pc("200000001", 2, nil, off)
	h.until("bertukar", func() bool {
		return know(laptop, target) && know(target, laptop) && h.dev("a@contoh.id", wolTarget).Sig != ""
	})
	target.off(h)
	guard := h.pc("200000002", 1, nil, off) // baru dipasang, tidak pernah melihat PC tujuan
	h.until("penjaga mengenal keduanya", func() bool { return know(guard, laptop) && know(guard, target) })
	h.until("mendaftar ulang", func() bool { _, r := h.wake("GET", laptop.conf().Token, wolTarget, ""); return r.Net == "same" })
	// seperti aplikasi lama: hanya token, tanpa tanda tangan
	if code, r := h.wake("POST", h.token("a@contoh.id"), wolTarget, ""); code != 200 || r.Net != "same" || !slices.Equal(r.Relays, []string{"200000002"}) || guard.sends() != 1 {
		t.Fatalf("hanya token: %d %+v, penjaga mengirim %d kali", code, r, guard.sends())
	}
}

// Kunci pertama tidak pernah berganti, juga saat kunci lain muncul: catatan PC yang sudah mati tetap bisa diperiksa, dan dua
// PC dengan kunci berbeda saling memeriksa.
func TestWakeKeyStays(t *testing.T) {
	h := newSimHub(t)
	ka, kb := strings.Repeat("a1", 32), strings.Repeat("b2", 32)
	a := h.pc(wolTarget, 1, wolMacs, withKeys(ka))
	h.until("a terdaftar", func() bool { return h.dev("a@contoh.id", wolTarget).Sig != "" })
	before := h.dev("a@contoh.id", wolTarget)
	b := h.pc("200000001", 1, nil, withKeys(kb))
	h.until("saling kenal", func() bool { return know(a, b) && know(b, a) })
	h.until("a mendaftar ulang", func() bool { return len(a.reg0().Nets) == 2 })
	if !slices.Equal(a.ring(), []string{ka, kb}) || !slices.Equal(b.ring(), []string{kb, ka}) {
		t.Fatal("kunci pertama berganti, atau ada yang hilang")
	}
	if d := h.dev("a@contoh.id", wolTarget); d.Net != before.Net || d.Sig != before.Sig {
		t.Fatal("tanda tangan yang tersimpan berubah karena kunci lain muncul")
	}
	a.off(h)
	c := h.pc("200000002", 1, nil, withKeys(kb)) // hanya punya kunci b; mengenal a lewat b
	h.until("c belajar dari b", func() bool { return know(c, a) })
	b.off(h)
	h.until("c mendaftar ulang", func() bool { _, r := h.wake("GET", h.token("a@contoh.id"), wolTarget, ""); return r.Net == "same" })
	if _, r := h.wake("POST", h.token("a@contoh.id"), wolTarget, ""); r.Net != "same" || c.sends() != 1 {
		t.Fatalf("%+v, penjaga mengirim %d kali", r, c.sends())
	}
}

func (p *simPC) reg0() Msg { p.mu.Lock(); defer p.mu.Unlock(); return p.reg }

// PC palsu dengan token akun tapi tanpa kunci akun: tidak mendapat kunci, ditanya sekali oleh tiap PC, dan tidak
// menghalangi siapa pun.
func TestFalseHolder(t *testing.T) {
	h := newSimHub(t)
	alien := strings.Repeat("ee", 32)
	fake := h.pc("100000000", 1, nil, func(p *simPC) { p.cfg.AcctKey, p.cfg.WakeKeys = "kunci lain", alien })
	a := h.pc("200000001", 1, nil, nil)
	h.until("a bertanya ke PC palsu, lalu membuat kunci sendiri", func() bool { return fake.count(&fake.conns) == 1 && len(a.ring()) == 1 })
	b := h.pc("200000002", 1, nil, nil)
	h.until("PC asli saling kenal", func() bool { return know(a, b) && know(b, a) })
	h.until("b bertanya ke PC palsu", func() bool { return fake.count(&fake.conns) == 2 })
	time.Sleep(time.Second) // = 100 detik
	if n := fake.count(&fake.conns); n != 2 || fake.count(&fake.gave) != 0 {
		t.Fatalf("PC palsu ditanya %d kali", n)
	}
	for _, p := range []*simPC{a, b} {
		if slices.Contains(p.ring(), alien) || slices.Contains(fake.ring(), p.ring()[0]) {
			t.Fatal("kunci berpindah ke atau dari PC palsu")
		}
	}
}

// Host tanpa jendela tidak bisa menyimpan, jadi tidak membuat kunci; ia tetap memakai yang diberikan PC lain.
func TestHeadlessMakesNoKey(t *testing.T) {
	h := newSimHub(t)
	p := h.pc("200000001", 1, nil, func(p *simPC) { p.headless = true })
	time.Sleep(time.Second) // = 100 detik; yang lain paling lama 60
	if len(p.ring()) != 0 {
		t.Fatal("host tanpa jendela membuat kunci")
	}
	a := h.pc("200000002", 1, nil, nil)
	h.until("dapat dari PC lain", func() bool { return know(p, a) })
}

// Siapa pun tanpa token akun itu, dan pemilik password PC, tidak mendapat kunci; PC yang menolak akses akun bahkan tidak
// menjawab PAKE-nya.
func TestWakeKeyRefusals(t *testing.T) {
	h := newSimHub(t)
	open := h.pc("200000001", 1, nil, withKeys(wolKey))
	h.pc("200000002", 1, nil, func(p *simPC) { p.noAcct, p.cfg.WakeKeys = true, wolKey })
	h.pc("200000003", 1, nil, func(p *simPC) { p.noRemote, p.cfg.WakeKeys = true, wolKey })
	h.until("semua online", func() bool { h.mu.Lock(); defer h.mu.Unlock(); return len(h.hosts) == 3 })
	mine, alien := h.token("a@contoh.id"), h.token("b@contoh.id")
	for _, c := range []struct{ name, id, tok, key, want string }{
		{"token dan kunci akun, akses akun mati", "200000002", mine, simKey, ""},
		{"token dan kunci akun, akses remote mati", "200000003", mine, simKey, ""},
		{"tanpa token, akses akun mati", "200000002", "", simKey, "acct-disabled"},
		{"token akun lain, akses akun mati", "200000002", alien, simKey, "acct-disabled"},
		{"tanpa token, akses remote mati", "200000003", "", simKey, "disabled"},
		{"token akun lain, akses remote mati", "200000003", alien, simKey, "disabled"},
		{"kunci akun salah, akses akun mati", "200000002", mine, "x", errWakeProof.Error()},
		{"kunci akun salah", "200000001", mine, "x", errWakeProof.Error()},
	} {
		keys, err := askWakeKeys(websocket.DefaultDialer, h.url, c.id, acctSess{"", c.tok, c.key}, "X")
		if got := fmt.Sprint(err); (err == nil) != (c.want == "") || (err != nil && (got != c.want || keys != "")) || (err == nil && keys != wolKey) {
			t.Errorf("%s: %v, mau %q", c.name, err, c.want)
		}
	}
	// password PC yang benar tidak cukup
	c := hubDial(t, "ws"+strings.TrimPrefix(h.url, "http")+"/ws/client")
	pc := newPakeClient("200000001", "pw", wakeKeyAction, "X", pakeW("pw", "200000001", "pw-200000001"), nil)
	c.WriteJSON(Msg{T: "connect", ID: "200000001", V: 2, Mode: "pw", Token: mine, Action: wakeKeyAction, Name: "X", Pake: hex.EncodeToString(pc.pA)})
	in := hubInbox(c)
	m := in.expect(t, "pake")
	k, ok := pc.finish(m.Pake, m.Conf)
	if !ok {
		t.Fatal("password PC benar")
	}
	c.WriteJSON(Msg{T: "pake-ok", Conf: hex.EncodeToString(k.cA)})
	if m = in.expect(t, "reject"); m.Reason != "bad-action" || m.SDP != "" || open.count(&open.gave) != 0 {
		t.Fatalf("mode password: %+v", m)
	}
}

// Tanda acct di pesan connect berasal dari hub, hanya untuk aksi kunci-bangun, dan tidak pernah dari pemanggil.
func TestHubMarksOwnAccount(t *testing.T) {
	h := newSimHub(t)
	mine, alien := h.token("a@contoh.id"), h.token("b@contoh.id")
	acct, _ := h.host("200000001", h.token("a@contoh.id"), wolKey, "", nil, false)
	none, _ := h.host("200000002", "", "", "", nil, false)
	for _, x := range []struct {
		name, id, tok, action string
		in                    inbox
		want                  bool
	}{
		{"akun yang sama", "200000001", mine, wakeKeyAction, acct, true},
		{"akun yang sama, sambungan biasa", "200000001", mine, "", acct, false},
		{"akun lain", "200000001", alien, wakeKeyAction, acct, false},
		{"tanpa token", "200000001", "", wakeKeyAction, acct, false},
		{"PC tanpa akun", "200000002", mine, wakeKeyAction, none, false},
		{"PC tanpa akun, tanpa token", "200000002", "", wakeKeyAction, none, false},
	} {
		c := hubDial(t, "ws"+strings.TrimPrefix(h.url, "http")+"/ws/client")
		c.WriteJSON(Msg{T: "connect", ID: x.id, V: 2, Mode: "acct", Token: x.tok, Action: x.action, Acct: true})
		if m := x.in.expect(t, "connect"); m.Acct != x.want || m.Token != "" {
			t.Errorf("%s: %+v", x.name, m)
		}
	}
}

// PC yang menolak akses akun atau akses remote menjawab paling banyak 5 percobaan salah per jam, dari semua alamat bersama.
func TestWakeAskLimit(t *testing.T) {
	try := func(g *authGate, i int, key string) string {
		ws, sid := &fakeWS{}, fmt.Sprint("s", i)
		pc := newPakeClient(testHostID, "acct", wakeKeyAction, "X", pakeW("acct", testHostID, key), nil)
		g.connect(ws, Msg{T: "connect", SID: sid, V: 2, Mode: "acct", Action: wakeKeyAction, Acct: true, Name: "X", From: fmt.Sprintf("10.0.%d.1", i), Pake: hex.EncodeToString(pc.pA)})
		m := ws.last()
		if m.T == "reject" {
			return m.Reason
		}
		k, ok := pc.finish(m.Pake, m.Conf)
		if !ok {
			g.drop(ws, sid)
			return "salah"
		}
		g.confirm(ws, Msg{T: "pake-ok", SID: sid, Conf: hex.EncodeToString(k.cA)})
		return ""
	}
	for name, x := range map[string]struct {
		c    authConf
		want string
	}{
		"akses akun mati":   {authConf{ID: testHostID, AcctKey: simKey, NoAcct: true}, "rate-limit"},
		"akses remote mati": {authConf{ID: testHostID, AcctKey: simKey, NoRemote: true}, "rate-limit"},
		"keduanya menyala":  {authConf{ID: testHostID, AcctKey: simKey}, ""},
	} {
		g, got := testGate(x.c)
		for i := range 20 { // yang benar tidak memakan jatah
			if r := try(g, i, simKey); r != "" {
				t.Fatalf("%s: permintaan sah ke-%d: %q", name, i, r)
			}
		}
		for i := range 5 {
			if r := try(g, 30+i, "tebakan"); r != "salah" {
				t.Fatalf("%s: tebakan ke-%d: %q", name, i, r)
			}
		}
		if r := try(g, 40, simKey); r != x.want || len(*got) != 20+map[string]int{"": 1}[x.want] {
			t.Errorf("%s: sesudah 5 tebakan: %q, mau %q", name, r, x.want)
		}
	}
}

// wakeVia menjalankan satu serah terima lewat hub yang boleh mengubah pesan: up = dari yang meminta, down = dari yang diminta.
// host = keadaan PC yang diminta; berubah selagi berjalan.
func wakeVia(t *testing.T, host *authConf, up func(*Msg), down func(Msg) []Msg) (string, error) {
	t.Helper()
	g := newAuthGate(func() authConf { return *host }, func(ws sender, m Msg, ke []byte) { ws.send(wakeKeyReply(m, ke, host.AcctKey, wolKey)) })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		ws := &sendFunc{func(m Msg) {
			for _, x := range down(m) {
				c.WriteJSON(x)
			}
		}}
		for {
			var m Msg
			if c.ReadJSON(&m) != nil {
				return
			}
			m.SID, m.Acct = "s1", true // seperti hub versi ini
			up(&m)
			if m.T == "connect" {
				g.connect(ws, m)
			} else {
				g.confirm(ws, m)
			}
		}
	}))
	defer srv.Close()
	return askWakeKeys(websocket.DefaultDialer, srv.URL, testHostID, acctSess{"", "tok", simKey}, "X")
}

type sendFunc struct{ f func(Msg) }

func (s *sendFunc) send(m any) error { s.f(m.(Msg)); return nil }

// Hub yang mengubah aksi, PC, atau jawabannya, mengulang jawaban lama, atau menjawab sebelum bukti kunci akun; juga
// password akun yang berganti di tengah jalan.
func TestWakeKeyHandoverTampered(t *testing.T) {
	same := func(m Msg) []Msg { return []Msg{m} }
	nop := func(*Msg) {}
	on := func(typ string, f func(m Msg) []Msg) func(Msg) []Msg {
		return func(m Msg) []Msg {
			if m.T == typ {
				return f(m)
			}
			return []Msg{m}
		}
	}
	full := authConf{ID: testHostID, Password: "pw", AcctKey: simKey, NoAcct: true, NoRemote: true}
	var earlier Msg // jawaban sah dari serah terima sebelumnya
	host := full
	if keys, err := wakeVia(t, &host, nop, on("done", func(m Msg) []Msg { earlier = m; return []Msg{m} })); err != nil || keys != wolKey {
		t.Fatalf("tanpa gangguan: %q, %v", keys, err)
	}
	forged := Msg{T: "done", SDP: earlier.SDP}
	g := wakeSealer(nil) // hub tidak punya kunci sesinya, jadi menebak yang kosong
	n := make([]byte, g.NonceSize())
	forged.SDP = hex.EncodeToString(g.Seal(n, n, []byte(strings.Repeat("ee", 32)), nil))
	open := full
	open.NoAcct, open.NoRemote = false, false
	other := full
	other.ID = "200000009" // PC lain di akun yang sama
	bad := errWakeProof.Error()
	for _, c := range []struct {
		name string
		host authConf
		up   func(*Msg)
		down func(Msg) []Msg
		want string
	}{
		{"hub lama tanpa tanda, akses mati", full, func(m *Msg) { m.Acct = false }, same, "disabled"},
		{"aksi diganti", open, func(m *Msg) { m.Action = "shutdown" }, same, bad},
		{"aksi dilepas", open, func(m *Msg) { m.Action = "" }, same, bad},
		{"PC lain yang menjawab", other, nop, same, bad},
		{"nama diganti", full, func(m *Msg) { m.Name = "Y" }, same, bad},
		{"jawaban diubah", full, nop, on("done", func(m Msg) []Msg {
			m.SDP = m.SDP[:len(m.SDP)-1] + map[bool]string{true: "1", false: "0"}[strings.HasSuffix(m.SDP, "0")]
			return []Msg{m}
		}), bad},
		{"jawaban dipotong", full, nop, on("done", func(m Msg) []Msg { m.SDP = m.SDP[:8]; return []Msg{m} }), bad},
		{"jawaban lama diulang", full, nop, on("done", func(Msg) []Msg { return []Msg{earlier} }), bad},
		{"jawaban lama sebelum bukti", full, nop, on("pake", func(m Msg) []Msg { return []Msg{earlier, m} }), bad},
		{"jawaban karangan sebelum bukti", full, nop, on("pake", func(m Msg) []Msg { return []Msg{forged, m} }), bad},
		{"PC itu keluar dari hub", full, nop, on("pake", func(Msg) []Msg { return []Msg{{T: "bye", Reason: "host-offline"}} }), "host-offline"},
	} {
		host = c.host
		start := time.Now()
		keys, err := wakeVia(t, &host, c.up, c.down)
		if err == nil || err.Error() != c.want || keys != "" || errors.Is(err, errWakeProof) != (c.want == bad) || time.Since(start) > 5*time.Second {
			t.Errorf("%s: %q, %v, mau %q", c.name, keys, err, c.want)
		}
	}

	// password akun berganti di PC yang diminta: sebelum bukti pemanggil diperiksa, atau sesudahnya
	for now, want := range map[string]string{"": "acct-none", "kunci-baru": "acct-bad"} {
		host = full
		change := func(m *Msg) {
			if m.T == "pake-ok" {
				host.AcctKey = now
			}
		}
		if keys, err := wakeVia(t, &host, change, same); err == nil || err.Error() != want || keys != "" {
			t.Errorf("password akun berganti di tengah jalan: %q, %v", keys, err)
		}
	}
	m := Msg{T: "connect", SID: "s1", Mode: "acct", Action: wakeKeyAction, cred: newSessCred("acct", simKey)}
	if r := wakeKeyReply(m, []byte("ke"), "kunci-baru", wolKey); r.T != "reject" || r.SDP != "" {
		t.Errorf("kunci akun baru: %+v", r)
	}
	// dan di PC yang meminta: kunci yang didapat dengan kunci akun lama tidak disimpan
	c := Config{AcctKey: "kunci-baru"}
	if c.learnWakeKeys(simKey, wolKey) || c.WakeKeys != "" || !c.learnWakeKeys("kunci-baru", wolKey) || c.WakeKeys != wolKey || c.learnWakeKeys("kunci-baru", wolKey) {
		t.Errorf("menyimpan kunci bangun: %+v", c)
	}
}

// Kunci bangun hilang di simpanan yang sama dengan kunci akunnya, dan tetap ada selama kunci akunnya sama.
func TestWakeKeysFollowAccountKey(t *testing.T) {
	for name, x := range map[string]struct {
		s    acctSess
		keep bool
	}{
		"token diganti, kunci akun sama": {acctSess{"a@contoh.id", "tok-baru", simKey}, true},
		"password akun baru":             {acctSess{"a@contoh.id", "tok-baru", "kunci-baru"}, false},
		"keluar dari akun":               {acctSess{}, false},
	} {
		c := Config{AcctEmail: "a@contoh.id", AcctToken: "tok", AcctKey: simKey, WakeKeys: wolKey}
		c.setAcct(x.s)
		if (c.WakeKeys == wolKey) != x.keep || (!x.keep && c.WakeKeys != "") || (acctSess{c.AcctEmail, c.AcctToken, c.AcctKey}) != x.s {
			t.Errorf("%s: %+v", name, c)
		}
	}
	// yang sudah ada tidak pernah digeser atau dibuang, dan jumlahnya terbatas
	many := wolKey
	for i := range 100 {
		many = addKeys(many, fmt.Sprintf("%064x", i))
	}
	if f := strings.Fields(many); len(f) != wakeKeyMax || f[0] != wolKey || f[1] != fmt.Sprintf("%064x", 0) || addKeys(many, wolKey) != many {
		t.Errorf("gantungan penuh: %d kunci", len(f))
	}
	if got := addKeys(wolKey, "bukan-kunci "+strings.ToUpper(wolKey)+" abcd"); got != wolKey {
		t.Errorf("yang bukan kunci ikut tersimpan: %q", got)
	}
}

// Kunci sendiri baru dibuat 20 sampai 60 detik sesudah ternyata belum punya, juga sesudah kunci akun berganti di PC yang
// kunci pertamanya didapat dari PC lain.
func TestWakeKeyMakeWait(t *testing.T) {
	h := newSimHub(t)
	const mail = "a@contoh.id"
	s, keys, made := acctSess{mail, h.token(mail), simKey}, "", 0
	k := &wakeKeeper{id: "200000001", name: "X", dial: websocket.DefaultDialer, hub: func() (string, string) { return h.url, "" }, unit: time.Second,
		state: func() (acctSess, string) { return s, keys },
		add:   func(_, got string) { keys = got; made++ }}
	t0 := time.Now()
	k.step(t0)
	if k.step(t0.Add(19 * time.Second)); made != 0 {
		t.Fatal("kunci dibuat sebelum 20 detik")
	}
	p := h.pc("200000002", 1, nil, withKeys(wolKey))
	h.until("PC lain online", func() bool { h.mu.Lock(); defer h.mu.Unlock(); return h.hosts["200000002"] != nil })
	if k.step(t0.Add(19 * time.Second)); keys != wolKey {
		t.Fatal("tidak mendapat kunci dari PC lain")
	}
	p.off(h)
	s.Key, keys, made = "kunci-baru", "", 0 // password akun baru, dibuat di aplikasi ini
	t0 = t0.Add(time.Hour)
	k.step(t0)
	if k.step(t0.Add(19 * time.Second)); made != 0 {
		t.Fatal("kunci akun baru: kunci dibuat sebelum 20 detik")
	}
	if k.step(t0.Add(time.Minute)); made != 1 || len(openRing(keys)) != 1 || keys == wolKey {
		t.Fatalf("sesudah 60 detik: %d kunci dibuat", made)
	}
}

// Jeda antarpertanyaan: 30 detik lalu berlipat sampai 10 menit; yang tidak bisa membuktikan kunci akun tidak ditanya lagi, dan
// sesudah 3 jawaban seperti itu dalam sejam tidak ada yang ditanya.
func TestWakeAskPace(t *testing.T) {
	var asked []string
	proof := false // yang ditanya menjawab dengan bukti yang salah; kalau tidak, ia putus dari hub
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ws/client" {
			var list []map[string]any
			for i := range 6 {
				list = append(list, map[string]any{"id": fmt.Sprint(300000000 + i), "online": i != 5, "kids": []string{wolAlien[0].kid}})
			}
			writeJSON(w, map[string]any{"devices": list})
			return
		}
		c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		var m Msg
		c.ReadJSON(&m)
		asked = append(asked, m.ID)
		if proof {
			ph := pakeRespond(m.ID, "acct", m.Action, m.Name, pakeW("acct", m.ID, "kunci lain"), m.Pake, nil)
			c.WriteJSON(Msg{T: "pake", Pake: ph.pB, Conf: ph.cB})
		} else {
			c.WriteJSON(Msg{T: "bye", Reason: "host-offline"})
		}
	}))
	defer srv.Close()
	run := func(unfit bool, until time.Duration) (at []time.Duration) {
		asked, proof = nil, unfit
		k := &wakeKeeper{id: "300000004", name: "X", dial: websocket.DefaultDialer, hub: func() (string, string) { return srv.URL, "" }, unit: time.Second,
			state: func() (acctSess, string) { return acctSess{"", "tok", simKey}, wolKey },
			add:   func(string, string) { t.Error("kunci diterima") }}
		t0 := time.Now()
		for d := time.Duration(0); d <= until; d += 10 * time.Second {
			n := len(asked)
			k.step(t0.Add(d))
			if len(asked) > n {
				at = append(at, d)
			}
		}
		return at
	}
	s := func(n ...int) (out []time.Duration) {
		for _, x := range n {
			out = append(out, time.Duration(x)*time.Second)
		}
		return out
	}
	if at := run(false, 45*time.Minute); !slices.Equal(at, s(0, 30, 90, 210, 450, 930, 1530, 2130)) {
		t.Errorf("PC yang putus ditanya pada %v", at)
	}
	if at := run(true, 2*time.Hour); !slices.Equal(at, s(0, 30, 90, 3600)) {
		t.Errorf("PC tanpa bukti ditanya pada %v", at)
	}
	slices.Sort(asked)
	if len(slices.Compact(slices.Clone(asked))) != len(asked) || slices.Contains(asked, "300000004") || slices.Contains(asked, "300000005") {
		t.Errorf("yang ditanya: %v", asked)
	}
}

// Yang disebut sebagai pengirim hanya penjaga yang memastikan: bukan yang diam (baru saja mati), bukan yang menolak.
func TestOnlyConfirmedRelaysNamed(t *testing.T) {
	h := newSimHub(t)
	target := h.pc(wolTarget, 1, wolMacs, withKeys(wolKey))
	h.until("terdaftar", func() bool { return h.dev("a@contoh.id", wolTarget).Sig != "" })
	target.off(h)
	mute := h.pc("200000001", 1, nil, func(p *simPC) { p.cfg.WakeKeys, p.mute = wolKey, true })
	h.pc("200000002", 1, nil, func(p *simPC) { p.cfg.WakeKeys, p.relay.busy = wolKey, true })
	me := h.pc("200000003", 2, nil, withKeys(wolKey))
	ready := func(n int) func() bool {
		return func() bool {
			_, r := h.wake("GET", me.conf().Token, wolTarget, "")
			return r.Net == "same" && len(r.Relays) == n
		}
	}
	h.until("dua penjaga online", ready(2))
	sent := &wolSent{}
	start := time.Now()
	code, out := h.app(me, sent).serve(wakeIn{ID: wolTarget})
	if r, _ := out.(wakeRep); code != 200 || r.Net != "same" || len(r.Relays) != 0 || r.Relayed != 0 || time.Since(start) > wakeWait+2*time.Second {
		t.Fatalf("diam dan menolak: %d %+v", code, out)
	}
	// mencoba lagi terlalu cepat: tidak ada yang memastikan, jadi pesannya tidak bilang sinyalnya sudah dikirim
	if code, r := h.wake("POST", me.conf().Token, wolTarget, ""); code != 429 || !strings.Contains(r.Error, "Coba lagi") || strings.Contains(r.Error, "dikirim") {
		t.Fatalf("percobaan kedua: %d %+v", code, r)
	}
	mute.off(h)
	good := h.pc("200000004", 1, nil, withKeys(wolKey))
	h.until("dua penjaga online lagi", ready(2))
	h.rested()
	start = time.Now()
	if _, out = h.app(me, sent).serve(wakeIn{ID: wolTarget}); !slices.Equal(out.(wakeRep).Relays, []string{"200000004"}) || out.(wakeRep).Relayed != 1 || good.sends() != 1 {
		t.Fatalf("satu menolak, satu mengirim: %+v", out)
	}
	if time.Since(start) > wakeWait-time.Second {
		t.Error("hub tetap menunggu sesudah semua penjaga menjawab")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.wakes) != 0 {
		t.Error("perintah yang sudah selesai masih dicatat")
	}
}

// Hub yang tidak bisa membandingkan jaringan penjaga menyebut "same" hanya bila penjaganya sendiri memastikannya: ia baru
// mendapat kunci PC tujuan, dan belum mendaftar ulang.
func TestRelayTellsSameNetwork(t *testing.T) {
	h := newSimHub(t)
	const mail = "a@contoh.id"
	_, off := h.host(wolTarget, h.token(mail), wolKey, testHome(1), wolMacs, false)
	off()
	for i, want := range []string{"unknown", "same"} { // router penjaga: 0 = tidak dikenal, 1 = router PC tujuan
		id := fmt.Sprint(200000001 + i)
		p := h.pc(id, byte(i), nil, withKeys(wolKeyAlien))
		h.until("online", func() bool { h.mu.Lock(); defer h.mu.Unlock(); return h.hosts[id] != nil })
		p.mu.Lock()
		p.cfg.WakeKeys = addKeys(p.cfg.WakeKeys, wolKey)
		p.mu.Unlock()
		if _, r := h.wake("GET", h.token(mail), wolTarget, ""); r.Net != "unknown" {
			t.Fatalf("sebelum mengirim: %+v", r)
		}
		if _, r := h.wake("POST", h.token(mail), wolTarget, ""); r.Net != want || !slices.Equal(r.Relays, []string{id}) {
			t.Errorf("router %d: %+v, mau %q", i, r, want)
		}
		p.off(h)
	}
}

// Penjaga yang hanya mengenal kunci PC tujuan, dan yang hanya mengenal kunci PC pengirim, sama-sama bisa memeriksa perintah
// yang alamatnya disetujui pengguna: hub meneruskan kedua tanda tangan.
func TestBothSignaturesReachRelay(t *testing.T) {
	h := newSimHub(t)
	const mail = "a@contoh.id"
	_, off := h.host(wolTarget, h.token(mail), wolKey, testHome(1), wolMacs, false)
	off()
	byTarget, _ := h.host("200000001", h.token(mail), wolKey, "", nil, false)
	bySender, _ := h.host("200000002", h.token(mail), wolKeyAlien, "", nil, false)
	sent := &wolSent{}
	app := wakeApp{hub: func() (string, string) { return h.url, "" }, conf: wolConf{Token: h.token(mail), Ring: wolAlien, Home: testHome(2)}, send: sent.send}
	if code, out := app.serve(wakeIn{ID: wolTarget}); code != 409 || len(sent.macs) != 0 {
		t.Fatalf("alamat yang belum disetujui: %d %+v", code, out)
	}
	if _, out := app.serve(wakeIn{ID: wolTarget, Macs: wolMacs}); out.(wakeRep).Relayed != 2 || !slices.Equal(out.(wakeRep).Macs, wolMacs) {
		t.Fatalf("sesudah disetujui: %+v", out)
	}
	for name, x := range map[string]struct {
		in   inbox
		ring wakeRing
	}{"kunci PC tujuan": {byTarget, wolRing}, "kunci pengirim": {bySender, wolAlien}} {
		if why := new(wolGate).check(wolConf{Token: "tok", Ring: x.ring}, x.in.expect(t, "wol"), time.Now()); why != "" {
			t.Errorf("penjaga yang hanya punya %s menolak: %s", name, why)
		}
	}
}

// Hub hanya bilang "none" bila tiap PC lain yang mungkin menjadi penjaga pasti ada di jaringan lain.
func TestNoneOnlyWhenKnown(t *testing.T) {
	alien, two := wolKeyAlien, wolKeyAlien+" "+wolKey
	h := newSimHub(t)
	const mail = "a@contoh.id"
	_, off := h.host(wolTarget, h.token(mail), wolKey, testHome(1), wolMacs, false)
	off()
	_, elsewhere := h.host("200000001", h.token(mail), wolKey, testHome(3), nil, false) // selalu ada satu yang pasti di tempat lain
	for name, x := range map[string]struct {
		keys, home string
		off        bool
		want       string
	}{
		"jaringan lain":                        {wolKey, testHome(2), false, "none"},
		"jaringan lain, dua kunci":             {two, testHome(2), false, "none"},
		"jaringan yang sama, kunci kedua":      {two, testHome(1), false, "same"},
		"tidak mengenal kunci PC tujuan":       {alien, testHome(2), false, "unknown"},
		"jaringannya sendiri tidak dikenal":    {wolKey, "", false, "unknown"},
		"versi lama":                           {"", "", false, "unknown"},
		"bukan penjaga, tidak bisa dibanding.": {alien, testHome(2), true, "none"},
	} {
		_, gone := h.host("200000002", h.token(mail), x.keys, x.home, nil, x.off)
		if _, r := h.wake("GET", h.token(mail), wolTarget, ""); r.Net != x.want {
			t.Errorf("%s: %q, mau %q", name, r.Net, x.want)
		}
		gone()
	}
	elsewhere()
	// hub bilang "none", tetapi PC aplikasi ini sendiri belum tentu di jaringan lain
	for name, x := range map[string]struct {
		conf wolConf
		want string
	}{
		"di jaringan lain":     {wolConf{Ring: wolRing, Home: testHome(2)}, "none"},
		"kunci belum dikenal":  {wolConf{Ring: wolAlien, Home: testHome(1)}, "unknown"},
		"belum punya kunci":    {wolConf{Home: testHome(1)}, "unknown"},
		"router tidak dikenal": {wolConf{Ring: wolRing}, "unknown"},
	} {
		x.conf.Token = h.token(mail)
		sent := &wolSent{}
		if _, out := (wakeApp{hub: func() (string, string) { return h.url, "" }, conf: x.conf, send: sent.send}).serve(wakeIn{ID: wolTarget, Check: true}); out.(wakeRep).Net != x.want {
			t.Errorf("aplikasi %s: %+v, mau %q", name, out, x.want)
		}
	}
}

// Tidak ada yang keluar dari PC, tersimpan di hub, atau masuk log yang bergantung pada kunci akun: kunci itu turunan password,
// jadi siapa pun yang melihatnya bisa menebak password akun tanpa batas percobaan. PAKE dikecualikan: titiknya acak, dan
// tiap tebakan butuh satu percobaan ke PC-nya.
func TestNothingFromAccountKey(t *testing.T) {
	time.Sleep(100 * time.Millisecond) // log dari tes sebelumnya
	const target, guard, laptop, mail = "310000001", "310000002", "310000003", "a@contoh.id"
	other := regexp.MustCompile(`\b[0-9]{3} ?[0-9]{3} ?[0-9]{3}\b`)
	clock := regexp.MustCompile(`\b[0-9]{10}\b`)
	run := func(acctKey string) string {
		h := newSimHub(t)
		var logs lockedBuffer
		old, flags := log.Writer(), log.Flags()
		log.SetOutput(&logs)
		log.SetFlags(0)
		defer func() { log.SetOutput(old); log.SetFlags(flags) }()
		pc := func(id string, gw byte, macs []string) *simPC { // token tetap, supaya hash-nya juga sama
			tok := "token-" + id
			h.accts.mu.Lock()
			h.accts.Users[mail] = &acctUser{Email: mail}
			h.accts.Tokens[tokenKey(tok)] = acctToken{Email: mail, Exp: time.Now().Add(tokenTTL).Unix()}
			h.accts.mu.Unlock()
			return h.pc(id, gw, macs, func(p *simPC) {
				p.cfg.setAcct(acctSess{mail, tok, acctKey})
				p.cfg.WakeKeys = wolKey
			})
		}
		var out []string
		add := func(v any) { b, _ := json.Marshal(v); out = append(out, string(b)) }
		a := pc(target, 1, wolMacs)
		h.until("terdaftar", func() bool { return h.dev(mail, target).Sig != "" })
		add(a.reg0())
		a.off(h)
		online := func(n int) func() bool {
			return func() bool { h.mu.Lock(); defer h.mu.Unlock(); return len(h.hosts) == n }
		}
		g := pc(guard, 1, nil)
		h.until("penjaga online", online(1))
		me := pc(laptop, 2, nil)
		h.until("laptop online", online(2))
		for _, p := range []string{"wake?id=" + target, "devices"} {
			var v any
			acctDo(http.MethodGet, h.url, p, nil, "token-"+laptop, &v)
			add(v)
		}
		code, rep := h.app(me, &wolSent{}).serve(wakeIn{ID: target})
		if code != 200 || g.sends() != 1 {
			t.Fatalf("%d %+v", code, rep)
		}
		add(rep)
		add(me.reg0())
		add(me.cfg.WakeKeys)
		g.off(h)
		me.off(h)
		h.until("log offline", func() bool { return strings.Count(logs.String(), "offline") == 3 })
		db, err := os.ReadFile(h.accts.path)
		if err != nil {
			t.Fatal(err)
		}
		var lines []string // urutan log antar-goroutine tidak tetap
		addr := strings.TrimPrefix(h.url, "http://")
		for _, l := range strings.Split(logs.String(), "\n") {
			if strings.Contains(l, "ws://") && !strings.Contains(l, addr) {
				continue // host dari tes sebelumnya yang masih mencoba menyambung ke hub-nya
			}
			if id := strings.ReplaceAll(other.FindString(l), " ", ""); id == "" || strings.HasPrefix(id, "31000000") {
				lines = append(lines, l)
			}
		}
		slices.Sort(lines)
		return clock.ReplaceAllString(strings.Join(append(append(out, string(db)), lines...), "\n"), "WAKTU")
	}
	a, b := run("kunci-1"), run("kunci-2")
	la, lb := strings.Split(a, "\n"), strings.Split(b, "\n")
	for i := range min(len(la), len(lb)) {
		if la[i] != lb[i] {
			t.Fatalf("bergantung pada kunci akun:\n%s\n%s", la[i], lb[i])
		}
	}
	if len(la) != len(lb) {
		t.Fatalf("%d baris, dengan kunci akun lain %d baris", len(la), len(lb))
	}
	for _, want := range []string{`"nets":["` + wolRing[0].kid, `"kids":["`, `"sig":"`, "meneruskan sinyal menyala", "[hub] nyalakan"} {
		if !strings.Contains(a, want) {
			t.Errorf("tidak ikut dibandingkan: %s", want)
		}
	}
	// log tidak memuat kunci, tanda, tanda tangan, atau jaringan rumahnya
	_, logged, _ := strings.Cut(a, "\n[hub]")
	for name, s := range map[string]string{"kunci": wolKey, "kid": wolRing[0].kid, "router": "02:00:00:00:01", "subnet": "192.0.2.", "kunci akun": "kunci-1", "token": "token-"} {
		if strings.Contains(logged, s) {
			t.Errorf("log memuat %s", name)
		}
	}
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

// Bentuk yang dipakai bersama penjaga di Fase 2 (P2-WOL1): berubah berarti PC dan penjaga lama tidak lagi saling mengenal.
func TestWakeKeyVector(t *testing.T) {
	k, ok := parseWakeKey(strings.Repeat("ab", 32))
	if !ok {
		t.Fatal("kunci uji ditolak")
	}
	const kid = "88eac673d5540a4a"
	tag := k.tag("02:00:00:00:01:01 192.0.2.0/24")
	for name, x := range map[string][2]string{
		"kid":          {k.kid, kid},
		"kunci publik": {hex.EncodeToString(k.pub), "a8b1526b6c306aeaf7a6258c83fd7c30a2f2b029406af06a1b72983a51a37f68"},
		"tanda":        {tag, kid + ".fccf5106a4115bfe711792797bc065c6"},
		"tanpa tanda":  {k.tag(""), kid + "."},
		"yang ditandatangani": {string(wolText("444555666", tag, []string{"02:00:00:00:00:01"}, "0")),
			`["bebasdesk-bangun-v2","444555666","` + kid + `.fccf5106a4115bfe711792797bc065c6",["02:00:00:00:00:01"],"0"]`},
		"tanda tangan": {k.sign("444555666", tag, []string{"02:00:00:00:00:01"}, time.Time{}),
			kid + ".0.73753c3f96cb01e02206927874fa8e31f027e5c3358962d22915ded7ef9861a9b66fce945df060416b5b2b571554fa5528aa78c8269c2caaf42dc5a208c6ed0f"},
	} {
		if x[0] != x[1] {
			t.Errorf("%s: %s", name, x[0])
		}
	}
}

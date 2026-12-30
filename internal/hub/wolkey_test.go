package hub

// Kunci bangun: serah terimanya antar-PC lewat hub dan gerbang sungguhan (waktunya dipersingkat 100 kali), yang harus
// ditolak, dan bahwa tidak ada yang keluar dari PC bergantung pada kunci akun.

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"fargrip/internal/proto"
	"fargrip/internal/testkit"
	"fargrip/internal/wake"

	"github.com/gorilla/websocket"
)

// newSimHub = hub sungguhan; batas percobaan per alamat dilonggarkan, karena semua PC tiruan memakai alamat yang sama.
func newSimHub(t *testing.T) *wolHub {
	h := newWolHub(t)
	h.limiter.Near.N, h.RegLim.Near.N, h.ClaimLim.Near.N = 1000, 1000, 1000
	return h
}

// know: PC a bisa memeriksa yang ditandatangani b.
func know(a, b *simPC) bool {
	ka, kb := a.ring(), b.ring()
	return len(kb) > 0 && slices.Contains(ka, kb[0])
}

func withKeys(keys string) func(*simPC) { return func(p *simPC) { p.cfg.WakeKeys = keys } }

// PC-PC satu akun mendapat kunci bangun yang sama walau akses akun dan akses remote dimatikan di semuanya, dan PC yang mati
// dibangunkan lewat penjaga yang tidak pernah bertemu dengannya: penjaga itu mendapat kuncinya dari PC ketiga.
func TestWakeKeysShared(t *testing.T) {
	h := newSimHub(t)
	off := func(p *simPC) { p.noAcct, p.noRemote = true, true }
	target := h.pc(testkit.WolTarget, 1, testkit.WolMacs, off)
	laptop := h.pc("200000001", 2, nil, off)
	h.until("bertukar", func() bool {
		return know(laptop, target) && know(target, laptop) && h.dev("a@contoh.id", testkit.WolTarget).Sig != ""
	})
	target.off(h)
	guard := h.pc("200000002", 1, nil, off) // baru dipasang, tidak pernah melihat PC tujuan
	h.until("penjaga mengenal keduanya", func() bool { return know(guard, laptop) && know(guard, target) })
	h.until("mendaftar ulang", func() bool { _, r := h.wake("GET", laptop.conf().Token, testkit.WolTarget, ""); return r.Net == "same" })
	// seperti aplikasi lama: hanya token, tanpa tanda tangan
	if code, r := h.wake("POST", h.token("a@contoh.id"), testkit.WolTarget, ""); code != 200 || r.Net != "same" || !slices.Equal(r.Relays, []string{"200000002"}) || guard.sends() != 1 {
		t.Fatalf("hanya token: %d %+v, penjaga mengirim %d kali", code, r, guard.sends())
	}
}

// Kunci pertama tidak pernah berganti, juga saat kunci lain muncul: catatan PC yang sudah mati tetap bisa diperiksa, dan dua
// PC dengan kunci berbeda saling memeriksa.
func TestWakeKeyStays(t *testing.T) {
	h := newSimHub(t)
	ka, kb := strings.Repeat("a1", 32), strings.Repeat("b2", 32)
	a := h.pc(testkit.WolTarget, 1, testkit.WolMacs, withKeys(ka))
	h.until("a terdaftar", func() bool { return h.dev("a@contoh.id", testkit.WolTarget).Sig != "" })
	before := h.dev("a@contoh.id", testkit.WolTarget)
	b := h.pc("200000001", 1, nil, withKeys(kb))
	h.until("saling kenal", func() bool { return know(a, b) && know(b, a) })
	h.until("a mendaftar ulang", func() bool { return len(a.reg0().Nets) == 2 })
	if !slices.Equal(a.ring(), []string{ka, kb}) || !slices.Equal(b.ring(), []string{kb, ka}) {
		t.Fatal("kunci pertama berganti, atau ada yang hilang")
	}
	if d := h.dev("a@contoh.id", testkit.WolTarget); d.Net != before.Net || d.Sig != before.Sig {
		t.Fatal("tanda tangan yang tersimpan berubah karena kunci lain muncul")
	}
	a.off(h)
	c := h.pc("200000002", 1, nil, withKeys(kb)) // hanya punya kunci b; mengenal a lewat b
	h.until("c belajar dari b", func() bool { return know(c, a) })
	b.off(h)
	h.until("c mendaftar ulang", func() bool {
		_, r := h.wake("GET", h.token("a@contoh.id"), testkit.WolTarget, "")
		return r.Net == "same"
	})
	if _, r := h.wake("POST", h.token("a@contoh.id"), testkit.WolTarget, ""); r.Net != "same" || c.sends() != 1 {
		t.Fatalf("%+v, penjaga mengirim %d kali", r, c.sends())
	}
}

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
	open := h.pc("200000001", 1, nil, withKeys(testkit.WolKey))
	h.pc("200000002", 1, nil, func(p *simPC) { p.noAcct, p.cfg.WakeKeys = true, testkit.WolKey })
	h.pc("200000003", 1, nil, func(p *simPC) { p.noRemote, p.cfg.WakeKeys = true, testkit.WolKey })
	h.until("semua online", func() bool { h.Mu.Lock(); defer h.Mu.Unlock(); return len(h.Hosts) == 3 })
	mine, alien := h.token("a@contoh.id"), h.token("b@contoh.id")
	for _, c := range []struct{ name, id, tok, key, want string }{
		{"token dan kunci akun, akses akun mati", "200000002", mine, testkit.SimKey, ""},
		{"token dan kunci akun, akses remote mati", "200000003", mine, testkit.SimKey, ""},
		{"tanpa token, akses akun mati", "200000002", "", testkit.SimKey, "acct-disabled"},
		{"token akun lain, akses akun mati", "200000002", alien, testkit.SimKey, "acct-disabled"},
		{"tanpa token, akses remote mati", "200000003", "", testkit.SimKey, "disabled"},
		{"token akun lain, akses remote mati", "200000003", alien, testkit.SimKey, "disabled"},
		{"kunci akun salah, akses akun mati", "200000002", mine, "x", wake.ErrWakeProof.Error()},
		{"kunci akun salah", "200000001", mine, "x", wake.ErrWakeProof.Error()},
	} {
		keys, err := wake.AskWakeKeys(websocket.DefaultDialer, h.url, c.id, proto.AcctSess{Email: "", Token: c.tok, Key: c.key}, "X")
		if got := fmt.Sprint(err); (err == nil) != (c.want == "") || (err != nil && (got != c.want || keys != "")) || (err == nil && keys != testkit.WolKey) {
			t.Errorf("%s: %v, mau %q", c.name, err, c.want)
		}
	}
	// password PC yang benar tidak cukup
	c := testkit.HubDial(t, "ws"+strings.TrimPrefix(h.url, "http")+"/ws/client")
	pc := proto.NewPakeClient("200000001", "pw", wake.WakeKeyAction, "X", proto.PakeW("pw", "200000001", "pw-200000001"), nil)
	c.WriteJSON(proto.Msg{T: "connect", ID: "200000001", V: 2, Mode: "pw", Token: mine, Action: wake.WakeKeyAction, Name: "X", Pake: hex.EncodeToString(pc.PA)})
	in := hubInbox(c)
	m := in.expect(t, "pake")
	k, ok := pc.Finish(m.Pake, m.Conf)
	if !ok {
		t.Fatal("password PC benar")
	}
	c.WriteJSON(proto.Msg{T: "pake-ok", Conf: hex.EncodeToString(k.CA)})
	if m = in.expect(t, "reject"); m.Reason != "bad-action" || m.SDP != "" || open.count(&open.gave) != 0 {
		t.Fatalf("mode password: %+v", m)
	}
}

// Tanda acct di pesan connect berasal dari hub, hanya untuk aksi kunci-bangun, dan tidak pernah dari pemanggil.
func TestHubMarksOwnAccount(t *testing.T) {
	h := newSimHub(t)
	mine, alien := h.token("a@contoh.id"), h.token("b@contoh.id")
	acct, _ := h.host("200000001", h.token("a@contoh.id"), testkit.WolKey, "", nil, false)
	none, _ := h.host("200000002", "", "", "", nil, false)
	for _, x := range []struct {
		name, id, tok, action string
		in                    inbox
		want                  bool
	}{
		{"akun yang sama", "200000001", mine, wake.WakeKeyAction, acct, true},
		{"akun yang sama, sambungan biasa", "200000001", mine, "", acct, false},
		{"akun lain", "200000001", alien, wake.WakeKeyAction, acct, false},
		{"tanpa token", "200000001", "", wake.WakeKeyAction, acct, false},
		{"PC tanpa akun", "200000002", mine, wake.WakeKeyAction, none, false},
		{"PC tanpa akun, tanpa token", "200000002", "", wake.WakeKeyAction, none, false},
	} {
		c := testkit.HubDial(t, "ws"+strings.TrimPrefix(h.url, "http")+"/ws/client")
		c.WriteJSON(proto.Msg{T: "connect", ID: x.id, V: 2, Mode: "acct", Token: x.tok, Action: x.action, Acct: true})
		if m := x.in.expect(t, "connect"); m.Acct != x.want || m.Token != "" {
			t.Errorf("%s: %+v", x.name, m)
		}
	}
}

// Kunci sendiri baru dibuat 20 sampai 60 detik sesudah ternyata belum punya, juga sesudah kunci akun berganti di PC yang
// kunci pertamanya didapat dari PC lain.
func TestWakeKeyMakeWait(t *testing.T) {
	h := newSimHub(t)
	const mail = "a@contoh.id"
	s, keys, made := proto.AcctSess{Email: mail, Token: h.token(mail), Key: testkit.SimKey}, "", 0
	k := &wake.WakeKeeper{Id: "200000001", Name: "X", Dial: websocket.DefaultDialer, Hub: func() (string, string) { return h.url, "" }, Unit: time.Second,
		State: func() (proto.AcctSess, string) { return s, keys },
		Add:   func(_, got string) { keys = got; made++ }}
	t0 := time.Now()
	k.Step(t0)
	if k.Step(t0.Add(19 * time.Second)); made != 0 {
		t.Fatal("kunci dibuat sebelum 20 detik")
	}
	p := h.pc("200000002", 1, nil, withKeys(testkit.WolKey))
	h.until("PC lain online", func() bool { h.Mu.Lock(); defer h.Mu.Unlock(); return h.Hosts["200000002"] != nil })
	if k.Step(t0.Add(19 * time.Second)); keys != testkit.WolKey {
		t.Fatal("tidak mendapat kunci dari PC lain")
	}
	p.off(h)
	s.Key, keys, made = "kunci-baru", "", 0 // password akun baru, dibuat di aplikasi ini
	t0 = t0.Add(time.Hour)
	k.Step(t0)
	if k.Step(t0.Add(19 * time.Second)); made != 0 {
		t.Fatal("kunci akun baru: kunci dibuat sebelum 20 detik")
	}
	if k.Step(t0.Add(time.Minute)); made != 1 || len(wake.OpenRing(keys)) != 1 || keys == testkit.WolKey {
		t.Fatalf("sesudah 60 detik: %d kunci dibuat", made)
	}
}

// Yang disebut sebagai pengirim hanya penjaga yang memastikan: bukan yang diam (baru saja mati), bukan yang menolak.
func TestOnlyConfirmedRelaysNamed(t *testing.T) {
	h := newSimHub(t)
	target := h.pc(testkit.WolTarget, 1, testkit.WolMacs, withKeys(testkit.WolKey))
	h.until("terdaftar", func() bool { return h.dev("a@contoh.id", testkit.WolTarget).Sig != "" })
	target.off(h)
	mute := h.pc("200000001", 1, nil, func(p *simPC) { p.cfg.WakeKeys, p.mute = testkit.WolKey, true })
	h.pc("200000002", 1, nil, func(p *simPC) { p.cfg.WakeKeys, p.relay.Busy = testkit.WolKey, true })
	me := h.pc("200000003", 2, nil, withKeys(testkit.WolKey))
	ready := func(n int) func() bool {
		return func() bool {
			_, r := h.wake("GET", me.conf().Token, testkit.WolTarget, "")
			return r.Net == "same" && len(r.Relays) == n
		}
	}
	h.until("dua penjaga online", ready(2))
	sent := &testkit.WolSent{}
	start := time.Now()
	code, out := h.app(me, sent).Serve(wake.WakeIn{ID: testkit.WolTarget})
	if r, _ := out.(wake.WakeRep); code != 200 || r.Net != "same" || len(r.Relays) != 0 || r.Relayed != 0 || time.Since(start) > wakeWait+2*time.Second {
		t.Fatalf("diam dan menolak: %d %+v", code, out)
	}
	// mencoba lagi terlalu cepat: tidak ada yang memastikan, jadi pesannya tidak bilang sinyalnya sudah dikirim
	if code, r := h.wake("POST", me.conf().Token, testkit.WolTarget, ""); code != 429 || !strings.Contains(r.Error, "Coba lagi") || strings.Contains(r.Error, "dikirim") {
		t.Fatalf("percobaan kedua: %d %+v", code, r)
	}
	mute.off(h)
	good := h.pc("200000004", 1, nil, withKeys(testkit.WolKey))
	h.until("dua penjaga online lagi", ready(2))
	h.rested()
	start = time.Now()
	if _, out = h.app(me, sent).Serve(wake.WakeIn{ID: testkit.WolTarget}); !slices.Equal(out.(wake.WakeRep).Relays, []string{"200000004"}) || out.(wake.WakeRep).Relayed != 1 || good.sends() != 1 {
		t.Fatalf("satu menolak, satu mengirim: %+v", out)
	}
	if time.Since(start) > wakeWait-time.Second {
		t.Error("hub tetap menunggu sesudah semua penjaga menjawab")
	}
	h.Mu.Lock()
	defer h.Mu.Unlock()
	if len(h.wakes) != 0 {
		t.Error("perintah yang sudah selesai masih dicatat")
	}
}

// Hub yang tidak bisa membandingkan jaringan penjaga menyebut "same" hanya bila penjaganya sendiri memastikannya: ia baru
// mendapat kunci PC tujuan, dan belum mendaftar ulang.
func TestRelayTellsSameNetwork(t *testing.T) {
	h := newSimHub(t)
	const mail = "a@contoh.id"
	_, off := h.host(testkit.WolTarget, h.token(mail), testkit.WolKey, testHome(1), testkit.WolMacs, false)
	off()
	for i, want := range []string{"unknown", "same"} { // router penjaga: 0 = tidak dikenal, 1 = router PC tujuan
		id := fmt.Sprint(200000001 + i)
		p := h.pc(id, byte(i), nil, withKeys(testkit.WolKeyAlien))
		h.until("online", func() bool { h.Mu.Lock(); defer h.Mu.Unlock(); return h.Hosts[id] != nil })
		p.mu.Lock()
		p.cfg.WakeKeys = proto.AddKeys(p.cfg.WakeKeys, testkit.WolKey)
		p.mu.Unlock()
		if _, r := h.wake("GET", h.token(mail), testkit.WolTarget, ""); r.Net != "unknown" {
			t.Fatalf("sebelum mengirim: %+v", r)
		}
		if _, r := h.wake("POST", h.token(mail), testkit.WolTarget, ""); r.Net != want || !slices.Equal(r.Relays, []string{id}) {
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
	_, off := h.host(testkit.WolTarget, h.token(mail), testkit.WolKey, testHome(1), testkit.WolMacs, false)
	off()
	byTarget, _ := h.host("200000001", h.token(mail), testkit.WolKey, "", nil, false)
	bySender, _ := h.host("200000002", h.token(mail), testkit.WolKeyAlien, "", nil, false)
	sent := &testkit.WolSent{}
	app := wake.WakeApp{Hub: func() (string, string) { return h.url, "" }, Conf: wake.WolConf{Token: h.token(mail), Ring: wolAlien, Home: testHome(2)}, Send: sent.Send}
	if code, out := app.Serve(wake.WakeIn{ID: testkit.WolTarget}); code != 409 || len(sent.Macs) != 0 {
		t.Fatalf("alamat yang belum disetujui: %d %+v", code, out)
	}
	if _, out := app.Serve(wake.WakeIn{ID: testkit.WolTarget, Macs: testkit.WolMacs}); out.(wake.WakeRep).Relayed != 2 || !slices.Equal(out.(wake.WakeRep).Macs, testkit.WolMacs) {
		t.Fatalf("sesudah disetujui: %+v", out)
	}
	for name, x := range map[string]struct {
		in   inbox
		ring wake.WakeRing
	}{"kunci PC tujuan": {byTarget, wolRing}, "kunci pengirim": {bySender, wolAlien}} {
		if why := new(wake.WolGate).Check(wake.WolConf{Token: "tok", Ring: x.ring}, x.in.expect(t, "wol"), time.Now()); why != "" {
			t.Errorf("penjaga yang hanya punya %s menolak: %s", name, why)
		}
	}
}

// Hub hanya bilang "none" bila tiap PC lain yang mungkin menjadi penjaga pasti ada di jaringan lain.
func TestNoneOnlyWhenKnown(t *testing.T) {
	alien, two := testkit.WolKeyAlien, testkit.WolKeyAlien+" "+testkit.WolKey
	h := newSimHub(t)
	const mail = "a@contoh.id"
	_, off := h.host(testkit.WolTarget, h.token(mail), testkit.WolKey, testHome(1), testkit.WolMacs, false)
	off()
	_, elsewhere := h.host("200000001", h.token(mail), testkit.WolKey, testHome(3), nil, false) // selalu ada satu yang pasti di tempat lain
	for name, x := range map[string]struct {
		keys, home string
		off        bool
		want       string
	}{
		"jaringan lain":                        {testkit.WolKey, testHome(2), false, "none"},
		"jaringan lain, dua kunci":             {two, testHome(2), false, "none"},
		"jaringan yang sama, kunci kedua":      {two, testHome(1), false, "same"},
		"tidak mengenal kunci PC tujuan":       {alien, testHome(2), false, "unknown"},
		"jaringannya sendiri tidak dikenal":    {testkit.WolKey, "", false, "unknown"},
		"versi lama":                           {"", "", false, "unknown"},
		"bukan penjaga, tidak bisa dibanding.": {alien, testHome(2), true, "none"},
	} {
		_, gone := h.host("200000002", h.token(mail), x.keys, x.home, nil, x.off)
		if _, r := h.wake("GET", h.token(mail), testkit.WolTarget, ""); r.Net != x.want {
			t.Errorf("%s: %q, mau %q", name, r.Net, x.want)
		}
		gone()
	}
	elsewhere()
	// hub bilang "none", tetapi PC aplikasi ini sendiri belum tentu di jaringan lain
	for name, x := range map[string]struct {
		conf wake.WolConf
		want string
	}{
		"di jaringan lain":     {wake.WolConf{Ring: wolRing, Home: testHome(2)}, "none"},
		"kunci belum dikenal":  {wake.WolConf{Ring: wolAlien, Home: testHome(1)}, "unknown"},
		"belum punya kunci":    {wake.WolConf{Home: testHome(1)}, "unknown"},
		"router tidak dikenal": {wake.WolConf{Ring: wolRing}, "unknown"},
	} {
		x.conf.Token = h.token(mail)
		sent := &testkit.WolSent{}
		if _, out := (wake.WakeApp{Hub: func() (string, string) { return h.url, "" }, Conf: x.conf, Send: sent.Send}).Serve(wake.WakeIn{ID: testkit.WolTarget, Check: true}); out.(wake.WakeRep).Net != x.want {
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
		var logs testkit.LockedBuffer
		old, flags := log.Writer(), log.Flags()
		log.SetOutput(&logs)
		log.SetFlags(0)
		defer func() { log.SetOutput(old); log.SetFlags(flags) }()
		pc := func(id string, gw byte, macs []string) *simPC { // token tetap, supaya hash-nya juga sama
			tok := "token-" + id
			h.Accts.Mu.Lock()
			h.Accts.Users[mail] = &AcctUser{Email: mail}
			h.Accts.Tokens[proto.TokenKey(tok)] = acctToken{Email: mail, Exp: time.Now().Add(proto.TokenTTL).Unix()}
			h.Accts.Mu.Unlock()
			return h.pc(id, gw, macs, func(p *simPC) {
				p.cfg.SetAcct(proto.AcctSess{Email: mail, Token: tok, Key: acctKey})
				p.cfg.WakeKeys = testkit.WolKey
			})
		}
		var out []string
		add := func(v any) { b, _ := json.Marshal(v); out = append(out, string(b)) }
		a := pc(target, 1, testkit.WolMacs)
		h.until("terdaftar", func() bool { return h.dev(mail, target).Sig != "" })
		add(a.reg0())
		a.off(h)
		online := func(n int) func() bool {
			return func() bool { h.Mu.Lock(); defer h.Mu.Unlock(); return len(h.Hosts) == n }
		}
		g := pc(guard, 1, nil)
		h.until("penjaga online", online(1))
		me := pc(laptop, 2, nil)
		h.until("laptop online", online(2))
		for _, p := range []string{"wake?id=" + target, "devices"} {
			var v any
			proto.AcctDo(http.MethodGet, h.url, p, nil, "token-"+laptop, &v)
			add(v)
		}
		code, rep := h.app(me, &testkit.WolSent{}).Serve(wake.WakeIn{ID: target})
		if code != 200 || g.sends() != 1 {
			t.Fatalf("%d %+v", code, rep)
		}
		add(rep)
		add(me.reg0())
		add(me.cfg.WakeKeys)
		g.off(h)
		me.off(h)
		h.until("log offline", func() bool { return strings.Count(logs.String(), "offline") == 3 })
		db, err := os.ReadFile(h.Accts.Path)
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
	for _, want := range []string{`"nets":["` + wolRing[0].Kid, `"kids":["`, `"sig":"`, "meneruskan sinyal menyala", "[hub] nyalakan"} {
		if !strings.Contains(a, want) {
			t.Errorf("tidak ikut dibandingkan: %s", want)
		}
	}
	// log tidak memuat kunci, tanda, tanda tangan, atau jaringan rumahnya
	_, logged, _ := strings.Cut(a, "\n[hub]")
	for name, s := range map[string]string{"kunci": testkit.WolKey, "kid": wolRing[0].Kid, "router": "02:00:00:00:01", "subnet": "192.0.2.", "kunci akun": "kunci-1", "token": "token-"} {
		if strings.Contains(logged, s) {
			t.Errorf("log memuat %s", name)
		}
	}
}

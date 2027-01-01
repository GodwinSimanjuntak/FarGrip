package host

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"fargrip/internal/access"
	"fargrip/internal/common"
	"fargrip/internal/config"
	"fargrip/internal/proto"
	"fargrip/internal/testkit"
	"fargrip/internal/wake"

	"github.com/gorilla/websocket"
)

// Sakelar "Bantu menyalakan PC lain" tersimpan dan langsung berlaku untuk perintah berikutnya.
func TestWakeRelaySetting(t *testing.T) {
	t.Setenv("APPDATA", t.TempDir()) // config.json uji, bukan milik pengguna Windows ini
	h := &Host{Cfg: &config.Config{ID: "111222333", Password: "pw", Key: strings.Repeat("k", 32), AcctToken: "tok", AcctKey: testkit.SimKey, WakeKeys: testkit.WolKey}}
	set := func(body string) {
		t.Helper()
		if msg := h.applySettings(httptest.NewRequest("POST", "/api/local/settings", strings.NewReader(body))); msg != "" {
			t.Fatal(msg)
		}
	}
	if h.wolConf("").Off || h.settingsInfo()["wakeRelay"] != true {
		t.Fatal("bawaan: menyala")
	}
	set(`{"wakeRelay":false}`)
	if !h.wolConf("").Off || h.settingsInfo()["wakeRelay"] != false || !h.hubNow.Load() {
		t.Fatal("dimatikan: harus berlaku dan mendaftar ulang")
	}
	h.hubNow.Store(false)
	set(`{"wakeRelay":true}`)
	if h.wolConf("").Off || !h.hubNow.Load() {
		t.Fatal("dinyalakan lagi")
	}
	if c := config.LoadConfig(); c.NoWolRelay || c.ID != "111222333" {
		t.Fatalf("config.json: %+v", c)
	}
}

// Host menyebut perannya saat mendaftar, dan perintah bangun dari hub benar-benar lewat WolGate (KAM-44).
func TestHostObeysOnlySignedWake(t *testing.T) {
	regs, conns, answers := make(chan proto.Msg, 4), make(chan *proto.WsConn, 4), make(chan proto.Msg, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		ws := proto.NewWS(c)
		for {
			var m proto.Msg
			if c.ReadJSON(&m) != nil {
				return
			}
			if m.T == "register" {
				regs <- m
				conns <- ws
			}
			if m.T == "wol" {
				answers <- m
			}
			if m.T == "status" { // jawaban atas "registered": semua pesan sebelumnya sudah diproses host
				regs <- m
			}
		}
	}))
	defer srv.Close()
	h := &Host{Cfg: &config.Config{ID: "111222333", Password: "pw", Key: strings.Repeat("k", 32), AcctToken: "tok", AcctKey: testkit.SimKey, WakeKeys: testkit.WolKey}}
	next := func(want string) proto.Msg {
		t.Helper()
		select {
		case m := <-regs:
			if m.T != want {
				t.Fatalf("host mengirim %q, bukan %q", m.T, want)
			}
			return m
		case <-time.After(10 * time.Second):
			t.Fatalf("host tidak mengirim %q", want)
		}
		return proto.Msg{}
	}
	dial := func() (proto.Msg, *proto.WsConn, chan error) {
		done := make(chan error, 1)
		go func() {
			err, _ := h.runHubOnce("ws"+strings.TrimPrefix(srv.URL, "http"), true, false)
			done <- err
		}()
		return next("register"), <-conns, done
	}
	reg, ws, done := dial()
	if reg.Token != "tok" || reg.Wol != wake.WolRelay || reg.Delay != wake.WolMaxDelay {
		t.Fatalf("pendaftaran: %+v", reg)
	}
	if h.wakeKeysOf("tok") != testkit.WolKey || h.wakeKeysOf("lain") != "" {
		t.Fatal("kunci bangun untuk tautan penjaga hanya diberikan selama akunnya masih sama")
	}
	last := func(m proto.Msg) time.Time { // kapan penjaga terakhir menjalankan perintah, sesudah m diproses
		t.Helper()
		ws.Send(m)
		ws.Send(proto.Msg{T: "registered", ID: "111222333"})
		next("status")
		h.wol.Mu.Lock()
		defer h.wol.Mu.Unlock()
		return h.wol.Last
	}
	answer := func(sid string) string { // hub mencocokkan jawaban penjaga dengan SID perintahnya
		t.Helper()
		select {
		case a := <-answers:
			if a.SID != sid {
				t.Fatalf("jawaban untuk perintah %q: %+v", sid, a)
			}
			return a.Reason
		case <-time.After(10 * time.Second):
			t.Fatalf("perintah %q tidak dijawab", sid)
		}
		return ""
	}
	m := proto.Msg{T: "wol", SID: "s1", ID: testkit.WolTarget, Macs: testkit.WolMacs}
	if !last(m).IsZero() {
		t.Fatal("perintah tanpa tanda tangan dijalankan")
	}
	if r := answer("s1"); r != "no" {
		t.Fatalf("perintah yang ditolak dijawab %q", r)
	}
	h.wol.Mu.Lock()
	if h.wol.Logged.IsZero() {
		t.Error("perintah dari hub tidak lewat pemeriksaan penjaga")
	}
	h.wol.Mu.Unlock()
	m.SID, m.Sig = "s2", wolRing[0].Sign(testkit.WolTarget, "", testkit.WolMacs, time.Time{})
	at := last(m)
	if at.IsZero() {
		t.Fatal("perintah yang sah tidak dijalankan")
	}
	if r := answer("s2"); r != "sent" && r != "no" { // "no": mesin ini tidak punya jaringan untuk mengirim
		t.Fatalf("perintah yang sah dijawab %q", r)
	}
	if last(m) != at {
		t.Fatal("perintah kedua beruntun dijalankan")
	}
	ws.Close()
	<-done
	h.Cfg.NoWolRelay = true
	if reg, ws, done = dial(); reg.Wol != wake.WolOff {
		t.Fatalf("peran penjaga dimatikan: %+v", reg)
	}
	ws.Close()
	<-done
	h.Cfg.NoWolRelay, h.Cfg.AcctKey, h.Cfg.WakeKeys = false, "", "" // akun bentuk lama
	if reg, ws, done = dial(); reg.Wol != wake.WolOff {
		t.Fatalf("tanpa kunci akun tidak bisa memeriksa perintah, jadi bukan penjaga: %+v", reg)
	}
	ws.Close()
	<-done
}

// Pesan keluar akun yang tidak sampai tersimpan di config.json, lalu diulang ke hub yang sama sampai dijawab.
func TestLogoutKeptUntilSent(t *testing.T) {
	t.Setenv("APPDATA", t.TempDir()) // config.json uji, bukan milik pengguna Windows ini
	up := false
	hub := testkit.NewFakeHub(t, func(w http.ResponseWriter, r *http.Request) {
		if !up {
			w.WriteHeader(502)
			return
		}
		common.WriteJSON(w, map[string]bool{"ok": true, "left": true})
	})
	h := &Host{Cfg: &config.Config{ID: "111222333", Password: "pw", Key: strings.Repeat("k", 32), Hub: hub.URL, AcctEmail: testkit.AcctMail, AcctToken: "tok", AcctKey: testkit.SimKey, WakeKeys: testkit.WolKey}}
	// Tiap simpanan disinkronkan ke layanan SYSTEM dalam goroutine sendiri, dan yang datang selagi agen sibuk hilang
	// (SyncToService): tidak satu pun boleh masih berisi akun, atau host SYSTEM masuk lagi ke akun itu.
	saved, old := make(chan config.Config, 16), config.OnConfigSaved
	config.OnConfigSaved = func(c *config.Config) { saved <- *c }
	defer func() { config.OnConfigSaved = old }()
	testkit.PageCall(h.serveAccount, "POST", "/api/local/account", map[string]string{"action": "logout"})
	n := 0
	for quiet := 5 * time.Second; ; quiet = 300 * time.Millisecond { // yang pertama pasti datang, sesudah itu tenang
		select {
		case c := <-saved:
			if n++; c.AcctToken != "" || c.AcctKey != "" || c.AcctEmail != "" || len(c.WakeKeys) != 0 {
				t.Errorf("simpanan ke-%d saat keluar masih berisi akun", n)
			}
			continue
		case <-time.After(quiet):
		}
		break
	}
	if n != 1 {
		t.Errorf("keluar dari akun menyimpan config %d kali, seharusnya sekali", n)
	}
	h.Cfg = config.LoadConfig() // aplikasi dimulai ulang
	if h.Cfg.AcctToken != "" || len(h.Cfg.AcctLeft) != 1 {
		t.Fatalf("sesudah keluar tanpa hub: %d pesan tersimpan", len(h.Cfg.AcctLeft))
	}
	h.sendLogouts()
	if len(config.LoadConfig().AcctLeft) != 1 {
		t.Fatal("pesan dibuang walau hub belum menjawab")
	}
	up = true
	h.sendLogouts()
	if n := len(hub.Take()); n != 3 || len(config.LoadConfig().AcctLeft) != 0 {
		t.Fatalf("%d permintaan, %d pesan masih tersimpan", n, len(config.LoadConfig().AcctLeft))
	}
}

// Host sungguhan menyerahkan kunci bangunnya lewat hub walau akses remote dan akses akunnya dimatikan. Aplikasi menyimpan kunci
// yang didapatnya; host tanpa jendela hanya mengingatnya.
func TestHostHandsOverWakeKeys(t *testing.T) {
	t.Setenv("APPDATA", t.TempDir())
	wh := newWolHub(t)
	const mail = "a@contoh.id"
	h := revokeWinHost(t, &config.Config{ID: "111222333", Password: "pw", Key: strings.Repeat("k", 32), Hub: wh.url, AcctEmail: mail,
		AcctToken: wh.token(mail), AcctKey: testkit.SimKey, WakeKeys: testkit.WolKey}, "app")
	h.Gate = access.NewAuthGate(h.AuthConf, func(ws access.Sender, m proto.Msg, ke []byte) { h.afterAuth(ws.(*proto.WsConn), m, ke) })
	h.noRemote.Store(true)
	h.noAcct.Store(true)
	runHubLoopFor(t, h)
	testkit.WaitFor(t, "host online", func() bool { return wh.dev(mail, "111222333").ID != "" })
	sess := proto.AcctSess{Email: mail, Token: wh.token(mail), Key: testkit.SimKey}
	testkit.WaitFor(t, "kunci bangun", func() bool {
		keys, err := wake.AskWakeKeys(websocket.DefaultDialer, wh.url, "111222333", sess, "UJI")
		return err == nil && keys == testkit.WolKey
	})
	for mode, saved := range map[string]string{"app": testkit.WolKey + " " + testkit.WolKeyAlien, "host": testkit.WolKey} {
		x := revokeWinHost(t, &config.Config{ID: "444555666", Password: "pw", Key: strings.Repeat("k", 32), AcctToken: "tok", AcctKey: testkit.SimKey, WakeKeys: testkit.WolKey}, mode)
		saveConfig(x.Cfg)
		k := x.newWakeKeeper()
		k.Add("kunci lain", testkit.WolKeyAlien)
		if x.Cfg.WakeKeys != testkit.WolKey || x.hubNow.Load() {
			t.Fatalf("%s: kunci dari akun lama disimpan", mode)
		}
		k.Add(testkit.SimKey, testkit.WolKeyAlien)
		if _, keys := k.State(); keys != testkit.WolKey+" "+testkit.WolKeyAlien || !x.hubNow.Load() || config.LoadConfig().WakeKeys != saved || k.Headless != (mode == "host") {
			t.Fatalf("%s: di memori %d kunci, di berkas %d, sambung ulang %v", mode, len(strings.Fields(keys)), len(strings.Fields(config.LoadConfig().WakeKeys)), x.hubNow.Load())
		}
	}
}

// Pendaftaran PC sungguhan tidak bergantung pada kunci akun, dan kunci akun yang berganti membuang kunci bangunnya.
func TestRegistrationHidesAccountKey(t *testing.T) {
	t.Setenv("APPDATA", t.TempDir())
	regs := make(chan proto.Msg, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		var m proto.Msg
		c.ReadJSON(&m)
		regs <- m
		c.Close()
	}))
	defer srv.Close()
	var got []string
	for _, key := range []string{"kunci-1", "kunci-2"} {
		h := &Host{Cfg: &config.Config{ID: "111222333", Password: "pw", Key: strings.Repeat("k", 32), AcctToken: "tok", AcctKey: key, WakeKeys: testkit.WolKey, WakeLAN: true}}
		h.runHubOnce("ws"+strings.TrimPrefix(srv.URL, "http"), true, false)
		b, _ := json.Marshal(<-regs)
		got = append(got, string(b))
		h.acctEdit(func(s *proto.AcctSess) bool { s.Key = "kunci-3"; return true })
		if len(h.Cfg.WakeKeys) != 0 {
			t.Fatal("kunci bangun tertinggal sesudah kunci akun berganti")
		}
	}
	if got[0] != got[1] || !strings.Contains(got[0], "nets") {
		t.Fatalf("pendaftaran bergantung pada kunci akun:\n%s\n%s", got[0], got[1])
	}
}

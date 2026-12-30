package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// Host SYSTEM (layanan) mendaftar dengan ID yang sama setiap aplikasi ditutup. Tanpa setelan ini ia mendaftar tanpa MAC,
// jadi PC yang dimatikan sesudah pengguna keluar dari Windows tidak bisa dinyalakan lagi dari jauh.
func TestSyncedWakeSettings(t *testing.T) {
	c := Config{ID: "111222333", Password: "pw", Key: strings.Repeat("k", 32), WakeLAN: true, NoWolRelay: true}
	for i := range wakeKeyMax { // kunci bangunnya juga, sebanyak apa pun
		c.WakeKeys = addKeys(c.WakeKeys, fmt.Sprintf("%064x", i))
	}
	b, _ := json.Marshal(syncedFrom(&c))
	if err := syncedFrom(&c).valid(); err != nil || len(b) > 16<<10 {
		t.Fatalf("host.json dengan gantungan penuh: %v, %d byte", err, len(b))
	}
	var host Config // host.json dibaca host SYSTEM sebagai Config (waitHostJSON)
	if err := json.Unmarshal(b, &host); err != nil || !host.WakeLAN || !host.NoWolRelay || host.WakeKeys != c.WakeKeys {
		t.Fatalf("setelan Wake-on-LAN tidak sampai ke host SYSTEM: %s", b)
	}
}

// Sakelar "Bantu menyalakan PC lain" tersimpan dan langsung berlaku untuk perintah berikutnya.
func TestWakeRelaySetting(t *testing.T) {
	t.Setenv("APPDATA", t.TempDir()) // config.json uji, bukan milik pengguna Windows ini
	h := &Host{cfg: &Config{ID: "111222333", Password: "pw", Key: strings.Repeat("k", 32), AcctToken: "tok", AcctKey: simKey, WakeKeys: wolKey}}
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
	if c := loadConfig(); c.NoWolRelay || c.ID != "111222333" {
		t.Fatalf("config.json: %+v", c)
	}
}

// Host menyebut perannya saat mendaftar, dan perintah bangun dari hub benar-benar lewat wolGate (KAM-44).
func TestHostObeysOnlySignedWake(t *testing.T) {
	regs, conns, answers := make(chan Msg, 4), make(chan *wsConn, 4), make(chan Msg, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		ws := newWS(c)
		for {
			var m Msg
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
	h := &Host{cfg: &Config{ID: "111222333", Password: "pw", Key: strings.Repeat("k", 32), AcctToken: "tok", AcctKey: simKey, WakeKeys: wolKey}}
	next := func(want string) Msg {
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
		return Msg{}
	}
	dial := func() (Msg, *wsConn, chan error) {
		done := make(chan error, 1)
		go func() { done <- h.runHubOnce("ws"+strings.TrimPrefix(srv.URL, "http"), true) }()
		return next("register"), <-conns, done
	}
	reg, ws, done := dial()
	if reg.Token != "tok" || reg.Wol != wolRelay || reg.Delay != wolMaxDelay {
		t.Fatalf("pendaftaran: %+v", reg)
	}
	if h.wakeKeysOf("tok") != wolKey || h.wakeKeysOf("lain") != "" {
		t.Fatal("kunci bangun untuk tautan penjaga hanya diberikan selama akunnya masih sama")
	}
	last := func(m Msg) time.Time { // kapan penjaga terakhir menjalankan perintah, sesudah m diproses
		t.Helper()
		ws.send(m)
		ws.send(Msg{T: "registered", ID: "111222333"})
		next("status")
		h.wol.mu.Lock()
		defer h.wol.mu.Unlock()
		return h.wol.last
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
	m := Msg{T: "wol", SID: "s1", ID: wolTarget, Macs: wolMacs}
	if !last(m).IsZero() {
		t.Fatal("perintah tanpa tanda tangan dijalankan")
	}
	if r := answer("s1"); r != "no" {
		t.Fatalf("perintah yang ditolak dijawab %q", r)
	}
	h.wol.mu.Lock()
	if h.wol.logged.IsZero() {
		t.Error("perintah dari hub tidak lewat pemeriksaan penjaga")
	}
	h.wol.mu.Unlock()
	m.SID, m.Sig = "s2", wolRing[0].sign(wolTarget, "", wolMacs, time.Time{})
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
	ws.close()
	<-done
	h.cfg.NoWolRelay = true
	if reg, ws, done = dial(); reg.Wol != wolOff {
		t.Fatalf("peran penjaga dimatikan: %+v", reg)
	}
	ws.close()
	<-done
	h.cfg.NoWolRelay, h.cfg.AcctKey, h.cfg.WakeKeys = false, "", "" // akun bentuk lama
	if reg, ws, done = dial(); reg.Wol != wolOff {
		t.Fatalf("tanpa kunci akun tidak bisa memeriksa perintah, jadi bukan penjaga: %+v", reg)
	}
	ws.close()
	<-done
}

// Pesan keluar akun yang tidak sampai tersimpan di config.json, lalu diulang ke hub yang sama sampai dijawab.
func TestLogoutKeptUntilSent(t *testing.T) {
	t.Setenv("APPDATA", t.TempDir()) // config.json uji, bukan milik pengguna Windows ini
	up := false
	hub := newFakeHub(t, func(w http.ResponseWriter, r *http.Request) {
		if !up {
			w.WriteHeader(502)
			return
		}
		writeJSON(w, map[string]bool{"ok": true, "left": true})
	})
	h := &Host{cfg: &Config{ID: "111222333", Password: "pw", Key: strings.Repeat("k", 32), Hub: hub.URL, AcctEmail: acctMail, AcctToken: "tok", AcctKey: simKey, WakeKeys: wolKey}}
	// Tiap simpanan disinkronkan ke layanan SYSTEM dalam goroutine sendiri, dan yang datang selagi agen sibuk hilang
	// (syncToService): tidak satu pun boleh masih berisi akun, atau host SYSTEM masuk lagi ke akun itu.
	saved, old := make(chan Config, 16), onConfigSaved
	onConfigSaved = func(c *Config) { saved <- *c }
	defer func() { onConfigSaved = old }()
	pageCall(h.serveAccount, "POST", "/api/local/account", map[string]string{"action": "logout"})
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
	h.cfg = loadConfig() // aplikasi dimulai ulang
	if h.cfg.AcctToken != "" || len(h.cfg.AcctLeft) != 1 {
		t.Fatalf("sesudah keluar tanpa hub: %d pesan tersimpan", len(h.cfg.AcctLeft))
	}
	h.sendLogouts()
	if len(loadConfig().AcctLeft) != 1 {
		t.Fatal("pesan dibuang walau hub belum menjawab")
	}
	up = true
	h.sendLogouts()
	if n := len(hub.take()); n != 3 || len(loadConfig().AcctLeft) != 0 {
		t.Fatalf("%d permintaan, %d pesan masih tersimpan", n, len(loadConfig().AcctLeft))
	}
}

// Jaringan rumah PC sungguhan: nilainya tergantung mesin, jadi hanya bentuk dan ketetapannya yang diperiksa.
func TestHomeNow(t *testing.T) {
	for _, n := range homeNets() {
		t.Logf("kabel %v, virtual %v, metrik %d, /%d, bisa dipakai %v", n.wired, n.virtual, n.metric, n.bits, n.usable())
	}
	home := homeNow()
	if home == "" {
		t.Skip("mesin ini tidak punya gateway IPv4 yang menjawab ARP")
	}
	if homeNow() != home || !netTagRe.MatchString(wolRing[0].tag(home)) {
		t.Fatal("jaringan yang sama tidak menghasilkan nilai yang sama, atau tandanya bukan bentuknya")
	}
}

// Host sungguhan menyerahkan kunci bangunnya lewat hub walau akses remote dan akses akunnya dimatikan. Aplikasi menyimpan kunci
// yang didapatnya; host tanpa jendela hanya mengingatnya.
func TestHostHandsOverWakeKeys(t *testing.T) {
	t.Setenv("APPDATA", t.TempDir())
	wh := newWolHub(t)
	const mail = "a@contoh.id"
	h := revokeWinHost(t, &Config{ID: "111222333", Password: "pw", Key: strings.Repeat("k", 32), Hub: wh.url, AcctEmail: mail,
		AcctToken: wh.token(mail), AcctKey: simKey, WakeKeys: wolKey}, "app")
	h.gate = newAuthGate(h.authConf, func(ws sender, m Msg, ke []byte) { h.afterAuth(ws.(*wsConn), m, ke) })
	h.noRemote.Store(true)
	h.noAcct.Store(true)
	runHubLoopFor(t, h)
	waitFor(t, "host online", func() bool { return wh.dev(mail, "111222333").ID != "" })
	sess := acctSess{mail, wh.token(mail), simKey}
	waitFor(t, "kunci bangun", func() bool {
		keys, err := askWakeKeys(websocket.DefaultDialer, wh.url, "111222333", sess, "UJI")
		return err == nil && keys == wolKey
	})
	for mode, saved := range map[string]string{"app": wolKey + " " + wolKeyAlien, "host": wolKey} {
		x := revokeWinHost(t, &Config{ID: "444555666", Password: "pw", Key: strings.Repeat("k", 32), AcctToken: "tok", AcctKey: simKey, WakeKeys: wolKey}, mode)
		x.cfg.save()
		k := x.newWakeKeeper()
		k.add("kunci lain", wolKeyAlien)
		if x.cfg.WakeKeys != wolKey || x.hubNow.Load() {
			t.Fatalf("%s: kunci dari akun lama disimpan", mode)
		}
		k.add(simKey, wolKeyAlien)
		if _, keys := k.state(); keys != wolKey+" "+wolKeyAlien || !x.hubNow.Load() || loadConfig().WakeKeys != saved || k.headless != (mode == "host") {
			t.Fatalf("%s: di memori %d kunci, di berkas %d, sambung ulang %v", mode, len(strings.Fields(keys)), len(strings.Fields(loadConfig().WakeKeys)), x.hubNow.Load())
		}
	}
}

// Pendaftaran PC sungguhan tidak bergantung pada kunci akun, dan kunci akun yang berganti membuang kunci bangunnya.
func TestRegistrationHidesAccountKey(t *testing.T) {
	t.Setenv("APPDATA", t.TempDir())
	regs := make(chan Msg, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		var m Msg
		c.ReadJSON(&m)
		regs <- m
		c.Close()
	}))
	defer srv.Close()
	var got []string
	for _, key := range []string{"kunci-1", "kunci-2"} {
		h := &Host{cfg: &Config{ID: "111222333", Password: "pw", Key: strings.Repeat("k", 32), AcctToken: "tok", AcctKey: key, WakeKeys: wolKey, WakeLAN: true}}
		h.runHubOnce("ws"+strings.TrimPrefix(srv.URL, "http"), true)
		b, _ := json.Marshal(<-regs)
		got = append(got, string(b))
		h.acctEdit(func(s *acctSess) bool { s.Key = "kunci-3"; return true })
		if len(h.cfg.WakeKeys) != 0 {
			t.Fatal("kunci bangun tertinggal sesudah kunci akun berganti")
		}
	}
	if got[0] != got[1] || !strings.Contains(got[0], "nets") {
		t.Fatalf("pendaftaran bergantung pada kunci akun:\n%s\n%s", got[0], got[1])
	}
}

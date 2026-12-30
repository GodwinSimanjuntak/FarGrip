package main

import (
	"encoding/hex"
	"net/http/httptest"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

type fakeWS struct {
	mu  sync.Mutex
	out []Msg
}

func (f *fakeWS) send(m any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.out = append(f.out, m.(Msg))
	return nil
}

func (f *fakeWS) last() Msg {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.out) == 0 {
		return Msg{}
	}
	return f.out[len(f.out)-1]
}

type passed struct {
	m  Msg
	ke []byte
}

func testGate(c authConf) (*authGate, *[]passed) {
	var mu sync.Mutex
	var got []passed
	g := newAuthGate(func() authConf { return c }, func(_ sender, m Msg, ke []byte) {
		mu.Lock()
		got = append(got, passed{m, ke})
		mu.Unlock()
	})
	return g, &got
}

const testHostID = "123456789"

// gateTry menjalankan satu percobaan sambung lengkap. Hasil: alasan reject, "wrong" (client sendiri tahu
// rahasianya salah lalu pergi), atau "" bila lolos; ke = kunci sesi milik client.
func gateTry(g *authGate, ws *fakeWS, sid, mode, secret, action, from string) (string, []byte) {
	pc := newPakeClient(testHostID, mode, action, "LAPTOP", pakeW(mode, testHostID, secret), nil)
	g.connect(ws, Msg{T: "connect", SID: sid, V: 2, Mode: mode, Pake: hex.EncodeToString(pc.pA), Name: "LAPTOP", From: from, Action: action})
	m := ws.last()
	if m.T == "reject" {
		return m.Reason, nil
	}
	if m.T != "pake" {
		return "tanpa-pake:" + m.T, nil
	}
	keys, ok := pc.finish(m.Pake, m.Conf)
	if !ok {
		g.drop(ws, sid) // client mengirim bye
		return "wrong", nil
	}
	n := len(ws.out)
	g.confirm(ws, Msg{T: "pake-ok", SID: sid, Conf: hex.EncodeToString(keys.cA)})
	if len(ws.out) > n && ws.last().T == "reject" {
		return ws.last().Reason, nil
	}
	return "", keys.ke
}

func TestGateRejectsOldClients(t *testing.T) {
	g, got := testGate(authConf{ID: testHostID, Password: "rahasia1"})
	ws := &fakeWS{}
	g.connect(ws, Msg{T: "connect", SID: "s1", Acct: true, From: "1.2.3.4"})
	if r := ws.last(); r.T != "reject" || r.Reason != "update-needed" || len(*got) != 0 {
		t.Fatalf("connect v1 (password polos / acct dari hub) harus ditolak: %+v", r)
	}
}

func TestGatePassword(t *testing.T) {
	g, got := testGate(authConf{ID: testHostID, Password: "rahasia1"})
	ws := &fakeWS{}
	r, ke := gateTry(g, ws, "s1", "pw", "rahasia1", "", "10.0.0.2")
	if r != "" || len(*got) != 1 {
		t.Fatalf("password benar ditolak: %q", r)
	}
	if hex.EncodeToString((*got)[0].ke) != hex.EncodeToString(ke) {
		t.Fatal("kunci sesi host dan client berbeda")
	}
	g.mu.Lock()
	mine, _ := g.failCountLocked("10.0.0.2")
	g.mu.Unlock()
	if mine != 0 {
		t.Fatalf("percobaan yang lolos masih dihitung gagal: %d", mine)
	}
	if r, _ := gateTry(g, ws, "s2", "pw", "salah", "", "10.0.0.2"); r != "wrong" {
		t.Fatalf("password salah: %q", r)
	}
	// client jahat yang mengirim konfirmasi asal
	pc := newPakeClient(testHostID, "pw", "", "X", pakeW("pw", testHostID, "tebak"), nil)
	g.connect(ws, Msg{T: "connect", SID: "s3", V: 2, Mode: "pw", Pake: hex.EncodeToString(pc.pA), From: "10.0.0.2"})
	g.confirm(ws, Msg{T: "pake-ok", SID: "s3", Conf: strings.Repeat("ab", 32)})
	if r := ws.last(); r.Reason != "bad-password" || len(*got) != 1 {
		t.Fatalf("konfirmasi palsu: %+v", r)
	}
}

func TestGateRateLimit(t *testing.T) {
	g, got := testGate(authConf{ID: testHostID, Password: "rahasia1"})
	ws := &fakeWS{}
	for i := 0; i < 5; i++ {
		if r, _ := gateTry(g, ws, "w"+string(rune('a'+i)), "pw", "tebakan", "", "6.6.6.6"); r != "wrong" {
			t.Fatalf("tebakan %d: %q", i, r)
		}
	}
	if r, _ := gateTry(g, ws, "w6", "pw", "rahasia1", "", "6.6.6.6"); r != "rate-limit" {
		t.Fatalf("tebakan ke-6 dari sumber yang sama harus dibatasi: %q", r)
	}
	if r, _ := gateTry(g, ws, "ok", "pw", "rahasia1", "", "10.0.0.2"); r != "" {
		t.Fatalf("sumber lain ikut terblokir: %q", r)
	}
	if len(*got) != 1 {
		t.Fatalf("lolos %d kali", len(*got))
	}
}

func TestGateAccount(t *testing.T) {
	_, key := acctSecretsFast("pemilik@contoh.id", "password-akun")
	g, got := testGate(authConf{ID: testHostID, Password: "rahasia1"})
	ws := &fakeWS{}
	if r, _ := gateTry(g, ws, "a1", "acct", key, "", "10.0.0.2"); r != "acct-none" {
		t.Fatalf("PC tanpa akun: %q", r)
	}
	g, got = testGate(authConf{ID: testHostID, Password: "rahasia1", AcctKey: key, NoAcct: true})
	if r, _ := gateTry(g, ws, "a2", "acct", key, "", "10.0.0.2"); r != "acct-disabled" {
		t.Fatalf("akses akun dimatikan: %q", r)
	}
	g, got = testGate(authConf{ID: testHostID, Password: "rahasia1", AcctKey: key})
	// kunci akun diturunkan dari password akun, jadi bisa ditebak: penebak dibatasi 5 / menit seperti password,
	// dan pemilik dari alamatnya sendiri tetap bisa masuk
	for i := 0; i < 5; i++ {
		if r, _ := gateTry(g, ws, "x", "acct", strings.Repeat("0", 64), "", "6.6.6.6"); r != "wrong" {
			t.Fatalf("kunci akun lain ke-%d: %q", i+1, r)
		}
	}
	if r, _ := gateTry(g, ws, "x6", "acct", strings.Repeat("0", 64), "", "6.6.6.6"); r != "rate-limit" {
		t.Fatalf("penebak kunci akun tidak dibatasi: %q", r)
	}
	if r, _ := gateTry(g, ws, "a3", "acct", key, "shutdown", "10.0.0.2"); r != "" {
		t.Fatalf("kunci akun benar ditolak: %q", r)
	}
	if p := (*got)[0]; p.m.Action != "shutdown" || p.ke == nil {
		t.Fatalf("hasil: %+v", p)
	}
	// password PC tidak berlaku sebagai kunci akun, dan sebaliknya
	if r, _ := gateTry(g, ws, "a4", "acct", "rahasia1", "", "10.0.0.2"); r != "wrong" {
		t.Fatalf("password dipakai sebagai kunci akun: %q", r)
	}
	if r, _ := gateTry(g, ws, "a5", "pw", key, "", "10.0.0.2"); r != "wrong" {
		t.Fatalf("kunci akun dipakai sebagai password: %q", r)
	}
}

func TestGateAskMode(t *testing.T) {
	g, got := testGate(authConf{ID: testHostID, Password: "rahasia1"})
	ws := &fakeWS{}
	g.connect(ws, Msg{T: "connect", SID: "q1", V: 2, Mode: "ask", From: "10.0.0.2"})
	if r := ws.last(); r.Reason != "need-password" {
		t.Fatalf("PC yang wajib password menerima tanpa password: %+v", r)
	}
	g, got = testGate(authConf{ID: testHostID, Password: "rahasia1", Verify: "ask"})
	g.connect(ws, Msg{T: "connect", SID: "q2", V: 2, Mode: "ask", Action: "shutdown", From: "10.0.0.2"})
	if r := ws.last(); r.Reason != "need-password" {
		t.Fatalf("aksi daya tanpa password: %+v", r)
	}
	g.connect(ws, Msg{T: "connect", SID: "q3", V: 2, Mode: "ask", From: "10.0.0.2"})
	if len(*got) != 1 || (*got)[0].ke != nil {
		t.Fatalf("mode ask: %+v", *got)
	}
}

// "Hanya perangkat di akun saya": ID + password (yang benar sekalipun, mis. bocor / dilihat tamu) dan minta izin
// ditolak, termasuk aksi daya dan ambil alih; kunci akun yang sama tetap masuk. Penolakan terjadi sebelum PAKE, jadi
// tidak dihitung sebagai tebakan password.
func TestGateAccountOnly(t *testing.T) {
	_, key := acctSecretsFast("pemilik@contoh.id", "password-akun")
	g, got := testGate(authConf{ID: testHostID, Password: "rahasia1", AcctKey: key, Verify: "acct"})
	ws := &fakeWS{}
	for _, action := range []string{"", "shutdown", "lock", "kick"} {
		if r, _ := gateTry(g, ws, "p"+action, "pw", "rahasia1", action, "10.0.0.2"); r != "acct-only" {
			t.Fatalf("password benar, aksi %q: %q", action, r)
		}
	}
	g.connect(ws, Msg{T: "connect", SID: "q", V: 2, Mode: "ask", From: "10.0.0.2"})
	if r := ws.last(); r.T != "reject" || r.Reason != "acct-only" {
		t.Fatalf("minta izin: %+v", r)
	}
	if len(*got) != 0 {
		t.Fatalf("lolos tanpa akun: %+v", *got)
	}
	g.mu.Lock()
	mine, _ := g.failCountLocked("10.0.0.2")
	pending := len(g.pakes)
	g.mu.Unlock()
	if mine != 0 || pending != 0 {
		t.Fatalf("penolakan dihitung tebakan (%d) / menyisakan PAKE (%d)", mine, pending)
	}
	if r, _ := gateTry(g, ws, "x", "acct", strings.Repeat("0", 64), "", "10.0.0.2"); r != "wrong" {
		t.Fatalf("kunci akun lain: %q", r)
	}
	if r, _ := gateTry(g, ws, "a", "acct", key, "", "10.0.0.2"); r != "" {
		t.Fatalf("perangkat akun yang sama ditolak: %q", r)
	}
	if len(*got) != 1 || (*got)[0].m.Mode != "acct" || (*got)[0].ke == nil {
		t.Fatalf("hasil: %+v", *got)
	}
	// PC yang keluar dari akun tetap tertutup untuk password (tidak diam-diam kembali ke ID + password)
	g, got = testGate(authConf{ID: testHostID, Password: "rahasia1", Verify: "acct"})
	if r, _ := gateTry(g, ws, "p2", "pw", "rahasia1", "", "10.0.0.2"); r != "acct-only" || len(*got) != 0 {
		t.Fatalf("PC tanpa akun menerima password: %q", r)
	}
}

func TestGatePendingExpiresAndIsBoundToConnection(t *testing.T) {
	g, got := testGate(authConf{ID: testHostID, Password: "rahasia1"})
	g.ttl = 30 * time.Millisecond
	ws, other := &fakeWS{}, &fakeWS{}
	pc := newPakeClient(testHostID, "pw", "", "", pakeW("pw", testHostID, "rahasia1"), nil)
	g.connect(ws, Msg{T: "connect", SID: "e1", V: 2, Mode: "pw", Pake: hex.EncodeToString(pc.pA), From: "10.0.0.2"})
	keys, ok := pc.finish(ws.last().Pake, ws.last().Conf)
	if !ok {
		t.Fatal("verifikasi gagal")
	}
	g.confirm(other, Msg{SID: "e1", Conf: hex.EncodeToString(keys.cA)}) // koneksi hub lain: diabaikan
	if len(*got) != 0 {
		t.Fatal("konfirmasi dari koneksi lain diterima")
	}
	time.Sleep(80 * time.Millisecond)
	g.confirm(ws, Msg{SID: "e1", Conf: hex.EncodeToString(keys.cA)})
	if len(*got) != 0 {
		t.Fatal("konfirmasi setelah kedaluwarsa diterima")
	}
}

// acctSecretsFast = acctSecrets dengan iterasi kecil, khusus uji (bentuk keluarannya sama).
func acctSecretsFast(email, pw string) (string, string) {
	a := pakeWHex("uji-auth", email, pw)
	d := pakeWHex("uji-dev", email, pw)
	return a, d
}

// --- ujung ke ujung: client -> hub sungguhan -> host (authGate) ---

// fakeHost mendaftar ke hub lalu menjawab seperti host_windows.go: PAKE, offer ber-MAC, cek MAC answer.
// Bila MAC answer cocok, host mengirim "done" (tanda lolos untuk uji). seen (opsional) menerima salinan setiap
// pesan "connect" dari hub.
func fakeHost(t *testing.T, base string, c authConf, seen ...chan<- Msg) {
	t.Helper()
	conn, _, err := websocket.DefaultDialer.Dial(base+"/ws/host", nil)
	if err != nil {
		t.Fatal(err)
	}
	ws := newWS(conn)
	t.Cleanup(ws.close)
	ws.send(Msg{T: "register", ID: c.ID, Key: strings.Repeat("k", 32), Name: "HOST-UJI"})
	var reg Msg
	if conn.ReadJSON(&reg); reg.T != "registered" {
		t.Fatalf("daftar ke hub: %+v", reg)
	}
	var mu sync.Mutex
	keys := map[string][]byte{}
	g := newAuthGate(func() authConf { return c }, func(s sender, m Msg, ke []byte) {
		mu.Lock()
		keys[m.SID] = ke
		mu.Unlock()
		sdp := "v=0\r\na=fingerprint:sha-256 AA:BB:CC:DD:EE:FF:00:11:22:33:44:55:66:77:88:99:AA:BB:CC:DD:EE:FF:00:11:22:33:44:55:66:77:88:99\r\n"
		s.send(Msg{T: "offer", SID: m.SID, SDP: sdp, Mac: sdpMAC(ke, "offer", sdp)})
	})
	go func() {
		for {
			var m Msg
			if err := conn.ReadJSON(&m); err != nil {
				return
			}
			switch m.T {
			case "connect":
				for _, ch := range seen {
					ch <- m
				}
				g.connect(ws, m)
			case "pake-ok":
				g.confirm(ws, m)
			case "bye":
				g.drop(ws, m.SID)
			case "answer":
				mu.Lock()
				ke := keys[m.SID]
				mu.Unlock()
				if sdpMACOK(ke, "answer", m.SDP, m.Mac) {
					ws.send(Msg{T: "done", SID: m.SID})
				} else {
					ws.send(Msg{T: "reject", SID: m.SID, Reason: "tampered"})
				}
			}
		}
	}()
}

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
	pc := newPakeClient(testHostID, mode, "", "GO-UJI", pakeW(mode, testHostID, secret), nil)
	conn.WriteJSON(Msg{T: "connect", ID: testHostID, V: 2, Mode: mode, Name: "GO-UJI", Pake: hex.EncodeToString(pc.pA), Caller: caller})
	var keys pakeKeys
	for {
		var m Msg
		if err := conn.ReadJSON(&m); err != nil {
			return "putus: " + err.Error()
		}
		switch m.T {
		case "pake":
			k, ok := pc.finish(m.Pake, m.Conf)
			if !ok {
				return "wrong"
			}
			keys = k
			conn.WriteJSON(Msg{T: "pake-ok", Conf: hex.EncodeToString(k.cA)})
		case "offer":
			if !sdpMACOK(keys.ke, "offer", m.SDP, m.Mac) {
				return "tampered"
			}
			sdp := "v=0\r\na=fingerprint:sha-256 01:02\r\n"
			conn.WriteJSON(Msg{T: "answer", SDP: sdp, Mac: sdpMAC(keys.ke, "answer", sdp)})
		case "done":
			return "ok"
		case "reject", "error":
			return m.Reason
		case "bye": // koneksi host ke hub putus di tengah percobaan ini: tidak akan ada jawaban lagi
			return "bye: " + m.Reason
		}
	}
}

func TestAuthThroughHub(t *testing.T) {
	_, key := acctSecretsFast("pemilik@contoh.id", "password-akun")
	srv := httptest.NewServer(NewHub(nil).Handler())
	defer srv.Close()
	base := "ws" + strings.TrimPrefix(srv.URL, "http")
	fakeHost(t, base, authConf{ID: testHostID, Password: "rahasia1", AcctKey: key})

	for _, tc := range []struct{ mode, secret, want string }{
		{"pw", "rahasia1", "ok"},
		{"pw", "salah", "wrong"},
		{"acct", key, "ok"},
		{"acct", strings.Repeat("1", 64), "wrong"},
	} {
		if got := goClient(t, base, tc.mode, tc.secret); got != tc.want {
			t.Errorf("Go %s/%s: %s, mau %s", tc.mode, tc.secret[:4], got, tc.want)
		}
	}

	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node tidak ada: uji client JavaScript dilewati")
	}
	for _, tc := range []struct{ mode, secret, want string }{
		{"pw", "rahasia1", "ok"},
		{"pw", "salah", "bad-password"},
		{"acct", pakeWHex("acct", testHostID, key), "ok"},
		{"acct", pakeWHex("acct", testHostID, strings.Repeat("2", 64)), "acct-bad"},
	} {
		out, _ := exec.Command(node, "tests/e2e-client.js", base, testHostID, tc.secret, tc.mode).CombinedOutput()
		if got := strings.TrimSpace(string(out)); got != tc.want {
			t.Errorf("JS %s: %q, mau %q", tc.mode, got, tc.want)
		}
	}
}

// Penebak dari banyak alamat tidak boleh mengunci pemilik yang tahu password benar (temuan judge F4).
func TestGateGlobalLimitSparesCleanSource(t *testing.T) {
	g, _ := testGate(authConf{ID: testHostID, Password: "rahasia1"})
	ws := &fakeWS{}
	for i := 0; i < 60; i++ {
		src := "6.6." + strconv.Itoa(i/5) + ".1"
		if r, _ := gateTry(g, ws, "g"+strconv.Itoa(i), "pw", "tebakan", "", src); r != "wrong" {
			t.Fatalf("tebakan %d: %q", i, r)
		}
	}
	// sumber yang sudah salah sekali ditolak selama serangan
	if r, _ := gateTry(g, ws, "g-again", "pw", "tebakan", "", "6.6.0.1"); r != "rate-limit" {
		t.Fatalf("penebak lama tidak dibatasi: %q", r)
	}
	if r, _ := gateTry(g, ws, "owner", "pw", "rahasia1", "", "10.0.0.2"); r != "" {
		t.Fatalf("pemilik terkunci oleh penebak: %q", r)
	}
}

// Satu sumber tidak bisa memenuhi antrean verifikasi yang tidak pernah dijawab (temuan judge F4).
func TestGatePendingCapPerSource(t *testing.T) {
	g, _ := testGate(authConf{ID: testHostID, Password: "rahasia1"})
	ws := &fakeWS{}
	for i := 0; i < 2; i++ {
		pc := newPakeClient(testHostID, "pw", "", "X", pakeW("pw", testHostID, "apa"), nil)
		g.connect(ws, Msg{T: "connect", SID: "p" + strconv.Itoa(i), V: 2, Mode: "pw", Pake: hex.EncodeToString(pc.pA), From: "6.6.6.6"})
		if ws.last().T != "pake" {
			t.Fatalf("permintaan %d: %+v", i, ws.last())
		}
	}
	pc := newPakeClient(testHostID, "pw", "", "X", pakeW("pw", testHostID, "apa"), nil)
	g.connect(ws, Msg{T: "connect", SID: "p3", V: 2, Mode: "pw", Pake: hex.EncodeToString(pc.pA), From: "6.6.6.6"})
	if r := ws.last(); r.Reason != "rate-limit" {
		t.Fatalf("antrean per sumber tidak dibatasi: %+v", r)
	}
	if r, _ := gateTry(g, ws, "owner", "pw", "rahasia1", "", "10.0.0.2"); r != "" {
		t.Fatalf("pemilik tertahan antrean penyerang: %q", r)
	}
}

// Penebak yang berganti alamat di satu /64 tetap dihitung satu sumber, dan mode akun punya batas per jam
// dari semua sumber bersama (temuan judge ronde 3 F1).
func TestGateRotatingSourcesLimited(t *testing.T) {
	_, key := acctSecretsFast("pemilik@contoh.id", "password-akun")
	g, _ := testGate(authConf{ID: testHostID, Password: "rahasia1", AcctKey: key})
	ws := &fakeWS{}
	limited := 0
	for i := 0; i < 20; i++ {
		src := "2001:db8:1:2::" + strconv.FormatInt(int64(i+1), 16)
		if r, _ := gateTry(g, ws, "v6-"+strconv.Itoa(i), "pw", "tebakan", "", src); r == "rate-limit" {
			limited++
		}
	}
	if limited < 15 {
		t.Fatalf("alamat berbeda di satu /64 tidak dihitung bersama: %d dibatasi", limited)
	}
	// 30 alamat IPv4 berbeda, satu tebakan akun masing-masing, lalu mode akun berhenti untuk semua
	for i := 0; i < acctFailsPerHour; i++ {
		if r, _ := gateTry(g, ws, "a-"+strconv.Itoa(i), "acct", strings.Repeat("0", 64), "", "198.51.100."+strconv.Itoa(i+1)); r != "wrong" {
			t.Fatalf("tebakan akun %d: %q", i, r)
		}
	}
	if r, _ := gateTry(g, ws, "a-next", "acct", strings.Repeat("0", 64), "", "203.0.113.9"); r != "rate-limit" {
		t.Fatalf("mode akun tidak dijeda setelah %d tebakan salah: %q", acctFailsPerHour, r)
	}
	// password PC tetap berlaku untuk pemilik
	if r, _ := gateTry(g, ws, "owner", "pw", "rahasia1", "", "10.0.0.2"); r != "" {
		t.Fatalf("password PC ikut terkunci: %q", r)
	}
}

func TestLimitKey(t *testing.T) {
	if limitKey("2001:db8:1:2::5") != limitKey("2001:db8:1:2:ffff::9") {
		t.Error("dua alamat di satu /64 beda kunci")
	}
	if limitKey("2001:db8:1:3::5") == limitKey("2001:db8:1:2::5") {
		t.Error("/64 berbeda dianggap sama")
	}
	if limitKey("203.0.113.5") != "203.0.113.5" {
		t.Error("IPv4 berubah")
	}
}

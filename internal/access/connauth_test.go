package access

import (
	"encoding/hex"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"fargrip/internal/proto"
	"fargrip/internal/testkit"
)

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

func testGate(c AuthConf) (*AuthGate, *[]passed) {
	var mu sync.Mutex
	var got []passed
	g := NewAuthGate(func() AuthConf { return c }, func(_ Sender, m proto.Msg, ke []byte) {
		mu.Lock()
		got = append(got, passed{m, ke})
		mu.Unlock()
	})
	return g, &got
}

// gateTry menjalankan satu percobaan sambung lengkap. Hasil: alasan reject, "wrong" (client sendiri tahu
// rahasianya salah lalu pergi), atau "" bila lolos; ke = kunci sesi milik client.
func gateTry(g *AuthGate, ws *fakeWS, sid, mode, secret, action, from string) (string, []byte) {
	pc := proto.NewPakeClient(testkit.HostIDForTest, mode, action, "LAPTOP", proto.PakeW(mode, testkit.HostIDForTest, secret), nil)
	g.Connect(ws, proto.Msg{T: "connect", SID: sid, V: 2, Mode: mode, Pake: hex.EncodeToString(pc.PA), Name: "LAPTOP", From: from, Action: action})
	m := ws.last()
	if m.T == "reject" {
		return m.Reason, nil
	}
	if m.T != "pake" {
		return "tanpa-pake:" + m.T, nil
	}
	keys, ok := pc.Finish(m.Pake, m.Conf)
	if !ok {
		g.Drop(ws, sid) // client mengirim bye
		return "wrong", nil
	}
	n := len(ws.out)
	g.Confirm(ws, proto.Msg{T: "pake-ok", SID: sid, Conf: hex.EncodeToString(keys.CA)})
	if len(ws.out) > n && ws.last().T == "reject" {
		return ws.last().Reason, nil
	}
	return "", keys.Ke
}

func TestGateRejectsOldClients(t *testing.T) {
	g, got := testGate(AuthConf{ID: testkit.HostIDForTest, Password: "rahasia1"})
	ws := &fakeWS{}
	g.Connect(ws, proto.Msg{T: "connect", SID: "s1", Acct: true, From: "1.2.3.4"})
	if r := ws.last(); r.T != "reject" || r.Reason != "update-needed" || len(*got) != 0 {
		t.Fatalf("connect v1 (password polos / acct dari hub) harus ditolak: %+v", r)
	}
}

func TestGatePassword(t *testing.T) {
	g, got := testGate(AuthConf{ID: testkit.HostIDForTest, Password: "rahasia1"})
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
	pc := proto.NewPakeClient(testkit.HostIDForTest, "pw", "", "X", proto.PakeW("pw", testkit.HostIDForTest, "tebak"), nil)
	g.Connect(ws, proto.Msg{T: "connect", SID: "s3", V: 2, Mode: "pw", Pake: hex.EncodeToString(pc.PA), From: "10.0.0.2"})
	g.Confirm(ws, proto.Msg{T: "pake-ok", SID: "s3", Conf: strings.Repeat("ab", 32)})
	if r := ws.last(); r.Reason != "bad-password" || len(*got) != 1 {
		t.Fatalf("konfirmasi palsu: %+v", r)
	}
}

func TestGateRateLimit(t *testing.T) {
	g, got := testGate(AuthConf{ID: testkit.HostIDForTest, Password: "rahasia1"})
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
	g, got := testGate(AuthConf{ID: testkit.HostIDForTest, Password: "rahasia1"})
	ws := &fakeWS{}
	if r, _ := gateTry(g, ws, "a1", "acct", key, "", "10.0.0.2"); r != "acct-none" {
		t.Fatalf("PC tanpa akun: %q", r)
	}
	g, got = testGate(AuthConf{ID: testkit.HostIDForTest, Password: "rahasia1", AcctKey: key, NoAcct: true})
	if r, _ := gateTry(g, ws, "a2", "acct", key, "", "10.0.0.2"); r != "acct-disabled" {
		t.Fatalf("akses akun dimatikan: %q", r)
	}
	g, got = testGate(AuthConf{ID: testkit.HostIDForTest, Password: "rahasia1", AcctKey: key})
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
	g, got := testGate(AuthConf{ID: testkit.HostIDForTest, Password: "rahasia1"})
	ws := &fakeWS{}
	g.Connect(ws, proto.Msg{T: "connect", SID: "q1", V: 2, Mode: "ask", From: "10.0.0.2"})
	if r := ws.last(); r.Reason != "need-password" {
		t.Fatalf("PC yang wajib password menerima tanpa password: %+v", r)
	}
	g, got = testGate(AuthConf{ID: testkit.HostIDForTest, Password: "rahasia1", Verify: "ask"})
	g.Connect(ws, proto.Msg{T: "connect", SID: "q2", V: 2, Mode: "ask", Action: "shutdown", From: "10.0.0.2"})
	if r := ws.last(); r.Reason != "need-password" {
		t.Fatalf("aksi daya tanpa password: %+v", r)
	}
	g.Connect(ws, proto.Msg{T: "connect", SID: "q3", V: 2, Mode: "ask", From: "10.0.0.2"})
	if len(*got) != 1 || (*got)[0].ke != nil {
		t.Fatalf("mode ask: %+v", *got)
	}
}

// "Hanya perangkat di akun saya": ID + password (yang benar sekalipun, mis. bocor / dilihat tamu) dan minta izin
// ditolak, termasuk aksi daya dan ambil alih; kunci akun yang sama tetap masuk. Penolakan terjadi sebelum PAKE, jadi
// tidak dihitung sebagai tebakan password.
func TestGateAccountOnly(t *testing.T) {
	_, key := acctSecretsFast("pemilik@contoh.id", "password-akun")
	g, got := testGate(AuthConf{ID: testkit.HostIDForTest, Password: "rahasia1", AcctKey: key, Verify: "acct"})
	ws := &fakeWS{}
	for _, action := range []string{"", "shutdown", "lock", "kick"} {
		if r, _ := gateTry(g, ws, "p"+action, "pw", "rahasia1", action, "10.0.0.2"); r != "acct-only" {
			t.Fatalf("password benar, aksi %q: %q", action, r)
		}
	}
	g.Connect(ws, proto.Msg{T: "connect", SID: "q", V: 2, Mode: "ask", From: "10.0.0.2"})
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
	g, got = testGate(AuthConf{ID: testkit.HostIDForTest, Password: "rahasia1", Verify: "acct"})
	if r, _ := gateTry(g, ws, "p2", "pw", "rahasia1", "", "10.0.0.2"); r != "acct-only" || len(*got) != 0 {
		t.Fatalf("PC tanpa akun menerima password: %q", r)
	}
}

func TestGatePendingExpiresAndIsBoundToConnection(t *testing.T) {
	g, got := testGate(AuthConf{ID: testkit.HostIDForTest, Password: "rahasia1"})
	g.ttl = 30 * time.Millisecond
	ws, other := &fakeWS{}, &fakeWS{}
	pc := proto.NewPakeClient(testkit.HostIDForTest, "pw", "", "", proto.PakeW("pw", testkit.HostIDForTest, "rahasia1"), nil)
	g.Connect(ws, proto.Msg{T: "connect", SID: "e1", V: 2, Mode: "pw", Pake: hex.EncodeToString(pc.PA), From: "10.0.0.2"})
	keys, ok := pc.Finish(ws.last().Pake, ws.last().Conf)
	if !ok {
		t.Fatal("verifikasi gagal")
	}
	g.Confirm(other, proto.Msg{SID: "e1", Conf: hex.EncodeToString(keys.CA)}) // koneksi hub lain: diabaikan
	if len(*got) != 0 {
		t.Fatal("konfirmasi dari koneksi lain diterima")
	}
	time.Sleep(80 * time.Millisecond)
	g.Confirm(ws, proto.Msg{SID: "e1", Conf: hex.EncodeToString(keys.CA)})
	if len(*got) != 0 {
		t.Fatal("konfirmasi setelah kedaluwarsa diterima")
	}
}

// acctSecretsFast = AcctSecrets dengan iterasi kecil, khusus uji (bentuk keluarannya sama).
func acctSecretsFast(email, pw string) (string, string) {
	a := proto.PakeWHex("uji-auth", email, pw)
	d := proto.PakeWHex("uji-dev", email, pw)
	return a, d
}

// --- ujung ke ujung: client -> hub sungguhan -> host (AuthGate) ---

// Penebak dari banyak alamat tidak boleh mengunci pemilik yang tahu password benar (temuan judge F4).
func TestGateGlobalLimitSparesCleanSource(t *testing.T) {
	g, _ := testGate(AuthConf{ID: testkit.HostIDForTest, Password: "rahasia1"})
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
	g, _ := testGate(AuthConf{ID: testkit.HostIDForTest, Password: "rahasia1"})
	ws := &fakeWS{}
	for i := 0; i < 2; i++ {
		pc := proto.NewPakeClient(testkit.HostIDForTest, "pw", "", "X", proto.PakeW("pw", testkit.HostIDForTest, "apa"), nil)
		g.Connect(ws, proto.Msg{T: "connect", SID: "p" + strconv.Itoa(i), V: 2, Mode: "pw", Pake: hex.EncodeToString(pc.PA), From: "6.6.6.6"})
		if ws.last().T != "pake" {
			t.Fatalf("permintaan %d: %+v", i, ws.last())
		}
	}
	pc := proto.NewPakeClient(testkit.HostIDForTest, "pw", "", "X", proto.PakeW("pw", testkit.HostIDForTest, "apa"), nil)
	g.Connect(ws, proto.Msg{T: "connect", SID: "p3", V: 2, Mode: "pw", Pake: hex.EncodeToString(pc.PA), From: "6.6.6.6"})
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
	g, _ := testGate(AuthConf{ID: testkit.HostIDForTest, Password: "rahasia1", AcctKey: key})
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
	for i := 0; i < AcctFailsPerHour; i++ {
		if r, _ := gateTry(g, ws, "a-"+strconv.Itoa(i), "acct", strings.Repeat("0", 64), "", "198.51.100."+strconv.Itoa(i+1)); r != "wrong" {
			t.Fatalf("tebakan akun %d: %q", i, r)
		}
	}
	if r, _ := gateTry(g, ws, "a-next", "acct", strings.Repeat("0", 64), "", "203.0.113.9"); r != "rate-limit" {
		t.Fatalf("mode akun tidak dijeda setelah %d tebakan salah: %q", AcctFailsPerHour, r)
	}
	// password PC tetap berlaku untuk pemilik
	if r, _ := gateTry(g, ws, "owner", "pw", "rahasia1", "", "10.0.0.2"); r != "" {
		t.Fatalf("password PC ikut terkunci: %q", r)
	}
}

func TestLimitKey(t *testing.T) {
	if LimitKey("2001:db8:1:2::5") != LimitKey("2001:db8:1:2:ffff::9") {
		t.Error("dua alamat di satu /64 beda kunci")
	}
	if LimitKey("2001:db8:1:3::5") == LimitKey("2001:db8:1:2::5") {
		t.Error("/64 berbeda dianggap sama")
	}
	if LimitKey("203.0.113.5") != "203.0.113.5" {
		t.Error("IPv4 berubah")
	}
}

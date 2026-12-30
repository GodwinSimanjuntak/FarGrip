package access

import (
	"encoding/hex"
	"fmt"
	"testing"
	"time"

	"fargrip/internal/proto"
	"fargrip/internal/testkit"
)

// wasRight: src pernah lolos dengan secret.
func wasRight(l *guessLog, src, secret string, now time.Time) {
	l.allow(src, secret, now)
	l.passed(src, secret, now)
}

// Orang asing yang menghabiskan jatah tebakan tidak mengunci pemiliknya, dan jedanya makin panjang (KAM-11, KAM-13).
func TestGuessLog(t *testing.T) {
	l, now := newGuessLog(3, 6), time.Now()
	wasRight(l, "rumah", "s", now)
	n := 0
	for i := range 20 {
		if l.allow(fmt.Sprint("asing ", i), "s", now) {
			n++
		}
	}
	if n != 6 {
		t.Fatalf("%d tebakan dari sumber yang belum dikenal, batasnya 6", n)
	}
	if !l.allow("rumah", "s", now) {
		t.Error("sumber yang dikenal ikut menunggu")
	}
	// berapa lama berhenti sesudah tiap kali jatahnya habis
	var waits []time.Duration
	for range 6 {
		at := now
		for !l.allow("berikutnya", "s", now) {
			now = now.Add(time.Minute)
		}
		waits = append(waits, now.Sub(at).Round(time.Minute))
		for i := 0; l.allow(fmt.Sprint(now, i), "s", now); i++ {
		}
	}
	if fmt.Sprint(waits) != "[5m0s 10m0s 20m0s 40m0s 1h0m0s 1h0m0s]" {
		t.Errorf("lama jedanya: %v", waits)
	}
	now = now.Add(4 * guessPauseMax) // sudah lama tenang: mulai pendek lagi
	for i := 0; l.allow(fmt.Sprint("x", i), "s", now); i++ {
	}
	if l.pause != guessPauseMin {
		t.Errorf("sesudah lama tenang jedanya %v", l.pause)
	}

	l = newGuessLog(3, 100)
	n = 0
	for range 10 {
		if l.allow("satu", "s", now) {
			n++
		}
	}
	if n != 3 || !l.allow("satu", "s", now.Add(time.Hour)) {
		t.Errorf("%d tebakan sejam dari satu sumber, batasnya 3", n)
	}
	for range 50 { // yang benar tidak memakan jatah, dan yang gagal sebelumnya tidak dihitung lagi
		l.allow("dua", "s", now)
		if !l.allow("dua", "s", now) {
			t.Fatal("percobaan yang benar memakan jatah")
		}
		l.passed("dua", "s", now)
	}
	if l.count(now) != 1 { // yang satu jam kemudian, sesudah tiga yang pertama lewat waktunya
		t.Errorf("tercatat %d salah", l.count(now))
	}
}

// Yang dikenal pun terbatas: dari satu alamat, dan dari semuanya bersama. Jaringan jelek yang menggagalkan empat sambungan semenit
// selama sejam tetap boleh mencoba.
func TestGuessLogKnown(t *testing.T) {
	l, now := newGuessLog(3, 6), time.Now()
	for i := range guessKnownMax {
		wasRight(l, fmt.Sprint("dikenal ", i), "s", now)
	}
	for i := range 4 * 59 {
		if !l.allow("dikenal 0", "s", now.Add(time.Duration(i)*15*time.Second)) {
			t.Fatalf("pemiliknya ditolak pada percobaan ke-%d", i+1)
		}
	}
	n := 0
	for i := range 100 * guessKnownMax {
		if l.allow(fmt.Sprint("dikenal ", i%guessKnownMax), "s", now) {
			n++
		}
	}
	if n > guessKnownAll {
		t.Errorf("%d tebakan sejam dari semua yang dikenal, batasnya %d", n, guessKnownAll)
	}
	if !l.allow("asing", "s", now) {
		t.Error("jatah yang belum dikenal ikut habis")
	}
}

// Yang tahu password PC tidak otomatis dikenal untuk kunci akun: rahasianya lain.
func TestGuessKnownPerSecret(t *testing.T) {
	_, key := acctSecretsFast("pemilik@contoh.id", "password-akun")
	g, _ := testGate(AuthConf{ID: testkit.HostIDForTest, Password: "rahasia1", AcctKey: key})
	ws := &fakeWS{}
	if r, _ := gateTry(g, ws, "tamu", "pw", "rahasia1", "", "36.86.1.2"); r != "" {
		t.Fatalf("password yang benar: %q", r)
	}
	if now := time.Now(); !g.guess["pw"].known.has("36.86.1.2", now) || g.guess["acct"].known.has("36.86.1.2", now) {
		t.Error("yang lolos dengan password PC dikenal untuk kunci akun")
	}
}

// Password atau kunci akun yang diganti: yang lolos dengan yang lama dihitung sebagai orang asing lagi, juga bila ia sedang diperiksa
// saat rahasianya berganti.
func TestGuessKnownEndsWithSecret(t *testing.T) {
	l, now := newGuessLog(3, 100), time.Now()
	tries := func(secret string) (n int) {
		for l.allow("mantan", secret, now) && n < 1000 {
			n++
		}
		return n
	}
	wasRight(l, "mantan", "lama", now)
	if n := tries("lama"); n != guessKnown {
		t.Fatalf("yang dikenal mendapat %d percobaan, jatahnya %d", n, guessKnown)
	}
	now = now.Add(2 * time.Hour)
	if n := tries("baru"); n != 3 {
		t.Errorf("sesudah rahasianya diganti, yang dulu dikenal mendapat %d percobaan, orang asing 3", n)
	}
	l.passed("mantan", "lama", now)
	if l.known.has("mantan", now) {
		t.Error("yang lolos dengan rahasia lama dikenal untuk yang baru")
	}
}

// Hub yang menyebut ID sesi yang sama dua kali selagi izin yang pertama masih ditanyakan: hanya satu yang jadi (KAM-17).
func TestSidLog(t *testing.T) {
	var l SidLog
	now := time.Now()
	if !l.Fresh("aaaa", now) || l.Fresh("aaaa", now.Add(time.Minute)) || !l.Fresh("bbbb", now) {
		t.Error("ID yang sama diterima dua kali")
	}
	if !l.Fresh("cccc", now.Add(sidKeep+time.Minute)) || len(l.at) != 1 {
		t.Errorf("catatan yang lama tidak dibersihkan: %v", l.at)
	}
}

// Antrean verifikasi yang dipenuhi 64 alamat tidak menutup PC ini bagi yang tahu password-nya.
func TestGateFullQueueMakesRoom(t *testing.T) {
	g, _ := testGate(AuthConf{ID: testkit.HostIDForTest, Password: "rahasia1"})
	ws := &fakeWS{}
	ask := func(sid, from string) proto.Msg {
		pc := proto.NewPakeClient(testkit.HostIDForTest, "pw", "", "X", proto.PakeW("pw", testkit.HostIDForTest, "apa"), nil)
		g.Connect(ws, proto.Msg{T: "connect", SID: sid, V: 2, Mode: "pw", Pake: hex.EncodeToString(pc.PA), From: from})
		return ws.last()
	}
	if r, _ := gateTry(g, ws, "awal", "pw", "rahasia1", "", "10.0.0.9"); r != "" {
		t.Fatalf("pemilik: %q", r)
	}
	ask("dikenal", "10.0.0.9") // pemilik yang sedang menyambung, sejak sebelum banjirnya
	for i := range maxPakes + 20 {
		if m := ask(fmt.Sprint("banjir-", i), fmt.Sprintf("36.86.%d.1", i)); m.T != "pake" {
			t.Fatalf("permintaan ke-%d: %+v", i, m)
		}
	}
	if len(g.pakes) != maxPakes || g.pakes["dikenal"] == nil || g.pakes["banjir-0"] != nil || g.pakes[fmt.Sprint("banjir-", maxPakes+19)] == nil {
		t.Errorf("antreannya: %d, yang dikenal masih ada %v", len(g.pakes), g.pakes["dikenal"] != nil)
	}
	if r, _ := gateTry(g, ws, "pemilik", "pw", "rahasia1", "", "10.0.0.2"); r != "" {
		t.Errorf("pemilik dari alamat baru tertahan antrean penuh: %q", r)
	}
}

// Dialog izin tidak bisa dimunculkan terus sampai ada yang menekan Izinkan (KAM-34).
func TestAskGate(t *testing.T) {
	a := NewAskGate()
	if !a.Allow("teman") {
		t.Fatal("permintaan pertama ditolak")
	}
	a.Answered("teman", "allow")
	n := 0
	for range 10 {
		if a.Allow("penipu") {
			n++
			a.Answered("penipu", "deny")
		}
	}
	if n != 3 {
		t.Errorf("%d dialog dari satu sumber, batasnya 3", n)
	}
	n = 0
	for i := range 40 {
		if a.Allow(fmt.Sprint("alamat ", i)) {
			n++
		}
	}
	if n != 10-1-3 {
		t.Errorf("%d dialog lagi dari orang asing, harusnya 6", n)
	}
	for range 5 { // yang pernah diizinkan tidak ikut tertahan
		if !a.Allow("teman") {
			t.Fatal("teman yang pernah diizinkan tertahan banjir")
		}
		a.Answered("teman", "view")
	}
}

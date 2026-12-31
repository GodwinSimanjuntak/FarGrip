package privacy

import (
	"errors"
	"fmt"
	"math/rand"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"fargrip/internal/power"
	"fargrip/internal/proto"
	"fargrip/internal/testkit"
)

// fakeScreen = jendela privasi tiruan. Masa tunggu dijalankan tes sendiri lewat timers.
type fakeScreen struct {
	log    []string // "buka", "ganti", "tutup"
	open   bool
	rest   bool // tidak ada lagi sesi di baliknya
	gen    uint64
	spec   OverlaySpec
	err    error
	timers []func()
}

func (f *fakeScreen) Show(sp OverlaySpec) (uint64, bool, error) {
	if f.err != nil {
		f.open = false
		return 0, false, f.err
	}
	f.spec = sp
	if f.open {
		f.log = append(f.log, "ganti")
		return f.gen, true, nil
	}
	f.open = true
	f.gen++
	f.log = append(f.log, "buka")
	return f.gen, true, nil
}

func (f *fakeScreen) Hide() { f.open = false; f.log = append(f.log, "tutup") }

func (f *fakeScreen) Left(on bool) { f.rest = on }

func (f *fakeScreen) Redraw(OverlaySpec) { f.log = append(f.log, "gambar ulang") }

func (f *fakeScreen) saw(t *testing.T, want string) {
	t.Helper()
	if got := strings.Join(f.log, " "); got != want {
		t.Fatalf("jendela: %q, harusnya %q", got, want)
	}
}

func newTestOwners(t *testing.T) (*PrivOwners, *fakeScreen) {
	f := &fakeScreen{}
	p := NewPrivOwners(f)
	p.After = func(d time.Duration, fn func()) {
		if d != 30*time.Second {
			t.Errorf("masa tunggu %v, harusnya 30 detik", d)
		}
		f.timers = append(f.timers, fn)
	}
	return p, f
}

func take(t *testing.T, p *PrivOwners, key, sid string, sp OverlaySpec) {
	t.Helper()
	if _, lost, err := p.Acquire(key, sid, sp); err != nil || lost != nil {
		t.Fatalf("%s: err %v, lost %v", sid, err, lost)
	}
	if !p.Active() || !p.Has(sid) {
		t.Fatalf("%s tidak tercatat sebagai pemilik", sid)
	}
}

var (
	testBlack = OverlaySpec{BG: "#000000", FG: "#FFFFFF"}
	testBlue  = OverlaySpec{BG: "#0A2540", FG: "#8EE0FF", Title: "x"}
)

// Ganti preset tidak menutup jendela, dan beberapa pengontrol berbagi satu jendela sampai yang terakhir selesai.
func TestPrivOwnersShareOneWindow(t *testing.T) {
	p, f := newTestOwners(t)
	take(t, p, testkit.KeyA, "s1", testBlack)
	take(t, p, testkit.KeyA, "s1", testBlue)
	take(t, p, testkit.KeyB, "s2", testBlack)
	if f.spec != testBlack {
		t.Fatalf("isi overlay bukan permintaan terakhir: %+v", f.spec)
	}
	if !p.Off(testkit.KeyA, "s1") {
		t.Fatal("pengontrol lain masih menyalakannya, tapi tidak dikabarkan")
	}
	p.Ended("s1", "client keluar") // sesi yang sudah mematikan privasinya berakhir
	p.Ended("s3", "diputus dari PC ini")
	f.saw(t, "buka ganti ganti")
	if p.Off(testkit.KeyB, "s2") || p.Active() {
		t.Fatal("masih dianggap menyala setelah pemilik terakhir pergi")
	}
	f.saw(t, "buka ganti ganti tutup")
	p.Off(testkit.KeyB, "s2")
	f.saw(t, "buka ganti ganti tutup")
}

// Sambung ulang: layar tetap tertutup, pengontrol yang sama memasangnya lagi, dan berakhirnya sesi lama (sebelum maupun
// sesudahnya) tidak menghapusnya.
func TestPrivOwnersReconnect(t *testing.T) {
	for _, reason := range []string{"client keluar", "koneksi failed", "koneksi closed", "timeout menyambung", proto.ByeOff} { // ByeOff: Windows belum selesai dimatikan
		p, f := newTestOwners(t)
		take(t, p, testkit.KeyA, "s1", testBlack)
		p.Ended("s1", reason)
		p.Ended("s1", reason)
		if !p.Active() || p.Has("s1") || len(p.Sids()) != 0 || len(f.timers) != 1 {
			t.Fatalf("%s: aktif %v, %d penantian", reason, p.Active(), len(f.timers))
		}
		take(t, p, testkit.KeyA, "s2", testBlack)
		f.timers[0]() // masa tunggu sesi lama habis setelah pengontrolnya kembali
		if !p.Has("s2") || !slices.Equal(p.Sids(), []string{"s2"}) {
			t.Fatalf("%s: masa tunggu lama menghapus privasi yang sudah dipasang lagi", reason)
		}
		p.Ended("s2", reason)
		f.timers[0]()
		f.saw(t, "buka ganti") // hanya penantian terbaru yang berlaku
		f.timers[1]()
		f.saw(t, "buka ganti tutup")
	}
	// sesi baru sudah memasangnya sebelum PC ini sadar sesi lama putus
	p, f := newTestOwners(t)
	take(t, p, testkit.KeyA, "s1", testBlack)
	take(t, p, testkit.KeyA, "s2", testBlack)
	p.Ended("s1", "koneksi failed")
	p.Ended("s1", "diputus dari PC ini")
	if len(f.timers) != 0 || !p.Has("s2") {
		t.Fatal("sesi lama masih dianggap pemilik")
	}
	f.saw(t, "buka ganti")
}

// Tidak ada yang kembali dalam 30 detik, atau sesinya memang diakhiri: layar PC ini kembali.
func TestPrivOwnersNothingLeftBehind(t *testing.T) {
	p, f := newTestOwners(t)
	take(t, p, testkit.KeyA, "s1", testBlack)
	p.Ended("s1", "koneksi failed")
	f.saw(t, "buka")
	f.timers[0]()
	f.saw(t, "buka tutup")
	for _, reason := range []string{"diputus dari PC ini", "diputus dari perangkat lain", power.ByeSuspend, "tampered"} {
		p, f := newTestOwners(t)
		take(t, p, testkit.KeyA, "s1", testBlack)
		p.Ended("s1", reason)
		f.saw(t, "buka tutup")
		if p.Active() {
			t.Errorf("%s: masih aktif", reason)
		}
	}
	var none *PrivOwners
	none.Ended("s1", "client keluar") // host tanpa mode privasi
	if none.Active() {
		t.Error("nil dianggap aktif")
	}
}

// Pengontrol yang sedang menyambung ulang tetap terlindungi walau pengontrol lain memilih "Tidak ada". Pemilik dari
// versi lama (tanpa kode) ikut dilepas: ia tidak akan memasangnya lagi, dan bisa jadi dialah yang meminta mati.
func TestPrivOwnersOffKeepsReconnecting(t *testing.T) {
	p, f := newTestOwners(t)
	take(t, p, testkit.KeyA, "s1", testBlack)
	take(t, p, testkit.KeyB, "s2", testBlack)
	p.Ended("s1", "koneksi failed")
	if !p.Off(testkit.KeyB, "s2") {
		t.Fatal("layar pengontrol yang sedang menyambung ulang ikut dibuka")
	}
	f.saw(t, "buka ganti")
	take(t, p, testkit.KeyA, "s3", testBlack)

	p, f = newTestOwners(t)
	old := PrivKey("", "s1")
	take(t, p, old, "s1", testBlack)
	p.Ended("s1", "client keluar")
	if p.Off(PrivKey("", "s2"), "s2") {
		t.Fatal("pengontrol versi lama tidak bisa membuka layar setelah menyambung ulang")
	}
	f.saw(t, "buka tutup")
}

func TestPrivKey(t *testing.T) {
	if PrivKey(testkit.KeyA, "s1") != testkit.KeyA {
		t.Error("kode pengontrol tidak dipakai")
	}
	for _, bad := range []string{"", "abc", "sid:s2", strings.Repeat("A", 32), strings.Repeat("a", 65), testkit.KeyA + "\n"} {
		if got := PrivKey(bad, "s1"); got != "sid:s1" {
			t.Errorf("kode %q menjadi pemilik %q", bad, got)
		}
	}
}

// Gagal tertutup: overlay yang tidak bisa dipasang tidak meninggalkan pemilik, dan pengontrol lain yang layarnya ikut
// hilang dikabari.
func TestPrivOwnersShowError(t *testing.T) {
	p, f := newTestOwners(t)
	f.err = errPrivCapture
	if _, lost, err := p.Acquire(testkit.KeyA, "s1", testBlack); !errors.Is(err, errPrivCapture) || lost != nil || p.Active() || p.Has("s1") {
		t.Fatalf("err %v, lost %v, aktif %v", err, lost, p.Active())
	}
	f.err = nil
	take(t, p, testkit.KeyA, "s1", testBlack)
	take(t, p, testkit.KeyB, "s2", testBlack)
	f.err = errors.New("x")
	if _, lost, err := p.Acquire(testkit.KeyB, "s2", testBlue); err == nil || !slices.Equal(lost, []string{"s1"}) || p.Active() {
		t.Fatalf("err %v, lost %v, aktif %v", err, lost, p.Active())
	}
}

// Semua urutan bersamaan: jendela tidak pernah dibuka / ditutup dua kali, dan tidak ada yang tertinggal di akhir.
func TestPrivOwnersConcurrent(t *testing.T) {
	f := &fakeScreen{}
	p := NewPrivOwners(f)
	p.After = func(_ time.Duration, fn func()) { go fn() }
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := rand.New(rand.NewSource(int64(i)))
			key := PrivKey(fmt.Sprintf("%032x", i), "")
			for n := range 200 {
				sid := fmt.Sprintf("s%d-%d", i, n)
				p.Acquire(key, sid, testBlack)
				switch r.Intn(3) {
				case 0:
					p.Off(key, sid)
				case 1:
					p.Ended(sid, "koneksi failed")
				}
				p.Ended(sid, "diputus dari PC ini")
			}
			p.Off(key, "")
		}()
	}
	wg.Wait()
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.own) != 0 || p.on.Load() || f.open {
		t.Fatalf("tertinggal: %d pemilik, aktif %v, jendela %v", len(p.own), p.on.Load(), f.open)
	}
	open := false
	for i, x := range f.log {
		if (x == "buka") == open || (x == "tutup") != open && x == "tutup" {
			t.Fatalf("langkah %d: %q saat jendela terbuka = %v", i, x, open)
		}
		open = x != "tutup"
	}
}

// Windows yang tidak bisa mengecualikan jendela dari tangkapan: tidak dinyalakan, juga bila panggilannya "berhasil"
// tetapi yang terpasang WDA_MONITOR (Windows 10 sebelum versi 2004).
func TestPrivCaptureFailClosed(t *testing.T) {
	for _, c := range []struct {
		build    uint32
		set      bool
		affinity uint32
		ok       bool
	}{
		{19041, true, 0x11, true}, {19045, true, 0x11, true}, {26100, true, 0x11, true},
		{19041, false, 0, false}, {26100, true, 0x01, false}, {26100, true, 0, false},
		{18363, true, 0x11, false}, {17763, true, 0x01, false}, {0, true, 0x11, false},
	} {
		if err := PrivCaptureErr(c.build, c.set, c.affinity); (err == nil) != c.ok {
			t.Errorf("%+v: %v", c, err)
		}
	}
	if r := PrivacyNo(errPrivCapture, false); r["ok"] != false || r["on"] != false || !strings.Contains(r["err"].(string), "Windows 10 versi 2004") {
		t.Errorf("penolakan ke pengontrol: %v", r)
	}
}

// Tanpa satu pun jalan untuk pintasan darurat, orang di depan PC tidak bisa membuka layarnya: ditolak.
func TestPrivEscapeFailClosed(t *testing.T) {
	if privEscapeErr(true, false) != nil || privEscapeErr(false, true) != nil || privEscapeErr(true, true) != nil {
		t.Error("ditolak padahal pintasan daruratnya ada")
	}
	if privEscapeErr(false, false) == nil {
		t.Error("dinyalakan tanpa pintasan darurat")
	}
	// overlay-nya sendiri tidak menyebut pintasannya: yang menyebutnya Pengaturan PC itu, dan jendela Keamanan pengontrolnya
	html := testkit.GoSource(t, "web/index.html")
	for _, id := range []string{`<input id="setPrivBlock"`, `<div class="modal" id="secModal"`} {
		at := strings.Index(html, id)
		if at < 0 || !strings.Contains(html[max(0, at-900):min(len(html), at+2600)], "Ctrl+Alt+Shift+F12") {
			t.Errorf("pintasan daruratnya tidak disebut di sekitar %s", id)
		}
	}
}

// PC tidur saat mode privasi menyala: dikunci dulu, dan overlay baru dilepas setelah layar kunci tampil.
func TestPrivLockBeforeSleep(t *testing.T) {
	p, f := newTestOwners(t)
	p.LockBeforeSleep(func() error { t.Error("dikunci tanpa mode privasi"); return nil }, func() bool { return true })
	take(t, p, testkit.KeyA, "s1", testBlack)
	polls := 0
	p.LockBeforeSleep(func() error { f.log = append(f.log, "kunci"); return nil }, func() bool {
		if polls++; polls == 3 {
			f.log = append(f.log, "layar kunci")
		}
		return polls >= 3
	})
	for end := time.Now().Add(5 * time.Second); p.Active() && time.Now().Before(end); time.Sleep(time.Millisecond) {
	}
	p.mu.Lock()
	f.saw(t, "buka kunci layar kunci tutup")
	p.mu.Unlock()
	// layar kunci tidak kunjung tampil, atau PC tidak bisa dikunci: tidak menahan tidur, overlay tidak dilepas di sini
	take(t, p, testkit.KeyA, "s1", testBlack)
	start := time.Now()
	p.LockBeforeSleep(func() error { return nil }, func() bool { return false })
	p.LockBeforeSleep(func() error { return errors.New("x") }, func() bool { t.Error("ditunggu padahal gagal"); return true })
	if d := time.Since(start); d > power.SuspendHookWait || !p.Active() {
		t.Errorf("menahan tidur %v (batas %v), aktif %v", d, power.SuspendHookWait, p.Active())
	}
	p.mu.Lock()
	if o := p.own[testkit.KeyA]; o == nil || o.wait != 0 {
		t.Error("pemiliknya sendiri ikut dilepas")
	}
	p.mu.Unlock()
}

// Layar kunci baru tampil setelah semua sesi ditutup: overlay tetap menutup desktop sampai saat itu.
func TestPrivLockLate(t *testing.T) {
	p, f := newTestOwners(t)
	saw := func(want string) {
		t.Helper()
		p.mu.Lock()
		defer p.mu.Unlock()
		f.saw(t, want)
	}
	var shown atomic.Bool
	late := func(sid string) {
		t.Helper()
		shown.Store(false)
		p.LockBeforeSleep(func() error { return nil }, shown.Load)
		p.Ended(sid, power.ByeSuspend)
	}
	appear := func() {
		shown.Store(true)
		for end := time.Now().Add(5 * time.Second); p.Active() && time.Now().Before(end); time.Sleep(time.Millisecond) {
		}
	}
	take(t, p, testkit.KeyA, "s1", testBlack)
	late("s1")
	time.Sleep(50 * time.Millisecond)
	saw("buka")
	appear()
	saw("buka tutup")
	// pengontrol yang sedang ditunggu sambung ulangnya ikut dilepas: yang membuka kunci tidak menemui layar hitam
	take(t, p, testkit.KeyA, "s1", testBlack)
	take(t, p, testkit.KeyB, "s2", testBlack)
	p.Ended("s2", "koneksi failed")
	late("s1")
	appear()
	saw("buka tutup buka ganti tutup")

	// PC tidak bisa dikunci: tidak ada yang ditahan
	take(t, p, testkit.KeyA, "s3", testBlack)
	p.LockBeforeSleep(func() error { return errors.New("x") }, shown.Load)
	p.Ended("s3", power.ByeSuspend)
	saw("buka tutup buka ganti tutup buka tutup")

	// sesi yang dibuka setelah kabar tidur (Modern Standby) tidak ikut kehilangan layar privasinya
	if _, ok := p.lockHold(); ok {
		t.Error("ditahan tanpa layar privasi")
	}
	take(t, p, testkit.KeyA, "s4", testBlack)
	n, _ := p.lockHold()
	p.Ended("s4", power.ByeSuspend)
	take(t, p, testkit.KeyA, "s5", testBlack)
	p.lockSeen()
	p.expire(privLockKey, n)
	if !p.Has("s5") || !p.Active() {
		t.Error("layar privasi sesi baru dibuka oleh layar kunci")
	}
	// layar kunci tidak pernah tampil: penahannya berakhir sendiri
	n, _ = p.lockHold()
	p.Ended("s5", power.ByeSuspend)
	if p.expire(privLockKey, n); p.Active() {
		t.Error("overlay tertinggal setelah batas menunggu layar kunci")
	}
}

var testKeep = OverlaySpec{BG: "#000000", FG: "#FFFFFF", ID: "black", Keep: true}

// "Tetap menyala setelah sesi": layarnya bertahan tanpa batas waktu sesudah sesinya berakhir, apa pun yang memutusnya, kecuali orang di PC ini
// atau akses yang dicabut.
func TestPrivKeepStaysAfterSession(t *testing.T) {
	for _, reason := range []string{"client keluar", "koneksi failed", "koneksi closed", "timeout menyambung", proto.ByeLost, proto.ByeAgain, proto.ByeOff, power.ByeSuspend, "diputus dari perangkat lain"} {
		p, f := newTestOwners(t)
		take(t, p, testkit.KeyA, "s1", testKeep)
		if _, left := p.stays(true); left {
			t.Fatalf("%s: dianggap tertinggal selagi sesinya terbuka", reason)
		}
		p.Ended("s1", reason)
		if sp, left := p.stays(true); !left || sp != testKeep || !p.Active() || p.Has("s1") || len(f.timers) != 0 {
			t.Fatalf("%s: tertinggal %v (%+v), aktif %v, %d penantian", reason, left, sp, p.Active(), len(f.timers))
		}
		f.saw(t, "buka")
		if p.Off(PrivKey("", "s2"), "s2") || p.Active() { // "Tidak ada" dari sesi mana pun, juga pengontrol versi lama
			t.Fatalf("%s: tidak bisa dimatikan sesi berikutnya", reason)
		}
		f.saw(t, "buka tutup")
	}
	for _, reason := range []string{"diputus dari PC ini", "akses akun dicabut", "tampered", proto.ByeQuit} {
		p, f := newTestOwners(t)
		take(t, p, testkit.KeyA, "s1", testKeep)
		p.Ended("s1", reason)
		f.saw(t, "buka tutup")
	}
}

// Sesi berikutnya memegang layar yang tertinggal tanpa membukanya, dan keputusannya yang berlaku sesudah itu.
func TestPrivKeepNextSession(t *testing.T) {
	left := func() (*PrivOwners, *fakeScreen) {
		p, f := newTestOwners(t)
		take(t, p, testkit.KeyA, "s1", testKeep)
		p.Ended("s1", "client keluar")
		return p, f
	}
	// memegangnya, lalu selesai: tetap menyala
	p, f := left()
	take(t, p, testkit.KeyB, "s2", testKeep)
	if _, ok := p.stays(true); ok || len(p.own) != 1 {
		t.Fatalf("pemilik lama tertinggal: %d pemilik", len(p.own))
	}
	p.Ended("s2", "client keluar")
	f.saw(t, "buka ganti")
	if !p.Active() {
		t.Fatal("tidak menyala lagi sesudah sesi kedua")
	}
	// memegangnya tanpa Keep, lalu selesai: terbuka
	p, f = left()
	take(t, p, testkit.KeyB, "s2", testBlack)
	if p.Leave(testkit.KeyB, "s2") || p.Active() {
		t.Fatal("masih menyala padahal sesi terakhir tidak memintanya")
	}
	f.saw(t, "buka ganti tutup")
	// tidak menyentuhnya, lalu selesai: yang ditinggalkan sesi lain tidak ikut dibuka
	p, f = left()
	if !p.Leave(testkit.KeyB, "s2") {
		t.Fatal("dibuka oleh sesi yang tidak menyalakannya")
	}
	p.Ended("s2", "client keluar")
	f.saw(t, "buka")
	// dua pengontrol: yang tidak meminta Keep selesai dulu, lalu yang meminta
	p, f = newTestOwners(t)
	take(t, p, testkit.KeyA, "s1", testKeep)
	take(t, p, testkit.KeyB, "s2", testBlack)
	p.Ended("s1", "client keluar")
	if !p.Leave(testkit.KeyB, "s2") || !p.Active() {
		t.Fatal("permintaan pengontrol yang lebih dulu selesai hilang")
	}
	f.saw(t, "buka ganti")
}

// Selama PC tidur layar yang diminta tetap menyala tidak dibuka, jadi PC-nya juga tidak dikunci. Layar kunci yang tampil belakangan, untuk
// pemilik lain, tidak melepasnya.
func TestPrivKeepSleep(t *testing.T) {
	p, f := newTestOwners(t)
	never := func() error { t.Error("PC dikunci padahal layarnya tetap tertutup"); return nil }
	take(t, p, testkit.KeyA, "s1", testKeep)
	p.LockBeforeSleep(never, func() bool { return true })
	p.Ended("s1", power.ByeSuspend)
	p.LockBeforeSleep(never, func() bool { return true }) // tidur berikutnya, tanpa sesi
	p.lockSeen()
	if !p.Active() {
		t.Fatal("dibuka karena PC tidur")
	}
	f.saw(t, "buka")
}

// Pintasan darurat menutup layar yang tertinggal, dan pengontrol berikutnya bisa mengetahuinya (last).
func TestPrivKeepEmergency(t *testing.T) {
	p, f := newTestOwners(t)
	if p.Stops.last() != 0 {
		t.Fatal("pintasan darurat tercatat sebelum pernah ditekan")
	}
	take(t, p, testkit.KeyA, "s1", testKeep)
	p.Ended("s1", "client keluar")
	at := p.Stops.Mark()
	f.open = false // jendelanya ditutup thread-nya sendiri
	if sids := p.Kill(p.gen); len(sids) != 0 || p.Active() {
		t.Fatalf("dikabari %v, aktif %v", sids, p.Active())
	}
	if _, ok := p.stays(true); ok || p.Stops.last() != at.UnixMilli() {
		t.Fatalf("masih tertinggal %v, pintasan terakhir %d", ok, p.Stops.last())
	}
	if _, _, err := p.Acquire(testkit.KeyB, "s2", testKeep); !IsPrivStop(err) {
		t.Errorf("langsung bisa dinyalakan lagi: %v", err)
	}
}

var testTouch = OverlaySpec{BG: "#000000", FG: "#FFFFFF", Scene: "akuarium", ID: "akuarium", Keep: true, Touch: true}

// settled menunggu sentuhan yang sedang dikerjakan di belakang.
func settled(p *PrivOwners) bool {
	time.Sleep(20 * time.Millisecond)
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.on.Load()
}

// "Tetap menyala sampai disentuh": yang mengetik atau mengklik di PC itu membuka layarnya, tetapi hanya sesudah semua sesinya selesai.
func TestPrivTouchOpens(t *testing.T) {
	p, f := newTestOwners(t)
	touch := func(when string, stays bool) {
		t.Helper()
		if p.Touched(); settled(p) != stays {
			t.Fatalf("%s: masih menyala %v, harusnya %v", when, !stays, stays)
		}
	}
	p.Touched() // belum pernah menyala
	p.Opened("s1")
	take(t, p, testkit.KeyA, "s1", testTouch)
	if f.rest {
		t.Fatal("jendelanya tidak tembus klik selagi sesinya berjalan")
	}
	touch("selama sesinya", true)
	p.Opened("s2") // penonton lain, atau Terminal
	p.Ended("s1", "client keluar")
	if f.rest {
		t.Fatal("jendelanya tidak tembus klik padahal masih ada sesi lain")
	}
	touch("selama sesi lain", true)
	p.Ended("s2", "client keluar")
	if !f.rest {
		t.Fatal("kliknya masih menembus ke desktop sesudah semua sesinya selesai")
	}
	if last := p.Stops.last(); last != 0 {
		t.Fatalf("pintasan darurat tercatat: %d", last)
	}
	touch("sesudah semua sesinya selesai", false)
	f.saw(t, "buka tutup")
	// bukan pintasan darurat, dan bukan "Tidak ada": sesi berikutnya menyalakannya lagi seperti biasa
	info := map[string]any{}
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("AppData", t.TempDir())
	if p.Tell(info); fmt.Sprint(info) != "map[privOff:0 privStop:0]" {
		t.Errorf("kabar untuk sesi berikutnya: %v", info)
	}
	p.Opened("s3")
	take(t, p, testkit.KeyA, "s3", testTouch)

	// sesi berikutnya datang sebelum disentuh: ia dikabari, dan sentuhannya tidak berlaku lagi
	p.Ended("s3", "client keluar")
	p.Opened("s4")
	if p.Tell(info); info["kept"] != "akuarium" || info["keptTouch"] != true || f.rest {
		t.Errorf("sesi berikutnya: %v, tidak tembus klik %v", info, f.rest)
	}
	touch("sesi berikutnya sudah terbuka", true)
	p.Ended("s4", "client keluar") // tidak memegangnya
	touch("sesudah sesi yang tidak memegangnya", false)

	// yang tetap menyala seterusnya tidak dibuka sentuhan
	p, f = newTestOwners(t)
	take(t, p, testkit.KeyA, "s1", testKeep)
	p.Ended("s1", "client keluar")
	if touch("tetap menyala", true); !f.rest {
		t.Error("kliknya menembus ke desktop")
	}
	// begitu juga selama pengontrol yang tidak meminta tetap menyala masih ditunggu
	p, f = newTestOwners(t)
	take(t, p, testkit.KeyA, "s1", testBlack)
	p.Ended("s1", "koneksi failed")
	if touch("menunggu sambung ulang", true); f.rest {
		t.Error("jendelanya berubah selagi pengontrolnya ditunggu")
	}
}

// Sesi yang putus karena jaringan: pengontrolnya mungkin sedang menyambung ulang, jadi sentuhan baru berlaku sesudah masa tunggunya.
func TestPrivTouchWaitsForReconnect(t *testing.T) {
	for _, reason := range []string{"koneksi failed", "timeout menyambung", proto.ByeLost, proto.ByeAgain} {
		p, f := newTestOwners(t)
		take(t, p, testkit.KeyA, "s1", testTouch)
		p.Ended("s1", reason)
		if p.Touched(); !settled(p) || len(f.timers) != 1 {
			t.Fatalf("%s: langsung dibuka, %d penantian", reason, len(f.timers))
		}
		f.timers[0]()
		if p.Touched(); settled(p) {
			t.Fatalf("%s: tidak dibuka sesudah masa tunggunya", reason)
		}
		// kembali sebelum itu: penantian yang lama tidak berlaku lagi
		p, f = newTestOwners(t)
		take(t, p, testkit.KeyA, "s1", testTouch)
		p.Ended("s1", reason)
		take(t, p, testkit.KeyA, "s2", testTouch)
		f.timers[0]()
		if p.Touched(); !settled(p) {
			t.Fatalf("%s: dibuka selagi pengontrolnya sudah kembali", reason)
		}
	}
	// FarGrip yang dimulai ulang: sesinya bisa sedang menyambung ke proses yang baru
	t.Setenv(privEnv, "")
	p, _ := newTestOwners(t)
	take(t, p, testkit.KeyA, "s1", testTouch)
	k, v, _ := strings.Cut(p.HandOver()[0], "=")
	t.Setenv(k, v)
	next, f := newTestOwners(t)
	next.TakeOver()
	if next.Touched(); !settled(next) || !f.rest || len(f.timers) != 1 {
		t.Fatalf("sesudah dimulai ulang: %v, %d penantian", f.rest, len(f.timers))
	}
	f.timers[0]()
	if next.Touched(); settled(next) {
		t.Fatal("tidak dibuka sesudah FarGrip dimulai ulang")
	}
}

// "Kunci setelah sesi" bersama layar yang tetap menyala: overlay-nya tetap tampil, dan PC-nya dikunci tepat sebelum desktopnya bisa terlihat,
// lewat jalan mana pun, sekali saja.
func TestPrivLockWaitsForScreen(t *testing.T) {
	due := func(sp OverlaySpec) (*PrivOwners, *fakeScreen) {
		p, f := newTestOwners(t)
		p.Safe = func() bool { return true }
		p.Lock = func() {
			if !f.open {
				f.log = append(f.log, "terlambat")
			}
			f.log = append(f.log, "kunci")
		}
		take(t, p, testkit.KeyA, "s1", sp)
		if !p.HoldLock() { // Session.Close: sesinya belum tercatat berakhir di sini
			t.Fatal("dikunci padahal layarnya tetap menyala")
		}
		p.Ended("s1", "client keluar")
		return p, f
	}
	for name, c := range map[string]struct {
		sp   OverlaySpec
		do   func(p *PrivOwners)
		want string
	}{
		"disentuh":                     {testTouch, func(p *PrivOwners) { p.Touched(); settled(p) }, "buka kunci tutup"},
		"sesi berikutnya":              {testTouch, func(p *PrivOwners) { p.PayLock(); p.Opened("s2"); p.Off(testkit.KeyB, "s2") }, "buka kunci tutup"},
		"\"Tidak ada\" saja":           {testKeep, func(p *PrivOwners) { p.Off(testkit.KeyB, "s2") }, "buka kunci tutup"},
		"semua dilepas":                {testKeep, func(p *PrivOwners) { p.Clear() }, "buka kunci tutup"},
		"sudah terkunci waktu tidur":   {testTouch, func(p *PrivOwners) { p.WatchLock(func() bool { return true }); p.Touched(); settled(p) }, "buka tutup"},
		"UAC bukan kunci":              {testTouch, func(p *PrivOwners) { p.WatchLock(func() bool { return false }); p.Touched(); settled(p) }, "buka kunci tutup"},
		"disentuh padahal tetap nyala": {testKeep, func(p *PrivOwners) { p.Touched(); settled(p) }, "buka"},
	} {
		p, f := due(c.sp)
		if c.do(p); strings.Join(f.log, " ") != c.want {
			t.Errorf("%s: %v, harusnya %s", name, f.log, c.want)
		}
		if p.PayLock() != strings.HasSuffix(c.want, "buka") {
			t.Errorf("%s: kuncinya masih tertunda, atau hilang", name)
		}
	}
	// diputus orang di PC ini: layarnya tidak bertahan, jadi PC-nya dikunci saat itu
	p, f := newTestOwners(t)
	p.Safe = func() bool { return true }
	p.Lock = func() { f.log = append(f.log, "kunci") }
	take(t, p, testkit.KeyA, "s1", testKeep)
	p.HoldLock()
	p.Ended("s1", "diputus dari PC ini")
	f.saw(t, "buka kunci tutup")
	// tanpa layar yang tetap menyala tidak ada yang ditahan
	take(t, p, testkit.KeyA, "s2", testBlack)
	if p.HoldLock() || (*PrivOwners)(nil).HoldLock() || (*PrivOwners)(nil).PayLock() || p.owed.Load() {
		t.Error("kuncinya ditahan tanpa alasan")
	}
	// dibuka bersamaan dengan sesi yang berakhir: PC-nya selalu terkunci, oleh salah satunya
	for range 300 {
		p, f := newTestOwners(t)
		var n atomic.Int32
		p.Safe = func() bool { return true }
		p.Lock = func() { n.Add(1) }
		take(t, p, testkit.KeyA, "s1", testKeep)
		var wg sync.WaitGroup
		wg.Go(func() { p.Clear() })
		wg.Go(func() {
			if !p.HoldLock() {
				n.Add(1)
			}
		})
		if wg.Wait(); n.Load() != 1 || f.open {
			t.Fatalf("dikunci %d kali", n.Load())
		}
	}
}

// Info awal sesi menyebut layar yang tertinggal, dan kapan ia terakhir dimatikan: dengan "Tidak ada", hanya bila layarnya sungguh terbuka, dan
// dengan pintasan darurat, juga yang ditekan di FarGrip lain di PC ini.
func TestPrivTell(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("AppData", t.TempDir())
	p, _ := newTestOwners(t)
	now := time.UnixMilli(1_767_000_000_000)
	p.Stops.Now = func() time.Time { return now }
	is := func(when, want string) {
		t.Helper()
		info := map[string]any{}
		p.Tell(info)
		if got := fmt.Sprint(info); got != want {
			t.Errorf("%s: %s, harusnya %s", when, got, want)
		}
	}
	is("belum pernah", "map[privOff:0 privStop:0]")
	p.Off(testkit.KeyA, "s0") // tidak ada yang menyala
	is("\"Tidak ada\" tanpa layar privasi", "map[privOff:0 privStop:0]")
	take(t, p, testkit.KeyA, "s1", testKeep)
	is("sesinya masih terbuka", "map[privOff:0 privStop:0]")
	take(t, p, testkit.KeyB, "s2", testKeep)
	p.Off(testkit.KeyB, "s2")
	is("masih dipakai pengontrol lain", "map[privOff:0 privStop:0]")
	p.Ended("s1", "client keluar")
	is("tertinggal", "map[kept:black privOff:0 privStop:0]")
	p.Leave(testkit.KeyB, "s3")
	is("sesi lain selesai", "map[kept:black privOff:0 privStop:0]")
	p.Off(testkit.KeyB, "s3")
	is("dimatikan", "map[privOff:1767000000000 privStop:0]")
	take(t, p, testkit.KeyA, "s4", OverlaySpec{BG: "#000000", FG: "#FFFFFF", Keep: true})
	p.Ended("s4", "client keluar")
	is("tanpa nama preset", "map[kept:? privOff:1767000000000 privStop:0]")
	take(t, p, testkit.KeyA, "s5", OverlaySpec{BG: "#000000", FG: "#FFFFFF", Title: "Rapat", ID: "afk", Keep: true})
	p.Ended("s5", "client keluar")
	is("bertulisan", "map[kept:afk keptText:[Rapat ] privOff:1767000000000 privStop:0]")
	take(t, p, testkit.KeyA, "s6", OverlaySpec{BG: "#000000", FG: "#FFFFFF", Keep: true})
	p.Ended("s6", "client keluar")
	SavePrivStop(now.Add(-time.Minute), now) // di FarGrip lain
	is("pintasan darurat", "map[kept:? privOff:1767000000000 privStop:1766999940000]")
	(*PrivOwners)(nil).Tell(nil) // host tanpa mode privasi
}

// FarGrip yang dimulai ulang (update) menyalakan lagi layar yang harus tetap menyala; yang lain tidak ikut.
func TestPrivKeepHandOver(t *testing.T) {
	give := func(p *PrivOwners) {
		t.Setenv(privEnv, "")
		for _, kv := range p.HandOver() {
			k, v, _ := strings.Cut(kv, "=")
			t.Setenv(k, v)
		}
	}
	spec := OverlaySpec{BG: "#0A2540", FG: "#8EE0FF", Title: "Layar \"privasi\"", Sub: "baris satu\nbaris dua = 2", Mono: true, Scene: "aurora", Still: true, Dark: true, ID: "privacy", Keep: true, EN: true}
	for _, open := range []bool{true, false} { // sesinya masih terbuka, atau sudah berakhir
		p, _ := newTestOwners(t)
		take(t, p, testkit.KeyA, "s1", spec)
		if !open {
			p.Ended("s1", "client keluar")
		}
		give(p)
		next, f := newTestOwners(t)
		dark := next.TakeOver()
		if sp, ok := next.stays(true); !ok || !dark || sp != spec || f.spec != spec || !next.Active() {
			t.Fatalf("sesi terbuka %v: tertinggal %v, isinya %+v", open, ok, sp)
		}
		if v, there := os.LookupEnv(privEnv); there {
			t.Errorf("serahannya ikut ke proses lain: %q", v)
		}
		take(t, next, testkit.KeyA, "s2", spec) // pengontrolnya menyambung ulang
		if next.Off(testkit.KeyA, "s2") || next.Active() {
			t.Error("tidak bisa dimatikan sesudah dimulai ulang")
		}
		f.saw(t, "buka ganti tutup")
	}
	p, _ := newTestOwners(t)
	take(t, p, testkit.KeyA, "s1", testBlack)
	if env := p.HandOver(); env != nil {
		t.Errorf("layar privasi biasa ikut diserahkan: %q", env)
	}
	for _, bad := range []string{"", "x", `{"bg":1}`} {
		t.Setenv(privEnv, bad)
		next, f := newTestOwners(t)
		if next.TakeOver(); next.Active() || f.open {
			t.Errorf("serahan %q menyalakan layar privasi", bad)
		}
	}
	t.Setenv(privEnv, `{"bg":"#000000","fg":"#FFFFFF","keep":true}`)
	next, f := newTestOwners(t)
	f.err = errPrivCapture
	if next.TakeOver(); next.Active() {
		t.Error("dianggap menyala padahal jendelanya tidak bisa dibuat")
	}
}

// Penjaga: yang bergantung pada Windows. Serahannya dipasang sesudah pintasan daruratnya bisa dikabarkan dan sebelum perekamnya disiapkan, dan
// diberikan ke proses berikutnya; pengontrol dikabari tentang layar yang tertinggal, dan mengakhiri sesi bukan "Tidak ada".
func TestPrivKeepWiring(t *testing.T) {
	src := testkit.GoSource(t, "host_windows.go")
	at := -1
	for _, want := range []string{
		"\th.Priv.Lock, h.Priv.Safe = lockPC, privacy.InputHeld\n", "\tprivacy.OnOverlayKilled = h.privacyKilled\n", "\tprivacy.OnOverlayTouched = h.Priv.Touched\n",
		"\t\tif dark := h.Priv.TakeOver(); !dark {\n", "\th.initMedia()\n",
		"\ts.H.Priv.Tell(info)\n\ts.send(info)\n", "\t\tif m.End && !m.On {\n\t\t\ts.leavePrivacy(privacy.PrivKey(m.Owner, s.Sid))\n\t\t\treturn\n",
	} {
		i := strings.Index(src, want)
		if i <= at || strings.Count(src, want) != 1 {
			t.Errorf("host_windows.go: %q tidak ada tepat sekali, atau urutannya salah", strings.TrimSpace(want))
		}
		at = i
	}
	if !strings.Contains(testkit.GoSource(t, "app_windows.go"), "\t\trelaunch(r.Host.Priv.HandOver()...)\n") {
		t.Error("app_windows.go: layar yang harus tetap menyala tidak diserahkan saat dimulai ulang")
	}
	// kunci yang ditunda: sebelum sesi berikutnya terdaftar, sebelum pintasan darurat membuka layarnya, dan sebelum prosesnya berhenti
	for file, want := range map[string]string{
		"account_windows.go": "\t\th.Mu.Unlock()\n\t})\n\th.Priv.PayLock() ", // sesudah opened, yang bisa menundanya
		"host_windows.go":    "\tif h.Priv.HoldLock() {\n",
		"secure_windows.go":  "\t\th.Priv.WatchLock(func() bool { return now && config.SessionLocked(agentpkg.OwnSession()) })\n",
	} {
		if strings.Count(testkit.GoSource(t, file), want) != 1 {
			t.Errorf("%s: %q tidak ada tepat sekali", file, strings.TrimSpace(want))
		}
	}
	for _, f := range []string{"func (h *Host) lockFirst() {", "func (h *Host) finishEnds() {"} {
		_, body, _ := strings.Cut(src, f)
		if body, _, _ = strings.Cut(body, "\n}\n"); !strings.Contains(body, "h.Priv.PayLock()") {
			t.Errorf("%s tidak mengerjakan kunci yang ditunda", f)
		}
	}
}

package main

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
)

// fakeScreen = jendela privasi tiruan. Masa tunggu dijalankan tes sendiri lewat timers.
type fakeScreen struct {
	log    []string // "buka", "ganti", "tutup"
	open   bool
	rest   bool // tidak ada lagi sesi di baliknya
	gen    uint64
	spec   overlaySpec
	err    error
	timers []func()
}

func (f *fakeScreen) show(sp overlaySpec) (uint64, bool, error) {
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

func (f *fakeScreen) hide() { f.open = false; f.log = append(f.log, "tutup") }

func (f *fakeScreen) left(on bool) { f.rest = on }

func (f *fakeScreen) saw(t *testing.T, want string) {
	t.Helper()
	if got := strings.Join(f.log, " "); got != want {
		t.Fatalf("jendela: %q, harusnya %q", got, want)
	}
}

func newTestOwners(t *testing.T) (*privOwners, *fakeScreen) {
	f := &fakeScreen{}
	p := newPrivOwners(f)
	p.after = func(d time.Duration, fn func()) {
		if d != 30*time.Second {
			t.Errorf("masa tunggu %v, harusnya 30 detik", d)
		}
		f.timers = append(f.timers, fn)
	}
	return p, f
}

func take(t *testing.T, p *privOwners, key, sid string, sp overlaySpec) {
	t.Helper()
	if _, lost, err := p.acquire(key, sid, sp); err != nil || lost != nil {
		t.Fatalf("%s: err %v, lost %v", sid, err, lost)
	}
	if !p.active() || !p.has(sid) {
		t.Fatalf("%s tidak tercatat sebagai pemilik", sid)
	}
}

var (
	testBlack = overlaySpec{BG: "#000000", FG: "#FFFFFF"}
	testBlue  = overlaySpec{BG: "#0A2540", FG: "#8EE0FF", Title: "x"}
	keyA      = strings.Repeat("a", 32)
	keyB      = strings.Repeat("b", 32)
)

// Ganti preset tidak menutup jendela, dan beberapa pengontrol berbagi satu jendela sampai yang terakhir selesai.
func TestPrivOwnersShareOneWindow(t *testing.T) {
	p, f := newTestOwners(t)
	take(t, p, keyA, "s1", testBlack)
	take(t, p, keyA, "s1", testBlue)
	take(t, p, keyB, "s2", testBlack)
	if f.spec != testBlack {
		t.Fatalf("isi overlay bukan permintaan terakhir: %+v", f.spec)
	}
	if !p.off(keyA, "s1") {
		t.Fatal("pengontrol lain masih menyalakannya, tapi tidak dikabarkan")
	}
	p.ended("s1", "client keluar") // sesi yang sudah mematikan privasinya berakhir
	p.ended("s3", "diputus dari PC ini")
	f.saw(t, "buka ganti ganti")
	if p.off(keyB, "s2") || p.active() {
		t.Fatal("masih dianggap menyala setelah pemilik terakhir pergi")
	}
	f.saw(t, "buka ganti ganti tutup")
	p.off(keyB, "s2")
	f.saw(t, "buka ganti ganti tutup")
}

// Sambung ulang: layar tetap tertutup, pengontrol yang sama memasangnya lagi, dan berakhirnya sesi lama (sebelum maupun
// sesudahnya) tidak menghapusnya.
func TestPrivOwnersReconnect(t *testing.T) {
	for _, reason := range []string{"client keluar", "koneksi failed", "koneksi closed", "timeout menyambung", byeOff} { // byeOff: Windows belum selesai dimatikan
		p, f := newTestOwners(t)
		take(t, p, keyA, "s1", testBlack)
		p.ended("s1", reason)
		p.ended("s1", reason)
		if !p.active() || p.has("s1") || len(p.sids()) != 0 || len(f.timers) != 1 {
			t.Fatalf("%s: aktif %v, %d penantian", reason, p.active(), len(f.timers))
		}
		take(t, p, keyA, "s2", testBlack)
		f.timers[0]() // masa tunggu sesi lama habis setelah pengontrolnya kembali
		if !p.has("s2") || !slices.Equal(p.sids(), []string{"s2"}) {
			t.Fatalf("%s: masa tunggu lama menghapus privasi yang sudah dipasang lagi", reason)
		}
		p.ended("s2", reason)
		f.timers[0]()
		f.saw(t, "buka ganti") // hanya penantian terbaru yang berlaku
		f.timers[1]()
		f.saw(t, "buka ganti tutup")
	}
	// sesi baru sudah memasangnya sebelum PC ini sadar sesi lama putus
	p, f := newTestOwners(t)
	take(t, p, keyA, "s1", testBlack)
	take(t, p, keyA, "s2", testBlack)
	p.ended("s1", "koneksi failed")
	p.ended("s1", "diputus dari PC ini")
	if len(f.timers) != 0 || !p.has("s2") {
		t.Fatal("sesi lama masih dianggap pemilik")
	}
	f.saw(t, "buka ganti")
}

// Tidak ada yang kembali dalam 30 detik, atau sesinya memang diakhiri: layar PC ini kembali.
func TestPrivOwnersNothingLeftBehind(t *testing.T) {
	p, f := newTestOwners(t)
	take(t, p, keyA, "s1", testBlack)
	p.ended("s1", "koneksi failed")
	f.saw(t, "buka")
	f.timers[0]()
	f.saw(t, "buka tutup")
	for _, reason := range []string{"diputus dari PC ini", "diputus dari perangkat lain", byeSuspend, "tampered"} {
		p, f := newTestOwners(t)
		take(t, p, keyA, "s1", testBlack)
		p.ended("s1", reason)
		f.saw(t, "buka tutup")
		if p.active() {
			t.Errorf("%s: masih aktif", reason)
		}
	}
	var none *privOwners
	none.ended("s1", "client keluar") // host tanpa mode privasi
	if none.active() {
		t.Error("nil dianggap aktif")
	}
}

// Pengontrol yang sedang menyambung ulang tetap terlindungi walau pengontrol lain memilih "Tidak ada". Pemilik dari
// versi lama (tanpa kode) ikut dilepas: ia tidak akan memasangnya lagi, dan bisa jadi dialah yang meminta mati.
func TestPrivOwnersOffKeepsReconnecting(t *testing.T) {
	p, f := newTestOwners(t)
	take(t, p, keyA, "s1", testBlack)
	take(t, p, keyB, "s2", testBlack)
	p.ended("s1", "koneksi failed")
	if !p.off(keyB, "s2") {
		t.Fatal("layar pengontrol yang sedang menyambung ulang ikut dibuka")
	}
	f.saw(t, "buka ganti")
	take(t, p, keyA, "s3", testBlack)

	p, f = newTestOwners(t)
	old := privKey("", "s1")
	take(t, p, old, "s1", testBlack)
	p.ended("s1", "client keluar")
	if p.off(privKey("", "s2"), "s2") {
		t.Fatal("pengontrol versi lama tidak bisa membuka layar setelah menyambung ulang")
	}
	f.saw(t, "buka tutup")
}

func TestPrivKey(t *testing.T) {
	if privKey(keyA, "s1") != keyA {
		t.Error("kode pengontrol tidak dipakai")
	}
	for _, bad := range []string{"", "abc", "sid:s2", strings.Repeat("A", 32), strings.Repeat("a", 65), keyA + "\n"} {
		if got := privKey(bad, "s1"); got != "sid:s1" {
			t.Errorf("kode %q menjadi pemilik %q", bad, got)
		}
	}
}

// Gagal tertutup: overlay yang tidak bisa dipasang tidak meninggalkan pemilik, dan pengontrol lain yang layarnya ikut
// hilang dikabari.
func TestPrivOwnersShowError(t *testing.T) {
	p, f := newTestOwners(t)
	f.err = errPrivCapture
	if _, lost, err := p.acquire(keyA, "s1", testBlack); !errors.Is(err, errPrivCapture) || lost != nil || p.active() || p.has("s1") {
		t.Fatalf("err %v, lost %v, aktif %v", err, lost, p.active())
	}
	f.err = nil
	take(t, p, keyA, "s1", testBlack)
	take(t, p, keyB, "s2", testBlack)
	f.err = errors.New("x")
	if _, lost, err := p.acquire(keyB, "s2", testBlue); err == nil || !slices.Equal(lost, []string{"s1"}) || p.active() {
		t.Fatalf("err %v, lost %v, aktif %v", err, lost, p.active())
	}
}

// Semua urutan bersamaan: jendela tidak pernah dibuka / ditutup dua kali, dan tidak ada yang tertinggal di akhir.
func TestPrivOwnersConcurrent(t *testing.T) {
	f := &fakeScreen{}
	p := newPrivOwners(f)
	p.after = func(_ time.Duration, fn func()) { go fn() }
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := rand.New(rand.NewSource(int64(i)))
			key := privKey(fmt.Sprintf("%032x", i), "")
			for n := range 200 {
				sid := fmt.Sprintf("s%d-%d", i, n)
				p.acquire(key, sid, testBlack)
				switch r.Intn(3) {
				case 0:
					p.off(key, sid)
				case 1:
					p.ended(sid, "koneksi failed")
				}
				p.ended(sid, "diputus dari PC ini")
			}
			p.off(key, "")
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
		if err := privCaptureErr(c.build, c.set, c.affinity); (err == nil) != c.ok {
			t.Errorf("%+v: %v", c, err)
		}
	}
	if r := privacyNo(errPrivCapture, false); r["ok"] != false || r["on"] != false || !strings.Contains(r["err"].(string), "Windows 10 versi 2004") {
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
	// overlay-nya sendiri tidak menyebut pintasannya: yang menyebutnya Pengaturan PC itu, dan dialog serta menu pengontrolnya
	html := goSource(t, "web/index.html")
	for _, id := range []string{`<input id="setPrivBlock"`, `<div class="modal" id="privModal"`, `<button id="bPrivBlack"`} {
		at := strings.Index(html, id)
		if at < 0 || !strings.Contains(html[max(0, at-900):min(len(html), at+2600)], "Ctrl+Alt+Shift+F12") {
			t.Errorf("pintasan daruratnya tidak disebut di sekitar %s", id)
		}
	}
}

// PC tidur saat mode privasi menyala: dikunci dulu, dan overlay baru dilepas setelah layar kunci tampil.
func TestPrivLockBeforeSleep(t *testing.T) {
	p, f := newTestOwners(t)
	p.lockBeforeSleep(func() error { t.Error("dikunci tanpa mode privasi"); return nil }, func() bool { return true })
	take(t, p, keyA, "s1", testBlack)
	polls := 0
	p.lockBeforeSleep(func() error { f.log = append(f.log, "kunci"); return nil }, func() bool {
		if polls++; polls == 3 {
			f.log = append(f.log, "layar kunci")
		}
		return polls >= 3
	})
	for end := time.Now().Add(5 * time.Second); p.active() && time.Now().Before(end); time.Sleep(time.Millisecond) {
	}
	p.mu.Lock()
	f.saw(t, "buka kunci layar kunci tutup")
	p.mu.Unlock()
	// layar kunci tidak kunjung tampil, atau PC tidak bisa dikunci: tidak menahan tidur, overlay tidak dilepas di sini
	take(t, p, keyA, "s1", testBlack)
	start := time.Now()
	p.lockBeforeSleep(func() error { return nil }, func() bool { return false })
	p.lockBeforeSleep(func() error { return errors.New("x") }, func() bool { t.Error("ditunggu padahal gagal"); return true })
	if d := time.Since(start); d > suspendHookWait || !p.active() {
		t.Errorf("menahan tidur %v (batas %v), aktif %v", d, suspendHookWait, p.active())
	}
	p.mu.Lock()
	if o := p.own[keyA]; o == nil || o.wait != 0 {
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
		p.lockBeforeSleep(func() error { return nil }, shown.Load)
		p.ended(sid, byeSuspend)
	}
	appear := func() {
		shown.Store(true)
		for end := time.Now().Add(5 * time.Second); p.active() && time.Now().Before(end); time.Sleep(time.Millisecond) {
		}
	}
	take(t, p, keyA, "s1", testBlack)
	late("s1")
	time.Sleep(50 * time.Millisecond)
	saw("buka")
	appear()
	saw("buka tutup")
	// pengontrol yang sedang ditunggu sambung ulangnya ikut dilepas: yang membuka kunci tidak menemui layar hitam
	take(t, p, keyA, "s1", testBlack)
	take(t, p, keyB, "s2", testBlack)
	p.ended("s2", "koneksi failed")
	late("s1")
	appear()
	saw("buka tutup buka ganti tutup")

	// PC tidak bisa dikunci: tidak ada yang ditahan
	take(t, p, keyA, "s3", testBlack)
	p.lockBeforeSleep(func() error { return errors.New("x") }, shown.Load)
	p.ended("s3", byeSuspend)
	saw("buka tutup buka ganti tutup buka tutup")

	// sesi yang dibuka setelah kabar tidur (Modern Standby) tidak ikut kehilangan layar privasinya
	if _, ok := p.lockHold(); ok {
		t.Error("ditahan tanpa layar privasi")
	}
	take(t, p, keyA, "s4", testBlack)
	n, _ := p.lockHold()
	p.ended("s4", byeSuspend)
	take(t, p, keyA, "s5", testBlack)
	p.lockSeen()
	p.expire(privLockKey, n)
	if !p.has("s5") || !p.active() {
		t.Error("layar privasi sesi baru dibuka oleh layar kunci")
	}
	// layar kunci tidak pernah tampil: penahannya berakhir sendiri
	n, _ = p.lockHold()
	p.ended("s5", byeSuspend)
	if p.expire(privLockKey, n); p.active() {
		t.Error("overlay tertinggal setelah batas menunggu layar kunci")
	}
}

var testKeep = overlaySpec{BG: "#000000", FG: "#FFFFFF", ID: "black", Keep: true}

// "Tetap menyala setelah sesi": layarnya bertahan tanpa batas waktu sesudah sesinya berakhir, apa pun yang memutusnya, kecuali orang di PC ini
// atau akses yang dicabut.
func TestPrivKeepStaysAfterSession(t *testing.T) {
	for _, reason := range []string{"client keluar", "koneksi failed", "koneksi closed", "timeout menyambung", byeLost, byeAgain, byeOff, byeSuspend, "diputus dari perangkat lain"} {
		p, f := newTestOwners(t)
		take(t, p, keyA, "s1", testKeep)
		if _, left := p.stays(true); left {
			t.Fatalf("%s: dianggap tertinggal selagi sesinya terbuka", reason)
		}
		p.ended("s1", reason)
		if sp, left := p.stays(true); !left || sp != testKeep || !p.active() || p.has("s1") || len(f.timers) != 0 {
			t.Fatalf("%s: tertinggal %v (%+v), aktif %v, %d penantian", reason, left, sp, p.active(), len(f.timers))
		}
		f.saw(t, "buka")
		if p.off(privKey("", "s2"), "s2") || p.active() { // "Tidak ada" dari sesi mana pun, juga pengontrol versi lama
			t.Fatalf("%s: tidak bisa dimatikan sesi berikutnya", reason)
		}
		f.saw(t, "buka tutup")
	}
	for _, reason := range []string{"diputus dari PC ini", "akses akun dicabut", "tampered", byeQuit} {
		p, f := newTestOwners(t)
		take(t, p, keyA, "s1", testKeep)
		p.ended("s1", reason)
		f.saw(t, "buka tutup")
	}
}

// Sesi berikutnya memegang layar yang tertinggal tanpa membukanya, dan keputusannya yang berlaku sesudah itu.
func TestPrivKeepNextSession(t *testing.T) {
	left := func() (*privOwners, *fakeScreen) {
		p, f := newTestOwners(t)
		take(t, p, keyA, "s1", testKeep)
		p.ended("s1", "client keluar")
		return p, f
	}
	// memegangnya, lalu selesai: tetap menyala
	p, f := left()
	take(t, p, keyB, "s2", testKeep)
	if _, ok := p.stays(true); ok || len(p.own) != 1 {
		t.Fatalf("pemilik lama tertinggal: %d pemilik", len(p.own))
	}
	p.ended("s2", "client keluar")
	f.saw(t, "buka ganti")
	if !p.active() {
		t.Fatal("tidak menyala lagi sesudah sesi kedua")
	}
	// memegangnya tanpa Keep, lalu selesai: terbuka
	p, f = left()
	take(t, p, keyB, "s2", testBlack)
	if p.leave(keyB, "s2") || p.active() {
		t.Fatal("masih menyala padahal sesi terakhir tidak memintanya")
	}
	f.saw(t, "buka ganti tutup")
	// tidak menyentuhnya, lalu selesai: yang ditinggalkan sesi lain tidak ikut dibuka
	p, f = left()
	if !p.leave(keyB, "s2") {
		t.Fatal("dibuka oleh sesi yang tidak menyalakannya")
	}
	p.ended("s2", "client keluar")
	f.saw(t, "buka")
	// dua pengontrol: yang tidak meminta Keep selesai dulu, lalu yang meminta
	p, f = newTestOwners(t)
	take(t, p, keyA, "s1", testKeep)
	take(t, p, keyB, "s2", testBlack)
	p.ended("s1", "client keluar")
	if !p.leave(keyB, "s2") || !p.active() {
		t.Fatal("permintaan pengontrol yang lebih dulu selesai hilang")
	}
	f.saw(t, "buka ganti")
}

// Selama PC tidur layar yang diminta tetap menyala tidak dibuka, jadi PC-nya juga tidak dikunci. Layar kunci yang tampil belakangan, untuk
// pemilik lain, tidak melepasnya.
func TestPrivKeepSleep(t *testing.T) {
	p, f := newTestOwners(t)
	never := func() error { t.Error("PC dikunci padahal layarnya tetap tertutup"); return nil }
	take(t, p, keyA, "s1", testKeep)
	p.lockBeforeSleep(never, func() bool { return true })
	p.ended("s1", byeSuspend)
	p.lockBeforeSleep(never, func() bool { return true }) // tidur berikutnya, tanpa sesi
	p.lockSeen()
	if !p.active() {
		t.Fatal("dibuka karena PC tidur")
	}
	f.saw(t, "buka")
}

// Pintasan darurat menutup layar yang tertinggal, dan pengontrol berikutnya bisa mengetahuinya (last).
func TestPrivKeepEmergency(t *testing.T) {
	p, f := newTestOwners(t)
	if p.stops.last() != 0 {
		t.Fatal("pintasan darurat tercatat sebelum pernah ditekan")
	}
	take(t, p, keyA, "s1", testKeep)
	p.ended("s1", "client keluar")
	at := p.stops.mark()
	f.open = false // jendelanya ditutup thread-nya sendiri
	if sids := p.kill(p.gen); len(sids) != 0 || p.active() {
		t.Fatalf("dikabari %v, aktif %v", sids, p.active())
	}
	if _, ok := p.stays(true); ok || p.stops.last() != at.UnixMilli() {
		t.Fatalf("masih tertinggal %v, pintasan terakhir %d", ok, p.stops.last())
	}
	if _, _, err := p.acquire(keyB, "s2", testKeep); !isPrivStop(err) {
		t.Errorf("langsung bisa dinyalakan lagi: %v", err)
	}
}

var testTouch = overlaySpec{BG: "#000000", FG: "#FFFFFF", Scene: "akuarium", ID: "akuarium", Keep: true, Touch: true}

// settled menunggu sentuhan yang sedang dikerjakan di belakang.
func settled(p *privOwners) bool {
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
		if p.touched(); settled(p) != stays {
			t.Fatalf("%s: masih menyala %v, harusnya %v", when, !stays, stays)
		}
	}
	p.touched() // belum pernah menyala
	p.opened("s1")
	take(t, p, keyA, "s1", testTouch)
	if f.rest {
		t.Fatal("jendelanya tidak tembus klik selagi sesinya berjalan")
	}
	touch("selama sesinya", true)
	p.opened("s2") // penonton lain, atau Terminal
	p.ended("s1", "client keluar")
	if f.rest {
		t.Fatal("jendelanya tidak tembus klik padahal masih ada sesi lain")
	}
	touch("selama sesi lain", true)
	p.ended("s2", "client keluar")
	if !f.rest {
		t.Fatal("kliknya masih menembus ke desktop sesudah semua sesinya selesai")
	}
	if last := p.stops.last(); last != 0 {
		t.Fatalf("pintasan darurat tercatat: %d", last)
	}
	touch("sesudah semua sesinya selesai", false)
	f.saw(t, "buka tutup")
	// bukan pintasan darurat, dan bukan "Tidak ada": sesi berikutnya menyalakannya lagi seperti biasa
	info := map[string]any{}
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("AppData", t.TempDir())
	if p.tell(info); fmt.Sprint(info) != "map[privOff:0 privStop:0]" {
		t.Errorf("kabar untuk sesi berikutnya: %v", info)
	}
	p.opened("s3")
	take(t, p, keyA, "s3", testTouch)

	// sesi berikutnya datang sebelum disentuh: ia dikabari, dan sentuhannya tidak berlaku lagi
	p.ended("s3", "client keluar")
	p.opened("s4")
	if p.tell(info); info["kept"] != "akuarium" || info["keptTouch"] != true || f.rest {
		t.Errorf("sesi berikutnya: %v, tidak tembus klik %v", info, f.rest)
	}
	touch("sesi berikutnya sudah terbuka", true)
	p.ended("s4", "client keluar") // tidak memegangnya
	touch("sesudah sesi yang tidak memegangnya", false)

	// yang tetap menyala seterusnya tidak dibuka sentuhan
	p, f = newTestOwners(t)
	take(t, p, keyA, "s1", testKeep)
	p.ended("s1", "client keluar")
	if touch("tetap menyala", true); !f.rest {
		t.Error("kliknya menembus ke desktop")
	}
	// begitu juga selama pengontrol yang tidak meminta tetap menyala masih ditunggu
	p, f = newTestOwners(t)
	take(t, p, keyA, "s1", testBlack)
	p.ended("s1", "koneksi failed")
	if touch("menunggu sambung ulang", true); f.rest {
		t.Error("jendelanya berubah selagi pengontrolnya ditunggu")
	}
}

// Sesi yang putus karena jaringan: pengontrolnya mungkin sedang menyambung ulang, jadi sentuhan baru berlaku sesudah masa tunggunya.
func TestPrivTouchWaitsForReconnect(t *testing.T) {
	for _, reason := range []string{"koneksi failed", "timeout menyambung", byeLost, byeAgain} {
		p, f := newTestOwners(t)
		take(t, p, keyA, "s1", testTouch)
		p.ended("s1", reason)
		if p.touched(); !settled(p) || len(f.timers) != 1 {
			t.Fatalf("%s: langsung dibuka, %d penantian", reason, len(f.timers))
		}
		f.timers[0]()
		if p.touched(); settled(p) {
			t.Fatalf("%s: tidak dibuka sesudah masa tunggunya", reason)
		}
		// kembali sebelum itu: penantian yang lama tidak berlaku lagi
		p, f = newTestOwners(t)
		take(t, p, keyA, "s1", testTouch)
		p.ended("s1", reason)
		take(t, p, keyA, "s2", testTouch)
		f.timers[0]()
		if p.touched(); !settled(p) {
			t.Fatalf("%s: dibuka selagi pengontrolnya sudah kembali", reason)
		}
	}
	// FarGrip yang dimulai ulang: sesinya bisa sedang menyambung ke proses yang baru
	t.Setenv(privEnv, "")
	p, _ := newTestOwners(t)
	take(t, p, keyA, "s1", testTouch)
	k, v, _ := strings.Cut(p.handOver()[0], "=")
	t.Setenv(k, v)
	next, f := newTestOwners(t)
	next.takeOver()
	if next.touched(); !settled(next) || !f.rest || len(f.timers) != 1 {
		t.Fatalf("sesudah dimulai ulang: %v, %d penantian", f.rest, len(f.timers))
	}
	f.timers[0]()
	if next.touched(); settled(next) {
		t.Fatal("tidak dibuka sesudah FarGrip dimulai ulang")
	}
}

// "Kunci setelah sesi" bersama layar yang tetap menyala: overlay-nya tetap tampil, dan PC-nya dikunci tepat sebelum desktopnya bisa terlihat,
// lewat jalan mana pun, sekali saja.
func TestPrivLockWaitsForScreen(t *testing.T) {
	due := func(sp overlaySpec) (*privOwners, *fakeScreen) {
		p, f := newTestOwners(t)
		p.safe = func() bool { return true }
		p.lock = func() {
			if !f.open {
				f.log = append(f.log, "terlambat")
			}
			f.log = append(f.log, "kunci")
		}
		take(t, p, keyA, "s1", sp)
		if !p.holdLock() { // Session.Close: sesinya belum tercatat berakhir di sini
			t.Fatal("dikunci padahal layarnya tetap menyala")
		}
		p.ended("s1", "client keluar")
		return p, f
	}
	for name, c := range map[string]struct {
		sp   overlaySpec
		do   func(p *privOwners)
		want string
	}{
		"disentuh":                     {testTouch, func(p *privOwners) { p.touched(); settled(p) }, "buka kunci tutup"},
		"sesi berikutnya":              {testTouch, func(p *privOwners) { p.payLock(); p.opened("s2"); p.off(keyB, "s2") }, "buka kunci tutup"},
		"\"Tidak ada\" saja":           {testKeep, func(p *privOwners) { p.off(keyB, "s2") }, "buka kunci tutup"},
		"semua dilepas":                {testKeep, func(p *privOwners) { p.clear() }, "buka kunci tutup"},
		"sudah terkunci waktu tidur":   {testTouch, func(p *privOwners) { p.watchLock(func() bool { return true }); p.touched(); settled(p) }, "buka tutup"},
		"UAC bukan kunci":              {testTouch, func(p *privOwners) { p.watchLock(func() bool { return false }); p.touched(); settled(p) }, "buka kunci tutup"},
		"disentuh padahal tetap nyala": {testKeep, func(p *privOwners) { p.touched(); settled(p) }, "buka"},
	} {
		p, f := due(c.sp)
		if c.do(p); strings.Join(f.log, " ") != c.want {
			t.Errorf("%s: %v, harusnya %s", name, f.log, c.want)
		}
		if p.payLock() != strings.HasSuffix(c.want, "buka") {
			t.Errorf("%s: kuncinya masih tertunda, atau hilang", name)
		}
	}
	// diputus orang di PC ini: layarnya tidak bertahan, jadi PC-nya dikunci saat itu
	p, f := newTestOwners(t)
	p.safe = func() bool { return true }
	p.lock = func() { f.log = append(f.log, "kunci") }
	take(t, p, keyA, "s1", testKeep)
	p.holdLock()
	p.ended("s1", "diputus dari PC ini")
	f.saw(t, "buka kunci tutup")
	// tanpa layar yang tetap menyala tidak ada yang ditahan
	take(t, p, keyA, "s2", testBlack)
	if p.holdLock() || (*privOwners)(nil).holdLock() || (*privOwners)(nil).payLock() || p.owed.Load() {
		t.Error("kuncinya ditahan tanpa alasan")
	}
	// dibuka bersamaan dengan sesi yang berakhir: PC-nya selalu terkunci, oleh salah satunya
	for range 300 {
		p, f := newTestOwners(t)
		var n atomic.Int32
		p.safe = func() bool { return true }
		p.lock = func() { n.Add(1) }
		take(t, p, keyA, "s1", testKeep)
		var wg sync.WaitGroup
		wg.Go(func() { p.clear() })
		wg.Go(func() {
			if !p.holdLock() {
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
	p.stops.now = func() time.Time { return now }
	is := func(when, want string) {
		t.Helper()
		info := map[string]any{}
		p.tell(info)
		if got := fmt.Sprint(info); got != want {
			t.Errorf("%s: %s, harusnya %s", when, got, want)
		}
	}
	is("belum pernah", "map[privOff:0 privStop:0]")
	p.off(keyA, "s0") // tidak ada yang menyala
	is("\"Tidak ada\" tanpa layar privasi", "map[privOff:0 privStop:0]")
	take(t, p, keyA, "s1", testKeep)
	is("sesinya masih terbuka", "map[privOff:0 privStop:0]")
	take(t, p, keyB, "s2", testKeep)
	p.off(keyB, "s2")
	is("masih dipakai pengontrol lain", "map[privOff:0 privStop:0]")
	p.ended("s1", "client keluar")
	is("tertinggal", "map[kept:black privOff:0 privStop:0]")
	p.leave(keyB, "s3")
	is("sesi lain selesai", "map[kept:black privOff:0 privStop:0]")
	p.off(keyB, "s3")
	is("dimatikan", "map[privOff:1767000000000 privStop:0]")
	take(t, p, keyA, "s4", overlaySpec{BG: "#000000", FG: "#FFFFFF", Keep: true})
	p.ended("s4", "client keluar")
	is("tanpa nama preset", "map[kept:? privOff:1767000000000 privStop:0]")
	savePrivStop(now.Add(-time.Minute), now) // di FarGrip lain
	is("pintasan darurat", "map[kept:? privOff:1767000000000 privStop:1766999940000]")
	(*privOwners)(nil).tell(nil) // host tanpa mode privasi
}

// FarGrip yang dimulai ulang (update) menyalakan lagi layar yang harus tetap menyala; yang lain tidak ikut.
func TestPrivKeepHandOver(t *testing.T) {
	give := func(p *privOwners) {
		t.Setenv(privEnv, "")
		for _, kv := range p.handOver() {
			k, v, _ := strings.Cut(kv, "=")
			t.Setenv(k, v)
		}
	}
	spec := overlaySpec{BG: "#0A2540", FG: "#8EE0FF", Title: "Layar \"privasi\"", Sub: "baris satu\nbaris dua = 2", Mono: true, Scene: "aurora", Still: true, Dark: true, ID: "privacy", Keep: true, EN: true}
	for _, open := range []bool{true, false} { // sesinya masih terbuka, atau sudah berakhir
		p, _ := newTestOwners(t)
		take(t, p, keyA, "s1", spec)
		if !open {
			p.ended("s1", "client keluar")
		}
		give(p)
		next, f := newTestOwners(t)
		dark := next.takeOver()
		if sp, ok := next.stays(true); !ok || !dark || sp != spec || f.spec != spec || !next.active() {
			t.Fatalf("sesi terbuka %v: tertinggal %v, isinya %+v", open, ok, sp)
		}
		if v, there := os.LookupEnv(privEnv); there {
			t.Errorf("serahannya ikut ke proses lain: %q", v)
		}
		take(t, next, keyA, "s2", spec) // pengontrolnya menyambung ulang
		if next.off(keyA, "s2") || next.active() {
			t.Error("tidak bisa dimatikan sesudah dimulai ulang")
		}
		f.saw(t, "buka ganti tutup")
	}
	p, _ := newTestOwners(t)
	take(t, p, keyA, "s1", testBlack)
	if env := p.handOver(); env != nil {
		t.Errorf("layar privasi biasa ikut diserahkan: %q", env)
	}
	for _, bad := range []string{"", "x", `{"bg":1}`} {
		t.Setenv(privEnv, bad)
		next, f := newTestOwners(t)
		if next.takeOver(); next.active() || f.open {
			t.Errorf("serahan %q menyalakan layar privasi", bad)
		}
	}
	t.Setenv(privEnv, `{"bg":"#000000","fg":"#FFFFFF","keep":true}`)
	next, f := newTestOwners(t)
	f.err = errPrivCapture
	if next.takeOver(); next.active() {
		t.Error("dianggap menyala padahal jendelanya tidak bisa dibuat")
	}
}

// Penjaga: yang bergantung pada Windows. Serahannya dipasang sesudah pintasan daruratnya bisa dikabarkan dan sebelum perekamnya disiapkan, dan
// diberikan ke proses berikutnya; pengontrol dikabari tentang layar yang tertinggal, dan mengakhiri sesi bukan "Tidak ada".
func TestPrivKeepWiring(t *testing.T) {
	src := goSource(t, "host_windows.go")
	at := -1
	for _, want := range []string{
		"\th.priv.lock, h.priv.safe = lockPC, inputHeld\n", "\tonOverlayKilled = h.privacyKilled\n", "\tonOverlayTouched = h.priv.touched\n",
		"\t\tif dark := h.priv.takeOver(); !dark {\n", "\th.initMedia()\n",
		"\ts.h.priv.tell(info)\n\ts.send(info)\n", "\t\tif m.End && !m.On {\n\t\t\ts.leavePrivacy(privKey(m.Owner, s.sid))\n\t\t\treturn\n",
	} {
		i := strings.Index(src, want)
		if i <= at || strings.Count(src, want) != 1 {
			t.Errorf("host_windows.go: %q tidak ada tepat sekali, atau urutannya salah", strings.TrimSpace(want))
		}
		at = i
	}
	if !strings.Contains(goSource(t, "app_windows.go"), "\t\trelaunch(r.Host.priv.handOver()...)\n") {
		t.Error("app_windows.go: layar yang harus tetap menyala tidak diserahkan saat dimulai ulang")
	}
	// kunci yang ditunda: sebelum sesi berikutnya terdaftar, sebelum pintasan darurat membuka layarnya, dan sebelum prosesnya berhenti
	for file, want := range map[string]string{
		"account_windows.go": "\t\th.mu.Unlock()\n\t})\n\th.priv.payLock() ", // sesudah opened, yang bisa menundanya
		"host_windows.go":    "\tif h.priv.holdLock() {\n",
		"secure_windows.go":  "\t\th.priv.watchLock(func() bool { return now && sessionLocked(ownSession()) })\n",
	} {
		if strings.Count(goSource(t, file), want) != 1 {
			t.Errorf("%s: %q tidak ada tepat sekali", file, strings.TrimSpace(want))
		}
	}
	for _, f := range []string{"func (h *Host) lockFirst() {", "func (h *Host) finishEnds() {"} {
		_, body, _ := strings.Cut(src, f)
		if body, _, _ = strings.Cut(body, "\n}\n"); !strings.Contains(body, "h.priv.payLock()") {
			t.Errorf("%s tidak mengerjakan kunci yang ditunda", f)
		}
	}
}

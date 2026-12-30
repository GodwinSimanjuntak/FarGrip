package main

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// stopClock = jam tiruan untuk aturan pintasan darurat; tiap sesi tes berasal dari pengontrolnya sendiri.
type stopClock struct {
	t  *testing.T
	p  *privOwners
	f  *fakeScreen
	at time.Time
}

func newStopClock(t *testing.T) *stopClock {
	p, f := newTestOwners(t)
	c := &stopClock{t: t, p: p, f: f, at: time.Unix(1_800_000_000, 0)}
	p.stops.now = func() time.Time { return c.at }
	return c
}

func (c *stopClock) wait(d time.Duration) { c.at = c.at.Add(d) }

// kill = pintasan darurat, seperti yang terjadi di Windows: dicatat, jendelanya hilang, lalu pemiliknya dilepas.
func (c *stopClock) kill() []string {
	c.p.stops.mark()
	c.f.open = false
	return c.p.kill(c.f.gen)
}

func (c *stopClock) want(what, key, sid string, want error) {
	c.t.Helper()
	shown := len(c.f.log)
	_, lost, err := c.p.acquire(key, sid, testBlack)
	if !errors.Is(err, want) || lost != nil {
		c.t.Fatalf("%s: err %v (harusnya %v), lost %v", what, err, want, lost)
	}
	if want != nil && (len(c.f.log) != shown || c.p.has(sid)) {
		c.t.Fatalf("%s: ditolak, tapi jendela dan penjaga inputnya disentuh: %v", what, c.f.log)
	}
}

// Setelah pintasan darurat: sesi yang terbuka saat itu ditolak sampai berakhir, sesi lain selama 5 menit, apa pun kode
// pemiliknya.
func TestPrivStopIsFinal(t *testing.T) {
	c := newStopClock(t)
	c.p.opened("s1")
	c.p.opened("s2") // terbuka, belum pernah meminta mode privasi
	take(t, c.p, keyA, "s1", testBlack)
	if got := c.kill(); !slices.Equal(got, []string{"s1"}) || c.p.active() {
		t.Fatalf("yang dikabari %v, aktif %v", got, c.p.active())
	}
	keyC := "cccccccccccccccc"
	for _, d := range []time.Duration{0, time.Second, 5 * time.Minute, 24 * time.Hour} {
		c.wait(d)
		c.want("kode yang sama", keyA, "s1", errPrivStopped)
		c.want("kode baru", keyC, "s1", errPrivStopped)
		c.want("tanpa kode", privKey("", "s1"), "s1", errPrivStopped)
		c.want("sesi lain yang sudah terbuka", keyB, "s2", errPrivStopped)
		c.want("sesi yang tidak dikenal", keyB, "s9", errPrivStopped)
	}
	// yang terakhir berakhir menentukan, juga bila orang di depan PC sendiri yang memutusnya
	c.p.ended("s1", "client keluar")
	c.wait(time.Minute)
	c.p.ended("s2", "diputus dari PC ini")
	c.p.opened("s3")
	c.want("sesi baru tepat setelah sesinya berakhir", keyA, "s3", errPrivOpen)
	c.wait(privGrace + time.Second)
	c.want("sesi baru setelah masa tunggu", keyA, "s3", nil)
}

func TestPrivStopNewSession(t *testing.T) {
	c := newStopClock(t)
	c.p.opened("s1")
	take(t, c.p, keyA, "s1", testBlack)
	c.kill()
	c.p.opened("s2")
	c.want("sesi baru", keyB, "s2", errPrivRecent)
	c.wait(5*time.Minute - time.Second)
	c.p.opened("s3")
	c.want("sebelum 5 menit", keyB, "s2", errPrivRecent)
	c.want("sebelum 5 menit, sesi termuda", keyB, "s3", errPrivRecent)
	c.wait(time.Second)
	c.want("setelah 5 menit, sesi lamanya masih terbuka", keyB, "s2", errPrivOpen)
	c.p.ended("s1", "client keluar")
	c.wait(privGrace + time.Second)
	c.want("setelah 5 menit, sesi lamanya sudah berakhir", keyB, "s2", nil)
	c.want("sesi lama di samping sesi baru yang boleh", keyA, "s1", errPrivStopped)
	if !c.p.has("s2") {
		t.Fatal("penolakan untuk sesi lain mencabut layar privasi sesi yang boleh")
	}
	// pintasan berikutnya mengenai sesi itu juga
	c.kill()
	c.wait(time.Hour)
	c.want("dimatikan lagi", keyB, "s2", errPrivStopped)
}

// Pengontrol yang sesinya terbuka saat pintasannya ditekan membuka sesi kedua. ID, nama, dan kode pemiliknya dikirim
// pengontrol sendiri, jadi tidak ikut menentukan: sesi mana pun ditolak sampai sesi pertama berakhir dan masa tunggunya
// lewat, juga jauh setelah 5 menit.
func TestPrivStopSecondSession(t *testing.T) {
	c := newStopClock(t)
	c.p.opened("s1")
	take(t, c.p, keyA, "s1", testBlack)
	c.kill()
	c.wait(time.Minute)
	c.p.opened("s2")
	c.want("sesi kedua sebelum 5 menit", keyB, "s2", errPrivRecent)
	c.wait(privStopFor)
	c.want("sesi kedua setelah 5 menit", keyB, "s2", errPrivOpen)
	c.wait(24 * time.Hour)
	c.p.opened("s3")
	c.want("sesi kedua sehari kemudian", keyB, "s2", errPrivOpen)
	c.want("sesi ketiga, versi lama tanpa kode", privKey("", "s3"), "s3", errPrivOpen)
	c.p.ended("s1", "koneksi failed")
	c.wait(privGrace)
	c.p.opened("s4")
	c.want("sesi pertama baru saja berakhir", keyB, "s2", errPrivOpen)
	c.want("sambungan ulangnya", keyA, "s4", errPrivOpen)
	c.wait(time.Second)
	c.want("setelah masa tunggu", keyB, "s2", nil)
	c.want("sambungan ulangnya, setelah masa tunggu", keyA, "s4", nil)
}

// Sesi yang sudah berakhir saat pintasannya ditekan tidak dihitung terbuka: sesudahnya hanya 5 menit itu yang berlaku.
func TestPrivStopAfterDisconnect(t *testing.T) {
	c := newStopClock(t)
	c.p.opened("s1")
	take(t, c.p, keyA, "s1", testBlack)
	c.p.ended("s1", "koneksi failed")
	c.wait(10 * time.Second)
	if got := c.kill(); got != nil || c.p.active() {
		t.Fatalf("yang dikabari %v, aktif %v", got, c.p.active())
	}
	c.p.opened("s2")
	c.want("tersambung lagi setelah pintasan", keyA, "s2", errPrivRecent)
	c.wait(privStopFor)
	c.want("setelah 5 menit", keyA, "s2", nil)
}

// Sesi yang sudah lama berakhir tidak menumpuk.
func TestPrivStopForgetsOldSessions(t *testing.T) {
	c := newStopClock(t)
	for i := range 50 {
		sid := string(rune('A' + i))
		c.p.opened(sid)
		c.p.stops.mark()
		c.p.ended(sid, "client keluar")
		c.wait(time.Minute)
	}
	c.p.opened("s")
	if n := len(c.p.stops.ses); n != 1 {
		t.Fatalf("%d sesi tercatat, harusnya 1", n)
	}
}

// FarGrip di PC itu dimulai ulang (pengontrol bisa melakukannya sendiri) sebelum 5 menit lewat: masa tolaknya tetap
// berlaku untuk sesi mana pun. Catatan dari masa depan (jam PC dimundurkan) diabaikan, supaya tidak menolak tanpa batas.
func TestPrivStopSurvivesRestart(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("AppData", t.TempDir())
	c := newStopClock(t)
	savePrivStop(c.p.stops.mark(), c.at)
	restart := func(after time.Duration) *stopClock {
		n := newStopClock(t)
		n.wait(after)
		n.p.stops.restore(savedPrivStop())
		n.p.opened("s1")
		return n
	}
	n := restart(10 * time.Second)
	n.want("setelah dimulai ulang", keyA, "s1", errPrivRecent)
	n.wait(privStopFor)
	n.want("setelah masa tolaknya", keyA, "s1", nil)
	restart(privStopFor).want("dimulai ulang belakangan", keyA, "s1", nil)
	restart(-time.Hour).want("jam PC dimundurkan", keyA, "s1", nil)
	n = newStopClock(t)
	n.p.stops.restore(0)
	n.p.opened("s1")
	n.want("belum pernah ditekan", keyA, "s1", nil)
}

// Dua host di PC yang sama (aplikasi dan FarGrip.exe host) berbagi satu folder config: pintasan darurat yang ditekan di
// satu host berlaku juga di host lain yang sudah berjalan, dan config yang disimpan host lain dari memorinya (pengontrol
// bisa memicunya) tidak menghapusnya. Catatan yang lebih lama tidak memundurkan yang sudah diketahui.
func TestPrivStopReachesOtherHost(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("AppData", t.TempDir())
	a, b := newStopClock(t), newStopClock(t)
	(&Config{ID: testHostID, Password: "sandi-uji", Key: strings.Repeat("k", 32)}).save()
	conf := loadConfig() // milik host b, dimuat sebelum pintasannya ditekan
	b.p.opened("s1")
	b.p.stops.restore(savedPrivStop())
	b.want("belum pernah ditekan", keyA, "s1", nil)
	b.p.off(keyA, "s1")

	at := a.p.stops.mark()
	savePrivStop(at, a.at)
	conf.RotatePw = true
	conf.save()
	if got := savedPrivStop(); got != at.UnixMilli() {
		t.Fatalf("setelah host lain menyimpan config-nya: tercatat %d, harusnya %d", got, at.UnixMilli())
	}
	b.wait(10 * time.Second)
	b.p.opened("s2")
	b.p.stops.restore(savedPrivStop())
	b.want("sesi yang terbuka saat itu", keyA, "s1", errPrivStopped)
	b.want("sesi baru", keyB, "s2", errPrivRecent)
	b.wait(privStopFor)
	b.p.stops.restore(savedPrivStop())
	b.want("sesi yang terbuka saat itu, setelah 5 menit", keyA, "s1", errPrivStopped)
	b.want("sesi baru, setelah 5 menit", keyB, "s2", errPrivOpen)

	b.kill()
	b.p.opened("s3")
	b.p.stops.restore(savedPrivStop())
	b.want("catatan lama yang tersimpan", keyB, "s3", errPrivRecent)
}

// Waktu yang tersimpan hanya maju, kecuali yang berasal dari masa depan: jam PC dimundurkan, dan pintasan berikutnya harus
// tetap ditemukan setelah FarGrip dimulai ulang.
func TestPrivStopStoredTimeOnlyAdvances(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("AppData", t.TempDir())
	now := time.Unix(1_800_000_000, 0)
	for _, c := range []struct {
		what          string
		at, now, want time.Time
	}{
		{"pertama", now, now, now},
		{"nilai lama dari host lain", now.Add(-time.Second), now.Add(time.Second), now},
		{"lebih baru", now.Add(time.Minute), now.Add(time.Minute), now.Add(time.Minute)},
		{"jam PC dimundurkan", now.Add(-time.Hour), now.Add(-time.Hour), now.Add(-time.Hour)},
	} {
		if savePrivStop(c.at, c.now); savedPrivStop() != c.want.UnixMilli() {
			t.Errorf("%s: tersimpan %d, harusnya %d", c.what, savedPrivStop(), c.want.UnixMilli())
		}
	}
	for _, bad := range []string{"", "rusak", strings.Repeat("9", 40)} { // rusak: diabaikan, dan diganti pintasan berikutnya
		os.WriteFile(privStopPath(), []byte(bad), 0o600)
		p := newPrivStops()
		p.restore(savedPrivStop())
		if savePrivStop(now, now); !p.at.IsZero() || savedPrivStop() != now.UnixMilli() {
			t.Errorf("isi %q: dimuat %v, sesudahnya tersimpan %d", bad, p.at, savedPrivStop())
		}
	}
}

// Host yang baru dimintai setelah masa tolaknya lewat tetap menolak sesi yang terbuka saat pintasannya ditekan.
func TestPrivStopOtherHostLate(t *testing.T) {
	c := newStopClock(t)
	c.p.opened("s1")
	at := c.at
	c.wait(privStopFor + time.Minute)
	c.p.opened("s2")
	c.p.stops.restore(at.UnixMilli())
	c.want("sesi yang terbuka saat itu", keyA, "s1", errPrivStopped)
	c.want("sesi baru", keyB, "s2", errPrivOpen)

	// sesi itu berakhir setelah pintasannya ditekan, tapi sebelum host ini mengetahuinya
	c = newStopClock(t)
	c.p.opened("s1")
	c.wait(privStopFor + time.Minute)
	c.p.ended("s1", "client keluar")
	c.p.opened("s2")
	c.p.stops.restore(at.UnixMilli())
	c.want("sesi yang terbuka saat itu baru saja berakhir", keyB, "s2", errPrivOpen)
}

// killingScreen: pintasan daruratnya ditekan selagi permintaan berikutnya sedang menyiapkan jendela.
type killingScreen struct {
	fakeScreen
	kill func()
}

func (k *killingScreen) show(sp overlaySpec) (uint64, bool, error) {
	gen, guard, err := k.fakeScreen.show(sp)
	k.kill()
	return gen, guard, err
}

func TestPrivStopWhileShowing(t *testing.T) {
	p, _ := newTestOwners(t)
	scr := &killingScreen{kill: func() {}}
	p.scr = scr
	p.opened("s1")
	p.opened("s2")
	scr.kill = func() { p.stops.mark() }
	if _, lost, err := p.acquire(keyA, "s1", testBlack); !errors.Is(err, errPrivStopped) || lost != nil || p.active() || scr.open {
		t.Fatalf("permintaan pertama: err %v, lost %v, aktif %v, jendela %v", err, lost, p.active(), scr.open)
	}
	p, _ = newTestOwners(t)
	scr = &killingScreen{kill: func() {}}
	p.scr = scr
	p.opened("s1")
	p.opened("s2")
	take(t, p, keyA, "s1", testBlack)
	scr.kill = func() { p.stops.mark() }
	if _, lost, err := p.acquire(keyB, "s2", testBlue); !errors.Is(err, errPrivStopped) || !slices.Equal(lost, []string{"s1"}) || p.active() || scr.open {
		t.Fatalf("permintaan kedua: err %v, lost %v, aktif %v, jendela %v", err, lost, p.active(), scr.open)
	}
	if got := p.kill(scr.gen); got != nil {
		t.Fatalf("pemiliknya dikabari dua kali: %v", got)
	}
	// kabar dari jendela lama yang datang setelah jendelanya berganti tetap membuka layar PC ini
	p, f := newTestOwners(t)
	take(t, p, keyA, "s1", testBlack)
	if got := p.kill(f.gen - 1); !slices.Equal(got, []string{"s1"}) || p.active() || f.open {
		t.Fatalf("yang dikabari %v, aktif %v, jendela %v", got, p.active(), f.open)
	}
}

func TestPrivStopReply(t *testing.T) {
	for _, err := range []error{errPrivStopped, errPrivRecent, errPrivOpen} {
		if r := privacyNo(err, false); !isPrivStop(err) || r["ok"] != false || r["on"] != false || r["err"] != err.Error() {
			t.Errorf("penolakan: %v", r)
		}
	}
	if isPrivStop(errPrivCapture) || isPrivStop(nil) {
		t.Error("penolakan lain dianggap akibat pintasan darurat")
	}
}

// Yang menentukan "PC ini mengendalikan dirinya sendiri" hanya pemanggil sesinya. PC lain yang menyebut ID PC ini sebagai
// ID-nya (sehingga tercatat di outgoing) tidak membuat mode privasi di sini ditolak.
func TestPrivSelf(t *testing.T) {
	outgoing.set(t, testHostID)
	t.Cleanup(func() { outgoing.set(t, "") })
	for caller, want := range map[string]bool{testHostID: true, "555666777": false, "": false, "bukan ID": false} {
		if got := privSelf(caller, testHostID); got != want {
			t.Errorf("pemanggil %q: %v", caller, got)
		}
	}
	if privSelf("", "") {
		t.Error("tanpa ID dianggap dirinya sendiri")
	}
}

// Waktu tersimpan yang berasal dari masa depan (jam PC pernah terlalu cepat) tidak menjadi pintasan begitu jamnya sampai ke sana.
func TestPrivStopFutureTimeNeverArrives(t *testing.T) {
	c := newStopClock(t)
	c.p.opened("s1")
	ahead := c.at.Add(2 * time.Hour).UnixMilli()
	c.p.stops.restore(ahead)
	take(t, c.p, keyA, "s1", testBlack)
	c.wait(2*time.Hour + time.Second)
	c.p.stops.restore(ahead)
	c.want("tidak ada yang menekan apa pun", keyA, "s1", nil)
	c.p.stops.restore(ahead + 500) // yang sungguh ditekan di host lain tetap berlaku
	if err := c.p.stops.refuse("s1"); err != errPrivStopped {
		t.Errorf("sesudah pintasan yang sebenarnya: %v", err)
	}
}

// Permintaan yang ditolak karena pintasannya sudah ditekan di host lain juga menutup layar yang masih tampil di sini.
func TestPrivStopRefusalClosesScreen(t *testing.T) {
	p, f := newTestOwners(t)
	p.opened("s1")
	p.opened("s2")
	spec := overlaySpec{BG: "#000000", FG: "#FFFFFF"}
	if _, _, err := p.acquire("a", "s1", spec); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	p.stops.mark()
	_, lost, err := p.acquire("b", "s2", spec)
	if !isPrivStop(err) || !slices.Equal(lost, []string{"s1"}) || f.open || p.active() {
		t.Fatalf("%v, dikabari %v, masih tampil %v", err, lost, f.open)
	}
}

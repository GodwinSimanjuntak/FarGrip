package privacy

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"fargrip/internal/access"
	"fargrip/internal/config"
	"fargrip/internal/testkit"
)

// stopClock = jam tiruan untuk aturan pintasan darurat; tiap sesi tes berasal dari pengontrolnya sendiri.
type stopClock struct {
	t  *testing.T
	p  *PrivOwners
	f  *fakeScreen
	at time.Time
}

func newStopClock(t *testing.T) *stopClock {
	p, f := newTestOwners(t)
	c := &stopClock{t: t, p: p, f: f, at: time.Unix(1_800_000_000, 0)}
	p.Stops.Now = func() time.Time { return c.at }
	return c
}

func (c *stopClock) wait(d time.Duration) { c.at = c.at.Add(d) }

// kill = pintasan darurat, seperti yang terjadi di Windows: dicatat, jendelanya hilang, lalu pemiliknya dilepas.
func (c *stopClock) kill() []string {
	c.p.Stops.Mark()
	c.f.open = false
	return c.p.Kill(c.f.gen)
}

func (c *stopClock) want(what, key, sid string, want error) {
	c.t.Helper()
	shown := len(c.f.log)
	_, lost, err := c.p.Acquire(key, sid, testBlack)
	if !errors.Is(err, want) || lost != nil {
		c.t.Fatalf("%s: err %v (harusnya %v), lost %v", what, err, want, lost)
	}
	if want != nil && (len(c.f.log) != shown || c.p.Has(sid)) {
		c.t.Fatalf("%s: ditolak, tapi jendela dan penjaga inputnya disentuh: %v", what, c.f.log)
	}
}

// Setelah pintasan darurat: sesi yang terbuka saat itu ditolak sampai berakhir, sesi lain selama 5 menit, apa pun kode
// pemiliknya.
func TestPrivStopIsFinal(t *testing.T) {
	c := newStopClock(t)
	c.p.Opened("s1")
	c.p.Opened("s2") // terbuka, belum pernah meminta mode privasi
	take(t, c.p, testkit.KeyA, "s1", testBlack)
	if got := c.kill(); !slices.Equal(got, []string{"s1"}) || c.p.Active() {
		t.Fatalf("yang dikabari %v, aktif %v", got, c.p.Active())
	}
	keyC := "cccccccccccccccc"
	for _, d := range []time.Duration{0, time.Second, 5 * time.Minute, 24 * time.Hour} {
		c.wait(d)
		c.want("kode yang sama", testkit.KeyA, "s1", errPrivStopped)
		c.want("kode baru", keyC, "s1", errPrivStopped)
		c.want("tanpa kode", PrivKey("", "s1"), "s1", errPrivStopped)
		c.want("sesi lain yang sudah terbuka", testkit.KeyB, "s2", errPrivStopped)
		c.want("sesi yang tidak dikenal", testkit.KeyB, "s9", errPrivStopped)
	}
	// yang terakhir berakhir menentukan, juga bila orang di depan PC sendiri yang memutusnya
	c.p.Ended("s1", "client keluar")
	c.wait(time.Minute)
	c.p.Ended("s2", "diputus dari PC ini")
	c.p.Opened("s3")
	c.want("sesi baru tepat setelah sesinya berakhir", testkit.KeyA, "s3", errPrivOpen)
	c.wait(access.PrivGrace + time.Second)
	c.want("sesi baru setelah masa tunggu", testkit.KeyA, "s3", nil)
}

func TestPrivStopNewSession(t *testing.T) {
	c := newStopClock(t)
	c.p.Opened("s1")
	take(t, c.p, testkit.KeyA, "s1", testBlack)
	c.kill()
	c.p.Opened("s2")
	c.want("sesi baru", testkit.KeyB, "s2", errPrivRecent)
	c.wait(5*time.Minute - time.Second)
	c.p.Opened("s3")
	c.want("sebelum 5 menit", testkit.KeyB, "s2", errPrivRecent)
	c.want("sebelum 5 menit, sesi termuda", testkit.KeyB, "s3", errPrivRecent)
	c.wait(time.Second)
	c.want("setelah 5 menit, sesi lamanya masih terbuka", testkit.KeyB, "s2", errPrivOpen)
	c.p.Ended("s1", "client keluar")
	c.wait(access.PrivGrace + time.Second)
	c.want("setelah 5 menit, sesi lamanya sudah berakhir", testkit.KeyB, "s2", nil)
	c.want("sesi lama di samping sesi baru yang boleh", testkit.KeyA, "s1", errPrivStopped)
	if !c.p.Has("s2") {
		t.Fatal("penolakan untuk sesi lain mencabut layar privasi sesi yang boleh")
	}
	// pintasan berikutnya mengenai sesi itu juga
	c.kill()
	c.wait(time.Hour)
	c.want("dimatikan lagi", testkit.KeyB, "s2", errPrivStopped)
}

// Pengontrol yang sesinya terbuka saat pintasannya ditekan membuka sesi kedua. ID, nama, dan kode pemiliknya dikirim
// pengontrol sendiri, jadi tidak ikut menentukan: sesi mana pun ditolak sampai sesi pertama berakhir dan masa tunggunya
// lewat, juga jauh setelah 5 menit.
func TestPrivStopSecondSession(t *testing.T) {
	c := newStopClock(t)
	c.p.Opened("s1")
	take(t, c.p, testkit.KeyA, "s1", testBlack)
	c.kill()
	c.wait(time.Minute)
	c.p.Opened("s2")
	c.want("sesi kedua sebelum 5 menit", testkit.KeyB, "s2", errPrivRecent)
	c.wait(PrivStopFor)
	c.want("sesi kedua setelah 5 menit", testkit.KeyB, "s2", errPrivOpen)
	c.wait(24 * time.Hour)
	c.p.Opened("s3")
	c.want("sesi kedua sehari kemudian", testkit.KeyB, "s2", errPrivOpen)
	c.want("sesi ketiga, versi lama tanpa kode", PrivKey("", "s3"), "s3", errPrivOpen)
	c.p.Ended("s1", "koneksi failed")
	c.wait(access.PrivGrace)
	c.p.Opened("s4")
	c.want("sesi pertama baru saja berakhir", testkit.KeyB, "s2", errPrivOpen)
	c.want("sambungan ulangnya", testkit.KeyA, "s4", errPrivOpen)
	c.wait(time.Second)
	c.want("setelah masa tunggu", testkit.KeyB, "s2", nil)
	c.want("sambungan ulangnya, setelah masa tunggu", testkit.KeyA, "s4", nil)
}

// Sesi yang sudah berakhir saat pintasannya ditekan tidak dihitung terbuka: sesudahnya hanya 5 menit itu yang berlaku.
func TestPrivStopAfterDisconnect(t *testing.T) {
	c := newStopClock(t)
	c.p.Opened("s1")
	take(t, c.p, testkit.KeyA, "s1", testBlack)
	c.p.Ended("s1", "koneksi failed")
	c.wait(10 * time.Second)
	if got := c.kill(); got != nil || c.p.Active() {
		t.Fatalf("yang dikabari %v, aktif %v", got, c.p.Active())
	}
	c.p.Opened("s2")
	c.want("tersambung lagi setelah pintasan", testkit.KeyA, "s2", errPrivRecent)
	c.wait(PrivStopFor)
	c.want("setelah 5 menit", testkit.KeyA, "s2", nil)
}

// Sesi yang sudah lama berakhir tidak menumpuk.
func TestPrivStopForgetsOldSessions(t *testing.T) {
	c := newStopClock(t)
	for i := range 50 {
		sid := string(rune('A' + i))
		c.p.Opened(sid)
		c.p.Stops.Mark()
		c.p.Ended(sid, "client keluar")
		c.wait(time.Minute)
	}
	c.p.Opened("s")
	if n := len(c.p.Stops.ses); n != 1 {
		t.Fatalf("%d sesi tercatat, harusnya 1", n)
	}
}

// FarGrip di PC itu dimulai ulang (pengontrol bisa melakukannya sendiri) sebelum 5 menit lewat: masa tolaknya tetap
// berlaku untuk sesi mana pun. Catatan dari masa depan (jam PC dimundurkan) diabaikan, supaya tidak menolak tanpa batas.
func TestPrivStopSurvivesRestart(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("AppData", t.TempDir())
	c := newStopClock(t)
	SavePrivStop(c.p.Stops.Mark(), c.at)
	restart := func(after time.Duration) *stopClock {
		n := newStopClock(t)
		n.wait(after)
		n.p.Stops.Restore(SavedPrivStop())
		n.p.Opened("s1")
		return n
	}
	n := restart(10 * time.Second)
	n.want("setelah dimulai ulang", testkit.KeyA, "s1", errPrivRecent)
	n.wait(PrivStopFor)
	n.want("setelah masa tolaknya", testkit.KeyA, "s1", nil)
	restart(PrivStopFor).want("dimulai ulang belakangan", testkit.KeyA, "s1", nil)
	restart(-time.Hour).want("jam PC dimundurkan", testkit.KeyA, "s1", nil)
	n = newStopClock(t)
	n.p.Stops.Restore(0)
	n.p.Opened("s1")
	n.want("belum pernah ditekan", testkit.KeyA, "s1", nil)
}

// Dua host di PC yang sama (aplikasi dan FarGrip.exe host) berbagi satu folder config: pintasan darurat yang ditekan di
// satu host berlaku juga di host lain yang sudah berjalan, dan config yang disimpan host lain dari memorinya (pengontrol
// bisa memicunya) tidak menghapusnya. Catatan yang lebih lama tidak memundurkan yang sudah diketahui.
func TestPrivStopReachesOtherHost(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("AppData", t.TempDir())
	a, b := newStopClock(t), newStopClock(t)
	saveConfig(&config.Config{ID: testkit.HostIDForTest, Password: "sandi-uji", Key: strings.Repeat("k", 32)})
	conf := config.LoadConfig() // milik host b, dimuat sebelum pintasannya ditekan
	b.p.Opened("s1")
	b.p.Stops.Restore(SavedPrivStop())
	b.want("belum pernah ditekan", testkit.KeyA, "s1", nil)
	b.p.Off(testkit.KeyA, "s1")

	at := a.p.Stops.Mark()
	SavePrivStop(at, a.at)
	conf.RotatePw = true
	saveConfig(conf)
	if got := SavedPrivStop(); got != at.UnixMilli() {
		t.Fatalf("setelah host lain menyimpan config-nya: tercatat %d, harusnya %d", got, at.UnixMilli())
	}
	b.wait(10 * time.Second)
	b.p.Opened("s2")
	b.p.Stops.Restore(SavedPrivStop())
	b.want("sesi yang terbuka saat itu", testkit.KeyA, "s1", errPrivStopped)
	b.want("sesi baru", testkit.KeyB, "s2", errPrivRecent)
	b.wait(PrivStopFor)
	b.p.Stops.Restore(SavedPrivStop())
	b.want("sesi yang terbuka saat itu, setelah 5 menit", testkit.KeyA, "s1", errPrivStopped)
	b.want("sesi baru, setelah 5 menit", testkit.KeyB, "s2", errPrivOpen)

	b.kill()
	b.p.Opened("s3")
	b.p.Stops.Restore(SavedPrivStop())
	b.want("catatan lama yang tersimpan", testkit.KeyB, "s3", errPrivRecent)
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
		if SavePrivStop(c.at, c.now); SavedPrivStop() != c.want.UnixMilli() {
			t.Errorf("%s: tersimpan %d, harusnya %d", c.what, SavedPrivStop(), c.want.UnixMilli())
		}
	}
	for _, bad := range []string{"", "rusak", strings.Repeat("9", 40)} { // rusak: diabaikan, dan diganti pintasan berikutnya
		os.WriteFile(privStopPath(), []byte(bad), 0o600)
		p := newPrivStops()
		p.Restore(SavedPrivStop())
		if SavePrivStop(now, now); !p.at.IsZero() || SavedPrivStop() != now.UnixMilli() {
			t.Errorf("isi %q: dimuat %v, sesudahnya tersimpan %d", bad, p.at, SavedPrivStop())
		}
	}
}

// Host yang baru dimintai setelah masa tolaknya lewat tetap menolak sesi yang terbuka saat pintasannya ditekan.
func TestPrivStopOtherHostLate(t *testing.T) {
	c := newStopClock(t)
	c.p.Opened("s1")
	at := c.at
	c.wait(PrivStopFor + time.Minute)
	c.p.Opened("s2")
	c.p.Stops.Restore(at.UnixMilli())
	c.want("sesi yang terbuka saat itu", testkit.KeyA, "s1", errPrivStopped)
	c.want("sesi baru", testkit.KeyB, "s2", errPrivOpen)

	// sesi itu berakhir setelah pintasannya ditekan, tapi sebelum host ini mengetahuinya
	c = newStopClock(t)
	c.p.Opened("s1")
	c.wait(PrivStopFor + time.Minute)
	c.p.Ended("s1", "client keluar")
	c.p.Opened("s2")
	c.p.Stops.Restore(at.UnixMilli())
	c.want("sesi yang terbuka saat itu baru saja berakhir", testkit.KeyB, "s2", errPrivOpen)
}

// killingScreen: pintasan daruratnya ditekan selagi permintaan berikutnya sedang menyiapkan jendela.
type killingScreen struct {
	fakeScreen
	kill func()
}

func (k *killingScreen) Show(sp OverlaySpec) (uint64, bool, error) {
	gen, guard, err := k.fakeScreen.Show(sp)
	k.kill()
	return gen, guard, err
}

func TestPrivStopWhileShowing(t *testing.T) {
	p, _ := newTestOwners(t)
	scr := &killingScreen{kill: func() {}}
	p.scr = scr
	p.Opened("s1")
	p.Opened("s2")
	scr.kill = func() { p.Stops.Mark() }
	if _, lost, err := p.Acquire(testkit.KeyA, "s1", testBlack); !errors.Is(err, errPrivStopped) || lost != nil || p.Active() || scr.open {
		t.Fatalf("permintaan pertama: err %v, lost %v, aktif %v, jendela %v", err, lost, p.Active(), scr.open)
	}
	p, _ = newTestOwners(t)
	scr = &killingScreen{kill: func() {}}
	p.scr = scr
	p.Opened("s1")
	p.Opened("s2")
	take(t, p, testkit.KeyA, "s1", testBlack)
	scr.kill = func() { p.Stops.Mark() }
	if _, lost, err := p.Acquire(testkit.KeyB, "s2", testBlue); !errors.Is(err, errPrivStopped) || !slices.Equal(lost, []string{"s1"}) || p.Active() || scr.open {
		t.Fatalf("permintaan kedua: err %v, lost %v, aktif %v, jendela %v", err, lost, p.Active(), scr.open)
	}
	if got := p.Kill(scr.gen); got != nil {
		t.Fatalf("pemiliknya dikabari dua kali: %v", got)
	}
	// kabar dari jendela lama yang datang setelah jendelanya berganti tetap membuka layar PC ini
	p, f := newTestOwners(t)
	take(t, p, testkit.KeyA, "s1", testBlack)
	if got := p.Kill(f.gen - 1); !slices.Equal(got, []string{"s1"}) || p.Active() || f.open {
		t.Fatalf("yang dikabari %v, aktif %v, jendela %v", got, p.Active(), f.open)
	}
}

func TestPrivStopReply(t *testing.T) {
	for _, err := range []error{errPrivStopped, errPrivRecent, errPrivOpen} {
		if r := PrivacyNo(err, false); !IsPrivStop(err) || r["ok"] != false || r["on"] != false || r["err"] != err.Error() {
			t.Errorf("penolakan: %v", r)
		}
	}
	if IsPrivStop(errPrivCapture) || IsPrivStop(nil) {
		t.Error("penolakan lain dianggap akibat pintasan darurat")
	}
}

// Yang menentukan "PC ini mengendalikan dirinya sendiri" hanya pemanggil sesinya. PC lain yang menyebut ID PC ini sebagai
// ID-nya (sehingga tercatat di outgoing) tidak membuat mode privasi di sini ditolak.
func TestPrivSelf(t *testing.T) {
	access.Outgoing.Set(t, testkit.HostIDForTest)
	t.Cleanup(func() { access.Outgoing.Set(t, "") })
	for caller, want := range map[string]bool{testkit.HostIDForTest: true, "555666777": false, "": false, "bukan ID": false} {
		if got := PrivSelf(caller, testkit.HostIDForTest); got != want {
			t.Errorf("pemanggil %q: %v", caller, got)
		}
	}
	if PrivSelf("", "") {
		t.Error("tanpa ID dianggap dirinya sendiri")
	}
}

// Waktu tersimpan yang berasal dari masa depan (jam PC pernah terlalu cepat) tidak menjadi pintasan begitu jamnya sampai ke sana.
func TestPrivStopFutureTimeNeverArrives(t *testing.T) {
	c := newStopClock(t)
	c.p.Opened("s1")
	ahead := c.at.Add(2 * time.Hour).UnixMilli()
	c.p.Stops.Restore(ahead)
	take(t, c.p, testkit.KeyA, "s1", testBlack)
	c.wait(2*time.Hour + time.Second)
	c.p.Stops.Restore(ahead)
	c.want("tidak ada yang menekan apa pun", testkit.KeyA, "s1", nil)
	c.p.Stops.Restore(ahead + 500) // yang sungguh ditekan di host lain tetap berlaku
	if err := c.p.Stops.Refuse("s1"); err != errPrivStopped {
		t.Errorf("sesudah pintasan yang sebenarnya: %v", err)
	}
}

// Permintaan yang ditolak karena pintasannya sudah ditekan di host lain juga menutup layar yang masih tampil di sini.
func TestPrivStopRefusalClosesScreen(t *testing.T) {
	p, f := newTestOwners(t)
	p.Opened("s1")
	p.Opened("s2")
	spec := OverlaySpec{BG: "#000000", FG: "#FFFFFF"}
	if _, _, err := p.Acquire("a", "s1", spec); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	p.Stops.Mark()
	_, lost, err := p.Acquire("b", "s2", spec)
	if !IsPrivStop(err) || !slices.Equal(lost, []string{"s1"}) || f.open || p.Active() {
		t.Fatalf("%v, dikabari %v, masih tampil %v", err, lost, f.open)
	}
}

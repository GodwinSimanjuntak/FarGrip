package privacy

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"fargrip/internal/access"
	"fargrip/internal/power"
	"fargrip/internal/proto"
	"fargrip/internal/testkit"
)

// privPC = PC tiruan: layar privasi (PrivOwners) dan yang dikerjakan sesudah sesi (SessAfter) dirangkai seperti di host_windows.go dan
// account_windows.go, dengan jam tiruan. "Kunci setelah sesi" selalu menyala menurut lock di close.
type privPC struct {
	t      *testing.T
	priv   *PrivOwners
	ends   *access.SessAfter
	scr    *fakeScreen
	open   map[string]bool // sesi yang terbuka
	locked bool            // Windows terkunci
	locks  int
	held   bool // keyboard fisiknya diblokir
	now    time.Duration
	timers []privTimer
}

type privTimer struct {
	at time.Duration
	f  func()
}

func newPrivPC(t *testing.T) *privPC {
	c := &privPC{t: t, scr: &fakeScreen{}, open: map[string]bool{}, held: true}
	later := func(d time.Duration, f func()) { c.timers = append(c.timers, privTimer{c.now + d, f}) }
	lock := func() { c.locked = true; c.locks++ }
	c.priv = NewPrivOwners(c.scr)
	c.priv.After, c.priv.Lock, c.priv.Safe = later, lock, func() bool { return c.held }
	c.ends = access.NewSessAfter(func() int { return len(c.open) }, func() string { return "" }, func(asked bool) bool { // Host.lockAfter
		if asked && !c.priv.HoldLock() {
			lock()
		}
		return asked
	}, func(string) {})
	c.ends.After = later
	c.priv.Open = func() { // Host.lockFirst
		c.ends.LockNow()
		c.priv.PayLock()
	}
	return c
}

// until menjalankan jamnya sampai at, beserta yang jatuh tempo.
func (c *privPC) until(at time.Duration) {
	for {
		slices.SortStableFunc(c.timers, func(a, b privTimer) int { return int(a.at - b.at) })
		if len(c.timers) == 0 || c.timers[0].at > at {
			break
		}
		next := c.timers[0]
		c.timers = c.timers[1:]
		c.now = next.at
		next.f()
	}
	c.now = at
}

// start = newSession lalu AddSession. back = sesi lama pengontrol yang sama.
func (c *privPC) start(sid, back string) {
	c.priv.Opened(sid)
	lock, _ := c.ends.Opened(sid, back, sid, []byte("ke-"+sid), func() { c.open[sid] = true })
	c.priv.PayLock()
	if lock {
		c.ends.Asks(sid)
	}
}

func (c *privPC) take(sid string, sp OverlaySpec) {
	c.t.Helper()
	take(c.t, c.priv, PrivKey("", sid), sid, sp)
}

// stop = Session.Close
func (c *privPC) stop(sid, reason string, lock bool) {
	c.ends.Closed(sid, proto.MayReturn(reason), true, lock, func() int { delete(c.open, sid); return len(c.open) })
	c.priv.Ended(sid, reason)
}

func (c *privPC) is(when string, screen, locked bool) {
	c.t.Helper()
	settled(c.priv)
	if c.scr.open != screen || c.locked != locked || c.locks > 1 {
		c.t.Fatalf("T+%v, %s: layar tertutup %v, Windows terkunci %v (%d kali); harusnya %v, %v", c.now, when, c.scr.open, c.locked, c.locks, screen, locked)
	}
}

// Pengontrol lain datang selagi yang putus masih ditunggu: ia tidak pernah mendapat desktop yang tidak terkunci, juga bila layar privasinya
// tetap menyala.
func TestPrivThenOtherControllerGetsLockedPC(t *testing.T) {
	for _, sp := range []OverlaySpec{testKeep, testTouch, testBlack} {
		c := newPrivPC(t)
		c.start("x", "")
		c.take("x", sp)
		c.stop("x", "koneksi failed", true)
		c.until(10 * time.Second)
		c.is("masih ditunggu", true, false)
		c.start("y", "")
		c.is("pengontrol lain masuk", true, true)
		c.priv.Kill(0) // ia mengetik pintasannya
		c.stop("y", "client keluar", false)
		c.is("sesudah pintasan dari jauh", false, true)
	}
}

// Sentuhan tidak pernah membuka desktop yang masih harus dikunci, sekalipun kuncinya masih menunggu pengontrol yang putus.
func TestPrivThenTouchNeverSkipsLock(t *testing.T) {
	// putus biasa
	c := newPrivPC(t)
	c.start("x", "")
	c.take("x", testTouch)
	c.stop("x", "koneksi failed", true)
	c.until(20 * time.Second)
	c.priv.Touched()
	c.is("disentuh selagi ditunggu", true, false)
	c.until(31 * time.Second)
	c.priv.Touched()
	c.is("disentuh sesudahnya", false, true)
	// percobaan sambung ulangnya sampai ke PC ini, tetapi tidak pernah tersambung
	c = newPrivPC(t)
	c.start("x", "")
	c.take("x", testTouch)
	c.stop("x", "koneksi failed", true)
	c.until(10 * time.Second)
	c.start("x2", "x")
	c.until(40 * time.Second)
	c.priv.Touched()
	c.is("disentuh selagi mencoba", true, false)
	c.stop("x2", "timeout menyambung", true)
	c.until(45 * time.Second)
	c.priv.Touched()
	c.is("disentuh sesudah percobaannya gagal", true, false)
	c.until(71 * time.Second)
	c.priv.Touched()
	c.is("disentuh sesudah menunggu lagi", false, true)
	// pemiliknya selesai, dan pengontrol lain yang masih tersambung lalu putus
	c = newPrivPC(t)
	c.start("x", "")
	c.start("y", "")
	c.take("x", testTouch)
	c.stop("x", "client keluar", true)
	c.priv.Touched()
	c.is("disentuh selama sesi lain", true, false)
	c.stop("y", "koneksi failed", false)
	c.priv.Touched()
	c.is("disentuh sesaat sesudah sesi lain putus", true, false)
	c.until(31 * time.Second)
	c.priv.Touched()
	c.is("disentuh sesudahnya", false, true)
	// kuncinya masih menunggu, tetapi layarnya sudah boleh dibuka (jamnya tidak persis sama di PC yang sibuk)
	c = newPrivPC(t)
	c.start("x", "")
	c.take("x", testTouch)
	c.stop("x", "koneksi failed", true)
	for k, o := range c.priv.own {
		c.priv.arm(k, o.wait)
	}
	c.priv.Touched()
	c.is("dibuka sebelum kuncinya jatuh tempo", false, true)
	c.until(60 * time.Second)
	c.is("tidak dikunci dua kali", false, true)
}

// Pintasan darurat ditekan sesaat sebelum sesi terakhirnya selesai: kuncinya tidak terlupa.
func TestPrivThenShortcutRace(t *testing.T) {
	c := newPrivPC(t)
	c.start("x", "")
	c.take("x", testKeep)
	c.priv.Stops.Mark()
	c.priv.Open()      // lockBeforeOpen: belum ada yang harus dikunci
	c.scr.open = false // jendelanya hilang
	c.stop("x", "client keluar", true)
	c.priv.Kill(c.priv.gen) // sesudah pintasannya tersimpan di disk
	c.is("sesudah pintasan", false, true)
}

// Selama keyboard PC-nya tidak terblokir, orang di depannya bisa mengetik buta di desktop yang tertutup: kuncinya tidak ditunda.
func TestPrivThenLockNeedsBlockedInput(t *testing.T) {
	c := newPrivPC(t)
	c.held = false
	c.start("x", "")
	c.take("x", testKeep)
	c.stop("x", "client keluar", true)
	c.is("tidak diblokir sejak awal", true, true)

	c = newPrivPC(t)
	c.start("x", "")
	c.take("x", testTouch)
	c.stop("x", "client keluar", true)
	c.priv.WatchLock(func() bool { return false })
	c.is("diblokir", true, false)
	c.held = false // jendela Administrator tampil di depan
	c.priv.WatchLock(func() bool { return false })
	c.is("lolos belakangan", true, true)
	c.held = true // Windows-nya sudah dibuka dengan password
	c.priv.Touched()
	c.is("disentuh sesudah password", false, true)
}

// PC yang tidur dikunci dulu, seperti pada pilihan bawaannya, kecuali layarnya memang tetap menyala seterusnya: yang membangunkannya sudah
// menyentuhnya. Berlaku selama sesi dan sesudahnya.
func TestPrivThenSleepLocksTouch(t *testing.T) {
	for _, sp := range []OverlaySpec{testBlack, testTouch, testKeep} {
		for _, during := range []bool{true, false} {
			for _, ask := range []bool{true, false} {
				c := newPrivPC(t)
				c.start("x", "")
				c.take("x", sp)
				if !during {
					if sp == testBlack {
						continue // layarnya sudah terbuka
					}
					c.stop("x", "client keluar", ask)
				}
				c.priv.LockBeforeSleep(func() error { c.priv.Lock(); return nil }, func() bool { return c.locked })
				if during {
					c.stop("x", power.ByeSuspend, ask)
				}
				what := fmt.Sprintf("%s, selama sesi %v, diminta terkunci %v", sp.ID, during, ask)
				if sp == testKeep {
					c.is(what, true, false)
					continue
				}
				for end := time.Now().Add(5 * time.Second); c.priv.Active() && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
				}
				settled(c.priv)
				c.locks = min(c.locks, 1) // sesi yang lalu selesai menguncinya sekali lagi, dan itu tidak berpengaruh di Windows yang terkunci
				c.is(what, false, true)
			}
		}
	}
}

// Pengontrol versi lama mengambil alih layar yang tertinggal tanpa mengenal "sampai disentuh": isinya dan sifatnya tidak berubah.
func TestPrivThenOldControllerKeepsTouch(t *testing.T) {
	p, f := newTestOwners(t)
	sp := testTouch
	sp.ID, sp.EN = "privacy", true
	take(t, p, testkit.KeyA, "s1", sp)
	old := OverlaySpec{BG: "#0A2540", FG: "#8EE0FF", Title: "x", ID: "privacy", Keep: true}
	if got := p.Relight(old, false); got != old {
		t.Errorf("berubah selagi sesinya masih terbuka: %+v", got)
	}
	p.Ended("s1", "client keluar")
	if got := p.Relight(old, false); got != sp {
		t.Errorf("menjadi %+v, harusnya %+v", got, sp)
	}
	for name, change := range map[string]func(*OverlaySpec){
		"preset lain":               func(s *OverlaySpec) { s.ID = "black" },
		"tidak tetap menyala":       func(s *OverlaySpec) { s.Keep = false },
		"pengontrolnya mengenalnya": func(s *OverlaySpec) { s.Touch = true },
	} {
		s := old
		if change(&s); p.Relight(s, false) != s {
			t.Errorf("%s: permintaannya diubah", name)
		}
	}
	f.saw(t, "buka")
	if !strings.Contains(testkit.GoSource(t, "privacy_windows.go"), "\tif again {\n\t\tshow = h.Priv.Relight(show, same)\n\t}\n") {
		t.Error("privacy_windows.go: relight tidak dipakai untuk permintaan yang dipasang lagi")
	}
}

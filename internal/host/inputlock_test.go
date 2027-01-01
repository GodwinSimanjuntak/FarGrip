package host

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"fargrip/internal/access"
)

// lockRig = InputLock dengan perangkat tiruan. Semuanya dijalankan berurutan.
type lockRig struct {
	*InputLock
	mu    sync.Mutex
	full  bool
	fail  error
	log   []string
	ended func(string) // yang terakhir dimulai
	later []func()
	now   time.Time
}

func newLockRig() *lockRig {
	r := &lockRig{InputLock: newInputLock(), full: true, now: time.Unix(1000, 0)}
	say := func(f string, a ...any) { r.mu.Lock(); r.log = append(r.log, fmt.Sprintf(f, a...)); r.mu.Unlock() }
	r.Start = func(ended func(string)) (func(), bool, error) {
		if r.fail != nil {
			return nil, false, r.fail
		}
		say("tahan")
		r.ended = ended
		return func() { say("lepas") }, r.full, nil
	}
	shown := ""
	r.Note = func(on, full bool) {
		if now := map[bool]string{true: map[bool]string{true: "CAD", false: "F12"}[full]}[on]; now != shown {
			shown = now
			say("tulisan %q", now)
		}
	}
	held := false
	r.Cover = func(h, person bool) {
		if h != held || person {
			held = h
			say("layar privasi %v %v", h, person)
		}
	}
	r.Tell = func(sids []string, m map[string]any) {
		if m["killed"] != true {
			say("kabar tanpa tanda berakhir")
		}
		say("kabar %v: %v%s", sids, m["err"], map[any]string{true: ", boleh lagi"}[m["again"]])
	}
	r.After = func(d time.Duration, f func()) {
		if d != access.PrivGrace {
			say("ditunggu %v", d)
		}
		r.later = append(r.later, f)
	}
	r.Now = func() time.Time { return r.now }
	return r
}

func (r *lockRig) check(t *testing.T, want ...string) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if got := strings.Join(r.log, " | "); got != strings.Join(want, " | ") {
		t.Errorf("dapat  %s\n harusnya %s", got, strings.Join(want, " | "))
	}
	r.log = nil
}

func (r *lockRig) reply(t *testing.T, m map[string]any, want string) {
	t.Helper()
	got := fmt.Sprintf("on=%v", m["on"])
	for _, k := range []string{"full", "held", "err"} {
		if m[k] != nil {
			got += fmt.Sprintf(" %s=%v", k, m[k])
		}
	}
	if m["t"] != "inputlock" || got != want {
		t.Errorf("jawabannya %s, harusnya %s", got, want)
	}
}

func TestInputLock(t *testing.T) {
	r := newLockRig()
	r.reply(t, r.Set("A", "a1", true, true), "on=true full=true")
	r.check(t, "tahan", `tulisan "CAD"`, "layar privasi true false")
	r.reply(t, r.Set("A", "a1", true, true), "on=true full=true") // diminta lagi
	r.check(t)
	r.reply(t, r.Set("B", "b1", true, true), "on=true full=true")
	r.reply(t, r.Set("A", "a1", false, true), "on=false held=true")
	r.check(t)
	r.reply(t, r.Set("B", "b1", false, true), "on=false")
	r.check(t, "lepas", `tulisan ""`, "layar privasi false false")

	// selesai dengan sengaja: langsung lepas
	r.Set("A", "a1", true, true)
	r.Ended("a1", "client keluar")
	r.check(t, "tahan", `tulisan "CAD"`, "layar privasi true false", "lepas", `tulisan ""`, "layar privasi false false")
}

func TestInputLockGrace(t *testing.T) {
	r := newLockRig()
	r.Set("A", "a1", true, true)
	r.check(t, "tahan", `tulisan "CAD"`, "layar privasi true false")
	r.Ended("a1", "koneksi failed") // jaringannya putus: ditunggu
	r.check(t)
	r.reply(t, r.Set("A", "a2", true, true), "on=true full=true") // tersambung lagi
	r.later[0]()                                                  // masa tunggu yang tadi tidak berlaku lagi
	r.check(t)
	r.Ended("a2", "koneksi failed")
	r.Ended("lain", "client keluar")
	r.check(t)
	r.later[1]()
	r.check(t, "lepas", `tulisan ""`, "layar privasi false false")

	// dihitung sejak sambungannya putus, bukan sejak sesinya ditutup
	r.later = nil
	r.Set("A", "a3", true, true)
	r.Link("a3", false)
	r.Link("lain", false)
	r.Link("a3", false)
	r.Ended("a3", "koneksi failed")
	if len(r.later) != 1 {
		t.Errorf("%d hitungan mundur, harusnya 1", len(r.later))
	}
	r.check(t, "tahan", `tulisan "CAD"`, "layar privasi true false")
	r.later[0]()
	r.check(t, "lepas", `tulisan ""`, "layar privasi false false")

	// pulih sebelum waktunya: tidak ada yang berubah; sesudahnya: dikabari
	r.later = nil
	r.Set("A", "a4", true, true)
	r.Link("a4", false)
	r.Link("a4", true)
	r.later[0]()
	r.check(t, "tahan", `tulisan "CAD"`, "layar privasi true false")
	r.Link("a4", false)
	r.later[1]()
	r.Link("a4", true)
	r.check(t, "lepas", `tulisan ""`, "layar privasi false false", "kabar [a4]: "+lockEnded[lockCut]+", boleh lagi")
	(*InputLock)(nil).Link("x", true)

	// yang menunggu tidak menghalangi pengontrol lain melepasnya
	r.Set("A", "a3", true, true)
	r.Ended("a3", "koneksi failed")
	r.reply(t, r.Set("B", "b1", false, true), "on=false")
	r.check(t, "tahan", `tulisan "CAD"`, "layar privasi true false", "lepas", `tulisan ""`, "layar privasi false false")
}

func TestInputLockPerson(t *testing.T) {
	r := newLockRig()
	r.Set("A", "a1", true, true)
	r.Set("B", "b1", true, false)
	r.Ended("b1", "koneksi failed")
	r.check(t, "tahan", `tulisan "CAD"`, "layar privasi true false")
	old := r.ended
	old(lockByPerson)
	r.check(t, "lepas", `tulisan ""`, "layar privasi false true", "kabar [a1]: "+lockEnded[lockByPerson]+", boleh lagi")
	old(lockByPerson) // hanya sekali
	r.check(t)

	// yang masuk dengan password ditolak dulu; yang lewat akun yang sama boleh langsung
	r.now = r.now.Add(lockRest - time.Second)
	r.reply(t, r.Set("B", "b2", true, false), "on=false err="+errLockRecent.Error())
	r.reply(t, r.Set("B", "b2", false, false), "on=false")
	r.check(t)
	r.reply(t, r.Set("A", "a1", true, true), "on=true full=true")
	old(lockByPerson) // kabar terlambat dari tahanan yang dulu
	r.check(t, "tahan", `tulisan "CAD"`, "layar privasi true false")
	r.Set("A", "a1", false, true)
	r.now = r.now.Add(time.Second)
	r.reply(t, r.Set("B", "b2", true, false), "on=true full=true")
	r.check(t, "lepas", `tulisan ""`, "layar privasi false false", "tahan", `tulisan "CAD"`, "layar privasi true false")
	r.Kill(lockSetting)
	r.check(t, "lepas", `tulisan ""`, "layar privasi false false", "kabar [b2]: "+lockEnded[lockSetting])
	r.Kill(lockSetting)
	r.check(t)

	r.now = r.now.Add(lockRest)
	r.Set("B", "b2", true, false)
	r.ended(lockByPerson) // orangnya melepasnya: yang masuk dengan password menunggu dulu
	r.check(t, "tahan", `tulisan "CAD"`, "layar privasi true false", "lepas", `tulisan ""`, "layar privasi false true", "kabar [b2]: "+lockEnded[lockByPerson])
	r.now = r.now.Add(lockRest)
	r.Set("B", "b2", true, false)
	r.ended(lockLost)
	r.check(t, "tahan", `tulisan "CAD"`, "layar privasi true false", "lepas", `tulisan ""`, "layar privasi false false", "kabar [b2]: "+lockEnded[lockLost]+", boleh lagi")
	(*InputLock)(nil).Kill(lockSetting)
	(*InputLock)(nil).Ended("x", "")
	r.check(t)
}

func TestInputLockFails(t *testing.T) {
	r := newLockRig()
	r.fail = errors.New("tidak bisa")
	r.reply(t, r.Set("A", "a1", true, true), "on=false err=tidak bisa")
	r.fail = nil
	r.reply(t, r.Set("B", "b1", false, true), "on=false")
	r.check(t)
}

// Layar privasi: hanya lewat layanan, tanpa tulisan, dan bisa bersama sakelarnya.
func TestInputLockCover(t *testing.T) {
	r := newLockRig()
	cover := func(on bool) { r.InputLock.mu.Lock(); r.cover = on; r.InputLock.mu.Unlock(); r.settle() } // ForCover, tanpa goroutine
	cover(true)
	r.check(t, "tahan", "layar privasi true false")
	r.Set("A", "a1", true, true)
	r.check(t, `tulisan "CAD"`)
	cover(false)
	r.check(t)
	cover(true)
	r.Set("A", "a1", false, true)
	r.check(t, `tulisan ""`)
	r.ended(lockByPerson)
	r.check(t, "lepas", "layar privasi false true")

	r.full = false // tanpa layanan: hook sudah dipakai layar privasinya sendiri
	cover(true)
	r.check(t, "tahan", "lepas")
	r.reply(t, r.Set("A", "a1", true, true), "on=true full=false")
	r.check(t, "tahan", `tulisan "F12"`)
}

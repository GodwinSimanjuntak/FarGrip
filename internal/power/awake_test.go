package power

import (
	"bytes"
	"errors"
	"log"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"fargrip/internal/common"
	"fargrip/internal/input"
	"fargrip/internal/testkit"
	"fargrip/internal/winapi"
)

func TestExecState(t *testing.T) {
	const c, sys, disp = EsContinuous, EsSystemRequired, EsDisplayRequired
	for _, x := range []struct {
		setting           bool
		sessions, screens int
		state, pulse      uint32
	}{
		{false, 0, 0, c, 0},
		{true, 0, 0, c | sys, 0}, // pengaturan saja: layar boleh mati
		{false, 1, 0, c | sys, sys},
		{false, 1, 1, c | sys | disp, sys | disp},
		{true, 3, 1, c | sys | disp, sys | disp},
	} {
		if s, p := execState(x.setting, x.sessions, x.screens), execPulse(x.sessions, x.screens); s != x.state || p != x.pulse {
			t.Errorf("%+v: state %#x, pulse %#x", x, s, p)
		}
	}
}

// Permintaan daya mengikuti sesi: sesi layar menjaga PC dan layar, sesi terminal PC saja, dan semuanya dilepas saat
// sesi terakhir selesai, juga bila sebuah sesi ditutup dua kali atau tidak pernah tercatat.
func TestAwakeFollowsSessions(t *testing.T) {
	const c, sys, disp = EsContinuous, EsSystemRequired, EsDisplayRequired
	a := newAwakeState()
	held := EsContinuous // permintaan yang dipegang thread
	// state = permintaan yang dipegang setelah langkah ini; idle = penghitung yang diulang tiap 30 detik
	step := func(name string, state, idle uint32) {
		t.Helper()
		a.refresh(func(f uint32) error { held = f; return nil })
		var got uint32
		a.pulse(func(f uint32) error { got = f; return nil })
		if held != state || got != idle {
			t.Fatalf("%s: dipegang %#x (seharusnya %#x), diulang %#x (seharusnya %#x)", name, held, state, got, idle)
		}
	}
	step("tanpa sesi", c, 0)
	a.Open("term1", AwakeTerm, nil)
	step("sesi terminal", c|sys, sys)
	a.Open("layar1", AwakeFull, nil)
	step("ditambah sesi layar", c|sys|disp, sys|disp)
	a.Open("layar2", AwakeFull, nil)
	a.Close("layar1")
	a.Close("layar1") // Close kedua untuk sesi yang sama tidak mengurangi hitungan sesi lain
	step("satu sesi layar tersisa", c|sys|disp, sys|disp)
	a.Close("layar2")
	step("sesi layar terakhir selesai", c|sys, sys)
	a.Close("term1")
	step("sesi terakhir selesai", c, 0)
	a.Close("tidak-ada")
	step("menutup sesi yang tidak tercatat", c, 0)

	// pengaturan "Jaga PC tetap menyala" tidak ikut dilepas bersama sesi, dan tidak menahan layar
	a.Set(true)
	step("pengaturan nyala", c|sys, 0)
	a.Open("layar3", AwakeFull, nil)
	step("pengaturan + sesi layar", c|sys|disp, sys|disp)
	a.Close("layar3")
	step("kembali ke pengaturan", c|sys, 0)
	a.Set(false)
	step("pengaturan mati", c, 0)
}

// Setelah tidur yang diminta orang, Windows bisa sudah melupakan permintaannya: kabar bangun memasangnya lagi walau yang
// diminta tidak berubah (mis. "Jaga PC tetap menyala" lalu hanya membuka terminal).
func TestAwakeRenewedAfterWake(t *testing.T) {
	const c, sys, disp = EsContinuous, EsSystemRequired, EsDisplayRequired
	for _, setting := range []bool{false, true} {
		for _, screen := range []bool{false, true} {
			a := newAwakeState()
			var calls []uint32
			apply := func(f uint32) error { calls = append(calls, f); return nil }
			a.Set(setting)
			a.refresh(apply)
			calls = nil
			a.Renew()
			kind := AwakeTerm
			if screen {
				kind = AwakeFull
			}
			a.Open("sesi", kind, nil)
			a.refresh(apply)
			want := c | sys
			if screen {
				want |= disp
			}
			if !slices.Equal(calls, []uint32{c, want}) {
				t.Errorf("pengaturan %v, sesi layar %v: setelah bangun diminta %#x, seharusnya %#x", setting, screen, calls, []uint32{c, want})
			}
			calls = nil
			if a.refresh(apply); calls != nil {
				t.Errorf("permintaan dilepas lagi tanpa kabar bangun: %#x", calls)
			}
		}
	}
}

// Permintaan yang ditolak Windows dicoba lagi di pemeriksaan berikutnya, dengan satu baris log untuk semua percobaannya.
func TestAwakeRefusedIsRetried(t *testing.T) {
	const c, sys, disp = EsContinuous, EsSystemRequired, EsDisplayRequired
	var logged bytes.Buffer
	old := log.Writer()
	log.SetOutput(&logged)
	defer log.SetOutput(old)
	a := newAwakeState()
	held, refuse, tries := c, false, 0
	apply := func(f uint32) error {
		tries++
		if refuse {
			return errors.New("ditolak")
		}
		held = f
		return nil
	}
	look := func(name string, want uint32) {
		t.Helper()
		a.refresh(apply)
		if held != want {
			t.Fatalf("%s: dipegang %#x, seharusnya %#x", name, held, want)
		}
	}
	a.Open("layar", AwakeFull, nil)
	look("sesi layar", c|sys|disp)
	a.Close("layar")
	refuse = true
	look("pelepasan ditolak", c|sys|disp)
	look("ditolak lagi", c|sys|disp)
	look("ditolak lagi", c|sys|disp)
	if n := strings.Count(logged.String(), "ditolak Windows"); n != 1 {
		t.Errorf("penolakannya dicatat %d kali: %s", n, logged.String())
	}
	refuse = false
	look("diterima", c)
	tries = 0
	if look("sesudahnya", c); tries != 0 {
		t.Errorf("diminta lagi walau sudah diterima")
	}

	// pemasangan ulang sesudah PC bangun: permintaannya tidak berubah, tetapi Windows bisa sudah melupakannya
	a.Set(true)
	look("jaga PC", c|sys)
	held, refuse = c, true
	a.Renew()
	look("sesudah bangun, ditolak", c)
	refuse = false
	look("sesudah bangun", c|sys)
	if n := strings.Count(logged.String(), "ditolak Windows"); n != 2 {
		t.Errorf("penolakan kedua: dicatat %d kali", n)
	}
}

// Perintah Sleep di PC Modern Standby melepas "Jaga PC tetap menyala" sebelum layarnya mati, sampai PC-nya dipakai lagi.
func TestAwakeRestsForSleep(t *testing.T) {
	const c, sys, disp = EsContinuous, EsSystemRequired, EsDisplayRequired
	for name, x := range map[string]struct {
		use  func(a *awakeState, now *time.Time, idle *time.Duration)
		want uint32
	}{
		"tidak disentuh":              {func(a *awakeState, now *time.Time, idle *time.Duration) {}, c},
		"pengaturan lain disimpan":    {func(a *awakeState, now *time.Time, idle *time.Duration) { a.Set(true) }, c},
		"orang di depan PC":           {func(a *awakeState, now *time.Time, idle *time.Duration) { *idle = time.Second }, c | sys},
		"sesi baru":                   {func(a *awakeState, now *time.Time, idle *time.Duration) { a.Open("baru", AwakeFull, nil) }, c | sys | disp},
		"sesi terminal, lalu selesai": {func(a *awakeState, now *time.Time, idle *time.Duration) { a.Open("t", AwakeTerm, nil); a.Close("t") }, c | sys},
		"kabar bangun":                {func(a *awakeState, now *time.Time, idle *time.Duration) { a.Renew() }, c | sys},
		"dinyalakan lagi":             {func(a *awakeState, now *time.Time, idle *time.Duration) { a.Set(false); a.Set(true) }, c | sys},
	} {
		a := newAwakeState()
		now, idle, held := time.Now(), time.Hour, c
		a.now, a.idle = func() time.Time { return now }, func() time.Duration { return idle }
		apply := func(f uint32) error { held = f; return nil }
		a.Set(true)
		a.Open("sesi", AwakeFull, nil)
		a.refresh(apply)
		done := make(chan bool)
		go func() { done <- a.Rest(5 * time.Second) }()
		waited := func() bool { a.Mu.Lock(); defer a.Mu.Unlock(); return a.quiet != nil }
		for !waited() {
			time.Sleep(time.Millisecond)
		}
		a.refresh(apply) // sesinya belum selesai ditutup
		select {
		case <-done:
			t.Fatalf("%s: dianggap dilepas selagi sebuah sesi masih menjaga PC", name)
		case <-time.After(5 * time.Millisecond):
		}
		a.Close("sesi")
		a.refresh(apply)
		if ok := <-done; !ok || held != c {
			t.Fatalf("%s: sebelum layarnya mati dipegang %#x (%v)", name, held, ok)
		}
		now = now.Add(time.Minute)
		idle += time.Minute
		x.use(a, &now, &idle)
		a.refresh(apply)
		if held != x.want {
			t.Errorf("%s: dipegang %#x, seharusnya %#x", name, held, x.want)
		}
	}
	// Windows tidak menerimanya, atau goroutine-nya macet: layarnya tidak menunggu selamanya
	if a := newAwakeState(); a.Rest(10 * time.Millisecond) {
		t.Error("dianggap dilepas tanpa ada yang melepasnya")
	}
}

// awakeRig = awakeState dengan jam dan orang di depan PC yang digerakkan tes.
type awakeRig struct {
	t     *testing.T
	a     *awakeState
	now   time.Time
	touch time.Time // Windows: input terakhir di PC ini, siapa pun pengirimnya
	held  uint32
	woken int
	told  []string
}

func newAwakeRig(t *testing.T) *awakeRig {
	r := &awakeRig{t: t, a: newAwakeState(), now: time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC), held: EsContinuous}
	r.touch = r.now.Add(-24 * time.Hour)
	r.a.now = func() time.Time { return r.now }
	r.a.idle = func() time.Duration { return r.now.Sub(r.touch) }
	r.a.wake = func() { r.a.waking(func() { r.woken++; r.touch = r.now }) }
	return r
}

func (r *awakeRig) open(sid string, kind awakeKind) {
	r.a.Open(sid, kind, func(on bool) { r.told = append(r.told, sid+"="+common.YaTidak(on)) })
	r.a.Ready(sid)
}

// pass memajukan jam sejauh d dengan tick seperti run, lalu memeriksa permintaan yang dipegang, penghitung idle yang
// diulang, dan kabar ke pengontrol sejak pemeriksaan sebelumnya.
func (r *awakeRig) pass(name string, d time.Duration, want uint32, told ...string) {
	r.t.Helper()
	apply := func(f uint32) error { r.held = f; return nil }
	r.a.refresh(apply)
	for end := r.now.Add(d); r.now.Before(end); {
		r.now = r.now.Add(awakePulseEvery)
		r.a.refresh(apply)
	}
	var idle uint32
	r.a.pulse(func(f uint32) error { idle = f; return nil })
	if r.held != EsContinuous|want || idle != want {
		r.t.Errorf("%s: dipegang %#x, diulang %#x, seharusnya %#x", name, r.held, idle, want)
	}
	if !slices.Equal(r.told, told) {
		r.t.Errorf("%s: kabar ke pengontrol %q, seharusnya %q", name, r.told, told)
	}
	r.told = nil
}

const (
	holdPC     = EsSystemRequired
	holdScreen = EsSystemRequired | EsDisplayRequired
)

// PC yang dibangunkan lewat jaringan, tanpa orang di depannya, tetap menyala sampai sesi pertama dimulai, paling lama
// aloneMax. Layarnya tidak ditahan. Orang yang datang dan tidur berikutnya mengakhirinya.
func TestAwakeAloneAfterWake(t *testing.T) {
	r := newAwakeRig(t)
	watch := &SuspendWatch{Before: func() {}, Sessions: func() []common.Closer { return nil }, Connecting: func() bool { return false },
		Reconnect: func() {}, Renew: r.a.Renew, Alone: r.a.SetAlone, Wait: SuspendWait}
	held := func(name string, d time.Duration, want uint32) {
		t.Helper()
		r.now = r.now.Add(d)
		r.a.refresh(func(f uint32) error { r.held = f; return nil })
		if r.held != EsContinuous|want {
			t.Errorf("%s: dipegang %#x, seharusnya %#x", name, r.held, EsContinuous|want)
		}
	}
	watch.Event(winapi.PbtResumeAutomatic)
	held("baru dibangunkan", 0, holdPC)
	held("hampir 5 menit", aloneMax-time.Second, holdPC)
	held("5 menit tanpa sesi", time.Second, 0)

	watch.Event(winapi.PbtResumeAutomatic)
	held("dibangunkan lagi", time.Minute, holdPC)
	r.open("s", AwakeTerm)
	held("sesi dimulai", time.Minute, holdPC)
	r.a.Close("s")
	held("sesi berakhir sebelum 5 menit", 0, 0)

	watch.Event(winapi.PbtResumeAutomatic)
	watch.Event(0x0A) // PBT_APMPOWERSTATUSCHANGE: charger dicabut
	held("kabar daya lain", 0, holdPC)
	watch.Event(winapi.PbtResumeSuspend)
	held("ada orang", 0, 0)

	watch.Event(winapi.PbtResumeAutomatic)
	watch.Event(winapi.PbtSuspend)
	held("tidur lagi", 0, 0)

	r.open("s", AwakeTerm) // Modern Standby: sesinya sendiri yang membangunkan PC-nya
	watch.Event(winapi.PbtResumeAutomatic)
	r.a.Close("s")
	held("bangun oleh sesi", 0, 0)
}

// Sesi yang ditinggal 15 menit tidak lagi menahan layar, jadi Windows bisa mematikan layar dan mengunci PC. PC-nya tetap
// dijaga, dan input pengontrol berikutnya langsung meminta layarnya lagi dan membangunkannya.
func TestAwakeLeftAlone(t *testing.T) {
	r := newAwakeRig(t)
	r.open("layar", AwakeFull)
	r.pass("baru dibuka", 0, holdScreen)
	for range 4 {
		r.pass("dipakai", 10*time.Minute, holdScreen)
		r.a.Input("layar")
	}
	r.pass("hampir 15 menit", awayAfter-awakePulseEvery, holdScreen)
	r.pass("15 menit tanpa input", awakePulseEvery, holdPC, "layar=ya")
	r.pass("dikabari sekali saja", 3*time.Hour, holdPC)
	if r.woken != 0 {
		t.Errorf("layar dibangunkan %d kali tanpa input", r.woken)
	}
	for len(r.a.kick) > 0 {
		<-r.a.kick
	}
	r.a.Input("layar")
	select { // run harus langsung dikabari, tidak menunggu tick
	case <-r.a.kick:
	default:
		t.Error("input tidak langsung membangunkan run")
	}
	r.pass("pengontrol kembali", 0, holdScreen, "layar=tidak")
	r.a.Input("layar")
	r.pass("masih dipakai", time.Minute, holdScreen)
	if r.woken != 1 {
		t.Errorf("layar dibangunkan %d kali, seharusnya sekali", r.woken)
	}
	r.pass("ditinggal lagi", awayAfter, holdPC, "layar=ya")
	r.a.Close("layar")
	r.pass("sesi terakhir selesai", 0, 0)
}

// Sesi lihat saja tidak pernah menahan layar, apa pun yang dikirimnya, juga saat PC-nya dipakai orang.
func TestAwakeViewOnlyNeverHoldsScreen(t *testing.T) {
	for _, hold := range []bool{false, true} {
		r := newAwakeRig(t)
		r.a.SetHold(hold)
		r.open("lihat", AwakeView)
		r.pass("baru dibuka", 0, holdPC)
		r.a.Input("lihat")
		r.pass("mengirim input", time.Minute, holdPC)
		r.touch = r.now
		r.pass("PC dipakai orang di sana", time.Minute, holdPC)
		r.pass("lama", time.Hour, holdPC)
		r.a.Close("lihat")
		r.pass("selesai", 0, 0)
		if r.woken != 0 {
			t.Errorf("sesi lihat saja membangunkan layar %d kali", r.woken)
		}
	}
}

// Dua sesi berbeda jenis: hanya sesi yang mengendalikan yang menentukan. Sesi lihat saja yang baru dibuka membangunkan
// layar dengan gerakan mouse buatan; itu bukan pemakaian.
func TestAwakeMixedSessions(t *testing.T) {
	r := newAwakeRig(t)
	r.open("layar", AwakeFull)
	r.open("lihat", AwakeView)
	r.open("term", AwakeTerm)
	r.pass("dibuka", 14*time.Minute, holdScreen)
	r.a.Input("lihat")
	r.a.wake() // sesi lihat saja lain dimulai
	r.pass("hanya kiriman lihat saja", time.Minute, holdPC, "layar=ya")
	r.a.Input("lihat")
	r.a.Input("term")
	r.a.Input("tidak-ada")
	r.a.wake()
	r.pass("masih ditinggal", time.Hour, holdPC)
	r.open("layar2", AwakeFull) // bisa sesi yang sama, yang menyambung ulang sebelum putusnya ketahuan
	r.pass("pengontrol kedua masuk", 0, holdPC, "layar2=ya")
	r.a.Input("layar2")
	r.a.refresh(func(f uint32) error { r.held = f; return nil })
	slices.Sort(r.told) // urutan antar-sesi tidak ditentukan
	r.pass("pengontrol kedua memakainya", 0, holdScreen, "layar2=tidak", "layar=tidak")
	r.a.Close("layar")
	r.a.Close("layar2")
	r.pass("tinggal lihat saja dan terminal", 0, holdPC)
	r.a.Close("lihat")
	r.a.Close("term")
	r.pass("semua selesai", 0, 0)
}

// Orang di depan PC yang memakai keyboard / mouse-nya juga pemakaian, tapi layarnya sudah dibangunkan olehnya sendiri.
func TestAwakeLocalInput(t *testing.T) {
	r := newAwakeRig(t)
	r.open("layar", AwakeFull)
	r.pass("dibuka", 10*time.Minute, holdScreen)
	r.touch = r.now.Add(-5 * time.Second)
	r.pass("orang di sana 10 menit lalu", 10*time.Minute, holdScreen)
	r.pass("15 menit sejak itu", 5*time.Minute, holdPC, "layar=ya")
	r.touch = r.now
	r.pass("orang di sana kembali", awakePulseEvery, holdScreen, "layar=tidak")
	if r.woken != 0 {
		t.Errorf("layar dibangunkan %d kali padahal orangnya ada di sana", r.woken)
	}
}

// Pengaturan dimatikan: layar dijaga sampai sesi berakhir. Berlaku langsung ke dua arah di tengah sesi.
func TestAwakeHoldSetting(t *testing.T) {
	r := newAwakeRig(t)
	r.a.SetHold(true)
	r.open("layar", AwakeFull)
	r.pass("ditinggal lama", 5*time.Hour, holdScreen)
	r.a.SetHold(false)
	r.pass("pengaturan dinyalakan", 0, holdPC, "layar=ya")
	r.a.SetHold(true)
	r.pass("dimatikan lagi", 0, holdScreen, "layar=tidak")
	r.a.Close("layar")
	r.pass("selesai", 0, 0)
}

// Jendela sesi menyambung ulang sendiri setelah koneksi putus, dan hub bisa memicunya: itu bukan pemakaian, jadi batas 15
// menitnya tidak diulang dan layar yang sudah boleh mati tidak dibangunkan.
func TestAwakeReconnectIsNotUse(t *testing.T) {
	for _, every := range []time.Duration{2 * time.Minute, 5 * time.Minute, 10 * time.Minute, 14 * time.Minute} {
		r := newAwakeRig(t)
		r.open("layar", AwakeFull)
		r.pass("dibuka", time.Minute, holdScreen)
		r.a.Input("layar")
		start := r.now
		for r.now.Sub(start) < 12*time.Hour {
			left := r.now.Sub(start) >= awayAfter
			for end := r.now.Add(every); r.now.Before(end); {
				r.now = r.now.Add(awakePulseEvery)
				r.a.refresh(func(f uint32) error { r.held = f; return nil })
				if want := EsContinuous | holdPC; r.now.Sub(start) >= awayAfter && r.held != want {
					t.Fatalf("tiap %v: %v tanpa input, dipegang %#x", every, r.now.Sub(start), r.held)
				}
			}
			r.a.Close("layar")
			r.now = r.now.Add(awakePulseEvery)
			r.told = nil
			r.open("layar", AwakeFull)
			left = left || r.now.Sub(start) >= awayAfter
			if r.a.Wakes("layar") == left {
				t.Fatalf("tiap %v: %v tanpa input, sambung ulang membangunkan layar: %v", every, r.now.Sub(start), left)
			}
			if r.a.refresh(func(f uint32) error { r.held = f; return nil }); left != slices.Equal(r.told, []string{"layar=ya"}) {
				t.Fatalf("tiap %v: %v tanpa input, kabar ke sesi baru %q", every, r.now.Sub(start), r.told)
			}
		}
		r.told = nil
		r.a.Input("layar")
		r.pass("pengontrol kembali", 0, holdScreen, "layar=tidak")
	}
}

// Hub yang menahan sambung ulang sampai tidak lagi tampak seperti sambung ulang hanya mendapat 15 menit per 6 jam. Di
// antaranya layar dibiarkan lebih lama dari batas layar mati terpanjang di Windows (5 jam), jadi PC-nya sempat terkunci.
func TestAwakeSlowReconnect(t *testing.T) {
	r := newAwakeRig(t)
	held, free, longest := time.Duration(0), time.Duration(0), time.Duration(0)
	for range 12 * 60 / 21 {
		r.open("layar", AwakeFull)
		if r.a.Wakes("layar") {
			free = 0
		}
		for range 15 * time.Minute / awakePulseEvery {
			if r.a.refresh(func(f uint32) error { r.held = f; return nil }); r.held&EsDisplayRequired != 0 {
				held, free = held+awakePulseEvery, 0
			}
			free += awakePulseEvery
			longest = max(longest, free)
			r.now = r.now.Add(awakePulseEvery)
		}
		r.a.Close("layar")
		r.now, free = r.now.Add(6*time.Minute), free+6*time.Minute
	}
	if held > 2*awayAfter || longest <= 5*time.Hour {
		t.Errorf("layar dijaga %v dari 12 jam tanpa input, paling lama dibiarkan %v", held, longest)
	}
}

// Batas "mungkin sambung ulang otomatis": yang makan waktu 4 menit masih, dan hanya sesi pengendali yang memulainya.
func TestAwakeReopenWait(t *testing.T) {
	r := newAwakeRig(t)
	r.open("layar", AwakeFull)
	r.pass("dibuka", time.Minute, holdScreen)
	r.a.Input("layar")
	r.pass("dipakai", 14*time.Minute, holdScreen)
	r.a.Close("layar")
	r.pass("putus", 4*time.Minute, 0)
	r.open("layar", AwakeFull)
	if r.a.Wakes("layar") {
		t.Error("sambung ulang yang makan waktu 4 menit membangunkan layar")
	}
	r.pass("tersambung lagi", 0, holdPC, "layar=ya")

	r = newAwakeRig(t)
	r.open("term", AwakeTerm)
	r.open("lihat", AwakeView)
	r.a.Close("term")
	r.a.Close("lihat")
	r.open("layar", AwakeFull)
	if !r.a.Wakes("layar") {
		t.Error("sesi yang dibuka tepat setelah terminal / lihat saja selesai tidak dihitung sebagai pemakaian")
	}
	r.pass("dibuka tepat setelah terminal / lihat saja", 0, holdScreen)
}

// Orang yang membuka sesi baru dihitung sebagai pemakaian: layarnya dibangunkan, dan tidak ada kabar "ditinggal".
func TestAwakeNewSessionIsUse(t *testing.T) {
	r := newAwakeRig(t)
	r.open("layar", AwakeFull)
	r.pass("dibuka", time.Minute, holdScreen)
	r.a.Input("layar")
	r.a.Close("layar")
	r.pass("selesai", 20*time.Minute, 0)
	for _, name := range []string{"dibuka lagi", "hanya dilihat, dibuka lagi besoknya"} {
		r.open("layar2", AwakeFull)
		if !r.a.Wakes("layar2") {
			t.Errorf("%s: layar tidak dibangunkan", name)
		}
		r.pass(name, 14*time.Minute, holdScreen)
		r.a.Close("layar2")
		r.pass("selesai", 24*time.Hour, 0)
	}
	r.open("lihat", AwakeView)
	if !r.a.Wakes("lihat") || r.a.Wakes("tidak-ada") {
		t.Error("sesi lihat saja harus membangunkan layar saat dimulai; sesi yang sudah ditutup tidak")
	}
}

// Kabar "ditinggal" menunggu kanal ke pengontrolnya terbuka; sebelum itu tidak akan sampai.
func TestAwakeTellsWhenReady(t *testing.T) {
	r := newAwakeRig(t)
	r.open("layar", AwakeFull)
	r.pass("ditinggal", awayAfter, holdPC, "layar=ya")
	r.a.Open("baru", AwakeFull, func(on bool) { r.told = append(r.told, "baru="+common.YaTidak(on)) })
	r.pass("kanalnya belum terbuka", time.Minute, holdPC)
	r.a.Ready("baru")
	r.pass("terbuka", time.Minute, holdPC, "baru=ya")
	r.a.Close("layar")
	r.a.Close("baru")
	r.a.Ready("baru") // kabar terlambat dari sesi yang sudah ditutup tidak mencatatnya lagi
	r.pass("selesai", 0, 0)
}

// Windows yang tidak bisa menjawab kapan PC-nya terakhir disentuh tidak dianggap baru saja disentuh.
func TestAwakeIdleUnknown(t *testing.T) {
	r := newAwakeRig(t)
	r.a.idle = func() time.Duration { return -1 }
	r.open("layar", AwakeFull)
	r.pass("tidak diketahui", awayAfter, holdPC, "layar=ya")
}

func TestInputUse(t *testing.T) {
	var u input.InputUse
	for _, x := range []struct {
		msg  string
		want bool
	}{
		{`["m",0.5,0.5]`, false}, // posisi pertama: belum tentu gerakan
		{`["m",0.5,0.5]`, false}, // browser mengulang posisi yang sama tanpa ada gerakan
		{`["m",0.5,0.50001]`, true},
		{`["r",1,0]`, true},
		{`["b",0,1]`, true},
		{`["w",0,-120]`, true},
		{`["k","KeyA",1]`, true},
		{`["t","halo"]`, true},
		{`["c","isi clipboard"]`, false},
		{`["rel"]`, false},
		{`["nop"]`, false},
	} {
		m, ok := input.ParseInputMsg([]byte(x.msg))
		if got := u.Used(m); !ok || got != x.want {
			t.Errorf("%s: dihitung pemakaian = %v", x.msg, got)
		}
	}
}

// Posisi yang bukan pemakaian tidak disuntikkan (Windows akan mencatatnya sebagai input di PC itu), tapi menyusul tepat
// sebelum pesan pemakaian berikutnya. Gerakan sungguhan menggantikannya; pesan lain lewat seperti biasa.
func TestInputUseHoldsPosition(t *testing.T) {
	var u input.InputUse
	for _, x := range []struct{ msg, now string }{
		{`["m",0.5,0.5]`, ``},
		{`["c","isi"]`, `["c","isi"]`},
		{`["b",0,1]`, `["m",0.5,0.5] ["b",0,1]`},
		{`["b",0,0]`, `["b",0,0]`},
		{`["m",0.5,0.5]`, ``},
		{`["m",0.6,0.5]`, `["m",0.6,0.5]`},
		{`["k","KeyA",1]`, `["k","KeyA",1]`},
		{`["m",0.6,0.5]`, ``},
		{`["rel"]`, `["rel"]`},
		{`["w",0,-120]`, `["m",0.6,0.5] ["w",0,-120]`},
	} {
		m, _ := input.ParseInputMsg([]byte(x.msg))
		now, _ := u.Take(m, []byte(x.msg))
		if got := string(bytes.Join(now, []byte(" "))); got != x.now {
			t.Errorf("%s: disuntikkan %q, seharusnya %q", x.msg, got, x.now)
		}
	}
}

// run menerapkan perubahan tanpa menunggu tick, dari satu goroutine, memeriksa tiap tick apakah sesinya ditinggal, dan
// berhenti saat tick ditutup.
func TestAwakeRun(t *testing.T) {
	a := newAwakeState()
	start := time.Now()
	var passed atomic.Int64
	a.now = func() time.Time { return start.Add(time.Duration(passed.Load())) }
	told := make(chan bool, 10)
	got := make(chan uint32, 10)
	tick := make(chan time.Time)
	stopped := make(chan struct{})
	go func() { a.run(tick, func(f uint32) error { got <- f; return nil }); close(stopped) }()
	want := func(f uint32) {
		t.Helper()
		select {
		case g := <-got:
			if g != f {
				t.Fatalf("diminta %#x, seharusnya %#x", g, f)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("tidak ada permintaan %#x", f)
		}
	}
	a.Open("layar", AwakeFull, func(on bool) { told <- on })
	a.Ready("layar")
	want(EsContinuous | EsSystemRequired | EsDisplayRequired)
	tick <- time.Now()
	want(EsSystemRequired | EsDisplayRequired)
	a.Renew()
	want(EsContinuous)
	want(EsContinuous | EsSystemRequired | EsDisplayRequired)
	passed.Store(int64(awayAfter)) // tidak ada kabar apa pun: hanya tick yang bisa mengetahuinya
	tick <- time.Now()
	want(EsContinuous | EsSystemRequired)
	want(EsSystemRequired)
	select {
	case on := <-told:
		if !on {
			t.Error("pengontrol dikabari sesinya dipakai, padahal ditinggal")
		}
	case <-time.After(3 * time.Second):
		t.Error("pengontrol tidak dikabari bahwa sesinya ditinggal")
	}
	a.Close("layar")
	want(EsContinuous)
	close(tick)
	<-stopped
}

// Penjaga: setiap tempat yang mendaftarkan sesi di host ikut menjaga PC menyala, dan satu-satunya tempat yang
// menghapusnya juga melepas. Kodenya khusus Windows, jadi di Linux diperiksa dari sumbernya.
func TestEverySessionKeepsAwake(t *testing.T) {
	read := func(f string) string {
		b, err := testkit.ReadRepo(f)
		if err != nil {
			t.Fatal(err)
		}
		return strings.ReplaceAll(string(b), "\r\n", "\n") // salinan kerja di Windows bisa berakhiran baris CRLF
	}
	host, term := read("host_windows.go"), read("term_windows.go")
	// Sesi masuk tabel hanya lewat AddSession (account_windows.go), yang bisa menolaknya bila kunci akunnya sudah dicabut.
	// Tiap pemanggilnya menjaga PC menyala begitu sesinya diterima, dan tidak ada yang mengisi tabel itu langsung.
	add := regexp.MustCompile(`h\.AddSession\(s\)`)
	tracked := regexp.MustCompile(`if !h\.AddSession\(s\) \{\n\s*return nil\n\s*\}\n\s*trackAwake\(s\)\n`)
	direct := regexp.MustCompile(`h\.Sessions\[[\w.]+\] = `)
	for f, src := range map[string]string{"host_windows.go": host, "term_windows.go": term} {
		if n, m := len(add.FindAllString(src, -1)), len(tracked.FindAllString(src, -1)); n != 1 || m != n {
			t.Errorf("%s: %d sesi didaftarkan, %d yang menjaga PC menyala", f, n, m)
		}
		if n := len(direct.FindAllString(src, -1)); n != 0 {
			t.Errorf("%s: %d tempat mengisi tabel sesi tanpa lewat addSession", f, n)
		}
	}
	if n := len(direct.FindAllString(read("account_windows.go"), -1)); n != 1 {
		t.Errorf("account_windows.go: tabel sesi diisi di %d tempat, seharusnya hanya di addSession", n)
	}
	if n := len(regexp.MustCompile(`delete\(h\.Sessions, s\.Sid\)\n\s*\}\n[^}]*power\.Awake\.Close\(s\.Sid\)`).FindAllString(host, -1)); n != 1 {
		t.Errorf("host_windows.go: Session.Close tidak melepas permintaan daya")
	}
	// Tiap input sesi layar dihitung sebagai pemakaian lewat satu pintu, dan layar hanya dibangunkan lewat WakeScreen, yang
	// mencatatnya sebagai gerakan buatan. Pengaturannya sampai ke host SYSTEM lewat host.json dengan nama yang sama.
	// Sesi yang dibuka selagi PC-nya ditinggal dikabari begitu kanalnya terbuka, dan tidak membangunkan layar.
	for _, x := range []struct{ f, want string }{
		{"host_windows.go", `s\.Input\.OnUse = func\(\) \{ power\.Awake\.Input\(sid\) \}`},
		{"host_windows.go", `ctrl\.OnOpen\(func\(\) \{\n\s*s\.sendInfo\(\)\n\s*power\.Awake\.Ready\(sid\)\n`},
		{"host_windows.go", `if power\.Awake\.Wakes\(m\.SID\) \{\n\s*go power\.WakeScreen\(\)\n`},
		{"host_windows.go", `power\.WakeScreen\(\)`},
		{"power_windows.go", `Awake\.idle, Awake\.wake = winapi\.IdleFor, WakeScreen`},
		{"power_windows.go", `power\.Awake\.Open\(s\.Sid, kind, s\.sayAway\)`},
		// kabarnya sampai ke jendela sesi dengan nama dan arti yang sama, dan gambarnya dimulai lagi begitu dipakai
		{"power_windows.go", `(?s)\) sayAway\(on bool\) \{\n\s*s\.send\(map\[string\]any\{"t": "away", "on": on\}\)\n\s*if !on \{[^}]*\n\s*time\.AfterFunc\(time\.Second, s\.Media\.Revive\)\n`},
		{"web/app.js", `case 'away': return onAway\(m\);`},
		{"web/app.js", `\$\('#awayNote'\)\.hidden = !m\.on;`},
		{"power_windows.go", `(?s)Alone: func\(on bool\) \{[^}]*on = on && h\.Cfg\.WakeLAN\n[^}]*power\.Awake\.SetAlone\(on\)\n`},
		// perintah Sleep di Modern Standby (juga di host SYSTEM): sesinya diakhiri, lalu pengaturannya dilepas
		{"power_windows.go", `(?s)wake\.BeforeScreenSleep = func\(\) \{[^}]*w\.Suspend\(\)\n\s*if !power\.Awake\.Rest\(`},
		{"config.go", "HoldScreen +bool +`json:\"holdScreen,omitempty\"`"},
		{"unattended_windows.go", "(?s)HoldScreen +bool +`json:\"holdScreen,omitempty\"`.*HoldScreen: c\\.HoldScreen"},
		// "Jaga PC tetap menyala" juga, supaya berlaku di layar login dan sesudah aplikasinya ditutup
		{"config.go", "KeepAwake +bool +`json:\"keepAwake,omitempty\"`"},
		{"unattended_windows.go", "(?s)KeepAwake +bool +`json:\"keepAwake,omitempty\"`.*KeepAwake: c\\.KeepAwake"},
	} {
		if n := len(regexp.MustCompile(x.want).FindAllString(read(x.f), -1)); n != 1 {
			t.Errorf("%s: %q ada %d kali, seharusnya sekali", x.f, x.want, n)
		}
	}
	if strings.Contains(host, "winapi\\.WakeDisplay()") {
		t.Error("host_windows.go: layar dibangunkan tanpa lewat wakeScreen")
	}
	// StartHost menjalankan ini semua tanpa syarat (indentasi satu tab), jadi juga di host SYSTEM dan host tanpa jendela
	start := regexp.MustCompile(`(?s)\nfunc StartHost\(.*?\n}\n`).FindString(host)
	for _, call := range []string{"go power.KeepAwakeLoop()", "power.Awake.Set(cfg.KeepAwake)", "power.Awake.SetHold(cfg.HoldScreen)", "h.watchPower()"} {
		if strings.Count(start, call) != 1 || strings.Count(start, "\n\t"+call+"\n") != 1 {
			t.Errorf("host_windows.go: startHost harus menjalankan %s tepat sekali dan tanpa syarat", call)
		}
	}
}

package power

import (
	"encoding/json"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"fargrip/internal/config"
	"fargrip/internal/input"
	"fargrip/internal/media"
	"fargrip/internal/winapi"
)

// Windows menerima permintaan daya yang disusun execState: tiap panggilan mengembalikan keadaan thread sebelumnya.
func TestApplyExecState(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	call := func(f uint32) uint32 { r, _, _ := procSetThreadExecState.Call(uintptr(f)); return uint32(r) }
	call(EsContinuous)
	defer call(EsContinuous)
	prev := EsContinuous
	for _, f := range []uint32{execState(false, 1, 0), execState(false, 2, 1), execState(true, 0, 0), execState(false, 0, 0)} {
		if got := call(f); got&^EsContinuous != prev&^EsContinuous || got == 0 {
			t.Fatalf("sebelum %#x: keadaan thread %#x, seharusnya %#x", f, got, prev)
		}
		prev = f
	}
}

func TestSuspendNotifyRegister(t *testing.T) {
	stop, err := OnSuspendResume(func(uint32) {})
	if err != nil {
		t.Fatal(err)
	}
	if err := stop(); err != nil {
		t.Fatalf("berhenti mendengarkan: %v", err)
	}
}

// Input sesi yang boleh mengendalikan dihitung sebagai pemakaian lewat semua jalurnya (agen, layar aman, kombinasi
// tombol); isi clipboard dan sesi lihat saja tidak.
func TestInputCountsAsUse(t *testing.T) {
	uses := 0
	in := input.NewInput(nil, func(string) {})
	in.Virt = true
	in.OnUse = func() { uses++ }
	in.ViaAgent = func([]byte) bool { return true }
	step := func(name string, want int, f func()) {
		t.Helper()
		uses = 0
		if f(); uses != want {
			t.Errorf("%s: %d pemakaian, seharusnya %d", name, uses, want)
		}
	}
	step("posisi pertama", 0, func() { in.Handle([]byte(`["m",0.4,0.5]`)) })
	step("gerakan mouse", 1, func() { in.Handle([]byte(`["m",0.5,0.5]`)) })
	step("posisi yang sama", 0, func() { in.Handle([]byte(`["m",0.5,0.5]`)) })
	step("clipboard", 0, func() { in.Handle([]byte(`["c","teks"]`)) })
	step("kombinasi tombol", 1, func() { in.Combo([]string{"MetaLeft"}) })
	in.Fwd = func([]byte) bool { return true }
	step("layar aman / host SYSTEM", 1, func() { in.Handle([]byte(`["k","KeyA",1]`)) })
	in.ViewOnly.Store(true)
	step("lihat saja", 0, func() { in.Handle([]byte(`["k","KeyA",1]`)); in.Combo([]string{"MetaLeft"}) })
}

// Posisi pertama tidak sampai ke Windows, yang akan mencatatnya sebagai orang di depan PC; klik sesudahnya tetap jatuh di
// posisi itu. Berlaku juga di host SYSTEM / layar aman (fwd).
func TestInputHoldsUnusedPosition(t *testing.T) {
	for _, secure := range []bool{false, true} {
		var sent []string
		rec := func(d []byte) bool { sent = append(sent, string(d)); return true }
		in := input.NewInput(nil, nil)
		in.Virt = true
		in.OnUse = func() {}
		in.ViaAgent = rec
		want := `["M",32767,16383] ["b",0,1]`
		if secure {
			in.Fwd, want = rec, `["m",0.5,0.25] ["b",0,1]`
		}
		in.Handle([]byte(`["m",0.5,0.25]`))
		if len(sent) != 0 {
			t.Errorf("fwd %v: posisi pertama disuntikkan: %v", secure, sent)
		}
		in.Handle([]byte(`["b",0,1]`))
		if got := strings.Join(sent, " "); got != want {
			t.Errorf("fwd %v: disuntikkan %s, seharusnya %s", secure, got, want)
		}
	}
}

// Membangunkan layar menggerakkan mouse lewat Windows; catatan "terakhir disentuh" Windows ikut berubah, tapi itu bukan
// orang di depan PC.
func TestWakeIsNotLocalUse(t *testing.T) {
	a := newAwakeState()
	a.idle = winapi.IdleFor
	start := time.Now()
	a.waking(winapi.WakeDisplay)
	time.Sleep(100 * time.Millisecond)
	if winapi.IdleFor() > time.Since(start)+wakeSlack {
		t.Skip("gerakan mouse buatan tidak tercatat di mesin ini (tanpa desktop)")
	}
	a.local()
	if a.used.After(start.Add(-wakeSlack)) {
		t.Errorf("gerakan mouse buatan dihitung sebagai orang di depan PC: %v setelah mulai", a.used.Sub(start))
	}
}

// Setelah layar menyala lagi encoder dimulai sekarang juga, walau percobaan yang gagal baru saja, dan jeda cobanya dihitung
// dari awal. Dua sesi yang kembali bersamaan memulainya sekali.
func TestMediaRevive(t *testing.T) {
	m := &media.Media{Ffmpeg: filepath.Join(t.TempDir(), "tidak-ada.exe"), EncoderName: "libx264", Users: 2, Fails: 9, StartedAt: time.Now()}
	defer func() { m.Mu.Lock(); m.Users = 0; m.StopLocked(); m.Mu.Unlock() }()
	gen := m.Gen.Load()
	m.RequestKeyframe(false)
	if m.Gen.Load() != gen {
		t.Fatal("RequestKeyframe memulai encoder yang baru saja dimulai")
	}
	m.Revive()
	m.Mu.Lock()
	fails := m.Fails // start ke berkas yang tidak ada gagal sekali
	m.Mu.Unlock()
	if m.Gen.Load() == gen || fails != 1 {
		t.Errorf("encoder tidak dimulai lagi dari awal: gen %d -> %d, gagal %d", gen, m.Gen.Load(), fails)
	}
	gen = m.Gen.Load()
	if m.Revive(); m.Gen.Load() != gen {
		t.Error("sesi kedua yang kembali memulai encoder sekali lagi")
	}
}

// Pengaturan "sesi ditinggal" dan "Jaga PC tetap menyala" sampai ke host SYSTEM: aplikasi -> host.json -> config yang dibaca
// host itu.
func TestAwakeSettingsReachSystemHost(t *testing.T) {
	for _, want := range []config.Config{{}, {HoldScreen: true}, {KeepAwake: true}} {
		b, err := json.Marshal(config.SyncedFrom(&want))
		if err != nil {
			t.Fatal(err)
		}
		var c config.Config
		if err := json.Unmarshal(b, &c); err != nil || c.HoldScreen != want.HoldScreen || c.KeepAwake != want.KeepAwake {
			t.Errorf("HoldScreen %v, KeepAwake %v dibaca host SYSTEM sebagai %v, %v (%v)", want.HoldScreen, want.KeepAwake, c.HoldScreen, c.KeepAwake, err)
		}
	}
}

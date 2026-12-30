package privacy

import (
	"slices"
	"strings"
	"testing"
	"time"

	"fargrip/internal/input"
)

func TestGuardKeys(t *testing.T) {
	g := newGuardState()
	press := func(vk uint32, down, injected, wantBlock, wantKill bool) {
		t.Helper()
		if block, kill := g.key(vk, down, injected); block != wantBlock || kill != wantKill {
			t.Errorf("tombol %#x tekan=%v suntikan=%v: telan %v, darurat %v", vk, down, injected, block, kill)
		}
	}
	press(0x41, true, true, false, false) // dari pengontrol: lewat
	press(0x41, false, true, false, false)
	press(0x41, false, false, false, false) // sudah ditahan sebelum mode privasi: lepasnya lewat, tidak tersangkut
	press(0x41, true, false, true, false)
	press(0x41, true, false, true, false) // berulang selama ditahan
	press(0x41, false, true, false, false)
	press(0x41, false, false, true, false)
	press(0x41, false, false, false, false)
}

func TestGuardEmergencyShortcut(t *testing.T) {
	for _, mods := range [][3]uint32{{VkLCtrl, VkLAlt, VkLShift}, {vkRCtrl, vkRAlt, vkRShift}, {vkCtrl, vkAlt, vkShift}} {
		g := newGuardState()
		for i, m := range mods {
			if block, kill := g.key(VkF12, true, false); !block || kill {
				t.Errorf("%d pengubah saja sudah dianggap pintasan darurat", i)
			}
			g.key(VkF12, false, false)
			g.key(m, true, false)
		}
		if _, kill := g.key(VkF12, true, true); kill {
			t.Error("F12 suntikan dianggap ditekan orang di depan PC")
		}
		if block, kill := g.key(VkF12, true, false); !block || !kill {
			t.Errorf("pintasan darurat tidak dikenali: telan %v, darurat %v", block, kill)
		}
		g.key(mods[1], false, false)
		if _, kill := g.key(VkF12, true, false); kill {
			t.Error("Alt sudah dilepas, masih dianggap pintasan darurat")
		}
	}
}

func TestGuardMouse(t *testing.T) {
	const x1, x2 = 1 << 16, 2 << 16
	g := newGuardState()
	for i, c := range []struct {
		msg, data       uint32
		injected, block bool
	}{
		{0x0200, 0, false, true}, {0x0200, 0, true, false}, // gerak
		{0x020A, 120 << 16, false, true}, {0x020E, 120 << 16, false, true}, {0x020A, 120 << 16, true, false}, // roda
		{0x0202, 0, false, false}, // lepas kiri, ditekan sebelum mode privasi
		{0x0201, 0, true, false}, {0x0202, 0, true, false},
		{0x0201, 0, false, true}, {0x0205, 0, false, false}, {0x0202, 0, true, false}, {0x0202, 0, false, true}, {0x0202, 0, false, false},
		{0x0204, 0, false, true}, {0x0205, 0, false, true},
		{0x0207, 0, false, true}, {0x0208, 0, false, true},
		{0x020B, x1, false, true}, {0x020C, x2, false, false}, {0x020C, x1, false, true},
	} {
		if got := g.mouse(c.msg, c.data, c.injected); got != c.block {
			t.Errorf("langkah %d (%#x): telan %v", i, c.msg, got)
		}
	}
}

// Tombol yang ditahan orang di depan PC sejak sebelum mode privasi menyala terus berulang selama ditahan. Ulangannya
// ditelan, lepasnya sampai ke Windows: kalau tidak, Shift tersangkut dan mengubah tiap klik dari pengontrol.
func TestGuardHeldBefore(t *testing.T) {
	windowsDown := map[uint32]bool{1: true, vkShift: true, vkCtrl: true, vkAlt: true, VkLShift: true, VkLCtrl: true, VkLAlt: true}
	g := newGuardState()
	g.hold(func(vk uint32) bool { return windowsDown[vk] })
	for range 3 {
		if block, _ := g.key(VkLShift, true, false); !block {
			t.Fatal("ulangan tombol yang ditahan tidak ditelan")
		}
	}
	if _, kill := g.key(VkF12, true, false); !kill {
		t.Error("pengubah yang ditahan sejak sebelumnya tidak dihitung untuk pintasan darurat")
	}
	for _, vk := range []uint32{VkLShift, VkLCtrl, VkLAlt} {
		if block, _ := g.key(vk, false, false); block {
			t.Errorf("lepasnya tombol %#x ditelan: tersangkut di Windows", vk)
		}
	}
	if _, kill := g.key(VkF12, true, false); kill {
		t.Error("semua pengubah sudah dilepas, F12 saja masih dianggap pintasan darurat")
	}
	// tekanan berikutnya seperti biasa: tekan dan lepas ditelan
	g.key(VkLShift, true, false)
	if block, _ := g.key(VkLShift, false, false); !block {
		t.Error("lepasnya tekanan yang ditelan tidak ditelan")
	}
	// dilepas pengontrol lebih dulu: bagi Windows sudah lepas, jadi yang fisik ditelan seluruhnya
	g = newGuardState()
	g.hold(func(vk uint32) bool { return vk == 0x41 })
	g.key(0x41, false, true)
	g.key(0x41, true, false)
	if block, _ := g.key(0x41, false, false); !block {
		t.Error("tombol yang sudah dilepas pengontrol masih dianggap ditahan")
	}
}

// Blokir input dimatikan: pintasan darurat tetap dikenali dan tidak ada yang ditelan. Setelannya boleh berganti selagi tombol ditahan.
func TestGuardWatchOnly(t *testing.T) {
	g := newGuardState()
	g.Watch.Store(true)
	var kill bool
	for _, vk := range []uint32{VkLCtrl, VkLAlt, VkLShift, VkF12} {
		var block bool
		if block, kill = g.key(vk, true, false); block {
			t.Errorf("tombol %#x ditelan padahal blokir input dimatikan", vk)
		}
	}
	if !kill {
		t.Error("pintasan darurat tidak dikenali")
	}
	if g.mouse(0x0200, 0, false) || g.mouse(0x0201, 0, false) {
		t.Error("mouse ditelan padahal blokir input dimatikan")
	}
	g.Watch.Store(false) // blokir dinyalakan selagi Shift dan tombol kiri mouse ditahan
	g.key(VkLShift, true, false)
	if block, _ := g.key(VkLShift, false, false); block {
		t.Error("Shift yang ditekan sebelum blokir dinyalakan tersangkut")
	}
	if g.mouse(0x0202, 0, false) {
		t.Error("tombol mouse yang ditekan sebelum blokir dinyalakan tersangkut")
	}
}

// Pengontrol melepas Ctrl, Alt, dan Shift terus-menerus dengan input suntikan selagi orang di depan PC menekan pintasan
// darurat, juga bila tombolnya sudah ditahan sebelum penjaga dipasang.
func TestGuardIgnoresInjectedReleases(t *testing.T) {
	for _, watch := range []bool{false, true} {
		for _, before := range []bool{false, true} {
			g := newGuardState()
			g.Watch.Store(watch)
			mods := []uint32{VkLCtrl, VkLAlt, VkLShift}
			spam := func() {
				for _, vk := range []uint32{vkCtrl, vkAlt, vkShift, VkLCtrl, VkLAlt, VkLShift, vkRCtrl, vkRAlt, vkRShift} {
					if block, kill := g.key(vk, false, true); block || kill {
						t.Fatalf("pelepasan suntikan %#x: telan %v, darurat %v", vk, block, kill)
					}
				}
			}
			if before {
				g.hold(func(vk uint32) bool { return slices.Contains(mods, vk) })
			}
			spam()
			for _, vk := range mods {
				if !before {
					g.key(vk, true, false)
				}
				spam()
			}
			if _, kill := g.key(VkF12, true, false); !kill {
				t.Errorf("mengawasi saja %v, ditahan sejak sebelumnya %v: pintasan darurat dilumpuhkan input suntikan", watch, before)
			}
			// tekanan suntikan tidak menggantikan tombol yang sudah dilepas orangnya
			g.key(VkLAlt, false, false)
			g.key(VkLAlt, true, true)
			if _, kill := g.key(VkF12, true, false); kill {
				t.Errorf("mengawasi saja %v: Alt suntikan dianggap ditahan orang di depan PC", watch)
			}
		}
	}
}

// Yang dihitung menyentuh PC-nya: tombol mouse yang ditekan dan rodanya. Gerak dan lepasnya tombol tidak.
func TestMouseTouch(t *testing.T) {
	want := map[uint32]bool{0x0201: true, 0x0204: true, 0x0207: true, 0x020A: true, 0x020B: true, 0x020E: true}
	for msg := uint32(0x0200); msg < 0x0210; msg++ {
		if mouseTouch(msg) != want[msg] {
			t.Errorf("pesan %#x: %v", msg, !want[msg])
		}
	}
}

// Pengontrol mematikan dan menyalakan mode privasi berulang-ulang selagi orang di depan PC menekan pintasan darurat, sambil
// "melepas" tombolnya dengan input suntikan. Catatan tombolnya ikut ke layar privasi berikutnya, juga untuk tombol yang
// ditekan selagi layarnya sedang terbuka.
func TestGuardKeepsRecordAcrossWindows(t *testing.T) {
	mods := []uint32{VkLCtrl, VkLAlt, VkLShift}
	for _, watch := range []bool{false, true} {
		for gap := range len(mods) + 2 { // tombol ke-gap ditekan selagi layarnya terbuka; 4 = tidak ada
			keep := guardKeep[*guardState]{after: func(time.Duration, func()) {}}
			windows := map[uint32]bool{}
			start := func() *guardState { // seperti StartInputGuard
				g, ok := keep.Take()
				if !ok {
					g = newGuardState()
					g.hold(func(vk uint32) bool { return windows[vk] })
				}
				g.Watch.Store(watch)
				return g
			}
			g, killed := start(), false
			for i, vk := range append(mods, VkF12) {
				if i == gap {
					g.Watch.Store(true)
				}
				block, kill := g.key(vk, true, false)
				windows[vk], killed = !block, killed || kill
				for _, m := range mods {
					g.key(m, false, true)
					windows[m] = false
				}
				g.Watch.Store(true) // layarnya ditutup, lalu dibuka lagi
				keep.put(g, func() {})
				g = start()
			}
			if !killed {
				t.Errorf("mengawasi saja %v, tombol ke-%d di antara dua layar: pintasan darurat tidak dikenali", watch, gap)
			}
		}
	}
}

// Penjaga yang tidak dipakai lagi berhenti setelah guardLinger; yang sudah diambil, atau disimpan lagi sesudahnya, tidak
// dihentikan oleh batas waktu yang lama.
func TestGuardKeepStops(t *testing.T) {
	var timers []func()
	k := guardKeep[int]{after: func(d time.Duration, f func()) {
		if d != guardLinger {
			t.Errorf("batas waktu %v", d)
		}
		timers = append(timers, f)
	}}
	stopped := 0
	stop := func() { stopped++ }
	k.put(1, stop)
	if g, ok := k.Take(); !ok || g != 1 {
		t.Fatalf("diambil %v %v", g, ok)
	}
	if _, ok := k.Take(); ok {
		t.Fatal("satu penjaga diambil dua kali")
	}
	timers[0]()
	k.put(1, stop)
	if timers[0](); stopped != 0 {
		t.Fatal("dihentikan oleh batas waktu yang lama")
	}
	timers[1]()
	if _, ok := k.Take(); ok || stopped != 1 {
		t.Fatalf("setelah batas waktunya: masih ada %v, dihentikan %d kali", ok, stopped)
	}
}

// F12 dan pengubah yang disuntikkan pengontrol tidak pernah dianggap pintasan orang di depan PC, dan tidak menghalangi
// pintasannya yang terlihat penjaga.
func TestGuardShortcutAfterInjectedF12(t *testing.T) {
	g := newGuardState()
	tap := func() {
		t.Helper()
		for _, down := range []bool{true, false} {
			if block, kill := g.key(VkF12, down, true); block || kill {
				t.Fatalf("F12 suntikan (tekan %v): telan %v, darurat %v", down, block, kill)
			}
		}
	}
	for _, vk := range []uint32{VkLCtrl, VkLAlt, VkLShift} {
		tap()
		g.key(vk, true, true)
		tap()
		g.key(vk, true, false)
	}
	tap()
	if _, kill := g.key(VkF12, true, false); !kill {
		t.Error("pintasan fisik setelah F12 suntikan tidak dikenali")
	}
}

// Catatan host tentang tombol yang dikirim sesinya: F12 hanya melengkapi pintasannya bila saat dikirim ketiga pengubah
// ditahan sesi-sesi itu sendiri, tanpa tombol Windows.
func TestSentShortcut(t *testing.T) {
	for _, c := range []struct {
		what, keys string // "-" = dilepas, "x" = semuanya dilepas
		want       bool
	}{
		{"F12 saja", "F12", false},
		{"lengkap", "ControlLeft AltLeft ShiftLeft F12", true},
		{"sisi kanan", "ShiftRight ControlRight AltRight F12", true},
		{"F12 diulang selama ditahan", "ControlLeft AltLeft ShiftLeft F12 F12", true},
		{"F12 dilepas", "ControlLeft AltLeft ShiftLeft F12 -F12", false},
		{"tanpa Ctrl", "AltLeft ShiftLeft F12", false},
		{"tanpa Alt", "ControlLeft ShiftLeft F12", false},
		{"tanpa Shift", "ControlLeft AltLeft F12", false},
		{"sudah dilepas", "ControlLeft AltLeft ShiftLeft -AltLeft F12", false},
		{"sisi lainnya masih ditahan", "ControlLeft AltLeft ShiftLeft ShiftRight -ShiftLeft F12", true},
		{"dengan tombol Windows", "MetaRight ControlLeft AltLeft ShiftLeft F12", false},
		{"tombol Windows sudah dilepas", "MetaLeft -MetaLeft ControlLeft AltLeft ShiftLeft F12", true},
		{"sesi berakhir", "ControlLeft AltLeft ShiftLeft x F12", false},
		{"tombol lain", "ControlLeft AltLeft ShiftLeft F11", false},
	} {
		var k input.SentKeys
		got := false
		for _, code := range strings.Fields(c.keys) {
			if code == "x" {
				k.Clear()
				continue
			}
			up := strings.HasPrefix(code, "-")
			got = k.Key(strings.TrimPrefix(code, "-"), !up)
		}
		if got != c.want {
			t.Errorf("%s: %v, harusnya %v", c.what, got, c.want)
		}
	}
}

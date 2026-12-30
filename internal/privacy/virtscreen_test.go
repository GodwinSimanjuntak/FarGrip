package privacy

import (
	"encoding/xml"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"fargrip/internal/testkit"
)

// fakeVirt = layar virtual dan susunan layar tiruan.
type fakeVirt struct {
	mons  *fakeMons
	log   []string
	needs string // yang belum ada
	bad   error  // open gagal
	stuck int    // sebanyak ini monitor asli tidak mau lepas
	slow  int    // sebanyak ini percobaan pertama gagal
	lock  bool   // Windows sedang terkunci
	seen  bool   // dan itu sudah terlihat waktu dibuka, bukan baru sesudahnya
	gone  int    // sebanyak ini layar virtualnya hilang begitu dipakai
	up    bool
	on    int // monitor asli yang menyala
	late  int // sebanyak ini monitor yang baru dilepas dinyalakan lagi oleh Windows, sesudah terlihat mati
}

func (v *fakeVirt) need() string { return v.needs }
func (v *fakeVirt) open() error {
	v.log = append(v.log, "buka")
	if v.bad != nil {
		return v.bad
	}
	if v.lock && v.seen {
		return errVirtLater
	}
	v.up, v.on = true, len(v.mons.mons)
	return nil
}
func (v *fakeVirt) lit() (n, all int, err error) {
	if v.gone > 0 {
		v.gone--
		v.up = false
	}
	if !v.up {
		return 0, 0, errVirtGone
	}
	n = v.on
	if n == 0 && v.late > 0 {
		v.late--
		v.on = len(v.mons.mons)
	}
	return n, len(v.mons.mons), nil
}
func (v *fakeVirt) only() error {
	switch {
	case v.lock:
		return errVirtLater
	case v.slow > 0:
		v.slow--
		return errors.New("belum")
	}
	v.log = append(v.log, "lepas")
	v.on = v.stuck
	return nil
}
func (v *fakeVirt) close() { v.up = false; v.log = append(v.log, "tutup") }

func (v *fakeVirt) saw(t *testing.T, when, want string) {
	t.Helper()
	if got := strings.Join(v.log, " "); got != want {
		t.Errorf("%s: %q, harusnya %q", when, got, want)
	}
}

func panel(key string) *fakeMon {
	m := hdmi(key)
	m.Kind = monPanel
	return m
}

func newVirtRun(mons ...*fakeMon) (*darkRun, *fakeVirt) {
	r := newDarkRun(monNote{}, mons...)
	v := &fakeVirt{mons: r.hw}
	r.virt = v
	return r, v
}

// Kapan desktopnya pindah ke layar virtual: hanya bila ada monitor yang tidak bisa dimatikan dengan perintahnya sendiri. Sesudahnya semuanya
// kembali, dan kecerahan yang tidak perlu diubah tidak disentuh.
func TestVirtOnlyWhenNeeded(t *testing.T) {
	for _, c := range []struct {
		name     string
		mons     []*fakeMon
		want     MonReport
		log, ddc string
	}{
		{"semuanya HDMI", []*fakeMon{hdmi("a", 4), hdmi("b", 5)}, MonReport{N: 2, Off: 2}, "", "a D6=4, b D6=4, b D6=5"},
		{"layar laptop", []*fakeMon{panel("a")}, MonReport{N: 1, Off: 1, Virt: true}, "buka lepas", ""},
		{"laptop dan HDMI", []*fakeMon{panel("a"), hdmi("b", 4)}, MonReport{N: 2, Off: 2, Virt: true}, "buka lepas", ""},
		{"HDMI yang tidak menurut", []*fakeMon{hdmi("a")}, MonReport{N: 1, Off: 1, Virt: true}, "buka lepas", "a D6=4, a D6=5, a 10=0"},
	} {
		r, v := newVirtRun(c.mons...)
		if rep, ok := r.step(); !ok || rep != c.want {
			t.Errorf("%s: %+v, harusnya %+v", c.name, rep, c.want)
		}
		v.saw(t, c.name, c.log)
		if got := strings.Join(r.hw.log, ", "); got != c.ddc {
			t.Errorf("%s: perintah ke monitor %q, harusnya %q", c.name, got, c.ddc)
		}
		if r.on(); v.up {
			t.Errorf("%s: layar virtualnya tertinggal", c.name)
		}
		for _, m := range c.mons {
			if m.dark || m.light != 70 {
				t.Errorf("%s: %s tidak kembali: mati %v, kecerahan %d", c.name, m.Key, m.dark, m.light)
			}
		}
	}
}

// Layar virtual yang belum bisa dipakai: monitornya diredupkan seperti sebelumnya, dan pengontrol diberi tahu yang belum ada.
func TestVirtMissing(t *testing.T) {
	for _, c := range []struct{ needs, told string }{{needSetup, needSetup}, {needService, needService}, {needNever, ""}} {
		a := panel("a")
		r, v := newVirtRun(a)
		v.needs = c.needs
		if rep, ok := r.step(); !ok || rep != (MonReport{N: 1, Need: c.told}) || a.light != 0 {
			t.Errorf("%s: %+v, kecerahan %d", c.needs, rep, a.light)
		}
		v.saw(t, c.needs, "")
		v.needs = "" // baru dipasang: percobaan berikutnya memakainya
		if rep, _ := r.step(); rep != (MonReport{N: 1, Off: 1, Virt: true}) {
			t.Errorf("%s, sesudah ada: %+v", c.needs, rep)
		}
		if r.on(); a.light != 70 || v.up {
			t.Errorf("%s: kecerahannya %d, layar virtual %v", c.needs, a.light, v.up)
		}
	}
	r, _ := newVirtRun(hdmi("a", 4))
	r.virt.(*fakeVirt).needs = needSetup
	if rep, _ := r.step(); rep != (MonReport{N: 1, Off: 1}) {
		t.Errorf("monitor yang menurut: %+v", rep)
	}
}

// Yang tidak jalan di PC itu tidak dicoba terus, dan selalu mengembalikan semuanya.
func TestVirtFails(t *testing.T) {
	for name, c := range map[string]struct {
		set  func(*fakeVirt)
		want MonReport
		log  string
	}{
		"tidak bisa dibuat":         {func(v *fakeVirt) { v.bad = errors.New("x") }, MonReport{N: 1}, "buka tutup"},
		"monitornya tidak lepas":    {func(v *fakeVirt) { v.stuck = 1 }, MonReport{N: 1}, "buka lepas lepas lepas lepas tutup"},
		"terlambat":                 {func(v *fakeVirt) { v.slow = virtTries - 1 }, MonReport{N: 1, Off: 1, Virt: true}, "buka lepas"},
		"disusun ulang Windows":     {func(v *fakeVirt) { v.late = 1 }, MonReport{N: 1, Off: 1, Virt: true}, "buka lepas lepas"},
		"hilang sekali":             {func(v *fakeVirt) { v.gone = 1 }, MonReport{N: 1, Off: 1, Virt: true}, "buka tutup buka lepas"},
		"selalu hilang":             {func(v *fakeVirt) { v.gone = 99 }, MonReport{N: 1}, "buka tutup buka tutup"},
		"satu dari dua tidak lepas": {func(v *fakeVirt) { v.mons.mons = append(v.mons.mons, panel("b")); v.stuck = 1 }, MonReport{N: 2, Off: 1, Virt: true}, "buka lepas lepas lepas lepas"},
	} {
		r, v := newVirtRun(panel("a"))
		c.set(v)
		if rep, ok := r.step(); !ok || rep != c.want {
			t.Errorf("%s: %+v, harusnya %+v", name, rep, c.want)
		}
		v.saw(t, name, c.log)
		if r.moved != c.want.Virt || c.want.Virt && v.gone == 0 && name != "hilang sekali" && r.backs != 0 {
			t.Errorf("%s: dianggap pindah %v, terganggu %d kali", name, r.moved, r.backs)
		}
	}
	r, v := newVirtRun(panel("a"))
	v.bad = errors.New("x")
	for range 5 {
		r.step()
	}
	v.saw(t, "dicoba berulang", "buka tutup")
	r, v = newVirtRun(panel("a"))
	v.gone = 1000
	for range 5 * virtBacks {
		r.step()
	}
	v.saw(t, "selalu hilang, berulang", strings.TrimSpace(strings.Repeat("buka tutup ", virtBacks+1)))
	// PC yang sedang terkunci menolak sementara: dicoba sekali saja, dan begitu dibuka monitornya dimatikan
	for _, seen := range []bool{true, false} {
		r, v = newVirtRun(panel("a"))
		v.lock, v.seen = true, seen
		if rep, _ := r.step(); rep != (MonReport{N: 1, Need: needUnlock}) || r.shy || v.up {
			t.Errorf("terkunci (terlihat %v): %+v, menyerah %v, tertinggal %v", seen, rep, r.shy, v.up)
		}
		v.saw(t, "terkunci", "buka tutup")
		v.lock = false
		if rep, _ := r.step(); rep != (MonReport{N: 1, Off: 1, Virt: true}) {
			t.Errorf("sesudah dibuka: %+v", rep)
		}
	}
}

// Layar virtual yang hilang selagi dipakai, mis. layanannya dimulai ulang, dibuat lagi; yang terus hilang akhirnya ditinggalkan.
func TestVirtComesBack(t *testing.T) {
	r, v := newVirtRun(panel("a"))
	r.step()
	lose := func() MonReport { v.up = false; v.log = nil; rep, _ := r.step(); return rep }
	for i := range 3 * virtBacks {
		r.clock = r.clock.Add(monRested + time.Minute)
		if rep := lose(); !rep.Virt || rep.Off != 1 {
			t.Fatalf("hilang ke-%d: %+v", i+1, rep)
		}
		v.saw(t, "dibuat lagi", "tutup buka lepas")
	}
	r.clock = r.clock.Add(monRested + time.Minute)
	for range virtBacks {
		if rep := lose(); !rep.Virt {
			t.Errorf("terlalu cepat menyerah: %+v", rep)
		}
	}
	if rep := lose(); rep != (MonReport{N: 1}) || !r.shy {
		t.Errorf("yang terus hilang: %+v", rep)
	}
}

// Monitor asli yang menyala lagi sendiri, mis. karena PC-nya bangun dari tidur, dilepas lagi. Bila program lain terus menyalakannya, layarnya
// tidak berkedip tanpa akhir: monitornya hanya diredupkan.
func TestVirtLitAgain(t *testing.T) {
	a := panel("a")
	r, v := newVirtRun(a)
	r.step()
	again := func() MonReport { v.on = 1; v.log = nil; rep, _ := r.step(); return rep }
	for i := range 3 * virtBacks {
		r.clock = r.clock.Add(monRested + time.Minute)
		if rep := again(); rep != (MonReport{N: 1, Off: 1, Virt: true}) {
			t.Fatalf("menyala lagi ke-%d: %+v", i+1, rep)
		}
		v.saw(t, "dilepas lagi", "lepas")
	}
	v.log = nil
	for range 3 * virtBacks { // layar PC-nya berubah, tetapi monitornya tetap mati
		r.step()
	}
	v.saw(t, "tidak ada yang menyala", "")
	r.clock = r.clock.Add(monRested + time.Minute)
	for range virtBacks {
		if rep := again(); !rep.Virt {
			t.Errorf("terlalu cepat menyerah: %+v", rep)
		}
	}
	if rep := again(); rep != (MonReport{N: 1}) || !r.shy || v.up || a.light != 0 {
		t.Errorf("terus dinyalakan yang lain: %+v, kecerahan %d", rep, a.light)
	}
	v.saw(t, "ditinggalkan", "tutup")
	r.step()
	v.saw(t, "tidak dicoba lagi", "tutup")
}

// Seluruh jalannya pemegang: pindah, dikabari sekali, tetap di sana saat layarnya berubah, mundur bila gambarnya tidak sampai ke sesi, dan
// kembali begitu dilepas.
func TestVirtHold(t *testing.T) {
	a := panel("a")
	r, v := newVirtRun(a)
	poke, blind, gone := make(chan struct{}), make(chan struct{}), make(chan struct{})
	said, done := make(chan MonReport, 4), make(chan struct{})
	go func() {
		defer close(done)
		r.hold(poke, blind, gone, func(m MonReport) { said <- m })
	}()
	if rep := <-said; rep != (MonReport{N: 1, Off: 1, Virt: true}) {
		t.Fatalf("kabar pertama %+v", rep)
	}
	poke <- struct{}{}
	blind <- struct{}{}
	if rep := <-said; rep != (MonReport{N: 1}) {
		t.Fatalf("sesudah gambarnya tidak sampai: %+v", rep)
	}
	blind <- struct{}{} // tidak ada lagi yang ditinggalkan
	close(gone)
	<-done
	v.saw(t, "seluruhnya", "buka lepas tutup")
	if len(said) != 0 || a.light != 70 {
		t.Errorf("%d kabar lagi, kecerahan %d", len(said), a.light)
	}
}

// Setelan drivernya: ukuran dan kartu yang diminta di urutan pertama, dan isi yang aneh dari luar agen tidak pernah sampai ke berkasnya.
func TestVirtSettings(t *testing.T) {
	type set struct {
		Count int    `xml:"monitors>count"`
		GPU   string `xml:"gpu>friendlyname"`
		Res   []struct {
			W  int `xml:"width"`
			H  int `xml:"height"`
			Hz int `xml:"refresh_rate"`
		} `xml:"resolutions>resolution"`
	}
	read := func(m virtMode) (s set) {
		t.Helper()
		if err := xml.Unmarshal(m.settings(), &s); err != nil {
			t.Fatalf("%+v: %v", m, err)
		}
		for i, r := range s.Res {
			if r.Hz != s.Res[0].Hz || slices.Index(s.Res, r) != i {
				t.Errorf("%+v: daftar resolusinya %+v", m, s.Res)
			}
		}
		if s.Count != 1 || len(s.Res) < 5 {
			t.Errorf("%+v: %d layar, %d resolusi", m, s.Count, len(s.Res))
		}
		return s
	}
	s := read(virtMode{1920, 1200, 144, `Intel(R) UHD "Graphics" <620> & teman`})
	if s.Res[0].W != 1920 || s.Res[0].H != 1200 || s.Res[0].Hz != 144 || s.GPU != `Intel(R) UHD "Graphics" <620> & teman` {
		t.Errorf("yang diminta tidak di depan: %+v", s)
	}
	for _, m := range []virtMode{{}, {1, 1, 1, ""}, {-5, 99999, 9999, "a\nb"}, {1920, 1080, 60, strings.Repeat("x", 129)}, {1920, 1080, 60, "\x00"}} {
		if s := read(m); s.Res[0].W != 1920 || s.Res[0].H != 1080 || s.GPU != "default" || s.Res[0].Hz != 60 && s.Res[0].Hz != 240 {
			t.Errorf("%+v menjadi %+v", m, s)
		}
	}
	if m := (virtMode{1367, 769, 59, ""}).fit(); m.W != 1366 || m.H != 768 || m.Hz != 59 {
		t.Errorf("ukuran ganjil: %+v", m)
	}
}

// build.sh menyiapkan persis yang dibaca FarGrip, dan hash rilis drivernya sudah dipatok.
func TestBuildKnowsVirt(t *testing.T) {
	b, err := testkit.ReadRepo("build.sh")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range append([]string{vddVersion + ") want=", "virtscreen.go", "layarembed"}, vddFiles...) {
		if !strings.Contains(string(b), want) {
			t.Errorf("build.sh tidak menyebut %q", want)
		}
	}
	if b, err = testkit.ReadRepo(".gitignore"); err != nil || !strings.Contains(string(b), "\nlayarembed/\n") {
		t.Errorf("drivernya bisa ikut masuk git (%v)", err)
	}
}

// Penjaga: FarGrip yang dimulai selagi Windows terkunci (mis. sesudah Windows Update) tetap punya gambar. Perekam layar pengguna ditolak di
// sana, jadi encoder-nya dipilih sesudah dibuka.
func TestStartWhileLocked(t *testing.T) {
	src := testkit.GoSource(t, "host_windows.go")
	at := -1
	for _, w := range []string{"func (h *Host) initMedia() {", "mediapkg.NewMedia(ff, h.encoderFlag)", "err != nil && agent.OnSecureDesktop()", "mediapkg.NewMedia(ff, \"libx264\")", "go h.pickUnlocked(media)",
		"func (h *Host) pickUnlocked(m *mediapkg.Media) {", "for agent.OnSecureDesktop() {", "m.Repick()"} {
		i := strings.Index(src[at+1:], w)
		if i < 0 {
			t.Fatalf("%q tidak ada, atau urutannya salah", w)
		}
		at += 1 + i
	}
}

// Penjaga: yang bergantung pada Windows. Perangkatnya hanya hidup selama pipa pemintanya terbuka, susunan layarnya tidak pernah disimpan ke
// Windows, pembuat drivernya hanya dipercaya selama memasang, dan pemegang monitornya sungguh memakainya.
func TestVirtWiring(t *testing.T) {
	drv, scr := testkit.GoSource(t, "virtdriver_windows.go"), testkit.GoSource(t, "virtscreen_windows.go")
	for _, c := range []struct {
		src  string
		want []string // berurutan
	}{
		{drv, []string{"done, err := createVirt(m)\n", "\t\tbr.ReadByte() ", "\t\tdone()\n"}},
		{drv, []string{"undo, err := trustVirt(cat)\n", "\tdefer undo()\n", "pnputil(\"/add-driver\""}},
		{drv, []string{"!virtInUse.TryLock(); ", "\t\tdefer virtInUse.Unlock()\n", "createVirt(m)"}},
		{scr, []string{"sdcTemporary = 0x80 | 0x20 | 0x400\n", "setDisplays([]dcPath{path}, []dcMode{mode}, sdcTemporary)", "setDisplays(v.paths, v.modes, sdcTemporary)", "v.made.Close()"}},
		{testkit.GoSource(t, "agent_windows.go"), []string{"\tcase \"layar\":", "\t\tprivacy.AgentScreen(br, f, hello)\n"}},
		{testkit.GoSource(t, "monoff_windows.go"), []string{"serveMonitors(args, &winMonitors{}, &winVirt{make: askVirt})", "\t\tm.virt = virt\n"}},
		{testkit.GoSource(t, "privacy_windows.go"), []string{"func (h *Host) monitorsTold(r privacy.MonReport) {", "\tif r.Virt && !h.virtWatched.Swap(true) {\n\t\tgo h.watchVirt()", "m.BlindFor() > privacy.VirtBlind", "privacy.Monitors.Blind()"}},
		{testkit.GoSource(t, "host_windows.go"), []string{"\tcase \"privsetup\":", "\t\tif !config.SystemMode && !s.Input.ViewOnly.Load() {\n\t\t\tgo s.setupVirt()\n"}},
		{testkit.GoSource(t, "secure_windows.go"), []string{"\t\tif !now {\n\t\t\tprivacy.Monitors.Again()"}},
		{testkit.GoSource(t, "app_windows.go"), []string{"\tcase 0x007E: // WM_DISPLAYCHANGE\n\t\tif w == a.main {", "\t\t\ta.r.Host.ScreensChanged()\n"}},
	} {
		at := -1
		for _, w := range c.want {
			if i := strings.Index(c.src[at+1:], w); i < 0 {
				t.Errorf("%q tidak ada, atau urutannya salah", w)
			} else {
				at += 1 + i
			}
		}
	}
	if strings.Contains(scr, "0x200") {
		t.Error("susunan layarnya disimpan ke Windows (SDC_SAVE_TO_DATABASE)")
	}
	if n := strings.Count(testkit.GoSource(t, "svc_windows.go"), "RemoveVirt()"); n != 2 {
		t.Errorf("drivernya dibuang di %d tempat saat layanan dihapus, harusnya 2", n)
	}
}

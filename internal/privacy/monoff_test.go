package privacy

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"fargrip/internal/testkit"
)

// fakeMon = monitor tiruan.
type fakeMon struct {
	monDev
	light   uint32
	power   uint32          // yang dijawabnya
	obeys   map[uint32]bool // perintah mati yang dituruti
	deaf    bool            // tidak punya DDC/CI
	mute    bool            // tidak menjawab selagi mati, tapi masih mendengar perintah nyala
	numb    bool            // tidak mendengar apa pun selagi mati, sampai sinyalnya terputus sesaat
	liar    bool            // selalu mengaku menyala
	drops   bool            // hilang dari Windows begitu mati
	gone    bool
	dark    bool // keadaan yang sebenarnya
	refresh int
}

type fakeMons struct {
	mons []*fakeMon
	log  []string // perintah yang mengubah sesuatu
	err  error
}

func (f *fakeMons) list() (out []monDev, err error) {
	if f.err != nil {
		return nil, f.err
	}
	for _, m := range f.mons {
		if !m.gone {
			out = append(out, m.monDev)
		}
	}
	return out, nil
}

func (f *fakeMons) find(d monDev) (*fakeMon, error) {
	for _, m := range f.mons {
		if m.Key == d.Key && !m.gone {
			if m.deaf || m.dark && m.numb {
				return nil, errors.New("diam")
			}
			return m, nil
		}
	}
	return nil, errors.New("tidak ada")
}

func (f *fakeMons) get(d monDev, code byte) (uint32, error) {
	m, err := f.find(d)
	switch {
	case err != nil:
		return 0, err
	case m.dark && m.mute:
		return 0, errors.New("tidur")
	case code == vcpLight:
		return m.light, nil
	case m.Kind == monPanel:
		return 0, errors.New("tidak didukung")
	case m.liar:
		return powerOn, nil
	}
	return m.power, nil
}

func (f *fakeMons) set(d monDev, code byte, v uint32) error {
	f.log = append(f.log, fmt.Sprintf("%s %X=%d", d.Key, code, v))
	m, err := f.find(d)
	if err != nil {
		return err
	}
	switch {
	case code == vcpLight:
		m.light = v
	case v == powerOn:
		m.dark, m.power = false, powerOn
	case m.obeys[v]:
		m.dark, m.power, m.gone = true, v, m.drops
	}
	return nil
}

func (f *fakeMons) refresh(d monDev) {
	for _, m := range f.mons {
		if m.Key == d.Key {
			m.refresh++
			m.dark = false
			m.power = powerOn
		}
	}
}

// darkRun = pemegang dengan monitor tiruan: waktunya tidak sungguh berjalan, dan catatannya di note.
type darkRun struct {
	*monDark
	hw     *fakeMons
	disk   monNote
	saves  int
	noSave error
	clock  time.Time
	stop   func() bool // disuruh menyalakannya lagi; nil = tidak
}

func newDarkRun(note monNote, mons ...*fakeMon) *darkRun {
	r := &darkRun{hw: &fakeMons{mons: mons}, disk: note, clock: time.Unix(1e9, 0)}
	r.monDark = newMonDark(r.hw, note, func(n monNote) error {
		if r.noSave != nil {
			return r.noSave
		}
		b, _ := json.Marshal(n) // seperti di disk: tidak ikut berubah sesudahnya
		r.disk = monNote{}
		json.Unmarshal(b, &r.disk)
		r.saves++
		return nil
	}, func(d time.Duration) bool {
		r.clock = r.clock.Add(d)
		return r.stop == nil || !r.stop()
	})
	r.pause = func(d time.Duration) { r.clock = r.clock.Add(d) }
	r.now = func() time.Time { return r.clock }
	return r
}

func hdmi(key string, obeys ...uint32) *fakeMon {
	m := &fakeMon{monDev: monDev{Key: key, Name: key, Kind: monCable}, light: 70, power: powerOn, obeys: map[uint32]bool{}}
	for _, v := range obeys {
		m.obeys[v] = true
	}
	return m
}

// Tiap jenis monitor: apa yang diperintahkan kepadanya, apa yang dikabarkan ke pengontrol, dan semuanya kembali seperti semula.
func TestMonitorsOffAndBack(t *testing.T) {
	kind := func(m *fakeMon, k monKind) *fakeMon { m.Kind = k; return m }
	with := func(m *fakeMon, f func(m *fakeMon)) *fakeMon { f(m); return m }
	for _, c := range []struct {
		name string
		mon  *fakeMon
		off  int    // sungguh mati
		sent string // perintah saat dimatikan
	}{
		{"HDMI", hdmi("a", 4, 5), 1, "a D6=4"},
		{"tidak menjawab selagi mati", with(hdmi("a", 4), func(m *fakeMon) { m.mute = true }), 1, "a D6=4"},
		{"tidak mendengar selagi mati", with(hdmi("a", 4), func(m *fakeMon) { m.numb = true }), 1, "a D6=4"},
		{"hanya mengenal 5, atau bangun sendiri dari 4", hdmi("a", 5), 1, "a D6=4, a D6=5"},
		{"tidak menuruti keduanya", hdmi("a"), 0, "a D6=4, a D6=5, a 10=0"},
		{"mengaku menyala terus", with(hdmi("a", 4), func(m *fakeMon) { m.liar = true }), 0, "a D6=4, a D6=5, a 10=0"},
		{"jawabannya bukan 1 selagi menyala", with(hdmi("a", 4), func(m *fakeMon) { m.power = 0 }), 0, "a 10=0"},
		{"DisplayPort", kind(hdmi("a", 4, 5), monDim), 0, "a 10=0"},
		{"laptop", kind(hdmi("a", 4, 5), monPanel), 0, "a 10=0"},
		{"laptop yang sudah paling redup", with(kind(hdmi("a"), monPanel), func(m *fakeMon) { m.light = 0 }), 0, ""},
		{"tanpa DDC/CI", with(hdmi("a", 4), func(m *fakeMon) { m.deaf = true }), 0, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			light := c.mon.light
			r := newDarkRun(monNote{}, c.mon)
			rep, ok := r.off()
			if want := (MonReport{N: 1, Off: c.off}); !ok || rep != want {
				t.Errorf("kabarnya %+v (%v), harusnya %+v", rep, ok, want)
			}
			if got := strings.Join(r.hw.log, ", "); got != c.sent {
				t.Errorf("perintahnya %q, harusnya %q", got, c.sent)
			}
			if c.sent != "" && len(r.disk.Marks) != 1 {
				t.Errorf("tidak tercatat di disk: %+v", r.disk)
			}
			for _, x := range r.hw.log {
				if c.mon.Kind != monCable && strings.Contains(x, "D6") {
					t.Errorf("disuruh mati: %s", x)
				}
			}
			start := r.clock
			r.on()
			if c.mon.dark || c.mon.light != light || len(r.disk.Marks) != 0 {
				t.Errorf("sesudahnya: mati %v, kecerahan %d (tadinya %d), catatan %+v", c.mon.dark, c.mon.light, light, r.disk)
			}
			if c.mon.numb != (c.mon.refresh > 0) {
				t.Errorf("sinyalnya disegarkan %d kali", c.mon.refresh)
			}
			if d := r.clock.Sub(start); !c.mon.numb && d > 2*time.Second {
				t.Errorf("baru kembali sesudah %v", d)
			}
		})
	}
}

// Beberapa monitor sekaligus: tiap monitor dihitung sendiri.
func TestMonitorsOffMixed(t *testing.T) {
	a, b, c := hdmi("a", 4), hdmi("b"), hdmi("c")
	b.Kind, c.deaf = monPanel, true
	r := newDarkRun(monNote{}, a, b, c)
	if rep, _ := r.off(); rep != (MonReport{N: 3, Off: 1}) || !a.dark || b.light != 0 {
		t.Errorf("%+v, a mati %v, b %d", rep, a.dark, b.light)
	}
	r.on()
	if a.dark || b.light != 70 || len(r.disk.Marks) != 0 {
		t.Errorf("a mati %v, b %d, catatan %+v", a.dark, b.light, r.disk)
	}
	// daftarnya tidak terbaca di tengah jalan: tidak dianggap hilang dari Windows, dan tetap dinyalakan sesudahnya
	r = newDarkRun(monNote{}, a)
	r.off()
	r.hw.err = errors.New("uji")
	if rep, ok := r.off(); !ok || rep != (MonReport{}) || len(r.disk.Lost) != 0 {
		t.Errorf("daftarnya tidak terbaca: %+v, catatan %+v", rep, r.disk)
	}
	r.hw.err = nil
	if r.on(); a.dark {
		t.Error("tetap mati")
	}
}

// Monitor yang hilang dari Windows begitu dimatikan tidak dimatikan lagi lain kali, juga sesudah FarGrip dimulai ulang. Yang dicabut
// orangnya lama sesudahnya tetap boleh.
func TestMonitorLostWhenOff(t *testing.T) {
	a := hdmi("a", 4)
	a.drops = true
	r := newDarkRun(monNote{}, a)
	r.off()
	if !slices.Equal(r.disk.Lost, []string{"a"}) {
		t.Fatalf("tidak tercatat: %+v", r.disk)
	}
	r.on()
	a.gone, a.dark, a.power = false, false, powerOn // tombolnya ditekan
	next := newDarkRun(monNote{Lost: r.disk.Lost}, a)
	if rep, _ := next.off(); rep != (MonReport{N: 1, Off: 0}) || a.dark || a.light != 0 {
		t.Errorf("dimatikan lagi: %+v, %v", rep, next.hw.log)
	}
	next.on()
	if !slices.Equal(next.disk.Lost, []string{"a"}) || a.light != 70 {
		t.Errorf("sesudahnya: %+v, kecerahan %d", next.disk, a.light)
	}
	b := hdmi("b", 4)
	r = newDarkRun(monNote{}, b)
	r.off()
	r.clock = r.clock.Add(time.Minute)
	b.gone = true
	r.off()
	if len(r.disk.Lost) != 0 {
		t.Errorf("yang dicabut orangnya ikut tercatat: %+v", r.disk)
	}
}

// Diakhiri selagi monitornya masih diperiksa: langsung dinyalakan, tanpa menunggu pemeriksaannya.
func TestMonitorReleasedEarly(t *testing.T) {
	a := hdmi("a", 5)
	r := newDarkRun(monNote{}, a)
	r.stop = func() bool { return len(r.hw.log) > 0 }
	said := 0
	r.hold(nil, nil, nil, func(MonReport) { said++ })
	if got := strings.Join(r.hw.log, ", "); got != "a D6=4, a D6=1" || said != 0 || len(r.disk.Marks) != 0 {
		t.Errorf("perintahnya %q, %d kabar, catatan %+v", got, said, r.disk)
	}
	r = newDarkRun(monNote{}, a)
	r.stop = func() bool { return true } // sudah diakhiri sebelum mulai
	if r.hold(nil, nil, nil, func(MonReport) {}); len(r.hw.log) != 0 {
		t.Errorf("monitornya sempat dimatikan: %v", r.hw.log)
	}
}

// Catatannya ditulis sebelum monitornya disentuh; tanpa catatan monitornya dibiarkan.
func TestMonitorNoteFirst(t *testing.T) {
	a, b := hdmi("a", 4), hdmi("b")
	b.Kind = monPanel
	r := newDarkRun(monNote{}, a, b)
	r.noSave = errors.New("disk penuh")
	if rep, ok := r.off(); !ok || rep.Off != 0 || len(r.hw.log) != 0 {
		t.Errorf("diubah tanpa catatan: %+v, %v", rep, r.hw.log)
	}
	r = newDarkRun(monNote{}, b)
	r.noSave = errors.New("disk penuh")
	if r.off(); len(r.hw.log) != 0 {
		t.Errorf("diredupkan tanpa catatan: %v", r.hw.log)
	}
}

// Pemegangnya dihentikan paksa: yang berikutnya mengembalikan semuanya dari catatannya, atau meneruskannya tanpa menyuruh mati lagi.
func TestMonitorNoteLeft(t *testing.T) {
	a, b := hdmi("a", 4), hdmi("b")
	b.Kind = monDim
	r := newDarkRun(monNote{}, a, b)
	r.off()
	left := r.disk
	if len(left.Marks) != 2 {
		t.Fatalf("catatannya %+v", left)
	}
	r = newDarkRun(left, a, b)
	if rep, _ := r.off(); rep != (MonReport{N: 2, Off: 1}) || len(r.hw.log) != 0 {
		t.Errorf("diteruskan: %+v, %v", rep, r.hw.log)
	}
	r = newDarkRun(left, a, b)
	r.on()
	if a.dark || b.light != 70 || len(r.disk.Marks) != 0 {
		t.Errorf("a mati %v, b %d, catatan %+v", a.dark, b.light, r.disk)
	}
	// monitornya tidak ada: tetap tercatat, dan tidak ditunggu tanpa akhir
	a.gone = true
	r = newDarkRun(left, a)
	r.on()
	if len(r.disk.Marks) != 2 {
		t.Errorf("catatan monitor yang sedang tidak ada hilang: %+v", r.disk)
	}
}

// Layar PC itu berubah: monitor yang bangun karenanya dimatikan lagi, tetapi tidak selamanya. Yang masih mati tidak diganggu.
func TestMonitorWokenIsTurnedOffAgain(t *testing.T) {
	a, b := hdmi("a", 4), hdmi("b", 4)
	r := newDarkRun(monNote{}, a, b)
	poke, gone := make(chan struct{}, 1), make(chan struct{})
	var said []MonReport
	wakes := 0
	wait := r.wait
	r.wait = func(d time.Duration) bool {
		if d == monCalm {
			r.hw.log = nil
		}
		return wait(d)
	}
	done := make(chan struct{})
	step := make(chan struct{})
	go func() {
		defer close(done)
		r.hold(poke, nil, gone, func(m MonReport) { said = append(said, m); step <- struct{}{} })
	}()
	<-step
	close(gone)
	<-done
	if a.dark || b.dark || len(said) != 1 || said[0] != (MonReport{N: 2, Off: 2}) {
		t.Errorf("a %v, b %v, kabar %+v", a.dark, b.dark, said)
	}
	r = newDarkRun(monNote{}, a, b)
	r.off()
	for range 2 * monOffMax {
		a.dark, a.power = false, powerOn
		r.hw.log = nil
		if rep, _ := r.off(); rep.Off == 2 {
			wakes++
			if got := strings.Join(r.hw.log, ", "); got != "a D6=4" {
				t.Fatalf("perintahnya %q", got)
			}
		}
	}
	if wakes != monOffMax-1 {
		t.Errorf("dimatikan lagi %d kali, paling banyak %d", wakes, monOffMax-1)
	}
}

// "Matikan layar" yang dibiarkan menyala berhari-hari: PC-nya tidur dan bangun berkali-kali, dan monitornya selalu dimatikan lagi. Hanya yang
// terus menyala sendiri yang dibiarkan.
func TestMonitorStaysOffForDays(t *testing.T) {
	a := hdmi("a", 4)
	r := newDarkRun(monNote{}, a)
	r.off()
	for i := range 4 * monOffMax {
		r.clock = r.clock.Add(monRested + time.Minute)
		a.dark, a.power = false, powerOn
		if rep, _ := r.off(); rep.Off != 1 || !a.dark {
			t.Fatalf("bangun ke-%d: %+v", i+1, rep)
		}
	}
	for range monOffMax {
		a.dark, a.power = false, powerOn
		r.off()
	}
	if a.dark || r.tries["a"] < monOffMax {
		t.Errorf("yang terus menyala dimatikan %d kali", r.tries["a"])
	}
}

// ---------- saklarnya ----------

type fakeHolder struct {
	w     *switchWorld
	end   chan struct{}
	say   func(MonReport)
	clean bool
}

// switchWorld = proses pemegang tiruan: mencatat urutannya, dan gagal bila dua pemegang jalan bersamaan.
type switchWorld struct {
	t    *testing.T
	mu   sync.Mutex
	log  []string
	live *fakeHolder
	slow time.Duration
	fail error
	told []MonReport
}

func (w *switchWorld) add(s string) { w.mu.Lock(); w.log = append(w.log, s); w.mu.Unlock() }

func (w *switchWorld) saw() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return strings.Join(w.log, " ")
}

func (w *switchWorld) start(say func(MonReport)) (MonHolder, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.fail != nil {
		return nil, w.fail
	}
	if w.live != nil {
		w.t.Error("dua pemegang jalan bersamaan")
	}
	w.log = append(w.log, "mati")
	w.live = &fakeHolder{w: w, end: make(chan struct{}), say: say, clean: true}
	return w.live, nil
}

func (h *fakeHolder) Poke()                  { h.w.add("ubah") }
func (h *fakeHolder) Blind()                 { h.w.add("buta") }
func (h *fakeHolder) Ended() <-chan struct{} { return h.end }
func (h *fakeHolder) Release() bool {
	time.Sleep(h.w.slow)
	h.die("nyala")
	return h.clean
}

func (h *fakeHolder) die(what string) {
	h.w.mu.Lock()
	defer h.w.mu.Unlock()
	if h.w.live == h {
		h.w.live = nil
		h.w.log = append(h.w.log, what)
		close(h.end)
	}
}

func newSwitch(t *testing.T) (*MonSwitch, *switchWorld) {
	w := &switchWorld{t: t}
	return &MonSwitch{Start: w.start, Heal: func() { w.add("pulih") }, Tell: func(r MonReport) {
		w.mu.Lock()
		w.told = append(w.told, r)
		w.mu.Unlock()
	}}, w
}

func (w *switchWorld) wait(what string, ok func() bool) {
	w.t.Helper()
	for end := time.Now().Add(5 * time.Second); !ok(); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			w.t.Fatalf("%s: %q, kabar %+v", what, w.saw(), w.told)
		}
	}
}

func (w *switchWorld) idle(m *MonSwitch, what, want string) {
	w.t.Helper()
	w.wait(what, func() bool {
		m.Mu.Lock()
		busy := m.Busy
		m.Mu.Unlock()
		return !busy && w.saw() == want
	})
}

// Ditekan bergantian secepatnya, selagi yang lama masih menyalakan monitornya: tidak pernah ada dua pemegang, pemanggilnya tidak
// menunggu, dan yang berlaku permintaan terakhir.
func TestMonitorSwitchOrder(t *testing.T) {
	m, w := newSwitch(t)
	w.slow = 20 * time.Millisecond
	m.set(false) // tidak pernah menyala
	m.Again()
	if w.saw() != "" {
		t.Fatalf("tanpa diminta: %q", w.saw())
	}
	m.set(true)
	w.idle(m, "dimatikan", "mati")
	m.set(true)
	m.Again()
	w.idle(m, "diminta lagi", "mati ubah")
	start := time.Now()
	for i := range 41 {
		m.set(i%2 == 0)
	}
	if d := time.Since(start); d > w.slow {
		t.Errorf("pemanggilnya menunggu %v", d)
	}
	w.wait("yang terakhir menyala", func() bool {
		m.Mu.Lock()
		defer m.Mu.Unlock()
		return !m.Busy && m.want && m.cur != nil
	})
	m.Finish(time.Second)
	if s := w.saw(); !strings.HasSuffix(s, "nyala") || strings.Contains(s, "pulih") || w.live != nil {
		t.Errorf("sesudah selesai: %q", s)
	}
	if m.Finish(time.Second); w.live != nil {
		t.Error("masih ada pemegangnya")
	}
}

// Kabarnya sampai ke pengontrol, dikirim lagi bila diminta lagi (sesudah menyambung ulang), dan tidak sesudah diakhiri.
func TestMonitorSwitchTells(t *testing.T) {
	m, w := newSwitch(t)
	m.set(true)
	w.idle(m, "dimatikan", "mati")
	h := w.live
	h.say(MonReport{N: 2, Off: 1})
	m.set(true)
	w.wait("kabarnya dikirim lagi", func() bool { w.mu.Lock(); defer w.mu.Unlock(); return len(w.told) == 2 })
	m.set(false)
	w.idle(m, "diakhiri", "mati nyala")
	h.say(MonReport{N: 2, Off: 2})
	if !slices.Equal(w.told, []MonReport{{N: 2, Off: 1}, {N: 2, Off: 1}}) {
		t.Errorf("kabarnya %+v", w.told)
	}
	// tidak bisa dijalankan: pengontrolnya diberi tahu bahwa tidak ada yang mati, dan permintaan berikutnya dicoba lagi
	w.fail, w.told = errors.New("uji"), nil
	m.set(true)
	w.wait("kabar gagalnya", func() bool { w.mu.Lock(); defer w.mu.Unlock(); return slices.Equal(w.told, []MonReport{{}}) })
	m.set(false)
	w.fail = nil
	m.set(true)
	w.idle(m, "dicoba lagi", "mati nyala mati")
}

// Pemegang yang berhenti sendiri dijalankan lagi, paling banyak monFalls kali, dan catatan yang ditinggalkannya dikerjakan sesudahnya.
func TestMonitorSwitchHolderDies(t *testing.T) {
	m, w := newSwitch(t)
	m.set(true)
	want := "mati"
	for i := 1; i <= monFalls; i++ {
		w.idle(m, "jalan", want)
		w.live.die("macet")
		if want += " macet"; i < monFalls {
			want += " mati"
		}
	}
	w.idle(m, "tidak terus dicoba", want)
	w.wait("pengontrolnya diberi tahu", func() bool { w.mu.Lock(); defer w.mu.Unlock(); return slices.Equal(w.told, []MonReport{{}}) })
	m.set(false)
	w.idle(m, "dikembalikan", want+" pulih")
	m.set(true)
	w.idle(m, "diminta lagi", want+" pulih mati")
	w.live.clean = false // harus dihentikan paksa
	m.set(false)
	w.idle(m, "dihentikan paksa", want+" pulih mati nyala pulih")
}

// ---------- sambungannya ke yang lain ----------

// Cara tersambungnya menentukan apa yang boleh diperintahkan: yang tidak dikenal tidak pernah disuruh mati.
func TestMonitorKind(t *testing.T) {
	for tech, want := range map[uint32]monKind{
		0: monCable, 4: monCable, 5: monCable, // VGA, DVI, HDMI
		6: monPanel, 11: monPanel, 13: monPanel, 0x80000000: monPanel,
		10: monDim, 18: monDim, 15: monDim, 16: monDim, 1: monDim, 9: monDim, 0xFFFFFFFF: monDim, 99: monDim,
	} {
		if got := monKindOf(tech); got != want {
			t.Errorf("sambungan %d: %v, harusnya %v", int32(tech), got, want)
		}
	}
}

// Pemegangnya harus tetap jalan sesudah FarGrip berhenti, jadi tidak boleh masuk job yang menghentikan ffmpeg; dan sisa dari yang
// terputus dikerjakan waktu FarGrip dimulai, kecuali di host SYSTEM.
func TestMonitorHolderWiring(t *testing.T) {
	src := testkit.GoSource(t, "monoff_windows.go")
	if regexp.MustCompile(`(?m)^[^/\n]*jobAssign\(`).MatchString(src) {
		t.Error("pemegang monitor ikut dihentikan bersama FarGrip")
	}
	for name, want := range map[string]string{
		"main.go":            "\t\tcase \"monitor\":",
		"host_windows.go":    "\t\tif dark := h.Priv.TakeOver(); !dark {\n\t\t\tgo privacy.HealMonitors()\n\t\t}\n\t}\n",
		"app_windows.go":     "\t\t\tif wp != 0 {\n\t\t\t\ta.r.Host.WindowsEnds(lp)\n\t\t\t\ta.r.Host.InterruptFiles(host.QuitWait)\n\t\t\t}\n",
		"display_windows.go": "\t\t\t\tOnScreenLit()\n",
		"monoff_windows.go":  "func init() { media.OnScreenLit = func() { Monitors.Again() } }",
	} {
		if !strings.Contains(testkit.GoSource(t, name), want) {
			t.Errorf("%s: tidak ada %q", name, want)
		}
	}
	ov := testkit.GoSource(t, "overlay_windows.go")
	if strings.Count(ov, "Monitors.set(sp.Dark)") != 1 || strings.Count(ov, "Monitors.set(false)") != 1 || strings.Index(ov, "Monitors.set(false)") < strings.Index(ov, "func (w *OverlayWin) run(") {
		t.Error("overlay_windows.go: monitornya tidak mengikuti jendela privasinya")
	}
}

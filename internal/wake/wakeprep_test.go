package wake

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"fargrip/internal/testkit"
)

// Dari keadaan kartu dan Windows ke saran di halaman.
func TestWakeAdvice(t *testing.T) {
	good := WakeCard{ID: testkit.CardA, Name: "Ethernet", Wired: true, Up: true, Wake: "on", Magic: "on"}
	edit := func(f func(*WakeCard)) WakeCard { c := good; f(&c); return c }
	pc := WakeFacts{Fast: "off", Sleep: true}
	for name, x := range map[string]struct {
		c         WakeCard
		f         WakeFacts
		sleepOnly bool
		fix       bool
		want      string
	}{
		"siap":             {good, pc, false, false, ""},
		"izinnya mati":     {edit(func(c *WakeCard) { c.Wake = "off" }), pc, false, true, ""},
		"paket ajaib mati": {edit(func(c *WakeCard) { c.Magic = "off" }), pc, false, true, ""},
		"paket ajaib mati, kartunya jadi tidak ditawarkan": {edit(func(c *WakeCard) { c.Wake, c.Magic = "no", "off" }), pc, false, true, ""},
		"izinnya terkunci oleh Windows":                    {edit(func(c *WakeCard) { c.Wake, c.Locked = "no", true }), pc, false, false, "locked"},
		"terkunci, paket ajaibnya mati":                    {edit(func(c *WakeCard) { c.Wake, c.Magic, c.Locked = "no", "off", true }), pc, false, true, "locked"},
		"Modern Standby":                                   {good, WakeFacts{Fast: "off", Standby: true}, false, false, "standby"},
		"tidak bisa":                                       {edit(func(c *WakeCard) { c.Wake, c.Magic = "no", "" }), pc, false, false, "nowake"},
		"drivernya tidak menyebut":                         {edit(func(c *WakeCard) { c.Magic = "" }), pc, false, false, "magic"},
		"tanpa kabel":                                      {edit(func(c *WakeCard) { c.Up = false }), pc, false, false, "cable"},
		"Wi-Fi yang putus":                                 {edit(func(c *WakeCard) { c.Wired, c.Up = false, false }), pc, false, false, "wifi"},
		"Fast Startup, tanpa Sleep":                        {good, WakeFacts{Fast: "on"}, false, false, "fast nosleep"},
		"hanya Sleep yang berhasil":                        {good, pc, true, false, "sleep-only"},
	} {
		x.f.Cards = []WakeCard{x.c}
		x.f.advise(x.sleepOnly)
		if c := x.f.Cards[0]; c.Fix != x.fix || strings.Join(c.Advice, " ") != x.want {
			t.Errorf("%s: %v %v, harusnya %v %q", name, c.Fix, c.Advice, x.fix, x.want)
		}
	}
	for _, x := range []struct {
		inst, dev string
		want      bool
	}{
		{`PCI\VEN_8086&DEV_15BC\3&1`, "Intel(R) Ethernet Connection (7) I219-V", true},
		{`USB\VID_0BDA&PID_8153\1`, "Realtek USB GbE Family Controller", true},
		{"", "Realtek PCIe GbE Family Controller", true},
		{`BTH\MS_BTHPAN\6`, "Bluetooth Device (Personal Area Network)", false},
		{"", "Bluetooth Device (Personal Area Network)", false},
		{`ROOT\NET\0000`, "TAP-Windows Adapter V9", false},
		{`SWD\WINTUN\{1}`, "Tailscale Tunnel", false},
		{`vmbus\{1}`, "Kartu Tanpa Nama", false},
		{`PCI\X`, "Microsoft Wi-Fi Direct Virtual Adapter", false},
	} {
		if got := physCard(x.inst, x.dev); got != x.want {
			t.Errorf("%s %s: %v", x.inst, x.dev, got)
		}
	}
	list := "HID Keyboard Device\r\nIntel(R) Ethernet Connection I217-LM\r\nKartu r Uji #2\r\n\r\n"
	for dev, want := range map[string]bool{"Intel(R) Ethernet Connection I217-LM": true, "Intel(R) Ethernet Connection": false, "Kartu ® Uji #2": true,
		"Kartu ® Uji": false, "ethernet": false, "": false, "hid keyboard device": true} {
		if inDevList(list, dev) != want {
			t.Errorf("%q di daftar powercfg: %v", dev, !want)
		}
	}
}

// Argumen langkah Administrator: hanya bentuk yang dibuat aplikasi sendiri.
func TestWakeStepArgs(t *testing.T) {
	for _, s := range []wakeStep{{Card: testkit.CardA}, {Card: testkit.CardB, NoFast: true}, {Undo: true}} {
		a := strings.Fields(s.args("0011223344556677"))
		tok, got, err := parseWakeStep(a[2:])
		if a[0] != "setup" || a[1] != "wake" || tok != "0011223344556677" || got != s || err != nil {
			t.Errorf("%+v: %q %+v %v", s, tok, got, err)
		}
	}
	for _, a := range []string{"", "-card", "-card Ethernet", "-card " + testkit.CardA + "x", "-card " + testkit.CardA + " lain", "-undo -card " + testkit.CardA, "-card {1}", "-lain"} {
		if _, s, err := parseWakeStep(strings.Fields(a)); err == nil {
			t.Errorf("%q diterima: %+v", a, s)
		}
	}
}

// fakeWake = Windows tiruan: setelan kartu yang baru berlaku sesudah kartunya dimulai ulang.
type fakeWake struct {
	f        WakeFacts
	reg      map[string]WakeValue // MagicVal
	anyV     map[string]WakeValue // patternVal
	shutV    map[string]WakeValue // S5WakeOnLan
	def      string               // bawaan driver untuk MagicVal yang tidak ada
	noStart  int                  // kartunya gagal dimulai ulang sebanyak ini
	reboot   bool
	fastV    WakeValue
	disk     *WakeOld
	noSave   bool
	deaf     bool // Windows menerima perintahnya tetapi tidak mengubah apa pun
	did      []string
	onStep   func(args string) error
	step     string
	trialSys // dipakai tes jawaban ke halaman
}

func (w *fakeWake) card(id string) *WakeCard {
	for i := range w.f.Cards {
		if w.f.Cards[i].ID == id {
			return &w.f.Cards[i]
		}
	}
	return nil
}

func (w *fakeWake) Facts() WakeFacts {
	f := w.f
	f.Cards = slices.Clone(f.Cards)
	return f
}
func (w *fakeWake) vals(name string) map[string]WakeValue {
	switch name {
	case patternVal:
		return w.anyV
	case shutVals[0]:
		return w.shutV
	}
	return w.reg
}
func (w *fakeWake) Value(id, name string) (WakeValue, error) { return w.vals(name)[id], nil }
func (w *fakeWake) SetValue(id, name string, v WakeValue) error {
	w.did = append(w.did, map[string]string{MagicVal: "magic", patternVal: "biasa", shutVals[0]: "mati"}[name])
	w.vals(name)[id] = v
	return nil
}
func (w *fakeWake) Restart(id string) (bool, error) {
	w.did = append(w.did, "restart")
	if w.noStart > 0 {
		w.noStart--
		return false, errors.New("perangkatnya tidak ditemukan")
	}
	onOff := func(v WakeValue, def string) string {
		if !v.Set {
			v.V = def
		}
		if v.V == "0" {
			return "off"
		}
		return "on"
	}
	if c := w.card(id); !w.deaf {
		c.Magic = onOff(w.reg[id], w.def)
		if c.Any != "" {
			c.Any = onOff(w.anyV[id], "1")
		}
		if c.Shut != "" {
			c.Shut, c.Off = onOff(w.shutV[id], "0"), nil
			if c.Shut == "off" {
				c.Off = shutVals[:1]
			}
		}
	}
	return w.reboot, nil
}
func (w *fakeWake) Forget() error { w.disk = nil; return nil }
func (w *fakeWake) SetWake(c WakeCard, on bool) error {
	w.did = append(w.did, "wake")
	if w.card(c.ID).Wake == "no" { // Windows tidak menawarkannya
		return errors.New("powercfg: exit status 1")
	}
	if x := w.card(c.ID); !w.deaf {
		x.Wake = "off"
		if on {
			x.Wake = "on"
		}
	}
	return nil
}
func (w *fakeWake) Fast() (WakeValue, error) { return w.fastV, nil }
func (w *fakeWake) SetFast(v WakeValue) error {
	w.did = append(w.did, "fast")
	w.fastV, w.f.Fast = v, "on"
	if v.V == "0" {
		w.f.Fast = "off"
	}
	return nil
}
func (w *fakeWake) Load() (WakeOld, error) {
	var o WakeOld
	if w.disk != nil {
		b, _ := json.Marshal(*w.disk)
		json.Unmarshal(b, &o)
	}
	return o, nil
}
func (w *fakeWake) Save(o WakeOld) error {
	w.did = append(w.did, "catat")
	if w.noSave {
		return errors.New("disk penuh")
	}
	b, _ := json.Marshal(o)
	w.disk = &WakeOld{}
	return json.Unmarshal(b, w.disk)
}
func (w *fakeWake) Old() WakeOld            { o, _ := w.Load(); return o }
func (w *fakeWake) Admin(args string) error { return w.onStep(args) }
func (w *fakeWake) StepResult(tok string) string {
	r, _ := strings.CutPrefix(w.step, tok+"\n")
	return r
}

func newFakeWake() *fakeWake {
	return &fakeWake{f: WakeFacts{Fast: "on", Sleep: true, Timer: true, Cards: []WakeCard{
		{ID: testkit.CardA, Name: "Ethernet", Dev: "Kartu Uji", Wired: true, Up: true, Wake: "off", Magic: "off"},
		{ID: testkit.CardB, Name: "Wi-Fi", Dev: "Nirkabel Uji", Up: true, Wake: "off", Magic: "on"}}},
		reg: map[string]WakeValue{testkit.CardA: {true, "0"}, testkit.CardB: {}}, anyV: map[string]WakeValue{}, fastV: WakeValue{true, "1"}}
}

// Modern Standby: Windows tidak memberi kartunya izin membangunkan PC, juga sesudah paket ajaibnya menyala. Itu bukan kegagalan, karena dari
// Shut down izin itu tidak dipakai; yang diatur di sana setelan drivernya sendiri. Dulu tertulis "Gagal: ... powercfg: exit status 1".
func TestWakeStepModernStandby(t *testing.T) {
	w := newFakeWake()
	w.f.Sleep, w.f.Standby, w.f.Fast = false, true, "off"
	c := w.card(testkit.CardA)
	c.Wake, c.Shut, c.Off, w.shutV = "no", "off", shutVals[:1], map[string]WakeValue{testkit.CardA: {true, "0"}}
	start := w.Facts()
	d := runWakeStep(w, wakeStep{Card: testkit.CardA}, time.Unix(1000, 0))
	if want := []wakeChange{{"Ethernet", "magic", "off", "on"}, {"Ethernet", "shut", "off", "on"}}; d.Error != "" || !reflect.DeepEqual(d.Changed, want) || slices.Contains(w.did, "wake") {
		t.Fatalf("laporan: %+v, %v", d, w.did)
	}
	f := w.Facts()
	if f.advise(false); f.Cards[0].Fix || !reflect.DeepEqual(f.Cards[0].Advice, []string{"shutonly", "standby"}) {
		t.Fatalf("sarannya: %+v", f.Cards[0])
	}
	if d = runWakeStep(w, wakeStep{Undo: true}, time.Unix(2000, 0)); d.Error != "" || !reflect.DeepEqual(w.Facts(), start) || w.shutV[testkit.CardA].V != "0" {
		t.Fatalf("dikembalikan: %+v %+v", d, w.Facts().Cards[0])
	}
	// hanya setelan sesudah Shut down yang mati: itu saja yang ditulis
	c = w.card(testkit.CardA)
	c.Magic, w.reg[testkit.CardA], w.did = "on", WakeValue{true, "1"}, nil
	if d = runWakeStep(w, wakeStep{Card: testkit.CardA}, time.Unix(3000, 0)); d.Error != "" || strings.Join(w.did, " ") != "catat mati restart" {
		t.Fatalf("hanya setelan sesudah Shut down: %+v %v", d, w.did)
	}
}

// Langkah Administrator: nilai semula dicatat sebelum ada yang diubah, laporannya persis yang berubah, dan semuanya bisa
// dikembalikan, juga sesudah diminta dua kali.
func TestWakeStepAppliesAndRestores(t *testing.T) {
	w, now := newFakeWake(), time.Unix(1000, 0)
	start := w.Facts()
	d := runWakeStep(w, wakeStep{Card: testkit.CardA}, now)
	if want := []wakeChange{{"Ethernet", "wake", "off", "on"}, {"Ethernet", "magic", "off", "on"}}; d.Error != "" || !reflect.DeepEqual(d.Changed, want) {
		t.Fatalf("laporan: %+v", d)
	}
	if got := strings.Join(w.did, " "); got != "catat magic restart wake" {
		t.Fatalf("urutan: %s", got)
	}
	if w.f.Fast != "on" || w.card(testkit.CardB).Wake != "off" {
		t.Fatal("yang tidak diminta ikut diubah")
	}
	w.did = nil
	if d = runWakeStep(w, wakeStep{Card: testkit.CardA}, now); d.Error != "" || len(d.Changed)+len(w.did) != 0 {
		t.Fatalf("sudah benar semua: %+v %v", d, w.did)
	}
	// diubah lagi oleh orang lain, lalu diatur lagi: yang dicatat tetap nilai paling awal
	w.reg[testkit.CardA], w.card(testkit.CardA).Magic = WakeValue{true, "0"}, "off"
	w.disk.Cards[testkit.CardA] = WakeOldCard{Name: "Ethernet", Wake: "off", Magic: &WakeValue{}}
	if d = runWakeStep(w, wakeStep{Card: testkit.CardA, NoFast: true}, now); d.Error != "" || w.f.Fast != "off" || w.disk.Cards[testkit.CardA].Magic.Set || w.disk.Fast.V != "1" {
		t.Fatalf("kedua kali: %+v %+v", d, w.disk)
	}
	w.disk.Cards[testkit.CardA] = WakeOldCard{Name: "Ethernet", Wake: "off", Magic: &WakeValue{true, "0"}}

	d = runWakeStep(w, wakeStep{Undo: true}, time.Unix(2000, 0))
	if d.Error != "" || len(d.Changed) != 3 || !reflect.DeepEqual(w.Facts(), start) || w.reg[testkit.CardA] != (WakeValue{true, "0"}) || w.fastV.V != "1" {
		t.Fatalf("dikembalikan: %+v %+v", d, w.f)
	}
	if w.disk.Any() || w.disk.At != 2000 {
		t.Fatalf("catatannya: %+v", w.disk)
	}
	if d = runWakeStep(w, wakeStep{Undo: true}, now); d.Error == "" {
		t.Fatal("tidak ada yang bisa dikembalikan lagi")
	}
}

func TestWakeStepRefusals(t *testing.T) {
	now := time.Unix(1000, 0)
	w := newFakeWake()
	if d := runWakeStep(w, wakeStep{Card: "{99999999-2222-3333-4444-555555555555}", NoFast: true}, now); d.Error == "" || len(w.did) != 0 {
		t.Errorf("kartu yang tidak ada di PC ini: %+v %v", d, w.did)
	}
	w.noSave = true
	if d := runWakeStep(w, wakeStep{Card: testkit.CardA, NoFast: true}, now); d.Error == "" || strings.Join(w.did, " ") != "catat" {
		t.Errorf("nilai semula tidak tercatat: %+v %v", d, w.did)
	}
	w = newFakeWake()
	w.deaf = true
	if d := runWakeStep(w, wakeStep{Card: testkit.CardB}, now); d.Error == "" || len(d.Changed) != 0 {
		t.Errorf("Windows tidak menurut: %+v", d)
	}
	// kartu USB yang sedang dicabut: yang lain dikembalikan, catatannya tetap ada
	w = newFakeWake()
	runWakeStep(w, wakeStep{Card: testkit.CardA, NoFast: true}, now)
	w.f.Cards = w.f.Cards[1:]
	if d := runWakeStep(w, wakeStep{Undo: true}, now); !strings.Contains(d.Error, "tidak terpasang") || w.f.Fast != "on" || w.disk.Fast != nil || len(w.disk.Cards) != 1 {
		t.Errorf("kartu yang dicabut: %+v %+v", d, w.disk)
	}
}

// Jawaban ke halaman: izin yang ditolak, laporan permintaan yang ini saja, dan hasil uji dari sebelum setelannya diubah.
func TestWakePrepAnswers(t *testing.T) {
	w := newFakeWake()
	test := NewWakeTester(w, filepath.Join(t.TempDir(), "wake.json"), func() (WakeApp, string, []string) { return WakeApp{}, "", nil })
	test.notes.Sleep = &wakeResult{OK: true, At: 500, Card: "Ethernet"}
	p := &WakePrep{Sys: w, Test: test}
	call := func(method, body string) (int, map[string]any) {
		t.Helper()
		r := httptest.NewRecorder()
		p.ServeHTTP(r, httptest.NewRequest(method, "/api/local/wakeprep", strings.NewReader(body)))
		var out map[string]any
		if err := json.Unmarshal(r.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return r.Code, out
	}
	if _, out := call("GET", ""); out["undo"] != false || out["step"] != nil || out["notes"].(map[string]any)["sleep"] == nil || len(out["facts"].(map[string]any)["cards"].([]any)) != 2 {
		t.Fatalf("awal: %v", out)
	}
	w.onStep = func(string) error { return errors.New("ditolak") }
	if code, out := call("POST", `{"action":"apply","card":"`+testkit.CardA+`"}`); code != 400 || out["error"] != wakeUACNo {
		t.Fatalf("izin ditolak: %d %v", code, out)
	}
	asked := false
	w.onStep = func(args string) error {
		asked = true
		tok, s, err := parseWakeStep(strings.Fields(args)[2:])
		w.step = wakeStepText(tok, runWakeStep(w, s, time.Unix(1000, 0)))
		return err
	}
	if code, _ := call("POST", `{"action":"apply","card":"{99999999-2222-3333-4444-555555555555}"}`); code != 400 || asked {
		t.Fatalf("kartu lain: %d, diminta %v", code, asked)
	}
	if code, out := call("POST", `{"action":"apply","card":"`+testkit.CardA+`","noFast":true}`); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	_, out := call("GET", "")
	if s := out["step"].(map[string]any); len(s["changed"].([]any)) != 3 || out["undo"] != true || out["notes"].(map[string]any)["sleep"] != nil {
		t.Fatalf("sesudah diatur: %v", out)
	}
	w.step = "lain\n{}"
	if _, out = call("GET", ""); out["step"] != nil && out["step"].(map[string]any)["error"] == nil {
		t.Fatalf("laporan permintaan lain: %v", out["step"])
	}
	if code, _ := call("POST", `{"action":"hapus"}`); code != 400 {
		t.Fatal("aksi tidak dikenal")
	}
}

// ---------------- uji sungguhan ----------------

func TestJudgeWake(t *testing.T) {
	sleep := wakeTrial{Kind: "sleep", Sent: 1000, Delay: 30, Timer: 1180}
	bare := sleep
	bare.Timer = 0
	for _, x := range []struct {
		name        string
		t           wakeTrial
		slept, woke int64
		src         string
		want        WakeVerdict
	}{
		{"kartu jaringan", sleep, 1004, 1036, "card", WakeVerdict{"ok", ""}},
		{"kartu jaringan, lama sesudahnya: lalu lintas biasa", bare, 1004, 1000 + 3*3600, "card", WakeVerdict{"fail", "late"}},
		{"kartu jaringan, penjaganya terlambat", sleep, 1004, 1110, "card", WakeVerdict{"ok", ""}},
		{"tanpa catatan, tepat waktunya", sleep, 1004, 1036, "", WakeVerdict{"ok", ""}},
		{"tanpa catatan, 30 detik sesudah sinyal", sleep, 1004, 1060, "", WakeVerdict{"", "unsure"}},
		{"pengatur waktu", sleep, 1004, 1181, "timer", WakeVerdict{"fail", "timer"}},
		{"pengatur waktu, tanpa catatan", sleep, 1004, 1180, "", WakeVerdict{"fail", "timer"}},
		{"tombol, karena tidak bangun", bare, 1004, 1300, "button", WakeVerdict{"fail", "late"}},
		{"lama sesudahnya, tanpa catatan", bare, 1004, 1300, "", WakeVerdict{"fail", "late"}},
		{"mouse sebelum sinyalnya", sleep, 1004, 1012, "other", WakeVerdict{"", "early"}},
		{"keyboard tepat waktunya", sleep, 1004, 1036, "other", WakeVerdict{"", "other"}},
		{"jadwal Windows tepat waktunya", sleep, 1004, 1036, "timer", WakeVerdict{"", "other"}},
		{"tidurnya terlambat", sleep, 1031, 1040, "card", WakeVerdict{"", "slow"}},
		{"tidak tidur", sleep, 0, 0, "", WakeVerdict{"", "stayed"}},
	} {
		if got := judgeSleep(x.t, x.slept, x.woke, x.src); got != x.want {
			t.Errorf("Sleep, %s: %+v", x.name, got)
		}
	}
	off := wakeTrial{Kind: "off", Dev: "Kartu Uji", Sent: 1000, Delay: 60}
	boot := func(at ...int64) (ev []WakeEvent) { // berhenti, lalu mulai
		for i, x := range at {
			ev = append(ev, WakeEvent{Source: EvCore, ID: 13, At: x})
			if i%2 == 1 {
				ev[i] = WakeEvent{Source: EvBoot, ID: 27, At: x}
			}
		}
		return ev
	}
	for _, x := range []struct {
		name string
		t    wakeTrial
		ev   []WakeEvent
		want WakeVerdict
	}{
		{"menyala, sebabnya tidak tercatat", off, boot(1015, 1075), WakeVerdict{"", "ask"}},
		{"tombol daya 60 detik sesudah sinyal", off, boot(1015, 1132), WakeVerdict{"", "ask"}},
		{"menyala, BIOS-nya lambat", off, boot(1015, 1170), WakeVerdict{"", "ask"}},
		{"Fast Startup, kartunya disebut", off, []WakeEvent{{EvWake, 1, 1075, 5, "Kartu Uji"}}, WakeVerdict{"ok", ""}},
		{"Fast Startup, tombol daya", off, []WakeEvent{{EvBoot, 27, 1130, 0, ""}, {EvWake, 1, 1133, 1, ""}}, WakeVerdict{"", "other"}},
		{"Fast Startup, tanpa sebab", off, []WakeEvent{{EvWake, 1, 1075, 0, ""}}, WakeVerdict{"", "ask"}},
		{"hanya Kernel-General 12", off, []WakeEvent{{EvCore, 13, 1015, 0, ""}, {EvCore, 12, 1075, 0, ""}}, WakeVerdict{"", "ask"}},
		{"kartunya disebut, tetapi untuk Sleep berjam-jam sesudahnya", off, append(boot(1015, 1075), WakeEvent{EvWake, 1, 9000, 5, "Kartu Uji"}), WakeVerdict{"", "ask"}},
		{"dinyalakan orang", off, boot(1015, 4000), WakeVerdict{"fail", "late"}},
		{"menyala lagi sesudahnya", off, boot(1015, 1075, 5000, 6000), WakeVerdict{"", "ask"}},
		{"Shut down-nya lama", off, boot(1080, 1090), WakeVerdict{"", "slow"}},
		{"dimulai ulang", off, boot(1010, 1030), WakeVerdict{"", "early"}},
		{"tidak tercatat", off, boot(500, 600), WakeVerdict{"", "unlogged"}},
		{"Sleep, lalu harus dimulai ulang", sleep, boot(0, 2000), WakeVerdict{"fail", "late"}},
		{"Sleep, aplikasinya tertutup", sleep, nil, WakeVerdict{"", "cut"}},
	} {
		if got, _ := judgeStart(x.t, x.ev); got != x.want {
			t.Errorf("%s: %+v", x.name, got)
		}
	}
}

const wakeLogXML = `<Event xmlns='http://schemas.microsoft.com/win/2004/08/events/event'><System><Provider Name='Microsoft-Windows-Kernel-Boot' Guid='{x}'/><EventID>27</EventID><Version>0</Version><TimeCreated SystemTime='2026-12-17T08:01:10.1234567Z'/><EventRecordID>1</EventRecordID><Channel>System</Channel></System><EventData><Data Name='BootType'>0</Data></EventData></Event>
<Event xmlns='http://schemas.microsoft.com/win/2004/08/events/event'><System><Provider Name='Microsoft-Windows-Power-Troubleshooter' Guid='{y}'/><EventID>1</EventID><TimeCreated SystemTime='2026-12-17T09:00:40.0000000Z'/></System><EventData><Data Name='SleepTime'>2026-12-17T09:00:05Z</Data><Data Name='WakeSourceType'>5</Data><Data Name='WakeSourceTextLength'>9</Data><Data Name='WakeSourceText'>Kartu Uji</Data></EventData></Event>
`

func TestWakeLog(t *testing.T) {
	at := func(s string) int64 { x, _ := time.Parse(time.RFC3339, s); return x.Unix() }
	ev := parseWakeLog([]byte(wakeLogXML + "\xff<Event"))
	want := []WakeEvent{{EvBoot, 27, at("2026-12-17T08:01:10Z"), 0, ""}, {EvWake, 1, at("2026-12-17T09:00:40Z"), 5, "Kartu Uji"}}
	if !slices.Equal(ev, want) {
		t.Fatalf("%+v", ev)
	}
	slept := at("2026-12-17T09:00:05Z")
	for _, x := range []struct {
		typ       int
		text, dev string
		want      string
	}{
		{5, "Kartu Uji", "Kartu Uji", "card"}, {5, "USB Root Hub (USB 3.0)", "Kartu Uji", "other"},
		{5, "PCI Express Root Port", "Kartu Uji", ""}, {5, "PCI-Express-Stammport", "Kartu Uji", ""}, {5, "Puerto raíz PCI Express", "Kartu Uji", ""},
		{5, "Synaptics Pointing Device", "Kartu Uji", "other"}, {5, "Standardtastatur (PS/2)", "Kartu Uji", "other"}, {5, "ACPI Lid", "Kartu Uji", "other"},
		{5, "Kartu Lain PCI Express Gigabit", "Kartu Uji", "other"}, {3, "", "Kartu Uji", ""},
		{6, "Windows will execute 'x'", "Kartu Uji", "timer"}, {1, "", "Kartu Uji", "button"}, {0, "", "Kartu Uji", ""},
	} {
		ev[1].Type, ev[1].Text = x.typ, x.text
		if got, _, found := wakeSource(ev, slept, slept+100, []wakeName{{"Ethernet", x.dev}}); got != x.want || !found {
			t.Errorf("%+v: %q %v", x, got, found)
		}
	}
	for _, x := range [][2]int64{{slept + 100, slept + 200}, {slept, slept + 10}} {
		if _, _, found := wakeSource(ev, x[0], x[1], []wakeName{{"Ethernet", "Kartu Uji"}}); found {
			t.Errorf("catatan dari luar %v dipakai", x)
		}
	}
	if q := wakeLogQuery(at("2026-12-17T08:00:00Z")); !strings.Contains(q, "EventID=27") || !strings.Contains(q, "EventID=12") || !strings.Contains(q, "@SystemTime>='2026-12-17T08:00:00.000Z'") {
		t.Errorf("pertanyaannya: %s", q)
	}
}

// Kartu yang tidak mau dimulai ulang: setelannya dikembalikan, supaya PC ini tidak kehilangan jaringannya, dan itu dilaporkan.
func TestWakeRestartFails(t *testing.T) {
	now := time.Unix(1000, 0)
	w := newFakeWake()
	w.card(testkit.CardA).Any, w.anyV[testkit.CardA] = "on", WakeValue{}
	start := w.Facts()
	w.noStart = 1
	d := runWakeStep(w, wakeStep{Card: testkit.CardA}, now)
	if !strings.Contains(d.Error, "mulai ulang kartu jaringan: perangkatnya tidak ditemukan") || !strings.Contains(d.Error, "sudah dikembalikan") || len(d.Changed) != 0 {
		t.Fatalf("laporan: %+v", d)
	}
	if !reflect.DeepEqual(w.Facts(), start) || w.reg[testkit.CardA] != (WakeValue{true, "0"}) || w.anyV[testkit.CardA].Set || w.disk.Any() || strings.Count(strings.Join(w.did, " "), "restart") != 2 {
		t.Fatalf("keadaannya: %+v, catatan %+v, %v", w.f, w.disk, w.did)
	}
	w.noStart = 2
	if d = runWakeStep(w, wakeStep{Card: testkit.CardA}, now); !strings.Contains(d.Error, "Mulai ulang PC ini") || w.reg[testkit.CardA].V != "0" {
		t.Fatalf("dua kali gagal: %+v", d)
	}
	w.reboot = true
	w.deaf = true // Windows: berlaku sesudah PC dimulai ulang
	if d = runWakeStep(w, wakeStep{Card: testkit.CardA}, now); !d.Reboot || d.Error != "" {
		t.Fatalf("perlu dimulai ulang: %+v", d)
	}
}

// Lalu lintas biasa dimatikan sebagai pembangun di langkah yang sama, hanya bila drivernya mengenalnya. Yang semula tidak ada di
// registry menjadi tidak ada lagi, juga saat FarGrip dihapus.
func TestWakeStepUndoesMissingValue(t *testing.T) {
	now := time.Unix(1000, 0)
	for _, remove := range []bool{false, true} {
		w := newFakeWake()
		w.def, w.reg[testkit.CardA] = "0", WakeValue{} // mati menurut bawaan driver
		w.card(testkit.CardA).Any, w.anyV[testkit.CardA] = "on", WakeValue{}
		start := w.Facts()
		d := runWakeStep(w, wakeStep{Card: testkit.CardA, NoFast: true}, now)
		if d.Error != "" || len(d.Changed) != 4 || !slices.Contains(d.Changed, wakeChange{"Ethernet", "any", "on", "off"}) || w.anyV[testkit.CardA] != (WakeValue{true, "0"}) || w.reg[testkit.CardA].V != "1" {
			t.Fatalf("diatur: %+v", d)
		}
		w.did = nil
		if remove {
			if err := RestoreWake(w); err != nil || w.disk != nil || slices.Contains(w.did, "restart") {
				t.Fatalf("dihapus: %v, catatan %+v, %v", err, w.disk, w.did)
			}
			w.Restart(testkit.CardA) // Windows dimulai ulang
		} else if d = runWakeStep(w, wakeStep{Undo: true}, now); d.Error != "" || len(d.Changed) != 4 {
			t.Fatalf("dikembalikan: %+v", d)
		}
		if w.reg[testkit.CardA].Set || w.anyV[testkit.CardA].Set || w.fastV.V != "1" || !reflect.DeepEqual(w.Facts(), start) {
			t.Fatalf("sesudahnya: %v %v %+v", w.reg, w.anyV, w.f)
		}
	}
	w := newFakeWake()
	if err := RestoreWake(w); err != nil || len(w.did) != 0 {
		t.Fatalf("tidak pernah diatur: %v %v", err, w.did)
	}
	runWakeStep(w, wakeStep{Card: testkit.CardA}, now)
	w.f.Cards = w.f.Cards[1:]
	if err := RestoreWake(w); err == nil || !w.disk.Any() {
		t.Fatalf("kartunya tidak terpasang: %v %+v", err, w.disk)
	}
}

// Sesudah langkah Administrator, PC ini mendaftar lagi ke hub, tetapi baru sesudah kartunya kembali.
func TestWakePrepRejoins(t *testing.T) {
	w := newFakeWake()
	var mu sync.Mutex
	mine, joined := []string{"a", "b"}, make(chan int, 9)
	test := NewWakeTester(w, filepath.Join(t.TempDir(), "wake.json"), func() (WakeApp, string, []string) {
		mu.Lock()
		defer mu.Unlock()
		return WakeApp{Conf: WolConf{Home: testHome(1)}}, "", mine
	})
	test.Unit = 5 * time.Millisecond
	test.Again = func() { mu.Lock(); joined <- len(mine); mu.Unlock() }
	p := &WakePrep{Sys: w, Test: test}
	w.onStep = func(args string) error {
		mu.Lock()
		mine = []string{"b"} // kartunya sedang dimulai ulang
		mu.Unlock()
		w.step = wakeStepText(strings.Fields(args)[3], WakeDone{Changed: []wakeChange{}})
		return nil
	}
	if code, _ := p.do(wakePrepIn{Action: "apply", Card: testkit.CardA}); code != 200 {
		t.Fatal(code)
	}
	p.state(false)
	time.Sleep(30 * time.Millisecond)
	mu.Lock()
	mine = []string{"a", "b"}
	mu.Unlock()
	select {
	case n := <-joined:
		if n != 2 {
			t.Fatal("mendaftar sebelum kartunya kembali")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("tidak pernah mendaftar lagi")
	}
	p.state(false)
	time.Sleep(30 * time.Millisecond)
	if len(joined) != 0 {
		t.Fatal("mendaftar lagi untuk laporan yang sama")
	}
}

// Menghapus layanan mengembalikan setelan kartunya, juga bila layanannya sendiri sudah tidak ada.
func TestRestoreWakeOnUninstall(t *testing.T) {
	src, err := testkit.ReadRepo("svc_windows.go")
	if err != nil {
		t.Fatal(err)
	}
	_, body, _ := strings.Cut(strings.ReplaceAll(string(src), "\r\n", "\n"), "\nfunc svcUninstall() error {\n")
	body, _, _ = strings.Cut(body, "\n}\n")
	parts := strings.Split(body, "config.RestoreSASPolicy()")
	if len(parts) != 3 || !strings.Contains(parts[1], "wake.RestoreWakeCards()") || !strings.Contains(parts[2], "wake.RestoreWakeCards()") {
		t.Fatalf("svcUninstall: %s", body)
	}
}

// Switch Hyper-V "external" memindahkan alamat PC ke kartu virtual; yang dibangunkan tetap kartu fisiknya. Lapisan penyaring di atas
// kartu itu, dan VPN yang namanya tidak dikenal, bukan kartu fisik.
func TestWakeCards(t *testing.T) {
	row := func(id, name, dev, mac string, ifType uint32, filter bool) cardRow {
		return cardRow{WakeCard: WakeCard{ID: id, Name: name, Dev: dev, Up: true, Mac: mac}, ifType: ifType, filter: filter}
	}
	rows := []cardRow{
		row("wifi", "Wi-Fi", "Intel(R) Wi-Fi 6 AX201 160MHz", "02:00:00:00:00:01", 71, false),
		row("direct", "Local Area Connection* 1", "Microsoft Wi-Fi Direct Virtual Adapter", "02:00:00:00:00:02", 71, false),
		row("saring", "Ethernet-QoS Packet Scheduler-0000", "Intel(R) Ethernet Connection I219-V-QoS Packet Scheduler-0000", "02:00:00:00:00:03", 6, true),
		row("vpn", "Ethernet 3", "Contoh Secure Access", "02:00:00:00:00:04", 6, false),
		row("switch", "vEthernet (Luar)", "Hyper-V Virtual Ethernet Adapter", "02:00:00:00:00:05", 6, false),
		row("kabel", "Ethernet", "Intel(R) Ethernet Connection I219-V", "02:00:00:00:00:03", 6, false),
		row("loop", "Loopback", "Software Loopback Interface 1", "", 24, false),
		row("wan", "Local Area Connection* 9", "WAN Miniport (IP)", "", 6, false),
		row("kosong", "Ethernet 2", "Realtek PCIe GbE Family Controller", "", 6, false), // drivernya belum memberi alamat MAC
	}
	inst := map[string]string{"kosong": `PCI\VEN_10EC&DEV_8168\3&4`, "wifi": `PCI\VEN_8086&DEV_A0F0\3&1`, "direct": `{5D624F94-8850-40C3-A3FA-A4FD2080BAF3}\VWIFIMP_WFD\4&1`, "vpn": `ROOT\NET\0001`,
		"switch": `ROOT\VMS_MP\0000`, "kabel": `PCI\VEN_8086&DEV_15BC\3&2`, "wan": `SWD\MSRRAS\MS_NDISWANIP`}
	var got []string
	for _, c := range wakeCards(rows, func(id string) string { return inst[id] }) {
		if c.Wired != (c.ID == "kabel") || !c.Up {
			t.Errorf("%+v", c)
		}
		got = append(got, c.ID+" "+c.Mac)
	}
	if want := "kabel 02:00:00:00:00:03, wifi 02:00:00:00:00:01"; strings.Join(got, ", ") != want {
		t.Errorf("%q, harusnya %q", got, want)
	}
}

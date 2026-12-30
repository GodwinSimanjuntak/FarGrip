package main

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	cardA = "{11111111-2222-3333-4444-555555555555}"
	cardB = "{AAAAAAAA-2222-3333-4444-555555555555}"
)

// Dari keadaan kartu dan Windows ke saran di halaman.
func TestWakeAdvice(t *testing.T) {
	good := wakeCard{ID: cardA, Name: "Ethernet", Wired: true, Up: true, Wake: "on", Magic: "on"}
	edit := func(f func(*wakeCard)) wakeCard { c := good; f(&c); return c }
	pc := wakeFacts{Fast: "off", Sleep: true}
	for name, x := range map[string]struct {
		c         wakeCard
		f         wakeFacts
		sleepOnly bool
		fix       bool
		want      string
	}{
		"siap":             {good, pc, false, false, ""},
		"izinnya mati":     {edit(func(c *wakeCard) { c.Wake = "off" }), pc, false, true, ""},
		"paket ajaib mati": {edit(func(c *wakeCard) { c.Magic = "off" }), pc, false, true, ""},
		"paket ajaib mati, kartunya jadi tidak ditawarkan": {edit(func(c *wakeCard) { c.Wake, c.Magic = "no", "off" }), pc, false, true, ""},
		"izinnya terkunci oleh Windows":                    {edit(func(c *wakeCard) { c.Wake, c.Locked = "no", true }), pc, false, false, "locked"},
		"terkunci, paket ajaibnya mati":                    {edit(func(c *wakeCard) { c.Wake, c.Magic, c.Locked = "no", "off", true }), pc, false, true, "locked"},
		"Modern Standby":                                   {good, wakeFacts{Fast: "off", Standby: true}, false, false, "standby"},
		"tidak bisa":                                       {edit(func(c *wakeCard) { c.Wake, c.Magic = "no", "" }), pc, false, false, "nowake"},
		"drivernya tidak menyebut":                         {edit(func(c *wakeCard) { c.Magic = "" }), pc, false, false, "magic"},
		"tanpa kabel":                                      {edit(func(c *wakeCard) { c.Up = false }), pc, false, false, "cable"},
		"Wi-Fi yang putus":                                 {edit(func(c *wakeCard) { c.Wired, c.Up = false, false }), pc, false, false, "wifi"},
		"Fast Startup, tanpa Sleep":                        {good, wakeFacts{Fast: "on"}, false, false, "fast nosleep"},
		"hanya Sleep yang berhasil":                        {good, pc, true, false, "sleep-only"},
	} {
		x.f.Cards = []wakeCard{x.c}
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
	for _, s := range []wakeStep{{Card: cardA}, {Card: cardB, NoFast: true}, {Undo: true}} {
		a := strings.Fields(s.args("0011223344556677"))
		tok, got, err := parseWakeStep(a[2:])
		if a[0] != "setup" || a[1] != "wake" || tok != "0011223344556677" || got != s || err != nil {
			t.Errorf("%+v: %q %+v %v", s, tok, got, err)
		}
	}
	for _, a := range []string{"", "-card", "-card Ethernet", "-card " + cardA + "x", "-card " + cardA + " lain", "-undo -card " + cardA, "-card {1}", "-lain"} {
		if _, s, err := parseWakeStep(strings.Fields(a)); err == nil {
			t.Errorf("%q diterima: %+v", a, s)
		}
	}
}

// fakeWake = Windows tiruan: setelan kartu yang baru berlaku sesudah kartunya dimulai ulang.
type fakeWake struct {
	f        wakeFacts
	reg      map[string]wakeValue // magicVal
	anyV     map[string]wakeValue // patternVal
	def      string               // bawaan driver untuk magicVal yang tidak ada
	noStart  int                  // kartunya gagal dimulai ulang sebanyak ini
	reboot   bool
	fastV    wakeValue
	disk     *wakeOld
	noSave   bool
	deaf     bool // Windows menerima perintahnya tetapi tidak mengubah apa pun
	did      []string
	onStep   func(args string) error
	step     string
	trialSys // dipakai tes jawaban ke halaman
}

func (w *fakeWake) card(id string) *wakeCard {
	for i := range w.f.Cards {
		if w.f.Cards[i].ID == id {
			return &w.f.Cards[i]
		}
	}
	return nil
}

func (w *fakeWake) facts() wakeFacts {
	f := w.f
	f.Cards = slices.Clone(f.Cards)
	return f
}
func (w *fakeWake) vals(name string) map[string]wakeValue {
	if name == patternVal {
		return w.anyV
	}
	return w.reg
}
func (w *fakeWake) value(id, name string) (wakeValue, error) { return w.vals(name)[id], nil }
func (w *fakeWake) setValue(id, name string, v wakeValue) error {
	w.did = append(w.did, map[string]string{magicVal: "magic", patternVal: "biasa"}[name])
	w.vals(name)[id] = v
	return nil
}
func (w *fakeWake) restart(id string) (bool, error) {
	w.did = append(w.did, "restart")
	if w.noStart > 0 {
		w.noStart--
		return false, errors.New("perangkatnya tidak ditemukan")
	}
	onOff := func(v wakeValue, def string) string {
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
	}
	return w.reboot, nil
}
func (w *fakeWake) forget() error { w.disk = nil; return nil }
func (w *fakeWake) setWake(c wakeCard, on bool) error {
	w.did = append(w.did, "wake")
	if x := w.card(c.ID); !w.deaf {
		x.Wake = "off"
		if on {
			x.Wake = "on"
		}
	}
	return nil
}
func (w *fakeWake) fast() (wakeValue, error) { return w.fastV, nil }
func (w *fakeWake) setFast(v wakeValue) error {
	w.did = append(w.did, "fast")
	w.fastV, w.f.Fast = v, "on"
	if v.V == "0" {
		w.f.Fast = "off"
	}
	return nil
}
func (w *fakeWake) load() (wakeOld, error) {
	var o wakeOld
	if w.disk != nil {
		b, _ := json.Marshal(*w.disk)
		json.Unmarshal(b, &o)
	}
	return o, nil
}
func (w *fakeWake) save(o wakeOld) error {
	w.did = append(w.did, "catat")
	if w.noSave {
		return errors.New("disk penuh")
	}
	b, _ := json.Marshal(o)
	w.disk = &wakeOld{}
	return json.Unmarshal(b, w.disk)
}
func (w *fakeWake) old() wakeOld            { o, _ := w.load(); return o }
func (w *fakeWake) admin(args string) error { return w.onStep(args) }
func (w *fakeWake) stepResult(tok string) string {
	r, _ := strings.CutPrefix(w.step, tok+"\n")
	return r
}

func newFakeWake() *fakeWake {
	return &fakeWake{f: wakeFacts{Fast: "on", Sleep: true, Timer: true, Cards: []wakeCard{
		{ID: cardA, Name: "Ethernet", Dev: "Kartu Uji", Wired: true, Up: true, Wake: "off", Magic: "off"},
		{ID: cardB, Name: "Wi-Fi", Dev: "Nirkabel Uji", Up: true, Wake: "off", Magic: "on"}}},
		reg: map[string]wakeValue{cardA: {true, "0"}, cardB: {}}, anyV: map[string]wakeValue{}, fastV: wakeValue{true, "1"}}
}

// Langkah Administrator: nilai semula dicatat sebelum ada yang diubah, laporannya persis yang berubah, dan semuanya bisa
// dikembalikan, juga sesudah diminta dua kali.
func TestWakeStepAppliesAndRestores(t *testing.T) {
	w, now := newFakeWake(), time.Unix(1000, 0)
	start := w.facts()
	d := runWakeStep(w, wakeStep{Card: cardA}, now)
	if want := []wakeChange{{"Ethernet", "wake", "off", "on"}, {"Ethernet", "magic", "off", "on"}}; d.Error != "" || !reflect.DeepEqual(d.Changed, want) {
		t.Fatalf("laporan: %+v", d)
	}
	if got := strings.Join(w.did, " "); got != "catat magic restart wake" {
		t.Fatalf("urutan: %s", got)
	}
	if w.f.Fast != "on" || w.card(cardB).Wake != "off" {
		t.Fatal("yang tidak diminta ikut diubah")
	}
	w.did = nil
	if d = runWakeStep(w, wakeStep{Card: cardA}, now); d.Error != "" || len(d.Changed)+len(w.did) != 0 {
		t.Fatalf("sudah benar semua: %+v %v", d, w.did)
	}
	// diubah lagi oleh orang lain, lalu diatur lagi: yang dicatat tetap nilai paling awal
	w.reg[cardA], w.card(cardA).Magic = wakeValue{true, "0"}, "off"
	w.disk.Cards[cardA] = wakeOldCard{Name: "Ethernet", Wake: "off", Magic: &wakeValue{}}
	if d = runWakeStep(w, wakeStep{Card: cardA, NoFast: true}, now); d.Error != "" || w.f.Fast != "off" || w.disk.Cards[cardA].Magic.Set || w.disk.Fast.V != "1" {
		t.Fatalf("kedua kali: %+v %+v", d, w.disk)
	}
	w.disk.Cards[cardA] = wakeOldCard{Name: "Ethernet", Wake: "off", Magic: &wakeValue{true, "0"}}

	d = runWakeStep(w, wakeStep{Undo: true}, time.Unix(2000, 0))
	if d.Error != "" || len(d.Changed) != 3 || !reflect.DeepEqual(w.facts(), start) || w.reg[cardA] != (wakeValue{true, "0"}) || w.fastV.V != "1" {
		t.Fatalf("dikembalikan: %+v %+v", d, w.f)
	}
	if w.disk.any() || w.disk.At != 2000 {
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
	if d := runWakeStep(w, wakeStep{Card: cardA, NoFast: true}, now); d.Error == "" || strings.Join(w.did, " ") != "catat" {
		t.Errorf("nilai semula tidak tercatat: %+v %v", d, w.did)
	}
	w = newFakeWake()
	w.deaf = true
	if d := runWakeStep(w, wakeStep{Card: cardB}, now); d.Error == "" || len(d.Changed) != 0 {
		t.Errorf("Windows tidak menurut: %+v", d)
	}
	// kartu USB yang sedang dicabut: yang lain dikembalikan, catatannya tetap ada
	w = newFakeWake()
	runWakeStep(w, wakeStep{Card: cardA, NoFast: true}, now)
	w.f.Cards = w.f.Cards[1:]
	if d := runWakeStep(w, wakeStep{Undo: true}, now); !strings.Contains(d.Error, "tidak terpasang") || w.f.Fast != "on" || w.disk.Fast != nil || len(w.disk.Cards) != 1 {
		t.Errorf("kartu yang dicabut: %+v %+v", d, w.disk)
	}
}

// Jawaban ke halaman: izin yang ditolak, laporan permintaan yang ini saja, dan hasil uji dari sebelum setelannya diubah.
func TestWakePrepAnswers(t *testing.T) {
	w := newFakeWake()
	test := newWakeTester(w, filepath.Join(t.TempDir(), "wake.json"), func() (wakeApp, string, []string) { return wakeApp{}, "", nil })
	test.notes.Sleep = &wakeResult{OK: true, At: 500, Card: "Ethernet"}
	p := &wakePrep{sys: w, test: test}
	call := func(method, body string) (int, map[string]any) {
		t.Helper()
		r := httptest.NewRecorder()
		p.serveHTTP(r, httptest.NewRequest(method, "/api/local/wakeprep", strings.NewReader(body)))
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
	if code, out := call("POST", `{"action":"apply","card":"`+cardA+`"}`); code != 400 || out["error"] != wakeUACNo {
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
	if code, out := call("POST", `{"action":"apply","card":"`+cardA+`","noFast":true}`); code != 200 {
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
		want        wakeVerdict
	}{
		{"kartu jaringan", sleep, 1004, 1036, "card", wakeVerdict{"ok", ""}},
		{"kartu jaringan, lama sesudahnya: lalu lintas biasa", bare, 1004, 1000 + 3*3600, "card", wakeVerdict{"fail", "late"}},
		{"kartu jaringan, penjaganya terlambat", sleep, 1004, 1110, "card", wakeVerdict{"ok", ""}},
		{"tanpa catatan, tepat waktunya", sleep, 1004, 1036, "", wakeVerdict{"ok", ""}},
		{"tanpa catatan, 30 detik sesudah sinyal", sleep, 1004, 1060, "", wakeVerdict{"", "unsure"}},
		{"pengatur waktu", sleep, 1004, 1181, "timer", wakeVerdict{"fail", "timer"}},
		{"pengatur waktu, tanpa catatan", sleep, 1004, 1180, "", wakeVerdict{"fail", "timer"}},
		{"tombol, karena tidak bangun", bare, 1004, 1300, "button", wakeVerdict{"fail", "late"}},
		{"lama sesudahnya, tanpa catatan", bare, 1004, 1300, "", wakeVerdict{"fail", "late"}},
		{"mouse sebelum sinyalnya", sleep, 1004, 1012, "other", wakeVerdict{"", "early"}},
		{"keyboard tepat waktunya", sleep, 1004, 1036, "other", wakeVerdict{"", "other"}},
		{"jadwal Windows tepat waktunya", sleep, 1004, 1036, "timer", wakeVerdict{"", "other"}},
		{"tidurnya terlambat", sleep, 1031, 1040, "card", wakeVerdict{"", "slow"}},
		{"tidak tidur", sleep, 0, 0, "", wakeVerdict{"", "stayed"}},
	} {
		if got := judgeSleep(x.t, x.slept, x.woke, x.src); got != x.want {
			t.Errorf("Sleep, %s: %+v", x.name, got)
		}
	}
	off := wakeTrial{Kind: "off", Dev: "Kartu Uji", Sent: 1000, Delay: 60}
	boot := func(at ...int64) (ev []wakeEvent) { // berhenti, lalu mulai
		for i, x := range at {
			ev = append(ev, wakeEvent{Source: evCore, ID: 13, At: x})
			if i%2 == 1 {
				ev[i] = wakeEvent{Source: evBoot, ID: 27, At: x}
			}
		}
		return ev
	}
	for _, x := range []struct {
		name string
		t    wakeTrial
		ev   []wakeEvent
		want wakeVerdict
	}{
		{"menyala, sebabnya tidak tercatat", off, boot(1015, 1075), wakeVerdict{"", "ask"}},
		{"tombol daya 60 detik sesudah sinyal", off, boot(1015, 1132), wakeVerdict{"", "ask"}},
		{"menyala, BIOS-nya lambat", off, boot(1015, 1170), wakeVerdict{"", "ask"}},
		{"Fast Startup, kartunya disebut", off, []wakeEvent{{evWake, 1, 1075, 5, "Kartu Uji"}}, wakeVerdict{"ok", ""}},
		{"Fast Startup, tombol daya", off, []wakeEvent{{evBoot, 27, 1130, 0, ""}, {evWake, 1, 1133, 1, ""}}, wakeVerdict{"", "other"}},
		{"Fast Startup, tanpa sebab", off, []wakeEvent{{evWake, 1, 1075, 0, ""}}, wakeVerdict{"", "ask"}},
		{"hanya Kernel-General 12", off, []wakeEvent{{evCore, 13, 1015, 0, ""}, {evCore, 12, 1075, 0, ""}}, wakeVerdict{"", "ask"}},
		{"kartunya disebut, tetapi untuk Sleep berjam-jam sesudahnya", off, append(boot(1015, 1075), wakeEvent{evWake, 1, 9000, 5, "Kartu Uji"}), wakeVerdict{"", "ask"}},
		{"dinyalakan orang", off, boot(1015, 4000), wakeVerdict{"fail", "late"}},
		{"menyala lagi sesudahnya", off, boot(1015, 1075, 5000, 6000), wakeVerdict{"", "ask"}},
		{"Shut down-nya lama", off, boot(1080, 1090), wakeVerdict{"", "slow"}},
		{"dimulai ulang", off, boot(1010, 1030), wakeVerdict{"", "early"}},
		{"tidak tercatat", off, boot(500, 600), wakeVerdict{"", "unlogged"}},
		{"Sleep, lalu harus dimulai ulang", sleep, boot(0, 2000), wakeVerdict{"fail", "late"}},
		{"Sleep, aplikasinya tertutup", sleep, nil, wakeVerdict{"", "cut"}},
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
	want := []wakeEvent{{evBoot, 27, at("2026-12-17T08:01:10Z"), 0, ""}, {evWake, 1, at("2026-12-17T09:00:40Z"), 5, "Kartu Uji"}}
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

// fakeTrial = PC tiruan yang tidur, dengan jam yang bisa dimajukan.
type fakeTrial struct {
	t     *wakeTester
	clock int64
	wake  int64 // detik ia bangun lagi; 0 = Sleep ditolak
	src   string
	armed int64
	noArm bool
	saved wakeNotes // isi wake.json saat PC ini tidur
	said  string
	log   []wakeEvent
}

func (f *fakeTrial) arm(at time.Time) (func(), bool) {
	if f.noArm {
		return nil, false
	}
	f.armed = at.Unix()
	return func() {}, true
}
func (f *fakeTrial) sleep() error {
	f.said += "tidur "
	b, _ := os.ReadFile(f.t.path)
	json.Unmarshal(b, &f.saved)
	if f.wake == 0 {
		return errors.New("tidak bisa")
	}
	f.t.mu.Lock()
	f.clock += 5
	f.t.mu.Unlock()
	f.t.event(pbtSuspend)
	f.t.mu.Lock()
	f.clock = f.wake
	f.t.mu.Unlock()
	f.t.event(pbtResumeAutomatic)
	f.t.event(pbtResumeSuspend)
	return nil
}
func (f *fakeTrial) off(fast bool) error {
	f.said += "mati "
	if fast {
		f.said += "cepat "
	}
	return nil
}
func (f *fakeTrial) events(int64) []wakeEvent {
	if f.log != nil {
		return f.log
	}
	return []wakeEvent{{evWake, 1, f.wake + 1, 5, f.src}}
}

// Ujinya dari ujung ke ujung dengan hub sungguhan: penjaga di jaringan ini mendapat perintah berjeda untuk PC ini sendiri,
// lalu PC ini tidur dan hasilnya tersimpan. Tanpa penjaga yang cocok, PC ini tidak pernah ditidurkan.
func TestWakeTrial(t *testing.T) {
	h := newBangunHub(t)
	home, tok := testHome(1), h.token(wakerMail)
	h.host(wolTarget, tok, wolKey, home, wolMacs, false) // PC ini
	sent := &wolSent{}
	app := wakeApp{hub: func() (string, string) { return h.url, "" }, conf: wolConf{Token: tok, Ring: wolRing, Home: home}, send: sent.send, reg: true}
	mine := wolMacs
	path := filepath.Join(t.TempDir(), "wake.json")
	f := &fakeTrial{clock: 1000, wake: 1036, src: "Kartu Uji"}
	open := func() *wakeTester {
		x := newWakeTester(f, path, func() (wakeApp, string, []string) { return app, wolTarget, mine })
		x.unit = time.Millisecond
		x.now = func() time.Time { return time.Unix(f.clock, 0) }
		f.t = x
		return x
	}
	w := open()
	pc := wakeFacts{Sleep: true, Timer: true, Fast: "on"}
	card := wakeCard{ID: cardA, Name: "Ethernet", Dev: "Kartu Uji", Up: true}
	why := func(want string) {
		t.Helper()
		if g := w.guard("sleep"); g.Why != want {
			t.Fatalf("sebab %q, harusnya %q (%+v)", g.Why, want, g)
		}
	}
	why("none")
	far, _ := h.host("200000009", h.token(wakerMail), wolKey, testHome(2), nil, false) // menyala, tapi di jaringan lain
	why("none")
	old := h.dial(Msg{T: "register", ID: "200000001", Key: strings.Repeat("k", 32), Token: h.token(wakerMail), Wol: wolRelay, Nets: wolRing.tags(home)})
	old.expect(t, "registered")
	why("old")
	joins := 0
	w.again = func() { joins++ }
	mine = wolMacs[:1] // kartunya berganti, hub belum tahu: tanda tangannya masih cocok, tetapi sinyalnya untuk kartu yang lama
	why("off")
	why("off")
	if joins != 1 {
		t.Fatalf("mendaftar lagi %d kali, harusnya sekali", joins)
	}
	mine = []string{wolMacs[1], wolMacs[0]} // urutan dari Windows bisa berganti
	why("old")
	mine = nil
	why("off")
	mine, app.conf.Token = wolMacs, ""
	why("login")
	app.conf.Token = tok
	app.conf.Ring = nil
	why("key")
	app.conf.Ring = wolRing
	if code, out := w.start("sleep", card, pc, false); code != 409 || out.(wakeGuard).Why != "old" || f.said != "" || w.view(0).Trial != nil {
		t.Fatalf("tanpa penjaga yang cocok: %d %+v %q", code, out, f.said)
	}

	in := h.dial(guardRegister(h.guardCred(tok, "Raspberry", ""), wolConf{Ring: wolRing, Home: home}))
	in.expect(t, "registered")
	why("")
	wait := func() wakeNotes {
		t.Helper()
		for range 500 {
			if n := w.view(pc.changed); n.Trial == nil {
				return n
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatal("ujinya tidak pernah selesai")
		return wakeNotes{}
	}
	rested := func() {
		h.mu.Lock()
		for _, g := range h.guards {
			g.laterAt = time.Time{}
		}
		h.mu.Unlock()
	}
	loose := card
	loose.Up = false // kabelnya dicabut: perintahnya akan sampai lewat kartu lain, dan hasilnya bukan milik kartu ini
	if code, out := w.start("sleep", loose, pc, false); code != 409 || out.(wakeGuard).Why != "down" || f.said != "" || w.view(0).Trial != nil {
		t.Fatalf("kartu yang tidak tersambung diuji: %d %+v, %q", code, out, f.said)
	}
	if code, out := w.start("sleep", card, pc, false); code != 200 || out.(map[string]any)["timer"] != true {
		t.Fatalf("mulai: %d %v", code, out)
	}
	if m := in.expect(t, "wol"); m.Delay != 30 || m.ID != wolTarget || !slices.Equal(m.Macs, wolMacs) {
		t.Fatalf("perintahnya: %+v", m)
	}
	n := wait()
	if n.Sleep == nil || !n.Sleep.OK || n.Sleep.Card != "Ethernet" || n.Sleep.Via != "" || n.Last == nil || n.Last.State != "ok" || n.Off != nil || f.armed != 1180 || f.saved.Trial == nil || f.saved.Trial.Timer != 1180 || len(sent.macs) != 0 {
		t.Fatalf("berhasil: %+v, pengatur waktu %d, paket dari PC ini %v", n, f.armed, sent.macs)
	}
	w = open() // dibaca lagi dari berkasnya
	if n = w.view(0); n.Sleep == nil || !n.Sleep.OK {
		t.Fatalf("tidak tersimpan: %+v", n)
	}
	w.seen()
	if n = open().view(0); n.Last != nil || n.Sleep == nil {
		t.Fatalf("sesudah dibaca: %+v", n)
	}

	// dijanjikan bangun sendiri, tetapi pengatur waktunya tidak bisa dipasang: penjaga belum disuruh apa pun, dan ditanya lagi
	w = open()
	rested()
	f.said, f.noArm = "", true
	if code, out := w.start("sleep", card, pc, true); code != 409 || out.(map[string]string)["why"] != "timer" || w.view(0).Trial != nil {
		t.Fatalf("pengatur waktu yang tidak bisa dipasang: %d %v", code, out)
	}
	in.none(t, "wol", 60*time.Millisecond)
	if f.said != "" {
		t.Fatalf("PC ini tetap ditidurkan: %q", f.said)
	}
	f.noArm = false

	// gagal: Windows yang membangunkannya
	w = open()
	rested()
	f.clock, f.wake, f.src = 2000, 2180, ""
	pc.changed = 77
	w.start("sleep", card, pc, false)
	if n = wait(); n.Sleep == nil || n.Sleep.OK || n.Last.Why != "timer" {
		t.Fatalf("gagal: %+v", n)
	}
	if n = w.view(0); n.Sleep != nil { // layanannya dihapus: setelan semulanya kembali, dan catatannya hilang
		t.Fatalf("hasil untuk setelan yang sudah dikembalikan: %+v", n.Sleep)
	}
	// Sleep yang ditolak Windows tidak menghapus hasil itu
	rested()
	f.clock, f.wake = 3000, 0
	w.start("sleep", card, pc, false)
	if n = wait(); n.Sleep == nil || n.Sleep.At != 2180 || n.Last.State != "" || n.Last.Why != "stayed" {
		t.Fatalf("Sleep ditolak: %+v", n)
	}

	// kabel dan Wi-Fi sama-sama tersambung: Windows menyebut kartu yang lain, dan itu tetap sinyalnya
	rested()
	pc.Cards = []wakeCard{card, {ID: cardB, Name: "Wi-Fi", Dev: "Nirkabel Uji"}}
	f.clock, f.wake, f.src = 3500, 3536, "Nirkabel Uji"
	w.start("sleep", card, pc, false)
	if n = wait(); n.Sleep == nil || !n.Sleep.OK || n.Sleep.Card != "Wi-Fi" || n.Sleep.Via != "Wi-Fi" || n.Last.Card != "Wi-Fi" {
		t.Fatalf("kartu lain: %+v %+v", n.Sleep, n.Last)
	}

	// Shut down: dinilai saat aplikasinya dimulai lagi
	rested()
	f.clock, f.said = 4000, ""
	w.unit = time.Hour / 1000 // PC-nya "mati" sebelum menit ujinya habis
	if code, out := w.start("off", card, pc, false); code != 200 || out.(map[string]any)["timer"] != false {
		t.Fatalf("Shut down: %d %v", code, out)
	}
	if code, _ := w.start("off", card, pc, false); code != 409 {
		t.Fatalf("uji kedua selagi yang pertama jalan: %d", code)
	}
	if b, _ := os.ReadFile(path); !strings.Contains(string(b), `"kind":"off"`) {
		t.Fatalf("ujinya belum tercatat saat PC mati: %s", b)
	}
	w = open()
	f.log, f.clock = []wakeEvent{{evCore, 13, 4015, 0, ""}, {evBoot, 27, 4075, 0, ""}}, 9000
	w.resume()
	// jamnya cocok, tetapi tombol daya bisa saja ditekan: ditanyakan, dan belum disimpan sebelum dijawab
	w.seen()
	w = open()
	if n = w.view(77); n.Trial != nil || n.Off != nil || n.Last == nil || n.Last.Why != whyAsk || n.Last.Kind != "off" || n.Last.Sent != 4000 {
		t.Fatalf("Shut down: %+v", n)
	}
	saved, _ := os.ReadFile(path)
	for self, want := range map[bool]wakeVerdict{true: {"ok", ""}, false: {"fail", "pressed"}} {
		os.WriteFile(path, saved, 0o600)
		w = open()
		if code, _ := w.answer(self, 76); code != 409 || w.view(77).Off != nil {
			t.Fatalf("dijawab sesudah setelannya berubah: %d", code)
		}
		if code, _ := w.answer(self, 77); code != 200 {
			t.Fatalf("jawaban %v: %d", self, code)
		}
		if code, _ := w.answer(self, 77); code != 409 {
			t.Fatalf("dijawab dua kali: %d", code)
		}
		if n = open().view(77); n.Off == nil || n.Off.OK != self || n.Off.At != 9000 || n.Off.Card != "Ethernet" || n.Last.wakeVerdict != want {
			t.Fatalf("menyala sendiri %v: %+v", self, n)
		}
	}
	if n = w.view(78); n.Off != nil || n.Sleep != nil {
		t.Fatalf("setelannya diubah sesudah diuji: %+v", n)
	}
	far.none(t, "wol", 10*time.Millisecond)
}

// Penjaga yang tidak memastikan sudah menerima perintahnya: PC ini tidak pernah ditidurkan. Halaman boleh bertanya selama itu.
func TestWakeTrialUnconfirmed(t *testing.T) {
	h := newBangunHub(t)
	home, tok := testHome(1), h.token(wakerMail)
	h.host(wolTarget, tok, wolKey, home, wolMacs, false)
	c := hubDial(t, "ws"+strings.TrimPrefix(h.url, "http")+"/ws/host")
	c.WriteJSON(guardRegister(h.guardCred(tok, "Raspberry", ""), wolConf{Ring: wolRing, Home: home}))
	in := hubInbox(c)
	in.expect(t, "registered")
	go func() {
		for m := range in {
			if m.T == "wol" {
				c.WriteJSON(Msg{T: "wol", SID: m.SID, Reason: "no"})
			}
		}
	}()
	app := wakeApp{hub: func() (string, string) { return h.url, "" }, conf: wolConf{Token: tok, Ring: wolRing, Home: home}, send: func([]string) int { return 0 }, reg: true}
	f := &fakeTrial{clock: 1000, wake: 1036}
	w := newWakeTester(f, filepath.Join(t.TempDir(), "wake.json"), func() (wakeApp, string, []string) { return app, wolTarget, wolMacs })
	w.unit, f.t = time.Millisecond, w
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for {
			select {
			case <-stop:
				return
			default:
				json.Marshal(w.view(0))
			}
		}
	}()
	code, out := w.start("sleep", wakeCard{Name: "Ethernet", Up: true}, wakeFacts{Sleep: true, Timer: true}, true)
	time.Sleep(30 * time.Millisecond)
	if m, _ := out.(map[string]string); code != 409 || !strings.Contains(m["error"], "tidak memastikan") || f.said != "" || w.view(0).Trial != nil {
		t.Fatalf("%d %v, PC: %q", code, out, f.said)
	}
}

// Kartu yang tidak mau dimulai ulang: setelannya dikembalikan, supaya PC ini tidak kehilangan jaringannya, dan itu dilaporkan.
func TestWakeRestartFails(t *testing.T) {
	now := time.Unix(1000, 0)
	w := newFakeWake()
	w.card(cardA).Any, w.anyV[cardA] = "on", wakeValue{}
	start := w.facts()
	w.noStart = 1
	d := runWakeStep(w, wakeStep{Card: cardA}, now)
	if !strings.Contains(d.Error, "mulai ulang kartu jaringan: perangkatnya tidak ditemukan") || !strings.Contains(d.Error, "sudah dikembalikan") || len(d.Changed) != 0 {
		t.Fatalf("laporan: %+v", d)
	}
	if !reflect.DeepEqual(w.facts(), start) || w.reg[cardA] != (wakeValue{true, "0"}) || w.anyV[cardA].Set || w.disk.any() || strings.Count(strings.Join(w.did, " "), "restart") != 2 {
		t.Fatalf("keadaannya: %+v, catatan %+v, %v", w.f, w.disk, w.did)
	}
	w.noStart = 2
	if d = runWakeStep(w, wakeStep{Card: cardA}, now); !strings.Contains(d.Error, "Mulai ulang PC ini") || w.reg[cardA].V != "0" {
		t.Fatalf("dua kali gagal: %+v", d)
	}
	w.reboot = true
	w.deaf = true // Windows: berlaku sesudah PC dimulai ulang
	if d = runWakeStep(w, wakeStep{Card: cardA}, now); !d.Reboot || d.Error != "" {
		t.Fatalf("perlu dimulai ulang: %+v", d)
	}
}

// Lalu lintas biasa dimatikan sebagai pembangun di langkah yang sama, hanya bila drivernya mengenalnya. Yang semula tidak ada di
// registry menjadi tidak ada lagi, juga saat FarGrip dihapus.
func TestWakeStepUndoesMissingValue(t *testing.T) {
	now := time.Unix(1000, 0)
	for _, remove := range []bool{false, true} {
		w := newFakeWake()
		w.def, w.reg[cardA] = "0", wakeValue{} // mati menurut bawaan driver
		w.card(cardA).Any, w.anyV[cardA] = "on", wakeValue{}
		start := w.facts()
		d := runWakeStep(w, wakeStep{Card: cardA, NoFast: true}, now)
		if d.Error != "" || len(d.Changed) != 4 || !slices.Contains(d.Changed, wakeChange{"Ethernet", "any", "on", "off"}) || w.anyV[cardA] != (wakeValue{true, "0"}) || w.reg[cardA].V != "1" {
			t.Fatalf("diatur: %+v", d)
		}
		w.did = nil
		if remove {
			if err := restoreWake(w); err != nil || w.disk != nil || slices.Contains(w.did, "restart") {
				t.Fatalf("dihapus: %v, catatan %+v, %v", err, w.disk, w.did)
			}
			w.restart(cardA) // Windows dimulai ulang
		} else if d = runWakeStep(w, wakeStep{Undo: true}, now); d.Error != "" || len(d.Changed) != 4 {
			t.Fatalf("dikembalikan: %+v", d)
		}
		if w.reg[cardA].Set || w.anyV[cardA].Set || w.fastV.V != "1" || !reflect.DeepEqual(w.facts(), start) {
			t.Fatalf("sesudahnya: %v %v %+v", w.reg, w.anyV, w.f)
		}
	}
	w := newFakeWake()
	if err := restoreWake(w); err != nil || len(w.did) != 0 {
		t.Fatalf("tidak pernah diatur: %v %v", err, w.did)
	}
	runWakeStep(w, wakeStep{Card: cardA}, now)
	w.f.Cards = w.f.Cards[1:]
	if err := restoreWake(w); err == nil || !w.disk.any() {
		t.Fatalf("kartunya tidak terpasang: %v %+v", err, w.disk)
	}
}

// Sesudah langkah Administrator, PC ini mendaftar lagi ke hub, tetapi baru sesudah kartunya kembali.
func TestWakePrepRejoins(t *testing.T) {
	w := newFakeWake()
	var mu sync.Mutex
	mine, joined := []string{"a", "b"}, make(chan int, 9)
	test := newWakeTester(w, filepath.Join(t.TempDir(), "wake.json"), func() (wakeApp, string, []string) {
		mu.Lock()
		defer mu.Unlock()
		return wakeApp{conf: wolConf{Home: testHome(1)}}, "", mine
	})
	test.unit = 5 * time.Millisecond
	test.again = func() { mu.Lock(); joined <- len(mine); mu.Unlock() }
	p := &wakePrep{sys: w, test: test}
	w.onStep = func(args string) error {
		mu.Lock()
		mine = []string{"b"} // kartunya sedang dimulai ulang
		mu.Unlock()
		w.step = wakeStepText(strings.Fields(args)[3], wakeDone{Changed: []wakeChange{}})
		return nil
	}
	if code, _ := p.do(wakePrepIn{Action: "apply", Card: cardA}); code != 200 {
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
	src, err := os.ReadFile("svc_windows.go")
	if err != nil {
		t.Fatal(err)
	}
	_, body, _ := strings.Cut(strings.ReplaceAll(string(src), "\r\n", "\n"), "\nfunc svcUninstall() error {\n")
	body, _, _ = strings.Cut(body, "\n}\n")
	parts := strings.Split(body, "restoreSASPolicy()")
	if len(parts) != 3 || !strings.Contains(parts[1], "restoreWakeCards()") || !strings.Contains(parts[2], "restoreWakeCards()") {
		t.Fatalf("svcUninstall: %s", body)
	}
}

// Switch Hyper-V "external" memindahkan alamat PC ke kartu virtual; yang dibangunkan tetap kartu fisiknya. Lapisan penyaring di atas
// kartu itu, dan VPN yang namanya tidak dikenal, bukan kartu fisik.
func TestWakeCards(t *testing.T) {
	row := func(id, name, dev, mac string, ifType uint32, filter bool) cardRow {
		return cardRow{wakeCard: wakeCard{ID: id, Name: name, Dev: dev, Up: true, mac: mac}, ifType: ifType, filter: filter}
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
		got = append(got, c.ID+" "+c.mac)
	}
	if want := "kabel 02:00:00:00:00:03, wifi 02:00:00:00:00:01"; strings.Join(got, ", ") != want {
		t.Errorf("%q, harusnya %q", got, want)
	}
}

package hub

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"fargrip/internal/proto"
	"fargrip/internal/testkit"
	"fargrip/internal/wake"
	"fargrip/internal/winapi"
)

// fakeTrial = PC tiruan yang tidur, dengan jam yang bisa dimajukan.
type fakeTrial struct {
	t     *wake.WakeTester
	clock int64
	wake  int64 // detik ia bangun lagi; 0 = Sleep ditolak
	src   string
	armed int64
	noArm bool
	saved wake.WakeNotes // isi wake.json saat PC ini tidur
	said  string
	log   []wake.WakeEvent
}

func (f *fakeTrial) Arm(at time.Time) (func(), bool) {
	if f.noArm {
		return nil, false
	}
	f.armed = at.Unix()
	return func() {}, true
}

func (f *fakeTrial) Sleep() error {
	f.said += "tidur "
	b, _ := os.ReadFile(f.t.Path)
	json.Unmarshal(b, &f.saved)
	if f.wake == 0 {
		return errors.New("tidak bisa")
	}
	f.t.Mu.Lock()
	f.clock += 5
	f.t.Mu.Unlock()
	f.t.Event(winapi.PbtSuspend)
	f.t.Mu.Lock()
	f.clock = f.wake
	f.t.Mu.Unlock()
	f.t.Event(winapi.PbtResumeAutomatic)
	f.t.Event(winapi.PbtResumeSuspend)
	return nil
}

func (f *fakeTrial) Off(fast bool) error {
	f.said += "mati "
	if fast {
		f.said += "cepat "
	}
	return nil
}

func (f *fakeTrial) Events(int64) []wake.WakeEvent {
	if f.log != nil {
		return f.log
	}
	return []wake.WakeEvent{{Source: wake.EvWake, ID: 1, At: f.wake + 1, Type: 5, Text: f.src}}
}

// Ujinya dari ujung ke ujung dengan hub sungguhan: penjaga di jaringan ini mendapat perintah berjeda untuk PC ini sendiri,
// lalu PC ini tidur dan hasilnya tersimpan. Tanpa penjaga yang cocok, PC ini tidak pernah ditidurkan.
func TestWakeTrial(t *testing.T) {
	h := newBangunHub(t)
	home, tok := testHome(1), h.token(wakerMail)
	h.host(testkit.WolTarget, tok, testkit.WolKey, home, testkit.WolMacs, false) // PC ini
	sent := &testkit.WolSent{}
	app := wake.WakeApp{Hub: func() (string, string) { return h.url, "" }, Conf: wake.WolConf{Token: tok, Ring: wolRing, Home: home}, Send: sent.Send, Reg: true}
	mine := testkit.WolMacs
	path := filepath.Join(t.TempDir(), "wake.json")
	f := &fakeTrial{clock: 1000, wake: 1036, src: "Kartu Uji"}
	open := func() *wake.WakeTester {
		x := wake.NewWakeTester(f, path, func() (wake.WakeApp, string, []string) { return app, testkit.WolTarget, mine })
		x.Unit = time.Millisecond
		x.Now = func() time.Time { return time.Unix(f.clock, 0) }
		f.t = x
		return x
	}
	w := open()
	pc := wake.WakeFacts{Sleep: true, Timer: true, Fast: "on"}
	card := wake.WakeCard{ID: testkit.CardA, Name: "Ethernet", Dev: "Kartu Uji", Up: true}
	why := func(want string) {
		t.Helper()
		if g := w.Guard("sleep"); g.Why != want {
			t.Fatalf("sebab %q, harusnya %q (%+v)", g.Why, want, g)
		}
	}
	why("none")
	far, _ := h.host("200000009", h.token(wakerMail), testkit.WolKey, testHome(2), nil, false) // menyala, tapi di jaringan lain
	why("none")
	old := h.dial(proto.Msg{T: "register", ID: "200000001", Key: strings.Repeat("k", 32), Token: h.token(wakerMail), Wol: wake.WolRelay, Nets: wolRing.Tags(home)})
	old.expect(t, "registered")
	why("old")
	joins := 0
	w.Again = func() { joins++ }
	mine = testkit.WolMacs[:1] // kartunya berganti, hub belum tahu: tanda tangannya masih cocok, tetapi sinyalnya untuk kartu yang lama
	why("off")
	why("off")
	if joins != 1 {
		t.Fatalf("mendaftar lagi %d kali, harusnya sekali", joins)
	}
	mine = []string{testkit.WolMacs[1], testkit.WolMacs[0]} // urutan dari Windows bisa berganti
	why("old")
	mine = nil
	why("off")
	mine, app.Conf.Token = testkit.WolMacs, ""
	why("login")
	app.Conf.Token = tok
	app.Conf.Ring = nil
	why("key")
	app.Conf.Ring = wolRing
	if code, out := w.Start("sleep", card, pc, false); code != 409 || out.(wake.WakeGuard).Why != "old" || f.said != "" || w.View(0).Trial != nil {
		t.Fatalf("tanpa penjaga yang cocok: %d %+v %q", code, out, f.said)
	}

	in := h.dial(wake.GuardRegister(h.guardCred(tok, "Raspberry", ""), wake.WolConf{Ring: wolRing, Home: home}))
	in.expect(t, "registered")
	why("")
	wait := func() wake.WakeNotes {
		t.Helper()
		for range 500 {
			if n := w.View(pc.Changed); n.Trial == nil {
				return n
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatal("ujinya tidak pernah selesai")
		return wake.WakeNotes{}
	}
	rested := func() {
		h.Mu.Lock()
		for _, g := range h.guards {
			g.laterAt = time.Time{}
		}
		h.Mu.Unlock()
	}
	loose := card
	loose.Up = false // kabelnya dicabut: perintahnya akan sampai lewat kartu lain, dan hasilnya bukan milik kartu ini
	if code, out := w.Start("sleep", loose, pc, false); code != 409 || out.(wake.WakeGuard).Why != "down" || f.said != "" || w.View(0).Trial != nil {
		t.Fatalf("kartu yang tidak tersambung diuji: %d %+v, %q", code, out, f.said)
	}
	if code, out := w.Start("sleep", card, pc, false); code != 200 || out.(map[string]any)["timer"] != true {
		t.Fatalf("mulai: %d %v", code, out)
	}
	if m := in.expect(t, "wol"); m.Delay != 30 || m.ID != testkit.WolTarget || !slices.Equal(m.Macs, testkit.WolMacs) {
		t.Fatalf("perintahnya: %+v", m)
	}
	n := wait()
	if n.Sleep == nil || !n.Sleep.OK || n.Sleep.Card != "Ethernet" || n.Sleep.Via != "" || n.Last == nil || n.Last.State != "ok" || n.Off != nil || f.armed != 1180 || f.saved.Trial == nil || f.saved.Trial.Timer != 1180 || len(sent.Macs) != 0 {
		t.Fatalf("berhasil: %+v, pengatur waktu %d, paket dari PC ini %v", n, f.armed, sent.Macs)
	}
	w = open() // dibaca lagi dari berkasnya
	if n = w.View(0); n.Sleep == nil || !n.Sleep.OK {
		t.Fatalf("tidak tersimpan: %+v", n)
	}
	w.Seen()
	if n = open().View(0); n.Last != nil || n.Sleep == nil {
		t.Fatalf("sesudah dibaca: %+v", n)
	}

	// dijanjikan bangun sendiri, tetapi pengatur waktunya tidak bisa dipasang: penjaga belum disuruh apa pun, dan ditanya lagi
	w = open()
	rested()
	f.said, f.noArm = "", true
	if code, out := w.Start("sleep", card, pc, true); code != 409 || out.(map[string]string)["why"] != "timer" || w.View(0).Trial != nil {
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
	pc.Changed = 77
	w.Start("sleep", card, pc, false)
	if n = wait(); n.Sleep == nil || n.Sleep.OK || n.Last.Why != "timer" {
		t.Fatalf("gagal: %+v", n)
	}
	if n = w.View(0); n.Sleep != nil { // layanannya dihapus: setelan semulanya kembali, dan catatannya hilang
		t.Fatalf("hasil untuk setelan yang sudah dikembalikan: %+v", n.Sleep)
	}
	// Sleep yang ditolak Windows tidak menghapus hasil itu
	rested()
	f.clock, f.wake = 3000, 0
	w.Start("sleep", card, pc, false)
	if n = wait(); n.Sleep == nil || n.Sleep.At != 2180 || n.Last.State != "" || n.Last.Why != "stayed" {
		t.Fatalf("Sleep ditolak: %+v", n)
	}

	// kabel dan Wi-Fi sama-sama tersambung: Windows menyebut kartu yang lain, dan itu tetap sinyalnya
	rested()
	pc.Cards = []wake.WakeCard{card, {ID: testkit.CardB, Name: "Wi-Fi", Dev: "Nirkabel Uji"}}
	f.clock, f.wake, f.src = 3500, 3536, "Nirkabel Uji"
	w.Start("sleep", card, pc, false)
	if n = wait(); n.Sleep == nil || !n.Sleep.OK || n.Sleep.Card != "Wi-Fi" || n.Sleep.Via != "Wi-Fi" || n.Last.Card != "Wi-Fi" {
		t.Fatalf("kartu lain: %+v %+v", n.Sleep, n.Last)
	}

	// Shut down: dinilai saat aplikasinya dimulai lagi
	rested()
	f.clock, f.said = 4000, ""
	w.Unit = time.Hour / 1000 // PC-nya "mati" sebelum menit ujinya habis
	if code, out := w.Start("off", card, pc, false); code != 200 || out.(map[string]any)["timer"] != false {
		t.Fatalf("Shut down: %d %v", code, out)
	}
	if code, _ := w.Start("off", card, pc, false); code != 409 {
		t.Fatalf("uji kedua selagi yang pertama jalan: %d", code)
	}
	if b, _ := os.ReadFile(path); !strings.Contains(string(b), `"kind":"off"`) {
		t.Fatalf("ujinya belum tercatat saat PC mati: %s", b)
	}
	w = open()
	f.log, f.clock = []wake.WakeEvent{{Source: wake.EvCore, ID: 13, At: 4015, Type: 0, Text: ""}, {Source: wake.EvBoot, ID: 27, At: 4075, Type: 0, Text: ""}}, 9000
	w.Resume()
	// jamnya cocok, tetapi tombol daya bisa saja ditekan: ditanyakan, dan belum disimpan sebelum dijawab
	w.Seen()
	w = open()
	if n = w.View(77); n.Trial != nil || n.Off != nil || n.Last == nil || n.Last.Why != wake.WhyAsk || n.Last.Kind != "off" || n.Last.Sent != 4000 {
		t.Fatalf("Shut down: %+v", n)
	}
	saved, _ := os.ReadFile(path)
	for self, want := range map[bool]wake.WakeVerdict{true: {State: "ok", Why: ""}, false: {State: "fail", Why: "pressed"}} {
		os.WriteFile(path, saved, 0o600)
		w = open()
		if code, _ := w.Answer(self, 76); code != 409 || w.View(77).Off != nil {
			t.Fatalf("dijawab sesudah setelannya berubah: %d", code)
		}
		if code, _ := w.Answer(self, 77); code != 200 {
			t.Fatalf("jawaban %v: %d", self, code)
		}
		if code, _ := w.Answer(self, 77); code != 409 {
			t.Fatalf("dijawab dua kali: %d", code)
		}
		if n = open().View(77); n.Off == nil || n.Off.OK != self || n.Off.At != 9000 || n.Off.Card != "Ethernet" || n.Last.WakeVerdict != want {
			t.Fatalf("menyala sendiri %v: %+v", self, n)
		}
	}
	if n = w.View(78); n.Off != nil || n.Sleep != nil {
		t.Fatalf("setelannya diubah sesudah diuji: %+v", n)
	}
	far.none(t, "wol", 10*time.Millisecond)
}

// Penjaga yang tidak memastikan sudah menerima perintahnya: PC ini tidak pernah ditidurkan. Halaman boleh bertanya selama itu.
func TestWakeTrialUnconfirmed(t *testing.T) {
	h := newBangunHub(t)
	home, tok := testHome(1), h.token(wakerMail)
	h.host(testkit.WolTarget, tok, testkit.WolKey, home, testkit.WolMacs, false)
	c := testkit.HubDial(t, "ws"+strings.TrimPrefix(h.url, "http")+"/ws/host")
	c.WriteJSON(wake.GuardRegister(h.guardCred(tok, "Raspberry", ""), wake.WolConf{Ring: wolRing, Home: home}))
	in := hubInbox(c)
	in.expect(t, "registered")
	go func() {
		for m := range in {
			if m.T == "wol" {
				c.WriteJSON(proto.Msg{T: "wol", SID: m.SID, Reason: "no"})
			}
		}
	}()
	app := wake.WakeApp{Hub: func() (string, string) { return h.url, "" }, Conf: wake.WolConf{Token: tok, Ring: wolRing, Home: home}, Send: func([]string) int { return 0 }, Reg: true}
	f := &fakeTrial{clock: 1000, wake: 1036}
	w := wake.NewWakeTester(f, filepath.Join(t.TempDir(), "wake.json"), func() (wake.WakeApp, string, []string) { return app, testkit.WolTarget, testkit.WolMacs })
	w.Unit, f.t = time.Millisecond, w
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for {
			select {
			case <-stop:
				return
			default:
				json.Marshal(w.View(0))
			}
		}
	}()
	code, out := w.Start("sleep", wake.WakeCard{Name: "Ethernet", Up: true}, wake.WakeFacts{Sleep: true, Timer: true}, true)
	time.Sleep(30 * time.Millisecond)
	if m, _ := out.(map[string]string); code != 409 || !strings.Contains(m["error"], "tidak memastikan") || f.said != "" || w.View(0).Trial != nil {
		t.Fatalf("%d %v, PC: %q", code, out, f.said)
	}
}

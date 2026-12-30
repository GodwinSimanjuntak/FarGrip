package lend

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"fargrip/internal/testkit"

	"github.com/pion/rtp"
)

var (
	endReal   = AudioEnd{ID: "speaker", Name: "Speakers (Realtek(R) Audio)", Out: true, Default: true, Calls: true}
	endCable  = AudioEnd{ID: "cable", Name: "CABLE Input (VB-Audio Virtual Cable)", Out: true}
	endCable2 = AudioEnd{ID: "cable16", Name: "CABLE In 16ch (VB-Audio Virtual Cable)", Out: true}
	endMic    = AudioEnd{ID: "mic", Name: testkit.CableMic}
	endSteam  = AudioEnd{ID: "steam", Name: "Speakers (Steam Streaming Microphone)", Out: true}
	endSteamM = AudioEnd{ID: "steammic", Name: "Microphone (Steam Streaming Microphone)"}
)

// lendRoom = PC tiruan: perangkatnya, dan catatan apa yang dibuka dan ditutup (log).
type lendRoom struct {
	mu     sync.Mutex
	devs   []AudioEnd
	devErr error
	refuse map[string]bool // ujung putar yang menolak dibuka
	old    bool            // Windows-nya tidak bisa merekam semua suara kecuali dari satu proses
	block  bool            // proses pemutar tersendiri tidak bisa jalan
	leak   bool            // rekaman sesi ternyata tetap memuat suaranya
	slow   bool            // perangkatnya baru terbuka sesudah 800 ms; suaranya sudah datang selama itu
	still  string          // ujung yang dibisukan di Windows
	denied bool            // Windows melarang program memakai mikrofon
	here   bool
	busy   bool
	camErr error
	log    []string
	pull   func([]int16)
	lost   func(error)
	sink   *camSpy
	dec    *fakeDec
	hints  int
	adds   int
	addErr chan error // jawaban CamAdd; nil = program ini tidak membawa kameranya

	l *Lender
}

type fakeDec struct {
	r      *lendRoom
	mu     sync.Mutex
	n      int
	failed func(error)
	ask    func()
}

func (d *fakeDec) Rtp(*rtp.Packet) { d.mu.Lock(); d.n++; d.mu.Unlock() }
func (d *fakeDec) count() int      { d.mu.Lock(); defer d.mu.Unlock(); return d.n }
func (d *fakeDec) Close()          { d.r.note("dekoder tutup") }

func (r *lendRoom) note(s string) { r.mu.Lock(); r.log = append(r.log, s); r.mu.Unlock() }

// did = yang tercatat sejak terakhir ditanya.
func (r *lendRoom) did() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := strings.Join(r.log, ", ")
	r.log = nil
	return s
}

func (r *lendRoom) set(f func()) { r.mu.Lock(); f(); r.mu.Unlock() }

func newLendRoom(t *testing.T, add bool, devs ...AudioEnd) *lendRoom {
	r := &lendRoom{devs: devs, refuse: map[string]bool{}, here: true}
	g := LendGear{
		Ends: func() ([]AudioEnd, error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			return slices.Clone(r.devs), r.devErr
		},
		Play: func(end AudioEnd, apart bool, pull func([]int16), lost func(error)) (func(), error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			what := end.ID
			if apart {
				what += " tersendiri"
			}
			if r.refuse[end.ID] || apart && r.block {
				r.log = append(r.log, "ditolak "+what)
				return nil, errors.New("tidak bisa dibuka")
			}
			if r.slow {
				for i := range uint16(40) {
					r.l.Voice.Push(voiceOf(i))
				}
			}
			r.log = append(r.log, "putar "+what)
			r.pull, r.lost = pull, lost
			return func() { r.note("berhenti " + what) }, nil
		},
		Apart: func() bool { r.mu.Lock(); defer r.mu.Unlock(); return !r.old },
		Heard: func() bool { r.mu.Lock(); defer r.mu.Unlock(); return r.leak },
		Quiet: func(play, mic string) string {
			r.mu.Lock()
			defer r.mu.Unlock()
			switch {
			case r.denied:
				return "denied"
			case r.still == play || r.still == mic:
				return "muted"
			}
			return ""
		},
		CamHere: func() bool { r.mu.Lock(); defer r.mu.Unlock(); return r.here },
		CamBusy: func() bool { r.mu.Lock(); defer r.mu.Unlock(); return r.busy },
		CamHint: func() error { r.mu.Lock(); defer r.mu.Unlock(); r.hints++; return nil },
		CamOpen: func() (CamSink, error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			if r.camErr != nil {
				return nil, r.camErr
			}
			r.log = append(r.log, "kamera buka")
			r.sink = &camSpy{}
			return r.sink, nil
		},
		Decode: func(_ CamSink, ask func(), failed func(error)) LendDecoder {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.log = append(r.log, "dekoder buka")
			r.dec = &fakeDec{r: r, failed: failed, ask: ask}
			return r.dec
		},
	}
	if add {
		r.addErr = make(chan error)
		g.CamAdd = func() error { r.mu.Lock(); r.adds++; r.mu.Unlock(); return <-r.addErr }
	}
	r.l = NewLender(g)
	t.Cleanup(func() { r.l.Stop(time.Hour) })
	return r
}

// lendGuest = satu sesi pengontrol tiruan.
type lendGuest struct {
	t      *testing.T
	r      *lendRoom
	p      *LendPeer
	mu     sync.Mutex
	got    []map[string]any
	view   bool
	refuse bool // sambungannya tidak bisa dibuat
	links  []*fakeLink
}

type fakeLink struct {
	offer string
	w     LendWires
	mu    sync.Mutex
	ice   []string
	shut  bool
	asked int
}

func (f *fakeLink) AddICE(c string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ice = append(f.ice, c)
	return nil
}
func (f *fakeLink) AskKey() { f.mu.Lock(); f.asked++; f.mu.Unlock() }
func (f *fakeLink) Close()  { f.mu.Lock(); f.shut = true; f.mu.Unlock() }
func (f *fakeLink) closed() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.shut
}

func (r *lendRoom) guest(t *testing.T, who string) *lendGuest {
	g := &lendGuest{t: t, r: r}
	g.p = &LendPeer{
		Who:  func() string { return who },
		View: func() bool { g.mu.Lock(); defer g.mu.Unlock(); return g.view },
		Send: func(m map[string]any) {
			for k, v := range m { // isinya harus terbaca halaman lama maupun baru: tidak pernah objek
				switch v.(type) {
				case string, bool, int:
				default:
					t.Errorf("isian %q berjenis %T", k, v)
				}
			}
			g.mu.Lock()
			g.got = append(g.got, m)
			g.mu.Unlock()
		},
		Dial: func(offer string, w LendWires, answer func(string)) (LendLink, error) {
			g.mu.Lock()
			no := g.refuse
			f := &fakeLink{offer: offer, w: w}
			if !no {
				g.links = append(g.links, f)
			}
			g.mu.Unlock()
			if no {
				return nil, errors.New("uji")
			}
			answer("jawaban untuk " + offer)
			return f, nil
		},
	}
	return g
}

func (g *lendGuest) say(format string, a ...any) {
	g.t.Helper()
	raw := []byte(fmt.Sprintf(`{"t":"mickam",`+format+`}`, a...))
	if !IsLend(raw) {
		g.t.Fatalf("bukan pesan lender: %s", raw)
	}
	g.r.l.Message(g.p, raw)
	synctest.Wait()
}

func (g *lendGuest) on(id string, mic, cam bool) *fakeLink {
	g.t.Helper()
	g.say(`"a":"on","id":%q,"mic":%v,"cam":%v,"sdp":"v=0"`, id, mic, cam)
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.links) == 0 {
		return nil
	}
	return g.links[len(g.links)-1]
}

// heard = pesan sejak terakhir ditanya, diringkas.
func (g *lendGuest) heard() string {
	synctest.Wait()
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []string
	for _, m := range g.got {
		s := fmt.Sprint(m["a"])
		switch m["a"] {
		case "state":
			s = fmt.Sprintf("mic %s, cam %s", m["mic"], m["cam"])
			if m["use"] != "" {
				s += ", dipakai " + fmt.Sprint(m["use"])
			}
			if m["self"] == true {
				s += ", terdengar sendiri"
			}
			if m["quiet"] != "" {
				s += ", " + fmt.Sprint(m["quiet"])
			}
			if m["mic"] != "missing" && m["mic"] != "failed" && m["micname"] == "" || m["camname"] != CamName {
				g.t.Errorf("nama perangkatnya: %v", m)
			}
		case "off", "added":
			s += " " + fmt.Sprint(m["why"])
		}
		out = append(out, s)
	}
	g.got = nil
	return strings.Join(out, "; ")
}

func (g *lendGuest) want(what, heard, did string) {
	g.t.Helper()
	if h, d := g.heard(), g.r.did(); h != heard || d != did {
		g.t.Fatalf("%s:\n  pengontrol membaca %q\n  di PC ini %q\nseharusnya\n  %q\n  %q", what, h, d, heard, did)
	}
}

// did melupakan yang tercatat sampai sekarang.
func (g *lendGuest) did(string) { g.heard(); g.r.did() }

func voiceOf(num uint16) []byte { return voicePacket(num, 0, tone(440)) }

// Jalan biasa: ditanya, dinyalakan, kamera menyusul tanpa sambungan baru, dimatikan satu per satu, lalu semuanya dilepas saat itu juga.
func TestLend(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newLendRoom(t, false, endReal, endCable, endMic)
		g := r.guest(t, "a")
		time.Sleep(time.Hour)
		g.want("sebelum ada yang bertanya", "", "")
		g.say(`"a":"look"`)
		g.want("ditanya", "mic ready, cam ready", "")
		if r.hints != 1 {
			t.Errorf("format kamera disiapkan %d kali", r.hints)
		}
		g.say(`"a":"look"`)
		g.want("ditanya lagi: selalu dijawab", "mic ready, cam ready", "")

		link := g.on(testkit.LendA, true, false)
		g.want("mikrofon menyala", "answer; mic ready, cam ready, dipakai me", "putar cable")
		for i := range uint16(10) {
			link.w.voice(voiceOf(i))
		}
		link.w.video(&rtp.Packet{}) // kameranya mati: dilewati
		if n := r.l.Voice.Stat.Got; n != 10 {
			t.Fatalf("%d potongan suara sampai ke penyangga", n)
		}
		g.say(`"a":"ice","id":%q,"c":"{}"`, testkit.LendA)
		g.say(`"a":"ice","id":%q,"c":"{}"`, testkit.LendB)
		if len(link.ice) != 1 {
			t.Errorf("%d kandidat diteruskan", len(link.ice))
		}

		g.say(`"a":"set","id":%q,"mic":true,"cam":true`, testkit.LendA)
		g.want("kamera menyusul", "", "kamera buka, dekoder buka")
		link.w.video(&rtp.Packet{})
		r.dec.ask()
		if r.dec.count() != 1 || link.asked != 1 || len(g.links) != 1 {
			t.Errorf("gambar %d, keyframe %d, sambungan %d", r.dec.count(), link.asked, len(g.links))
		}
		g.say(`"a":"set","id":%q,"mic":false,"cam":true`, testkit.LendA)
		link.w.voice(voiceOf(10))
		if n := r.l.Voice.Stat.Got; n != 10 {
			t.Error("suara yang datang selagi mikrofonnya dimatikan ikut diputar")
		}
		g.say(`"a":"set","id":%q,"mic":true,"cam":false`, testkit.LendA)
		g.want("kamera dimatikan: programnya tetap memegang kameranya, gambarnya netral", "", "dekoder tutup")
		if r.sink.blank != 1 || r.sink.shut != 0 {
			t.Errorf("kameranya: netral %d kali, ditutup %d kali", r.sink.blank, r.sink.shut)
		}
		g.say(`"a":"set","id":%q,"mic":false,"cam":false`, testkit.LendB) // nomor yang tidak dikenal
		g.say(`"a":"off","id":%q`, testkit.LendB)
		if link.closed() {
			t.Fatal("pesan untuk sambungan lain diikuti")
		}
		g.say(`"a":"off","id":%q`, testkit.LendA)
		g.want("selesai", "mic ready, cam ready", "berhenti cable")
		if !link.closed() || r.sink.shut != 1 {
			t.Error("sambungan atau kameranya belum ditutup")
		}
	})
}

// Kabel yang juga menjadi speaker PC ini tetap diputar, dan pengontrolnya diberi tahu: PC kantor tanpa speaker selalu begitu.
func TestLendCableIsSpeaker(t *testing.T) {
	cable := endCable
	cable.Default = true
	calls := endCable
	calls.Calls = true
	quiet := endReal
	quiet.Default, quiet.Calls = false, false
	for want, devs := range map[string][]AudioEnd{
		"speaker": {quiet, cable, endMic},
		"only":    {cable, endMic},
	} {
		synctest.Test(t, func(t *testing.T) {
			r := newLendRoom(t, false, devs...)
			g := r.guest(t, "a")
			g.on(testkit.LendA, true, false)
			g.want(want, "answer; mic "+want+", cam ready, dipakai me", "putar cable tersendiri")
		})
	}
	synctest.Test(t, func(t *testing.T) { // menjadi speaker di tengah jalan: program di PC ini sudah memilih kabel ini
		r := newLendRoom(t, false, endReal, endCable, endMic, endSteam, endSteamM)
		g := r.guest(t, "a")
		g.on(testkit.LendA, true, false)
		g.want("biasa", "answer; mic ready, cam ready, dipakai me", "putar cable")
		r.set(func() { r.devs = []AudioEnd{quiet, calls, endMic, endSteam, endSteamM} })
		time.Sleep(lendCheck)
		g.want("menjadi speaker untuk rapat", "mic speaker, cam ready, dipakai me", "")
	})
}

// Kabel yang menjadi speaker utama PC ini direkam sesi. Suara pengontrol lalu diputar proses tersendiri supaya rekamannya melewatinya;
// kalau tidak bisa, ia mendengar dirinya sendiri dan diberi tahu.
func TestLendOwnVoice(t *testing.T) {
	alone := endCable
	alone.Default, alone.Calls = true, true
	on := "answer; mic only, cam ready, dipakai me"
	run := func(name string, f func(r *lendRoom, g *lendGuest)) {
		synctest.Test(t, func(t *testing.T) {
			r := newLendRoom(t, false, alone, endMic)
			g := r.guest(t, name)
			f(r, g)
		})
	}
	run("biasa", func(r *lendRoom, g *lendGuest) {
		g.say(`"a":"look"`)
		g.want("sebelum dinyalakan", "mic only, cam ready", "")
		g.on(testkit.LendA, true, false)
		g.want("dinyalakan", on, "putar cable tersendiri")
		r.set(func() { r.leak = true })
		time.Sleep(lendCheck)
		g.want("rekamannya ternyata tidak bisa melewatinya", "mic only, cam ready, dipakai me, terdengar sendiri", "")
		time.Sleep(lendTrust)
		r.set(func() { r.leak = false })
		time.Sleep(lendCheck)
		g.want("sekarang bisa", "mic only, cam ready, dipakai me", "")
		r.lost(errors.New("pemutarnya berakhir"))
		g.want("pemutar yang berakhir sesudah lama jalan diganti yang baru", "", "berhenti cable tersendiri, putar cable tersendiri")
		r.lost(errors.New("pemutarnya berakhir"))
		g.want("yang langsung berakhir lagi: diputar dari sini", "mic only, cam ready, dipakai me, terdengar sendiri", "berhenti cable tersendiri, putar cable")
		time.Sleep(time.Minute)
		g.want("tidak dicoba terus", "", "")
	})
	run("prosesnya lambat mulai", func(r *lendRoom, g *lendGuest) {
		r.set(func() { r.slow = true })
		g.on(testkit.LendA, true, false)
		g.want("dinyalakan", on, "putar cable tersendiri")
		r.l.Voice.Push(voiceOf(40))
		if d := r.l.Voice.Depth / VoiceMs; d != 60 {
			t.Errorf("%.0f ms suara yang menumpuk selama itu masih diputar dulu", d)
		}
	})
	run("Windows lama", func(r *lendRoom, g *lendGuest) {
		r.set(func() { r.old = true })
		g.say(`"a":"look"`)
		g.want("sudah diketahui sebelum dinyalakan", "mic only, cam ready, terdengar sendiri", "")
		g.on(testkit.LendA, true, false)
		g.want("dinyalakan", on+", terdengar sendiri", "putar cable")
	})
	run("prosesnya ditahan", func(r *lendRoom, g *lendGuest) {
		r.set(func() { r.block = true })
		g.on(testkit.LendA, true, false)
		g.want("diputar dari sini", on+", terdengar sendiri", "ditolak cable tersendiri, putar cable")
		time.Sleep(time.Minute)
		g.want("tidak dicoba terus", "", "")
		g.say(`"a":"off","id":%q`, testkit.LendA)
		r.set(func() { r.block = false })
		g.did("selesai")
		g.on(testkit.LendB, true, false)
		g.want("dicoba lagi pada peminjaman berikutnya", on, "putar cable tersendiri")
	})
	synctest.Test(t, func(t *testing.T) { // headsetnya dicabut di tengah jalan, jadi kabelnya menjadi speaker utama
		r := newLendRoom(t, false, endReal, endCable, endMic)
		g := r.guest(t, "a")
		g.on(testkit.LendA, true, false)
		g.want("ada speaker lain", "answer; mic ready, cam ready, dipakai me", "putar cable")
		r.set(func() { r.devs = []AudioEnd{alone, endMic} })
		time.Sleep(lendCheck)
		g.want("speakernya dicabut", "mic only, cam ready, dipakai me", "berhenti cable, putar cable tersendiri")
		r.set(func() { r.devs = []AudioEnd{endReal, endCable, endMic} })
		time.Sleep(lendCheck)
		g.want("speakernya kembali: pemutarnya dibiarkan", "mic ready, cam ready, dipakai me", "")
		g.say(`"a":"off","id":%q`, testkit.LendA)
		g.did("selesai")
		g.on(testkit.LendB, true, false)
		g.did("menyala lagi")
		g.say(`"a":"set","id":%q,"mic":false,"cam":false`, testkit.LendB)
		r.set(func() { r.devs = []AudioEnd{alone, endMic} })
		time.Sleep(lendCheck)
		g.want("mikrofonnya sedang dimatikan: pemutarnya dibiarkan", "mic only, cam ready, dipakai me", "")
		g.say(`"a":"set","id":%q,"mic":true,"cam":false`, testkit.LendB)
		g.want("dinyalakan lagi", "", "berhenti cable, putar cable tersendiri")
	})
}

// Sesudah gangguan kabel dan kameranya tetap terbuka sebentar, sunyi dan netral, dan sambungan baru memakainya tanpa membuka ulang.
func TestLendKeepsDevices(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newLendRoom(t, false, endReal, endCable, endMic)
		g := r.guest(t, "a")
		old := g.on(testkit.LendA, true, true)
		g.want("awal", "answer; mic ready, cam ready, dipakai me", "putar cable, kamera buka, dekoder buka")
		sink := r.sink
		old.w.down("koneksi failed")
		g.want("sambungannya putus", "mic ready, cam ready", "dekoder tutup")
		old.w.voice(voiceOf(1))
		if sink.blank != 1 || sink.shut != 0 || !old.closed() || r.l.Voice.Stat.Got != 0 {
			t.Errorf("selama gangguan: netral %d, ditutup %d, suara %d", sink.blank, sink.shut, r.l.Voice.Stat.Got)
		}
		time.Sleep(lendKeep - time.Second)
		old.w.down("koneksi closed") // kabar terlambat dari yang lama
		again := g.on(testkit.LendB, true, true)
		g.want("kembali", "answer; mic ready, cam ready, dipakai me", "dekoder buka")
		if again == old || r.sink != sink {
			t.Error("perangkatnya dibuka ulang")
		}

		r.l.Gone(g.p, true) // sesinya yang putus
		g.want("sesi putus", "", "dekoder tutup")
		time.Sleep(lendKeep - time.Millisecond)
		g.want("masih ditunggu", "", "")
		time.Sleep(time.Millisecond)
		g.want("tidak kembali", "", "berhenti cable")
		if sink.shut != 1 {
			t.Error("kameranya belum dilepas")
		}

		// dimatikan selagi putus: kabarnya datang dari sesi berikutnya
		back := r.guest(t, "a")
		g.on(testkit.LendC, true, false)
		g.heard()
		r.l.Gone(g.p, true)
		back.say(`"a":"off","id":%q`, testkit.LendB)
		back.want("nomor lain", "", "putar cable")
		back.say(`"a":"off","id":%q`, testkit.LendC)
		back.want("nomor yang ditunggu", "", "berhenti cable")

		back.on(testkit.LendA, true, true)
		back.heard()
		r.did()
		r.l.Gone(back.p, false) // diakhiri dengan sengaja
		back.want("sesi berakhir", "", "dekoder tutup, berhenti cable")
	})
}

// Satu pengontrol per PC, dan tidak pernah dari sesi yang hanya melihat.
func TestLendOnePerson(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newLendRoom(t, true, endReal, endCable, endMic)
		a, b := r.guest(t, "a"), r.guest(t, "b")
		b.say(`"a":"look"`)
		b.want("bebas", "mic ready, cam ready", "")
		first := a.on(testkit.LendA, true, false)
		b.want("dipakai orang lain", "mic ready, cam ready, dipakai other", "putar cable")
		b.on(testkit.LendB, true, false)
		b.want("ditolak", "off other", "")
		if first.closed() || len(b.links) != 0 {
			t.Fatal("pengontrol kedua mengambil alih")
		}
		// pengontrol yang sama dari sesi barunya, sebelum sesi lamanya diketahui putus
		again := r.guest(t, "a")
		link := again.on(testkit.LendC, true, false)
		again.want("menyambung ulang", "answer; mic ready, cam ready, dipakai me", "")
		r.l.Gone(a.p, true)
		synctest.Wait()
		if !first.closed() || link.closed() {
			t.Fatal("sesi lamanya mengakhiri sambungan yang baru")
		}
		b.heard()
		again.mu.Lock()
		again.view = true
		again.mu.Unlock()
		time.Sleep(lendCheck)
		again.want("sesinya menjadi lihat saja", "off view; mic ready, cam ready", "berhenti cable")
		b.want("bebas lagi", "mic ready, cam ready", "")
		again.on(testkit.LendA, true, true)
		again.want("lihat saja", "off view", "")
		again.say(`"a":"add"`)
		if r.adds != 0 {
			t.Error("sesi lihat saja memasang kamera virtual")
		}
		again.heard()

		r.l.Gone(again.p, true)
		link = b.on(testkit.LendB, true, false)
		b.heard()
		r.l.Gone(b.p, true) // b putus; selama ia ditunggu, yang tersambung boleh memakainya
		c := r.guest(t, "c")
		c.on(testkit.LendC, true, false)
		c.want("pengontrol lain selama gangguan", "answer; mic ready, cam ready, dipakai me", "putar cable")
	})
}

// Yang tidak bisa dimengerti atau tidak bisa disambungkan dijawab "failed", bukan didiamkan.
func TestLendBadOffer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newLendRoom(t, false, endReal, endCable, endMic)
		g := r.guest(t, "a")
		g.on("bukan-nomor", true, false)
		g.want("nomor yang salah", "off failed", "")
		g.say(`"a":"on","id":%q,"mic":true,"cam":false,"sdp":""`, testkit.LendA)
		g.want("tanpa penawaran", "off failed", "")
		g.refuse = true
		g.on(testkit.LendA, true, false)
		g.want("sambungannya tidak bisa dibuat", "off failed", "")
		r.l.Message(g.p, []byte(`{"t":"mickam","a":"on","id":{},"mic":1}`))
		r.l.Message(g.p, []byte(`rusak`))
		g.want("pesan rusak", "", "")
	})
	for raw, want := range map[string]bool{
		`{"t":"mickam","a":"look"}`: true, `{"a":"on","t":"mickam","sdp":{"x":1}}`: true,
		`{"t":"launch","target":"mickam"}`: false, `{"t":"clip"}`: false, `mickam`: false, ``: false,
	} {
		if IsLend([]byte(raw)) != want {
			t.Errorf("isLend(%s) = %v", raw, !want)
		}
	}
}

// Perangkat yang dipasang, dilepas, atau berhenti selagi dipakai: keadaannya sampai ke pengontrol sendiri, dan suaranya pulih.
func TestLendDevicesChange(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newLendRoom(t, false, endReal)
		r.here = false
		g := r.guest(t, "a")
		g.say(`"a":"look"`)
		g.want("belum ada apa-apa", "mic missing, cam missing", "")
		if r.hints != 0 {
			t.Error("format kamera ditulis tanpa kameranya")
		}
		time.Sleep(time.Minute)
		g.want("tidak berubah: tidak dikabari", "", "")
		r.set(func() { r.devs = append(r.devs, endCable2, endCable, endMic) })
		time.Sleep(lendCheck)
		g.want("VB-CABLE baru dipasang", "mic ready, cam missing", "")
		r.set(func() { r.here = true })
		time.Sleep(lendCheck)
		g.want("OBS baru dipasang", "mic ready, cam ready", "")
		if r.hints != 1 {
			t.Errorf("format kamera disiapkan %d kali", r.hints)
		}
		r.set(func() { r.busy = true })
		time.Sleep(lendCheck)
		g.want("OBS mengisi kameranya", "mic ready, cam busy", "")
		r.set(func() { r.busy = false })

		r.refuse["cable"] = true // ujung utamanya menolak: ujung 16 kanalnya dicoba
		g.on(testkit.LendA, true, false)
		g.want("ujung cadangan", "answer; mic ready, cam ready, dipakai me", "ditolak cable, putar cable16")
		r.set(func() { r.refuse["cable16"] = true })
		r.lost(errors.New("perangkatnya hilang"))
		g.want("berhenti, dan tidak bisa dibuka lagi", "mic failed, cam ready, dipakai me", "berhenti cable16, ditolak cable, ditolak cable16")
		time.Sleep(lendCheck)
		g.want("dicoba lagi", "", "ditolak cable, ditolak cable16")
		r.set(func() { clear(r.refuse) })
		time.Sleep(lendCheck)
		g.want("pulih", "mic ready, cam ready, dipakai me", "putar cable")
		r.set(func() { r.devErr = errors.New("layanan suara mati") })
		time.Sleep(lendCheck)
		g.want("daftarnya tidak terbaca: yang sedang diputar dibiarkan", "mic failed, cam ready, dipakai me", "")
		r.set(func() { r.devErr, r.devs = nil, []AudioEnd{endReal, endSteam, endSteamM} })
		time.Sleep(lendCheck)
		g.want("kabelnya dicabut, ada kabel lain", "mic ready, cam ready, dipakai me", "berhenti cable, putar steam")
		r.set(func() { r.devs = []AudioEnd{endReal} })
		time.Sleep(lendCheck)
		g.want("tidak ada kabel lagi", "mic missing, cam ready, dipakai me", "berhenti steam")
	})
}

// Kabel yang dibisukan di Windows, atau izin mikrofon yang mati, membuat suaranya tidak sampai tanpa galat apa pun: pengontrolnya harus
// diberi tahu.
func TestLendQuiet(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newLendRoom(t, false, endReal, endCable, endCable2, endMic)
		r.refuse["cable"] = true // yang diputar ujung cadangannya
		g := r.guest(t, "a")
		g.on(testkit.LendA, true, false)
		g.want("biasa", "answer; mic ready, cam ready, dipakai me", "ditolak cable, putar cable16")
		for _, id := range []string{"cable16", "mic"} {
			r.set(func() { r.still = id })
			time.Sleep(lendCheck)
			g.want(id+" dibisukan", "mic ready, cam ready, dipakai me, muted", "")
			r.set(func() { r.still = "" })
			time.Sleep(lendCheck)
			g.want(id+" bersuara lagi", "mic ready, cam ready, dipakai me", "")
		}
		r.set(func() { r.still = "cable" })
		time.Sleep(lendCheck)
		g.want("ujung yang tidak dipakai dibisukan", "", "")
		r.set(func() { r.denied = true })
		time.Sleep(lendCheck)
		g.want("izinnya mati", "mic ready, cam ready, dipakai me, denied", "")
		r.set(func() { r.still, r.devs = "mic", []AudioEnd{endReal} })
		time.Sleep(lendCheck)
		g.want("kabelnya dicabut", "mic missing, cam ready, dipakai me", "berhenti cable16")
	})
}

// Kamera yang tidak bisa diisi, dan dekoder yang menyerah.
func TestLendCameraFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newLendRoom(t, false, endReal, endCable, endMic)
		g := r.guest(t, "a")
		r.camErr = errCamBusy
		g.on(testkit.LendA, false, true)
		g.want("sedang diisi OBS", "answer; mic ready, cam busy, dipakai me", "")
		r.set(func() { r.camErr = errors.New("ditolak Windows") })
		time.Sleep(lendCheck)
		g.want("galat lain", "mic ready, cam failed, dipakai me", "")
		r.set(func() { r.camErr = nil })
		time.Sleep(lendCheck)
		g.want("bisa lagi", "mic ready, cam ready, dipakai me", "kamera buka, dekoder buka")
		old := r.dec
		old.failed(errors.New("ffmpeg mati terus"))
		g.want("dekodernya menyerah", "mic ready, cam failed, dipakai me", "dekoder tutup")
		time.Sleep(time.Minute)
		g.want("tidak dicoba terus", "", "")
		g.say(`"a":"set","id":%q,"mic":false,"cam":false`, testkit.LendA)
		g.want("dimatikan orangnya", "mic ready, cam ready, dipakai me", "")
		g.say(`"a":"set","id":%q,"mic":false,"cam":true`, testkit.LendA)
		g.want("dinyalakan lagi", "", "dekoder buka")
		old.failed(errors.New("kabar terlambat"))
		r.set(func() { r.camErr = nil })
		g.want("dekoder lama tidak mematikan yang baru", "", "")
	})
}

// "Pasang di PC itu": keadaannya terlihat selama izinnya ditanyakan, dan yang ditolak atau gagal dikabarkan.
func TestLendAdd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newLendRoom(t, true, endReal, endCable, endMic)
		r.here = false
		g := r.guest(t, "a")
		g.say(`"a":"add"`)
		g.want("menunggu izin", "mic ready, cam adding", "")
		g.say(`"a":"add"`)
		g.want("ditekan dua kali", "mic ready, cam adding", "")
		link := g.on(testkit.LendA, true, false) // yang lain tetap dilayani
		g.want("mikrofon selagi menunggu", "answer; mic ready, cam adding, dipakai me", "putar cable")
		r.addErr <- ErrAddDenied
		g.want("ditolak", "added denied; mic ready, cam missing, dipakai me", "")
		g.say(`"a":"add"`)
		r.addErr <- errors.New("disk penuh")
		g.want("gagal", "mic ready, cam adding, dipakai me; added failed; mic ready, cam missing, dipakai me", "")
		g.say(`"a":"add"`)
		r.set(func() { r.here = true })
		r.addErr <- nil
		g.want("terpasang", "mic ready, cam adding, dipakai me; mic ready, cam ready, dipakai me", "")
		g.say(`"a":"add"`)
		g.want("sudah ada", "mic ready, cam ready, dipakai me", "")
		if r.adds != 3 || link.closed() {
			t.Errorf("dipasang %d kali", r.adds)
		}
	})
	synctest.Test(t, func(t *testing.T) { // program ini tidak membawa kameranya
		r := newLendRoom(t, false, endReal, endCable, endMic)
		r.here = false
		g := r.guest(t, "a")
		g.say(`"a":"add"`)
		g.mu.Lock()
		if len(g.got) != 1 || g.got[0]["add"] != false {
			t.Errorf("pengontrol membaca: %v", g.got)
		}
		g.mu.Unlock()
		g.want("tidak bisa dipasang dari sini", "mic ready, cam missing", "")
	})
}

// Aplikasi yang berhenti melepas semuanya; yang macet tidak ditunggu selamanya.
func TestLendStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newLendRoom(t, false, endReal, endCable, endMic)
		g := r.guest(t, "a")
		link := g.on(testkit.LendA, true, true)
		g.heard()
		r.did()
		r.l.Stop(time.Second)
		r.l.Stop(time.Second)
		if !link.closed() || r.sink.shut != 1 || r.did() != "dekoder tutup, berhenti cable" {
			t.Error("belum semuanya dilepas")
		}
		(*Lender)(nil).Stop(time.Second)

		slow := newLendRoom(t, false, endReal, endCable, endMic)
		ends := slow.l.Gear.Ends
		slow.l.Gear.Ends = func() ([]AudioEnd, error) { time.Sleep(time.Hour); return ends() }
		slow.l.Message(slow.guest(t, "a").p, []byte(`{"t":"mickam","a":"look"}`))
		synctest.Wait()
		start := time.Now()
		slow.l.Stop(time.Second)
		if d := time.Since(start); d != time.Second {
			t.Errorf("ditunggu %v", d)
		}
	})
}

// Pengontrol yang lama tidak membuka pilihannya tidak dikabari lagi, dan perangkatnya tidak diperiksa tanpa ada yang melihat.
func TestLendStopsWatching(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newLendRoom(t, false, endReal, endCable, endMic)
		n := 0
		ends := r.l.Gear.Ends
		r.l.Gear.Ends = func() ([]AudioEnd, error) { n++; return ends() }
		g := r.guest(t, "a")
		g.say(`"a":"look"`)
		time.Sleep(lendWatch + lendCheck)
		g.heard()
		was := n
		r.set(func() { r.devs = nil })
		time.Sleep(time.Hour)
		g.want("sesudah lama", "", "")
		if n != was || n < int(lendWatch/lendCheck) {
			t.Errorf("perangkat diperiksa %d kali, lalu %d kali lagi", was, n-was)
		}
	})
}

// Pesan dari halaman seperti yang sungguh dikirim web/mickam.js terbaca utuh (JSON.stringify; kandidatnya teks di dalam teks).
func TestLendMsg(t *testing.T) {
	var m lendMsg
	if err := json.Unmarshal([]byte(`{"t":"mickam","a":"on","id":"`+testkit.LendA+`","mic":true,"cam":false,"sdp":"v=0\r\n"}`), &m); err != nil ||
		m != (lendMsg{A: "on", ID: testkit.LendA, Mic: true, SDP: "v=0\r\n"}) {
		t.Errorf("on: %+v %v", m, err)
	}
	m = lendMsg{}
	if err := json.Unmarshal([]byte(`{"t":"mickam","a":"ice","id":"`+testkit.LendA+`","c":"{\"candidate\":\"candidate:1\",\"sdpMid\":\"0\"}"}`), &m); err != nil || m.C != `{"candidate":"candidate:1","sdpMid":"0"}` {
		t.Errorf("ice: %+v %v", m, err)
	}
}

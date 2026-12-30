package main

// "Siapkan dan uji": membuat PC ini bisa dinyalakan dari jauh, lalu membuktikannya. Di berkas ini aturannya: dari keadaan
// kartu jaringan ke saran, langkah Administrator yang mengubah setelan kartunya dan bisa mengembalikannya, dan jawaban ke
// halaman. Ujinya di waketest.go; yang menyentuh Windows di wakeprep_windows.go.

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// wakeCard = satu kartu jaringan fisik PC ini. Wake = kartu itu boleh membangunkan PC-nya; Magic = kartu itu bereaksi pada
// paket ajaib. Nilainya "on", "off", "no" (kartunya tidak menawarkannya), atau "" (tidak terbaca).
type wakeCard struct {
	ID     string   `json:"id"`   // GUID adapternya
	Name   string   `json:"name"` // nama di Windows, mis. "Ethernet"
	Dev    string   `json:"dev"`  // nama perangkatnya, seperti di Device Manager
	Wired  bool     `json:"wired"`
	Up     bool     `json:"up"`
	Wake   string   `json:"wake"`
	Magic  string   `json:"magic"`
	Any    string   `json:"any"`    // lalu lintas biasa (bukan paket ajaib) juga boleh membangunkan PC-nya: "on", "off", atau ""
	Locked bool     `json:"locked"` // "Allow the computer to turn off this device" mati: Windows lalu juga mengunci izin membangunkannya
	Fix    bool     `json:"fix"`    // langkah Administrator bisa memperbaikinya
	Advice []string `json:"advice"` // kode saran (advise)
	mac    string   // alamatnya yang sekarang
}

// wakeFacts = keadaan PC ini. Fast = Fast Startup: "on", "off", atau "no" (tanpa berkas hibernasi).
type wakeFacts struct {
	Cards   []wakeCard `json:"cards"`
	Fast    string     `json:"fast"`
	Sleep   bool       `json:"sleep"`   // PC ini bisa Sleep, dan Sleep-nya bisa diuji
	Standby bool       `json:"standby"` // Modern Standby: aplikasi tidak bisa menidurkannya
	Timer   bool       `json:"timer"`   // Windows mengizinkan pengatur waktu membangunkan PC
	changed int64      // wakeOld.At
}

func (f wakeFacts) card(id string) (wakeCard, bool) {
	for _, c := range f.Cards {
		if strings.EqualFold(c.ID, id) {
			return c, true
		}
	}
	return wakeCard{}, false
}

// arm: izin membangunkannya mati dan bisa dinyalakan. Paket ajaib yang mati bisa membuat Windows belum menawarkannya.
func (c wakeCard) arm() bool {
	return !c.Locked && (c.Wake == "off" || c.Wake == "no" && c.Magic == "off")
}

// advise mengisi Fix dan Advice tiap kartu. sleepOnly = ujinya berhasil dari Sleep dan gagal dari Shut down.
func (f *wakeFacts) advise(sleepOnly bool) {
	if f.Cards == nil {
		f.Cards = []wakeCard{}
	}
	for i := range f.Cards {
		c := &f.Cards[i]
		c.Fix = c.arm() || c.Magic == "off"
		c.Advice = []string{}
		add := func(on bool, code string) {
			if on {
				c.Advice = append(c.Advice, code)
			}
		}
		add(!c.Wired, "wifi")
		add(c.Wired && !c.Up, "cable")
		add(c.Wake != "on" && c.Locked, "locked")
		add(c.Wake == "no" && !c.Fix && !c.Locked, "nowake")
		add(c.Magic == "" && c.Wake != "no", "magic")
		add(f.Fast == "on", "fast")
		add(f.Standby, "standby")
		add(!f.Sleep && !f.Standby, "nosleep")
		add(sleepOnly, "sleep-only")
	}
}

// softCard: kartu jaringan buatan perangkat lunak, menurut nama perangkatnya.
func softCard(dev string) bool {
	dev = strings.ToLower(dev)
	return slices.ContainsFunc([]string{"virtual", "hyper-v", "vpn", "tap-", "wireguard", "loopback"}, func(s string) bool { return strings.Contains(dev, s) })
}

// physCard: kartu yang bisa menerima paket ajaib selagi PC-nya mati. inst = ID perangkatnya; "" = tidak terbaca.
func physCard(inst, dev string) bool {
	inst = strings.ToUpper(inst)
	return !softCard(dev) && !strings.Contains(strings.ToLower(dev), "bluetooth") &&
		!slices.ContainsFunc([]string{`ROOT\`, `SWD\`, `BTH\`, `VMBUS\`}, func(s string) bool { return strings.HasPrefix(inst, s) })
}

// cardRow = satu baris daftar antarmuka Windows (MIB_IF_ROW2). filter = lapisan penyaring di atas sebuah kartu, bukan kartunya.
type cardRow struct {
	wakeCard
	ifType uint32 // IANA: 6 Ethernet, 71 Wi-Fi
	filter bool
}

// wakeCards memilih kartu jaringan fisik dari rows, juga yang tidak punya alamat IP: kabelnya tidak terpasang, atau dipegang switch
// Hyper-V, yang memindahkan alamat PC-nya ke kartu virtual. Yang membangunkan PC tetap kartu fisiknya, dengan alamat MAC-nya sendiri
// (NDIS: paket ajaib berisi alamat MAC kartunya yang sekarang). inst = ID perangkat sebuah kartu. Kabel lebih dulu.
func wakeCards(rows []cardRow, inst func(id string) string) []wakeCard {
	var wired, wifi []wakeCard
	for _, r := range rows {
		if (r.ifType != 6 && r.ifType != 71) || r.filter || !macRe.MatchString(r.mac) || !physCard(inst(r.ID), r.Dev) {
			continue
		}
		if r.Wired = r.ifType == 6; r.Wired {
			wired = append(wired, r.wakeCard)
		} else {
			wifi = append(wifi, r.wakeCard)
		}
	}
	return append(wired, wifi...)
}

// inDevList: nama perangkat dev ada di keluaran powercfg, satu nama per baris. Huruf di luar ASCII (mis. ®) bisa berubah atau
// hilang di keluarannya.
func inDevList(out, dev string) bool {
	if dev = strings.TrimSpace(dev); dev == "" {
		return false
	}
	var p strings.Builder
	for _, r := range dev {
		if r < 0x80 {
			p.WriteString(regexp.QuoteMeta(string(r)))
		} else {
			p.WriteString(`[^\r\n]{0,3}`)
		}
	}
	return regexp.MustCompile(`(?mi)^[ \t]*` + p.String() + `[ \t]*\r?$`).MatchString(strings.ToValidUTF8(out, "?"))
}

// ---------------- langkah Administrator ----------------

// setelan driver kartu jaringan di registry (kata kunci baku NDIS): "1" menyala, "0" mati
const (
	magicVal   = "*WakeOnMagicPacket"
	patternVal = "*WakeOnPattern"
)

const (
	wakeOldFile  = "wake-lama.json"  // nilai semula kartu jaringan, di folder data layanan
	wakeStepFile = "wake-result.txt" // hasil langkah Administrator (penanda, lalu wakeDone)
	wakeStepMax  = 64 << 10          // batas baca keduanya
	wakeUACNo    = "Izin Administrator ditolak atau dibatalkan"
)

var wakeCardRe = regexp.MustCompile(`^\{[0-9A-Fa-f]{8}(-[0-9A-Fa-f]{4}){3}-[0-9A-Fa-f]{12}\}$`)

// wakeStep = yang diminta dari langkah Administrator: atur kartu Card (NoFast: matikan juga Fast Startup), atau kembalikan
// semua yang pernah diubah.
type wakeStep struct {
	Card   string
	NoFast bool
	Undo   bool
}

func (s wakeStep) args(tok string) string {
	a := "setup wake -token " + tok
	if s.Undo {
		return a + " -undo"
	}
	if a += " -card " + s.Card; s.NoFast {
		a += " -nofast"
	}
	return a
}

func parseWakeStep(args []string) (tok string, s wakeStep, err error) {
	fs := flag.NewFlagSet("wake", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&tok, "token", "", "")
	fs.StringVar(&s.Card, "card", "", "")
	fs.BoolVar(&s.NoFast, "nofast", false, "")
	fs.BoolVar(&s.Undo, "undo", false, "")
	if err = fs.Parse(args); err == nil && (fs.NArg() > 0 || s.Undo == (s.Card != "") || (!s.Undo && !wakeCardRe.MatchString(s.Card))) {
		err = errors.New("argumennya salah")
	}
	return tok, s, err
}

// wakeValue = nilai di registry; Set false = nilainya tidak ada.
type wakeValue struct {
	Set bool   `json:"set"`
	V   string `json:"v,omitempty"`
}

// wakeOldCard = nilai semula satu kartu; yang tidak pernah diubah kosong.
type wakeOldCard struct {
	Name  string     `json:"name"`
	Wake  string     `json:"wake,omitempty"`
	Magic *wakeValue `json:"magic,omitempty"`
	Any   *wakeValue `json:"any,omitempty"` // patternVal
}

// wakeOld = isi wakeOldFile. At = kapan setelannya terakhir diubah (wakeResult.Set).
type wakeOld struct {
	At    int64                  `json:"at"`
	Cards map[string]wakeOldCard `json:"cards,omitempty"`
	Fast  *wakeValue             `json:"fast,omitempty"`
}

func (o wakeOld) any() bool { return len(o.Cards) > 0 || o.Fast != nil }

// wakeChange = satu setelan yang sungguh berubah. What: "wake", "magic", "any", atau "fast".
type wakeChange struct {
	Card string `json:"card,omitempty"`
	What string `json:"what"`
	From string `json:"from"`
	To   string `json:"to"`
}

// wakeDone = laporan langkah Administrator.
type wakeDone struct {
	Undo    bool         `json:"undo"`
	Reboot  bool         `json:"reboot,omitempty"` // yang berubah baru berlaku sesudah PC dimulai ulang
	Error   string       `json:"error,omitempty"`
	Changed []wakeChange `json:"changed"`
}

// wakeSys = Windows bagi langkah Administrator. Kartu disebut dengan ID-nya.
type wakeSys interface {
	facts() wakeFacts
	value(id, name string) (wakeValue, error)    // setelan driver kartunya (magicVal, patternVal)
	setValue(id, name string, v wakeValue) error // berlaku sesudah restart
	setWake(c wakeCard, on bool) error
	restart(id string) (reboot bool, err error) // kartunya dimulai ulang, dan ditunggu sampai ada lagi; reboot = baru berlaku sesudah PC dimulai ulang
	fast() (wakeValue, error)
	setFast(v wakeValue) error
	load() (wakeOld, error) // belum ada = kosong
	save(wakeOld) error
	forget() error // hapus catatannya
}

// runWakeStep mengerjakan s. Kartu yang tidak ditemukan sendiri di PC ini ditolak, dan nilai semula dicatat sebelum ada yang
// diubah. Yang dilaporkan dibaca lagi dari Windows sesudahnya, bukan dari yang diminta.
func runWakeStep(sys wakeSys, s wakeStep, now time.Time) (d wakeDone) {
	d = wakeDone{Undo: s.Undo, Changed: []wakeChange{}}
	before := sys.facts()
	old, err := sys.load()
	if err != nil {
		d.Error = "catatan nilai semula tidak bisa dibaca, jadi tidak ada yang diubah: " + err.Error()
		return d
	}
	var errs []string
	fail := func(what string, err error) {
		if err != nil {
			errs = append(errs, what+": "+err.Error())
		}
	}
	keep := func() bool {
		old.At = now.Unix()
		if err := sys.save(old); err != nil {
			d.Error = "nilai semula tidak bisa dicatat, jadi tidak ada yang diubah: " + err.Error()
			return false
		}
		return true
	}
	if s.Undo {
		if !old.any() {
			d.Error = "tidak ada setelan yang perlu dikembalikan"
			return d
		}
		if !keep() {
			return d
		}
		d.Reboot = undoWake(sys, before, &old, true, fail)
		fail("catatan nilai semula", sys.save(old))
	} else {
		c, ok := before.card(s.Card)
		if !ok {
			d.Error = "kartu jaringan itu tidak ada di PC ini"
			return d
		}
		prev, had := old.Cards[c.ID]
		was, arm := prev, c.arm()
		was.Name = c.Name
		now, want := map[string]wakeValue{}, map[string]wakeValue{}
		for _, x := range []struct {
			name, v string
			on      bool
			was     **wakeValue
		}{
			{magicVal, "1", c.Magic == "off", &was.Magic},
			// kartu yang boleh membangunkan PC juga membangunkannya karena lalu lintas biasa, kecuali ini dimatikan
			{patternVal, "0", (arm || c.Magic == "off") && c.Any == "on", &was.Any},
		} {
			if !x.on {
				continue
			}
			v, err := sys.value(c.ID, x.name)
			if err != nil {
				d.Error = "setelan kartu jaringan tidak terbaca: " + err.Error()
				return d
			}
			if now[x.name], want[x.name] = v, (wakeValue{true, x.v}); *x.was == nil {
				*x.was = &v
			}
		}
		if arm && was.Wake == "" {
			was.Wake = "off"
		}
		noFast := s.NoFast && before.Fast == "on"
		if noFast && old.Fast == nil {
			v, err := sys.fast()
			if err != nil {
				d.Error = "setelan Fast Startup tidak terbaca: " + err.Error()
				return d
			}
			old.Fast = &v
		}
		if len(want) == 0 && !arm && !noFast {
			return d // tidak ada yang perlu atau bisa diubah
		}
		if len(want) > 0 || arm {
			if old.Cards == nil {
				old.Cards = map[string]wakeOldCard{}
			}
			old.Cards[c.ID] = was
		}
		if !keep() {
			return d
		}
		if len(want) > 0 { // dulu: tanpa ini Windows bisa belum menawarkan kartunya sebagai pembangun
			reboot, back, ok := writeCard(sys, c.ID, want, now, fail)
			if d.Reboot, arm = reboot, arm && ok; back {
				if delete(old.Cards, c.ID); had {
					old.Cards[c.ID] = prev
				}
				fail("catatan nilai semula", sys.save(old))
			}
		}
		if arm {
			fail("izin membangunkan PC", sys.setWake(c, true))
		}
		if noFast {
			fail("Fast Startup", sys.setFast(wakeValue{true, "0"}))
		}
	}
	after := sys.facts()
	if c, ok := after.card(s.Card); !s.Undo && len(errs) == 0 && !d.Reboot && (!ok || c.arm() || c.Magic == "off") {
		errs = append(errs, "Windows tidak menerima setelan kartu itu")
	}
	d.Changed = wakeDiff(before, after)
	d.Error = strings.Join(errs, "; ")
	return d
}

// writeCard menulis setelan want ke driver kartu id lalu memulai ulang kartunya. Bila gagal, setelan now ditulis lagi dan
// kartunya dimulai ulang sekali lagi, supaya PC ini tidak kehilangan jaringannya: back = setelannya sudah seperti semula.
func writeCard(sys wakeSys, id string, want, now map[string]wakeValue, fail func(string, error)) (reboot, back, ok bool) {
	put := func(vals map[string]wakeValue) (err error) {
		for name, v := range vals {
			err = errors.Join(err, sys.setValue(id, name, v))
		}
		return err
	}
	err := put(want)
	if err != nil {
		fail("setelan kartu jaringan", err)
	} else if reboot, err = sys.restart(id); err == nil {
		return reboot, false, true
	} else {
		fail("mulai ulang kartu jaringan", err)
	}
	if err = put(now); err != nil {
		fail("setelan semulanya juga tidak bisa ditulis lagi", err)
		return false, false, false
	}
	if reboot, err = sys.restart(id); err != nil {
		fail("setelan semulanya sudah ditulis lagi, tapi kartunya belum jalan. Mulai ulang PC ini", err)
	} else {
		fail("setelan semulanya", errPutBack)
	}
	return reboot, true, false
}

var errPutBack = errors.New("sudah dikembalikan")

// undoWake mengembalikan nilai semula. Yang berhasil dihapus dari old; kartu yang sedang tidak terpasang tetap tercatat.
// restart false: kartunya tidak dimulai ulang, jadi setelannya baru berlaku sesudah PC dimulai ulang.
func undoWake(sys wakeSys, now wakeFacts, old *wakeOld, restart bool, fail func(string, error)) (reboot bool) {
	for id, was := range old.Cards {
		c, ok := now.card(id)
		if !ok {
			fail(was.Name, errors.New("kartu jaringannya sedang tidak terpasang"))
			continue
		}
		bad, wrote := false, false
		try := func(what string, err error) {
			fail(what, err)
			bad = bad || err != nil
		}
		if was.Wake == "off" && c.Wake == "on" {
			try("izin membangunkan PC", sys.setWake(c, false))
		}
		for name, w := range map[string]*wakeValue{magicVal: was.Magic, patternVal: was.Any} {
			if w == nil {
				continue
			}
			v, err := sys.value(id, name)
			if err == nil && v != *w {
				err, wrote = sys.setValue(id, name, *w), true
			}
			try("setelan kartu jaringan", err)
		}
		if wrote && restart {
			r, err := sys.restart(id)
			try("mulai ulang kartu jaringan", err)
			reboot = reboot || r
		}
		if !bad {
			delete(old.Cards, id)
		}
	}
	if old.Fast != nil {
		err := sys.setFast(*old.Fast)
		fail("Fast Startup", err)
		if err == nil {
			old.Fast = nil
		}
	}
	return reboot
}

// restoreWake mengembalikan nilai semula saat FarGrip atau layanannya dihapus, lalu menghapus catatannya. Kartunya tidak
// dimulai ulang. Yang tidak bisa dikembalikan tetap tercatat.
func restoreWake(sys wakeSys) error {
	old, err := sys.load()
	if err != nil || old.At == 0 && !old.any() {
		return err
	}
	var errs []error
	if old.any() {
		undoWake(sys, sys.facts(), &old, false, func(what string, err error) {
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", what, err))
			}
		})
	}
	if old.any() {
		errs = append(errs, sys.save(old))
	} else {
		errs = append(errs, sys.forget())
	}
	return errors.Join(errs...)
}

// wakeDiff = yang berbeda antara dua pembacaan. Kartu yang tidak terbaca di salah satunya dilewati.
func wakeDiff(a, b wakeFacts) []wakeChange {
	out := []wakeChange{}
	for _, x := range a.Cards {
		y, ok := b.card(x.ID)
		if !ok {
			continue
		}
		if x.Wake != y.Wake {
			out = append(out, wakeChange{x.Name, "wake", x.Wake, y.Wake})
		}
		if x.Magic != y.Magic {
			out = append(out, wakeChange{x.Name, "magic", x.Magic, y.Magic})
		}
		if x.Any != y.Any {
			out = append(out, wakeChange{x.Name, "any", x.Any, y.Any})
		}
	}
	if a.Fast != b.Fast {
		out = append(out, wakeChange{"", "fast", a.Fast, b.Fast})
	}
	return out
}

// ---------------- jawaban ke halaman ----------------

// prepSys = Windows bagi aplikasinya, yang jalan tanpa hak Administrator.
type prepSys interface {
	trialSys
	facts() wakeFacts
	old() wakeOld                 // catatan langkah Administrator; kosong bila tidak ada
	admin(args string) error      // minta izin Administrator lalu jalankan exe ini dengan args
	stepResult(tok string) string // laporan permintaan tok; "" = belum ada
}

// wakePrep = /api/local/wakeprep.
type wakePrep struct {
	sys  prepSys
	test *wakeTester

	mu  sync.Mutex
	tok string   // permintaan ke langkah Administrator yang terakhir
	was []string // alamat kartu yang diumumkan sebelum langkah itu; nil = tidak ada yang ditunggu (rejoin)
}

type wakePrepIn struct {
	Action string
	Card   string
	NoFast bool
	Kind   string
	Timer  bool // pertanyaannya menjanjikan bahwa Windows membangunkan PC ini bila ujinya gagal
	Self   bool // PC ini menyala sendiri
}

// serveHTTP: GET = keadaan PC ini, hasil ujinya, dan laporan langkah Administrator (?notes=1: tanpa keadaan PC, untuk ditanya
// berulang). POST {action}: apply {card, noFast} dan undo meminta izin Administrator; check mencari penjaga; test {kind, card}
// menguji; answer {self} menjawab apakah PC ini menyala sendiri sesudah uji Shut down; seen = hasil uji terakhir sudah dibaca.
func (p *wakePrep) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, p.state(r.URL.Query().Get("notes") == ""))
		return
	}
	var in wakePrepIn
	if json.NewDecoder(io.LimitReader(r.Body, 1<<10)).Decode(&in) != nil {
		in = wakePrepIn{}
	}
	code, out := p.do(in)
	w.WriteHeader(code)
	writeJSON(w, out)
}

func (p *wakePrep) state(full bool) map[string]any {
	old := p.sys.old()
	n := p.test.view(old.At)
	m := map[string]any{"notes": n, "undo": old.any()}
	p.mu.Lock()
	tok := p.tok
	p.mu.Unlock()
	if s := p.sys.stepResult(tok); tok != "" && s != "" {
		var d wakeDone
		if json.Unmarshal([]byte(s), &d) != nil {
			d.Error = "laporannya tidak terbaca"
		}
		m["step"] = d
		p.rejoin()
	}
	if full {
		f := p.sys.facts()
		f.advise(n.sleepOnly())
		m["facts"] = f
	}
	return m
}

// rejoin mendaftarkan PC ini lagi ke hub sesudah langkah Administrator, begitu kartunya kembali: selagi kartu itu dimulai
// ulang, PC ini bisa sempat mendaftar tanpa alamatnya.
func (p *wakePrep) rejoin() {
	p.mu.Lock()
	was := p.was
	p.was = nil
	p.mu.Unlock()
	if len(was) == 0 {
		return
	}
	go func() {
		defer guard("siapkan bangun")
		for range 30 {
			app, _, now := p.test.self()
			if app.conf.Home != "" && !slices.ContainsFunc(was, func(m string) bool { return !slices.Contains(now, m) }) {
				break
			}
			time.Sleep(p.test.unit)
		}
		p.test.join()
	}()
}

func (p *wakePrep) do(in wakePrepIn) (int, any) {
	fail := func(code int, msg string) (int, any) { return code, map[string]string{"error": msg} }
	switch in.Action {
	case "apply", "undo":
		s := wakeStep{Undo: true}
		if in.Action == "apply" {
			c, ok := p.sys.facts().card(in.Card)
			if !ok || !wakeCardRe.MatchString(c.ID) {
				return fail(400, "Kartu jaringan itu tidak ada di PC ini")
			}
			s = wakeStep{Card: c.ID, NoFast: in.NoFast}
		}
		tok := randHex(8)
		_, _, was := p.test.self()
		p.mu.Lock()
		p.tok, p.was = tok, was
		p.mu.Unlock()
		if p.sys.admin(s.args(tok)) != nil {
			return fail(400, wakeUACNo)
		}
		return 200, map[string]bool{"ok": true}
	case "check":
		return 200, p.test.guard(in.Kind)
	case "test":
		f := p.sys.facts()
		c, ok := f.card(in.Card)
		switch {
		case !ok:
			return fail(400, "Kartu jaringan itu tidak ada di PC ini")
		case in.Kind == "sleep" && !f.Sleep:
			return fail(400, "Sleep di PC ini tidak bisa diuji")
		}
		f.changed = p.sys.old().At
		return p.test.start(in.Kind, c, f, in.Timer)
	case "answer":
		return p.test.answer(in.Self, p.sys.old().At)
	case "seen":
		p.test.seen()
		return 200, map[string]bool{"ok": true}
	}
	return fail(400, "aksi tidak dikenal")
}

// wakeStepText = isi wakeStepFile.
func wakeStepText(tok string, d wakeDone) string {
	b, _ := json.Marshal(d)
	return fmt.Sprintf("%s\n%s", tok, b)
}

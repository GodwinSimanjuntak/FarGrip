package wake

// "Siapkan dan uji": membuat PC ini bisa dinyalakan dari jauh, lalu membuktikannya. Di berkas ini aturannya: dari keadaan
// kartu jaringan ke saran, langkah Administrator yang mengubah setelan kartunya dan bisa mengembalikannya, dan jawaban ke
// halaman. Ujinya di waketest.go; yang menyentuh Windows di wakeprep_windows.go.

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"fargrip/internal/common"
	"fargrip/internal/proto"
)

// WakeCard = satu kartu jaringan fisik PC ini. Wake = kartu itu boleh membangunkan PC-nya; Magic = kartu itu bereaksi pada
// paket ajaib. Nilainya "on", "off", "no" (kartunya tidak menawarkannya), atau "" (tidak terbaca).
type WakeCard struct {
	ID     string   `json:"id"`   // GUID adapternya
	Name   string   `json:"name"` // nama di Windows, mis. "Ethernet"
	Dev    string   `json:"dev"`  // nama perangkatnya, seperti di Device Manager
	Wired  bool     `json:"wired"`
	Up     bool     `json:"up"`
	Wake   string   `json:"wake"`
	Magic  string   `json:"magic"`
	Any    string   `json:"any"`    // lalu lintas biasa (bukan paket ajaib) juga boleh membangunkan PC-nya: "on", "off", atau ""
	Shut   string   `json:"shut"`   // kartunya tetap siaga sesudah Shut down (shutVals): "on", "off", atau "" bila drivernya tidak punya setelan itu
	Locked bool     `json:"locked"` // "Allow the computer to turn off this device" mati: Windows lalu juga mengunci izin membangunkannya
	Fix    bool     `json:"fix"`    // langkah Administrator bisa memperbaikinya
	Advice []string `json:"advice"` // kode saran (advise)
	Mac    string   `json:"-"`      // alamatnya yang sekarang
	Off    []string `json:"-"`      // yang mati dari shutVals
}

// WakeFacts = keadaan PC ini. Fast = Fast Startup: "on", "off", atau "no" (tanpa berkas hibernasi).
type WakeFacts struct {
	Cards   []WakeCard `json:"cards"`
	Fast    string     `json:"fast"`
	Sleep   bool       `json:"sleep"`   // PC ini bisa Sleep, dan Sleep-nya bisa diuji
	Standby bool       `json:"standby"` // Modern Standby: aplikasi tidak bisa menidurkannya
	Timer   bool       `json:"timer"`   // Windows mengizinkan pengatur waktu membangunkan PC
	Changed int64      `json:"-"`       // WakeOld.At
}

func (f WakeFacts) card(id string) (WakeCard, bool) {
	for _, c := range f.Cards {
		if strings.EqualFold(c.ID, id) {
			return c, true
		}
	}
	return WakeCard{}, false
}

// arm: izin membangunkannya mati dan bisa dinyalakan. Paket ajaib yang mati bisa membuat Windows belum menawarkannya.
func (c WakeCard) arm() bool {
	return !c.Locked && (c.Wake == "off" || c.Wake == "no" && c.Magic == "off")
}

// advise mengisi Fix dan Advice tiap kartu. sleepOnly = ujinya berhasil dari Sleep dan gagal dari Shut down.
func (f *WakeFacts) advise(sleepOnly bool) {
	if f.Cards == nil {
		f.Cards = []WakeCard{}
	}
	for i := range f.Cards {
		c := &f.Cards[i]
		c.Fix = c.arm() || c.Magic == "off" || c.Shut == "off"
		c.Advice = []string{}
		add := func(on bool, code string) {
			if on {
				c.Advice = append(c.Advice, code)
			}
		}
		add(!c.Wired, "wifi")
		add(c.Wired && !c.Up, "cable")
		add(c.Wake != "on" && c.Locked, "locked")
		// Modern Standby: Windows jarang memberi kartu jaringannya izin membangunkan dari Sleep, dan dari Shut down izin itu tidak dipakai
		only := f.Standby && c.Magic == "on"
		add(c.Wake == "no" && !c.arm() && !c.Locked && !only, "nowake")
		add(c.Wake == "no" && !c.Locked && only, "shutonly")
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
	WakeCard
	ifType uint32 // IANA: 6 Ethernet, 71 Wi-Fi
	filter bool
}

// wakeCards memilih kartu jaringan fisik dari rows, juga yang tidak punya alamat IP: kabelnya tidak terpasang, atau dipegang switch
// Hyper-V, yang memindahkan alamat PC-nya ke kartu virtual. Yang membangunkan PC tetap kartu fisiknya, dengan alamat MAC-nya sendiri
// (NDIS: paket ajaib berisi alamat MAC kartunya yang sekarang). inst = ID perangkat sebuah kartu. Kabel lebih dulu.
func wakeCards(rows []cardRow, inst func(id string) string) []WakeCard {
	var wired, wifi []WakeCard
	for _, r := range rows {
		if (r.ifType != 6 && r.ifType != 71) || r.filter || !proto.MacRe.MatchString(r.Mac) || !physCard(inst(r.ID), r.Dev) {
			continue
		}
		if r.Wired = r.ifType == 6; r.Wired {
			wired = append(wired, r.WakeCard)
		} else {
			wifi = append(wifi, r.WakeCard)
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
	MagicVal   = "*WakeOnMagicPacket"
	patternVal = "*WakeOnPattern"
)

// shutVals = setelan driver yang membuat kartunya tetap siaga sesudah Shut down, "1" menyala: "Shutdown Wake-On-Lan" di kartu Realtek,
// "Enable PME" di kartu Intel. Windows tidak punya kata kunci baku untuk ini.
var shutVals = []string{"S5WakeOnLan", "EnablePME"}

const (
	WakeOldFile  = "wake-lama.json"  // nilai semula kartu jaringan, di folder data layanan
	wakeStepFile = "wake-result.txt" // hasil langkah Administrator (penanda, lalu WakeDone)
	WakeStepMax  = 64 << 10          // batas baca keduanya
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

// WakeValue = nilai di registry; Set false = nilainya tidak ada.
type WakeValue struct {
	Set bool   `json:"set"`
	V   string `json:"v,omitempty"`
}

// WakeOldCard = nilai semula satu kartu; yang tidak pernah diubah kosong.
type WakeOldCard struct {
	Name  string               `json:"name"`
	Wake  string               `json:"wake,omitempty"`
	Magic *WakeValue           `json:"magic,omitempty"`
	Any   *WakeValue           `json:"any,omitempty"`  // patternVal
	Shut  map[string]WakeValue `json:"shut,omitempty"` // shutVals
}

// WakeOld = isi WakeOldFile. At = kapan setelannya terakhir diubah (wakeResult.Set).
type WakeOld struct {
	At    int64                  `json:"at"`
	Cards map[string]WakeOldCard `json:"cards,omitempty"`
	Fast  *WakeValue             `json:"fast,omitempty"`
}

func (o WakeOld) Any() bool { return len(o.Cards) > 0 || o.Fast != nil }

// wakeChange = satu setelan yang sungguh berubah. What: "wake", "magic", "any", "shut", atau "fast".
type wakeChange struct {
	Card string `json:"card,omitempty"`
	What string `json:"what"`
	From string `json:"from"`
	To   string `json:"to"`
}

// WakeDone = laporan langkah Administrator.
type WakeDone struct {
	Undo    bool         `json:"undo"`
	Reboot  bool         `json:"reboot,omitempty"` // yang berubah baru berlaku sesudah PC dimulai ulang
	Error   string       `json:"error,omitempty"`
	Changed []wakeChange `json:"changed"`
}

// wakeSys = Windows bagi langkah Administrator. Kartu disebut dengan ID-nya.
type wakeSys interface {
	Facts() WakeFacts
	Value(id, name string) (WakeValue, error)    // setelan driver kartunya (MagicVal, patternVal, shutVals)
	SetValue(id, name string, v WakeValue) error // berlaku sesudah restart
	SetWake(c WakeCard, on bool) error
	Restart(id string) (reboot bool, err error) // kartunya dimulai ulang, dan ditunggu sampai ada lagi; reboot = baru berlaku sesudah PC dimulai ulang
	Fast() (WakeValue, error)
	SetFast(v WakeValue) error
	Load() (WakeOld, error) // belum ada = kosong
	Save(WakeOld) error
	Forget() error // hapus catatannya
}

// runWakeStep mengerjakan s. Kartu yang tidak ditemukan sendiri di PC ini ditolak, dan nilai semula dicatat sebelum ada yang
// diubah. Yang dilaporkan dibaca lagi dari Windows sesudahnya, bukan dari yang diminta.
func runWakeStep(sys wakeSys, s wakeStep, now time.Time) (d WakeDone) {
	d = WakeDone{Undo: s.Undo, Changed: []wakeChange{}}
	before := sys.Facts()
	old, err := sys.Load()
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
		if err := sys.Save(old); err != nil {
			d.Error = "nilai semula tidak bisa dicatat, jadi tidak ada yang diubah: " + err.Error()
			return false
		}
		return true
	}
	if s.Undo {
		if !old.Any() {
			d.Error = "tidak ada setelan yang perlu dikembalikan"
			return d
		}
		if !keep() {
			return d
		}
		d.Reboot = undoWake(sys, before, &old, true, fail)
		fail("catatan nilai semula", sys.Save(old))
	} else {
		c, ok := before.card(s.Card)
		if !ok {
			d.Error = "kartu jaringan itu tidak ada di PC ini"
			return d
		}
		prev, had := old.Cards[c.ID]
		was, arm := prev, c.arm()
		was.Name = c.Name
		now, want := map[string]WakeValue{}, map[string]WakeValue{}
		for _, x := range []struct {
			name, v string
			on      bool
			was     **WakeValue
		}{
			{MagicVal, "1", c.Magic == "off", &was.Magic},
			// kartu yang boleh membangunkan PC juga membangunkannya karena lalu lintas biasa, kecuali ini dimatikan
			{patternVal, "0", (arm || c.Magic == "off") && c.Any == "on", &was.Any},
		} {
			if !x.on {
				continue
			}
			v, err := sys.Value(c.ID, x.name)
			if err != nil {
				d.Error = "setelan kartu jaringan tidak terbaca: " + err.Error()
				return d
			}
			if now[x.name], want[x.name] = v, (WakeValue{true, x.v}); *x.was == nil {
				*x.was = &v
			}
		}
		for _, name := range c.Off {
			v, err := sys.Value(c.ID, name)
			if err != nil {
				d.Error = "setelan kartu jaringan tidak terbaca: " + err.Error()
				return d
			}
			now[name], want[name] = v, WakeValue{true, "1"}
			if _, ok := was.Shut[name]; !ok {
				was.Shut = maps.Clone(was.Shut)
				if was.Shut == nil {
					was.Shut = map[string]WakeValue{}
				}
				was.Shut[name] = v
			}
		}
		if arm && was.Wake == "" {
			was.Wake = "off"
		}
		noFast := s.NoFast && before.Fast == "on"
		if noFast && old.Fast == nil {
			v, err := sys.Fast()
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
				old.Cards = map[string]WakeOldCard{}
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
				fail("catatan nilai semula", sys.Save(old))
			}
		}
		if arm && c.Wake == "no" { // Windows baru menawarkan izinnya sesudah paket ajaibnya menyala. Bila tetap tidak, tidak ada yang gagal (shutonly)
			x, ok := sys.Facts().card(c.ID)
			arm = !ok || x.Wake != "no"
		}
		if arm {
			fail("izin membangunkan PC", sys.SetWake(c, true))
		}
		if noFast {
			fail("Fast Startup", sys.SetFast(WakeValue{true, "0"}))
		}
	}
	after := sys.Facts()
	if c, ok := after.card(s.Card); !s.Undo && len(errs) == 0 && !d.Reboot && (!ok || c.Wake == "off" && !c.Locked || c.Magic == "off" || c.Shut == "off") {
		errs = append(errs, "Windows tidak menerima setelan kartu itu")
	}
	d.Changed = wakeDiff(before, after)
	d.Error = strings.Join(errs, "; ")
	return d
}

// writeCard menulis setelan want ke driver kartu id lalu memulai ulang kartunya. Bila gagal, setelan now ditulis lagi dan
// kartunya dimulai ulang sekali lagi, supaya PC ini tidak kehilangan jaringannya: back = setelannya sudah seperti semula.
func writeCard(sys wakeSys, id string, want, now map[string]WakeValue, fail func(string, error)) (reboot, back, ok bool) {
	put := func(vals map[string]WakeValue) (err error) {
		for name, v := range vals {
			err = errors.Join(err, sys.SetValue(id, name, v))
		}
		return err
	}
	err := put(want)
	if err != nil {
		fail("setelan kartu jaringan", err)
	} else if reboot, err = sys.Restart(id); err == nil {
		return reboot, false, true
	} else {
		fail("mulai ulang kartu jaringan", err)
	}
	if err = put(now); err != nil {
		fail("setelan semulanya juga tidak bisa ditulis lagi", err)
		return false, false, false
	}
	if reboot, err = sys.Restart(id); err != nil {
		fail("setelan semulanya sudah ditulis lagi, tapi kartunya belum jalan. Mulai ulang PC ini", err)
	} else {
		fail("setelan semulanya", errPutBack)
	}
	return reboot, true, false
}

var errPutBack = errors.New("sudah dikembalikan")

// undoWake mengembalikan nilai semula. Yang berhasil dihapus dari old; kartu yang sedang tidak terpasang tetap tercatat.
// restart false: kartunya tidak dimulai ulang, jadi setelannya baru berlaku sesudah PC dimulai ulang.
func undoWake(sys wakeSys, now WakeFacts, old *WakeOld, restart bool, fail func(string, error)) (reboot bool) {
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
			try("izin membangunkan PC", sys.SetWake(c, false))
		}
		vals := map[string]*WakeValue{MagicVal: was.Magic, patternVal: was.Any}
		for name, v := range was.Shut {
			vals[name] = &v
		}
		for name, w := range vals {
			if w == nil {
				continue
			}
			v, err := sys.Value(id, name)
			if err == nil && v != *w {
				err, wrote = sys.SetValue(id, name, *w), true
			}
			try("setelan kartu jaringan", err)
		}
		if wrote && restart {
			r, err := sys.Restart(id)
			try("mulai ulang kartu jaringan", err)
			reboot = reboot || r
		}
		if !bad {
			delete(old.Cards, id)
		}
	}
	if old.Fast != nil {
		err := sys.SetFast(*old.Fast)
		fail("Fast Startup", err)
		if err == nil {
			old.Fast = nil
		}
	}
	return reboot
}

// RestoreWake mengembalikan nilai semula saat FarGrip atau layanannya dihapus, lalu menghapus catatannya. Kartunya tidak
// dimulai ulang. Yang tidak bisa dikembalikan tetap tercatat.
func RestoreWake(sys wakeSys) error {
	old, err := sys.Load()
	if err != nil || old.At == 0 && !old.Any() {
		return err
	}
	var errs []error
	if old.Any() {
		undoWake(sys, sys.Facts(), &old, false, func(what string, err error) {
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", what, err))
			}
		})
	}
	if old.Any() {
		errs = append(errs, sys.Save(old))
	} else {
		errs = append(errs, sys.Forget())
	}
	return errors.Join(errs...)
}

// wakeDiff = yang berbeda antara dua pembacaan. Kartu yang tidak terbaca di salah satunya dilewati.
func wakeDiff(a, b WakeFacts) []wakeChange {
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
		if x.Shut != y.Shut {
			out = append(out, wakeChange{x.Name, "shut", x.Shut, y.Shut})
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
	Facts() WakeFacts
	Old() WakeOld                 // catatan langkah Administrator; kosong bila tidak ada
	Admin(args string) error      // minta izin Administrator lalu jalankan exe ini dengan args
	StepResult(tok string) string // laporan permintaan tok; "" = belum ada
}

// WakePrep = /api/local/wakeprep.
type WakePrep struct {
	Sys  prepSys
	Test *WakeTester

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

// ServeHTTP: GET = keadaan PC ini, hasil ujinya, dan laporan langkah Administrator (?notes=1: tanpa keadaan PC, untuk ditanya
// berulang). POST {action}: apply {card, noFast} dan undo meminta izin Administrator; check mencari penjaga; test {kind, card}
// menguji; answer {self} menjawab apakah PC ini menyala sendiri sesudah uji Shut down; seen = hasil uji terakhir sudah dibaca.
func (p *WakePrep) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		common.WriteJSON(w, p.state(r.URL.Query().Get("notes") == ""))
		return
	}
	var in wakePrepIn
	if json.NewDecoder(io.LimitReader(r.Body, 1<<10)).Decode(&in) != nil {
		in = wakePrepIn{}
	}
	code, out := p.do(in)
	w.WriteHeader(code)
	common.WriteJSON(w, out)
}

func (p *WakePrep) state(full bool) map[string]any {
	old := p.Sys.Old()
	n := p.Test.View(old.At)
	m := map[string]any{"notes": n, "undo": old.Any()}
	p.mu.Lock()
	tok := p.tok
	p.mu.Unlock()
	if s := p.Sys.StepResult(tok); tok != "" && s != "" {
		var d WakeDone
		if json.Unmarshal([]byte(s), &d) != nil {
			d.Error = "laporannya tidak terbaca"
		}
		m["step"] = d
		p.rejoin()
	}
	if full {
		f := p.Sys.Facts()
		f.advise(n.sleepOnly())
		m["facts"] = f
	}
	return m
}

// rejoin mendaftarkan PC ini lagi ke hub sesudah langkah Administrator, begitu kartunya kembali: selagi kartu itu dimulai
// ulang, PC ini bisa sempat mendaftar tanpa alamatnya.
func (p *WakePrep) rejoin() {
	p.mu.Lock()
	was := p.was
	p.was = nil
	p.mu.Unlock()
	if len(was) == 0 {
		return
	}
	go func() {
		defer common.Guard("siapkan bangun")
		for range 30 {
			app, _, now := p.Test.self()
			if app.Conf.Home != "" && !slices.ContainsFunc(was, func(m string) bool { return !slices.Contains(now, m) }) {
				break
			}
			time.Sleep(p.Test.Unit)
		}
		p.Test.join()
	}()
}

func (p *WakePrep) do(in wakePrepIn) (int, any) {
	fail := func(code int, msg string) (int, any) { return code, map[string]string{"error": msg} }
	switch in.Action {
	case "apply", "undo":
		s := wakeStep{Undo: true}
		if in.Action == "apply" {
			c, ok := p.Sys.Facts().card(in.Card)
			if !ok || !wakeCardRe.MatchString(c.ID) {
				return fail(400, "Kartu jaringan itu tidak ada di PC ini")
			}
			s = wakeStep{Card: c.ID, NoFast: in.NoFast}
		}
		tok := common.RandHex(8)
		_, _, was := p.Test.self()
		p.mu.Lock()
		p.tok, p.was = tok, was
		p.mu.Unlock()
		if p.Sys.Admin(s.args(tok)) != nil {
			return fail(400, wakeUACNo)
		}
		return 200, map[string]bool{"ok": true}
	case "check":
		return 200, p.Test.Guard(in.Kind)
	case "test":
		f := p.Sys.Facts()
		c, ok := f.card(in.Card)
		switch {
		case !ok:
			return fail(400, "Kartu jaringan itu tidak ada di PC ini")
		case in.Kind == "sleep" && !f.Sleep:
			return fail(400, "Sleep di PC ini tidak bisa diuji")
		}
		f.Changed = p.Sys.Old().At
		return p.Test.Start(in.Kind, c, f, in.Timer)
	case "answer":
		return p.Test.Answer(in.Self, p.Sys.Old().At)
	case "seen":
		p.Test.Seen()
		return 200, map[string]bool{"ok": true}
	}
	return fail(400, "aksi tidak dikenal")
}

// wakeStepText = isi wakeStepFile.
func wakeStepText(tok string, d WakeDone) string {
	b, _ := json.Marshal(d)
	return fmt.Sprintf("%s\n%s", tok, b)
}

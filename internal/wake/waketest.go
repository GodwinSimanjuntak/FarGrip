package wake

// Uji sungguhan "Siapkan dan uji": penjaga di jaringan ini disuruh membangunkan PC ini beberapa detik lagi, lalu PC ini tidur
// (atau Shut down). Hasilnya dinilai dari jamnya dan dari sebab bangun yang dicatat Windows, dan disimpan di berkasnya sendiri
// (wake.json): config.json dipakai bersama host SYSTEM dan tidak ikut membesar.

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io/fs"
	"log"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"fargrip/internal/common"
	"fargrip/internal/proto"
	"fargrip/internal/winapi"
)

const (
	wakeDelaySleep = 30          // detik antara perintah dan sinyalnya
	wakeDelayOff   = WolMaxDelay // Shut down lebih lama selesainya
	wakeTimerAfter = 180         // Windows membangunkan PC ini sendiri bila ujinya gagal
	wakeInstant    = 10          // tanpa sebab bangun yang tercatat, hanya bangun secepat ini sesudah sinyalnya yang berarti
	wakeInSleep    = 60          // paling lama dari sinyal sampai PC bangun dari Sleep
	wakeByCard     = 120         // ... menurut catatan yang menyebut kartunya: penjaganya bisa terlambat mengirim
	wakeInOff      = 120         // dan dari mati sampai Windows mulai: BIOS-nya jalan dulu
)

// wakeTrial = uji yang sedang berjalan. Waktunya detik Unix.
type wakeTrial struct {
	Kind  string     `json:"kind"`           // "sleep" | "off"
	Card  string     `json:"card"`           // nama kartunya di Windows
	Dev   string     `json:"dev"`            // nama perangkatnya, untuk dicocokkan dengan sebab bangun
	Also  []wakeName `json:"also,omitempty"` // kartu fisik lain di PC ini: sinyalnya sampai ke semua yang tersambung
	Sent  int64      `json:"sent"`
	Delay int64      `json:"delay"`
	Timer int64      `json:"timer,omitempty"` // Windows membangunkannya pada waktu ini; 0 = tidak bisa
	Set   int64      `json:"set,omitempty"`   // WakeOld.At saat diuji
}

type wakeName struct {
	Card string `json:"card"`
	Dev  string `json:"dev"`
}

// cards = semua kartu fisik PC ini, yang diuji lebih dulu.
func (t wakeTrial) cards() []wakeName { return append([]wakeName{{t.Card, t.Dev}}, t.Also...) }

func (t wakeTrial) due() int64 { return t.Sent + t.Delay }

// wakeResult: hanya berlaku selama WakeOld.At masih Set, jadi tidak sesudah setelan kartunya diubah atau dikembalikan.
type wakeResult struct {
	OK   bool   `json:"ok"`
	At   int64  `json:"at"`
	Card string `json:"card"`
	Via  string `json:"via,omitempty"` // yang membangunkan PC ini, bila bukan kartu yang diuji
	Set  int64  `json:"set,omitempty"`
}

// WakeVerdict = penilaian satu uji. State: "ok", "fail", atau "" (tidak membuktikan apa-apa); Why = sebabnya.
type WakeVerdict struct {
	State string `json:"state"`
	Why   string `json:"why,omitempty"`
}

type wakeLast struct {
	WakeVerdict
	Kind string `json:"kind"`
	At   int64  `json:"at"`
	Card string `json:"card,omitempty"`
	Set  int64  `json:"set,omitempty"`
	Sent int64  `json:"sent,omitempty"` // kapan ujinya dimulai; At = kapan dinilai
}

// WakeNotes = isi wake.json. Tanpa Sleep / Off keadaannya "belum diuji". Last = hasil yang belum dibaca pengguna, atau
// pertanyaan yang belum dijawabnya (WhyAsk).
type WakeNotes struct {
	Trial *wakeTrial  `json:"trial,omitempty"`
	Sleep *wakeResult `json:"sleep,omitempty"`
	Off   *wakeResult `json:"off,omitempty"`
	Last  *wakeLast   `json:"last,omitempty"`
}

func (n WakeNotes) sleepOnly() bool { return n.Sleep != nil && n.Sleep.OK && n.Off != nil && !n.Off.OK }

// ---------------- penilaian ----------------

// WhyAsk: PC ini menyala lagi pada waktunya, tetapi hanya orangnya yang tahu apakah ia yang menekan tombol dayanya.
const WhyAsk = "ask"

// judgeSleep: slept / woke = kapan PC ini tidur dan bangun (0 = tidak pernah), src = sebab bangunnya (wakeSource).
func judgeSleep(t wakeTrial, slept, woke int64, src string) WakeVerdict {
	switch {
	case slept == 0 || woke == 0:
		return WakeVerdict{"", "stayed"}
	case slept >= t.due():
		return WakeVerdict{"", "slow"} // sinyalnya datang selagi PC ini masih menyala
	case woke < t.due()-2:
		return WakeVerdict{"", "early"}
	case src == "card" && woke <= t.due()+wakeByCard:
		return WakeVerdict{"ok", ""}
	case t.Timer > 0 && woke >= t.Timer-5:
		return WakeVerdict{"fail", "timer"}
	case woke > t.due()+wakeInSleep:
		return WakeVerdict{"fail", "late"}
	case src != "":
		return WakeVerdict{"", "other"}
	case woke > t.due()+wakeInstant:
		return WakeVerdict{"", "unsure"}
	}
	return WakeVerdict{"ok", ""}
}

// judgeOff: off = kapan Windows berhenti (0 = tidak tercatat; mis. dengan Fast Startup), boot = kapan ia mulai lagi (0 = tidak
// tercatat), src = sebabnya (wakeSource). Dari jamnya saja tidak pernah "ok": orang yang menekan tombol daya terlihat sama.
func judgeOff(t wakeTrial, off, boot int64, src string) WakeVerdict {
	switch {
	case boot == 0:
		return WakeVerdict{"", "unlogged"}
	case off >= t.due():
		return WakeVerdict{"", "slow"}
	case boot < t.due()-2:
		return WakeVerdict{"", "early"}
	case boot > t.due()+wakeInOff:
		return WakeVerdict{"fail", "late"}
	case src == "card":
		return WakeVerdict{"ok", ""}
	case src != "":
		return WakeVerdict{"", "other"}
	}
	return WakeVerdict{"", WhyAsk}
}

// judgeStart menilai uji t yang masih tercatat saat aplikasi dimulai. PC yang harus dimulai ulang sesudah uji Sleep tidak
// pernah bangun. card = kartu yang membangunkannya, "" = tidak disebut.
func judgeStart(t wakeTrial, ev []WakeEvent) (v WakeVerdict, card string) {
	off, boot := bootAfter(ev, t.Sent)
	switch {
	case t.Kind == "off":
		src, card, _ := wakeSource(ev, max(t.Sent, boot-30), boot+120, t.cards())
		return judgeOff(t, off, boot, src), card
	case boot > t.due()+wakeInSleep:
		return WakeVerdict{"fail", "late"}, ""
	}
	return WakeVerdict{"", "cut"}, ""
}

// ---------------- log Windows ----------------

const (
	EvWake = "Microsoft-Windows-Power-Troubleshooter" // 1: PC bangun, dan sebabnya
	EvBoot = "Microsoft-Windows-Kernel-Boot"          // 27: Windows mulai; lewat Fast Startup tidak selalu tercatat
	EvCore = "Microsoft-Windows-Kernel-General"       // 12: Windows mulai, 13: Windows berhenti; keduanya tidak lewat Fast Startup
)

type WakeEvent struct {
	Source string
	ID     int
	At     int64
	Type   int    // sebab bangun menurut EvWake: 1 tombol daya, 5 perangkat, 6 pengatur waktu
	Text   string // perangkat atau tugas yang membangunkannya
}

// wakeLogQuery = catatan yang dibutuhkan sejak detik since, untuk "wevtutil qe System /q:".
func wakeLogQuery(since int64) string {
	one := func(src string, id int) string {
		return "(Provider[@Name='" + src + "'] and EventID=" + strconv.Itoa(id) + ")"
	}
	return "*[System[(" + one(EvWake, 1) + " or " + one(EvBoot, 27) + " or " + one(EvCore, 12) + " or " + one(EvCore, 13) + ") and TimeCreated[@SystemTime>='" +
		time.Unix(since, 0).UTC().Format("2006-01-02T15:04:05.000Z") + "']]]"
}

// parseWakeLog membaca keluaran wevtutil /f:xml: deretan <Event> tanpa pembungkus. Berhenti di bagian yang tidak terbaca.
func parseWakeLog(b []byte) (out []WakeEvent) {
	d := xml.NewDecoder(bytes.NewReader(bytes.ToValidUTF8(b, []byte("?"))))
	for {
		var e struct {
			System struct {
				Provider struct {
					Name string `xml:",attr"`
				}
				EventID     int
				TimeCreated struct {
					SystemTime string `xml:",attr"`
				}
			}
			Data []struct {
				Name string `xml:",attr"`
				V    string `xml:",chardata"`
			} `xml:"EventData>Data"`
		}
		if d.Decode(&e) != nil {
			return out
		}
		at, err := time.Parse(time.RFC3339Nano, e.System.TimeCreated.SystemTime)
		if err != nil {
			continue
		}
		x := WakeEvent{Source: e.System.Provider.Name, ID: e.System.EventID, At: at.Unix()}
		for _, v := range e.Data {
			switch v.Name {
			case "WakeSourceType":
				x.Type, _ = strconv.Atoi(strings.TrimSpace(v.V))
			case "WakeSourceText":
				x.Text = strings.TrimSpace(v.V)
			}
		}
		out = append(out, x)
	}
}

// pciPort: port PCI Express, dalam bahasa Windows apa pun yang menulisnya begitu ("Stammport", "puerto raíz"). Kartu jaringan
// yang membangunkan PC kadang dicatat dengan nama port tempatnya terpasang.
var pciPort = regexp.MustCompile(`(?i)pci[ -]express.*(port|puert)|(port|puert).*pci[ -]express`)

// wakeSource = sebab PC ini bangun pada catatan pertama antara detik from dan to: "card" (salah satu cards; card = namanya), "timer", "button",
// "other" (perangkat lain yang disebut namanya), atau "" bila tidak tercatat, tidak dikenal, atau pciPort. found = catatannya
// sudah ada.
func wakeSource(ev []WakeEvent, from, to int64, cards []wakeName) (src, card string, found bool) {
	for _, e := range ev {
		if e.Source != EvWake || e.ID != 1 || e.At < from || e.At > to {
			continue
		}
		i := slices.IndexFunc(cards, func(c wakeName) bool { return inDevList(e.Text, c.Dev) })
		switch {
		case e.Type == 6:
			return "timer", "", true
		case e.Type == 1:
			return "button", "", true
		case i >= 0:
			return "card", cards[i].Card, true
		case e.Text == "" || pciPort.MatchString(e.Text):
			return "", "", true
		}
		return "other", "", true
	}
	return "", "", false
}

// starts: catatan bahwa Windows mulai. EvWake 1 satu-satunya yang pasti ada sesudah Fast Startup.
func (e WakeEvent) starts() bool {
	return e.Source == EvBoot && e.ID == 27 || e.Source == EvCore && e.ID == 12 || e.Source == EvWake && e.ID == 1
}

// bootAfter = kapan Windows pertama kali mulai lagi sesudah detik sent, dan kapan ia berhenti sebelum itu.
func bootAfter(ev []WakeEvent, sent int64) (off, boot int64) {
	for _, e := range ev {
		if e.starts() && e.At >= sent && (boot == 0 || e.At < boot) {
			boot = e.At
		}
	}
	for _, e := range ev {
		if e.Source == EvCore && e.ID == 13 && e.At >= sent && e.At <= boot {
			off = max(off, e.At)
		}
	}
	return off, boot
}

// ---------------- penjaga ----------------

// WakeGuard = bisakah ujinya dimulai sekarang. Why "" = ya, lewat Relays; selain itu sebabnya:
//
//	login   PC ini tidak masuk akun           off      izinnya mati, atau alamat kartunya belum sampai di hub
//	hub     hub-nya belum mengenal jeda       none     tidak ada penjaga yang menyala di jaringan ini
//	old     penjaganya belum mengenal jeda    unknown  belum pasti ada penjaga di jaringan ini
//	key     PC ini belum punya kunci bangun   error    lihat Error
//	down    kartu yang diuji tidak tersambung (start)
type WakeGuard struct {
	Why    string            `json:"why"`
	Error  string            `json:"error,omitempty"`
	Relays []string          `json:"relays"`
	Guards []proto.RelayName `json:"guards,omitempty"`
	macs   []string          // alamat yang harus disetujui pengirimnya (WakeIn.Macs)
}

func wakeDelay(kind string) int {
	if kind == "off" {
		return wakeDelayOff
	}
	return wakeDelaySleep
}

// Guard memeriksa siapa yang bisa membangunkan PC ini sendiri; tidak mengirim apa pun.
func (t *WakeTester) Guard(kind string) WakeGuard {
	no := func(why string) WakeGuard { return WakeGuard{Why: why, Relays: []string{}} }
	app, id, mine := t.self()
	switch {
	case app.Conf.Token == "":
		return no("login")
	case len(mine) == 0:
		return no("off")
	}
	code, out := app.Serve(WakeIn{ID: id, Check: true, Delay: wakeDelay(kind)})
	rep, ok := out.(WakeRep)
	switch {
	case code == 404:
		return no("off")
	case code == 409:
		return no("hub")
	case !ok:
		g := no("error")
		if m, _ := out.(map[string]string); m != nil {
			g.Error = m["error"]
		}
		return g
	case len(app.Conf.Ring) == 0:
		return no("key")
	case !slices.Equal(slices.Sorted(slices.Values(rep.all)), slices.Sorted(slices.Values(mine))): // hub belum menerima alamat PC ini yang sekarang; yang lama pun bertanda tangan sah
		t.join()
		return no("off")
	case rep.Net == "same" && len(rep.Relays) > 0:
		return WakeGuard{Relays: rep.Relays, Guards: rep.Guards, macs: rep.Macs}
	case rep.Net == "same":
		return no("old")
	case rep.Net == "none":
		return no("none")
	}
	return no("unknown")
}

// join mendaftarkan PC ini lagi ke hub, paling sering sekali per 15 detik.
func (t *WakeTester) join() {
	now := t.Now()
	t.Mu.Lock()
	early := !t.joined.IsZero() && now.Sub(t.joined) < 15*time.Second
	if !early {
		t.joined = now
	}
	t.Mu.Unlock()
	if !early && t.Again != nil {
		t.Again()
	}
}

// ---------------- jalannya uji ----------------

// trialSys = Windows bagi jalannya uji.
type trialSys interface {
	Arm(at time.Time) (stop func(), ok bool) // bangunkan PC ini pada waktu at
	Sleep() error                            // kembali sesudah PC bangun lagi
	Off(fast bool) error                     // Shut down seperti dari Start; fast = lewat Fast Startup
	Events(since int64) []WakeEvent
}

type WakeTester struct {
	sys   trialSys
	Path  string                             // wake.json
	self  func() (WakeApp, string, []string) // jalan ke hub, ID PC ini, dan alamat kartunya yang diumumkan
	Now   func() time.Time
	Unit  time.Duration // satu detik; tes memendekkannya
	Again func()        // daftarkan PC ini lagi ke hub; boleh nil

	Mu          sync.Mutex
	notes       WakeNotes
	slept, woke int64
	joined      time.Time
	bell        chan struct{} // PC ini bangun selama uji Sleep
}

func NewWakeTester(sys trialSys, path string, self func() (WakeApp, string, []string)) *WakeTester {
	t := &WakeTester{sys: sys, Path: path, self: self, Now: time.Now, Unit: time.Second, bell: make(chan struct{}, 1)}
	b, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(b, &t.notes)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Printf("uji bangun: %s tidak terbaca: %v", path, err)
		t.notes = WakeNotes{}
	}
	return t
}

// saveLocked menyimpan catatannya; dipanggil dengan t.mu terkunci.
func (t *WakeTester) saveLocked() error {
	b, _ := json.Marshal(t.notes)
	return common.WriteFileAtomic(t.Path, b)
}

// View = catatannya untuk halaman. set = WakeOld.At sekarang: hasil dan pertanyaan dengan setelan lain tidak berlaku lagi.
func (t *WakeTester) View(set int64) WakeNotes {
	t.Mu.Lock()
	defer t.Mu.Unlock()
	n := t.notes
	if n.Sleep != nil && n.Sleep.Set != set {
		n.Sleep = nil
	}
	if n.Off != nil && n.Off.Set != set {
		n.Off = nil
	}
	if n.Last != nil && n.Last.Why == WhyAsk && n.Last.Set != set {
		n.Last = nil
	}
	return n
}

func (t *WakeTester) Seen() {
	t.Mu.Lock()
	defer t.Mu.Unlock()
	if t.notes.Last != nil && t.notes.Last.Why != WhyAsk { // pertanyaan tinggal sampai dijawab
		t.notes.Last = nil
		t.saveLocked()
	}
}

// Answer: jawaban atas WhyAsk. self = PC ini mati lalu menyala sendiri. Hasilnya bertanggal uji itu, bukan jawabannya. set =
// WakeOld.At sekarang: pertanyaan tentang setelan yang sudah diganti tidak bisa dijawab lagi.
func (t *WakeTester) Answer(self bool, set int64) (int, any) {
	t.Mu.Lock()
	defer t.Mu.Unlock()
	l := t.notes.Last
	if l == nil || l.Why != WhyAsk {
		return 409, map[string]string{"error": "Hasil uji itu sudah dijawab"}
	}
	if l.Set != set {
		return 409, map[string]string{"error": "Setelan kartu jaringan sudah berubah sejak uji itu. Uji lagi."}
	}
	n := *l
	if n.WakeVerdict = (WakeVerdict{"ok", ""}); !self {
		n.WakeVerdict = WakeVerdict{"fail", "pressed"}
	}
	t.notes.Last, t.notes.Off = &n, &wakeResult{OK: self, At: l.At, Card: l.Card, Set: l.Set}
	if err := t.saveLocked(); err != nil {
		log.Printf("uji bangun: jawabannya tidak tersimpan: %v", err)
	}
	return 200, map[string]bool{"ok": true}
}

// Start mengirim perintah bangun berjeda untuk PC ini, lalu menidurkan atau mematikannya. PC ini hanya ditidurkan bila sebuah
// penjaga di jaringan ini memastikan sudah menerima perintahnya. promised = pengguna menyetujuinya dengan janji bahwa Windows
// membangunkan PC ini bila ujinya gagal: bila itu tidak bisa dipasang, ia ditanya lagi (Why "timer").
func (t *WakeTester) Start(kind string, c WakeCard, f WakeFacts, promised bool) (int, any) {
	fail := func(code int, msg string) (int, any) { return code, map[string]string{"error": msg} }
	if kind != "sleep" && kind != "off" {
		return fail(400, "aksi tidak dikenal")
	}
	if !c.Up { // sinyalnya akan sampai lewat kartu lain, dan hasilnya tercatat atas nama kartu ini
		return 409, WakeGuard{Why: "down", Relays: []string{}}
	}
	g := t.Guard(kind)
	if g.Why != "" {
		return 409, g
	}
	tr := wakeTrial{Kind: kind, Card: c.Name, Dev: c.Dev, Sent: t.Now().Unix(), Delay: int64(wakeDelay(kind)), Set: f.Changed}
	for _, x := range f.Cards {
		if x.ID != c.ID {
			tr.Also = append(tr.Also, wakeName{x.Name, x.Dev})
		}
	}
	stop := func() {}
	if kind == "sleep" { // sebelum perintahnya dikirim: tanpa ini, yang sudah dikirim tidak bisa ditarik lagi
		if at := time.Unix(tr.Sent+wakeTimerAfter, 0); f.Timer {
			if s, on := t.sys.Arm(at); on {
				stop, tr.Timer = s, at.Unix()
			}
		}
		if promised && tr.Timer == 0 {
			return 409, map[string]string{"why": "timer"}
		}
	}
	t.Mu.Lock()
	if t.notes.Trial != nil {
		t.Mu.Unlock()
		stop()
		return fail(409, "Uji sebelumnya belum selesai")
	}
	t.notes.Trial, t.notes.Last, t.slept, t.woke = &tr, nil, 0, 0
	err := t.saveLocked()
	t.Mu.Unlock()
	drop := func(code int, msg string) (int, any) {
		stop()
		t.Mu.Lock()
		t.notes.Trial = nil
		t.saveLocked()
		t.Mu.Unlock()
		return fail(code, msg)
	}
	if err != nil {
		return drop(500, "Hasil uji tidak bisa disimpan di PC ini, jadi ujinya tidak dimulai: "+err.Error())
	}
	app, id, _ := t.self()
	code, out := app.Serve(WakeIn{ID: id, Macs: g.macs, Delay: int(tr.Delay)})
	rep, ok := out.(WakeRep)
	if !ok {
		msg := ""
		if m, _ := out.(map[string]string); m != nil {
			msg = m["error"]
		}
		return drop(code, msg)
	}
	if rep.Net != "same" || len(rep.Relays) == 0 {
		return drop(409, "Penjaga di jaringan ini tidak memastikan sudah menerima perintahnya, jadi ujinya tidak dimulai. Coba lagi sebentar lagi.")
	}
	log.Printf("uji bangun (%s): sinyalnya dikirim penjaga %d detik lagi, Windows membangunkan sendiri: %s", kind, tr.Delay, common.YaTidak(tr.Timer > 0))
	go func() {
		defer common.Guard("uji bangun")
		time.Sleep(3 * t.Unit / 2) // halamannya sempat menerima jawaban
		if kind == "sleep" {
			v, card := t.runSleep(tr)
			t.finish(tr, v, card)
			stop()
			return
		}
		err := t.sys.Off(f.Fast == "on")
		if err == nil {
			time.Sleep(150 * t.Unit) // biasanya tidak pernah lewat dari sini
		} else {
			log.Printf("uji bangun: Shut down ditolak: %v", err)
		}
		t.finish(tr, WakeVerdict{"", "stayed"}, "")
	}()
	return 200, map[string]any{"ok": true, "timer": tr.Timer > 0}
}

func (t *WakeTester) runSleep(tr wakeTrial) (v WakeVerdict, card string) {
	select { // sisa uji sebelumnya
	case <-t.bell:
	default:
	}
	if err := t.sys.Sleep(); err != nil {
		log.Printf("uji bangun: Sleep ditolak: %v", err)
		return WakeVerdict{"", "stayed"}, ""
	}
	// Kabar bangunnya bisa menyusul sesudah Sleep kembali. Dihitung per detik, bukan satu batas waktu: jamnya ikut maju selama
	// PC tidur, jadi batas itu bisa lewat tepat sebelum kabarnya datang.
	var slept, woke int64
	for i := 0; i < 600 && woke == 0 && (slept > 0 || i < 30); i++ {
		if i > 0 {
			select {
			case <-t.bell:
			case <-time.After(t.Unit):
			}
		}
		t.Mu.Lock()
		slept, woke = t.slept, t.woke
		t.Mu.Unlock()
	}
	src := ""
	for i, found := 0, false; i < 3 && !found && woke > 0; i++ { // Windows mencatat sebabnya beberapa detik sesudah bangun
		time.Sleep(5 * t.Unit)
		src, card, found = wakeSource(t.sys.Events(tr.Sent), slept, woke+120, tr.cards())
	}
	log.Printf("uji bangun: tidur %d detik dan bangun %d detik sesudah perintahnya, sebab %q", slept-tr.Sent, woke-tr.Sent, src)
	return judgeSleep(tr, slept, woke, src), card
}

// Event = kabar daya Windows (PBT_*). Aman untuk t nil.
func (t *WakeTester) Event(typ uint32) {
	if t == nil {
		return
	}
	t.Mu.Lock()
	defer t.Mu.Unlock()
	now := t.Now().Unix()
	switch {
	case t.notes.Trial == nil || t.notes.Trial.Kind != "sleep":
	case typ == winapi.PbtSuspend && t.slept == 0:
		t.slept = now
	case typ != winapi.PbtSuspend && t.slept != 0 && t.woke == 0:
		t.woke = now
		select {
		case t.bell <- struct{}{}:
		default:
		}
	}
}

// finish mencatat hasilnya. Yang tidak membuktikan apa-apa tidak menghapus hasil sebelumnya. card = kartu yang membangunkan PC ini
// menurut Windows; "" = tidak disebut, dan hasilnya atas nama kartu yang diuji.
func (t *WakeTester) finish(tr wakeTrial, v WakeVerdict, card string) {
	via := ""
	if card != "" && card != tr.Card {
		tr.Card, via = card, card
	}
	at := t.Now().Unix()
	log.Printf("uji bangun (%s): hasil %q %s", tr.Kind, v.State, v.Why)
	t.Mu.Lock()
	defer t.Mu.Unlock()
	t.notes.Trial = nil
	t.notes.Last = &wakeLast{v, tr.Kind, at, tr.Card, tr.Set, tr.Sent}
	if v.State != "" {
		r := &wakeResult{OK: v.State == "ok", At: at, Card: tr.Card, Set: tr.Set}
		if r.OK {
			r.Via = via
		}
		if tr.Kind == "off" {
			t.notes.Off = r
		} else {
			t.notes.Sleep = r
		}
	}
	if err := t.saveLocked(); err != nil {
		log.Printf("uji bangun: hasilnya tidak tersimpan: %v", err)
	}
}

// Resume menilai uji yang masih tercatat saat aplikasi dimulai: PC-nya baru menyala lagi, atau aplikasinya tertutup di tengah
// uji.
func (t *WakeTester) Resume() {
	t.Mu.Lock()
	tr := t.notes.Trial
	t.Mu.Unlock()
	if tr != nil {
		v, card := judgeStart(*tr, t.sys.Events(tr.Sent))
		t.finish(*tr, v, card)
	}
}

package main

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
)

const (
	wakeDelaySleep = 30          // detik antara perintah dan sinyalnya
	wakeDelayOff   = wolMaxDelay // Shut down lebih lama selesainya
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
	Set   int64      `json:"set,omitempty"`   // wakeOld.At saat diuji
}

type wakeName struct {
	Card string `json:"card"`
	Dev  string `json:"dev"`
}

// cards = semua kartu fisik PC ini, yang diuji lebih dulu.
func (t wakeTrial) cards() []wakeName { return append([]wakeName{{t.Card, t.Dev}}, t.Also...) }

func (t wakeTrial) due() int64 { return t.Sent + t.Delay }

// wakeResult: hanya berlaku selama wakeOld.At masih Set, jadi tidak sesudah setelan kartunya diubah atau dikembalikan.
type wakeResult struct {
	OK   bool   `json:"ok"`
	At   int64  `json:"at"`
	Card string `json:"card"`
	Via  string `json:"via,omitempty"` // yang membangunkan PC ini, bila bukan kartu yang diuji
	Set  int64  `json:"set,omitempty"`
}

// wakeVerdict = penilaian satu uji. State: "ok", "fail", atau "" (tidak membuktikan apa-apa); Why = sebabnya.
type wakeVerdict struct {
	State string `json:"state"`
	Why   string `json:"why,omitempty"`
}

type wakeLast struct {
	wakeVerdict
	Kind string `json:"kind"`
	At   int64  `json:"at"`
	Card string `json:"card,omitempty"`
	Set  int64  `json:"set,omitempty"`
	Sent int64  `json:"sent,omitempty"` // kapan ujinya dimulai; At = kapan dinilai
}

// wakeNotes = isi wake.json. Tanpa Sleep / Off keadaannya "belum diuji". Last = hasil yang belum dibaca pengguna, atau
// pertanyaan yang belum dijawabnya (whyAsk).
type wakeNotes struct {
	Trial *wakeTrial  `json:"trial,omitempty"`
	Sleep *wakeResult `json:"sleep,omitempty"`
	Off   *wakeResult `json:"off,omitempty"`
	Last  *wakeLast   `json:"last,omitempty"`
}

func (n wakeNotes) sleepOnly() bool { return n.Sleep != nil && n.Sleep.OK && n.Off != nil && !n.Off.OK }

// ---------------- penilaian ----------------

// whyAsk: PC ini menyala lagi pada waktunya, tetapi hanya orangnya yang tahu apakah ia yang menekan tombol dayanya.
const whyAsk = "ask"

// judgeSleep: slept / woke = kapan PC ini tidur dan bangun (0 = tidak pernah), src = sebab bangunnya (wakeSource).
func judgeSleep(t wakeTrial, slept, woke int64, src string) wakeVerdict {
	switch {
	case slept == 0 || woke == 0:
		return wakeVerdict{"", "stayed"}
	case slept >= t.due():
		return wakeVerdict{"", "slow"} // sinyalnya datang selagi PC ini masih menyala
	case woke < t.due()-2:
		return wakeVerdict{"", "early"}
	case src == "card" && woke <= t.due()+wakeByCard:
		return wakeVerdict{"ok", ""}
	case t.Timer > 0 && woke >= t.Timer-5:
		return wakeVerdict{"fail", "timer"}
	case woke > t.due()+wakeInSleep:
		return wakeVerdict{"fail", "late"}
	case src != "":
		return wakeVerdict{"", "other"}
	case woke > t.due()+wakeInstant:
		return wakeVerdict{"", "unsure"}
	}
	return wakeVerdict{"ok", ""}
}

// judgeOff: off = kapan Windows berhenti (0 = tidak tercatat; mis. dengan Fast Startup), boot = kapan ia mulai lagi (0 = tidak
// tercatat), src = sebabnya (wakeSource). Dari jamnya saja tidak pernah "ok": orang yang menekan tombol daya terlihat sama.
func judgeOff(t wakeTrial, off, boot int64, src string) wakeVerdict {
	switch {
	case boot == 0:
		return wakeVerdict{"", "unlogged"}
	case off >= t.due():
		return wakeVerdict{"", "slow"}
	case boot < t.due()-2:
		return wakeVerdict{"", "early"}
	case boot > t.due()+wakeInOff:
		return wakeVerdict{"fail", "late"}
	case src == "card":
		return wakeVerdict{"ok", ""}
	case src != "":
		return wakeVerdict{"", "other"}
	}
	return wakeVerdict{"", whyAsk}
}

// judgeStart menilai uji t yang masih tercatat saat aplikasi dimulai. PC yang harus dimulai ulang sesudah uji Sleep tidak
// pernah bangun. card = kartu yang membangunkannya, "" = tidak disebut.
func judgeStart(t wakeTrial, ev []wakeEvent) (v wakeVerdict, card string) {
	off, boot := bootAfter(ev, t.Sent)
	switch {
	case t.Kind == "off":
		src, card, _ := wakeSource(ev, max(t.Sent, boot-30), boot+120, t.cards())
		return judgeOff(t, off, boot, src), card
	case boot > t.due()+wakeInSleep:
		return wakeVerdict{"fail", "late"}, ""
	}
	return wakeVerdict{"", "cut"}, ""
}

// ---------------- log Windows ----------------

const (
	evWake = "Microsoft-Windows-Power-Troubleshooter" // 1: PC bangun, dan sebabnya
	evBoot = "Microsoft-Windows-Kernel-Boot"          // 27: Windows mulai; lewat Fast Startup tidak selalu tercatat
	evCore = "Microsoft-Windows-Kernel-General"       // 12: Windows mulai, 13: Windows berhenti; keduanya tidak lewat Fast Startup
)

type wakeEvent struct {
	Source string
	ID     int
	At     int64
	Type   int    // sebab bangun menurut evWake: 1 tombol daya, 5 perangkat, 6 pengatur waktu
	Text   string // perangkat atau tugas yang membangunkannya
}

// wakeLogQuery = catatan yang dibutuhkan sejak detik since, untuk "wevtutil qe System /q:".
func wakeLogQuery(since int64) string {
	one := func(src string, id int) string {
		return "(Provider[@Name='" + src + "'] and EventID=" + strconv.Itoa(id) + ")"
	}
	return "*[System[(" + one(evWake, 1) + " or " + one(evBoot, 27) + " or " + one(evCore, 12) + " or " + one(evCore, 13) + ") and TimeCreated[@SystemTime>='" +
		time.Unix(since, 0).UTC().Format("2006-01-02T15:04:05.000Z") + "']]]"
}

// parseWakeLog membaca keluaran wevtutil /f:xml: deretan <Event> tanpa pembungkus. Berhenti di bagian yang tidak terbaca.
func parseWakeLog(b []byte) (out []wakeEvent) {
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
		x := wakeEvent{Source: e.System.Provider.Name, ID: e.System.EventID, At: at.Unix()}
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
func wakeSource(ev []wakeEvent, from, to int64, cards []wakeName) (src, card string, found bool) {
	for _, e := range ev {
		if e.Source != evWake || e.ID != 1 || e.At < from || e.At > to {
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

// starts: catatan bahwa Windows mulai. evWake 1 satu-satunya yang pasti ada sesudah Fast Startup.
func (e wakeEvent) starts() bool {
	return e.Source == evBoot && e.ID == 27 || e.Source == evCore && e.ID == 12 || e.Source == evWake && e.ID == 1
}

// bootAfter = kapan Windows pertama kali mulai lagi sesudah detik sent, dan kapan ia berhenti sebelum itu.
func bootAfter(ev []wakeEvent, sent int64) (off, boot int64) {
	for _, e := range ev {
		if e.starts() && e.At >= sent && (boot == 0 || e.At < boot) {
			boot = e.At
		}
	}
	for _, e := range ev {
		if e.Source == evCore && e.ID == 13 && e.At >= sent && e.At <= boot {
			off = max(off, e.At)
		}
	}
	return off, boot
}

// ---------------- penjaga ----------------

// wakeGuard = bisakah ujinya dimulai sekarang. Why "" = ya, lewat Relays; selain itu sebabnya:
//
//	login   PC ini tidak masuk akun           off      izinnya mati, atau alamat kartunya belum sampai di hub
//	hub     hub-nya belum mengenal jeda       none     tidak ada penjaga yang menyala di jaringan ini
//	old     penjaganya belum mengenal jeda    unknown  belum pasti ada penjaga di jaringan ini
//	key     PC ini belum punya kunci bangun   error    lihat Error
//	down    kartu yang diuji tidak tersambung (start)
type wakeGuard struct {
	Why    string      `json:"why"`
	Error  string      `json:"error,omitempty"`
	Relays []string    `json:"relays"`
	Guards []relayName `json:"guards,omitempty"`
	macs   []string    // alamat yang harus disetujui pengirimnya (wakeIn.Macs)
}

func wakeDelay(kind string) int {
	if kind == "off" {
		return wakeDelayOff
	}
	return wakeDelaySleep
}

// guard memeriksa siapa yang bisa membangunkan PC ini sendiri; tidak mengirim apa pun.
func (t *wakeTester) guard(kind string) wakeGuard {
	no := func(why string) wakeGuard { return wakeGuard{Why: why, Relays: []string{}} }
	app, id, mine := t.self()
	switch {
	case app.conf.Token == "":
		return no("login")
	case len(mine) == 0:
		return no("off")
	}
	code, out := app.serve(wakeIn{ID: id, Check: true, Delay: wakeDelay(kind)})
	rep, ok := out.(wakeRep)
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
	case len(app.conf.Ring) == 0:
		return no("key")
	case !slices.Equal(slices.Sorted(slices.Values(rep.all)), slices.Sorted(slices.Values(mine))): // hub belum menerima alamat PC ini yang sekarang; yang lama pun bertanda tangan sah
		t.join()
		return no("off")
	case rep.Net == "same" && len(rep.Relays) > 0:
		return wakeGuard{Relays: rep.Relays, Guards: rep.Guards, macs: rep.Macs}
	case rep.Net == "same":
		return no("old")
	case rep.Net == "none":
		return no("none")
	}
	return no("unknown")
}

// join mendaftarkan PC ini lagi ke hub, paling sering sekali per 15 detik.
func (t *wakeTester) join() {
	now := t.now()
	t.mu.Lock()
	early := !t.joined.IsZero() && now.Sub(t.joined) < 15*time.Second
	if !early {
		t.joined = now
	}
	t.mu.Unlock()
	if !early && t.again != nil {
		t.again()
	}
}

// ---------------- jalannya uji ----------------

// trialSys = Windows bagi jalannya uji.
type trialSys interface {
	arm(at time.Time) (stop func(), ok bool) // bangunkan PC ini pada waktu at
	sleep() error                            // kembali sesudah PC bangun lagi
	off(fast bool) error                     // Shut down seperti dari Start; fast = lewat Fast Startup
	events(since int64) []wakeEvent
}

type wakeTester struct {
	sys   trialSys
	path  string                             // wake.json
	self  func() (wakeApp, string, []string) // jalan ke hub, ID PC ini, dan alamat kartunya yang diumumkan
	now   func() time.Time
	unit  time.Duration // satu detik; tes memendekkannya
	again func()        // daftarkan PC ini lagi ke hub; boleh nil

	mu          sync.Mutex
	notes       wakeNotes
	slept, woke int64
	joined      time.Time
	bell        chan struct{} // PC ini bangun selama uji Sleep
}

func newWakeTester(sys trialSys, path string, self func() (wakeApp, string, []string)) *wakeTester {
	t := &wakeTester{sys: sys, path: path, self: self, now: time.Now, unit: time.Second, bell: make(chan struct{}, 1)}
	b, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(b, &t.notes)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Printf("uji bangun: %s tidak terbaca: %v", path, err)
		t.notes = wakeNotes{}
	}
	return t
}

// saveLocked menyimpan catatannya; dipanggil dengan t.mu terkunci.
func (t *wakeTester) saveLocked() error {
	b, _ := json.Marshal(t.notes)
	return writeFileAtomic(t.path, b)
}

// view = catatannya untuk halaman. set = wakeOld.At sekarang: hasil dan pertanyaan dengan setelan lain tidak berlaku lagi.
func (t *wakeTester) view(set int64) wakeNotes {
	t.mu.Lock()
	defer t.mu.Unlock()
	n := t.notes
	if n.Sleep != nil && n.Sleep.Set != set {
		n.Sleep = nil
	}
	if n.Off != nil && n.Off.Set != set {
		n.Off = nil
	}
	if n.Last != nil && n.Last.Why == whyAsk && n.Last.Set != set {
		n.Last = nil
	}
	return n
}

func (t *wakeTester) seen() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.notes.Last != nil && t.notes.Last.Why != whyAsk { // pertanyaan tinggal sampai dijawab
		t.notes.Last = nil
		t.saveLocked()
	}
}

// answer: jawaban atas whyAsk. self = PC ini mati lalu menyala sendiri. Hasilnya bertanggal uji itu, bukan jawabannya. set =
// wakeOld.At sekarang: pertanyaan tentang setelan yang sudah diganti tidak bisa dijawab lagi.
func (t *wakeTester) answer(self bool, set int64) (int, any) {
	t.mu.Lock()
	defer t.mu.Unlock()
	l := t.notes.Last
	if l == nil || l.Why != whyAsk {
		return 409, map[string]string{"error": "Hasil uji itu sudah dijawab"}
	}
	if l.Set != set {
		return 409, map[string]string{"error": "Setelan kartu jaringan sudah berubah sejak uji itu. Uji lagi."}
	}
	n := *l
	if n.wakeVerdict = (wakeVerdict{"ok", ""}); !self {
		n.wakeVerdict = wakeVerdict{"fail", "pressed"}
	}
	t.notes.Last, t.notes.Off = &n, &wakeResult{OK: self, At: l.At, Card: l.Card, Set: l.Set}
	if err := t.saveLocked(); err != nil {
		log.Printf("uji bangun: jawabannya tidak tersimpan: %v", err)
	}
	return 200, map[string]bool{"ok": true}
}

// start mengirim perintah bangun berjeda untuk PC ini, lalu menidurkan atau mematikannya. PC ini hanya ditidurkan bila sebuah
// penjaga di jaringan ini memastikan sudah menerima perintahnya. promised = pengguna menyetujuinya dengan janji bahwa Windows
// membangunkan PC ini bila ujinya gagal: bila itu tidak bisa dipasang, ia ditanya lagi (Why "timer").
func (t *wakeTester) start(kind string, c wakeCard, f wakeFacts, promised bool) (int, any) {
	fail := func(code int, msg string) (int, any) { return code, map[string]string{"error": msg} }
	if kind != "sleep" && kind != "off" {
		return fail(400, "aksi tidak dikenal")
	}
	if !c.Up { // sinyalnya akan sampai lewat kartu lain, dan hasilnya tercatat atas nama kartu ini
		return 409, wakeGuard{Why: "down", Relays: []string{}}
	}
	g := t.guard(kind)
	if g.Why != "" {
		return 409, g
	}
	tr := wakeTrial{Kind: kind, Card: c.Name, Dev: c.Dev, Sent: t.now().Unix(), Delay: int64(wakeDelay(kind)), Set: f.changed}
	for _, x := range f.Cards {
		if x.ID != c.ID {
			tr.Also = append(tr.Also, wakeName{x.Name, x.Dev})
		}
	}
	stop := func() {}
	if kind == "sleep" { // sebelum perintahnya dikirim: tanpa ini, yang sudah dikirim tidak bisa ditarik lagi
		if at := time.Unix(tr.Sent+wakeTimerAfter, 0); f.Timer {
			if s, on := t.sys.arm(at); on {
				stop, tr.Timer = s, at.Unix()
			}
		}
		if promised && tr.Timer == 0 {
			return 409, map[string]string{"why": "timer"}
		}
	}
	t.mu.Lock()
	if t.notes.Trial != nil {
		t.mu.Unlock()
		stop()
		return fail(409, "Uji sebelumnya belum selesai")
	}
	t.notes.Trial, t.notes.Last, t.slept, t.woke = &tr, nil, 0, 0
	err := t.saveLocked()
	t.mu.Unlock()
	drop := func(code int, msg string) (int, any) {
		stop()
		t.mu.Lock()
		t.notes.Trial = nil
		t.saveLocked()
		t.mu.Unlock()
		return fail(code, msg)
	}
	if err != nil {
		return drop(500, "Hasil uji tidak bisa disimpan di PC ini, jadi ujinya tidak dimulai: "+err.Error())
	}
	app, id, _ := t.self()
	code, out := app.serve(wakeIn{ID: id, Macs: g.macs, Delay: int(tr.Delay)})
	rep, ok := out.(wakeRep)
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
	log.Printf("uji bangun (%s): sinyalnya dikirim penjaga %d detik lagi, Windows membangunkan sendiri: %s", kind, tr.Delay, yaTidak(tr.Timer > 0))
	go func() {
		defer guard("uji bangun")
		time.Sleep(3 * t.unit / 2) // halamannya sempat menerima jawaban
		if kind == "sleep" {
			v, card := t.runSleep(tr)
			t.finish(tr, v, card)
			stop()
			return
		}
		err := t.sys.off(f.Fast == "on")
		if err == nil {
			time.Sleep(150 * t.unit) // biasanya tidak pernah lewat dari sini
		} else {
			log.Printf("uji bangun: Shut down ditolak: %v", err)
		}
		t.finish(tr, wakeVerdict{"", "stayed"}, "")
	}()
	return 200, map[string]any{"ok": true, "timer": tr.Timer > 0}
}

func (t *wakeTester) runSleep(tr wakeTrial) (v wakeVerdict, card string) {
	select { // sisa uji sebelumnya
	case <-t.bell:
	default:
	}
	if err := t.sys.sleep(); err != nil {
		log.Printf("uji bangun: Sleep ditolak: %v", err)
		return wakeVerdict{"", "stayed"}, ""
	}
	// Kabar bangunnya bisa menyusul sesudah Sleep kembali. Dihitung per detik, bukan satu batas waktu: jamnya ikut maju selama
	// PC tidur, jadi batas itu bisa lewat tepat sebelum kabarnya datang.
	var slept, woke int64
	for i := 0; i < 600 && woke == 0 && (slept > 0 || i < 30); i++ {
		if i > 0 {
			select {
			case <-t.bell:
			case <-time.After(t.unit):
			}
		}
		t.mu.Lock()
		slept, woke = t.slept, t.woke
		t.mu.Unlock()
	}
	src := ""
	for i, found := 0, false; i < 3 && !found && woke > 0; i++ { // Windows mencatat sebabnya beberapa detik sesudah bangun
		time.Sleep(5 * t.unit)
		src, card, found = wakeSource(t.sys.events(tr.Sent), slept, woke+120, tr.cards())
	}
	log.Printf("uji bangun: tidur %d detik dan bangun %d detik sesudah perintahnya, sebab %q", slept-tr.Sent, woke-tr.Sent, src)
	return judgeSleep(tr, slept, woke, src), card
}

// event = kabar daya Windows (PBT_*). Aman untuk t nil.
func (t *wakeTester) event(typ uint32) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now().Unix()
	switch {
	case t.notes.Trial == nil || t.notes.Trial.Kind != "sleep":
	case typ == pbtSuspend && t.slept == 0:
		t.slept = now
	case typ != pbtSuspend && t.slept != 0 && t.woke == 0:
		t.woke = now
		select {
		case t.bell <- struct{}{}:
		default:
		}
	}
}

// finish mencatat hasilnya. Yang tidak membuktikan apa-apa tidak menghapus hasil sebelumnya. card = kartu yang membangunkan PC ini
// menurut Windows; "" = tidak disebut, dan hasilnya atas nama kartu yang diuji.
func (t *wakeTester) finish(tr wakeTrial, v wakeVerdict, card string) {
	via := ""
	if card != "" && card != tr.Card {
		tr.Card, via = card, card
	}
	at := t.now().Unix()
	log.Printf("uji bangun (%s): hasil %q %s", tr.Kind, v.State, v.Why)
	t.mu.Lock()
	defer t.mu.Unlock()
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

// resume menilai uji yang masih tercatat saat aplikasi dimulai: PC-nya baru menyala lagi, atau aplikasinya tertutup di tengah
// uji.
func (t *wakeTester) resume() {
	t.mu.Lock()
	tr := t.notes.Trial
	t.mu.Unlock()
	if tr != nil {
		v, card := judgeStart(*tr, t.sys.events(tr.Sent))
		t.finish(*tr, v, card)
	}
}

package power

// Menjaga PC (dan layarnya) tetap menyala selama diremote. Hitungannya di sini, tanpa Win32, supaya bisa dites di Linux;
// pemanggilan SetThreadExecutionState ada di power_windows.go.
//
//	sesi layar        -> PC tetap menyala; layarnya juga (layar yang mati membuat gambar berhenti), selama sesinya dipakai
//	sesi lihat saja   -> PC tetap menyala, layar boleh mati
//	sesi terminal     -> PC tetap menyala, layar boleh mati
//	"Jaga PC tetap menyala" di Pengaturan -> PC tetap menyala selama FarGrip jalan, layar boleh mati
//	PC yang bangun tanpa ada orang     -> PC tetap menyala sampai sesi pertama dimulai, paling lama aloneMax
//	perintah Sleep di Modern Standby   -> "Jaga PC tetap menyala" tidak berlaku sampai PC-nya dipakai lagi (rest)
//
// "Dipakai" = dalam awayAfter terakhir ada input dari pengontrol yang boleh mengendalikan, atau orang di depan PC ini
// memakai keyboard / mouse-nya. Tanpa batas ini, PC dengan sesi yang ditinggal terbuka tidak pernah mengunci diri:
// kunci otomatis Windows menunggu layar mati atau PC diam, dan siapa pun yang lewat bisa memakai desktopnya.
// Batas ini bisa dimatikan di Pengaturan › Umum (SetHold).
//
// Membuka sesi dihitung sebagai pemakaian hanya bila pasti bukan sambung ulang otomatis (countsLocked): jendela sesi
// menyambung ulang sendiri tanpa ada orang di sana, dan hub bisa memicunya kapan saja.

import (
	"cmp"
	"log"
	"sync"
	"time"

	"fargrip/internal/common"
)

// bit SetThreadExecutionState
const (
	EsSystemRequired  uint32 = 0x00000001
	EsDisplayRequired uint32 = 0x00000002
	EsContinuous      uint32 = 0x80000000
)

// awakePulseEvery: selama ada sesi, penghitung idle Windows diulang dari nol sesering ini (batas idle terpendek yang
// bisa dipilih di Windows adalah 1 menit).
const awakePulseEvery = 30 * time.Second

// awayAfter: selama ini tidak dipakai, sesi dianggap ditinggal dan layarnya tidak lagi dijaga menyala.
const awayAfter = 15 * time.Minute

// reopenWait: sesi yang dibuka secepat ini setelah sesi lain berakhir mungkin sambung ulang otomatis (3 percobaan di
// web/app.js, bisa hampir 4 menit bila tiap tahapnya kehabisan waktu).
const reopenWait = 5 * time.Minute

// reopenEvery: tanpa pemakaian sungguhan, membuka sesi dihitung paling sering sekali selama ini. Hub yang menahan sambung
// ulang lebih lama dari reopenWait jadi tidak bisa membuat layar PC ini menyala terus: di antaranya selalu ada waktu lebih
// lama dari batas layar mati terpanjang yang bisa dipilih di Windows (5 jam), jadi PC-nya sempat mengunci diri.
const reopenEvery = 6 * time.Hour

// aloneMax: selama ini PC yang bangun tanpa ada orang (mis. dibangunkan lewat jaringan) dijaga menyala menunggu sesinya.
// Tanpa itu Windows menidurkannya lagi sesudah sekitar 2 menit.
const aloneMax = 5 * time.Minute

// wakeSlack = selisih yang wajar antara jam Go dan catatan waktu input Windows.
const wakeSlack = time.Second

// awakeKind = jenis sesi menurut apa yang boleh dimintanya.
type awakeKind int

const (
	AwakeTerm awakeKind = iota // terminal
	AwakeView                  // layar, lihat saja: tidak pernah menahan layar, dan kirimannya bukan pemakaian
	AwakeFull                  // layar, boleh mengendalikan
)

type awakeSess struct {
	kind  awakeKind
	Away  func(bool) // sesi mulai dianggap ditinggal (true) / dipakai lagi (false); boleh nil
	ready bool       // kabar sudah bisa sampai ke pengontrolnya
	told  bool       // kabar terakhir yang dikirim ke pengontrolnya
}

// execState = permintaan daya yang berlaku terus sampai diganti.
func execState(setting bool, sessions, screens int) uint32 {
	f := EsContinuous | execPulse(sessions, screens)
	if setting {
		f |= EsSystemRequired
	}
	return f
}

// execPulse = penghitung idle yang diulang dari nol; 0 = tidak ada sesi, tidak perlu apa-apa.
func execPulse(sessions, screens int) uint32 {
	var f uint32
	if sessions > 0 {
		f |= EsSystemRequired
	}
	if screens > 0 {
		f |= EsDisplayRequired
	}
	return f
}

// awakeState mencatat siapa saja yang meminta PC ini tetap menyala. Sesi dicatat menurut SID, bukan dihitung naik-turun:
// menutup dua kali atau mencatat ulang tidak bisa membuat hitungannya meleset (PC terjaga selamanya, atau tertidur
// padahal masih ada sesi).
type awakeState struct {
	Mu      sync.Mutex
	setting bool                 // "Jaga PC tetap menyala"
	Hold    bool                 // layar tetap dijaga walau sesinya ditinggal
	Live    map[string]awakeSess // SID sesi yang berjalan
	used    time.Time            // terakhir dipakai
	opened  time.Time            // terakhir kali membuka sesi dihitung sebagai pemakaian
	ended   time.Time            // sesi yang boleh mengendalikan terakhir kali berakhir
	away    bool                 // sesinya sedang ditinggal
	back    bool                 // pengontrol kembali: bangunkan layarnya
	woke    [2]time.Time         // rentang waktu layar terakhir dibangunkan (waking)
	Due     bool                 // PC baru bangun: permintaannya harus dipasang ulang walau tidak berubah
	alone   time.Time            // sejak kapan PC ini bangun tanpa ada orang dan tanpa sesi; nol = tidak
	rested  time.Time            // sejak kapan pengaturannya dilepas karena PC disuruh tidur (rest); nol = berlaku
	quiet   chan struct{}        // ditutup begitu Windows menerima pelepasan itu; nil = tidak ada yang menunggu
	kick    chan struct{}
	applied uint32 // permintaan yang diterima Windows; ini dan tiga di bawahnya hanya disentuh goroutine run
	refused bool   // permintaan terakhir ditolak Windows: dicoba lagi di pemeriksaan berikutnya
	owed    bool   // yang ditolak itu pemasangan ulang sesudah PC bangun (due)
	deaf    bool   // pengulangan penghitung idle terakhir ditolak

	// diisi sebelum dipakai
	now  func() time.Time
	idle func() time.Duration // lama PC ini tidak disentuh; nil atau hasil negatif = tidak diketahui
	wake func()               // membangunkan layar; nil = tidak ada
}

func newAwakeState() *awakeState {
	return &awakeState{Live: map[string]awakeSess{}, kick: make(chan struct{}, 1), applied: EsContinuous, now: time.Now}
}

func (a *awakeState) change(f func()) {
	a.Mu.Lock()
	f()
	a.Mu.Unlock()
	select {
	case a.kick <- struct{}{}:
	default: // run belum membaca kabar sebelumnya; ia akan membaca keadaan terbaru
	}
}

func (a *awakeState) Set(on bool) {
	a.change(func() {
		if a.setting != on { // juga dipanggil dengan nilai yang sama saat pengaturan lain berubah
			a.rested = time.Time{}
		}
		a.setting = on
	})
}

func (a *awakeState) SetHold(on bool) { a.change(func() { a.Hold = on }) }

// Rest: PC ini disuruh tidur dengan mematikan layarnya. Permintaan dari pengaturan dilepas sampai PC-nya dipakai lagi: sesi baru,
// orang di depannya, atau kabar bangun. Menunggu paling lama limit sampai Windows menerimanya, karena yang memintanya goroutine
// lain; false = belum.
func (a *awakeState) Rest(limit time.Duration) bool {
	done := make(chan struct{})
	a.change(func() { a.rested, a.quiet = a.now(), done })
	select {
	case <-done:
		return true
	case <-time.After(limit):
		return false
	}
}

// SetAlone: PC ini baru bangun dan belum ada orang di depannya (true), atau ada orang / PC ini tidur lagi (false).
func (a *awakeState) SetAlone(on bool) {
	a.change(func() {
		a.alone = time.Time{}
		if on && len(a.Live) == 0 {
			a.alone = a.now()
			time.AfterFunc(aloneMax, func() { a.change(func() {}) }) // berakhir tepat waktu, tidak menunggu tick berikutnya
		}
	})
}

func (a *awakeState) Close(sid string) {
	a.change(func() {
		if a.Live[sid].kind == AwakeFull {
			a.ended = a.now()
		}
		delete(a.Live, sid)
	})
}

// Open mencatat sesi baru.
func (a *awakeState) Open(sid string, kind awakeKind, away func(bool)) {
	a.change(func() {
		if now := a.now(); kind == AwakeFull && a.countsLocked(now) {
			a.used, a.opened = now, now
		}
		a.Live[sid] = awakeSess{kind: kind, Away: away}
		a.alone, a.rested = time.Time{}, time.Time{} // mulai sekarang sesinya yang menjaga
	})
}

// countsLocked: sesi pengendali yang dibuka sekarang dihitung sebagai pemakaian. Tidak, bila sesi pengendali lain masih
// tercatat (bisa sesi yang sama, yang putusnya belum ketahuan) atau baru saja berakhir.
func (a *awakeState) countsLocked(now time.Time) bool {
	for _, s := range a.Live {
		if s.kind == AwakeFull {
			return false
		}
	}
	return now.Sub(a.ended) >= reopenWait && (a.used.After(a.opened) || now.Sub(a.opened) >= reopenEvery)
}

// Ready: kabar sudah bisa sampai ke pengontrol sesi ini. Sesi yang dibuka selagi PC-nya ditinggal dikabari sekarang.
func (a *awakeState) Ready(sid string) {
	a.change(func() {
		if s, ok := a.Live[sid]; ok {
			s.ready = true
			a.Live[sid] = s
		}
	})
}

// Wakes: sesi layar yang baru dimulai boleh membangunkan layar. Tidak bila PC-nya sedang ditinggal: gerakan mouse
// buatannya mengulang penghitung idle Windows, jadi sambung ulang berkali-kali akan menunda kuncinya terus. Input pertama
// pengontrolnya yang membangunkan.
func (a *awakeState) Wakes(sid string) bool {
	a.Mu.Lock()
	defer a.Mu.Unlock()
	_, _, away := a.wantLocked()
	s, ok := a.Live[sid]
	return ok && (s.kind != AwakeFull || !away)
}

// Input: pengontrol sesi ini memakai mouse / keyboard-nya. Dipanggil untuk tiap gerakan mouse, jadi run hanya dikabari
// bila sesinya sedang dianggap ditinggal.
func (a *awakeState) Input(sid string) {
	a.Mu.Lock()
	full, away := a.Live[sid].kind == AwakeFull, a.away
	if full {
		a.used = a.now()
	}
	a.Mu.Unlock()
	if full && away {
		a.change(func() { a.back = true })
	}
}

// waking menjalankan f, yang membangunkan layar dengan gerakan mouse buatan, dan mencatat kapan: Windows menghitungnya
// sebagai mouse PC ini, padahal tidak ada orang di sana (sesi lihat saja juga membangunkan layar saat dimulai).
func (a *awakeState) waking(f func()) {
	from := a.now()
	mark := func() {
		a.Mu.Lock()
		a.woke = [2]time.Time{from.Add(-wakeSlack), a.now().Add(wakeSlack)}
		a.Mu.Unlock()
	}
	mark()
	f()
	mark()
}

// local mencatat kapan orang di depan PC ini terakhir memakai keyboard / mouse-nya. Yang tidak diketahui bukan pemakaian.
func (a *awakeState) local() {
	if a.idle == nil {
		return
	}
	idle := a.idle()
	if idle < 0 {
		return
	}
	at := a.now().Add(-idle)
	a.Mu.Lock()
	defer a.Mu.Unlock()
	ours := !at.Before(a.woke[0]) && !at.After(a.woke[1])
	if !ours && at.After(a.used) {
		a.used = at
	}
	if !ours && !a.rested.IsZero() && at.After(a.rested.Add(wakeSlack)) {
		a.rested = time.Time{}
	}
}

// Renew: PC baru bangun. Tidur yang diminta orang bisa menghapus permintaan daya di Windows, jadi permintaannya dipasang
// ulang walau tidak berubah.
func (a *awakeState) Renew() { a.change(func() { a.Due, a.rested = true, time.Time{} }) }

// Want = permintaan yang berlaku sekarang, dan penghitung idle yang perlu diulang.
func (a *awakeState) Want() (state, pulse uint32) {
	a.Mu.Lock()
	defer a.Mu.Unlock()
	state, pulse, _ = a.wantLocked()
	return state, pulse
}

// wantLocked: away = ada sesi yang boleh mengendalikan, tapi sudah awayAfter tidak dipakai.
func (a *awakeState) wantLocked() (state, pulse uint32, away bool) {
	screens := 0
	for _, s := range a.Live {
		if s.kind == AwakeFull {
			screens++
		}
	}
	if screens > 0 && !a.Hold && a.now().Sub(a.used) >= awayAfter {
		screens, away = 0, true
	}
	alone := !a.alone.IsZero() && a.now().Sub(a.alone) < aloneMax
	return execState(a.setting && a.rested.IsZero() || alone, len(a.Live), screens), execPulse(len(a.Live), screens), away
}

// refresh menerapkan permintaan yang berlaku sekarang, dan mengabari tiap pengontrol sekali saat sesinya mulai dianggap
// ditinggal dan sekali saat dipakai lagi.
func (a *awakeState) refresh(apply func(flags uint32) error) {
	a.local()
	a.Mu.Lock()
	due, back, quiet := a.Due, a.back, a.quiet
	a.Due, a.back, a.quiet = false, false, nil
	state, _, away := a.wantLocked()
	var tell []func(bool)
	a.away = away
	for sid, s := range a.Live {
		if s.kind == AwakeFull && s.Away != nil && s.ready && s.told != away {
			s.told = away
			a.Live[sid] = s
			tell = append(tell, s.Away)
		}
	}
	a.Mu.Unlock()
	a.request(state, due, apply)
	if quiet != nil {
		if !a.refused && state&EsSystemRequired == 0 {
			close(quiet)
		} else { // mis. sesinya belum selesai ditutup
			a.Mu.Lock()
			a.quiet = cmp.Or(a.quiet, quiet)
			a.Mu.Unlock()
		}
	}
	if back && !away && a.wake != nil {
		a.wake()
	}
	for _, f := range tell {
		f(away)
	}
}

// request menerapkan permintaan state bila berubah, bila PC baru bangun (due), atau bila yang terakhir ditolak Windows. Yang ditolak
// ditulis di log sekali, bukan tiap percobaan.
func (a *awakeState) request(state uint32, due bool, apply func(flags uint32) error) {
	due = due || a.owed
	if state == a.applied && !due && !a.refused {
		return
	}
	var err error
	if due { // dilepas dulu, supaya Windows melihatnya sebagai permintaan baru
		err = apply(EsContinuous)
	}
	if e := apply(state); e != nil {
		err = e
	}
	if err != nil {
		if !a.refused {
			log.Printf("daya: permintaan %#x ditolak Windows, dicoba lagi tiap %v: %v", state, awakePulseEvery, err)
		}
		a.refused, a.owed = true, due
		return
	}
	a.applied, a.refused, a.owed = state, false, false
	log.Printf("daya: PC dijaga menyala: %s, layar dijaga menyala: %s", common.YaTidak(state&EsSystemRequired != 0), common.YaTidak(state&EsDisplayRequired != 0))
}

// pulse mengulang penghitung idle selama ada sesi.
func (a *awakeState) pulse(apply func(flags uint32) error) {
	if _, f := a.Want(); f != 0 {
		err := apply(f)
		if err != nil && !a.deaf {
			log.Printf("daya: penghitung idle Windows tidak bisa diulang: %v", err)
		}
		a.deaf = err != nil
	}
}

// run menerapkan permintaan setiap berubah, dan setiap tick memeriksa apakah sesinya ditinggal lalu mengulang penghitung
// idle, sampai tick ditutup. Semua panggilan apply, wake, dan kabar ke sesi datang dari goroutine ini.
func (a *awakeState) run(tick <-chan time.Time, apply func(flags uint32) error) {
	for {
		select {
		case <-a.kick:
			a.refresh(apply)
		case _, ok := <-tick:
			if !ok {
				return
			}
			a.refresh(apply)
			a.pulse(apply)
		}
	}
}

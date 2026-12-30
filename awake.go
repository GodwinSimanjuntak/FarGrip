package main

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
// Batas ini bisa dimatikan di Pengaturan › Umum (setHold).
//
// Membuka sesi dihitung sebagai pemakaian hanya bila pasti bukan sambung ulang otomatis (countsLocked): jendela sesi
// menyambung ulang sendiri tanpa ada orang di sana, dan hub bisa memicunya kapan saja.

import (
	"bytes"
	"cmp"
	"log"
	"sync"
	"time"
)

// bit SetThreadExecutionState
const (
	esSystemRequired  uint32 = 0x00000001
	esDisplayRequired uint32 = 0x00000002
	esContinuous      uint32 = 0x80000000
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
	awakeTerm awakeKind = iota // terminal
	awakeView                  // layar, lihat saja: tidak pernah menahan layar, dan kirimannya bukan pemakaian
	awakeFull                  // layar, boleh mengendalikan
)

type awakeSess struct {
	kind  awakeKind
	away  func(bool) // sesi mulai dianggap ditinggal (true) / dipakai lagi (false); boleh nil
	ready bool       // kabar sudah bisa sampai ke pengontrolnya
	told  bool       // kabar terakhir yang dikirim ke pengontrolnya
}

// execState = permintaan daya yang berlaku terus sampai diganti.
func execState(setting bool, sessions, screens int) uint32 {
	f := esContinuous | execPulse(sessions, screens)
	if setting {
		f |= esSystemRequired
	}
	return f
}

// execPulse = penghitung idle yang diulang dari nol; 0 = tidak ada sesi, tidak perlu apa-apa.
func execPulse(sessions, screens int) uint32 {
	var f uint32
	if sessions > 0 {
		f |= esSystemRequired
	}
	if screens > 0 {
		f |= esDisplayRequired
	}
	return f
}

// awakeState mencatat siapa saja yang meminta PC ini tetap menyala. Sesi dicatat menurut SID, bukan dihitung naik-turun:
// menutup dua kali atau mencatat ulang tidak bisa membuat hitungannya meleset (PC terjaga selamanya, atau tertidur
// padahal masih ada sesi).
type awakeState struct {
	mu      sync.Mutex
	setting bool                 // "Jaga PC tetap menyala"
	hold    bool                 // layar tetap dijaga walau sesinya ditinggal
	live    map[string]awakeSess // SID sesi yang berjalan
	used    time.Time            // terakhir dipakai
	opened  time.Time            // terakhir kali membuka sesi dihitung sebagai pemakaian
	ended   time.Time            // sesi yang boleh mengendalikan terakhir kali berakhir
	away    bool                 // sesinya sedang ditinggal
	back    bool                 // pengontrol kembali: bangunkan layarnya
	woke    [2]time.Time         // rentang waktu layar terakhir dibangunkan (waking)
	due     bool                 // PC baru bangun: permintaannya harus dipasang ulang walau tidak berubah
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
	return &awakeState{live: map[string]awakeSess{}, kick: make(chan struct{}, 1), applied: esContinuous, now: time.Now}
}

func (a *awakeState) change(f func()) {
	a.mu.Lock()
	f()
	a.mu.Unlock()
	select {
	case a.kick <- struct{}{}:
	default: // run belum membaca kabar sebelumnya; ia akan membaca keadaan terbaru
	}
}

func (a *awakeState) set(on bool) {
	a.change(func() {
		if a.setting != on { // juga dipanggil dengan nilai yang sama saat pengaturan lain berubah
			a.rested = time.Time{}
		}
		a.setting = on
	})
}

func (a *awakeState) setHold(on bool) { a.change(func() { a.hold = on }) }

// rest: PC ini disuruh tidur dengan mematikan layarnya. Permintaan dari pengaturan dilepas sampai PC-nya dipakai lagi: sesi baru,
// orang di depannya, atau kabar bangun. Menunggu paling lama limit sampai Windows menerimanya, karena yang memintanya goroutine
// lain; false = belum.
func (a *awakeState) rest(limit time.Duration) bool {
	done := make(chan struct{})
	a.change(func() { a.rested, a.quiet = a.now(), done })
	select {
	case <-done:
		return true
	case <-time.After(limit):
		return false
	}
}

// setAlone: PC ini baru bangun dan belum ada orang di depannya (true), atau ada orang / PC ini tidur lagi (false).
func (a *awakeState) setAlone(on bool) {
	a.change(func() {
		a.alone = time.Time{}
		if on && len(a.live) == 0 {
			a.alone = a.now()
			time.AfterFunc(aloneMax, func() { a.change(func() {}) }) // berakhir tepat waktu, tidak menunggu tick berikutnya
		}
	})
}

func (a *awakeState) close(sid string) {
	a.change(func() {
		if a.live[sid].kind == awakeFull {
			a.ended = a.now()
		}
		delete(a.live, sid)
	})
}

// open mencatat sesi baru.
func (a *awakeState) open(sid string, kind awakeKind, away func(bool)) {
	a.change(func() {
		if now := a.now(); kind == awakeFull && a.countsLocked(now) {
			a.used, a.opened = now, now
		}
		a.live[sid] = awakeSess{kind: kind, away: away}
		a.alone, a.rested = time.Time{}, time.Time{} // mulai sekarang sesinya yang menjaga
	})
}

// countsLocked: sesi pengendali yang dibuka sekarang dihitung sebagai pemakaian. Tidak, bila sesi pengendali lain masih
// tercatat (bisa sesi yang sama, yang putusnya belum ketahuan) atau baru saja berakhir.
func (a *awakeState) countsLocked(now time.Time) bool {
	for _, s := range a.live {
		if s.kind == awakeFull {
			return false
		}
	}
	return now.Sub(a.ended) >= reopenWait && (a.used.After(a.opened) || now.Sub(a.opened) >= reopenEvery)
}

// ready: kabar sudah bisa sampai ke pengontrol sesi ini. Sesi yang dibuka selagi PC-nya ditinggal dikabari sekarang.
func (a *awakeState) ready(sid string) {
	a.change(func() {
		if s, ok := a.live[sid]; ok {
			s.ready = true
			a.live[sid] = s
		}
	})
}

// wakes: sesi layar yang baru dimulai boleh membangunkan layar. Tidak bila PC-nya sedang ditinggal: gerakan mouse
// buatannya mengulang penghitung idle Windows, jadi sambung ulang berkali-kali akan menunda kuncinya terus. Input pertama
// pengontrolnya yang membangunkan.
func (a *awakeState) wakes(sid string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	_, _, away := a.wantLocked()
	s, ok := a.live[sid]
	return ok && (s.kind != awakeFull || !away)
}

// input: pengontrol sesi ini memakai mouse / keyboard-nya. Dipanggil untuk tiap gerakan mouse, jadi run hanya dikabari
// bila sesinya sedang dianggap ditinggal.
func (a *awakeState) input(sid string) {
	a.mu.Lock()
	full, away := a.live[sid].kind == awakeFull, a.away
	if full {
		a.used = a.now()
	}
	a.mu.Unlock()
	if full && away {
		a.change(func() { a.back = true })
	}
}

// waking menjalankan f, yang membangunkan layar dengan gerakan mouse buatan, dan mencatat kapan: Windows menghitungnya
// sebagai mouse PC ini, padahal tidak ada orang di sana (sesi lihat saja juga membangunkan layar saat dimulai).
func (a *awakeState) waking(f func()) {
	from := a.now()
	mark := func() {
		a.mu.Lock()
		a.woke = [2]time.Time{from.Add(-wakeSlack), a.now().Add(wakeSlack)}
		a.mu.Unlock()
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
	a.mu.Lock()
	defer a.mu.Unlock()
	ours := !at.Before(a.woke[0]) && !at.After(a.woke[1])
	if !ours && at.After(a.used) {
		a.used = at
	}
	if !ours && !a.rested.IsZero() && at.After(a.rested.Add(wakeSlack)) {
		a.rested = time.Time{}
	}
}

// renew: PC baru bangun. Tidur yang diminta orang bisa menghapus permintaan daya di Windows, jadi permintaannya dipasang
// ulang walau tidak berubah.
func (a *awakeState) renew() { a.change(func() { a.due, a.rested = true, time.Time{} }) }

// want = permintaan yang berlaku sekarang, dan penghitung idle yang perlu diulang.
func (a *awakeState) want() (state, pulse uint32) {
	a.mu.Lock()
	defer a.mu.Unlock()
	state, pulse, _ = a.wantLocked()
	return state, pulse
}

// wantLocked: away = ada sesi yang boleh mengendalikan, tapi sudah awayAfter tidak dipakai.
func (a *awakeState) wantLocked() (state, pulse uint32, away bool) {
	screens := 0
	for _, s := range a.live {
		if s.kind == awakeFull {
			screens++
		}
	}
	if screens > 0 && !a.hold && a.now().Sub(a.used) >= awayAfter {
		screens, away = 0, true
	}
	alone := !a.alone.IsZero() && a.now().Sub(a.alone) < aloneMax
	return execState(a.setting && a.rested.IsZero() || alone, len(a.live), screens), execPulse(len(a.live), screens), away
}

// refresh menerapkan permintaan yang berlaku sekarang, dan mengabari tiap pengontrol sekali saat sesinya mulai dianggap
// ditinggal dan sekali saat dipakai lagi.
func (a *awakeState) refresh(apply func(flags uint32) error) {
	a.local()
	a.mu.Lock()
	due, back, quiet := a.due, a.back, a.quiet
	a.due, a.back, a.quiet = false, false, nil
	state, _, away := a.wantLocked()
	var tell []func(bool)
	a.away = away
	for sid, s := range a.live {
		if s.kind == awakeFull && s.away != nil && s.ready && s.told != away {
			s.told = away
			a.live[sid] = s
			tell = append(tell, s.away)
		}
	}
	a.mu.Unlock()
	a.request(state, due, apply)
	if quiet != nil {
		if !a.refused && state&esSystemRequired == 0 {
			close(quiet)
		} else { // mis. sesinya belum selesai ditutup
			a.mu.Lock()
			a.quiet = cmp.Or(a.quiet, quiet)
			a.mu.Unlock()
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
		err = apply(esContinuous)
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
	log.Printf("daya: PC dijaga menyala: %s, layar dijaga menyala: %s", yaTidak(state&esSystemRequired != 0), yaTidak(state&esDisplayRequired != 0))
}

// pulse mengulang penghitung idle selama ada sesi.
func (a *awakeState) pulse(apply func(flags uint32) error) {
	if _, f := a.want(); f != 0 {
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

func yaTidak(b bool) string {
	if b {
		return "ya"
	}
	return "tidak"
}

// inputUse memilah pesan kanal input satu sesi: mana yang berarti orang sedang memakainya.
type inputUse struct {
	x, y  float64
	known bool
	held  []byte // pesan posisi yang belum disuntikkan, karena belum dihitung sebagai pemakaian
}

// take memilah pesan data (terurai: m): apakah berarti pemakaian, dan pesan mana yang disuntikkan sekarang. Posisi yang
// bukan pemakaian ditahan, karena Windows mencatat setiap suntikan sebagai input di PC itu (local). Posisinya menyusul
// tepat sebelum klik, roda, atau tombol berikutnya, jadi klik tetap jatuh di titik yang benar.
func (u *inputUse) take(m inputMsg, data []byte) (now [][]byte, used bool) {
	used = u.used(m)
	if m.Op == "m" && !used {
		u.held = bytes.Clone(data)
		return nil, false
	}
	if used {
		if m.Op != "m" && u.held != nil {
			now = append(now, u.held)
		}
		u.held = nil
	}
	return append(now, data), used
}

// used: gerakan ke titik yang sama bukan gerakan, dan isi clipboard ("c") bukan mouse atau keyboard. Posisi pertama baru
// patokan: setelah sambung ulang otomatis belum diketahui apakah kursornya bergerak atau posisinya hanya diulang.
func (u *inputUse) used(m inputMsg) bool {
	switch m.Op {
	case "m":
		moved := u.known && (u.x != m.N[0] || u.y != m.N[1])
		u.x, u.y, u.known = m.N[0], m.N[1], true
		return moved
	case "r", "b", "w", "k", "t":
		return true
	}
	return false
}

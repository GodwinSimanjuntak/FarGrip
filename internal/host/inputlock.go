package host

// Keyboard dan mouse fisik PC ini diblokir selama ada sesi yang memintanya (Pusat Kontrol › Keamanan), atau selama layar privasi
// membutuhkannya (privacy.HoldAll). Siapa yang memintanya dan kapan lepas diputuskan di sini, tanpa Win32, supaya bisa dites di Linux; cara
// menahannya ada di inputlock_windows.go.

import (
	"errors"
	"log"
	"sync"
	"time"

	"fargrip/internal/access"
	"fargrip/internal/proto"
)

// Sebab berakhirnya tanpa diminta pengontrolnya.
const (
	lockByPerson = "orang"   // Ctrl+Alt+Del, atau pintasan darurat bila ditahan dengan hook
	lockLost     = "layanan" // layanan FarGrip yang menahannya berhenti
	lockSetting  = "setelan" // dimatikan di Pengaturan PC ini
	lockCut      = "putus"   // sambungan pengontrolnya putus terlalu lama, lalu kembali
)

// Kalimat untuk pengontrol, tampil apa adanya di sana.
var (
	lockEnded = map[string]string{
		lockByPerson: "Orang di depan PC itu melepas blokir keyboard dan mouse-nya",
		lockLost:     "Keyboard dan mouse PC itu tidak diblokir lagi: layanan FarGrip di sana berhenti",
		lockSetting:  "Keyboard dan mouse PC itu tidak diblokir lagi: dimatikan di Pengaturan FarGrip di sana",
		lockCut:      "Keyboard dan mouse PC itu tidak diblokir lagi: sambungannya sempat putus lebih dari 30 detik",
	}
	errLockSetting = errors.New("Pengaturan FarGrip di PC itu tidak mengizinkan keyboard dan mouse-nya diblokir")
	errLockRecent  = errors.New("Orang di depan PC itu baru saja melepas blokirnya. Coba lagi setelah 5 menit")
	errLockRefused = errors.New("Windows di PC itu menolaknya, atau program lain di sana sedang memblokirnya")
)

// lockRest: sesudah orang di depan PC melepasnya, sesi yang masuk tanpa akun yang sama ditolak selama ini. Yang masuk lewat akunnya sendiri tidak:
// itu PC-nya juga.
const lockRest = 5 * time.Minute

type lockOwner struct {
	sid  string
	mine bool   // masuk lewat akun yang sama dengan PC ini
	gone bool   // sesinya sudah ditutup; pengontrolnya mungkin menyambung ulang
	wait uint64 // 0 = tersambung; selain itu dilepas access.PrivGrace sejak sambungannya putus
}

type InputLock struct {
	// Start mulai menahan. full: juga di jendela Administrator dan game, dan jalan keluarnya Ctrl+Alt+Del. ended dipanggil dari goroutine lain,
	// paling banyak sekali, bila berakhir tanpa stop.
	Start func(ended func(why string)) (stop func(), full bool, err error)
	Tell  func(sids []string, m map[string]any)
	Note  func(on, full bool)          // tulisannya di layar PC ini
	Cover func(held bool, person bool) // kabar untuk layar privasi: sedang ditahan, atau baru dilepas orang di PC ini
	After func(d time.Duration, f func())
	Now   func() time.Time

	dev sync.Mutex // dipegang selama mulai atau berhenti menahan; selalu lebih dulu dari mu

	mu    sync.Mutex
	own   map[string]*lockOwner
	cover bool // layar privasi memintanya
	stop  func()
	full  bool
	gen   uint64
	n     uint64
	shut  time.Time // orang di PC ini melepasnya; nol = belum pernah
}

func newInputLock() *InputLock {
	return &InputLock{own: map[string]*lockOwner{}, After: func(d time.Duration, f func()) { time.AfterFunc(d, f) }, Now: time.Now,
		Tell: func([]string, map[string]any) {}, Note: func(bool, bool) {}, Cover: func(bool, bool) {}}
}

// Set: pengontrol key memintanya atau melepasnya. mine = ia masuk lewat akun yang sama dengan PC ini. Hasilnya jawaban untuknya.
func (l *InputLock) Set(key, sid string, on, mine bool) map[string]any {
	l.mu.Lock()
	if on && !mine && !l.shut.IsZero() && l.Now().Sub(l.shut) < lockRest {
		l.mu.Unlock()
		return lockReply(false, errLockRecent)
	}
	l.drop(key, sid)
	if on {
		l.own[key] = &lockOwner{sid: sid, mine: mine}
	}
	l.mu.Unlock()
	if err := l.settle(); err != nil {
		return lockReply(false, err)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	m := lockReply(on, nil)
	if o := l.own[key]; on && (o == nil || l.stop == nil) { // dilepas lagi selagi disiapkan: kabarnya sudah dikirim
		m["on"] = false
	} else if on {
		m["full"] = l.full
	} else if len(l.own) > 0 {
		m["held"] = true // perangkat lain masih memintanya
	}
	return m
}

func lockReply(on bool, err error) map[string]any {
	m := map[string]any{"t": "inputlock", "on": on}
	if err != nil {
		m["err"] = err.Error()
	}
	return m
}

// lockOver = kabar bahwa itu berakhir tanpa diminta. again = boleh langsung diminta lagi.
func lockOver(why string, again bool) map[string]any {
	m := lockReply(false, errors.New(lockEnded[why]))
	m["killed"], m["again"] = true, again
	return m
}

// drop melupakan pemilik key, sesi sid, dan yang sesinya sudah ditutup: yang ada sekarang yang menentukan.
func (l *InputLock) drop(key, sid string) {
	for k, o := range l.own {
		if k == key || o.sid == sid || o.gone {
			delete(l.own, k)
		}
	}
}

// ForCover: layar privasi membutuhkannya. Dipanggil dari thread jendelanya, jadi langsung kembali.
func (l *InputLock) ForCover(on bool) {
	l.mu.Lock()
	l.cover = on
	l.mu.Unlock()
	go l.settle()
}

// Link: sambungan sesi sid putus atau pulih, sesinya sendiri masih ada. Yang putus lebih lama dari access.PrivGrace dilepas.
func (l *InputLock) Link(sid string, up bool) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for key, o := range l.own {
		if o.sid != sid || o.gone {
			continue
		}
		if up {
			o.wait = 0
		} else {
			l.countdown(key, o)
		}
	}
}

// Ended: sesi sid berakhir. Pengontrol yang mungkin menyambung ulang tetap memilikinya sampai access.PrivGrace sejak sambungannya putus.
func (l *InputLock) Ended(sid, reason string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	for key, o := range l.own {
		if o.sid != sid || o.gone {
			continue
		}
		if !proto.MayReturn(reason) {
			delete(l.own, key)
			continue
		}
		o.gone = true
		l.countdown(key, o)
	}
	l.mu.Unlock()
	l.settle()
}

// countdown: dipanggil dengan mu.
func (l *InputLock) countdown(key string, o *lockOwner) {
	if o.wait != 0 {
		return
	}
	l.n++
	n := l.n
	o.wait = n
	l.After(access.PrivGrace, func() {
		l.mu.Lock()
		due := l.own[key] == o && o.wait == n
		if due {
			delete(l.own, key)
		}
		tell := due && !o.gone
		l.mu.Unlock()
		l.settle()
		if tell { // sampai bila sambungannya pulih
			l.Tell([]string{o.sid}, lockOver(lockCut, true))
		}
	})
}

// settle mulai atau berhenti menahan menurut siapa yang memintanya sekarang. Galat: yang baru memintanya tidak jadi memilikinya.
func (l *InputLock) settle() error {
	l.dev.Lock()
	defer l.dev.Unlock()
	l.mu.Lock()
	user, cover, stop := len(l.own) > 0, l.cover, l.stop
	gen := l.gen
	if (user || cover) && stop == nil {
		l.gen++
		gen = l.gen
	}
	l.mu.Unlock()
	var err error
	switch {
	case (user || cover) && stop == nil:
		var full bool
		if stop, full, err = l.Start(func(why string) { l.end(gen, why) }); err == nil && !full && !user {
			stop() // hook tidak menambah apa pun untuk layar privasi: ia sudah memakainya
			stop = nil
		}
		l.mu.Lock()
		if err != nil {
			log.Printf("keyboard dan mouse PC ini tidak bisa diblokir: %v", err)
			clear(l.own)
			user = false
		}
		l.stop, l.full = stop, full && stop != nil
		l.mu.Unlock()
	case !user && !cover && stop != nil:
		l.mu.Lock()
		l.stop, l.full = nil, false
		l.gen++ // yang berakhir sesudah ini bukan kabar lagi
		l.mu.Unlock()
		stop()
	}
	l.mu.Lock()
	held, full := l.stop != nil, l.full
	l.mu.Unlock()
	l.Note(user && held, full)
	l.Cover(held && full, false)
	return err
}

// end: berakhir tanpa diminta. why: lockByPerson, lockLost, lockSetting.
func (l *InputLock) end(gen uint64, why string) {
	l.dev.Lock() // yang sedang disiapkan selesai dulu
	defer l.dev.Unlock()
	l.mu.Lock()
	if l.stop == nil || gen != 0 && gen != l.gen {
		l.mu.Unlock()
		return
	}
	tell := map[bool][]string{} // boleh langsung memintanya lagi → sesi yang dikabari
	for _, o := range l.own {
		if !o.gone {
			again := why == lockLost || why == lockByPerson && o.mine
			tell[again] = append(tell[again], o.sid)
		}
	}
	clear(l.own)
	stop := l.stop
	l.stop, l.full, l.cover = nil, false, false
	if why == lockByPerson {
		l.shut = l.Now()
	}
	l.mu.Unlock()
	stop()
	log.Printf("blokir keyboard dan mouse PC ini berakhir: %s", why)
	l.Note(false, false)
	l.Cover(false, why == lockByPerson)
	for again, sids := range tell {
		l.Tell(sids, lockOver(why, again))
	}
}

// Kill mengakhirinya dari luar: pintasan darurat layar privasi, atau setelannya dimatikan.
func (l *InputLock) Kill(why string) {
	if l != nil {
		l.end(0, why)
	}
}

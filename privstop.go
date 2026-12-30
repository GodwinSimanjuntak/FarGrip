package main

// Pintasan darurat (Ctrl+Alt+Shift+F12) bersifat akhir: setelah orang di depan PC ini mengakhiri mode privasi, tidak ada
// sesi yang bisa menyalakannya lagi selama privStopFor, dan selama masih ada sesi yang terbuka saat pintasannya ditekan
// (sampai privGrace setelah yang terakhir berakhir). Siapa yang meminta tidak dilihat: ID, nama, dan kode pemilik semuanya
// berasal dari pengontrol, yang bisa membuka sesi kedua dengan nama lain.
//
// Bila beberapa host berjalan di PC ini (aplikasi dan FarGrip.exe host), satu tekanan menutup layar privasi semuanya: host yang
// melihatnya mengabari jendela host lain (killOthers di overlay_windows.go). Batasnya: yang dibagi untuk permintaan berikutnya
// hanya waktu pintasannya (privStopPath). Tiap host hanya mengenal sesinya sendiri: setelah privStopFor, sesi yang masih terbuka di satu host tidak
// membuat host lain menolak. Pengontrol tidak mendapat lebih dari dengan mengakhiri sesi itu dan menunggu privGrace.

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

const privStopFor = 5 * time.Minute

// Kalimat untuk pengontrol; versi lama juga menampilkannya apa adanya.
var (
	errPrivStopped = errors.New("Orang di depan PC itu sudah mengakhiri mode privasi, jadi mode ini tidak bisa dinyalakan lagi selama sesi ini")
	errPrivRecent  = errors.New("Orang di depan PC itu baru saja mengakhiri mode privasi, jadi mode ini belum bisa dinyalakan lagi. Coba lagi setelah 5 menit")
	errPrivOpen    = errors.New("Orang di depan PC itu sudah mengakhiri mode privasi, jadi mode ini belum bisa dinyalakan lagi. Coba lagi 30 detik setelah semua sesi yang terbuka saat itu berakhir")
)

func isPrivStop(err error) bool {
	return errors.Is(err, errPrivStopped) || errors.Is(err, errPrivRecent) || errors.Is(err, errPrivOpen)
}

// privSes = satu sesi, juga Terminal yang tidak bisa meminta mode privasi. Yang berakhir tetap dicatat selama privGrace: pengontrolnya mungkin
// sedang menyambung ulang.
type privSes struct {
	opened, ended time.Time
	stopped       bool // terbuka saat pintasan darurat ditekan
}

// privStops mencatat pintasan darurat dan sesi yang terkena. mu tidak pernah dipegang sambil menunggu apa pun: mark
// dipanggil thread jendela privasi atau thread hook input, yang sedang ditunggu pemegang privOwners.mu.
type privStops struct {
	now func() time.Time

	mu    sync.Mutex
	at    time.Time // pintasan darurat terakhir; nol = belum pernah
	ahead int64     // waktu tersimpan yang pernah berada di masa depan (restore)
	ses   map[string]*privSes
}

func newPrivStops() *privStops { return &privStops{now: time.Now, ses: map[string]*privSes{}} }

// privSelf: PC ini sedang mengendalikan dirinya sendiri, jadi layar privasi akan menutup jendela sesi yang memintanya.
// caller = pemanggil sesi yang meminta, bukan ID yang dikabarkan PC lain.
func privSelf(caller, self string) bool {
	id := normID(caller)
	return id != "" && id == normID(self)
}

func (p *privStops) opened(sid string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for id, o := range p.ses {
		if p.gone(o) {
			delete(p.ses, id)
		}
	}
	old := p.ses[sid]
	p.ses[sid] = &privSes{opened: p.now(), stopped: old != nil && old.stopped}
}

func (p *privStops) ended(sid string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if e := p.ses[sid]; e != nil && e.ended.IsZero() {
		e.ended = p.now()
	}
}

// live: masih ada sesi yang terbuka.
func (p *privStops) live() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, e := range p.ses {
		if e.ended.IsZero() {
			return true
		}
	}
	return false
}

// gone: sesinya berakhir lebih dari privGrace yang lalu.
func (p *privStops) gone(e *privSes) bool {
	return !e.ended.IsZero() && p.now().Sub(e.ended) > privGrace
}

// privStopPath = berkas berisi waktu pintasan darurat terakhir (UnixMilli), dipakai bersama semua host di PC ini. Tidak di
// config.json: waktu yang tersimpan hanya boleh maju, siapa pun yang menulis terakhir.
func privStopPath() string { return filepath.Join(filepath.Dir(configPath()), "privacy-stop") }

// savedPrivStop membaca pintasan darurat terakhir yang tersimpan (0 = belum pernah).
func savedPrivStop() int64 {
	b, err := os.ReadFile(privStopPath())
	if err != nil {
		return 0
	}
	ms, _ := strconv.ParseInt(string(b), 10, 64)
	return ms
}

// savePrivStop menyimpan pintasan darurat yang ditekan pada at. Yang tersimpan hanya bisa maju, kecuali bila berasal dari
// masa depan (jam PC dimundurkan), yang memang diabaikan restore. Isinya ditulis sekaligus dan selalu sama panjang, tanpa
// mengosongkan berkasnya dulu, supaya host lain tidak pernah membaca sebagian.
func savePrivStop(at, now time.Time) {
	if configPathOverride != "" {
		return // host SYSTEM: tidak punya mode privasi
	}
	ms := at.UnixMilli()
	if old := savedPrivStop(); old >= ms && old <= now.UnixMilli() {
		return
	}
	path := privStopPath()
	os.MkdirAll(filepath.Dir(path), 0o700)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE, 0o600)
	if err == nil {
		b := fmt.Appendf(nil, "%013d", ms)
		if _, err = f.WriteAt(b, 0); err == nil {
			err = f.Truncate(int64(len(b)))
		}
		f.Close()
	}
	if err != nil {
		log.Printf("layar privasi: waktu pintasan darurat tidak tersimpan: %v", err)
	}
}

// restore memuat pintasan darurat yang tersimpan (savedPrivStop): saat mulai, supaya memulai ulang FarGrip tidak
// menghapus masa tolaknya, dan sebelum tiap permintaan, supaya yang ditekan di host lain di PC ini juga berlaku di sini.
// Hanya memajukan waktunya; waktu dari masa depan (jam PC dimundurkan) diabaikan,
// juga sesudah jamnya sampai ke sana: tidak ada yang menekannya saat itu.
func (p *privStops) restore(ms int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	at := time.UnixMilli(ms)
	if at.After(p.now()) {
		p.ahead = ms
	}
	if ms != 0 && ms != p.ahead && at.After(p.at) {
		p.stop(at)
	}
}

// since: pintasan darurat ditekan pada atau sesudah t.
func (p *privStops) since(t time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return !p.at.IsZero() && !p.at.Before(t)
}

// last = pintasan darurat terakhir (UnixMilli); 0 = belum pernah.
func (p *privStops) last() int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.at.IsZero() {
		return 0
	}
	return p.at.UnixMilli()
}

// mark: pintasan darurat baru saja ditekan.
func (p *privStops) mark() time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.stop(p.now())
	return p.at
}

// stop mencatat pintasan darurat yang ditekan pada at, dan sesi yang terbuka saat itu.
func (p *privStops) stop(at time.Time) {
	p.at = at
	for _, e := range p.ses {
		if !e.opened.After(at) && (e.ended.IsZero() || !e.ended.Before(at)) {
			e.stopped = true
		}
	}
}

// refuse: bolehkah sesi sid menyalakan mode privasi sekarang? Sesi yang tidak dikenal ditolak bila pintasannya pernah
// ditekan.
func (p *privStops) refuse(sid string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.at.IsZero() {
		return nil
	}
	if e := p.ses[sid]; e == nil || e.stopped {
		return errPrivStopped
	}
	if p.now().Sub(p.at) < privStopFor {
		return errPrivRecent
	}
	for _, o := range p.ses {
		if o.stopped && !p.gone(o) {
			return errPrivOpen
		}
	}
	return nil
}

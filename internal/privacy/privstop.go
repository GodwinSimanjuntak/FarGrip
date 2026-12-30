package privacy

// Pintasan darurat (Ctrl+Alt+Shift+F12) bersifat akhir: setelah orang di depan PC ini mengakhiri mode privasi, tidak ada
// sesi yang bisa menyalakannya lagi selama PrivStopFor, dan selama masih ada sesi yang terbuka saat pintasannya ditekan
// (sampai PrivGrace setelah yang terakhir berakhir). Siapa yang meminta tidak dilihat: ID, nama, dan kode pemilik semuanya
// berasal dari pengontrol, yang bisa membuka sesi kedua dengan nama lain.
//
// Bila beberapa host berjalan di PC ini (aplikasi dan FarGrip.exe host), satu tekanan menutup layar privasi semuanya: host yang
// melihatnya mengabari jendela host lain (killOthers di overlay_windows.go). Batasnya: yang dibagi untuk permintaan berikutnya
// hanya waktu pintasannya (privStopPath). Tiap host hanya mengenal sesinya sendiri: setelah PrivStopFor, sesi yang masih terbuka di satu host tidak
// membuat host lain menolak. Pengontrol tidak mendapat lebih dari dengan mengakhiri sesi itu dan menunggu PrivGrace.

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"fargrip/internal/access"
	"fargrip/internal/common"
	"fargrip/internal/config"
)

const PrivStopFor = 5 * time.Minute

// Kalimat untuk pengontrol; versi lama juga menampilkannya apa adanya.
var (
	errPrivStopped = errors.New("Orang di depan PC itu sudah mengakhiri mode privasi, jadi mode ini tidak bisa dinyalakan lagi selama sesi ini")
	errPrivRecent  = errors.New("Orang di depan PC itu baru saja mengakhiri mode privasi, jadi mode ini belum bisa dinyalakan lagi. Coba lagi setelah 5 menit")
	errPrivOpen    = errors.New("Orang di depan PC itu sudah mengakhiri mode privasi, jadi mode ini belum bisa dinyalakan lagi. Coba lagi 30 detik setelah semua sesi yang terbuka saat itu berakhir")
)

func IsPrivStop(err error) bool {
	return errors.Is(err, errPrivStopped) || errors.Is(err, errPrivRecent) || errors.Is(err, errPrivOpen)
}

// privSes = satu sesi, juga Terminal yang tidak bisa meminta mode privasi. Yang berakhir tetap dicatat selama PrivGrace: pengontrolnya mungkin
// sedang menyambung ulang.
type privSes struct {
	opened, ended time.Time
	stopped       bool // terbuka saat pintasan darurat ditekan
}

// privStops mencatat pintasan darurat dan sesi yang terkena. mu tidak pernah dipegang sambil menunggu apa pun: mark
// dipanggil thread jendela privasi atau thread hook input, yang sedang ditunggu pemegang PrivOwners.mu.
type privStops struct {
	Now func() time.Time

	Mu    sync.Mutex
	at    time.Time // pintasan darurat terakhir; nol = belum pernah
	ahead int64     // waktu tersimpan yang pernah berada di masa depan (restore)
	ses   map[string]*privSes
}

func newPrivStops() *privStops { return &privStops{Now: time.Now, ses: map[string]*privSes{}} }

// PrivSelf: PC ini sedang mengendalikan dirinya sendiri, jadi layar privasi akan menutup jendela sesi yang memintanya.
// caller = pemanggil sesi yang meminta, bukan ID yang dikabarkan PC lain.
func PrivSelf(caller, self string) bool {
	id := common.NormID(caller)
	return id != "" && id == common.NormID(self)
}

func (p *privStops) opened(sid string) {
	p.Mu.Lock()
	defer p.Mu.Unlock()
	for id, o := range p.ses {
		if p.gone(o) {
			delete(p.ses, id)
		}
	}
	old := p.ses[sid]
	p.ses[sid] = &privSes{opened: p.Now(), stopped: old != nil && old.stopped}
}

func (p *privStops) ended(sid string) {
	p.Mu.Lock()
	defer p.Mu.Unlock()
	if e := p.ses[sid]; e != nil && e.ended.IsZero() {
		e.ended = p.Now()
	}
}

// live: masih ada sesi yang terbuka.
func (p *privStops) live() bool {
	p.Mu.Lock()
	defer p.Mu.Unlock()
	for _, e := range p.ses {
		if e.ended.IsZero() {
			return true
		}
	}
	return false
}

// gone: sesinya berakhir lebih dari PrivGrace yang lalu.
func (p *privStops) gone(e *privSes) bool {
	return !e.ended.IsZero() && p.Now().Sub(e.ended) > access.PrivGrace
}

// privStopPath = berkas berisi waktu pintasan darurat terakhir (UnixMilli), dipakai bersama semua host di PC ini. Tidak di
// config.json: waktu yang tersimpan hanya boleh maju, siapa pun yang menulis terakhir.
func privStopPath() string { return filepath.Join(filepath.Dir(config.ConfigPath()), "privacy-stop") }

// SavedPrivStop membaca pintasan darurat terakhir yang tersimpan (0 = belum pernah).
func SavedPrivStop() int64 {
	b, err := os.ReadFile(privStopPath())
	if err != nil {
		return 0
	}
	ms, _ := strconv.ParseInt(string(b), 10, 64)
	return ms
}

// SavePrivStop menyimpan pintasan darurat yang ditekan pada at. Yang tersimpan hanya bisa maju, kecuali bila berasal dari
// masa depan (jam PC dimundurkan), yang memang diabaikan restore. Isinya ditulis sekaligus dan selalu sama panjang, tanpa
// mengosongkan berkasnya dulu, supaya host lain tidak pernah membaca sebagian.
func SavePrivStop(at, now time.Time) {
	if config.ConfigPathOverride != "" {
		return // host SYSTEM: tidak punya mode privasi
	}
	ms := at.UnixMilli()
	if old := SavedPrivStop(); old >= ms && old <= now.UnixMilli() {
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

// Restore memuat pintasan darurat yang tersimpan (SavedPrivStop): saat mulai, supaya memulai ulang FarGrip tidak
// menghapus masa tolaknya, dan sebelum tiap permintaan, supaya yang ditekan di host lain di PC ini juga berlaku di sini.
// Hanya memajukan waktunya; waktu dari masa depan (jam PC dimundurkan) diabaikan,
// juga sesudah jamnya sampai ke sana: tidak ada yang menekannya saat itu.
func (p *privStops) Restore(ms int64) {
	p.Mu.Lock()
	defer p.Mu.Unlock()
	at := time.UnixMilli(ms)
	if at.After(p.Now()) {
		p.ahead = ms
	}
	if ms != 0 && ms != p.ahead && at.After(p.at) {
		p.stop(at)
	}
}

// since: pintasan darurat ditekan pada atau sesudah t.
func (p *privStops) since(t time.Time) bool {
	p.Mu.Lock()
	defer p.Mu.Unlock()
	return !p.at.IsZero() && !p.at.Before(t)
}

// last = pintasan darurat terakhir (UnixMilli); 0 = belum pernah.
func (p *privStops) last() int64 {
	p.Mu.Lock()
	defer p.Mu.Unlock()
	if p.at.IsZero() {
		return 0
	}
	return p.at.UnixMilli()
}

// Mark: pintasan darurat baru saja ditekan.
func (p *privStops) Mark() time.Time {
	p.Mu.Lock()
	defer p.Mu.Unlock()
	p.stop(p.Now())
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

// Refuse: bolehkah sesi sid menyalakan mode privasi sekarang? Sesi yang tidak dikenal ditolak bila pintasannya pernah
// ditekan.
func (p *privStops) Refuse(sid string) error {
	p.Mu.Lock()
	defer p.Mu.Unlock()
	if p.at.IsZero() {
		return nil
	}
	if e := p.ses[sid]; e == nil || e.stopped {
		return errPrivStopped
	}
	if p.Now().Sub(p.at) < PrivStopFor {
		return errPrivRecent
	}
	for _, o := range p.ses {
		if o.stopped && !p.gone(o) {
			return errPrivOpen
		}
	}
	return nil
}

package privacy

// Aturan mode privasi yang tidak bergantung pada Windows (ikut dites di Linux): apa yang ditampilkan, kapan ditolak, dan
// siapa pemiliknya. Jendelanya: overlay_windows.go. Input fisik PC ini: privguard.go.

import (
	"cmp"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"fargrip/internal/access"
	"fargrip/internal/common"
	"fargrip/internal/config"
	"fargrip/internal/proto"
)

// OverlaySpec = overlay yang diminta pengontrol.
type OverlaySpec struct {
	BG    string `json:"bg"`
	FG    string `json:"fg"`
	Title string `json:"title"`
	Sub   string `json:"sub"`
	Mono  bool   `json:"mono"`
	Scene string `json:"scene"` // pemandangan yang digambar PC ini sendiri (pemandangan.go); yang tidak dikenal di sini diabaikan
	Still bool   `json:"still"` // "Jangan putar animasi": pemandangannya gambar diam
	Off   bool   `json:"off"`   // "Matikan layar" dari pengontrol versi 15 sampai 21 Desember 2026; lihat norm
	Dark  bool   `json:"dark"`  // "Matikan layar": monitornya juga dimatikan (monoff.go)
	ID    string `json:"id"`    // nama presetnya di pengontrol, untuk dikabarkan ke sesi berikutnya (stays)
	Keep  bool   `json:"keep"`  // "Tetap menyala" sesudah sesinya selesai: lihat privOwner.keep
	Touch bool   `json:"touch"` // beserta Keep: hanya sampai ada yang mengetik atau mengklik di PC ini (touched)

	// Yang diubah pengontrolnya sendiri; berkasnya di gambar.go
	Pic   string `json:"pic,omitempty"`   // overlay buatan sendiri: gambar latarnya
	Whole bool   `json:"whole,omitempty"` // seluruh gambarnya tampil, sisanya warna BG; selain itu gambarnya memenuhi layar
	Layer string `json:"layer,omitempty"` // lapisan tulisannya, menggantikan Title dan Sub
	Marks string `json:"marks,omitempty"` // emoji di Title dan Sub, satu tiap baris
	Sheet string `json:"sheet,omitempty"` // gambar semua emoji itu

	EN specLang `json:"lang"` // bahasa hari dan tanggal di pemandangan jam; pengontrol versi lama tidak mengirimnya
}

// specLang = true: Inggris. Dari pengontrol hanya "en" yang dikenali; nilai lain, juga yang bukan teks, berarti Indonesia dan tidak
// membuat permintaannya ditolak.
type specLang bool

func (l *specLang) UnmarshalJSON(b []byte) error {
	*l = string(b) == `"en"`
	return nil
}

func (l specLang) MarshalJSON() ([]byte, error) {
	if l {
		return []byte(`"en"`), nil
	}
	return []byte(`"id"`), nil
}

var colorRe = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

func (s OverlaySpec) Valid() bool {
	for _, id := range s.files() {
		if !privKeyRe.MatchString(id) {
			return false
		}
	}
	return colorRe.MatchString(s.BG) && colorRe.MatchString(s.FG) && len([]rune(s.Title)) <= 120 && len([]rune(s.Sub)) <= 400 && len(s.ID) <= 40 && len(s.Scene) <= 40 && validMarks(s.Marks)
}

// live: yang tampil pemandangan. Selain itu warna dan tulisan saja: juga yang dari pengontrol versi lama, dan pemandangan yang belum ada di
// versi FarGrip PC ini.
func (s OverlaySpec) live() bool { return scenes[s.Scene] != nil }

// plain: overlay tanpa tulisan dan gambar, mis. "Gelapkan layar". Pintasan daruratnya tidak tertulis di overlay mana pun (nomor 56 di
// rencana/KEPUTUSAN.md); ia tetap berlaku, dan tertulis di Pengaturan PC ini. Overlay buatan sendiri digambar sebelum ini diperiksa (ovDraw).
func (s OverlaySpec) plain() bool { return !s.live() && strings.TrimSpace(s.Title+s.Sub) == "" }

// Norm mengganti "Matikan layar" versi lama dengan overlay hitam biasa. Windows tidak pernah lagi disuruh mematikan layarnya: di PC dengan
// Modern Standby itu memulai standby (sesi putus, PC tampak mati), di PC lain gambarnya beku dan tiap input menyalakannya lagi. "Matikan
// layar" yang sekarang (Dark) memerintah monitornya sendiri.
func (s OverlaySpec) Norm() OverlaySpec {
	if s.Off {
		return OverlaySpec{BG: "#000000", FG: "#FFFFFF", EN: s.EN}
	}
	return s
}

// PrivacyOn = kabar ke pengontrol bahwa layar privasi yang diminta (req) sudah menyala. clicks: jendelanya tembus klik
// (host versi lama tidak mengirimnya; pengontrol lalu memberi tahu bahwa kliknya belum sampai). guard: keyboard dan mouse
// fisik PC ini diblokir. dark: monitornya sedang dimatikan, dan hasilnya menyusul (PrivacyMon). "Matikan layar" versi lama dijawab ok
// beserta keterangan di err: pengontrol versi lama hanya menampilkan err bila ok = false, tapi ia lalu juga menganggap privasi mati,
// padahal overlay hitamnya sedang menutup layar PC ini.
func PrivacyOn(req OverlaySpec, guard bool) map[string]any {
	m := map[string]any{"t": "privacy", "ok": true, "on": true, "clicks": true, "guard": guard}
	if req.Off {
		m["err"] = "Matikan layar tidak tersedia lagi, diganti overlay hitam"
	}
	if req.Dark {
		m["dark"] = true
	}
	return m
}

// PrivacyMon = hasil "Matikan layar": Off dari N monitor PC ini mati, sisanya hanya tertutup overlay hitam. need = yang belum ada supaya
// sisanya mati juga; versi lama pengontrol tidak membacanya.
func PrivacyMon(r MonReport) map[string]any {
	m := map[string]any{"t": "privmon", "n": r.N, "off": r.Off}
	if r.Need != "" {
		m["need"] = r.Need
	}
	return m
}

// PrivacyNo = permintaan ditolak; on = layar privasi yang diminta pengontrol ini sebelumnya masih menyala.
func PrivacyNo(err error, on bool) map[string]any {
	return map[string]any{"t": "privacy", "ok": false, "on": on, "err": err.Error()}
}

// PrivacyEnded = layar privasi yang sudah menyala berakhir bukan atas permintaan pengontrol ini. err = kalimat utuh.
func PrivacyEnded(why string) map[string]any {
	return map[string]any{"t": "privacy", "ok": false, "on": false, "killed": true, "err": why}
}

// Kalimat untuk pengontrol, tampil apa adanya di sana.
const (
	PrivKilledText = "Layar privasi dimatikan oleh orang di depan PC itu"
	PrivFarText    = "Layar privasi dimatikan karena Ctrl+Alt+Shift+F12 diketik dari jauh"
	PrivLostText   = "Layar privasi di PC itu tertutup karena terjadi galat; nyalakan lagi bila masih diperlukan"
)

var (
	errPrivCapture = errors.New("Windows di PC itu tidak bisa menyembunyikan layar privasi dari gambar yang dikirim ke sini (butuh Windows 10 versi 2004 atau lebih baru)")
	errPrivEscape  = errors.New("pintasan darurat Ctrl+Alt+Shift+F12 tidak bisa dipasang di PC itu, jadi orang di sana tidak akan bisa membuka layarnya lagi")
	ErrPrivSelf    = errors.New("PC ini sedang mengendalikan dirinya sendiri")
	ErrPrivSpec    = errors.New("isi layar privasi tidak valid")
)

// privBodyTop = baris awal isi overlay di monitor yang terbentang dari top sampai bottom: 52% tingginya, atau di bawah
// judul (titleB = batas bawah judul yang diukur) bila judulnya lebih panjang dari itu, tapi tidak melewati limit. high = gaya
// Terminal tanpa judul: dari seperduabelas tingginya, supaya isi yang panjang muat.
func privBodyTop(top, bottom, titleB, limit int32, high bool) int32 {
	h := bottom - top
	if high {
		return top + h/12
	}
	return min(max(top+h*52/100, titleB+h/50), limit)
}

const (
	WdaExcludeFromCapture = 0x11
	minExcludeBuild       = 19041 // Windows 10 versi 2004
)

// PrivCaptureErr: bolehkah jendela privasi ditampilkan? Hanya bila Windows terbukti mengecualikannya dari tangkapan
// layar. Sebelum Windows 10 versi 2004, SetWindowDisplayAffinity(WDA_EXCLUDEFROMCAPTURE) bisa berhasil tapi berlaku
// seperti WDA_MONITOR: jendelanya ikut tertangkap sebagai kotak hitam, dan pengontrol tidak melihat apa-apa. Karena itu
// nomor build dan nilai yang benar-benar terpasang ikut diperiksa.
func PrivCaptureErr(build uint32, set bool, affinity uint32) error {
	if build < minExcludeBuild || !set || affinity != WdaExcludeFromCapture {
		return errPrivCapture
	}
	return nil
}

// privEscapeErr: tanpa satu pun jalan untuk pintasan darurat, layar privasi tidak dinyalakan.
func privEscapeErr(hotkey, guard bool) error {
	if !hotkey && !guard {
		return errPrivEscape
	}
	return nil
}

// PrivByeWait = jeda sebelum pamit lewat hub dijalankan selama mode privasi menyala. "Matikan privasi" datang lewat kanal
// ctrl tepat sebelum pamit; pamit lewat hub bisa sampai duluan, dan layar PC ini lalu tertutup PrivGrace lebih lama.
const PrivByeWait = 500 * time.Millisecond

// privLinger: sesi yang berakhir dengan alasan ini mungkin sedang disambung ulang. "client keluar" ikut: pengontrol
// versi lama mengirimnya juga saat menyambung ulang, dan yang benar-benar selesai mematikan privasinya dulu. "timeout menyambung"
// ikut karena sesi yang sudah memiliki privasi pasti pernah tersambung. ByeOff ikut supaya desktopnya tidak terlihat selama Windows
// dimatikan.
func privLinger(reason string) bool {
	return reason == "client keluar" || reason == "koneksi closed" || reason == proto.ByeOff || proto.MayReturn(reason)
}

// privStays: layar privasi yang diminta tetap menyala sesudah sesi (Keep) bertahan bila sesinya berakhir dengan alasan ini. Tidak bila orang di
// PC ini yang memutusnya atau menutup FarGrip, dan tidak bila pengontrolnya tidak lagi berhak atas PC ini.
func privStays(reason string) bool {
	switch reason {
	case "diputus dari PC ini", "akses akun dicabut", "tampered", proto.ByeQuit:
		return false
	}
	return true
}

var privKeyRe = regexp.MustCompile(`^[0-9a-f]{16,64}$`)

const PrivOldKey = "sid:" // awalan pemilik dari pengontrol versi lama

// PrivKey = pemilik privasi menurut pengontrol: kode acak per jendela sesinya, sama setelah menyambung ulang. Versi lama
// tidak mengirimnya: pemiliknya lalu sesi itu saja.
func PrivKey(owner, sid string) string {
	if privKeyRe.MatchString(owner) {
		return owner
	}
	return PrivOldKey + sid
}

// privScreen = jendela privasi (WinScreen; tiruan di tes). gen naik tiap kali jendela baru dibuat.
type privScreen interface {
	Show(sp OverlaySpec) (gen uint64, guard bool, err error) // membuat jendela, atau mengganti isi yang sedang tampil
	Redraw(sp OverlaySpec)                                   // gambarnya baru sampai; tidak pernah membuat jendela
	Left(on bool)                                            // on = tidak ada lagi sesi yang bekerja di baliknya: jendelanya tidak tembus klik
	Hide()
}

type privOwner struct {
	sid  string
	wait uint64 // 0 = sesinya hidup; selain itu menunggu sambung ulang (nomor penantiannya)

	// keep: sesudah sesinya berakhir ia menunggu tanpa batas waktu, juga selama PC tidur. Yang membuka layarnya hanya "Tidak ada" dari sesi
	// berikutnya, pintasan darurat, dan Windows yang dimulai ulang, dimatikan, atau ditinggal keluar (logout). touch: juga siapa pun yang
	// mengetik atau mengklik di PC ini, begitu armed: pengontrolnya sudah pasti selesai, bukan sedang menyambung ulang.
	keep, touch, armed bool
}

// PrivOwners mencatat pengontrol mana saja yang menyalakan mode privasi. Semuanya berbagi satu jendela: isinya menurut
// permintaan terakhir, dan jendela itu tampil selama masih ada pemilik. mu dipegang selama jendela dibuat / ditutup, jadi
// penutupan yang terlambat dari satu sesi tidak bisa menghapus jendela milik sesi lain.
type PrivOwners struct {
	scr   privScreen
	After func(d time.Duration, f func())
	Open  func()      // dipanggil sebelum layarnya dibuka karena masa tunggunya habis (Host.lockFirst); nil = tidak ada
	on    atomic.Bool // ada pemilik; dibaca tanpa menunggu mu
	Stops *privStops  // pintasan darurat (privstop.go)
	Lock  func()      // mengunci PC ini dan menunggu layar kuncinya (lockPC)
	Safe  func() bool // keyboard fisik PC ini sungguh diblokir sekarang (InputHeld)

	// Dibaca tanpa mu:
	keeps atomic.Bool // ada yang minta layarnya tetap menyala sesudah sesinya
	owed  atomic.Bool // PC-nya harus dikunci sebelum layarnya dibuka (HoldLock)
	wakes atomic.Bool // yang mengetik atau mengklik di PC ini membuka layarnya

	mu  sync.Mutex
	own map[string]*privOwner
	sp  OverlaySpec // isi jendela yang sedang tampil
	gen uint64      // jendela yang sedang tampil
	lit time.Time   // permintaan terakhir yang diterima
	out time.Time   // terakhir kali "Tidak ada" membuka layarnya; nol = belum pernah sejak FarGrip mulai
	n   uint64      // nomor penantian terakhir
}

func NewPrivOwners(scr privScreen) *PrivOwners {
	return &PrivOwners{scr: scr, own: map[string]*privOwner{}, Stops: newPrivStops(),
		After: func(d time.Duration, f func()) { time.AfterFunc(d, f) }}
}

// Opened: sesi baru, layar atau Terminal.
func (p *PrivOwners) Opened(sid string) {
	if p == nil {
		return
	}
	p.Stops.opened(sid)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.settle()
}

// HoldLock: PC-nya harus dikunci karena sesi terakhirnya selesai, tetapi layarnya tetap menyala. Layar kunci Windows akan menutupi
// overlay-nya, jadi PC-nya baru dikunci tepat sebelum layarnya dibuka (settle, Host.lockFirst) atau sesi berikutnya mulai
// (Host.AddSession): desktopnya tidak pernah terbuka tanpa password Windows. false = kunci sekarang: tidak ada layar yang tetap menyala, atau
// orang di depan PC bisa mengetik buta di desktop yang tertutup itu.
func (p *PrivOwners) HoldLock() bool {
	if p == nil || !p.keeps.Load() || p.Safe == nil || !p.Safe() {
		return false
	}
	p.owed.Store(true)
	return p.keeps.Load() || !p.owed.Swap(false) // baru saja dibuka: settle yang melihat owed sudah menguncinya
}

// PayLock mengunci PC bila HoldLock menundanya. true = baru saja dikunci.
func (p *PrivOwners) PayLock() bool {
	if p == nil || p.Lock == nil || !p.owed.Swap(false) {
		return false
	}
	log.Printf("layar privasi: PC dikunci dulu, seperti diminta sesudah sesi terakhir")
	p.Lock()
	return true
}

// WatchLock dipanggil berulang selama FarGrip jalan. Kunci yang ditunda tidak perlu lagi bila Windows sudah terkunci dengan cara lain (mis.
// PC-nya tidur), dan tidak boleh menunggu lagi begitu keyboard PC ini lolos, mis. karena jendela Administrator tampil di depan.
func (p *PrivOwners) WatchLock(locked func() bool) {
	switch {
	case p == nil || !p.owed.Load():
	case locked():
		if p.owed.Swap(false) {
			log.Printf("layar privasi: PC sudah terkunci")
		}
	case !p.Safe():
		log.Printf("layar privasi: keyboard PC ini tidak terblokir, jadi kuncinya tidak ditunda lagi")
		p.PayLock()
	}
}

// Touched: orang di PC ini mengetik atau mengklik. Dipanggil thread hook atau thread jendela, jadi langsung kembali.
func (p *PrivOwners) Touched() {
	if p == nil || !p.wakes.CompareAndSwap(true, false) {
		return
	}
	go func() {
		defer common.Guard("layar privasi")
		if p.stillWakes() && p.Open != nil {
			p.Open() // kunci yang masih menunggu pengontrol yang putus; tanpa mu, seperti di expire
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		if _, wakes := p.idle(); wakes {
			log.Printf("layar privasi: dibuka karena ada yang mengetik atau mengklik di PC ini")
			clear(p.own)
		}
		p.settle()
	}()
}

// stillWakes: belum ada sesi baru sejak PC ini disentuh.
func (p *PrivOwners) stillWakes() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, wakes := p.idle()
	return wakes
}

// Relight: pengontrol versi lama memasang lagi layar yang ditinggal sesi sebelumnya (info "kept"), tanpa mengenal "sampai disentuh" dan
// pemandangannya: yang tertinggal dipakai utuh. Yang mengenalnya selalu menyebutnya (info "keptTouch").
// same = pengontrolnya hanya mengambil alih layar yang sedang tampil, atau mengganti sifatnya: isinya tetap, juga bila di perangkatnya
// sendiri teks overlay itu lain.
func (p *PrivOwners) Relight(sp OverlaySpec, same bool) OverlaySpec {
	if old, left := p.stays(true); left && old.Touch && old.ID == sp.ID && sp.Keep && !sp.Touch {
		return old
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if now := p.sp; same && len(p.own) > 0 && now.ID == sp.ID {
		now.Keep, now.Touch, now.Still = sp.Keep, sp.Touch, sp.Still
		return now
	}
	return sp
}

// Redraw: berkas id dari pengontrol baru sampai (Pics).
func (p *PrivOwners) Redraw(id string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.own) > 0 && slices.Contains(p.sp.files(), id) {
		p.scr.Redraw(p.sp)
	}
}

// idle: left = semua sesinya selesai dan layarnya hanya ditinggal menyala; wakes = yang menyentuh PC ini membukanya.
func (p *PrivOwners) idle() (left, wakes bool) {
	left = len(p.own) > 0 && !p.Stops.live()
	wakes = left
	for _, o := range p.own {
		left = left && o.keep && o.wait != 0
		wakes = wakes && o.armed
	}
	return left, left && wakes
}

// Acquire menyalakan mode privasi untuk key, kecuali orang di depan PC sudah mengakhirinya (privstop.go). Yang dibiarkan menyala oleh sesi
// yang sudah berakhir digantikan permintaan ini. lost = sesi lain yang layar privasinya ikut hilang karena galat atau pintasan darurat.
func (p *PrivOwners) Acquire(key, sid string, sp OverlaySpec) (guard bool, lost []string, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.Stops.Refuse(sid); err != nil {
		if p.Stops.since(p.lit) { // pintasannya ditekan selagi layar ini tampil, di host versi lama yang tidak mengabari jendela ini
			lost = p.release(sid)
		}
		return false, lost, err
	}
	gen, guard, err := p.scr.Show(sp)
	if err == nil {
		if err = p.Stops.Refuse(sid); err != nil { // pintasannya ditekan selagi jendelanya disiapkan
			p.on.Store(true) // settle di bawah menutup jendela itu, juga bila belum ada pemiliknya
		}
	}
	if err != nil {
		return false, p.release(sid), err
	}
	p.gen, p.lit, p.sp = gen, p.Stops.Now(), sp
	p.drop(sid)
	p.dropLeft()
	p.own[key] = &privOwner{sid: sid, keep: sp.Keep, touch: sp.Keep && sp.Touch}
	p.settle()
	return guard, nil, nil
}

// release melepas semua pemilik dan menutup layarnya. lost = sesi selain sid yang perlu dikabari.
func (p *PrivOwners) release(sid string) (lost []string) {
	for k, o := range p.own {
		if o.sid != sid && o.wait == 0 {
			lost = append(lost, o.sid)
		}
		delete(p.own, k)
	}
	p.settle()
	return lost
}

// Off: pengontrol memilih "Tidak ada". held = pengontrol lain masih menyalakannya. Yang dibiarkan menyala oleh sesi yang sudah berakhir ikut
// dilepas, begitu juga pemilik dari versi lama yang sedang menunggu sambung ulang: tidak ada cara mengetahui apakah itu pengontrol yang sama.
func (p *PrivOwners) Off(key, sid string) (held bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	was := len(p.own) > 0
	delete(p.own, key)
	p.drop(sid)
	p.dropLeft()
	for k, o := range p.own {
		if o.wait != 0 && strings.HasPrefix(k, PrivOldKey) {
			delete(p.own, k)
		}
	}
	if was && len(p.own) == 0 {
		p.out = p.Stops.Now()
	}
	p.settle()
	return len(p.own) > 0
}

// Tell melengkapi info awal sesi: kept = preset yang dibiarkan menyala sesi sebelumnya; privStop dan privOff = kapan layarnya terakhir dibuka
// dengan pintasan darurat, dan dengan "Tidak ada" (UnixMilli; 0 = belum pernah). Pengontrol tidak menyalakan lagi sendiri yang lebih lama
// dari itu.
func (p *PrivOwners) Tell(info map[string]any) {
	if p == nil || config.ConfigPathOverride != "" { // host SYSTEM: tidak punya mode privasi
		return
	}
	p.Stops.Restore(SavedPrivStop())
	info["privStop"] = p.Stops.last()
	if sp, ok := p.stays(true); ok {
		info["kept"] = cmp.Or(sp.ID, "?")
		if sp.Title+sp.Sub != "" {
			info["keptText"] = []string{sp.Title, sp.Sub} // pengontrolnya tahu apakah isinya sama dengan yang di perangkatnya
		}
		if sp.Touch {
			info["keptTouch"] = true
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if info["privOff"] = 0; !p.out.IsZero() {
		info["privOff"] = p.out.UnixMilli()
	}
}

// Leave: pengontrolnya mengakhiri sesinya, jadi hanya miliknya sendiri yang dilepas.
func (p *PrivOwners) Leave(key, sid string) (held bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.own, key)
	p.drop(sid)
	p.settle()
	return len(p.own) > 0
}

// Ended: sesi sid berakhir. Pengontrol yang mungkin menyambung ulang tetap menjadi pemilik selama PrivGrace, dan yang meminta layarnya tetap
// menyala (keep) seterusnya.
func (p *PrivOwners) Ended(sid, reason string) {
	if p == nil {
		return
	}
	p.Stops.ended(sid)
	p.mu.Lock()
	defer p.mu.Unlock()
	for key, o := range p.own {
		if o.sid != sid || o.wait != 0 {
			continue
		}
		stay := o.keep && privStays(reason)
		if !stay && !privLinger(reason) {
			delete(p.own, key)
			continue
		}
		p.n++
		n := p.n
		o.wait = n
		if !stay {
			p.After(access.PrivGrace, func() { p.expire(key, n) })
			continue
		}
		log.Printf("layar privasi: tetap menyala sesudah sesinya berakhir (%s, sampai PC ini disentuh: %s)", reason, common.YaTidak(o.touch))
		o.armed = o.touch
	}
	if proto.MayReturn(reason) { // juga sesi yang tidak memegangnya: percobaan sambung ulang yang gagal, atau pengontrol lain yang akan kembali
		for key, o := range p.own {
			if !o.touch || o.wait == 0 {
				continue
			}
			p.n++
			n := p.n
			o.wait, o.armed = n, false
			p.After(access.PrivGrace, func() { p.arm(key, n) })
		}
	}
	p.settle()
}

// arm: pengontrol yang putus tidak kembali; sejak sekarang yang menyentuh PC ini membuka layarnya.
func (p *PrivOwners) arm(key string, n uint64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if o := p.own[key]; o != nil && o.wait == n {
		o.armed = true
		p.settle()
	}
}

// stays = isi layar privasi yang tetap menyala sesudah sesinya; left = hanya bila sesinya sudah berakhir.
func (p *PrivOwners) stays(left bool) (sp OverlaySpec, ok bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, o := range p.own {
		if o.keep && (o.wait != 0 || !left) {
			return p.sp, true
		}
	}
	return sp, false
}

// Layar privasi yang tetap menyala diserahkan ke proses berikutnya saat FarGrip dimulai ulang, mis. sesudah update. Lewat lingkungan prosesnya,
// bukan berkas: Windows yang dimulai ulang tidak mewarisinya, jadi orang di depan PC selalu bisa membuka layarnya dengan cara itu.
const (
	privEnv     = "BD_PRIVACY"
	privLeftKey = "tetap" // pemiliknya di proses yang baru
)

func (p *PrivOwners) HandOver() (env []string) {
	sp, ok := p.stays(false)
	if !ok {
		return nil
	}
	b, err := json.Marshal(sp)
	if err != nil {
		return nil
	}
	if p := sp.pack(); p != nil { // terlalu besar untuk lingkungannya
		if err := os.WriteFile(privHandPath(), p, 0o600); err != nil {
			log.Printf("layar privasi: gambarnya tidak bisa diserahkan: %v", err)
		}
	}
	return []string{privEnv + "=" + string(b)}
}

// privHandPath = gambar overlay yang sedang diserahkan ke proses berikutnya, dihapus begitu dibaca di sana.
func privHandPath() string {
	return filepath.Join(filepath.Dir(config.ConfigPath()), "privacy-overlay")
}

// TakeOver menyalakannya lagi di proses yang baru; dark = beserta "Matikan layar".
func (p *PrivOwners) TakeOver() (dark bool) {
	v := os.Getenv(privEnv)
	pics, _ := os.ReadFile(privHandPath())
	os.Remove(privHandPath()) // juga yang tertinggal dari serahan yang tidak pernah sampai
	if v == "" {
		return false
	}
	unpackPics(pics)
	os.Unsetenv(privEnv) // tidak ikut ke proses lain yang dijalankan FarGrip
	var sp OverlaySpec
	if err := json.Unmarshal([]byte(v), &sp); err != nil {
		log.Printf("layar privasi: serahan dari FarGrip sebelumnya tidak terbaca: %v", err)
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	gen, _, err := p.scr.Show(sp)
	if err != nil {
		log.Printf("layar privasi: tidak bisa dinyalakan lagi sesudah FarGrip dimulai ulang: %v", err)
		return false
	}
	p.n++
	p.gen, p.lit, p.sp = gen, p.Stops.Now(), sp
	n := p.n
	p.own[privLeftKey] = &privOwner{wait: n, keep: true, touch: sp.Touch}
	if sp.Touch { // sesinya bisa sedang menyambung ulang ke proses ini
		p.After(access.PrivGrace, func() { p.arm(privLeftKey, n) })
	}
	p.settle()
	log.Printf("layar privasi: dinyalakan lagi sesudah FarGrip dimulai ulang")
	return sp.Dark
}

// expire: masa tunggu habis; tidak berlaku lagi bila pemiliknya sudah kembali.
func (p *PrivOwners) expire(key string, n uint64) {
	p.mu.Lock()
	o := p.own[key]
	last := o != nil && o.wait == n && len(p.own) == 1
	p.mu.Unlock()
	if last && p.Open != nil {
		p.Open()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if o := p.own[key]; o != nil && o.wait == n {
		delete(p.own, key)
		p.settle()
	}
}

// Kill: pintasan darurat menutup jendela gen (sudah dicatat stops.mark), atau diketik pengontrol (gen 0, jendelanya masih
// tampil). Semua pemilik dilepas; yang dikembalikan = sesi yang perlu dikabari. Jendela selain gen ikut ditutup.
func (p *PrivOwners) Kill(gen uint64) (sids []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.own) == 0 {
		return nil
	}
	for _, o := range p.own {
		if o.wait == 0 {
			sids = append(sids, o.sid)
		}
	}
	clear(p.own)
	p.on.Store(false)
	p.keeps.Store(false)
	p.wakes.Store(false)
	p.PayLock() // sesi terakhirnya bisa selesai selagi pintasannya dicatat
	if gen != p.gen {
		p.scr.Hide()
	}
	return sids
}

// Clear melepas semua pemilik (PC sudah dikunci sebelum tidur).
func (p *PrivOwners) Clear() {
	p.mu.Lock()
	defer p.mu.Unlock()
	clear(p.own)
	p.settle()
}

// Sids = sesi yang sedang menyalakan mode privasi.
func (p *PrivOwners) Sids() (list []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, o := range p.own {
		if o.wait == 0 {
			list = append(list, o.sid)
		}
	}
	return list
}

// Has: sesi ini sedang menyalakan mode privasi.
func (p *PrivOwners) Has(sid string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, o := range p.own {
		if o.sid == sid && o.wait == 0 {
			return true
		}
	}
	return false
}

func (p *PrivOwners) Active() bool { return p != nil && p.on.Load() }

func (p *PrivOwners) drop(sid string) {
	for k, o := range p.own {
		if o.sid == sid && o.wait == 0 {
			delete(p.own, k)
		}
	}
}

// DropLeft melepas yang dibiarkan menyala oleh sesi yang sudah berakhir.
func (p *PrivOwners) dropLeft() {
	for k, o := range p.own {
		if o.keep && o.wait != 0 {
			delete(p.own, k)
		}
	}
}

// settle menutup jendela begitu pemilik terakhir pergi, sesudah mengunci PC bila itu ditunda; selama masih ada, jendelanya diberi tahu
// apakah masih ada sesi di baliknya.
func (p *PrivOwners) settle() {
	had, has := p.on.Load(), len(p.own) > 0
	keeps := false
	for _, o := range p.own {
		keeps = keeps || o.keep
	}
	left, wakes := p.idle()
	p.on.Store(has)
	p.keeps.Store(keeps)
	p.wakes.Store(wakes)
	if has {
		p.scr.Left(left)
	} else if had {
		p.PayLock()
		p.scr.Hide()
	}
}

// asleep: layarnya juga tidak dibuka selama PC tidur. Yang menyala sampai disentuh tidak: yang membangunkan PC-nya sudah menyentuhnya.
func (o *privOwner) asleep() bool { return o.keep && !o.touch }

// lockHold menahan overlay selama layar kunci belum tampil, juga setelah semua sesi ditutup karena PC tidur. ok = false: tidak ada overlay,
// atau ia memang tidak dibuka waktu PC tidur (asleep), jadi PC-nya tidak perlu dikunci.
func (p *PrivOwners) lockHold() (n uint64, ok bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.own) == 0 {
		return 0, false
	}
	for _, o := range p.own {
		if o.asleep() {
			return 0, false
		}
	}
	p.n++
	p.own[privLockKey] = &privOwner{wait: p.n}
	return p.n, true
}

// lockSeen: layar kunci tampil setelah PC mulai tidur; semua yang menunggu dilepas. Sesi yang hidup (dibuka setelah
// itu) tetap memilikinya, begitu juga yang diminta tetap menyala.
func (p *PrivOwners) lockSeen() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for k, o := range p.own {
		if o.wait != 0 && !o.asleep() {
			delete(p.own, k)
		}
	}
	p.settle()
}

const (
	privLockKey  = "kunci"                // pemilik sementara, lihat lockHold
	PrivLockWait = 400 * time.Millisecond // batas menahan tidur sampai layar kunci tampil; harus di bawah SuspendHookWait
	PrivLockPoll = 10 * time.Millisecond
	privLockLate = 15 * time.Second // batas menahan overlay sesudahnya, dihitung selama PC bangun
)

// LockBeforeSleep mengunci PC sebelum benar-benar tidur bila mode privasi menyala, supaya desktop yang tadinya tertutup
// tidak terlihat saat PC dibangunkan. Overlay baru dilepas setelah layar kuncinya tampil (locked): mengunci Windows
// berjalan di belakang, dan bisa baru selesai setelah PC bangun.
func (p *PrivOwners) LockBeforeSleep(lock func() error, locked func() bool) {
	if !p.Active() {
		return
	}
	n, ok := p.lockHold()
	if !ok {
		return
	}
	if err := lock(); err != nil {
		log.Printf("daya: PC tidak bisa dikunci sebelum tidur: %v", err)
		p.expire(privLockKey, n)
		return
	}
	p.owed.Store(false) // yang ditunda (HoldLock) baru saja dikerjakan
	for end := time.Now().Add(PrivLockWait); !locked(); time.Sleep(PrivLockPoll) {
		if time.Now().After(end) {
			log.Printf("daya: PC dikunci karena mode privasi menyala, layar kuncinya belum tampil saat PC tidur")
			go p.lockLate(n, locked)
			return
		}
	}
	log.Printf("daya: PC dikunci sebelum tidur karena mode privasi menyala")
	go p.Clear()
}

// lockLate menunggu layar kunci yang terlambat. Yang dihitung jumlah pemeriksaannya, bukan jam: waktu PC tidur tidak
// boleh menghabiskan batasnya tepat saat PC bangun.
func (p *PrivOwners) lockLate(n uint64, locked func() bool) {
	defer common.Guard("layar kunci")
	for range privLockLate / PrivLockPoll {
		if locked() {
			p.lockSeen()
			return
		}
		time.Sleep(PrivLockPoll)
	}
	log.Printf("daya: layar kunci tidak tampil dalam %v, layar privasi tidak ditahan lagi", privLockLate)
	p.expire(privLockKey, n)
}

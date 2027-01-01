package network

// Penyesuaian bitrate dan buffer menurut kondisi jaringan (No. 3: gambar tersendat lewat internet).
//
// Encoder ffmpeg tidak bisa diubah bitrate-nya sambil jalan; mengganti bitrate = ffmpeg baru. Bila turun gambarnya berhenti
// ~0,4 detik (Media.keepLocked).
// Karena itu pengatur ini berhati-hati: turun hanya bila jaringan JELAS padat beberapa detik (paket hilang,
// atau estimasi penerima yang baru turun di bawah yang sedang dikirim), naik pelan-pelan setelah lama bersih, dan selalu
// ada jeda minimum antar-perubahan. Isi layar yang diam (data sedikit) tidak pernah dianggap jaringan buruk.

import (
	"fmt"
	"math"
	"slices"
	"sync/atomic"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

const (
	rateMinKbps     = 2000             // batas bawah lewat internet di mode Tajam
	rateDownAfter   = 2 * time.Second  // padat terus-menerus selama ini baru diturunkan
	rateDownGap     = 6 * time.Second  // jeda minimum sejak perubahan terakhir sebelum turun lagi
	rateUpAfter     = 15 * time.Second // bersih terus-menerus selama ini baru dinaikkan
	rateUpGap       = 20 * time.Second // jeda minimum sebelum naik lagi
	rateLossBad     = 0.05             // >= 5% paket hilang = padat
	rateLossClean   = 0.01             // < 1% = bersih
	rateCeilFor     = 2 * time.Minute  // setelah padat di suatu tingkat, jangan mencoba melewatinya selama ini
	rateCeilMax     = 10 * time.Minute // ... dan jeda itu berlipat tiap percobaan naik yang gagal, sampai sebesar ini
	rateProbeFail   = 15 * time.Second // padat sesingkat ini setelah naik = percobaan naik gagal: kembali ke tingkat sebelumnya
	PlayoutNetDelay = 10               // batas buffer penerima di jalur internet, satuan 10 ms (= 100 ms)
	rembTrust       = 10 * time.Second // REMB yang baru turun dipercaya sebagai tanda padat selama ini
	rembRisen       = 50               // REMB yang sudah naik sebanyak ini (kbps), atau 1%, sejak jatuhnya tidak menandakan antrean
	rateFlood       = 0.2              // paket hilang sebanyak ini: turun ke yang sampai
	rateFloodAfter  = 900 * time.Millisecond
	rateFloodGap    = 3 * time.Second
	rateJamGap      = 2 * time.Second // detik pertama sesudah encoder dimulai ulang masih memuat keyframe-nya
	RateIdleKbps    = 200             // di bawah ini layar diam (frame nyaris kosong): paket hilang tidak dinilai

	// kenaikan di jalur dekat yang bukan jaringan yang sama (RateCtl.trial)
	trialSecs  = 15                     // detik ramai yang bersih sebelum laju yang terbawa dianggap terbukti
	trialNew   = 5                      // sampai detik ramai ke berapa percobaannya masih baru
	trialDown  = 900 * time.Millisecond // percobaan yang baru: hilang di dua pengukuran berturut-turut (±1 detik) membatalkannya
	trialLate  = 2 * trialDown          // yang sudah membawa lalu lintas: tiga pengukuran, lebih lama dari satu gangguan pendek
	trialAgain = 5 * time.Minute        // LanMinKbps yang gagal tidak dicoba lagi selama ini
)

// Pilihan bitrate di menu kualitas (kbps). 0 = Otomatis: batas tiap sesi mengikuti jalurnya.
const (
	pickMinKbps = 1000 // pilihan terendah
	pickMaxKbps = pickTopKbps
	PickOldKbps = 100000 // batas versi lama: di atas ini encoder kartu grafis bisa menolak, dan agen SYSTEM tidak melewatinya
	AutoNetKbps = 10000  // Otomatis lewat internet (sama dengan bawaan sebelumnya), turun sendiri bila padat
	AutoLANKbps = 30000  // Otomatis lewat LAN mulai dari sini, lalu naik bila jalurnya terbukti lebar (lanclimb.go)
	LanMinKbps  = 8000   // di jaringan yang sama bitrate tidak pernah diturunkan di bawah ini; jalur dekat lain mencobanya dulu

	// perlakuan internet (mode Mulus, dan Otomatis tanpa perlakuan LAN): kiriman kecil dan rata, supaya tahan jaringan yang
	// kehilangan paket
	SmoothFPS       = 30   // hanya mode Mulus, lihat sharedFPS
	SmoothKbps      = 4000 // batas atas Otomatis
	SmoothStartKbps = 2000 // mulai dari sini, naik bila jaringannya terbukti kuat
	SmoothMinKbps   = 1500 // paket hilang acak (Wi-Fi, seluler) tidak berkurang dengan menurunkan lebih jauh
)

// Mode gambar pilihan pengguna. Otomatis: bitrate dan buffer Mulus lewat internet, Tajam lewat LAN; FPS-nya tetap pilihan
// pengguna (sharedFPS).
const (
	ModeAuto   = ""
	ModeSmooth = "smooth"
	ModeSharp  = "sharp"
)

func ValidMode(m string) bool { return m == ModeAuto || m == ModeSmooth || m == ModeSharp }

type VideoSettings struct {
	BitrateKbps int    `json:"bitrate"`
	FPS         int    `json:"fps"`
	Monitor     int    `json:"monitor"`
	DrawCursor  bool   `json:"drawCursor"`
	MaxWidth    int    `json:"maxWidth"` // 0 = resolusi asli
	Mode        string `json:"mode"`     // "" = Otomatis, "smooth" = Mulus, "sharp" = Tajam

	LongTail bool `json:"-"` // untuk encoder: ekor penajam mengikuti bitrate (TailFrames), bukan sepertiga detik
	Spares   int  `json:"-"` // untuk encoder: paket cadangan yang menyusul gambar yang besar, persen dari gambarnya (FecCtl.extra)
}

// sharedFPS = FPS encoder yang dipakai bersama: pilihan pengguna, kecuali di mode Mulus. pc = yang sanggup ditangkap dan dikodekan PC ini
// (paceCtl), 0 = tidak dibatasi; hanya untuk mode Otomatis. Jalurnya dan kondisi jaringan sengaja tidak menjadi masukan: yang mengikutinya
// hanya bitrate. Bandwidth hub dijaga batas bitrate lewat relay (relayCeil).
func sharedFPS(mode string, chosen, pc int) int {
	if mode == ModeSmooth {
		chosen = min(chosen, SmoothFPS)
	}
	if pc > 0 && mode == ModeAuto {
		chosen = min(chosen, pc)
	}
	return chosen
}

// FpsWhy = alasan FPS yang berjalan di bawah pilihan, untuk pengontrol ("why" di pesan "src"): "cpu" (PC ini tidak sanggup), "mode"
// (Mulus), atau "" bila tidak diturunkan. Sampai versi 2.0.6 ada juga "relay" dan "shared": lewat relay FPS-nya dulu 30.
func FpsWhy(mode string, chosen, pc int) string {
	switch without := sharedFPS(mode, chosen, 0); {
	case sharedFPS(mode, chosen, pc) < without:
		return "cpu"
	case without < chosen:
		return "mode"
	}
	return ""
}

// SharedSettings = pengaturan yang benar-benar dipakai encoder bersama: pilihan pengguna (atau Otomatis menurut jalur tiap
// penonton), bitrate-nya dibatasi kondisi jaringan; batas terkecil di antara semua penonton. Mode hasilnya = perlakuannya
// (Mulus atau Tajam).
func SharedSettings(s VideoSettings, lan map[string]bool, caps map[string]int, pc int) VideoSettings {
	s.FPS = sharedFPS(s.Mode, s.FPS, pc)
	k := EncoderKbps(s.BitrateKbps, lan, caps)
	if smoothShared(s.Mode, lan) {
		if s.BitrateKbps == 0 && (s.Mode == ModeSmooth || len(lan) == 0) {
			k = min(k, SmoothKbps)
		} else if s.BitrateKbps == 0 { // lewat internet hanya FlowCtl yang membatasi, bukan angka tetap
			k = math.MaxInt
			for sid, near := range lan {
				most := FlowStart
				if near {
					most = bitrateFor(0, true)
				}
				if c := caps[sid]; c > 0 { // batas sesinya sendiri yang berlaku: FlowCtl, atau LanClimb
					most = c
				}
				k = min(k, most)
			}
		}
		s.LongTail = s.Mode == ModeAuto
		s.Mode = ModeSmooth
	} else {
		s.Mode = ModeSharp
	}
	s.BitrateKbps = fitFrame(k, s.FPS)
	return s
}

// VbvKbit = ukuran VBV encoder (kbit): ±2 frame, jadi tiap frame, termasuk keyframe, dibatasi dan tidak ada semburan. Di
// perlakuan Mulus bitrate-nya kecil, jadi frame yang berubah banyak boleh lebih besar supaya teks tidak buram: ±4 frame
// di 30 fps, dan tetap sebesar itu di FPS yang lebih tinggi. Kelonggaran itu berhenti di ukurannya pada 4 Mbps (67 KB), dan di atasnya
// berlaku ±2 frame yang biasa: semburannya meluap di router, dan frame pertama tiap gerakan menunggu selama ia dikirim. Di 30 Mbps lewat
// jalur 60 Mbps frame itu tampil 47 ms sesudah dikirim, dulu (250 KB) 73. Di bitrate tinggi tidak lebih dari yang muat di penerimanya
// (frameMaxKbit).
func VbvKbit(kbps, fps int, smooth bool) int {
	usual := min(kbps*2/min(max(fps, 10), 60), frameMaxKbit)
	if smooth {
		return max(usual, min(kbps, FlowStart)*4/min(max(fps, 10), SmoothFPS))
	}
	return usual
}

// Vbv = ukuran VBV encoder (kbit) untuk s. Gambar pertama tiap gerakan memakai seluruhnya, dan cadangan yang menyusulnya ikut ditunggu, jadi
// gambarnya mengecil sebanyak itu: di jalur 10 Mbps yang kehilangan 12% ia tampil 82 ms sesudah dikirim, bukan 108.
func (s VideoSettings) Vbv() int {
	k := VbvKbit(s.BitrateKbps, s.FPS, s.Mode == ModeSmooth)
	return max(k*100/(100+s.Spares), min(k, s.BitrateKbps*5/4/max(s.FPS, 10)))
}

// IdleFilter membuang frame yang sama dengan sebelumnya, tapi tetap meloloskan satu per detik. Frame terakhir sebuah gerakan
// dikodekan dengan jatah kecil dan butuh beberapa frame diam lagi untuk jadi tajam, jadi di bawah gambar ditempel potret
// kecil berisi rata-rata frame sepertiga detik terakhir (paling sedikit 10): potret itu masih berubah selama itu sesudah
// gerakan berhenti, sehingga frame-frame penajam itu lolos. Keyframe pertama encoder juga berjatah kecil, jadi potret frame
// pertama dibalik warnanya: rata-ratanya berubah selama waktu yang sama, dan layar yang diam sejak awal ikut dipertajam.
// Potretnya dipotong lagi sebelum dikodekan. Ukurannya kecil supaya jam di taskbar yang berdetak tidak ikut dianggap gerakan.
//
// tail = panjang ekor itu dalam frame (TailFrames).
func IdleFilter(fps, tail int) string {
	return fmt.Sprintf("split[a][b];[b]scale=96:56:flags=area,negate=enable='eq(n,0)',tmix=frames=%d[c];[a]pad=iw:ih+56[d];"+
		"[d][c]overlay=0:main_h-56:format=yuv420,mpdecimate=max=%d:hi=32:lo=32:frac=0.33,crop=iw:ih-56:0:0",
		tail, max(1, fps-1))
}

// TailFrames: sepertiga detik, paling sedikit 10 frame. Di mode Otomatis lewat internet (LongTail) fps-nya tinggi dan jatah tiap
// frame-nya kecil, jadi ekornya sepanjang ±4 Mbit: 1 detik di 4 Mbps, 4 detik di 1 Mbps ke bawah.
func TailFrames(s VideoSettings) int {
	n := max(10, s.FPS/3)
	if s.LongTail {
		n = min(max(n, s.FPS*4000/max(1, s.BitrateKbps)), s.FPS*4)
	}
	return n
}

// SmoothFor: perlakuan Mulus (bitrate, buffer, paket ganda) berlaku untuk sesi dengan jalur ini. lan di berkas ini = perlakuan
// LAN (PathState.near), bukan label jalurnya: Tailscale langsung 1 ms juga mendapatkannya.
func SmoothFor(mode string, lan bool) bool {
	return mode == ModeSmooth || (mode == ModeAuto && !lan)
}

// smoothShared: encoder dipakai bersama, jadi satu penonton lewat internet sudah cukup membuat mode Otomatis
// memakai perlakuan Mulus. Yang masih menyambung belum ikut menentukan, kecuali ia satu-satunya: ia belum menerima apa pun, dan begitu
// tersambung encoder dimulai ulang dengan batasnya.
func smoothShared(mode string, lan map[string]bool) bool {
	if SmoothFor(mode, true) {
		return true
	}
	if len(lan) == 0 {
		return SmoothFor(mode, false)
	}
	for _, l := range lan {
		if SmoothFor(mode, l) {
			return true
		}
	}
	return false
}

// SessionMax = batas atas bitrate sebuah sesi menurut pilihan, jalur, dan mode.
func SessionMax(chosen int, lan, smooth bool) int {
	if chosen == 0 && smooth {
		return SmoothKbps
	}
	return bitrateFor(chosen, lan)
}

// ValidBitrate: pilihan yang diterima dari menu: 0 (Otomatis) atau 1–500 Mbps. Menu hanya
// menawarkan 10 ke atas; yang lebih kecil dikirim pengontrol versi lama.
func ValidBitrate(kbps int) bool {
	return kbps == 0 || (kbps >= pickMinKbps && kbps <= pickMaxKbps)
}

// bitrateFor = batas atas bitrate sebuah sesi: pilihan pengguna, atau bila Otomatis, menurut jalurnya.
func bitrateFor(chosen int, lan bool) int {
	switch {
	case chosen > 0:
		return chosen
	case lan:
		return AutoLANKbps
	}
	return AutoNetKbps
}

// EncoderKbps = bitrate encoder yang dipakai bersama semua penonton: batas terkecil di antara mereka.
// chosen = pilihan pengguna (0 = Otomatis), lan = jalur tiap sesi yang sudah tersambung, caps = batas dari
// kondisi jaringan tiap sesi. Penonton yang masih menyambung belum ikut; bila belum ada yang tersambung dihitung internet.
func EncoderKbps(chosen int, lan map[string]bool, caps map[string]int) int {
	k := math.MaxInt
	if len(lan) == 0 {
		k = bitrateFor(chosen, false)
	}
	for sid, l := range lan {
		if chosen == 0 && l && caps[sid] > 0 { // Otomatis lewat LAN: batasnya sendiri yang berlaku (LanClimb)
			continue
		}
		k = min(k, bitrateFor(chosen, l))
	}
	for _, c := range caps {
		if c > 0 {
			k = min(k, c)
		}
	}
	return k
}

// RateCtl = pengatur bitrate satu sesi.
type RateCtl struct {
	Max, Cur   int  // kbps: batas atas sesi ini (pilihan pengguna / Otomatis), dan batas yang sedang dipakai encoder
	Lan        bool // perlakuan LAN di jaringan yang sama: tidak pernah diturunkan di bawah LanMinKbps
	near       bool // perlakuan LAN di jalur langsung lain: RTT-nya rendah, tetapi lebarnya belum terbukti
	Smooth     bool // mode Mulus: mulai rendah, naik bertahap
	ceil       int  // tingkat terakhir yang terbukti padat (0 = tidak ada)
	ceilUntil  time.Time
	ceilFor    time.Duration
	ceilRTT    bool      // ceil hanya dugaan dari RTT, tanpa paket yang hilang
	guessed    int       // mode Tajam lewat internet: tingkat sebelum RTT saja menurunkannya (0 = tidak ada)
	restore    bool      // ... dan RTT-nya ternyata bukan antrean sesi ini: kembali ke tingkat itu
	prev       int       // tingkat sebelum kenaikan terakhir
	probeAt    time.Time // waktu kenaikan terakhir
	lastChange time.Time
	badSince   time.Time
	goodSince  time.Time
	remb       int       // REMB detik sebelumnya
	rembFellAt time.Time // terakhir kali REMB turun, dan ke berapa
	rembFell   int

	// Percobaan di jalur dekat (near). cur boleh dipakai penuh, tetapi hanya carried yang terbukti muat: paket yang hilang
	// selagi mengirim lebih dari itu disalahkan pada kenaikannya, dan yang hilang di bawahnya tidak.
	Trial     int       // sisa detik ramai bersih sampai carried dinaikkan; 0 = tidak ada yang dicoba
	carried   int       // laju yang sudah terbawa bersih selama trialSecs detik ramai
	low       int       // kiriman terkecil selama hitungan trial yang sekarang
	fresh     bool      // percobaannya masih baru (trialNew)
	narrow    bool      // jalurnya pernah terbukti tidak memuat LanMinKbps
	lostSince time.Time // sejak kapan paket hilang di atas carried
	tryAfter  time.Time // LanMinKbps pernah gagal: tidak dicoba lagi sebelum ini

	Jam int // yang muat menurut antrean yang sedang tumbuh (wire.jammed), untuk observe berikutnya; 0 = tidak tumbuh
}

func newRateCtl(maxKbps int, lan bool, now time.Time) *RateCtl {
	return &RateCtl{Max: maxKbps, Cur: maxKbps, Lan: lan, lastChange: now}
}

// NewSmoothCtl = pengatur untuk mode Mulus: mulai dari SmoothStartKbps, bukan dari batas atas.
func NewSmoothCtl(maxKbps int, now time.Time) *RateCtl {
	return &RateCtl{Max: maxKbps, Cur: min(maxKbps, SmoothStartKbps), Smooth: true, lastChange: now}
}

// PathCtl = pengatur bitrate sebuah sesi menurut pilihan bitrate, mode, dan jalurnya sekarang.
func PathCtl(chosen int, mode string, p *PathState, now time.Time) *RateCtl {
	near := p.Lan(mode)
	smooth := SmoothFor(mode, near)
	mx := SessionMax(chosen, near, smooth)
	if smooth {
		return NewSmoothCtl(mx, now)
	}
	c := newRateCtl(mx, near && p.SameNet(), now)
	c.near = near && !p.SameNet()
	return c
}

// Floor = batas bawah penurunan otomatis; tidak pernah di atas batas atas sesi.
func (c *RateCtl) Floor() int {
	f := rateMinKbps
	switch {
	case c.Smooth:
		f = SmoothMinKbps
	case c.Lan:
		f = LanMinKbps
	}
	return min(f, c.Max)
}

// Observe dipanggil tiap detik. remb = estimasi bandwidth dari penerima (kbps, 0 = tidak ada),
// sent = yang benar-benar dikirim encoder detik terakhir (kbps), loss = fraksi paket hilang (0..1), full = jalurnya diduga
// penuh dari waktu tempuhnya, tanpa paket yang hilang (PathState.QueueLoss, CtlFull).
// Mengembalikan batas bitrate baru dan true bila berubah.
func (c *RateCtl) Observe(now time.Time, remb, sent int, loss float64, full bool) (int, bool) {
	// REMB hanya dipercaya bila baru saja TURUN: Chrome menurunkannya saat mendeteksi antrean, ke 85% dari yang DITERIMA
	// sedetik terakhir. Sesudah layar diam, atau di awal scroll, detik itu nyaris kosong, jadi sendatan kecil saja sudah
	// menjatuhkannya jauh di bawah lebar jalurnya. Bedanya terlihat sesudahnya: di jalur yang lega ia langsung naik lagi (±8%
	// per detik, atau ±90 kbps bila sudah besar), dan itu hanya estimasi yang belum menyusul. Yang terus jatuh, atau tertahan di
	// tempat jatuhnya = antreannya masih ada. Paket yang hilang membenarkannya tanpa menunggu itu.
	// Dengan perlakuan LAN Chrome tidak mengirimnya, karena paketnya bernomor; gantinya jam, antrean yang terukur dari laporannya.
	// Di atas 30 Mbps yang masih datang (dari sebelum paketnya bernomor) tidak dipakai: perkiraannya mulai dari 30 Mbps lalu
	// tertinggal jauh di bawah kiriman yang besar (AimdRateControl di libwebrtc).
	jam := c.Jam
	if c.Jam = 0; sent < RateIdleKbps {
		jam = 0
	}
	fast := (c.Lan || c.near) && c.Cur > AutoLANKbps
	if fast {
		remb = 0
	}
	if remb > 0 && c.remb > 0 && remb < c.remb*97/100 {
		c.rembFellAt, c.rembFell = now, remb
	}
	if remb > 0 {
		c.remb = remb
	}
	risen := remb > c.rembFell+min(c.rembFell/100, rembRisen)
	if c.rembFellAt.IsZero() || now.Sub(c.rembFellAt) >= rembTrust || (risen && loss < rateLossBad) {
		remb = 0
	}
	// layar diam: frame-frame nyaris kosong, paketnya kecil dan sedikit, jadi beberapa paket hilang sudah terbaca
	// sekian persen. Tidak ada yang perlu diturunkan juga, karena memang hampir tidak ada yang dikirim (dan restart
	// encoder untuk bitrate baru malah membuat gambar tersendat).
	if sent < RateIdleKbps {
		loss, full = 0, false
	}
	congested := loss >= rateLossBad || full || jam > 0 || (remb > 0 && sent >= RateIdleKbps && remb < sent*7/10)
	over := (loss >= rateLossBad || full || jam > 0) && c.unproven(sent)
	if !over {
		c.lostSince = time.Time{}
	} else if c.lostSince.IsZero() {
		c.lostSince = now
	}
	if congested {
		c.goodSince = time.Time{}
		if c.badSince.IsZero() {
			c.badSince = now
		}
		if over {
			return c.failTrial(now)
		}
		// Sebagian besar paketnya hilang: kirimannya jauh di atas lebar jalurnya, mis. 300 Mbps lewat switch 100 Mbit. Langsung ke
		// yang sampai, bukan turun 30% tiap 6 detik.
		flood := fast && loss >= rateFlood && now.Sub(c.badSince) >= rateFloodAfter && now.Sub(c.lastChange) >= rateFloodGap
		quick := flood || jam > 0 && now.Sub(c.lastChange) >= rateJamGap // antreannya tumbuh sekarang juga: jangan tunggu meluap
		if !quick && (now.Sub(c.badSince) < rateDownAfter || now.Sub(c.lastChange) < rateDownGap) {
			return c.Cur, false
		}
		// Dugaan dari RTT saja: antreannya bisa juga milik orang lain. Mode Tajam lewat internet karena itu turun satu langkah dulu,
		// dari batasnya dan bukan dari kiriman yang kebetulan kecil; lebih rendah dari itu hanya bila ada paket yang hilang.
		guess := full && loss < rateLossBad && remb == 0 && jam == 0
		sharp := guess && !c.Smooth && !c.near && !c.Lan
		var target int
		if !c.probeAt.IsZero() && now.Sub(c.probeAt) < rateProbeFail && c.prev < c.Cur {
			// baru saja naik lalu padat: kembali ke tingkat yang tadi lancar, dan tunggu lebih lama
			// sebelum mencoba naik lagi
			target = c.prev
			c.ceilFor = min(max(c.ceilFor*2, rateCeilFor), rateCeilMax)
		} else {
			base := c.Cur
			if sent > 0 && sent < base && !sharp {
				base = sent
			}
			target = base * 7 / 10
			if fast && loss >= rateFlood {
				target = min(target, int(float64(base)*(1-loss)*0.85))
			}
			if remb > 0 && remb*85/100 < target {
				target = remb * 85 / 100
			}
			if jam > 0 { // terukur, jadi tidak perlu ditebak
				target = jam
			}
			if c.ceilFor = max(c.ceilFor, rateCeilFor); !guess || now.Sub(c.lastChange) >= rateProbeFail {
				c.ceilFor = rateCeilFor // selain itu masih sisa antrean dari percobaan naik yang barusan gagal: jedanya tetap berlipat
			}
		}
		if top := min(LanMinKbps, c.Max); c.near && !c.narrow && target < top {
			// jalur dekat yang tadinya memuat LanMinKbps: berhenti dulu di sana, dan baru lebih rendah bila di sana pun tetap padat
			if c.Cur*9/10 > top {
				target = top
			} else if now.Sub(c.badSince) < rateDownGap {
				return c.Cur, false
			}
		}
		if sharp && c.guessed > 0 {
			target = max(target, c.guessed*7/10)
		}
		target = max(target, c.Floor())
		if target >= c.Cur*9/10 {
			return c.Cur, false
		}
		if !sharp {
			c.guessed = 0
		} else if c.guessed == 0 {
			c.guessed = c.Cur
		}
		c.lower(target, now)
		c.ceilRTT = guess
		return c.Cur, true
	}
	c.badSince = time.Time{}
	clean := rateLossClean
	if c.Smooth {
		clean = 0.02 // buffer penerima (DelayCtl) sudah menutup kehilangan kecil
	}
	if loss >= clean {
		c.goodSince = time.Time{}
		return c.Cur, false
	}
	if c.goodSince.IsZero() {
		c.goodSince = now
	}
	c.carry(sent)
	if c.restore {
		c.restore = false
		if back := c.guessed; back > c.Cur {
			c.prev, c.Cur, c.guessed = c.Cur, back, 0
			c.lastChange, c.goodSince, c.probeAt = now, now, now
			return c.Cur, true
		}
	}
	// naik hanya bila encoder memang memakai jatahnya (layar diam tidak perlu bitrate lebih)
	if c.Cur >= c.Max || sent < c.Cur*6/10 || now.Sub(c.goodSince) < rateUpAfter || now.Sub(c.lastChange) < rateUpGap {
		return c.Cur, false
	}
	next := min(c.Max, c.Cur*5/4)
	if c.ceil > 0 && now.Before(c.ceilUntil) {
		next = min(next, c.ceil*9/10)
	}
	if next <= c.Cur*21/20 { // kenaikan < 5% tidak sebanding dengan restart encoder
		return c.Cur, false
	}
	c.carried = c.proven()
	c.prev, c.Cur = c.Cur, next
	c.lastChange, c.goodSince, c.probeAt = now, now, now
	if c.Cur >= c.guessed {
		c.guessed = 0
	}
	c.rearm()
	return c.Cur, true
}

// lower menurunkan bitrate ke target, dan mengingat tingkat yang padat supaya tidak bolak-balik naik-turun (tiap perubahan =
// restart encoder).
func (c *RateCtl) lower(target int, now time.Time) {
	c.ceil, c.ceilUntil, c.ceilRTT = c.Cur, now.Add(c.ceilFor), false
	c.Cur, c.lastChange, c.badSince, c.lostSince, c.probeAt = target, now, time.Time{}, time.Time{}, time.Time{}
	if c.near && target < min(LanMinKbps, c.Max) {
		c.narrow, c.tryAfter = true, now.Add(max(c.ceilFor, trialAgain))
	}
	c.carried = min(c.carried, c.Cur)
	c.rearm()
}

// pathMoved: RTT yang tadi dianggap antrean sesi ini ternyata bukan (rttGuard): jalurnya yang lebih jauh, atau antrean orang lain
// yang sudah pergi. Tingkat yang hanya dituduh padat oleh RTT boleh dicoba lagi, dan mode Tajam langsung kembali ke sana.
func (c *RateCtl) pathMoved() {
	if c.ceilRTT {
		c.ceil, c.ceilFor, c.ceilRTT = 0, 0, false
		c.restore = c.guessed > 0
	}
}

// proven = tingkat yang terbukti muat.
func (c *RateCtl) proven() int {
	if c.Trial > 0 {
		return c.carried
	}
	return c.Cur
}

// unproven: kiriman sebesar ini belum terbukti muat di jalur dekat.
func (c *RateCtl) unproven(sent int) bool { return c.Trial > 0 && sent > c.carried }

// rearm: hitung lagi dari awal selama yang terbawa masih jauh di bawah tingkatnya.
func (c *RateCtl) rearm() {
	c.Trial, c.low = 0, 0
	if c.near && c.carried <= c.Cur*9/10 {
		c.Trial = trialSecs
	}
}

// carry mencatat satu detik yang bersih. Layar yang diam, atau yang mengirim tidak lebih dari yang sudah terbukti, tidak
// membuktikan apa pun.
func (c *RateCtl) carry(sent int) {
	if !c.unproven(sent) {
		return
	}
	if c.low == 0 || sent < c.low {
		c.low = sent
	}
	if c.Trial--; c.Trial <= trialSecs-trialNew {
		c.fresh = false
	}
	if c.Trial > 0 {
		return
	}
	c.carried = min(c.low, c.Cur)
	if c.rearm(); c.Trial == 0 && c.Cur >= LanMinKbps {
		c.narrow = false
	}
}

// failTrial: paket hilang selagi mengirim lebih dari yang terbukti muat. Percobaan yang baru, dan yang di jalur yang sudah
// ketahuan sempit, langsung dibatalkan; yang sudah lama membawa lalu lintas tidak boleh jatuh karena satu gangguan pendek.
func (c *RateCtl) failTrial(now time.Time) (int, bool) {
	wait := trialLate
	if c.fresh || c.narrow {
		wait = trialDown
	}
	if now.Sub(c.lostSince) < wait {
		return c.Cur, false
	}
	target := c.carried
	switch {
	case c.prev >= c.carried && c.prev < c.Cur: // kenaikan terakhirnya dulu
		target = c.prev
	case c.Cur*9/10 > LanMinKbps: // LanMinKbps sendiri belum tentu salah
		target = max(target, c.Cur*7/10, LanMinKbps)
	}
	if target = max(target, c.Floor()); target >= c.Cur {
		return c.Cur, false
	}
	c.ceilFor = min(max(c.ceilFor*2, trialAgain), rateCeilMax)
	c.lower(target, now)
	return c.Cur, true
}

// try: mulai dari kbps sebagai percobaan; yang terbukti hanya tingkat di pengatur was.
func (c *RateCtl) try(kbps int, was *RateCtl) {
	c.Cur, c.carried, c.prev = kbps, was.proven(), was.proven()
	c.fresh, c.narrow = true, false
	c.rearm()
}

// lanMaxRTT: di atas ini jalurnya tidak lagi secepat LAN, walau alamatnya privat (VPN, jaringan antar-gedung, Wi-Fi
// yang padat). LAN kabel ±1 ms, Wi-Fi yang sehat beberapa ms. Dinilai terus oleh PathJudge (pathclass.go).
const lanMaxRTT = 15 * time.Millisecond

// CanLower: kiriman sekarang masih di atas batas bawahnya, jadi jaringan yang padat masih bisa dijawab dengan menurunkan
// bitrate. Mode Mulus punya caranya sendiri (rttGuard, DupCtl). Di jalur dekat yang bukan jaringan yang sama, percobaan yang
// baru dilepas bila jalurnya penuh (full, PathJudge): RTT yang naik sedikit atau sebentar biasanya lalu lintas orang lain atau
// Wi-Fi yang ramai. Sesudahnya RTT yang tetap tinggi di LanMinKbps berarti jalurnya memang tidak lagi dekat, bukan alasan untuk
// turun sampai batas bawahnya, kecuali jalurnya sudah ketahuan sempit, jadi antreannya buatan sesi ini sendiri.
func (c *RateCtl) CanLower(sent int, full bool) bool {
	switch kbps := min(c.Cur, sent); {
	case c.Smooth:
		return false
	case c.unproven(kbps) && (c.fresh && full || c.narrow):
		return true
	case c.near && !c.narrow:
		return kbps*9/10 > min(LanMinKbps, c.Max)
	default:
		return kbps*9/10 > c.Floor()
	}
}

// Repath: perlakuan sesi berganti di tengah jalan; next = pengatur baru menurut perlakuan itu. Pengatur lama diteruskan
// bila batasnya tidak berubah (mode atau bitrate dipilih sendiri). Bitrate-nya tidak melonjak: RTT yang rendah
// bukan bukti jalurnya lebar, jadi mulai dari tingkat yang sekarang lancar (paling rendah batas bawah yang baru), dan
// tingkat yang terbukti padat tetap diingat. Di jalur dekat yang bukan jaringan yang sama, LanMinKbps dicoba dulu, kecuali
// tingkat setinggi itu baru saja terbukti padat.
func (c *RateCtl) Repath(next *RateCtl) *RateCtl {
	if next.Max == c.Max && next.Smooth == c.Smooth && next.Lan == c.Lan && next.near == c.near {
		return c
	}
	next.Cur = max(min(next.Cur, c.Cur), next.Floor())
	next.ceil, next.ceilUntil, next.ceilFor, next.ceilRTT = c.ceil, c.ceilUntil, c.ceilFor, c.ceilRTT
	next.carried, next.narrow, next.tryAfter = next.Cur, c.narrow, c.tryAfter
	if top := min(LanMinKbps, next.Max); next.near && next.Cur < top {
		now := next.lastChange
		full := c.ceil > 0 && now.Before(c.ceilUntil) && LanMinKbps > c.ceil*9/10
		if full || now.Before(c.tryAfter) {
			next.narrow = now.Before(c.tryAfter) // batas dari perlakuan internet saja bukan bukti jalurnya sempit
		} else {
			next.try(top, c)
		}
	}
	return next
}

// Repick: bitrate atau mode diganti dari menu sesi; next = pengatur baru menurut pilihan itu, dan mulai dari pilihan itu. Di
// jalur dekat yang bukan jaringan yang sama, lonjakannya juga percobaan.
func (c *RateCtl) Repick(next *RateCtl) *RateCtl {
	next.carried, next.narrow, next.tryAfter = next.Cur, c.narrow, c.tryAfter
	if next.near && next.Cur >= LanMinKbps && next.Cur > c.proven() {
		next.try(next.Cur, c)
	}
	return next
}

// ---------- mode Mulus: paket hilang yang sebenarnya, dan buffer penerima ----------

// StreamCtl = keadaan satu aliran video yang dipakai penulis RTP (rtpExt) dan rateLoop bersama.
type StreamCtl struct {
	d    atomic.Uint32 // batas buffer penerima, satuan 10 ms: min<<16 | max
	Dup  atomic.Bool   // kirim salinan setiap paket
	Flow atomic.Bool   // kirimannya diukur dan dijatah wire (mode Otomatis lewat internet, flowctl.go)
	Wire *wire
	Pace *pacer // meratakan paket satu gambar (sendpace.go); nil = tidak

	stamp atomic.Pointer[FrameStamp]
}

// FrameStamp = cap waktu RTP sebuah gambar, dan kapan gambar itu tampil di layar PC ini (WireClock). Dari satu pasangan pengontrol bisa
// menghitung berapa lama tiap gambar di jalan: cap waktu gambar lainnya berjarak sama dengan waktu tampilnya.
type FrameStamp struct {
	TS uint32
	At time.Duration
}

// FrameAt = kapan gambar yang sedang ditulis ke para penonton tampil di layar PC ini (WireClock, ns); 0 = tidak diketahui.
var FrameAt atomic.Int64

// Stamp = gambar terakhir yang waktunya diketahui; nil = belum ada.
func (s *StreamCtl) Stamp() *FrameStamp {
	if s == nil {
		return nil
	}
	return s.stamp.Load()
}

func (s *StreamCtl) mark(ts uint32) {
	if s == nil {
		return
	}
	at := time.Duration(FrameAt.Load())
	if at == 0 {
		s.stamp.Store(nil)
	} else if p := s.stamp.Load(); p == nil || p.TS != ts {
		s.stamp.Store(&FrameStamp{ts, at})
	}
}

// DupOn: setiap paket dikirim dua kali (DupFactory). Aman dipanggil pada nil.
func (s *StreamCtl) DupOn() bool { return s != nil && s.Dup.Load() }

// Skip: jalur baru untuk sesi yang jalurnya mati baru saja terbukti (wire.skip).
func (s *StreamCtl) Skip() {
	if s != nil {
		s.Wire.skip()
	}
}

func (s *StreamCtl) SetDelay(mn, mx uint16) { s.d.Store(uint32(mn)<<16 | uint32(mx)) }

func (s *StreamCtl) Delay() (mn, mx uint16) {
	if s == nil {
		return 0, 0
	}
	v := s.d.Load()
	return uint16(v >> 16), uint16(v)
}

// RegisterVideoRTX mendaftarkan jalur kirim ulang terpisah (RTX) untuk codec video dengan payload type pt. Tanpa itu paket
// yang dikirim ulang memakai nomor urut aslinya dan dihitung "diterima" di laporan RTCP: jalur yang kehilangan belasan
// persen terbaca nyaris 0, dan bitrate tidak pernah turun. Dengan RTX, "fraction lost" = paket yang benar-benar hilang.
// (Menghitung permintaan kirim ulang / NACK bukan gantinya: paket yang hanya datang tidak berurutan ikut diminta.)
func RegisterVideoRTX(m *webrtc.MediaEngine, pt webrtc.PayloadType) error {
	return m.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeRTX, ClockRate: 90000, SDPFmtpLine: fmt.Sprintf("apt=%d", pt)},
		PayloadType:        pt + 10,
	}, webrtc.RTPCodecTypeVideo)
}

// LossWindow = fraksi paket yang benar-benar hilang beberapa detik terakhir, dari hitungan kumulatif di laporan RTCP.
// "Fraction lost" satu laporan terlalu goyang untuk itu: paket yang datang sedikit terlambat (tidak berurutan, atau
// salinannya menyusul 20 ms kemudian) terhitung hilang di laporan ini dan baru dikoreksi di laporan berikutnya.
type LossWindow struct {
	at   []time.Time
	seq  []uint32
	lost []int32
}

const lossSpan = 5 * time.Second

func (l *LossWindow) Observe(now time.Time, seq uint32, lost int32) float64 {
	if seq != 0 { // 0 = belum ada laporan
		l.at, l.seq, l.lost = append(l.at, now), append(l.seq, seq), append(l.lost, lost)
	}
	for len(l.at) > 2 && now.Sub(l.at[1]) >= lossSpan {
		l.at, l.seq, l.lost = l.at[1:], l.seq[1:], l.lost[1:]
	}
	if len(l.at) < 2 {
		return 0
	}
	n := len(l.at) - 1
	sent := int32(l.seq[n] - l.seq[0])
	if sent <= 0 {
		return 0
	}
	return min(1, max(0, float64(l.lost[n]-l.lost[0])/float64(sent)))
}

// DelayCtl memilih buffer minimum penerima di mode Mulus. Tanpa buffer, setiap paket hilang = gambar berhenti selama
// satu perjalanan bolak-balik. Dengan buffer sedikit di atas RTT, kiriman ulangnya datang sebelum giliran tampil.
// Jalur bersih: buffer kecil, supaya mouse tetap terasa cepat.
type DelayCtl struct {
	cur   uint16 // satuan 10 ms
	clean time.Time
}

const (
	delayCleanLoss = 0.005            // di bawah ini jalur dianggap bersih
	delayHold      = 20 * time.Second // bersih selama ini baru buffer dikecilkan
	delayBase      = 2                // 20 ms: meratakan jitter saja
	delayMin       = 6                // 60 ms
	delayMax       = 20               // 200 ms
)

func (d *DelayCtl) Observe(now time.Time, loss float64, rtt time.Duration) (mn, mx uint16) {
	if loss >= delayCleanLoss {
		d.clean = time.Time{}
		want := uint16(min(max((rtt*3/2+30*time.Millisecond)/(10*time.Millisecond), delayMin), delayMax))
		if want > d.cur || d.cur > want+3 { // turun hanya bila jauh, supaya tidak goyang tiap detik
			d.cur = want
		}
	} else {
		if d.clean.IsZero() {
			d.clean = now
		}
		if d.cur < delayBase || now.Sub(d.clean) >= delayHold {
			d.cur = delayBase
		}
	}
	return d.cur, max(PlayoutNetDelay, d.cur+10)
}

// rttGuard mengenali jalur yang mulai penuh dari waktu tempuhnya: sebelum paket hilang, antrean di router membuat RTT naik di
// atas patokannya (RTT tanpa antrean). Dipakai lewat PathState.QueueLoss.
//
// RTT yang naik juga bisa berarti jalurnya memang menjadi lebih jauh (Tailscale jatuh ke relay-nya, ponsel pindah menara).
// Bedanya: antrean buatan sendiri mengikuti kiriman sendiri. Karena itu patokannya baru naik
//   - bila RTT-nya tetap di tempat walau kirimannya sudah jauh berkurang, tanpa paket yang hilang. Bila sebelum itu RTT-nya
//     tumbuh berangsur, seperti antrean, buktinya harus dua kali: kiriman yang kebetulan pas selebar jalurnya juga membuat
//     antrean sendiri diam di tempat, tetapi tidak di dua tingkat; atau
//   - sesudah rttForget, supaya tidak ada yang tertahan selamanya: kenaikan bitrate berikutnya yang mengujinya.
//
// Patokan baru itu sah sesudah sesi mengirim lebih banyak tanpa RTT-nya ikut naik. Kalau ikut naik, antreannya ternyata buatan
// sendiri, dan patokan yang lama berlaku lagi.
type rttGuard struct {
	base  time.Duration // patokan
	prior time.Duration // patokan sebelum dinaikkan, selama yang baru belum sah; 0 = tidak ada
	rate  int           // kiriman (kbps) saat patokannya dinaikkan
	proof int           // detik mengirim lebih dari rate tanpa RTT ikut naik

	high  int             // detik berturut-turut RTT di atas patokan
	full  int             // ... dan di atas rttFull
	last  []time.Duration // RTT selama itu, paling banyak rttSteady
	sent  []int           // kiriman beberapa detik terakhir, paling banyak rttSteady
	first time.Duration   // RTT saat high mulai
	grew  bool            // sejak itu RTT terus tumbuh, atau paketnya hilang: antrean, bukan jalur yang lebih jauh
	top   int             // kiriman terbesar selama high, juga sedetik sebelumnya
	level time.Duration   // RTT saat kirimannya masih sebesar itu
	flat  int             // detik berturut-turut kirimannya jauh di bawah top, tetapi RTT tetap di level
	still int             // berapa kali itu sudah bertahan rttSettled selagi grew
}

const (
	rttJitter  = 16 * time.Millisecond // selisih sekecil ini bukan antrean: jam Windows bisa maju per 15,6 ms
	rttSteady  = 8                     // detik: RTT yang terus di atas patokan selama ini = antrean, bukan jitter (diukur tiap 2 detik)
	rttLong    = 3                     // detik: RTT yang melonjak selama ini = padat; satu dua ukuran yang tinggi biasa di Wi-Fi dan seluler
	rttSettled = 6                     // detik: RTT yang tidak ikut turun selama ini sesudah kirimannya berkurang = bukan antrean sendiri
	rttOthers  = 4                     // detik: ... dan bila RTT-nya lalu turun sendiri, sudah cukup selama ini
	rttForget  = 60                    // detik: RTT yang selama ini di atas patokan tidak boleh lagi menahan bitrate tanpa diuji
)

// rttOver = RTT tertinggi yang masih dianggap jitter di atas patokan base.
func rttOver(base time.Duration) time.Duration { return base*13/10 + rttJitter }

// observe dipanggil tiap detik. sent = kiriman detik itu. RTT yang bertahan di atas patokan menahan kenaikan bitrate (out = paket
// hilang untuk RateCtl), yang melonjak berarti jalurnya penuh (full). moved = jalurnya ternyata menjadi lebih jauh, atau antreannya
// ternyata bukan dari sesi ini, atau perlu diuji lagi: batas yang dibuat oleh RTT saja tidak berlaku lagi.
func (g *rttGuard) observe(rtt time.Duration, sent int, loss float64) (out float64, full, moved bool) {
	if rtt <= 0 {
		return loss, false, false
	}
	g.sent = append(g.sent, sent)
	g.sent = g.sent[max(0, len(g.sent)-rttSteady):]
	more := g.prior > 0 && sent > g.rate*11/10                                 // patokan yang baru sedang diuji
	if g.prior > 0 && rtt <= rttOver(g.prior) || more && loss >= rateLossBad { // turun sendiri, atau jalurnya penuh: yang lama benar
		g.base, g.prior = g.prior, 0
	}
	if g.base == 0 || rtt < g.base {
		g.base = rtt
	}
	if rtt <= rttOver(g.base) {
		// turun sendiri, padahal tadi tidak ikut turun waktu kirimannya berkurang: antreannya milik orang lain
		moved = g.high > 0 && (g.still > 0 || g.flat >= rttOthers)
		g.high, g.full, g.last = 0, 0, nil
		if more {
			if g.proof++; g.proof >= rttSettled {
				g.prior = 0
			}
		}
		return loss, false, moved
	}

	if g.full++; rtt <= rttFull(g.base) {
		g.full = 0
	}
	g.last = append(g.last, rtt)
	g.last = g.last[max(0, len(g.last)-rttSteady):]
	if g.high++; g.high == 1 {
		g.top, g.first, g.level, g.flat, g.still, g.grew = slices.Max(g.sent[max(0, len(g.sent)-2):]), rtt, rtt, 0, 0, false
	}
	g.grew = g.grew || rtt > rttOver(g.first) || loss >= rateLossBad
	switch {
	case loss >= dupLoss || sent > g.top*3/4:
		g.top, g.level, g.flat = max(g.top, sent), rtt, 0
	case rtt > rttOver(g.level) || rtt < g.level-(g.level-g.base)/4: // masih mengikuti kirimannya
		g.level, g.flat, g.still = rtt, 0, 0
	default:
		if g.flat++; g.flat == rttSettled && g.grew && g.still == 0 {
			g.top, g.level, g.flat, g.still = slices.Max(g.sent[len(g.sent)-rttSettled:]), rtt, 0, 1
		}
	}
	if loss >= rateLossBad {
		g.still = 0
	}
	if more && (g.high >= rttSteady || g.full >= rttLong) {
		g.base, g.prior = g.prior, 0 // ikut naik begitu mengirim lebih banyak
	}
	if g.flat >= rttSettled || g.high >= rttForget {
		if g.prior == 0 {
			g.prior = g.base
		}
		g.base, g.rate, g.proof = slices.Min(g.last), slices.Max(g.sent), 0
		g.high, g.full, g.last = 0, 0, nil
		return loss, false, true
	}
	// selagi antreannya surut, penurunan yang barusan sedang bekerja: jangan turun lagi
	falling := rtt <= slices.Max(g.last)*3/4
	if g.high >= rttSteady || g.full >= rttLong {
		out = max(loss, 0.03)
	}
	return max(out, loss), g.full >= rttLong && !falling, false
}

// rttFull: RTT di atas ini berarti antreannya sudah panjang.
func rttFull(base time.Duration) time.Duration { return base*2 + 80*time.Millisecond }

// DupCtl memutuskan kapan setiap paket video dikirim dua kali. Di jalur yang membuang paket secara acak (Wi-Fi, seluler)
// menunggu kiriman ulang = gambar berhenti satu RTT atau lebih, beberapa kali per detik; dengan salinan, gambar hanya
// tertahan bila keduanya hilang. Bitrate mode Mulus kecil, jadi dua kali lipatnya tetap jauh di bawah mode Tajam.
// Kalau paket tetap banyak hilang selagi salinan menyala, jalurnya penuh: salinan dimatikan dan lama tidak dicoba lagi.
type DupCtl struct {
	On       bool
	since    time.Time // sejak kapan keadaan sekarang
	bad      time.Time // sejak kapan paket terus hilang
	notUntil time.Time
	rtt      time.Duration // RTT sebelum salinan menyala
}

const (
	dupLoss  = 0.02            // paket hilang di atas ini = salinan berguna
	DupFull  = 0.06            // masih hilang sebanyak ini dengan salinan = jalur penuh
	dupAfter = 3 * time.Second // bertahan selama ini baru bertindak
	dupHold  = 3 * time.Minute // sesudah itu dimatikan sebentar untuk melihat apakah jalurnya sudah bersih
	dupBan   = 5 * time.Minute
	dupGap   = 20 * time.Millisecond // jarak paket asli dan salinannya: paket biasanya hilang berombongan
)

// Idle: layar diam (RateIdleKbps). Paketnya terlalu sedikit untuk dinilai (satu yang hilang dari lima = 20%), jadi keputusan
// ditunda: kalau tidak, salinan bisa dilarang dupBan tepat sebelum video diputar. Pengirim menyalakan salinan sendiri selama itu.
func (c *DupCtl) Idle(now time.Time) {
	c.bad = time.Time{}
	c.since = c.since.Add(time.Second)
}

// kbps = batas bitrate sekarang: di atas titik awal mode Mulus, paket hilang lebih dulu dijawab dengan menurunkan bitrate.
func (c *DupCtl) Observe(now time.Time, loss float64, rtt time.Duration, kbps int) bool {
	limit := dupLoss
	if c.On {
		limit = DupFull
	}
	queued := c.On && c.rtt > 0 && rtt > c.rtt*2+50*time.Millisecond // antrean menumpuk: jalurnya tidak muat
	if !queued && (loss < limit || (!c.On && kbps > SmoothStartKbps)) {
		c.bad = time.Time{}
	} else if c.bad.IsZero() {
		c.bad = now
	}
	stuck := !c.bad.IsZero() && now.Sub(c.bad) >= dupAfter
	switch {
	case c.On && stuck:
		c.On, c.since, c.bad, c.notUntil = false, now, time.Time{}, now.Add(dupBan)
	case c.On && now.Sub(c.since) >= dupHold:
		c.On, c.since, c.bad = false, now, time.Time{}
	case !c.On && stuck && !now.Before(c.notUntil):
		c.On, c.since, c.bad, c.rtt = true, now, time.Time{}, rtt
	}
	return c.On
}

// DupFactory mengirim salinan paket video selama StreamCtl.DupOn. Harus didaftarkan PALING DULU (paling dekat ke SRTP):
// salinannya persis sama dengan aslinya, jadi penerima membuang yang dobel lewat perlindungan replay SRTP, dan penghitung
// laporan serta penyimpan kirim ulang di lapisan atas tidak melihatnya.
type DupFactory struct{ Stream func(ssrc uint32) *StreamCtl }

func (f DupFactory) NewInterceptor(string) (interceptor.Interceptor, error) {
	return &dupSender{stream: f.Stream}, nil
}

type dupSender struct {
	interceptor.NoOp
	stream func(ssrc uint32) *StreamCtl
}

func (x *dupSender) BindLocalStream(info *interceptor.StreamInfo, w interceptor.RTPWriter) interceptor.RTPWriter {
	ssrc := info.SSRC
	out := wireOut{next: w, ssrc: ssrc, rtx: info.SSRCRetransmission, pt: info.PayloadTypeRetransmission}
	for _, e := range info.RTPHeaderExtensions {
		if e.URI == TransportCCURI {
			out.id = uint8(e.ID)
		}
	}
	var last atomic.Uint32
	return interceptor.RTPWriterFunc(func(h *rtp.Header, payload []byte, a interceptor.Attributes) (int, error) {
		sc := x.stream(ssrc)
		if sc == nil {
			return w.Write(h, payload, a)
		}
		// Kiriman ulang dijatah, dan tidak ikut mengantre di pacer: penerimanya sedang menunggu, dan isinya milik penyimpannya.
		// Tanpa RTX nomornya (SSRC) sama dengan gambarnya, dan hanya urutannya yang mundur.
		if h.SSRC != ssrc || !newer(&last, h.SequenceNumber) {
			if sc.Wire == nil {
				return w.Write(h, payload, a)
			}
			return sc.Wire.write(h, payload, false, out)
		}
		if sc.Wire != nil && sc.Flow.Load() {
			// sc yang sudah ditemukan dipakai terus: paketnya bisa keluar sesudah sesinya dihapus dari videoStreams
			return sc.Pace.write(h, payload, interceptor.RTPWriterFunc(func(h *rtp.Header, payload []byte, _ interceptor.Attributes) (int, error) {
				return sc.Wire.write(h, payload, true, out)
			}))
		}
		if sc.Dup.Load() {
			h2, p2 := h.Clone(), append([]byte(nil), payload...)
			time.AfterFunc(dupGap, func() { w.Write(&h2, p2, nil) })
		}
		return sc.Pace.write(h, payload, w)
	})
}

// newer: nomor urut seq lebih baru dari yang terakhir, yang lalu dicatat (bit ke-17: sudah ada yang dicatat).
func newer(last *atomic.Uint32, seq uint16) bool {
	if l := last.Load(); l != 0 && int16(seq-uint16(l)) <= 0 {
		return false
	}
	last.Store(1<<16 | uint32(seq))
	return true
}

// ---------- ekstensi RTP video ----------

const (
	PlayoutDelayURI = "http://www.webrtc.org/experiments/rtp-hdrext/playout-delay"
	AbsSendTimeURI  = "http://www.webrtc.org/experiments/rtp-hdrext/abs-send-time"
)

// RtpExtFactory menempelkan dua ekstensi ke setiap paket video:
//   - playout-delay (min dan max per sesi): di LAN 0 = frame langsung tampil tanpa buffer (seperti layanan cloud
//     gaming); di jalur internet max 100 ms supaya Chrome boleh menyangga sedikit untuk meratakan jitter, alih-alih
//     tersendat. Mode Mulus memakai min juga (DelayCtl): paket hilang sempat dikirim ulang sebelum gilirannya tampil;
//   - abs-send-time: waktu kirim, bahan Chrome menghitung estimasi bandwidth (REMB) yang dipakai RateCtl.
type RtpExtFactory struct {
	Stream func(ssrc uint32) *StreamCtl // nil = tanpa buffer
}

func (f RtpExtFactory) NewInterceptor(string) (interceptor.Interceptor, error) {
	return &rtpExt{f: f}, nil
}

type rtpExt struct {
	interceptor.NoOp
	f RtpExtFactory
}

func (x *rtpExt) BindLocalStream(info *interceptor.StreamInfo, w interceptor.RTPWriter) interceptor.RTPWriter {
	if len(info.MimeType) < 6 || (info.MimeType[:6] != "video/" && info.MimeType[:6] != "VIDEO/") {
		return w
	}
	var pd, ast uint8
	for _, e := range info.RTPHeaderExtensions {
		switch e.URI {
		case PlayoutDelayURI:
			pd = uint8(e.ID)
		case AbsSendTimeURI:
			ast = uint8(e.ID)
		}
	}
	if pd == 0 && ast == 0 {
		return w
	}
	ssrc := info.SSRC
	return interceptor.RTPWriterFunc(func(h *rtp.Header, payload []byte, a interceptor.Attributes) (int, error) {
		var sc *StreamCtl
		if x.f.Stream != nil {
			sc = x.f.Stream(ssrc)
			sc.mark(h.Timestamp)
		}
		if pd != 0 {
			mn, mx := sc.Delay()
			if b, err := (rtp.PlayoutDelayExtension{MinDelay: mn, MaxDelay: mx}).Marshal(); err == nil {
				h.SetExtension(pd, b)
			}
		}
		if ast != 0 {
			if b, err := rtp.NewAbsSendTimeExtension(time.Now()).Marshal(); err == nil {
				h.SetExtension(ast, b)
			}
		}
		return w.Write(h, payload, a)
	})
}

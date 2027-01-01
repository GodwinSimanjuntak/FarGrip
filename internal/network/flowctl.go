package network

// Bitrate mode Otomatis lewat internet (BUG-62). Batasnya milik jaringan, dan hanya paket yang benar-benar dikirim yang boleh
// bersaksi (wire.go): batas turun hanya bila yang dikirim terbukti tidak sampai, dan naik hanya ke sebagian dari yang baru saja
// terbawa tanpa terputus, cukup lama untuk menghabiskan jatah sembur pembatas penyedia. Yang diuji isian dan bukan gambarnya,
// sebisanya selagi layarnya diam. Detik yang sepi, laporan yang tidak datang, dan perkiraan tidak membuktikan apa pun. fps tidak
// ikut diputuskan di sini.

import (
	"fmt"
	"math"
	"slices"
	"time"
)

const (
	FlowStart  = 4000 // awal di jalur langsung (kbps gambar)
	flowNext   = 12000
	flowFloor  = 600
	RelayStart = 2000
	relayCeil  = 4000

	flowBatch  = 10                    // selang ramai (100 ms) yang dinilai bersama; dikumpulkan melewati jeda, jadi scroll pendek ikut bersaksi
	flowUse    = 0.5                   // selang yang memakai sebagian ini dari batasnya boleh bersaksi tentang jalur yang penuh ...
	flowFull   = 0.7                   // ... dan sebagian ini, bahwa batasnya menahan gambar
	flowTell   = 1000                  // kbps: gambar sekecil ini pun, bila batasnya jauh lebih tinggi
	flowLoss   = 0.15                  // kehilangan sebesar ini, paling sedikit flowLost paket
	flowLost   = 15                    //
	flowQueue  = 80 * time.Millisecond // antrean sepanjang ini, asalkan juga tumbuh atau kirimannya tidak sampai
	flowGrow   = 25 * time.Millisecond // tumbuh per detik
	flowArrive = 0.92                  // yang sampai dibanding yang dikirim
	flowSevere = 0.7
	flowHeld   = 20   // detik penuh yang baik: tingkat ini terbukti
	flowSame   = 0.75 // kehilangan yang tinggal sebagian ini sesudah turun bukan kehilangan acak
	FlowTick   = 100 * time.Millisecond
	flowForget = time.Minute // batch buruk yang selama ini tidak berlanjut dilupakan
	flowFit    = 0.85        // batas sesudah turun, dibanding yang sampai

	flowGap     = 6 * time.Second // jeda antar-perubahan sebelum turun lagi; berlipat bila beruntun
	flowGapMax  = 48 * time.Second
	flowVerdict = 5 * time.Second // sesudah turun selama ini: menolong, atau dikembalikan
	flowExcuse  = 10 * time.Minute

	askHold  = 7 * time.Second  // ujiannya selama ini tanpa terputus ...
	askTrust = 0.7              // ... dan naiknya hanya ke sebagian ini dari yang terbawa: cukup untuk jatah sembur 3 detik
	askRun   = 5 * time.Second  // gambar yang ramai terus selama ini tidak menunggu layarnya diam
	askFit   = 0.9              // batas sesudah ujiannya mengukur lebar jalurnya
	askProbe = 10 * time.Second // selama ini sesudah mulai, atau sampai ujian pertama, awalnya masih percobaan
	askNext  = 3 * time.Second  // jeda sesudah naik
	askRest  = 3 * time.Second  // jalurnya pulih dulu selama ini sebelum naik ke yang terukur
	askCut   = 15 * time.Second // jeda sesudah turun; empat kali lipat tiap kali turun lagi dalam askCalm
	askCalm  = 3 * time.Minute
	askBusy  = 2 * time.Minute  // sesudah gagal, gambar yang ramai terus tidak diganggu lagi selama ini ...
	askLong  = 10 * time.Minute // ... dan selama ini bila bitrate-nya sudah lumayan
	askMost  = 400000           // kbps
	askLuck  = 1.75             // yang hilang acak, dari belasan paket saja, kebetulan sering sebanyak sekian kali biasanya
	askFell  = 10 * time.Minute // dua kali turun dari atas awalnya dalam waktu ini: tidak diuji lagi dulu, karena di jalur yang lebarnya berganti-ganti tiap kenaikan ditarik lagi

	gustSpan = 3 * time.Minute // dua rombongan kehilangan dalam waktu ini (Wi-Fi yang lemah): paling tinggi flowNext, karena makin tinggi bitrate-nya makin lama tiap rombongan membekukan gambarnya
	gustOne  = 5 * time.Second // yang sedekat ini satu rombongan

	// Di jalur yang jauh kiriman ulang datang sesudah gambarnya seharusnya tampil, jadi tiap paket yang hilang terlihat sebagai
	// sendatan selama satu RTT. Yang dibatasi karena itu paket hilang per detik: 0,2 sama dengan 4 Mbps yang kehilangan 0,05%.
	farTrip = 110 * time.Millisecond // penyangga penerima paling banyak 100 ms
	farLost = 0.2
	farKeep = 0.7 // hitungannya memudar sebanyak ini tiap menit

	dripLoss  = 0.04  // kehilangan sekecil ini yang tidak berhenti juga diuji: hilang di tingkat yang lebih rendah = jalurnya penuh
	dripRise  = 0.015 // ... dan sekecil ini sesudah naik
	dripBatch = 6

	flowBack = time.Minute // pengontrol yang tidak bisa diuji: tenang selama ini di bawah awal, kembali ke awal; berlipat bila gagal
)

// askWaits = jeda sesudah ujian yang gagal: yang pertama diulang sebentar lagi, karena jalurnya bisa saja sedang terganggu. Kalau
// lebarnya terukur sama, memang selebar itu.
var askWaits = []time.Duration{45 * time.Second, 2 * time.Minute, 2 * time.Minute, 10 * time.Minute, 20 * time.Minute, 40 * time.Minute, time.Hour}

// flopWaits = jeda sesudah kenaikan yang ternyata tidak muat.
var flopWaits = []time.Duration{time.Minute, 2 * time.Minute, 10 * time.Minute, 20 * time.Minute, 40 * time.Minute, time.Hour}

func waitOf(list []time.Duration, n int) time.Duration { return list[min(n, len(list)-1)] }

// FlowLevels = awal dan batas atas satu sesi. chosen = pilihan bitrate di menu (0 = Otomatis), top = yang masih berguna untuk
// gambarnya (PictureKbps).
func FlowLevels(chosen, top int, relay bool) (start, ceil int) {
	start, ceil = FlowStart, max(top, FlowStart)
	if relay {
		start, ceil = RelayStart, relayCeil
	}
	if chosen > 0 {
		ceil = chosen
	}
	return min(start, ceil), ceil
}

// flowSum = beberapa selang yang dinilai bersama.
type flowSum struct {
	n, enc, own  int
	knownB, gotB int
	once, lost   int
	grow         time.Duration
	lastN        int64
	last         time.Duration
	lows         [3]time.Duration // tiga waktu tempuh terakhir
}

func (f *flowSum) add(s wireSum) {
	if s.timed {
		if f.n > 0 && s.n == f.lastN+1 {
			f.grow += s.transit - f.last
		}
		if f.n == 0 {
			f.lows = [3]time.Duration{s.transit, s.transit, s.transit}
		}
		f.lastN, f.last, f.lows[f.n%3] = s.n, s.transit, s.transit
	}
	f.n++
	f.enc, f.own = f.enc+s.enc, f.own+s.own
	f.knownB, f.gotB, f.once, f.lost = f.knownB+s.knownB, f.gotB+s.gotB, f.once+s.once, f.lost+s.lost
}

func (f *flowSum) low() time.Duration { return min(f.lows[0], f.lows[1], f.lows[2]) }

func (f *flowSum) loss() float64 { return float64(f.lost) / float64(max(1, f.once)) }

// kbps = byte sebanyak b selama selang yang dijumlahkan.
func (f *flowSum) kbps(b int) float64 {
	return float64(b) * 8 / 1000 / (float64(max(1, f.n)) * wireSlot.Seconds())
}

// arrive = yang sampai per waktu dibanding yang dikirim per waktu: hilang, atau tertahan di antrean yang tumbuh.
func (f *flowSum) arrive() float64 {
	span := float64(f.n) * wireSlot.Seconds()
	return float64(f.gotB) / float64(max(1, f.knownB)) * span / (span + max(0, f.grow.Seconds()))
}

type FlowCtl struct {
	w                  *wire
	Limit, Start, Ceil int
	Ratio              float64 // gambar dibanding seluruh paketnya
	changed            time.Duration
	Why                string // alasan perubahan terakhir, untuk log

	// waktu tempuh terendah satu sampai dua menit terakhir
	lowNow, lowOld time.Duration
	lowAt          time.Duration
	recent         []time.Duration // waktu tempuh 20 selang terakhir

	batch   flowSum
	points  int // 2 per batch buruk, 3 bila parah; 6 = turun
	gots    []float64
	badRate float64
	lastBad time.Duration
	stands  int // batch berturut-turut dengan antrean yang hanya diam di tempat
	standAt time.Duration
	drips   int // batch berturut-turut yang kehilangan sedikit
	drip    flowSum
	dripTil time.Duration
	dripFor time.Duration

	cutAt   time.Duration
	cuts    int // turun lagi sebanyak ini, masing-masing tidak lama sesudah yang sebelumnya
	gap     time.Duration
	Undo    *flowUndo
	foreign time.Duration // antrean bukan buatan kita sampai saat ini
	forFor  time.Duration
	lossOK  float64 // kehilangan sebesar ini tidak berkurang dengan mengirim lebih sedikit ...
	lossTil time.Duration
	mendTil time.Duration // sampai saat ini yang hilang acak ditutup paket cadangan (FecCtl.excuse), jadi tidak membatasi gambarnya
	leakTil time.Duration // paketnya barusan hilang karena jalurnya penuh, bukan acak

	// ujian
	flowKnown
	next   int // batas yang terukur muat, dipasang saat nextAt
	nextAt time.Duration
	goal   int
	Pad    int           // kbps: ujiannya paling banyak mengirim sebanyak ini; 0 = askMost
	hunger int           // selang yang ditahan batasnya sejak batasnya berganti atau diuji
	shown  float64       // kbit gambar sejak itu
	run    time.Duration // ramai tanpa terputus selama ini
	busyAt time.Duration
	loss0  float64 // kehilangan yang biasa
	skew   float64 // ukuran ujian yang sedang berjalan dikali ini (ask)

	// Naiknya masih percobaan sampai gambar yang tidak terputus pernah terbawa: sampai saat itu dua laporan buruk cukup untuk
	// menariknya.
	loose  bool
	prev   int     // batas sebelum naik; 0 = sesudahnya pernah turun
	before float64 // kehilangan sebelum naik
	trial  flowSum
	bad    int
	hard   bool // jalurnya ambruk
	flops  int

	fell     [2]time.Duration // dua kali terakhir turun dari atas awalnya, yang lama dulu; 0 = belum pernah
	gusts    []time.Duration  // rombongan kehilangan dalam gustSpan terakhir, di luar ujian
	few      float64          // paket yang hilang di luar rombongan dan ujian yang gagal ...
	of       float64          // ... dari sebanyak ini
	fadeAt   time.Duration
	back     time.Duration // jeda sebelum kembali ke awal
	returned bool
	full     int // batch yang penuh dan baik sejak batasnya berganti
}

// flowUndo = penurunan yang masih harus terbukti menolong.
type flowUndo struct {
	limit int
	queue bool
	Drip  bool
	loss  float64
	q     time.Duration
	at    time.Duration
	seen  flowSum
	known flowKnown // yang diketahui sebelum turun
}

// flowKnown = yang terukur tentang jalurnya.
type flowKnown struct {
	Width    float64       // lebarnya (kbps dengan kepala paketnya), 0 = belum
	Sure     int           // terukur sama sekian kali berturut-turut
	slack    float64       // sebagian ini dari ukurannya yang dipakai: mengecil tiap kali ternyata masih terlalu banyak
	busyFrom time.Duration // selagi gambarnya ramai terus, yang berikutnya paling cepat saat ini
	AskAt    time.Duration // yang berikutnya paling cepat saat ini
}

// FlowFor: mode Otomatis di luar perlakuan LAN. able = pengontrolnya melaporkan nasib tiap paket.
func FlowFor(mode string, near, able bool) bool { return mode == ModeAuto && !near && able }

func NewFlowCtl(w *wire, chosen, top int, relay bool, limit int) *FlowCtl {
	c := &FlowCtl{w: w, Ratio: 0.94, back: flowBack, gap: flowGap, forFor: time.Minute, dripFor: flowExcuse}
	c.Start, c.Ceil = FlowLevels(chosen, top, relay)
	if c.Limit = c.Start; limit > 0 { // diteruskan dari pengatur lain, tetapi tidak lebih dari awalnya: di sini harus terbukti dulu
		c.Limit = min(max(limit, RelayStart), c.Start)
	}
	now := w.Now()
	c.changed, c.AskAt, c.slack = now, now+time.Second, 1
	c.loose = true // awalnya pun belum terbukti terbawa
	c.standAt, c.cutAt = now, now-time.Hour
	w.Start(true)
	w.Budget(c.Limit, c.spare(), false, true)
	return c
}

// Levels: pilihan di menu atau jalurnya berganti. Batas yang sedang berjalan diteruskan.
func (c *FlowCtl) Levels(chosen, top int, relay bool) {
	c.Start, c.Ceil = FlowLevels(chosen, top, relay)
	if fell := c.fell; c.Limit > c.Ceil {
		c.set(c.Ceil)
		c.fell = fell // dipilih, bukan karena jaringannya
	}
}

// Forget: jalurnya berganti, jadi yang diketahui tentang yang lama tidak berlaku lagi, juga yang sedang dinilai: waktu tempuh terendahnya, dan
// laporan tentang paket yang hilang bersama jalur itu. Batasnya tetap, sebagai percobaan seperti di awal sesi.
func (c *FlowCtl) Forget() {
	now, hunger := c.w.Now(), max(c.hunger, 3)
	c.w.skip()
	c.set(c.Limit)
	c.flops, c.cuts, c.Undo, c.flowKnown = 0, 0, nil, flowKnown{slack: 1, AskAt: now}
	c.gusts, c.few, c.of, c.fell = nil, 0, 0, [2]time.Duration{}
	c.lowAt, c.loss0, c.lossTil, c.leakTil, c.foreign, c.mendTil = 0, 0, 0, 0, 0, 0
	c.hunger, c.loose = hunger, true
}

func (c *FlowCtl) set(limit int) {
	if now := c.w.Now(); limit < c.Limit && c.Limit > c.Start && (c.fell[1] == 0 || now-c.fell[1] > time.Minute) { // yang beruntun satu kejadian
		c.fell = [2]time.Duration{c.fell[1], now}
	}
	c.Limit, c.changed = limit, c.w.Now()
	c.batch, c.points, c.gots, c.badRate, c.stands, c.full, c.recent = flowSum{}, 0, nil, 0, 0, 0, nil
	c.trial, c.bad, c.loose, c.run, c.drips, c.drip = flowSum{}, 0, false, 0, 0, flowSum{}
	c.hunger, c.shown, c.prev, c.next = 0, 0, 0, 0
}

func (c *FlowCtl) base() time.Duration { return min(c.lowNow, c.lowOld) }

// Tick dipanggil beberapa kali per detik; true bila batasnya berganti. still = layar diam.
func (c *FlowCtl) Tick(still bool) bool {
	was, now := c.Limit, c.w.Now()
	d, ready, asking := c.answer()
	for _, s := range c.w.take() {
		c.slot(s, asking || ready)
	}
	if ready {
		c.learn(d)
	}
	if c.w.tearing() && c.Limit > c.Start && c.Limit == was { // lebih baik gambar yang lebih kasar daripada yang berkali-kali berhenti
		c.set(max(c.Start, c.Limit/2))
		c.Why, c.Undo, c.flops = "gambarnya berkali-kali tidak tertolong kiriman ulang", nil, c.flops+1
		c.AskAt = max(c.AskAt, now+waitOf(flopWaits, min(c.flops, 2)))
		c.busyFrom = max(c.busyFrom, c.AskAt)
	}
	if c.Limit > flowNext && c.Limit == was && !asking && c.gusty() {
		c.set(flowNext)
		c.Why, c.Undo = "paketnya hilang berombongan", nil
	}
	if now-c.fadeAt >= time.Minute {
		c.few, c.of, c.fadeAt = c.few*farKeep, c.of*farKeep, now
	}
	if c.mended() { // yang tertutup tidak dihitung, juga sesudah cadangannya berhenti
		c.few, c.of = 0, 0
	}
	if to := c.distant(); c.few >= 3 && c.Limit > c.Start && c.Limit == was && !asking && float64(to) < 0.8*float64(c.Limit) {
		c.set(to)
		c.Why, c.Undo = fmt.Sprintf("jalurnya jauh (%d ms) dan kehilangan %.2f%%", c.w.trip().Milliseconds(), 100*c.few/max(c.of, 1)), nil
	}
	if c.loose && c.prev == 0 && now-c.changed > askProbe { // kerja kantor jarang ramai selama askHold: awalnya tidak boleh dicurigai terus
		c.loose = false
	}
	if c.points > 0 && now-c.lastBad > flowForget {
		c.points, c.gots = 0, nil
	}
	if c.Undo != nil && now-c.Undo.at > time.Minute { // layarnya sepi: tidak pernah terjawab
		c.Undo = nil
	}
	if c.next > 0 && now >= c.nextAt && c.points == 0 && c.Limit == was {
		to, at := c.next, c.AskAt
		c.next = 0
		c.raise(to, fmt.Sprintf("jalurnya selebar %.0f kbps", c.Width))
		c.AskAt = at
	}
	if !asking && c.next == 0 && c.Limit == was {
		c.question()
	}
	if c.Limit < c.Start && c.Undo == nil && now-max(c.changed, c.lastBad) >= c.back && !c.w.canAsk() {
		c.set(c.Start)
		c.returned, c.Why = true, "lama tenang"
	}
	calm := !asking && now >= c.leakTil && (len(c.recent) == 0 || c.recent[len(c.recent)-1] < c.base()+quizRise)
	c.w.Budget(c.Limit, c.spare(), still, calm)
	return c.Limit != was
}

// spare = jatah kiriman ulang: seperempat batasnya, tetapi tidak lebih dari yang tersisa di jalur yang lebarnya terukur. Di atas itu
// kiriman ulangnya sendiri yang membuat paket berikutnya hilang.
func (c *FlowCtl) spare() int {
	most := c.Limit / 4
	if c.Width > 0 {
		most = min(most, int(0.98*c.Width-c.w.load(time.Second)))
	}
	return max(most, c.Limit/10)
}

func (c *FlowCtl) slot(s wireSum, asking bool) {
	at, rate := time.Duration(s.n)*wireSlot, float64(s.enc)*8/1000/wireSlot.Seconds()
	settled := at >= c.changed+400*time.Millisecond // sebelum itu dikirim dengan batas yang lama
	if settled {
		c.shown += float64(s.enc) * 8 / 1000
	}
	if settled && rate >= flowUse*float64(c.Limit) {
		if at-c.busyAt > 2*wireSlot {
			c.run = 0
		}
		c.run, c.busyAt = c.run+wireSlot, at
		if rate >= flowFull*float64(c.Limit) {
			c.hunger++
		}
	}
	if s.known < 3 || s.known*2 < s.pkts {
		return // hampir tidak ada yang diketahui tentang selang ini
	}
	if s.timed {
		if c.lowAt == 0 || at-c.lowAt >= 2*time.Minute { // layarnya lama diam: jam kedua PC sudah bergeser, patokan yang lama tidak berlaku
			c.lowNow, c.lowOld, c.lowAt = s.transit, s.transit, at
		}
		if at-c.lowAt >= time.Minute {
			c.lowOld, c.lowNow, c.lowAt = c.lowNow, s.transit, at
		}
		c.lowNow = min(c.lowNow, s.transit)
		c.recent = append(c.recent, s.transit)
		c.recent = c.recent[max(0, len(c.recent)-20):]
	}
	if !settled {
		return
	}
	if c.Undo != nil {
		c.verdict(s, at)
	}
	if rate < min(flowTell, flowUse*float64(c.Limit)) { // selebihnya boleh bersaksi bahwa jalurnya terlalu sempit, tetapi tidak bahwa batasnya muat
		return
	}
	if asking { // yang hilang sekarang karena isiannya
		return
	}
	if s.lost >= 6 && float64(s.lost) >= (2*c.loss0+0.15)*float64(s.once) {
		if n := len(c.gusts); n > 0 && at-c.gusts[n-1] < gustOne {
			c.gusts[n-1] = at
		} else {
			c.gusts = append(c.gusts, at)
		}
	} else if s.timed && s.transit < c.base()+quizRise && c.points == 0 { // yang hilang di antrean yang penuh bukan karena jauhnya
		c.few, c.of = c.few+float64(s.lost), c.of+float64(s.once)
	}
	if at > c.changed+time.Second && c.try(s) { // sesudah keyframe encoder yang baru lewat
		return
	}
	if c.batch.add(s); c.batch.n >= flowBatch {
		b := c.batch
		c.batch = flowSum{}
		c.judge(b)
	}
}

// judge menilai satu detik ramai.
func (c *FlowCtl) judge(b flowSum) {
	now := c.w.Now()
	c.Ratio = min(1, max(0.3, float64(b.enc)/float64(max(1, b.own))))
	c.loss0 += (b.loss() - c.loss0) / 4
	arrive, q, own := b.arrive(), b.low()-c.base(), b.kbps(b.own)
	need := flowLoss
	if now < c.lossTil {
		need += c.lossOK
	}
	lossBad := b.lost >= flowLost && b.loss() >= need
	queueBad := now >= c.foreign && q >= flowQueue && (arrive < flowArrive || b.grow >= flowGrow)
	if !lossBad && !queueBad {
		if own >= flowFull*c.badRate {
			c.points, c.gots, c.badRate = 0, nil, 0
		}
		if b.kbps(b.enc) < flowUse*float64(c.Limit) {
			c.dripping(b, now)
			return
		}
		if c.full++; c.returned && c.full >= 10 {
			c.returned, c.back = false, flowBack
		}
		if c.loose && c.run >= askHold {
			c.loose, c.flops = false, 0
		}
		if q < flowQueue || now < c.foreign {
			c.stands = 0
		} else if b.kbps(b.enc) >= flowFull*float64(c.Limit) {
			c.stands++
		}
		if c.stands >= 10 && now >= c.standAt { // antrean yang hanya berdiri: sekali dicoba apakah itu buatan kita
			c.standAt = now + flowExcuse
			c.cut(arrive*own, own, b.loss(), q, true)
			return
		}
		c.dripping(b, now)
		return
	}
	c.lastBad, c.badRate = now, max(c.badRate, own)
	c.gots = append(c.gots, arrive*own)
	if c.points += 2; arrive < flowSevere {
		c.points++
	}
	proof := 6
	if c.full >= flowHeld && q < quizRise { // tingkat ini sudah lama terbawa, dan tidak ada yang mengantre: sinyalnya yang terganggu
		proof = 11
	}
	if c.points >= proof {
		m := slices.Sorted(slices.Values(c.gots))
		c.cut(m[len(m)/2], own, b.loss(), q, queueBad)
	}
}

// dripping: kehilangan yang kecil tetapi tidak berhenti. Bisa karena sinyalnya, bisa karena jalurnya sedikit terlalu sempit;
// yang membedakannya hanya apakah itu berhenti di tingkat yang lebih rendah.
func (c *FlowCtl) dripping(b flowSum, now time.Duration) {
	need := dripLoss
	if c.prev > 0 { // sebelum naik kehilangannya sekian: yang bertambah sesudahnya mudah dikenali
		need = min(max(dripRise, 2.5*c.before+0.01), 1)
	}
	if b.loss() < need/2 {
		c.drips, c.drip = 0, flowSum{}
		return
	}
	c.drips++
	c.drip.once, c.drip.lost = c.drip.once+b.once, c.drip.lost+b.lost
	if p := c.drip.loss(); c.drips >= dripBatch/2 && (c.drips >= dripBatch || p >= 2*dripLoss) && c.drip.lost >= 2*flowLost && p >= need && now >= c.dripTil && c.Undo == nil && c.Limit > flowFloor {
		was, known, to := c.Limit, c.flowKnown, c.Limit*4/5
		to = max(to, min(c.prev, c.Limit*9/10))
		c.set(max(flowFloor, to))
		c.Why = fmt.Sprintf("dicoba lebih rendah: terus kehilangan %.0f%%", p*100)
		c.Undo = &flowUndo{limit: was, Drip: true, loss: p, at: now, known: known}
		c.AskAt = max(c.AskAt, now+askCut)
	}
}

// try menilai dua kali dua selang, tanpa mengumpulkan bukti sebanyak judge: kenaikan yang masih percobaan, karena batas sebelumnya
// terbukti muat, dan jalur yang ambruk, yang antreannya penuh sekaligus banyak kehilangan. true = batasnya sudah turun.
func (c *FlowCtl) try(s wireSum) bool {
	if c.trial.add(s); c.trial.n < 2 {
		return false
	}
	b := c.trial
	q := b.low() - c.base()
	c.hard = q >= flowQueue && b.loss() >= c.loss0+0.2 && c.w.Now() >= c.foreign
	if c.trial = (flowSum{}); b.lost < 8 || !c.hard && !(c.loose && b.loss() >= c.loss0+0.1) {
		c.bad = 0
		return false
	}
	if c.bad++; c.bad < 2 {
		return false
	}
	was, own := c.Limit, b.kbps(b.own)
	c.cut(b.arrive()*own, own, b.loss(), q, c.hard)
	c.hard = false
	return c.Limit != was
}

// cut menurunkan batasnya ke sedikit di bawah yang sampai (got, kbps dengan kepala paketnya).
func (c *FlowCtl) cut(got, own, loss float64, q time.Duration, queue bool) {
	now := c.w.Now()
	if now-c.cutAt > 2*flowGapMax {
		c.gap = flowGap
	}
	// Kenaikan yang ternyata tidak muat ditarik tanpa jeda: jeda itu untuk penurunan yang beruntun.
	if now-c.changed < time.Second || !c.loose && !c.hard && now-c.changed < c.gap && now-c.cutAt < 2*flowGapMax {
		return
	}
	to := int(flowFit * got * c.Ratio)
	flop := c.loose && c.prev > 0 && to*3 >= c.prev*2 // jalurnya masih selebar tadi, bukan menyempit
	if flop {                                         // kiriman ulang ikut memakan yang sampai: yang tadi muat lebih bisa dipercaya
		to = max(to, c.prev)
	}
	to = max(flowFloor, min(to, c.Limit*9/10))
	c.few, c.of = 0, 0
	if float64(to) >= 0.95*own*c.Ratio { // tidak mengurangi apa pun yang dikirim
		c.points, c.gots, c.stands = 0, nil, 0
		return
	}
	if c.returned {
		c.returned, c.back = false, min(c.back*2, flowExcuse)
	}
	known := c.flowKnown
	if float64(c.Limit) > 0.7*c.Width*c.Ratio && c.Width > 0 {
		c.slack = max(0.6, c.slack*0.9)
	}
	if c.cuts++; now-c.cutAt > askCalm {
		c.cuts = 0
	}
	c.busyFrom = now + askCut<<min(2*c.cuts, 2)
	if c.Width, c.Sure, c.AskAt = 0, 0, now+askCut; flop {
		c.AskAt = now + waitOf(flopWaits, c.flops)
		c.flops++
	}
	if now-c.cutAt < 2*flowGapMax {
		c.gap = min(c.gap*2, flowGapMax)
	}
	was := c.Limit
	c.set(to)
	c.hunger = 100 // gambarnya memang membutuhkan yang tadi
	c.Why = fmt.Sprintf("tidak sampai: terima %.0f kbps, hilang %.0f%%, antrean %d ms", got, loss*100, q.Milliseconds())
	if !queue {
		c.leakTil = now + askCut
	}
	c.cutAt, c.Undo = now, nil
	if loss <= 0.5 {
		c.Undo = &flowUndo{limit: was, queue: queue, loss: loss, q: q, at: now, known: known}
	}
}

// verdict: kalau mengirim lebih sedikit tidak mengurangi antrean atau kehilangannya, itu bukan buatan kita, dan batasnya
// dikembalikan.
func (c *FlowCtl) verdict(s wireSum, at time.Duration) {
	u := c.Undo
	if at < u.at+flowVerdict-2*time.Second {
		return
	}
	u.seen.add(s)
	now, enough := c.w.Now(), 30
	if u.Drip {
		enough = int(10 / u.loss)
	}
	if now-u.at < flowVerdict || u.seen.n < 3 || !u.queue && u.seen.once < enough {
		return
	}
	c.Undo = nil
	q := u.seen.low() - c.base()
	// Antrean yang masih tumbuh dan kehilangan yang berkurang berarti turunnya menolong, hanya belum cukup.
	if u.queue && (q < u.q*2/3 || q < u.q-250*time.Millisecond || u.seen.arrive() < 0.95) || !u.queue && u.seen.loss() < u.loss*flowSame {
		if u.Drip && u.seen.loss() < u.loss/3 { // berhenti: jalurnya memang tidak selebar tadi
			c.AskAt = now + waitOf(flopWaits, c.flops)
			c.flops++
		}
		return
	}
	if u.Drip {
		c.dripTil, c.dripFor = now+c.dripFor, min(c.dripFor*2, time.Hour)
	}
	to := u.limit
	if u.known.Width > 0 && !u.queue { // kiriman ulangnya juga harus muat di lebar yang sudah terukur, seperti di learn
		to = max(c.Limit, min(to, int(askFit*(1-min(3*max(u.loss, u.seen.loss()), 0.5))*u.known.Width*c.Ratio)))
	}
	c.set(to)
	c.flowKnown, c.fell = u.known, [2]time.Duration{0, c.fell[0]}
	c.AskAt = max(c.AskAt, now+askCut)
	c.Why = "dikembalikan: mengirim lebih sedikit tidak menolong"
	if u.queue {
		c.lowNow, c.lowOld, c.lowAt = u.seen.low(), u.seen.low(), at
		c.foreign, c.forFor = now+c.forFor, min(c.forFor*2, flowExcuse)
	} else if !u.Drip {
		c.lossOK, c.lossTil = max(u.loss, u.seen.loss()), now+flowExcuse
	}
}

// aim = tingkat berikutnya. Langkahnya besar, karena tiap pergantian memulai ulang encoder.
func (c *FlowCtl) aim() int {
	to := c.Limit * 4
	if c.Limit < c.Start {
		to = max(c.Start, c.Limit*3)
	} else if c.Limit < flowNext {
		to = max(flowNext, c.Limit*3/2)
	}
	if to*13/10 >= c.Ceil {
		to = c.Ceil
	}
	if c.Width > 0 { // pernah terukur: diuji sedikit di atasnya saja, apakah sekarang lebih lebar
		to = min(to, max(int(1.3*c.Width*c.Ratio), c.Limit*23/20))
	}
	if c.gusty() {
		to = min(to, flowNext)
	}
	return min(to, c.lossy(), c.distant())
}

// gusty: paketnya hilang berombongan lebih dari sekali belakangan ini.
func (c *FlowCtl) gusty() bool {
	now := c.w.Now()
	c.gusts = slices.DeleteFunc(c.gusts, func(at time.Duration) bool { return now-at > gustSpan })
	return len(c.gusts) >= 2
}

// distant = batas di jalur yang jauh menurut paket yang hilang di sana, tidak di bawah awalnya. Belum ada yang hilang dihitung setengah
// paket: makin banyak yang terbukti sampai, makin tinggi batasnya.
func (c *FlowCtl) distant() int {
	if c.w.trip() < farTrip || c.mended() {
		return math.MaxInt
	}
	return max(c.Start, int(min(farLost*c.of/(c.few+0.5)*1200*8/1000, 1e6)))
}

// lossy = batas selama jalurnya kehilangan paket secara acak. Kiriman ulang yang digandakan menolong semuanya kecuali yang hilang
// tiga kali; makin banyak paketnya, makin sering itu terjadi dan gambarnya tersendat. Di sini paling banyak sekali tiap 20 detik.
func (c *FlowCtl) lossy() int {
	if c.mended() {
		return math.MaxInt
	}
	p := max(c.loss0, 0.005)
	return max(c.Start, int(min(0.05/(p*p*p)*1200*8/1000, 1e6)))
}

// mended: paket cadangannya mengembalikan yang hilang begitu gambarnya tiba, sebanyak apa pun paketnya: lossy dan distant, yang keduanya
// menghitung kiriman ulang, tidak berlaku.
func (c *FlowCtl) mended() bool { return c.w.Now() < c.mendTil }

// Weak: penontonnya tidak sanggup menampilkan semua gambar yang datang. true = batasnya turun.
func (c *FlowCtl) Weak() bool {
	if c.Limit <= c.Start {
		return false
	}
	now := c.w.Now()
	c.set(max(c.Limit/2, c.Start))
	c.Why, c.Undo = "pengontrolnya tidak sanggup mengikuti", nil
	c.AskAt = now + flopWaits[2]
	c.busyFrom = c.AskAt
	return true
}

// question memulai ujian bila batasnya menahan gambar dan saatnya cocok: layarnya sedang diam, atau ramai terus sehingga tidak ada
// yang bisa ditunggu.
func (c *FlowCtl) question() {
	now := c.w.Now()
	if now < c.AskAt || c.Undo != nil || c.points > 0 || c.hunger < 3 || c.lowAt == 0 {
		return
	}
	if c.fell[0] > 0 && now-c.fell[0] < askFell && c.Limit >= c.Start {
		return
	}
	to := c.aim()
	if to < c.Limit*23/20 && to < c.Ceil || to <= c.Limit {
		return
	}
	most := min(float64(to)/c.Ratio/askTrust, askMost)
	if c.Pad > 0 && most > float64(c.Pad) {
		if most = float64(c.Pad); float64(c.Limit)*1.1 > askTrust*most*c.Ratio { // sudah setinggi yang bisa dibuktikan
			return
		}
	}
	if to > flowNext && c.shown < most*askHold.Seconds()/2 { // ujian sebesar itu baru pantas sesudah gambarnya sendiri memakai sebanyak itu
		return
	}
	quiet := c.w.load(400*time.Millisecond) < float64(min(1000, c.Limit/4))
	if !quiet && (c.run < askRun || now-c.busyAt > time.Second) {
		return
	}
	if !quiet && now < c.busyFrom {
		return
	}
	base, jitter := c.base(), time.Duration(0)
	if mid := slices.Sorted(slices.Values(c.recent)); len(mid) > 0 { // jalur yang goyang sendiri: goyangan yang biasa bukan antrean
		base = mid[len(mid)/2]
		jitter = min(max(2*(mid[len(mid)*9/10]-base)-quizRise, 0), 2*quizRise)
	}
	if c.ask(quiz{total: float64(c.Limit) / c.Ratio * 1.1, most: most, hold: askHold, base: base, jitter: jitter, quiet: quiet}) {
		if c.goal = to; c.prev == 0 { // yang hilang sesudah ini bisa karena ujiannya, bukan karena awalnya
			c.loose = false
		}
	}
}

// ask memulai ujian q. Selama yang hilang acak ditutup cadangannya, yang dianggap wajar lebih banyak: kalau tidak, kebetulan saja sudah
// terbaca sebagai jalur yang penuh (di 20% sepertiga ujiannya), dan batasnya turun. wire memperhitungkan yang wajar itu di ukurannya, jadi
// answer meluruskannya lagi.
func (c *FlowCtl) ask(q quiz) bool {
	usual, luck := c.loss0, 1.0
	if c.mended() {
		usual, luck = max(c.loss0, c.lossOK), askLuck
	}
	if q.loss = luck * usual; !c.w.ask(q) { // yang sedang berjalan tetap dengan ukurannya sendiri
		return false
	}
	c.skew = (1 - min(q.loss, 0.5)) / (1 - min(usual, 0.5))
	return true
}

// answer = wire.answer, dan lebar jalurnya dihitung ulang (wide) bila ujiannya gagal.
func (c *FlowCtl) answer() (d quizDone, ready, asking bool) {
	c.w.Mu.Lock()
	q := c.w.quiz
	c.w.Mu.Unlock()
	if d, ready, asking = c.w.answer(); ready {
		if !d.ok && d.rate > 0 {
			d.rate = q.wide()
		}
		d.rate *= c.skew
	}
	return
}

// wide = lebar jalurnya menurut ujian yang gagal, seperti result, tetapi dua selang paling ujung hanya dihitung sebanyak yang dilaporkan.
// Kalau laporannya hilang di jalan, yang dikirim di ujung itu terhitung tanpa waktu tibanya, dan jalur 30 Mbps terbaca 41.
func (q *quiz) wide() float64 {
	end := min(len(q.cells), int((q.stopAt-q.from)/quizCell))
	list := q.cells[min(max(q.fail, end-4), q.fail+quizLook, end):end]
	told := func(c quizSum) float64 { return float64(c.known) / float64(max(1, c.sent)) } // paket cadangan tidak pernah dilaporkan
	for len(list) > 1 && list[0].n == 0 {
		list = list[1:]
	}
	for len(list) > 1 && list[len(list)-1].n == 0 {
		list = list[:len(list)-1]
	}
	most, sent, cells, got, known := 0.0, 0.0, 0.0, 0, 0
	for _, c := range list {
		most = max(most, told(c))
	}
	full := func(i int) bool { return i < 0 || i >= len(list) || told(list[i]) > 0.8*most }
	first, latest := time.Duration(math.MaxInt64), time.Duration(0)
	for i, c := range list {
		part := 1.0
		if (i == 0 || i == len(list)-1) && full(i-1) && full(i+1) { // kalau tetangganya juga bolong, yang hilang ada di antara keduanya
			part = told(c) / most
		}
		sent, cells, got, known = sent+part*float64(c.sent), cells+part, got+c.got, known+c.known
		if c.n > c.lost {
			first, latest = min(first, c.first), max(latest, c.latest)
		}
	}
	span := max(cells*quizCell.Seconds(), (latest - first).Seconds())
	return sent * float64(got) / float64(known) * 8 / 1000 / span / (1 - min(q.loss, 0.5))
}

// learn memakai hasil ujian.
func (c *FlowCtl) learn(d quizDone) {
	now := c.w.Now()
	c.hunger, c.shown, c.batch, c.trial, c.bad = 0, 0, flowSum{}, flowSum{}, 0
	if d.pkts < 20 || d.rate <= 0 {
		c.AskAt = now + waitOf(askWaits, 0)
		return
	}
	if d.ok {
		c.few, c.of = c.few+float64(d.lost), c.of+float64(d.sent)
		c.Width, c.Sure, c.AskAt = 0, 0, now+waitOf(askWaits, 0)
		to := int(askTrust * d.rate * c.Ratio)
		if to >= c.goal*19/20 {
			to = c.goal
		}
		c.raise(to, "terbukti muat")
		return
	}
	if c.Sure++; d.rate < c.Width*0.85 || d.rate > c.Width*1.15 {
		c.Sure = 0
	}
	c.Width, c.AskAt = d.rate, now+waitOf(askWaits, c.Sure)
	if c.busyFrom = c.AskAt; c.Limit >= flowNext {
		c.busyFrom = now + max(askLong, waitOf(askWaits, c.Sure))
	} else if c.Limit >= c.Start {
		c.busyFrom = now + max(askBusy, waitOf(askWaits, c.Sure))
	}
	if d.leak {
		c.leakTil = now + askCut
	}
	enough := 1.0
	if c.run < askRun { // gambar yang terputus-putus muat di jalur yang sedikit lebih sempit
		enough = askFit
	}
	switch to := max(flowFloor, int(askFit*c.slack*(1-min(3*c.loss0, 0.5))*d.rate*c.Ratio)); {
	case to > c.Limit:
		// tidak sekarang: jatah atau antrean jalurnya baru saja dihabiskan ujian ini, dan keyframe encoder yang baru besar
		c.next, c.nextAt = to, now+askRest
	case d.rate*c.Ratio < enough*float64(c.Limit): // yang sekarang pun tidak terbawa
		c.set(to)
		c.hunger, c.Why = 100, fmt.Sprintf("jalurnya hanya selebar %.0f kbps", d.rate)
	}
}

func (c *FlowCtl) raise(to int, why string) {
	if to = min(to, c.Ceil, c.lossy(), c.distant()); to < c.Limit*11/10 {
		return
	}
	was := c.Limit
	c.set(to)
	c.prev, c.before, c.loose, c.Why, c.AskAt = was, c.loss0, true, why, c.w.Now()+askNext
}

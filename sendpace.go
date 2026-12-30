package main

// Meratakan kiriman satu gambar, di semua mode. Dua sebab, satu cara:
//   - Di bitrate tinggi satu gambar 1 MB. Bila semua paketnya dilepas sekaligus, buffer switch, Wi-Fi, dan soket browser (256 KB di
//     libwebrtc, kVideoRtpRecvBufferSize) meluap walau rata-rata jaringannya muat (lanPace).
//   - Lewat internet antrean router bisa lebih pendek dari satu gambar, juga di 4 Mbps (netPace, BUG-74).
//
// Lewat internet yang lebar penyebaran itu hanya merugikan: gambar yang tibanya tersebar dikira browser sebagai jaringan yang goyang, dan
// penyangganya menunda semua gambar (di Chrome dari 8 menjadi 33 ms). Karena itu kecepatan jalurnya diukur dari paket gambarnya
// sendiri (peakMeter), dan dilepas secepat itu, tidak lebih: yang lebih cepat dari jalurnya hanya mengantre di router, dan yang tidak
// muat di sana hilang. Jalur 50 Mbps dengan antrean 5 ms: di 30 Mbps, dilepas 60 Mbps, tiap awal gerakan patah; dilepas 50 tidak pernah.
//
// Tiap paket mendapat jadwalnya begitu ditulis, dan yang sudah waktunya dikeluarkan pump menurut urutannya. Yang menghitung paket (wire)
// ada sesudah ini, jadi waktu kirim yang dicatatnya adalah saat paketnya benar-benar keluar. Kiriman ulang tidak lewat sini.
// Penulisnya tidak menunggu soket, kecuali antreannya penuh.

import (
	"cmp"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/rtp"
)

const (
	paceBurst  = 64 << 10              // byte: rombongan yang boleh keluar sekaligus sesudah jeda, jadi gambar di bitrate biasa tidak ditunda
	paceFast   = 1000000               // laju pelepasan (kbps): secepat kabel gigabit, jadi di sana tidak menambah delay
	paceBig    = 250000                // di atas bitrate ini (kbps) satu gambar lebih besar dari buffer soket browser ...
	paceLeast  = 600000                // ... jadi disebar sampai dua pertiga jaraknya, paling pelan segini
	netShare   = 2                     // lewat internet dilepas secepat sekian kali batas bitrate-nya: gambar rata-rata selesai di setengah jaraknya
	nearShare  = 4                     // ... dan di jalur dekat di luar jaringan yang sama secepat ini: antreannya jarang sependek itu, dan delay-nya lebih terasa
	leastShare = 1.1                   // jalur yang terukur lebih sempit dari kedua itu dilepas secepat jalurnya, tetapi paling pelan sekian kali batasnya: yang hampir penuh harus tetap ketahuan (flowCtl)
	paceMost   = 40 * time.Millisecond // satu paket tidak pernah ditunda lebih lama dari ini
	paceLump   = time.Millisecond      // yang waktunya sedekat ini dikeluarkan bersama: tidur yang lebih pendek tidak tepat
	paceLate   = 10 * time.Millisecond // gambar biasa hampir selesai dilepas selama ini: yang menunggu lebih lama ekor gambar yang besar
	paceQueue  = 4096                  // paket yang menunggu paling banyak; lebih dari itu penulisnya menunggu
	paceSpare  = 256                   // tempat yang tidak dipakai paket cadangan

	// Selama jalurnya diukur, paketnya keluar beberapa sekaligus: jarak tibanya menunjukkan kecepatan jalurnya.
	paceGroup = 3
	paceNear  = 3600 * time.Microsecond // tidak lebih dari yang keluar selama ini (di 4 Mbps dua paket): di jalur sempit itu saja sudah mengantre

	peakRead  = 20000                  // byte per pengukuran
	peakReads = 5                      // pengukuran terakhir yang diingat
	peakStale = 3 * time.Second        // sekian lama tidak dibaca, mis. mode gambarnya diganti: yang terukur tidak dipakai lagi
	peakQueue = 20 * time.Millisecond  // antrean yang sudah berisi, mis. unduhan orang lain: gambar yang dilepas sekaligus tidak muat di atasnya ...
	peakEase  = 2 * time.Second        // ... jadi selama ini disebar seperti biasa
	peakBrim  = 0.7                    // antrean yang sebagian ini dari yang terpanjang belakangan ini dianggap penuh
	peakLost  = 3                      // paket gambar yang hilang berturut-turut: tidak muat di antrean router, jadi jalurnya terbaca terlalu lebar ...
	peakLess  = 0.5                    // ... dan yang dipakai tinggal sebagian ini
	peakMore  = 1.15                   // tiap menit yang tenang naik lagi sekian kali lipat
	peakOnce  = 300 * time.Millisecond // yang hilang sedekat ini satu kejadian

	missOne  = 6                    // gambar yang kehilangan satu paket sebanyak ini ...
	missRest = 5                    // ... sekian kali yang kehilangan lebih ...
	missSpot = 0.7                  // ... dan letaknya rata-rata tidak di ujung: tidak pilih-pilih
	missOver = 20000                // paket berturut-turut yang sampai, kira-kira semenit gambar yang bergerak: jalurnya bersih lagi
	missGap  = 4 * time.Millisecond // sesudah jeda sepanjang ini antrean router yang pendek punya tempat lagi untuk satu paket, juga di 2,4 Mbps
	missSoon = time.Millisecond     // ... dan paling pendek segini, di jalur yang terukur cukup lebar
	missEnds = 256                  // gambar yang belum dinilai, paling banyak
)

// pace = cara melepas paket. rate 0 = tidak diratakan.
type pace struct {
	rate  float64 // byte per detik
	burst int     // byte yang boleh keluar sekaligus sesudah jeda
	grow  bool    // boleh lebih cepat bila jalurnya terbukti lebih cepat (peakMeter) ...
	least float64 // ... dan lebih pelan bila terbukti lebih sempit, paling pelan segini
	rush  float64 // yang sudah menunggu paceLate dilepas secepat ini (fecCtl.pace); 0 = seperti yang lain
}

// lanPace: perlakuan LAN dengan bitrate kbps. Di 500 Mbps ke Chrome sungguhan, pelepasan 1 Gbps ke atas kehilangan ratusan paket
// begitu browsernya terlambat membaca beberapa milidetik; 750 Mbps tidak.
func lanPace(kbps int) pace {
	rate := paceFast
	if kbps > paceBig {
		rate = max(kbps*3/2, paceLeast)
	}
	return pace{rate: float64(rate) * 125, burst: paceBurst}
}

// netPace: lewat internet, mode apa pun.
func netPace(kbps int) pace { return sharePace(kbps, netShare) }

// nearPace: flowCtl di jalur dekat yang bukan jaringan yang sama (Tailscale di rumah, serat di kota yang sama).
func nearPace(kbps int) pace { return sharePace(kbps, nearShare) }

func sharePace(kbps, share int) pace {
	return pace{rate: min(float64(kbps)*float64(share)*125, lanPace(kbps).rate), grow: true, least: float64(kbps) * leastShare * 125}
}

// peakMeter = kecepatan jalurnya menurut jarak tiba paket yang keluar beruntun, dan kapan kecepatan itu jangan dipakai.
type peakMeter struct {
	bytes int
	span  time.Duration
	reads []float64 // kbps

	at    time.Duration // terakhir dibaca
	asked time.Duration // terakhir kali jalurnya sedang diuji dengan isian: yang hilang saat itu karena isiannya
	next  int64         // paket berikutnya yang dinilai
	gone  int           // sebanyak ini paket gambar terakhir hilang berturut-turut
	part  float64       // bagian dari kecepatan yang terukur yang dipakai; 0 = semuanya
	since time.Duration // terakhir kali bagian itu berganti

	slot  int64         // selang terakhir yang antreannya sudah dinilai
	low   time.Duration // waktu tempuh terpendek semenit ini ...
	old   time.Duration // ... dan semenit sebelumnya
	high  time.Duration // ... dan yang terpanjang
	top   time.Duration
	lowAt time.Duration
	ease  time.Duration // sampai saat ini disebar seperti biasa
	brim  time.Duration // sampai saat ini yang hilang bisa karena antreannya penuh

	fate         pktFate
	lastAt       time.Duration   // kapan paket gambar sebelumnya dikirim ...
	alive        bool            // ... dan ia selamat
	ends         []time.Duration // kapan paket terakhir tiap gambar keluar; yang belum dinilai
	clean        int             // paket berturut-turut yang sampai
	place        int             // paket gambar yang sekarang sudah sekian ...
	cut, cutAt   int             // ... yang hilang sekian, dan letaknya yang terakhir
	one, more    float64         // gambar yang kehilangan satu paket, dan lebih; yang lama berangsur dilupakan ...
	spot         float64         // ... dan jumlah letaknya, 0 sampai 1
	tally        time.Duration   // mulainya detik ini ...
	front, all   float64         // ... paket pertama tiap gambar, dan semuanya ...
	frontL, allL float64         // ... dan yang hilang di antaranya, yang berturut-turut sekali
	got, fair    float64         // yang hilang di depan pada detik-detik sebelumnya, dan sebanyak apa bila tidak pilih-pilih
	random       bool            // yang hilang terbukti tidak pilih-pilih
}

// pktFate = nasib paket gambar sejak awal, menurut laporan per paket.
type pktFate struct {
	sent, lost uint32
	hits       uint32 // gambar yang kehilangan, dengan yang selamat di antaranya: jalur yang putus sebentar terhitung satu
}

// spread mencatat nasib satu paket gambar yang dikirim pada at, dan menilai apakah yang hilang tidak pilih-pilih (random), seperti karena
// sinyalnya, atau tumpah dari antrean router. Dua bukti, masing-masing cukup:
//   - Paket pertama tiap gambar hilang kira-kira sesering yang lain; yang tumpah selalu paket belakangan. Dinilai detik demi detik, karena
//     yang bersih tidak bercerita apa-apa. Yang hilang berturut-turut dihitung sekali, jadi jalur yang putus tidak terlihat acak.
//   - Selagi yang hilang masih sedikit, lebih cepat: gambar yang kena kehilangan satu paket saja, di mana pun letaknya. Antrean yang meluap
//     membuang beberapa sekaligus, atau selalu ujungnya.
func (m *peakMeter) spread(at time.Duration, lost bool) {
	n, front, gap := 0.0, false, missGap // front: gambar berikutnya, sesudah jeda
	for len(m.ends) > 0 && at > m.ends[0] {
		front, m.ends = true, m.ends[1:]
	}
	if front { // di jalur yang hampir penuh jedanya pendek: cukup selama satu setengah paket di jalurnya
		if wide := m.width(); wide > 0 {
			gap = min(gap, max(missSoon, time.Duration(1.5*1200*8/wide*float64(time.Millisecond))))
		}
	}
	front = at-m.lastAt > gap
	if m.lastAt = at; front {
		if m.cut == 1 {
			m.one, m.spot = m.one+1, m.spot+(float64(m.cutAt)+0.5)/float64(m.place)
		} else if m.cut > 1 {
			m.more++
		}
		if m.place, m.cut = 0, 0; m.one+m.more >= 16 {
			m.one, m.more, m.spot = m.one/2, m.more/2, m.spot/2
		}
	}
	if m.fate.sent++; lost {
		if m.fate.lost++; m.alive {
			if n = 1; m.cut == 0 {
				m.fate.hits++
			}
		}
		m.cut, m.cutAt, m.clean = m.cut+1, m.place, 0
	} else if m.clean++; m.clean == missOver { // lama bersih: yang hilang sesudah ini dinilai dari awal
		m.random, m.got, m.fair, m.one, m.more, m.spot = false, 0, 0, 0, 0, 0
	}
	m.place, m.alive = m.place+1, !lost
	if at-m.tally >= time.Second {
		m.got, m.fair, m.tally = m.got+m.frontL, m.fair+m.front*m.allL/max(1, m.all), at
		if m.front, m.frontL, m.all, m.allL = 0, 0, 0, 0; m.fair >= 32 {
			m.got, m.fair = m.got/2, m.fair/2
		}
	}
	if m.all, m.allL = m.all+1, m.allL+n; front {
		m.front, m.frontL = m.front+1, m.frontL+n
	}
	got, fair := m.got+m.frontL, m.fair+m.front*m.allL/m.all
	switch single := m.one >= missOne && m.one >= missRest*m.more && m.spot <= missSpot*m.one; {
	case !m.random && (got >= 4 && got >= 0.6*fair || single && (fair < 4 || got >= 0.3*fair)):
		m.random = true
	case m.random && fair >= 15 && got < 0.3*fair: // di jalur yang memang acak kebetulan ini terjadi sekali dalam ribuan
		m.random = false
	}
}

// width = kecepatan yang terukur (kbps); 0 = belum.
func (m *peakMeter) width() float64 {
	if len(m.reads) < 2 {
		return 0
	}
	s := slices.Sorted(slices.Values(m.reads))
	return s[(len(s)-1)/2]
}

// learn membaca laporan yang datang sejak terakhir dipanggil. fast = sekarang dilepas secepat jalurnya.
func (m *peakMeter) learn(w *wire, fast bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.on {
		return
	}
	now := w.now()
	if m.at = now; w.quiz != nil {
		m.asked = now
	}
	m.bytes, m.span = m.bytes+w.train.bytes, m.span+w.train.span
	w.train.bytes, w.train.span = 0, 0
	if m.bytes >= peakRead {
		read := float64(trainWide)
		if m.span > 0 {
			read = min(read, float64(m.bytes)*8/1000/m.span.Seconds())
		}
		m.reads = append(m.reads, read)
		m.reads = m.reads[max(0, len(m.reads)-peakReads):]
		m.bytes, m.span = 0, 0
	}
	if m.part > 0 && now-m.since >= time.Minute {
		if m.part, m.since = m.part*peakMore, now; m.part >= 1 {
			m.part = 0
		}
	}
	m.slot = max(m.slot, int64(now/wireSlot)-wireSlots+2)
	for ; time.Duration(m.slot+2)*wireSlot <= w.seen; m.slot++ {
		if s := &w.slots[(m.slot+1)%wireSlots]; s.n == m.slot+1 && s.timed {
			some, full := m.queued(time.Duration(s.n)*wireSlot, s.transit)
			if some {
				m.ease = now + peakEase
			}
			if full {
				m.brim = now + peakEase
			}
		}
	}
	for m.next = max(m.next, w.first+1, w.seq-wireRing+1); m.next <= w.seq; m.next++ {
		k := &w.ring[m.next%wireRing]
		if k.state == 0 && k.at >= w.seen { // belum dilaporkan
			return
		}
		if !k.fill && k.at > m.asked && now >= m.brim { // yang hilang selama ujian tidak bercerita tentang jalurnya
			m.spread(k.at, k.state == pktLost)
		}
		if k.state != pktLost {
			m.gone = 0
			continue
		}
		if m.gone++; m.gone == peakLost && fast && !m.random && k.at > m.asked && now-m.since > peakOnce {
			m.part, m.since = cmp.Or(m.part, 1)*peakLess, now
		}
	}
}

// queued: antreannya berisi (some), atau hampir sepanjang yang pernah terlihat (full), menurut waktu tempuh terpendek paket yang dikirim
// selama selang wireSlot mulai at.
func (m *peakMeter) queued(at, transit time.Duration) (some, full bool) {
	if m.lowAt == 0 || at-m.lowAt >= 2*time.Minute { // lama diam: kedua jamnya sudah bergeser
		m.low, m.old, m.lowAt = transit, transit, at
		m.high, m.top = transit, transit
	} else if at-m.lowAt >= time.Minute {
		m.old, m.low, m.lowAt = m.low, transit, at
		m.top, m.high = m.high, transit
	}
	m.low, m.high = min(m.low, transit), max(m.high, transit)
	low, high := min(m.low, m.old), max(m.high, m.top)
	some = transit-low > peakQueue
	return some, some && float64(transit-low) >= peakBrim*float64(high-low)
}

// over = p, atau secepat jalurnya. grow di hasilnya: jalurnya sedang diukur.
func (m *peakMeter) over(p pace, now time.Duration) pace {
	if p.grow = p.grow && m.at > 0 && now-m.at <= peakStale; !p.grow {
		return p
	}
	wide := min(m.width(), paceFast) * 125
	if wide > 0 { // yang melewatinya hanya mengantre di router, dan di antrean yang pendek hilang
		p.rate = min(p.rate, max(wide, p.least))
	}
	if now >= m.ease {
		p.rate = max(p.rate, wide*cmp.Or(m.part, 1))
	}
	return p
}

type pacedPkt struct {
	at   time.Duration
	h    *rtp.Header
	b    []byte
	next interceptor.RTPWriter
}

// pacer = antrean paket gambar satu sesi. Pacer nil = paketnya langsung dikirim.
type pacer struct {
	now   func() time.Duration
	later func(time.Duration, func()) // tidak menjalankannya sebelum kembali

	mu      sync.Mutex
	room    *sync.Cond // ada tempat lagi, atau berhenti
	q       []pacedPkt
	head    int
	base    pace // yang dipasang set
	p       pace // yang dipakai: base, atau secepat jalurnya
	peak    peakMeter
	due     time.Duration // jatah yang sudah terpakai sampai saat ini
	mark    time.Duration // kapan rombongan yang sekarang keluar ...
	left    int           // ... dan berapa paket lagi yang ikut
	pumping bool          // pump jalan atau sudah dijadwalkan: hanya satu, supaya urutannya tetap
	closed  bool
}

func newPacer() *pacer {
	p := &pacer{now: wireClock, later: func(d time.Duration, f func()) {
		if d <= 0 {
			go f()
			return
		}
		time.AfterFunc(d, f)
	}}
	p.room = sync.NewCond(&p.mu)
	return p
}

// set memasang cara melepasnya. Yang sudah menunggu tetap keluar menurut jadwalnya, jadi urutannya tidak berubah.
func (p *pacer) set(x pace) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.base, p.p = x, p.peak.over(x, p.now())
}

// learn mengikuti kecepatan jalurnya menurut laporan yang dicatat w. Dipanggil beberapa kali per detik selama paketnya bernomor. note
// untuk log: jalurnya baru terukur, atau ternyata tidak muat.
func (p *pacer) learn(w *wire) (note string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	was, part := p.peak.width(), p.peak.part
	p.peak.learn(w, p.p.rate > p.base.rate)
	p.p = p.peak.over(p.base, p.now())
	if now := p.peak.width(); was == 0 && now > 0 {
		note = fmt.Sprintf("jalurnya terukur %.0f Mbps, gambarnya dilepas secepat itu", now/1000)
	}
	if p.peak.part > 0 && (part == 0 || p.peak.part < part) {
		note = fmt.Sprintf("paketnya hilang berturut-turut bila dilepas secepat jalurnya (%.0f Mbps): mulai sekarang %.0f%%-nya", was/1000, p.peak.part*100)
	}
	return
}

// wide = kecepatan jalurnya yang terukur (kbps); 0 = belum.
func (p *pacer) wide() float64 {
	if p == nil {
		return 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.peak.width()
}

// random: yang hilang terbukti tidak pilih-pilih, jadi cadangan bisa menutupnya (peakMeter.spread).
func (p *pacer) random() bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.peak.random
}

// recall: jalur ini belakangan terbukti kehilangan acak (flowMemory.hurts).
func (p *pacer) recall() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.peak.random = true
}

// fate = nasib paket gambarnya sejak awal.
func (p *pacer) fate() pktFate {
	if p == nil {
		return pktFate{}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.peak.fate
}

// forget: jalurnya berganti, jadi yang terukur tidak berlaku lagi.
func (p *pacer) forget() {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.peak = peakMeter{fate: p.peak.fate}
	p.p = p.peak.over(p.base, p.now())
}

// stop: sesinya berakhir. Yang masih menunggu dibuang.
func (p *pacer) stop() {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.closed, p.q, p.head = true, nil, 0
	p.room.Broadcast()
	p.mu.Unlock()
}

// write mengirim satu paket gambar lewat next, sekarang atau sesuai gilirannya. Isi b tidak boleh berubah sesudahnya.
func (p *pacer) write(h *rtp.Header, b []byte, next interceptor.RTPWriter) (int, error) {
	if p == nil {
		return next.Write(h, b, nil)
	}
	p.mu.Lock()
	if !p.closed && p.p.rate == 0 && !p.pumping {
		p.mu.Unlock()
		return next.Write(h, b, nil)
	}
	for !p.closed && len(p.q)-p.head >= paceQueue {
		p.room.Wait()
	}
	if p.closed {
		p.mu.Unlock()
		return len(b), nil
	}
	if p.head > 0 && len(p.q) == cap(p.q) { // geser, bukan membesar
		n := copy(p.q, p.q[p.head:])
		clear(p.q[n:])
		p.q, p.head = p.q[:n], 0
	}
	h2 := h.Clone()
	p.q = append(p.q, pacedPkt{p.slot(len(b) + h.MarshalSize() + wireHeader), &h2, b, next})
	start := !p.pumping
	p.pumping = true
	p.mu.Unlock()
	if start {
		p.later(0, p.pump)
	}
	return len(b), nil
}

// extra mengirim satu paket cadangan sesudah gambarnya, sesuai gilirannya. Dipanggil dari dalam pump, jadi tidak pernah menunggu: yang tidak
// muat di antreannya dibuang.
func (p *pacer) extra(h *rtp.Header, b []byte, next interceptor.RTPWriter) {
	if p != nil {
		p.mu.Lock()
		full, closed := len(p.q)-p.head >= paceQueue-paceSpare, p.closed
		p.mu.Unlock()
		if full || closed {
			return
		}
	}
	p.write(h, b, next)
}

// slot = kapan paket sebesar size berikutnya keluar. mu dipegang.
func (p *pacer) slot(size int) time.Duration {
	now := p.now()
	if p.p.rate == 0 {
		return now
	}
	if over := p.due - now; p.p.burst == 0 && over > paceMost { // semuanya dipercepat merata, supaya ujungnya tidak keluar sekaligus
		for i := p.head; i < len(p.q); i++ {
			if wait := p.q[i].at - now; wait > 0 {
				p.q[i].at = now + time.Duration(float64(wait)*float64(paceMost)/float64(over))
			}
		}
		p.due, p.left = now+paceMost, 0
	}
	ahead := time.Duration(float64(p.p.burst) / p.p.rate * float64(time.Second))
	t, more := min(max(p.due, now), now+paceMost+ahead), p.due > now
	rate := p.p.rate
	if t-now > paceLate {
		rate = max(rate, p.p.rush)
	}
	p.due = t + time.Duration(float64(size)/rate*float64(time.Second))
	if more && p.left > 0 { // ikut rombongan yang barusan
		p.left--
		return p.mark
	}
	p.mark, p.left = max(now, t-ahead), 0
	if p.p.grow {
		p.left = min(paceGroup, int(p.base.rate*paceNear.Seconds())/size) - 1
	}
	return p.mark
}

// lump = tidur yang lebih pendek dari ini tidak tepat, jadi paket yang waktunya berdekatan keluar bersama. early: sebelum waktunya, di
// jalur tanpa jatah rombongan; selain itu sesudahnya, supaya rombongannya tidak melebihi burst. mu dipegang.
func (p *pacer) lump() (d time.Duration, early bool) {
	if p.p.rate == 0 || p.p.burst == 0 {
		return paceLump, true
	}
	return min(paceLump, time.Duration(float64(p.p.burst/2)/p.p.rate*float64(time.Second))), false
}

// pump mengeluarkan semua yang sudah waktunya, lalu menjadwalkan dirinya untuk sisanya.
func (p *pacer) pump() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for {
		if len(p.q) == p.head {
			p.q, p.head, p.pumping = p.q[:0], 0, false
			return
		}
		k := p.q[p.head]
		if wait := k.at - p.now(); wait > 0 {
			switch lump, early := p.lump(); {
			case !early:
				p.later(wait+lump, p.pump)
				return
			case wait >= lump:
				p.later(wait, p.pump)
				return
			}
		}
		p.q[p.head] = pacedPkt{}
		p.head++
		p.room.Signal()
		p.mu.Unlock()
		k.next.Write(k.h, k.b, nil)
		if p.mu.Lock(); k.h.Marker {
			p.peak.ends = append(p.peak.ends[max(0, len(p.peak.ends)-missEnds):], p.now())
		}
	}
}

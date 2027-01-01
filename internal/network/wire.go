package network

// Pengukur dan pengirim video satu sesi, untuk bitrate mode Otomatis: lewat internet (flowctl.go), dan dengan perlakuan LAN (lebar
// jalurnya untuk lanclimb.go, antreannya untuk RateCtl). Tiap paket diberi nomor urut
// seluruh sambungan (transport-cc), yang sejak dulu sudah disepakati di SDP. Chrome lalu melaporkan nasib dan waktu tiba tiap
// paket ±16 kali per detik, dan selama itu tidak mengirim REMB. Dari sini datang satu-satunya bukti tentang jaringannya: berapa
// yang sampai, dan berapa lama paketnya mengantre.
//
// Yang bukan gambar baru diatur di sini juga: kiriman ulang dijatah di semua mode, dan jalurnya diuji dengan isian (quiz). Paket
// gambarnya sampai di sini sesudah disebar pacer (sendpace.go). Semua ingatannya berukuran tetap, jadi pengontrol yang diam atau berbohong tidak bisa membesarkannya.

import (
	"encoding/binary"
	"io"
	"slices"
	"sync"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/transport/v5/packetio"
)

const (
	TransportCCURI = "http://www.ietf.org/id/draft-holmer-rmcat-transport-wide-cc-extensions-01"

	wireRing = 32768 // paket terakhir yang diingat, setengah putaran nomor 16 bit

	// ResendMemory = paket gambar terakhir yang masih bisa dikirim ulang (nack.ResponderSize), di semua mode: 0,3 detik di 500 Mbps, 3
	// detik di 56. Bawaan pion 1024, yaitu 0,17 detik di 56 Mbps. Yang lebih lama dari ini tidak tertolong, dan permintaannya tidak
	// pernah sampai ke again, jadi keyframe-nya pun tidak diminta dari sini.
	ResendMemory = 16384

	wireSlot   = 100 * time.Millisecond // kiriman dan laporannya dijumlahkan per selang ini
	wireSlots  = 64
	wireLate   = 3 * time.Second // selang yang laporannya belum datang selama ini dilepas: nasibnya tidak diketahui
	wireHeader = 38              // IP, UDP, dan tanda SRTP di tiap paket (byte)

	tornAfter   = 800 * time.Millisecond // paket yang selama ini masih diminta tidak akan tertolong: browser memintanya sepuluh kali selama ±1 detik, lalu baru minta keyframe sesudah 3 detik
	tornMost    = 2                      // sekian kali dalam tornSpan: kiriman ulangnya memang tidak muat di samping gambarnya
	tornSpan    = 90 * time.Second
	tornRest    = 3 * time.Second      // jeda antar-keyframe karenanya, berlipat bila terus terjadi: jalurnya memang tidak muat
	resendTwice = 8 * time.Millisecond // di jalur tanpa antrean kiriman ulang dikirim dua kali: yang kedua sesudah ini
	stillKbps   = 200                  // salinan selama layar diam paling banyak segini

	// Sesudah gerakan berhenti, paket terakhirnya dikirim lagi sesudah selama ini, dua kali: kalau yang terakhir hilang, penerima
	// baru tahu waktu frame berikutnya datang, dan di layar yang diam itu sedetik kemudian.
	tailWait = 45 * time.Millisecond
	tailMost = 2

	resendShare = 4 // kiriman ulang paling banyak sebagian ini dari batasnya

	quizTick  = 5 * time.Millisecond
	quizCell  = 20 * time.Millisecond  // hasil ujian dijumlahkan per selang ini
	quizLook  = 6                      // sebanyak ini selang terakhir yang dinilai bersama
	quizStep  = 200 * time.Millisecond // kirimannya dinaikkan bertahap: paling cepat tiap selama ini, sesudah yang sekarang dilaporkan sampai ...
	quizGrow  = 1.4                    // ... sekian kali lipat
	quizSoft  = 1.15                   // selagi gambarnya ramai: lebih pelan, supaya yang kelewatan sedikit
	quizLeak  = 0.2                    // kehilangan sebanyak ini lebih daripada biasanya: jalurnya penuh
	quizRise  = 20 * time.Millisecond  // antrean sepanjang ini: jalurnya penuh
	quizExtra = 300 * time.Millisecond // selama layarnya diam diteruskan sebentar lagi, supaya lebar jalurnya terukur
	quizWake  = 8000                   // byte gambar per selang wireSlot: layarnya tidak diam lagi
	quizPast  = 16                     // paket gambar terakhir yang disimpan untuk isian
)

// WireClock = jam untuk waktu kirim; Windows memakai yang lebih halus (PreciseNow).
var (
	wireStart = time.Now()
	WireClock = func() time.Duration { return time.Since(wireStart) }
)

const noKey = -1 << 62 // belum ada keyframe

const (
	pktArrived = 1 + iota
	pktLost
)

type wirePkt struct {
	seq    int64 // nomor urut penuh
	at     time.Duration
	slot   int64
	size   int32
	copied bool
	fill   bool  // isian ujian, bukan gambar
	state  uint8 // 0 = belum dilaporkan
}

// wireSum = satu selang wireSlot, menurut waktu kirim. Semuanya tentang gambar, kecuali wire.
type wireSum struct {
	n              int64
	enc, own, wire int // byte: gambar; dengan kepala paketnya; dan semua yang keluar (kiriman ulang, salinan, dan isian juga)
	pkts, known    int // paket, dan yang sudah dilaporkan
	knownB, gotB   int // byte yang sudah dilaporkan, dan yang sampai
	once, lost     int // yang dilaporkan dan tidak disalin, dan yang hilang di antaranya
	transit        time.Duration
	timed          bool // transit terisi: waktu tempuh terpendek selang ini (selisih dua jam, hanya bisa dibandingkan)
}

// bucket = jatah byte yang terisi terus-menerus.
type bucket struct {
	left float64
	at   time.Duration
}

func (b *bucket) take(now time.Duration, kbps, most, want int) bool { // most = simpanan terbanyak (byte)
	b.left = min(b.left+float64(kbps)*125*(now-b.at).Seconds(), float64(most))
	b.at = now
	if b.left < float64(want) {
		return false
	}
	b.left -= float64(want)
	return true
}

// wireOut = ke mana paketnya ditulis.
type wireOut struct {
	next interceptor.RTPWriter
	ssrc uint32 // aliran gambarnya
	id   uint8  // nomor ekstensi transport-cc
	rtx  uint32 // aliran kiriman ulang; 0 = pengontrolnya tidak punya
	pt   uint8
}

// resentPkt = satu paket yang diminta lagi.
type resentPkt struct {
	seq       uint16
	first, at time.Duration // pertama kali diminta, terakhir kali dikirim
}

type wire struct {
	Now   func() time.Duration
	later func(time.Duration, func())

	Mu    sync.Mutex
	On    bool // paketnya diberi nomor
	probe bool // milik FlowCtl: isian dan pengulangan paket terakhir boleh
	out   wireOut
	seq   int64
	ring  []wirePkt
	slots [wireSlots]wireSum
	taken int64         // selang terakhir yang sudah diserahkan take
	seen  time.Duration // waktu kirim terbaru yang sudah dilaporkan
	heard bool          // pernah ada laporan sejak dinyalakan (since, dari paket first)
	since time.Duration
	first int64 // paket sampai nomor ini tidak dihitung: dikirim sebelum dinyalakan, atau lewat jalur yang sudah mati (skip)
	ref   int64 // waktu acuan laporan terakhir (64 ms), dibuka dari 24 bit

	limit  int  // kbps; 0 = belum diketahui, jadi belum ada jatah
	spare  int  // kbps, jatah kiriman ulang; dua kalinya bila tidak ada antrean
	calm   bool // tidak ada antrean: kiriman ulang dikirim dua kali
	still  bool // layar diam: tiap paket disalin
	resend bucket
	copies bucket
	// torn = ada paket yang sudah lama diminta dan belum juga sampai, jadi gambarnya tidak akan utuh lagi tanpa keyframe
	resent  [1024]resentPkt
	lag     time.Duration    // dari paket dikirim sampai laporannya datang: RTT, termasuk antreannya
	near    [2]time.Duration // ... yang terpendek semenit ini dan semenit sebelumnya: RTT tanpa antreannya
	nearAt  time.Duration
	torn    bool
	tornAt  time.Duration
	tornGap time.Duration
	tears   []time.Duration // kejadian semacam itu dalam tornSpan terakhir
	rtp     int64           // nomor RTP penuh paket gambar terakhir
	key     int64           // ... dan paket pertama keyframe terakhir: yang sebelum itu tidak perlu dikirim ulang lagi

	train trainMeter
	jam   jamMeter

	tail   rtp.Packet // paket gambar terakhir
	tailAt time.Duration
	tails  int // sudah dikirim lagi sekian kali
	tailOn bool

	rtxSeq uint16 // nomor RTP aliran kiriman ulang: isian ikut memakainya, jadi pion tidak bisa lagi menomorinya sendiri
	past   []rtp.Packet
	quiz   *quiz
}

// trainMeter mengukur lebar jalur dari paket yang keluar beruntun: di belakang bagian yang paling sempit jaraknya merenggang.
// Gambar yang ada sudah cukup, tidak ada kiriman tambahan.
type trainMeter struct {
	seq     int64
	out, in time.Duration // waktu kirim dan tiba paket seq
	bytes   int
	span    time.Duration
}

const (
	trainGap  = 300 * time.Microsecond // paket yang dikirim lebih jauh dari ini tidak lagi beruntun
	trainMin  = 500000                 // byte per pengukuran
	trainWide = 10000000               // kbps: semuanya tiba sekaligus, lebih cepat dari yang bisa diukur
)

func (m *trainMeter) add(seq int64, out, in time.Duration, size int32) {
	if seq == m.seq+1 && out-m.out < trainGap {
		m.bytes += int(size)
		m.span += in - m.in
	}
	m.seq, m.out, m.in = seq, out, in
}

func (m *trainMeter) read() (kbps int) {
	if m.bytes < trainMin {
		return 0
	}
	kbps = trainWide
	if m.span > 0 {
		kbps = min(kbps, int(float64(m.bytes)*8/1000/m.span.Seconds()))
	}
	m.bytes, m.span = 0, 0
	return kbps
}

// jamMeter = antrean yang tumbuh di perlakuan LAN, dari waktu tempuh paketnya. Paket yang bernomor membuat Chrome berhenti mengirim
// perkiraannya sendiri (REMB), jadi tanpa ini Wi-Fi yang memburuk baru ketahuan waktu antreannya meluap.
type jamMeter struct {
	n        int64
	low      time.Duration   // waktu tempuh terpendek selang wireSlot yang sekarang
	lows     []time.Duration // ... dan selang-selang sebelumnya sejak dibaca
	now, old time.Duration   // terpendek semenit ini, dan semenit sebelumnya
	at       time.Duration
	bytes    int
	first    time.Duration
	last     time.Duration
}

const (
	jamQueue = 40 * time.Millisecond // antrean sepanjang ini ...
	jamGrow  = 20 * time.Millisecond // ... yang dalam sedetik tumbuh sebanyak ini
	jamFit   = 0.85                  // batas sesudahnya, dibanding yang sampai
)

func (m *jamMeter) add(out, transit time.Duration, size int32) {
	if n := int64(out / wireSlot); n != m.n {
		if m.n != 0 && len(m.lows) < 64 {
			m.lows = append(m.lows, m.low)
		}
		m.n, m.low = n, transit
	}
	m.low = min(m.low, transit)
	in := out + transit
	if m.bytes == 0 {
		m.first = in
	}
	m.bytes, m.last = m.bytes+int(size), max(m.last, in)
}

// read = yang sampai (kbps) bila antreannya sedang tumbuh, atau sudah penuh (lossy: paketnya juga hilang); selain itu 0. Dipanggil
// tiap detik.
func (m *jamMeter) read(now time.Duration, lossy bool) (kbps int) {
	if k := len(m.lows); k >= 4 {
		low := slices.Min(m.lows)
		if m.at == 0 || now-m.at >= 2*time.Minute { // lama diam: kedua jamnya sudah bergeser
			m.now, m.old, m.at = low, low, now
		} else if now-m.at >= time.Minute {
			m.old, m.now, m.at = m.now, low, now
		}
		end := min(m.lows[k-1], m.lows[k-2])
		span := m.last - m.first
		// Waktu tempuh yang sekali melompat lalu tetap (pindah titik akses) bukan antrean: sesudah kenaikan terbesarnya ia datar. Yang
		// melompat di akhir detik belum bisa dibedakan, dan dianggap antrean: Wi-Fi yang memburuk jauh lebih sering, dan tiap detik terasa.
		need, top := jamGrow*time.Duration(k)/10, 1
		for i := 2; i < k; i++ {
			if m.lows[i]-m.lows[i-1] > m.lows[top]-m.lows[top-1] {
				top = i
			}
		}
		flat := k-top > 3 && end-m.lows[top] < need/4
		grown := end-min(m.lows[0], m.lows[1]) >= need && !flat
		if end-min(m.now, m.old) >= jamQueue && (grown || lossy) && span >= 3*wireSlot {
			kbps = int(float64(m.bytes) * 8 / 1000 / span.Seconds())
		}
		m.now = min(m.now, low)
	}
	m.lows, m.bytes, m.last = m.lows[:0], 0, 0
	return
}

func NewWire() *wire {
	return &wire{key: noKey, Now: WireClock, later: func(d time.Duration, f func()) { time.AfterFunc(d, f) }}
}

func (w *wire) slot(now time.Duration) *wireSum {
	n := int64(now / wireSlot)
	s := &w.slots[n%wireSlots]
	if s.n != n {
		*s = wireSum{n: n}
	}
	return s
}

// Start menyalakan nomor paket dan mulai mengukur dari awal; stop mematikannya. probe = untuk FlowCtl.
func (w *wire) Start(probe bool) {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	w.nearAt, w.near = 0, [2]time.Duration{}
	w.probe, w.train, w.jam, w.key = probe, trainMeter{}, jamMeter{}, noKey
	w.On, w.ring, w.slots = true, make([]wirePkt, wireRing), [wireSlots]wireSum{}
	w.torn, w.tornAt, w.tornGap, w.tears = false, w.Now()-time.Hour, tornRest, nil
	w.taken, w.seen, w.heard, w.quiz = int64(w.Now()/wireSlot)-1, 0, false, nil
	w.since, w.first = w.Now(), w.seq
}

// skip: jalur yang lama mati, dan sekarang ada jalur yang baru. Yang sudah dikirim hilang karena itu, dan laporannya baru datang lewat jalur yang
// baru: tidak dihitung, supaya tidak dikira penuh. Lebar, jarak, dan kerusakan gambar yang lama juga tidak berlaku lagi.
func (w *wire) skip() {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	if !w.On {
		return
	}
	w.first, w.taken = w.seq, max(w.taken, int64(w.Now()/wireSlot))
	w.nearAt, w.near, w.train, w.jam, w.quiz = 0, [2]time.Duration{}, trainMeter{}, jamMeter{}, nil
	w.torn, w.tears = false, nil
}

func (w *wire) Stop() {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	w.On, w.probe, w.ring, w.quiz, w.past = false, false, nil, nil, nil
}

// ResendSpare = jatah kiriman ulang di luar FlowCtl. Di jaringan yang sama separuh batasnya: switch dengan buffer kecil membuang banyak
// paket sekaligus, dan dengan seperempatnya gambar bisa berhenti lebih dari dua detik.
func ResendSpare(kbps int, sameNet bool) int {
	if sameNet {
		return kbps / 2
	}
	return kbps / resendShare
}

// Budget memasang jatah untuk detik berikutnya. spare = kbps untuk kiriman ulang.
func (w *wire) Budget(limit, spare int, still, calm bool) {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	w.limit, w.spare, w.still, w.calm = limit, spare, still, calm
}

// Silent: pengontrolnya tidak pernah melapor (versi yang tidak punya transport-cc), jadi tidak ada yang bisa dibuktikan.
func (w *wire) Silent() bool {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	return w.On && !w.heard && w.seq-w.first > 100 && w.Now()-w.since > wireLate
}

// number memberi satu paket nomor transport-cc dan mencatatnya. mu dipegang.
func (w *wire) number(h *rtp.Header, now time.Duration, size int, copied, fill bool) {
	w.seq++
	if b, err := (rtp.TransportCCExtension{TransportSequence: uint16(w.seq)}).Marshal(); err == nil && w.out.id > 0 {
		h.SetExtension(w.out.id, b)
	}
	if w.quiz != nil && !w.quiz.done {
		if c := w.quiz.cell(now); c != nil {
			c.sent += size
		}
		// gambar dan kiriman ulang mengurangi isiannya: jumlahnya yang tetap. Gambar besar dilunasi paling lama seperempat detik.
		w.quiz.owe = max(w.quiz.owe-float64(size), -w.quiz.total*125/4)
	}
	w.ring[w.seq%wireRing] = wirePkt{seq: w.seq, at: now, slot: int64(now / wireSlot), size: int32(size), copied: copied, fill: fill}
}

// write mengirim satu paket lewat out. main = paket gambar, selain itu kiriman ulang.
func (w *wire) write(h *rtp.Header, payload []byte, main bool, out wireOut) (int, error) {
	w.Mu.Lock()
	w.out = out
	if !main {
		return w.again(h, payload)
	}
	copied := w.On && w.picture(h, payload, w.Now())
	w.Mu.Unlock()
	if copied {
		h2, p2 := h.Clone(), append([]byte(nil), payload...)
		w.later(dupGap, func() { out.next.Write(&h2, p2, nil) })
	}
	return out.next.Write(h, payload, nil)
}

// picture mencatat satu paket gambar yang keluar sekarang; true = kirim salinannya juga. mu dipegang.
func (w *wire) picture(h *rtp.Header, payload []byte, now time.Duration) bool {
	size := len(payload) + h.MarshalSize() + wireHeader
	if w.rtp += int64(int16(h.SequenceNumber - uint16(w.rtp))); startsKey(payload) {
		w.key, w.torn = w.rtp, false
	}
	copied := w.still && w.copies.take(now, stillKbps, stillKbps*125/4, size)
	w.number(h, now, size, copied, false)
	s := w.slot(now)
	s.enc, s.own, s.wire, s.pkts = s.enc+len(payload), s.own+size, s.wire+size, s.pkts+1
	if copied {
		s.wire += size
	}
	if q := w.quiz; q != nil && q.quiet && s.own > quizWake { // layarnya bergerak lagi: yang hilang sekarang kelihatan
		if q.quiet = false; q.fail >= 0 {
			q.stopAt = min(q.stopAt, now)
		}
	}
	if w.padable() {
		w.tail.Header, w.tail.Payload = h.Clone(), append(w.tail.Payload[:0], payload...)
		if w.tailAt, w.tails = now+tailWait, 0; !w.tailOn {
			w.tailOn = true
			w.later(tailWait, w.ending)
		}
	}
	if len(payload) >= 600 && w.padable() {
		if len(w.past) < quizPast {
			w.past = append(w.past, rtp.Packet{})
		}
		p := &w.past[w.seq%int64(len(w.past))]
		p.Header, p.Payload = h.Clone(), append(p.Payload[:0], payload...)
	}
	return copied
}

// ending mengirim paket gambar terakhir sekali lagi bila sudah lama tidak ada yang sesudahnya.
func (w *wire) ending() {
	w.Mu.Lock()
	now := w.Now()
	if !w.On || !w.probe || w.tails >= tailMost {
		w.tailOn = false
		w.Mu.Unlock()
		return
	}
	if wait := w.tailAt - now; wait > 0 {
		w.Mu.Unlock()
		w.later(max(wait, time.Millisecond), w.ending)
		return
	}
	w.tails++
	w.tailAt = now + tailWait
	p, next := w.refill(&w.tail, now), w.out.next
	w.Mu.Unlock()
	next.Write(&p.Header, p.Payload, nil)
	w.later(tailWait, w.ending)
}

// refill = paket src sekali lagi lewat aliran kiriman ulang, bernomor transport-cc. mu dipegang.
func (w *wire) refill(src *rtp.Packet, now time.Duration) rtp.Packet {
	p := rtp.Packet{Header: src.Header.Clone(), Payload: append(binary.BigEndian.AppendUint16(make([]byte, 0, len(src.Payload)+2), src.SequenceNumber), src.Payload...)}
	p.SSRC, p.PayloadType, p.SequenceNumber = w.out.rtx, w.out.pt, w.rtxSeq
	w.rtxSeq++
	size := len(p.Payload) + p.Header.MarshalSize() + wireHeader
	w.number(&p.Header, now, size, false, true)
	w.slot(now).wire += size
	return p
}

// startsKey: paket ini membuka keyframe H.264 (SPS, sendiri atau di awal gabungan).
func startsKey(p []byte) bool {
	if len(p) > 3 && p[0]&0x1f == 24 {
		p = p[3:]
	}
	return len(p) > 0 && p[0]&0x1f == 7
}

// again = kiriman ulang yang diminta pengontrol: dijatah di semua mode, dan tidak menunggu di pacer, karena penerimanya sedang
// menunggunya. mu dipegang, dan dilepas di sini.
func (w *wire) again(h *rtp.Header, payload []byte) (int, error) {
	now, next, twice := w.Now(), w.out.next, false
	size := len(payload) + h.MarshalSize() + wireHeader
	rate, most := w.spare, w.limit*125*2/resendShare // simpanannya tetap 2 detik seperempat batasnya, sesempit apa pun sisanya
	if w.calm {
		rate, most = rate*2, most*2
	}
	n, known := h.SequenceNumber, true // tanpa RTX kiriman ulangnya paket yang sama persis
	if h.SSRC != w.out.ssrc {
		if known = len(payload) >= 2; known {
			n = binary.BigEndian.Uint16(payload)
		}
	}
	var r *resentPkt
	if w.On && known {
		if w.rtp-int64(uint16(w.rtp)-n) < w.key { // keyframe sesudahnya sudah menggantikannya
			w.Mu.Unlock()
			return len(payload), nil
		}
		r = &w.resent[n%uint16(len(w.resent))]
		if r.first == 0 || r.seq != n || now-r.first > 10*time.Second {
			r.seq, r.first, r.at = n, now, 0
		}
		if age := now - r.first; age >= tornAfter && (r.at == 0 || age > w.lag*5/4) { // masih diminta juga, padahal kiriman ulangnya sudah sempat sampai
			w.torn = true
		}
		// Yang sama baru dikirim lagi sesudah yang barusan sempat sampai: di antrean yang panjang pengontrolnya memintanya berkali-kali.
		if r.at > 0 && now-r.at < w.lag*3/4 {
			w.Mu.Unlock()
			return len(payload), nil
		}
	}
	if w.limit > 0 && !w.resend.take(now, rate, most, size) {
		w.Mu.Unlock()
		return len(payload), nil
	}
	if r != nil {
		r.at = now
	}
	if w.On {
		w.slot(now).wire += size
		twice = w.calm && w.resend.left > float64(most)/2 && w.resend.take(now, rate, most, size)
	}
	if h.SSRC != w.out.ssrc {
		h.SequenceNumber = w.rtxSeq
		w.rtxSeq++
	}
	if w.On && !twice { // ikut bernomor: selama ujian semua yang memakai jalurnya harus terhitung
		w.number(h, now, size, false, true)
	}
	w.Mu.Unlock()
	if twice {
		h2, p2 := h.Clone(), append([]byte(nil), payload...)
		w.later(resendTwice, func() { next.Write(&h2, p2, nil) })
	}
	return next.Write(h, payload, nil)
}

// quiz menguji jalurnya dengan isian: paket gambar yang sudah lewat dikirim lagi lewat aliran kiriman ulang, bernomor
// transport-cc, seperti pengirim di browser menguji jalurnya. Penerima melaporkannya lalu membuangnya. Isiannya melengkapi
// gambar sampai jumlahnya tetap, jadi bebannya tidak terputus walau layarnya diam: di sela-sela gambar pun jatah sembur pembatas
// penyedia tidak terisi lagi, dan yang hilang bukan gambarnya.
type quiz struct {
	from, stopAt time.Duration // stopAt: jalurnya penuh, isiannya berhenti saat ini (0 = belum)
	total        float64       // kbps yang sedang dikirim bersama gambarnya
	most         float64
	hold         time.Duration // selama ini di most
	full         time.Duration // most tercapai (0 = belum)
	base         time.Duration // waktu tempuh yang wajar ...
	jitter       time.Duration // ... dan goyangannya
	loss         float64       // kehilangan yang wajar
	quiet        bool          // layarnya diam: yang hilang tidak kelihatan
	stepAt       time.Duration
	last         time.Duration
	owe          float64 // byte yang masih harus dikirim
	turn         int
	cells        []quizSum
	fail         int // selang pertama yang menunjukkan jalurnya penuh
	leak         bool
	done         bool
}

// quizSum = satu selang quizCell, menurut waktu kirim; gambar dan isian.
type quizSum struct {
	n, lost       int // yang sudah dilaporkan
	known, got    int // byte: yang sudah dilaporkan, dan yang sampai
	sent          int // byte yang keluar, dilaporkan atau belum
	low           time.Duration
	first, latest time.Duration // waktu tiba
}

// quizDone = hasil satu ujian. rate = kbps yang sampai: di jalur yang penuh, lebarnya; selain itu yang diminta.
type quizDone struct {
	ok, leak bool
	rate     float64
	pkts     int
	sent     int // seluruh ujiannya: paket yang dilaporkan, dan yang hilang
	lost     int
}

// ask memulai ujian; false = belum bisa (tidak ada aliran kiriman ulang, atau belum ada paket yang cukup besar dan baru).
func (w *wire) ask(q quiz) bool {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	if !w.On || w.quiz != nil || !w.padable() || w.filling() < 0 {
		return false
	}
	now := w.Now()
	q.from, q.stepAt, q.last, q.fail = now, now, now, -1
	q.total = min(q.total, q.most)
	if q.total >= q.most {
		q.full = now
	}
	w.quiz = &q
	w.later(quizTick, func() { w.fill(&q) })
	return true
}

// padable: pengontrol ini menerima isian. mu dipegang.
func (w *wire) padable() bool { return w.probe && w.out.rtx != 0 && w.out.id != 0 }

// filling = paket di past yang dipakai berikutnya; -1 = tidak ada. Yang terlalu lama tidak dipakai: nomornya sudah berputar. mu
// dipegang.
func (w *wire) filling() int {
	turn := 0
	if w.quiz != nil {
		turn = w.quiz.turn
	}
	for i := range w.past {
		k := (turn + i) % len(w.past)
		if len(w.past[k].Payload) > 0 && w.newest()-w.past[k].SequenceNumber < 8192 {
			return k
		}
	}
	return -1
}

// newest = nomor RTP paket gambar terakhir yang disimpan. mu dipegang.
func (w *wire) newest() (seq uint16) {
	for i, p := range w.past {
		if i == 0 || int16(p.SequenceNumber-seq) > 0 {
			seq = p.SequenceNumber
		}
	}
	return
}

// fill dipanggil tiap quizTick selama ujian q berjalan.
func (w *wire) fill(q *quiz) {
	w.Mu.Lock()
	if q == nil || w.quiz != q || q.done {
		w.Mu.Unlock()
		return
	}
	now := w.Now()
	stopped := q.stopAt > 0 && now >= q.stopAt
	if stopped && (w.seen >= q.stopAt || now-q.stopAt > 1500*time.Millisecond) {
		q.done = true
		w.Mu.Unlock()
		return
	}
	var send []rtp.Packet
	if !stopped {
		if q.full == 0 && now >= q.stepAt+quizStep && w.seen >= q.stepAt+quizLook*quizCell {
			grow := quizGrow
			if !q.quiet {
				grow = quizSoft
			}
			q.total, q.stepAt = min(q.total*grow, q.most), now
			if q.total == q.most {
				q.full = now
			}
		}
		if q.full > 0 && now-q.full >= q.hold && q.stopAt == 0 {
			q.stopAt = now
		}
		rate := q.total * 125
		q.owe = min(q.owe+rate*(now-q.last).Seconds(), rate*0.03)
		for q.owe > 0 {
			k := w.filling()
			if k < 0 {
				break
			}
			q.turn = k + 1
			send = append(send, w.refill(&w.past[k], now)) // number menguranginya dari owe
		}
	}
	q.last = now
	next := w.out.next
	w.Mu.Unlock()
	for i := range send {
		next.Write(&send[i].Header, send[i].Payload, nil)
	}
	w.later(quizTick, func() { w.fill(q) })
}

// cell = selang ujian untuk paket yang dikirim pada at.
func (q *quiz) cell(at time.Duration) *quizSum {
	i := int((at - q.from) / quizCell)
	if at < q.from || i > 4096 {
		return nil
	}
	for len(q.cells) <= i {
		q.cells = append(q.cells, quizSum{})
	}
	return &q.cells[i]
}

// look menilai selang-selang terakhir yang sudah dilaporkan lengkap (sampai yang dikirim pada seen).
func (q *quiz) look(seen, now time.Duration) {
	end := min(int((seen-q.from)/quizCell), len(q.cells))
	if q.fail >= 0 || end < quizLook {
		return
	}
	for _, c := range q.cells[:end] {
		if c.n > c.lost {
			q.base = min(q.base, c.low)
		}
	}
	n, lost, high := 0, 0, 0
	var lows []time.Duration
	for _, c := range q.cells[end-quizLook : end] {
		n, lost = n+c.n, lost+c.lost
		if c.n > c.lost && c.low >= q.base+q.jitter+quizRise {
			high++
		}
		if c.n > c.lost {
			lows = append(lows, c.low)
		}
	}
	if k := len(lows); high >= quizLook-1 && lows[k-1] < lows[0]+quizRise/2 && slices.Min(lows) < q.base+q.jitter+3*quizRise {
		high = 0 // goyangan sesaat: antrean sungguhan juga tumbuh
	}
	q.leak = n >= 12 && float64(lost) >= (q.loss+quizLeak)*float64(n)
	if !q.leak && high < quizLook-1 {
		return
	}
	q.fail = end - quizLook
	if q.stopAt == 0 || q.stopAt > now {
		if q.stopAt = now; q.leak && q.quiet {
			q.stopAt = now + quizExtra
		}
	}
}

// result menghitung lebar jalurnya sesudah semua laporannya datang.
func (q *quiz) result() (d quizDone) {
	from, end := q.fail, min(len(q.cells), int((q.stopAt-q.from)/quizCell)) // sesudah berhenti hanya ada gambarnya
	d.ok, d.leak = from < 0, q.leak
	if d.ok {
		from = max(0, end-int(2*time.Second/quizCell))
	} else {
		// selang yang masih terbawa sisa jatah atau antreannya dilewati
		for from+4 < end && from < q.fail+quizLook {
			from++
		}
	}
	for _, c := range q.cells {
		d.sent, d.lost = d.sent+c.n, d.lost+c.lost
	}
	got, known, sent := 0, 0, 0
	first, latest := time.Duration(0), time.Duration(0)
	from = min(from, end)
	for _, c := range q.cells[from:end] {
		sent += c.sent
		if c.n == 0 { // laporannya hilang: nasibnya dianggap sama dengan yang lain
			continue
		}
		d.pkts += c.n
		got, known = got+c.got, known+c.known
		if c.n > c.lost {
			if first == 0 {
				first = c.first
			}
			first, latest = min(first, c.first), max(latest, c.latest)
		}
	}
	if span := max(time.Duration(end-from)*quizCell, latest-first); span > 0 && known > 0 {
		d.rate = float64(sent) * float64(got) / float64(known) * 8 / 1000 / span.Seconds() / (1 - min(q.loss, 0.5))
	}
	return
}

// answer = hasil ujian yang sudah selesai, sekali saja. asking = masih berjalan.
func (w *wire) answer() (d quizDone, ready, asking bool) {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	if w.quiz == nil {
		return d, false, false
	}
	if !w.quiz.done {
		return d, false, true
	}
	d = w.quiz.result()
	w.quiz = nil
	return d, true, false
}

// load = gambar yang keluar selama span terakhir, kbps dengan kepala paketnya.
func (w *wire) load(span time.Duration) float64 {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	now, sum := int64(w.Now()/wireSlot), 0
	for n := now - int64(span/wireSlot); n <= now; n++ {
		if s := &w.slots[(n%wireSlots+wireSlots)%wireSlots]; s.n == n {
			sum += s.own
		}
	}
	return float64(sum) * 8 / 1000 / span.Seconds()
}

// trip = RTT jalurnya tanpa antrean, menurut laporan semenit dua menit terakhir; 0 = belum terukur.
func (w *wire) trip() time.Duration {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	return min(w.near[0], w.near[1])
}

// Broken: gambarnya tidak akan utuh lagi tanpa keyframe. Sekali per kejadian, jadi ditanyakan hanya bila keyframe-nya bisa dibuat.
func (w *wire) Broken() (torn bool) {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	if !w.torn {
		return false
	}
	w.torn = false
	now := w.Now()
	w.tears = slices.DeleteFunc(w.tears, func(at time.Duration) bool { return now-at > tornSpan })
	if n := len(w.tears); n == 0 || now-w.tears[n-1] > 2*time.Second { // yang berdekatan itu satu kejadian
		w.tears = append(w.tears, now)
	}
	if now-w.tornAt > time.Minute {
		w.tornGap = tornRest
	}
	if now-w.tornAt < w.tornGap {
		return false
	}
	w.tornAt, w.tornGap = now, min(w.tornGap*2, time.Minute)
	return true
}

// tearing: gambarnya berkali-kali rusak belakangan ini. Hitungannya mulai lagi sesudah ini.
func (w *wire) tearing() bool {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	if len(w.tears) < tornMost || w.Now()-w.tears[0] > tornSpan {
		return false
	}
	w.tears = nil
	return true
}

// canAsk: pengontrol ini bisa diuji dengan isian.
func (w *wire) canAsk() bool {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	return w.padable()
}

// Width = lebar jalur yang terukur sejak terakhir dipanggil (kbps); 0 = gambarnya belum cukup banyak.
func (w *wire) Width() int {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	return w.train.read()
}

// Jammed = bitrate yang masih muat bila antrean jalurnya sedang tumbuh atau penuh (kbps gambar); 0 = tidak.
func (w *wire) Jammed(loss float64) int {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	return int(jamFit * 0.94 * float64(w.jam.read(w.Now(), loss >= rateLossBad)))
}

// Feedback mencatat satu laporan transport-cc. Laporan yang hilang berarti nasib paketnya tidak diketahui, bukan hilang.
func (w *wire) Feedback(p *rtcp.TransportLayerCC) {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	if !w.On || w.seq == 0 {
		return
	}
	ref := int64(p.ReferenceTime)
	if w.heard { // 24 bit, berputar tiap ±12 hari
		ref = w.ref + int64(int32(uint32(ref-w.ref)<<8)>>8)
	}
	w.ref, w.heard = ref, true
	at := time.Duration(ref) * 64 * time.Millisecond
	seq := w.seq - int64(uint16(w.seq)-p.BaseSequenceNumber)
	left, deltas, was := int(p.PacketStatusCount), p.RecvDeltas, w.seen
	one := func(sym uint16) {
		if left <= 0 {
			return
		}
		left--
		got := sym == rtcp.TypeTCCPacketReceivedSmallDelta || sym == rtcp.TypeTCCPacketReceivedLargeDelta
		if got {
			if len(deltas) == 0 {
				left = 0
				return
			}
			at += time.Duration(deltas[0].Delta) * time.Microsecond
			deltas = deltas[1:]
		}
		q := seq
		seq++
		if q <= w.first || q > w.seq {
			return
		}
		k := &w.ring[q%wireRing]
		if k.seq != q || k.state == pktArrived || (k.state == pktLost && !got) {
			return
		}
		if got {
			w.train.add(q, k.at, at, k.size)
			w.jam.add(k.at, at-k.at, k.size)
		}
		w.seen = max(w.seen, k.at)
		if w.quiz != nil && !w.quiz.done {
			if c := w.quiz.cell(k.at); c != nil {
				c.add(k, got, at)
			}
		}
		if s := &w.slots[k.slot%wireSlots]; s.n == k.slot && !k.fill {
			s.add(k, got, at-k.at)
		}
		if k.state = pktLost; got {
			k.state = pktArrived
		}
	}
	for _, c := range p.PacketChunks {
		switch c := c.(type) {
		case *rtcp.RunLengthChunk:
			for i := 0; i < int(c.RunLength) && left > 0; i++ {
				one(c.PacketStatusSymbol)
			}
		case *rtcp.StatusVectorChunk:
			for _, sym := range c.SymbolList {
				one(sym)
			}
		}
	}
	now := w.Now()
	if w.seen > was {
		took := now - w.seen
		w.lag += (took - w.lag) / 4
		if w.nearAt == 0 {
			w.near, w.nearAt = [2]time.Duration{took, took}, now
		} else if now-w.nearAt >= time.Minute {
			w.near, w.nearAt = [2]time.Duration{took, w.near[0]}, now
		}
		w.near[0] = min(w.near[0], took)
	}
	if w.quiz != nil && !w.quiz.done {
		w.quiz.look(w.seen, now)
	}
}

// add mencatat nasib paket k: sampai pada at, atau hilang. Yang tadinya dilaporkan hilang bisa menyusul.
func (c *quizSum) add(k *wirePkt, got bool, at time.Duration) {
	if k.state == 0 {
		c.n++
		c.known += int(k.size)
		if !got {
			c.lost++
		}
	} else if got {
		c.lost--
	}
	if !got {
		return
	}
	if transit := at - k.at; c.got == 0 || transit < c.low {
		c.low = transit
	}
	if c.got == 0 || at < c.first {
		c.first = at
	}
	c.latest = max(c.latest, at)
	c.got += int(k.size)
}

func (s *wireSum) add(k *wirePkt, got bool, transit time.Duration) {
	if k.state == 0 {
		s.known++
		s.knownB += int(k.size)
		if !k.copied {
			s.once++
			if !got {
				s.lost++
			}
		}
	} else if got && !k.copied {
		s.lost--
	}
	if !got {
		return
	}
	s.gotB += int(k.size)
	if !s.timed || transit < s.transit {
		s.transit, s.timed = transit, true
	}
}

// take = selang yang laporannya sudah lengkap (atau tidak akan datang lagi) sejak terakhir dipanggil, menurut urutan kirim.
func (w *wire) take() (out []wireSum) {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	now := w.Now()
	w.taken = max(w.taken, int64(now/wireSlot)-wireSlots+2)
	for {
		end := time.Duration(w.taken+2) * wireSlot
		if end > now || (w.seen < end && now-end < wireLate) {
			return out
		}
		w.taken++
		if s := w.slots[w.taken%wireSlots]; s.n == w.taken && s.pkts > 0 {
			out = append(out, s)
		}
	}
}

// RtxWires = wire tiap sesi menurut nomor aliran kiriman ulangnya. Chrome mengalamatkan laporan transport-cc ke aliran paket
// terakhir yang ia terima, dan yang dialamatkan ke aliran kiriman ulang dibuang pion tanpa dibaca siapa pun. Selama ujian hampir
// semuanya begitu.
var RtxWires sync.Map // uint32 -> *wire

// ReportBuffer = penyangga paket masuk untuk webrtc.SettingEngine.BufferFactory: sama dengan bawaan pion, tetapi laporan yang
// dialamatkan ke aliran kiriman ulang dibaca.
func ReportBuffer(kind packetio.BufferPacketType, ssrc uint32) io.ReadWriteCloser {
	b := &tapBuffer{Buffer: packetio.NewBuffer()}
	if kind == packetio.RTPBufferPacket {
		b.SetLimitSize(1000 * 1000)
		return b
	}
	b.SetLimitSize(100 * 1000)
	b.tap = func(p []byte) {
		w, ok := RtxWires.Load(ssrc)
		if !ok {
			return
		}
		pkts, err := rtcp.Unmarshal(p)
		if err != nil {
			return
		}
		for _, p := range pkts {
			if p, ok := p.(*rtcp.TransportLayerCC); ok {
				w.(*wire).Feedback(p)
			}
		}
	}
	return b
}

type tapBuffer struct {
	*packetio.Buffer
	tap func([]byte)
}

func (b *tapBuffer) Read(p []byte) (int, error) {
	n, _, err := b.Buffer.Read(p, nil)
	return n, err
}

func (b *tapBuffer) Write(p []byte) (int, error) { return b.WriteWithAttributes(p, nil) }

func (b *tapBuffer) ReadWithAttributes(p []byte, a packetio.Attributes) (int, packetio.Attributes, error) {
	return b.Buffer.Read(p, a)
}

func (b *tapBuffer) WriteWithAttributes(p []byte, a packetio.Attributes) (int, error) {
	if b.tap != nil {
		b.tap(p)
	}
	return b.Buffer.Write(p, a)
}

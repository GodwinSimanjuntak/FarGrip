package network

// Paket cadangan (FEC) untuk gambar yang lewat internet. Paket yang hilang di jalan baru datang lagi satu perjalanan bolak-balik sesudah
// diminta, dan sampai itu gambarnya berhenti. Dulu itu ditutupi dengan menahan semua gambar di pengontrol (DelayCtl): 20 ms, dan 60 sampai
// 200 ms begitu setengah persen paketnya hilang, jadi mouse dan ketikan terasa lambat. Dengan paket cadangan yang hilang itu dihitung
// dari paket di sekitarnya, begitu gambarnya selesai tiba, jadi gambarnya boleh langsung tampil.
//
// Formatnya FlexFEC-03, yang diterima Chrome, Edge, dan WebView2 tanpa bantuan halamannya, jadi juga oleh pengontrol versi lama: tiap paket
// cadangan = XOR beberapa paket gambar, dan penerimanya mengembalikan yang hilang dari cadangan yang tinggal kurang satu. Browser yang tidak
// mengenalnya tidak menyebutnya di jawaban SDP, dan tidak dikirimi.
//
// Susunannya yang menentukan (BUG-81). Dulu paketnya dibagi habis: tiap paket dijaga satu cadangan, jadi dua yang hilang di cadangan yang sama
// sudah tidak tertolong. Sekarang tiap paket dijaga beberapa cadangan (shield), dan cadangannya ikut menjaga yang tepat sebelumnya: potongan
// sebelumnya di gambar yang besar (fecPiece), dan gambar-gambar sebelumnya. Jadi yang tetap tidak tertolong biasanya kembali sesaat
// kemudian, dan gambar yang besar tidak lebih sering tersendat daripada yang kecil. Banyaknya menurut kehilangannya (spares), dan tempatnya
// diambil dari gambarnya bila tidak muat di sampingnya (FecCtl). Terukur di Chromium lewat jalur 30 Mbps, 12% hilang di kedua arah: gambar
// 12 Mbps tidak tersendat dan tampil 50 ms sesudah dikirim, sama dengan jalur yang bersih (47).
//
// Cadangannya dibuat paling akhir, sesudah pacer dan nomor paket (wire): penerimanya menghitung yang hilang byte demi byte. Lalu ia antre
// di pacer yang sama, karena yang dilepas sekaligus di belakang gambarnya tumpah di antrean router yang pendek. Ia tidak bernomor, jadi
// tidak ikut dilaporkan dan tidak dinilai FlowCtl.

import (
	"crypto/subtle"
	"encoding/binary"
	"math"
	bit "math/bits"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

const (
	FecPT     = 118                    // nomor formatnya di SDP
	fecGroup  = 46                     // paket paling banyak yang dijangkau satu cadangan: lebih dari itu kepalanya 32 byte, dan paketnya melewati MTU VPN (1280)
	fecHeader = 24                     // byte: kepala cadangannya selain itu
	fecPiece  = 16                     // gambar yang lebih besar dijaga sepotong demi sepotong: tiap potongan ikut menjaga potongan-potongan sebelumnya
	fecBack   = 100 * time.Millisecond // gambar yang lebih lama tidak ikut dijaga: sudah utuh, atau kiriman ulangnya hampir tiba
	fecBurst  = 250 * time.Millisecond // jatah yang tersimpan paling banyak: gambar yang besar pun terjaga

	fecLeast = 0.005 // kehilangan yang ditutup paling sedikit segini, selama ada yang hilang ...
	fecCut   = 0.3   // ... dan paling banyak segini: di atas itu jalurnya putus, dan tidak ada cadangan yang cukup
	fecSpan  = 20    // dari sebanyak ini detik ramai terakhir ...
	fecDrips = 3     // ... di sekian detik ada paket yang hilang: cadangannya mulai dikirim
	fecHits  = 5     // ... atau sebanyak ini gambar dalam sedetik; jalur yang putus sebentar terhitung satu
	fecOften = 6     // ... dan di sekian detik: terus-menerus, jadi tanpa cadangan gambarnya ditahan (DelayCtl) ...
	fecHold  = 20    // ... sampai sekian detik sesudahnya

	// Hanya yang terbukti acak yang ditutup (peakMeter.spread): yang hilang karena jalurnya penuh bertambah banyak bila kirimannya ditambah.
	// Tempatnya dibagi dengan gambarnya, bersama-sama paling banyak sekian kali gambar di batasnya.
	fecPlus   = 1.25
	fecAsked  = 1.3                   // sesudah naik: ujiannya terbawa di 1/0,7 kali batasnya
	fecDouble = 2.0                   // di batas awalnya atau di bawahnya: itu dipilih supaya aman, bukan karena jalurnya
	fecFull   = 0.85                  // lebar jalurnya terukur: sisanya untuk kiriman ulang dan lonjakan gambarnya
	fecQueue  = 40 * time.Millisecond // antreannya berisi: tidak menambah apa pun, hanya membagi

	fecTrial = 6   // sesudah sekian detik ramai dinilai: kalau sejak itu lebih banyak yang hilang, tidak ditambah ...
	fecBar   = 300 // ... selama ini, dan berlipat tiap kali terjadi lagi

	fecShrink = 0.45             // gambarnya paling sedikit sebagian ini dari batasnya
	FecVideo  = 1600             // ... dan segini (kbps): di bawah itu tulisan yang bergerak tidak terbaca
	fecLight  = 0.01             // yang hilang kurang dari ini cukup dengan sisanya: gambarnya hanya memberi tempat bila lebar jalurnya terukur dan terpakai
	fecStep   = 0.08             // yang kurang dari ini tidak sepadan dengan encoder baru
	fecOnce   = 5                // detik ramai: yang sedekat ini satu kejadian
	fecRaise  = 3                // detik ramai yang cukup dengan lebih sedikit sebelum gambarnya diberi tempat lagi, berlipat tiap kali terulang
	fecExcuse = 10 * time.Second // yang terbukti acak dimaafkan selama ini, dan diperpanjang selama masih terbukti
	fecRecall = 30 * time.Minute // kehilangan di jalur yang sama diingat selama ini untuk sesi berikutnya
)

// RegisterVideoFEC menawarkan aliran paket cadangan di SDP.
func RegisterVideoFEC(m *webrtc.MediaEngine) error {
	return m.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeFlexFEC03, ClockRate: 90000, SDPFmtpLine: "repair-window=10000000"},
		PayloadType:        FecPT,
	}, webrtc.RTPCodecTypeVideo)
}

// fecSenders = pembuat cadangan tiap aliran gambar yang pengontrolnya menerimanya, menurut SSRC gambarnya.
var fecSenders sync.Map // uint32 -> *fecSender

func FecOf(ssrc uint32) *fecSender {
	f, _ := fecSenders.Load(ssrc)
	s, _ := f.(*fecSender)
	return s
}

// FecFactory: stream memberi pacer aliran gambarnya; nil = cadangannya langsung dikirim.
type FecFactory struct{ Stream func(uint32) *StreamCtl }

func (x FecFactory) NewInterceptor(string) (interceptor.Interceptor, error) {
	return &fecBinder{x: x}, nil
}

type fecBinder struct {
	interceptor.NoOp
	x FecFactory
}

func (b *fecBinder) BindLocalStream(info *interceptor.StreamInfo, w interceptor.RTPWriter) interceptor.RTPWriter {
	if info.SSRCForwardErrorCorrection == 0 || info.PayloadTypeForwardErrorCorrection == 0 {
		return w
	}
	f := newFecSender(info.SSRC, info.SSRCForwardErrorCorrection, info.PayloadTypeForwardErrorCorrection)
	f.stream = b.x.Stream
	fecSenders.Store(info.SSRC, f)
	return f.writer(w)
}

func (*fecBinder) UnbindLocalStream(info *interceptor.StreamInfo) { fecSenders.Delete(info.SSRC) }

// spares = cadangan untuk potongan gambar sebanyak n paket yang kehilangannya loss. Dengan sebanyak ini paling banyak sepuluh gambar
// semenit masih menunggu gambar berikutnya, dan hampir tidak ada yang menunggu kiriman ulang. Potongan terakhir (last) tidak punya
// potongan lain di belakangnya yang ikut menjaganya, jadi butuh lebih banyak; kalau ia pendek, potongan sebelumnya ikut diperhitungkan.
func spares(n int, loss float64, last, cut bool) int {
	mean, root := float64(n)*loss, 2.4
	if last {
		if root = 3.8; cut {
			mean = (0.75*float64(n) + 0.25*fecPiece) * loss
		}
	}
	return min(fecGroup, int(math.Ceil(2.6*mean+root*math.Sqrt(mean)+0.63)))
}

// pictureSpares = cadangan untuk satu gambar sebanyak n paket.
func pictureSpares(n int, loss float64) (sum int) {
	cut := n > fecPiece
	for ; n > fecPiece; n -= fecPiece {
		sum += spares(fecPiece, loss, false, cut)
	}
	return sum + spares(n, loss, true, cut)
}

// shield membagi n paket ke m cadangan, dengan old paket sebelumnya; bit ke-i di hasil ke-k = paket i dijaga cadangan k, yang lama lebih
// dulu. Tiap paket masuk beberapa cadangan, isinya sama banyak, dan sebisanya tidak ada dua paket yang dijaga persis sama: keduanya
// hilang berarti tidak satu pun tertolong. seed mengubah susunannya, supaya yang tidak terpisahkan sekarang terpisahkan berikutnya.
func shield(n, old, m int, seed uint32) []uint64 {
	of, load := make([]uint64, m), make([]int, m)
	x := seed*2654435761 | 1
	pick := func(times int) (set uint64) { // yang isinya paling sedikit dulu
		for bit.OnesCount64(set) < min(times, m) {
			pick, best := 0, uint32(math.MaxUint32)
			for k := range m {
				x ^= x << 13
				x ^= x >> 17
				x ^= x << 5
				if v := x>>12 | uint32(load[k])<<20; set>>k&1 == 0 && v < best {
					pick, best = k, v
				}
			}
			set |= 1 << pick
		}
		return
	}
	put := func(i int, set uint64) {
		for k := range m {
			if set>>k&1 == 1 {
				of[k] |= 1 << i
				load[k]++
			}
		}
	}
	tenths, owe := min(5*(m+1), max(30, 2*m)), 0 // cadangan tiap paket, dalam persepuluhan: paling baik menurut percobaan
	used := make([]uint64, 0, n)
	for i := range n {
		owe += tenths
		set := pick(owe / 10)
		for _, more := range [...]int{0, 0, 0, -1, -1, 1, 1, -1, 1, -2, 2} { // yang sebanyak itu bisa habis terpakai: lalu yang jumlahnya lain
			if !slices.Contains(used, set) {
				break
			}
			if k := owe/10 + more; k > 0 && k <= m {
				set = pick(k)
			}
		}
		owe -= 10 * bit.OnesCount64(set)
		used = append(used, set)
		put(old+i, set)
	}
	clear(load)
	for j := range old { // yang hilang di antaranya biasanya dua atau tiga
		put(j, pick(1+min(1, m/8)))
	}
	return of
}

// fecPkt = satu paket gambar yang sudah keluar, seutuhnya.
type fecPkt struct {
	at  time.Duration
	seq uint16
	ts  uint32
	n   int
	raw [1500]byte
}

const rtpHead = 12 // byte kepala RTP yang tidak ikut di isi cadangannya

// fecSender membuat paket cadangan satu aliran gambar.
type fecSender struct {
	ssrc, spare uint32
	pt          uint8
	now         func() time.Duration
	stream      func(uint32) *StreamCtl // seperti di FecFactory
	last        atomic.Uint32

	mu    sync.Mutex
	loss  float64          // kehilangan yang harus tertutup; 0 = tidak dibuat
	kbps  int              // tempat untuk gambar dan cadangannya bersama ...
	left  bucket           // ... yang tersisa sesudah gambarnya ...
	least bucket           // ... dan sepersepuluhnya selalu untuk cadangan
	ring  [fecGroup]fecPkt // paket gambar terakhir, nomornya berurutan ...
	from  int              // ... mulai dari sini ...
	have  int              // ... sebanyak ini ...
	fresh int              // ... dan sekian yang terakhir belum punya cadangan
	cut   bool             // gambar yang sekarang sudah punya potongan sebelum ini
	seq   uint16
	turn  uint32
}

func newFecSender(ssrc, spare uint32, pt uint8) *fecSender {
	return &fecSender{ssrc: ssrc, spare: spare, pt: pt, now: WireClock, seq: 1000}
}

// writer = w, dengan cadangannya di belakang tiap gambar.
func (f *fecSender) writer(w interceptor.RTPWriter) interceptor.RTPWriter {
	return interceptor.RTPWriterFunc(func(h *rtp.Header, payload []byte, a interceptor.Attributes) (int, error) {
		spare := f.add(h, payload)
		n, err := w.Write(h, payload, a)
		var p *pacer
		out := w
		if f.stream != nil && len(spare) > 0 {
			if s := f.stream(f.ssrc); s != nil {
				p = s.Pace
				out = interceptor.RTPWriterFunc(func(h *rtp.Header, payload []byte, a interceptor.Attributes) (int, error) {
					s.Wire.beside(h.MarshalSize() + len(payload) + wireHeader)
					return w.Write(h, payload, a)
				})
			}
		}
		for i := range spare {
			p.extra(&spare[i].Header, spare[i].Payload, out)
		}
		return n, err
	})
}

// beside menghitung satu paket cadangan di ujian yang sedang berjalan: semua yang memakai jalurnya harus terhitung, seperti di number, kalau
// tidak jalurnya terbaca lebih sempit. Ia sendiri tidak bernomor: dengan 8 byte lagi yang penuh tidak muat di jalur VPN (1280).
func (w *wire) beside(size int) {
	if w == nil {
		return
	}
	w.Mu.Lock()
	defer w.Mu.Unlock()
	if w.quiz == nil || w.quiz.done {
		return
	}
	if c := w.quiz.cell(w.Now()); c != nil {
		c.sent += size
	}
	w.quiz.owe = max(w.quiz.owe-float64(size), -w.quiz.total*125/4)
}

// Set memasang kehilangan yang harus tertutup (0 = tanpa cadangan) dan tempatnya; aman untuk pengontrol yang tidak menerimanya (nil).
func (f *fecSender) Set(loss float64, kbps int) {
	if f == nil {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.loss, f.kbps = loss, kbps
}

func (f *fecSender) at(i int) *fecPkt { return &f.ring[(f.from+i)%fecGroup] }

// add mencatat satu paket yang akan keluar. Hasilnya cadangan yang menyusul di belakangnya, bila paket itu menutup gambarnya atau
// potongannya.
func (f *fecSender) add(h *rtp.Header, payload []byte) []rtp.Packet {
	if h.SSRC != f.ssrc || !newer(&f.last, h.SequenceNumber) { // kiriman ulang atau salinan
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	size := h.MarshalSize() + len(payload)
	usable := f.loss > 0 && size <= len(f.ring[0].raw)
	if !usable || f.have > 0 && h.SequenceNumber != f.at(f.have-1).seq+1 {
		f.have, f.fresh, f.cut = 0, 0, false
	}
	if !usable {
		return nil
	}
	if f.have == fecGroup {
		f.from, f.have = (f.from+1)%fecGroup, f.have-1
	}
	k := f.at(f.have)
	head, err := h.MarshalTo(k.raw[:])
	if err != nil {
		return nil
	}
	copy(k.raw[head:], payload)
	k.at, k.seq, k.ts, k.n = f.now(), h.SequenceNumber, h.Timestamp, size
	f.have, f.fresh = f.have+1, f.fresh+1
	burst := int(float64(f.kbps) * 125 * fecBurst.Seconds())
	f.left.take(k.at, f.kbps, burst, 0)
	f.left.left = max(f.left.left-float64(size+wireHeader), -float64(burst))
	if !h.Marker && f.fresh < fecPiece {
		return nil
	}
	n, m := f.fresh, spares(f.fresh, f.loss, h.Marker, f.cut)
	f.fresh, f.cut = 0, !h.Marker
	old, most := 0, 0 // gambar sebelumnya yang masih terjangkau dan masih berguna
	for old < min(f.have-n, fecGroup-n) && k.at-f.at(f.have-n-old-1).at < fecBack {
		old++
	}
	for i := f.have - n - old; i < f.have; i++ {
		most = max(most, f.at(i).n)
	}
	each := most + wireHeader + fecHeader
	for m > 0 && f.left.left < float64(m*each) && !f.least.take(k.at, f.kbps/10, burst/10, m*each) {
		m--
	}
	f.left.left -= float64(m * each)
	return f.protect(n, old, m)
}

// protect membuat m cadangan untuk n paket terakhir, dan old paket sebelum itu.
func (f *fecSender) protect(n, old, m int) (out []rtp.Packet) {
	f.turn++
	for _, set := range shield(n, old, m, f.turn) {
		if set != 0 {
			first := bit.TrailingZeros64(set)
			out = append(out, f.xor(f.have-n-old+first, set>>first))
		}
	}
	return out
}

// xor = satu cadangan untuk paket-paket di set, dihitung dari paket start. Kepalanya FlexFEC-03
// (draft-ietf-payload-flexible-fec-scheme-03): dua byte pertama, panjang, dan waktu paketnya di-XOR juga, lalu nomor paket pertamanya dan
// yang mana saja yang dijaga.
func (f *fecSender) xor(start int, set uint64) rtp.Packet {
	head, most := 20, 0
	if set>>15 != 0 {
		head = 24
	}
	for i := range bit.Len64(set) {
		if set>>i&1 == 1 {
			most = max(most, f.at(start+i).n-rtpHead)
		}
	}
	p := make([]byte, head+most)
	size, ts, near, far := uint16(0), uint32(0), uint16(0), uint32(0)
	for i := range bit.Len64(set) {
		if set>>i&1 == 0 {
			continue
		}
		k := f.at(start + i)
		p[0], p[1] = p[0]^k.raw[0], p[1]^k.raw[1]
		size, ts = size^uint16(k.n-rtpHead), ts^k.ts
		subtle.XORBytes(p[head:], p[head:], k.raw[rtpHead:k.n])
		if i < 15 {
			near |= 1 << (14 - i)
		} else {
			far |= 1 << (45 - i)
		}
	}
	p[0] &= 0x3f
	binary.BigEndian.PutUint16(p[2:], size)
	binary.BigEndian.PutUint32(p[4:], ts)
	p[8] = 1 // satu aliran
	binary.BigEndian.PutUint32(p[12:], f.ssrc)
	binary.BigEndian.PutUint16(p[16:], f.at(start).seq)
	if head == 20 { // bit tertingginya = bagian terakhir
		near |= 1 << 15
	} else {
		binary.BigEndian.PutUint32(p[20:], far|1<<31)
	}
	binary.BigEndian.PutUint16(p[18:], near)
	f.seq++
	return rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: f.pt, SequenceNumber: f.seq, Timestamp: f.at(f.have - 1).ts, SSRC: f.spare}, Payload: p}
}

// FecCtl memutuskan tiap detik sebanyak apa cadangannya, dari mana tempatnya, dan apakah gambarnya boleh langsung tampil.
type FecCtl struct {
	Loss  float64   // kehilangan yang ditutup; 0 = tidak ada yang hilang belakangan ini
	was   PktFate   // sedetik yang lalu
	log   []PktFate // tiap detik ramai
	rough int       // sebanyak ini detik lagi jalurnya dianggap terus-menerus kehilangan paket

	On     int     // detik ramai sejak cadangannya dikirim; 0 = tidak dikirim
	before float64 // yang biasa hilang selama itu
	bar    int     // sebanyak ini detik ramai lagi tidak menambah kirimannya ...
	bars   int     // ... sudah sekian kali ...
	hurt   float64 // ... karena yang hilang bertambah menjadi segini; 0 = sudah dipastikan

	sure  bool    // yang hilang terbukti acak
	rate  float64 // kbps gambarnya belakangan ini, yang terbanyak
	share float64 // bagian batasnya yang boleh dipakai gambarnya; 0 = seluruhnya
	sum   float64 // ... dan tempat keduanya
	roomy int     // detik ramai berturut-turut yang cukup dengan lebih banyak gambar
	limit int     // batas yang terakhir
	Extra int     // VideoSettings.Spares
	lean  int     // sekian kali gambarnya memberi tempat; yang beruntun sekali
	gave  int     // terakhir kali, menurut on
}

// FecIn = keadaan sesinya di detik terakhir.
type FecIn struct {
	Fate  PktFate // sejak awal sesinya
	Idle  bool    // layarnya diam: yang hilang tidak membuktikan apa-apa
	Sure  bool    // yang hilang terbukti acak (pacer.random)
	Fps   int
	Video float64 // kbps gambarnya di jalurnya
	Room  fecRoom
}

// fecRoom = kbps di jalurnya bila gambarnya sebanyak batasnya, dan tempat untuk gambar dan cadangannya bersama: di awal, dan sesudah fecTrial.
type fecRoom struct {
	used, plus, most float64
	known            bool // lebar jalurnya terukur: yang tidak muat di situ pasti tumpah
	limit            int  // batasnya: begitu berganti, encoder-nya memang diganti
}

// part = bagian yang hilang selama n detik ramai terakhir.
func (c *FecCtl) part(n int) float64 {
	sent, lost := uint32(0), uint32(0)
	for _, s := range c.log[max(0, len(c.log)-n):] {
		sent, lost = sent+s.Sent, lost+s.Lost
	}
	return min(1, float64(lost)/float64(max(1, sent)))
}

// spread: di detik ramai yang terakhir yang hilang tersebar di banyak gambar.
func (c *FecCtl) spread() bool { return len(c.log) > 0 && c.log[len(c.log)-1].hits >= fecHits }

// learn mencatat laporan sedetik, dan mengikuti kehilangannya: naik saat itu juga, turun pelan-pelan.
func (c *FecCtl) learn(in FecIn) {
	d := PktFate{in.Fate.Sent - c.was.Sent, in.Fate.Lost - c.was.Lost, in.Fate.hits - c.was.hits}
	if c.was = in.Fate; d.Sent == 0 || d.Lost > d.Sent*6/10 { // jalurnya putus, atau hitungannya dari sumber lain (mode gambarnya diganti)
		return
	}
	c.log = append(c.log, d)
	c.log = c.log[max(0, len(c.log)-fecSpan):]
	times := 0
	for _, s := range c.log {
		if s.Lost > 0 {
			times++
		}
	}
	part := min(max(c.part(5), c.part(2)), fecCut)
	switch {
	case !in.Sure: // juga sesudah lama bersih (missOver): cadangan di sana hanya memakan kuota
		c.Loss = 0
	case part == 0: // gangguannya sudah lewat
		c.Loss = min(c.Loss, max(c.Loss/2, fecLeast))
	case c.Loss > 0 || times >= fecDrips || d.hits >= fecHits:
		c.Loss = max(part, c.Loss*0.9+part*0.1, fecLeast)
	}
	if c.rough = max(0, c.rough-1); part >= delayCleanLoss && times >= fecOften {
		c.rough = fecHold
	}
}

// Due: jalurnya baru saja mulai kehilangan paket, jadi observe jangan menunggu detiknya habis.
func (c *FecCtl) Due(now PktFate, sure bool) bool {
	return sure && (c.Loss == 0 || !c.sure) && now.hits-c.was.hits >= fecHits
}

// Observe dipanggil tiap detik. ok = pengontrolnya menerima cadangan. Hasilnya untuk detik berikutnya: kehilangan yang ditutup, tempat untuk
// gambar dan cadangannya (kbps), dan apakah gambarnya ditahan di pengontrol sampai kiriman ulangnya datang. Berapa bitrate gambarnya: video.
func (c *FecCtl) Observe(ok bool, in FecIn) (loss float64, kbps int, hold bool) {
	if !in.Idle {
		c.learn(in)
	}
	if in.Video > 0 {
		c.rate = max(in.Video, c.rate*0.97)
	}
	c.sure = in.Sure
	moved := in.Room.limit != c.limit
	c.limit = in.Room.limit
	if !ok || c.Loss == 0 || !in.Sure {
		if c.On > 0 {
			c.lean = max(0, c.lean-1)
		}
		if c.On, c.share, c.sum, c.roomy, c.Extra = 0, 0, 0, 0, 0; !in.Idle {
			c.bar = max(0, c.bar-1)
		}
		// Yang hilang sesekali membuat gambarnya tersendat sekali; menahan semua gambar untuk itu terasa jauh lebih lambat.
		return 0, 0, c.rough > 0
	}
	if !in.Idle {
		c.judge()
	}
	used, room := in.Room.used, in.Room.plus
	if c.bar > 0 {
		room = used
	} else if c.On >= fecTrial {
		room = in.Room.most
	}
	n := used * 125 / float64(max(1, in.Fps)) / (1200 + wireHeader) // paket sebuah gambar di batasnya
	want, now, light := 1.0, c.Part1(), c.Loss < fecLight
	for (!light || in.Room.known) && want > max(fecShrink, FecVideo/used) && want*n+float64(pictureSpares(int(math.Ceil(want*n)), c.Loss)) > n*room/used {
		want -= 0.02
	}
	switch busy := c.rate / used; { // tiap pergantian memulai encoder baru: hanya bila isi layarnya membutuhkannya ...
	case want < now-fecStep && busy > want && (light || c.spread() && c.part(2) > c.Loss/2): // ... dan bukan karena gangguan sekejap
		if c.lean == 0 || c.On-c.gave > fecOnce || c.On < c.gave {
			c.lean = min(c.lean+1, 5)
		}
		c.share, c.roomy, c.gave = want, 0, c.On
	case moved && want > now: // encoder-nya memang baru diganti
		c.share, c.roomy = want, 0
	case (want > now+0.1 || want == 1 && now < 1) && busy > 0.8*now:
		if !in.Idle {
			c.roomy++
		}
		if c.roomy >= fecRaise<<(c.lean-1) {
			c.share, c.roomy = want, 0
		}
	default:
		c.roomy = 0
	}
	c.sum, c.Extra = room/used, (100*pictureSpares(3*fecPiece, c.Loss)/(3*fecPiece)+12)/25*25
	return c.Loss, int(room), false
}

// judge menilai cadangannya sendiri, tiap detik ramai: di jalur yang penuh ia justru membuat lebih banyak yang hilang. Kalau sesudah
// tambahannya dihentikan yang hilang tetap sebanyak itu, jalurnya sendiri yang memburuk.
func (c *FecCtl) judge() {
	c.On++
	c.bar = max(0, c.bar-1)
	switch part := c.part(5); {
	case c.On < fecTrial:
		c.before = c.part(min(c.On, 5))
	case c.bar == 0 && part > 2*c.before+0.01:
		c.bar, c.bars, c.hurt = fecBar<<c.bars, min(c.bars+1, 4), part
	case c.hurt > 0 && c.bar == fecBar<<(c.bars-1)-fecTrial:
		if part >= flowSame*c.hurt {
			c.bar, c.bars, c.before = 0, c.bars-1, part
		}
		c.hurt = 0
	default:
		c.before += (part - c.before) / 20
	}
}

// Part1 = share, dengan 0 sebagai seluruhnya.
func (c *FecCtl) Part1() float64 {
	if c.share == 0 {
		return 1
	}
	return c.share
}

// Video = bitrate gambar paling tinggi di batas limit, supaya cadangannya ikut muat.
func (c *FecCtl) Video(limit int) int { return int(c.Part1() * float64(limit)) }

// Load = bitrate yang keluar bersama cadangannya bila gambarnya di batas limit, untuk pacer.
func (c *FecCtl) Load(limit int) int { return int(max(1, c.sum) * float64(limit)) }

// Pace = cara melepas paket gambarnya di batas f. Menurut jarak tiba paketnya (peakMeter) jalur yang goyang terbaca sesempit yang sedang
// dikirim, jadi gambar pertama tiap gerakan, yang besar dan membawa cadangannya, tertahan di sini. Karena itu dilepas paling pelan secepat
// yang terukur ujian. Belum terukur: selama cadangannya dikirim hanya ekor gambar yang besar yang dipercepat, supaya di antrean router yang
// pendek gambar biasa dan cadangannya tidak tumpah.
func (c *FecCtl) Pace(p Pace, f *FlowCtl) Pace {
	if f.Width > 0 {
		p.least = max(p.least, min(p.Rate, f.Width*125))
	} else if c.On > 0 && c.bar == 0 {
		p.rush = p.Rate
	}
	return p
}

// Excuse memaafkan yang terbukti hilang acak di FlowCtl: ia tidak perlu mencoba lebih rendah untuk membuktikannya sendiri, yang memburamkan
// gambarnya belasan detik, dan hanya turun bila yang hilang lebih banyak dari itu. Berlaku selama masih terbukti, dan tidak bila cadangannya
// sendiri menambah yang hilang.
func (c *FecCtl) Excuse(f *FlowCtl) {
	if c.On == 0 || c.bar > 0 {
		return
	}
	now, part := f.w.Now(), c.part(fecSpan)
	f.dripTil, f.mendTil = max(f.dripTil, now+fecExcuse), now+fecExcuse
	if now >= f.lossTil || part > f.lossOK {
		f.lossOK, f.lossTil = part, max(f.lossTil, now+fecExcuse)
	}
	if f.Limit <= f.Start { // batas awalnya bukan percobaan lagi: selama percobaan sepersepuluh yang hilang sudah menurunkannya
		f.loose = false
	}
}

// Pardon mengembalikan batas yang turun karena paketnya hilang, sebelum terbukti hilangnya acak: di awal sesi itu bisa mendahului buktinya.
// Tanpa ini baru sesudah flowVerdict. true = batasnya berganti.
func (c *FecCtl) Pardon(f *FlowCtl) bool {
	u := f.Undo
	if c.On == 0 || c.bar > 0 || u == nil || u.queue || u.loss > c.Loss+flowLoss {
		return false
	}
	f.set(u.limit)
	f.Undo, f.flowKnown, f.fell = nil, u.known, [2]time.Duration{0, f.fell[0]}
	f.AskAt = max(f.AskAt, f.w.Now()+askCut)
	f.Why = "dikembalikan: yang hilang terbukti acak"
	return true
}

// Hungry: gambar yang memenuhi bagiannya (share dari batasnya) sama tertahannya dengan yang memenuhi seluruh batasnya tanpa cadangan. slot tidak
// melihatnya begitu, dan batasnya tidak pernah diuji lagi. Dipanggil tiap wireSlot.
func (c *FlowCtl) Hungry(share float64) {
	at := c.w.Now().Truncate(wireSlot) - wireSlot
	if share == 1 || at < c.changed+400*time.Millisecond { // sebelum itu dikirim dengan batas yang lama
		return
	}
	c.w.Mu.Lock()
	s := c.w.slots[int64(at/wireSlot)%wireSlots]
	c.w.Mu.Unlock()
	rate, limit := float64(s.enc)*8/1000/wireSlot.Seconds(), float64(c.Limit)
	if s.n != int64(at/wireSlot) || rate >= flowFull*limit {
		return
	}
	if rate >= flowUse*limit*share && rate < flowUse*limit {
		if at-c.busyAt > 2*wireSlot {
			c.run = 0
		}
		c.run, c.busyAt = c.run+wireSlot, at
	}
	if rate >= flowFull*limit*share {
		c.hunger++
	}
}

// Whole menyatakan batas yang baru saja turun untuk gambarnya sepenuhnya: cut mengukurnya dari gambar yang sudah memberi tempat pada
// cadangannya. was = batas sebelumnya.
func (c *FlowCtl) Whole(was int, share float64) {
	if share < 1 && c.Limit < was && c.cutAt == c.changed {
		c.Limit = max(flowFloor, min(was*9/10, int(float64(c.Limit)/share)))
	}
}

// Room = tempat untuk gambar dan cadangannya. Yang hilang terbukti bukan karena kirimannya, jadi boleh lebih dari batas gambarnya; selebihnya
// dijaga judge.
func (c *FlowCtl) Room() (r fecRoom) {
	r.used, r.limit = float64(c.Limit)/c.Ratio, c.Limit
	switch {
	case c.Width > 0:
		r.most, r.known = max(r.used, fecFull*c.Width), true
	case len(c.recent) > 0 && slices.Sorted(slices.Values(c.recent))[len(c.recent)/2]-c.base() > fecQueue:
		r.most = r.used
	case c.Limit > c.Start:
		r.most = fecAsked * r.used
	default:
		r.most = fecDouble * r.used
	}
	r.plus = min(r.most, fecPlus*r.used)
	return
}

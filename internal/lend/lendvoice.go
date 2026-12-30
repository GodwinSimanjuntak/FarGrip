package lend

// Suara pengontrol ke kabel audio virtual (rencana/desain/mic-kamera.md): penyangga antara paket yang datang tidak rata dan kartu suara
// yang mengambilnya dengan jamnya sendiri. Tanpa Win32 supaya bisa dites di Linux; lendvoice_windows.go yang memutarnya.
//
//   - Satu paket = 20 ms: nomor (uint16) lalu 480 sampel int16, keduanya little-endian, mono 24 kHz. Kanalnya tidak berurutan dan tidak
//     mengirim ulang; selama mikrofon dimatikan tidak ada paket.
//   - Isi penyangga dijaga di sekitar target: mulai 60 ms, naik sampai 200 ms bila paket sering terlambat, lalu turun lagi.
//   - Kedua jam tidak pernah sama persis. Selisihnya disusul dengan memutar paling banyak 0,8% lebih cepat atau lebih lambat, tidak
//     dengan memotong atau menyisipkan.
//   - Paket yang hilang ditutup dengan mengulang satu periode suara terakhir, makin pelan, dan sunyi sesudah 60 ms.

import (
	"encoding/binary"
	"math"
	"sync"
)

const (
	VoiceRate  = 24000
	VoicePkt   = 480 // sampel per paket
	VoiceMsg   = 2 + 2*VoicePkt
	VoiceMs    = VoiceRate / 1000
	voiceMin   = 60 * VoiceMs // target isi penyangga
	voiceMax   = 200 * VoiceMs
	voiceFade  = 5 * VoiceMs          // peralihan antara tiruan dan suara asli
	voiceHide  = 60 * VoiceMs         // lama paket hilang ditutup
	voiceSkip  = 120 * VoiceMs        // kelebihan isi yang tidak lagi disusul pelan-pelan
	voiceSlew  = 0.008                // percepatan terbesar
	voiceAhead = VoiceRate / VoicePkt // paket paling jauh di depan yang diterima (1 detik)
	voiceCalm  = 10 * VoiceRate       // selama ini tanpa paket terlambat, targetnya turun satu langkah
)

type voiceStats struct {
	Got, Late, Hidden, Skips int // paket diterima, terlambat; sampel tiruan; lompatan
}

// voiceBuf dipakai dua goroutine: push dari jaringan, pull dari kartu suara.
type voiceBuf struct {
	Mu   sync.Mutex
	pkts map[int64]*[VoicePkt]int16 // nomor paket yang diperpanjang -> isinya
	last int64                      // nomor terbaru yang diterima, diperpanjang
	num  uint16                     // nomor itu seperti di paketnya
	any  bool                       // num berlaku; false = penomoran baru dimulai paket berikutnya
	on   bool                       // sedang diputar; false = sunyi, menunggu isinya cukup

	at     int64   // sampel berikutnya yang diambil dari paket
	Depth  float64 // rata-rata isi sesaat sesudah paket terbaru datang (sampel)
	target float64
	calm   int // sampel yang diputar sejak paket terakhir yang terlambat

	hist   [2 * voiceHide]float32 // sampel terakhir yang dihasilkan, melingkar
	n      int64                  // jumlah sampel yang dihasilkan
	lag    int                    // periode yang diulang
	hidden int                    // sampel tiruan sejak suara asli terakhir
	fade   int                    // sisa peralihan ke suara asli

	pos  float64 // letak di antara w[1] dan w[2]
	w    [4]float32
	Stat voiceStats
}

func newVoiceBuf() *voiceBuf {
	return &voiceBuf{pkts: map[int64]*[VoicePkt]int16{}, target: voiceMin, hidden: voiceHide}
}

// restart melupakan paket yang belum diputar: sambungan baru menomori dari awal. Suara yang sedang diputar mereda seperti paket hilang.
func (b *voiceBuf) restart() {
	b.Mu.Lock()
	defer b.Mu.Unlock()
	clear(b.pkts)
	b.any = false
}

// fresh dipanggil begitu perangkatnya terbuka: mulai dari paket yang terbaru saja. Membukanya makan waktu, di proses tersendiri
// (voicepipe.go) sampai beberapa ratus milidetik, dan yang menumpuk selama itu baru tersusul sesudah belasan detik.
func (b *voiceBuf) fresh() {
	b.Mu.Lock()
	defer b.Mu.Unlock()
	b.wait()
}

// wait diam sampai isinya cukup lagi. Yang disisakan hanya paket terbaru, jadi bersama paket berikutnya isinya pas sebanyak target.
func (b *voiceBuf) wait() {
	b.on = false
	keep := int64(b.target+VoicePkt-1)/VoicePkt - 1
	for k := range b.pkts {
		if k <= b.last-keep {
			delete(b.pkts, k)
		}
	}
}

// Push menerima satu paket.
func (b *voiceBuf) Push(msg []byte) {
	if len(msg) != VoiceMsg {
		return
	}
	num := binary.LittleEndian.Uint16(msg)
	p := new([VoicePkt]int16)
	for i := range p {
		p[i] = int16(binary.LittleEndian.Uint16(msg[2+2*i:]))
	}
	b.Mu.Lock()
	defer b.Mu.Unlock()
	step := int64(int16(num - b.num))
	if b.any && (step > voiceAhead || step < -voiceAhead) {
		clear(b.pkts)
		b.any = false
	}
	ext := b.last + step
	if !b.any {
		ext = b.last + 1
		if b.on { // yang lama mereda dulu selama target, lalu penomoran barunya disambung di sana
			ext = b.at/VoicePkt + 1 + int64(b.target+VoicePkt-1)/VoicePkt
			b.Depth = b.target
		}
		b.last, b.num, b.any = ext, num, true
	}
	b.Stat.Got++
	if b.on && ext*VoicePkt < b.at { // sudah lewat
		b.Stat.Late++
		b.raise(float64(b.at-ext*VoicePkt) + 10*VoiceMs)
		return
	}
	b.pkts[ext] = p
	if ext >= b.last {
		b.last, b.num = ext, num
		if have := (ext+1)*VoicePkt - b.at; b.on && have > VoiceRate { // sedetik penuh tidak diambil siapa pun, mis. kabelnya gagal dibuka
			b.wait()
		} else if b.on {
			b.Depth += (float64(have) - b.Depth) / 50
		}
	}
	if !b.on {
		b.begin()
	}
}

// raise menaikkan target sesudah paket terlambat: secukupnya untuk yang ini, paling sedikit 20 ms.
func (b *voiceBuf) raise(late float64) {
	b.calm = 0
	b.target = min(voiceMax, b.target+max(20*VoiceMs, min(late, 60*VoiceMs)))
}

// begin mulai memutar bila isinya sudah sebanyak target.
func (b *voiceBuf) begin() {
	first := b.last
	for k := range b.pkts {
		first = min(first, k)
	}
	if have := float64((b.last - first + 1) * VoicePkt); have >= b.target {
		b.on, b.at, b.Depth, b.fade = true, first*VoicePkt, have, voiceFade
	}
}

// pull mengisi out untuk kartu suara; tidak pernah menunggu.
func (b *voiceBuf) pull(out []int16) {
	b.Mu.Lock()
	defer b.Mu.Unlock()
	step := 1.0
	if b.on {
		over := b.Depth - b.target
		if over > voiceSkip { // tertahan lama lalu datang sekaligus: disusul dengan satu lompatan yang ditutup
			b.jump(int64(over))
		}
		step += max(-voiceSlew, min(voiceSlew, over/(4*VoiceRate)))
		if b.calm += len(out); b.calm >= voiceCalm {
			b.calm = 0
			b.target = max(voiceMin, b.target-10*VoiceMs)
		}
	}
	for i := range out {
		out[i] = int16(max(-32768, min(32767, math.Round(float64(cubic(b.w, float32(b.pos)))*32767))))
		b.pos += step
		for b.pos >= 1 {
			b.pos--
			b.w = [4]float32{b.w[1], b.w[2], b.w[3], b.next()}
		}
	}
	b.Depth -= float64(len(out)) * (step - 1) // rata-ratanya menyusul lambat; bagian yang kita ubah sendiri sudah diketahui
}

// jump melompati n sampel, ditutup peralihan seperti sesudah paket hilang.
func (b *voiceBuf) jump(n int64) {
	b.conceal()
	b.fade = voiceFade
	b.at += n
	b.Depth -= float64(n)
	b.Stat.Skips++
	for k := range b.pkts {
		if (k+1)*VoicePkt <= b.at {
			delete(b.pkts, k)
		}
	}
}

// next = sampel berikutnya pada laju aslinya.
func (b *voiceBuf) next() (s float32) {
	defer func() {
		b.hist[b.n%int64(len(b.hist))] = s
		b.n++
	}()
	if !b.on {
		return 0
	}
	k, i := b.at/VoicePkt, b.at%VoicePkt
	p := b.pkts[k]
	b.at++
	if p == nil {
		if b.hidden == 0 && b.fade == 0 {
			b.conceal()
		}
		b.fade = voiceFade
		b.Stat.Hidden++
		s = b.ghost()
		if b.hidden >= voiceHide && b.last < k { // tidak ada lagi yang ditunggu
			b.on = false
		}
		return s
	}
	s = float32(p[i]) / 32768
	if i == VoicePkt-1 {
		delete(b.pkts, k)
	}
	if b.fade > 0 {
		x := float32(b.fade) / voiceFade
		s = s*(1-x) + b.ghost()*x
		if b.fade--; b.fade == 0 {
			b.hidden = 0
		}
	}
	return s
}

// ghost = sampel tiruan berikutnya: satu periode lalu, makin pelan.
func (b *voiceBuf) ghost() float32 {
	if b.hidden >= voiceHide {
		return 0
	}
	b.hidden++
	g := func(n int) float32 { return 1 - float32(max(n, 0))/voiceHide }
	return b.past(b.lag) * g(b.hidden) / g(b.hidden-b.lag) // yang diulang bisa sudah berupa tiruan yang diredam
}

func (b *voiceBuf) past(back int) float32 {
	i := b.n - int64(back)
	if i < 0 {
		return 0
	}
	return b.hist[i%int64(len(b.hist))]
}

// conceal memilih periode yang diulang: geseran 2,5 sampai 20 ms yang paling mirip dengan 10 ms terakhir.
func (b *voiceBuf) conceal() {
	const span = 10 * VoiceMs
	best, at := float32(-2), 10*VoiceMs
	for lag := VoiceRate / 400; lag <= 20*VoiceMs; lag++ {
		var xy, yy float32
		for i := 1; i <= span; i++ {
			y := b.past(i + lag)
			xy += b.past(i) * y
			yy += y * y
		}
		if c := xy / float32(math.Sqrt(float64(yy)+1e-9)); c > best {
			best, at = c, lag
		}
	}
	b.lag, b.hidden = at, 0
}

// cubic = sampel di letak x (0..1) antara w[1] dan w[2].
func cubic(w [4]float32, x float32) float32 {
	a := (3*(w[1]-w[2]) - w[0] + w[3]) / 2
	c := w[0] + 2*w[2] - (5*w[1]+w[3])/2
	return ((a*x+c)*x+(w[2]-w[0])/2)*x + w[1]
}

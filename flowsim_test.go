package main

// Simulasi paket demi paket dengan jam maya untuk wire.go dan flowctl.go yang sebenarnya: encoder, jalur dengan antrean,
// penerima yang melapor dan meminta kiriman ulang seperti Chrome.

import (
	"container/heap"
	"encoding/binary"
	"fmt"
	"math/rand"
	"slices"
	"sync"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/interceptor/pkg/twcc"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
)

type simEvent struct {
	at time.Duration
	n  int
	f  func()
}

type simHeap []simEvent

func (h simHeap) Len() int { return len(h) }
func (h simHeap) Less(i, j int) bool {
	return h[i].at < h[j].at || h[i].at == h[j].at && h[i].n < h[j].n
}
func (h simHeap) Swap(i, j int) { h[i], h[j] = h[j], h[i] }
func (h *simHeap) Push(x any)   { *h = append(*h, x.(simEvent)) }
func (h *simHeap) Pop() any {
	o := *h
	x := o[len(o)-1]
	*h = o[:len(o)-1]
	return x
}

// flowNet = satu jalur dan isi layarnya. Fungsi waktunya menerima detik sejak mulai.
type flowNet struct {
	secs   int
	kbps   func(s float64) float64 // lebar jalur
	queue  time.Duration           // antrean terpanjang di router
	delay  func(s float64) time.Duration
	jitter time.Duration
	loss   func(s float64) float64
	other  func(s float64) float64 // unduhan orang lain: bagian antrean yang diisinya (0..1); ia mengalah pada kiriman kita
	burst  float64                 // jatah sembur (bit) di jalur yang dibatasi pembentuk lalu lintas, 0 = tidak ada
	want   func(s float64) float64 // yang diminta isi layar (kbps); batasnya memotong
	fps    int
	parts  int // paket paling sedikit per frame
	relay  bool
	rare   bool          // layarnya hanya sekali-sekali bergerak
	vbv    bool          // gambar pertama sesudah layar diam boleh memakai seluruh VBV-nya, seperti encoder yang sebenarnya; selain itu paling besar dua jatah
	steps  bool          // naik bertahap saja, tanpa sprint
	known  int           // yang terakhir kali terbukti muat (flowMemory)
	clump  time.Duration // Wi-Fi yang mengantar paket berombongan: gilirannya datang acak, paling lama selama ini
	noRep  float64       // bagian laporan yang hilang
	lie    func(s float64, st uint16) uint16
	seed   int64
	top    int // batas atas menurut gambarnya (pictureKbps), 0 = 1080p di fps ini
	noRTX  bool
	noFEC  bool // pengontrolnya tidak menerima paket cadangan (sendfec.go)
	pad    int  // flowCtl.pad
	log    func(string)
}

type flowRes struct {
	limits      []int     // batas tiap detik
	lag         []float64 // antrean terpanjang yang dialami gambar tiap detik (ms)
	sent, got   []int     // byte gambar per detik kirim, dan yang akhirnya sampai (juga lewat kiriman ulang)
	wire        []int
	restarts    int
	cuts        []int // detik batasnya turun
	raises      []int
	last        int
	ctl         *flowCtl
	keyRestarts int
	view        *beku
	fill        int   // byte isian ujian
	fills       []int // ... tiap detik
	spare       []int // byte paket cadangan tiap detik
	saved       int   // paket gambar yang tertolong olehnya
	held        int   // detik gambarnya ditahan di pengontrol
}

// Penonton yang mendekode berurutan: gambar baru tampil bila semua paketnya dan semua gambar sebelumnya lengkap. Sesudah 3 detik
// tanpa gambar, atau lebih dari 1000 paket yang hilang, ia meminta keyframe (diukur di Chrome 158).
type bframe struct {
	at, done time.Duration
	n, got   int
	key      bool
}

type bevent struct {
	at   float64 // detik mulai diam
	secs float64 // lamanya
}

type beku struct {
	fr      []bframe
	of      []int32
	next    int
	last    time.Duration // terakhir ada gambar baru
	late    time.Duration
	begin   time.Duration
	ev      []bevent
	started bool
}

// look dipanggil tiap 20 ms; true = minta keyframe
func (z *beku) look(now time.Duration, missing int) bool {
	show := func(i int, skipped bool) {
		f := &z.fr[i]
		d := f.done
		if d < z.last {
			d = z.last
		}
		late := d - f.at
		g := late - z.late
		if skipped {
			g = d - z.last
		}
		if z.started && g > 150*time.Millisecond {
			z.ev = append(z.ev, bevent{(z.last - z.begin).Seconds(), g.Seconds()})
		}
		z.started, z.last, z.late = true, d, late
	}
	for z.next < len(z.fr) && z.fr[z.next].got == z.fr[z.next].n {
		show(z.next, false)
		z.next++
	}
	if z.next >= len(z.fr) {
		return false
	}
	// ada gambar yang belum lengkap: keyframe yang lebih baru dan sudah lengkap menggantikannya
	for i := len(z.fr) - 1; i > z.next; i-- {
		if z.fr[i].key && z.fr[i].got == z.fr[i].n {
			show(i, true)
			z.next = i + 1
			return false
		}
	}
	return len(z.fr)-z.next > 1 && now-max(z.last, z.fr[z.next].at) > 3*time.Second || missing > 1000
}

// frozen = berapa detik gambarnya berhenti karena jaringannya, dan yang terlama.
func (z *beku) frozen() (secs, longest float64) {
	for _, e := range z.ev {
		secs, longest = secs+e.secs, max(longest, e.secs)
	}
	return
}

// hitches = berapa kali jarak dua gambar yang tampil melewati 50 ms selagi layarnya bergerak terus (harusnya 17). Yang di bawah 150 ms
// tidak terhitung frozen, tetapi terasa patah-patah.
func (r *flowRes) hitches(n flowNet) (k int) {
	last, at := time.Duration(0), time.Duration(0)
	for _, f := range r.view.fr {
		if f.done == 0 {
			continue
		}
		shown, still := max(f.done, last), false
		for s := at; s < f.at && !still; s += 10 * time.Millisecond {
			still = n.want((s - r.view.begin).Seconds()) < 1000
		}
		if last > 0 && !still && shown-last > 50*time.Millisecond {
			k++
		}
		last, at = shown, f.at
	}
	return
}

// protects = nomor paket gambar yang dilindungi cadangan dengan isi p (kepala FlexFEC-03); top = yang terakhir dikirim.
func protects(p []byte, top int64) (of []int64) {
	base := top - int64(uint16(top)-binary.BigEndian.Uint16(p[16:]))
	mask := func(b []byte, bits, from int) {
		for i := range bits {
			if k := i + 1; b[k/8]&(0x80>>(k%8)) != 0 {
				of = append(of, base+int64(from+i))
			}
		}
	}
	if mask(p[18:20], 15, 0); p[18]&0x80 == 0 {
		mask(p[20:24], 31, 15)
	}
	return of
}

func constant(v float64) func(float64) float64 { return func(float64) float64 { return v } }

func (n flowNet) run() *flowRes {
	const payload = 1160
	rng := rand.New(rand.NewSource(n.seed + 1))
	r := &flowRes{limits: make([]int, n.secs), lag: make([]float64, n.secs), sent: make([]int, n.secs+1), got: make([]int, n.secs+1), wire: make([]int, n.secs+1), fills: make([]int, n.secs+1), spare: make([]int, n.secs+1)}
	if n.fps == 0 {
		n.fps = 60
	}
	if n.delay == nil {
		n.delay = func(float64) time.Duration { return 15 * time.Millisecond }
	}
	var now time.Duration = time.Second
	begin := now
	secs := func() float64 { return (now - begin).Seconds() }
	h, ids := &simHeap{}, 0
	at := func(d time.Duration, f func()) {
		ids++
		heap.Push(h, simEvent{d, ids, f})
	}
	after := func(d time.Duration, f func()) { at(now+d, f) }

	if n.top == 0 {
		n.top = sessPath{w: 1920, h: 1080}.top(VideoSettings{FPS: n.fps})
	}
	w := &wire{key: noKey, now: func() time.Duration { return now }, later: after}
	c := newFlowCtl(w, 0, n.top, n.relay, 0)
	r.ctl, c.pad = c, n.pad
	c.resume(n.known)

	// jalur: free = saat router selesai mengirim yang sudah mengantre
	free, owed, owedAt := now, 0.0, now
	type rx struct {
		seq  int64
		size int
		sec  int
		tcc  uint16
	}
	rec := twcc.NewRecorder(1)
	type pkt struct {
		seq       int64
		sec, size int
		here      bool
	}
	var sentPk [1 << 15]pkt // paket gambar menurut nomornya
	type gap struct {
		times int
		at    time.Duration
	}
	missing := map[int64]gap{}
	top, seq := int64(0), int64(0)
	came := 0            // paket gambar yang sampai pada kiriman pertamanya, untuk laporan RTCP
	var spares [][]int64 // paket gambar yang dilindungi tiap cadangan yang sudah tiba dan belum terpakai
	z := &beku{of: make([]int32, 1, 1<<20), begin: begin}
	r.view = z
	arrive := func(p rx, rtx bool) {
		if p.tcc != 0 {
			rec.Record(7, p.tcc, int64((now+123*time.Second)/time.Microsecond))
		}
		k := &sentPk[p.seq%int64(len(sentPk))]
		if k.seq != p.seq || k.here {
			return
		}
		k.here = true
		if f := &z.fr[z.of[p.seq]]; f.n > 0 {
			if f.got++; f.got == f.n {
				f.done = now
			}
		}
		if !rtx {
			came++
		}
		delete(missing, p.seq)
		r.got[k.sec] += k.size
		for q := top + 1; q < p.seq; q++ {
			missing[q] = gap{}
		}
		top = max(top, p.seq)
	}
	// rescue menghitung paket yang hilang dari cadangan yang tinggal kurang satu.
	rescue := func() {
		for again := true; again; {
			again = false
			spares = slices.DeleteFunc(spares, func(of []int64) bool {
				gone := slices.DeleteFunc(slices.Clone(of), func(q int64) bool { k := &sentPk[q%int64(len(sentPk))]; return k.seq != q || k.here })
				if len(gone) == 1 {
					arrive(rx{seq: gone[0]}, true)
					r.saved++
					again = true
				}
				return len(gone) < 2 || seq-of[0] > 4096
			})
		}
	}
	room := func(bits float64, rate float64) bool {
		if n.burst > 0 { // pembentuk lalu lintas: di dalam jatah semburnya lewat tanpa antrean
			owed = max(0, owed-rate*1000*(now-owedAt).Seconds())
			owedAt = now
			wait := time.Duration(max(0, owed+bits-n.burst) / rate * 1e6)
			if wait > n.queue {
				return false
			}
			owed += bits
			free = now + wait
			return true
		}
		free = max(free, now)
		if free-now > n.queue {
			return false
		}
		free += time.Duration(bits / rate * 1e6)
		return true
	}
	var lastOut, turn time.Duration
	asked := false
	link := interceptor.RTPWriterFunc(func(hd *rtp.Header, p []byte, _ interceptor.Attributes) (int, error) {
		s := secs()
		rate := n.kbps(s)
		size := len(p) + hd.MarshalSize() + wireHeader
		r.wire[min(int(s), n.secs)] += size
		if hd.SSRC == 9 {
			r.spare[min(int(s), n.secs)] += size
		}
		if hd.SSRC == 8 && len(hd.GetExtension(5)) == 2 && !asked {
			r.fills[min(int(s), n.secs)] += size
		}
		if n.other != nil {
			if x := n.other(s); x > 0 {
				free = max(free, now+time.Duration(x*float64(n.queue)))
				if rng.Float64() < 0.01 {
					return len(p), nil
				}
			}
		}
		if !room(float64(size)*8, rate) {
			return len(p), nil
		}
		if n.loss != nil && rng.Float64() < n.loss(s) {
			return len(p), nil
		}
		wait := max(0, free-now)
		if sec := min(int(s), n.secs-1); hd.SSRC == 7 {
			r.lag[sec] = max(r.lag[sec], float64(wait/time.Millisecond))
		}
		out := now + wait + n.delay(s)
		if n.jitter > 0 {
			out += time.Duration(rng.ExpFloat64() * float64(n.jitter))
		}
		if n.clump > 0 {
			if out > turn {
				turn = out + time.Duration(rng.Float64()*float64(n.clump))
			}
			out = turn
		}
		lastOut = max(lastOut, out) // tidak saling mendahului
		if hd.SSRC == 9 {
			of := protects(p, seq)
			at(lastOut, func() {
				spares = append(spares, of)
				spares = spares[max(0, len(spares)-48):] // Chrome mengingat sebanyak ini
				rescue()
			})
			return len(p), nil
		}
		pk := rx{size: len(p)}
		rtx := hd.SSRC != 7
		if b := hd.GetExtension(5); len(b) == 2 {
			pk.tcc = uint16(b[0])<<8 | uint16(b[1])
		}
		if pk.seq = int64(hd.Timestamp); rtx { // nomor aslinya di dua byte pertama
			pk.seq = seq - int64(uint16(seq)-binary.BigEndian.Uint16(p))
			if pk.tcc != 0 && !asked {
				r.fill += size
			}
		}
		at(lastOut, func() {
			if arrive(pk, rtx); rtx && len(spares) > 0 {
				rescue()
			}
		})
		return len(p), nil
	})
	pacer := &pacer{now: w.now, later: after}
	sc := &streamCtl{wire: w, pace: pacer} // cadangannya ikut terhitung di ujiannya, seperti di sesi sungguhan
	pacer.room = sync.NewCond(&pacer.mu)
	pacer.set(netPace(c.limit))
	backup := newFecSender(7, 9, fecPT)
	backup.now, backup.stream = w.now, func(uint32) *streamCtl { return sc }
	spared := backup.writer(link)
	if n.noFEC {
		backup = nil
	}

	// encoder
	buf := make([]byte, payload)
	head := append([]byte{0x67}, buf[1:]...) // paket pertama keyframe
	out := wireOut{next: spared, ssrc: 7, id: 5, rtx: 8, pt: 113}
	counted := interceptor.RTPWriterFunc(func(h *rtp.Header, p []byte, _ interceptor.Attributes) (int, error) { return w.write(h, p, true, out) })
	if n.noRTX {
		out.rtx = 0
	}
	pause := now
	key := true
	bank := 0.0
	lastRestart := now
	var fec fecCtl
	cap := c.limit                       // batas gambarnya sekarang
	enc, swapAt := cap, time.Duration(0) // batas encoder yang gambarnya sedang dikirim, dan kapan penggantinya siap
	extra := [2]int{}                    // VideoSettings.Spares-nya, dan yang dipasang bersama cap
	restart := func(down bool) {         // seperti Media.keepLocked: hanya yang turun berhenti dulu
		if n.log != nil {
			n.log(fmt.Sprintf("%.2f: encoder berganti (berhenti dulu: %v)", secs(), down))
		}
		r.restarts++
		lastRestart = now
		if swapAt = now + 400*time.Millisecond; down {
			pause = swapAt
		}
	}
	var frame func()
	frame = func() {
		after(time.Second/time.Duration(n.fps), frame)
		if now < pause {
			return
		}
		if swapAt > 0 && now >= swapAt {
			enc, extra[0], swapAt, key = cap, extra[1], 0, true
		}
		s := secs()
		lim := float64(enc) * 1000 / float64(n.fps)
		vbv := float64(VideoSettings{BitrateKbps: enc, FPS: n.fps, Mode: modeSmooth, Spares: extra[0]}.vbv()) * 1000
		bank = min(vbv, bank+lim)
		bits := min(n.want(s)*1000/float64(n.fps), bank)
		if !n.vbv {
			bits = min(bits, 2*lim)
		}
		wasKey := key
		if key {
			bits, key = vbv*0.8, false
		}
		bank = max(0, bank-bits)
		left := int(bits / 8)
		if left < 20 && int(s*float64(n.fps))%n.fps != 0 {
			return // layar diam: satu frame kecil per detik
		}
		count := max(1, n.parts, (left+payload-1)/payload)
		each := max(20, left/count)
		z.fr = append(z.fr, bframe{at: now, n: count, key: wasKey})
		for i := 0; i < count; i++ {
			seq++
			z.of = append(z.of, int32(len(z.fr)-1))
			sec := min(int(s), n.secs)
			sentPk[seq%int64(len(sentPk))] = pkt{seq: seq, sec: sec, size: each}
			r.sent[sec] += each
			hd := rtp.Header{Version: 2, SSRC: 7, SequenceNumber: uint16(seq), Timestamp: uint32(seq), Marker: i == count-1}
			hd.SetExtension(3, buf[:3])
			body := buf[:min(each, payload)]
			if wasKey && i == 0 {
				body = head[:len(body)]
			}
			pacer.write(&hd, body, counted)
		}
	}
	at(now, frame)

	// laporan penerima: transport-cc tiap 62 ms, permintaan kiriman ulang tiap 100 ms
	var report, nack func()
	report = func() {
		after(62*time.Millisecond, report)
		if rec.PacketsHeld() == 0 {
			return
		}
		pk := rec.BuildFeedbackPacket()
		if rng.Float64() < n.noRep {
			return
		}
		after(n.delay(secs()), func() {
			for _, p := range pk {
				if t, ok := p.(*rtcp.TransportLayerCC); ok {
					if n.lie != nil {
						lieTo(t, func(st uint16) uint16 { return n.lie(secs(), st) })
					}
					w.feedback(t)
				}
			}
		})
	}
	nack = func() { // seperti Chrome: begitu terlihat ada yang hilang, lalu diulang tiap RTT, paling banyak sepuluh kali
		after(20*time.Millisecond, nack)
		var ask []int64
		again := max(100*time.Millisecond, 2*n.delay(secs()))
		for q, m := range missing {
			if m.times > 0 && now-m.at < again {
				continue
			}
			if m.times >= 10 {
				delete(missing, q)
				continue
			}
			missing[q] = gap{m.times + 1, now}
			ask = append(ask, q)
		}
		if len(ask) == 0 {
			return
		}
		slices.Sort(ask)
		after(n.delay(secs()), func() {
			asked = true // kiriman ulang yang diminta bukan isian
			defer func() { asked = false }()
			for _, q := range ask {
				if k := sentPk[q%int64(len(sentPk))]; k.seq == q && seq-q < resendMemory {
					p := make([]byte, k.size+2)
					binary.BigEndian.PutUint16(p, uint16(q))
					w.write(&rtp.Header{Version: 2, SSRC: 8}, p, false, out)
				}
			}
		})
	}
	after(62*time.Millisecond, report)
	after(20*time.Millisecond, nack)

	// seperti rateLoop: flowCtl sepuluh kali per detik, sisanya sekali
	sec, sent, step := 0, 0, 0
	var win lossWindow
	cover := func(in fecIn) (part float64, kbps int, hold bool) {
		in.fps, in.room, in.video = n.fps, c.room(), float64(sent)/c.ratio
		in.sure = pacer.random()
		part, kbps, hold = fec.observe(backup != nil, in)
		backup.set(part, kbps)
		fec.excuse(c)
		return
	}
	cover(fecIn{idle: true})
	var tick func()
	tick = func() {
		was := c.limit
		if pacer.learn(w); fec.due(pacer.fate(), pacer.random()) {
			cover(fecIn{fate: pacer.fate()})
		}
		defer func() { pacer.set(fec.pace(netPace(fec.load(c.limit)), c)) }()
		if !n.steps {
			c.sprint(pacer.wide())
		}
		c.hungry(fec.part1())
		swap := c.tick(sent < rateIdleKbps)
		c.whole(was, fec.part1())
		if swap {
			ease := c.limit > was || c.undo != nil && c.undo.drip
			if ease {
				cover(fecIn{idle: true})
			}
			cap, extra[1] = fec.video(c.limit), fec.extra
			restart(!ease)
			if c.limit < was {
				r.cuts = append(r.cuts, sec)
			} else {
				r.raises = append(r.raises, sec)
			}
			if n.log != nil {
				n.log(fmt.Sprintf("%.1f: %d -> %d (%s)", secs(), was, c.limit, c.why))
			}
		}
		if now-lastRestart > 2*time.Second && w.broken() {
			restart(false)
			r.keyRestarts++
		}
		if step++; step%10 == 0 {
			sent = r.sent[sec] * 8 / 1000
			r.limits[sec] = c.limit
			gone := int32(top - int64(came))
			loss := win.observe(time.Unix(0, 0).Add(now), uint32(top), gone)
			part, kbps, hold := cover(fecIn{fate: pacer.fate(), idle: sent < rateIdleKbps})
			if was := c.limit; fec.pardon(c) {
				cover(fecIn{idle: true})
				if r.raises = append(r.raises, sec); n.log != nil {
					n.log(fmt.Sprintf("%.1f: %d -> %d (%s)", secs(), was, c.limit, c.why))
				}
			}
			if hold {
				r.held++
			}
			if n.log != nil {
				f := pacer.fate()
				n.log(fmt.Sprintf("%.1f: hilang %.1f%% (%d paket, %d gambar), acak %v, menutup %.1f%% dengan %d kbps (%v), gambar %d dari %d, jalurnya %.0f", secs(), loss*100, f.lost, f.hits, fec.sure, part*100, kbps, c.room(), fec.video(c.limit), c.limit, pacer.wide()))
			}
			if v := fec.video(c.limit); v != cap { // EaseNetCap
				restart(false)
				cap, extra[1] = v, fec.extra
			}
			sec++
		}
		if sec < n.secs {
			after(100*time.Millisecond, tick)
		}
	}
	after(100*time.Millisecond, tick)
	var watch func()
	watch = func() {
		after(20*time.Millisecond, watch)
		if z.look(now, len(missing)) && now-lastRestart > 2*time.Second {
			restart(false)
			r.keyRestarts++
		}
	}
	after(20*time.Millisecond, watch)
	end := begin + time.Duration(n.secs)*time.Second
	for h.Len() > 0 {
		e := heap.Pop(h).(simEvent)
		if e.at > end {
			break
		}
		now = max(now, e.at)
		e.f()
	}
	r.last = c.limit
	return r
}

// lieTo mengganti nasib paket di laporan.
func lieTo(t *rtcp.TransportLayerCC, f func(uint16) uint16) {
	var syms []uint16
	for _, c := range t.PacketChunks {
		switch c := c.(type) {
		case *rtcp.RunLengthChunk:
			for i := 0; i < int(c.RunLength); i++ {
				syms = append(syms, c.PacketStatusSymbol)
			}
		case *rtcp.StatusVectorChunk:
			syms = append(syms, c.SymbolList...)
		}
	}
	syms = syms[:min(len(syms), int(t.PacketStatusCount))]
	var deltas []*rtcp.RecvDelta
	k := 0
	t.PacketChunks = nil
	for _, s := range syms {
		d := &rtcp.RecvDelta{}
		if s != rtcp.TypeTCCPacketNotReceived && k < len(t.RecvDeltas) {
			d = t.RecvDeltas[k]
			k++
		}
		if s = f(s); s != rtcp.TypeTCCPacketNotReceived {
			deltas = append(deltas, d)
		}
		t.PacketChunks = append(t.PacketChunks, &rtcp.RunLengthChunk{PacketStatusSymbol: s, RunLength: 1})
	}
	t.RecvDeltas = deltas
}

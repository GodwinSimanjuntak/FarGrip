package lend

// Kamera pengontrol ke kamera virtual (rencana/desain/mic-kamera.md): paket RTP VP8 dirangkai menjadi gambar utuh, didekode satu proses
// ffmpeg menjadi NV12 1280x720, lalu ditaruh di CamSink. Tanpa Win32 supaya bisa dites di Linux dengan ffmpeg sungguhan.
//
//   - Tunda dijaga kecil: tidak ada yang mengantre. Paket yang hilang ditunggu sebentar (pion memintanya lagi lewat NACK); bila tetap tidak
//     datang, gambar terakhir diam sampai gambar utuh berikutnya (keyframe), yang diminta paling sering sekali per detik.
//   - Ukuran gambar boleh berubah di tengah jalan: browser menyesuaikannya dengan jaringan. ffmpeg memberi tepi hitam bila perlu.
//   - ffmpeg yang mati dimulai lagi, paling banyak camCrashes kali dalam camCrashIn. Sesudah itu kameranya "failed" sampai dimatikan.

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"fargrip/internal/common"

	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
)

const (
	vp8LostWait = 250 * time.Millisecond // paket yang hilang ditunggu selama ini sejak paket sesudahnya datang
	vp8Held     = 2048                   // paket yang ditahan; lebih dari ini penomorannya kacau
	camKeyEvery = time.Second            // jarak permintaan keyframe
	camQueue    = 20                     // gambar yang menunggu ffmpeg
	camCrashes  = 3
	camCrashIn  = 30 * time.Second
	camStuck    = 5 * time.Second // ffmpeg menerima gambar tapi selama ini tidak menghasilkan apa pun
)

// vp8Frame = satu gambar VP8 utuh.
type vp8Frame struct {
	key  bool
	ts   uint32
	data []byte
}

type vp8Pkt struct {
	ts     uint32
	marker bool
	start  bool // paket pertama sebuah gambar
	key    bool // berlaku bila start
	data   []byte
	at     time.Time
}

// vp8Asm merangkai paket, yang boleh datang tidak berurutan, menjadi gambar berurutan.
type vp8Asm struct {
	pkts map[int64]vp8Pkt
	next int64 // paket pertama gambar berikutnya
	last int64 // nomor terbaru, diperpanjang
	any  bool
	sync bool // gambar sebelumnya lengkap; false = tunggu keyframe
}

// push menerima satu paket dan mengembalikan gambar yang menjadi utuh. needKey: tanpa keyframe tidak ada yang bisa ditampilkan lagi.
func (a *vp8Asm) push(p *rtp.Packet, now time.Time) (out []vp8Frame, needKey bool) {
	var d codecs.VP8Packet
	data, err := d.Unmarshal(p.Payload)
	if err != nil || len(data) == 0 { // isian kosong untuk mengukur jalur: nomornya tetap dihitung
		data = nil
	}
	seq := p.SequenceNumber
	ext := int64(seq)
	if a.any {
		ext = a.last + int64(int16(seq-uint16(a.last)))
	}
	if !a.any || ext > a.last+vp8Held || ext < a.last-vp8Held {
		*a = vp8Asm{pkts: map[int64]vp8Pkt{}, any: true, last: ext, next: ext}
	}
	a.last = max(a.last, ext)
	if ext < a.next {
		return nil, !a.sync
	}
	start := len(data) > 0 && d.S == 1 && d.PID == 0
	a.pkts[ext] = vp8Pkt{ts: p.Timestamp, marker: p.Marker, start: start, key: start && data[0]&1 == 0, data: data, at: now}
	for {
		if f, ok := a.take(); ok {
			out = append(out, f)
			continue
		}
		if a.sync && !a.lost(now) && !a.newer() {
			break
		}
		if !a.skip() {
			break
		}
	}
	return out, !a.sync
}

// take mengambil gambar di next bila sudah utuh.
func (a *vp8Asm) take() (f vp8Frame, ok bool) {
	if !a.sync {
		return f, false
	}
	for {
		p, ok := a.pkts[a.next]
		if !ok {
			return f, false
		}
		if len(p.data) > 0 {
			break
		}
		delete(a.pkts, a.next)
		a.next++
	}
	return a.whole(a.next)
}

// whole mengambil gambar yang mulai di from bila semua paketnya ada, dan memajukan next.
func (a *vp8Asm) whole(from int64) (f vp8Frame, ok bool) {
	first := a.pkts[from]
	for n := from; ; n++ {
		p, ok := a.pkts[n]
		if !ok || len(p.data) > 0 && p.ts != first.ts {
			return f, false
		}
		if !p.marker || len(p.data) == 0 {
			continue
		}
		f = vp8Frame{key: first.key, ts: first.ts}
		for i := from; i <= n; i++ {
			f.data = append(f.data, a.pkts[i].data...)
		}
		for i := range a.pkts {
			if i <= n {
				delete(a.pkts, i)
			}
		}
		a.next = n + 1
		return f, first.start
	}
}

// lost: ada nomor yang terlewat, dan yang sesudahnya sudah vp8LostWait menunggu. Gambar besar yang masih datang tanpa terputus bukan
// kehilangan, selambat apa pun jalurnya.
func (a *vp8Asm) lost(now time.Time) bool {
	gap := a.next
	for ; gap <= a.last; gap++ {
		if _, ok := a.pkts[gap]; !ok {
			break
		}
	}
	if gap > a.last {
		return false
	}
	oldest := now
	for n, p := range a.pkts {
		if n > gap && p.at.Before(oldest) {
			oldest = p.at
		}
	}
	return now.Sub(oldest) >= vp8LostWait
}

// newer: sesudah paket yang ditunggu sudah ada keyframe utuh, jadi tidak ada gunanya menunggu.
func (a *vp8Asm) newer() bool {
	for n, p := range a.pkts {
		if p.key && n > a.next && a.has(n) {
			return true
		}
	}
	return false
}

// skip meninggalkan gambar yang rusak dan maju ke keyframe berikutnya yang sudah mulai datang; true = keyframe itu utuh.
func (a *vp8Asm) skip() bool {
	from := a.next
	if a.sync { // yang di next sendiri rusak
		from++
	}
	a.sync = false
	best := int64(-1)
	for n, p := range a.pkts {
		if p.key && n >= from && (best < 0 || n < best) {
			best = n
		}
	}
	if best < 0 {
		return false
	}
	for n := range a.pkts {
		if n < best {
			delete(a.pkts, n)
		}
	}
	a.next, a.sync = best, true // yang belum lengkap ditunggu seperti gambar lain
	return a.has(best)
}

// has: gambar yang mulai di from sudah utuh.
func (a *vp8Asm) has(from int64) bool {
	for n := from; ; n++ {
		p, ok := a.pkts[n]
		if !ok || len(p.data) > 0 && p.ts != a.pkts[from].ts {
			return false
		}
		if p.marker && len(p.data) > 0 {
			return true
		}
	}
}

// camDec = satu kamera yang sedang menyala: dari paket RTP sampai CamSink.
type camDec struct {
	ffmpeg string
	sink   CamSink
	tame   func(*exec.Cmd) (started func()) // sembunyikan jendelanya dan ikat ke umur aplikasi
	askKey func()                           // minta keyframe ke pengontrol
	failed func(error)                      // menyerah; dipanggil paling banyak sekali

	mu     sync.Mutex // dipegang rtp
	asm    vp8Asm
	need   bool
	asked  time.Time
	frames chan vp8Frame
	quit   chan struct{}
	done   chan struct{}
	once   sync.Once
	shown  atomic.Int64 // gambar yang sampai ke sink
}

func NewCamDec(ffmpeg string, sink CamSink, tame func(*exec.Cmd) func(), askKey func(), failed func(error)) *camDec {
	d := &camDec{ffmpeg: ffmpeg, sink: sink, tame: tame, askKey: askKey, failed: failed,
		frames: make(chan vp8Frame, camQueue), quit: make(chan struct{}), done: make(chan struct{})}
	go d.run()
	return d
}

// Rtp menerima satu paket dari jaringan; tidak pernah menunggu ffmpeg.
func (d *camDec) Rtp(p *rtp.Packet) {
	d.mu.Lock()
	defer d.mu.Unlock()
	now := time.Now()
	list, need := d.asm.push(p, now)
	for _, f := range list {
		if d.need && !f.key {
			continue
		}
		select {
		case d.frames <- f:
			d.need = false
		default: // ffmpeg tertinggal: buang yang menunggu, mulai lagi dari keyframe
			d.need = true
			d.drain()
		}
	}
	if (need || d.need) && now.Sub(d.asked) >= camKeyEvery {
		d.asked = now
		d.askKey()
	}
}

func (d *camDec) drain() {
	for {
		select {
		case <-d.frames:
		default:
			return
		}
	}
}

// restart: ffmpeg yang baru hanya bisa mulai dari keyframe.
func (d *camDec) restart() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.need = true
	d.drain()
}

func (d *camDec) run() {
	defer close(d.done)
	defer common.Guard("kamera pengontrol")
	var crash []time.Time
	for {
		var first vp8Frame
		for !first.key {
			select {
			case <-d.quit:
				return
			case first = <-d.frames:
			}
		}
		err := d.decode(first)
		if err == nil {
			return
		}
		now := time.Now()
		crash = append(crash, now)
		for now.Sub(crash[0]) > camCrashIn {
			crash = crash[1:]
		}
		log.Printf("kamera pengontrol: ffmpeg berhenti (%d kali dalam %v): %v", len(crash), camCrashIn, err)
		if len(crash) >= camCrashes {
			d.failed(err)
			return
		}
		d.restart()
	}
}

// decode menjalankan satu proses ffmpeg mulai dari keyframe first; nil = close dipanggil.
func (d *camDec) decode(first vp8Frame) error {
	cmd := exec.Command(d.ffmpeg, camArgs()...)
	started := func() {}
	if d.tame != nil {
		started = d.tame(cmd)
	}
	var note bytes.Buffer
	cmd.Stderr = &capped{w: &note, left: 2000}
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	started()
	ended := make(chan error, 2)
	var got atomic.Int64
	read := make(chan struct{})
	go func() { // gambar jadi
		defer close(read)
		pic := make([]byte, Nv12Size(CamW, CamH))
		for {
			if _, err := io.ReadFull(out, pic); err != nil {
				ended <- err
				return
			}
			got.Add(1)
			d.shown.Add(1)
			d.sink.Put(CamPic{Kind: PicNV12, W: CamW, H: CamH, Data: pic})
		}
	}()
	defer func() {
		cmd.Process.Kill()
		in.Close()
		<-read
		cmd.Wait()
	}()
	feed := make(chan vp8Frame, 1)
	defer close(feed)
	go func() { // ditulis goroutine sendiri: ffmpeg yang macet tidak boleh menahan close
		w := ivfWriter{w: in}
		for f := range feed {
			if err := w.frame(f); err != nil {
				ended <- err
				return
			}
		}
	}()
	sent, seen, since := int64(0), int64(0), time.Now()
	check := time.NewTicker(time.Second)
	defer check.Stop()
	next, queue := first, feed
	for {
		src := d.frames
		if queue != nil {
			src = nil // satu per satu: yang berikutnya baru diambil sesudah ini diterima
		}
		select {
		case <-d.quit:
			return nil
		case err := <-ended:
			return fmt.Errorf("%w: %s", err, strings.TrimSpace(note.String()))
		case next = <-src:
			queue = feed
		case queue <- next:
			sent, queue = sent+1, nil
		case <-check.C:
			if n := got.Load(); n != seen || sent == 0 {
				seen, sent, since = n, 0, time.Now()
			} else if time.Since(since) >= camStuck {
				return errors.New("tidak menghasilkan gambar")
			}
		}
	}
}

// Close mematikan ffmpeg; sesudah kembali sink tidak dipakai lagi.
func (d *camDec) Close() {
	d.once.Do(func() { close(d.quit) })
	<-d.done
}

// camArgs: satu utas (dekoder per utas menahan satu gambar per utas), tanpa memeriksa awal alirannya, dan tiap gambar langsung ditulis.
// Tanpa "-fflags nobuffer": itu membuang gambar pertama, dan di sini gambar pertama satu-satunya keyframe.
func camArgs() []string {
	size := fmt.Sprintf("%d:%d", CamW, CamH)
	return []string{"-hide_banner", "-loglevel", "error", "-flags", "low_delay", "-probesize", "32", "-analyzeduration", "0",
		"-threads", "1", "-f", "ivf", "-i", "pipe:0", "-an",
		"-vf", "scale=" + size + ":force_original_aspect_ratio=decrease:force_divisible_by=2:flags=fast_bilinear,pad=" + size + ":(ow-iw)/2:(oh-ih)/2,setsar=1,format=nv12",
		"-fps_mode", "passthrough", "-c:v", "rawvideo", "-threads", "1", "-f", "rawvideo", "-flush_packets", "1", "pipe:1"}
}

// ivfWriter membungkus gambar VP8 sebagai berkas IVF, bentuk paling sederhana yang dibaca ffmpeg.
type ivfWriter struct {
	w    io.Writer
	any  bool
	last uint32
	pts  uint64
	buf  []byte
}

func (v *ivfWriter) frame(f vp8Frame) error {
	le := binary.LittleEndian
	v.buf = v.buf[:0]
	if !v.any {
		v.any, v.last = true, f.ts
		h := make([]byte, 32)
		copy(h, "DKIF")
		le.PutUint16(h[6:], 32)
		copy(h[8:], "VP80")
		w, ht := CamW, CamH
		if len(f.data) >= 10 { // ukurannya ada di kepala keyframe
			w, ht = int(le.Uint16(f.data[6:])&0x3fff), int(le.Uint16(f.data[8:])&0x3fff)
		}
		le.PutUint16(h[12:], uint16(w))
		le.PutUint16(h[14:], uint16(ht))
		le.PutUint32(h[16:], 90000)
		le.PutUint32(h[20:], 1)
		v.buf = append(v.buf, h...)
	}
	v.pts += uint64(max(1, int32(f.ts-v.last))) // selalu maju, juga bila jam pengirimnya melompat
	v.last = f.ts
	v.buf = le.AppendUint32(v.buf, uint32(len(f.data)))
	v.buf = le.AppendUint64(v.buf, v.pts)
	v.buf = append(v.buf, f.data...)
	_, err := v.w.Write(v.buf)
	return err
}

// capped menyimpan awal tulisannya saja.
type capped struct {
	w    io.Writer
	left int
}

func (c *capped) Write(p []byte) (int, error) {
	n := min(len(p), c.left)
	c.left -= n
	c.w.Write(p[:n])
	return len(p), nil
}

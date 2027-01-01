package media

// Yang datang dari PC ini sendiri, bukan dari jaringan: sanggup tidaknya ia menangkap dan meng-encode secepat fps pilihan
// (BUG-68), dan jatah permintaan keyframe. Selain itu cara membungkus frame yang terdiri dari banyak potongan kecil.

import (
	"bytes"
	"encoding/binary"
	"io"
	"math"
	"sync"
	"time"

	"fargrip/internal/network"

	"github.com/pion/rtp/codecs"
)

const (
	pacePause = 250 * time.Millisecond // jeda sepanjang ini = tangkapannya berhenti (layar aman, encoder direstart), bukan lambat
	paceSlow  = 0.8                    // di bawah sebagian ini dari yang diminta = lambat
	paceFor   = 5                      // detik lambat (yang mengikuti mengurangi satu) sebelum fps diturunkan
	paceOK    = time.Minute            // pilihan yang bertahan selama ini: jeda mencoba lagi mulai dari awal
	workLeast = 10                     // gambar per detik dari perekam yang cukup untuk dinilai
	workFull  = 0.8                    // perekam yang mengerjakan gambar selama bagian waktu ini tidak sempat menunggu yang berikutnya
)

// paceWaits = jeda sebelum pilihan pengguna dicoba lagi, sesudah gagal sekali, dua kali, dan seterusnya. Yang pertama pendek:
// PC yang sibuk sebentar tidak boleh kehilangan fps-nya bermenit-menit.
var paceWaits = []time.Duration{15 * time.Second, 30 * time.Second, time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute}

// grabCount menghitung frame yang ditangkap. Yang keluar dari encoder tidak dipakai: libx264 tidak menerima frame yang sama
// (IdleFilter), jadi layar yang hanya berkedip menghasilkan sedikit frame di PC secepat apa pun.
type grabCount struct {
	mu   sync.Mutex
	last time.Duration
	seen bool
	n    int
	span time.Duration

	jobs int           // perekam: gambar yang dikerjakan ...
	busy time.Duration // ... dan lamanya
}

func (g *grabCount) add(now time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if gap := now - g.last; g.seen && gap < pacePause {
		g.n++
		g.span += max(0, gap)
	}
	g.last, g.seen = now, true
}

// work mencatat satu gambar dari perekam, yang dikerjakan selama d. Perekam hanya mengirim yang berubah, jadi banyaknya tidak bercerita
// tentang PC ini; lamanya ya.
func (g *grabCount) work(d time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.jobs, g.busy = g.jobs+1, g.busy+max(0, d)
}

// rate = frame per detik sejak terakhir dipanggil, over yang lalu; 0 = tidak cukup terukur. Untuk perekam: yang sanggup dikerjakannya, dan tak
// terhingga selagi ia sempat menunggu gambar berikutnya. Kartu grafis yang menganggur bekerja pelan, jadi lamanya saja tidak berarti lambat.
func (g *grabCount) rate(over time.Duration) (fps float64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.jobs >= workLeast {
		if fps = math.Inf(1); g.busy.Seconds() >= workFull*over.Seconds() {
			fps = float64(g.jobs) / g.busy.Seconds()
		}
	}
	g.jobs, g.busy = 0, 0
	if g.span >= time.Second/2 {
		fps = float64(g.n) / g.span.Seconds()
	}
	g.n, g.span = 0, 0
	return fps
}

// reset: encoder baru, jeda sebelumnya tidak dihitung.
func (g *grabCount) reset() {
	g.mu.Lock()
	g.n, g.span, g.seen, g.jobs, g.busy = 0, 0, false, 0, 0
	g.mu.Unlock()
}

const grabKey = "bdgrab"

// grabFilter dipasang tepat sebelum IdleFilter: ffmpeg menulis satu baris ke stderr tiap kali frame lewat, saat itu juga.
const grabFilter = "metadata=mode=add:key=" + grabKey + ":value=1,metadata=mode=print:key=" + grabKey + `:file=pipe\\:2:direct=1`

// grabLines membaca stderr ffmpeg: baris dari grabFilter dihitung lewat frame, selain itu diteruskan ke rest.
type grabLines struct {
	frame func()
	rest  io.Writer
	part  []byte
}

func (g *grabLines) Write(p []byte) (int, error) {
	g.part = append(g.part, p...)
	for {
		i := bytes.IndexByte(g.part, '\n')
		if i < 0 {
			break
		}
		switch line := g.part[:i+1]; {
		case bytes.HasPrefix(line, []byte("frame:")): // "frame:12 pts:12 pts_time:0.2"
			g.frame()
		case bytes.HasPrefix(line, []byte(grabKey+"=")):
		default:
			g.rest.Write(line)
		}
		g.part = g.part[i+1:]
	}
	if len(g.part) > 4096 { // bukan baris kita
		g.rest.Write(g.part)
		g.part = nil
	}
	return len(p), nil
}

// paceCtl = batas fps dari PC ini; satu untuk encoder yang dipakai bersama. Nol = pilihan pengguna berlaku.
type paceCtl struct {
	limit   int
	slow    int
	fails   int
	retryAt time.Time
	since   time.Time // pilihan pengguna berjalan lagi sejak ini
}

// observe dipanggil tiap detik. got = frame per detik yang ditangkap (0 = tidak terukur), want = yang diminta dari encoder.
// true bila batasnya berganti.
func (c *paceCtl) observe(now time.Time, got float64, want int) bool {
	if c.limit > 0 {
		if now.Before(c.retryAt) {
			return false
		}
		c.limit, c.slow, c.since = 0, 0, now
		return true
	}
	if c.since.IsZero() {
		c.since = now
	}
	if got <= 0 || want <= network.SmoothFPS {
		return false
	}
	if got >= paceSlow*float64(want) {
		c.slow = max(0, c.slow-1)
		if now.Sub(c.since) >= paceOK {
			c.fails = 0
		}
		return false
	}
	if c.slow++; c.slow < paceFor {
		return false
	}
	c.limit = network.SmoothFPS
	for _, f := range []int{60, 90, 120} {
		if f < want && float64(f) <= got/0.9 {
			c.limit = f
		}
	}
	c.retryAt = now.Add(paceWaits[min(c.fails, len(paceWaits)-1)])
	c.fails++
	c.slow = 0
	return true
}

// tooHeavy: PC yang tidak sanggup fps pilihannya dengan encoder CPU mungkin hanya tidak sanggup bitrate yang dinaikkan FlowCtl
// (LongTail = mode Otomatis lewat internet, chosen 0 = bitrate Otomatis). Yang itu dikembalikan dulu, sekali, sebelum fps-nya
// diturunkan.
func tooHeavy(encoder string, chosen int, run network.VideoSettings) bool {
	return cpuEncoder(encoder) && chosen == 0 && run.LongTail && run.BitrateKbps > network.FlowStart
}

// KeyGate = jatah permintaan keyframe satu penonton selagi ada penonton lain: tiap keyframe merestart encoder bersama.
type KeyGate struct {
	mu   sync.Mutex
	left float64
	at   time.Time
}

const (
	KeyBurst = 3
	keyEvery = 20 * time.Second
)

func (k *KeyGate) Allow(now time.Time) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.at.IsZero() {
		k.left = KeyBurst
	} else {
		k.left = min(KeyBurst, k.left+now.Sub(k.at).Seconds()/keyEvery.Seconds())
	}
	k.at = now
	if k.left < 1 {
		return false
	}
	k.left--
	return true
}

// packPayloader = pembungkus H.264 bawaan pion, ditambah: potongan kecil yang berurutan digabung dalam satu paket (STAP-A).
// libx264 memotong tiap frame sebanyak thread-nya, dan tanpa ini tiap potongan menjadi paket sendiri: dengan 16 thread di
// 60 fps kepala paketnya saja ±550 kbps.
type packPayloader struct{ in codecs.H264Payloader }

func (p *packPayloader) Payload(mtu uint16, b []byte) [][]byte {
	parts := p.in.Payload(mtu, b)
	out := parts[:0]
	var group [][]byte
	size := 1
	flush := func() {
		if len(group) == 1 {
			out = append(out, group[0])
		} else if len(group) > 1 {
			one := make([]byte, 1, size)
			for _, n := range group {
				one[0] = max(one[0], n[0]&0x60|24) // NRI tertinggi di antaranya
				one = binary.BigEndian.AppendUint16(one, uint16(len(n)))
				one = append(one, n...)
			}
			out = append(out, one)
		}
		group, size = nil, 1
	}
	for _, n := range parts {
		if t := n[0] & 0x1f; t == 0 || t >= 24 { // sudah gabungan, atau potongan dari yang besar
			flush()
			out = append(out, n)
			continue
		}
		if size+2+len(n) > int(mtu) {
			flush()
		}
		group, size = append(group, n), size+2+len(n)
	}
	flush()
	return out
}

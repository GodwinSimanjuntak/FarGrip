package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
)

// testFFmpeg = ffmpeg di mesin ini, untuk tes yang mendekode sungguhan.
func testFFmpeg(t *testing.T) string {
	t.Helper()
	p := os.Getenv("FARGRIP_UJI_FFMPEG")
	if p == "" {
		var err error
		if p, err = exec.LookPath("ffmpeg"); err != nil {
			t.Skip("ffmpeg tidak ada di mesin ini")
		}
	}
	return p
}

// vp8Clip membuat gambar VP8 dengan ffmpeg: n gambar berukuran w x h, kiri berwarna left dan kanan right (nama warna ffmpeg).
func vp8Clip(t *testing.T, ffmpeg string, w, h, n int, left, right string) [][]byte {
	t.Helper()
	file := filepath.Join(t.TempDir(), "klip.ivf")
	src := fmt.Sprintf("color=%s:s=%dx%d:r=30,drawbox=x=iw/2:w=iw/2:h=ih:t=fill:c=%s", left, w, h, right)
	if out, err := exec.Command(ffmpeg, "-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i", src, "-frames:v", fmt.Sprint(n),
		"-c:v", "libvpx", "-deadline", "realtime", "-g", "1000", "-b:v", "1M", file).CombinedOutput(); err != nil {
		t.Skipf("ffmpeg ini tidak bisa membuat VP8: %v %s", err, out)
	}
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var list [][]byte
	for b = b[32:]; len(b) > 12; {
		size := int(binary.LittleEndian.Uint32(b))
		list = append(list, b[12:12+size])
		b = b[12+size:]
	}
	if len(list) != n {
		t.Fatalf("%d gambar, seharusnya %d", len(list), n)
	}
	return list
}

// vp8Send mengubah gambar menjadi paket RTP seperti dari browser.
type vp8Send struct {
	seq uint16
	ts  uint32
}

func (s *vp8Send) packets(frame []byte) (list []*rtp.Packet) {
	parts := (&codecs.VP8Payloader{}).Payload(400, frame)
	s.ts += 3000
	for i, p := range parts {
		s.seq++
		list = append(list, &rtp.Packet{Header: rtp.Header{Version: 2, SequenceNumber: s.seq, Timestamp: s.ts, Marker: i == len(parts)-1}, Payload: p})
	}
	return list
}

func fakeVP8(key bool, id byte, size int) []byte {
	b := bytes.Repeat([]byte{id}, size)
	b[0] = 1
	if key {
		b[0] = 0
	}
	return b
}

// Paket yang teracak, dobel, dan hilang: gambar yang keluar selalu utuh dan berurutan, dan sesudah yang hilang mulai lagi dari keyframe.
func TestVP8Asm(t *testing.T) {
	now := time.Unix(1000, 0)
	got := ""
	need := false
	var a vp8Asm
	feed := func(list ...*rtp.Packet) {
		for _, p := range list {
			var out []vp8Frame
			out, need = a.push(p, now)
			for _, f := range out {
				if len(f.data) != 1000 || f.data[999] != f.data[1] {
					t.Fatalf("gambar tidak utuh: %d byte", len(f.data))
				}
				if f.key {
					got += "K"
				}
				got += string(f.data[1])
			}
		}
	}
	check := func(what, want string, wantNeed bool) {
		t.Helper()
		if got != want || need != wantNeed {
			t.Fatalf("%s: %q, perlu keyframe %v; seharusnya %q, %v", what, got, need, want, wantNeed)
		}
		got = ""
	}
	s := vp8Send{seq: 65530}
	frame := func(key bool, id byte) []*rtp.Packet { return s.packets(fakeVP8(key, id, 1000)) }

	feed(frame(false, 'x')...)
	check("mulai di tengah", "", true)
	feed(frame(true, 'a')...)
	feed(frame(false, 'b')...)
	check("dari keyframe, nomor melewati 65535", "Kab", false)
	c, d := frame(false, 'c'), frame(false, 'd')
	feed(d[1], d[0], c[2], c[0])
	check("teracak, belum utuh", "", false)
	feed(c[1], c[1], d[2], d[2])
	check("teracak dan dobel", "cd", false)

	e, f := frame(false, 'e'), frame(false, 'f')
	feed(e[0], e[2])
	feed(f...)
	now = now.Add(vp8LostWait - time.Millisecond)
	feed(frame(false, 'g')...)
	check("paket hilang masih ditunggu", "", false)
	feed(e[1])
	check("kiriman ulangnya datang", "efg", false)

	h := frame(false, 'h')
	feed(h[0], h[2])
	now = now.Add(vp8LostWait)
	feed(frame(false, 'i')...)
	check("tidak datang", "", true)
	feed(h[1])
	feed(frame(false, 'j')...)
	check("tanpa keyframe tidak ada yang keluar", "", true)
	k := frame(true, 'k')
	feed(k[0])
	check("keyframe mulai datang", "", false)
	feed(k[1], k[2])
	feed(frame(false, 'l')...)
	check("lanjut dari keyframe", "Kkl", false)

	m := frame(false, 'm')
	feed(m[1], m[2])
	feed(frame(true, 'n')...)
	check("keyframe utuh mendahului paket yang ditunggu", "Kn", false)

	o := frame(true, 'o') // keyframe yang datang lambat tanpa terputus bukan kehilangan
	feed(o[0])
	now = now.Add(time.Second)
	feed(o[1])
	now = now.Add(time.Second)
	feed(o[2])
	check("gambar besar di jalur lambat", "Ko", false)

	p := frame(true, 'p') // keyframe yang rusak: tunggu yang berikutnya
	feed(p[0], p[2])
	now = now.Add(vp8LostWait)
	feed(frame(false, 'q')...)
	check("keyframe rusak", "", true)
	s.seq++
	feed(&rtp.Packet{Header: rtp.Header{SequenceNumber: s.seq, Timestamp: s.ts}}) // isian kosong
	feed(frame(true, 'r')...)
	s.seq++
	feed(&rtp.Packet{Header: rtp.Header{SequenceNumber: s.seq, Timestamp: s.ts}})
	feed(frame(false, 's')...)
	check("isian kosong di antara gambar", "Krs", false)
	s.seq += 20000
	feed(frame(true, 't')...)
	check("penomoran baru", "Kt", false)
}

// camSpy = kamera virtual tiruan: gambar terakhir dan jumlahnya.
type camSpy struct {
	mu    sync.Mutex
	pic   []byte
	n     int
	at    time.Time
	blank int
	shut  int
}

func (c *camSpy) put(p camPic) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pic, c.n, c.at = append(c.pic[:0], p.Data...), c.n+1, time.Now()
}
func (c *camSpy) neutral() { c.mu.Lock(); c.blank++; c.mu.Unlock() }
func (c *camSpy) close()   { c.mu.Lock(); c.shut++; c.mu.Unlock() }
func (c *camSpy) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n
}

// yuv = warna di titik x, y gambar terakhir.
func (c *camSpy) yuv(x, y int) [3]int {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.pic) == 0 {
		return [3]int{}
	}
	at := camW*camH + y/2*camW + x/2*2
	return [3]int{int(c.pic[y*camW+x]), int(c.pic[at]), int(c.pic[at+1])}
}

func nearYUV(a, b [3]int) bool {
	for i := range a {
		if a[i]-b[i] > 6 || b[i]-a[i] > 6 {
			return false
		}
	}
	return true
}

func waitPicture(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("menunggu: %s", what)
		}
	}
}

var (
	yuvRed   = [3]int{81, 90, 240}
	yuvBlue  = [3]int{41, 240, 110}
	yuvGreen = [3]int{145, 54, 34} // "lime" di ffmpeg
	yuvBlack = [3]int{16, 128, 128}
)

// Gambar dari paket sampai ke kamera lewat ffmpeg sungguhan: warnanya benar, ukuran yang berganti di tengah jalan diberi tepi hitam, dan
// kehilangan paket pulih dengan keyframe.
func TestCamDec(t *testing.T) {
	ff := testFFmpeg(t)
	hd, small, tall := vp8Clip(t, ff, 1280, 720, 60, "red", "blue"), vp8Clip(t, ff, 640, 480, 30, "lime", "red"), vp8Clip(t, ff, 360, 640, 30, "blue", "lime")
	cam, asks := &camSpy{}, atomic.Int32{}
	d := newCamDec(ff, cam, nil, func() { asks.Add(1) }, func(err error) { t.Error(err) })
	defer d.close()
	var s vp8Send
	play := func(clip [][]byte, drop func(i int) bool) {
		for i, f := range clip {
			for _, p := range s.packets(f) {
				if !drop(i) {
					d.rtp(p)
				}
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	none := func(int) bool { return false }
	half := func(what string, x0, x1, y int, left, right [3]int) {
		t.Helper()
		waitPicture(t, what, func() bool { return nearYUV(cam.yuv(x0, y), left) && nearYUV(cam.yuv(x1, y), right) })
	}
	play(hd[:30], none)
	half("merah dan biru", 200, 1000, 360, yuvRed, yuvBlue)
	waitPicture(t, "semua gambar", func() bool { return cam.count() == 30 })
	play(small, none)
	half("640x480 di tengah", 400, 900, 360, yuvGreen, yuvRed)
	if b := cam.yuv(80, 360); !nearYUV(b, yuvBlack) {
		t.Errorf("tepi kiri 640x480: %v", b)
	}
	play(tall, none)
	half("gambar tegak", 560, 720, 360, yuvBlue, yuvGreen)
	if b := cam.yuv(300, 360); !nearYUV(b, yuvBlack) {
		t.Errorf("tepi kiri gambar tegak: %v", b)
	}
	if n := asks.Load(); n != 0 {
		t.Errorf("%d keyframe diminta tanpa alasan", n)
	}
	n := cam.count()
	play(hd, func(i int) bool { return i == 0 }) // keyframe-nya hilang
	if got := cam.count(); got > n {
		t.Errorf("%d gambar rusak ditampilkan", got-n)
	}
	if n := asks.Load(); n < 1 || n > 2 {
		t.Errorf("keyframe diminta %d kali dalam 0,6 detik", n)
	}
	play(hd, none)
	half("pulih dari keyframe", 200, 1000, 360, yuvRed, yuvBlue)
}

// ffmpeg yang selalu gagal dicoba beberapa kali lalu dilaporkan, tidak berputar terus.
func TestCamDecFails(t *testing.T) {
	bad := filepath.Join(t.TempDir(), "bukan-ffmpeg")
	failed := make(chan error, 9)
	d := newCamDec(bad, &camSpy{}, nil, func() {}, func(err error) { failed <- err })
	var s vp8Send
	stop := time.After(3 * time.Second)
	for i := 0; len(failed) == 0; i++ {
		select {
		case <-stop:
			t.Fatal("tidak pernah menyerah")
		default:
		}
		for _, p := range s.packets(fakeVP8(true, 'a', 1000)) {
			d.rtp(p)
		}
		time.Sleep(time.Millisecond)
	}
	for range 50 {
		for _, p := range s.packets(fakeVP8(true, 'a', 1000)) {
			d.rtp(p)
		}
	}
	d.close()
	d.close()
	if len(failed) != 1 {
		t.Errorf("dilaporkan %d kali", len(failed))
	}
}

// Tunda dari paket pertama sebuah gambar sampai gambarnya ada di kamera, dengan 30 gambar per detik dan 2% paket teracak.
func TestCamDecDelay(t *testing.T) {
	ff := testFFmpeg(t)
	clip := vp8Clip(t, ff, 1280, 720, 90, "red", "blue")
	cam := &camSpy{}
	d := newCamDec(ff, cam, nil, func() {}, func(err error) { t.Error(err) })
	defer d.close()
	var s vp8Send
	rnd := rand.New(rand.NewSource(1))
	var ms []float64
	for i, f := range clip {
		list := s.packets(f)
		if len(list) > 1 && rnd.Intn(50) == 0 {
			slices.Reverse(list)
		}
		start := time.Now()
		for _, p := range list {
			d.rtp(p)
		}
		waitPicture(t, fmt.Sprintf("gambar %d", i+1), func() bool { return cam.count() == i+1 }) // tanpa menunggu gambar berikutnya
		if i >= 10 {
			ms = append(ms, cam.at.Sub(start).Seconds()*1000)
		}
		time.Sleep(time.Until(start.Add(time.Second / 30)))
	}
	slices.Sort(ms)
	t.Logf("tunda dekoder: median %.1f ms, p95 %.1f ms (%s)", ms[len(ms)/2], ms[len(ms)*95/100], strings.TrimSpace(ff))
}

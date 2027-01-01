package media

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fargrip/internal/network"
)

func rekamFrame(kind uint32, body []byte, shown, took, done int64) []byte {
	b := append([]byte("FGR1"), make([]byte, rekamHeadSize-4)...)
	binary.LittleEndian.PutUint32(b[4:], uint32(len(body)))
	binary.LittleEndian.PutUint32(b[8:], kind)
	binary.LittleEndian.PutUint64(b[16:], uint64(shown))
	binary.LittleEndian.PutUint64(b[24:], uint64(took))
	binary.LittleEndian.PutUint64(b[32:], uint64(done))
	return append(b, body...)
}

func TestRekamHead(t *testing.T) {
	key := rekamFrame(3, []byte("utuh"), 10, 20, 30)
	binary.LittleEndian.PutUint32(key[12:], 4500)
	r := bytes.NewReader(append(key, rekamFrame(0, []byte("ulangan"), 40, 50, 60)...))
	for _, want := range []rekamHead{{4, true, true, 4500 * time.Microsecond, 10, 20, 30}, {7, false, false, 0, 40, 50, 60}} {
		h, err := readRekamHead(r)
		if err != nil || h != want {
			t.Fatalf("kepala: %+v (%v), harusnya %+v", h, err, want)
		}
		io.CopyN(io.Discard, r, int64(h.Size))
	}
	if _, err := readRekamHead(r); err != io.EOF {
		t.Errorf("aliran habis: %v", err)
	}
	if _, err := readRekamHead(bytes.NewReader(append([]byte("FLV"), make([]byte, 60)...))); err != errRekamHead {
		t.Errorf("bukan dari perekam: %v", err)
	}
	big := rekamFrame(1, nil, 0, 0, 0)
	binary.LittleEndian.PutUint32(big[4:], math.MaxUint32)
	if _, err := readRekamHead(bytes.NewReader(big)); err != errRekamHead {
		t.Errorf("ukuran yang tidak masuk akal diterima: %v", err)
	}
}

func TestRekamArgs(t *testing.T) {
	s := network.VideoSettings{FPS: 60, BitrateKbps: 30000}
	line := func(enc string, s network.VideoSettings) string {
		return strings.Join(rekamArgs(enc, s, `\\.\DISPLAY2`, false), " ")
	}
	for enc, want := range map[string][]string{
		// strict=unofficial: tanpa itu encoder Intel mengisi tiap gambar sampai sebesar bitrate-nya, juga di layar yang diam
		"h264_qsv":   {"-rantai hwmap=derive_device=qsv,format=qsv", "strict=unofficial", "async_depth=1", "low_power=1", "forced_idr=1"},
		"h264_nvenc": {"zerolatency=1", "delay=0", "tune=ull", "forced-idr=1"},
		"h264_amf":   {"usage=ultralowlatency", "async_depth=1", "frame_skipping=0", "forced_idr=1"},
		"libx264":    {"-rantai hwdownload,format=bgra,format=yuv420p", "tune=zerolatency", "preset=ultrafast"},
	} {
		a := line(enc, s)
		for _, w := range append(want, `-layar \\.\DISPLAY2`, "-enc "+enc, "-fps 60", "-kbps 30000", "-vbv 1000", "-kursor 0", "-ekor 20") {
			if !strings.Contains(a, w) {
				t.Errorf("%s: %q tidak ada di %s", enc, w, a)
			}
		}
		if strings.Contains(a, "-uji") {
			t.Errorf("%s: yang sungguhan dijalankan sebagai uji", enc)
		}
	}
	s.MaxWidth, s.DrawCursor = 1280, true
	for enc, want := range map[string]string{"h264_qsv": "vpp_qsv=w=1280:h=-1", "h264_nvenc": "scale_d3d11=w=1280:h=-2", "libx264": "scale=1280:-2"} {
		if a := line(enc, s); !strings.Contains(a, want) || !strings.Contains(a, "-kursor 1") {
			t.Errorf("%s diperkecil dengan kursor: %s", enc, a)
		}
	}
	// pilihannya sepasang-sepasang, dan tidak ada yang kosong: perekam membacanya begitu
	for _, enc := range []string{"h264_qsv", "h264_nvenc", "h264_amf", "libx264"} {
		a := rekamArgs(enc, network.VideoSettings{FPS: 30, BitrateKbps: 4000}, "", true)
		if len(a)%2 != 0 || a[len(a)-2] != "-uji" {
			t.Errorf("%s: %q", enc, a)
		}
	}
	// ekor penajam lewat internet sepanjang yang dulu
	long := network.VideoSettings{FPS: 60, BitrateKbps: 2000, LongTail: true, Mode: network.ModeSmooth}
	if a := line("libx264", long); !strings.Contains(a, "-ekor 120 ") || !strings.Contains(a, "preset=superfast") {
		t.Errorf("perlakuan Mulus: %s", a)
	}
}

func TestRekamTune(t *testing.T) {
	base := network.VideoSettings{FPS: 60, BitrateKbps: 30000, Mode: network.ModeSharp}
	with := func(f func(*network.VideoSettings)) network.VideoSettings { s := base; f(&s); return s }
	for _, c := range []struct {
		name, enc string
		now       network.VideoSettings
		lines     string
		ok        bool
	}{
		{"tidak berubah", "h264_qsv", base, "", true},
		{"bitrate", "h264_qsv", with(func(s *network.VideoSettings) { s.BitrateKbps = 55000 }), "b 55000 1833", true},
		{"bitrate, CPU", "libx264", with(func(s *network.VideoSettings) { s.BitrateKbps = 8000 }), "b 8000 266", true},
		{"bitrate, AMD", "h264_amf", with(func(s *network.VideoSettings) { s.BitrateKbps = 8000 }), "", false},
		{"bitrate, AMD di agen SYSTEM", "h264_amf" + AgentSuffix, with(func(s *network.VideoSettings) { s.BitrateKbps = 8000 }), "", false},
		{"bitrate, Intel di agen SYSTEM", "h264_qsv" + AgentSuffix, with(func(s *network.VideoSettings) { s.BitrateKbps = 8000 }), "b 8000 266", true},
		{"kursor (mode game)", "h264_amf", with(func(s *network.VideoSettings) { s.DrawCursor = true }), "c 1", true},
		{"cadangan", "h264_nvenc", with(func(s *network.VideoSettings) { s.Spares = 50 }), "b 30000 666", true},
		{"ekor", "libx264", with(func(s *network.VideoSettings) { s.LongTail = true }), "", true},
		{"fps", "h264_qsv", with(func(s *network.VideoSettings) { s.FPS = 144 }), "", false},
		{"resolusi", "h264_qsv", with(func(s *network.VideoSettings) { s.MaxWidth = 1280 }), "", false},
		{"monitor", "h264_qsv", with(func(s *network.VideoSettings) { s.Monitor = 1 }), "", false},
		{"Mulus, kartu grafis", "h264_nvenc", with(func(s *network.VideoSettings) { s.Mode = network.ModeSmooth; s.BitrateKbps = 4000 }), "b 4000 533", true},
		{"Mulus, CPU memakai preset lain", "libx264", with(func(s *network.VideoSettings) { s.Mode = network.ModeSmooth }), "", false},
	} {
		lines, ok := rekamTune(c.enc, base, c.now)
		if got := strings.Join(lines, "|"); ok != c.ok || got != c.lines {
			t.Errorf("%s: %q %v, harusnya %q %v", c.name, got, ok, c.lines, c.ok)
		}
	}
	if lines, ok := rekamTune("h264_qsv", with(func(s *network.VideoSettings) { s.DrawCursor = true }), base); !ok || strings.Join(lines, "|") != "c 0" {
		t.Errorf("kursor dilepas: %q %v", lines, ok)
	}
}

// Agen SYSTEM hanya meneruskan perintah yang dikenal, dengan angka yang dibatasi.
func TestRekamOrder(t *testing.T) {
	for in, want := range map[string]string{
		"k\n": "k", "b 8000 266\r\n": "b 8000 266", "b 999999999 999999999": "b 100000 20000", "b -5 0": "b 500 20", "b x y": "b 500 20", "c 1": "c 1", "c 7": "c 1", "c -1": "c 0",
		"": "", "q": "", "f 500": "", "b 1": "", "k k": "", "b 1 2 3": "", "-layar x": "", "b 1 2; k": "",
	} {
		if got := RekamOrder(in); got != want {
			t.Errorf("%q: %q, harusnya %q", in, got, want)
		}
	}
}

// Cap waktu RTP mengikuti waktu gambarnya tanpa menumpuk pembulatan: sejam kemudian selisihnya tetap di bawah satu detak.
func TestRtpGap(t *testing.T) {
	last, sum := time.Duration(0), uint32(0)
	start := 987654321 * time.Microsecond
	last = start
	at := start
	for i := 0; i < 3600*144; i++ {
		at += 6944444*time.Nanosecond + time.Duration(i%7-3)*137*time.Microsecond
		d := rtpGap(last, at)
		sum += uint32(d.Seconds() * 90000) // seperti TrackLocalStaticSample
		last = at
	}
	want := uint32(rtpTicks(at) - rtpTicks(start))
	if sum != want {
		t.Fatalf("sesudah sejam cap waktunya %d, harusnya %d (selisih %.2f ms)", sum, want, float64(int32(sum-want))/90)
	}
	if d := rtpGap(time.Hour, 40*time.Hour); uint32(d.Seconds()*90000) != uint32(int64(39*3600*90000)&math.MaxUint32) { // lama tanpa penonton: lebih dari 2^32 detak
		t.Errorf("sesudah 39 jam: %v", d)
	}
	for ticks := int64(1); ticks < 200000; ticks++ { // tiap jarak kembali menjadi detak yang sama
		if d := time.Duration(ticks*int64(time.Second)/90000 + 2); uint32(d.Seconds()*90000) != uint32(ticks) {
			t.Fatalf("%d detak menjadi %d", ticks, uint32(d.Seconds()*90000))
		}
	}
}

// PC yang sanggup tidak dinilai lambat hanya karena layarnya jarang berubah, atau karena kartu grafisnya sedang menganggur dan bekerja pelan.
// Yang tidak sempat menunggu gambar berikutnya ya.
func TestRekamPace(t *testing.T) {
	for _, c := range []struct {
		name   string
		n      int
		each   time.Duration
		lo, hi float64
	}{
		{"film 24 fps", 24, 5 * time.Millisecond, 1000, math.Inf(1)},
		{"mengetik, kartu grafisnya menganggur", 12, 30 * time.Millisecond, 1000, math.Inf(1)},
		{"tidak sempat menunggu", 30, 33 * time.Millisecond, 28, 32},
		{"terlalu sedikit untuk dinilai", workLeast - 1, 111 * time.Millisecond, 0, 0},
	} {
		var g grabCount
		g.reset()
		for i := 0; i < c.n; i++ {
			g.work(c.each)
		}
		fps := g.rate(time.Second)
		if fps < c.lo || fps > c.hi {
			t.Errorf("%s: terbaca %.0f", c.name, fps)
		}
		if again := g.rate(time.Second); again != 0 {
			t.Errorf("%s: detik berikutnya masih %.0f", c.name, again)
		}
		// yang terbaca tidak terhingga berarti sanggup, tidak pernah menurunkan FPS-nya
		var ctl paceCtl
		for i := 0; i < 60; i++ {
			ctl.observe(time.Unix(int64(i), 0), fps, 60)
		}
		if slow := ctl.limit > 0; slow != (c.hi == 32) {
			t.Errorf("%s: diturunkan %v", c.name, slow)
		}
	}
}

func TestLagMeter(t *testing.T) {
	var l lagMeter
	for i := 0; i < 200; i++ {
		l.add(2*time.Millisecond, 6*time.Millisecond)
	}
	if math.Abs(l.grab-2) > 0.01 || math.Abs(l.enc-6) > 0.01 {
		t.Errorf("rata-rata %.2f dan %.2f", l.grab, l.enc)
	}
	l.add(-time.Second, 6*time.Millisecond) // jam yang mundur
	if l.grab < 0 {
		t.Errorf("jeda negatif: %.2f", l.grab)
	}
}

// packed = s seperti yang ditanam build.sh: isi gzip dan SHA-256-nya.
func packed(s string) ([]byte, string) {
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	io.WriteString(z, s)
	z.Close()
	h := sha256.Sum256([]byte(s))
	return b.Bytes(), hex.EncodeToString(h[:])
}

func TestUnpackExe(t *testing.T) {
	dir := t.TempDir()
	gz, sum := packed("perekam satu")
	p, err := unpackExe(gz, sum, dir, "perekam-a.exe")
	if b, _ := os.ReadFile(p); err != nil || p != filepath.Join(dir, "perekam-a.exe") || string(b) != "perekam satu" {
		t.Fatalf("%s %q %v", p, b, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "ffmpeg.exe")); err == nil {
		t.Error("ditulis sebagai ffmpeg.exe")
	}
	if _, err := unpackExe(gz, strings.Repeat("0", 64), dir, "perekam-b.exe"); err == nil || !strings.Contains(err.Error(), "perekam-b.exe") {
		t.Errorf("isi yang tidak cocok: %v", err)
	}
	if _, err := unpackExe(nil, "", dir, "perekam-c.exe"); err == nil {
		t.Error("exe tanpa perekam")
	}
}

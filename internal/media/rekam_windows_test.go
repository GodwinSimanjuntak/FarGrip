package media

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"fargrip/internal/agent"
	"fargrip/internal/network"
	"fargrip/internal/winapi"
)

// Perekam tiruan: berkas tes ini sendiri, dijalankan Media dengan argumen perekam sungguhan (rekamArgs). "jalan" mengirim gambar tiap 16 ms dan
// menuruti perintahnya; "tolak" sama, tetapi berhenti begitu bitrate-nya diganti; "ganti" berhenti sesudah 1,3 detik karena ukuran layarnya
// berganti; "bisu" jalan tanpa mengirim apa pun; "rusak" langsung berhenti. Perintah dan tiap start dicatat di BD_TES_PEREKAM_LOG.
func init() {
	mode := os.Getenv("BD_TES_PEREKAM")
	if mode == "" || !slices.Contains(os.Args, "-layar") {
		return
	}
	note := func(s string) {
		if f, err := os.OpenFile(os.Getenv("BD_TES_PEREKAM_LOG"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
			fmt.Fprintln(f, s)
			f.Close()
		}
	}
	note("mulai " + strings.Join(os.Args[1:], " "))
	if mode == "rusak" {
		fmt.Fprintln(os.Stderr, "Error while opening encoder h264_qsv: Invalid argument")
		os.Exit(2)
	}
	var key atomic.Bool
	key.Store(true)
	go func() {
		in := bufio.NewScanner(os.Stdin)
		for in.Scan() {
			note(in.Text())
			if in.Text() == "k" {
				key.Store(true)
			}
			if mode == "tolak" && strings.HasPrefix(in.Text(), "b ") {
				os.Exit(rekamEncoderFailed)
			}
		}
		note("stdin ditutup")
		os.Exit(0)
	}()
	if mode == "bisu" {
		time.Sleep(time.Minute)
		os.Exit(0)
	}
	ticks := func() int64 { return int64(PreciseNow() * time.Duration(qpcTicks()) / time.Second) }
	body := append([]byte{0, 0, 0, 1, 0x41}, make([]byte, StillPicture)...)
	for start := time.Now(); mode != "ganti" || time.Since(start) < 1300*time.Millisecond; time.Sleep(16 * time.Millisecond) {
		kind := uint32(2)
		if key.Swap(false) {
			kind = 3
		}
		now := ticks()
		if _, err := os.Stdout.Write(rekamFrame(kind, body, now-ms(3), now-ms(2), now)); err != nil {
			os.Exit(0)
		}
	}
	os.Exit(rekamScreenChanged)
}

func ms(n int64) int64 { return n * qpcTicks() / 1000 }

func fakeRekam(t *testing.T, mode, ffmpeg string) (m *Media, orders func() []string, ffStarts func() int) {
	t.Helper()
	screenOn()
	oneMonitor(t, 1920, 1080)
	m, ffStarts = fakeMedia(t, ffmpeg)
	note := filepath.Join(t.TempDir(), "perintah.txt")
	t.Setenv("BD_TES_PEREKAM", mode)
	t.Setenv("BD_TES_PEREKAM_LOG", note)
	m.Rekam, m.EncoderName, m.Chosen.BitrateKbps = m.Ffmpeg, "h264_qsv", 8000
	return m, func() []string {
		b, _ := os.ReadFile(note)
		return strings.Fields(strings.ReplaceAll(strings.ReplaceAll(string(b), " ", "_"), "\r", ""))
	}, ffStarts
}

func live(m *Media) bool { m.Mu.Lock(); defer m.Mu.Unlock(); return m.Live }

func countPrefix(list []string, p string) (n int) {
	for _, s := range list {
		if strings.HasPrefix(s, p) {
			n++
		}
	}
	return n
}

// Bitrate naik dan turun, kursor untuk mode game, dan gambar utuh: semuanya lewat perintah, tanpa memulai ulang. FPS tetap butuh mulai ulang.
func TestRekamLive(t *testing.T) {
	m, orders, ffmpeg := fakeRekam(t, "jalan", "terus")
	m.AddUser()
	waitMedia(t, "gambar pertama", func() bool { return live(m) && m.Frames.Load() > 5 })
	base := network.VideoSettings{FPS: 60, BitrateKbps: 8000}
	for _, x := range []struct {
		do   func()
		want string
	}{
		{func() { base.BitrateKbps = 20000; m.Apply(base) }, "b_20000_666"},
		{func() { base.BitrateKbps = 5000; m.Apply(base) }, "b_5000_533"}, // jalurnya belum diketahui: perlakuan Mulus
		{func() { base.DrawCursor = true; m.Apply(base) }, "c_1"},
		{func() { m.RequestKeyframe(true) }, "k"},
	} {
		before, frames := len(orders()), m.Frames.Load()
		x.do()
		waitMedia(t, x.want, func() bool { l := orders(); return len(l) > before && l[len(l)-1] == x.want })
		waitMedia(t, "gambarnya terus datang", func() bool { return m.Frames.Load() > frames+3 })
	}
	if n := countPrefix(orders(), "mulai"); n != 1 {
		t.Fatalf("%d kali dimulai, harusnya sekali: %q", n, orders())
	}
	if m.KeyframeDue() && time.Since(time.Unix(0, m.lastKey.Load())) < rekamKeyEvery {
		t.Error("gambar utuh diminta terlalu sering")
	}
	base.FPS = 120
	m.Apply(base)
	waitMedia(t, "dimulai ulang untuk 120 fps", func() bool { return countPrefix(orders(), "mulai") == 2 && live(m) })
	if l := orders(); !strings.Contains(l[len(l)-1], "-fps_120") && !strings.Contains(strings.Join(l, " "), "-fps_120") {
		t.Errorf("fps-nya tidak ikut: %q", l)
	}
	if grab, enc := m.Lag(); grab < 0.5 || grab > 3 || enc < 1 || enc > 5 {
		t.Errorf("jeda terbaca %.1f dan %.1f ms, harusnya 1 dan 2", grab, enc)
	}
	if n := ffmpeg(); n != 0 {
		t.Errorf("ffmpeg ikut dijalankan %d kali", n)
	}
}

// Perekam yang tidak bisa merekam layar ini digantikan ffmpeg, dan tidak dicoba terus-menerus.
func TestRekamFallsBack(t *testing.T) {
	for _, mode := range []string{"rusak", "bisu"} {
		m, orders, ffmpeg := fakeRekam(t, mode, "terus")
		at := time.Now()
		m.AddUser()
		defer func() {
			if t.Failed() {
				off, lit := ScreenLit.Get()
				t.Logf("layar mati %v (%v yang lalu), layar aman %v", off, time.Since(lit).Round(time.Millisecond), agent.SecureNow.Load())
			}
		}()
		waitMedia(t, "ffmpeg menggantikan perekam yang "+mode, func() bool { return ffmpeg() == 1 && live(m) })
		if d := time.Since(at); d > rekamFirst+3*time.Second {
			t.Errorf("%s: baru digantikan sesudah %v", mode, d)
		}
		m.Apply(network.VideoSettings{FPS: 60, BitrateKbps: 20000})
		waitMedia(t, "bitrate baru", func() bool { return ffmpeg() == 2 && live(m) })
		if n := countPrefix(orders(), "mulai"); n != 1 {
			t.Errorf("%s: dicoba %d kali", mode, n)
		}
		m.RemoveUser()
		m.AddUser() // untuk Cleanup
	}
}

// Ukuran layar berganti di tengah sesi, mis. game yang masuk layar penuh: dimulai lagi saat itu juga, tetap lewat perekam.
func TestRekamScreenChanged(t *testing.T) {
	m, orders, ffmpeg := fakeRekam(t, "ganti", "terus")
	m.AddUser()
	waitMedia(t, "dimulai lagi", func() bool { return countPrefix(orders(), "mulai") >= 2 && live(m) })
	if ffmpeg() != 0 {
		t.Error("ffmpeg dipakai")
	}
	m.Mu.Lock()
	defer m.Mu.Unlock()
	if m.Fails != 0 {
		t.Errorf("dihitung gagal %d kali", m.Fails)
	}
}

// Encoder yang berhenti begitu bitrate-nya diganti: sesudah itu bitrate baru dipasang dengan memulai ulang.
func TestRekamRefusesLiveBitrate(t *testing.T) {
	m, orders, ffmpeg := fakeRekam(t, "tolak", "terus")
	m.AddUser()
	waitMedia(t, "gambar pertama", func() bool { return live(m) })
	m.Apply(network.VideoSettings{FPS: 60, BitrateKbps: 20000})
	waitMedia(t, "dimulai lagi", func() bool { return countPrefix(orders(), "mulai") == 2 && live(m) })
	m.Apply(network.VideoSettings{FPS: 60, BitrateKbps: 12000})
	waitMedia(t, "dimulai untuk bitrate baru", func() bool { return countPrefix(orders(), "mulai") == 3 && live(m) })
	if n := countPrefix(orders(), "b_"); n != 1 {
		t.Errorf("bitrate diganti %d kali selagi jalan: %q", n, orders())
	}
	if ffmpeg() != 0 {
		t.Error("ffmpeg dipakai")
	}
}

// Yang ditinggal penontonnya berhenti, dan perekam yang stdin-nya ditutup berhenti sendiri.
func TestRekamStops(t *testing.T) {
	m, _, _ := fakeRekam(t, "jalan", "terus")
	m.AddUser()
	waitMedia(t, "gambar pertama", func() bool { return live(m) })
	h := processOf(m)
	m.RemoveUser()
	if !ended(h, 5*time.Second) {
		t.Error("perekamnya tertinggal")
	}
	m.AddUser()
}

// Layar PC ini punya nama yang dikenal perekam, dan frekuensinya terbaca bila ada monitornya.
// Perekam yang baru dipasang layanannya di samping exe ini langsung dipakai, tanpa membuka ulang aplikasinya.
func TestRekamSettles(t *testing.T) {
	gz, sum := rekamEmbedded, rekamEmbeddedSHA
	t.Cleanup(func() { rekamEmbedded, rekamEmbeddedSHA = gz, sum })
	rekamEmbedded, rekamEmbeddedSHA = packed("perekam di Program Files")
	if p := settledRekam("lama"); p != "lama" {
		t.Errorf("belum dipasang: %s", p)
	}
	p, err := PlaceRekam(winapi.ExeDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(p); os.Remove(p + ".sha256") })
	if got := settledRekam("lama"); got != p {
		t.Errorf("sudah dipasang: %s, bukan %s", got, p)
	}
	t.Setenv("BD_PEREKAM", "0")
	if got := settledRekam("lama"); got != "lama" {
		t.Errorf("BD_PEREKAM dilangkahi: %s", got)
	}
}

func TestScreenName(t *testing.T) {
	l := winapi.ListMonitors()
	if len(l) == 0 {
		t.Skip("tanpa monitor")
	}
	if n := screenName(0); !strings.HasPrefix(n, `\\.\DISPLAY`) {
		t.Errorf("nama layar: %q", n)
	}
	if screenName(99) != screenName(0) {
		t.Error("layar yang tidak ada harus menjadi yang utama")
	}
	t.Logf("%+v", l)
}

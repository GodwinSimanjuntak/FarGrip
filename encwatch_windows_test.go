package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
	"golang.org/x/sys/windows"
)

// ffmpeg tiruan: berkas tes ini sendiri, dijalankan Media dengan argumen ffmpeg sungguhan. "diam" jalan tanpa mengirim apa pun;
// "sekali" mengirim satu gambar lalu diam; "lambat" sama, tetapi baru sesudah 3 detik; "gdi" sama, tetapi langsung berhenti bila
// diminta memakai ddagrab. "terus" mengirim gambar layar yang bergerak tanpa henti, mulai 0,4 detik sesudah dimulai seperti yang sungguhan;
// angka terakhir tiap gambarnya = start keberapa. "tenang" sama, tetapi layarnya diam, dan "nanti" baru mulai sesudah 2 detik, seperti
// perekam yang gambar pertamanya terlambat. "rencana:a,b,…" = start pertama a, kedua b, dan yang terakhir untuk seterusnya; "satu" = "terus",
// tetapi gagal selagi ada yang lain jalan, seperti kartu grafis yang hanya sanggup satu encoder. Tiap start dicatat satu baris di
// BD_TES_FFMPEG_LOG.
func init() {
	mode := os.Getenv("BD_TES_FFMPEG")
	if mode == "" {
		return
	}
	order := 1
	if b, err := os.ReadFile(os.Getenv("BD_TES_FFMPEG_LOG")); err == nil {
		order += strings.Count(string(b), "\n")
	}
	if plan, ok := strings.CutPrefix(mode, "rencana:"); ok {
		steps := strings.Split(plan, ",")
		mode = steps[min(order, len(steps))-1]
	}
	if f, err := os.OpenFile(os.Getenv("BD_TES_FFMPEG_LOG"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		fmt.Fprintln(f, mode)
		f.Close()
	}
	if mode == "gdi" && strings.Contains(strings.Join(os.Args, " "), "ddagrab") {
		os.Exit(1)
	}
	if p := os.Getenv("BD_TES_FFMPEG_RESET"); p != "" && fileExists(p) {
		fmt.Fprintln(os.Stderr, "[vost#0:0/h264_nvenc @ 0] "+openFailed+" - maybe incorrect parameters such as bit_rate, rate, width or height.")
		os.Exit(1)
	}
	if args := strings.Join(os.Args, " "); mode == "tolak" && (strings.Contains(args, "-b:v 500000k") || strings.Contains(args, "-b:v 300000k")) {
		fmt.Fprintln(os.Stderr, "[enc:h264_nvenc @ 0] Error while opening encoder - maybe incorrect parameters such as bit_rate, rate, width or height.")
		os.Exit(1)
	}
	if mode == "satu" {
		own, err := windows.UTF16PtrFromString(os.Getenv("BD_TES_FFMPEG_LOG") + ".satu")
		if err != nil {
			os.Exit(1)
		}
		for i := 0; ; i++ { // yang baru saja dihentikan bisa masih memegangnya sebentar
			if _, err := windows.CreateFile(own, windows.GENERIC_WRITE, 0, nil, windows.OPEN_ALWAYS, 0, 0); err == nil {
				break
			}
			if i == 15 {
				fmt.Fprintln(os.Stderr, "[h264_nvenc @ 0] OpenEncodeSessionEx failed: out of memory (10)")
				os.Exit(1)
			}
			time.Sleep(20 * time.Millisecond)
		}
		mode = "terus"
	}
	if mode == "terus" || mode == "tenang" || mode == "nanti" {
		wait, size := 400*time.Millisecond, stillPicture+1
		if mode == "nanti" {
			wait = 2 * time.Second
		} else if mode == "tenang" {
			size = 100
		}
		time.Sleep(wait)
		os.Stdout.Write(pictures(true, 0, size, byte(order)))
		for ms := 16; ; ms += 16 {
			time.Sleep(16 * time.Millisecond)
			if _, err := os.Stdout.Write(pictures(false, ms, size, byte(order))); err != nil {
				os.Exit(0)
			}
		}
	}
	if mode == "lambat" {
		time.Sleep(3 * time.Second)
	}
	if mode != "diam" {
		os.Stdout.Write(onePicture())
	}
	time.Sleep(time.Minute)
	os.Exit(0)
}

// onePicture = aliran FLV dengan satu keyframe.
func onePicture() []byte {
	tag := func(body ...byte) []byte {
		return append(append([]byte{9, 0, 0, byte(len(body)), 0, 0, 0, 0, 0, 0, 0}, body...), 0, 0, 0, 0)
	}
	b := []byte("FLV\x01\x01\x00\x00\x00\x09\x00\x00\x00\x00")
	b = append(b, tag(0x17, 0, 0, 0, 0, 1, 100, 0, 31, 0xff, 0xe1, 0, 2, 0x67, 1, 1, 0, 2, 0x68, 1)...)
	return append(b, tag(0x17, 1, 0, 0, 0, 0, 0, 0, 2, 0x65, 1)...)
}

// pictures = satu gambar FLV sebesar size pada ms, dengan kepala alirannya bila key; isinya berakhir dengan mark.
func pictures(key bool, ms, size int, mark byte) []byte {
	tag := func(body ...byte) []byte {
		return append(append([]byte{9, 0, byte(len(body) >> 8), byte(len(body)), byte(ms >> 16), byte(ms >> 8), byte(ms), 0, 0, 0, 0}, body...), 0, 0, 0, 0)
	}
	nal := append(append([]byte{0, 0, byte(size >> 8), byte(size), 0x41}, bytes.Repeat([]byte{1}, size-2)...), mark)
	if !key {
		return tag(append([]byte{0x27, 1, 0, 0, 0}, nal...)...)
	}
	nal[4] = 0x65
	b := append(onePicture()[:13], tag(0x17, 0, 0, 0, 0, 1, 100, 0, 31, 0xff, 0xe1, 0, 2, 0x67, 1, 1, 0, 2, 0x68, 1)...)
	return append(b, tag(append([]byte{0x17, 1, 0, 0, 0}, nal...)...)...)
}

func fakeMedia(t *testing.T, mode string) (m *Media, starts func() int) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	note := filepath.Join(t.TempDir(), "start.txt")
	t.Setenv("BD_TES_FFMPEG", mode)
	t.Setenv("BD_TES_FFMPEG_LOG", note)
	track, err := webrtc.NewTrackLocalStaticSample(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264, ClockRate: 90000}, "video", "uji")
	if err != nil {
		t.Fatal(err)
	}
	m = &Media{ffmpeg: exe, encoder: "libx264", Video: track, settings: startVideo()}
	t.Cleanup(m.RemoveUser)
	return m, func() int { b, _ := os.ReadFile(note); return strings.Count(string(b), "\n") }
}

// screenOn: runner tanpa monitor bisa mengabarkan layarnya mati. Kabar pertama dari Windows ditunggu dulu, lalu ditimpa.
func screenOn() {
	watchScreenLit()
	time.Sleep(200 * time.Millisecond)
	screenLit.set(1, time.Now())
}

// oneMonitor: satu monitor sebesar ini, berapa pun monitor mesin tesnya.
func oneMonitor(t *testing.T, w, h int32) { // -1: tidak pernah diganti dengan yang sungguhan
	monListMu.Lock()
	defer monListMu.Unlock()
	was, gen := monListVal, monListGen
	monListVal, monListGen = []Monitor{{W: w, H: h, Primary: true}}, -1
	t.Cleanup(func() { monListMu.Lock(); monListVal, monListGen = was, gen; monListMu.Unlock() })
}

func waitMedia(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(30 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("%s: tidak terjadi dalam 30 detik", what)
		}
	}
}

// ffmpeg yang jalan tanpa gambar dihentikan, dihitung gagal, dimulai lagi, dan sesudah stallAfter kali pengontrol dikabari. Permintaan
// keyframe dari browser, yang datang terus selama tidak ada gambar, tidak mengulang waktunya (BUG-21).
func TestMediaStuckEncoder(t *testing.T) {
	was := firstPictureWait
	defer func() { firstPictureWait = was }()
	firstPictureWait = time.Second
	screenOn()
	m, starts := fakeMedia(t, "diam")
	m.AddUser()
	old := m.gen.Load()
	m.mu.Lock()
	m.startedAt = m.startedAt.Add(-3 * time.Second) // RequestKeyframe tidak lagi menahan diri karena encodernya baru
	m.mu.Unlock()
	m.RequestKeyframe(false)
	if m.gen.Load() != old {
		t.Fatal("permintaan keyframe memulai ulang encoder yang belum mengirim gambar")
	}
	fails := func() int { m.mu.Lock(); defer m.mu.Unlock(); return m.fails }
	waitMedia(t, "gagal pertama", func() bool { return fails() == 1 })
	if s, ok := m.SrcMsg("a", 0)["stall"]; ok {
		t.Errorf("pengontrol sudah dikabari sesudah sekali gagal: %v", s)
	}
	waitMedia(t, "dimulai lagi", func() bool { return starts() >= 2 })
	waitMedia(t, "gagal terus", func() bool { return fails() >= stallAfter })
	m.mu.Lock()
	m.blind = m.blind.Add(-firstPictureMax) // batasnya dipendekkan di tes ini
	m.mu.Unlock()
	if s := m.SrcMsg("a", 0)["stall"]; s != "capture" {
		t.Errorf("sesudah %d kali gagal: stall %v", stallAfter, s)
	}
	gen, n := m.gen.Load(), fails()
	m.checkFirst(old, 0) // pengawas encoder yang sudah lama diganti
	if m.gen.Load() != gen || fails() != n {
		t.Error("pengawas encoder lama menghentikan yang baru")
	}
	m.RemoveUser()
	if s, ok := m.SrcMsg("a", 0)["stall"]; ok {
		t.Errorf("tanpa penonton masih ada kabar macet: %v", s)
	}
	m.users = 1 // untuk Cleanup
}

// PC yang butuh lebih lama dari batas pertama untuk gambar pertamanya tetap mendapatkannya: batasnya makin longgar.
func TestMediaSlowEncoder(t *testing.T) {
	was := firstPictureWait
	defer func() { firstPictureWait = was }()
	firstPictureWait = 2 * time.Second
	screenOn()
	m, starts := fakeMedia(t, "lambat")
	m.AddUser()
	waitMedia(t, "gambar pertama di PC yang lambat", func() bool { return m.frames.Load() > 0 })
	if n := starts(); n < 2 {
		t.Errorf("%d kali dimulai: batas pertamanya tidak berlaku, tes ini tidak menguji apa pun", n)
	}
}

// Encoder yang menolak 500 dan 300 Mbps: gambarnya langsung jalan dengan 200, pengontrol dikabari, dan yang ditolak tidak dicoba lagi
// sampai bitrate-nya dipilih lagi.
func TestMediaRefusedBitrate(t *testing.T) {
	screenOn()
	m, starts := fakeMedia(t, "tolak")
	m.settings.BitrateKbps = 500000
	m.SetPath("a", viaLAN, 500000)
	m.AddUser()
	waitMedia(t, "gambar sesudah bitrate-nya ditolak", func() bool { return m.frames.Load() > 0 })
	if n := starts(); n != 3 {
		t.Errorf("%d kali dimulai, harusnya 3", n)
	}
	if msg := m.SrcMsg("a", 60); msg["enc"] != 200000 || msg["encwhy"] != "gpu" || msg["stall"] != nil {
		t.Errorf("kabar untuk pengontrol: %v", msg)
	}
	m.Apply(VideoSettings{FPS: 90, BitrateKbps: 500000})
	n := m.frames.Load()
	waitMedia(t, "gambar sesudah FPS diganti", func() bool { return m.frames.Load() > n })
	if k := starts(); k != 4 {
		t.Errorf("tingkat yang sudah ditolak dicoba lagi: %d kali dimulai, harusnya 4", k)
	}
	n = m.frames.Load()
	m.Apply(VideoSettings{FPS: 90, BitrateKbps: 300000}) // dipilih lagi: 300 dicoba sekali, ditolak, lalu 200
	waitMedia(t, "gambar sesudah bitrate dipilih lagi", func() bool { return m.frames.Load() > n })
	if k := starts(); k != 6 {
		t.Errorf("bitrate yang dipilih lagi: %d kali dimulai, harusnya 6", k)
	}
	m.Apply(VideoSettings{FPS: 60, BitrateKbps: 100000})
	if msg := m.SrcMsg("a", 60); msg["enc"] != nil || m.effLocked().BitrateKbps != 100000 {
		t.Errorf("100 Mbps: %v, %+v", msg, m.effLocked())
	}
}

// Driver kartu grafis yang dimulai ulang: encodernya sebentar tidak bisa dibuka di bitrate berapa pun. Sesudahnya bitrate yang dipilih
// kembali, tanpa kabar bahwa encodernya menolak.
func TestMediaDriverReset(t *testing.T) {
	screenOn()
	m, starts := fakeMedia(t, "sekali")
	flag := filepath.Join(t.TempDir(), "reset")
	t.Setenv("BD_TES_FFMPEG_RESET", flag)
	m.encoder, m.settings.BitrateKbps = "h264_nvenc", 300000
	m.SetPath("a", viaLAN, 300000)
	m.AddUser()
	waitMedia(t, "gambar", func() bool { return m.frames.Load() > 0 })
	if err := os.WriteFile(flag, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.cmd.Process.Kill() // tangkapannya mati bersama drivernya
	m.mu.Unlock()
	waitMedia(t, "gagal di setiap tingkat", func() bool { return starts() >= 5 })
	os.Remove(flag)
	n := m.frames.Load()
	waitMedia(t, "gambar kembali", func() bool { return m.frames.Load() > n })
	m.mu.Lock()
	run, refused := m.run.BitrateKbps, m.refused
	m.mu.Unlock()
	if msg := m.SrcMsg("a", 60); run != 300000 || refused != 0 || msg["encwhy"] != nil {
		t.Errorf("sesudah driver kembali: %d kbps, ditolak %d, %v", run, refused, msg)
	}
}

// Agen yang menerima sambungan tetapi tidak mengirim gambar juga diawasi, dengan batasnya sendiri.
func TestMediaStuckAgent(t *testing.T) {
	was, open := agentPictureWait, openAgentVideo
	defer func() { agentPictureWait, openAgentVideo = was, open }()
	agentPictureWait = 300 * time.Millisecond
	screenOn()
	asked, absent := make(chan int, 20), 2 // agen yang belum ada, mis. sedang dimulai ulang layanan, bukan tanda PC yang lambat
	openAgentVideo = func(_ VideoSettings, _ string, fails int) (io.ReadCloser, error) {
		if absent > 0 {
			absent--
			return nil, errors.New("pipa agen belum ada")
		}
		asked <- fails
		r, _ := io.Pipe()
		return r, nil
	}
	m, err := NewAgentMedia()
	if err != nil {
		t.Fatal(err)
	}
	m.AddUser()
	defer m.RemoveUser()
	for want := 0; want < 2; want++ {
		select {
		case got := <-asked:
			if got != want {
				t.Errorf("percobaan ke-%d: agen diberi tahu gagal %d kali", want+1, got)
			}
		case <-time.After(20 * time.Second):
			t.Fatalf("agen yang macet tidak disambung lagi (percobaan ke-%d)", want+1)
		}
	}
}

// Dari ffmpeg agen sampai ke pengontrol: DXGI ditolak, cara cadangannya jalan, gambarnya utuh, dan fps yang dilaporkan ikut.
func TestAgentStreamToMedia(t *testing.T) {
	if inputDeskName() == "" {
		t.Skip("desktop input tidak terbaca di mesin ini")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ff := filepath.Join(filepath.Dir(exe), "ffmpeg.exe")
	if fileExists(ff) {
		t.Skip("sudah ada ffmpeg.exe di samping berkas tes")
	}
	b, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ff, b, 0o700); err != nil {
		t.Fatal(err)
	}
	defer func() { // prosesnya baru saja dihentikan: Windows bisa masih menahannya sebentar
		for i := 0; os.Remove(ff) != nil && i < 50; i++ {
			time.Sleep(100 * time.Millisecond)
		}
	}()
	defer agentOK.Delete(inputDeskName())
	m, _ := fakeMedia(t, "gdi")
	m.secureOn, m.agentOnly, m.src.agent, m.users = true, true, true, 1
	for _, head := range []bool{true, false} {
		m.src.gdi = false
		out := &onceWriter{}
		agentVideo(out, agentHello{FPS: 60, Bitrate: 4000, Head: head, Fails: 2})
		if out.b == nil {
			t.Fatal("agen tidak mengirim apa pun")
		}
		n := m.frames.Load()
		m.readAgent(m.gen.Load(), bytes.NewReader(out.b))
		want := 60
		if head {
			want = 30
		}
		if msg := m.SrcMsg("a", 30); m.frames.Load() != n+1 || msg["want"] != want {
			t.Errorf("minta baris cara tangkap %v: %d gambar, %v, harusnya %d fps", head, m.frames.Load()-n, msg, want)
		}
	}
}

// onceWriter menyimpan kiriman pertama, lalu menolak: agentVideo selesai.
type onceWriter struct{ b []byte }

func (w *onceWriter) Write(p []byte) (int, error) {
	w.b = append(w.b, p...)
	return 0, io.ErrClosedPipe
}

// Hanya perlakuannya yang berganti, dengan bitrate pilihan sendiri: encoder tetap dimulai ulang, tepat sekali (BUG-67).
func TestMediaTreatmentRestarts(t *testing.T) {
	m := &Media{encoder: "h264_nvenc", ffmpeg: filepath.Join(t.TempDir(), "tidak-ada.exe"), settings: VideoSettings{BitrateKbps: 8000, FPS: 60}}
	defer func() { m.mu.Lock(); m.users = 0; m.stopLocked(); m.mu.Unlock() }()
	m.SetPath("a", viaLAN, 8000)
	m.SetPath("b", viaLAN, 8000)
	m.users, m.run, m.fails = 2, m.effLocked(), 9
	for _, x := range []struct {
		name string
		do   func()
		want int64
	}{
		{"b dari LAN ke internet", func() { m.ChangePath("b", viaDirect, 8000) }, 1},
		{"b masih lewat internet", func() { m.ChangePath("b", viaDirect, 8000) }, 0},
		{"b keluar", func() { m.users = 1; m.EndSession("b") }, 1},
		{"a tetap", func() { m.ChangePath("a", viaLAN, 8000) }, 0},
	} {
		gen := m.gen.Load()
		if x.do(); m.gen.Load()-gen != x.want {
			t.Errorf("%s: %d kali mulai ulang, harusnya %d", x.name, m.gen.Load()-gen, x.want)
		}
	}
}

// Layar kunci atau UAC tanpa layanan: encoder memang gagal terus, dan pengontrol sudah dikabari sebabnya. Begitu layarnya pergi
// kegagalan itu dilupakan.
func TestMediaHiddenIsNotStuck(t *testing.T) {
	defer secureNow.Store(secureNow.Load())
	screenOn()
	secureNow.Store(true)
	m := &Media{encoder: "libx264", ffmpeg: filepath.Join(t.TempDir(), "tidak-ada.exe"), settings: startVideo(), users: 1, fails: 9, blind: time.Now().Add(-time.Minute)}
	defer func() { m.mu.Lock(); m.users = 0; m.stopLocked(); m.mu.Unlock() }()
	if s, ok := m.SrcMsg("a", 0)["stall"]; ok {
		t.Errorf("layar kunci tanpa layanan disebut %v", s)
	}
	secureNow.Store(false)
	if s := m.SrcMsg("a", 0)["stall"]; s != "capture" {
		t.Errorf("di desktop biasa: %v", s)
	}
	m.Unlocked()
	if s, ok := m.SrcMsg("a", 0)["stall"]; ok {
		t.Errorf("sesudah layar kunci pergi masih disebut %v", s)
	}
}

// Layar yang mati menurut Windows bukan encoder yang macet, dan gambar yang diam sesudah yang pertama juga bukan.
func TestMediaStillPictureIsNotStuck(t *testing.T) {
	was := firstPictureWait
	defer func() { firstPictureWait = was }()
	firstPictureWait = 300 * time.Millisecond
	t.Run("gambar diam", func(t *testing.T) {
		m, starts := fakeMedia(t, "sekali")
		firstPictureWait = 20 * time.Second // proses tiruannya boleh lambat dimulai
		m.AddUser()
		waitMedia(t, "gambar pertama", func() bool { return m.frames.Load() == 1 })
		gen := m.gen.Load()
		m.checkFirst(gen, 0)
		if m.gen.Load() != gen || starts() != 1 {
			t.Error("encoder yang sudah mengirim gambar dihentikan")
		}
		firstPictureWait = 300 * time.Millisecond
	})
	t.Run("layar mati", func(t *testing.T) {
		screenOn()
		screenLit.set(0, time.Now())
		defer screenLit.set(1, time.Now())
		m, _ := fakeMedia(t, "diam")
		m.AddUser()
		gen := m.gen.Load()
		time.Sleep(time.Second)
		m.mu.Lock()
		fails := m.fails
		m.blind = m.blind.Add(-firstPictureMax)
		m.mu.Unlock()
		if m.gen.Load() != gen || fails != 0 {
			t.Errorf("layar mati dianggap macet: gagal %d", fails)
		}
		if s := m.SrcMsg("a", 0)["stall"]; s != "dark" {
			t.Errorf("layar mati: stall %v", s)
		}
	})
}

// Satu pilihan di menu memulai ulang encoder paling banyak sekali, termasuk yang menyusul dari pengatur bitrate sesinya
// (rateCtl, atau flowCtl di mode Otomatis lewat internet), dan tidak sama sekali bila yang dipakai encoder tetap sama (BUG-59).
func TestMediaPickRestartsOnce(t *testing.T) {
	oneMonitor(t, 3840, 2160)
	auto := startVideo()
	fps := func(s VideoSettings, n int) VideoSettings { s.FPS = n; return s }
	kbps := func(s VideoSettings, n int) VideoSettings { s.BitrateKbps = n; return s }
	mode := func(s VideoSettings, n string) VideoSettings { s.Mode = n; return s }
	sw, sh := screenSize(0)
	for _, x := range []struct {
		name     string
		path     *pathState
		deaf     bool // pengontrolnya tidak melaporkan nasib paketnya
		was, now VideoSettings
		cur      int // batas yang sedang berjalan; 0 = awalnya
		restarts int64
		kbps     int
	}{
		{"LAN, bitrate", viaLAN, false, auto, kbps(auto, 50000), 0, 1, 50000},
		{"LAN, FPS", viaLAN, false, auto, fps(auto, 120), 0, 1, autoLANKbps},
		{"LAN, mode Mulus", viaLAN, false, auto, mode(auto, modeSmooth), 0, 1, smoothStartKbps},
		{"LAN, Otomatis ke Tajam", viaLAN, false, auto, mode(auto, modeSharp), 0, 0, autoLANKbps},
		{"LAN, Otomatis yang sudah naik ke Tajam", viaLAN, false, auto, mode(auto, modeSharp), 195000, 0, 195000},
		{"LAN, Otomatis yang sudah naik ke gambar kecil", viaLAN, false, auto, VideoSettings{FPS: 30, MaxWidth: 1280}, 195000, 1, autoLANKbps},
		{"internet, bitrate lebih tinggi", viaDirect, false, auto, kbps(auto, 20000), 6000, 0, 6000},
		{"internet, bitrate lebih rendah", viaDirect, false, auto, kbps(auto, 3000), 6000, 1, 3000},
		{"internet, FPS", viaDirect, false, auto, fps(auto, 120), 6000, 1, 6000},
		{"internet, FPS turun dan batas atasnya ikut", viaDirect, false, fps(auto, 120), auto, 1000000, 1, min(pictureKbps(sw, sh, 0, 60), netTopKbps)},
		{"internet, FPS dan bitrate sekaligus", viaDirect, false, auto, kbps(fps(auto, 90), 2000), 6000, 1, 2000},
		{"internet, mode Tajam", viaDirect, false, auto, mode(auto, modeSharp), 6000, 1, autoNetKbps},
		{"internet, mode Mulus", viaDirect, false, auto, mode(auto, modeSmooth), 6000, 1, smoothKbps},
		{"internet, Tajam ke Otomatis", viaDirect, false, mode(auto, modeSharp), auto, 0, 1, flowStart},
		{"internet, 30 fps ke Mulus", viaDirect, false, fps(auto, 30), mode(fps(auto, 30), modeSmooth), 3100, 0, 3100},
		{"relay, FPS", viaRelay, false, auto, fps(auto, 120), 3000, 1, 3000},
		{"relay, bitrate lebih tinggi", viaRelay, false, auto, kbps(auto, 20000), 3000, 0, 3000},
		{"tanpa laporan, bitrate lebih tinggi", viaDirect, true, auto, kbps(auto, 20000), 3100, 0, 3100},
		{"tanpa laporan, bitrate lebih rendah", viaDirect, true, auto, kbps(auto, 1000), 3100, 1, 1000},
	} {
		m := &Media{encoder: "h264_nvenc", ffmpeg: filepath.Join(t.TempDir(), "tidak-ada.exe"), settings: x.was}
		s := &Session{h: &Host{}, media: m, sid: "a"}
		s.path.cls, s.path.onLink, s.path.judge = x.path.cls, x.path.onLink, x.path.judge
		now, v := time.Now(), &streamCtl{wire: newWire()}
		ctl := s.newCtl(now)
		flow := pickFlow(nil, v, x.was, s.sessPath(x.was, !x.deaf), 0)
		if flow != nil {
			if x.cur > 0 {
				flow.limit = x.cur
			}
			ctl.cur = flow.limit
		} else if x.cur > 0 {
			ctl.cur = x.cur
		}
		m.SetPath("a", &s.path, ctl.cur)
		if x.deaf {
			m.NoReports("a")
		}
		m.users, m.run, m.fails = 1, m.effLocked(), 9 // percobaan berikutnya 10 detik lagi, sesudah tes ini
		gen := m.gen.Load()
		m.Apply(x.now)
		ctl, flow = s.repick(ctl, flow, v, x.was, x.now, !x.deaf, now) // rateLoop, sampai sedetik kemudian
		if m.NetCap("a") != ctl.cur || flow != nil && flow.limit != ctl.cur {
			t.Errorf("%s: Media memakai %d kbps, pengatur sesinya %d", x.name, m.NetCap("a"), ctl.cur)
		}
		m.SetNetCap("a", ctl.cur, 0)
		if got := m.gen.Load() - gen; got != x.restarts {
			t.Errorf("%s: %d kali mulai ulang, harusnya %d (%+v)", x.name, got, x.restarts, m.effLocked())
		}
		if k := m.effLocked().BitrateKbps; k != x.kbps {
			t.Errorf("%s: %d kbps, harusnya %d", x.name, k, x.kbps)
		}
		m.RemoveUser()
	}
}

// Penonton yang baru masuk meminta gambar utuh terus-menerus selama gambar pertamanya disiapkan. Itu tidak menghabiskan jatahnya
// selagi ada penonton lain, dan penyambungannya sendiri selalu memulai encoder, juga di tengah jeda sesudah gagal.
func TestNewViewerGetsPicture(t *testing.T) {
	m := &Media{encoder: "libx264", ffmpeg: filepath.Join(t.TempDir(), "tidak-ada.exe"), settings: startVideo(), users: 2, fails: 9}
	t.Cleanup(func() { m.mu.Lock(); m.users = 0; m.stopLocked(); m.mu.Unlock() })
	s := &Session{h: &Host{}, media: m, sid: "a"}
	gen := m.gen.Load()
	if m.RequestKeyframe(true); m.gen.Load() == gen {
		t.Fatal("penonton baru tidak memulai encoder")
	}
	gen = m.gen.Load()
	for i := 0; i < 20; i++ {
		s.askKeyframe()
	}
	if m.gen.Load() != gen {
		t.Error("permintaan sebelum gambar pertama memulai ulang encoder")
	}
	m.mu.Lock()
	m.live, m.startedAt = true, time.Now()
	m.mu.Unlock()
	for i := 0; i < 20; i++ { // gambarnya baru saja jalan: belum waktunya, dan jatahnya juga tidak berkurang
		s.askKeyframe()
	}
	if m.gen.Load() != gen {
		t.Error("permintaan segera sesudah gambar pertama memulai ulang encoder")
	}
	for i := 1; i <= keyBurst+1; i++ {
		m.mu.Lock()
		m.live, m.startedAt = true, time.Now().Add(-time.Minute)
		m.mu.Unlock()
		gen = m.gen.Load()
		if s.askKeyframe(); (m.gen.Load() != gen) != (i <= keyBurst) {
			t.Errorf("permintaan ke-%d sesudah gambarnya jalan: dilayani %v", i, m.gen.Load() != gen)
		}
	}
}

// Layar kunci pergi tanpa agen: yang sedang menunggu jeda sesudah gagal langsung dicoba lagi; yang sedang jalan tidak disentuh.
func TestMediaUnlocked(t *testing.T) {
	m, starts := fakeMedia(t, "sekali")
	m.mu.Lock()
	m.users, m.fails = 1, 9
	m.stopLocked()
	m.againLocked(retryWait(9))
	m.mu.Unlock()
	m.Unlocked()
	waitMedia(t, "gambar sesudah layar kunci pergi", func() bool { return m.frames.Load() == 1 })
	gen := m.gen.Load()
	if m.Unlocked(); m.gen.Load() != gen || starts() != 1 {
		t.Error("encoder yang sedang jalan dimulai ulang")
	}
}

// Host SYSTEM mulai dengan pilihan yang sama dengan aplikasi (BUG-56), dan fps yang dibatasi agennya dilaporkan beserta
// alasannya (BUG-66).
func TestAgentMediaFPS(t *testing.T) {
	m, err := NewAgentMedia()
	if err != nil {
		t.Fatal(err)
	}
	m.SetPath("a", viaLAN, autoLANKbps)
	if e := m.effLocked(); e.FPS != 60 || e.BitrateKbps != autoLANKbps {
		t.Errorf("host SYSTEM lewat LAN mulai dengan %d fps, %d kbps", e.FPS, e.BitrateKbps)
	}
	defer secureNow.Store(secureNow.Load())
	for _, x := range []struct {
		name       string
		only       bool
		src        videoSource
		secure     bool
		pick, want int
		path       *pathState
		why        string
	}{
		{"aplikasi, desktop biasa", false, videoSource{}, false, 120, 120, viaLAN, ""},
		{"aplikasi, layar kunci", false, videoSource{agent: true}, true, 120, 60, viaLAN, "secure"},
		{"aplikasi, layar kunci, 60 fps", false, videoSource{agent: true}, true, 60, 60, viaLAN, ""},
		{"aplikasi, layar kunci, cara cadangan", false, videoSource{agent: true, gdi: true}, true, 60, 30, viaLAN, "secure"},
		{"layar kunci lewat relay", false, videoSource{agent: true}, true, 60, 60, viaRelay, ""},
		{"host SYSTEM di layar login", true, videoSource{agent: true}, true, 144, 60, viaLAN, "secure"},
		{"host SYSTEM di desktop", true, videoSource{agent: true}, false, 144, 60, viaLAN, "agent"},
	} {
		secureNow.Store(x.secure)
		m := &Media{settings: VideoSettings{FPS: x.pick}, agentOnly: x.only, secureOn: x.src.agent, src: x.src}
		m.SetPath("a", x.path, autoLANKbps)
		msg := m.SrcMsg("a", 25)
		if why, _ := msg["why"].(string); msg["want"] != x.want || why != x.why {
			t.Errorf("%s: %v, harusnya %d fps, alasan %q", x.name, msg, x.want, x.why)
		}
	}
}

// shown mencatat gambar yang sampai ke pengontrol: dari start keberapa, dan kapan.
type shown struct {
	webrtc.TrackLocalContext
	mu   sync.Mutex
	from []byte
	at   []time.Time
}

func (s *shown) CodecParameters() []webrtc.RTPCodecParameters { return tsCtx{}.CodecParameters() }
func (s *shown) SSRC() webrtc.SSRC                            { return 1 }
func (s *shown) SSRCRetransmission() webrtc.SSRC              { return 0 }
func (s *shown) SSRCForwardErrorCorrection() webrtc.SSRC      { return 0 }
func (s *shown) ID() string                                   { return "pengontrol" }
func (s *shown) WriteStream() webrtc.TrackLocalWriter         { return s }
func (s *shown) Write(b []byte) (int, error)                  { return len(b), nil }
func (s *shown) WriteRTP(h *rtp.Header, b []byte) (int, error) {
	if h.Marker && len(b) > 0 {
		s.mu.Lock()
		s.from, s.at = append(s.from, b[len(b)-1]), append(s.at, time.Now())
		s.mu.Unlock()
	}
	return len(b), nil
}

// last = start keberapa gambar terakhirnya, dan berapa gambar semuanya.
func (s *shown) last() (from byte, n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if n = len(s.from); n > 0 {
		from = s.from[n-1]
	}
	return
}

// gap = jarak terpanjang antara dua gambar mulai gambar ke-n; mixed = ada gambar encoder lama sesudah yang baru.
func (s *shown) gap(n int) (longest time.Duration, mixed bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := max(n, 1); i < len(s.at); i++ {
		longest, mixed = max(longest, s.at[i].Sub(s.at[i-1])), mixed || s.from[i] < s.from[i-1]
	}
	return
}

func swapMedia(t *testing.T, mode string) (*Media, *shown, func() int) {
	t.Helper()
	screenOn()
	oneMonitor(t, 1920, 1080)
	m, starts := fakeMedia(t, mode)
	m.encoder, m.settings.BitrateKbps = "h264_nvenc", 8000
	v := &shown{}
	if _, err := m.Video.Bind(v); err != nil {
		t.Fatal(err)
	}
	m.AddUser()
	waitMedia(t, "gambar pertama", func() bool { _, n := v.last(); return n > 5 })
	return m, v, starts
}

func (m *Media) process() (h windows.Handle) {
	m.mu.Lock()
	defer m.mu.Unlock()
	h, _ = windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(m.cmd.Process.Pid))
	return h
}

func ended(h windows.Handle, wait time.Duration) bool {
	ev, _ := windows.WaitForSingleObject(h, uint32(wait.Milliseconds()))
	return ev == windows.WAIT_OBJECT_0
}

// Bitrate yang naik, FPS yang diganti, dan keyframe yang diminta: gambar encoder yang lama terus datang sampai penggantinya siap, jadi
// tidak ada jeda. Dulu gambarnya berhenti selama ffmpeg dimulai. Yang turun tetap berhenti dulu: jalurnya biasanya sedang penuh.
func TestMediaSwapsWithoutPause(t *testing.T) {
	m, v, starts := swapMedia(t, "terus")
	for i, x := range []struct {
		name string
		do   func()
		held bool
	}{
		{"bitrate naik", func() { m.Apply(VideoSettings{FPS: 60, BitrateKbps: 20000}) }, true},
		{"FPS diganti", func() { m.Apply(VideoSettings{FPS: 90, BitrateKbps: 20000}) }, true},
		{"keyframe untuk penonton baru", func() { m.RequestKeyframe(true) }, true},
		{"bitrate turun", func() { m.Apply(VideoSettings{FPS: 90, BitrateKbps: 5000}) }, false},
		{"naik lagi", func() { m.Apply(VideoSettings{FPS: 90, BitrateKbps: 9000}) }, true},
	} {
		old := m.process()
		_, n := v.last()
		x.do()
		waitMedia(t, x.name, func() bool { from, _ := v.last(); return int(from) == i+2 })
		time.Sleep(100 * time.Millisecond)
		longest, mixed := v.gap(n)
		if mixed || (longest < 250*time.Millisecond) != x.held {
			t.Errorf("%s: jarak terpanjang %v, gambar lama menyelip %v", x.name, longest.Round(time.Millisecond), mixed)
		}
		if !ended(old, 5*time.Second) {
			t.Errorf("%s: encoder yang lama masih jalan", x.name)
		}
		windows.CloseHandle(old)
		m.mu.Lock()
		if m.prev != nil || !m.live || !m.blind.IsZero() || m.fails != 0 {
			t.Errorf("%s: sesudahnya %+v, live %v, gagal %d", x.name, m.prev, m.live, m.fails)
		}
		m.mu.Unlock()
	}
	if n := starts(); n != 6 {
		t.Errorf("%d kali dimulai, harusnya 6", n)
	}
}

// Diganti dua kali sebelum yang pertama siap, dan penontonnya pergi di tengahnya: tidak ada encoder yang tertinggal.
func TestMediaSwapInterrupted(t *testing.T) {
	m, v, starts := swapMedia(t, "terus")
	first := m.process()
	m.Apply(VideoSettings{FPS: 60, BitrateKbps: 20000})
	second := m.process()
	waitMedia(t, "yang kedua dimulai", func() bool { return starts() == 2 })
	_, n := v.last()
	m.Apply(VideoSettings{FPS: 60, BitrateKbps: 12000}) // lebih rendah dari yang baru dimulai, tetapi tidak dari yang gambarnya sedang tampil
	third := m.process()
	if !ended(second, 5*time.Second) || ended(first, 0) {
		t.Error("yang belum mengirim gambar harus berhenti, yang gambarnya sedang tampil tidak")
	}
	waitMedia(t, "encoder ketiga", func() bool { from, _ := v.last(); return from == 3 })
	if longest, mixed := v.gap(n); longest > 250*time.Millisecond || mixed {
		t.Errorf("jarak terpanjang %v, gambar lama menyelip %v", longest, mixed)
	}
	m.RequestKeyframe(true)
	fourth := m.process()
	m.RemoveUser()
	for i, h := range []windows.Handle{first, second, third, fourth} {
		if !ended(h, 5*time.Second) {
			t.Errorf("encoder ke-%d tertinggal", i+1)
		}
		windows.CloseHandle(h)
	}
	m.AddUser() // untuk Cleanup
}

// Yang lama berhenti sendiri selagi penggantinya dimulai, mis. resolusinya berganti: penggantinya tetap ditunggu, dan selama itu
// pengontrolnya tidak dibohongi bahwa gambarnya jalan.
func TestMediaSwapOldDies(t *testing.T) {
	m, v, starts := swapMedia(t, "terus")
	m.Apply(VideoSettings{FPS: 60, BitrateKbps: 20000})
	m.mu.Lock()
	m.prev.cmd.Process.Kill()
	m.mu.Unlock()
	waitMedia(t, "yang lama berhenti", func() bool { m.mu.Lock(); defer m.mu.Unlock(); return m.prev == nil })
	m.mu.Lock()
	if !m.live && m.blind.IsZero() {
		t.Error("tidak ada gambar, tetapi tidak dicatat sejak kapan")
	}
	m.mu.Unlock()
	waitMedia(t, "penggantinya", func() bool { from, _ := v.last(); return from == 2 })
	if n := starts(); n != 2 {
		t.Errorf("%d kali dimulai, harusnya 2", n)
	}
}

// Kartu grafis yang hanya sanggup satu encoder, atau encoder baru yang tidak mengirim apa pun di samping yang lama: yang lama dihentikan,
// yang baru dicoba sendirian, dan sesudah itu tidak dicoba bersamaan lagi. Bitrate-nya tidak disalahkan.
func TestMediaSwapAlone(t *testing.T) {
	defer func(d time.Duration) { overlapWait = d }(overlapWait)
	overlapWait = time.Second
	for _, mode := range []string{"satu", "rencana:terus,diam,terus"} {
		t.Run(mode, func(t *testing.T) {
			m, v, starts := swapMedia(t, mode)
			_, n := v.last()
			m.Apply(VideoSettings{FPS: 60, BitrateKbps: 150000})
			waitMedia(t, "sendirian", func() bool { from, _ := v.last(); return from == 3 })
			if longest, _ := v.gap(n); longest > 1500*time.Millisecond {
				t.Errorf("gambarnya berhenti %v", longest)
			}
			if msg := m.SrcMsg("a", 60); msg["enc"] != nil || msg["stall"] != nil || m.effLocked().BitrateKbps != 150000 {
				t.Errorf("kabar untuk pengontrol %v, %d kbps", msg, m.effLocked().BitrateKbps)
			}
			m.Apply(VideoSettings{FPS: 60, BitrateKbps: 200000})
			waitMedia(t, "berikutnya langsung sendirian", func() bool { from, _ := v.last(); return from == 4 })
			if k := starts(); k != 4 {
				t.Errorf("%d kali dimulai, harusnya 4", k)
			}
			m.mu.Lock()
			if m.fails != 0 || m.prev != nil {
				t.Errorf("gagal %d, %+v", m.fails, m.prev)
			}
			m.mu.Unlock()
		})
	}
}

// Gambar pertama penggantinya terlambat selagi layarnya diam: ia ditunggu, yang lama terus mengirim, dan yang berikutnya tetap tanpa jeda.
func TestMediaSwapStillScreen(t *testing.T) {
	defer func(d time.Duration) { overlapWait = d }(overlapWait)
	overlapWait = 300 * time.Millisecond
	m, v, starts := swapMedia(t, "rencana:tenang,nanti,terus")
	_, n := v.last()
	m.Apply(VideoSettings{FPS: 60, BitrateKbps: 30000})
	waitMedia(t, "gambar pertama yang terlambat", func() bool { from, _ := v.last(); return from == 2 })
	m.Apply(VideoSettings{FPS: 60, BitrateKbps: 60000})
	waitMedia(t, "yang berikutnya", func() bool { from, _ := v.last(); return from == 3 })
	if longest, mixed := v.gap(n); longest > 250*time.Millisecond || mixed || starts() != 3 {
		t.Errorf("jarak terpanjang %v, gambar lama menyelip %v, %d kali dimulai", longest, mixed, starts())
	}
}

// Yang lama mati selagi penggantinya menunggu layar yang diam: penggantinya mendapat waktu yang sama dengan encoder yang dimulai sendirian.
func TestMediaSwapKeepsLimit(t *testing.T) {
	defer func(d, w time.Duration) { overlapWait, firstPictureWait = d, w }(overlapWait, firstPictureWait)
	overlapWait, firstPictureWait = 300*time.Millisecond, 5*time.Second
	m, v, starts := swapMedia(t, "rencana:tenang,nanti,terus")
	m.Apply(VideoSettings{FPS: 60, BitrateKbps: 30000})
	m.mu.Lock()
	m.prev.cmd.Process.Kill()
	m.mu.Unlock()
	waitMedia(t, "penggantinya", func() bool { from, _ := v.last(); return from == 2 })
	if n := starts(); n != 2 {
		t.Errorf("%d kali dimulai, harusnya 2", n)
	}
}

// Kapan yang lama boleh jalan terus.
func TestMediaKeepsWhen(t *testing.T) {
	for name, c := range map[string]struct {
		set  func(*Media)
		next VideoSettings
		want bool
	}{
		"bitrate naik":                     {func(*Media) {}, VideoSettings{BitrateKbps: 30000}, true},
		"keyframe":                         {func(*Media) {}, VideoSettings{BitrateKbps: 8000}, true},
		"bitrate turun":                    {func(*Media) {}, VideoSettings{BitrateKbps: 7999}, false},
		"turun, tetapi jaringannya tetap":  {func(m *Media) { m.ease = true }, VideoSettings{BitrateKbps: 4000}, true},
		"... dan monitornya diganti":       {func(m *Media) { m.ease = true }, VideoSettings{BitrateKbps: 4000, Monitor: 1}, false},
		"monitor lain":                     {func(*Media) {}, VideoSettings{BitrateKbps: 30000, Monitor: 1}, false},
		"belum ada gambar":                 {func(m *Media) { m.live = false }, VideoSettings{BitrateKbps: 30000}, false},
		"layar kunci":                      {func(m *Media) { m.secureOn = true }, VideoSettings{BitrateKbps: 30000}, false},
		"sebelumnya dari agen":             {func(m *Media) { m.src.agent = true }, VideoSettings{BitrateKbps: 30000}, false},
		"PC-nya tidak sanggup":             {func(m *Media) { m.pace.limit = 30 }, VideoSettings{BitrateKbps: 30000}, false},
		"bitrate-nya terlalu berat":        {func(m *Media) { m.heavy = true }, VideoSettings{BitrateKbps: 30000}, false},
		"baru saja gagal bersamaan":        {func(m *Media) { m.single = time.Now().Add(time.Minute) }, VideoSettings{BitrateKbps: 30000}, false},
		"diganti lagi, di atas yang lama":  {func(m *Media) { m.prev, m.live = &pastEncoder{run: VideoSettings{BitrateKbps: 4000}}, false }, VideoSettings{BitrateKbps: 5000}, true},
		"diganti lagi, di bawah yang lama": {func(m *Media) { m.prev, m.live = &pastEncoder{run: VideoSettings{BitrateKbps: 4000}}, false }, VideoSettings{BitrateKbps: 3000}, false},
		"diganti lagi, monitor lain":       {func(m *Media) { m.prev, m.live = &pastEncoder{run: VideoSettings{BitrateKbps: 4000}}, false }, VideoSettings{BitrateKbps: 5000, Monitor: 1}, false},
	} {
		m := &Media{live: true, cmd: &exec.Cmd{}, run: VideoSettings{BitrateKbps: 8000}}
		c.set(m)
		if got := m.keepLocked(c.next); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
	m := &Media{prev: &pastEncoder{moved: time.Now()}}
	if m.swapLocked(VideoSettings{BitrateKbps: 5000}); m.prev == nil || !m.prev.moved.IsZero() {
		t.Errorf("pengganti yang baru dinilai dari gerakan sebelum ia dimulai: %+v", m.prev)
	}
}

// Beralih ke agen SYSTEM (layar kunci, UAC) tidak meninggalkan encoder lama yang terus mengirim gambar desktop.
func TestMediaSwapToAgent(t *testing.T) {
	open := openAgentVideo
	defer func() { openAgentVideo = open }()
	openAgentVideo = func(VideoSettings, string, int) (io.ReadCloser, error) { r, _ := io.Pipe(); return r, nil }
	m, v, _ := swapMedia(t, "terus")
	old := m.process()
	defer windows.CloseHandle(old)
	m.SetSecureMode(true)
	if !ended(old, 5*time.Second) {
		t.Error("encoder desktop masih jalan di layar kunci")
	}
	_, n := v.last()
	time.Sleep(300 * time.Millisecond)
	if _, k := v.last(); k != n {
		t.Errorf("%d gambar desktop sesudah layar kunci tampil", k-n)
	}
}

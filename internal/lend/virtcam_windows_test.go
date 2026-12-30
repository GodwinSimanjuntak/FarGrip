package lend

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"fargrip/internal/common"
	"fargrip/internal/testkit"

	"golang.org/x/sys/windows"
)

// mapReader membaca memori bernama itu seperti kamera virtual OBS di program lain.
func mapReader(t *testing.T, name string) *camReader {
	n, _ := windows.UTF16PtrFromString(name)
	r := &camReader{open: func() ([]byte, func()) {
		h, _, _ := procOpenMap.Call(windows.FILE_MAP_READ, 0, uintptr(unsafe.Pointer(n)))
		if h == 0 {
			return nil, nil
		}
		view, err := windows.MapViewOfFile(windows.Handle(h), windows.FILE_MAP_READ, 0, 0, 0)
		if err != nil {
			t.Error(err)
			windows.CloseHandle(windows.Handle(h))
			return nil, nil
		}
		return viewBytes(view, CamMemSize(CamW, CamH)), func() {
			windows.UnmapViewOfFile(view)
			windows.CloseHandle(windows.Handle(h))
		}
	}}
	t.Cleanup(r.release)
	return r
}

// TestCamWriterProcess = penulis di proses lain untuk TestCamSharedMemory, bukan tes sendiri.
func TestCamWriterProcess(t *testing.T) {
	name := os.Getenv("FARGRIP_UJI_KAMERA")
	if name == "" {
		t.Skip("hanya dijalankan TestCamSharedMemory")
	}
	c, err := openCamMem(name)
	if err != nil {
		t.Fatal(err)
	}
	c.Put(solid(CamW, CamH, 150))
	time.Sleep(30 * time.Second) // dihentikan pemanggilnya tanpa sempat menutup
}

// camExists: nama memori itu masih dipegang seseorang.
func camExists(name string) bool {
	n, _ := windows.UTF16PtrFromString(name)
	_, ok := camNumber(n)
	return ok
}

// Memori bersamanya dengan nama buatan tes ini, jadi kamera OBS di PC ini tidak tersentuh.
func TestCamSharedMemory(t *testing.T) {
	name := "FarGripUjiKamera" + common.RandHex(8)
	r := mapReader(t, name)
	see := func(want byte) {
		t.Helper()
		testkit.WaitFor(t, "gambar di memori kamera", func() bool { p, ok := r.read(); return ok && p[0] == want && p[CamW*CamH-1] == want })
	}
	if _, ok := r.read(); ok || camExists(name) {
		t.Fatal("memorinya sudah ada")
	}
	// pembaca sudah berjalan; penulis di proses lain, yang mati tanpa menutup
	other := exec.Command(os.Args[0], "-test.run=^TestCamWriterProcess$")
	other.Env = append(os.Environ(), "FARGRIP_UJI_KAMERA="+name)
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	defer other.Process.Kill()
	see(150)
	start := time.Now()
	if _, err := openCamMem(name); err != errCamBusy || time.Since(start) > camOpenWait {
		t.Fatalf("penulis kedua: %v sesudah %v", err, time.Since(start))
	}
	see(150)
	other.Process.Kill()
	other.Wait()
	testkit.WaitFor(t, "pembaca melepas gambar yang tidak bergerak lagi", func() bool { r.read(); return !camExists(name) })

	c, err := openCamMem(name)
	if err != nil {
		t.Fatal(err)
	}
	see(40)
	c.Put(solid(CamW, CamH, 90))
	see(90)
	c.Close()
	c.Close()
	testkit.WaitFor(t, "memori dilepas sesudah penulisnya menutup", func() bool { _, ok := r.read(); return !ok && !camExists(name) })
}

// Kamera yang dimatikan lalu langsung dinyalakan lagi, selagi satu program memakainya 30 kali per detik dan satu lagi 60 kali.
func TestCamRestart(t *testing.T) {
	name := "FarGripUjiKamera" + common.RandHex(8)
	var now [2]atomic.Int32 // luma yang sedang dilihat tiap program; -1 = gambar kosong OBS
	quit := make(chan struct{})
	var wg sync.WaitGroup
	for i, every := range []time.Duration{time.Second / 30, time.Second / 60} {
		r := mapReader(t, name)
		wg.Go(func() {
			for {
				select {
				case <-quit:
					return
				case <-time.After(every):
				}
				if p, ok := r.read(); ok {
					now[i].Store(int32(p[0]))
				} else {
					now[i].Store(-1)
				}
			}
		})
	}
	defer wg.Wait()
	defer close(quit)
	for i, pause := range []time.Duration{0, 0, 0, 5 * time.Millisecond, 5 * time.Millisecond, 20 * time.Millisecond, 20 * time.Millisecond, 300 * time.Millisecond, 300 * time.Millisecond, 0} {
		c, err := openCamMem(name)
		if err != nil {
			t.Fatalf("mulai ke-%d, %v sesudah berhenti: %v", i+1, pause, err)
		}
		want := int32(100 + i)
		c.Put(solid(CamW, CamH, byte(want)))
		testkit.WaitFor(t, "gambar baru di kedua program", func() bool { return now[0].Load() == want && now[1].Load() == want })
		c.Close()
		time.Sleep(pause)
	}
}

// Program yang menjeda kameranya tetap memegang memorinya sesudah kita berhenti; begitu lanjut ia harus melihat gambar yang baru.
func TestCamRestartPaused(t *testing.T) {
	name := "FarGripUjiKamera" + common.RandHex(8)
	c, err := openCamMem(name)
	if err != nil {
		t.Fatal(err)
	}
	r := mapReader(t, name)
	if _, ok := r.read(); !ok {
		t.Fatal("gambar pertama tidak terbaca")
	}
	c.Close()
	if c, err = openCamMem(name); err != nil {
		t.Fatalf("mulai lagi selagi programnya menjeda kamera: %v", err)
	}
	defer c.Close()
	c.Put(solid(CamW, CamH, 120))
	testkit.WaitFor(t, "gambar baru sesudah programnya lanjut", func() bool { p, ok := r.read(); return ok && p[0] == 120 })
	if _, err := openCamMem(name); err != errCamBusy {
		t.Fatalf("penulis kedua sesudah pengambilalihan: %v", err)
	}
}

func TestOpenCamMissing(t *testing.T) {
	if b64, b32 := CamInstalled(); b64 || b32 {
		t.Skip("kamera virtual OBS terpasang di PC ini")
	}
	if c, err := OpenCam(); c != nil || err != errCamMissing {
		t.Fatalf("tanpa kamera virtual: %v, %v", c, err)
	}
	if err := CamPrepare(); err != errCamMissing {
		t.Fatalf("berkas format ditulis tanpa kamera virtual: %v", err)
	}
}

func TestListAudioEnds(t *testing.T) {
	list, err := ListAudioEnds()
	if err != nil {
		t.Skipf("daftar perangkat suara tidak terbaca di mesin ini: %v", err)
	}
	for _, e := range list {
		if e.ID == "" || !strings.HasSuffix(e.Name, ")") || e.Driver == "" {
			t.Errorf("perangkat tanpa nama lengkap: %+v", e)
		}
	}
	t.Logf("%d perangkat suara, %d kabel virtual", len(list), len(AudioCables(list)))
}

// dshowFrames membaca n gambar dari kamera virtual lewat DirectShow, seperti program rapat, dan mengembalikan yang terakhir (NV12).
func dshowFrames(t *testing.T, ffmpeg string, n int) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, ffmpeg, "-hide_banner", "-loglevel", "error", "-nostdin", "-f", "dshow", "-i", "video="+CamName,
		"-frames:v", fmt.Sprint(n), "-pix_fmt", "nv12", "-f", "rawvideo", "pipe:1")
	var note bytes.Buffer
	cmd.Stderr = &note
	out, err := cmd.Output()
	size := Nv12Size(CamW, CamH)
	if err != nil || len(out) != n*size {
		t.Fatalf("kamera virtual tidak terbaca: %v, %d byte, %s", err, len(out), note.String())
	}
	return out[len(out)-size:]
}

// testOBSCam menyiapkan kamera virtual OBS yang asli di PC ini, dan memasangnya dulu bila belum ada.
func testOBSCam(t *testing.T) {
	t.Helper()
	if os.Getenv("FARGRIP_UJI_KAMERA_OBS") == "" {
		t.Skip("mengisi kamera virtual PC ini: hanya dengan FARGRIP_UJI_KAMERA_OBS=1")
	}
	if b64, _ := CamInstalled(); !b64 {
		if have, err := SetupCam(testCamSetup(t)); err != nil {
			t.Fatalf("kamera virtual tidak terpasang: %v %v", have, err)
		}
	}
	if err := CamPrepare(); err != nil {
		t.Fatal(err)
	}
}

// Gambar dari dekoder kita sampai ke program lain lewat kamera virtual OBS yang asli, juga bila program itu membuka kameranya lebih dulu
// dan OBS-nya sendiri tidak pernah dijalankan. Hanya di PC yang kamera virtualnya terpasang dan bila diminta: gambarnya terlihat di
// program apa pun yang sedang memakainya.
func TestCamThroughOBS(t *testing.T) {
	testOBSCam(t)
	ff := testkit.FFmpegForTest(t)
	blank := dshowFrames(t, ff, 3) // belum ada yang mengisi: gambar kosong OBS, dengan format dari CamPrepare
	cam, err := OpenCam()
	if err != nil {
		t.Fatal(err)
	}
	defer cam.Close()
	clip := testkit.Vp8Clip(t, ff, 640, 360, 30, "red", "blue")
	d := NewCamDec(ff, cam, TameFFmpeg, func() {}, func(err error) { t.Error(err) })
	defer d.Close()
	quit, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		s := testkit.Vp8Send{}
		for i := 0; ; i++ {
			for _, p := range s.Packets(clip[i%len(clip)]) {
				d.Rtp(p)
			}
			select {
			case <-quit:
				return
			case <-time.After(time.Second / 30):
			}
		}
	}()
	defer func() { close(quit); <-done }()
	testkit.WaitFor(t, "gambar pertama dari dekoder", func() bool { return d.shown.Load() > 5 })
	spy := &camSpy{pic: dshowFrames(t, ff, 30)}
	if l, r := spy.yuv(200, 360), spy.yuv(1000, 360); !testkit.NearYUV(l, testkit.YuvRed) || !testkit.NearYUV(r, testkit.YuvBlue) {
		t.Errorf("yang terlihat di program lain: kiri %v, kanan %v", l, r)
	}
	if bytes.Equal(blank, spy.pic) {
		t.Error("program lain masih melihat gambar kosong")
	}
	cam.Neutral()
	d.Close()
	spy.pic = dshowFrames(t, ff, 10)
	if y := spy.yuv(200, 360); y != [3]int{40, 128, 128} {
		t.Errorf("kamera yang dimatikan terlihat %v", y)
	}
}

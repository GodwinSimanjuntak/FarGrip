package lend

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"fargrip/internal/media"
	"fargrip/internal/testkit"
	"fargrip/internal/winapi"

	"github.com/go-ole/go-ole"
	"github.com/moutend/go-wca/pkg/wca"
	"golang.org/x/sys/windows"
)

// testCable = kabel virtual di PC ini. Hanya bila diminta: tesnya memutar suara sungguhan ke sana.
func testCable(t *testing.T) AudioCable {
	t.Helper()
	if os.Getenv("FARGRIP_UJI_KABEL") == "" {
		t.Skip("memutar suara ke kabel virtual PC ini: hanya dengan FARGRIP_UJI_KABEL=1")
	}
	list, err := ListAudioEnds()
	if err != nil {
		t.Fatal(err)
	}
	found := AudioCables(wineEnds(list))
	if len(found) == 0 {
		t.Fatalf("tidak ada kabel virtual di antara %d perangkat suara", len(list))
	}
	return found[0]
}

// wineEnds merapikan daftar perangkat dari Wine: nama drivernya diisi nama lengkapnya, dan tiap perangkat putar PulseAudio punya
// "Monitor of ..." yang bukan mikrofon. Daftar dari Windows tidak berubah.
func wineEnds(list []AudioEnd) (out []AudioEnd) {
	for _, e := range list {
		if strings.HasPrefix(e.Name, "Monitor of ") {
			continue
		}
		if e.Driver == e.Name {
			e.Driver = ""
		}
		out = append(out, e)
	}
	return out
}

// recordEnd merekam ujung rekam id selama d, 24 kHz mono, seperti program rapat.
func recordEnd(id string, d time.Duration) (out []int16, err error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	ole.CoInitializeEx(0, ole.COINIT_MULTITHREADED)
	defer ole.CoUninitialize()
	dev, err := AudioEndByID(wca.ECapture, id)
	if err != nil {
		return nil, err
	}
	defer dev.Release()
	var ac *wca.IAudioClient
	if err := dev.Activate(wca.IID_IAudioClient, wca.CLSCTX_ALL, nil, &ac); err != nil {
		return nil, WcaErr("Activate", err)
	}
	defer ac.Release()
	mono := wca.WAVEFORMATEX{WFormatTag: 1, NChannels: 1, NSamplesPerSec: VoiceRate, NAvgBytesPerSec: 2 * VoiceRate, NBlockAlign: 2, WBitsPerSample: 16}
	if err := ac.Initialize(wca.AUDCLNT_SHAREMODE_SHARED, wca.AUDCLNT_STREAMFLAGS_AUTOCONVERTPCM|wca.AUDCLNT_STREAMFLAGS_SRC_DEFAULT_QUALITY,
		wca.REFERENCE_TIME(500*10000), 0, &mono, nil); err != nil {
		return nil, WcaErr("Initialize", err)
	}
	var in *wca.IAudioCaptureClient
	if err := ac.GetService(wca.IID_IAudioCaptureClient, &in); err != nil {
		return nil, WcaErr("GetService", err)
	}
	defer in.Release()
	if err := ac.Start(); err != nil {
		return nil, WcaErr("Start", err)
	}
	defer ac.Stop()
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		var n uint32
		for in.GetNextPacketSize(&n) == nil && n > 0 {
			var p *byte
			var frames, flags uint32
			var pos, qpc uint64
			if err := in.GetBuffer(&p, &frames, &flags, &pos, &qpc); err != nil {
				return out, WcaErr("GetBuffer", err)
			}
			if flags&wca.AUDCLNT_BUFFERFLAGS_SILENT != 0 || p == nil {
				out = append(out, make([]int16, frames)...)
			} else {
				out = append(out, unsafe.Slice((*int16)(unsafe.Pointer(p)), frames)...)
			}
			in.ReleaseBuffer(frames)
		}
	}
	return out, nil
}

// Biner uji ini juga menjadi pemutar tersendirinya (PlayVoiceApart), dan encoder tiruan yang menyimpan suara yang dikirim sesi (Audio).
func init() {
	if len(os.Args) < 2 {
		return
	}
	switch dir := os.Getenv("FARGRIP_UJI_PCM"); {
	case os.Args[1] == "suara":
		RunVoice(os.Args[2:])
		os.Exit(0)
	case dir != "" && os.Args[1] == "-hide_banner": // nama berkasnya memuat formatnya: -f, -ar, -ac milik masukannya
		after := func(flag string) string { return os.Args[slices.Index(os.Args, flag)+1] }
		f, err := os.Create(filepath.Join(dir, fmt.Sprintf("%d %s %s %s", time.Now().UnixNano(), after("-f"), after("-ar"), after("-ac"))))
		if err == nil {
			io.Copy(f, os.Stdin)
		}
		os.Exit(0)
	}
}

// Nada yang masuk ke ujung putar terdengar utuh di ujung rekam, yaitu mikrofon yang dipilih program rapat, juga bila diputar proses
// tersendiri.
func TestVoiceThroughCable(t *testing.T) {
	c := testCable(t)
	t.Logf("diputar ke %q, direkam dari %q (speaker %v, rapat %v, satu-satunya %v)", c.Play.Name, c.Mic.Name, c.Speaker, c.Calls, c.Alone)
	t.Run("dari sini", func(t *testing.T) { voiceThrough(t, c, PlayVoice) })
	t.Run("proses tersendiri", func(t *testing.T) {
		voiceThrough(t, c, PlayVoiceApart)
		if media.OwnVoice.Load() != 0 {
			t.Error("rekaman sesi masih melewati proses yang sudah berakhir")
		}
	})
	t.Run("proses tersendiri yang dimatikan", func(t *testing.T) {
		lost := make(chan error, 1)
		stop, err := PlayVoiceApart(c.Play, sine(440, 0.3), func(err error) { lost <- err })
		if err != nil {
			t.Fatal(err)
		}
		defer stop()
		p, err := os.FindProcess(int(media.OwnVoice.Load()))
		if err != nil {
			t.Fatal(err)
		}
		p.Kill()
		select {
		case err := <-lost:
			t.Log(err)
		case <-time.After(5 * time.Second):
			t.Fatal("tidak ketahuan")
		}
	})
}

// Yang disedot kabel saat baru dibuka bukan suara: bisa 60 ms sekaligus, seluruh isi voiceBuf.
func TestVoiceOutStart(t *testing.T) {
	c := testCable(t)
	quit, done := make(chan struct{}), make(chan error, 1)
	asked := make(chan int, 1000)
	go func() {
		done <- voiceOut(c.Play.ID, func(out []int16) { clear(out); asked <- len(out) }, quit, func() { asked <- 0 })
	}()
	var got []int
	for len(got) < 6 {
		select {
		case n := <-asked:
			got = append(got, n)
		case err := <-done:
			t.Fatal(err)
		case <-time.After(5 * time.Second):
			t.Fatalf("kartunya tidak meminta isi: %v", got)
		}
	}
	close(quit)
	if err := <-done; err != nil {
		t.Error(err)
	}
	if t.Log(got); got[0] != 0 || got[1] >= voiceOutFill {
		t.Errorf("yang diminta %v; 0 = terbuka", got)
	}
}

// Suaranya baru mulai sesudah rekaman sesi melewati pemutarnya, dan pemutarnya baru berakhir sesudah rekamannya kembali.
func TestVoiceWaitsForRecording(t *testing.T) {
	c := testCable(t)
	media.RecSkip.Store(1) // sebuah rekaman jalan, dan belum melewati siapa pun
	defer media.RecSkip.Store(0)
	var asked atomic.Bool
	type played struct {
		stop func()
		err  error
	}
	open := make(chan played, 1)
	go func() {
		stop, err := PlayVoiceApart(c.Play, func(out []int16) { asked.Store(true); clear(out) }, func(err error) { t.Error(err) })
		open <- played{stop, err}
	}()
	testkit.WaitFor(t, "pemutarnya jalan", func() bool { return media.OwnVoice.Load() != 0 || len(open) > 0 })
	pid := media.OwnVoice.Load()
	time.Sleep(300 * time.Millisecond)
	if asked.Load() || len(open) > 0 {
		t.Error("suaranya mulai selagi rekamannya masih merekam pemutarnya")
	}
	media.RecSkip.Store(uint64(pid) + 1)
	p := <-open
	if p.err != nil {
		t.Fatal(p.err)
	}
	h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, pid)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	testkit.WaitFor(t, "suaranya diputar", asked.Load)
	p.stop()
	asked.Store(false)
	if media.OwnVoice.Load() != 0 {
		t.Error("rekamannya tidak disuruh kembali")
	}
	if ended, _ := windows.WaitForSingleObject(h, 300); ended == windows.WAIT_OBJECT_0 {
		t.Error("pemutarnya berakhir selagi rekamannya masih bergantung padanya")
	}
	media.RecSkip.Store(1)
	if ended, _ := windows.WaitForSingleObject(h, 3000); ended != windows.WAIT_OBJECT_0 {
		t.Error("pemutarnya tidak berakhir")
	}
	if asked.Load() {
		t.Error("masih meminta suara sesudah dihentikan")
	}
}

type voicePlayer func(AudioEnd, func([]int16), func(error)) (func(), error)

func voiceThrough(t *testing.T, c AudioCable, play voicePlayer) {
	b := newVoiceBuf()
	quit := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() { // paket dari jaringan
		for i, start := 0, time.Now(); ; i++ {
			select {
			case <-quit:
				return
			case <-time.After(time.Until(start.Add(time.Duration(i) * 20 * time.Millisecond))):
			}
			b.Push(voicePacket(uint16(i), i*VoicePkt, tone(440)))
		}
	})
	defer wg.Wait()
	defer close(quit)
	var pulled, dry atomic.Int64
	stop, err := play(c.Play, func(out []int16) {
		pulled.Add(int64(len(out)))
		if len(out) == voiceOutFill {
			dry.Add(1) // kartunya sudah kehabisan isi
		}
		b.pull(out)
	}, func(err error) { t.Errorf("berhenti sendiri: %v", err) })
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	b.fresh() // seperti lender
	time.Sleep(500 * time.Millisecond)
	was, start := pulled.Load(), time.Now()
	out, err := recordEnd(c.Mic.ID, 3*time.Second)
	if err != nil {
		t.Fatalf("%v (izin mikrofon di Windows mati: %v)", err, MicDenied())
	}
	rate := float64(pulled.Load()-was) / time.Since(start).Seconds()
	if len(out) < 2*VoiceRate {
		t.Fatalf("hanya %d sampel terekam", len(out))
	}
	out = out[len(out)-2*VoiceRate:]
	peak := 0.0
	for _, v := range out {
		peak = max(peak, math.Abs(float64(v))/32767)
	}
	broken := brokenParts(out)
	b.Mu.Lock()
	stat := b.Stat
	b.Mu.Unlock()
	t.Logf("laju %.0f sampel per detik, puncak %.2f, %d dari 20 potongan rusak, kartunya kehabisan isi %d kali, %+v", rate, peak, broken, dry.Load(), stat)
	if math.Abs(rate-VoiceRate) > 0.03*VoiceRate || peak < 0.4 || broken > 3 || dry.Load() > 1 {
		t.Error("suaranya tidak utuh di ujung rekam")
	}
	for _, end := range []struct {
		flow uint32
		id   string
	}{{wca.ERender, c.Play.ID}, {wca.ECapture, c.Mic.ID}} {
		if underWine() { // tidak mengingat bisunya
			break
		}
		if EndQuiet(end.flow, end.id) {
			t.Errorf("%s dianggap bisu", end.id)
		}
		back := muteEnd(t, end.flow, end.id)
		if !EndQuiet(end.flow, end.id) {
			t.Errorf("%s dibisukan di Windows, tapi tidak ketahuan", end.id)
		}
		back()
	}
	stop()
	stop()
	was = pulled.Load()
	time.Sleep(100 * time.Millisecond)
	if pulled.Load() != was {
		t.Error("masih meminta suara sesudah dihentikan")
	}
}

// brokenParts = banyaknya potongan 100 ms yang bukan nada 440 Hz utuh. Mesin uji virtual sesekali memutus 10 ms di mesin suara Windows-nya
// sendiri, siapa pun yang memutar dan walau kartunya tidak pernah kehabisan isi: sampai 3 dari 20 dibiarkan.
func brokenParts(out []int16) (n int) {
	for part := range slices.Chunk(out, VoiceRate/10) {
		if math.Abs(pitch(part)-440) > 5 {
			n++
		}
	}
	return n
}

func underWine() bool {
	return windows.NewLazySystemDLL("ntdll.dll").NewProc("wine_get_version").Find() == nil
}

// sine = nada tanpa jeda untuk pemutar.
func sine(hz, amp float64) func([]int16) {
	n := 0
	return func(out []int16) {
		for i := range out {
			out[i] = int16(amp * 32767 * math.Sin(2*math.Pi*hz*float64(n)/VoiceRate))
			n++
		}
	}
}

// TestToneProcess = program lain di PC ini: memutar 1000 Hz ke perangkat FARGRIP_UJI_NADA sampai stdin-nya ditutup.
func TestToneProcess(t *testing.T) {
	id := os.Getenv("FARGRIP_UJI_NADA")
	if id == "" {
		t.Skip("hanya dijalankan startTone")
	}
	stop, err := PlayVoice(AudioEnd{ID: id}, sine(1000, 0.3), func(err error) { t.Error(err) })
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	fmt.Println("NADA")
	bufio.NewReader(os.Stdin).ReadString('\n')
}

// startTone menjalankan program lain itu; berhenti di akhir tes atau lewat stop.
func startTone(t *testing.T, id string) (stop func()) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	p := exec.Command(self, "-test.run=^TestToneProcess$", "-test.v")
	p.Env = append(os.Environ(), "FARGRIP_UJI_NADA="+id)
	in, _ := p.StdinPipe()
	out, _ := p.StdoutPipe()
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	stop = sync.OnceFunc(func() { in.Close(); p.Wait() })
	t.Cleanup(stop)
	for sc := bufio.NewScanner(out); sc.Scan(); {
		if strings.Contains(sc.Text(), "NADA") {
			return stop
		}
	}
	t.Fatal("program lainnya tidak bisa memutar nadanya")
	return nil
}

// sessionSound = suara yang dikirim sesi (Audio), ditangkap sebelum encodernya.
type sessionSound struct {
	t   *testing.T
	dir string
}

func startSessionSound(t *testing.T) *sessionSound {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	s := &sessionSound{t, t.TempDir()}
	t.Setenv("FARGRIP_UJI_PCM", s.dir)
	a, err := media.NewAudio(self)
	if err != nil {
		t.Fatal(err)
	}
	a.AddUser()
	t.Cleanup(func() { a.RemoveUser(); time.Sleep(300 * time.Millisecond) }) // berkasnya dilepas dulu
	return s
}

// sent = yang dikirim encoder yang sekarang, kanal pertama.
func (s *sessionSound) sent() (x []float64, rate int) {
	s.t.Helper()
	list, _ := os.ReadDir(s.dir) // terurut menurut nama, yaitu waktunya
	if len(list) == 0 {
		s.t.Fatal("belum ada encoder yang jalan")
	}
	name := list[len(list)-1].Name()
	var at int64
	var kind string
	var ch int
	fmt.Sscan(name, &at, &kind, &rate, &ch)
	raw, err := os.ReadFile(filepath.Join(s.dir, name))
	if err != nil || kind != "f32le" {
		s.t.Fatalf("%s: %v", name, err)
	}
	for i := 0; i+4*ch <= len(raw); i += 4 * ch {
		x = append(x, float64(math.Float32frombits(binary.LittleEndian.Uint32(raw[i:]))))
	}
	return x, rate
}

// hears memeriksa detik terakhir yang dikirim: 440 Hz = suara pengontrol, 1000 Hz = program lain.
func (s *sessionSound) hears(when string, own, other bool) {
	s.t.Helper()
	time.Sleep(1500 * time.Millisecond)
	x, rate := s.sent()
	if len(x) < rate {
		s.t.Fatalf("%s: hanya %d sampel dikirim sesi", when, len(x))
	}
	x = x[len(x)-rate:]
	a, b := level(x, rate, 440), level(x, rate, 1000)
	s.t.Logf("%s: suara pengontrol %.4f, program lain %.4f", when, a, b)
	if own != (a > 0.1) || !own && a > 0.002 || other != (b > 0.1) || !other && b > 0.002 {
		s.t.Errorf("%s: yang terkirim salah", when)
	}
}

// PC tanpa speaker: kabelnya speaker utama, dan sesi merekamnya. Suara pengontrol tidak ikut terkirim kembali kepadanya, sedangkan suara
// program lain tetap, juga program yang dijalankan FarGrip (Peluncur Cepat), dan tanpa jeda yang terdengar saat rekamannya berpindah.
func TestSessionSkipsOwnVoice(t *testing.T) {
	c := testCable(t)
	if !c.Play.Default || underWine() { // Wine tidak bisa merekam speakernya
		t.Skipf("speaker utama PC ini bukan %q, atau ini Wine", c.Play.Name)
	}
	startTone(t, c.Play.ID)
	s := startSessionSound(t)
	s.hears("sebelum mikrofonnya menyala", false, true)
	lost := func(err error) { t.Error(err) }
	stop, err := PlayVoice(c.Play, sine(440, 0.3), lost)
	if err != nil {
		t.Fatal(err)
	}
	s.hears("diputar dari sini: ikut terekam, jadi tes ini membuktikan sesuatu", true, true)
	stop()
	time.Sleep(300 * time.Millisecond)
	was, _ := s.sent()
	plain := recordPlain(t)
	if stop, err = PlayVoiceApart(c.Play, sine(440, 0.3), lost); err != nil {
		t.Fatal(err)
	}
	s.hears("diputar proses tersendiri", false, true)
	if media.VoiceHeard.Load() {
		t.Error("rekamannya mengaku tidak bisa melewatinya")
	}
	stop()
	s.hears("sesudah mikrofonnya dimatikan", false, true)
	x, rate := s.sent()
	if len(x) < len(was) {
		t.Fatal("encodernya dimulai ulang")
	}
	x = x[len(was):]
	gap, same := longestQuiet(x, rate), longestQuiet(plain(), rate)
	own, at := 0.0, 0
	for i := range len(x) * 10 / rate {
		if v := level(x[i*rate/10:(i+1)*rate/10], rate, 440); v > own {
			own, at = v, i
		}
	}
	t.Logf("jeda terpanjang %.0f ms, di rekaman yang tidak pernah berpindah %.0f ms; suara pengontrol paling keras %.4f, di detik ke-%.1f dari %.1f",
		gap, same, own, float64(at)/10, float64(len(x))/float64(rate))
	if gap > same+5 {
		t.Error("suara PC itu terputus saat rekamannya berpindah")
	}
	if own > 0.02 {
		t.Error("suara pengontrol sempat ikut terekam")
	}
}

// longestQuiet = sunyi terlama, dalam milidetik.
func longestQuiet(x []float64, rate int) float64 {
	still, longest := 0, 0
	for _, v := range x {
		if still++; math.Abs(v) > 0.001 {
			still = 0
		}
		longest = max(longest, still)
	}
	return float64(longest) * 1000 / float64(rate)
}

// grab mengambil yang sudah terekam: kanal pertamanya.
func grabFrom(r *media.LoopRec) (x []float64) {
	var n uint32
	for r.In.GetNextPacketSize(&n) == nil && n > 0 {
		var data *byte
		var frames, flags uint32
		var pos, qpc uint64
		if r.In.GetBuffer(&data, &frames, &flags, &pos, &qpc) != nil {
			break
		}
		for i := range int(frames) {
			v := 0.0
			if at := unsafe.Add(unsafe.Pointer(data), i*r.Block()); flags&wca.AUDCLNT_BUFFERFLAGS_SILENT == 0 {
				if r.Bits == 16 {
					v = float64(*(*int16)(at)) / 32768
				} else {
					v = float64(*(*float32)(at))
				}
			}
			x = append(x, v)
		}
		r.In.ReleaseBuffer(frames)
	}
	return x
}

// recordPlain merekam speaker utama Windows terus-menerus sampai hasilnya diminta: kanal pertamanya.
func recordPlain(t *testing.T) (stop func() []float64) {
	t.Helper()
	var x []float64
	quit, done, ready := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		defer close(done)
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer media.MmcssAudio()()
		ole.CoInitializeEx(0, ole.COINIT_MULTITHREADED)
		defer ole.CoUninitialize()
		var mmde *wca.IMMDeviceEnumerator
		if err := wca.CoCreateInstance(wca.CLSID_MMDeviceEnumerator, 0, wca.CLSCTX_ALL, wca.IID_IMMDeviceEnumerator, &mmde); err != nil {
			ready <- err
			return
		}
		defer mmde.Release()
		r, err := media.RecSpeaker(mmde)
		if err != nil {
			ready <- err
			return
		}
		defer r.Close()
		if err := r.Ac.Start(); err != nil {
			ready <- err
			return
		}
		ready <- nil
		for {
			select {
			case <-quit:
				return
			case <-time.After(10 * time.Millisecond):
			}
			x = append(x, grabFrom(r)...)
		}
	}()
	if err := <-ready; err != nil {
		t.Fatal(err)
	}
	stop = sync.OnceValue(func() []float64 { close(quit); <-done; return x })
	t.Cleanup(func() { stop() })
	return stop
}

// soundPolicy memanggil metode ke-n dari setelan suara Windows (IPolicyConfig), yang dipakai halaman Sound di Settings.
func soundPolicy(t *testing.T, n int, id string, arg uintptr) {
	t.Helper()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	ole.CoInitializeEx(0, ole.COINIT_MULTITHREADED)
	defer ole.CoUninitialize()
	policy, err := ole.CreateInstance(ole.NewGUID("{870AF99C-171D-4F9E-AF0D-E63DF40C2BC9}"), ole.NewGUID("{F8679F50-850A-41CF-9C72-430F290290C8}"))
	if err != nil {
		t.Fatal(err)
	}
	defer policy.Release()
	if hr := winapi.ComCall(uintptr(unsafe.Pointer(policy)), n, uintptr(unsafe.Pointer(winapi.Utf16(id))), arg); uint32(hr) != 0 {
		t.Fatalf("setelan suara Windows (%d, %d): 0x%08X", n, arg, uint32(hr))
	}
}

// Perekam yang melewati satu proses: formatnya mengikuti speaker utama PC itu, jadi encodernya tidak dimulai ulang. Lalu dibuka berulang
// kali, dengan Go membuang sampahnya di sela-selanya: Windows masih bisa memanggil penangannya sesudah menjawab.
func TestRecordExcept(t *testing.T) {
	if underWine() || windows.RtlGetVersion().BuildNumber < 19041 {
		t.Skip("butuh Windows 10 versi 2004")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	ole.CoInitializeEx(0, ole.COINIT_MULTITHREADED)
	defer ole.CoUninitialize()
	other := exec.Command("cmd", "/c", "pause") // yang dilewati: bukan proses ini, karena anak-anaknya ikut dilewati
	winapi.HideWindow(other)
	if _, err := other.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	defer other.Wait()
	defer other.Process.Kill()
	record := func(kind media.PcmKind) (*media.LoopRec, error) {
		r, err := media.RecExcept(uint32(other.Process.Pid), kind)
		if err != nil {
			return nil, err
		}
		if err := r.Ac.Start(); err != nil {
			r.Close()
			return nil, err
		}
		return r, nil
	}
	usual := media.PcmKind{Rate: 48000, Ch: 2, Bits: 32}
	if r, err := record(usual); err == nil {
		r.Close()
	} else if list, _ := ListAudioEnds(); countOuts(list) == 0 {
		t.Skipf("tidak ada perangkat suara di mesin ini: %v", err)
	}
	if os.Getenv("FARGRIP_UJI_KABEL") != "" {
		startTone(t, testCable(t).Play.ID)
		for _, kind := range []media.PcmKind{usual, {Rate: 44100, Ch: 2, Bits: 32}, {Rate: 96000, Ch: 2, Bits: 32}, {Rate: 48000, Ch: 2, Bits: 16}, {Rate: 48000, Ch: 6, Bits: 32}, {Rate: 48000, Ch: 8, Bits: 32}} {
			r, err := record(kind)
			if err != nil {
				if t.Logf("%+v: %v", kind, err); kind.Ch == 2 {
					t.Errorf("%+v tidak bisa, padahal bisa menjadi format speaker utamanya", kind)
				}
				continue
			}
			r.Flush()
			var x []float64
			for range 50 {
				time.Sleep(10 * time.Millisecond)
				x = append(x, grabFrom(r)...)
			}
			r.Close()
			tone := level(x[len(x)-kind.Rate/5:], kind.Rate, 1000)
			t.Logf("%+v: %d sampel dalam setengah detik, nada program lain %.3f", kind, len(x), tone)
			if tone < 0.25 || len(x) < kind.Rate*4/10 || len(x) > kind.Rate*6/10 {
				t.Errorf("%+v: rekamannya salah", kind)
			}
		}
	}
	for i := range 40 {
		r, err := record(usual)
		if err != nil {
			t.Fatalf("yang ke-%d: %v", i+1, err)
		}
		r.Flush()
		r.Close()
		runtime.GC()
		debug.FreeOSMemory()
	}
}

// setSpeaker mengganti speaker utama Windows.
func setSpeaker(t *testing.T, id string) {
	t.Helper()
	for role := range uintptr(3) {
		soundPolicy(t, 13, id, role) // SetDefaultEndpoint
	}
}

// plug(false) mematikan perangkat suaranya; bagi program sama dengan dicabut.
func plug(t *testing.T, id string, in bool) {
	t.Helper()
	on := uintptr(0)
	if in {
		on = 1
	}
	soundPolicy(t, 14, id, on) // SetEndpointVisibility
}

// Speaker utama yang diganti di tengah sesi, mis. karena headsetnya dicolokkan, langsung diikuti rekamannya.
func TestSessionFollowsSpeaker(t *testing.T) {
	testCable(t)
	list, err := ListAudioEnds()
	if err != nil || underWine() {
		t.Skip("Wine tidak bisa merekam speakernya", err)
	}
	var now, next AudioEnd
	for _, e := range list {
		if e.Out && e.Default {
			now = e
		}
	}
	for _, e := range list {
		if e.Out && e.Driver != now.Driver {
			next = e
		}
	}
	if next.ID == "" {
		t.Skip("butuh dua perangkat suara dengan driver yang berbeda")
	}
	startTone(t, now.ID)
	s := startSessionSound(t)
	s.hears("direkam dari "+now.Name, false, true)
	stop, err := PlayVoice(next, sine(440, 0.3), func(err error) { t.Error(err) })
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	s.hears("yang diputar ke speaker lain belum terdengar", false, true)
	setSpeaker(t, next.ID)
	t.Cleanup(func() { setSpeaker(t, now.ID) })
	time.Sleep(media.RecCheck)
	s.hears("speaker utamanya menjadi "+next.Name, true, false)
	setSpeaker(t, now.ID)
	time.Sleep(media.RecCheck)
	s.hears("kembali ke "+now.Name, false, true)
	plug(t, now.ID, false)
	defer plug(t, now.ID, true)
	s.hears(now.Name+" dicabut, jadi speaker utamanya "+next.Name, true, false)
}

// muteEnd membisukan perangkat suara itu seperti dari Windows, sampai back dipanggil.
func muteEnd(t *testing.T, flow uint32, id string) (back func()) {
	t.Helper()
	set := func(on bool) error {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		ole.CoInitializeEx(0, ole.COINIT_MULTITHREADED)
		defer ole.CoUninitialize()
		d, err := AudioEndByID(flow, id)
		if err != nil {
			return err
		}
		defer d.Release()
		var v *wca.IAudioEndpointVolume
		if err := d.Activate(wca.IID_IAudioEndpointVolume, wca.CLSCTX_ALL, nil, &v); err != nil {
			return err
		}
		defer v.Release()
		return v.SetMute(on, nil)
	}
	if err := set(true); err != nil {
		t.Fatal(err)
	}
	return func() { set(false) }
}

func TestPlayVoiceMissing(t *testing.T) {
	for name, play := range map[string]voicePlayer{"dari sini": PlayVoice, "proses tersendiri": PlayVoiceApart} {
		stop, err := play(AudioEnd{ID: "{0.0.0.00000000}.{tidak-ada}"}, func([]int16) {}, func(error) { t.Error("lost dipanggil") })
		if stop != nil || err == nil || media.OwnVoice.Load() != 0 {
			t.Fatalf("%s: perangkat yang tidak ada: %v", name, err)
		}
		t.Logf("%s: %v", name, err)
	}
}

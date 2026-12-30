package main

// Pemutar suara pengontrol ke ujung putar sebuah kabel virtual: WASAPI mode bersama, satu utas Windows tersendiri. Yang diputar datang
// dari voiceBuf.pull (lendvoice.go); di sini hanya kartu suaranya, yang meminta isinya dengan jamnya sendiri.

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/go-ole/go-ole"
	"github.com/moutend/go-wca/pkg/wca"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	voiceOutBuf  = 60 * time.Millisecond // penyangga yang diminta dari Windows
	voiceOutFill = 30 * voiceMs          // yang diisi (sampel): cukup untuk utas yang terlambat dua kali berturut-turut
	voiceOutOpen = 5 * time.Second       // paling lama menunggu perangkatnya terbuka
	voiceOutDead = 2 * time.Second       // selama ini tidak meminta isi: perangkatnya tidak jalan lagi
	voiceOutTurn = 2 * time.Second       // paling lama menunggu rekaman sesi berpindah (audio_windows.go); biasanya 0,1 detik
)

// playVoice memutar suara dari pull ke perangkat putar end sampai stop dipanggil. lost dipanggil paling banyak sekali, bila perangkatnya
// hilang atau berhenti di tengah jalan. Sesudah stop kembali, pull tidak dipanggil lagi.
func playVoice(end audioEnd, pull func([]int16), lost func(error)) (stop func(), err error) {
	quit, done, ready := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		defer close(done)
		defer guard("mikrofon pengontrol ke kabel")
		playing := false
		err := voiceOut(end.ID, pull, quit, func() { playing = true; ready <- nil })
		switch {
		case !playing:
			ready <- err
		case err != nil:
			lost(err)
		}
	}()
	select {
	case err = <-ready:
	case <-time.After(voiceOutOpen):
		err = errors.New("perangkatnya tidak menjawab")
	}
	stop = sync.OnceFunc(func() { close(quit); waitClosed(done, voiceOutDead) })
	if err != nil {
		stop()
		return nil, err
	}
	return stop, nil
}

// ownVoice = nomor proses yang sedang memutar suara pengontrol, supaya rekaman sesi melewatinya (audio_windows.go); 0 = tidak ada.
var ownVoice atomic.Uint32

// playVoiceApart = playVoice, tetapi diputar proses tersendiri (voicepipe.go) yang dilewati rekaman sesi. Selama rekaman itu berpindah
// pemutarnya jalan tanpa suara, sebelum mulai dan sesudah berhenti: suaranya tidak pernah ikut terekam, dan suara PC ini yang lain tidak
// terputus.
func playVoiceApart(end audioEnd, pull func([]int16), lost func(error)) (stop func(), err error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(exe, "suara", end.ID)
	hideWindow(cmd)
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	jobAssign(cmd.Process.Pid)
	pid := uint32(cmd.Process.Pid)
	var mu sync.Mutex
	live := false // false = sunyi, dan pull tidak dipanggil
	turn := func(on bool) {
		mu.Lock()
		defer mu.Unlock()
		live = on
	}
	quit, done, ready := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		defer close(done)
		defer guard("pemutar suara pengontrol")
		defer cmd.Wait()
		defer cmd.Process.Kill()
		defer ownVoice.CompareAndSwap(pid, 0)
		runtime.LockOSThread() // utas audio: pemutarnya menunggu jawabannya selagi game memakai semua inti
		defer runtime.UnlockOSThread()
		defer mmcssAudio()()
		playing := false
		err := serveVoice(out, in, func(out []int16) {
			mu.Lock()
			defer mu.Unlock()
			if live {
				pull(out)
			} else {
				clear(out)
			}
		}, func() { playing = true; ownVoice.Store(pid); ready <- nil })
		select {
		case <-quit:
		default:
			if playing {
				lost(err)
			}
		}
		if !playing {
			ready <- err
		}
	}()
	select {
	case err = <-ready:
	case <-time.After(voiceOutOpen):
		err = errors.New("pemutarnya tidak menjawab")
	}
	finish := func() {
		in.Close() // pemutarnya berhenti sendiri; yang macet dihentikan
		select {
		case <-done:
		case <-time.After(300 * time.Millisecond):
			cmd.Process.Kill()
			waitClosed(done, voiceOutDead)
		}
	}
	if err != nil {
		close(quit)
		finish()
		return nil, err
	}
	waitRec(func(skip uint64) bool { return skip == 0 || skip == uint64(pid)+1 })
	turn(true)
	return sync.OnceFunc(func() {
		close(quit)
		turn(false)
		ownVoice.CompareAndSwap(pid, 0)
		go func() {
			waitRec(func(skip uint64) bool { return skip != uint64(pid)+1 })
			finish()
		}()
	}), nil
}

// waitRec menunggu rekaman sesi berpindah (recSkip), paling lama voiceOutTurn.
func waitRec(done func(skip uint64) bool) {
	for end := time.Now().Add(voiceOutTurn); !done(recSkip.Load()) && time.Now().Before(end); {
		time.Sleep(5 * time.Millisecond)
	}
}

// runVoice = "FarGrip.exe suara <perangkat>": proses pemutarnya. Berakhir bersama FarGrip yang menjalankannya.
func runVoice(args []string) {
	if len(args) != 1 {
		os.Exit(2)
	}
	a := newVoiceAsker(os.Stdin, os.Stdout)
	done := make(chan error)
	go func() { done <- voiceOut(args[0], a.pull, a.quit, a.opened) }() // bukan di utas utama: COM-nya sudah dipakai WebView2 (STA)
	if err := <-done; err != nil {
		a.ended(err)
		os.Exit(1)
	}
}

// voiceOut memutar sampai quit ditutup (nil) atau perangkatnya gagal. opened dipanggil begitu perangkatnya sungguh meminta isi; sampai saat
// itu isinya sunyi dan pull belum dipanggil. Kabel yang baru dibuka bisa mengambil 60 ms sekaligus, seluruh isi voiceBuf.
func voiceOut(id string, pull func([]int16), quit <-chan struct{}, opened func()) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer mmcssAudio()()
	if err := ole.CoInitializeEx(0, ole.COINIT_MULTITHREADED); err != nil {
		if oe, ok := err.(*ole.OleError); !ok || oe.Code() != 1 { // S_FALSE = sudah init
			return wcaErr("CoInitializeEx", err)
		}
	}
	defer ole.CoUninitialize()
	d, err := audioEndByID(wca.ERender, id)
	if err != nil {
		return err
	}
	defer d.Release()
	var ac *wca.IAudioClient
	if err := d.Activate(wca.IID_IAudioClient, wca.CLSCTX_ALL, nil, &ac); err != nil {
		return wcaErr("Activate", err)
	}
	defer ac.Release()
	// Windows sendiri yang mengubahnya ke laju dan jumlah kanal kabelnya. NOPERSIST: volume FarGrip di Volume Mixer yang pernah
	// dikecilkan tidak diam-diam mengecilkan mikrofon ini.
	mono := wca.WAVEFORMATEX{WFormatTag: 1, NChannels: 1, NSamplesPerSec: voiceRate, NAvgBytesPerSec: 2 * voiceRate, NBlockAlign: 2, WBitsPerSample: 16}
	if err := ac.Initialize(wca.AUDCLNT_SHAREMODE_SHARED, wca.AUDCLNT_STREAMFLAGS_EVENTCALLBACK|wca.AUDCLNT_STREAMFLAGS_NOPERSIST|
		wca.AUDCLNT_STREAMFLAGS_AUTOCONVERTPCM|wca.AUDCLNT_STREAMFLAGS_SRC_DEFAULT_QUALITY,
		wca.REFERENCE_TIME(voiceOutBuf/100), 0, &mono, nil); err != nil {
		return wcaErr("Initialize", err)
	}
	ev, err := windows.CreateEvent(nil, 0, 0, nil)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(ev)
	if err := ac.SetEventHandle(uintptr(ev)); err != nil {
		return wcaErr("SetEventHandle", err)
	}
	var size uint32
	if err := ac.GetBufferSize(&size); err != nil {
		return wcaErr("GetBufferSize", err)
	}
	var out *wca.IAudioRenderClient
	if err := ac.GetService(wca.IID_IAudioRenderClient, &out); err != nil {
		return wcaErr("GetService", err)
	}
	defer out.Release()
	keepLoud(ac)
	full, from := min(size, voiceOutFill), func(p []int16) { clear(p) }
	fill := func() (bool, error) {
		var have uint32
		if err := ac.GetCurrentPadding(&have); err != nil {
			return false, wcaErr("GetCurrentPadding", err)
		}
		if have >= full {
			return false, nil
		}
		var p *byte
		if err := out.GetBuffer(full-have, &p); err != nil {
			return false, wcaErr("GetBuffer", err)
		}
		from(unsafe.Slice((*int16)(unsafe.Pointer(p)), full-have))
		if err := out.ReleaseBuffer(full-have, 0); err != nil {
			return false, wcaErr("ReleaseBuffer", err)
		}
		return true, nil
	}
	if _, err := fill(); err != nil {
		return err
	}
	if err := ac.Start(); err != nil {
		return wcaErr("Start", err)
	}
	defer ac.Stop()
	begin := sync.OnceFunc(func() { from = pull; opened() })
	for last := time.Now(); ; {
		select {
		case <-quit:
			return nil
		default:
		}
		windows.WaitForSingleObject(ev, 100) // 100 ms: quit tetap diperiksa bila perangkatnya diam
		did, err := fill()
		switch {
		case err != nil:
			return err
		case did:
			last = time.Now()
			begin()
		case time.Since(last) > voiceOutDead:
			return errors.New("perangkatnya berhenti meminta suara")
		}
	}
}

// keepLoud: Windows mengecilkan suara semua program lain selama ada panggilan ("When Windows detects communications activity"), dan
// rapat di PC ini terhitung panggilan. Tanpa ini justru mikrofon ini yang mengecil 80% begitu rapatnya dimulai.
func keepLoud(ac *wca.IAudioClient) {
	var c *wca.IAudioSessionControl
	if ac.GetService(wca.IID_IAudioSessionControl, &c) != nil {
		return
	}
	defer c.Release()
	var c2 *wca.IAudioSessionControl2
	if c.PutQueryInterface(wca.IID_IAudioSessionControl2, &c2) != nil {
		return
	}
	defer c2.Release()
	c2.SetDuckingPreference(true)
}

// micDenied: Windows melarang program desktop memakai mikrofon (Settings › Privacy & security › Microphone). Kabel virtual ikut
// terlarang: Zoom mengeluh, tapi Discord dan game hanya diam.
func micDenied() bool {
	const p = `SOFTWARE\Microsoft\Windows\CurrentVersion\CapabilityAccessManager\ConsentStore\microphone`
	no := func(root registry.Key, path string) bool {
		k, err := registry.OpenKey(root, path, registry.QUERY_VALUE)
		if err != nil {
			return false
		}
		defer k.Close()
		v, _, _ := k.GetStringValue("Value")
		return v == "Deny"
	}
	return no(registry.LOCAL_MACHINE, p) || no(registry.CURRENT_USER, p) || no(registry.CURRENT_USER, p+`\NonPackaged`)
}

// endQuiet: perangkat suara itu dibisukan di Windows, atau volumenya nol. Kabel yang menjadi speaker PC ini ikut bisu oleh tombol bisu di
// keyboard dan oleh "Bisukan PC remote". Hanya membaca setelannya; tidak ada yang dibuka atau direkam.
func endQuiet(flow uint32, id string) bool {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := ole.CoInitializeEx(0, ole.COINIT_MULTITHREADED); err != nil {
		if oe, ok := err.(*ole.OleError); !ok || oe.Code() != 1 { // S_FALSE = sudah init
			return false
		}
	}
	defer ole.CoUninitialize()
	d, err := audioEndByID(flow, id)
	if err != nil {
		return false
	}
	defer d.Release()
	var v *wca.IAudioEndpointVolume
	if d.Activate(wca.IID_IAudioEndpointVolume, wca.CLSCTX_ALL, nil, &v) != nil {
		return false
	}
	defer v.Release()
	var mute uint32 // BOOL: Windows menulis 4 byte, sedangkan go-wca meminta alamat sebuah bool
	if v.GetMute((*bool)(unsafe.Pointer(&mute))) == nil && mute != 0 {
		return true
	}
	level := float32(1)
	return v.GetMasterVolumeLevelScalar(&level) == nil && level < 0.01
}

// audioEndByID = perangkat suara aktif dengan ID itu; dilepas pemanggilnya. GetDevice di go-wca tidak berisi apa-apa, jadi dicari di
// daftarnya.
func audioEndByID(flow uint32, id string) (*wca.IMMDevice, error) {
	var mmde *wca.IMMDeviceEnumerator
	if err := wca.CoCreateInstance(wca.CLSID_MMDeviceEnumerator, 0, wca.CLSCTX_ALL, wca.IID_IMMDeviceEnumerator, &mmde); err != nil {
		return nil, err
	}
	defer mmde.Release()
	var all *wca.IMMDeviceCollection
	if err := mmde.EnumAudioEndpoints(flow, wca.DEVICE_STATE_ACTIVE, &all); err != nil {
		return nil, wcaErr("EnumAudioEndpoints", err)
	}
	defer all.Release()
	var n uint32
	if err := all.GetCount(&n); err != nil {
		return nil, wcaErr("GetCount", err)
	}
	for i := range n {
		var d *wca.IMMDevice
		if all.Item(i, &d) != nil {
			continue
		}
		got := ""
		if d.GetId(&got) == nil && got == id {
			return d, nil
		}
		d.Release()
	}
	return nil, errors.New("perangkatnya tidak ada lagi")
}

// wcaErr menyebut langkah dan kode galatnya: kode WASAPI tidak punya kalimat di Windows.
func wcaErr(step string, err error) error {
	if oe, ok := err.(*ole.OleError); ok {
		return fmt.Errorf("%s: 0x%08X", step, uint32(oe.Code()))
	}
	return fmt.Errorf("%s: %w", step, err)
}

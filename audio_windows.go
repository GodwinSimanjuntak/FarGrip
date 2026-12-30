//go:build windows

package main

// Audio: WASAPI loopback (suara yang sedang diputar di PC) -> PCM -> ffmpeg libopus -> Ogg
// -> paket Opus -> track WebRTC.

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"os/exec"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/go-ole/go-ole"
	"github.com/moutend/go-wca/pkg/wca"
	"golang.org/x/sys/windows"
)

type Audio struct {
	ffmpeg string
	Track  *redTrack // Opus, atau RED (salinan frame sebelumnya) bila penonton mendukung: redtrack.go
	mu     sync.Mutex
	users  int
	stop   chan struct{}
	gen    atomic.Int64
}

func NewAudio(ffmpeg string) (*Audio, error) {
	// stream terpisah dari video: Chrome tidak menyinkronkan paksa audio ke video
	return &Audio{ffmpeg: ffmpeg, Track: newRedTrack("audio", appName+"-audio")}, nil
}

func (a *Audio) AddUser() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.users++
	if a.users == 1 {
		a.stop = make(chan struct{})
		go a.loop(a.stop)
	}
}

func (a *Audio) RemoveUser() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.users--
	if a.users <= 0 {
		a.users = 0
		if a.stop != nil {
			close(a.stop)
			a.stop = nil
		}
	}
}

func (a *Audio) loop(stop chan struct{}) {
	for {
		err := a.run(stop)
		select {
		case <-stop:
			return
		default:
		}
		wait := 2 * time.Second
		if err == errRecKind {
			wait = 0
		} else {
			log.Printf("audio berhenti: %v (coba lagi)", err)
		}
		select {
		case <-stop:
			return
		case <-time.After(wait):
		}
	}
}

// errRecKind: rekamannya berpindah ke speaker dengan laju atau jumlah kanal lain, jadi encodernya dimulai lagi.
var errRecKind = errors.New("format suaranya berganti")

func (a *Audio) run(stop chan struct{}) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer mmcssAudio()()
	if err := ole.CoInitializeEx(0, ole.COINIT_MULTITHREADED); err != nil {
		if oe, ok := err.(*ole.OleError); !ok || oe.Code() != 1 { // S_FALSE = sudah init
			return err
		}
	}
	defer ole.CoUninitialize()

	var mmde *wca.IMMDeviceEnumerator
	if err := wca.CoCreateInstance(wca.CLSID_MMDeviceEnumerator, 0, wca.CLSCTX_ALL, wca.IID_IMMDeviceEnumerator, &mmde); err != nil {
		return err
	}
	defer mmde.Release()
	rec, err := openRec(mmde, pcmKind{})
	if err != nil {
		return err
	}
	var next *loopRec // penggantinya, selama keduanya jalan berdampingan
	defer func() {
		rec.close()
		if next != nil {
			next.close()
		}
	}()

	cmd := exec.Command(a.ffmpeg, "-hide_banner", "-loglevel", "error", "-nostdin",
		"-f", rec.sample(), "-ar", fmt.Sprint(rec.rate), "-ac", fmt.Sprint(rec.ch), "-i", "pipe:0",
		// 96 kbps: dengan RED (2 salinan) totalnya ±290 kbps, masih kecil dibanding video
		"-ar", "48000", "-ac", "2", "-c:a", "libopus", "-b:a", "96k", "-application", "lowdelay",
		"-frame_duration", "20", "-f", "ogg", "-page_duration", "20000", "-flush_packets", "1", "pipe:1")
	hideWindow(cmd)
	cmd.SysProcAttr.CreationFlags |= 0x00008000 // ABOVE_NORMAL_PRIORITY_CLASS: encoder audio tidak tersendat saat CPU penuh
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	jobAssign(cmd.Process.Pid)
	defer func() {
		stdin.Close()
		cmd.Process.Kill()
		cmd.Wait()
	}()
	gen := a.gen.Add(1)
	go a.readOgg(gen, stdout)

	if err := rec.ac.Start(); err != nil {
		return err
	}
	log.Printf("audio jalan: %d Hz, %d ch, %d-bit%s", rec.rate, rec.ch, rec.bits, rec.note())
	recSkip.Store(uint64(rec.skip) + 1)
	defer recSkip.Store(0)

	opened := time.Now()
	tl := newPCMTimeline(rec.rate) // lihat audiotl.go
	block := rec.block()
	zero := make([]byte, block*rec.rate/50)
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	read := func() error { // kirim semua yang sudah terekam
		var n uint32
		if err := rec.in.GetNextPacketSize(&n); err != nil {
			return err
		}
		for n > 0 {
			var data *byte
			var frames, flags uint32
			var devPos, qpcPos uint64
			if err := rec.in.GetBuffer(&data, &frames, &flags, &devPos, &qpcPos); err != nil {
				return err
			}
			size := int(frames) * block
			var chunk []byte
			if flags&wca.AUDCLNT_BUFFERFLAGS_SILENT != 0 || data == nil {
				chunk = make([]byte, size)
			} else {
				chunk = append([]byte(nil), unsafe.Slice(data, size)...)
			}
			rec.in.ReleaseBuffer(frames) // kembalikan buffer dulu, baru tulis ke ffmpeg (pipe bisa menahan sebentar)
			if _, err := stdin.Write(chunk); err != nil {
				return err
			}
			tl.data(time.Now(), int(frames))
			if err := rec.in.GetNextPacketSize(&n); err != nil {
				return err
			}
		}
		return nil
	}
	for {
		select {
		case <-stop:
			return nil
		case <-tick.C:
		}
		lost := read()
		// tidak ada yang diputar: loopback diam, jadi isi nol mengikuti jam dinding (bukan saat hanya telat membaca)
		for z := tl.silence(time.Now()); z > 0; {
			k := min(z, int64(len(zero)/block))
			if _, err := stdin.Write(zero[:k*int64(block)]); err != nil {
				return err
			}
			z -= k
		}
		switch {
		case next != nil:
			next.flush() // yang lama masih mengirimnya
			switch swap, drop := recTurn(rec.skip, next.skip, ownVoice.Load(), time.Since(opened), lost != nil); {
			case swap:
				rec.close()
				rec, next = next, nil
				recSkip.Store(uint64(rec.skip) + 1)
				log.Printf("audio berpindah%s", rec.note())
			case drop:
				next.close()
				next = nil
			}
		case lost != nil && time.Since(opened) < recCheck:
			return lost
		case lost != nil, // speakernya dicabut: Windows biasanya sudah menunjuk yang lain
			rec.moved(time.Now(), ownVoice.Load(), func() string { return speakerID(mmde) }):
			if next, err = openRec(mmde, rec.pcmKind); err != nil {
				return err
			}
			if next.pcmKind != rec.pcmKind {
				return errRecKind
			}
			if err := next.ac.Start(); err != nil {
				return err
			}
			opened = time.Now()
		}
	}
}

// mmcssAudio menjadikan thread ini thread audio di mata Windows (MMCSS "Audio"), supaya tetap kebagian CPU walau
// encoder video sedang memakai semua inti. Mengembalikan fungsi untuk melepasnya.
func mmcssAudio() func() {
	if procAvSetMmThreadCharacteristics.Find() != nil || procAvRevertMmThreadCharacteristics.Find() != nil {
		return func() {}
	}
	name, _ := windows.UTF16PtrFromString("Audio")
	var idx uint32
	h, _, _ := procAvSetMmThreadCharacteristics.Call(uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(&idx)))
	if h == 0 {
		return func() {}
	}
	return func() { procAvRevertMmThreadCharacteristics.Call(h) }
}

var (
	avrtDLL                             = windows.NewLazySystemDLL("avrt.dll")
	procAvSetMmThreadCharacteristics    = avrtDLL.NewProc("AvSetMmThreadCharacteristicsW")
	procAvRevertMmThreadCharacteristics = avrtDLL.NewProc("AvRevertMmThreadCharacteristics")
)

// readOgg memecah stream Ogg menjadi paket Opus (tanpa header OpusHead/OpusTags).
func (a *Audio) readOgg(gen int64, r io.Reader) {
	a.Track.Reset() // encoder baru: salinan frame dari encoder lama tidak ikut dikirim
	br := bufio.NewReaderSize(r, 64<<10)
	hdr := make([]byte, 27)
	var pkt []byte
	for {
		if _, err := io.ReadFull(br, hdr); err != nil {
			return
		}
		if string(hdr[:4]) != "OggS" {
			return
		}
		_ = binary.LittleEndian.Uint64(hdr[6:14])
		lacing := make([]byte, int(hdr[26]))
		if _, err := io.ReadFull(br, lacing); err != nil {
			return
		}
		for _, l := range lacing {
			seg := make([]byte, int(l))
			if _, err := io.ReadFull(br, seg); err != nil {
				return
			}
			pkt = append(pkt, seg...)
			if l < 255 {
				if len(pkt) > 0 && !isOpusHeader(pkt) && a.gen.Load() == gen {
					a.Track.WriteOpus(pkt)
				}
				pkt = nil
			}
		}
	}
}

func isOpusHeader(p []byte) bool {
	return len(p) >= 8 && (string(p[:8]) == "OpusHead" || string(p[:8]) == "OpusTags")
}

// setHostMute membisukan / mengembalikan speaker PC ini (endpoint audio default). Mengembalikan status bisu sebelumnya.
// Dijalankan di thread OS sendiri karena COM terikat thread.
func setHostMute(on bool) (prev bool, err error) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		if e := ole.CoInitializeEx(0, ole.COINIT_MULTITHREADED); e != nil {
			if oe, ok := e.(*ole.OleError); !ok || oe.Code() != 1 {
				err = e
				return
			}
		}
		defer ole.CoUninitialize()
		var mmde *wca.IMMDeviceEnumerator
		if err = wca.CoCreateInstance(wca.CLSID_MMDeviceEnumerator, 0, wca.CLSCTX_ALL, wca.IID_IMMDeviceEnumerator, &mmde); err != nil {
			return
		}
		defer mmde.Release()
		var mmd *wca.IMMDevice
		if err = mmde.GetDefaultAudioEndpoint(wca.ERender, wca.EConsole, &mmd); err != nil {
			return
		}
		defer mmd.Release()
		var aev *wca.IAudioEndpointVolume
		if err = mmd.Activate(wca.IID_IAudioEndpointVolume, wca.CLSCTX_ALL, nil, &aev); err != nil {
			return
		}
		defer aev.Release()
		if err = aev.GetMute(&prev); err != nil {
			return
		}
		err = aev.SetMute(on, nil)
	}()
	<-done
	return
}

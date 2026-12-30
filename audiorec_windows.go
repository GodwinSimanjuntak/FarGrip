package main

// Rekaman suara PC ini untuk sesi (audio_windows.go): speaker utama Windows, atau semua suara PC ini kecuali dari satu proses, yaitu
// pemutar suara pengontrol (voicepipe.go).

import (
	"cmp"
	"errors"
	"fmt"
	"log"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"github.com/go-ole/go-ole"
	"github.com/moutend/go-wca/pkg/wca"
	"golang.org/x/sys/windows"
)

const recBuf = 200 * time.Millisecond // loop perekam yang telat membaca (CPU sibuk) tidak kehilangan data

// voiceHeard: suara pengontrol sedang diputar, tapi rekaman sesi tidak bisa melewatinya.
var voiceHeard atomic.Bool

// recSkip = ownVoice yang diikuti rekaman sesi yang sedang jalan, ditambah 1; 0 = tidak ada rekaman.
var recSkip atomic.Uint64

type pcmKind struct{ rate, ch, bits int }

func (k pcmKind) block() int { return k.ch * k.bits / 8 }

func (k pcmKind) sample() string {
	if k.bits == 16 {
		return "s16le"
	}
	return "f32le"
}

// loopRec = satu rekaman yang terbuka; dijalankan pemakainya dengan ac.Start.
type loopRec struct {
	pcmKind
	recWatch
	ac *wca.IAudioClient
	in *wca.IAudioCaptureClient
	ev windows.Handle
}

func (r *loopRec) note() string {
	if r.end == "" {
		return ", semua suara PC ini kecuali suara pengontrol"
	}
	return ", dari speaker utama"
}

func (r *loopRec) close() {
	r.ac.Stop()
	if r.in != nil {
		r.in.Release()
	}
	r.ac.Release()
	if r.ev != 0 {
		windows.CloseHandle(r.ev)
	}
}

// flush membuang yang sudah terekam.
func (r *loopRec) flush() {
	var n uint32
	for r.in.GetNextPacketSize(&n) == nil && n > 0 {
		var data *byte
		var got, flags uint32
		var devPos, qpcPos uint64
		if r.in.GetBuffer(&data, &got, &flags, &devPos, &qpcPos) != nil {
			break
		}
		r.in.ReleaseBuffer(got)
	}
}

// openRec membuka rekaman menurut ownVoice, dengan format now bila bisa: encodernya tidak perlu dimulai ulang. Windows yang tidak bisa
// melewati satu proses (sebelum Windows 10 versi 2004) merekam speaker utamanya seperti biasa.
func openRec(mmde *wca.IMMDeviceEnumerator, now pcmKind) (*loopRec, error) {
	skip := ownVoice.Load()
	if skip != 0 {
		usual := pcmKind{48000, 2, 32}
		r, err := recExcept(skip, cmp.Or(now, usual))
		if err != nil && now != usual {
			r, err = recExcept(skip, usual)
		}
		if err == nil {
			voiceHeard.Store(false)
			return r, nil
		}
		log.Printf("audio: suara pengontrol ikut terekam sesi: %v", err)
	}
	r, err := recSpeaker(mmde)
	if err != nil {
		return nil, err
	}
	r.skip = skip
	voiceHeard.Store(skip != 0)
	return r, nil
}

// speakerID = ID speaker utama Windows; "" = tidak ada.
func speakerID(mmde *wca.IMMDeviceEnumerator) (id string) {
	var d *wca.IMMDevice
	if mmde.GetDefaultAudioEndpoint(wca.ERender, wca.EConsole, &d) != nil {
		return ""
	}
	defer d.Release()
	d.GetId(&id)
	return id
}

func recSpeaker(mmde *wca.IMMDeviceEnumerator) (*loopRec, error) {
	var d *wca.IMMDevice
	if err := mmde.GetDefaultAudioEndpoint(wca.ERender, wca.EConsole, &d); err != nil {
		return nil, fmt.Errorf("tidak ada speaker: %v", err)
	}
	defer d.Release()
	r := &loopRec{}
	if err := d.GetId(&r.end); err != nil {
		return nil, err
	}
	if err := d.Activate(wca.IID_IAudioClient, wca.CLSCTX_ALL, nil, &r.ac); err != nil {
		return nil, err
	}
	var wfx *wca.WAVEFORMATEX
	if err := r.ac.GetMixFormat(&wfx); err != nil {
		r.close()
		return nil, err
	}
	defer ole.CoTaskMemFree(uintptr(unsafe.Pointer(wfx)))
	r.pcmKind = pcmKind{int(wfx.NSamplesPerSec), int(wfx.NChannels), int(wfx.WBitsPerSample)}
	if r.bits != 16 && r.bits != 32 {
		r.close()
		return nil, fmt.Errorf("format audio %d-bit tidak didukung", r.bits)
	}
	return r.ready(wca.AUDCLNT_STREAMFLAGS_LOOPBACK, wfx)
}

// ready menyiapkan rekamannya dengan format wfx; yang gagal ditutup.
func (r *loopRec) ready(flags uint32, wfx *wca.WAVEFORMATEX) (*loopRec, error) {
	err := r.ac.Initialize(wca.AUDCLNT_SHAREMODE_SHARED, flags, wca.REFERENCE_TIME(recBuf/100), 0, wfx, nil)
	if err == nil && r.ev != 0 {
		err = r.ac.SetEventHandle(uintptr(r.ev))
	}
	if err == nil {
		err = r.ac.GetService(wca.IID_IAudioCaptureClient, &r.in)
	}
	if err != nil {
		r.close()
		return nil, err
	}
	return r, nil
}

// recExcept merekam semua suara PC ini, lewat speaker mana pun, kecuali dari proses pid dan anak-anaknya. Windows mengubahnya ke format kind.
func recExcept(pid uint32, kind pcmKind) (*loopRec, error) {
	ac, err := activateExcept(pid)
	if err != nil {
		return nil, err
	}
	r := &loopRec{ac: ac, pcmKind: kind, recWatch: recWatch{skip: pid}}
	if r.ev, err = windows.CreateEvent(nil, 0, 0, nil); err != nil { // perekam jenis ini menuntutnya, walau dibaca menurut jam
		r.close()
		return nil, err
	}
	tag := uint16(3) // WAVE_FORMAT_IEEE_FLOAT
	if kind.bits == 16 {
		tag = 1
	}
	return r.ready(wca.AUDCLNT_STREAMFLAGS_LOOPBACK|wca.AUDCLNT_STREAMFLAGS_EVENTCALLBACK, &wca.WAVEFORMATEX{WFormatTag: tag, NChannels: uint16(r.ch),
		NSamplesPerSec: uint32(r.rate), NAvgBytesPerSec: uint32(r.rate * r.block()), NBlockAlign: uint16(r.block()), WBitsPerSample: uint16(r.bits)})
}

// activation = IActivateAudioInterfaceCompletionHandler beserta permintaannya. Windows mengabarkan hasilnya di utasnya sendiri, dan masih
// bisa memanggilnya sesudah itu.
type activation struct {
	vtbl   *[4]uintptr
	done   chan uintptr
	params [3]uint32 // AUDIOCLIENT_ACTIVATION_PARAMS
	blob   struct {  // PROPVARIANT berisi BLOB
		vt   uint16
		_    [3]uint16
		size uint32
		_    uint32
		data uintptr
	}
}

var (
	procActivateAudio = windows.NewLazySystemDLL("mmdevapi.dll").NewProc("ActivateAudioInterfaceAsync")
	processLoopback   = utf16(`VAD\Process_Loopback`)

	activationVtbl [4]uintptr
	activationOnce sync.Once
	activations    sync.Map // semua yang pernah diminta, beberapa ratus byte tiap mikrofonnya dinyalakan; tidak pernah dibuang Go

	iidUnknown         = windows.GUID{Data4: [8]byte{0xc0, 0, 0, 0, 0, 0, 0, 0x46}}
	iidAgile           = windows.GUID{Data1: 0x94ea2b94, Data2: 0xe9cc, Data3: 0x49e0, Data4: [8]byte{0xc0, 0xff, 0xee, 0x64, 0xca, 0x8f, 0x5b, 0x90}}
	iidActivateHandler = windows.GUID{Data1: 0x41d949ab, Data2: 0x9862, Data3: 0x444a, Data4: [8]byte{0x80, 0xf6, 0xc2, 0x61, 0x33, 0x4d, 0xa5, 0xeb}}
)

func newActivation(pid uint32) *activation {
	activationOnce.Do(func() {
		activationVtbl = [4]uintptr{
			syscall.NewCallback(func(this, iid, out uintptr) uintptr {
				switch *(*windows.GUID)(unsafe.Pointer(iid)) {
				case iidUnknown, iidAgile, iidActivateHandler:
					*(*uintptr)(unsafe.Pointer(out)) = this
					return 0
				}
				*(*uintptr)(unsafe.Pointer(out)) = 0
				return 0x80004002 // E_NOINTERFACE
			}),
			syscall.NewCallback(func(uintptr) uintptr { return 1 }), // hidup selamanya (activations)
			syscall.NewCallback(func(uintptr) uintptr { return 1 }),
			syscall.NewCallback(func(this, op uintptr) uintptr {
				comCall(op, 1) // dilepas sesudah hasilnya dibaca
				(*activation)(unsafe.Pointer(this)).done <- op
				return 0
			}),
		}
	})
	a := &activation{vtbl: &activationVtbl, done: make(chan uintptr, 1),
		params: [3]uint32{1, pid, 1}} // AUDIOCLIENT_ACTIVATION_TYPE_PROCESS_LOOPBACK, prosesnya, EXCLUDE_TARGET_PROCESS_TREE
	a.blob.vt, a.blob.size, a.blob.data = 65, uint32(unsafe.Sizeof(a.params)), uintptr(unsafe.Pointer(&a.params))
	activations.Store(a, true)
	return a
}

// activateExcept meminta perekam semua suara kecuali dari proses pid (Windows 10 versi 2004 ke atas).
func activateExcept(pid uint32) (*wca.IAudioClient, error) {
	if err := procActivateAudio.Find(); err != nil {
		return nil, err
	}
	a := newActivation(pid)
	var op uintptr
	hr, _, _ := procActivateAudio.Call(uintptr(unsafe.Pointer(processLoopback)), uintptr(unsafe.Pointer(wca.IID_IAudioClient)),
		uintptr(unsafe.Pointer(&a.blob)), uintptr(unsafe.Pointer(a)), uintptr(unsafe.Pointer(&op)))
	if op != 0 {
		defer comCall(op, 2)
	}
	if uint32(hr) != 0 {
		return nil, fmt.Errorf("ActivateAudioInterfaceAsync: 0x%08X", uint32(hr))
	}
	select {
	case done := <-a.done:
		defer comCall(done, 2)
		var res uint32
		var ac *wca.IAudioClient
		if hr := uint32(comCall(done, 3, uintptr(unsafe.Pointer(&res)), uintptr(unsafe.Pointer(&ac)))); hr != 0 || res != 0 || ac == nil {
			return nil, fmt.Errorf("GetActivateResult: 0x%08X 0x%08X", hr, res)
		}
		return ac, nil
	case <-time.After(3 * time.Second):
		return nil, errors.New("ActivateAudioInterfaceAsync tidak dijawab")
	}
}

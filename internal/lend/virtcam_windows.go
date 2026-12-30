package lend

import (
	"errors"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// camCLSID = kamera virtual OBS (DirectShow), sama di semua versinya.
const camCLSID = `{A3FCE0F5-3493-419F-958A-ABA1250EC20B}`

// camOpenWait = paling lama menunggu pembaca kamera melepas memori penulis sebelumnya, sebelum memorinya diambil alih.
const camOpenWait = 1500 * time.Millisecond

var (
	camK32        = windows.NewLazySystemDLL("kernel32.dll")
	procOpenMap   = camK32.NewProc("OpenFileMappingW")
	procQPCounter = camK32.NewProc("QueryPerformanceCounter")
	procQPFreq    = camK32.NewProc("QueryPerformanceFrequency")
)

// CamInstalled: kamera virtual OBS terdaftar dan berkasnya masih ada. Terpisah untuk program 64-bit dan 32-bit, karena masing-masing
// hanya melihat yang terdaftar untuk jenisnya.
func CamInstalled() (bit64, bit32 bool) { return WinCam{}.Reg(64).Real, WinCam{}.Reg(32).Real }

// obsCam = memori bersama yang dibaca kamera virtual OBS. Namanya berlaku di sesi Windows ini saja, jadi penulisnya harus proses
// di sesi pengguna, bukan layanan.
type obsCam struct {
	*CamFeeder
	ring *CamRing
	h    windows.Handle
	view uintptr
	once sync.Once
}

// OpenCam memulai kamera virtual. errCamMissing: belum dipasang; errCamBusy: OBS atau program lain sedang mengisinya.
func OpenCam() (CamSink, error) {
	if b64, b32 := CamInstalled(); !b64 && !b32 {
		return nil, errCamMissing
	}
	c, err := openCamMem(CamMapName)
	if err != nil {
		return nil, err
	}
	return c, nil
}

// openCamMem membuat memorinya. Pembaca kamera bisa masih memegang memori penulis sebelumnya: biasanya ia melepasnya pada gambar
// berikutnya, tapi program yang menjeda kameranya memegangnya terus. Yang tetap ada selama camOpenWait tanpa gambar baru diambil alih;
// yang nomornya bertambah sedang diisi program lain.
func openCamMem(name string) (*obsCam, error) {
	n, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	first, known := uint32(0), false
	var since time.Time // sejak kapan nomor itu tidak berubah
	for start := time.Now(); time.Since(start) < 3*camOpenWait; time.Sleep(20 * time.Millisecond) {
		c, err := createCamMem(n, known && time.Since(since) >= camOpenWait)
		if !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
			return c, err
		}
		num, ok := camNumber(n)
		switch {
		case !ok: // baru saja dilepas
			known = false
		case !known:
			first, known, since = num, true, time.Now()
		case num != first:
			return nil, errCamBusy
		}
	}
	return nil, errCamBusy
}

// createCamMem membuat memorinya. Bila namanya masih ada: ERROR_ALREADY_EXISTS, atau dengan take memori itu diambil alih, dan
// errCamBusy bila susunannya bukan milik kita. Pegangan ke memori lama langsung ditutup lagi (kepala virtcam.go).
func createCamMem(name *uint16, take bool) (*obsCam, error) {
	size := CamMemSize(CamW, CamH)
	h, err := windows.CreateFileMapping(windows.InvalidHandle, nil, windows.PAGE_READWRITE, 0, uint32(size), name)
	old := errors.Is(err, windows.ERROR_ALREADY_EXISTS) && h != 0
	if err != nil && !(old && take) {
		if h != 0 {
			windows.CloseHandle(h)
		}
		return nil, err
	}
	view, err := windows.MapViewOfFile(h, windows.FILE_MAP_READ|windows.FILE_MAP_WRITE, 0, 0, uintptr(size))
	if err != nil {
		windows.CloseHandle(h)
		if old { // lebih kecil dari ukuran kita
			err = errCamBusy
		}
		return nil, err
	}
	var ring *CamRing
	if old {
		ring = takeCamRing(viewBytes(view, size), CamW, CamH, CamEvery)
	} else {
		ring = NewCamRing(viewBytes(view, size), CamW, CamH, CamEvery)
	}
	if ring == nil {
		windows.UnmapViewOfFile(view)
		windows.CloseHandle(h)
		return nil, errCamBusy
	}
	c := &obsCam{h: h, view: view, ring: ring}
	c.CamFeeder = NewCamFeeder(func(pic []byte) { c.ring.Write(pic, qpcTime()) })
	return c, nil
}

// camNumber = nomor gambar terakhir di memori itu; false = memorinya tidak ada.
func camNumber(name *uint16) (uint32, bool) {
	r, _, _ := procOpenMap.Call(windows.FILE_MAP_READ, 0, uintptr(unsafe.Pointer(name)))
	if r == 0 {
		return 0, false
	}
	defer windows.CloseHandle(windows.Handle(r))
	view, err := windows.MapViewOfFile(windows.Handle(r), windows.FILE_MAP_READ, 0, 0, camHeadSize)
	if err != nil {
		return 0, false
	}
	defer windows.UnmapViewOfFile(view)
	return atomic.LoadUint32(CamWord(viewBytes(view, camHeadSize), 0)), true
}

// CamPrepare dipanggil saat orangnya membuka pilihan mikrofon dan kamera, sebelum programnya membuka kamera (camHint).
func CamPrepare() error {
	if b64, b32 := CamInstalled(); !b64 && !b32 {
		return errCamMissing
	}
	dir, err := windows.KnownFolderPath(windows.FOLDERID_RoamingAppData, 0)
	if err != nil {
		return err
	}
	return camHint(dir)
}

// viewBytes = isi pemetaan memori; alamatnya dari Windows, di luar heap Go.
func viewBytes(view uintptr, size int) []byte {
	return unsafe.Slice(*(**byte)(unsafe.Pointer(&view)), size)
}

func (c *obsCam) Close() {
	c.once.Do(func() {
		c.Stop()
		c.ring.Stop()
		windows.UnmapViewOfFile(c.view)
		windows.CloseHandle(c.h)
	})
}

// qpcTime = jam yang juga dipakai OBS untuk cap waktu gambarnya.
func qpcTime() time.Duration {
	var n, f int64
	procQPFreq.Call(uintptr(unsafe.Pointer(&f)))
	procQPCounter.Call(uintptr(unsafe.Pointer(&n)))
	if f <= 0 {
		return 0
	}
	return time.Duration(n/f)*time.Second + time.Duration(n%f*int64(time.Second)/f)
}

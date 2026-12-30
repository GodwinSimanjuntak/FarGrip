package install

// Exe FarGrip yang saling dibandingkan: aplikasi membandingkan exe layanan di Program Files dengan miliknya, dan agen
// membandingkan exe tiap kliennya dengan miliknya.
//
// Pengguna Windows lain yang boleh membaca sebuah exe (di Program Files: semuanya) juga bisa menahannya: meminta oplock lalu
// diam, membukanya tanpa berbagi, atau mengunci isinya. Karena itu yang membaca exe di sini tidak menunggu pemegangnya
// (OpenExe), jalur sesi tidak membacanya sama sekali (ServiceStale), dan layanan maupun aplikasi menjaga exe-nya sendiri
// selama jalan (KeepExe). Exe yang baru dipasang dijaga pemasangnya sampai yang memakainya jalan (swapExe).

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"fargrip/internal/common"
	"fargrip/internal/config"
	"fargrip/internal/winapi"

	"golang.org/x/sys/windows"
)

// ExeHold = paling lama menunggu exe yang ditahan oplock. Lebih pendek dari AgentBusyWait, supaya satu klien yang exe-nya
// ditahan tidak membuat klien lain yang sedang menunggu agen ikut gagal.
const ExeHold = AgentBusyWait / 2

// OpenExe membuka exe p untuk dibaca seperti os.Open, tapi yang sedang ditahan program lain, atau sedang ditulisi, menjadi
// galat. Titik reparse diikuti: exe di OneDrive, di disk berdeduplikasi, atau yang dikompres Windows hanya terbaca utuh lewat
// penyedianya. Lewat foldernya, karena NtCreateFile tidak mengenal path biasa. Var karena tes menirukan exe yang ditahan
// selamanya.
var OpenExe = func(p string) (windows.Handle, error) {
	dir, err := config.OpenFolder(filepath.Dir(p), 0)
	if err != nil {
		return 0, err
	}
	defer windows.CloseHandle(dir)
	for end := time.Now().Add(ExeHold); ; time.Sleep(ExeHold / 20) {
		h, err := winapi.NtOpen(dir, filepath.Base(p), windows.FILE_READ_DATA, windows.FILE_SHARE_READ|windows.FILE_SHARE_DELETE, windows.FILE_OPEN,
			windows.FILE_NON_DIRECTORY_FILE|windows.FILE_COMPLETE_IF_OPLOCKED, nil)
		if err != windows.ERROR_OPLOCK_BREAK_IN_PROGRESS {
			return h, err
		}
		if time.Now().After(end) {
			return 0, config.ErrHeld
		}
	}
}

// ExeOf = ReadExe untuk exe p.
func ExeOf(p string, size int64) (ExeID, error) {
	h, err := OpenExe(p)
	if err != nil {
		return ExeID{}, err
	}
	f := os.NewFile(uintptr(h), p)
	defer f.Close()
	return ReadExe(f, size)
}

var SelfExe atomic.Pointer[ExeID]

// OwnExe = exe proses ini. Dibaca sekali; yang gagal dicoba lagi pada panggilan berikutnya.
func OwnExe() (ExeID, error) {
	if id := SelfExe.Load(); id != nil {
		return *id, nil
	}
	p, err := os.Executable()
	if err != nil {
		return ExeID{}, err
	}
	id, err := ExeOf(p, -1)
	if err == nil {
		SelfExe.Store(&id)
	}
	return id, err
}

// KeepExe memegang exe p sampai handle-nya ditutup, dengan isinya dikunci untuk dibaca saja; 0 = belum bisa, dan pemanggilnya
// mencoba lagi. Selama itu Windows menolak oplock, pembukaan tanpa berbagi, dan kunci isi dari program lain, jadi exe itu
// selalu bisa dijalankan dan diperiksa. Mengganti namanya (update) tetap bisa.
func KeepExe(p string) windows.Handle {
	h, err := OpenExe(p)
	if err == nil {
		if err = LockExe(h); err == nil {
			return h
		}
		windows.CloseHandle(h)
	}
	common.LogRare("%s belum bisa dijaga, jadi program lain bisa menahannya: %v", filepath.Base(p), err)
	return 0
}

// LockExe mengunci isi exe yang terbuka di h (dengan hak baca) untuk dibaca saja, sampai h ditutup. Selama itu Windows tidak
// memberi oplock padanya. Disk yang tidak mengenal kunci isi (sebagian folder jaringan) dibiarkan.
func LockExe(h windows.Handle) error {
	err := windows.LockFileEx(h, windows.LOCKFILE_FAIL_IMMEDIATELY, 0, math.MaxUint32, math.MaxUint32, new(windows.Overlapped))
	if err == windows.ERROR_LOCK_VIOLATION {
		return config.ErrHeld
	}
	return nil
}

// ---------- aplikasi ----------

var SvcExe ExeDiff

// ServiceStale: exe layanan di Program Files bukan versi ini, jadi agennya tidak melayani aplikasi ini. Hanya hasil terakhir
// CheckServiceExe: yang bertanya jalur sesi, pemantau layar aman, dan pesan dari hub, dan tidak satu pun boleh menunggu
// berkas itu.
func ServiceStale() bool { return SvcExe.differs() }

// CheckServiceExe membandingkan exe layanan dengan exe ini bila berkasnya berubah sejak terakhir dibandingkan.
func CheckServiceExe() {
	own, unread := OwnExe() // juga selama belum ada layanan: sesudah update, yang ada di path exe ini sudah versi baru
	p := config.InstalledExe()
	stat := "" // berkasnya tidak ada
	if st, err := os.Stat(p); err == nil {
		stat = fmt.Sprint(p, " ", st.Size(), " ", st.ModTime().UnixNano())
	}
	SvcExe.check(stat, func() (bool, error) {
		if stat == "" {
			return false, nil
		}
		if unread != nil {
			return false, unread
		}
		got, err := ExeOf(p, own.Size)
		return got != own, err
	})
}

// WatchExes menjaga jawaban ServiceStale tetap baru selama aplikasi jalan, dan menjaga exe aplikasi ini: agen menolak aplikasi
// yang exe-nya sedang ditahan, jadi layar kuncinya tidak tampil dari jauh.
func WatchExes() {
	self, _ := os.Executable()
	var kept windows.Handle
	for {
		if kept == 0 {
			kept = KeepExe(self)
		}
		CheckServiceExe()
		time.Sleep(2 * time.Second)
	}
}

// AgentBusyWait = paling lama menunggu agen yang sedang memeriksa klien lain. Pendek, karena pemanggilnya memegang kunci
// selama menunggu.
const AgentBusyWait = 500 * time.Millisecond

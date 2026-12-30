package main

// Exe FarGrip yang saling dibandingkan: aplikasi membandingkan exe layanan di Program Files dengan miliknya, dan agen
// membandingkan exe tiap kliennya dengan miliknya.
//
// Pengguna Windows lain yang boleh membaca sebuah exe (di Program Files: semuanya) juga bisa menahannya: meminta oplock lalu
// diam, membukanya tanpa berbagi, atau mengunci isinya. Karena itu yang membaca exe di sini tidak menunggu pemegangnya
// (openExe), jalur sesi tidak membacanya sama sekali (serviceStale), dan layanan maupun aplikasi menjaga exe-nya sendiri
// selama jalan (keepExe). Exe yang baru dipasang dijaga pemasangnya sampai yang memakainya jalan (swapExe).

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"golang.org/x/sys/windows"
)

// exeHold = paling lama menunggu exe yang ditahan oplock. Lebih pendek dari agentBusyWait, supaya satu klien yang exe-nya
// ditahan tidak membuat klien lain yang sedang menunggu agen ikut gagal.
const exeHold = agentBusyWait / 2

// openExe membuka exe p untuk dibaca seperti os.Open, tapi yang sedang ditahan program lain, atau sedang ditulisi, menjadi
// galat. Titik reparse diikuti: exe di OneDrive, di disk berdeduplikasi, atau yang dikompres Windows hanya terbaca utuh lewat
// penyedianya. Lewat foldernya, karena NtCreateFile tidak mengenal path biasa. Var karena tes menirukan exe yang ditahan
// selamanya.
var openExe = func(p string) (windows.Handle, error) {
	dir, err := openFolder(filepath.Dir(p), 0)
	if err != nil {
		return 0, err
	}
	defer windows.CloseHandle(dir)
	for end := time.Now().Add(exeHold); ; time.Sleep(exeHold / 20) {
		h, err := ntOpen(dir, filepath.Base(p), windows.FILE_READ_DATA, windows.FILE_SHARE_READ|windows.FILE_SHARE_DELETE, windows.FILE_OPEN,
			windows.FILE_NON_DIRECTORY_FILE|windows.FILE_COMPLETE_IF_OPLOCKED, nil)
		if err != windows.ERROR_OPLOCK_BREAK_IN_PROGRESS {
			return h, err
		}
		if time.Now().After(end) {
			return 0, errHeld
		}
	}
}

// exeOf = readExe untuk exe p.
func exeOf(p string, size int64) (exeID, error) {
	h, err := openExe(p)
	if err != nil {
		return exeID{}, err
	}
	f := os.NewFile(uintptr(h), p)
	defer f.Close()
	return readExe(f, size)
}

var selfExe atomic.Pointer[exeID]

// ownExe = exe proses ini. Dibaca sekali; yang gagal dicoba lagi pada panggilan berikutnya.
func ownExe() (exeID, error) {
	if id := selfExe.Load(); id != nil {
		return *id, nil
	}
	p, err := os.Executable()
	if err != nil {
		return exeID{}, err
	}
	id, err := exeOf(p, -1)
	if err == nil {
		selfExe.Store(&id)
	}
	return id, err
}

// keepExe memegang exe p sampai handle-nya ditutup, dengan isinya dikunci untuk dibaca saja; 0 = belum bisa, dan pemanggilnya
// mencoba lagi. Selama itu Windows menolak oplock, pembukaan tanpa berbagi, dan kunci isi dari program lain, jadi exe itu
// selalu bisa dijalankan dan diperiksa. Mengganti namanya (update) tetap bisa.
func keepExe(p string) windows.Handle {
	h, err := openExe(p)
	if err == nil {
		if err = lockExe(h); err == nil {
			return h
		}
		windows.CloseHandle(h)
	}
	logRare("%s belum bisa dijaga, jadi program lain bisa menahannya: %v", filepath.Base(p), err)
	return 0
}

// lockExe mengunci isi exe yang terbuka di h (dengan hak baca) untuk dibaca saja, sampai h ditutup. Selama itu Windows tidak
// memberi oplock padanya. Disk yang tidak mengenal kunci isi (sebagian folder jaringan) dibiarkan.
func lockExe(h windows.Handle) error {
	err := windows.LockFileEx(h, windows.LOCKFILE_FAIL_IMMEDIATELY, 0, math.MaxUint32, math.MaxUint32, new(windows.Overlapped))
	if err == windows.ERROR_LOCK_VIOLATION {
		return errHeld
	}
	return nil
}

// ---------- aplikasi ----------

var svcExe exeDiff

// serviceStale: exe layanan di Program Files bukan versi ini, jadi agennya tidak melayani aplikasi ini. Hanya hasil terakhir
// checkServiceExe: yang bertanya jalur sesi, pemantau layar aman, dan pesan dari hub, dan tidak satu pun boleh menunggu
// berkas itu.
func serviceStale() bool { return svcExe.differs() }

// checkServiceExe membandingkan exe layanan dengan exe ini bila berkasnya berubah sejak terakhir dibandingkan.
func checkServiceExe() {
	own, unread := ownExe() // juga selama belum ada layanan: sesudah update, yang ada di path exe ini sudah versi baru
	p := installedExe()
	stat := "" // berkasnya tidak ada
	if st, err := os.Stat(p); err == nil {
		stat = fmt.Sprint(p, " ", st.Size(), " ", st.ModTime().UnixNano())
	}
	svcExe.check(stat, func() (bool, error) {
		if stat == "" {
			return false, nil
		}
		if unread != nil {
			return false, unread
		}
		got, err := exeOf(p, own.size)
		return got != own, err
	})
}

// watchExes menjaga jawaban serviceStale tetap baru selama aplikasi jalan, dan menjaga exe aplikasi ini: agen menolak aplikasi
// yang exe-nya sedang ditahan, jadi layar kuncinya tidak tampil dari jauh.
func watchExes() {
	self, _ := os.Executable()
	var kept windows.Handle
	for {
		if kept == 0 {
			kept = keepExe(self)
		}
		checkServiceExe()
		time.Sleep(2 * time.Second)
	}
}

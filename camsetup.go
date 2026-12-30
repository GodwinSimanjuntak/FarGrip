package main

// Kamera virtual OBS tanpa OBS Studio-nya: dua DLL dari rilis resminya, tidak diubah, ikut di dalam FarGrip.exe (build tag kameraembed,
// disiapkan build.sh) dan dipasang oleh installer, atau oleh tombol "Pasang di PC itu" di jendela sesi pengontrolnya.
//
//	FarGrip.exe setup kamera         (Administrator) pasang untuk program 64-bit dan 32-bit yang belum punya
//	FarGrip.exe setup kamera -undo   (Administrator) lepas lagi
//
// Pengenalnya sama dengan kamera milik OBS Studio, jadi satu PC hanya punya satu. Yang dipasang OBS Studio tidak pernah diganti atau
// dilepas dari sini, dan OBS Studio yang dipasang belakangan mendaftarkan miliknya sendiri. Aturannya di sini, tanpa Win32, supaya bisa
// dites di Linux; camsetup_windows.go yang mengerjakannya.

import (
	"errors"
	"fmt"
)

const obsCamVersion = "33.0.3" // dibaca build.sh

type camDLL struct {
	bits int // untuk program 64-bit atau 32-bit: masing-masing hanya melihat yang terdaftar untuk jenisnya
	name string
}

var (
	camDLLs = []camDLL{{64, "obs-virtualcam-module64.dll"}, {32, "obs-virtualcam-module32.dll"}}
	// placeholder.png = gambar yang ditampilkan DLL-nya selama tidak ada kiriman; harus di sebelahnya
	camExtras = []string{"placeholder.png", "obs-LICENSE.txt", "obs-SUMBER.txt"}
)

// camReg = yang terdaftar di Windows untuk satu jenis program.
type camReg struct {
	Path string // DLL-nya; "" = tidak ada
	Real bool   // berkasnya ada
}

// camSys = PC tempat memasang.
type camSys interface {
	reg(bits int) camReg
	ours(path string) bool         // DLL itu di folder kita
	fresh(name string) bool        // berkas itu di folder kita sudah sama dengan yang dibawa exe ini
	put(name string) error         // tulis berkas itu ke folder kita
	run(d camDLL, undo bool) error // daftarkan DLL di folder kita, atau batalkan
	drop() error                   // hapus folder kita
}

// setupCam memasang yang belum ada dan mengembalikan untuk jenis program mana kameranya tersedia sesudahnya. Yang satu gagal tidak
// menghalangi yang lain: program rapat biasanya 64-bit.
func setupCam(s camSys) (have []int, err error) {
	var errs []error
	extra := false
	for _, d := range camDLLs {
		r := s.reg(d.bits)
		if !r.Real || s.ours(r.Path) && !s.fresh(d.name) {
			if !extra {
				extra = true
				for _, n := range camExtras {
					errs = append(errs, s.put(n))
				}
			}
			if err := s.put(d.name); err != nil {
				errs = append(errs, fmt.Errorf("%d-bit: %w", d.bits, err))
			} else if err := s.run(d, false); err != nil {
				errs = append(errs, fmt.Errorf("%d-bit: %w", d.bits, err))
			}
			r = s.reg(d.bits)
		}
		if r.Real {
			have = append(have, d.bits)
		}
	}
	err = errors.Join(errs...)
	if len(have) == 0 && err == nil {
		err = errors.New("Windows tidak mencatatnya")
	}
	return have, err
}

// undoCam melepas yang menunjuk ke folder kita, lalu menghapus foldernya.
func undoCam(s camSys) error {
	var errs []error
	for _, d := range camDLLs {
		r := s.reg(d.bits)
		if r.Path == "" || !s.ours(r.Path) {
			continue
		}
		if !r.Real { // DLL-nya sendiri yang membatalkan pendaftarannya
			errs = append(errs, s.put(d.name))
		}
		errs = append(errs, s.run(d, true))
	}
	return errors.Join(append(errs, s.drop())...)
}

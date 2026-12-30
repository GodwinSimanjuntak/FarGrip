package config

// Folder data layanan, C:\ProgramData\FarGrip: log, berkas crash, dan hasil pemasangan. Ditulis proses SYSTEM /
// Administrator, dibaca aplikasi. Di sini aturannya, supaya dites juga di Linux; Win32-nya di svcdir_windows.go.
//
// Siapa pun di PC boleh membuat folder di ProgramData, jadi folder dengan nama itu bisa saja buatan pengguna biasa atau
// tautan ke tempat lain. Setiap proses berhak tinggi memeriksanya lewat handle, memperbaikinya bila perlu, lalu hanya
// bekerja lewat handle yang sudah diperiksa itu:
//
//	milik SYSTEM / Administrators, izinnya utuh             dipakai
//	milik SYSTEM / Administrators, izinnya longgar (mis.    izinnya dipasang lagi di tempat, isinya tetap
//	peninggalan versi lama) atau menolak layanan
//	tautan, milik orang lain, izinnya bisa ia ubah, atau    disingkirkan, lalu dibuat baru
//	terenkripsi
//
// Folder milik orang lain tidak pernah diambil alih di tempat: lewat handle lamanya, pemiliknya masih bisa melonggarkan
// izinnya lagi.
//
// Kalau foldernya tidak bisa diperbaiki (mis. sedang ditahan program pengguna), folder itu tidak dipakai sama sekali,
// sebabnya ditulis ke Event Log Windows, dan layanan tetap jalan. Menolak jalan berarti pengguna biasa bisa mematikan akses
// layar kunci hanya dengan membuat satu folder, sedangkan layanan tanpa log tidak berbahaya. Sesudah PC dimulai ulang,
// layanan memperbaikinya sebelum ada yang masuk ke Windows. Karena alasan yang sama, menyiapkan folder dan berkasnya punya satu
// batas waktu untuk semuanya (prepare).
//
// Proses tanpa hak Administrator hanya membaca folder ini. Log dan kabar pemasangannya ada di folder data penggunanya.

import (
	"errors"
	"fmt"
	"io/fs"
	"sync/atomic"
	"time"

	"fargrip/internal/winapi"
)

// SvcDirSDDL = pemilik dan izin folder data layanan: SYSTEM dan Administrators penuh, Users hanya membaca. Izinnya
// diwariskan ke isinya, dan tidak ikut berubah menurut ProgramData (P).
const SvcDirSDDL = "O:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;0x1200a9;;;BU)"

const sidUsers = "S-1-5-32-545" // grup Users

// hak berkas / folder dan tanda ACE (winnt.h)

var (
	// ErrHeld: berkas atau foldernya sedang dibuka program lain
	ErrHeld = errors.New("sedang dipakai program lain")
	// ErrStuck: begitu juga, tapi baru ketahuan sesudah ditunggu, jadi menunggunya sekali lagi tidak menolong
	ErrStuck = fmt.Errorf("%w dan tidak kunjung dilepas", ErrHeld)
)

var (
	// SvcPrep = paling lama proses layanan menunggu program lain sebelum mulai melayani. Windows menganggap layanan gagal mulai bila
	// dalam 30 detik belum melapor.
	SvcPrep = 5 * time.Second
	prepEnd atomic.Pointer[time.Time] // kapan persiapan yang sedang jalan harus selesai; nil = tidak sedang bersiap
)

// Prepare memulai persiapan proses ini, yaitu semua yang dibuka sebelum ia melayani apa pun; panggil done sesudahnya. Selama itu
// semua yang menunggu program lain berbagi satu batas waktu (waitLimit). Batas untuk tiap operasi saja tidak cukup: pengguna yang
// melepas berkasnya sesaat sebelum batas itu, berkali-kali atau di banyak berkas, menumpuk waktu tunggunya.
func Prepare() (done func()) {
	end := time.Now().Add(SvcPrep)
	if !prepEnd.CompareAndSwap(nil, &end) {
		return func() {} // bagian dari persiapan yang sudah jalan
	}
	return func() { prepEnd.Store(nil) }
}

// waitLimit = sampai kapan menunggu sesuatu yang biasanya ditunggu paling lama limit.
func waitLimit(limit time.Duration) time.Time {
	end := time.Now().Add(limit)
	if p := prepEnd.Load(); p != nil && p.Before(end) {
		return *p
	}
	return end
}

// svcDirFacts = keadaan folder data layanan atau berkas di dalamnya, dibaca dari handle-nya. Encrypted di sini hanya bila folder
// induknya sendiri tidak terenkripsi: selain itu penggantinya pun akan terenkripsi, jadi menyingkirkannya tidak menolong.
type svcDirFacts struct {
	winapi.FileFacts
	ACL winapi.AclFacts
}

type svcDirAct int

const (
	svcDirUse     svcDirAct = iota // dipakai apa adanya
	svcDirTighten                  // izinnya diganti SvcDirSDDL di tempat
	svcDirReplace                  // disingkirkan, lalu dibuat baru
)

// judge memutuskan apa yang harus dilakukan pada folder yang sudah ada, dan kenapa. Izin yang kurang sama buruknya dengan
// yang longgar: tanpa hak penuh untuk layanan atau hak baca untuk aplikasi, log dan kabar pemasangan hilang untuk seterusnya.
func (f svcDirFacts) judge() (svcDirAct, error) {
	self, kids := f.ACL.Others()
	switch {
	case f.Reparse:
		return svcDirReplace, errors.New("berupa tautan (junction / symlink)")
	case !f.Dir:
		return svcDirReplace, errors.New("bukan folder")
	case !f.TrustedDir():
		return svcDirReplace, fmt.Errorf("pemiliknya %s, bukan SYSTEM atau Administrators", f.Owner)
	case self&^(winapi.AclRead|winapi.AclAdd) != 0:
		return svcDirReplace, errors.New("bisa dihapus atau diubah izinnya oleh pengguna biasa")
	case f.Encrypted: // siapa pun yang boleh menambah berkas di folder versi lama bisa menyetelnya, dan itu tidak hilang bersama izinnya
		return svcDirReplace, errors.New("terenkripsi, jadi isinya hanya terbaca akun yang membuatnya")
	case !f.ACL.Protected || (self|kids)&^winapi.AclRead != 0 || !f.ACL.Serves(true) || !f.ACL.Gives(sidUsers, winapi.AclRead, true):
		return svcDirTighten, errors.New("izinnya bukan izin yang dipasang layanan")
	}
	return svcDirUse, nil
}

// svcDirOps = tindakan ensureSvcDir di disk (svcdir_windows.go; tes memakai tiruan). Selain look dan create, semuanya
// mengenai folder yang terakhir dilihat.
type svcDirOps interface {
	// look melihat apa pun yang memakai nama itu, tautannya tidak diikuti; fs.ErrNotExist bila belum ada. Galat lain =
	// keadaannya tidak terbaca, jadi belum tentu ada yang salah dengannya.
	Look() (svcDirFacts, error)
	create() error  // folder baru dengan SvcDirSDDL; fs.ErrExist bila namanya sudah dipakai
	migrate()       // pindahkan catatan versi lama yang masih berlaku ke tempat barunya
	tighten() error // pasang izin SvcDirSDDL di tempat, dan pastikan foldernya tidak kosong
	Remove() error  // tautan dihapus, selain itu diganti namanya
}

const svcDirTries = 10

// SvcDirPause = jeda sebelum mencoba lagi: handle proses yang baru dihentikan bisa belum tertutup.
var SvcDirPause = 300 * time.Millisecond

// ensureSvcDir memastikan folder data layanan ada dan aman; folder yang terakhir dilihat boleh dipakai hanya bila err nil.
// note = apa yang diperbaiki, "" bila tidak ada.
func ensureSvcDir(o svcDirOps) (note string, err error) {
	migrated := false
	for i := 0; ; i++ {
		f, unseen := o.Look()
		if unseen == nil {
			// berkas SYSTEM di folder milik orang lain tidak dipakai: izin warisan folder itu bisa memberi pemiliknya hak mengubah isinya
			if f.TrustedDir() && !migrated {
				o.migrate()
				migrated = true
			}
			if act, _ := f.judge(); act == svcDirUse {
				return note, nil
			}
		}
		if i == svcDirTries { // baru sesudah dilihat: perbaikan yang terakhir pun bisa berhasil
			if err == nil {
				err = errors.New("terus diubah program lain")
			}
			return "", err
		}
		switch {
		case errors.Is(unseen, fs.ErrNotExist):
			err = o.create()
		case unseen != nil:
			err = unseen
		default:
			var fixed string
			if fixed, err = fixSvcDir(o, f); fixed != "" {
				note = fixed
			}
		}
		switch {
		case errors.Is(err, fs.ErrExist): // orang lain mendahului: dilihat lagi seperti folder lain
			err = nil
		case errors.Is(err, ErrStuck):
			return "", err
		case err != nil:
			time.Sleep(time.Until(waitLimit(SvcDirPause)))
		}
	}
}

// fixSvcDir memperbaiki folder yang baru dilihat dan tidak bisa dipakai apa adanya. note = apa yang diperbaiki.
func fixSvcDir(o svcDirOps, f svcDirFacts) (note string, err error) {
	act, why := f.judge()
	if act == svcDirTighten {
		if err = o.tighten(); err == nil {
			return "izinnya diperbaiki", nil
		}
		why = fmt.Errorf("izinnya tidak bisa diperbaiki: %w", err)
	}
	if err = o.Remove(); err != nil {
		return "", fmt.Errorf("%w, dan tidak bisa disingkirkan: %w", why, err)
	}
	return "dibuat baru, yang lama " + why.Error(), o.create()
}

// SvcLogMsg = kabar bahwa log tidak bisa dibuka. Mulai ulang PC disarankan hanya bila ada program yang menahannya: sebab
// lain tidak selesai dengan itu.
func SvcLogMsg(err error) string {
	hint := ""
	if errors.Is(err, ErrHeld) {
		hint = " Dicoba lagi setiap kali layanan mulai; kalau tetap begitu, mulai ulang PC ini."
	}
	return fmt.Sprintf("Log tidak bisa ditulis, jadi FarGrip jalan tanpa log.%s Sebabnya: %v", hint, err)
}

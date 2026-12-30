package winapi

// Aturan untuk berkas yang disentuh lewat handle (lapisan Win32-nya di winfile_windows.go; di sini supaya dites juga
// di Linux). Dipakai folder data layanan di ProgramData (proses SYSTEM / Administrator di folder yang namanya bisa
// didahului pengguna biasa) dan penerima file kiriman.

import (
	"errors"
	"fmt"
	"strings"
)

const (
	SidSystem = "S-1-5-18"     // LocalSystem
	SidAdmins = "S-1-5-32-544" // grup Administrators
)

// SidPrivileged: pemilik yang dipercaya kode berhak tinggi. Pengguna biasa tidak bisa memberi berkas atau pipa pemilik
// ini (butuh SeRestorePrivilege), jadi pemilik membuktikan siapa yang membuatnya.
func SidPrivileged(sid string) bool { return sid == SidSystem || sid == SidAdmins }

// FileFacts = keadaan satu berkas / folder, dibaca dari handle yang sudah terbuka (bukan dari path).
type FileFacts struct {
	Dir     bool
	Reparse bool   // titik reparse: junction, symlink, atau berkas penyedia lain (mis. OneDrive)
	Tag     uint32 // jenis titik reparse
	Links   uint32 // jumlah nama (hardlink)
	Size    int64
	Owner   string // SID pemilik; "" bila tidak dibaca / tidak terbaca

	Encrypted bool // EFS: isinya, atau berkas baru di folder itu, hanya terbaca akun yang membuatnya
}

// linkTag: titik reparse yang menunjuk ke tempat lain (junction, symlink, titik mount): Windows menandai jenis ini
// dengan bit "name surrogate". Berkas dan folder OneDrive juga titik reparse, tapi isinya memang di situ.
func linkTag(tag uint32) bool { return tag&0x20000000 != 0 }

// Link: nama ini tautan ke tempat lain.
func (f FileFacts) Link() bool { return f.Reparse && linkTag(f.Tag) }

// Distrust = kenapa berkas ini tidak boleh dibaca / ditulis kode berhak tinggi; nil bila boleh. owners = pemilik lain
// yang juga diterima (mis. pengguna saat ini untuk foldernya sendiri).
func (f FileFacts) Distrust(owners ...string) error {
	switch {
	case f.Reparse:
		return errors.New("berupa tautan (junction / symlink)")
	case f.Dir:
		return errors.New("berupa folder")
	case f.Links != 1:
		return fmt.Errorf("punya %d nama (hardlink)", f.Links)
	case f.Owner == "":
		return errors.New("pemiliknya tidak terbaca")
	case SidPrivileged(f.Owner):
		return nil
	}
	for _, o := range owners {
		if o != "" && f.Owner == o {
			return nil
		}
	}
	return fmt.Errorf("pemiliknya %s, bukan SYSTEM atau Administrators", f.Owner)
}

// plainName: satu nama berkas biasa, bukan path, bukan aliran lain (":"), bukan "." atau "..".
func plainName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, "\\/:\x00")
}

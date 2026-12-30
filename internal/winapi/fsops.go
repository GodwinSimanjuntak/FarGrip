package winapi

import (
	"errors"
	"fmt"
)

// TargetProblem = kenapa folder name tidak boleh menjadi tujuan file; nil bila boleh. Titik reparse ditolak apa pun jenisnya
// (junction, symlink, disk yang dipasang sebagai folder, folder milik penyedia lain): isinya bisa berada di tempat lain. Desktop
// di OneDrive tidak ikut tertolak, karena Windows menampilkan folder OneDrive kepada FarGrip sebagai folder biasa.
func (f FileFacts) TargetProblem(name string) error {
	switch {
	case f.Reparse:
		return fmt.Errorf(`folder "%s" bukan folder biasa, tapi tautan atau sejenisnya. Pilih folder aslinya, atau folder biasa di dalamnya`, name)
	case !f.Dir:
		return errors.New("folder tidak ditemukan")
	}
	return nil
}

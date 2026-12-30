package winapi

import (
	"errors"
)

// DistrustPrivileged = distrust untuk berkas di folder data layanan: izinnya juga harus seperti berkas buatan layanan.
// Pemiliknya saja belum cukup, karena pengguna biasa bisa memindahkan berkas milik Administrators yang boleh ia ubah ke
// folder peninggalan versi lama. Kalau izinnya ia rapikan dulu, berkas itu tidak bisa dibedakan lagi dari buatan layanan,
// jadi isinya tetap tidak boleh dianggap pasti benar.
func (f FileFacts) DistrustPrivileged(acl AclFacts) error {
	if err := f.Distrust(); err != nil {
		return err
	}
	if f.Encrypted {
		return errors.New("terenkripsi")
	}
	if self, _ := acl.Others(); self&^AclRead != 0 {
		return errors.New("bisa diubah pengguna biasa")
	}
	if !acl.Serves(false) {
		return errors.New("izinnya menolak SYSTEM atau Administrators")
	}
	return nil
}

// TrustedDir: folder biasa milik SYSTEM / Administrators.
func (f FileFacts) TrustedDir() bool { return f.Dir && !f.Reparse && SidPrivileged(f.Owner) }
